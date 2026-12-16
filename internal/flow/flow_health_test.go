package flow_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestFlowHealthChecksAreOffByDefault(t *testing.T) {
	h := newHarness(t, nil)
	view := workstreamView(h.eng, "default")
	if view.FlowHealth != (flow.FlowHealthSettings{}) {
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

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialFlowHealthCheck{Enabled: new(false)}, DropStreak: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}))
	view = workstreamView(h.reload(), "default")
	if view.FlowHealth.StageAge.Enabled || view.Sources["flow_health.stage_age.enabled"] != flow.SettingSourceWorkstream ||
		view.FlowHealth.DropStreak != (flow.FlowHealthCheck{Enabled: true, OpenItem: true}) || view.Sources["flow_health.drop_streak.open_item"] != flow.SettingSourceWorkstream {
		t.Fatalf("own = %+v %v", view.FlowHealth, view.Sources)
	}

	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"flow_health.stage_age.enabled", "flow_health.drop_streak.enabled", "flow_health.drop_streak.open_item"}))
	view = workstreamView(h.reload(), "default")
	if !view.FlowHealth.StageAge.Enabled || view.Sources["flow_health.stage_age.enabled"] != flow.SettingSourceDefaults ||
		view.FlowHealth.DropStreak != (flow.FlowHealthCheck{}) || view.Sources["flow_health.drop_streak.enabled"] != flow.SettingSourceBuiltIn {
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
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}}))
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
