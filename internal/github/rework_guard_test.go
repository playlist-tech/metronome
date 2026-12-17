package github

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func guardFixture() (flow.Slice, *Snapshot, time.Time) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sl := flow.Slice{
		ID: "S1", Status: flow.SliceStalled, Rework: true, Resume: flow.ResumeDropped, ReworkReason: flow.ResumeChecksFailed,
		ReworkAt: t0, StalledAt: t0.Add(time.Minute), PR: &flow.PR{Repo: "acme/app", Number: 1, HeadSHA: "aaa"},
	}
	snap := &Snapshot{Repo: "acme/app", Number: 1, HeadSHA: "aaa", State: PROpen, HeadChecks: ChecksFailure, ChecksRead: true,
		AnyRequired: true, FailedAt: t0, FailingChecks: []string{"test"}, RerunScope: RerunScope{Scoped: true, Runs: []int64{7}}}
	return sl, snap, t0.Add(2 * time.Minute)
}

func TestReworkGuardRerunsOnceThenReleases(t *testing.T) {
	sl, snap, now := guardFixture()
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "rerun" {
		t.Fatal(step)
	}
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, FailedAt: snap.FailedAt, Guard: flow.ReworkGuardRerun}
	if !sl.ReworkGuardHeld() {
		t.Fatal("a re-run in flight must hold the slice")
	}
	if step := ReworkGuardStep(sl, snap, now.Add(AttemptGrace-time.Second)); step.Kind != "wait" {
		t.Fatal(step)
	}
	if step := ReworkGuardStep(sl, snap, now.Add(AttemptGrace)); step.Kind != "release" {
		t.Fatal(step)
	}
	snap.FailedAt = now.Add(time.Second)
	if step := ReworkGuardStep(sl, snap, now.Add(time.Second)); step.Kind != "release" || step.Detail != "failed again after re-run" {
		t.Fatal(step)
	}
	// Released and rework has not run again yet: nothing more fires.
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, Guard: flow.ReworkGuardRerun, Resolved: true, ReleasedAt: now.Add(time.Minute)}
	sl.StalledAt = now
	if step := ReworkGuardStep(sl, snap, now.Add(time.Hour)); step.Kind != "" {
		t.Fatal(step)
	}
	// A second no-commit rework run at the same head then raises the ask.
	sl.StalledAt = now.Add(time.Hour)
	if step := ReworkGuardStep(sl, snap, now.Add(2*time.Hour)); step.Kind != "ask" {
		t.Fatal(step)
	}
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now.Add(2 * time.Hour), Guard: flow.ReworkGuardAsk, Resolved: true}
	if step := ReworkGuardStep(sl, snap, now.Add(3*time.Hour)); step.Kind != "" {
		t.Fatalf("ask must be raised once per no-commit run: %v", step)
	}
	// The ask was answered and another rework run ended without a commit at the same red head: ask again.
	sl.StalledAt = now.Add(3 * time.Hour)
	if step := ReworkGuardStep(sl, snap, now.Add(4*time.Hour)); step.Kind != "ask" || !strings.Contains(step.Detail, "after the last ask") {
		t.Fatalf("an answered ask must not let no-commit rework repeat: %v", step)
	}
	sl.ReworkGuard.HeadSHA = "older"
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "rerun" {
		t.Fatalf("an attempt at another head must not count: %v", step)
	}
}

func TestReworkGuardAsksWhenNoRerunAvailable(t *testing.T) {
	sl, snap, now := guardFixture()
	snap.SetCheckReports(notRerunnable("policy"))
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "ask" {
		t.Fatal(step)
	}
	snap.SetCheckReports(nil)
	snap.RerunScope = RerunScope{Scoped: true}
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "ask" {
		t.Fatal(step)
	}
}

func TestReworkGuardFailsClosedWhenChecksUnread(t *testing.T) {
	sl, snap, now := guardFixture()
	snap.ChecksRead = false
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "unread" {
		t.Fatal(step)
	}
}

func TestReworkGuardIgnoresOtherStates(t *testing.T) {
	sl, snap, now := guardFixture()
	snap.HeadSHA = "bbb"
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "" {
		t.Fatalf("a new head is not a no-commit run: %v", step)
	}
	sl, snap, now = guardFixture()
	sl.Resume = flow.ResumeChecksFailed
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "" {
		t.Fatalf("rework that no run has finished must proceed: %v", step)
	}
}

// A guard attempt at a head must not read as the after-approval re-run's spent attempt, and the reverse.
func TestReworkGuardAndAfterApprovalRerunAreIndependent(t *testing.T) {
	settings := flow.DefaultMergeSettings()
	resolveBase := func() string { return "" }

	// Guard attempt recorded at the head: after-approval still gets its own re-run.
	sl, snap, now := guardFixture()
	sl.Status, sl.Rework, sl.PR.ApprovedSHA = flow.SliceApproved, false, "aaa"
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, FailedAt: snap.FailedAt, Guard: flow.ReworkGuardRerun}
	if step := MergeStep(sl, snap, settings, now, resolveBase); step.Kind != "rerun" {
		t.Fatalf("a guard attempt suppressed the after-approval re-run: %v", step)
	}
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, Guard: flow.ReworkGuardAsk, Resolved: true}
	if step := MergeStep(sl, snap, settings, now, resolveBase); step.Kind != "rerun" {
		t.Fatalf("a guard ask suppressed the after-approval re-run: %v", step)
	}

	// After-approval attempt recorded at the head: the guard still gets its own one re-run.
	sl, snap, now = guardFixture()
	sl.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: now.Add(-time.Hour), FailedAt: snap.FailedAt.Add(-time.Hour)}
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "rerun" {
		t.Fatalf("an after-approval attempt consumed the guard's re-run: %v", step)
	}
}

func TestReworkGuardActsOnDraftPR(t *testing.T) {
	sl, snap, now := guardFixture()
	snap.Draft = true
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "rerun" {
		t.Fatalf("a draft PR with a no-commit red-head rework run must re-run: %v", step)
	}
	snap.SetCheckReports(notRerunnable("policy"))
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "ask" {
		t.Fatalf("a draft PR with no re-run available must ask: %v", step)
	}
}

func TestReworkGuardReleasesPendingHoldWhenHeadNoLongerFails(t *testing.T) {
	sl, snap, now := guardFixture()
	sl.FailedHead = "aaa"
	if !sl.ReworkGuardPending() {
		t.Fatal("fixture must start held")
	}
	snap.HeadChecks, snap.FailingChecks = ChecksPending, nil
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "wait" {
		t.Fatalf("running checks keep the hold: %v", step)
	}
	snap.ChecksRead = false
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "unread" {
		t.Fatalf("an unread required set must fail closed: %v", step)
	}
	for _, checks := range []Checks{ChecksSuccess, ChecksNone} {
		snap.HeadChecks, snap.ChecksRead = checks, true
		if step := ReworkGuardStep(sl, snap, now); step.Kind != "release" {
			t.Fatalf("%s checks must release the pending hold: %v", checks, step)
		}
	}
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, Guard: flow.ReworkGuardRelease, Resolved: true, ReleasedAt: now}
	if sl.ReworkGuardPending() {
		t.Fatal("a recorded release must lift the pending hold")
	}
	if step := ReworkGuardStep(sl, snap, now.Add(time.Minute)); step.Kind != "" {
		t.Fatalf("a released hold must not release again: %v", step)
	}
	// The head fails again and another no-commit run ends: a green-head release does not spend the one re-run.
	snap.HeadChecks, snap.FailingChecks = ChecksFailure, []string{"test"}
	sl.StalledAt = now.Add(time.Hour)
	if step := ReworkGuardStep(sl, snap, now.Add(2*time.Hour)); step.Kind != "rerun" {
		t.Fatal(step)
	}
}

// A run that pushed a still-red head reconcile has not recorded is guarded at the provider's head.
func TestReworkGuardActsOnUnrecordedRedHead(t *testing.T) {
	sl, snap, now := guardFixture()
	sl.FailedHead = "aaa"
	snap.HeadSHA = "bbb"
	if !sl.ReworkGuardPending() {
		t.Fatal("fixture must start held")
	}
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "rerun" {
		t.Fatalf("a red pushed head must get its one re-run: %v", step)
	}
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now.Add(-time.Hour), Guard: flow.ReworkGuardRerun, Resolved: true, ReleasedAt: now.Add(-time.Hour)}
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "rerun" {
		t.Fatalf("the recorded head's spent re-run must not count at the pushed head: %v", step)
	}
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "bbb", At: now, FailedAt: snap.FailedAt, Guard: flow.ReworkGuardRerun}
	if !sl.ReworkGuardHeld() || sl.ReworkGuardPending() {
		t.Fatal("a re-run at the pushed head must hold the slice")
	}
	if step := ReworkGuardStep(sl, snap, now.Add(time.Second)); step.Kind != "wait" {
		t.Fatal(step)
	}
	snap.HeadChecks, snap.FailingChecks = ChecksSuccess, nil
	sl.ReworkGuard = nil
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "release" {
		t.Fatalf("a pushed head that no longer fails must release the hold: %v", step)
	}
	// Once reconcile has moved the recorded head off the failed head, the guard no longer follows other heads.
	sl.PR.HeadSHA = "ccc"
	snap.HeadChecks = ChecksFailure
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "" {
		t.Fatal(step)
	}
}

// A released slice is claimable; a still-red head a person pushes to it is not one a run produced, so the guard stays quiet.
func TestReworkGuardIgnoresPushedHeadOfReleasedSlice(t *testing.T) {
	sl, snap, now := guardFixture()
	sl.FailedHead = "aaa"
	snap.HeadSHA = "bbb"
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now.Add(-time.Hour), Guard: flow.ReworkGuardRerun, Resolved: true, ReleasedAt: now}
	if sl.ReworkGuardHeld() || sl.ReworkGuardHead("bbb") {
		t.Fatal("fixture must be released")
	}
	if step := ReworkGuardStep(sl, snap, now.Add(time.Minute)); step.Kind != "" {
		t.Fatalf("a manual push to a released slice must not rerun or ask: %v", step)
	}
}

// A person pushes a still-red head while a re-run at the recorded head is in flight: the re-run no longer describes the
// live head, so the guard releases the hold instead of leaving the slice unclaimable with nothing able to decide.
func TestReworkGuardReleasesRerunWhenHeadMovesDuringRerun(t *testing.T) {
	sl, snap, now := guardFixture()
	sl.FailedHead = "aaa"
	sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, FailedAt: snap.FailedAt, Guard: flow.ReworkGuardRerun}
	snap.HeadSHA = "bbb"
	if !sl.ReworkGuardHeld() {
		t.Fatal("fixture must hold the slice for the in-flight re-run")
	}
	step := ReworkGuardStep(sl, snap, now.Add(time.Second))
	if step.Kind != "release" || !strings.Contains(step.Detail, "head moved") {
		t.Fatalf("a head pushed during the re-run must release the hold: %v", step)
	}
	snap.ChecksRead = false
	if step := ReworkGuardStep(sl, snap, now.Add(time.Second)); step.Kind != "release" {
		t.Fatalf("an unreadable required set must not keep a stale re-run hold: %v", step)
	}
}

// A PR that is no longer open can never get a guard decision, so a held slice is released for the stall sweep to park,
// and an unheld slice is left alone.
func TestReworkGuardReleasesHoldWhenPRNotOpen(t *testing.T) {
	for _, state := range []PRState{PRClosed, PRMerged} {
		sl, snap, now := guardFixture()
		sl.FailedHead, snap.State = "aaa", state
		if step := ReworkGuardStep(sl, snap, now); step.Kind != "release" || !strings.Contains(step.Detail, "only on an open PR") {
			t.Fatalf("%s pending hold: %v", state, step)
		}
		sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, FailedAt: snap.FailedAt, Guard: flow.ReworkGuardRerun}
		snap.ChecksRead = false
		if step := ReworkGuardStep(sl, snap, now); step.Kind != "release" {
			t.Fatalf("%s re-run hold: %v", state, step)
		}
		sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: now, Guard: flow.ReworkGuardAsk, Resolved: true}
		if step := ReworkGuardStep(sl, snap, now); step.Kind != "" {
			t.Fatalf("%s with no hold: %v", state, step)
		}
	}
}
