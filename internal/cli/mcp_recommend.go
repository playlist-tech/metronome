package cli

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

type attachRecommendationInput struct {
	AskID            string   `json:"ask_id"`
	Owner            string   `json:"owner" jsonschema:"the ask's current owner, whom the recommendation was prepared for"`
	CriteriaRevision int64    `json:"criteria_revision" jsonschema:"the criteria revision of the ask's item or slice that was assessed"`
	ProposalRevision int64    `json:"proposal_revision,omitempty" jsonschema:"plan or amend approval asks only: the plan revision that was assessed"`
	Choice           string   `json:"choice,omitempty" jsonschema:"one of the choices the ask offers; plan and amend approvals offer approve and send-back"`
	Answer           string   `json:"answer,omitempty" jsonschema:"a free-text answer, for asks that offer no fixed choices"`
	Abstain          bool     `json:"abstain,omitempty" jsonschema:"recommend nothing; give the reason and the missing facts"`
	MissingFacts     []string `json:"missing_facts,omitempty"`
	Reason           string   `json:"reason"`
	Confidence       *float64 `json:"confidence,omitempty" jsonschema:"optional, from 0 to 1"`
	Advisor          string   `json:"advisor"`
	RunRef           string   `json:"run_ref,omitempty"`
	Integrity        string   `json:"integrity,omitempty" jsonschema:"an optional opaque integrity document, stored and returned verbatim"`
}

func (input attachRecommendationInput) request() flow.RecommendationRequest {
	return flow.RecommendationRequest{
		Owner: input.Owner, CriteriaRevision: input.CriteriaRevision, ProposalRevision: input.ProposalRevision,
		Choice: input.Choice, Answer: input.Answer, Abstain: input.Abstain, MissingFacts: input.MissingFacts,
		Reason: input.Reason, Confidence: input.Confidence, Advisor: input.Advisor, RunRef: input.RunRef, Integrity: input.Integrity,
	}
}

type recommendationPin struct {
	FlagID  string
	Request flow.RecommendationRequest
}

func prepareRecommendation(ctx context.Context, client api.Client, _ string, input attachRecommendationInput) (confirmation[recommendationPin], error) {
	if strings.TrimSpace(input.AskID) == "" {
		return confirmation[recommendationPin]{}, fmt.Errorf("ask_id is required")
	}
	var board api.Board
	if err := client.Get(ctx, "/v1/board", &board); err != nil {
		return confirmation[recommendationPin]{}, err
	}
	var flag *flow.Flag
	for index := range board.Flags {
		if board.Flags[index].ID == input.AskID && !board.Flags[index].Closed {
			flag = &board.Flags[index]
		}
	}
	if flag == nil {
		return confirmation[recommendationPin]{}, fmt.Errorf("ask %s is not open", input.AskID)
	}
	req := input.request()
	var message strings.Builder
	fmt.Fprintf(&message, "Attach an advisory recommendation to ask %s?\nQuestion: %q\nPrepared for: %s\nCriteria revision: %d", flag.ID, flag.Question, req.Owner, req.CriteriaRevision)
	if req.ProposalRevision != 0 {
		fmt.Fprintf(&message, "\nPlan revision: %d", req.ProposalRevision)
	}
	switch {
	case req.Abstain:
		fmt.Fprintf(&message, "\nRecommendation: abstain\nMissing facts: %q", req.MissingFacts)
	case req.Choice != "":
		fmt.Fprintf(&message, "\nRecommendation: %s", req.Choice)
	default:
		fmt.Fprintf(&message, "\nRecommended answer: %q", req.Answer)
	}
	fmt.Fprintf(&message, "\nReason: %q\nAdvisor: %s", req.Reason, req.Advisor)
	if req.RunRef != "" {
		fmt.Fprintf(&message, " (%s)", req.RunRef)
	}
	message.WriteString("\nThe recommendation is advisory: it never answers the ask.")
	return confirmation[recommendationPin]{pin: recommendationPin{FlagID: flag.ID, Request: req}, message: message.String()}, nil
}

func commitRecommendation(ctx context.Context, client api.Client, _ string, pin recommendationPin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/flags/"+url.PathEscape(pin.FlagID)+"/recommendation", nonce, pin.Request, "recommendation_attached")
}
