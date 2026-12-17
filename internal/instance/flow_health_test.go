package instance

import (
	"strings"
	"testing"
)

func TestWorkstreamDefaultsFlowHealth(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"flow_health":{"stopped_loops":{"enabled":true},"drop_streak":{"open_item":true}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := cfg.WorkstreamDefaults.Flow()
	if err != nil {
		t.Fatal(err)
	}
	health := defaults.FlowHealth
	if health.StoppedLoops.Enabled == nil || !*health.StoppedLoops.Enabled || health.StoppedLoops.OpenItem != nil ||
		health.DropStreak.OpenItem == nil || !*health.DropStreak.OpenItem || health.DropStreak.Enabled != nil || health.StageAge.Enabled != nil {
		t.Fatalf("flow health defaults = %+v", health)
	}
	if _, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"flow_health":{"stage_age":{"on":true}}}}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown field accepted: %v", err)
	}
	if _, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"flow_health":{"drop_streak":{"threshold":0}}}}`)); err == nil || !strings.Contains(err.Error(), "threshold must be 1 to 100") {
		t.Fatalf("zero threshold accepted: %v", err)
	}
	cfg, err = Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"flow_health":{"drop_streak":{"enabled":true,"threshold":5}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if defaults, err = cfg.WorkstreamDefaults.Flow(); err != nil || defaults.FlowHealth.DropStreak.Threshold == nil || *defaults.FlowHealth.DropStreak.Threshold != 5 {
		t.Fatalf("threshold defaults = %+v %v", defaults.FlowHealth, err)
	}
}

func TestWorkstreamDefaultsStageAgeThresholds(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"version": 1, "workstream_defaults": {"flow_health": {"stage_age": {"enabled": true, "thresholds": {"review": "4h", "plan": "24h"}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := cfg.WorkstreamDefaults.Flow()
	if err != nil {
		t.Fatal(err)
	}
	thresholds := defaults.FlowHealth.StageAge.Thresholds
	if thresholds.Review == nil || *thresholds.Review != "4h0m0s" || thresholds.Plan == nil || *thresholds.Plan != "24h0m0s" || thresholds.Backlog != nil {
		t.Fatalf("thresholds = %+v", thresholds)
	}
	if _, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"flow_health":{"stage_age":{"thresholds":{"review":"1d"}}}}}`)); err == nil || !strings.Contains(err.Error(), "flow_health.stage_age.thresholds.review") {
		t.Fatalf("invalid threshold accepted: %v", err)
	}
}

func TestWorkstreamDefaultsSubmittedNoPRThreshold(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"version": 1, "workstream_defaults": {"flow_health": {"submitted_no_pr": {"enabled": true, "threshold": "4h"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := cfg.WorkstreamDefaults.Flow()
	if err != nil {
		t.Fatal(err)
	}
	check := defaults.FlowHealth.SubmittedNoPR
	if check.Enabled == nil || !*check.Enabled || check.Threshold == nil || *check.Threshold != "4h0m0s" || defaults.FlowHealth.StageAge.Enabled != nil {
		t.Fatalf("submitted_no_pr defaults = %+v", check)
	}
	for _, bad := range []string{"1d", "30s", "721h"} {
		if _, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"flow_health":{"submitted_no_pr":{"threshold":"` + bad + `"}}}}`)); err == nil || !strings.Contains(err.Error(), "flow_health.submitted_no_pr.threshold") {
			t.Fatalf("invalid threshold %s accepted: %v", bad, err)
		}
	}
}
