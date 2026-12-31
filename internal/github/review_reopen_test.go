package github

import (
	"context"
	"encoding/json"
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

func resolvedReplies(mode string) flow.ReviewSettings {
	settings := flow.DefaultReviewSettings()
	settings.ResolvedReplies = mode
	return settings
}

func TestResolvedThreadReopensOnTrustedPushbackByMode(t *testing.T) {
	counted := func(Comment) (bool, error) { return true, nil }
	reviewer := Author{Login: "reviewer", Person: true}
	cases := []struct {
		name   string
		thread Thread
		// answered under ignore, poller and any
		ignore, poller, any bool
	}{
		{"poller resolved, reviewer pushback", reopenThread("metronome", reviewer), true, false, false},
		{"person resolved", reopenThread("someone", reviewer), true, true, false},
		{"unreadable resolver", reopenThread("", reviewer), true, true, false},
	}
	for _, tc := range cases {
		for mode, want := range map[string]bool{"": tc.ignore, flow.ResolvedRepliesIgnore: tc.ignore, flow.ResolvedRepliesPoller: tc.poller, flow.ResolvedRepliesAny: tc.any} {
			settings := resolvedReplies(mode)
			got, err := answeredOpen(tc.thread, nil, settings, "metronome", counted)
			got = got || settledResolved(tc.thread, settings, "metronome")
			if err != nil || got != want {
				t.Fatalf("%s under %q: answered %v err %v, want %v", tc.name, mode, got, err, want)
			}
		}
	}
	untrusted := func(Comment) (bool, error) { return false, nil }
	for _, mode := range []string{flow.ResolvedRepliesPoller, flow.ResolvedRepliesAny} {
		for _, resolver := range []string{"metronome", "someone"} {
			settings := resolvedReplies(mode)
			thread := reopenThread(resolver, reviewer)
			got, _ := answeredOpen(thread, nil, settings, "metronome", untrusted)
			if !got && !settledResolved(thread, settings, "metronome") {
				t.Fatalf("untrusted comment reopened the thread resolved by %s under %s", resolver, mode)
			}
		}
	}
}

func TestReopenCappedUsesRecordedCount(t *testing.T) {
	thread := reopenThread("metronome", Author{Login: "reviewer", Person: true})
	settings := resolvedReplies(flow.ResolvedRepliesPoller)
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
	if !reopenCapped(sl, resolvedReplies(flow.ResolvedRepliesAny), reopenThread("someone", Author{}), "metronome") {
		t.Fatal("a person's resolution is not capped under any")
	}
	if reopenCapped(sl, flow.DefaultReviewSettings(), thread, "metronome") {
		t.Fatal("the reopen cap applied under ignore")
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
	settings.ResolvedReplies = flow.ResolvedRepliesPoller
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
	settings := resolvedReplies(flow.ResolvedRepliesPoller)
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
	settings = flow.DefaultReviewSettings()
	if got := read(nil); len(got) != 0 {
		t.Fatalf("a poller-resolved thread gave live entries %v under ignore", got)
	}
}

func TestLiveReviewEntriesSkipTheItemOwnersCommentOnAResolvedThread(t *testing.T) {
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	read := func(mode string, later Author) []string {
		t.Helper()
		thread := Thread{ID: "T1", Resolved: true, ResolvedBy: "example[bot]", Comments: []Comment{
			{ID: "C1", Author: Author{Login: "sam", Person: true}, Body: "Please add a test", CreatedAt: at.Add(-30 * time.Minute)},
			{ID: "C2", Author: Author{Login: "example[bot]", Bot: true}, Body: "Added.\n" + replyMarker + " r1 C1 -->", CreatedAt: at.Add(-20 * time.Minute)},
			{ID: "C3", Author: later, Body: "Looks fine to me", CreatedAt: at.Add(-10 * time.Minute)},
		}}
		activity := &Activity{Viewer: "example[bot]", HeadSHA: "head", Visibility: "PRIVATE", Author: Author{Login: "pat"}, Threads: []Thread{thread}}
		scope := flow.ReviewScope{Repo: "acme/app", Number: 7, HeadSHA: "head", SliceID: "I1.1", FirstSeenAt: at.Add(-time.Hour), Cutoff: at, Settings: resolvedReplies(mode), Live: true, ItemOwner: "olive"}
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
	for _, mode := range []string{flow.ResolvedRepliesPoller, flow.ResolvedRepliesAny} {
		if got := read(mode, Author{Login: "olive", Person: true}); len(got) != 0 {
			t.Fatalf("under %s the item owner's comment reopened the thread on the live path: %v", mode, got)
		}
		if got := read(mode, Author{Login: "sam", Person: true}); !slices.Equal(got, []string{"T1"}) {
			t.Fatalf("under %s a trusted reviewer's pushback gave %v, want T1", mode, got)
		}
	}
	for _, login := range []string{"olive", "sam"} {
		if got := read(flow.ResolvedRepliesIgnore, Author{Login: login, Person: true}); len(got) != 0 {
			t.Fatalf("under ignore %s's comment on a resolved thread gave live entries %v", login, got)
		}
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
		"the app resolved it, reported User":   {thread("example[bot]", "User"), "example[bot]", true},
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
	if pollerResolved(slug, "example[bot]") || !settledResolved(slug, resolvedReplies(flow.ResolvedRepliesPoller), "example[bot]") {
		t.Fatal("a User-typed resolver named like the app's slug read as the poller")
	}
}

// GitHub's GraphQL schema types PullRequestReviewThread.resolvedBy as User, the same type
// as viewer, so an app's own resolution reads back in the viewer's User-shaped form. This
// drives the parsed wire shape end to end: the app's resolution, whether reported User-typed
// with the viewer's login or Bot-typed with the bare app slug, counts as the poller's and a
// reviewer's later pushback starts rework; a User-typed resolver named like the app's slug
// stays a person whose resolution settles the thread.
func TestParsedAppResolutionReopensOnPushback(t *testing.T) {
	reply, err := json.Marshal("Addressed.\n" + replyMarker + " r1 C1 -->")
	if err != nil {
		t.Fatal(err)
	}
	node := func(id, resolver string) string {
		return `{"id":"` + id + `","isResolved":true,"resolvedBy":` + resolver + `,"comments":{"nodes":[` +
			`{"id":"C1","body":"Please add a test","createdAt":"2025-01-01T00:00:00Z","author":{"login":"reviewer","__typename":"User"}},` +
			`{"id":"C2","body":` + string(reply) + `,"createdAt":"2025-01-01T00:01:00Z","author":{"login":"example","__typename":"Bot"}},` +
			`{"id":"C3","body":"still wrong","createdAt":"2025-01-01T00:02:00Z","author":{"login":"reviewer","__typename":"User"}}]}}`
	}
	data := []byte(`{"data":{"viewer":{"login":"example[bot]"},"repository":{"visibility":"PUBLIC","pullRequest":{"reviewDecision":"","headRefOid":"abc","reviewThreads":{"nodes":[` +
		node("viewer", `{"login":"example[bot]","__typename":"User"}`) + `,` +
		node("slug", `{"login":"example","__typename":"Bot"}`) + `,` +
		node("person", `{"login":"example","__typename":"User"}`) + `,` +
		node("unread", `null`) +
		`]},"comments":{"nodes":[]},"reviews":{"nodes":[]}}}}}`)
	activity, err := ParseActivity(data)
	if err != nil || len(activity.Threads) != 4 {
		t.Fatalf("%v %+v", err, activity)
	}
	counted := func(comment Comment) (bool, error) { return comment.ID == "C3", nil }
	for index, want := range []struct {
		poller   bool
		answered bool
	}{{true, false}, {true, false}, {false, true}, {false, true}} {
		thread := activity.Threads[index]
		if got := pollerResolved(thread, activity.Viewer); got != want.poller {
			t.Errorf("%s: pollerResolved = %v, want %v (resolver %q typed %q)", thread.ID, got, want.poller, thread.ResolvedBy, thread.ResolverType)
		}
		settings := resolvedReplies(flow.ResolvedRepliesPoller)
		answered, err := answeredOpen(thread, nil, settings, activity.Viewer, counted)
		answered = answered || settledResolved(thread, settings, activity.Viewer)
		if err != nil || answered != want.answered {
			t.Errorf("%s: answered = %v err %v, want %v", thread.ID, answered, err, want.answered)
		}
		// Under ignore, the default, every resolved thread stays answered whoever resolved it.
		if !settledResolved(thread, flow.DefaultReviewSettings(), activity.Viewer) {
			t.Errorf("%s: a resolved thread was not answered under ignore", thread.ID)
		}
	}
}
