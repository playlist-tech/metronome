package flow

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type sliceRetried struct {
	SliceID string   `json:"slice_id"`
	FlagIDs []string `json:"flag_ids"`
	Reason  string   `json:"reason"`
}

type FlagRetry struct {
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

func retriedAnswer(actor, reason string) string {
	return "closed: retried by " + actor + ": " + reason
}

func (s *State) parkedHeldAsks(sl *Slice) []Flag {
	var held []Flag
	for _, f := range s.holdAsks(sl) {
		if f.Ask == AskAnswer && !f.ParkedAt.IsZero() && f.Subject == (Subject{Kind: SubjectSlice, ID: sl.ID}) {
			held = append(held, f)
		}
	}
	return held
}

func (e *Engine) RetrySlice(ctx context.Context, actor, requestID, sliceID, reason string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "run tokens cannot retry slices")
	}
	reason = strings.TrimSpace(reason)
	check := commandCheck{
		precheck: func(s *State, actor string) error {
			if HoldsRunToken(actor) {
				return fail(CodeForbidden, "run tokens cannot retry slices")
			}
			if actor == "" || !ValidIdentity(actor) || strings.ContainsAny(actor, "\u2028\u2029") {
				return fail(CodeInvalid, "invalid retry actor")
			}
			sl := s.Slices[sliceID]
			if sl == nil {
				return errUnknown("slice", sliceID)
			}
			if !canActAsItemOwner(s, e.cfg, s.Items[sl.ItemID], actor) && !e.cfg.isOperator(actor) {
				return fail(CodeForbidden, "only the item owner or an operator can retry a slice")
			}
			if reason == "" || len(reason) > 500 || !utf8.ValidString(reason) || HoldsRunToken(reason) || strings.ContainsFunc(reason, func(char rune) bool { return unicode.IsControl(char) || char == '\u2028' || char == '\u2029' }) {
				return fail(CodeInvalid, "invalid retry reason: give a single line of at most 500 bytes")
			}
			return nil
		},
		matchRetry: func(events []Event, actor string) bool {
			return matchesCommandEvent(events, actor, []string{EvSliceRetried}, func(p sliceRetried) bool {
				return p.SliceID == sliceID && p.Reason == reason
			})
		},
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		sl := d.s.Slices[sliceID]
		held := d.s.parkedHeldAsks(sl)
		if len(held) == 0 {
			return fail(CodeConflict, "slice %s is not parked and held behind a timed-out answer ask", sliceID)
		}
		ids := make([]string, 0, len(held))
		for _, f := range held {
			ids = append(ids, f.ID)
		}
		d.emit(EvSliceRetried, sliceRetried{SliceID: sliceID, FlagIDs: ids, Reason: reason})
		for _, id := range ids {
			d.markClosed(id)
			d.emit(EvFlagResolved, flagResolved{FlagID: id, Answer: retriedAnswer(d.actor, reason), Resolution: flagClosedWithoutAnswer})
		}
		return nil
	})
}

func (s *State) applySliceRetried(e Event) error {
	var p sliceRetried
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	if s.Slices[p.SliceID] == nil {
		return errUnknown("slice", p.SliceID)
	}
	for _, id := range p.FlagIDs {
		f := s.Flags[id]
		if f == nil {
			return errUnknown("flag", id)
		}
		f.Retry = &FlagRetry{By: e.Actor, At: e.At, Reason: p.Reason}
	}
	return nil
}
