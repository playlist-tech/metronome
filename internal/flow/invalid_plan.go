package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	EvPlanRefused = "plan_refused"
	EvPlanHeld    = "plan_held"

	InvalidPlanHoldThreshold = 3

	PlanHoldLiftedAnswer = "planning hold lifted without guidance"
)

type planHeld struct {
	ItemID  string `json:"item_id"`
	RunID   string `json:"run_id"`
	FlagID  string `json:"flag_id"`
	Message string `json:"message"`
}

type PlanHold struct {
	FlagID  string    `json:"flag_id"`
	RunID   string    `json:"run_id"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

type planRefused struct {
	RunID   string `json:"run_id"`
	ItemID  string `json:"item_id"`
	Message string `json:"message"`
}

// storedPlanRefusal bounds a refusal message the way AutomaticGiveUp bounds an automatic give-up reason: one
// line, redacted, and at most GiveUpReasonLimit bytes.
func storedPlanRefusal(message string) string {
	message = strings.Map(func(char rune) rune {
		if unicode.IsControl(char) || char == '\u2028' || char == '\u2029' {
			return ' '
		}
		return char
	}, strings.ToValidUTF8(message, ""))
	message = strings.Join(strings.Fields(redactGiveUpReason(message)), " ")
	if len(message) > GiveUpReasonLimit {
		message = strings.TrimSpace(strings.ToValidUTF8(message[:GiveUpReasonLimit], ""))
	}
	return message
}

// commitInvalidPlan records the refusal under a fresh event ID rather than the caller's request ID, so a retry under
// that request ID is never replayed as the old refusal: the resent plan is validated again and, if corrected, accepted.
// A retry the run already holds the same refusal for records nothing new.
func (e *Engine) commitInvalidPlan(ctx context.Context, d *decider, refusal error) (Result, error) {
	if r := e.state.Runs[d.invalidPlan.RunID]; r != nil && r.InvalidPlan == redactGiveUpReason(d.invalidPlan.Message) {
		return Result{}, refusal
	}
	recorder := e.newDecider(d.now, d.actor, "")
	recorder.runGrant = d.runGrant
	recorder.emit(EvPlanRefused, *d.invalidPlan)
	if _, err := e.commit(ctx, recorder); err != nil {
		return Result{}, err
	}
	return Result{}, refusal
}

func (s *State) applyPlanRefused(e Event) error {
	var p planRefused
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	r := s.Runs[p.RunID]
	if r == nil {
		return errUnknown("run", p.RunID)
	}
	if r.Closed || r.Stage != "plan" || r.ItemID != p.ItemID {
		return fmt.Errorf("plan_refused names run %s, which is not an open planning run for item %s", p.RunID, p.ItemID)
	}
	r.InvalidPlan = redactGiveUpReason(p.Message)
	return nil
}

func (s *State) countInvalidPlanStreak(r *Run, reason string) {
	if r.Stage != "plan" {
		return
	}
	it := s.Items[r.ItemID]
	if it == nil {
		return
	}
	switch {
	case reason == CloseProposed:
		it.InvalidPlanStreak = 0
	case r.InvalidPlan != "":
		it.InvalidPlanStreak++
	}
}

func (d *decider) holdInvalidPlans() {
	held := map[string]bool{}
	for _, ev := range slices.Clone(d.events) {
		if ev.Type != EvRunClosed {
			continue
		}
		var close runClosed
		if json.Unmarshal(ev.Data, &close) != nil || (close.Reason != CloseReleased && close.Reason != CloseLeaseExpired) {
			continue
		}
		r := d.s.Runs[close.RunID]
		if r == nil || r.Closed || r.Stage != "plan" || r.InvalidPlan == "" {
			continue
		}
		it := d.s.Items[r.ItemID]
		if it == nil || it.Status != ItemPlanning || it.Amend != nil || it.PlanHold != nil || held[it.ID] || it.InvalidPlanStreak+1 < InvalidPlanHoldThreshold {
			continue
		}
		// A hold frees the Plan slot, so it waits while the item's remote task is unconfirmed: until the verify ask
		// confirms it ended, the slot stays taken, as it does for every other closure that needs a remote hold. The
		// streak still counts this run, so the next refused run after confirmation is held.
		if d.remoteHoldPending(Subject{Kind: SubjectItem, ID: it.ID}) {
			continue
		}
		// The item is checked as it stands before this commit; a commit that also moves it out of Planning, such as a
		// tick parking it after its refused run stalled, closes its asks, and a hold would leave an ask on an item
		// that is no longer planning.
		if d.itemLeavesPlanning(it.ID) {
			continue
		}
		held[it.ID] = true
		owner, answerer := it.Owner, AnswererItemOwner
		if owner == "" {
			if ws := d.s.Workstreams[it.Workstream]; ws != nil && len(ws.Owners) != 0 {
				owner, answerer = slices.Min(ws.Owners), AnswererWorkstreamOwner
			}
		}
		flagID := d.nextFlagID()
		d.emit(EvFlagRaised, flagRaised{FlagID: flagID, Subject: Subject{Kind: SubjectItem, ID: it.ID}, Ask: AskAnswer, Owner: owner,
			// The answer becomes planner guidance, so it is the item owner's to give, as a send-back reason is, or the addressed workstream owner's when the item has no owner.
			Answerer:         answerer,
			Question:         invalidPlanHoldQuestion(it.ID, it.InvalidPlanStreak+1, r.ID, r.InvalidPlan),
			CriteriaRevision: it.CriteriaRevision})
		d.emit(EvPlanHeld, planHeld{ItemID: it.ID, RunID: r.ID, FlagID: flagID, Message: r.InvalidPlan})
	}
}

// itemLeavesPlanning reports whether an event already in this commit moves the item out of Planning.
func (d *decider) itemLeavesPlanning(itemID string) bool {
	for _, ev := range d.events {
		switch ev.Type {
		case EvItemParked, EvItemParkedHeld, EvPlanDropped, EvItemDropped, EvItemShelved, EvPlanApproved, EvPRAdopted:
		default:
			continue
		}
		var ref itemRef
		if json.Unmarshal(ev.Data, &ref) == nil && ref.ItemID == itemID {
			return true
		}
	}
	return false
}

func invalidPlanHoldQuestion(itemID string, runs int, runID, message string) string {
	return fmt.Sprintf("Planning for item %s is held: the tracker refused the proposed plan as invalid in %d planning runs in a row. "+
		"Last refusal (run %s): %s. Answer with guidance for the next planning run; answering lifts the hold. "+
		"To lift it without guidance run metronome plan lift %s, or drop the plan with metronome plan drop %s.", itemID, runs, runID, message, itemID, itemID)
}

func (s *State) applyPlanHeld(e Event) error {
	var p planHeld
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	f := s.Flags[p.FlagID]
	if f == nil || f.Closed || f.Subject != (Subject{Kind: SubjectItem, ID: it.ID}) {
		return fmt.Errorf("plan_held names ask %s, which is not an open ask on item %s", p.FlagID, it.ID)
	}
	it.PlanHold = &PlanHold{FlagID: p.FlagID, RunID: p.RunID, Message: p.Message, At: e.At}
	// The refused run's close started the planning stall clock. The hold ask has no timeout, so a held item must not
	// carry that clock: it would park the item out of Planning once the hold lifts.
	it.HoldsPlan, it.PlanGuidance, it.PlanStalledAt = false, "", time.Time{}
	return nil
}

func (s *State) liftPlanHold(f *Flag, answer string, answered bool) {
	if f.Subject.Kind != SubjectItem {
		return
	}
	it := s.Items[f.Subject.ID]
	if it == nil || it.PlanHold == nil || it.PlanHold.FlagID != f.ID {
		return
	}
	// Lifting the hold returns the item to planning as if newly started, so it waits for a Plan slot without a stall clock.
	it.PlanHold, it.InvalidPlanStreak, it.PlanStalledAt = nil, 0, time.Time{}
	// Only an item still waiting to be planned takes the answer as guidance. Only plan_proposed clears guidance, so
	// one stored after a hand proposal (made while held) would outlive the approval and a later send-back, and the
	// brief would show it in place of the real send-back reason.
	if answered && it.Status == ItemPlanning && len(it.Proposal) == 0 {
		it.PlanGuidance = answer
	}
}

// checkPlanHoldAnswer holds the answer to an invalid-plan hold ask to what a send-back reason must be: it becomes
// guidance in the next planning brief, the same slot a send-back reason fills.
func (s *State) checkPlanHoldAnswer(f *Flag, answer string) error {
	if f.Subject.Kind != SubjectItem {
		return nil
	}
	if it := s.Items[f.Subject.ID]; it == nil || it.PlanHold == nil || it.PlanHold.FlagID != f.ID {
		return nil
	}
	return validateSendBackReason(answer)
}

func (e *Engine) LiftPlanHold(ctx context.Context, actor, requestID, itemID string) (Result, error) {
	ctx = e.requirePermission(ctx, "contribute", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		it := d.s.Items[itemID]
		if it == nil {
			return errUnknown("item", itemID)
		}
		if it.PlanHold == nil {
			return fail(CodeConflict, "item %s is %s and its planning is not held", it.ID, it.Status)
		}
		f := d.s.Flags[it.PlanHold.FlagID]
		if f == nil || f.Closed {
			return fail(CodeConflict, "item %s is held on ask %s, which is not open", it.ID, it.PlanHold.FlagID)
		}
		if err := d.s.checkAnswerer(d.cfg, f, d.actor); err != nil {
			return fail(CodeForbidden, "lifting the planning hold on item %s requires the item owner with an active workstream role (%s) or an instance operator; it stays held", it.ID, it.Owner)
		}
		d.markClosed(f.ID)
		d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: PlanHoldLiftedAnswer + " by " + d.actor, Resolution: flagClosedWithoutAnswer})
		return nil
	})
}
