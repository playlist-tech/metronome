package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestPreConflictReworkRetryLogReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_conflict_rework_retry.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := NewState()
	reworks := 0
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == EvPRReworkRequested {
			reworks++
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(event.Data, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["run_cap"]; ok {
				t.Fatalf("fixture pr_rework_requested is not the old shape: %s", event.Data)
			}
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if reworks != 2 {
		t.Fatalf("fixture has %d rework requests, want a conflict and a behind rework", reworks)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_conflict_rework_retry.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	sl := state.Slices["I1.1"]
	if sl.BaseRework != nil || sl.BaseReworkCapped() || sl.BaseReworkAt(sl.FailedHead) != "" {
		t.Fatalf("old conflict rework runs were counted: %+v", sl.BaseRework)
	}
	if stop := state.ReworkStop(sl, time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)); stop != "" {
		t.Fatalf("old log replays with rework stopped: %s", stop)
	}
}
