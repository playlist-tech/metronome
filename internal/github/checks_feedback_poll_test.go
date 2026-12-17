package github_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func (test *commandPoll) failChecks(events ...string) {
	test.t.Helper()
	test.snap.HeadChecks = github.ChecksFailure
	test.poll(events...)
	sl := slice(test.t, test.engine)
	if !sl.WaitsOnChecksRework() || sl.FailedHead != test.snap.HeadSHA {
		test.t.Fatalf("setup: %+v", sl)
	}
}

func carriedIDs(comments []flow.ReviewComment) []string {
	var ids []string
	for _, comment := range comments {
		ids = append(ids, comment.ID)
	}
	return ids
}

func TestPollChecksFailedReworkCarriesTrustedFeedback(t *testing.T) {
	for _, kind := range []string{"thread", "conversation", "review"} {
		t.Run(kind, func(t *testing.T) {
			test := newCommandPoll(t, true)
			test.triageComment(kind)
			test.failChecks("checks")
			if sl := slice(t, test.engine); len(sl.ReviewComments) != 0 {
				t.Fatalf("comments carried inside the quiet period: %+v", sl.ReviewComments)
			}
			test.clock = test.clock.Add(10 * time.Minute)
			out := test.poll("review-rework")
			req := out.Recorded[0].Request
			if req.Trigger != flow.ReviewTriggerChecks || req.HeadSHA != "head-a" || len(req.Comments) != 1 || req.Comments[0].Kind != kind {
				t.Fatalf("carry request: %+v", req)
			}
			test.wantReactions(map[string]int{"C1": 1})
			sl := slice(t, test.engine)
			if sl.Status != flow.SliceStalled || sl.ReworkReason != flow.ResumeChecksFailed || sl.Resume != flow.ResumeChecksFailed || sl.ReviewTrigger != "" ||
				!slices.Equal(carriedIDs(sl.ReviewComments), carriedIDs(req.Comments)) {
				t.Fatalf("slice: %+v", sl)
			}
			test.clock = test.clock.Add(10 * time.Minute)
			test.poll()
			history := test.brief(test.claim())
			if history.Reason != flow.ResumeChecksFailed || history.ReworkReason != flow.ResumeChecksFailed || history.FailedHead != "head-a" ||
				!slices.Equal(carriedIDs(history.ReviewComments), carriedIDs(req.Comments)) || history.ReviewCommentsNotice != api.ReviewCommentsNotice {
				t.Fatalf("brief: %+v", history)
			}
		})
	}
}

func TestPollChecksFailedWithoutFeedbackIsUnchanged(t *testing.T) {
	test := newCommandPoll(t, true)
	test.reviews.activity.Conversation = []github.Comment{{ID: "X1", Author: github.Author{Login: "outsider[bot]", Bot: true}, Body: "Untrusted note", CreatedAt: test.clock.Add(time.Second)}}
	seq := test.engine.LastSeq()
	test.failChecks("checks")
	events := test.engine.EventsAfter(seq, 100)
	if len(events) != 1 || events[0].Type != flow.EvChecksCompleted {
		t.Fatalf("events: %+v", events)
	}
	if got, want := string(events[0].Data), `{"slice_id":"I1.1","head_sha":"head-a","success":false,"failing":{}}`; got != want {
		t.Fatalf("checks_completed = %s, want %s", got, want)
	}
	for range 2 {
		test.clock = test.clock.Add(20 * time.Minute)
		test.poll()
	}
	if after := test.engine.EventsAfter(seq, 100); len(after) != 1 {
		t.Fatalf("carry recorded events without trusted feedback: %+v", after)
	}
	run := test.claim()
	var brief api.Brief
	if err := test.poller.Client.Get(t.Context(), "/v1/runs/"+run.RunID+"/brief", &brief); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(brief.History)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"runner_notes": `[]`, "review_trigger": `""`, "rework_by": `""`, "review_comments": `[]`, "review_comments_notice": `""`,
		"reason": `"checks_failed"`, "rework": `true`, "rework_reason": `"checks_failed"`, "failed_head": `"head-a"`,
		"review_commands": `[]`, "review_commands_omitted": `0`, "review_comments_omitted": `0`,
	}
	for key, value := range want {
		if got := string(fields[key]); got != value {
			t.Fatalf("brief history %s = %s, want %s (%s)", key, got, value, raw)
		}
	}
	for _, key := range []string{"review_comments_unstored", "review_pages", "review_pages_live", "review_page"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("brief history carries %s: %s", key, raw)
		}
	}
}

func TestPollChecksFailedAfterApprovalCarriesTrustedFeedback(t *testing.T) {
	test := newCommandPoll(t, true)
	test.approveTriage()
	test.triageComment("thread")
	test.snap.HeadChecks = github.ChecksFailure
	test.poll("checks", "checks-rerun", "pr-rework")
	if sl := slice(t, test.engine); sl.Status != flow.SliceQueued || sl.ReworkReason != flow.ResumeChecksFailedAfterApproval || len(sl.ReviewComments) != 0 {
		t.Fatalf("approval rework: %+v", sl)
	}
	test.clock = test.clock.Add(10 * time.Minute)
	out := test.poll("review-rework")
	if req := out.Recorded[0].Request; req.Trigger != flow.ReviewTriggerChecks || !slices.Equal(carriedIDs(req.Comments), []string{"T1"}) {
		t.Fatalf("carry request: %+v", req)
	}
	history := test.brief(test.claim())
	if history.ReworkReason != flow.ResumeChecksFailedAfterApproval || !slices.Equal(carriedIDs(history.ReviewComments), []string{"T1"}) {
		t.Fatalf("brief: %+v", history)
	}
}

func trustedFeedbackFixture(test *commandPoll, overCap bool) {
	test.clock = test.clock.Add(time.Minute)
	at := test.clock
	person := github.Author{Login: "rev", Person: true}
	outsider := github.Author{Login: "outsider[bot]", Bot: true}
	activity := &test.reviews.activity
	activity.Threads = []github.Thread{
		{ID: "T1", Path: "app.go", Line: 3, Comments: []github.Comment{{ID: "T1-c", Author: person, Body: "Handle nil", URL: "https://example.com/T1", CreatedAt: at}}},
		{ID: "T2", Path: "app.go", Line: 5, Comments: []github.Comment{{ID: "T2-c", Author: outsider, Body: "Untrusted thread", CreatedAt: at}}},
		{ID: "T4", Path: "app.go", Line: 7, Resolved: true, Comments: []github.Comment{{ID: "T4-c", Author: person, Body: "Resolved already", CreatedAt: at}}},
	}
	activity.Conversation = []github.Comment{
		{ID: "C1", Author: person, Body: "Log the retry", URL: "https://example.com/C1", CreatedAt: at},
		{ID: "X1", Author: outsider, Body: "Untrusted conversation", CreatedAt: at},
	}
	activity.ReviewBodies = []github.ReviewBody{
		{Comment: github.Comment{ID: "R1", Author: person, Body: "Rename the flag", URL: "https://example.com/R1", CreatedAt: at}, State: github.ReviewCommented, CommitSHA: test.snap.HeadSHA},
		{Comment: github.Comment{ID: "X2", Author: outsider, Body: "Untrusted review", CreatedAt: at}, State: github.ReviewCommented, CommitSHA: test.snap.HeadSHA},
	}
	if overCap {
		for index := range 250 {
			id := fmt.Sprintf("bulk-%03d", index)
			activity.Conversation = append(activity.Conversation, github.Comment{ID: id, Author: person, Body: "Bulk note", URL: "https://example.com/" + id, CreatedAt: at.Add(-time.Duration(index) * time.Millisecond)})
		}
	}
}

func TestPollChecksFailedCarryMatchesReviewCommentsRework(t *testing.T) {
	for _, overCap := range []bool{false, true} {
		t.Run(fmt.Sprintf("over-cap=%t", overCap), func(t *testing.T) {
			green := newCommandPoll(t, true)
			trustedFeedbackFixture(green, overCap)
			green.poll()
			green.clock = green.clock.Add(10 * time.Minute)
			comments := green.poll("review-rework").Recorded[0].Request
			if comments.Trigger != "comments" {
				t.Fatalf("review_comments rework: %+v", comments)
			}

			red := newCommandPoll(t, true)
			trustedFeedbackFixture(red, overCap)
			red.failChecks("checks")
			red.clock = red.clock.Add(10 * time.Minute)
			carried := red.poll("review-rework").Recorded[0].Request
			if carried.Trigger != flow.ReviewTriggerChecks {
				t.Fatalf("carry: %+v", carried)
			}
			for _, untrusted := range []string{"T2", "T4", "X1", "X2"} {
				if slices.Contains(carriedIDs(carried.Comments), untrusted) || slices.Contains(carriedIDs(carried.Overflow), untrusted) {
					t.Fatalf("carried %s", untrusted)
				}
			}
			if !slices.Equal(carried.Comments, comments.Comments) || !slices.Equal(carried.Overflow, comments.Overflow) || carried.OverflowOmitted != comments.OverflowOmitted {
				t.Fatalf("carry differs from review_comments rework:\n%v %v %d\n%v %v %d", carriedIDs(carried.Comments), carriedIDs(carried.Overflow), carried.OverflowOmitted,
					carriedIDs(comments.Comments), carriedIDs(comments.Overflow), comments.OverflowOmitted)
			}
			if want := 3; !overCap && len(carried.Comments) != want {
				t.Fatalf("carried %v", carriedIDs(carried.Comments))
			}
			if overCap && (len(carried.Comments) != flow.ReviewPageLimit || len(carried.Overflow) != flow.ReviewOverflowLimit || carried.OverflowOmitted != 53) {
				t.Fatalf("over-cap pages %d %d %d", len(carried.Comments), len(carried.Overflow), carried.OverflowOmitted)
			}
			history := red.brief(red.claim())
			if overCap && (history.ReviewPages != 2 || history.ReviewCommentsOmitted != 153 || history.ReviewCommentsUnstored != 53) {
				t.Fatalf("over-cap brief: %+v", history)
			}
		})
	}
}

func TestPollChecksFailedCarryTiming(t *testing.T) {
	thread := func(test *commandPoll, id string) {
		test.reviews.activity.Threads = append(test.reviews.activity.Threads, github.Thread{ID: id, Path: "app.go", Line: 3,
			Comments: []github.Comment{{ID: id + "-c", Author: github.Author{Login: "rev", Person: true}, Body: "Handle nil", CreatedAt: test.clock}}})
	}
	t.Run("quiet before claim", func(t *testing.T) {
		test := newCommandPoll(t, true)
		test.failChecks("checks")
		test.clock = test.clock.Add(time.Minute)
		thread(test, "T1")
		test.poll()
		test.clock = test.clock.Add(10 * time.Minute)
		test.poll("review-rework")
		if history := test.brief(test.claim()); history.ReworkReason != flow.ResumeChecksFailed || !slices.Equal(carriedIDs(history.ReviewComments), []string{"T1"}) {
			t.Fatalf("brief: %+v", history)
		}
	})
	t.Run("quiet after claim", func(t *testing.T) {
		test := newCommandPoll(t, true)
		test.failChecks("checks")
		run := test.claim()
		claimed := test.brief(run)
		test.clock = test.clock.Add(time.Minute)
		thread(test, "T1")
		test.poll()
		test.clock = test.clock.Add(10 * time.Minute)
		test.poll()
		if history := test.brief(run); len(history.ReviewComments) != 0 || !reflect.DeepEqual(history, claimed) {
			t.Fatalf("claimed brief changed: %+v", history)
		}
		test.submit(run)
		test.snap.HeadSHA, test.snap.HeadChecks = "head-b", github.ChecksSuccess
		out := test.poll("pr-opened", "checks", "review-rework")
		if req := out.Recorded[2].Request; req.Trigger != "triage" || !slices.Equal(carriedIDs(req.Comments), []string{"T1"}) {
			t.Fatalf("later round: %+v", req)
		}
	})
}

func TestPollChecksFailedRunRepliesAreNotReworkedAgain(t *testing.T) {
	for _, next := range []github.Checks{github.ChecksSuccess, github.ChecksFailure} {
		t.Run(string(next), func(t *testing.T) {
			test := newCommandPoll(t, true)
			test.clock = test.clock.Add(time.Minute)
			person := github.Author{Login: "rev", Person: true}
			test.reviews.activity.Threads = []github.Thread{{ID: "T1", Path: "app.go", Line: 3, Comments: []github.Comment{{ID: "T1-c", Author: person, Body: "Handle nil", CreatedAt: test.clock}}}}
			test.reviews.activity.Conversation = []github.Comment{{ID: "C2", Author: person, Body: "Log the retry", CreatedAt: test.clock}}
			test.failChecks("checks")
			test.clock = test.clock.Add(10 * time.Minute)
			test.poll("review-rework")
			run := test.claim()
			if history := test.brief(run); !slices.Equal(carriedIDs(history.ReviewComments), []string{"C2", "T1"}) {
				t.Fatalf("brief: %+v", history)
			}
			test.clock = test.clock.Add(time.Minute)
			test.reviews.activity.Threads = append(test.reviews.activity.Threads, github.Thread{ID: "T3", Path: "app.go", Line: 9, Comments: []github.Comment{{ID: "T3-c", Author: person, Body: "Also rename it", CreatedAt: test.clock}}})
			test.submit(run, flow.ReviewReply{Comment: "T1", Addressed: true}, flow.ReviewReply{Comment: "C2", Addressed: true})
			test.snap.HeadSHA, test.snap.HeadChecks = "head-b", next
			test.poll("pr-opened", "checks", "review-replies")
			sl := slice(t, test.engine)
			if test.reviews.resolutions != 1 || !test.reviews.activity.Threads[0].Resolved || !slices.Contains(sl.ReviewHandled, "C2") {
				t.Fatalf("replies: resolutions %d handled %v", test.reviews.resolutions, sl.ReviewHandled)
			}
			test.clock = test.clock.Add(10 * time.Minute)
			out := test.poll("review-rework")
			want := "triage"
			if next == github.ChecksFailure {
				want = flow.ReviewTriggerChecks
			}
			if req := out.Recorded[0].Request; req.Trigger != want || !slices.Equal(carriedIDs(req.Comments), []string{"T3"}) {
				t.Fatalf("second round: %+v", req)
			}
			test.clock = test.clock.Add(10 * time.Minute)
			test.poll()
		})
	}
}

func TestPollChecksFailedCarriedRunWithoutCommitIsGuarded(t *testing.T) {
	test := newCommandPoll(t, true)
	head := strings.Repeat("b", 40)
	test.snap.HeadSHA = head
	test.poll("pr-opened", "checks")
	test.clock = test.clock.Add(time.Minute)
	test.reviews.activity.Conversation = []github.Comment{{ID: "C2", Author: github.Author{Login: "rev", Person: true}, Body: "Log the retry", CreatedAt: test.clock}}
	test.failChecks("checks")
	test.clock = test.clock.Add(10 * time.Minute)
	test.poll("review-rework")
	run := test.claim()
	_, err := test.engine.SubmitHead(t.Context(), "runner", "", run.RunID, "metronome/I1.1", head, []flow.ReviewReply{{Comment: "C2", Reason: "unrelated to the failing check"}}, flow.LiveReplies{})
	if err != nil {
		t.Fatal(err)
	}
	test.poll("review-replies", "review-rework", "rework-guard", "rework-guard")
	sl := slice(t, test.engine)
	if sl.Status != flow.SliceStalled || sl.ReworkReason != flow.ResumeChecksFailed || sl.ReworkGuard == nil || len(sl.ReviewComments) != 0 || !slices.Contains(sl.ReviewHandled, "C2") {
		t.Fatalf("slice: %+v", sl)
	}
	if bodies := strings.Join(test.reviews.conversationBodies, "\n"); !strings.Contains(bodies, "<!-- metronome:reply "+run.RunID+" C2 -->") {
		t.Fatalf("reply not posted: %s", bodies)
	}
	test.clock = test.clock.Add(10 * time.Minute)
	test.poll()
}
