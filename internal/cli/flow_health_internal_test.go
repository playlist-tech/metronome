package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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

func flowHealthHarness(t *testing.T, clock func() time.Time) (*app, *flowHealthDeps) {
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
	eng, err := flow.NewEngine(t.Context(), engineConfig, store.NewMemory(), clock)
	if err != nil {
		t.Fatal(err)
	}
	if clock == nil {
		clock = time.Now
	}
	a := &app{out: io.Discard, errOut: io.Discard, now: clock, client: &api.Client{}}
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
	a, deps := flowHealthHarness(t, nil)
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
	if _, err := deps.eng.SetWorkstreamFlowHealth(t.Context(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: all, StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: all}, DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: all}, NoRunner: all, SubmittedNoPR: flow.PartialSubmittedNoPRCheck{PartialFlowHealthCheck: all}}); err != nil {
		t.Fatal(err)
	}
	seq := deps.eng.LastSeq()
	deps.health.Register(loops)
	status := runFlowHealthLoop(t, a, deps, loops[0])
	if status.State != "healthy" || status.Summary != "5 of 5 checks on, 0 findings" || len(status.FlowHealth) != 5 || deps.eng.LastSeq() != seq {
		t.Fatalf("status = %+v", status)
	}
	for index, name := range flow.FlowHealthChecks {
		if check := status.FlowHealth[index]; check.Name != name || !check.Enabled || !check.OpenItem || len(check.Findings) != 0 {
			t.Fatalf("check %d = %+v", index, check)
		}
	}
}

func TestFlowHealthRoundNotifiesAfterRecordingAndCountsFailedNotifiers(t *testing.T) {
	a, deps := flowHealthHarness(t, nil)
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
	for _, value := range []string{"stage_age=on", "drop_streak=off", "no_runner=on"} {
		if err := setFlowHealthFlag(&settings, value, enabled); err != nil {
			t.Fatal(err)
		}
	}
	if settings.StageAge.Enabled == nil || !*settings.StageAge.Enabled || settings.DropStreak.Enabled == nil || *settings.DropStreak.Enabled || settings.StoppedLoops.Enabled != nil ||
		settings.NoRunner.Enabled == nil || !*settings.NoRunner.Enabled {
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
	if status.State != "healthy" || status.Summary != "1 of 5 checks on, 1 findings" || stageAge.Name != flow.FlowCheckStageAge || len(stageAge.Findings) != 1 ||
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

func TestFlowHealthStageAgeNoticeThatEveryNotifierFailsBacksOffWithoutWritingAndIsDeliveredOnceWhenANotifierWorks(t *testing.T) {
	a, deps := flowHealthHarness(t, nil)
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
	notified := func() (n int) {
		for _, e := range eng.EventsAfter(0, 10000) {
			if e.Type == flow.EvWatchNotified {
				n++
			}
		}
		return n
	}
	holds := func() (holding bool) {
		eng.View(func(s *flow.State) { holding = s.HoldsFlowFindings("default", flow.FlowCheckStageAge) })
		return holding
	}
	outage := func(status supervise.LoopStatus) bool {
		return len(status.Gaps) == 1 && status.Gaps[0].Kind == flowHealthRetryGap && status.Gaps[0].Target == "stage_age.I1" &&
			strings.Contains(status.Gaps[0].Reason, "notifier broken for #oncall") && strings.HasSuffix(status.Summary, ", 1 undelivered notices waiting to retry")
	}

	now = now.Add(9 * time.Hour)
	start := now
	status := runFlowHealthLoop(t, a, deps, loops[0])
	if status.State != "healthy" || status.Notices == nil || status.Notices.Sent != 0 || status.Notices.Failed != 1 ||
		!strings.Contains(status.Notices.LastError, "notifier broken for #oncall") || !outage(status) || holds() || notified() != 1 {
		t.Fatalf("first attempt = %+v notices %+v", status, status.Notices)
	}
	for _, retry := range []struct {
		after  time.Duration
		failed int
	}{{2 * time.Minute, 2}, {6 * time.Minute, 3}, {14 * time.Minute, 4}} {
		for now.Before(start.Add(retry.after - time.Minute)) {
			now = now.Add(time.Minute)
			seq := eng.LastSeq()
			status = runFlowHealthLoop(t, a, deps, loops[0])
			if status.State != "healthy" || eng.LastSeq() != seq || status.Notices.Failed != retry.failed-1 || !outage(status) {
				t.Fatalf("backing off at %s = %+v notices %+v, seq %d -> %d", now.Sub(start), status, status.Notices, seq, eng.LastSeq())
			}
		}
		now = start.Add(retry.after)
		status = runFlowHealthLoop(t, a, deps, loops[0])
		if status.Notices.Failed != retry.failed || !outage(status) || holds() || notified() != retry.failed {
			t.Fatalf("retry at %s = %+v notices %+v, %d watch_notified", retry.after, status, status.Notices, notified())
		}
	}

	if _, err := eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Minute)
	seq := eng.LastSeq()
	if status = runFlowHealthLoop(t, a, deps, loops[0]); eng.LastSeq() != seq || status.Notices.Sent != 0 || !outage(status) {
		t.Fatalf("a working notifier was tried before the back-off ended: %+v notices %+v", status, status.Notices)
	}
	now = now.Add(time.Minute)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if status.Notices.Sent != 1 || status.Notices.Failed != 4 || len(status.Gaps) != 0 || status.Summary != "1 of 5 checks on, 1 findings" || !holds() || notified() != 5 {
		t.Fatalf("retry with a working notifier = %+v notices %+v, %d watch_notified", status, status.Notices, notified())
	}
	for range 3 {
		now = now.Add(time.Hour)
		seq := eng.LastSeq()
		if status = runFlowHealthLoop(t, a, deps, loops[0]); status.Notices.Sent != 1 || eng.LastSeq() != seq {
			t.Fatalf("a delivered finding notified again: %+v", status.Notices)
		}
	}
}

func TestFlowHealthNoticeBackOffGrowsToItsMaximum(t *testing.T) {
	retries := noticeRetries{}
	now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	var waits []time.Duration
	for range 8 {
		retries.failed(flow.FlowCheckStageAge, "stage_age.I1", now, "notifier broken", now)
		waits = append(waits, retries["stage_age.I1"].wait)
		now = retries["stage_age.I1"].at
	}
	want := []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour, time.Hour}
	if !slices.Equal(waits, want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	finding := flow.FlowFinding{Check: flow.FlowCheckStageAge, Key: "I1", Since: now}
	if due := retries.due(flow.FlowCheckStageAge, []flow.FlowFinding{finding}, now); len(due) != 1 || len(retries) != 0 {
		t.Fatalf("a new episode kept its back-off: due %v retries %v", due, retries)
	}
}

func TestFlowHealthRestartForgetsTheBackOffAndNotifiesAnUnheldFindingAgain(t *testing.T) {
	a, deps := flowHealthHarness(t, nil)
	now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	engineConfig := flow.DefaultConfig()
	engineConfig.Operators, engineConfig.Loops = []string{"operator"}, deps.registry
	mem := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), engineConfig, mem, clock)
	if err != nil {
		t.Fatal(err)
	}
	a.now, deps.eng = clock, eng
	ctx := t.Context()
	if _, err := eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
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
	now = now.Add(9 * time.Hour)
	if _, err := eng.RecordHeldFlowFindings(ctx, "default", flow.FlowCheckStageAge, stageAgeFindings(flowHealthInput{workstream: "default", eng: eng, now: now}), nil); err != nil {
		t.Fatal(err)
	}

	restarted, err := flow.NewEngine(t.Context(), engineConfig, mem, clock)
	if err != nil {
		t.Fatal(err)
	}
	deps.eng = restarted
	a.flowHealth = deps
	loops := a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	deps.health.Register(loops)
	now = now.Add(time.Minute)
	status := runFlowHealthLoop(t, a, deps, loops[0])
	holding := false
	restarted.View(func(s *flow.State) { holding = s.HoldsFlowFindings("default", flow.FlowCheckStageAge) })
	if status.Notices == nil || status.Notices.Sent != 1 || !holding {
		t.Fatalf("after a restart between recording and delivery = %+v notices %+v held %v", status, status.Notices, holding)
	}
	seq := restarted.LastSeq()
	now = now.Add(time.Minute)
	if status = runFlowHealthLoop(t, a, deps, loops[0]); status.Notices.Sent != 1 || restarted.LastSeq() != seq {
		t.Fatalf("a delivered finding notified again: %+v", status.Notices)
	}
}

// droppedSliceFixture builds a workstream whose only slice has dropped three runs in a row, with drop_streak on
// and the given notify targets, and returns the loop that runs the flow-health round.
func droppedSliceFixture(t *testing.T, targets []flow.NotifyTarget, clock func() time.Time) (*app, *flowHealthDeps, supervise.Loop) {
	t.Helper()
	a, deps := flowHealthHarness(t, clock)
	ctx := t.Context()
	eng := deps.eng
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(eng.SetWorkstreamNotify(ctx, "operator", "", "default", targets))
	must(eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}}}))
	must(eng.SyncBacklog(ctx, "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item", Owner: "pat", PredictedTier: new(2)}}))
	must(eng.StartPlan(ctx, "test", "", "", "I1"))
	must(eng.ProposePlan(ctx, "test", "", "I1", []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	must(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	for range 3 {
		claimed, err := eng.Claim(ctx, "runner", "", "runner", "", "")
		claim, ok := flow.ClaimFrom(claimed)
		if err != nil || !ok {
			t.Fatal(claimed, err)
		}
		must(eng.ReleaseRun(ctx, "runner", "", claim.RunID))
	}
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	round := flowHealthRound("default", deps, flowHealthChecks)
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})
	return a, deps, loop
}

func TestFlowHealthRoundRunsTheDropStreakCheckAndRecordsNotifierFailures(t *testing.T) {
	targets := []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}, {Notifier: "broken", Destination: "#oncall"}}
	a, deps, loop := droppedSliceFixture(t, targets, nil)
	eng := deps.eng
	status := runFlowHealthLoop(t, a, deps, loop)
	if status.State != "healthy" || status.Summary != "1 of 5 checks on, 1 findings" || status.Notices == nil || status.Notices.Sent != 1 || status.Notices.Failed != 1 ||
		!strings.Contains(status.Notices.LastError, "notifier broken for #oncall") {
		t.Fatalf("status = %+v notices %+v", status, status.Notices)
	}
	check := status.FlowHealth[2]
	if check.Name != flow.FlowCheckDropStreak || len(check.Findings) != 1 || check.Findings[0].Key != "I1.1" ||
		!strings.HasPrefix(check.Findings[0].Summary, "slice I1.1: runs dropped 3 times in a row, no report since ") {
		t.Fatalf("drop_streak = %+v", check)
	}
	seq := eng.LastSeq()
	status = runFlowHealthLoop(t, a, deps, loop)
	if status.State != "healthy" || eng.LastSeq() != seq || status.Notices.Sent != 1 || len(status.FlowHealth[2].Findings) != 1 {
		t.Fatalf("second round = %+v notices %+v", status, status.Notices)
	}
	var items int
	eng.View(func(s *flow.State) { items = len(s.Items) })
	if items != 1 {
		t.Fatalf("a notify-only drop streak opened %d items", items-1)
	}
}

func TestFlowHealthRoundRetriesAnUndeliveredDropStreakOncePerWindow(t *testing.T) {
	now := time.Now()
	a, deps, loop := droppedSliceFixture(t, []flow.NotifyTarget{{Notifier: "broken", Destination: "#oncall"}}, func() time.Time { return now })
	eng := deps.eng
	count := func() (notices int) {
		for _, e := range eng.EventsAfter(0, 10000) {
			if e.Type == flow.EvWatchNotified {
				notices++
			}
		}
		return notices
	}
	status := runFlowHealthLoop(t, a, deps, loop)
	if status.State != "healthy" || status.Notices == nil || status.Notices.Sent != 0 || status.Notices.Failed != 1 || count() != 1 {
		t.Fatalf("first round with a failing notifier = %+v notices %+v, %d watch_notified", status, status.Notices, count())
	}
	for round := 2; round <= 30; round++ {
		now = now.Add(time.Minute)
		seq := eng.LastSeq()
		status = runFlowHealthLoop(t, a, deps, loop)
		if status.State != "healthy" || status.Notices.Failed != 1 || eng.LastSeq() != seq {
			t.Fatalf("round %d with a failing notifier = %+v notices %+v seq %d -> %d", round, status, status.Notices, seq, eng.LastSeq())
		}
	}
	if count() != 1 || len(status.FlowHealth[2].Findings) != 1 {
		t.Fatalf("a failing notifier produced %d watch_notified; findings %+v", count(), status.FlowHealth[2])
	}
	if _, err := eng.SetWorkstreamNotify(t.Context(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(flow.DefaultWatchWindow)
	status = runFlowHealthLoop(t, a, deps, loop)
	if status.Notices == nil || status.Notices.Sent != 1 || count() != 2 {
		t.Fatalf("round after the window with a working notifier = %+v notices %+v, %d watch_notified", status, status.Notices, count())
	}
	now = now.Add(flow.DefaultWatchWindow + time.Hour)
	seq := eng.LastSeq()
	status = runFlowHealthLoop(t, a, deps, loop)
	if status.State != "healthy" || eng.LastSeq() != seq || status.Notices.Sent != 1 {
		t.Fatalf("a delivered streak notified again = %+v notices %+v", status, status.Notices)
	}
}

func TestFlowHealthNotificationLinksTheItemItIsAbout(t *testing.T) {
	target := flow.NotifyTarget{Notifier: "chat", Destination: "#flow"}
	notice := flow.WatchNotice{Workstream: "default", Source: flow.FlowHealthSource, Component: "default", Title: "slice I1.1: runs dropped 3 times in a row", Tier: 2, Trigger: flow.NotifyNewCluster, AboutItem: "I1"}
	if n := newWatchNotification("https://board.example.com/", notice, target); n.OpenedItem || n.ItemID != "" || n.Link != "https://board.example.com/items/I1" {
		t.Fatalf("notification = %+v", n)
	}
	notice.ItemID = "I9"
	if n := newWatchNotification("https://board.example.com", notice, target); n.Link != "https://board.example.com/items/I9" {
		t.Fatalf("opened item link = %+v", n)
	}
	notice.Subject = "I1"
	if n := newWatchNotification("https://board.example.com", notice, target); n.Link != "https://board.example.com/items/I1" {
		t.Fatalf("stage-age link = %+v", n)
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
	a, deps := flowHealthHarness(t, nil)
	registerLoop(t, a, deps, supervise.Loop{Name: "intake default", Kind: "intake", Workstream: "default"}, healthyRound)
	registerLoop(t, a, deps, supervise.Loop{Name: "manager default", Kind: "manager", Workstream: "default"}, stoppedAfterFailuresRound(3, "round failed with "+stoppedLoopsSecret))
	registerLoop(t, a, deps, supervise.Loop{Name: "notify default", Kind: "notify", Workstream: "default"}, failingRound("notifier command exited 1"))
	registerLoop(t, a, deps, supervise.Loop{Name: "dispatch default/builder", Kind: "dispatch", Workstream: "default", Target: "builder"}, failingRound("runner crashed"))
	registerLoop(t, a, deps, supervise.Loop{Name: "stored intake default/tracker", Kind: "intake", Workstream: "default", Origin: "stored"}, failingRound("tracker unreachable"))
	registerLoop(t, a, deps, supervise.Loop{Name: "publish default/board", Kind: "publish", Workstream: "default", Target: "board"}, healthyRound)
	registerLoop(t, a, deps, supervise.Loop{Name: api.StoredAdvisorLoopName("default", "advice"), Kind: "advise", Workstream: "default", Target: "advice", Origin: "stored"}, stoppedAfterFailuresRound(2, "advisor command failed"))
	registerLoop(t, a, deps, supervise.Loop{Name: api.StoredRouteLoopName("default", "owners"), Kind: "route", Workstream: "default", Target: "owners", Origin: "stored"}, stoppedAfterFailuresRound(2, "router command failed"))
	registerLoop(t, a, deps, supervise.Loop{Name: "intake other", Kind: "intake", Workstream: "other"}, failingRound("other workstream"))
	registerLoop(t, a, deps, supervise.Loop{Name: "github poll", Kind: "github_poll"}, failingRound("poll failed"))
	deps.health.Disable(supervise.Loop{Name: "publish default/old", Kind: "publish", Workstream: "default", Target: "old"}, "publisher disabled")

	got := map[string]flow.FlowFinding{}
	for _, finding := range stoppedLoops(stoppedLoopsInput(deps, "default")) {
		got[finding.Key] = finding
	}
	want := map[string]string{
		"manager default":                            "stopped after 3 failures: stopped after 3 consecutive failed rounds; last: round failed with [redacted]",
		"notify default":                             "failing: notifier command exited 1",
		"dispatch default/builder":                   "failing: runner crashed",
		"stored intake default/tracker":              "failing: tracker unreachable",
		"publish default/old":                        "stopped: publisher disabled",
		"stored advisor default/advice":              "stopped after 2 failures: stopped after 2 consecutive failed rounds; last: advisor command failed",
		api.StoredRouteLoopName("default", "owners"): "stopped after 2 failures: stopped after 2 consecutive failed rounds; last: router command failed",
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
	a, deps := flowHealthHarness(t, nil)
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

func TestFlowHealthHeldCheckThatFailsToRecordDoesNotSilenceTheOtherChecks(t *testing.T) {
	a, deps, _ := stoppedLoopsHarness(t, "chat")
	if _, err := deps.eng.SetWorkstreamFlowHealth(t.Context(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}}}); err != nil {
		t.Fatal(err)
	}
	registerLoop(t, a, deps, supervise.Loop{Name: "manager default", Kind: "manager", Workstream: "default"}, stoppedAfterFailuresRound(3, "boom"))
	unrecordable := func(flowHealthInput) []flow.FlowFinding {
		return []flow.FlowFinding{{Key: " ", Summary: "bad", Tier: 1}}
	}
	round := flowHealthRound("default", deps, []flowHealthCheck{
		{name: flow.FlowCheckStoppedLoops, fire: stoppedLoops},
		{name: flow.FlowCheckStageAge, fire: unrecordable, clears: true},
	})
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Unregister(loop.Name)
	deps.health.Register([]supervise.Loop{loop})
	status := runFlowHealthLoop(t, a, deps, loop)
	if status.State == "healthy" || !strings.Contains(status.LastError, "flow-health check stage_age") || status.Notices == nil || status.Notices.Sent != 1 {
		t.Fatalf("status = %+v notices %+v", status, status.Notices)
	}
}

func TestStoppedLoopsOffByDefaultFiresNothing(t *testing.T) {
	a, deps := flowHealthHarness(t, nil)
	registerLoop(t, a, deps, supervise.Loop{Name: "manager default", Kind: "manager", Workstream: "default"}, failingRound("boom"))
	round := flowHealthRound("default", deps, flowHealthChecks)
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})
	seq := deps.eng.LastSeq()
	status := runFlowHealthLoop(t, a, deps, loop)
	if status.Summary != "0 of 5 checks on, 0 findings" || status.FlowHealth[0].Enabled || len(status.FlowHealth[0].Findings) != 0 || deps.eng.LastSeq() != seq {
		t.Fatalf("status = %+v", status)
	}
}

func TestFlowHealthRoundCapsTheBatchAndKeepsOtherChecksFindingsOverAFullDropStreak(t *testing.T) {
	a, deps := flowHealthHarness(t, nil)
	ctx := t.Context()
	if _, err := deps.eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	on := flow.PartialFlowHealthCheck{Enabled: new(true)}
	if _, err := deps.eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: on, DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: on}}); err != nil {
		t.Fatal(err)
	}
	streaks := flow.MaxFlowFindingsPerBatch + 20
	checks := []flowHealthCheck{
		{name: flow.FlowCheckDropStreak, fire: func(flowHealthInput) []flow.FlowFinding {
			findings := make([]flow.FlowFinding, streaks)
			for i := range findings {
				findings[i] = flow.FlowFinding{Key: fmt.Sprintf("I%d", i+1), Summary: fmt.Sprintf("item I%d: runs dropped 3 times in a row", i+1), Tier: 2}
			}
			return findings
		}},
		{name: flow.FlowCheckStoppedLoops, fire: func(flowHealthInput) []flow.FlowFinding {
			return []flow.FlowFinding{{Key: "manager default", Summary: "stopped after 3 failures: boom", Tier: 2}}
		}},
	}
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	round := flowHealthRound("default", deps, checks)
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})
	status := runFlowHealthLoop(t, a, deps, loop)
	want := fmt.Sprintf("2 of 2 checks on, %d findings, 21 held back by the %d-per-round cap", streaks+1, flow.MaxFlowFindingsPerBatch)
	if status.State != "healthy" || status.Failures != 0 || status.Summary != want || status.Notices == nil || status.Notices.Sent != flow.MaxFlowFindingsPerBatch {
		t.Fatalf("status = %+v notices %+v", status, status.Notices)
	}
	if len(status.FlowHealth[0].Findings) != streaks || len(status.FlowHealth[1].Findings) != 1 {
		t.Fatalf("loop health findings = %d drop_streak, %d stopped_loops", len(status.FlowHealth[0].Findings), len(status.FlowHealth[1].Findings))
	}
	notified := map[string]bool{}
	for _, e := range deps.eng.EventsAfter(0, 10000) {
		if e.Type == flow.EvWatchNotified {
			var notice flow.WatchNotice
			if err := json.Unmarshal(e.Data, &notice); err != nil {
				t.Fatal(err)
			}
			notified[notice.Key] = true
		}
	}
	if len(notified) != flow.MaxFlowFindingsPerBatch || !notified[flow.FlowCheckStoppedLoops+".manager default"] || !notified[flow.FlowCheckDropStreak+".I1"] || notified[flow.FlowCheckDropStreak+fmt.Sprintf(".I%d", streaks)] {
		t.Fatalf("notified %d keys, stopped loop %v", len(notified), notified[flow.FlowCheckStoppedLoops+".manager default"])
	}
}

func flowHealthNotices(t *testing.T, eng *flow.Engine, after int64) []flow.WatchNotice {
	t.Helper()
	var out []flow.WatchNotice
	for _, e := range eng.EventsAfter(after, 10000) {
		if e.Type == flow.EvWatchNotified {
			var notice flow.WatchNotice
			if err := json.Unmarshal(e.Data, &notice); err != nil {
				t.Fatal(err)
			}
			out = append(out, notice)
		}
	}
	return out
}

func TestFlowHealthRoundGivesUndeliveredStreaksTheCapAheadOfDeliveredOnes(t *testing.T) {
	a, deps := flowHealthHarness(t, nil)
	ctx := t.Context()
	if _, err := deps.eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}}}); err != nil {
		t.Fatal(err)
	}
	streaks := flow.MaxFlowFindingsPerBatch + 20
	checks := []flowHealthCheck{{name: flow.FlowCheckDropStreak, fire: func(flowHealthInput) []flow.FlowFinding {
		findings := make([]flow.FlowFinding, streaks)
		for i := range findings {
			findings[i] = flow.FlowFinding{Key: fmt.Sprintf("I%d", i+1), Summary: fmt.Sprintf("item I%d: runs dropped 3 times in a row", i+1), Tier: 2, Occurrence: fmt.Sprintf("R%d", i+1)}
		}
		return findings
	}}}
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	round := flowHealthRound("default", deps, checks)
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})
	want := fmt.Sprintf("1 of 1 checks on, %d findings, 20 held back by the %d-per-round cap", streaks, flow.MaxFlowFindingsPerBatch)

	seq := deps.eng.LastSeq()
	status := runFlowHealthLoop(t, a, deps, loop)
	first := flowHealthNotices(t, deps.eng, seq)
	if status.Summary != want || len(status.FlowHealth[0].Findings) != streaks || len(first) != flow.MaxFlowFindingsPerBatch {
		t.Fatalf("first round = %q, %d listed, %d notified", status.Summary, len(status.FlowHealth[0].Findings), len(first))
	}
	seq = deps.eng.LastSeq()
	status = runFlowHealthLoop(t, a, deps, loop)
	second := flowHealthNotices(t, deps.eng, seq)
	keys := map[string]bool{}
	for _, notice := range second {
		keys[notice.Key] = true
	}
	if status.Summary != want || len(status.FlowHealth[0].Findings) != streaks || len(second) != 20 ||
		!keys[flow.FlowCheckDropStreak+fmt.Sprintf(".I%d", flow.MaxFlowFindingsPerBatch+1)] || !keys[flow.FlowCheckDropStreak+fmt.Sprintf(".I%d", streaks)] {
		t.Fatalf("second round = %q, %d listed, notified %v", status.Summary, len(status.FlowHealth[0].Findings), keys)
	}
	seq = deps.eng.LastSeq()
	if status = runFlowHealthLoop(t, a, deps, loop); deps.eng.LastSeq() != seq || status.Summary != want {
		t.Fatalf("third round = %q, seq %d -> %d", status.Summary, seq, deps.eng.LastSeq())
	}
}

func TestFlowHealthRoundHoldsBackARefiredUndeliveredStreakWithinTheWindow(t *testing.T) {
	now := time.Now()
	a, deps := flowHealthHarness(t, func() time.Time { return now })
	ctx := t.Context()
	if _, err := deps.eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "broken", Destination: "#oncall"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}}}); err != nil {
		t.Fatal(err)
	}
	occurrence := "R1"
	checks := []flowHealthCheck{{name: flow.FlowCheckDropStreak, fire: func(flowHealthInput) []flow.FlowFinding {
		if occurrence == "" {
			return nil
		}
		return []flow.FlowFinding{{Key: "I1.1", Summary: "slice I1.1: runs dropped 3 times in a row", Tier: 2, ItemID: "I1", Occurrence: occurrence}}
	}}}
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	round := flowHealthRound("default", deps, checks)
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})

	if status := runFlowHealthLoop(t, a, deps, loop); status.Notices == nil || status.Notices.Failed != 1 || len(flowHealthNotices(t, deps.eng, 0)) != 1 {
		t.Fatalf("first round = %+v notices %+v", status, status.Notices)
	}
	now, occurrence = now.Add(time.Minute), ""
	runFlowHealthLoop(t, a, deps, loop)
	// The streak cleared, so the round sends its refire with Renotify set.
	occurrence = "R5"
	for range 30 {
		now = now.Add(time.Minute)
		seq := deps.eng.LastSeq()
		runFlowHealthLoop(t, a, deps, loop)
		if deps.eng.LastSeq() != seq {
			t.Fatalf("a refired streak notified within an undelivered notice's window: %+v", flowHealthNotices(t, deps.eng, seq))
		}
	}
	now = now.Add(flow.DefaultWatchWindow)
	runFlowHealthLoop(t, a, deps, loop)
	if all := flowHealthNotices(t, deps.eng, 0); len(all) != 2 || all[1].Occurrence != "R5" {
		t.Fatalf("after the window = %+v", all)
	}
}

func TestFlowHealthStageAgeRoundCountsFindingsTheCapHeldBackAndReachesThemOnceTheOlderOnesWriteNothing(t *testing.T) {
	now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	a, deps := flowHealthHarness(t, func() time.Time { return now })
	ctx := t.Context()
	if _, err := deps.eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(true)}, Thresholds: flow.PartialStageAgeThresholds{Backlog: new("1h")},
	}}); err != nil {
		t.Fatal(err)
	}
	stuck := flow.MaxFlowFindingsPerBatch + 1
	if _, err := deps.eng.SetWorkstreamLimits(ctx, "operator", "", "default", flow.PartialLimits{Ready: new(2 * stuck)}); err != nil {
		t.Fatal(err)
	}
	items := make([]flow.BacklogItem, stuck)
	for i := range items {
		items[i] = flow.BacklogItem{Ref: fmt.Sprintf("acme/app#%d", i+1), Title: "Export", Owner: "pat"}
	}
	if _, err := deps.eng.SyncBacklog(ctx, "test", "", "", items); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.eng.SetWorkstreamLimits(ctx, "operator", "", "default", flow.PartialLimits{Ready: new(1)}); err != nil {
		t.Fatal(err)
	}
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute}
	round := flowHealthRound("default", deps, flowHealthChecks)
	loop.Round = func(ctx context.Context) error { return round(ctx, a) }
	deps.health.Register([]supervise.Loop{loop})

	now = now.Add(2 * time.Hour)
	seq := deps.eng.LastSeq()
	status := runFlowHealthLoop(t, a, deps, loop)
	want := fmt.Sprintf("1 of 5 checks on, %d findings, 1 held back by the %d-per-round cap", stuck, flow.MaxFlowFindingsPerBatch)
	if first := flowHealthNotices(t, deps.eng, seq); status.Summary != want || len(first) != flow.MaxFlowFindingsPerBatch {
		t.Fatalf("first round = %q, %d notified", status.Summary, len(first))
	}

	now = now.Add(time.Minute)
	seq = deps.eng.LastSeq()
	status = runFlowHealthLoop(t, a, deps, loop)
	second := flowHealthNotices(t, deps.eng, seq)
	if want := fmt.Sprintf("1 of 5 checks on, %d findings", stuck); status.Summary != want || len(second) != 1 {
		t.Fatalf("second round = %q, notified %+v", status.Summary, second)
	}
	now = now.Add(time.Minute)
	seq = deps.eng.LastSeq()
	if status = runFlowHealthLoop(t, a, deps, loop); len(flowHealthNotices(t, deps.eng, seq)) != 0 || strings.Contains(status.Summary, "held back") {
		t.Fatalf("third round = %q", status.Summary)
	}
}

func TestFlowHealthNoRunnerRoundNotifiesOnceOpensNoItemAndClearsWhenAnInstanceFileDispatcherCanClaim(t *testing.T) {
	sink := filepath.Join(t.TempDir(), "notice.json")
	cfg, err := instance.ParseWith([]byte(`{"version":1,"actor":"example","commands":[` +
		`{"name":"chat","kind":"notify","command":["sh","-c","cat > ` + sink + `"]}]}`))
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
	assignedOnly := instance.Config{Workstreams: []instance.Workstream{{Name: "default", Dispatch: []instance.Dispatcher{{Name: "hosted", Runner: "platform", Stage: "execute", Assigned: true}}}}}
	deps := &flowHealthDeps{eng: eng, health: supervise.NewHealth(nil, nil), registry: registry, boardURL: "https://board.example.com", dispatchers: fileDispatcherSpecs(assignedOnly)}
	ctx := t.Context()
	if _, err := eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{NoRunner: flow.PartialFlowHealthCheck{Enabled: new(true)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SyncBacklog(ctx, "test", "", "", []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.StartPlan(ctx, "test", "", "", "I1"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ProposePlan(ctx, "test", "", "I1", []flow.SliceSpec{{Title: "one", Repo: "acme/app", Approvers: []string{"rev"}}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ApprovePlan(ctx, "pat", "", "I1", nil); err != nil {
		t.Fatal(err)
	}
	a.flowHealth = deps
	loops := a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	deps.health.Register(loops)

	status := runFlowHealthLoop(t, a, deps, loops[0])
	check := status.FlowHealth[3]
	summary := "acme/app#7 slice 1 parked and unassigned, and every Execute dispatcher takes assigned work only"
	if status.State != "healthy" || status.Summary != "1 of 5 checks on, 1 findings" || check.Name != flow.FlowCheckNoRunner || len(check.Findings) != 1 ||
		check.Findings[0].Key != "I1.1" || check.Findings[0].Summary != summary || check.Findings[0].Tier != 1 {
		t.Fatalf("status = %+v", status)
	}
	if status.Notices == nil || status.Notices.Sent != 1 {
		t.Fatalf("notices = %+v", status.Notices)
	}
	var sent watchNotification
	if data, err := os.ReadFile(sink); err != nil || json.Unmarshal(data, &sent) != nil {
		t.Fatal(string(data), err)
	}
	if sent.Watcher != flow.FlowHealthSource || sent.Component != "default" || sent.OpenedItem || sent.Link != "https://board.example.com/?workstream=default" ||
		sent.Text != "default: "+summary+" (tier 1). Flow health opened no Backlog item. https://board.example.com/?workstream=default" {
		t.Fatalf("notification = %+v", sent)
	}

	now = now.Add(time.Hour)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if len(status.FlowHealth[3].Findings) != 1 || status.Notices.Sent != 1 {
		t.Fatalf("a held finding notified again: %+v %+v", status.FlowHealth[3], status.Notices)
	}
	var items int
	eng.View(func(s *flow.State) { items = len(s.Items) })
	if items != 1 {
		t.Fatalf("a notify-only no_runner finding opened %d items", items-1)
	}

	assignedOnly.Workstreams[0].Dispatch[0].Assigned = false
	deps.dispatchers = fileDispatcherSpecs(assignedOnly)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if len(status.FlowHealth[3].Findings) != 0 || status.State != "healthy" {
		t.Fatalf("after an instance-file dispatcher can claim = %+v", status)
	}
	held := true
	eng.View(func(s *flow.State) { held = s.HoldsFlowFindings("default", flow.FlowCheckNoRunner) })
	if held {
		t.Fatal("the cleared finding is still held")
	}
}

func TestFlowHealthSubmittedNoPRRoundNotifiesOnceAndClearsWhenThePRIsRecorded(t *testing.T) {
	sink := filepath.Join(t.TempDir(), "notice.json")
	cfg, err := instance.ParseWith([]byte(`{"version":1,"actor":"example","commands":[` +
		`{"name":"chat","kind":"notify","command":["sh","-c","cat > ` + sink + `"]}]}`))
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
	if _, err := eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}, Threshold: new("4h"),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SyncBacklog(ctx, "test", "", "", []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.StartPlan(ctx, "test", "", "", "I1"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ProposePlan(ctx, "test", "", "I1", []flow.SliceSpec{{Title: "one", Repo: "acme/app", Approvers: []string{"rev"}}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ApprovePlan(ctx, "pat", "", "I1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Claim(ctx, "runner", "", "runner", "", ""); err != nil {
		t.Fatal(err)
	}
	var runID string
	eng.View(func(s *flow.State) { runID = s.Slices["I1.1"].RunID })
	if _, err := eng.Submit(ctx, "runner", "", runID, "metronome/I1.1"); err != nil {
		t.Fatal(err)
	}
	a.flowHealth = deps
	loops := a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	deps.health.Register(loops)

	now = now.Add(3 * time.Hour)
	status := runFlowHealthLoop(t, a, deps, loops[0])
	if check := status.FlowHealth[4]; check.Name != flow.FlowCheckSubmittedNoPR || !check.Enabled || len(check.Findings) != 0 {
		t.Fatalf("before the threshold = %+v", check)
	}

	now = now.Add(3 * time.Hour)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	check := status.FlowHealth[4]
	summary := "acme/app#7 slice 1 submitted 6h ago with no PR, threshold 4h"
	if status.State != "healthy" || status.Summary != "1 of 5 checks on, 1 findings" || len(check.Findings) != 1 ||
		check.Findings[0].Key != "I1.1" || check.Findings[0].Summary != summary || check.Findings[0].Tier != 1 {
		t.Fatalf("status = %+v", status)
	}
	if status.Notices == nil || status.Notices.Sent != 1 {
		t.Fatalf("notices = %+v", status.Notices)
	}
	var sent watchNotification
	if data, err := os.ReadFile(sink); err != nil || json.Unmarshal(data, &sent) != nil {
		t.Fatal(string(data), err)
	}
	if sent.Watcher != flow.FlowHealthSource || sent.Component != "default" || sent.OpenedItem || sent.Link != "https://board.example.com/?workstream=default" || !strings.Contains(sent.Text, summary+" (tier 1)") {
		t.Fatalf("notification = %+v", sent)
	}

	now = now.Add(time.Minute)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if len(status.FlowHealth[4].Findings) != 1 || status.Notices.Sent != 1 {
		t.Fatalf("a held finding notified again: %+v %+v", status.FlowHealth[4], status.Notices)
	}
	var items int
	eng.View(func(s *flow.State) { items = len(s.Items) })
	if items != 1 {
		t.Fatalf("a notify-only submitted_no_pr finding opened %d items", items-1)
	}

	if _, err := eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 7, "sha-1"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	status = runFlowHealthLoop(t, a, deps, loops[0])
	if len(status.FlowHealth[4].Findings) != 0 || status.State != "healthy" {
		t.Fatalf("after the PR is recorded = %+v", status)
	}
	held := true
	eng.View(func(s *flow.State) { held = s.HoldsFlowFindings("default", flow.FlowCheckSubmittedNoPR) })
	if held {
		t.Fatal("the cleared finding is still held")
	}
}

func TestFlowHealthRoundSkipsAnIntentionalWaitUntilItsRevisitDate(t *testing.T) {
	sink := filepath.Join(t.TempDir(), "notice.json")
	cfg, err := instance.ParseWith([]byte(`{"version":1,"actor":"example","commands":[` +
		`{"name":"chat","kind":"notify","command":["sh","-c","cat > ` + sink + `"]}]}`))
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
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(eng.SetWorkstreamNotify(ctx, "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	must(eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{
		NoRunner:      flow.PartialFlowHealthCheck{Enabled: new(true)},
		SubmittedNoPR: flow.PartialSubmittedNoPRCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}, Threshold: new("4h")},
	}))
	must(eng.SyncBacklog(ctx, "test", "", "", []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat"}}))
	must(eng.StartPlan(ctx, "test", "", "", "I1"))
	must(eng.ProposePlan(ctx, "test", "", "I1", []flow.SliceSpec{{Title: "one", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	must(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	must(eng.Claim(ctx, "runner", "", "runner", "", ""))
	var runID string
	eng.View(func(s *flow.State) { runID = s.Slices["I1.1"].RunID })
	must(eng.Submit(ctx, "runner", "", runID, "metronome/I1.1"))
	a.flowHealth = deps
	loops := a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	deps.health.Register(loops)
	findings := func(status supervise.LoopStatus, name string) int {
		t.Helper()
		for _, check := range status.FlowHealth {
			if check.Name == name {
				return len(check.Findings)
			}
		}
		t.Fatalf("no %s check in %+v", name, status.FlowHealth)
		return 0
	}

	now = now.Add(6 * time.Hour)
	if status := runFlowHealthLoop(t, a, deps, loops[0]); findings(status, flow.FlowCheckSubmittedNoPR) != 1 {
		t.Fatalf("before the annotation = %+v", status.FlowHealth)
	}
	if err := os.Remove(sink); err != nil {
		t.Fatal(err)
	}

	must(eng.SetIntentionalWait(ctx, "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "PR opens after the API review", now.Add(24*time.Hour)))
	now = now.Add(time.Minute)
	if status := runFlowHealthLoop(t, a, deps, loops[0]); findings(status, flow.FlowCheckSubmittedNoPR) != 0 || findings(status, flow.FlowCheckNoRunner) != 0 {
		t.Fatalf("an annotated wait was reported = %+v", status.FlowHealth)
	}
	held := true
	eng.View(func(s *flow.State) { held = s.HoldsFlowFindings("default", flow.FlowCheckSubmittedNoPR) })
	if held {
		t.Fatal("the annotated finding is still held")
	}

	now = now.Add(24 * time.Hour)
	status := runFlowHealthLoop(t, a, deps, loops[0])
	if findings(status, flow.FlowCheckSubmittedNoPR) != 1 {
		t.Fatalf("after the revisit date = %+v", status.FlowHealth)
	}
	var sent watchNotification
	if data, err := os.ReadFile(sink); err != nil || json.Unmarshal(data, &sent) != nil || !strings.Contains(sent.Text, "submitted") {
		t.Fatalf("the finding did not notify again after the revisit date: %s %v", data, err)
	}
}
