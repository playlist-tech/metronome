package cli_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func TestCLIWorkstreamSetFlowHealth(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--flow-health", "stage_age=on", "--flow-health", "drop_streak=on", "--flow-health-open-item", "drop_streak=on")
	if out, code := e.Run("operator", "workstream", "set", "default", "--flow-health", "stage_age=on", "--ready", "3"); code != 2 || !strings.Contains(out, "cannot be combined") {
		t.Fatalf("combined: %d %s", code, out)
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--flow-health", "queue_depth=on"); code != 2 || !strings.Contains(out, "unknown flow-health check") {
		t.Fatalf("unknown check: %d %s", code, out)
	}
	var views []flow.WorkstreamView
	if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || len(views) != 1 {
		t.Fatal(views, err)
	}
	view := views[0]
	want := flow.FlowHealthSettings{StageAge: flow.StageAgeCheck{FlowHealthCheck: flow.FlowHealthCheck{Enabled: true}}, DropStreak: flow.DropStreakCheck{FlowHealthCheck: flow.FlowHealthCheck{Enabled: true, OpenItem: true}, Threshold: flow.DefaultDropStreakThreshold}}
	if view.FlowHealth != want || view.Sources["flow_health.stage_age.enabled"] != flow.SettingSourceWorkstream ||
		view.Sources["flow_health.stage_age.open_item"] != flow.SettingSourceBuiltIn || view.Sources["flow_health.drop_streak.open_item"] != flow.SettingSourceWorkstream {
		t.Fatalf("view = %+v %v", view.FlowHealth, view.Sources)
	}
	e.OK("operator", "workstream", "set", "default", "--flow-health-threshold", "drop_streak=5")
	if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || views[0].FlowHealth.DropStreak.Threshold != 5 || views[0].Sources["flow_health.drop_streak.threshold"] != flow.SettingSourceWorkstream {
		t.Fatal(views, err)
	}
	e.OK("operator", "workstream", "set", "default", "--flow-health", "submitted_no_pr=on", "--flow-health-threshold", "submitted_no_pr=6h")
	if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || !views[0].FlowHealth.SubmittedNoPR.Enabled ||
		views[0].FlowHealth.SubmittedNoPR.Threshold != "6h0m0s" || views[0].Sources["flow_health.submitted_no_pr.threshold"] != flow.SettingSourceWorkstream {
		t.Fatal(views, err)
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--flow-health-threshold", "submitted_no_pr=10s"); code == 0 || !strings.Contains(out, "flow_health.submitted_no_pr.threshold") {
		t.Fatalf("bad submitted_no_pr threshold: %d %s", code, out)
	}
	for _, value := range []string{"stage_age=2", "drop_streak=many", "submitted_no_pr="} {
		if out, code := e.Run("operator", "workstream", "set", "default", "--flow-health-threshold", value); code != 2 {
			t.Fatalf("threshold %s: %d %s", value, code, out)
		}
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--flow-health-threshold", "drop_streak=0"); code == 0 || !strings.Contains(out, "threshold must be 1 to 100") {
		t.Fatalf("zero threshold: %d %s", code, out)
	}
	e.OK("operator", "workstream", "set", "default", "--inherit", "flow_health.stage_age.enabled")
	if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || views[0].FlowHealth.StageAge.Enabled || views[0].Sources["flow_health.stage_age.enabled"] != flow.SettingSourceBuiltIn {
		t.Fatal(views, err)
	}
	e.OK("operator", "workstream", "set", "default", "--flow-health-stage-age", "review=4h", "--flow-health", "stage_age=on")
	if out, code := e.Run("operator", "workstream", "set", "default", "--flow-health-stage-age", "review=10s"); code == 0 || !strings.Contains(out, "flow_health.stage_age.thresholds.review") {
		t.Fatalf("bad threshold: %d %s", code, out)
	}
	if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || views[0].FlowHealth.StageAge.Thresholds.Review != "4h0m0s" ||
		views[0].Sources["flow_health.stage_age.thresholds.review"] != flow.SettingSourceWorkstream {
		t.Fatal(views, err)
	}
}

func configLoops(board api.Board) []supervise.LoopStatus {
	return slices.DeleteFunc(slices.Clone(board.Loops), func(loop supervise.LoopStatus) bool { return loop.Kind == "flow_health" })
}
