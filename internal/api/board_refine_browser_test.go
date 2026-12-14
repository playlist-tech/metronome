package api_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func refineBoardSession(t *testing.T, actor string) *boardSessionBrowser {
	t.Helper()
	fixture := newBoardSessionBrowser(t, true, false)
	ctx, ok := t.Context(), boardRequireResult(t)
	ok(fixture.eng.SetWorkstreamStages(ctx, "operator", "", "default", []string{"refine", "plan", "execute", "review", "release"}, nil))
	ok(fixture.eng.CheckIn(ctx, "pat", "", flow.CheckInRequest{Runner: "pat-laptop", Workstream: "default", Stage: flow.StageRefine}))
	ok(fixture.eng.CheckIn(ctx, "lee", "", flow.CheckInRequest{Runner: "lee-desktop", Workstream: "default", Stage: flow.StageRefine}))
	fixture.issue(actor, time.Now().Add(time.Hour))
	fixture.page.open("/")
	fixture.signIn()
	boardSetView(fixture.page, "/?workstream=default")
	return fixture
}

func dropOnRefine(page *boardBrowser, id, ref, keys string) {
	page.waitFor(`document.querySelector('[data-draggable-backlog="` + id + `"]')`)
	page.check(`(async () => {
		const drag = ` + boardStagesDrag + `;
		const result = await drag(` + strconv.Quote(id) + `, 'refine');
		return result.accepted && result.drop === 'ok' && (result.hint || result.title) === 'Drop, then choose a cloud or local runner';
	})()`)
	page.waitFor(`document.querySelector('#runner-picker-title')?.textContent === ` + strconv.Quote("Who refines "+ref+"?") + ` &&
		[...document.querySelector('[role="dialog"]').querySelectorAll('[data-key^="runner:"]')].map(node => node.dataset.key).join() === ` + strconv.Quote(keys))
}

const boardStatusIncludes = `(text => [...document.querySelectorAll('[role="status"], [data-workstream-status]')].some(node => node.textContent.includes(text)))`

func TestBoardPageRefinePickerAssignsAndStarts(t *testing.T) {
	boardBrowserPath(t)
	fixture := refineBoardSession(t, "pat")
	page := fixture.page
	dropOnRefine(page, "I2", "EX-2", "runner:any,runner:pat-laptop")
	page.check(`document.querySelector('[role="dialog"]').textContent.includes('Yours · checked in')`)
	before := fixture.eng.LastSeq()
	page.click(`[data-key="runner:pat-laptop"]`)
	page.waitFor(boardStatusIncludes + `('EX-2 is assigned to pat-laptop and moved to Refine.')`)
	fixture.eventSince(before, flow.EvItemAssigned)
	fixture.eventSince(before, flow.EvRefineStarted)
	fixture.eng.View(func(s *flow.State) {
		if it := s.Items["I2"]; it.Status != flow.ItemRefining || it.Assignment == nil || it.Assignment.Runner != "pat-laptop" || it.Assignment.By != "pat" {
			t.Fatalf("I2 = %s %+v", it.Status, it.Assignment)
		}
	})

	boardRequireResult(t)(fixture.eng.Assign(t.Context(), "operator", "", "I3", "old-runner"))
	dropOnRefine(page, "I3", "EX-3", "runner:any,runner:pat-laptop")
	before = fixture.eng.LastSeq()
	page.click(`[data-key="runner:any"]`)
	page.waitFor(boardStatusIncludes + `('EX-3 moved to Refine for the first free refine runner.')`)
	fixture.eventSince(before, flow.EvRefineStarted)
	fixture.eng.View(func(s *flow.State) {
		if it := s.Items["I3"]; it.Status != flow.ItemRefining || it.Assignment != nil {
			t.Fatalf("I3 = %s %+v", it.Status, it.Assignment)
		}
	})
}

func TestBoardPageRefinePickerRefusesWithoutPermission(t *testing.T) {
	boardBrowserPath(t)
	fixture := refineBoardSession(t, "lee")
	page := fixture.page
	page.allowErrors(browserErrorEntry{"/v1/refine/starts", 403})
	dropOnRefine(page, "I4", "EX-4", "runner:any,runner:lee-desktop")
	before := fixture.eng.LastSeq()
	page.click(`[data-key="runner:lee-desktop"]`)
	page.waitFor(boardStatusIncludes + `('only the item owner, a workstream owner or an instance operator can change assignment of I4')`)
	fixture.noEventsSince(before)
	fixture.eng.View(func(s *flow.State) {
		if it := s.Items["I4"]; it.Status != flow.ItemReady || it.Assignment != nil {
			t.Fatalf("I4 = %s %+v", it.Status, it.Assignment)
		}
	})
}

const controlRefineRunnerReads = `(() => {
	const fetch = window.fetch;
	window.runnerReads = 'pass';
	window.runnerReadsSeen = 0;
	window.refineStartsSent = 0;
	window.heldRunnerReads = [];
	window.fetch = (url, options) => {
		const path = String(url);
		if (path.startsWith('/v1/refine/starts')) window.refineStartsSent++;
		if (!path.startsWith('/v1/board/refine-runners')) return fetch(url, options);
		window.runnerReadsSeen++;
		if (window.runnerReads === 'status') return Promise.resolve(new Response('{"error":"unavailable"}', {status: 503, headers: {'Content-Type': 'application/json'}}));
		if (window.runnerReads === 'network') return Promise.reject(new TypeError('Failed to fetch'));
		if (window.runnerReads === 'hold') return new Promise(resolve => window.heldRunnerReads.push(() => resolve(fetch(url, options))));
		return fetch(url, options);
	};
	return true;
})()`

const (
	runnerPickerFailed  = "Could not read the runners for this workstream, so none can be chosen. Close and reopen this dialog to try again."
	runnerPickerLoading = "Reading the runners for this workstream…"
)

func openRunnerPicker(page *boardBrowser, id, ref string) {
	page.waitFor(`document.querySelector('[data-draggable-backlog="` + id + `"]')`)
	page.check(`(async () => {
		const drag = ` + boardStagesDrag + `;
		const result = await drag(` + strconv.Quote(id) + `, 'refine');
		return result.accepted && result.drop === 'ok';
	})()`)
	page.waitFor(`document.querySelector('#runner-picker-title')?.textContent === ` + strconv.Quote("Who refines "+ref+"?"))
}

func closeRunnerPicker(page *boardBrowser) {
	page.click(`[role="dialog"] .MuiDialogActions-root button`)
	page.waitFor(`!document.querySelector('#runner-picker-title')`)
}

func runnerPickerShowsOnly(state, text string) string {
	return `(() => {
		const dialog = document.querySelector('[role="dialog"]');
		const line = dialog?.querySelector('[data-runners]');
		return !!line && line.dataset.runners === ` + strconv.Quote(state) + ` && line.textContent === ` + strconv.Quote(text) + ` &&
			dialog.querySelectorAll('[data-key^="runner:"], .MuiListSubheader-root, [role="button"].MuiListItemButton-root').length === 0 &&
			!dialog.textContent.includes('First free refine runner') && !dialog.textContent.includes('pat-laptop') &&
			(` + strconv.Quote(state) + ` === 'failed' || !dialog.textContent.includes(` + strconv.Quote(runnerPickerFailed) + `)) &&
			window.refineStartsSent === 0;
	})()`
}

func TestBoardPageRefinePickerShowsFailedReads(t *testing.T) {
	boardBrowserPath(t)
	for _, failure := range []string{"status", "network"} {
		t.Run(failure, func(t *testing.T) {
			fixture := refineBoardSession(t, "pat")
			page := fixture.page
			page.check(controlRefineRunnerReads)
			page.check(`(window.runnerReads = ` + strconv.Quote(failure) + `, true)`)
			before := fixture.eng.LastSeq()
			openRunnerPicker(page, "I2", "EX-2")
			page.waitFor(runnerPickerShowsOnly("failed", runnerPickerFailed))
			page.check(`window.runnerReadsSeen === 1`)
			closeRunnerPicker(page)
			page.check(`window.refineStartsSent === 0`)
			fixture.noEventsSince(before)

			page.check(`(window.runnerReads = 'pass', true)`)
			dropOnRefine(page, "I2", "EX-2", "runner:any,runner:pat-laptop")
			page.check(`window.runnerReadsSeen === 2 && !document.querySelector('[role="dialog"] [data-runners]')`)
			fixture.eng.View(func(s *flow.State) {
				if it := s.Items["I2"]; it.Status != flow.ItemReady || it.Assignment != nil {
					t.Fatalf("I2 = %s %+v", it.Status, it.Assignment)
				}
			})
		})
	}
}

func TestBoardPageRefinePickerShowsReadInFlight(t *testing.T) {
	boardBrowserPath(t)
	fixture := refineBoardSession(t, "pat")
	page := fixture.page
	page.check(controlRefineRunnerReads)
	before := fixture.eng.LastSeq()

	page.check(`(window.runnerReads = 'hold', true)`)
	openRunnerPicker(page, "I2", "EX-2")
	page.waitFor(`window.heldRunnerReads.length === 1`)
	page.check(runnerPickerShowsOnly("loading", runnerPickerLoading))
	page.check(`(window.runnerReads = 'pass', window.heldRunnerReads.splice(0).forEach(release => release()), true)`)
	page.waitFor(`[...document.querySelector('[role="dialog"]').querySelectorAll('[data-key^="runner:"]')].map(node => node.dataset.key).join() === 'runner:any,runner:pat-laptop' &&
		!document.querySelector('[role="dialog"] [data-runners]')`)
	closeRunnerPicker(page)

	page.check(`(window.runnerReads = 'hold', true)`)
	openRunnerPicker(page, "I2", "EX-2")
	page.waitFor(`window.heldRunnerReads.length === 1`)
	page.check(runnerPickerShowsOnly("loading", runnerPickerLoading))
	closeRunnerPicker(page)

	page.check(`(window.runnerReads = 'network', true)`)
	openRunnerPicker(page, "I2", "EX-2")
	page.waitFor(runnerPickerShowsOnly("failed", runnerPickerFailed))
	closeRunnerPicker(page)

	page.check(`(window.runnerReads = 'hold', true)`)
	openRunnerPicker(page, "I2", "EX-2")
	page.waitFor(`window.heldRunnerReads.length === 2`)
	page.check(runnerPickerShowsOnly("loading", runnerPickerLoading))
	page.check(`(window.runnerReads = 'pass', window.heldRunnerReads.splice(0).forEach(release => release()), true)`)
	page.waitFor(`[...document.querySelector('[role="dialog"]').querySelectorAll('[data-key^="runner:"]')].map(node => node.dataset.key).join() === 'runner:any,runner:pat-laptop'`)
	page.check(`window.refineStartsSent === 0`)
	fixture.noEventsSince(before)
}
