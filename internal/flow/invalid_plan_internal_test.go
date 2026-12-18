package flow

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// A third refused run whose lease expires while its remote task is unconfirmed must keep the Plan slot: the hold
// waits, as parking does, until the verify ask confirms the task ended, so no other item is claimed into Plan beside it.
func TestInvalidPlanHoldKeepsPlanSlotWhileRemoteRunPending(t *testing.T) {
	now := time.Now()
	cfg := DefaultConfig()
	for _, remote := range []bool{false, true} {
		s := NewState()
		it := &Item{ID: "I1", Owner: "pat", Status: ItemPlanning, Workstream: DefaultWorkstream, PlanRunID: "R1", HoldsPlan: true,
			InvalidPlanStreak: InvalidPlanHoldThreshold - 1}
		s.Items[it.ID] = it
		s.Items["I2"] = &Item{ID: "I2", Owner: "pat", Status: ItemReady, Workstream: DefaultWorkstream}
		ref := DispatcherRef{Workstream: DefaultWorkstream, Name: "build", Origin: "stored", Revision: 1}
		dispatcher := &StoredDispatcher{}
		if remote {
			dispatcher.Pending = &PendingDispatcherUpdate{AffectedRuns: []string{"R1"}}
		}
		s.Workstreams[DefaultWorkstream].Dispatchers = map[string]*StoredDispatcher{"build": dispatcher}
		s.Runs["R1"] = &Run{ID: "R1", Stage: "plan", ItemID: it.ID, LeaseUntil: now.Add(-time.Second), Dispatcher: &ref, InvalidPlan: "bad plan"}
		d := &decider{s: s, cfg: cfg, now: now, actor: "metronome"}
		d.tick()
		d.holdInvalidPlans()
		d.protectPendingClosures()
		counts := map[string]int{}
		var verify int
		for _, ev := range d.events {
			counts[ev.Type]++
			if ev.Type == EvFlagRaised {
				var p flagRaised
				if err := json.Unmarshal(ev.Data, &p); err != nil {
					t.Fatal(err)
				}
				if p.UnconfirmedRemote != nil {
					verify++
				}
			}
		}
		if counts[EvRunClosed] != 1 || counts[EvItemParked] != 0 {
			t.Fatalf("remote=%v: events=%+v", remote, d.events)
		}
		if remote && (counts[EvPlanHeld] != 0 || verify != 1 || counts[EvFlagRaised] != 1) {
			t.Fatalf("remote run pending: events=%+v", d.events)
		}
		if !remote && (counts[EvPlanHeld] != 1 || verify != 0 || counts[EvFlagRaised] != 1) {
			t.Fatalf("local run: events=%+v", d.events)
		}
		for i, ev := range d.events {
			ev.ID, ev.Seq = fmt.Sprintf("e%d", i), int64(i+1)
			if err := s.Apply(ev); err != nil {
				t.Fatal(err)
			}
		}
		if got := s.Items[it.ID]; got.HoldsPlan != remote || (got.PlanHold == nil) != remote || got.Status != ItemPlanning {
			t.Fatalf("remote=%v: item=%+v", remote, got)
		}
		if got := s.StageUsage(DefaultWorkstream).Plan; (got == 1) != remote {
			t.Fatalf("remote=%v: Plan usage=%d", remote, got)
		}
		if remote && s.Items[it.ID].InvalidPlanStreak != InvalidPlanHoldThreshold {
			t.Fatalf("streak = %d, want the refused run counted", s.Items[it.ID].InvalidPlanStreak)
		}
	}
}
