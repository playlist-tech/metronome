package github_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
	"github.com/jystringfellow/metronome/internal/githubapp"
)

const branchRefPath = "repos/acme/app/git/ref/heads/metronome/I1.1"

var branchRefFound = []byte(`{"ref":"refs/heads/metronome/I1.1","object":{"sha":"` + strings.Repeat("a", 40) + `"}}`)

type branchFake struct {
	ref       func() ([]byte, error)
	closed    func() ([]byte, error)
	refReads  int
	prListing string
}

func (f *branchFake) gh(t *testing.T) github.GH {
	return github.GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "api" && len(args) == 2 && args[1] == branchRefPath {
			f.refReads++
			return f.ref()
		}
		if args[0] == "api" && len(args) == 3 && args[1] == "--paginate" && strings.HasPrefix(args[2], "repos/acme/app/pulls?") {
			if strings.Contains(args[2], "state=closed") {
				return f.closed()
			}
			return []byte(f.prListing), nil
		}
		t.Fatalf("unexpected GitHub command: %v", args)
		return nil, nil
	}}
}

func notFound() ([]byte, error) { return nil, errors.New("gh: Not Found (HTTP 404)") }
func noClosedPRs() ([]byte, error) {
	return []byte(`[]`), nil
}

func TestSubmittedBranchReadOutcomes(t *testing.T) {
	closedPR := func() ([]byte, error) {
		return []byte(`[{"number":6,"state":"closed","merged_at":"2026-11-01T00:00:00Z","head":{"ref":"metronome/I1.1","repo":{"full_name":"acme/app"}}}]`), nil
	}
	otherRepoPR := func() ([]byte, error) {
		return []byte(`[{"number":6,"state":"closed","head":{"ref":"metronome/I1.1","repo":{"full_name":"example/app"}}}]`), nil
	}
	for _, test := range []struct {
		name     string
		ref      func() ([]byte, error)
		closed   func() ([]byte, error)
		want     github.BranchPresence
		wantErr  bool
		terminal bool
	}{
		{"present", func() ([]byte, error) { return branchRefFound, nil }, nil, github.BranchPresent, false, false},
		{"missing", notFound, noClosedPRs, github.BranchMissing, false, false},
		{"missing beside another repository's PR", notFound, otherRepoPR, github.BranchMissing, false, false},
		{"deleted after its PR closed", notFound, closedPR, github.BranchUnknown, true, true},
		{"provider error", func() ([]byte, error) { return nil, errors.New("gh: Server Error (HTTP 502)") }, nil, github.BranchUnknown, true, false},
		{"rate limited", func() ([]byte, error) { return nil, errors.New("gh: API rate limit exceeded (HTTP 403)") }, nil, github.BranchUnknown, true, false},
		{"rate limited 404 wording", func() ([]byte, error) { return nil, errors.New("gh: secondary rate limit (HTTP 404)") }, nil, github.BranchUnknown, true, false},
		{"not installed", func() ([]byte, error) { return nil, &githubapp.NotInstalledError{Owner: "acme"} }, nil, github.BranchUnknown, true, false},
		{"unreadable repository", notFound, notFound, github.BranchUnknown, true, false},
		{"ref without a SHA", func() ([]byte, error) { return []byte(`{"object":{}}`), nil }, nil, github.BranchUnknown, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &branchFake{ref: test.ref, closed: test.closed}
			got, err := fake.gh(t).SubmittedBranch(t.Context(), "acme/app", "metronome/I1.1", github.BranchPRScope{})
			var terminal *github.TerminalBranchPRError
			if got != test.want || (err != nil) != test.wantErr || errors.As(err, &terminal) != test.terminal {
				t.Fatalf("SubmittedBranch = %q, %v", got, err)
			}
		})
	}
}

func TestSubmittedBranchCountsOnlyThisSubmissionsClosedPRAsTerminal(t *testing.T) {
	claimed := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	head := strings.Repeat("b", 40)
	scope := github.BranchPRScope{Since: claimed, Head: head}
	pr := func(fields, sha string) func() ([]byte, error) {
		return func() ([]byte, error) {
			return []byte(`[{"number":6,"state":"closed",` + fields + `"head":{"ref":"metronome/I1.1","sha":"` + sha + `","repo":{"full_name":"acme/app"}}}]`), nil
		}
	}
	for _, test := range []struct {
		name     string
		closed   func() ([]byte, error)
		want     github.BranchPresence
		terminal bool
	}{
		{"merged after the claim at the submitted head", pr(`"merged_at":"2026-12-01T10:00:00Z","closed_at":"2026-12-01T10:00:00Z",`, head), github.BranchUnknown, true},
		{"closed unmerged after the claim at the submitted head", pr(`"closed_at":"2026-12-01T10:00:00Z",`, head), github.BranchUnknown, true},
		{"reused name merged before the claim", pr(`"merged_at":"2026-11-01T00:00:00Z","closed_at":"2026-11-01T00:00:00Z",`, head), github.BranchMissing, false},
		{"reused name closed unmerged before the claim", pr(`"closed_at":"2026-11-01T00:00:00Z",`, head), github.BranchMissing, false},
		{"reused name with another head", pr(`"merged_at":"2026-12-01T10:00:00Z","closed_at":"2026-12-01T10:00:00Z",`, strings.Repeat("c", 40)), github.BranchMissing, false},
		{"closed with no close time", pr(``, head), github.BranchMissing, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &branchFake{ref: notFound, closed: test.closed}
			got, err := fake.gh(t).SubmittedBranch(t.Context(), "acme/app", "metronome/I1.1", scope)
			var terminal *github.TerminalBranchPRError
			if got != test.want || errors.As(err, &terminal) != test.terminal || (err != nil) != test.terminal {
				t.Fatalf("SubmittedBranch = %q, %v", got, err)
			}
		})
	}
}

type branchPoll struct {
	eng       *flow.Engine
	fake      *branchFake
	poller    github.Poller
	transport *countingTransport
	now       time.Time
}

func newBranchPoll(t *testing.T) *branchPoll {
	t.Helper()
	bp := &branchPoll{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), fake: &branchFake{ref: notFound, closed: noClosedPRs, prListing: `[]`}}
	clock := func() time.Time { return bp.now }
	cfg := flow.DefaultConfig()
	cfg.Operators = []string{"operator"}
	bp.eng = discoveryEngineWithConfig(t, cfg, clock, flow.SliceSpec{Title: "Example", Repo: "acme/app"})
	bp.transport = &countingTransport{handlerTransport: handlerTransport{api.Handler(bp.eng)}}
	bp.poller = github.Poller{Client: &api.Client{BaseURL: "http://example.com", Actor: "github", HTTP: &http.Client{Transport: bp.transport}},
		Source: bp.fake.gh(t), Now: clock}
	return bp
}

func (bp *branchPoll) poll(t *testing.T) github.PollResult {
	t.Helper()
	res, err := bp.poller.Once(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (bp *branchPoll) openAsks() []flow.Flag {
	var open []flow.Flag
	bp.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1.1" && f.Ask == flow.AskDecide {
				open = append(open, *f)
			}
		}
	})
	return open
}

func TestPollAsksOnceWhenSubmittedBranchStaysMissing(t *testing.T) {
	bp := newBranchPoll(t)
	res := bp.poll(t)
	if len(res.Recorded) != 1 || res.Recorded[0].Event != "submitted-branch" || slice(t, bp.eng).BranchMissing == nil || len(bp.openAsks()) != 0 {
		t.Fatalf("first missing read: %+v %+v", res, slice(t, bp.eng).BranchMissing)
	}
	bp.now = bp.now.Add(10 * time.Minute)
	res = pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "grace") {
		t.Fatalf("within grace: %v", res.Notes)
	}
	bp.now = bp.now.Add(5 * time.Minute)
	bp.poll(t)
	asks := bp.openAsks()
	if len(asks) != 1 || !strings.Contains(asks[0].Question, "I1.1") || !strings.Contains(asks[0].Question, "acme/app") || !strings.Contains(asks[0].Question, "metronome/I1.1") {
		t.Fatalf("want one ask naming the slice, repository and branch, got %+v", asks)
	}
	for range 3 {
		bp.now = bp.now.Add(time.Hour)
		pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
	}
	if len(bp.openAsks()) != 1 {
		t.Fatalf("repeated rounds raised more asks: %+v", bp.openAsks())
	}
	bp.fake.ref = func() ([]byte, error) { return branchRefFound, nil }
	bp.poll(t)
	if len(bp.openAsks()) != 0 || slice(t, bp.eng).BranchMissing != nil {
		t.Fatalf("ask not closed when the branch reappeared: %+v", bp.openAsks())
	}
	pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
}

func TestPollRecordsNothingWhenBranchReadIsUnknown(t *testing.T) {
	for name, ref := range map[string]func() ([]byte, error){
		"provider error": func() ([]byte, error) { return nil, errors.New("gh: Server Error (HTTP 502)") },
		"rate limit":     func() ([]byte, error) { return nil, errors.New("gh: API rate limit exceeded (HTTP 403)") },
		"not installed":  func() ([]byte, error) { return nil, &githubapp.NotInstalledError{Owner: "acme"} },
	} {
		t.Run(name, func(t *testing.T) {
			bp := newBranchPoll(t)
			bp.fake.ref = ref
			for range 3 {
				res := pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
				if len(res.Notes)+len(res.Errors) == 0 {
					t.Fatal("unknown read was not reported")
				}
				bp.now = bp.now.Add(time.Hour)
			}
			if slice(t, bp.eng).BranchMissing != nil || len(bp.openAsks()) != 0 {
				t.Fatal("unknown read recorded a marker or an ask")
			}
		})
	}
	bp := newBranchPoll(t)
	bp.fake.closed = notFound
	pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
}

func TestPollRaisesNothingForBranchDeletedAfterItsPRClosed(t *testing.T) {
	bp := newBranchPoll(t)
	bp.fake.closed = func() ([]byte, error) {
		return []byte(`[{"number":6,"state":"closed","closed_at":"2026-12-01T09:30:00Z","head":{"ref":"metronome/I1.1","repo":{"full_name":"acme/app"}}}]`), nil
	}
	for range 3 {
		res := pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
		if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "acme/app#6") {
			t.Fatalf("notes = %v", res.Notes)
		}
		bp.now = bp.now.Add(time.Hour)
	}
}

func TestPollAsksAboutMissingBranchDespiteAnEarlierPROnTheReusedName(t *testing.T) {
	bp := newBranchPoll(t)
	bp.fake.closed = func() ([]byte, error) {
		return []byte(`[{"number":6,"state":"closed","merged_at":"2026-11-01T00:00:00Z","closed_at":"2026-11-01T00:00:00Z","head":{"ref":"metronome/I1.1","repo":{"full_name":"acme/app"}}}]`), nil
	}
	bp.poll(t)
	if slice(t, bp.eng).BranchMissing == nil {
		t.Fatal("a stale PR on the reused branch name kept the missing branch from being recorded")
	}
	bp.now = bp.now.Add(20 * time.Minute)
	bp.poll(t)
	if asks := bp.openAsks(); len(asks) != 1 {
		t.Fatalf("want one ask, got %+v", asks)
	}
}

func TestPollNeverReadsBranchOfSliceWithPROrMerged(t *testing.T) {
	bp := newBranchPoll(t)
	if _, err := bp.eng.PROpened(t.Context(), "github", "", "I1.1", "acme/app", 7, "abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := bp.eng.ChecksCompleted(t.Context(), "github", "", "I1.1", "abc", true); err != nil {
		t.Fatal(err)
	}
	if _, err := bp.eng.ReadyForReview(t.Context(), "github", "", "I1.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := bp.eng.PRApproved(t.Context(), "github", "", "I1.1", "abc", "rev"); err != nil {
		t.Fatal(err)
	}
	if _, err := bp.eng.PRMerged(t.Context(), "github", "", "I1.1", "rev"); err != nil {
		t.Fatal(err)
	}
	bp.poller.Source = github.GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) > 1 && strings.Contains(strings.Join(args, " "), "git/ref") {
			t.Fatalf("branch read for a merged slice: %v", args)
		}
		return nil, errors.New("gh: Not Found (HTTP 404)")
	}}
	bp.now = bp.now.Add(time.Hour)
	bp.poll(t)
	if slice(t, bp.eng).BranchMissing != nil || len(bp.openAsks()) != 0 {
		t.Fatal("merged slice was branch-checked")
	}
}

func TestPollSkipsBranchReadWhenCheckIsOff(t *testing.T) {
	bp := newBranchPoll(t)
	off := false
	if _, err := bp.eng.SetWorkstreamBranchCheck(t.Context(), "operator", "", "default", flow.PartialBranchCheck{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
	if bp.fake.refReads != 0 {
		t.Fatalf("read the branch %d times with the check off", bp.fake.refReads)
	}
}

type readableDiscoverySource struct {
	*discoverySource
	presence github.BranchPresence
	reads    []string
}

func (source *readableDiscoverySource) SubmittedBranch(_ context.Context, repo, branch string, _ github.BranchPRScope) (github.BranchPresence, error) {
	source.reads = append(source.reads, repo+" "+branch)
	return source.presence, nil
}

func newDiscoveryBranchPoll(t *testing.T, source github.Source) *branchPoll {
	t.Helper()
	bp := &branchPoll{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return bp.now }
	bp.eng = discoveryEngineWithConfig(t, operatedConfig(), clock, flow.SliceSpec{Title: "Example", Repo: "acme/app"})
	bp.transport = &countingTransport{handlerTransport: handlerTransport{api.Handler(bp.eng)}}
	bp.poller = github.Poller{Client: &api.Client{BaseURL: "http://example.com", Actor: "github", HTTP: &http.Client{Transport: bp.transport}},
		Source: source, Now: clock, Reviews: settledReviews(&github.Snapshot{HeadSHA: "abc"})}
	return bp
}

func discoveryErrors() map[string]struct {
	err  error
	note string
} {
	return map[string]struct {
		err  error
		note string
	}{
		"reused name": {
			err:  &github.StaleBranchPRError{Repo: "acme/app", Branch: "metronome/I1.1", Stale: []github.StalePR{{Number: 7, Reason: "merged long ago"}}},
			note: "I1.1: not adopting stale merged PR acme/app#7",
		},
		"different repository": {
			err:  &github.BranchRepoMismatchError{Repo: "acme/app", Branch: "metronome/I1.1", Found: []string{"acme/renamed"}},
			note: "acme/renamed",
		},
	}
}

func hasNote(res github.PollResult, note string) bool {
	return slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, note) })
}

func TestPollAsksAboutMissingBranchWhenDiscoveryFindsAnotherPROnTheName(t *testing.T) {
	for name, tc := range discoveryErrors() {
		t.Run(name, func(t *testing.T) {
			var lookup *github.PullRequest
			source := &readableDiscoverySource{presence: github.BranchMissing, discoverySource: &discoverySource{lookup: func(_, _ string) (*github.PullRequest, error) {
				if lookup != nil {
					return lookup, nil
				}
				return nil, tc.err
			}}}
			bp := newDiscoveryBranchPoll(t, source)
			res := bp.poll(t)
			wantRecorded(t, res, "submitted-branch")
			if !hasNote(res, tc.note) || slice(t, bp.eng).BranchMissing == nil || len(bp.openAsks()) != 0 {
				t.Fatalf("first missing read: %+v %+v", res, slice(t, bp.eng).BranchMissing)
			}
			bp.now = bp.now.Add(10 * time.Minute)
			res = pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
			if !hasNote(res, tc.note) || !hasNote(res, "grace") {
				t.Fatalf("within grace: %v", res.Notes)
			}
			bp.now = bp.now.Add(5 * time.Minute)
			res = bp.poll(t)
			wantRecorded(t, res, "submitted-branch")
			asks := bp.openAsks()
			if len(asks) != 1 || !strings.Contains(asks[0].Question, "metronome/I1.1") || !hasNote(res, tc.note) {
				t.Fatalf("want one ask after the grace, got %+v (notes %v)", asks, res.Notes)
			}
			for range 3 {
				bp.now = bp.now.Add(time.Hour)
				pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
			}
			if len(bp.openAsks()) != 1 || len(source.reads) != 6 {
				t.Fatalf("repeated rounds: asks %+v, reads %v", bp.openAsks(), source.reads)
			}

			lookup = &github.PullRequest{Snapshot: github.Snapshot{Repo: "acme/app", Number: 8, HeadSHA: "abc", State: github.PROpen}}
			res = bp.poll(t)
			wantRecorded(t, res, "pr-opened")
			if _, err := bp.eng.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if after := slice(t, bp.eng); len(bp.openAsks()) != 0 || after.BranchMissing != nil || after.PR == nil || after.PR.Number != 8 || len(source.reads) != 6 {
				t.Fatalf("ask not closed when the PR appeared: asks %+v, slice %+v", bp.openAsks(), after)
			}
		})
	}
}

func TestPollClosesTheAskWhenTheBranchReappearsDespiteAnotherPROnTheName(t *testing.T) {
	for name, tc := range discoveryErrors() {
		t.Run(name, func(t *testing.T) {
			source := &readableDiscoverySource{presence: github.BranchMissing, discoverySource: &discoverySource{lookup: func(_, _ string) (*github.PullRequest, error) { return nil, tc.err }}}
			bp := newDiscoveryBranchPoll(t, source)
			bp.poll(t)
			bp.now = bp.now.Add(20 * time.Minute)
			bp.poll(t)
			if len(bp.openAsks()) != 1 {
				t.Fatalf("want one ask, got %+v", bp.openAsks())
			}
			source.presence = github.BranchPresent
			res := bp.poll(t)
			wantRecorded(t, res, "submitted-branch")
			if len(bp.openAsks()) != 0 || slice(t, bp.eng).BranchMissing != nil || !hasNote(res, tc.note) {
				t.Fatalf("ask not closed when the branch reappeared: %+v %v", bp.openAsks(), res.Notes)
			}
			pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
		})
	}
}

func TestPollRaisesNoAskWhenTheBranchExistsDespiteAnotherPROnTheName(t *testing.T) {
	for name, tc := range discoveryErrors() {
		t.Run(name, func(t *testing.T) {
			source := &readableDiscoverySource{presence: github.BranchPresent, discoverySource: &discoverySource{lookup: func(_, _ string) (*github.PullRequest, error) { return nil, tc.err }}}
			bp := newDiscoveryBranchPoll(t, source)
			before := slice(t, bp.eng)
			for range 3 {
				res := pollWithoutWrites(t, bp.eng, bp.transport, func() github.PollResult { return bp.poll(t) })
				if len(res.Errors) != 0 || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], tc.note) {
					t.Fatalf("notes %v, errors %v", res.Notes, res.Errors)
				}
				bp.now = bp.now.Add(time.Hour)
			}
			if after := slice(t, bp.eng); after.BranchMissing != nil || len(bp.openAsks()) != 0 || !reflect.DeepEqual(after, before) || len(source.reads) != 3 {
				t.Fatalf("present branch: asks %+v, slice %+v, reads %v", bp.openAsks(), after, source.reads)
			}
		})
	}
}
