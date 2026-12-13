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

func TestRefineAPIFeedsTheBoardsRefineColumn(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CreateWorkstream(t.Context(), "pat", "", "team", flow.PartialLimits{}); err != nil {
		t.Fatal(err)
	}
	handler := api.Handler(eng)
	do := func(target, body string) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(api.HeaderActor, "pat")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	must := func(target, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := do(target, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, rec.Code, rec.Body.String())
		}
		return rec
	}
	must("/v1/workstreams/team/stages", `{"stages":["refine","plan","execute","review","release"]}`)
	must("/v1/backlog/sync", `{"workstream":"team","items":[{"ref":"ACME-1","title":"Export","owner":"pat","predicted_tier":1},{"ref":"ACME-2","title":"Import","owner":"pat","predicted_tier":1}]}`)

	var views []struct {
		Name   string         `json:"name"`
		Limits map[string]int `json:"limits"`
		Usage  map[string]int `json:"usage"`
	}
	if err := json.Unmarshal(must("/v1/workstreams", "").Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		_, listed := view.Limits["refine"]
		if listed != (view.Name == "team") {
			t.Fatalf("%s limits = %v", view.Name, view.Limits)
		}
	}

	if rec := do("/v1/plan/start", `{"workstream":"team","item_id":"I1"}`); rec.Code != http.StatusConflict {
		t.Fatalf("plan start: %d %s", rec.Code, rec.Body.String())
	}
	must("/v1/refine/starts", `{"workstream":"team","item_id":"I2"}`)
	var claimed flow.Result
	if err := json.Unmarshal(must("/v1/refine/claims", `{"runner_id":"laptop","workstream":"team","item_id":"I1"}`).Body.Bytes(), &claimed); err != nil {
		t.Fatal(err)
	}
	claim, ok := flow.RefineClaimFrom(claimed)
	if !ok {
		t.Fatalf("no refine claim in %+v", claimed)
	}

	var board api.Board
	if err := json.Unmarshal(must("/v1/board?workstream=team", "").Body.Bytes(), &board); err != nil {
		t.Fatal(err)
	}
	refining := 0
	for _, it := range board.Items {
		if it.Status == flow.ItemRefining {
			refining++
		}
	}
	if refining != 2 || len(board.RefineRuns) != 1 || board.RefineRuns[0].ID != claim.RunID || board.RefineRuns[0].Stage != flow.StageRefine {
		t.Fatalf("board: %d refining, refine runs %+v", refining, board.RefineRuns)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(must("/v1/board?workstream=team", "").Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw["items"]), `"status":"refining"`) {
		t.Fatalf("board items = %s", raw["items"])
	}

	var brief api.RefineBrief
	if err := json.Unmarshal(must("/v1/runs/"+claim.RunID+"/brief", "").Body.Bytes(), &brief); err != nil {
		t.Fatal(err)
	}
	if brief.Claim.Stage != flow.StageRefine || brief.Item.ID != "I1" || brief.Item.Tier != 1 || brief.ConfirmAbove != flow.DefaultRefineConfirmAbove {
		t.Fatalf("brief = %+v", brief)
	}
	if rec := do("/v1/runs/"+claim.RunID+"/refine", `{"outcome":"go","owner":"pat","tier":1,"surprise":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", rec.Code, rec.Body.String())
	}
	must("/v1/runs/"+claim.RunID+"/refine", `{"outcome":"go","criteria":["Exports CSV"],"owner":"pat","tier":1}`)
	board = api.Board{}
	if err := json.Unmarshal(must("/v1/board?workstream=team", "").Body.Bytes(), &board); err != nil {
		t.Fatal(err)
	}
	for _, it := range board.Items {
		if it.ID == "I1" && (it.Status != flow.ItemPlanning || !it.Refined) {
			t.Fatalf("I1 = %s", it.Status)
		}
	}
	if len(board.RefineRuns) != 0 {
		t.Fatalf("closed refine run still listed: %+v", board.RefineRuns)
	}
	must("/v1/workstreams/team/refine-confirm-above", `{"confirm_above":2}`)
}
