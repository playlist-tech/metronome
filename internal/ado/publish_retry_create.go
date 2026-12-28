package ado

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jystringfellow/metronome/internal/flow"
)

var rejectedCreateCodes = []string{"create_failed", "create_config", "retry_exhausted"}

// compactedRefusal is refused by the single and the bulk form alike: with no record, the publisher cannot tell a
// rejected create from a slice that was never meant to be created, so it does not guess from the operator's --code.
const compactedRefusal = "unrecorded: its terminal create record was compacted away when the issue table overflowed; " +
	"reset the publisher's mirror to rebuild it (the bulk form, metronome slice retry-creates --source NAME --code CODE, " +
	"retries only slices whose rejection is still recorded as their own)"

// foldedRefusal is refused by the single and the bulk form alike for a slice whose only matching record is the
// ref-scoped entry the overflowing issue table folds rejections into. That entry is keyed by ref, adopted seq and code
// alone and is shared by every sibling, so it cannot tell this slice's rejected create from a sibling's; accepting it
// could create a stray child for a slice that was never rejected and spend the record of the one that was.
const foldedRefusal = "folded: its only terminal %s record is the ref-scoped entry it shares with its siblings since the issue " +
	"table overflowed, which cannot tell its rejected create from a sibling's; reset the publisher's mirror to rebuild " +
	"per-slice records (the bulk form, metronome slice retry-creates --source NAME --code CODE, retries only slices " +
	"whose rejection is recorded as their own)"

// bulkRetryGroup is what one bulk retry, named by the terminal code the operator gave, did in a round.
type bulkRetryGroup struct {
	code     string
	requeued []string
	refusals []string
}

// bulkRetryReport keeps one group per named code so a round that carries several bulk retries labels each correctly.
type bulkRetryReport struct{ groups []*bulkRetryGroup }

func (b *bulkRetryReport) group(code string) *bulkRetryGroup {
	for _, g := range b.groups {
		if g.code == code {
			return g
		}
	}
	g := &bulkRetryGroup{code: code}
	b.groups = append(b.groups, g)
	return g
}

// rejectedCreateCode returns the terminal create code the slice carries as its own record, inline or as its
// per-slice omitted entry. A ref-scoped entry is shared with the slice's siblings and is not the slice's own; see
// foldedRejectionCode.
func (s publishState) rejectedCreateCode(w sliceWork) string {
	if s.MetronomeHealth == nil {
		return ""
	}
	for _, code := range rejectedCreateCodes {
		if slices.ContainsFunc(s.MetronomeHealth.Issues, func(i mirrorIssue) bool { return i.Key == w.key() && i.Code == code && !i.CreateHold }) {
			return code
		}
		for digest, issue := range s.MetronomeHealth.Omitted {
			if issue.Code == code && !issue.CreateHold && digest == issueDigest(w.key())+"/"+code {
				return code
			}
		}
	}
	return ""
}

// foldedRejectionCode returns the terminal create code of a ref-scoped entry covering the slice's ref and adopted
// seq, if any. The entry is shared by every sibling, so a match does not show that this slice was rejected.
func (s publishState) foldedRejectionCode(w sliceWork) string {
	if s.MetronomeHealth == nil {
		return ""
	}
	for _, code := range rejectedCreateCodes {
		if issue, ok := s.MetronomeHealth.Omitted[rejectionScope(w, code)]; ok && issue.Code == code && !issue.CreateHold {
			return code
		}
	}
	return ""
}

func rejectionScope(w sliceWork, code string) string {
	return "scope:" + issueDigest(w.Ref+"/"+strconv.FormatInt(w.Adopted, 10)) + "/" + code
}

func (s publishState) compactedAway() bool {
	h := s.MetronomeHealth
	if h == nil {
		return false
	}
	attributed := h.UnresolvedOverflow
	for _, i := range h.Omitted {
		attributed += max(i.Count, 1)
	}
	return h.IssuesOverflow > attributed
}

func (s publishState) createHeld(w sliceWork) bool {
	if s.MetronomeHealth == nil {
		return false
	}
	if slices.ContainsFunc(s.MetronomeHealth.Issues, func(i mirrorIssue) bool { return i.Key == w.key() && (i.CreateHold || holdCode(i.Code)) }) {
		return true
	}
	for digest, issue := range s.MetronomeHealth.Omitted {
		if strings.HasPrefix(digest, issueDigest(w.key())+"/") && (issue.CreateHold || holdCode(issue.Code)) {
			return true
		}
	}
	return false
}

// retryRefusal names the state that keeps a slice from having its rejected create retried, or returns
// "" with the terminal code when the slice is a terminally rejected create with no child bound.
func (p *slicePublisher) retryRefusal(w sliceWork, r flow.Transition) (string, string) {
	key := w.key()
	if r.Superseded {
		return "superseded", ""
	}
	if _, ok := p.state.Slices[key]; ok {
		return "bound", ""
	}
	if _, ok := p.state.Ambiguous[key]; ok {
		return "create_ambiguous", ""
	}
	if pending, ok := p.state.Pending[key]; ok {
		switch {
		case pending.Retire:
			return "retired", ""
		case p.state.createHeld(w):
			return "held", ""
		}
		return "pending", ""
	}
	code := p.state.rejectedCreateCode(w)
	switch {
	case code == "" && p.state.createHeld(w):
		return "held", ""
	case code == "" && p.state.foldedRejectionCode(w) != "":
		return fmt.Sprintf(foldedRefusal, p.state.foldedRejectionCode(w)), ""
	case code == "" && p.state.compactedAway():
		return compactedRefusal, ""
	case code == "":
		return "not rejected (no terminal create is recorded for it)", ""
	case r.RetryCode != "" && r.RetryCode != code:
		return fmt.Sprintf("terminal %s, not the named %s", code, r.RetryCode), ""
	}
	return "", code
}

func (p *slicePublisher) retryCreate(w sliceWork, r flow.Transition) error {
	refusal, code := p.retryRefusal(w, r)
	var group *bulkRetryGroup
	if r.RetryBulk {
		if p.bulkRetry == nil {
			p.bulkRetry = &bulkRetryReport{}
		}
		group = p.bulkRetry.group(r.RetryCode)
	}
	if refusal != "" {
		if group != nil {
			group.refusals = append(group.refusals, w.SliceID+": "+refusal)
		} else {
			fmt.Fprintf(p.notes, "%s: slice %s: create retry refused: slice is %s\n", w.Ref, w.SliceID, refusal)
		}
		return nil
	}
	key := w.key()
	// Only the slice's own records are cleared: a ref-scoped record is shared with its siblings and never accepts a
	// retry, so it stays for whichever sibling it belongs to.
	for _, rejected := range rejectedCreateCodes {
		p.state.clearRejection(key, rejected)
	}
	created := r
	created.Transition = flow.TransitionSliceCreated
	w = p.coalesce(w, created)
	passed := r.SlicePassed
	if passed == nil && r.SliceState != "" {
		passed = []string{r.SliceState}
	}
	for _, transition := range passed {
		step := r
		step.Transition = transition
		w = p.coalesce(w, step)
	}
	w = p.resetFailures(w)
	// The publisher's own record of the terminal code rejectedCreateCode found, whatever the operator hinted at.
	w.RetriedFrom = code
	p.state.Pending[key] = w
	if group != nil {
		group.requeued = append(group.requeued, w.SliceID)
	} else {
		fmt.Fprintf(p.notes, "%s: slice %s: create retried after %s\n", w.Ref, w.SliceID, code)
	}
	return p.apply(w)
}

func (p *slicePublisher) reportBulkRetry() {
	if p.bulkRetry == nil {
		return
	}
	for _, g := range p.bulkRetry.groups {
		fmt.Fprintf(p.notes, "slice publisher: create retry for %s: re-queued %d [%s]; refused %d [%s]\n",
			g.code, len(g.requeued), strings.Join(g.requeued, ", "), len(g.refusals), strings.Join(g.refusals, "; "))
	}
	p.bulkRetry = nil
}
