package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func TestBoardPageFlowHealthInMonitorsAndLoopHealth(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	boardRequireResult(t)(eng.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat"}}))
	health := supervise.NewHealth(nil, nil)
	supervise.Run(t.Context(), []supervise.Loop{{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Hour, Round: func(ctx context.Context) error {
		reporter := supervise.ReporterFrom(ctx)
		reporter.FlowHealthChecks([]supervise.FlowHealthCheck{
			{Name: flow.FlowCheckStoppedLoops, Enabled: true, Findings: []supervise.FlowHealthFinding{{Key: "manager default", Summary: "stopped after 3 failures: boom", Tier: 2}}},
			{Name: flow.FlowCheckStageAge, Enabled: true, OpenItem: true, Findings: []supervise.FlowHealthFinding{}},
			{Name: flow.FlowCheckDropStreak, Findings: []supervise.FlowHealthFinding{}},
		})
		reporter.NotifyTargets([]flow.NotifyTarget{{Notifier: "chat", Destination: "#flow", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}})
		reporter.Summarize("2 of 3 checks on, 1 findings")
		return nil
	}}}, supervise.Options{Health: health, Wait: func(context.Context, time.Duration) error { return context.Canceled }})
	svc := api.NewService()
	svc.Health(health)
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")

	page.waitFor(`document.querySelector('[data-key="monitors-toggle"]')?.textContent.trim() === 'Monitors 1 · 1 need attention'`)
	page.check(`!document.querySelector('[data-stage="backlog"] [data-monitor-badge]')`)
	page.click(`[data-key="monitors-toggle"]`)
	page.waitFor(`document.querySelector('[role="dialog"] [data-monitors-dialog="list"]')`)
	page.check(`(() => {
		const monitors = [...document.querySelectorAll('[role="dialog"] [data-monitor]')];
		const text = monitors[0]?.textContent ?? '';
		const checks = [...monitors[0].querySelectorAll('[data-monitor-checks] li')].map(node => node.textContent);
		return monitors.length === 1 && text.startsWith('Flow health') && monitors[0].querySelector('.MuiChip-label').textContent === 'alerting' &&
			text.includes('1 finding now') && text.includes('Notifies: chat → #flow on a new cluster') &&
			checks.join('|') === 'stopped_loops: notifies only, 1 finding: stopped after 3 failures: boom (tier 2)|stage_age: opens Backlog items, 0 findings|drop_streak: off';
	})()`)
	page.click(`[data-key="monitors-close"]`)
	page.waitFor(`!document.querySelector('[role="dialog"]')`)

	page.click(`[data-key="health:toggle"]`)
	page.waitFor(`document.querySelector('.loop-health [data-flow-health-checks]')`)
	page.check(`(() => {
		const health = document.querySelector('.loop-health');
		const checks = [...health.querySelectorAll('[data-flow-check]')];
		return health.textContent.includes('flow health ran') && health.textContent.includes('2 of 3 checks on, 1 findings') &&
			checks.map(node => node.dataset.flowCheck).join() === 'stopped_loops,stage_age,drop_streak' &&
			checks[0].hasAttribute('data-flow-check-enabled') && !checks[2].hasAttribute('data-flow-check-enabled') &&
			checks[0].textContent === 'stopped_loops: notifies only, 1 finding: stopped after 3 failures: boom (tier 2)';
	})()`)
}
