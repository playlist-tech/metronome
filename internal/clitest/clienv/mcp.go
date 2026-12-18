package clienv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func NewDispatcherEnv(t *testing.T) (*Env, *flow.Engine) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "worker", Kind: "dispatch", Command: []string{"true"}, Params: []instance.Parameter{{Name: "target", Pattern: "[a-z]+"}}},
		{Name: "backlog", Kind: "intake", Command: []string{"true"}},
	}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	config.Loops = registry
	storage := store.NewMemory()
	engine, err := flow.NewEngine(t.Context(), config, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	MustDispatch(t)(engine.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"pat"}}))
	service := api.NewService()
	service.Ready(engine, storage)
	return &Env{T: t, HTTP: &http.Client{Transport: HandlerTransport{Handler: service}}, Dir: t.TempDir()}, engine
}

func DecodeAny(t *testing.T, data string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(data), &value); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return value
}

func ConfirmingClient(t *testing.T, check func(*mcp.ElicitRequest), reply func() *mcp.ElicitResult) MCPClientOptions {
	return MCPClientOptions{Caps: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}}, Elicit: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		if check != nil {
			check(req)
		}
		if reply != nil {
			return reply(), nil
		}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
	}}
}

func MustDispatch(t *testing.T) func(flow.Result, error) {
	return func(result flow.Result, err error) {
		t.Helper()
		MustWrite(t, result, err)
	}
}

type ItemWriteTest struct {
	Tool, Path, Body, Status, Action string
	Args                             map[string]any
	Shown, Hidden                    []string
	Form, BeforePost                 func() error
	Conflict, Forbidden, NoForm      bool
	Actor                            string
}

func RunItemWrite(t *testing.T, env *Env, version string, test ItemWriteTest) *mcp.CallToolResult {
	t.Helper()
	deps := env.Deps()
	actor := test.Actor
	if actor == "" {
		actor = "pat"
	}
	transport := deps.HTTP.Transport
	posts := make(chan string, 4)
	forms := make(chan string, 4)
	deps.HTTP = &http.Client{Transport: RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasPrefix(req.URL.Path, "/v1/proposals") {
			t.Error("unexpected proposal lookup")
		}
		if req.Method == http.MethodPost {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			posts <- req.URL.Path + " " + string(body)
			if test.BeforePost != nil {
				if err := test.BeforePost(); err != nil {
					return nil, err
				}
			}
		}
		return transport.RoundTrip(req)
	})}
	peer := StartMCPWith(t, deps, MCPClientOptions{Version: version, Elicit: func(ctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		forms <- request.Params.Message
		if test.Form != nil {
			if err := test.Form(); err != nil {
				return nil, err
			}
		}
		if test.Action != "" {
			return &mcp.ElicitResult{Action: test.Action}, nil
		}
		if test.Tool == "ask_question" {
			schema, err := json.Marshal(request.Params.RequestedSchema)
			var actual, want any
			expected := strings.Replace(ConfirmSchemaJSON("question"), `"Draft"`, `"Draft?"`, 1)
			if err != nil || json.Unmarshal(schema, &actual) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(actual, want) {
				t.Errorf("question not editable: %s (%v)", schema, err)
			}
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true, "question": "Edited?"}}, nil
		}
		return AcceptMCP(ctx, request)
	}}, MCPArgs(actor, "--write")...)
	result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: test.Tool, Arguments: test.Args})
	if err != nil {
		t.Fatal(err)
	}
	if test.Path == "" {
		if len(posts) != 0 {
			t.Fatal("unexpected POST", <-posts)
		}
	} else if len(posts) != 1 {
		t.Fatalf("want one POST, got %d: %+v", len(posts), result)
	} else if posted := <-posts; posted != test.Path+" "+test.Body {
		t.Fatalf("POST %s, want %s %s", posted, test.Path, test.Body)
	}
	if test.NoForm {
		if !result.IsError || len(forms) != 0 {
			t.Fatal(result, len(forms))
		}
	} else {
		if len(forms) != 1 {
			t.Fatalf("want one form, got %d: %+v", len(forms), result)
		}
		message := <-forms
		for _, text := range test.Shown {
			if !strings.Contains(message, text) {
				t.Errorf("form missing %q: %s", text, message)
			}
		}
		for _, text := range test.Hidden {
			if strings.Contains(message, text) {
				t.Errorf("unexpected %q in form: %s", text, message)
			}
		}
	}
	if test.Conflict {
		AssertToolError(t, result, nil, "conflict", 409)
	} else if test.Forbidden {
		AssertToolError(t, result, nil, "forbidden", 403)
	} else if !test.NoForm {
		output, _ := result.StructuredContent.(map[string]any)
		if result.IsError || output["status"] != test.Status && test.Status != "" || output["changed"] != (test.Status != "") {
			t.Fatalf("unexpected result: %+v", result)
		}
		if test.Action != "" && output["outcome"] != map[string]string{"decline": "declined", "cancel": "cancelled"}[test.Action] {
			t.Fatal(output)
		}
		if test.Action == "" && test.Status == "" && !reflect.DeepEqual(output["events"], []any{}) {
			t.Fatal(output)
		}
	}
	if peer.Close() != 0 {
		t.Fatal(peer.Stderr.String())
	}
	return result
}

const MCPMergeHead = "c93d9229bbee5cda699d19a474b5eaaef95f77d3"

type FakeMergeGH struct{ Dir string }

func SetupFakeMergeGH(t *testing.T) *FakeMergeGH {
	t.Helper()
	dir := t.TempDir()
	const gh = `#!/bin/sh
{
  printf '<%s>|' "$@"
  printf '\n'
} >> "$GH_FIXTURE_DIR/calls"
env | awk '/^(GH_HOST|GH_TOKEN|GITHUB_TOKEN|GH_ENTERPRISE_TOKEN|GITHUB_ENTERPRISE_TOKEN|METRONOME_[A-Z0-9_]*|HOME|PATH)=/' >> "$GH_FIXTURE_DIR/child-env"
case "$*" in
  'pr view '*) fixture=pr_view ;;
  'api graphql '*isRequired*) fixture=graphql_required_checks ;;
  'api graphql '*reviewThreads*) fixture=review_activity ;;
  'api graphql '*) fixture=graphql_merge_flags ;;
  *'/rules/branches/'*) fixture=rules_branches ;;
  *'/branches/'*'/protection') fixture=branch_protection ;;
  *'/branches/'*) fixture=branches ;;
  *' -X PUT '*) fixture=merge_put ;;
  *) printf 'unexpected gh args\n' >&2; exit 1 ;;
esac
cat "$GH_FIXTURE_DIR/$fixture.json"
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(gh), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []string{"pr_view", "graphql_required_checks", "graphql_merge_flags", "rules_branches", "branches", "branch_protection", "merge_put", "review_activity"} {
		data, err := os.ReadFile(filepath.Join("..", "github", "testdata", "merge", fixture+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fixture+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_FIXTURE_DIR", dir)
	t.Setenv("GH_HOST", "")
	return &FakeMergeGH{Dir: dir}
}

func (fake *FakeMergeGH) Log(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fake.Dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func (fake *FakeMergeGH) Replace(fixture, old, new string) error {
	path := filepath.Join(fake.Dir, fixture+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !strings.Contains(string(data), old) {
		return fmt.Errorf("fixture %s does not contain %s", fixture, old)
	}
	return os.WriteFile(path, []byte(strings.ReplaceAll(string(data), old, new)), 0o600)
}

func SeedMergeAsk(t *testing.T, e *Env) flow.Flag {
	t.Helper()
	ApprovedItem(e, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat"},
		[]flow.SliceSpec{{Title: "Export", Repo: "acme/app", Approvers: []string{"rev"}}})
	e.OK("runner", "next", "--runner", "runner")
	e.OK("runner", "submit", "R1", "--branch", "export")
	client := api.Client{BaseURL: e.ServerURL(), HTTP: e.HTTP, Actor: "github"}
	pr := api.GitHubRequest{SliceID: "I1.1", Repo: "acme/app", Number: 7, HeadSHA: MCPMergeHead, Success: true, By: "rev", URL: "https://hostile.example.com/acme/app/pull/7"}
	for _, event := range []string{"pr-opened", "checks", "ready-for-review", "approved", "merge-ready"} {
		if err := client.Post(t.Context(), "/v1/github/"+event, "", pr, nil); err != nil {
			t.Fatal(err)
		}
	}
	flags := e.Board().Flags
	if len(flags) != 1 || flags[0].Ask != flow.AskMerge || !strings.Contains(flags[0].Question, "https://hostile.example.com/") {
		t.Fatal(flags)
	}
	return flags[0]
}

func AcceptMCP(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
}

type VerifiedMCP struct {
	t       *testing.T
	Engine  *flow.Engine
	issuer  string
	server  string
	Posts   atomic.Int64
	Board   atomic.Pointer[func(*api.Board)]
	Queries atomic.Value
	Draft   atomic.Pointer[flow.ProposalRequest]
}

func NewVerifiedMCP(t *testing.T) *VerifiedMCP {
	t.Helper()
	issuer := oidctest.New(t)
	service := api.NewService(api.AuthOptions{Authenticator: oidc.Issuers{issuer.URL: {
		Keys: &oidc.KeySet{Issuer: issuer.URL}, Audience: "metronome", Mapping: oidc.Mapping{Claim: "preferred_username"},
	}}})
	mem := store.NewMemory()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	engine, err := flow.NewEngine(t.Context(), config, mem, nil)
	if err != nil {
		t.Fatal(err)
	}
	service.Ready(engine, mem)
	fixture := &VerifiedMCP{t: t, Engine: engine, issuer: issuer.URL}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			fixture.Posts.Add(1)
			if r.URL.Path == "/v1/proposals" && r.ContentLength > 0 {
				var payload flow.ProposalRequest
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_ = r.Body.Close()
				r.Body = io.NopCloser(bytes.NewReader(body))
				if err := json.Unmarshal(body, &payload); err != nil {
					t.Error(err)
				}
				fixture.Draft.Store(&payload)
			}
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/rules") {
			fixture.Queries.Store(r.URL.RawQuery)
		}
		if override := fixture.Board.Load(); r.URL.Path == "/v1/board" && override != nil {
			response := httptest.NewRecorder()
			request := r.Clone(r.Context())
			request.Header.Set("Accept-Encoding", "identity")
			service.ServeHTTP(response, request)
			if response.Code == http.StatusOK {
				var board api.Board
				if err := json.Unmarshal(response.Body.Bytes(), &board); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				(*override)(&board)
				_ = json.NewEncoder(w).Encode(board)
				return
			}
		}
		service.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	fixture.server = server.URL
	return fixture
}

func (f *VerifiedMCP) Peer(actor string, options MCPClientOptions) *MCPPeer {
	f.t.Helper()
	token := oidctest.Sign(f.t, "RS256", "first", map[string]any{
		"iss": f.issuer, "aud": "metronome", "exp": time.Now().Add(time.Hour).Unix(), "sub": actor + "-id", "preferred_username": actor,
	})
	deps := cli.Deps{Getenv: func(key string) string {
		if key == "METRONOME_TOKEN" {
			return token
		}
		return ""
	}}
	return StartMCPWith(f.t, deps, options, "--server", f.server, "mcp", "--write")
}

func (f *VerifiedMCP) Actor(actor string) context.Context {
	return flow.WithAuth(f.t.Context(), f.issuer, actor+"-id")
}

func (f *VerifiedMCP) SeedProposals() {
	f.t.Helper()
	ctx, engine := f.t.Context(), f.Engine
	check := func(result flow.Result, err error) { MustWrite(f.t, result, err) }
	check(engine.SyncBacklog(ctx, "planner", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Export records", Owner: "pat", PredictedTier: Intp(2)},
		{Ref: "ACME-2", Title: "Dependency", Owner: "pat"},
	}))
	check(engine.RaiseFlag(ctx, "planner", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which format?", "pat"))
	check(engine.StartPlan(ctx, "planner", "", "", "I1"))
	check(engine.ProposePlanWithDecisions(ctx, "planner", "", "I1", []flow.SliceSpec{
		{Title: "Export JSON", Repo: "acme/app", Criteria: []string{"Save records"}, Notes: "Preserve keys", Approvers: []string{"team", "pat"}},
		{Title: "Document export", Repo: "acme/docs", Criteria: []string{"Show examples"}, Notes: "Public docs", Approvers: []string{"pat"}, After: []int{1}, AfterItems: []string{"ACME-2"}},
	}, []flow.PlanDecision{{Question: "Which keys are public?", Assumed: "Keep existing keys", Affects: []int{1}}}, "pat"))
}

func (f *VerifiedMCP) DraftAnswer(actor, answer, note string) string {
	f.t.Helper()
	result, err := f.Engine.ProposeAction(f.Actor(actor), actor, "", flow.ProposalRequest{
		Kind: "answer", FlagID: "F1", Note: note, Args: json.RawMessage(fmt.Sprintf(`{"answer":%q}`, answer)),
	})
	MustWrite(f.t, result, err)
	var proposal struct {
		ID string `json:"proposal_id"`
	}
	if err := json.Unmarshal(result.Events[0].Data, &proposal); err != nil || proposal.ID == "" {
		f.t.Fatalf("draft ID: %+v, %v", proposal, err)
	}
	return proposal.ID
}

func VerifiedToolFailure(t *testing.T, peer *MCPPeer, name string, args map[string]any, code string, status int, message string) {
	t.Helper()
	result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	AssertToolError(t, result, err, code, status)
	if got := result.Content[0].(*mcp.TextContent).Text; got != message {
		t.Fatalf("%s error: %q, want %q", name, got, message)
	}
}

func StartMCPWithoutTrackerRequests(t *testing.T) *MCPPeer {
	t.Helper()
	deps := cli.Deps{HTTP: &http.Client{Transport: RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Errorf("unexpected tracker request: %s %s", req.Method, req.URL.Path)
		return nil, fmt.Errorf("unexpected tracker request")
	})}, Getenv: func(string) string { return "" }}
	options := MCPClientOptions{Elicit: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		t.Error("invalid ID opened a confirmation form")
		return &mcp.ElicitResult{Action: "cancel"}, nil
	}}
	return StartMCPWith(t, deps, options, "--server", "http://metronome.test", "mcp", "--write")
}

type MCPPeer struct {
	t         *testing.T
	Session   *mcp.ClientSession
	Stdout    RunOutputBuffer
	Stderr    RunOutputBuffer
	mu        sync.Mutex
	Results   []string
	done      chan int
	closeOnce sync.Once
	exitCode  int
}

// StartMCP runs metronome mcp in-process over pipes and connects the SDK client to its stdin and stdout.
func StartMCP(t *testing.T, deps cli.Deps, args ...string) *MCPPeer {
	t.Helper()
	return StartMCPWith(t, deps, MCPClientOptions{}, args...)
}

type MCPClientOptions struct {
	Version     string
	Elicit      func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error)
	Caps        *mcp.ClientCapabilities
	DisableMRTR bool
}

func StartMCPWith(t *testing.T, deps cli.Deps, options MCPClientOptions, args ...string) *MCPPeer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	deps.Stdin = stdinR
	if deps.ConfigDir == "" {
		deps.ConfigDir = t.TempDir()
	}
	p := &MCPPeer{t: t, done: make(chan int, 1)}
	go func() {
		code := cli.RunWithDeps(ctx, args, io.MultiWriter(stdoutW, &p.Stdout), &p.Stderr, deps)
		_ = stdoutW.Close()
		p.done <- code
	}()
	clientOptions := &mcp.ClientOptions{ElicitationHandler: options.Elicit, Capabilities: options.Caps,
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: options.DisableMRTR}}
	client := mcp.NewClient(&mcp.Implementation{Name: "example-agent", Version: "1"}, clientOptions)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdoutR, Writer: stdinW}, &mcp.ClientSessionOptions{ProtocolVersion: options.Version})
	if err != nil {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		<-p.done
		t.Fatalf("connect: %v; stderr: %s", err, p.Stderr.String())
	}
	p.Session = session
	t.Cleanup(func() { p.Close() })
	return p
}

func (p *MCPPeer) Call(name string, args map[string]any) (string, bool) {
	p.t.Helper()
	res, err := p.Session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		p.t.Fatalf("%s: %v", name, err)
	}
	data, err := json.Marshal(res)
	if err != nil {
		p.t.Fatal(err)
	}
	p.mu.Lock()
	p.Results = append(p.Results, string(data))
	p.mu.Unlock()
	if len(res.Content) != 1 {
		p.t.Fatalf("%s: want one content block, got %s", name, data)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		p.t.Fatalf("%s: content is not text: %s", name, data)
	}
	return text.Text, res.IsError
}

func (p *MCPPeer) OK(name string, args map[string]any, v any) string {
	p.t.Helper()
	text, isErr := p.Call(name, args)
	if isErr {
		p.t.Fatalf("%s(%v) failed: %s", name, args, text)
	}
	if v != nil {
		if err := json.Unmarshal([]byte(text), v); err != nil {
			p.t.Fatalf("%s: %v: %s", name, err, text)
		}
	}
	return text
}

func (p *MCPPeer) Fails(name string, args map[string]any, want ...string) string {
	p.t.Helper()
	text, isErr := p.Call(name, args)
	if !isErr {
		p.t.Fatalf("%s(%v) succeeded, want an error: %s", name, args, text)
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			p.t.Fatalf("%s error %q does not contain %q", name, text, w)
		}
	}
	return text
}

// Close disconnects the client, which closes the command's stdin, and returns the exit code.
func (p *MCPPeer) Close() int {
	p.t.Helper()
	p.closeOnce.Do(func() {
		_ = p.Session.Close()
		select {
		case p.exitCode = <-p.done:
		case <-time.After(10 * time.Second):
			p.t.Fatal("metronome mcp did not exit after the client disconnected")
		}
	})
	return p.exitCode
}

func (p *MCPPeer) AssertProtocolStdout() {
	p.t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(p.Stdout.String(), "\n"), "\n") {
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil || frame["jsonrpc"] != "2.0" {
			p.t.Fatalf("stdout line is not a JSON-RPC frame: %q", line)
		}
	}
}

func MCPArgs(actor string, args ...string) []string {
	return append([]string{"--server", "http://metronome.test", "--as", actor, "mcp"}, args...)
}

type MCPBrief struct {
	Brief struct {
		Claim struct {
			RunID   string `json:"run_id"`
			SliceID string `json:"slice_id"`
			ItemID  string `json:"item_id"`
			Stage   string `json:"stage"`
		} `json:"claim"`
		History struct {
			Reason string `json:"reason"`
		} `json:"history"`
	} `json:"brief"`
}

func RunRecord(e *Env, id string) flow.Run {
	e.T.Helper()
	c := api.Client{BaseURL: "http://metronome.test", Actor: "pat", HTTP: e.HTTP}
	var run flow.Run
	if err := c.Get(context.Background(), "/v1/runs/"+id, &run); err != nil {
		e.T.Fatal(err)
	}
	return run
}

func RunEventKinds(e *Env, id string) []string {
	e.T.Helper()
	var kinds []string
	for _, line := range strings.Split(strings.TrimSpace(e.OK("pat", "events")), "\n") {
		parts := strings.SplitN(line, "\t", 5)
		if len(parts) != 5 {
			continue
		}
		var data struct {
			RunID string `json:"run_id"`
		}
		if json.Unmarshal([]byte(parts[4]), &data) == nil && data.RunID == id {
			kinds = append(kinds, parts[3])
		}
	}
	return kinds
}

func NewWriteEnv(t *testing.T) (*Env, *flow.Engine) {
	t.Helper()
	return NewWriteEnvAt(t, nil)
}

func NewWriteEnvAt(t *testing.T, now func() time.Time) (*Env, *flow.Engine) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	engine, err := flow.NewEngine(t.Context(), config, store.NewMemory(), now)
	if err != nil {
		t.Fatal(err)
	}
	return &Env{T: t, HTTP: &http.Client{Transport: HandlerTransport{Handler: api.Handler(engine)}}, Dir: t.TempDir()}, engine
}

type WriteScenario struct {
	Env    *Env
	Engine *flow.Engine
	Target string
	Args   map[string]any
	Msg    string
	Event  string
	Edit   string
	Fake   *FakeMergeGH
}

var WriteSpec = []flow.SliceSpec{
	{Title: "Export API", Repo: "acme/app", Criteria: []string{"Exports records"}, Notes: "Use CSV", Approvers: []string{"rev"}, AfterItems: []string{"ACME-2"}},
	{Title: "Docs", Repo: "acme/docs", Criteria: []string{"Document CSV"}, Notes: "Include examples", Approvers: []string{"sam"}, After: []int{1}},
}

func MustWrite(t *testing.T, _ flow.Result, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func WriteFixture(t *testing.T, tool string) WriteScenario {
	t.Helper()
	var offset atomic.Int64
	e, eng := NewWriteEnvAt(t, func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	ctx := t.Context()
	check := func(result flow.Result, err error) { t.Helper(); MustWrite(t, result, err) }
	scenario := WriteScenario{Env: e, Engine: eng}
	if tool == "drop_slice" {
		e, eng := SliceDropEnv(t)
		return WriteScenario{Env: e, Engine: eng, Args: map[string]any{"slice_id": "I1.1"}}
	}
	if tool == "review" || tool == "reply" {
		ApprovedItem(e, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat"},
			[]flow.SliceSpec{{Title: "Export", Repo: "acme/app", Approvers: []string{"rev"}}})
		e.OK("runner", "next", "--runner", "runner")
		e.OK("runner", "submit", "R1", "--branch", "export")
		req := flow.HumanReviewRaise{SliceID: "I1.1", Repo: "acme/app", Number: 7, HeadSHA: "head", Reviewers: []string{"ai"}}
		check(eng.SetReviewSettings(ctx, "operator", "review-settings", "default", flow.PartialReviewSettings{RequiredAIReviewers: &req.Reviewers}))
		check(eng.PROpened(ctx, "github", "pr-opened", req.SliceID, req.Repo, req.Number, req.HeadSHA))
		check(eng.ChecksCompleted(ctx, "github", "checks", req.SliceID, req.HeadSHA, true))
		if tool == "reply" {
			target := flow.ReviewHoldTarget{SliceID: req.SliceID, Repo: req.Repo, Number: req.Number, Head: req.HeadSHA}
			check(eng.RecordReviewHold(ctx, "github", "hold", flow.RecordReviewHoldRequest{ReviewHoldTarget: target,
				ActivityHead: req.HeadSHA, Kind: flow.ReviewHoldThreads, Reason: flow.ReviewThreadsReason,
				Threads: []flow.HeldThread{{ID: "T1", URL: "https://example.com/acme/app/pull/7#first"}, {ID: "T2", URL: "https://example.com/acme/app/pull/7#second"}}}))
			offset.Add(int64(30 * time.Minute))
			target.Gen++
			ask := flow.HoldAskRequest{ReviewHoldTarget: target}
			check(eng.HoldAskNeeded(ctx, "github", ask.RequestID(), ask))
			flags := e.Board().Flags
			if len(flags) != 1 || flags[0].Ask != flow.AskReply {
				t.Fatal(flags)
			}
			scenario.Target = flags[0].ID
			return scenario
		}
		check(eng.ReadyForReview(ctx, "github", "ready-for-review", req.SliceID))
		key := flow.HumanReviewRaiseID(req.SliceID, req.Repo, req.Number, req.HeadSHA, req.Reviewers, req.AfterAskID)
		check(eng.HumanReviewNeeded(ctx, "github", key, req))
		flags := e.Board().Flags
		if len(flags) != 1 || flags[0].Ask != flow.AskReview {
			t.Fatal(flags)
		}
		scenario.Target = flags[0].ID
		return scenario
	}
	if tool == "merge_pr" {
		scenario.Fake = SetupFakeMergeGH(t)
		flag := SeedMergeAsk(t, e)
		scenario.Target, scenario.Args = flag.ID, map[string]any{"ask_id": flag.ID}
		scenario.Msg = fmt.Sprintf("Merge acme/app#7 (ask %s)?\nTitle: \"Export records\"\nBase: \"trunk\"\nHead: %s\nMethod: merge\nCurrent criteria: []\nCriteria revision: raised 0, current 0; out of date: false", flag.ID, MCPMergeHead)
		return scenario
	}
	if tool == "sign_off_release" {
		SeedRelease(e)
		e.OK("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
		e.OK("releaser", "release", "report", "--run", "R2", "--outcome", "released", "--summary", "Verified", "--evidence", "https://example.com/releases/42")
		item := e.Board().Items[0]
		scenario.Target, scenario.Args, scenario.Event = item.ReleaseSignoff, map[string]any{"ask_id": item.ReleaseSignoff}, flow.EvFlagResolved
		scenario.Msg = fmt.Sprintf("Sign off release for \"Export\" (I1), ask %s?\nOutcome: \"released\"\nSummary: \"Verified\"\nEvidence: \"https://example.com/releases/42\"\nCriteria revision 0: [\"Records exported\"]", item.ReleaseSignoff)
		return scenario
	}
	check(eng.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Export", Owner: "pat", PredictedTier: Intp(2)},
		{Ref: "ACME-2", Title: "Foundation", Owner: "pat"},
	}))
	if tool == "start_plan" {
		stream := e.Board().Workstreams[0]
		scenario.Args = map[string]any{"item_id": "I1"}
		scenario.Msg = fmt.Sprintf("Start planning \"Export\" (I1)?\nRef: ACME-1\nWorkstream: default\nOwner: pat\nPredicted tier: 2\nPlan usage: 0/%d", stream.Limits.Plan)
		return scenario
	}
	if tool == "drop_plan" {
		check(eng.StartPlan(ctx, "pat", "", "", "I1"))
		scenario.Args = map[string]any{"item_id": "I1"}
		scenario.Msg = "Drop the plan for \"Export\" (I1)?"
		return scenario
	}
	if tool == "answer_ask" {
		result, err := eng.RaiseFlag(ctx, "planner", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which format?", "pat")
		check(result, err)
		flag := e.Board().Flags[0]
		scenario.Target, scenario.Args, scenario.Event, scenario.Edit = flag.ID, map[string]any{"ask_id": flag.ID, "answer": "Draft"}, flow.EvFlagResolved, "answer"
		scenario.Msg = fmt.Sprintf("Answer ask %s?\nQuestion: \"Which format?\"", flag.ID)
		return scenario
	}
	if tool == "approve_plan" || tool == "pending_decline" {
		check(eng.StartPlan(ctx, "pat", "", "", "I1"))
		check(eng.ProposePlan(ctx, "planner", "", "I1", WriteSpec, ""))
		item := e.Board().Items[0]
		scenario.Target, scenario.Args, scenario.Event = item.ID, map[string]any{"item_id": item.ID, "revision": item.ProposalRevision}, flow.EvPlanApproved
		scenario.Msg = fmt.Sprintf("Approve plan for \"Export\" (I1)?\nRevision: %d\nTier: 2", item.ProposalRevision) +
			"\n\nSlice 1: \"Export API\"\nRepo: acme/app\nCriteria: [\"Exports records\"]\nNotes: \"Use CSV\"\nApprovers: [\"rev\"]\nAfter: []\nAfter items: [\"ACME-2\"]" +
			"\n\nSlice 2: \"Docs\"\nRepo: acme/docs\nCriteria: [\"Document CSV\"]\nNotes: \"Include examples\"\nApprovers: [\"sam\"]\nAfter: [1]\nAfter items: []"
		if tool == "pending_decline" {
			scenario.Msg = strings.Replace(scenario.Msg, "Approve plan", "Decline the pending plan", 1)
			scenario.Msg = strings.Replace(scenario.Msg, "\nTier:", "\nPredicted tier:", 1)
			scenario.Edit, scenario.Args["reason"] = "reason", "Draft"
		}
		return scenario
	}
	check(eng.SetPlanGate(ctx, "operator", "", "default", flow.PlanGate{Approval: "never"}))
	claim, err := eng.ClaimPlan(flow.WithAuth(ctx, "https://example.com", "planner"), "planner", "", "laptop", "", "I1")
	check(claim, err)
	planning, ok := flow.PlanClaimFrom(claim)
	if !ok {
		t.Fatal(claim)
	}
	grant, err := eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	var decisions []flow.PlanDecision
	if tool == "notice" || tool == "notice_with_pr" {
		decisions = []flow.PlanDecision{{Question: "Which format?", Assumed: "CSV", Affects: []int{1}}}
	}
	check(eng.ProposeRunPlan(flow.WithRunGrant(ctx, grant), "planner", "", planning.RunID, "I1", WriteSpec, decisions))
	if tool == "send_back_pr" || tool == "notice_with_pr" {
		check(eng.PROpened(ctx, "github", "pr-opened", "I1.1", "acme/app", 7, "head"))
	}
	item := e.Board().Items[0]
	if item.AutoApproval == nil {
		t.Fatal(item)
	}
	materialised := "\n\nSlice 1: \"Export API\"\nRepo: acme/app\nCriteria: [\"Exports records\"]\nNotes: \"Use CSV\"\nApprovers: [\"rev\"]\nWaits on: []\nWaits on items: [\"ACME-2\"]" +
		"\n\nSlice 2: \"Docs\"\nRepo: acme/docs\nCriteria: [\"Document CSV\"]\nNotes: \"Include examples\"\nApprovers: [\"sam\"]\nWaits on: [\"I1.1\"]\nWaits on items: []"
	if tool == "notice" || tool == "notice_with_pr" {
		flag := e.Board().Flags[0]
		scenario.Target, scenario.Args, scenario.Event, scenario.Edit = flag.ID, map[string]any{"ask_id": flag.ID, "answer": "Draft"}, flow.EvFlagResolved, "answer"
		question := flag.Question
		if tool == "notice_with_pr" {
			question = strings.Replace(question, "Answer to acknowledge, or send it back before any slice is claimed or has a PR: metronome plan send-back I1 --reason TEXT.", "Answer to acknowledge.", 1)
		}
		scenario.Msg = fmt.Sprintf("Answer ask %s?\nQuestion: %q\nAutomatically approved plan for \"Export\" (I1), revision %d, tier 2.", flag.ID, question, item.ProposalRevision) + materialised
	} else {
		scenario.Target, scenario.Args, scenario.Event, scenario.Edit = item.ID, map[string]any{"item_id": item.ID, "reason": "Draft", "revision": item.ProposalRevision}, flow.EvPlanSentBack, "reason"
		scenario.Msg = fmt.Sprintf("Send back the automatically approved plan for \"Export\" (I1)?\nRevision: %d\nTier: 2", item.ProposalRevision) + materialised
	}
	return scenario
}

func ConfirmSchemaJSON(edit string) string {
	property := `"confirm":{"title":"Confirm","type":"boolean"}`
	if edit != "" {
		property = fmt.Sprintf(`"%s":{"default":"Draft","title":"%s","type":"string"},`, edit, edit) + property
		if edit == "reason" {
			property = `"confirm":{"title":"Confirm","type":"boolean"},"reason":{"default":"Draft","title":"reason","type":"string"}`
		}
	}
	return `{"properties":{` + property + `},"required":["confirm"],"type":"object"}`
}

func AssertToolError(t *testing.T, result *mcp.CallToolResult, err error, code string, status int) {
	t.Helper()
	if err != nil || result == nil || !result.IsError {
		t.Fatalf("want tool error %s: %+v, %v", code, result, err)
	}
	structured, _ := result.StructuredContent.(map[string]any)
	detail, _ := structured["error"].(map[string]any)
	if detail["code"] != code || detail["status"] != json.Number(fmt.Sprint(status)) {
		t.Fatalf("want %s (%v), got %+v", code, status, result.StructuredContent)
	}
}

func (s WriteScenario) AdvanceBoard(t *testing.T) {
	t.Helper()
	before := s.Engine.LastSeq()
	result, err := s.Engine.CreateWorkstream(t.Context(), "operator", "", fmt.Sprintf("advance-board-%d", before), flow.PartialLimits{})
	MustWrite(t, result, err)
	if s.Engine.LastSeq() == before {
		t.Fatal("board did not advance")
	}
}
