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

// A batch scan keeps the workstream index it built while only another workstream is written between its asks, so
// steady writes elsewhere cost no walk per ask; a write in its own workstream between asks rebuilds the index, and
// every ask still carries the token the attach check derives.
func TestAdvisorBatchRebuildsItsIndexOnlyForItsOwnWorkstream(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.questionAsk()
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which region?", "pat"))
	h.ok(h.eng.CreateWorkstream(ctx(), "operator", "", "other", flow.PartialLimits{}))
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"other": {"owner"}}))
	h.ok(h.eng.SyncBacklog(ctx(), "owner", "", "other", []flow.BacklogItem{{Ref: "ACME-9", Title: "Elsewhere", Owner: "owner"}}))
	var elsewhere string
	h.eng.View(func(s *flow.State) {
		for id, it := range s.Items {
			if it.Workstream == "other" {
				elsewhere = id
			}
		}
	})
	if elsewhere == "" {
		t.Fatal("no item in the other workstream")
	}

	scan := func(write func()) (flow.AdvisorBatch, int64) {
		t.Helper()
		h.eng.SetAdvisorScanStep(write)
		defer h.eng.SetAdvisorScanStep(nil)
		before := flow.AdvisorIndexBuilds()
		batch := h.advisorBatch()
		return batch, flow.AdvisorIndexBuilds() - before
	}
	batch, builds := scan(func() {
		h.ok(h.eng.RaiseFlag(ctx(), "owner", "", flow.Subject{Kind: flow.SubjectItem, ID: elsewhere}, flow.AskAnswer, "Which bucket?", "owner"))
	})
	if len(batch.Asks) != 2 || builds != 1 {
		t.Fatalf("asks %d, index builds %d while another workstream was written, want 2 and 1", len(batch.Asks), builds)
	}
	for _, ask := range batch.Asks {
		h.ok(h.attachAdvice(ask, nil))
	}

	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which zone?", "pat"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which tier?", "pat"))
	batch, builds = scan(func() {
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which owner?", "pat"))
	})
	if len(batch.Asks) < 2 || builds < 2 {
		t.Fatalf("asks %d, index builds %d while its own workstream was written, want at least 2 and 2", len(batch.Asks), builds)
	}
	for _, ask := range batch.Asks {
		h.ok(h.attachAdvice(ask, nil))
	}
}
