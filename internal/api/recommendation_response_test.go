package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func (s *receiptServer) resolve(requestID, body string) *httptest.ResponseRecorder {
	s.t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1/flags/"+s.flag+"/resolve", strings.NewReader(body))
	req.Header.Set(api.HeaderActor, "pat")
	if requestID != "" {
		req.Header.Set(api.HeaderRequestID, requestID)
	}
	s.handler.ServeHTTP(rec, req)
	return rec
}

func (s *receiptServer) exportedResolution() map[string]any {
	s.t.Helper()
	rec := s.do("GET", "pat", "/v1/events", "")
	if rec.Code != http.StatusOK {
		s.t.Fatalf("GET /v1/events: %d %s", rec.Code, rec.Body)
	}
	var events []flow.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		s.t.Fatal(err)
	}
	var out map[string]any
	for _, event := range events {
		var data map[string]any
		if event.Type != flow.EvFlagResolved {
			continue
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			s.t.Fatal(err)
		}
		if data["flag_id"] != s.flag {
			continue
		}
		if out != nil {
			s.t.Fatal("more than one flag_resolved")
		}
		out = data
	}
	if out == nil {
		s.t.Fatal("no flag_resolved exported")
	}
	return out
}

func TestResolveRouteRecordsTheExplicitRecommendationResponse(t *testing.T) {
	for name, tc := range map[string]struct {
		body, response, decision string
	}{
		"accepted unchanged": {`{"choice":"revert","answer":"roll back","recommendation_response":"accepted_unchanged"}`, flow.RecommendationAcceptedUnchanged, flow.RecommendationEqual},
		"edited": {`{"choice":"revert","answer":"roll back only the schema","recommendation_response":"edited","recommendation_response_reason":"keep the index"}`,
			flow.RecommendationEdited, flow.RecommendationEqual},
		"rejected": {`{"choice":"fix-forward","answer":"patch it","recommendation_response":"rejected","recommendation_response_reason":"keep the index"}`,
			flow.RecommendationRejected, flow.RecommendationDiffers},
		"rejected by a plain answer": {`{"answer":"try again","recommendation_response":"rejected"}`, flow.RecommendationRejected, flow.RecommendationDiffers},
	} {
		t.Run(name, func(t *testing.T) {
			s := newReceiptServer(t, flow.RecommendationShow)
			if rec := s.do("GET", "pat", "/v1/inbox/pat", ""); rec.Code != http.StatusOK {
				t.Fatalf("inbox: %d %s", rec.Code, rec.Body)
			}
			if rec := s.resolve("", tc.body); rec.Code != http.StatusOK {
				t.Fatalf("resolve: %d %s", rec.Code, rec.Body)
			}
			got := s.exportedResolution()
			if got["recommendation"] != s.flag+".r1" || got["recommendation_decision"] != tc.decision || got["recommendation_response"] != tc.response || got["recommendation_shown"] != true {
				t.Fatalf("%v", got)
			}
			var req api.AnswerRequest
			if err := json.Unmarshal([]byte(tc.body), &req); err != nil {
				t.Fatal(err)
			}
			if reason, _ := got["recommendation_response_reason"].(string); reason != req.RecommendationResponseReason {
				t.Fatalf("reason = %q", reason)
			}
		})
	}
}

func TestResolveRouteWithoutAResponseRecordsNone(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	s.do("GET", "pat", "/v1/inbox/pat", "")
	if rec := s.resolve("", `{"choice":"revert","answer":"roll back"}`); rec.Code != http.StatusOK {
		t.Fatalf("resolve: %d %s", rec.Code, rec.Body)
	}
	got := s.exportedResolution()
	if got["recommendation_decision"] != flow.RecommendationEqual {
		t.Fatalf("%v", got)
	}
	for _, field := range []string{"recommendation_response", "recommendation_response_reason"} {
		if _, ok := got[field]; ok {
			t.Fatalf("a resolution with no explicit response exported %s: %v", field, got)
		}
	}
}

func TestResolveRouteRefusesAResponseItCannotRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		mode, body, want string
		show             bool
		code             int
	}{
		"never shown to the owner": {flow.RecommendationShow, `{"choice":"revert","answer":"x","recommendation_response":"accepted_unchanged"}`, "was not shown to pat", false, http.StatusConflict},
		"record mode":              {flow.RecommendationRecord, `{"choice":"revert","answer":"x","recommendation_response":"accepted_unchanged"}`, "was not shown to pat", true, http.StatusConflict},
		"accepted with a different choice": {flow.RecommendationShow, `{"choice":"fix-forward","answer":"x","recommendation_response":"accepted_unchanged"}`,
			"not accepted_unchanged", true, http.StatusConflict},
		"an unknown response": {flow.RecommendationShow, `{"choice":"revert","answer":"x","recommendation_response":"yes"}`, "must be one of", true, http.StatusBadRequest},
		"an overlong reason": {flow.RecommendationShow, `{"choice":"fix-forward","answer":"x","recommendation_response":"rejected","recommendation_response_reason":"` + strings.Repeat("x", flow.MaxRecommendationReasonRunes+1) + `"}`,
			"longer than 2000", true, http.StatusBadRequest},
		"a reason without a response": {flow.RecommendationShow, `{"choice":"revert","answer":"x","recommendation_response_reason":"because"}`, "needs a recommendation_response", true, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			s := newReceiptServer(t, tc.mode)
			if tc.show {
				s.do("GET", "pat", "/v1/inbox/pat", "")
			}
			rec := s.resolve("", tc.body)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("resolve: %d %s", rec.Code, rec.Body)
			}
			open := false
			s.eng.View(func(state *flow.State) { open = state.Flags[s.flag] != nil && !state.Flags[s.flag].Closed })
			if !open {
				t.Fatal("a refused response settled the ask")
			}
		})
	}
}

func TestResolveRouteRetryWithAResponseReturnsTheOriginalResult(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	s.do("GET", "pat", "/v1/inbox/pat", "")
	body := `{"choice":"fix-forward","answer":"patch it","recommendation_response":"rejected","recommendation_response_reason":"keep the index"}`
	first := s.resolve("settle-1", body)
	again := s.resolve("settle-1", body)
	var firstResult, againResult struct {
		Events    []flow.Event `json:"events"`
		Duplicate bool         `json:"duplicate"`
	}
	if first.Code != http.StatusOK || again.Code != http.StatusOK {
		t.Fatalf("first %d %s, again %d %s", first.Code, first.Body, again.Code, again.Body)
	}
	if err := json.Unmarshal(first.Body.Bytes(), &firstResult); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(again.Body.Bytes(), &againResult); err != nil {
		t.Fatal(err)
	}
	if !againResult.Duplicate || len(againResult.Events) != len(firstResult.Events) || againResult.Events[0].Seq != firstResult.Events[0].Seq ||
		string(againResult.Events[0].Data) != string(firstResult.Events[0].Data) {
		t.Fatalf("first %s, again %s", first.Body, again.Body)
	}
	if got := s.exportedResolution(); got["recommendation_response"] != flow.RecommendationRejected {
		t.Fatalf("%v", got)
	}
}
