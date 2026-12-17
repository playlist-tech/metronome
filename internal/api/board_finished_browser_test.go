package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardPageFinishedFromTheRead(t *testing.T) {
	boardBrowserPath(t)
	f := newFinishedFixture(t)
	f.now = time.Now().Add(-3 * time.Hour)
	ctx := t.Context()
	ready := 50
	f.ok(f.eng.SetWorkstreamLimits(ctx, "operator", "", "default", flow.PartialLimits{Ready: &ready}))
	one := 1
	backlog := []flow.BacklogItem{{Ref: "ACME-1", Title: "Shipped work", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}}}
	for n := 2; n <= 25; n++ {
		title := "Abandoned work"
		if n == 7 {
			title = "Needle work"
		}
		backlog = append(backlog, flow.BacklogItem{Ref: fmt.Sprintf("ACME-%d", n), Title: title, Owner: "pat"})
	}
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", backlog))
	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I1", 1), "rev"))
	f.tick()
	for n := 2; n <= 25; n++ {
		id := fmt.Sprintf("I%d", n)
		f.ok(f.eng.StartPlan(ctx, "pat", "", "", id))
		f.ok(f.eng.DropPlan(ctx, "pat", "", id))
		f.tick()
	}
	page := openBoardBrowser(t, finishedService(f))

	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-stage="done"][data-collapsed]')?.getAttribute('aria-label').startsWith('Done: 25')`)
	page.check(`!document.querySelector('[data-synthetic-label]')`)
	page.click(`[data-stage="done"]`)
	page.waitFor(`document.querySelectorAll('[data-done-card]').length === 20 && document.querySelector('[data-key="done-more-column"]').textContent === 'Show 5 more'`)
	page.check(`document.querySelector('[data-done-card="I25"]').textContent.includes('Dropped by pat')`)
	page.click(`[data-key="done-more-column"]`)
	page.waitFor(`document.querySelectorAll('[data-done-card]').length === 25 && !document.querySelector('[data-key="done-more-column"]') && document.querySelector('[data-key="done-all-footer"]')`)
	page.check(`document.querySelector('[data-done-card="I1"]').textContent.includes('Merged') && !document.querySelector('[data-done-card="I1"]').textContent.includes('Deployed') &&
		document.querySelector('[data-done-card="I1"] [data-basis="merged-only"]')?.textContent === 'Merged only' && !document.querySelector('[data-done-card="I25"] [data-basis]')`)

	page.click(`[data-key="done-all"]`)
	status := `document.querySelector('[data-done-view] [role="status"]')?.textContent`
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 20 && ` + status + ` === 'Showing 20 of 25' && document.querySelector('[data-done-view]').textContent.includes('25 finished in the last 30 days')`)
	page.check(`!document.querySelector('[data-done-row="I1"]')`)
	page.click(`[data-key="done-basis:merged-only"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 1 && document.querySelector('[data-done-row="I1"] [data-basis="merged-only"]') && ` + status + ` === 'Showing 1 of 1'`)
	page.click(`[data-key="done-basis:verified-by-runner"]`)
	page.waitFor(status + ` === 'Showing 0 of 0'`)
	page.click(`[data-key="done-basis:all"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 20 && ` + status + ` === 'Showing 20 of 25'`)
	page.check(`document.querySelector('[data-key="done-more"]').textContent === 'Load 5 more'`)
	page.click(`[data-key="done-more"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 25 && ` + status + ` === 'Showing 25 of 25' && !document.querySelector('[data-key="done-more"]')`)
	page.click(`[data-key="done-filter:merged"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 1 && document.querySelector('[data-done-row="I1"]') && ` + status + ` === 'Showing 1 of 1'`)
	page.click(`[data-key="done-filter:deployed"]`)
	page.waitFor(status + ` === 'Showing 0 of 0'`)
	page.click(`[data-key="done-filter:released"]`)
	page.waitFor(status + ` === 'Showing 0 of 0'`)
	page.click(`[data-key="done-filter:all"]`)
	page.waitFor(status + ` === 'Showing 20 of 25'`)
	page.focus(`[data-done-view] input`)
	page.typeText("needle")
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 1 && document.querySelector('[data-done-row="I7"]') && ` + status + ` === 'Showing 1 of 1'`)
	page.click(`[data-done-row] a`)
	page.waitFor(`document.querySelector('[role="dialog"]')?.textContent.includes('ACME-7')`)
}

func TestBoardPageFinishedRetriesAFailedRead(t *testing.T) {
	boardBrowserPath(t)
	f := newFinishedFixture(t)
	f.now = time.Now().Add(-3 * time.Hour)
	ctx := t.Context()
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Abandoned work", Owner: "pat"}}))
	f.ok(f.eng.StartPlan(ctx, "pat", "", "", "I1"))
	f.ok(f.eng.DropPlan(ctx, "pat", "", "I1"))
	f.tick()
	svc := finishedService(f)
	var failing atomic.Bool
	var refused atomic.Int32
	failing.Store(true)
	page := openBoardBrowser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/board/finished") && failing.Load() {
			refused.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		svc.ServeHTTP(w, r)
	}))
	page.allowOptionalErrors(browserErrorEntry{"/v1/board/finished", http.StatusServiceUnavailable})

	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-stage="done"][data-collapsed]')?.getAttribute('aria-label').startsWith('Done: 0')`)
	for deadline := time.Now().Add(10 * time.Second); refused.Load() == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the board never read finished items")
		}
	}
	page.check(`document.querySelector('[data-stage="done"][data-collapsed]').getAttribute('aria-label').startsWith('Done: 0')`)
	failing.Store(false)
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Abandoned work", Owner: "pat"}, {Ref: "ACME-2", Title: "New work", Owner: "pat"}}))
	page.waitFor(`document.querySelector('[data-stage="done"][data-collapsed]')?.getAttribute('aria-label').startsWith('Done: 1')`)
	page.click(`[data-stage="done"]`)
	page.waitFor(`document.querySelector('[data-done-card="I1"]')?.textContent.includes('Dropped by pat')`)
}

func TestBoardPageFinishedShowsBasisApartFromSignOff(t *testing.T) {
	boardBrowserPath(t)
	f := newFinishedFixture(t)
	f.now = time.Now().Add(-3 * time.Hour)
	ctx := t.Context()
	one, two := 1, 2
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Merged work", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-2", Title: "Runner checked work", Owner: "pat", PredictedTier: &two, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-3", Title: "Hand released work", Owner: "pat", PredictedTier: &two, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
	}))
	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I1", 1), "rev"))
	f.tick()
	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I2", 2), "rev"))
	run := f.releaseRun("I2")
	f.ok(f.eng.ReportRelease(ctx, "releaser", "", run, flow.ReleaseReport{Outcome: "released", Summary: "Deployment verified", Evidence: "https://example.com/deployments/2"}))
	f.tick()
	f.ok(f.eng.ResolveFlag(ctx, "pat", "", f.signoff("I2"), flow.SignoffAnswer))
	f.tick()
	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I3", 3), "rev"))
	f.ok(f.eng.ReleaseDone(ctx, "operator", "", "I3"))
	page := openBoardBrowser(t, finishedService(f))

	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-stage="done"][data-collapsed]')?.getAttribute('aria-label').startsWith('Done: 3')`)
	page.click(`[data-stage="done"]`)
	page.waitFor(`document.querySelectorAll('[data-done-card]').length === 3`)
	page.check(`(() => {
		const card = id => document.querySelector('[data-done-card="' + id + '"]');
		return card('I2').textContent.includes('Released with ` + run + `') && card('I2').querySelector('[data-basis="verified-by-runner"]')?.textContent === 'Verified by a runner' &&
			card('I2').querySelector('[data-signed-off-by="pat"]')?.textContent === 'Signed off by pat' &&
			card('I3').querySelector('[data-basis="confirmed-by-person"]')?.textContent === 'Confirmed by a person' &&
			card('I3').querySelector('[data-signed-off-by="operator"]') &&
			card('I1').querySelector('[data-basis="merged-only"]') && !card('I1').querySelector('[data-signed-off-by]');
	})()`)

	page.click(`[data-key="done-all"]`)
	status := `document.querySelector('[data-done-view] [role="status"]')?.textContent`
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 3`)
	page.check(`(() => {
		const row = id => document.querySelector('[data-done-row="' + id + '"]');
		return row('I2').cells[2].textContent.includes('Released with ` + run + `') && !row('I2').cells[2].textContent.includes('signed off') &&
			row('I2').cells[3].textContent === 'Verified by a runner' && row('I2').cells[4].textContent === 'pat' &&
			row('I3').cells[3].textContent === 'Confirmed by a person' && row('I3').cells[4].textContent === 'operator' &&
			row('I1').cells[2].textContent.includes('Merged') && !row('I1').cells[2].textContent.includes('Deployed') && row('I1').cells[3].textContent === 'Merged only' && row('I1').cells[4].textContent === '';
	})()`)
	page.click(`[data-key="done-basis:verified-by-runner"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 1 && document.querySelector('[data-done-row="I2"]') && ` + status + ` === 'Showing 1 of 1'`)
	page.click(`[data-key="done-basis:confirmed-by-person"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 1 && document.querySelector('[data-done-row="I3"]') && ` + status + ` === 'Showing 1 of 1'`)
	page.click(`[data-key="done-filter:merged"]`)
	page.waitFor(status + ` === 'Showing 0 of 0'`)
}
