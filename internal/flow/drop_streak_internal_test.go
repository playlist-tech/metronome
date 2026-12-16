package flow

import (
	"fmt"
	"strings"
	"testing"
	"time"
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
