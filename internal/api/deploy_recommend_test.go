package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestDeployReportRequestCarriesTheRecommendation(t *testing.T) {
	var req api.DeployReportRequest
	if err := json.Unmarshal([]byte(`{"verdict":"failed","summary":"Schema publish failed","recommend":"run-again","recommend_reason":"the error is transient"}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.Recommend != flow.DeployChoiceRunAgain || req.RecommendReason != "the error is transient" || req.Validate() != nil {
		t.Fatalf("%+v", req)
	}
	if err := json.Unmarshal([]byte(`{"verdict":"failed","summary":"Schema publish failed","recommendation":"run-again"}`), new(api.DeployReportRequest)); err == nil {
		t.Fatal("an unknown field was accepted")
	}
}

func TestDeployAutoRunAgainReleaseRoute(t *testing.T) {
	_, server := gateEngine(t)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	var result flow.Result
	var streams []flow.WorkstreamView
	if err := client.Get(t.Context(), "/v1/workstreams", &streams); err != nil || len(streams) != 1 || streams[0].Release.DeployAutoRunAgain || streams[0].Sources["release.deploy_auto_run_again"] != flow.SettingSourceBuiltIn {
		t.Fatal(streams, err)
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/release", "", map[string]bool{"deploy_auto_run_again": true}, &result); err != nil {
		t.Fatal(err)
	}
	streams = nil
	if err := client.Get(t.Context(), "/v1/workstreams", &streams); err != nil || !streams[0].Release.DeployAutoRunAgain || streams[0].Sources["release.deploy_auto_run_again"] != flow.SettingSourceWorkstream {
		t.Fatal(streams, err)
	}
	err := client.Post(t.Context(), "/v1/workstreams/default/release", "", map[string]string{"deploy_auto_run_again": "yes"}, &result)
	if err == nil || !strings.Contains(err.Error(), "deploy_auto_run_again") {
		t.Fatal(err)
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/inherit", "", api.InheritRequest{Fields: []string{"release.deploy_auto_run_again"}}, &result); err != nil {
		t.Fatal(err)
	}
	streams = nil
	if err := client.Get(t.Context(), "/v1/workstreams", &streams); err != nil || streams[0].Release.DeployAutoRunAgain || streams[0].Sources["release.deploy_auto_run_again"] != flow.SettingSourceBuiltIn {
		t.Fatal(streams, err)
	}
}
