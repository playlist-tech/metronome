package github_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func TestPollVerdictOnlyBlockers(t *testing.T) {
	for _, test := range []struct {
		name   string
		body   string
		commit string
		thread bool
		rework bool
	}{
		{name: "medium blocker starts rework", body: "Verdict: HUMAN_REVIEW\n\nBlockers:\n- [MEDIUM] `app.go:3` Missing nil check\n", rework: true},
		{name: "low blocker does not", body: "Verdict: HUMAN_REVIEW\n\nBlockers:\n- [LOW] `app.go:3` Rename the helper\n"},
		{name: "blocker on an unresolved thread is left to the thread", body: "Verdict: HUMAN_REVIEW\n\nBlockers:\n- [HIGH] `app.go:3` Missing nil check\n", thread: true},
		{name: "older head is ignored", body: "Verdict: HUMAN_REVIEW\n\nBlockers:\n- [HIGH] `app.go:3` Missing nil check\n", commit: "head-old"},
	} {
		t.Run(test.name, func(t *testing.T) {
			poll := newCommandPollWithReviewDefaults(t, true, flow.PartialReviewSettings{RequiredAIReviewers: &[]string{"sentry"}})
			poll.approveTriage()
			poll.clock = poll.clock.Add(time.Minute)
			commit := test.commit
			if commit == "" {
				commit = poll.snap.HeadSHA
			}
			poll.reviews.activity.ReviewBodies = []github.ReviewBody{{
				Comment:   github.Comment{ID: "R1", URL: "https://example.com/review", Body: test.body, Author: github.Author{Login: "sentry[bot]", Bot: true}, CreatedAt: poll.clock},
				State:     github.ReviewCommented,
				CommitSHA: commit,
			}}
			if test.thread {
				poll.reviews.activity.Threads = []github.Thread{{ID: "T1", Path: "app.go", Line: 3, Comments: []github.Comment{{ID: "C1", Body: "Please check", Author: github.Author{Login: "rev", Bot: false, Person: true}, CreatedAt: poll.clock}}}}
			}
			if test.rework {
				poll.poll()
				poll.clock = poll.clock.Add(10*time.Minute - time.Nanosecond)
				poll.poll()
				poll.clock = poll.clock.Add(time.Nanosecond)
			} else {
				poll.clock = poll.clock.Add(11 * time.Minute)
			}
			if !test.rework {
				out, err := poll.poller.Once(t.Context())
				if err != nil || len(out.Errors) != 0 {
					t.Fatal(out, err)
				}
				for _, action := range out.Recorded {
					if action.Event == "review-rework" {
						if test.thread && len(action.Request.Comments) != 1 {
							t.Fatal(action)
						}
						for _, comment := range action.Request.Comments {
							if comment.ID == "R1" {
								t.Fatal("verdict summary started rework", action)
							}
						}
					}
				}
				return
			}
			out := poll.poll("review-rework")
			request := out.Recorded[0].Request
			if request.Trigger != "triage" || len(request.Comments) != 1 || request.Comments[0].ID != "R1" || request.Comments[0].Text != test.body {
				t.Fatal(request)
			}
		})
	}
}

func TestPollVerdictBlockerAnsweredOnItsThreadIsNotReworkedAgain(t *testing.T) {
	poll := newCommandPollWithReviewDefaults(t, true, flow.PartialReviewSettings{RequiredAIReviewers: &[]string{"sentry"}})
	poll.approveTriage()
	poll.clock = poll.clock.Add(time.Minute)
	poll.reviews.activity.Threads = []github.Thread{{ID: "T1", Path: "app.go", Line: 3, Comments: []github.Comment{{ID: "C1", Body: "Missing nil check", Author: github.Author{Login: "rev", Person: true}, CreatedAt: poll.clock}}}}
	reworks := func() []flow.ReviewComment {
		t.Helper()
		out, err := poll.poller.Once(t.Context())
		if err != nil || len(out.Errors) != 0 {
			t.Fatal(out, err)
		}
		var comments []flow.ReviewComment
		for _, action := range out.Recorded {
			if action.Event == "review-rework" {
				comments = append(comments, action.Request.Comments...)
			}
		}
		return comments
	}
	var first []flow.ReviewComment
	for range 4 {
		poll.clock = poll.clock.Add(4 * time.Minute)
		first = append(first, reworks()...)
	}
	if len(first) != 1 || first[0].ID != "T1" {
		t.Fatal("the thread should start the only rework", first)
	}
	run := poll.claim()
	// The required reviewer's verdict on the same head lands while the thread's rework runs.
	poll.clock = poll.clock.Add(time.Minute)
	poll.reviews.activity.ReviewBodies = []github.ReviewBody{{
		Comment:   github.Comment{ID: "R1", URL: "https://example.com/review", Body: "Verdict: HUMAN_REVIEW\n\nBlockers:\n- [HIGH] `app.go:3` Missing nil check\n", Author: github.Author{Login: "sentry[bot]", Bot: true}, CreatedAt: poll.clock},
		State:     github.ReviewCommented,
		CommitSHA: poll.snap.HeadSHA,
	}}
	poll.submit(run, flow.ReviewReply{Comment: "T1", Addressed: true, Note: "The caller already checks for nil"})
	poll.clock = poll.clock.Add(time.Minute)
	if again := reworks(); len(again) != 0 {
		t.Fatal(again)
	}
	if thread := poll.reviews.activity.Threads[0]; !thread.Resolved || len(thread.Comments) != 2 || poll.snap.HeadSHA != "head-a" {
		t.Fatal("the thread was not answered with no code change on the same head", thread)
	}
	for range 4 {
		poll.clock = poll.clock.Add(4 * time.Minute)
		if again := reworks(); len(again) != 0 {
			t.Fatal("an answered verdict blocker started a second rework", again)
		}
	}
}
