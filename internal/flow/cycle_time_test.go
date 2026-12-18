package flow_test

import (
	"bytes"
	"encoding/json"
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

type parts struct {
	ci, rework, rerun, review, base, reviewer, merge, other time.Duration
}

func (p parts) split() flow.CycleSplit {
	sec := func(d time.Duration) int64 { return int64(d / time.Second) }
	s := flow.CycleSplit{
		WaitingOnCISeconds:          sec(p.ci),
		FixingFailedChecks:          flow.FailedChecksSplit{Seconds: sec(p.rework) + sec(p.rerun), ReworkRunsSeconds: sec(p.rework), RerunsSeconds: sec(p.rerun)},
		FixingReviewFeedbackSeconds: sec(p.review),
		FixingBaseConflictsSeconds:  sec(p.base),
		WaitingForReviewerSeconds:   sec(p.reviewer),
		WaitingForMergeSeconds:      sec(p.merge),
		OtherSeconds:                sec(p.other),
	}
	s.TotalSeconds = partsSum(s)
	return s
}

func partsSum(s flow.CycleSplit) int64 {
	return s.WaitingOnCISeconds + s.FixingFailedChecks.Seconds + s.FixingReviewFeedbackSeconds + s.FixingBaseConflictsSeconds +
		s.WaitingForReviewerSeconds + s.WaitingForMergeSeconds + s.OtherSeconds
}

func wantSplitAddsUp(t *testing.T, got *flow.CycleTime) {
	t.Helper()
	if got == nil || got.Split == nil {
		t.Fatalf("merged PR not measured: %+v", got)
	}
	s := got.Split
	total := int64(got.MergedAt.Sub(got.OpenedAt) / time.Second)
	if s.TotalSeconds != total || partsSum(*s) != total ||
		s.FixingFailedChecks.Seconds != s.FixingFailedChecks.ReworkRunsSeconds+s.FixingFailedChecks.RerunsSeconds {
		t.Fatalf("parts do not add up to merge minus open (%d s): %+v", total, *s)
	}
	for _, part := range []int64{s.WaitingOnCISeconds, s.FixingFailedChecks.ReworkRunsSeconds, s.FixingFailedChecks.RerunsSeconds,
		s.FixingReviewFeedbackSeconds, s.FixingBaseConflictsSeconds, s.WaitingForReviewerSeconds, s.WaitingForMergeSeconds, s.OtherSeconds} {
		if part < 0 {
			t.Fatalf("negative part: %+v", *s)
		}
	}
}

func wantSplit(t *testing.T, got *flow.CycleTime, want parts) {
	t.Helper()
	wantSplitAddsUp(t, got)
	if w := want.split(); *got.Split != w {
		t.Fatalf("split = %+v, want %+v", *got.Split, w)
	}
}

func (h *harness) merge(id string) *flow.CycleTime {
	h.t.Helper()
	pr := h.slice(id).PR
	h.ok(h.eng.PRMergedWith(ctx(), "github", "", id, "rev", flow.MergedPR{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA}, flow.MergeDetails{}))
	return sliceCycle(h.t, h.eng, id)
}

func wantUnmeasured(t *testing.T, c *flow.CycleTime) {
	t.Helper()
	if c == nil || c.Split != nil || c.Excluded != nil || !c.ReadyAt.IsZero() || !c.MergedAt.IsZero() {
		t.Fatalf("an unmerged PR must carry no ready time and no split: %+v", c)
	}
}

func TestCycleTimeSplitsOpenToMerge(t *testing.T) {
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
	if c.Phase != flow.CyclePhaseWaitingForReviewer {
		t.Fatalf("the clock must keep running in review, waiting for a reviewer: %+v", c)
	}
	wantUnmeasured(t, c)

	h.clock.advance(30 * time.Minute)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-2", "rev"))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingForMerge {
		t.Fatalf("approval must start the wait for merge: %+v", c)
	}
	wantUnmeasured(t, sliceCycle(t, h.eng, id))
	h.clock.advance(15 * time.Minute)
	c = h.merge(id)
	wantSplit(t, c, parts{ci: 18 * time.Minute, rework: 20 * time.Minute, rerun: 4 * time.Minute, reviewer: 30 * time.Minute, merge: 15 * time.Minute, other: 2 * time.Minute})
	if !c.ReadyAt.Equal(opened.Add(44*time.Minute)) || !c.MergedAt.Equal(opened.Add(89*time.Minute)) || c.Phase != "" ||
		!c.PhaseSince.IsZero() || c.IncompleteRead || c.Excluded != nil {
		t.Fatalf("ready and merge not recorded: %+v", c)
	}

	h.clock.advance(time.Hour)
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, c) {
		t.Fatalf("time after the merge changed the measurement: %+v, want %+v", got, c)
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
	if c.Phase != flow.CyclePhaseReworkRun {
		t.Fatalf("a repeat failure after the guard's re-run must be back in a rework run: %+v", c)
	}
	wantUnmeasured(t, c)
	again := h.claim("fixer")
	h.ok(h.eng.Submit(ctx(), "fixer", "", again.RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-2", true))
	wantSplit(t, h.merge(id), parts{ci: 5 * time.Minute, rework: 13 * time.Minute, rerun: 5 * time.Minute})
}

func TestCycleTimeIncompleteReadExcludesThePR(t *testing.T) {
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
	h.clock.advance(time.Minute)

	c := h.merge(id)
	want := &flow.CycleExclusion{Reason: flow.CycleExcludedUnreadable, Event: flow.EvChecksCompleted}
	if !c.IncompleteRead || c.Split != nil || !reflect.DeepEqual(c.Excluded, want) || c.MergedAt.Sub(c.OpenedAt) != 40*time.Minute {
		t.Fatalf("a PR whose check report could not be read must be excluded, naming the event, not given a split: %+v", c)
	}
	var views []flow.Slice
	h.eng.View(func(s *flow.State) { views = []flow.Slice{s.SliceView(id)} })
	if got := flow.CountCycleTimes(views); got == nil || got.Measured != 0 || got.Excluded != 1 || got.Unreadable[flow.EvChecksCompleted] != 1 {
		t.Fatalf("counts must state the excluded PR and its unreadable event: %+v", got)
	}
}

func TestCycleTimeSameInstantOpenReadyAndMergeMeasuresZero(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	if c := sliceCycle(t, h.eng, id); c != nil {
		t.Fatalf("a slice with no PR has a cycle time: %+v", c)
	}
	h.toReview(id)
	wantUnmeasured(t, sliceCycle(t, h.eng, id))
	c := h.merge(id)
	wantSplit(t, c, parts{})
	if !c.ReadyAt.Equal(c.OpenedAt) || !c.MergedAt.Equal(c.OpenedAt) {
		t.Fatalf("same-instant open, ready and merge: %+v", c)
	}
}

func TestCycleTimeDroppedSliceIsNotMeasured(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	h.clock.advance(time.Hour)
	h.ok(h.eng.DropSlice(ctx(), "pat", "", id, "not needed"))
	c := sliceCycle(t, h.eng, id)
	wantUnmeasured(t, c)
	if c.Phase != "" {
		t.Fatalf("a dropped slice's clock must stop: %+v", c)
	}
}

func TestCycleTimeAdoptedPRIsExcludedForItsMissingOpen(t *testing.T) {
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
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", "I1.1", "def", true))
	h.clock.advance(time.Minute)
	c := h.merge("I1.1")
	want := &flow.CycleExclusion{Reason: flow.CycleExcludedMissing, Event: flow.EvPROpened}
	if c == nil || c.Split != nil || !reflect.DeepEqual(c.Excluded, want) || !c.OpenedAt.IsZero() {
		t.Fatalf("a merged PR with no recorded open must be excluded, naming pr_opened, not given a zero split: %+v", c)
	}
	var views []flow.Slice
	h.eng.View(func(s *flow.State) { views = []flow.Slice{s.SliceView("I1.1")} })
	if got := flow.CountCycleTimes(views); got == nil || got.Measured != 0 || got.Excluded != 1 || got.Missing[flow.EvPROpened] != 1 {
		t.Fatalf("counts must state the excluded PR and its missing event: %+v", got)
	}
}

func TestCycleTimeBaseRedClearDuringGuardAskStaysOther(t *testing.T) {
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
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseHeld {
		t.Fatalf("clearing the base-red hold left the guard's ask: %+v", c)
	}
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", true))
	wantSplit(t, h.merge(id), parts{ci: 3 * time.Minute, rework: 7 * time.Minute, other: 15 * time.Minute})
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
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingOnCI {
		t.Fatalf("a cleared base-red hold with no ask open must return to waiting on CI: %+v", c)
	}
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", true))
	wantSplit(t, h.merge(id), parts{ci: 6 * time.Minute, other: 5 * time.Minute})
}

func TestCycleTimeBaseRedClearAfterGreenChecksKeepsReviewAndMergeWaits(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
	h.clock.advance(5 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseA, "build", flow.BaseCheckFailure)))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseHeld {
		t.Fatalf("base-red hold not tracked: %+v", c)
	}
	h.clock.advance(4 * time.Minute)
	// A fix pushed outside a run moves the head while the base-red hold is still raised: the fix records green checks
	// itself, so the track is plain waiting and the poller sends no further checks_completed at sha-2.
	wantEventTypes(t, h.ok(h.eng.ReworkFixed(ctx(), "github", "fixed", id, "acme/app", 10, "sha-2", "sam")), flow.EvPROpened, flow.EvChecksCompleted, flow.EvReworkFixed)
	if sl := h.slice(id); sl.BaseRed == nil || sl.Status != flow.SliceInReview || !sl.PR.ChecksRecorded || !sl.PR.ChecksGreen {
		t.Fatalf("the fix must leave the base-red hold raised and the slice in review with green checks for this test to mean anything: %+v", sl)
	}
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagResolved, flow.EvBaseRedCleared)
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingForReviewer {
		t.Fatalf("a base-red clear after green checks must not wait on CI: %+v", c)
	}
	h.clock.advance(29 * time.Minute)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-2", "rev"))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingForMerge {
		t.Fatalf("approval after a base-red clear must wait for merge: %+v", c)
	}
	h.clock.advance(20 * time.Minute)
	before := h.merge(id)
	wantSplit(t, before, parts{ci: 3 * time.Minute, rework: 5 * time.Minute, other: 4 * time.Minute, reviewer: 30 * time.Minute, merge: 20 * time.Minute})
	h.eng = h.reload()
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("replay derived a different measurement: %+v, want %+v", got, before)
	}
}

func TestCycleTimeConflictReworkCountsAsFixingBaseConflicts(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.PRRework(ctx(), "github", "", id, "sha-1", flow.ResumeConflictsWithBase, "", flow.ReworkOutcome{}))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseFixingBaseConflicts {
		t.Fatalf("conflict rework did not start fixing base conflicts: %+v", c)
	}
	h.clock.advance(5 * time.Minute)
	wantEventTypes(t, h.ok(h.eng.ClearConflictReworkAtHead(ctx(), "github", "", id, "acme/app", 10, "sha-1")), flow.EvReworkCleared)
	if sl := h.slice(id); sl.Status != flow.SlicePROpen || sl.Rework {
		t.Fatalf("clear at head must leave the slice open with no rework for this test to mean anything: %+v", sl)
	}
	// No checks result is recorded at sha-1 yet, so the checks are still pending: the clear goes back to waiting on CI
	// and the first checks report, a change from no result, ends it.
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingOnCI {
		t.Fatalf("a rework cleared at the same head with checks pending must wait on CI: %+v", c)
	}
	h.clock.advance(9 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", true))
	before := h.merge(id)
	wantSplit(t, before, parts{ci: 11 * time.Minute, base: 5 * time.Minute})
	h.eng = h.reload()
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("replay derived a different measurement: %+v, want %+v", got, before)
	}
}

func TestCycleTimeConflictReworkClearedWithGreenChecksBooksReviewAndMergeWaits(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", true))
	h.clock.advance(time.Minute)
	h.ok(h.eng.PRRework(ctx(), "github", "", id, "sha-1", flow.ResumeConflictsWithBase, "", flow.ReworkOutcome{}))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseFixingBaseConflicts {
		t.Fatalf("conflict rework did not start fixing base conflicts: %+v", c)
	}
	h.clock.advance(5 * time.Minute)
	wantEventTypes(t, h.ok(h.eng.ClearConflictReworkAtHead(ctx(), "github", "", id, "acme/app", 10, "sha-1")), flow.EvReworkCleared)
	if sl := h.slice(id); sl.Status != flow.SlicePROpen || sl.Rework || !sl.PR.ChecksRecorded || !sl.PR.ChecksGreen {
		t.Fatalf("clear at head must leave the slice open, with no rework and green checks, for this test to mean anything: %+v", sl)
	}
	// The poller sends no checks_completed here: the recorded result is already green and the clear did not change it.
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaiting {
		t.Fatalf("a rework cleared at the same head with green checks must not wait on CI: %+v", c)
	}
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.clock.advance(30 * time.Minute)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-1", "rev"))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingForMerge {
		t.Fatalf("approval after a green same-head clear must wait for merge: %+v", c)
	}
	h.clock.advance(20 * time.Minute)
	before := h.merge(id)
	wantSplit(t, before, parts{ci: 3 * time.Minute, base: 5 * time.Minute, reviewer: 30 * time.Minute, merge: 20 * time.Minute, other: 3 * time.Minute})
	h.eng = h.reload()
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("replay derived a different measurement: %+v, want %+v", got, before)
	}
}

func TestCycleTimeBaseRedClearDuringRunReturnsToRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase string
		want  parts
		start func(h *harness, id string)
	}{
		{"rework run", flow.CyclePhaseReworkRun, parts{ci: 6 * time.Minute, rework: 10 * time.Minute, other: 6 * time.Minute}, func(h *harness, id string) {
			h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
		}},
		{"rerun", flow.CyclePhaseRerun, parts{ci: 6 * time.Minute, rerun: 10 * time.Minute, other: 6 * time.Minute}, func(h *harness, id string) {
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
			if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseHeld {
				t.Fatalf("base-red hold not tracked: %+v", c)
			}
			h.clock.advance(5 * time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseB, "build", flow.BaseCheckSuccess)))
			if c := sliceCycle(t, h.eng, id); c.Phase != tc.phase {
				t.Fatalf("a cleared base-red hold must return to the run it interrupted: %+v", c)
			}
			h.clock.advance(6 * time.Minute)
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
			h.clock.advance(2 * time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-2", baseA, "build", flow.BaseCheckFailure)))
			h.clock.advance(time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-2", baseB, "build", flow.BaseCheckSuccess)))
			if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingOnCI {
				t.Fatalf("a later hold over waiting on CI restored a stale run: %+v", c)
			}
			h.clock.advance(time.Minute)
			h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-2", true))
			wantSplit(t, h.merge(id), tc.want)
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
	if c := h.merge(id); c.Split != nil || c.Excluded == nil || c.Excluded.Event != flow.EvChecksCompleted {
		t.Fatalf("an incomplete read must exclude the PR: %+v", c)
	}
}

func TestCycleTimeReviewFeedbackRoundCountsAsFixingReviewFeedback(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Lease = time.Hour })
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(4 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.clock.advance(20 * time.Minute)
	h.ok(h.eng.PRChangesRequested(ctx(), "github", "", id, "rev"))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseFixingReviewFeedback {
		t.Fatalf("changes requested must start fixing review feedback: %+v", c)
	}
	run := h.claim("fixer")
	h.clock.advance(12 * time.Minute)
	h.ok(h.eng.Submit(ctx(), "fixer", "", run.RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-2", true, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.clock.advance(7 * time.Minute)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-2", "rev"))
	h.clock.advance(time.Minute)
	c := h.merge(id)
	wantSplit(t, c, parts{ci: 7 * time.Minute, review: 12 * time.Minute, reviewer: 27 * time.Minute, merge: time.Minute})
	if !c.ReadyAt.Equal(c.OpenedAt.Add(4 * time.Minute)) {
		t.Fatalf("ready_at must stay the first move into review: %+v", c)
	}
}

func approvedPR(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-1", "rev"))
	h.clock.advance(4 * time.Minute)
	return h, id
}

func TestCycleTimeOverlapBranchUpdateOverWaitingForMerge(t *testing.T) {
	h, id := approvedPR(t)
	h.ok(h.eng.BranchUpdateRequested(ctx(), "github", "", id, "sha-1", "", 0))
	if sl := h.slice(id); sl.Status != flow.SliceApproved {
		t.Fatalf("the slice must stay approved for the spans to overlap: %s", sl.Status)
	}
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseFixingBaseConflicts {
		t.Fatalf("fixing base conflicts must take precedence over waiting for merge: %+v", c)
	}
	h.clock.advance(5 * time.Minute)
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingOnCI {
		t.Fatalf("the updated head must wait on CI: %+v", c)
	}
	h.clock.advance(6 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-2", true, true))
	h.clock.advance(time.Minute)
	wantSplit(t, h.merge(id), parts{ci: 8 * time.Minute, base: 5 * time.Minute, reviewer: 3 * time.Minute, merge: 4 * time.Minute, other: time.Minute})
}

func TestCycleTimeOverlapRerunOverWaitingForMerge(t *testing.T) {
	h, id := approvedPR(t)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingForMerge {
		t.Fatalf("red checks after approval with no rework keep the wait for merge: %+v", c)
	}
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "", id, "sha-1", h.clock.Now()))
	if sl := h.slice(id); sl.Status != flow.SliceApproved {
		t.Fatalf("the slice must stay approved for the spans to overlap: %s", sl.Status)
	}
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseRerun {
		t.Fatalf("fixing failed checks must take precedence over waiting for merge: %+v", c)
	}
	h.clock.advance(6 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
	h.clock.advance(time.Minute)
	wantSplit(t, h.merge(id), parts{ci: 2 * time.Minute, rerun: 6 * time.Minute, reviewer: 3 * time.Minute, merge: 7 * time.Minute})
}

func TestCycleTimePartsAddUpToTheSecond(t *testing.T) {
	odd := func(minutes int) time.Duration { return time.Duration(minutes)*time.Minute + 1700*time.Millisecond }
	for _, tc := range []struct {
		name    string
		history func(h *harness, id string)
	}{
		{"green then merged", func(h *harness, id string) {
			h.clock.advance(odd(3))
			h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
			h.clock.advance(odd(1))
			h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
			h.clock.advance(odd(9))
			h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-1", "rev"))
			h.clock.advance(odd(2))
		}},
		{"rework run with a base-red hold over it", func(h *harness, id string) {
			h.clock.advance(odd(3))
			h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-1", false))
			run := h.claim("fixer")
			h.clock.advance(odd(4))
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseA, "build", flow.BaseCheckFailure)))
			h.clock.advance(odd(2))
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseB, "build", flow.BaseCheckSuccess)))
			h.clock.advance(odd(5))
			h.ok(h.eng.Submit(ctx(), "fixer", "", run.RunID, "metronome/"+id))
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
			h.clock.advance(odd(1))
			h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-2", true, true))
			h.clock.advance(odd(0))
		}},
		{"branch update and CI over the wait for merge", func(h *harness, id string) {
			h.clock.advance(odd(2))
			h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
			h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
			h.clock.advance(odd(6))
			h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-1", "rev"))
			h.clock.advance(odd(1))
			h.ok(h.eng.BranchUpdateRequested(ctx(), "github", "", id, "sha-1", "", 0))
			h.clock.advance(odd(2))
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
			h.clock.advance(odd(3))
			h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-2", true, true))
			h.clock.advance(odd(1))
		}},
		{"review round then a rerun", func(h *harness, id string) {
			h.clock.advance(odd(2))
			h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
			h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
			h.clock.advance(odd(5))
			h.ok(h.eng.PRChangesRequested(ctx(), "github", "", id, "rev"))
			run := h.claim("fixer")
			h.clock.advance(odd(8))
			h.ok(h.eng.Submit(ctx(), "fixer", "", run.RunID, "metronome/"+id))
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-2"))
			h.clock.advance(odd(2))
			h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "", id, "sha-2", h.clock.Now()))
			h.clock.advance(odd(3))
			h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-2", true, true))
			h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
			h.clock.advance(odd(4))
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
			h.clock.advance(300 * time.Millisecond)
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
			tc.history(h, id)
			got := h.merge(id)
			wantSplitAddsUp(t, got)
			if got.MergedAt.Sub(got.OpenedAt)%time.Second == 0 {
				t.Fatalf("history must end on a fractional second to test truncation: %v", got.MergedAt.Sub(got.OpenedAt))
			}
		})
	}
}

func TestCycleTimeReplayIsByteIdentical(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Lease = time.Hour })
	h.backlog(1)
	h.approvedItem("I1", 3)
	merged := h.claim("runner").SliceID
	h.toReview(merged)
	h.clock.advance(1500 * time.Millisecond)
	h.ok(h.eng.PRApproved(ctx(), "github", "", merged, "sha-"+merged, "rev"))
	h.clock.advance(time.Minute)
	h.merge(merged)
	open := h.claim("runner").SliceID
	h.toReview(open)
	h.clock.advance(time.Minute)

	board := func(eng *flow.Engine) []byte {
		t.Helper()
		var out []byte
		eng.View(func(s *flow.State) {
			var views []flow.Slice
			var cycles []*flow.CycleTime
			for _, id := range []string{"I1.1", "I1.2", "I1.3"} {
				views = append(views, s.SliceView(id))
				cycles = append(cycles, views[len(views)-1].CycleTime)
			}
			var err error
			if out, err = json.Marshal(struct {
				Cycles []*flow.CycleTime
				Counts *flow.CycleTimeCounts
			}{cycles, flow.CountCycleTimes(views)}); err != nil {
				t.Fatal(err)
			}
		})
		return out
	}
	live := board(h.eng)
	h.clock.advance(48 * time.Hour)
	if later := board(h.eng); !bytes.Equal(later, live) {
		t.Fatalf("the measurement depends on the current time:\n%s\n%s", later, live)
	}
	if replayed := board(h.reload()); !bytes.Equal(replayed, live) {
		t.Fatalf("a replayed log produced different output:\n%s\nwant\n%s", replayed, live)
	}
	if bytes.Count(live, []byte(`"split"`)) != 1 || bytes.Count(live, []byte(`"ready_at"`)) != 1 {
		t.Fatalf("exactly the merged slice must carry a ready time and a split: %s", live)
	}
}

func TestCycleTimePeriodBoundaries(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	id := h.claim("runner").SliceID
	h.clock.advance(10 * time.Minute)
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	opened := h.clock.Now()
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.clock.advance(10 * time.Minute)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-1", "rev"))
	c := h.merge(id)
	if !c.OpenedAt.Equal(opened) || !c.MergedAt.Equal(opened.Add(10*time.Minute)) {
		t.Fatalf("the measured period must run from the recorded open to the recorded merge: %+v", c)
	}
	wantSplit(t, c, parts{reviewer: 10 * time.Minute})
	h.clock.advance(time.Hour)
	other := h.claim("runner").SliceID
	h.toReview(other)
	h.clock.advance(time.Hour)
	h.merge(other)
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, c) {
		t.Fatalf("an event after the merge changed the measurement: %+v, want %+v", got, c)
	}
}

func TestCycleTimeRefusedBranchUpdateReturnsToTheWaitTheStatusShows(t *testing.T) {
	h, id := approvedPR(t)
	head := h.slice(id).PR.HeadSHA
	h.ok(h.eng.BranchUpdateRequested(ctx(), "github", "", id, head, "", 1))
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseFixingBaseConflicts {
		t.Fatalf("a requested branch update must be fixing base conflicts: %+v", c)
	}
	h.clock.advance(5 * time.Minute)
	outcome := flow.ReworkOutcome{Attempt: 1, Permission: true}
	wantEventTypes(t, h.ok(h.eng.PRRework(ctx(), "github", "", id, head, flow.ResumeBranchUpdateFailed, "permission", outcome)), flow.EvBranchUpdateRefused)
	if sl := h.slice(id); sl.Status != flow.SliceApproved || !sl.BranchUpdate.Refused {
		t.Fatalf("the slice must stay approved with the update refused: %+v", sl.BranchUpdate)
	}
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingForMerge {
		t.Fatalf("a refused branch update must return to waiting for merge: %+v", c)
	}
	h.clock.advance(7 * time.Minute)
	before := h.merge(id)
	wantSplit(t, before, parts{ci: 2 * time.Minute, base: 5 * time.Minute, reviewer: 3 * time.Minute, merge: 11 * time.Minute})
	h.eng = h.reload()
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("replay derived a different measurement: %+v, want %+v", got, before)
	}
}

func TestCycleTimeBaseRedClearOverPlainWaitReturnsToThatWait(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-1"))
	h.clock.advance(2 * time.Minute)
	h.ok(h.eng.ChecksCompletedWith(ctx(), "github", "", id, "sha-1", true, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.clock.advance(3 * time.Minute)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseA, "build", flow.BaseCheckFailure)))
	if sl := h.slice(id); sl.BaseRed == nil || !sl.PR.ChecksRecorded || !sl.PR.ChecksGreen {
		t.Fatalf("the hold must be raised over green recorded checks for this test to mean anything: %+v", sl)
	}
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseHeld {
		t.Fatalf("base-red hold not tracked: %+v", c)
	}
	h.clock.advance(4 * time.Minute)
	// The own-verdict clear leaves the recorded checks result alone, so no checks_completed follows it.
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, "sha-1", baseB, "build", flow.BaseCheckSuccess)))
	if sl := h.slice(id); sl.BaseRed != nil {
		t.Fatalf("the hold must be cleared: %+v", sl.BaseRed)
	}
	if c := sliceCycle(t, h.eng, id); c.Phase != flow.CyclePhaseWaitingForReviewer {
		t.Fatalf("a base-red clear over a plain wait must not wait on CI: %+v", c)
	}
	h.clock.advance(6 * time.Minute)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-1", "rev"))
	h.clock.advance(8 * time.Minute)
	before := h.merge(id)
	wantSplit(t, before, parts{ci: 2 * time.Minute, other: 4 * time.Minute, reviewer: 9 * time.Minute, merge: 8 * time.Minute})
	h.eng = h.reload()
	if got := sliceCycle(t, h.eng, id); !reflect.DeepEqual(got, before) {
		t.Fatalf("replay derived a different measurement: %+v, want %+v", got, before)
	}
}
