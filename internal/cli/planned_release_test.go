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
