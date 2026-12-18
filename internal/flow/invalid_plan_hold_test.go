package flow_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func (h *harness) itemAsks(itemID string) (open []flow.Flag, all []flow.Flag) {
	h.t.Helper()
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Subject == (flow.Subject{Kind: flow.SubjectItem, ID: itemID}) {
				all = append(all, *f)
				if !f.Closed {
					open = append(open, *f)
				}
			}
		}
	})
	return open, all
}

func (h *harness) assertHeld(itemID string) flow.Flag {
	h.t.Helper()
	it := h.item(itemID)
	if it.PlanHold == nil {
		h.t.Fatalf("item %s is not held: %+v", itemID, it)
	}
	open, all := h.itemAsks(itemID)
	answers := 0
	for _, f := range all {
		if f.Ask == flow.AskAnswer {
			answers++
		}
	}
	if len(open) != 1 || answers != 1 {
		h.t.Fatalf("item %s has %d open asks and %d answer asks, want exactly one", itemID, len(open), answers)
	}
	if open[0].ID != it.PlanHold.FlagID {
		h.t.Fatalf("hold names ask %s, open ask is %s", it.PlanHold.FlagID, open[0].ID)
	}
	return open[0]
}

func (h *harness) assertNotHeld(itemID string) {
	h.t.Helper()
	if it := h.item(itemID); it.PlanHold != nil {
		h.t.Fatalf("item %s is held: %+v", itemID, it.PlanHold)
	}
	if open, _ := h.itemAsks(itemID); len(open) != 0 {
		h.t.Fatalf("item %s has open asks %+v", itemID, open)
	}
}

func TestThirdInvalidPlanRefusalHoldsTheItemAndAsksTheOwner(t *testing.T) {
	h := invalidPlanHarness(t)
	h.refusedPlanRun(t)
	h.refusedPlanRun(t)
	h.assertNotHeld("I1")
	last := h.refusedPlanRun(t)

	ask := h.assertHeld("I1")
	if ask.Ask != flow.AskAnswer || ask.Owner != "pat" {
		t.Fatalf("hold ask = %+v, want an answer ask to the item owner", ask)
	}
	if !strings.Contains(ask.Question, unknownAfterRefusal) || !strings.Contains(ask.Question, last.id) {
		t.Fatalf("hold ask does not name the last refusal: %q", ask.Question)
	}
	it := h.item("I1")
	if it.PlanHold.RunID != last.id || it.PlanHold.Message != unknownAfterRefusal || it.Status != flow.ItemPlanning || it.HoldsPlan {
		t.Fatalf("held item = %+v (hold %+v)", it, it.PlanHold)
	}
	var types []string
	for _, ev := range h.eng.EventsAfter(0, 1000) {
		types = append(types, ev.Type)
	}
	if n := strings.Count(strings.Join(types, " "), flow.EvPlanHeld); n != 1 {
		t.Fatalf("log holds %d plan_held events, want 1", n)
	}
}

func TestInvalidPlanHoldCountsOnlyConsecutiveRefusals(t *testing.T) {
	h := invalidPlanHarness(t)
	h.refusedPlanRun(t)
	h.refusedPlanRun(t)
	accepted := h.claimPlanRun()
	if err := h.proposeThroughRun(accepted, "", dependencySpecs(nil), nil); err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "split it smaller"))
	h.refusedPlanRun(t)
	h.assertNotHeld("I1")
	if got := h.invalidPlanStreak(); got != 1 {
		t.Fatalf("streak = %d, want 1 after an accepted proposal reset it", got)
	}

	h.refusedPlanRun(t)
	released := h.claimPlanRun()
	h.ok(h.eng.ReleaseRun(released.scoped, "planner", "", released.id))
	h.giveUpPlanRun(h.claimPlanRun(), "invalid plan: "+unknownAfterRefusal)
	h.assertNotHeld("I1")
	h.refusedPlanRun(t)
	h.assertHeld("I1")
}

func TestInvalidPlanHoldFromAnExpiredRefusedRun(t *testing.T) {
	h := invalidPlanHarness(t)
	h.refusedPlanRun(t)
	h.refusedPlanRun(t)
	run := h.claimPlanRun()
	if err := h.proposeThroughRun(run, "", unknownAfterSpecs(), nil); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	h.clock.advance(h.cfg.Lease + time.Second)
	h.ok(h.eng.Tick(ctx()))
	if r := h.run(run.id); r.ClosedReason != flow.CloseLeaseExpired {
		t.Fatalf("run = %+v", r)
	}
	h.assertHeld("I1")
}

// A tick that closes the third refused run after its lease and the stall timeout have both passed parks the item;
// the park closes the item's asks, so the same commit must not hold it and raise a new one.
func TestStalledThirdRefusedRunParksWithoutAHold(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Limits.Plan = 1 })
	h.backlog(2)
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	h.refusedPlanRun(t)
	h.refusedPlanRun(t)
	run := h.claimPlanRun()
	if err := h.proposeThroughRun(run, "", unknownAfterSpecs(), nil); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	h.clock.advance(h.cfg.Lease + h.cfg.StallTimeout + time.Second)
	h.ok(h.eng.Tick(ctx()))
	if r := h.run(run.id); r.ClosedReason != flow.CloseLeaseExpired {
		t.Fatalf("run = %+v", r)
	}
	h.assertNotHeld("I1")
	if it := h.item("I1"); it.Status != flow.ItemReady || !it.Front || it.HoldsPlan {
		t.Fatalf("parked item = %+v", it)
	}
	for _, ev := range h.eng.EventsAfter(0, 1000) {
		if ev.Type == flow.EvPlanHeld {
			t.Fatalf("log holds a plan_held event for a parked item: %s", ev.Data)
		}
	}
	claim, ok := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "")))
	if !ok || claim.ItemID != "I1" {
		t.Fatalf("automatic claim after the park = %+v, want the parked item at the front", claim)
	}
}

func TestOtherPlanningFailuresNeverStartTheHold(t *testing.T) {
	for _, c := range []struct {
		name  string
		close func(h *harness)
	}{
		{"command exits before proposing", func(h *harness) { h.giveUpPlanRun(h.claimPlanRun(), "command exited 1") }},
		{"killed runner", func(h *harness) {
			h.giveUpPlanRun(h.claimPlanRun(), "command killed by signal: killed")
		}},
		{"lease timeout", func(h *harness) {
			h.claimPlanRun()
			h.clock.advance(h.cfg.Lease + time.Second)
			h.ok(h.eng.Tick(ctx()))
		}},
		{"refusal not about plan content", func(h *harness) {
			run := h.claimPlanRun()
			decisions := []flow.PlanDecision{{Question: "", Assumed: "CSV"}}
			if err := h.proposeThroughRun(run, "", dependencySpecs(nil), decisions); flow.CodeOf(err) != flow.CodeInvalid {
				h.t.Fatal(err)
			}
			h.giveUpPlanRun(run, "invalid plan: decision 1 needs a question")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := invalidPlanHarness(t)
			for range flow.InvalidPlanHoldThreshold {
				c.close(h)
				h.assertNotHeld("I1")
			}
			h.refusedPlanRun(t)
			h.refusedPlanRun(t)
			c.close(h)
			h.assertNotHeld("I1")
			if got := h.invalidPlanStreak(); got != 2 {
				t.Fatalf("streak = %d, want 2", got)
			}
		})
	}
}

func heldHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Limits.Plan = 1 })
	h.backlog(2)
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	for range flow.InvalidPlanHoldThreshold {
		h.refusedPlanRun(t)
	}
	h.assertHeld("I1")
	return h
}

func TestHeldItemRefusesEveryPlanningClaim(t *testing.T) {
	h := heldHarness(t)
	ask := h.assertHeld("I1")
	if _, err := h.eng.ClaimPlan(flow.WithAuth(ctx(), "https://example.com", "planner"), "planner", "", "laptop", "", "I1"); flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "waits on ask "+ask.ID) {
		t.Fatalf("directed claim of a held item = %v", err)
	}

	h.ok(h.eng.Assign(ctx(), "pat", "", "I1", "laptop"))
	if _, err := h.eng.ClaimPlanAssigned(ctx(), "laptop", "", "laptop", "", "I1"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("directed assigned claim of a held item = %v", err)
	}
	if _, err := h.eng.ClaimPlanAssigned(ctx(), "laptop", "", "laptop", "", ""); flow.CodeOf(err) != flow.CodeNoWork {
		t.Fatalf("assigned claim with only a held item = %v", err)
	}
	h.ok(h.eng.Unassign(ctx(), "pat", "", "I1"))

	if got := h.usage().Plan; got != 0 {
		t.Fatalf("held item uses %d Plan slots, want 0", got)
	}
	claim, ok := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "")))
	if !ok || claim.ItemID != "I2" {
		t.Fatalf("automatic claim = %+v, want I2 in the slot the held item freed", claim)
	}
	if _, err := h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", ""); err == nil {
		t.Fatalf("a second automatic claim took the held item: %v", err)
	}
	if it := h.item("I1"); it.PlanRunID != "" {
		t.Fatalf("held item was claimed: %+v", it)
	}
}

func TestPlanHoldSurvivesTicksAndReload(t *testing.T) {
	h := heldHarness(t)
	ask := h.assertHeld("I1")
	for range 3 {
		h.clock.advance(time.Hour)
		h.ok(h.eng.Tick(ctx()))
	}
	h.eng = h.reload()
	h.ok(h.eng.Tick(ctx()))
	if again := h.assertHeld("I1"); again.ID != ask.ID {
		t.Fatalf("ask %s replaced by %s", ask.ID, again.ID)
	}
	if got := h.usage().Plan; got != 0 {
		t.Fatalf("held item uses %d Plan slots after reload, want 0", got)
	}
	if _, err := h.eng.ClaimPlan(flow.WithAuth(ctx(), "https://example.com", "planner"), "planner", "", "laptop", "", "I1"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("claim after reload = %v", err)
	}
}

func TestOwnerAnswerLiftsTheHoldAsPlanningGuidance(t *testing.T) {
	h := invalidPlanHarness(t)
	accepted := h.claimPlanRun()
	if err := h.proposeThroughRun(accepted, "", dependencySpecs(nil), nil); err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "split it smaller"))
	for range flow.InvalidPlanHoldThreshold {
		h.refusedPlanRun(t)
	}
	ask := h.assertHeld("I1")
	before := h.item("I1")
	if before.SendBackReason != "split it smaller" || len(before.SendBacks) != 1 {
		t.Fatalf("send-backs before the answer = %q %+v", before.SendBackReason, before.SendBacks)
	}

	const guidance = "Drop after_items; ACME-9 is tracked elsewhere."
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, guidance))
	h.assertNotHeld("I1")
	if it := h.item("I1"); it.InvalidPlanStreak != 0 {
		t.Fatalf("streak after the lift = %d, want 0", it.InvalidPlanStreak)
	}

	run := h.claimPlanRun()
	history := h.run(run.id).PlanHistory
	if history.SendBackReason != guidance || !history.OwnerGuidance || history.SendBackReasonStale {
		t.Fatalf("brief guidance = %q (owner guidance %v)", history.SendBackReason, history.OwnerGuidance)
	}
	if !slices.Equal(history.SendBacks, before.SendBacks) {
		t.Fatalf("send_backs = %+v, want %+v", history.SendBacks, before.SendBacks)
	}
	if it := h.item("I1"); it.SendBackReason != "split it smaller" || !it.HoldsPlan {
		t.Fatalf("item after the lift = %+v", it)
	}
	encoded, err := json.Marshal(history)
	if err != nil || !strings.Contains(string(encoded), `"owner_guidance":true`) || !strings.Contains(string(encoded), `"send_back_reason":"`+guidance+`"`) {
		t.Fatalf("brief history = %s (%v)", encoded, err)
	}

	h.eng = h.reload()
	if replayed := h.run(run.id).PlanHistory; replayed.SendBackReason != guidance || !replayed.OwnerGuidance {
		t.Fatalf("replayed guidance = %+v", replayed)
	}
	if err := h.proposeThroughRun(run, "", dependencySpecs(nil), nil); err != nil {
		t.Fatal(err)
	}
	if it := h.item("I1"); it.PlanGuidance != "" {
		t.Fatalf("guidance outlived an accepted proposal: %q", it.PlanGuidance)
	}
}

func TestLiftedHoldWaitsForAFreePlanSlot(t *testing.T) {
	h := heldHarness(t)
	ask := h.assertHeld("I1")
	h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", ""))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "Use acme/app only."))
	if _, err := h.eng.ClaimPlan(flow.WithAuth(ctx(), "https://example.com", "planner"), "planner", "", "laptop", "", "I1"); flow.CodeOf(err) != flow.CodeNoCapacity {
		t.Fatalf("claim of a lifted item while Plan is full = %v", err)
	}
	if got := h.usage().Plan; got != 1 {
		t.Fatalf("Plan usage = %d, want 1", got)
	}
}

// A log written by a binary that records plan_refused but not plan_held replays with its streak and no hold.
func TestLogWithoutPlanHeldReplaysWithoutAHold(t *testing.T) {
	h := invalidPlanHarness(t)
	for range flow.InvalidPlanHoldThreshold {
		h.refusedPlanRun(t)
	}
	held := h.item("I1").PlanHold
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	old := store.NewMemory()
	var kept []flow.Event
	for _, ev := range events {
		if ev.Type == flow.EvPlanHeld {
			continue
		}
		if ev.Type == flow.EvFlagRaised && strings.Contains(string(ev.Data), `"flag_id":"`+held.FlagID+`"`) {
			continue
		}
		ev.Seq = 0
		kept = append(kept, ev)
	}
	if _, err := old.Append(ctx(), kept); err != nil {
		t.Fatal(err)
	}
	h.store = old
	h.eng = h.reload()
	it := h.item("I1")
	if it.PlanHold != nil || it.InvalidPlanStreak != flow.InvalidPlanHoldThreshold || !it.HoldsPlan || it.PlanGuidance != "" {
		t.Fatalf("replayed item = %+v", it)
	}
	if open, _ := h.itemAsks("I1"); len(open) != 0 {
		t.Fatalf("replay raised asks %+v", open)
	}
}

// The refused run's close starts the planning stall clock; neither the hold nor an answer given after StallTimeout
// may let that clock park the item out of Planning.
func TestLateAnswerToAPlanHoldResumesPlanningInsteadOfParking(t *testing.T) {
	h := heldHarness(t)
	ask := h.assertHeld("I1")
	h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", ""))

	h.clock.advance(h.cfg.StallTimeout + time.Minute)
	h.ok(h.eng.Tick(ctx()))
	if it := h.item("I1"); it.Status != flow.ItemPlanning || it.Front || !it.PlanStalledAt.IsZero() {
		t.Fatalf("held item after a tick past StallTimeout = %+v", it)
	}
	h.assertHeld("I1")

	const guidance = "Use acme/app only."
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, guidance))
	h.assertNotHeld("I1")
	if _, err := h.eng.ClaimPlan(flow.WithAuth(ctx(), "https://example.com", "planner"), "planner", "", "laptop", "", "I1"); flow.CodeOf(err) != flow.CodeNoCapacity {
		t.Fatalf("claim of a lifted item while Plan is full = %v", err)
	}
	h.ok(h.eng.Tick(ctx()))
	if it := h.item("I1"); it.Status != flow.ItemPlanning || it.Front || it.PlanGuidance != guidance {
		t.Fatalf("lifted item waiting for a Plan slot = %+v, want it still planning with the owner's guidance", it)
	}

	h.eng = h.reload()
	h.ok(h.eng.Tick(ctx()))
	if it := h.item("I1"); it.Status != flow.ItemPlanning || it.Front {
		t.Fatalf("lifted item after reload = %+v", it)
	}
}

func TestPlanHoldAskIsAnsweredOnlyByTheItemOwner(t *testing.T) {
	h := heldHarness(t)
	ask := h.assertHeld("I1")
	if ask.Answerer != flow.AnswererItemOwner {
		t.Fatalf("hold ask answerer = %q, want %q", ask.Answerer, flow.AnswererItemOwner)
	}
	h.ok(h.eng.AddCollaborator(ctx(), "operator", "", flow.DefaultWorkstream, "sam"))
	for _, actor := range []string{"sam", "planner"} {
		if _, err := h.eng.ResolveFlag(ctx(), actor, "", ask.ID, "Use acme/app only."); flow.CodeOf(err) != flow.CodeForbidden {
			t.Fatalf("%s answering the hold ask = %v, want forbidden", actor, err)
		}
		h.assertHeld("I1")
		if it := h.item("I1"); it.PlanGuidance != "" {
			t.Fatalf("refused answer left guidance %q", it.PlanGuidance)
		}
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "Use acme/app only."))
	h.assertNotHeld("I1")
	if it := h.item("I1"); it.PlanGuidance != "Use acme/app only." {
		t.Fatalf("guidance = %q", it.PlanGuidance)
	}
}

func TestPlanHoldAnswerPassesSendBackReasonValidation(t *testing.T) {
	for _, c := range []struct {
		name, answer string
	}{
		{"too long", strings.Repeat("x", flow.MaxSendBackReasonRunes+1)},
		{"control character", "drop after_items\x00now"},
		{"run token", "use token " + flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := heldHarness(t)
			ask := h.assertHeld("I1")
			if _, err := h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, c.answer); flow.CodeOf(err) != flow.CodeInvalid {
				t.Fatalf("answer %q = %v, want invalid", c.name, err)
			}
			h.assertHeld("I1")
			if it := h.item("I1"); it.PlanGuidance != "" {
				t.Fatalf("refused answer left guidance %q", it.PlanGuidance)
			}
			h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "Use acme/app only.\nKeep it small."))
			h.assertNotHeld("I1")
		})
	}
}

// An answer given after a hand proposal made while the item was held must not outlive the approval: the brief
// after a later send-back carries the send-back reason, not the hold answer.
func TestPlanHoldAnswerAfterAHandProposalIsNotGuidance(t *testing.T) {
	h := heldHarness(t)
	ask := h.assertHeld("I1")
	h.ok(h.eng.ProposePlan(ctx(), "pat", "", "I1", dependencySpecs(nil), "sam"))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "Stale hold answer."))
	if it := h.item("I1"); it.PlanHold != nil {
		t.Fatalf("item still held after the answer: %+v", it.PlanHold)
	}
	if it := h.item("I1"); it.PlanGuidance != "" {
		t.Fatalf("answer after a hand proposal stored guidance %q", it.PlanGuidance)
	}
	h.ok(h.eng.ApprovePlan(ctx(), "sam", "", "I1", nil))
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "split it smaller"))

	run := h.claimPlanRun()
	history := h.run(run.id).PlanHistory
	if history.SendBackReason != "split it smaller" || history.OwnerGuidance {
		t.Fatalf("brief after the send-back = %q (owner guidance %v), want the send-back reason", history.SendBackReason, history.OwnerGuidance)
	}
	if len(history.SendBacks) != 1 || history.SendBacks[0].Reason != "split it smaller" {
		t.Fatalf("send_backs = %+v", history.SendBacks)
	}
}
