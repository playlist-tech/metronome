package flow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func watcherHarness(t *testing.T, watch flow.WatchSpec) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = loopTestPolicy{} })
	h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "checkout-watch", Command: "watch", Watch: &watch}))
	return h
}

func finding(fingerprint, summary string, evidence ...string) flow.Finding {
	return flow.Finding{Summary: summary, Attributes: map[string]string{"fingerprint": fingerprint}, Evidence: evidence}
}

func (h *harness) findings(findings ...flow.Finding) flow.Result {
	h.t.Helper()
	return h.ok(h.eng.RecordFindings(ctx(), "operator", "", "default", "checkout-watch", findings))
}

func TestWatcherClustersFindingsWithTheSameKeyWithinTheWindow(t *testing.T) {
	h := watcherHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", Owner: "pat"})
	wantEventTypes(t, h.findings(
		finding("E1", "timeouts rose", "https://example.com/graphs/1"),
		finding("E1", "timeouts still high", "https://example.com/graphs/2"),
		finding("E2", "error rate rose"),
	), flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFindingRecorded, flow.EvItemAdded, flow.EvFindingRecorded)

	first := h.item("I1")
	if first.Source != "checkout-watch" || first.Owner != "pat" || first.Title != "checkout: timeouts rose" || first.Status != flow.ItemReady {
		t.Fatalf("cluster item = %+v", first)
	}
	if w := first.Watch; w == nil || w.Component != "checkout" || w.Key != "E1" || len(w.Findings) != 2 ||
		w.Findings[0].ID != "I1.F1" || w.Findings[1].ID != "I1.F2" ||
		w.Findings[0].Evidence[0] != "https://example.com/graphs/1" || w.Findings[1].Evidence[0] != "https://example.com/graphs/2" {
		t.Fatalf("cluster evidence = %+v", first.Watch)
	}
	if r := first.Ranking; r == nil || r.By != flow.RankBySource || !strings.Contains(r.Reason, "checkout-watch") {
		t.Fatalf("watcher item ranking = %+v", first.Ranking)
	}
	if second := h.item("I2"); second.Watch == nil || second.Watch.Key != "E2" || len(second.Watch.Findings) != 1 || second.Rank <= first.Rank {
		t.Fatalf("second cluster = %+v", second)
	}

	h.clock.advance(50 * time.Minute)
	wantEventTypes(t, h.findings(finding("E1", "timeouts again")), flow.EvFindingRecorded)
	if got := len(h.item("I1").Watch.Findings); got != 3 {
		t.Fatalf("findings in the window joined %d, want 3", got)
	}

	other := finding("E1", "payments timeouts")
	other.Component = "payments"
	wantEventTypes(t, h.findings(other), flow.EvItemAdded, flow.EvFindingRecorded)
	if it := h.item("I3"); it.Watch.Component != "payments" || it.Watch.Key != "E1" {
		t.Fatalf("other component = %+v", it.Watch)
	}

	h.clock.advance(61 * time.Minute)
	wantEventTypes(t, h.findings(finding("E1", "timeouts after a quiet hour")), flow.EvItemAdded, flow.EvFindingRecorded)
	if it := h.item("I4"); it.Watch.Key != "E1" || len(it.Watch.Findings) != 1 || len(h.item("I1").Watch.Findings) != 3 {
		t.Fatalf("finding after the window = %+v", it.Watch)
	}

	replayed := h.reload()
	replayed.View(func(s *flow.State) {
		if got := len(s.Items["I1"].Watch.Findings); got != 3 {
			t.Fatalf("replayed findings = %d", got)
		}
	})
}

func TestWatcherRateLimitDropsFindingsAndRecordsThem(t *testing.T) {
	h := watcherHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", RateLimit: 2, Owner: "pat"})
	wantEventTypes(t, h.findings(finding("E1", "one"), finding("E1", "two"), finding("E1", "three"), finding("E2", "new key")),
		flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFindingRecorded, flow.EvFindingsDropped, flow.EvFindingsDropped)
	if w := h.item("I1").Watch; len(w.Findings) != 2 || w.Dropped != 1 {
		t.Fatalf("rate-limited item = %+v", w)
	}
	h.eng.View(func(s *flow.State) {
		if len(s.Items) != 1 || s.Workstreams["default"].Sources["checkout-watch"].Dropped != 1 {
			t.Fatalf("items = %d, source drops = %d", len(s.Items), s.Workstreams["default"].Sources["checkout-watch"].Dropped)
		}
	})

	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.findings(finding("E1", "after the window")), flow.EvItemAdded, flow.EvFindingRecorded)
}

func TestWatcherSourcesAndFindingsAreValidated(t *testing.T) {
	h := watcherHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat"})
	_, err := h.eng.IntakeSource(ctx(), "operator", "", "default", "checkout-watch", sourceItems(1))
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "tracker", Command: "backlog"}))
	_, err = h.eng.RecordFindings(ctx(), "operator", "", "default", "tracker", []flow.Finding{finding("E1", "x")})
	wantCode(t, err, flow.CodeInvalid)
	for _, bad := range []flow.Finding{
		{Summary: "no key"},
		{Summary: "", Attributes: map[string]string{"fingerprint": "E1"}},
		finding("E1", "bad link", "ftp://example.com/x"),
		{Summary: "preset id", ID: "I9.F1", Attributes: map[string]string{"fingerprint": "E1"}},
	} {
		_, err := h.eng.RecordFindings(ctx(), "operator", "", "default", "checkout-watch", []flow.Finding{bad})
		wantCode(t, err, flow.CodeInvalid)
	}
	for _, spec := range []flow.WatchSpec{
		{DedupeKey: "fingerprint", Owner: "pat"},
		{Component: "checkout", Owner: "pat"},
		{Component: "checkout", DedupeKey: "fingerprint"},
		{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat", Window: "-1h"},
		{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat", RateLimit: -1},
	} {
		_, err := h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "bad", Command: "watch", Watch: &spec})
		wantCode(t, err, flow.CodeInvalid)
	}
	_, err = h.eng.AddDispatcher(ctx(), "operator", "", "default", flow.DispatcherSpec{SourceSpec: flow.SourceSpec{Name: "d", Command: "run", Every: "1m", Watch: &flow.WatchSpec{Component: "c", DedupeKey: "k", Owner: "pat"}}, DispatcherSettings: flow.DefaultDispatcherSettings()})
	wantCode(t, err, flow.CodeInvalid)
}

func TestFindingReactionsAreRecordedPerPerson(t *testing.T) {
	h := watcherHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat"})
	h.findings(finding("E1", "timeouts rose"))
	wantEventTypes(t, h.ok(h.eng.ReactToFinding(ctx(), "pat", "", "I1", "I1.F1", flow.ReactionUseful)), flow.EvFindingReacted)
	wantEventTypes(t, h.ok(h.eng.ReactToFinding(ctx(), "pat", "", "I1", "I1.F1", flow.ReactionUseful)))
	h.ok(h.eng.ReactToFinding(ctx(), "sam", "", "I1", "I1.F1", flow.ReactionNotUseful))
	h.ok(h.eng.ReactToFinding(ctx(), "pat", "", "I1", "I1.F1", flow.ReactionMute))
	reactions := h.item("I1").Watch.Findings[0].Reactions
	if len(reactions) != 2 || reactions[0].By != "sam" || reactions[0].Reaction != flow.ReactionNotUseful || reactions[1].By != "pat" || reactions[1].Reaction != flow.ReactionMute {
		t.Fatalf("reactions = %+v", reactions)
	}
	_, err := h.eng.ReactToFinding(ctx(), "pat", "", "I1", "I1.F9", flow.ReactionUseful)
	wantCode(t, err, flow.CodeNotFound)
	_, err = h.eng.ReactToFinding(ctx(), "pat", "", "I1", "I1.F1", "love")
	wantCode(t, err, flow.CodeInvalid)
}
