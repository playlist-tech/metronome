package api_test

import (
	"errors"
	"net/http"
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
	if view.FlowHealth != (flow.FlowHealthSettings{StageAge: flow.StageAgeCheck{FlowHealthCheck: flow.FlowHealthCheck{Enabled: true}}}) ||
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

func asStatus(err error, target **api.StatusError) bool { return errors.As(err, target) }
