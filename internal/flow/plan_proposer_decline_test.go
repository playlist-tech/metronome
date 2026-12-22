package flow_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func proposerDeclineHarness(t *testing.T, source string) (*harness, string) {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.SignIn = true })
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"default": {"pat"}}))
	for _, actor := range []string{"sam", "lee", "eve"} {
		h.ok(h.eng.AddCollaborator(ctx(), "pat", "", "default", actor))
	}
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "always"}))
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", PredictedTier: intp(1)}}))
	if source == "hand" {
		h.ok(h.eng.StartPlan(ctx(), "pat", "", "default", "I1"))
		h.ok(h.eng.ProposePlan(ctx(), "sam", "", "I1", gateTestSlices, "lee"))
	} else {
		claim := claimGatePlanAs(h, "sam")
		h.ok(h.eng.ProposePlanForRun(ctx(), "sam", "", claim.RunID, "I1", gateTestSlices))
	}
	var askID string
	h.eng.View(func(state *flow.State) {
		for _, f := range state.Flags {
			if f.Ask == flow.AskApprove && !f.Closed {
				askID = f.ID
			}
		}
	})
	if askID == "" {
		t.Fatal("no approval ask")
	}
	return h, askID
}

func TestProposerCanDeclineButNotApproveOwnPlan(t *testing.T) {
	const reason = "Split the export"
	for _, source := range []string{"hand", "claimant"} {
		declined := func(t *testing.T, h *harness, askID, wantReason string) {
			t.Helper()
			item := h.item("I1")
			flag := h.flag(askID)
			if item.Status != flow.ItemPlanning || len(item.Proposal) != 0 || item.ProposalSource != "" || item.HandProposer != "" ||
				item.ProposedBy != "" || item.SendBackReason != wantReason || !flag.Closed || flag.Answer != "closed: the plan was declined" {
				t.Fatal(item, flag)
			}
		}
		t.Run(source+" send-back", func(t *testing.T) {
			h, askID := proposerDeclineHarness(t, source)
			wantEventTypes(t, h.ok(h.eng.SendBackPlan(ctx(), "sam", "", "I1", reason)), flow.EvFlagResolved, flow.EvPlanDeclined)
			declined(t, h, askID, reason)
			h.eng = h.reload()
			declined(t, h, askID, reason)
		})
		t.Run(source+" answer", func(t *testing.T) {
			h, askID := proposerDeclineHarness(t, source)
			for _, invalid := range []string{" ", "bad\x00"} {
				result, err := h.eng.ResolveFlagAsOwner(ctx(), "sam", "", askID, invalid, "")
				wantCode(t, err, flow.CodeInvalid)
				wantEventTypes(t, result)
			}
			wantEventTypes(t, h.ok(h.eng.ResolveFlagAsOwner(ctx(), "sam", "", askID, "no", "")), flow.EvFlagResolved, flow.EvPlanDeclined)
			declined(t, h, askID, "no")
			h.eng = h.reload()
			declined(t, h, askID, "no")
		})
		t.Run(source+" proposer cannot approve", func(t *testing.T) {
			h, askID := proposerDeclineHarness(t, source)
			before := h.item("I1")
			result, err := h.eng.ApprovePlan(ctx(), "sam", "", "I1", nil)
			if err == nil {
				t.Fatal("proposer approved their own plan")
			}
			wantEventTypes(t, result)
			if got := h.item("I1"); got.Status != before.Status || len(got.Proposal) != len(before.Proposal) || h.flag(askID).Closed {
				t.Fatal(got)
			}
		})
		t.Run(source+" others stay refused", func(t *testing.T) {
			h, askID := proposerDeclineHarness(t, source)
			result, err := h.eng.SendBackPlan(ctx(), "eve", "", "I1", reason)
			wantCode(t, err, flow.CodeForbidden)
			wantEventTypes(t, result)
			result, err = h.eng.ResolveFlagAsOwner(ctx(), "eve", "", askID, "no", "")
			wantCode(t, err, flow.CodeConflict)
			wantEventTypes(t, result)
			if !strings.Contains(err.Error(), "metronome plan send-back I1") {
				t.Fatal(err)
			}
			result, err = h.eng.ResolveFlagAsOwner(ctx(), "pat", "", askID, "no", "")
			wantCode(t, err, flow.CodeConflict)
			wantEventTypes(t, result)
			if h.flag(askID).Closed || len(h.item("I1").Proposal) == 0 {
				t.Fatal("plan was declined")
			}
		})
	}
}

func (h *harness) flag(id string) flow.Flag {
	var out flow.Flag
	h.eng.View(func(s *flow.State) { out = *s.Flags[id] })
	return out
}

// A proposer who has since lost their workstream role and does not own the approval ask cannot answer it,
// because answering is gated by canAnswerAsk; plan send-back, gated by canSendBackPlan, still lets them decline.
func TestProposerOutsideWorkstreamDeclinesOnlyBySendBack(t *testing.T) {
	const reason = "Split the export"
	for _, source := range []string{"hand", "claimant"} {
		t.Run(source, func(t *testing.T) {
			h, askID := proposerDeclineHarness(t, source)
			h.ok(h.eng.RemoveCollaborator(ctx(), "pat", "", "default", "sam"))
			if owner := h.flag(askID).Owner; owner == "sam" {
				t.Fatalf("approval ask is owned by the proposer: %s", owner)
			}
			result, err := h.eng.ResolveFlagAsOwner(ctx(), "sam", "", askID, "no", "")
			wantCode(t, err, flow.CodeForbidden)
			wantEventTypes(t, result)
			if h.flag(askID).Closed || len(h.item("I1").Proposal) == 0 {
				t.Fatal("answer declined the plan")
			}
			wantEventTypes(t, h.ok(h.eng.SendBackPlan(ctx(), "sam", "", "I1", reason)), flow.EvFlagResolved, flow.EvPlanDeclined)
			item := h.item("I1")
			flag := h.flag(askID)
			if item.Status != flow.ItemPlanning || len(item.Proposal) != 0 || item.SendBackReason != reason || !flag.Closed {
				t.Fatal(item, flag)
			}
		})
	}
}

// A proposer answering an item-level approve ask that is not the plan's own approval ask gets the
// conflict refusal: the plan stays pending and nothing is closed.
func TestProposerAnsweringUnrelatedApproveAskDoesNotDeclinePlan(t *testing.T) {
	h, planAsk := proposerDeclineHarness(t, "hand")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskApprove, "Ship the fix-forward?", "sam"))
	var otherAsk string
	h.eng.View(func(state *flow.State) {
		for _, f := range state.Flags {
			if f.Ask == flow.AskApprove && !f.Closed && f.ID != planAsk {
				otherAsk = f.ID
			}
		}
	})
	if otherAsk == "" {
		t.Fatal("no unrelated approve ask raised")
	}
	if h.item("I1").ProposalFlag != planAsk {
		t.Fatal("plan ask changed", h.item("I1").ProposalFlag, planAsk)
	}
	result, err := h.eng.ResolveFlagAsOwner(ctx(), "sam", "", otherAsk, "no", "")
	wantCode(t, err, flow.CodeConflict)
	wantEventTypes(t, result)
	if !strings.Contains(err.Error(), "asks for plan approval") {
		t.Fatal(err)
	}
	item := h.item("I1")
	if item.Status != flow.ItemPlanning || len(item.Proposal) == 0 || item.ProposalFlag != planAsk || h.flag(planAsk).Closed || h.flag(otherAsk).Closed {
		t.Fatal(item, h.flag(planAsk), h.flag(otherAsk))
	}
}

// The proposer answers the plan's own approval ask with an owner and a stable request ID, as the MCP answer_ask
// tool and the board do. Retrying that request ID returns the duplicate success and records nothing new.
func TestProposerDeclineByAnswerReplaysOnRetry(t *testing.T) {
	for _, source := range []string{"hand", "claimant"} {
		t.Run(source, func(t *testing.T) {
			h, askID := proposerDeclineHarness(t, source)
			owner := h.flag(askID).Owner
			first := h.ok(h.eng.ResolveFlagAsOwner(ctx(), "sam", "decline-1", askID, "no", owner))
			wantEventTypes(t, first, flow.EvFlagResolved, flow.EvPlanDeclined)
			if first.Duplicate {
				t.Fatal("first decline reported as a duplicate")
			}
			before, err := h.store.Load(ctx())
			if err != nil {
				t.Fatal(err)
			}
			item, flag := h.item("I1"), h.flag(askID)
			for _, eng := range []*flow.Engine{h.eng, h.reload()} {
				retry := h.ok(eng.ResolveFlagAsOwner(ctx(), "sam", "decline-1", askID, "no", owner))
				if !retry.Duplicate {
					t.Fatal("retry was not reported as a duplicate")
				}
				wantEventTypes(t, retry, flow.EvFlagResolved, flow.EvPlanDeclined)
			}
			after, err := h.store.Load(ctx())
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Fatalf("retry recorded %d new events", len(after)-len(before))
			}
			if got := h.item("I1"); got.Status != item.Status || got.SendBackReason != item.SendBackReason || len(got.Proposal) != len(item.Proposal) || h.flag(askID).Answer != flag.Answer {
				t.Fatal(got, h.flag(askID))
			}
		})
	}
}

// A request ID the proposer used to decline the plan by answering cannot be reused for another command:
// a different answer or a different actor still conflicts.
func TestProposerDeclineByAnswerRequestIDStaysBoundToThatCommand(t *testing.T) {
	h, askID := proposerDeclineHarness(t, "hand")
	owner := h.flag(askID).Owner
	h.ok(h.eng.ResolveFlagAsOwner(ctx(), "sam", "decline-1", askID, "no", owner))
	before, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() (flow.Result, error){
		"different answer": func() (flow.Result, error) {
			return h.eng.ResolveFlagAsOwner(ctx(), "sam", "decline-1", askID, "yes", owner)
		},
		"different actor": func() (flow.Result, error) {
			return h.eng.ResolveFlagAsOwner(ctx(), "lee", "decline-1", askID, "no", owner)
		},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := run()
			wantCode(t, err, flow.CodeConflict)
			if !strings.Contains(err.Error(), "used for a different command") {
				t.Fatal(err)
			}
			wantEventTypes(t, result)
		})
	}
	after, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("conflicting retries recorded %d new events", len(after)-len(before))
	}
}
