package flow_test

import (
	"encoding/json"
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
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "waiting for review", h.clock.Now().Add(24*time.Hour)))
	out, err = h.eng.AnswerRouted(ctx(), "operator", "", "default", "owners", flow.RouteAnswer{FlagID: id, HandoffID: ref.HandoffID, Answer: "Postgres", AnsweredBy: "lee", Kind: "person", Verification: "signed in"})
	if err != nil || out.Settled || out.Refusal != flow.RouteRefusedStale {
		t.Fatalf("stale answer = %+v, %v", out, err)
	}
	f := flagOf(h, id)
	if f.Closed || f.RouteLog == nil || len(f.RouteLog.Refusals) != 2 {
		t.Fatalf("refusals not recorded on the open ask: %+v", f.RouteLog)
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
