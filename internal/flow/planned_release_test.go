package flow_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

var checkoutRollout = &flow.ReleaseRollout{
	Flag: "new-checkout", OldPath: "checkout/legacy_totals.go", Rollback: "turn new-checkout off for everyone",
	Steps: []flow.RolloutStep{
		{Audience: "internal", HealthCheck: "checkout error rate", Observe: "1h"},
		{Audience: "25%", HealthCheck: "checkout error rate", Observe: "2h"},
		{Audience: "everyone", HealthCheck: "checkout error rate", Observe: "1h"},
	},
}

var passedCheck = flow.RolloutReport{Outcome: "passed", Summary: "errors at baseline", Evidence: "https://example.com/dashboards/checkout"}

func (h *harness) finishAt(finish string) {
	h.t.Helper()
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{Finish: &finish}))
}

func (h *harness) mergeItem(itemID string, number int) {
	h.t.Helper()
	sliceID := itemID + ".1"
	run := h.slice(sliceID).RunID
	if run == "" {
		h.ok(h.eng.Claim(ctx(), "laptop", "", "laptop", "", sliceID))
		run = h.slice(sliceID).RunID
	}
	sha := "sha-" + sliceID
	h.ok(h.eng.Submit(ctx(), "runner", "", run, "metronome/"+sliceID))
	h.ok(h.eng.PROpened(ctx(), "github", "", sliceID, "acme/app", number, sha))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", sliceID, sha, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", sliceID))
	h.ok(h.eng.PRApproved(ctx(), "github", "", sliceID, sha, "rev"))
	h.ok(h.eng.PRMerged(ctx(), "github", "", sliceID, ""))
}

func (h *harness) release(id string) flow.PlannedRelease {
	h.t.Helper()
	var out flow.PlannedRelease
	var ok bool
	h.eng.View(func(s *flow.State) { out, ok = s.PlannedRelease(id) })
	if !ok {
		h.t.Fatalf("no release %s", id)
	}
	return out
}

func (h *harness) boardRelease(id string) (flow.BoardRelease, bool) {
	var view flow.BoardRelease
	var shown bool
	h.eng.View(func(s *flow.State) { view, shown = s.BoardRelease(s.PlannedReleases[id]) })
	return view, shown
}

func (h *harness) sharedRelease(rollout *flow.ReleaseRollout, items ...string) {
	h.t.Helper()
	h.ok(h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: items,
		ReleaseSpec: flow.ReleaseSpec{Name: "New checkout totals", Owner: "grace", Hypothesis: "Checkout conversion rises 0.2pp.", PlannedIn: "refine", Rollout: rollout}}))
}

func (h *harness) rolloutThroughStep(step int) {
	h.t.Helper()
	for want := 1; want <= step; want++ {
		h.clock.advance(3 * time.Hour)
		h.ok(h.eng.Tick(ctx()))
		report := passedCheck
		report.Step = want
		h.ok(h.eng.ReportRolloutStep(ctx(), "operator", "", "REL1", report))
	}
}

func TestThreeItemsShareOneReleaseAndFinishWithIt(t *testing.T) {
	h := newHarness(t, nil)
	h.finishAt(flow.ReleaseFinishRelease)
	h.backlog(4)
	for _, id := range []string{"I1", "I2", "I3", "I4"} {
		h.approvedItemAt(id, 1, 1)
	}
	h.sharedRelease(checkoutRollout, "I1", "I2", "I3")
	for index, id := range []string{"I1", "I2"} {
		h.mergeItem(id, 20+index)
		if it := h.item(id); it.Status != flow.ItemAwaitingRelease || it.PlannedRelease != "REL1" || it.HoldsRelease {
			t.Fatalf("%s = %s holds=%t release=%s; want it waiting on REL1 without a slot", id, it.Status, it.HoldsRelease, it.PlannedRelease)
		}
	}
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleasePlanned {
		t.Fatalf("release started with a member undeployed: %s", r.Status)
	}
	view, shown := h.boardRelease("REL1")
	if !shown || view.Status.State != "queued" || view.Status.Line != "Starts when every member is deployed" || len(view.Members) != 3 ||
		!view.Members[0].Deployed || view.Members[2].Deployed || view.Members[2].Stage != "Execute" || view.PlannedIn != "Refine" || view.HypothesisFrom != "ACME-1" {
		t.Fatalf("board view = %+v", view)
	}
	h.mergeItem("I4", 29)
	h.wantDone("I4")
	h.mergeItem("I3", 22)
	h.ok(h.eng.Tick(ctx()))
	r := h.release("REL1")
	if r.Status != flow.PlannedReleaseRolling || r.Phase != flow.RolloutObserving || r.Step != 0 {
		t.Fatalf("release = %s %s step %d, want observing step 1", r.Status, r.Phase, r.Step)
	}
	if _, err := h.eng.ReleaseDone(ctx(), "pat", "", "I1"); flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "REL1") {
		t.Fatalf("finishing a release member by hand: %v", err)
	}
	h.rolloutThroughStep(3)
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseRolledOut || len(r.Results) != 3 {
		t.Fatalf("release = %+v, want rolled out with three results", r)
	}
	if view, _ := h.boardRelease("REL1"); view.Signoff != "grace" || view.Status.State != "needs-person" || view.Status.Line != "Reached everyone · grace signs off to finish" {
		t.Fatalf("board view = %+v", view)
	}
	for _, id := range []string{"I1", "I2", "I3"} {
		if h.item(id).Status != flow.ItemAwaitingRelease {
			t.Fatalf("%s finished before sign-off", id)
		}
	}
}

func TestSignOffFinishesEveryItemInTheRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.finishAt(flow.ReleaseFinishRelease)
	h.backlog(3)
	for index, id := range []string{"I1", "I2", "I3"} {
		h.approvedItemAt(id, 1, 1)
		h.mergeItem(id, 30+index)
	}
	h.sharedRelease(checkoutRollout, "I1", "I2", "I3")
	h.ok(h.eng.Tick(ctx()))
	if _, err := h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", ""); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("sign-off before the rollout completes: %v", err)
	}
	h.rolloutThroughStep(3)
	before := h.eng.LastSeq()
	result, err := h.eng.SignOffPlannedRelease(ctx(), "pat", "", "REL1", "", "")
	h.wantForbiddenWrite(before, result, err)
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "conversion is up", ""))
	for _, id := range []string{"I1", "I2", "I3"} {
		h.wantDone(id)
	}
	r := h.release("REL1")
	if r.Status != flow.PlannedReleaseDone || r.SignedOffBy != "grace" || r.SignoffNote != "conversion is up" {
		t.Fatalf("release = %+v", r)
	}
	if _, shown := h.boardRelease("REL1"); shown {
		t.Fatal("a signed-off release still shows in the Release column")
	}
	reloaded := h.reload()
	reloaded.View(func(s *flow.State) {
		if s.PlannedReleases["REL1"].Status != flow.PlannedReleaseDone || s.Items["I2"].Status != flow.ItemDone {
			t.Fatal("replay lost the sign-off")
		}
	})
}

func TestDoneItemJoinsReleaseInProgress(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(3)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 40)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseRolling {
		t.Fatalf("release = %s, want rolling out", r.Status)
	}
	h.approvedItemAt("I2", 1, 1)
	if _, err := h.eng.JoinPlannedRelease(ctx(), "pat", "", "REL1", "I2"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("an undeployed item joined a release in progress: %v", err)
	}
	h.mergeItem("I2", 41)
	h.wantDone("I2")
	h.clock.advance(10 * time.Minute)
	joinedAt := h.clock.Now()
	h.ok(h.eng.JoinPlannedRelease(ctx(), "pat", "", "REL1", "I2"))
	r := h.release("REL1")
	if len(r.Members) != 2 || r.Members[1].ItemID != "I2" || !r.Members[1].AfterStart || !r.Members[1].JoinedAt.Equal(joinedAt) || r.Members[0].AfterStart {
		t.Fatalf("members = %+v", r.Members)
	}
	if h.item("I2").PlannedRelease != "REL1" || h.slice("I2.1").PlannedRelease != "REL1" {
		t.Fatal("the joined item and its slice do not record the release")
	}
	view, _ := h.boardRelease("REL1")
	if got := view.Members[1]; !got.Deployed || got.Joined != "joined "+joinedAt.Format("2006-01-02 15:04 UTC")+", after the release started" {
		t.Fatalf("member view = %+v", got)
	}
	if _, err := h.eng.JoinPlannedRelease(ctx(), "pat", "", "REL1", "I2"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("joined twice: %v", err)
	}
}

func TestFailedHealthCheckPausesTheStep(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 50)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	if u := h.usage(); u.Release != 0 {
		t.Fatalf("an observing release holds %d Release slots", u.Release)
	}
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving {
		t.Fatalf("woke before the observation window passed: %s", r.Phase)
	}
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutChecking || !r.HoldsRelease || h.usage().Release != 1 {
		t.Fatalf("release = %s holds=%t usage=%d, want checking with a slot", r.Phase, r.HoldsRelease, h.usage().Release)
	}
	wrong := passedCheck
	wrong.Step = 2
	if _, err := h.eng.ReportRolloutStep(ctx(), "operator", "", "REL1", wrong); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("reported the wrong step: %v", err)
	}
	h.ok(h.eng.ReportRolloutStep(ctx(), "operator", "", "REL1", flow.RolloutReport{Step: 1, Outcome: "failed", Reason: "checkout errors doubled", Evidence: "https://example.com/dashboards/checkout"}))
	r := h.release("REL1")
	if r.Phase != flow.RolloutPaused || r.Step != 0 || r.HoldsRelease || h.usage().Release != 0 || r.Results[0].Outcome != "failed" || r.Results[0].Reason != "checkout errors doubled" {
		t.Fatalf("release = %+v, want step 1 paused with evidence and no slot", r)
	}
	h.clock.advance(24 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutPaused || r.Step != 0 {
		t.Fatal("a paused step advanced on its own")
	}
	view, _ := h.boardRelease("REL1")
	if view.Status.State != "failed" || !strings.Contains(view.Status.Line, "checkout errors doubled") || view.Status.Link != "https://example.com/dashboards/checkout" {
		t.Fatalf("board status = %+v", view.Status)
	}
	if _, err := h.eng.ResumeRollout(ctx(), "pat", "", "REL1", 1); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("a non-owner resumed: %v", err)
	}
	h.ok(h.eng.ResumeRollout(ctx(), "grace", "", "REL1", 1))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || r.Step != 0 || !r.WakeAt.Equal(h.clock.Now().Add(time.Hour)) {
		t.Fatalf("resumed release = %+v", r)
	}
}

func TestRolloutStepWaitsForAPersonAtConfiguredTiers(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{RolloutPersonTiers: new("2_and_3"), ClaimTiers: new("none")}))
	h.backlog(1)
	h.approvedItemAt("I1", 1, 2)
	h.mergeItem("I1", 60)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.rolloutThroughStep(1)
	r := h.release("REL1")
	if r.Phase != flow.RolloutPerson || r.Step != 0 {
		t.Fatalf("release = %s step %d, want waiting for a person after step 1", r.Phase, r.Step)
	}
	h.clock.advance(24 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if h.release("REL1").Phase != flow.RolloutPerson {
		t.Fatal("a person-gated step advanced on a timer")
	}
	if view, _ := h.boardRelease("REL1"); view.Status.State != "needs-person" || view.Signoff != "" {
		t.Fatalf("board view = %+v", view)
	}
	h.ok(h.eng.AdvanceRollout(ctx(), "grace", "", "REL1", 2))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || r.Step != 1 {
		t.Fatalf("advanced release = %s step %d", r.Phase, r.Step)
	}
}

func TestRolloutWaitsForAFreeReleaseSlot(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Release: intp(1)}))
	h.backlog(2)
	for index, id := range []string{"I1", "I2"} {
		h.approvedItemAt(id, 1, 1)
		h.mergeItem(id, 70+index)
	}
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I2"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Second", Owner: "grace", Hypothesis: "It helps.", Rollout: checkoutRollout}}))
	h.ok(h.eng.Tick(ctx()))
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if first, second := h.release("REL1"), h.release("REL2"); first.Phase != flow.RolloutChecking || second.Phase != flow.RolloutQueued {
		t.Fatalf("phases = %s, %s; want one checking and one queued", first.Phase, second.Phase)
	}
	report := passedCheck
	report.Step = 1
	h.ok(h.eng.ReportRolloutStep(ctx(), "operator", "", "REL1", report))
	h.ok(h.eng.Tick(ctx()))
	if first, second := h.release("REL1"), h.release("REL2"); first.HoldsRelease || second.Phase != flow.RolloutChecking || h.usage().Release != 1 {
		t.Fatalf("after REL1 passed: %s/%t, %s", first.Phase, first.HoldsRelease, second.Phase)
	}
}

func TestFlagCleanupIsFiledAfterTheSoak(t *testing.T) {
	h := newHarness(t, nil)
	soak := "48h"
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 80)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.rolloutThroughStep(3)
	rolledOut := h.release("REL1").RolledOutAt
	h.clock.advance(47 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if h.release("REL1").CleanupItem != "" {
		t.Fatal("cleanup filed before the soak passed")
	}
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	r := h.release("REL1")
	if r.CleanupItem == "" {
		t.Fatal("no cleanup filed after the soak")
	}
	cleanup := h.item(r.CleanupItem)
	if cleanup.Status != flow.ItemReady || cleanup.Workstream != "default" || cleanup.Owner != "grace" || cleanup.Ref != "REL1-flag-cleanup" ||
		cleanup.Title != "Remove flag new-checkout and the old path checkout/legacy_totals.go" ||
		!strings.Contains(cleanup.Intent, "reached everyone on "+rolledOut.UTC().Format(time.RFC3339)) || len(cleanup.Criteria) != 2 {
		t.Fatalf("cleanup item = %+v", cleanup)
	}
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	count := 0
	h.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if strings.HasSuffix(it.Ref, "flag-cleanup") {
				count++
			}
		}
	})
	if count != 1 {
		t.Fatalf("filed %d cleanup items, want 1", count)
	}
}

func TestReleaseWithoutRolloutGoesStraightToSignOff(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 90)
	h.sharedRelease(nil, "I1")
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseRolledOut {
		t.Fatalf("release = %s", r.Status)
	}
	h.clock.advance(30 * 24 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if h.release("REL1").CleanupItem != "" {
		t.Fatal("a release without a flag filed a cleanup")
	}
}

func TestPlanTagsItsSlicesToANewRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	choice := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Bulk archive", Owner: "linus", Hypothesis: "Admins archive without tickets.", Rollout: checkoutRollout}, Slices: []int{1, 3}}
	if _, err := h.eng.ProposeRelease(ctx(), "planner", "", "I1", flow.ReleaseChoice{}); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("an empty release choice was accepted: %v", err)
	}
	h.ok(h.eng.ProposeRelease(ctx(), "planner", "", "I1", choice))
	specs := []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: "Screen", Repo: "acme/app", Approvers: []string{"rev"}}}
	if _, err := h.eng.ProposePlan(ctx(), "planner", "", "I1", specs, ""); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("a plan without the tagged slice 3 was accepted: %v", err)
	}
	specs = append(specs, flow.SliceSpec{Title: "Audit", Repo: "acme/app", Approvers: []string{"rev"}})
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", specs, ""))
	var question string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Subject.ID == "I1" && f.Ask == flow.AskApprove && !f.Closed {
				question = f.Question
			}
		}
	})
	if !strings.Contains(question, `creates release "Bulk archive" owned by linus with slices 1, 3`) || !strings.Contains(question, "flag new-checkout: internal, 25%, everyone") {
		t.Fatalf("the plan ask does not show the release: %q", question)
	}
	if _, err := h.eng.ProposeRelease(ctx(), "planner", "", "I1", choice); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("a release was tagged after the plan was proposed: %v", err)
	}
	if h.item("I1").PlannedRelease != "" {
		t.Fatal("the release was created before the plan was approved")
	}
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(2)))
	r := h.release("REL1")
	if r.Owner != "linus" || r.PlannedIn != "plan" || r.HypothesisFrom != "I1" || len(r.Members) != 1 || fmt.Sprint(r.Members[0].SliceIDs) != "[I1.1 I1.3]" {
		t.Fatalf("release = %+v", r)
	}
	if h.item("I1").PlannedRelease != "REL1" || h.slice("I1.1").PlannedRelease != "REL1" || h.slice("I1.2").PlannedRelease != "" || h.slice("I1.3").PlannedRelease != "REL1" {
		t.Fatal("the item and its tagged slices do not record the release")
	}
	view, shown := h.boardRelease("REL1")
	if !shown || len(view.Members) != 2 || view.Members[0].ID != "I1.1" || view.Members[1].Title != "Audit" || view.PlannedIn != "Plan" {
		t.Fatalf("board view = %+v", view)
	}
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I2"))
	h.ok(h.eng.ProposeRelease(ctx(), "planner", "", "I2", flow.ReleaseChoice{Release: "REL1"}))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I2", specs[:1], ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I2", intp(1)))
	if r := h.release("REL1"); len(r.Members) != 2 || r.Members[1].ItemID != "I2" || r.Members[1].AfterStart {
		t.Fatalf("members = %+v", r.Members)
	}
}

func TestItemInNoReleaseFinishesAtDeploy(t *testing.T) {
	h := newHarness(t, nil)
	h.finishAt(flow.ReleaseFinishRelease)
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 95)
	h.wantDone("I1")
}

func TestReleaseSettingsValidation(t *testing.T) {
	h := newHarness(t, nil)
	for _, partial := range []flow.PartialReleaseSettings{
		{Finish: new("later")}, {RolloutPersonTiers: new("4")}, {CleanupSoak: new("soon")},
	} {
		if _, err := h.eng.SetReleaseSettings(ctx(), "operator", "", "default", partial); flow.CodeOf(err) != flow.CodeInvalid {
			t.Fatalf("%+v: %v", partial, err)
		}
	}
	for _, spec := range []flow.ReleaseSpec{
		{Owner: "grace", Hypothesis: "h"},
		{Name: "n", Owner: "grace", Hypothesis: "h", Rollout: &flow.ReleaseRollout{Flag: "f", OldPath: "p", Rollback: "r"}},
		{Name: "n", Owner: "grace", Hypothesis: "h", Rollout: &flow.ReleaseRollout{Flag: "f", OldPath: "p", Rollback: "r", Steps: []flow.RolloutStep{{Audience: "all", HealthCheck: "c", Observe: "forever"}}}},
		{Name: "n", Owner: "grace", Hypothesis: "h", PlannedIn: "review"},
	} {
		if err := spec.Validate(); flow.CodeOf(err) != flow.CodeInvalid {
			t.Fatalf("%+v: %v", spec, err)
		}
	}
}

func TestRolloutPlanMustEndWithEveryone(t *testing.T) {
	plan := func(audiences ...string) flow.ReleaseRollout {
		p := flow.ReleaseRollout{Flag: "f", OldPath: "p", Rollback: "r"}
		for _, audience := range audiences {
			p.Steps = append(p.Steps, flow.RolloutStep{Audience: audience, HealthCheck: "c", Observe: "1h"})
		}
		return p
	}
	for _, audiences := range [][]string{{"internal", "5%", "25%"}, {"internal"}, {"everyone", "25%"}, {"all"}, {"100"}} {
		err := plan(audiences...).Validate()
		last := audiences[len(audiences)-1]
		if flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), fmt.Sprintf("rollout step %d", len(audiences))) || !strings.Contains(err.Error(), fmt.Sprintf("%q", last)) {
			t.Fatalf("%v: %v", audiences, err)
		}
	}
	for _, audiences := range [][]string{{"internal", "25%", "everyone"}, {"everyone"}, {"5%", "100%"}, {"internal", " Everyone "}} {
		if err := plan(audiences...).Validate(); err != nil {
			t.Fatalf("%v: %v", audiences, err)
		}
	}
}

func TestReleasesWithAPartialLastStepAreRefused(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	partial := &flow.ReleaseRollout{Flag: "f", OldPath: "p", Rollback: "r", Steps: []flow.RolloutStep{
		{Audience: "internal", HealthCheck: "c", Observe: "1h"}, {Audience: "25%", HealthCheck: "c", Observe: "1h"},
	}}
	spec := flow.ReleaseSpec{Name: "n", Owner: "grace", Hypothesis: "h", Rollout: partial}
	if _, err := h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I1"}, ReleaseSpec: spec}); flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), `"25%"`) {
		t.Fatalf("create: %v", err)
	}
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I2"))
	if _, err := h.eng.ProposeRelease(ctx(), "planner", "", "I2", flow.ReleaseChoice{New: &spec}); flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), `"25%"`) {
		t.Fatalf("propose: %v", err)
	}
	released := 0
	h.eng.View(func(s *flow.State) { released = len(s.PlannedReleases) })
	if released != 0 || h.item("I2").ProposedRelease != nil {
		t.Fatal("a refused rollout plan left a release behind")
	}
}

func TestPlanRunProposesItsReleaseWithThePlan(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.backlog(1)
	claimed := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "planner-1", "", "I1"))
	claim, ok := flow.PlanClaimFrom(claimed)
	if !ok {
		t.Fatal("no plan claim")
	}
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	runCtx := flow.WithRunGrant(ctx(), grant)
	specs := []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}
	bad := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Smart replies", Owner: "margaret", Hypothesis: "Replies are faster."}, Slices: []int{2}}
	if _, err := h.eng.ProposeRunPlanWithRelease(runCtx, "planner", "", claim.RunID, "I1", specs, nil, &bad, false); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("a release tagging a missing slice was accepted: %v", err)
	}
	if h.item("I1").ProposedRelease != nil || len(h.item("I1").Proposal) != 0 {
		t.Fatal("a refused proposal left a release or plan behind")
	}
	choice := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Smart replies", Owner: "margaret", Hypothesis: "Replies are faster.", PlannedIn: "refine"}}
	h.ok(h.eng.ProposeRunPlanWithRelease(runCtx, "planner", "", claim.RunID, "I1", specs, nil, &choice, false))
	it := h.item("I1")
	if it.Status != flow.ItemExecuting || it.PlannedRelease != "REL1" || it.ProposedRelease != nil {
		t.Fatalf("item = %s in %q (proposed %+v); want the gate-approved plan in REL1", it.Status, it.PlannedRelease, it.ProposedRelease)
	}
	if r := h.release("REL1"); r.Owner != "margaret" || r.PlannedIn != "refine" || r.Members[0].ItemID != "I1" || h.slice("I1.1").PlannedRelease != "REL1" {
		t.Fatalf("release = %+v", r)
	}
}

func TestOnlyItemOwnersEnrollItemsDirectly(t *testing.T) {
	h := permissionHarness(t)
	spec := flow.ReleaseSpec{Name: "Team release", Owner: "sam", Hypothesis: "It helps."}
	before := h.eng.LastSeq()
	result, err := h.eng.CreatePlannedRelease(ctx(), "sam", "", flow.CreateReleaseRequest{Workstream: "team", Items: []string{"I1"}, ReleaseSpec: spec})
	h.wantForbiddenWrite(before, result, err)
	h.ok(h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "team", Items: []string{"I1"}, ReleaseSpec: spec}))
	if r := h.release("REL1"); r.PlannedIn != "refine" {
		t.Fatalf("a release created outside a plan records planned_in %q, want refine", r.PlannedIn)
	}
	before = h.eng.LastSeq()
	result, err = h.eng.JoinPlannedRelease(ctx(), "sam", "", "REL1", "I2")
	h.wantForbiddenWrite(before, result, err)
	h.ok(h.eng.JoinPlannedRelease(ctx(), "operator", "", "REL1", "I2"))
}

func TestDeclinedPlanDropsItsProposedRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposeRelease(ctx(), "planner", "", "I1", flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Gone", Owner: "grace", Hypothesis: "h"}}))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "not this release"))
	if h.item("I1").ProposedRelease != nil {
		t.Fatal("a declined plan kept its proposed release")
	}
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	if h.item("I1").PlannedRelease != "" {
		t.Fatal("the declined plan's release was created by a later plan")
	}
}

func TestSliceMemberFallsBackToItsItemWhenTaggedSlicesAreDropped(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposeRelease(ctx(), "planner", "", "I1", flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Partial", Owner: "grace", Hypothesis: "h"}, Slices: []int{2}}))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: "Screen", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	h.ok(h.eng.DropSlice(ctx(), "pat", "", "I1.2", "not needed"))
	h.mergeItem("I1", 15)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseRolledOut {
		t.Fatalf("release = %s; a member whose tagged slices were dropped never deployed", r.Status)
	}
	if view, _ := h.boardRelease("REL1"); len(view.Members) != 1 || view.Members[0].ID != "I1" || !view.Members[0].Deployed {
		t.Fatalf("members = %+v", view.Members)
	}
}

func TestUnreportedHealthCheckPausesAndFreesTheSlot(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 16)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutChecking || h.usage().Release != 1 {
		t.Fatalf("release = %s, usage %d", r.Phase, h.usage().Release)
	}
	h.clock.advance(h.cfg.StallTimeout)
	h.ok(h.eng.Tick(ctx()))
	r := h.release("REL1")
	if r.Phase != flow.RolloutPaused || r.HoldsRelease || h.usage().Release != 0 || len(r.Results) != 1 || r.Results[0].By != flow.SystemActor || !strings.Contains(r.Results[0].Reason, "no health check was reported") {
		t.Fatalf("release = %+v, usage %d", r, h.usage().Release)
	}
}

func TestSignOffDoesNotHandSlotsToItemsItFinishes(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Release: intp(1)}))
	h.backlog(3)
	h.approvedItemAt("I1", 1, 2)
	h.approvedItemAt("I2", 1, 2)
	h.approvedItemAt("I3", 1, 2)
	h.mergeItem("I1", 17)
	h.mergeItem("I2", 18)
	h.mergeItem("I3", 19)
	if a, b := h.item("I1"), h.item("I2"); !a.HoldsRelease || b.Status != flow.ItemAwaitingRelease || b.HoldsRelease {
		t.Fatalf("I1 = %s/%t, I2 = %s/%t; want I1 holding the only slot and I2 waiting", a.Status, a.HoldsRelease, b.Status, b.HoldsRelease)
	}
	h.sharedRelease(nil, "I1", "I2")
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "operator", "", "REL1", "", ""))
	for _, id := range []string{"I1", "I2"} {
		if it := h.item(id); it.Status != flow.ItemDone || it.HoldsRelease {
			t.Fatalf("%s = %s holds=%t after sign-off", id, it.Status, it.HoldsRelease)
		}
	}
	if it := h.item("I3"); it.Status != flow.ItemReleasing || !it.HoldsRelease || h.usage().Release != 1 {
		t.Fatalf("I3 = %s holds=%t usage=%d; want the item outside the release to take the freed slot", it.Status, it.HoldsRelease, h.usage().Release)
	}
	reloaded := h.reload()
	reloaded.View(func(s *flow.State) {
		if s.Items["I1"].HoldsRelease || s.Items["I2"].HoldsRelease || !s.Items["I3"].HoldsRelease {
			t.Fatal("replay put a slot back on a finished member")
		}
	})
}

func TestQueuedRolloutTakesTheNextFreedSlot(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Release: intp(1)}))
	h.backlog(3)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 21)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.approvedItemAt("I2", 1, 2)
	h.approvedItemAt("I3", 1, 2)
	h.mergeItem("I2", 22)
	h.mergeItem("I3", 23)
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r, it := h.release("REL1"), h.item("I2"); r.Phase != flow.RolloutQueued || !it.HoldsRelease {
		t.Fatalf("release = %s, I2 holds=%t; want the rollout queued behind I2", r.Phase, it.HoldsRelease)
	}
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I2"))
	r := h.release("REL1")
	if r.Phase != flow.RolloutChecking || !r.HoldsRelease || h.item("I3").HoldsRelease || h.usage().Release != 1 {
		t.Fatalf("release = %s holds=%t, I3 holds=%t, usage=%d; want the queued rollout to take the freed slot", r.Phase, r.HoldsRelease, h.item("I3").HoldsRelease, h.usage().Release)
	}
	report := passedCheck
	report.Step = 1
	h.ok(h.eng.ReportRolloutStep(ctx(), "grace", "", "REL1", report))
	if r, it := h.release("REL1"), h.item("I3"); r.HoldsRelease || !it.HoldsRelease || h.usage().Release != 1 {
		t.Fatalf("release holds=%t, I3 holds=%t, usage=%d; want the report to hand the slot to I3", r.HoldsRelease, it.HoldsRelease, h.usage().Release)
	}
}

func TestOnlyReleaseOwnersAndOperatorsReportHealthChecks(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 24)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	report := passedCheck
	report.Step = 1
	for _, actor := range []string{"pat", "release-runner"} {
		before := h.eng.LastSeq()
		result, err := h.eng.ReportRolloutStep(ctx(), actor, "", "REL1", report)
		h.wantForbiddenWrite(before, result, err)
	}
	if r := h.release("REL1"); r.Phase != flow.RolloutChecking || len(r.Results) != 0 {
		t.Fatalf("release = %s with %d results after refused reports", r.Phase, len(r.Results))
	}
	h.ok(h.eng.ReportRolloutStep(ctx(), "grace", "", "REL1", report))
	if r := h.release("REL1"); len(r.Results) != 1 || r.Results[0].By != "grace" {
		t.Fatalf("results = %+v", r.Results)
	}
}

func TestHealthCheckEvidenceIsAnHTTPURLWithoutCredentials(t *testing.T) {
	for _, evidence := range []string{"javascript:alert(1)", "https://user:secret@example.com/dash", "ftp://example.com/log", "/dashboards/checkout"} {
		for _, report := range []flow.RolloutReport{
			{Step: 1, Outcome: "passed", Summary: "ok", Evidence: evidence},
			{Step: 1, Outcome: "failed", Reason: "errors doubled", Evidence: evidence},
		} {
			if err := report.Validate(); flow.CodeOf(err) != flow.CodeInvalid {
				t.Fatalf("%s evidence %q: %v", report.Outcome, evidence, err)
			}
		}
	}
	for _, report := range []flow.RolloutReport{
		{Step: 1, Outcome: "failed", Reason: "errors doubled"},
		{Step: 1, Outcome: "failed", Reason: "errors doubled", Evidence: "https://example.com/dash"},
	} {
		if err := report.Validate(); err != nil {
			t.Fatalf("%+v: %v", report, err)
		}
	}
}

func TestSignOffDoesNotFinishAnItemInItsOwnReleaseForANonOwner(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	h.approvedItemAt("I1", 1, 2)
	h.approvedItemAt("I2", 1, 2)
	h.mergeItem("I1", 17)
	h.mergeItem("I2", 18)
	if it := h.item("I1"); it.Status != flow.ItemReleasing || !it.HoldsRelease {
		t.Fatalf("I1 = %s holds=%t; want it in its own Release", it.Status, it.HoldsRelease)
	}
	h.sharedRelease(nil, "I1", "I2")
	h.ok(h.eng.Tick(ctx()))
	before := h.eng.LastSeq()
	result, err := h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", "")
	h.wantForbiddenWrite(before, result, err)
	if !strings.Contains(err.Error(), "I1") || !strings.Contains(err.Error(), "I2") {
		t.Fatalf("the refusal does not name the members the release owner may not finish: %v", err)
	}
	for _, id := range []string{"I1", "I2"} {
		if it := h.item(id); it.Status == flow.ItemDone {
			t.Fatalf("%s was finished by a release owner who is not authorised to finish it", id)
		}
	}
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I1"))
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I2"))
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", ""))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseDone {
		t.Fatalf("release = %s, want done", r.Status)
	}
}

func TestDirectEnrolmentDoesNotDiscardAProposedRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	h.sharedRelease(nil, "I2")
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	choice := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Bulk archive", Owner: "linus", Hypothesis: "Admins archive without tickets."}}
	h.ok(h.eng.ProposeRelease(ctx(), "planner", "", "I1", choice))
	before := h.eng.LastSeq()
	_, err := h.eng.JoinPlannedRelease(ctx(), "pat", "", "REL1", "I1")
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I1"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Direct", Owner: "grace", Hypothesis: "h"}})
	wantCode(t, err, flow.CodeConflict)
	if !strings.Contains(err.Error(), "proposed release") || h.eng.LastSeq() != before {
		t.Fatalf("err = %v, seq %d -> %d", err, before, h.eng.LastSeq())
	}
	if it := h.item("I1"); it.ProposedRelease == nil || it.PlannedRelease != "" {
		t.Fatalf("I1 = %+v; want its proposed release kept and no direct membership", it)
	}
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	if it := h.item("I1"); it.PlannedRelease != "REL2" {
		t.Fatalf("I1 is in release %q; want the approved proposal to create REL2", it.PlannedRelease)
	}
}

func TestSwitchingToFinishAtReleaseDoesNotWedgeAMemberInItsOwnRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	h.approvedItemAt("I1", 1, 2)
	h.approvedItemAt("I2", 1, 2)
	h.mergeItem("I1", 17)
	if it := h.item("I1"); it.Status != flow.ItemReleasing || !it.HoldsRelease {
		t.Fatalf("I1 = %s holds=%t; want it in its own Release", it.Status, it.HoldsRelease)
	}
	h.sharedRelease(nil, "I1", "I2")
	h.finishAt(flow.ReleaseFinishRelease)
	h.mergeItem("I2", 18)
	if it := h.item("I2"); it.Status != flow.ItemAwaitingRelease || it.HoldsRelease {
		t.Fatalf("I2 = %s holds=%t; want a member that had not reached Release to wait for sign-off", it.Status, it.HoldsRelease)
	}
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I1"))
	h.wantDone("I1")
	if h.item("I1").HoldsRelease || h.usage().Release != 0 {
		t.Fatalf("I1 still holds a Release slot: usage %d", h.usage().Release)
	}
	if _, err := h.eng.ReleaseDone(ctx(), "pat", "", "I2"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("a member that has not reached Release was finished by hand: %v", err)
	}
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", ""))
	h.wantDone("I2")
}

func (h *harness) itemCount() int {
	n := 0
	h.eng.View(func(s *flow.State) { n = len(s.Items) })
	return n
}

func (h *harness) openFlagQuestion(itemID string, ask flow.AskType) string {
	h.t.Helper()
	var question string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Subject.ID == itemID && f.Ask == ask && !f.Closed {
				question = f.Question
			}
		}
	})
	return question
}

func TestSentBackPlanCanBeReproposedWithItsRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	specs := []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}
	choice := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Bulk archive", Owner: "linus", Hypothesis: "Admins archive without tickets."}}
	h.ok(h.eng.ProposePlanWithRelease(ctx(), "planner", "", "I1", specs, nil, "", &choice))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	if r := h.release("REL1"); len(r.Members) != 1 || !r.Members[0].ViaPlan {
		t.Fatalf("release = %+v; want I1 joined through its plan", r)
	}
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "rethink it"))
	if it, r := h.item("I1"), h.release("REL1"); it.PlannedRelease != "" || it.ProposedRelease != nil || len(r.Members) != 0 {
		t.Fatalf("after send-back item in %q (proposed %+v), release members %+v; want the plan's membership withdrawn", it.PlannedRelease, it.ProposedRelease, r.Members)
	}
	h.ok(h.eng.ProposePlanWithRelease(ctx(), "planner", "", "I1", specs, nil, "", &flow.ReleaseChoice{Release: "REL1"}))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	if it, r := h.item("I1"), h.release("REL1"); it.PlannedRelease != "REL1" || len(r.Members) != 1 || h.slice("I1.1").PlannedRelease != "REL1" {
		t.Fatalf("re-proposed plan: item in %q, members %+v", it.PlannedRelease, r.Members)
	}

	h.sharedRelease(nil, "I2")
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I2"))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I2", specs, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I2", intp(1)))
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I2", "rethink it"))
	if it := h.item("I2"); it.PlannedRelease != "REL2" {
		t.Fatalf("a send-back removed a direct membership: I2 in %q", it.PlannedRelease)
	}
}

func TestPlanApprovedAfterItsReleaseStartedCanJoinAnother(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	h.approvedItemAt("I1", 1, 1)
	h.sharedRelease(nil, "I1")
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I2"))
	h.ok(h.eng.ProposeRelease(ctx(), "planner", "", "I2", flow.ReleaseChoice{Release: "REL1"}))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I2", []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.mergeItem("I1", 40)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseRolledOut {
		t.Fatalf("REL1 = %s, want it started", r.Status)
	}
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I2", intp(1)))
	if it := h.item("I2"); it.Status != flow.ItemExecuting || it.PlannedRelease != "" || it.ProposedRelease != nil {
		t.Fatalf("I2 = %s in %q (proposed %+v); want approved, outside REL1, with no proposed release left", it.Status, it.PlannedRelease, it.ProposedRelease)
	}
	h.ok(h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I2"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Later", Owner: "grace", Hypothesis: "h"}}))
	if it := h.item("I2"); it.PlannedRelease != "REL2" {
		t.Fatalf("I2 is in %q; want it added to REL2", it.PlannedRelease)
	}
}

func TestPlanGateLeavesAReleaseItsProposerCannotEnrollToTheOwner(t *testing.T) {
	h := permissionHarness(t)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "team", flow.PlanGate{Approval: "never"}))
	claimed := h.ok(h.eng.ClaimPlan(ctx(), "sam", "", "planner", "team", "I2"))
	claim, _ := flow.PlanClaimFrom(claimed)
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	specs := []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}
	choice := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Sam's release", Owner: "sam", Hypothesis: "It helps."}}
	h.ok(h.eng.ProposeRunPlanWithRelease(flow.WithRunGrant(ctx(), grant), "sam", "", claim.RunID, "I2", specs, nil, &choice, false))
	if it := h.item("I2"); it.Status != flow.ItemPlanning || it.AutoApproval != nil || it.PlannedRelease != "" || it.ProposedRelease == nil {
		t.Fatalf("I2 = %s auto=%+v in %q; want the plan waiting for its owner with the release still proposed", it.Status, it.AutoApproval, it.PlannedRelease)
	}
	if question := h.openFlagQuestion("I2", flow.AskApprove); !strings.Contains(question, `creates release "Sam's release" owned by sam`) {
		t.Fatalf("the approval ask does not show the release: %q", question)
	}
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I2", nil))
	if r := h.release("REL1"); r.Owner != "sam" || h.item("I2").PlannedRelease != "REL1" {
		t.Fatalf("release = %+v after the owner approved", r)
	}
}

func TestPlanGateNoticeDescribesTheRelease(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.backlog(1)
	claimed := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "planner-1", "", "I1"))
	claim, _ := flow.PlanClaimFrom(claimed)
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	choice := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Smart replies", Owner: "margaret", Hypothesis: "Replies are faster."}}
	h.ok(h.eng.ProposeRunPlanWithRelease(flow.WithRunGrant(ctx(), grant), "planner", "", claim.RunID, "I1",
		[]flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, &choice, false))
	if notice := h.openFlagQuestion("I1", flow.AskVerify); !strings.Contains(notice, `The approval created release "Smart replies" owned by margaret with every slice`) {
		t.Fatalf("the plan gate notice does not show the release: %q", notice)
	}
}

func TestStartedReleaseWithEveryMemberDroppedIsAbandoned(t *testing.T) {
	h := newHarness(t, nil)
	flag, _ := h.failedRelease("")
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutChecking || !r.HoldsRelease {
		t.Fatalf("REL1 = %s %s holds=%t; want it checking with a slot", r.Status, r.Phase, r.HoldsRelease)
	}
	h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", flag, flow.ReleaseChoiceDrop, "not needed"))
	h.ok(h.eng.Tick(ctx()))
	r := h.release("REL1")
	if r.Status != flow.PlannedReleaseAbandoned || r.HoldsRelease || r.Phase != "" || h.usage().Release != 0 {
		t.Fatalf("REL1 = %s %s holds=%t, release usage %d; want it abandoned without a slot", r.Status, r.Phase, r.HoldsRelease, h.usage().Release)
	}
	items := h.itemCount()
	for range 3 {
		h.clock.advance(8 * 24 * time.Hour)
		h.ok(h.eng.Tick(ctx()))
	}
	if after := h.release("REL1"); after.Status != flow.PlannedReleaseAbandoned || len(after.Results) != 0 || after.CleanupItem != "" || h.itemCount() != items {
		t.Fatalf("an abandoned release kept running: %+v", after)
	}
	h.backlog(2)
	h.approvedItemAt("I2", 1, 1)
	h.mergeItem("I2", 41)
	if _, err := h.eng.JoinPlannedRelease(ctx(), "pat", "", "REL1", "I2"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("joining an abandoned release: %v", err)
	}
	if _, shown := h.boardRelease("REL1"); shown {
		t.Fatal("an abandoned release is on the board")
	}
}

func (h *harness) deployOn() {
	h.t.Helper()
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
}

func (h *harness) reportDeploy(result flow.DeployResult) {
	h.t.Helper()
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, err := h.eng.RunGrant(claim.RunToken)
	if err != nil {
		h.t.Fatal(err)
	}
	h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, result, false))
}

var deployedBuild = flow.DeployResult{Verdict: flow.VerdictDone, Summary: "Build 41 is healthy", Evidence: []string{"https://example.com/pipelines/41"}}

func TestReleaseWaitsForEveryMemberToFinishDeploying(t *testing.T) {
	h := newHarness(t, nil)
	h.deployOn()
	h.backlog(2)
	h.approvedItemAt("I1", 1, 1)
	h.approvedItemAt("I2", 1, 1)
	h.sharedRelease(nil, "I1", "I2")
	h.mergeItem("I1", 50)
	h.mergeItem("I2", 51)
	for _, id := range []string{"I1", "I2"} {
		if got := h.itemStatus(id); got != flow.ItemDeploying {
			t.Fatalf("%s is %s, want deploying", id, got)
		}
	}
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleasePlanned {
		t.Fatalf("release = %s while its members are deploying", r.Status)
	}
	if view, _ := h.boardRelease("REL1"); view.Members[0].Deployed || view.Members[0].Stage != "Deploy" {
		t.Fatalf("a deploying member shows as %+v", view.Members[0])
	}
	h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Build 41 failed its smoke test"})
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleasePlanned {
		t.Fatalf("release = %s after its build failed to deploy", r.Status)
	}
	h.ok(h.eng.RecordDeploy(ctx(), "operator", "", "I1", "", ""))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleasePlanned {
		t.Fatalf("release = %s with I2 still deploying", r.Status)
	}
	h.ok(h.eng.RecordDeploy(ctx(), "operator", "", "I2", "", ""))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseRolledOut {
		t.Fatalf("release = %s once every member deployed", r.Status)
	}
}

func TestFinishAtReleaseSendsMembersThroughDeploy(t *testing.T) {
	h := newHarness(t, nil)
	h.finishAt(flow.ReleaseFinishRelease)
	h.deployOn()
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.sharedRelease(nil, "I1")
	h.mergeItem("I1", 52)
	if got := h.itemStatus("I1"); got != flow.ItemDeploying {
		t.Fatalf("I1 is %s, want deploying before it waits on its release", got)
	}
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleasePlanned {
		t.Fatalf("release = %s while I1 is deploying", r.Status)
	}
	if _, err := h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", ""); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("sign-off while a member is deploying: %v", err)
	}
	h.reportDeploy(deployedBuild)
	if it := h.item("I1"); it.Status != flow.ItemAwaitingRelease || it.DeployRunID != "" || it.HoldsRelease {
		t.Fatalf("I1 = %s run %q holds=%t; want it waiting on REL1 after deploying", it.Status, it.DeployRunID, it.HoldsRelease)
	}
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseRolledOut {
		t.Fatalf("release = %s once I1 deployed", r.Status)
	}
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", ""))
	h.wantDone("I1")
}

func TestReleaseOwnerMustBeAbleToActInTheWorkstream(t *testing.T) {
	h := permissionHarness(t)
	for _, owner := range []string{"visitor", "lee"} {
		spec := flow.ReleaseSpec{Name: "Team release", Owner: owner, Hypothesis: "It helps."}
		_, err := h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "team", Items: []string{"I1"}, ReleaseSpec: spec})
		wantCode(t, err, flow.CodeInvalid)
	}
	claimed := h.ok(h.eng.ClaimPlan(ctx(), "sam", "", "planner", "team", "I2"))
	claim, _ := flow.PlanClaimFrom(claimed)
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	choice := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Visitor release", Owner: "visitor", Hypothesis: "It helps."}}
	_, err = h.eng.ProposeRunRelease(flow.WithRunGrant(ctx(), grant), "sam", "", claim.RunID, choice)
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "team", Items: []string{"I1"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Team release", Owner: "sam", Hypothesis: "It helps."}}))
}
