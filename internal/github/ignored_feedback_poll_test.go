package github_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

var (
	ignorePerson = github.Author{Login: "rev", Person: true}
	ignoreBot    = github.Author{Login: "reviewer[bot]", Bot: true}
)

func newIgnorePoll(t *testing.T, quiet int) *commandPoll {
	t.Helper()
	return newCommandPollWithReviewDefaults(t, true, flow.PartialReviewSettings{
		QuietSeconds: new(quiet), TrustedBots: &[]string{"reviewer"},
		CICommandPrefixes: &[]string{"/retest"}, NoFindingsPatterns: &[]string{"Nothing to flag"},
	})
}

func (test *commandPoll) postComment(id string, author github.Author, body string) github.Comment {
	test.clock = test.clock.Add(time.Minute)
	c := github.Comment{ID: id, Author: author, Body: body, URL: "https://example.com/" + id, CreatedAt: test.clock}
	test.reviews.activity.Conversation = append(test.reviews.activity.Conversation, c)
	return c
}

func (test *commandPoll) postReview(id string, author github.Author, body string) github.Comment {
	test.clock = test.clock.Add(time.Minute)
	c := github.Comment{ID: id, Author: author, Body: body, URL: "https://example.com/" + id, CreatedAt: test.clock}
	test.reviews.activity.ReviewBodies = append(test.reviews.activity.ReviewBodies, github.ReviewBody{Comment: c, State: github.ReviewCommented, CommitSHA: test.snap.HeadSHA})
	return c
}

func (test *commandPoll) mergeAsked() bool {
	test.t.Helper()
	var board api.Board
	if err := test.poller.Client.Get(test.t.Context(), "/v1/board", &board); err != nil {
		test.t.Fatal(err)
	}
	return board.Slices[0].MergeAsk != nil
}

func TestPollIgnoredCommentsDoNotStartReviewRework(t *testing.T) {
	for _, test := range []struct {
		name string
		post func(*commandPoll)
		want []string
	}{
		{name: "CI command", post: func(p *commandPoll) { p.postComment("C1", ignorePerson, "/retest") }},
		{name: "CI command with arguments", post: func(p *commandPoll) { p.postComment("C1", ignorePerson, "/retest example-build") }},
		{name: "CI command with other text", post: func(p *commandPoll) { p.postComment("C1", ignorePerson, "/retest\nAlso rename the helper") }, want: []string{"C1"}},
		{name: "no-findings comment from a trusted bot", post: func(p *commandPoll) { p.postComment("C1", ignoreBot, "Nothing to flag. No issues found.") }},
		{name: "no-findings review from a trusted bot", post: func(p *commandPoll) { p.postReview("R1", ignoreBot, "No issues found.") }},
		{name: "no-findings summary that lists a finding", post: func(p *commandPoll) {
			p.postComment("C1", ignoreBot, "Nothing to flag.\n\n- `app.go`: nil dereference when the list is empty")
		}, want: []string{"C1"}},
		{name: "no-findings review with an open thread", post: func(p *commandPoll) {
			p.clock = p.clock.Add(time.Minute)
			opener := github.Comment{ID: "T1-opener", Author: ignoreBot, Body: "This name is unclear", URL: "https://example.com/T1", CreatedAt: p.clock}
			p.reviews.activity.Threads = []github.Thread{{ID: "T1", Path: "app.go", Line: 3, Comments: []github.Comment{opener}}}
			p.postReview("R1", ignoreBot, "No issues found.")
		}, want: []string{"R1", "T1"}},
		{name: "no-findings comment from a person", post: func(p *commandPoll) { p.postComment("C1", ignorePerson, "No issues found.") }, want: []string{"C1"}},
		{name: "no-findings comment from a person with a pattern", post: func(p *commandPoll) { p.postComment("C1", ignorePerson, "Nothing to flag") }, want: []string{"C1"}},
	} {
		for _, phase := range []string{"in review", "approved"} {
			t.Run(phase+"/"+test.name, func(t *testing.T) {
				p := newIgnorePoll(t, 600)
				if phase == "approved" {
					p.approveTriage()
					p.poll("merge-ready")
				}
				test.post(p)
				if phase == "approved" && len(test.want) > 0 {
					p.poll("merge-ready")
				} else {
					p.poll()
				}
				p.clock = p.clock.Add(10 * time.Minute)
				if len(test.want) == 0 {
					p.poll()
					if sl := slice(t, p.engine); sl.Rework || sl.TriageAsk != nil {
						t.Fatalf("ignored comment held the slice: %+v", sl)
					}
					if phase == "approved" && !p.mergeAsked() {
						t.Fatal("ignored comment withdrew merge readiness")
					}
					return
				}
				req := p.poll("review-rework").Recorded[0].Request
				if got := carriedIDs(req.Comments); !slices.Equal(got, test.want) {
					t.Fatalf("rework carried %v, want %v (%+v)", got, test.want, req)
				}
			})
		}
	}
}

func TestPollIgnoredCommentsWithEmptyListsCountAsBefore(t *testing.T) {
	for _, body := range []string{"/retest", "No issues found."} {
		t.Run(body, func(t *testing.T) {
			p := newCommandPollWithReviewDefaults(t, true, flow.PartialReviewSettings{TrustedBots: &[]string{"reviewer"}})
			p.postComment("C1", ignoreBot, body)
			p.poll()
			p.clock = p.clock.Add(10 * time.Minute)
			if got := carriedIDs(p.poll("review-rework").Recorded[0].Request.Comments); !slices.Equal(got, []string{"C1"}) {
				t.Fatal(got)
			}
		})
	}
}

func TestPollIgnoredCommentDoesNotExtendQuietPeriod(t *testing.T) {
	for _, phase := range []string{"in review", "approved"} {
		t.Run(phase, func(t *testing.T) {
			p := newIgnorePoll(t, 600)
			if phase == "approved" {
				p.approveTriage()
				p.poll("merge-ready")
			}
			feedback := p.postComment("C1", ignorePerson, "Rename the helper")
			p.clock = p.clock.Add(4 * time.Minute)
			p.postComment("C2", ignorePerson, "/retest")
			p.postComment("C3", ignoreBot, "Nothing to flag")
			if phase == "approved" {
				p.poll("merge-ready")
			} else {
				p.poll()
			}
			p.clock = feedback.CreatedAt.Add(10 * time.Minute)
			req := p.poll("review-rework").Recorded[0].Request
			if got := carriedIDs(req.Comments); !slices.Equal(got, []string{"C1"}) {
				t.Fatalf("rework carried %v", got)
			}
		})
	}
}

func TestPollIgnoredCommentRaisesNoOwnerAsk(t *testing.T) {
	p := newIgnorePoll(t, 0)
	p.approveTriage()
	p.poll("merge-ready")
	p.postComment("C1", ignorePerson, "/retest")
	p.postReview("R1", ignoreBot, "Nothing to flag")
	p.poll()
	if sl := slice(t, p.engine); sl.TriageAsk != nil || sl.Status != flow.SliceApproved {
		t.Fatalf("ignored comments raised an ask: %+v", sl)
	}
	if !p.mergeAsked() {
		t.Fatal("ignored comments withdrew merge readiness")
	}
}

func TestPollFixCommandWinsOverIgnoredComments(t *testing.T) {
	for _, phase := range []string{"in review", "approved", "PR open"} {
		t.Run(phase, func(t *testing.T) {
			p := newIgnorePoll(t, 600)
			switch phase {
			case "approved":
				p.approveTriage()
				p.poll("merge-ready")
			case "PR open":
				p.reopenAfterConflict("pending")
			}
			p.postComment("C1", ignorePerson, "/retest")
			p.postComment("C2", ignoreBot, "Nothing to flag")
			for range 2 {
				p.clock = p.clock.Add(10 * time.Minute)
				p.poll()
			}
			p.postFix("conversation", "fix", "pat")
			events := []string{"review-command", "review-rework"}
			if phase == "approved" {
				events = events[1:]
			}
			out := p.poll(events...)
			req := out.Recorded[len(events)-1].Request
			if req.Trigger != "command" || req.CommandID != "fix" || !slices.Equal(carriedIDs(req.Comments), []string{"fix"}) {
				t.Fatalf("rework request: %+v", req)
			}
		})
	}
}

func TestPollChangeRequestWithNoFindingsBodyStillStartsRework(t *testing.T) {
	p := newCommandPollWithReviewDefaults(t, true, flow.PartialReviewSettings{TrustedBots: &[]string{"rev"}, NoFindingsPatterns: &[]string{"Nothing to flag"}})
	p.clock = p.clock.Add(time.Minute)
	review := github.Comment{ID: "change-request", Author: github.Author{Login: "rev", Bot: true}, Body: "Nothing to flag. No issues found.", URL: "https://example.com/cr", CreatedAt: p.clock}
	p.reviews.activity.ReviewBodies = []github.ReviewBody{{Comment: review, State: github.ReviewChangesRequested, CommitSHA: p.snap.HeadSHA}}
	p.snap.Reviews = append(p.snap.Reviews, github.Review{ID: review.ID, Author: "rev", State: github.ReviewChangesRequested, CommitSHA: p.snap.HeadSHA, SubmittedAt: review.CreatedAt})
	req := p.poll("changes-requested").Recorded[0].Request
	if !slices.Equal(carriedIDs(req.Comments), []string{"change-request"}) {
		t.Fatalf("change request: %+v", req)
	}
	if sl := slice(t, p.engine); sl.Status != flow.SliceQueued || sl.ReworkReason != flow.ResumeChangesRequested {
		t.Fatal(sl)
	}
}
