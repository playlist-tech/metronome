package slack

import (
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
