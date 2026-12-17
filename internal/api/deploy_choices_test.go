package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
	"github.com/jystringfellow/metronome/internal/store"
)

func failedDeployEngine(t *testing.T, cfg flow.Config, storage flow.Store, clock func() time.Time) (*flow.Engine, string) {
	t.Helper()
	eng, err := flow.NewEngine(t.Context(), cfg, storage, clock)
	if err != nil {
		t.Fatal(err)
	}
	must := boardRequireResult(t)
	must(eng.SetReleaseSettings(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
	must(eng.SyncBacklog(t.Context(), "operator", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat", PredictedTier: new(2)}}))
	must(eng.StartPlan(t.Context(), "planner", "", "", "I1"))
	must(eng.ProposePlan(t.Context(), "planner", "", "I1", []flow.SliceSpec{{Title: "Example", Repo: "acme/app", Approvers: []string{"rev"}}}, "approver"))
	must(eng.ApprovePlan(t.Context(), "pat", "", "I1", new(2)))
	must(eng.Claim(t.Context(), "runner", "", "runner", "", "I1.1"))
	must(eng.Submit(t.Context(), "runner", "", "R1", "example"))
	must(eng.PROpened(t.Context(), "github", "", "I1.1", "acme/app", 1, "head"))
	must(eng.ChecksCompleted(t.Context(), "github", "", "I1.1", "head", true))
	must(eng.ReadyForReview(t.Context(), "github", "", "I1.1"))
	must(eng.PRApproved(t.Context(), "github", "", "I1.1", "head", "rev"))
	must(eng.PRMerged(t.Context(), "github", "", "I1.1", "rev"))
	must(eng.ClaimDeploy(t.Context(), "runner", "", flow.DeployClaimRequest{Runner: "watcher", Item: "I1"}))
	must(eng.ReportDeploy(t.Context(), "runner", "", "R2", flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Schema publish failed"}, false))
	flag := ""
	eng.View(func(st *flow.State) { flag = st.ItemView("I1").DeployFailure })
	if flag == "" {
		t.Fatal("no failed-deploy ask")
	}
	return eng, flag
}

func TestFailedDeployChoiceRoute(t *testing.T) {
	for _, c := range []struct {
		body   string
		code   int
		status flow.ItemStatus
	}{
		{`{"answer":"try again"}`, http.StatusOK, flow.ItemDeploying},
		{`{"choice":"run-again","answer":"try again"}`, http.StatusOK, flow.ItemDeploying},
		{`{"choice":"fix-forward","answer":"patch it"}`, http.StatusOK, flow.ItemExecuting},
		{`{"choice":"revert","answer":"roll back"}`, http.StatusOK, flow.ItemExecuting},
		{`{"choice":"revert","answer":" "}`, http.StatusBadRequest, flow.ItemDeploying},
		{`{"choice":"deploy-done","answer":"ran it by hand"}`, http.StatusOK, flow.ItemDone},
		{`{"choice":"drop","answer":"not needed"}`, http.StatusOK, flow.ItemDropped},
		{`{"choice":"release-done","answer":"x"}`, http.StatusBadRequest, flow.ItemDeploying},
		{`{"choice":"nonsense","answer":"x"}`, http.StatusBadRequest, flow.ItemDeploying},
	} {
		t.Run(c.body, func(t *testing.T) {
			eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
			before := eng.LastSeq()
			req := httptest.NewRequest("POST", "/v1/flags/"+flag+"/resolve", strings.NewReader(c.body))
			req.Header.Set(api.HeaderActor, "pat")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			api.Handler(eng).ServeHTTP(rec, req)
			if rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var status flow.ItemStatus
			var open bool
			eng.View(func(st *flow.State) { status, open = st.Items["I1"].Status, !st.Flags[flag].Closed })
			if status != c.status || open != (c.code != http.StatusOK) {
				t.Fatal(status, open)
			}
			if c.code != http.StatusOK && eng.LastSeq() != before {
				t.Fatal("a refused choice wrote events")
			}
		})
	}
}

func TestFailedDeployChoicePermissionHTTP(t *testing.T) {
	for _, choice := range []string{flow.DeployChoiceDeployDone, flow.DeployChoiceDrop, flow.DeployChoiceRevert, "deploy-fix"} {
		for _, allowed := range []string{"pat", "approver", "operator"} {
			t.Run(choice+"/"+allowed, func(t *testing.T) {
				issuer := oidctest.New(t)
				cfg := flow.DefaultConfig()
				cfg.Operators = []string{"operator"}
				storage := store.NewMemory()
				now := time.Now()
				clock := func() time.Time { return now }
				eng, flag := failedDeployEngine(t, cfg, storage, clock)
				must := boardRequireResult(t)
				must(eng.AddCollaborator(t.Context(), "operator", "", "default", "pat"))
				must(eng.AddCollaborator(t.Context(), "operator", "", "default", "sam"))
				must(eng.CreateWorkstream(t.Context(), "other-owner", "", "other", flow.PartialLimits{}))
				must(eng.AddCollaborator(t.Context(), "other-owner", "", "other", "lee"))
				must(eng.SyncBacklog(t.Context(), "operator", "", "other", []flow.BacklogItem{{Ref: "ACME-2", Title: "Other", Owner: "other-owner"}}))
				claim, err := eng.ClaimPlan(t.Context(), "lee", "", "planner", "other", "I2")
				if err != nil {
					t.Fatal(err)
				}
				cfg.SignIn = true
				eng, err = flow.NewEngine(t.Context(), cfg, storage, clock)
				if err != nil {
					t.Fatal(err)
				}
				svc := api.NewService(api.AuthOptions{Authenticator: oidc.Issuers{issuer.URL: {Keys: &oidc.KeySet{Issuer: issuer.URL}, Audience: "metronome", Mapping: oidc.Mapping{Claim: "preferred_username"}}}})
				svc.Ready(eng, storage)
				path := "/v1/flags/" + flag + "/resolve"
				if choice == "deploy-fix" {
					path = "/v1/items/I1/deploy-fix"
				}
				post := func(actor, key, body string, want int) {
					t.Helper()
					token := claim.RunToken
					if actor != "run-token" {
						token = oidctest.Sign(t, "RS256", "first", map[string]any{"iss": issuer.URL, "aud": "metronome", "exp": time.Now().Add(time.Hour).Unix(), "sub": actor + "-id", "preferred_username": actor})
					}
					var snapshot, after []byte
					eng.View(func(st *flow.State) { snapshot, _ = json.Marshal(st) })
					before := eng.LastSeq()
					req := httptest.NewRequest("POST", path, strings.NewReader(body))
					req.Header.Set("Authorization", "Bearer "+token)
					req.Header.Set(api.HeaderRequestID, key)
					rec := httptest.NewRecorder()
					svc.ServeHTTP(rec, req)
					if rec.Code != want {
						t.Fatalf("%s: %d %s", actor, rec.Code, rec.Body)
					}
					if want == http.StatusForbidden {
						eng.View(func(st *flow.State) { after, _ = json.Marshal(st) })
						if eng.LastSeq() != before || string(snapshot) != string(after) {
							t.Fatal("refusal changed state or expired a lease")
						}
						if actor != "run-token" && !strings.Contains(rec.Body.String(), "role") {
							t.Fatal("refusal omitted required role", rec.Body)
						}
					}
				}
				chosen := `{"choice":"` + choice + `","answer":"decided"}`
				if choice == "deploy-fix" {
					chosen = `{"choice":"revert","reason":"decided"}`
				}
				if allowed == "pat" {
					post("run-token", "choose", chosen, http.StatusForbidden)
					if choice != "deploy-fix" {
						post("run-token", "choose", `{"choice":"run-again","answer":"again"}`, http.StatusForbidden)
					}
					must(eng.RemoveCollaborator(t.Context(), "operator", "", "default", "pat"))
					now = now.Add(2 * cfg.Lease)
					for _, actor := range []string{"visitor", "sam", "lee", "pat"} {
						post(actor, "choose", chosen, http.StatusForbidden)
					}
					must(eng.AddCollaborator(t.Context(), "operator", "", "default", "pat"))
				}
				post(allowed, "choose", chosen, http.StatusOK)
				post(allowed, "choose", chosen, http.StatusOK)
				if allowed == "pat" {
					must(eng.RemoveCollaborator(t.Context(), "operator", "", "default", "pat"))
					post(allowed, "choose", chosen, http.StatusForbidden)
				}
			})
		}
	}
}

func TestFailedDeployChoiceRouteStaleOwnerPin(t *testing.T) {
	for _, c := range []struct {
		body   string
		code   int
		status flow.ItemStatus
	}{
		{`{"owner":"pat","choice":"deploy-done","answer":"ran it by hand"}`, http.StatusConflict, flow.ItemDeploying},
		{`{"owner":"pat","choice":"drop","answer":"not needed"}`, http.StatusConflict, flow.ItemDeploying},
		{`{"owner":"pat","choice":"run-again","answer":"try again"}`, http.StatusConflict, flow.ItemDeploying},
		{`{"owner":"grace","choice":"deploy-done","answer":"ran it by hand"}`, http.StatusOK, flow.ItemDone},
		{`{"owner":"grace","choice":"drop","answer":"not needed"}`, http.StatusOK, flow.ItemDropped},
		{`{"choice":"deploy-done","answer":"ran it by hand"}`, http.StatusOK, flow.ItemDone},
	} {
		t.Run(c.body, func(t *testing.T) {
			eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
			boardRequireResult(t)(eng.SetOwner(t.Context(), "pat", "", "I1", "grace"))
			before := eng.LastSeq()
			req := httptest.NewRequest("POST", "/v1/flags/"+flag+"/resolve", strings.NewReader(c.body))
			req.Header.Set(api.HeaderActor, "operator")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			api.Handler(eng).ServeHTTP(rec, req)
			if rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var status flow.ItemStatus
			var open bool
			eng.View(func(st *flow.State) { status, open = st.Items["I1"].Status, !st.Flags[flag].Closed })
			if status != c.status || open != (c.code != http.StatusOK) {
				t.Fatal(status, open)
			}
			if c.code != http.StatusOK && eng.LastSeq() != before {
				t.Fatal("a stale confirmation wrote events")
			}
		})
	}
}

func TestFixForwardOnAFailedDeployListsTheFixInTheNextDeployBrief(t *testing.T) {
	ctx := t.Context()
	eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
	must := func(result flow.Result, err error) flow.Result {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	must(eng.ResolveDeployFailure(ctx, "pat", "", flag, flow.DeployChoiceFixForward, "the schema needs a default", ""))
	var item flow.Item
	eng.View(func(st *flow.State) { item = st.ItemView("I1") })
	if item.Status != flow.ItemExecuting || !item.AmendPending() {
		t.Fatalf("%+v", item)
	}
	revision := item.Amend.Revision
	must(eng.ApprovePlanAtRevision(ctx, "pat", "", "I1", nil, &revision))
	claim, ok := flow.ClaimFrom(must(eng.Claim(ctx, "runner", "", "runner", "", "I1.2")))
	if !ok {
		t.Fatal("the fix-forward slice could not be claimed")
	}
	must(eng.Submit(ctx, "runner", "", claim.RunID, "example"))
	must(eng.PROpened(ctx, "github", "", "I1.2", "acme/app", 2, "fix"))
	must(eng.ChecksCompleted(ctx, "github", "", "I1.2", "fix", true))
	must(eng.ReadyForReview(ctx, "github", "", "I1.2"))
	must(eng.PRApproved(ctx, "github", "", "I1.2", "fix", "rev"))
	must(eng.PRMerged(ctx, "github", "", "I1.2", "rev"))
	deploy, _, ok := flow.DeployClaimFrom(must(eng.ClaimDeploy(ctx, "runner", "", flow.DeployClaimRequest{Runner: "watcher", Item: "I1"})))
	if !ok {
		t.Fatal("the item did not return to Deploy")
	}
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	resp, body := request(t, server, http.MethodGet, "/v1/runs/"+deploy.RunID+"/brief")
	var brief api.DeployBrief
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &brief) != nil || len(brief.Items) != 1 {
		t.Fatalf("brief = %d %s", resp.StatusCode, body)
	}
	got := brief.Items[0]
	var prs []int
	for _, pr := range got.PRs {
		prs = append(prs, pr.Number)
	}
	if len(prs) != 2 || prs[0] != 1 || prs[1] != 2 || got.Attempts != 2 {
		t.Fatalf("deploy brief PRs %v attempts %d", prs, got.Attempts)
	}
}

func TestDeployFixRouteAddsOneSliceOnce(t *testing.T) {
	for _, c := range []struct {
		body, event string
	}{
		{`{"reason":"patch it"}`, flow.EvDeployFixForward},
		{`{"choice":"fix-forward","reason":"patch it"}`, flow.EvDeployFixForward},
		{`{"choice":"revert","reason":"roll back"}`, flow.EvDeployRevert},
	} {
		t.Run(c.body, func(t *testing.T) {
			eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
			handler := api.Handler(eng)
			post := func(key, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequest("POST", "/v1/items/I1/deploy-fix", strings.NewReader(body))
				req.Header.Set(api.HeaderActor, "pat")
				req.Header.Set(api.HeaderRequestID, key)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				return rec
			}
			rec := post("fix-1", c.body)
			var res flow.Result
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			count := 0
			for _, event := range res.Events {
				if event.Type == c.event {
					count++
				}
			}
			if count != 1 {
				t.Fatal(res.Events)
			}
			slices := func() (n int) {
				eng.View(func(st *flow.State) { n = len(st.Items["I1"].Slices) })
				return n
			}
			var item flow.Item
			eng.View(func(st *flow.State) { item = st.ItemView("I1") })
			if item.Status != flow.ItemExecuting || !item.AmendPending() || item.DeployFailure != "" {
				t.Fatalf("%+v", item)
			}
			before := eng.LastSeq()
			if again := post("fix-1", c.body); again.Code != http.StatusOK || !strings.Contains(again.Body.String(), `"duplicate":true`) || eng.LastSeq() != before {
				t.Fatalf("%d %s", again.Code, again.Body)
			}
			if again := post("fix-2", c.body); again.Code != http.StatusConflict || eng.LastSeq() != before || slices() != 1 {
				t.Fatalf("%d %s", again.Code, again.Body)
			}
			var open bool
			eng.View(func(st *flow.State) { open = !st.Flags[flag].Closed })
			if open {
				t.Fatal("the failed-deploy ask stayed open")
			}
		})
	}
	for _, body := range []string{`{"choice":"deploy-done","reason":"x"}`, `{"choice":"revert","reason":""}`, `{"choice":"revert"}`} {
		t.Run("refused "+body, func(t *testing.T) {
			eng, _ := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
			before := eng.LastSeq()
			req := httptest.NewRequest("POST", "/v1/items/I1/deploy-fix", strings.NewReader(body))
			req.Header.Set(api.HeaderActor, "pat")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			api.Handler(eng).ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || eng.LastSeq() != before {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestRevertOnAFailedDeployListsEveryMergedPRInTheNextDeployBrief(t *testing.T) {
	ctx := t.Context()
	eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
	must := func(result flow.Result, err error) flow.Result {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	must(eng.ResolveDeployFailure(ctx, "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
	var item flow.Item
	eng.View(func(st *flow.State) { item = st.ItemView("I1") })
	if item.Status != flow.ItemExecuting || !item.AmendPending() || !strings.Contains(item.Amend.Patch[0].Notes, "acme/app#1 https://github.com/acme/app/pull/1") {
		t.Fatalf("%+v", item)
	}
	revision := item.Amend.Revision
	must(eng.ApprovePlanAtRevision(ctx, "pat", "", "I1", nil, &revision))
	claim, ok := flow.ClaimFrom(must(eng.Claim(ctx, "runner", "", "runner", "", "I1.2")))
	if !ok {
		t.Fatal("the revert slice could not be claimed")
	}
	must(eng.Submit(ctx, "runner", "", claim.RunID, "revert"))
	must(eng.PROpened(ctx, "github", "", "I1.2", "acme/app", 2, "revert"))
	must(eng.ChecksCompleted(ctx, "github", "", "I1.2", "revert", true))
	must(eng.ReadyForReview(ctx, "github", "", "I1.2"))
	must(eng.PRApproved(ctx, "github", "", "I1.2", "revert", "rev"))
	must(eng.PRMerged(ctx, "github", "", "I1.2", "rev"))
	deploy, _, ok := flow.DeployClaimFrom(must(eng.ClaimDeploy(ctx, "runner", "", flow.DeployClaimRequest{Runner: "watcher", Item: "I1"})))
	if !ok {
		t.Fatal("the item did not return to Deploy")
	}
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	resp, body := request(t, server, http.MethodGet, "/v1/runs/"+deploy.RunID+"/brief")
	var brief api.DeployBrief
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &brief) != nil || len(brief.Items) != 1 {
		t.Fatalf("brief = %d %s", resp.StatusCode, body)
	}
	got := brief.Items[0]
	var prs []int
	for _, pr := range got.PRs {
		prs = append(prs, pr.Number)
	}
	if len(prs) != 2 || prs[0] != 1 || prs[1] != 2 || got.Attempts != 2 {
		t.Fatalf("deploy brief PRs %v attempts %d", prs, got.Attempts)
	}
}

func TestBoardReadsShowTheDeployRepairTime(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	failedAt := now
	eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), func() time.Time { return now })
	handler := api.Handler(eng)
	get := func(path string, out any) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set(api.HeaderActor, "pat")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), out) != nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	var board struct{ Items []map[string]any }
	get("/v1/board", &board)
	if _, present := board.Items[0]["deploy_repair"]; present || len(board.Items) != 1 {
		t.Fatal("an unrepaired failure shows a repair time", board.Items)
	}
	now = now.Add(25 * time.Minute)
	req := httptest.NewRequest("POST", "/v1/flags/"+flag+"/resolve", strings.NewReader(`{"choice":"deploy-done","answer":"ran it by hand"}`))
	req.Header.Set(api.HeaderActor, "pat")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body)
	}
	want := map[string]any{"failed_at": failedAt.Format(time.RFC3339), "repaired_at": now.Format(time.RFC3339), "seconds": float64(1500)}
	get("/v1/board", &board)
	if got := board.Items[0]["deploy_repair"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("board deploy_repair = %v, want %v", got, want)
	}
	var finished struct {
		Finished []struct{ Item map[string]any }
	}
	get("/v1/board/finished", &finished)
	if len(finished.Finished) != 1 || !reflect.DeepEqual(finished.Finished[0].Item["deploy_repair"], want) {
		t.Fatalf("finished entries = %+v", finished.Finished)
	}
}
