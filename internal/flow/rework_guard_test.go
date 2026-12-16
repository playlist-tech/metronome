package flow_test

import (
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
	if !sl.ReworkRunFinished() || sl.ReworkGuardHeld() {
		t.Fatalf("rework run did not read as finished: %+v", sl)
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
