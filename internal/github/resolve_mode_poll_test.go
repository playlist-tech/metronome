package github_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
	"github.com/jystringfellow/metronome/internal/store"
)

func pollOnce(t *testing.T, test *commandPoll) []string {
	t.Helper()
	result, err := test.poller.Once(t.Context())
	if err != nil || len(result.Errors) != 0 {
		t.Fatal(result, err)
	}
	var events []string
	for _, action := range result.Recorded {
		events = append(events, action.Event)
	}
	return events
}

func reviewCommentIDs(sl flow.Slice) []string {
	var ids []string
	for _, comment := range sl.ReviewComments {
		ids = append(ids, comment.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestPollResolveModes(t *testing.T) {
	person := github.Author{Login: "pat", Person: true}
	type outcome struct {
		bodies       []string
		resolved     []string
		answered     []flow.AnsweredThread
		nextFeedback []string
	}
	outcomes := map[string]outcome{}
	for _, test := range []struct {
		mode     string
		resolved []string
	}{
		{flow.ResolveAll, []string{"TA", "TB", "TG", "TP"}},
		{flow.ResolveBots, []string{"TA", "TB", "TG"}},
		{flow.ResolveNone, nil},
	} {
		t.Run(test.mode, func(t *testing.T) {
			storage := store.NewMemory()
			defaults := flow.PartialReviewSettings{Resolve: &test.mode, TrustedBots: &[]string{"example-bot"}, RequiredAIReviewers: &[]string{"acme-reviewer"}}
			poll := newCommandPollWithStore(t, true, defaults, storage)
			poll.clock = poll.clock.Add(time.Minute)
			at := poll.clock
			comment := func(id string, author github.Author, body string) github.Comment {
				return github.Comment{ID: id, Author: author, Body: body, URL: "https://example.com/" + id, CreatedAt: at}
			}
			followUp := func(id string) github.Comment {
				reply := comment(id, person, "Please fix this")
				reply.CreatedAt = at.Add(time.Second)
				return reply
			}
			poll.reviews.activity.Threads = []github.Thread{
				{ID: "TP", Path: "app.go", Line: 1, Comments: []github.Comment{comment("CP", person, "Add tests")}},
				{ID: "TB", Path: "app.go", Line: 2, Comments: []github.Comment{comment("CB", github.Author{Login: "Example-Bot[bot]"}, "Check limits")}},
				{ID: "TA", Path: "app.go", Line: 3, Comments: []github.Comment{comment("CA", github.Author{Login: "Acme-Reviewer[bot]"}, "Handle errors"), followUp("CA2")}},
				{ID: "TG", Path: "app.go", Line: 4, Comments: []github.Comment{comment("CG", github.Author{Login: "lint[bot]", Bot: true}, "Unused variable"), followUp("CG2")}},
				{ID: "TU", Path: "app.go", Line: 5, Comments: []github.Comment{comment("CU", person, "Rename this")}},
			}
			poll.clock = poll.clock.Add(11 * time.Minute)
			if events := pollOnce(t, poll); !slices.Contains(events, "review-rework") {
				t.Fatalf("no rework from review threads: %v", events)
			}
			if got := reviewCommentIDs(slice(t, poll.engine)); !slices.Equal(got, []string{"TA", "TB", "TG", "TP", "TU"}) {
				t.Fatalf("rework brief threads %v", got)
			}
			claim := poll.claim()
			poll.submit(claim,
				flow.ReviewReply{Comment: "TP", Addressed: true, Note: "Added tests"},
				flow.ReviewReply{Comment: "TB", Addressed: true},
				flow.ReviewReply{Comment: "TA", Addressed: true},
				flow.ReviewReply{Comment: "TG", Addressed: true},
				flow.ReviewReply{Comment: "TU", Reason: "Needs a decision"},
			)
			poll.snap.HeadSHA = "head-b"
			for range 3 {
				if len(slice(t, poll.engine).PendingReplies) == 0 {
					break
				}
				pollOnce(t, poll)
			}
			sl := slice(t, poll.engine)
			if len(sl.PendingReplies) != 0 || poll.reviews.threadPosts != 5 {
				t.Fatalf("replies not posted: pending %v, posts %d", sl.PendingReplies, poll.reviews.threadPosts)
			}
			var resolved []string
			var answered []flow.AnsweredThread
			for _, thread := range poll.reviews.activity.Threads {
				if thread.Resolved {
					resolved = append(resolved, thread.ID)
				} else if thread.ID != "TU" {
					answered = append(answered, flow.AnsweredThread{Thread: thread.ID, Reply: thread.Comments[len(thread.Comments)-1].ID})
				}
			}
			slices.Sort(resolved)
			if !slices.Equal(resolved, test.resolved) || poll.reviews.resolutions != len(test.resolved) {
				t.Fatalf("resolved %v (%d calls), want %v", resolved, poll.reviews.resolutions, test.resolved)
			}
			if slices.ContainsFunc(sl.ReviewAnswered, func(a flow.AnsweredThread) bool { return a.Thread == "TU" }) {
				t.Fatal("an unaddressed reply was recorded as answered")
			}
			slices.SortFunc(answered, func(a, b flow.AnsweredThread) int { return strings.Compare(a.Thread, b.Thread) })
			recorded := slices.Clone(sl.ReviewAnswered)
			slices.SortFunc(recorded, func(a, b flow.AnsweredThread) int { return strings.Compare(a.Thread, b.Thread) })
			if !slices.Equal(recorded, answered) {
				t.Fatalf("answered threads %v, want %v", recorded, answered)
			}
			bodies := slices.Clone(poll.reviews.threadBodies)
			for index := range bodies {
				bodies[index] = strings.ReplaceAll(bodies[index], claim.RunID, "RUN")
			}

			poll.clock = poll.clock.Add(time.Hour)
			if events := pollOnce(t, poll); slices.Contains(events, "review-rework") {
				t.Fatalf("answered threads started a rework: %v", events)
			}
			answeredSlice := slice(t, poll.engine)
			if answeredSlice.Status != flow.SliceInReview {
				t.Fatalf("status %s, want in review", answeredSlice.Status)
			}

			replayed, err := flow.NewEngine(t.Context(), resolveModeConfig(defaults), storage, func() time.Time { return poll.clock })
			if err != nil {
				t.Fatal(err)
			}
			replayedSlice := slice(t, replayed)
			if !reflect.DeepEqual(replayedSlice, answeredSlice) {
				t.Fatalf("replay diverged:\n got %+v\nwant %+v", replayedSlice, answeredSlice)
			}
			settings := flow.DefaultReviewSettings()
			settings.Resolve, settings.TrustedBots, settings.RequiredAIReviewers = test.mode, []string{"example-bot"}, []string{"acme-reviewer"}
			trusted := func(string) (bool, error) { return true, nil }
			decide := func(sl flow.Slice) (*github.Action, []string) {
				action, notes, _, err := github.ReviewTrigger(sl, settings, &poll.reviews.activity, poll.snap, poll.clock, trusted)
				if err != nil {
					t.Fatal(err)
				}
				return action, notes
			}
			liveAction, liveNotes := decide(answeredSlice)
			replayAction, replayNotes := decide(replayedSlice)
			if !reflect.DeepEqual(liveAction, replayAction) || !slices.Equal(liveNotes, replayNotes) {
				t.Fatalf("replayed decision differs: %+v %v vs %+v %v", replayAction, replayNotes, liveAction, liveNotes)
			}

			poll.clock = poll.clock.Add(time.Minute)
			poll.reviews.activity.Conversation = []github.Comment{{ID: "CN", Author: person, Body: "One more thing", URL: "https://example.com/CN", CreatedAt: poll.clock}}
			poll.clock = poll.clock.Add(11 * time.Minute)
			if events := pollOnce(t, poll); !slices.Contains(events, "review-rework") {
				t.Fatalf("new feedback did not start a rework: %v", events)
			}
			outcomes[test.mode] = outcome{bodies: bodies, resolved: resolved, answered: recorded, nextFeedback: reviewCommentIDs(slice(t, poll.engine))}
		})
	}
	all := outcomes[flow.ResolveAll]
	if !slices.Equal(all.nextFeedback, []string{"CN", "TU"}) {
		t.Errorf("next rework brief %v, want the new comment and the unaddressed thread", all.nextFeedback)
	}
	for mode, got := range outcomes {
		if !slices.Equal(got.bodies, all.bodies) {
			t.Errorf("%s replies differ from all:\n got %q\nwant %q", mode, got.bodies, all.bodies)
		}
		if !slices.Equal(got.nextFeedback, all.nextFeedback) {
			t.Errorf("%s next rework brief %v, all gave %v", mode, got.nextFeedback, all.nextFeedback)
		}
	}
}

func resolveModeConfig(review flow.PartialReviewSettings) flow.Config {
	cfg := operatedConfig()
	cfg.ApprovalVerifier = deniedApprovalVerifier{}
	cfg.WorkstreamDefaults.Review = review
	cfg.CriteriaSyncActor = "github"
	return cfg
}

func TestPollAnsweredThreadLeftOpenReopensOnlyOnTrustedReply(t *testing.T) {
	mode := flow.ResolveNone
	poll := newCommandPollWithReviewDefaults(t, true, flow.PartialReviewSettings{Resolve: &mode})
	person := github.Author{Login: "pat", Person: true}
	poll.clock = poll.clock.Add(time.Minute)
	poll.reviews.activity.Threads = []github.Thread{{ID: "TP", Path: "app.go", Line: 1, Comments: []github.Comment{{ID: "CP", Author: person, Body: "Add tests", URL: "https://example.com/CP", CreatedAt: poll.clock}}}}
	poll.clock = poll.clock.Add(11 * time.Minute)
	if events := pollOnce(t, poll); !slices.Contains(events, "review-rework") {
		t.Fatalf("no rework: %v", events)
	}
	poll.submit(poll.claim(), flow.ReviewReply{Comment: "TP", Addressed: true})
	poll.snap.HeadSHA = "head-b"
	for range 3 {
		if len(slice(t, poll.engine).PendingReplies) == 0 {
			break
		}
		pollOnce(t, poll)
	}
	if sl := slice(t, poll.engine); len(sl.ReviewAnswered) != 1 || poll.reviews.activity.Threads[0].Resolved || poll.reviews.resolutions != 0 {
		t.Fatalf("thread not answered and left open: %+v, resolutions %d", sl.ReviewAnswered, poll.reviews.resolutions)
	}

	add := func(id string, author github.Author) {
		poll.clock = poll.clock.Add(time.Minute)
		thread := &poll.reviews.activity.Threads[0]
		thread.Comments = append(thread.Comments, github.Comment{ID: id, Author: author, Body: "Still failing", URL: "https://example.com/" + id, CreatedAt: poll.clock})
		poll.clock = poll.clock.Add(11 * time.Minute)
	}
	add("CX", github.Author{Login: "other[bot]", Bot: true})
	if events := pollOnce(t, poll); slices.Contains(events, "review-rework") {
		t.Fatalf("an untrusted reply reopened the answered thread: %v", events)
	}
	add("CT", person)
	if events := pollOnce(t, poll); !slices.Contains(events, "review-rework") {
		t.Fatalf("a trusted reply on the answered thread was not new feedback: %v", events)
	}
	if got := reviewCommentIDs(slice(t, poll.engine)); !slices.Equal(got, []string{"TP"}) {
		t.Fatalf("rework brief %v, want the reopened thread", got)
	}
}
