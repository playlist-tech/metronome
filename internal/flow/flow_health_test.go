package flow_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestFlowHealthChecksAreOffByDefault(t *testing.T) {
	h := newHarness(t, nil)
	view := workstreamView(h.eng, "default")
	if view.FlowHealth != (flow.FlowHealthSettings{DropStreak: flow.DropStreakCheck{Threshold: flow.DefaultDropStreakThreshold}}) {
		t.Fatalf("flow health = %+v", view.FlowHealth)
	}
	for _, check := range flow.FlowHealthChecks {
		for _, field := range []string{"enabled", "open_item"} {
			if source := view.Sources["flow_health."+check+"."+field]; source != flow.SettingSourceBuiltIn {
				t.Fatalf("%s.%s source = %q", check, field, source)
			}
		}
	}
}

func TestFlowHealthSettingsInheritOwnThenDefaultsThenBuiltIn(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.FlowHealth.StageAge.Enabled = new(true)
	})
	view := workstreamView(h.eng, "default")
	if !view.FlowHealth.StageAge.Enabled || view.FlowHealth.StageAge.OpenItem || view.Sources["flow_health.stage_age.enabled"] != flow.SettingSourceDefaults ||
		view.Sources["flow_health.stage_age.open_item"] != flow.SettingSourceBuiltIn || view.FlowHealth.StoppedLoops.Enabled {
		t.Fatalf("from defaults = %+v %v", view.FlowHealth, view.Sources)
	}

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(false)}}, DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}}))
	view = workstreamView(h.reload(), "default")
	if view.FlowHealth.StageAge.Enabled || view.Sources["flow_health.stage_age.enabled"] != flow.SettingSourceWorkstream ||
		view.FlowHealth.DropStreak.FlowHealthCheck != (flow.FlowHealthCheck{Enabled: true, OpenItem: true}) || view.Sources["flow_health.drop_streak.open_item"] != flow.SettingSourceWorkstream {
		t.Fatalf("own = %+v %v", view.FlowHealth, view.Sources)
	}

	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"flow_health.stage_age.enabled", "flow_health.drop_streak.enabled", "flow_health.drop_streak.open_item"}))
	view = workstreamView(h.reload(), "default")
	if !view.FlowHealth.StageAge.Enabled || view.Sources["flow_health.stage_age.enabled"] != flow.SettingSourceDefaults ||
		view.FlowHealth.DropStreak.FlowHealthCheck != (flow.FlowHealthCheck{}) || view.Sources["flow_health.drop_streak.enabled"] != flow.SettingSourceBuiltIn {
		t.Fatalf("inherited = %+v %v", view.FlowHealth, view.Sources)
	}
}

func TestSetWorkstreamFlowHealthEventRoundTrip(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{})
	wantCode(t, err, flow.CodeInvalid)
	_, err = h.eng.SetWorkstreamFlowHealth(ctx(), "stranger", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true)}})
	wantCode(t, err, flow.CodeForbidden)

	result := h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true)}}))
	wantEventTypes(t, result, flow.EvWorkstreamFlowHealthSet)
	if string(result.Events[0].Data) != `{"workstream":"default","flow_health":{"stopped_loops":{"enabled":true}}}` {
		t.Fatalf("payload = %s", result.Events[0].Data)
	}
	wantEventTypes(t, h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true)}})))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{OpenItem: new(true)}}))

	h.eng = h.reload()
	view := workstreamView(h.eng, "default")
	if view.FlowHealth.StoppedLoops != (flow.FlowHealthCheck{Enabled: true, OpenItem: true}) || view.FlowHealth.StageAge.Enabled || view.FlowHealth.DropStreak.Enabled {
		t.Fatalf("after replay = %+v", view.FlowHealth)
	}
	if !flow.KnownEventType(flow.EvWorkstreamFlowHealthSet) {
		t.Fatal("event type unknown to replay")
	}
}

func flowFinding(check, key, summary string) flow.FlowFinding {
	return flow.FlowFinding{Check: check, Key: key, Summary: summary, Tier: 2}
}

func TestFlowFindingsNotifyWithoutOpeningItemsByDefault(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	_, err := h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "intake", "intake stopped")})
	wantCode(t, err, flow.CodeInvalid)

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true)}}))
	result := h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "intake", "intake stopped")}))
	wantEventTypes(t, result, flow.EvWatchNotified)
	got := notices(t, result)
	if got[0].Source != flow.FlowHealthSource || got[0].Component != "default" || got[0].Key != "stopped_loops.intake" || got[0].ItemID != "" || got[0].Tier != 2 ||
		len(got[0].Targets) != 1 || got[0].Targets[0].Destination != "#flow" {
		t.Fatalf("notice = %+v", got)
	}
	if n := workstreamView(h.eng, "default").Usage.Ready; n != 0 {
		t.Fatalf("ready usage = %d", n)
	}

	h.eng = h.reload()
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "intake", "intake still stopped")})))
	h.clock.advance(flow.DefaultWatchWindow)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "intake", "intake stopped again")})), flow.EvWatchNotified)
}

func TestFlowFindingsOpenItemsWhenTheCheckAsks(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}}))
	result := h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckDropStreak, "ready", "five drops in a row")}))
	wantEventTypes(t, result, flow.EvItemAdded, flow.EvFindingRecorded)
	it := h.item("I1")
	if it.Source != flow.FlowHealthSource || it.Watch == nil || it.Watch.Component != "default" || it.Watch.Key != "drop_streak.ready" || it.PredictedTier != 2 || it.Status != flow.ItemReady {
		t.Fatalf("item = %+v", it)
	}
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckDropStreak, "ready", "six drops in a row")})), flow.EvFindingRecorded)
	_, err := h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{{Check: "unknown", Key: "x", Summary: "x"}})
	wantCode(t, err, flow.CodeInvalid)
	_, err = h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{{Check: flow.FlowCheckDropStreak, Summary: "no key"}})
	wantCode(t, err, flow.CodeInvalid)
}

func TestFlowFindingsOpenItemRecordsAPersistentFindingOncePerWindow(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}))
	stopped := []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "intake", "intake stopped")}
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", stopped)), flow.EvItemAdded, flow.EvFindingRecorded)
	for range 5 {
		h.clock.advance(time.Minute)
		wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", stopped)))
	}
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped[0], stopped[0]})))
	h.eng = h.reload()
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", stopped)))
	if n := len(h.item("I1").Watch.Findings); n != 1 {
		t.Fatalf("findings = %d", n)
	}

	escalated := flowFinding(flow.FlowCheckStoppedLoops, "intake", "intake stopped")
	escalated.Tier = 3
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{escalated, escalated})), flow.EvFindingRecorded)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{escalated})))
	if it := h.item("I1"); len(it.Watch.Findings) != 2 || it.PredictedTier != 3 {
		t.Fatalf("after escalation = %d findings, tier %d", len(it.Watch.Findings), it.PredictedTier)
	}

	h.clock.advance(flow.DefaultWatchWindow + time.Minute)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{escalated})), flow.EvItemAdded, flow.EvFindingRecorded)
	if it := h.item("I2"); it.Watch == nil || len(it.Watch.Findings) != 1 {
		t.Fatalf("after window = %+v", it)
	}
}

func TestFlowFindingsOpenItemDoesNotRepeatDropsOnceTheItemIsFull(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}}))
	for round := range 5 {
		batch := make([]flow.FlowFinding, 100)
		for i := range batch {
			batch[i] = flowFinding(flow.FlowCheckDropStreak, "ready", fmt.Sprintf("drop streak %d", round*100+i))
		}
		h.ok(h.eng.RecordFlowFindings(ctx(), "default", batch))
	}
	if n := len(h.item("I1").Watch.Findings); n != 500 {
		t.Fatalf("findings = %d", n)
	}
	full := []flow.FlowFinding{flowFinding(flow.FlowCheckDropStreak, "ready", "drop streak past full")}
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", full)), flow.EvFindingsDropped)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckDropStreak, "ready", "drop streak 499")})))
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckDropStreak, "ready", "drop streak 499")})))
	for range 5 {
		h.clock.advance(time.Minute)
		wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", full)))
	}
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckDropStreak, "ready", "another past full")})))
	h.eng = h.reload()
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", full)))
	h.clock.advance(flow.DefaultWatchWindow + time.Minute)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", full)), flow.EvItemAdded, flow.EvFindingRecorded)
}

func TestFlowFindingsOpenItemDropsAPersistentFindingOncePerWindowWhileReadyIsFull(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(1)}))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}))
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "intake", "intake stopped")})), flow.EvItemAdded, flow.EvFindingRecorded)
	merge := []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "merge", "merge stopped")}
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", append(merge, merge[0]))), flow.EvFindingsDropped)
	for round := range 5 {
		h.clock.advance(time.Minute)
		wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "merge", fmt.Sprintf("merge stopped %d", round))})))
	}
	h.eng = h.reload()
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", merge)))
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{flowFinding(flow.FlowCheckStoppedLoops, "review", "review stopped")})), flow.EvFindingsDropped)

	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(5)}))
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", merge)), flow.EvItemAdded, flow.EvFindingRecorded)
}

func TestFlowFindingsRenotifyOnlyWhenAskedAndCarryEvidence(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true)}}))
	stopped := flowFinding(flow.FlowCheckStoppedLoops, "manager default", "stopped after 3 failures: boom")
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped})), flow.EvWatchNotified)
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped})))

	stopped.Renotify = true
	result := h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped}))
	wantEventTypes(t, result, flow.EvWatchNotified)
	if got := notices(t, result); got[0].Key != "stopped_loops.manager default" {
		t.Fatalf("notice = %+v", got)
	}
	h.eng = h.reload()
	h.clock.advance(time.Minute)
	stopped.Renotify = false
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped})))
}

func TestFlowFindingsRenotifyWithOpenItem(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}))
	stopped := flowFinding(flow.FlowCheckStoppedLoops, "manager default", "stopped after 3 failures: boom")
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped})), flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified)
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped})))

	stopped.Renotify = true
	result := h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped}))
	wantEventTypes(t, result, flow.EvWatchNotified)
	if got := notices(t, result); got[0].Key != "stopped_loops.manager default" || got[0].ItemID != "I1" {
		t.Fatalf("notice = %+v", got)
	}
	if got := len(h.item("I1").Watch.Findings); got != 1 {
		t.Fatalf("findings on item = %d, want the repeat left unrecorded", got)
	}
	h.eng = h.reload()
	h.clock.advance(time.Minute)
	stopped.Renotify = false
	wantEventTypes(t, h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped})))

	stopped.Renotify, stopped.Summary = true, "stopped after 4 failures: boom"
	result = h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{stopped}))
	wantEventTypes(t, result, flow.EvFindingRecorded, flow.EvWatchNotified)
	if got := notices(t, result); len(got) != 1 || got[0].ItemID != "I1" {
		t.Fatalf("notices = %+v", got)
	}
}

func TestFlowFindingsKeepEvidenceOnTheOpenItem(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}))
	finding := flowFinding(flow.FlowCheckStoppedLoops, "manager default", "stopped after 3 failures: boom")
	finding.Evidence = []string{"https://board.example.com/?workstream=default"}
	h.ok(h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{finding}))
	if got := h.item("I1").Watch.Findings[0].Evidence; len(got) != 1 || got[0] != finding.Evidence[0] {
		t.Fatalf("evidence = %v", got)
	}
	finding.Key, finding.Evidence = "notify default", []string{"not a url"}
	_, err := h.eng.RecordFlowFindings(ctx(), "default", []flow.FlowFinding{finding})
	wantCode(t, err, flow.CodeInvalid)
}
