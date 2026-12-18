package api_test

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardPageReadinessCardsAndHeaderCount(t *testing.T) {
	boardBrowserPath(t)
	eng, storage, clock := stuckBoardEngine(t)
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")

	card := func(kind, id string) string {
		return fmt.Sprintf(`document.querySelector('[data-card][data-kind="%s"][data-id="%s"]')`, kind, id)
	}
	line := func(kind, id, status, want string) string {
		return fmt.Sprintf(`(() => {
			const lines = %s?.querySelectorAll('.readiness');
			return lines?.length === 1 && lines[0].dataset.readinessStatus === %q && lines[0].innerText === %q;
		})()`, card(kind, id), status, want)
	}
	header := func(want string) string {
		return `document.querySelector('[data-readiness-count="default"] [data-readiness-text]')?.innerText === ` + strconv.Quote(want)
	}

	page.waitFor(line("slice", "I3.1", "problem",
		"No next actor: no runner · can act: any operator · recovery: metronome dispatcher add default NAME --command REGISTERED_COMMAND --runner RUNNER"))
	page.check(line("slice", "I2.1", "problem",
		"No next actor: submitted with no PR · can act: item owner pat, any operator · recovery: open a pull request from branch metronome/I2.1 in acme/app; metronome github poll records it on slice I2.1"))
	page.check(line("item", "I1", "problem",
		"No next actor: no release path · can act: any operator · recovery: metronome dispatcher add default NAME --stage release --command REGISTERED_COMMAND --runner RUNNER"))
	page.check(header("3 cards with no next actor"))
	page.check(`document.querySelectorAll('[data-card] .readiness').length === 3`)

	page.click(`[data-readiness-count="default"]`)
	page.waitFor(`document.querySelectorAll('[data-dialog="readiness"] [data-readiness-case]').length === 3`)
	page.check(`document.querySelector('[data-dialog="readiness"] [data-readiness-report-count]').innerText === '3 cards with no next actor' &&
		document.querySelector('[data-dialog="readiness"] [data-readiness-case="I2.1"]').innerText.includes('open a pull request from branch metronome/I2.1 in acme/app')`)
	page.click(`[data-key="readiness-done"]`)
	page.waitFor(`!document.querySelector('[data-dialog="readiness"]')`)

	revisit := clock.now.Add(48 * time.Hour)
	boardRequireResult(t)(eng.SetIntentionalWait(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I3.1"}, "Waits for the vendor", revisit))
	boardRefresh(page)
	page.waitFor(line("slice", "I3.1", "deferred", "Deferred (no runner) by pat until 2026-12-16: Waits for the vendor"))
	page.check(`!` + card("slice", "I3.1") + `.innerText.includes('No next actor')`)
	page.check(header("2 cards with no next actor · 1 deferred"))
}
