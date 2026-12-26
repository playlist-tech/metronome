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

func TestHistoriesCarryThePreviousRunsRemoteTask(t *testing.T) {
	s := NewState()
	s.Items["I1"] = &Item{ID: "I1", LastPlanRunID: "R2", lastRefineRunID: "R3"}
	s.Items["I2"] = &Item{ID: "I2", LastPlanRunID: "R12", lastRefineRunID: "R13", Amend: &PlanAmend{Reason: "split the schema"}}
	s.Slices["I1.1"] = &Slice{ID: "I1.1", ItemID: "I1", LastRunID: "R1"}
	s.Slices["I1.2"] = &Slice{ID: "I1.2", ItemID: "I1", LastRunID: "R11"}
	for _, r := range []*Run{
		{ID: "R1", SliceID: "I1.1", Closed: true, ClosedReason: CloseLeaseExpired, RemoteTask: "T-exec"},
		{ID: "R2", Stage: StagePlan, ItemID: "I1", Closed: true, ClosedReason: CloseLeaseExpired, RemoteTask: "T-plan"},
		{ID: "R3", Stage: StageRefine, ItemID: "I1", Closed: true, ClosedReason: CloseReleased, RemoteTask: "T-refine"},
		{ID: "R4", Stage: StageRelease, ItemID: "I1", Closed: true, ClosedReason: CloseReleased, RemoteTask: "T-release-1"},
		{ID: "R5", Stage: StageRelease, ItemID: "I1", Closed: true, ClosedReason: CloseReleased},
		{ID: "R6", Stage: StageRelease, ItemID: "I1", ReleaseSlice: "I1.2", Closed: true, ClosedReason: CloseReleased, RemoteTask: "T-slice-release"},
		{ID: "R11", SliceID: "I1.2", Closed: true, ClosedReason: CloseLeaseExpired, RemoteTask: "T-exec-other"},
		{ID: "R12", Stage: StagePlan, ItemID: "I2", Closed: true, ClosedReason: CloseLeaseExpired, RemoteTask: "T-amend"},
		{ID: "R13", Stage: StageRefine, ItemID: "I2", Closed: true, ClosedReason: CloseReleased, RemoteTask: "T-refine-other"},
		{ID: "R14", Stage: StageRelease, ItemID: "I2", Closed: true, ClosedReason: CloseReleased, RemoteTask: "T-release-other"},
	} {
		s.Runs[r.ID] = r
	}
	if h := s.sliceHistory(s.Slices["I1.1"], nil); h.PreviousRun != "R1" || h.PreviousRemoteTask != "T-exec" {
		t.Fatalf("slice history = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
	if h := s.sliceHistory(s.Slices["I1.2"], nil); h.PreviousRun != "R11" || h.PreviousRemoteTask != "T-exec-other" {
		t.Fatalf("other slice history = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
	if h := s.planHistory(s.Items["I1"]); h.PreviousRun != "R2" || h.PreviousRemoteTask != "T-plan" {
		t.Fatalf("plan history = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
	if h := s.planHistory(s.Items["I2"]); h.Reason != "amend" || h.PreviousRun != "R12" || h.PreviousRemoteTask != "T-amend" {
		t.Fatalf("amend history = %q %q %q", h.Reason, h.PreviousRun, h.PreviousRemoteTask)
	}
	if h := s.refineHistory(s.Items["I1"]); h.PreviousRun != "R3" || h.PreviousRemoteTask != "T-refine" {
		t.Fatalf("refine history = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
	if h := s.refineHistory(s.Items["I2"]); h.PreviousRun != "R13" || h.PreviousRemoteTask != "T-refine-other" {
		t.Fatalf("other refine history = %q %q", h.PreviousRun, h.PreviousRemoteTask)
	}
	tasks := map[string]string{}
	h, _ := s.ReleaseHistoryOf("I1")
	for _, attempt := range h.Attempts {
		tasks[attempt.RunID] = attempt.PreviousRemoteTask
	}
	if len(tasks) != 2 || tasks["R4"] != "T-release-1" || tasks["R5"] != "" {
		t.Fatalf("release history = %+v", h)
	}
	if h, _ := s.SliceReleaseHistoryOf("I1.2"); len(h.Attempts) != 1 || h.Attempts[0].RunID != "R6" || h.Attempts[0].PreviousRemoteTask != "T-slice-release" {
		t.Fatalf("slice release history = %+v", h)
	}
	if h, _ := s.ReleaseHistoryOf("I2"); len(h.Attempts) != 1 || h.Attempts[0].PreviousRemoteTask != "T-release-other" {
		t.Fatalf("other release history = %+v", h)
	}
	encoded, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(encoded), `"previous_remote_task"`) != 1 {
		t.Fatalf("release attempt without a remote task serialised one: %s", encoded)
	}
}

func TestHistoriesOmitPreviousRemoteTaskWhenNoneWasRecorded(t *testing.T) {
	s := NewState()
	s.Items["I1"] = &Item{ID: "I1", LastPlanRunID: "R2", lastRefineRunID: "R3"}
	s.Items["I2"] = &Item{ID: "I2", Amend: &PlanAmend{Reason: "split"}}
	s.Slices["I1.1"] = &Slice{ID: "I1.1", ItemID: "I1", LastRunID: "R1"}
	s.Slices["I2.1"] = &Slice{ID: "I2.1", ItemID: "I2"}
	s.Runs["R1"] = &Run{ID: "R1", SliceID: "I1.1", Closed: true, ClosedReason: CloseSubmitted}
	s.Runs["R2"] = &Run{ID: "R2", Stage: StagePlan, ItemID: "I1", Closed: true, ClosedReason: CloseReleased}
	s.Runs["R3"] = &Run{ID: "R3", Stage: StageRefine, ItemID: "I1", Closed: true, ClosedReason: CloseReleased}
	s.Runs["R4"] = &Run{ID: "R4", Stage: StageRelease, ItemID: "I1", Closed: true, ClosedReason: CloseReleased}
	s.Runs["R9"] = &Run{ID: "R9", SliceID: "I3.1", Closed: true, ClosedReason: CloseLeaseExpired, RemoteTask: "T-unrelated"}
	release, _ := s.ReleaseHistoryOf("I1")
	none, _ := s.ReleaseHistoryOf("I2")
	histories := map[string]any{
		"slice": s.sliceHistory(s.Slices["I1.1"], nil), "plan": s.planHistory(s.Items["I1"]), "refine": s.refineHistory(s.Items["I1"]), "release": release,
		"first slice": s.sliceHistory(s.Slices["I2.1"], nil), "first plan": s.planHistory(s.Items["I2"]), "first refine": s.refineHistory(s.Items["I2"]), "first release": none,
	}
	for name, h := range histories {
		encoded, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "previous_remote_task") || strings.Contains(string(encoded), "T-unrelated") {
			t.Fatalf("%s history without a remote task = %s", name, encoded)
		}
	}
}
