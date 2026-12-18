package flow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func sentBackHeldHarness(t *testing.T) (*harness, planRun) {
	t.Helper()
	h := invalidPlanHarness(t)
	accepted := h.claimPlanRun()
	if err := h.proposeThroughRun(accepted, "", dependencySpecs(nil), nil); err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "split it smaller"))
	var last planRun
	for range flow.InvalidPlanHoldThreshold {
		last = h.refusedPlanRun(t)
	}
	h.assertHeld("I1")
	return h, last
}

func assertLiftWithoutGuidance(t *testing.T, lifter string) {
	h, last := sentBackHeldHarness(t)
	ask := h.assertHeld("I1")
	before := h.item("I1")

	if _, err := h.eng.LiftPlanHold(last.scoped, "planner", "", "I1"); flow.CodeOf(err) != flow.CodeForbidden || !strings.Contains(err.Error(), "run token") {
		t.Fatalf("lift with a run token = %v, want forbidden", err)
	}
	h.assertHeld("I1")
	if _, err := h.eng.LiftPlanHold(ctx(), "sam", "", "I1"); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("lift by a non-owner = %v, want forbidden", err)
	}
	h.assertHeld("I1")

	h.ok(h.eng.LiftPlanHold(ctx(), lifter, "", "I1"))
	h.assertNotHeld("I1")
	it := h.item("I1")
	if it.InvalidPlanStreak != 0 || it.PlanGuidance != "" || it.Status != flow.ItemPlanning {
		t.Fatalf("item after the lift = %+v", it)
	}
	if _, all := h.itemAsks("I1"); !slices.ContainsFunc(all, func(f flow.Flag) bool {
		return f.ID == ask.ID && f.Closed && f.AnsweredBy == lifter && strings.HasPrefix(f.Answer, flow.PlanHoldLiftedAnswer)
	}) {
		t.Fatalf("hold ask %s was not closed by %s: %+v", ask.ID, lifter, all)
	}
	if _, err := h.eng.LiftPlanHold(ctx(), lifter, "", "I1"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("second lift = %v, want conflict", err)
	}

	run := h.claimPlanRun()
	history := h.run(run.id).PlanHistory
	if history.OwnerGuidance || history.SendBackReason != "split it smaller" || strings.Contains(history.SendBackReason, unknownAfterRefusal) {
		t.Fatalf("brief guidance = %q (owner guidance %v), want the send-back reason and no guidance", history.SendBackReason, history.OwnerGuidance)
	}
	if !slices.Equal(history.SendBacks, before.SendBacks) || len(history.SendBacks) != 1 {
		t.Fatalf("send_backs = %+v, want %+v", history.SendBacks, before.SendBacks)
	}

	h.eng = h.reload()
	if replayed := h.run(run.id).PlanHistory; replayed.OwnerGuidance || replayed.SendBackReason != "split it smaller" {
		t.Fatalf("replayed brief = %+v", replayed)
	}
	if it := h.item("I1"); it.PlanHold != nil || it.PlanGuidance != "" {
		t.Fatalf("replayed item = %+v", it)
	}
}

func TestOwnerLiftsTheHoldWithoutGuidance(t *testing.T) {
	assertLiftWithoutGuidance(t, "pat")
}

func TestOperatorLiftsTheHoldWithoutGuidance(t *testing.T) {
	assertLiftWithoutGuidance(t, "operator")
}

func TestLiftWithoutGuidanceNeedsAHeldItem(t *testing.T) {
	h := invalidPlanHarness(t)
	if _, err := h.eng.LiftPlanHold(ctx(), "pat", "", "I1"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("lift of an unheld item = %v, want conflict", err)
	}
	if _, err := h.eng.LiftPlanHold(ctx(), "pat", "", "I9"); flow.CodeOf(err) != flow.CodeNotFound {
		t.Fatalf("lift of an unknown item = %v, want not found", err)
	}
}

func TestDropPlanOnAHeldItemClosesTheAskAndEndsTheHold(t *testing.T) {
	for _, dropper := range []string{"pat", "operator"} {
		t.Run(dropper, func(t *testing.T) {
			h := heldHarness(t)
			ask := h.assertHeld("I1")
			last := h.item("I1").LastPlanRunID
			scoped := flow.WithRunGrant(ctx(), flow.RunGrant{RunID: last, Actor: "planner"})
			if _, err := h.eng.DropPlan(scoped, "planner", "", "I1"); flow.CodeOf(err) != flow.CodeForbidden {
				t.Fatalf("drop with a run token = %v, want forbidden", err)
			}
			h.assertHeld("I1")

			h.ok(h.eng.DropPlan(ctx(), dropper, "", "I1"))
			check := func() {
				t.Helper()
				it := h.item("I1")
				if it.Status != flow.ItemDropped || it.PlanHold != nil || it.InvalidPlanStreak != 0 || it.PlanGuidance != "" || it.HoldsPlan {
					t.Fatalf("dropped held item = %+v (hold %+v)", it, it.PlanHold)
				}
				open, all := h.itemAsks("I1")
				if len(open) != 0 {
					t.Fatalf("asks left open after the drop: %+v", open)
				}
				if !slices.ContainsFunc(all, func(f flow.Flag) bool { return f.ID == ask.ID && f.Closed && f.Answer == "plan dropped" }) {
					t.Fatalf("hold ask %s not closed by the drop: %+v", ask.ID, all)
				}
			}
			check()
			if got := h.usage().Plan; got != 0 {
				t.Fatalf("Plan usage after the drop = %d", got)
			}
			if _, err := h.eng.LiftPlanHold(ctx(), dropper, "", "I1"); flow.CodeOf(err) != flow.CodeConflict {
				t.Fatalf("lift after the drop = %v, want conflict", err)
			}
			h.eng = h.reload()
			check()
		})
	}
}
