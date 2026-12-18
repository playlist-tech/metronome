package flow_test

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/flow"
)

func promotionFailureFixture(t *testing.T) (*harness, flow.RecordPromotionFailureRequest) {
	t.Helper()
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	claim := h.claim("example")
	h.ok(h.eng.Submit(ctx(), "example", "", claim.RunID, "metronome/I1.1"))
	h.ok(h.eng.PROpened(ctx(), "github", "", claim.SliceID, "acme/app", 7, "head-a"))
	h.setPromotionFailures(flow.PromotionFailuresRecord)
	return h, flow.RecordPromotionFailureRequest{SliceID: claim.SliceID, Repo: "acme/app", Number: 7, Head: "head-a", Path: flow.PromotionFailureMark, Reason: "Resource not accessible by integration"}
}

func (h *harness) setPromotionFailures(mode string) flow.Result {
	h.t.Helper()
	return h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{PromotionFailures: &mode}))
}

func (h *harness) recordPromotionFailure(req flow.RecordPromotionFailureRequest) flow.Result {
	h.t.Helper()
	req.Gen = h.slice(req.SliceID).PromotionFailureGen
	return h.ok(h.eng.RecordPromotionFailure(ctx(), "github", req.RequestID(), req))
}

func (h *harness) clearPromotionFailure(req flow.RecordPromotionFailureRequest, reason string) flow.Result {
	h.t.Helper()
	clear := flow.ClearPromotionFailureRequest{SliceID: req.SliceID, Repo: req.Repo, Number: req.Number, Head: req.Head, Gen: h.slice(req.SliceID).PromotionFailureGen, Reason: reason}
	return h.ok(h.eng.ClearPromotionFailure(ctx(), "github", clear.RequestID(), clear))
}

func (h *harness) wantPromotionFailureCleared(out flow.Result, sliceID, reason string) {
	h.t.Helper()
	var events []flow.Event
	for _, event := range out.Events {
		if strings.HasPrefix(event.Type, "promotion_failure") {
			events = append(events, event)
		}
	}
	wantEventTypes(h.t, flow.Result{Events: events}, flow.EvPromotionFailureCleared)
	var cleared flow.ClearPromotionFailureRequest
	if err := json.Unmarshal(events[0].Data, &cleared); err != nil || cleared.Reason != reason {
		h.t.Fatalf("cleared %+v, want reason %q (%v)", cleared, reason, err)
	}
	if sl := h.slice(sliceID); sl.PromotionFailure != nil {
		h.t.Fatalf("record kept: %+v", sl.PromotionFailure)
	}
}

func TestPromotionFailureSettings(t *testing.T) {
	h := newHarness(t, nil)
	check := func(want, source string) {
		t.Helper()
		h.eng.View(func(state *flow.State) {
			ws := state.Workstreams["default"]
			if got := ws.ReviewSettings().PromotionFailureMode(); got != want || ws.SourcesForSettings()["review.promotion_failures"] != source {
				t.Fatalf("mode %q from %q, want %q from %q", got, ws.SourcesForSettings()["review.promotion_failures"], want, source)
			}
		})
	}
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
	if data, err := json.Marshal(flow.DefaultReviewSettings()); err != nil || bytes.Contains(data, []byte("promotion_failure")) {
		t.Fatalf("default settings: %s (%v)", data, err)
	}
	h.setPromotionFailures(flow.PromotionFailuresRecord)
	check(flow.PromotionFailuresRecord, flow.SettingSourceWorkstream)
	for _, value := range []string{"bogus"} {
		_, err := h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{PromotionFailures: &value})
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), "review promotion_failures must be off, record or ask") {
			t.Fatal(err)
		}
	}
	check(flow.PromotionFailuresRecord, flow.SettingSourceWorkstream)
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failures"}))
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failure_ask_after"}))
}

func TestPromotionFailureRecordIdempotent(t *testing.T) {
	h, req := promotionFailureFixture(t)
	id := req.SliceID
	start := h.clock.Now()
	first := req
	wantEventTypes(t, h.ok(h.eng.RecordPromotionFailure(ctx(), "github", first.RequestID(), first)), flow.EvPromotionFailureRecorded)
	events := len(h.eng.EventsAfter(0, 0))
	if out := h.ok(h.eng.RecordPromotionFailure(ctx(), "github", first.RequestID(), first)); !out.Duplicate || len(h.eng.EventsAfter(0, 0)) != events {
		t.Fatalf("retry was not a duplicate: %+v", out)
	}
	_, err := h.eng.RecordPromotionFailure(ctx(), "github", "", first)
	wantCode(t, err, flow.CodeConflict)
	wantEventTypes(t, h.recordPromotionFailure(req))
	for _, bad := range []string{"", "   ", strings.Repeat("x", flow.PromotionFailureReasonLimit+1)} {
		invalid := req
		invalid.Reason, invalid.Gen = bad, h.slice(id).PromotionFailureGen
		_, err := h.eng.RecordPromotionFailure(ctx(), "github", "", invalid)
		wantCode(t, err, flow.CodeInvalid)
	}
	path := req
	path.Path, path.Gen = "other", h.slice(id).PromotionFailureGen
	_, err = h.eng.RecordPromotionFailure(ctx(), "github", "", path)
	wantCode(t, err, flow.CodeInvalid)

	h.clock.advance(time.Minute)
	secret := req
	secret.Reason = "token ghp_abcdefghijklmnopqrstuvwxyz0123\n\trejected"
	wantEventTypes(t, h.recordPromotionFailure(secret), flow.EvPromotionFailureRecorded)
	if f := h.slice(id).PromotionFailure; f.Reason != "token [redacted] rejected" || !f.Since.Equal(start) {
		t.Fatalf("record %+v", f)
	}
	h.clock.advance(time.Minute)
	wantEventTypes(t, h.recordPromotionFailure(req), flow.EvPromotionFailureRecorded)
	if f := h.slice(id).PromotionFailure; f.Reason != req.Reason || !f.Since.Equal(start) || h.slice(id).PromotionFailureGen != 3 {
		t.Fatalf("A->B->A record %+v, gen %d", f, h.slice(id).PromotionFailureGen)
	}

	_, err = h.eng.ClearPromotionFailure(ctx(), "github", "", flow.ClearPromotionFailureRequest{SliceID: id, Repo: req.Repo, Number: req.Number, Head: req.Head, Gen: 3, Reason: "because"})
	wantCode(t, err, flow.CodeInvalid)
	_, err = h.eng.ClearPromotionFailure(ctx(), "github", "", flow.ClearPromotionFailureRequest{SliceID: id, Repo: req.Repo, Number: req.Number, Head: req.Head, Gen: 2, Reason: flow.PromotionFailurePromoted})
	wantCode(t, err, flow.CodeConflict)

	marshalSlice := func() []byte {
		t.Helper()
		data, err := json.Marshal(h.slice(id))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	live := marshalSlice()
	h.eng = h.reload()
	if replayed := marshalSlice(); !bytes.Equal(live, replayed) || !bytes.Contains(live, []byte(`"promotion_failure_gen":3`)) {
		t.Fatalf("live: %s\nreplay: %s", live, replayed)
	}

	h.wantPromotionFailureCleared(h.setPromotionFailures(flow.PromotionFailuresOff), id, flow.PromotionFailureReportingOff)
	_, err = h.eng.RecordPromotionFailure(ctx(), "github", "", flow.RecordPromotionFailureRequest{SliceID: id, Repo: req.Repo, Number: req.Number, Head: req.Head, Gen: 4, Path: req.Path, Reason: req.Reason})
	wantCode(t, err, flow.CodeConflict)
	h.setPromotionFailures(flow.PromotionFailuresRecord)
	wantEventTypes(t, h.recordPromotionFailure(req), flow.EvPromotionFailureRecorded)
	h.wantPromotionFailureCleared(h.clearPromotionFailure(req, flow.PromotionFailureNotEligible), id, flow.PromotionFailureNotEligible)
	wantEventTypes(t, h.recordPromotionFailure(req), flow.EvPromotionFailureRecorded)
	h.wantPromotionFailureCleared(h.clearPromotionFailure(req, flow.PromotionFailureNotEligible), id, flow.PromotionFailureNotEligible)
	wantEventTypes(t, h.clearPromotionFailure(req, flow.PromotionFailureNotEligible))
	if gen := h.slice(id).PromotionFailureGen; gen != 8 {
		t.Fatalf("gen %d", gen)
	}
}

func TestPromotionFailureReasonRedactsAndCaps(t *testing.T) {
	if reason := flow.PromotionFailureReason(strings.Repeat("x", flow.PromotionFailureReasonLimit-1) + " tail"); reason != strings.Repeat("x", flow.PromotionFailureReasonLimit-1) {
		t.Fatalf("cut reason %q", reason)
	}
	reason := flow.PromotionFailureReason("denied ghp_abcdefghijklmnopqrstuvwxyz0123\n\n  " + strings.Repeat("é", 400))
	if !strings.HasPrefix(reason, "denied [redacted] é") || utf8.RuneCountInString(reason) != flow.PromotionFailureReasonLimit {
		t.Fatal(reason)
	}
}

func TestPromotionFailureClearsInEngine(t *testing.T) {
	for _, scenario := range []struct {
		name, reason string
		end          func(*harness, string) flow.Result
	}{
		{"setting turned off via set", flow.PromotionFailureReportingOff, func(h *harness, _ string) flow.Result {
			return h.setPromotionFailures(flow.PromotionFailuresOff)
		}},
		{"setting turned off via inherit", flow.PromotionFailureReportingOff, func(h *harness, _ string) flow.Result {
			return h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failures"}))
		}},
		{"slice left pr_open via the tick", flow.PromotionFailureLeftPROpen, func(h *harness, id string) flow.Result {
			h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "head-a", true))
			h.ok(h.eng.ReadyForReview(ctx(), "operator", "", id))
			return h.ok(h.eng.Tick(ctx()))
		}},
		{"new head via the tick", flow.PromotionFailureNewHead, func(h *harness, id string) flow.Result {
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 7, "head-b"))
			return h.ok(h.eng.Tick(ctx()))
		}},
		{"new PR via the tick", flow.PromotionFailurePRMissing, func(h *harness, id string) flow.Result {
			h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 8, "head-a"))
			return h.ok(h.eng.Tick(ctx()))
		}},
		{"setting turned off found by the tick", flow.PromotionFailureReportingOff, func(h *harness, id string) flow.Result {
			var set flow.Event
			for _, event := range h.eng.EventsAfter(0, 0) {
				if event.Type == flow.EvWorkstreamReviewSet {
					set = event
				}
			}
			data := bytes.Replace(set.Data, []byte(`"promotion_failures":"record"`), []byte(`"promotion_failures":"off"`), 1)
			if _, err := h.store.Append(ctx(), []flow.Event{{ID: "external-off", Type: flow.EvWorkstreamReviewSet, At: h.clock.Now(), Actor: "operator", Data: data}}); err != nil {
				h.t.Fatal(err)
			}
			h.eng = h.reload()
			if h.slice(id).PromotionFailure == nil {
				h.t.Fatal("record lost on replay")
			}
			return h.ok(h.eng.Tick(ctx()))
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			h, req := promotionFailureFixture(t)
			h.recordPromotionFailure(req)
			h.wantPromotionFailureCleared(scenario.end(h, req.SliceID), req.SliceID, scenario.reason)
			for _, event := range h.ok(h.eng.Tick(ctx())).Events {
				if strings.HasPrefix(event.Type, "promotion_failure") {
					t.Fatalf("second tick: %+v", event)
				}
			}
		})
	}
}

func TestPromotionFailureTickKeepsMatchingRecord(t *testing.T) {
	h, req := promotionFailureFixture(t)
	h.recordPromotionFailure(req)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", req.SliceID, "head-a", true))
	for _, event := range h.ok(h.eng.Tick(ctx())).Events {
		if strings.HasPrefix(event.Type, "promotion_failure") {
			t.Fatal(event)
		}
	}
	if sl := h.slice(req.SliceID); sl.PromotionFailure == nil || sl.Status != flow.SlicePROpen {
		t.Fatalf("%+v", sl)
	}
	h.eng.View(func(state *flow.State) {
		state.SliceView(req.SliceID).PromotionFailure.Reason = "changed through a view"
	})
	if f := h.slice(req.SliceID).PromotionFailure; f.Reason != req.Reason {
		t.Fatalf("view shares the live record: %+v", f)
	}
}

func TestPromotionFailureViewSurvivesRepoRename(t *testing.T) {
	h, req := promotionFailureFixture(t)
	h.recordPromotionFailure(req)
	var view flow.Slice
	h.eng.View(func(s *flow.State) { view = s.SliceView(req.SliceID) })
	served := *view.PromotionFailure
	h.ok(h.eng.RenameRepo(ctx(), "operator", "", "acme/app", "Acme/NewApp"))
	if live := h.slice(req.SliceID).PromotionFailure; live == nil || live.Repo != "Acme/NewApp" {
		t.Fatalf("live record %+v", live)
	}
	if *view.PromotionFailure != served || view.PromotionFailure.Repo != "acme/app" {
		t.Fatalf("served view changed: %+v, want %+v", *view.PromotionFailure, served)
	}
}

func promotionAskFixture(t *testing.T) (*harness, flow.RecordPromotionFailureRequest) {
	t.Helper()
	h, req := promotionFailureFixture(t)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", req.SliceID, "head-a", true))
	h.setPromotionFailures(flow.PromotionFailuresAsk)
	h.recordPromotionFailure(req)
	return h, req
}

func (h *harness) promotionAsks(sliceID string) []flow.Flag {
	h.t.Helper()
	var asks []flow.Flag
	h.eng.View(func(state *flow.State) {
		for _, f := range state.Flags {
			if f.Ask == flow.AskPromotion && f.Subject == (flow.Subject{Kind: flow.SubjectSlice, ID: sliceID}) {
				asks = append(asks, *f)
			}
		}
	})
	return asks
}

func (h *harness) raisePromotionAsk(sliceID string) flow.Flag {
	h.t.Helper()
	h.clock.advance(flow.PromotionFailureAskAfterDefault)
	h.ok(h.eng.Tick(ctx()))
	asks := h.promotionAsks(sliceID)
	if len(asks) != 1 || asks[0].Closed {
		h.t.Fatalf("promotion asks %+v", asks)
	}
	return asks[0]
}

func wantPromotionAskClosed(t *testing.T, out flow.Result, flagID string) {
	t.Helper()
	for _, event := range out.Events {
		var resolved struct {
			FlagID     string `json:"flag_id"`
			Resolution string `json:"resolution"`
		}
		if event.Type == flow.EvFlagResolved && json.Unmarshal(event.Data, &resolved) == nil && resolved.FlagID == flagID {
			if resolved.Resolution != "closed_without_answer" {
				t.Fatalf("flag %s resolved %q", flagID, resolved.Resolution)
			}
			return
		}
	}
	t.Fatalf("flag %s not closed in %+v", flagID, out.Events)
}

func TestPromotionFailureAskMode(t *testing.T) {
	h := newHarness(t, nil)
	check := func(want, source string) {
		t.Helper()
		h.eng.View(func(state *flow.State) {
			ws := state.Workstreams["default"]
			if got := ws.ReviewSettings().PromotionFailureMode(); got != want || ws.SourcesForSettings()["review.promotion_failures"] != source {
				t.Fatalf("mode %q from %q, want %q from %q", got, ws.SourcesForSettings()["review.promotion_failures"], want, source)
			}
		})
	}
	h.setPromotionFailures(flow.PromotionFailuresAsk)
	check(flow.PromotionFailuresAsk, flow.SettingSourceWorkstream)
	bogus := "bogus"
	_, err := h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{PromotionFailures: &bogus})
	wantCode(t, err, flow.CodeInvalid)
	if !strings.Contains(err.Error(), "must be off, record or ask") {
		t.Fatal(err)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failures"}))
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
}

func TestPromotionFailureAskAfterSettings(t *testing.T) {
	h := newHarness(t, nil)
	check := func(want time.Duration, source string) {
		t.Helper()
		h.eng.View(func(state *flow.State) {
			ws := state.Workstreams["default"]
			if got := ws.ReviewSettings().PromotionFailureAskAfter(); got != want || ws.SourcesForSettings()["review.promotion_failure_ask_after"] != source {
				t.Fatalf("ask after %v from %q, want %v from %q", got, ws.SourcesForSettings()["review.promotion_failure_ask_after"], want, source)
			}
		})
	}
	check(15*time.Minute, flow.SettingSourceBuiltIn)
	for _, seconds := range []int{60, 604800} {
		h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{PromotionFailureAskAfterSeconds: &seconds}))
		check(time.Duration(seconds)*time.Second, flow.SettingSourceWorkstream)
	}
	for _, seconds := range []int{59, 0, 604801, 18446744134, math.MaxInt64} {
		events := len(h.eng.EventsAfter(0, 0))
		_, err := h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{PromotionFailureAskAfterSeconds: &seconds})
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), "promotion_failure_ask_after") || !strings.Contains(err.Error(), "review promotion_failure_ask_after must be between one minute and seven days") {
			t.Fatal(err)
		}
		if len(h.eng.EventsAfter(0, 0)) != events {
			t.Fatalf("refused value %d emitted an event", seconds)
		}
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failure_ask_after"}))
	check(15*time.Minute, flow.SettingSourceBuiltIn)
}

func TestPromotionFailureAsk(t *testing.T) {
	t.Run("raised once after ask_after", func(t *testing.T) {
		h, req := promotionAskFixture(t)
		id := req.SliceID
		h.clock.advance(15*time.Minute - time.Second)
		h.ok(h.eng.Tick(ctx()))
		if asks := h.promotionAsks(id); len(asks) != 0 {
			t.Fatalf("raised early: %+v", asks)
		}
		h.clock.advance(time.Second)
		h.ok(h.eng.Tick(ctx()))
		asks := h.promotionAsks(id)
		if len(asks) != 1 {
			t.Fatalf("asks %+v", asks)
		}
		ask := asks[0]
		if ask.Owner != "pat" || !ask.TimeoutAt.IsZero() || ask.Closed {
			t.Fatalf("ask %+v", ask)
		}
		for _, want := range []string{"acme/app#7", req.Reason, "access", "ready"} {
			if !strings.Contains(ask.Question, want) {
				t.Fatalf("question %q lacks %q", ask.Question, want)
			}
		}
		if sl := h.slice(id); sl.PromotionFailure.AskID != ask.ID || sl.Status != flow.SlicePROpen {
			t.Fatalf("slice %+v", sl)
		}
		h.eng.View(func(state *flow.State) {
			if view := state.FlagView(state.Flags[ask.ID]); view.Answerer != flow.AnswererNone {
				t.Fatalf("served answerer %q, want none", view.Answerer)
			}
		})
		h.clock.advance(time.Hour)
		h.ok(h.eng.Tick(ctx()))
		changed := req
		changed.Reason = "Bad gateway"
		h.recordPromotionFailure(changed)
		h.ok(h.eng.Tick(ctx()))
		if asks := h.promotionAsks(id); len(asks) != 1 || h.slice(id).PromotionFailure.AskID != ask.ID || h.slice(id).PromotionFailure.Reason != "Bad gateway" {
			t.Fatalf("asks %+v, record %+v", asks, h.slice(id).PromotionFailure)
		}

		_, err := h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "done")
		wantCode(t, err, flow.CodeConflict)
		if !strings.Contains(err.Error(), flow.PromotionAskRefusal) {
			t.Fatal(err)
		}
		_, err = h.eng.ProposeAction(proposalAuth("bot"), "bot", "", answerRequest(ask.ID))
		wantCode(t, err, flow.CodeConflict)
		if !strings.Contains(err.Error(), "cannot take an answer proposal") {
			t.Fatal(err)
		}

		var span flow.SlackAskSpan
		for _, view := range h.eng.SlackAsks() {
			if view.FlagID == ask.ID {
				if view.Op != flow.SlackAskPost || view.Person != "pat" || view.Question != ask.Question || view.Action != "" || view.SliceID != id {
					t.Fatalf("slack view %+v", view)
				}
				span = view.SlackAskSpan
			}
		}
		if span.FlagID == "" {
			t.Fatal("ask not offered to Slack")
		}
		h.ok(h.eng.RecordSlackAskMessage(ctx(), flow.SlackAskMessage{SlackAskSpan: span, Op: flow.SlackAskPost, SlackAskCoordinates: flow.SlackAskCoordinates{Team: "T1", Channel: "D1", TS: "1.1"}}))

		live, err := json.Marshal(h.slice(id).PromotionFailure)
		if err != nil {
			t.Fatal(err)
		}
		liveAsks := h.promotionAsks(id)
		h.eng = h.reload()
		replayed, err := json.Marshal(h.slice(id).PromotionFailure)
		if err != nil || !bytes.Equal(live, replayed) || !bytes.Contains(live, []byte(`"ask_id":"`+ask.ID+`"`)) {
			t.Fatalf("live %s\nreplay %s (%v)", live, replayed, err)
		}
		if replayedAsks := h.promotionAsks(id); len(replayedAsks) != 1 || replayedAsks[0].ID != liveAsks[0].ID || replayedAsks[0].Question != liveAsks[0].Question || replayedAsks[0].Closed {
			t.Fatalf("replayed asks %+v", replayedAsks)
		}

		wantPromotionAskClosed(t, h.clearPromotionFailure(changed, flow.PromotionFailurePromoted), ask.ID)
		var closed bool
		for _, view := range h.eng.SlackAsks() {
			if view.FlagID == ask.ID && view.Op == flow.SlackAskClose && view.Resolution == "Closed without answer" {
				closed = true
			}
		}
		if !closed {
			t.Fatalf("slack views %+v", h.eng.SlackAsks())
		}
	})
	t.Run("not while recorded checks are red", func(t *testing.T) {
		h, req := promotionFailureFixture(t)
		h.setPromotionFailures(flow.PromotionFailuresAsk)
		h.recordPromotionFailure(req)
		h.clock.advance(time.Hour)
		h.ok(h.eng.Tick(ctx()))
		if asks := h.promotionAsks(req.SliceID); len(asks) != 0 {
			t.Fatalf("asks %+v", asks)
		}
	})
	t.Run("one minute ask_after", func(t *testing.T) {
		h, req := promotionAskFixture(t)
		minute := 60
		h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{PromotionFailureAskAfterSeconds: &minute}))
		h.clock.advance(59 * time.Second)
		h.ok(h.eng.Tick(ctx()))
		if asks := h.promotionAsks(req.SliceID); len(asks) != 0 {
			t.Fatalf("asks %+v", asks)
		}
		h.clock.advance(time.Second)
		h.ok(h.eng.Tick(ctx()))
		if asks := h.promotionAsks(req.SliceID); len(asks) != 1 {
			t.Fatalf("asks %+v", asks)
		}
	})
}

func TestPromotionFailureNoAskUnlessAskMode(t *testing.T) {
	t.Run("record", func(t *testing.T) {
		h, req := promotionFailureFixture(t)
		h.ok(h.eng.ChecksCompleted(ctx(), "github", "", req.SliceID, "head-a", true))
		h.recordPromotionFailure(req)
		for range 3 {
			h.clock.advance(time.Hour)
			h.ok(h.eng.Tick(ctx()))
		}
		if asks := h.promotionAsks(req.SliceID); len(asks) != 0 || h.slice(req.SliceID).PromotionFailure == nil {
			t.Fatalf("asks %+v", asks)
		}
	})
	t.Run("off with no record", func(t *testing.T) {
		h, req := promotionFailureFixture(t)
		h.ok(h.eng.ChecksCompleted(ctx(), "github", "", req.SliceID, "head-a", true))
		h.setPromotionFailures(flow.PromotionFailuresOff)
		for range 3 {
			h.clock.advance(time.Hour)
			h.ok(h.eng.Tick(ctx()))
		}
		if asks := h.promotionAsks(req.SliceID); len(asks) != 0 {
			t.Fatalf("asks %+v", asks)
		}
	})
	t.Run("ask to record closes the ask and keeps the record", func(t *testing.T) {
		h, req := promotionAskFixture(t)
		ask := h.raisePromotionAsk(req.SliceID)
		h.setPromotionFailures(flow.PromotionFailuresRecord)
		wantPromotionAskClosed(t, h.ok(h.eng.Tick(ctx())), ask.ID)
		if f := h.slice(req.SliceID).PromotionFailure; f == nil || f.Reason != req.Reason {
			t.Fatalf("record %+v", f)
		}
		h.setPromotionFailures(flow.PromotionFailuresAsk)
		h.clock.advance(time.Hour)
		h.ok(h.eng.Tick(ctx()))
		if asks := h.promotionAsks(req.SliceID); len(asks) != 1 || !asks[0].Closed {
			t.Fatalf("asks %+v", asks)
		}
	})
}

func TestPromotionFailureAskClosesOnClear(t *testing.T) {
	type scenario struct {
		name, reason string
		end          func(*harness, flow.RecordPromotionFailureRequest) flow.Result
	}
	var scenarios []scenario
	for _, reason := range []string{
		flow.PromotionFailurePromoted, flow.PromotionFailureNotDraft, flow.PromotionFailureBackToDraft, flow.PromotionFailureNotEligible,
		flow.PromotionFailurePRClosed, flow.PromotionFailurePRMerged, flow.PromotionFailurePRMissing, flow.PromotionFailureNewHead,
		flow.PromotionFailureLeftPROpen, flow.PromotionFailureReportingOff,
	} {
		scenarios = append(scenarios, scenario{"clear " + reason, reason, func(h *harness, req flow.RecordPromotionFailureRequest) flow.Result {
			return h.clearPromotionFailure(req, reason)
		}})
	}
	scenarios = append(scenarios,
		scenario{"tick slice left pr_open", flow.PromotionFailureLeftPROpen, func(h *harness, req flow.RecordPromotionFailureRequest) flow.Result {
			h.ok(h.eng.ReadyForReview(ctx(), "operator", "", req.SliceID))
			return h.ok(h.eng.Tick(ctx()))
		}},
		scenario{"tick PR missing", flow.PromotionFailurePRMissing, func(h *harness, req flow.RecordPromotionFailureRequest) flow.Result {
			h.ok(h.eng.PROpened(ctx(), "github", "", req.SliceID, "acme/app", 8, "head-a"))
			return h.ok(h.eng.Tick(ctx()))
		}},
		scenario{"tick new head", flow.PromotionFailureNewHead, func(h *harness, req flow.RecordPromotionFailureRequest) flow.Result {
			h.ok(h.eng.PROpened(ctx(), "github", "", req.SliceID, "acme/app", 7, "head-b"))
			return h.ok(h.eng.Tick(ctx()))
		}},
		scenario{"setting off via set", flow.PromotionFailureReportingOff, func(h *harness, _ flow.RecordPromotionFailureRequest) flow.Result {
			return h.setPromotionFailures(flow.PromotionFailuresOff)
		}},
		scenario{"setting off via inherit", flow.PromotionFailureReportingOff, func(h *harness, _ flow.RecordPromotionFailureRequest) flow.Result {
			return h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failures"}))
		}},
	)
	for _, test := range scenarios {
		t.Run(test.name, func(t *testing.T) {
			h, req := promotionAskFixture(t)
			ask := h.raisePromotionAsk(req.SliceID)
			out := test.end(h, req)
			h.wantPromotionFailureCleared(out, req.SliceID, test.reason)
			wantPromotionAskClosed(t, out, ask.ID)
			if asks := h.promotionAsks(req.SliceID); len(asks) != 1 || !asks[0].Closed {
				t.Fatalf("asks %+v", asks)
			}
		})
	}
}

func TestPromotionFailureRecordModeBytesUnchanged(t *testing.T) {
	promotionEvents := func(h *harness, after int64) []string {
		var data []string
		for _, event := range h.eng.EventsAfter(after, 0) {
			if strings.HasPrefix(event.Type, "promotion_failure") {
				data = append(data, event.Type+" "+string(event.Data))
			}
		}
		return data
	}
	t.Run("record", func(t *testing.T) {
		h, req := promotionFailureFixture(t)
		h.ok(h.eng.ChecksCompleted(ctx(), "github", "", req.SliceID, "head-a", true))
		since := h.clock.Now().Format(time.RFC3339Nano)
		start := int64(len(h.eng.EventsAfter(0, 0)))
		h.recordPromotionFailure(req)
		for range 3 {
			h.clock.advance(time.Hour)
			h.ok(h.eng.Tick(ctx()))
		}
		live, err := json.Marshal(h.slice(req.SliceID))
		if err != nil || bytes.Contains(live, []byte("ask_id")) {
			t.Fatalf("slice %s (%v)", live, err)
		}
		h.eng = h.reload()
		if replayed, err := json.Marshal(h.slice(req.SliceID)); err != nil || !bytes.Equal(live, replayed) {
			t.Fatalf("live %s\nreplay %s (%v)", live, replayed, err)
		}
		h.clearPromotionFailure(req, flow.PromotionFailurePromoted)
		want := []string{
			`promotion_failure_recorded {"slice_id":"I1.1","repo":"acme/app","number":7,"head":"head-a","path":"mark","reason":"Resource not accessible by integration","since":"` + since + `"}`,
			`promotion_failure_cleared {"slice_id":"I1.1","repo":"acme/app","number":7,"head":"head-a","gen":1,"reason":"promoted"}`,
		}
		if got := promotionEvents(h, 0); !slices.Equal(got, want) {
			t.Fatalf("events\n%v\nwant\n%v", got, want)
		}
		for _, event := range h.eng.EventsAfter(start, 0) {
			if event.Type == flow.EvFlagRaised || event.Type == flow.EvFlagResolved {
				t.Fatalf("flag event %s", event.Type)
			}
		}
	})
	t.Run("record after ask with a reason change", func(t *testing.T) {
		h, req := promotionAskFixture(t)
		h.raisePromotionAsk(req.SliceID)
		h.setPromotionFailures(flow.PromotionFailuresRecord)
		h.ok(h.eng.Tick(ctx()))
		after := int64(len(h.eng.EventsAfter(0, 0)))
		since := h.slice(req.SliceID).PromotionFailure.Since.Format(time.RFC3339Nano)
		changed := req
		changed.Reason = "Bad gateway"
		h.recordPromotionFailure(changed)
		want := []string{`promotion_failure_recorded {"slice_id":"I1.1","repo":"acme/app","number":7,"head":"head-a","path":"mark","reason":"Bad gateway","since":"` + since + `"}`}
		if got := promotionEvents(h, after); !slices.Equal(got, want) {
			t.Fatalf("events\n%v\nwant\n%v", got, want)
		}
		if f := h.slice(req.SliceID).PromotionFailure; f.AskID != "" {
			t.Fatalf("record %+v", f)
		}
	})
}
