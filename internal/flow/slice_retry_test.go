package flow_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func parkedHeldSlice(t *testing.T, h *harness) (flow.Claim, string) {
	t.Helper()
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "owner"))
	c, id := timedOutAnswerAsk(h)
	h.ok(h.eng.Tick(ctx()))
	wantParkedHeld(h, c.SliceID, id)
	return c, id
}

func wantRetried(t *testing.T, h *harness, c flow.Claim, id, actor, reason string) {
	t.Helper()
	flag := heldFlag(h, id)
	if !flag.Closed || flag.Outcome != "resolved" || flag.AnsweredBy != actor || !flag.AnsweredAt.Equal(h.clock.Now()) ||
		flag.Answer != "closed: retried by "+actor+": "+reason || flag.Retry == nil ||
		*flag.Retry != (flow.FlagRetry{By: actor, At: h.clock.Now(), Reason: reason}) {
		t.Fatalf("flag = %+v retry = %+v", flag, flag.Retry)
	}
	var held []flow.Flag
	h.eng.View(func(s *flow.State) { held = s.SliceView(c.SliceID).HoldAsks })
	if len(held) != 0 {
		t.Fatalf("hold asks after retry = %+v", held)
	}
	next := h.claim("cloud")
	if next.SliceID != c.SliceID {
		t.Fatal(next)
	}
	if history := h.history(next.RunID); history.Reason != flow.ResumeAskTimedOut {
		t.Fatalf("history = %+v", history)
	}
}

func TestRetrySliceLiftsTheParkedHold(t *testing.T) {
	for _, actor := range []string{"pat", "operator"} {
		t.Run(actor, func(t *testing.T) {
			h := newHarness(t, nil)
			c, id := parkedHeldSlice(t, h)
			result := h.ok(h.eng.RetrySlice(ctx(), actor, "retry", c.SliceID, "  the owner is away; go with v2  "))
			wantEventTypes(t, result, flow.EvSliceRetried, flow.EvFlagResolved)
			var payload map[string]any
			if err := json.Unmarshal(result.Events[0].Data, &payload); err != nil || payload["slice_id"] != c.SliceID ||
				!reflect.DeepEqual(payload["flag_ids"], []any{id}) || payload["reason"] != "the owner is away; go with v2" || result.Events[0].Actor != actor {
				t.Fatal(payload, err)
			}
			h.eng = h.reload()
			wantRetried(t, h, c, id, actor, "the owner is away; go with v2")
		})
	}
}

func TestRetrySliceRefusals(t *testing.T) {
	h := newHarness(t, nil)
	c, id := parkedHeldSlice(t, h)
	h.ok(h.eng.AddMember(ctx(), "operator", "", "default", "member"))
	seq := h.eng.LastSeq()
	for _, actor := range []string{"owner", "member", "outsider", "laptop"} {
		_, err := h.eng.RetrySlice(ctx(), actor, "", c.SliceID, "go")
		wantCode(t, err, flow.CodeForbidden)
	}
	_, err := h.eng.RetrySlice(flow.WithRunGrant(ctx(), flow.RunGrant{}), "pat", "", c.SliceID, "go")
	wantCode(t, err, flow.CodeForbidden)
	for _, bad := range []string{"", "   ", "bad\nreason", "\xff", "bad\x00reason", "bad reason", strings.Repeat("é", 251), "mrt_R1_" + strings.Repeat("a", 43)} {
		_, err := h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, bad)
		wantCode(t, err, flow.CodeInvalid)
	}
	_, err = h.eng.RetrySlice(ctx(), "pat", "", "I9.9", "go")
	wantCode(t, err, flow.CodeNotFound)
	if h.eng.LastSeq() != seq {
		t.Fatal("refused retries appended events")
	}
	wantParkedHeld(h, c.SliceID, id)
	h.ok(h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, strings.Repeat("é", 250)))
}

func TestRetrySliceRunTokenRefused(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	claimed := h.ok(h.eng.Claim(ctx(), "laptop", "", "laptop", "", ""))
	claim, _ := flow.ClaimFrom(claimed)
	grant, err := h.eng.RunGrant(claimed.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.FlagRun(ctx(), "laptop", "", claim.RunID, flow.AskAnswer, "Which endpoint?", ""))
	h.clock.advance(h.cfg.AskTimeout)
	h.ok(h.eng.Tick(ctx()))
	seq := h.eng.LastSeq()
	_, err = h.eng.RetrySlice(flow.WithRunGrant(ctx(), grant), "pat", "", claim.SliceID, "go")
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.RetrySlice(ctx(), claimed.RunToken, "", claim.SliceID, "go")
	wantCode(t, err, flow.CodeForbidden)
	if h.eng.LastSeq() != seq {
		t.Fatal("run-token retry appended events")
	}
}

func TestRetrySliceRefusedWithoutAParkedHeldAsk(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	_, err := h.eng.RetrySlice(ctx(), "pat", "", "I1.1", "go")
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I1.2"}, flow.AskDecide, "Ready to start?", "pat"))
	_, err = h.eng.RetrySlice(ctx(), "pat", "", "I1.2", "go")
	wantCode(t, err, flow.CodeConflict)
	c := h.claim("laptop")
	h.ok(h.eng.FlagRun(ctx(), "laptop", "", c.RunID, flow.AskAnswer, "Which endpoint?", ""))
	_, err = h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, "go")
	wantCode(t, err, flow.CodeConflict)
	h.clock.advance(h.cfg.AskTimeout)
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, "go"))
	_, err = h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, "go")
	wantCode(t, err, flow.CodeConflict)
}

func TestRetrySliceRefusedAfterTheHoldLiftedOtherwise(t *testing.T) {
	for _, lift := range []string{"answered", "criteria"} {
		t.Run(lift, func(t *testing.T) {
			h := newHarness(t, nil)
			c, id := parkedHeldSlice(t, h)
			if lift == "answered" {
				h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "v2"))
			} else {
				h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest(c.SliceID, 0, "the v2 endpoint is used")))
			}
			seq := h.eng.LastSeq()
			_, err := h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, "go")
			wantCode(t, err, flow.CodeConflict)
			if n := countEvents(h, flow.EvSliceRetried); n != 0 {
				t.Fatalf("slice_retried events = %d", n)
			}
			if lift == "answered" && h.eng.LastSeq() != seq {
				t.Fatal("refused retry appended events")
			}
		})
	}
}

func TestRetrySliceRequestIdentity(t *testing.T) {
	h := newHarness(t, nil)
	c, _ := parkedHeldSlice(t, h)
	result := h.ok(h.eng.RetrySlice(ctx(), "pat", "retry", c.SliceID, "go with v2"))
	seq := h.eng.LastSeq()
	for _, reason := range []string{"go with v2", " go with v2 "} {
		retry := h.ok(h.eng.RetrySlice(ctx(), "pat", "retry", c.SliceID, reason))
		if !retry.Duplicate || !reflect.DeepEqual(result.Events, retry.Events) {
			t.Fatal(retry)
		}
	}
	h.eng = h.reload()
	if retry := h.ok(h.eng.RetrySlice(ctx(), "pat", "retry", c.SliceID, "go with v2")); !retry.Duplicate || !reflect.DeepEqual(result.Events, retry.Events) {
		t.Fatal(retry)
	}
	_, err := h.eng.RetrySlice(ctx(), "pat", "retry", c.SliceID, "changed")
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.RetrySlice(ctx(), "operator", "retry", c.SliceID, "go with v2")
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.RetrySlice(ctx(), "outsider", "retry", c.SliceID, "go with v2")
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.RetrySlice(ctx(), "pat", "retry", "I1.2", "go with v2")
	if err == nil {
		t.Fatal("retry of another slice under the same request ID succeeded")
	}
	if h.eng.LastSeq() != seq {
		t.Fatal("duplicate or conflicting retries appended events")
	}
}

func TestRetrySliceStopsReminders(t *testing.T) {
	h := reminderHarness(t, flow.PartialReminders{RemindAfter: remindAfter("1h"), MaxReminders: intp(50), EscalateTo: remindAfter(flow.EscalateNone)})
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.ok(h.eng.FlagRun(ctx(), "laptop", "", c.RunID, flow.AskAnswer, "Which endpoint?", ""))
	id := "F2"
	h.clock.now = heldFlag(h, id).TimeoutAt
	h.ok(h.eng.Tick(ctx()))
	wantParkedHeld(h, c.SliceID, id)
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvWaitsReminded)
	h.ok(h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, "go with v2"))
	reminders := heldFlag(h, id).Reminders
	for range 3 {
		h.clock.advance(time.Hour)
		wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
	}
	if got := heldFlag(h, id).Reminders; got != reminders {
		t.Fatalf("reminders after retry = %d, want %d", got, reminders)
	}
}

func TestRetrySliceTransitions(t *testing.T) {
	h := newHarness(t, nil)
	c, id := parkedHeldSlice(t, h)
	seq := h.eng.LastSeq()
	h.ok(h.eng.RetrySlice(ctx(), "pat", "", c.SliceID, "go with v2"))
	list, _ := h.eng.Transitions(flow.DefaultWorkstream, seq, 10)
	if len(list) != 1 || list[0].Transition != "answered" || list[0].Ask == nil || list[0].Ask.ID != id || list[0].Ask.Answer != "closed: retried by pat: go with v2" {
		t.Fatalf("transitions = %+v", list)
	}
}

func TestLogBeforeSliceRetryReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_slice_retry.jsonl")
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
	if !strings.Contains(strings.Join(types, ","), flow.EvSliceParkedHeld+","+flow.EvFlagResolved+","+flow.EvSliceClaimed) {
		t.Fatalf("fixture lacks an answered parked-held ask: %v", types)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_slice_retry.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	if f := state.Flags["F2"]; f == nil || !f.Closed || f.Retry != nil || f.ParkedAt.IsZero() {
		t.Fatalf("flag = %+v", f)
	}
}
