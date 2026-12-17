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
