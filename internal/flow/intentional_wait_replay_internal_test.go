package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func replayPreIntentionalWaitFixture(t *testing.T) (*State, []Event) {
	t.Helper()
	file, err := os.Open("testdata/pre_intentional_wait.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := NewState()
	var events []Event
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == EvFlowWaitAnnotated || event.Type == EvFlowWaitCleared {
			t.Fatalf("fixture must predate intentional waits: %s", event.Type)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return state, events
}

func TestPreIntentionalWaitLogReplaysUnchanged(t *testing.T) {
	state, events := replayPreIntentionalWaitFixture(t)
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_intentional_wait.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	last := events[len(events)-1].At
	now := last.Add(2 * time.Hour)
	if got := state.SubmittedNoPRFindings("default", now); len(got) != 1 || got[0].Key != "I1.1" {
		t.Fatalf("submitted_no_pr on the old log = %+v", got)
	}
	if got := state.NoRunnerFindings("default", now, nil); len(got) != 1 || got[0].Key != "I2.1" {
		t.Fatalf("no_runner on the old log = %+v", got)
	}

	revisit := now.Add(24 * time.Hour)
	appended := []Event{
		{Seq: int64(len(events) + 1), ID: "wait/0", Type: EvFlowWaitAnnotated, At: now, Actor: "pat",
			Data: json.RawMessage(`{"subject":{"kind":"slice","id":"I1.1"},"wait":{"by":"pat","reason":"PR after review","at":"` + now.Format(time.RFC3339) + `","revisit_at":"` + revisit.Format(time.RFC3339) + `"}}`)},
		{Seq: int64(len(events) + 2), ID: "wait/1", Type: EvFlowWaitAnnotated, At: now, Actor: "pat",
			Data: json.RawMessage(`{"subject":{"kind":"item","id":"I2"},"wait":{"by":"pat","reason":"Starts next week","at":"` + now.Format(time.RFC3339) + `","revisit_at":"` + revisit.Format(time.RFC3339) + `"}}`)},
	}
	for _, event := range appended {
		if !KnownEventType(event.Type) {
			t.Fatalf("replay does not know %s", event.Type)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if wait := state.Slices["I1.1"].IntentionalWait; wait == nil || wait.Reason != "PR after review" || !wait.RevisitAt.Equal(revisit) {
		t.Fatalf("slice annotation = %+v", wait)
	}
	if got := state.SubmittedNoPRFindings("default", now); len(got) != 0 {
		t.Fatalf("annotated submitted_no_pr = %+v", got)
	}
	if got := state.NoRunnerFindings("default", now, nil); len(got) != 0 {
		t.Fatalf("annotated no_runner = %+v", got)
	}
	if got := state.SubmittedNoPRFindings("default", revisit); len(got) != 1 {
		t.Fatalf("submitted_no_pr at the revisit date = %+v", got)
	}
	if got := state.NoRunnerFindings("default", revisit, nil); len(got) != 1 {
		t.Fatalf("no_runner at the revisit date = %+v", got)
	}

	cleared := Event{Seq: int64(len(events) + 3), ID: "wait/2", Type: EvFlowWaitCleared, At: now, Actor: "pat", Data: json.RawMessage(`{"subject":{"kind":"slice","id":"I1.1"}}`)}
	if err := state.Apply(cleared); err != nil {
		t.Fatal(err)
	}
	if state.Slices["I1.1"].IntentionalWait != nil {
		t.Fatal("clear left the slice annotation")
	}
	for _, bad := range []string{`{"subject":{"kind":"slice","id":"I9.9"}}`, `{"subject":{"kind":"run","id":"R1"}}`} {
		if err := NewState().Apply(Event{Type: EvFlowWaitCleared, Data: json.RawMessage(bad)}); err == nil {
			t.Fatalf("applied %s", bad)
		}
	}
}
