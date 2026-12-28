package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/supervise"
)

const (
	flowHealthEvery = "1m"

	stoppedLoopsTier         = 2
	flowFindingSummaryBudget = 200
)

var stoppedLoopKinds = []string{"intake", "manager", "notify", "dispatch", "publish", "advise", "route"}

type flowHealthDeps struct {
	eng         *flow.Engine
	health      *supervise.Health
	registry    *instance.LoopRegistry
	boardURL    string
	dispatchers map[string][]flow.DispatcherSpec
}

type flowHealthInput struct {
	workstream  string
	loops       []supervise.LoopStatus
	eng         *flow.Engine
	now         time.Time
	boardURL    string
	dispatchers []flow.DispatcherSpec
}

type flowHealthCheck struct {
	name   string
	fire   func(flowHealthInput) []flow.FlowFinding
	clears bool
}

func neverFires(flowHealthInput) []flow.FlowFinding { return nil }

func stageAgeFindings(input flowHealthInput) []flow.FlowFinding {
	var findings []flow.FlowFinding
	input.eng.View(func(s *flow.State) { findings = s.StageAgeFindings(input.workstream, input.now) })
	return findings
}

func stoppedLoops(input flowHealthInput) []flow.FlowFinding {
	var findings []flow.FlowFinding
	for _, loop := range input.loops {
		if loop.Workstream != input.workstream || !slices.Contains(stoppedLoopKinds, loop.Kind) || (loop.State != "stopped" && loop.State != "failing") {
			continue
		}
		finding := flow.FlowFinding{Key: loop.Name, Summary: stoppedLoopSummary(loop), Tier: stoppedLoopsTier}
		if board := strings.TrimRight(input.boardURL, "/"); board != "" {
			finding.Evidence = []string{board + "/?workstream=" + url.QueryEscape(input.workstream)}
		}
		findings = append(findings, finding)
	}
	return findings
}

func stoppedLoopSummary(loop supervise.LoopStatus) string {
	reason := loop.State
	if loop.State == "stopped" && loop.Failures > 0 {
		reason = fmt.Sprintf("stopped after %d failures", loop.Failures)
	}
	summary := reason + ": " + oneLine(loop.LastError)
	if loop.LastError == "" {
		summary = reason
	}
	if len(summary) > flowFindingSummaryBudget {
		summary = strings.ToValidUTF8(summary[:flowFindingSummaryBudget-len("…")], "") + "…"
	}
	return summary
}

var flowHealthChecks = []flowHealthCheck{
	{name: flow.FlowCheckStoppedLoops, fire: stoppedLoops},
	{name: flow.FlowCheckStageAge, fire: stageAgeFindings, clears: true},
	{name: flow.FlowCheckDropStreak, fire: dropStreakFires},
	{name: flow.FlowCheckNoRunner, fire: noRunnerFires, clears: true},
	{name: flow.FlowCheckSubmittedNoPR, fire: submittedNoPRFires, clears: true},
}

func dropStreakFires(input flowHealthInput) []flow.FlowFinding {
	var findings []flow.FlowFinding
	input.eng.View(func(s *flow.State) { findings = s.DropStreakFindings(input.workstream) })
	return findings
}

func noRunnerFires(input flowHealthInput) []flow.FlowFinding {
	var findings []flow.FlowFinding
	input.eng.View(func(s *flow.State) { findings = s.NoRunnerFindings(input.workstream, input.now, input.dispatchers) })
	return findings
}

func submittedNoPRFires(input flowHealthInput) []flow.FlowFinding {
	var findings []flow.FlowFinding
	input.eng.View(func(s *flow.State) { findings = s.SubmittedNoPRFindings(input.workstream, input.now) })
	return findings
}

func flowHealthRound(workstream string, deps *flowHealthDeps, checks []flowHealthCheck) func(context.Context, *app) error {
	open := map[string]bool{}
	cleared := map[string]bool{}
	retries := noticeRetries{}
	return func(ctx context.Context, local *app) error {
		reporter := supervise.ReporterFrom(ctx)
		var settings flow.FlowHealthSettings
		var targets []flow.NotifyTarget
		active := false
		deps.eng.View(func(s *flow.State) {
			if ws := s.Workstreams[workstream]; ws != nil && !ws.Archived {
				active, settings = true, ws.FlowHealthSettings()
				for _, target := range ws.Notify {
					if deps.registry != nil && deps.registry.ValidateNotifier(target.Notifier, target.Destination) == nil {
						targets = append(targets, target)
					}
				}
			}
		})
		if !active {
			clear(retries)
			reporter.SetGaps(nil)
			reporter.FlowHealthChecks(nil)
			reporter.NotifyTargets(nil)
			reporter.Summarize("workstream is not active; no checks ran")
			return nil
		}
		input := flowHealthInput{workstream: workstream, loops: deps.health.Snapshot().Loops, eng: deps.eng, now: local.now(), boardURL: deps.boardURL, dispatchers: deps.dispatchers[workstream]}
		var findings []flow.FlowFinding
		clearing := map[string][]flow.FlowFinding{}
		firing := map[string]bool{}
		statuses := make([]supervise.FlowHealthCheck, 0, len(checks))
		enabled, total := 0, 0
		for _, check := range checks {
			setting, _ := settings.Check(check.name)
			status := supervise.FlowHealthCheck{Name: check.name, Enabled: setting.Enabled, OpenItem: setting.OpenItem, Findings: []supervise.FlowHealthFinding{}}
			if check.clears {
				clearing[check.name] = nil
			}
			if setting.Enabled {
				enabled++
				for _, finding := range check.fire(input) {
					finding.Check = check.name
					total++
					if check.clears {
						clearing[check.name] = append(clearing[check.name], finding)
					} else {
						id := check.name + "." + strings.TrimSpace(finding.Key)
						finding.Renotify = cleared[id]
						firing[id] = true
						findings = append(findings, finding)
					}
					status.Findings = append(status.Findings, supervise.FlowHealthFinding{Key: finding.Key, Summary: finding.Summary, Tier: finding.Tier})
				}
			}
			statuses = append(statuses, status)
		}
		reporter.FlowHealthChecks(statuses)
		reporter.NotifyTargets(targets)
		var heldErrs []error
		var heldBack int
		for _, check := range checks {
			if !check.clears {
				continue
			}
			firing := clearing[check.name]
			due := retries.due(check.name, firing, input.now)
			holding := false
			deps.eng.View(func(s *flow.State) { holding = s.HoldsFlowFindings(workstream, check.name) })
			setting, _ := settings.Check(check.name)
			// An item still to open is not held, and opening it does not wait for its notice's back-off.
			if len(due) == 0 && !holding && !(setting.OpenItem && len(firing) > 0) {
				continue
			}
			n, err := local.notifyHeldCheck(ctx, deps, workstream, check.name, firing, due, retries, input.now)
			heldBack += n
			if err != nil {
				heldErrs = append(heldErrs, fmt.Errorf("flow-health check %s: %w", check.name, err))
			}
		}
		reporter.SetGaps(retries.gaps())
		var batch []flow.FlowFinding
		var held int
		deps.eng.View(func(s *flow.State) {
			batch, held = capFlowFindings(findings, func(f flow.FlowFinding) bool { return s.FlowFindingDelivered(workstream, f) })
		})
		if len(batch) > 0 {
			res, err := deps.eng.RecordFlowFindings(ctx, workstream, batch)
			if err != nil {
				return errors.Join(append(heldErrs, err)...)
			}
			for _, finding := range batch {
				delete(cleared, finding.Check+"."+strings.TrimSpace(finding.Key))
			}
			local.notifyFlowHealth(ctx, deps.eng, deps.registry, deps.boardURL, res)
		}
		for id := range open {
			if !firing[id] {
				cleared[id] = true
			}
		}
		open = firing
		summary := fmt.Sprintf("%d of %d checks on, %d findings", enabled, len(checks), total)
		if held += heldBack; held > 0 {
			summary += fmt.Sprintf(", %d held back by the %d-per-round cap", held, flow.MaxFlowFindingsPerBatch)
		}
		if waiting := len(retries); waiting > 0 {
			summary += fmt.Sprintf(", %d undelivered notices waiting to retry", waiting)
		}
		reporter.Summarize(summary)
		return errors.Join(heldErrs...)
	}
}

// notifyHeldCheck records a held check's due findings, sends their notices and holds those a notifier delivered. It
// returns how many findings the per-round cap held back.
func (a *app) notifyHeldCheck(ctx context.Context, deps *flowHealthDeps, workstream, check string, firing, due []flow.FlowFinding, retries noticeRetries, now time.Time) (int, error) {
	byKey := map[string]flow.FlowFinding{}
	for _, finding := range due {
		byKey[check+"."+strings.TrimSpace(finding.Key)] = finding
	}
	var waiting []string
	for _, finding := range firing {
		if key := check + "." + strings.TrimSpace(finding.Key); byKey[key].Check == "" {
			waiting = append(waiting, key)
		}
	}
	res, recordErr := deps.eng.RecordHeldFlowFindings(ctx, workstream, check, firing, waiting)
	var skipped *flow.SkippedFlowFindings
	if recordErr != nil && !errors.As(recordErr, &skipped) {
		return 0, recordErr
	}
	delivered, undelivered := a.notifyHeld(ctx, deps.registry, deps.boardURL, res)
	for _, key := range res.FlowFindingsUnworked {
		delete(byKey, key)
	}
	hold := retries.settle(check, byKey, delivered, undelivered, now)
	if len(hold) > 0 {
		if _, err := deps.eng.HoldDeliveredFlowFindings(ctx, workstream, check, hold); err != nil {
			return res.FlowFindingsHeldBack, errors.Join(recordErr, err)
		}
	}
	return res.FlowFindingsHeldBack, recordErr
}

const (
	flowHealthRetryFirst = 2 * time.Minute
	flowHealthRetryMax   = time.Hour
	flowHealthRetryGap   = "flow_health_notice"
)

type noticeRetry struct {
	check  string
	since  time.Time
	wait   time.Duration
	at     time.Time
	first  time.Time
	reason string
}

// noticeRetries tracks, in memory, the findings whose notice no notifier delivered. A restart forgets them, so the
// next round after one notifies about each again.
type noticeRetries map[string]noticeRetry

// due drops retries for findings that stopped firing or started a new episode, and returns the findings whose
// back-off has ended.
func (r noticeRetries) due(check string, findings []flow.FlowFinding, now time.Time) []flow.FlowFinding {
	firing := map[string]flow.FlowFinding{}
	for _, finding := range findings {
		firing[check+"."+strings.TrimSpace(finding.Key)] = finding
	}
	for key, retry := range r {
		if finding, ok := firing[key]; retry.check == check && (!ok || !finding.Since.Equal(retry.since)) {
			delete(r, key)
		}
	}
	var due []flow.FlowFinding
	for _, finding := range findings {
		if retry, waiting := r[check+"."+strings.TrimSpace(finding.Key)]; !waiting || !now.Before(retry.at) {
			due = append(due, finding)
		}
	}
	return due
}

// settle ends the back-off of each due finding whose notice a notifier delivered, and returns those findings to hold.
// It extends the back-off of each whose notice no notifier delivered, and drops it for each that sent no notice at
// all, because it has no target, is muted or is rate limited, so loop health shows no outage for it. due holds only
// the findings the engine worked on, so one the cap held back or a recording error skipped keeps its back-off.
func (r noticeRetries) settle(check string, due map[string]flow.FlowFinding, delivered []flow.WatchNotice, undelivered []undeliveredNotice, now time.Time) []flow.FlowFinding {
	noticed := map[string]bool{}
	var hold []flow.FlowFinding
	for _, notice := range delivered {
		if finding, ok := due[notice.Key]; ok {
			noticed[notice.Key] = true
			delete(r, notice.Key)
			hold = append(hold, finding)
		}
	}
	for _, failed := range undelivered {
		if finding, ok := due[failed.notice.Key]; ok {
			noticed[failed.notice.Key] = true
			r.failed(check, failed.notice.Key, finding.Since, failed.reason, now)
		}
	}
	for key := range due {
		if !noticed[key] {
			delete(r, key)
		}
	}
	return hold
}

func (r noticeRetries) failed(check, key string, since time.Time, reason string, now time.Time) {
	retry, seen := r[key]
	if !seen {
		retry = noticeRetry{check: check, since: since, first: now}
	}
	retry.wait = min(max(2*retry.wait, flowHealthRetryFirst), flowHealthRetryMax)
	retry.at, retry.reason = now.Add(retry.wait), reason
	r[key] = retry
}

func (r noticeRetries) gaps() []supervise.LoopGap {
	gaps := make([]supervise.LoopGap, 0, len(r))
	for key, retry := range r {
		gaps = append(gaps, supervise.LoopGap{
			Kind: flowHealthRetryGap, Target: key, RecordedAt: retry.first,
			Reason: fmt.Sprintf("no notifier delivered the notice since %s (%s); next try at %s",
				retry.first.UTC().Format(time.RFC3339), retry.reason, retry.at.UTC().Format(time.RFC3339)),
		})
	}
	return gaps
}

// capFlowFindings fits one round's findings into a single RecordFlowFindings batch. Drop-streak findings go last and
// are the ones cut, so a large streak count can never push another check's findings, such as stopped loops, out.
// Streaks a notifier has already delivered are cut before undelivered ones, so they cannot keep later streaks from
// ever notifying.
func capFlowFindings(findings []flow.FlowFinding, delivered func(flow.FlowFinding) bool) (batch []flow.FlowFinding, held int) {
	if len(findings) <= flow.MaxFlowFindingsPerBatch {
		return findings, 0
	}
	var pending, notified []flow.FlowFinding
	for _, finding := range findings {
		switch {
		case finding.Check != flow.FlowCheckDropStreak:
			batch = append(batch, finding)
		case delivered(finding):
			notified = append(notified, finding)
		default:
			pending = append(pending, finding)
		}
	}
	batch = slices.Concat(batch, pending, notified)
	return batch[:flow.MaxFlowFindingsPerBatch], len(batch) - flow.MaxFlowFindingsPerBatch
}

func fileDispatcherSpecs(cfg instance.Config) map[string][]flow.DispatcherSpec {
	out := map[string][]flow.DispatcherSpec{}
	for _, ws := range cfg.Workstreams {
		for _, d := range ws.Dispatch {
			out[ws.Name] = append(out[ws.Name], flow.DispatcherSpec{
				SourceSpec:         flow.SourceSpec{Name: d.Name},
				DispatcherSettings: flow.DispatcherSettings{Runner: d.Runner, Stage: d.Stage, Assigned: d.Assigned, Concurrency: d.Concurrency},
			})
		}
	}
	return out
}
