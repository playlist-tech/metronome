package flow_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func submittedWithoutPR(t *testing.T, tweak func(*flow.Config)) (*harness, string) {
	t.Helper()
	h := newHarness(t, tweak)
	h.backlog(1)
	h.approvedItem("I1", 1)
	claim := h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", claim.RunID, "metronome/"+claim.SliceID))
	return h, claim.SliceID
}

func branchRead(id string, present bool) flow.SubmittedBranchRequest {
	return flow.SubmittedBranchRequest{SliceID: id, Repo: "acme/app", Branch: "metronome/" + id, Present: present}
}

func flagClosed(h *harness, id string) bool {
	closed := false
	h.eng.View(func(s *flow.State) { closed = s.Flags[id] != nil && s.Flags[id].Closed })
	return closed
}

func raiseBranchAsk(t *testing.T, h *harness, id string) string {
	t.Helper()
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))), flow.EvSubmittedBranchMissingSeen)
	h.clock.advance(flow.DefaultBranchCheckGrace)
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))), flow.EvFlagRaised, flow.EvSubmittedBranchMissingRaised)
	marker := h.slice(id).BranchMissing
	if marker == nil || marker.FlagID == "" {
		t.Fatalf("no ask recorded: %+v", marker)
	}
	return marker.FlagID
}

func TestBranchCheckDefaultsOnWithFifteenMinuteGrace(t *testing.T) {
	h, _ := submittedWithoutPR(t, nil)
	var view flow.WorkstreamView
	h.eng.View(func(s *flow.State) { view = s.WorkstreamViews()[0] })
	if !view.BranchCheck.Enabled || view.BranchCheck.GraceDuration() != 15*time.Minute {
		t.Fatalf("built-in branch check = %+v", view.BranchCheck)
	}
	if view.Sources["branch_check.enabled"] != flow.SettingSourceBuiltIn || view.Sources["branch_check.grace"] != flow.SettingSourceBuiltIn {
		t.Fatalf("sources = %v", view.Sources)
	}
}

func TestBranchCheckResolvesLikeOtherInheritedSettings(t *testing.T) {
	grace := "30m"
	h := newHarness(t, func(c *flow.Config) {
		c.WorkstreamDefaults = flow.WorkstreamDefaults{BranchCheck: flow.PartialBranchCheck{Grace: &grace}}
	})
	h.backlog(1)
	settings := func() (flow.BranchCheckSettings, map[string]string) {
		var view flow.WorkstreamView
		h.eng.View(func(s *flow.State) { view = s.WorkstreamViews()[0] })
		return view.BranchCheck, view.Sources
	}
	if got, sources := settings(); !got.Enabled || got.GraceDuration() != 30*time.Minute || sources["branch_check.grace"] != flow.SettingSourceDefaults {
		t.Fatalf("defaults not inherited: %+v %v", got, sources)
	}
	off, short := false, "5m"
	h.ok(h.eng.SetWorkstreamBranchCheck(ctx(), "operator", "", "default", flow.PartialBranchCheck{Enabled: &off, Grace: &short}))
	if got, sources := settings(); got.Enabled || got.GraceDuration() != 5*time.Minute || sources["branch_check.enabled"] != flow.SettingSourceWorkstream {
		t.Fatalf("workstream values not applied: %+v %v", got, sources)
	}
	h.eng = h.reload()
	if got, _ := settings(); got.Enabled || got.GraceDuration() != 5*time.Minute {
		t.Fatalf("workstream values lost on replay: %+v", got)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"branch_check.enabled", "branch_check.grace"}))
	if got, _ := settings(); !got.Enabled || got.GraceDuration() != 30*time.Minute {
		t.Fatalf("inherit did not restore defaults: %+v", got)
	}
	for _, bad := range []string{"0s", "soon", "30s", "200h"} {
		_, err := h.eng.SetWorkstreamBranchCheck(ctx(), "operator", "", "default", flow.PartialBranchCheck{Grace: &bad})
		wantCode(t, err, flow.CodeInvalid)
	}
	_, err := h.eng.SetWorkstreamBranchCheck(ctx(), "operator", "", "default", flow.PartialBranchCheck{})
	wantCode(t, err, flow.CodeInvalid)
}

func TestMissingBranchAsksOwnerOnceAfterGrace(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))), flow.EvSubmittedBranchMissingSeen)
	since := h.clock.Now()
	if marker := h.slice(id).BranchMissing; marker == nil || !marker.Since.Equal(since) || marker.FlagID != "" {
		t.Fatalf("first-seen marker = %+v", marker)
	}
	h.clock.advance(flow.DefaultBranchCheckGrace - time.Second)
	_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
	wantCode(t, err, flow.CodeConflict)
	if asks := openDecideAsks(h, id); len(asks) != 0 {
		t.Fatalf("asked before the grace elapsed: %+v", asks)
	}
	h.clock.advance(time.Second)
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))), flow.EvFlagRaised, flow.EvSubmittedBranchMissingRaised)
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || asks[0].Owner != "pat" {
		t.Fatalf("want one ask to the item owner, got %+v", asks)
	}
	for _, part := range []string{id, "acme/app", "metronome/" + id, "answer this ask"} {
		if !strings.Contains(asks[0].Question, part) {
			t.Fatalf("question lacks %q: %s", part, asks[0].Question)
		}
	}
	for range 3 {
		h.clock.advance(time.Minute)
		_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
		wantCode(t, err, flow.CodeConflict)
	}
	h.eng = h.reload()
	if marker := h.slice(id).BranchMissing; marker == nil || marker.FlagID != asks[0].ID || !marker.Since.Equal(since) {
		t.Fatalf("marker not replayed: %+v", marker)
	}
	_, err = h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.Tick(ctx()))
	if asks := openDecideAsks(h, id); len(asks) != 1 {
		t.Fatalf("restart changed the ask: %+v", asks)
	}
}

func TestMissingBranchRecoveredWithinGraceNeverAsks(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false)))
	h.clock.advance(5 * time.Minute)
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, true))), flow.EvSubmittedBranchMissingCleared)
	if h.slice(id).BranchMissing != nil {
		t.Fatal("marker kept after the branch appeared")
	}
	h.clock.advance(time.Hour)
	_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, true))
	wantCode(t, err, flow.CodeConflict)
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))), flow.EvSubmittedBranchMissingSeen)
	if asks := openDecideAsks(h, id); len(asks) != 0 {
		t.Fatalf("asked after recovery: %+v", asks)
	}
}

func TestBranchAskClosesWhenBranchReappearsAndRearms(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	flagID := raiseBranchAsk(t, h, id)
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, true))), flow.EvFlagResolved, flow.EvSubmittedBranchMissingCleared)
	if !flagClosed(h, flagID) || h.slice(id).BranchMissing != nil {
		t.Fatal("ask not closed when the branch reappeared")
	}
	raiseBranchAsk(t, h, id)
	if asks := openDecideAsks(h, id); len(asks) != 1 {
		t.Fatalf("want one re-armed ask, got %+v", asks)
	}
}

func TestBranchAskClosedWithoutAnswerRearms(t *testing.T) {
	for _, close := range []struct {
		name  string
		event func(flagID string) flow.Event
	}{
		{"closed_without_answer", func(flagID string) flow.Event {
			return flow.Event{ID: "close-" + flagID, Type: flow.EvFlagResolved, Actor: "operator",
				Data: json.RawMessage(`{"flag_id":"` + flagID + `","answer":"closed elsewhere","resolution":"closed_without_answer"}`)}
		}},
		{"timed_out", func(flagID string) flow.Event {
			return flow.Event{ID: "timeout-" + flagID, Type: flow.EvFlagTimedOut, Actor: "metronome",
				Data: json.RawMessage(`{"flag_id":"` + flagID + `"}`)}
		}},
	} {
		t.Run(close.name, func(t *testing.T) {
			h, id := submittedWithoutPR(t, nil)
			flagID := raiseBranchAsk(t, h, id)
			if res := h.ok(h.eng.Tick(ctx())); len(res.Events) != 0 {
				t.Fatalf("tick with the ask open wrote %v", res.Events)
			}
			_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
			wantCode(t, err, flow.CodeConflict)
			ev := close.event(flagID)
			ev.At = h.clock.Now()
			if _, err := h.store.Append(ctx(), []flow.Event{ev}); err != nil {
				t.Fatal(err)
			}
			h.eng = h.reload()
			if !flagClosed(h, flagID) || h.slice(id).Status != flow.SliceSubmitted {
				t.Fatalf("fixture did not close the ask on a submitted slice: %+v", h.slice(id))
			}
			wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvSubmittedBranchMissingCleared)
			if h.slice(id).BranchMissing != nil {
				t.Fatalf("marker kept a closed ask: %+v", h.slice(id).BranchMissing)
			}
			newID := raiseBranchAsk(t, h, id)
			if newID == flagID {
				t.Fatalf("re-armed ask reused %s", flagID)
			}
			if asks := openDecideAsks(h, id); len(asks) != 1 || asks[0].ID != newID {
				t.Fatalf("want one fresh open ask, got %+v", asks)
			}
			_, err = h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
			wantCode(t, err, flow.CodeConflict)
			h.eng = h.reload()
			if marker := h.slice(id).BranchMissing; marker == nil || marker.FlagID != newID {
				t.Fatalf("re-armed marker not replayed: %+v", marker)
			}
			if res := h.ok(h.eng.Tick(ctx())); len(res.Events) != 0 {
				t.Fatalf("tick with the fresh ask open wrote %v", res.Events)
			}
		})
	}
}

func TestBranchAskClosesWhenPRIsFound(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	flagID := raiseBranchAsk(t, h, id)
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-"+id))
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagResolved, flow.EvSubmittedBranchMissingCleared)
	if !flagClosed(h, flagID) || h.slice(id).BranchMissing != nil {
		t.Fatal("ask not closed when a PR was found")
	}
	_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
	wantCode(t, err, flow.CodeConflict)
}

func TestBranchAskClosesWhenSliceDropped(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	flagID := raiseBranchAsk(t, h, id)
	h.ok(h.eng.DropSlice(ctx(), "pat", "", id, "refile"))
	h.ok(h.eng.Tick(ctx()))
	if !flagClosed(h, flagID) || h.slice(id).BranchMissing != nil {
		t.Fatal("ask not closed when the slice was dropped")
	}
}

func TestBranchCheckIgnoresSlicesWithPRAdoptionOrRework(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-"+id))
	_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-"+id, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-"+id, "rev"))
	h.ok(h.eng.PRMerged(ctx(), "github", "", id, "rev"))
	_, err = h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
	wantCode(t, err, flow.CodeConflict)

	h2 := newHarness(t, nil)
	h2.ok(h2.eng.AdoptPR(ctx(), "github", "", adoption()))
	_, err = h2.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead("I1.1", false))
	wantCode(t, err, flow.CodeConflict)
}

func TestBranchCheckOffRaisesNothingAndClearsMarker(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false)))
	off := false
	h.ok(h.eng.SetWorkstreamBranchCheck(ctx(), "operator", "", "default", flow.PartialBranchCheck{Enabled: &off}))
	h.ok(h.eng.Tick(ctx()))
	if h.slice(id).BranchMissing != nil {
		t.Fatal("turning the check off kept the marker")
	}
	h.clock.advance(time.Hour)
	_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
	wantCode(t, err, flow.CodeConflict)
	if asks := openDecideAsks(h, id); len(asks) != 0 {
		t.Fatalf("asked with the check off: %+v", asks)
	}
}

func TestBranchCheckUsesConfiguredGrace(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	grace := "2h"
	h.ok(h.eng.SetWorkstreamBranchCheck(ctx(), "operator", "", "default", flow.PartialBranchCheck{Grace: &grace}))
	h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false)))
	h.clock.advance(time.Hour)
	_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))
	wantCode(t, err, flow.CodeConflict)
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.SubmittedBranchObserved(ctx(), "github", "", branchRead(id, false))), flow.EvFlagRaised, flow.EvSubmittedBranchMissingRaised)
}

func TestBranchReadMustMatchSubmittedBranch(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	for _, req := range []flow.SubmittedBranchRequest{
		{SliceID: id, Repo: "acme/other", Branch: "metronome/" + id},
		{SliceID: id, Repo: "acme/app", Branch: "topic"},
	} {
		_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", req)
		wantCode(t, err, flow.CodeConflict)
	}
	_, err := h.eng.SubmittedBranchObserved(ctx(), "github", "", flow.SubmittedBranchRequest{SliceID: "I9.9"})
	wantCode(t, err, flow.CodeNotFound)
}

func TestAnsweringBranchAskSendsSliceBackKeepingHistory(t *testing.T) {
	h, id := submittedWithoutPR(t, nil)
	before := h.slice(id)
	flagID := raiseBranchAsk(t, h, id)
	runs := 0
	h.eng.View(func(s *flow.State) { runs = len(s.Runs) })
	events := len(h.eng.EventsAfter(0, 1000))
	wantEventTypes(t, h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flagID, "run it again")), flow.EvFlagResolved, flow.EvSubmittedBranchMissingSentBack)
	sl := h.slice(id)
	if sl.Status != flow.SliceStalled || sl.Resume != flow.ResumeAnswered || sl.BranchMissing != nil || sl.Branch != before.Branch || sl.LastRunID != before.LastRunID {
		t.Fatalf("slice not sent back with its history: %+v", sl)
	}
	h.eng.View(func(s *flow.State) {
		if len(s.Runs) != runs {
			t.Fatalf("runs changed: %d -> %d", runs, len(s.Runs))
		}
	})
	if len(h.eng.EventsAfter(0, 1000)) <= events {
		t.Fatal("events were not appended")
	}
	if claim := h.claim("runner"); claim.SliceID != id {
		t.Fatalf("sent-back slice not claimable: %+v", claim)
	}
	h.eng = h.reload()
	if sl := h.slice(id); sl.Status != flow.SliceRunning || sl.BranchMissing != nil {
		t.Fatalf("replayed slice = %+v", sl)
	}
}

func TestAnsweringBranchAskFromSlackSendsSliceBack(t *testing.T) {
	h, id := submittedWithoutPR(t, func(cfg *flow.Config) { cfg.Operators = []string{"operator", "pat"} })
	flagID := raiseBranchAsk(t, h, id)
	var message flow.SlackAskMessage
	for _, view := range h.eng.SlackAsks() {
		if view.FlagID == flagID {
			message = flow.SlackAskMessage{SlackAskSpan: view.SlackAskSpan, Op: flow.SlackAskPost, Action: "answer", Recipient: askPrincipal.User,
				SlackAskCoordinates: flow.SlackAskCoordinates{Team: askPrincipal.Team, Channel: askPrincipal.Channel, TS: askPrincipal.TS}}
		}
	}
	if message.FlagID == "" {
		t.Fatal("branch ask not offered to Slack")
	}
	h.ok(h.eng.RecordSlackAskMessage(ctx(), message))
	wantEventTypes(t, h.ok(h.eng.AnswerSlackAsk(ctx(), message.Person, message.FlagID, message.OwnedSeq, "run it again", askPrincipal)),
		flow.EvFlagResolved, flow.EvSubmittedBranchMissingSentBack)
	if sl := h.slice(id); sl.Status != flow.SliceStalled || sl.Resume != flow.ResumeAnswered || sl.BranchMissing != nil {
		t.Fatalf("Slack answer did not send the slice back: %+v", sl)
	}
	if res := h.ok(h.eng.Tick(ctx())); len(res.Events) != 0 {
		t.Fatalf("tick after the send-back wrote %v", res.Events)
	}
}
