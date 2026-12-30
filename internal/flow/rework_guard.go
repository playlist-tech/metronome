package flow

import (
	"context"
	"fmt"
	"slices"
	"time"
)

const (
	EvReworkGuarded = "rework_guarded"

	// ReworkGuard kinds, carried in the event's reason.
	ReworkGuardRerun   = "rerun"
	ReworkGuardAsk     = "ask"
	ReworkGuardRelease = "release"
)

// ReworkRunFinished reports whether a rework run for failing checks ended without moving the head: the slice waits
// for rework again (stalled), a run released it after the rework began, and no new head has been recorded since. A run
// released by a handoff moved to another runner rather than finished.
func (sl *Slice) ReworkRunFinished() bool {
	if sl.PR == nil || !sl.Rework || sl.Status != SliceStalled || sl.HandedOff {
		return false
	}
	if sl.ReworkReason != ResumeChecksFailed && sl.ReworkReason != ResumeChecksFailedAfterApproval {
		return false
	}
	if sl.Resume != ResumeDropped && sl.Resume != ResumeLeaseExpired {
		return false
	}
	return sl.StalledAt.After(sl.ReworkAt)
}

// ReworkGuardHead reports whether the loop guard may act on head: the recorded head, or, only while the guard holds the
// slice, the head the provider reports instead. Reconcile records a new head during rework only once its checks are
// green, so a run that pushed a still-red head leaves the recorded head behind; and a person can push while a re-run is
// in flight, which leaves that re-run describing a head that is no longer the provider's. Once the hold is lifted no run
// produced the provider's head, so a person's push to a released, claimable slice is not acted on.
func (sl *Slice) ReworkGuardHead(head string) bool {
	if sl.PR == nil || head == "" {
		return false
	}
	return head == sl.PR.HeadSHA || sl.reworkGuardRerunHeld() || sl.ReworkGuardPending()
}

// ReworkGuardHeld reports whether the loop guard keeps the slice from being claimed: a failed-check re-run is in flight
// at the head the run finished on, or a rework run ended on the still-red head and the guard has not yet recorded its
// decision for that run.
func (sl *Slice) ReworkGuardHeld() bool {
	return sl.reworkGuardRerunHeld() || sl.ReworkGuardPending()
}

func (sl *Slice) reworkGuardRerunHeld() bool {
	attempt := sl.ReworkGuard
	return sl.Rework && sl.PR != nil && attempt != nil && attempt.Guard == ReworkGuardRerun && !attempt.Resolved &&
		(attempt.HeadSHA == sl.PR.HeadSHA || sl.FailedHead == sl.PR.HeadSHA)
}

// ReworkGuardPending reports whether the latest rework run finished while the recorded head is still the red head it was
// sent back for, and the guard has recorded nothing for that run yet, at whichever head the provider reports. Holding the
// slice until then means a dispatcher that ticks faster than the GitHub poller cannot start another no-commit run first.
func (sl *Slice) ReworkGuardPending() bool {
	if !sl.ReworkRunFinished() || sl.PR.ChecksGreen || sl.FailedHead != sl.PR.HeadSHA {
		return false
	}
	attempt := sl.ReworkGuard
	if attempt == nil {
		return true
	}
	if !attempt.ReleasedAt.IsZero() && !sl.StalledAt.After(attempt.ReleasedAt) {
		return false
	}
	return attempt.At.Before(sl.StalledAt)
}

// reworkGuardHeldAfterLeaseExpiry reports whether the guard would hold the slice once its run's lease-expiry close,
// emitted earlier in the same tick but not yet applied, leaves it stalled at leaseUntil. It mirrors that close: every
// run close clears RunID and HandedOff, and a lease expiry stalls the slice at the lease end.
func (sl *Slice) reworkGuardHeldAfterLeaseExpiry(leaseUntil time.Time) bool {
	closed := *sl
	closed.RunID, closed.HandedOff = "", false
	closed.Status, closed.StalledAt, closed.Resume = SliceStalled, leaseUntil, ResumeLeaseExpired
	return closed.ReworkGuardHeld()
}

// endReworkGuardHold releases an unresolved guard re-run once the slice leaves the finished no-commit rework it was
// recorded for, so later rework at the same head stays claimable.
func (sl *Slice) endReworkGuardHold(at time.Time) {
	if attempt := sl.ReworkGuard; attempt != nil && attempt.Guard == ReworkGuardRerun && !attempt.Resolved {
		released := *attempt
		released.Resolved, released.ReleasedAt = true, at
		sl.ReworkGuard = &released
	}
}

// ReworkGuardRequest records one loop-guard decision for a slice whose rework run finished without a new commit.
type ReworkGuardRequest struct {
	SliceID  string
	HeadSHA  string
	Kind     string
	Detail   string
	FailedAt time.Time
	// Runs are the Actions runs a "rerun" decision asked GitHub to re-run.
	Runs []int64
}

func (e *Engine) ReworkGuard(ctx context.Context, actor, requestID string, req ReworkGuardRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl, err := d.sliceWithPR(req.SliceID)
		if err != nil {
			return err
		}
		if !sl.ReworkGuardHead(req.HeadSHA) || !sl.ReworkRunFinished() {
			return fail(CodeConflict, "slice %s has no finished rework run at head %s", sl.ID, req.HeadSHA)
		}
		attempt := sl.ReworkGuard
		atHead := attempt != nil && attempt.HeadSHA == req.HeadSHA
		if atHead && !attempt.ReleasedAt.IsZero() && !sl.StalledAt.After(attempt.ReleasedAt) {
			return fail(CodeConflict, "rework has not run since the re-run at this head")
		}
		switch req.Kind {
		case ReworkGuardRerun:
			if atHead && attempt.Guard != ReworkGuardRelease {
				return fail(CodeConflict, "already attempted at this head")
			}
			if sl.BaseRedHeld(req.HeadSHA) {
				return fail(CodeConflict, "required checks at %s are also red on the base branch; a re-run cannot help", req.HeadSHA)
			}
		case ReworkGuardRelease:
			if !sl.reworkGuardRerunHeld() && !sl.ReworkGuardPending() {
				return fail(CodeConflict, "no re-run is waiting and no rework run is held at this head")
			}
		case ReworkGuardAsk:
			if atHead && attempt.Guard == ReworkGuardAsk && !sl.StalledAt.After(attempt.At) {
				return fail(CodeConflict, "already asked for this rework run at this head")
			}
			if req.Detail == "" {
				return fail(CodeInvalid, "an ask needs the failing checks")
			}
			it := d.s.Items[sl.ItemID]
			owner := ""
			if it != nil {
				owner = it.Owner
			}
			ended := "ended without a new commit"
			if req.HeadSHA != sl.PR.HeadSHA {
				ended = "pushed a new head and ended"
			}
			d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskDecide, owner, fmt.Sprintf(
				"Rework run for %s#%d %s, and required checks still fail at %s: %s. "+
					"No further rework run starts at this head until you answer; push a fix or say how rework should proceed.",
				sl.PR.Repo, sl.PR.Number, ended, shortSHA(req.HeadSHA), req.Detail))
		default:
			return fail(CodeInvalid, "unknown rework guard kind %q", req.Kind)
		}
		d.emit(EvReworkGuarded, mergeRequest{SliceID: sl.ID, HeadSHA: req.HeadSHA, FailedAt: req.FailedAt, Reason: req.Kind, Detail: req.Detail, Runs: slices.Clone(req.Runs)})
		return nil
	})
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func (s *State) applyReworkGuarded(sl *Slice, e Event, p mergeRequest) {
	switch p.Reason {
	case ReworkGuardRerun:
		sl.ReworkGuard = &HeadAttempt{HeadSHA: p.HeadSHA, At: e.At, FailedAt: p.FailedAt, Guard: ReworkGuardRerun, Runs: slices.Clone(p.Runs)}
	case ReworkGuardAsk:
		at := e.At
		sl.ReworkGuard = &HeadAttempt{HeadSHA: p.HeadSHA, At: at, FailedAt: p.FailedAt, Guard: ReworkGuardAsk, Resolved: true, Detail: p.Detail}
	case ReworkGuardRelease:
		switch attempt := sl.ReworkGuard; {
		case attempt != nil && attempt.Guard == ReworkGuardRerun && !attempt.Resolved:
			sl.endReworkGuardHold(e.At)
		case attempt != nil && attempt.HeadSHA == p.HeadSHA:
			released := *attempt
			released.ReleasedAt = e.At
			sl.ReworkGuard = &released
		default:
			sl.ReworkGuard = &HeadAttempt{HeadSHA: p.HeadSHA, At: e.At, FailedAt: p.FailedAt, Guard: ReworkGuardRelease, Resolved: true, ReleasedAt: e.At}
		}
	}
	sl.Version++
}
