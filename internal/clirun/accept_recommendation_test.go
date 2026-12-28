package clirun_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestAcceptRecommendationSettlesTheAskWithTheShownRecommendation(t *testing.T) {
	e, eng, flag := shownRecommendationEnv(t, flow.RecommendationShow)
	if inbox := e.OK("pat", "inbox", "pat"); !strings.Contains(inbox, "format-advisor") {
		t.Fatalf("the inbox did not show the recommendation: %s", inbox)
	}
	e.OK("pat", "accept-recommendation", "--recommendation", flag+".r1", flag)
	got := cliResolution(t, eng, flag)
	if got == nil || got["answer"] != "CSV" || got["recommendation"] != flag+".r1" || got["recommendation_decision"] != flow.RecommendationNotCompared ||
		got["recommendation_response"] != flow.RecommendationAcceptedUnchanged || got["recommendation_shown"] != true {
		t.Fatalf("flag_resolved = %v", got)
	}
}

func TestAcceptRecommendationRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		mode   string
		before func(t *testing.T, e *clienv.Env, eng *flow.Engine, flag string)
		actor  string
		want   string
	}{
		"off mode": {mode: flow.RecommendationShow, before: func(t *testing.T, e *clienv.Env, eng *flow.Engine, flag string) {
			mode := flow.RecommendationOff
			result, err := eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode})
			clienv.MustWrite(t, result, err)
		}, want: "recommendation.mode off"},
		"record mode": {mode: flow.RecommendationRecord, want: "recommendation.mode record"},
		"a stale recommendation": {mode: flow.RecommendationShow, before: func(t *testing.T, e *clienv.Env, eng *flow.Engine, flag string) {
			e.OK("pat", "owner", "I1", "sam")
		}, actor: "sam", want: "is stale"},
		"an abstention": {mode: flow.RecommendationShow, before: func(t *testing.T, e *clienv.Env, eng *flow.Engine, flag string) {
			result, err := eng.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Abstain: true, Reason: "no consumer list", Advisor: "format-advisor"})
			clienv.MustWrite(t, result, err)
			e.OK("pat", "inbox", "pat")
		}, want: "is an abstention"},
	} {
		t.Run(name, func(t *testing.T) {
			e, eng, flag := shownRecommendationEnv(t, tc.mode)
			e.OK("pat", "inbox", "pat")
			if tc.before != nil {
				tc.before(t, e, eng, flag)
			}
			actor := tc.actor
			if actor == "" {
				actor = "pat"
			}
			out, code := e.Run(actor, "accept-recommendation", flag)
			if code == 0 || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d: %s", code, out)
			}
			if got := cliResolution(t, eng, flag); got != nil {
				t.Fatalf("a refused accept settled the ask: %v", got)
			}
		})
	}
}

func TestAcceptRecommendationNeedsAFlag(t *testing.T) {
	e, _, _ := shownRecommendationEnv(t, flow.RecommendationShow)
	if out, code := e.Run("pat", "accept-recommendation"); code == 0 || !strings.Contains(out, "usage: accept-recommendation") {
		t.Fatalf("exit %d: %s", code, out)
	}
}
