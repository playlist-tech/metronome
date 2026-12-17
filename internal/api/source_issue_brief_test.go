package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestExecutionBriefSourceIssueLine(t *testing.T) {
	item := func(ref string, ids ...string) flow.Item {
		return flow.Item{ID: "I1", Ref: ref, Slices: ids}
	}
	slice := func(id string, status flow.SliceStatus) flow.Slice {
		return flow.Slice{ID: id, ItemID: "I1", Repo: "acme/app", Status: status}
	}
	cases := []struct {
		name   string
		slice  flow.Slice
		slices []flow.Slice
		item   flow.Item
		want   *api.BriefSourceIssue
	}{
		{
			name:   "last slice",
			slice:  slice("I1.3", flow.SliceRunning),
			slices: []flow.Slice{slice("I1.1", flow.SliceMerged), slice("I1.2", flow.SliceDropped), slice("I1.3", flow.SliceRunning)},
			item:   item("acme/app#7", "I1.1", "I1.2", "I1.3"),
			want:   &api.BriefSourceIssue{Ref: "acme/app#7", LastOpen: true, PRLine: "Closes acme/app#7"},
		},
		{
			name:   "non-last slice",
			slice:  slice("I1.1", flow.SliceRunning),
			slices: []flow.Slice{slice("I1.1", flow.SliceRunning), slice("I1.2", flow.SliceQueued)},
			item:   item("acme/app#7", "I1.1", "I1.2"),
			want:   &api.BriefSourceIssue{Ref: "acme/app#7", PRLine: "Part of acme/app#7"},
		},
		{
			name:   "sibling in review",
			slice:  slice("I1.2", flow.SliceRunning),
			slices: []flow.Slice{slice("I1.1", flow.SliceApproved), slice("I1.2", flow.SliceRunning)},
			item:   item("acme/app#7", "I1.1", "I1.2"),
			want:   &api.BriefSourceIssue{Ref: "acme/app#7", PRLine: "Part of acme/app#7"},
		},
		{
			name:   "sibling missing from slices",
			slice:  slice("I1.2", flow.SliceRunning),
			slices: []flow.Slice{slice("I1.2", flow.SliceRunning)},
			item:   item("acme/app#7", "I1.1", "I1.2"),
			want:   &api.BriefSourceIssue{Ref: "acme/app#7", PRLine: "Part of acme/app#7"},
		},
		{
			name:   "single slice",
			slice:  slice("I1.1", flow.SliceRunning),
			slices: []flow.Slice{slice("I1.1", flow.SliceRunning)},
			item:   item("acme/app#7", "I1.1"),
			want:   &api.BriefSourceIssue{Ref: "acme/app#7", LastOpen: true, PRLine: "Closes acme/app#7"},
		},
		{
			name:   "push repository differs from source issue",
			slice:  flow.Slice{ID: "I1.1", ItemID: "I1", Repo: "acme/widgets", PushRepo: "example/widgets", Status: flow.SliceRunning},
			slices: []flow.Slice{{ID: "I1.1", ItemID: "I1", Repo: "acme/widgets", PushRepo: "example/widgets"}},
			item:   item("acme/app#7", "I1.1"),
			want:   &api.BriefSourceIssue{Ref: "acme/app#7", LastOpen: true, PRLine: "Closes acme/app#7"},
		},
		{
			name:   "non-github item",
			slice:  slice("I1.1", flow.SliceRunning),
			slices: []flow.Slice{slice("I1.1", flow.SliceRunning)},
			item:   item("ACME-1", "I1.1"),
		},
		{
			name:   "legacy metronome ref",
			slice:  slice("I1.1", flow.SliceRunning),
			slices: []flow.Slice{slice("I1.1", flow.SliceRunning)},
			item:   item("MET-12", "I1.1"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			brief := api.ExecutionBrief(flow.Claim{}, tc.slice, tc.slices, tc.item, flow.SliceHistory{})
			if !reflect.DeepEqual(brief.Slice.SourceIssue, tc.want) {
				t.Fatalf("source issue = %+v, want %+v", brief.Slice.SourceIssue, tc.want)
			}
			if tc.want != nil {
				return
			}
			data, err := json.Marshal(brief)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct{ Slice map[string]json.RawMessage }
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			if string(decoded.Slice["source_issue"]) != "null" {
				t.Fatalf("expected null source_issue: %s", data)
			}
			without := brief
			without.Slice.SourceIssue = nil
			if !reflect.DeepEqual(brief, without) {
				t.Fatalf("brief changed: %+v", brief)
			}
		})
	}
}

func TestExecutionBriefSourceIssueFollowsBoard(t *testing.T) {
	ctx := t.Context()
	storage := store.NewMemory()
	eng, err := flow.NewEngine(ctx, flow.DefaultConfig(), storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := api.NewService()
	svc.Ready(eng, storage)
	server := httptest.NewServer(svc)
	t.Cleanup(server.Close)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	post := func(path string, body, result any) {
		t.Helper()
		if err := client.Post(ctx, path, "", body, result); err != nil {
			t.Fatal(path, err)
		}
	}
	claim := func(path string, body any) {
		t.Helper()
		var result flow.Result
		post(path, body, &result)
		if result.RunToken == "" {
			t.Fatal(path, "missing run token")
		}
		client.Token = func(context.Context) (string, error) { return result.RunToken, nil }
	}
	check := func(run string, want api.BriefSourceIssue) {
		t.Helper()
		var brief api.Brief
		if err := client.Get(ctx, "/v1/runs/"+run+"/brief", &brief); err != nil {
			t.Fatal(run, err)
		}
		if brief.Slice.SourceIssue == nil || *brief.Slice.SourceIssue != want {
			t.Fatalf("%s: source issue = %+v, want %+v", run, brief.Slice.SourceIssue, want)
		}
	}
	tier := 1
	items := []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat", PredictedTier: &tier}}
	post("/v1/backlog/intake", api.IntakeRequest{Workstream: "default", Items: &items}, nil)
	claim("/v1/plan/claims", api.PlanClaimRequest{RunnerID: "planner", ItemID: "I1"})
	post("/v1/runs/R1/propose", api.RunProposeRequest{Slices: []flow.SliceSpec{{Title: "Export", Repo: "acme/app"}, {Title: "Docs", Repo: "acme/docs"}}}, nil)
	client.Token = nil
	post("/v1/items/I1/plan/approve", json.RawMessage(`{}`), nil)
	claim("/v1/claims", api.ClaimRequest{RunnerID: "builder", SliceID: "I1.1"})
	partOf := api.BriefSourceIssue{Ref: "acme/app#7", PRLine: "Part of acme/app#7"}
	check("R2", partOf)
	client.Token = nil
	claim("/v1/claims", api.ClaimRequest{RunnerID: "builder", SliceID: "I1.2"})
	check("R3", partOf)
	client.Token = nil
	post("/v1/runs/R2/submit", json.RawMessage(`{"branch":"feature"}`), nil)
	post("/v1/github/pr-opened", json.RawMessage(`{"slice_id":"I1.1","repo":"acme/app","number":42,"head_sha":"abc"}`), nil)
	post("/v1/github/merged", json.RawMessage(`{"slice_id":"I1.1","by":"pat"}`), nil)
	check("R3", api.BriefSourceIssue{Ref: "acme/app#7", LastOpen: true, PRLine: "Closes acme/app#7"})
}
