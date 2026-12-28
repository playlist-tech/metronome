package flow_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

// A recorded wait that expires with no event recorded changes the ask's token at its revisit time. Every surface
// judges the wait at the caller's current time, so the display reads, the render receipt check, a
// recommendation_response and a plain resolution all treat the recommendation as stale alike, rather than the reads
// judging it at the last event's time.
func TestAnExpiredWaitIsJudgedAtTheCallersTimeEverywhere(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	item := flow.Subject{Kind: flow.SubjectItem, ID: "I1"}
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", item, "waiting on the vendor", h.clock.Now().Add(time.Hour)))
	h.shownAsk(flag, answerOf("postgres"))
	if rec, notification := h.shownAdvisory(flag); rec == nil || notification == "" || h.currentRecommendation(flag) == nil {
		t.Fatalf("the recommendation is not displayed while the wait is active: %+v %q", rec, notification)
	}

	h.clock.advance(2 * time.Hour)
	seq := h.eng.LastSeq()

	if rec := h.currentRecommendation(flag); rec != nil {
		t.Fatalf("CurrentRecommendation kept a recommendation built before the wait expired: %+v", rec)
	}
	if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
		t.Fatalf("the board and Slack displayed a recommendation built before the wait expired: %+v %q", rec, notification)
	}
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Inbox("pat") {
			if view := s.FlagView(f); view.AdvisoryRecommendation != nil {
				t.Fatalf("the inbox displayed a recommendation built before the wait expired: %+v", view.AdvisoryRecommendation)
			}
		}
	})
	if receipts := h.eng.PendingNotificationReceipts(); len(receipts) != 0 {
		t.Fatalf("a notification receipt is pending for a stale recommendation: %+v", receipts)
	}
	_, err := h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat")
	wantCode(t, err, flow.CodeConflict)
	if h.eng.LastSeq() != seq {
		t.Fatal("a read or a refused command recorded an event")
	}

	_, err = h.eng.ResolveFlagWithLink(responding(flag, flow.RecommendationAcceptedUnchanged, ""), "pat", "", flag, "postgres", "", "")
	wantCode(t, err, flow.CodeConflict)
	if h.flag(flag).Closed {
		t.Fatal("a recommendation_response to a stale recommendation settled the ask")
	}

	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "postgres"))
	if link, _ := h.responseLink(flag); link.Recommendation != "" || link.RecommendationResponse != "" {
		t.Fatalf("the resolution linked a recommendation built before the wait expired: %+v", link)
	}
}

// A board, inbox or Slack render judges every open ask's recommendation in one read, and so builds the workstream's
// advisor index once, not once per recommendation and per item, slice and flag it renders.
func TestARenderBuildsEachAdvisorIndexOnce(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(4)
	h.recommendMode(flow.RecommendationShow)
	var flags []string
	for i := 1; i <= 4; i++ {
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I" + string(rune('0'+i))}, flow.AskAnswer, "Which database?", "pat"))
		flags = append(flags, "F"+string(rune('0'+i)))
	}
	for _, flag := range flags {
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
	}

	before := flow.AdvisorIndexBuilds()
	shown := 0
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if view := s.FlagView(f); view.AdvisoryRecommendation != nil {
				shown++
			}
		}
		for _, f := range s.Inbox("pat") {
			s.FlagView(f)
		}
		for id := range s.Items {
			s.ItemView(id)
		}
		for _, flag := range flags {
			if s.CurrentRecommendation(flag) == nil {
				t.Errorf("%s has no current recommendation", flag)
			}
		}
	})
	if shown != len(flags) {
		t.Fatalf("the render showed %d recommendations, want %d", shown, len(flags))
	}
	if builds := flow.AdvisorIndexBuilds() - before; builds != 1 {
		t.Fatalf("one render built the advisor index %d times, want once", builds)
	}

	before = flow.AdvisorIndexBuilds()
	asks := h.eng.SlackAsks()
	if builds := flow.AdvisorIndexBuilds() - before; builds != 1 || len(asks) == 0 {
		t.Fatalf("one Slack render of %d asks built the advisor index %d times, want once", len(asks), builds)
	}
}
