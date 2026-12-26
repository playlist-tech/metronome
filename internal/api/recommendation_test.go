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

func TestRecommendationRoute(t *testing.T) {
	eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
	handler := api.Handler(eng)
	post := func(actor, key, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set(api.HeaderActor, actor)
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set(api.HeaderRequestID, key)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	path := "/v1/flags/" + flag + "/recommendation"
	body := `{"owner":"pat","criteria_revision":0,"choice":"revert","reason":"the schema change is not backwards compatible","confidence":0.7,"advisor":"deploy-advisor","run_ref":"run-9","integrity":"{\"sig\":  \"opaque\"}"}`
	if rec := post("operator", "", path, body); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "recommendation.mode off") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post("pat", "", "/v1/workstreams/default/recommendation", `{"mode":"record"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("a non-owner changed the setting: %d %s", rec.Code, rec.Body)
	}
	if rec := post("operator", "", "/v1/workstreams/default/recommendation", `{"mode":"loud"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post("operator", "", "/v1/workstreams/default/recommendation", `{"mode":"record"}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post("stranger", "", path, body); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "who may attach") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post("operator", "", path, `{"owner":"pat","criteria_revision":0,"choice":"merge","reason":"x","advisor":"x"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "does not offer the choice") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post("operator", "", path, `{"owner":"pat","criteria_revision":0,"choice":"revert","reason":"x","advisor":"x","unknown":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown field was accepted: %d %s", rec.Code, rec.Body)
	}
	first := post("operator", "advice-1", path, body)
	if first.Code != http.StatusOK {
		t.Fatalf("%d %s", first.Code, first.Body)
	}
	retry := post("operator", "advice-1", path, body)
	var original, again flow.Result
	if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &again); err != nil || retry.Code != http.StatusOK || !again.Duplicate || len(again.Events) != 1 || again.Events[0].ID != original.Events[0].ID {
		t.Fatalf("%d %s", retry.Code, retry.Body)
	}
	if rec := post("operator", "advice-1", path, strings.Replace(body, "revert", "drop", 1)); rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := post("pat", "", "/v1/flags/"+flag+"/resolve", `{"choice":"revert","answer":"roll back"}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	board := httptest.NewRecorder()
	boardReq := httptest.NewRequest("GET", "/v1/board", nil)
	boardReq.Header.Set(api.HeaderActor, "pat")
	handler.ServeHTTP(board, boardReq)
	if board.Code != http.StatusOK || strings.Contains(board.Body.String(), "backwards compatible") || strings.Contains(board.Body.String(), "deploy-advisor") {
		t.Fatalf("record mode showed the recommendation on the board: %d", board.Code)
	}
	events := httptest.NewRecorder()
	eventsReq := httptest.NewRequest("GET", "/v1/events", nil)
	eventsReq.Header.Set(api.HeaderActor, "operator")
	handler.ServeHTTP(events, eventsReq)
	var log []flow.Event
	if err := json.Unmarshal(events.Body.Bytes(), &log); err != nil {
		t.Fatal(err)
	}
	var attached, resolved map[string]any
	for _, event := range log {
		switch event.Type {
		case flow.EvRecommendationAttached:
			if err := json.Unmarshal(event.Data, &attached); err != nil {
				t.Fatal(err)
			}
		case flow.EvFlagResolved:
			var data map[string]any
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatal(err)
			}
			if data["flag_id"] == flag {
				resolved = data
			}
		}
	}
	if attached["id"] != flag+".r1" || attached["flag_id"] != flag || attached["integrity"] != `{"sig":  "opaque"}` || attached["confidence"] != 0.7 || attached["run_ref"] != "run-9" {
		t.Fatalf("%v", attached)
	}
	if resolved["recommendation"] != attached["id"] || resolved["recommendation_display"] != "record" || resolved["recommendation_decision"] != "equal" {
		t.Fatalf("%v", resolved)
	}
}
