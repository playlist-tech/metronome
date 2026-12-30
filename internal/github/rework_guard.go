package github

import (
	"fmt"
	"strings"
	"time"

	"context"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

// ReworkGuardStep decides what to do when a rework run for failing checks ended and the head the provider reports is
// still red: the recorded head, or a new head the run pushed that reconcile has not recorded because it is not green.
// The provider reports the head, checks and rerun capability; the tracker decides. It returns a Step of kind
// "rerun" (re-run the failed required checks once for this head), "release" (the re-run failed again or went quiet, the head moved while it was in flight, or
// the held head's required checks no longer fail, so rework may queue as before), "ask" (no re-run is possible, the one re-run is spent, or another no-commit run ended
// after an answered ask at this head), "wait", or "unread" (the required set or rerun capability could not be read, so
// nothing fires and the slice stays held). Draft PRs are guarded like any other open PR. A PR closed or merged while the
// guard holds the slice is released, since no later poll can decide for it and the stall sweep must be able to park it.
func ReworkGuardStep(sl flow.Slice, snap *Snapshot, now time.Time) Step {
	if snap == nil || sl.PR == nil || !sl.ReworkGuardHead(snap.HeadSHA) ||
		sl.PR.Repo != snap.Repo || sl.PR.Number != snap.Number || !sl.ReworkRunFinished() {
		return Step{}
	}
	if snap.State == PRClosed || snap.State == PRMerged {
		if !sl.ReworkGuardHeld() {
			return Step{}
		}
		return Step{Kind: "release", Detail: "PR is " + strings.ToLower(string(snap.State)) + "; the guard decides only on an open PR"}
	}
	if snap.State != PROpen {
		return Step{}
	}
	attempt := sl.ReworkGuard
	atHead := attempt != nil && attempt.HeadSHA == snap.HeadSHA
	failing := strings.Join(snap.FailingChecks, ", ")
	if failing == "" {
		failing = "required checks"
	}
	if snap.HeadChecks == ChecksFailure && snap.BaseHold != "" {
		if !sl.ReworkGuardHeld() {
			return Step{}
		}
		// The base-red ask is raised only at the recorded head, so a held head reconcile has not recorded asks here.
		if snap.HeadSHA != sl.PR.HeadSHA {
			switch {
			case snap.BaseHold == baseHoldRed:
				return Step{Kind: "ask", Detail: failing + " (also red on the base branch at " + short(snap.BaseBranchHead) + "; a re-run cannot help)"}
			case snap.BaseHold == baseHoldWait:
				// The grace runs from the tracker's first sight of the base still running, not from when the run ended.
				if since, seen := sl.BaseWaitSince(snap.HeadSHA, snap.BaseBranchHead, snap.BaseBranchChecks); seen && now.Sub(since) >= flow.BaseWaitGrace {
					return Step{Kind: "ask", Detail: failing + " (still running on the base branch at " + short(snap.BaseBranchHead) + " past the " + flow.BaseWaitGrace.String() + " grace)"}
				}
			}
		}
		return Step{Kind: "wait", Detail: "rework loop guard held: base-branch results hold re-runs and rework (" + snap.BaseHold + ")"}
	}
	if attempt != nil && attempt.Guard == flow.ReworkGuardRerun && !attempt.Resolved && !atHead && sl.ReworkGuardHeld() {
		// The provider's head moved while the re-run was in flight (a person pushed), so the re-run no longer describes
		// the live head and its result would never arrive; lift the hold rather than leave the slice unclaimable.
		return Step{Kind: "release", Detail: "head moved while the re-run was in flight"}
	}
	if atHead && attempt.Guard == flow.ReworkGuardRerun && !attempt.Resolved {
		if snap.ChecksRead && snap.HeadChecks == ChecksFailure && snap.FailedAt.After(attempt.FailedAt) {
			return Step{Kind: "release", Detail: "failed again after re-run"}
		}
		if now.Sub(attempt.At) >= AttemptGrace {
			return Step{Kind: "release", Detail: "re-run reported no new result within 15m"}
		}
		return Step{Kind: "wait", Detail: "waiting for re-run result"}
	}
	if !snap.ChecksRead {
		if snap.HeadChecks != ChecksFailure && !sl.ReworkGuardPending() {
			return Step{}
		}
		return Step{Kind: "unread", Detail: "required checks or re-run capability could not be read"}
	}
	if snap.HeadChecks != ChecksFailure {
		switch {
		case !sl.ReworkGuardPending():
			return Step{}
		case snap.HeadChecks == ChecksPending:
			return Step{Kind: "wait", Detail: "rework loop guard held: required checks are running at the held head"}
		default:
			return Step{Kind: "release", Detail: "required checks no longer fail at the held head"}
		}
	}
	if atHead && !attempt.ReleasedAt.IsZero() && !sl.StalledAt.After(attempt.ReleasedAt) {
		return Step{}
	}
	if atHead && attempt.Guard == flow.ReworkGuardAsk && !sl.StalledAt.After(attempt.At) {
		return Step{}
	}
	if atHead && attempt.Guard == flow.ReworkGuardAsk {
		return Step{Kind: "ask", Detail: failing + " (rework ended again without a new commit after the last ask at this head)"}
	}
	if atHead && attempt.Guard == flow.ReworkGuardRerun {
		return Step{Kind: "ask", Detail: failing + " (already re-run once at this head)"}
	}
	if detail := snap.incompleteReport(); detail != "" {
		return Step{Kind: "incomplete", Detail: detail}
	}
	if decision := snap.rerunDecision(); decision.Kind == flow.RerunDecisionNotCapable {
		return Step{Kind: "ask", Detail: failing + " (cannot re-run: " + strings.TrimPrefix(decision.Reason, "re-run not possible: ") + ")"}
	}
	if snap.actionsRunMissing() {
		return Step{Kind: "ask", Detail: failing + " (cannot re-run: no required GitHub Actions run)"}
	}
	return Step{Kind: "rerun"}
}

func (p Poller) reworkGuard(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	step := ReworkGuardStep(sl, snap, now)
	switch step.Kind {
	case "":
		return
	case "wait":
		res.Notes = append(res.Notes, sl.ID+": "+step.Detail)
		if snap.BaseHold == baseHoldWait && snap.HeadChecks == ChecksFailure && snap.HeadSHA != sl.PR.HeadSHA && sl.ReworkGuardHeld() {
			if _, seen := sl.BaseWaitSince(snap.HeadSHA, snap.BaseBranchHead, snap.BaseBranchChecks); !seen {
				p.postBaseChecks(ctx, sl, snap, res)
			}
		}
		return
	case "incomplete":
		res.Notes = append(res.Notes, fmt.Sprintf("%s: rework loop guard held at %s: incomplete check report: %s; no re-run", sl.ID, short(snap.HeadSHA), step.Detail))
		return
	case "unread":
		ref := FormatPRRef(snap.Repo, snap.Number)
		listed := false
		for _, have := range res.RequiredChecksUnavailable {
			listed = listed || have == ref
		}
		if !listed {
			res.RequiredChecksUnavailable = append(res.RequiredChecksUnavailable, ref)
		}
		res.Notes = append(res.Notes, fmt.Sprintf("%s: rework loop guard held at %s: %s; no re-run, no ask", sl.ID, short(snap.HeadSHA), step.Detail))
		return
	}
	current, ok := p.preflight(ctx, sl, res)
	if !ok {
		return
	}
	if next := ReworkGuardStep(current, snap, now); next != step {
		return
	}
	post := func(kind, detail string) bool {
		req := api.GitHubRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, HeadSHA: snap.HeadSHA, Reason: kind, Detail: mergeDetail(detail), FailedAt: snap.rerunBaseline()}
		if kind == "rerun" {
			req.Runs = snap.RerunScope.Runs
		}
		action := Action{Event: "rework-guard", RequestID: fmt.Sprintf("github:%s:%s#%d:rework-guard:%s:%s:%d", sl.ID, snap.Repo, snap.Number, kind, snap.HeadSHA, current.StalledAt.UnixNano()), Request: req}
		var out flow.Result
		if !p.postMergeAction(ctx, action, &out, res) {
			return false
		}
		res.Recorded = append(res.Recorded, action)
		return true
	}
	if step.Kind != "rerun" {
		post(step.Kind, step.Detail)
		return
	}
	if !post("rerun", "") {
		return
	}
	if err := p.rerunChecks(ctx, snap); err != nil {
		failing := strings.Join(snap.FailingChecks, ", ")
		post("ask", failing+" (re-run failed: "+err.Error()+")")
	}
}
