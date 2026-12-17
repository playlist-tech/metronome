package github

import (
	"slices"

	"github.com/jystringfellow/metronome/internal/flow"
)

// codeFailing names the failing required checks already known to need a code change: all of them once a failure
// repeats past the re-run recorded at this head, otherwise those that cannot be re-run.
func (snap *Snapshot) codeFailing(sl flow.Slice) []string {
	if !snap.ChecksRead {
		return nil
	}
	if attempt := sl.ChecksRerun; attempt != nil && attempt.HeadSHA == snap.HeadSHA && snap.FailedAt.After(attempt.FailedAt) {
		return slices.Clone(snap.FailingChecks)
	}
	var code []string
	for _, label := range snap.FailingChecks {
		if slices.Contains(snap.Unrerunnable, label) {
			code = append(code, label)
		}
	}
	return code
}

// settle decides whether a rework or branch-update push may start at this head: flow.SettleProceed, flow.SettleWait
// while required checks still run, or flow.SettleUnread when the required set cannot be read.
func (snap *Snapshot) settle(sl flow.Slice) (string, string) {
	return flow.Settle(flow.SettleInput{
		Read:        snap.ChecksRead && snap.incompleteReport() == "",
		Pending:     snap.RequiredPending,
		Failing:     snap.FailingChecks,
		CodeFailing: snap.codeFailing(sl),
		BaseHold:    snap.BaseHold != "",
	})
}

func (snap *Snapshot) settleRunning(verdict string) bool {
	return verdict == flow.SettleWait && snap.BaseHold == ""
}

func (snap *Snapshot) settled(sl flow.Slice, status flow.SliceStatus, mergeable bool, settings flow.MergeSettings, note func(string, ...any)) bool {
	reworks := status == flow.SlicePROpen || status == flow.SliceInReview ||
		(status == flow.SliceApproved && mergeable && settings.OnRedAfterApproval == "rework")
	if !reworks {
		return true
	}
	// MergeStep never gates these paths, so the failing-checks record is where an unreadable required set fails closed.
	verdict, detail := snap.settle(sl)
	switch verdict {
	case flow.SettleWait:
		snap.pushHeldRunning = snap.pushHeldRunning || snap.settleRunning(verdict)
		note("checks failed on %s; rework push held: %s", short(snap.HeadSHA), detail)
		return false
	case flow.SettleUnread:
		note("checks failed on %s; rework push held: %s; no push", short(snap.HeadSHA), detail)
		return false
	}
	return true
}

func (snap *Snapshot) behindSettled(sl flow.Slice, note func(string, ...any)) bool {
	verdict, detail := snap.settle(sl)
	switch verdict {
	case flow.SettleWait:
		snap.pushHeldRunning = snap.pushHeldRunning || snap.settleRunning(verdict)
		note("behind base at %s; rework push held: %s", short(snap.HeadSHA), detail)
		return false
	case flow.SettleUnread:
		note("behind base at %s; rework push held: %s; no push", short(snap.HeadSHA), detail)
		return false
	}
	return true
}

func (res *PollResult) holdRunning(snap *Snapshot) {
	if ref := FormatPRRef(snap.Repo, snap.Number); !slices.Contains(res.RequiredChecksRunning, ref) {
		res.RequiredChecksRunning = append(res.RequiredChecksRunning, ref)
	}
}
