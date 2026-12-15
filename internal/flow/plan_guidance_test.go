package flow_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestSendBackHistoryReachesNextPlanningBrief(t *testing.T) {
	for _, test := range []struct {
		name string
		gate *flow.PlanGate
		kind string
	}{
		{"declined", nil, flow.SendBackDeclined},
		{"withdrawn", &flow.PlanGate{Approval: "never"}, flow.SendBackWithdrawn},
	} {
		t.Run(test.name, func(t *testing.T) {
			var h *harness
			if test.gate == nil {
				h = newHarness(t, nil)
			} else {
				h = planGateHarness(t, *test.gate, intp(1))
			}
			items := sourceItems(1)
			if test.gate == nil {
				h.intake(items...)
			}
			var want []flow.SendBack
			for round := 1; round <= 3; round++ {
				proposeWithToken(h, claimGatePlan(h))
				reason := fmt.Sprintf("round %d: split the export\n\n- keep CSV first\n\t- %s", round, strings.Repeat("é", 3000))
				notice := h.item("I1").AutoApproval
				kind := flow.SendBackDeclined
				if round == 1 {
					kind = test.kind
				}
				revision := h.item("I1").ProposalRevision
				h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", reason))
				want = append(want, flow.SendBack{Revision: revision, Kind: kind, Reason: reason, By: "pat", At: h.clock.Now()})
				if notice != nil {
					h.eng.View(func(state *flow.State) {
						if answer := state.Flags[notice.NoticeID].Answer; answer != fmt.Sprintf("round %d: split the export…", round) {
							t.Fatal(answer)
						}
					})
				}
			}
			if got := h.item("I1").SendBacks; !reflect.DeepEqual(got, want) || h.item("I1").SendBackReason != want[2].Reason {
				t.Fatal(got)
			}
			if test.gate == nil {
				items[0].Intent = "new intent"
				wantEventTypes(t, h.intake(items...), flow.EvItemUpdated)
				for index := range want {
					want[index].SourceChanged = true
				}
			}
			before := h.item("I1")
			h.eng = h.reload()
			if !reflect.DeepEqual(before, h.item("I1")) || !reflect.DeepEqual(before.SendBacks, want) {
				t.Fatal(before.SendBacks)
			}
			claim := claimGatePlan(h)
			h.eng.View(func(state *flow.State) {
				history, ok := state.PlanHistoryOf(claim.RunID)
				if !ok || !reflect.DeepEqual(history.SendBacks, want) || history.SendBackReason != want[2].Reason {
					t.Fatal(history)
				}
			})
		})
	}
}

func TestSendBackSummary(t *testing.T) {
	long := strings.Repeat("é", 400)
	for reason, want := range map[string]string{
		"Split the export":                 "Split the export",
		"\n  Split the export \nby format": "Split the export…",
		long:                               long[:496] + "…",
	} {
		if got := flow.SendBackSummary(reason); got != want || len(got) > 500 {
			t.Fatalf("%q: got %q, want %q", reason, got, want)
		}
	}
}

func TestOwnerRevisesCriteriaWhilePlanningIsIdle(t *testing.T) {
	h := newHarness(t, nil)
	items := sourceItems(1)
	items[0].Criteria = []string{"source criterion"}
	h.intake(items...)
	revise := func(actor string) error {
		_, err := h.eng.ReviseCriteria(ctx(), actor, "", criteriaRequest("I1", 0, "owner criterion", "second owner criterion"))
		return err
	}
	claim := claimGatePlan(h)
	wantCode(t, revise("pat"), flow.CodeConflict)
	proposeWithToken(h, claim)
	if len(h.item("I1").Proposal) == 0 {
		t.Fatal("no pending proposal")
	}
	wantCode(t, revise("pat"), flow.CodeConflict)
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "Cover the CSV case"))
	wantCode(t, revise("sam"), flow.CodeForbidden)
	if err := revise("pat"); err != nil {
		t.Fatal(err)
	}
	h.intake(items...)
	want := []string{"owner criterion", "second owner criterion"}
	if it := h.item("I1"); !reflect.DeepEqual(it.Criteria, want) || it.CriteriaRevision != 1 || it.CriteriaRevisedBy != "pat" || it.SendBackReasonStale || it.Status != flow.ItemPlanning {
		t.Fatal(it)
	}
	before := h.item("I1")
	h.eng = h.reload()
	if !reflect.DeepEqual(before, h.item("I1")) {
		t.Fatal("criteria revision replay differs")
	}
	next := claimGatePlan(h)
	if brief := issuedDependencyBrief(h, next.RunID); !reflect.DeepEqual(brief.Item.Criteria, want) {
		t.Fatal(brief.Item)
	}
}

func sendBackCriteria(revision int64, criteria ...string) *flow.SendBackCriteria {
	return &flow.SendBackCriteria{Revision: &revision, Criteria: criteria}
}

func TestSendBackRevisesCriteriaAtomically(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Operators = []string{"operator"} })
	items := sourceItems(1)
	items[0].Criteria = []string{"source criterion"}
	h.intake(items...)
	proposeWithToken(h, claimGatePlan(h))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", gateTestSlices, "sam"))
	revision := h.item("I1").ProposalRevision
	reason := "Cover the CSV case\nand keep one export"
	want := []string{"exports CSV", "keeps one export"}
	before := h.eng.LastSeq()
	for _, test := range []struct {
		actor    string
		criteria *flow.SendBackCriteria
		code     flow.ErrorCode
	}{
		{"sam", sendBackCriteria(0, want...), flow.CodeForbidden},
		{"pat", sendBackCriteria(1, want...), flow.CodeConflict},
		{"pat", sendBackCriteria(0, " "), flow.CodeInvalid},
		{"pat", &flow.SendBackCriteria{Criteria: want}, flow.CodeInvalid},
	} {
		_, err := h.eng.SendBackPlanWithCriteria(ctx(), test.actor, "", "I1", reason, &revision, test.criteria)
		wantCode(t, err, test.code)
	}
	if h.eng.LastSeq() != before || len(h.item("I1").Proposal) == 0 {
		t.Fatal("a refused send-back wrote events")
	}
	result := h.ok(h.eng.SendBackPlanWithCriteria(ctx(), "pat", "send-back", "I1", reason, &revision, sendBackCriteria(0, want...)))
	wantEventTypes(t, result, flow.EvFlagResolved, flow.EvPlanDeclined, flow.EvCriteriaRevised)
	if replay := h.ok(h.eng.SendBackPlanWithCriteria(ctx(), "pat", "send-back", "I1", reason, &revision, sendBackCriteria(0, want...))); !replay.Duplicate {
		t.Fatal(replay)
	}
	for _, other := range []*flow.SendBackCriteria{nil, sendBackCriteria(0, "other")} {
		_, err := h.eng.SendBackPlanWithCriteria(ctx(), "pat", "send-back", "I1", reason, &revision, other)
		wantCode(t, err, flow.CodeConflict)
	}
	it := h.item("I1")
	if !reflect.DeepEqual(it.Criteria, want) || it.CriteriaRevision != 1 || it.CriteriaRevisedBy != "pat" || it.CriteriaRevisedReason != "Cover the CSV case…" ||
		len(it.SendBacks) != 1 || it.SendBacks[0].CriteriaRevision != 1 || it.SendBacks[0].Reason != reason || len(it.Proposal) != 0 {
		t.Fatal(it)
	}
	h.intake(items...)
	if it := h.item("I1"); !reflect.DeepEqual(it.Criteria, want) || it.SendBackReasonStale {
		t.Fatal(it)
	}
	next := claimGatePlan(h)
	if brief := issuedDependencyBrief(h, next.RunID); !reflect.DeepEqual(brief.Item.Criteria, want) {
		t.Fatal(brief.Item)
	}
	h.eng.View(func(state *flow.State) {
		if history, _ := state.PlanHistoryOf(next.RunID); len(history.SendBacks) != 1 || history.SendBacks[0].CriteriaRevision != 1 {
			t.Fatal(history)
		}
	})
}

func TestSendBackWithUnchangedCriteriaWritesNoRevision(t *testing.T) {
	h := newHarness(t, nil)
	items := sourceItems(1)
	items[0].Criteria = []string{"source criterion"}
	h.intake(items...)
	proposeWithToken(h, claimGatePlan(h))
	result := h.ok(h.eng.SendBackPlanWithCriteria(ctx(), "pat", "same", "I1", "Again", nil, sendBackCriteria(0, "source criterion")))
	wantEventTypes(t, result, flow.EvFlagResolved, flow.EvPlanDeclined)
	if replay := h.ok(h.eng.SendBackPlanWithCriteria(ctx(), "pat", "same", "I1", "Again", nil, sendBackCriteria(0, "source criterion"))); !replay.Duplicate {
		t.Fatal(replay)
	}
	for _, other := range []*flow.SendBackCriteria{nil, sendBackCriteria(0, "new criterion"), sendBackCriteria(1, "source criterion")} {
		_, err := h.eng.SendBackPlanWithCriteria(ctx(), "pat", "same", "I1", "Again", nil, other)
		wantCode(t, err, flow.CodeConflict)
	}
	if it := h.item("I1"); it.CriteriaRevision != 0 || it.SendBacks[0].CriteriaRevision != 0 {
		t.Fatal(it)
	}
}

func TestSendBackRetryCannotAddCriteria(t *testing.T) {
	h := newHarness(t, nil)
	h.intake(sourceItems(1)...)
	proposeWithToken(h, claimGatePlan(h))
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "plain", "I1", "Again"))
	_, err := h.eng.SendBackPlanWithCriteria(ctx(), "pat", "plain", "I1", "Again", nil, sendBackCriteria(0, "new criterion"))
	wantCode(t, err, flow.CodeConflict)
	if it := h.item("I1"); it.CriteriaRevision != 0 || it.Criteria != nil {
		t.Fatal(it)
	}
}

func TestWithdrawalRevisesCriteria(t *testing.T) {
	h := planGateHarness(t, flow.PlanGate{Approval: "never"}, intp(1))
	proposeWithToken(h, claimGatePlan(h))
	if h.item("I1").AutoApproval == nil {
		t.Fatal("plan was not approved automatically")
	}
	h.ok(h.eng.SendBackPlanWithCriteria(ctx(), "pat", "", "I1", "Rework it", nil, sendBackCriteria(0, "new criterion")))
	if it := h.item("I1"); !reflect.DeepEqual(it.Criteria, []string{"new criterion"}) || it.SendBacks[0].Kind != flow.SendBackWithdrawn || it.SendBacks[0].CriteriaRevision != 1 {
		t.Fatal(it)
	}
	h.eng = h.reload()
	if it := h.item("I1"); !reflect.DeepEqual(it.Criteria, []string{"new criterion"}) || it.SendBacks[0].CriteriaRevision != 1 {
		t.Fatal(it)
	}
}

func TestAmendDeclineRefusesCriteria(t *testing.T) {
	h := amendHarness(t, false, true)
	claim, _ := claimAmend(h, "pat", "", "I1")
	h.ok(h.eng.ProposePlanForRun(ctx(), "pat", "", claim.RunID, "I1", amendPatch()))
	h.ok(h.eng.ProposePlan(ctx(), "pat", "", "I1", amendPatch(), "sam"))
	current := h.item("I1").Amend.Revision
	_, err := h.eng.SendBackPlanWithCriteria(ctx(), "sam", "", "I1", "Revise", &current, sendBackCriteria(0, "new"))
	wantCode(t, err, flow.CodeConflict)
	if it := h.item("I1"); !it.AmendPending() {
		t.Fatal("amend was declined")
	}
}
