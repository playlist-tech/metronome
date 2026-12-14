package api_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardPageClassicBoardShowsRefiningItems(t *testing.T) {
	boardBrowserPath(t)
	snapshot := api.Board{
		LeaseSeconds: 3600,
		Items: []flow.Item{
			{ID: "I1", Workstream: "team", Status: flow.ItemRefining, Ref: "EX-1", Title: "Claimed for refining", Owner: "pat", HoldsRefine: true, RefineRunID: "R1"},
			{ID: "I2", Workstream: "team", Status: flow.ItemRefining, Ref: "EX-2", Title: "Refined item", Owner: "pat", Refined: true},
			{ID: "I3", Workstream: "team", Status: flow.ItemRefining, Ref: "EX-3", Title: "Decision for a person", Owner: "pat", HoldsRefine: true,
				Refinement: &flow.Refinement{RefineDecision: flow.RefineDecision{Outcome: flow.RefineNoGo, Reason: "duplicate"}, DecidedBy: "refiner", DecidedAt: time.Now()}},
			{ID: "I4", Workstream: "lean", Status: flow.ItemReady, Ref: "EX-4", Title: "Lean work", Owner: "pat"},
		},
		RefineRuns: []flow.Run{{ID: "R1", Stage: flow.StageRefine, ItemID: "I1", RunnerID: "refiner", LeaseUntil: time.Now().Add(2 * time.Minute)}},
		Workstreams: []flow.WorkstreamView{
			{Name: "team", Stages: []string{"refine", "plan", "execute", "review", "release"},
				Limits: flow.StageLimits{Ready: 5, Refine: 3, Plan: 1, Execute: 2, Review: 2, Release: 1}, Usage: flow.StageUsage{Refine: 2}},
			{Name: "lean", Stages: flow.DefaultStages, Limits: flow.StageLimits{Ready: 5, Plan: 1, Execute: 2, Review: 2, Release: 1}, Usage: flow.StageUsage{Ready: 1}},
		},
	}
	page := openBoardBrowser(t, boardSnapshotServer(t, nil, snapshot))
	page.open("/?workstream=team")
	page.waitFor(`document.querySelector('#columns [data-stage="refine"] [data-id="I1"]')`)
	page.check(`[...document.querySelectorAll('#columns [data-stage]')].map(node => node.dataset.stage).join() === 'ready,refine,plan,execute,review,release'`)
	page.check(`(() => {
		const column = document.querySelector('#columns [data-stage="refine"]');
		const card = id => column.querySelector('[data-id="' + id + '"]');
		return column.getAttribute('aria-label') === 'Refine: 2 of 3 used' &&
			column.querySelector('[data-capacity="refine"]').textContent === '2/3' &&
			card('I1').textContent.includes('claimed by refiner · R1') &&
			card('I1').querySelector('.lease-countdown').textContent.startsWith('refining · ') &&
			card('I2').querySelector('[data-refined]').textContent === 'Refined · waits for a Plan slot' &&
			card('I3').querySelector('[data-refine-pending]').textContent === 'Refine decision no go waits for a person' &&
			!document.querySelector('#columns [data-stage="ready"] [data-id^="I"]');
	})()`)
	page.open("/?workstream=lean")
	page.waitFor(`document.querySelector('#columns [data-stage="ready"] [data-id="I4"]')`)
	page.check(`[...document.querySelectorAll('#columns [data-stage]')].map(node => node.dataset.stage).join() === 'ready,plan,execute,review,release'`)
	page.open("/")
	page.click(`[data-key="attention:toggle"]`)
	page.waitFor(`document.querySelector('#attention-list')?.textContent.includes('R1 · lease expiring soon')`)
}
