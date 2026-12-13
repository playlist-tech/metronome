package flow

import "time"

type watchBudget struct {
	limited   bool
	remaining int
}

func (s *State) watchBudget(workstream, source string, spec WatchSpec, now time.Time) watchBudget {
	if spec.RateLimit == 0 {
		return watchBudget{}
	}
	since := now.Add(-spec.WindowDuration())
	used := 0
	for _, it := range s.Items {
		if it.Workstream != workstream || it.Watch == nil || it.Watch.Source != source {
			continue
		}
		for _, f := range it.Watch.Findings {
			if f.RecordedAt.After(since) {
				used++
			}
		}
	}
	return watchBudget{limited: true, remaining: max(spec.RateLimit-used, 0)}
}

func (b *watchBudget) take() bool {
	if !b.limited {
		return true
	}
	if b.remaining == 0 {
		return false
	}
	b.remaining--
	return true
}
