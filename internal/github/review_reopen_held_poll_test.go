package github_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

// heldPushbackRound answers and resolves thread TP while checks are pending, so the
// slice is back in PR open, then adds a trusted pushback from someone other than the PR
// author or item owner and turns checks green. The next polls propose ready for review,
// which the unanswered thread holds, and returns their events.
func (test *commandPoll) heldPushbackRound(id string) []string {
	test.t.Helper()
	test.snap.HeadChecks = github.ChecksPending
	test.settleAddressed()
	if status := slice(test.t, test.engine).Status; status != flow.SlicePROpen {
		test.t.Fatalf("slice %s, want it back in PR open", status)
	}
	test.pushback(id, github.Author{Login: "sam", Person: true})
	test.snap.HeadChecks = github.ChecksSuccess
	var seen []string
	for range 3 {
		result := test.rawPoll()
		var events []string
		for _, action := range result.Recorded {
			events = append(events, action.Event)
		}
		if reopen, rework := slices.Index(events, "review-thread-reopened"), slices.Index(events, "review-rework"); rework >= 0 && reopen > rework {
			test.t.Fatalf("rework started before the reopening was recorded: %v", events)
		}
		seen = append(seen, events...)
		if slices.Contains(events, "review-rework") {
			break
		}
	}
	return seen
}

func TestPollHeldForReadyForReviewCountsPushbackOnPollerResolvedThread(t *testing.T) {
	for name, review := range map[string]flow.PartialReviewSettings{"default cap": {ResolvedReplies: new(flow.ResolvedRepliesPoller)}, "cap of one": {ReopenCap: new(1), ResolvedReplies: new(flow.ResolvedRepliesPoller)}} {
		t.Run(name, func(t *testing.T) {
			poll := newCommandPollWithReviewDefaults(t, true, review)
			poll.clock = poll.clock.Add(time.Minute)
			poll.reviews.activity.Threads = []github.Thread{{ID: "TP", Path: "app.go", Line: 1, Comments: []github.Comment{{ID: "CP", Author: github.Author{Login: "pat", Person: true}, Body: "Add tests", URL: "https://example.com/CP", CreatedAt: poll.clock}}}}
			poll.clock = poll.clock.Add(11 * time.Minute)
			if events := pollOnce(t, poll); !slices.Contains(events, "review-rework") {
				t.Fatalf("no rework: %v", events)
			}
			limit := flow.DefaultReopenCap
			if review.ReopenCap != nil {
				limit = *review.ReopenCap
			}
			person := github.Author{Login: "sam", Person: true}
			for round := 1; round <= limit; round++ {
				seen := poll.heldPushbackRound("CT" + string(rune('0'+round)))
				// The trusted pushback leaves the thread unanswered, so ready for review stays held
				// and the held path counts the reopening before its rework starts.
				if slices.Contains(seen, "ready-for-review") || !slices.Contains(seen, "review-rework") || !slices.Contains(seen, "review-thread-reopened") {
					t.Fatalf("round %d: events %v", round, seen)
				}
				if got := slice(t, poll.engine).ThreadReopens["TP"].Count; got != round {
					t.Fatalf("round %d: reopen count %d", round, got)
				}
				if poll.reviews.unresolutions != round || poll.reviews.activity.Threads[0].Resolved {
					t.Fatalf("round %d: thread not reopened on GitHub: %d", round, poll.reviews.unresolutions)
				}
			}
			poll.snap.HeadChecks = github.ChecksPending
			poll.settleAddressed()
			poll.pushback("CTX", person)
			poll.snap.HeadChecks = github.ChecksSuccess
			for range 3 {
				if events := pollOnce(t, poll); slices.Contains(events, "review-rework") {
					t.Fatalf("rework started past the cap: %v", events)
				}
			}
			if poll.reviews.unresolutions != limit || !poll.reviews.activity.Threads[0].Resolved {
				t.Fatalf("a capped thread was reopened on GitHub: %d", poll.reviews.unresolutions)
			}
			asks := 0
			poll.eng().View(func(s *flow.State) {
				for _, f := range s.Flags {
					if f.Ask == flow.AskDecide && !f.Closed && strings.Contains(f.Question, "Review thread TP") {
						asks++
					}
				}
			})
			if asks != 1 || slice(t, poll.engine).ThreadReopens["TP"].AskFlagID == "" {
				t.Fatalf("want exactly one owner ask, got %d", asks)
			}
		})
	}
}

func TestPollTriagedReviewHoldCountsPushbackOnPollerResolvedThread(t *testing.T) {
	test := newCommandPollWithReviewDefaults(t, false, flow.PartialReviewSettings{ResolvedReplies: new(flow.ResolvedRepliesPoller)})
	test.snap.HeadChecks = github.ChecksSuccess
	test.pollerResolved("example[bot]", github.Author{Login: "sam", Person: true})
	var seen []string
	for range 3 {
		seen = append(seen, pollOnce(t, test)...)
		if slices.Contains(seen, "review-rework") {
			break
		}
		test.clock = test.clock.Add(11 * time.Minute)
	}
	if !slices.Contains(seen, "review-rework") || !slices.Contains(seen, "review-thread-reopened") {
		t.Fatalf("events %v", seen)
	}
	if sl := slice(t, test.engine); sl.ReworkReason != flow.ResumeReviewTriage || sl.ThreadReopens["T1"].Count != 1 || sl.ThreadReopens["T1"].CommentID != "C3" {
		t.Fatalf("slice %+v", sl)
	}
	if test.reviews.unresolutions != 1 || test.reviews.activity.Threads[0].Resolved {
		t.Fatalf("thread not reopened on GitHub: %d", test.reviews.unresolutions)
	}
}
