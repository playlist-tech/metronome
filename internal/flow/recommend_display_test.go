package flow_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func (h *harness) shownAdvisory(flagID string) (*flow.AdvisoryRecommendation, string) {
	h.t.Helper()
	var view flow.Flag
	h.eng.View(func(s *flow.State) { view = s.FlagView(s.Flags[flagID]) })
	notification := ""
	for _, ask := range h.eng.SlackAsks() {
		if ask.FlagID == flagID && ask.Op == flow.SlackAskPost {
			notification = ask.Advisory
		}
	}
	return view.AdvisoryRecommendation, notification
}

func (h *harness) displaySurfaces(flagID string) string {
	h.t.Helper()
	var surfaces []any
	h.eng.View(func(s *flow.State) {
		surfaces = append(surfaces, s.FlagView(s.Flags[flagID]), s.ItemView("I1"))
	})
	surfaces = append(surfaces, h.inbox("pat"), h.eng.SlackAsks())
	data, err := json.Marshal(surfaces)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func TestRecommendationShowModeDisplaysTheCurrentRecommendation(t *testing.T) {
	t.Run("a free-text answer", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) {
			r.Answer, r.Reason, r.Integrity = "postgres", "the service already runs one", `{"signed": "opaque"}`
		})))
		rec, notification := h.shownAdvisory(flag)
		const want = `Advisory recommendation from advisor, run run-1 (not a decision): answer "postgres". Reason: the service already runs one`
		if rec == nil || rec.ID != flag+".r1" || rec.Answer != "postgres" || rec.Reason != "the service already runs one" || rec.Advisor != "advisor" || rec.RunRef != "run-1" || rec.Text != want {
			t.Fatalf("%+v", rec)
		}
		if notification != want {
			t.Fatalf("notification advisory = %q", notification)
		}
		if surfaces := h.displaySurfaces(flag); strings.Contains(surfaces, "opaque") {
			t.Fatalf("show mode displayed the integrity document: %s", surfaces)
		}
		h.eng = h.reload()
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Text != want || notification != want {
			t.Fatalf("show display did not replay: %+v %q", rec, notification)
		}
	})
	t.Run("a fixed choice", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) {
			r.Choice, r.RunRef = flow.RecommendationApprove, ""
		})))
		const want = `Advisory recommendation from advisor (not a decision): choose "approve". Reason: the advisor read the evidence`
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Choice != flow.RecommendationApprove || rec.Text != want || notification != want {
			t.Fatalf("%+v %q", rec, notification)
		}
	})
	t.Run("a current abstention shows its missing facts", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("expected row count", "latency budget"))))
		const want = "Advisory abstention from advisor, run run-1 (not a decision): no recommendation. Reason: the advisor read the evidence. Missing facts: expected row count; latency budget"
		rec, notification := h.shownAdvisory(flag)
		if rec == nil || !rec.Abstain || !slices.Equal(rec.MissingFacts, []string{"expected row count", "latency budget"}) || rec.Text != want || notification != want {
			t.Fatalf("%+v %q", rec, notification)
		}
	})
	t.Run("a choice or an answer shows its missing facts", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) {
			r.Choice, r.RunRef, r.MissingFacts = flow.RecommendationApprove, "", []string{"approver availability"}
		})))
		const wantChoice = `Advisory recommendation from advisor (not a decision): choose "approve". Reason: the advisor read the evidence. Missing facts: approver availability`
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Choice != flow.RecommendationApprove || rec.Text != wantChoice || notification != wantChoice {
			t.Fatalf("%+v %q", rec, notification)
		}

		h = newHarness(t, nil)
		flag = h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) {
			r.Answer, r.Reason, r.MissingFacts = "postgres", "the service already runs one.", []string{"expected row count", "latency budget"}
		})))
		const wantAnswer = `Advisory recommendation from advisor, run run-1 (not a decision): answer "postgres". Reason: the service already runs one. Missing facts: expected row count; latency budget`
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Abstain || rec.Text != wantAnswer || notification != wantAnswer {
			t.Fatalf("%+v %q", rec, notification)
		}
		h.eng = h.reload()
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Text != wantAnswer || notification != wantAnswer {
			t.Fatalf("answer display did not replay: %+v %q", rec, notification)
		}
	})
	t.Run("an abstention reason that already ends a sentence gains no second period", func(t *testing.T) {
		for reason, want := range map[string]string{
			"the advisor read the evidence":  "Reason: the advisor read the evidence. Missing facts: row count",
			"the advisor read the evidence ": "Reason: the advisor read the evidence . Missing facts: row count",
			"cannot judge the cost.":         "Reason: cannot judge the cost. Missing facts: row count",
			"cannot judge the cost. ":        "Reason: cannot judge the cost.  Missing facts: row count",
			"is it safe?":                    "Reason: is it safe? Missing facts: row count",
			"not safe!":                      "Reason: not safe! Missing facts: row count",
			"it depends…":                    "Reason: it depends… Missing facts: row count",
		} {
			h := newHarness(t, nil)
			flag := h.questionAsk()
			h.recommendMode(flow.RecommendationShow)
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) {
				r.Reason, r.RunRef = reason, ""
				abstaining("row count")(r)
			})))
			if rec, _ := h.shownAdvisory(flag); rec == nil || rec.Text != "Advisory abstention from advisor (not a decision): no recommendation. "+want {
				t.Fatalf("%q: %+v", reason, rec)
			}
		}
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining())))
		if rec, _ := h.shownAdvisory(flag); rec == nil || !strings.HasSuffix(rec.Text, "Reason: the advisor read the evidence") {
			t.Fatalf("an abstention without missing facts changed: %+v", rec)
		}
	})
	t.Run("a recommendation recorded before the workstream switched to show", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
			t.Fatalf("record mode displayed %+v %q", rec, notification)
		}
		h.recommendMode(flow.RecommendationShow)
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Answer != "postgres" || notification != rec.Text {
			t.Fatalf("%+v %q", rec, notification)
		}
		h.recommendMode(flow.RecommendationOff)
		if surfaces := h.displaySurfaces(flag); strings.Contains(surfaces, "postgres") || strings.Contains(surfaces, "(not a decision)") {
			t.Fatalf("off displayed the recommendation: %s", surfaces)
		}
	})
}

func TestRecommendationRecordModeDisplaysNothingOnAnySurface(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationRecord)
	h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("expected row count"))))
	if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
		t.Fatalf("record mode displayed %+v %q", rec, notification)
	}
	if surfaces := h.displaySurfaces(flag); strings.Contains(surfaces, "expected row count") || strings.Contains(surfaces, "(not a decision)") || strings.Contains(surfaces, "advisory_recommendation") {
		t.Fatalf("record mode displayed the recommendation: %s", surfaces)
	}
}

func TestRecommendationShowModeHidesStaleAndReplacedRecommendations(t *testing.T) {
	t.Run("a replaced recommendation", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) { r.Answer, r.Reason = "postgres", "first reason" })))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) { r.Answer, r.Reason = "sqlite", "second reason" })))
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.ID != flag+".r2" || rec.Answer != "sqlite" || notification != rec.Text {
			t.Fatalf("%+v %q", rec, notification)
		}
		if surfaces := h.displaySurfaces(flag); strings.Contains(surfaces, "first reason") || strings.Contains(surfaces, "postgres") {
			t.Fatalf("a replaced recommendation was displayed: %s", surfaces)
		}
	})
	t.Run("an abstention superseded by a recommendation", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("expected row count"))))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		if rec, _ := h.shownAdvisory(flag); rec == nil || rec.Abstain || rec.Answer != "postgres" {
			t.Fatalf("%+v", rec)
		}
		if surfaces := h.displaySurfaces(flag); strings.Contains(surfaces, "expected row count") || strings.Contains(surfaces, "Advisory abstention") {
			t.Fatalf("a superseded abstention was displayed: %s", surfaces)
		}
	})
	t.Run("an abstention gone stale", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("expected row count"))))
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
		if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
			t.Fatalf("a stale abstention was displayed: %+v %q", rec, notification)
		}
		if surfaces := h.displaySurfaces(flag); strings.Contains(surfaces, "expected row count") || strings.Contains(surfaces, "(not a decision)") {
			t.Fatalf("a stale abstention was displayed: %s", surfaces)
		}
	})
	t.Run("a criteria revision", func(t *testing.T) {
		h := newHarness(t, nil)
		h.backlog(1)
		h.approvedItem("I1", 1)
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
		flag := h.openAsk(flow.AskAnswer)
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		if rec, _ := h.shownAdvisory(flag); rec == nil {
			t.Fatal("the current recommendation was not displayed")
		}
		revision := h.item("I1").CriteriaRevision
		h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", flow.ReviseCriteriaRequest{Target: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Criteria: []string{"data is stored"}, Reason: "clarify", Revision: &revision}))
		if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
			t.Fatalf("a stale recommendation was displayed: %+v %q", rec, notification)
		}
	})
	t.Run("a closed ask", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
			t.Fatalf("a closed ask displayed its recommendation: %+v %q", rec, notification)
		}
	})
}

// reloadWithRecommendationChoice rewrites the logged recommendation's choice, as a log written while the ask still
// offered that choice would hold it, and replays the log.
func (h *harness) reloadWithRecommendationChoice(id, choice string) {
	h.t.Helper()
	events, err := h.store.Load(ctx())
	if err != nil {
		h.t.Fatal(err)
	}
	rewritten := false
	for i := range events {
		if events[i].Type != flow.EvRecommendationAttached {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(events[i].Data, &data); err != nil {
			h.t.Fatal(err)
		}
		if data["id"] == id {
			data["choice"], rewritten = choice, true
			events[i].Data, _ = json.Marshal(data)
		}
	}
	if !rewritten {
		h.t.Fatalf("no recommendation %s in the log", id)
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
}

func TestRecommendationShowModeHidesAChoiceTheAskNoLongerOffers(t *testing.T) {
	t.Run("send-back on a plan that cannot be sent back", func(t *testing.T) {
		h := newHarness(t, nil)
		h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", Slices: gateTestSlices}}))
		h.ok(h.eng.StartPlan(ctx(), "pat", "", "default", "I1"))
		flag := h.item("I1").ProposalFlag
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) {
			r.Choice, r.Reason = flow.RecommendationApprove, "the slices are small"
		})))
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Choice != flow.RecommendationApprove || notification == "" {
			t.Fatalf("a still-offered choice was not displayed: %+v %q", rec, notification)
		}
		h.reloadWithRecommendationChoice(flag+".r1", flow.RecommendationSendBack)
		if _, err := h.eng.SendBackPlan(ctx(), "pat", "", "I1", "split it"); flow.CodeOf(err) != flow.CodeConflict {
			t.Fatal("the plan could be sent back", err)
		}
		if rec := h.currentRecommendation(flag); rec != nil {
			t.Fatalf("a choice the ask no longer offers is current: %+v", rec)
		}
		if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
			t.Fatalf("a choice the ask no longer offers was displayed: %+v %q", rec, notification)
		}
		if surfaces := h.displaySurfaces(flag); strings.Contains(surfaces, "the slices are small") || strings.Contains(surfaces, "(not a decision)") {
			t.Fatalf("a choice the ask no longer offers was displayed: %s", surfaces)
		}
		h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil))
		if link := h.resolution(flag); link.Recommendation != "" || link.RecommendationDecision != "" {
			t.Fatalf("the resolution linked a choice the ask no longer offers: %+v", link)
		}
		if len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
			t.Fatal("the recommendation left the log")
		}
	})
	t.Run("send-back on a plan that can be sent back", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(flow.RecommendationSendBack))))
		h.eng = h.reload()
		if rec, notification := h.shownAdvisory(flag); rec == nil || rec.Choice != flow.RecommendationSendBack || notification == "" {
			t.Fatalf("a still-offered send-back was not displayed: %+v %q", rec, notification)
		}
		h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "too broad"))
		if link := h.resolution(flag); link.Recommendation != flag+".r1" || link.RecommendationDecision != flow.RecommendationEqual {
			t.Fatalf("%+v", link)
		}
	})
}
