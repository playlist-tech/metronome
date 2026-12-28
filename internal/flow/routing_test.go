package flow_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func strs(values ...string) *[]string { return &values }

func onRouting(h *harness, answerers ...string) {
	h.t.Helper()
	mode := flow.RoutingOn
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("answer"), Evidence: strs("criteria", "refs"), Answerers: strs(answerers...)}))
}

func routedAsk(t *testing.T, h *harness, policy bool) string {
	t.Helper()
	h.backlog(1)
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	if policy {
		onRouting(h, "lee")
	}
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "outside-team"))
	return openAsk(h)
}

func openAsk(h *harness) string {
	var id string
	h.eng.View(func(st *flow.State) {
		for _, f := range st.Flags {
			if !f.Closed && f.Ask == flow.AskAnswer {
				id = f.ID
			}
		}
	})
	return id
}

func flagOf(h *harness, id string) flow.Flag {
	var f flow.Flag
	h.eng.View(func(st *flow.State) { f = *st.Flags[id] })
	return f
}

func handOff(t *testing.T, h *harness) (flow.RouteBatch, flow.RouteHandoffRef) {
	t.Helper()
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 1 || len(batch.Tokens) != 1 {
		t.Fatalf("batch = %+v, %v", batch, err)
	}
	out, err := h.eng.HandOffRoute(ctx(), "operator", "default", "owners", batch.Tokens)
	if err != nil || len(out.Routed) != 1 {
		t.Fatalf("handoff = %+v, %v", out, err)
	}
	return batch, batch.Tokens[0]
}

func TestRoutingIsOffByDefault(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, false)
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 0 {
		t.Fatalf("batch with policy off = %+v, %v", batch, err)
	}
	if flagOf(h, id).Routed != nil {
		t.Fatal("an ask was routed with policy off")
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "Postgres"))
	if f := flagOf(h, id); f.ResolvedVia != "" || f.ResolvedBy != "" {
		t.Fatalf("resolution markers recorded with policy off: %+v", f)
	}
}

func TestRoutingPolicyRefusesApprovalKinds(t *testing.T) {
	h := routerHarness(t)
	h.backlog(1)
	_, err := h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Kinds: strs("approve")})
	if flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("approve kind accepted: %v", err)
	}
}

func TestRoutedAnswerSettlesOnceWithMarkers(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	batch, ref := handOff(t, h)
	data, _ := json.Marshal(batch)
	for _, leaked := range []string{"outside-team", "pat", "owner_seq", "advisory", "recommendation"} {
		if strings.Contains(string(data), leaked) {
			t.Fatalf("brief carries %q: %s", leaked, data)
		}
	}
	f := flagOf(h, id)
	if f.Routed == nil || f.Routed.HandoffID != ref.HandoffID || f.Routed.Since.IsZero() || f.Closed {
		t.Fatalf("ask not shown as routed and open: %+v", f)
	}
	open := 0
	h.eng.View(func(st *flow.State) {
		for _, fl := range st.Flags {
			if !fl.Closed {
				open++
			}
		}
	})
	if open != 1 {
		t.Fatalf("%d open asks, want the one", open)
	}
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in with the identity provider"})
	if err != nil || !out.Settled {
		t.Fatalf("routed answer = %+v, %v", out, err)
	}
	f = flagOf(h, id)
	if !f.Closed || f.ResolvedVia != flow.ResolvedRouted || f.ResolvedBy != flow.ResolvedByPerson || f.RoutedAnswerer != "lee" || f.RouteVerification == "" {
		t.Fatalf("resolution not recorded: %+v", f)
	}
	sum := h.eng.DecisionSummary("default")
	if sum.Decisions != 1 || sum.Routed != 1 || sum.HumanWork != 1 || len(sum.Resumes) == 0 || sum.Resumes[0].ItemID != "I1" {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRoutedAnswerRefusalsAreRecorded(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "mallory", Kind: "person", Verification: "unverified"})
	if err != nil || out.Settled || out.Refusal != flow.RouteRefusedUnauthorized {
		t.Fatalf("unauthorized answer = %+v, %v", out, err)
	}
	reviseCriteria(h, 1, "Uses the managed database")
	out, err = h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || out.Settled || out.Refusal != flow.RouteRefusedStale {
		t.Fatalf("stale answer = %+v, %v", out, err)
	}
	f := flagOf(h, id)
	if f.Closed || f.RouteLog == nil || len(f.RouteLog.Refusals) != 2 {
		t.Fatalf("refusals not recorded on the open ask: %+v", f.RouteLog)
	}
}

func TestRoutedAnswerRefusedOnceItsKindIsNarrowedOut(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Kinds: strs("decide")}))
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || out.Settled || out.Refusal != flow.RouteRefusedExcluded {
		t.Fatalf("answer for a narrowed-out kind = %+v, %v", out, err)
	}
	f := flagOf(h, id)
	if f.Closed || f.RouteLog == nil || len(f.RouteLog.Refusals) != 1 || f.RouteLog.Refusals[0].Reason != flow.RouteRefusedExcluded {
		t.Fatalf("refusal not recorded on the open ask: closed=%v log=%+v", f.Closed, f.RouteLog)
	}
}

func TestApprovalAskIsNeverSettledByRoute(t *testing.T) {
	h := routerHarness(t)
	routedAsk(t, h, true)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskApprove, "Approve the plan?", "outside-team"))
	var approval string
	h.eng.View(func(st *flow.State) {
		for _, f := range st.Flags {
			if f.Ask == flow.AskApprove {
				approval = f.ID
			}
		}
	})
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: approval, HandoffID: "rh-x", Answer: "yes", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || out.Settled || out.Refusal != flow.RouteRefusedExcluded || flagOf(h, approval).Closed {
		t.Fatalf("approval ask = %+v, %v", out, err)
	}
}

func TestReturnToOwnerKeepsWaitAndRecords(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	before := flagOf(h, id)
	_, ref := handOff(t, h)
	h.clock.advance(time.Hour)
	h.ok(h.eng.ReturnRoute(ctx(), "operator", "default", "owners", ref, flow.RouteReturnTimeout))
	after := flagOf(h, id)
	if after.Routed != nil || after.Closed || !after.RaisedAt.Equal(before.RaisedAt) || !after.TimeoutAt.Equal(before.TimeoutAt) || after.Owner != "outside-team" || after.Question != before.Question {
		t.Fatalf("ask changed on return: %+v", after)
	}
	if after.RouteLog == nil || len(after.RouteLog.Returns) != 1 || after.RouteLog.Returns[0].Reason != flow.RouteReturnTimeout {
		t.Fatalf("return not recorded: %+v", after.RouteLog)
	}
	batch, _ := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if len(batch.Asks) != 0 {
		t.Fatal("a returned ask was offered again at the same revision")
	}
}

func TestLocalResolutionRecordsMarkersAndSharedDecisionCountsOnce(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "Postgres"))
	f := flagOf(h, id)
	if f.ResolvedVia != flow.ResolvedLocal || f.ResolvedBy != flow.ResolvedByPerson {
		t.Fatalf("markers = %q %q", f.ResolvedVia, f.ResolvedBy)
	}
	sum := h.eng.DecisionSummary("default")
	if sum.Decisions != 1 || sum.Local != 1 || sum.Routed != 0 || sum.HumanWork != 1 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRecommendationNeverRoutes(t *testing.T) {
	h := routerHarness(t)
	routedAsk(t, h, false)
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 0 {
		t.Fatalf("batch = %+v, %v", batch, err)
	}
}

func TestSharedDecisionCountsOnceWithPerItemTimeToResume(t *testing.T) {
	h := routerHarness(t)
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "one", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-2", Title: "two", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-1"}},
	}))
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	onRouting(h, "lee")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "outside-team"))
	id := openAsk(h)
	_, ref := handOff(t, h)
	h.clock.advance(90 * time.Minute)
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "policy-bot", Kind: "policy", Verification: "matched the standing rule"})
	if err == nil && out.Refusal != flow.RouteRefusedUnauthorized {
		t.Fatalf("answerer outside the policy = %+v, %v", out, err)
	}
	out, err = h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || !out.Settled {
		t.Fatalf("routed answer = %+v, %v", out, err)
	}
	sum := h.eng.DecisionSummary("default")
	if sum.Decisions != 1 || len(sum.Resumes) != 2 || sum.Resumes[0].ItemID != "I1" || sum.Resumes[1].ItemID != "I2" {
		t.Fatalf("summary = %+v", sum)
	}
	for _, resume := range sum.Resumes {
		if resume.TimeToResume != 90*time.Minute {
			t.Fatalf("time to resume = %v", resume.TimeToResume)
		}
	}
}

func TestRoutedPolicyAnswerCountsAsPolicyNotHumanWork(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "policy", Verification: "standing rule 12"})
	if err != nil || !out.Settled {
		t.Fatalf("routed answer = %+v, %v", out, err)
	}
	sum := h.eng.DecisionSummary("default")
	if sum.Routed != 1 || sum.Policy != 1 || sum.Person != 0 || sum.HumanWork != 0 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRoutingHandsOffTheOneOpenAskOnce(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	handOff(t, h)
	again, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(again.Asks) != 0 {
		t.Fatalf("a routed ask was offered again: %+v, %v", again, err)
	}
	open := 0
	h.eng.View(func(st *flow.State) {
		for _, f := range st.Flags {
			if !f.Closed {
				open++
			}
		}
	})
	if open != 1 || flagOf(h, id).Routed == nil {
		t.Fatalf("open asks = %d, routed = %+v", open, flagOf(h, id).Routed)
	}
}

func TestRouteBriefCarriesOnlyPermittedEvidence(t *testing.T) {
	h := routerHarness(t)
	h.backlog(1)
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	mode := flow.RoutingOn
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("answer"), Evidence: strs("refs"), Answerers: strs("lee")}))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "outside-team"))
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 1 {
		t.Fatalf("batch = %+v, %v", batch, err)
	}
	for _, part := range batch.Asks[0].Evidence {
		if part.ID != flow.RouteEvidenceRefs {
			t.Fatalf("evidence %q left the workstream although policy permits only refs", part.ID)
		}
	}
	if batch.Asks[0].Question != "Which database?" {
		t.Fatalf("question = %q", batch.Asks[0].Question)
	}
}

func TestRoutingNeedsNoAdvisorAndRoutesWithoutRecommendation(t *testing.T) {
	h := routerHarness(t)
	routedAsk(t, h, true)
	h.eng.View(func(st *flow.State) {
		if len(st.Workstreams["default"].Advisors) != 0 || st.Workstreams["default"].RecommendationSettings().Mode != flow.RecommendationOff {
			t.Fatal("test needs a workstream with no advisor and recommendations off")
		}
	})
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 1 {
		t.Fatalf("batch = %+v, %v", batch, err)
	}
}

func TestRoutingPolicyInheritsFromWorkstreamDefaults(t *testing.T) {
	h := routerHarness(t)
	h.eng.View(func(st *flow.State) {
		if mode := st.Workstreams["default"].RoutingSettings().Mode; mode != flow.RoutingOff {
			t.Fatalf("built-in routing.mode = %q", mode)
		}
	})
	mode := flow.RoutingOn
	inherited := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.Routing = flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("decide")}
	})
	inherited.eng.View(func(st *flow.State) {
		got := st.Workstreams["default"].RoutingSettings()
		if got.Mode != flow.RoutingOn || len(got.Kinds) != 1 || got.Kinds[0] != "decide" {
			t.Fatalf("inherited routing = %+v", got)
		}
	})
}

func TestSameNamedRoutersInOtherWorkstreamsDoNotTouchEachOthersAsks(t *testing.T) {
	h := routerHarness(t)
	h.ok(h.eng.CreateWorkstream(ctx(), "operator", "", "other", flow.PartialLimits{}))
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"other": {"owner"}}))
	h.backlogIn("other", "OTH-1")
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "other", routeSpec(nil)))
	mode := flow.RoutingOn
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "other", flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("answer"), Evidence: strs("criteria"), Answerers: strs("lee")}))
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	onRouting(h, "lee")
	var itemID string
	h.eng.View(func(st *flow.State) {
		for id, it := range st.Items {
			if it.Workstream == "other" {
				itemID = id
			}
		}
	})
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: itemID}, flow.AskAnswer, "Which database?", "outside-team"))
	id := openAsk(h)
	batch, err := h.eng.RouteBatch(ctx(), "operator", "other", "owners", 10)
	if err != nil || len(batch.Asks) != 1 {
		t.Fatalf("other batch = %+v, %v", batch, err)
	}
	if out, err := h.eng.HandOffRoute(ctx(), "operator", "other", "owners", batch.Tokens); err != nil || len(out.Routed) != 1 {
		t.Fatalf("handoff = %+v, %v", out, err)
	}
	ref := batch.Tokens[0]
	h.clock.advance(10 * time.Minute)
	mine, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(mine.Expired) != 0 {
		t.Fatalf("default router saw the other workstream's ask as expired: %+v, %v", mine, err)
	}
	h.ok(h.eng.ReturnRoute(ctx(), "operator", "default", "owners", ref, flow.RouteReturnTimeout))
	if f := flagOf(h, id); f.Routed == nil || f.RouteLog != nil && len(f.RouteLog.Returns) != 0 {
		t.Fatalf("default router returned the other workstream's ask: %+v", f)
	}
	theirs, err := h.eng.RouteBatch(ctx(), "operator", "other", "owners", 10)
	if err != nil || len(theirs.Expired) != 1 {
		t.Fatalf("the owning router lost its expiry: %+v, %v", theirs, err)
	}
	h.ok(h.eng.ReturnRoute(ctx(), "operator", "other", "owners", ref, flow.RouteReturnTimeout))
	if f := flagOf(h, id); f.Routed != nil {
		t.Fatalf("owning router could not return its ask: %+v", f)
	}
}

func TestDuplicateOrStaleHandoffIsANoOp(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	routed := flagOf(h, id).Routed
	out, err := h.eng.HandOffRoute(ctx(), "operator", "default", "owners", []flow.RouteHandoffRef{ref})
	if err != nil || len(out.Routed) != 0 || len(out.Skipped) != 1 {
		t.Fatalf("duplicate handoff = %+v, %v", out, err)
	}
	if got := flagOf(h, id).Routed; got == nil || *got != *routed {
		t.Fatalf("duplicate handoff overwrote the routed marker: %+v vs %+v", got, routed)
	}
	h.ok(h.eng.ReturnRoute(ctx(), "operator", "default", "owners", ref, flow.RouteReturnTimeout))
	out, err = h.eng.HandOffRoute(ctx(), "operator", "default", "owners", []flow.RouteHandoffRef{ref})
	if err != nil || len(out.Routed) != 0 || len(out.Skipped) != 1 {
		t.Fatalf("stale handoff after return = %+v, %v", out, err)
	}
	f := flagOf(h, id)
	if f.Routed != nil || f.RouteLog == nil || len(f.RouteLog.Returns) != 1 {
		t.Fatalf("stale handoff re-routed the ask: %+v", f)
	}
}

func TestRefineDecisionAskIsNeverRouted(t *testing.T) {
	h := routerHarness(t)
	h.ok(h.eng.SetWorkstreamStages(ctx(), "operator", "", "default", refineStages, nil))
	h.ok(h.eng.SetRefineConfirmAbove(ctx(), "operator", "", "default", 0))
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
	itemID := h.itemByRef("ACME-1")
	claim, ok := flow.RefineClaimFrom(h.ok(h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "default", Item: itemID})))
	if !ok {
		t.Fatal("no refine claim")
	}
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(0)}, false))
	ask := h.item(itemID).Refinement.Ask
	if ask == "" || flagOf(h, ask).Ask != flow.AskVerify {
		t.Fatalf("no open refine decision ask: %q", ask)
	}
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	mode := flow.RoutingOn
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("answer", "verify"), Evidence: strs("criteria"), Answerers: strs("lee")}))
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 0 {
		t.Fatalf("a refine decision ask was offered to a router: %+v, %v", batch, err)
	}
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: ask, HandoffID: "rh-x", Answer: flow.RefineAgreed, AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || out.Settled || out.Refusal != flow.RouteRefusedExcluded {
		t.Fatalf("routed refine answer = %+v, %v", out, err)
	}
	f := flagOf(h, ask)
	if f.Closed || f.RouteLog == nil || len(f.RouteLog.Refusals) != 1 {
		t.Fatalf("refusal not recorded on the open refine ask: %+v", f.RouteLog)
	}
}

func TestRemovingARouterReturnsItsRoutedAsks(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	if flagOf(h, id).Routed == nil {
		t.Fatal("ask not routed")
	}
	h.ok(h.eng.RemoveRoute(ctx(), "owner", "", "default", "owners"))
	f := flagOf(h, id)
	if f.Routed != nil || f.Closed || f.RouteLog == nil || len(f.RouteLog.Returns) != 1 || f.RouteLog.Returns[0].Reason != flow.RouteReturnRemoved || f.RouteLog.Returns[0].HandoffID != ref.HandoffID {
		t.Fatalf("ask still routed or return not recorded: %+v", f)
	}
}

func TestPausingARouterReturnsItsRoutedAsks(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	if flagOf(h, id).Routed == nil {
		t.Fatal("ask not routed")
	}
	h.ok(h.eng.PauseRoute(ctx(), "owner", "", "default", "owners"))
	f := flagOf(h, id)
	if f.Routed != nil || f.Closed || f.RouteLog == nil || len(f.RouteLog.Returns) != 1 || f.RouteLog.Returns[0].Reason != flow.RouteReturnPaused || f.RouteLog.Returns[0].HandoffID != ref.HandoffID {
		t.Fatalf("ask still routed under a paused router: %+v", f)
	}
	// Pausing again is a no-op: nothing more is returned.
	h.ok(h.eng.PauseRoute(ctx(), "owner", "", "default", "owners"))
	if f := flagOf(h, id); len(f.RouteLog.Returns) != 1 {
		t.Fatalf("second pause recorded another return: %+v", f.RouteLog.Returns)
	}
}

func TestExpiredRoutedAskIsReturnedAndLiveOneIsNotReoffered(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	// Still within the timeout: held, not expired, and not offered a second time.
	live, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(live.Asks) != 0 || len(live.Expired) != 0 {
		t.Fatalf("a live routed ask was offered or expired: %+v, %v", live, err)
	}
	h.clock.advance(10 * time.Minute)
	late, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 1)
	if err != nil || len(late.Expired) != 1 || late.Expired[0].HandoffID != ref.HandoffID || len(late.Asks) != 0 {
		t.Fatalf("expired ask not reported, or offered as fresh: %+v, %v", late, err)
	}
	// The host stops an overrunning router within its round, so an expired handoff is one a cancelled round left
	// behind; the serve loop returns it as interrupted, which leaves the ask routable at the same revision.
	h.ok(h.eng.ReturnRoute(ctx(), "operator", "default", "owners", late.Expired[0], flow.RouteReturnInterrupted))
	if f := flagOf(h, id); f.Routed != nil || f.RouteLog == nil || len(f.RouteLog.Returns) != 1 {
		t.Fatalf("expired ask kept its routed marker: %+v", f)
	}
	after, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(after.Expired) != 0 || len(after.Asks) != 1 || after.Asks[0].HandoffID != ref.HandoffID {
		t.Fatalf("expired ask returned as interrupted not offered again at the same revision: %+v, %v", after, err)
	}
}

func TestWorkstreamViewReportsEffectiveRoutingAndSource(t *testing.T) {
	h := routerHarness(t)
	view := workstreamView(h.eng, "default")
	if view.Routing.Mode != flow.RoutingOff || view.Sources["routing.mode"] != flow.SettingSourceBuiltIn {
		t.Fatalf("built-in routing = %+v from %q", view.Routing, view.Sources["routing.mode"])
	}
	mode := flow.RoutingOn
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("decide")}))
	view = workstreamView(h.eng, "default")
	if view.Routing.Mode != flow.RoutingOn || len(view.Routing.Kinds) != 1 || view.Routing.Kinds[0] != "decide" ||
		view.Sources["routing.mode"] != flow.SettingSourceWorkstream || view.Sources["routing.kinds"] != flow.SettingSourceWorkstream {
		t.Fatalf("own routing = %+v from %q/%q", view.Routing, view.Sources["routing.mode"], view.Sources["routing.kinds"])
	}
	encoded, err := json.Marshal(view)
	if err != nil || !strings.Contains(string(encoded), `"routing":{"mode":"on","kinds":["decide"]`) {
		t.Fatalf("view json = %s, %v", encoded, err)
	}
	inherited := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.Routing = flow.PartialRoutingSettings{Mode: &mode}
	})
	if view := workstreamView(inherited.eng, "default"); view.Routing.Mode != flow.RoutingOn || view.Sources["routing.mode"] != flow.SettingSourceDefaults {
		t.Fatalf("inherited routing = %+v from %q", view.Routing, view.Sources["routing.mode"])
	}
}

func TestResumedRouterRoutesAPausedAskAgainAtTheSameRevision(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	h.ok(h.eng.PauseRoute(ctx(), "owner", "", "default", "owners"))
	h.ok(h.eng.ResumeRoute(ctx(), "owner", "", "default", "owners"))
	batch, again := handOff(t, h)
	if again.FlagID != id || again.HandoffID != ref.HandoffID || len(batch.Asks) != 1 {
		t.Fatalf("paused ask not routed again after resume: %+v", batch)
	}
	if f := flagOf(h, id); f.Routed == nil || len(f.RouteLog.Returns) != 1 || f.RouteLog.Returns[0].Reason != flow.RouteReturnPaused {
		t.Fatalf("ask not routed again or pause return lost: %+v", f)
	}
}

func TestReaddedRouterRoutesARemovedAskAgainAtTheSameRevision(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	handOff(t, h)
	h.ok(h.eng.RemoveRoute(ctx(), "owner", "", "default", "owners"))
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	if _, again := handOff(t, h); again.FlagID != id {
		t.Fatalf("removed ask not routed again by the re-added router: %+v", again)
	}
}

func TestTimedOutRoutedAskNoLongerShowsRouted(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	handOff(t, h)
	h.tickPastAskTimeout()
	if f := flagOf(h, id); !f.Closed || f.Outcome != "timed_out" || f.Routed != nil {
		t.Fatalf("timed-out ask still shows as routed: closed=%v outcome=%q routed=%+v", f.Closed, f.Outcome, f.Routed)
	}
}

func TestRouteBatchSkipsARoutedAskWhoseTokenMoved(t *testing.T) {
	h := routerHarness(t)
	h.backlog(2)
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	onRouting(h, "lee")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "outside-team"))
	first := openAsk(h)
	_, ref := handOff(t, h)
	// A change to the criteria the brief carries moves the routed ask's revision token while the router still holds it.
	reviseCriteria(h, 2, "Uses the managed database")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I2"}, flow.AskAnswer, "Which queue?", "outside-team"))
	if f := flagOf(h, first); f.Routed == nil || f.Routed.HandoffID != ref.HandoffID {
		t.Fatalf("first ask no longer routed: %+v", f.Routed)
	}
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 1)
	if err != nil || len(batch.Tokens) != 1 || batch.Tokens[0].FlagID == first {
		t.Fatalf("a routed ask whose token moved filled the batch: %+v, %v", batch.Tokens, err)
	}
}

func TestFixedChoiceAskIsNeverRoutedOrSettledByRoute(t *testing.T) {
	h := routerHarness(t)
	flag := h.failedDeploy()
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	mode := flow.RoutingOn
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("decide"), Evidence: strs("criteria"), Answerers: strs("lee")}))
	// The failed-deploy ask moves to an owner outside the workstream, and a free-text decide ask beside it is
	// routed, so only its fixed choice set keeps it from the router.
	h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "outside-team"))
	if f := flagOf(h, flag); f.Owner != "outside-team" || f.Ask != flow.AskDecide {
		t.Fatalf("failed-deploy ask = %s owned by %s", f.Ask, f.Owner)
	}
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Which region?", "outside-team"))
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 1 || batch.Asks[0].FlagID == flag {
		t.Fatalf("a failed-deploy ask with fixed choices was offered to a router: %+v, %v", batch, err)
	}
	if out, err := h.eng.HandOffRoute(ctx(), "operator", "default", "owners", []flow.RouteHandoffRef{{FlagID: flag, HandoffID: "rh-x", Token: "r1.x"}}); err != nil || len(out.Routed) != 0 {
		t.Fatalf("a failed-deploy ask was handed off: %+v, %v", out, err)
	}
	for _, choice := range []string{flow.DeployChoiceRevert, flow.DeployChoiceDrop} {
		out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: flag, HandoffID: "rh-x", Answer: choice, AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
		if err != nil || out.Settled || out.Refusal != flow.RouteRefusedExcluded {
			t.Fatalf("routed %s on a failed-deploy ask = %+v, %v", choice, out, err)
		}
	}
	if !h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying || h.deployFailure("I1") != flag {
		t.Fatalf("a routed answer acted on the failed-deploy ask: open=%v status=%s", h.flagOpen(flag), h.itemStatus("I1"))
	}
	if f := flagOf(h, flag); f.Routed != nil || f.RouteLog == nil || len(f.RouteLog.Refusals) != 2 || f.RouteLog.Refusals[0].Reason != flow.RouteRefusedExcluded {
		t.Fatalf("the refused routed answers were not recorded on the failed-deploy ask: routed=%+v log=%+v", f.Routed, f.RouteLog)
	}
}

// reviseCriteria takes in a backlog of n items again from the source with criteria on I1 (ACME-1), which a routed
// ask's brief carries.
func reviseCriteria(h *harness, n int, criteria string) {
	h.t.Helper()
	var items []flow.BacklogItem
	for i := 1; i <= n; i++ {
		item := flow.BacklogItem{Ref: fmt.Sprintf("ACME-%d", i), Title: fmt.Sprintf("item %d", i), Owner: "pat", PredictedTier: intp(2)}
		if i == 1 {
			item.Criteria = []string{criteria}
		}
		items = append(items, item)
	}
	if res := h.ok(h.eng.IntakeSource(ctx(), "pat", "", "default", "", items)); len(res.Events) == 0 {
		h.t.Fatal("the criteria change recorded nothing")
	}
}

func TestSettlingOneRoutedAskLeavesASiblingHandoffCurrent(t *testing.T) {
	h := routerHarness(t)
	h.backlog(2)
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	onRouting(h, "lee")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "outside-team"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which queue?", "outside-team"))
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Tokens) != 2 {
		t.Fatalf("batch = %+v, %v", batch, err)
	}
	if out, err := h.eng.HandOffRoute(ctx(), "operator", "default", "owners", batch.Tokens); err != nil || len(out.Routed) != 2 {
		t.Fatalf("handoff = %+v, %v", out, err)
	}
	for i, ref := range batch.Tokens {
		if i == 1 {
			// Between the two answers the item records a wait and a related item moves; neither is the ask's own
			// revision, so the second handoff stays current.
			h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "waiting on the vendor", h.clock.Now().Add(24*time.Hour)))
			if res := h.ok(h.eng.IntakeSource(ctx(), "pat", "", "default", "", []flow.BacklogItem{
				{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)},
				{Ref: "ACME-2", Title: "item 2, renamed", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-1"}},
			})); len(res.Events) == 0 {
				t.Fatal("the related item did not move")
			}
		}
		out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: ref.FlagID, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
		if err != nil || !out.Settled || out.Refusal == flow.RouteRefusedStale {
			t.Fatalf("routed answer to %s = %+v, %v", ref.FlagID, out, err)
		}
	}
	if sum := h.eng.DecisionSummary("default"); sum.Routed != 2 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRoutedDecisionResumesEveryItemOfABlockedChainOnly(t *testing.T) {
	h := routerHarness(t)
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "one", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-2", Title: "two", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-1"}},
		{Ref: "ACME-3", Title: "three", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-2"}},
		{Ref: "ACME-4", Title: "four", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-5", Title: "five", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-4"}},
	}))
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	onRouting(h, "lee")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "outside-team"))
	id := openAsk(h)
	_, ref := handOff(t, h)
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || !out.Settled {
		t.Fatalf("routed answer = %+v, %v", out, err)
	}
	var got []string
	for _, resume := range h.eng.DecisionSummary("default").Resumes {
		got = append(got, resume.ItemID)
	}
	if strings.Join(got, ",") != "I1,I2,I3" {
		t.Fatalf("resumed items = %v, want the blocked chain I1,I2,I3", got)
	}
}

func TestReleasedRouterRoutesItsAsksAgainAtTheSameRevision(t *testing.T) {
	for _, reason := range []string{flow.RouteReturnUnresolved, flow.RouteReturnStopped} {
		t.Run(reason, func(t *testing.T) {
			h := routerHarness(t)
			id := routedAsk(t, h, true)
			_, ref := handOff(t, h)
			h.ok(h.eng.ReleaseRoute(ctx(), "operator", "default", "owners", reason))
			if f := flagOf(h, id); f.Routed != nil || len(f.RouteLog.Returns) != 1 || f.RouteLog.Returns[0].Reason != reason || f.Closed {
				t.Fatalf("held ask not returned to its owner as %s: %+v", reason, f)
			}
			// The fixed or resumed router routes the ask again at the same revision.
			h.ok(h.eng.ResumeRoute(ctx(), "owner", "", "default", "owners"))
			if _, again := handOff(t, h); again.FlagID != id || again.HandoffID != ref.HandoffID {
				t.Fatalf("released ask not routed again at the same revision: %+v", again)
			}
		})
	}
}

func TestReleaseRouteRefusesARouterFailureReasonAndAnOutsider(t *testing.T) {
	h := routerHarness(t)
	routedAsk(t, h, true)
	handOff(t, h)
	if _, err := h.eng.ReleaseRoute(ctx(), "operator", "default", "owners", flow.RouteReturnRefused); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("release as refused = %v, want invalid", err)
	}
	if _, err := h.eng.ReleaseRoute(ctx(), "mallory", "default", "owners", flow.RouteReturnStopped); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("release by an outsider = %v, want forbidden", err)
	}
}

func TestInterruptedReturnLeavesTheAskRoutableAtTheSameRevision(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	_, ref := handOff(t, h)
	// An operator's resume moves the router's revision mid-round, so the host cannot post the clean answer.
	stale := flow.WithLoopRevision(ctx(), "default", "owners", h.storedRoute("owners").Revision)
	h.ok(h.eng.ResumeRoute(ctx(), "owner", "", "default", "owners"))
	if _, err := h.eng.AnswerRouted(stale, "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"}); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("answer under a stale router revision = %v, want a conflict", err)
	}
	h.ok(h.eng.ReturnRoute(stale, "operator", "default", "owners", ref, flow.RouteReturnInterrupted))
	if f := flagOf(h, id); f.Routed != nil || len(f.RouteLog.Returns) != 1 || f.RouteLog.Returns[0].Reason != flow.RouteReturnInterrupted {
		t.Fatalf("ask not returned as interrupted: %+v", f)
	}
	_, again := handOff(t, h)
	if again.FlagID != id || again.HandoffID != ref.HandoffID {
		t.Fatalf("interrupted ask not routed again at the same revision: %+v", again)
	}
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: again.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || !out.Settled {
		t.Fatalf("answer after the edit settled = %+v, %v", out, err)
	}
}

func TestRefusedReturnRetiresTheAskAtItsRevision(t *testing.T) {
	h := routerHarness(t)
	routedAsk(t, h, true)
	_, ref := handOff(t, h)
	h.ok(h.eng.ReturnRoute(ctx(), "operator", "default", "owners", ref, flow.RouteReturnRefused))
	if batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10); err != nil || len(batch.Asks) != 0 {
		t.Fatalf("a refused ask was offered again at the same revision: %+v, %v", batch, err)
	}
}

func triageRouting(t *testing.T) (*harness, string, flow.TriageAskRequest) {
	t.Helper()
	h := routerHarness(t)
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{QuietSeconds: new(0)}))
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claimAndApprove()
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	mode := flow.RoutingOn
	h.ok(h.eng.SetWorkstreamRouting(ctx(), "owner", "", "default", flow.PartialRoutingSettings{Mode: &mode, Kinds: strs("decide"), Answerers: strs("lee")}))
	sl := h.slice(id)
	return h, id, flow.TriageAskRequest{SliceID: id, TriageAsk: flow.TriageAsk{Repo: sl.PR.Repo, Number: sl.PR.Number, HeadSHA: sl.PR.HeadSHA, CommentIDs: []string{"C1"}, LatestCommentID: "C1"}}
}

// A review triage decide ask with open threads takes a reply through the review command, so a routed answer could
// never settle it: it is never handed to a router.
func TestTriageAskWithThreadsIsNeverRouted(t *testing.T) {
	h, id, req := triageRouting(t)
	req.HasThreads = true
	h.ok(h.eng.TriageAskNeeded(ctx(), "github", "", req))
	if ask := triageView(h, id).TriageAsk; ask == nil || flagOf(h, ask.FlagID).Owner != "pat" {
		t.Fatalf("triage ask = %+v, want one owned outside the workstream", ask)
	}
	batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Asks) != 0 {
		t.Fatalf("batch = %+v, %v, want the threaded triage ask left with its owner", batch, err)
	}
}

// A triage ask routed before threads appeared is refused, not left routed, once they do: the refusal retires the
// handoff, so the router is not handed the same ask again every round.
func TestRoutedTriageAskThatGainsThreadsIsRefused(t *testing.T) {
	h, id, req := triageRouting(t)
	h.ok(h.eng.TriageAskNeeded(ctx(), "github", "", req))
	ask := triageView(h, id).TriageAsk
	_, ref := handOff(t, h)
	if ref.FlagID != ask.FlagID {
		t.Fatalf("handed off %s, want the triage ask %s", ref.FlagID, ask.FlagID)
	}
	req.FlagID, req.ExpectedLatestCommentID, req.HasThreads = ask.FlagID, ask.LatestCommentID, true
	h.ok(h.eng.TriageAskNeeded(ctx(), "github", "", req))
	out, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: ask.FlagID, HandoffID: ref.HandoffID, Answer: "Handled", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || out.Settled || out.Refusal != flow.RouteRefusedExcluded {
		t.Fatalf("routed answer = %+v, %v, want an excluded refusal", out, err)
	}
	h.ok(h.eng.ReturnRoute(ctx(), "operator", "default", "owners", ref, flow.RouteReturnRefused))
	if batch, err := h.eng.RouteBatch(ctx(), "operator", "default", "owners", 10); err != nil || len(batch.Asks) != 0 {
		t.Fatalf("batch = %+v, %v, want the refused triage ask not routed again", batch, err)
	}
	if f := flagOf(h, ask.FlagID); f.Closed || f.Routed != nil {
		t.Fatalf("triage ask = %+v, want it open with its owner", f)
	}
}

// FlagView copies the route log, so a view serialised after the engine lock is released never shares the slices a
// later return or refusal appends to. Run with -race to catch a shared log.
func TestFlagViewCopiesTheRouteLog(t *testing.T) {
	h := routerHarness(t)
	id := routedAsk(t, h, true)
	handOff(t, h)
	h.ok(h.eng.PauseRoute(ctx(), "owner", "", "default", "owners"))
	var view flow.Flag
	h.eng.View(func(st *flow.State) { view = st.FlagView(st.Flags[id]) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			if _, err := json.Marshal(view); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 5 {
		h.ok(h.eng.ResumeRoute(ctx(), "owner", "", "default", "owners"))
		_, ref := handOff(t, h)
		if _, err := h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "mallory", Kind: "person", Verification: "v"}); err != nil {
			t.Fatal(err)
		}
		h.ok(h.eng.PauseRoute(ctx(), "owner", "", "default", "owners"))
	}
	<-done
	if len(view.RouteLog.Returns) != 1 || len(view.RouteLog.Refusals) != 0 {
		t.Fatalf("view route log = %+v, want the one return it had when taken", view.RouteLog)
	}
}
