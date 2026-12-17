package api_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamFlowHealthRoute(t *testing.T) {
	server := testServer(t, store.NewMemory())
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	path := "/v1/workstreams/default/flow-health"
	var result flow.Result
	if err := client.Post(t.Context(), path, "", map[string]any{"stage_age": map[string]bool{"enabled": true}}, &result); err != nil || len(result.Events) != 1 || result.Events[0].Type != flow.EvWorkstreamFlowHealthSet {
		t.Fatal(result, err)
	}
	result = flow.Result{}
	if err := client.Post(t.Context(), path, "", map[string]any{"stage_age": map[string]bool{"enabled": true}}, &result); err != nil || len(result.Events) != 0 {
		t.Fatal(result, err)
	}
	var status *api.StatusError
	if err := client.Post(t.Context(), path, "", map[string]any{"stage_age": map[string]bool{"enabld": true}}, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %v", err)
	}
	if err := client.Post(t.Context(), path, "", map[string]any{}, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
		t.Fatalf("empty settings: %v", err)
	}
	stranger := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "stranger"}
	if err := stranger.Post(t.Context(), path, "", map[string]any{"drop_streak": map[string]bool{"enabled": true}}, nil); !asStatus(err, &status) || status.Code != http.StatusForbidden {
		t.Fatalf("stranger: %v", err)
	}

	var views []flow.WorkstreamView
	if err := client.Get(t.Context(), "/v1/workstreams", &views); err != nil || len(views) != 1 {
		t.Fatal(views, err)
	}
	view := views[0]
	if view.FlowHealth != (flow.FlowHealthSettings{StageAge: flow.StageAgeCheck{FlowHealthCheck: flow.FlowHealthCheck{Enabled: true}}, DropStreak: flow.DropStreakCheck{Threshold: flow.DefaultDropStreakThreshold}}) ||
		view.Sources["flow_health.stage_age.enabled"] != flow.SettingSourceWorkstream || view.Sources["flow_health.stage_age.open_item"] != flow.SettingSourceBuiltIn ||
		view.Sources["flow_health.stopped_loops.enabled"] != flow.SettingSourceBuiltIn {
		t.Fatalf("view = %+v %v", view.FlowHealth, view.Sources)
	}
	var raw []map[string]any
	if err := client.Get(t.Context(), "/v1/workstreams", &raw); err != nil {
		t.Fatal(err)
	}
	settings, _ := raw[0]["flow_health"].(map[string]any)
	stageAge, _ := settings["stage_age"].(map[string]any)
	if stageAge["enabled"] != true || stageAge["open_item"] != false || settings["drop_streak"] == nil || settings["stopped_loops"] == nil {
		t.Fatalf("flow_health json = %v", raw[0]["flow_health"])
	}
}

func TestWorkstreamFlowHealthRouteSetsTheSubmittedNoPRThreshold(t *testing.T) {
	server := testServer(t, store.NewMemory())
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	path := "/v1/workstreams/default/flow-health"
	var result flow.Result
	if err := client.Post(t.Context(), path, "", map[string]any{"submitted_no_pr": map[string]any{"enabled": true, "threshold": "4h"}}, &result); err != nil || len(result.Events) != 1 {
		t.Fatal(result, err)
	}
	var status *api.StatusError
	if err := client.Post(t.Context(), path, "", map[string]any{"submitted_no_pr": map[string]any{"threshold": "10s"}}, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest ||
		!strings.Contains(status.Error(), "flow_health.submitted_no_pr.threshold") {
		t.Fatalf("bad threshold: %v", err)
	}
	var raw []map[string]any
	if err := client.Get(t.Context(), "/v1/workstreams", &raw); err != nil {
		t.Fatal(err)
	}
	settings, _ := raw[0]["flow_health"].(map[string]any)
	check, _ := settings["submitted_no_pr"].(map[string]any)
	sources, _ := raw[0]["sources"].(map[string]any)
	if check["enabled"] != true || check["open_item"] != false || check["threshold"] != "4h0m0s" || sources["flow_health.submitted_no_pr.threshold"] != flow.SettingSourceWorkstream {
		t.Fatalf("flow_health json = %v %v", settings, sources)
	}
}

func asStatus(err error, target **api.StatusError) bool { return errors.As(err, target) }

func TestDropStreakThresholdRouteAndRunsReleasedOverHTTP(t *testing.T) {
	cfg := operatedConfig()
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	path := "/v1/workstreams/default/flow-health"
	var status *api.StatusError
	if err := client.Post(t.Context(), path, "", map[string]any{"drop_streak": map[string]any{"threshold": 0}}, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
		t.Fatalf("zero threshold: %v", err)
	}
	if err := client.Post(t.Context(), path, "", map[string]any{"drop_streak": map[string]any{"enabled": true, "threshold": 2}}, nil); err != nil {
		t.Fatal(err)
	}
	var views []flow.WorkstreamView
	if err := client.Get(t.Context(), "/v1/workstreams", &views); err != nil || views[0].FlowHealth.DropStreak.Threshold != 2 || !views[0].FlowHealth.DropStreak.Enabled ||
		views[0].Sources["flow_health.drop_streak.threshold"] != flow.SettingSourceWorkstream {
		t.Fatal(views, err)
	}

	if _, err := eng.SyncBacklog(t.Context(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item", Owner: "pat", PredictedTier: new(2)}}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []func() (flow.Result, error){
		func() (flow.Result, error) { return eng.StartPlan(t.Context(), "test", "", "", "I1") },
		func() (flow.Result, error) {
			return eng.ProposePlan(t.Context(), "test", "", "I1", []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, "")
		},
		func() (flow.Result, error) { return eng.ApprovePlan(t.Context(), "pat", "", "I1", nil) },
	} {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	runner := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "runner"}
	for range 2 {
		var claimed flow.Result
		if err := runner.Post(t.Context(), "/v1/claims", "", map[string]any{"runner_id": "runner"}, &claimed); err != nil {
			t.Fatal(err)
		}
		claim, ok := flow.ClaimFrom(claimed)
		if !ok {
			t.Fatal(claimed)
		}
		if err := runner.Post(t.Context(), "/v1/runs/"+claim.RunID+"/release", "", map[string]any{"remote_terminated": true}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var findings []flow.FlowFinding
	eng.View(func(s *flow.State) { findings = s.DropStreakFindings("default") })
	if len(findings) != 1 || findings[0].Key != "I1.1" || findings[0].ItemID != "I1" || !strings.HasPrefix(findings[0].Summary, "slice I1.1: runs dropped 2 times in a row, no report since ") {
		t.Fatalf("findings = %+v", findings)
	}
	result, err := eng.RecordFlowFindings(t.Context(), "default", findings)
	if err != nil || len(result.Events) != 0 {
		t.Fatalf("notify-only finding with no targets = %+v %v", result, err)
	}
	var items int
	eng.View(func(s *flow.State) { items = len(s.Items) })
	if items != 1 {
		t.Fatalf("a notify-only drop streak opened %d items", items-1)
	}
}
