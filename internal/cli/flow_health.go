package cli

import (
	"context"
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

var stoppedLoopKinds = []string{"intake", "manager", "notify", "dispatch", "publish"}

type flowHealthDeps struct {
	eng      *flow.Engine
	health   *supervise.Health
	registry *instance.LoopRegistry
	boardURL string
}

type flowHealthInput struct {
	workstream string
	loops      []supervise.LoopStatus
	eng        *flow.Engine
	now        time.Time
	boardURL   string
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
}

func dropStreakFires(input flowHealthInput) []flow.FlowFinding {
	var findings []flow.FlowFinding
	input.eng.View(func(s *flow.State) { findings = s.DropStreakFindings(input.workstream) })
	return findings
}

func flowHealthRound(workstream string, deps *flowHealthDeps, checks []flowHealthCheck) func(context.Context, *app) error {
	open := map[string]bool{}
	cleared := map[string]bool{}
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
			reporter.FlowHealthChecks(nil)
			reporter.NotifyTargets(nil)
			reporter.Summarize("workstream is not active; no checks ran")
			return nil
		}
		input := flowHealthInput{workstream: workstream, loops: deps.health.Snapshot().Loops, eng: deps.eng, now: local.now(), boardURL: deps.boardURL}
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
		for _, check := range checks {
			if !check.clears {
				continue
			}
			holding := false
			deps.eng.View(func(s *flow.State) { holding = s.HoldsFlowFindings(workstream, check.name) })
			if len(clearing[check.name]) == 0 && !holding {
				continue
			}
			res, err := deps.eng.RecordHeldFlowFindings(ctx, workstream, check.name, clearing[check.name])
			if err != nil {
				return err
			}
			var unsent []string
			for _, notice := range local.notifyHeld(ctx, deps.registry, deps.boardURL, res) {
				if notice.ItemID == "" {
					unsent = append(unsent, notice.Key)
				}
			}
			if len(unsent) > 0 {
				if _, err := deps.eng.ReleaseHeldFlowFindings(ctx, workstream, check.name, unsent); err != nil {
					return err
				}
			}
		}
		var batch []flow.FlowFinding
		var held int
		deps.eng.View(func(s *flow.State) {
			batch, held = capFlowFindings(findings, func(f flow.FlowFinding) bool { return s.FlowFindingDelivered(workstream, f) })
		})
		if len(batch) > 0 {
			res, err := deps.eng.RecordFlowFindings(ctx, workstream, batch)
			if err != nil {
				return err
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
		if held > 0 {
			summary += fmt.Sprintf(", %d held back by the %d-per-round cap", held, flow.MaxFlowFindingsPerBatch)
		}
		reporter.Summarize(summary)
		return nil
	}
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
