package climcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpResolution struct {
	FlagID                       string `json:"flag_id"`
	Answer                       string `json:"answer"`
	Recommendation               string `json:"recommendation"`
	RecommendationDecision       string `json:"recommendation_decision"`
	RecommendationResponse       string `json:"recommendation_response"`
	RecommendationResponseReason string `json:"recommendation_response_reason"`
}

func resolutionOf(t *testing.T, engine *flow.Engine, flag string) (mcpResolution, map[string]json.RawMessage, bool) {
	t.Helper()
	for _, event := range engine.EventsAfter(0, 0) {
		if event.Type != flow.EvFlagResolved {
			continue
		}
		var got mcpResolution
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(event.Data, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(event.Data, &fields); err != nil {
			t.Fatal(err)
		}
		if got.FlagID == flag {
			return got, fields, true
		}
	}
	return mcpResolution{}, nil, false
}

func shownAnswerAsk(t *testing.T, mode string) (clienv.WriteScenario, string) {
	t.Helper()
	scenario := clienv.WriteFixture(t, "answer_ask")
	flag := scenario.Target
	result, err := scenario.Engine.SetWorkstreamRecommendation(t.Context(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode})
	clienv.MustWrite(t, result, err)
	result, err = scenario.Engine.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Answer: "CSV", Reason: "every consumer already reads CSV", Advisor: "format-advisor"})
	clienv.MustWrite(t, result, err)
	return scenario, flag
}

func TestMCPAnswerAskRecordsTheExplicitRecommendationResponse(t *testing.T) {
	for name, tc := range map[string]struct {
		answer, edit, response, reason, want string
	}{
		"accepted unchanged": {answer: "CSV", response: flow.RecommendationAcceptedUnchanged, want: "CSV"},
		"edited in the confirmation form": {answer: "CSV", edit: "CSV with a header row", response: flow.RecommendationEdited,
			reason: "the importer needs headers", want: "CSV with a header row"},
		"rejected": {answer: "JSON", response: flow.RecommendationRejected, reason: "the new consumer reads JSON", want: "JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			scenario, flag := shownAnswerAsk(t, flow.RecommendationShow)
			var messages []string
			owner := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{
				Elicit: func(ctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					messages = append(messages, request.Params.Message)
					content := map[string]any{"confirm": true}
					if tc.edit != "" {
						content["answer"] = tc.edit
					}
					return &mcp.ElicitResult{Action: "accept", Content: content}, nil
				}}, clienv.MCPArgs("pat", "--write")...)
			if inbox := owner.OK("my_inbox", nil, nil); !strings.Contains(inbox, "format-advisor") {
				t.Fatalf("my_inbox did not show the recommendation: %s", inbox)
			}
			args := map[string]any{"ask_id": flag, "answer": tc.answer, "recommendation_response": tc.response}
			if tc.reason != "" {
				args["recommendation_response_reason"] = tc.reason
			}
			owner.OK("answer_ask", args, nil)
			last := messages[len(messages)-1]
			if !strings.Contains(last, "Response to the recommendation: "+tc.response) || (tc.reason != "" && !strings.Contains(last, tc.reason)) {
				t.Fatalf("confirmation %q does not name the response", last)
			}
			got, _, ok := resolutionOf(t, scenario.Engine, flag)
			want := mcpResolution{FlagID: flag, Answer: tc.want, Recommendation: flag + ".r1", RecommendationDecision: flow.RecommendationNotCompared,
				RecommendationResponse: tc.response, RecommendationResponseReason: tc.reason}
			if !ok || got != want {
				t.Fatalf("flag_resolved = %+v", got)
			}
			if owner.Close() != 0 {
				t.Fatal(owner.Stderr.String())
			}
		})
	}
}

func TestMCPAnswerAskWithoutAResponseRecordsNone(t *testing.T) {
	scenario, flag := shownAnswerAsk(t, flow.RecommendationShow)
	owner := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, clienv.MCPArgs("pat", "--write")...)
	owner.OK("my_inbox", nil, nil)
	owner.OK("answer_ask", map[string]any{"ask_id": flag, "answer": "CSV"}, nil)
	got, fields, ok := resolutionOf(t, scenario.Engine, flag)
	if !ok || got.Recommendation != flag+".r1" {
		t.Fatalf("flag_resolved = %+v", got)
	}
	for _, field := range []string{"recommendation_response", "recommendation_response_reason"} {
		if _, recorded := fields[field]; recorded {
			t.Fatalf("an answer with no explicit response recorded %s", field)
		}
	}
	if owner.Close() != 0 {
		t.Fatal(owner.Stderr.String())
	}
}

func TestMCPAnswerAskRefusesAResponseItCannotRecord(t *testing.T) {
	t.Run("not shown in record mode", func(t *testing.T) {
		scenario, flag := shownAnswerAsk(t, flow.RecommendationRecord)
		owner := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, clienv.MCPArgs("pat", "--write")...)
		owner.OK("my_inbox", nil, nil)
		owner.Fails("answer_ask", map[string]any{"ask_id": flag, "answer": "CSV", "recommendation_response": flow.RecommendationAcceptedUnchanged}, "was not shown to pat")
		if _, _, ok := resolutionOf(t, scenario.Engine, flag); ok {
			t.Fatal("a refused response settled the ask")
		}
		if owner.Close() != 0 {
			t.Fatal(owner.Stderr.String())
		}
	})
	t.Run("an unknown response", func(t *testing.T) {
		scenario, flag := shownAnswerAsk(t, flow.RecommendationShow)
		owner := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, clienv.MCPArgs("pat", "--write")...)
		owner.Fails("answer_ask", map[string]any{"ask_id": flag, "answer": "CSV", "recommendation_response": "agree"}, "must be one of accepted_unchanged, edited, rejected")
		if owner.Close() != 0 {
			t.Fatal(owner.Stderr.String())
		}
	})
}
