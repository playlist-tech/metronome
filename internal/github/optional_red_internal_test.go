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
