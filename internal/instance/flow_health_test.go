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
