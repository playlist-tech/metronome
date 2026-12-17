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

	head         string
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
		EvChecksIncompleteRaised, EvChecksIncompleteCleared, EvBaseRedRaised, EvBaseRedCleared:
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
		if sl.Status != SlicePROpen {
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
			c.enter(CyclePhaseWaitingOnCI, e.At)
		}
	case EvChecksCompleted:
		switch {
		case success:
			c.enter(CyclePhaseWaiting, e.At)
		case sl.Rework:
			c.enter(CyclePhaseReworkRun, e.At)
		default:
			c.enter(CyclePhaseWaiting, e.At)
		}
	case EvChecksRerunRequested:
		c.enter(CyclePhaseRerun, e.At)
	case EvReworkGuarded:
		switch reason {
		case ReworkGuardRerun:
			c.enter(CyclePhaseRerun, e.At)
		case ReworkGuardRelease:
			c.enter(CyclePhaseReworkRun, e.At)
		default:
			c.enter(CyclePhaseWaiting, e.At)
		}
	case EvPRReworkRequested:
		c.enter(CyclePhaseReworkRun, e.At)
	case EvChecksIncompleteRaised:
		c.enter(CyclePhaseUnread, e.At)
	case EvChecksIncompleteCleared:
		if c.Phase == CyclePhaseUnread {
			c.enter(CyclePhaseWaitingOnCI, e.At)
		}
	case EvBaseRedRaised:
		c.enter(CyclePhaseWaiting, e.At)
	case EvBaseRedCleared:
		if c.Phase == CyclePhaseWaiting {
			c.enter(CyclePhaseWaitingOnCI, e.At)
		}
	}
}
