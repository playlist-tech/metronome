package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestPreRemoteTaskHistoryLogReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_remote_task_history.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := NewState()
	scanner := bufio.NewScanner(file)
	recorded := map[string]string{}
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == EvRemoteTaskRecorded {
			var p remoteTaskRecorded
			if err := json.Unmarshal(event.Data, &p); err != nil {
				t.Fatal(err)
			}
			recorded[p.RunID] = p.Task
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 2 || recorded["R1"] != "T1" || recorded["R3"] != "T3" {
		t.Fatalf("fixture remote tasks = %v", recorded)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_remote_task_history.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	if bytes.Contains(got, []byte("previous_remote_task")) || bytes.Contains(got, []byte("remote-status")) {
		t.Fatalf("replayed state serialised remote task details:\n%s", got)
	}
	if h := state.Runs["R2"].History; h.PreviousRun != "R1" || h.PreviousRemoteTask != "T1" {
		t.Fatalf("resumed execute history = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
	if h := state.Runs["R4"].PlanHistory; h.PreviousRun != "R3" || h.PreviousRemoteTask != "T3" {
		t.Fatalf("resumed plan history = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
	for _, id := range []string{"R1", "R3", "R5"} {
		if r := state.Runs[id]; r.History.PreviousRemoteTask != "" || r.PlanHistory.PreviousRemoteTask != "" {
			t.Fatalf("%s history carried another run's remote task: %+v %+v", id, r.History, r.PlanHistory)
		}
	}
	if h := state.sliceHistory(state.Slices["I1.1"], nil); h.PreviousRun != "R2" || h.PreviousRemoteTask != "" {
		t.Fatalf("rebuilt execute history after a run without a remote task = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
}
