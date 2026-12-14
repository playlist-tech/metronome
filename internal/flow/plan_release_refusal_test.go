package flow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

const partialRolloutRefusal = `rollout step 2 is the last step, so its audience must be everyone or 100%, not "25%"`

func rolloutEndingAt(last string) *flow.ReleaseSpec {
	return &flow.ReleaseSpec{Name: "Bulk archive", Owner: "linus", Hypothesis: "Admins archive without tickets.", Rollout: &flow.ReleaseRollout{
		Flag: "bulk-archive", OldPath: "archive/legacy.go", Rollback: "turn bulk-archive off",
		Steps: []flow.RolloutStep{
			{Audience: "internal", HealthCheck: "archive errors", Observe: "1h"},
			{Audience: last, HealthCheck: "archive errors", Observe: "1h"},
		},
	}}
}

func (h *harness) storeLegacyProposedRelease(itemID string) {
	h.t.Helper()
	data, err := json.Marshal(map[string]any{"item_id": itemID, "choice": flow.ReleaseChoice{New: rolloutEndingAt("25%")}})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.store.Append(ctx(), []flow.Event{{ID: "fixture-legacy-release-" + itemID, Type: flow.EvReleaseProposed, At: h.clock.Now(), Data: data}}); err != nil {
		h.t.Fatal("storing a release proposed before rollouts had to reach everyone:", err)
	}
	h.eng = h.reload()
}

func (h *harness) legacyPlanProposal() {
	h.t.Helper()
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", gateTestSlices, "pat"))
	h.storeLegacyProposedRelease("I1")
}

func (h *harness) requireRefusedApproval(err error, seq int64) {
	h.t.Helper()
	wantCode(h.t, err, flow.CodeInvalid)
	if !strings.Contains(err.Error(), partialRolloutRefusal) || !strings.Contains(err.Error(), "plan for I1 cannot be approved") {
		h.t.Fatalf("refusal does not name the rollout problem: %v", err)
	}
	h.requireStillPlanning(seq)
}

func (h *harness) requireStillPlanning(seq int64) {
	h.t.Helper()
	if h.eng.LastSeq() != seq {
		h.t.Fatal("a refused approval appended events")
	}
	it := h.item("I1")
	if it.Status != flow.ItemPlanning || len(it.Slices) != 0 || it.PlannedRelease != "" || it.ProposedRelease == nil || len(it.Proposal) == 0 {
		h.t.Fatalf("I1 = %s slices=%v release=%q proposed=%+v; want it planning with its proposal and release choice kept", it.Status, it.Slices, it.PlannedRelease, it.ProposedRelease)
	}
	h.eng.View(func(s *flow.State) {
		if len(s.PlannedReleases) != 0 || len(s.Slices) != 0 {
			h.t.Fatalf("refused approval left %d releases and %d slices", len(s.PlannedReleases), len(s.Slices))
		}
	})
}

func TestApprovingAPlanWhoseStoredReleaseStopsShortOfEveryoneIsRefused(t *testing.T) {
	h := newHarness(t, nil)
	h.legacyPlanProposal()
	seq := h.eng.LastSeq()
	_, err := h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(2))
	h.requireRefusedApproval(err, seq)

	revision := h.item("I1").ProposalRevision
	_, err = h.eng.ApprovePlanAtRevision(ctx(), "pat", "", "I1", intp(2), &revision)
	h.requireRefusedApproval(err, seq)

	h.ok(h.eng.ProposePlanWithRelease(ctx(), "planner", "", "I1", gateTestSlices, nil, "pat", &flow.ReleaseChoice{New: rolloutEndingAt("everyone")}))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(2)))
	if it := h.item("I1"); it.Status != flow.ItemExecuting || it.PlannedRelease != "REL1" || len(it.Slices) != len(gateTestSlices) {
		t.Fatalf("I1 = %s in %q with %v after fixing the rollout", it.Status, it.PlannedRelease, it.Slices)
	}
}

func TestConfirmingAPlanApprovalProposalWhoseReleaseIsInvalidIsRefused(t *testing.T) {
	h := newHarness(t, nil)
	h.legacyPlanProposal()
	created := h.ok(h.eng.ProposeAction(proposalAuth("bot"), "bot", "", planRequest(`{}`)))
	seq := h.eng.LastSeq()
	_, err := h.eng.ConfirmAction(proposalAuth("pat"), "pat", "", created.ProposalID)
	h.requireRefusedApproval(err, seq)
	proposalStatus(h, created.ProposalID, "pending")
}

func TestPlanGateDoesNotApproveAPlanWhoseReleaseIsInvalid(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.backlog(1)
	claimed := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "planner-1", "", "I1"))
	claim, _ := flow.PlanClaimFrom(claimed)
	h.storeLegacyProposedRelease("I1")
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	proposed := h.ok(h.eng.ProposeRunPlanWithRelease(flow.WithRunGrant(ctx(), grant), "planner", "", claim.RunID, "I1", gateTestSlices, nil, nil, false))
	if !strings.Contains(strings.Join(proposed.Notes, "\n"), partialRolloutRefusal) {
		t.Fatalf("the proposal does not say why the gate held the plan: %v", proposed.Notes)
	}
	for _, ev := range proposed.Events {
		if ev.Type == flow.EvPlanApproved || ev.Type == flow.EvPlanAutoApproved || ev.Type == flow.EvPlannedReleaseCreated {
			t.Fatalf("the plan gate approved a plan whose release is invalid: %s", ev.Type)
		}
	}
	h.requireStillPlanning(h.eng.LastSeq())
	if it := h.item("I1"); it.AutoApproval != nil {
		t.Fatalf("auto approval = %+v", it.AutoApproval)
	}
	if question := h.openFlagQuestion("I1", flow.AskApprove); question == "" {
		t.Fatal("the held plan has no approval ask for a person")
	}
	_, err = h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil)
	h.requireRefusedApproval(err, h.eng.LastSeq())
}

func TestPlanGateApprovesAPlanWhoseReleaseReachesEveryone(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.backlog(1)
	claimed := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "planner-1", "", "I1"))
	claim, _ := flow.PlanClaimFrom(claimed)
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.ProposeRunPlanWithRelease(flow.WithRunGrant(ctx(), grant), "planner", "", claim.RunID, "I1", gateTestSlices, nil, &flow.ReleaseChoice{New: rolloutEndingAt("100%")}, false))
	if it := h.item("I1"); it.Status != flow.ItemExecuting || it.PlannedRelease != "REL1" || it.AutoApproval == nil {
		t.Fatalf("I1 = %s in %q auto=%+v; want it approved by the gate into REL1", it.Status, it.PlannedRelease, it.AutoApproval)
	}
}
