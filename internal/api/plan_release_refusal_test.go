package api_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestPlanApproveRefusesAStoredReleaseThatStopsShortOfEveryone(t *testing.T) {
	storage := store.NewMemory()
	serve := func() api.Client {
		eng, err := flow.NewEngine(t.Context(), operatedConfig(), storage, nil)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(api.Handler(eng))
		t.Cleanup(server.Close)
		return api.Client{BaseURL: server.URL, HTTP: server.Client()}
	}
	client := serve()
	post := func(actor, path string, body any) error {
		t.Helper()
		client.Actor = actor
		return client.Post(t.Context(), path, "", body, nil)
	}
	must := func(actor, path string, body any) {
		t.Helper()
		if err := post(actor, path, body); err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
	}
	release := func(last string) map[string]any {
		return map[string]any{"name": "New checkout totals", "owner": "grace", "hypothesis": "Checkout conversion rises 0.2pp.",
			"rollout": map[string]any{"flag": "new-checkout", "old_path": "checkout/legacy.go", "rollback": "turn the flag off",
				"steps": []map[string]string{{"audience": "internal", "health_check": "error rate", "observe": "0s"}, {"audience": last, "health_check": "error rate", "observe": "0s"}}}}
	}
	slices := []map[string]any{{"title": "Totals", "repo": "acme/app", "approvers": []string{"rev"}}}
	must("pat", "/v1/backlog/sync", map[string]any{"items": []map[string]any{{"ref": "ACME-1", "title": "Checkout totals", "owner": "pat", "predicted_tier": 1}}})
	must("pat", "/v1/plan/start", map[string]string{"item_id": "I1"})
	must("planner", "/v1/items/I1/plan/propose", map[string]any{"slices": slices})
	legacy, err := json.Marshal(map[string]any{"item_id": "I1", "choice": map[string]any{"new": release("25%")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Append(t.Context(), []flow.Event{{ID: "fixture-legacy-release", Type: flow.EvReleaseProposed, Data: legacy}}); err != nil {
		t.Fatal(err)
	}
	client = serve()

	board := func() (flow.Item, int) {
		t.Helper()
		var raw struct {
			Items    []flow.Item       `json:"items"`
			Releases []json.RawMessage `json:"releases"`
		}
		client.Actor = "pat"
		if err := client.Get(t.Context(), "/v1/board?workstream=default", &raw); err != nil || len(raw.Items) != 1 {
			t.Fatal(raw.Items, err)
		}
		return raw.Items[0], len(raw.Releases)
	}
	var status *api.StatusError
	err = post("pat", "/v1/items/I1/plan/approve", map[string]int{"tier": 1})
	if !errors.As(err, &status) || status.Code != http.StatusBadRequest ||
		!strings.Contains(err.Error(), `rollout step 2 is the last step, so its audience must be everyone or 100%, not "25%"`) {
		t.Fatalf("approve: %v", err)
	}
	if it, releases := board(); it.Status != flow.ItemPlanning || len(it.Slices) != 0 || it.PlannedRelease != "" || it.ProposedRelease == nil || releases != 0 {
		t.Fatalf("after the refusal I1 = %s slices=%v release=%q with %d releases", it.Status, it.Slices, it.PlannedRelease, releases)
	}

	must("planner", "/v1/items/I1/plan/propose", map[string]any{"slices": slices, "release": map[string]any{"new": release("everyone")}})
	must("pat", "/v1/items/I1/plan/approve", map[string]int{"tier": 1})
	if it, releases := board(); it.Status != flow.ItemExecuting || len(it.Slices) != 1 || it.PlannedRelease != "REL1" || releases != 1 {
		t.Fatalf("after fixing the rollout I1 = %s slices=%v release=%q with %d releases", it.Status, it.Slices, it.PlannedRelease, releases)
	}
}
