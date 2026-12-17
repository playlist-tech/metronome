package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamBranchCheckRoute(t *testing.T) {
	server := testServer(t, store.NewMemory())
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	var views []flow.WorkstreamView
	if err := client.Get(t.Context(), "/v1/workstreams", &views); err != nil || !views[0].BranchCheck.Enabled || views[0].BranchCheck.GraceDuration() != 15*time.Minute {
		t.Fatal(views, err)
	}
	path := "/v1/workstreams/default/branch-check"
	var result flow.Result
	if err := client.Post(t.Context(), path, "", map[string]any{"enabled": false, "grace": "1h"}, &result); err != nil || len(result.Events) != 1 || result.Events[0].Type != flow.EvWorkstreamBranchCheckSet {
		t.Fatal(result, err)
	}
	var status *api.StatusError
	if err := client.Post(t.Context(), path, "", map[string]any{"grace": "never"}, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
		t.Fatalf("bad grace: %v", err)
	}
	if err := client.Post(t.Context(), path, "", map[string]any{"enabeld": true}, nil); !asStatus(err, &status) || status.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %v", err)
	}
	stranger := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "stranger"}
	if err := stranger.Post(t.Context(), path, "", map[string]any{"enabled": true}, nil); !asStatus(err, &status) || status.Code != http.StatusForbidden {
		t.Fatalf("stranger: %v", err)
	}
	var raw []map[string]any
	if err := client.Get(t.Context(), "/v1/workstreams", &raw); err != nil {
		t.Fatal(err)
	}
	settings, _ := raw[0]["branch_check"].(map[string]any)
	if settings["enabled"] != false || settings["grace"] != "1h" {
		t.Fatalf("branch_check json = %v", raw[0]["branch_check"])
	}
}

func TestSubmittedBranchRouteRecordsMarker(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	require := boardRequireResult(t)
	require(eng.SyncBacklog(t.Context(), "pat", "", "", []flow.BacklogItem{{Ref: "ref", Title: "Work", Owner: "pat", PredictedTier: new(2)}}))
	require(eng.StartPlan(t.Context(), "pat", "", "", "I1"))
	require(eng.ProposePlan(t.Context(), "planner", "", "I1", []flow.SliceSpec{{Title: "Slice", Repo: "acme/app"}}, "pat"))
	require(eng.ApprovePlan(t.Context(), "pat", "", "I1", new(2)))
	res, err := eng.Claim(t.Context(), "pat", "", "runner", "", "I1.1")
	if err != nil {
		t.Fatal(err)
	}
	claim, _ := flow.ClaimFrom(res)
	require(eng.Submit(t.Context(), "pat", "", claim.RunID, "topic"))
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "github"}
	var result flow.Result
	body := flow.SubmittedBranchRequest{SliceID: "I1.1", Repo: "acme/app", Branch: "topic"}
	if err := client.Post(t.Context(), "/v1/github/submitted-branch", "", body, &result); err != nil || len(result.Events) != 1 || result.Events[0].Type != flow.EvSubmittedBranchMissingSeen {
		t.Fatal(result, err)
	}
	var status *api.StatusError
	if err := client.Post(t.Context(), "/v1/github/submitted-branch", "", body, nil); !asStatus(err, &status) || status.Code != http.StatusConflict {
		t.Fatalf("within grace: %v", err)
	}
}
