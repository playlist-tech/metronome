package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func notRerunnable(names ...string) []flow.CheckReport {
	reports := make([]flow.CheckReport, 0, len(names))
	for _, name := range names {
		reports = append(reports, flow.CheckReport{Name: name, Required: true, State: flow.BaseCheckFailure, Signature: "FAILURE",
			Rerun: flow.RerunNotCapable, RerunReason: "not a GitHub Actions run"})
	}
	return reports
}

func TestParseCheckRules(t *testing.T) {
	rules, err := ParseCheckRules([]byte(`{"failure_signatures":[
		{"id":"go-flake","check":"test (macos-latest)","conclusion":"failure","log":"^\\s*FLAKY (\\S+)$"},
		{"id":"any-policy","check":"policy"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ check, outcome, want string }{
		{"test (macos-latest)", "FAILURE", "go-flake"},
		{"test (macos-latest)", "TIMED_OUT", ""},
		{"policy", "ERROR", "any-policy"},
		{"build", "FAILURE", ""},
	} {
		if got := rules.Match(test.check, test.outcome); got != test.want {
			t.Fatal(test, got)
		}
	}
	if patterns := rules.logPatterns("test (macos-latest)"); len(patterns) != 1 || rules.logPatterns("policy") != nil {
		t.Fatal(patterns)
	}
	if rules, err := ParseCheckRules([]byte(`{}`)); err != nil || len(rules.FailureSignatures) != 0 {
		t.Fatal(rules, err)
	}
	for name, body := range map[string]string{
		"unknown field":   `{"failure_signatures":[],"rerun":true}`,
		"trailing value":  `{"failure_signatures":[]} {}`,
		"bad id":          `{"failure_signatures":[{"id":"Go Flake","check":"test"}]}`,
		"duplicate id":    `{"failure_signatures":[{"id":"a","check":"test"},{"id":"a","check":"lint"}]}`,
		"no check":        `{"failure_signatures":[{"id":"a","check":" "}]}`,
		"bad conclusion":  `{"failure_signatures":[{"id":"a","check":"test","conclusion":"fail ed"}]}`,
		"bad pattern":     `{"failure_signatures":[{"id":"a","check":"test","log":"("}]}`,
		"pattern no name": `{"failure_signatures":[{"id":"a","check":"test","log":"FAIL"}]}`,
		"not json":        `failure_signatures: []`,
	} {
		if _, err := ParseCheckRules([]byte(body)); err == nil {
			t.Fatal(name, "must be refused")
		}
	}
}

func rulesContent(rules string) []byte {
	return fmt.Appendf(nil, `{"type":"file","encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(rules)))
}

func TestGHCheckRulesReadsTheDefaultBranchRuleSource(t *testing.T) {
	var calls [][]string
	answer := func(data []byte, err error) GH {
		return GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
			calls = append(calls, args)
			return data, err
		}}
	}
	rules, err := answer(rulesContent(`{"failure_signatures":[{"id":"a","check":"test"}]}`), nil).CheckRules(t.Context(), "acme/app")
	if err != nil || rules.Match("test", "FAILURE") != "a" {
		t.Fatal(rules, err)
	}
	if !slices.Equal(calls[0], []string{"api", "repos/acme/app/contents/" + CheckRulesPath}) {
		t.Fatalf("the rule source must be read from the default branch with no ref: %q", calls[0])
	}
	if rules, err := answer(nil, errors.New("gh: Not Found (HTTP 404)")).CheckRules(t.Context(), "acme/app"); err != nil || len(rules.FailureSignatures) != 0 {
		t.Fatal("a repository without the file has no rules", rules, err)
	}
	for name, gh := range map[string]GH{
		"read error":  answer(nil, errors.New("gh: Server Error (HTTP 500)")),
		"directory":   answer([]byte(`[]`), nil),
		"not base64":  answer([]byte(`{"type":"file","encoding":"base64","content":"%%%"}`), nil),
		"invalid":     answer(rulesContent(`{"failure_signatures":[{"id":"a"}]}`), nil),
		"not encoded": answer([]byte(`{"type":"file","encoding":"none","content":""}`), nil),
	} {
		if _, err := gh.CheckRules(t.Context(), "acme/app"); err == nil {
			t.Fatal(name, "must fail closed")
		}
	}
}

func TestGHRequiredChecksReportsEachCheckAgainstTheRuleSource(t *testing.T) {
	policy := `{"__typename":"StatusContext","context":"policy","state":"ERROR","createdAt":"2026-12-01T09:00:00Z","isRequired":true}`
	read := func(rules []byte, rulesErr error) *Snapshot {
		gh := GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
			if args[1] == "repos/acme/app/contents/"+CheckRulesPath {
				return rules, rulesErr
			}
			return []byte(checkPage("aaa", false, requiredFailure, policy, optionalFailure)), nil
		}}
		snap := open("aaa", ChecksPending)
		if err := gh.RequiredChecks(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
		return snap
	}
	snap := read(rulesContent(`{"failure_signatures":[{"id":"build-flake","check":"build","conclusion":"FAILURE"}]}`), nil)
	byName := map[string]flow.CheckReport{}
	for _, report := range snap.CheckReports {
		byName[report.Name] = report
	}
	build, policyReport := byName["build"], byName["policy"]
	if len(snap.CheckReports) != 2 || !build.Required || build.State != flow.BaseCheckFailure || build.Signature != "FAILURE" ||
		build.SignatureRule != "build-flake" || build.Rerun != flow.RerunCapable || !build.Actions || build.StartedAt.IsZero() {
		t.Fatalf("the Actions run must be reported rerunnable and matched to the repository's rule: %+v", snap.CheckReports)
	}
	if policyReport.Rerun != flow.RerunNotCapable || policyReport.RerunReason != "not a GitHub Actions run" || policyReport.Signature != "ERROR" || policyReport.SignatureRule != "" {
		t.Fatalf("a commit status is not rerunnable by the GitHub Actions provider: %+v", policyReport)
	}
	if !slices.Equal(snap.Unrerunnable, []string{"policy"}) || snap.incompleteReport() != "" {
		t.Fatal(snap.Unrerunnable, snap.incompleteReport())
	}

	unread := read(nil, errors.New("gh: Server Error (HTTP 500)"))
	if unread.CheckRulesErr == "" || !strings.Contains(unread.incompleteReport(), "failure-signature rules could not be read") {
		t.Fatalf("an unreadable rule source must leave the signatures unread: %+v", unread.CheckReports)
	}
	for _, report := range unread.CheckReports {
		if report.Signature != "" || report.SignatureRule != "" {
			t.Fatal(report)
		}
	}
}

func TestGHRerunChecksRefusesChecksItCannotRerun(t *testing.T) {
	called := false
	gh := GH{Run: func(context.Context, ...string) ([]byte, error) {
		called = true
		return nil, errors.New("unexpected")
	}}
	err := gh.RerunChecks(t.Context(), RerunRequest{Repo: "acme/app", HeadSHA: "aaa", Checks: []flow.CheckReport{{Name: "external-ci", Rerun: flow.RerunCapable}}})
	if err == nil || !strings.Contains(err.Error(), "cannot re-run external-ci") || called {
		t.Fatal(err, called)
	}
}

func TestReworkGuardAsksWithTheProviderReason(t *testing.T) {
	sl, snap, now := guardFixture()
	snap.SetCheckReports([]flow.CheckReport{{Name: "test", Required: true, State: flow.BaseCheckFailure, Signature: "FAILURE",
		Rerun: flow.RerunNotCapable, RerunReason: "the external suite offers no re-run"}})
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "ask" || step.Detail != "test (cannot re-run: test: the external suite offers no re-run)" {
		t.Fatal(step)
	}
	snap.SetCheckReports([]flow.CheckReport{{Name: "test", Required: true, State: flow.BaseCheckFailure, Signature: "FAILURE"}})
	if step := ReworkGuardStep(sl, snap, now); step.Kind != "incomplete" || !strings.Contains(step.Detail, "unread for test") {
		t.Fatalf("an unread re-run capability must take no automatic action: %+v", step)
	}
}

func TestFileFlakesReadSignaturesFromTheRepositoryRuleSource(t *testing.T) {
	fake := newFlakeFake(t)
	fake.rules = `{"failure_signatures":[{"id":"suite-flake","check":"` + flakeJobName + `","log":"^\\s*FLAKY (\\S+)$"}]}`
	fake.data["101/logs"] = "--- FAIL: TestNotListed (0.01s)\n  FLAKY suite/login\n"
	fake.data["201/logs"] = "--- FAIL: TestNotListed (0.01s)\n"
	if _, err := fake.file(nil); err != nil {
		t.Fatal(err)
	}
	body := fake.body()
	if !strings.Contains(body, "— failing tests: `suite/login`\n") || !strings.Contains(body, "— no failure-signature lines in the log\n") ||
		strings.Contains(body, "TestNotListed") || filedFlakeIntent(body) == "" {
		t.Fatalf("the repository's signature patterns must name the failing tests:\n%s", body)
	}

	closed := newFlakeFake(t)
	closed.rules = "x"
	closed.fails["rules"] = errors.New("gh: Server Error (HTTP 500)")
	if _, err := closed.file(nil); err == nil || !strings.Contains(err.Error(), "failure-signature rules") || len(closed.posts()) != 0 {
		t.Fatalf("an unreadable rule source must file nothing: %v, %d posts", err, len(closed.posts()))
	}
}

func TestFileFlakesFallBackToTheFailScanWhenTheRuleSourceIsForbidden(t *testing.T) {
	fake := newFlakeFake(t)
	fake.rules = "x"
	fake.fails["rules"] = errors.New("gh: Resource not accessible by integration (HTTP 403)")
	fake.data["101/logs"] = "--- FAIL: TestLogin (0.01s)\n"
	report, err := fake.file(nil)
	if err != nil {
		t.Fatal(err)
	}
	if body := fake.body(); !strings.Contains(body, "— failing tests: `TestLogin`\n") || filedFlakeIntent(body) == "" {
		t.Fatalf("a forbidden rule source must still file with the --- FAIL: scan:\n%s", body)
	}
	if !slices.ContainsFunc(report.Notes, func(note string) bool {
		return strings.Contains(note, "not readable with this installation's permissions")
	}) {
		t.Fatalf("the degraded rules read must be noted: %q", report.Notes)
	}
}

func TestGHRerunChecksIsIdempotentAtAHead(t *testing.T) {
	var posts int
	runs := `{"total_count":1,"workflow_runs":[{"id":12,"status":"completed","conclusion":"failure","run_attempt":1}]}`
	gh := GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		if args[2] == "GET" {
			return []byte(runs), nil
		}
		posts++
		runs = `{"total_count":1,"workflow_runs":[{"id":12,"status":"queued","conclusion":null,"run_attempt":2}]}`
		return nil, nil
	}}
	req := RerunRequest{Repo: "acme/app", HeadSHA: "aaa", Scope: RerunScope{Scoped: true, Runs: []int64{12}},
		Checks: []flow.CheckReport{{Name: "build", Required: true, State: flow.BaseCheckFailure, Rerun: flow.RerunCapable, Actions: true}}}
	for range 2 {
		if err := gh.RerunChecks(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	if posts != 1 {
		t.Fatalf("a repeated request while the run re-runs must not re-run it again: %d posts", posts)
	}
}

func TestGHRerunChecksRefusesAFirstAttemptStillRunning(t *testing.T) {
	var posts int
	runs := `{"total_count":2,"workflow_runs":[{"id":12,"status":"in_progress","conclusion":null,"run_attempt":1},{"id":13,"status":"completed","conclusion":"success","run_attempt":1}]}`
	gh := GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		if args[2] == "GET" {
			return []byte(runs), nil
		}
		posts++
		return nil, nil
	}}
	req := RerunRequest{Repo: "acme/app", HeadSHA: "aaa", Scope: RerunScope{Scoped: true, Runs: []int64{12, 13}},
		Checks: []flow.CheckReport{{Name: "test (macos)", Required: true, State: flow.BaseCheckFailure, Rerun: flow.RerunCapable, Actions: true}}}
	err := gh.RerunChecks(t.Context(), req)
	if err == nil || err.Error() != "no failed GitHub Actions run of a required check on aaa to re-run" || posts != 0 {
		t.Fatalf("a failed job whose run has not completed and was never re-run is no re-run in flight: %v, %d posts", err, posts)
	}
}
