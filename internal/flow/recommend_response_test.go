package flow_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

type responseLink struct {
	FlagID                       string `json:"flag_id"`
	Recommendation               string `json:"recommendation"`
	RecommendationDecision       string `json:"recommendation_decision"`
	RecommendationResponse       string `json:"recommendation_response"`
	RecommendationResponseReason string `json:"recommendation_response_reason"`
}

func (h *harness) responseLink(flagID string) (responseLink, map[string]json.RawMessage) {
	h.t.Helper()
	for _, event := range h.loggedEvents(flow.EvFlagResolved) {
		var link responseLink
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(event.Data, &link); err != nil {
			h.t.Fatal(err)
		}
		if err := json.Unmarshal(event.Data, &fields); err != nil {
			h.t.Fatal(err)
		}
		if link.FlagID == flagID {
			return link, fields
		}
	}
	h.t.Fatalf("no flag_resolved for %s", flagID)
	return responseLink{}, nil
}

func responding(flagID, response, reason string) context.Context {
	return flow.WithRecommendationResponse(ctx(), flagID, flow.RecommendationResponse{Response: response, Reason: reason})
}

// shownAsk raises an ask in show mode, attaches a recommendation and records that its owner saw it.
func (h *harness) shownAsk(flag string, edit func(*flow.RecommendationRequest)) {
	h.t.Helper()
	h.recommendMode(flow.RecommendationShow)
	h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, edit)))
	h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceInbox, h.flag(flag).Owner))
}

func TestExplicitResponseToAFreeTextRecommendationIsRecordedBesideTheDecision(t *testing.T) {
	for name, tc := range map[string]struct {
		answer, response, reason string
	}{
		"accepted unchanged": {"postgres", flow.RecommendationAcceptedUnchanged, ""},
		"edited":             {"postgres 17 with a read replica", flow.RecommendationEdited, "we need a replica"},
		"rejected":           {"sqlite", flow.RecommendationRejected, "the data fits on one disk\n\tand ops is one person"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.questionAsk()
			h.shownAsk(flag, answerOf("postgres"))
			h.ok(h.eng.ResolveFlagWithLink(responding(flag, tc.response, tc.reason), "pat", "", flag, tc.answer, "", ""))
			want := responseLink{FlagID: flag, Recommendation: flag + ".r1", RecommendationDecision: flow.RecommendationNotCompared,
				RecommendationResponse: tc.response, RecommendationResponseReason: tc.reason}
			if link, _ := h.responseLink(flag); link != want {
				t.Fatalf("%+v", link)
			}
			h.eng = h.reload()
			if link, _ := h.responseLink(flag); link != want || !h.flag(flag).Closed {
				t.Fatalf("after replay: %+v", link)
			}
		})
	}
}

func TestExplicitResponseToAChoiceRecommendationKeepsTheComparison(t *testing.T) {
	for name, tc := range map[string]struct {
		choice, text, response, decision string
	}{
		"accepted unchanged": {flow.DeployChoiceRevert, "roll back", flow.RecommendationAcceptedUnchanged, flow.RecommendationEqual},
		"edited":             {flow.DeployChoiceRevert, "roll back only the schema change", flow.RecommendationEdited, flow.RecommendationEqual},
		"rejected":           {flow.DeployChoiceFixForward, "patch the migration", flow.RecommendationRejected, flow.RecommendationDiffers},
		"rejected by a plain answer, which runs again": {"", "try again", flow.RecommendationRejected, flow.RecommendationDiffers},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeploy()
			h.shownAsk(flag, choiceOf(flow.DeployChoiceRevert))
			h.ok(h.eng.ResolveDeployFailure(responding(flag, tc.response, "because"), "pat", "", flag, tc.choice, tc.text, ""))
			want := responseLink{FlagID: flag, Recommendation: flag + ".r1", RecommendationDecision: tc.decision,
				RecommendationResponse: tc.response, RecommendationResponseReason: "because"}
			if link, _ := h.responseLink(flag); link != want {
				t.Fatalf("%+v", link)
			}
		})
	}
	t.Run("failed release choice", func(t *testing.T) {
		h := newHarness(t, nil)
		flag, _ := h.failedRelease("deploy log line 12")
		h.shownAsk(flag, choiceOf(flow.ReleaseChoiceRunAgain))
		h.ok(h.eng.ResolveReleaseFailure(responding(flag, flow.RecommendationRejected, "the failure is not transient"), "pat", "", flag, flow.ReleaseChoiceFixForward, "patch it"))
		want := responseLink{FlagID: flag, Recommendation: flag + ".r1", RecommendationDecision: flow.RecommendationDiffers,
			RecommendationResponse: flow.RecommendationRejected, RecommendationResponseReason: "the failure is not transient"}
		if link, _ := h.responseLink(flag); link != want {
			t.Fatalf("%+v", link)
		}
	})
	t.Run("failed release run again", func(t *testing.T) {
		h := newHarness(t, nil)
		flag, _ := h.failedRelease("deploy log line 12")
		h.shownAsk(flag, choiceOf(flow.ReleaseChoiceRunAgain))
		h.ok(h.eng.ResolveReleaseFailure(responding(flag, flow.RecommendationAcceptedUnchanged, ""), "pat", "", flag, flow.ReleaseChoiceRunAgain, "try again"))
		if link, _ := h.responseLink(flag); link.RecommendationResponse != flow.RecommendationAcceptedUnchanged || link.RecommendationDecision != flow.RecommendationEqual {
			t.Fatalf("%+v", link)
		}
	})
}

func TestResolutionWithoutAnExplicitResponseIsNotCountedAsAccepted(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeploy()
	h.shownAsk(flag, choiceOf(flow.DeployChoiceRevert))
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
	link, fields := h.responseLink(flag)
	if link.RecommendationDecision != flow.RecommendationEqual {
		t.Fatalf("%+v", link)
	}
	for _, field := range []string{"recommendation_response", "recommendation_response_reason"} {
		if _, ok := fields[field]; ok {
			t.Fatalf("a resolution with no explicit response recorded %s: %s", field, h.loggedEvents(flow.EvFlagResolved)[0].Data)
		}
	}
}

func TestExplicitResponseIsRefusedWhereItCannotBeRecorded(t *testing.T) {
	long := strings.Repeat("é", flow.MaxRecommendationReasonRunes+1)
	for name, tc := range map[string]struct {
		setup              func(h *harness, flag string)
		answer             string
		response, reason   string
		code               flow.ErrorCode
		wantMessageContain string
	}{
		"no recommendation": {
			setup: func(h *harness, flag string) { h.recommendMode(flow.RecommendationShow) }, answer: "postgres",
			response: flow.RecommendationAcceptedUnchanged, code: flow.CodeConflict, wantMessageContain: "no current recommendation",
		},
		"recorded but never shown": {
			setup: func(h *harness, flag string) {
				h.recommendMode(flow.RecommendationRecord)
				h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
			}, answer: "postgres", response: flow.RecommendationAcceptedUnchanged, code: flow.CodeConflict, wantMessageContain: "was not shown to pat",
		},
		"shown only to someone else": {
			setup: func(h *harness, flag string) {
				h.recommendMode(flow.RecommendationShow)
				h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
				h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "sam"))
			}, answer: "postgres", response: flow.RecommendationAcceptedUnchanged, code: flow.CodeConflict, wantMessageContain: "was not shown to pat",
		},
		"replaced after it was shown": {
			setup: func(h *harness, flag string) {
				h.shownAsk(flag, answerOf("postgres"))
				h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("sqlite"))))
			}, answer: "sqlite", response: flow.RecommendationAcceptedUnchanged, code: flow.CodeConflict, wantMessageContain: "was not shown to pat",
		},
		"an abstention": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, abstaining("expected row count")) }, answer: "postgres",
			response: flow.RecommendationRejected, code: flow.CodeConflict, wantMessageContain: "abstention",
		},
		"accepted unchanged with a different answer": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "sqlite",
			response: flow.RecommendationAcceptedUnchanged, code: flow.CodeConflict, wantMessageContain: "not accepted_unchanged",
		},
		"rejected with the recommended answer": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "postgres",
			response: flow.RecommendationRejected, code: flow.CodeConflict, wantMessageContain: "not rejected",
		},
		"edited with the recommended answer": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "postgres",
			response: flow.RecommendationEdited, code: flow.CodeConflict, wantMessageContain: "not edited",
		},
		"an unknown response": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "postgres",
			response: "accepted", code: flow.CodeInvalid, wantMessageContain: "must be one of accepted_unchanged, edited, rejected",
		},
		"a reason without a response": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "postgres",
			reason: "because", code: flow.CodeInvalid, wantMessageContain: "needs a recommendation_response",
		},
		"an overlong reason": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "sqlite",
			response: flow.RecommendationRejected, reason: long, code: flow.CodeInvalid, wantMessageContain: "longer than 2000",
		},
		"a control character in the reason": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "sqlite",
			response: flow.RecommendationRejected, reason: "bad\x1b[31m", code: flow.CodeInvalid, wantMessageContain: "control characters",
		},
		"invalid UTF-8 in the reason": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "sqlite",
			response: flow.RecommendationRejected, reason: "bad\xff", code: flow.CodeInvalid, wantMessageContain: "valid UTF-8",
		},
		"a run credential in the reason": {
			setup: func(h *harness, flag string) { h.shownAsk(flag, answerOf("postgres")) }, answer: "sqlite",
			response: flow.RecommendationRejected, reason: "token " + flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43), code: flow.CodeInvalid, wantMessageContain: "run credential",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.questionAsk()
			tc.setup(h, flag)
			_, err := h.eng.ResolveFlagWithLink(responding(flag, tc.response, tc.reason), "pat", "", flag, tc.answer, "", "")
			if flow.CodeOf(err) != tc.code || !strings.Contains(err.Error(), tc.wantMessageContain) {
				t.Fatalf("err = %v", err)
			}
			if !h.flagOpen(flag) || len(h.loggedEvents(flow.EvFlagResolved)) != 0 {
				t.Fatal("a refused response settled the ask")
			}
		})
	}
	t.Run("someone other than the owner", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.shownAsk(flag, answerOf("postgres"))
		_, err := h.eng.ResolveFlagWithLink(responding(flag, flow.RecommendationAcceptedUnchanged, ""), "operator", "", flag, "postgres", "", "")
		if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "only pat, the owner of ask "+flag) {
			t.Fatalf("err = %v", err)
		}
		if !h.flagOpen(flag) {
			t.Fatal("a refused response settled the ask")
		}
	})
	t.Run("a stale recommendation", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.shownAsk(flag, answerOf("postgres"))
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
		_, err := h.eng.ResolveFlagWithLink(responding(flag, flow.RecommendationAcceptedUnchanged, ""), "sam", "", flag, "postgres", "", "")
		if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "no current recommendation") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a choice that differs is rejected, not edited", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.shownAsk(flag, choiceOf(flow.DeployChoiceRevert))
		_, err := h.eng.ResolveDeployFailure(responding(flag, flow.RecommendationEdited, ""), "pat", "", flag, flow.DeployChoiceFixForward, "patch", "")
		if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "rejected, not edited") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a command that does not settle the ask", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.shownAsk(flag, answerOf("postgres"))
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which region?", "pat"))
		_, err := h.eng.ResolveFlagWithLink(responding(flag, flow.RecommendationAcceptedUnchanged, ""), "pat", "", "F2", "eu", "", "")
		if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "did not settle ask "+flag) {
			t.Fatalf("err = %v", err)
		}
		if !h.flagOpen("F2") {
			t.Fatal("the other ask was settled")
		}
	})
}

func TestExplicitResponseRetryReturnsTheOriginalResult(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.shownAsk(flag, answerOf("postgres"))
	first := h.ok(h.eng.ResolveFlagWithLink(responding(flag, flow.RecommendationEdited, "tuned"), "pat", "settle-1", flag, "postgres 17", "pat", ""))
	again := h.ok(h.eng.ResolveFlagWithLink(responding(flag, flow.RecommendationEdited, "tuned"), "pat", "settle-1", flag, "postgres 17", "pat", ""))
	if !again.Duplicate || len(again.Events) != len(first.Events) || again.Events[0].Seq != first.Events[0].Seq || string(again.Events[0].Data) != string(first.Events[0].Data) {
		t.Fatalf("first %+v, again %+v", first, again)
	}
	if got := len(h.loggedEvents(flow.EvFlagResolved)); got != 1 {
		t.Fatalf("flag_resolved = %d", got)
	}
}
