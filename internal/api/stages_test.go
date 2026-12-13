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

func TestWorkstreamStagesAPI(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"full", "lean"} {
		if _, err := eng.CreateWorkstream(t.Context(), "pat", "", name, flow.PartialLimits{}); err != nil {
			t.Fatal(err)
		}
	}
	handler := api.Handler(eng)
	do := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(api.HeaderActor, "pat")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("POST", "/v1/workstreams/full/stages", `{"stages":["refine","plan","execute","test","review","deploy","release"],"stage_skips":[{"stage":"test","max_tier":1}]}`); rec.Code != http.StatusOK {
		t.Fatalf("set full stages: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("POST", "/v1/workstreams/lean/stages", `{"stages":["plan","execute","review"]}`); rec.Code != http.StatusOK {
		t.Fatalf("set lean stages: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("POST", "/v1/workstreams/lean/stages", `{"stages":["plan","execute","review","ship"]}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `unknown stage \"ship\"`) {
		t.Fatalf("invalid stage: %d %s", rec.Code, rec.Body.String())
	}
	rec := do("GET", "/v1/workstreams", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var views []struct {
		Name       string               `json:"name"`
		Stages     []string             `json:"stages"`
		StageSkips []flow.StageSkipRule `json:"stage_skips"`
		Limits     map[string]int       `json:"limits"`
		Usage      map[string]int       `json:"usage"`
		Sources    map[string]string    `json:"sources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for index, view := range views {
		got[view.Name] = index
	}
	def, full, lean := views[got["default"]], views[got["full"]], views[got["lean"]]
	if strings.Join(def.Stages, ",") != "plan,execute,review,release" || def.Sources["stages"] != "built_in" || def.Limits["release"] != 2 {
		t.Fatalf("default = %+v", def)
	}
	if strings.Join(full.Stages, ",") != "refine,plan,execute,test,review,deploy,release" || len(full.StageSkips) != 1 || full.StageSkips[0].Stage != "test" || full.Sources["stages"] != "workstream" {
		t.Fatalf("full = %+v", full)
	}
	if _, ok := full.Limits["release"]; !ok {
		t.Fatalf("full limits = %v", full.Limits)
	}
	if strings.Join(lean.Stages, ",") != "plan,execute,review" {
		t.Fatalf("lean = %+v", lean)
	}
	if _, ok := lean.Limits["release"]; ok {
		t.Fatalf("lean limits = %v", lean.Limits)
	}
	if _, ok := lean.Usage["release"]; ok {
		t.Fatalf("lean usage = %v", lean.Usage)
	}
	rec = do("GET", "/v1/board", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"stages":["plan","execute","review"]`) {
		t.Fatalf("board: %d %s", rec.Code, rec.Body.String())
	}
}
