package instance

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamDefaultsBranchCheck(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"branch_check":{"enabled":false,"grace":"45m"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := cfg.WorkstreamDefaults.Flow()
	if err != nil {
		t.Fatal(err)
	}
	check := defaults.BranchCheck
	if check.Enabled == nil || *check.Enabled || check.Grace == nil || *check.Grace != "45m" {
		t.Fatalf("branch check defaults = %+v", check)
	}
	if _, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"branch_check":{"on":true}}}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown field accepted: %v", err)
	}
	if _, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"branch_check":{"grace":"10s"}}}`)); err == nil || !strings.Contains(err.Error(), "branch_check.grace") {
		t.Fatalf("short grace accepted: %v", err)
	}
	cfg, err = Parse(strings.NewReader(`{"version":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if defaults, err = cfg.WorkstreamDefaults.Flow(); err != nil || defaults.BranchCheck != (flow.PartialBranchCheck{}) {
		t.Fatalf("unset defaults = %+v %v", defaults.BranchCheck, err)
	}
	if builtIn := flow.DefaultBranchCheckSettings(); !builtIn.Enabled || builtIn.GraceDuration() != 15*time.Minute {
		t.Fatalf("built-in = %+v", builtIn)
	}
}
