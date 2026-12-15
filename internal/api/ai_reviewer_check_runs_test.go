package api_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamAIReviewerCheckRunsAPI(t *testing.T) {
	server := testServer(t, store.NewMemory())
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	path := "/v1/workstreams/default/review"
	body := map[string]bool{"ai_reviewer_check_runs": true}
	if err := client.Post(t.Context(), path, "", body, nil); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatal(err)
	}
	client.Actor = "operator"
	var result flow.Result
	if err := client.Post(t.Context(), path, "", body, &result); err != nil || len(result.Events) != 1 || !strings.Contains(string(result.Events[0].Data), `"ai_reviewer_check_runs":true`) {
		t.Fatal(result, err)
	}
	var board api.Board
	if err := client.Get(t.Context(), "/v1/board", &board); err != nil || !board.Workstreams[0].Review.AIReviewerCheckRuns {
		t.Fatal(board.Workstreams, err)
	}
}
