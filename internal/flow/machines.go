package flow

import (
	"context"
	"encoding/json"
	"slices"
)

const (
	EvMachineRevoked  = "machine_revoked"
	EvMachineRestored = "machine_restored"

	GrantPushFindings = "push_findings"
	GrantNudgeRuns    = "nudge_runs"
)

var MachineStages = []string{StageRefine, StagePlan, StageExecute, StageRelease, StageDeploy}

var MachineGrants = []string{GrantPushFindings, GrantNudgeRuns}

type MachineScope struct {
	Workstreams []string
	Stages      []string
	Grants      map[string][]string
}

type machineChange struct {
	Machine string `json:"machine"`
}

func WithMachineAuth(ctx context.Context, issuer, subject, machine string) context.Context {
	return context.WithValue(ctx, authContextKey{}, &EventAuth{Issuer: issuer, Subject: subject, Machine: machine})
}

func machineFrom(ctx context.Context) string {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return ""
	}
	if auth := AuthFrom(ctx); auth != nil {
		return auth.Machine
	}
	return ""
}

type claimStageKey struct{}

func withClaimStage(ctx context.Context, stage string) context.Context {
	return context.WithValue(ctx, claimStageKey{}, stage)
}

func (s *State) applyMachine(e Event) error {
	var p machineChange
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	if s.RevokedMachines == nil {
		s.RevokedMachines = map[string]bool{}
	}
	if e.Type == EvMachineRevoked {
		s.RevokedMachines[p.Machine] = true
	} else {
		delete(s.RevokedMachines, p.Machine)
	}
	return nil
}

func machineActive(st *State, cfg Config, name string) bool {
	_, configured := cfg.Machines[name]
	return name != "" && configured && !st.RevokedMachines[name]
}

func (e *Engine) MachineActive(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return machineActive(e.state, e.cfg, name)
}

func runWorkstream(st *State, r *Run) string {
	workstream := ""
	if it := st.Items[r.ItemID]; it != nil {
		workstream = it.Workstream
	}
	if sl := st.Slices[r.SliceID]; sl != nil {
		workstream = sl.Workstream
	}
	return workstream
}

func claimedByMachine(r *Run, name string) bool {
	return r != nil && r.Claimant == name && r.ClaimAuth != nil && r.ClaimAuth.Machine == name
}

func (e *Engine) checkMachine(ctx context.Context, st *State, name, kind string, subject Subject, workstream string) error {
	if !machineActive(st, e.cfg, name) {
		return fail(CodeForbidden, "machine identity %s is revoked or no longer configured", name)
	}
	scope := e.cfg.Machines[name]
	switch kind {
	case "claim":
		stage, _ := ctx.Value(claimStageKey{}).(string)
		if stage == "" {
			return fail(CodeForbidden, "a machine identity can only claim work")
		}
		if !slices.Contains(scope.Stages, stage) {
			return fail(CodeForbidden, "machine identity %s may not claim %s work", name, stage)
		}
		if workstream != "" && !slices.Contains(scope.Workstreams, workstream) {
			return fail(CodeForbidden, "machine identity %s may not claim work in workstream %s", name, workstream)
		}
		return nil
	case "run", "run-propose":
		r := st.Runs[subject.ID]
		if r == nil {
			return errUnknown("run", subject.ID)
		}
		if claimedByMachine(r, name) && slices.Contains(scope.Workstreams, runWorkstream(st, r)) {
			return nil
		}
		return fail(CodeForbidden, "machine identity %s can only report on runs it claimed", name)
	case "manage":
		if push, ok := ctx.Value(pushFindingsKey{}).(pushedFindings); ok && push.workstream == workstream {
			return e.machineGrant(st, name, GrantPushFindings, push.workstream, push.source)
		}
	}
	return fail(CodeForbidden, "a machine identity cannot act here; it can only claim work in its scope and report on its own runs")
}

type pushFindingsKey struct{}

type pushedFindings struct {
	workstream, source string
}

func (e *Engine) RecordPushedFindings(ctx context.Context, actor, requestID, workstream, source string, findings []Finding) (Result, error) {
	ctx = context.WithValue(ctx, pushFindingsKey{}, pushedFindings{workstream: workstream, source: source})
	return e.RecordFindings(ctx, actor, requestID, workstream, source, findings)
}

func (e *Engine) CheckMachineGrant(ctx context.Context, action, workstream, source string) error {
	name := machineFrom(ctx)
	if name == "" {
		return fail(CodeForbidden, "%s requires a machine identity holding that grant", action)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.machineGrant(e.state, name, action, workstream, source)
}

func (e *Engine) machineGrant(st *State, name, action, workstream, source string) error {
	if !machineActive(st, e.cfg, name) {
		return fail(CodeForbidden, "machine identity %s is revoked or no longer configured", name)
	}
	scope := e.cfg.Machines[name]
	sources, granted := scope.Grants[action]
	if !granted || !slices.Contains(MachineGrants, action) {
		return fail(CodeForbidden, "machine identity %s does not hold the %s grant", name, action)
	}
	if !slices.Contains(scope.Workstreams, workstream) {
		return fail(CodeForbidden, "machine identity %s has no grants in workstream %s", name, workstream)
	}
	if action == GrantPushFindings && !slices.Contains(sources, source) {
		return fail(CodeForbidden, "machine identity %s may not push findings into source %s", name, source)
	}
	return nil
}

func (e *Engine) RevokeMachine(ctx context.Context, actor, requestID, name string) (Result, error) {
	return e.changeMachine(ctx, actor, requestID, name, true)
}

func (e *Engine) RestoreMachine(ctx context.Context, actor, requestID, name string) (Result, error) {
	return e.changeMachine(ctx, actor, requestID, name, false)
}

func (e *Engine) changeMachine(ctx context.Context, actor, requestID, name string, revoke bool) (Result, error) {
	ctx = withPermission(ctx, func(st *State, actor string) error {
		if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
			return fail(CodeForbidden, "a run token cannot revoke or restore a machine identity")
		}
		if machineFrom(ctx) != "" {
			return fail(CodeForbidden, "a machine identity cannot revoke or restore a machine identity")
		}
		if e.cfg.SignIn && !e.cfg.isOperator(actor) {
			return fail(CodeForbidden, "revoking or restoring a machine identity requires an instance operator")
		}
		return nil
	})
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		if _, configured := d.cfg.Machines[name]; !configured {
			return errUnknown("machine identity", name)
		}
		if revoke && !d.s.RevokedMachines[name] {
			d.emit(EvMachineRevoked, machineChange{Machine: name})
		}
		if !revoke && d.s.RevokedMachines[name] {
			d.emit(EvMachineRestored, machineChange{Machine: name})
		}
		return nil
	})
}
