package flow_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type stalenessCause struct {
	name string
	// raise raises the ask and returns its flag; it runs after the advisor is added.
	raise func(h *harness) string
	// change changes what the advice was built from.
	change func(h *harness)
}

func questionRaise(h *harness) string { return h.questionAsk() }

func stalenessCauses() []stalenessCause {
	return []stalenessCause{
		{"owner", questionRaise, func(h *harness) { h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam")) }},
		{"owner away and back", questionRaise, func(h *harness) {
			h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
			h.ok(h.eng.SetOwner(ctx(), "sam", "", "I1", "pat"))
		}},
		{"allowed choices", func(h *harness) string {
			flag := h.failedDeploy()
			if choices := h.onlyAsk().Choices; len(choices) != len(flow.DeployChoices) {
				h.t.Fatalf("failed-deploy ask choices: %+v", choices)
			}
			return flag
		}, func(h *harness) {
			// A retry limit the failed deploy already reaches withdraws run-again from the open ask.
			h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(1)}))
			if choices := h.onlyAsk().Choices; len(choices) != len(flow.DeployChoices)-1 {
				h.t.Fatalf("the change left the ask's choices alone: %+v", choices)
			}
		}},
		{"evidence", questionRaise, func(h *harness) {
			// Another ask on the item answered is evidence the advice did not see.
			h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which region?", "pat"))
			h.ok(h.eng.ResolveFlag(ctx(), "pat", "", "F2", "eu-west"))
		}},
		{"rules", func(h *harness) string {
			h.backlog(1)
			h.ok(h.eng.AddRule(ruleAuth("owner"), "owner", "", "default", flow.RuleSpec{Trigger: flow.EvFlagRaised}))
			h.ok(h.eng.ShareRule(ruleAuth("owner"), "owner", "", "default", "N1"))
			h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
			return "F1"
		}, func(h *harness) { h.ok(h.eng.UnshareRule(ruleAuth("owner"), "owner", "", "default", "N1")) }},
		{"hold", questionRaise, func(h *harness) {
			h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "waiting on the vendor", h.clock.Now().Add(24*time.Hour)))
		}},
	}
}

func TestAdvisorAttachRefusesAReplyBuiltBeforeAChange(t *testing.T) {
	causes := append(stalenessCauses(), stalenessCause{"advisor configuration", questionRaise, func(h *harness) {
		model := map[string]string{"model": "large"}
		h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
	}})
	for _, cause := range causes {
		t.Run(cause.name, func(t *testing.T) {
			h := advisorHarness(t)
			h.addAdvisor(nil)
			cause.raise(h)
			ask := h.onlyAsk()
			revision := h.storedAdvisor().CursorRevision
			cause.change(h)
			before := h.eng.LastSeq()
			reply := flow.AdvisorReply{FlagID: ask.FlagID, Token: ask.Token, Reason: "the advisor read the evidence"}
			if len(ask.Choices) > 0 {
				reply.Choice = ask.Choices[len(ask.Choices)-1].ID
			} else {
				reply.Answer = "postgres"
			}
			_, err := h.eng.AttachAdvisorRecommendation(ctx(), "operator", "", "default", "advice", flow.AdvisorAttach{AdvisorReply: reply, AdvisorRevision: revision, Delivery: ask.Delivery})
			wantCode(t, err, flow.CodeConflict)
			if !strings.Contains(err.Error(), "stale") || h.eng.LastSeq() != before {
				t.Fatalf("a reply built before the change was not refused as stale: %v", err)
			}
			wantReason := ""
			if cause.name == "advisor configuration" {
				wantReason = flow.ReasonAdvisorReconfigured
			}
			if reason := flow.ReasonOf(err); reason != wantReason {
				t.Fatalf("refusal reason %q, want %q: %v", reason, wantReason, err)
			}
			if h.currentRecommendation(ask.FlagID) != nil {
				t.Fatal("a refused reply became the current recommendation")
			}
		})
	}
}

func TestAdvisorRecommendationGoesStaleAtReadAndResolution(t *testing.T) {
	for _, cause := range stalenessCauses() {
		t.Run(cause.name, func(t *testing.T) {
			h := advisorHarness(t)
			h.addAdvisor(nil)
			flag := cause.raise(h)
			ask := h.onlyAsk()
			h.ok(h.attachAdvice(ask, func(r *flow.AdvisorReply) {
				if r.Choice != "" {
					r.Choice = ask.Choices[len(ask.Choices)-1].ID
				}
			}))
			rec := h.currentRecommendation(flag)
			if rec == nil || rec.AskToken != ask.Token {
				t.Fatalf("the attached recommendation does not carry the token it was built from: %+v", rec)
			}
			cause.change(h)
			if rec := h.currentRecommendation(flag); rec != nil {
				t.Fatalf("the change left the recommendation current: %+v", rec)
			}
			if len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
				t.Fatal("the stale recommendation left the audit trail")
			}
		})
	}
}

// Recording a wait after the attach changes the ask's active-wait part, and so its token: the attached
// recommendation is no longer current, the resolution does not link it, and the log keeps it.
func TestAdvisorRecommendationIsNotLinkedAfterAWaitIsRecorded(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	flag := h.questionAsk()
	ask := h.onlyAsk()
	h.ok(h.attachAdvice(ask, nil))
	if h.currentRecommendation(flag) == nil {
		t.Fatal("the attached recommendation is not current")
	}
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "waiting on the vendor", h.clock.Now().Add(24*time.Hour)))
	if again := h.onlyAsk(); again.Token == ask.Token {
		t.Fatal("recording a wait did not change the ask's token")
	}
	if rec := h.currentRecommendation(flag); rec != nil {
		t.Fatalf("the recommendation stayed current after a wait was recorded: %+v", rec)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
	resolved := h.loggedEvents(flow.EvFlagResolved)
	if len(resolved) != 1 {
		t.Fatalf("resolutions: %d", len(resolved))
	}
	var link struct {
		Recommendation string `json:"recommendation"`
		Decision       string `json:"recommendation_decision"`
		Missing        string `json:"recommendation_missing"`
	}
	if err := json.Unmarshal(resolved[0].Data, &link); err != nil {
		t.Fatal(err)
	}
	if link.Recommendation != "" || link.Decision != flow.RecommendationNoneInTime || link.Missing != flow.AdvisorMissingStale {
		t.Fatalf("the resolution linked the stale recommendation: %s", resolved[0].Data)
	}
	if len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
		t.Fatal("the stale recommendation left the audit trail")
	}
	h.eng = h.reload()
	if len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
		t.Fatal("the stale recommendation did not replay")
	}
}

func TestAdvisorRecommendationCarriesMissingFactsAndOwnerQuestions(t *testing.T) {
	questions := []flow.OwnerQuestion{
		{Owner: "data-team", Question: "Does the export need to keep running?", Blocker: "export-cutover"},
		{Owner: "", Question: "who answers this?"},
		{Owner: "data-team", Question: ""},
		{Owner: "two\nlines", Question: "a multi-line owner"},
		{Owner: "data-team", Question: strings.Repeat("x", flow.MaxRecommendationQuestionRunes+1)},
		{Owner: "ops", Question: "Is the nightly window fixed?"},
	}
	t.Run("an answer", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		h.ok(h.attachAdvice(h.onlyAsk(), func(r *flow.AdvisorReply) {
			r.MissingFacts, r.Questions = []string{"expected row count"}, questions
		}))
		rec := h.currentRecommendation(flag)
		if rec == nil || rec.Answer != "postgres" || !slices.Equal(rec.MissingFacts, []string{"expected row count"}) {
			t.Fatalf("an answer with missing facts: %+v", rec)
		}
		if len(rec.Questions) != 2 || rec.Questions[0] != questions[0] || rec.Questions[1] != questions[5] || rec.QuestionsDropped != 4 {
			t.Fatalf("questions kept %+v, dropped %d", rec.Questions, rec.QuestionsDropped)
		}
		h.eng = h.reload()
		if replayed := h.currentRecommendation(flag); replayed == nil || len(replayed.Questions) != 2 || replayed.QuestionsDropped != 4 || len(replayed.MissingFacts) != 1 {
			t.Fatalf("replayed: %+v", replayed)
		}
	})
	t.Run("a choice", func(t *testing.T) {
		h := advisorHarness(t)
		h.planApprovalAsk()
		h.addAdvisor(nil)
		ask := h.onlyAsk()
		h.ok(h.attachAdvice(ask, func(r *flow.AdvisorReply) {
			r.Choice, r.MissingFacts, r.Questions = flow.RecommendationApprove, []string{"approver availability"}, questions[:1]
		}))
		if rec := h.currentRecommendation(ask.FlagID); rec == nil || rec.Choice != flow.RecommendationApprove || len(rec.MissingFacts) != 1 || len(rec.Questions) != 1 {
			t.Fatalf("a choice with missing facts and a question: %+v", rec)
		}
	})
	t.Run("an abstention", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		h.ok(h.attachAdvice(h.onlyAsk(), func(r *flow.AdvisorReply) {
			r.Answer, r.Abstain, r.MissingFacts, r.Questions = "", true, []string{"expected row count"}, questions[5:]
		}))
		if rec := h.currentRecommendation(flag); rec == nil || !rec.Abstain || len(rec.Questions) != 1 || rec.QuestionsDropped != 0 {
			t.Fatalf("an abstention with a question: %+v", rec)
		}
	})
	t.Run("more questions than the bound", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		many := make([]flow.OwnerQuestion, flow.MaxRecommendationQuestions+3)
		for i := range many {
			many[i] = flow.OwnerQuestion{Owner: "ops", Question: "question"}
		}
		h.ok(h.attachAdvice(h.onlyAsk(), func(r *flow.AdvisorReply) { r.Questions = many }))
		if rec := h.currentRecommendation(flag); rec == nil || len(rec.Questions) != flow.MaxRecommendationQuestions || rec.QuestionsDropped != 3 {
			t.Fatalf("questions past the bound: %+v", rec)
		}
	})
}

// The host's count of questions it dropped before attaching is stored with the recommendation, and the engine adds
// any it drops itself.
func TestAdvisorRecommendationStoresTheQuestionsTheHostDropped(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	flag := h.questionAsk()
	ask := h.onlyAsk()
	many := make([]flow.OwnerQuestion, flow.MaxRecommendationQuestions+1)
	for i := range many {
		many[i] = flow.OwnerQuestion{Owner: "ops", Question: "question"}
	}
	revision := h.storedAdvisor().CursorRevision
	h.ok(h.eng.AttachAdvisorRecommendation(ctx(), "operator", "", "default", "advice", flow.AdvisorAttach{
		AdvisorReply:    flow.AdvisorReply{FlagID: ask.FlagID, Token: ask.Token, Answer: "postgres", Reason: "r", Questions: many},
		AdvisorRevision: revision, Delivery: ask.Delivery, QuestionsDropped: 2,
	}))
	if rec := h.currentRecommendation(flag); rec == nil || len(rec.Questions) != flow.MaxRecommendationQuestions || rec.QuestionsDropped != 3 {
		t.Fatalf("stored questions dropped: %+v", rec)
	}
	h.eng = h.reload()
	if rec := h.currentRecommendation(flag); rec == nil || rec.QuestionsDropped != 3 {
		t.Fatalf("replayed questions dropped: %+v", rec)
	}
	_, err := h.eng.AttachAdvisorRecommendation(ctx(), "operator", "", "default", "advice", flow.AdvisorAttach{
		AdvisorReply:    flow.AdvisorReply{FlagID: ask.FlagID, Token: ask.Token, Answer: "postgres", Reason: "r"},
		AdvisorRevision: revision, Delivery: ask.Delivery, QuestionsDropped: -1,
	})
	wantCode(t, err, flow.CodeInvalid)
}

type attachedDelivery struct {
	ID       string `json:"id"`
	Replaces string `json:"replaces"`
	Delivery int    `json:"delivery"`
	Resend   string `json:"resend"`
}

func (h *harness) attachedDeliveries() []attachedDelivery {
	h.t.Helper()
	var out []attachedDelivery
	for _, ev := range h.loggedEvents(flow.EvRecommendationAttached) {
		var d attachedDelivery
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestAdvisorRecordsARetryApartFromARecheck(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(func(spec *flow.AdvisorSpec) { spec.Recheck = "1h" })
	flag := h.questionAsk()
	first := h.advisorBatch()
	if len(first.Asks) != 1 || first.Asks[0].Retry || first.Asks[0].Recheck || first.Asks[0].Delivery != 1 {
		t.Fatalf("first delivery: %+v", first.Asks)
	}
	// The run was dispatched but never advanced, so the same inputs are offered again as a retry of the same delivery.
	h.recordAdvisor(h.eng.DispatchAdvisor, first)
	retry := h.advisorBatch()
	if len(retry.Asks) != 1 || !retry.Asks[0].Retry || retry.Asks[0].Recheck || retry.Asks[0].Delivery != 1 || retry.Asks[0].Token != first.Asks[0].Token {
		t.Fatalf("retry: %+v", retry.Asks)
	}
	h.ok(h.attachAdvice(retry.Asks[0], nil))
	// A retry replays the same delivery, so attaching its reply again records nothing new.
	if again := h.ok(h.attachAdvice(retry.Asks[0], nil)); !again.Duplicate {
		t.Fatalf("a retried delivery attached twice: %+v", again)
	}
	h.advanceAdvisor(retry)
	if batch := h.advisorBatch(); len(batch.Asks) != 0 {
		t.Fatalf("an advanced ask was offered before its recheck: %+v", batch.Asks)
	}
	h.clock.advance(time.Hour)
	recheck := h.advisorBatch()
	if len(recheck.Asks) != 1 || !recheck.Asks[0].Recheck || recheck.Asks[0].Retry || recheck.Asks[0].Delivery != 2 || recheck.Asks[0].Token != first.Asks[0].Token {
		t.Fatalf("recheck: %+v", recheck.Asks)
	}
	h.ok(h.attachAdvice(recheck.Asks[0], func(r *flow.AdvisorReply) { r.Answer = "sqlite" }))
	got := h.attachedDeliveries()
	want := []attachedDelivery{
		{ID: flag + ".r1", Delivery: 1, Resend: flow.RecommendationRetry},
		{ID: flag + ".r2", Replaces: flag + ".r1", Delivery: 2, Resend: flow.RecommendationRecheck},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("recorded deliveries %+v, want %+v", got, want)
	}
	if rec := h.currentRecommendation(flag); rec == nil || rec.Answer != "sqlite" || rec.Resend != flow.RecommendationRecheck || rec.Delivery != 2 {
		t.Fatalf("the recheck did not replace the recommendation: %+v", rec)
	}
	_, err := h.eng.AttachAdvisorRecommendation(ctx(), "operator", "", "default", "advice", flow.AdvisorAttach{
		AdvisorReply: flow.AdvisorReply{FlagID: flag, Token: first.Asks[0].Token, Answer: "x", Reason: "r"}, AdvisorRevision: h.storedAdvisor().CursorRevision, Resend: "again",
	})
	wantCode(t, err, flow.CodeInvalid)
}
