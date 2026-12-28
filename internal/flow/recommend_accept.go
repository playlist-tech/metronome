package flow

import (
	"context"
	"errors"
	"time"
)

// AcceptRecommendation settles an open ask with its current recommendation unchanged, as the owner's own
// decision, through the command that settles the ask by hand. expected, when set, is the recommendation id the
// owner was shown; a different current recommendation is refused. Without it, the accept is pinned to the
// recommendation current when the ask is first read, so one that replaces it before the ask settles is refused.
func (e *Engine) AcceptRecommendation(ctx context.Context, actor, requestID, flagID, expected string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot accept a recommendation; only the ask's owner can")
	}
	e.mu.Lock()
	settle, pinned, err := e.acceptance(ctx, actor, requestID, flagID, expected)
	e.mu.Unlock()
	if err != nil {
		return Result{}, err
	}
	return e.settleAcceptance(ctx, actor, requestID, flagID, pinned, settle)
}

func (e *Engine) settleAcceptance(ctx context.Context, actor, requestID, flagID, pinned string, settle func(context.Context) (Result, error)) (Result, error) {
	accepted := context.WithValue(ctx, recommendationResponseKey{}, recommendationResponseFor{
		flagID: flagID, oneAction: true, expected: pinned,
		RecommendationResponse: RecommendationResponse{Response: RecommendationAcceptedUnchanged},
	})
	res, err := settle(accepted)
	if err != nil || !res.Duplicate {
		return res, err
	}
	if matchesCommandEvent(res.Events, actor, []string{EvFlagResolved}, func(payload flagResolved) bool {
		return payload.FlagID == flagID && payload.RecommendationResponse == RecommendationAcceptedUnchanged &&
			(pinned == "" || payload.Recommendation == pinned)
	}) {
		return res, nil
	}
	return Result{}, fail(CodeConflict, "request ID %s was used for a different command", requestID)
}

// acceptance reads ask flagID and returns the command that settles it with its current recommendation, and the
// recommendation id that command is pinned to.
func (e *Engine) acceptance(ctx context.Context, actor, requestID, flagID, expected string) (func(context.Context) (Result, error), string, error) {
	if _, retry := e.requestStart(requestID); retry {
		return func(ctx context.Context) (Result, error) {
			return e.execute(ctx, actor, requestID, func(*decider) error {
				return fail(CodeConflict, "request ID %s was used for a different command", requestID)
			})
		}, expected, nil
	}
	settle, err := e.acceptanceCommand(ctx, actor, requestID, flagID, expected)
	if err != nil {
		return nil, "", err
	}
	return settle, e.state.Flags[flagID].recommendation.ID, nil
}

func (e *Engine) acceptanceCommand(ctx context.Context, actor, requestID, flagID, expected string) (func(context.Context) (Result, error), error) {
	s := e.state
	f := s.Flags[flagID]
	if f == nil {
		return nil, errUnknown("flag", flagID)
	}
	rec := f.recommendation
	it := s.approvalAskItem(f)
	permission := e.requirePermission(ctx, "answer", Subject{ID: flagID}, "")
	if it != nil {
		kind := "approve"
		if rec != nil && rec.Choice == RecommendationSendBack {
			kind = "send-back"
		}
		permission = e.requirePermission(ctx, kind, Subject{Kind: SubjectItem, ID: it.ID}, "")
	}
	if err := e.checkPermission(permission, actor); err != nil {
		return nil, err
	}
	if err := s.acceptRefusal(f, actor, expected, e.clock()); err != nil {
		return nil, err
	}
	choice, answer, reason, owner := rec.Choice, rec.Answer, rec.Reason, f.Owner
	switch {
	case it != nil:
		itemID, revision := it.ID, rec.ProposalRevision
		if choice == RecommendationApprove {
			return func(ctx context.Context) (Result, error) {
				return e.ApprovePlanDecisions(ctx, actor, requestID, itemID, nil, &revision, nil)
			}, nil
		}
		return func(ctx context.Context) (Result, error) {
			return e.SendBackPlanAtRevision(ctx, actor, requestID, itemID, reason, &revision)
		}, nil
	case choice != "" && s.raisedForFailedDeploy(flagID):
		return func(ctx context.Context) (Result, error) {
			return e.ResolveDeployFailure(ctx, actor, requestID, flagID, choice, reason, owner)
		}, nil
	case choice != "":
		return func(ctx context.Context) (Result, error) {
			return e.ResolveReleaseFailure(ctx, actor, requestID, flagID, choice, reason)
		}, nil
	}
	return func(ctx context.Context) (Result, error) {
		return e.ResolveFlagWithLink(ctx, actor, requestID, flagID, answer, owner, "")
	}, nil
}

// acceptRefusal reports why actor cannot settle ask f by accepting its current recommendation in one action.
func (s *State) acceptRefusal(f *Flag, actor, expected string, now time.Time) error {
	if f.Closed {
		return fail(CodeConflict, "ask %s is already closed (%s); there is no recommendation to accept", f.ID, f.Outcome)
	}
	workstream, _ := s.waitSubject(f.Subject)
	ws := s.Workstreams[workstream]
	if ws == nil {
		return fail(CodeConflict, "ask %s has no workstream, so it offers no one-action accept; answer it yourself", f.ID)
	}
	if mode := ws.RecommendationSettings().Mode; mode != RecommendationShow {
		return fail(CodeConflict, "workstream %s has recommendation.mode %s, so ask %s offers no one-action accept; it is offered only when recommendation.mode is show, so answer the ask yourself", ws.Name, mode, f.ID)
	}
	rec := f.recommendation
	if rec == nil {
		return fail(CodeConflict, "ask %s has no recommendation to accept; answer it yourself", f.ID)
	}
	if expected != "" && rec.ID != expected {
		return fail(CodeConflict, "the recommendation on ask %s is %s, not %s; review the current recommendation before accepting it", f.ID, rec.ID, expected)
	}
	if s.recommendationStale(f, rec, now) {
		return fail(CodeConflict, "recommendation %s is stale: the owner, the criteria or plan revision, the allowed choices or the context of ask %s changed since it was attached; answer the ask yourself or attach a new recommendation", rec.ID, f.ID)
	}
	if rec.Abstain {
		return fail(CodeConflict, "recommendation %s is an abstention, so there is nothing to accept; answer ask %s yourself", rec.ID, f.ID)
	}
	if actor != f.Owner {
		return fail(CodeConflict, "only %s, the owner of ask %s, can accept its recommendation", f.Owner, f.ID)
	}
	if !rec.shownTo(f.Owner) {
		return fail(CodeConflict, "recommendation %s has not been shown to %s; open ask %s where its recommendation is shown before accepting it", rec.ID, f.Owner, f.ID)
	}
	if it := s.approvalAskItem(f); it != nil && rec.Choice == RecommendationApprove {
		refusal := s.planApprovalRefusal(it, actor)
		if it.AmendPending() {
			refusal = it.AmendApprovalRefusal(actor)
		}
		var detail *Error
		if errors.As(refusal, &detail) {
			return fail(detail.Code, "%s cannot accept recommendation %s to approve the plan for %s, because they could not approve it by hand: %s", actor, rec.ID, it.ID, detail.Message)
		}
	}
	return nil
}
