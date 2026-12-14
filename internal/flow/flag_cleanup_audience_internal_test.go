package flow

import (
	"testing"
	"time"
)

func TestFlagCleanupIsFiledOnlyForARolloutThatReachedEveryone(t *testing.T) {
	for _, tc := range []struct {
		last string
		want bool
	}{{"everyone", true}, {"100%", true}, {"25%", false}, {"internal", false}} {
		t.Run(tc.last, func(t *testing.T) {
			s := NewState()
			rolledOut := time.Unix(1_000_000, 0)
			s.Items["I1"] = &Item{ID: "I1", Workstream: DefaultWorkstream, Status: ItemDone}
			s.PlannedReleases = map[string]*PlannedRelease{"REL1": {
				ID: "REL1", Workstream: DefaultWorkstream, Name: "n", Owner: "grace", Status: PlannedReleaseRolledOut, RolledOutAt: rolledOut,
				Members: []ReleaseMember{{ItemID: "I1"}},
				Rollout: &ReleaseRollout{Flag: "f", OldPath: "p", Rollback: "r", Steps: []RolloutStep{
					{Audience: "internal", HealthCheck: "c", Observe: "0s"}, {Audience: tc.last, HealthCheck: "c", Observe: "0s"},
				}},
			}}
			d := &decider{s: s, now: rolledOut.Add(defaultCleanupSoak)}
			d.tickPlannedReleases()
			filed := false
			for _, e := range d.events {
				if e.Type == EvFlagCleanupFiled {
					filed = true
				}
			}
			if filed != tc.want {
				t.Fatalf("last step %q: cleanup filed = %v, want %v", tc.last, filed, tc.want)
			}
		})
	}
}
