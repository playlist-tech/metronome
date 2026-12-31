package github

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

var reopenedStart = time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)

func reopenedFixture(comments ...Comment) (flow.Slice, flow.ReviewSettings, *Snapshot, *ActivityRead) {
	sl := flow.Slice{ID: "I1.1", Status: flow.SliceApproved, PR: &flow.PR{Repo: "acme/app", Number: 7, HeadSHA: "head-a",
		FirstSeenAt: reopenedStart.Add(-time.Hour), HeadSeenAt: reopenedStart.Add(-time.Hour), ApprovedAt: reopenedStart.Add(-time.Minute)}}
	snap := &Snapshot{Repo: "acme/app", Number: 7, State: PROpen, HeadSHA: "head-a", HeadChecks: ChecksSuccess}
	activity := &Activity{HeadSHA: "head-a", Viewer: "example[bot]", Visibility: "PRIVATE", Author: Author{Login: "pat"},
		Threads: []Thread{{ID: "T1", Path: "app.go", Line: 3, Comments: comments}}}
	return sl, flow.DefaultReviewSettings(), snap, &ActivityRead{stage: readFull, Activity: activity}
}

func reopenedComment(id, login string, bot bool, body string, minutes int) Comment {
	return Comment{ID: id, URL: "https://example.com/" + id, Author: Author{Login: login, Person: !bot, Bot: bot}, Body: body,
		CreatedAt: reopenedStart.Add(time.Duration(minutes) * time.Minute)}
}

func reopenedStatus(t *testing.T, sl flow.Slice, settings flow.ReviewSettings, snap *Snapshot, read *ActivityRead, now time.Time) string {
	t.Helper()
	status, err := explainReview(sl, settings, "lee", snap, read, now, func(string) (bool, error) { return true, nil }, approvalCover{})
	if err != nil {
		t.Fatal(err)
	}
	return renderReviewStatus(status, settings.Command)
}

func TestReviewerReplyAfterAnswerReopensThread(t *testing.T) {
	opener := reopenedComment("C1", "sam", false, "This drops the error", 0)
	pushback := reopenedComment("C3", "sam", false, "Not fixed", 2)
	for _, middle := range []Comment{
		reopenedComment("C2", "pat", false, "Fixed in the latest push", 1),
		reopenedComment("C2", "example", true, "Fixed in the latest push", 1),
		reopenedComment("C2", "Lee", false, "Fixed in the latest push", 1),
	} {
		t.Run(middle.Author.Login, func(t *testing.T) {
			sl, settings, snap, read := reopenedFixture(opener, middle, pushback)
			for name, settled := range map[string]func(flow.ReviewSettings, flow.Slice, string, *Snapshot, *ActivityRead, func(string) (bool, error)) (HumanReviewResult, error){
				"ReviewSettled": ReviewSettled, "ReviewEntrySettled": ReviewEntrySettled,
			} {
				if got, err := settled(settings, sl, "lee", snap, read, nil); err != nil || got.Readiness != ReadinessNotReady || got.Reason != flow.ReviewThreadsReason {
					t.Fatalf("%s = %+v, %v; want the review entry held", name, got, err)
				}
			}
			want := []flow.HeldThread{{ID: "T1", URL: opener.URL, Path: "app.go", Line: 3}}
			if threads, err := UnansweredThreads(settings, sl, "lee", snap, read, nil); err != nil || !slices.Equal(threads, want) {
				t.Fatalf("unanswered = %+v, %v; want %+v", threads, err, want)
			}
			now := pushback.CreatedAt.Add(time.Duration(settings.QuietSeconds) * time.Second)
			f, err := assessFeedback(sl, settings, "lee", snap, read, now, nil, approvalCover{})
			if err != nil || !f.Known || !f.pending() || !f.LatestAt.Equal(pushback.CreatedAt) || now.Before(f.LatestAt.Add(time.Duration(settings.QuietSeconds)*time.Second)) {
				t.Fatalf("feedback = %+v, %v; want the reopened thread pending past its quiet period", f, err)
			}
			if len(f.Comments) != 1 || f.Comments[0].ID != "T1" || !strings.Contains(f.Comments[0].Text, "sam: Not fixed") {
				t.Fatalf("rework brief = %+v; want the reopened thread with the reviewer's reply", f.Comments)
			}
			if body := reopenedStatus(t, sl, settings, snap, read, now); strings.Contains(body, repliedReason) || body == clearedReviewStatus+"\n\n"+statusMarker {
				t.Fatalf("status for a reopened thread:\n%s", body)
			}
		})
	}
}

func TestAuthorLastWordIsNotCleanAndStartsNoRework(t *testing.T) {
	opener := reopenedComment("C1", "sam", false, "This drops the error", 0)
	pushback := reopenedComment("C3", "sam", false, "Not fixed", 2)
	for name, comments := range map[string][]Comment{
		"author reply":         {opener, reopenedComment("C2", "pat", false, "Fixed in the latest push", 1)},
		"author answers again": {opener, reopenedComment("C2", "pat", false, "Fixed", 1), pushback, reopenedComment("C4", "pat", false, "Fixed now", 3)},
		"tied pushback":        {opener, reopenedComment("C2", "pat", false, "Fixed", 2), pushback},
	} {
		t.Run(name, func(t *testing.T) {
			sl, settings, snap, read := reopenedFixture(comments...)
			if got, err := ReviewEntrySettled(settings, sl, "lee", snap, read, nil); err != nil || got.Readiness != ReadinessReady {
				t.Fatalf("settled = %+v, %v; want the entry hold unchanged", got, err)
			}
			if threads, err := UnansweredThreads(settings, sl, "lee", snap, read, nil); err != nil || len(threads) != 0 {
				t.Fatalf("unanswered = %+v, %v", threads, err)
			}
			now := reopenedStart.Add(time.Hour)
			if f, err := assessFeedback(sl, settings, "lee", snap, read, now, nil, approvalCover{}); err != nil || !f.Known || f.pending() || f.Command != nil {
				t.Fatalf("feedback = %+v, %v; want no rework", f, err)
			}
			body := reopenedStatus(t, sl, settings, snap, read, now)
			want := "**Not acting on, and why**\n- [thread on `app.go`](https://example.com/C1): " + repliedReason + "\n"
			if !strings.Contains(body, want) || body == clearedReviewStatus+"\n\n"+statusMarker {
				t.Fatalf("status:\n%s\nwant line %q", body, want)
			}
		})
	}
}

func TestResolvedThreadIsAnsweredInAnyReplyOrder(t *testing.T) {
	opener := reopenedComment("C1", "sam", false, "This drops the error", 0)
	reply := reopenedComment("C2", "pat", false, "Fixed", 1)
	pushback := reopenedComment("C3", "sam", false, "Not fixed", 2)
	for name, comments := range map[string][]Comment{
		"reviewer only":                {opener},
		"reviewer then author":         {opener, reply},
		"reviewer, author, reviewer":   {opener, reply, pushback},
		"listed out of order":          {pushback, opener, reply},
		"reviewer then another person": {opener, reopenedComment("C2", "rev", false, "Agreed", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			sl, settings, snap, read := reopenedFixture(comments...)
			read.Activity.Threads[0].Resolved = true
			if got, err := ReviewSettled(settings, sl, "lee", snap, read, nil); err != nil || got.Readiness != ReadinessReady {
				t.Fatalf("settled = %+v, %v", got, err)
			}
			if threads, err := UnansweredThreads(settings, sl, "lee", snap, read, nil); err != nil || len(threads) != 0 {
				t.Fatalf("unanswered = %+v, %v", threads, err)
			}
			now := reopenedStart.Add(time.Hour)
			if f, err := assessFeedback(sl, settings, "lee", snap, read, now, nil, approvalCover{}); err != nil || f.pending() {
				t.Fatalf("feedback = %+v, %v", f, err)
			}
			if body := reopenedStatus(t, sl, settings, snap, read, now); body != clearedReviewStatus+"\n\n"+statusMarker {
				t.Fatalf("status:\n%s", body)
			}
		})
	}
}

func TestReopeningReplyBeforeTriggerFloorIsCarried(t *testing.T) {
	opener := reopenedComment("C1", "sam", false, "This drops the error", 0)
	reply := reopenedComment("C2", "pat", false, "Fixed in the latest push", 1)
	pushback := reopenedComment("C3", "sam", false, "Not fixed", 2)
	sl, settings, snap, read := reopenedFixture(opener, reply, pushback)
	sl.PR.HeadSeenAt = pushback.CreatedAt.Add(time.Minute)
	sl.PR.ApprovedAt = pushback.CreatedAt.Add(2 * time.Minute)
	if anchor, _, _ := reviewTriggerFloor(sl); !pushback.CreatedAt.Before(anchor) {
		t.Fatalf("fixture floor %v is not after the reopening reply", anchor)
	}
	now := sl.PR.ApprovedAt.Add(time.Hour)
	f, err := assessFeedback(sl, settings, "lee", snap, read, now, nil, approvalCover{})
	if err != nil || !f.Known || !f.pending() {
		t.Fatalf("feedback = %+v, %v; want the reopened thread carried", f, err)
	}
	if len(f.Comments) != 1 || f.Comments[0].ID != "T1" || !strings.Contains(f.Comments[0].Text, "sam: Not fixed") {
		t.Fatalf("rework brief = %+v; want the reopened thread", f.Comments)
	}
	sl.Status = flow.SlicePROpen
	if got, err := ReviewEntrySettled(settings, sl, "lee", snap, read, nil); err != nil || got.Readiness != ReadinessNotReady {
		t.Fatalf("settled = %+v, %v; want the review entry held", got, err)
	}
}

// A later comment by the item owner or the PR author on a reopen-eligible resolved thread is not
// pushback for the poller, so the status comment must leave the thread answered as well.
func TestStatusTreatsOwnerAndAuthorCommentOnResolvedThreadLikeThePoller(t *testing.T) {
	opener := reopenedComment("C1", "sam", false, "This drops the error", 0)
	reply := reopenedComment("C2", "example", true, "Fixed in the latest push\n\n<!-- metronome:reply r1 C1 -->", 1)
	for name, tc := range map[string]struct {
		later   Comment
		cleared bool
	}{
		"item owner": {later: reopenedComment("C3", "lee", false, "Looks good to me", 2), cleared: true},
		"PR author":  {later: reopenedComment("C3", "pat", false, "Thanks", 2), cleared: true},
		"reviewer":   {later: reopenedComment("C3", "sam", false, "Not fixed", 2), cleared: false},
	} {
		t.Run(name, func(t *testing.T) {
			sl, settings, snap, read := reopenedFixture(opener, reply, tc.later)
			settings.ResolvedReplies = flow.ResolvedRepliesAny
			thread := &read.Activity.Threads[0]
			thread.Resolved, thread.ResolvedBy = true, "rev"
			canWrite := func(string) (bool, error) { return true, nil }
			pushback, err := reopenPushback(*thread, sl, settings, "lee", read.Activity, canWrite)
			if err != nil {
				t.Fatal(err)
			}
			if got := pushback == nil; got != tc.cleared {
				t.Fatalf("poller pushback = %+v; want none: %v", pushback, tc.cleared)
			}
			now := reopenedStart.Add(time.Hour)
			body := reopenedStatus(t, sl, settings, snap, read, now)
			if got := body == clearedReviewStatus+"\n\n"+statusMarker; got != tc.cleared {
				t.Fatalf("status cleared = %v, want %v:\n%s", got, tc.cleared, body)
			}
		})
	}
}
