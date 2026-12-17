package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	EvReworkStopped = "rework_stopped"

	ReworkStopBaseRed = "base_red"
	ReworkStopRunCap  = "run_cap"
	ReworkStopUnread  = "unread"
	ReworkStopBudget  = "budget"

	streakUnreadSignature = "failure signature"
	streakUnreadRunCount  = "run count"
)

// FailingChecks is a provider's report of the required checks failing at a head and their failure signature. An
// empty signature means the provider could not read one.
type FailingChecks struct {
	Checks    []string `json:"checks,omitempty"`
	Signature string   `json:"signature,omitempty"`
}

// ChecksStreak counts the rework runs started for failing required checks since their failing set and failure
// signature were first seen, whether or not those runs pushed commits.
type ChecksStreak struct {
	Checks    []string `json:"checks,omitempty"`
	Signature string   `json:"signature,omitempty"`
	HeadSHA   string   `json:"head_sha"`
	Runs      int      `json:"runs"`
	Unread    string   `json:"unread,omitempty"`
	AskID     string   `json:"ask_id,omitempty"`
}

type reworkStopped struct {
	SliceID string `json:"slice_id"`
	Kind    string `json:"kind"`
	FlagID  string `json:"flag_id"`
	HeadSHA string `json:"head_sha,omitempty"`
}

func checksRework(reason string) bool {
	return reason == ResumeChecksFailed || reason == ResumeChecksFailedAfterApproval
}

func normalizeFailing(observed *FailingChecks) *FailingChecks {
	if observed == nil {
		return nil
	}
	checks := slices.Clone(observed.Checks)
	slices.Sort(checks)
	return &FailingChecks{Checks: slices.Compact(checks), Signature: strings.TrimSpace(observed.Signature)}
}

// nextChecksStreak folds a provider's failing-checks report into the streak. A result recorded without a report leaves
// the streak as it is. A first report after a rework run Metronome did not count starts the streak with an unread
// run count. The first readable signature after a streak that never had one keeps its counted runs, unless the streak
// named a different failing set.
func nextChecksStreak(prev *ChecksStreak, head string, observed *FailingChecks, uncounted bool) *ChecksStreak {
	observed = normalizeFailing(observed)
	if observed == nil {
		return prev
	}
	if observed.Signature == "" {
		if prev == nil {
			streak := &ChecksStreak{Checks: observed.Checks, HeadSHA: head, Unread: streakUnreadSignature}
			if uncounted {
				streak.Runs, streak.Unread = 1, streakUnreadRunCount
			}
			return streak
		}
		next := *prev
		next.HeadSHA, next.Unread = head, streakUnreadSignature
		return &next
	}
	unreadMatch := prev != nil && prev.Signature == "" && (len(prev.Checks) == 0 || slices.Equal(prev.Checks, observed.Checks))
	if unreadMatch || prev != nil && prev.Signature == observed.Signature && slices.Equal(prev.Checks, observed.Checks) {
		next := *prev
		next.Checks, next.Signature, next.HeadSHA = observed.Checks, observed.Signature, head
		if next.Unread == streakUnreadSignature {
			next.Unread = ""
		}
		return &next
	}
	if prev == nil && uncounted {
		return &ChecksStreak{Checks: observed.Checks, Signature: observed.Signature, HeadSHA: head, Runs: 1, Unread: streakUnreadRunCount}
	}
	return &ChecksStreak{Checks: observed.Checks, Signature: observed.Signature, HeadSHA: head}
}

// uncountedReworkRun reports whether the slice's latest run was a rework run for failing checks that no streak
// counted, as happens for runs started before Metronome recorded failing-check reports. A run whose checks turned
// green since is settled, so the next failure starts a fresh streak.
func (s *State) uncountedReworkRun(sl *Slice) bool {
	if sl.ChecksStreak != nil || sl.LastRunID == "" || sl.ChecksGreenRun == sl.LastRunID {
		return false
	}
	r := s.Runs[sl.LastRunID]
	return r != nil && checksRework(r.History.ReworkReason)
}

// observeFailingChecks closes the streak's ask when the failing set or signature changes, before the event that
// records the new streak is applied.
func (d *decider) observeFailingChecks(sl *Slice, head string, observed *FailingChecks) {
	prev := sl.ChecksStreak
	if prev == nil || prev.AskID == "" {
		return
	}
	if next := nextChecksStreak(prev, head, observed, false); next == nil || next.AskID == "" {
		d.closeFlagID(prev.AskID, "closed: the failing required checks changed")
	}
}

func (d *decider) checksTurnedGreen(sl *Slice) {
	if sl.ChecksStreak != nil && sl.ChecksStreak.AskID != "" {
		d.closeFlagID(sl.ChecksStreak.AskID, "closed: required checks are green")
	}
}

// ReworkStop reports why no further rework run may start for the slice now, or "" when one may. A claim that
// continues a handed-off run starts no new run, as countReworkRun does not count it, so only a red base stops it.
func (s *State) ReworkStop(sl *Slice, now time.Time) string {
	if sl == nil || !sl.Rework || (sl.Status != SliceQueued && sl.Status != SliceStalled) {
		return ""
	}
	settings := DefaultMergeSettings()
	if ws := s.Workstreams[sl.Workstream]; ws != nil {
		settings = ws.MergeSettings()
	}
	if checksRework(sl.ReworkReason) && sl.BaseRedHeld(sl.FailedHead) {
		return ReworkStopBaseRed
	}
	if sl.HandedOff {
		return ""
	}
	if sl.BaseReworkCapped() {
		return ReworkStopBaseRetries
	}
	if checksRework(sl.ReworkReason) {
		if streak := sl.ChecksStreak; streak != nil {
			if streak.Unread != "" && streak.Runs >= 1 {
				return ReworkStopUnread
			}
			if streak.Runs >= settings.ReworkRunLimit() {
				return ReworkStopRunCap
			}
		}
	}
	if budget, window := settings.ReworkBudgetLimit(); budget > 0 && sl.reworkRunsSince(now.Add(-window)) >= budget {
		return ReworkStopBudget
	}
	return ""
}

func (sl *Slice) reworkRunsSince(since time.Time) int {
	runs := 0
	for _, start := range sl.ReworkStarts {
		if start.After(since) && !start.Before(sl.ReworkBudgetSince) {
			runs++
		}
	}
	return runs
}

func reworkStopMessage(kind string) string {
	switch kind {
	case ReworkStopBaseRed:
		return "held: the failing required checks are also red on the base branch"
	case ReworkStopUnread:
		return "held: the rework run count or failure signature could not be read"
	case ReworkStopRunCap:
		return "held: consecutive rework runs left the same required checks failing"
	case ReworkStopBudget:
		return "held: the slice's rework budget is spent for this window"
	case ReworkStopBaseRetries:
		return "held: rework runs at this head left the PR conflicting with or behind its base"
	}
	return ""
}

// raiseReworkStops raises one ask to the item owner for each slice whose rework is stopped by the run cap, an unread
// run count or signature, or the rework budget, unless an ask already holds it.
func (d *decider) raiseReworkStops() {
	for _, sl := range sortedSlices(d.s) {
		kind := d.s.ReworkStop(sl, d.now)
		if kind == "" || kind == ReworkStopBaseRed || sl.ReworkGuardHeld() || len(d.s.holdAsks(sl)) > 0 {
			continue
		}
		switch {
		case kind == ReworkStopBudget && sl.ReworkBudgetAsk != "":
			continue
		case kind == ReworkStopBaseRetries && sl.BaseRework.AskID != "":
			continue
		case kind != ReworkStopBudget && kind != ReworkStopBaseRetries && sl.ChecksStreak.AskID != "":
			continue
		}
		owner := ""
		if it := d.s.Items[sl.ItemID]; it != nil {
			owner = it.Owner
		}
		head := sl.FailedHead
		if head == "" && sl.PR != nil {
			head = sl.PR.HeadSHA
		}
		ref := sl.ID
		if sl.PR != nil {
			ref = fmt.Sprintf("%s#%d", sl.PR.Repo, sl.PR.Number)
		}
		var question string
		switch kind {
		case ReworkStopRunCap:
			streak := sl.ChecksStreak
			question = fmt.Sprintf("%d rework runs on %s have left the same required checks failing, now at %s: %s (failure signature: %s). "+
				"Metronome queues no further rework for them until you answer; the ask clears if the failing checks change or turn green.",
				streak.Runs, ref, shortSHA(head), strings.Join(streak.Checks, ", "), streak.Signature)
		case ReworkStopUnread:
			streak := sl.ChecksStreak
			failing := strings.Join(streak.Checks, ", ")
			if failing == "" {
				failing = "required checks"
			}
			question = fmt.Sprintf("Metronome cannot read the %s of the rework runs on %s at %s (%s failing, %d runs counted), "+
				"so it queues no further rework until you answer.", streak.Unread, ref, shortSHA(head), failing, streak.Runs)
		case ReworkStopBaseRetries:
			question = fmt.Sprintf("%s %s at %s after %d rework runs at this head ended without changing that. "+
				"Metronome starts no further rework run at this head until you answer; the ask closes if the head changes "+
				"or the PR stops needing this rework.", ref, baseReworkState(sl.BaseRework.Reason), shortSHA(head), sl.BaseRework.Runs)
		case ReworkStopBudget:
			budget, window := d.s.Workstreams[sl.Workstream].MergeSettings().ReworkBudgetLimit()
			question = fmt.Sprintf("Slice %s on %s at %s has started %d rework runs within %s, its rework budget. "+
				"Metronome queues no further rework until you answer.", sl.ID, ref, shortSHA(head), budget, window)
		}
		id := d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskDecide, owner, question)
		d.emit(EvReworkStopped, reworkStopped{SliceID: sl.ID, Kind: kind, FlagID: id, HeadSHA: head})
	}
}

func (s *State) applyReworkStopped(e Event) error {
	var p reworkStopped
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	sl := s.Slices[p.SliceID]
	if sl == nil {
		return errUnknown("slice", p.SliceID)
	}
	switch {
	case p.Kind == ReworkStopBudget:
		sl.ReworkBudgetAsk = p.FlagID
	case p.Kind == ReworkStopBaseRetries && sl.BaseRework != nil:
		runs := *sl.BaseRework
		runs.AskID = p.FlagID
		sl.BaseRework = &runs
	case sl.ChecksStreak != nil:
		streak := *sl.ChecksStreak
		streak.AskID = p.FlagID
		sl.ChecksStreak = &streak
	}
	sl.Version++
	return nil
}

// reworkStopAnswered lets rework resume after the owner answers the stop ask, or answers any decide ask on the slice
// while a streak is counting, since the owner has then seen the failing checks and said how to proceed.
func (sl *Slice) reworkStopAnswered(flag *Flag, answered bool, at time.Time) {
	flagID := flag.ID
	if streak := sl.ChecksStreak; streak != nil && (streak.AskID == flagID || answered && flag.Ask == AskDecide) {
		next := *streak
		next.Runs, next.Unread, next.AskID = 0, "", ""
		sl.ChecksStreak = &next
	}
	if sl.ReworkBudgetAsk == flagID {
		sl.ReworkBudgetAsk, sl.ReworkBudgetSince = "", at
	}
	sl.baseReworkAskClosed(flagID)
}

// countReworkRun counts a claimed rework run. A claim after a handoff release continues the handed-off run, which the
// loop guard does not count as finished either, so it is not counted again.
func (sl *Slice) countReworkRun(at time.Time) {
	if !sl.Rework || sl.HandedOff {
		return
	}
	sl.ReworkStarts = slices.DeleteFunc(slices.Clone(sl.ReworkStarts), func(start time.Time) bool { return !start.After(at.Add(-maxReworkBudgetWindow)) })
	sl.ReworkStarts = append(sl.ReworkStarts, at)
	sl.countBaseReworkRun()
	if !checksRework(sl.ReworkReason) || sl.ChecksStreak == nil {
		return
	}
	next := *sl.ChecksStreak
	next.Runs++
	sl.ChecksStreak = &next
}
