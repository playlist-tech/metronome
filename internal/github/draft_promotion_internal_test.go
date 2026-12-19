package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

type countingPromoter struct {
	histories, marks int
	markErr          error
}

func (c *countingPromoter) DraftHistory(context.Context, string, int) (bool, error) {
	c.histories++
	return false, nil
}

func (c *countingPromoter) MarkReadyForReview(context.Context, string, int) error {
	c.marks++
	return c.markErr
}

func eligibleDraftSlice() (flow.Slice, *Snapshot) {
	sl := flow.Slice{ID: "I1.1", Workstream: "default", Status: flow.SlicePROpen, Version: 4,
		PR: &flow.PR{Repo: "acme/app", Number: 7, HeadSHA: "aaa", ChecksRecorded: true, ChecksGreen: true}}
	snap := &Snapshot{Repo: "acme/app", Number: 7, HeadSHA: "aaa", Draft: true, State: PROpen, HeadChecks: ChecksSuccess}
	return sl, snap
}

func TestPromoteDraftEligibility(t *testing.T) {
	cases := map[string]func(*flow.Slice, *Snapshot, *[]string){
		"another PR":            func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.PR.Number = 8 },
		"closed":                func(_ *flow.Slice, snap *Snapshot, _ *[]string) { snap.State = PRClosed },
		"not a draft":           func(_ *flow.Slice, snap *Snapshot, _ *[]string) { snap.Draft = false },
		"live head moved":       func(_ *flow.Slice, snap *Snapshot, _ *[]string) { snap.HeadSHA = "bbb" },
		"checks not recorded":   func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.PR.ChecksRecorded = false },
		"recorded checks red":   func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.PR.ChecksGreen = false },
		"live checks red":       func(_ *flow.Slice, snap *Snapshot, _ *[]string) { snap.HeadChecks = ChecksFailure },
		"live checks pending":   func(_ *flow.Slice, snap *Snapshot, _ *[]string) { snap.HeadChecks = ChecksPending },
		"live checks none":      func(_ *flow.Slice, snap *Snapshot, _ *[]string) { snap.HeadChecks = ChecksNone },
		"live checks unknown":   func(_ *flow.Slice, snap *Snapshot, _ *[]string) { snap.HeadChecks = "" },
		"adopted":               func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.Adopted = &flow.AdoptedPR{} },
		"run in flight":         func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.RunID = "R2" },
		"in review":             func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.Status = flow.SliceInReview },
		"submitted":             func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.Status = flow.SliceSubmitted },
		"review hold":           func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.ReviewHold = &flow.ReviewHold{} },
		"merge ask":             func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.MergeAsk = &flow.Flag{} },
		"merge hold":            func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.MergeHold = &flow.MergeHold{} },
		"auto-merge hold":       func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.AutoMergeHold = &flow.AutoMergeHold{} },
		"auto-merge veto":       func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.AutoMergeVeto = &flow.AutoMergeVeto{} },
		"open triage ask":       func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.TriageAsk = &flow.TriageAsk{} },
		"amend hold":            func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.AmendHold = true },
		"open review ask":       func(_ *flow.Slice, _ *Snapshot, asks *[]string) { *asks = []string{"F1"} },
		"no recorded PR":        func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.PR = nil },
		"different repo number": func(sl *flow.Slice, _ *Snapshot, _ *[]string) { sl.PR.Repo = "acme/other" },
	}
	sl, snap := eligibleDraftSlice()
	if !draftPromotionEligible(sl, snap, nil) {
		t.Fatal("baseline slice is not eligible")
	}
	closedTriage, closedSnap := eligibleDraftSlice()
	closedTriage.TriageAsk = &flow.TriageAsk{Closed: true}
	if !draftPromotionEligible(closedTriage, closedSnap, nil) {
		t.Fatal("a closed triage ask blocked promotion")
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			sl, snap := eligibleDraftSlice()
			var asks []string
			change(&sl, snap, &asks)
			promoter := &countingPromoter{}
			res := &PollResult{pollID: "round"}
			Poller{Drafts: promoter, DraftPromotions: &DraftPromotionTracker{}}.promoteDraft(context.Background(), sl, snap, flow.ReviewSettings{PromoteDrafts: flow.PromoteDraftsChecksGreen}, asks, res)
			if promoter.histories != 0 || promoter.marks != 0 {
				t.Fatalf("history %d, mark %d", promoter.histories, promoter.marks)
			}
		})
	}
}

func TestPromoteDraftDedupWithinAndAcrossRounds(t *testing.T) {
	sl, snap := eligibleDraftSlice()
	if key := draftPromotionKey(sl, snap); key != "github:I1.1:acme/app#7:promote-draft:aaa:v4" {
		t.Fatal(key)
	}
	review := flow.ReviewSettings{PromoteDrafts: flow.PromoteDraftsChecksGreen}
	promoter := &countingPromoter{markErr: errors.New("rate limited")}
	p := Poller{Drafts: promoter, DraftPromotions: &DraftPromotionTracker{}}
	first := &PollResult{pollID: "round-1"}
	p.promoteDraft(context.Background(), sl, snap, review, nil, first)
	p.promoteDraft(context.Background(), sl, snap, review, nil, first)
	if promoter.marks != 1 || len(first.Errors) != 0 || len(first.Notes) != 1 || !strings.Contains(first.Notes[0], "draft promotion failed: rate limited") {
		t.Fatalf("marks %d, notes %v, errors %v", promoter.marks, first.Notes, first.Errors)
	}
	promoter.markErr = nil
	second := &PollResult{pollID: "round-2"}
	p.promoteDraft(context.Background(), sl, snap, review, nil, second)
	p.promoteDraft(context.Background(), sl, snap, review, nil, &PollResult{pollID: "round-3"})
	if promoter.marks != 2 {
		t.Fatalf("marks %d", promoter.marks)
	}
	sl.Version++
	p.promoteDraft(context.Background(), sl, snap, review, nil, &PollResult{pollID: "round-4"})
	if promoter.marks != 3 {
		t.Fatalf("a new slice version did not get its own key: marks %d", promoter.marks)
	}
	off := &countingPromoter{}
	Poller{Drafts: off}.promoteDraft(context.Background(), sl, snap, flow.ReviewSettings{PromoteDrafts: flow.PromoteDraftsOff}, nil, &PollResult{pollID: "round-5"})
	if off.histories != 0 || off.marks != 0 {
		t.Fatalf("off made calls: history %d, mark %d", off.histories, off.marks)
	}
}

type clearRecorder struct {
	bodies [][]byte
	paths  []string
}

func (c *clearRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	c.paths = append(c.paths, r.URL.Path)
	c.bodies = append(c.bodies, body)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

func TestPromoteDraftNotEligibleClears(t *testing.T) {
	cases := map[string]func(*flow.Slice){
		"review hold": func(sl *flow.Slice) { sl.ReviewHold = &flow.ReviewHold{} },
		"merge ask":   func(sl *flow.Slice) { sl.MergeAsk = &flow.Flag{} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			sl, snap := eligibleDraftSlice()
			sl.PromotionFailure = &flow.PromotionFailure{Repo: "acme/app", Number: 7, Head: "aaa", Path: flow.PromotionFailureMark, Reason: "denied"}
			sl.PromotionFailureGen = 3
			change(&sl)
			promoter := &countingPromoter{}
			recorder := &clearRecorder{}
			p := Poller{
				Client: &api.Client{BaseURL: "http://metronome.test", Actor: "github", HTTP: &http.Client{Transport: recorder}},
				Drafts: promoter, DraftPromotions: &DraftPromotionTracker{},
			}
			res := &PollResult{pollID: "round"}
			p.promoteDraft(context.Background(), sl, snap, flow.ReviewSettings{PromoteDrafts: flow.PromoteDraftsChecksGreen, PromotionFailures: flow.PromotionFailuresRecord}, nil, res)
			if promoter.histories != 0 || promoter.marks != 0 {
				t.Fatalf("history %d, mark %d", promoter.histories, promoter.marks)
			}
			if len(recorder.paths) != 1 || recorder.paths[0] != "/v1/github/promotion-failure-cleared" {
				t.Fatalf("posts %v, errors %v", recorder.paths, res.Errors)
			}
			var req flow.ClearPromotionFailureRequest
			if err := json.Unmarshal(recorder.bodies[0], &req); err != nil {
				t.Fatal(err)
			}
			want := flow.ClearPromotionFailureRequest{SliceID: "I1.1", Repo: "acme/app", Number: 7, Head: "aaa", Gen: 3, Reason: flow.PromotionFailureNotEligible}
			if req != want {
				t.Fatalf("clear %+v, want %+v", req, want)
			}
		})
	}
}
