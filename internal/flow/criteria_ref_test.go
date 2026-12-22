package flow_test

import (
	"reflect"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func criteriaRefsView(h *harness, id string) []flow.CriterionRef {
	var refs []flow.CriterionRef
	h.eng.View(func(s *flow.State) { refs = s.ItemView(id).CriteriaRefs })
	return refs
}

func TestCriteriaStructuredReferenceRevision(t *testing.T) {
	for _, test := range []struct {
		name      string
		criterion string
		target    string
		want      flow.ErrorCode
	}{
		{"source ref in the same workstream", "item: ACME-2", "I1", ""},
		{"item ID in the same workstream", "item: I2", "I1", ""},
		{"unknown item", "item: ACME-99", "I1", flow.CodeInvalid},
		{"own item by source ref", "item: ACME-1", "I1", flow.CodeInvalid},
		{"own item by ID", "item: I1", "I1", flow.CodeInvalid},
		{"cross-workstream item", "item: ACME-8", "I1", flow.CodeInvalid},
		{"cross-workstream item ID", "item: I3", "I1", flow.CodeInvalid},
		{"slice criterion", "item: ACME-2", "I1.1", flow.CodeInvalid},
		{"free text with a colon", "item: works offline", "I1", ""},
		{"free text naming an unknown ref", "Blocked on item: ACME-99", "I1", ""},
		{"free text without a digit", "item: done", "I1", ""},
		{"capitalised prefix stays free text", "Item: ACME-99", "I1", ""},
		{"free text on a slice", "item: works offline", "I1.1", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.workstream("example", flow.PartialLimits{})
			h.backlog(2)
			h.backlogIn("example", "ACME-8")
			h.approvedItem("I1", 1)
			req := criteriaRequest(test.target, 0, test.criterion)
			if err := flow.ValidateCriteriaRevision(req); err != nil {
				t.Fatalf("syntax validation refused %q: %v", test.criterion, err)
			}
			before := h.eng.LastSeq()
			_, err := h.eng.ReviseCriteria(ctx(), "pat", "", req)
			if test.want != "" {
				wantCode(t, err, test.want)
				if h.eng.LastSeq() != before {
					t.Fatal("a refused revision changed state")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCriteriaStructuredReferenceDisplay(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("example", flow.PartialLimits{})
	h.backlog(3)
	h.backlogIn("example", "ACME-8")
	h.approvedItem("I1", 1)
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest("I1", 0, "item: ACME-2", "item: I3", "exports a CSV")))
	want := []flow.CriterionRef{
		{Criterion: "item: ACME-2", Kind: flow.CriterionRefItem, Ref: "ACME-2", ItemID: "I2", Status: flow.CriterionRefWaiting, Reason: string(flow.ItemReady)},
		{Criterion: "item: I3", Kind: flow.CriterionRefItem, Ref: "I3", ItemID: "I3", Status: flow.CriterionRefWaiting, Reason: string(flow.ItemReady)},
	}
	if got := criteriaRefsView(h, "I1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}

	h.eng.View(func(s *flow.State) { s.Items["I2"].Status = flow.ItemDone; s.Items["I3"].Status = flow.ItemDropped })
	want[0].Status, want[0].Reason = flow.CriterionRefSatisfied, ""
	want[1].Reason = string(flow.ItemDropped)
	if got := criteriaRefsView(h, "I1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}
	item := h.item("I1")
	if missing := item.MissingEvidence(); !reflect.DeepEqual(missing, []string{"item: ACME-2", "item: I3", "exports a CSV"}) {
		t.Fatalf("a satisfied or dropped reference must still need evidence, missing = %q", missing)
	}
}

func TestCriteriaStructuredReferenceFromSourceResolvesLazily(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("example", flow.PartialLimits{})
	h.backlogIn("example", "ACME-8")
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item 1", Owner: "pat", Criteria: []string{"item: ACME-99", "item: ACME-8"}}}))
	want := []flow.CriterionRef{
		{Criterion: "item: ACME-99", Kind: flow.CriterionRefItem, Ref: "ACME-99", Status: flow.CriterionRefUnknown, Reason: "not in Metronome"},
		{Criterion: "item: ACME-8", Kind: flow.CriterionRefItem, Ref: "ACME-8", ItemID: "I1", Status: flow.CriterionRefUnknown, Reason: "in workstream example"},
	}
	if got := criteriaRefsView(h, "I2"); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}
}

func TestSendBackCriteriaRefusesInvalidStructuredReferences(t *testing.T) {
	for _, test := range []struct {
		name      string
		criterion string
	}{
		{"unknown item", "item: ACME-99"},
		{"own item", "item: I1"},
		{"cross-workstream item", "item: ACME-8"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.workstream("example", flow.PartialLimits{})
			h.backlog(2)
			h.backlogIn("example", "ACME-8")
			h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
			h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", gateTestSlices, ""))
			before := h.item("I1")
			seq := h.eng.LastSeq()
			revision := before.ProposalRevision
			_, err := h.eng.SendBackPlanWithCriteria(ctx(), "pat", "", "I1", "Tighten the criteria", &revision, sendBackCriteria(0, "exports CSV", test.criterion))
			wantCode(t, err, flow.CodeInvalid)
			after := h.item("I1")
			if h.eng.LastSeq() != seq || !reflect.DeepEqual(after.Criteria, before.Criteria) || after.CriteriaRevision != before.CriteriaRevision ||
				len(after.SendBacks) != 0 || len(after.Proposal) == 0 {
				t.Fatalf("a refused send-back changed state: %+v", after)
			}
		})
	}
	h := newHarness(t, nil)
	h.workstream("example", flow.PartialLimits{})
	h.backlog(2)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", gateTestSlices, ""))
	revision := h.item("I1").ProposalRevision
	result := h.ok(h.eng.SendBackPlanWithCriteria(ctx(), "pat", "", "I1", "Wait on the second item", &revision, sendBackCriteria(0, "item: ACME-2")))
	wantEventTypes(t, result, flow.EvFlagResolved, flow.EvPlanDeclined, flow.EvCriteriaRevised)
	if it := h.item("I1"); !reflect.DeepEqual(it.Criteria, []string{"item: ACME-2"}) || it.CriteriaRevision != 1 {
		t.Fatal(it)
	}
}
