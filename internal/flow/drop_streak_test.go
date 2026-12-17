package flow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func dropStreakHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}}}))
	return h
}

func (h *harness) dropStreakFindings() []flow.FlowFinding {
	var out []flow.FlowFinding
	h.eng.View(func(s *flow.State) { out = s.DropStreakFindings("default") })
	return out
}

func (h *harness) dropSliceRun() {
	h.t.Helper()
	h.clock.advance(time.Minute)
	c := h.claim("runner")
	h.ok(h.eng.ReleaseRun(ctx(), "runner", "", c.RunID))
	// A dropped rework run on a still-red head holds the slice until the loop guard decides; release it as the poller would.
	var held *flow.Slice
	h.eng.View(func(s *flow.State) {
		if sl := s.Slices[c.SliceID]; sl != nil && sl.ReworkGuardPending() {
			held = sl
		}
	})
	if held != nil {
		h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: held.ID, HeadSHA: held.PR.HeadSHA, Kind: flow.ReworkGuardRelease}))
	}
}

func TestDropStreakFiresAtTheThresholdAndAReportClearsIt(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	reported := h.clock.now
	h.dropSliceRun()
	h.clock.advance(time.Minute)
	h.claim("runner")
	h.clock.advance(h.cfg.Lease)
	h.ok(h.eng.Tick(ctx()))
	if got := h.dropStreakFindings(); len(got) != 0 {
		t.Fatalf("two drops fired: %+v", got)
	}
	h.dropSliceRun()
	got := h.dropStreakFindings()
	if len(got) != 1 || got[0].Check != flow.FlowCheckDropStreak || got[0].Key != "I1.1" || got[0].ItemID != "I1" || got[0].Tier != 2 || got[0].Occurrence != "R1" ||
		got[0].Summary != "slice I1.1: runs dropped 3 times in a row, no report since "+reported.Add(time.Minute).UTC().Format(time.RFC3339) ||
		!strings.Contains(got[0].Details, "R2 lease_expired") || !strings.Contains(got[0].Details, "R3 released") {
		t.Fatalf("findings = %+v", got)
	}

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{Threshold: intp(4)}}))
	if got := h.dropStreakFindings(); len(got) != 0 {
		t.Fatalf("threshold 4 fired on three drops: %+v", got)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"flow_health.drop_streak.threshold"}))

	c := h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", c.RunID, "metronome/I1.1"))
	if got := h.dropStreakFindings(); len(got) != 0 {
		t.Fatalf("a submitted run did not clear the streak: %+v", got)
	}
}

func TestDropStreakNotifiesOncePerStreakAcrossRounds(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	round := func() flow.Result { return h.ok(h.eng.RecordFlowFindings(ctx(), "default", h.dropStreakFindings())) }
	notifiedAt := h.clock.now
	first := notices(t, round())
	if len(first) != 1 || first[0].Key != "drop_streak.I1.1" || first[0].Component != "default" || first[0].AboutItem != "I1" || first[0].ItemID != "" || first[0].Subject != "" || first[0].Occurrence == "" {
		t.Fatalf("first round = %+v", first)
	}
	delivered := func(n flow.WatchNotice) {
		t.Helper()
		wantEventTypes(t, h.ok(h.eng.RecordFlowHealthNotified(ctx(), n.Workstream, n.Component, n.Key, n.Occurrence)), flow.EvFlowHealthNotified)
	}
	delivered(first[0])
	h.clock.advance(time.Minute)
	wantEventTypes(t, round())
	h.dropSliceRun()
	wantEventTypes(t, round())
	h.eng = h.reload()
	wantEventTypes(t, round())

	c := h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", c.RunID, "metronome/I1.1"))
	wantEventTypes(t, h.ok(h.eng.PROpened(ctx(), "github", "", "I1.1", "acme/app", 10, "sha-1")), flow.EvPROpened)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", "I1.1", "sha-1", false))
	if got := h.dropStreakFindings(); len(got) != 0 {
		t.Fatalf("cleared streak still fires: %+v", got)
	}
	for range 3 {
		h.dropSliceRun()
	}
	again := notices(t, round())
	if len(again) == 1 {
		delivered(again[0])
	}
	if len(again) != 1 || again[0].Key != "drop_streak.I1.1" || again[0].Occurrence == first[0].Occurrence || !h.clock.now.Before(notifiedAt.Add(flow.DefaultWatchWindow)) {
		t.Fatalf("refired streak within the window = %+v", again)
	}
	wantEventTypes(t, round())
	h.clock.advance(flow.DefaultWatchWindow + time.Hour)
	wantEventTypes(t, round())
}

func TestAnUndeliveredDropStreakNotifiesOncePerWindow(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	round := func() flow.Result { return h.ok(h.eng.RecordFlowFindings(ctx(), "default", h.dropStreakFindings())) }
	first := notices(t, round())
	if len(first) != 1 {
		t.Fatalf("first round = %+v", first)
	}
	// The notifier keeps failing, so nothing records the delivery; the window mark still holds the notice back,
	// a restart included, until the window ends.
	for minute := range 120 {
		h.clock.advance(time.Minute)
		if minute == 60 {
			h.eng = h.reload()
		}
		wantEventTypes(t, round())
	}
	h.clock.advance(flow.DefaultWatchWindow)
	retry := notices(t, round())
	if len(retry) != 1 || retry[0].Occurrence != first[0].Occurrence {
		t.Fatalf("an undelivered streak after the window = %+v", retry)
	}
	h.clock.advance(time.Minute)
	wantEventTypes(t, round())
	n := retry[0]
	wantEventTypes(t, h.ok(h.eng.RecordFlowHealthNotified(ctx(), n.Workstream, n.Component, n.Key, n.Occurrence)), flow.EvFlowHealthNotified)
	wantEventTypes(t, h.ok(h.eng.RecordFlowHealthNotified(ctx(), n.Workstream, n.Component, n.Key, n.Occurrence)))
	wantEventTypes(t, round())
	h.clock.advance(flow.DefaultWatchWindow + time.Hour)
	h.eng = h.reload()
	wantEventTypes(t, round())
}

func TestAnUndeliveredDropStreakHoldsBackARefiredStreakWithinTheWindow(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	round := func() flow.Result { return h.ok(h.eng.RecordFlowFindings(ctx(), "default", h.dropStreakFindings())) }
	first := notices(t, round())
	if len(first) != 1 {
		t.Fatalf("first round = %+v", first)
	}
	c := h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", c.RunID, "metronome/I1.1"))
	h.ok(h.eng.PROpened(ctx(), "github", "", "I1.1", "acme/app", 10, "sha-1"))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", "I1.1", "sha-1", false))
	for range 3 {
		h.dropSliceRun()
	}
	if got := h.dropStreakFindings(); len(got) != 1 || got[0].Occurrence == first[0].Occurrence {
		t.Fatalf("refired findings = %+v", got)
	}
	wantEventTypes(t, round())
	h.clock.advance(flow.DefaultWatchWindow)
	again := notices(t, round())
	if len(again) != 1 || again[0].Occurrence == first[0].Occurrence {
		t.Fatalf("a refired undelivered streak after the window = %+v", again)
	}
}

// The flow-health loop sends a streak that cleared and fired again with Renotify set; an undelivered earlier
// notice must still hold the refire back until its window ends, while a delivered one does not.
func TestARenotifiedRefireWaitsOutAnUndeliveredNoticesWindow(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	round := func(renotify bool) flow.Result {
		findings := h.dropStreakFindings()
		for i := range findings {
			findings[i].Renotify = renotify
		}
		return h.ok(h.eng.RecordFlowFindings(ctx(), "default", findings))
	}
	clearAndRefire := func() {
		c := h.claim("runner")
		h.ok(h.eng.Submit(ctx(), "runner", "", c.RunID, "metronome/I1.1"))
		h.ok(h.eng.PROpened(ctx(), "github", "", "I1.1", "acme/app", 10, "sha-1"))
		h.ok(h.eng.ChecksCompleted(ctx(), "github", "", "I1.1", "sha-1", false))
		if got := h.dropStreakFindings(); len(got) != 0 {
			t.Fatalf("cleared streak still fires: %+v", got)
		}
		for range 3 {
			h.dropSliceRun()
		}
	}
	first := notices(t, round(false))
	if len(first) != 1 {
		t.Fatalf("first round = %+v", first)
	}
	clearAndRefire()
	if got := h.dropStreakFindings(); len(got) != 1 || got[0].Occurrence == first[0].Occurrence {
		t.Fatalf("refired findings = %+v", got)
	}
	wantEventTypes(t, round(true))
	h.clock.advance(time.Hour)
	wantEventTypes(t, round(true))
	h.clock.advance(flow.DefaultWatchWindow)
	again := notices(t, round(true))
	if len(again) != 1 || again[0].Occurrence == first[0].Occurrence {
		t.Fatalf("a renotified undelivered refire after the window = %+v", again)
	}
	n := again[0]
	wantEventTypes(t, h.ok(h.eng.RecordFlowHealthNotified(ctx(), n.Workstream, n.Component, n.Key, n.Occurrence)), flow.EvFlowHealthNotified)

	clearAndRefire()
	refired := notices(t, round(true))
	if len(refired) != 1 || refired[0].Occurrence == n.Occurrence {
		t.Fatalf("a renotified refire after a delivered notice, within the window = %+v", refired)
	}
}

func (h *harness) clearAndRefireDropStreak() {
	h.t.Helper()
	c := h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", c.RunID, "metronome/I1.1"))
	h.ok(h.eng.PROpened(ctx(), "github", "", "I1.1", "acme/app", 10, "sha-1"))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", "I1.1", "sha-1", false))
	if got := h.dropStreakFindings(); len(got) != 0 {
		h.t.Fatalf("cleared streak still fires: %+v", got)
	}
	for range 3 {
		h.dropSliceRun()
	}
}

func TestEveryDeliveredDropStreakLetsALaterStreakNotifyWithinTheWindow(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	round := func() flow.Result { return h.ok(h.eng.RecordFlowFindings(ctx(), "default", h.dropStreakFindings())) }
	start := h.clock.now
	seen := map[string]bool{}
	for streak := range 3 {
		if streak > 0 {
			h.clearAndRefireDropStreak()
		}
		if streak == 2 {
			h.eng = h.reload()
		}
		got := notices(t, round())
		if len(got) != 1 || got[0].Key != "drop_streak.I1.1" || seen[got[0].Occurrence] {
			t.Fatalf("streak %d = %+v", streak+1, got)
		}
		seen[got[0].Occurrence] = true
		n := got[0]
		wantEventTypes(t, h.ok(h.eng.RecordFlowHealthNotified(ctx(), n.Workstream, n.Component, n.Key, n.Occurrence)), flow.EvFlowHealthNotified)
		h.clock.advance(time.Minute)
		wantEventTypes(t, round())
	}
	if !h.clock.now.Before(start.Add(flow.DefaultWatchWindow)) {
		t.Fatalf("streaks spanned %s", h.clock.now.Sub(start))
	}
	h.eng = h.reload()
	wantEventTypes(t, round())
	h.clock.advance(flow.DefaultWatchWindow + time.Hour)
	wantEventTypes(t, round())
}

func TestAnUndeliveredDropStreakBetweenDeliveredOnesHoldsBackTheNextOncePerWindow(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	round := func() flow.Result { return h.ok(h.eng.RecordFlowFindings(ctx(), "default", h.dropStreakFindings())) }
	first := notices(t, round())
	if len(first) != 1 {
		t.Fatalf("first streak = %+v", first)
	}
	n := first[0]
	wantEventTypes(t, h.ok(h.eng.RecordFlowHealthNotified(ctx(), n.Workstream, n.Component, n.Key, n.Occurrence)), flow.EvFlowHealthNotified)
	h.clearAndRefireDropStreak()
	second := notices(t, round())
	if len(second) != 1 || second[0].Occurrence == n.Occurrence {
		t.Fatalf("second streak = %+v", second)
	}
	h.clearAndRefireDropStreak()
	for minute := range 120 {
		h.clock.advance(time.Minute)
		if minute == 60 {
			h.eng = h.reload()
		}
		wantEventTypes(t, round())
	}
	h.clock.advance(flow.DefaultWatchWindow)
	third := notices(t, round())
	if len(third) != 1 || third[0].Occurrence == n.Occurrence || third[0].Occurrence == second[0].Occurrence {
		t.Fatalf("third streak after the undelivered one's window = %+v", third)
	}
	h.clock.advance(time.Minute)
	wantEventTypes(t, round())
}

func TestRecordFlowHealthNotifiedValidatesItsInput(t *testing.T) {
	h := dropStreakHarness(t)
	for _, c := range []struct{ workstream, key, occurrence string }{{"missing", "k", "R1"}, {"default", " ", "R1"}, {"default", "k", ""}} {
		if _, err := h.eng.RecordFlowHealthNotified(ctx(), c.workstream, "default", c.key, c.occurrence); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
}

func TestDropStreakCountsCancelledRemoteReleaseRunsOfAnItem(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	merged := h.claimAndApprove()
	h.ok(h.eng.PRMerged(ctx(), "github", "", merged, ""))
	for range 3 {
		h.clock.advance(time.Minute)
		h.ok(h.eng.ReleaseRunWith(ctx(), "runner", "", h.claimRelease("runner", "").RunID, true))
	}
	got := h.dropStreakFindings()
	if len(got) != 1 || got[0].Key != "I1" || got[0].ItemID != "I1" || !strings.HasPrefix(got[0].Summary, "item I1: runs dropped 3 times in a row, no report since ") {
		t.Fatalf("findings = %+v", got)
	}
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", h.claimRelease("runner", "").RunID, releaseFailed))
	if got := h.dropStreakFindings(); len(got) != 0 {
		t.Fatalf("a reported release did not clear the streak: %+v", got)
	}
}

func TestDropStreakSkipsFinishedWorkAndOtherWorkstreams(t *testing.T) {
	h := dropStreakHarness(t)
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	var other []flow.FlowFinding
	h.eng.View(func(s *flow.State) { other = s.DropStreakFindings("elsewhere") })
	if len(other) != 0 || len(h.dropStreakFindings()) != 1 {
		t.Fatalf("findings = %+v / %+v", h.dropStreakFindings(), other)
	}
	h.ok(h.eng.DropSlice(ctx(), "pat", "", "I1.1", "not needed"))
	if got := h.dropStreakFindings(); len(got) != 0 {
		t.Fatalf("a dropped slice still fires: %+v", got)
	}
}

func TestDropStreakThresholdIsValidated(t *testing.T) {
	h := dropStreakHarness(t)
	for _, threshold := range []int{0, 101} {
		_, err := h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{Threshold: intp(threshold)}})
		wantCode(t, err, flow.CodeInvalid)
	}
	view := workstreamView(h.eng, "default")
	if view.FlowHealth.DropStreak.Threshold != flow.DefaultDropStreakThreshold || view.Sources["flow_health.drop_streak.threshold"] != flow.SettingSourceBuiltIn {
		t.Fatalf("threshold = %+v %v", view.FlowHealth.DropStreak, view.Sources)
	}
}

func TestDropStreakThatOpensAnItemNamesNoSubjectSoItsLinkIsTheOpenedItem(t *testing.T) {
	h := dropStreakHarness(t)
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.backlog(1)
	h.approvedItem("I1", 1)
	for range 3 {
		h.dropSliceRun()
	}
	got := notices(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", h.dropStreakFindings())))
	if len(got) != 1 || got[0].ItemID == "" || got[0].ItemID == "I1" || got[0].Subject != "" {
		t.Fatalf("notice = %+v", got)
	}
}
