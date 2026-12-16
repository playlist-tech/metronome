package flow_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

// finishedRework drives a slice to red checks, claims its rework run and releases it without a new commit.
func finishedRework(t *testing.T) (*harness, string, string) {
	t.Helper()
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	head := "sha-" + id
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	run := h.claim("fixer")
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	return h, id, head
}

func TestReworkGuardRerunOncePerHeadThenRelease(t *testing.T) {
	h, id, head := finishedRework(t)
	sl := h.slice(id)
	if !sl.ReworkRunFinished() || !sl.ReworkGuardPending() || !sl.ReworkGuardHeld() {
		t.Fatalf("finished no-commit rework run must be held until the guard records: %+v", sl)
	}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	if sl := h.slice(id); !sl.ReworkGuardHeld() || sl.ReworkGuard.Guard != flow.ReworkGuardRerun {
		t.Fatalf("re-run not recorded as a hold: %+v", sl.ReworkGuard)
	}
	// Held: the dispatcher offers nothing while the re-run is in flight.
	if r, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", ""); err == nil {
		if _, ok := flow.ClaimFrom(r); ok {
			t.Fatal("a held rework slice was claimed")
		}
	}
	_, err := h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun})
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease, Detail: "failed again after re-run"}))
	if sl := h.slice(id); sl.ReworkGuardHeld() || !sl.ReworkGuard.Resolved {
		t.Fatalf("release did not lift the hold: %+v", sl.ReworkGuard)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("rework was not queued again after the re-run failed")
	}
}

func TestReworkGuardAskOnceAndBlocksClaim(t *testing.T) {
	h, id, head := finishedRework(t)
	ask := flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardAsk, Detail: "lint (cannot re-run: lint are not GitHub Actions runs)"}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", ask))
	var open int
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == id && f.Ask == flow.AskDecide {
				open++
			}
		}
	})
	if open != 1 {
		t.Fatalf("want exactly one open ask, got %d", open)
	}
	_, err := h.eng.ReworkGuard(ctx(), "github", "", ask)
	wantCode(t, err, flow.CodeConflict)
	if r, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", ""); err == nil {
		if _, ok := flow.ClaimFrom(r); ok {
			t.Fatal("rework was claimed while the ask is open")
		}
	}
}

func TestReworkGuardNeedsFinishedRun(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	head := "sha-" + id
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	_, err := h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun})
	wantCode(t, err, flow.CodeConflict)
}

// The guard and the after-approval re-run keep separate per-head records, so neither consumes the other's one attempt.
func TestReworkGuardRecordIsSeparateFromAfterApprovalRerun(t *testing.T) {
	// Guard first: its attempt leaves the after-approval record untouched.
	h, id, head := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	if sl := h.slice(id); sl.ChecksRerun != nil || sl.ReworkGuard == nil || sl.ReworkGuard.HeadSHA != head {
		t.Fatalf("guard attempt must not use the after-approval record: %+v %+v", sl.ChecksRerun, sl.ReworkGuard)
	}

	// After-approval first: its attempt at a head does not spend the guard's one re-run at that head.
	h = newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id = h.claimAndApprove()
	head = h.slice(id).PR.HeadSHA
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "", id, head, h.clock.Now()))
	h.ok(h.eng.PRRework(ctx(), "github", "after-approval", id, head, flow.ResumeChecksFailedAfterApproval, "", flow.ReworkOutcome{}))
	run := h.claim("fixer")
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	before := h.slice(id).ChecksRerun
	if before == nil || before.HeadSHA != head || before.Guard != "" {
		t.Fatalf("after-approval attempt not recorded: %+v", before)
	}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	sl := h.slice(id)
	if !sl.ReworkGuardHeld() || sl.ChecksRerun != before {
		t.Fatalf("guard re-run was refused or rewrote the after-approval record: %+v %+v", sl.ReworkGuard, sl.ChecksRerun)
	}
}

func noClaim(t *testing.T, h *harness, why string) {
	t.Helper()
	if r, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", ""); err == nil {
		if _, ok := flow.ClaimFrom(r); ok {
			t.Fatal(why)
		}
	}
}

func openGuardAsks(h *harness, id string) (n int) {
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == id && f.Ask == flow.AskDecide {
				n++
			}
		}
	})
	return n
}

// A dispatcher that ticks before the GitHub poller must not start another no-commit run on the unchanged red head.
func TestReworkGuardHoldsFinishedRunUntilGuardRecords(t *testing.T) {
	h, id, head := finishedRework(t)
	noClaim(t, h, "a finished no-commit rework run was re-claimed before the guard recorded its decision")
	if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.ReworkRunFinished() {
		t.Fatalf("the claim attempt must leave the run finished for the guard: %+v", sl)
	}
	if _, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", id); err == nil || !strings.Contains(err.Error(), "rework loop guard") {
		t.Fatalf("a named claim must be refused with the guard hold: %v", err)
	}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	if sl := h.slice(id); sl.ReworkGuardPending() || !sl.ReworkGuardHeld() {
		t.Fatalf("a recorded re-run must replace the pending hold with the re-run hold: %+v", sl.ReworkGuard)
	}
}

// Green checks at the head lift the pending hold even though the guard records nothing.
func TestReworkGuardPendingLiftsOnGreenChecks(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, true))
	if sl := h.slice(id); sl.ReworkGuardHeld() {
		t.Fatalf("green checks must lift the pending hold: %+v", sl)
	}
}

// Answering the ask lets one more rework run start; if that run also ends without a commit, the guard holds the slice
// and asks again rather than letting no-commit runs repeat at the same red head.
func TestReworkGuardAnsweredAskDoesNotResumeLoop(t *testing.T) {
	h, id, head := finishedRework(t)
	ask := flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardAsk, Detail: "lint (cannot re-run)"}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", ask))
	var flagID string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == id && f.Ask == flow.AskDecide {
				flagID = f.ID
			}
		}
	})
	h.clock.advance(time.Minute)
	h.ok(h.eng.ResolveFlag(ctx(), "owner", "", flagID, "try again with the lint config"))
	run := h.claim("fixer")
	if run.SliceID != id {
		t.Fatal("an answered ask must let one rework run start")
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	if sl := h.slice(id); !sl.ReworkGuardPending() {
		t.Fatalf("a no-commit run after the answered ask must be held for the guard: %+v", sl.ReworkGuard)
	}
	noClaim(t, h, "rework resumed at the same red head after the ask was answered")
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", ask))
	if n := openGuardAsks(h, id); n != 1 {
		t.Fatalf("want a fresh ask for the new no-commit run, got %d open", n)
	}
	noClaim(t, h, "rework was claimed while the second ask is open")
	_, err := h.eng.ReworkGuard(ctx(), "github", "", ask)
	wantCode(t, err, flow.CodeConflict)
}

// A re-run hold ends when the slice leaves the finished no-commit rework, so later rework at the same head is claimable.
func TestReworkGuardRerunHoldReleasedForLaterRework(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	h.clock.advance(time.Minute)
	// The re-run passes: the slice returns to review at the same head.
	h.ok(h.eng.ReworkFixed(ctx(), "github", "", id, "acme/app", 10, head, ""))
	sl := h.slice(id)
	if sl.Status != flow.SliceInReview || sl.ReworkGuard == nil || !sl.ReworkGuard.Resolved || sl.ReworkGuard.ReleasedAt.IsZero() {
		t.Fatalf("returning to review must release the guard's re-run: %s %+v", sl.Status, sl.ReworkGuard)
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.PRChangesRequested(ctx(), "github", "", id, "rev"))
	if sl := h.slice(id); sl.ReworkGuardHeld() || sl.PR.HeadSHA != head {
		t.Fatalf("changes requested at the same head must be claimable: %+v", sl.ReworkGuard)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("rework requested at the same head after a guard re-run could not be claimed")
	}
}

// After the guard's re-run passes and the slice is approved at the same head, after-approval rework stays claimable.
func TestReworkGuardRerunHoldReleasedForAfterApprovalRework(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReworkFixed(ctx(), "github", "", id, "acme/app", 10, head, ""))
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, head, "rev"))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "", id, head, h.clock.Now()))
	h.ok(h.eng.PRRework(ctx(), "github", "after-approval", id, head, flow.ResumeChecksFailedAfterApproval, "", flow.ReworkOutcome{}))
	if sl := h.slice(id); sl.ReworkGuardHeld() || sl.PR.HeadSHA != head {
		t.Fatalf("after-approval rework at the same head must not be held by the earlier re-run: %+v", sl.ReworkGuard)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("after-approval rework at the same head could not be claimed")
	}
}

// A rework run released by a handoff moved to another runner rather than finished, so the handoff target claims it at once.
func TestReworkGuardIgnoresHandoffRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-"+id, false))
	h.ok(h.eng.Claim(ctx(), "pat", "", "laptop", "", id))
	h.clock.advance(time.Minute)
	h.ok(h.eng.HandOff(ctx(), "pat", "", "laptop", "cloud", "", "", true))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.HandedOff || sl.ReworkRunFinished() || sl.ReworkGuardHeld() {
		t.Fatalf("a handoff release must not read as a finished no-commit run: %s %+v", sl.Status, sl.ReworkGuard)
	}
	if c, ok := flow.ClaimFrom(h.ok(h.eng.Claim(ctx(), "pat", "", "cloud", "", ""))); !ok || c.SliceID != id {
		t.Fatal("the handoff target could not claim the released rework")
	}
}

// The poller reports the held head's required checks no longer fail although no green checks were recorded: the
// release lifts the pending hold, and a later failure at the head still gets its one re-run.
func TestReworkGuardReleasesPendingHoldWithoutRerun(t *testing.T) {
	h, id, head := finishedRework(t)
	noClaim(t, h, "a finished no-commit rework run was claimed before the guard recorded")
	release := flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease, Detail: "required checks no longer fail at the held head"}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", release))
	if sl := h.slice(id); sl.ReworkGuardHeld() || sl.ReworkGuard == nil || sl.ReworkGuard.Guard != flow.ReworkGuardRelease || sl.ReworkGuard.ReleasedAt.IsZero() {
		t.Fatalf("release did not lift the pending hold: %+v", sl.ReworkGuard)
	}
	_, err := h.eng.ReworkGuard(ctx(), "github", "", release)
	wantCode(t, err, flow.CodeConflict)
	run := h.claim("fixer")
	if run.SliceID != id {
		t.Fatal("released slice was not claimable")
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	if sl := h.slice(id); !sl.ReworkGuardPending() {
		t.Fatalf("a later no-commit run at the red head must be held again: %+v", sl.ReworkGuard)
	}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
}

func TestReworkGuardReleaseNeedsAHold(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, true))
	_, err := h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease})
	wantCode(t, err, flow.CodeConflict)
}

// A run that pushed a still-red head and dropped leaves the recorded head behind; the guard records its decisions at the
// head the provider reports, and each lifts or replaces the pending hold rather than leaving the slice stuck.
func TestReworkGuardDecidesAtUnrecordedPushedHead(t *testing.T) {
	h, id, head := finishedRework(t)
	pushed := "sha-pushed"
	if sl := h.slice(id); sl.PR.HeadSHA != head || !sl.ReworkGuardPending() || !sl.ReworkGuardHead(pushed) {
		t.Fatalf("fixture must be held with the failed head recorded: %+v", sl)
	}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: pushed, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	if sl := h.slice(id); sl.ReworkGuardPending() || !sl.ReworkGuardHeld() || sl.ReworkGuard.HeadSHA != pushed {
		t.Fatalf("a re-run at the pushed head must replace the pending hold: %+v", sl.ReworkGuard)
	}
	noClaim(t, h, "claimed while the re-run at the pushed head is in flight")
	_, err := h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: pushed, Kind: flow.ReworkGuardRerun})
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: pushed, Kind: flow.ReworkGuardRelease, Detail: "failed again after re-run"}))
	run := h.claim("fixer")
	if run.SliceID != id {
		t.Fatal("released slice was not claimable")
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	ask := flow.ReworkGuardRequest{SliceID: id, HeadSHA: pushed, Kind: flow.ReworkGuardAsk, Detail: "test (already re-run once at this head)"}
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", ask))
	if n := openGuardAsks(h, id); n != 1 {
		t.Fatalf("want one ask at the pushed head, got %d", n)
	}
	var text string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == id && f.Ask == flow.AskDecide {
				text = f.Question
			}
		}
	})
	if !strings.Contains(text, "pushed a new head") {
		t.Fatalf("the ask must not claim the run made no commit: %q", text)
	}
	_, err = h.eng.ReworkGuard(ctx(), "github", "", ask)
	wantCode(t, err, flow.CodeConflict)
	noClaim(t, h, "claimed while the ask at the pushed head is open")
}

// A release at the pushed head lifts the pending hold.
func TestReworkGuardReleaseAtUnrecordedPushedHead(t *testing.T) {
	h, id, _ := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: "sha-pushed", Kind: flow.ReworkGuardRelease, Detail: "required checks no longer fail at the held head"}))
	if sl := h.slice(id); sl.ReworkGuardHeld() {
		t.Fatalf("release at the pushed head did not lift the hold: %+v", sl.ReworkGuard)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("released slice was not claimable")
	}
}

// Once the guard has released the slice, a head the provider reports that no run produced (a person pushing a still-red
// head to the claimable rework slice) is not a head the guard may decide at.
func TestReworkGuardIgnoresPushedHeadOfReleasedSlice(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease, Detail: "required checks no longer fail at the held head"}))
	pushed := "sha-person"
	sl := h.slice(id)
	if sl.ReworkGuardHeld() || sl.ReworkGuardHead(pushed) || !sl.ReworkGuardHead(head) {
		t.Fatalf("a released slice must follow only its recorded head: %+v", sl.ReworkGuard)
	}
	for _, kind := range []string{flow.ReworkGuardRerun, flow.ReworkGuardAsk, flow.ReworkGuardRelease} {
		_, err := h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: pushed, Kind: kind, Detail: "test"})
		wantCode(t, err, flow.CodeConflict)
	}
	if n := openGuardAsks(h, id); n != 0 {
		t.Fatalf("an ask was raised at a head no run produced: %d", n)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("released slice was not claimable")
	}
}

// A person pushing a still-red head while a re-run at the recorded head is in flight leaves that re-run describing a head
// that is no longer the provider's; the guard must be able to decide at the pushed head so the hold can be lifted.
func TestReworkGuardReleasesRerunHoldAtHeadPushedDuringRerun(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	pushed := "sha-person"
	sl := h.slice(id)
	if !sl.ReworkGuardHeld() || sl.ReworkGuardPending() || !sl.ReworkGuardHead(pushed) {
		t.Fatalf("an in-flight re-run must let the guard decide at the pushed head: %+v", sl.ReworkGuard)
	}
	noClaim(t, h, "claimed while the re-run is in flight")
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: pushed, Kind: flow.ReworkGuardRelease, Detail: "head moved while the re-run was in flight"}))
	if sl := h.slice(id); sl.ReworkGuardHeld() || sl.ReworkGuardHead(pushed) {
		t.Fatalf("the release must lift the hold and stop following the pushed head: %+v", sl.ReworkGuard)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("released slice was not claimable")
	}
}

// Any park of a slice the guard's re-run still holds (the stall sweep skips them) ends the finished rework, so it releases the hold.
func TestReworkGuardRerunHoldReleasedOnSliceParked(t *testing.T) {
	state := flow.NewState()
	head := "head-a"
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sl := &flow.Slice{ID: "I1.1", Status: flow.SliceStalled, Rework: true, FailedHead: head, StalledAt: at.Add(-time.Hour),
		PR:          &flow.PR{Repo: "acme/app", Number: 7, HeadSHA: head},
		ReworkGuard: &flow.HeadAttempt{HeadSHA: head, Guard: flow.ReworkGuardRerun, At: at.Add(-time.Minute)}}
	state.Slices[sl.ID] = sl
	if !sl.ReworkGuardHeld() {
		t.Fatalf("fixture must be held by the guard's re-run: %+v", sl.ReworkGuard)
	}
	if err := state.Apply(flow.Event{Type: flow.EvSliceParked, At: at, Data: json.RawMessage(`{"slice_id":"I1.1"}`)}); err != nil {
		t.Fatal(err)
	}
	sl = state.Slices[sl.ID]
	if sl.Status != flow.SliceQueued || sl.ReworkGuardHeld() || !sl.ReworkGuard.Resolved || !sl.ReworkGuard.ReleasedAt.Equal(at) {
		t.Fatalf("parking must release the guard's re-run hold: %s %+v", sl.Status, sl.ReworkGuard)
	}
}

// The stall sweep must not park a slice the guard still holds: parking would end the finished run with no guard decision
// and free another no-commit rework run at the unchanged red head.
func TestReworkGuardStallSweepKeepsPendingHold(t *testing.T) {
	h, id, _ := finishedRework(t)
	h.clock.advance(h.cfg.StallTimeout + time.Minute)
	h.ok(h.eng.Tick(ctx()))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.ReworkGuardPending() {
		t.Fatalf("the stall sweep dropped the guard's pending hold: %s %+v", sl.Status, sl.ReworkGuard)
	}
	noClaim(t, h, "rework was claimed at the unchanged red head after the stall sweep")
}

func TestReworkGuardStallSweepKeepsRerunHold(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
	h.clock.advance(h.cfg.StallTimeout + time.Minute)
	h.ok(h.eng.Tick(ctx()))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.ReworkGuardHeld() || sl.ReworkGuard.Resolved {
		t.Fatalf("the stall sweep released the guard's re-run hold: %s %+v", sl.Status, sl.ReworkGuard)
	}
	noClaim(t, h, "rework was claimed while the guard's re-run is in flight")
}

// A rework run whose lease expires long enough ago that the same tick would also park the slice is held for the guard.
func TestReworkGuardLeaseExpiryParkKeepsPendingHold(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-"+id, false))
	h.claim("fixer")
	h.clock.advance(h.cfg.Lease + h.cfg.StallTimeout + time.Minute)
	h.ok(h.eng.Tick(ctx()))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || sl.Resume != flow.ResumeLeaseExpired || !sl.ReworkGuardPending() {
		t.Fatalf("a lease-expired no-commit rework run was parked past the guard: %s %s %+v", sl.Status, sl.Resume, sl.ReworkGuard)
	}
	noClaim(t, h, "rework was claimed at the unchanged red head after the lease expired")
}

// The guard's ask is a decide ask, which never times out, so only a person's answer lets another rework run start at the
// red head; the stall sweep parking the slice meanwhile leaves the open ask holding it.
func TestReworkGuardAskDoesNotTimeOutUnattended(t *testing.T) {
	h, id, head := finishedRework(t)
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardAsk, Detail: "lint (cannot re-run)"}))
	var flagID string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == id && f.Ask == flow.AskDecide {
				flagID = f.ID
			}
		}
	})
	for range 3 {
		h.clock.advance(h.cfg.AskTimeout + h.cfg.StallTimeout)
		h.ok(h.eng.Tick(ctx()))
	}
	if sl := h.slice(id); sl.Status != flow.SliceQueued || sl.ReworkGuardHeld() {
		t.Fatalf("with the guard's decision recorded, the stall sweep parks the slice as before: %s %+v", sl.Status, sl.ReworkGuard)
	}
	if n := openGuardAsks(h, id); n != 1 {
		t.Fatalf("the guard's ask closed without an answer: %d open", n)
	}
	noClaim(t, h, "rework was claimed at the unchanged red head while the guard's ask is unanswered")
	h.ok(h.eng.ResolveFlag(ctx(), "owner", "", flagID, "rerun with the fixed lint config"))
	if h.claim("fixer").SliceID != id {
		t.Fatal("an answered ask must let one rework run start")
	}
}

// A run claimed after a handoff release still carries HandedOff until its close clears it, so when its lease expires long
// enough ago that the same tick would also park the slice, the guard must judge the slice as the close leaves it.
func TestReworkGuardLeaseExpiryParkKeepsPendingHoldAfterHandoff(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-"+id, false))
	h.ok(h.eng.Claim(ctx(), "pat", "", "laptop", "", id))
	h.clock.advance(time.Minute)
	h.ok(h.eng.HandOff(ctx(), "pat", "", "laptop", "cloud", "", "", true))
	if c, ok := flow.ClaimFrom(h.ok(h.eng.Claim(ctx(), "pat", "", "cloud", "", ""))); !ok || c.SliceID != id {
		t.Fatal("the handoff target could not claim the released rework")
	}
	if sl := h.slice(id); !sl.HandedOff {
		t.Fatalf("the fixture needs a claimed run that still carries the handoff mark: %+v", sl)
	}
	h.clock.advance(h.cfg.Lease + h.cfg.StallTimeout + time.Minute)
	h.ok(h.eng.Tick(ctx()))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || sl.HandedOff || sl.Resume != flow.ResumeLeaseExpired || !sl.ReworkGuardPending() {
		t.Fatalf("a lease-expired no-commit rework run after a handoff was parked past the guard: %s %t %s %+v", sl.Status, sl.HandedOff, sl.Resume, sl.ReworkGuard)
	}
	noClaim(t, h, "rework was claimed at the unchanged red head after a handed-off run's lease expired")
}

// When the PR closes, the poller releases the guard's hold, and the stall sweep parks the slice as it did before the guard.
func TestReworkGuardReleasedHoldIsParkedByStallSweep(t *testing.T) {
	for _, rerun := range []bool{false, true} {
		h, id, head := finishedRework(t)
		if rerun {
			h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRerun, FailedAt: h.clock.Now()}))
		}
		h.clock.advance(h.cfg.StallTimeout + time.Minute)
		h.ok(h.eng.Tick(ctx()))
		if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.ReworkGuardHeld() {
			t.Fatalf("rerun=%t: the stall sweep parked a held slice: %s %+v", rerun, sl.Status, sl.ReworkGuard)
		}
		h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease, Detail: "PR is closed; the guard decides only on an open PR"}))
		h.ok(h.eng.Tick(ctx()))
		if sl := h.slice(id); sl.Status != flow.SliceQueued || sl.HoldsExecute || sl.HoldsReview || sl.ReworkGuardHeld() {
			t.Fatalf("rerun=%t: the stall sweep did not park a released slice: %s %+v", rerun, sl.Status, sl.ReworkGuard)
		}
	}
}
