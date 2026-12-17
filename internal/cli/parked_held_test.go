package cli_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestTimedOutAnswerAskStaysAnswerableWhileTheSliceIsParkedAndHeld(t *testing.T) {
	clock := clienv.NewRunClock()
	e := clienv.NewBriefEnvWithClock(t, clock)
	e.OK("laptop", "next", "--runner", "laptop")
	e.OK("laptop", "ask", "--run", "R1", "--type", "answer", "--question", "CSV or JSON?")
	clock.Advance(flow.DefaultConfig().AskTimeout + 30*time.Minute)
	e.OK("pat", "tick")

	b := e.Board()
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
	if out := e.OK("pat", "inbox", "pat"); !strings.Contains(out, ask.ID) || !strings.Contains(out, waited) {
		t.Fatalf("inbox:\n%s", out)
	}
	if out := e.OK("pat", "board"); !strings.Contains(out, "held: "+ask.ID+" waiting on pat (parked after the ask timed out)") || !strings.Contains(out, waited) {
		t.Fatalf("board:\n%s", out)
	}

	peer := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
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
	peer.OK("my_inbox", nil, &inbox)
	if peer.Close() != 0 {
		t.Fatal(peer.Stderr.String())
	}
	if len(inbox.Asks) != 1 || inbox.Asks[0].ID != ask.ID || inbox.Asks[0].Waited != "24h30m0s" || !inbox.Asks[0].SliceParkedHeld ||
		inbox.Asks[0].ParkedAt.IsZero() || inbox.Asks[0].SliceID != "I1.1" || !inbox.Asks[0].RaisedAt.Equal(ask.RaisedAt) {
		t.Fatalf("my_inbox = %+v", inbox)
	}

	if out, code := e.Run("cloud", "next", "--runner", "cloud", "--slice", "I1.1"); code == 0 || !strings.Contains(out, "I1.1 held: "+ask.ID) {
		t.Fatalf("next while held exited %d:\n%s", code, out)
	}
	e.OK("pat", "answer", ask.ID, "CSV")
	if out := e.OK("cloud", "next", "--runner", "cloud", "--slice", "I1.1"); !strings.Contains(out, "claimed slice I1.1") || !strings.Contains(out, "CSV") {
		t.Fatalf("next after the answer:\n%s", out)
	}
}

func TestTimedOutPlanningAskIsShownAsHeldPlanWorkNotAParkedSlice(t *testing.T) {
	clock := clienv.NewRunClock()
	e := clienv.NewEnvWithClock(t, store.NewMemory(), clock)
	e.OK("pat", "backlog", "sync", e.File("backlog.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Add export", Owner: "pat", PredictedTier: clienv.Intp(1)}}}))
	e.OK("planner", "next", "--stage", "plan", "--runner", "laptop")
	e.OK("planner", "ask", "--run", "R1", "--type", "answer", "--question", "CSV or JSON?")
	clock.Advance(flow.DefaultConfig().AskTimeout + 30*time.Minute)
	e.OK("pat", "tick")

	var ask flow.Flag
	for _, f := range e.Board().Flags {
		if f.Ask == flow.AskAnswer {
			ask = f
		}
	}
	if ask.ID == "" || ask.Closed || ask.ParkedAt.IsZero() || ask.Subject.Kind != flow.SubjectItem {
		t.Fatalf("ask = %+v", ask)
	}
	if out := e.OK("pat", "inbox", "pat"); !strings.Contains(out, "24h30m0s (plan or amend work parked, held)") || strings.Contains(out, "slice parked") {
		t.Fatalf("inbox:\n%s", out)
	}

	peer := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var inbox struct {
		Asks []map[string]any `json:"asks"`
	}
	peer.OK("my_inbox", nil, &inbox)
	if peer.Close() != 0 {
		t.Fatal(peer.Stderr.String())
	}
	if len(inbox.Asks) != 1 || inbox.Asks[0]["id"] != ask.ID || inbox.Asks[0]["item_work_held"] != true || inbox.Asks[0]["slice_parked_held"] != nil || inbox.Asks[0]["item_id"] != "I1" {
		t.Fatalf("my_inbox = %+v", inbox)
	}

	clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{Tool: "revise_criteria", Path: "/v1/criteria/revise", Status: "criteria_revised",
		Body: `{"target":{"kind":"item","id":"I1"},"criteria":["the v2 endpoint is used"],"reason":"narrowed","revision":0}`,
		Args: map[string]any{"target": "I1", "revision": 0, "criteria": []string{"the v2 endpoint is used"}, "reason": "narrowed"}, Shown: []string{"the v2 endpoint is used"}})
	e.OK("pat", "tick")
	if out := e.OK("planner", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1"); !strings.Contains(out, "I1") {
		t.Fatalf("plan claim after the criteria change:\n%s", out)
	}
}
