package github

import (
	"context"
	"slices"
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
	data := []byte(`{"data":{"viewer":{"login":"metronome"},"repository":{"visibility":"PUBLIC","pullRequest":{"reviewDecision":"","headRefOid":"abc","reviewThreads":{"nodes":[{"id":"T1","isResolved":true,"resolvedBy":{"login":"metronome","__typename":"Bot"},"comments":{"nodes":[]}},{"id":"T2","isResolved":true,"resolvedBy":null,"comments":{"nodes":[]}}]},"comments":{"nodes":[]},"reviews":{"nodes":[]}}}}}`)
	activity, err := ParseActivity(data)
	if err != nil || len(activity.Threads) != 2 || activity.Threads[0].ResolvedBy != "metronome" || activity.Threads[0].ResolverType != "Bot" || activity.Threads[1].ResolvedBy != "" || activity.Threads[1].ResolverType != "" {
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

type capSource struct{ activity *Activity }

func (s capSource) Activity(context.Context, string, int) (*Activity, error) { return s.activity, nil }
func (s capSource) CanWrite(context.Context, string, string) (bool, error)   { return true, nil }
func (s capSource) ReplyToThread(context.Context, string, int, string, string) (string, error) {
	panic("write")
}
func (s capSource) ResolveThread(context.Context, string, string) error { panic("write") }
func (s capSource) CommentOnPR(context.Context, string, int, string) (string, error) {
	panic("write")
}

func TestLiveReviewEntriesHonorTheReopenCap(t *testing.T) {
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	thread := Thread{ID: "T1", Resolved: true, ResolvedBy: "example[bot]", Comments: []Comment{
		{ID: "C1", Author: Author{Login: "sam", Person: true}, Body: "Please add a test", CreatedAt: at.Add(-30 * time.Minute)},
		{ID: "C2", Author: Author{Login: "example[bot]", Bot: true}, Body: "Added.\n" + replyMarker + " r1 C1 -->", CreatedAt: at.Add(-20 * time.Minute)},
		{ID: "C3", Author: Author{Login: "sam", Person: true}, Body: "That does not fix it", CreatedAt: at.Add(-10 * time.Minute)},
	}}
	settings := flow.DefaultReviewSettings()
	read := func(reopens map[string]flow.ThreadReopen) []string {
		t.Helper()
		activity := &Activity{Viewer: "example[bot]", HeadSHA: "head", Visibility: "PRIVATE", Author: Author{Login: "pat"}, Threads: []Thread{thread}}
		scope := flow.ReviewScope{Repo: "acme/app", Number: 7, HeadSHA: "head", SliceID: "I1.1", FirstSeenAt: at.Add(-time.Hour), Cutoff: at, Settings: settings, Live: true, ThreadReopens: reopens}
		entries, err := (LiveReviews{Source: capSource{activity}}).LiveReviewEntries(context.Background(), scope)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, entry := range entries {
			ids = append(ids, entry.ID)
		}
		return ids
	}
	if got := read(nil); !slices.Equal(got, []string{"T1"}) {
		t.Fatalf("an uncapped poller-resolved thread gave %v, want T1", got)
	}
	if got := read(map[string]flow.ThreadReopen{"T1": {Count: settings.ReopenCap, CommentID: "C0"}}); len(got) != 0 {
		t.Fatalf("a capped thread gave live entries %v", got)
	}
	if got := read(map[string]flow.ThreadReopen{"T1": {Count: settings.ReopenCap, CommentID: "C3"}}); !slices.Equal(got, []string{"T1"}) {
		t.Fatalf("the last recorded reopening gave %v, want T1", got)
	}
}

func TestResolverIsViewerKeysOnTheResolversIdentity(t *testing.T) {
	thread := func(login, kind string) Thread { return Thread{Resolved: true, ResolvedBy: login, ResolverType: kind} }
	for name, tc := range map[string]struct {
		thread Thread
		viewer string
		want   bool
	}{
		"the app resolved it":                  {thread("example", "Bot"), "example[bot]", true},
		"the app resolved it, suffixed login":  {thread("example[bot]", "Bot"), "example[bot]", true},
		"person named like the app (User)":     {thread("example", "User"), "example[bot]", false},
		"type unreported, suffixed bot login":  {thread("example[bot]", ""), "example[bot]", true},
		"type unreported, plain login":         {thread("example", ""), "example[bot]", false},
		"a person resolved it for a user poll": {thread("example", "User"), "example", true},
		"another person for a user poll":       {thread("acme", "User"), "example", false},
		"another user reported as User":        {thread("other", "User"), "example[bot]", false},
		"another bot":                          {thread("other", "Bot"), "example[bot]", false},
		"unreadable resolver":                  {thread("", ""), "example[bot]", false},
	} {
		if got := resolverIsViewer(tc.thread, tc.viewer); got != tc.want {
			t.Errorf("%s: resolverIsViewer = %v, want %v", name, got, tc.want)
		}
	}
	person := reopenThread("acme", Author{Login: "reviewer", Person: true})
	person.ResolverType = "User"
	person.Comments[1].Author = Author{Login: "example[bot]", Bot: true}
	if pollerResolved(person, "example[bot]") {
		t.Fatal("a person's resolution read as the poller's")
	}
	for _, tc := range []struct{ login, kind string }{{"example", "Bot"}, {"example[bot]", "Bot"}, {"example[bot]", ""}} {
		app := reopenThread(tc.login, Author{Login: "reviewer", Person: true})
		app.ResolverType = tc.kind
		app.Comments[1].Author = Author{Login: "example[bot]", Bot: true}
		if !pollerResolved(app, "example[bot]") {
			t.Fatalf("the app's own resolution by %q reported as %q was not read as the poller's", tc.login, tc.kind)
		}
	}
	slug := reopenThread("example", Author{Login: "reviewer", Person: true})
	slug.ResolverType = "User"
	slug.Comments[1].Author = Author{Login: "example[bot]", Bot: true}
	if pollerResolved(slug, "example[bot]") || !settledResolved(slug, "example[bot]") {
		t.Fatal("a User-typed resolver named like the app's slug read as the poller")
	}
}
