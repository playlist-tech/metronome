package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestCLIWorkstreamSetBranchCheck(t *testing.T) {
	e := newEnv(t)
	e.ok("operator", "workstream", "set", "default", "--branch-check", "off", "--branch-check-grace", "30m")
	if out, code := e.run("operator", "workstream", "set", "default", "--branch-check", "on", "--ready", "3"); code != 2 || !strings.Contains(out, "cannot be combined") {
		t.Fatalf("combined: %d %s", code, out)
	}
	if out, code := e.run("operator", "workstream", "set", "default", "--branch-check", "maybe"); code != 2 || !strings.Contains(out, "on or off") {
		t.Fatalf("bad value: %d %s", code, out)
	}
	var views []flow.WorkstreamView
	if err := json.Unmarshal([]byte(e.ok("operator", "workstream", "list", "--json")), &views); err != nil || len(views) != 1 {
		t.Fatal(views, err)
	}
	if got := views[0].BranchCheck; got.Enabled || got.Grace != "30m" || views[0].Sources["branch_check.enabled"] != flow.SettingSourceWorkstream {
		t.Fatalf("view = %+v %v", got, views[0].Sources)
	}
	e.ok("operator", "workstream", "set", "default", "--inherit", "branch_check.enabled,branch_check.grace")
	if err := json.Unmarshal([]byte(e.ok("operator", "workstream", "list", "--json")), &views); err != nil || !views[0].BranchCheck.Enabled || views[0].BranchCheck.Grace != "15m0s" {
		t.Fatal(views, err)
	}
}
