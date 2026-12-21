package flow_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func dependentsHarness(t *testing.T, on bool, tier int, autoTiers []int, after ...[]int) *harness {
	t.Helper()
	h := newHarness(t, func(c *flow.Config) { c.ApprovalVerifier = approvalVerifierFunc(verifiedApproval) })
	h.backlog(1)
	var specs []flow.SliceSpec
	for i, deps := range after {
		specs = append(specs, flow.SliceSpec{Title: fmt.Sprintf("slice %d", i+1), Repo: "acme/app", Approvers: []string{"rev"}, After: deps})
	}
	h.ok(h.eng.StartPlan(ctx(), "planner", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", specs, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", &tier))
	settings := flow.PartialMergeSettings{AutoTiers: &autoTiers}
	if on {
		settings.LandBeforeDependents = new(true)
	}
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", settings))
	return h
}

func (h *harness) approveNext(want string, number int) {
	h.t.Helper()
	claim := h.claim("runner")
	if claim.SliceID != want {
		h.t.Fatalf("claimed %s, want %s", claim.SliceID, want)
	}
	head := "head-" + want
	h.ok(h.eng.Submit(ctx(), "runner", "", claim.RunID, "metronome/"+want))
	h.ok(h.eng.PROpened(ctx(), "github", "", want, "acme/app", number, head))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", want, head, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", want))
	h.ok(h.eng.PRApprovedWith(ctx(), "github", "", want, head, "rev", "User", true))
}

func (h *harness) mergeAsked(id string) bool {
	h.t.Helper()
	readyHold(h, id)
	ask := projected(h, id).MergeAsk
	return ask != nil && !ask.Closed
}

func (h *harness) wantUnclaimable() {
	h.t.Helper()
	if r, err := h.eng.Claim(ctx(), "runner", "", "runner", "", ""); err == nil {
		if c, ok := flow.ClaimFrom(r); ok {
			h.t.Fatalf("claimed %s while it waits on an unmerged sibling", c.SliceID)
		}
	}
}

func TestDependentSiblingBlocksMergeAskByDefault(t *testing.T) {
	h := dependentsHarness(t, false, 1, []int{}, nil, []int{1})
	h.approveNext("I1.1", 11)
	h.wantUnclaimable()
	if h.mergeAsked("I1.1") {
		t.Fatal("merge ask raised with the setting off")
	}
	if got := projected(h, "I1.1"); got.AutoMergeHold != nil {
		t.Fatal("auto-merge hold started with the setting off", got)
	}
	identicalReplay(h, "I1.1")
	if h.mergeAsked("I1.1") {
		t.Fatal("merge ask raised after replay")
	}
}

func TestLandBeforeDependentsRaisesAsksInOrder(t *testing.T) {
	h := dependentsHarness(t, true, 1, []int{}, nil, []int{1})
	h.approveNext("I1.1", 11)
	if !h.mergeAsked("I1.1") {
		t.Fatal("no merge ask for the first slice")
	}
	h.wantUnclaimable()
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	h.approveNext("I1.2", 12)
	if !h.mergeAsked("I1.2") {
		t.Fatal("no merge ask for the dependent slice")
	}
	identicalReplay(h, "I1.2")
}

func TestLandBeforeDependentsFollowsAChain(t *testing.T) {
	h := dependentsHarness(t, true, 1, []int{}, nil, []int{1}, []int{2})
	for i, id := range []string{"I1.1", "I1.2", "I1.3"} {
		h.approveNext(id, 11+i)
		if !h.mergeAsked(id) {
			t.Fatalf("no merge ask for %s", id)
		}
		h.wantUnclaimable()
		h.ok(h.eng.PRMerged(ctx(), "github", "", id, "pat"))
	}
	h.wantDone("I1")
}

func TestLandBeforeDependentsStillWaitsForIndependentSiblings(t *testing.T) {
	h := dependentsHarness(t, true, 1, []int{}, nil, nil, []int{1})
	h.approveNext("I1.1", 11)
	if h.mergeAsked("I1.1") {
		t.Fatal("independent unapproved sibling did not block the merge ask")
	}
	h.approveNext("I1.2", 12)
	if !h.mergeAsked("I1.1") {
		t.Fatal("approved independent sibling still blocks")
	}
	if h.mergeAsked("I1.2") {
		t.Fatal("a sibling that does not wait on I1.2 stopped blocking it")
	}
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	h.approveNext("I1.3", 13)
	if !h.mergeAsked("I1.2") {
		t.Fatal("no merge ask once every remaining sibling is approved")
	}
}

func TestLandBeforeDependentsKeepsReleaseGatedItemsWaiting(t *testing.T) {
	h := dependentsHarness(t, true, 2, []int{}, nil, []int{1})
	h.approveNext("I1.1", 11)
	if h.mergeAsked("I1.1") {
		t.Fatal("release-gated item raised a merge ask before every slice was approved")
	}
}

func TestLandBeforeDependentsStartsAutoMergeHold(t *testing.T) {
	h := dependentsHarness(t, true, 1, []int{1}, nil, []int{1})
	h.approveNext("I1.1", 11)
	got := projected(h, "I1.1")
	if got.AutoMergeHold != nil {
		t.Fatal("hold started before readiness", got)
	}
	wantEventTypes(t, readyHold(h, "I1.1"), flow.EvAutoMergeHoldStarted, flow.EvFlagRaised)
	got = projected(h, "I1.1")
	if got.AutoMergeHold == nil || got.MergeAsk != nil || len(got.AutoMergeHold.Approvals) != 1 || !got.AutoMergeHold.Policy.LandBeforeDependents {
		t.Fatal(got)
	}
	identicalReplay(h, "I1.1")
}

func TestLandBeforeDependentsKeepsSingleRepositoryRule(t *testing.T) {
	h := newHarness(t, func(c *flow.Config) { c.ApprovalVerifier = approvalVerifierFunc(verifiedApproval) })
	h.backlog(1)
	tier := 1
	h.ok(h.eng.StartPlan(ctx(), "planner", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", []flow.SliceSpec{
		{Title: "first", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "second", Repo: "acme/other", Approvers: []string{"rev"}},
		{Title: "third", Repo: "acme/other", Approvers: []string{"rev"}, After: []int{1}},
	}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", &tier))
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{AutoTiers: new([]int{1}), LandBeforeDependents: new(true)}))
	for i, id := range []string{"I1.1", "I1.2"} {
		claim := h.claim("runner")
		repo := []string{"acme/app", "acme/other"}[i]
		head := "head-" + id
		h.ok(h.eng.Submit(ctx(), "runner", "", claim.RunID, "metronome/"+id))
		h.ok(h.eng.PROpened(ctx(), "github", "", id, repo, 11+i, head))
		h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, true))
		h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
		h.ok(h.eng.PRApprovedWith(ctx(), "github", "", id, head, "rev", "User", true))
	}
	readyHold(h, "I1.1")
	if got := projected(h, "I1.1"); got.AutoMergeHold != nil || got.MergeAsk == nil {
		t.Fatal("an unmerged foreign-repository sibling must still force a manual merge ask", got)
	}
}

func TestDependentHoldReasonIsAlwaysReported(t *testing.T) {
	for _, on := range []bool{false, true} {
		h := dependentsHarness(t, on, 1, []int{}, nil, []int{1})
		h.approveNext("I1.1", 11)
		h.mergeAsked("I1.1")
		if !on {
			continue
		}
		h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{LandBeforeDependents: new(false)}))
		if h.mergeAsked("I1.1") {
			t.Fatal("ask stayed open after the setting was turned off")
		}
		var answer string
		h.eng.View(func(s *flow.State) {
			for _, f := range s.Flags {
				if f.Subject.ID == "I1.1" && f.Ask == flow.AskMerge {
					answer = f.Answer
				}
			}
		})
		if !strings.Contains(answer, "waiting on a sibling that depends on this slice (I1.2)") {
			t.Fatalf("closed ask answer = %q", answer)
		}
	}
}

func TestLandBeforeDependentsSettingAndInherit(t *testing.T) {
	h := newHarness(t, nil)
	if flow.DefaultMergeSettings().LandBeforeDependents || workstreamView(h.eng, "default").Merge.LandBeforeDependents {
		t.Fatal("setting is on by default")
	}
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{LandBeforeDependents: new(true)}))
	if result := h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{LandBeforeDependents: new(true)})); len(result.Events) != 0 {
		t.Fatal("unchanged setting emitted events")
	}
	view := workstreamView(h.eng, "default")
	if !view.Merge.LandBeforeDependents || view.Sources["merge.land_before_dependents"] != flow.SettingSourceWorkstream {
		t.Fatal(view.Merge, view.Sources)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"merge.land_before_dependents"}))
	view = workstreamView(h.eng, "default")
	if view.Merge.LandBeforeDependents || view.Sources["merge.land_before_dependents"] != flow.SettingSourceBuiltIn {
		t.Fatal(view.Merge, view.Sources)
	}
	reloaded := h.reload()
	var on bool
	reloaded.View(func(s *flow.State) { on = s.Workstreams["default"].MergeSettings().LandBeforeDependents })
	if on {
		t.Fatal("replay restored a cleared setting")
	}
}

func sliceGateDependentsHarness(t *testing.T, on bool) *harness {
	t.Helper()
	h := dependentsHarness(t, on, 2, []int{}, nil, []int{1})
	h.setSliceGate(true)
	return h
}

func TestLandBeforeDependentsReleaseGatedUnderSliceGate(t *testing.T) {
	h := sliceGateDependentsHarness(t, true)
	h.approveNext("I1.1", 11)
	if !h.mergeAsked("I1.1") {
		t.Fatal("no merge ask for the first slice of a release-gated item under the slice gate", flow.MergeReadinessBlocker(h.eng, "I1.1"))
	}
	if h.slice("I1.2").Status == flow.SliceApproved {
		t.Fatal(h.slice("I1.2"))
	}
	if !h.item("I1").HoldsRelease || h.releaseUsage() != 1 {
		t.Fatal(h.item("I1"), h.usage())
	}
	identicalReplay(h, "I1.1")
}

func TestLandBeforeDependentsReleaseGatedWaitsForReleaseSlot(t *testing.T) {
	h := newHarness(t, func(c *flow.Config) { c.ApprovalVerifier = approvalVerifierFunc(verifiedApproval) })
	h.backlog(2)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialLimits{Release: intp(1)}))
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{AutoTiers: new([]int{}), LandBeforeDependents: new(true)}))
	h.setSliceGate(true)
	h.planGated("I2", 2, []flow.SliceSpec{{Title: "other", Repo: "acme/app", Approvers: []string{"rev"}}})
	h.approveNext("I2.1", 21)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I2.1", "pat"))
	if !h.item("I2").HoldsRelease || h.releaseUsage() != 1 {
		t.Fatal(h.item("I2"), h.usage())
	}
	h.planGated("I1", 2, []flow.SliceSpec{
		{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "slice 2", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{1}},
	})
	h.approveNext("I1.1", 11)
	if reason := flow.MergeReadinessBlocker(h.eng, "I1.1"); reason != "no longer ready: waiting for a release slot" {
		t.Fatal(reason)
	}
	if h.mergeAsked("I1.1") || h.item("I1").HoldsRelease {
		t.Fatal("merge ask raised without a Release slot", h.item("I1"))
	}
	identicalReplay(h, "I1.1")
}

func TestLandBeforeDependentsOffKeepsReleaseGatedItemsWaitingUnderSliceGate(t *testing.T) {
	h := sliceGateDependentsHarness(t, false)
	h.approveNext("I1.1", 11)
	if h.mergeAsked("I1.1") {
		t.Fatal("merge ask raised with land_before_dependents off")
	}
	if reason := flow.MergeReadinessBlocker(h.eng, "I1.1"); reason != "no longer ready: waiting on a sibling that depends on this slice (I1.2)" {
		t.Fatal(reason)
	}
	identicalReplay(h, "I1.1")
}

func TestLandBeforeDependentsReleaseGatedEarlyMergeStillReleases(t *testing.T) {
	h := sliceGateDependentsHarness(t, true)
	h.approveNext("I1.1", 11)
	if !h.mergeAsked("I1.1") {
		t.Fatal("no merge ask for the first slice")
	}
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	if !h.item("I1").HoldsRelease || h.releaseUsage() != 1 {
		t.Fatal(h.item("I1"), h.usage())
	}
	h.approveNext("I1.2", 12)
	if !h.item("I1").HoldsRelease || h.releaseUsage() != 1 {
		t.Fatal(h.item("I1"), h.usage())
	}
	if !h.mergeAsked("I1.2") {
		t.Fatal("no merge ask for the dependent slice", flow.MergeReadinessBlocker(h.eng, "I1.2"))
	}
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.2", "pat"))
	if it := h.item("I1"); it.Status == flow.ItemDone || !it.HoldsRelease {
		t.Fatal("item finished without Release", it)
	}
	claim, scoped := h.claimSliceRelease("I1")
	var run flow.Run
	h.eng.View(func(s *flow.State) { run = *s.Runs[claim.RunID] })
	if claim.ItemID != "I1" || run.Stage != "release" || run.ReleaseSlice != "" {
		t.Fatal(claim, run)
	}
	h.ok(h.eng.ReportRelease(scoped, "pat", "", claim.RunID, released))
	if it := h.item("I1"); it.ReleaseAttempts != 1 || it.LastReleaseRun != claim.RunID {
		t.Fatal(it)
	}
	identicalReplay(h, "I1.2")
}

// withdrawalSlotHarness holds a release-gated item with both settings on whose approved I1.2 holds the Release slot.
func withdrawalSlotHarness(t *testing.T) *harness {
	t.Helper()
	h := dependentsHarness(t, true, 2, []int{}, nil, nil, []int{2})
	h.setSliceGate(true)
	h.approveNext("I1.1", 11)
	h.approveNext("I1.2", 12)
	if it := h.item("I1"); !it.HoldsRelease || !it.SliceReleaseSlot {
		t.Fatal(it)
	}
	return h
}

func (h *harness) withdrawApproval(id string, number int) {
	h.t.Helper()
	sl, decision := h.slice(id), "REVIEW_REQUIRED"
	h.ok(h.eng.PRApprovalWithdrawn(ctx(), "github", "", id, "acme/app", number, sl.PR.HeadSHA, sl.Version, &decision))
}

// reloadWithFirstSliceAfterSecond rewrites the log so I1.1 waits on I1.2, leaving I1.2 landing ahead once I1.1 loses its approval.
func (h *harness) reloadWithFirstSliceAfterSecond() {
	h.t.Helper()
	events, err := h.store.Load(ctx())
	if err != nil {
		h.t.Fatal(err)
	}
	for i := range events {
		if events[i].Type != flow.EvPlanProposed {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(events[i].Data, &data); err != nil {
			h.t.Fatal(err)
		}
		data["slices"].([]any)[0].(map[string]any)["after"] = []int{2}
		events[i].Data, _ = json.Marshal(data)
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
}

func TestLandBeforeDependentsOldWithdrawalReplaysRecordedReleaseSlot(t *testing.T) {
	h := withdrawalSlotHarness(t)
	h.withdrawApproval("I1.1", 11)
	h.reloadWithFirstSliceAfterSecond()
	if it := h.item("I1"); it.HoldsRelease || it.SliceReleaseSlot {
		t.Fatalf("old withdrawal replayed a different Release slot holder: holds_release=%v slice_release_slot=%v", it.HoldsRelease, it.SliceReleaseSlot)
	}
}

func TestLandBeforeDependentsWithdrawalRecordsKeptReleaseSlot(t *testing.T) {
	h := withdrawalSlotHarness(t)
	h.reloadWithFirstSliceAfterSecond()
	h.withdrawApproval("I1.1", 11)
	if it := h.item("I1"); !it.HoldsRelease || !it.SliceReleaseSlot || h.releaseUsage() != 1 {
		t.Fatal(it, h.usage())
	}
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	last := ""
	for _, e := range events {
		if e.Type == flow.EvApprovalWithdrawn {
			last = string(e.Data)
		}
	}
	if !strings.Contains(last, `"keeps_release_slot":true`) {
		t.Fatalf("withdrawal did not record the kept Release slot: %s", last)
	}
	identicalReplay(h, "I1.1")
}

func TestLandBeforeDependentsWithdrawalOmitsReleaseSlotWhenRulesAgree(t *testing.T) {
	h := withdrawalSlotHarness(t)
	h.withdrawApproval("I1.1", 11)
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == flow.EvApprovalWithdrawn && strings.Contains(string(e.Data), "keeps_release_slot") {
			t.Fatalf("withdrawal recorded a decision the old rule already makes: %s", e.Data)
		}
	}
	identicalReplay(h, "I1.1")
}

func TestLandBeforeDependentsWithdrawalFreesReleaseSlotForWaitingItem(t *testing.T) {
	for name, withdraw := range map[string]func(h *harness){
		"review required": func(h *harness) { h.withdrawApproval("I1.1", 11) },
		"new head":        func(h *harness) { h.ok(h.eng.PROpened(ctx(), "github", "", "I1.1", "acme/app", 11, "head-I1.1-next")) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(c *flow.Config) { c.ApprovalVerifier = approvalVerifierFunc(verifiedApproval) })
			h.backlog(2)
			h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialLimits{Release: intp(1)}))
			h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{AutoTiers: new([]int{}), LandBeforeDependents: new(true)}))
			h.setSliceGate(true)
			h.planGated("I1", 2, []flow.SliceSpec{
				{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}},
				{Title: "slice 2", Repo: "acme/app", Approvers: []string{"rev"}},
				{Title: "slice 3", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{2}},
			})
			h.approveNext("I1.1", 11)
			h.approveNext("I1.2", 12)
			h.planGated("I2", 2, []flow.SliceSpec{{Title: "other", Repo: "acme/app", Approvers: []string{"rev"}}})
			h.approveNext("I2.1", 21)
			if it := h.item("I1"); !it.HoldsRelease || h.item("I2").HoldsRelease || h.releaseUsage() != 1 {
				t.Fatal(it, h.item("I2"), h.usage())
			}
			withdraw(h)
			if it := h.item("I1"); it.HoldsRelease || it.SliceReleaseSlot {
				t.Fatalf("I1 kept the Release slot: holds_release=%v slice_release_slot=%v", it.HoldsRelease, it.SliceReleaseSlot)
			}
			if it := h.item("I2"); !it.HoldsRelease || h.releaseUsage() != 1 {
				t.Fatalf("waiting I2 did not take the freed Release slot: holds_release=%v usage=%+v", it.HoldsRelease, h.usage())
			}
			identicalReplay(h, "I1.1")
		})
	}
}
