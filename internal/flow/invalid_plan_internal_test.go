package flow

import (
	"encoding/json"
	"fmt"
	"strings"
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

func ownerlessHoldEngine(t *testing.T, workstreamOwners []string) (*Engine, *Flag) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Operators = []string{"op"}
	eng, err := NewEngine(t.Context(), cfg, &holdTestStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	eng.state.Workstreams[DefaultWorkstream] = &Workstream{Name: DefaultWorkstream, Owners: workstreamOwners, Collaborators: []string{"sam"}}
	eng.state.Items["I1"] = &Item{ID: "I1", Workstream: DefaultWorkstream, Status: ItemPlanning, PredictedTier: 2, PlanRunID: "R1", HoldsPlan: true,
		InvalidPlanStreak: InvalidPlanHoldThreshold - 1}
	eng.state.Runs["R1"] = &Run{ID: "R1", Stage: "plan", ItemID: "I1", LeaseUntil: time.Now().Add(-time.Hour), InvalidPlan: "bad plan"}
	if _, err := eng.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	it := eng.state.Items["I1"]
	if it.PlanHold == nil {
		t.Fatalf("item not held: %+v", it)
	}
	return eng, eng.state.Flags[it.PlanHold.FlagID]
}

func TestOwnerlessPlanHoldAskIsAnsweredByTheAddressedWorkstreamOwner(t *testing.T) {
	eng, ask := ownerlessHoldEngine(t, []string{"zoe", "lead"})
	if ask.Owner != "lead" || ask.Answerer != AnswererWorkstreamOwner {
		t.Fatalf("hold ask owner = %q answerer = %q, want lead and %q", ask.Owner, ask.Answerer, AnswererWorkstreamOwner)
	}
	for _, actor := range []string{"sam", "planner"} {
		if _, err := eng.ResolveFlag(t.Context(), actor, "", ask.ID, "Use acme/app only."); CodeOf(err) != CodeForbidden {
			t.Fatalf("%s answering the ownerless hold ask = %v, want forbidden", actor, err)
		}
		if it := eng.state.Items["I1"]; it.PlanHold == nil || it.PlanGuidance != "" {
			t.Fatalf("refused answer changed the item: %+v", it)
		}
	}
	if _, err := eng.ResolveFlag(t.Context(), "lead", "", ask.ID, "Use acme/app only."); err != nil {
		t.Fatalf("addressed workstream owner answering = %v", err)
	}
	if it := eng.state.Items["I1"]; it.PlanHold != nil || it.InvalidPlanStreak != 0 || it.PlanGuidance != "Use acme/app only." {
		t.Fatalf("item after the answer = %+v", it)
	}
}

func TestOwnerlessPlanHoldAskIsAnsweredByAnotherWorkstreamOwnerOrAnOperator(t *testing.T) {
	for _, actor := range []string{"zoe", "op"} {
		t.Run(actor, func(t *testing.T) {
			eng, ask := ownerlessHoldEngine(t, []string{"zoe", "lead"})
			if _, err := eng.ResolveFlag(t.Context(), actor, "", ask.ID, "Use acme/app only."); err != nil {
				t.Fatalf("%s answering = %v", actor, err)
			}
			if it := eng.state.Items["I1"]; it.PlanHold != nil || it.InvalidPlanStreak != 0 || it.PlanGuidance != "Use acme/app only." {
				t.Fatalf("item after the answer = %+v", it)
			}
		})
	}
}

func TestOwnerlessPlanHoldAskIsAnsweredByAnOwnerTheItemGainsWhileHeld(t *testing.T) {
	eng, ask := ownerlessHoldEngine(t, []string{"zoe", "lead"})
	eng.state.Workstreams[DefaultWorkstream].Collaborators = []string{"sam", "kim"}
	if _, err := eng.SetOwner(t.Context(), "op", "", "I1", "sam"); err != nil {
		t.Fatal(err)
	}
	if it := eng.state.Items["I1"]; it.Owner != "sam" || it.PlanHold == nil {
		t.Fatalf("item after gaining an owner = %+v", it)
	}
	if f := eng.state.Flags[ask.ID]; f.Closed || f.Owner != "lead" || f.Answerer != AnswererWorkstreamOwner {
		t.Fatalf("hold ask after the item gained an owner = %+v", f)
	}
	if _, err := eng.ResolveFlag(t.Context(), "kim", "", ask.ID, "Use acme/app only."); CodeOf(err) != CodeForbidden {
		t.Fatalf("kim answering = %v, want forbidden", err)
	}
	if _, err := eng.ResolveFlag(t.Context(), "sam", "", ask.ID, "Use acme/app only."); err != nil {
		t.Fatalf("new item owner answering = %v", err)
	}
	if it := eng.state.Items["I1"]; it.PlanHold != nil || it.InvalidPlanStreak != 0 || it.PlanGuidance != "Use acme/app only." {
		t.Fatalf("item after the answer = %+v", it)
	}
}

func TestOwnerlessPlanHoldRefusalNamesTheAddressedWorkstreamOwner(t *testing.T) {
	eng, ask := ownerlessHoldEngine(t, []string{"zoe", "lead"})
	err := eng.state.checkAnswerer(eng.cfg, ask, "sam")
	if CodeOf(err) != CodeForbidden || err == nil || !strings.Contains(err.Error(), "addressed workstream owner lead") || !strings.Contains(err.Error(), "it stays open") {
		t.Fatalf("refusal = %v, want it to name the addressed workstream owner lead", err)
	}
}

func TestOwnerlessPlanHoldWithoutWorkstreamOwnersKeepsTheItemOwnerAnswerer(t *testing.T) {
	_, ask := ownerlessHoldEngine(t, nil)
	if ask.Owner != "" || ask.Answerer != AnswererItemOwner {
		t.Fatalf("hold ask owner = %q answerer = %q, want no owner and %q", ask.Owner, ask.Answerer, AnswererItemOwner)
	}
}

func TestOwnerlessPlanHoldAskServesAndNamesTheWorkstreamOwnerAnswerer(t *testing.T) {
	eng, ask := ownerlessHoldEngine(t, []string{"zoe", "lead"})
	if got := eng.state.viewAnswerer(ask); got != AnswererWorkstreamOwner {
		t.Fatalf("served answerer = %q, want %q", got, AnswererWorkstreamOwner)
	}
	_, err := eng.ResolveFlag(t.Context(), "sam", "", ask.ID, "Use acme/app only.")
	if want := "(who may answer: the addressed workstream owner, a workstream owner or the item owner)"; CodeOf(err) != CodeForbidden || err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("refusal = %v, want forbidden ending %q", err, want)
	}
}
