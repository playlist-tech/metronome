package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	EvFlowWaitAnnotated = "flow_wait_annotated"
	EvFlowWaitCleared   = "flow_wait_cleared"

	MaxIntentionalWaitReasonBytes = 500
)

type IntentionalWait struct {
	By        string    `json:"by"`
	Reason    string    `json:"reason"`
	At        time.Time `json:"at"`
	RevisitAt time.Time `json:"revisit_at"`
}

type flowWaitEvent struct {
	Subject Subject          `json:"subject"`
	Wait    *IntentionalWait `json:"wait,omitempty"`
}

// ActiveAt reports whether the annotation still suppresses findings: until its revisit time, not at or after it.
func (w *IntentionalWait) ActiveAt(now time.Time) bool {
	return w != nil && now.Before(w.RevisitAt)
}

func (s *State) intentionallyWaiting(sl *Slice, now time.Time) bool {
	if sl.IntentionalWait.ActiveAt(now) {
		return true
	}
	it := s.Items[sl.ItemID]
	return it != nil && it.IntentionalWait.ActiveAt(now)
}

func ValidateIntentionalWait(reason string, revisitAt, now time.Time) error {
	if strings.TrimSpace(reason) == "" {
		return fail(CodeInvalid, "an intentional wait needs a reason")
	}
	if !singleLineText(reason, MaxIntentionalWaitReasonBytes) {
		return fail(CodeInvalid, "reason must be single-line UTF-8 text of at most %d bytes", MaxIntentionalWaitReasonBytes)
	}
	if HoldsRunToken(reason) {
		return fail(CodeInvalid, "reason must not contain a run credential")
	}
	if revisitAt.IsZero() || !revisitAt.After(now) {
		return fail(CodeInvalid, "the revisit date must be in the future")
	}
	return nil
}

func (s *State) intentionalWaitTarget(subject Subject) (*Item, *Slice, error) {
	switch subject.Kind {
	case SubjectItem:
		it := s.Items[subject.ID]
		if it == nil {
			return nil, nil, errUnknown("item", subject.ID)
		}
		return it, nil, nil
	case SubjectSlice:
		sl := s.Slices[subject.ID]
		if sl == nil {
			return nil, nil, errUnknown("slice", subject.ID)
		}
		it := s.Items[sl.ItemID]
		if it == nil {
			return nil, nil, errUnknown("item", sl.ItemID)
		}
		return it, sl, nil
	}
	return nil, nil, fail(CodeInvalid, "an intentional wait targets an item or a slice")
}

func (e *Engine) intentionalWaitAuthority(ctx context.Context, subject Subject) commandCheck {
	return commandCheck{precheck: func(s *State, who string) error {
		if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
			return fail(CodeForbidden, "run tokens cannot set or clear an intentional wait")
		}
		it, sl, err := s.intentionalWaitTarget(subject)
		if err != nil {
			return err
		}
		namedApprover := who != "" && (it.Approver == who || (sl != nil && slices.Contains(sl.Approvers, who)))
		if e.cfg.SignIn {
			namedApprover = namedApprover && canContribute(s, e.cfg, s.Workstreams[it.Workstream], who)
		}
		if who != "" && (canActAsItemOwner(s, e.cfg, it, who) || namedApprover || e.canManage(s.Workstreams[it.Workstream], who)) {
			return nil
		}
		return fail(CodeForbidden, "an intentional wait requires an active item owner, a named approver with a workstream role, a workstream owner or operator")
	}, matchRetry: func([]Event, string) bool { return false }}
}

func intentionalWaitOpen(it *Item, sl *Slice) error {
	if it.Status == ItemDone || it.Status == ItemDropped {
		return fail(CodeConflict, "item %s is %s", it.ID, it.Status)
	}
	if sl != nil && (sl.Status == SliceMerged || sl.Status == SliceDropped) {
		return fail(CodeConflict, "slice %s is %s", sl.ID, sl.Status)
	}
	return nil
}

func (e *Engine) SetIntentionalWait(ctx context.Context, actor, requestID string, subject Subject, reason string, revisitAt time.Time) (Result, error) {
	reason = strings.TrimSpace(reason)
	revisitAt = revisitAt.UTC()
	check := e.intentionalWaitAuthority(ctx, subject)
	check.matchRetry = func(events []Event, who string) bool {
		return matchesCommandEvent(events, who, []string{EvFlowWaitAnnotated}, func(p flowWaitEvent) bool {
			return p.Subject == subject && p.Wait != nil && p.Wait.Reason == reason && p.Wait.RevisitAt.Equal(revisitAt)
		})
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		it, sl, err := d.s.intentionalWaitTarget(subject)
		if err != nil {
			return err
		}
		if err := archivedConflict(d.s.Workstreams[it.Workstream]); err != nil {
			return err
		}
		if err := intentionalWaitOpen(it, sl); err != nil {
			return err
		}
		if err := ValidateIntentionalWait(reason, revisitAt, d.now); err != nil {
			return err
		}
		current := it.IntentionalWait
		if sl != nil {
			current = sl.IntentionalWait
		}
		if current != nil && current.Reason == reason && current.RevisitAt.Equal(revisitAt) {
			return nil
		}
		d.emit(EvFlowWaitAnnotated, flowWaitEvent{Subject: subject, Wait: &IntentionalWait{By: d.actor, Reason: reason, At: d.now, RevisitAt: revisitAt}})
		return nil
	})
}

func (e *Engine) ClearIntentionalWait(ctx context.Context, actor, requestID string, subject Subject) (Result, error) {
	check := e.intentionalWaitAuthority(ctx, subject)
	check.matchRetry = func(events []Event, who string) bool {
		return matchesCommandEvent(events, who, []string{EvFlowWaitCleared}, func(p flowWaitEvent) bool { return p.Subject == subject })
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		it, sl, err := d.s.intentionalWaitTarget(subject)
		if err != nil {
			return err
		}
		if err := archivedConflict(d.s.Workstreams[it.Workstream]); err != nil {
			return err
		}
		current := it.IntentionalWait
		if sl != nil {
			current = sl.IntentionalWait
		}
		if current == nil {
			return nil
		}
		d.emit(EvFlowWaitCleared, flowWaitEvent{Subject: subject})
		return nil
	})
}

func (s *State) applyFlowWait(e Event) error {
	var p flowWaitEvent
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	var wait *IntentionalWait
	if e.Type == EvFlowWaitAnnotated {
		if p.Wait == nil {
			return fail(CodeInvalid, "%s without a wait", e.Type)
		}
		annotated := *p.Wait
		wait = &annotated
	}
	switch p.Subject.Kind {
	case SubjectItem:
		it := s.Items[p.Subject.ID]
		if it == nil {
			return errUnknown("item", p.Subject.ID)
		}
		it.IntentionalWait = wait
	case SubjectSlice:
		sl := s.Slices[p.Subject.ID]
		if sl == nil {
			return errUnknown("slice", p.Subject.ID)
		}
		sl.IntentionalWait = wait
	default:
		return fail(CodeInvalid, "%s for unknown subject kind %q", e.Type, p.Subject.Kind)
	}
	return nil
}
