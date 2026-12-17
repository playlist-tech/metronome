package flow_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/flow"
)

func noRunnerHarness(t *testing.T, tweak func(*flow.Config)) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.Loops = loopTestPolicy{}
		if tweak != nil {
			tweak(cfg)
		}
	})
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{NoRunner: flow.PartialFlowHealthCheck{Enabled: new(true)}}))
	return h
}

func (h *harness) noRunnerFindings(files ...flow.DispatcherSpec) []flow.FlowFinding {
	var out []flow.FlowFinding
	h.eng.View(func(s *flow.State) { out = s.NoRunnerFindings("default", h.clock.Now(), files) })
	return out
}

func (h *harness) executeDispatcher(name, runner string, assigned bool) {
	h.t.Helper()
	spec := flow.DefaultDispatcherSpec()
	spec.Name, spec.Command, spec.Runner, spec.Remote, spec.Assigned = name, "worker", runner, true, assigned
	h.ok(h.eng.AddDispatcher(ctx(), "operator", "", "default", spec))
}

func (h *harness) executeCheckIn(runner string) {
	h.t.Helper()
	h.ok(h.eng.CheckIn(ctx(), "pat", "", flow.CheckInRequest{Runner: runner, Workstream: "default", Stage: flow.StageExecute}))
}

func TestNoRunnerFiresForAnUnassignedSliceWhenEveryDispatcherTakesAssignedWorkOnly(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	planned := h.clock.Now()
	h.executeDispatcher("build", "platform", true)

	got := h.noRunnerFindings()
	if len(got) != 1 || got[0].Check != flow.FlowCheckNoRunner || got[0].Key != "I1.1" || got[0].ItemID != "I1" || got[0].Tier != 1 || !got[0].Since.Equal(planned) ||
		got[0].Summary != "ACME-1 slice 1 parked and unassigned, and every Execute dispatcher takes assigned work only" ||
		!strings.Contains(got[0].Details, "no unmet dependency, hold or open ask") {
		t.Fatalf("findings = %+v", got)
	}

	h.ok(h.eng.Assign(ctx(), "operator", "", "I1", "platform"))
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("assigning the item to the dispatcher's runner did not clear the finding: %+v", got)
	}
	h.ok(h.eng.Assign(ctx(), "operator", "", "I1", "ghost"))
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Summary != "ACME-1 slice 1 parked and assigned to runner ghost, and no Execute dispatcher or checked-in runner is ghost" {
		t.Fatalf("assigned to an absent runner = %+v", got)
	}
	h.executeCheckIn("ghost")
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("a check-in by the assigned runner did not clear the finding: %+v", got)
	}
}

func TestNoRunnerClearsWhenAnyRunnerChecksInOrAnInstanceFileDispatcherTakesUnassignedWork(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Summary != "ACME-1 slice 1 parked and unassigned, and the workstream has no Execute dispatcher" {
		t.Fatalf("findings = %+v", got)
	}

	file := flow.DefaultDispatcherSpec()
	file.Name, file.Runner = "hosted", "hosted"
	if got := h.noRunnerFindings(file); len(got) != 0 {
		t.Fatalf("an instance-file dispatcher taking unassigned work did not clear the finding: %+v", got)
	}
	file.Assigned = true
	if got := h.noRunnerFindings(file); len(got) != 1 || !strings.Contains(got[0].Summary, "every Execute dispatcher takes assigned work only") {
		t.Fatalf("an assigned-only instance-file dispatcher = %+v", got)
	}
	planDispatcher := flow.DefaultDispatcherSpec()
	planDispatcher.Name, planDispatcher.Runner, planDispatcher.Stage = "planner", "planner", flow.StagePlan
	if got := h.noRunnerFindings(planDispatcher); len(got) != 1 || !strings.Contains(got[0].Summary, "has no Execute dispatcher") {
		t.Fatalf("a plan dispatcher counted as an Execute claimant: %+v", got)
	}
	h.ok(h.eng.CheckIn(ctx(), "pat", "", flow.CheckInRequest{Runner: "laptop", Workstream: "default", Stage: flow.StagePlan}))
	if got := h.noRunnerFindings(); len(got) != 1 {
		t.Fatalf("a plan check-in counted as an Execute claimant: %+v", got)
	}

	h.ok(h.eng.CheckIn(ctx(), "pat", "", flow.CheckInRequest{Runner: "laptop", Stage: flow.StageExecute}))
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("an Execute check-in for every workstream did not clear the finding: %+v", got)
	}
}

func TestNoRunnerNamesAStalledSliceParkedWithoutReadingTheStallTimeout(t *testing.T) {
	h := noRunnerHarness(t, func(cfg *flow.Config) { cfg.Limits.Execute = 1 })
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("a running slice fired: %+v", got)
	}
	h.clock.advance(h.cfg.Lease)
	h.ok(h.eng.Tick(ctx()))
	if sl := h.slice(c.SliceID); sl.Status != flow.SliceStalled {
		t.Fatalf("slice = %+v, want stalled", sl)
	}
	stalled := h.clock.Now()
	got := h.noRunnerFindings()
	if len(got) != 1 || got[0].Key != "I1.1" || !got[0].Since.Equal(stalled) || !strings.HasPrefix(got[0].Summary, "ACME-1 slice 1 parked and unassigned") {
		t.Fatalf("findings = %+v", got)
	}
}

func TestNoRunnerDoesNotFireWhenOnlyAFullStageStopsAClaim(t *testing.T) {
	h := noRunnerHarness(t, func(cfg *flow.Config) { cfg.Limits.Execute = 1 })
	h.backlog(1)
	h.approvedItem("I1", 2)
	h.claim("laptop")
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.2" {
		t.Fatalf("without a claimant = %+v", got)
	}
	h.executeDispatcher("build", "build", false)
	_, err := h.eng.Claim(ctx(), "build", "", "build", "default", "")
	wantCode(t, err, flow.CodeNoCapacity)
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("a full Execute stage fired: %+v", got)
	}
}

func TestNoRunnerDoesNotFireWhenOnlyTheWorkstreamsWIPLimitStopsAClaim(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Execute: intp(1), Review: intp(1)}))
	h.claim("laptop")
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.2" {
		t.Fatalf("without a claimant = %+v", got)
	}
	h.executeCheckIn("laptop")
	_, err := h.eng.Claim(ctx(), "laptop", "", "laptop", "default", "")
	wantCode(t, err, flow.CodeNoCapacity)
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("the workstream's own limits fired: %+v", got)
	}
}

func TestNoRunnerDoesNotFireWhenOnlyAPausedDispatcherWouldClaim(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.executeDispatcher("build", "build", false)
	h.ok(h.eng.PauseDispatcher(ctx(), "operator", "", "default", "build"))
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("a paused dispatcher fired: %+v", got)
	}
	h.ok(h.eng.SetDispatcher(ctx(), "operator", "", "default", "build", flow.DispatcherPatch{Assigned: new(true)}))
	if got := h.noRunnerFindings(); len(got) != 1 || !strings.Contains(got[0].Summary, "every Execute dispatcher takes assigned work only") {
		t.Fatalf("a paused assigned-only dispatcher = %+v", got)
	}
}

func TestNoRunnerRaisesOneFindingOnTheBlockerOfAChain(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{
		{Title: "one", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "two", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{1}},
		{Title: "three", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{2}},
		{Title: "four", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{1}},
	}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil))

	got := h.noRunnerFindings()
	if len(got) != 1 || got[0].Key != "I1.1" ||
		got[0].Summary != "ACME-1 slice 1 parked and unassigned, and the workstream has no Execute dispatcher; 3 waiting behind it" ||
		!strings.Contains(got[0].Details, "Waiting behind it: I1.2, I1.3, I1.4.") {
		t.Fatalf("findings = %+v", got)
	}
}

func TestNoRunnerSettingIsOffByDefaultAndInheritsFromWorkstreamDefaults(t *testing.T) {
	h := newHarness(t, nil)
	if settings := workstreamView(h.eng, "default").FlowHealth; settings.NoRunner != (flow.FlowHealthCheck{}) {
		t.Fatalf("built-in no_runner = %+v", settings.NoRunner)
	}
	h = newHarness(t, func(cfg *flow.Config) { cfg.WorkstreamDefaults.FlowHealth.NoRunner.Enabled = new(true) })
	view := workstreamView(h.eng, "default")
	if !view.FlowHealth.NoRunner.Enabled || view.FlowHealth.NoRunner.OpenItem || view.Sources["flow_health.no_runner.enabled"] != flow.SettingSourceDefaults {
		t.Fatalf("from defaults = %+v %v", view.FlowHealth.NoRunner, view.Sources)
	}
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{NoRunner: flow.PartialFlowHealthCheck{Enabled: new(false)}}))
	view = workstreamView(h.reload(), "default")
	if view.FlowHealth.NoRunner.Enabled || view.Sources["flow_health.no_runner.enabled"] != flow.SettingSourceWorkstream {
		t.Fatalf("own after replay = %+v %v", view.FlowHealth.NoRunner, view.Sources)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"flow_health.no_runner.enabled"}))
	if view = workstreamView(h.reload(), "default"); !view.FlowHealth.NoRunner.Enabled {
		t.Fatalf("inherited = %+v", view.FlowHealth.NoRunner)
	}
}

func TestNoRunnerBoundsTheWaitersListedInDetailsButCountsThemAll(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	specs := []flow.SliceSpec{{Title: "blocker", Repo: "acme/app", Approvers: []string{"rev"}}}
	for i := 2; i <= 700; i++ {
		specs = append(specs, flow.SliceSpec{Title: fmt.Sprintf("waiter %d", i), Repo: "acme/app", Approvers: []string{"rev"}, After: []int{1}})
	}
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", specs, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil))

	got := h.noRunnerFindings()
	if len(got) != 1 || got[0].Key != "I1.1" || !strings.HasSuffix(got[0].Summary, "; 699 waiting behind it") {
		t.Fatalf("findings = %+v", got)
	}
	details := got[0].Details
	if n := utf8.RuneCountInString(details); n > 4000 {
		t.Fatalf("details are %d runes, over the finding limit", n)
	}
	if !strings.Contains(details, "Waiting behind it: I1.2, I1.3,") || !strings.HasSuffix(details, ", I1.21 and 679 more.") || strings.Contains(details, "I1.22") {
		t.Fatalf("details = %q", details)
	}
	h.ok(h.eng.RecordFlowFindings(ctx(), "default", got))
}

func TestNoRunnerIgnoresThePlanGateAutoApproveNoticeButNotAGenuineAsk(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	proposeWithToken(h, claimGatePlan(h))
	it := h.item("I1")
	if it.AutoApproval == nil || it.AutoApproval.NoticeID == "" {
		t.Fatalf("plan was not automatically approved: %+v", it)
	}
	var notice *flow.Flag
	h.eng.View(func(s *flow.State) { notice = s.Flags[it.AutoApproval.NoticeID] })
	if notice == nil || notice.Closed || notice.Ask != flow.AskVerify {
		t.Fatalf("auto-approve notice = %+v", notice)
	}
	h.executeDispatcher("build", "platform", true)
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.1" || !strings.Contains(got[0].Summary, "every Execute dispatcher takes assigned work only") {
		t.Fatalf("the auto-approve notice suppressed the finding: %+v", got)
	}

	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}, flow.AskAnswer, "Which target?", "pat"))
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("a genuine open ask did not suppress the finding: %+v", got)
	}
}

func TestNoRunnerSkipsASliceHeldByAnUnreportedDependentsWaitFeatureFlagActionUntilItReports(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}, DependentsWait: new(true)},
	})
	p.h.ok(p.h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{NoRunner: flow.PartialFlowHealthCheck{Enabled: new(true)}}))
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)

	var held flow.Slice
	p.h.eng.View(func(s *flow.State) { held = s.SliceView("I1.1") })
	if len(held.WaitsOnItems) != 0 || len(held.HoldAsks) != 0 || !strings.Contains(held.FeatureFlagHold, "waiting for feature_flag FF1 read") {
		t.Fatalf("the slice is not held by the feature_flag action alone: waits %+v, asks %+v, hold %q", held.WaitsOnItems, held.HoldAsks, held.FeatureFlagHold)
	}
	if got := p.h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("a slice held by an unreported dependents_wait action was reported as having no runner: %+v", got)
	}

	p.run()
	p.h.eng.View(func(s *flow.State) { held = s.SliceView("I1.1") })
	if held.FeatureFlagHold != "" {
		t.Fatalf("the reported action still holds the slice: %q", held.FeatureFlagHold)
	}
	if got := p.h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.1" || got[0].Summary != "ACME-1 slice 1 parked and unassigned, and the workstream has no Execute dispatcher" {
		t.Fatalf("the slice was not reported once the action stopped holding it: %+v", got)
	}
}

func TestNoRunnerSkipsSlicesHeldByAnItemDependencyOrAnOpenAskButReportsAnUnheldOne(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.intake(sourceItems(1, 2, 3)...)
	h.approvedItem("I1", 1)
	dependent := dependencySpecs(nil)
	dependent[0].AfterItems = []string{"ACME-1"}
	h.planWith("I2", dependent)
	h.approvedItem("I3", 1)
	if deps := itemDependencyView(h, "I2.1").WaitsOnItems; len(deps) != 1 {
		t.Fatalf("I2.1 does not wait on ACME-1: %+v", deps)
	}
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I3.1"}, flow.AskAnswer, "Which target?", "pat"))

	got := h.noRunnerFindings()
	if len(got) != 1 || got[0].Key != "I1.1" || got[0].Summary != "ACME-1 slice 1 parked and unassigned, and the workstream has no Execute dispatcher" {
		t.Fatalf("findings = %+v", got)
	}
}

func TestNoRunnerSkipsAQueuedReworkSliceHeldByAHoldAsk(t *testing.T) {
	h, id := conflictReworkHarness(t)
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{NoRunner: flow.PartialFlowHealthCheck{Enabled: new(true)}}))
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != id {
		t.Fatalf("an unheld queued rework slice was not reported: %+v", got)
	}
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: id}, flow.AskDecide, "Proceed?", "pat"))
	if asks := itemDependencyView(h, id).HoldAsks; len(asks) != 1 {
		t.Fatalf("the ask does not hold the slice: %+v", asks)
	}
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("a slice held by a hold ask was reported as having no runner: %+v", got)
	}
}
