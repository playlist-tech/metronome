package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func flowHealthHarness(t *testing.T) (*app, *flowHealthDeps) {
	t.Helper()
	cfg, err := instance.ParseWith([]byte(`{"version":1,"actor":"example","commands":[` +
		`{"name":"chat","kind":"notify","command":["true"]},` +
		`{"name":"broken","kind":"notify","command":["false"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cfg.LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	engineConfig := flow.DefaultConfig()
	engineConfig.Operators, engineConfig.Loops = []string{"operator"}, registry
	eng, err := flow.NewEngine(t.Context(), engineConfig, store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{out: io.Discard, errOut: io.Discard, now: time.Now, client: &api.Client{}}
	return a, &flowHealthDeps{eng: eng, health: supervise.NewHealth(nil, nil), registry: registry}
}

func runFlowHealthLoop(t *testing.T, a *app, deps *flowHealthDeps, loop supervise.Loop) supervise.LoopStatus {
	t.Helper()
	supervise.Run(t.Context(), []supervise.Loop{loop}, supervise.Options{Health: deps.health, Out: io.Discard, Err: io.Discard,
		Wait: func(context.Context, time.Duration) error { return context.Canceled }})
	for _, status := range deps.health.Snapshot().Loops {
		if status.Name == loop.Name {
			return status
		}
	}
	t.Fatalf("no loop %s in health", loop.Name)
	return supervise.LoopStatus{}
}

func TestInstanceLoopsAddAFlowHealthLoopPerWorkstream(t *testing.T) {
	a, deps := flowHealthHarness(t)
	cfg := instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}}
	if loops := a.instanceLoops(cfg); len(loops) != 0 {
		t.Fatalf("loops without serve deps = %d", len(loops))
	}
	a.flowHealth = deps
	loops := a.instanceLoops(cfg)
	if len(loops) != 1 || loops[0].Kind != "flow_health" || loops[0].Name != "flow-health default" || loops[0].Workstream != "default" || loops[0].Every != time.Minute {
		t.Fatalf("loops = %+v", loops)
	}
	all := flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}
	if _, err := deps.eng.SetWorkstreamFlowHealth(t.Context(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: all, StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: all}, DropStreak: all}); err != nil {
		t.Fatal(err)
	}
	seq := deps.eng.LastSeq()
	deps.health.Register(loops)
	status := runFlowHealthLoop(t, a, deps, loops[0])
	if status.State != "healthy" || status.Summary != "3 of 3 checks on, 0 findings" || len(status.FlowHealth) != 3 || deps.eng.LastSeq() != seq {
		t.Fatalf("status = %+v", status)
	}
	for index, name := range flow.FlowHealthChecks {
		if check := status.FlowHealth[index]; check.Name != name || !check.Enabled || !check.OpenItem || len(check.Findings) != 0 {
			t.Fatalf("check %d = %+v", index, check)
		}
	}
}

func TestFlowHealthRoundNotifiesAfterRecordingAndCountsFailedNotifiers(t *testing.T) {
	a, deps := flowHealthHarness(t)
	ctx := t.Context()
	targets := []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}, {Notifier: "broken", Destination: "#oncall"}}
	if _, err := deps.eng.SetWorkstreamNotify(ctx, "operator", "", "default", targets); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true)}}); err != nil {
		t.Fatal(err)
	}
	fired := false
	checks := []flowHealthCheck{
		{name: flow.FlowCheckStoppedLoops, fire: func(input flowHealthInput) []flow.FlowFinding {
			fired = input.workstream == "default" && input.eng == deps.eng
			return []flow.FlowFinding{{Key: "intake", Summary: "intake default stopped", Tier: 2}}
		}},
		{name: flow.FlowCheckStageAge, fire: func(flowHealthInput) []flow.FlowFinding {
			t.Error("a check that is off ran")
			return nil
		}},
	}
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	round := flowHealthRound("default", deps, checks)
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})
	status := runFlowHealthLoop(t, a, deps, loop)
	if !fired || status.State != "healthy" || status.Notices == nil || status.Notices.Sent != 1 || status.Notices.Failed != 1 ||
		!strings.Contains(status.Notices.LastError, "notifier broken for #oncall") || len(status.Notify) != 2 {
		t.Fatalf("status = %+v notices %+v", status, status.Notices)
	}
	if check := status.FlowHealth[0]; !check.Enabled || check.OpenItem || len(check.Findings) != 1 || check.Findings[0].Summary != "intake default stopped" || check.LastFindingAt.IsZero() {
		t.Fatalf("stopped_loops = %+v", check)
	}
	var items int
	deps.eng.View(func(s *flow.State) { items = len(s.Items) })
	if items != 0 {
		t.Fatalf("a notify-only finding opened %d items", items)
	}
}

func TestFlowHealthNotificationText(t *testing.T) {
	target := flow.NotifyTarget{Notifier: "chat", Destination: "#flow"}
	notice := flow.WatchNotice{Workstream: "default", Source: flow.FlowHealthSource, Component: "default", Title: "intake default stopped", Tier: 2, Trigger: flow.NotifyNewCluster}
	if n := newWatchNotification("", notice, target); n.OpenedItem || n.Text != "default: intake default stopped (tier 2). Flow health opened no Backlog item." {
		t.Fatalf("notify-only = %+v", n)
	}
	notice.ItemID = "I3"
	if n := newWatchNotification("", notice, target); !n.OpenedItem || n.Text != "default: intake default stopped (tier 2). Flow health opened Backlog item I3." {
		t.Fatalf("opened = %+v", n)
	}
}

func TestFlowHealthFlagParsing(t *testing.T) {
	var settings flow.PartialFlowHealth
	enabled := func(check *flow.PartialFlowHealthCheck) **bool { return &check.Enabled }
	for _, value := range []string{"stage_age=on", "drop_streak=off"} {
		if err := setFlowHealthFlag(&settings, value, enabled); err != nil {
			t.Fatal(err)
		}
	}
	if settings.StageAge.Enabled == nil || !*settings.StageAge.Enabled || settings.DropStreak.Enabled == nil || *settings.DropStreak.Enabled || settings.StoppedLoops.Enabled != nil {
		t.Fatalf("settings = %+v", settings)
	}
	for _, value := range []string{"stage_age", "stage_age=yes", "queue_depth=on"} {
		if err := setFlowHealthFlag(&settings, value, enabled); err == nil {
			t.Fatalf("%s accepted", value)
		}
	}
}

func TestStageAgeThresholdFlagParsing(t *testing.T) {
	var settings flow.PartialFlowHealth
	for _, value := range []string{"review=4h", "Backlog=off"} {
		if err := setStageAgeThresholdFlag(&settings, value); err != nil {
			t.Fatal(err)
		}
	}
	if thresholds := settings.StageAge.Thresholds; thresholds.Review == nil || *thresholds.Review != "4h" || thresholds.Backlog == nil || *thresholds.Backlog != "off" || thresholds.Plan != nil {
		t.Fatalf("thresholds = %+v", thresholds)
	}
	for _, value := range []string{"review", "review=", "queue=4h"} {
		if err := setStageAgeThresholdFlag(&settings, value); err == nil {
			t.Fatalf("%s accepted", value)
		}
	}
}

func TestFlowHealthBoardLines(t *testing.T) {
	lines := flowHealthLines(supervise.LoopStatus{FlowHealth: []supervise.FlowHealthCheck{
		{Name: flow.FlowCheckStoppedLoops, Enabled: true, Findings: []supervise.FlowHealthFinding{{Key: "intake", Summary: "intake default stopped", Tier: 2}}},
		{Name: flow.FlowCheckStageAge, Enabled: true, OpenItem: true},
		{Name: flow.FlowCheckDropStreak},
	}})
	want := []string{"stopped_loops: notifies only, 1 finding: intake default stopped (tier 2)", "stage_age: opens Backlog items, 0 findings", "drop_streak: off"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("lines = %q", lines)
	}
}

func TestFlowHealthStageAgeRoundNotifiesOnceWithAnItemLinkAndRecordsAFailedNotifier(t *testing.T) {
	sink := filepath.Join(t.TempDir(), "notice.json")
	cfg, err := instance.ParseWith([]byte(`{"version":1,"actor":"example","commands":[` +
		`{"name":"chat","kind":"notify","command":["sh","-c","cat > ` + sink + `"]},` +
		`{"name":"broken","kind":"notify","command":["false"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cfg.LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	engineConfig := flow.DefaultConfig()
	engineConfig.Operators, engineConfig.Loops = []string{"operator"}, registry
	eng, err := flow.NewEngine(t.Context(), engineConfig, store.NewMemory(), clock)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{out: io.Discard, errOut: io.Discard, now: clock, client: &api.Client{}}
	deps := &flowHealthDeps{eng: eng, health: supervise.NewHealth(nil, nil), registry: registry, boardURL: "https://board.example.com"}
	ctx := t.Context()
	if _, err := eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "broken", Destination: "#oncall"}, {Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}, Thresholds: flow.PartialStageAgeThresholds{Backlog: new("4h")},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SyncBacklog(ctx, "test", "", "", []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	loops := a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	if len(loops) != 0 {
		t.Fatalf("loops without serve deps = %d", len(loops))
	}
	a.flowHealth = deps
	loops = a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	deps.health.Register(loops)

	now = now.Add(9 * time.Hour)
	status := runFlowHealthLoop(t, a, deps, loops[0])
	stageAge := status.FlowHealth[1]
	if status.State != "healthy" || status.Summary != "1 of 3 checks on, 1 findings" || stageAge.Name != flow.FlowCheckStageAge || len(stageAge.Findings) != 1 ||
		stageAge.Findings[0].Key != "I1" || stageAge.Findings[0].Summary != "acme/app#7 in Backlog for 9h, threshold 4h, no open ask" {
		t.Fatalf("status = %+v", status)
	}
	if status.Notices == nil || status.Notices.Sent != 1 || status.Notices.Failed != 1 || !strings.Contains(status.Notices.LastError, "notifier broken for #oncall") {
		t.Fatalf("notices = %+v", status.Notices)
	}
	var sent watchNotification
	if data, err := os.ReadFile(sink); err != nil || json.Unmarshal(data, &sent) != nil {
		t.Fatal(string(data), err)
	}
	if sent.Link != "https://board.example.com/items/I1" || sent.OpenedItem || sent.Watcher != flow.FlowHealthSource ||
		sent.Text != "default: acme/app#7 in Backlog for 9h, threshold 4h, no open ask (tier 1). Flow health opened no Backlog item. https://board.example.com/items/I1" {
		t.Fatalf("notification = %+v", sent)
	}

	now = now.Add(time.Hour)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if len(status.FlowHealth[1].Findings) != 1 || status.Notices.Sent != 1 || status.Notices.Failed != 1 {
		t.Fatalf("a held finding notified again: %+v %+v", status.FlowHealth[1], status.Notices)
	}
	if _, err := eng.StartPlan(ctx, "test", "", "", "I1"); err != nil {
		t.Fatal(err)
	}
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if len(status.FlowHealth[1].Findings) != 0 || status.State != "healthy" {
		t.Fatalf("after leaving Backlog = %+v", status)
	}
}

func TestFlowHealthStageAgeNoticeThatEveryNotifierFailsIsRetriedNextRound(t *testing.T) {
	a, deps := flowHealthHarness(t)
	now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	engineConfig := flow.DefaultConfig()
	engineConfig.Operators, engineConfig.Loops = []string{"operator"}, deps.registry
	eng, err := flow.NewEngine(t.Context(), engineConfig, store.NewMemory(), clock)
	if err != nil {
		t.Fatal(err)
	}
	a.now, deps.eng = clock, eng
	ctx := t.Context()
	if _, err := eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "broken", Destination: "#oncall"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}, Thresholds: flow.PartialStageAgeThresholds{Backlog: new("4h")},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SyncBacklog(ctx, "test", "", "", []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	a.flowHealth = deps
	loops := a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	deps.health.Register(loops)

	now = now.Add(9 * time.Hour)
	status := runFlowHealthLoop(t, a, deps, loops[0])
	if status.State != "healthy" || status.Notices == nil || status.Notices.Sent != 0 || status.Notices.Failed != 1 ||
		!strings.Contains(status.Notices.LastError, "notifier broken for #oncall") {
		t.Fatalf("status = %+v notices %+v", status, status.Notices)
	}
	holding := true
	eng.View(func(s *flow.State) { holding = s.HoldsFlowFindings("default", flow.FlowCheckStageAge) })
	if holding {
		t.Fatal("a finding no notifier delivered is held")
	}

	if _, err := eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if status.State != "healthy" || status.Notices.Sent != 1 || status.Notices.Failed != 1 {
		t.Fatalf("retry = %+v notices %+v", status, status.Notices)
	}
	eng.View(func(s *flow.State) { holding = s.HoldsFlowFindings("default", flow.FlowCheckStageAge) })
	if !holding {
		t.Fatal("a delivered finding is not held")
	}
	now = now.Add(time.Minute)
	if status = runFlowHealthLoop(t, a, deps, loops[0]); status.Notices.Sent != 1 {
		t.Fatalf("a held finding notified again: %+v", status.Notices)
	}
}
