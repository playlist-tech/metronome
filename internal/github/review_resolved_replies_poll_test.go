package github_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

// assertNothingReopened checks that no part of reopening fired: the thread stays resolved
// on GitHub, no review_thread_reopened event or reopen count is recorded, no rework
// starts and no decide ask is raised.
func assertNothingReopened(t *testing.T, poll *commandPoll, events []string) {
	t.Helper()
	if slices.Contains(events, "review-thread-reopened") || slices.Contains(events, "review-rework") {
		t.Fatalf("pushback on a resolved thread started something: %v", events)
	}
	if poll.reviews.unresolutions != 0 || !poll.reviews.activity.Threads[0].Resolved {
		t.Fatalf("a resolved thread was unresolved on GitHub: %d", poll.reviews.unresolutions)
	}
	sl := slice(t, poll.engine)
	if len(sl.ThreadReopens) != 0 || sl.Rework {
		t.Fatalf("reopen state %+v, rework %v", sl.ThreadReopens, sl.Rework)
	}
	poll.engine.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Ask == flow.AskDecide && strings.Contains(f.Question, "Review thread") {
				t.Fatalf("a reopen-cap ask was raised: %+v", f)
			}
		}
	})
	for _, e := range poll.engine.EventsAfter(0, 0) {
		if e.Type == flow.EvReviewThreadReopened {
			t.Fatalf("a %s event was recorded: %+v", flow.EvReviewThreadReopened, e)
		}
	}
}

// Under review.resolved_replies ignore, the default whether unset or set explicitly, a
// trusted reviewer's later reply on a thread the poller resolved starts nothing.
func TestPollResolvedRepliesIgnoreLeavesPollerResolvedThreadsAnswered(t *testing.T) {
	for name, review := range map[string]flow.PartialReviewSettings{
		"unset":           {QuietSeconds: new(0)},
		"explicit ignore": quietReplies(flow.ResolvedRepliesIgnore),
	} {
		t.Run(name, func(t *testing.T) {
			test := newCommandPollWithReviewDefaults(t, true, review)
			test.pollerResolved("example[bot]", github.Author{Login: "sam", Person: true})
			var events []string
			for range 3 {
				for _, action := range test.rawPoll().Recorded {
					events = append(events, action.Event)
				}
			}
			assertNothingReopened(t, test, events)
		})
	}
}

// Under ignore, pushback past what would be the reopen cap, on a tracked and then an
// approved slice, still reopens nothing and asks nobody: the cap has no effect.
func TestPollResolvedRepliesIgnoreNeverCountsOrAsks(t *testing.T) {
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{ReopenCap: new(1), ResolvedReplies: new(flow.ResolvedRepliesIgnore)})
	person := github.Author{Login: "sam", Person: true}
	var events []string
	for _, id := range []string{"CT1", "CT2", "CT3"} {
		poll.pushback(id, person)
		for range 3 {
			events = append(events, pollOnce(t, poll)...)
		}
	}
	assertNothingReopened(t, poll, events)
	poll.approveCurrentHead()
	poll.pushback("CT4", person)
	for range 3 {
		events = append(events, pollOnce(t, poll)...)
	}
	assertNothingReopened(t, poll, events)
}

// Under any, a trusted reviewer's later reply reopens a thread whoever resolved it; an
// untrusted later reply still reopens nothing.
func TestPollResolvedRepliesAnyReopensWhoeverResolved(t *testing.T) {
	for name, resolver := range map[string]string{"a person": "lee", "the reviewer": "sam", "the poller": "example[bot]", "unreadable": ""} {
		t.Run(name, func(t *testing.T) {
			test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesAny))
			test.pollerResolved(resolver, github.Author{Login: "sam", Person: true})
			result := test.rawPoll()
			if !resultRecorded(result, "review-thread-reopened") || len(result.Errors) != 0 || test.reviews.unresolutions != 1 {
				t.Fatalf("result %+v, unresolutions %d", result, test.reviews.unresolutions)
			}
			if got := slice(t, test.engine).ThreadReopens["T1"]; got.Count != 1 || got.CommentID != "C3" {
				t.Fatalf("reopen state %+v", got)
			}
		})
	}
	test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesAny))
	test.pollerResolved("lee", github.Author{Login: "stranger-bot", Bot: true})
	if result := test.rawPoll(); resultRecorded(result, "review-thread-reopened") || test.reviews.unresolutions != 0 || len(slice(t, test.engine).ThreadReopens) != 0 {
		t.Fatalf("an untrusted later comment reopened the thread: %+v", result)
	}
}

// Under any, review.reopen_cap bounds reopenings of a thread a person resolved too.
func TestPollResolvedRepliesAnyHonorsTheReopenCap(t *testing.T) {
	poll := resolvedAfterRework(t, flow.PartialReviewSettings{ReopenCap: new(1), ResolvedReplies: new(flow.ResolvedRepliesAny)})
	person := github.Author{Login: "sam", Person: true}
	poll.reviews.activity.Threads[0].ResolvedBy = "lee"
	poll.pushback("CT1", person)
	var seen []string
	for range 3 {
		seen = append(seen, pollOnce(t, poll)...)
		if slices.Contains(seen, "review-rework") {
			break
		}
	}
	if !slices.Contains(seen, "review-rework") || !slices.Contains(seen, "review-thread-reopened") {
		t.Fatalf("a person-resolved thread was not reopened under any: %v", seen)
	}
	poll.settleAddressed()
	poll.reviews.activity.Threads[0].ResolvedBy = "lee"
	poll.pushback("CTX", person)
	for range 3 {
		if events := pollOnce(t, poll); slices.Contains(events, "review-rework") {
			t.Fatalf("rework started past the cap: %v", events)
		}
	}
	if poll.reviews.unresolutions != 1 || !poll.reviews.activity.Threads[0].Resolved {
		t.Fatalf("a capped thread was reopened on GitHub: %d", poll.reviews.unresolutions)
	}
	flagID := slice(t, poll.engine).ThreadReopens["TP"].AskFlagID
	if flagID == "" {
		t.Fatal("no owner ask at the cap under any")
	}
	poll.engine.View(func(s *flow.State) {
		if f := s.Flags[flagID]; f == nil || f.Closed {
			t.Fatalf("the cap ask was cleared by a person's resolution under any: %+v", f)
		}
	})
}

// The item owner's or PR author's later comment on a resolved thread answers it rather than
// disputing it, exactly as it does for readiness and triage, so under poller or any it
// neither unresolves the thread nor spends a reopening nor raises a cap ask.
func TestPollResolvedRepliesOwnerAndAuthorCommentsDoNotReopen(t *testing.T) {
	for _, mode := range []string{flow.ResolvedRepliesPoller, flow.ResolvedRepliesAny} {
		for name, later := range map[string]github.Author{"item owner": {Login: "pat", Person: true}, "PR author": {Login: "dev", Person: true}} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				test := newCommandPollWithReviewDefaults(t, true, quietReplies(mode))
				test.reviews.activity.Author = github.Author{Login: "dev", Person: true}
				test.pollerResolved("example[bot]", later)
				var events []string
				for range 3 {
					for _, action := range test.rawPoll().Recorded {
						events = append(events, action.Event)
					}
				}
				assertNothingReopened(t, test, events)
			})
		}
	}
}

// A User-typed resolver whose login is the app's bare slug is read as a person, so the
// thread stays resolved, but poll health names the shape instead of staying silent.
func TestPollNotesAUserTypedResolverNamedLikeTheAppSlug(t *testing.T) {
	test := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
	test.pollerResolved("example", github.Author{Login: "sam", Person: true})
	test.reviews.activity.Threads[0].ResolverType = "User"
	result := test.rawPoll()
	if resultRecorded(result, "review-thread-reopened") || test.reviews.unresolutions != 0 {
		t.Fatalf("a User-typed slug resolver was read as the poller: %+v", result)
	}
	if !slices.ContainsFunc(result.Notes, func(note string) bool { return strings.Contains(note, "reported as user example, the app's bare slug") }) {
		t.Fatalf("no poll-health note for the ambiguous resolver: %v", result.Notes)
	}
	other := newCommandPollWithReviewDefaults(t, true, quietReplies(flow.ResolvedRepliesPoller))
	other.pollerResolved("lee", github.Author{Login: "sam", Person: true})
	other.reviews.activity.Threads[0].ResolverType = "User"
	if result := other.rawPoll(); slices.ContainsFunc(result.Notes, func(note string) bool { return strings.Contains(note, "bare slug") }) {
		t.Fatalf("a person's resolution was noted as ambiguous: %v", result.Notes)
	}
}
