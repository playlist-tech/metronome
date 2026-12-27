package flow

import (
	"context"
	"slices"
	"strings"
	"unicode"
)

type remoteTaskNudged struct {
	RunID string `json:"run_id"`
}

type remoteTaskNudgeDelivered struct {
	RunID string `json:"run_id"`
}

func (s *State) indexRemoteTask(task, runID string) {
	if s.remoteTaskRuns == nil {
		s.remoteTaskRuns = map[string][]string{}
	}
	if !slices.Contains(s.remoteTaskRuns[task], runID) {
		s.remoteTaskRuns[task] = append(s.remoteTaskRuns[task], runID)
	}
}

func nudgeableStage(stage string) bool {
	return stage == "" || stage == StageExecute || stage == StagePlan || stage == StageRefine || stage == StageRelease
}

func (s *State) nudgeTargets(task string) []string {
	if task == "" || len(task) > 256 || strings.ContainsFunc(task, unicode.IsControl) {
		return nil
	}
	var targets []string
	for _, id := range s.remoteTaskRuns[task] {
		run := s.Runs[id]
		if run != nil && !run.Closed && run.RemoteTask == task && run.Dispatcher != nil && nudgeableStage(run.Stage) && !run.RemoteNudged {
			targets = append(targets, id)
		}
	}
	return targets
}

func (e *Engine) NudgeRemoteTask(ctx context.Context, task string) (Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	targets := e.state.nudgeTargets(task)
	if len(targets) == 0 {
		return Result{Events: []Event{}}, nil
	}
	d := e.newDecider(e.clock(), SystemActor, "")
	for _, id := range targets {
		d.emit(EvRemoteTaskNudged, remoteTaskNudged{RunID: id})
	}
	return e.commit(ctx, d)
}

type RemoteNudge struct {
	Nudged bool `json:"nudged"`
}

// TakeRemoteNudge reports whether the open remote run the dispatcher and actor hold has an outstanding
// nudge. With take set it also delivers it under the same lock, recording remote_task_nudge_delivered so a
// later nudge records a new request. A run the caller does not hold reports no nudge and changes nothing.
func (e *Engine) TakeRemoteNudge(ctx context.Context, ref DispatcherRef, actor, runID string, take bool) (RemoteNudge, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run := e.state.Runs[runID]
	if run == nil || run.Closed || run.RemoteTask == "" || run.Dispatcher == nil || *run.Dispatcher != ref || run.Claimant != actor ||
		!e.state.currentDispatcher(ref) || !run.RemoteNudged {
		return RemoteNudge{}, nil
	}
	if !take {
		return RemoteNudge{Nudged: true}, nil
	}
	d := e.newDecider(e.clock(), SystemActor, "")
	d.emit(EvRemoteTaskNudgeDelivered, remoteTaskNudgeDelivered{RunID: runID})
	if _, err := e.commit(ctx, d); err != nil {
		return RemoteNudge{}, err
	}
	return RemoteNudge{Nudged: true}, nil
}
