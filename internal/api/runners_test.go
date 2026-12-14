package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type fixedLoops struct{}

func (fixedLoops) ValidateLoop(_, _, _, _ string, _ map[string]string) error { return nil }

func TestRefineRunnerPickerShowsCloudAndOnlyYourRunners(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	cfg := operatedConfig()
	cfg.Loops = fixedLoops{}
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	handler := api.Handler(eng)
	do := func(actor, method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(api.HeaderActor, actor)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, target, rec.Code, rec.Body.String())
		}
		return rec
	}
	do("operator", "POST", "/v1/workstreams/default/owners/add", `{"actor":"pat"}`)
	spec := flow.DefaultDispatcherSpec()
	spec.Name, spec.Command, spec.Runner, spec.Stage, spec.Concurrency = "cloud", "worker", "cloud-runner", flow.StageRefine, 3
	if _, err := eng.AddDispatcher(t.Context(), "pat", "", "default", spec); err != nil {
		t.Fatal(err)
	}
	do("pat", "POST", "/v1/runners/check-ins", `{"runner_id":"desktop","workstream":"default","stage":"refine"}`)
	now = now.Add(3 * 24 * time.Hour)
	do("pat", "POST", "/v1/runners/check-ins", `{"runner_id":"laptop","stage":"refine"}`)
	do("lee", "POST", "/v1/runners/check-ins", `{"runner_id":"lee-laptop","workstream":"default","stage":"refine"}`)
	do("lee", "POST", "/v1/runners/check-ins", `{"runner_id":"lee-planner","workstream":"default","stage":"plan"}`)
	now = now.Add(time.Minute)

	var runners flow.StageRunners
	if err := json.Unmarshal(do("lee", "GET", "/v1/workstreams/default/runners?stage=refine", "").Body.Bytes(), &runners); err != nil {
		t.Fatal(err)
	}
	if len(runners.Dispatchers) != 1 || runners.Dispatchers[0].Free != 3 || len(runners.CheckIns) != 3 {
		t.Fatalf("refine runners = %+v", runners)
	}

	picker := func(actor string) []api.RefineRunner {
		t.Helper()
		var got []api.RefineRunner
		if err := json.Unmarshal(do(actor, "GET", "/v1/board/refine-runners?workstream=default", "").Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	cloud := api.RefineRunner{Name: "cloud-runner", Where: "cloud", Note: "Cloud dispatcher · 3 of 3 slots free"}
	if got, want := picker("pat"), []api.RefineRunner{
		cloud,
		{Name: "laptop", Where: "local", Note: "Yours · checked in 1 minute ago"},
		{Name: "desktop", Where: "local", Note: "Yours · last checked in 3 days ago; starts it the next time it runs"},
	}; !slices.Equal(got, want) {
		t.Fatalf("pat's picker = %+v", got)
	}
	if got, want := picker("lee"), []api.RefineRunner{cloud, {Name: "lee-laptop", Where: "local", Note: "Yours · checked in 1 minute ago"}}; !slices.Equal(got, want) {
		t.Fatalf("lee's picker = %+v", got)
	}
	if got := picker(""); !slices.Equal(got, []api.RefineRunner{cloud}) {
		t.Fatalf("a picker without a person = %+v", got)
	}
}

func TestChoosingWhoRefinesAssignsAndStartsInOneRequest(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := api.Handler(eng)
	do := func(actor, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", target, strings.NewReader(body))
		req.Header.Set(api.HeaderActor, actor)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	must := func(actor, target, body string) {
		t.Helper()
		if rec := do(actor, target, body); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, rec.Code, rec.Body.String())
		}
	}
	must("operator", "/v1/workstreams/default/stages", `{"stages":["refine","plan","execute","review","release"]}`)
	must("pat", "/v1/backlog/sync", `{"items":[{"ref":"ACME-1","title":"Export","owner":"pat"},{"ref":"ACME-2","title":"Import","owner":"pat"}]}`)
	must("pat", "/v1/runners/check-ins", `{"runner_id":"laptop","workstream":"default","stage":"refine"}`)

	before := eng.LastSeq()
	if rec := do("lee", "/v1/refine/starts", `{"workstream":"default","item_id":"I1","runner":"lee-laptop"}`); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "can change assignment of I1") {
		t.Fatalf("choosing a runner without permission: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("pat", "/v1/refine/starts", `{"workstream":"default","item_id":"I1","runner":"laptop","unassign":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a runner and unassign together: %d %s", rec.Code, rec.Body.String())
	}
	if eng.LastSeq() != before {
		t.Fatal("a refused choice wrote events")
	}

	must("pat", "/v1/items/I2/assign", `{"runner":"gone"}`)
	must("pat", "/v1/refine/starts", `{"workstream":"default","item_id":"I1","runner":"laptop"}`)
	must("pat", "/v1/refine/starts", `{"workstream":"default","item_id":"I2","unassign":true}`)
	eng.View(func(s *flow.State) {
		if it := s.Items["I1"]; it.Status != flow.ItemRefining || it.Assignment == nil || it.Assignment.Runner != "laptop" {
			t.Fatalf("I1 = %s %+v", it.Status, it.Assignment)
		}
		if it := s.Items["I2"]; it.Status != flow.ItemRefining || it.Assignment != nil {
			t.Fatalf("I2 = %s %+v", it.Status, it.Assignment)
		}
	})
}
