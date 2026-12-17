package flow_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func stageAgeHarness(t *testing.T, thresholds flow.PartialStageAgeThresholds) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}, Thresholds: thresholds,
	}}))
	return h
}

func (h *harness) stageAgeFindings() []flow.FlowFinding {
	var findings []flow.FlowFinding
	h.eng.View(func(s *flow.State) { findings = s.StageAgeFindings("default", h.clock.Now()) })
	return findings
}

// stageAgeRound records the stage-age findings and holds every notice as delivered, as a round whose notifier works does.
func (h *harness) stageAgeRound() flow.Result {
	h.t.Helper()
	findings := h.stageAgeFindings()
	result := h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, findings, nil))
	var delivered []flow.FlowFinding
	for _, notice := range notices(h.t, result) {
		for _, f := range findings {
			if notice.Key == flow.FlowCheckStageAge+"."+f.Key {
				delivered = append(delivered, f)
			}
		}
	}
	held := h.ok(h.eng.HoldDeliveredFlowFindings(ctx(), "default", flow.FlowCheckStageAge, delivered))
	result.Events = append(result.Events, held.Events...)
	return result
}

func findingKeys(findings []flow.FlowFinding) []string {
	keys := []string{}
	for _, f := range findings {
		keys = append(keys, f.Key)
	}
	return keys
}

func TestStageAgeThresholdsAreOffByDefaultInheritAndValidate(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.FlowHealth.StageAge.Thresholds.Review = new("4h0m0s")
	})
	view := workstreamView(h.eng, "default")
	if view.FlowHealth.StageAge.Enabled || view.FlowHealth.StageAge.Thresholds != (flow.StageAgeThresholds{Review: "4h0m0s"}) ||
		view.Sources["flow_health.stage_age.thresholds.review"] != flow.SettingSourceDefaults || view.Sources["flow_health.stage_age.thresholds.plan"] != flow.SettingSourceBuiltIn {
		t.Fatalf("defaults = %+v %v", view.FlowHealth.StageAge, view.Sources)
	}
	if _, on := view.FlowHealth.StageAge.Thresholds.Threshold(flow.StagePlan); on {
		t.Fatal("an unset stage has a threshold")
	}

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{
		Thresholds: flow.PartialStageAgeThresholds{Review: new("OFF"), Plan: new("90m")},
	}}))
	view = workstreamView(h.reload(), "default")
	plan, planOn := view.FlowHealth.StageAge.Thresholds.Threshold(flow.StagePlan)
	if _, reviewOn := view.FlowHealth.StageAge.Thresholds.Threshold(flow.StageReview); reviewOn || !planOn || plan != 90*time.Minute ||
		view.FlowHealth.StageAge.Thresholds != (flow.StageAgeThresholds{Review: "off", Plan: "1h30m0s"}) || view.Sources["flow_health.stage_age.thresholds.review"] != flow.SettingSourceWorkstream {
		t.Fatalf("own = %+v %v", view.FlowHealth.StageAge, view.Sources)
	}

	for _, bad := range []string{"30s", "721h", "90s", "soon", ""} {
		_, err := h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{Thresholds: flow.PartialStageAgeThresholds{Execute: new(bad)}}})
		wantCode(t, err, flow.CodeInvalid)
	}
	_, err := (flow.WorkstreamDefaults{FlowHealth: flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{Thresholds: flow.PartialStageAgeThresholds{Backlog: new("1s")}}}}).Canonical()
	wantCode(t, err, flow.CodeInvalid)

	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"flow_health.stage_age.thresholds.review"}))
	if view = workstreamView(h.reload(), "default"); view.FlowHealth.StageAge.Thresholds.Review != "4h0m0s" {
		t.Fatalf("inherited = %+v", view.FlowHealth.StageAge)
	}
}

func TestStageAgeFindingFiresClearsAndDedupesBySliceAndCheck(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Review: new("4h")})
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.claim("runner")
	h.toReview("I1.1")

	h.clock.advance(3 * time.Hour)
	wantEventTypes(t, h.stageAgeRound())

	h.clock.advance(6 * time.Hour)
	findings := h.stageAgeFindings()
	if len(findings) != 1 || findings[0].Key != "I1.1" || findings[0].ItemID != "I1" || findings[0].Tier != 1 ||
		findings[0].Summary != "ACME-1 slice 1 in Review for 9h, threshold 4h, no open ask" {
		t.Fatalf("findings = %+v", findings)
	}
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	got := notices(t, result)
	if got[0].Source != flow.FlowHealthSource || got[0].Component != "default" || got[0].Key != "stage_age.I1.1" || got[0].Subject != "I1" || got[0].ItemID != "" ||
		got[0].Title != findings[0].Summary || len(got[0].Targets) != 1 {
		t.Fatalf("notice = %+v", got)
	}
	if n := workstreamView(h.eng, "default").Usage.Ready; n != 0 {
		t.Fatalf("a notify-only finding took Ready: %d", n)
	}

	h.clock.advance(time.Hour)
	wantEventTypes(t, h.stageAgeRound())
	h.eng = h.reload()
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.stageAgeRound())

	h.ok(h.eng.PRChangesRequested(ctx(), "github", "", "I1.1", "rev"))
	if findings := h.stageAgeFindings(); len(findings) != 0 {
		t.Fatalf("findings after leaving Review = %+v", findings)
	}
	wantEventTypes(t, h.stageAgeRound(), flow.EvFlowFindingsHeld)
	wantEventTypes(t, h.stageAgeRound())

	h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I1.1").RunID, "metronome/I1.1"))
	h.newHead("I1.1", "sha-2")
	h.clock.advance(5 * time.Hour)
	result = h.stageAgeRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].Title != "ACME-1 slice 1 in Review for 5h, threshold 4h, no open ask" {
		t.Fatalf("refired = %+v", got)
	}

	h.clock.advance(flow.DefaultWatchWindow + time.Hour)
	wantEventTypes(t, h.stageAgeRound())
}

func TestStageAgeOpenAskAccountsForTheWait(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h"), Review: new("4h")})
	h.backlog(3)
	h.approvedItem("I3", 1)
	h.claim("runner")
	h.toReview("I3.1")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Which first?", ""))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I3.1"}, flow.AskAnswer, "Which format?", ""))

	h.clock.advance(5 * time.Hour)
	if keys := findingKeys(h.stageAgeFindings()); len(keys) != 1 || keys[0] != "I2" {
		t.Fatalf("findings = %v", keys)
	}
	wantEventTypes(t, h.stageAgeRound(), flow.EvWatchNotified, flow.EvFlowFindingsHeld)

	var sliceAsk string
	h.eng.View(func(s *flow.State) {
		for id, flag := range s.Flags {
			if !flag.Closed && flag.Subject.ID == "I3.1" {
				sliceAsk = id
			}
		}
	})
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", sliceAsk, "CSV"))
	findings := h.stageAgeFindings()
	if keys := findingKeys(findings); len(keys) != 2 || keys[0] != "I2" || keys[1] != "I3.1" {
		t.Fatalf("findings after the slice ask closed = %v", keys)
	}
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].Key != "stage_age.I3.1" {
		t.Fatalf("notice = %+v", got)
	}
}

func TestStageAgeCheckOffReportsNothingAndClearsWhatItHeld(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.stageAgeRound(), flow.EvWatchNotified, flow.EvFlowFindingsHeld)

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(false)}}}))
	_, err := h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings(), nil)
	wantCode(t, err, flow.CodeInvalid)
	wantEventTypes(t, h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, nil, nil)), flow.EvFlowFindingsHeld)
	wantEventTypes(t, h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, nil, nil)))
	if !flow.KnownEventType(flow.EvFlowFindingsHeld) {
		t.Fatal("event type unknown to replay")
	}
}

func TestStageAgeOpenItemOpensOneBacklogItemPerEpisode(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Plan: new("2h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.clock.advance(3 * time.Hour)
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFlowFindingsHeld, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].ItemID != "I2" || got[0].Subject != "I1" || got[0].Title != "ACME-1 in Plan for 3h, threshold 2h, no open ask" {
		t.Fatalf("notice = %+v", got)
	}
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.stageAgeRound())
	if n := len(h.item("I2").Watch.Findings); n != 1 {
		t.Fatalf("findings on the opened item = %d", n)
	}
}

func TestStageAgeIgnoresTheBacklogItemsItOpened(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFlowFindingsHeld, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].ItemID != "I2" || got[0].Subject != "I1" {
		t.Fatalf("notice = %+v", got)
	}
	if source := h.item("I2").Source; source != flow.FlowHealthSource {
		t.Fatalf("opened item source = %q", source)
	}

	for range 3 {
		h.clock.advance(2 * time.Hour)
		if keys := findingKeys(h.stageAgeFindings()); len(keys) != 1 || keys[0] != "I1" {
			t.Fatalf("findings = %v", keys)
		}
		wantEventTypes(t, h.stageAgeRound())
	}
	if n := workstreamView(h.eng, "default").Usage.Ready; n != 2 {
		t.Fatalf("Ready = %d, want the stuck card and the one item opened for it", n)
	}
}

func TestStageAgeFindingThatReachesNoTargetIsNotHeldAndFiresOnALaterRound(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", nil))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.stageAgeRound())
	wantEventTypes(t, h.stageAgeRound())

	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].Key != "stage_age.I1" {
		t.Fatalf("notice = %+v", got)
	}
	wantEventTypes(t, h.stageAgeRound())
}

func TestStageAgeNoticeIsHeldOnlyOnceDeliveredSoARestartBeforeDeliveryNotifiesAgain(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings(), nil)), flow.EvWatchNotified)
	holding := true
	h.eng.View(func(s *flow.State) { holding = s.HoldsFlowFindings("default", flow.FlowCheckStageAge) })
	if holding {
		t.Fatal("a notice no notifier has delivered is held")
	}

	h.eng = h.reload()
	h.clock.advance(time.Minute)
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].Title != "ACME-1 in Backlog for 2h1m, threshold 1h, no open ask" {
		t.Fatalf("notice = %+v", got)
	}
	h.eng = h.reload()
	wantEventTypes(t, h.stageAgeRound())
	wantEventTypes(t, h.ok(h.eng.HoldDeliveredFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings())))
	_, err := h.eng.HoldDeliveredFlowFindings(ctx(), "default", flow.FlowCheckStageAge, []flow.FlowFinding{{Check: flow.FlowCheckDropStreak, Key: "I1"}})
	wantCode(t, err, flow.CodeInvalid)
}

func TestStageAgeRefWithControlCharactersStillReports(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1\tsplit\nline", Title: "item", Owner: "pat", PredictedTier: intp(2)}}))
	h.clock.advance(2 * time.Hour)
	findings := h.stageAgeFindings()
	if len(findings) != 1 || findings[0].Summary != "ACME-1 split line in Backlog for 2h, threshold 1h, no open ask" {
		t.Fatalf("findings = %+v", findings)
	}
	wantEventTypes(t, h.stageAgeRound(), flow.EvWatchNotified, flow.EvFlowFindingsHeld)
}

func TestStageAgeOpenItemDroppedWhileReadyIsFullIsNotHeldAndOpensItsItemLater(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", nil))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(1)}))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.stageAgeRound(), flow.EvFindingsDropped)
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.stageAgeRound())

	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(5)}))
	wantEventTypes(t, h.stageAgeRound(), flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFlowFindingsHeld)
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.stageAgeRound())
}

func TestStageAgeOpenItemWithReadyFullAndEveryNotifierFailingHoldsEachOutcomeOnlyOnceDone(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(1)}))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	undelivered := func() flow.Result {
		return h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings(), nil))
	}
	wantEventTypes(t, undelivered(), flow.EvFindingsDropped, flow.EvWatchNotified)
	holding := true
	h.eng.View(func(s *flow.State) { holding = s.HoldsFlowFindings("default", flow.FlowCheckStageAge) })
	if holding {
		t.Fatal("a finding that opened no item and reached no notifier is held")
	}
	h.clock.advance(2 * time.Minute)
	wantEventTypes(t, undelivered(), flow.EvWatchNotified)

	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(5)}))
	h.clock.advance(4 * time.Minute)
	result := undelivered()
	wantEventTypes(t, result, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].ItemID != "I2" || got[0].Subject != "I1" {
		t.Fatalf("notice = %+v", got)
	}
	h.eng = h.reload()
	h.clock.advance(8 * time.Minute)
	result = h.stageAgeRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].ItemID != "I2" {
		t.Fatalf("delivered notice = %+v", got)
	}
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.stageAgeRound())
	if n := len(h.item("I2").Watch.Findings); n != 1 {
		t.Fatalf("findings on the opened item = %d", n)
	}
}

func TestStageAgeOpenItemNoticeDeliveredWhileReadyIsFullOpensItsItemLaterWithoutASecondNotice(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(1)}))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvFindingsDropped, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].ItemID != "" {
		t.Fatalf("notice = %+v", got)
	}
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.stageAgeRound())

	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(5)}))
	wantEventTypes(t, h.stageAgeRound(), flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFlowFindingsHeld)
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.stageAgeRound())
}

func TestStageAgeFindingThatCannotBeRecordedDoesNotStopTheOthers(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	findings := append([]flow.FlowFinding{{Check: flow.FlowCheckStageAge, Key: " ", Summary: "bad", Tier: 1}}, h.stageAgeFindings()...)
	result, err := h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, findings, nil)
	var skipped *flow.SkippedFlowFindings
	if !errors.As(err, &skipped) || len(skipped.Errs) != 1 {
		t.Fatalf("err = %v", err)
	}
	wantEventTypes(t, result, flow.EvWatchNotified)
	if got := notices(t, result); got[0].Key != "stage_age.I1" {
		t.Fatalf("notice = %+v", got)
	}
	if !slices.Equal(result.FlowFindingsUnworked, []string{"stage_age."}) {
		t.Fatalf("unworked = %v, want only the finding that could not be recorded", result.FlowFindingsUnworked)
	}
}

func TestStageAgeFindingWaitingToRetryIsNeitherNotifiedNorCleared(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings(), nil)),
		flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings(), []string{"stage_age.I1"})))
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].ItemID != "I2" {
		t.Fatalf("retried notice = %+v", got)
	}
}

func TestStageAgeFindingsThatWriteNothingLeaveTheCapToLaterFindings(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(2 * flow.MaxFlowFindingsPerBatch)}))
	h.backlog(flow.MaxFlowFindingsPerBatch + 1)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(1)}))
	h.clock.advance(2 * time.Hour)
	findings := h.stageAgeFindings()
	if len(findings) != flow.MaxFlowFindingsPerBatch+1 {
		t.Fatalf("findings = %d", len(findings))
	}
	newest := flow.FlowCheckStageAge + "." + findings[len(findings)-1].Key
	noticed := func(result flow.Result) []string {
		keys := []string{}
		for _, notice := range notices(t, result) {
			keys = append(keys, notice.Key)
		}
		return keys
	}

	result := h.stageAgeRound()
	if keys := noticed(result); result.FlowFindingsHeldBack != 1 || len(keys) != flow.MaxFlowFindingsPerBatch || slices.Contains(keys, newest) {
		t.Fatalf("first round held back %d, noticed %d, newest noticed %v", result.FlowFindingsHeldBack, len(keys), slices.Contains(keys, newest))
	}
	if !slices.Equal(result.FlowFindingsUnworked, []string{newest}) {
		t.Fatalf("first round unworked = %v, want [%s]", result.FlowFindingsUnworked, newest)
	}
	h.clock.advance(time.Minute)
	result = h.stageAgeRound()
	if keys := noticed(result); result.FlowFindingsHeldBack != 0 || len(keys) != 1 || keys[0] != newest || len(result.FlowFindingsUnworked) != 0 {
		t.Fatalf("Ready-full findings starved the newest: held back %d, noticed %v, unworked %v", result.FlowFindingsHeldBack, keys, result.FlowFindingsUnworked)
	}
	h.clock.advance(time.Minute)
	if result = h.stageAgeRound(); result.FlowFindingsHeldBack != 0 || len(result.Events) != 0 {
		t.Fatalf("a round with nothing left to do = held back %d, %d events", result.FlowFindingsHeldBack, len(result.Events))
	}
}

func TestStageAgeFindingThatMovesStraightToAnotherOutstayedStageClearsAndFiresInOneRound(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h"), Plan: new("1h")})
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.stageAgeRound(), flow.EvWatchNotified, flow.EvFlowFindingsHeld)

	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.clock.advance(2 * time.Hour)
	result := h.stageAgeRound()
	wantEventTypes(t, result, flow.EvFlowFindingsHeld, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].Key != "stage_age.I1" || got[0].Title != "ACME-1 in Plan for 2h, threshold 1h, no open ask" {
		t.Fatalf("notice = %+v", got)
	}
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.stageAgeRound())
}

func TestStageAgeOpenItemEpisodeJoiningAnItemWhoseEarlierNoticeWasNeverDeliveredStillOwesItsNotice(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h"), Plan: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	// Every notifier fails: the notice is decided but never delivered, so only the item is held.
	result := h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings(), nil))
	wantEventTypes(t, result, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	if got := notices(t, result); got[0].ItemID != "I2" {
		t.Fatalf("first episode notice = %+v", got)
	}

	// The card moves on and outstays Plan within 24 hours, a new episode that joins the item the first one opened.
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.clock.advance(2 * time.Hour)
	result = h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckStageAge, h.stageAgeFindings(), nil))
	got := notices(t, result)
	if len(got) != 1 || got[0].Key != "stage_age.I1" || got[0].ItemID != "I2" || got[0].Title != "ACME-1 in Plan for 2h, threshold 1h, no open ask" {
		t.Fatalf("a joined episode whose earlier notice was never delivered sent notices %+v", got)
	}
	if n := len(h.item("I2").Watch.Findings); n != 2 {
		t.Fatalf("findings on the joined item = %d", n)
	}

	// Still undelivered, the notice is owed again on the next round, and held once a notifier delivers it.
	h.clock.advance(2 * time.Minute)
	result = h.stageAgeRound()
	if got := notices(t, result); len(got) != 1 || got[0].ItemID != "I2" {
		t.Fatalf("retried notice = %+v", got)
	}
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.stageAgeRound())
}

func TestStageAgeOpenItemEpisodeJoiningAnItemWhoseEarlierNoticeWasDeliveredSendsNoNotice(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h"), Plan: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.backlog(1)
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.stageAgeRound(), flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFlowFindingsHeld, flow.EvFlowFindingsHeld)

	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.clock.advance(2 * time.Hour)
	result := h.stageAgeRound()
	if got := notices(t, result); len(got) != 0 {
		t.Fatalf("a joined episode whose earlier notice was delivered sent notices %+v", got)
	}
	if n := len(h.item("I2").Watch.Findings); n != 2 {
		t.Fatalf("findings on the joined item = %d", n)
	}
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.stageAgeRound())
}

func TestStageAgeOpenItemEpisodeDroppedInTheRoundThatClearsTheLastOneIsDroppedOnce(t *testing.T) {
	h := stageAgeHarness(t, flow.PartialStageAgeThresholds{Backlog: new("1h"), Plan: new("1h")})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{OpenItem: new(true)}}}))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(2)}))
	h.backlog(2)
	h.clock.advance(2 * time.Hour)
	h.stageAgeRound()

	// The card outstays Plan after the first episode's item has left the clustering window, with Ready full, so the
	// round that clears the first episode drops the second.
	h.clock.advance(25 * time.Hour)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(1)}))
	h.clock.advance(2 * time.Hour)
	drops := 0
	for range 2 {
		for _, e := range h.stageAgeRound().Events {
			if e.Type == flow.EvFindingsDropped && strings.Contains(string(e.Data), `"key":"stage_age.I1"`) {
				drops++
			}
		}
		h.clock.advance(time.Minute)
	}
	if drops != 1 {
		t.Fatalf("the second episode was dropped %d times, want once", drops)
	}
}
