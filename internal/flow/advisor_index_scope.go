package flow

import "encoding/json"

// advisorIndexWatermarks records, per workstream, the last event that may have changed that workstream's advisor
// index, so a batch scan reuses the index it built while only other workstreams are written. An advisor index is
// derived from the workstream's items, their slices and the item refs those resolve through, and the answered flags
// on the workstream's items and slices. An event counts for the workstreams it names, or that the flag, slice, item or
// run it names belongs to, both before and after it applies; and for every workstream when none of those resolves,
// when it adds or removes an item or a ref (another workstream's item can become, or stop being, what a ref
// resolves to), or when it renames a repository (which rewrites refs everywhere). The caller holds e.mu.
type advisorIndexWatermarks struct {
	// trackedAfter is the last event recorded before tracking began: changes after it are all noted.
	trackedAfter int64
	// all is the last event that may have changed every workstream's index.
	all int64
	// changed maps a workstream to the last event that may have changed its index.
	changed map[string]int64
}

// current reports whether an index of workstream built after event built is still what building it now would give,
// with tip the last recorded event.
func (w *advisorIndexWatermarks) current(workstream string, built, tip int64) bool {
	if built == tip {
		return true
	}
	return built >= w.trackedAfter && w.all <= built && w.changed[workstream] <= built
}

func (w *advisorIndexWatermarks) note(ev Event, scope advisorIndexScope) {
	if scope.everyWorkstream {
		w.all = ev.Seq
		return
	}
	if w.changed == nil {
		w.changed = map[string]int64{}
	}
	for _, workstream := range scope.workstreams {
		w.changed[workstream] = ev.Seq
	}
}

// advisorIndexScope is what an event may change of the advisor indexes, read before it applies and completed after.
type advisorIndexScope struct {
	workstreams     []string
	everyWorkstream bool
	// resolved is whether the event named a workstream, or one resolved from what it names, before or after it
	// applied.
	resolved    bool
	items, refs int
}

func (s *State) advisorIndexScopeOf(ev Event) advisorIndexScope {
	scope := advisorIndexScope{items: len(s.Items), refs: len(s.byRef)}
	scope.add(s, ev)
	return scope
}

// after completes the scope once ev has applied to s.
func (scope advisorIndexScope) after(s *State, ev Event) advisorIndexScope {
	scope.add(s, ev)
	if !scope.resolved || ev.Type == EvRepoRenamed || len(s.Items) != scope.items || len(s.byRef) != scope.refs {
		scope.everyWorkstream = true
	}
	return scope
}

func (scope *advisorIndexScope) add(s *State, ev Event) {
	var p struct {
		Workstream string `json:"workstream"`
		FlagID     string `json:"flag_id"`
		SliceID    string `json:"slice_id"`
		ItemID     string `json:"item_id"`
		RunID      string `json:"run_id"`
	}
	if json.Unmarshal(ev.Data, &p) != nil {
		scope.everyWorkstream = true
		return
	}
	use := func(workstream string) {
		if workstream == "" {
			return
		}
		scope.resolved = true
		for _, seen := range scope.workstreams {
			if seen == workstream {
				return
			}
		}
		scope.workstreams = append(scope.workstreams, workstream)
	}
	use(p.Workstream)
	if f := s.Flags[p.FlagID]; f != nil {
		stream, _ := s.waitSubject(f.Subject)
		use(stream)
	}
	if sl := s.Slices[p.SliceID]; sl != nil {
		use(sl.Workstream)
		if it := s.Items[sl.ItemID]; it != nil {
			use(it.Workstream)
		}
	}
	if it := s.Items[p.ItemID]; it != nil {
		use(it.Workstream)
	}
	if run := s.Runs[p.RunID]; run != nil {
		if it := s.Items[run.ItemID]; it != nil {
			use(it.Workstream)
		}
	}
}

// lastSeqLocked is the last recorded event's seq, or 0. The caller holds e.mu.
func (e *Engine) lastSeqLocked() int64 {
	if len(e.events) == 0 {
		return 0
	}
	return e.events[len(e.events)-1].Seq
}
