package flow_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestPreSubmittedBranchCheckLogReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_submitted_branch_check.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := flow.NewState()
	var events []flow.Event
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var event flow.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_submitted_branch_check.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	if sl := state.Slices["I1.1"]; sl.Status != flow.SliceSubmitted || sl.PR != nil || sl.BranchMissing != nil {
		t.Fatalf("submitted slice without a PR replayed as %+v", sl)
	}
	memory := store.NewMemory()
	if _, err := memory.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	clock := newClock()
	clock.advance(flow.DefaultBranchCheckGrace * 4)
	eng, err := flow.NewEngine(ctx(), flow.DefaultConfig(), memory, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := eng.Tick(ctx()); err != nil || len(res.Events) != 0 {
		t.Fatalf("tick over the old log wrote %v: %v", res.Events, err)
	}
}

func TestSubmittedBranchEventsAreKnown(t *testing.T) {
	for _, eventType := range []string{flow.EvWorkstreamBranchCheckSet, flow.EvSubmittedBranchMissingSeen, flow.EvSubmittedBranchMissingRaised,
		flow.EvSubmittedBranchMissingCleared, flow.EvSubmittedBranchMissingSentBack} {
		if !flow.KnownEventType(eventType) {
			t.Fatalf("%s is not a known event type", eventType)
		}
	}
}
