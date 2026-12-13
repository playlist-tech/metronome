package github

import (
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

func TestParseVerdictBlockers(t *testing.T) {
	body := "**Verdict:** HUMAN_REVIEW\n\n## Blockers\n\n- **[HIGH]** `internal/a.go:12` Missing nil check\n- LOW: Naming is inconsistent\n1. (medium) cmd/b.go:3-9 — Wrong flag\n- Unlabelled finding\n\nNext steps\n- not a blocker\n"
	got, isVerdict := parseVerdictBlockers(body)
	want := []verdictBlocker{
		{Severity: "HIGH", Path: "internal/a.go", Line: 12, Text: "Missing nil check"},
		{Severity: "LOW", Text: "Naming is inconsistent"},
		{Severity: "MEDIUM", Path: "cmd/b.go", Line: 3, Text: "Wrong flag"},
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
		{"different line is a different finding", "- [HIGH] `internal/a.go:12` Missing nil check", verdictThread("T1", "internal/a.go", 40, false, "Missing nil check"), true},
		{"resolved thread does not cover it", "- [HIGH] `internal/a.go:12` Missing nil check", verdictThread("T1", "internal/a.go", 12, true, "Missing nil check"), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sl, settings, snap, activity, now := verdictFixture(verdictBody(test.blocker), verdictHead)
			activity.Threads = []Thread{test.thread}
			feedback := verdictFeedbacks(activity, settings, verdictHead)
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
	feedback := verdictFeedbacks(activity, settings, verdictHead)["R1"]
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
