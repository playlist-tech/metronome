package slack

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestAskMessageShowsTheAdvisoryLine(t *testing.T) {
	board, _ := url.Parse("https://board.example.com")
	const advisory = `Advisory recommendation from advisor, run run-1 (not a decision): answer "postgres". Reason: <the> service`
	const shown = `Advisory recommendation from advisor, run run-1 (not a decision): answer "postgres". Reason: &lt;the&gt; service`
	ask := flow.SlackAsk{SlackAskSpan: flow.SlackAskSpan{FlagID: "F1"}, Op: flow.SlackAskPost, ItemID: "I1", Ref: "acme/app#1", Title: "Store data", Ask: flow.AskAnswer, Question: "Which database?", Advisory: advisory}
	want := "Metronome: acme/app#1 — Store data (item-level, answer ask F1)\nWhich database?\n" + shown + "\nAnswer with `metronome answer F1 \"your answer\"`. <https://board.example.com/items/I1|Open on the board>"
	if got := askMessage(board, ask); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	ask.Op, ask.Reminder, ask.Since = flow.SlackAskRemind, 1, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if got := askMessage(board, ask); !strings.Contains(got, "\nWhich database?\n"+shown+"\nAnswer with") {
		t.Fatalf("reminder = %q", got)
	}
	ask.Op, ask.Reminder = flow.SlackAskPost, 0
	ask.Advisory = ""
	if got := askMessage(board, ask); strings.Contains(got, "Advisory") || !strings.Contains(got, "Which database?\nAnswer with") {
		t.Fatalf("an ask without a shown recommendation = %q", got)
	}
	approval := flow.SlackAsk{SlackAskSpan: flow.SlackAskSpan{FlagID: "F2"}, Op: flow.SlackAskPost, Action: "approve", ItemID: "I1", Ref: "acme/app#1", Title: "Store data", Ask: flow.AskApprove, PlanRevision: 1, Tier: 1, SliceCount: 2,
		Advisory: `Advisory recommendation from advisor (not a decision): choose "approve". Reason: small plan`}
	if got := askMessage(board, approval); !strings.Contains(got, "Approve plan revision 1, tier 1, 2 slices.\nAdvisory recommendation from advisor (not a decision): choose \"approve\". Reason: small plan\n<https://board.example.com/items/I1|Open on the board>") {
		t.Fatalf("approval = %q", got)
	}
}

// Escaping grows a 400-rune advisory up to five-fold, so a button-bearing answer post would outgrow
// Slack's 3000-character section block; the advisory line gives way to a short note instead.
func TestAskMessageKeepsALongAdvisoryWithinTheSectionBlock(t *testing.T) {
	board, _ := url.Parse("https://board.example.com")
	ask := flow.SlackAsk{SlackAskSpan: flow.SlackAskSpan{FlagID: "F1"}, Op: flow.SlackAskPost, Action: "answer", ItemID: "I1", Ref: "acme/app#1",
		Title: strings.Repeat("&", 150), Ask: flow.AskAnswer, Question: strings.Repeat("<", 239), Advisory: strings.Repeat("<>&", 200)}
	without := ask
	without.Advisory = ""
	if base := askMessage(board, without); len(base) > 2799 {
		t.Fatalf("fixture too long without an advisory: %d", len(base))
	}
	got := askMessage(board, ask)
	if len(got) > 2799 {
		t.Fatalf("message is %d bytes, over the section-block bound", len(got))
	}
	question := strings.Repeat("&lt;", 239)
	if !strings.Contains(got, "\n"+question+"\nAdvisory recommendation — review on the board.\nAnswer with `metronome answer F1 \"your answer\"`.") {
		t.Fatalf("got %q", got)
	}
	if strings.Contains(got, "&lt;&gt;&amp;") {
		t.Fatalf("the oversized advisory text was kept: %q", got)
	}
	ask.Advisory = `Advisory recommendation from advisor (not a decision): answer "postgres". Reason: <the> service`
	if got := askMessage(board, ask); !strings.Contains(got, "\n"+question+"\nAdvisory recommendation from advisor (not a decision): answer \"postgres\". Reason: &lt;the&gt; service\nAnswer with") {
		t.Fatalf("a short advisory = %q", got)
	}
}

// An advisory is escaped up to five-fold and must not crowd the assumed-decision list out of the
// message: the list collapses to a count only when the decisions themselves do not fit.
func TestApprovalMessageKeepsAssumedDecisionsWhenAnAdvisoryIsPresent(t *testing.T) {
	board, _ := url.Parse("https://board.example.com")
	ask := flow.SlackAsk{Op: flow.SlackAskPost, Action: "approve", ItemID: "I1", Ref: strings.Repeat("&", 60), Title: strings.Repeat("&", 60), PlanRevision: 1, Tier: 1, SliceCount: 2,
		Advisory:  strings.Repeat("&", 400),
		Decisions: []flow.PlanDecision{{Question: "Format?", Assumed: strings.Repeat("a", 300)}, {Question: "Storage?", Assumed: strings.Repeat("b", 300)}}}
	const list = "\nFormat?: "
	got := approvalMessage(board, ask)
	if !strings.Contains(got, list+strings.Repeat("a", 300)+"\nStorage?: "+strings.Repeat("b", 300)) || strings.Contains(got, "Approving accepts") {
		t.Fatalf("a decision list that fits without the advisory was collapsed: %q", got)
	}
	if !strings.Contains(got, strings.Repeat("&amp;", 400)) {
		t.Fatalf("the advisory is missing: %q", got)
	}
	if len(got) > 2799 {
		t.Fatalf("message is %d bytes, over the section cap", len(got))
	}

	ask.Decisions = []flow.PlanDecision{{Question: "Format?", Assumed: strings.Repeat("a", 1500)}, {Question: "Storage?", Assumed: strings.Repeat("b", 1500)}}
	got = approvalMessage(board, ask)
	if !strings.Contains(got, "Approving accepts 2 assumed decisions — review on the board") || strings.Contains(got, "aaaa") {
		t.Fatalf("decisions too long on their own did not fall back to the count: %q", got)
	}
	if len(got) > 2799 {
		t.Fatalf("message is %d bytes, over the section cap", len(got))
	}

	// The list fits without the advisory but not together with it: the advisory stays and the list collapses.
	// The first check ignores the advisory, so the list must pass it (about 1650 bytes without the advisory) and
	// only the final guard, which counts the advisory (about 3000 bytes with it), may collapse the list.
	ask.Decisions = []flow.PlanDecision{{Question: "Format?", Assumed: strings.Repeat("a", 450)}, {Question: "Storage?", Assumed: strings.Repeat("b", 450)}}
	withoutAdvisory := ask
	withoutAdvisory.Advisory = ""
	if fits := approvalMessage(board, withoutAdvisory); strings.Contains(fits, "Approving accepts") || len(fits) > 2799 {
		t.Fatalf("fixture: the list does not fit without the advisory (%d bytes): %q", len(fits), fits)
	}
	got = approvalMessage(board, ask)
	if !strings.Contains(got, "Approving accepts 2 assumed decisions") || strings.Contains(got, "aaaa") {
		t.Fatalf("decisions that overflow together with the advisory were not collapsed: %q", got)
	}
	if !strings.Contains(got, strings.Repeat("&amp;", 400)) {
		t.Fatalf("the advisory is missing: %q", got)
	}
	if len(got) > 2799 {
		t.Fatalf("message is %d bytes, over the section cap", len(got))
	}
}

// Whatever the decision list, affected positions and escaped advisory add up to, the plan approval
// message stays inside the section-block bound and keeps the assumed-decision disclosure.
func TestApprovalMessageStaysWithinTheSectionBoundWithALongAdvisory(t *testing.T) {
	board, _ := url.Parse("https://board.example.com")
	affected := make([]int, 300)
	for i := range affected {
		affected[i] = 1000 + i
	}
	for name, decisions := range map[string][]flow.PlanDecision{
		"list nearly fills the bound":         {{Question: "Format?", Assumed: strings.Repeat("a", 600)}, {Question: "Storage?", Assumed: strings.Repeat("b", 600)}},
		"list fits only without the advisory": {{Question: "Format?", Assumed: strings.Repeat("a", 450)}, {Question: "Storage?", Assumed: strings.Repeat("b", 450)}},
		"list far over the bound":             {{Question: "Format?", Assumed: strings.Repeat("a", 3000)}, {Question: "Storage?", Assumed: strings.Repeat("b", 3000)}},
	} {
		ask := flow.SlackAsk{Op: flow.SlackAskPost, Action: "approve", ItemID: strings.Repeat("&", 150), Ref: strings.Repeat("&", 60), Title: strings.Repeat("&", 60), PlanRevision: 1, Tier: 1, SliceCount: 2,
			Affected: affected, Advisory: strings.Repeat("&", 400), Decisions: decisions}
		got := approvalMessage(board, ask)
		if len(got) > 2799 {
			t.Fatalf("%s: message is %d bytes, over the section-block bound", name, len(got))
		}
		if !strings.Contains(got, "Format?: ") && !strings.Contains(got, "Approving accepts 2 assumed decisions — review on the board") {
			t.Fatalf("%s: the assumed-decision disclosure is missing: %q", name, got)
		}
		if !strings.Contains(got, "Open on the board>") && !strings.Contains(got, "Review on the board.") {
			t.Fatalf("%s: the board link is missing: %q", name, got)
		}
	}
}

func (f *askFixture) renderReceipts() []flow.RenderReceipt {
	f.test.Helper()
	events, err := f.st.Load(f.test.Context())
	if err != nil {
		f.test.Fatal(err)
	}
	var receipts []flow.RenderReceipt
	for _, event := range events {
		if event.Type != flow.EvRenderReceipt {
			continue
		}
		var receipt flow.RenderReceipt
		if err := json.Unmarshal(event.Data, &receipt); err != nil {
			f.test.Fatal(err)
		}
		receipts = append(receipts, receipt)
	}
	return receipts
}

func (f *askFixture) recommend(flagID, mode string) {
	f.test.Helper()
	f.must(f.eng.SetWorkstreamRecommendation(f.test.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	req := flow.RecommendationRequest{Answer: "postgres", Reason: "the service already runs one", Advisor: "advisor"}
	f.eng.View(func(s *flow.State) {
		req.Owner, req.CriteriaRevision = s.Flags[flagID].Owner, s.Items["I1"].CriteriaRevision
	})
	f.must(f.eng.AttachRecommendation(f.test.Context(), "operator", "", flagID, req))
}

func TestSlackAskPostRecordsARenderReceiptForTheShownRecommendation(t *testing.T) {
	f := newAskFixture(t)
	flag := f.raise("")
	f.recommend(flag, flow.RecommendationShow)
	if counts := f.deliver(); counts.Posted != 1 || counts.Pending != 0 || len(f.fake.writes) != 1 || !strings.Contains(f.fake.writes[0].text, "Advisory recommendation from advisor") {
		t.Fatalf("%+v %v", counts, f.fake.writes)
	}
	want := flow.RenderReceipt{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceNotification, Recipient: "pat@example.com"}
	if receipts := f.renderReceipts(); len(receipts) != 1 || receipts[0] != want {
		t.Fatalf("receipts = %+v", receipts)
	}
	f.restart()
	f.sender = NewAskSender(f.sender.client)
	f.deliver()
	f.must(f.eng.ResolveFlag(f.test.Context(), "pat@example.com", "", flag, "sqlite"))
	events, err := f.st.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.Type != flow.EvFlagResolved || !strings.Contains(string(last.Data), `"recommendation_shown":true`) {
		t.Fatalf("%s %s", last.Type, last.Data)
	}
	if receipts := f.renderReceipts(); len(receipts) != 1 {
		t.Fatalf("receipts = %+v", receipts)
	}
}

func TestSlackAskPostRecoversTheRenderReceiptAfterARestartBeforeItWasRecorded(t *testing.T) {
	f := newAskFixture(t)
	flag := f.raise("")
	f.recommend(flag, flow.RecommendationShow)
	f.st.failRender = true
	if counts := f.deliver(); counts.Posted != 1 || len(f.fake.writes) != 1 || !strings.Contains(f.fake.writes[0].text, "Advisory recommendation from advisor") {
		t.Fatalf("%+v %v", counts, f.fake.writes)
	}
	if receipts := f.renderReceipts(); len(receipts) != 0 {
		t.Fatalf("receipts = %+v", receipts)
	}
	events, err := f.st.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var posted bool
	for _, event := range events {
		posted = posted || event.Type == flow.EvSlackAskMessage && strings.Contains(string(event.Data), `"shown_recommendation":"`+flag+`.r1"`)
	}
	if !posted {
		t.Fatal("the recorded post does not carry the recommendation it displayed")
	}

	// The process stops after the post's message was recorded and before its receipt was: the in-memory retry is gone.
	f.st.failRender = false
	f.restart()
	f.sender = NewAskSender(f.sender.client)
	for range 2 {
		f.deliver()
	}
	if len(f.fake.writes) != 1 {
		t.Fatalf("writes = %v", f.fake.writes)
	}
	want := flow.RenderReceipt{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceNotification, Recipient: "pat@example.com"}
	if receipts := f.renderReceipts(); len(receipts) != 1 || receipts[0] != want {
		t.Fatalf("receipts = %+v", receipts)
	}
	f.must(f.eng.ResolveFlag(f.test.Context(), "pat@example.com", "", flag, "sqlite"))
	if events, err = f.st.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.Type != flow.EvFlagResolved || !strings.Contains(string(last.Data), `"recommendation_shown":true`) {
		t.Fatalf("%s %s", last.Type, last.Data)
	}
}

func TestSlackAskPostKeepsTheRenderReceiptWhileItsAppendKeepsFailing(t *testing.T) {
	f := newAskFixture(t)
	flag := f.raise("")
	f.recommend(flag, flow.RecommendationShow)
	want := flow.RenderReceipt{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceNotification, Recipient: "pat@example.com"}
	f.st.failRender = true
	for range 3 {
		f.deliver()
		if receipts := f.renderReceipts(); len(receipts) != 0 {
			t.Fatalf("receipts = %+v", receipts)
		}
		if pending := f.eng.PendingNotificationReceipts(); len(pending) != 1 || pending[0] != want {
			t.Fatalf("pending = %+v", pending)
		}
	}
	if len(f.fake.writes) != 1 || !strings.Contains(f.fake.writes[0].text, "Advisory recommendation from advisor") {
		t.Fatalf("writes = %v", f.fake.writes)
	}
	events, err := f.st.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	posted := 0
	for _, event := range events {
		if event.Type == flow.EvSlackAskMessage && strings.Contains(string(event.Data), `"shown_recommendation":"`+flag+`.r1"`) {
			posted++
		}
	}
	if posted != 1 {
		t.Fatalf("%d recorded posts carry the recommendation they displayed", posted)
	}

	f.st.failRender = false
	for range 2 {
		f.deliver()
	}
	if len(f.fake.writes) != 1 {
		t.Fatalf("writes = %v", f.fake.writes)
	}
	if receipts := f.renderReceipts(); len(receipts) != 1 || receipts[0] != want {
		t.Fatalf("receipts = %+v", receipts)
	}
	if pending := f.eng.PendingNotificationReceipts(); len(pending) != 0 {
		t.Fatalf("pending = %+v", pending)
	}
}

func TestSlackAskPostRecordsNoRenderReceiptWhenNothingIsShown(t *testing.T) {
	f := newAskFixture(t)
	flag := f.raise("")
	f.recommend(flag, flow.RecommendationRecord)
	if counts := f.deliver(); counts.Posted != 1 || len(f.fake.writes) != 1 || strings.Contains(f.fake.writes[0].text, "Advisory") {
		t.Fatalf("%+v %v", counts, f.fake.writes)
	}
	if receipts := f.renderReceipts(); len(receipts) != 0 {
		t.Fatalf("receipts = %+v", receipts)
	}
}

func TestSlackAskPostRecordsNoRenderReceiptWhenTheAdvisoryGaveWay(t *testing.T) {
	f := newAskFixture(t)
	f.must(f.eng.RaiseFlag(t.Context(), "bot", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, strings.Repeat("&", 239), ""))
	flag := "F1"
	mode := flow.RecommendationShow
	f.must(f.eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	req := flow.RecommendationRequest{Answer: "postgres", Reason: strings.Repeat("&", 1000), Advisor: "advisor"}
	f.eng.View(func(s *flow.State) {
		req.Owner, req.CriteriaRevision = s.Flags[flag].Owner, s.Items["I1"].CriteriaRevision
	})
	f.must(f.eng.AttachRecommendation(t.Context(), "operator", "", flag, req))
	if counts := f.deliver(); counts.Posted != 1 || len(f.fake.writes) != 1 || !strings.Contains(f.fake.writes[0].text, "Advisory recommendation — review on the board.") {
		t.Fatalf("%+v %v", counts, f.fake.writes)
	}
	if receipts := f.renderReceipts(); len(receipts) != 0 {
		t.Fatalf("receipts = %+v", receipts)
	}
}
