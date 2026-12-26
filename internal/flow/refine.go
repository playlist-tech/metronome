package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	EvRefineStarted              = "refine_started"
	EvRefineClaimed              = "refine_claimed"
	EvRefineDecided              = "refine_decided"
	EvRefineAccepted             = "refine_accepted"
	EvRefineSentBack             = "refine_sent_back"
	EvWorkstreamRefineConfirmSet = "workstream_refine_confirm_set"

	RefineGo     = "go"
	RefineNoGo   = "no_go"
	RefineNotYet = "not_yet"

	RefineAgreed              = "Agreed"
	RefineAutoAccepted        = "auto"
	DefaultRefineConfirmAbove = 1
	PlanAfterRefine           = "refined"
	maxRefineCriteria         = 50
)

type RefineDecision struct {
	Outcome  string   `json:"outcome"`
	Reason   string   `json:"reason,omitempty"`
	Criteria []string `json:"criteria,omitempty"`
	Owner    string   `json:"owner,omitempty"`
	Tier     *int     `json:"tier,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
}

type Refinement struct {
	RefineDecision
	RunID      string    `json:"run_id,omitempty"`
	DecidedBy  string    `json:"decided_by"`
	DecidedAt  time.Time `json:"decided_at"`
	Ask        string    `json:"ask,omitempty"`
	AcceptedBy string    `json:"accepted_by,omitempty"`
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
}

func (r *Refinement) Pending() bool { return r != nil && r.AcceptedBy == "" }

type RefineClaimRequest struct {
	Runner     string `json:"runner_id"`
	Workstream string `json:"workstream,omitempty"`
	Item       string `json:"item_id,omitempty"`
	Assigned   bool   `json:"assigned,omitempty"`
}

type RefineClaim = ItemClaim

func RefineClaimFrom(r Result) (RefineClaim, bool) {
	return itemClaimFrom(r, EvRefineClaimed, StageRefine)
}

type refineStarted struct {
	ItemID     string `json:"item_id"`
	Workstream string `json:"workstream"`
}

type refineDecided struct {
	RunID    string         `json:"run_id"`
	ItemID   string         `json:"item_id"`
	FlagID   string         `json:"flag_id,omitempty"`
	Decision RefineDecision `json:"decision"`
}

type refineAccepted struct {
	ItemID  string `json:"item_id"`
	By      string `json:"by"`
	Outcome string `json:"outcome"`
}

type refineSentBack struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason"`
}

type RefineSendBack struct {
	Reason   string         `json:"reason"`
	By       string         `json:"by"`
	At       time.Time      `json:"at"`
	Decision RefineDecision `json:"decision"`
}

type RefineHistory struct {
	PreviousRun        string          `json:"previous_run,omitempty"`
	PreviousRemoteTask string          `json:"previous_remote_task,omitempty"`
	GiveUpReason       string          `json:"give_up_reason,omitempty"`
	ActNext            string          `json:"act_next,omitempty"`
	SentBack           *RefineSendBack `json:"sent_back,omitempty"`
	Asks               []HistoryAsk    `json:"asks"`
}

func (s *State) RefineHistoryOf(runID string) (RefineHistory, bool) {
	if run := s.Runs[runID]; run != nil && run.Stage == StageRefine {
		return run.RefineHistory, true
	}
	return RefineHistory{}, false
}

func (s *State) refineHistory(it *Item) RefineHistory {
	h := RefineHistory{PreviousRun: it.lastRefineRunID, Asks: s.answeredItemAsks(it.ID)}
	h.GiveUpReason, h.ActNext = s.giveUpOf(it.lastRefineRunID)
	h.PreviousRemoteTask = s.remoteTaskOf(it.lastRefineRunID)
	if it.refineSentBack != nil {
		sentBack := *it.refineSentBack
		sentBack.Decision.Criteria = slices.Clone(sentBack.Decision.Criteria)
		sentBack.Decision.Evidence = slices.Clone(sentBack.Decision.Evidence)
		h.SentBack = &sentBack
	}
	return h
}

type refineConfirmSet struct {
	Workstream   string `json:"workstream"`
	ConfirmAbove int    `json:"confirm_above"`
}

func isItemRunStage(stage string) bool {
	return stage == StagePlan || stage == StageRelease || stage == StageRefine || stage == StageDeploy
}

func (ws Workstream) RefineConfirmAboveTier() int {
	if ws.RefineConfirmAbove == nil {
		return DefaultRefineConfirmAbove
	}
	return *ws.RefineConfirmAbove
}

func (e *Engine) SetRefineConfirmAbove(ctx context.Context, actor, requestID, workstream string, tier int) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if tier < -1 || tier > 3 {
			return fail(CodeInvalid, "refine confirmation tier must be -1 to 3")
		}
		if ws.RefineConfirmAbove == nil || *ws.RefineConfirmAbove != tier {
			d.emit(EvWorkstreamRefineConfirmSet, refineConfirmSet{Workstream: workstream, ConfirmAbove: tier})
		}
		return nil
	})
}

func (d RefineDecision) Normalise() (RefineDecision, error) {
	d.Outcome = strings.TrimSpace(d.Outcome)
	d.Reason = strings.TrimSpace(d.Reason)
	d.Owner = strings.TrimSpace(d.Owner)
	switch d.Outcome {
	case RefineGo, RefineNoGo, RefineNotYet:
	default:
		return d, fail(CodeInvalid, "refine outcome must be go, no_go or not_yet")
	}
	if !singleLineText(d.Reason, maxAdapterTextBytes) || HoldsRunToken(d.Reason) {
		return d, fail(CodeInvalid, "reason must be single-line text of at most %d bytes", maxAdapterTextBytes)
	}
	if err := validateEvidenceLinks(d.Evidence); err != nil {
		return d, err
	}
	if len(d.Criteria) > maxRefineCriteria {
		return d, fail(CodeInvalid, "at most %d criteria are allowed", maxRefineCriteria)
	}
	criteria := make([]string, 0, len(d.Criteria))
	for _, text := range d.Criteria {
		text = strings.TrimSpace(text)
		if text == "" || !validCriteriaText(text) {
			return d, fail(CodeInvalid, "criteria must be nonblank UTF-8 text without credentials or control characters")
		}
		if utf8.RuneCountInString(text) > MaxCriterionRunes {
			return d, fail(CodeInvalid, "each criterion must be at most %d characters", MaxCriterionRunes)
		}
		criteria = append(criteria, text)
	}
	d.Criteria = nil
	if len(criteria) > 0 {
		d.Criteria = criteria
	}
	if d.Owner != "" && (!ValidIdentity(d.Owner) || HoldsRunToken(d.Owner)) {
		return d, fail(CodeInvalid, "owner must be a valid identity")
	}
	if d.Tier != nil {
		if *d.Tier < 0 || *d.Tier > 3 {
			return d, fail(CodeInvalid, "tier must be 0 to 3")
		}
		tier := *d.Tier
		d.Tier = &tier
	}
	switch d.Outcome {
	case RefineGo:
		if len(d.Criteria) == 0 || d.Owner == "" || d.Tier == nil {
			return d, fail(CodeInvalid, "a go decision needs acceptance criteria, an owner and a tier")
		}
	default:
		if d.Reason == "" {
			return d, fail(CodeInvalid, "a %s decision needs a reason", d.Outcome)
		}
	}
	return d, nil
}

func (s *State) refineSkipRule(it *Item) (StageSkipRule, bool) {
	ws := s.Workstreams[it.Workstream]
	if ws == nil {
		return StageSkipRule{}, false
	}
	for _, rule := range ws.StageSkips {
		if rule.Stage == StageRefine && rule.matches(it, it.PredictedTier, !it.TierDefaulted) {
			return rule, true
		}
	}
	return StageSkipRule{}, false
}

// needsRefine reports whether a Ready item must pass Refine before it can be planned.
func (s *State) needsRefine(it *Item) bool {
	if !s.usesStage(it.Workstream, StageRefine) || it.Refined || it.Skipped(StageRefine) {
		return false
	}
	_, skipped := s.refineSkipRule(it)
	return !skipped
}

// refineDeferred reports a Ready item whose accepted not_yet keeps it out of bare starts, claims and the Ready count while its workstream uses Refine.
func (s *State) refineDeferred(it *Item) bool {
	return it.Status == ItemReady && it.Refinement != nil && !it.Refinement.Pending() && it.Refinement.Outcome == RefineNotYet && s.usesStage(it.Workstream, StageRefine)
}

func (it *Item) waitsForPlan() bool {
	return it.Status == ItemRefining && it.Refined
}

func (s *State) refinedItemsByPriority() []*Item {
	var out []*Item
	for _, it := range s.Items {
		if it.waitsForPlan() {
			out = append(out, it)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rank != out[j].Rank {
			return out[i].Rank < out[j].Rank
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (d *decider) refineStartable(it *Item, workstream string) error {
	if workstream != "" && it.Workstream != workstream {
		return fail(CodeConflict, "item %s is in workstream %s, not %s", it.ID, it.Workstream, workstream)
	}
	if !d.s.usesStage(it.Workstream, StageRefine) {
		return fail(CodeConflict, "workstream %s does not use the Refine stage", it.Workstream)
	}
	if it.Status != ItemReady {
		return fail(CodeConflict, "item %s is %s, not ready", it.ID, it.Status)
	}
	if rule, skipped := d.s.refineSkipRule(it); skipped || it.Skipped(StageRefine) || it.Refined {
		reason := "it has been refined"
		if skipped {
			reason = "it skips Refine by the workstream rule: refine when " + rule.String()
		} else if it.Skipped(StageRefine) {
			reason = "it skipped Refine"
		}
		return fail(CodeConflict, "item %s goes straight to planning: %s", it.ID, reason)
	}
	if len(it.PRs) > 0 && !it.hasEarlierWork() {
		return fail(CodeConflict, "item %s names PR %s; github poll adopts it rather than refining it", it.ID, strings.Join(it.PRs, ", "))
	}
	if len(d.s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID})) > 0 {
		return fail(CodeConflict, "item %s waits on an open ask", it.ID)
	}
	if lim := d.s.Workstreams[it.Workstream].Limits().Refine; d.s.StageUsage(it.Workstream).Refine >= lim {
		return fail(CodeNoCapacity, "Refine in workstream %s is at its limit of %d", it.Workstream, lim)
	}
	return nil
}

type RefineStartAssignment struct {
	Runner   string
	Unassign bool
}

func (e *Engine) StartRefineAssigning(ctx context.Context, actor, requestID, workstream, itemID string, assign RefineStartAssignment) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot assign work")
	}
	if itemID == "" {
		return Result{}, fail(CodeInvalid, "choosing who refines needs an item")
	}
	if (assign.Runner == "") == !assign.Unassign {
		return Result{}, fail(CodeInvalid, "give either a runner or unassign")
	}
	eventType := EvItemAssigned
	if assign.Unassign {
		eventType = EvItemUnassigned
	}
	check := e.assignmentCheck(itemID, eventType, assign.Runner)
	check.matchRetry = func(events []Event, actor string) bool {
		return matchesCommandEvent(events, actor, []string{EvRefineStarted}, func(payload refineStarted) bool {
			return payload.ItemID == itemID
		})
	}
	ctx = withPermission(ctx, func(st *State, actor string) error {
		if err := check.precheck(st, actor); CodeOf(err) == CodeForbidden {
			return err
		}
		return nil
	})
	ctx = e.requirePermission(ctx, "claim", Subject{Kind: SubjectItem, ID: itemID}, workstream)
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		if workstream != "" && d.s.Workstreams[workstream] == nil {
			return errUnknown("workstream", workstream)
		}
		it := d.s.Items[itemID]
		if err := d.refineStartable(it, workstream); err != nil {
			return err
		}
		a := it.Assignment
		switch {
		case assign.Unassign && a != nil:
			d.emit(EvItemUnassigned, itemRef{ItemID: itemID})
		case !assign.Unassign && (a == nil || a.Runner != assign.Runner || a.By != d.actor):
			d.emit(EvItemAssigned, itemAssigned{ItemID: itemID, Runner: assign.Runner})
		}
		if !assign.Unassign && e.neverCheckedIn(d.s, assign.Runner) {
			d.note("%s", neverCheckedInNote(assign.Runner))
		}
		d.emit(EvRefineStarted, refineStarted{ItemID: it.ID, Workstream: it.Workstream})
		return nil
	})
}

func (e *Engine) StartRefine(ctx context.Context, actor, requestID, workstream, itemID string) (Result, error) {
	ctx = e.requirePermission(ctx, "claim", Subject{Kind: SubjectItem, ID: itemID}, workstream)
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		if workstream != "" && d.s.Workstreams[workstream] == nil {
			return errUnknown("workstream", workstream)
		}
		if workstream != "" && !d.s.usesStage(workstream, StageRefine) {
			return fail(CodeConflict, "workstream %s does not use the Refine stage", workstream)
		}
		if itemID != "" {
			it := d.s.Items[itemID]
			if it == nil {
				return errUnknown("item", itemID)
			}
			if err := d.refineStartable(it, workstream); err != nil {
				return err
			}
			d.emit(EvRefineStarted, refineStarted{ItemID: it.ID, Workstream: it.Workstream})
			return nil
		}
		var firstErr error
		for _, candidate := range d.s.readyItemsByPriority() {
			if !d.mayContribute(ctx, candidate.Workstream) || (workstream != "" && candidate.Workstream != workstream) || !d.s.needsRefine(candidate) || d.s.refineDeferred(candidate) {
				continue
			}
			if err := d.refineStartable(candidate, workstream); err != nil {
				if firstErr == nil && CodeOf(err) == CodeNoCapacity {
					firstErr = err
				}
				continue
			}
			d.emit(EvRefineStarted, refineStarted{ItemID: candidate.ID, Workstream: candidate.Workstream})
			return nil
		}
		if firstErr != nil {
			return firstErr
		}
		return fail(CodeNoWork, "no ready items need refining")
	})
}

func (e *Engine) ClaimRefine(ctx context.Context, actor, requestID string, req RefineClaimRequest) (Result, error) {
	ctx = e.requirePermission(withClaimStage(ctx, StageRefine), "claim", Subject{Kind: SubjectItem, ID: req.Item}, req.Workstream)
	return e.executeClaim(ctx, actor, requestID, req.Workstream, EvRefineClaimed, func(d *decider) error {
		if req.Runner == "" {
			return fail(CodeInvalid, "runner ID is required")
		}
		if req.Workstream != "" && d.s.Workstreams[req.Workstream] == nil {
			return errUnknown("workstream", req.Workstream)
		}
		if req.Workstream != "" && !d.s.usesStage(req.Workstream, StageRefine) {
			return fail(CodeConflict, "workstream %s does not use the Refine stage", req.Workstream)
		}
		refining := func(it *Item) error {
			if req.Workstream != "" && it.Workstream != req.Workstream {
				return fail(CodeConflict, "item %s is in workstream %s", it.ID, it.Workstream)
			}
			if it.Status != ItemRefining || !it.HoldsRefine {
				return fail(CodeConflict, "item %s is %s", it.ID, it.Status)
			}
			if it.RefineRunID != "" {
				return fail(CodeConflict, "item %s has run %s", it.ID, it.RefineRunID)
			}
			if it.Refinement.Pending() {
				return fail(CodeConflict, "item %s waits for a person to accept its refine decision", it.ID)
			}
			if asks := d.s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID}); len(asks) > 0 {
				return fail(CodeConflict, "item %s waits on ask %s", it.ID, asks[0].ID)
			}
			if message := assignmentBlock(it, req.Runner, req.Assigned); message != "" {
				return fail(CodeConflict, "%s", message)
			}
			return nil
		}
		ready := func(it *Item) error {
			if !d.s.needsRefine(it) {
				return fail(CodeConflict, "item %s does not need refining", it.ID)
			}
			if err := d.refineStartable(it, req.Workstream); err != nil {
				return err
			}
			if message := assignmentBlock(it, req.Runner, req.Assigned); message != "" {
				return fail(CodeConflict, "%s", message)
			}
			return nil
		}
		var it *Item
		if req.Item != "" {
			it = d.s.Items[req.Item]
			if it == nil {
				return errUnknown("item", req.Item)
			}
			check := refining
			if it.Status == ItemReady {
				check = ready
			}
			if err := check(it); err != nil {
				return err
			}
		} else {
			var candidates []*Item
			for _, candidate := range d.s.Items {
				if d.mayContribute(ctx, candidate.Workstream) && refining(candidate) == nil {
					candidates = append(candidates, candidate)
				}
			}
			sort.Slice(candidates, func(i, j int) bool {
				left, right := candidates[i], candidates[j]
				if left.Rank != right.Rank {
					return left.Rank < right.Rank
				}
				return left.ID < right.ID
			})
			if len(candidates) > 0 {
				it = candidates[0]
			} else {
				var capacity error
				for _, candidate := range d.s.readyItemsByPriority() {
					if !d.mayContribute(ctx, candidate.Workstream) || d.s.refineDeferred(candidate) {
						continue
					}
					err := ready(candidate)
					if err == nil {
						it = candidate
						break
					}
					if CodeOf(err) == CodeNoCapacity && capacity == nil {
						capacity = err
					}
				}
				if it == nil {
					if capacity != nil {
						return capacity
					}
					message := "no claimable refine items"
					if req.Assigned {
						message += " assigned to runner " + req.Runner
					}
					return fail(CodeNoWork, "%s", message)
				}
			}
		}
		pin, err := e.claimSkill(ctx)
		if err != nil {
			return err
		}
		if it.Status == ItemReady {
			d.emit(EvRefineStarted, refineStarted{ItemID: it.ID, Workstream: it.Workstream})
		}
		runID := d.nextRunID()
		runAs, assignedTo, assignedBy := d.s.claimIdentity(it)
		d.emit(EvRefineClaimed, itemClaimed{SkillPin: pin, BundleHash: claimBundleHash(StageRefine, it.Workstream, it.ID, pin), Dispatcher: DispatcherFrom(ctx), TokenHash: d.issueRunToken(runID), RunAs: runAs, AssignedTo: assignedTo, AssignedBy: assignedBy, Workstream: it.Workstream, RunID: runID, ItemID: it.ID, RunnerID: req.Runner, LeaseUntil: d.now.Add(d.cfg.Lease)})
		return nil
	})
}

func (e *Engine) DecideRefine(ctx context.Context, actor, requestID, runID string, decision RefineDecision, remoteTerminated bool) (Result, error) {
	ctx = e.requirePermission(ctx, "run", Subject{ID: runID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		r, err := d.openRun(runID)
		if err != nil {
			return err
		}
		if r.Stage != StageRefine {
			return fail(CodeConflict, "run %s is not a refine run", r.ID)
		}
		it := d.s.Items[r.ItemID]
		if it == nil || it.RefineRunID != r.ID || it.Status != ItemRefining {
			return fail(CodeConflict, "refine run %s no longer holds item %s", r.ID, r.ItemID)
		}
		decision, err := decision.Normalise()
		if err != nil {
			return err
		}
		if err := d.otherItemAsks(it); err != nil {
			return err
		}
		if decision.Outcome == RefineGo && decision.Owner != it.Owner && !ownerCandidateAllowed(d.s, d.cfg, it, decision.Owner) {
			return fail(CodeForbidden, "new item owner %q requires a workstream collaborator, owner or operator role", decision.Owner)
		}
		gate := refineGateFor(it, decision, d.s.Workstreams[it.Workstream].RefineConfirmAboveTier())
		payload := refineDecided{RunID: r.ID, ItemID: it.ID, Decision: decision}
		needsPerson := gate.needsPerson()
		if needsPerson {
			payload.FlagID = d.nextFlagID()
		}
		d.emit(EvRefineDecided, payload)
		d.emit(EvRunClosed, runClosed{RunID: r.ID, Reason: CloseReported, RemoteTerminated: confirmedDispatcherTermination(ctx, r, remoteTerminated, true)})
		if needsPerson {
			d.emit(EvFlagRaised, flagRaised{FlagID: payload.FlagID, Subject: Subject{Kind: SubjectItem, ID: it.ID}, Ask: AskVerify, Owner: it.Owner, Question: refineQuestion(it, decision, gate), TimeoutAt: d.now.Add(d.cfg.AskTimeout), CriteriaRevision: it.CriteriaRevision})
			d.note("%s (%s): the %s refine decision waits for a person to accept it", it.Ref, it.ID, decision.Outcome)
			return nil
		}
		d.acceptRefine(ctx, it, decision, RefineAutoAccepted)
		return nil
	})
}

type refineGate struct {
	tier, storedTier, confirmAbove int
	known, lowered                 bool
	owner, previousOwner           string
}

func refineGateFor(it *Item, decision RefineDecision, confirmAbove int) refineGate {
	gate := refineGate{tier: it.PredictedTier, storedTier: it.PredictedTier, known: !it.TierDefaulted, confirmAbove: confirmAbove}
	if decision.Tier != nil {
		reported := *decision.Tier
		gate.lowered = reported < it.PredictedTier
		gate.tier = max(reported, it.PredictedTier)
		gate.known = true
	}
	if decision.Outcome == RefineGo && decision.Owner != it.Owner {
		gate.owner, gate.previousOwner = decision.Owner, it.Owner
	}
	return gate
}

func (g refineGate) needsPerson() bool {
	return !g.known || g.tier > g.confirmAbove || g.lowered || g.owner != ""
}

func refineQuestion(it *Item, decision RefineDecision, gate refineGate) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Refine decided %s for %s", strings.ReplaceAll(decision.Outcome, "_", "-"), it.ID)
	switch {
	case !gate.known:
		text.WriteString(" with no tier")
	case gate.tier > gate.confirmAbove:
		fmt.Fprintf(&text, " at tier %d, above the workstream's automatic tier %d", gate.tier, gate.confirmAbove)
	default:
		fmt.Fprintf(&text, " at tier %d", gate.tier)
	}
	switch {
	case gate.lowered && it.TierDefaulted:
		fmt.Fprintf(&text, ", lowering the item's defaulted tier %d to %d", gate.storedTier, *decision.Tier)
	case gate.lowered:
		fmt.Fprintf(&text, ", lowering the item's tier %d to %d", gate.storedTier, *decision.Tier)
	}
	if gate.owner != "" {
		fmt.Fprintf(&text, ", moving ownership from %s to %s", gate.previousOwner, gate.owner)
	}
	if decision.Reason != "" {
		fmt.Fprintf(&text, ": %s", decision.Reason)
	}
	if decision.Outcome == RefineGo {
		fmt.Fprintf(&text, ". Owner %s. Criteria: %q", decision.Owner, decision.Criteria)
	}
	fmt.Fprintf(&text, ". Answer %q to accept it, or send it back: metronome refine send-back %s --reason TEXT.", RefineAgreed, it.ID)
	return text.String()
}

func (d *decider) acceptRefine(ctx context.Context, it *Item, decision RefineDecision, by string) {
	d.emit(EvRefineAccepted, refineAccepted{ItemID: it.ID, By: by, Outcome: decision.Outcome})
	switch decision.Outcome {
	case RefineNoGo:
		d.closeOpenFlags(Subject{Kind: SubjectItem, ID: it.ID}, "", "item dropped by Refine")
		d.closeItemMergeAsks(it, "item dropped")
		d.emit(EvItemDropped, itemDone{ItemID: it.ID, Reason: decision.Reason})
	case RefineGo:
		if decision.Owner != it.Owner {
			d.changeOwner(it, decision.Owner, false, false)
		}
		if d.s.StageUsage(it.Workstream).Plan < d.s.Workstreams[it.Workstream].Limits().Plan {
			_ = d.startPlan(ctx, it, "", PlanPreconditions{}, nil, PlanAfterRefine)
		}
	}
}

func (d *decider) otherItemAsks(it *Item) error {
	for _, f := range d.s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID}) {
		if it.Refinement == nil || f.ID != it.Refinement.Ask {
			return fail(CodeConflict, "item %s waits on ask %s; answer or close it first", it.ID, f.ID)
		}
	}
	return nil
}

func (d *decider) refineAcceptable(it *Item) error {
	if err := d.otherItemAsks(it); err != nil {
		return err
	}
	decision := it.Refinement.RefineDecision
	if decision.Outcome != RefineGo || decision.Owner == it.Owner {
		return nil
	}
	if !mayChangeItemOwner(d.s, d.cfg, it, d.actor) {
		return fail(CodeForbidden, "the refine decision moves %s to owner %s; only the item's owner (%s) or an instance operator can accept it", it.ID, decision.Owner, it.Owner)
	}
	if !ownerCandidateAllowed(d.s, d.cfg, it, decision.Owner) {
		return fail(CodeForbidden, "new item owner %q requires a workstream collaborator, owner or operator role", decision.Owner)
	}
	return nil
}

func (d *decider) pendingRefine(itemID string) (*Item, error) {
	it := d.s.Items[itemID]
	if it == nil {
		return nil, errUnknown("item", itemID)
	}
	if it.Status != ItemRefining || !it.Refinement.Pending() {
		return nil, fail(CodeConflict, "item %s has no refine decision waiting for a person", it.ID)
	}
	if !canAcceptRefine(d.s, d.cfg, it, d.actor) {
		return nil, fail(CodeForbidden, "only the item owner, a workstream owner or an instance operator can accept or send back a refine decision")
	}
	return it, nil
}

func canAcceptRefine(s *State, cfg Config, it *Item, actor string) bool {
	if actor == "" {
		return false
	}
	if cfg.isOperator(actor) || canActAsItemOwner(s, cfg, it, actor) {
		return true
	}
	ws := s.Workstreams[it.Workstream]
	return ws != nil && slices.Contains(ws.Owners, actor)
}

func (e *Engine) AcceptRefine(ctx context.Context, actor, requestID, itemID string) (Result, error) {
	ctx = e.requirePermission(ctx, "contribute", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		it, err := d.pendingRefine(itemID)
		if err != nil {
			return err
		}
		if err := d.refineAcceptable(it); err != nil {
			return err
		}
		if f := d.s.Flags[it.Refinement.Ask]; f != nil && !f.Closed {
			d.markClosed(f.ID)
			d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: "accepted by " + d.actor, Resolution: flagClosedWithoutAnswer})
		}
		d.acceptRefine(ctx, it, it.Refinement.RefineDecision, d.actor)
		return nil
	})
}

func (e *Engine) SendBackRefine(ctx context.Context, actor, requestID, itemID, reason string) (Result, error) {
	ctx = e.requirePermission(ctx, "contribute", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		it, err := d.pendingRefine(itemID)
		if err != nil {
			return err
		}
		reason = strings.TrimSpace(reason)
		if reason == "" || !singleLineText(reason, maxAdapterTextBytes) || HoldsRunToken(reason) {
			return fail(CodeInvalid, "a send-back needs a single-line reason of at most %d bytes", maxAdapterTextBytes)
		}
		if f := d.s.Flags[it.Refinement.Ask]; f != nil && !f.Closed {
			d.markClosed(f.ID)
			d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: "sent back by " + d.actor + ": " + reason, Resolution: flagClosedWithoutAnswer})
		}
		d.emit(EvRefineSentBack, refineSentBack{ItemID: it.ID, Reason: reason})
		return nil
	})
}

func (e *Engine) DropRefine(ctx context.Context, actor, requestID, itemID, reason string) (Result, error) {
	ctx = e.requirePermission(ctx, "contribute", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		it := d.s.Items[itemID]
		if it == nil {
			return errUnknown("item", itemID)
		}
		if it.Status != ItemRefining {
			return fail(CodeConflict, "item %s is %s, not refining", it.ID, it.Status)
		}
		if !canAcceptRefine(d.s, d.cfg, it, d.actor) {
			return fail(CodeForbidden, "only the item owner, a workstream owner or an instance operator can drop a refining item")
		}
		reason = strings.TrimSpace(reason)
		if !singleLineText(reason, maxAdapterTextBytes) || HoldsRunToken(reason) {
			return fail(CodeInvalid, "a drop reason must be single-line text of at most %d bytes", maxAdapterTextBytes)
		}
		if it.RefineRunID != "" {
			d.emit(EvRunClosed, runClosed{RunID: it.RefineRunID, Reason: CloseSuperseded})
		}
		d.closeOpenFlags(Subject{Kind: SubjectItem, ID: it.ID}, "", "item dropped while refining")
		d.closeItemMergeAsks(it, "item dropped")
		d.emit(EvItemDropped, itemDone{ItemID: it.ID, Reason: reason})
		return nil
	})
}

func (d *decider) resolveRefineAsk(f *Flag, it *Item, answer, owner string) error {
	if !canAcceptRefine(d.s, d.cfg, it, d.actor) {
		return fail(CodeForbidden, "only the item owner, a workstream owner or an instance operator can accept a refine decision")
	}
	if !strings.EqualFold(strings.TrimSpace(answer), RefineAgreed) {
		return fail(CodeInvalid, "refine ask %s needs the answer %q; to disagree, send it back: metronome refine send-back %s --reason TEXT", f.ID, RefineAgreed, it.ID)
	}
	if err := d.refineAcceptable(it); err != nil {
		return err
	}
	d.markClosed(f.ID)
	d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: answer, Resolution: flagAnswered, Owner: owner})
	d.acceptRefine(context.Background(), it, it.Refinement.RefineDecision, d.actor)
	return nil
}

func (s *State) applyRefine(e Event) error {
	switch e.Type {
	case EvWorkstreamRefineConfirmSet:
		var p refineConfirmSet
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		tier := p.ConfirmAbove
		ws.RefineConfirmAbove = &tier
		return nil
	case EvRefineStarted:
		var p refineStarted
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil {
			return errUnknown("item", p.ItemID)
		}
		it.Status, it.HoldsRefine, it.Front = ItemRefining, true, false
		it.Refinement, it.Refined, it.refineSentBack = nil, false, nil
		return nil
	case EvRefineClaimed:
		var p itemClaimed
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil {
			return errUnknown("item", p.ItemID)
		}
		s.Runs[p.RunID] = &Run{ID: p.RunID, Stage: StageRefine, ItemID: p.ItemID, RunnerID: p.RunnerID, RunAs: p.RunAs, AssignedTo: p.AssignedTo, AssignedBy: p.AssignedBy, StartedAt: e.At, LeaseUntil: p.LeaseUntil, TokenHash: p.TokenHash, Claimant: e.Actor, ClaimAuth: e.Auth, Dispatcher: p.Dispatcher, SkillPin: p.SkillPin, BundleHash: p.BundleHash, CriteriaRevision: it.CriteriaRevision, RefineHistory: s.refineHistory(it)}
		it.RefineRunID, it.lastRefineRunID = p.RunID, p.RunID
		return nil
	case EvRefineDecided:
		var p refineDecided
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil {
			return errUnknown("item", p.ItemID)
		}
		it.Refinement = &Refinement{RefineDecision: p.Decision, RunID: p.RunID, DecidedBy: e.Actor, DecidedAt: e.At, Ask: p.FlagID}
		it.refineSentBack = nil
		return nil
	case EvRefineAccepted:
		var p refineAccepted
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil || it.Refinement == nil {
			return fail(CodeConflict, "item %s has no refine decision", p.ItemID)
		}
		it.Refinement.AcceptedBy, it.Refinement.AcceptedAt = p.By, e.At
		it.HoldsRefine = false
		decision := it.Refinement.RefineDecision
		switch decision.Outcome {
		case RefineGo:
			it.Refined = true
			if it.CriteriaRevisedBy == "" && !slices.Equal(it.Criteria, decision.Criteria) {
				change := CriteriaChange{Target: Subject{Kind: SubjectItem, ID: it.ID}, PreviousCriteria: slices.Clone(it.Criteria), Criteria: slices.Clone(decision.Criteria), PreviousRevision: it.CriteriaRevision, Revision: it.CriteriaRevision + 1, Actor: p.By, Reason: decision.Reason, Origin: EvRefineAccepted, EventID: e.ID, At: e.At}
				it.Criteria = slices.Clone(decision.Criteria)
				it.CriteriaMetadata.record(change)
			}
			if decision.Tier != nil {
				it.PredictedTier, it.TierDefaulted = *decision.Tier, false
			}
		case RefineNotYet:
			it.Status = ItemReady
		}
		return nil
	case EvRefineSentBack:
		var p refineSentBack
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil {
			return errUnknown("item", p.ItemID)
		}
		if it.Refinement != nil {
			it.refineSentBack = &RefineSendBack{Reason: p.Reason, By: e.Actor, At: e.At, Decision: it.Refinement.RefineDecision}
		}
		it.Refinement = nil
		return nil
	}
	return errUnknownEventType
}
