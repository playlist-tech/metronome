package github

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func settleSnap(checks Checks, failing, pending, unrerunnable []string) *Snapshot {
	snap := open("aaa", checks)
	snap.Mergeable, snap.MergeState = "MERGEABLE", "BEHIND"
	snap.FailingChecks, snap.RequiredPending = failing, pending
	var reports []flow.CheckReport
	for _, name := range failing {
		report := flow.CheckReport{Name: name, Required: true, State: flow.BaseCheckFailure, Signature: "FAILURE", Rerun: flow.RerunCapable, Actions: true}
		if slices.Contains(unrerunnable, name) {
			report.Rerun, report.RerunReason, report.Actions = flow.RerunNotCapable, "not a GitHub Actions run", false
		}
		reports = append(reports, report)
	}
	snap.SetCheckReports(reports)
	return snap
}

func TestMergeStepBranchUpdateWaitsForRunningRequiredChecks(t *testing.T) {
	sl := inReview("aaa")
	settings := flow.MergeSettings{OnBehind: "update", UpdateBehind: "always", OnRedAfterApproval: "rerun_then_rework"}
	for _, test := range []struct {
		name    string
		snap    *Snapshot
		want    string
		running bool
		held    string
	}{
		{"required check running", settleSnap(ChecksPending, nil, []string{"build"}, nil), "wait", true, "build"},
		{"required set terminal", settleSnap(ChecksSuccess, nil, nil, nil), "update", false, ""},
		{"unreadable required set", func() *Snapshot { s := settleSnap(ChecksSuccess, nil, nil, nil); s.ChecksRead = false; return s }(), "settle-unread", false, ""},
		{"base-red hold is not a running-check hold", func() *Snapshot {
			s := settleSnap(ChecksPending, nil, []string{"build"}, nil)
			s.BaseHold = "red"
			return s
		}(), "wait", false, "base-branch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			step := MergeStep(sl, test.snap, settings, t0, func() string { return "base" })
			if step.Kind != test.want || step.Running != test.running {
				t.Fatal(step)
			}
			if test.want == "wait" && !strings.Contains(step.Detail, test.held) {
				t.Fatal(step)
			}
		})
	}
}

func TestMergeStepReworkWaitsUnlessEveryFailureIsTheCodes(t *testing.T) {
	sl := inReview("aaa")
	sl.Status, sl.PR.ApprovedSHA = flow.SliceApproved, "aaa"
	settings := flow.MergeSettings{OnBehind: "ignore", OnRedAfterApproval: "rerun_then_rework"}
	red := func(failing, pending, unrerunnable []string) *Snapshot {
		snap := settleSnap(ChecksFailure, failing, pending, unrerunnable)
		snap.MergeState = "UNSTABLE"
		return snap
	}
	for _, test := range []struct {
		name string
		snap *Snapshot
		want string
	}{
		{"failure that cannot be re-run proceeds while another check runs", red([]string{"policy"}, []string{"build"}, []string{"policy"}), "rework"},
		{"re-runnable failure waits for running checks", red([]string{"unit"}, []string{"build"}, nil), "rerun"},
		{"unreadable required set holds the rework", func() *Snapshot {
			s := red([]string{"policy"}, nil, []string{"policy"})
			s.ChecksRead = false
			return s
		}(), "settle-unread"},
	} {
		t.Run(test.name, func(t *testing.T) {
			step := MergeStep(sl, test.snap, settings, t0, func() string { return "base" })
			if step.Kind != test.want {
				t.Fatal(step)
			}
		})
	}

	t.Run("repeat failure past re-run proceeds while another check runs", func(t *testing.T) {
		repeat := sl
		repeat.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: t0, FailedAt: t0}
		snap := red([]string{"unit"}, []string{"build"}, nil)
		snap.FailedAt = t0.Add(1)
		if step := MergeStep(repeat, snap, settings, t0, func() string { return "base" }); step.Kind != "rework" {
			t.Fatal(step)
		}
	})
	t.Run("running required check holds a rework that is not known to be the code's", func(t *testing.T) {
		held := sl
		held.ChecksRerun = &flow.HeadAttempt{HeadSHA: "aaa", At: t0, FailedAt: t0}
		snap := red([]string{"unit"}, []string{"build"}, nil)
		step := MergeStep(held, snap, settings, t0.Add(AttemptGrace), func() string { return "base" })
		if step.Kind != "wait" || !step.Running || !strings.Contains(step.Detail, "build") {
			t.Fatal(step)
		}
	})
}

func TestReconcileHoldsReworkWhileRequiredChecksRun(t *testing.T) {
	settings := flow.MergeSettings{OnConflict: "rework", OnBehind: "update", OnRedAfterApproval: "rework"}
	for _, approved := range []bool{false, true} {
		pushed := []string{"checks"}
		if approved {
			pushed = []string{"checks", "pr-rework"}
		}
		for _, test := range []struct {
			name string
			edit func(*Snapshot)
			want []string
			held string
		}{
			{"required check running", func(s *Snapshot) { s.FailingChecks, s.RequiredPending = []string{"unit"}, []string{"build"} }, nil, "build"},
			{"every failure is the code's", func(s *Snapshot) {
				s.FailingChecks, s.RequiredPending, s.Unrerunnable = []string{"policy"}, []string{"build"}, []string{"policy"}
			}, pushed, ""},
			{"required set terminal", func(s *Snapshot) { s.FailingChecks = []string{"unit"} }, pushed, ""},
			// The record starts the rework and MergeStep never gates it, so an unreadable set fails closed here.
			{"unreadable required set", func(s *Snapshot) { s.ChecksRead = false }, nil, "no push"},
		} {
			t.Run(fmt.Sprintf("approved=%t/%s", approved, test.name), func(t *testing.T) {
				sl := inReview("aaa")
				if approved {
					sl.Status, sl.PR.ApprovedSHA = flow.SliceApproved, "aaa"
				}
				snap := open("aaa", ChecksFailure)
				snap.Mergeable, snap.MergeState = "MERGEABLE", "UNSTABLE"
				test.edit(snap)
				actions, notes := ReconcileWith(sl, snap, settings)
				if got := events(actions); strings.Join(got, ",") != strings.Join(test.want, ",") {
					t.Fatal(actions, notes)
				}
				joined := strings.Join(notes, "\n")
				if test.want == nil && (!strings.Contains(joined, "checks failed on aaa; rework push held") || !strings.Contains(joined, test.held)) {
					t.Fatal(notes)
				}
				if snap.pushHeldRunning != (test.held == "build") {
					t.Fatal(snap.pushHeldRunning, notes)
				}
			})
		}
	}
}

func TestApplyRequiredChecksReportsRunningRequiredChecks(t *testing.T) {
	obs := []checkObs{
		{typename: "CheckRun", workflow: "CI", name: "unit", status: "COMPLETED", conclusion: "FAILURE", started: t0, completed: t0, required: true, runID: 1},
		{typename: "CheckRun", workflow: "CI", name: "build", status: "IN_PROGRESS", started: t0, required: true, runID: 2},
		{typename: "CheckRun", workflow: "CI", name: "lint", status: "IN_PROGRESS", started: t0, runID: 3},
	}
	snap := &Snapshot{HeadSHA: "aaa"}
	snap.applyRequiredChecks(obs)
	if !snap.ChecksRead || snap.HeadChecks != ChecksFailure || strings.Join(snap.RequiredPending, ",") != "build" || strings.Join(snap.FailingChecks, ",") != "unit" {
		t.Fatal(snap)
	}
}

func TestReconcileHoldsBehindBaseReworkUntilRequiredChecksSettle(t *testing.T) {
	settings := flow.MergeSettings{OnConflict: "rework", OnBehind: "rework", OnRedAfterApproval: "rework"}
	for _, approved := range []bool{false, true} {
		for _, test := range []struct {
			name   string
			checks Checks
			edit   func(*Snapshot)
			rework bool
			held   string
		}{
			{"required check running", ChecksPending, func(s *Snapshot) { s.RequiredPending = []string{"build"} }, false, "build"},
			{"required set terminal", ChecksSuccess, func(*Snapshot) {}, true, ""},
			{"unreadable required set", ChecksSuccess, func(s *Snapshot) { s.ChecksRead = false }, false, "no push"},
		} {
			t.Run(fmt.Sprintf("approved=%t/%s", approved, test.name), func(t *testing.T) {
				sl := inReview("aaa")
				if approved {
					sl.Status, sl.PR.ApprovedSHA = flow.SliceApproved, "aaa"
				}
				snap := settleSnap(test.checks, nil, nil, nil)
				test.edit(snap)
				actions, notes := ReconcileWith(sl, snap, settings)
				if got := slices.Contains(events(actions), "pr-rework"); got != test.rework {
					t.Fatal(actions, notes)
				}
				if test.rework && actions[len(actions)-1].Request.Reason != flow.ResumeBehindBase {
					t.Fatal(actions)
				}
				joined := strings.Join(notes, "\n")
				if !test.rework && (!strings.Contains(joined, "behind base at aaa; rework push held") || !strings.Contains(joined, test.held)) {
					t.Fatal(notes)
				}
				if snap.pushHeldRunning != (test.held == "build") {
					t.Fatal(snap.pushHeldRunning, notes)
				}
			})
		}
	}

	t.Run("every failure is the code's", func(t *testing.T) {
		snap := settleSnap(ChecksFailure, []string{"policy"}, []string{"build"}, []string{"policy"})
		actions, notes := ReconcileWith(inReview("aaa"), snap, settings)
		if len(actions) != 1 || actions[0].Event != "pr-rework" || actions[0].Request.Reason != flow.ResumeBehindBase {
			t.Fatal(actions, notes)
		}
	})
	t.Run("a re-runnable failure waits for running checks", func(t *testing.T) {
		snap := settleSnap(ChecksFailure, []string{"unit"}, []string{"build"}, nil)
		actions, notes := ReconcileWith(inReview("aaa"), snap, settings)
		if len(actions) != 0 || !snap.pushHeldRunning || !strings.Contains(strings.Join(notes, "\n"), "rework push held") {
			t.Fatal(actions, notes)
		}
	})
}
