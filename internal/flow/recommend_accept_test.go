package flow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

type acceptedLink struct {
	FlagID                 string `json:"flag_id"`
	Answer                 string `json:"answer"`
	Recommendation         string `json:"recommendation"`
	RecommendationDisplay  string `json:"recommendation_display"`
	RecommendationDecision string `json:"recommendation_decision"`
	RecommendationShown    *bool  `json:"recommendation_shown"`
	RecommendationResponse string `json:"recommendation_response"`
}

func (h *harness) acceptedLink(flagID string) (link acceptedLink, actor string) {
	h.t.Helper()
	for _, event := range h.loggedEvents(flow.EvFlagResolved) {
		var got acceptedLink
		if err := json.Unmarshal(event.Data, &got); err != nil {
			h.t.Fatal(err)
		}
		if got.FlagID == flagID {
			return got, event.Actor
		}
	}
	h.t.Fatalf("no flag_resolved for %s", flagID)
	return acceptedLink{}, ""
}

func (h *harness) wantAccepted(flagID, decision string) acceptedLink {
	h.t.Helper()
	link, actor := h.acceptedLink(flagID)
	if actor != "pat" || link.Recommendation != flagID+".r1" || link.RecommendationDisplay != flow.RecommendationShow ||
		link.RecommendationDecision != decision || link.RecommendationShown == nil || !*link.RecommendationShown ||
		link.RecommendationResponse != flow.RecommendationAcceptedUnchanged {
		h.t.Fatalf("by %s: %+v", actor, link)
	}
	if h.flagOpen(flagID) {
		h.t.Fatal("the accepted ask is still open")
	}
	return link
}

func TestAcceptRecommendationSettlesAFreeTextAskWithTheRecommendedAnswer(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.shownAsk(flag, answerOf("postgres"))
	h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "", flag, flag+".r1"))
	if link := h.wantAccepted(flag, flow.RecommendationNotCompared); link.Answer != "postgres" {
		t.Fatal(link)
	}
	if got := h.flag(flag); got.Answer != "postgres" || got.AnsweredBy != "pat" {
		t.Fatalf("%+v", got)
	}
	h.eng = h.reload()
	if got := h.flag(flag); !got.Closed || got.Answer != "postgres" {
		t.Fatalf("after replay: %+v", got)
	}
}

func TestAcceptRecommendationTakesTheRecommendedChoiceThroughItsCommand(t *testing.T) {
	t.Run("failed deploy", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.shownAsk(flag, choiceOf(flow.DeployChoiceRevert))
		res := h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "", flag, ""))
		h.wantAccepted(flag, flow.RecommendationEqual)
		if releaseEventCount(res, flow.EvDeployRevert) != 1 {
			t.Fatal(res.Events)
		}
	})
	t.Run("failed release", func(t *testing.T) {
		h := newHarness(t, nil)
		flag, _ := h.failedRelease("deploy log line 12")
		h.shownAsk(flag, choiceOf(flow.ReleaseChoiceFixForward))
		res := h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "", flag, ""))
		h.wantAccepted(flag, flow.RecommendationEqual)
		if releaseEventCount(res, flow.EvReleaseFixForward) != 1 {
			t.Fatal(res.Events)
		}
	})
	t.Run("plan approval", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.shownAsk(flag, choiceOf(flow.RecommendationApprove))
		h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "", flag, ""))
		h.wantAccepted(flag, flow.RecommendationEqual)
		if it := h.item("I1"); it.Status != flow.ItemExecuting || it.PlanApprovedBy != "pat" {
			t.Fatalf("%+v", it)
		}
	})
	t.Run("plan send-back", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.shownAsk(flag, choiceOf(flow.RecommendationSendBack))
		res := h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "", flag, ""))
		h.wantAccepted(flag, flow.RecommendationEqual)
		if releaseEventCount(res, flow.EvPlanDeclined) != 1 {
			t.Fatal(res.Events)
		}
	})
}

func TestAcceptRecommendationRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		setup   func(h *harness) string
		actor   string
		code    flow.ErrorCode
		message string
	}{
		"off mode": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.shownAsk(flag, answerOf("postgres"))
			h.recommendMode(flow.RecommendationOff)
			return flag
		}, code: flow.CodeConflict, message: "recommendation.mode off, so ask F1 offers no one-action accept"},
		"record mode": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.shownAsk(flag, answerOf("postgres"))
			h.recommendMode(flow.RecommendationRecord)
			return flag
		}, code: flow.CodeConflict, message: "recommendation.mode record, so ask F1 offers no one-action accept"},
		"stale after an owner change": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.shownAsk(flag, answerOf("postgres"))
			h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
			return flag
		}, actor: "sam", code: flow.CodeConflict, message: "recommendation F1.r1 is stale"},
		"an abstention": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.shownAsk(flag, abstaining("expected row count"))
			return flag
		}, code: flow.CodeConflict, message: "is an abstention, so there is nothing to accept"},
		"no recommendation": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.recommendMode(flow.RecommendationShow)
			return flag
		}, code: flow.CodeConflict, message: "has no recommendation to accept"},
		"never shown to the owner": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.recommendMode(flow.RecommendationShow)
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
			return flag
		}, code: flow.CodeConflict, message: "has not been shown to pat"},
		"someone other than the owner": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.shownAsk(flag, answerOf("postgres"))
			return flag
		}, actor: "operator", code: flow.CodeConflict, message: "only pat, the owner of ask F1, can accept"},
		"a recommendation other than the one shown": {setup: func(h *harness) string {
			flag := h.questionAsk()
			h.shownAsk(flag, answerOf("postgres"))
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("sqlite"))))
			h.ok(h.renderReceipt(flag, flag+".r2", flow.RenderSurfaceInbox, "pat"))
			return flag
		}, code: flow.CodeConflict, message: "is F1.r2, not F1.r1"},
		"an approval the proposer could not give": {setup: func(h *harness) string {
			h.backlog(1)
			h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
			h.ok(h.eng.ProposePlan(ctx(), "pat", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
			flag := h.item("I1").ProposalFlag
			if _, err := h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil); flow.CodeOf(err) != flow.CodeConflict {
				h.t.Fatalf("the proposer could approve their own plan by hand: %v", err)
			}
			h.shownAsk(flag, choiceOf(flow.RecommendationApprove))
			return flag
		}, code: flow.CodeConflict, message: "could not approve it by hand: a plan proposed by hand needs a different actor"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := tc.setup(h)
			actor := tc.actor
			if actor == "" {
				actor = "pat"
			}
			before := h.eng.LastSeq()
			_, err := h.eng.AcceptRecommendation(ctx(), actor, "accept-1", flag, flag+".r1")
			if flow.CodeOf(err) != tc.code || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("err = %v", err)
			}
			if !h.flagOpen(flag) || h.eng.LastSeq() != before {
				t.Fatal("a refused accept changed the ask")
			}
		})
	}
	t.Run("a closed ask", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.shownAsk(flag, answerOf("postgres"))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		_, err := h.eng.AcceptRecommendation(ctx(), "pat", "", flag, "")
		if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "already closed") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAcceptRecommendationRetryReturnsTheOriginalResult(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.shownAsk(flag, answerOf("postgres"))
	first := h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "accept-1", flag, ""))
	for _, eng := range []*flow.Engine{h.eng, h.reload()} {
		h.eng = eng
		again := h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "accept-1", flag, ""))
		if !again.Duplicate || len(again.Events) != len(first.Events) || again.Events[0].ID != first.Events[0].ID || string(again.Events[0].Data) != string(first.Events[0].Data) {
			t.Fatalf("first %+v, again %+v", first, again)
		}
	}
	if got := len(h.loggedEvents(flow.EvFlagResolved)); got != 1 {
		t.Fatalf("flag_resolved = %d", got)
	}
	_, err := h.eng.AcceptRecommendation(ctx(), "sam", "accept-1", flag, "")
	wantCode(t, err, flow.CodeConflict)
}

func TestAcceptRecommendationRequestIDOfAnotherCommandIsRefused(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.shownAsk(flag, answerOf("postgres"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "raise-1", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which region?", "pat"))
	_, err := h.eng.AcceptRecommendation(ctx(), "pat", "raise-1", flag, "")
	if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "used for a different command") {
		t.Fatalf("err = %v", err)
	}
	if !h.flagOpen(flag) {
		t.Fatal("the ask was settled")
	}
}

func TestAMatchingAnswerWithoutAnExplicitResponseIsNotCountedAsAccepted(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.shownAsk(flag, answerOf("postgres"))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "postgres"))
	link, _ := h.acceptedLink(flag)
	if link.Recommendation != flag+".r1" || link.RecommendationResponse != "" {
		t.Fatalf("%+v", link)
	}
	if strings.Contains(string(h.loggedEvents(flow.EvFlagResolved)[0].Data), "recommendation_response") {
		t.Fatal("a resolution with no explicit response recorded one")
	}
}

func TestAcceptRecommendationRefusesARunToken(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.shownAsk(flag, answerOf("postgres"))
	_, err := h.eng.AcceptRecommendation(flow.WithRunGrant(ctx(), flow.RunGrant{RunID: "R1", Actor: "pat"}), "pat", "", flag, "")
	wantCode(t, err, flow.CodeForbidden)
}

func TestAcceptRecommendationWithoutAnIDIsPinnedToTheRecommendationFirstRead(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeploy()
	h.shownAsk(flag, choiceOf(flow.DeployChoiceRevert))
	_, err := flow.AcceptRecommendationAround(ctx(), h.eng, "pat", "accept-1", flag, "", func() {
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(req *flow.RecommendationRequest) {
			req.Choice, req.Reason = flow.DeployChoiceRevert, "a different reason"
		})))
		h.ok(h.renderReceipt(flag, flag+".r2", flow.RenderSurfaceInbox, "pat"))
	})
	if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "is "+flag+".r2, not "+flag+".r1") {
		t.Fatalf("err = %v", err)
	}
	if !h.flagOpen(flag) {
		t.Fatal("the ask settled on a recommendation the owner did not accept")
	}
	h.ok(h.eng.AcceptRecommendation(ctx(), "pat", "accept-2", flag, ""))
	if link, _ := h.acceptedLink(flag); link.Recommendation != flag+".r2" || link.RecommendationResponse != flow.RecommendationAcceptedUnchanged {
		t.Fatalf("%+v", link)
	}
}
