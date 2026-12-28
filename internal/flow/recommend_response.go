package flow

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	RecommendationAcceptedUnchanged = "accepted_unchanged"
	RecommendationEdited            = "edited"
	RecommendationRejected          = "rejected"
)

// RecommendationResponses are the explicit responses an owner can record to the recommendation they were shown.
// The reason that goes with one is at most MaxRecommendationReasonRunes characters.
var RecommendationResponses = []string{RecommendationAcceptedUnchanged, RecommendationEdited, RecommendationRejected}

// RecommendationResponse is the owner's explicit response to the current recommendation of an ask they settle.
type RecommendationResponse struct {
	Response string
	Reason   string
}

type recommendationResponseFor struct {
	flagID    string
	oneAction bool
	expected  string
	RecommendationResponse
}

type recommendationResponseKey struct{}

// WithRecommendationResponse carries an explicit response to the current recommendation of ask flagID into the
// command that settles that ask. An empty response carries nothing.
func WithRecommendationResponse(ctx context.Context, flagID string, r RecommendationResponse) context.Context {
	if r == (RecommendationResponse{}) {
		return ctx
	}
	return context.WithValue(ctx, recommendationResponseKey{}, recommendationResponseFor{flagID: flagID, RecommendationResponse: r})
}

func recommendationResponseFrom(ctx context.Context) *recommendationResponseFor {
	if r, ok := ctx.Value(recommendationResponseKey{}).(recommendationResponseFor); ok {
		return &r
	}
	return nil
}

// Check validates a response on its own, before any ask is looked up.
func (r RecommendationResponse) Check() error {
	if r.Response == "" {
		if r.Reason != "" {
			return fail(CodeInvalid, "a recommendation_response_reason needs a recommendation_response")
		}
		return nil
	}
	if !slices.Contains(RecommendationResponses, r.Response) {
		return fail(CodeInvalid, "recommendation_response must be one of %s", strings.Join(RecommendationResponses, ", "))
	}
	if utf8.RuneCountInString(r.Reason) > MaxRecommendationReasonRunes {
		return fail(CodeInvalid, "the recommendation_response_reason is longer than %d characters", MaxRecommendationReasonRunes)
	}
	if !validNoteText(r.Reason) {
		return fail(CodeInvalid, "the recommendation_response_reason must be valid UTF-8 without control characters other than newline and tab")
	}
	if HoldsRunToken(r.Reason) {
		return fail(CodeInvalid, "the recommendation_response_reason holds a run credential; remove it")
	}
	return nil
}

func (rec *Recommendation) shownTo(recipient string) bool {
	return recipient != "" && slices.Contains(rec.renderedTo, recipient)
}

// linkRecommendationResponse records the explicit response on the resolution of the ask it was given for. The
// response sits beside recommendation_decision and never changes it.
func (d *decider) linkRecommendationResponse(p flagResolved) flagResolved {
	r := d.response
	if r == nil || r.flagID != p.FlagID || d.responseLinked {
		return p
	}
	d.responseLinked = true
	if f := d.s.Flags[p.FlagID]; r.oneAction && f != nil {
		if err := d.s.acceptRefusal(f, d.actor, r.expected, d.now); err != nil {
			d.responseErr = err
			return p
		}
	}
	if err := d.checkRecommendationResponse(p, r.RecommendationResponse); err != nil {
		d.responseErr = err
		return p
	}
	p.RecommendationResponse, p.RecommendationResponseReason = r.Response, r.Reason
	return p
}

func (d *decider) checkRecommendationResponse(p flagResolved, r RecommendationResponse) error {
	if err := r.Check(); err != nil {
		return err
	}
	f := d.s.Flags[p.FlagID]
	if f == nil {
		return errUnknown("flag", p.FlagID)
	}
	if d.actor != f.Owner {
		return fail(CodeConflict, "only %s, the owner of ask %s, can record a recommendation_response; settle it without one", f.Owner, f.ID)
	}
	rec := d.s.currentRecommendation(f, d.now)
	if rec == nil || p.Recommendation != rec.ID {
		return fail(CodeConflict, "ask %s has no current recommendation, so it takes no recommendation_response; settle it without one", f.ID)
	}
	if !rec.shownTo(f.Owner) {
		return fail(CodeConflict, "recommendation %s was not shown to %s, the owner of ask %s, so the ask takes no recommendation_response; settle it without one", rec.ID, f.Owner, f.ID)
	}
	if rec.Abstain {
		return fail(CodeConflict, "recommendation %s is an abstention, so ask %s takes no recommendation_response; settle it without one", rec.ID, f.ID)
	}
	decision, decided := d.personDecision(f, p)
	if !decided {
		return fail(CodeConflict, "ask %s closes without a person's decision, so it takes no recommendation_response", f.ID)
	}
	same := decision != "" && decision == rec.Choice
	if rec.Choice == "" {
		same = p.Answer == rec.Answer
	}
	switch {
	case r.Response == RecommendationRejected && same:
		return fail(CodeConflict, "the decision on ask %s takes recommendation %s unchanged, so it is not rejected; record accepted_unchanged or edited", f.ID, rec.ID)
	case r.Response == RecommendationAcceptedUnchanged && !same:
		return fail(CodeConflict, "the decision on ask %s differs from recommendation %s, so it is not accepted_unchanged; record edited or rejected", f.ID, rec.ID)
	case r.Response == RecommendationEdited && rec.Choice != "" && !same:
		return fail(CodeConflict, "the decision on ask %s takes a different choice from recommendation %s (%s), so it is rejected, not edited", f.ID, rec.ID, rec.Choice)
	case r.Response == RecommendationEdited && rec.Choice == "" && same:
		return fail(CodeConflict, "the answer to ask %s is recommendation %s unchanged, so it is not edited; record accepted_unchanged", f.ID, rec.ID)
	}
	return nil
}

// recommendationResponseOutcome refuses a command that carried an explicit response it could not record.
func (d *decider) recommendationResponseOutcome() error {
	switch {
	case d.response == nil:
		return nil
	case d.responseErr != nil:
		return d.responseErr
	case !d.responseLinked:
		return fail(CodeConflict, "this command did not settle ask %s, so it takes no recommendation_response", d.response.flagID)
	}
	return nil
}
