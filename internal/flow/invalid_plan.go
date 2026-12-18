package flow

import (
	"context"
	"encoding/json"
	"fmt"
)

const EvPlanRefused = "plan_refused"

type planRefused struct {
	RunID   string `json:"run_id"`
	ItemID  string `json:"item_id"`
	Message string `json:"message"`
}

func invalidPlanReplay(prior []Event) error {
	for _, ev := range prior {
		var p planRefused
		if ev.Type == EvPlanRefused && json.Unmarshal(ev.Data, &p) == nil {
			return fail(CodeInvalid, "%s", p.Message)
		}
	}
	return nil
}

func (e *Engine) commitInvalidPlan(ctx context.Context, d *decider, refusal error) (Result, error) {
	recorder := e.newDecider(d.now, d.actor, d.requestID)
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
