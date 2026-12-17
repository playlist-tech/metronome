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
	EvBaseRedRaised  = "base_red_raised"
	EvBaseRedCleared = "base_red_cleared"
	EvBaseWaitSeen   = "base_wait_seen"
	EvBaseWaitEnded  = "base_wait_ended"

	BaseCheckFailure = "failure"
	BaseCheckSuccess = "success"
	BaseCheckPending = "pending"
	BaseCheckAbsent  = "none"

	// BaseVerdictRed: every failing required check is also red on the base branch.
	BaseVerdictRed = "red"
	// BaseVerdictWait: no failing required check is green or absent on the base, but a base result is still running.
	BaseVerdictWait = "wait"
	// BaseVerdictOwn: at least one failing required check is green or absent on the base, so the failure is the PR's.
	BaseVerdictOwn = "own"

	// BaseWaitGrace is how long, from when the tracker first sees it, a failing required check's base result may stay
	// running before the wait is treated as an incomplete read of the base and raises an ask.
	BaseWaitGrace = 15 * time.Minute
)

// BaseCheck is a provider's report of one failing required check's latest result on the PR's base branch.
type BaseCheck struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// BaseRed records the one ask raised while required checks fail on both the PR head and its base branch.
type BaseRed struct {
	HeadSHA string    `json:"head_sha"`
	BaseSHA string    `json:"base_sha"`
	Checks  []string  `json:"checks"`
	Waiting bool      `json:"waiting,omitempty"`
	FlagID  string    `json:"flag_id"`
	At      time.Time `json:"at"`
}

// BaseWait records when the tracker first saw base results still running for the head's failing required checks at
// a base head.
type BaseWait struct {
	HeadSHA string    `json:"head_sha"`
	BaseSHA string    `json:"base_sha"`
	Checks  []string  `json:"checks"`
	Since   time.Time `json:"since"`
}

type BaseChecksRequest struct {
	SliceID string      `json:"slice_id"`
	HeadSHA string      `json:"head_sha"`
	BaseSHA string      `json:"base_sha"`
	Checks  []BaseCheck `json:"checks"`
}

type baseWaitSeen struct {
	SliceID string   `json:"slice_id"`
	HeadSHA string   `json:"head_sha"`
	BaseSHA string   `json:"base_sha"`
	Checks  []string `json:"checks"`
}

type baseWaitEnded struct {
	SliceID string `json:"slice_id"`
	Reason  string `json:"reason"`
}

type baseRedRaised struct {
	SliceID string   `json:"slice_id"`
	HeadSHA string   `json:"head_sha"`
	BaseSHA string   `json:"base_sha"`
	Checks  []string `json:"checks"`
	Waiting bool     `json:"waiting,omitempty"`
	FlagID  string   `json:"flag_id"`
}

type baseRedCleared struct {
	SliceID string `json:"slice_id"`
	Reason  string `json:"reason"`
}

// ClassifyBaseChecks decides how failing required checks relate to the base branch, given each one's base result.
// It returns the verdict and, for BaseVerdictRed, the checks red on both or, for BaseVerdictWait, the checks still
// running on the base.
func ClassifyBaseChecks(checks []BaseCheck) (string, []string, error) {
	if len(checks) == 0 {
		return "", nil, fail(CodeInvalid, "base results need at least one failing required check")
	}
	var red, pending []string
	own := false
	for _, check := range checks {
		if strings.TrimSpace(check.Name) == "" {
			return "", nil, fail(CodeInvalid, "a base result needs the check name")
		}
		switch check.State {
		case BaseCheckFailure:
			red = append(red, check.Name)
		case BaseCheckPending:
			pending = append(pending, check.Name)
		case BaseCheckSuccess, BaseCheckAbsent:
			own = true
		default:
			return "", nil, fail(CodeInvalid, "invalid base check state %q", check.State)
		}
	}
	switch {
	case own:
		return BaseVerdictOwn, nil, nil
	case len(pending) > 0:
		slices.Sort(pending)
		return BaseVerdictWait, slices.Compact(pending), nil
	}
	slices.Sort(red)
	return BaseVerdictRed, slices.Compact(red), nil
}

func baseCheckNames(checks []BaseCheck) []string {
	names := make([]string, 0, len(checks))
	for _, check := range checks {
		names = append(names, check.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// BaseWaitSince reports when the tracker first saw the base results at base still running for the failing required
// checks at head, or false when no wait is recorded for that head, base head and failing set.
func (sl *Slice) BaseWaitSince(head, base string, checks []BaseCheck) (time.Time, bool) {
	wait := sl.BaseWait
	if wait == nil || head == "" || wait.HeadSHA != head || wait.BaseSHA != base || !slices.Equal(wait.Checks, baseCheckNames(checks)) {
		return time.Time{}, false
	}
	return wait.Since, true
}

// BaseRedHeld reports whether the slice's required checks at head are recorded as red on the base branch, so no
// re-run and no rework for them may start.
func (sl *Slice) BaseRedHeld(head string) bool {
	return sl.BaseRed != nil && sl.PR != nil && head != "" && sl.BaseRed.HeadSHA == head && sl.PR.HeadSHA == head
}

func (e *Engine) BaseChecksObserved(ctx context.Context, actor, requestID string, req BaseChecksRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl, err := d.sliceWithPR(req.SliceID)
		if err != nil {
			return err
		}
		if sl.Status == SliceMerged {
			return fail(CodeConflict, "slice %s has already merged", sl.ID)
		}
		if req.HeadSHA == "" || (req.HeadSHA != sl.PR.HeadSHA && !sl.ReworkGuardHeld()) {
			return fail(CodeConflict, "base results are for %s but the PR head is %s", req.HeadSHA, sl.PR.HeadSHA)
		}
		verdict, names, err := ClassifyBaseChecks(req.Checks)
		if err != nil {
			return err
		}
		waiting := verdict == BaseVerdictWait
		if req.HeadSHA != sl.PR.HeadSHA {
			// At a head reconcile has not recorded, only the first sight of a running base is kept; the rework guard asks.
			if !waiting || req.BaseSHA == "" {
				return fail(CodeConflict, "base results are for %s but the PR head is %s", req.HeadSHA, sl.PR.HeadSHA)
			}
			if _, seen := sl.BaseWaitSince(req.HeadSHA, req.BaseSHA, req.Checks); seen {
				return fail(CodeConflict, "base results are still running")
			}
			d.emit(EvBaseWaitSeen, baseWaitSeen{SliceID: sl.ID, HeadSHA: req.HeadSHA, BaseSHA: req.BaseSHA, Checks: baseCheckNames(req.Checks)})
			return nil
		}
		if verdict == BaseVerdictOwn {
			if sl.BaseRed == nil && sl.BaseWait == nil {
				return fail(CodeConflict, "no base-red ask to clear")
			}
			reason := "a failing required check is green or absent on the base branch"
			d.clearBaseRed(sl, reason)
			d.clearBaseWait(sl, reason)
			return nil
		}
		if req.BaseSHA == "" {
			return fail(CodeInvalid, "a base-red report needs the base head")
		}
		since, seen := sl.BaseWaitSince(req.HeadSHA, req.BaseSHA, req.Checks)
		switch {
		case waiting && !seen:
			d.emit(EvBaseWaitSeen, baseWaitSeen{SliceID: sl.ID, HeadSHA: req.HeadSHA, BaseSHA: req.BaseSHA, Checks: baseCheckNames(req.Checks)})
			return nil
		case waiting && d.now.Sub(since) < BaseWaitGrace:
			return fail(CodeConflict, "base results are still running")
		case !waiting:
			d.clearBaseWait(sl, "the base results completed red")
		}
		if held := sl.BaseRed; held != nil && held.HeadSHA == req.HeadSHA && held.BaseSHA == req.BaseSHA && held.Waiting == waiting &&
			!slices.ContainsFunc(names, func(name string) bool { return !slices.Contains(held.Checks, name) }) {
			if !waiting && sl.BaseWait != nil {
				return nil
			}
			return fail(CodeConflict, "already asked about these checks at this base head")
		}
		d.clearBaseRed(sl, "superseded by a newer base-red report")
		owner := ""
		if it := d.s.Items[sl.ItemID]; it != nil {
			owner = it.Owner
		}
		question := fmt.Sprintf(
			"Required checks on %s#%d fail at %s and also fail on the base branch at %s: %s. "+
				"A re-run cannot help and rework cannot fix this, so Metronome queues neither while the base stays red. "+
				"This ask clears when the base check turns green or the PR head moves.",
			sl.PR.Repo, sl.PR.Number, shortSHA(req.HeadSHA), shortSHA(req.BaseSHA), strings.Join(names, ", "))
		if waiting {
			question = fmt.Sprintf(
				"Required checks on %s#%d fail at %s, and their results on the base branch at %s have been seen running since %s: %s. "+
					"Metronome cannot tell whether the failure is the PR's, so it queues no re-run and no rework until the base result completes. "+
					"This ask clears when the base result completes or the PR head moves.",
				sl.PR.Repo, sl.PR.Number, shortSHA(req.HeadSHA), shortSHA(req.BaseSHA), since.UTC().Format(time.RFC3339), strings.Join(names, ", "))
		}
		id := d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskDecide, owner, question)
		d.emit(EvBaseRedRaised, baseRedRaised{SliceID: sl.ID, HeadSHA: req.HeadSHA, BaseSHA: req.BaseSHA, Checks: names, Waiting: waiting, FlagID: id})
		return nil
	})
}

func (d *decider) clearBaseRed(sl *Slice, reason string) {
	if sl.BaseRed == nil {
		return
	}
	d.closeFlagID(sl.BaseRed.FlagID, "closed: "+reason)
	d.emit(EvBaseRedCleared, baseRedCleared{SliceID: sl.ID, Reason: reason})
}

func (d *decider) clearBaseWait(sl *Slice, reason string) {
	if sl.BaseWait != nil {
		d.emit(EvBaseWaitEnded, baseWaitEnded{SliceID: sl.ID, Reason: reason})
	}
}

func (d *decider) closeFlagID(id, answer string) {
	if f := d.s.Flags[id]; f == nil || f.Closed || d.closedFlags[id] {
		return
	}
	d.markClosed(id)
	d.emit(EvFlagResolved, flagResolved{FlagID: id, Answer: answer, Resolution: flagClosedWithoutAnswer})
}

func (d *decider) tickBaseRed() {
	for _, sl := range sortedSlices(d.s) {
		if sl.BaseRed != nil {
			switch {
			case sl.Status == SliceMerged || sl.Status == SliceDropped:
				d.clearBaseRed(sl, "slice is "+string(sl.Status))
			case sl.PR == nil || sl.PR.HeadSHA != sl.BaseRed.HeadSHA:
				d.clearBaseRed(sl, "PR head moved")
			}
		}
		if sl.BaseWait != nil {
			switch {
			case sl.Status == SliceMerged || sl.Status == SliceDropped:
				d.clearBaseWait(sl, "slice is "+string(sl.Status))
			case sl.PR == nil || (sl.PR.HeadSHA != sl.BaseWait.HeadSHA && !sl.ReworkGuardHeld()):
				d.clearBaseWait(sl, "PR head moved")
			}
		}
	}
}

func (s *State) applyBaseRed(e Event) error {
	switch e.Type {
	case EvBaseRedRaised:
		var p baseRedRaised
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.BaseRed = &BaseRed{HeadSHA: p.HeadSHA, BaseSHA: p.BaseSHA, Checks: slices.Clone(p.Checks), Waiting: p.Waiting, FlagID: p.FlagID, At: e.At}
		sl.Version++
	case EvBaseRedCleared:
		var p baseRedCleared
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.BaseRed = nil
		sl.Version++
	case EvBaseWaitSeen:
		var p baseWaitSeen
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.BaseWait = &BaseWait{HeadSHA: p.HeadSHA, BaseSHA: p.BaseSHA, Checks: slices.Clone(p.Checks), Since: e.At}
		sl.Version++
	case EvBaseWaitEnded:
		var p baseWaitEnded
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.BaseWait = nil
		sl.Version++
	}
	return nil
}
