package flow

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	EvRunnerCheckedIn = "runner_checked_in"

	CheckInRefresh  = 5 * time.Minute
	RunnerAwayAfter = 15 * time.Minute
)

type CheckInRequest struct {
	Runner     string `json:"runner_id"`
	Workstream string `json:"workstream,omitempty"`
	Stage      string `json:"stage"`
}

type runnerCheckedIn struct {
	Runner     string `json:"runner"`
	Workstream string `json:"workstream,omitempty"`
	Stage      string `json:"stage"`
}

type RunnerCheckIn struct {
	Workstream  string    `json:"workstream,omitempty"`
	Stage       string    `json:"stage"`
	Runner      string    `json:"runner"`
	Owner       string    `json:"owner"`
	LastCheckIn time.Time `json:"last_check_in"`
}

type StageDispatcher struct {
	Name        string `json:"name"`
	Runner      string `json:"runner"`
	Concurrency int    `json:"concurrency"`
	OpenRuns    int    `json:"open_runs"`
	Free        int    `json:"free"`
	Paused      bool   `json:"paused,omitempty"`
}

type StageRunners struct {
	Workstream  string            `json:"workstream"`
	Stage       string            `json:"stage"`
	Dispatchers []StageDispatcher `json:"dispatchers"`
	CheckIns    []RunnerCheckIn   `json:"check_ins"`
}

type checkInKey struct{ workstream, stage, runner, owner string }

func (s *State) applyRunnerCheckIn(e Event) error {
	var p runnerCheckedIn
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	if s.checkIns == nil {
		s.checkIns = map[checkInKey]*RunnerCheckIn{}
	}
	s.checkIns[checkInKey{p.Workstream, p.Stage, p.Runner, e.Actor}] = &RunnerCheckIn{Workstream: p.Workstream, Stage: p.Stage, Runner: p.Runner, Owner: e.Actor, LastCheckIn: e.At}
	return nil
}

func (s *State) runnerCheckedIn(runner string) bool {
	for key := range s.checkIns {
		if key.runner == runner {
			return true
		}
	}
	return false
}

func (s *State) dispatcherRunner(runner string) bool {
	for _, ws := range s.Workstreams {
		for _, dispatcher := range ws.Dispatchers {
			if dispatcher.Runner == runner {
				return true
			}
		}
	}
	return false
}

func (e *Engine) neverCheckedIn(s *State, runner string) bool {
	return !s.runnerCheckedIn(runner) && !s.dispatcherRunner(runner) && !e.cfg.DispatcherRunners[runner]
}

func neverCheckedInNote(runner string) string {
	return "warning: runner " + runner + " has never checked in; the item waits until a runner with that name asks for work"
}

func checkInStage(stage string) bool {
	return stage == StageRefine || stage == StagePlan || stage == StageExecute || stage == StageRelease || stage == StageDeploy
}

func (e *Engine) CheckIn(ctx context.Context, actor, requestID string, req CheckInRequest) (Result, error) {
	if DispatcherFrom(ctx) != nil || isLocalLoop(ctx) {
		return Result{Events: []Event{}}, nil
	}
	if machineFrom(ctx) != "" && req.Workstream == "" {
		ctx = withPermission(ctx, func(*State, string) error {
			return fail(CodeForbidden, "a machine identity must check in to one of its workstreams")
		})
	}
	ctx = e.requirePermission(withClaimStage(ctx, req.Stage), "claim", Subject{}, req.Workstream)
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		if req.Runner == "" || !ValidIdentity(req.Runner) {
			return fail(CodeInvalid, "runner must be UTF-8, at most 256 bytes, without controls or surrounding whitespace")
		}
		if !checkInStage(req.Stage) {
			return fail(CodeInvalid, "stage must be refine, plan, execute, release or deploy")
		}
		if d.actor == "" || !ValidIdentity(d.actor) {
			return fail(CodeInvalid, "a check-in needs a signed-in person or actor")
		}
		if req.Workstream != "" {
			ws := d.s.Workstreams[req.Workstream]
			if ws == nil {
				return errUnknown("workstream", req.Workstream)
			}
			if err := archivedConflict(ws); err != nil {
				return err
			}
		}
		if last := d.s.checkIns[checkInKey{req.Workstream, req.Stage, req.Runner, d.actor}]; last != nil && d.now.Sub(last.LastCheckIn) < CheckInRefresh {
			return nil
		}
		d.emit(EvRunnerCheckedIn, runnerCheckedIn(req))
		return nil
	})
}

func (e *Engine) StageRunners(workstream, stage string) (StageRunners, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ws := e.state.Workstreams[workstream]
	if ws == nil {
		return StageRunners{}, errUnknown("workstream", workstream)
	}
	if !checkInStage(stage) {
		return StageRunners{}, fail(CodeInvalid, "stage must be refine, plan, execute, release or deploy")
	}
	out := StageRunners{Workstream: workstream, Stage: stage, Dispatchers: []StageDispatcher{}, CheckIns: []RunnerCheckIn{}}
	now := e.clock()
	for _, name := range slices.Sorted(maps.Keys(ws.Dispatchers)) {
		spec := ws.Dispatchers[name]
		if spec.Stage != stage {
			continue
		}
		entry := StageDispatcher{Name: name, Runner: spec.Runner, Concurrency: spec.Concurrency, Paused: ws.Paused[name]}
		for _, run := range e.state.Runs {
			if ref := run.Dispatcher; ref != nil && ref.Workstream == workstream && ref.Name == name && !run.Closed && now.Before(run.LeaseUntil) {
				entry.OpenRuns++
			}
		}
		if !entry.Paused {
			entry.Free = max(0, entry.Concurrency-entry.OpenRuns)
		}
		out.Dispatchers = append(out.Dispatchers, entry)
	}
	for _, checkIn := range e.state.checkIns {
		if checkIn.Stage == stage && (checkIn.Workstream == workstream || checkIn.Workstream == "") {
			out.CheckIns = append(out.CheckIns, *checkIn)
		}
	}
	slices.SortFunc(out.CheckIns, func(a, b RunnerCheckIn) int {
		if c := b.LastCheckIn.Compare(a.LastCheckIn); c != 0 {
			return c
		}
		if c := strings.Compare(a.Runner, b.Runner); c != 0 {
			return c
		}
		if c := strings.Compare(a.Owner, b.Owner); c != 0 {
			return c
		}
		return strings.Compare(a.Workstream, b.Workstream)
	})
	return out, nil
}
