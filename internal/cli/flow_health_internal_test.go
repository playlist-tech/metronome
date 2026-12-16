package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

const stoppedLoopsSecret = "connector-secret-value-0123456789"

func registerLoop(t *testing.T, a *app, deps *flowHealthDeps, loop supervise.Loop, round func(context.Context) error) supervise.LoopStatus {
	t.Helper()
	loop.Every = time.Minute
	loop.Redact = a.healthRedactor([]string{stoppedLoopsSecret})
	loop.Round = round
	deps.health.Unregister(loop.Name)
	deps.health.Register([]supervise.Loop{loop})
	return runFlowHealthLoop(t, a, deps, loop)
}

func healthyRound(context.Context) error { return nil }

func failingRound(message string) func(context.Context) error {
	return func(context.Context) error { return errors.New(message) }
}

func stoppedAfterFailuresRound(failures int, message string) func(context.Context) error {
	return func(ctx context.Context) error {
		reporter := supervise.ReporterFrom(ctx)
		for range failures {
			reporter.Failed(errors.New(message))
		}
		reporter.Stopped(fmt.Errorf("stopped after %d consecutive failed rounds; last: %s", failures, message))
		return nil
	}
}

func stoppedLoopsInput(deps *flowHealthDeps, workstream string) flowHealthInput {
	return flowHealthInput{workstream: workstream, loops: deps.health.Snapshot().Loops, eng: deps.eng, boardURL: "https://board.example.com/", now: time.Now()}
}

func TestStoppedLoopsFiresForAnyStoppedOrFailingLoopOfTheWorkstream(t *testing.T) {
	a, deps := flowHealthHarness(t)
	registerLoop(t, a, deps, supervise.Loop{Name: "intake default", Kind: "intake", Workstream: "default"}, healthyRound)
	registerLoop(t, a, deps, supervise.Loop{Name: "manager default", Kind: "manager", Workstream: "default"}, stoppedAfterFailuresRound(3, "round failed with "+stoppedLoopsSecret))
	registerLoop(t, a, deps, supervise.Loop{Name: "notify default", Kind: "notify", Workstream: "default"}, failingRound("notifier command exited 1"))
	registerLoop(t, a, deps, supervise.Loop{Name: "dispatch default/builder", Kind: "dispatch", Workstream: "default", Target: "builder"}, failingRound("runner crashed"))
	registerLoop(t, a, deps, supervise.Loop{Name: "stored intake default/tracker", Kind: "intake", Workstream: "default", Origin: "stored"}, failingRound("tracker unreachable"))
	registerLoop(t, a, deps, supervise.Loop{Name: "publish default/board", Kind: "publish", Workstream: "default", Target: "board"}, healthyRound)
	registerLoop(t, a, deps, supervise.Loop{Name: "intake other", Kind: "intake", Workstream: "other"}, failingRound("other workstream"))
	registerLoop(t, a, deps, supervise.Loop{Name: "github poll", Kind: "github_poll"}, failingRound("poll failed"))
	deps.health.Disable(supervise.Loop{Name: "publish default/old", Kind: "publish", Workstream: "default", Target: "old"}, "publisher disabled")

	got := map[string]flow.FlowFinding{}
	for _, finding := range stoppedLoops(stoppedLoopsInput(deps, "default")) {
		got[finding.Key] = finding
	}
	want := map[string]string{
		"manager default":               "stopped after 3 failures: stopped after 3 consecutive failed rounds; last: round failed with [redacted]",
		"notify default":                "failing: notifier command exited 1",
		"dispatch default/builder":      "failing: runner crashed",
		"stored intake default/tracker": "failing: tracker unreachable",
		"publish default/old":           "stopped: publisher disabled",
	}
	if len(got) != len(want) {
		t.Fatalf("findings = %+v", got)
	}
	for key, summary := range want {
		finding, ok := got[key]
		if !ok || finding.Summary != summary || finding.Tier != stoppedLoopsTier || len(finding.Evidence) != 1 || finding.Evidence[0] != "https://board.example.com/?workstream=default" {
			t.Fatalf("%s = %+v, want summary %q", key, finding, summary)
		}
		if strings.Contains(finding.Summary, stoppedLoopsSecret) {
			t.Fatalf("%s leaks a secret: %q", key, finding.Summary)
		}
	}
}

func TestStoppedLoopsSummaryIsOneBoundedLine(t *testing.T) {
	long := "first line\n" + strings.Repeat("é", 300)
	summary := stoppedLoopSummary(supervise.LoopStatus{State: "failing", LastError: long})
	if len(summary) > flowFindingSummaryBudget || strings.ContainsAny(summary, "\n\r") || !strings.HasPrefix(summary, "failing: first line; ") || !utf8.ValidString(summary) {
		t.Fatalf("summary = %q (%d bytes)", summary, len(summary))
	}
	if got := stoppedLoopSummary(supervise.LoopStatus{State: "stopped"}); got != "stopped" {
		t.Fatalf("no error = %q", got)
	}
	if got := stoppedLoops(flowHealthInput{workstream: "default", loops: []supervise.LoopStatus{{Name: "intake default", Kind: "intake", Workstream: "default", State: "failing", LastError: "x"}}}); len(got) != 1 || got[0].Evidence != nil {
		t.Fatalf("without a board URL = %+v", got)
	}
}

func stoppedLoopsHarness(t *testing.T, notifier string) (*app, *flowHealthDeps, func() supervise.LoopStatus) {
	t.Helper()
	a, deps := flowHealthHarness(t)
	if _, err := deps.eng.SetWorkstreamNotify(t.Context(), "operator", "", "default", []flow.NotifyTarget{{Notifier: notifier, Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.eng.SetWorkstreamFlowHealth(t.Context(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: flow.PartialFlowHealthCheck{Enabled: new(true)}}); err != nil {
		t.Fatal(err)
	}
	deps.boardURL = "https://board.example.com"
	round := flowHealthRound("default", deps, flowHealthChecks)
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})
	return a, deps, func() supervise.LoopStatus { return runFlowHealthLoop(t, a, deps, loop) }
}

func TestStoppedLoopsNotifiesOnceClearsWhenTheLoopRunsAgainAndNotifiesAfterItFiresAgain(t *testing.T) {
	a, deps, round := stoppedLoopsHarness(t, "chat")
	manager := supervise.Loop{Name: "manager default", Kind: "manager", Workstream: "default"}
	registerLoop(t, a, deps, manager, stoppedAfterFailuresRound(3, "boom"))

	status := round()
	finding := supervise.FlowHealthFinding{Key: "manager default", Summary: "stopped after 3 failures: stopped after 3 consecutive failed rounds; last: boom", Tier: stoppedLoopsTier}
	if status.State != "healthy" || status.Notices == nil || status.Notices.Sent != 1 || len(status.FlowHealth[0].Findings) != 1 || status.FlowHealth[0].Findings[0] != finding {
		t.Fatalf("first round = %+v notices %+v", status, status.Notices)
	}
	seq := deps.eng.LastSeq()
	for range 3 {
		status = round()
		if status.Notices.Sent != 1 || len(status.FlowHealth[0].Findings) != 1 || deps.eng.LastSeq() != seq {
			t.Fatalf("a lasting stop notified again: %+v notices %+v seq %d -> %d", status.FlowHealth, status.Notices, seq, deps.eng.LastSeq())
		}
	}

	registerLoop(t, a, deps, manager, healthyRound)
	status = round()
	if status.Notices.Sent != 1 || len(status.FlowHealth[0].Findings) != 0 || status.FlowHealth[0].Findings == nil {
		t.Fatalf("after the loop ran again = %+v notices %+v", status.FlowHealth, status.Notices)
	}

	registerLoop(t, a, deps, manager, stoppedAfterFailuresRound(3, "boom"))
	status = round()
	if status.Notices.Sent != 2 || len(status.FlowHealth[0].Findings) != 1 {
		t.Fatalf("after firing again = %+v notices %+v", status.FlowHealth, status.Notices)
	}
	status = round()
	if status.Notices.Sent != 2 {
		t.Fatalf("a second round after refiring notified again: %+v", status.Notices)
	}
}

func TestStoppedLoopsDedupesAcrossRoundsByLoopName(t *testing.T) {
	a, deps, round := stoppedLoopsHarness(t, "chat")
	registerLoop(t, a, deps, supervise.Loop{Name: "dispatch default/a", Kind: "dispatch", Workstream: "default"}, failingRound("one"))
	registerLoop(t, a, deps, supervise.Loop{Name: "dispatch default/b", Kind: "dispatch", Workstream: "default"}, failingRound("two"))
	if status := round(); status.Notices.Sent != 2 || len(status.FlowHealth[0].Findings) != 2 {
		t.Fatalf("two loops = %+v notices %+v", status.FlowHealth, status.Notices)
	}
	registerLoop(t, a, deps, supervise.Loop{Name: "dispatch default/a", Kind: "dispatch", Workstream: "default"}, failingRound("one, with a new error"))
	if status := round(); status.Notices.Sent != 2 || len(status.FlowHealth[0].Findings) != 2 {
		t.Fatalf("same loop, new error = %+v notices %+v", status.FlowHealth, status.Notices)
	}
	registerLoop(t, a, deps, supervise.Loop{Name: "dispatch default/c", Kind: "dispatch", Workstream: "default"}, failingRound("three"))
	if status := round(); status.Notices.Sent != 3 || len(status.FlowHealth[0].Findings) != 3 {
		t.Fatalf("third loop = %+v notices %+v", status.FlowHealth, status.Notices)
	}
}

func TestStoppedLoopsFindingNeverBlocksTheRoundOpensNoItemAndNotifierFailuresAreRecorded(t *testing.T) {
	a, deps, round := stoppedLoopsHarness(t, "broken")
	registerLoop(t, a, deps, supervise.Loop{Name: "publish default/board", Kind: "publish", Workstream: "default"}, failingRound("publisher failed with "+stoppedLoopsSecret))

	status := round()
	if status.State != "healthy" || status.Failures != 0 || status.Notices == nil || status.Notices.Sent != 0 || status.Notices.Failed != 1 ||
		!strings.Contains(status.Notices.LastError, "notifier broken for #flow") {
		t.Fatalf("status = %+v notices %+v", status, status.Notices)
	}
	if findings := status.FlowHealth[0].Findings; len(findings) != 1 || findings[0].Summary != "failing: publisher failed with [redacted]" {
		t.Fatalf("findings = %+v", findings)
	}
	var items int
	deps.eng.View(func(s *flow.State) { items = len(s.Items) })
	if items != 0 {
		t.Fatalf("a notify-only finding opened %d items", items)
	}
	if status = round(); status.State != "healthy" || status.Notices.Failed != 1 {
		t.Fatalf("second round = %+v notices %+v", status, status.Notices)
	}
}

func TestStoppedLoopsOffByDefaultFiresNothing(t *testing.T) {
	a, deps := flowHealthHarness(t)
	registerLoop(t, a, deps, supervise.Loop{Name: "manager default", Kind: "manager", Workstream: "default"}, failingRound("boom"))
	round := flowHealthRound("default", deps, flowHealthChecks)
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})
	seq := deps.eng.LastSeq()
	status := runFlowHealthLoop(t, a, deps, loop)
	if status.Summary != "0 of 3 checks on, 0 findings" || status.FlowHealth[0].Enabled || len(status.FlowHealth[0].Findings) != 0 || deps.eng.LastSeq() != seq {
		t.Fatalf("status = %+v", status)
	}
}
