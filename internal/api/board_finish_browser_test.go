package api_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

const (
	finishStatus = `[...document.querySelectorAll('[role="status"]')].map(node => node.textContent).join(' ')`
	finishTitle  = `document.querySelector('#finish-title')?.textContent`
)

func finishDoneCount(count int) string {
	return `['Done: ` + strconv.Itoa(count) + `', 'Done: ` + strconv.Itoa(count) + `. Expand'].includes(document.querySelector('[data-stage="done"]')?.getAttribute('aria-label'))`
}

func finishDrag(id string) string {
	return `(async () => {
		const drag = ` + boardStagesDrag + `;
		const result = await drag(` + strconv.Quote(id) + `, 'done');
		return result.drop === 'ok' && result.accepted;
	})()`
}

func refusedFinishDrag(id, reason string) string {
	return `(async () => {
		const drag = ` + boardStagesDrag + `;
		const result = await drag(` + strconv.Quote(id) + `, 'done');
		return result.drop === 'refused' && !result.accepted && result.title.includes(` + strconv.Quote(reason) + `) && !document.querySelector('[role="dialog"]');
	})()`
}

func readyService(eng *flow.Engine, storage *store.Memory) *api.Service {
	svc := api.NewService()
	svc.Ready(eng, storage)
	return svc
}

func finishBoard(t *testing.T, actor string) *boardSessionBrowser {
	t.Helper()
	fixture := newBoardSessionBrowser(t, true, false)
	fixture.issue(actor, time.Now().Add(time.Hour))
	return fixture
}

func (fixture *boardSessionBrowser) openFinishBoard(ready string) {
	fixture.page.open("/?workstream=ship&stages=full")
	fixture.signInAndWait(ready)
}

func (fixture *boardSessionBrowser) finishNote(text string) {
	fixture.page.focus(`[role="dialog"] textarea:not([aria-hidden])`)
	fixture.page.typeText(text)
}

func (fixture *boardSessionBrowser) finishedBy(before int64, kind, actor string) json.RawMessage {
	t := fixture.t
	t.Helper()
	var data json.RawMessage
	for _, event := range fixture.eng.EventsAfter(before, 0) {
		if event.Type != kind {
			continue
		}
		if data != nil || event.Actor != actor || event.Auth == nil || event.Auth.Subject != actor+"-sub" || event.Auth.Issuer != fixture.issuer.URL {
			t.Fatalf("%s not recorded once as the signed-in %s: %+v", kind, actor, event)
		}
		data = event.Data
	}
	if data == nil {
		t.Fatalf("no %s event", kind)
	}
	return data
}

func (fixture *boardSessionBrowser) signedOff(before int64, item, note string) {
	t := fixture.t
	t.Helper()
	fixture.finishedBy(before, flow.EvPlannedReleaseSignedOff, "grace")
	fixture.eng.View(func(s *flow.State) {
		if r := s.PlannedReleases["REL1"]; r.Status != flow.PlannedReleaseDone || r.SignoffNote != note || s.Items[item].Status != flow.ItemDone {
			t.Fatalf("release %+v, item %s", r, s.Items[item].Status)
		}
	})
}

func (fixture *boardSessionBrowser) deployRecorded(before int64, item, link, note string) {
	t := fixture.t
	t.Helper()
	var recorded struct {
		ItemID string `json:"item_id"`
		Link   string `json:"link"`
		Note   string `json:"note"`
	}
	if err := json.Unmarshal(fixture.finishedBy(before, flow.EvDeployRecorded, "pat"), &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.ItemID != item || recorded.Link != link || recorded.Note != note {
		t.Fatalf("deploy recorded %+v", recorded)
	}
	fixture.eng.View(func(s *flow.State) {
		if s.Items[item].Status != flow.ItemDone {
			t.Fatalf("%s is %s after its deploy was recorded", item, s.Items[item].Status)
		}
	})
}

func TestBoardPageFinishSignOffByDrag(t *testing.T) {
	boardBrowserPath(t)
	fixture := finishBoard(t, "grace")
	item := rolledOutRelease(t, fixture.eng, "ship", "SHIP-1")
	page := fixture.page
	fixture.openFinishBoard(`document.querySelector('[data-draggable-finish="REL1"]') && ` + finishDoneCount(0))
	before := fixture.eng.LastSeq()
	page.check(finishDrag("REL1"))
	page.waitFor(finishTitle + ` === 'Sign off New checkout totals?'`)
	page.check(`document.querySelector('[role="dialog"]').textContent.includes('SHIP-1 · Checkout totals') && document.querySelector('[role="dialog"]').textContent.includes('cannot be undone')`)
	fixture.finishNote("looks good")
	page.click(`[data-key="finish-confirm"]`)
	page.waitFor(finishStatus + `.includes('Signed off New checkout totals. It and its items moved to Done.') && !document.querySelector('[data-release="REL1"]') && ` + finishDoneCount(1))
	fixture.signedOff(before, item, "looks good")
}

func TestBoardPageFinishSignOffButton(t *testing.T) {
	boardBrowserPath(t)
	fixture := finishBoard(t, "grace")
	item := rolledOutRelease(t, fixture.eng, "ship", "SHIP-1")
	page := fixture.page
	fixture.openFinishBoard(`document.querySelector('[data-key="signoff:REL1"]')`)
	before := fixture.eng.LastSeq()
	page.click(`[data-key="signoff:REL1"]`)
	page.waitFor(finishTitle + ` === 'Sign off New checkout totals?'`)
	page.click(`[data-key="finish-confirm"]`)
	page.waitFor(finishStatus + `.includes('Signed off New checkout totals.') && !document.querySelector('[data-release="REL1"]') && ` + finishDoneCount(1))
	fixture.signedOff(before, item, "")
}

func TestBoardPageFinishMarkDeployedButton(t *testing.T) {
	boardBrowserPath(t)
	fixture := finishBoard(t, "pat")
	item := manualDeploy(t, fixture.eng, "ship", "SHIP-1")
	page := fixture.page
	fixture.openFinishBoard(`document.querySelector('[data-key="mark-deployed:` + item + `"]')`)
	before := fixture.eng.LastSeq()
	page.click(`[data-key="mark-deployed:` + item + `"]`)
	page.waitFor(finishTitle + ` === 'Record that SHIP-1 is deployed?'`)
	page.check(`document.querySelector('[role="dialog"]').textContent.includes('Run the database migration by hand')`)
	fixture.finishNote("https://example.com/deploys/7")
	page.click(`[data-key="finish-confirm"]`)
	page.waitFor(finishStatus + `.includes('Recorded that SHIP-1 is deployed. It moved to Done.') && !document.querySelector('[data-draggable-finish="` + item + `"]') && ` + finishDoneCount(1))
	fixture.deployRecorded(before, item, "https://example.com/deploys/7", "")
}

func TestBoardPageFinishDeployByDrag(t *testing.T) {
	boardBrowserPath(t)
	fixture := finishBoard(t, "pat")
	item := manualDeploy(t, fixture.eng, "ship", "SHIP-1")
	page := fixture.page
	fixture.openFinishBoard(`document.querySelector('[data-draggable-finish="` + item + `"]')`)
	before := fixture.eng.LastSeq()
	page.check(finishDrag(item))
	page.waitFor(finishTitle + ` === 'Record that SHIP-1 is deployed?'`)
	fixture.finishNote("ran the deploy script")
	page.click(`[data-key="finish-confirm"]`)
	page.waitFor(finishStatus + `.includes('Recorded that SHIP-1 is deployed.') && ` + finishDoneCount(1))
	fixture.deployRecorded(before, item, "", "ran the deploy script")
}

func TestBoardPageFinishRefusedAction(t *testing.T) {
	boardBrowserPath(t)
	fixture := finishBoard(t, "pat")
	rolledOutRelease(t, fixture.eng, "ship", "SHIP-1")
	page := fixture.page
	page.allowErrors(browserErrorEntry{"/v1/releases/REL1/signoff", 403})
	fixture.openFinishBoard(`document.querySelector('[data-key="signoff:REL1"]')`)
	before := fixture.eng.LastSeq()
	page.click(`[data-key="signoff:REL1"]`)
	page.waitFor(finishTitle + ` === 'Sign off New checkout totals?'`)
	page.click(`[data-key="finish-confirm"]`)
	page.waitFor(`document.querySelector('[data-finish-error]')?.textContent === 'Could not sign off New checkout totals: only release owner grace or an instance operator can do this for release REL1. Nothing changed.'`)
	page.check(`document.querySelector('[data-release="REL1"]') && ` + finishDoneCount(0) + ` && ` + sessionUI)
	fixture.noEventsSince(before)
}

func TestBoardPageFinishRefusedSyntheticDrags(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&stages=full&fill=1")
	page.waitFor(`document.querySelector('[data-draggable-finish="R5"]')`)
	find := func(title string) string {
		var id string
		raw := page.eval(`[...document.querySelectorAll('[data-draggable-finish]')].find(node => node.textContent.includes(` + strconv.Quote(title) + `))?.dataset.draggableFinish`)
		if err := json.Unmarshal(raw, &id); err != nil || id == "" {
			t.Fatalf("no draggable card for %q: %s", title, raw)
		}
		return id
	}
	for _, refusal := range []struct{ id, reason string }{
		{"R2", "Faster dashboard is still rolling out. The release runner finishes it; ending it early is a separate action on the release."},
		{"R3", "The Smart replies rollout failed. Fix forward or roll back first."},
		{"R1", "New checkout totals starts when every member is deployed."},
		{find("Replace the polling loop"), "failed. Retry or fix forward first."},
		{find("Cache the pricing lookup"), "is waiting to deploy."},
		{find("New checkout totals: price breakdown"), "finishes with New checkout totals, not on its own."},
	} {
		page.check(refusedFinishDrag(refusal.id, refusal.reason))
	}
}

func TestBoardPageFinishRefusedRealDeployDrags(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	pipeline := deployingItem(t, eng, "default", "EX-1")
	claimDeploy(t, eng, "default")
	page := openBoardBrowser(t, readyService(eng, storage))
	page.open("/?workstream=default&stages=full")
	page.waitFor(`document.querySelector('[data-draggable-finish="` + pipeline + `"]')`)
	page.check(refusedFinishDrag(pipeline, "CI/CD is still deploying EX-1. It finishes when the pipeline reports."))

	eng, storage = boardEngine(t)
	manual := manualDeploy(t, eng, "default", "EX-1")
	page = openBoardBrowser(t, readyService(eng, storage))
	page.open("/?workstream=default&stages=full")
	page.waitFor(`document.querySelector('[data-draggable-finish="` + manual + `"]')`)
	page.check(refusedFinishDrag(manual, "Sign in to record that EX-1 is deployed, or record it by hand with metronome deploy record."))
	page.check(`!document.querySelector('[data-key^="mark-deployed:"]')`)
}
