package flow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func reworkRunAtFailedHead(t *testing.T) (*harness, flow.Claim, string, string) {
	t.Helper()
	failed := strings.Repeat("ab", 20)
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, failed))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, failed, false))
	run := h.claim("fixer")
	h.clock.advance(time.Minute)
	return h, run, h.slice(id).Branch, failed
}

func TestSubmitAtTheFailedHeadHitsTheReworkGuardAtOnce(t *testing.T) {
	h, run, branch, failed := reworkRunAtFailedHead(t)
	res := h.ok(h.eng.SubmitHead(ctx(), "fixer", "", run.RunID, branch, strings.ToUpper(failed), nil, flow.LiveReplies{}))
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "rework loop guard") {
		t.Fatalf("notes %q", res.Notes)
	}
	h.eng = h.reload()
	sl := h.slice(run.SliceID)
	if sl.Status != flow.SliceStalled || sl.SubmittedHead != "" || !sl.ReworkGuardHeld() {
		t.Fatalf("status %s submitted head %q held %v", sl.Status, sl.SubmittedHead, sl.ReworkGuardHeld())
	}
	if r, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", ""); err == nil {
		if _, ok := flow.ClaimFrom(r); ok {
			t.Fatal("a slice the guard holds was claimed")
		}
	}
}

func TestSubmitAtANewHeadAfterFailedChecksReturnsToReview(t *testing.T) {
	h, run, branch, _ := reworkRunAtFailedHead(t)
	pushed := strings.Repeat("cd", 20)
	res := h.ok(h.eng.SubmitHead(ctx(), "fixer", "", run.RunID, branch, pushed, nil, flow.LiveReplies{}))
	if len(res.Notes) != 0 {
		t.Fatalf("notes %q", res.Notes)
	}
	h.eng = h.reload()
	if sl := h.slice(run.SliceID); sl.Status != flow.SliceSubmitted || sl.SubmittedHead != pushed || sl.ReworkGuardHeld() {
		t.Fatalf("status %s submitted head %q", sl.Status, sl.SubmittedHead)
	}
}

func TestSubmitWithoutAHeadAfterFailedChecksIsUnchanged(t *testing.T) {
	h, run, branch, _ := reworkRunAtFailedHead(t)
	h.ok(h.eng.Submit(ctx(), "fixer", "", run.RunID, branch))
	h.eng = h.reload()
	if sl := h.slice(run.SliceID); sl.Status != flow.SliceSubmitted || sl.SubmittedHead != "" {
		t.Fatalf("status %s submitted head %q", sl.Status, sl.SubmittedHead)
	}
}
