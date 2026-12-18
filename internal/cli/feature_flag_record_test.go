package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestStatusAndListWorkShowTheRecordedFeatureFlagWithoutTheCredential(t *testing.T) {
	ctx := t.Context()
	const credential = "s3cret-acme-flags-token"
	registry, err := (instance.Config{
		Commands: []instance.RegisteredCommand{{Name: "acme-flags", Kind: "publish", Command: []string{"acme-flags"}, CredentialEnv: "ACME_FLAGS_TOKEN",
			Params: []instance.Parameter{{Name: "project", Pattern: "[a-z]+", Required: true}}}},
		Workstreams: []instance.Workstream{{Name: "default"}},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := clienv.OperatedConfig()
	cfg.Loops = registry
	clock := clienv.NewRunClock()
	eng, err := flow.NewEngine(ctx, cfg, store.NewMemory(), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	check(eng.SeedOwners(ctx, "operator", map[string][]string{"default": {"owner"}}))
	spec := flow.DefaultPublisherSpec()
	spec.Name, spec.Command, spec.Stage, spec.Params = "flags", "acme-flags", flow.PublisherStageFeatureFlag, map[string]string{"project": "web"}
	check(eng.AddPublisher(ctx, "owner", "", "default", spec))
	check(eng.SetFeatureFlagSettings(ctx, "owner", "", "default", flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"qa", "staging"}},
	}))
	check(eng.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat"}}))
	check(eng.StartPlan(ctx, "pat", "", "", "I1"))
	check(eng.ProposePlanWithFeatureFlag(ctx, "test", "", "I1", []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", nil, &flow.FeatureFlagDeclaration{Key: "new-checkout"}))
	check(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
	run := func(body []byte, given string) ([]byte, error) {
		var request flow.FeatureFlagRequest
		if err := json.Unmarshal(body, &request); err != nil || given != credential {
			return nil, fmt.Errorf("bad call")
		}
		if request.Environment == "staging" {
			return fmt.Appendf(nil, `{"action":"read","verdict":"done","state":"on for %s"}`, given), nil
		}
		return []byte(`{"action":"read","verdict":"done","state":"on in qa","audiences":["qa-team","everyone"],"link":"https://flags.example.com/acme/new-checkout"}`), nil
	}
	if reported, err := eng.RunFeatureFlags(ctx, "flags-loop", "default", provider, credential, run); err != nil || reported != 2 {
		t.Fatal(reported, err)
	}

	e := &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: api.Handler(eng)}}, Dir: t.TempDir(), Clock: clock}
	const shown = "new-checkout owned by pat, on in qa, https://flags.example.com/acme/new-checkout"
	board, status, statusJSON := e.OK("pat", "board"), e.OK("pat", "status", "I1"), e.OK("pat", "status", "I1", "--json")
	if !strings.Contains(board, "feature_flag "+shown) || !strings.Contains(status, "feature_flag: "+shown+"\n") || !strings.Contains(statusJSON, `"feature_flag":{"key":"new-checkout","owner":"pat","state":"on in qa"`) {
		t.Fatalf("the feature_flag is missing:\n%s\n%s\n%s", board, status, statusJSON)
	}
	if strings.Contains(board+status+statusJSON, "qa-team") {
		t.Fatalf("the read's audiences replaced its state:\n%s\n%s\n%s", board, status, statusJSON)
	}
	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var work struct {
		Items []struct {
			ID          string                  `json:"id"`
			FeatureFlag *flow.FeatureFlagRecord `json:"feature_flag"`
		} `json:"items"`
	}
	p.OK("list_work", nil, &work)
	if len(work.Items) != 1 || work.Items[0].FeatureFlag == nil || work.Items[0].FeatureFlag.Key != "new-checkout" || work.Items[0].FeatureFlag.State != "on in qa" {
		t.Fatalf("list_work items = %+v", work.Items)
	}
	raw, _ := json.Marshal(work)
	for _, output := range []string{board, status, statusJSON, string(raw)} {
		if strings.Contains(output, credential) {
			t.Fatalf("the credential leaked into %s", output)
		}
	}
}
