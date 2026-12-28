package flow_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type renderReceiptLink struct {
	FlagID              string `json:"flag_id"`
	Recommendation      string `json:"recommendation"`
	RecommendationShown *bool  `json:"recommendation_shown"`
}

func (h *harness) shownLink(flagID string) renderReceiptLink {
	h.t.Helper()
	for _, event := range h.loggedEvents(flow.EvFlagResolved) {
		var link renderReceiptLink
		if err := json.Unmarshal(event.Data, &link); err != nil {
			h.t.Fatal(err)
		}
		if link.FlagID == flagID {
			return link
		}
	}
	h.t.Fatalf("no flag_resolved for %s", flagID)
	return renderReceiptLink{}
}

func (h *harness) renderReceipt(flagID, recommendation, surface, recipient string) (flow.Result, error) {
	return h.eng.RecordRenderReceipt(ctx(), flow.RenderReceipt{FlagID: flagID, Recommendation: recommendation, Surface: surface, Recipient: recipient})
}

func TestRenderReceiptRecordsEachSurfaceAtMostOnce(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationShow)
	h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
	for _, surface := range flow.RenderSurfaces {
		first := h.ok(h.renderReceipt(flag, flag+".r1", surface, "pat"))
		if first.Duplicate || len(first.Events) != 1 || first.Events[0].Type != flow.EvRenderReceipt || first.Events[0].Actor != flow.SystemActor || first.Events[0].At.IsZero() {
			t.Fatalf("%s: %+v", surface, first)
		}
		var receipt flow.RenderReceipt
		if err := json.Unmarshal(first.Events[0].Data, &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt != (flow.RenderReceipt{FlagID: flag, Recommendation: flag + ".r1", Surface: surface, Recipient: "pat"}) {
			t.Fatalf("%s: %+v", surface, receipt)
		}
		h.clock.advance(time.Minute)
		again := h.ok(h.renderReceipt(flag, flag+".r1", surface, "pat"))
		if !again.Duplicate || len(again.Events) != 1 || again.Events[0].Seq != first.Events[0].Seq || !again.Events[0].At.Equal(first.Events[0].At) {
			t.Fatalf("%s: a repeat render recorded again: %+v", surface, again)
		}
	}
	h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "sam"))
	if got := len(h.loggedEvents(flow.EvRenderReceipt)); got != len(flow.RenderSurfaces)+1 {
		t.Fatalf("render receipts = %d", got)
	}
	h.eng = h.reload()
	if again := h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "sam")); !again.Duplicate {
		t.Fatalf("a repeat render after a restart recorded again: %+v", again)
	}
}

func TestRenderReceiptRefusesAnotherSurfaceOrNoRecipient(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationShow)
	h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
	for _, receipt := range []flow.RenderReceipt{
		{FlagID: flag, Recommendation: flag + ".r1", Surface: "email", Recipient: "pat"},
		{FlagID: flag, Recommendation: flag + ".r1", Surface: "", Recipient: "pat"},
		{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceInbox, Recipient: ""},
		{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceInbox, Recipient: "pat\n"},
	} {
		if _, err := h.eng.RecordRenderReceipt(ctx(), receipt); flow.CodeOf(err) != flow.CodeInvalid {
			t.Fatalf("%+v: %v", receipt, err)
		}
	}
	if got := len(h.loggedEvents(flow.EvRenderReceipt)); got != 0 {
		t.Fatalf("render receipts = %d", got)
	}
}

func TestRenderReceiptIsRefusedWhileNothingIsDisplayed(t *testing.T) {
	for _, mode := range []string{flow.RecommendationRecord, flow.RecommendationOff} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.questionAsk()
			h.recommendMode(flow.RecommendationRecord)
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
			h.recommendMode(mode)
			if rec, notification := h.shownAdvisory(flag); rec != nil || notification != "" {
				t.Fatalf("%s displayed %+v %q", mode, rec, notification)
			}
			for _, surface := range flow.RenderSurfaces {
				if _, err := h.renderReceipt(flag, flag+".r1", surface, "pat"); flow.CodeOf(err) != flow.CodeConflict {
					t.Fatalf("%s %s: %v", mode, surface, err)
				}
			}
			if got := len(h.loggedEvents(flow.EvRenderReceipt)); got != 0 {
				t.Fatalf("render receipts = %d", got)
			}
		})
	}
}

func TestRenderReceiptIsRefusedForAStaleOrReplacedRecommendation(t *testing.T) {
	t.Run("a replaced recommendation", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("sqlite"))))
		if _, err := h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat"); flow.CodeOf(err) != flow.CodeConflict {
			t.Fatal(err)
		}
		h.ok(h.renderReceipt(flag, flag+".r2", flow.RenderSurfaceBoard, "pat"))
	})
	t.Run("an abstention a newer recommendation replaced", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("expected row count"))))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		if _, err := h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceInbox, "pat"); flow.CodeOf(err) != flow.CodeConflict {
			t.Fatal(err)
		}
	})
	t.Run("a stale recommendation", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
		for _, recipient := range []string{"pat", "sam"} {
			if _, err := h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceNotification, recipient); flow.CodeOf(err) != flow.CodeConflict {
				t.Fatal(recipient, err)
			}
		}
	})
	t.Run("an unknown recommendation or ask", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		if _, err := h.renderReceipt(flag, flag+".r9", flow.RenderSurfaceBoard, "pat"); flow.CodeOf(err) != flow.CodeConflict {
			t.Fatal(err)
		}
		if _, err := h.renderReceipt("F99", "F99.r1", flow.RenderSurfaceBoard, "pat"); flow.CodeOf(err) != flow.CodeNotFound {
			t.Fatal(err)
		}
	})
	t.Run("a closed ask", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if _, err := h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat"); flow.CodeOf(err) != flow.CodeConflict {
			t.Fatal(err)
		}
	})
	t.Run("a repeat after the recommendation was replaced returns the original receipt", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		first := h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat"))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("sqlite"))))
		if again := h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat")); !again.Duplicate || again.Events[0].Seq != first.Events[0].Seq {
			t.Fatalf("%+v", again)
		}
		if got := len(h.loggedEvents(flow.EvRenderReceipt)); got != 1 {
			t.Fatalf("render receipts = %d", got)
		}
	})
}

func TestRenderReceiptKeysAreReservedFromClients(t *testing.T) {
	if !flow.ReservedSlackRequestID(flow.RenderReceipt{FlagID: "F1", Recommendation: "F1.r1", Surface: flow.RenderSurfaceBoard, Recipient: "pat"}.RequestID()) {
		t.Fatal("a client request ID can take a render receipt's key")
	}
}

func TestResolutionRecordsWhetherTheCurrentRecommendationWasShown(t *testing.T) {
	t.Run("shown before the decision", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceInbox, "pat"))
		h.eng = h.reload()
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if link := h.shownLink(flag); link.Recommendation != flag+".r1" || link.RecommendationShown == nil || !*link.RecommendationShown {
			t.Fatalf("%+v", link)
		}
		if link := h.resolution(flag); link.RecommendationDisplay != flow.RecommendationShow || link.RecommendationDecision != flow.RecommendationNotCompared {
			t.Fatalf("%+v", link)
		}
	})
	t.Run("displayable but never rendered", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if link := h.shownLink(flag); link.Recommendation != flag+".r1" || link.RecommendationShown == nil || *link.RecommendationShown {
			t.Fatalf("%+v", link)
		}
	})
	t.Run("recorded only", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if link := h.shownLink(flag); link.RecommendationShown == nil || *link.RecommendationShown {
			t.Fatalf("%+v", link)
		}
	})
	t.Run("only a replaced recommendation was rendered", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationShow)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat"))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("sqlite"))))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if link := h.shownLink(flag); link.Recommendation != flag+".r2" || link.RecommendationShown == nil || *link.RecommendationShown {
			t.Fatalf("%+v", link)
		}
	})
	t.Run("no current recommendation", func(t *testing.T) {
		for _, stale := range []bool{false, true} {
			h := newHarness(t, nil)
			flag := h.questionAsk()
			h.recommendMode(flow.RecommendationShow)
			if stale {
				h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
				h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat"))
				h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
			}
			h.ok(h.eng.ResolveFlag(ctx(), "operator", "", flag, "sqlite"))
			events := h.loggedEvents(flow.EvFlagResolved)
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(events[len(events)-1].Data, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["recommendation_shown"]; ok {
				t.Fatalf("stale=%v: %s", stale, events[len(events)-1].Data)
			}
			if _, ok := fields["recommendation"]; ok {
				t.Fatalf("stale=%v: %s", stale, events[len(events)-1].Data)
			}
		}
	})
}

// A wait recorded after the attach changes the ask's token only while it is active. Once it lapses the attached
// recommendation is current again and takes a receipt, though the event before the receipt fell inside the wait.
// The live check judges the receipt at the command's clock; replay applies it without judging it again at any clock,
// so the log loads and the recommendation replays as rendered.
func TestRenderReceiptAfterALapsedWaitReplays(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationShow)
	h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
	waitSet := h.clock.Now()
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "waiting on the vendor", waitSet.Add(time.Hour)))
	if _, err := h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("a receipt during the wait: %v", err)
	}
	h.clock.advance(2 * time.Hour)
	h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat"))

	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	replay := func(name string, events []flow.Event) {
		t.Helper()
		state := flow.NewState()
		for _, event := range events {
			if err := state.Apply(event); err != nil {
				t.Fatalf("%s: replaying %s (seq %d): %v", name, event.Type, event.Seq, err)
			}
		}
	}
	replay("the recorded log", events)
	// The same log with the receipt's time moved back inside the wait, where the live check refuses it, still
	// replays: apply does not judge the recorded receipt at its event time or at the previous event's time.
	retimed := slices.Clone(events)
	found := false
	for i := range retimed {
		if retimed[i].Type == flow.EvRenderReceipt {
			retimed[i].At, found = waitSet.Add(time.Minute), true
		}
	}
	if !found {
		t.Fatal("no render receipt was recorded")
	}
	replay("the log with the receipt inside the wait", retimed)

	h.eng = h.reload()
	if got := len(h.loggedEvents(flow.EvRenderReceipt)); got != 1 {
		t.Fatalf("render receipts = %d", got)
	}
	if again := h.ok(h.renderReceipt(flag, flag+".r1", flow.RenderSurfaceBoard, "pat")); !again.Duplicate {
		t.Fatalf("the replayed receipt was not kept: %+v", again)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
	if link := h.shownLink(flag); link.Recommendation != flag+".r1" || link.RecommendationShown == nil || !*link.RecommendationShown {
		t.Fatalf("the replayed receipt did not mark the recommendation rendered: %+v", link)
	}
}
