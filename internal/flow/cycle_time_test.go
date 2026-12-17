package flow_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func sliceCycle(t *testing.T, eng *flow.Engine, id string) *flow.CycleTime {
	t.Helper()
	var out *flow.CycleTime
	eng.View(func(s *flow.State) { out = s.SliceView(id).CycleTime })
	return out
}

func wantCycleSplit(t *testing.T, got *flow.CycleTime, ci, rework, rerun, unattributed time.Duration) {
	t.Helper()
	if got == nil {
		t.Fatal("no cycle time")
	}
	want := []int64{int64(ci / time.Second), int64(rework / time.Second), int64(rerun / time.Second), int64(unattributed / time.Second)}
	have := []int64{got.WaitingOnCISeconds, got.ReworkRunsSeconds, got.RerunsSeconds, got.UnattributedSeconds}
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("split = %v, want %v (%+v)", have, want, got)
	}
}

func TestCycleTimeSplitsWaitingOnCIReworkRunsAndReruns(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Lease = time.Hour })
	rerun := "rerun_then_rework"
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerun}))
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	opened := h.clock.Now()
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	if c := sliceCycle(t, h.eng, id); c == nil || !c.OpenedAt.Equal(opened) || c.Phase != flow.CyclePhaseWaitingOnCI {
		t.Fatalf("PR open did not start the clock waiting on CI: %+v", c)
	}

	h.clock.advance(10 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseReworkRun {
		t.Fatalf("red checks did not start a rework run: %+v", c)
	}
	run := h.claim("fixer")
	h.clock.advance(20 * time.Minute)
	h.ok(h.eng.Submit(ctx(), "fixer", "", run.RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))

	h.clock.advance(8 * time.Minute)
	h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "", id, "sha-2", h.clock.Now()))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseRerun {
		t.Fatalf("re-run not tracked: %+v", c)
	}
	h.clock.advance(4 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-2", true, true))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))

	c := sliceCycle(t, h.eng, id)
	wantCycleSplit(t, c, 18*time.Minute, 20*time.Minute, 4*time.Minute, 2*time.Minute)
	if !c.ReadyAt.Equal(opened.Add(44*time.Minute)) || c.Phase != "" || !c.PhaseSince.IsZero() || c.IncompleteRead {
		t.Fatalf("ready not recorded: %+v", c)
	}

	h.clock.advance(time.Hour)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-2", false))
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, c) {
		t.Fatalf("time after the first move into review changed the measurement: %+v, want %+v", got, c)
	}
	h.eng = h.reload()
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, c) {
		t.Fatalf("replay derived a different measurement: %+v, want %+v", got, c)
	}
}

func TestCycleTimeReworkGuardRerunCountsAsRerun(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
	run := h.claim("fixer")
	h.clock.advance(7 * time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: "sha-1", Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	h.clock.advance(5 * time.Minute)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: "sha-1", Kind: flow.ReworkGuardRelease, Detail: "failed again after re-run"}))
	h.clock.advance(6 * time.Minute)
	c := sliceCycle(t, h.eng, id)
	wantCycleSplit(t, c, 3*time.Minute, 7*time.Minute, 5*time.Minute, 0)
	if c.Phase != flow.CyclePhaseReworkRun || !c.ReadyAt.IsZero() {
		t.Fatalf("a repeat failure after the guard's re-run must be back in a rework run: %+v", c)
	}
}

func TestCycleTimeIncompleteReadContributesNoTime(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(5 * time.Minute)
	h.ok(h.eng.ChecksReportIncomplete(ctx(), "github", "", flow.ChecksIncompleteRequest{SliceID: id, HeadSHA: "sha-1", Detail: "base result unreadable"}))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseUnread || !c.IncompleteRead {
		t.Fatalf("incomplete read not tracked: %+v", c)
	}
	h.clock.advance(30 * time.Minute)
	h.ok(h.eng.ChecksReportComplete(ctx(), "github", "", id, "sha-1", "complete report read"))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))

	c := sliceCycle(t, h.eng, id)
	wantCycleSplit(t, c, 8*time.Minute, 0, 0, 31*time.Minute)
	if !c.IncompleteRead || c.ReadyAt.Sub(c.OpenedAt) != 39*time.Minute {
		t.Fatalf("incomplete read must be flagged and its span left unattributed: %+v", c)
	}
}

func TestCycleTimeNotMeasuredWithoutAnObservedOpen(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	if c := sliceCycle(t, h.eng, id); c != nil {
		t.Fatalf("a slice with no PR has a cycle time: %+v", c)
	}
	h.toReview(id)
	if c := sliceCycle(t, h.eng, id); c == nil || c.ReadyAt.IsZero() || c.WaitingOnCISeconds != 0 {
		t.Fatalf("same-instant open and ready must measure zero: %+v", c)
	}
}

func TestCycleTimeNotStartedForAdoptedPROrPushAfterReview(t *testing.T) {
	h := newHarness(t, nil)
	req := adoption()
	h.ok(h.eng.AdoptPR(ctx(), "github", "", req))
	h.ok(h.eng.PROpened(ctx(), "github", "", "I1.1", req.Repo, req.Number, "abd"))
	if c := sliceCycle(t, h.eng, "I1.1"); c != nil {
		t.Fatalf("an adopted PR has no observed open, so a push to it must not start the clock: %+v", c)
	}
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", "I1.1", "abd", true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", "I1.1"))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", "I1.1", "abd", false))
	claim := h.claim("example")
	h.clock.advance(10 * time.Minute)
	h.ok(h.eng.Submit(ctx(), "agent", "", claim.RunID, req.Branch))
	h.ok(h.eng.PROpened(ctx(), "github", "", "I1.1", req.Repo, req.Number, "def"))
	if sl := h.slice("I1.1"); sl.Status != flow.SlicePROpen {
		t.Fatalf("rework push must reopen the slice for this test to mean anything: %s", sl.Status)
	}
	if c := sliceCycle(t, h.eng, "I1.1"); c != nil {
		t.Fatalf("a rework push after review started a measurement: %+v", c)
	}
	h.eng = h.reload()
	if c := sliceCycle(t, h.eng, "I1.1"); c != nil {
		t.Fatalf("replay started a measurement: %+v", c)
	}
}

func TestCycleTimeBaseRedClearDuringGuardAskStaysUnattributed(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
	run := h.claim("fixer")
	h.clock.advance(7 * time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: "sha-1", Kind: flow.ReworkGuardAsk, Detail: "lint (cannot re-run)"}))
	h.clock.advance(5 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseA, "lint", flow.BaseCheckFailure)))
	h.clock.advance(4 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseB, "lint", flow.BaseCheckSuccess)))
	if asks := openDecideAsks(h, id); len(asks) != 1 || h.slice(id).BaseRed != nil {
		t.Fatalf("want the guard's ask still open after the base-red hold cleared: %+v", asks)
	}
	h.clock.advance(6 * time.Minute)
	c := sliceCycle(t, h.eng, id)
	if c.Phase != flow.CyclePhaseWaiting {
		t.Fatalf("clearing the base-red hold left the guard's ask: %+v", c)
	}
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
	wantCycleSplit(t, sliceCycle(t, h.eng, id), 3*time.Minute, 7*time.Minute, 0, 15*time.Minute)
}

func TestCycleTimeBaseRedClearWithoutAskReturnsToCI(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseA, "build", flow.BaseCheckFailure)))
	h.clock.advance(5 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseB, "build", flow.BaseCheckSuccess)))
	h.clock.advance(4 * time.Minute)
	c := sliceCycle(t, h.eng, id)
	if c.Phase != flow.CyclePhaseWaitingOnCI {
		t.Fatalf("a cleared base-red hold with no ask open must return to waiting on CI: %+v", c)
	}
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", true))
	wantCycleSplit(t, sliceCycle(t, h.eng, id), 6*time.Minute, 0, 0, 5*time.Minute)
}

func TestCycleTimeConflictReworkClearedAtHeadStopsReworkTime(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.PRRework(ctx(), "github", "", id, "sha-1", flow.ResumeConflictsWithBase, "", flow.ReworkOutcome{}))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseReworkRun {
		t.Fatalf("conflict rework did not start a rework run: %+v", c)
	}
	h.clock.advance(5 * time.Minute)
	wantEventTypes(t, h.ok(h.eng.ClearConflictReworkAtHead(ctx(), "github", "", id, "acme/app", 10, "sha-1")), flow.EvReworkCleared)
	if sl := h.slice(id); sl.Status != flow.SlicePROpen || sl.Rework {
		t.Fatalf("clear at head must leave the slice open with no rework for this test to mean anything: %+v", sl)
	}
	c := sliceCycle(t, h.eng, id)
	if c.Phase != flow.CyclePhaseWaitingOnCI {
		t.Fatalf("a rework cleared at the same head must leave the rework run: %+v", c)
	}
	h.clock.advance(9 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", true))
	wantCycleSplit(t, sliceCycle(t, h.eng, id), 11*time.Minute, 5*time.Minute, 0, 0)
	before := sliceCycle(t, h.eng, id)
	h.eng = h.reload()
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("replay derived a different measurement: %+v, want %+v", got, before)
	}
}

func TestCycleTimeBaseRedClearDuringRunReturnsToRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase string
		start func(h *harness, id string)
	}{
		{"rework run", flow.CyclePhaseReworkRun, func(h *harness, id string) {
			h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
		}},
		{"rerun", flow.CyclePhaseRerun, func(h *harness, id string) {
			h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "", id, "sha-1", h.clock.Now()))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(cfg *flow.Config) { cfg.Lease = time.Hour })
			rerun := "rerun_then_rework"
			h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerun}))
			h.backlog(1)
			h.approvedItem("I1", 1)
			id := h.claim("runner").SliceID
			h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
			h.clock.advance(3 * time.Minute)
			tc.start(h, id)
			if c := sliceCycle(t, h.eng, id); c.Phase != tc.phase {
				t.Fatalf("run not tracked: %+v", c)
			}
			h.clock.advance(4 * time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseA, "build", flow.BaseCheckFailure)))
			if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaiting {
				t.Fatalf("base-red hold not tracked: %+v", c)
			}
			h.clock.advance(5 * time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseB, "build", flow.BaseCheckSuccess)))
			if c := sliceCycle(t, h.eng, id); c.Phase != tc.phase {
				t.Fatalf("a cleared base-red hold must return to the run it interrupted: %+v", c)
			}
			h.clock.advance(6 * time.Minute)
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
			if tc.phase == flow.CyclePhaseReworkRun {
				wantCycleSplit(t, sliceCycle(t, h.eng, id), 3*time.Minute, 10*time.Minute, 0, 5*time.Minute)
			} else {
				wantCycleSplit(t, sliceCycle(t, h.eng, id), 3*time.Minute, 0, 10*time.Minute, 5*time.Minute)
			}
			h.clock.advance(2 * time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-2", baseA, "build", flow.BaseCheckFailure)))
			h.clock.advance(time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-2", baseB, "build", flow.BaseCheckSuccess)))
			if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingOnCI {
				t.Fatalf("a later hold over waiting on CI restored a stale run: %+v", c)
			}
		})
	}
}

func TestCycleTimeBaseRedClearOverIncompleteReportStaysUnread(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.ChecksReportIncomplete(ctx(), "github", "", flow.ChecksIncompleteRequest{SliceID: id, HeadSHA: "sha-1", Detail: "base result unreadable"}))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseA, "build", flow.BaseCheckFailure)))
	h.clock.advance(4 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseB, "build", flow.BaseCheckSuccess)))
	if h.slice(id).ChecksIncomplete == nil {
		t.Fatal("the report must still be incomplete for this test to mean anything")
	}
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseUnread || !c.IncompleteRead {
		t.Fatalf("a cleared base-red hold over an incomplete report must stay unread: %+v", c)
	}
	h.clock.advance(5 * time.Minute)
	h.ok(h.eng.ChecksReportComplete(ctx(), "github", "", id, "sha-1", "complete report read"))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingOnCI {
		t.Fatalf("a completed report with no hold left must return to waiting on CI: %+v", c)
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", true))
	wantCycleSplit(t, sliceCycle(t, h.eng, id), 3*time.Minute, 0, 0, 12*time.Minute)
}
