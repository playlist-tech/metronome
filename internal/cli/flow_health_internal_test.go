package cli

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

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
	if _, err := deps.eng.SetWorkstreamFlowHealth(t.Context(), "operator", "", "default", flow.PartialFlowHealth{StoppedLoops: all, StageAge: all, DropStreak: flow.PartialDropStreakCheck{PartialFlowHealthCheck: all}}); err != nil {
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
	if status.State != "healthy" || status.Summary != "1 of 3 checks on, 1 findings" || status.Notices == nil || status.Notices.Sent != 1 || status.Notices.Failed != 1 ||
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
}
