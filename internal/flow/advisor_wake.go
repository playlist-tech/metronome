package flow

import "encoding/json"

// advisorWakeKey names the stored advisor a wake channel belongs to.
type advisorWakeKey struct{ workstream, advisor string }

// AdvisorChanged returns a channel that closes at the next engine change that could give the stored advisor of that
// name in that workstream new work: an event in its own workstream, or one whose workstream cannot be told. It stays
// open for the advisor's own bookkeeping (what it records as dispatched, finished, failed or advanced, and the
// recommendations it attaches) and for changes in other workstreams, so an advisor does not run a round, and rebuild
// its asks, for writes of its own or of a workstream it does not serve.
func (e *Engine) AdvisorChanged(workstream, advisor string) <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	key := advisorWakeKey{workstream, advisor}
	if e.advisorWake == nil {
		e.advisorWake = map[advisorWakeKey]chan struct{}{}
	}
	ch := e.advisorWake[key]
	if ch == nil {
		ch = make(chan struct{})
		e.advisorWake[key] = ch
	}
	return ch
}

// wakeAdvisors closes the wake channel of every stored advisor the stored event may give work, once the event is
// applied. The caller holds e.mu.
func (e *Engine) wakeAdvisors(ev Event) {
	if len(e.advisorWake) == 0 {
		return
	}
	workstream, known := e.state.eventWorkstream(ev)
	for key, ch := range e.advisorWake {
		if known && key.workstream != workstream || advisorOwnWrite(ev, key.advisor) {
			continue
		}
		close(ch)
		e.advisorWake[key] = make(chan struct{})
	}
}

// advisorOwnWrite reports whether ev is bookkeeping a stored advisor's host loop writes while it runs a round: the
// asks recorded as dispatched, finished, failed or advanced, or a recommendation the advisor attached. Another
// advisor's bookkeeping changes nothing this advisor would be offered either.
func advisorOwnWrite(ev Event, advisor string) bool {
	switch ev.Type {
	case EvAdvisorDispatched, EvAdvisorFinished, EvAdvisorFailed, EvAdvisorAdvanced:
		return true
	case EvRecommendationAttached:
		var p struct {
			Advisor string `json:"advisor"`
		}
		return json.Unmarshal(ev.Data, &p) == nil && p.Advisor == advisor
	}
	return false
}

// eventWorkstream is the workstream an applied event belongs to, read from the event's own workstream or from the
// flag, slice, item or run it names. known is false when none resolves, and the event then counts for every
// workstream.
func (s *State) eventWorkstream(ev Event) (workstream string, known bool) {
	var p struct {
		Workstream string `json:"workstream"`
		FlagID     string `json:"flag_id"`
		SliceID    string `json:"slice_id"`
		ItemID     string `json:"item_id"`
		RunID      string `json:"run_id"`
	}
	if json.Unmarshal(ev.Data, &p) != nil {
		return "", false
	}
	switch {
	case p.Workstream != "":
		return p.Workstream, true
	case p.FlagID != "":
		if f := s.Flags[p.FlagID]; f != nil {
			if stream, _ := s.waitSubject(f.Subject); stream != "" {
				return stream, true
			}
		}
	case p.SliceID != "":
		if sl := s.Slices[p.SliceID]; sl != nil && sl.Workstream != "" {
			return sl.Workstream, true
		}
	case p.ItemID != "":
		if it := s.Items[p.ItemID]; it != nil && it.Workstream != "" {
			return it.Workstream, true
		}
	case p.RunID != "":
		if run := s.Runs[p.RunID]; run != nil {
			if it := s.Items[run.ItemID]; it != nil && it.Workstream != "" {
				return it.Workstream, true
			}
		}
	}
	return "", false
}
