package flow_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func timedOutAnswerAsk(h *harness) (flow.Claim, string) {
	h.t.Helper()
	c := h.claim("laptop")
	h.ok(h.eng.FlagRun(ctx(), "laptop", "", c.RunID, flow.AskAnswer, "Which endpoint?", ""))
	var id string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Subject.ID == c.SliceID && f.Ask == flow.AskAnswer {
				id = f.ID
			}
		}
	})
	h.clock.advance(h.cfg.AskTimeout)
	return c, id
}

func countEvents(h *harness, typ string) int {
	h.t.Helper()
	events, err := h.store.Load(ctx())
	if err != nil {
		h.t.Fatal(err)
	}
	n := 0
	for _, event := range events {
		if event.Type == typ {
			n++
		}
	}
	return n
}

func wantParkedHeld(h *harness, sliceID, flagID string) {
	h.t.Helper()
	sl := h.slice(sliceID)
	if sl.Status != flow.SliceQueued || sl.HoldsExecute || sl.HoldsReview || !sl.Front || sl.Resume != flow.ResumeAskTimedOut {
		h.t.Fatalf("slice = %+v, want parked at the front with no slots", sl)
	}
	if u := h.usage(); u.Execute != 0 || u.Review != 0 {
		h.t.Fatalf("usage = %+v, want no slots held", u)
	}
	flag := heldFlag(h, flagID)
	if flag.Closed || flag.Outcome != "" || flag.ParkedAt.IsZero() {
		h.t.Fatalf("flag = %+v, want open and parked", flag)
	}
	for _, claim := range []func() (flow.Result, error){
		func() (flow.Result, error) { return h.eng.Claim(ctx(), "r2", "", "r2", "", "") },
		func() (flow.Result, error) { return h.eng.Claim(ctx(), "r2", "", "r2", "", sliceID) },
	} {
		_, err := claim()
		if err == nil || !strings.Contains(err.Error(), sliceID+" held: "+flagID+" waiting on pat (parked after the ask timed out)") {
			h.t.Fatalf("claim of a parked-held slice: %v", err)
		}
	}
}

func TestTimedOutAnswerAskParksTheSliceAndKeepsHoldingIt(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c, id := timedOutAnswerAsk(h)
	result := h.ok(h.eng.Tick(ctx()))
	wantEventTypes(t, result, flow.EvSliceParkedHeld)
	var payload map[string]string
	if err := json.Unmarshal(result.Events[0].Data, &payload); err != nil || payload["slice_id"] != c.SliceID || payload["flag_id"] != id {
		t.Fatal(payload, err)
	}
	wantParkedHeld(h, c.SliceID, id)
	if flag := heldFlag(h, id); !flag.ParkedAt.Equal(h.clock.now) {
		t.Fatal(flag)
	}
	var transitions []string
	list, _ := h.eng.Transitions(flow.DefaultWorkstream, result.Events[0].Seq-1, 10)
	for _, tr := range list {
		transitions = append(transitions, tr.Transition)
	}
	if strings.Join(transitions, ",") != "parked,ask_timed_out" {
		t.Fatalf("transitions = %v", transitions)
	}

	_, err := h.eng.ResolveFlag(flow.WithRunGrant(ctx(), flow.RunGrant{}), "laptop", "", id, "the v2 one")
	wantCode(t, err, flow.CodeForbidden)
	wantParkedHeld(h, c.SliceID, id)

	h.ok(h.eng.Assign(ctx(), "pat", "", "I1", "r2"))
	if _, err := h.eng.ClaimAssigned(ctx(), "r2", "", "r2", "", ""); err == nil || !strings.Contains(err.Error(), "held: "+id) {
		t.Fatalf("assigned claim of a parked-held slice: %v", err)
	}

	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "the v2 one"))
	next, _ := flow.ClaimFrom(h.ok(h.eng.ClaimAssigned(ctx(), "r2", "", "r2", "", "")))
	if next.SliceID != c.SliceID {
		t.Fatal(next)
	}
	history := h.history(next.RunID)
	if history.Reason != flow.ResumeAskTimedOut || history.PreviousRun != c.RunID || len(history.Asks) != 1 || history.Asks[0].ID != id || history.Asks[0].Answer != "the v2 one" || history.Asks[0].AnsweredBy != "pat" {
		t.Fatalf("history = %+v", history)
	}
}

func TestParkedHeldAskIsIdempotentAcrossTicksAndRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c, id := timedOutAnswerAsk(h)
	h.ok(h.eng.Tick(ctx()))
	parkedAt := heldFlag(h, id).ParkedAt
	flags := 0
	h.eng.View(func(s *flow.State) { flags = len(s.Flags) })
	for range 3 {
		h.clock.advance(h.cfg.AskTimeout + h.cfg.StallTimeout)
		wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
		h.eng = h.reload()
		wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
	}
	wantParkedHeld(h, c.SliceID, id)
	if flag := heldFlag(h, id); !flag.ParkedAt.Equal(parkedAt) {
		t.Fatal(flag)
	}
	h.eng.View(func(s *flow.State) {
		if len(s.Flags) != flags {
			t.Fatalf("flags = %d, want %d", len(s.Flags), flags)
		}
	})
	if n := countEvents(h, flow.EvSliceParkedHeld); n != 1 {
		t.Fatalf("slice_parked_held events = %d", n)
	}
	if n := countEvents(h, flow.EvFlagTimedOut) + countEvents(h, flow.EvSliceParked); n != 0 {
		t.Fatalf("timed-out or plain park events = %d", n)
	}
}

func TestParkedHeldAskLiftsWhenCriteriaChange(t *testing.T) {
	for _, target := range []string{"I1", "I1.1"} {
		t.Run(target, func(t *testing.T) {
			h := newHarness(t, nil)
			h.backlog(1)
			h.approvedItem("I1", 1)
			c, id := timedOutAnswerAsk(h)
			h.ok(h.eng.Tick(ctx()))
			wantParkedHeld(h, c.SliceID, id)
			h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest(target, 0, "the v2 endpoint is used")))
			wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagResolved)
			if flag := heldFlag(h, id); !flag.Closed || flag.Outcome != "resolved" || !strings.Contains(flag.Answer, "criteria or plan changed") {
				t.Fatal(flag)
			}
			next := h.claim("cloud")
			if next.SliceID != c.SliceID {
				t.Fatal(next)
			}
			wantLiftedAsk(t, h.history(next.RunID), id, "Which endpoint?", "criteria or plan changed")
		})
	}
}

func TestParkedHeldAskLiftsWhenThePlanDecisionChanges(t *testing.T) {
	h := amendHarness(t, false, false)
	c, id := timedOutAnswerAsk(h)
	h.ok(h.eng.Tick(ctx()))
	if flag := heldFlag(h, id); flag.Closed || flag.ParkedAt.IsZero() {
		t.Fatal(flag)
	}
	decideAmend(h, "", 2, "XML")
	h.ok(h.eng.Tick(ctx()))
	if flag := heldFlag(h, id); !flag.Closed || flag.Outcome != "resolved" || !strings.Contains(flag.Answer, "criteria or plan changed") {
		t.Fatal(flag)
	}
	if n := countEvents(h, flow.EvSliceParkedHeld); n != 1 {
		t.Fatalf("slice_parked_held events = %d", n)
	}
	if sl := h.slice(c.SliceID); sl.Status != flow.SliceQueued {
		t.Fatal(sl)
	}
	next := h.claim("cloud")
	if next.SliceID != c.SliceID {
		t.Fatal(next)
	}
	wantLiftedAsk(t, h.history(next.RunID), id, "Which endpoint?", "criteria or plan changed")
}

// wantLiftedAsk checks that a run's brief history carries exactly the one previously timed-out question, with
// the cause that lifted its hold recorded as the answer.
func wantLiftedAsk(t *testing.T, history flow.SliceHistory, id, question, cause string) {
	t.Helper()
	if history.Reason != flow.ResumeAskTimedOut || len(history.Asks) != 1 {
		t.Fatalf("history = %+v, want one carried ask", history)
	}
	ask := history.Asks[0]
	if ask.ID != id || ask.Type != flow.AskAnswer || ask.Question != question || !strings.Contains(ask.Answer, cause) || ask.AnsweredAt.IsZero() {
		t.Fatalf("ask = %+v, want %s %q lifted by %q", ask, id, question, cause)
	}
}

func TestParkedHeldAskLiftedByARetryReasonIsCarriedIntoTheNextBrief(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c, id := timedOutAnswerAsk(h)
	h.ok(h.eng.Tick(ctx()))
	wantParkedHeld(h, c.SliceID, id)
	// The retry command is a separate change; its lift is recorded as a flag_resolved that closes the ask
	// without an answer and carries the reason, so the state is built from that event directly.
	reason := "retry: the v2 endpoint is the one to use"
	data, err := json.Marshal(map[string]string{"flag_id": id, "answer": reason, "resolution": "closed_without_answer"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Append(ctx(), []flow.Event{{ID: "retry-lift", Type: flow.EvFlagResolved, At: h.clock.Now(), Actor: "pat", Data: data}}); err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	next := h.claim("cloud")
	if next.SliceID != c.SliceID {
		t.Fatal(next)
	}
	wantLiftedAsk(t, h.history(next.RunID), id, "Which endpoint?", reason)
	if ask := h.history(next.RunID).Asks[0]; ask.AnsweredBy != "pat" {
		t.Fatalf("ask = %+v", ask)
	}
}

func TestParkedHeldAskLiftedByAnAnswerIsCarriedIntoTheNextBrief(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c, id := timedOutAnswerAsk(h)
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "the v2 one"))
	next := h.claim("cloud")
	if next.SliceID != c.SliceID {
		t.Fatal(next)
	}
	wantLiftedAsk(t, h.history(next.RunID), id, "Which endpoint?", "the v2 one")
}

func TestTimedOutAskThatNeverHeldTheSliceIsStillLeftOutOfTheBrief(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c, _ := timedOutAnswerAsk(h)
	h.clock.advance(-time.Second)
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest("I1.1", 0, "the v2 endpoint is used")))
	h.clock.advance(time.Second)
	h.ok(h.eng.Tick(ctx()))
	next := h.claim("cloud")
	if next.SliceID != c.SliceID {
		t.Fatal(next)
	}
	if history := h.history(next.RunID); len(history.Asks) != 0 {
		t.Fatalf("timed-out ask carried into the brief: %+v", history.Asks)
	}
}

func TestAnswerAskTimingOutAfterACriteriaChangeParksClaimable(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c, id := timedOutAnswerAsk(h)
	h.clock.advance(-time.Second)
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest("I1.1", 0, "the v2 endpoint is used")))
	h.clock.advance(time.Second)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagTimedOut, flow.EvSliceParked)
	if flag := heldFlag(h, id); !flag.Closed || flag.Outcome != "timed_out" || !flag.ParkedAt.IsZero() {
		t.Fatal(flag)
	}
	if next := h.claim("cloud"); next.SliceID != c.SliceID {
		t.Fatal(next)
	}
}

func TestParkedHeldAskKeepsItsReminderSchedule(t *testing.T) {
	h := reminderHarness(t, flow.PartialReminders{RemindAfter: remindAfter("1h"), MaxReminders: intp(5), EscalateTo: remindAfter(flow.EscalateNone)})
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.ok(h.eng.FlagRun(ctx(), "laptop", "", c.RunID, flow.AskAnswer, "Which endpoint?", ""))
	id := "F2"
	raised := heldFlag(h, id).RaisedAt
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvWaitsReminded)
	h.clock.now = heldFlag(h, id).TimeoutAt
	reminders := heldFlag(h, id).Reminders
	result := h.ok(h.eng.Tick(ctx()))
	parked := false
	for _, event := range result.Events {
		parked = parked || event.Type == flow.EvSliceParkedHeld
	}
	if !parked {
		t.Fatalf("events = %+v", result.Events)
	}
	after := heldFlag(h, id)
	if !after.RaisedAt.Equal(raised) || after.Reminders < reminders || !after.EscalatedAt.IsZero() {
		t.Fatalf("parking changed the reminder schedule: %+v", after)
	}
	before := after.Reminders
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvWaitsReminded)
	if got := heldFlag(h, id).Reminders; got != before+1 {
		t.Fatalf("reminders = %d, want %d", got, before+1)
	}
	wantParkedHeld(h, c.SliceID, id)
}

func TestStallOnlyParkStaysClaimable(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.clock.advance(h.cfg.Lease + h.cfg.StallTimeout + time.Second)
	result := h.ok(h.eng.Tick(ctx()))
	parked := false
	for _, event := range result.Events {
		if event.Type == flow.EvSliceParkedHeld {
			t.Fatal("a stall used the hold-keeping park")
		}
		parked = parked || event.Type == flow.EvSliceParked
	}
	if !parked {
		t.Fatalf("events = %+v", result.Events)
	}
	if next := h.claim("cloud"); next.SliceID != c.SliceID {
		t.Fatal(next)
	}
}

func TestLogBeforeParkedHeldReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_parked_held.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := flow.NewState()
	var types []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for scanner.Scan() {
		var event flow.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
		types = append(types, event.Type)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(types, ","), flow.EvFlagTimedOut+","+flow.EvSliceParked+","+flow.EvSliceClaimed) {
		t.Fatalf("fixture lacks the old timeout park: %v", types)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_parked_held.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	if f := state.Flags["F2"]; f == nil || !f.Closed || f.Outcome != "timed_out" || !f.ParkedAt.IsZero() {
		t.Fatalf("flag = %+v", f)
	}
}

func TestEarlierAskWithAMovedBasisDoesNotDropTheHeldParkOfALaterAsk(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.ok(h.eng.FlagRun(ctx(), "laptop", "", c.RunID, flow.AskAnswer, "Which endpoint?", ""))
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest(c.SliceID, 0, "the v2 endpoint is used")))
	h.ok(h.eng.RaiseFlag(ctx(), "laptop", "", flow.Subject{Kind: flow.SubjectSlice, ID: c.SliceID}, flow.AskAnswer, "Which version?", ""))
	var moved, held string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Subject.ID != c.SliceID || f.Ask != flow.AskAnswer {
				continue
			}
			if f.Question == "Which endpoint?" {
				moved = f.ID
			} else {
				held = f.ID
			}
		}
	})
	if moved == "" || held == "" {
		t.Fatalf("asks = %q, %q", moved, held)
	}
	h.clock.advance(h.cfg.AskTimeout)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagTimedOut, flow.EvSliceParked, flow.EvSliceParkedHeld)
	if flag := heldFlag(h, moved); !flag.Closed || flag.Outcome != "timed_out" || !flag.ParkedAt.IsZero() {
		t.Fatal(flag)
	}
	wantParkedHeld(h, c.SliceID, held)
	if flag := heldFlag(h, held); !flag.ParkedAt.Equal(h.clock.now) {
		t.Fatal(flag)
	}

	flags := 0
	h.eng.View(func(s *flow.State) { flags = len(s.Flags) })
	h.clock.advance(h.cfg.AskTimeout + h.cfg.StallTimeout)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
	h.eng = h.reload()
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
	wantParkedHeld(h, c.SliceID, held)
	h.eng.View(func(s *flow.State) {
		if len(s.Flags) != flags {
			t.Fatalf("flags = %d, want %d", len(s.Flags), flags)
		}
	})
	if n := countEvents(h, flow.EvSliceParkedHeld); n != 1 {
		t.Fatalf("slice_parked_held events = %d", n)
	}

	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", held, "v2"))
	if next := h.claim("cloud"); next.SliceID != c.SliceID {
		t.Fatal(next)
	}
}

func TestEarlierAskWithAMovedBasisLetsALaterHeldAskLiftWhenItsBasisMoves(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.ok(h.eng.FlagRun(ctx(), "laptop", "", c.RunID, flow.AskAnswer, "Which endpoint?", ""))
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest(c.SliceID, 0, "the v2 endpoint is used")))
	h.ok(h.eng.RaiseFlag(ctx(), "laptop", "", flow.Subject{Kind: flow.SubjectSlice, ID: c.SliceID}, flow.AskAnswer, "Which version?", ""))
	h.clock.advance(h.cfg.AskTimeout)
	h.ok(h.eng.Tick(ctx()))
	var held string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Subject.ID == c.SliceID && f.Ask == flow.AskAnswer && !f.Closed {
				held = f.ID
			}
		}
	})
	wantParkedHeld(h, c.SliceID, held)
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest(c.SliceID, 1, "the v3 endpoint is used")))
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagResolved)
	if flag := heldFlag(h, held); !flag.Closed || !strings.Contains(flag.Answer, "criteria or plan changed") {
		t.Fatal(flag)
	}
	if next := h.claim("cloud"); next.SliceID != c.SliceID {
		t.Fatal(next)
	}
}

func TestLogBeforeLiftedAskBriefReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_parked_lift_brief.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := flow.NewState()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	var lastRun string
	for scanner.Scan() {
		var event flow.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
		if event.Type == flow.EvSliceClaimed {
			var claimed struct {
				RunID string `json:"run_id"`
			}
			if err := json.Unmarshal(event.Data, &claimed); err != nil {
				t.Fatal(err)
			}
			lastRun = claimed.RunID
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_parked_lift_brief.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	// The log holds one answered ask and one that timed out the old way (flag_timed_out, slice_parked): the
	// last claim's brief carries the first and still leaves out the second.
	asks := state.Runs[lastRun].History.Asks
	if len(asks) != 1 || asks[0].Question != "Which endpoint?" || asks[0].Answer != "the v2 one" || asks[0].AnsweredBy != "pat" {
		t.Fatalf("asks = %+v", asks)
	}
	if f := state.Flags["F3"]; f == nil || f.Outcome != "timed_out" || !f.ParkedAt.IsZero() {
		t.Fatalf("flag = %+v", f)
	}
}
