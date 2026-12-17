package flow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDropStreakEndsAtASupersededRun(t *testing.T) {
	start := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	findings := func(reasons ...string) []FlowFinding {
		s := NewState()
		s.Items["I1"] = &Item{ID: "I1", Workstream: DefaultWorkstream}
		for i, reason := range reasons {
			id := fmt.Sprintf("R%d", i+1)
			s.Runs[id] = &Run{ID: id, Stage: "plan", ItemID: "I1", Closed: true, ClosedReason: reason,
				StartedAt: start.Add(time.Duration(i) * time.Minute), ClosedAt: start.Add(time.Duration(i)*time.Minute + time.Second)}
		}
		return s.DropStreakFindings(DefaultWorkstream)
	}
	if got := findings(CloseReleased, CloseLeaseExpired, CloseReleased); len(got) != 1 {
		t.Fatalf("three drops = %+v", got)
	}
	if got := findings(CloseReleased, CloseLeaseExpired, CloseReleased, CloseSuperseded); len(got) != 0 {
		t.Fatalf("a streak stayed open after a superseded close: %+v", got)
	}
	if got := findings(CloseReleased, CloseReleased, CloseSuperseded, CloseLeaseExpired, CloseReleased); len(got) != 0 {
		t.Fatalf("drops before a superseded close counted toward the next streak: %+v", got)
	}
	if got := findings(CloseSuperseded, CloseSuperseded, CloseSuperseded); len(got) != 0 {
		t.Fatalf("superseded runs fired: %+v", got)
	}
	got := findings(CloseReleased, CloseSuperseded, CloseLeaseExpired, CloseReleased, CloseReleased)
	if len(got) != 1 || got[0].Key != "I1" || got[0].Occurrence != "R3" || strings.Contains(got[0].Details, "R1 ") ||
		got[0].Summary != "item I1: runs dropped 3 times in a row, no report since "+start.Add(time.Minute+time.Second).Format(time.RFC3339) {
		t.Fatalf("a streak after a superseded close = %+v", got)
	}
	if got := findings(CloseReleased, CloseReported, CloseReleased, CloseReleased); len(got) != 0 {
		t.Fatalf("a report did not end the streak: %+v", got)
	}
}

func TestDropStreakFindingsListsEveryStreakPastTheBatchCap(t *testing.T) {
	start := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	s := NewState()
	streaks := maxFindingsPerBatch + 20
	for i := range streaks {
		item := fmt.Sprintf("I%d", i+1)
		s.Items[item] = &Item{ID: item, Workstream: DefaultWorkstream}
		for j := range DefaultDropStreakThreshold {
			id := fmt.Sprintf("R%d", i*DefaultDropStreakThreshold+j+1)
			at := start.Add(time.Duration(j) * time.Minute)
			s.Runs[id] = &Run{ID: id, Stage: "plan", ItemID: item, Closed: true, ClosedReason: CloseReleased, StartedAt: at, ClosedAt: at.Add(time.Second)}
		}
	}
	got := s.DropStreakFindings(DefaultWorkstream)
	if len(got) != streaks {
		t.Fatalf("findings = %d, want %d", len(got), streaks)
	}
	keys := map[string]bool{}
	for _, f := range got {
		keys[f.Key] = true
	}
	if len(keys) != streaks || !keys[fmt.Sprintf("I%d", streaks)] {
		t.Fatalf("findings missed streaks: %d distinct keys", len(keys))
	}
}

func TestDropStreakDetailsCarryEachRunsGiveUpReason(t *testing.T) {
	start := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	s := NewState()
	s.Items["I1"] = &Item{ID: "I1", Workstream: DefaultWorkstream}
	secret := "ghp_" + strings.Repeat("A", 36)
	runs := []struct{ reason, giveUp, actNext string }{
		{CloseReleased, "", ""},
		{CloseLeaseExpired, "lease expired before the run reported", ActNextRunner},
		{CloseReleased, "stored by an older binary " + secret, ActNextOperator},
		{CloseReleased, strings.Repeat("long ", 120), ActNextOwner},
	}
	for i, r := range runs {
		id := fmt.Sprintf("R%d", i+1)
		at := start.Add(time.Duration(i) * time.Minute)
		s.Runs[id] = &Run{ID: id, Stage: "plan", ItemID: "I1", Closed: true, ClosedReason: r.reason, GiveUpReason: r.giveUp, ActNext: r.actNext, StartedAt: at, ClosedAt: at.Add(time.Second)}
	}
	got := s.DropStreakFindings(DefaultWorkstream)
	if len(got) != 1 {
		t.Fatalf("findings = %+v", got)
	}
	lines := strings.Split(got[0].Details, "\n")
	at := func(i int) string { return start.Add(time.Duration(i)*time.Minute + time.Second).Format(time.RFC3339) }
	want := []string{
		"Latest dropped runs of item I1 (item I1 on the board):",
		"- R1 released at " + at(0),
		"- R2 lease_expired at " + at(1) + ": lease expired before the run reported (act next: runner)",
		"- R3 released at " + at(2) + ": stored by an older binary [redacted] (act next: operator)",
	}
	if len(lines) != 5 || !slices.Equal(lines[:4], want) {
		t.Fatalf("details = %q", got[0].Details)
	}
	long := strings.TrimSpace(strings.Repeat("long ", 120))
	if wantLong := "- R4 released at " + at(3) + ": " + string([]rune(long)[:dropStreakReasonRunes-1]) + "… (act next: owner)"; lines[4] != wantLong {
		t.Fatalf("long reason line = %q", lines[4])
	}
	if strings.Contains(got[0].Details, secret) {
		t.Fatal("credential shown in a finding")
	}
}

func TestDropStreakDetailsWithFullReasonsStayWithinFindingLimits(t *testing.T) {
	start := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	s := NewState()
	s.Items["I1"] = &Item{ID: "I1", Workstream: DefaultWorkstream}
	for i := range dropStreakDetailRuns + 2 {
		id := fmt.Sprintf("R%d", 1000000+i)
		at := start.Add(time.Duration(i) * time.Minute)
		s.Runs[id] = &Run{ID: id, Stage: "plan", ItemID: "I1", Closed: true, ClosedReason: CloseLeaseExpired, GiveUpReason: strings.Repeat("é", GiveUpReasonLimit/2), ActNext: ActNextOperator, StartedAt: at, ClosedAt: at.Add(time.Second)}
	}
	got := s.DropStreakFindings(DefaultWorkstream)
	if len(got) != 1 || !validDetails(got[0].Details) {
		t.Fatalf("details of %d runes are not valid finding details", utf8.RuneCountInString(got[0].Details))
	}
}
