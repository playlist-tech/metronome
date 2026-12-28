package flow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/validation"
)

const (
	EvWorkstreamPlanGateSet = "workstream_plan_gate_set"
	EvPlanAutoApproved      = "plan_auto_approved"
	EvPlanDeclined          = "plan_declined"
	EvPlanSentBack          = "plan_sent_back"
	ResumeSentBack          = "sent_back"
)

type PlanGate struct {
	Approval      string `json:"approval"`
	HumanFromTier int    `json:"human_from_tier,omitempty"`
}

func DefaultPlanGate() PlanGate { return PlanGate{Approval: "always"} }

func (ws Workstream) PlanGateSetting() PlanGate {
	return resolveSettings(planGateFields, DefaultPlanGate(), ws.settingDefaults().PlanGate, ws.OwnPlanGate)
}

func (g PlanGate) Validate() error {
	issues := &validation.Issues{}
	g.Check(issues)
	return issues.First()
}

func (g PlanGate) Check(issues *validation.Issues) {
	switch g.Approval {
	case "always", "never":
		if g.HumanFromTier != 0 {
			issues.Add("human_from_tier", fail(CodeInvalid, "human_from_tier is only valid with human_from_tier approval"))
		}
	case "human_from_tier":
		if g.HumanFromTier < 1 || g.HumanFromTier > 3 {
			issues.Add("human_from_tier", fail(CodeInvalid, "human_from_tier must be between 1 and 3"))
		}
	default:
		issues.Add("approval", fail(CodeInvalid, "invalid plan approval %q; use always, never, or human-from-tier:N", g.Approval), "use always, never, or human_from_tier")
	}
}

func (g PlanGate) String() string {
	switch g.Approval {
	case "human_from_tier":
		return fmt.Sprintf("human-from-tier:%d", g.HumanFromTier)
	case "never":
		return "never"
	default:
		return "always"
	}
}

func ParsePlanGate(value string) (PlanGate, error) {
	gate := PlanGate{Approval: value}
	if tier, ok := strings.CutPrefix(value, "human-from-tier:"); ok {
		number, err := strconv.Atoi(tier)
		if err != nil {
			return PlanGate{}, fail(CodeInvalid, "invalid plan approval tier %q", tier)
		}
		gate = PlanGate{Approval: "human_from_tier", HumanFromTier: number}
	}
	return gate, gate.Validate()
}

func (g PlanGate) needsHuman(tier int) bool {
	switch g.Approval {
	case "never":
		return false
	case "human_from_tier":
		return tier >= g.HumanFromTier
	default:
		return true
	}
}

type planGateSet struct {
	Own        *[]string `json:"own,omitempty"`
	Workstream string    `json:"workstream"`
	Gate       PlanGate  `json:"gate"`
}

type planAutoApproved struct {
	ItemID   string   `json:"item_id"`
	RunID    string   `json:"run_id"`
	Gate     PlanGate `json:"gate"`
	Tier     int      `json:"tier"`
	NoticeID string   `json:"notice_id"`
}

type AutoApproval struct {
	RunID    string    `json:"run_id"`
	Gate     PlanGate  `json:"gate"`
	Tier     int       `json:"tier"`
	NoticeID string    `json:"notice_id"`
	At       time.Time `json:"at"`
}

type SendBackCriteria struct {
	Revision *int64   `json:"revision"`
	Criteria []string `json:"criteria"`
}

type planDeclined struct {
	ItemID           string            `json:"item_id"`
	Reason           string            `json:"reason"`
	Revision         int64             `json:"revision,omitempty"`
	CriteriaRevision int64             `json:"criteria_revision,omitempty"`
	Criteria         *SendBackCriteria `json:"criteria,omitempty"`
}

type planSentBack struct {
	Revision int64    `json:"revision,omitempty"`
	ItemID   string   `json:"item_id"`
	Reason   string   `json:"reason"`
	SliceIDs []string `json:"slice_ids"`
	Queued   bool     `json:"queued,omitempty"`

	OutcomeLink *OutcomeLink `json:"outcome_link,omitempty"`

	CriteriaRevision int64             `json:"criteria_revision,omitempty"`
	Criteria         *SendBackCriteria `json:"criteria,omitempty"`
}

func (e *Engine) SetPlanGate(ctx context.Context, actor, requestID, workstream string, gate PlanGate) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if err := gate.Validate(); err != nil {
			return err
		}
		if own, changed := settingsUpdate(planGateFields, ws.OwnPlanGate, &gate, ws.PlanGateSetting(), gate); changed {
			d.emit(EvWorkstreamPlanGateSet, planGateSet{Workstream: workstream, Gate: gate, Own: own})
		}
		return nil
	})
}

func (d *decider) planningClaimants(itemID string) map[string]bool {
	claimants := make(map[string]bool)
	for _, run := range d.s.Runs {
		if run.Stage == "plan" && run.ItemID == itemID {
			claimants[run.Claimant] = true
		}
	}
	return claimants
}

func (d *decider) planGateAllows(it *Item, source string) (PlanGate, bool) {
	gate := d.s.Workstreams[it.Workstream].PlanGateSetting()
	if (source != proposalRun && source != proposalBacklog) || gate.needsHuman(it.PredictedTier) || it.TierDefaulted || it.PlanSentBack {
		return gate, false
	}
	if d.releaseChoice(it) != nil && (d.mayEnroll(it) != nil || d.proposedReleaseRefusal(it) != nil) {
		return gate, false
	}
	if d.proposedFeatureFlag(it) != nil && d.mayEnroll(it) != nil {
		return gate, false
	}
	claimants := d.planningClaimants(it.ID)
	subject := Subject{Kind: SubjectItem, ID: it.ID}
	for _, flag := range d.s.Flags {
		if flag.Subject != subject {
			continue
		}
		switch flag.Ask {
		case AskDecide, AskAnswer, AskVerify:
			if !flag.Closed || flag.Outcome == "timed_out" || flag.resolution == flagClosedWithoutAnswer ||
				flag.AnsweredBy == d.actor || claimants[flag.AnsweredBy] {
				return gate, false
			}
		}
	}
	return gate, true
}

func (d *decider) applyPlanGate(it *Item, owner string, sliceCount int, decisions []PlanDecision, runID, source string) {
	gate, allowed := d.planGateAllows(it, source)
	if !allowed {
		if err := d.proposedReleaseRefusal(it); err != nil {
			d.note("%v", err)
		}
		return
	}
	actor := d.actor
	d.actor = SystemActor
	defer func() { d.actor = actor }()
	first := len(d.events)
	tier := it.PredictedTier
	evidence := fmt.Sprintf("approved automatically by the workstream's plan gate (%s) at tier %d", gate, tier)
	d.emit(EvFlagResolved, flagResolved{FlagID: d.lastFlagID(), Answer: evidence, Resolution: flagClosedWithoutAnswer})
	ids := make([]string, sliceCount)
	for index := range ids {
		ids[index] = fmt.Sprintf("%s.%d", it.ID, index+1)
	}
	d.emit(EvPlanApproved, planApproved{ItemID: it.ID, ConfirmedTier: tier, SliceIDs: ids})
	d.approveProposedRelease(it, ids)
	d.recordFeatureFlag(it)
	notice := fmt.Sprintf("The plan for %s (%d slices) was %s; the slices came from the backlog. Answer to acknowledge; to change the plan, edit the backlog item.", it.Title, sliceCount, evidence)
	if source == proposalRun {
		notice = fmt.Sprintf("The plan for %s (%d slices) was %s; runner %s proposed it under run %s. Answer to acknowledge, or send it back before any slice is claimed or has a PR: metronome plan send-back %s --reason TEXT.",
			it.Title, sliceCount, evidence, d.s.Runs[runID].RunnerID, runID, it.ID)
	}
	if choice := d.releaseChoice(it); choice != nil && choice.Release != "" && (d.s.PlannedReleases[choice.Release] == nil || d.s.PlannedReleases[choice.Release].started()) {
		notice += fmt.Sprintf(" Release %s started or is gone, so the plan was not added to it.", choice.Release)
	} else {
		notice += d.releaseChoiceText(it, "The approval added", "The approval created")
	}
	d.raiseFlag(Subject{Kind: SubjectItem, ID: it.ID}, AskVerify, owner, notice+planDecisionText(decisions, true))
	d.emit(EvPlanAutoApproved, planAutoApproved{ItemID: it.ID, RunID: runID, Gate: gate, Tier: tier, NoticeID: d.lastFlagID()})
	d.recordStageSkips(it, tier, true, StageTest, StageRelease)
	d.gateEvents = make(map[int]bool, len(d.events)-first)
	for index := first; index < len(d.events); index++ {
		d.gateEvents[index] = true
	}
}

func (d *decider) lastFlagID() string {
	return fmt.Sprintf("F%d", len(d.s.Flags)+d.newFlags)
}

func (d *decider) closePlanGateNotice(it *Item, answer string) {
	if it.AutoApproval == nil {
		return
	}
	if flag := d.s.Flags[it.AutoApproval.NoticeID]; flag != nil && !flag.Closed {
		d.markClosed(flag.ID)
		d.emit(EvFlagResolved, flagResolved{FlagID: flag.ID, Answer: answer, Resolution: flagClosedWithoutAnswer})
	}
}

func (s *State) checkPlanSendBack(it *Item) error {
	if it.Status != ItemExecuting {
		return fail(CodeConflict, "the plan for %s is no longer executing", it.ID)
	}
	for _, id := range it.Slices {
		slice := s.Slices[id]
		if slice == nil || slice.Status != SliceQueued || slice.LastRunID != "" {
			return fail(CodeConflict, "slice %s has been claimed or dropped; the plan can no longer be sent back", id)
		}
	}
	return nil
}

func (s *State) checkNoSlicePR(it *Item) error {
	for _, id := range it.Slices {
		if slice := s.Slices[id]; slice.PR != nil || slice.Adopted != nil {
			return fail(CodeConflict, "slice %s has a PR; the plan can no longer be sent back", id)
		}
	}
	return nil
}

func (e *Engine) SendBackPlan(ctx context.Context, actor, requestID, itemID, reason string) (Result, error) {
	return e.SendBackPlanAtRevision(ctx, actor, requestID, itemID, reason, nil)
}

func (e *Engine) SendBackPlanAtRevision(ctx context.Context, actor, requestID, itemID, reason string, revision *int64) (Result, error) {
	return e.SendBackPlanWithCriteria(ctx, actor, requestID, itemID, reason, revision, nil)
}

func (e *Engine) SendBackPlanWithCriteria(ctx context.Context, actor, requestID, itemID, reason string, revision *int64, criteria *SendBackCriteria) (Result, error) {
	ctx = e.requirePermission(ctx, "send-back", Subject{Kind: SubjectItem, ID: itemID}, "")
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot send back a plan")
	}
	res, err := e.execute(ctx, actor, requestID, func(d *decider) error {
		it := d.s.Items[itemID]
		if it == nil {
			return errUnknown("item", itemID)
		}
		if it.AmendPending() {
			if err := amendRevision(it, revision); err != nil {
				return err
			}
		}
		if strings.TrimSpace(reason) == "" {
			return fail(CodeInvalid, "a send-back reason is required")
		}
		if it.AmendPending() {
			if err := ValidateReplyNotes([]ReviewReply{{Note: reason}}); err != nil {
				return err
			}
			if criteria != nil {
				return fail(CodeConflict, "criteria cannot be revised while declining an amend; decline it first, then revise criteria")
			}
			return d.declineAmend(it, revision, reason)
		}
		if err := validateSendBackReason(reason); err != nil {
			return err
		}
		change, err := d.sendBackCriteria(e.cfg, it, reason, criteria)
		if err != nil {
			return err
		}
		var criteriaRevision int64
		if change != nil {
			criteriaRevision = change.Revision
		}
		rev, err := proposalPrecondition(it, revision)
		if err != nil {
			return err
		}
		if err := backlogPlanDeclineRefusal(it); err != nil {
			return err
		}
		if it.Status == ItemPlanning && len(it.Proposal) > 0 {
			return d.declinePendingPlan(it, reason, rev, criteriaRevision, criteria, change)
		}
		switch {
		case it.AutoApproval != nil:
			if actor != it.Owner {
				return fail(CodeForbidden, "only the item owner can send back an automatically approved plan")
			}
		case it.PlanApprovedBy != "":
			if actor != it.Owner && actor != it.PlanApprovedBy {
				return fail(CodeForbidden, "only the item owner or the person who approved the plan can withdraw it")
			}
		default:
			return fail(CodeConflict, "the plan for %s has no recorded approval to withdraw", it.ID)
		}
		if err := d.s.checkPlanSendBack(it); err != nil {
			return err
		}
		if err := d.s.checkNoSlicePR(it); err != nil {
			return err
		}
		d.closePlanGateNotice(it, SendBackSummary(reason))
		d.stopPlanApprovedFeatureFlags(it.ID, e.featureFlagsCalling)
		if it.Amend != nil {
			if it.PlanRunID != "" {
				d.emit(EvRunClosed, runClosed{RunID: it.PlanRunID, Reason: CloseSuperseded})
			}
			d.closeAmendAsks(it, "closed: the plan was withdrawn")
			d.emit(EvAmendCancelled, itemRef{ItemID: it.ID})
		}
		for _, id := range it.Slices {
			d.closeOpenFlags(Subject{Kind: SubjectSlice, ID: id}, "", "closed: the plan was sent back")
		}
		full := !it.HoldsPlan && d.s.StageUsage(it.Workstream).Plan >= d.s.Workstreams[it.Workstream].Limits().Plan
		d.emit(EvPlanSentBack, planSentBack{ItemID: itemID, Reason: reason, SliceIDs: it.Slices, Queued: full, Revision: rev, CriteriaRevision: criteriaRevision, Criteria: criteria, OutcomeLink: hostLink(OutcomeReopened, it.approvalRef)})
		d.emitSendBackCriteria(change)
		return nil
	})
	res, err = checkConditionReplay(res, err, actor, requestID, []string{EvPlanSentBack, EvPlanDeclined, EvAmendDeclined}, func(payload amendConfirmation) bool {
		return matchPlanPin(payload.Revision, revision) && payload.ItemID == itemID && payload.Reason == reason
	})
	if err == nil && res.Duplicate && !sendBackCriteriaReplayed(res.Events, actor, criteria) {
		return Result{}, fail(CodeConflict, "request ID %s was used for a different command", requestID)
	}
	return res, err
}

func backlogPlanDeclineRefusal(it *Item) error {
	if it.backlogAuthored() || it.ProposalSource == proposalBacklog {
		return fail(CodeConflict, "the plan for %s is the slices authored in its backlog item, so it cannot be declined or withdrawn; to change the plan, edit the backlog item", it.ID)
	}
	return nil
}

func (d *decider) declinePendingPlan(it *Item, reason string, revision, criteriaRevision int64, criteria *SendBackCriteria, change *CriteriaChange) error {
	if d.actor != it.Owner && !isPlanProposer(it, d.actor) && (it.Approver == "" || d.actor != it.Approver) {
		return fail(CodeForbidden, "only the item owner, its proposer, or its named approver can decline it")
	}
	if it.PlanRunID != "" {
		d.emit(EvRunClosed, runClosed{RunID: it.PlanRunID, Reason: CloseSuperseded})
	}
	d.askDecision = RecommendationSendBack
	d.closeOpenFlags(Subject{Kind: SubjectItem, ID: it.ID}, AskApprove, "closed: the plan was declined")
	d.askDecision = ""
	d.emit(EvPlanDeclined, planDeclined{ItemID: it.ID, Reason: reason, Revision: revision, CriteriaRevision: criteriaRevision, Criteria: criteria})
	d.emitSendBackCriteria(change)
	return nil
}

func (d *decider) declinePendingPlanByAnswer(it *Item, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return fail(CodeInvalid, "a send-back reason is required")
	}
	if err := validateSendBackReason(reason); err != nil {
		return err
	}
	if err := backlogPlanDeclineRefusal(it); err != nil {
		return err
	}
	return d.declinePendingPlan(it, reason, 0, 0, nil, nil)
}

func (d *decider) sendBackCriteria(cfg Config, it *Item, reason string, criteria *SendBackCriteria) (*CriteriaChange, error) {
	if criteria == nil {
		return nil, nil
	}
	if !canActAsItemOwner(d.s, cfg, it, d.actor) {
		return nil, fail(CodeForbidden, "only the current item owner can revise criteria with a send-back")
	}
	req := ReviseCriteriaRequest{Target: Subject{Kind: SubjectItem, ID: it.ID}, Criteria: criteria.Criteria, Reason: SendBackSummary(reason), Revision: criteria.Revision}
	if err := ValidateCriteriaRevision(req); err != nil {
		return nil, err
	}
	if it.CriteriaRevision != *req.Revision {
		return nil, fail(CodeConflict, "criteria changed: current revision %d, expected %d", it.CriteriaRevision, *req.Revision)
	}
	if slices.Equal(it.Criteria, req.Criteria) {
		return nil, nil
	}
	if err := d.s.refusedCriterionRefs(req.Target, it, req.Criteria); err != nil {
		return nil, err
	}
	return &CriteriaChange{Target: req.Target, PreviousCriteria: slices.Clone(it.Criteria), Criteria: slices.Clone(req.Criteria), PreviousRevision: *req.Revision, Revision: *req.Revision + 1, Actor: d.actor, Reason: req.Reason, Origin: EvCriteriaRevised, At: d.now}, nil
}

func (d *decider) emitSendBackCriteria(change *CriteriaChange) {
	if change != nil {
		d.emit(EvCriteriaRevised, *change)
	}
}

func sendBackCriteriaReplayed(events []Event, actor string, criteria *SendBackCriteria) bool {
	return matchesCommandEvent(events, actor, []string{EvPlanSentBack, EvPlanDeclined, EvAmendDeclined}, func(p struct {
		Criteria *SendBackCriteria `json:"criteria"`
	}) bool {
		return sameSendBackCriteria(p.Criteria, criteria)
	})
}

func sameSendBackCriteria(recorded, submitted *SendBackCriteria) bool {
	if recorded == nil || submitted == nil {
		return recorded == nil && submitted == nil
	}
	return recorded.Revision != nil && submitted.Revision != nil && *recorded.Revision == *submitted.Revision &&
		slices.Equal(recorded.Criteria, submitted.Criteria)
}

const (
	MaxSendBackReasonRunes = 4000
	maxSendBackSummary     = 500
)

func validateSendBackReason(reason string) error {
	if !validCriteriaText(reason) || utf8.RuneCountInString(reason) > MaxSendBackReasonRunes {
		return fail(CodeInvalid, "a send-back reason must be UTF-8 text of at most %d characters, without credentials or control characters other than newline and tab", MaxSendBackReasonRunes)
	}
	return nil
}

func SendBackSummary(reason string) string {
	line, _, more := strings.Cut(strings.TrimSpace(reason), "\n")
	line = strings.TrimSpace(line)
	if len(line) <= maxSendBackSummary && !more {
		return line
	}
	const ellipsis = "…"
	limit := maxSendBackSummary - len(ellipsis)
	if len(line) > limit {
		for limit > 0 && !utf8.RuneStart(line[limit]) {
			limit--
		}
		line = line[:limit]
	}
	return line + ellipsis
}

func matchPlanPin(recorded int64, submitted *int64) bool {
	return (submitted == nil && recorded == 0) || (submitted != nil && *submitted > 0 && recorded == *submitted)
}
