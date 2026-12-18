package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamReadyRouteServesTheReadOnlyReport(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	tier := 1
	steps := []func() (flow.Result, error){
		func() (flow.Result, error) {
			return eng.SyncBacklog(t.Context(), "operator", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item", Owner: "pat", PredictedTier: &tier}})
		},
		func() (flow.Result, error) { return eng.StartPlan(t.Context(), "operator", "", "", "I1") },
		func() (flow.Result, error) {
			return eng.ProposePlan(t.Context(), "operator", "", "I1", []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, "")
		},
		func() (flow.Result, error) { return eng.ApprovePlan(t.Context(), "pat", "", "I1", nil) },
	}
	for _, step := range steps {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	handler := api.Handler(eng)
	get := func(target string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", target, nil)
		req.Header.Set(api.HeaderActor, "pat")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body.String())
		}
		return rec
	}

	before := eng.LastSeq()
	rec := get("/v1/workstreams/default/ready", http.StatusOK)
	if eng.LastSeq() != before {
		t.Fatalf("the route wrote events: %d -> %d", before, eng.LastSeq())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers = %v", rec.Header())
	}
	var got flow.Readiness
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want, err := eng.WorkstreamReadiness("default")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Cases, want.Cases) || got.Problems != 1 || got.Cases[0].Kind != flow.ReadinessNoRunner || got.Cases[0].SliceID != "I1.1" {
		t.Fatalf("route = %+v, engine = %+v", got, want)
	}
	for _, key := range []string{`"who_can_act"`, `"recovery"`, `"behind"`, `"alert"`, `"covered"`, `"status":"problem"`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Fatalf("body lacks %s: %s", key, rec.Body.String())
		}
	}
	get("/v1/workstreams/missing/ready", http.StatusNotFound)
}
