package climcp_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type recordedRequests struct {
	mu       sync.Mutex
	requests []string
}

func (r *recordedRequests) record(env *clienv.Env) {
	transport := env.HTTP.Transport
	env.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		r.mu.Lock()
		r.requests = append(r.requests, req.Method+" "+req.URL.EscapedPath())
		r.mu.Unlock()
		return transport.RoundTrip(req)
	})
}

func (r *recordedRequests) posts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var posts []string
	for _, request := range r.requests {
		if strings.HasPrefix(request, http.MethodPost+" ") {
			posts = append(posts, request)
		}
	}
	return posts
}

func (r *recordedRequests) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

func routeToolEnv(t *testing.T) (*clienv.Env, *flow.Engine) {
	t.Helper()
	env, engine := clienv.NewDispatcherEnv(t)
	clienv.ApprovedItem(env, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat"}, []flow.SliceSpec{{Title: "Export API", Repo: "acme/app"}})
	return env, engine
}

func TestMCPRouteReadToolsOnlyGet(t *testing.T) {
	env, engine := routeToolEnv(t)
	env.OK("pat", "next", "--runner", "laptop", "--json")
	var runID string
	engine.View(func(st *flow.State) {
		for id := range st.Runs {
			runID = id
		}
	})
	if runID == "" {
		t.Fatal("fixture has no run")
	}
	var recorded recordedRequests
	recorded.record(env)
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat")...)
	tools, err := peer.Session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string]map[string]any{
		"list_finished":            {"workstream": "default", "how": "merged", "limit": 5},
		"get_cycle_times":          {"workstream": "default"},
		"get_workstream_readiness": {"workstream": "default"},
		"list_owners":              {"workstream": "default"},
		"list_members":             {"workstream": "default"},
		"list_access_requests":     {"workstream": "default"},
		"list_sources":             {"workstream": "default"},
		"get_my_settings":          {},
		"get_run":                  {"run_id": runID},
		"get_run_history":          {"run_id": runID},
		"list_skills":              {},
		"list_unroutable_prs":      {"limit": 10},
	}
	for _, tool := range tools.Tools {
		if _, ok := reads[tool.Name]; ok && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Errorf("%s is not annotated read-only", tool.Name)
		}
	}
	for name, args := range reads {
		if _, isErr := peer.Call(name, args); isErr && name != "get_my_settings" {
			t.Errorf("%s(%v) failed", name, args)
		}
	}
	var owners struct {
		Owners []string `json:"owners"`
	}
	peer.OK("list_owners", map[string]any{"workstream": "default"}, &owners)
	if !slices.Equal(owners.Owners, []string{"pat"}) {
		t.Fatalf("owners = %v", owners.Owners)
	}
	peer.Fails("list_owners", map[string]any{"workstream": "bad/name"}, "invalid workstream name")
	peer.Fails("get_run", map[string]any{"run_id": " "}, "run_id is required")
	for _, request := range recorded.all() {
		if !strings.HasPrefix(request, http.MethodGet+" ") {
			t.Errorf("a read tool sent %s", request)
		}
	}
	if code := peer.Close(); code != 0 {
		t.Fatal(code, peer.Stderr.String())
	}
}

func TestMCPRouteWriteToolsPostTheirOwnRoute(t *testing.T) {
	ws := "/v1/workstreams/default"
	cases := []struct {
		tool string
		args map[string]any
		post string
	}{
		{"set_workstream_limits", map[string]any{"workstream": "default", "settings": map[string]any{"execute": 3}}, ws + "/limits"},
		{"set_workstream_inherit", map[string]any{"workstream": "default", "settings": map[string]any{"fields": []string{"review"}}}, ws + "/inherit"},
		{"set_workstream_adopt_label", map[string]any{"workstream": "default", "settings": map[string]any{"label": "adopt"}}, ws + "/adopt-label"},
		{"set_workstream_run_as", map[string]any{"workstream": "default", "settings": map[string]any{"run_as": "bot"}}, ws + "/run-as"},
		{"set_workstream_owner_on_claim", map[string]any{"workstream": "default", "settings": map[string]any{"owner_on_claim": "keep"}}, ws + "/owner-on-claim"},
		{"set_workstream_plan_auto_start", map[string]any{"workstream": "default", "settings": map[string]any{"plan_auto_start": true}}, ws + "/plan-auto-start"},
		{"set_workstream_rank_confirm_above", map[string]any{"workstream": "default", "settings": map[string]any{"confirm_above": 2}}, ws + "/rank-confirm-above"},
		{"set_workstream_refine_confirm_above", map[string]any{"workstream": "default", "settings": map[string]any{"confirm_above": 2}}, ws + "/refine-confirm-above"},
		{"set_workstream_notify", map[string]any{"workstream": "default", "settings": map[string]any{"targets": []any{}}}, ws + "/notify"},
		{"set_workstream_flow_health", map[string]any{"workstream": "default", "settings": map[string]any{}}, ws + "/flow-health"},
		{"set_workstream_branch_check", map[string]any{"workstream": "default", "settings": map[string]any{}}, ws + "/branch-check"},
		{"set_workstream_merge", map[string]any{"workstream": "default", "settings": map[string]any{}}, ws + "/merge"},
		{"set_workstream_plan_gate", map[string]any{"workstream": "default", "settings": map[string]any{"approval": "always"}}, ws + "/plan-gate"},
		{"set_workstream_release", map[string]any{"workstream": "default", "settings": map[string]any{}}, ws + "/release"},
		{"set_workstream_review", map[string]any{"workstream": "default", "settings": map[string]any{}}, ws + "/review"},
		{"set_workstream_repos", map[string]any{"workstream": "default", "settings": map[string]any{"repos": []string{"acme/app"}}}, ws + "/repos"},
		{"set_workstream_groups", map[string]any{"workstream": "default", "settings": map[string]any{"groups": []string{"team"}}}, ws + "/groups"},
		{"set_workstream_stages", map[string]any{"workstream": "default", "settings": map[string]any{"stages": []string{}, "stage_skips": []any{}}}, ws + "/stages"},
		{"create_workstream", map[string]any{"name": "example"}, "/v1/workstreams"},
		{"archive_workstream", map[string]any{"workstream": "default"}, ws + "/archive"},
		{"unarchive_workstream", map[string]any{"workstream": "default"}, ws + "/unarchive"},
		{"add_owner", map[string]any{"workstream": "default", "actor": "sam"}, ws + "/owners/add"},
		{"remove_owner", map[string]any{"workstream": "default", "actor": "sam"}, ws + "/owners/remove"},
		{"add_member", map[string]any{"workstream": "default", "actor": "sam"}, ws + "/members/add"},
		{"remove_member", map[string]any{"workstream": "default", "actor": "sam"}, ws + "/members/remove"},
		{"request_access", map[string]any{"workstream": "default", "message": "please"}, ws + "/access/request"},
		{"approve_access", map[string]any{"workstream": "default", "request_id": "A1"}, ws + "/access/A1/approve"},
		{"decline_access", map[string]any{"workstream": "default", "request_id": "A1", "reason": "no"}, ws + "/access/A1/decline"},
		{"withdraw_access", map[string]any{"workstream": "default", "request_id": "A1"}, ws + "/access/A1/withdraw"},
		{"add_source", map[string]any{"workstream": "default", "name": "intake", "command": "backlog"}, ws + "/sources"},
		{"set_source", map[string]any{"workstream": "default", "name": "intake", "every": "10m"}, ws + "/sources/intake"},
		{"remove_source", map[string]any{"workstream": "default", "name": "intake"}, ws + "/sources/intake/remove"},
		{"adopt_source_items", map[string]any{"workstream": "default", "name": "intake", "refs": []string{"ACME-9"}, "dry_run": true}, ws + "/sources/intake/adopt"},
		{"retry_slice", map[string]any{"slice_id": "I1.1", "reason": "try again"}, "/v1/slices/I1.1/retry"},
		{"retry_slice_create", map[string]any{"slice_id": "I1.1", "reason": "try again"}, "/v1/slices/I1.1/retry-create"},
		{"veto_auto_merge", map[string]any{"slice_id": "I1.1", "reason": "wait"}, "/v1/slices/I1.1/auto-merge/veto"},
		{"clear_auto_merge_veto", map[string]any{"slice_id": "I1.1"}, "/v1/slices/I1.1/auto-merge/veto/clear"},
		{"release_merge_hold", map[string]any{"slice_id": "I1.1"}, "/v1/slices/I1.1/merge-hold/release"},
		{"lift_plan_hold", map[string]any{"item_id": "I1"}, "/v1/items/I1/plan/lift"},
		{"decide_plan", map[string]any{"item_id": "I1", "revision": 1, "decisions": []any{map[string]any{"decision": 1, "answer": "CSV"}}}, "/v1/items/I1/plan/decide"},
		{"propose_item_plan", map[string]any{"item_id": "I1", "slices": []any{map[string]any{"title": "Export API", "repo": "acme/app"}}}, "/v1/items/I1/plan/propose"},
		{"start_refine", map[string]any{"item_id": "I1"}, "/v1/refine/starts"},
		{"accept_refine", map[string]any{"item_id": "I1"}, "/v1/items/I1/refine-accept"},
		{"send_back_refine", map[string]any{"item_id": "I1", "reason": "unclear"}, "/v1/items/I1/refine-send-back"},
		{"drop_refine", map[string]any{"item_id": "I1"}, "/v1/items/I1/refine-drop"},
		{"rank_item", map[string]any{"item_id": "I1", "rank": 1, "reason": "urgent"}, "/v1/items/I1/rank"},
		{"confirm_rank", map[string]any{"item_id": "I1"}, "/v1/items/I1/rank/confirm"},
		{"react_to_finding", map[string]any{"item_id": "I1", "finding_id": "F1", "reaction": "useful"}, "/v1/items/I1/findings/F1/reaction"},
		{"record_criterion_evidence", map[string]any{"item_id": "I1", "criterion": "Exports records", "evidence": "tests pass", "source": "test"}, "/v1/criteria/evidence"},
		{"set_slack_notifications", map[string]any{"mode": "off"}, "/v1/me/settings/notify-slack"},
	}
	for _, test := range cases {
		t.Run(test.tool, func(t *testing.T) {
			env, engine := routeToolEnv(t)
			if strings.HasSuffix(test.tool, "_access") && test.tool != "request_access" {
				seedAccessRequest(t, engine)
			}
			var recorded recordedRequests
			recorded.record(env)
			var forms atomic.Int32
			options := clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) {
				forms.Add(1)
				if !strings.Contains(req.Params.Message, "Request: POST "+test.post+" ") {
					t.Errorf("confirmation does not show the request to %s:\n%s", test.post, req.Params.Message)
				}
			}, nil)
			peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs("operator", "--write")...)
			result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: test.tool, Arguments: test.args})
			if err != nil {
				t.Fatal(err)
			}
			if forms.Load() != 1 {
				t.Fatalf("forms shown: %d; result %+v", forms.Load(), result.Content)
			}
			if posts := recorded.posts(); !slices.Equal(posts, []string{"POST " + test.post}) {
				t.Fatalf("posts = %v, want only POST %s", posts, test.post)
			}
		})
	}
}

func TestMCPRouteWriteConfirmation(t *testing.T) {
	args := map[string]any{"workstream": "example", "settings": map[string]any{"execute": 7}}
	for _, variant := range []string{"accept", "decline", "stale", "no form", "non-owner", "archived"} {
		t.Run(variant, func(t *testing.T) {
			env, engine := routeToolEnv(t)
			clienv.MustDispatch(t)(engine.CreateWorkstream(t.Context(), "operator", "", "example", flow.PartialLimits{}))
			clienv.MustDispatch(t)(engine.AddOwner(t.Context(), "operator", "", "example", "pat"))
			var recorded recordedRequests
			recorded.record(env)
			options := clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) {
				if !strings.Contains(req.Params.Message, `Change the limits setting of workstream "example"?`) || !strings.Contains(req.Params.Message, `{"execute":7}`) {
					t.Errorf("confirmation:\n%s", req.Params.Message)
				}
				if variant == "stale" {
					clienv.MustDispatch(t)(engine.ArchiveWorkstream(t.Context(), "operator", "", "example"))
				}
			}, func() *mcp.ElicitResult {
				if variant == "decline" {
					return &mcp.ElicitResult{Action: "decline"}
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}
			})
			if variant == "no form" {
				options = clienv.MCPClientOptions{}
			}
			if variant == "archived" {
				clienv.MustDispatch(t)(engine.ArchiveWorkstream(t.Context(), "operator", "", "example"))
			}
			actor := "pat"
			if variant == "non-owner" {
				actor = "sam"
			}
			peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs(actor, "--write")...)
			before := engine.LastSeq()
			result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "set_workstream_limits", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			text := ""
			if len(result.Content) == 1 {
				text = result.Content[0].(*mcp.TextContent).Text
			}
			limit := func() int {
				var execute int
				engine.View(func(st *flow.State) { execute = st.Workstreams["example"].Limits().Execute })
				return execute
			}
			switch variant {
			case "accept":
				if result.IsError || limit() != 7 || engine.LastSeq() == before || len(recorded.posts()) != 1 {
					t.Fatalf("accept: %s (limit %d, posts %v)", text, limit(), recorded.posts())
				}
			case "decline":
				if result.IsError || !strings.Contains(text, "declined") || len(recorded.posts()) != 0 || engine.LastSeq() != before {
					t.Fatalf("decline: %s", text)
				}
			case "stale":
				clienv.AssertToolError(t, result, err, "conflict", 409)
				if len(recorded.posts()) != 0 || limit() == 7 {
					t.Fatalf("stale confirmation wrote: %s (posts %v)", text, recorded.posts())
				}
			case "no form":
				if !result.IsError || !strings.Contains(text, "metronome workstream set WORKSTREAM") || len(recorded.posts()) != 0 || engine.LastSeq() != before {
					t.Fatalf("no form: %s", text)
				}
			case "non-owner":
				clienv.AssertToolError(t, result, err, "forbidden", 403)
				if engine.LastSeq() != before || limit() == 7 {
					t.Fatalf("non-owner wrote: %s", text)
				}
			case "archived":
				clienv.AssertToolError(t, result, err, "conflict", 409)
				if len(recorded.posts()) != 0 || engine.LastSeq() != before {
					t.Fatalf("archived: %s", text)
				}
			}
		})
	}
}

func seedAccessRequest(t *testing.T, engine *flow.Engine) {
	t.Helper()
	clienv.MustDispatch(t)(engine.RequestAccess(t.Context(), "reader", "", "default", "please let me in"))
	engine.View(func(st *flow.State) {
		if request := st.AccessRequest("A1"); request == nil || request.Requester != "reader" {
			t.Fatalf("seeded access request = %+v", request)
		}
	})
}

func TestMCPRouteAccessDecisionConfirmation(t *testing.T) {
	cases := []struct {
		tool, actor, status string
	}{
		{"approve_access", "operator", flow.AccessApproved},
		{"decline_access", "operator", flow.AccessDeclined},
		{"withdraw_access", "reader", flow.AccessWithdrawn},
	}
	for _, test := range cases {
		for _, id := range []string{"A1", "A9"} {
			t.Run(test.tool+"/"+id, func(t *testing.T) {
				env, engine := routeToolEnv(t)
				seedAccessRequest(t, engine)
				var recorded recordedRequests
				recorded.record(env)
				var forms atomic.Int32
				options := clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) {
					forms.Add(1)
					for _, want := range []string{"access request A1", "Requester: reader", `Message: "please let me in"`, "Status: pending"} {
						if !strings.Contains(req.Params.Message, want) {
							t.Errorf("confirmation does not show %q:\n%s", want, req.Params.Message)
						}
					}
				}, nil)
				peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs(test.actor, "--write")...)
				before := engine.LastSeq()
				result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: test.tool, Arguments: map[string]any{"workstream": "default", "request_id": id}})
				if err != nil {
					t.Fatal(err)
				}
				status := func() string {
					var status string
					engine.View(func(st *flow.State) { status = st.AccessRequest("A1").Status })
					return status
				}
				if id == "A9" {
					text := ""
					if len(result.Content) == 1 {
						text = result.Content[0].(*mcp.TextContent).Text
					}
					if !result.IsError || !strings.Contains(text, "not found") || forms.Load() != 0 || len(recorded.posts()) != 0 || engine.LastSeq() != before {
						t.Fatalf("unknown request: %s (forms %d, posts %v)", text, forms.Load(), recorded.posts())
					}
					return
				}
				if result.IsError || forms.Load() != 1 || status() != test.status {
					t.Fatalf("result %+v, forms %d, status %s", result.Content, forms.Load(), status())
				}
			})
		}
	}
}

func TestMCPListFinishedFollowsEveryPage(t *testing.T) {
	env, engine := routeToolEnv(t)
	ctx := t.Context()
	refs := []flow.BacklogItem{
		{Ref: "ACME-11", Title: "Dropped one", Owner: "pat"},
		{Ref: "ACME-12", Title: "Dropped two", Owner: "pat"},
		{Ref: "ACME-13", Title: "Dropped three", Owner: "pat"},
	}
	if _, err := engine.SyncBacklog(ctx, "pat", "", "default", refs); err != nil {
		t.Fatal(err)
	}
	var ids []string
	engine.View(func(st *flow.State) {
		for id, item := range st.Items {
			if strings.HasPrefix(item.Ref, "ACME-1") && item.Ref != "ACME-1" {
				ids = append(ids, id)
			}
		}
	})
	if len(ids) != len(refs) {
		t.Fatalf("seeded %d items, found %v", len(refs), ids)
	}
	for _, id := range ids {
		if _, err := engine.StartPlan(ctx, "pat", "", "", id); err != nil {
			t.Fatal(err)
		}
		if _, err := engine.DropPlan(ctx, "pat", "", id); err != nil {
			t.Fatal(err)
		}
	}
	var recorded recordedRequests
	recorded.record(env)
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat")...)
	var page struct {
		Finished []struct {
			Item struct {
				Ref string `json:"ref"`
			} `json:"item"`
		} `json:"finished"`
		Next string `json:"next"`
	}
	peer.OK("list_finished", map[string]any{"workstream": "default", "limit": 1}, &page)
	var got []string
	for _, entry := range page.Finished {
		got = append(got, entry.Item.Ref)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"ACME-11", "ACME-12", "ACME-13"}) || page.Next != "" {
		t.Fatalf("list_finished with one entry per server page returned %v (next %q), want every finished item", got, page.Next)
	}
	pages := 0
	for _, request := range recorded.all() {
		if request == http.MethodGet+" /v1/board/finished" {
			pages++
		}
	}
	if pages < len(refs) {
		t.Fatalf("list_finished read %d server pages, want at least %d", pages, len(refs))
	}
	if code := peer.Close(); code != 0 {
		t.Fatal(code, peer.Stderr.String())
	}
}
