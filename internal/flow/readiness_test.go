package flow_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func readinessHarness(t *testing.T) *harness {
	t.Helper()
	return newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
}

func (h *harness) readiness() flow.Readiness {
	h.t.Helper()
	r, err := h.eng.WorkstreamReadiness("default")
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) eventTip() (int64, string) {
	var seq int64
	var id string
	h.eng.ViewSeq(func(s int64, last string, _ *flow.State) { seq, id = s, last })
	return seq, id
}

func readinessCase(t *testing.T, r flow.Readiness, kind string) flow.ReadinessCase {
	t.Helper()
	var found []flow.ReadinessCase
	for _, c := range r.Cases {
		if c.Kind == kind {
			found = append(found, c)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s cases = %+v in %+v", kind, found, r)
	}
	return found[0]
}

// stuckWorkstream leaves I1 waiting for release, I2.1 submitted with no PR and I3.1 parked with nothing to claim it.
func (h *harness) stuckWorkstream() {
	h.t.Helper()
	h.backlog(3)
	h.approvedItemAt("I1", 1, 2)
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	if it := h.item("I1"); it.Status != flow.ItemReleasing && it.Status != flow.ItemAwaitingRelease {
		h.t.Fatalf("I1 = %s, want waiting for release", it.Status)
	}
	h.approvedItem("I2", 1)
	h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I2.1").RunID, "metronome/I2.1"))
	h.approvedItem("I3", 1)
}

func TestReadinessReportsEveryCaseWithFlowHealthOffAndRecordsNothing(t *testing.T) {
	h := readinessHarness(t)
	h.stuckWorkstream()
	h.clock.advance(time.Hour)
	if settings := workstreamView(h.eng, "default").FlowHealth; settings.NoRunner.Enabled || settings.SubmittedNoPR.Enabled {
		t.Fatalf("flow health = %+v, want every check off", settings)
	}

	seq, last := h.eventTip()
	events := len(h.eng.EventsAfter(0, 100000))
	r := h.readiness()
	if gotSeq, gotLast := h.eventTip(); gotSeq != seq || gotLast != last || len(h.eng.EventsAfter(0, 100000)) != events {
		t.Fatalf("readiness wrote events: tip %d %s -> %d %s", seq, last, gotSeq, gotLast)
	}
	if r.Workstream != "default" || r.Problems != 3 || r.Deferred != 0 || r.Manual != 0 || len(r.Cases) != 3 {
		t.Fatalf("readiness = %+v", r)
	}

	noRunner := readinessCase(t, r, flow.ReadinessNoRunner)
	if noRunner.Status != flow.ReadinessProblem || noRunner.ItemID != "I3" || noRunner.SliceID != "I3.1" ||
		noRunner.Summary != "ACME-3 slice 1 parked and unassigned, and the workstream has no Execute dispatcher" ||
		noRunner.Recovery != "metronome dispatcher add default NAME --command REGISTERED_COMMAND --runner RUNNER" ||
		noRunner.Alert != (flow.ReadinessAlert{Check: flow.FlowCheckNoRunner}) {
		t.Fatalf("no_runner = %+v", noRunner)
	}
	if !reflect.DeepEqual(noRunner.WhoCanAct, []flow.ReadinessActor{{Role: flow.ReadinessOperator}}) {
		t.Fatalf("who can act = %+v", noRunner.WhoCanAct)
	}

	submitted := readinessCase(t, r, flow.ReadinessSubmittedNoPR)
	if submitted.Status != flow.ReadinessProblem || submitted.SliceID != "I2.1" ||
		submitted.Summary != `ACME-2 slice 1 submitted 1h ago on branch "metronome/I2.1" with no PR recorded` ||
		submitted.Recovery != "open a pull request from branch metronome/I2.1 in acme/app; metronome github poll records it on slice I2.1" ||
		submitted.Alert != (flow.ReadinessAlert{Check: flow.FlowCheckSubmittedNoPR}) {
		t.Fatalf("submitted_no_pr = %+v", submitted)
	}
	if !reflect.DeepEqual(submitted.WhoCanAct, []flow.ReadinessActor{{Role: flow.ReadinessItemOwner, Name: "pat"}, {Role: flow.ReadinessOperator}}) {
		t.Fatalf("who can act = %+v", submitted.WhoCanAct)
	}

	release := readinessCase(t, r, flow.ReadinessNoReleasePath)
	if release.Status != flow.ReadinessProblem || release.ItemID != "I1" || release.SliceID != "" ||
		release.Summary != "ACME-1 waits for release, unassigned, and the workstream has no Release dispatcher, and the workstream declares no manual release path" ||
		release.Recovery != "metronome dispatcher add default NAME --stage release --command REGISTERED_COMMAND --runner RUNNER" ||
		release.Alert.Covered || release.Alert.Check != "" {
		t.Fatalf("no_release_path = %+v", release)
	}

	if got := h.readiness(); !reflect.DeepEqual(got, r) {
		t.Fatalf("a second read differs:\n%+v\n%+v", got, r)
	}
	h.eng = h.reload()
	if got := h.readiness(); !reflect.DeepEqual(got.Cases, r.Cases) {
		t.Fatalf("replay changed the report:\n%+v\n%+v", got.Cases, r.Cases)
	}
}

func TestReadinessReportsAlertCoverageFromTheCheckAndAValidNotifyTarget(t *testing.T) {
	h := readinessHarness(t)
	h.stuckWorkstream()
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{
		NoRunner:      flow.PartialFlowHealthCheck{Enabled: new(true)},
		SubmittedNoPR: flow.PartialSubmittedNoPRCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}},
	}))
	r := h.readiness()
	if a := readinessCase(t, r, flow.ReadinessNoRunner).Alert; a != (flow.ReadinessAlert{Check: flow.FlowCheckNoRunner, Enabled: true}) {
		t.Fatalf("no_runner without a target = %+v", a)
	}
	if a := readinessCase(t, r, flow.ReadinessSubmittedNoPR).Alert; a != (flow.ReadinessAlert{Check: flow.FlowCheckSubmittedNoPR, Enabled: true, NoThreshold: true}) {
		t.Fatalf("submitted_no_pr with no threshold and no target = %+v", a)
	}

	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	r = h.readiness()
	if a := readinessCase(t, r, flow.ReadinessNoRunner).Alert; !a.Covered || !a.Enabled || !a.NotifyTarget {
		t.Fatalf("no_runner with a target = %+v", a)
	}
	if a := readinessCase(t, r, flow.ReadinessSubmittedNoPR).Alert; a.Covered || !a.Enabled || !a.NotifyTarget || !a.NoThreshold {
		t.Fatalf("submitted_no_pr with no threshold = %+v, want enabled but not covered", a)
	}
	if a := readinessCase(t, r, flow.ReadinessNoReleasePath).Alert; a.Covered || !a.NotifyTarget {
		t.Fatalf("no_release_path has no check = %+v", a)
	}
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{
		SubmittedNoPR: flow.PartialSubmittedNoPRCheck{Threshold: new("2h")},
	}))
	if a := readinessCase(t, h.readiness(), flow.ReadinessSubmittedNoPR).Alert; !a.Covered || a.NoThreshold {
		t.Fatalf("submitted_no_pr with a threshold = %+v", a)
	}
}

func TestReadinessCountsTheSlicesWaitingBehindABlocker(t *testing.T) {
	h := readinessHarness(t)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{
		{Title: "first", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "second", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{1}},
		{Title: "third", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{2}},
	}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil))
	r := h.readiness()
	c := readinessCase(t, r, flow.ReadinessNoRunner)
	if c.SliceID != "I1.1" || c.Behind != 2 || !strings.HasSuffix(c.Summary, "; 2 waiting behind it") {
		t.Fatalf("no_runner = %+v", c)
	}
}

func TestReadinessShowsIntentionalWaitsAsDeferred(t *testing.T) {
	h := readinessHarness(t)
	h.stuckWorkstream()
	revisit := h.clock.Now().Add(48 * time.Hour).UTC()
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I3.1"}, "Waits for the vendor", revisit))
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I2"}, "PR opens after review", revisit))
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "Ships with the next train", revisit))

	r := h.readiness()
	if r.Problems != 0 || r.Deferred != 3 {
		t.Fatalf("readiness = %+v", r)
	}
	for kind, reason := range map[string]string{
		flow.ReadinessNoRunner: "Waits for the vendor", flow.ReadinessSubmittedNoPR: "PR opens after review", flow.ReadinessNoReleasePath: "Ships with the next train",
	} {
		c := readinessCase(t, r, kind)
		if c.Status != flow.ReadinessDeferred || c.Wait == nil || c.Wait.Reason != reason || c.Wait.By != "pat" || !c.Wait.RevisitAt.Equal(revisit) {
			t.Fatalf("%s = %+v wait %+v", kind, c, c.Wait)
		}
	}
	var findings []flow.FlowFinding
	h.eng.View(func(s *flow.State) { findings = s.NoRunnerFindings("default", h.clock.Now(), nil) })
	if len(findings) != 0 {
		t.Fatalf("the detector reports the deferred slice: %+v", findings)
	}

	h.clock.advance(49 * time.Hour)
	if r := h.readiness(); r.Problems != 3 || r.Deferred != 0 {
		t.Fatalf("after the revisit date = %+v", r)
	}
}

func TestReadinessManualReleasePathIsNotAProblemAndReleaseDoneStillFinishes(t *testing.T) {
	h := readinessHarness(t)
	h.readyRelease(2)
	if c := readinessCase(t, h.readiness(), flow.ReadinessNoReleasePath); c.Status != flow.ReadinessProblem {
		t.Fatalf("without a manual path = %+v", c)
	}

	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{Manual: new(true)}))
	if view := workstreamView(h.reload(), "default"); !view.Release.Manual || view.Release.Finish != "" || view.Sources["release.manual"] != flow.SettingSourceWorkstream {
		t.Fatalf("release settings = %+v %v", view.Release, view.Sources)
	}
	r := h.readiness()
	c := readinessCase(t, r, flow.ReadinessNoReleasePath)
	if r.Problems != 0 || r.Manual != 1 || c.Status != flow.ReadinessManual || c.Recovery != "metronome release-done I1" ||
		c.Summary != "ACME-1 waits for release, which a person finishes: the workstream declares a manual release path" {
		t.Fatalf("with a manual path = %+v", r)
	}
	if !reflect.DeepEqual(c.WhoCanAct, []flow.ReadinessActor{{Role: flow.ReadinessItemOwner, Name: "pat"}, {Role: flow.ReadinessApprover, Name: "approver"}, {Role: flow.ReadinessOperator}}) {
		t.Fatalf("who can act = %+v", c.WhoCanAct)
	}

	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I1"))
	if it := h.item("I1"); it.Status != flow.ItemDone {
		t.Fatalf("release-done left I1 %s", it.Status)
	}
	if r := h.readiness(); len(r.Cases) != 0 {
		t.Fatalf("after release-done = %+v", r)
	}
}

// ownerRecoveryHarness leaves the workstream stuck, then turns sign-in on with kim as a second workstream owner who is not an operator.
func ownerRecoveryHarness(t *testing.T) *harness {
	t.Helper()
	h := readinessHarness(t)
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "pat"))
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "kim"))
	h.stuckWorkstream()
	h.cfg.SignIn = true
	h.eng = h.reload()
	return h
}

func (h *harness) addDispatcherAs(actor, recovery, runner string) {
	h.t.Helper()
	spec := flow.DefaultDispatcherSpec()
	spec.Name, spec.Command, spec.Runner, spec.Remote = "recovered", "worker", runner, true
	fields := strings.Fields(recovery)
	if len(fields) < 5 || strings.Join(fields[:4], " ") != "metronome dispatcher add default" {
		h.t.Fatalf("recovery = %q, want a dispatcher add", recovery)
	}
	for i, field := range fields {
		switch field {
		case "--stage":
			spec.Stage = fields[i+1]
		case "--assigned":
			spec.Assigned = true
		case "--runner":
			if fields[i+1] != "RUNNER" && fields[i+1] != runner {
				h.t.Fatalf("recovery names runner %s, not %s", fields[i+1], runner)
			}
		}
	}
	h.ok(h.eng.AddDispatcher(ctx(), actor, "", "default", spec))
}

func TestASecondOwnerRecoversANoRunnerSliceByFollowingTheReportedStep(t *testing.T) {
	for _, assigned := range []bool{false, true} {
		h := ownerRecoveryHarness(t)
		runner := "builder"
		if assigned {
			runner = "ghost"
			h.ok(h.eng.Assign(ctx(), "pat", "", "I3", runner))
		}
		c := readinessCase(t, h.readiness(), flow.ReadinessNoRunner)
		if !reflect.DeepEqual(c.WhoCanAct[len(c.WhoCanAct)-3:], []flow.ReadinessActor{{Role: flow.ReadinessWorkstreamOwner, Name: "kim"}, {Role: flow.ReadinessWorkstreamOwner, Name: "pat"}, {Role: flow.ReadinessOperator}}) ||
			assigned != (c.WhoCanAct[0] == flow.ReadinessActor{Role: flow.ReadinessRunner, Name: "ghost"}) {
			t.Fatalf("who can act = %+v", c.WhoCanAct)
		}

		h.addDispatcherAs("kim", c.Recovery, runner)
		if r := h.readiness(); slicesHaveKind(r, flow.ReadinessNoRunner) {
			t.Fatalf("after recovery = %+v", r)
		}
		claim, ok := flow.ClaimFrom(h.ok(h.eng.Claim(ctx(), "kim", "", runner, "default", "")))
		if !ok || claim.SliceID != "I3.1" {
			t.Fatalf("claim = %+v", claim)
		}
	}
}

func TestASecondOwnerResolvesASubmittedSliceWithNoPRByFollowingTheReportedStep(t *testing.T) {
	h := ownerRecoveryHarness(t)
	c := readinessCase(t, h.readiness(), flow.ReadinessSubmittedNoPR)
	if !strings.HasPrefix(c.Recovery, "open a pull request from branch metronome/I2.1 in acme/app") {
		t.Fatalf("recovery = %q", c.Recovery)
	}
	if _, err := h.eng.PROpened(ctx(), "kim", "", "I2.1", "acme/app", 21, "abc"); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("an owner recorded a PR directly: %v", err)
	}
	h.ok(h.eng.PROpened(flow.WithLocalLoop(ctx()), "github", "", "I2.1", "acme/app", 21, "abc"))
	if r := h.readiness(); slicesHaveKind(r, flow.ReadinessSubmittedNoPR) {
		t.Fatalf("after the PR is recorded = %+v", r)
	}
	if sl := h.slice("I2.1"); sl.PR == nil || sl.PR.Number != 21 {
		t.Fatalf("slice = %+v", sl)
	}
}

func TestASecondOwnerRecoversARequiredReleaseWithNoClaimantByFollowingTheReportedStep(t *testing.T) {
	h := ownerRecoveryHarness(t)
	c := readinessCase(t, h.readiness(), flow.ReadinessNoReleasePath)
	h.addDispatcherAs("kim", c.Recovery, "shipper")
	if r := h.readiness(); slicesHaveKind(r, flow.ReadinessNoReleasePath) {
		t.Fatalf("after recovery = %+v", r)
	}
	claim, ok := flow.ReleaseClaimFrom(h.ok(h.eng.ClaimRelease(ctx(), "kim", "", flow.ReleaseClaimRequest{Runner: "shipper", Workstream: "default", Item: "I1"})))
	if !ok || claim.ItemID != "I1" {
		t.Fatalf("release claim = %+v", claim)
	}
}

func slicesHaveKind(r flow.Readiness, kind string) bool {
	for _, c := range r.Cases {
		if c.Kind == kind {
			return true
		}
	}
	return false
}

func readinessItemCase(t *testing.T, r flow.Readiness, kind, item string) flow.ReadinessCase {
	t.Helper()
	for _, c := range r.Cases {
		if c.Kind == kind && c.ItemID == item {
			return c
		}
	}
	t.Fatalf("no %s case for %s in %+v", kind, item, r)
	return flow.ReadinessCase{}
}

// On a manual release path an item queued behind the Release limit cannot be finished with release-done yet, so its
// reported step first gives it a Release slot, which a second workstream owner who is not an operator may do.
func TestASecondOwnerFollowsTheManualReleaseStepForAnItemAwaitingRelease(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.Loops = notifyTestPolicy{}
		cfg.Limits.Release = 1
	})
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "pat"))
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "kim"))
	h.backlog(2)
	h.approvedItemAt("I1", 1, 2)
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	h.approvedItemAt("I2", 1, 2)
	second := h.claimAndApprove()
	if a, b := h.item("I1").Status, h.item("I2").Status; a != flow.ItemReleasing || b != flow.ItemAwaitingRelease {
		t.Fatalf("I1 = %s, I2 = %s; want releasing and awaiting release", a, b)
	}
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{Manual: new(true)}))
	h.cfg.SignIn = true
	h.eng = h.reload()

	r := h.readiness()
	releasing, awaiting := readinessItemCase(t, r, flow.ReadinessNoReleasePath, "I1"), readinessItemCase(t, r, flow.ReadinessNoReleasePath, "I2")
	if r.Problems != 0 || r.Manual != 2 || releasing.Status != flow.ReadinessManual || awaiting.Status != flow.ReadinessManual {
		t.Fatalf("readiness = %+v", r)
	}
	if releasing.Recovery != "metronome release-done I1" {
		t.Fatalf("releasing recovery = %q", releasing.Recovery)
	}
	want := "metronome workstream set default --release 2 gives it a Release slot (finishing a releasing item with metronome release-done frees one too); once it is releasing and its slices have merged, metronome release-done I2"
	if awaiting.Recovery != want {
		t.Fatalf("awaiting recovery = %q", awaiting.Recovery)
	}
	if !reflect.DeepEqual(awaiting.WhoCanAct, []flow.ReadinessActor{{Role: flow.ReadinessWorkstreamOwner, Name: "kim"}, {Role: flow.ReadinessWorkstreamOwner, Name: "pat"}, {Role: flow.ReadinessItemOwner, Name: "pat"}, {Role: flow.ReadinessOperator}}) {
		t.Fatalf("who can act = %+v", awaiting.WhoCanAct)
	}
	if _, err := h.eng.ReleaseDone(ctx(), "pat", "", "I2"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("release-done on an item awaiting release = %v, want a conflict", err)
	}

	fields := strings.Fields(awaiting.Recovery)
	if strings.Join(fields[:4], " ") != "metronome workstream set default" || fields[4] != "--release" {
		t.Fatalf("recovery = %q, want a workstream set --release", awaiting.Recovery)
	}
	limit, err := strconv.Atoi(fields[5])
	if err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "kim", "", "default", flow.PartialLimits{Release: &limit}))
	if it := h.item("I2"); it.Status != flow.ItemReleasing {
		t.Fatalf("after the owner's step I2 = %s, want releasing", it.Status)
	}
	// Releasing with a slice still unmerged, release-done cannot finish it yet, so the step is the merge.
	wantMerge := "merge the pull request of slice " + second + " (metronome github poll records the merge); release-done refuses I2 until its slices have merged, then metronome release-done I2"
	if c := readinessItemCase(t, h.readiness(), flow.ReadinessNoReleasePath, "I2"); c.Recovery != wantMerge || c.Status != flow.ReadinessManual {
		t.Fatalf("once releasing with slice %s unmerged, case = %+v", second, c)
	}
	if _, err := h.eng.ReleaseDone(ctx(), "pat", "", "I2"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("release-done before the slice merged = %v, want a conflict", err)
	}
	h.ok(h.eng.PRMerged(flow.WithLocalLoop(ctx()), "github", "", second, ""))
	if c := readinessItemCase(t, h.readiness(), flow.ReadinessNoReleasePath, "I2"); c.Recovery != "metronome release-done I2" {
		t.Fatalf("once releasing with its slices merged, recovery = %q", c.Recovery)
	}
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I2"))
	if it := h.item("I2"); it.Status != flow.ItemDone {
		t.Fatalf("release-done left I2 %s", it.Status)
	}
}

// Under the slice gate an executing item that wants a Release slot competes with items awaiting release as slots are
// filled, so the reported limit counts it when it is ranked ahead: following the step gives the slot to the item it
// was reported for, not only to the executing item ahead of it.
func TestTheManualReleaseStepCountsAnExecutingItemAheadThatWantsAReleaseSlot(t *testing.T) {
	h := gateHarness(t)
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "kim"))
	h.backlog(3)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialLimits{Release: intp(1)}))
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{SliceGate: new(true)}))
	h.planGated("I2", 2, []flow.SliceSpec{{Title: "other", Repo: "acme/app", Approvers: []string{"rev"}}})
	h.approveNext("I2.1", 21)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I2.1", "pat"))
	h.planGated("I1", 0, gateChain(true, false))
	h.approveNext("I1.1", 11)
	h.planGated("I3", 2, []flow.SliceSpec{{Title: "third", Repo: "acme/app", Approvers: []string{"rev"}}})
	h.approveNext("I3.1", 31)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I3.1", "pat"))
	if i1, i2, i3 := h.item("I1"), h.item("I2"), h.item("I3"); i1.Status != flow.ItemExecuting || i1.HoldsRelease || !i2.HoldsRelease || i3.Status != flow.ItemAwaitingRelease || i1.Rank >= i3.Rank {
		t.Fatalf("I1 = %+v, I2 = %+v, I3 = %+v; want I1 executing ahead of I3 and waiting for the slot I2 holds, I3 awaiting release", i1, i2, i3)
	}
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Manual: new(true)}))

	c := readinessItemCase(t, h.readiness(), flow.ReadinessNoReleasePath, "I3")
	want := "metronome workstream set default --release 3 gives it a Release slot (finishing a releasing item with metronome release-done frees one too); once it is releasing and its slices have merged, metronome release-done I3"
	if c.Recovery != want {
		t.Fatalf("recovery = %q, want %q", c.Recovery, want)
	}
	limit, err := strconv.Atoi(strings.Fields(c.Recovery)[5])
	if err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "kim", "", "default", flow.PartialLimits{Release: &limit}))
	if i1, i3 := h.item("I1"), h.item("I3"); !i1.HoldsRelease || i3.Status != flow.ItemReleasing {
		t.Fatalf("after the owner's step I1 holds a slot %v and I3 = %s; want both slotted and I3 releasing", i1.HoldsRelease, i3.Status)
	}
}

// The reported limit follows the order in which raising the limit hands out Release slots: a woken release without a
// slot and a queued rollout are served before any ranked item, then an executing item that wants a slot and an item
// awaiting release ranked ahead. Raising the limit to one below the reported value leaves the item waiting, and raising
// it to the reported value gives the item its slot.
func TestTheManualReleaseStepCountsEveryReleaseSlotCompetitorServedFirst(t *testing.T) {
	h := gateHarness(t)
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "kim"))
	h.backlog(6)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialLimits{Release: intp(1)}))
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{SliceGate: new(true)}))
	single := func(item string, number int) {
		h.planGated(item, 2, []flow.SliceSpec{{Title: item, Repo: "acme/app", Approvers: []string{"rev"}}})
		h.approveNext(item+".1", number)
		h.ok(h.eng.PRMerged(ctx(), "github", "", item+".1", "pat"))
	}
	// I1 waits to release again once its wake time passes, giving up its slot meanwhile.
	single("I1", 11)
	h.reportWaitingAt("I1", h.clock.Now().Add(30*time.Minute))
	// I2 holds the only slot and is the only member of a planned release whose rollout then waits for a slot.
	single("I2", 21)
	h.sharedRelease(checkoutRollout, "I2")
	h.ok(h.eng.Tick(ctx()))
	// I3, like I5 below, awaits release ranked ahead of I6, the item the step is reported for.
	single("I3", 31)
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	// I4 executes with an approved slice that merges only while the item holds a slot.
	h.planGated("I4", 0, gateChain(true, false))
	h.approveNext("I4.1", 41)
	single("I5", 51)
	single("I6", 61)
	i1, i2, i3, i4, i5, i6, rel := h.item("I1"), h.item("I2"), h.item("I3"), h.item("I4"), h.item("I5"), h.item("I6"), h.release("REL1")
	if i1.Status != flow.ItemReleasing || i1.HoldsRelease || i1.ReleaseWake.IsZero() || !i2.HoldsRelease || i3.Status != flow.ItemAwaitingRelease || rel.Phase != flow.RolloutQueued ||
		i4.Status != flow.ItemExecuting || i4.HoldsRelease || i5.Status != flow.ItemAwaitingRelease || i6.Status != flow.ItemAwaitingRelease ||
		i3.Rank >= i6.Rank || i4.Rank >= i6.Rank || i5.Rank >= i6.Rank || h.usage().Release != 1 {
		h.eng.View(func(s *flow.State) {
			for _, it := range s.Items {
				t.Logf("%s rank %d %s holds=%t wake=%v", it.ID, it.Rank, it.Status, it.HoldsRelease, it.ReleaseWake)
			}
		})
		t.Fatalf("REL1 phase %s holds=%t, usage %+v", rel.Phase, rel.HoldsRelease, h.usage())
	}
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Manual: new(true)}))

	c := readinessItemCase(t, h.readiness(), flow.ReadinessNoReleasePath, "I6")
	want := "metronome workstream set default --release 7 gives it a Release slot (finishing a releasing item with metronome release-done frees one too); once it is releasing and its slices have merged, metronome release-done I6"
	if c.Recovery != want {
		t.Fatalf("recovery = %q, want %q", c.Recovery, want)
	}
	limit, err := strconv.Atoi(strings.Fields(c.Recovery)[5])
	if err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "kim", "", "default", flow.PartialLimits{Release: intp(limit - 1)}))
	if it := h.item("I6"); it.Status != flow.ItemAwaitingRelease {
		t.Fatalf("one below the reported limit I6 = %s, want still awaiting release", it.Status)
	}
	if again := readinessItemCase(t, h.readiness(), flow.ReadinessNoReleasePath, "I6"); again.Recovery != want {
		t.Fatalf("after raising the limit to %d, recovery = %q, want %q", limit-1, again.Recovery, want)
	}
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "kim", "", "default", flow.PartialLimits{Release: &limit}))
	i1, i3, i4, i5, i6, rel = h.item("I1"), h.item("I3"), h.item("I4"), h.item("I5"), h.item("I6"), h.release("REL1")
	if !i1.HoldsRelease || !rel.HoldsRelease || i3.Status != flow.ItemReleasing || !i4.HoldsRelease || i5.Status != flow.ItemReleasing || i6.Status != flow.ItemReleasing {
		t.Fatalf("after the owner's step I1 holds=%t, REL1 holds=%t, I3 = %s, I4 holds=%t, I5 = %s, I6 = %s; want every competitor and I6 slotted", i1.HoldsRelease, rel.HoldsRelease, i3.Status, i4.HoldsRelease, i5.Status, i6.Status)
	}
}
