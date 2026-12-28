package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func (h *harness) approvedDecision() flow.DecisionRef {
	h.t.Helper()
	ask, revision := h.proposedWithDecisions()
	h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, nil))
	return flow.DecisionRef{AskID: ask, Revision: revision, ResolutionSeq: h.lastEvent(flow.EvPlanApproved).Seq}
}

func TestHandRecordedOutcomeLinkCarriesMarkerActorAndReason(t *testing.T) {
	for _, actor := range []string{"pat", "operator"} {
		t.Run(actor, func(t *testing.T) {
			h := newHarness(t, nil)
			approval := h.approvedDecision()
			h.ok(h.eng.RecordOutcomeLink(ctx(), actor, "", "I1", flow.OutcomeRolledBack, approval, "the rollout was rolled back in production"))
			event := h.lastEvent(flow.EvOutcomeLinkRecorded)
			if event.Actor != actor {
				t.Fatalf("event actor = %q", event.Actor)
			}
			var payload map[string]any
			if err := json.Unmarshal(event.Data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload["item_id"] != "I1" || payload["by"] != actor || payload["reason"] != "the rollout was rolled back in production" {
				t.Fatalf("payload = %v", payload)
			}
			if link := eventOutcomeLink(t, event); link == nil || link.Source != flow.OutcomeHandRecorded || link.Kind != flow.OutcomeRolledBack || link.Decision != approval {
				t.Fatalf("event link = %+v", link)
			}
			want := flow.OutcomeLink{Kind: flow.OutcomeRolledBack, Source: flow.OutcomeHandRecorded, Decision: approval, By: actor, Reason: "the rollout was rolled back in production"}
			for _, eng := range []*flow.Engine{h.eng, h.reload()} {
				var view flow.Item
				eng.View(func(s *flow.State) { view = s.ItemView("I1") })
				if !reflect.DeepEqual(view.OutcomeLinks, []flow.OutcomeLink{want}) {
					t.Fatalf("outcome links = %+v, want %+v", view.OutcomeLinks, want)
				}
				outcome := view.OutcomeOf(approval)
				if outcome.Kind != flow.DecisionPlanApproval || outcome.Outcome != flow.OutcomeRecorded || !reflect.DeepEqual(outcome.Links, []flow.OutcomeLink{want}) {
					t.Fatalf("outcome = %+v", outcome)
				}
				if len(view.DecisionOutcomes) != 1 || view.DecisionOutcomes[0].Outcome != flow.OutcomeRecorded {
					t.Fatalf("decision outcomes = %+v", view.DecisionOutcomes)
				}
			}
		})
	}
}

func TestHostSetLinkCarriesNoActorOrReason(t *testing.T) {
	h := newHarness(t, nil)
	h.approvedDecision()
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "More detail"))
	event := h.lastEvent(flow.EvPlanSentBack)
	if raw := eventLinkJSON(t, event); strings.Contains(raw, `"by"`) || strings.Contains(raw, `"reason"`) {
		t.Fatalf("host-set link gained hand-recorded fields: %s", raw)
	}
	link := eventOutcomeLink(t, event)
	if link == nil || link.Source != flow.OutcomeSetByHost || link.By != "" || link.Reason != "" {
		t.Fatalf("host link = %+v", link)
	}
}

func eventLinkJSON(t *testing.T, event flow.Event) string {
	t.Helper()
	var payload struct {
		OutcomeLink json.RawMessage `json:"outcome_link"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatal(err)
	}
	return string(payload.OutcomeLink)
}

func TestHandRecordedOutcomeLinkRefusals(t *testing.T) {
	h := newHarness(t, nil)
	approval := h.approvedDecision()
	before := h.eng.LastSeq()
	for _, reason := range []string{"", "   ", "\n\t"} {
		_, err := h.eng.RecordOutcomeLink(ctx(), "pat", "", "I1", flow.OutcomeReverted, approval, reason)
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), "needs a reason") {
			t.Fatalf("blank reason refusal = %v", err)
		}
	}
	for _, reason := range []string{strings.Repeat("x", 2001), "bad\x00text", "token mrt_R1_" + strings.Repeat("a", 43)} {
		_, err := h.eng.RecordOutcomeLink(ctx(), "pat", "", "I1", flow.OutcomeReverted, approval, reason)
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), "at most 2000 characters") {
			t.Fatalf("reason %.20q refusal = %v", reason, err)
		}
	}
	h.ok(h.eng.RecordOutcomeLink(ctx(), "pat", "", "I1", flow.OutcomeReverted, approval, strings.Repeat("x", 2000)))
	before = h.eng.LastSeq()
	_, err := h.eng.RecordOutcomeLink(ctx(), "pat", "", "I1", flow.OutcomeKind("undone"), approval, "why")
	wantCode(t, err, flow.CodeInvalid)
	_, err = h.eng.RecordOutcomeLink(ctx(), "pat", "", "I1", flow.OutcomeReverted, flow.DecisionRef{AskID: approval.AskID, Revision: approval.Revision, ResolutionSeq: approval.ResolutionSeq + 1}, "why")
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.RecordOutcomeLink(ctx(), "pat", "", "I9", flow.OutcomeReverted, approval, "why")
	wantCode(t, err, flow.CodeNotFound)
	_, err = h.eng.RecordOutcomeLink(ctx(), "outsider", "", "I1", flow.OutcomeReverted, approval, "why")
	wantCode(t, err, flow.CodeForbidden)

	claimed := h.ok(h.eng.Claim(flow.WithAuth(ctx(), "https://example.com", "runner"), "runner", "", "runner", "", ""))
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	before = h.eng.LastSeq()
	_, err = h.eng.RecordOutcomeLink(flow.WithRunGrant(ctx(), grant), "pat", "", "I1", flow.OutcomeReverted, approval, "why")
	wantCode(t, err, flow.CodeForbidden)
	if !strings.Contains(err.Error(), "run token") {
		t.Fatalf("run token refusal = %v", err)
	}
	if h.eng.LastSeq() != before || len(h.itemView("I1").OutcomeLinks) != 1 {
		t.Fatal("a refused outcome link wrote events")
	}
}

func TestHandRecordedOutcomeLinkNeedsActiveOwnerOrOperatorUnderSignIn(t *testing.T) {
	h := newHarness(t, nil)
	approval := h.approvedDecision()
	h.cfg.SignIn = true
	h.eng = h.reload()
	before := h.eng.LastSeq()
	for _, actor := range []string{"pat", "sam"} {
		_, err := h.eng.RecordOutcomeLink(ctx(), actor, "", "I1", flow.OutcomeReopened, approval, "why")
		wantCode(t, err, flow.CodeForbidden)
	}
	if h.eng.LastSeq() != before {
		t.Fatal("a refused outcome link wrote events")
	}
	h.ok(h.eng.AddOwner(ctx(), "operator", "", flow.DefaultWorkstream, "pat"))
	h.ok(h.eng.AddOwner(ctx(), "operator", "", flow.DefaultWorkstream, "sam"))
	_, err := h.eng.RecordOutcomeLink(ctx(), "sam", "", "I1", flow.OutcomeReopened, approval, "why")
	wantCode(t, err, flow.CodeForbidden)
	h.ok(h.eng.RecordOutcomeLink(ctx(), "pat", "", "I1", flow.OutcomeReopened, approval, "why"))
	h.ok(h.eng.RecordOutcomeLink(ctx(), "operator", "", "I1", flow.OutcomeRolledBack, approval, "rolled back"))
	if links := h.itemView("I1").OutcomeLinks; len(links) != 2 || links[0].By != "pat" || links[1].By != "operator" {
		t.Fatalf("links = %+v", links)
	}
}

func TestHandRecordedOutcomeLinkRetryRecordsOnce(t *testing.T) {
	h := newHarness(t, nil)
	approval := h.approvedDecision()
	first := h.ok(h.eng.RecordOutcomeLink(ctx(), "pat", "req-1", "I1", flow.OutcomeReversed, approval, "why"))
	again := h.ok(h.eng.RecordOutcomeLink(ctx(), "pat", "req-1", "I1", flow.OutcomeReversed, approval, "why"))
	if first.Duplicate || !again.Duplicate || len(h.itemView("I1").OutcomeLinks) != 1 {
		t.Fatalf("first %+v again %+v links %+v", first, again, h.itemView("I1").OutcomeLinks)
	}
	for _, changed := range []struct {
		kind   flow.OutcomeKind
		reason string
	}{{flow.OutcomeReopened, "why"}, {flow.OutcomeReversed, "another reason"}} {
		_, err := h.eng.RecordOutcomeLink(ctx(), "pat", "req-1", "I1", changed.kind, approval, changed.reason)
		wantCode(t, err, flow.CodeConflict)
	}
	if links := h.itemView("I1").OutcomeLinks; len(links) != 1 {
		t.Fatalf("a reused request ID with other arguments changed the links: %+v", links)
	}
}

func TestOutcomeLinkRecordedIsForwardOnly(t *testing.T) {
	h := newHarness(t, nil)
	approval := h.approvedDecision()
	older, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	beforeLink := h.itemView("I1")
	h.ok(h.eng.RecordOutcomeLink(ctx(), "pat", "", "I1", flow.OutcomeRolledBack, approval, "rolled back"))
	live := h.itemView("I1")

	olderStore := store.NewMemory()
	if _, err := olderStore.Append(ctx(), older); err != nil {
		t.Fatal(err)
	}
	replayed, err := flow.NewEngine(ctx(), h.cfg, olderStore, h.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	var olderView flow.Item
	replayed.View(func(s *flow.State) { olderView = s.ItemView("I1") })
	if !reflect.DeepEqual(olderView, beforeLink) {
		t.Fatalf("a log without the event replays differently:\n got %+v\nwant %+v", olderView, beforeLink)
	}
	if outcome := olderView.OutcomeOf(approval); outcome.Outcome != flow.NoRecordedOutcome {
		t.Fatalf("older log outcome = %+v", outcome)
	}

	h.replayWithoutFields(map[string]string{flow.EvOutcomeLinkRecorded: "outcome_link"})
	stripped := h.itemView("I1")
	if len(stripped.OutcomeLinks) != 0 || stripped.OutcomeOf(approval).Outcome != flow.NoRecordedOutcome {
		t.Fatalf("stripped replay links = %+v", stripped.OutcomeLinks)
	}
	live.OutcomeLinks, live.DecisionOutcomes = nil, nil
	stripped.DecisionOutcomes = nil
	if !reflect.DeepEqual(live, stripped) {
		t.Fatalf("replay without the link changed the item:\n got %+v\nwant %+v", stripped, live)
	}
}
