package github_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
	"github.com/jystringfellow/metronome/internal/store"
)

func twoSliceIssueItem(t *testing.T, storage flow.Store) *flow.Engine {
	t.Helper()
	ctx := t.Context()
	eng, err := flow.NewEngine(ctx, operatedConfig(), storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := eng.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "acme/app#12", Title: "Add export", Owner: "pat", PredictedTier: intp(2)}})
	must(t, r, err)
	r, err = eng.StartPlan(ctx, "agent", "", "", "")
	must(t, r, err)
	r, err = eng.ProposePlan(ctx, "agent", "", "I1", []flow.SliceSpec{{Title: "API endpoint", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: "UI", Repo: "acme/app", Approvers: []string{"rev"}}}, "")
	must(t, r, err)
	r, err = eng.ApprovePlan(ctx, "pat", "", "I1", nil)
	must(t, r, err)
	r, err = eng.Claim(ctx, "laptop", "", "laptop", "", "")
	must(t, r, err)
	r, err = eng.Submit(ctx, "laptop", "", "R1", "metronome/I1.1")
	must(t, r, err)
	return eng
}

func earlyClosePoller(eng *flow.Engine, snap *github.Snapshot) github.Poller {
	client := &api.Client{BaseURL: "http://metronome.test", Actor: "github", HTTP: &http.Client{Transport: handlerTransport{api.Handler(eng)}}}
	return github.Poller{Client: client, Source: fakeGitHub{"acme/app metronome/I1.1": snap}, Reviews: settledReviews(snap)}
}

func openIssueSlicePR(closing ...string) *github.Snapshot {
	return &github.Snapshot{Repo: "acme/app", Number: 7, HeadSHA: "aaa", State: github.PROpen, HeadChecks: github.ChecksPending, ClosingIssues: closing}
}

func earlyCloseNotes(res github.PollResult) []string {
	var notes []string
	for _, note := range res.Notes {
		if strings.Contains(note, "would close") {
			notes = append(notes, note)
		}
	}
	return notes
}

func TestPollReportsANonLastSlicePRThatClosesTheSourceIssue(t *testing.T) {
	eng := twoSliceIssueItem(t, store.NewMemory())
	res := pollMerge(t, earlyClosePoller(eng, openIssueSlicePR("Acme/App#12")))
	want := `I1.1: PR acme/app#7 would close acme/app#12 on merge while sibling slices I1.2 are unfinished; its description should say "Part of acme/app#12"`
	if got := earlyCloseNotes(res); len(got) != 1 || got[0] != want {
		t.Fatalf("early-close notes = %q, want %q (all notes %v)", got, want, res.Notes)
	}
	if sl := slice(t, eng); sl.Status != flow.SlicePROpen || sl.PR == nil || sl.PR.Number != 7 {
		t.Fatalf("slice = %+v", sl)
	}
}

func TestPollDoesNotReportAPRWithoutAClosingReferenceToTheSourceIssue(t *testing.T) {
	for _, tc := range []struct {
		name    string
		closing []string
	}{
		{name: "part of, no closing references"},
		{name: "closes another issue", closing: []string{"acme/app#13", "acme/other#12"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := twoSliceIssueItem(t, store.NewMemory())
			res := pollMerge(t, earlyClosePoller(eng, openIssueSlicePR(tc.closing...)))
			if got := earlyCloseNotes(res); len(got) != 0 {
				t.Fatalf("early-close notes = %q", got)
			}
		})
	}
}

func TestPollDoesNotReportTheLastOpenSliceClosingTheSourceIssue(t *testing.T) {
	eng := twoSliceIssueItem(t, store.NewMemory())
	r, err := eng.DropSlice(t.Context(), "pat", "", "I1.2", "not needed")
	must(t, r, err)
	res := pollMerge(t, earlyClosePoller(eng, openIssueSlicePR("acme/app#12")))
	if got := earlyCloseNotes(res); len(got) != 0 {
		t.Fatalf("early-close notes = %q", got)
	}
}

func TestPollDoesNotReportAClosedPRClosingTheSourceIssue(t *testing.T) {
	eng := twoSliceIssueItem(t, store.NewMemory())
	snap := openIssueSlicePR("acme/app#12")
	snap.State = github.PRClosed
	res := pollMerge(t, earlyClosePoller(eng, snap))
	if got := earlyCloseNotes(res); len(got) != 0 {
		t.Fatalf("early-close notes = %q", got)
	}
}

func TestEarlyCloseReportRecordsNothingAndReplaysToTheSameState(t *testing.T) {
	memory := store.NewMemory()
	eng := twoSliceIssueItem(t, memory)
	poller := earlyClosePoller(eng, openIssueSlicePR("acme/app#12"))
	pollMerge(t, poller)
	before := eng.EventsAfter(0, 0)
	res := pollMerge(t, poller)
	if len(earlyCloseNotes(res)) != 1 || len(res.Recorded) != 0 {
		t.Fatalf("repeat poll recorded %v, notes %v", res.Recorded, res.Notes)
	}
	if after := eng.EventsAfter(0, 0); len(after) != len(before) {
		t.Fatalf("the report added %d events", len(after)-len(before))
	}
	replayed, err := flow.NewEngine(t.Context(), eng.Config(), memory, nil)
	if err != nil {
		t.Fatal(err)
	}
	var live, again map[string]any
	snapshot := func(e *flow.Engine) map[string]any {
		out := map[string]any{}
		e.View(func(s *flow.State) {
			for id, sl := range s.Slices {
				out["slice "+id] = *sl
			}
			for id, it := range s.Items {
				out["item "+id] = *it
			}
		})
		return out
	}
	live, again = snapshot(eng), snapshot(replayed)
	if !reflect.DeepEqual(live, again) {
		t.Fatalf("replay diverged:\n got %+v\nwant %+v", again, live)
	}
}
