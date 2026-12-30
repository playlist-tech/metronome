package github

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

type optionalRerunPlan struct {
	checks  []flow.CheckReport
	runs    []int64
	covered []string
	other   []string
	wait    string
}

// planOptionalRerun decides the one re-run of a head's failing optional checks under merge.on_optional_red: rerun.
// A run that also holds a failing required check is left to the required path, and an optional check whose run
// started after this head's required re-run was requested is counted as re-run by it, so no run is requested twice
// at a head.
func planOptionalRerun(sl flow.Slice, snap *Snapshot) (optionalRerunPlan, bool) {
	var plan optionalRerunPlan
	if snap == nil || snap.State != PROpen || snap.Draft || !snap.ChecksRead || !snap.AnyRequired || len(snap.OptionalFailing.Checks) == 0 {
		return plan, false
	}
	if !sl.MatchesPR(snap.Repo, snap.Number) || sl.PR.HeadSHA != snap.HeadSHA || sl.OptionalRerun.AtHead(snap.HeadSHA) {
		return plan, false
	}
	if sl.Status != flow.SlicePROpen && sl.Status != flow.SliceInReview && sl.Status != flow.SliceApproved {
		return plan, false
	}
	required := sl.ChecksRerun
	if required != nil && required.HeadSHA != snap.HeadSHA {
		required = nil
	}
	if snap.HeadChecks == ChecksFailure && required == nil {
		plan.wait = "waiting for the required checks' re-run or rework decision"
		return plan, true
	}
	var shared []int64
	if snap.HeadChecks == ChecksFailure {
		shared = snap.RerunScope.Runs
	}
	for _, check := range snap.OptionalFailing.Checks {
		switch {
		case check.Run == 0 || !check.Report.Actions || check.Report.Rerun != flow.RerunCapable:
			plan.other = append(plan.other, check.Report.Name)
		case slices.Contains(shared, check.Run) || (required != nil && check.Report.StartedAt.After(required.At)):
			plan.covered = append(plan.covered, check.Report.Name)
		default:
			plan.checks = append(plan.checks, check.Report)
			plan.runs = append(plan.runs, check.Run)
		}
	}
	slices.Sort(plan.runs)
	plan.runs = slices.Compact(plan.runs)
	if slices.ContainsFunc(plan.runs, func(run int64) bool { return slices.Contains(snap.OptionalFailing.BusyRuns, run) }) {
		plan.wait = "waiting for the optional checks' runs to finish"
	}
	return plan, true
}

func (plan optionalRerunPlan) names() []string {
	names := make([]string, 0, len(plan.checks))
	for _, check := range plan.checks {
		names = append(names, check.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// optionalRerun records the head's one optional re-run and then asks the check provider to re-run those checks.
// Optional checks never gate anything, so neither the request nor its result changes the head's check state.
func (p Poller) optionalRerun(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	plan, ok := planOptionalRerun(sl, snap)
	if !ok || plan.wait != "" {
		return
	}
	if len(plan.other) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: optional checks on %s not re-run: not GitHub Actions runs: %s", sl.ID, short(snap.HeadSHA), mergeDetail(strings.Join(plan.other, ", "))))
	}
	if len(plan.checks) == 0 {
		return
	}
	req := api.GitHubRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, HeadSHA: snap.HeadSHA, FailedAt: snap.OptionalFailing.FailedAt, OptionalChecks: plan.names(), Runs: plan.runs}
	action := Action{Event: "optional-checks-rerun", RequestID: fmt.Sprintf("github:%s:%s#%d:optional-rerun:%s", sl.ID, snap.Repo, snap.Number, snap.HeadSHA), Request: req}
	var out flow.Result
	if !p.postMergeAction(ctx, action, &out, res) {
		return
	}
	res.Recorded = append(res.Recorded, action)
	err := p.requestRerun(ctx, RerunRequest{Repo: snap.Repo, HeadSHA: snap.HeadSHA, Checks: plan.checks, Scope: RerunScope{Scoped: true, Runs: plan.runs}})
	if err != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: optional checks re-run request failed on %s: %s; not retried at this head", sl.ID, short(snap.HeadSHA), mergeDetail(err.Error())))
	}
}

// optionalRerunOutcome names the result of a head's optional re-run: the checks it re-ran and what they show now.
func optionalRerunOutcome(sl flow.Slice, snap *Snapshot) ([]string, string) {
	record := sl.OptionalRerun
	if snap == nil || !record.AtHead(snap.HeadSHA) || !snap.ChecksRead || !snap.AnyRequired {
		return nil, ""
	}
	again, waiting := false, false
	for _, check := range snap.OptionalFailing.Checks {
		if !slices.Contains(record.Checks, check.Report.Name) {
			continue
		}
		if check.Report.StartedAt.After(record.FailedAt) {
			again = true
		} else {
			waiting = true
		}
	}
	waiting = waiting || slices.ContainsFunc(snap.NonRequiredPending, func(name string) bool { return slices.Contains(record.Checks, name) })
	switch {
	case again:
		return record.Checks, "failed again after the re-run"
	case waiting:
		return record.Checks, "re-run requested; waiting for the result"
	}
	return record.Checks, "green after the re-run"
}

func optionalFailingNote(sl flow.Slice, snap *Snapshot, settings flow.MergeSettings) string {
	failing := mergeDetail(strings.Join(snap.NonRequiredFailing, ", "))
	switch {
	case settings.EnforcesOptional():
		return fmt.Sprintf("%s: optional checks failing on %s, gating like required checks (merge.on_optional_red: enforce): %s", sl.ID, short(snap.HeadSHA), failing)
	case settings.RerunsOptional():
		outcome := "not re-run yet"
		if plan, ok := planOptionalRerun(sl, snap); ok && plan.wait != "" {
			outcome = plan.wait
		}
		if _, result := optionalRerunOutcome(sl, snap); result != "" {
			outcome = result
		}
		return fmt.Sprintf("%s: non-required checks failing on %s (no rework; re-run once per head: %s): %s", sl.ID, short(snap.HeadSHA), outcome, failing)
	}
	return fmt.Sprintf("%s: non-required checks failing on %s (no rework, no re-run): %s", sl.ID, short(snap.HeadSHA), failing)
}

// optionalRerunNote names an optional re-run that went green, which the failing-checks note no longer reports.
func optionalRerunNote(sl flow.Slice, snap *Snapshot, settings flow.MergeSettings) string {
	if !settings.RerunsOptional() || len(snap.NonRequiredFailing) > 0 {
		return ""
	}
	checks, outcome := optionalRerunOutcome(sl, snap)
	if outcome == "" {
		return ""
	}
	return fmt.Sprintf("%s: optional checks re-run on %s: %s: %s", sl.ID, short(snap.HeadSHA), outcome, mergeDetail(strings.Join(checks, ", ")))
}

func optionalRerunStatus(sl flow.Slice, snap *Snapshot, settings flow.MergeSettings) (statusLine, bool) {
	if !settings.RerunsOptional() {
		return statusLine{}, false
	}
	checks, outcome := optionalRerunOutcome(sl, snap)
	if outcome == "" {
		return statusLine{}, false
	}
	names := make([]string, 0, len(checks))
	for _, name := range checks {
		names = append(names, "`"+statusText(name)+"`")
	}
	label := "optional checks " + strings.Join(names, ", ")
	why := "re-run once at `" + short(snap.HeadSHA) + "`: " + outcome + "; optional checks never hold review, block merge or start rework"
	return statusLine{label: label, why: why, at: sl.OptionalRerun.At, id: "optional-rerun:" + snap.HeadSHA}, true
}
