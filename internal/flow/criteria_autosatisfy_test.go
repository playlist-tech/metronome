package flow_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) loggedEvents(kind string) []flow.Event {
	h.t.Helper()
	events, err := h.store.Load(ctx())
	if err != nil {
		h.t.Fatal(err)
	}
	var out []flow.Event
	for _, ev := range events {
		if ev.Type == kind {
			out = append(out, ev)
		}
	}
	return out
}

func (h *harness) evidenceOf(item, criterion string) *flow.CriterionEvidence {
	h.t.Helper()
	for _, ev := range h.item(item).CriteriaEvidence {
		if ev.Criterion == criterion {
			return &ev
		}
	}
	return nil
}

func (h *harness) finishItem(item string) {
	h.t.Helper()
	h.approvedItem(item, 1)
	if claim := h.claim("laptop"); claim.SliceID != item+".1" {
		h.t.Fatalf("claimed %s, want %s.1", claim.SliceID, item)
	}
	h.mergeDependency(item + ".1")
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", item))
	h.wantDone(item)
}

func refBacklog(h *harness, criteria ...string) {
	h.t.Helper()
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2), Criteria: criteria},
	}))
}

func TestCriterionRefAutoSatisfiedWhenTargetIsDone(t *testing.T) {
	h := newHarness(t, nil)
	refBacklog(h, "item: ACME-1", "exports a CSV")
	if ev := h.evidenceOf("I2", "item: ACME-1"); ev != nil {
		t.Fatalf("evidence before the target is done = %+v", ev)
	}
	h.finishItem("I1")

	done := h.loggedEvents(flow.EvReleaseDone)
	if len(done) != 1 {
		t.Fatalf("release_done events = %d", len(done))
	}
	ev := h.evidenceOf("I2", "item: ACME-1")
	if ev == nil {
		t.Fatal("no evidence after the target is done")
	}
	want := flow.CriterionEvidence{Criterion: "item: ACME-1", Evidence: "item I1 is done (event " + done[0].ID + ")", Source: flow.EvidenceSourceBuilder, By: flow.SystemActor, At: ev.At}
	if *ev != want || ev.At.IsZero() {
		t.Fatalf("evidence = %+v, want %+v", ev, want)
	}
	if item := h.item("I2"); !reflect.DeepEqual(item.MissingEvidence(), []string{"exports a CSV"}) {
		t.Fatalf("missing = %q", item.MissingEvidence())
	}
	if refs := criteriaRefsView(h, "I2"); len(refs) != 1 || refs[0].Status != flow.CriterionRefSatisfied || refs[0].ItemID != "I1" {
		t.Fatalf("refs = %+v", refs)
	}
	recorded := h.loggedEvents(flow.EvCriterionEvidenceRecorded)
	if len(recorded) != 1 || recorded[0].Actor != flow.SystemActor {
		t.Fatalf("criterion evidence events = %+v", recorded)
	}

	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.Tick(ctx()))
	if again := h.loggedEvents(flow.EvCriterionEvidenceRecorded); len(again) != 1 {
		t.Fatalf("criterion evidence events after more reconciles = %d", len(again))
	}
	h.eng = h.reload()
	if replayed := h.evidenceOf("I2", "item: ACME-1"); replayed == nil || *replayed != want {
		t.Fatalf("replayed evidence = %+v", replayed)
	}
	h.ok(h.eng.Tick(ctx()))
	if again := h.loggedEvents(flow.EvCriterionEvidenceRecorded); len(again) != 1 {
		t.Fatalf("criterion evidence events after a reload = %d", len(again))
	}
}

func TestCriterionRefNeverOverwritesHumanEvidence(t *testing.T) {
	h := newHarness(t, nil)
	refBacklog(h, "item: ACME-1")
	h.recordEvidence("I2", "item: ACME-1")
	human := *h.evidenceOf("I2", "item: ACME-1")
	h.finishItem("I1")
	h.ok(h.eng.Tick(ctx()))
	if ev := h.evidenceOf("I2", "item: ACME-1"); ev == nil || *ev != human || ev.By != "pat" {
		t.Fatalf("evidence = %+v, want the human evidence %+v", ev, human)
	}
	if recorded := h.loggedEvents(flow.EvCriterionEvidenceRecorded); len(recorded) != 1 || recorded[0].Actor != "pat" {
		t.Fatalf("criterion evidence events = %+v", recorded)
	}
}

func TestCriterionRefNeverSatisfiedByInvalidTargets(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("example", flow.PartialLimits{})
	criteria := []string{"item: ACME-99", "item: ACME-2", "item: ACME-3", "item: ACME-8", "item: works offline", "Blocked on item: ACME-1", "Item: ACME-1"}
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2), Criteria: criteria},
		{Ref: "ACME-3", Title: "item 3", Owner: "pat", PredictedTier: intp(2)},
	}))
	h.backlogIn("example", "ACME-8")
	h.finishItem("I1")
	h.eng.View(func(s *flow.State) { s.Items["I3"].Status = flow.ItemDropped; s.Items["I4"].Status = flow.ItemDone })
	h.ok(h.eng.Tick(ctx()))
	if recorded := h.loggedEvents(flow.EvCriterionEvidenceRecorded); len(recorded) != 0 {
		t.Fatalf("criterion evidence events = %+v", recorded)
	}
	if item := h.item("I2"); !reflect.DeepEqual(item.MissingEvidence(), criteria) {
		t.Fatalf("missing = %q", item.MissingEvidence())
	}
}

func TestCriterionRefSatisfactionClosesTheReleaseEvidenceAsk(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2), Criteria: []string{"Works offline"}},
		{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2)},
	}))
	h.approvedItemAt("I1", 2, 2)
	h.recordEvidence("I1", "Works offline")
	if id := h.claimAndApprove(); id != "I1.1" {
		t.Fatalf("approved %s, want I1.1", id)
	}
	h.addItemCriteria("I1", "item: ACME-2")
	h.ok(h.eng.DropSlice(ctx(), "pat", "", "I1.2", "not needed"))
	ask := h.openReleaseEvidenceAsk("I1")
	if !strings.Contains(ask.Question, `("item: ACME-2")`) {
		t.Fatalf("question = %q", ask.Question)
	}
	if !slicesHaveKind(h.readiness(), flow.ReadinessReleaseEvidenceMissing) {
		t.Fatalf("readiness before the reference is satisfied = %+v", h.readiness())
	}

	h.eng.View(func(s *flow.State) { s.Items["I2"].Status = flow.ItemDone })
	h.ok(h.eng.Tick(ctx()))
	if ev := h.evidenceOf("I1", "item: ACME-2"); ev == nil || ev.Source != flow.EvidenceSourceBuilder || ev.By != flow.SystemActor || ev.Evidence != "item I2 is done" {
		t.Fatalf("evidence = %+v", ev)
	}
	if open, _ := h.releaseEvidenceFlags("I1"); len(open) != 0 {
		t.Fatalf("open asks after the reference is satisfied = %+v", open)
	}
	if f := h.gateFlag(ask.ID); !f.Closed || f.Answer != flow.ReleaseEvidenceRecorded {
		t.Fatalf("ask = %+v", f)
	}
	if slicesHaveKind(h.readiness(), flow.ReadinessReleaseEvidenceMissing) {
		t.Fatalf("readiness after the reference is satisfied = %+v", h.readiness())
	}
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	if sl := h.slice("I1.1"); sl.Status != flow.SliceMerged {
		t.Fatalf("I1.1 = %s, want merged", sl.Status)
	}
}

func TestCriterionRefSatisfactionLetsReviewApprove(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2), Criteria: []string{"item: ACME-2"}},
		{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2)},
	}))
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	_, err := h.eng.PRApproved(ctx(), "github", "", id, "sha-"+id, "rev")
	if err == nil || !strings.Contains(err.Error(), flow.ReviewEvidenceMissing) {
		t.Fatalf("approval before the reference is satisfied = %v", err)
	}
	h.eng.View(func(s *flow.State) { s.Items["I2"].Status = flow.ItemDone })
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-"+id, "rev"))
	if sl := h.slice(id); sl.Status != flow.SliceApproved {
		t.Fatalf("%s = %s, want approved", id, sl.Status)
	}
}
