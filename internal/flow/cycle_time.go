package flow

import (
	"encoding/json"
	"time"
)

const (
	CyclePhaseWaitingOnCI          = "waiting_on_ci"
	CyclePhaseReworkRun            = "rework_run"
	CyclePhaseRerun                = "rerun"
	CyclePhaseFixingReviewFeedback = "fixing_review_feedback"
	CyclePhaseFixingBaseConflicts  = "fixing_base_conflicts"
	CyclePhaseWaitingForReviewer   = "waiting_for_reviewer"
	CyclePhaseWaitingForMerge      = "waiting_for_merge"
	CyclePhaseUnread               = "unread"
	CyclePhaseHeld                 = "held"
	CyclePhaseWaiting              = "waiting"

	CycleExcludedMissing    = "missing"
	CycleExcludedUnreadable = "unreadable"
)

// CycleTime is a slice's time from its PR being recorded open to its merge, split by what the slice was waiting on.
// It is derived on replay from events already in the log. The split is set only once the PR has merged; a merged PR
// whose open was not observed, or whose check report could not be read, is excluded instead.
type CycleTime struct {
	OpenedAt       time.Time       `json:"opened_at,omitzero"`
	ReadyAt        time.Time       `json:"ready_at,omitzero"`
	MergedAt       time.Time       `json:"merged_at,omitzero"`
	Phase          string          `json:"phase,omitempty"`
	PhaseSince     time.Time       `json:"phase_since,omitzero"`
	Split          *CycleSplit     `json:"split,omitempty"`
	Counts         *CycleCounts    `json:"counts,omitempty"`
	Excluded       *CycleExclusion `json:"excluded,omitempty"`
	IncompleteRead bool            `json:"incomplete_read,omitempty"`

	head string
	// track is what the PR itself is waiting on, before it is weighed against the review wait the slice status shows.
	track string
	// asked is set while the rework loop guard's ask is the latest thing the slice waits on. A base-red hold or an
	// incomplete report raised over the ask shares its time, and clearing either returns to the ask.
	asked bool
	// interrupted is the run, or the plain wait, a base-red hold or an incomplete report was raised over, so that
	// clearing the hold or the report returns the rest of it there rather than to waiting on CI.
	interrupted string
	readyAt     time.Time
	spans       map[string]time.Duration
	counts      CycleCounts
	// roundOpen is set from a review-feedback request until the next head or the slice's return to review ends it.
	roundOpen bool
	// conflictHead is the head whose base conflict is already counted.
	conflictHead string
}

// CycleCounts is how many review rounds and base conflicts a merged PR went through between open and merge. Every
// review round ends either with a new head (with commit) or with the slice back in review at the same head (reply
// only); a round still open at merge is in neither sub-count.
type CycleCounts struct {
	ReviewRounds           int `json:"review_rounds"`
	ReviewRoundsWithCommit int `json:"review_rounds_with_commit"`
	ReviewRoundsReplyOnly  int `json:"review_rounds_reply_only"`
	BaseConflicts          int `json:"base_conflicts"`
}

// CycleSplit is a merged PR's open-to-merge time in whole seconds. The parts add up exactly to TotalSeconds.
type CycleSplit struct {
	TotalSeconds                int64             `json:"total_seconds"`
	WaitingOnCISeconds          int64             `json:"waiting_on_ci_seconds"`
	FixingFailedChecks          FailedChecksSplit `json:"fixing_failed_checks"`
	FixingReviewFeedbackSeconds int64             `json:"fixing_review_feedback_seconds"`
	FixingBaseConflictsSeconds  int64             `json:"fixing_base_conflicts_seconds"`
	WaitingForReviewerSeconds   int64             `json:"waiting_for_reviewer_seconds"`
	WaitingForMergeSeconds      int64             `json:"waiting_for_merge_seconds"`
	OtherSeconds                int64             `json:"other_seconds"`
}

type FailedChecksSplit struct {
	Seconds           int64 `json:"seconds"`
	ReworkRunsSeconds int64 `json:"rework_runs_seconds"`
	RerunsSeconds     int64 `json:"reruns_seconds"`
}

// CycleExclusion names the event a merged PR's measurement lacks: one never recorded, or one that could not be read.
type CycleExclusion struct {
	Reason string `json:"reason"`
	Event  string `json:"event"`
}

// CycleTimeCounts says how many merged PRs among a set of slices were measured and how many were excluded, by the
// event that was missing or could not be read.
type CycleTimeCounts struct {
	Measured   int            `json:"measured"`
	Excluded   int            `json:"excluded"`
	Missing    map[string]int `json:"missing,omitempty"`
	Unreadable map[string]int `json:"unreadable,omitempty"`
}

func CountCycleTimes(slices []Slice) *CycleTimeCounts {
	var counts CycleTimeCounts
	for _, sl := range slices {
		c := sl.CycleTime
		switch {
		case c == nil:
		case c.Split != nil:
			counts.Measured++
		case c.Excluded != nil:
			counts.Excluded++
			by := &counts.Missing
			if c.Excluded.Reason == CycleExcludedUnreadable {
				by = &counts.Unreadable
			}
			if *by == nil {
				*by = map[string]int{}
			}
			(*by)[c.Excluded.Event]++
		}
	}
	if counts.Measured == 0 && counts.Excluded == 0 {
		return nil
	}
	return &counts
}

func (c *CycleTime) open() bool { return c != nil && c.Phase != "" }

func reworkRun(phase string) bool {
	switch phase {
	case CyclePhaseReworkRun, CyclePhaseFixingReviewFeedback, CyclePhaseFixingBaseConflicts:
		return true
	}
	return false
}

func run(phase string) bool { return phase == CyclePhaseRerun || reworkRun(phase) }

// attributed applies the overlap order: a hold, an ask, a run and waiting on CI take precedence over waiting for
// merge or for a reviewer, which take precedence over plain waiting.
func (c *CycleTime) attributed(status SliceStatus) string {
	if c.track != CyclePhaseWaiting {
		return c.track
	}
	switch status {
	case SliceApproved:
		return CyclePhaseWaitingForMerge
	case SliceInReview:
		return CyclePhaseWaitingForReviewer
	}
	return CyclePhaseWaiting
}

func (c *CycleTime) settle(status SliceStatus, at time.Time) {
	phase := c.attributed(status)
	if phase == c.Phase {
		return
	}
	if span := at.Sub(c.PhaseSince); span > 0 {
		if c.spans == nil {
			c.spans = map[string]time.Duration{}
		}
		c.spans[c.Phase] += span
	}
	if at.After(c.PhaseSince) {
		c.PhaseSince = at
	}
	c.Phase = phase
	if phase == CyclePhaseUnread {
		c.IncompleteRead = true
	}
}

// move enters a phase that replaces whatever the slice was waiting on, including an open loop-guard ask and any run a
// hold interrupted.
func (c *CycleTime) move(phase string) {
	c.asked = false
	c.interrupted = ""
	c.track = phase
}

// hold enters a base-red hold or an incomplete report, remembering a run or a plain wait it interrupts. A plain wait is
// remembered because no checks_completed follows to end it: the checks result was already recorded, and clearing the
// hold leaves it alone.
func (c *CycleTime) hold(phase string) {
	if run(c.track) || c.track == CyclePhaseWaiting {
		c.interrupted = c.track
	}
	c.track = phase
}

// resume leaves a base-red hold or an incomplete report. The loop guard's ask wins while it is still open; otherwise
// a report still incomplete or a base-red hold still raised keeps the slice there, then the interrupted run or plain
// wait resumes, and only with none of those does the slice go back to waiting on CI.
func (c *CycleTime) resume(sl *Slice) {
	switch {
	case c.asked:
		c.track = CyclePhaseHeld
	case sl.ChecksIncomplete != nil:
		c.track = CyclePhaseUnread
	case sl.BaseRed != nil:
		c.track = CyclePhaseHeld
	case c.interrupted != "":
		c.track, c.interrupted = c.interrupted, ""
	default:
		c.track = CyclePhaseWaitingOnCI
	}
}

func (c *CycleTime) finish(status SliceStatus, at time.Time) {
	c.track = ""
	c.settle(status, at)
	end := c.PhaseSince
	c.PhaseSince = time.Time{}
	if status != SliceMerged {
		return
	}
	c.MergedAt, c.ReadyAt = end, c.readyAt
	if c.IncompleteRead {
		c.Excluded = &CycleExclusion{Reason: CycleExcludedUnreadable, Event: EvChecksCompleted}
		return
	}
	c.Split = c.split(end)
	counts := c.counts
	c.Counts = &counts
}

func (c *CycleTime) openRound() {
	if !c.roundOpen {
		c.roundOpen = true
		c.counts.ReviewRounds++
	}
}

func (c *CycleTime) closeRound(withCommit bool) {
	if !c.roundOpen {
		return
	}
	c.roundOpen = false
	if withCommit {
		c.counts.ReviewRoundsWithCommit++
	} else {
		c.counts.ReviewRoundsReplyOnly++
	}
}

func (c *CycleTime) baseConflict(head string) {
	if head == "" {
		head = c.head
	}
	if head != c.conflictHead {
		c.conflictHead = head
		c.counts.BaseConflicts++
	}
}

func (c *CycleTime) countRework(reason, head string) {
	switch reworkPhase(reason) {
	case CyclePhaseFixingReviewFeedback:
		c.openRound()
	case CyclePhaseFixingBaseConflicts:
		c.baseConflict(head)
	}
}

// split converts the open-to-merge spans to whole seconds. Each part is truncated on its own and the residue of
// every truncation goes to other, so the parts add up exactly to the whole-second total.
func (c *CycleTime) split(end time.Time) *CycleSplit {
	seconds := func(phase string) int64 { return int64(c.spans[phase] / time.Second) }
	s := &CycleSplit{
		TotalSeconds:       int64(end.Sub(c.OpenedAt) / time.Second),
		WaitingOnCISeconds: seconds(CyclePhaseWaitingOnCI),
		FixingFailedChecks: FailedChecksSplit{
			ReworkRunsSeconds: seconds(CyclePhaseReworkRun),
			RerunsSeconds:     seconds(CyclePhaseRerun),
		},
		FixingReviewFeedbackSeconds: seconds(CyclePhaseFixingReviewFeedback),
		FixingBaseConflictsSeconds:  seconds(CyclePhaseFixingBaseConflicts),
		WaitingForReviewerSeconds:   seconds(CyclePhaseWaitingForReviewer),
		WaitingForMergeSeconds:      seconds(CyclePhaseWaitingForMerge),
	}
	s.FixingFailedChecks.Seconds = s.FixingFailedChecks.ReworkRunsSeconds + s.FixingFailedChecks.RerunsSeconds
	s.OtherSeconds = s.TotalSeconds - s.WaitingOnCISeconds - s.FixingFailedChecks.Seconds - s.FixingReviewFeedbackSeconds -
		s.FixingBaseConflictsSeconds - s.WaitingForReviewerSeconds - s.WaitingForMergeSeconds
	return s
}

func reworkPhase(reason string) string {
	switch reason {
	case ResumeChecksFailed, ResumeChecksFailedAfterApproval:
		return CyclePhaseReworkRun
	case ResumeChangesRequested, ResumeReviewComments, ResumeReviewTriage, ResumeReviewCommand:
		return CyclePhaseFixingReviewFeedback
	case ResumeConflictsWithBase, ResumeBehindBase, ResumeBranchUpdateFailed:
		return CyclePhaseFixingBaseConflicts
	}
	return CyclePhaseWaiting
}

func cycleEvent(eventType string) bool {
	switch eventType {
	case EvPROpened, EvChecksCompleted, EvChecksRerunRequested, EvReworkGuarded, EvPRReworkRequested,
		EvChecksIncompleteRaised, EvChecksIncompleteCleared, EvBaseRedRaised, EvBaseRedCleared, EvReworkCleared,
		EvPRChangesRequested, EvReviewReworkRequested, EvBranchUpdateRequested, EvBranchUpdateRefused, EvPRReadyForReview,
		EvPRMerged:
		return true
	}
	return false
}

func (s *State) clockCycle(e Event) {
	if cycleEvent(e.Type) {
		var p struct {
			SliceID string `json:"slice_id"`
			HeadSHA string `json:"head_sha"`
			Success bool   `json:"success"`
			Reason  string `json:"reason"`
			Trigger string `json:"trigger"`
		}
		if json.Unmarshal(e.Data, &p) == nil {
			if sl := s.Slices[p.SliceID]; sl != nil {
				s.stepCycle(sl, e, p.HeadSHA, p.Success, p.Reason, p.Trigger)
			}
		}
	}
	for _, sl := range s.Slices {
		if sl.Status == SliceInReview || sl.Status == SliceApproved {
			sl.reviewed = true
		}
	}
	for id := range s.openCycles {
		sl := s.Slices[id]
		if sl == nil || !sl.cycle.open() {
			delete(s.openCycles, id)
			continue
		}
		c := sl.cycle
		switch sl.Status {
		case SliceMerged, SliceDropped:
			c.finish(sl.Status, e.At)
			delete(s.openCycles, id)
			continue
		case SliceInReview, SliceApproved:
			if c.readyAt.IsZero() {
				c.readyAt = e.At
			}
		}
		c.settle(sl.Status, e.At)
	}
}

func (s *State) stepCycle(sl *Slice, e Event, head string, success bool, reason, trigger string) {
	if e.Type == EvPRMerged && sl.cycle == nil && sl.PR != nil {
		sl.cycle = &CycleTime{MergedAt: e.At, Excluded: &CycleExclusion{Reason: CycleExcludedMissing, Event: EvPROpened}}
		return
	}
	if e.Type == EvPROpened && sl.cycle == nil {
		// Only a PR seen opening before the slice ever reached review starts the clock. An adopted PR has no observed
		// open, and a push after review is rework, not an open.
		if sl.Status != SlicePROpen || sl.Adopted != nil || sl.reviewed {
			return
		}
		sl.cycle = &CycleTime{OpenedAt: e.At, PhaseSince: e.At, Phase: CyclePhaseWaitingOnCI, track: CyclePhaseWaitingOnCI, head: head}
		s.openCycles[sl.ID] = struct{}{}
		return
	}
	c := sl.cycle
	if !c.open() {
		return
	}
	switch e.Type {
	case EvPROpened:
		if head != c.head {
			c.closeRound(true)
			c.head = head
			c.move(CyclePhaseWaitingOnCI)
		}
	case EvPRReadyForReview:
		c.closeRound(false)
	case EvChecksCompleted:
		switch {
		case success:
			c.move(CyclePhaseWaiting)
		case sl.Rework:
			c.move(reworkPhase(sl.ReworkReason))
		default:
			c.move(CyclePhaseWaiting)
		}
	case EvChecksRerunRequested:
		c.move(CyclePhaseRerun)
	case EvReworkGuarded:
		switch reason {
		case ReworkGuardRerun:
			c.move(CyclePhaseRerun)
		case ReworkGuardRelease:
			c.move(CyclePhaseReworkRun)
		case ReworkGuardAsk:
			c.move(CyclePhaseHeld)
			c.asked = true
		default:
			c.move(CyclePhaseWaiting)
		}
	case EvPRReworkRequested, EvPRChangesRequested:
		c.countRework(sl.ReworkReason, head)
		c.move(reworkPhase(sl.ReworkReason))
	case EvReviewReworkRequested:
		if trigger != ReviewTriggerChecks {
			c.countRework(sl.ReworkReason, head)
			c.move(reworkPhase(sl.ReworkReason))
		}
	case EvBranchUpdateRequested:
		c.baseConflict(head)
		c.move(CyclePhaseFixingBaseConflicts)
	case EvBranchUpdateRefused:
		// A refused update starts no rework and no new head, so nothing else ends the update the request began: the
		// slice goes back to plain waiting and the wait its status shows. Only a track the request itself put on
		// fixing base conflicts is ended; a hold or a run that took over since is left alone.
		if c.track == CyclePhaseFixingBaseConflicts && head == c.head {
			c.move(CyclePhaseWaiting)
		}
	case EvReworkCleared:
		// A rework cleared at the same head emits no pr_opened: the slice is back to pr_open with no rework pending,
		// so a rework run it was in, or one a hold interrupted, ends. Clearing leaves the recorded checks result alone
		// and the poller reports checks only when that result changes, so with checks already green at this head no
		// checks_completed follows: the slice goes back to plain waiting rather than to waiting on CI.
		if head != c.head {
			return
		}
		c.closeRound(false)
		switch {
		case reworkRun(c.track) && sl.PR != nil && sl.PR.HeadSHA == head && sl.PR.ChecksRecorded && sl.PR.ChecksGreen:
			c.move(CyclePhaseWaiting)
		case reworkRun(c.track):
			c.move(CyclePhaseWaitingOnCI)
		case reworkRun(c.interrupted):
			c.interrupted = ""
		}
	case EvChecksIncompleteRaised:
		c.hold(CyclePhaseUnread)
	case EvChecksIncompleteCleared:
		if c.track == CyclePhaseUnread {
			c.resume(sl)
		}
	case EvBaseRedRaised:
		c.hold(CyclePhaseHeld)
	case EvBaseRedCleared:
		// Only a track the hold still holds resumes: one that checks or a fix outside a run already moved on, to plain
		// waiting or anywhere else, is left where it is.
		if c.track == CyclePhaseHeld {
			c.resume(sl)
		}
	}
}

func (s *State) SliceCycleTime(id string) *CycleTime {
	sl := s.Slices[id]
	if sl == nil || sl.cycle == nil {
		return nil
	}
	cycle := *sl.cycle
	return &cycle
}
