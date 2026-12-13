package github

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

const (
	requiredBuildGreen  = `{"__typename":"CheckRun","name":"build","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-12-01T09:00:00Z","isRequired":true,"checkSuite":{"workflowRun":{"databaseId":1,"workflow":{"name":"CI"}}}}`
	approvalCountStatus = `{"__typename":"StatusContext","context":"Approval count","state":"PENDING","createdAt":"2026-12-01T09:00:00Z","isRequired":true}`
	requiredReviewState = `{"__typename":"StatusContext","context":"Required review","state":"PENDING","createdAt":"2026-12-01T09:00:00Z","isRequired":true}`
)

var foundationApprovalChecks = []string{"Approval count", "Required review"}

func readApprovalSnapshot(t *testing.T, approvalChecks []string, checks ...string) *Snapshot {
	t.Helper()
	gh := GH{Run: func(context.Context, ...string) ([]byte, error) {
		return []byte(checkPage("aaa", false, checks...)), nil
	}}
	snap := open("aaa", ChecksPending)
	snap.Mergeable, snap.MergeState, snap.ReviewDecision = "MERGEABLE", "BLOCKED", "APPROVED"
	snap.Reviews = []Review{{ID: "review-1", Author: "rev", State: ReviewApproved, CommitSHA: "aaa"}}
	snap.ApprovalChecks = approvalChecks
	if err := gh.RequiredChecks(t.Context(), snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestApprovalChecksLeftOutOfGreenChecks(t *testing.T) {
	approvalCountGreen := strings.Replace(approvalCountStatus, `"PENDING"`, `"SUCCESS"`, 1)
	for _, test := range []struct {
		name           string
		approvalChecks []string
		checks         []string
		want           Checks
		waiting        []string
	}{
		{name: "unset counts approval gates", checks: []string{requiredBuildGreen, approvalCountStatus, requiredReviewState}, want: ChecksPending},
		{name: "listed gates pending", approvalChecks: foundationApprovalChecks, checks: []string{requiredBuildGreen, approvalCountStatus, requiredReviewState}, want: ChecksSuccess, waiting: foundationApprovalChecks},
		{name: "unlisted failure stays red", approvalChecks: foundationApprovalChecks, checks: []string{strings.Replace(requiredBuildGreen, `"SUCCESS"`, `"FAILURE"`, 1), approvalCountStatus, requiredReviewState}, want: ChecksFailure, waiting: foundationApprovalChecks},
		{name: "unlisted pending stays pending", approvalChecks: []string{"Approval count"}, checks: []string{requiredBuildGreen, approvalCountStatus, requiredReviewState}, want: ChecksPending, waiting: []string{"Approval count"}},
		{name: "listed gate green", approvalChecks: foundationApprovalChecks, checks: []string{requiredBuildGreen, approvalCountGreen, requiredReviewState}, want: ChecksSuccess, waiting: []string{"Required review"}},
		{name: "optional listed gate does not wait", approvalChecks: foundationApprovalChecks, checks: []string{requiredBuildGreen, strings.Replace(approvalCountStatus, `"isRequired":true`, `"isRequired":false`, 1)}, want: ChecksSuccess},
		{name: "only gates required counts the rest", approvalChecks: foundationApprovalChecks, checks: []string{optionalFailure, approvalCountStatus}, want: ChecksFailure, waiting: []string{"Approval count"}},
		{name: "only listed gates is green", approvalChecks: foundationApprovalChecks, checks: []string{approvalCountStatus, requiredReviewState}, want: ChecksSuccess, waiting: foundationApprovalChecks},
		{name: "only listed gates failing is green", approvalChecks: foundationApprovalChecks, checks: []string{strings.Replace(approvalCountStatus, `"PENDING"`, `"FAILURE"`, 1)}, want: ChecksSuccess, waiting: []string{"Approval count"}},
		{name: "unset counts only gates", checks: []string{approvalCountStatus, requiredReviewState}, want: ChecksPending},
		{name: "no checks stays none", approvalChecks: foundationApprovalChecks, want: ChecksNone},
		{name: "unset no checks stays none", want: ChecksNone},
	} {
		t.Run(test.name, func(t *testing.T) {
			snap := readApprovalSnapshot(t, test.approvalChecks, test.checks...)
			if snap.HeadChecks != test.want || !slices.Equal(snap.ApprovalWaiting, test.waiting) {
				t.Fatalf("head checks %s, waiting %q", snap.HeadChecks, snap.ApprovalWaiting)
			}
		})
	}
}

func TestApprovalChecksRecordGreenAndMoveToReview(t *testing.T) {
	for _, approvalChecks := range [][]string{nil, foundationApprovalChecks} {
		snap := readApprovalSnapshot(t, approvalChecks, requiredBuildGreen, approvalCountStatus, requiredReviewState)
		sl := inReview("aaa")
		sl.Status = flow.SlicePROpen
		sl.PR.ChecksRecorded, sl.PR.ChecksGreen = false, false
		actions, _ := Reconcile(sl, snap)
		if approvalChecks == nil {
			if len(actions) != 0 {
				t.Fatal("pending approval gates recorded checks without approval_checks", actions)
			}
			continue
		}
		if got := events(actions); len(got) < 2 || got[0] != "checks" || got[1] != "ready-for-review" || !actions[0].Request.Success {
			t.Fatal(actions)
		}
	}
	onlyGates := readApprovalSnapshot(t, foundationApprovalChecks, approvalCountStatus, requiredReviewState)
	if onlyGates.AnyRequired || onlyGates.RerunScope.Scoped || onlyGates.NonRequiredFailing != nil || onlyGates.NonRequiredPending != nil || !onlyGates.ChecksRead {
		t.Fatalf("only-gates head is not read as a green head without required checks: %+v", onlyGates)
	}
	sl := inReview("aaa")
	sl.Status = flow.SlicePROpen
	sl.PR.ChecksRecorded, sl.PR.ChecksGreen = false, false
	if actions, _ := Reconcile(sl, onlyGates); len(events(actions)) < 2 || events(actions)[0] != "checks" || events(actions)[1] != "ready-for-review" || !actions[0].Request.Success {
		t.Fatal("only-gates head did not move to review", actions)
	}
	failing := readApprovalSnapshot(t, foundationApprovalChecks, strings.Replace(requiredBuildGreen, `"SUCCESS"`, `"FAILURE"`, 1), approvalCountStatus, requiredReviewState)
	sl = inReview("aaa")
	sl.Status = flow.SlicePROpen
	sl.PR.ChecksRecorded, sl.PR.ChecksGreen = false, false
	if actions, _ := Reconcile(sl, failing); !slices.Equal(events(actions), []string{"checks"}) || actions[0].Request.Success {
		t.Fatal(actions)
	}
}

func TestApprovalChecksStillGateMergeReadiness(t *testing.T) {
	snap := readApprovalSnapshot(t, foundationApprovalChecks, requiredBuildGreen, approvalCountStatus, requiredReviewState)
	ready := snap.mergeReadiness([]string{"rev"})
	if ready.Readiness != ReadinessNotReady || ready.Reason != "no longer ready: waiting on approval checks: Approval count, Required review" || snap.readyToMerge([]string{"rev"}) {
		t.Fatal(ready)
	}
	approved := readApprovalSnapshot(t, foundationApprovalChecks, requiredBuildGreen,
		strings.Replace(approvalCountStatus, `"PENDING"`, `"SUCCESS"`, 1), strings.Replace(requiredReviewState, `"PENDING"`, `"SUCCESS"`, 1))
	approved.MergeState = "CLEAN"
	if ready := approved.mergeReadiness([]string{"rev"}); ready.Readiness != ReadinessReady {
		t.Fatal(ready)
	}
}

func TestApprovalChecksExplainBlockedHumanReview(t *testing.T) {
	settings := flow.DefaultReviewSettings()
	read := &ActivityRead{Activity: &Activity{HeadSHA: "aaa", ReviewDecision: "APPROVED"}}
	unset := readApprovalSnapshot(t, nil, requiredBuildGreen, approvalCountStatus, requiredReviewState)
	if got := HumanReviewReadiness(settings, flow.MergeSettings{}, unset, read); got.Reason != "checks are not green" {
		t.Fatal(got)
	}
	gated := readApprovalSnapshot(t, foundationApprovalChecks, requiredBuildGreen, approvalCountStatus, requiredReviewState)
	if got := HumanReviewReadiness(settings, flow.MergeSettings{}, gated, read); got.Reason == "PR is blocked for a reason other than required review" || got.Reason == "checks are not green" {
		t.Fatal(got)
	}
	gated.ApprovalWaiting = nil
	if got := HumanReviewReadiness(settings, flow.MergeSettings{}, gated, read); got.Reason != "PR is blocked for a reason other than required review" {
		t.Fatal(got)
	}
}

func TestApprovalChecksGreenAtFromNonGateChecks(t *testing.T) {
	buildDone := strings.Replace(requiredBuildGreen, `"startedAt":"2026-12-01T09:00:00Z"`, `"startedAt":"2026-12-01T09:00:00Z","completedAt":"2026-12-01T09:05:00Z"`, 1)
	lintPending := `{"__typename":"CheckRun","name":"lint","status":"IN_PROGRESS","conclusion":"","startedAt":"2026-12-01T09:01:00Z","isRequired":false,"checkSuite":{"workflowRun":{"databaseId":2,"workflow":{"name":"CI"}}}}`
	verifyStatus := `{"__typename":"StatusContext","context":"verify","state":"SUCCESS","createdAt":"2026-12-01T09:07:00Z","isRequired":true}`
	approvalCountLate := strings.Replace(strings.Replace(approvalCountStatus, `"PENDING"`, `"SUCCESS"`, 1), "09:00:00Z", "10:00:00Z", 1)
	greenAt := func(minute int) time.Time { return time.Date(2026, 12, 1, 9, minute, 0, 0, time.UTC) }
	for _, test := range []struct {
		name           string
		approvalChecks []string
		checks         []string
		want           time.Time
	}{
		{name: "gates pending", approvalChecks: foundationApprovalChecks, checks: []string{buildDone, approvalCountStatus, requiredReviewState}, want: greenAt(5)},
		{name: "latest non-gate completion", approvalChecks: foundationApprovalChecks, checks: []string{buildDone, verifyStatus, approvalCountStatus}, want: greenAt(7)},
		{name: "optional pending ignored when required checks exist", approvalChecks: foundationApprovalChecks, checks: []string{buildDone, lintPending, approvalCountStatus}, want: greenAt(5)},
		{name: "gate completion ignored", approvalChecks: foundationApprovalChecks, checks: []string{buildDone, approvalCountLate, requiredReviewState}, want: greenAt(5)},
		{name: "non-gate pending", approvalChecks: foundationApprovalChecks, checks: []string{strings.Replace(buildDone, `"COMPLETED"`, `"IN_PROGRESS"`, 1), approvalCountStatus}},
		{name: "unset leaves green time alone", checks: []string{buildDone, approvalCountStatus, requiredReviewState}},
		{name: "unset all green leaves green time alone", checks: []string{buildDone}},
	} {
		t.Run(test.name, func(t *testing.T) {
			snap := readApprovalSnapshot(t, test.approvalChecks, test.checks...)
			if !snap.ChecksGreenAt.Equal(test.want) {
				t.Fatalf("checks green at %s, want %s", snap.ChecksGreenAt, test.want)
			}
		})
	}
	snap := readApprovalSnapshot(t, foundationApprovalChecks, buildDone, approvalCountStatus, requiredReviewState)
	if reach := humanReviewReach(flow.DefaultReviewSettings(), snap, &Activity{HeadSHA: "aaa"}); !reach.Equal(greenAt(5)) {
		t.Fatalf("human review reach %s, want the non-gate green time", reach)
	}
}

func TestApprovalChecksRefuseConversationBlockedHumanReview(t *testing.T) {
	settings := flow.DefaultReviewSettings()
	const blocked = "PR is blocked for a reason other than required review"
	thread := func(resolved bool) []Thread {
		return []Thread{{ID: "thread", Resolved: resolved, Comments: []Comment{{ID: "c", Author: Author{Login: "rev"}, CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}}}
	}
	for _, test := range []struct {
		name     string
		decision string
		threads  []Thread
		refused  bool
	}{
		{name: "unresolved conversation", decision: "APPROVED", threads: thread(false), refused: true},
		{name: "unresolved conversation without a review decision", threads: thread(false), refused: true},
		{name: "resolved conversation", decision: "APPROVED", threads: thread(true)},
		{name: "no conversations", decision: "APPROVED"},
		{name: "review required explains the block", decision: "REVIEW_REQUIRED", threads: thread(false)},
	} {
		t.Run(test.name, func(t *testing.T) {
			snap := readApprovalSnapshot(t, foundationApprovalChecks, requiredBuildGreen, approvalCountStatus, requiredReviewState)
			snap.ReviewDecision = test.decision
			read := &ActivityRead{Activity: &Activity{HeadSHA: "aaa", ReviewDecision: test.decision, Threads: test.threads}}
			got := HumanReviewReadiness(settings, flow.MergeSettings{}, snap, read)
			if refused := got.Readiness == ReadinessNotReady && got.Reason == blocked; refused != test.refused {
				t.Fatalf("readiness %v %q, refused want %t", got.Readiness, got.Reason, test.refused)
			}
		})
	}
}

// branchRules answers the base-branch reads RequiredChecks makes for a gate-blocked head.
type branchRules struct {
	rules      string
	protection string
	err        string
}

func (rules branchRules) run(checks ...string) func(context.Context, ...string) ([]byte, error) {
	return func(_ context.Context, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "api graphql"):
			return []byte(checkPage("aaa", false, checks...)), nil
		case rules.err != "" && strings.Contains(joined, rules.err):
			return nil, errors.New("gh: Not Found (HTTP 404)")
		case joined == "pr view 7 --repo acme/app --json baseRefName":
			return []byte(`{"baseRefName":"main"}`), nil
		case joined == "api --paginate --slurp repos/acme/app/rules/branches/main":
			return []byte(rules.rules), nil
		case joined == "api repos/acme/app/branches/main":
			return []byte(`{"protection":{"enabled":` + strconv.FormatBool(rules.protection != "") + `}}`), nil
		case joined == "api repos/acme/app/branches/main/protection":
			return []byte(rules.protection), nil
		}
		return nil, errors.New("unexpected gh call: " + joined)
	}
}

func readGatedSnapshot(t *testing.T, rules branchRules) *Snapshot {
	t.Helper()
	snap := open("aaa", ChecksPending)
	snap.Mergeable, snap.MergeState, snap.ReviewDecision = "MERGEABLE", "BLOCKED", "APPROVED"
	snap.ApprovalChecks = foundationApprovalChecks
	if err := (GH{Run: rules.run(requiredBuildGreen, approvalCountStatus, requiredReviewState)}).RequiredChecks(t.Context(), snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestApprovalChecksConversationResolutionFollowsBaseBranch(t *testing.T) {
	const blocked = "PR is blocked for a reason other than required review"
	const unrequired = `[[{"type":"pull_request","parameters":{"required_approving_review_count":1,"required_review_thread_resolution":false}}]]`
	const required = `[[{"type":"pull_request","parameters":{"required_approving_review_count":1,"required_review_thread_resolution":true}}]]`
	const classicOff = `{"required_conversation_resolution":{"enabled":false}}`
	const classicOn = `{"required_conversation_resolution":{"enabled":true}}`
	const noRules = `[[]]`
	openThread := func(login string) []Thread {
		return []Thread{{ID: "thread", Comments: []Comment{{ID: "c", Author: Author{Login: login}, CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}}}}
	}
	for _, test := range []struct {
		name       string
		rules      branchRules
		decision   string
		login      string
		wantRead   bool
		wantNeeded bool
		refused    string
	}{
		{name: "ruleset without resolution keeps the ask", rules: branchRules{rules: unrequired}, decision: "APPROVED", login: "optional-bot", wantRead: true},
		{name: "no ruleset and no classic protection keeps the ask", rules: branchRules{rules: noRules}, decision: "APPROVED", login: "optional-bot", wantRead: true},
		{name: "classic protection without resolution keeps the ask", rules: branchRules{rules: noRules, protection: classicOff}, decision: "APPROVED", login: "optional-bot", wantRead: true},
		{name: "ruleset requiring resolution refuses", rules: branchRules{rules: required}, decision: "APPROVED", login: "optional-bot", wantRead: true, wantNeeded: true, refused: blocked},
		{name: "classic protection requiring resolution refuses", rules: branchRules{rules: noRules, protection: classicOn}, decision: "APPROVED", login: "optional-bot", wantRead: true, wantNeeded: true, refused: blocked},
		{name: "requiring resolution without a review decision refuses", rules: branchRules{rules: required}, login: "optional-bot", wantRead: true, wantNeeded: true, refused: blocked},
		{name: "review required explains the block", rules: branchRules{rules: required}, decision: "REVIEW_REQUIRED", login: "optional-bot", wantRead: true, wantNeeded: true},
		{name: "unreadable rules refuse", rules: branchRules{err: "rules/branches"}, decision: "APPROVED", login: "optional-bot", refused: blocked},
		{name: "unreadable classic protection refuses", rules: branchRules{rules: noRules, protection: classicOff, err: "/protection"}, decision: "APPROVED", login: "optional-bot", refused: blocked},
		{name: "required reviewer's thread refuses without resolution", rules: branchRules{rules: unrequired}, decision: "APPROVED", login: "team", wantRead: true, refused: "a required reviewer's thread is unresolved"},
	} {
		t.Run(test.name, func(t *testing.T) {
			snap := readGatedSnapshot(t, test.rules)
			if snap.ConversationResolutionRead != test.wantRead || snap.ConversationResolutionRequired != test.wantNeeded {
				t.Fatalf("conversation resolution read %t required %t, want %t %t", snap.ConversationResolutionRead, snap.ConversationResolutionRequired, test.wantRead, test.wantNeeded)
			}
			snap.ReviewDecision = test.decision
			settings := flow.DefaultReviewSettings()
			settings.RequiredAIReviewers = []string{"team"}
			read := &ActivityRead{Activity: &Activity{HeadSHA: "aaa", ReviewDecision: test.decision, Threads: openThread(test.login),
				ReviewBodies: []ReviewBody{{Comment: Comment{Author: Author{Login: "team"}}, CommitSHA: "aaa", State: ReviewCommented}}}}
			got := HumanReviewReadiness(settings, flow.MergeSettings{}, snap, read)
			if test.refused == "" && (got.Readiness == ReadinessNotReady || got.Reason == blocked) {
				t.Fatalf("readiness %v %q, want the human-review ask", got.Readiness, got.Reason)
			}
			if test.refused != "" && (got.Readiness != ReadinessNotReady || got.Reason != test.refused) {
				t.Fatalf("readiness %v %q, want refusal %q", got.Readiness, got.Reason, test.refused)
			}
		})
	}
}

func TestApprovalChecksSkipConversationReadWithoutGateBlock(t *testing.T) {
	calls := 0
	run := branchRules{rules: `[[]]`}.run(requiredBuildGreen)
	snap := open("aaa", ChecksPending)
	snap.Mergeable, snap.MergeState, snap.ApprovalChecks = "MERGEABLE", "BLOCKED", foundationApprovalChecks
	gh := GH{Run: func(ctx context.Context, args ...string) ([]byte, error) { calls++; return run(ctx, args...) }}
	if err := gh.RequiredChecks(t.Context(), snap); err != nil || calls != 1 || snap.ConversationResolutionRead {
		t.Fatalf("err %v calls %d read %t, want one checks read and no branch-rule read without a waiting gate", err, calls, snap.ConversationResolutionRead)
	}
}

func TestApprovalChecksOnlyGatesKeepGreenTime(t *testing.T) {
	snap := open("aaa", ChecksPending)
	snap.ApprovalChecks = foundationApprovalChecks
	snap.ChecksGreenAt = time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)
	want := snap.ChecksGreenAt
	obs, err := parseRequiredChecks([]byte(checkPage("aaa", false, approvalCountStatus, requiredReviewState)), "aaa")
	if err != nil {
		t.Fatal(err)
	}
	snap.applyRequiredChecks(obs)
	if snap.HeadChecks != ChecksSuccess || !snap.ChecksGreenAt.Equal(want) {
		t.Fatalf("checks %v green at %s, want success and the earlier green time %s", snap.HeadChecks, snap.ChecksGreenAt, want)
	}
}
