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
	taken, err := h.eng.TakeRecoverableRuns(hosted, ref, "runner", "execute", h.clock.now)
	if err != nil || len(taken) != 1 || !taken[0].Nudged {
		t.Fatalf("taking the nudge = %+v, %v", taken, err)
	}
	if again, err := h.eng.TakeRecoverableRuns(hosted, ref, "runner", "execute", h.clock.now); err != nil || len(again) != 1 || again[0].Nudged {
		t.Fatalf("delivered nudge reported twice: %+v, %v", again, err)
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

func TestLaterNudgeForAnOpenRunIsNotDropped(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	ref := flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"}
	hosted := flow.WithDispatcher(ctx(), ref)
	result := h.ok(h.eng.Claim(hosted, "runner", "", "runner", "default", "I1.1"))
	claim, _ := flow.ClaimFrom(result)
	h.ok(h.eng.RecordRemoteTask(hosted, "runner", "", claim.RunID, "T-secret-2", []string{"status"}))

	// A start webhook nudges, and the dispatcher's read delivers it.
	if first := h.ok(h.eng.NudgeRemoteTask(ctx(), "T-secret-2")); len(first.Events) != 1 {
		t.Fatalf("start nudge events = %+v", first.Events)
	}
	if peek := h.eng.RecoverableRuns(ref, "runner", "execute", h.clock.now); len(peek) != 1 || !peek[0].Nudged {
		t.Fatalf("read-only listing = %+v", peek)
	}
	taken, err := h.eng.TakeRecoverableRuns(hosted, ref, "runner", "execute", h.clock.now)
	if err != nil || len(taken) != 1 || !taken[0].Nudged {
		t.Fatalf("delivering the start nudge = %+v, %v", taken, err)
	}
	delivered := h.eng.LastSeq()
	if last := h.eng.EventsAfter(delivered-1, 0)[0]; last.Type != flow.EvRemoteTaskNudgeDelivered || strings.Contains(string(last.Data), "T-secret-2") {
		t.Fatalf("delivery event = %s %s", last.Type, last.Data)
	}

	// The completion webhook for the same, still-open run records a fresh request.
	second := h.ok(h.eng.NudgeRemoteTask(ctx(), "T-secret-2"))
	if len(second.Events) != 1 || second.Events[0].Type != flow.EvRemoteTaskNudged {
		t.Fatalf("completion nudge after delivery was dropped: %+v", second.Events)
	}
	if replay := h.ok(h.eng.NudgeRemoteTask(ctx(), "T-secret-2")); len(replay.Events) != 0 {
		t.Fatal("replayed completion nudge recorded a second outstanding request")
	}
	reloaded := h.reload()
	if after := reloaded.RecoverableRuns(ref, "runner", "execute", h.clock.now); len(after) != 1 || !after[0].Nudged {
		t.Fatalf("completion nudge did not survive replay: %+v", after)
	}
}
