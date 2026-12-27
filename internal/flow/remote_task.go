package flow

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
)

type DispatcherRef struct {
	Workstream string `json:"workstream"`
	Name       string `json:"name"`
	Origin     string `json:"origin"`
	Revision   int64  `json:"revision"`
}

type dispatcherKey struct{}

func WithDispatcher(ctx context.Context, ref DispatcherRef) context.Context {
	return context.WithValue(ctx, dispatcherKey{}, ref)
}

func DispatcherFrom(ctx context.Context) *DispatcherRef {
	if ref, ok := ctx.Value(dispatcherKey{}).(DispatcherRef); ok {
		return &ref
	}
	return nil
}

type remoteTaskRecorded struct {
	RunID  string   `json:"run_id"`
	Task   string   `json:"task"`
	Status []string `json:"status"`
}

type RecoverableRun struct {
	DispatchTokensTracked     bool                       `json:"dispatch_tokens_tracked,omitempty"`
	DispatchTokenFingerprints []DispatchTokenFingerprint `json:"dispatch_token_fingerprints,omitempty"`
	RunID                     string                     `json:"run_id"`
	SliceID                   string                     `json:"slice_id"`
	Stage                     string                     `json:"stage,omitempty"`
	Task                      string                     `json:"task"`
	Status                    []string                   `json:"status"`
	LeaseUntil                time.Time                  `json:"lease_until"`
	Nudged                    bool                       `json:"nudged,omitempty"`
}

func ValidRemoteTask(task string, status []string) bool {
	return task != "" && len(task) <= 256 && !strings.ContainsFunc(task, unicode.IsControl) && len(status) != 0 && !slices.Contains(status, "")
}

func (e *Engine) RecordRemoteTask(ctx context.Context, actor, requestID, runID, task string, status []string) (Result, error) {
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		run := d.s.Runs[runID]
		if run == nil || run.Closed || (run.Stage != "" && !isItemRunStage(run.Stage)) || run.Claimant != actor || run.RemoteTask != "" || !d.now.Before(run.LeaseUntil) {
			return fail(CodeConflict, "run cannot record a remote task")
		}
		ref := DispatcherFrom(ctx)
		if ref == nil || run.Dispatcher == nil || *ref != *run.Dispatcher || !d.s.currentDispatcher(*ref) {
			return fail(CodeConflict, "dispatcher definition is no longer current")
		}
		if !ValidRemoteTask(task, status) || HoldsRunToken(task) || slices.ContainsFunc(status, HoldsRunToken) {
			return fail(CodeInvalid, "invalid remote task or status command")
		}
		d.emit(EvRemoteTaskRecorded, remoteTaskRecorded{RunID: runID, Task: task, Status: status})
		return nil
	})
}

func (s *State) currentDispatcher(ref DispatcherRef) bool {
	switch ref.Origin {
	case "config":
		return ref.Revision == 0
	case "stored":
		ws := s.Workstreams[ref.Workstream]
		return ws != nil && ws.Dispatchers[ref.Name] != nil && ws.Dispatchers[ref.Name].Revision == ref.Revision
	default:
		return false
	}
}

// RecoverableRuns lists the runs a dispatcher can resume without changing any state; Nudged reports a
// pending nudge but does not deliver it. Use TakeRecoverableRuns to also deliver it.
func (e *Engine) RecoverableRuns(ref DispatcherRef, actor, stage string, now time.Time) []RecoverableRun {
	out := []RecoverableRun{}
	e.View(func(s *State) {
		out = s.recoverableRuns(ref, actor, stage, now)
	})
	return out
}

// TakeRecoverableRuns lists the same runs as RecoverableRuns and, under the same lock, delivers every
// pending nudge it reports: it records remote_task_nudge_delivered for each run listed with Nudged set,
// which clears the run's pending request. A nudge arriving after that read records a new request.
//
// Delivery is best-effort. The listing is what lets a dispatcher adopt its open runs, so it is returned
// whether or not the delivery commit succeeds; a failed commit leaves the pending request set and the
// next read delivers it again. The error result is always nil and is kept for the caller's signature.
func (e *Engine) TakeRecoverableRuns(ctx context.Context, ref DispatcherRef, actor, stage string, now time.Time) ([]RecoverableRun, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.state.recoverableRuns(ref, actor, stage, now)
	d := e.newDecider(e.clock(), SystemActor, "")
	for _, run := range out {
		if run.Nudged {
			d.emit(EvRemoteTaskNudgeDelivered, remoteTaskNudgeDelivered{RunID: run.RunID})
		}
	}
	if len(d.events) == 0 {
		return out, nil
	}
	// Best-effort: a failed delivery only leaves the pending request set for the next read to retry, and
	// must not hide runs the dispatcher needs to adopt.
	_, _ = e.commit(ctx, d)
	return out, nil
}

func (s *State) recoverableRuns(ref DispatcherRef, actor, stage string, now time.Time) []RecoverableRun {
	out := []RecoverableRun{}
	if !s.currentDispatcher(ref) {
		return out
	}
	for _, run := range sortedRuns(s) {
		runStage := run.Stage
		if runStage == "" {
			runStage = "execute"
		}
		if !run.Closed && runStage == stage && run.RemoteTask != "" && run.Dispatcher != nil && *run.Dispatcher == ref && run.Claimant == actor && now.Before(run.LeaseUntil) {
			out = append(out, RecoverableRun{RunID: run.ID, SliceID: run.SliceID, Stage: run.Stage, Task: run.RemoteTask, Status: slices.Clone(run.RemoteStatus), LeaseUntil: run.LeaseUntil, Nudged: run.RemoteNudged, DispatchTokensTracked: run.DispatchTokensTracked, DispatchTokenFingerprints: slices.Clone(run.DispatchTokenFingerprints)})
		}
	}
	return out
}

func (run *Run) remoteTaskNote(reason string) string {
	if run.RemoteTask == "" {
		return ""
	}
	return reason + "; remote task " + run.RemoteTask + " may still be running on the platform"
}

func (d *decider) releaseDispatcherRuns(ws, name string, revision int64, reason string) {
	ref := DispatcherRef{Workstream: ws, Name: name, Origin: "stored", Revision: revision}
	for _, run := range sortedRuns(d.s) {
		if !run.Closed && run.RemoteTask != "" && run.Dispatcher != nil && *run.Dispatcher == ref {
			d.releaseRun(run, "", "", "", run.remoteTaskNote(reason))
		}
	}
}

func confirmedDispatcherTermination(ctx context.Context, run *Run, requested, allowRunGrant bool) bool {
	if !requested {
		return false
	}
	ref := DispatcherFrom(ctx)
	if ref == nil || run.Dispatcher == nil || *ref != *run.Dispatcher {
		return false
	}
	if grant, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped && (!allowRunGrant || grant.RunID != run.ID) {
		return false
	}
	return true
}

func (s *State) remoteTaskOf(runID string) string {
	if r := s.Runs[runID]; r != nil && r.Closed {
		return r.RemoteTask
	}
	return ""
}
