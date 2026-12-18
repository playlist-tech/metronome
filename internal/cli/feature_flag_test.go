package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

const featureFlagServeSecret = "s3cret-acme-flags-token"

func TestServeStoredFeatureFlagPublisherRunsTheProviderAtItsWorkflowPoint(t *testing.T) {
	const secret = featureFlagServeSecret
	t.Setenv("ACME_FLAGS_TOKEN", secret)
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	client, logs := startFeatureFlagService(t, dir, seen)
	clienv.WaitFor(t, func() bool { return strings.Contains(logs.String(), "1 feature_flag action(s) reported") })
	request, err := os.ReadFile(seen)
	if err != nil || !strings.Contains(string(request), `"key":"new-export"`) || !strings.Contains(string(request), `"environment":"staging"`) || strings.Contains(string(request), secret) {
		t.Fatalf("provider request = %s, %v", request, err)
	}
	var events json.RawMessage
	if err := client.Get(t.Context(), "/v1/events", &events); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(events), `"feature_flag_reported"`) || !strings.Contains(string(events), "off for web") {
		t.Fatalf("events = %s", events)
	}
	if strings.Contains(string(events), secret) || strings.Contains(logs.String(), secret) {
		t.Fatal("the provider credential reached the event log or the service log")
	}
}

func TestServeStoredFeatureFlagPublisherRunsNothingWithoutItsCredential(t *testing.T) {
	t.Setenv("ACME_FLAGS_TOKEN", "")
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	client, logs := startFeatureFlagService(t, dir, seen)
	clienv.WaitFor(t, func() bool {
		return strings.Contains(logs.String(), "feature_flag credential ACME_FLAGS_TOKEN is empty or unset; nothing ran")
	})
	var events json.RawMessage
	if err := client.Get(t.Context(), "/v1/events", &events); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(seen); err == nil || strings.Contains(string(events), `"feature_flag_reported"`) || !strings.Contains(string(events), `"feature_flag_queued"`) {
		t.Fatalf("a provider without its credential ran: %s", events)
	}
}

func startFeatureFlagService(t *testing.T, dir, seen string) (api.Client, *clienv.RunOutputBuffer) {
	t.Helper()
	script := `[ "$ACME_FLAGS_TOKEN" = "` + featureFlagServeSecret + `" ] && cp "$METRONOME_FEATURE_FLAG_REQUEST" "` + seen + `"
printf '{"action":"read","verdict":"done","state":"off for %s"}' "$METRONOME_PARAM_PROJECT" > "$METRONOME_FEATURE_FLAG_FILE"`
	data := map[string]any{
		"version": 1, "actor": "operator", "operators": []string{"operator"},
		"commands": []any{map[string]any{
			"name": "acme-flags", "kind": "publish", "command": []string{"sh", "-ec", script}, "credential_env": "ACME_FLAGS_TOKEN",
			"params": []any{map[string]any{"name": "project", "pattern": "[a-z]+", "required": true}},
		}},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, logs, _ := clienv.StartStoredLoopService(t, filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json"), data, cli.Deps{})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	settings := map[string]any{"read": map[string]any{"enabled": true, "at": "plan_approved", "environments": []string{"staging"}}}
	if err := client.Post(t.Context(), "/v1/workstreams/default/feature_flag", "", settings, nil); err != nil {
		t.Fatal(err)
	}
	clienv.RunLoopCLI(t, client, 0, "publisher", "add", "default", "flags", "--command", "acme-flags", "--stage", "feature_flag", "--param", "project=web", "--every", "10ms")
	backlog := filepath.Join(dir, "backlog.json")
	body, err := json.Marshal(api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "owner", Rollout: &flow.RolloutPlan{Flag: "new-export"}, Slices: []flow.SliceSpec{{Title: "Change", Repo: "acme/app"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backlog, body, 0o600); err != nil {
		t.Fatal(err)
	}
	clienv.RunLoopCLI(t, client, 0, "backlog", "sync", "--workstream", "default", backlog)
	clienv.RunLoopCLI(t, client, 0, "plan", "start", "--workstream", "default", "I1")
	clienv.RunLoopCLI(t, client, 0, "plan", "approve", "I1")
	return client, logs
}
