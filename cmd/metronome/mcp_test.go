package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/buildinfo"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMain runs the real main when the test binary is started as a child process.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "serve-environment-probe" {
		if err := writeServeEnvironmentProbe(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("METRONOME_TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

type syncBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

func TestMCPOverProcessStdio(t *testing.T) {
	ctx := t.Context()
	events := store.NewMemory()
	eng, err := flow.NewEngine(ctx, flow.DefaultConfig(), events, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func() (flow.Result, error){
		func() (flow.Result, error) {
			return eng.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}})
		},
		func() (flow.Result, error) { return eng.StartPlan(ctx, "pat", "", "", "I1") },
		func() (flow.Result, error) {
			return eng.ProposePlan(ctx, "planner", "", "I1", []flow.SliceSpec{{Title: "Example", Repo: "acme/app"}}, "")
		},
		func() (flow.Result, error) { return eng.ApprovePlan(ctx, "pat", "", "I1", nil) },
	} {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	issuer := oidctest.New(t)
	token := oidctest.Sign(t, "RS256", "first", map[string]any{
		"iss": issuer.URL, "aud": "metronome", "exp": time.Now().Add(time.Hour).Unix(), "sub": "pat-id", "preferred_username": "pat",
	})
	issuer.Token = func(url.Values) map[string]any { return map[string]any{"access_token": token, "expires_in": 3600} }
	svc := api.NewService(api.AuthOptions{Authenticator: oidc.Issuers{issuer.URL: {
		Keys: &oidc.KeySet{Issuer: issuer.URL}, Audience: "metronome", Mapping: oidc.Mapping{Claim: "preferred_username"},
	}}, Config: api.AuthConfig{Issuer: issuer.URL, ClientID: "example-cli", CLIToken: "access_token"}})
	svc.Ready(eng, events)
	var mu sync.Mutex
	var auths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		svc.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	cmd := exec.CommandContext(ctx, os.Args[0], "--server", server.URL, "mcp", "--runner", "example")
	home := t.TempDir()
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "METRONOME_") || strings.HasPrefix(v, "HOME=") || strings.HasPrefix(v, "XDG_CONFIG_HOME=")
	})
	cmd.Env = append(cmd.Env, "METRONOME_TEST_RUN_MAIN=1", "METRONOME_TOKEN="+token, "HOME="+home, "XDG_CONFIG_HOME="+home)
	var stdout, stderr syncBuffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	childOut, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := struct {
		io.Reader
		io.Closer
	}{io.TeeReader(childOut, &stdout), childOut}
	client := mcp.NewClient(&mcp.Implementation{Name: "example-agent", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: reader, Writer: stdin}, nil)
	if err != nil {
		t.Fatalf("connect: %v; stderr: %s", err, stderr.String())
	}
	if got, want := session.InitializeResult().ServerInfo.Version, buildinfo.Get().Version; got != want {
		t.Fatalf("server version = %q, want %q", got, want)
	}
	var results []string
	call := func(name string, args map[string]any) string {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		data, _ := json.Marshal(res)
		results = append(results, string(data))
		if res.IsError {
			t.Fatalf("%s failed: %s", name, data)
		}
		return string(data)
	}
	call("list_work", nil)
	if claimed := call("next_work", nil); !strings.Contains(claimed, `"run_id":"R1"`) {
		t.Fatalf("claim: %s", claimed)
	}
	call("report", map[string]any{"run_id": "R1", "note": "example"})
	call("drop_work", map[string]any{"run_id": "R1"})
	_ = session.Close()

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("metronome mcp exited with %v; stderr: %s", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("metronome mcp did not exit when stdin closed")
	}

	out := stdout.String()
	if out == "" {
		t.Fatal("no protocol frames on stdout")
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil || frame["jsonrpc"] != "2.0" {
			t.Fatalf("stdout line is not a JSON-RPC frame: %q", line)
		}
	}
	mu.Lock()
	sawBearer := slices.Contains(auths, "Bearer "+token)
	mu.Unlock()
	if !sawBearer {
		t.Fatal("the server never saw the user's bearer from METRONOME_TOKEN")
	}
	for _, output := range append([]string{out, stderr.String()}, results...) {
		if strings.Contains(output, token) || strings.Contains(output, "mrt_") || flow.HoldsRunToken(output) {
			t.Fatalf("credential in protocol output, diagnostics or tool results: %.300s", output)
		}
	}
}

func TestMCPToolSurfaceOverProcessStdio(t *testing.T) {
	read := []string{"ask_human", "decide_refine", "dispatcher_status", "drop_work", "get_brief", "get_feature_flag", "get_item", "get_planned_release", "list_advisors", "list_collaborators", "list_dispatchers", "list_planned_releases", "list_publishers", "list_route", "list_runners", "list_work", "my_inbox", "next_work", "preview_take_back_handoff", "propose_plan", "renew", "report", "submit_work", "get_cycle_times", "get_my_settings", "get_run", "get_run_history", "get_workstream_readiness", "list_access_requests", "list_finished", "list_members", "list_owners", "list_skills", "list_sources", "list_unroutable_prs"}
	for _, mode := range []string{"default", "runner", "write"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			args := []string{"mcp"}
			want := slices.Clone(read)
			switch mode {
			case "runner":
				args = append(args, "--runner", "example")
			case "write":
				args = append(args, "--write")
				want = append(want, "add_collaborator", "remove_collaborator", "answer_ask", "accept_recommendation", "attach_recommendation", "approve_plan", "ask_question", "assign_runner", "change_owner", "drop_plan", "drop_slice",
					"finish_release", "fix_deploy", "fix_forward_release", "hand_off", "merge_pr", "record_deploy", "record_outcome_link", "revise_criteria", "send_back_plan", "sign_off_release", "start_plan", "take_back_handoff", "unassign_runner")
				want = append(want, "list_proposals", "get_proposal", "list_rules", "propose_action", "confirm_proposal", "decline_proposal", "withdraw_proposal", "add_rule", "remove_rule", "share_rule", "unshare_rule", "copy_rule")
				want = append(want, "add_dispatcher", "set_dispatcher", "set_feature_flag", "remove_dispatcher", "pause_dispatcher", "resume_dispatcher")
				want = append(want, "add_publisher", "set_publisher", "remove_publisher", "pause_publisher", "resume_publisher", "add_advisor", "set_advisor", "remove_advisor", "pause_advisor", "resume_advisor")
				want = append(want, "add_route", "set_route", "remove_route", "pause_route", "resume_route")
				want = append(want, "set_intentional_wait", "clear_intentional_wait", "report_feature_flag_rolled_out")
				want = append(want, "create_planned_release", "join_planned_release", "report_rollout_step", "advance_rollout", "resume_rollout", "sign_off_planned_release", "propose_release")
				want = append(want, "set_workstream_limits", "set_workstream_inherit", "set_workstream_adopt_label", "set_workstream_run_as", "set_workstream_owner_on_claim", "set_workstream_plan_auto_start", "set_workstream_rank_confirm_above", "set_workstream_refine_confirm_above", "set_workstream_notify", "set_workstream_flow_health", "set_workstream_branch_check", "set_workstream_recommendation", "set_workstream_merge", "set_workstream_plan_gate", "set_workstream_release", "set_workstream_review", "set_workstream_routing", "set_workstream_repos", "set_workstream_groups", "set_workstream_stages", "create_workstream", "archive_workstream", "unarchive_workstream", "add_owner", "remove_owner", "add_member", "remove_member", "request_access", "approve_access", "decline_access", "withdraw_access", "add_source", "set_source", "remove_source", "adopt_source_items", "retry_slice", "retry_slice_create", "retry_slice_creates", "veto_auto_merge", "clear_auto_merge_veto", "release_merge_hold", "lift_plan_hold", "decide_plan", "propose_item_plan", "start_refine", "accept_refine", "send_back_refine", "drop_refine", "rank_item", "confirm_rank", "react_to_finding", "record_criterion_evidence", "set_slack_notifications")
			}
			cmd := exec.CommandContext(ctx, os.Args[0], args...)
			cmd.Env = slices.DeleteFunc(os.Environ(), func(value string) bool { return strings.HasPrefix(value, "METRONOME_") })
			cmd.Env = append(cmd.Env, "METRONOME_TEST_RUN_MAIN=1", "METRONOME_CREDENTIALS=none")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = stdin.Close()
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
			}()
			client := mcp.NewClient(&mcp.Implementation{Name: "example-agent", Version: "1"}, nil)
			session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			result, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, tool := range result.Tools {
				got = append(got, tool.Name)
				if mode == "write" {
					if slices.Contains([]string{"list_proposals", "get_proposal", "list_rules", "list_dispatchers", "dispatcher_status", "get_feature_flag", "list_advisors", "list_publishers", "list_route", "list_runners", "list_planned_releases", "get_planned_release", "get_cycle_times", "get_my_settings", "get_run", "get_run_history", "get_workstream_readiness", "list_access_requests", "list_finished", "list_members", "list_owners", "list_skills", "list_sources", "list_unroutable_prs"}, tool.Name) && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
						t.Errorf("%s is not annotated read-only", tool.Name)
					}
					continue
				}
				for _, banned := range []string{"approve", "merge", "answer", "assign", "limit", "exec", "http", "command", "release_done", "tick"} {
					if strings.Contains(tool.Name, banned) {
						t.Errorf("tool %s exposes %s", tool.Name, banned)
					}
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("tools: %v, want %v", got, want)
			}
		})
	}
}
