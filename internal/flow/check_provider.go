package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	EvChecksIncompleteRaised  = "checks_incomplete_raised"
	EvChecksIncompleteCleared = "checks_incomplete_cleared"

	// RerunCapable, RerunNotCapable and RerunUnread are a check provider's report of whether it can re-run a check.
	RerunCapable    = "rerunnable"
	RerunNotCapable = "not_rerunnable"
	RerunUnread     = ""

	RerunDecisionRerun      = "rerun"
	RerunDecisionNotCapable = "not_rerunnable"
	RerunDecisionIncomplete = "incomplete"
)

// CheckReport is a check provider's report of one check at a head. State uses the BaseCheck states. Signature is the
// failure signature of a failing check, empty when it could not be read; SignatureRule names the repository's
// failure-signature rule it matches. Base is the same check's latest result on the base branch, empty when unread or
// not applicable.
type CheckReport struct {
	Name          string    `json:"name"`
	Required      bool      `json:"required"`
	State         string    `json:"state"`
	StartedAt     time.Time `json:"started_at,omitzero"`
	CompletedAt   time.Time `json:"completed_at,omitzero"`
	Signature     string    `json:"signature,omitempty"`
	SignatureRule string    `json:"signature_rule,omitempty"`
	Rerun         string    `json:"rerun,omitempty"`
	RerunReason   string    `json:"rerun_reason,omitempty"`
	Actions       bool      `json:"actions,omitempty"`
	Base          string    `json:"base,omitempty"`
}

// RerunDecision is the tracker's decision for a head's failing required checks: re-run them, send the head to rework
// or an ask because a check cannot be re-run, or take no automatic action because the report is incomplete.
type RerunDecision struct {
	Kind   string
	Checks []string
	Reason string
}

func failingRequired(reports []CheckReport) []CheckReport {
	var failing []CheckReport
	for _, report := range reports {
		if report.Required && report.State == BaseCheckFailure {
			failing = append(failing, report)
		}
	}
	slices.SortFunc(failing, func(left, right CheckReport) int { return strings.Compare(left.Name, right.Name) })
	return failing
}

// DecideRerun decides, identically for every provider, what follows a head's failing required checks. A failing check
// whose failure signature or re-run capability is unread makes the decision incomplete; otherwise any check the
// provider reports it cannot re-run decides against a re-run, with the provider's reason.
func DecideRerun(reports []CheckReport) RerunDecision {
	failing := failingRequired(reports)
	var unread, blocked, rerun, reasons []string
	for _, report := range failing {
		switch {
		case report.Signature == "" || report.Rerun == RerunUnread:
			unread = append(unread, report.Name)
		case report.Rerun == RerunNotCapable:
			blocked = append(blocked, report.Name)
			reason := strings.TrimSpace(report.RerunReason)
			if reason == "" {
				reason = "the provider cannot re-run it"
			}
			reasons = append(reasons, report.Name+": "+reason)
		case report.Rerun == RerunCapable:
			rerun = append(rerun, report.Name)
		default:
			unread = append(unread, report.Name)
		}
	}
	switch {
	case len(unread) > 0:
		return RerunDecision{Kind: RerunDecisionIncomplete, Checks: unread,
			Reason: "failure signature or re-run capability unread for " + strings.Join(unread, ", ")}
	case len(blocked) > 0:
		return RerunDecision{Kind: RerunDecisionNotCapable, Checks: blocked, Reason: "re-run not possible: " + strings.Join(reasons, "; ")}
	case len(rerun) > 0:
		return RerunDecision{Kind: RerunDecisionRerun, Checks: rerun}
	}
	return RerunDecision{}
}

// SignatureRules names the repository failure-signature rules matched when every failing required check matches one,
// or nil when any does not.
func SignatureRules(reports []CheckReport) []string {
	failing := failingRequired(reports)
	if len(failing) == 0 {
		return nil
	}
	var rules []string
	for _, report := range failing {
		if report.SignatureRule == "" {
			return nil
		}
		rules = append(rules, report.SignatureRule)
	}
	slices.Sort(rules)
	return slices.Compact(rules)
}

// ChecksIncomplete records the one ask raised while a provider's report of a head's failing required checks is
// incomplete.
type ChecksIncomplete struct {
	HeadSHA string    `json:"head_sha"`
	Detail  string    `json:"detail"`
	FlagID  string    `json:"flag_id"`
	At      time.Time `json:"at"`
}

type ChecksIncompleteRequest struct {
	SliceID string `json:"slice_id"`
	HeadSHA string `json:"head_sha"`
	Detail  string `json:"detail"`
}

type checksIncompleteRaised struct {
	SliceID string `json:"slice_id"`
	HeadSHA string `json:"head_sha"`
	Detail  string `json:"detail"`
	FlagID  string `json:"flag_id"`
}

type checksIncompleteCleared struct {
	SliceID string `json:"slice_id"`
	Reason  string `json:"reason"`
}

// ChecksIncompleteAt reports whether the incomplete-report ask is open for head.
func (sl *Slice) ChecksIncompleteAt(head string) bool {
	return sl.ChecksIncomplete != nil && head != "" && sl.ChecksIncomplete.HeadSHA == head
}

// ChecksReportIncomplete raises one decide ask to the item owner per head when the provider's report of the head's
// failing required checks lacks a failure signature, base result or re-run capability. No automatic action follows
// for that head until a later report is complete.
func (e *Engine) ChecksReportIncomplete(ctx context.Context, actor, requestID string, req ChecksIncompleteRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl, err := d.sliceWithPR(req.SliceID)
		if err != nil {
			return err
		}
		if sl.Status == SliceMerged {
			return fail(CodeConflict, "slice %s has already merged", sl.ID)
		}
		detail := strings.TrimSpace(req.Detail)
		if detail == "" {
			return fail(CodeInvalid, "an incomplete check report needs a detail")
		}
		if req.HeadSHA == "" || (req.HeadSHA != sl.PR.HeadSHA && !sl.ReworkGuardHeld()) {
			return fail(CodeConflict, "check report is for %s but the PR head is %s", req.HeadSHA, sl.PR.HeadSHA)
		}
		if sl.ChecksIncompleteAt(req.HeadSHA) {
			return fail(CodeConflict, "already asked about an incomplete check report at this head")
		}
		d.clearChecksIncomplete(sl, "superseded by a report at another head")
		owner := ""
		if it := d.s.Items[sl.ItemID]; it != nil {
			owner = it.Owner
		}
		question := fmt.Sprintf(
			"The check report for required checks on %s#%d at %s is incomplete: %s. "+
				"Metronome takes no automatic action for these checks (no re-run, no rework) while the report is incomplete. "+
				"This ask clears when a complete report is read or the PR head moves.",
			sl.PR.Repo, sl.PR.Number, shortSHA(req.HeadSHA), detail)
		id := d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskDecide, owner, question)
		d.emit(EvChecksIncompleteRaised, checksIncompleteRaised{SliceID: sl.ID, HeadSHA: req.HeadSHA, Detail: detail, FlagID: id})
		return nil
	})
}

// ChecksReportComplete clears the incomplete-report ask once the provider reads a complete report at its head, or
// once the report no longer withholds an automatic action, as reason says.
func (e *Engine) ChecksReportComplete(ctx context.Context, actor, requestID, sliceID, headSHA, reason string) (Result, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "a complete check report was read"
	}
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl, err := d.sliceWithPR(sliceID)
		if err != nil {
			return err
		}
		if !sl.ChecksIncompleteAt(headSHA) {
			return fail(CodeConflict, "no incomplete check report to clear at %s", headSHA)
		}
		d.clearChecksIncomplete(sl, reason)
		return nil
	})
}

func (d *decider) clearChecksIncomplete(sl *Slice, reason string) {
	if sl.ChecksIncomplete == nil {
		return
	}
	d.closeFlagID(sl.ChecksIncomplete.FlagID, "closed: "+reason)
	d.emit(EvChecksIncompleteCleared, checksIncompleteCleared{SliceID: sl.ID, Reason: reason})
}

func (d *decider) tickChecksIncomplete() {
	for _, sl := range sortedSlices(d.s) {
		if sl.ChecksIncomplete == nil {
			continue
		}
		switch {
		case sl.Status == SliceMerged || sl.Status == SliceDropped:
			d.clearChecksIncomplete(sl, "slice is "+string(sl.Status))
		case sl.PR == nil || (sl.PR.HeadSHA != sl.ChecksIncomplete.HeadSHA && !sl.ReworkGuardHeld()):
			d.clearChecksIncomplete(sl, "PR head moved")
		}
	}
}

func (s *State) applyChecksIncomplete(e Event) error {
	switch e.Type {
	case EvChecksIncompleteRaised:
		var p checksIncompleteRaised
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.ChecksIncomplete = &ChecksIncomplete{HeadSHA: p.HeadSHA, Detail: p.Detail, FlagID: p.FlagID, At: e.At}
		sl.Version++
	case EvChecksIncompleteCleared:
		var p checksIncompleteCleared
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.ChecksIncomplete = nil
		sl.Version++
	}
	return nil
}
