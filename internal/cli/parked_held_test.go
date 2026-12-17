package cli_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestTimedOutAnswerAskStaysAnswerableWhileTheSliceIsParkedAndHeld(t *testing.T) {
	clock := newRunClock()
	e := newBriefEnvWithClock(t, clock)
	e.ok("laptop", "next", "--runner", "laptop")
	e.ok("laptop", "ask", "--run", "R1", "--type", "answer", "--question", "CSV or JSON?")
	clock.advance(flow.DefaultConfig().AskTimeout + 30*time.Minute)
	e.ok("pat", "tick")

	b := e.board()
	var ask flow.Flag
	for _, f := range b.Flags {
		if f.Ask == flow.AskAnswer {
			ask = f
		}
	}
	if ask.ID == "" || ask.Closed || ask.ParkedAt.IsZero() {
		t.Fatalf("board flags = %+v", b.Flags)
	}
	if sl := b.Slices[0]; sl.Status != flow.SliceQueued || sl.HoldsExecute || sl.HoldsReview || len(sl.HoldAsks) != 1 || sl.HoldAsks[0].ParkedAt.IsZero() {
		t.Fatalf("board slice = %+v", sl)
	}

	waited := "24h30m0s (slice parked, held)"
	if out := e.ok("pat", "inbox", "pat"); !strings.Contains(out, ask.ID) || !strings.Contains(out, waited) {
		t.Fatalf("inbox:\n%s", out)
	}
	if out := e.ok("pat", "board"); !strings.Contains(out, "held: "+ask.ID+" waiting on pat (parked after the ask timed out)") || !strings.Contains(out, waited) {
		t.Fatalf("board:\n%s", out)
	}

	peer := startMCP(t, e.deps(), mcpArgs("pat")...)
	var inbox struct {
		Asks []struct {
			ID              string    `json:"id"`
			RaisedAt        time.Time `json:"raised_at"`
			Waited          string    `json:"waited"`
			ParkedAt        time.Time `json:"parked_at"`
			SliceParkedHeld bool      `json:"slice_parked_held"`
			SliceID         string    `json:"slice_id"`
		} `json:"asks"`
	}
	peer.ok("my_inbox", nil, &inbox)
	if peer.close() != 0 {
		t.Fatal(peer.stderr.String())
	}
	if len(inbox.Asks) != 1 || inbox.Asks[0].ID != ask.ID || inbox.Asks[0].Waited != "24h30m0s" || !inbox.Asks[0].SliceParkedHeld ||
		inbox.Asks[0].ParkedAt.IsZero() || inbox.Asks[0].SliceID != "I1.1" || !inbox.Asks[0].RaisedAt.Equal(ask.RaisedAt) {
		t.Fatalf("my_inbox = %+v", inbox)
	}

	if out, code := e.run("cloud", "next", "--runner", "cloud", "--slice", "I1.1"); code == 0 || !strings.Contains(out, "I1.1 held: "+ask.ID) {
		t.Fatalf("next while held exited %d:\n%s", code, out)
	}
	e.ok("pat", "answer", ask.ID, "CSV")
	if out := e.ok("cloud", "next", "--runner", "cloud", "--slice", "I1.1"); !strings.Contains(out, "claimed slice I1.1") || !strings.Contains(out, "CSV") {
		t.Fatalf("next after the answer:\n%s", out)
	}
}
