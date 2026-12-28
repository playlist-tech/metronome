package flow

import "strings"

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
