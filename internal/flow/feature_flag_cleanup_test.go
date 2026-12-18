package flow_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func createFlagProvider(t *testing.T, environments ...string) *featureFlagProvider {
	t.Helper()
	return newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Create: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &environments, Confirm: new(false)},
		Read:   flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceMerged), Environments: &[]string{"production"}},
	})
}

func (p *featureFlagProvider) cleanupItems() []flow.Item {
	var out []flow.Item
	p.h.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if len(it.Labels) == 1 && it.Labels[0] == "flag-cleanup" {
				out = append(out, *it)
			}
		}
	})
	return out
}

func (p *featureFlagProvider) events(kind string) int {
	count := 0
	for _, event := range p.h.eng.EventsAfter(0, 100000) {
		if event.Type == kind {
			count++
		}
	}
	return count
}

// filedCleanups counts the created-flag cleanup items filed, however often a filing is recorded again to link a
// release.
func (p *featureFlagProvider) filedCleanups() int {
	p.t.Helper()
	items := map[string]bool{}
	for _, event := range p.h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvFeatureFlagCleanupFiled {
			var filed struct {
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(event.Data, &filed); err != nil {
				p.t.Fatal(err)
			}
			items[filed.ItemID] = true
		}
	}
	return len(items)
}

func (p *featureFlagProvider) wantHeld(id string) {
	p.t.Helper()
	if it := p.h.item(id); it.Status != flow.ItemShelved || !strings.Contains(it.ShelvedReason, "on hold until flag") {
		p.t.Fatalf("cleanup item %s = %s %q, want held", id, it.Status, it.ShelvedReason)
	}
}

func (p *featureFlagProvider) createdItem(ref, flag string, slices int) {
	p.t.Helper()
	p.h.ok(p.h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: ref, Title: "Export " + ref, Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: flag}}}))
	approveFeatureFlagItem(p.h, "I1", slices)
	if p.run() == 0 {
		p.t.Fatal("create did not run")
	}
}

func TestFeatureFlagCreateFilesOneHeldCleanupItemAndRepeatsFileNothing(t *testing.T) {
	p := createFlagProvider(t, "staging", "production")
	p.createdItem("ACME-1", "new-export", 2)
	runs := p.runs()
	if runs["FF1"].Request.Action != flow.FeatureFlagCreate || runs["FF2"].Request.Action != flow.FeatureFlagCreate || runs["FF1"].Cleanup == nil || runs["FF2"].Cleanup != nil {
		t.Fatalf("create runs = %+v", runs)
	}
	cleanup := p.cleanupItems()
	if len(cleanup) != 1 || cleanup[0].ID != runs["FF1"].Cleanup.ItemID || cleanup[0].Ref != "FF1-flag-cleanup" || cleanup[0].Owner != "pat" ||
		cleanup[0].Title != "Remove flag new-export and the old path that flag new-export guards in ACME-1" ||
		!strings.Contains(cleanup[0].ShelvedReason, "the provider reports everyone in production or the owner says so") {
		t.Fatalf("cleanup items = %+v", cleanup)
	}
	p.wantHeld(cleanup[0].ID)
	if _, err := p.h.eng.StartPlan(ctx(), "test", "", "", cleanup[0].ID); err == nil {
		t.Fatal("a held cleanup item could be planned")
	}
	done := flow.FeatureFlagResult{Action: flow.FeatureFlagCreate, Verdict: flow.VerdictDone, Summary: "applied"}
	if res := p.h.ok(p.h.eng.ReportFeatureFlag(ctx(), "flags-loop", "metronome-feature-flag-FF1-report", "FF1", "acme-flags", done, "")); !res.Duplicate {
		t.Fatalf("a repeated create report was not replayed: %+v", res)
	}
	if _, err := p.h.eng.ReportFeatureFlag(ctx(), "flags-loop", "again", "FF1", "acme-flags", done, ""); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("a second create report: %v", err)
	}
	p.h.clock.advance(time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	if len(p.cleanupItems()) != 1 || p.filedCleanups() != 1 || p.run() != 0 {
		t.Fatalf("repeats filed more: %d items, %d filed events", len(p.cleanupItems()), p.filedCleanups())
	}
	p.wantHeld(cleanup[0].ID)
	p.wantNoSecret()
}

func TestFeatureFlagCleanupBecomesReadyWhenTheProviderReadsEveryoneInProduction(t *testing.T) {
	p := createFlagProvider(t, "staging")
	soak := "48h"
	p.h.ok(p.h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak, CleanupToTop: new(true)}))
	p.createdItem("ACME-1", "new-export", 1)
	cleanup := p.runs()["FF1"].Cleanup.ItemID
	p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
	p.mode("everyone")
	if p.run() != 1 || p.runs()["FF2"].Result.State != "everyone" {
		t.Fatalf("the production read = %+v", p.runs()["FF2"])
	}
	p.h.clock.advance(47 * time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	p.wantHeld(cleanup)
	p.h.clock.advance(time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	it := p.h.item(cleanup)
	if it.Status != flow.ItemReady || !it.Front || it.ShelvedReason != "" || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, "the provider read everyone in production") {
		t.Fatalf("cleanup item = %s front %v, ready %q", it.Status, it.Front, p.runs()["FF1"].Cleanup.Ready)
	}
}

func TestFeatureFlagCleanupWaitsForAProductionReadOfEveryone(t *testing.T) {
	p := createFlagProvider(t, "staging")
	p.createdItem("ACME-1", "new-export", 1)
	p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
	if p.run() != 1 || p.runs()["FF2"].Result.State != "on" {
		t.Fatalf("the production read = %+v", p.runs()["FF2"])
	}
	p.h.clock.advance(30 * 24 * time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	p.wantHeld(p.runs()["FF1"].Cleanup.ItemID)
}

func TestFeatureFlagCleanupRestartsTheWaitWhenAProductionReadShowsARollback(t *testing.T) {
	p := createFlagProvider(t, "staging")
	soak := "48h"
	p.h.ok(p.h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	p.createdItem("ACME-1", "new-export", 3)
	cleanup := p.runs()["FF1"].Cleanup.ItemID
	read := func(mode, id, state string) {
		t.Helper()
		p.mode(mode)
		p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
		if p.run() != 1 || p.runs()[id].Request.Action != flow.FeatureFlagRead || p.runs()[id].Request.Environment != "production" || p.runs()[id].Result.State != state {
			t.Fatalf("the production read %s = %+v", id, p.runs()[id])
		}
	}
	read("everyone", "FF2", "everyone")
	p.h.clock.advance(24 * time.Hour)
	read("done", "FF3", "on")
	p.h.clock.advance(24 * time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	p.wantHeld(cleanup)
	read("everyone", "FF4", "everyone")
	p.h.clock.advance(47 * time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	p.wantHeld(cleanup)
	p.h.clock.advance(time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	if it := p.h.item(cleanup); it.Status != flow.ItemReady || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, "the provider read everyone in production (FF4)") {
		t.Fatalf("cleanup item = %s, ready %q", it.Status, p.runs()["FF1"].Cleanup.Ready)
	}
}

func TestFeatureFlagCleanupBecomesReadyWhenTheOwnerSaysItIsRolledOut(t *testing.T) {
	p := createFlagProvider(t, "staging")
	soak := "0s"
	p.h.ok(p.h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	p.createdItem("ACME-1", "new-export", 1)
	cleanup := p.runs()["FF1"].Cleanup.ItemID
	p.h.ok(p.h.eng.Tick(ctx()))
	p.wantHeld(cleanup)
	if _, err := p.h.eng.ReportFeatureFlagRolledOut(ctx(), "stranger", "", cleanup); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("a stranger said the flag is rolled out: %v", err)
	}
	if _, err := p.h.eng.ReportFeatureFlagRolledOut(ctx(), "pat", "", "I1"); flow.CodeOf(err) != flow.CodeNotFound {
		t.Fatalf("an item that is no cleanup item: %v", err)
	}
	p.h.ok(p.h.eng.ReportFeatureFlagRolledOut(ctx(), "pat", "", cleanup))
	if _, err := p.h.eng.ReportFeatureFlagRolledOut(ctx(), "pat", "", cleanup); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("saying it twice: %v", err)
	}
	p.h.ok(p.h.eng.Tick(ctx()))
	if it := p.h.item(cleanup); it.Status != flow.ItemReady || it.Front || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, "the owner pat said it is fully rolled out") {
		t.Fatalf("cleanup item = %s front %v ready %q", it.Status, it.Front, p.runs()["FF1"].Cleanup.Ready)
	}
}

func TestFeatureFlagCreatedInsideAPlannedReleaseGetsOneCleanupReadyAfterTheRollout(t *testing.T) {
	for _, createFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "created before the release", false: "created after the release"}[createFirst], func(t *testing.T) {
			p := createFlagProvider(t, "staging")
			h := p.h
			h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
			approveFeatureFlagItem(h, "I1", 1)
			if createFirst {
				p.run()
			}
			h.mergeItem("I1", 80)
			h.sharedRelease(checkoutRollout, "I1")
			if !createFirst {
				p.run()
			}
			cleanup := p.runs()["FF1"].Cleanup
			if cleanup == nil || len(p.cleanupItems()) != 1 {
				t.Fatalf("cleanup = %+v items %+v", cleanup, p.cleanupItems())
			}
			if !createFirst && (cleanup.ReleaseID != "REL1" || h.release("REL1").CleanupItem != cleanup.ItemID || p.h.item(cleanup.ItemID).Owner != "grace" ||
				p.h.item(cleanup.ItemID).Title != "Remove flag new-checkout and the old path checkout/legacy_totals.go") {
				t.Fatalf("cleanup in release = %+v, item %+v", cleanup, p.h.item(cleanup.ItemID))
			}
			h.ok(h.eng.Tick(ctx()))
			h.rolloutThroughStep(3)
			h.clock.advance(167 * time.Hour)
			h.ok(h.eng.Tick(ctx()))
			p.wantHeld(cleanup.ItemID)
			h.clock.advance(2 * time.Hour)
			h.ok(h.eng.Tick(ctx()))
			h.clock.advance(24 * time.Hour)
			h.ok(h.eng.Tick(ctx()))
			if it := h.item(cleanup.ItemID); it.Status != flow.ItemReady || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, "release REL1 finished its rollout") {
				t.Fatalf("cleanup item = %s, ready %q", it.Status, p.runs()["FF1"].Cleanup.Ready)
			}
			if items := p.cleanupItems(); len(items) != 1 || h.events(flow.EvFlagCleanupFiled) != 0 {
				t.Fatalf("a created flag in a release got %d cleanup items: %+v", len(items), items)
			}
		})
	}
}

func (h *harness) events(kind string) int {
	return (&featureFlagProvider{h: h}).events(kind)
}

func TestFeatureFlagDroppedWorkAsksTheOwnerOnce(t *testing.T) {
	for _, tc := range []struct{ answer, by string }{{"keep", "pat"}, {"Clean up now", "pat"}, {"Clean up now", "operator"}, {"clean up now", "sam"}} {
		answer := tc.answer
		t.Run(answer+" by "+tc.by, func(t *testing.T) {
			p := createFlagProvider(t, "staging")
			p.createdItem("ACME-1", "new-export", 1)
			cleanup := p.runs()["FF1"].Cleanup.ItemID
			p.h.ok(p.h.eng.Tick(ctx()))
			if asks := p.openAsks(flow.AskDecide); len(asks) != 0 {
				t.Fatalf("asks before the drop = %+v", asks)
			}
			p.h.ok(p.h.eng.DropSlice(ctx(), "pat", "", "I1.1", "not needed"))
			if p.h.itemStatus("I1") != flow.ItemDropped {
				t.Fatal("I1 was not dropped")
			}
			for range 3 {
				p.h.clock.advance(time.Hour)
				p.h.ok(p.h.eng.Tick(ctx()))
			}
			asks := p.openAsks(flow.AskDecide)
			if len(asks) != 1 || asks[0].Subject.ID != cleanup || asks[0].Owner != "pat" || !strings.Contains(asks[0].Question, "ACME-1 (I1) was dropped") ||
				!strings.Contains(asks[0].Question, `"clean up now"`) || p.events(flow.EvFeatureFlagCleanupAsked) != 1 {
				t.Fatalf("asks after the drop = %+v", asks)
			}
			p.wantHeld(cleanup)
			if asks[0].Answerer != flow.AnswererItemOwner {
				t.Fatalf("cleanup ask answerer = %q, want %q", asks[0].Answerer, flow.AnswererItemOwner)
			}
			if tc.by == "sam" {
				_, err := p.h.eng.ResolveFlag(ctx(), tc.by, "", asks[0].ID, answer)
				wantCode(t, err, flow.CodeForbidden)
				if open := p.openAsks(flow.AskDecide); len(open) != 1 || open[0].ID != asks[0].ID {
					t.Fatalf("asks after sam's refused answer = %+v", open)
				}
				p.wantHeld(cleanup)
				return
			}
			p.h.ok(p.h.eng.ResolveFlag(ctx(), tc.by, "", asks[0].ID, answer))
			for range 3 {
				p.h.clock.advance(time.Hour)
				p.h.ok(p.h.eng.Tick(ctx()))
			}
			if answer == "keep" {
				p.wantHeld(cleanup)
			} else if it := p.h.item(cleanup); it.Status != flow.ItemReady || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, tc.by+" chose to clean up now") {
				t.Fatalf("cleanup item = %s ready %q", it.Status, p.runs()["FF1"].Cleanup.Ready)
			}
			if len(p.openAsks(flow.AskDecide)) != 0 || p.events(flow.EvFeatureFlagCleanupAsked) != 1 {
				t.Fatalf("the owner was asked again: %+v", p.openAsks(flow.AskDecide))
			}
		})
	}
}

func TestFeatureFlagCleanupBecomesReadyFromAProductionReadAfterItsReleaseIsAbandoned(t *testing.T) {
	p := createFlagProvider(t, "staging")
	h := p.h
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(2)))
	p.run()
	cleanup := p.runs()["FF1"].Cleanup.ItemID
	p.mode("everyone")
	h.mergeItem("I1", 80)
	if p.run() != 1 || p.runs()["FF2"].Result.State != "everyone" {
		t.Fatalf("the production read = %+v", p.runs()["FF2"])
	}
	run := h.claimRelease("runner", "")
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseFailed))
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", h.item("I1").ReleaseFailure, flow.ReleaseChoiceDrop, "not needed"))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseAbandoned {
		t.Fatalf("REL1 = %s, want abandoned", r.Status)
	}
	p.wantHeld(cleanup)
	h.clock.advance(168 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if it := h.item(cleanup); it.Status != flow.ItemReady || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, "the provider read everyone in production (FF2)") {
		t.Fatalf("cleanup item = %s, ready %q", it.Status, p.runs()["FF1"].Cleanup.Ready)
	}
}

func TestFeatureFlagRolledOutAcceptsAnOperatorWhoIsNotTheOwnerWithSignIn(t *testing.T) {
	p := createFlagProvider(t, "staging")
	p.createdItem("ACME-1", "new-export", 1)
	cleanup := p.runs()["FF1"].Cleanup.ItemID
	p.h.cfg.SignIn = true
	p.h.eng = p.h.reload()
	if _, err := p.h.eng.ReportFeatureFlagRolledOut(ctx(), "stranger", "", cleanup); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("a stranger said the flag is rolled out: %v", err)
	}
	p.h.ok(p.h.eng.ReportFeatureFlagRolledOut(ctx(), "operator", "", cleanup))
	if c := p.runs()["FF1"].Cleanup; c.RolledOutBy != "operator" || c.RolledOutAt.IsZero() {
		t.Fatalf("cleanup = %+v", c)
	}
}

func TestFeatureFlagRecreatedAfterItsCleanupIsDoneFilesANewCleanup(t *testing.T) {
	p := createFlagProvider(t, "staging")
	h := p.h
	soak := "0s"
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	p.createdItem("ACME-1", "new-export", 1)
	first := p.runs()["FF1"].Cleanup.ItemID
	p.mode("everyone")
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	if p.run() != 1 || p.runs()["FF2"].Result.State != "everyone" {
		t.Fatalf("the production read = %+v", p.runs()["FF2"])
	}
	h.ok(h.eng.Tick(ctx()))
	if h.itemStatus(first) != flow.ItemReady {
		t.Fatalf("first cleanup item is %s", h.itemStatus(first))
	}
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Export again", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-export"}}}))
	approveFeatureFlagItem(h, h.itemByRef("ACME-2"), 1)
	p.run()
	if items := p.cleanupItems(); len(items) != 1 || p.filedCleanups() != 1 {
		t.Fatalf("a re-create while the first cleanup is open filed more: %+v", items)
	}
	approveFeatureFlagItem(h, first, 1)
	for _, criterion := range h.item(first).Criteria {
		h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "", flow.CriterionEvidenceRequest{ItemID: first, Criterion: criterion, Evidence: "https://ci.example.com/run/1", Source: "ci"}))
	}
	h.mergeItem(first, 81)
	if h.itemStatus(first) != flow.ItemDone {
		t.Fatalf("first cleanup item is %s", h.itemStatus(first))
	}
	h.clock.advance(time.Hour)
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-3", Title: "Export once more", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-export"}}}))
	approveFeatureFlagItem(h, h.itemByRef("ACME-3"), 1)
	p.run()
	items := p.cleanupItems()
	if len(items) != 2 || p.filedCleanups() != 2 {
		t.Fatalf("a re-create after the first cleanup was done filed %d cleanup items", len(items))
	}
	second := ""
	for _, run := range p.runs() {
		if run.Cleanup != nil && run.Cleanup.ItemID != first {
			second = run.Cleanup.ItemID
		}
	}
	h.ok(h.eng.Tick(ctx()))
	p.wantHeld(second)
}

func TestFeatureFlagRecreatedAfterItsReleaseCleanupIsDoneFilesANewCleanup(t *testing.T) {
	p := createFlagProvider(t, "staging")
	h := p.h
	soak := "0s"
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
	approveFeatureFlagItem(h, "I1", 1)
	h.mergeItem("I1", 80)
	h.sharedRelease(checkoutRollout, "I1")
	p.run()
	first := p.runs()["FF1"].Cleanup.ItemID
	if h.release("REL1").CleanupItem != first {
		t.Fatalf("REL1 cleanup = %q, want %s", h.release("REL1").CleanupItem, first)
	}
	h.ok(h.eng.ReportFeatureFlagRolledOut(ctx(), "grace", "", first))
	h.ok(h.eng.Tick(ctx()))
	approveFeatureFlagItem(h, first, 1)
	for _, criterion := range h.item(first).Criteria {
		h.ok(h.eng.RecordCriterionEvidence(ctx(), "grace", "", flow.CriterionEvidenceRequest{ItemID: first, Criterion: criterion, Evidence: "https://ci.example.com/run/1", Source: "ci"}))
	}
	h.mergeItem(first, 81)
	if h.itemStatus(first) != flow.ItemDone {
		t.Fatalf("first cleanup item is %s", h.itemStatus(first))
	}
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Checkout again", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
	approveFeatureFlagItem(h, h.itemByRef("ACME-2"), 1)
	p.run()
	if items := p.cleanupItems(); len(items) != 2 || p.filedCleanups() != 2 {
		t.Fatalf("a re-create after the release cleanup was done filed %d cleanup items", len(items))
	}
}

// finishCleanup completes a held or ready cleanup item so its key can be created again.
func (p *featureFlagProvider) finishCleanup(id string) {
	p.t.Helper()
	approveFeatureFlagItem(p.h, id, 1)
	for _, criterion := range p.h.item(id).Criteria {
		p.h.ok(p.h.eng.RecordCriterionEvidence(ctx(), "pat", "", flow.CriterionEvidenceRequest{ItemID: id, Criterion: criterion, Evidence: "https://ci.example.com/run/1", Source: "ci"}))
	}
	p.h.mergeItem(id, 81)
	if p.h.itemStatus(id) != flow.ItemDone {
		p.t.Fatalf("cleanup item %s is %s", id, p.h.itemStatus(id))
	}
}

// recreateWithoutRelease creates key again from ACME-2, which is in no release, and checks its cleanup item is filed
// without the earlier release: the item's owner and old path, held, and no dropped-work ask.
func (p *featureFlagProvider) recreateWithoutRelease(earlier string) {
	p.t.Helper()
	h := p.h
	h.clock.advance(time.Hour)
	asked := p.events(flow.EvFeatureFlagCleanupAsked)
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Checkout again", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
	approveFeatureFlagItem(h, h.itemByRef("ACME-2"), 1)
	p.run()
	var second *flow.FeatureFlagCleanup
	for _, run := range p.runs() {
		if run.Cleanup != nil && run.Request.Action == flow.FeatureFlagCreate && run.ItemID == h.itemByRef("ACME-2") {
			second = run.Cleanup
		}
	}
	if second == nil || p.filedCleanups() != 2 {
		p.t.Fatalf("the re-create filed no new cleanup: %+v", p.cleanupItems())
	}
	it := h.item(second.ItemID)
	if second.ReleaseID != "" || h.release(earlier).CleanupItem == second.ItemID || it.Owner != "pat" ||
		it.Title != "Remove flag new-checkout and the old path that flag new-checkout guards in ACME-2" {
		p.t.Fatalf("re-created cleanup = %+v, item owner %q title %q", second, it.Owner, it.Title)
	}
	for range 3 {
		h.clock.advance(time.Hour)
		h.ok(h.eng.Tick(ctx()))
	}
	p.wantHeld(second.ItemID)
	if p.events(flow.EvFeatureFlagCleanupAsked) != asked {
		p.t.Fatalf("the owner was asked about dropped work for a just-created flag: %+v", p.openAsks(flow.AskDecide))
	}
}

func TestFeatureFlagRecreatedAfterAnAbandonedReleaseIsNotLinkedToIt(t *testing.T) {
	p := createFlagProvider(t, "staging")
	h := p.h
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(2)))
	p.run()
	first := p.runs()["FF1"].Cleanup.ItemID
	h.mergeItem("I1", 80)
	p.run()
	run := h.claimRelease("runner", "")
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseFailed))
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", h.item("I1").ReleaseFailure, flow.ReleaseChoiceDrop, "not needed"))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseAbandoned {
		t.Fatalf("REL1 = %s, want abandoned", r.Status)
	}
	asks := p.openAsks(flow.AskDecide)
	if len(asks) != 1 || asks[0].Subject.ID != first {
		t.Fatalf("the first create's dropped-work asks = %+v", asks)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", asks[0].ID, flow.FeatureFlagCleanupNowAnswer))
	h.ok(h.eng.Tick(ctx()))
	p.finishCleanup(first)
	p.recreateWithoutRelease("REL1")
}

func TestFeatureFlagRecreatedAfterAFinishedReleaseIsNotLinkedToIt(t *testing.T) {
	p := createFlagProvider(t, "staging")
	h := p.h
	soak := "0s"
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
	approveFeatureFlagItem(h, "I1", 1)
	p.run()
	first := p.runs()["FF1"].Cleanup.ItemID
	h.mergeItem("I1", 80)
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.rolloutThroughStep(3)
	h.clock.advance(2 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.RolledOutAt.IsZero() || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, "release REL1 finished its rollout") {
		t.Fatalf("REL1 = %s rolled out %v, first cleanup ready %q", r.Status, r.RolledOutAt, p.runs()["FF1"].Cleanup.Ready)
	}
	p.finishCleanup(first)
	p.recreateWithoutRelease("REL1")
}

func TestFeatureFlagCleanupWaitsWhenTheLatestReportedProductionReadIsARollback(t *testing.T) {
	p := createFlagProvider(t, "staging")
	soak := "48h"
	p.h.ok(p.h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	p.createdItem("ACME-1", "new-export", 2)
	cleanup := p.runs()["FF1"].Cleanup.ItemID
	p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
	p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
	for _, id := range []string{"FF2", "FF3"} {
		if run := p.runs()[id]; run.Request.Action != flow.FeatureFlagRead || run.Request.Environment != "production" || run.Result != nil {
			t.Fatalf("the queued production read %s = %+v", id, run)
		}
	}
	report := func(id, state string) {
		t.Helper()
		result := flow.FeatureFlagResult{Action: flow.FeatureFlagRead, Verdict: flow.VerdictDone, Summary: "read", State: state}
		p.h.ok(p.h.eng.ReportFeatureFlag(ctx(), "flags-loop", "report-"+id, id, "acme-flags", result, ""))
	}
	// The read queued later reports everyone first; the read queued earlier reports a rollback after it.
	report("FF3", "everyone")
	p.h.clock.advance(24 * time.Hour)
	report("FF2", "on")
	if later, earlier := p.runs()["FF2"], p.runs()["FF3"]; !later.ReportedAt.After(earlier.ReportedAt) {
		t.Fatalf("FF2 reported at %s, FF3 at %s; want FF2 later", later.ReportedAt, earlier.ReportedAt)
	}
	p.h.clock.advance(30 * 24 * time.Hour)
	p.h.ok(p.h.eng.Tick(ctx()))
	p.wantHeld(cleanup)
}

func TestReleaseFilesItsCleanupWhenAnEarlierCreatedCleanupOfTheSameFlagIsDone(t *testing.T) {
	p := createFlagProvider(t, "staging")
	h := p.h
	soak := "0s"
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	p.createdItem("ACME-1", "new-checkout", 1)
	first := p.runs()["FF1"].Cleanup.ItemID
	h.ok(h.eng.ReportFeatureFlagRolledOut(ctx(), "pat", "", first))
	h.ok(h.eng.Tick(ctx()))
	p.finishCleanup(first)
	created := p.filedCleanups()
	// The same key comes back as a flag Metronome does not create, rolled out by a planned release.
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Checkout", Owner: "pat", PredictedTier: intp(1)}}))
	second := h.itemByRef("ACME-2")
	approveFeatureFlagItem(h, second, 1)
	h.mergeItem(second, 82)
	h.ok(h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{second},
		ReleaseSpec: flow.ReleaseSpec{Name: "New checkout totals", Owner: "grace", Hypothesis: "Checkout conversion rises 0.2pp.", PlannedIn: "refine", Rollout: checkoutRollout}}))
	h.ok(h.eng.Tick(ctx()))
	h.rolloutThroughStep(3)
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	r := h.release("REL1")
	if r.RolledOutAt.IsZero() || r.CleanupItem == "" || h.item(r.CleanupItem).Ref != "REL1-flag-cleanup" {
		t.Fatalf("release = %s rolled out %s cleanup %q, want its own cleanup filed", r.Status, r.RolledOutAt, r.CleanupItem)
	}
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	count := 0
	h.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if it.Ref == "REL1-flag-cleanup" {
				count++
			}
		}
	})
	if count != 1 || p.filedCleanups() != created {
		t.Fatalf("filed %d release cleanup items and %d created-flag cleanups, want 1 and %d", count, p.filedCleanups(), created)
	}
}

func (p *featureFlagProvider) releaseCleanupItems() []string {
	var refs []string
	p.h.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if strings.HasPrefix(it.Ref, "REL") && strings.HasSuffix(it.Ref, "-flag-cleanup") {
				refs = append(refs, it.Ref)
			}
		}
	})
	return refs
}

// createdFlagInARelease creates new-checkout for ACME-1 before or after REL1 exists and rolls REL1 out to everyone, so
// the created flag's cleanup item is ready.
func createdFlagInARelease(t *testing.T, createFirst bool) (*featureFlagProvider, string) {
	t.Helper()
	p := createFlagProvider(t, "staging")
	h := p.h
	soak := "0s"
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-checkout"}}}))
	approveFeatureFlagItem(h, "I1", 1)
	if createFirst {
		p.run()
	}
	h.mergeItem("I1", 80)
	h.sharedRelease(checkoutRollout, "I1")
	if !createFirst {
		p.run()
	}
	h.ok(h.eng.Tick(ctx()))
	cleanup := p.runs()["FF1"].Cleanup
	if cleanup == nil || cleanup.ReleaseID != "REL1" || h.release("REL1").CleanupItem != cleanup.ItemID {
		t.Fatalf("created cleanup = %+v, REL1 cleanup %q", cleanup, h.release("REL1").CleanupItem)
	}
	h.rolloutThroughStep(3)
	h.clock.advance(2 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.RolledOutAt.IsZero() || h.itemStatus(cleanup.ItemID) != flow.ItemReady {
		t.Fatalf("REL1 = %s rolled out %v, created cleanup %s", r.Status, r.RolledOutAt, h.itemStatus(cleanup.ItemID))
	}
	return p, cleanup.ItemID
}

func (p *featureFlagProvider) finishAndTick(id string) {
	p.t.Helper()
	p.finishCleanup(id)
	for range 3 {
		p.h.clock.advance(24 * time.Hour)
		p.h.ok(p.h.eng.Tick(ctx()))
	}
}

// secondRelease rolls out the created key again in REL2 from ACME-2, an item with no rollout plan of its own.
func (p *featureFlagProvider) secondRelease() *flow.PlannedRelease {
	p.t.Helper()
	h := p.h
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Checkout again", Owner: "pat", PredictedTier: intp(1)}}))
	second := h.itemByRef("ACME-2")
	approveFeatureFlagItem(h, second, 1)
	h.mergeItem(second, 82)
	h.sharedRelease(checkoutRollout, second)
	h.ok(h.eng.Tick(ctx()))
	for step := 1; step <= 3; step++ {
		h.clock.advance(3 * time.Hour)
		h.ok(h.eng.Tick(ctx()))
		report := passedCheck
		report.Step = step
		h.ok(h.eng.ReportRolloutStep(ctx(), "operator", "", "REL2", report))
	}
	for range 3 {
		h.clock.advance(24 * time.Hour)
		h.ok(h.eng.Tick(ctx()))
	}
	r := h.release("REL2")
	if r.RolledOutAt.IsZero() {
		p.t.Fatalf("REL2 = %s, want rolled out", r.Status)
	}
	return &r
}

func TestReleaseOfACreatedFlagFilesNoCleanupAfterTheCreatedCleanupIsDone(t *testing.T) {
	for _, createFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "created before the release", false: "created after the release"}[createFirst], func(t *testing.T) {
			p, cleanup := createdFlagInARelease(t, createFirst)
			p.finishAndTick(cleanup)
			if refs := p.releaseCleanupItems(); len(refs) != 0 || p.h.events(flow.EvFlagCleanupFiled) != 0 || len(p.cleanupItems()) != 1 {
				t.Fatalf("a created flag whose cleanup is done got release cleanups %v and %d cleanup items", refs, len(p.cleanupItems()))
			}
			if got := p.h.release("REL1").CleanupItem; got != cleanup {
				t.Fatalf("REL1 cleanup = %q, want %s", got, cleanup)
			}
		})
	}
}

func TestReleaseReusingADoneCreatedFlagKeyWithoutACreateFilesItsOwnCleanup(t *testing.T) {
	p, cleanup := createdFlagInARelease(t, true)
	p.finishAndTick(cleanup)
	created := p.filedCleanups()
	r := p.secondRelease()
	if r.CleanupItem == "" || p.h.item(r.CleanupItem).Ref != "REL2-flag-cleanup" {
		t.Fatalf("REL2 cleanup %q, want its own cleanup", r.CleanupItem)
	}
	if refs := p.releaseCleanupItems(); len(refs) != 1 || p.filedCleanups() != created {
		t.Fatalf("release cleanups %v, created cleanups %d want %d", refs, p.filedCleanups(), created)
	}
}

func TestSecondReleaseOfAnOpenCreatedFlagFilesNoCleanupOfItsOwn(t *testing.T) {
	p, cleanup := createdFlagInARelease(t, false)
	r := p.secondRelease()
	if r.CleanupItem != cleanup || p.runs()["FF1"].Cleanup.ReleaseID != "REL1" {
		t.Fatalf("REL2 cleanup %q, created cleanup release %q; want %s and REL1", r.CleanupItem, p.runs()["FF1"].Cleanup.ReleaseID, cleanup)
	}
	p.finishAndTick(cleanup)
	if refs := p.releaseCleanupItems(); len(refs) != 0 || len(p.cleanupItems()) != 1 {
		t.Fatalf("a second release of a created flag got release cleanups %v and %d cleanup items", refs, len(p.cleanupItems()))
	}
}

// A created flag's cleanup linked to REL1 follows REL2 once REL1 is abandoned: REL2 finishing its rollout makes the
// cleanup ready and closes the ask about REL1.
func TestFeatureFlagCleanupFollowsALaterReleaseAfterItsReleaseIsAbandoned(t *testing.T) {
	p := createFlagProvider(t, "staging")
	h := p.h
	soak := "0s"
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{CleanupSoak: &soak}))
	p.createdItem("ACME-1", "new-checkout", 1)
	cleanup := p.runs()["FF1"].Cleanup.ItemID
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Checkout totals", Owner: "pat", PredictedTier: intp(1)}}))
	first := h.itemByRef("ACME-2")
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", first))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", first, []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", first, intp(2)))
	h.mergeItem(first, 81)
	run := h.claimRelease("runner", first)
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseFailed))
	h.sharedRelease(checkoutRollout, first)
	h.ok(h.eng.Tick(ctx()))
	if got := p.runs()["FF1"].Cleanup.ReleaseID; got != "REL1" {
		t.Fatalf("created cleanup release = %q, want REL1", got)
	}
	h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", h.item(first).ReleaseFailure, flow.ReleaseChoiceDrop, "not needed"))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseAbandoned {
		t.Fatalf("REL1 = %s, want abandoned", r.Status)
	}
	h.ok(h.eng.Tick(ctx()))
	if asks := p.openAsks(flow.AskDecide); len(asks) != 1 || !strings.Contains(asks[0].Question, "release REL1 was abandoned") {
		t.Fatalf("asks after REL1 was abandoned = %+v", asks)
	}
	p.wantHeld(cleanup)
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-3", Title: "Checkout again", Owner: "pat", PredictedTier: intp(1)}}))
	second := h.itemByRef("ACME-3")
	approveFeatureFlagItem(h, second, 1)
	h.mergeItem(second, 82)
	h.sharedRelease(checkoutRollout, second)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL2"); r.CleanupItem != cleanup {
		t.Fatalf("REL2 cleanup %q, want %s", r.CleanupItem, cleanup)
	}
	for step := 1; step <= 3; step++ {
		h.clock.advance(3 * time.Hour)
		h.ok(h.eng.Tick(ctx()))
		report := passedCheck
		report.Step = step
		h.ok(h.eng.ReportRolloutStep(ctx(), "operator", "", "REL2", report))
	}
	for range 3 {
		h.clock.advance(24 * time.Hour)
		h.ok(h.eng.Tick(ctx()))
	}
	if r := h.release("REL2"); r.RolledOutAt.IsZero() {
		t.Fatalf("REL2 = %s, want rolled out", r.Status)
	}
	if it := h.item(cleanup); it.Status != flow.ItemReady || !strings.Contains(p.runs()["FF1"].Cleanup.Ready, "release REL2 finished its rollout") {
		t.Fatalf("cleanup item = %s, ready %q", it.Status, p.runs()["FF1"].Cleanup.Ready)
	}
	if asks := p.openAsks(flow.AskDecide); len(asks) != 0 || p.events(flow.EvFeatureFlagCleanupAsked) != 1 {
		t.Fatalf("asks after REL2 rolled out = %+v", asks)
	}
	if refs := p.releaseCleanupItems(); len(refs) != 0 || len(p.cleanupItems()) != 1 {
		t.Fatalf("release cleanups %v and %d cleanup items, want none and 1", refs, len(p.cleanupItems()))
	}
}
