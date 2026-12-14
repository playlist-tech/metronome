package api_test

import "testing"

func TestBoardPageStagesDefaultSyntheticOnlyWithFill(t *testing.T) {
	page := boardStagePresetsPage(t)
	page.open("/?workstream=full")
	page.waitFor(`document.querySelector('[data-stage="execute"] [data-card="I1"]')`)
	page.check(`!document.querySelector('[data-synthetic-label]')`)
	page.open("/?workstream=full&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-stage="done"]')`)
	page.open("/?workstream=full&stages=five&fill=1")
	page.waitFor(`document.querySelector('#columns [data-stage="ready"]')`)
	page.check(`!document.querySelector('[data-synthetic-label]') && !document.querySelector('[data-stage="done"]')`)
}

func TestBoardPageStagesDefaultDoneView(t *testing.T) {
	page := boardStagePresetsPage(t)
	page.open("/?workstream=lean")
	page.waitFor(`document.querySelector('[data-key="view:done"]')`)
	page.check(`!new URL(document.querySelector('[data-key="view:done"]').href).searchParams.has('stages')`)
	page.click(`[data-key="view:done"]`)
	page.waitFor(`document.querySelector('[data-done-view]') && new URLSearchParams(location.search).get('view') === 'done' && !new URLSearchParams(location.search).has('stages')`)
	page.click(`[data-key="done-back"]`)
	page.waitFor(`document.querySelector('[data-stage="backlog"] [data-id="I2"]') && !new URLSearchParams(location.search).has('view')`)
}

func TestBoardPageStagesDefaultKeepsViewStateWithoutParam(t *testing.T) {
	page := boardStagePresetsPage(t)
	page.open("/?workstream=lean")
	page.waitFor(`document.querySelector('[data-key="collapse-backlog"]')`)
	page.click(`[data-key="collapse-backlog"]`)
	page.waitFor(`document.querySelector('[data-stage="backlog"][data-collapsed]') && new URLSearchParams(location.search).get('collapsed') === 'backlog'`)
	page.click(`[data-key="view:flow"]`)
	page.waitFor(`new URLSearchParams(location.search).get('view') === 'flow'`)
	page.click(`[data-key="view:board"]`)
	page.waitFor(`document.querySelector('[data-stage="backlog"][data-collapsed]') && new URLSearchParams(location.search).get('collapsed') === 'backlog'`)
}
