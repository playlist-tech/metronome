package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

const EvOutcomeLinkRecorded = "outcome_link_recorded"

const outcomeReasonLimit = 2000

type OutcomeKind string

const (
	OutcomeReopened     OutcomeKind = "reopened"
	OutcomeReversed     OutcomeKind = "reversed"
	OutcomeRolledBack   OutcomeKind = "rolled_back"
	OutcomeReverted     OutcomeKind = "reverted"
	OutcomeFixedForward OutcomeKind = "fixed_forward"
)

var OutcomeKinds = []OutcomeKind{OutcomeReopened, OutcomeReversed, OutcomeRolledBack, OutcomeReverted, OutcomeFixedForward}

type OutcomeSource string

const (
	OutcomeSetByHost    OutcomeSource = "host"
	OutcomeHandRecorded OutcomeSource = "hand"
)

const (
	DecisionPlanApproval   = "plan_approval"
	DecisionAmendApproval  = "amend_approval"
	DecisionPlanAnswers    = "plan_answers"
	DecisionReleaseSignoff = "release_signoff"
)

const (
	NoRecordedOutcome = "no recorded outcome"
	OutcomeRecorded   = "outcome recorded"
)

type DecisionRef struct {
	AskID         string `json:"ask_id"`
	Revision      int64  `json:"revision"`
	ResolutionSeq int64  `json:"resolution_seq"`
}

type OutcomeLink struct {
	Kind     OutcomeKind   `json:"kind"`
	Source   OutcomeSource `json:"source"`
	Decision DecisionRef   `json:"decision"`
	By       string        `json:"by,omitempty"`
	Reason   string        `json:"reason,omitempty"`
}

type RecordedDecision struct {
	Kind     string      `json:"kind"`
	Decision DecisionRef `json:"decision"`
}

type DecisionOutcome struct {
	RecordedDecision
	Outcome string        `json:"outcome"`
	Links   []OutcomeLink `json:"links,omitempty"`
}

func hostLink(kind OutcomeKind, ref *DecisionRef) *OutcomeLink {
	if ref == nil {
		return nil
	}
	return &OutcomeLink{Kind: kind, Source: OutcomeSetByHost, Decision: *ref}
}

func (it *Item) recordDecision(kind string, ref DecisionRef) *DecisionRef {
	it.recordedDecisions = append(it.recordedDecisions, RecordedDecision{Kind: kind, Decision: ref})
	return &ref
}

func (it *Item) recordOutcomeLink(link *OutcomeLink) {
	if link != nil {
		it.OutcomeLinks = append(it.OutcomeLinks, *link)
	}
}

func (it *Item) OutcomeOf(ref DecisionRef) DecisionOutcome {
	outcome := DecisionOutcome{Outcome: NoRecordedOutcome}
	for _, recorded := range it.recordedDecisions {
		if recorded.Decision == ref {
			outcome.RecordedDecision = recorded
			break
		}
	}
	outcome.Decision = ref
	for _, link := range it.OutcomeLinks {
		if link.Decision == ref {
			outcome.Links = append(outcome.Links, link)
		}
	}
	if len(outcome.Links) > 0 {
		outcome.Outcome = OutcomeRecorded
	}
	return outcome
}

func (it *Item) decisionOutcomes() []DecisionOutcome {
	if len(it.recordedDecisions) == 0 {
		return nil
	}
	outcomes := make([]DecisionOutcome, 0, len(it.recordedDecisions))
	for _, recorded := range it.recordedDecisions {
		outcomes = append(outcomes, it.OutcomeOf(recorded.Decision))
	}
	return outcomes
}

func (s *State) recordSignoff(f *Flag, p flagResolved, seq int64) {
	if f.Subject.Kind != SubjectItem || p.Resolution == flagClosedWithoutAnswer || !isSignoffAnswer(p.Answer) {
		return
	}
	if it := s.Items[f.Subject.ID]; it != nil && it.ReleaseSignoff == f.ID {
		it.signoffRef = it.recordDecision(DecisionReleaseSignoff, DecisionRef{AskID: f.ID, Revision: f.CriteriaRevision, ResolutionSeq: seq})
	}
}

func isSignoffAnswer(answer string) bool {
	return strings.EqualFold(strings.TrimSpace(answer), SignoffAnswer)
}

func (it *Item) answersAsk() string {
	if it.answersRef == nil {
		return ""
	}
	return it.answersRef.AskID
}

type outcomeLinkRecorded struct {
	ItemID      string       `json:"item_id"`
	By          string       `json:"by"`
	Reason      string       `json:"reason"`
	OutcomeLink *OutcomeLink `json:"outcome_link,omitempty"`
}

func (it *Item) hasRecordedDecision(ref DecisionRef) bool {
	for _, recorded := range it.recordedDecisions {
		if recorded.Decision == ref {
			return true
		}
	}
	return false
}

func checkOutcomeReason(reason string) error {
	if strings.TrimSpace(reason) == "" {
		return fail(CodeInvalid, "a hand-recorded outcome link needs a reason")
	}
	if !validNoteText(reason) || utf8.RuneCountInString(reason) > outcomeReasonLimit || HoldsRunToken(reason) {
		return fail(CodeInvalid, "the reason must be valid, at most %d characters and free of run credentials", outcomeReasonLimit)
	}
	return nil
}

func (e *Engine) RecordOutcomeLink(ctx context.Context, actor, requestID, itemID string, kind OutcomeKind, decision DecisionRef, reason string) (Result, error) {
	ctx = e.requirePermission(ctx, "outcome-link", Subject{Kind: SubjectItem, ID: itemID}, "")
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot record an outcome link")
	}
	if err := checkOutcomeReason(reason); err != nil {
		return Result{}, err
	}
	if !slices.Contains(OutcomeKinds, kind) {
		return Result{}, fail(CodeInvalid, "unknown outcome kind %q; use %s", kind, joinOutcomeKinds())
	}
	check := commandCheck{
		precheck: func(s *State, actor string) error {
			it := s.Items[itemID]
			if it == nil {
				return errUnknown("item", itemID)
			}
			if e.cfg.isOperator(actor) || canActAsItemOwner(s, e.cfg, it, actor) {
				return nil
			}
			return fail(CodeForbidden, "only the item owner with an active workstream role or an instance operator can record an outcome link on %s", itemID)
		},
		matchRetry: func(events []Event, actor string) bool {
			return matchesCommandEvent(events, actor, []string{EvOutcomeLinkRecorded}, func(p outcomeLinkRecorded) bool {
				return p.ItemID == itemID && p.Reason == reason && p.OutcomeLink != nil && p.OutcomeLink.Kind == kind && p.OutcomeLink.Decision == decision
			})
		},
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		it := d.s.Items[itemID]
		if !it.hasRecordedDecision(decision) {
			return fail(CodeConflict, "item %s has no recorded decision with ask %s, revision %d and resolution %d", itemID, decision.AskID, decision.Revision, decision.ResolutionSeq)
		}
		d.emit(EvOutcomeLinkRecorded, outcomeLinkRecorded{
			ItemID: it.ID, By: d.actor, Reason: reason,
			OutcomeLink: &OutcomeLink{Kind: kind, Source: OutcomeHandRecorded, Decision: decision},
		})
		return nil
	})
}

func joinOutcomeKinds() string {
	names := make([]string, len(OutcomeKinds))
	for i, kind := range OutcomeKinds {
		names[i] = string(kind)
	}
	return strings.Join(names, ", ")
}

func (s *State) applyOutcomeLinkRecorded(e Event) error {
	var p outcomeLinkRecorded
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	if p.OutcomeLink == nil {
		return nil
	}
	link := *p.OutcomeLink
	link.By, link.Reason = p.By, p.Reason
	it.recordOutcomeLink(&link)
	return nil
}
