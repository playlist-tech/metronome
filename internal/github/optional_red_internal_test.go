package github

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

const optionalPending = `{"__typename":"CheckRun","name":"lint","status":"IN_PROGRESS","conclusion":"","startedAt":"2026-12-01T09:01:00Z","isRequired":false,"checkSuite":{"workflowRun":{"databaseId":2,"workflow":{"name":"CI"}}}}`
const optionalSuccess = `{"__typename":"CheckRun","name":"lint","status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2026-12-01T09:01:00Z","isRequired":false,"checkSuite":{"workflowRun":{"databaseId":2,"workflow":{"name":"CI"}}}}`

var requiredSuccess = strings.Replace(requiredFailure, `"conclusion":"FAILURE"`, `"conclusion":"SUCCESS"`, 1)

func optionalSnapshot(t *testing.T, mode string, nodes ...string) *Snapshot {
	t.Helper()
	obs, err := parseRequiredChecks([]byte(checkPage("aaa", false, nodes...)), "aaa")
	if err != nil {
		t.Fatal(err)
	}
	snap := open("aaa", ChecksPending)
	snap.Mergeable, snap.MergeState, snap.OptionalRed = "MERGEABLE", "UNSTABLE", mode
	snap.applyRequiredChecks(obs)
	return snap
}

func TestEnforceFoldsFailingOptionalChecksIntoTheGate(t *testing.T) {
	for _, mode := range []string{"", "rerun"} {
		snap := optionalSnapshot(t, mode, requiredSuccess, optionalFailure)
		if snap.HeadChecks != ChecksSuccess || snap.FailingChecks != nil || len(snap.RerunScope.Runs) != 0 || !slices.Equal(snap.NonRequiredFailing, []string{"lint"}) {
			t.Fatal(mode, snap)
		}
	}
	snap := optionalSnapshot(t, flow.OptionalRedEnforce, requiredSuccess, optionalFailure)
	if snap.HeadChecks != ChecksFailure || !slices.Equal(snap.FailingChecks, []string{"lint"}) || !slices.Equal(snap.RerunScope.Runs, []int64{2}) ||
		snap.FailedAt.Format(time.RFC3339) != "2026-12-01T09:01:00Z" || !snap.failingReported() || snap.rerunDecision().Kind == flow.RerunDecisionNotCapable {
		t.Fatal(snap)
	}
	if ready := snap.mergeReadiness(nil); ready.Readiness == ReadinessReady || !strings.Contains(ready.Reason, "checks failed") {
		t.Fatal(ready)
	}

	unrerunnable := optionalSnapshot(t, flow.OptionalRedEnforce, requiredSuccess, optionalStatus)
	if decision := unrerunnable.rerunDecision(); decision.Kind != flow.RerunDecisionNotCapable || !strings.Contains(decision.Reason, "external: not a GitHub Actions run") ||
		!slices.Equal(unrerunnable.Unrerunnable, []string{"external"}) {
		t.Fatal(decision, unrerunnable.Unrerunnable)
	}
}

func TestEnforcePendingOptionalCheckHoldsTheMergeGateAndSettleRule(t *testing.T) {
	ignored := optionalSnapshot(t, "", requiredSuccess, optionalPending)
	if ignored.HeadChecks != ChecksSuccess || ignored.RequiredPending != nil || strings.Contains(ignored.mergeReadiness(nil).Reason, "checks") {
		t.Fatal(ignored, ignored.mergeReadiness(nil))
	}
	if verdict, _ := ignored.settle(flow.Slice{}); verdict != flow.SettleProceed {
		t.Fatal(verdict)
	}

	held := optionalSnapshot(t, flow.OptionalRedEnforce, requiredSuccess, optionalPending)
	if held.HeadChecks != ChecksPending || !slices.Equal(held.RequiredPending, []string{"lint"}) || !strings.Contains(held.mergeReadiness(nil).Reason, "checks are not green") || held.requiredOnlyUnstable() {
		t.Fatal(held, held.mergeReadiness(nil))
	}
	if verdict, _ := held.settle(flow.Slice{}); verdict != flow.SettleWait {
		t.Fatal(verdict)
	}

	terminal := optionalSnapshot(t, flow.OptionalRedEnforce, requiredSuccess, optionalSuccess)
	if terminal.HeadChecks != ChecksSuccess || terminal.RequiredPending != nil || strings.Contains(terminal.mergeReadiness(nil).Reason, "checks") {
		t.Fatal(terminal, terminal.mergeReadiness(nil))
	}
	if verdict, _ := terminal.settle(flow.Slice{}); verdict != flow.SettleProceed {
		t.Fatal(verdict)
	}
}

func TestOptionalRedNeedsANonemptyRequiredSet(t *testing.T) {
	noneRequired := strings.Replace(requiredSuccess, `"isRequired":true`, `"isRequired":false`, 1)
	for _, nodes := range [][]string{{noneRequired, optionalFailure}, {noneRequired, optionalPending}} {
		want := optionalSnapshot(t, "", nodes...)
		for _, mode := range []string{flow.OptionalRedRerun, flow.OptionalRedEnforce} {
			got := optionalSnapshot(t, mode, nodes...)
			got.OptionalRed = ""
			if got.HeadChecks != want.HeadChecks || !slices.Equal(got.FailingChecks, want.FailingChecks) || !slices.Equal(got.RequiredPending, want.RequiredPending) ||
				len(got.OptionalFailing.Checks) != 0 || got.NonRequiredFailing != nil || got.NonRequiredPending != nil {
				t.Fatal(mode, got, want)
			}
			if _, ok := planOptionalRerun(flow.Slice{Status: flow.SliceInReview, PR: &flow.PR{Repo: "acme/app", Number: 7, HeadSHA: "aaa"}}, got); ok {
				t.Fatal("no optional re-run without a required set")
			}
		}
	}
}

func TestOptionalRerunReviewStatusNamesTheOutcome(t *testing.T) {
	settings := flow.MergeSettings{OnOptionalRed: flow.OptionalRedRerun}
	sl := flow.Slice{ID: "I1.1", Status: flow.SliceInReview, PR: &flow.PR{Repo: "acme/app", Number: 7, HeadSHA: "aaa"},
		OptionalRerun: &flow.OptionalRerun{HeadSHA: "aaa", At: time.Date(2026, 12, 1, 9, 3, 0, 0, time.UTC), FailedAt: time.Date(2026, 12, 1, 9, 1, 0, 0, time.UTC), Checks: []string{"lint"}, Runs: []int64{2}}}
	again := strings.Replace(optionalFailure, "09:01:00Z", "09:04:00Z", 1)
	for nodes, want := range map[string]string{
		optionalSuccess: "green after the re-run",
		optionalPending: "re-run requested; waiting for the result",
		again:           "failed again after the re-run",
	} {
		snap := optionalSnapshot(t, flow.OptionalRedRerun, requiredSuccess, nodes)
		line, ok := optionalRerunStatus(sl, snap, settings)
		if !ok {
			t.Fatal(want)
		}
		body := renderReviewStatus(reviewStatus{head: "aaa", lines: []statusLine{line}}, "")
		if !strings.Contains(body, "- optional checks `lint`: re-run once at `aaa`: "+want+"; optional checks never hold review, block merge or start rework") ||
			!strings.Contains(body, "**Not acting on, and why**") {
			t.Fatal(body)
		}
		if _, ok := optionalRerunStatus(sl, snap, flow.MergeSettings{}); ok {
			t.Fatal("the status line is only for merge.on_optional_red: rerun")
		}
	}
	moved := optionalSnapshot(t, flow.OptionalRedRerun, requiredSuccess, optionalSuccess)
	moved.HeadSHA = "bbb"
	if _, ok := optionalRerunStatus(sl, moved, settings); ok {
		t.Fatal("a record names only its own head")
	}
}

func optionalRerunSlice() flow.Slice {
	return flow.Slice{ID: "I1.1", Status: flow.SliceInReview, PR: &flow.PR{Repo: "acme/app", Number: 7, HeadSHA: "aaa"}}
}

func TestOptionalRerunSkipsARunTheReworkGuardReran(t *testing.T) {
	guardAt := time.Date(2026, 12, 1, 9, 3, 0, 0, time.UTC)
	rerunBuild := strings.Replace(requiredSuccess, "09:00:00Z", "09:04:00Z", 1)
	sharedLint := strings.Replace(strings.Replace(optionalFailure, `"databaseId":2`, `"databaseId":47120291675`, 1), "09:01:00Z", "09:04:00Z", 1)
	snap := optionalSnapshot(t, flow.OptionalRedRerun, rerunBuild, sharedLint)
	if snap.HeadChecks != ChecksSuccess {
		t.Fatal(snap)
	}
	// The tracker's clock runs an hour ahead of GitHub's: compared with the tracker's request time, the run the
	// required re-run restarted at 09:04 would look untouched and be re-run a second time.
	trackerAt := guardAt.Add(time.Hour)
	for name, attempt := range map[string]func(*flow.Slice){
		"rework guard": func(sl *flow.Slice) {
			sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: trackerAt, FailedAt: guardAt, Guard: flow.ReworkGuardRerun, Runs: []int64{47120291675}}
		},
		"required re-run": func(sl *flow.Slice) {
			sl.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: trackerAt, FailedAt: guardAt, Runs: []int64{47120291675}}
		},
	} {
		sl := optionalRerunSlice()
		attempt(&sl)
		plan, ok := planOptionalRerun(sl, snap)
		if !ok || plan.wait != "" || len(plan.checks) != 0 || !slices.Equal(plan.covered, []string{"lint"}) {
			t.Fatalf("%s: a run its required re-run already re-ran must not be requested again: %+v", name, plan)
		}
	}
	for name, attempt := range map[string]*flow.HeadAttempt{
		"guard ask":  {HeadSHA: "aaa", At: guardAt, FailedAt: guardAt, Guard: flow.ReworkGuardAsk, Resolved: true},
		"other head": {HeadSHA: "bbb", At: guardAt, FailedAt: guardAt, Guard: flow.ReworkGuardRerun},
	} {
		sl := optionalRerunSlice()
		sl.ReworkGuard = attempt
		if plan, ok := planOptionalRerun(sl, snap); !ok || !slices.Equal(plan.runs, []int64{47120291675}) {
			t.Fatalf("%s: %+v", name, plan)
		}
	}
}

func TestOptionalRerunUntouchedRunIsRerunWhenTheTrackerClockIsBehind(t *testing.T) {
	baseline := time.Date(2026, 12, 1, 9, 3, 0, 0, time.UTC)
	// The shared run's required check last started at 09:02, before the 09:03 check-start baseline GitHub reported
	// when the required re-run was requested, so that re-run did not restart it. The tracker's clock runs an hour
	// behind: compared with the tracker's request time the run would look re-run and lose its one optional re-run.
	untouched := strings.Replace(requiredSuccess, "09:00:00Z", "09:02:00Z", 1)
	sharedLint := strings.Replace(optionalFailure, `"databaseId":2`, `"databaseId":47120291675`, 1)
	snap := optionalSnapshot(t, flow.OptionalRedRerun, untouched, sharedLint)
	if got := snap.OptionalFailing.RequiredStarts[47120291675]; !got.Equal(baseline.Add(-time.Minute)) {
		t.Fatal(snap.OptionalFailing)
	}
	for name, attempt := range map[string]func(*flow.Slice){
		"rework guard": func(sl *flow.Slice) {
			sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline.Add(-time.Hour), FailedAt: baseline, Guard: flow.ReworkGuardRerun, Runs: []int64{47120291675}}
		},
		"required re-run": func(sl *flow.Slice) {
			sl.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline.Add(-time.Hour), FailedAt: baseline, Runs: []int64{47120291675}}
		},
	} {
		sl := optionalRerunSlice()
		attempt(&sl)
		plan, ok := planOptionalRerun(sl, snap)
		if !ok || plan.wait != "" || len(plan.covered) != 0 || !slices.Equal(plan.runs, []int64{47120291675}) {
			t.Fatalf("%s: a run the required re-run did not restart must get its own re-run: %+v", name, plan)
		}
	}
}

func TestOptionalRerunRunHoldingOnlyPassingRequiredChecksIsRerunOnce(t *testing.T) {
	baseline := time.Date(2026, 12, 1, 9, 3, 0, 0, time.UTC)
	// Run 47120291675 holds the failing required check the required re-run re-ran (it restarted at 09:04 and passed). Run 47
	// holds a passing required check that merely started at 09:05, after the baseline, and a failing optional check;
	// the required re-run never reached run 47.
	rerunBuild := strings.Replace(strings.Replace(requiredFailure, `"conclusion":"FAILURE"`, `"conclusion":"SUCCESS"`, 1), "09:00:00Z", "09:04:00Z", 1)
	passing := strings.Replace(strings.Replace(strings.Replace(requiredSuccess, `"databaseId":47120291675`, `"databaseId":47`, 1), `"name":"build"`, `"name":"unit"`, 1), "09:00:00Z", "09:05:00Z", 1)
	unrelatedLint := strings.Replace(optionalFailure, `"databaseId":2`, `"databaseId":47`, 1)
	snap := optionalSnapshot(t, flow.OptionalRedRerun, rerunBuild, passing, unrelatedLint)
	if snap.HeadChecks != ChecksSuccess || !snap.OptionalFailing.RequiredStarts[47].After(baseline) {
		t.Fatal(snap.HeadChecks, snap.OptionalFailing)
	}
	for name, attempt := range map[string]func(*flow.Slice){
		"rework guard": func(sl *flow.Slice) {
			sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline, FailedAt: baseline, Guard: flow.ReworkGuardRerun, Runs: []int64{47120291675}}
		},
		"required re-run": func(sl *flow.Slice) {
			sl.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline, FailedAt: baseline, Runs: []int64{47120291675}}
		},
	} {
		sl := optionalRerunSlice()
		attempt(&sl)
		plan, ok := planOptionalRerun(sl, snap)
		if !ok || plan.wait != "" || len(plan.covered) != 0 || !slices.Equal(plan.names(), []string{"lint"}) || !slices.Equal(plan.runs, []int64{47}) {
			t.Fatalf("%s: a run the required re-run never reached must get its own re-run: %+v", name, plan)
		}
	}
	// The same run is covered once the required re-run did re-run it.
	sl := optionalRerunSlice()
	sl.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline, FailedAt: baseline, Runs: []int64{47120291675, 47}}
	if plan, ok := planOptionalRerun(sl, snap); !ok || len(plan.checks) != 0 || !slices.Equal(plan.covered, []string{"lint"}) {
		t.Fatalf("a run the required re-run re-ran is covered: %+v", plan)
	}
}

// A required re-run recorded before its runs were kept names none. Once its required check passes, the head's failing
// scope is empty too, so only the record's check-start baseline tells which runs it may have re-run: a run whose
// required check started after it is not requested a second time at the head, and a run whose required checks all
// started before it, which that re-run cannot have reached, still gets its one optional re-run.
func TestOptionalRerunRequiredRerunRecordedWithoutRunsIsNotRepeated(t *testing.T) {
	baseline := time.Date(2026, 12, 1, 9, 3, 0, 0, time.UTC)
	// Run 47120291675 held the failing required check; the required re-run restarted it at 09:04 and it passed, but
	// its optional check failed again. Run 47's required check last started at 09:02, before the baseline.
	rerunBuild := strings.Replace(requiredSuccess, "09:00:00Z", "09:04:00Z", 1)
	sharedLint := strings.Replace(strings.Replace(optionalFailure, `"databaseId":2`, `"databaseId":47120291675`, 1), "09:01:00Z", "09:04:00Z", 1)
	untouched := strings.Replace(strings.Replace(strings.Replace(requiredSuccess, `"databaseId":47120291675`, `"databaseId":47`, 1), `"name":"build"`, `"name":"unit"`, 1), "09:00:00Z", "09:02:00Z", 1)
	untouchedLint := strings.Replace(strings.Replace(optionalFailure, `"databaseId":2`, `"databaseId":47`, 1), `"name":"lint"`, `"name":"style"`, 1)
	snap := optionalSnapshot(t, flow.OptionalRedRerun, rerunBuild, sharedLint, untouched, untouchedLint)
	if snap.HeadChecks != ChecksSuccess || len(snap.RerunScope.Runs) != 0 {
		t.Fatal(snap.HeadChecks, snap.RerunScope)
	}
	for name, attempt := range map[string]func(*flow.Slice){
		"rework guard": func(sl *flow.Slice) {
			sl.ReworkGuard = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline, FailedAt: baseline, Guard: flow.ReworkGuardRerun}
		},
		"required re-run": func(sl *flow.Slice) {
			sl.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline, FailedAt: baseline}
		},
	} {
		sl := optionalRerunSlice()
		attempt(&sl)
		plan, ok := planOptionalRerun(sl, snap)
		if !ok || plan.wait != "" || !slices.Equal(plan.covered, []string{"lint"}) || !slices.Equal(plan.names(), []string{"style"}) || !slices.Equal(plan.runs, []int64{47}) {
			t.Fatalf("%s: a run the required re-run restarted must not be re-run again, and an untouched run gets its own: %+v", name, plan)
		}
	}
}

func TestOptionalRerunLateStartingRunOutsideTheRequiredScopeIsRerunOnce(t *testing.T) {
	sl := optionalRerunSlice()
	baseline := time.Date(2026, 12, 1, 9, 3, 0, 0, time.UTC)
	sl.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: baseline, FailedAt: baseline}
	late := strings.Replace(optionalFailure, "09:01:00Z", "09:05:00Z", 1)
	snap := optionalSnapshot(t, flow.OptionalRedRerun, requiredSuccess, late)
	plan, ok := planOptionalRerun(sl, snap)
	if !ok || plan.wait != "" || len(plan.covered) != 0 || !slices.Equal(plan.names(), []string{"lint"}) || !slices.Equal(plan.runs, []int64{2}) {
		t.Fatalf("a late-starting run the required re-run did not cover must get its own re-run: %+v", plan)
	}
	sl.OptionalRerun = &flow.OptionalRerun{HeadSHA: "aaa", Checks: []string{"lint"}, Runs: []int64{2}}
	if _, ok := planOptionalRerun(sl, snap); ok {
		t.Fatal("only once per head")
	}
}
