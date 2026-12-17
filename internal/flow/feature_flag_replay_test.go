package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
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
	if settings.Change.At != StageRelease || settings.Read.At != StagePlan || len(state.FeatureFlagRuns) != 0 {
		t.Fatalf("old settings replayed as %+v with runs %v", settings, state.FeatureFlagRuns)
	}
	if _, err := (PartialFeatureFlagSettings{Change: PartialFeatureFlagAction{At: new(StageRelease)}}).Check(); err == nil {
		t.Fatal("a stage name is still accepted as a new workflow point")
	}
}
