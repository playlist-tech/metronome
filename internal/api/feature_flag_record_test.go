package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
)

const featureFlagCredential = "s3cret-acme-flags-token"

// featureFlagEngine binds a provider that reads the flag at plan approval in staging and in qa.
func featureFlagEngine(t *testing.T) (*flow.Engine, *httptest.Server) {
	t.Helper()
	registry, err := (instance.Config{
		Commands: []instance.RegisteredCommand{{Name: "acme-flags", Kind: "publish", Command: []string{"acme-flags"}, CredentialEnv: "ACME_FLAGS_TOKEN",
			Params: []instance.Parameter{{Name: "project", Pattern: "[a-z]+", Required: true}}}},
		Workstreams: []instance.Workstream{{Name: "default"}},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := operatedConfig()
	cfg.Loops = registry
	storage := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), cfg, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(eng.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"owner"}}))
	spec := flow.DefaultPublisherSpec()
	spec.Name, spec.Command, spec.Stage, spec.Params = "flags", "acme-flags", flow.PublisherStageFeatureFlag, map[string]string{"project": "web"}
	must(eng.AddPublisher(t.Context(), "owner", "", "default", spec))
	must(eng.SetFeatureFlagSettings(t.Context(), "owner", "", "default", flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"qa", "staging"}},
	}))
	svc := api.NewService()
	svc.Ready(eng, storage)
	server := httptest.NewServer(svc)
	t.Cleanup(server.Close)
	return eng, server
}

// runFeatureFlags answers qa with a done read and staging with a read holding the credential.
func runFeatureFlags(t *testing.T, eng *flow.Engine) {
	t.Helper()
	provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
	run := func(body []byte, credential string) ([]byte, error) {
		var request flow.FeatureFlagRequest
		if err := json.Unmarshal(body, &request); err != nil || credential != featureFlagCredential {
			return nil, fmt.Errorf("bad call")
		}
		if request.Environment == "staging" {
			return fmt.Appendf(nil, `{"action":"read","verdict":"done","state":"on for %s"}`, credential), nil
		}
		return []byte(`{"action":"read","verdict":"done","state":"on in qa","link":"https://flags.example.com/acme/new-checkout"}`), nil
	}
	if reported, err := eng.RunFeatureFlags(t.Context(), "flags-loop", "default", provider, featureFlagCredential, run); err != nil || reported != 2 {
		t.Fatal(reported, err)
	}
}

func TestFeatureFlagRecordIsShownInTheBoardReleasesAndBriefsWithoutTheCredential(t *testing.T) {
	ctx := t.Context()
	eng, server := featureFlagEngine(t)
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
		client.Token = func(context.Context) (string, error) { return result.RunToken, nil }
	}
	var outputs []string
	get := func(path string, out any) {
		t.Helper()
		var raw json.RawMessage
		if err := client.Get(ctx, path, &raw); err != nil {
			t.Fatal(path, err)
		}
		outputs = append(outputs, string(raw))
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatal(path, err)
		}
	}
	tier := 1
	post("/v1/backlog/intake", api.IntakeRequest{Workstream: "default", Items: &[]flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: &tier}}}, nil)
	claim("/v1/plan/claims", api.PlanClaimRequest{RunnerID: "planner", ItemID: "I1"})
	post("/v1/runs/R1/propose", api.RunProposeRequest{
		Slices:      []flow.SliceSpec{{Title: "Checkout", Repo: "acme/app"}},
		Release:     &flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Checkout", Owner: "pat", Hypothesis: "a faster checkout sells more"}},
		FeatureFlag: &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: "web"},
	}, nil)
	client.Token = nil
	post("/v1/items/I1/plan/approve", json.RawMessage(`{}`), nil)
	runFeatureFlags(t, eng)

	want := func(where string, record *flow.FeatureFlagRecord) {
		t.Helper()
		if record == nil || record.Key != "new-checkout" || record.Project != "web" || record.Owner != "pat" || record.State != "on in qa" ||
			record.Link != "https://flags.example.com/acme/new-checkout" || record.RecordedBy != "pat" || record.UpdatedBy != "flags-loop" || record.Action == "" {
			t.Fatalf("%s feature_flag = %+v", where, record)
		}
	}
	var board api.Board
	get("/v1/board", &board)
	want("board item", board.Items[0].FeatureFlag)
	var releases []flow.PlannedRelease
	get("/v1/releases", &releases)
	want("release", releases[0].FeatureFlag)

	var brief struct {
		Item struct {
			FeatureFlag *flow.FeatureFlagRecord `json:"feature_flag"`
		} `json:"item"`
	}
	claim("/v1/claims", api.ClaimRequest{RunnerID: "builder", SliceID: "I1.1"})
	get("/v1/runs/R2/brief", &brief)
	want("execution brief", brief.Item.FeatureFlag)

	for _, output := range outputs {
		if strings.Contains(output, featureFlagCredential) {
			t.Fatalf("the credential leaked into %s", output)
		}
	}
}

func TestPlanFeatureFlagDeclarationWithoutAKeyIsRefusedOverHTTP(t *testing.T) {
	_, server := featureFlagEngine(t)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	tier := 1
	if err := client.Post(t.Context(), "/v1/backlog/intake", "", api.IntakeRequest{Workstream: "default", Items: &[]flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: &tier}}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Post(t.Context(), "/v1/plan/start", "", api.PlanStartRequest{ItemID: "I1"}, nil); err != nil {
		t.Fatal(err)
	}
	var result flow.Result
	err := client.Post(t.Context(), "/v1/items/I1/plan/propose", "", api.ProposeRequest{Slices: []flow.SliceSpec{{Title: "Checkout", Repo: "acme/app"}}, FeatureFlag: &flow.FeatureFlagDeclaration{}}, &result)
	var status *api.StatusError
	if !asStatus(err, &status) || status.Code != 400 || !strings.Contains(err.Error(), "feature_flag needs a key") {
		t.Fatalf("empty declaration: %v", err)
	}
}

func TestPlanFeatureFlagProjectOtherThanTheBoundOneIsRefusedOverHTTP(t *testing.T) {
	ctx := t.Context()
	eng, server := featureFlagEngine(t)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	post := func(path string, body, result any) {
		t.Helper()
		if err := client.Post(ctx, path, "", body, result); err != nil {
			t.Fatal(path, err)
		}
	}
	tier := 1
	post("/v1/backlog/intake", api.IntakeRequest{Workstream: "default", Items: &[]flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: &tier}}}, nil)
	var claim flow.Result
	post("/v1/plan/claims", api.PlanClaimRequest{RunnerID: "planner", ItemID: "I1"}, &claim)
	client.Token = func(context.Context) (string, error) { return claim.RunToken, nil }
	post("/v1/runs/R1/propose", api.RunProposeRequest{
		Slices:      []flow.SliceSpec{{Title: "Checkout", Repo: "acme/app"}},
		FeatureFlag: &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: "shop"},
	}, nil)
	client.Token = nil
	post("/v1/items/I1/plan/approve", json.RawMessage(`{}`), nil)

	provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
	calls := 0
	run := func([]byte, string) ([]byte, error) {
		calls++
		return []byte(`{"action":"read","verdict":"done","state":"on"}`), nil
	}
	if reported, err := eng.RunFeatureFlags(ctx, "flags-loop", "default", provider, featureFlagCredential, run); err != nil || reported != 2 {
		t.Fatal(reported, err)
	}
	if calls != 0 {
		t.Fatalf("the provider was called %d times for a project the operator did not bind", calls)
	}
	eng.View(func(s *flow.State) {
		for _, r := range s.FeatureFlagRuns {
			if r.Result == nil || r.Result.Succeeded() || !strings.Contains(r.Refused, `"shop"`) || r.FailureFlag == "" {
				t.Fatalf("run %s = %+v", r.ID, r)
			}
		}
	})
	var raw json.RawMessage
	if err := client.Get(ctx, "/v1/board", &raw); err != nil {
		t.Fatal(err)
	}
	var board api.Board
	if err := json.Unmarshal(raw, &board); err != nil {
		t.Fatal(err)
	}
	if record := board.Items[0].FeatureFlag; record == nil || record.State != "" || record.Action != "" {
		t.Fatalf("a refused action changed the record: %+v", record)
	}
	if strings.Contains(string(raw), featureFlagCredential) {
		t.Fatal("the credential leaked into the board")
	}
	for _, event := range eng.EventsAfter(0, 100000) {
		if strings.Contains(string(event.Data), featureFlagCredential) {
			t.Fatalf("the credential leaked into %s", event.Type)
		}
	}
}

func TestDeclinedPlanDropsItsProposedFeatureFlagFromTheBoard(t *testing.T) {
	ctx := t.Context()
	_, server := featureFlagEngine(t)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	post := func(path string, body any) {
		t.Helper()
		if err := client.Post(ctx, path, "", body, nil); err != nil {
			t.Fatal(path, err)
		}
	}
	proposed := func() string {
		t.Helper()
		var board struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := client.Get(ctx, "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		return string(board.Items[0]["proposed_feature_flag"])
	}
	tier := 1
	post("/v1/backlog/intake", api.IntakeRequest{Workstream: "default", Items: &[]flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: &tier}}})
	client.Actor = "planner"
	post("/v1/plan/start", api.PlanStartRequest{ItemID: "I1"})
	post("/v1/items/I1/plan/propose", api.ProposeRequest{Slices: []flow.SliceSpec{{Title: "Checkout", Repo: "acme/app"}}, FeatureFlag: &flow.FeatureFlagDeclaration{Key: "new-checkout"}})
	client.Actor = "pat"
	if !strings.Contains(proposed(), "new-checkout") {
		t.Fatalf("board proposed_feature_flag before the decline = %q", proposed())
	}
	post("/v1/items/I1/plan/send-back", map[string]string{"reason": "split the slice"})
	if got := proposed(); got != "" {
		t.Fatalf("a declined plan left proposed_feature_flag %s on the board", got)
	}
}
