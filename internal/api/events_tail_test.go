package api_test

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func eventsTailFixture(t *testing.T, filler int) (*flow.Engine, string, string) {
	t.Helper()
	eng, _ := boardEngine(t)
	ok := boardRequireResult(t)
	ctx := t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat",
		Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app"}}}}))
	ok(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	result, err := eng.Claim(ctx, "pat", "", "team-runner", "default", "I1.1")
	if err != nil {
		t.Fatal(err)
	}
	claim, found := flow.ClaimFrom(result)
	if !found {
		t.Fatal("claim missing")
	}
	raised, err := eng.RaiseFlag(ctx, "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Confirm scope", "pat")
	if err != nil {
		t.Fatal(err)
	}
	var flagID string
	for _, event := range raised.Events {
		var data struct {
			FlagID string `json:"flag_id"`
		}
		if event.Type == flow.EvFlagRaised && json.Unmarshal(event.Data, &data) == nil {
			flagID = data.FlagID
		}
	}
	if flagID == "" {
		t.Fatal("flag_raised missing")
	}
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-2", Title: "Other work", Owner: "pat"}}))
	for i := range filler {
		ok(eng.SetOwner(ctx, "operator", "", "I2", []string{"lee", "pat"}[i%2]))
	}
	ok(eng.ResolveFlag(ctx, "pat", "", flagID, "Confirmed"))
	ok(eng.ReleaseRun(ctx, "pat", "", claim.RunID))
	return eng, claim.RunID, flagID
}

func readEventsJSON(t *testing.T, handler http.Handler, path string, out any) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	return recorder.Code
}

func TestEventsAfterPagesMatchFullRead(t *testing.T) {
	eng, _, _ := eventsTailFixture(t, 1200)
	full := eng.EventsAfter(0, 0)
	if len(full) < 1200 {
		t.Fatalf("expected a log larger than two pages, got %d events", len(full))
	}
	var paged []flow.Event
	for after := int64(0); ; {
		page := eng.EventsAfter(after, 500)
		paged = append(paged, page...)
		if len(page) < 500 {
			break
		}
		after = page[len(page)-1].Seq
	}
	if !slices.EqualFunc(paged, full, func(a, b flow.Event) bool { return a.Seq == b.Seq && a.ID == b.ID }) {
		t.Fatalf("paged read returned %d events, full read %d", len(paged), len(full))
	}
	last := full[len(full)-1].Seq
	if got := eng.EventsAfter(last, 500); got != nil {
		t.Fatalf("expected no events after the tip, got %d", len(got))
	}
	if got := eng.EventsAfter(-5, 2); len(got) != 2 || got[0].Seq != full[0].Seq {
		t.Fatalf("unexpected read from before the first event: %+v", got)
	}
	if got := eng.EventsAfter(math.MaxInt64, 0); got != nil {
		t.Fatalf("expected no events after MaxInt64, got %d", len(got))
	}
	if got := eng.EventsAfter(full[0].Seq, math.MaxInt); len(got) != len(full)-1 || got[0].Seq != full[1].Seq {
		t.Fatalf("a limit near MaxInt must return the rest of the log, got %d events", len(got))
	}
	middle := full[700].Seq
	if got := eng.EventsAfter(middle, 3); len(got) != 3 || got[0].Seq != full[701].Seq {
		t.Fatalf("unexpected page after seq %d: %+v", middle, got)
	}
	got := eng.EventsAfter(middle, 1)
	got[0].ID = "changed"
	if eng.EventsAfter(middle, 1)[0].ID == "changed" {
		t.Fatal("EventsAfter must not share the engine's log")
	}
}

func TestEventsTail(t *testing.T) {
	eng, runID, flagID := eventsTailFixture(t, 600)
	handler := api.Handler(eng)
	full := eng.EventsAfter(0, 0)
	var tail api.EventTail
	if code := readEventsJSON(t, handler, "/v1/events?tail=300", &tail); code != http.StatusOK {
		t.Fatalf("tail read: %d", code)
	}
	want := full[len(full)-300:]
	if !tail.Truncated || !slices.EqualFunc(tail.Events, want, func(a, b flow.Event) bool { return a.Seq == b.Seq && a.ID == b.ID && a.Type == b.Type }) {
		t.Fatalf("tail does not match the last 300 events of the full read (truncated %t, %d events)", tail.Truncated, len(tail.Events))
	}
	var context []string
	for _, event := range tail.Context {
		var data struct {
			RunID  string `json:"run_id"`
			FlagID string `json:"flag_id"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if event.Seq >= want[0].Seq {
			t.Fatalf("context event %d is inside the tail", event.Seq)
		}
		context = append(context, event.Type+":"+data.RunID+data.FlagID)
	}
	if !slices.Equal(context, []string{flow.EvSliceClaimed + ":" + runID, flow.EvFlagRaised + ":" + flagID}) {
		t.Fatalf("unexpected context: %v", context)
	}

	var whole api.EventTail
	if code := readEventsJSON(t, handler, fmt.Sprintf("/v1/events?tail=%d", len(full)+10), &whole); code != http.StatusOK {
		t.Fatalf("whole-log tail read: %d", code)
	}
	if whole.Truncated || len(whole.Events) != len(full) || whole.Context == nil || len(whole.Context) != 0 {
		t.Fatalf("a tail covering the whole log must be complete with no context: truncated %t, %d events, context %v", whole.Truncated, len(whole.Events), whole.Context)
	}

	empty, _ := boardEngine(t)
	recorder := httptest.NewRecorder()
	api.Handler(empty).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/events?tail=300", nil))
	if body := recorder.Body.String(); recorder.Code != http.StatusOK || body != `{"events":[],"context":[],"truncated":false}`+"\n" {
		t.Fatalf("empty log tail: %d %q", recorder.Code, body)
	}

	for _, path := range []string{"/v1/events?tail=0", "/v1/events?tail=-1", "/v1/events?tail=x", "/v1/events?tail=10&after=3", "/v1/events?tail=10&limit=5"} {
		if code := readEventsJSON(t, handler, path, &api.EventTail{}); code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", path, code)
		}
	}
}
