package clirun_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func shownRecommendationEnv(t *testing.T, mode string) (*clienv.Env, *flow.Engine, string) {
	t.Helper()
	e, eng := clienv.NewWriteEnv(t)
	tier := 2
	item := flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", Criteria: []string{"Records exported"}, PredictedTier: &tier}
	e.OK("pat", "backlog", "sync", e.File("items.json", api.BacklogRequest{Items: []flow.BacklogItem{item}}))
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	check(eng.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which format?", "pat"))
	check(eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	check(eng.AttachRecommendation(t.Context(), "operator", "", "F1", flow.RecommendationRequest{Owner: "pat", Answer: "CSV", Reason: "every consumer reads CSV", Advisor: "format-advisor"}))
	return e, eng, "F1"
}

func cliResolution(t *testing.T, eng *flow.Engine, flag string) map[string]any {
	t.Helper()
	for _, event := range eng.EventsAfter(0, 0) {
		if event.Type != flow.EvFlagResolved {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data["flag_id"] == flag {
			return data
		}
	}
	return nil
}

func TestAnswerRecordsTheExplicitRecommendationResponse(t *testing.T) {
	for name, tc := range map[string]struct {
		args     []string
		response string
		reason   string
	}{
		"accepted unchanged": {[]string{"--recommendation-response", "accepted_unchanged", "F1", "CSV"}, flow.RecommendationAcceptedUnchanged, ""},
		"edited":             {[]string{"--recommendation-response", "edited", "--response-reason", "the importer needs headers", "F1", "CSV with a header row"}, flow.RecommendationEdited, "the importer needs headers"},
		"rejected":           {[]string{"--recommendation-response=rejected", "--response-reason=the new consumer reads JSON", "F1", "JSON"}, flow.RecommendationRejected, "the new consumer reads JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			e, eng, flag := shownRecommendationEnv(t, flow.RecommendationShow)
			if inbox := e.OK("pat", "inbox", "pat"); !strings.Contains(inbox, "format-advisor") {
				t.Fatalf("the inbox did not show the recommendation: %s", inbox)
			}
			e.OK("pat", append([]string{"answer"}, tc.args...)...)
			got := cliResolution(t, eng, flag)
			if got == nil || got["recommendation"] != flag+".r1" || got["recommendation_decision"] != flow.RecommendationNotCompared || got["recommendation_response"] != tc.response {
				t.Fatalf("flag_resolved = %v", got)
			}
			if reason, _ := got["recommendation_response_reason"].(string); reason != tc.reason {
				t.Fatalf("reason = %q", reason)
			}
		})
	}
}

func TestAnswerWithoutAResponseRecordsNone(t *testing.T) {
	e, eng, flag := shownRecommendationEnv(t, flow.RecommendationShow)
	e.OK("pat", "inbox", "pat")
	e.OK("pat", "answer", flag, "CSV")
	got := cliResolution(t, eng, flag)
	if got == nil || got["recommendation"] != flag+".r1" {
		t.Fatalf("flag_resolved = %v", got)
	}
	for _, field := range []string{"recommendation_response", "recommendation_response_reason"} {
		if _, ok := got[field]; ok {
			t.Fatalf("an answer with no explicit response recorded %s: %v", field, got)
		}
	}
}

func TestAnswerRefusesAResponseItCannotRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		mode string
		args []string
		want string
	}{
		"not shown in record mode":         {flow.RecommendationRecord, []string{"--recommendation-response", "accepted_unchanged", "F1", "CSV"}, "was not shown to pat"},
		"accepted with a different answer": {flow.RecommendationShow, []string{"--recommendation-response", "accepted_unchanged", "F1", "JSON"}, "not accepted_unchanged"},
		"an unknown response":              {flow.RecommendationShow, []string{"--recommendation-response", "agree", "F1", "CSV"}, "must be one of accepted_unchanged, edited, rejected"},
		"a reason without a response":      {flow.RecommendationShow, []string{"--response-reason", "because", "F1", "CSV"}, "needs a recommendation_response"},
	} {
		t.Run(name, func(t *testing.T) {
			e, eng, flag := shownRecommendationEnv(t, tc.mode)
			e.OK("pat", "inbox", "pat")
			out, code := e.Run("pat", append([]string{"answer"}, tc.args...)...)
			if code == 0 || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d: %s", code, out)
			}
			if got := cliResolution(t, eng, flag); got != nil {
				t.Fatalf("a refused response settled the ask: %v", got)
			}
		})
	}
}
