package flow_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func advisorWoken(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(20 * time.Millisecond):
		return false
	}
}

// A stored advisor wakes for a change in its own workstream, and not for a change in another workstream or for the
// bookkeeping its own host loop writes.
func TestAdvisorChangedWakesOnlyForItsOwnWorkstream(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.ok(h.eng.CreateWorkstream(ctx(), "operator", "", "other", flow.PartialLimits{}))
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"other": {"owner"}}))
	flag := h.questionAsk()
	batch := h.advisorBatch()
	if len(batch.Asks) != 1 {
		t.Fatalf("batch: %+v", batch.Asks)
	}

	wake := h.eng.AdvisorChanged("default", "advice")
	h.ok(h.eng.SyncBacklog(ctx(), "owner", "", "other", []flow.BacklogItem{{Ref: "ACME-9", Title: "Elsewhere", Owner: "owner"}}))
	if advisorWoken(wake) {
		t.Fatal("the advisor was woken by a change in another workstream")
	}
	h.recordAdvisor(h.eng.DispatchAdvisor, batch)
	h.recordAdvisor(h.eng.FinishAdvisor, batch)
	h.recordAdvisor(h.eng.FailAdvisor, batch)
	h.ok(h.attachAdvice(batch.Asks[0], nil))
	h.advanceAdvisor(batch)
	if advisorWoken(wake) {
		t.Fatal("the advisor was woken by its own dispatched, finished, failed, attach and advance writes")
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
	if !advisorWoken(wake) {
		t.Fatal("the advisor was not woken by a change in its own workstream")
	}
	if advisorWoken(h.eng.AdvisorChanged("default", "advice")) {
		t.Fatal("a wake channel taken after the change was already closed")
	}
}

// The batch scan rebuilds each ask with the engine lock released between asks, so a reader is served mid-scan.
func TestAdvisorBatchDoesNotHoldTheEngineLockAcrossTheScan(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.questionAsk()
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which region?", "pat"))
	steps := 0
	h.eng.SetAdvisorScanStep(func() {
		steps++
		// View takes the engine lock; it would block forever if the scan still held it.
		done := make(chan struct{})
		go func() { h.eng.View(func(*flow.State) {}); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the engine lock was held between two asks of the scan")
		}
	})
	batch := h.advisorBatch()
	if len(batch.Asks) != 2 || steps != 2 {
		t.Fatalf("asks %d, scan steps %d, want 2 and 2", len(batch.Asks), steps)
	}
}
