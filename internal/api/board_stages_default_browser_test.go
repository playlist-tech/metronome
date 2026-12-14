package api_test

import (
	"encoding/json"
	"testing"
)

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
	page.waitFor(`document.querySelector('[data-stage="backlog"][data-collapsed]') && ` + boardStagesSaved("lean", `{"collapsed":["backlog"]}`) + ` && ` + boardStagesNoDisplayInURL)
	page.click(`[data-key="view:flow"]`)
	page.waitFor(`new URLSearchParams(location.search).get('view') === 'flow'`)
	page.click(`[data-key="view:board"]`)
	page.waitFor(`document.querySelector('[data-stage="backlog"][data-collapsed]') && ` + boardStagesSaved("lean", `{"collapsed":["backlog"]}`) + ` && ` + boardStagesNoDisplayInURL)
}

func TestBoardPageStagesDefaultDisplayKeptPerWorkstream(t *testing.T) {
	const lean = `document.querySelector('[data-stage="backlog"][data-collapsed]') &&
		document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'true' &&
		document.querySelector('[data-key="monitors-toggle"]')?.getAttribute('aria-expanded') === 'true'`
	const plain = `document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false' &&
		document.querySelector('[data-key="monitors-toggle"]')?.getAttribute('aria-expanded') === 'false'`
	saved := boardStagesSaved("lean", `{"collapsed":["backlog"],"density":"compact","monitors":"open"}`)
	page := boardStagePresetsPage(t)
	page.open("/?workstream=lean")
	page.waitFor(`document.querySelector('[data-stage="backlog"] [data-id="I2"]') && ` + plain)
	page.click(`[data-key="collapse-backlog"]`)
	page.click(`[data-key="density-toggle"]`)
	page.click(`[data-key="monitors-toggle"]`)
	page.waitFor(lean + ` && ` + saved + ` && location.search === '?workstream=lean'`)
	var copied string
	if err := json.Unmarshal(page.eval(`location.pathname + location.search`), &copied); err != nil {
		t.Fatal(err)
	}
	page.open("/?workstream=full")
	page.waitFor(`document.querySelector('[data-stage="execute"] [data-card="I1"]') && ` + plain + ` && ` + boardStagesSaved("full", `{}`))
	page.click(`[data-key="density-toggle"]`)
	page.waitFor(boardStagesSaved("full", `{"density":"compact"}`) + ` && ` + saved)
	page.open("/?workstream=lean")
	page.waitFor(lean)
	page.open("/?workstream=lean")
	page.waitFor(lean + ` && ` + saved)
	page.open("/?workstream=full")
	page.waitFor(`document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'true' &&
		document.querySelector('[data-key="monitors-toggle"]')?.getAttribute('aria-expanded') === 'false'`)
	page.check(`(localStorage.clear(), true)`)
	page.open(copied)
	page.waitFor(`document.querySelector('[data-stage="backlog"]:not([data-collapsed]) [data-id="I2"]') && ` + plain)
}
