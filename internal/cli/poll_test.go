package cli_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func TestGitHubPollDiscoversUnlinkedBranchPR(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.SubmitBranchWithoutPR(e)
	source := clienv.DiscoveringPRs{Calls: make(chan string, 1)}
	if out, code := clienv.Poll(e, source); code != 0 || !strings.Contains(out, "recorded I1.1 pr-opened acme/app#42") {
		t.Fatalf("poll exited %d:\n%s", code, out)
	}
	select {
	case got := <-source.Calls:
		if got != "acme/app metronome/I1.1" {
			t.Fatal(got)
		}
	default:
		t.Fatal("poll did not use branch discovery")
	}
	if pr := e.Board().Slices[0].PR; pr == nil || pr.Number != 42 {
		t.Fatal(pr)
	}
}

func TestGitHubPollMovesASliceThroughReviewFromTheCommandLine(t *testing.T) {
	e := clienv.NewEnv(t)
	backlog := e.File("backlog.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Add export", Owner: "pat", PredictedTier: clienv.Intp(1)}}})
	e.OK("pat", "backlog", "sync", backlog)
	e.OK("agent", "plan", "start")
	slices := e.File("slices.json", []flow.SliceSpec{{Title: "API endpoint", Repo: "acme/app", Approvers: []string{"rev"}}})
	e.OK("agent", "plan", "propose", "I1", "--slices", slices)
	e.OK("pat", "plan", "approve", "I1", "--tier", "1")
	e.OK("laptop", "next", "--runner", "laptop")
	e.OK("laptop", "submit", "R1", "--branch", "metronome/I1.1")

	prs := clienv.BranchPRs{"metronome/I1.1": {Repo: "acme/app", Number: 42, HeadSHA: "abc1234567", State: github.PROpen, HeadChecks: github.ChecksSuccess, ChecksRead: true}}
	out, code := clienv.Poll(e, prs)
	if code != 0 {
		t.Fatalf("poll exited %d:\n%s", code, out)
	}
	for _, want := range []string{"recorded I1.1 pr-opened acme/app#42 at abc1234", "recorded I1.1 checks green at abc1234", "recorded I1.1 ready-for-review"} {
		if !strings.Contains(out, want) {
			t.Fatalf("poll output lacks %q:\n%s", want, out)
		}
	}
	if u := e.Board().Usage; u.Execute != 0 || u.Review != 1 {
		t.Fatalf("usage in review = %+v", u)
	}

	snap := prs["metronome/I1.1"]
	snap.HeadChecks = github.ChecksFailure
	if out, code := clienv.Poll(e, prs); code != 0 || !strings.Contains(out, "checks failed") {
		t.Fatalf("poll exited %d:\n%s", code, out)
	}
	snap.HeadSHA, snap.HeadChecks, snap.HeadAuthor = "cccccccc", github.ChecksSuccess, "sam"
	if out, code := clienv.Poll(e, prs); code != 0 || !strings.Contains(out, "recorded I1.1 back in review at ccccccc, fixed outside a run by sam") {
		t.Fatalf("poll exited %d:\n%s", code, out)
	}
	snap.Reviews = []github.Review{{ID: "PRR_1", Author: "rev", State: github.ReviewApproved, CommitSHA: "cccccccc", SubmittedAt: time.Now()}}
	if out, code := clienv.Poll(e, prs); code != 0 || !strings.Contains(out, "recorded I1.1 approved by rev at ccccccc") {
		t.Fatalf("poll exited %d:\n%s", code, out)
	}
	if out, code := clienv.Poll(e, prs); code != 0 || strings.Contains(out, "recorded") {
		t.Fatalf("a repeat poll exited %d and recorded:\n%s", code, out)
	}
}

func stalledReworkEnv(t *testing.T) *env {
	t.Helper()
	e := clienv.NewEnv(t)
	backlog := e.File("backlog.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Add export", Owner: "pat", Slices: []flow.SliceSpec{{Title: "API endpoint", Repo: "acme/app"}}}}})
	e.OK("pat", "backlog", "sync", backlog)
	e.OK("agent", "plan", "start")
	e.OK("pat", "plan", "approve", "I1")
	e.OK("laptop", "next", "--runner", "laptop")
	e.OK("laptop", "submit", "R1", "--branch", "metronome/I1.1")
	e.OK("github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "aaa")
	e.OK("github", "github", "checks", "--slice", "I1.1", "--head", "aaa", "--failure")
	return e
}

func TestGitHubReworkFixedCommand(t *testing.T) {
	e := stalledReworkEnv(t)
	out := e.OK("github", "github", "rework-fixed", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "ccc", "--by", "sam")
	for _, want := range []string{"pr_opened", "checks_completed", "rework_fixed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q lacks %q", out, want)
		}
	}
	if out := e.OK("github", "help"); !strings.Contains(out, "github rework-fixed") {
		t.Fatal(out)
	}
}

func TestGitHubReworkFixedOnAGreenRerun(t *testing.T) {
	e := stalledReworkEnv(t)
	args := []string{"github", "rework-fixed", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "aaa"}
	if out, code := e.Run("github", append(args, "--by", "sam")...); code == 0 || !strings.Contains(out, "nothing was pushed") {
		t.Fatalf("rework-fixed with --by exited %d: %s", code, out)
	}
	if sl := e.Board().Slices[0]; sl.Status != flow.SliceStalled || sl.ReworkReason != flow.ResumeChecksFailed {
		t.Fatal(sl)
	}
	out := e.OK("github", args...)
	if !strings.Contains(out, "checks_completed") || !strings.Contains(out, "rework_fixed") || strings.Contains(out, "pr_opened") {
		t.Fatal(out)
	}
	if sl := e.Board().Slices[0]; sl.Status != flow.SliceInReview || sl.PR.HeadSHA != "aaa" {
		t.Fatal(sl)
	}
}

func TestGitHubReworkFixedRestoresRecordedApproval(t *testing.T) {
	for _, bind := range []bool{true, false} {
		name := "current occurrence"
		if bind {
			name = "explicit occurrence"
		}
		t.Run(name, func(t *testing.T) {
			e := stalledReworkEnv(t)
			args := []string{"github", "rework-fixed", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "aaa"}
			e.OK("github", args...)
			e.OK("github", "github", "approved", "--slice", "I1.1", "--head", "aaa", "--by", "rev")
			e.OK("github", "github", "checks", "--slice", "I1.1", "--head", "aaa", "--failure")
			client := api.Client{BaseURL: e.ServerURL(), Actor: "github", HTTP: e.HTTP}
			req := api.GitHubRequest{SliceID: "I1.1", HeadSHA: "aaa", Reason: flow.ResumeChecksFailedAfterApproval}
			var queued flow.Result
			if err := client.Post(t.Context(), "/v1/github/pr-rework", "red", req, &queued); err != nil {
				t.Fatal(err)
			}
			if out, code := e.Run("github", append(args, "--rework-event", "stale")...); code == 0 || !strings.Contains(out, "not the current rework") {
				t.Fatalf("stale restore exited %d: %s", code, out)
			}
			if bind {
				args = append(args, "--rework-event", e.Board().Slices[0].ReworkEvent)
			}
			if out := e.OK("github", args...); !strings.Contains(out, "pr_approved") || strings.Contains(out, "pr_opened") {
				t.Fatal(out)
			}
			if sl := e.Board().Slices[0]; sl.Status != flow.SliceApproved || sl.PR.ApprovedBy != "rev" {
				t.Fatal(sl)
			}
			if out := e.OK("github", "help"); !strings.Contains(out, "checks_failed slice turns green on a rerun, it returns to review") || !strings.Contains(out, "checks_failed_after_approval slice turns green on a rerun, it restores the recorded approval") {
				t.Fatal(out)
			}
		})
	}
}

func TestGitHubPollRefusesANegativeInterval(t *testing.T) {
	e := clienv.NewEnv(t)
	if out, code := clienv.Poll(e, clienv.BranchPRs{}, "--every", "-1m"); code != 2 || !strings.Contains(out, "--every") {
		t.Fatalf("poll --every -1m exited %d:\n%s", code, out)
	}
}

func TestGitHubPollReviewPageBudget(t *testing.T) {
	const fallback = "required-check data unavailable"
	e := clienv.NewEnv(t)
	clienv.SubmitBranchWithoutPR(e)
	e.OK("github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "aaa")
	if out, code := clienv.Poll(e, clienv.BranchPRs{}, "--review-page-budget", "0"); code != 2 || !strings.Contains(out, "--review-page-budget must be at least 1") {
		t.Fatal(out, code)
	}
	var calls int
	var fail bool
	gh := github.GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "isRequired") {
			return []byte(`{"data":{"repository":{"pullRequest":{"reviewDecision":"","headRefOid":"aaa","commits":{"nodes":[{"commit":{"oid":"aaa","statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[{"__typename":"StatusContext","context":"CI","state":"SUCCESS","isRequired":true}]}}}}]}}}}}`), nil
		}
		if args[0] == "pr" && args[1] == "list" {
			return []byte(`[{"number":7,"state":"OPEN","reviewDecision":"","headRefOid":"aaa","statusCheckRollup":[{"__typename":"StatusContext","context":"CI","state":"SUCCESS"}]}]`), nil
		}
		calls++
		if fail {
			return nil, errors.New("unavailable")
		}
		if !strings.Contains(strings.Join(args, " "), "withThreads=") {
			return []byte(`{"data":{"repository":{"pullRequest":{"reviewDecision":"","headRefOid":"aaa","reviewThreads":{"totalCount":1,"nodes":[{"id":"T1","comments":{}}],"pageInfo":{"hasNextPage":true}},"comments":{},"reviews":{}}}}}`), nil
		}
		return []byte(`{"data":{"repository":{"pullRequest":{"reviewDecision":"","headRefOid":"aaa","reviewThreads":{"totalCount":1,"nodes":[{"id":"T1","comments":{}}]},"comments":{},"reviews":{}}}}}`), nil
	}}
	if out, code := clienv.Poll(e, gh, "--review-page-budget", "1"); code != 1 || calls != 1 || strings.Contains(out, fallback) || !strings.Contains(out, "reviewThreads 1/1 (budget exhausted)") {
		t.Fatal(out, code, calls)
	}
	calls = 0
	if out, code := clienv.Poll(e, gh); code != 0 || calls != 2 || strings.Contains(out, fallback) {
		t.Fatal(out, code, calls)
	}
	calls, fail = 0, true
	out, code := clienv.Poll(e, gh)
	if code != 1 || calls != 1 || strings.Contains(out, fallback) || strings.Count(out, "incomplete GitHub review data") != 1 {
		t.Fatal(out, code, calls)
	}
	for _, part := range []string{"reviewThreads", "thread comments", "comments", "reviews"} {
		if !strings.Contains(out, part+" 0/? (error: unavailable)") {
			t.Fatal(out, part)
		}
	}
}

func TestGitHubPollDroppedPRClosedWindowFlag(t *testing.T) {
	e := clienv.NewEnv(t)
	for _, value := range []string{"168h", "1s", "1000ms", "1.5m"} {
		if out, code := clienv.Poll(e, clienv.BranchPRs{}, "--dropped-pr-closed-window", value); code != 0 {
			t.Fatal(value, code, out)
		}
	}
	for _, args := range [][]string{
		{"--dropped-pr-closed-window"}, {"--dropped-pr-closed-window", "bad"}, {"--dropped-pr-closed-window", ""},
		{"--dropped-pr-closed-window", "0s"}, {"--dropped-pr-closed-window", "-1s"}, {"--dropped-pr-closed-window", "1ms"}, {"--dropped-pr-closed-window", "1500ms"}, {"--dropped-pr-closed-window", "999999999999999h"},
	} {
		if out, code := clienv.Poll(e, clienv.BranchPRs{}, args...); code != 2 || !strings.Contains(out, "dropped-pr-closed-window") {
			t.Fatal(args, code, out)
		}
	}
	var out bytes.Buffer
	if code := cli.Run(t.Context(), []string{"help"}, &out, &out); code != 0 || !strings.Contains(out.String(), "--dropped-pr-closed-window 168h") {
		t.Fatal(code, out.String())
	}
}
