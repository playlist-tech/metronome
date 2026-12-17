package github_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestConflictReworkWithoutNewHeadIsRequestedAgain(t *testing.T) {
	eng, client, snap, _ := pollingApprovedSlice(t)
	now := time.Now()
	snap.Mergeable, snap.MergeState = "CONFLICTING", "DIRTY"
	poller := github.Poller{Client: client, Source: fakeGitHub{"acme/app metronome/I1.1": snap}, Merges: &fakeMerges{}, Now: func() time.Time { return now }, Reviews: settledReviews(snap)}
	pollMerge(t, poller)
	wantMergeRework(t, eng, flow.ResumeConflictsWithBase, "")

	res, err := eng.Claim(t.Context(), "laptop", "", "laptop", "", "I1.1")
	must(t, res, err)
	claim, _ := flow.ClaimFrom(res)
	res, err = eng.Submit(t.Context(), "laptop", "", claim.RunID, "metronome/I1.1")
	must(t, res, err)

	for i := 0; i < 5; i++ {
		now = now.Add(time.Hour)
		r := pollMerge(t, poller)
		sl := slice(t, eng)
		t.Logf("conflicting poll %d: recorded=%v notes=%v status=%s rework=%t", i, r.Recorded, r.Notes, sl.Status, sl.Rework)
	}
	snap.Mergeable, snap.MergeState = "UNKNOWN", "UNKNOWN"
	pollMerge(t, poller)
	pollMerge(t, poller)
	t.Logf("after one UNKNOWN reading: status=%s rework=%t", slice(t, eng).Status, slice(t, eng).Rework)
	snap.Mergeable, snap.MergeState = "CONFLICTING", "DIRTY"
	for i := 0; i < 3; i++ {
		now = now.Add(time.Hour)
		r := pollMerge(t, poller)
		t.Logf("conflicting again %d: recorded=%v status=%s rework=%t", i, r.Recorded, slice(t, eng).Status, slice(t, eng).Rework)
	}
	if sl := slice(t, eng); !sl.Rework {
		t.Fatalf("PR still conflicts but slice is %s with no rework queued", sl.Status)
	}
}

type baseReworkRetry struct {
	t      *testing.T
	eng    *flow.Engine
	snap   *github.Snapshot
	poller github.Poller
	now    time.Time
	reason string
}

func newBaseReworkRetry(t *testing.T, reason string) *baseReworkRetry {
	t.Helper()
	f := &baseReworkRetry{t: t, now: time.Now(), reason: reason}
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	f.eng = eng
	submittedSliceWithApprovers(t, eng, "rev")
	f.snap = &github.Snapshot{
		Repo: "acme/app", Number: 7, HeadSHA: "aaa", State: github.PROpen, HeadChecks: github.ChecksSuccess, Mergeable: "MERGEABLE", MergeState: "CLEAN",
		Reviews: []github.Review{{ID: "PRR_1", Author: "rev", State: github.ReviewApproved, CommitSHA: "aaa", SubmittedAt: f.now}},
	}
	client := &api.Client{BaseURL: "http://metronome.test", Actor: "github", HTTP: &http.Client{Transport: handlerTransport{api.Handler(eng)}}}
	f.poller = github.Poller{Client: client, Source: fakeGitHub{"acme/app metronome/I1.1": f.snap}, Merges: &fakeMerges{}, Now: func() time.Time { return f.now }, Reviews: settledReviews(f.snap)}
	f.poll()
	if sl := slice(t, eng); sl.Status != flow.SliceApproved {
		t.Fatalf("approved slice = %+v", sl)
	}
	if reason == flow.ResumeBehindBase {
		policy := "rework"
		res, err := eng.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{OnBehind: &policy})
		must(t, res, err)
	}
	f.stillNeedsRework()
	f.poll()
	wantMergeRework(t, eng, reason, "")
	for _, event := range eng.EventsAfter(0, 0) {
		if event.Type != flow.EvPRReworkRequested {
			continue
		}
		var data struct {
			RunCap int `json:"run_cap"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.RunCap != 1+flow.BaseReworkRetries {
			t.Fatalf("%s rework carries run cap %d: %s", reason, data.RunCap, event.Data)
		}
	}
	return f
}

func (f *baseReworkRetry) stillNeedsRework() {
	if f.reason == flow.ResumeBehindBase {
		f.snap.Mergeable, f.snap.MergeState = "MERGEABLE", "BEHIND"
	} else {
		f.snap.Mergeable, f.snap.MergeState = "CONFLICTING", "DIRTY"
	}
}

func (f *baseReworkRetry) poll() github.PollResult {
	f.t.Helper()
	f.now = f.now.Add(time.Minute)
	res := pollMerge(f.t, f.poller)
	tick, err := f.eng.Tick(f.t.Context())
	must(f.t, tick, err)
	return res
}

func (f *baseReworkRetry) claim() flow.Claim {
	f.t.Helper()
	res, err := f.eng.Claim(f.t.Context(), "laptop", "", "laptop", "", "I1.1")
	must(f.t, res, err)
	claim, ok := flow.ClaimFrom(res)
	if !ok {
		f.t.Fatal("claim produced no run")
	}
	return claim
}

func (f *baseReworkRetry) end(ending string) {
	f.t.Helper()
	claim := f.claim()
	var res flow.Result
	var err error
	switch ending {
	case "submitted":
		res, err = f.eng.Submit(f.t.Context(), "laptop", "", claim.RunID, "metronome/I1.1")
	case "dropped":
		res, err = f.eng.ReleaseRun(f.t.Context(), "laptop", "", claim.RunID)
	case "lease expired":
		f.now = claim.LeaseUntil.Add(time.Second)
		res, err = f.eng.Tick(f.t.Context())
	}
	must(f.t, res, err)
}

func (f *baseReworkRetry) count(typ string) int {
	n := 0
	for _, event := range f.eng.EventsAfter(0, 0) {
		if event.Type == typ {
			n++
		}
	}
	return n
}

func (f *baseReworkRetry) asks() []flow.Flag {
	var asks []flow.Flag
	f.eng.View(func(s *flow.State) {
		for _, flag := range s.Flags {
			if flag.Subject.ID == "I1.1" && flag.Ask == flow.AskDecide {
				asks = append(asks, *flag)
			}
		}
	})
	return asks
}

func TestBaseReworkRetriesOnceThenAsksForEveryEnding(t *testing.T) {
	if flow.BaseReworkRetries != 1 {
		t.Fatalf("base rework retries = %d, want one", flow.BaseReworkRetries)
	}
	for _, reason := range []string{flow.ResumeConflictsWithBase, flow.ResumeBehindBase} {
		for _, ending := range []string{"submitted", "dropped", "lease expired"} {
			t.Run(reason+"/"+ending, func(t *testing.T) {
				f := newBaseReworkRetry(t, reason)
				claims := f.count(flow.EvSliceClaimed)

				f.end(ending)
				f.poll()
				if sl := slice(t, f.eng); !sl.Rework || sl.ReworkReason != reason || sl.FailedHead != "aaa" || sl.BaseReworkCapped() {
					t.Fatalf("first run ended at the same head; want one retry queued: %+v", sl)
				}
				if len(f.asks()) != 0 {
					t.Fatal("asked before the retry ran", f.asks())
				}

				f.end(ending)
				for i := 0; i < 4; i++ {
					f.poll()
				}
				sl := slice(t, f.eng)
				if !sl.Rework || sl.ReworkReason != reason || !sl.BaseReworkCapped() || sl.Status == flow.SliceApproved {
					t.Fatalf("retry ended at the same head; want rework held for an answer: %+v", sl)
				}
				if runs := f.count(flow.EvSliceClaimed) - claims; runs != 2 {
					t.Fatalf("rework runs at the head = %d, want the first run and exactly one retry", runs)
				}
				asks := f.asks()
				if len(asks) != 1 || asks[0].Closed || asks[0].Owner != "pat" || sl.BaseRework.AskID != asks[0].ID {
					t.Fatalf("asks = %+v, rework = %+v", asks, sl.BaseRework)
				}
				state := "still conflicts with its base"
				if reason == flow.ResumeBehindBase {
					state = "is still behind its base"
				}
				if !strings.Contains(asks[0].Question, "acme/app#7 "+state+" at aaa after 2 rework runs") {
					t.Fatal(asks[0].Question)
				}
				_, err := f.eng.Claim(t.Context(), "laptop", "", "laptop", "", "I1.1")
				if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "held") {
					t.Fatalf("claim at the held head: %v", err)
				}
				requests := f.count(flow.EvPRReworkRequested)
				wantRequests := 1
				if ending == "submitted" {
					wantRequests = 3
				}
				if requests != wantRequests {
					t.Fatalf("rework requests = %d, want %d", requests, wantRequests)
				}
				for i := 0; i < 3; i++ {
					f.poll()
				}
				if f.count(flow.EvPRReworkRequested) != requests || len(f.asks()) != 1 {
					t.Fatalf("repeat polls recorded more: requests %d, asks %+v", f.count(flow.EvPRReworkRequested), f.asks())
				}

				res, err := f.eng.ResolveFlag(t.Context(), "pat", "", asks[0].ID, "try once more")
				must(t, res, err)
				if sl := slice(t, f.eng); sl.BaseReworkCapped() || sl.BaseRework.AskID != "" {
					t.Fatalf("answered ask still holds rework: %+v", sl.BaseRework)
				}
				f.claim()
			})
		}
	}
}

func TestEachConflictReworkAttemptIsRecordedOnce(t *testing.T) {
	f := newBaseReworkRetry(t, flow.ResumeConflictsWithBase)
	ids := map[string]bool{}
	record := func(res github.PollResult) {
		for _, action := range res.Recorded {
			if action.Event == "pr-rework" {
				if ids[action.RequestID] {
					t.Fatalf("request ID %s reused", action.RequestID)
				}
				ids[action.RequestID] = true
			}
		}
	}
	f.end("submitted")
	for i := 0; i < 4; i++ {
		record(f.poll())
	}
	if n := f.count(flow.EvPRReworkRequested); n != 2 || len(ids) != 1 {
		t.Fatalf("one retry attempt: requests %d, recorded %v", n, ids)
	}
	f.end("submitted")
	for i := 0; i < 4; i++ {
		record(f.poll())
	}
	if n := f.count(flow.EvPRReworkRequested); n != 3 || len(ids) != 2 {
		t.Fatalf("held attempt: requests %d, recorded %v", n, ids)
	}
}

func TestConflictReworkHoldClearsWhenFixedOutsideARun(t *testing.T) {
	for _, mode := range []string{"person push", "base change", "push still conflicting", "base change before any ask"} {
		t.Run(mode, func(t *testing.T) {
			f := newBaseReworkRetry(t, flow.ResumeConflictsWithBase)
			if mode != "base change before any ask" {
				f.end("submitted")
				f.poll()
				f.end("submitted")
				f.poll()
				f.poll()
				if len(f.asks()) != 1 {
					t.Fatal("no ask to clear", f.asks())
				}
			}
			switch mode {
			case "person push":
				f.snap.HeadSHA, f.snap.HeadAuthor, f.snap.Mergeable, f.snap.MergeState = "bbb", "sam", "MERGEABLE", "CLEAN"
			case "base change", "base change before any ask":
				f.snap.Mergeable, f.snap.MergeState = "MERGEABLE", "CLEAN"
			case "push still conflicting":
				f.snap.HeadSHA, f.snap.HeadAuthor = "bbb", "sam"
			}
			res := f.poll()
			f.poll()
			sl := slice(t, f.eng)
			for _, ask := range f.asks() {
				if !ask.Closed {
					t.Fatalf("ask left open: %+v", ask)
				}
			}
			if mode == "push still conflicting" {
				if sl.Status != flow.SliceQueued || !sl.Rework || sl.FailedHead != "bbb" || sl.BaseReworkCapped() || sl.BaseRework == nil || sl.BaseRework.HeadSHA != "bbb" {
					t.Fatalf("a new conflicting head queues fresh rework: %+v", sl)
				}
				return
			}
			if sl.Rework || sl.BaseRework != nil || (sl.Status != flow.SliceInReview && sl.Status != flow.SliceApproved) {
				t.Fatalf("fix outside a run left rework standing: %+v", sl)
			}
			if mode == "base change" || mode == "base change before any ask" {
				cleared := false
				for _, action := range res.Recorded {
					cleared = cleared || (action.Event == "rework-cleared" && action.Request.Reason == flow.ConflictClearedByBase && strings.Contains(action.String(), "no longer conflicts with its base"))
				}
				if !cleared || sl.PR.HeadSHA != "aaa" {
					t.Fatal(res.Recorded, sl.PR)
				}
			}
		})
	}
}

func TestHeldBehindBaseReworkIsReleasedByANewHead(t *testing.T) {
	for _, checks := range []github.Checks{github.ChecksPending, github.ChecksFailure} {
		t.Run(string(checks), func(t *testing.T) {
			f := newBaseReworkRetry(t, flow.ResumeBehindBase)
			f.end("submitted")
			f.poll()
			f.end("submitted")
			f.poll()
			f.poll()
			if held := slice(t, f.eng); len(f.asks()) != 1 || !held.BaseReworkCapped() {
				asks := f.asks()
				t.Fatalf("no held rework to release: %+v", asks)
			}
			f.snap.HeadSHA, f.snap.HeadAuthor, f.snap.HeadChecks = "bbb", "sam", checks
			res := f.poll()
			released := false
			for _, action := range res.Recorded {
				released = released || (action.Event == "rework-cleared" && action.String() == "I1.1 held behind-base rework released at bbb: the PR head moved")
			}
			f.poll()
			sl := slice(t, f.eng)
			if !released || sl.BaseReworkCapped() || sl.PR.HeadSHA != "bbb" {
				t.Fatalf("new head left behind-base rework held: recorded %v, slice %+v", res.Recorded, sl)
			}
			for _, ask := range f.asks() {
				if !ask.Closed {
					t.Fatalf("ask left open: %+v", ask)
				}
			}
		})
	}
}

func TestBaseReworkUnknownReadingDoesNotRestoreApproval(t *testing.T) {
	for _, reason := range []string{flow.ResumeConflictsWithBase, flow.ResumeBehindBase} {
		t.Run(reason, func(t *testing.T) {
			f := newBaseReworkRetry(t, reason)
			f.snap.Reviews = append(f.snap.Reviews, github.Review{ID: "PRR_2", Author: "rev", State: github.ReviewApproved, CommitSHA: "aaa", SubmittedAt: f.now.Add(time.Hour)})
			f.end("submitted")
			f.snap.Mergeable, f.snap.MergeState = "UNKNOWN", "UNKNOWN"
			for i := 0; i < 3; i++ {
				res := f.poll()
				if sl := slice(t, f.eng); sl.Status != flow.SlicePROpen {
					t.Fatalf("UNKNOWN reading moved the slice to %s", sl.Status)
				}
				if !strings.Contains(strings.Join(res.Notes, "\n"), "last read as "+strings.ReplaceAll(reason, "_", " ")+" at aaa") {
					t.Fatal(res.Notes)
				}
			}
			f.snap.Mergeable, f.snap.MergeState = "MERGEABLE", "CLEAN"
			f.poll()
			f.poll()
			if sl := slice(t, f.eng); sl.Status != flow.SliceApproved || sl.BaseRework != nil {
				t.Fatalf("a mergeable reading returns the slice to approval: %+v", sl)
			}
		})
	}
}

func TestBaseReworkMergeableReadingEndsTheUnknownHold(t *testing.T) {
	for _, reason := range []string{flow.ResumeConflictsWithBase, flow.ResumeBehindBase} {
		t.Run(reason, func(t *testing.T) {
			f := newBaseReworkRetry(t, reason)
			f.end("submitted")
			f.snap.Mergeable, f.snap.MergeState, f.snap.HeadChecks = "MERGEABLE", "CLEAN", github.ChecksPending
			res := f.poll()
			settled := false
			for _, action := range res.Recorded {
				settled = settled || (action.Event == "base-rework-settled" && action.String() == "I1.1 no longer "+strings.ReplaceAll(reason, "_", " ")+" at aaa")
			}
			if sl := slice(t, f.eng); !settled || sl.BaseRework != nil || sl.Status != flow.SlicePROpen {
				t.Fatalf("mergeable reading with checks running: recorded %v, slice %+v", res.Recorded, sl)
			}
			wantRecorded(t, f.poll())
			f.snap.Mergeable, f.snap.MergeState, f.snap.HeadChecks = "UNKNOWN", "UNKNOWN", github.ChecksSuccess
			res = f.poll()
			if strings.Contains(strings.Join(res.Notes, "\n"), "last read as") {
				t.Fatal(res.Notes)
			}
			if sl := slice(t, f.eng); sl.Status == flow.SlicePROpen {
				t.Fatalf("a PR last read as mergeable stayed held: %+v", sl)
			}
		})
	}
}

func TestBaseReworkUnknownReadingAtANewHeadIsNotHeld(t *testing.T) {
	f := newBaseReworkRetry(t, flow.ResumeConflictsWithBase)
	f.end("submitted")
	f.snap.HeadSHA, f.snap.Mergeable, f.snap.MergeState = "bbb", "UNKNOWN", "UNKNOWN"
	res := f.poll()
	if strings.Contains(strings.Join(res.Notes, "\n"), "last read as") {
		t.Fatal(res.Notes)
	}
	if sl := slice(t, f.eng); sl.PR.HeadSHA != "bbb" || sl.Status != flow.SliceInReview {
		t.Fatalf("new head after the run: %+v", sl)
	}
}

func TestBranchUpdateFailedReworkKeepsNoBaseReworkCount(t *testing.T) {
	eng, _, _, _ := pollingApprovedSlice(t)
	res, err := eng.PRRework(t.Context(), "github", "", "I1.1", "aaa", flow.ResumeBranchUpdateFailed, "update failed", flow.ReworkOutcome{})
	must(t, res, err)
	for _, event := range res.Events {
		if event.Type != flow.EvPRReworkRequested {
			continue
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if _, ok := data["run_cap"]; ok {
			t.Fatalf("branch_update_failed rework counts base rework runs: %s", event.Data)
		}
	}
	if sl := slice(t, eng); sl.BaseRework != nil || sl.ReworkReason != flow.ResumeBranchUpdateFailed {
		t.Fatalf("branch_update_failed rework = %+v", sl)
	}
}
