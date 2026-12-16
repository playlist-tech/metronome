package flow_test

import (
	"bytes"
	"encoding/json"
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
	for _, value := range []string{"ask", "bogus"} {
		_, err := h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{PromotionFailures: &value})
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), "review promotion_failures must be off or record") {
			t.Fatal(err)
		}
	}
	check(flow.PromotionFailuresRecord, flow.SettingSourceWorkstream)
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failures"}))
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
	_, err := h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.promotion_failure_ask_after"})
	wantCode(t, err, flow.CodeInvalid)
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
