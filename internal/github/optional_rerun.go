package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

type optionalRerunPlan struct {
	checks  []flow.CheckReport
	runs    []int64
	covered []string
	other   []string
	invalid []string
	over    []string
	wait    string
}

// requiredRerun is one of this head's required re-runs (the before- or after-approval re-run or the rework loop
// guard's re-run): the latest check start GitHub reported when it was requested, and the GitHub Actions runs it asked
// GitHub to re-run, which are the runs that held a failing required check then. A required check GitHub reports
// starting after the baseline was re-run by it only in one of those runs: a run holding only passing required checks
// is never re-run, however late they started. Comparing GitHub times with GitHub times, as the required re-run itself
// does, keeps the decision independent of the tracker's clock. A re-run recorded without its runs, as every record
// written before they were kept is, cannot name the runs it reached, so it covers every run whose required check GitHub
// reports starting after its baseline: no run it may have re-run is requested a second time at the head, and a run
// whose required checks all started before the baseline, which it cannot have re-run, still gets its own re-run.
type requiredRerun struct {
	baseline time.Time
	runs     []int64
}

func requiredReruns(sl flow.Slice, head string) []requiredRerun {
	var reruns []requiredRerun
	if attempt := sl.ChecksRerun; attempt != nil && attempt.HeadSHA == head {
		reruns = append(reruns, requiredRerun{baseline: attempt.FailedAt, runs: attempt.Runs})
	}
	if attempt := sl.ReworkGuard; attempt != nil && attempt.HeadSHA == head && attempt.Guard == flow.ReworkGuardRerun {
		reruns = append(reruns, requiredRerun{baseline: attempt.FailedAt, runs: attempt.Runs})
	}
	return reruns
}

// planOptionalRerun decides the one re-run of a head's failing optional checks under merge.on_optional_red: rerun.
// A run that also holds a failing required check is left to the required path, and a run one of this head's required
// re-runs asked GitHub to re-run whose required check GitHub reports starting after that re-run's check-start baseline
// was re-run by it, so no run is requested twice at a head. A run the required re-run never reached gets its own
// re-run, even when its required checks passed after that baseline.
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
	reruns := requiredReruns(sl, snap.HeadSHA)
	if snap.HeadChecks == ChecksFailure && len(reruns) == 0 {
		plan.wait = "waiting for the required checks' re-run or rework decision"
		return plan, true
	}
	var shared []int64
	if snap.HeadChecks == ChecksFailure {
		shared = snap.RerunScope.Runs
	}
	rerunByRequired := func(run int64) bool {
		if slices.Contains(shared, run) {
			return true
		}
		started, ok := snap.OptionalFailing.RequiredStarts[run]
		return ok && slices.ContainsFunc(reruns, func(rerun requiredRerun) bool {
			return (len(rerun.runs) == 0 || slices.Contains(rerun.runs, run)) && started.After(rerun.baseline)
		})
	}
	var names []string
	for _, check := range snap.OptionalFailing.Checks {
		name := check.Report.Name
		switch {
		case check.Run == 0 || !check.Report.Actions || check.Report.Rerun != flow.RerunCapable:
			plan.other = append(plan.other, name)
		case rerunByRequired(check.Run):
			plan.covered = append(plan.covered, name)
		case !flow.ValidOptionalRerunCheck(name):
			plan.invalid = append(plan.invalid, name)
		case (!slices.Contains(names, name) && len(names) == flow.MaxOptionalRerunChecks) ||
			(!slices.Contains(plan.runs, check.Run) && len(plan.runs) == flow.MaxOptionalRerunChecks):
			plan.over = append(plan.over, name)
		default:
			plan.checks = append(plan.checks, check.Report)
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
			if !slices.Contains(plan.runs, check.Run) {
				plan.runs = append(plan.runs, check.Run)
			}
		}
	}
	slices.Sort(plan.runs)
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

// optionalRerun asks the check provider to re-run the head's failing optional checks once, then records that re-run
// in the head's optional re-run record. A request the provider fails leaves no record, so the next poll asks again.
// A request the provider accepted but the tracker did not record is kept, and later polls record it instead of asking
// the provider again. Optional checks never gate anything, so neither the request nor its result changes the head's
// check state.
func (p Poller) optionalRerun(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	if p.recordAcceptedOptionalRerun(ctx, sl, snap, res) {
		return
	}
	plan, ok := planOptionalRerun(sl, snap)
	if !ok || plan.wait != "" {
		return
	}
	if len(plan.other) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: optional checks on %s not re-run: not GitHub Actions runs: %s", sl.ID, short(snap.HeadSHA), mergeDetail(strings.Join(plan.other, ", "))))
	}
	if len(plan.invalid) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: %d optional checks on %s not re-run: name empty, not a single line or over 200 bytes", sl.ID, len(plan.invalid), short(snap.HeadSHA)))
	}
	if len(plan.over) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: optional checks on %s not re-run: over the limit of %d checks and %d runs per re-run: %s", sl.ID, short(snap.HeadSHA), flow.MaxOptionalRerunChecks, flow.MaxOptionalRerunChecks, mergeDetail(strings.Join(plan.over, ", "))))
	}
	if len(plan.checks) == 0 {
		return
	}
	if err := p.requestRerun(ctx, RerunRequest{Repo: snap.Repo, HeadSHA: snap.HeadSHA, Checks: plan.checks, Scope: RerunScope{Scoped: true, Runs: plan.runs}}); err != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: optional checks re-run request failed on %s: %s; will ask again on the next poll", sl.ID, short(snap.HeadSHA), mergeDetail(err.Error())))
		return
	}
	req := api.GitHubRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, HeadSHA: snap.HeadSHA, FailedAt: snap.OptionalFailing.FailedAt, OptionalChecks: plan.names(), Runs: plan.runs}
	action := Action{Event: "optional-checks-rerun", RequestID: fmt.Sprintf("github:%s:%s#%d:optional-rerun:%s", sl.ID, snap.Repo, snap.Number, snap.HeadSHA), Request: req}
	var out flow.Result
	if p.postMergeAction(ctx, action, &out, res) {
		res.Recorded = append(res.Recorded, action)
		return
	}
	if p.ReviewCache != nil {
		p.ReviewCache.optionalReruns.Store(sl.ID, &action)
	}
	res.Notes = append(res.Notes, fmt.Sprintf("%s: optional checks re-run accepted on %s but not recorded; will record it on the next poll without asking again", sl.ID, short(snap.HeadSHA)))
}

// recordAcceptedOptionalRerun records a re-run the provider accepted at the slice's current head that an earlier poll
// did not record, and reports whether one was pending, so the provider is not asked again at that head. A record the
// tracker refuses with a conflict is dropped rather than posted again on every poll.
func (p Poller) recordAcceptedOptionalRerun(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) bool {
	if p.ReviewCache == nil {
		return false
	}
	value, ok := p.ReviewCache.optionalReruns.Load(sl.ID)
	if !ok {
		return false
	}
	action := *value.(*Action)
	head := action.Request.HeadSHA
	if snap == nil || snap.HeadSHA != head || sl.PR == nil || sl.PR.HeadSHA != head || !sl.MatchesPR(action.Request.Repo, action.Request.Number) || sl.OptionalRerun.AtHead(head) {
		p.ReviewCache.optionalReruns.CompareAndDelete(sl.ID, value)
		return false
	}
	var out flow.Result
	recorded, conflict := p.postMergeActionConflict(ctx, "/v1/github/"+action.Event, action, action.Request, &out, res)
	if recorded || out.Duplicate {
		if !out.Duplicate {
			res.Recorded = append(res.Recorded, action)
		}
		p.ReviewCache.optionalReruns.CompareAndDelete(sl.ID, value)
		return true
	}
	if conflict {
		// The tracker refused the record, so posting it again at this head would be refused again.
		p.ReviewCache.optionalReruns.CompareAndDelete(sl.ID, value)
		return true
	}
	res.Notes = append(res.Notes, fmt.Sprintf("%s: optional checks re-run accepted on %s but not recorded; will record it on the next poll without asking again", sl.ID, short(head)))
	return true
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
