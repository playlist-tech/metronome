package cli_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestRunPlanningTagsAPlannedRelease(t *testing.T) {
	e := newEnv(t)
	e.ok("pat", "backlog", "sync", e.file("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
	e.ok("operator", "workstream", "set", "default", "--repos", "acme/app")
	path := filepath.Join(e.dir, "planning-env.json")
	plan := `{"slices":[{"title":"Export CSV","repo":"acme/app"}],"release":{"new":{"name":"Usage export","owner":"grace","hypothesis":"CSV downloads replace export requests.",` +
		`"rollout":{"flag":"csv-export","old_path":"export/legacy.go","rollback":"turn csv-export off","steps":[{"audience":"everyone","health_check":"export errors","observe":"1h"}]}}}}`
	e.ok("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--"}, helper(t, "env", path, "plan", plan)...)...)
	board := e.board()
	if board.Items[0].ProposedRelease == nil || board.Items[0].ProposedRelease.New.Name != "Usage export" || len(board.Items[0].Proposal) != 1 {
		t.Fatalf("item = %+v", board.Items[0])
	}
	if text := e.ok("pat", "inbox", "pat"); !strings.Contains(text, `creates release "Usage export" owned by grace`) {
		t.Fatalf("the approval ask does not show the release: %s", text)
	}
	e.ok("pat", "plan", "approve", "I1")
	board = e.board()
	if len(board.Releases) != 1 || board.Releases[0].Name != "Usage export" || board.Releases[0].Owner != "grace" || board.Items[0].PlannedRelease != "REL1" {
		t.Fatalf("releases = %+v, item release = %q", board.Releases, board.Items[0].PlannedRelease)
	}
}

func TestRunPlanningRefusesARolloutThatStopsShortOfEveryone(t *testing.T) {
	e := newEnv(t)
	e.ok("pat", "backlog", "sync", e.file("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
	e.ok("operator", "workstream", "set", "default", "--repos", "acme/app")
	plan := `{"slices":[{"title":"Export CSV","repo":"acme/app"}],"release":{"new":{"name":"Usage export","owner":"grace","hypothesis":"CSV downloads replace export requests.",` +
		`"rollout":{"flag":"csv-export","old_path":"export/legacy.go","rollback":"turn csv-export off","steps":[{"audience":"internal","health_check":"export errors","observe":"1h"},{"audience":"25%","health_check":"export errors","observe":"1h"}]}}}}`
	out, code := e.run("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--"}, helper(t, "plan", plan)...)...)
	want := `rollout step 2 is the last step, so its audience must be everyone or 100%, not "25%"`
	if code == 0 || !strings.Contains(out, "invalid plan: invalid: "+want) {
		t.Fatal(out, code)
	}
	if item := e.board().Items[0]; item.ProposedRelease != nil || len(item.Proposal) != 0 {
		t.Fatalf("item = %+v", item)
	}
}

func TestRunPlanningReleaseConflictClosesRunAndRecordsFailure(t *testing.T) {
	e := newEnv(t)
	e.ok("pat", "backlog", "sync", e.file("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
	e.ok("operator", "workstream", "set", "default", "--repos", "acme/app")
	e.ok("operator", "workstream", "create", "acme")
	e.ok("pat", "backlog", "sync", "--workstream", "acme", e.file("acme.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-2", Title: "Import", Owner: "pat"}}}))
	e.ok("operator", "workstream", "set", "acme", "--repos", "acme/app")
	first := `{"slices":[{"title":"Export CSV","repo":"acme/app"}],"release":{"new":{"name":"Usage export","owner":"grace","hypothesis":"CSV downloads replace export requests.",` +
		`"rollout":{"flag":"csv-export","old_path":"export/legacy.go","rollback":"turn csv-export off","steps":[{"audience":"everyone","health_check":"export errors","observe":"1h"}]}}}}`
	e.ok("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--"}, helper(t, "plan", first)...)...)
	e.ok("pat", "plan", "approve", "I1")
	if board := e.board(); len(board.Releases) != 1 || board.Releases[0].ID != "REL1" {
		t.Fatalf("releases = %+v", board.Releases)
	}
	conflicting := `{"slices":[{"title":"Import CSV","repo":"acme/app"}],"release":{"release":"REL1"}}`
	out, code := e.run("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--item", "I2", "--"}, helper(t, "plan", conflicting)...)...)
	if code == 0 || !strings.Contains(out, "is in workstream acme, not default") || !strings.Contains(out, "preserved plan at") {
		t.Fatal(out, code)
	}
	run := e.runRecord("R2")
	if !run.Closed || !strings.Contains(run.LastNote, "is in workstream acme, not default") {
		t.Fatalf("run = %+v", run)
	}
	for _, item := range e.board().Items {
		if item.ID == "I2" && (len(item.Proposal) != 0 || item.PlanResume != flow.ResumeDropped) {
			t.Fatalf("item = %+v", item)
		}
	}
}

func TestRunPlanningUnknownReleaseClosesRunAndPreservesThePlan(t *testing.T) {
	e := newEnv(t)
	e.ok("pat", "backlog", "sync", e.file("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
	e.ok("operator", "workstream", "set", "default", "--repos", "acme/app")
	plan := `{"slices":[{"title":"Export CSV","repo":"acme/app"}],"release":{"release":"REL9"}}`
	out, code := e.run("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--"}, helper(t, "plan", plan)...)...)
	if code == 0 || !strings.Contains(out, `unknown release "REL9"`) || !strings.Contains(out, "preserved plan at") {
		t.Fatal(out, code)
	}
	run := e.runRecord("R1")
	if !run.Closed || !strings.Contains(run.LastNote, `unknown release "REL9"`) {
		t.Fatalf("run = %+v", run)
	}
	if item := e.board().Items[0]; item.PlanRunID != "" || len(item.Proposal) != 0 {
		t.Fatalf("item = %+v", item)
	}
}
