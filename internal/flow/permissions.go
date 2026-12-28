package flow

import (
	"context"
	"slices"
)

type localLoopKey struct{}

func WithLocalLoop(ctx context.Context) context.Context {
	return context.WithValue(ctx, localLoopKey{}, true)
}
func isLocalLoop(ctx context.Context) bool { return ctx.Value(localLoopKey{}) == true }

func (e *Engine) canManage(ws *Workstream, actor string) bool {
	return ws != nil && (slices.Contains(ws.Owners, actor) || e.cfg.isOperator(actor))
}
func canContribute(st *State, cfg Config, ws *Workstream, actor string) bool {
	return cfg.isOperator(actor) || (ws != nil && (slices.Contains(ws.Owners, actor) || st.IsActiveCollaborator(cfg, ws.Name, actor)))
}
func hasAnyWorkstreamRole(st *State, cfg Config, actor string) bool {
	if cfg.isOperator(actor) {
		return true
	}
	for _, ws := range st.Workstreams {
		if !ws.Archived && canContribute(st, cfg, ws, actor) {
			return true
		}
	}
	return false
}
func canActAsItemOwner(st *State, cfg Config, it *Item, actor string) bool {
	return it != nil && actor != "" && actor == it.Owner && (!cfg.SignIn || canContribute(st, cfg, st.Workstreams[it.Workstream], actor))
}
func recordedDistinctApprover(it *Item, actor string) bool {
	return it != nil && actor != "" && actor != it.Owner && it.Approver == actor
}
func canChooseReleaseFailure(st *State, cfg Config, it *Item, actor string) bool {
	if it == nil {
		return false
	}
	if cfg.isOperator(actor) || canActAsItemOwner(st, cfg, it, actor) || recordedDistinctApprover(it, actor) {
		return true
	}
	f := st.Flags[it.ReleaseFailure]
	return f != nil && actor != "" && actor == f.Owner && (!cfg.SignIn || canActAsItemOwner(st, cfg, it, actor))
}
func canChooseDeployFailure(st *State, cfg Config, it *Item, actor string) bool {
	if it == nil {
		return false
	}
	if cfg.isOperator(actor) || canActAsItemOwner(st, cfg, it, actor) || recordedDistinctApprover(it, actor) {
		return true
	}
	var f *Flag
	if it.Deploy != nil {
		f = st.Flags[it.Deploy.Failure]
	}
	return f != nil && actor != "" && actor == f.Owner && (!cfg.SignIn || canActAsItemOwner(st, cfg, it, actor))
}
func distinctApprover(it *Item, actor string) bool {
	approver := it.Approver
	if it.AmendPending() {
		approver = it.Amend.Approver
	}
	return actor != "" && actor != it.Owner && actor == approver
}
func canApprovePlan(st *State, cfg Config, it *Item, actor string) bool {
	return it != nil && (canActAsItemOwner(st, cfg, it, actor) || distinctApprover(it, actor))
}
func isPlanProposer(it *Item, actor string) bool {
	return it != nil && actor != "" &&
		((it.ProposalSource == proposalHand && actor == it.HandProposer) ||
			(it.ProposalSource == proposalClaimant && actor == it.ProposedBy))
}
func canDeclinePlan(st *State, cfg Config, it *Item, actor string) bool {
	return canApprovePlan(st, cfg, it, actor) || isPlanProposer(it, actor)
}
func canSendBackPlan(st *State, cfg Config, it *Item, actor string) bool {
	return canDeclinePlan(st, cfg, it, actor)
}
func canAnswerAsk(st *State, cfg Config, f *Flag, actor string) bool {
	if f == nil {
		return false
	}
	if f.UnconfirmedRemote != nil {
		return st.checkRemoteHoldResolver(cfg, f, actor) == nil
	}
	ws, _ := st.waitSubject(f.Subject)
	return actor != "" && (f.Owner == actor || canContribute(st, cfg, st.Workstreams[ws], actor))
}
func canActOnRun(ctx context.Context, st *State, cfg Config, r *Run, actor string) bool {
	if r == nil {
		return false
	}
	grant, scoped := ctx.Value(runGrantKey{}).(RunGrant)
	if scoped && grant.RunID != r.ID {
		return false
	}
	if scoped && grant.Auth.Machine != "" {
		return machineActive(st, cfg, grant.Auth.Machine) && claimedByMachine(r, grant.Auth.Machine) &&
			slices.Contains(cfg.Machines[grant.Auth.Machine].Workstreams, runWorkstream(st, r))
	}
	if r.Dispatcher != nil && (scoped || isLocalLoop(ctx)) {
		return true
	}
	ws := st.Workstreams[runWorkstream(st, r)]
	return canContribute(st, cfg, ws, actor) && (scoped || actor == r.Claimant || cfg.isOperator(actor) || (ws != nil && slices.Contains(ws.Owners, actor)))
}

type permissionKey struct{}
type permissionCheck func(*State, string) error

func withPermission(ctx context.Context, check permissionCheck) context.Context {
	prior, _ := ctx.Value(permissionKey{}).(permissionCheck)
	return context.WithValue(ctx, permissionKey{}, permissionCheck(func(st *State, actor string) error {
		if prior != nil {
			if err := prior(st, actor); err != nil {
				return err
			}
		}
		return check(st, actor)
	}))
}
func (e *Engine) checkPermission(ctx context.Context, actor string) error {
	if check, ok := ctx.Value(permissionKey{}).(permissionCheck); ok {
		return check(e.state, actor)
	}
	return nil
}
func (e *Engine) requirePermission(ctx context.Context, kind string, subject Subject, workstream string) context.Context {
	return withPermission(ctx, func(st *State, actor string) error {
		grant, scoped := ctx.Value(runGrantKey{}).(RunGrant)
		if scoped {
			actor = grant.Actor
		}
		if scoped && kind != "run" && kind != "run-propose" {
			return fail(CodeForbidden, "a run token cannot act here; requires a workstream role")
		}
		if scoped && grant.Auth.Machine != "" && !machineActive(st, e.cfg, grant.Auth.Machine) {
			return fail(CodeForbidden, "machine identity %s is revoked or no longer configured", grant.Auth.Machine)
		}
		var it *Item
		switch subject.Kind {
		case SubjectItem:
			it = st.Items[subject.ID]
			if it != nil {
				workstream = it.Workstream
			}
		case SubjectSlice:
			if sl := st.Slices[subject.ID]; sl != nil {
				workstream = sl.Workstream
				it = st.Items[sl.ItemID]
			}
		}
		if machine := machineFrom(ctx); machine != "" {
			return e.checkMachine(ctx, st, machine, kind, subject, workstream)
		}
		if !e.cfg.SignIn {
			return nil
		}
		if kind == "manage" && workstream == "" {
			workstream = DefaultWorkstream
		}
		ws := st.Workstreams[workstream]
		switch kind {
		case "github":
			if e.cfg.isOperator(actor) || isLocalLoop(ctx) {
				return nil
			}
			return fail(CodeForbidden, "GitHub writes require an instance operator or local loop")
		case "manage":
			if e.canManage(ws, actor) || isLocalLoop(ctx) {
				return nil
			}
			return fail(CodeForbidden, "workstream writes require a workstream owner or operator")
		case "run", "run-propose":
			r := st.Runs[subject.ID]
			if r == nil {
				return errUnknown("run", subject.ID)
			}
			if canActOnRun(ctx, st, e.cfg, r, actor) && (kind != "run-propose" || scoped || actor == r.Claimant) {
				return nil
			}
			return fail(CodeForbidden, "run callbacks require a contributor claimant or workstream owner/operator")
		case "approve", "send-back", "item-owner", "release-done", "release-choice", "deploy-choice", "set-owner", "evidence", "flag-rolled-out", "outcome-link":
			allowed := canActAsItemOwner(st, e.cfg, it, actor)
			if kind == "approve" {
				allowed = canApprovePlan(st, e.cfg, it, actor)
			}
			if kind == "send-back" {
				allowed = canSendBackPlan(st, e.cfg, it, actor)
			}
			if kind == "release-done" || kind == "evidence" {
				allowed = allowed || recordedDistinctApprover(it, actor) || e.cfg.isOperator(actor)
			}
			if kind == "flag-rolled-out" || kind == "outcome-link" {
				allowed = allowed || e.cfg.isOperator(actor)
			}
			if kind == "release-choice" {
				allowed = canChooseReleaseFailure(st, e.cfg, it, actor)
			}
			if kind == "deploy-choice" {
				allowed = canChooseDeployFailure(st, e.cfg, it, actor)
			}
			if kind == "set-owner" {
				allowed = allowed || e.cfg.isOperator(actor) || (it != nil && !canContribute(st, e.cfg, ws, it.Owner) && e.canManage(ws, actor))
			}
			if allowed {
				return nil
			}
			if kind == "release-choice" {
				return fail(CodeForbidden, "failed-release choices require an item owner with an active workstream role, a distinct recorded approver or an instance operator")
			}
			if kind == "outcome-link" {
				return fail(CodeForbidden, "outcome links require an item owner with an active workstream role or an instance operator")
			}
			if kind == "deploy-choice" {
				return fail(CodeForbidden, "failed-deploy choices require an item owner with an active workstream role, a distinct recorded approver or an instance operator")
			}
			return fail(CodeForbidden, "requires an item owner with an active workstream role or a distinct named plan approver")
		case "answer":
			f := st.Flags[subject.ID]
			if f == nil {
				return errUnknown("flag", subject.ID)
			}
			return st.checkAnswerer(e.cfg, f, actor)
		default:
			if ((kind == "claim" || kind == "adopt") && isLocalLoop(ctx)) || canContribute(st, e.cfg, ws, actor) {
				return nil
			}
			if subject.ID == "" && workstream == "" && hasAnyWorkstreamRole(st, e.cfg, actor) {
				return nil
			}
			return fail(CodeForbidden, "requires a workstream collaborator, owner or operator")
		}
	})
}

func (e *Engine) CheckGitHubWrite(ctx context.Context, actor string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.checkPermission(e.requirePermission(ctx, "github", Subject{}, ""), actor)
}
func (e *Engine) TickRequestAs(ctx context.Context, actor, requestID string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped || (e.cfg.SignIn && !e.cfg.isOperator(actor)) {
		return Result{}, fail(CodeForbidden, "tick requires an instance operator")
	}
	return e.TickRequest(ctx, requestID)
}

func (d *decider) mayContribute(ctx context.Context, workstream string) bool {
	if machine := machineFrom(ctx); machine != "" {
		return machineActive(d.s, d.cfg, machine) && slices.Contains(d.cfg.Machines[machine].Workstreams, workstream)
	}
	return !d.cfg.SignIn || isLocalLoop(ctx) || canContribute(d.s, d.cfg, d.s.Workstreams[workstream], d.actor)
}

func (e *Engine) CheckRunWrite(ctx context.Context, actor, runID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.checkPermission(e.requirePermission(ctx, "run", Subject{ID: runID}, ""), actor)
}

func (e *Engine) checkHandoffReplayPermission(ctx context.Context, actor, requestID string) error {
	if !e.cfg.SignIn {
		return nil
	}
	op, _ := ctx.Value(handoffOpKey{}).(string)
	start, ok := e.requestStart(requestID)
	if op == "" || !ok || op != handoffOp(e.events[start]) || e.events[start].Actor != actor {
		return nil
	}
	var prior []Event
	for i := start; i < len(e.events) && e.events[i].ID == eventID(requestID, i-start); i++ {
		prior = append(prior, e.events[i])
	}
	items, _ := handoffIDs(prior)
	for _, id := range items {
		if it := e.state.Items[id]; it != nil && !canContribute(e.state, e.cfg, e.state.Workstreams[it.Workstream], actor) {
			return fail(CodeForbidden, "handoff replay requires a workstream collaborator, owner or operator")
		}
	}
	return nil
}

func (e *Engine) HasAnyRole(actor string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return hasAnyWorkstreamRole(e.state, e.cfg, actor)
}

func (e *Engine) RoleHolders() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	actors := make(map[string]bool)
	for _, actor := range e.cfg.Operators {
		actors[actor] = true
	}
	for _, ws := range e.state.Workstreams {
		if ws.Archived {
			continue
		}
		for _, actor := range ws.Owners {
			actors[actor] = true
		}
		for _, actor := range e.state.ActiveCollaborators(e.cfg, ws.Name) {
			actors[actor] = true
		}
	}
	return actors
}

func (s *State) inItemRelease(it *Item) bool {
	if it.Status == ItemReleasing {
		return true
	}
	flag := s.Flags[it.ReleaseSignoff]
	return flag != nil && !flag.Closed
}

func (s *State) checkReleaseDoneByHand(cfg Config, it *Item, actor string) error {
	if cfg.isOperator(actor) {
		return nil
	}
	if flag := s.Flags[it.ReleaseSignoff]; flag != nil && !flag.Closed {
		if flag.Owner != "" && actor == flag.Owner && (!cfg.SignIn || canActAsItemOwner(s, cfg, it, actor)) {
			return nil
		}
		return fail(CodeForbidden, "only the release sign-off owner or an instance operator can finish release of %s by hand", it.ID)
	}
	if canActAsItemOwner(s, cfg, it, actor) || recordedDistinctApprover(it, actor) {
		return nil
	}
	return fail(CodeForbidden, "only the item owner, named approver or an instance operator can finish release of %s by hand", it.ID)
}
