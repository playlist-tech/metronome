package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestPreGiveUpReasonLogReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_give_up_reason.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := NewState()
	scanner := bufio.NewScanner(file)
	released := 0
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == EvRunClosed {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(event.Data, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["give_up_reason"]; ok {
				t.Fatalf("fixture run_closed is not the old shape: %s", event.Data)
			}
			if _, ok := fields["act_next"]; ok {
				t.Fatalf("fixture run_closed is not the old shape: %s", event.Data)
			}
			if string(fields["reason"]) == `"`+CloseReleased+`"` {
				released++
			}
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if released != 3 {
		t.Fatalf("fixture has %d released runs, want 3", released)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_give_up_reason.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	for _, id := range []string{"R1", "R2", "R3"} {
		if r := state.Runs[id]; r.ClosedReason != CloseReleased || r.GiveUpReason != "" || r.ActNext != "" {
			t.Fatalf("old release of %s replayed with give-up fields: %+v", id, r)
		}
	}
	resumed := 0
	for _, r := range state.Runs {
		if r.History.PreviousRun != "" || r.PlanHistory.PreviousRun != "" {
			resumed++
		}
		if r.History.GiveUpReason != "" || r.History.ActNext != "" || r.PlanHistory.GiveUpReason != "" || r.PlanHistory.ActNext != "" ||
			r.RefineHistory.GiveUpReason != "" || r.RefineHistory.ActNext != "" {
			t.Fatalf("old log surfaced a give-up in %s's history: %+v %+v %+v", r.ID, r.History, r.PlanHistory, r.RefineHistory)
		}
	}
	if resumed == 0 {
		t.Fatal("fixture has no resumed claim whose history could surface a give-up")
	}
	if state.Runs["R1"].LastNote != "halfway" {
		t.Fatalf("old note lost: %q", state.Runs["R1"].LastNote)
	}
}
