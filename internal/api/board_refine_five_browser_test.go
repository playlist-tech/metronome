package api_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func boardRefineFiveBoard() api.Board {
	now := time.Now()
	return api.Board{
		Workstreams: []flow.WorkstreamView{{Name: "example",
			Stages: []string{"refine", "plan", "execute", "review", "release"},
			Limits: flow.DefaultConfig().Limits.Stages(), Usage: flow.StageUsage{Refine: 2}}},
		LeaseSeconds: 900,
		Items: []flow.Item{
			{ID: "I1", Workstream: "example", Status: flow.ItemRefining, Ref: "EX-1", Title: "Claimed refine item", Owner: "pat", RefineRunID: "R1"},
			{ID: "I2", Workstream: "example", Status: flow.ItemRefining, Ref: "EX-2", Title: "Refined refine item", Refined: true},
			{ID: "I3", Workstream: "example", Status: flow.ItemRefining, Ref: "EX-3", Title: "Awaiting person refine item",
				Refinement: &flow.Refinement{RefineDecision: flow.RefineDecision{Outcome: flow.RefineGo, Owner: "pat"}, DecidedBy: "lee-desktop", Ask: "F1"}},
			{ID: "I4", Workstream: "example", Status: flow.ItemReady, Ref: "EX-4", Title: "Plain ready item", Owner: "pat"},
		},
		Slices:     []flow.Slice{},
		Runs:       []flow.Run{},
		RefineRuns: []flow.Run{{ID: "R1", ItemID: "I1", RunnerID: "pat-laptop", LeaseUntil: now.Add(2 * time.Minute)}},
		Flags:      []flow.Flag{{ID: "F1", Subject: flow.Subject{Kind: flow.SubjectItem, ID: "I3"}, Ask: flow.AskVerify, Owner: "pat", Question: "Agree with the refine decision"}},
	}
}

func TestBoardPageRefiningItemsOnFiveColumnBoard(t *testing.T) {
	boardBrowserPath(t)
	page := openBoardBrowser(t, boardSnapshotServer(t, nil, boardRefineFiveBoard()))
	page.open("/?workstream=example&stages=five")
	page.waitFor(`document.querySelector('#columns [data-stage="ready"] [data-card="I1"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'ready,plan,execute,review,release'`)

	refineStatus := `((id, status) => {
		const card = document.querySelector('#columns [data-stage="ready"] [data-card="' + id + '"]')?.closest('article');
		return !!card && card.querySelector('[data-refine-status]')?.getAttribute('data-refine-status') === status &&
			card.textContent.includes('refining · ' + status);
	})`
	page.check(refineStatus + `('I1', 'claimed')`)
	page.check(refineStatus + `('I2', 'refined, waiting for Plan')`)
	page.check(refineStatus + `('I3', 'waiting for a person')`)
	page.check(`document.querySelector('#columns [data-stage="ready"] [data-card="I4"]')?.closest('article').textContent.includes('ready') &&
		!document.querySelector('#columns [data-stage="ready"] [data-card="I4"]')?.closest('article').querySelector('[data-refine-status]')`)

	page.click(`[data-key="attention:toggle"]`)
	page.waitFor(`document.querySelector('#attention-list')?.textContent.includes('R1 · lease expiring soon')`)
}
