package instance

import (
	"strings"
	"testing"
)

func TestAIReviewerCheckRunsInstanceConfig(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"review":{"ai_reviewer_check_runs":true}},"workstreams":[{"name":"example","review":{"ai_reviewer_check_runs":false}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if review := cfg.Workstreams[0].Review; review == nil || review.AIReviewerCheckRuns == nil || *review.AIReviewerCheckRuns {
		t.Fatal(review)
	}
	if review := cfg.WorkstreamDefaults.Review; review == nil || review.AIReviewerCheckRuns == nil || !*review.AIReviewerCheckRuns {
		t.Fatal(review)
	}
	if _, err := Parse(strings.NewReader(`{"version":1,"workstreams":[{"name":"example","review":{"ai_reviewer_check_runs":"on"}}]}`)); err == nil {
		t.Fatal("accepted a non-boolean ai_reviewer_check_runs")
	}
}
