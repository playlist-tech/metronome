package github_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
	"github.com/jystringfellow/metronome/internal/store"
)

type fakePromoter struct {
	snap            *github.Snapshot
	converted       bool
	keepDraft       bool
	historyErr      error
	markErr         error
	histories, mark int
}

func (f *fakePromoter) DraftHistory(_ context.Context, repo string, number int) (bool, error) {
	f.histories++
	return f.converted, f.historyErr
}

func (f *fakePromoter) MarkReadyForReview(_ context.Context, repo string, number int) error {
	f.mark++
	if f.markErr != nil {
		return f.markErr
	}
	if !f.keepDraft {
		f.snap.Draft = false
	}
	return nil
}

func greenDraft() *github.Snapshot {
	return &github.Snapshot{Repo: "acme/app", Number: 7, HeadSHA: "aaa", Draft: true, State: github.PROpen, HeadChecks: github.ChecksSuccess}
}

func promoteDraftPoller(t *testing.T, policy string, snap *github.Snapshot, drafts github.DraftPromoter) (*flow.Engine, func() github.PollResult) {
	t.Helper()
	eng, err := flow.NewEngine(context.Background(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	submittedSlice(t, eng)
	r, err := eng.SetReviewSettings(context.Background(), "operator", "", "default", flow.PartialReviewSettings{PromoteDrafts: &policy})
	must(t, r, err)
	p := github.Poller{
		Client: &api.Client{BaseURL: "http://metronome.test", Actor: "github", HTTP: &http.Client{Transport: handlerTransport{api.Handler(eng)}}},
		Source: fakeGitHub{"acme/app metronome/I1.1": snap}, Reviews: settledReviews(snap),
		Drafts: drafts, DraftPromotions: &github.DraftPromotionTracker{},
	}
	return eng, func() github.PollResult {
		t.Helper()
		res, err := p.Once(context.Background())
		if err != nil || len(res.Errors) > 0 {
			t.Fatalf("poll error: %v, errors: %v", err, res.Errors)
		}
		return res
	}
}

func TestPromoteDraftOnGreenAtRecordedHead(t *testing.T) {
	snap := greenDraft()
	promoter := &fakePromoter{snap: snap}
	eng, poll := promoteDraftPoller(t, flow.PromoteDraftsChecksGreen, snap, promoter)
	res := poll()
	wantRecorded(t, res, "pr-opened", "checks")
	if promoter.histories != 1 || promoter.mark != 1 {
		t.Fatalf("history %d, mark %d", promoter.histories, promoter.mark)
	}
	if sl := slice(t, eng); sl.Status != flow.SlicePROpen || !sl.PR.ChecksGreen {
		t.Fatalf("after promotion: %+v", sl)
	}
	res = poll()
	wantRecorded(t, res, "ready-for-review")
	if sl := slice(t, eng); sl.Status != flow.SliceInReview {
		t.Fatalf("after the non-draft poll: %+v", sl)
	}
	var readyEvents int
	for _, event := range eng.EventsAfter(0, 0) {
		if event.Type == flow.EvPRReadyForReview {
			readyEvents++
		}
	}
	if readyEvents != 1 || promoter.mark != 1 {
		t.Fatalf("ready events %d, mark %d", readyEvents, promoter.mark)
	}
}

func TestPromoteDraftWaitsForGreenChecks(t *testing.T) {
	for _, checks := range []github.Checks{github.ChecksFailure, github.ChecksPending, github.ChecksNone, ""} {
		t.Run(string(checks), func(t *testing.T) {
			snap := greenDraft()
			snap.HeadChecks = checks
			promoter := &fakePromoter{snap: snap}
			eng, poll := promoteDraftPoller(t, flow.PromoteDraftsChecksGreen, snap, promoter)
			poll()
			poll()
			if promoter.histories != 0 || promoter.mark != 0 {
				t.Fatalf("history %d, mark %d", promoter.histories, promoter.mark)
			}
			if sl := slice(t, eng); sl.PR != nil && sl.PR.ChecksGreen {
				t.Fatalf("recorded green: %+v", sl.PR)
			}
		})
	}
}

func TestPromoteDraftNeverAfterConvertToDraft(t *testing.T) {
	snap := greenDraft()
	promoter := &fakePromoter{snap: snap, converted: true}
	eng, poll := promoteDraftPoller(t, flow.PromoteDraftsChecksGreen, snap, promoter)
	poll()
	poll()
	if promoter.histories != 1 || promoter.mark != 0 {
		t.Fatalf("history %d, mark %d", promoter.histories, promoter.mark)
	}
	snap.HeadSHA = "bbb"
	poll()
	poll()
	if promoter.histories != 2 || promoter.mark != 0 || !snap.Draft {
		t.Fatalf("promoted a PR moved back to draft: history %d, mark %d", promoter.histories, promoter.mark)
	}
	if sl := slice(t, eng); sl.Status != flow.SlicePROpen {
		t.Fatalf("slice moved: %+v", sl)
	}
}

func TestPromoteDraftHistoryErrorHoldsWithNote(t *testing.T) {
	snap := greenDraft()
	promoter := &fakePromoter{snap: snap, historyErr: errors.New("timeline truncated")}
	_, poll := promoteDraftPoller(t, flow.PromoteDraftsChecksGreen, snap, promoter)
	res := poll()
	if promoter.mark != 0 || !strings.Contains(strings.Join(res.Notes, "\n"), "I1.1: draft promotion held: timeline unavailable: timeline truncated") {
		t.Fatalf("mark %d, notes %v", promoter.mark, res.Notes)
	}
}

func TestPromoteDraftOffMatchesNoPromoter(t *testing.T) {
	run := func(drafts github.DraftPromoter) [][]string {
		snap := greenDraft()
		_, poll := promoteDraftPoller(t, flow.PromoteDraftsOff, snap, drafts)
		var rounds [][]string
		for range 3 {
			var events []string
			for _, action := range poll().Recorded {
				events = append(events, action.Event)
			}
			rounds = append(rounds, events)
		}
		return rounds
	}
	promoter := &fakePromoter{snap: greenDraft()}
	off := run(promoter)
	if promoter.histories != 0 || promoter.mark != 0 {
		t.Fatalf("history %d, mark %d", promoter.histories, promoter.mark)
	}
	if without := run(nil); !reflect.DeepEqual(off, without) {
		t.Fatalf("off recorded %v, no promoter recorded %v", off, without)
	}
}

func TestPromoteDraftFailureIsANoteAndRetriedNextRound(t *testing.T) {
	snap := greenDraft()
	promoter := &fakePromoter{snap: snap, markErr: errors.New("Resource not accessible by integration")}
	eng, poll := promoteDraftPoller(t, flow.PromoteDraftsChecksGreen, snap, promoter)
	res := poll()
	if promoter.mark != 1 || !strings.Contains(strings.Join(res.Notes, "\n"), "I1.1: draft promotion failed: Resource not accessible by integration") {
		t.Fatalf("mark %d, notes %v", promoter.mark, res.Notes)
	}
	poll()
	if promoter.mark != 2 {
		t.Fatalf("a failed key was not retried on the next round: mark %d", promoter.mark)
	}
	promoter.markErr = nil
	promoter.keepDraft = true
	poll()
	poll()
	poll()
	if promoter.mark != 3 {
		t.Fatalf("a key that succeeded was called again: mark %d", promoter.mark)
	}
	if sl := slice(t, eng); sl.Status != flow.SlicePROpen {
		t.Fatalf("slice moved without GitHub reporting the PR ready: %+v", sl)
	}
}

func TestPromoteDraftGHGraphQL(t *testing.T) {
	var calls []string
	responses := []string{
		`{"data":{"repository":{"pullRequest":{"timelineItems":{"totalCount":0}}}}}`,
		`{"data":{"repository":{"pullRequest":{"timelineItems":{"totalCount":2}}}}}`,
		`{"data":{"repository":{"pullRequest":{"id":"PR_node"}}}}`,
		`{"data":{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":false}}}}`,
		`{"data":{"repository":{"pullRequest":{"id":"PR_node"}}}}`,
		`{"data":{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":true}}}}`,
		`{"data":{"repository":{"pullRequest":null}}}`,
	}
	gh := github.GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		response := responses[0]
		responses = responses[1:]
		return []byte(response), nil
	}}
	ctx := context.Background()
	if converted, err := gh.DraftHistory(ctx, "acme/app", 7); err != nil || converted {
		t.Fatal(converted, err)
	}
	if converted, err := gh.DraftHistory(ctx, "acme/app", 7); err != nil || !converted {
		t.Fatal(converted, err)
	}
	if err := gh.MarkReadyForReview(ctx, "acme/app", 7); err != nil {
		t.Fatal(err)
	}
	if err := gh.MarkReadyForReview(ctx, "acme/app", 7); err == nil {
		t.Fatal("accepted a mutation that left the PR a draft")
	}
	if _, err := gh.DraftHistory(ctx, "acme/app", 7); err == nil {
		t.Fatal("accepted a missing timeline")
	}
	if !strings.Contains(calls[0], "timelineItems(itemTypes:[CONVERT_TO_DRAFT_EVENT]){totalCount}") || !strings.Contains(calls[0], "owner=acme") || !strings.Contains(calls[0], "name=app") || !strings.Contains(calls[0], "number=7") {
		t.Fatal(calls[0])
	}
	if !strings.Contains(calls[3], "markPullRequestReadyForReview(input:{pullRequestId:$id})") || !strings.Contains(calls[3], "id=PR_node") {
		t.Fatal(calls[3])
	}
}

type pathRecorder struct {
	handlerTransport
	paths []string
}

func (pr *pathRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	pr.paths = append(pr.paths, r.URL.Path)
	return pr.handlerTransport.RoundTrip(r)
}

type absentPRs struct{}

func (absentPRs) PR(context.Context, string, int) (*github.PullRequest, error) { return nil, nil }

func (absentPRs) LabelledPRs(context.Context, string, string) ([]github.LabelledPR, error) {
	return nil, nil
}

type promotionFailureRig struct {
	eng       *flow.Engine
	snaps     fakeGitHub
	transport *pathRecorder
	poller    github.Poller
}

func newPromotionFailureRig(t *testing.T, mode *string, snap *github.Snapshot, drafts github.DraftPromoter) *promotionFailureRig {
	t.Helper()
	eng, err := flow.NewEngine(context.Background(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	submittedSlice(t, eng)
	policy := flow.PromoteDraftsChecksGreen
	r, err := eng.SetReviewSettings(context.Background(), "operator", "", "default", flow.PartialReviewSettings{PromoteDrafts: &policy, PromotionFailures: mode})
	must(t, r, err)
	rig := &promotionFailureRig{eng: eng, snaps: fakeGitHub{"acme/app metronome/I1.1": snap}, transport: &pathRecorder{handlerTransport: handlerTransport{api.Handler(eng)}}}
	rig.poller = github.Poller{
		Client: &api.Client{BaseURL: "http://metronome.test", Actor: "github", HTTP: &http.Client{Transport: rig.transport}},
		Source: rig.snaps, Reviews: settledReviews(snap), Drafts: drafts, DraftPromotions: &github.DraftPromotionTracker{},
	}
	return rig
}

func (rig *promotionFailureRig) poll(t *testing.T) github.PollResult {
	t.Helper()
	res, err := rig.poller.Once(context.Background())
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("poll error: %v, errors: %v", err, res.Errors)
	}
	return res
}

func (rig *promotionFailureRig) events(prefix string) []flow.Event {
	var events []flow.Event
	for _, event := range rig.eng.EventsAfter(0, 0) {
		if strings.HasPrefix(event.Type, prefix) {
			events = append(events, event)
		}
	}
	return events
}

func promotionNotes(res github.PollResult) []string {
	var notes []string
	for _, note := range res.Notes {
		if strings.Contains(note, "draft promotion") {
			notes = append(notes, note)
		}
	}
	return notes
}

func recordMode() *string {
	mode := flow.PromotionFailuresRecord
	return &mode
}

func TestPromotionFailureRecords(t *testing.T) {
	for _, path := range []string{flow.PromotionFailureHistory, flow.PromotionFailureMark} {
		t.Run(path, func(t *testing.T) {
			snap := greenDraft()
			promoter := &fakePromoter{snap: snap}
			fail := func(err error) {
				promoter.historyErr, promoter.markErr = nil, nil
				if path == flow.PromotionFailureHistory {
					promoter.historyErr = err
				} else {
					promoter.markErr = err
				}
			}
			note := map[string]string{flow.PromotionFailureHistory: "I1.1: draft promotion held: timeline unavailable: ", flow.PromotionFailureMark: "I1.1: draft promotion failed: "}[path]
			fail(errors.New("Resource not accessible by integration"))
			rig := newPromotionFailureRig(t, recordMode(), snap, promoter)
			var since time.Time
			for round := range 3 {
				if notes := promotionNotes(rig.poll(t)); !reflect.DeepEqual(notes, []string{note + "Resource not accessible by integration"}) {
					t.Fatalf("round %d notes %v", round, notes)
				}
				f := slice(t, rig.eng).PromotionFailure
				if f == nil || f.Path != path || f.Reason != "Resource not accessible by integration" || f.Repo != "acme/app" || f.Number != 7 || f.Head != "aaa" {
					t.Fatalf("round %d record %+v", round, f)
				}
				if round == 0 {
					since = f.Since
				} else if !f.Since.Equal(since) {
					t.Fatalf("since moved: %v -> %v", since, f.Since)
				}
			}
			if recorded := rig.events(flow.EvPromotionFailureRecorded); len(recorded) != 1 {
				t.Fatalf("recorded %d events", len(recorded))
			}
			fail(errors.New("Bad gateway"))
			rig.poll(t)
			rig.poll(t)
			if recorded := rig.events(flow.EvPromotionFailureRecorded); len(recorded) != 2 || slice(t, rig.eng).PromotionFailure.Reason != "Bad gateway" {
				t.Fatalf("recorded %d events, record %+v", len(recorded), slice(t, rig.eng).PromotionFailure)
			}
			secret := "denied for ghp_abcdefghijklmnopqrstuvwxyz0123 " + strings.Repeat("long ", 100)
			fail(errors.New(secret))
			if notes := promotionNotes(rig.poll(t)); !reflect.DeepEqual(notes, []string{note + secret}) {
				t.Fatalf("notes %v", notes)
			}
			f := slice(t, rig.eng).PromotionFailure
			if strings.Contains(f.Reason, "ghp_") || !strings.HasPrefix(f.Reason, "denied for [redacted] long") || len([]rune(f.Reason)) > flow.PromotionFailureReasonLimit || !f.Since.Equal(since) {
				t.Fatalf("record %+v", f)
			}
		})
	}
}

func TestPromotionFailureRecordsNothingWhenConvertedToDraft(t *testing.T) {
	snap := greenDraft()
	promoter := &fakePromoter{snap: snap, converted: true}
	rig := newPromotionFailureRig(t, recordMode(), snap, promoter)
	for range 3 {
		rig.poll(t)
	}
	if events := rig.events("promotion_failure"); len(events) != 0 || promoter.histories != 1 || promoter.mark != 0 {
		t.Fatalf("events %v, history %d, mark %d", events, promoter.histories, promoter.mark)
	}
}

func TestPromotionFailureClears(t *testing.T) {
	for _, scenario := range []struct {
		name, reason string
		change       func(*promotionFailureRig, *github.Snapshot, *fakePromoter)
	}{
		{"left draft", flow.PromotionFailureNotDraft, func(_ *promotionFailureRig, snap *github.Snapshot, _ *fakePromoter) { snap.Draft = false }},
		{"closed", flow.PromotionFailurePRClosed, func(_ *promotionFailureRig, snap *github.Snapshot, _ *fakePromoter) { snap.State = github.PRClosed }},
		{"merged", flow.PromotionFailureLeftPROpen, func(_ *promotionFailureRig, snap *github.Snapshot, _ *fakePromoter) {
			snap.State, snap.MergedBy = github.PRMerged, "pat"
		}},
		{"missing", flow.PromotionFailurePRMissing, func(rig *promotionFailureRig, _ *github.Snapshot, _ *fakePromoter) {
			delete(rig.snaps, "acme/app metronome/I1.1")
			rig.poller.Adopt = absentPRs{}
		}},
		{"new head", flow.PromotionFailureNewHead, func(_ *promotionFailureRig, snap *github.Snapshot, _ *fakePromoter) { snap.HeadSHA = "bbb" }},
		{"promoted", flow.PromotionFailurePromoted, func(_ *promotionFailureRig, _ *github.Snapshot, promoter *fakePromoter) {
			promoter.markErr, promoter.keepDraft = nil, true
		}},
		{"converted to draft", flow.PromotionFailureBackToDraft, func(_ *promotionFailureRig, _ *github.Snapshot, promoter *fakePromoter) {
			promoter.markErr, promoter.converted = nil, true
		}},
		{"promotion turned off", flow.PromotionFailureNotEligible, func(rig *promotionFailureRig, _ *github.Snapshot, _ *fakePromoter) {
			off := flow.PromoteDraftsOff
			if _, err := rig.eng.SetReviewSettings(context.Background(), "operator", "", "default", flow.PartialReviewSettings{PromoteDrafts: &off}); err != nil {
				panic(err)
			}
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			snap := greenDraft()
			promoter := &fakePromoter{snap: snap, markErr: errors.New("Resource not accessible by integration")}
			rig := newPromotionFailureRig(t, recordMode(), snap, promoter)
			rig.poll(t)
			if slice(t, rig.eng).PromotionFailure == nil {
				t.Fatal("no record")
			}
			scenario.change(rig, snap, promoter)
			rig.poll(t)
			rig.poll(t)
			cleared := rig.events(flow.EvPromotionFailureCleared)
			var req flow.ClearPromotionFailureRequest
			if len(cleared) != 1 || json.Unmarshal(cleared[0].Data, &req) != nil || req.Reason != scenario.reason || req.Head != "aaa" {
				t.Fatalf("cleared %d events, %+v", len(cleared), req)
			}
			if sl := slice(t, rig.eng); sl.PromotionFailure.SamePR("acme/app", 7, "aaa") {
				t.Fatalf("record %+v gen %d", sl.PromotionFailure, sl.PromotionFailureGen)
			}
		})
	}
}

func TestPromotionFailureClearsKeepRecordOnChecksAlone(t *testing.T) {
	snap := greenDraft()
	promoter := &fakePromoter{snap: snap, markErr: errors.New("Resource not accessible by integration")}
	rig := newPromotionFailureRig(t, recordMode(), snap, promoter)
	rig.poll(t)
	since := slice(t, rig.eng).PromotionFailure.Since
	snap.HeadChecks = github.ChecksPending
	rig.poll(t)
	rig.poll(t)
	snap.HeadChecks = github.ChecksSuccess
	rig.poll(t)
	hold := flow.RecordReviewHoldRequest{ReviewHoldTarget: flow.ReviewHoldTarget{SliceID: "I1.1", Repo: "acme/app", Number: 7, Head: "aaa"}, Kind: flow.ReviewHoldUnknown, Reason: "no review source"}
	r, err := rig.eng.RecordReviewHold(context.Background(), "github", hold.RequestID(), hold)
	must(t, r, err)
	rig.poll(t)
	if sl := slice(t, rig.eng); sl.ReviewHold != nil || promoter.mark != 3 {
		t.Fatalf("hold %+v, mark %d", sl.ReviewHold, promoter.mark)
	}
	if events := rig.events("promotion_failure"); len(events) != 1 {
		t.Fatalf("events %v", events)
	}
	if f := slice(t, rig.eng).PromotionFailure; f == nil || !f.Since.Equal(since) {
		t.Fatalf("record %+v", f)
	}
}

func TestPromotionFailureOffUnchanged(t *testing.T) {
	off := flow.PromotionFailuresOff
	for _, path := range []string{flow.PromotionFailureHistory, flow.PromotionFailureMark} {
		t.Run(path, func(t *testing.T) {
			var sequences [][]string
			for _, mode := range []*string{nil, &off} {
				snap := greenDraft()
				promoter := &fakePromoter{snap: snap}
				note := "I1.1: draft promotion failed: Resource not accessible by integration"
				if path == flow.PromotionFailureHistory {
					promoter.historyErr = errors.New("Resource not accessible by integration")
					note = "I1.1: draft promotion held: timeline unavailable: Resource not accessible by integration"
				} else {
					promoter.markErr = errors.New("Resource not accessible by integration")
				}
				rig := newPromotionFailureRig(t, mode, snap, promoter)
				for round := range 3 {
					if notes := promotionNotes(rig.poll(t)); !reflect.DeepEqual(notes, []string{note}) {
						t.Fatalf("round %d notes %v", round, notes)
					}
				}
				wantMark := 3
				if path == flow.PromotionFailureHistory {
					wantMark = 0
				}
				if promoter.histories != 3 || promoter.mark != wantMark {
					t.Fatalf("history %d, mark %d", promoter.histories, promoter.mark)
				}
				for _, requested := range rig.transport.paths {
					if strings.Contains(requested, "promotion-failure") {
						t.Fatalf("posted %s", requested)
					}
				}
				var types []string
				for _, event := range rig.eng.EventsAfter(0, 0) {
					if strings.HasPrefix(event.Type, "promotion_failure") {
						t.Fatalf("event %s", event.Type)
					}
					types = append(types, event.Type)
				}
				sequences = append(sequences, types)
				if data, err := json.Marshal(slice(t, rig.eng)); err != nil || strings.Contains(string(data), "promotion_failure") {
					t.Fatalf("slice JSON %s (%v)", data, err)
				}
			}
			if !reflect.DeepEqual(sequences[0], sequences[1]) {
				t.Fatalf("unset %v, off %v", sequences[0], sequences[1])
			}
		})
	}
}

type failingClearTransport struct {
	handlerTransport
	failures int
	clears   int
}

func (ft *failingClearTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/v1/github/promotion-failure-cleared" {
		ft.clears++
		if ft.failures > 0 {
			ft.failures--
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
		}
	}
	return ft.handlerTransport.RoundTrip(r)
}

func TestPromotionFailureClearRetriedAfterFailedPost(t *testing.T) {
	for _, scenario := range []struct {
		name, reason string
		change       func(*github.Snapshot, *fakePromoter)
	}{
		{"converted to draft", flow.PromotionFailureBackToDraft, func(_ *github.Snapshot, promoter *fakePromoter) {
			promoter.markErr, promoter.converted = nil, true
		}},
		{"promoted", flow.PromotionFailureNotDraft, func(_ *github.Snapshot, promoter *fakePromoter) { promoter.markErr = nil }},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			snap := greenDraft()
			promoter := &fakePromoter{snap: snap, markErr: errors.New("Resource not accessible by integration")}
			rig := newPromotionFailureRig(t, recordMode(), snap, promoter)
			transport := &failingClearTransport{handlerTransport: handlerTransport{api.Handler(rig.eng)}, failures: 1}
			rig.poller.Client.HTTP = &http.Client{Transport: transport}
			rig.poll(t)
			if slice(t, rig.eng).PromotionFailure == nil {
				t.Fatal("no record")
			}
			scenario.change(snap, promoter)
			res, err := rig.poller.Once(context.Background())
			if err != nil || len(res.Errors) == 0 || transport.clears != 1 {
				t.Fatalf("failed clear round: err %v, errors %v, clears %d", err, res.Errors, transport.clears)
			}
			if slice(t, rig.eng).PromotionFailure == nil {
				t.Fatal("record cleared by a failed post")
			}
			rig.poll(t)
			rig.poll(t)
			cleared := rig.events(flow.EvPromotionFailureCleared)
			var req flow.ClearPromotionFailureRequest
			if len(cleared) != 1 || json.Unmarshal(cleared[0].Data, &req) != nil || req.Reason != scenario.reason {
				t.Fatalf("cleared %d events, %+v, clears posted %d", len(cleared), req, transport.clears)
			}
			if f := slice(t, rig.eng).PromotionFailure; f.SamePR("acme/app", 7, "aaa") {
				t.Fatalf("stale record %+v", f)
			}
		})
	}
}

func askMode() *string {
	mode := flow.PromotionFailuresAsk
	return &mode
}

func TestPromotionFailureRecordsInAskMode(t *testing.T) {
	for _, path := range []string{flow.PromotionFailureHistory, flow.PromotionFailureMark} {
		t.Run(path, func(t *testing.T) {
			snap := greenDraft()
			promoter := &fakePromoter{snap: snap}
			note := "I1.1: draft promotion failed: "
			if path == flow.PromotionFailureHistory {
				promoter.historyErr = errors.New("Resource not accessible by integration")
				note = "I1.1: draft promotion held: timeline unavailable: "
			} else {
				promoter.markErr = errors.New("Resource not accessible by integration")
			}
			rig := newPromotionFailureRig(t, askMode(), snap, promoter)
			var since time.Time
			for round := range 3 {
				if notes := promotionNotes(rig.poll(t)); !reflect.DeepEqual(notes, []string{note + "Resource not accessible by integration"}) {
					t.Fatalf("round %d notes %v", round, notes)
				}
				f := slice(t, rig.eng).PromotionFailure
				if f == nil || f.Path != path || f.Reason != "Resource not accessible by integration" || f.Repo != "acme/app" || f.Number != 7 || f.Head != "aaa" {
					t.Fatalf("round %d record %+v", round, f)
				}
				if round == 0 {
					since = f.Since
				} else if !f.Since.Equal(since) {
					t.Fatalf("since moved: %v -> %v", since, f.Since)
				}
			}
			if recorded := rig.events(flow.EvPromotionFailureRecorded); len(recorded) != 1 {
				t.Fatalf("recorded %d events", len(recorded))
			}
		})
	}
}

func promotionAskFlags(eng *flow.Engine) []flow.Flag {
	var asks []flow.Flag
	eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Ask == flow.AskPromotion {
				asks = append(asks, *f)
			}
		}
	})
	return asks
}

func TestPromotionFailureAskClosesOnClear(t *testing.T) {
	for _, scenario := range []struct {
		name, reason string
		change       func(*github.Snapshot, *fakePromoter)
	}{
		{"left draft", flow.PromotionFailureNotDraft, func(snap *github.Snapshot, _ *fakePromoter) { snap.Draft = false }},
		{"closed", flow.PromotionFailurePRClosed, func(snap *github.Snapshot, _ *fakePromoter) { snap.State = github.PRClosed }},
		{"promoted", flow.PromotionFailurePromoted, func(_ *github.Snapshot, promoter *fakePromoter) {
			promoter.markErr, promoter.keepDraft = nil, true
		}},
		{"converted to draft", flow.PromotionFailureBackToDraft, func(_ *github.Snapshot, promoter *fakePromoter) {
			promoter.markErr, promoter.converted = nil, true
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
			eng, err := flow.NewEngine(context.Background(), operatedConfig(), store.NewMemory(), func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			submittedSlice(t, eng)
			policy := flow.PromoteDraftsChecksGreen
			r, err := eng.SetReviewSettings(context.Background(), "operator", "", "default", flow.PartialReviewSettings{PromoteDrafts: &policy, PromotionFailures: askMode()})
			must(t, r, err)
			snap := greenDraft()
			promoter := &fakePromoter{snap: snap, markErr: errors.New("Resource not accessible by integration")}
			rig := &promotionFailureRig{eng: eng, snaps: fakeGitHub{"acme/app metronome/I1.1": snap}, transport: &pathRecorder{handlerTransport: handlerTransport{api.Handler(eng)}}}
			rig.poller = github.Poller{
				Client: &api.Client{BaseURL: "http://metronome.test", Actor: "github", HTTP: &http.Client{Transport: rig.transport}},
				Source: rig.snaps, Reviews: settledReviews(snap), Drafts: promoter, DraftPromotions: &github.DraftPromotionTracker{},
			}
			rig.poll(t)
			now = now.Add(flow.PromotionFailureAskAfterDefault)
			r, err = eng.Tick(context.Background())
			must(t, r, err)
			asks := promotionAskFlags(eng)
			if len(asks) != 1 || asks[0].Closed || slice(t, eng).PromotionFailure.AskID != asks[0].ID {
				t.Fatalf("asks %+v, record %+v", asks, slice(t, eng).PromotionFailure)
			}
			scenario.change(snap, promoter)
			rig.poll(t)
			rig.poll(t)
			cleared := rig.events(flow.EvPromotionFailureCleared)
			var req flow.ClearPromotionFailureRequest
			if len(cleared) != 1 || json.Unmarshal(cleared[0].Data, &req) != nil || req.Reason != scenario.reason {
				t.Fatalf("cleared %d events, %+v", len(cleared), req)
			}
			if asks := promotionAskFlags(eng); len(asks) != 1 || !asks[0].Closed || asks[0].Answer != scenario.reason {
				t.Fatalf("asks %+v", asks)
			}
		})
	}
}
