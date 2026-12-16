package flow

import (
	"context"
	"fmt"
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
// for rework again (stalled), a run released it after the rework began, and no new head has been recorded since.
func (sl *Slice) ReworkRunFinished() bool {
	if sl.PR == nil || !sl.Rework || sl.Status != SliceStalled {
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

// ReworkGuardHeld reports whether the loop guard has a failed-check re-run in flight at the recorded head, which keeps
// the slice from being claimed until the re-run reports or the grace period lapses.
func (sl *Slice) ReworkGuardHeld() bool {
	attempt := sl.ReworkGuard
	return sl.Rework && sl.PR != nil && attempt != nil && attempt.Guard == ReworkGuardRerun && !attempt.Resolved && attempt.HeadSHA == sl.PR.HeadSHA
}

// ReworkGuardRequest records one loop-guard decision for a slice whose rework run finished without a new commit.
type ReworkGuardRequest struct {
	SliceID  string
	HeadSHA  string
	Kind     string
	Detail   string
	FailedAt time.Time
}

func (e *Engine) ReworkGuard(ctx context.Context, actor, requestID string, req ReworkGuardRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl, err := d.sliceWithPR(req.SliceID)
		if err != nil {
			return err
		}
		if req.HeadSHA == "" || sl.PR.HeadSHA != req.HeadSHA || !sl.ReworkRunFinished() {
			return fail(CodeConflict, "slice %s has no finished rework run at head %s", sl.ID, req.HeadSHA)
		}
		attempt := sl.ReworkGuard
		atHead := attempt != nil && attempt.HeadSHA == req.HeadSHA
		if atHead && !attempt.ReleasedAt.IsZero() && !sl.StalledAt.After(attempt.ReleasedAt) {
			return fail(CodeConflict, "rework has not run since the re-run at this head")
		}
		switch req.Kind {
		case ReworkGuardRerun:
			if atHead {
				return fail(CodeConflict, "already attempted at this head")
			}
		case ReworkGuardRelease:
			if !atHead || attempt.Guard != ReworkGuardRerun || attempt.Resolved {
				return fail(CodeConflict, "no re-run is waiting at this head")
			}
		case ReworkGuardAsk:
			if atHead && attempt.Guard == ReworkGuardAsk {
				return fail(CodeConflict, "already asked at this head")
			}
			if req.Detail == "" {
				return fail(CodeInvalid, "an ask needs the failing checks")
			}
			it := d.s.Items[sl.ItemID]
			owner := ""
			if it != nil {
				owner = it.Owner
			}
			d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskDecide, owner, fmt.Sprintf(
				"Rework run for %s#%d ended without a new commit, and required checks still fail at %s: %s. "+
					"No further rework run starts at this head until you answer; push a fix or say how rework should proceed.",
				sl.PR.Repo, sl.PR.Number, shortSHA(req.HeadSHA), req.Detail))
		default:
			return fail(CodeInvalid, "unknown rework guard kind %q", req.Kind)
		}
		d.emit(EvReworkGuarded, mergeRequest{SliceID: sl.ID, HeadSHA: req.HeadSHA, FailedAt: req.FailedAt, Reason: req.Kind, Detail: req.Detail})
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
		sl.ReworkGuard = &HeadAttempt{HeadSHA: p.HeadSHA, At: e.At, FailedAt: p.FailedAt, Guard: ReworkGuardRerun}
	case ReworkGuardAsk:
		at := e.At
		sl.ReworkGuard = &HeadAttempt{HeadSHA: p.HeadSHA, At: at, FailedAt: p.FailedAt, Guard: ReworkGuardAsk, Resolved: true, Detail: p.Detail}
	case ReworkGuardRelease:
		if attempt := sl.ReworkGuard; attempt != nil {
			released := *attempt
			released.Resolved, released.ReleasedAt = true, e.At
			sl.ReworkGuard = &released
		}
	}
	sl.Version++
}
