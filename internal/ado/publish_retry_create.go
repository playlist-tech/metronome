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
	"retries only slices whose rejection is still recorded)"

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

// hasOwnRejection reports whether the slice carries an inline or per-slice record of the terminal code, the two
// records clearRejection removes, as opposed to only a scope-folded one shared with its siblings.
func (s publishState) hasOwnRejection(key, code string) bool {
	h := s.MetronomeHealth
	if h == nil {
		return false
	}
	if slices.ContainsFunc(h.Issues, func(i mirrorIssue) bool { return i.Key == key && i.Code == code && !i.CreateHold }) {
		return true
	}
	i, ok := h.Omitted[issueDigest(key)+"/"+code]
	return ok && i.Code != "" && !i.CreateHold
}

func (s *publishState) clearScopedRejection(w sliceWork, code string) {
	h := s.MetronomeHealth
	if h == nil {
		return
	}
	scope := rejectionScope(w, code)
	i, ok := h.Omitted[scope]
	if !ok || i.Code != code || i.CreateHold {
		return
	}
	h.IssuesOverflow = max(0, h.IssuesOverflow-1)
	if i.Count <= 1 {
		delete(h.Omitted, scope)
	} else {
		i.Count--
		h.Omitted[scope] = i
	}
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
	// The scope-folded record is shared by every sibling of this ref and adopted seq, so it is this slice's to
	// consume only when the slice had no inline or per-slice record of its own for the accepted code, as in
	// clearReservation; otherwise a sibling's folded rejection would be spent and its own retry later refused.
	ownRecord := p.state.hasOwnRejection(key, code)
	for _, rejected := range rejectedCreateCodes {
		p.state.clearRejection(key, rejected)
	}
	if !ownRecord {
		p.state.clearScopedRejection(w, code)
	}
	created := r
	created.Transition = flow.TransitionSliceCreated
	w = p.coalesce(w, created)
	if r.SliceState != "" {
		current := r
		current.Transition = r.SliceState
		w = p.coalesce(w, current)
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
