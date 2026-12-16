package flow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

const (
	baseA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	baseB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func inReview(t *testing.T) (*harness, string, string) {
	t.Helper()
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	return h, id, "sha-" + id
}

func openDecideAsks(h *harness, id string) []flow.Flag {
	var open []flow.Flag
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == id && f.Ask == flow.AskDecide {
				open = append(open, *f)
			}
		}
	})
	return open
}

func baseRedReport(id, head, base string, states ...string) flow.BaseChecksRequest {
	req := flow.BaseChecksRequest{SliceID: id, HeadSHA: head, BaseSHA: base}
	for i := 0; i+1 < len(states); i += 2 {
		req.Checks = append(req.Checks, flow.BaseCheck{Name: states[i], State: states[i+1]})
	}
	return req
}

func TestClassifyBaseChecks(t *testing.T) {
	for _, test := range []struct {
		checks  []flow.BaseCheck
		verdict string
		red     []string
	}{
		{[]flow.BaseCheck{{"build", flow.BaseCheckFailure}, {"api", flow.BaseCheckFailure}}, flow.BaseVerdictRed, []string{"api", "build"}},
		{[]flow.BaseCheck{{"build", flow.BaseCheckFailure}, {"api", flow.BaseCheckSuccess}}, flow.BaseVerdictOwn, nil},
		{[]flow.BaseCheck{{"build", flow.BaseCheckAbsent}}, flow.BaseVerdictOwn, nil},
		{[]flow.BaseCheck{{"build", flow.BaseCheckFailure}, {"api", flow.BaseCheckPending}}, flow.BaseVerdictWait, []string{"api"}},
		{[]flow.BaseCheck{{"build", flow.BaseCheckPending}, {"api", flow.BaseCheckAbsent}}, flow.BaseVerdictOwn, nil},
	} {
		verdict, red, err := flow.ClassifyBaseChecks(test.checks)
		if err != nil || verdict != test.verdict || strings.Join(red, ",") != strings.Join(test.red, ",") {
			t.Fatal(test, verdict, red, err)
		}
	}
	for _, checks := range [][]flow.BaseCheck{nil, {{"", flow.BaseCheckFailure}}, {{"build", "red"}}} {
		_, _, err := flow.ClassifyBaseChecks(checks)
		wantCode(t, err, flow.CodeInvalid)
	}
}

func TestBaseRedRaisesOneAskAndQueuesNoRerunOrRework(t *testing.T) {
	h, id, head := inReview(t)
	rerun := "rerun_then_rework"
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerun}))
	report := baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure, "lint", flow.BaseCheckFailure)
	wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", report)), flow.EvFlagRaised, flow.EvBaseRedRaised)
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || asks[0].Owner != "pat" || !strings.Contains(asks[0].Question, "build, lint") || !strings.Contains(asks[0].Question, "base branch at aaaaaaa") {
		t.Fatalf("want one base-red ask to the owner, got %+v", asks)
	}
	sl := h.slice(id)
	if sl.BaseRed == nil || sl.BaseRed.BaseSHA != baseA || !sl.BaseRedHeld(head) || sl.BaseRed.FlagID != asks[0].ID {
		t.Fatal(sl.BaseRed)
	}

	_, err := h.eng.BaseChecksObserved(ctx(), "github", "", report)
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure))
	wantCode(t, err, flow.CodeConflict)

	_, err = h.eng.ChecksCompletedObserved(ctx(), "github", "", id, head, false, false, "", &flow.FailingChecks{Checks: []string{"build"}, Signature: "build=FAILURE"})
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.ChecksRerunRequested(ctx(), "github", "", id, head, h.clock.Now())
	wantCode(t, err, flow.CodeConflict)
	if sl := h.slice(id); sl.Status != flow.SliceInReview || sl.Rework || sl.ChecksRerun != nil {
		t.Fatalf("base-red head queued a re-run or rework: %s rework=%v rerun=%+v", sl.Status, sl.Rework, sl.ChecksRerun)
	}

	wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseB, "build", flow.BaseCheckFailure))),
		flow.EvFlagResolved, flow.EvBaseRedCleared, flow.EvFlagRaised, flow.EvBaseRedRaised)
	if asks := openDecideAsks(h, id); len(asks) != 1 || h.slice(id).BaseRed.BaseSHA != baseB {
		t.Fatalf("a new base head must replace the ask, not add one: %+v", asks)
	}
	h.ok(h.eng.Tick(ctx()))
	if asks := openDecideAsks(h, id); len(asks) != 1 {
		t.Fatalf("tick added asks: %+v", asks)
	}
}

func TestBaseRedClearsWhenBaseTurnsGreen(t *testing.T) {
	h, id, head := inReview(t)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure)))
	wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckPending))), flow.EvBaseWaitSeen)
	_, err := h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckPending))
	wantCode(t, err, flow.CodeConflict)
	wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseB, "build", flow.BaseCheckSuccess))),
		flow.EvFlagResolved, flow.EvBaseRedCleared, flow.EvBaseWaitEnded)
	if asks := openDecideAsks(h, id); len(asks) != 0 || h.slice(id).BaseRed != nil {
		t.Fatal(asks, h.slice(id).BaseRed)
	}
	h.ok(h.eng.ChecksCompletedObserved(ctx(), "github", "", id, head, false, false, "", &flow.FailingChecks{Checks: []string{"build"}, Signature: "build=FAILURE"}))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.Rework || sl.ReworkReason != flow.ResumeChecksFailed {
		t.Fatalf("a check green on the base must follow the ordinary rework path: %s %v %s", sl.Status, sl.Rework, sl.ReworkReason)
	}
}

func TestBaseRedClearsWhenHeadMoves(t *testing.T) {
	h, id, head := inReview(t)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure)))
	h.newHead(id, "sha-next")
	if asks := openDecideAsks(h, id); len(asks) != 0 || h.slice(id).BaseRed != nil {
		t.Fatalf("head move must clear the base-red ask: %+v %+v", asks, h.slice(id).BaseRed)
	}
	_, err := h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure))
	wantCode(t, err, flow.CodeConflict)
}

func TestBaseRedHoldsQueuedChecksRework(t *testing.T) {
	h, id, head := inReview(t)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure)))
	_, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", "")
	wantCode(t, err, flow.CodeNoWork)
	if stop := reworkStop(h, id); stop != flow.ReworkStopBaseRed {
		t.Fatal(stop)
	}
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckAbsent)))
	if h.claim("fixer").SliceID != id {
		t.Fatal("rework did not resume once the check was no longer red on the base")
	}
}

func reworkStop(h *harness, id string) string {
	var stop string
	h.eng.View(func(s *flow.State) { stop = s.ReworkStop(s.Slices[id], h.clock.Now()) })
	return stop
}

func TestBaseRedDoesNotHoldNonChecksRework(t *testing.T) {
	h, id, head := inReview(t)
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure)))
	h.ok(h.eng.PRRework(ctx(), "github", "", id, head, flow.ResumeConflictsWithBase, "conflict", flow.ReworkOutcome{}))
	var view flow.Slice
	h.eng.View(func(s *flow.State) { view = s.SliceView(id) })
	if !view.Rework || view.ReworkReason != flow.ResumeConflictsWithBase || len(view.HoldAsks) != 0 {
		t.Fatalf("the base-red ask must not hold conflict rework: rework=%v %s %+v", view.Rework, view.ReworkReason, view.HoldAsks)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("conflict rework must stay claimable while the base is red")
	}
	if asks := openDecideAsks(h, id); len(asks) != 1 {
		t.Fatalf("the base-red ask stays open for the owner: %+v", asks)
	}
}

func baseWaitReport(id, head, base string) flow.BaseChecksRequest {
	return baseRedReport(id, head, base, "build", flow.BaseCheckPending, "lint", flow.BaseCheckFailure)
}

// startBaseWait reports a base result still running and lets the grace pass from that first observation.
func startBaseWait(h *harness, id, head string) {
	h.t.Helper()
	h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA)))
	h.clock.advance(flow.BaseWaitGrace)
}

func TestBaseWaitPastGraceRaisesOneAskAndHolds(t *testing.T) {
	h, id, head := inReview(t)
	firstSeen := h.clock.Now()
	wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA))), flow.EvBaseWaitSeen)
	sl := h.slice(id)
	if since, ok := sl.BaseWaitSince(head, baseA, baseWaitReport(id, head, baseA).Checks); !ok || !since.Equal(firstSeen) {
		t.Fatalf("the wait must start when the tracker first sees the base running: %v %v", since, ok)
	}
	for _, step := range []time.Duration{time.Minute, flow.BaseWaitGrace - time.Minute - time.Second} {
		h.clock.advance(step)
		_, err := h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA))
		wantCode(t, err, flow.CodeConflict)
	}
	if asks := openDecideAsks(h, id); len(asks) != 0 || h.slice(id).BaseRed != nil {
		t.Fatalf("a brief base wait must hold quietly: %+v", asks)
	}

	h.clock.advance(time.Second)
	wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA))), flow.EvFlagRaised, flow.EvBaseRedRaised)
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || asks[0].Owner != "pat" || !strings.Contains(asks[0].Question, "running since "+firstSeen.UTC().Format(time.RFC3339)) || !strings.Contains(asks[0].Question, ": build.") {
		t.Fatalf("want one base-wait ask to the owner dated from the first observation, got %+v", asks)
	}
	if sl := h.slice(id); sl.BaseRed == nil || !sl.BaseRed.Waiting || !sl.BaseRedHeld(head) || !slices.Equal(sl.BaseRed.Checks, []string{"build"}) {
		t.Fatal(sl.BaseRed)
	}
	_, err := h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA))
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.ChecksCompletedObserved(ctx(), "github", "", id, head, false, false, "", &flow.FailingChecks{Checks: []string{"build"}, Signature: "build=FAILURE"})
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.ChecksRerunRequested(ctx(), "github", "", id, head, h.clock.Now())
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.Tick(ctx()))
	if sl := h.slice(id); len(openDecideAsks(h, id)) != 1 || sl.Rework || sl.ChecksRerun != nil {
		t.Fatalf("a prolonged base wait must keep one ask and queue nothing: rework=%v rerun=%+v", sl.Rework, sl.ChecksRerun)
	}

	wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckFailure))),
		flow.EvBaseWaitEnded, flow.EvFlagResolved, flow.EvBaseRedCleared, flow.EvFlagRaised, flow.EvBaseRedRaised)
	if sl := h.slice(id); len(openDecideAsks(h, id)) != 1 || sl.BaseRed.Waiting || sl.BaseWait != nil {
		t.Fatalf("a base result that turns red must replace the wait ask with the base-red ask: %+v %+v", sl.BaseRed, sl.BaseWait)
	}
}

func TestBaseWaitRestartsWhenBaseHeadOrFailingSetChanges(t *testing.T) {
	for name, next := range map[string]flow.BaseChecksRequest{
		"base head moves":     baseWaitReport("I1.1", "sha-I1.1", baseB),
		"failing set changes": baseRedReport("I1.1", "sha-I1.1", baseA, "build", flow.BaseCheckPending, "lint", flow.BaseCheckFailure, "test", flow.BaseCheckFailure),
	} {
		t.Run(name, func(t *testing.T) {
			h, id, head := inReview(t)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA)))
			h.clock.advance(flow.BaseWaitGrace - time.Minute)
			restarted := h.clock.Now()
			wantEventTypes(t, h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", next)), flow.EvBaseWaitSeen)
			h.clock.advance(time.Minute)
			_, err := h.eng.BaseChecksObserved(ctx(), "github", "", next)
			wantCode(t, err, flow.CodeConflict)
			h.clock.advance(flow.BaseWaitGrace - time.Minute)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", next))
			if asks := openDecideAsks(h, id); len(asks) != 1 || !strings.Contains(asks[0].Question, "running since "+restarted.UTC().Format(time.RFC3339)) {
				t.Fatalf("the wait must restart at the new observation: %+v", asks)
			}
		})
	}
}

func TestBaseWaitRecordClearsWithoutAsk(t *testing.T) {
	for name, resolve := range map[string]func(h *harness, id, head string){
		"base turns green": func(h *harness, id, head string) {
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckSuccess)))
		},
		"head checks turn green": func(h *harness, id, head string) { h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, true)) },
		"head moves":             func(h *harness, id, _ string) { h.newHead(id, "sha-next") },
	} {
		t.Run(name, func(t *testing.T) {
			h, id, head := inReview(t)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA)))
			resolve(h, id, head)
			h.ok(h.eng.Tick(ctx()))
			if sl := h.slice(id); sl.BaseWait != nil || sl.BaseRed != nil || len(openDecideAsks(h, id)) != 0 {
				t.Fatalf("the base-wait record must clear: %+v %+v", sl.BaseWait, sl.BaseRed)
			}
		})
	}
}

func TestBaseWaitAskClears(t *testing.T) {
	for name, resolve := range map[string]func(h *harness, id, head string){
		"base turns green": func(h *harness, id, head string) {
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseRedReport(id, head, baseA, "build", flow.BaseCheckSuccess)))
		},
		"head moves": func(h *harness, id, _ string) { h.newHead(id, "sha-next") },
	} {
		t.Run(name, func(t *testing.T) {
			h, id, head := inReview(t)
			startBaseWait(h, id, head)
			h.ok(h.eng.BaseChecksObserved(ctx(), "github", "", baseWaitReport(id, head, baseA)))
			resolve(h, id, head)
			if asks := openDecideAsks(h, id); len(asks) != 0 || h.slice(id).BaseRed != nil {
				t.Fatalf("the base-wait ask must clear: %+v %+v", asks, h.slice(id).BaseRed)
			}
		})
	}
}
