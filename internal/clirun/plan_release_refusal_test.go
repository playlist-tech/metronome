package clirun_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestPlanApproveRefusesAStoredReleaseThatStopsShortOfEveryone(t *testing.T) {
	events := store.NewMemory()
	e := clienv.NewEnvWithStore(t, events)
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
	e.OK("pat", "plan", "start", "I1")
	slices := []map[string]any{{"title": "Export CSV", "repo": "acme/app", "approvers": []string{"rev"}}}
	e.OK("planner", "plan", "propose", "I1", "--slices", e.File("plan.json", slices))
	release := func(last string) map[string]any {
		return map[string]any{"name": "Usage export", "owner": "grace", "hypothesis": "CSV downloads replace export requests.",
			"rollout": map[string]any{"flag": "csv-export", "old_path": "export/legacy.go", "rollback": "turn csv-export off",
				"steps": []map[string]string{{"audience": "internal", "health_check": "export errors", "observe": "1h"}, {"audience": last, "health_check": "export errors", "observe": "1h"}}}}
	}
	legacy, err := json.Marshal(map[string]any{"item_id": "I1", "choice": map[string]any{"new": release("25%")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := events.Append(t.Context(), []flow.Event{{ID: "fixture-legacy-release", Type: flow.EvReleaseProposed, Data: legacy}}); err != nil {
		t.Fatal(err)
	}
	e = clienv.NewEnvWithStore(t, events)

	out, code := e.Run("pat", "plan", "approve", "I1")
	if code == 0 || !strings.Contains(out, `rollout step 2 is the last step, so its audience must be everyone or 100%, not "25%"`) {
		t.Fatal(out, code)
	}
	board := e.Board()
	if it := board.Items[0]; it.Status != flow.ItemPlanning || len(it.Slices) != 0 || it.PlannedRelease != "" || it.ProposedRelease == nil || len(board.Releases) != 0 {
		t.Fatalf("after the refusal I1 = %s slices=%v release=%q with releases %+v", it.Status, it.Slices, it.PlannedRelease, board.Releases)
	}

	e.OK("planner", "plan", "propose", "I1", "--slices", e.File("fixed.json", map[string]any{"slices": slices, "release": map[string]any{"new": release("everyone")}}))
	e.OK("pat", "plan", "approve", "I1")
	board = e.Board()
	if it := board.Items[0]; it.Status != flow.ItemExecuting || len(it.Slices) != 1 || it.PlannedRelease != "REL1" || len(board.Releases) != 1 {
		t.Fatalf("after fixing the rollout I1 = %s slices=%v release=%q with releases %+v", it.Status, it.Slices, it.PlannedRelease, board.Releases)
	}
}
