package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const TransitionSliceCreateRetried = "slice_create_retried"

type sliceCreateRetried struct {
	SliceIDs     []string `json:"slice_ids"`
	Workstream   string   `json:"workstream,omitempty"`
	Source       string   `json:"source,omitempty"`
	PreviousCode string   `json:"previous_code,omitempty"`
	Reason       string   `json:"reason"`
}

var createRetryCodes = []string{"create_failed", "create_config", "retry_exhausted"}

func validCreateRetryCode(code string) bool { return slices.Contains(createRetryCodes, code) }

func validRetryReason(reason string) bool {
	return reason != "" && len(reason) <= 500 && utf8.ValidString(reason) && !HoldsRunToken(reason) &&
		!strings.ContainsFunc(reason, func(char rune) bool { return unicode.IsControl(char) || char == '\u2028' || char == '\u2029' })
}

func (s *State) createRetryRefusal(sl *Slice) error {
	it := s.Items[sl.ItemID]
	if it != nil && (it.Status == ItemDone || it.Status == ItemDropped) {
		return fail(CodeConflict, "slice %s cannot retry its create: its item %s is %s", sl.ID, it.ID, it.Status)
	}
	if sl.Status == SliceDropped {
		return fail(CodeConflict, "slice %s cannot retry its create: the slice is %s", sl.ID, sl.Status)
	}
	return nil
}

func createRetryCheck(reason string, authorize func(*State) error) commandCheck {
	return commandCheck{
		precheck: func(s *State, actor string) error {
			if HoldsRunToken(actor) {
				return fail(CodeForbidden, "run tokens cannot retry slice creates")
			}
			if actor == "" || !ValidIdentity(actor) || strings.ContainsAny(actor, "\u2028\u2029") {
				return fail(CodeInvalid, "invalid retry actor")
			}
			if err := authorize(s); err != nil {
				return err
			}
			if !validRetryReason(reason) {
				return fail(CodeInvalid, "invalid retry reason: give a single line of at most 500 bytes")
			}
			return nil
		},
	}
}

// RetrySliceCreate asks the publisher mirroring a slice to create its child again after the publisher
// rejected the create for good. Only the publisher holds the terminal code, so the engine records the
// request and the publisher refuses it unless the slice is in a terminal rejected-create state.
func (e *Engine) RetrySliceCreate(ctx context.Context, actor, requestID, sliceID, code, reason string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "run tokens cannot retry slice creates")
	}
	reason = strings.TrimSpace(reason)
	check := createRetryCheck(reason, func(s *State) error {
		sl := s.Slices[sliceID]
		if sl == nil {
			return errUnknown("slice", sliceID)
		}
		if !canActAsItemOwner(s, e.cfg, s.Items[sl.ItemID], actor) && !e.cfg.isOperator(actor) {
			return fail(CodeForbidden, "only the item owner or an operator can retry a slice create")
		}
		if code != "" && !validCreateRetryCode(code) {
			return fail(CodeInvalid, "invalid terminal code %q: want one of %s", code, strings.Join(createRetryCodes, ", "))
		}
		return nil
	})
	check.matchRetry = func(events []Event, actor string) bool {
		return matchesCommandEvent(events, actor, []string{EvSliceCreateRetried}, func(p sliceCreateRetried) bool {
			return p.Source == "" && slices.Equal(p.SliceIDs, []string{sliceID}) && p.PreviousCode == code && p.Reason == reason
		})
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		if err := d.s.createRetryRefusal(d.s.Slices[sliceID]); err != nil {
			return err
		}
		d.emit(EvSliceCreateRetried, sliceCreateRetried{SliceIDs: []string{sliceID}, PreviousCode: code, Reason: reason})
		return nil
	})
}

// RetrySliceCreates is the bulk form: it asks the publisher of one source to create again every slice
// whose create it rejected with the named code.
func (e *Engine) RetrySliceCreates(ctx context.Context, actor, requestID, workstream, source, code, reason string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "run tokens cannot retry slice creates")
	}
	reason = strings.TrimSpace(reason)
	check := createRetryCheck(reason, func(s *State) error {
		if s.Workstreams[workstream] == nil {
			return errUnknown("workstream", workstream)
		}
		if !e.cfg.isOperator(actor) {
			return fail(CodeForbidden, "only an operator can retry slice creates in bulk")
		}
		if source == "" {
			return fail(CodeInvalid, "a bulk retry names the source whose publisher rejected the creates")
		}
		if !validCreateRetryCode(code) {
			return fail(CodeInvalid, "invalid terminal code %q: want one of %s", code, strings.Join(createRetryCodes, ", "))
		}
		return nil
	})
	check.matchRetry = func(events []Event, actor string) bool {
		return matchesCommandEvent(events, actor, []string{EvSliceCreateRetried}, func(p sliceCreateRetried) bool {
			return p.Workstream == workstream && p.Source == source && p.PreviousCode == code && p.Reason == reason
		})
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		var ids []string
		for _, it := range d.s.Items {
			if it.Workstream != workstream || it.Source != source {
				continue
			}
			for _, id := range it.Slices {
				if sl := d.s.Slices[id]; sl != nil && d.s.createRetryRefusal(sl) == nil {
					ids = append(ids, id)
				}
			}
		}
		if len(ids) == 0 {
			return fail(CodeConflict, "source %s has no live slices in workstream %s to retry", source, workstream)
		}
		slices.Sort(ids)
		d.emit(EvSliceCreateRetried, sliceCreateRetried{SliceIDs: ids, Workstream: workstream, Source: source, PreviousCode: code, Reason: reason})
		return nil
	})
}

func (s *State) applySliceCreateRetried(e Event) error {
	var p sliceCreateRetried
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	for _, id := range p.SliceIDs {
		if s.Slices[id] == nil {
			return errUnknown("slice", id)
		}
	}
	return nil
}

func (s *State) sliceCreateRetriedTransitions(e Event) ([]Transition, error) {
	// Apply, not applySliceCreateRetried: Apply records seen, lastEvent and lastSeq, which publisher cursors depend on.
	if err := s.Apply(e); err != nil {
		return nil, err
	}
	var p sliceCreateRetried
	_ = json.Unmarshal(e.Data, &p)
	var out []Transition
	for _, id := range p.SliceIDs {
		sl := s.Slices[id]
		it := s.Items[sl.ItemID]
		if it == nil {
			continue
		}
		base := Transition{Seq: e.Seq, At: e.At, Workstream: it.Workstream, ItemID: it.ID, Ref: it.Ref, Actor: e.Actor}
		t := s.sliceLifecycleTransition(base, sl, TransitionSliceCreateRetried)
		t.RetryCode, t.RetryBulk = p.PreviousCode, p.Source != ""
		t.SliceState, t.SlicePassed = sliceStateTransition(sl), slicePassedTransitions(sl)
		if sl.PR != nil {
			t.PR = &TransitionPR{Repo: sl.PR.Repo, Number: sl.PR.Number, Head: sl.PR.HeadSHA}
		}
		out = append(out, t)
	}
	return out, nil
}

func sliceStateTransition(sl *Slice) string {
	switch sl.Status {
	case SliceQueued:
		if sl.Rework {
			return "rework"
		}
		return ""
	case SliceRunning:
		return "claimed"
	case SliceStalled:
		if sl.Rework {
			return "rework"
		}
		return "stalled"
	case SliceDropped:
		return ""
	}
	return string(sl.Status)
}

func slicePassedTransitions(sl *Slice) []string {
	var passed []string
	if sl.Adopted != nil {
		passed = append(passed, "adopted")
	}
	switch sl.Status {
	case SliceDropped:
		return nil
	case SliceQueued, SliceRunning, SliceFlagged, SliceStalled:
		if sl.Rework {
			passed = append(passedBeforeRework(sl, passed), "rework")
		}
		switch sl.Status {
		case SliceRunning:
			passed = append(passed, "claimed")
		case SliceFlagged:
			passed = append(passed, "claimed", "flagged")
		case SliceStalled:
			if !stalledByRework(sl) {
				passed = append(passed, "claimed", "stalled")
			}
		}
		return passed
	}
	if sl.Adopted == nil || sl.Status == SliceSubmitted {
		passed = append(passed, "claimed", "submitted")
	}
	if sl.Status == SliceSubmitted {
		return passed
	}
	if sl.Adopted == nil {
		passed = append(passed, "pr_open")
	}
	switch sl.Status {
	case SliceInReview:
		passed = append(passed, "in_review")
	case SliceApproved:
		passed = append(passed, "in_review", "approved")
	case SliceMerged:
		if sl.reviewed {
			passed = append(passed, "in_review")
		}
		if sl.PR != nil && sl.PR.ApprovedSHA != "" {
			passed = append(passed, "approved")
		}
		passed = append(passed, "merged")
	}
	return passed
}

// stalledByRework reports a slice the rework itself stalled (failed checks on an open PR), with no rework run claimed
// since: only that path sets Resume to the rework reason on a stalled slice, and every run close that stalls a claimed
// slice overwrites Resume with a close reason. A mirrored child of such a slice last saw "rework", not "stalled".
func stalledByRework(sl *Slice) bool {
	return sl.Rework && sl.ReworkReason != "" && sl.Resume == sl.ReworkReason
}

func passedBeforeRework(sl *Slice, passed []string) []string {
	if sl.PR == nil {
		return passed
	}
	if sl.Adopted == nil {
		passed = append(passed, "claimed", "submitted", "pr_open")
	}
	if sl.reviewed || sl.ReworkReason == ResumeChecksFailedAfterApproval {
		passed = append(passed, "in_review")
	}
	if sl.ReworkReason == ResumeChecksFailedAfterApproval {
		passed = append(passed, "approved")
	}
	return passed
}
