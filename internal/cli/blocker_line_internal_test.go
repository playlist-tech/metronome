package cli

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBlockerLineNamesCyclesAndMissingNodes(t *testing.T) {
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		blocker flow.SliceBlocker
		want    string
	}{
		{flow.SliceBlocker{SliceID: "I1.1", Kind: flow.BlockerSlice, ID: "I1.1", Chain: []string{"I1.2", "I1.1"}, End: flow.BlockerCycle, Behind: 2},
			"I1.1: blocked: I1.1 waits on itself in a cycle (I1.2 -> I1.1)"},
		{flow.SliceBlocker{SliceID: "I1.3", Kind: flow.BlockerSlice, ID: "I1.9", Chain: []string{"I1.9"}, End: flow.BlockerMissing, Behind: 1},
			"I1.3: blocked: slice I1.9 is not in Metronome (I1.9)"},
		{flow.SliceBlocker{SliceID: "I2.1", Kind: flow.BlockerSlice, ID: "I1.4", WaitingFor: "a runner to claim it", Chain: []string{"I1.4"}, End: flow.BlockerActionable, Behind: 1},
			"I2.1: blocked by slice I1.4 waiting for a runner to claim it, 1 slice waiting behind it"},
		{flow.SliceBlocker{SliceID: "I2.2", Kind: flow.BlockerItem, ID: "I3", Ref: "ACME-3", Owner: "kim", WaitingFor: "a plan", LastMoved: now.Add(-90 * time.Minute), Chain: []string{"I3"}, End: flow.BlockerActionable, Behind: 3},
			"I2.2: blocked by item I3 (ACME-3) waiting for a plan, owner kim, last moved 1h30m0s ago, 3 slices waiting behind it"},
	} {
		if got := blockerLine(tc.blocker, now); got != tc.want {
			t.Errorf("blockerLine = %q, want %q", got, tc.want)
		}
	}
}
