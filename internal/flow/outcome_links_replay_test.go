package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestPreOutcomeLinkLogReplaysToGoldenState(t *testing.T) {
	file, err := os.Open("testdata/pre_outcome_links.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := NewState()
	scanner := bufio.NewScanner(file)
	undos := 0
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == EvPlanDecided || event.Type == EvPlanSentBack {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(event.Data, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["outcome_link"]; ok {
				t.Fatalf("fixture %s is not the old shape: %s", event.Type, event.Data)
			}
			undos++
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if undos != 3 {
		t.Fatalf("fixture has %d answer edits and send-backs, want 3", undos)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_outcome_links.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	view := state.ItemView("I1")
	if len(view.OutcomeLinks) != 0 {
		t.Fatalf("old log replayed with outcome links: %+v", view.OutcomeLinks)
	}
	if len(view.DecisionOutcomes) != 3 {
		t.Fatalf("old log recorded decisions = %+v, want the approval and two answer edits", view.DecisionOutcomes)
	}
	for _, outcome := range view.DecisionOutcomes {
		if outcome.Outcome != NoRecordedOutcome || len(outcome.Links) != 0 {
			t.Fatalf("old decision %+v does not read as no recorded outcome", outcome)
		}
	}
}
