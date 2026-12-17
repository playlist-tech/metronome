package github

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func settleSnap(checks Checks, failing, pending, unrerunnable []string) *Snapshot {
	snap := open("aaa", checks)
	snap.Mergeable, snap.MergeState = "MERGEABLE", "BEHIND"
	snap.FailingChecks, snap.RequiredPending, snap.Unrerunnable = failing, pending, unrerunnable
	return snap
}

func TestMergeStepBranchUpdateWaitsForRunningRequiredChecks(t *testing.T) {
	sl := inReview("aaa")
	settings := flow.MergeSettings{OnBehind: "update", UpdateBehind: "always", OnRedAfterApproval: "rerun_then_rework"}
	for _, test := range []struct {
		name string
		snap *Snapshot
		want string
	}{
		{"required check running", settleSnap(ChecksPending, nil, []string{"build"}, nil), "wait"},
		{"required set terminal", settleSnap(ChecksSuccess, nil, nil, nil), "update"},
		{"unreadable required set", func() *Snapshot { s := settleSnap(ChecksSuccess, nil, nil, nil); s.ChecksRead = false; return s }(), "settle-unread"},
	} {
		t.Run(test.name, func(t *testing.T) {
			step := MergeStep(sl, test.snap, settings, t0, func() string { return "base" })
			if step.Kind != test.want {
				t.Fatal(step)
			}
			if test.want == "wait" && !strings.Contains(step.Detail, "build") {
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
		if step.Kind != "wait" || !strings.Contains(step.Detail, "build") {
			t.Fatal(step)
		}
	})
}

func TestReconcileHoldsReworkWhileRequiredChecksRun(t *testing.T) {
	settings := flow.MergeSettings{OnConflict: "rework", OnBehind: "update", OnRedAfterApproval: "rework"}
	for _, test := range []struct {
		name string
		edit func(*Snapshot)
		want []string
	}{
		{"required check running", func(s *Snapshot) { s.FailingChecks, s.RequiredPending = []string{"unit"}, []string{"build"} }, nil},
		{"every failure is the code's", func(s *Snapshot) {
			s.FailingChecks, s.RequiredPending, s.Unrerunnable = []string{"policy"}, []string{"build"}, []string{"policy"}
		}, []string{"checks", "pr-rework"}},
		{"required set terminal", func(s *Snapshot) { s.FailingChecks = []string{"unit"} }, []string{"checks", "pr-rework"}},
		// Recording the failure is not the push: an unreadable set holds the push in MergeStep, not this record.
		{"unreadable required set", func(s *Snapshot) { s.ChecksRead = false }, []string{"checks", "pr-rework"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			sl := inReview("aaa")
			sl.Status, sl.PR.ApprovedSHA = flow.SliceApproved, "aaa"
			snap := open("aaa", ChecksFailure)
			snap.Mergeable, snap.MergeState = "MERGEABLE", "UNSTABLE"
			test.edit(snap)
			actions, notes := ReconcileWith(sl, snap, settings)
			if got := events(actions); len(got) != len(test.want) || strings.Join(got, ",") != strings.Join(test.want, ",") {
				t.Fatal(actions, notes)
			}
			if test.want == nil && !strings.Contains(strings.Join(notes, "\n"), "rework push held") {
				t.Fatal(notes)
			}
		})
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
