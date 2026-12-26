package flow_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestNudgeRemoteTaskCoalescesAndRecordsOnlyTheRequest(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	ref := flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"}
	hosted := flow.WithDispatcher(ctx(), ref)
	result := h.ok(h.eng.Claim(hosted, "runner", "", "runner", "default", "I1.1"))
	claim, _ := flow.ClaimFrom(result)
	h.ok(h.eng.RecordRemoteTask(hosted, "runner", "", claim.RunID, "T-secret-1", []string{"status"}))

	for _, task := range []string{"", "unknown", "T-secret-1 ", "t-secret-1"} {
		if res := h.ok(h.eng.NudgeRemoteTask(ctx(), task)); len(res.Events) != 0 {
			t.Fatalf("task %q recorded %d events", task, len(res.Events))
		}
	}
	before := h.eng.RecoverableRuns(ref, "runner", "execute", h.clock.now)
	if len(before) != 1 || before[0].Nudged {
		t.Fatalf("run starts nudged: %+v", before)
	}
	first := h.ok(h.eng.NudgeRemoteTask(ctx(), "T-secret-1"))
	if len(first.Events) != 1 || first.Events[0].Type != flow.EvRemoteTaskNudged || first.Events[0].Actor != flow.SystemActor {
		t.Fatalf("first nudge events = %+v", first.Events)
	}
	if strings.Contains(string(first.Events[0].Data), "T-secret-1") {
		t.Fatalf("event carries the task: %s", first.Events[0].Data)
	}
	for range 3 {
		if again := h.ok(h.eng.NudgeRemoteTask(ctx(), "T-secret-1")); len(again.Events) != 0 {
			t.Fatal("repeated nudge recorded another request")
		}
	}
	if after := h.reload().RecoverableRuns(ref, "runner", "execute", h.clock.now); len(after) != 1 || !after[0].Nudged || after[0].Task != "T-secret-1" {
		t.Fatalf("nudge did not survive replay: %+v", after)
	}
	h.ok(h.eng.ReleaseRun(hosted, "runner", "", claim.RunID))
	if closed := h.ok(h.eng.NudgeRemoteTask(ctx(), "T-secret-1")); len(closed.Events) != 0 {
		t.Fatal("closed run was nudged")
	}
}

func TestNudgeRemoteTaskIgnoresLocalRuns(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	h.ok(h.eng.Claim(ctx(), "runner", "", "runner", "default", "I1.1"))
	if res := h.ok(h.eng.NudgeRemoteTask(ctx(), "T1")); len(res.Events) != 0 {
		t.Fatal("run without a recorded task was nudged")
	}
}
