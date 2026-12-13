package github_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func newBlockingFindingPoll(t *testing.T, quiet int) *commandPoll {
	t.Helper()
	trusted := []string{"reviewer-bot"}
	test := newCommandPollWithReviewDefaults(t, true, flow.PartialReviewSettings{TrustedBots: &trusted, QuietSeconds: &quiet})
	return test
}

func (test *commandPoll) finding(kind, login string, bot bool, body string) {
	test.clock = test.clock.Add(time.Minute)
	c := github.Comment{ID: "F1", Author: github.Author{Login: login, Bot: bot, Person: !bot}, Body: body, URL: "https://example.com/finding", CreatedAt: test.clock}
	switch kind {
	case "thread":
		test.reviews.activity.Threads = []github.Thread{{ID: "T1", Path: "app.go", Comments: []github.Comment{c}}}
	case "conversation":
		test.reviews.activity.Conversation = append(test.reviews.activity.Conversation, c)
	case "review":
		test.reviews.activity.ReviewBodies = append(test.reviews.activity.ReviewBodies, github.ReviewBody{Comment: c, State: github.ReviewCommented, CommitSHA: test.snap.HeadSHA})
	}
}

func (test *commandPoll) pollUnchanged() {
	test.t.Helper()
	result, err := test.poller.Once(test.t.Context())
	if err != nil || len(result.Errors) != 0 {
		test.t.Fatal(result, err)
	}
	for _, action := range result.Recorded {
		if action.Event != "merge-ready" {
			test.t.Fatalf("unexpected %s: %v", action.Event, result.Recorded)
		}
	}
}

func TestPollBlockingFindingAfterApproval(t *testing.T) {
	for _, kind := range []string{"conversation", "review", "thread"} {
		t.Run("rework/"+kind, func(t *testing.T) {
			test := newBlockingFindingPoll(t, 600)
			test.approveTriage()
			test.finding(kind, "reviewer-bot[bot]", true, "**MEDIUM**: the retry loop never backs off.")
			out := test.poll("review-rework")
			req := out.Recorded[0].Request
			if req.Trigger != "triage" || len(req.Comments) != 1 {
				t.Fatal(req)
			}
			if sl := slice(t, test.engine); sl.Status != flow.SliceQueued || !sl.Rework {
				t.Fatal(sl)
			}
		})
	}
	t.Run("ask", func(t *testing.T) {
		test := newBlockingFindingPoll(t, 0)
		test.approveTriage()
		test.finding("conversation", "reviewer-bot[bot]", true, "Severity: HIGH\nThe token is logged.")
		test.poll()
		sl := slice(t, test.engine)
		if sl.Status != flow.SliceApproved || sl.TriageAsk == nil || sl.TriageAsk.Closed || !sl.TriageAsk.Blocking {
			t.Fatal(sl)
		}
		var prompt string
		test.engine.View(func(s *flow.State) { prompt = s.Flags[sl.TriageAsk.FlagID].Question })
		if !strings.Contains(prompt, "blocking finding") || !strings.Contains(prompt, "after it was approved") {
			t.Fatal(prompt)
		}
	})
}

func TestPollBlockingFindingRewordsOpenAsk(t *testing.T) {
	test := newBlockingFindingPoll(t, 0)
	test.approveTriage()
	test.triageComment("conversation")
	test.poll()
	before := slice(t, test.engine).TriageAsk
	if before == nil || before.Closed || before.Blocking {
		t.Fatal(before)
	}
	test.finding("conversation", "reviewer-bot[bot]", true, "**MEDIUM**: the retry loop never backs off.")
	test.poll()
	after := slice(t, test.engine).TriageAsk
	if after == nil || after.Closed || !after.Blocking {
		t.Fatal(after)
	}
	test.engine.View(func(s *flow.State) {
		old, current := s.Flags[before.FlagID], s.Flags[after.FlagID]
		if current == nil || current.Closed || !strings.Contains(current.Question, "blocking finding") || !strings.Contains(current.Question, "after it was approved") {
			t.Fatal(current)
		}
		if current.Owner != old.Owner || (after.FlagID != before.FlagID && !old.Closed) {
			t.Fatal(old, current)
		}
	})
}

func TestPollBlockingFindingIsIgnoredWhenItDoesNotQualify(t *testing.T) {
	for _, tc := range []struct {
		name, login, body string
		bot               bool
	}{
		{"below threshold", "reviewer-bot[bot]", "**LOW**: rename this variable.", true},
		{"no severity", "reviewer-bot[bot]", "Looks fine overall, high level summary attached.", true},
		{"untrusted bot", "other-bot[bot]", "**CRITICAL**: remote code execution.", true},
		{"person", "rev", "**CRITICAL**: remote code execution.", false},
	} {
		for _, quiet := range []int{600, 0} {
			t.Run(tc.name, func(t *testing.T) {
				test := newBlockingFindingPoll(t, quiet)
				test.approveTriage()
				test.finding("conversation", tc.login, tc.bot, tc.body)
				test.pollUnchanged()
				sl := slice(t, test.engine)
				if sl.Status != flow.SliceApproved || sl.Rework || (sl.TriageAsk != nil && sl.TriageAsk.Blocking) {
					t.Fatal(sl)
				}
			})
		}
	}
}

func TestPollBlockingFindingBeforeApprovalIsNotReopened(t *testing.T) {
	for _, quiet := range []int{600, 0} {
		test := newBlockingFindingPoll(t, quiet)
		test.finding("conversation", "reviewer-bot[bot]", true, "**MEDIUM**: the retry loop never backs off.")
		test.clock = test.clock.Add(time.Minute)
		test.approveTriage()
		test.pollUnchanged()
		sl := slice(t, test.engine)
		if sl.Status != flow.SliceApproved || sl.Rework || sl.TriageAsk != nil {
			t.Fatal(sl)
		}
	}
}

func TestPollBlockingFindingAfterMergeIsIgnored(t *testing.T) {
	test := newBlockingFindingPoll(t, 600)
	test.approveTriage()
	test.snap.State, test.snap.MergedBy = github.PRMerged, "rev"
	test.poll("merged")
	test.finding("conversation", "reviewer-bot[bot]", true, "**CRITICAL**: remote code execution.")
	test.poll()
	if sl := slice(t, test.engine); sl.Status != flow.SliceMerged || sl.Rework || sl.TriageAsk != nil {
		t.Fatal(sl)
	}
}

func TestReviewStatusListsBlockingFindingUnderActingOn(t *testing.T) {
	{
		test := newBlockingFindingPoll(t, 0)
		reviews := &statusReviews{fakeReviews: test.reviews}
		test.poller.Reviews, test.poller.ReviewStatus, test.poller.ReviewCache = reviews, true, &github.ReviewCache{}
		test.approveTriage()
		test.finding("conversation", "reviewer-bot[bot]", true, "**MEDIUM**: the retry loop never backs off.")
		test.finding("conversation", "reviewer-bot[bot]", true, "**LOW**: rename this variable.")
		reviews.activity.Conversation[1].ID = "F2"
		reviews.activity.Conversation[1].URL = "https://example.com/minor"
		test.poll()
		body := reviews.statusBody(t)
		want := "**Acting on**\n- [comment from `reviewer-bot[bot]`](https://example.com/finding): blocking finding from a trusted bot after approval: raises an ask for the approver"
		if !strings.Contains(body, want) || strings.Contains(strings.SplitN(body, "**Not acting on", 2)[0], "minor") {
			t.Fatal(body)
		}
	}
}

func TestFindingSeverityOf(t *testing.T) {
	for _, tc := range []struct {
		body string
		want github.FindingSeverity
	}{
		{"**MEDIUM**: x", github.SeverityMedium},
		{"🟠 HIGH - x", github.SeverityHigh},
		{"[CRITICAL] x", github.SeverityCritical},
		{"### LOW\nx", github.SeverityLow},
		{"Severity: medium", github.SeverityMedium},
		{"severity - High", github.SeverityHigh},
		{"LOW: a\n\nHIGH: b", github.SeverityHigh},
		{"MEDIUM: SQL injection in handler", github.SeverityMedium},
		{"**HIGH** — unbounded loop", github.SeverityHigh},
		{"CRITICAL token logged in plain text", github.SeverityCritical},
		{"HIGH: 0-day in the parser", github.SeverityHigh},
		{"| HIGH | 0 |", github.SeverityNone},
		{"- MEDIUM: 0", github.SeverityNone},
		{"**CRITICAL**: none found", github.SeverityNone},
		{"| LOW | 0 |", github.SeverityNone},
		{"| Severity | Count |\n|---|---|\n| CRITICAL | 0 |\n| HIGH | 0 |\n| MEDIUM | 0 |\n| LOW | 0 |", github.SeverityNone},
		{"| CRITICAL | 0 |\n| HIGH | 0 |\n| MEDIUM | 1 |\n\n**MEDIUM**: the retry loop never backs off.", github.SeverityMedium},
		{"HIGH: 0, MEDIUM: 0, LOW: 0", github.SeverityNone},
		{"| HIGH | 0 | MEDIUM | 0 |", github.SeverityNone},
		{"HIGH: 1", github.SeverityHigh},
		{"| HIGH | 1 |", github.SeverityHigh},
		{"HIGH: 0, MEDIUM: 1", github.SeverityMedium},
		{"| HIGH | 0 | MEDIUM | 2 | LOW | 0 |", github.SeverityMedium},
		{"CRITICAL: 0, HIGH: 0, MEDIUM: 0, LOW: 3", github.SeverityLow},
		{"LOW: the HIGH bit is not masked", github.SeverityLow},
		{"CRITICAL: 0, HIGH: 2 issues", github.SeverityHigh},
		{"| CRITICAL | 0 | HIGH | 1 finding |", github.SeverityHigh},
		{"CRITICAL: 0, MEDIUM: 3 findings", github.SeverityMedium},
		{"HIGH: 0, MEDIUM: 2 issues", github.SeverityMedium},
		{"HIGH: 0, MEDIUM: 0 issues", github.SeverityNone},
		{"HIGH: 0, MEDIUM:", github.SeverityNone},
		{"Severity: high, count: 0", github.SeverityHigh},
		{"Severity: high | 0", github.SeverityNone},
		{"High level summary: all good", github.SeverityNone},
		{"The medium-sized change is fine", github.SeverityNone},
		{"", github.SeverityNone},
		{"### CRITICAL\nNone", github.SeverityNone},
		{"### HIGH\n\n- No findings.", github.SeverityNone},
		{"### CRITICAL\nRemote code execution possible.", github.SeverityCritical},
		{"### MEDIUM\n\nThe retry loop never backs off.", github.SeverityMedium},
		{"CRITICAL/HIGH issues: none", github.SeverityNone},
		{"CRITICAL/HIGH issues: 2", github.SeverityCritical},
		{"HIGH: 0 (none)", github.SeverityNone},
		{"MEDIUM: zero", github.SeverityNone},
		{"MEDIUM: no findings", github.SeverityNone},
		{"MEDIUM: zero-copy buffer overflows", github.SeverityMedium},
		{"CRITICAL and HIGH issues: none", github.SeverityNone},
		{"MEDIUM and above: none", github.SeverityNone},
		{"HIGH or above: 0", github.SeverityNone},
		{"### CRITICAL\n\n_None_", github.SeverityNone},
		{"### HIGH\nNo high-severity issues found.", github.SeverityNone},
		{"CRITICAL and HIGH issues: 1", github.SeverityCritical},
		{"MEDIUM and above: 2", github.SeverityMedium},
		{"### HIGH\nUnbounded retry loop in `internal/flow/run.go`.", github.SeverityHigh},
		{"### HIGH\n\n`internal/api/server.go:42` leaks the session token.", github.SeverityHigh},
		{"MEDIUM: no bounds check on the input length", github.SeverityMedium},
		{"0 CRITICAL, 0 HIGH, 3 LOW", github.SeverityLow},
		{"0 CRITICAL, 3 HIGH", github.SeverityHigh},
		{"0 CRITICAL, 0 HIGH, 0 LOW", github.SeverityNone},
		{"0 CRITICAL, 0 HIGH, 0 MEDIUM, 0 LOW", github.SeverityNone},
		{"1 CRITICAL", github.SeverityCritical},
		{"3 LOW", github.SeverityLow},
		{"- **0** HIGH, **2** MEDIUM", github.SeverityMedium},
		{"0 CRITICAL issues, 1 HIGH issue", github.SeverityHigh},
		{"0 CRITICAL and 3 HIGH", github.SeverityHigh},
		{"0 HIGH found, 2 MEDIUM remaining", github.SeverityMedium},
		{"0 CRITICAL issues, 0 HIGH issues", github.SeverityNone},
		{"1. HIGH: unbounded loop", github.SeverityHigh},
		{"HIGH CONFIDENCE: no issues found", github.SeverityNone},
		{"MEDIUM risk overall", github.SeverityNone},
		{"HIGH-level overview", github.SeverityNone},
		{"**HIGH** confidence in this change", github.SeverityNone},
		{"LOW-hanging cleanup only", github.SeverityNone},
		{"MEDIUM risk overall, HIGH: 1", github.SeverityHigh},
		{"HIGH: SQL injection in handler", github.SeverityHigh},
		{"MEDIUM: 1", github.SeverityMedium},
		{"HIGH - level of retries is unbounded", github.SeverityHigh},
		{"severity: high", github.SeverityHigh},
		{"severity: high - the token is logged", github.SeverityHigh},
		{"Severity: HIGH\nThe token is logged.", github.SeverityHigh},
		{"Minimum severity: medium", github.SeverityNone},
		{"Reported at severity: high or above", github.SeverityNone},
		{"Severity: HIGH\nNone", github.SeverityNone},
		{"Severity: HIGH\n\n_None_", github.SeverityNone},
		{"CRITICAL: none. Nothing to report", github.SeverityNone},
		{"HIGH: 0 - looks good", github.SeverityNone},
		{"MEDIUM: 0 (all resolved)", github.SeverityNone},
		{"HIGH: 1 SQL injection", github.SeverityHigh},
		{"HIGH: 0 days to fix the SQL injection", github.SeverityHigh},
	} {
		if got := github.FindingSeverityOf(tc.body); got != tc.want {
			t.Errorf("%q = %v, want %v", tc.body, got, tc.want)
		}
	}
}
