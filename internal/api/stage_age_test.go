package api_test

import (
	"net/http"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamFlowHealthRouteSetsStageAgeThresholds(t *testing.T) {
	server := testServer(t, store.NewMemory())
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	path := "/v1/workstreams/default/flow-health"
	body := map[string]any{"stage_age": map[string]any{"enabled": true, "thresholds": map[string]string{"review": "4h", "backlog": "off"}}}
	var result flow.Result
	if err := client.Post(t.Context(), path, "", body, &result); err != nil || len(result.Events) != 1 ||
		string(result.Events[0].Data) != `{"workstream":"default","flow_health":{"stage_age":{"enabled":true,"thresholds":{"backlog":"off","review":"4h0m0s"}}}}` {
		t.Fatal(result, err)
	}
	var status *api.StatusError
	for _, bad := range []map[string]any{
		{"stage_age": map[string]any{"thresholds": map[string]string{"review": "30s"}}},
		{"stage_age": map[string]any{"thresholds": map[string]string{"queue": "4h"}}},
		{"stopped_loops": map[string]any{"thresholds": map[string]string{"review": "4h"}}},
	} {
		if err := client.Post(t.Context(), path, "", bad, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
			t.Fatalf("%v: %v", bad, err)
		}
	}

	var views []flow.WorkstreamView
	if err := client.Get(t.Context(), "/v1/workstreams", &views); err != nil || len(views) != 1 {
		t.Fatal(views, err)
	}
	stageAge := views[0].FlowHealth.StageAge
	if !stageAge.Enabled || stageAge.Thresholds != (flow.StageAgeThresholds{Backlog: "off", Review: "4h0m0s"}) ||
		views[0].Sources["flow_health.stage_age.thresholds.review"] != flow.SettingSourceWorkstream || views[0].Sources["flow_health.stage_age.thresholds.plan"] != flow.SettingSourceBuiltIn {
		t.Fatalf("view = %+v %v", stageAge, views[0].Sources)
	}
}
