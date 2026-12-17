package flow

import "context"

const (
	// BaseReworkRetries is how many times conflicts_with_base or behind_base rework is queued again at the same head
	// after a rework run there left the PR as it was, before Metronome asks the item owner.
	BaseReworkRetries = 1

	ReworkStopBaseRetries = "base_retries"
	EvBaseReworkSettled   = "base_rework_settled"

	// ConflictClearedByBase marks a conflict cleared at the head sent back for rework, which only a base change can do.
	ConflictClearedByBase = "base_changed"
)

// BaseReworkRuns counts the rework runs started for one base rework reason at one head. Cap is the number of runs
// allowed there before the owner is asked. A cleared record keeps only an ask that is still open.
type BaseReworkRuns struct {
	Reason  string `json:"reason"`
	HeadSHA string `json:"head_sha,omitempty"`
	Cap     int    `json:"cap,omitempty"`
	Runs    int    `json:"runs,omitempty"`
	AskID   string `json:"ask_id,omitempty"`
}

func retriedBaseRework(reason string) bool {
	return reason == ResumeConflictsWithBase || reason == ResumeBehindBase
}

// BaseReworkCapped reports whether the slice waits for base rework at a head where its allowed runs are spent.
func (sl *Slice) BaseReworkCapped() bool {
	runs := sl.BaseRework
	return runs != nil && runs.HeadSHA != "" && sl.Rework && sl.ReworkReason == runs.Reason && sl.FailedHead == runs.HeadSHA &&
		runs.Runs >= runs.Cap
}

// BaseReworkAt returns the base rework reason the PR was last sent back for at head, or "" once the PR has since been
// read as ready for review, cleared or fixed.
func (sl *Slice) BaseReworkAt(head string) string {
	if runs := sl.BaseRework; runs != nil && head != "" && runs.HeadSHA == head {
		return runs.Reason
	}
	return ""
}

func (sl *Slice) trackBaseRework(reason, head string, runCap int) {
	if runCap <= 0 {
		sl.settleBaseRework()
		return
	}
	if runs := sl.BaseRework; runs != nil && runs.Reason == reason && runs.HeadSHA == head {
		next := *runs
		next.Cap = runCap
		sl.BaseRework = &next
		return
	}
	sl.BaseRework = &BaseReworkRuns{Reason: reason, HeadSHA: head, Cap: runCap}
}

func (sl *Slice) settleBaseRework() {
	runs := sl.BaseRework
	if runs == nil {
		return
	}
	if runs.AskID == "" {
		sl.BaseRework = nil
		return
	}
	settled := *runs
	settled.HeadSHA, settled.Runs = "", 0
	sl.BaseRework = &settled
}

func (sl *Slice) countBaseReworkRun() {
	if runs := sl.BaseRework; runs != nil && runs.HeadSHA != "" && sl.ReworkReason == runs.Reason && sl.FailedHead == runs.HeadSHA {
		next := *runs
		next.Runs++
		sl.BaseRework = &next
	}
}

func (sl *Slice) baseReworkAskClosed(flagID string) {
	runs := sl.BaseRework
	if runs == nil || runs.AskID != flagID {
		return
	}
	if runs.HeadSHA == "" {
		sl.BaseRework = nil
		return
	}
	next := *runs
	next.Runs, next.AskID = 0, ""
	sl.BaseRework = &next
}

func (d *decider) closeBaseReworkAsk(sl *Slice, answer string) {
	if runs := sl.BaseRework; runs != nil && runs.AskID != "" {
		d.closeFlagID(runs.AskID, answer)
	}
}

func (d *decider) closeSettledBaseReworkAsks() {
	for _, sl := range sortedSlices(d.s) {
		if runs := sl.BaseRework; runs != nil && runs.AskID != "" && !sl.BaseReworkCapped() {
			d.closeFlagID(runs.AskID, "closed: the PR no longer waits for this rework at this head")
		}
	}
}

func baseReworkState(reason string) string {
	if reason == ResumeBehindBase {
		return "is still behind its base"
	}
	return "still conflicts with its base"
}

type baseReworkSettled struct {
	SliceID string `json:"slice_id"`
	HeadSHA string `json:"head_sha"`
}

// BaseReworkSettled records that the PR read as mergeable, and not behind for behind_base, at the head it was last
// sent back to base rework for.
func (e *Engine) BaseReworkSettled(ctx context.Context, actor, requestID, sliceID, headSHA string) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl, err := d.sliceWithPR(sliceID)
		if err != nil {
			return err
		}
		if headSHA == "" || sl.Rework || sl.PR.HeadSHA != headSHA || sl.BaseReworkAt(headSHA) == "" {
			return nil
		}
		d.emit(EvBaseReworkSettled, baseReworkSettled{SliceID: sl.ID, HeadSHA: headSHA})
		return nil
	})
}
