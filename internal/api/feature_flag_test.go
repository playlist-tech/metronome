package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamFeatureFlagRoute(t *testing.T) {
	server := testServer(t, store.NewMemory())
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	path := "/v1/workstreams/default/feature_flag"
	change := map[string]any{"change": map[string]any{"enabled": true, "at": "release_finished", "environments": []string{"staging"}}}
	var result flow.Result
	if err := client.Post(t.Context(), path, "", change, &result); err != nil || len(result.Events) != 1 || result.Events[0].Type != flow.EvWorkstreamFeatureFlagSet {
		t.Fatal(result, err)
	}
	var status *api.StatusError
	if err := client.Post(t.Context(), path, "", map[string]any{"change": map[string]any{"enabld": true}}, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %v", err)
	}
	create := map[string]any{"create": map[string]any{"enabled": true, "at": "plan_approved"}}
	if err := client.Post(t.Context(), path, "", create, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest || !strings.Contains(err.Error(), "cleanup rule") {
		t.Fatalf("create: %v", err)
	}
	stranger := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "stranger"}
	if err := stranger.Post(t.Context(), path, "", change, nil); !asStatus(err, &status) || status.Code != http.StatusForbidden {
		t.Fatalf("stranger: %v", err)
	}

	var raw []map[string]any
	if err := client.Get(t.Context(), "/v1/workstreams", &raw); err != nil || len(raw) != 1 {
		t.Fatal(raw, err)
	}
	settings, _ := raw[0]["feature_flag"].(map[string]any)
	changed, _ := settings["change"].(map[string]any)
	read, _ := settings["read"].(map[string]any)
	sources, _ := raw[0]["sources"].(map[string]any)
	if changed["enabled"] != true || changed["at"] != "release_finished" || read["enabled"] != false || settings["create"] == nil || settings["archive"] == nil ||
		sources["feature_flag.change.environments"] != flow.SettingSourceWorkstream || sources["feature_flag.read.enabled"] != flow.SettingSourceBuiltIn {
		t.Fatalf("feature_flag json = %v sources = %v", raw[0]["feature_flag"], sources)
	}
}
