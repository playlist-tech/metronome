package api_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestPlannedReleaseRoutesAndBoardShape(t *testing.T) {
	eng, server := gateEngine(t)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	var result flow.Result
	post := func(actor, path string, body any) {
		t.Helper()
		client.Actor = actor
		if err := client.Post(t.Context(), path, "", body, &result); err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
	}
	post("operator", "/v1/workstreams/default/release", map[string]string{"finish": "release"})
	post("pat", "/v1/backlog/sync", map[string]any{"items": []map[string]any{{"ref": "ACME-1", "title": "Checkout totals", "owner": "pat", "predicted_tier": 1}}})
	post("pat", "/v1/plan/start", map[string]string{"item_id": "I1"})
	post("planner", "/v1/items/I1/planned-release", map[string]any{"new": map[string]any{
		"name": "New checkout totals", "owner": "grace", "hypothesis": "Checkout conversion rises 0.2pp.",
		"rollout": map[string]any{"flag": "new-checkout", "old_path": "checkout/legacy.go", "rollback": "turn the flag off",
			"steps": []map[string]string{{"audience": "internal", "health_check": "error rate", "observe": "0s"}, {"audience": "everyone", "health_check": "error rate", "observe": "0s"}}},
	}})
	post("planner", "/v1/items/I1/plan/propose", map[string]any{"slices": []map[string]any{{"title": "Totals", "repo": "acme/app", "approvers": []string{"rev"}}}})
	post("pat", "/v1/items/I1/plan/approve", map[string]int{"tier": 1})

	ctx := t.Context()
	for _, step := range []func() (flow.Result, error){
		func() (flow.Result, error) { return eng.Claim(ctx, "laptop", "", "laptop", "", "") },
		func() (flow.Result, error) { return eng.Submit(ctx, "laptop", "", "R1", "metronome/I1.1") },
		func() (flow.Result, error) { return eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 5, "abc") },
		func() (flow.Result, error) { return eng.ChecksCompleted(ctx, "github", "", "I1.1", "abc", true) },
		func() (flow.Result, error) { return eng.ReadyForReview(ctx, "github", "", "I1.1") },
		func() (flow.Result, error) { return eng.PRApproved(ctx, "github", "", "I1.1", "abc", "rev") },
		func() (flow.Result, error) { return eng.PRMerged(ctx, "github", "", "I1.1", "") },
	} {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	post("operator", "/v1/tick", map[string]string{})
	post("operator", "/v1/tick", map[string]string{})

	var raw struct {
		Items    []flow.Item       `json:"items"`
		Releases []json.RawMessage `json:"releases"`
	}
	client.Actor = "pat"
	if err := client.Get(ctx, "/v1/board?workstream=default", &raw); err != nil || len(raw.Releases) != 1 {
		t.Fatal(raw.Releases, err)
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(raw.Releases[0], &shape); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(shape))
	for key := range shape {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if strings.Join(keys, ",") != "hypothesis,hypothesisFrom,id,members,name,owner,plannedIn,status" {
		t.Fatalf("release keys = %v; want the PlannedRelease shape from ui/src/syntheticBoard.ts", keys)
	}
	var release flow.BoardRelease
	if err := json.Unmarshal(raw.Releases[0], &release); err != nil {
		t.Fatal(err)
	}
	if release.ID != "REL1" || release.PlannedIn != "Plan" || release.HypothesisFrom != "ACME-1" || len(release.Members) != 1 ||
		release.Members[0].ItemID != "I1" || !release.Members[0].Deployed || release.Members[0].Stage != "Deployed" || release.Status.State != "moving" {
		t.Fatalf("release = %+v", release)
	}
	if !strings.Contains(string(raw.Releases[0]), `"itemId":"I1"`) {
		t.Fatal(string(raw.Releases[0]))
	}
	for _, item := range raw.Items {
		if item.ID == "I1" && (item.PlannedRelease != "REL1" || item.Status != flow.ItemAwaitingRelease) {
			t.Fatalf("item = %s in %q", item.Status, item.PlannedRelease)
		}
	}

	post("operator", "/v1/releases/REL1/steps", flow.RolloutReport{Step: 1, Outcome: "passed", Summary: "healthy", Evidence: "https://example.com/r/1"})
	post("operator", "/v1/tick", map[string]string{})
	post("operator", "/v1/releases/REL1/steps", flow.RolloutReport{Step: 2, Outcome: "passed", Summary: "healthy", Evidence: "https://example.com/r/2"})
	client.Actor = "pat"
	err := client.Post(ctx, "/v1/releases/REL1/signoff", "", map[string]string{}, &result)
	if err == nil || !strings.Contains(err.Error(), "only release owner grace") {
		t.Fatalf("a non-owner signed off: %v", err)
	}
	post("grace", "/v1/releases/REL1/signoff", map[string]string{"note": "looks good"})
	var stored flow.PlannedRelease
	if err := client.Get(ctx, "/v1/releases/REL1", &stored); err != nil || stored.Status != flow.PlannedReleaseDone || len(stored.Results) != 2 {
		t.Fatal(stored, err)
	}
	var listed []flow.PlannedRelease
	if err := client.Get(ctx, "/v1/releases?workstream=default", &listed); err != nil || len(listed) != 1 {
		t.Fatal(listed, err)
	}
	eng.View(func(s *flow.State) {
		if s.Items["I1"].Status != flow.ItemDone {
			t.Fatalf("I1 is %s after sign-off", s.Items["I1"].Status)
		}
	})
}

func TestReleaseRoutesRefuseARolloutThatStopsShortOfEveryone(t *testing.T) {
	_, server := gateEngine(t)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	ctx := t.Context()
	if err := client.Post(ctx, "/v1/backlog/sync", "", map[string]any{"items": []map[string]any{{"ref": "ACME-1", "title": "Checkout totals", "owner": "pat"}, {"ref": "ACME-2", "title": "Checkout tax", "owner": "pat"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Post(ctx, "/v1/plan/start", "", map[string]string{"item_id": "I2"}, nil); err != nil {
		t.Fatal(err)
	}
	rollout := func(last string) map[string]any {
		return map[string]any{"flag": "new-checkout", "old_path": "checkout/legacy.go", "rollback": "turn the flag off",
			"steps": []map[string]string{{"audience": "internal", "health_check": "error rate", "observe": "0s"}, {"audience": last, "health_check": "error rate", "observe": "0s"}}}
	}
	release := func(last string) map[string]any {
		return map[string]any{"name": "New checkout totals", "owner": "grace", "hypothesis": "Checkout conversion rises 0.2pp.", "rollout": rollout(last)}
	}
	create := func(item, last string) map[string]any {
		body := release(last)
		body["workstream"], body["items"] = "default", []string{item}
		return body
	}
	for path, body := range map[string]any{
		"/v1/releases":                 create("I1", "25%"),
		"/v1/items/I2/planned-release": map[string]any{"new": release("25%")},
	} {
		var status *api.StatusError
		if err := client.Post(ctx, path, "", body, nil); !errors.As(err, &status) || status.Code != http.StatusBadRequest || !strings.Contains(err.Error(), `rollout step 2 is the last step, so its audience must be everyone or 100%, not "25%"`) {
			t.Fatalf("POST %s: %v", path, err)
		}
	}
	if err := client.Post(ctx, "/v1/releases", "", create("I1", "100%"), nil); err != nil {
		t.Fatalf("a rollout ending at 100%% was refused: %v", err)
	}
	if err := client.Post(ctx, "/v1/items/I2/planned-release", "", map[string]any{"new": release("everyone")}, nil); err != nil {
		t.Fatalf("a rollout ending at everyone was refused: %v", err)
	}
}
