package climcp_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestMCPInboxShowsTheAdvisoryRecommendationOnlyInShowMode(t *testing.T) {
	scenario := clienv.WriteFixture(t, "answer_ask")
	flag := scenario.Target
	mode := func(mode string) {
		result, err := scenario.Engine.SetWorkstreamRecommendation(t.Context(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode})
		clienv.MustWrite(t, result, err)
	}
	attach := func(edit func(*flow.RecommendationRequest)) {
		req := flow.RecommendationRequest{Owner: "pat", Reason: "every consumer already reads CSV", Advisor: "format-advisor", RunRef: "run-3", Integrity: `{"sig":"opaque"}`}
		edit(&req)
		result, err := scenario.Engine.AttachRecommendation(t.Context(), "operator", "", flag, req)
		clienv.MustWrite(t, result, err)
	}
	owner := clienv.StartMCP(t, scenario.Env.Deps(), clienv.MCPArgs("pat")...)
	type inbox struct {
		Asks []struct {
			ID                     string                       `json:"id"`
			AdvisoryRecommendation *flow.AdvisoryRecommendation `json:"advisory_recommendation"`
		} `json:"asks"`
	}
	shown := func() (*flow.AdvisoryRecommendation, string) {
		t.Helper()
		var out inbox
		raw := owner.OK("my_inbox", nil, &out)
		for _, ask := range out.Asks {
			if ask.ID == flag {
				return ask.AdvisoryRecommendation, raw
			}
		}
		t.Fatalf("my_inbox has no ask %s: %s", flag, raw)
		return nil, raw
	}

	mode(flow.RecommendationRecord)
	attach(func(r *flow.RecommendationRequest) { r.Answer = "CSV" })
	if rec, raw := shown(); rec != nil || strings.Contains(raw, "format-advisor") || strings.Contains(raw, "every consumer") {
		t.Fatalf("record mode showed the recommendation in my_inbox: %s", raw)
	}

	mode(flow.RecommendationShow)
	const want = `Advisory recommendation from format-advisor, run run-3 (not a decision): answer "CSV". Reason: every consumer already reads CSV`
	rec, raw := shown()
	if rec == nil || rec.Answer != "CSV" || rec.Advisor != "format-advisor" || rec.RunRef != "run-3" || rec.Reason != "every consumer already reads CSV" || rec.Text != want {
		t.Fatalf("my_inbox advisory = %+v: %s", rec, raw)
	}
	if strings.Contains(raw, "opaque") {
		t.Fatalf("my_inbox showed the integrity document: %s", raw)
	}

	attach(func(r *flow.RecommendationRequest) {
		r.Abstain, r.MissingFacts, r.Reason = true, []string{"who reads the export"}, "the consumers are unknown"
	})
	rec, raw = shown()
	if rec == nil || !rec.Abstain || len(rec.MissingFacts) != 1 || rec.MissingFacts[0] != "who reads the export" ||
		rec.Text != "Advisory abstention from format-advisor, run run-3 (not a decision): no recommendation. Reason: the consumers are unknown. Missing facts: who reads the export" ||
		strings.Contains(raw, "every consumer") {
		t.Fatalf("my_inbox advisory = %+v: %s", rec, raw)
	}

	attach(func(r *flow.RecommendationRequest) { r.Answer = "JSON" })
	if rec, raw := shown(); rec == nil || rec.Abstain || rec.Answer != "JSON" || strings.Contains(raw, "who reads the export") {
		t.Fatalf("my_inbox showed the superseded abstention: %s", raw)
	}

	mode(flow.RecommendationRecord)
	if rec, raw := shown(); rec != nil || strings.Contains(raw, "format-advisor") {
		t.Fatalf("record mode showed the recommendation in my_inbox: %s", raw)
	}
	if owner.Close() != 0 {
		t.Fatal(owner.Stderr.String())
	}
}
