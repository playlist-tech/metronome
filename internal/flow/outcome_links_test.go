package flow_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) outcomeLog() []flow.Event {
	h.t.Helper()
	events, err := h.store.Load(ctx())
	if err != nil {
		h.t.Fatal(err)
	}
	return events
}

func (h *harness) lastEvent(eventType string) flow.Event {
	h.t.Helper()
	events := h.outcomeLog()
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == eventType {
			return events[i]
		}
	}
	h.t.Fatalf("no %s event", eventType)
	return flow.Event{}
}

func eventOutcomeLink(t *testing.T, event flow.Event) *flow.OutcomeLink {
	t.Helper()
	var payload struct {
		OutcomeLink *flow.OutcomeLink `json:"outcome_link"`
	}
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.OutcomeLink
}

func withoutOutcomeLinks(t *testing.T, events []flow.Event) []flow.Event {
	t.Helper()
	out := make([]flow.Event, len(events))
	for i, event := range events {
		out[i] = event
		var data map[string]json.RawMessage
		if json.Unmarshal(event.Data, &data) != nil {
			continue
		}
		if _, held := data["outcome_link"]; !held {
			continue
		}
		delete(data, "outcome_link")
		var err error
		if out[i].Data, err = json.Marshal(data); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (h *harness) approvalAsk(itemID string) string {
	h.t.Helper()
	for _, flag := range h.inbox("pat") {
		if flag.Ask == flow.AskApprove && flag.Subject.ID == itemID && !flag.Closed {
			return flag.ID
		}
	}
	h.t.Fatalf("no open approval ask for %s", itemID)
	return ""
}

func (h *harness) proposedWithDecisions() (ask string, revision int64) {
	h.t.Helper()
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "planner", "", "", "I1"))
	h.ok(h.eng.ProposePlanWithDecisions(ctx(), "planner", "", "I1", amendSpecs, exampleDecisions(), ""))
	return h.approvalAsk("I1"), h.lastEvent(flow.EvPlanProposed).Seq
}

func (h *harness) resolveSignoffWithoutFinishing(flagID string) {
	h.t.Helper()
	data, err := json.Marshal(map[string]string{"flag_id": flagID, "answer": flow.SignoffAnswer, "resolution": "answered"})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.store.Append(ctx(), []flow.Event{{ID: "recorded-signoff", Type: flow.EvFlagResolved, At: h.clock.Now(), Actor: "pat", Data: data}}); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
}

type linkCase struct {
	name     string
	run      func(h *harness) (undo string, want flow.DecisionRef)
	kind     flow.OutcomeKind
	decision string
}

var hostSetLinkCases = []linkCase{
	{
		name: "plan sent back after a person's approval", kind: flow.OutcomeReopened, decision: flow.DecisionPlanApproval,
		run: func(h *harness) (string, flow.DecisionRef) {
			ask, revision := h.proposedWithDecisions()
			h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, nil))
			approved := h.lastEvent(flow.EvPlanApproved).Seq
			h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "More detail"))
			return flow.EvPlanSentBack, flow.DecisionRef{AskID: ask, Revision: revision, ResolutionSeq: approved}
		},
	},
	{
		name: "plan sent back after an automatic approval", kind: flow.OutcomeReopened, decision: flow.DecisionPlanApproval,
		run: func(h *harness) (string, flow.DecisionRef) {
			h.backlog(1)
			h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
			claim := claimGatePlan(h)
			grant, err := h.eng.RunGrant(claim.RunToken)
			if err != nil {
				h.t.Fatal(err)
			}
			h.ok(h.eng.ProposeRunPlan(flow.WithRunGrant(ctx(), grant), grant.Actor, "", claim.RunID, "I1", amendSpecs, nil))
			var ask string
			var revision int64
			for _, event := range h.outcomeLog() {
				switch event.Type {
				case flow.EvPlanProposed:
					revision = event.Seq
				case flow.EvFlagRaised:
					var raised struct {
						FlagID string       `json:"flag_id"`
						Ask    flow.AskType `json:"ask"`
					}
					if err := json.Unmarshal(event.Data, &raised); err != nil {
						h.t.Fatal(err)
					}
					if raised.Ask == flow.AskApprove && ask == "" {
						ask = raised.FlagID
					}
				}
			}
			if h.item("I1").AutoApproval == nil {
				h.t.Fatal("plan was not approved automatically")
			}
			approved := h.lastEvent(flow.EvPlanApproved).Seq
			h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "Not this way"))
			return flow.EvPlanSentBack, flow.DecisionRef{AskID: ask, Revision: revision, ResolutionSeq: approved}
		},
	},
	{
		name: "plan answer replaced by a later answer edit", kind: flow.OutcomeReversed, decision: flow.DecisionPlanApproval,
		run: func(h *harness) (string, flow.DecisionRef) {
			ask, revision := h.proposedWithDecisions()
			h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, nil))
			approved := h.lastEvent(flow.EvPlanApproved).Seq
			decideAmend(h, "", 1, "Download")
			return flow.EvPlanDecided, flow.DecisionRef{AskID: ask, Revision: revision, ResolutionSeq: approved}
		},
	},
	{
		name: "plan answer edit replaced by a second edit", kind: flow.OutcomeReversed, decision: flow.DecisionPlanAnswers,
		run: func(h *harness) (string, flow.DecisionRef) {
			ask, revision := h.proposedWithDecisions()
			h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, nil))
			decideAmend(h, "", 1, "Download")
			first := h.lastEvent(flow.EvPlanDecided).Seq
			decideAmend(h, "", 1, "Export")
			return flow.EvPlanDecided, flow.DecisionRef{AskID: ask, Revision: first, ResolutionSeq: first}
		},
	},
	{
		name: "amend approval supersedes the plan approval", kind: flow.OutcomeReversed, decision: flow.DecisionPlanApproval,
		run: func(h *harness) (string, flow.DecisionRef) {
			h.cfg.Limits.Plan = 1
			h.eng = h.reload()
			ask, revision := h.proposedWithDecisions()
			h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, amendAnswer(2, "JSON")))
			approved := h.lastEvent(flow.EvPlanApproved).Seq
			plan, result := claimAmend(h, "planner", "", "I1")
			h.ok(h.eng.ProposePlanForRun(amendToken(h, result), "planner", "", plan.RunID, "I1", []flow.SliceSpec{{Replaces: 1, Title: "Export JSON", Repo: "acme/app"}}))
			amendRevision := h.item("I1").Amend.Revision
			h.ok(h.eng.ApprovePlanAtRevision(ctx(), "pat", "", "I1", nil, &amendRevision))
			return flow.EvAmendApproved, flow.DecisionRef{AskID: ask, Revision: revision, ResolutionSeq: approved}
		},
	},
	{
		name: "fix forward of a release whose sign-off is recorded", kind: flow.OutcomeFixedForward, decision: flow.DecisionReleaseSignoff,
		run: func(h *harness) (string, flow.DecisionRef) {
			flag := h.reportedForSignoff()
			criteria := h.item("I1").CriteriaRevision
			h.resolveSignoffWithoutFinishing(flag)
			signed := h.lastEvent(flow.EvFlagResolved).Seq
			run := h.claimRelease("runner", "")
			h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseFailed))
			h.ok(h.eng.FixForward(ctx(), "pat", "", "I1", "the health check regressed"))
			return flow.EvReleaseFixForward, flow.DecisionRef{AskID: flag, Revision: criteria, ResolutionSeq: signed}
		},
	},
}

func TestHostSetsOutcomeLinkToTheDecisionItUndoes(t *testing.T) {
	for _, tc := range hostSetLinkCases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			undo, want := tc.run(h)
			event := h.lastEvent(undo)
			wantLink := flow.OutcomeLink{Kind: tc.kind, Source: flow.OutcomeSetByHost, Decision: want}
			if got := eventOutcomeLink(t, event); got == nil || *got != wantLink {
				t.Fatalf("%s outcome link = %+v, want %+v", undo, got, wantLink)
			}
			for _, eng := range []*flow.Engine{h.eng, h.reload()} {
				var view flow.Item
				eng.View(func(s *flow.State) { view = s.ItemView("I1") })
				if len(view.OutcomeLinks) == 0 || view.OutcomeLinks[len(view.OutcomeLinks)-1] != wantLink {
					t.Fatalf("item outcome links = %+v, want the last to be %+v", view.OutcomeLinks, wantLink)
				}
				outcome := view.OutcomeOf(want)
				if outcome.Kind != tc.decision || outcome.Outcome != flow.OutcomeRecorded || !reflect.DeepEqual(outcome.Links, []flow.OutcomeLink{wantLink}) {
					t.Fatalf("outcome of %+v = %+v", want, outcome)
				}
			}
		})
	}
}

func TestNoOutcomeLinkFromTimingOrProximity(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	h.approvedItem("I1", 1)
	h.approvedItem("I2", 1)
	for _, answer := range []string{"JSON", "CSV"} {
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Which schema?", "pat"))
		asks := h.inbox("pat")
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", asks[len(asks)-1].ID, answer))
	}
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I2", "Not yet"))
	link := eventOutcomeLink(t, h.lastEvent(flow.EvPlanSentBack))
	if link == nil || link.Decision.ResolutionSeq == 0 {
		t.Fatalf("send-back of I2 carries no link to its own approval: %+v", link)
	}
	approvals := map[string]int64{}
	for _, event := range h.outcomeLog() {
		if event.Type == flow.EvPlanApproved {
			var payload struct {
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(event.Data, &payload); err != nil {
				t.Fatal(err)
			}
			approvals[payload.ItemID] = event.Seq
		}
	}
	if link.Decision.ResolutionSeq != approvals["I2"] {
		t.Fatalf("I2's send-back links to seq %d, want I2's approval at %d (I1's is %d)", link.Decision.ResolutionSeq, approvals["I2"], approvals["I1"])
	}
	if links := h.itemView("I1").OutcomeLinks; len(links) != 0 {
		t.Fatalf("I1 gained outcome links from unrelated decisions close in time: %+v", links)
	}
	for _, outcome := range h.itemView("I1").DecisionOutcomes {
		if outcome.Outcome != flow.NoRecordedOutcome {
			t.Fatalf("I1 decision %+v reads as having an outcome", outcome)
		}
	}

	h2 := newHarness(t, nil)
	h2.backlog(2)
	h2.approvedItem("I2", 1)
	h2.ok(h2.eng.PRMerged(ctx(), "github", "", h2.claimAndApprove(), ""))
	signoff := h2.claimRelease("runner", "")
	h2.ok(h2.eng.ReportRelease(ctx(), "runner", "", signoff.RunID, releaseVerified))
	h2.ok(h2.eng.ResolveFlag(ctx(), "pat", "", h2.item("I2").ReleaseSignoff, flow.SignoffAnswer))
	h2.approvedItem("I1", 1)
	h2.ok(h2.eng.PRMerged(ctx(), "github", "", h2.claimAndApprove(), ""))
	failed := h2.claimRelease("runner", "")
	h2.ok(h2.eng.ReportRelease(ctx(), "runner", "", failed.RunID, releaseFailed))
	h2.ok(h2.eng.FixForward(ctx(), "pat", "", "I1", "the health check regressed"))
	if link := eventOutcomeLink(t, h2.lastEvent(flow.EvReleaseFixForward)); link != nil {
		t.Fatalf("fix forward of I1 linked to another item's sign-off: %+v", link)
	}
	if links := h2.itemView("I2").OutcomeLinks; len(links) != 0 {
		t.Fatalf("I2's sign-off gained a link: %+v", links)
	}
}

func TestDecisionWithoutOutcomeLinkReportsNoRecordedOutcome(t *testing.T) {
	h := newHarness(t, nil)
	ask, revision := h.proposedWithDecisions()
	h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, nil))
	approval := flow.DecisionRef{AskID: ask, Revision: revision, ResolutionSeq: h.lastEvent(flow.EvPlanApproved).Seq}
	view := h.itemView("I1")
	want := []flow.DecisionOutcome{
		{RecordedDecision: flow.RecordedDecision{Kind: flow.DecisionPlanApproval, Decision: approval}, Outcome: flow.NoRecordedOutcome},
	}
	if !reflect.DeepEqual(view.DecisionOutcomes, want) {
		t.Fatalf("decision outcomes = %+v, want %+v", view.DecisionOutcomes, want)
	}
	if outcome := view.OutcomeOf(approval); outcome.Outcome != flow.NoRecordedOutcome || outcome.Links != nil {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome := view.OutcomeOf(flow.DecisionRef{AskID: "F99", Revision: 1, ResolutionSeq: 1}); outcome.Outcome != flow.NoRecordedOutcome {
		t.Fatalf("an unknown decision reads %+v", outcome)
	}
}

func TestEveryOutcomeKindIsRepresentable(t *testing.T) {
	want := []flow.OutcomeKind{"reopened", "reversed", "rolled_back", "reverted", "fixed_forward"}
	if !reflect.DeepEqual(flow.OutcomeKinds, want) {
		t.Fatalf("kinds = %v", flow.OutcomeKinds)
	}
	for _, kind := range flow.OutcomeKinds {
		for _, source := range []flow.OutcomeSource{flow.OutcomeSetByHost, flow.OutcomeHandRecorded} {
			link := flow.OutcomeLink{Kind: kind, Source: source, Decision: flow.DecisionRef{AskID: "F1", Revision: 4, ResolutionSeq: 7}}
			data, err := json.Marshal(link)
			if err != nil {
				t.Fatal(err)
			}
			var back flow.OutcomeLink
			if err := json.Unmarshal(data, &back); err != nil || back != link {
				t.Fatalf("%s round-trips to %+v (%v)", data, back, err)
			}
		}
	}
}

func TestPreChangeLogReplaysWithoutOutcomeLinks(t *testing.T) {
	for _, tc := range hostSetLinkCases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			undo, want := tc.run(h)
			live := h.itemView("I1")
			h.replayWithoutFields(map[string]string{undo: "outcome_link"})
			replayed := h.itemView("I1")
			if len(replayed.OutcomeLinks) != 0 {
				t.Fatalf("replayed links = %+v", replayed.OutcomeLinks)
			}
			if outcome := replayed.OutcomeOf(want); outcome.Outcome != flow.NoRecordedOutcome {
				t.Fatalf("replayed outcome = %+v", outcome)
			}
			live.OutcomeLinks, live.DecisionOutcomes = nil, nil
			replayed.DecisionOutcomes = nil
			if !reflect.DeepEqual(live, replayed) {
				t.Fatalf("replay without links changed the item:\n got %+v\nwant %+v", replayed, live)
			}
		})
	}
}
