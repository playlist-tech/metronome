package github_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

// pollerResolved puts a thread on the PR that Metronome replied to and resolved
// (as resolver), followed by one later comment from the given author.
func (test *commandPoll) pollerResolved(resolver string, later github.Author) {
	test.t.Helper()
	test.clock = test.clock.Add(10 * time.Minute)
	at := test.clock
	test.reviews.activity.Threads = []github.Thread{{ID: "T1", Path: "app.go", Line: 12, Resolved: true, ResolvedBy: resolver, Comments: []github.Comment{
		{ID: "C1", URL: "https://example.com/C1", Author: github.Author{Login: "sam", Person: true}, Body: "Please add a test", CreatedAt: at.Add(-3 * time.Minute)},
		{ID: "C2", URL: "https://example.com/C2", Author: github.Author{Login: "example", Bot: true}, Body: "Added.\n<!-- metronome:reply r1 C1 -->", CreatedAt: at.Add(-2 * time.Minute)},
		{ID: "C3", URL: "https://example.com/C3", Author: later, Body: "That does not fix it", CreatedAt: at.Add(-time.Minute)},
	}}}
}

// quietReplies is a review setting with no quiet period and the given review.resolved_replies mode.
func quietReplies(mode string) flow.PartialReviewSettings {
	return flow.PartialReviewSettings{QuietSeconds: new(0), ResolvedReplies: &mode}
}

func (test *commandPoll) rawPoll() github.PollResult {
	test.t.Helper()
	result, err := test.poller.Once(test.t.Context())
	if err != nil {
		test.t.Fatal(result, err)
	}
	return result
}

func resultRecorded(result github.PollResult, event string) bool {
	return slices.ContainsFunc(result.Recorded, func(a github.Action) bool { return a.Event == event })
}

func TestPollReopensPollerResolvedThreadOnTrustedPushback(t *testing.T) {
	test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
	test.pollerResolved("example[bot]", github.Author{Login: "sam", Person: true})
	result := test.rawPoll()
	if !resultRecorded(result, "review-thread-reopened") || len(result.Errors) != 0 || test.reviews.unresolutions != 1 {
		t.Fatalf("result %+v, unresolutions %d", result, test.reviews.unresolutions)
	}
	if got := slice(t, test.engine).ThreadReopens["T1"]; got.Count != 1 || got.CommentID != "C3" {
		t.Fatalf("reopen state %+v", got)
	}
	if test.reviews.activity.Threads[0].Resolved {
		t.Fatal("thread still resolved on GitHub")
	}
	before := test.engine.LastSeq()
	test.clock = test.clock.Add(time.Minute)
	result = test.rawPoll()
	if got := slice(t, test.engine).ThreadReopens["T1"].Count; got != 1 {
		t.Fatalf("a second poll recounted the reopening: %d (seq %d to %d)", got, before, test.engine.LastSeq())
	}
}

// Only the resolver's own identity decides whether it is the poller: a resolver GitHub
// types as Bot, or one with no reported type whose login ends in [bot], matches the app's
// viewer login with or without the suffix. A User-typed resolver whose login equals the
// app's slug is a person, so its resolution is respected.
func TestPollReopensThreadResolvedByTheAppByResolverIdentity(t *testing.T) {
	for name, tc := range map[string]struct{ resolver, kind string }{
		"bot type, plain slug":     {"example", "Bot"},
		"bot type, suffixed login": {"example[bot]", "Bot"},
		"no type, suffixed login":  {"example[bot]", ""},
	} {
		t.Run(name, func(t *testing.T) {
			test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
			test.pollerResolved(tc.resolver, github.Author{Login: "sam", Person: true})
			test.reviews.activity.Threads[0].ResolverType = tc.kind
			result := test.rawPoll()
			if !resultRecorded(result, "review-thread-reopened") || len(result.Errors) != 0 || test.reviews.unresolutions != 1 {
				t.Fatalf("result %+v, unresolutions %d", result, test.reviews.unresolutions)
			}
			if got := slice(t, test.engine).ThreadReopens["T1"]; got.Count != 1 || got.CommentID != "C3" {
				t.Fatalf("reopen state %+v", got)
			}
		})
	}
	for name, kind := range map[string]string{"user type": "User", "no type": ""} {
		t.Run("person named like the app, "+name, func(t *testing.T) {
			test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
			test.pollerResolved("example", github.Author{Login: "sam", Person: true})
			test.reviews.activity.Threads[0].ResolverType = kind
			result := test.rawPoll()
			if resultRecorded(result, "review-thread-reopened") || test.reviews.unresolutions != 0 || len(slice(t, test.engine).ThreadReopens) != 0 {
				t.Fatalf("a person's resolution was taken for the poller's: %+v", result)
			}
		})
	}
	test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
	test.pollerResolved("example", github.Author{Login: "stranger-bot", Bot: true})
	test.reviews.activity.Threads[0].ResolverType = "Bot"
	if result := test.rawPoll(); resultRecorded(result, "review-thread-reopened") || test.reviews.unresolutions != 0 {
		t.Fatalf("an untrusted later comment reopened the thread: %+v", result)
	}
}

func TestPollLeavesOtherResolutionsAnswered(t *testing.T) {
	for name, tc := range map[string]struct {
		resolver string
		later    github.Author
		note     bool
	}{
		"a person resolved it":             {"lee", github.Author{Login: "sam", Person: true}, false},
		"the reviewer resolved it":         {"sam", github.Author{Login: "sam", Person: true}, false},
		"untrusted later comment":          {"example[bot]", github.Author{Login: "stranger-bot", Bot: true}, false},
		"resolver unreadable, fail closed": {"", github.Author{Login: "sam", Person: true}, true},
	} {
		t.Run(name, func(t *testing.T) {
			test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
			test.pollerResolved(tc.resolver, tc.later)
			result := test.rawPoll()
			if resultRecorded(result, "review-thread-reopened") || test.reviews.unresolutions != 0 || len(slice(t, test.engine).ThreadReopens) != 0 {
				t.Fatalf("thread was reopened: %+v", result)
			}
			if sl := slice(t, test.engine); sl.Rework || resultRecorded(result, "review-rework") {
				t.Fatalf("rework started: %+v", result)
			}
			if noted := strings.Contains(strings.Join(result.Notes, "\n"), "resolver of review thread T1 could not be read"); noted != tc.note {
				t.Fatalf("poll-health note = %v, want %v: %v", noted, tc.note, result.Notes)
			}
		})
	}
}

func TestPollFailedUnresolveIsReportedAndRetried(t *testing.T) {
	test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
	test.pollerResolved("example[bot]", github.Author{Login: "sam", Person: true})
	test.reviews.unresolveErr = errors.New("write refused")
	result := test.rawPoll()
	if len(result.Errors) == 0 || !strings.Contains(strings.Join(result.Errors, "\n"), "reopening review thread T1") {
		t.Fatalf("failed write not reported: %+v", result)
	}
	if !resultRecorded(result, "review-thread-reopened") || slice(t, test.engine).ThreadReopens["T1"].Count != 1 {
		t.Fatalf("the decision waited on the write: %+v", result)
	}
	test.reviews.unresolveErr = nil
	result = test.rawPoll()
	if len(result.Errors) != 0 || test.reviews.unresolutions != 1 || test.reviews.activity.Threads[0].Resolved {
		t.Fatalf("not retried: %+v, unresolutions %d", result, test.reviews.unresolutions)
	}
	if got := slice(t, test.engine).ThreadReopens["T1"].Count; got != 1 {
		t.Fatalf("retry recounted the reopening: %d", got)
	}
}

// resolvedAfterRework drives a slice through a trusted thread, a rework, and an
// addressed reply the poller posts and resolves. An unset review.resolved_replies
// runs under poller.
func resolvedAfterRework(t *testing.T, review flow.PartialReviewSettings) *commandPoll {
	t.Helper()
	if review.ResolvedReplies == nil {
		// These tests drive the reopening path, which only review.resolved_replies poller or any turns on.
		review.ResolvedReplies = new(flow.ResolvedRepliesPoller)
	}
	poll := newCommandPollWithReviewDefaults(t, true, review)
	poll.clock = poll.clock.Add(time.Minute)
	poll.reviews.activity.Threads = []github.Thread{{ID: "TP", Path: "app.go", Line: 1, Comments: []github.Comment{{ID: "CP", Author: github.Author{Login: "pat", Person: true}, Body: "Add tests", URL: "https://example.com/CP", CreatedAt: poll.clock}}}}
	poll.clock = poll.clock.Add(11 * time.Minute)
	if events := pollOnce(t, poll); !slices.Contains(events, "review-rework") {
		t.Fatalf("no rework: %v", events)
	}
	poll.settleAddressed()
	return poll
}

func (test *commandPoll) settleAddressed() {
	test.t.Helper()
	test.submit(test.claim(), flow.ReviewReply{Comment: "TP", Addressed: true})
	test.snap.HeadSHA += "x"
	for range 3 {
		if len(slice(test.t, test.engine).PendingReplies) == 0 {
			break
		}
		pollOnce(test.t, test)
	}
	if thread := test.reviews.activity.Threads[0]; !thread.Resolved || thread.ResolvedBy != test.reviews.activity.Viewer {
		test.t.Fatalf("the poller did not resolve the thread: %+v", thread)
	}
}

func (test *commandPoll) pushback(id string, author github.Author) {
	test.clock = test.clock.Add(time.Minute)
	thread := &test.reviews.activity.Threads[0]
	thread.Comments = append(thread.Comments, github.Comment{ID: id, Author: author, Body: "Still failing", URL: "https://example.com/" + id, CreatedAt: test.clock})
	test.clock = test.clock.Add(11 * time.Minute)
}

func TestPollReviewerPushbackAfterPollerResolutionStartsRework(t *testing.T) {
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{})
	poll.pushback("CX", github.Author{Login: "other[bot]", Bot: true})
	if events := pollOnce(t, poll); slices.Contains(events, "review-rework") || slices.Contains(events, "review-thread-reopened") {
		t.Fatalf("an untrusted reply reopened the resolved thread: %v", events)
	}
	poll.pushback("CT", github.Author{Login: "sam", Person: true})
	events := pollOnce(t, poll)
	if !slices.Contains(events, "review-thread-reopened") || !slices.Contains(events, "review-rework") {
		t.Fatalf("a trusted reply on the resolved thread was ignored: %v", events)
	}
	if got := reviewCommentIDs(slice(t, poll.engine)); !slices.Equal(got, []string{"TP"}) {
		t.Fatalf("rework brief %v, want the reopened thread", got)
	}
	if poll.reviews.unresolutions != 1 || poll.reviews.activity.Threads[0].Resolved {
		t.Fatalf("thread not reopened on GitHub: %d", poll.reviews.unresolutions)
	}
}

func TestPollReopenCapStopsReworkAndAsksTheOwnerOnce(t *testing.T) {
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{})
	person := github.Author{Login: "sam", Person: true}
	for round := 1; round <= flow.DefaultReopenCap; round++ {
		poll.pushback("CT"+string(rune('0'+round)), person)
		var seen []string
		for range 3 {
			seen = append(seen, pollOnce(t, poll)...)
			if slices.Contains(seen, "review-rework") {
				break
			}
		}
		if !slices.Contains(seen, "review-rework") {
			t.Fatalf("round %d: no rework: %v", round, seen)
		}
		poll.settleAddressed()
	}
	if got := slice(t, poll.engine).ThreadReopens["TP"].Count; got != flow.DefaultReopenCap {
		t.Fatalf("reopen count %d", got)
	}
	poll.pushback("CTX", person)
	var asked []string
	for range 3 {
		events := pollOnce(t, poll)
		if slices.Contains(events, "review-rework") {
			t.Fatalf("rework started past the cap: %v", events)
		}
		asked = append(asked, events...)
	}
	if poll.reviews.unresolutions != flow.DefaultReopenCap || !poll.reviews.activity.Threads[0].Resolved {
		t.Fatalf("a capped thread was reopened on GitHub: %d", poll.reviews.unresolutions)
	}
	flagID := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID
	asks := 0
	poll.eng().View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Ask == flow.AskDecide && strings.Contains(f.Question, "Review thread TP") {
				asks++
			}
		}
	})
	if flagID == "" || asks != 1 {
		t.Fatalf("want exactly one owner ask: flag %q, %d asks, events %v", flagID, asks, asked)
	}
	poll.eng().View(func(s *flow.State) {
		f := s.Flags[flagID]
		if f == nil || f.Closed || f.Ask != flow.AskDecide || !strings.Contains(f.Question, "TP") || !strings.Contains(f.Question, "2 times") {
			t.Fatalf("flag %+v", f)
		}
	})
	poll.reviews.activity.Threads[0].ResolvedBy = "lee"
	pollOnce(t, poll)
	poll.eng().View(func(s *flow.State) {
		if !s.Flags[flagID].Closed {
			t.Fatal("ask not cleared when a person resolved the thread")
		}
	})
}

func (test *commandPoll) eng() *flow.Engine { return test.engine }

// atCap drives a slice until thread TP has used its reopenings and the owner ask
// for one further pushback is open.
func atCap(t *testing.T) (*commandPoll, string) {
	t.Helper()
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{})
	person := github.Author{Login: "sam", Person: true}
	for round := 1; round <= flow.DefaultReopenCap; round++ {
		poll.pushback("CT"+string(rune('0'+round)), person)
		var seen []string
		for range 3 {
			seen = append(seen, pollOnce(t, poll)...)
			if slices.Contains(seen, "review-rework") {
				break
			}
		}
		poll.settleAddressed()
	}
	poll.pushback("CTX", person)
	for range 3 {
		pollOnce(t, poll)
	}
	flagID := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID
	if flagID == "" {
		t.Fatal("no cap ask")
	}
	return poll, flagID
}

func TestPollUnreadableResolverNeitherRaisesNorClearsTheCapAsk(t *testing.T) {
	poll, flagID := atCap(t)
	poll.reviews.activity.Threads[0].ResolvedBy = ""
	before := poll.engine.LastSeq()
	for range 3 {
		pollOnce(t, poll)
	}
	if got := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID; got != flagID {
		t.Fatalf("ask flag %q, want %q", got, flagID)
	}
	poll.eng().View(func(s *flow.State) {
		if f := s.Flags[flagID]; f == nil || f.Closed {
			t.Fatalf("an unreadable resolver closed the ask: %+v", f)
		}
	})
	if after := poll.engine.LastSeq(); after != before {
		t.Fatalf("an unreadable resolver recorded events: seq %d to %d", before, after)
	}
}

func TestPollClearsTheCapAskOnceWhenSomeoneElseResolves(t *testing.T) {
	poll, flagID := atCap(t)
	poll.reviews.activity.Threads[0].ResolvedBy = "lee"
	pollOnce(t, poll)
	poll.eng().View(func(s *flow.State) {
		if !s.Flags[flagID].Closed {
			t.Fatal("ask not cleared")
		}
	})
	if got := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID; got != "" {
		t.Fatalf("cleared ask still recorded: %q", got)
	}
	before := poll.engine.LastSeq()
	for range 3 {
		pollOnce(t, poll)
	}
	if after := poll.engine.LastSeq(); after != before {
		t.Fatalf("the clear was sent again: seq %d to %d", before, after)
	}
}

func TestPollFailedUnresolveOnTheLastReopeningStillStartsRework(t *testing.T) {
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{ReopenCap: new(1)})
	poll.pushback("CT1", github.Author{Login: "sam", Person: true})
	poll.reviews.unresolveErr = errors.New("write refused")
	var recorded, errs []string
	for range 3 {
		result, err := poll.poller.Once(t.Context())
		if err != nil {
			t.Fatal(result, err)
		}
		for _, action := range result.Recorded {
			recorded = append(recorded, action.Event)
		}
		errs = append(errs, result.Errors...)
	}
	if got := slice(t, poll.engine).ThreadReopens["TP"]; got.Count != 1 || got.CommentID != "CT1" {
		t.Fatalf("reopening not recorded: %+v", got)
	}
	if !slices.Contains(recorded, "review-rework") {
		t.Fatalf("the failed write held back rework: %v", recorded)
	}
	if !strings.Contains(strings.Join(errs, "\n"), "reopening review thread TP") {
		t.Fatalf("no poll-health note for the failed write: %v", errs)
	}
	if !poll.reviews.activity.Threads[0].Resolved || poll.reviews.unresolutions != 0 {
		t.Fatal("the write should still be failing")
	}
}

func TestPollRaisesANewCapAskWhenTheThreadIsReopenedPastTheCapAfterAClear(t *testing.T) {
	poll, first := atCap(t)
	poll.reviews.activity.Threads[0].ResolvedBy = "lee"
	pollOnce(t, poll)
	if got := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID; got != "" {
		t.Fatalf("cleared ask still recorded: %q", got)
	}
	// Metronome answers and resolves the thread again, and the reviewer disputes it once more.
	thread := &poll.reviews.activity.Threads[0]
	poll.clock = poll.clock.Add(time.Minute)
	thread.Comments = append(thread.Comments, github.Comment{ID: "CR", Author: github.Author{Login: "example", Bot: true}, Body: "Added.\n<!-- metronome:reply r9 CTX -->", URL: "https://example.com/CR", CreatedAt: poll.clock})
	thread.Resolved, thread.ResolvedBy = true, poll.reviews.activity.Viewer
	poll.pushback("CTY", github.Author{Login: "sam", Person: true})
	for range 3 {
		if events := pollOnce(t, poll); slices.Contains(events, "review-rework") {
			t.Fatalf("rework started past the cap: %v", events)
		}
	}
	second := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID
	if second == "" || second == first {
		t.Fatalf("no new cap ask after the first was cleared: first %q, now %q", first, second)
	}
	open := 0
	poll.eng().View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Ask == flow.AskDecide && !f.Closed && strings.Contains(f.Question, "Review thread TP") {
				open++
			}
		}
		if !s.Flags[first].Closed {
			t.Fatal("the first ask was not closed")
		}
	})
	if open != 1 {
		t.Fatalf("%d open cap asks, want 1", open)
	}
}

// approveCurrentHead records an approval on the PR head and polls until the slice is approved.
func (test *commandPoll) approveCurrentHead() {
	test.t.Helper()
	test.clock = test.clock.Add(time.Minute)
	test.snap.HeadChecks = github.ChecksSuccess
	test.snap.Reviews = []github.Review{{ID: "approved", Author: "rev", State: github.ReviewApproved, CommitSHA: test.snap.HeadSHA, SubmittedAt: test.clock}}
	for range 4 {
		pollOnce(test.t, test)
		if slice(test.t, test.engine).Status == flow.SliceApproved {
			return
		}
	}
	test.t.Fatalf("slice not approved: %s", slice(test.t, test.engine).Status)
}

func TestPollApprovedSliceCountsPushbackOnPollerResolvedThread(t *testing.T) {
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{})
	poll.approveCurrentHead()
	poll.pushback("CT1", github.Author{Login: "sam", Person: true})
	var seen []string
	for range 3 {
		seen = append(seen, pollOnce(t, poll)...)
	}
	if got := slice(t, poll.engine).ThreadReopens["TP"]; got.Count != 1 || got.CommentID != "CT1" {
		t.Fatalf("reopening on an approved slice not counted: %+v (events %v)", got, seen)
	}
	if poll.reviews.unresolutions != 1 || poll.reviews.activity.Threads[0].Resolved {
		t.Fatalf("thread not reopened on GitHub: %d", poll.reviews.unresolutions)
	}
}

func TestPollApprovedSliceAtTheCapAsksTheOwner(t *testing.T) {
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{ReopenCap: new(1)})
	person := github.Author{Login: "sam", Person: true}
	poll.pushback("CT1", person)
	var seen []string
	for range 3 {
		seen = append(seen, pollOnce(t, poll)...)
		if slices.Contains(seen, "review-rework") {
			break
		}
	}
	if !slices.Contains(seen, "review-rework") {
		t.Fatalf("no rework: %v", seen)
	}
	poll.settleAddressed()
	poll.approveCurrentHead()
	poll.pushback("CTX", person)
	for range 3 {
		if events := pollOnce(t, poll); slices.Contains(events, "review-rework") {
			t.Fatalf("rework started past the cap: %v", events)
		}
	}
	flagID := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID
	if flagID == "" {
		t.Fatal("an approved slice with capped pushback raised no owner ask")
	}
	poll.eng().View(func(s *flow.State) {
		if f := s.Flags[flagID]; f == nil || f.Closed || f.Ask != flow.AskDecide {
			t.Fatalf("flag %+v", f)
		}
	})
	if poll.reviews.unresolutions != 1 || !poll.reviews.activity.Threads[0].Resolved {
		t.Fatalf("a capped thread was reopened on GitHub: %d", poll.reviews.unresolutions)
	}
}

func TestPollAnsweredCapAskIsNotSentAgainForTheSamePushback(t *testing.T) {
	poll, first := atCap(t)
	var owner string
	poll.eng().View(func(s *flow.State) { owner = s.Flags[first].Owner })
	if _, err := poll.engine.ResolveFlag(t.Context(), owner, "", first, "leave it as is"); err != nil {
		t.Fatal(err)
	}
	if got := slice(t, poll.engine).ThreadReopens["TP"]; got.AskFlagID != "" || got.AskCommentID != "CTX" {
		t.Fatalf("answered ask state %+v, want the ask cleared and CTX remembered", got)
	}
	posts := 0
	poll.before = func(request *http.Request) {
		if request.URL.Path == "/v1/github/review-thread-reopened" {
			posts++
		}
	}
	for range 3 {
		pollOnce(t, poll)
	}
	if posts != 0 {
		t.Fatalf("the answered cap ask for CTX was sent %d more times", posts)
	}
	if got := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID; got != "" {
		t.Fatalf("a new ask was raised for the already covered pushback: %q", got)
	}
	// Metronome answers the thread again and the reviewer disputes it once more: that is a new ask.
	thread := &poll.reviews.activity.Threads[0]
	poll.clock = poll.clock.Add(time.Minute)
	thread.Comments = append(thread.Comments, github.Comment{ID: "CR", Author: github.Author{Login: "example", Bot: true}, Body: "Kept as is.\n<!-- metronome:reply r9 CTX -->", URL: "https://example.com/CR", CreatedAt: poll.clock})
	poll.pushback("CTY", github.Author{Login: "sam", Person: true})
	for range 3 {
		pollOnce(t, poll)
	}
	got := slice(t, poll.engine).ThreadReopens["TP"]
	if got.AskFlagID == "" || got.AskFlagID == first || got.AskCommentID != "CTY" {
		t.Fatalf("a new pushback raised no fresh ask: %+v", got)
	}
}
