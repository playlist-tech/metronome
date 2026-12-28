package climcp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPAcceptRecommendationSettlesTheAskAfterConfirmation(t *testing.T) {
	scenario, flag := shownAnswerAsk(t, flow.RecommendationShow)
	var messages []string
	owner := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{
		Elicit: func(ctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			messages = append(messages, request.Params.Message)
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
		}}, clienv.MCPArgs("pat", "--write")...)
	if inbox := owner.OK("my_inbox", nil, nil); !strings.Contains(inbox, "format-advisor") {
		t.Fatalf("my_inbox did not show the recommendation: %s", inbox)
	}
	var out map[string]any
	owner.OK("accept_recommendation", map[string]any{"ask_id": flag}, &out)
	if out["status"] != "accepted" || out["changed"] != true {
		t.Fatalf("result = %v", out)
	}
	if len(messages) == 0 || !strings.Contains(messages[len(messages)-1], "Accept recommendation "+flag+".r1 on ask "+flag) ||
		!strings.Contains(messages[len(messages)-1], `Answer: "CSV"`) {
		t.Fatalf("confirmation = %q", messages)
	}
	got, _, ok := resolutionOf(t, scenario.Engine, flag)
	want := mcpResolution{FlagID: flag, Answer: "CSV", Recommendation: flag + ".r1", RecommendationDecision: flow.RecommendationNotCompared,
		RecommendationResponse: flow.RecommendationAcceptedUnchanged}
	if !ok || got != want {
		t.Fatalf("flag_resolved = %+v", got)
	}
	if owner.Close() != 0 {
		t.Fatal(owner.Stderr.String())
	}
}

func TestMCPAcceptRecommendationRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		mode  string
		after func(t *testing.T, scenario clienv.WriteScenario, flag string)
		want  string
	}{
		"off mode": {flow.RecommendationShow, func(t *testing.T, scenario clienv.WriteScenario, flag string) {
			mode := flow.RecommendationOff
			result, err := scenario.Engine.SetWorkstreamRecommendation(t.Context(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode})
			clienv.MustWrite(t, result, err)
		}, "recommendation.mode off"},
		"record mode": {flow.RecommendationRecord, nil, "recommendation.mode record"},
		"a stale recommendation": {flow.RecommendationShow, func(t *testing.T, scenario clienv.WriteScenario, flag string) {
			result, err := scenario.Engine.SetOwner(t.Context(), "pat", "", "I1", "sam")
			clienv.MustWrite(t, result, err)
			result, err = scenario.Engine.SetOwner(t.Context(), "sam", "", "I1", "pat")
			clienv.MustWrite(t, result, err)
		}, "stale"},
		"an abstention": {flow.RecommendationShow, func(t *testing.T, scenario clienv.WriteScenario, flag string) {
			result, err := scenario.Engine.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Abstain: true, Reason: "no consumer list", Advisor: "format-advisor"})
			clienv.MustWrite(t, result, err)
		}, "is an abstention"},
	} {
		t.Run(name, func(t *testing.T) {
			scenario, flag := shownAnswerAsk(t, tc.mode)
			owner := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, clienv.MCPArgs("pat", "--write")...)
			owner.OK("my_inbox", nil, nil)
			if tc.after != nil {
				tc.after(t, scenario, flag)
			}
			owner.Fails("accept_recommendation", map[string]any{"ask_id": flag}, tc.want)
			if _, _, ok := resolutionOf(t, scenario.Engine, flag); ok {
				t.Fatal("a refused accept settled the ask")
			}
			if owner.Close() != 0 {
				t.Fatal(owner.Stderr.String())
			}
		})
	}
}

func TestMCPAcceptRecommendationRefusesAnApprovalTheOwnerCouldNotGive(t *testing.T) {
	scenario := clienv.WriteFixture(t, "answer_ask")
	eng := scenario.Engine
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	mode := flow.RecommendationShow
	check(eng.StartPlan(t.Context(), "pat", "", "", "I1"))
	check(eng.ProposePlan(t.Context(), "pat", "", "I1", clienv.WriteSpec, ""))
	check(eng.SetWorkstreamRecommendation(t.Context(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode}))
	var flag string
	var revision int64
	eng.View(func(state *flow.State) {
		flag, revision = state.Items["I1"].ProposalFlag, state.Items["I1"].ActionPlanRevision()
	})
	check(eng.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", ProposalRevision: revision, Choice: flow.RecommendationApprove, Reason: "small and covered", Advisor: "plan-advisor"}))
	owner := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, clienv.MCPArgs("pat", "--write")...)
	owner.OK("my_inbox", nil, nil)
	owner.Fails("accept_recommendation", map[string]any{"ask_id": flag}, "could not approve it by hand")
	eng.View(func(state *flow.State) {
		if state.Items["I1"].Status != flow.ItemPlanning || state.Flags[flag].Closed {
			t.Fatal("the proposer approved their own plan")
		}
	})
	if owner.Close() != 0 {
		t.Fatal(owner.Stderr.String())
	}
}
