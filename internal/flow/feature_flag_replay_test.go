package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestPreFeatureFlagRunLogReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_feature_flag_run.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := NewState()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == EvFeatureFlagQueued || event.Type == EvFeatureFlagReported {
			t.Fatalf("fixture already holds %s", event.Type)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_feature_flag_run.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	settings := state.Workstreams[DefaultWorkstream].FeatureFlagSettings()
	if settings.Change.At != StageRelease || settings.Read.At != StageDeploy || settings.Archive.At != StageDeploy || len(state.FeatureFlagRuns) != 0 {
		t.Fatalf("old settings replayed as %+v with runs %v", settings, state.FeatureFlagRuns)
	}
	if err := settings.Validate(); err != nil {
		t.Fatalf("old settings no longer validate for defaults, changes and inherits: %v", err)
	}
	for _, action := range FeatureFlagActions {
		if at := settings.action(action).At; slices.Contains(featureFlagPointsFor(action), at) {
			t.Fatalf("old %s at %q names a workflow point", action, at)
		}
	}
}
