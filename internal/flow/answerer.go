package flow

import (
	"errors"
	"fmt"
	"slices"
)

// Answerer is who may answer an ask. The empty value is anyone with a workstream role on the ask's subject. An
// instance operator can answer every ask.
type Answerer string

const (
	AnswererWorkstreamRole  Answerer = ""
	AnswererItemOwner       Answerer = "item_owner"
	AnswererReleaseOwner    Answerer = "release_owner"
	AnswererWorkstreamOwner Answerer = "workstream_owner"
	AnswererOperator        Answerer = "operator"
	// AnswererRemoteHoldResolver is only ever served, never recorded: a remote termination verification hold takes
	// the ask owner, the item owner, a workstream owner or an operator (checkRemoteHoldResolver).
	AnswererRemoteHoldResolver Answerer = "remote_hold_resolver"
	// AnswererNone is only ever served, never recorded: the answer route refuses this ask outright, so no answerer
	// governs it.
	AnswererNone Answerer = "none"
)

// Label is how the board, the inbox and the answer command name who may answer. It is empty for an ask no answerer
// governs, which callers leave unlabelled.
func (a Answerer) Label() string {
	switch a {
	case AnswererNone:
		return ""
	case AnswererWorkstreamRole:
		return "any workstream role"
	case AnswererItemOwner:
		return "the item owner"
	case AnswererReleaseOwner:
		return "the release owner"
	case AnswererWorkstreamOwner:
		return "the addressed workstream owner, a workstream owner or the item owner"
	case AnswererOperator:
		return "an operator"
	case AnswererRemoteHoldResolver:
		return "the ask owner, the item owner or a workstream owner"
	}
	return string(a)
}

// effectiveAnswerer is f's recorded answerer or, for an ask raised without one, the answerer its kind has always had.
func (s *State) effectiveAnswerer(f *Flag) Answerer {
	if f.UnconfirmedRemote != nil {
		return AnswererRemoteHoldResolver
	}
	if f.Answerer != "" {
		return f.Answerer
	}
	if it := s.Items[f.Subject.ID]; f.Subject.Kind == SubjectItem && it != nil && (it.ReleaseSignoff == f.ID || s.featureFlagConfirmAsk(f.ID)) {
		return AnswererItemOwner
	}
	if s.featureFlagCleanupAsk(f.ID) {
		return AnswererItemOwner
	}
	if s.rolloutExposureAskRelease(f.ID) != nil {
		return AnswererReleaseOwner
	}
	return AnswererWorkstreamRole
}

// answerRouteRefuses is true for an ask no answer can resolve, however the actor is: merge, review, reply,
// auto-merge-hold, promotion and release evidence asks close themselves or take their own command, and item-level approvals take
// plan approval. The answerer field does not govern these. A remote termination hold is not one of them: it is
// answered, by its own resolvers (AnswererRemoteHoldResolver).
func answerRouteRefuses(f *Flag) bool {
	switch f.Ask {
	case AskMerge, AskReview, AskReply, AskAutoMergeHold, AskPromotion, AskReleaseEvidence:
		return true
	case AskApprove:
		if f.Subject.Kind == SubjectItem {
			return true
		}
	}
	return false
}

// viewAnswerer is the answerer served to the board, the inbox and my_inbox: AnswererNone when the answerer field does
// not govern f, otherwise its effective answerer.
func (s *State) viewAnswerer(f *Flag) Answerer {
	if answerRouteRefuses(f) {
		return AnswererNone
	}
	return s.effectiveAnswerer(f)
}

// checkAnswerer decides who may answer f on every answer route. A refusal names who may answer, unless the answerer
// field does not govern f.
func (s *State) checkAnswerer(cfg Config, f *Flag, actor string) error {
	err := s.checkAnswererRule(cfg, f, actor)
	var refusal *Error
	if errors.As(err, &refusal) && !answerRouteRefuses(f) {
		return fail(refusal.Code, "%s (who may answer: %s)", refusal.Message, s.effectiveAnswerer(f).Label())
	}
	return err
}

func (s *State) checkAnswererRule(cfg Config, f *Flag, actor string) error {
	if actor != "" && cfg.isOperator(actor) {
		return nil
	}
	switch s.effectiveAnswerer(f) {
	case AnswererWorkstreamRole:
		if !cfg.SignIn || canAnswerAsk(s, cfg, f, actor) {
			return nil
		}
		return fail(CodeForbidden, "answer requires the addressed person or a workstream collaborator, owner or operator")
	case AnswererItemOwner:
		_, it := s.waitSubject(f.Subject)
		if canActAsItemOwner(s, cfg, it, actor) {
			return nil
		}
		owner := ""
		if it != nil {
			owner = it.Owner
		}
		return fail(CodeForbidden, "%s requires the item owner with an active workstream role (%s) or an instance operator; it stays open", s.askLabel(f), owner)
	case AnswererRemoteHoldResolver:
		return s.checkRemoteHoldResolverRule(cfg, f, actor)
	case AnswererReleaseOwner:
		r := s.rolloutExposureAskRelease(f.ID)
		if r != nil && s.canAnswerRolloutExposure(r, cfg, actor) {
			return nil
		}
		if r == nil && f.Closed && s.canAnswerClosedRolloutExposure(f, actor) {
			return nil
		}
		if r == nil {
			return fail(CodeForbidden, "%s requires its release owner or an instance operator; it stays open", s.askLabel(f))
		}
		return fail(CodeForbidden, "only release owner %s, a workstream owner or an instance operator can answer the exposure ask of release %s; it stays open", r.Owner, r.ID)
	case AnswererWorkstreamOwner:
		_, it := s.waitSubject(f.Subject)
		if s.canAnswerAsAddressedWorkstreamOwner(f, actor) || canActAsItemOwner(s, cfg, it, actor) {
			return nil
		}
		return fail(CodeForbidden, "%s requires the addressed workstream owner %s, a workstream owner, the item owner or an instance operator; it stays open", s.askLabel(f), f.Owner)
	default:
		return fail(CodeForbidden, "%s requires an instance operator; it stays open", s.askLabel(f))
	}
}

// canAnswerClosedRolloutExposure is true for the release owner a closed exposure ask was addressed to, or a workstream owner.
func (s *State) canAnswerClosedRolloutExposure(f *Flag, actor string) bool {
	return s.canAnswerAsAddressedWorkstreamOwner(f, actor)
}

// canAnswerAsAddressedWorkstreamOwner is true for the owner an ask was addressed to, or a workstream owner of its subject.
func (s *State) canAnswerAsAddressedWorkstreamOwner(f *Flag, actor string) bool {
	ws, _ := s.waitSubject(f.Subject)
	w := s.Workstreams[ws]
	return actor != "" && (actor == f.Owner || w != nil && slices.Contains(w.Owners, actor))
}

func (s *State) askLabel(f *Flag) string {
	switch {
	case f.Subject.Kind == SubjectItem && s.Items[f.Subject.ID] != nil && s.Items[f.Subject.ID].ReleaseSignoff == f.ID:
		return fmt.Sprintf("release sign-off %s", f.ID)
	case s.featureFlagConfirmAsk(f.ID):
		return fmt.Sprintf("feature_flag confirmation %s", f.ID)
	case s.featureFlagCleanupAsk(f.ID):
		return fmt.Sprintf("feature_flag cleanup ask %s", f.ID)
	}
	return fmt.Sprintf("ask %s", f.ID)
}

func (s *State) featureFlagCleanupAsk(flagID string) bool {
	for _, run := range s.FeatureFlagRuns {
		if run.Cleanup != nil && run.Cleanup.DroppedAsk == flagID {
			return true
		}
	}
	return false
}
