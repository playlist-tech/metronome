package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestReleaseRouteRecordsGiveUpReason(t *testing.T) {
	cfg := operatedConfig()
	cfg.SafeIdentity = func(value string) bool { return !strings.Contains(value, "opaque-example") }
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	if _, err := eng.SyncBacklog(t.Context(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item", Owner: "pat", PredictedTier: new(2)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.StartPlan(t.Context(), "test", "", "", "I1"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ProposePlan(t.Context(), "test", "", "I1", []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ApprovePlan(t.Context(), "pat", "", "I1", nil); err != nil {
		t.Fatal(err)
	}
	runner := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "runner"}
	claim := func() string {
		t.Helper()
		var claimed flow.Result
		if err := runner.Post(t.Context(), "/v1/claims", "", map[string]any{"runner_id": "runner"}, &claimed); err != nil {
			t.Fatal(err)
		}
		c, ok := flow.ClaimFrom(claimed)
		if !ok {
			t.Fatal(claimed)
		}
		return c.RunID
	}
	read := func(id string) flow.Run {
		t.Helper()
		var run flow.Run
		if err := runner.Get(t.Context(), "/v1/runs/"+id, &run); err != nil {
			t.Fatal(err)
		}
		return run
	}

	id := claim()
	token := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	for name, body := range map[string]map[string]any{
		"over-long":    {"give_up_reason": strings.Repeat("x", 501)},
		"control":      {"give_up_reason": "two\nlines"},
		"run token":    {"give_up_reason": "token " + token},
		"github token": {"give_up_reason": "ghp_" + strings.Repeat("A", 36)},
		"unsafe":       {"give_up_reason": "about opaque-example"},
		"act_next":     {"give_up_reason": "fine", "act_next": "reviewer"},
	} {
		var status *api.StatusError
		if err := runner.Post(t.Context(), "/v1/runs/"+id+"/release", "", body, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
			t.Fatalf("%s: want 400, got %v", name, err)
		}
		if r := read(id); r.Closed {
			t.Fatalf("%s: rejected release closed the run: %+v", name, r)
		}
	}
	if err := runner.Post(t.Context(), "/v1/runs/"+id+"/release", "", map[string]any{"give_up_reason": "Waiting on a schema decision", "act_next": "owner"}, nil); err != nil {
		t.Fatal(err)
	}
	if r := read(id); !r.Closed || r.ClosedReason != flow.CloseReleased || r.GiveUpReason != "Waiting on a schema decision" || r.ActNext != flow.ActNextOwner {
		t.Fatalf("give-up not recorded: %+v", r)
	}

	older := claim()
	if err := runner.Post(t.Context(), "/v1/runs/"+older+"/release", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if r := read(older); !r.Closed || r.GiveUpReason != "" || r.ActNext != flow.ActNextRunner {
		t.Fatalf("bodyless release: %+v", r)
	}
	empty := claim()
	if err := runner.Post(t.Context(), "/v1/runs/"+empty+"/release", "", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	if r := read(empty); !r.Closed || r.GiveUpReason != "" || r.ActNext != flow.ActNextRunner {
		t.Fatalf("empty release: %+v", r)
	}
}

func TestNextBriefHistoryAndRunReadsCarryTheLatestGiveUp(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "runner"}
	get := func(path string) map[string]any {
		t.Helper()
		var out map[string]any
		if err := client.Get(t.Context(), path, &out); err != nil {
			t.Fatal(path, err)
		}
		return out
	}
	giveUp := func(path string, value map[string]any, reason, actNext string) {
		t.Helper()
		if value["give_up_reason"] != reason || value["act_next"] != actNext {
			t.Fatalf("%s: give_up_reason %v act_next %v, want %q %q", path, value["give_up_reason"], value["act_next"], reason, actNext)
		}
	}
	if _, err := eng.SyncBacklog(t.Context(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item", Owner: "pat", PredictedTier: new(2)}}); err != nil {
		t.Fatal(err)
	}
	claimPlan := func() string {
		t.Helper()
		result, err := eng.ClaimPlan(t.Context(), "runner", "", "runner", "", "I1")
		if err != nil {
			t.Fatal(err)
		}
		c, ok := flow.PlanClaimFrom(result)
		if !ok {
			t.Fatal(result)
		}
		return c.RunID
	}
	first := claimPlan()
	if _, err := eng.ReleaseRunGivingUp(t.Context(), "runner", "", first, false, false, flow.GiveUp{Reason: "Need the schema owner to pick a format", ActNext: flow.ActNextOwner}); err != nil {
		t.Fatal(err)
	}
	second := claimPlan()
	brief := get("/v1/runs/" + second + "/brief")
	history, _ := brief["history"].(map[string]any)
	if history["previous_run"] != first {
		t.Fatalf("plan brief history = %v", history)
	}
	giveUp("plan brief", history, "Need the schema owner to pick a format", flow.ActNextOwner)
	giveUp("plan history", get("/v1/runs/"+second+"/plan-history"), "Need the schema owner to pick a format", flow.ActNextOwner)
	giveUp("plan run", get("/v1/runs/"+first), "Need the schema owner to pick a format", flow.ActNextOwner)
	if _, err := eng.ReleaseRun(t.Context(), "runner", "", second); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ProposePlan(t.Context(), "test", "", "I1", []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ApprovePlan(t.Context(), "pat", "", "I1", nil); err != nil {
		t.Fatal(err)
	}
	claim := func() string {
		t.Helper()
		result, err := eng.Claim(t.Context(), "runner", "", "runner", "", "I1.1")
		if err != nil {
			t.Fatal(err)
		}
		c, ok := flow.ClaimFrom(result)
		if !ok {
			t.Fatal(result)
		}
		return c.RunID
	}
	dropped := claim()
	if _, err := eng.ReleaseRunGivingUp(t.Context(), "runner", "", dropped, false, false, flow.GiveUp{Reason: "Blocked on access to acme/app", ActNext: flow.ActNextOperator}); err != nil {
		t.Fatal(err)
	}
	next := claim()
	brief = get("/v1/runs/" + next + "/brief")
	history, _ = brief["history"].(map[string]any)
	if history["previous_run"] != dropped || history["reason"] != flow.ResumeDropped {
		t.Fatalf("execution brief history = %v", history)
	}
	giveUp("execution brief", history, "Blocked on access to acme/app", flow.ActNextOperator)
	giveUp("run history", get("/v1/runs/"+next+"/history"), "Blocked on access to acme/app", flow.ActNextOperator)
	giveUp("dropped run", get("/v1/runs/"+dropped), "Blocked on access to acme/app", flow.ActNextOperator)
	if _, err := eng.ReleaseRun(t.Context(), "runner", "", next); err != nil {
		t.Fatal(err)
	}
	last := claim()
	history, _ = get("/v1/runs/" + last + "/brief")["history"].(map[string]any)
	giveUp("brief after a release without a reason", history, "", flow.ActNextRunner)
}
