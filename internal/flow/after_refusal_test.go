package flow_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

const afterRefusalForm = "after_items accepts only an item's reference as shown on the board, e.g. owner/repo#123"

type afterRefusalCase struct {
	name  string
	entry string
	want  string
}

func afterRefusalMessage(t *testing.T, err error) string {
	t.Helper()
	var refusal *flow.Error
	if !errors.As(err, &refusal) || refusal.Code != flow.CodeInvalid {
		t.Fatalf("err = %v, want an invalid refusal", err)
	}
	return refusal.Message
}

func afterRefusalCases(proposer string, ownSliceID, siblingItemID, siblingRef string) []afterRefusalCase {
	pullRequest := func(entry string) afterRefusalCase {
		return afterRefusalCase{"pull request " + entry, entry, "item " + proposer + " lists after " + entry + ", which is a pull request; " + afterRefusalForm}
	}
	moved := func(name, entry string) afterRefusalCase {
		return afterRefusalCase{name, entry, "item " + proposer + " lists after " + entry + ", which is not in this workstream"}
	}
	cases := []afterRefusalCase{
		pullRequest("10"),
		pullRequest("#10"),
		pullRequest("https://github.com/acme/app/pull/10"),
		pullRequest("acme/app#10"),
		pullRequest("ACME/App#10"),
		{"held slice ID", siblingItemID + ".1", "item " + proposer + " lists after " + siblingItemID + ".1, which is a slice ID, not an item reference; " + afterRefusalForm + ". Use " + siblingRef + " for the item it belongs to"},
		{"held item ID", siblingItemID, "item " + proposer + " lists after " + siblingItemID + ", which is an item ID, not an item reference; " + afterRefusalForm + ". Use " + siblingRef + " for the item it belongs to"},
		{"own slice ID", ownSliceID, "item " + proposer + " lists after " + ownSliceID + ", which is a slice ID of this item; " + afterRefusalForm},
		{"unheld slice ID", "I99.1", "item " + proposer + " lists after I99.1, which is not a reference to any item Metronome holds; " + afterRefusalForm},
		{"unheld item ID", "I99", "item " + proposer + " lists after I99, which is not a reference to any item Metronome holds; " + afterRefusalForm},
		{"unrecorded pull request", "acme/app#99", "item " + proposer + " lists after acme/app#99, which is not a reference to any item Metronome holds; " + afterRefusalForm},
		{"unrecorded bare number", "99", "item " + proposer + " lists after 99, which is not a reference to any item Metronome holds; " + afterRefusalForm},
		{"unknown reference", "ACME-9", "item " + proposer + " lists after ACME-9, which is not a reference to any item Metronome holds; " + afterRefusalForm},
		moved("item in another workstream", "ACME-8"),
		moved("slice ID in another workstream", "I3.1"),
		moved("item ID in another workstream", "I3"),
	}
	if ownSliceID == "" {
		return slices.DeleteFunc(cases, func(c afterRefusalCase) bool { return c.name == "own slice ID" })
	}
	return cases
}

func TestPlanProposeAfterItemsRefusalNamesTheReferenceKind(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("example", flow.PartialLimits{})
	h.backlog(2)
	h.backlogIn("example", "ACME-8")
	h.approvedItemAt("I2", 1, 1)
	h.approvedItemAt("I3", 1, 1)
	h.ok(h.eng.Claim(ctx(), "pat", "", "laptop", "", "I2.1"))
	h.toReview("I2.1")
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	for _, test := range afterRefusalCases("ACME-1", "", "I2", "ACME-2") {
		t.Run(test.name, func(t *testing.T) {
			specs := dependencySpecs(nil)
			specs[0].AfterItems = []string{test.entry}
			before := h.eng.LastSeq()
			_, err := h.eng.ProposePlan(ctx(), "pat", "", "I1", specs, "")
			if got := afterRefusalMessage(t, err); got != test.want {
				t.Fatalf("message = %q, want %q", got, test.want)
			}
			if h.eng.LastSeq() != before {
				t.Fatal("a refused proposal changed state")
			}
		})
	}
}

func TestAmendAfterItemsRefusalMatchesPlanPropose(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Limits.Plan = 3 })
	h.backlog(2)
	h.workstream("example", flow.PartialLimits{})
	h.backlogIn("example", "ACME-8")
	h.approvedItemAt("I2", 1, 1)
	h.approvedItemAt("I3", 1, 1)
	h.ok(h.eng.StartPlan(ctx(), "planner", "", "", "I1"))
	h.ok(h.eng.ProposePlanWithDecisions(ctx(), "planner", "", "I1", amendSpecs, exampleDecisions(), ""))
	revision := h.item("I1").ProposalRevision
	h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, amendAnswer(2, "JSON")))
	h.ok(h.eng.Claim(ctx(), "laptop", "", "laptop", "", "I2.1"))
	h.toReview("I2.1")
	plan, result := claimAmend(h, "planner", "", "I1")
	scoped := amendToken(h, result)
	cases := afterRefusalCases("ACME-1", "I1.2", "I2", "ACME-2")
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			patch := amendPatch()
			patch[0].AfterItems = []string{test.entry}
			before := h.eng.LastSeq()
			_, err := h.eng.ProposePlanForRun(scoped, "planner", "", plan.RunID, "I1", patch)
			if got := afterRefusalMessage(t, err); got != test.want {
				t.Fatalf("message = %q, want %q", got, test.want)
			}
			if h.eng.LastSeq() != before {
				t.Fatal("a refused patch changed state")
			}
		})
	}
}

func TestAfterItemsRefusalStaysWithinTheGiveUpReasonLimit(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	for _, entry := range []string{"acme/" + strings.Repeat("r", 190) + "#1", strings.Repeat("a", 200)} {
		specs := dependencySpecs(nil)
		specs[0].AfterItems = []string{entry}
		_, err := h.eng.ProposePlan(ctx(), "pat", "", "I1", specs, "")
		reason := "invalid plan: " + err.Error()
		if len(reason) > flow.GiveUpReasonLimit || !strings.Contains(reason, entry) {
			t.Fatalf("%d bytes for %q", len(reason), reason)
		}
	}
}

func TestAfterItemsRefusalRecognisesPullRequestsNamedByAnItem(t *testing.T) {
	h := newHarness(t, nil)
	h.intake(flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", PRs: []string{"acme/other#12"}}, flow.BacklogItem{Ref: "ACME-2", Title: "Import", Owner: "pat"})
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I2"))
	for _, entry := range []string{"12", "#12", "acme/other#12", "https://github.com/acme/other/pull/12"} {
		specs := dependencySpecs(nil)
		specs[0].AfterItems = []string{entry}
		_, err := h.eng.ProposePlan(ctx(), "pat", "", "I2", specs, "")
		want := "item ACME-2 lists after " + entry + ", which is a pull request; " + afterRefusalForm
		if got := afterRefusalMessage(t, err); got != want {
			t.Fatalf("message = %q, want %q", got, want)
		}
	}
}
