package github

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestReviewStatusExplainsIgnoredComments(t *testing.T) {
	at := statusStart.Add(20 * time.Minute)
	pat := Author{Login: "pat", Person: true}
	bot := Author{Login: "ci[bot]", Bot: true}
	for _, test := range []struct {
		name    string
		author  Author
		body    string
		review  bool
		want    string
		ignored bool
	}{
		{name: "CI command", author: pat, body: "/retest", ignored: true,
			want: "**Not acting on, and why**\n- [comment from `pat`](https://example.com/c1): " + ciCommandReason + "\n"},
		{name: "no-findings comment from a trusted bot", author: bot, body: "Nothing to flag", ignored: true,
			want: "- [comment from `ci[bot]`](https://example.com/c1): " + noFindingsReason + "\n"},
		{name: "no-findings review from a trusted bot", author: bot, body: "No issues found.", review: true, ignored: true,
			want: "- [review from `ci[bot]`](https://example.com/c1): " + noFindingsReason + "\n"},
		{name: "CI command with other text", author: pat, body: "/retest\nAlso rename the helper",
			want: "- [comment from `pat`](https://example.com/c1): waiting for the quiet period, which ends at 09:30 UTC\n"},
		{name: "no-findings comment from a person", author: pat, body: "No issues found.",
			want: "- [comment from `pat`](https://example.com/c1): waiting for the quiet period, which ends at 09:30 UTC\n"},
	} {
		for _, status := range []flow.SliceStatus{flow.SliceInReview, flow.SliceApproved} {
			t.Run(string(status)+"/"+test.name, func(t *testing.T) {
				sl, settings, snap, activity := statusFixture(status)
				settings.CICommandPrefixes = []string{"/retest"}
				settings.NoFindingsPatterns = []string{"Nothing to flag"}
				comment := Comment{ID: "C1", URL: "https://example.com/c1", Body: test.body, Author: test.author, CreatedAt: at}
				if test.review {
					activity.ReviewBodies = []ReviewBody{{Comment: comment, State: ReviewCommented, CommitSHA: snap.HeadSHA}}
				} else {
					activity.Conversation = []Comment{comment}
				}
				body := explainFixture(t, sl, settings, snap, activity, approvalCover{}, nil)
				if !strings.Contains(body, test.want) || strings.Count(body, "\n- ") != 1 {
					t.Fatalf("got\n%s\nwant line %q", body, test.want)
				}
				canWrite := func(string) (bool, error) { return true, nil }
				now := statusStart.Add(30 * time.Minute)
				if status == flow.SliceApproved {
					f, err := assessFeedback(sl, settings, "pat", snap, &ActivityRead{Activity: activity, stage: readFull}, now, canWrite, approvalCover{})
					if err != nil {
						t.Fatal(err)
					}
					if f.pending() == test.ignored || (len(f.IDs) == 0) != test.ignored || f.LatestAt.IsZero() != test.ignored {
						t.Fatalf("status line disagrees with the feedback assessment: %+v", f)
					}
					return
				}
				action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, canWrite, "pat", approvalCover{})
				if err != nil {
					t.Fatal(err)
				}
				if (action == nil) != test.ignored {
					t.Fatalf("status line disagrees with reviewTrigger: %+v", action)
				}
			})
		}
	}
}

func TestIgnoredReviewKeepsChangeRequestsAndOpenThreads(t *testing.T) {
	settings := flow.ReviewSettings{NoFindingsPatterns: []string{"Nothing to flag"}, Command: "/metronome fix", TrustedBots: []string{"ci"}}
	bot := Author{Login: "ci[bot]", Bot: true}
	review := ReviewBody{Comment: Comment{ID: "R1", Author: bot, Body: "Nothing to flag. No issues found."}, State: ReviewCommented}
	canWrite := func(string) (bool, error) { return true, nil }
	ignored := func(review ReviewBody, activity *Activity) string {
		t.Helper()
		reason, err := ignoredReview(review, settings, flow.Slice{ID: "S1"}, "", activity, canWrite)
		if err != nil {
			t.Fatal(err)
		}
		return reason
	}
	activity := &Activity{}
	if ignored(review, activity) != noFindingsReason {
		t.Fatal("a no-findings review from a bot was not ignored")
	}
	changes := review
	changes.State = ReviewChangesRequested
	if ignored(changes, activity) != "" {
		t.Fatal("a change request read as an all-clear")
	}
	activity.Threads = []Thread{{ID: "T1", Comments: []Comment{{ID: "T1-c", Author: Author{Login: "ci", Bot: true}, Body: "Rename this"}}}}
	if ignored(review, activity) != "" {
		t.Fatal("a no-findings review with an open thread was ignored")
	}
	activity.Threads[0].Resolved = true
	if ignored(review, activity) != noFindingsReason {
		t.Fatal("a resolved thread kept the review counted")
	}
	at := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	polled := &Activity{Viewer: "example[bot]", Threads: []Thread{{ID: "T2", Resolved: true, ResolvedBy: "example[bot]", Comments: []Comment{
		{ID: "T2-c1", Author: Author{Login: "ci[bot]", Bot: true}, Body: "Rename this", CreatedAt: at},
		{ID: "T2-c2", Author: Author{Login: "example[bot]", Bot: true}, Body: "Renamed.\n" + replyMarker + " r1 T2-c1 -->", CreatedAt: at.Add(time.Minute)},
	}}}}
	if !pollerResolved(polled.Threads[0], polled.Viewer) {
		t.Fatal("fixture is not a poller-resolved thread")
	}
	settings.ResolvedReplies = flow.ResolvedRepliesPoller
	if ignored(review, polled) != noFindingsReason {
		t.Fatal("a poller-resolved thread with no later comment kept the review counted")
	}
	earlier := Comment{ID: "T2-c0", Author: Author{Login: "ci[bot]", Bot: true}, Body: "Also this", CreatedAt: at.Add(-time.Minute)}
	polled.Threads[0].Comments = append(polled.Threads[0].Comments, earlier)
	if ignored(review, polled) != noFindingsReason {
		t.Fatal("a comment before the poller's reply reopened the thread")
	}
	pushback := Comment{ID: "T2-c3", Author: Author{Login: "ci[bot]", Bot: true}, Body: "Still wrong", CreatedAt: at.Add(2 * time.Minute)}
	polled.Threads[0].Comments = append(polled.Threads[0].Comments, pushback)
	if ignored(review, polled) != "" {
		t.Fatal("a poller-resolved thread with later trusted pushback was treated as answered")
	}
	settings.ResolvedReplies = ""
	if ignored(review, polled) != noFindingsReason {
		t.Fatal("under ignore, later trusted pushback on a resolved thread kept the review counted")
	}
	settings.ResolvedReplies = flow.ResolvedRepliesPoller
	settings.ReopenCap = 2
	capped := flow.Slice{ID: "S1", ThreadReopens: map[string]flow.ThreadReopen{"T2": {Count: 2, AskFlagID: "F1"}}}
	if reason, err := ignoredReview(review, settings, capped, "", polled, canWrite); err != nil || reason != noFindingsReason {
		t.Fatalf("a capped thread started rework through the review body: %q, %v", reason, err)
	}
	person := review
	person.Author = Author{Login: "pat", Person: true}
	if ignored(person, &Activity{}) != "" || ignoredConversation(person.Comment, settings) != "" {
		t.Fatal("a person's no-findings text was ignored")
	}
	if mustReason(ignoredReview(review, flow.ReviewSettings{}, flow.Slice{}, "", &Activity{}, canWrite)) != "" || ignoredConversation(review.Comment, flow.ReviewSettings{}) != "" {
		t.Fatal("empty lists ignored a comment")
	}
	fix := Comment{ID: "C1", Author: Author{Login: "pat", Person: true}, Body: "/metronome fix"}
	if ignoredConversation(fix, flow.ReviewSettings{Command: "/metronome fix", CICommandPrefixes: []string{"/metronome"}}) != "" {
		t.Fatal("a fix command was ignored as a CI command")
	}
}

func mustReason(reason string, err error) string {
	if err != nil {
		panic(err)
	}
	return reason
}
