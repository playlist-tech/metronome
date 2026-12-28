package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func acceptRecommendation(t *testing.T, handler http.Handler, actor, flag, requestID, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1/flags/"+flag+"/accept-recommendation", strings.NewReader(body))
	req.Header.Set(api.HeaderActor, actor)
	if requestID != "" {
		req.Header.Set(api.HeaderRequestID, requestID)
	}
	handler.ServeHTTP(rec, req)
	return rec
}

func (s *receiptServer) flagOpen() (open bool) {
	s.eng.View(func(state *flow.State) { open = state.Flags[s.flag] != nil && !state.Flags[s.flag].Closed })
	return open
}

func TestAcceptRecommendationRouteSettlesTheAskInShowMode(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	if rec := s.do("GET", "pat", "/v1/inbox/pat", ""); rec.Code != http.StatusOK {
		t.Fatalf("inbox: %d %s", rec.Code, rec.Body)
	}
	first := acceptRecommendation(t, s.handler, "pat", s.flag, "accept-1", `{"recommendation":"`+s.flag+`.r1"}`)
	if first.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", first.Code, first.Body)
	}
	got := s.exportedResolution()
	if got["recommendation"] != s.flag+".r1" || got["recommendation_decision"] != flow.RecommendationEqual ||
		got["recommendation_response"] != flow.RecommendationAcceptedUnchanged || got["recommendation_shown"] != true {
		t.Fatalf("%v", got)
	}
	if s.flagOpen() {
		t.Fatal("the accepted ask is still open")
	}
	again := acceptRecommendation(t, s.handler, "pat", s.flag, "accept-1", `{"recommendation":"`+s.flag+`.r1"}`)
	var firstResult, againResult flow.Result
	if err := json.Unmarshal(first.Body.Bytes(), &firstResult); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(again.Body.Bytes(), &againResult); err != nil {
		t.Fatal(err)
	}
	if again.Code != http.StatusOK || !againResult.Duplicate || len(againResult.Events) != len(firstResult.Events) || againResult.Events[0].Seq != firstResult.Events[0].Seq {
		t.Fatalf("retry: %d %s", again.Code, again.Body)
	}
}

func TestAcceptRecommendationRouteRefusals(t *testing.T) {
	must := func(t *testing.T) func(flow.Result, error) { return boardRequireResult(t) }
	for name, tc := range map[string]struct {
		mode, actor string
		after       func(t *testing.T, s *receiptServer)
		want        string
	}{
		"off mode": {flow.RecommendationShow, "pat", func(t *testing.T, s *receiptServer) {
			mode := flow.RecommendationOff
			must(t)(s.eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
		}, "recommendation.mode off"},
		"record mode": {flow.RecommendationRecord, "pat", nil, "recommendation.mode record"},
		"a stale recommendation": {flow.RecommendationShow, "sam", func(t *testing.T, s *receiptServer) {
			must(t)(s.eng.SetOwner(t.Context(), "pat", "", "I1", "sam"))
		}, "is stale"},
		"an abstention": {flow.RecommendationShow, "pat", func(t *testing.T, s *receiptServer) {
			must(t)(s.eng.AttachRecommendation(t.Context(), "operator", "", s.flag, flow.RecommendationRequest{Owner: "pat", Abstain: true, Reason: "no deploy logs", Advisor: "deploy-advisor"}))
			s.do("GET", "pat", "/v1/inbox/pat", "")
		}, "is an abstention"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newReceiptServer(t, tc.mode)
			s.do("GET", "pat", "/v1/inbox/pat", "")
			if tc.after != nil {
				tc.after(t, s)
			}
			rec := acceptRecommendation(t, s.handler, tc.actor, s.flag, "", `{}`)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("accept: %d %s", rec.Code, rec.Body)
			}
			if !s.flagOpen() {
				t.Fatal("a refused accept settled the ask")
			}
		})
	}
	t.Run("an approval the owner could not give by hand", func(t *testing.T) {
		eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), nil)
		if err != nil {
			t.Fatal(err)
		}
		ok := must(t)
		mode := flow.RecommendationShow
		ok(eng.SyncBacklog(t.Context(), "operator", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat", PredictedTier: new(2)}}))
		ok(eng.StartPlan(t.Context(), "pat", "", "", "I1"))
		ok(eng.ProposePlan(t.Context(), "pat", "", "I1", []flow.SliceSpec{{Title: "Example", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
		ok(eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
		var flag string
		var revision int64
		eng.View(func(state *flow.State) {
			flag, revision = state.Items["I1"].ProposalFlag, state.Items["I1"].ActionPlanRevision()
		})
		ok(eng.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", ProposalRevision: revision, Choice: flow.RecommendationApprove, Reason: "small and covered", Advisor: "plan-advisor"}))
		handler := api.Handler(eng)
		inbox := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/v1/inbox/pat", nil)
		req.Header.Set(api.HeaderActor, "pat")
		handler.ServeHTTP(inbox, req)
		rec := acceptRecommendation(t, handler, "pat", flag, "", `{}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "could not approve it by hand") {
			t.Fatalf("accept: %d %s", rec.Code, rec.Body)
		}
		eng.View(func(state *flow.State) {
			if state.Items["I1"].Status != flow.ItemPlanning || state.Flags[flag].Closed {
				t.Fatal("the proposer approved their own plan")
			}
		})
	})
}
