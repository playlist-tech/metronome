package climcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpChange struct {
	RunID      string     `json:"run_id"`
	LeaseUntil *time.Time `json:"lease_until"`
	AskID      string     `json:"ask_id"`
	Status     string     `json:"status"`
	Events     []struct {
		Type string `json:"type"`
	} `json:"events"`
}

func countKindOf(change mcpChange, kind string) int {
	var kinds []string
	for _, ev := range change.Events {
		kinds = append(kinds, ev.Type)
	}
	return countKind(kinds, kind)
}

func countKind(kinds []string, kind string) int {
	n := 0
	for _, k := range kinds {
		if k == kind {
			n++
		}
	}
	return n
}

func TestMCPUsageErrorsKeepStdoutEmpty(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	for _, args := range [][]string{
		clienv.MCPArgs("agent", "extra"),
		clienv.MCPArgs("agent", "--every", "0"),
		clienv.MCPArgs("agent", "--runner", "\xff"),
		{"--server", "http://metronome.test", "--request-id", "example", "mcp"},
	} {
		var out, errOut bytes.Buffer
		deps := e.Deps()
		deps.Stdin = strings.NewReader("")
		if code := cli.RunWithDeps(context.Background(), args, &out, &errOut, deps); code != 2 || out.Len() != 0 || errOut.Len() == 0 {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), errOut.String())
		}
	}
}

func TestMCPToolSurface(t *testing.T) {
	for _, mode := range []string{"default", "runner"} {
		t.Run(mode, func(t *testing.T) {
			args := clienv.MCPArgs("agent")
			if mode == "runner" {
				args = append(args, "--runner", "example")
			}
			p := clienv.StartMCP(t, clienv.NewBriefEnv(t).Deps(), args...)
			res, err := p.Session.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tool := range res.Tools {
				names = append(names, tool.Name)
				if tool.Name == "next_work" {
					schema, err := json.Marshal(tool.InputSchema)
					if err != nil || strings.Contains(string(schema), "github_login") {
						t.Fatal("next_work exposes login input", string(schema), err)
					}
				}
				for _, banned := range []string{"approve", "merge", "answer", "assign", "limit", "exec", "http", "command", "release_done", "tick", "rename"} {
					if strings.Contains(tool.Name, banned) {
						t.Errorf("tool %s exposes %s", tool.Name, banned)
					}
				}
			}
			slices.Sort(names)
			want := []string{"ask_human", "decide_refine", "dispatcher_status", "drop_work", "get_brief", "get_cycle_times", "get_feature_flag", "get_item", "get_my_settings", "get_planned_release", "get_run", "get_run_history", "get_workstream_readiness", "list_access_requests", "list_advisors", "list_collaborators", "list_dispatchers", "list_finished", "list_members", "list_owners", "list_planned_releases", "list_publishers", "list_route", "list_runners", "list_skills", "list_sources", "list_unroutable_prs", "list_work", "my_inbox", "next_work", "preview_take_back_handoff", "propose_plan", "renew", "report", "submit_work"}
			if !slices.Equal(names, want) {
				t.Fatalf("tools %v, want %v", names, want)
			}
			if code := p.Close(); code != 0 {
				t.Fatal(code, p.Stderr.String())
			}
			p.AssertProtocolStdout()
		})
	}
}

func TestMCPGetItem(t *testing.T) {
	const token = "mcp-example-person-token"
	t.Setenv("METRONOME_TOKEN", token)
	item := flow.Item{ID: "I1", Ref: "ACME-1", Title: "Export " + token, Status: flow.ItemReleasing,
		Owner: "pat", Workstream: "example", Labels: []string{"export"}, PredictedTier: 3, ConfirmedTier: 2,
		Assignment: &flow.Assignment{Runner: "laptop", By: "pat"}, HandoffID: "H1", ProposalRevision: 11,
		ReleaseWait: &flow.ReleaseWait{Kind: "signoff", Text: "Waiting for sign-off"}}
	itemSlice := flow.Slice{ID: "I1.1", ItemID: "I1", Title: "Export API", Status: flow.SliceMerged}
	board := api.Board{
		Items: []flow.Item{item, {ID: "I2"}}, Slices: []flow.Slice{itemSlice, {ID: "I2.1", ItemID: "I2"}},
		Flags: []flow.Flag{
			{ID: "F1", Subject: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Ask: flow.AskAnswer, Question: "Item question"},
			{ID: "F2", Subject: flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}, Ask: flow.AskAnswer, Question: "Slice question"},
			{ID: "F3", Subject: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Closed: true},
			{ID: "F4", Subject: flow.Subject{Kind: flow.SubjectItem, ID: "I1.1"}},
			{ID: "F5", Subject: flow.Subject{Kind: flow.SubjectSlice, ID: "I2.1"}},
		},
	}
	var calls atomic.Int32
	deps := cli.Deps{HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/board" || request.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("unexpected board request: %s %s (credential matches: %v)", request.Method, request.URL, request.Header.Get("Authorization") == "Bearer "+token)
		}
		call := calls.Add(1)
		wantQuery := ""
		if call == 3 || call == 5 || call == 8 {
			wantQuery = "archived=true"
		}
		if request.URL.RawQuery != wantQuery {
			t.Errorf("board call %d query = %q, want %q", call, request.URL.RawQuery, wantQuery)
		}
		if call == 6 || call == 8 {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"code":"forbidden","message":"board denied"}`)
			return
		}
		response := board
		if call == 2 || call == 7 {
			response.Items = nil
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	})}}}
	peer := clienv.StartMCP(t, deps, "--server", "https://metronome.example.com", "mcp", "--runner", "laptop")
	result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_item", Arguments: map[string]any{"item_id": "I1"}})
	if err != nil || result.IsError {
		t.Fatalf("get_item: %+v, %v", result, err)
	}
	structured, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	item.Title = "Export [redacted]"
	for _, data := range [][]byte{structured, []byte(result.Content[0].(*mcp.TextContent).Text)} {
		var view struct {
			Item   flow.Item
			Slices []flow.Slice
			Asks   []struct{ ID string }
			Notice string
		}
		if err := json.Unmarshal(data, &view); err != nil || !reflect.DeepEqual(view.Item, item) ||
			!reflect.DeepEqual(view.Slices, []flow.Slice{itemSlice}) || len(view.Asks) != 2 || view.Asks[0].ID != "F1" || view.Asks[1].ID != "F2" || view.Notice != api.ItemNotice {
			t.Fatalf("get_item response: %s (%v)", data, err)
		}
	}
	peer.OK("get_item", map[string]any{"item_id": "I1"}, nil)
	peer.Fails("get_item", map[string]any{"item_id": "unknown"}, "unknown item")
	peer.Fails("get_item", map[string]any{"item_id": "I1"}, "board denied")
	peer.Fails("get_item", map[string]any{"item_id": "unknown"}, "board denied")
	if calls.Load() != 8 {
		t.Fatalf("got %d requests, want active hit=1, archived hit=2, true miss=2, primary error=1, fallback error=2", calls.Load())
	}
}

func TestMCPRunnerIdentity(t *testing.T) {
	t.Run("none", func(t *testing.T) {
		t.Setenv("METRONOME_RUNNER", "")
		e := clienv.NewBriefEnv(t)
		e.OK("other", "next", "--runner", "other")
		p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("agent")...)
		var work struct {
			Slices []struct{ ID, Status string } `json:"slices"`
		}
		p.OK("list_work", nil, &work)
		if len(work.Slices) != 2 {
			t.Fatalf("list_work: %+v", work)
		}
		var b struct {
			Claim struct {
				RunID string `json:"run_id"`
			} `json:"claim"`
		}
		if p.OK("get_brief", map[string]any{"run_id": "R1"}, &b); b.Claim.RunID != "R1" {
			t.Fatalf("get_brief: %+v", b)
		}
		p.Fails("next_work", nil, "--runner NAME", "METRONOME_RUNNER")
		if runs := e.Board().Runs; len(runs) != 1 {
			t.Fatalf("a claim without a runner took a slot: %+v", runs)
		}
	})
	for _, tc := range []struct {
		name, env string
		flags     []string
		want      string
	}{
		{"env", "team-env", nil, "team-env"},
		{"flag wins", "team-env", []string{"--runner", "team-flag"}, "team-flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("METRONOME_RUNNER", tc.env)
			e := clienv.NewBriefEnv(t)
			p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("agent", tc.flags...)...)
			p.OK("next_work", nil, nil)
			if runs := e.Board().Runs; len(runs) != 1 || runs[0].RunnerID != tc.want {
				t.Fatalf("runs %+v, want runner %s", runs, tc.want)
			}
		})
	}
}

func TestMCPExecutionLifecycle(t *testing.T) {
	t.Setenv("METRONOME_RUNNER", "")
	e := clienv.NewBriefEnv(t)
	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("agent", "--runner", "laptop")...)
	var work struct {
		Notice string `json:"notice"`
		Slices []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"slices"`
	}
	p.OK("list_work", map[string]any{"workstream": "default"}, &work)
	if work.Notice != api.ItemNotice || len(work.Slices) != 2 || work.Slices[0].ID != "I1.1" || work.Slices[0].Status != "queued" {
		t.Fatalf("list_work: %+v", work)
	}

	var claimed struct {
		Brief json.RawMessage `json:"brief"`
	}
	p.OK("next_work", map[string]any{"slice": "I1.1"}, &claimed)
	var claim clienv.MCPBrief
	_ = json.Unmarshal([]byte(`{"brief":`+string(claimed.Brief)+`}`), &claim)
	if claim.Brief.Claim.RunID != "R1" || claim.Brief.Claim.SliceID != "I1.1" {
		t.Fatalf("next_work: %s", claimed.Brief)
	}
	var served json.RawMessage
	p.OK("get_brief", map[string]any{"run_id": "R1"}, &served)
	withoutLease := func(raw []byte) map[string]any {
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		delete(v["claim"].(map[string]any), "lease_until")
		return v
	}
	if a, b := withoutLease(claimed.Brief), withoutLease(served); !jsonEqual(a, b) {
		t.Fatalf("get_brief differs from the claim brief:\n%v\n%v", a, b)
	}

	var renewed mcpChange
	if p.OK("renew", map[string]any{"run_id": "R1"}, &renewed); renewed.LeaseUntil == nil || len(renewed.Events) != 1 || renewed.Events[0].Type != flow.EvHeartbeat {
		t.Fatalf("renew: %+v", renewed)
	}
	p.OK("report", map[string]any{"run_id": "R1", "note": "endpoint written"}, nil)
	if run := clienv.RunRecord(e, "R1"); run.LastNote != "endpoint written" {
		t.Fatalf("report note: %+v", run)
	}
	p.Fails("report", map[string]any{"run_id": "R1", "note": " "}, "note")

	p.Fails("submit_work", map[string]any{"run_id": "R1", "branch": "mrt_R1_" + strings.Repeat("a", 43)})
	p.Fails("submit_work", map[string]any{"run_id": "R1", "branch": "acme/export", "replies": []map[string]any{{"comment": "C9", "addressed": true}}}, "still open")
	p.Fails("propose_plan", map[string]any{"run_id": "R1", "slices": []map[string]any{{"title": "Example", "repo": "acme/app"}}}, "planning run")
	if run := clienv.RunRecord(e, "R1"); run.Closed {
		t.Fatalf("denied calls closed the run: %+v", run)
	}

	e.OK("other", "next", "--runner", "other", "--slice", "I1.2")
	before := clienv.RunEventKinds(e, "R2")
	for tool, args := range map[string]map[string]any{
		"renew":       {"run_id": "R2"},
		"report":      {"run_id": "R2", "note": "x"},
		"drop_work":   {"run_id": "R2"},
		"ask_human":   {"run_id": "R2", "type": "answer", "question": "x"},
		"submit_work": {"run_id": "R2", "branch": "acme/x"},
	} {
		p.Fails(tool, args, "run R2 is not held by this session")
	}
	if after := clienv.RunEventKinds(e, "R2"); !slices.Equal(before, after) || clienv.RunRecord(e, "R2").Closed {
		t.Fatalf("a run held elsewhere was touched: %v -> %v", before, after)
	}

	var submitted mcpChange
	p.OK("submit_work", map[string]any{"run_id": "R1", "branch": "acme/export"}, &submitted)
	if run := clienv.RunRecord(e, "R1"); !run.Closed || run.ClosedReason != flow.CloseSubmitted {
		t.Fatalf("submit: %+v", run)
	}
	p.Fails("submit_work", map[string]any{"run_id": "R1", "branch": "acme/export"}, "not held by this session")
	if code := p.Close(); code != 0 {
		t.Fatal(code, p.Stderr.String())
	}
	p.AssertProtocolStdout()
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func TestMCPAskAndDrop(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("agent", "--runner", "laptop")...)
	p.OK("next_work", map[string]any{"slice": "I1.1"}, nil)
	var asked mcpChange
	p.OK("ask_human", map[string]any{"run_id": "R1", "type": "answer", "question": "CSV or JSON?"}, &asked)
	if asked.AskID == "" || countKindOf(asked, flow.EvFlagRaised) != 1 {
		t.Fatalf("ask: %+v", asked)
	}
	if run := clienv.RunRecord(e, "R1"); !run.Closed || run.ClosedReason != flow.CloseFlagged {
		t.Fatalf("ask did not close the run: %+v", run)
	}
	if out := e.OK("pat", "inbox", "pat"); !strings.Contains(out, "CSV or JSON?") {
		t.Fatal(out)
	}
	p.Fails("renew", map[string]any{"run_id": "R1"}, "not held")
	e.OK("pat", "answer", asked.AskID, "CSV")
	var resumed clienv.MCPBrief
	p.OK("next_work", map[string]any{"slice": "I1.1"}, &resumed)
	if resumed.Brief.Claim.RunID != "R2" || resumed.Brief.History.Reason != flow.ResumeAnswered {
		t.Fatalf("resume after answer: %+v", resumed)
	}
	p.OK("drop_work", map[string]any{"run_id": "R2"}, nil)
	if run := clienv.RunRecord(e, "R2"); !run.Closed || run.ClosedReason != flow.CloseReleased {
		t.Fatalf("drop: %+v", run)
	}
}

func TestMCPPlanningProposal(t *testing.T) {
	e := clienv.NewServiceEnv(t, store.NewMemory())
	clienv.SeedPlanning(e)
	p := clienv.StartMCP(t, e.Deps(), "--server", e.ServerURL(), "--as", "planner", "mcp", "--runner", "laptop")
	p.Fails("next_work", map[string]any{"stage": "plan", "slice": "I1.1"}, "--slice cannot be used with --stage plan")
	var claimed clienv.MCPBrief
	p.OK("next_work", map[string]any{"stage": "plan", "item": "I1"}, &claimed)
	if claimed.Brief.Claim.Stage != "plan" || claimed.Brief.Claim.RunID != "R1" || claimed.Brief.Claim.ItemID != "I1" {
		t.Fatalf("planning claim: %+v", claimed)
	}
	p.Fails("ask_human", map[string]any{"run_id": "R1", "type": "approve", "question": "Approve?"}, "planning approval is requested by proposing a plan")
	p.Fails("submit_work", map[string]any{"run_id": "R1", "branch": "acme/plan"}, "is a planning run")
	proposal := map[string]any{"run_id": "R1", "slices": []map[string]any{{"title": "Export CSV", "repo": "acme/app", "criteria": []string{"CSV"}}}}
	proposal["request_id"] = "slack:internal"
	p.Fails("propose_plan", proposal, "reserved idempotency key")
	if board := e.Board(); len(board.PlanRuns) != 1 || len(board.Flags) != 0 {
		t.Fatalf("denials changed the run: %+v", board)
	}
	var proposed mcpChange
	proposal["request_id"] = "example-plan"
	p.OK("propose_plan", proposal, &proposed)
	if !strings.Contains(proposed.Status, "not approved") {
		t.Fatalf("propose: %+v", proposed)
	}
	board := e.Board()
	if it := board.Items[0]; it.Status != flow.ItemPlanning || len(it.Proposal) != 1 || len(board.Slices) != 0 || len(board.PlanRuns) != 0 {
		t.Fatalf("proposal must await the owner's approval: %+v", board)
	}
	if len(board.Flags) != 1 || board.Flags[0].Ask != flow.AskApprove || board.Flags[0].Owner != "pat" {
		t.Fatalf("owner was not asked to approve: %+v", board.Flags)
	}
	e.OK("pat", "plan", "approve", "I1")
	if board := e.Board(); len(board.Slices) != 1 {
		t.Fatalf("approval did not create the slice: %+v", board.Slices)
	}
}

func TestMCPPlanningProposalAutomaticallyApproved(t *testing.T) {
	e := clienv.NewServiceEnv(t, store.NewMemory())
	e.OK("pat", "workstream", "create", "example")
	e.OK("pat", "workstream", "set", "example", "--plan-approval", "never")
	e.OK("pat", "backlog", "sync", "--workstream", "example", e.File("items.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", PredictedTier: clienv.Intp(1)}}}))
	p := clienv.StartMCP(t, e.Deps(), "--server", e.ServerURL(), "--as", "planner", "mcp", "--runner", "laptop")
	var claimed clienv.MCPBrief
	p.OK("next_work", map[string]any{"stage": "plan", "item": "I1"}, &claimed)
	var proposed mcpChange
	p.OK("propose_plan", map[string]any{"run_id": claimed.Brief.Claim.RunID, "slices": []map[string]any{{"title": "Export CSV", "repo": "acme/app"}}}, &proposed)
	if !strings.Contains(proposed.Status, "approved automatically by the workstream's plan gate") || e.Board().Items[0].AutoApproval == nil {
		t.Fatal(proposed)
	}
}

type briefFailureTransport struct {
	next  http.RoundTripper
	armed atomic.Bool
}

func (ft *briefFailureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && r.URL.Path == "/v1/board" && ft.armed.CompareAndSwap(true, false) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable", Body: io.NopCloser(strings.NewReader("busy")), Header: http.Header{}, Request: r}, nil
	}
	res, err := ft.next.RoundTrip(r)
	if err == nil && r.Method == http.MethodPost && (r.URL.Path == "/v1/claims" || r.URL.Path == "/v1/plan/claims") && res.StatusCode == http.StatusOK {
		ft.armed.Store(true)
	}
	return res, err
}

func TestMCPBriefFailureKeepsClaim(t *testing.T) {
	for _, tc := range []struct {
		stage, claimed string
		setup          func(*testing.T) *env
		args           map[string]any
	}{
		{"execute", flow.EvSliceClaimed, clienv.NewBriefEnv, map[string]any{"slice": "I1.1"}},
		{"plan", flow.EvPlanClaimed, func(t *testing.T) *env { e := clienv.NewEnv(t); clienv.SeedPlanning(e); return e }, map[string]any{"stage": "plan", "item": "I1"}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			e := tc.setup(t)
			deps := e.Deps()
			deps.HTTP = &http.Client{Transport: &briefFailureTransport{next: e.HTTP.Transport}}
			p := clienv.StartMCP(t, deps, clienv.MCPArgs("agent", "--runner", "laptop")...)
			p.Fails("next_work", tc.args, "run R1 claimed", "but its brief could not be read", "get_brief with run_id R1")
			board := e.Board()
			if len(board.Runs)+len(board.PlanRuns) != 1 {
				t.Fatalf("open runs: %+v %+v", board.Runs, board.PlanRuns)
			}
			var b struct {
				Claim struct {
					RunID string `json:"run_id"`
				} `json:"claim"`
			}
			if p.OK("get_brief", map[string]any{"run_id": "R1"}, &b); b.Claim.RunID != "R1" {
				t.Fatalf("get_brief: %+v", b)
			}
			if n := countKind(clienv.RunEventKinds(e, "R1"), tc.claimed); n != 1 {
				t.Fatalf("%d %s events, want 1", n, tc.claimed)
			}
			if board := e.Board(); len(board.Runs)+len(board.PlanRuns) != 1 {
				t.Fatal("get_brief took another slot")
			}
			p.OK("drop_work", map[string]any{"run_id": "R1"}, nil)
			if run := clienv.RunRecord(e, "R1"); !run.Closed || run.ClosedReason != flow.CloseReleased {
				t.Fatalf("drop: %+v", run)
			}
		})
	}
}

// heartbeatCounter counts the heartbeat requests sent for each run. While a test holds gate, heartbeats wait.
type heartbeatCounter struct {
	next   http.RoundTripper
	gate   sync.Mutex
	mu     sync.Mutex
	counts map[string]int
}

func countHeartbeats(next http.RoundTripper) *heartbeatCounter {
	return &heartbeatCounter{next: next, counts: map[string]int{}}
}

func (hc *heartbeatCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	id, ok := strings.CutPrefix(r.URL.Path, "/v1/runs/")
	if id, isHeartbeat := strings.CutSuffix(id, "/heartbeat"); ok && isHeartbeat && r.Method == http.MethodPost {
		hc.gate.Lock()
		defer hc.gate.Unlock()
		hc.mu.Lock()
		hc.counts[id]++
		hc.mu.Unlock()
	}
	return hc.next.RoundTrip(r)
}

func (hc *heartbeatCounter) count(id string) int {
	hc.mu.Lock()
	defer hc.mu.Unlock()
	return hc.counts[id]
}

// assertNoMoreHeartbeats fails if more than slack heartbeats for id follow the count at the call.
func (hc *heartbeatCounter) assertNoMoreHeartbeats(t *testing.T, id string, slack int, after string) {
	t.Helper()
	n := hc.count(id)
	time.Sleep(150 * time.Millisecond)
	if got := hc.count(id); got > n+slack {
		t.Fatalf("%d heartbeats for %s after %s, want at most %d", got-n, id, after, slack)
	}
}

func TestMCPTerminalToolsStopRenewal(t *testing.T) {
	planning := func(t *testing.T) *env { e := clienv.NewEnv(t); clienv.SeedPlanning(e); return e }
	for _, tc := range []struct {
		tool  string
		setup func(*testing.T) *env
		claim map[string]any
		args  map[string]any
	}{
		{"submit_work", clienv.NewBriefEnv, map[string]any{"slice": "I1.1"}, map[string]any{"run_id": "R1", "branch": "acme/export"}},
		{"drop_work", clienv.NewBriefEnv, map[string]any{"slice": "I1.1"}, map[string]any{"run_id": "R1"}},
		{"ask_human", clienv.NewBriefEnv, map[string]any{"slice": "I1.1"}, map[string]any{"run_id": "R1", "type": "answer", "question": "CSV or JSON?"}},
		{"propose_plan", planning, map[string]any{"stage": "plan", "item": "I1"},
			map[string]any{"run_id": "R1", "slices": []map[string]any{{"title": "Export CSV", "repo": "acme/app"}}}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			e := tc.setup(t)
			deps := e.Deps()
			counter := countHeartbeats(e.HTTP.Transport)
			deps.HTTP = &http.Client{Transport: counter}
			p := clienv.StartMCP(t, deps, clienv.MCPArgs("agent", "--runner", "laptop", "--every", "20ms")...)
			p.OK("next_work", tc.claim, nil)
			clienv.WaitFor(t, func() bool { return counter.count("R1") >= 2 })
			p.OK(tc.tool, tc.args, nil)
			counter.assertNoMoreHeartbeats(t, "R1", 0, tc.tool)
			if run := clienv.RunRecord(e, "R1"); !run.Closed {
				t.Fatalf("%s left the run open: %+v", tc.tool, run)
			}
			if code := p.Close(); code != 0 {
				t.Fatal(code, p.Stderr.String())
			}
		})
	}
}

func TestMCPLeaseLifecycle(t *testing.T) {
	clock := clienv.NewRunClock()
	e := clienv.NewBriefEnvWithClock(t, clock)
	deps := e.Deps()
	counter := countHeartbeats(e.HTTP.Transport)
	deps.HTTP = &http.Client{Transport: counter}
	p := clienv.StartMCP(t, deps, clienv.MCPArgs("agent", "--runner", "laptop", "--every", "20ms")...)
	p.OK("next_work", map[string]any{"slice": "I1.1"}, nil)
	clienv.WaitFor(t, func() bool { return counter.count("R1") >= 2 })

	// The tracker closes the held run itself; renewal stops after the heartbeat that learns of it.
	counter.gate.Lock()
	clock.Advance(16 * time.Minute)
	e.OK("pat", "tick")
	if run := clienv.RunRecord(e, "R1"); !run.Closed || run.ClosedReason != flow.CloseLeaseExpired {
		counter.gate.Unlock()
		t.Fatalf("lease did not expire: %+v", run)
	}
	expired := counter.count("R1")
	counter.gate.Unlock()
	clienv.WaitFor(t, func() bool { return strings.Contains(p.Stderr.String(), "run R1 is closed; stopped renewing") })
	if got := counter.count("R1"); got > expired+1 {
		t.Fatalf("%d heartbeats after the tracker closed the run, want at most 1", got-expired)
	}
	counter.assertNoMoreHeartbeats(t, "R1", 0, "the conflict")

	p.OK("next_work", map[string]any{"slice": "I1.2"}, nil)
	clienv.WaitFor(t, func() bool { return counter.count("R2") >= 1 })
	if code := p.Close(); code != 0 {
		t.Fatal(code, p.Stderr.String())
	}
	disconnected := clienv.RunEventKinds(e, "R2")
	counter.assertNoMoreHeartbeats(t, "R2", 0, "disconnect")
	if after := clienv.RunEventKinds(e, "R2"); !slices.Equal(disconnected, after) || countKind(after, flow.EvRunClosed) != 0 {
		t.Fatalf("disconnect renewed, dropped or replayed: %v", after)
	}
	if run := clienv.RunRecord(e, "R2"); run.Closed {
		t.Fatalf("disconnect closed the run: %+v", run)
	}

	clock.Advance(16 * time.Minute)
	e.OK("pat", "tick")
	if run := clienv.RunRecord(e, "R2"); !run.Closed || run.ClosedReason != flow.CloseLeaseExpired {
		t.Fatalf("lease did not expire: %+v", run)
	}
	var next struct {
		Claim   struct{ RunID, SliceID string }
		History struct {
			Reason string `json:"reason"`
		} `json:"history"`
	}
	if err := json.Unmarshal([]byte(e.OK("other", "next", "--runner", "other", "--json")), &next); err != nil {
		t.Fatal(err)
	}
	if next.History.Reason != flow.ResumeLeaseExpired {
		t.Fatalf("abandoned slice was not claimable as expired: %+v", next)
	}
	p.AssertProtocolStdout()
}

type recordedRequest struct{ path, auth string }

type credentialServer struct {
	url, userToken, refreshToken string
	mu                           sync.Mutex
	requests                     []recordedRequest
	// echo, while set, makes every request fail with a tracker error quoting each credential the server has seen.
	echo atomic.Pointer[string]
	// echoKeys, while set, makes run briefs answer with each credential the server has seen as a JSON object key.
	echoKeys atomic.Pointer[string]
	// before, while set, runs before the tracker serves each request.
	before atomic.Pointer[func(*http.Request)]
}

func (cs *credentialServer) recorded() []recordedRequest {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return slices.Clone(cs.requests)
}

func (cs *credentialServer) auth(match func(path string) bool) []string {
	var out []string
	for _, r := range cs.recorded() {
		if match(r.path) {
			out = append(out, r.auth)
		}
	}
	return out
}

func newCredentialServer(t *testing.T) *credentialServer {
	t.Helper()
	ctx := t.Context()
	events := store.NewMemory()
	eng, err := flow.NewEngine(ctx, flow.DefaultConfig(), events, nil)
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(eng.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}}))
	must(eng.StartPlan(ctx, "pat", "", "", "I1"))
	must(eng.ProposePlan(ctx, "planner", "", "I1", []flow.SliceSpec{{Title: "Example", Repo: "acme/app"}}, ""))
	must(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	issuer := oidctest.New(t)
	cs := &credentialServer{refreshToken: "example-refresh-0123456789"}
	cs.userToken = oidctest.Sign(t, "RS256", "first", map[string]any{
		"iss": issuer.URL, "aud": "metronome", "exp": time.Now().Add(time.Hour).Unix(), "sub": "pat-id", "preferred_username": "pat",
	})
	issuer.Token = func(url.Values) map[string]any {
		return map[string]any{"access_token": cs.userToken, "refresh_token": cs.refreshToken, "expires_in": 3600}
	}
	svc := api.NewService(api.AuthOptions{Authenticator: oidc.Issuers{issuer.URL: {
		Keys: &oidc.KeySet{Issuer: issuer.URL}, Audience: "metronome", Mapping: oidc.Mapping{Claim: "preferred_username"},
	}}, Config: api.AuthConfig{Issuer: issuer.URL, ClientID: "example-cli", CLIToken: "access_token"}})
	svc.Ready(eng, events)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cs.mu.Lock()
		cs.requests = append(cs.requests, recordedRequest{r.URL.Path, r.Header.Get("Authorization")})
		var seen []string
		for _, req := range cs.requests {
			if req.auth != "" && !slices.Contains(seen, req.auth) {
				seen = append(seen, req.auth)
			}
		}
		cs.mu.Unlock()
		if extra := cs.echo.Load(); extra != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(flow.Error{Code: "unavailable", Message: "echo " + strings.Join(append(seen, *extra), " | ")})
			return
		}
		if extra := cs.echoKeys.Load(); extra != nil && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/brief") {
			keys := map[string]any{}
			for _, key := range append(seen, *extra) {
				keys[key] = "x"
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"claim": map[string]any{"run_id": "R1"}, "nested": []any{keys}, "top": keys})
			return
		}
		if before := cs.before.Load(); before != nil {
			(*before)(r)
		}
		svc.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cs.url = server.URL
	return cs
}

func TestMCPStdioUsesServerAndCredentials(t *testing.T) {
	for _, mode := range []string{"token", "token-none", "cached", "none"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("METRONOME_ACTOR", "")
			t.Setenv("METRONOME_RUN_TOKEN", "")
			t.Setenv("METRONOME_RUNNER", "")
			t.Setenv("METRONOME_CREDENTIALS", "")
			cs := newCredentialServer(t)
			unused := newCredentialServer(t)
			deps := cli.Deps{ConfigDir: t.TempDir()}
			t.Setenv("METRONOME_TOKEN", cs.userToken)
			switch mode {
			case "cached":
				t.Setenv("METRONOME_TOKEN", "")
				login := deps
				login.Wait = func(context.Context, time.Duration) error { return nil }
				login.OpenBrowser = func(string) error { return nil }
				var output bytes.Buffer
				if code := cli.RunWithDeps(t.Context(), []string{"login", "--server", cs.url}, &output, &output, login); code != 0 {
					t.Fatalf("device sign-in failed: %s", output.String())
				}
			case "token-none":
				// METRONOME_CREDENTIALS=none only skips the login cache; an explicit token still wins.
				t.Setenv("METRONOME_CREDENTIALS", "none")
			case "none":
				t.Setenv("METRONOME_TOKEN", "")
				t.Setenv("METRONOME_CREDENTIALS", "none")
			}
			p := clienv.StartMCP(t, deps, "--server", cs.url, "mcp", "--runner", "example", "--every", "20ms")
			bearer := "Bearer " + cs.userToken
			if mode == "none" {
				p.Fails("list_work", nil, "sign-in required", "metronome login")
				p.Fails("next_work", nil, "sign-in required")
				for _, r := range cs.recorded() {
					if r.auth != "" {
						t.Fatalf("METRONOME_CREDENTIALS=none sent a bearer to %s", r.path)
					}
				}
			} else {
				p.OK("list_work", nil, nil)
				var claimed clienv.MCPBrief
				p.OK("next_work", nil, &claimed)
				if claimed.Brief.Claim.RunID != "R1" {
					t.Fatalf("claim: %+v", claimed)
				}
				clienv.WaitFor(t, func() bool {
					return len(cs.auth(func(path string) bool { return path == "/v1/runs/R1/heartbeat" })) >= 1
				})
				p.OK("report", map[string]any{"run_id": "R1", "note": "example"}, nil)
				p.OK("get_brief", map[string]any{"run_id": "R1"}, nil)
				p.OK("submit_work", map[string]any{"run_id": "R1", "branch": "example/branch"}, nil)
				for _, r := range cs.recorded() {
					runScoped := r.path == "/v1/runs/R1/brief" || r.path == "/v1/runs/R1/submit"
					switch {
					case r.path == "/v1/board" || r.path == "/v1/claims" || r.path == "/v1/runs/R1/history":
						if r.auth != bearer {
							t.Fatalf("%s sent %.20q, want the user's bearer", r.path, r.auth)
						}
					case runScoped:
						if !strings.HasPrefix(r.auth, "Bearer mrt_R1_") {
							t.Fatalf("%s did not send the run token", r.path)
						}
					}
				}
				heartbeats := cs.auth(func(path string) bool { return path == "/v1/runs/R1/heartbeat" })
				if !slices.Contains(heartbeats, bearer) || !slices.ContainsFunc(heartbeats, func(a string) bool { return strings.HasPrefix(a, "Bearer mrt_R1_") }) {
					t.Fatal("want renewal with the user's bearer and the report with the run token")
				}
			}
			if code := p.Close(); code != 0 {
				t.Fatalf("exit %d: %s", code, p.Stderr.String())
			}
			p.AssertProtocolStdout()
			if len(unused.recorded()) != 0 {
				t.Fatal("requests reached a server other than --server")
			}
			outputs := append([]string{p.Stdout.String(), p.Stderr.String()}, p.Results...)
			for _, output := range outputs {
				if strings.Contains(output, cs.userToken) || strings.Contains(output, cs.refreshToken) || strings.Contains(output, "mrt_") || flow.HoldsRunToken(output) {
					t.Fatalf("credential in tool output or diagnostics: %.200s", output)
				}
			}
		})
	}
}

func TestMCPClaimReplayKeepsRunTokenCurrent(t *testing.T) {
	t.Setenv("METRONOME_ACTOR", "")
	t.Setenv("METRONOME_RUN_TOKEN", "")
	t.Setenv("METRONOME_RUNNER", "")
	t.Setenv("METRONOME_CREDENTIALS", "")
	cs := newCredentialServer(t)
	t.Setenv("METRONOME_TOKEN", cs.userToken)
	p := clienv.StartMCP(t, cli.Deps{ConfigDir: t.TempDir()}, "--server", cs.url, "mcp", "--runner", "example")
	var first, replay clienv.MCPBrief
	p.OK("next_work", map[string]any{"request_id": "claim-1"}, &first)
	p.OK("next_work", map[string]any{"request_id": "claim-1"}, &replay)
	if first.Brief.Claim.RunID != "R1" || replay.Brief.Claim.RunID != "R1" {
		t.Fatalf("replay claimed other work: %+v then %+v", first, replay)
	}
	p.OK("report", map[string]any{"run_id": "R1", "note": "after replay"}, nil)
	p.OK("drop_work", map[string]any{"run_id": "R1"}, nil)
	if code := p.Close(); code != 0 {
		t.Fatalf("exit %d: %s", code, p.Stderr.String())
	}
}

func TestMCPConcurrentDuplicateClaimsKeepNewestToken(t *testing.T) {
	for _, finish := range []string{"submit", "drop"} {
		t.Run(finish, func(t *testing.T) {
			t.Setenv("METRONOME_ACTOR", "")
			t.Setenv("METRONOME_RUN_TOKEN", "")
			t.Setenv("METRONOME_RUNNER", "")
			t.Setenv("METRONOME_CREDENTIALS", "")
			cs := newCredentialServer(t)
			t.Setenv("METRONOME_TOKEN", cs.userToken)
			// The first claim's brief read is slow, so without serialization the replay would hold its token first.
			claimed := make(chan struct{})
			var slowed atomic.Bool
			before := func(r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/runs/R1/history" && slowed.CompareAndSwap(false, true) {
					close(claimed)
					time.Sleep(500 * time.Millisecond)
				}
			}
			cs.before.Store(&before)
			p := clienv.StartMCP(t, cli.Deps{ConfigDir: t.TempDir()}, "--server", cs.url, "mcp", "--runner", "example")
			type outcome struct {
				res *mcp.CallToolResult
				err error
			}
			results := make(chan outcome, 2)
			claim := func() {
				res, err := p.Session.CallTool(context.Background(), &mcp.CallToolParams{Name: "next_work", Arguments: map[string]any{"request_id": "claim-1"}})
				results <- outcome{res, err}
			}
			go claim()
			<-claimed
			go claim()
			for range 2 {
				o := <-results
				if o.err != nil {
					t.Fatalf("next_work: %v", o.err)
				}
				text := o.res.Content[0].(*mcp.TextContent).Text
				var b clienv.MCPBrief
				if o.res.IsError || json.Unmarshal([]byte(text), &b) != nil || b.Brief.Claim.RunID != "R1" {
					t.Fatalf("duplicate claim: %s", text)
				}
			}
			p.OK("report", map[string]any{"run_id": "R1", "note": "after concurrent replay"}, nil)
			if finish == "submit" {
				p.OK("submit_work", map[string]any{"run_id": "R1", "branch": "acme/example"}, nil)
			} else {
				p.OK("drop_work", map[string]any{"run_id": "R1"}, nil)
			}
			if code := p.Close(); code != 0 {
				t.Fatalf("exit %d: %s", code, p.Stderr.String())
			}
			p.AssertProtocolStdout()
		})
	}
}

func TestMCPRedactsEchoedCredentials(t *testing.T) {
	for _, mode := range []string{"token", "cached"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("METRONOME_ACTOR", "")
			t.Setenv("METRONOME_RUN_TOKEN", "")
			t.Setenv("METRONOME_RUNNER", "")
			t.Setenv("METRONOME_CREDENTIALS", "")
			cs := newCredentialServer(t)
			deps := cli.Deps{ConfigDir: t.TempDir()}
			t.Setenv("METRONOME_TOKEN", cs.userToken)
			// The CLI only knows the refresh token when it signed in itself.
			extra := "no refresh token"
			if mode == "cached" {
				t.Setenv("METRONOME_TOKEN", "")
				login := deps
				login.Wait = func(context.Context, time.Duration) error { return nil }
				login.OpenBrowser = func(string) error { return nil }
				var output bytes.Buffer
				if code := cli.RunWithDeps(t.Context(), []string{"login", "--server", cs.url}, &output, &output, login); code != 0 {
					t.Fatalf("device sign-in failed: %s", output.String())
				}
				extra = cs.refreshToken
			}
			p := clienv.StartMCP(t, deps, "--server", cs.url, "mcp", "--runner", "example", "--every", "20ms")
			p.OK("next_work", nil, nil)
			p.OK("report", map[string]any{"run_id": "R1", "note": "example"}, nil)
			cs.echo.Store(&extra)
			p.Fails("list_work", nil, "echo Bearer [", " | Bearer [")
			p.Fails("report", map[string]any{"run_id": "R1", "note": "example"}, "echo Bearer [", " | Bearer [")
			clienv.WaitFor(t, func() bool {
				return strings.Contains(p.Stderr.String(), "renew R1: unavailable: echo Bearer [REDACTED]")
			})
			cs.echo.Store(nil)
			cs.echoKeys.Store(&extra)
			if text := p.OK("get_brief", map[string]any{"run_id": "R1"}, nil); !strings.Contains(text, `"Bearer [REDACTED]":"x"`) {
				t.Fatalf("brief keys not redacted: %.300s", text)
			}
			cs.echoKeys.Store(nil)
			p.OK("drop_work", map[string]any{"run_id": "R1"}, nil)
			if code := p.Close(); code != 0 {
				t.Fatalf("exit %d: %s", code, p.Stderr.String())
			}
			p.AssertProtocolStdout()
			for _, output := range append([]string{p.Stdout.String(), p.Stderr.String()}, p.Results...) {
				if strings.Contains(output, cs.userToken) || strings.Contains(output, cs.refreshToken) || strings.Contains(output, "mrt_") || flow.HoldsRunToken(output) {
					t.Fatalf("echoed credential in tool output or diagnostics: %.300s", output)
				}
			}
		})
	}
}

func TestMCPListWorkGroups(t *testing.T) {
	t.Setenv("METRONOME_RUNNER", "")
	e := clienv.NewEnv(t)
	e.OK("pat", "workstream", "create", "billing")
	e.OK("sam", "workstream", "create", "search")
	e.OK("pat", "workstream", "set", "billing", "--groups", "Platform,pat")
	e.OK("sam", "workstream", "set", "search", "--groups", "platform")
	e.OK("pat", "backlog", "sync", "--workstream", "billing", e.File("billing.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Billing task", Owner: "pat"}}}))
	e.OK("sam", "backlog", "sync", "--workstream", "search", e.File("search.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-2", Title: "Search task", Owner: "sam"}}}))
	e.OK("operator", "backlog", "sync", "--workstream", "default", e.File("default.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-3", Title: "Default task", Owner: "lee"}}}))

	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	type workResult struct {
		Workstreams []struct {
			Name   string   `json:"name"`
			Groups []string `json:"groups"`
		} `json:"workstreams"`
		Items []struct {
			Ref        string `json:"ref"`
			Workstream string `json:"workstream"`
		} `json:"items"`
	}

	var all workResult
	p.OK("list_work", nil, &all)
	byName := map[string][]string{}
	for _, ws := range all.Workstreams {
		byName[ws.Name] = ws.Groups
	}
	if !slices.Equal(byName["billing"], []string{"pat", "platform"}) || !slices.Equal(byName["search"], []string{"platform"}) || len(byName["default"]) != 0 {
		t.Fatalf("unexpected groups in unfiltered list_work: %+v", all.Workstreams)
	}

	var patGroup workResult
	p.OK("list_work", map[string]any{"group": "pat"}, &patGroup)
	if len(patGroup.Workstreams) != 1 || patGroup.Workstreams[0].Name != "billing" || !slices.Equal(patGroup.Workstreams[0].Groups, []string{"pat", "platform"}) ||
		len(patGroup.Items) != 1 || patGroup.Items[0].Ref != "ACME-1" {
		t.Fatalf("unexpected pat group list_work: %+v", patGroup)
	}

	var platformGroup workResult
	p.OK("list_work", map[string]any{"group": "Platform"}, &platformGroup)
	if len(platformGroup.Workstreams) != 2 || platformGroup.Workstreams[0].Name != "billing" || platformGroup.Workstreams[1].Name != "search" || len(platformGroup.Items) != 2 {
		t.Fatalf("unexpected platform group list_work: %+v", platformGroup)
	}

	var matchingIntersection workResult
	p.OK("list_work", map[string]any{"workstream": "billing", "group": "platform"}, &matchingIntersection)
	if len(matchingIntersection.Workstreams) != 1 || matchingIntersection.Workstreams[0].Name != "billing" || len(matchingIntersection.Items) != 1 || matchingIntersection.Items[0].Ref != "ACME-1" {
		t.Fatalf("unexpected matching intersection list_work: %+v", matchingIntersection)
	}

	var disjointIntersection workResult
	p.OK("list_work", map[string]any{"workstream": "search", "group": "pat"}, &disjointIntersection)
	if len(disjointIntersection.Workstreams) != 0 || len(disjointIntersection.Items) != 0 {
		t.Fatalf("unexpected disjoint intersection list_work: %+v", disjointIntersection)
	}

	p.Fails("list_work", map[string]any{"workstream": "unknown", "group": "platform"}, "unknown workstream")
	p.Fails("list_work", map[string]any{"group": "bad/group"}, "invalid group")

	if code := p.Close(); code != 0 {
		t.Fatalf("exit %d: %s", code, p.Stderr.String())
	}
}
