package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

const EvPlanRefused = "plan_refused"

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
