package flow

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHistoriesCarryThePreviousRunsGiveUpRedacted(t *testing.T) {
	secret := "ghp_" + strings.Repeat("A", 36)
	stored := "needs the schema owner " + secret
	shown := "needs the schema owner [redacted]"
	s := NewState()
	s.Items["I1"] = &Item{ID: "I1", LastPlanRunID: "R2", lastRefineRunID: "R3"}
	sl := &Slice{ID: "I1.1", ItemID: "I1", LastRunID: "R1"}
	s.Slices[sl.ID] = sl
	for _, r := range []*Run{
		{ID: "R1", SliceID: "I1.1", Closed: true, ClosedReason: CloseReleased, GiveUpReason: stored, ActNext: ActNextOwner},
		{ID: "R2", Stage: StagePlan, ItemID: "I1", Closed: true, ClosedReason: CloseLeaseExpired, GiveUpReason: stored, ActNext: ActNextRunner},
		{ID: "R3", Stage: StageRefine, ItemID: "I1", Closed: true, ClosedReason: CloseReleased, GiveUpReason: stored, ActNext: ActNextOperator},
		{ID: "R4", Stage: StageRelease, ItemID: "I1", Closed: true, ClosedReason: CloseReleased, GiveUpReason: stored, ActNext: ActNextOwner},
	} {
		s.Runs[r.ID] = r
	}
	if h := s.sliceHistory(sl, nil); h.PreviousRun != "R1" || h.GiveUpReason != shown || h.ActNext != ActNextOwner {
		t.Fatalf("slice history = %q %q %q", h.PreviousRun, h.GiveUpReason, h.ActNext)
	}
	if h := s.planHistory(s.Items["I1"]); h.PreviousRun != "R2" || h.GiveUpReason != shown || h.ActNext != ActNextRunner {
		t.Fatalf("plan history = %q %q %q", h.PreviousRun, h.GiveUpReason, h.ActNext)
	}
	if h := s.refineHistory(s.Items["I1"]); h.PreviousRun != "R3" || h.GiveUpReason != shown || h.ActNext != ActNextOperator {
		t.Fatalf("refine history = %q %q %q", h.PreviousRun, h.GiveUpReason, h.ActNext)
	}
	if h, _ := s.ReleaseHistoryOf("I1"); len(h.Attempts) != 1 || h.Attempts[0].GiveUpReason != shown || h.Attempts[0].ActNext != ActNextOwner {
		t.Fatalf("release history = %+v", h)
	}
	encoded, err := json.Marshal(s.Runs["R1"])
	if err != nil {
		t.Fatal(err)
	}
	var run map[string]any
	if err := json.Unmarshal(encoded, &run); err != nil {
		t.Fatal(err)
	}
	if run["give_up_reason"] != shown || run["act_next"] != ActNextOwner || run["closed_reason"] != CloseReleased || strings.Contains(string(encoded), secret) {
		t.Fatalf("run JSON = %s", encoded)
	}
	if s.Runs["R1"].GiveUpReason != stored {
		t.Fatal("display redaction changed stored state")
	}
}

func TestHistoriesOmitGiveUpWhenThePreviousRunRecordedNone(t *testing.T) {
	s := NewState()
	s.Items["I1"] = &Item{ID: "I1", LastPlanRunID: "R2"}
	sl := &Slice{ID: "I1.1", ItemID: "I1", LastRunID: "R1"}
	s.Slices[sl.ID] = sl
	s.Runs["R1"] = &Run{ID: "R1", SliceID: "I1.1", Closed: true, ClosedReason: CloseSubmitted}
	s.Runs["R2"] = &Run{ID: "R2", Stage: StagePlan, ItemID: "I1", Closed: true, ClosedReason: CloseReleased}
	for name, h := range map[string]any{"slice": s.sliceHistory(sl, nil), "plan": s.planHistory(s.Items["I1"]), "refine": s.refineHistory(s.Items["I1"])} {
		encoded, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "give_up_reason") || strings.Contains(string(encoded), "act_next") {
			t.Fatalf("%s history without a give-up = %s", name, encoded)
		}
	}
}
