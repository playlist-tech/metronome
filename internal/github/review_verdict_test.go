package github

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

const verdictHead = "abc1234567"

func verdictBody(blockers ...string) string {
	return "Verdict: HUMAN_REVIEW\n\nSummary of the review.\n\nBlockers:\n" + strings.Join(blockers, "\n") + "\n\nEvidence: https://example.com/audit\n"
}

func verdictFixture(body, commit string) (flow.Slice, flow.ReviewSettings, *Snapshot, *Activity, time.Time) {
	sl, settings, snap, activity := statusFixture(flow.SliceInReview)
	settings.RequiredAIReviewers = []string{"sentry"}
	at := statusStart.Add(5 * time.Minute)
	activity.ReviewBodies = []ReviewBody{{Comment: Comment{ID: "R1", URL: "https://example.com/r1", Body: body, Author: Author{Login: "sentry[bot]", Bot: true}, CreatedAt: at}, State: ReviewCommented, CommitSHA: commit}}
	return sl, settings, snap, activity, at.Add(11 * time.Minute)
}

func verdictThread(id, path string, line int, resolved bool, body string) Thread {
	return Thread{ID: id, Path: path, Line: line, Resolved: resolved, Comments: []Comment{{ID: id + "-c", Body: body, Author: Author{Login: "pat", Person: true}, CreatedAt: statusStart.Add(6 * time.Minute)}}}
}

func mustVerdictFeedbacks(t *testing.T, activity *Activity, settings flow.ReviewSettings, sl flow.Slice) map[string]verdictFeedback {
	t.Helper()
	feedback, err := verdictFeedbacks(activity, settings, sl, "", verdictHead, func(string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	return feedback
}

func TestParseVerdictBlockers(t *testing.T) {
	body := "**Verdict:** HUMAN_REVIEW\n\n## Blockers\n\n- **[HIGH]** `internal/a.go:12` Missing nil check\n- LOW: Naming is inconsistent\n1. (medium) cmd/b.go:3-9 — Wrong flag\n- Unlabelled finding\n\nNext steps\n- not a blocker\n"
	got, isVerdict := parseVerdictBlockers(body)
	want := []verdictBlocker{
		{Severity: "HIGH", Path: "internal/a.go", Line: 12, EndLine: 12, Text: "Missing nil check"},
		{Severity: "LOW", Text: "Naming is inconsistent"},
		{Severity: "MEDIUM", Path: "cmd/b.go", Line: 3, EndLine: 9, Text: "Wrong flag"},
		{Severity: "MEDIUM", Text: "Unlabelled finding"},
	}
	if !isVerdict || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v %+v", isVerdict, got)
	}
	if _, isVerdict := parseVerdictBlockers("Blockers:\n- [HIGH] x\n"); isVerdict {
		t.Fatal("a body without a verdict line is not a verdict")
	}
}

func TestVerdictOnlyMediumBlockerStartsRework(t *testing.T) {
	body := verdictBody("- [MEDIUM] `internal/a.go:12` Missing nil check")
	sl, settings, snap, activity, now := verdictFixture(body, verdictHead)
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action == nil || action.Event != "review-rework" || action.Request.Trigger != "comments" {
		t.Fatal(action, err)
	}
	comments := action.Request.Comments
	if len(comments) != 1 || comments[0].ID != "R1" || comments[0].Kind != "review" || comments[0].Text != body {
		t.Fatalf("%+v", comments)
	}
	if action, _, _, _ = reviewTrigger(sl, settings, activity, snap, now.Add(-10*time.Minute), func(string) (bool, error) { return true, nil }, "pat", approvalCover{}); action != nil {
		t.Fatal("rework must wait for the quiet period", action)
	}
	status := explainFixture(t, sl, settings, snap, activity, approvalCover{}, nil)
	if !strings.Contains(status, "verdict summary from `sentry[bot]`](https://example.com/r1): waiting for the quiet period") {
		t.Fatal(status)
	}
}

func TestVerdictOnlyLowBlockerIsShownNotActedOn(t *testing.T) {
	body := verdictBody("- [LOW] `internal/a.go:12` Rename the helper", "- [LOW] Docs wording")
	sl, settings, snap, activity, now := verdictFixture(body, verdictHead)
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action != nil {
		t.Fatal(action, err)
	}
	f, err := assessFeedback(flow.Slice{ID: sl.ID, Status: flow.SliceApproved, PR: sl.PR}, settings, "pat", snap, &ActivityRead{Activity: activity, stage: readFull}, now, func(string) (bool, error) { return true, nil }, approvalCover{})
	if err != nil || f.pending() {
		t.Fatal(f, err)
	}
	status := explainFixture(t, sl, settings, snap, activity, approvalCover{}, nil)
	for _, want := range []string{
		"**Not acting on, and why**",
		"LOW verdict blocker in `internal/a.go:12` (Rename the helper)](https://example.com/r1): listed only in the verdict summary",
		"LOW verdict blocker (Docs wording)](https://example.com/r1)",
		"does not start rework",
	} {
		if !strings.Contains(status, want) {
			t.Fatalf("missing %q in\n%s", want, status)
		}
	}
	if strings.Contains(status, "**Acting on**") {
		t.Fatal(status)
	}
}

func TestVerdictBlockerOnUnresolvedThreadIsNotHandledTwice(t *testing.T) {
	for _, test := range []struct {
		name    string
		blocker string
		thread  Thread
		acts    bool
	}{
		{"path and line", "- [HIGH] `internal/a.go:12` Missing nil check", verdictThread("T1", "internal/a.go", 12, false, "different wording"), false},
		{"text without a location", "- [HIGH] Missing nil check", verdictThread("T1", "internal/z.go", 99, false, "Missing `nil` check\nin the loader"), false},
		{"outdated thread at the original line", "- [HIGH] `internal/a.go:12` Missing nil check", Thread{ID: "T1", Path: "internal/a.go", OriginalLine: 12, Outdated: true, Comments: []Comment{{ID: "T1-c", Body: "different wording", Author: Author{Login: "pat", Person: true}, CreatedAt: statusStart.Add(6 * time.Minute)}}}, false},
		{"range matches a thread at its end line", "- [HIGH] `internal/a.go:3-9` Missing nil check", verdictThread("T1", "internal/a.go", 9, false, "different wording"), false},
		{"range matches a thread inside it", "- [HIGH] `internal/a.go:3-9` Missing nil check", verdictThread("T1", "internal/a.go", 6, false, "different wording"), false},
		{"range matches a thread at its start line", "- [HIGH] `internal/a.go:3-9` Missing nil check", verdictThread("T1", "internal/a.go", 3, false, "different wording"), false},
		{"range does not match a thread past it", "- [HIGH] `internal/a.go:3-9` Missing nil check", verdictThread("T1", "internal/a.go", 10, false, "different wording"), true},
		{"different line is a different finding", "- [HIGH] `internal/a.go:12` Missing nil check", verdictThread("T1", "internal/a.go", 40, false, "Missing nil check"), true},
		{"resolved thread does not cover it", "- [HIGH] `internal/a.go:12` Missing nil check", verdictThread("T1", "internal/a.go", 12, true, "Missing nil check"), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sl, settings, snap, activity, now := verdictFixture(verdictBody(test.blocker), verdictHead)
			activity.Threads = []Thread{test.thread}
			feedback := mustVerdictFeedbacks(t, activity, settings, sl)
			if _, found := feedback["R1"]; found != test.acts {
				t.Fatal(feedback)
			}
			action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
			if err != nil {
				t.Fatal(err)
			}
			if test.acts {
				if action == nil || !slicesContainsID(action.Request.Comments, "R1") {
					t.Fatal(action)
				}
				return
			}
			if action != nil && slicesContainsID(action.Request.Comments, "R1") {
				t.Fatal("the blocker was also sent as verdict feedback", action.Request.Comments)
			}
		})
	}
}

func TestVerdictBlockerAnsweredOnAResolvedThread(t *testing.T) {
	for _, test := range []struct {
		name    string
		reply   string
		replyAt time.Duration
		acts    bool
	}{
		{"answer after the verdict covers it", "Answered by run R2 (no code change):\n\n> Already checked", 8 * time.Minute, false},
		{"answer before the verdict does not", "Answered by run R2 (no code change):", 4 * time.Minute, true},
		{"addressed reply after the verdict does not", "Addressed in `abc1234` by run R2.\n\n> Answered by run R2 (no code change):", 8 * time.Minute, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sl, settings, _, activity, _ := verdictFixture(verdictBody("- [HIGH] `internal/a.go:12` Missing nil check"), verdictHead)
			thread := verdictThread("T1", "internal/a.go", 12, true, "Missing nil check")
			thread.Comments = append(thread.Comments, Comment{ID: "T1-r", Body: test.reply + "\n\n" + replyMarker + " R2 T1 -->", Author: Author{Login: "example", Bot: true}, CreatedAt: statusStart.Add(test.replyAt)})
			activity.Threads = []Thread{thread}
			if _, found := mustVerdictFeedbacks(t, activity, settings, sl)["R1"]; found != test.acts {
				t.Fatal("wrong coverage by the answered thread")
			}
		})
	}
}

func TestVerdictBlockerOnAThreadAnsweredAndLeftOpen(t *testing.T) {
	for _, test := range []struct {
		name     string
		resolved bool
		answered bool
		reply    string
		later    bool
		acts     bool
	}{
		{name: "addressed and left open under bots or none", answered: true, reply: "Addressed in `abc1234` by run R2.", acts: true},
		{name: "addressed and resolved under all", resolved: true, reply: "Addressed in `abc1234` by run R2.", acts: true},
		{name: "no-code-change answer left open covers it", answered: true, reply: "Answered by run R2 (no code change):\n\n> Already checked"},
		{name: "a later counted reply reopens the thread", answered: true, reply: "Addressed in `abc1234` by run R2.", later: true},
		{name: "open thread with no answer record covers it", reply: "Addressed in `abc1234` by run R2."},
	} {
		t.Run(test.name, func(t *testing.T) {
			sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] `internal/a.go:12` Missing nil check"), verdictHead)
			thread := verdictThread("T1", "internal/a.go", 12, test.resolved, "Missing nil check")
			thread.Comments = append(thread.Comments, Comment{ID: "T1-r", Body: test.reply + "\n\n" + replyMarker + " R2 T1 -->", Author: Author{Login: "example", Bot: true}, CreatedAt: statusStart.Add(6*time.Minute + 30*time.Second)})
			if test.later {
				thread.Comments = append(thread.Comments, Comment{ID: "T1-l", Body: "Still missing", Author: Author{Login: "pat", Person: true}, CreatedAt: statusStart.Add(7 * time.Minute)})
			}
			activity.Threads = []Thread{thread}
			if test.answered {
				sl.ReviewAnswered = []flow.AnsweredThread{{Thread: "T1", Reply: "T1-r"}}
			}
			if _, found := mustVerdictFeedbacks(t, activity, settings, sl)["R1"]; found != test.acts {
				t.Fatal("wrong coverage by the thread")
			}
			action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
			if err != nil {
				t.Fatal(err)
			}
			if acted := action != nil && slicesContainsID(action.Request.Comments, "R1"); acted != test.acts {
				t.Fatal("verdict rework", acted, action)
			}
		})
	}
}

func TestVerdictBlockerIsNotCoveredByUntrustedThread(t *testing.T) {
	for _, test := range []struct {
		name    string
		blocker string
		thread  Thread
	}{
		{"same path and line", "- [MEDIUM] `internal/a.go:12` Missing nil check", verdictThread("T1", "internal/a.go", 12, false, "different wording")},
		{"quotes the finding text", "- [MEDIUM] Missing nil check", verdictThread("T1", "internal/z.go", 99, false, "Missing nil check")},
	} {
		t.Run(test.name, func(t *testing.T) {
			sl, settings, snap, activity, now := verdictFixture(verdictBody(test.blocker), verdictHead)
			activity.Visibility = "PUBLIC"
			test.thread.Comments[0].Author = Author{Login: "mallory", Person: true}
			activity.Threads = []Thread{test.thread}
			canWrite := func(login string) (bool, error) { return login != "mallory", nil }
			feedback, err := verdictFeedbacks(activity, settings, sl, "", verdictHead, canWrite)
			if err != nil {
				t.Fatal(err)
			}
			if _, found := feedback["R1"]; !found {
				t.Fatal("an untrusted thread covered the verdict blocker", feedback)
			}
			action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, canWrite, "pat", approvalCover{})
			if err != nil || action == nil || action.Event != "review-rework" || !slicesContainsID(action.Request.Comments, "R1") || slicesContainsID(action.Request.Comments, "T1") {
				t.Fatal(action, err)
			}
			test.thread.Comments = append(test.thread.Comments, Comment{ID: "T1-c2", Body: "agreed", Author: Author{Login: "pat", Person: true}, CreatedAt: statusStart.Add(7 * time.Minute)})
			activity.Threads = []Thread{test.thread}
			if feedback, err = verdictFeedbacks(activity, settings, sl, "", verdictHead, canWrite); err != nil || len(feedback) != 0 {
				t.Fatal("a thread with a trusted comment must cover the blocker", feedback, err)
			}
		})
	}
}

func TestVerdictCoverageSurfacesTrustErrors(t *testing.T) {
	sl, settings, _, activity, _ := verdictFixture(verdictBody("- [MEDIUM] `internal/a.go:12` Missing nil check"), verdictHead)
	activity.Visibility = "PUBLIC"
	activity.Threads = []Thread{verdictThread("T1", "internal/a.go", 12, false, "different wording")}
	if _, err := verdictFeedbacks(activity, settings, sl, "", verdictHead, func(string) (bool, error) { return false, errors.New("permission lookup failed") }); err == nil {
		t.Fatal("a trust lookup error must not be swallowed")
	}
}

func slicesContainsID(comments []flow.ReviewComment, id string) bool {
	for _, comment := range comments {
		if comment.ID == id {
			return true
		}
	}
	return false
}

func TestVerdictOnlyMixedBlockersStartReworkAndListLow(t *testing.T) {
	body := verdictBody("- [MEDIUM] Missing nil check", "- [LOW] Rename the helper")
	sl, settings, snap, activity, now := verdictFixture(body, verdictHead)
	feedback := mustVerdictFeedbacks(t, activity, settings, sl)["R1"]
	if !feedback.startsRework() || len(feedback.lowBlockers()) != 1 {
		t.Fatal(feedback)
	}
	status := explainFixture(t, sl, settings, snap, activity, approvalCover{}, nil)
	if !strings.Contains(status, "LOW verdict blocker (Rename the helper)") || !strings.Contains(status, "verdict summary from") {
		t.Fatal(status)
	}
	_ = now
}

func TestVerdictOnOlderHeadIsIgnored(t *testing.T) {
	body := verdictBody("- [CRITICAL] Missing nil check", "- [LOW] Rename the helper")
	sl, settings, snap, activity, now := verdictFixture(body, "0ld1234567")
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action != nil {
		t.Fatal(action, err)
	}
	if status := explainFixture(t, sl, settings, snap, activity, approvalCover{}, nil); strings.Contains(status, "verdict") {
		t.Fatal(status)
	}
}

func TestOnlyTheLatestVerdictOnTheHeadCounts(t *testing.T) {
	sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] Missing nil check"), verdictHead)
	activity.ReviewBodies = append(activity.ReviewBodies, ReviewBody{
		Comment:   Comment{ID: "R2", Body: "Verdict: APPROVE\n", Author: Author{Login: "sentry[bot]", Bot: true}, CreatedAt: activity.ReviewBodies[0].CreatedAt.Add(time.Minute)},
		State:     ReviewCommented,
		CommitSHA: verdictHead,
	})
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action != nil {
		t.Fatal(action, err)
	}
}

func TestVerdictFromOtherAuthorsIsIgnored(t *testing.T) {
	sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] Missing nil check"), verdictHead)
	activity.ReviewBodies[0].Author = Author{Login: "helper[bot]", Bot: true}
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action != nil {
		t.Fatal(action, err)
	}
}

func TestTrustedReviewerVerdictIsNotCountedTwice(t *testing.T) {
	sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] Missing nil check"), verdictHead)
	settings.TrustedBots = append(settings.TrustedBots, "sentry")
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action == nil || len(action.Request.Comments) != 1 || action.Request.Comments[0].ID != "R1" {
		t.Fatal(action, err)
	}
}

func TestVerdictOnlyBlockerIsTriagedOnApprovedSlice(t *testing.T) {
	sl, settings, snap, activity, now := verdictFixture(verdictBody("- [MEDIUM] Missing nil check"), verdictHead)
	sl.Status = flow.SliceApproved
	sl.PR.ApprovedAt = statusStart.Add(time.Minute)
	read := &ActivityRead{Activity: activity, stage: readFull}
	f, err := assessFeedback(sl, settings, "pat", snap, read, now, func(string) (bool, error) { return true, nil }, approvalCover{})
	if err != nil || !f.pending() || len(f.Comments) != 1 || f.Comments[0].ID != "R1" || !f.Known {
		t.Fatal(f, err)
	}
	sl.ReviewHandled = []string{"R1"}
	f, err = assessFeedback(sl, settings, "pat", snap, read, now, func(string) (bool, error) { return true, nil }, approvalCover{})
	if err != nil || f.pending() {
		t.Fatal(f, err)
	}
}

func TestVerdictFromNonBotAuthorWithReviewerLoginIsIgnored(t *testing.T) {
	sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] Missing nil check"), verdictHead)
	activity.ReviewBodies[0].Author = Author{Login: "sentry[bot]", Person: true}
	if feedback := mustVerdictFeedbacks(t, activity, settings, sl); len(feedback) != 0 {
		t.Fatal(feedback)
	}
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return false, nil }, "pat", approvalCover{})
	if err != nil || action != nil {
		t.Fatal(action, err)
	}
}

func TestVerdictPlaceholderBlockersAreNotFindings(t *testing.T) {
	for _, item := range []string{"- None", "- none.", "- N/A", "- (none)", "- **None**", "* No blockers", "- Nothing", "- [LOW] None"} {
		t.Run(item, func(t *testing.T) {
			if got, _ := parseVerdictBlockers(verdictBody(item)); len(got) != 0 {
				t.Fatalf("%+v", got)
			}
			sl, settings, snap, activity, now := verdictFixture(verdictBody(item), verdictHead)
			if feedback := mustVerdictFeedbacks(t, activity, settings, sl); len(feedback) != 0 {
				t.Fatal(feedback)
			}
			action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
			if err != nil || action != nil {
				t.Fatal(action, err)
			}
		})
	}
	if got, _ := parseVerdictBlockers(verdictBody("- None", "- Nothing is validated before use")); len(got) != 1 || got[0].Text != "Nothing is validated before use" {
		t.Fatalf("%+v", got)
	}
}

func TestVerdictPlaceholderPhrasingsByShape(t *testing.T) {
	for _, item := range []string{
		"- None found", "- None identified", "- No blockers found", "- No blocking issues",
		"- **No blockers found.**", "- (none identified)", "- [LOW] No blockers found", "- `none`", "- n/a",
		"- No blockers", "- No issues", "- No findings", "- No concerns", "- No issues found", "- Nothing found",
		"- Nothing to report", "- None noted", "- No blockers found.", "- None identified.",
	} {
		t.Run(item, func(t *testing.T) {
			if got, _ := parseVerdictBlockers(verdictBody(item)); len(got) != 0 {
				t.Fatalf("%+v", got)
			}
			sl, settings, snap, activity, now := verdictFixture(verdictBody(item), verdictHead)
			if feedback := mustVerdictFeedbacks(t, activity, settings, sl); len(feedback) != 0 {
				t.Fatal(feedback)
			}
			action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
			if err != nil || action != nil {
				t.Fatal(action, err)
			}
		})
	}
}

func TestVerdictNoPrefixedProseBlockersAreNotPlaceholders(t *testing.T) {
	for _, test := range []struct{ item, severity, text string }{
		{"- [HIGH] No rate limiting on the login endpoint", "HIGH", "No rate limiting on the login endpoint"},
		{"- None of the handlers check the token", "MEDIUM", "None of the handlers check the token"},
		{"- No tests for the loader", "MEDIUM", "No tests for the loader"},
		{"- No validation of the config file", "MEDIUM", "No validation of the config file"},
		{"- Nothing is validated before use", "MEDIUM", "Nothing is validated before use"},
	} {
		t.Run(test.item, func(t *testing.T) {
			if got, ok := parseVerdictBlocker(strings.TrimPrefix(test.item, "- ")); !ok || got.Severity != test.severity || got.Text != test.text || isPlaceholderItem(test.text) {
				t.Fatalf("%+v", got)
			}
			got, _ := parseVerdictBlockers(verdictBody(test.item))
			if len(got) != 1 || got[0].Severity != test.severity || got[0].Text != test.text {
				t.Fatalf("%+v", got)
			}
			sl, settings, snap, activity, now := verdictFixture(verdictBody(test.item), verdictHead)
			if feedback := mustVerdictFeedbacks(t, activity, settings, sl); len(feedback) != 1 {
				t.Fatal(feedback)
			}
			action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
			if err != nil || action == nil {
				t.Fatal(action, err)
			}
		})
	}
}

func TestVerdictNoPrefixedBlockersNamingCodeStayBlockers(t *testing.T) {
	for _, test := range []struct{ item, path, text string }{
		{"- No nil check in internal/a.go:12", "", "No nil check in internal/a.go:12"},
		{"- [MEDIUM] No nil check in `internal/a.go:12`", "", "No nil check in `internal/a.go:12`"},
		{"- No validation in `loader.go`", "", "No validation in `loader.go`"},
		{"- None of the handlers in `api.go` check the token", "", "None of the handlers in `api.go` check the token"},
		{"- [HIGH] `internal/a.go:12` No nil check", "internal/a.go", "No nil check"},
		{"- Nothing is validated before use", "", "Nothing is validated before use"},
	} {
		t.Run(test.item, func(t *testing.T) {
			got, _ := parseVerdictBlockers(verdictBody(test.item))
			if len(got) != 1 || got[0].Path != test.path || got[0].Text != test.text {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestParseVerdictBlockerSeverityMarkers(t *testing.T) {
	for _, test := range []struct{ item, severity, text string }{
		{"[LOW] foo", "LOW", "foo"},
		{"(medium) foo", "MEDIUM", "foo"},
		{"LOW: foo", "LOW", "foo"},
		{"MEDIUM - foo", "MEDIUM", "foo"},
		{"**High:** foo", "HIGH", "foo"},
		{"Low test coverage in the poller", "MEDIUM", "Low test coverage in the poller"},
		{"Critical path is untested", "MEDIUM", "Critical path is untested"},
		{"High-risk change without a guard", "MEDIUM", "High-risk change without a guard"},
		{"Medium sized diff", "MEDIUM", "Medium sized diff"},
	} {
		t.Run(test.item, func(t *testing.T) {
			got, ok := parseVerdictBlocker(test.item)
			if !ok || got.Severity != test.severity || got.Text != test.text {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestParseVerdictBlockersNestedDetailAndWrappedLines(t *testing.T) {
	body := verdictBody(
		"- [LOW] Rename the helper",
		"  - the old name is used in three places",
		"    and in the docs",
		"- [MEDIUM] `internal/a.go:12` The loader drops the error",
		"  when the file is missing, so callers see an empty config",
		"- [HIGH] Missing nil check",
		"",
		"  A second paragraph of detail for the HIGH finding.",
		"",
		"- [CRITICAL] Token is logged",
	)
	got, _ := parseVerdictBlockers(body)
	want := []verdictBlocker{
		{Severity: "LOW", Text: "Rename the helper"},
		{Severity: "MEDIUM", Path: "internal/a.go", Line: 12, EndLine: 12, Text: "The loader drops the error when the file is missing, so callers see an empty config"},
		{Severity: "HIGH", Text: "Missing nil check"},
		{Severity: "CRITICAL", Text: "Token is logged"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestVerdictLowBlockerDetailSubBulletDoesNotStartRework(t *testing.T) {
	body := verdictBody("- [LOW] Rename the helper", "  - detail that is not a finding")
	sl, settings, snap, activity, now := verdictFixture(body, verdictHead)
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action != nil {
		t.Fatal(action, err)
	}
}

func TestVerdictWrappedLineDoesNotHideLaterBlocker(t *testing.T) {
	body := verdictBody("- [LOW] Rename the helper because the name", "no longer matches what it does", "- [HIGH] Missing nil check")
	sl, settings, snap, activity, now := verdictFixture(body, verdictHead)
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || action == nil || !slicesContainsID(action.Request.Comments, "R1") {
		t.Fatal(action, err)
	}
}

func TestParseVerdictBlockersEndAtHeading(t *testing.T) {
	body := "Verdict: HUMAN_REVIEW\n\nBlockers:\n- [HIGH] Missing nil check\n## Notes\n- not a blocker\n\nBlockers:\nNone.\n- not a blocker either\n"
	got, _ := parseVerdictBlockers(body)
	if len(got) != 1 || got[0].Text != "Missing nil check" {
		t.Fatalf("%+v", got)
	}
}

func TestHandledVerdictIsNotShownInStatus(t *testing.T) {
	sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] Missing nil check", "- [LOW] Rename the helper"), verdictHead)
	sl.ReviewHandled = []string{"R1"}
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", approvalCover{})
	if err != nil || (action != nil && slicesContainsID(action.Request.Comments, "R1")) {
		t.Fatal(action, err)
	}
	if status := explainFixture(t, sl, settings, snap, activity, approvalCover{}, nil); strings.Contains(status, "verdict") {
		t.Fatal(status)
	}
}

func TestVerdictCoveredByApprovalIsNotShownAsRework(t *testing.T) {
	sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] Missing nil check", "- [LOW] Rename the helper"), verdictHead)
	activity.ReviewBodies[0].State = ReviewApproved
	cover := approvalCover{at: activity.ReviewBodies[0].CreatedAt.Add(time.Minute)}
	action, _, _, err := reviewTrigger(sl, settings, activity, snap, now, func(string) (bool, error) { return true, nil }, "pat", cover)
	if err != nil || (action != nil && slicesContainsID(action.Request.Comments, "R1")) {
		t.Fatal(action, err)
	}
	status := explainFixture(t, sl, settings, snap, activity, cover, nil)
	if !strings.Contains(status, "verdict summary from `sentry[bot]`](https://example.com/r1): covered by an approval at this head") ||
		strings.Contains(status, "LOW verdict blocker") || strings.Contains(status, "**Acting on**") || strings.Contains(status, "quiet period") {
		t.Fatal(status)
	}
}

func TestVerdictLowBlockerTextCannotBreakStatusLink(t *testing.T) {
	body := verdictBody("- [LOW] x](https://evil.example) @someone ![img](https://evil.example/i.png) [y] \\")
	sl, settings, snap, activity, _ := verdictFixture(body, verdictHead)
	status := explainFixture(t, sl, settings, snap, activity, approvalCover{}, nil)
	line := ""
	for _, l := range strings.Split(status, "\n") {
		if strings.Contains(l, "LOW verdict blocker") {
			line = l
		}
	}
	want := "- [LOW verdict blocker (x\\]\\(https://evil.example\\) @\u200bsomeone \\!\\[img\\]\\(https://evil.example/i.png\\) \\[y\\] \\\\)](https://example.com/r1): "
	if !strings.HasPrefix(line, want) || strings.Contains(status, "@someone") {
		t.Fatalf("%q\n%s", line, status)
	}
}

func TestVerdictBlockerOnAReopenEligibleResolvedThreadUsesThreadPushback(t *testing.T) {
	sam, olive := Author{Login: "sam", Person: true}, Author{Login: "olive", Person: true}
	for _, test := range []struct {
		name    string
		mode    string
		later   Author
		reopens map[string]flow.ThreadReopen
		// verdict reports whether the verdict blocker stays unmatched and starts rework itself.
		verdict bool
	}{
		{name: "ignore: a resolved thread is settled", mode: flow.ResolvedRepliesIgnore, later: olive, verdict: true},
		{name: "ignore: reviewer pushback leaves it settled", mode: flow.ResolvedRepliesIgnore, later: sam, verdict: true},
		{name: "poller: the item owner's comment answers the thread", mode: flow.ResolvedRepliesPoller, later: olive, verdict: true},
		{name: "poller: capped pushback leaves the thread settled", mode: flow.ResolvedRepliesPoller, later: sam, reopens: map[string]flow.ThreadReopen{"T1": {Count: 2, CommentID: "C0"}}, verdict: true},
		{name: "poller: trusted pushback reopens the thread, which covers the blocker", mode: flow.ResolvedRepliesPoller, later: sam},
	} {
		t.Run(test.name, func(t *testing.T) {
			sl, settings, snap, activity, now := verdictFixture(verdictBody("- [HIGH] `internal/a.go:12` Missing nil check"), verdictHead)
			settings.ResolvedReplies = test.mode
			sl.ThreadReopens = test.reopens
			thread := verdictThread("T1", "internal/a.go", 12, true, "Missing nil check")
			thread.Comments[0].Author = sam
			thread.ResolvedBy, thread.ResolverType = "example[bot]", "Bot"
			thread.Comments = append(thread.Comments,
				Comment{ID: "T1-r", Body: "Addressed in `abc1234` by run R2.\n\n" + replyMarker + " R2 T1 -->", Author: Author{Login: "example[bot]", Bot: true}, CreatedAt: statusStart.Add(6*time.Minute + 30*time.Second)},
				Comment{ID: "T1-l", Body: "Still missing", Author: test.later, CreatedAt: statusStart.Add(7 * time.Minute)})
			activity.Threads = []Thread{thread}
			canWrite := func(string) (bool, error) { return true, nil }
			feedback, err := verdictFeedbacks(activity, settings, sl, "olive", verdictHead, canWrite)
			if err != nil {
				t.Fatal(err)
			}
			if _, found := feedback["R1"]; found != test.verdict {
				t.Fatalf("verdict blocker unmatched %v, want %v", found, test.verdict)
			}
			action, _, _, err := reviewTrigger(sl, settings, activity, snap, now.Add(time.Hour), canWrite, "olive", approvalCover{})
			if err != nil || action == nil || action.Event != "review-rework" {
				t.Fatal("no rework started: the verdict blocker was dropped", action, err)
			}
			if acted := slicesContainsID(action.Request.Comments, "R1"); acted != test.verdict {
				t.Fatalf("verdict in rework %v, want %v: %+v", acted, test.verdict, action.Request.Comments)
			}
			if thread := slicesContainsID(action.Request.Comments, "T1"); thread == test.verdict {
				t.Fatalf("thread in rework %v, want %v: %+v", thread, !test.verdict, action.Request.Comments)
			}
		})
	}
}
