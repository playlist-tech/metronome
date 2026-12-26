package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestInboxShowsTheAdvisoryRecommendationOnlyInShowMode(t *testing.T) {
	e, eng, flag := failedDeployEnv(t)
	attach := func(edit func(*flow.RecommendationRequest)) {
		req := flow.RecommendationRequest{Owner: "pat", Reason: "the schema change is\nnot backwards compatible", Advisor: "deploy-advisor", RunRef: "run-9", Integrity: `{"sig":"opaque"}`}
		edit(&req)
		result, err := eng.AttachRecommendation(t.Context(), "operator", "", flag, req)
		clienv.MustWrite(t, result, err)
	}
	row := func() string {
		t.Helper()
		for line := range strings.SplitSeq(e.OK("pat", "inbox", "pat"), "\n") {
			if strings.HasPrefix(line, flag+" ") {
				return line
			}
		}
		t.Fatalf("the inbox has no row for %s", flag)
		return ""
	}

	e.OK("operator", "workstream", "set", "default", "--recommendation", "record")
	attach(func(r *flow.RecommendationRequest) { r.Choice = flow.DeployChoiceRevert })
	if line := row(); strings.Contains(line, "deploy-advisor") || strings.Contains(line, "backwards compatible") || strings.Contains(line, "Advisory") {
		t.Fatalf("record mode showed the recommendation in the inbox: %s", line)
	}

	e.OK("operator", "workstream", "set", "default", "--recommendation", "show")
	const want = ` | Advisory recommendation from deploy-advisor, run run-9 (not a decision): choose "revert". Reason: the schema change is not backwards compatible`
	if line := row(); !strings.HasSuffix(line, want) || strings.Contains(line, "opaque") {
		t.Fatalf("inbox row = %q, want it to end with %q", line, want)
	}

	attach(func(r *flow.RecommendationRequest) {
		r.Abstain, r.MissingFacts, r.Reason = true, []string{"pipeline logs", "schema diff"}, "cannot read the pipeline"
	})
	const abstention = ` | Advisory abstention from deploy-advisor, run run-9 (not a decision): no recommendation. Reason: cannot read the pipeline. Missing facts: pipeline logs; schema diff`
	if line := row(); !strings.HasSuffix(line, abstention) || strings.Contains(line, "backwards compatible") {
		t.Fatalf("inbox row = %q, want it to end with %q", line, abstention)
	}

	attach(func(r *flow.RecommendationRequest) { r.Choice = flow.DeployChoiceRunAgain })
	if line := row(); strings.Contains(line, "pipeline logs") || !strings.Contains(line, `choose "run-again"`) {
		t.Fatalf("the inbox showed the superseded abstention: %s", line)
	}

	e.OK("operator", "workstream", "set", "default", "--recommendation", "record")
	if line := row(); strings.Contains(line, "deploy-advisor") || strings.Contains(line, "Advisory") {
		t.Fatalf("record mode showed the recommendation in the inbox: %s", line)
	}
}
