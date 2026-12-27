package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestBoardAndInboxShowTheCurrentRecommendationOnlyInShowMode(t *testing.T) {
	eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
	handler := api.Handler(eng)
	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set(api.HeaderActor, "pat")
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	must := boardRequireResult(t)
	mode := func(mode string) {
		must(eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	}
	attach := func(edit func(*flow.RecommendationRequest)) {
		req := flow.RecommendationRequest{Owner: "pat", Reason: "the schema change is not backwards compatible", Advisor: "deploy-advisor", RunRef: "run-9", Integrity: `{"sig":"opaque"}`}
		edit(&req)
		must(eng.AttachRecommendation(t.Context(), "operator", "", flag, req))
	}
	shown := func() (board, inbox *flow.AdvisoryRecommendation) {
		t.Helper()
		var b api.Board
		if err := json.Unmarshal([]byte(get("/v1/board")), &b); err != nil {
			t.Fatal(err)
		}
		for _, f := range b.Flags {
			if f.ID == flag {
				board = f.AdvisoryRecommendation
			}
		}
		var flags []flow.Flag
		if err := json.Unmarshal([]byte(get("/v1/inbox/pat")), &flags); err != nil {
			t.Fatal(err)
		}
		for _, f := range flags {
			if f.ID == flag {
				inbox = f.AdvisoryRecommendation
			}
		}
		return board, inbox
	}
	hidden := func(texts ...string) {
		t.Helper()
		for _, path := range []string{"/v1/board", "/v1/inbox/pat"} {
			body := get(path)
			for _, text := range append(texts, "advisory_recommendation", "opaque") {
				if strings.Contains(body, text) {
					t.Fatalf("GET %s displayed %q: %s", path, text, body)
				}
			}
		}
	}

	mode(flow.RecommendationRecord)
	attach(func(r *flow.RecommendationRequest) { r.Choice = flow.DeployChoiceRevert })
	hidden("backwards compatible", "deploy-advisor")

	mode(flow.RecommendationShow)
	const want = `Advisory recommendation from deploy-advisor, run run-9 (not a decision): choose "revert". Reason: the schema change is not backwards compatible`
	board, inbox := shown()
	if board == nil || board.ID != flag+".r1" || board.Choice != flow.DeployChoiceRevert || board.Advisor != "deploy-advisor" || board.RunRef != "run-9" || board.Text != want {
		t.Fatalf("board = %+v", board)
	}
	if inbox == nil || inbox.Text != want {
		t.Fatalf("inbox = %+v", inbox)
	}
	if body := get("/v1/board"); strings.Contains(body, "opaque") {
		t.Fatalf("the board displayed the integrity document: %s", body)
	}

	attach(func(r *flow.RecommendationRequest) {
		r.Abstain, r.MissingFacts, r.Reason = true, []string{"pipeline logs", "schema diff"}, "cannot read the pipeline"
	})
	const abstention = "Advisory abstention from deploy-advisor, run run-9 (not a decision): no recommendation. Reason: cannot read the pipeline. Missing facts: pipeline logs; schema diff"
	board, inbox = shown()
	if board == nil || !board.Abstain || !slices.Equal(board.MissingFacts, []string{"pipeline logs", "schema diff"}) || board.Text != abstention || inbox == nil || inbox.Text != abstention {
		t.Fatalf("board = %+v, inbox = %+v", board, inbox)
	}
	for _, path := range []string{"/v1/board", "/v1/inbox/pat"} {
		if body := get(path); strings.Contains(body, "backwards compatible") {
			t.Fatalf("GET %s displayed the replaced recommendation: %s", path, body)
		}
	}

	attach(func(r *flow.RecommendationRequest) { r.Choice = flow.DeployChoiceRunAgain })
	if body := get("/v1/board"); strings.Contains(body, "pipeline logs") || !strings.Contains(body, `choose \"run-again\"`) {
		t.Fatalf("the board displayed the superseded abstention: %s", body)
	}

	mode(flow.RecommendationRecord)
	hidden("deploy-advisor")

	mode(flow.RecommendationShow)
	must(eng.SetOwner(t.Context(), "pat", "", "I1", "sam"))
	hidden("deploy-advisor", "Advisory recommendation")
}
