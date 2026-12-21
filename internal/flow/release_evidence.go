package flow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	ReleaseEvidenceRecorded       = "evidence recorded"
	ReleaseEvidenceLeftReleasing  = "item left releasing"
	ReleaseEvidenceSlotFreed      = "item no longer holds its Release slot"
	ReleaseEvidenceSlicesFinished = "every slice merged or dropped"
	ReleaseEvidenceChanged        = "missing evidence changed"
	ReleaseEvidenceOwnerChanged   = "ask owner changed"
	ReleaseEvidenceNoOwner        = "no item owner, approver or workstream owner to ask"

	ReleaseEvidenceAskRefusal = "release evidence asks cannot be answered; record evidence with metronome criteria evidence, and the ask closes by itself"
)

func (s *State) releaseEvidenceStalled(it *Item) bool {
	return it.Source != FlowHealthSource && it.Status == ItemReleasing && it.HoldsRelease &&
		len(s.unmergedSlices(it)) > 0 && len(it.MissingEvidence()) > 0
}

func (s *State) releaseEvidenceClearedReason(it *Item) string {
	switch {
	case len(it.MissingEvidence()) == 0:
		return ReleaseEvidenceRecorded
	case it.Status != ItemReleasing:
		return ReleaseEvidenceLeftReleasing
	case !it.HoldsRelease:
		return ReleaseEvidenceSlotFreed
	default:
		return ReleaseEvidenceSlicesFinished
	}
}

func (s *State) releaseEvidenceOwner(it *Item) string {
	if it.Owner != "" {
		return it.Owner
	}
	if it.Approver != "" {
		return it.Approver
	}
	if ws := s.Workstreams[it.Workstream]; ws != nil && len(ws.Owners) > 0 {
		return slices.Min(ws.Owners)
	}
	return ""
}

// ReleaseEvidenceCommands gives one evidence command per missing criterion, numbered by the criterion's position in
// the item's criteria, which is the numbering metronome criteria evidence --number resolves.
func ReleaseEvidenceCommands(it *Item) []string {
	var out []string
	for i, criterion := range it.Criteria {
		if it.evidenceFor(criterion) == nil {
			out = append(out, fmt.Sprintf("metronome criteria evidence %s --number %d --evidence LINK --source %s", it.ID, i+1, strings.Join(EvidenceSources, "|")))
		}
	}
	return out
}

func ReleaseEvidenceQuestion(it *Item, unmerged []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Release of %s is stalled: %s cannot merge until %d of %d acceptance criteria have evidence.",
		it.ID, strings.Join(unmerged, ", "), len(it.MissingEvidence()), len(it.Criteria))
	commands := ReleaseEvidenceCommands(it)
	for i, criterion := range it.MissingEvidence() {
		fmt.Fprintf(&b, "\n- %s (%q)", commands[i], criterion)
	}
	b.WriteString("\nThis ask closes by itself once every criterion has evidence.")
	return b.String()
}

func (f *Flag) gatesItem() bool {
	return f.Ask != AskReleaseEvidence
}

func (e *Engine) reconcileReleaseEvidenceLocked(ctx context.Context, now time.Time) (Result, error) {
	d := e.newDecider(now, SystemActor, "")
	d.reconcileReleaseEvidence()
	if len(d.events) == 0 {
		return Result{}, nil
	}
	return e.commit(context.WithValue(ctx, authContextKey{}, (*EventAuth)(nil)), d)
}

// reconcileReleaseEvidence runs on committed state: a decider's own state does not yet include its events.
func (d *decider) reconcileReleaseEvidence() {
	open := map[string][]*Flag{}
	for _, f := range d.s.Flags {
		if !f.Closed && !f.withdrawn && f.Ask == AskReleaseEvidence && f.Subject.Kind == SubjectItem {
			open[f.Subject.ID] = append(open[f.Subject.ID], f)
		}
	}
	for _, flags := range open {
		slices.SortFunc(flags, func(a, b *Flag) int { return cmpFlagIDs(a.ID, b.ID) })
	}
	var items []*Item
	for _, it := range d.s.Items {
		if it.Status == ItemReleasing || open[it.ID] != nil {
			items = append(items, it)
		}
	}
	slices.SortFunc(items, func(a, b *Item) int { return cmpFlagIDs(a.ID, b.ID) })
	for _, it := range items {
		var owner, question string
		stalled := d.s.releaseEvidenceStalled(it)
		if stalled {
			owner = d.s.releaseEvidenceOwner(it)
			question = ReleaseEvidenceQuestion(it, d.s.unmergedSlices(it))
		}
		kept := false
		for _, f := range open[it.ID] {
			reason := ""
			switch {
			case !stalled:
				reason = d.s.releaseEvidenceClearedReason(it)
			case owner == "":
				reason = ReleaseEvidenceNoOwner
			case kept || f.Question != question:
				reason = ReleaseEvidenceChanged
			case f.Owner != owner:
				reason = ReleaseEvidenceOwnerChanged
			}
			if reason == "" {
				kept = true
				continue
			}
			d.markClosed(f.ID)
			d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: reason, Resolution: flagClosedWithoutAnswer})
		}
		if owner != "" && !kept {
			d.raiseFlag(Subject{Kind: SubjectItem, ID: it.ID}, AskReleaseEvidence, owner, question)
		}
	}
}

func cmpFlagIDs(a, b string) int {
	if flagIDLess(a, b) {
		return -1
	}
	if flagIDLess(b, a) {
		return 1
	}
	return 0
}
