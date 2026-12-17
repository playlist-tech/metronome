package flow

import (
	"encoding/json"
	"time"
)

const (
	CyclePhaseWaitingOnCI = "waiting_on_ci"
	CyclePhaseReworkRun   = "rework_run"
	CyclePhaseRerun       = "rerun"
	CyclePhaseUnread      = "unread"
	CyclePhaseWaiting     = "waiting"
)

// CycleTime is a slice's time from its PR being recorded open to its first move into human review, split by what the
// slice was waiting on. It is derived on replay from events already in the log. Time spent while the check report was
// incomplete, or waiting on anything other than CI, a rework run or a re-run, is unattributed rather than guessed.
type CycleTime struct {
	OpenedAt            time.Time `json:"opened_at"`
	ReadyAt             time.Time `json:"ready_at,omitzero"`
	Phase               string    `json:"phase,omitempty"`
	PhaseSince          time.Time `json:"phase_since,omitzero"`
	WaitingOnCISeconds  int64     `json:"waiting_on_ci_seconds"`
	ReworkRunsSeconds   int64     `json:"rework_runs_seconds"`
	RerunsSeconds       int64     `json:"reruns_seconds"`
	UnattributedSeconds int64     `json:"unattributed_seconds"`
	IncompleteRead      bool      `json:"incomplete_read,omitempty"`

	head string
	// asked is set while the rework loop guard's ask is the latest thing the slice waits on. A base-red hold or an
	// incomplete report raised over the ask shares its unattributed time, and clearing either returns to the ask.
	asked bool
	// interrupted is the rework run or re-run a base-red hold or an incomplete report was raised over, so that clearing
	// the hold or the report returns the rest of the run to it rather than to waiting on CI.
	interrupted  string
	ci           time.Duration
	rework       time.Duration
	rerun        time.Duration
	unattributed time.Duration
}

func (c *CycleTime) open() bool { return c != nil && c.Phase != "" }

func (c *CycleTime) enter(phase string, at time.Time) {
	if span := at.Sub(c.PhaseSince); span > 0 {
		switch c.Phase {
		case CyclePhaseWaitingOnCI:
			c.ci += span
		case CyclePhaseReworkRun:
			c.rework += span
		case CyclePhaseRerun:
			c.rerun += span
		default:
			c.unattributed += span
		}
	}
	if at.After(c.PhaseSince) {
		c.PhaseSince = at
	}
	c.Phase = phase
	if phase == CyclePhaseUnread {
		c.IncompleteRead = true
	}
	c.WaitingOnCISeconds = int64(c.ci / time.Second)
	c.ReworkRunsSeconds = int64(c.rework / time.Second)
	c.RerunsSeconds = int64(c.rerun / time.Second)
	c.UnattributedSeconds = int64(c.unattributed / time.Second)
}

// move enters a phase that replaces whatever the slice was waiting on, including an open loop-guard ask and any run a
// hold interrupted.
func (c *CycleTime) move(phase string, at time.Time) {
	c.asked = false
	c.interrupted = ""
	c.enter(phase, at)
}

// hold enters a base-red hold or an incomplete report, remembering a rework run or re-run it interrupts.
func (c *CycleTime) hold(phase string, at time.Time) {
	if c.Phase == CyclePhaseReworkRun || c.Phase == CyclePhaseRerun {
		c.interrupted = c.Phase
	}
	c.enter(phase, at)
}

// resume leaves a base-red hold or an incomplete report. The loop guard's ask wins while it is still open; otherwise
// a report still incomplete or a base-red hold still raised keeps the slice there, then the interrupted rework run
// or re-run resumes, and only with none of those does the slice go back to waiting on CI.
func (c *CycleTime) resume(sl *Slice, at time.Time) {
	switch {
	case c.asked:
		c.enter(CyclePhaseWaiting, at)
	case sl.ChecksIncomplete != nil:
		c.enter(CyclePhaseUnread, at)
	case sl.BaseRed != nil:
		c.enter(CyclePhaseWaiting, at)
	case c.interrupted != "":
		phase := c.interrupted
		c.interrupted = ""
		c.enter(phase, at)
	default:
		c.enter(CyclePhaseWaitingOnCI, at)
	}
}

func (c *CycleTime) finish(at time.Time, ready bool) {
	c.enter("", at)
	c.PhaseSince = time.Time{}
	if ready {
		c.ReadyAt = at
	}
}

func cycleEvent(eventType string) bool {
	switch eventType {
	case EvPROpened, EvChecksCompleted, EvChecksRerunRequested, EvReworkGuarded, EvPRReworkRequested,
		EvChecksIncompleteRaised, EvChecksIncompleteCleared, EvBaseRedRaised, EvBaseRedCleared, EvReworkCleared:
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
		}
		if json.Unmarshal(e.Data, &p) == nil {
			if sl := s.Slices[p.SliceID]; sl != nil {
				s.stepCycle(sl, e, p.HeadSHA, p.Success, p.Reason)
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
		switch sl.Status {
		case SliceInReview, SliceApproved:
			sl.cycle.finish(e.At, true)
			delete(s.openCycles, id)
		case SliceMerged, SliceDropped:
			sl.cycle.finish(e.At, false)
			delete(s.openCycles, id)
		}
	}
}

func (s *State) stepCycle(sl *Slice, e Event, head string, success bool, reason string) {
	if e.Type == EvPROpened && sl.cycle == nil {
		// Only a PR seen opening before the slice ever reached review starts the clock. An adopted PR has no observed
		// open, and a push after review is rework, not an open.
		if sl.Status != SlicePROpen || sl.Adopted != nil || sl.reviewed {
			return
		}
		sl.cycle = &CycleTime{OpenedAt: e.At, PhaseSince: e.At, Phase: CyclePhaseWaitingOnCI, head: head}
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
			c.head = head
			c.move(CyclePhaseWaitingOnCI, e.At)
		}
	case EvChecksCompleted:
		switch {
		case success:
			c.move(CyclePhaseWaiting, e.At)
		case sl.Rework:
			c.move(CyclePhaseReworkRun, e.At)
		default:
			c.move(CyclePhaseWaiting, e.At)
		}
	case EvChecksRerunRequested:
		c.move(CyclePhaseRerun, e.At)
	case EvReworkGuarded:
		switch reason {
		case ReworkGuardRerun:
			c.move(CyclePhaseRerun, e.At)
		case ReworkGuardRelease:
			c.move(CyclePhaseReworkRun, e.At)
		default:
			c.move(CyclePhaseWaiting, e.At)
			c.asked = reason == ReworkGuardAsk
		}
	case EvPRReworkRequested:
		c.move(CyclePhaseReworkRun, e.At)
	case EvReworkCleared:
		// A conflict rework cleared at the same head emits no pr_opened: the slice is back to pr_open with no rework
		// pending, so a rework run it was in, or one a hold interrupted, ends and the slice waits on CI again.
		if head != c.head {
			return
		}
		switch {
		case c.Phase == CyclePhaseReworkRun:
			c.move(CyclePhaseWaitingOnCI, e.At)
		case c.interrupted == CyclePhaseReworkRun:
			c.interrupted = ""
		}
	case EvChecksIncompleteRaised:
		c.hold(CyclePhaseUnread, e.At)
	case EvChecksIncompleteCleared:
		if c.Phase == CyclePhaseUnread {
			c.resume(sl, e.At)
		}
	case EvBaseRedRaised:
		c.hold(CyclePhaseWaiting, e.At)
	case EvBaseRedCleared:
		if c.Phase == CyclePhaseWaiting {
			c.resume(sl, e.At)
		}
	}
}
