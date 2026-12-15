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
