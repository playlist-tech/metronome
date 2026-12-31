package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestResolvesThreadByModeAndOpener(t *testing.T) {
	settings := flow.DefaultReviewSettings()
	settings.TrustedBots = []string{"example-bot"}
	settings.RequiredAIReviewers = []string{"acme-reviewer"}
	settings.AIReviewerAliases = map[string][]string{"acme-reviewer": {"acme-alias"}}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	thread := func(opener Author) Thread {
		return Thread{ID: "T", Comments: []Comment{
			{ID: "reply", Author: Author{Login: "pat", Person: true}, CreatedAt: at.Add(time.Minute)},
			{ID: "opener", Author: opener, CreatedAt: at},
		}}
	}
	openers := []struct {
		name string
		Author
		bot bool
	}{
		{"person", Author{Login: "pat", Person: true}, false},
		{"trusted_bots login", Author{Login: "Example-Bot[bot]"}, true},
		{"required_ai_reviewers login", Author{Login: " ACME-Reviewer[bot]"}, true},
		{"required_ai_reviewers alias", Author{Login: "acme-alias"}, true},
		{"GitHub-reported bot", Author{Login: "lint", Bot: true}, true},
		{"unlisted bot-like login", Author{Login: "lint[bot]"}, false},
	}
	for _, mode := range []string{"", flow.ResolveAll, flow.ResolveBots, flow.ResolveNone} {
		for _, opener := range openers {
			settings.Resolve = mode
			want := mode != flow.ResolveNone && (mode != flow.ResolveBots || opener.bot)
			if got := resolvesThread(settings, thread(opener.Author)); got != want {
				t.Errorf("mode %q, opener %s: resolves %v, want %v", mode, opener.name, got, want)
			}
		}
	}
}

func answeredFixture(at time.Time, viewer string, later ...Comment) Thread {
	comments := []Comment{
		{ID: "C1", Author: Author{Login: "checker[bot]", Bot: true}, Body: "Handle errors", CreatedAt: at},
		{ID: "R1", Author: Author{Login: viewer, Bot: true}, Body: "Answered by run R2 (no code change):\n\n" + replyMarker + " R2 T1 -->", CreatedAt: at.Add(time.Minute)},
	}
	return Thread{ID: "T1", Comments: append(comments, later...)}
}

func TestHumanReviewReadinessIgnoresAnsweredThreadLeftOpen(t *testing.T) {
	settings := flow.DefaultReviewSettings()
	settings.RequiredAIReviewers = []string{"checker"}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	answered := flow.Slice{ReviewAnswered: []flow.AnsweredThread{{Thread: "T1", Reply: "R1"}}}
	for _, test := range []struct {
		name  string
		sl    flow.Slice
		later []Comment
		ready bool
	}{
		{name: "open thread without an answer record", sl: flow.Slice{}},
		{name: "answered and left open", sl: answered, ready: true},
		{name: "answered then a further Metronome reply", sl: answered, ready: true, later: []Comment{{ID: "R2", Author: Author{Login: "example", Bot: true}, Body: replyMarker + " R3 T1 -->", CreatedAt: at.Add(2 * time.Minute)}}},
		{name: "answered then a reviewer replies", sl: answered, later: []Comment{{ID: "C2", Author: Author{Login: "checker[bot]", Bot: true}, Body: "Still wrong", CreatedAt: at.Add(2 * time.Minute)}}},
		{name: "answer record names another reply", sl: flow.Slice{ReviewAnswered: []flow.AnsweredThread{{Thread: "T1", Reply: "gone"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			snap := readApprovalSnapshot(t, foundationApprovalChecks, requiredBuildGreen, approvalCountStatus, requiredReviewState)
			snap.Mergeable, snap.MergeState, snap.ReviewDecision = "MERGEABLE", "BLOCKED", "APPROVED"
			read := &ActivityRead{Activity: &Activity{HeadSHA: "aaa", Viewer: "example[bot]", ReviewDecision: "APPROVED", Threads: []Thread{answeredFixture(at, "example", test.later...)},
				ReviewBodies: []ReviewBody{{Comment: Comment{Author: Author{Login: "checker"}}, CommitSHA: "aaa", State: ReviewCommented}}}}
			if legacy := HumanReviewReadiness(settings, flow.MergeSettings{}, snap, read); legacy.Reason != "a required reviewer's thread is unresolved" {
				t.Fatalf("readiness without a slice %+v, want the unresolved-thread hold", legacy)
			}
			got := SliceHumanReviewReadiness(test.sl, settings, flow.MergeSettings{}, snap, read)
			if test.ready && got.Readiness != ReadinessReady {
				t.Fatalf("readiness %+v, want ready", got)
			}
			if !test.ready && (got.Readiness != ReadinessNotReady || got.Reason != "a required reviewer's thread is unresolved") {
				t.Fatalf("readiness %+v, want the unresolved-thread hold", got)
			}
		})
	}
}

func TestMergeGateAcceptsAnsweredThreadLeftOpen(t *testing.T) {
	const thread = `"reviewThreads": { "totalCount": 1, "nodes": [{"id": "T1", "path": "app.go", "line": 1, "originalLine": 1, "isResolved": false, "isOutdated": false,
		"comments": {"totalCount": COUNT, "nodes": [
			{"id": "C1", "url": "https://example.com/C1", "body": "Add tests", "createdAt": "2026-12-01T16:00:00Z", "author": {"login": "rev", "__typename": "User"}},
			{"id": "R1", "url": "https://example.com/R1", "body": "Addressed in ` + "`c93d922`" + ` by run R2.\n\n<!-- metronome:reply R2 T1 -->", "createdAt": "2026-12-01T16:10:00Z", "author": {"login": "maintainer", "__typename": "User"}}LATER]}}]}`
	const later = `,
			{"id": "C2", "url": "https://example.com/C2", "body": "Not quite", "createdAt": "2026-12-01T16:20:00Z", "author": {"login": "rev", "__typename": "User"}}`
	for _, test := range []struct {
		name     string
		answered []flow.AnsweredThread
		later    bool
		refusal  string
	}{
		{name: "open thread without an answer record", refusal: "a review thread is unresolved"},
		{name: "answered and left open", answered: []flow.AnsweredThread{{Thread: "T1", Reply: "R1"}}},
		{name: "answered then a later reply", answered: []flow.AnsweredThread{{Thread: "T1", Reply: "R1"}}, later: true, refusal: "a review thread is unresolved"},
	} {
		t.Run(test.name, func(t *testing.T) {
			threads, count := strings.Replace(thread, "LATER", "", 1), "2"
			if test.later {
				threads, count = strings.Replace(thread, "LATER", later, 1), "3"
			}
			threads = strings.Replace(threads, "COUNT", count, 1)
			puts := 0
			gh := GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
				joined, fixture := strings.Join(args, " "), "pr_view"
				for _, route := range [][2]string{{"isRequired", "graphql_required_checks"}, {"reviewThreads", "review_activity"}, {"mergeCommitAllowed", "graphql_merge_flags"}, {"/rules/branches/", "rules_branches"}, {"/branches/", "branches"}, {" PUT ", "merge_put"}} {
					if args[0] != "pr" && fixture == "pr_view" && strings.Contains(joined, route[0]) {
						fixture = route[1]
					}
				}
				if fixture == "merge_put" {
					puts++
				}
				data, err := os.ReadFile(filepath.Join("testdata", "merge", fixture+".json"))
				if err != nil {
					t.Fatal(err)
				}
				if fixture == "review_activity" {
					data = []byte(strings.Replace(string(data), `"reviewThreads": { "totalCount": 0, "nodes": [] }`, threads, 1))
				}
				return data, nil
			}}
			target := MergeTarget{Host: "github.com", Repo: "acme/app", Number: 7, Head: mergeFixtureHead, Approvers: []string{"rev"}, Answered: test.answered}
			preview, err := gh.MergePreview(t.Context(), target)
			if test.refusal == "" {
				if err != nil {
					t.Fatal(err)
				}
				if out, err := gh.MergePR(t.Context(), target, preview); err != nil || !out.Merged || puts != 1 {
					t.Fatalf("merge %+v %v puts %d", out, err, puts)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("preview error %v, want %q", err, test.refusal)
			}
			if _, err := gh.MergePR(t.Context(), target, MergePreview{Repo: "acme/app", Number: 7, Head: mergeFixtureHead, Method: "merge"}); err == nil || !strings.Contains(err.Error(), test.refusal) || puts != 0 {
				t.Fatalf("merge error %v puts %d, want %q", err, puts, test.refusal)
			}
		})
	}
}

// Under review.resolved_replies poller or any, a resolved thread refuses the merge only while
// it holds a reopening the poller counted for a comment later than Metronome's latest reply.
// An untrusted comment, the PR author's thanks or pushback past the cap, none of which the
// poller reopens, never refuses a merge on a thread GitHub shows resolved; under ignore, the
// default, a resolved thread never does.
func TestMergeGateFollowsCountedReopenings(t *testing.T) {
	const thread = `"reviewThreads": { "totalCount": 1, "nodes": [{"id": "T1", "path": "app.go", "line": 1, "originalLine": 1, "isResolved": true, "resolvedBy": {"login": "maintainer", "__typename": "User"}, "isOutdated": false,
		"comments": {"totalCount": 3, "nodes": [
			{"id": "C1", "url": "https://example.com/C1", "body": "Add tests", "createdAt": "2026-12-01T16:00:00Z", "author": {"login": "rev", "__typename": "User"}},
			{"id": "R1", "url": "https://example.com/R1", "body": "Addressed.\n\n<!-- metronome:reply R2 T1 -->", "createdAt": "2026-12-01T16:10:00Z", "author": {"login": "maintainer", "__typename": "User"}},
			{"id": "C2", "url": "https://example.com/C2", "body": "Not quite", "createdAt": "2026-12-01T16:20:00Z", "author": {"login": "stranger", "__typename": "User"}}]}}]}`
	counted := map[string]flow.ThreadReopen{"T1": {Count: 1, CommentID: "C2"}}
	earlier := map[string]flow.ThreadReopen{"T1": {Count: 1, CommentID: "C1"}}
	for _, test := range []struct {
		name    string
		mode    string
		reopens map[string]flow.ThreadReopen
		refused bool
	}{
		{name: "ignore with a recorded reopening", mode: "", reopens: counted},
		{name: "poller, uncounted later comment", mode: flow.ResolvedRepliesPoller},
		{name: "any, uncounted later comment", mode: flow.ResolvedRepliesAny},
		{name: "poller, reopening counted before the latest reply", mode: flow.ResolvedRepliesPoller, reopens: earlier},
		{name: "poller, counted reopening", mode: flow.ResolvedRepliesPoller, reopens: counted, refused: true},
		{name: "any, counted reopening", mode: flow.ResolvedRepliesAny, reopens: counted, refused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			puts := 0
			gh := GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
				joined, fixture := strings.Join(args, " "), "pr_view"
				for _, route := range [][2]string{{"isRequired", "graphql_required_checks"}, {"reviewThreads", "review_activity"}, {"mergeCommitAllowed", "graphql_merge_flags"}, {"/rules/branches/", "rules_branches"}, {"/branches/", "branches"}, {" PUT ", "merge_put"}} {
					if args[0] != "pr" && fixture == "pr_view" && strings.Contains(joined, route[0]) {
						fixture = route[1]
					}
				}
				if fixture == "merge_put" {
					puts++
				}
				data, err := os.ReadFile(filepath.Join("testdata", "merge", fixture+".json"))
				if err != nil {
					t.Fatal(err)
				}
				if fixture == "review_activity" {
					data = []byte(strings.Replace(string(data), `"reviewThreads": { "totalCount": 0, "nodes": [] }`, thread, 1))
				}
				return data, nil
			}}
			target := MergeTarget{Host: "github.com", Repo: "acme/app", Number: 7, Head: mergeFixtureHead, Approvers: []string{"rev"}, ResolvedReplies: test.mode, ThreadReopens: test.reopens}
			preview, err := gh.MergePreview(t.Context(), target)
			if !test.refused {
				if err != nil {
					t.Fatal(err)
				}
				if out, err := gh.MergePR(t.Context(), target, preview); err != nil || !out.Merged || puts != 1 {
					t.Fatalf("merge %+v %v puts %d", out, err, puts)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "a review thread is unresolved") {
				t.Fatalf("preview error %v, want the unresolved-thread refusal", err)
			}
		})
	}
}
