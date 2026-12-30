package github

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func reopenThread(resolvedBy string, laterAuthor Author) Thread {
	at := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	return Thread{ID: "T1", Resolved: true, ResolvedBy: resolvedBy, Comments: []Comment{
		{ID: "C1", Author: Author{Login: "reviewer", Person: true}, CreatedAt: at},
		{ID: "C2", Author: Author{Login: "metronome", Person: true}, Body: "Addressed. " + replyMarker + " r1 C1 -->", CreatedAt: at.Add(time.Minute)},
		{ID: "C3", Author: laterAuthor, Body: "still wrong", CreatedAt: at.Add(2 * time.Minute)},
	}}
}

func TestPollerResolvedThreadReopensOnTrustedPushback(t *testing.T) {
	counted := func(Comment) (bool, error) { return true, nil }
	reviewer := Author{Login: "reviewer", Person: true}
	cases := []struct {
		name       string
		thread     Thread
		wantAnswer bool
	}{
		{"poller resolved, reviewer pushback", reopenThread("metronome", reviewer), false},
		{"person resolved", reopenThread("someone", reviewer), true},
		{"unreadable resolver", reopenThread("", reviewer), true},
	}
	for _, tc := range cases {
		got, err := answeredOpen(tc.thread, nil, "metronome", counted)
		got = got || settledResolved(tc.thread, "metronome")
		if err != nil || got != tc.wantAnswer {
			t.Fatalf("%s: answered %v err %v", tc.name, got, err)
		}
	}
	untrusted := func(Comment) (bool, error) { return false, nil }
	if got, _ := answeredOpen(reopenThread("metronome", reviewer), nil, "metronome", untrusted); !got {
		t.Fatal("untrusted comment reopened the thread")
	}
}

func TestReopenCappedUsesRecordedCount(t *testing.T) {
	thread := reopenThread("metronome", Author{Login: "reviewer", Person: true})
	settings := flow.DefaultReviewSettings()
	sl := flow.Slice{ThreadReopens: map[string]flow.ThreadReopen{"T1": {Count: 1}}}
	if reopenCapped(sl, settings, thread, "metronome") {
		t.Fatal("capped below the cap")
	}
	sl.ThreadReopens["T1"] = flow.ThreadReopen{Count: settings.ReopenCap}
	if !reopenCapped(sl, settings, thread, "metronome") {
		t.Fatal("not capped at the cap")
	}
	if reopenCapped(sl, settings, reopenThread("someone", Author{}), "metronome") {
		t.Fatal("a person's resolution is capped")
	}
}

func TestParseActivityReadsResolver(t *testing.T) {
	data := []byte(`{"data":{"viewer":{"login":"metronome"},"repository":{"visibility":"PUBLIC","pullRequest":{"reviewDecision":"","headRefOid":"abc","reviewThreads":{"nodes":[{"id":"T1","isResolved":true,"resolvedBy":{"login":"metronome"},"comments":{"nodes":[]}},{"id":"T2","isResolved":true,"resolvedBy":null,"comments":{"nodes":[]}}]},"comments":{"nodes":[]},"reviews":{"nodes":[]}}}}}`)
	activity, err := ParseActivity(data)
	if err != nil || len(activity.Threads) != 2 || activity.Threads[0].ResolvedBy != "metronome" || activity.Threads[1].ResolvedBy != "" {
		t.Fatalf("%v %+v", err, activity)
	}
}

func TestStatusCommentListsReopenedAndCappedThreads(t *testing.T) {
	opener := reopenedComment("C1", "sam", false, "This drops the error", 0)
	answer := reopenedComment("C2", "example", true, "Fixed.\n"+replyMarker+" r1 C1 -->", 1)
	pushback := reopenedComment("C3", "sam", false, "Not fixed", 2)
	sl, settings, snap, read := reopenedFixture(opener, answer, pushback)
	read.Activity.Threads[0].Resolved, read.Activity.Threads[0].ResolvedBy = true, "example[bot]"
	now := pushback.CreatedAt.Add(time.Hour)
	sl.Status, sl.Rework, sl.ReviewComments = flow.SliceQueued, true, []flow.ReviewComment{{ID: "T1"}}
	body := reopenedStatus(t, sl, settings, snap, read, now)
	if !strings.Contains(body, "queued for rework") || strings.Contains(body, "Not acting on") {
		t.Fatalf("reopened thread not listed as feedback being acted on:\n%s", body)
	}
	sl.ThreadReopens = map[string]flow.ThreadReopen{"T1": {Count: settings.ReopenCap}}
	sl.Status, sl.Rework, sl.ReviewComments = flow.SliceApproved, false, nil
	body = reopenedStatus(t, sl, settings, snap, read, now)
	if !strings.Contains(body, "Not acting on, and why") || !strings.Contains(body, "reopen cap of 2 is reached") {
		t.Fatalf("capped thread not listed under what is not acted on:\n%s", body)
	}
}
