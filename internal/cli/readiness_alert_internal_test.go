package cli

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestReadinessAlertNamesEveryCauseInEveryCombination(t *testing.T) {
	for _, tc := range []struct {
		alert flow.ReadinessAlert
		want  string
	}{
		{flow.ReadinessAlert{Check: flow.FlowCheckSubmittedNoPR, Enabled: true, NoThreshold: true},
			"not covered: flow_health.submitted_no_pr has no threshold; no valid notification target"},
		{flow.ReadinessAlert{Check: flow.FlowCheckSubmittedNoPR, Enabled: true, NoThreshold: true, NotifyTarget: true},
			"not covered: flow_health.submitted_no_pr has no threshold"},
		{flow.ReadinessAlert{Check: flow.FlowCheckSubmittedNoPR, Enabled: true},
			"not covered: no valid notification target"},
		{flow.ReadinessAlert{Check: flow.FlowCheckSubmittedNoPR},
			"not covered: flow_health.submitted_no_pr is off; no valid notification target"},
		{flow.ReadinessAlert{Check: flow.FlowCheckNoRunner, Enabled: true, NotifyTarget: true, Covered: true},
			"covered by flow_health.no_runner and a notification target"},
		{flow.ReadinessAlert{NotifyTarget: true},
			"not covered: no flow-health check covers this case"},
	} {
		if got := readinessAlert(tc.alert); got != tc.want {
			t.Errorf("readinessAlert(%+v) = %q, want %q", tc.alert, got, tc.want)
		}
	}
}
