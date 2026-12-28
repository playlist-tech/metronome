package api_test

import (
	"github.com/jystringfellow/metronome/internal/store"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func boardStagesPage(t *testing.T) *boardBrowser {
	t.Helper()
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	boardRequireResult(t)(eng.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat"}}))
	svc := api.NewService()
	svc.Ready(eng, storage)
	return openBoardBrowser(t, svc)
}

const boardStagesNoDisplayInURL = `['collapsed', 'open', 'backlog', 'density'].every(key => !new URLSearchParams(location.search).has(key))`

func boardStagesSaved(workstream, want string) string {
	return `(localStorage.getItem(` + strconv.Quote("metronome.board."+workstream) + `) ?? '{}') === ` + strconv.Quote(want)
}

func (b *boardBrowser) openLink(path, kept string) {
	b.t.Helper()
	previous := b.eval(`performance.timeOrigin`)
	b.call("Page.navigate", map[string]string{"url": b.origin + path}, true)
	b.waitFor(`performance.timeOrigin !== ` + string(previous) + ` && location.href === ` + strconv.Quote(b.origin+kept))
	b.waitFor(`document.getElementById('updated')?.textContent.startsWith('Last updated')`)
}

const boardStagesDrag = `(id, target) => {
	const source = document.querySelector('[data-draggable-finish="' + id + '"], [data-draggable-backlog="' + id + '"]');
	const transfer = new DataTransfer();
	source.dispatchEvent(new DragEvent('dragstart', {bubbles: true, dataTransfer: transfer}));
	return new Promise(resolve => setTimeout(() => {
		const column = document.querySelector('[data-stage="' + target + '"]');
		const state = {drop: column.dataset.drop || '', title: column.title, hint: column.querySelector('[data-drop-hint]')?.textContent || ''};
		const accepted = !column.dispatchEvent(new DragEvent('dragover', {bubbles: true, cancelable: true, dataTransfer: transfer}));
		if (accepted) column.dispatchEvent(new DragEvent('drop', {bubbles: true, cancelable: true, dataTransfer: transfer}));
		else source.dispatchEvent(new DragEvent('dragend', {bubbles: true, dataTransfer: transfer}));
		setTimeout(() => resolve({...state, accepted}), 100);
	}, 100));
}`

func TestBoardPageStagesDefaultBoardIsFullStage(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&stages=five")
	page.waitFor(`document.querySelector('[data-id="I1"]')`)
	page.check(`document.querySelector('[data-stage="deploy"]') && document.querySelector('[data-key="view:done"]') && !document.querySelector('[data-stage="ready"]')`)
}

func TestBoardPageStagesCollapseEmpty(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-stage="done"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'backlog,refine,plan,execute,test,review,deploy,release,done'`)
	page.check(`[...document.querySelectorAll('[data-collapsed]')].map(node => node.dataset.stage).join() === 'refine,plan,execute,test,review,deploy,release,done'`)
	page.click(`[data-stage="refine"]`)
	page.waitFor(`!document.querySelector('[data-stage="refine"]').hasAttribute('data-collapsed') && ` + boardStagesSaved("default", `{"open":["refine"]}`) + ` && ` + boardStagesNoDisplayInURL)
	page.click(`[data-key="collapse-backlog"]`)
	page.waitFor(`document.querySelector('[data-stage="backlog"]').hasAttribute('data-collapsed') && ` + boardStagesSaved("default", `{"collapsed":["backlog"],"open":["refine"]}`) + ` && ` + boardStagesNoDisplayInURL)
	page.check(`document.querySelector('[data-key="view:done"]')`)
}

func TestBoardPageStagesHeaderAndToggles(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-stage="backlog"] [data-stage-header]')`)
	page.check(`[...document.querySelectorAll('[data-collapsed]')].map(node => node.dataset.stage).join() === 'done'`)
	page.check(`[...document.querySelectorAll('[data-stage-header]')].every(header => {
		const toggle = header.querySelector('[data-key^="collapse-"]');
		const top = header.getBoundingClientRect().top;
		const badge = header.querySelector('[data-monitor-badge]');
		return toggle && Math.round(toggle.getBoundingClientRect().top - top) === 0 && toggle.getAttribute('aria-expanded') === 'true' &&
			(!badge || badge.getBoundingClientRect().top >= toggle.getBoundingClientRect().bottom);
	})`)
	page.check(`document.querySelector('[data-stage="backlog"] [data-monitor-badge]')`)
	page.click(`[data-key="collapse-review"]`)
	page.waitFor(`document.querySelector('[data-stage="review"][data-collapsed]')?.getAttribute('aria-label').includes('need attention')`)
	page.click(`[data-key="phase:build"]`)
	page.waitFor(`['execute', 'test', 'review'].every(stage => document.querySelector('[data-stage="' + stage + '"][data-collapsed]')) && document.querySelector('[data-key="phase:build"]').getAttribute('aria-expanded') === 'false'`)
	page.click(`[data-key="phase:build"]`)
	page.waitFor(`['execute', 'test', 'review'].every(stage => !document.querySelector('[data-stage="' + stage + '"][data-collapsed]'))`)
	page.click(`[data-key="columns-menu"]`)
	page.click(`[data-key="columns:collapse"]`)
	page.waitFor(`document.querySelectorAll('[data-collapsed]').length === 9`)
	page.click(`[data-key="columns-menu"]`)
	page.click(`[data-key="columns:expand"]`)
	page.waitFor(`document.querySelectorAll('[data-collapsed]').length === 0`)
	page.click(`[data-key="columns-menu"]`)
	page.click(`[data-key="columns:reset"]`)
	page.waitFor(`[...document.querySelectorAll('[data-collapsed]')].map(node => node.dataset.stage).join() === 'done' && ` + boardStagesSaved("default", `{}`) + ` && ` + boardStagesNoDisplayInURL)
	page.click(`[data-key="columns-menu"]`)
	page.waitFor(`document.querySelector('[data-key="columns:reset"]')?.getAttribute('aria-disabled') === 'true'`)
}

func TestBoardPageStagesDone(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-stage="done"][data-collapsed]')?.getAttribute('aria-label').startsWith('Done: 57')`)
	page.click(`[data-stage="done"]`)
	page.waitFor(`document.querySelectorAll('[data-done-card]').length === 20`)
	page.check(`(() => {
		const cards = [...document.querySelectorAll('[data-done-card]')];
		const merged = cards.find(card => card.querySelector('[data-basis="merged-only"]'));
		const signed = cards.find(card => card.querySelector('[data-basis="verified-by-runner"]') && card.querySelector('[data-signed-off-by]'));
		return merged && merged.textContent.includes('Merged only') && !merged.textContent.includes('Deployed') &&
			signed && signed.textContent.includes('Verified by a runner') && signed.textContent.includes('Signed off by') &&
			!signed.querySelector('[data-basis]').textContent.includes('Signed off') &&
			cards.some(card => card.querySelector('[data-basis="confirmed-by-person"]')?.textContent === 'Confirmed by a person');
	})()`)
	page.click(`[data-key="done-more-column"]`)
	page.waitFor(`document.querySelectorAll('[data-done-card]').length === 40 && document.querySelector('[data-key="done-more-column"]').textContent === 'Show 17 more'`)
	page.click(`[data-key="done-all"]`)
	page.waitFor(`document.querySelector('[data-done-view]') && document.querySelectorAll('[data-done-row]').length === 20 && new URLSearchParams(location.search).get('view') === 'done'`)
	page.click(`[data-key="done-more"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 40`)
	page.click(`[data-key="done-filter:released"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 13 && document.querySelector('[data-done-view] [role="status"]').textContent === 'Showing 13 of 13'`)
	page.check(`[...document.querySelectorAll('[data-done-row]')].every(row => row.querySelector('[data-signed-off-by]').textContent && !row.cells[2].textContent.includes('signed off'))`)
	page.click(`[data-key="done-basis:verified-by-runner"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 6 && [...document.querySelectorAll('[data-done-row]')].every(row => row.querySelector('[data-basis="verified-by-runner"]'))`)
	page.click(`[data-key="done-filter:all"]`)
	page.waitFor(`document.querySelector('[data-done-view] [role="status"]').textContent === 'Showing 10 of 10' && [...document.querySelectorAll('[data-done-row]')].every(row => row.querySelector('[data-basis="verified-by-runner"]'))`)
	page.click(`[data-key="done-basis:merged-only"]`)
	page.waitFor(`document.querySelector('[data-done-view] [role="status"]').textContent === 'Showing 20 of 28' && [...document.querySelectorAll('[data-done-row]')].every(row => row.querySelector('[data-basis="merged-only"]') && row.cells[2].textContent.includes('Merged') && !row.cells[2].textContent.includes('Deployed'))`)
	page.click(`[data-key="done-basis:confirmed-by-person"]`)
	page.waitFor(`document.querySelector('[data-done-view] [role="status"]').textContent === 'Showing 13 of 13'`)
	page.click(`[data-key="done-basis:all"]`)
	page.waitFor(`document.querySelector('[data-done-view] [role="status"]').textContent === 'Showing 20 of 57'`)
	page.click(`[data-done-row] a`)
	page.waitFor(`document.querySelector('[role="dialog"]')?.textContent.includes('done')`)
}

func TestBoardPageStagesViewStateSurvivesNavigation(t *testing.T) {
	kept := `new URLSearchParams(location.search).get('off') === 'test' && ` + boardStagesNoDisplayInURL + ` && ` +
		boardStagesSaved("default", `{"collapsed":["backlog"],"open":["done"],"density":"compact"}`)
	const restored = `document.querySelector('[data-stage="backlog"][data-collapsed]') && document.querySelector('[data-stage="done"]:not([data-collapsed])') &&
		!document.querySelector('[data-stage="test"]') && document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'true'`
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1&off=test")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-stage="done"][data-collapsed]')`)
	page.click(`[data-key="collapse-backlog"]`)
	page.click(`[data-stage="done"]`)
	page.click(`[data-key="density-toggle"]`)
	page.waitFor(kept + ` && ` + restored)
	page.check(`(() => {
		const query = new URL(document.querySelector('[data-key="view:done"]').href).searchParams;
		return query.get('view') === 'done' && query.get('off') === 'test' &&
			['collapsed', 'open', 'backlog', 'density'].every(key => !query.has(key));
	})()`)
	page.click(`[data-key="done-all"]`)
	page.waitFor(`document.querySelector('[data-done-view]') && new URLSearchParams(location.search).get('view') === 'done' && ` + kept)
	page.click(`[data-key="done-back"]`)
	page.waitFor(`!new URLSearchParams(location.search).has('view') && ` + kept + ` && ` + restored)
	page.click(`a[data-key^="done-card:"]`)
	page.waitFor(`document.querySelector('[role="dialog"]') && location.pathname.startsWith('/items/') && ` + kept)
	page.click(`[data-key="detail:close"]`)
	page.waitFor(`!document.querySelector('[role="dialog"]') && location.pathname === '/' && ` + kept + ` && ` + restored)
	page.check(`document.querySelector('[data-synthetic-label]')`)
	page.open("/?workstream=default&fill=1&off=test")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && ` + kept + ` && ` + restored)
}

func TestBoardPageStagesWaitingIsDistinctFromFailed(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-stage="deploy"] [data-stage-status="waiting"]')`)
	page.check(`(() => {
		const deploy = document.querySelector('[data-stage="deploy"]');
		const waiting = deploy.querySelector('[data-stage-status="waiting"]');
		const failed = deploy.querySelector('[data-stage-status="failed"]');
		const signoff = document.querySelector('[data-release="R5"]');
		const rollout = document.querySelector('[data-release="R3"]');
		return waiting.textContent.startsWith('waiting') && waiting.textContent.includes('Waiting until') && !waiting.textContent.includes('failed') &&
			waiting.querySelector('[data-tone]').dataset.tone !== failed.querySelector('[data-tone]').dataset.tone &&
			failed.textContent.startsWith('failed') &&
			signoff.textContent.includes('waiting for sign-off') && !signoff.textContent.includes('failed') && signoff.dataset.releaseState === 'needs-person' &&
			rollout.dataset.releaseState === 'failed' && !rollout.textContent.includes('waiting for sign-off');
	})()`)
}

func TestBoardPageStagesFinishByDrag(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-draggable-finish="R5"]')`)
	page.check(`(async () => {
		const drag = ` + boardStagesDrag + `;
		const refused = await drag('R2', 'done');
		return refused.drop === 'refused' && !refused.accepted && refused.title.includes('still rolling out') && !document.querySelector('[role="dialog"]');
	})()`)
	page.check(`(async () => {
		const drag = ` + boardStagesDrag + `;
		const member = await drag('syn-30', 'done');
		return member.drop === 'refused' && member.title.includes('finishes with New checkout totals');
	})()`)
	page.check(`(async () => {
		const drag = ` + boardStagesDrag + `;
		const accepted = await drag('R5', 'done');
		return accepted.drop === 'ok' && accepted.accepted && document.querySelector('#finish-title')?.textContent === 'Sign off Usage report export?';
	})()`)
	page.click(`[data-key="finish-confirm"]`)
	page.waitFor(`[...document.querySelectorAll('[role="status"]')].some(node => node.textContent.includes('you would sign off Usage report export') && node.textContent.includes('Nothing changed'))`)
	page.click(`[data-key="mark-deployed:syn-33"]`)
	page.waitFor(`document.querySelector('#finish-title')?.textContent === 'Record that SYN-133 is deployed?'`)
}

func TestBoardPageStagesRunnerPicker(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-draggable-backlog]')`)
	page.check(`(async () => {
		const drag = ` + boardStagesDrag + `;
		const id = document.querySelector('[data-draggable-backlog]').dataset.draggableBacklog;
		const result = await drag(id, 'refine');
		return result.accepted && result.hint === 'Drop, then choose a cloud or local runner';
	})()`)
	page.waitFor(`document.querySelector('#runner-picker-title')`)
	page.check(`(() => {
		const dialog = document.querySelector('[role="dialog"]');
		const keys = [...dialog.querySelectorAll('[data-key^="runner:"]')].map(node => node.dataset.key).join();
		return keys === 'runner:any,runner:cloud-runner,runner:cloud-runner-large,runner:laptop-runner,runner:desktop-runner' &&
			dialog.textContent.includes('Your runners') && dialog.textContent.includes("Other people's runners are not listed");
	})()`)
	page.click(`[data-key="runner:cloud-runner"]`)
	page.waitFor(`[...document.querySelectorAll('[role="status"]')].some(node => node.textContent.includes('would be assigned to cloud-runner') && node.textContent.includes('Nothing changed'))`)
}

func TestBoardPageStagesViewStateFollowsHistory(t *testing.T) {
	const plain = `document.querySelector('[data-stage="backlog"]:not([data-collapsed])') && document.querySelector('[data-stage="test"]') &&
		document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false'`
	const chosen = `document.querySelector('[data-stage="backlog"][data-collapsed]') &&
		document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'true'`
	saved := boardStagesSaved("default", `{"collapsed":["backlog"],"density":"compact"}`)
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && ` + plain)
	page.check(`(() => {
		history.pushState(null, '', '/?workstream=default&fill=1&collapsed=backlog&off=test&density=compact');
		window.dispatchEvent(new PopStateEvent('popstate'));
		return true;
	})()`)
	page.waitFor(chosen + ` && !document.querySelector('[data-stage="test"]') && location.search === '?workstream=default&fill=1&off=test' && ` + saved)
	page.check(`(history.back(), true)`)
	page.waitFor(`location.search === '?workstream=default&fill=1' && document.querySelector('[data-stage="test"]') && ` + chosen + ` && ` + saved)
	page.check(`(history.forward(), true)`)
	page.waitFor(`location.search === '?workstream=default&fill=1&off=test' && !document.querySelector('[data-stage="test"]') && ` + chosen + ` && ` + saved)
	page.click(`[data-key="view:done"]`)
	page.waitFor(`document.querySelector('[data-done-view]') && new URLSearchParams(location.search).get('view') === 'done'`)
	page.check(`(history.back(), true)`)
	page.waitFor(`!document.querySelector('[data-done-view]') && !new URLSearchParams(location.search).has('view') && ` + chosen)
	page.check(`(history.forward(), true)`)
	page.waitFor(`document.querySelector('[data-done-view]') && new URLSearchParams(location.search).get('view') === 'done' && ` + boardStagesNoDisplayInURL + ` && ` + saved)
}

func TestBoardPageStagesChoicesSurviveNavigation(t *testing.T) {
	page := boardStagesPage(t)
	page.openLink("/?workstream=default&fill=1&off=test&density=compact", "/?workstream=default&fill=1&off=test")
	page.waitFor(`document.querySelector('[data-stage="review"] [data-key="collapse-review"]')`)
	page.click(`[data-key="collapse-review"]`)
	saved := boardStagesSaved("default", `{"collapsed":["review"],"density":"compact"}`)
	page.waitFor(saved)
	kept := `new URLSearchParams(location.search).get('off') === 'test' && ` + boardStagesNoDisplayInURL + ` && ` + saved + ` &&
		document.querySelector('[data-stage="review"][data-collapsed]') && !document.querySelector('[data-stage="test"]') && document.querySelector('[data-compact-card]')`
	page.click(`[data-key="view:done"]`)
	page.waitFor(`document.querySelector('[data-done-view]')`)
	page.check(boardStagesNoDisplayInURL + ` && ` + saved)
	page.click(`[data-key="done-back"]`)
	page.waitFor(kept)
	page.click(`[data-compact-card] a`)
	page.waitFor(`document.querySelector('[role="dialog"]') && location.pathname.startsWith('/items/') && ` + boardStagesNoDisplayInURL + ` && ` + saved)
	page.key("Escape")
	page.waitFor(`!document.querySelector('[role="dialog"]') && location.pathname === '/'`)
	page.check(kept)
	page.click(`[data-key="view:board"]`)
	page.waitFor(kept)
}

func TestBoardPageStagesReleaseTagOpensReleaseColumn(t *testing.T) {
	page := boardStagesPage(t)
	page.openLink("/?workstream=default&fill=1&collapsed=release", "/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-stage="release"][data-collapsed]') && document.querySelector('[data-release-tag]')`)
	page.click(`[data-release-tag]`)
	page.waitFor(`(() => {
		const id = document.querySelector('[data-release-tag]').dataset.releaseTag;
		return document.querySelector('[data-stage="release"]:not([data-collapsed]) [data-release="' + id + '"]') && ` + boardStagesSaved("default", `{}`) + `;
	})()`)
	page.open("/?workstream=default&fill=1&off=release")
	page.waitFor(`document.querySelector('[data-release-tag]')`)
	page.check(`!document.querySelector('[data-stage="release"]') && !document.querySelector('[data-release-tag]').matches('[role="button"]')`)
}

func TestBoardPageStagesNarrowIgnoresCompact(t *testing.T) {
	page := boardStagesPage(t)
	page.viewport(390, 844)
	page.openLink("/?workstream=default&fill=1&density=compact", "/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-key^="mark-deployed:"]')`)
	page.check(`!document.querySelector('[data-compact-card]') && !document.querySelector('[data-key="density-toggle"]') && ` + boardStagesSaved("default", `{"density":"compact"}`))
}

func TestBoardPageStagesPhaseHiddenWhenAllStagesOff(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1&off=deploy,release")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-stage="done"]')`)
	page.check(`!document.querySelector('[data-key="phase:ship"]') && !document.querySelector('[data-phase="ship"]')`)
	page.check(`['prepare', 'build', 'finished'].every(phase => document.querySelector('[data-key="phase:' + phase + '"]'))`)
	page.check(`!document.querySelector('[data-stage="deploy"]') && !document.querySelector('[data-stage="release"]')`)
}

const boardStagesDoneClearOfFooter = `(() => {
	const scroller = document.querySelector('main');
	scroller.scrollTop = scroller.scrollHeight;
	const footer = document.querySelector('#updated').parentElement.getBoundingClientRect();
	const rows = document.querySelectorAll('[data-done-row]');
	const targets = [rows[rows.length - 1], document.querySelector('[data-done-view] [role="status"]'), document.querySelector('[data-key="done-more"]')];
	return targets.every(target => {
		const box = target.getBoundingClientRect();
		const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
		return box.height > 0 && box.bottom <= footer.top && box.bottom <= innerHeight && target.contains(hit);
	});
})()`

func TestBoardPageStagesDonePageClearsFooter(t *testing.T) {
	page := boardStagesPage(t)
	page.viewport(1360, 900)
	page.open("/?workstream=default&fill=1&view=done")
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 20 && document.querySelector('[data-key="done-more"]')?.textContent === 'Load 20 more'`)
	page.check(boardStagesDoneClearOfFooter)
	page.click(`[data-key="done-more"]`)
	page.waitFor(`document.querySelectorAll('[data-done-row]').length === 40 && document.querySelector('[data-key="done-more"]')?.textContent === 'Load 17 more'`)
	page.check(boardStagesDoneClearOfFooter)
}

func TestBoardPageStagesMonitorsAreThisWorkstreamsWatchers(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	boardRequireResult(t)(eng.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat"}}))
	clock := func() time.Time { return time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) }
	health := supervise.NewHealth(clock, nil)
	health.Register([]supervise.Loop{
		{Name: "intake default/backlog", Workstream: "default", Kind: "intake", Target: "backlog"},
		{Name: "intake default/errors", Workstream: "default", Kind: "intake", Target: "errors", Watcher: true},
		{Name: "dispatch default/laptop", Workstream: "default", Kind: "dispatch", Target: "laptop", Stage: "execute"},
		{Name: "publish default/board", Workstream: "default", Kind: "publish", Target: "board"},
		{Name: "intake team/errors", Workstream: "team", Kind: "intake", Target: "errors", Watcher: true},
		{Name: "github poll", Kind: "github_poll"},
	})
	svc := api.NewService()
	svc.Health(health)
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-key="monitors-toggle"]')?.textContent.trim() === 'Monitors 1'`)
	page.check(`[...document.querySelectorAll('[data-monitors] .MuiChip-label')].map(node => node.textContent).join() === 'errors'`)
	page.click(`[data-key="monitors-toggle"]`)
	page.waitFor(`document.querySelector('[role="dialog"] [data-monitors-dialog="list"]')`)
	page.check(`document.querySelectorAll('[data-monitor]').length === 1 && document.querySelector('[data-monitor]').textContent.startsWith('errors')`)
	page.check(`document.querySelector('[data-stage="backlog"] [data-monitor-badge]')?.textContent === '1 watching'`)
	page.check(`!document.querySelector('[data-stage="release"] [data-monitor-badge]')`)
}

func TestBoardPageStagesLinkedChoicesApplyOnce(t *testing.T) {
	page := boardStagesPage(t)
	page.openLink("/?workstream=default&fill=1&collapsed=backlog&open=done&density=compact", "/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-stage="backlog"][data-collapsed]') &&
		document.querySelector('[data-stage="done"]:not([data-collapsed])') && document.querySelector('[data-compact-card]')`)
	page.check(boardStagesSaved("default", `{"collapsed":["backlog"],"open":["done"],"density":"compact"}`))
	page.click(`[data-stage="backlog"]`)
	page.waitFor(`document.querySelector('[data-stage="backlog"]:not([data-collapsed])') && ` + boardStagesSaved("default", `{"open":["done"],"density":"compact"}`))
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-stage="backlog"]:not([data-collapsed])') &&
		document.querySelector('[data-stage="done"]:not([data-collapsed])') && document.querySelector('[data-compact-card]')`)
	page.openLink("/?workstream=default&fill=1&backlog=collapsed", "/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-stage="backlog"][data-collapsed]') && ` + boardStagesSaved("default", `{"collapsed":["backlog"],"density":"compact"}`))
}

func TestBoardPageStagesSaveKeepsAnotherTabsChoices(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false'`)
	page.check(`(localStorage.setItem('metronome.board.default', '{"density":"compact"}'), true)`)
	page.click(`[data-key="collapse-review"]`)
	page.waitFor(`document.querySelector('[data-stage="review"][data-collapsed]') && ` + boardStagesSaved("default", `{"collapsed":["review"],"density":"compact"}`))
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-stage="review"][data-collapsed]') && document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'true' && ` +
		boardStagesSaved("default", `{"collapsed":["review"],"density":"compact"}`))
	page.check(`(localStorage.setItem('metronome.board.default', '{"collapsed":["review"],"open":["done"],"density":"compact"}'), true)`)
	page.click(`[data-key="density-toggle"]`)
	page.waitFor(`document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false' && ` + boardStagesSaved("default", `{"collapsed":["review"],"open":["done"]}`))
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-stage="review"][data-collapsed]') && document.querySelector('[data-stage="done"]:not([data-collapsed])') &&
		document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false' && ` + boardStagesSaved("default", `{"collapsed":["review"],"open":["done"]}`))
}

func TestBoardPageStagesPicksUpAnotherTabsChoicesLive(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false'`)
	page.check(`(localStorage.setItem('metronome.board.other', '{"density":"compact"}'), window.dispatchEvent(new StorageEvent('storage', {key: 'metronome.board.other'})), true)`)
	page.check(`document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false'`)
	page.check(`(localStorage.setItem('metronome.board.default', '{"open":["done"],"density":"compact"}'), window.dispatchEvent(new StorageEvent('storage', {key: 'metronome.board.default'})), true)`)
	page.waitFor(`document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'true' && document.querySelector('[data-compact-card]') &&
		document.querySelector('[data-stage="done"]:not([data-collapsed])')`)
	page.click(`[data-key="collapse-backlog"]`)
	page.waitFor(`document.querySelector('[data-stage="backlog"][data-collapsed]') && ` + boardStagesSaved("default", `{"collapsed":["backlog"],"open":["done"],"density":"compact"}`))
}

func TestBoardPageStagesUnreadableStorageUsesDefaults(t *testing.T) {
	page := boardStagesPage(t)
	page.call("Page.addScriptToEvaluateOnNewDocument", map[string]string{"source": `
		Storage.prototype.getItem = () => { throw new Error('storage unreadable'); };
		Storage.prototype.setItem = () => { throw new DOMException('full', 'QuotaExceededError'); };
		Storage.prototype.removeItem = () => { throw new Error('storage unwritable'); };`}, true)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && [...document.querySelectorAll('[data-collapsed]')].map(node => node.dataset.stage).join() === 'done' &&
		document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'false'`)
	page.click(`[data-key="density-toggle"]`)
	page.waitFor(`document.querySelector('[data-key="density-toggle"]')?.getAttribute('aria-pressed') === 'true' && document.querySelector('[data-compact-card]')`)
	page.click(`[data-key="collapse-review"]`)
	page.waitFor(`document.querySelector('[data-stage="review"][data-collapsed]') && document.querySelector('[data-compact-card]')`)
}

func TestBoardPageStagesSliceCardShowsItsBlocker(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat"}}))
	ok(eng.StartPlan(ctx, "pat", "", "", "I1"))
	ok(eng.ProposePlan(ctx, "pat", "", "I1", []flow.SliceSpec{
		{Title: "First", Repo: "acme/app"}, {Title: "Second", Repo: "acme/app", After: []int{1}}, {Title: "Third", Repo: "acme/app", After: []int{2}},
	}, "merger"))
	tier := 1
	ok(eng.ApprovePlan(ctx, "merger", "", "I1", &tier))
	ok(eng.Claim(ctx, "dev", "", "runner", "", "I1.1"))
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")
	page.waitFor(`document.querySelectorAll('[data-stage="execute"] [data-blocker="I1.1"]').length === 2`)
	page.check(`[...document.querySelectorAll('[data-blocker="I1.1"]')].every(node => node.textContent.startsWith('blocked by slice I1.1 · waiting for its run to finish · owner pat · moved ') &&
		node.textContent.endsWith(' ago · 2 slices wait behind it'))`)
}

func TestBoardPageStagesSyntheticSliceCardShowsItsBlocker(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && [...document.querySelectorAll('[data-stage="execute"] [data-blocker]')].some(node =>
		node.textContent.startsWith('blocked by slice ') && node.textContent.includes(' · waiting for its run to finish · owner ') && node.textContent.endsWith(' ago · 1 slice waits behind it'))`)
}

func boardStagesCycleTimeEngine(t *testing.T) (*flow.Engine, *store.Memory) {
	t.Helper()
	now := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	cfg := operatedConfig()
	cfg.Lease = time.Hour
	storage := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), cfg, storage, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "github"}
	post := func(path string, body any) {
		t.Helper()
		var result flow.Result
		if err := client.Post(t.Context(), path, "", body, &result); err != nil {
			t.Fatal(path, err)
		}
	}
	rerun := "rerun_then_rework"
	if _, err := eng.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerun}); err != nil {
		t.Fatal(err)
	}
	post("/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat"}}})
	post("/v1/plan/start", api.PlanStartRequest{ItemID: "I1"})
	client.Actor = "planner"
	post("/v1/items/I1/plan/propose", api.ProposeRequest{Approver: "merger", Slices: []flow.SliceSpec{
		{Title: "Export", Repo: "acme/app"}, {Title: "Import", Repo: "acme/app"}, {Title: "Audit", Repo: "acme/app"},
	}})
	client.Actor = "github"
	post("/v1/items/I1/plan/approve", api.ApproveRequest{})
	for run, branch := range []string{"export", "import", "audit"} {
		post("/v1/claims", api.ClaimRequest{RunnerID: "runner"})
		post("/v1/runs/R"+strconv.Itoa(run+1)+"/submit", api.SubmitRequest{Branch: branch})
	}
	merged := api.GitHubRequest{SliceID: "I1.1", Repo: "acme/app", Number: 7, HeadSHA: "aaa"}
	open := api.GitHubRequest{SliceID: "I1.2", Repo: "acme/app", Number: 8, HeadSHA: "bbb"}
	unread := api.GitHubRequest{SliceID: "I1.3", Repo: "acme/app", Number: 9, HeadSHA: "ccc"}
	for _, pr := range []api.GitHubRequest{merged, open, unread} {
		post("/v1/github/pr-opened", pr)
	}
	now = now.Add(10 * time.Minute)
	unread.Detail = "base result unreadable"
	post("/v1/github/checks-incomplete", unread)
	merged.FailedAt = now
	post("/v1/github/checks-rerun", merged)
	open.Success, open.Ready = true, true
	post("/v1/github/checks", open)
	post("/v1/github/ready-for-review", open)
	now = now.Add(4 * time.Minute)
	merged.Success, merged.Ready = true, true
	post("/v1/github/checks", merged)
	post("/v1/github/ready-for-review", merged)
	now = now.Add(20 * time.Minute)
	merged.By = "merger"
	post("/v1/github/approved", merged)
	now = now.Add(5 * time.Minute)
	post("/v1/github/merged", merged)
	return eng, storage
}

const boardStagesCycleParts = `(scope, marker) => {
	const want = {waiting_on_ci: '10m 0s', fixing_failed_checks: '4m 0s', rework_runs: '0m 0s', reruns: '4m 0s', fixing_review_feedback: '0m 0s',
		fixing_base_conflicts: '0m 0s', waiting_for_reviewer: '20m 0s', waiting_for_merge: '5m 0s', other: '0m 0s'};
	const parts = [...scope.querySelectorAll('[' + marker + ']')];
	return parts.length === Object.keys(want).length && parts.every(part => part.querySelector('dd')?.textContent === want[part.getAttribute(marker)]);
}`

func boardStagesCyclePage(t *testing.T) *boardBrowser {
	t.Helper()
	boardBrowserPath(t)
	eng, storage := boardStagesCycleTimeEngine(t)
	svc := api.NewService()
	svc.Ready(eng, storage)
	return openBoardBrowser(t, svc)
}

func TestBoardPageStagesSliceCardsShowCycleTime(t *testing.T) {
	page := boardStagesCyclePage(t)
	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-stage="review"] [data-cycle-slice="I1.2"][data-cycle-time="open"]')`)
	page.check(`(() => {
		const open = document.querySelector('[data-stage="review"] [data-cycle-slice="I1.2"]');
		const phase = open.querySelector('[data-cycle-phase]');
		return /^2h \d+m$/.test(open.querySelector('[data-cycle-elapsed]').textContent) && open.textContent.includes(' so far') &&
			phase.dataset.cyclePhase === 'waiting_for_reviewer' && phase.textContent === 'waiting for a reviewer' && !open.querySelector('[data-cycle-total]');
	})()`)
	page.check(`(() => {
		const unread = document.querySelector('[data-stage="test"] [data-cycle-slice="I1.3"]');
		return unread?.dataset.cycleTime === 'incomplete' && unread.textContent === 'PR cycle time incomplete: the check report could not be read' &&
			!unread.querySelector('[data-cycle-elapsed], [data-cycle-total], [data-cycle-part]');
	})()`)
	page.click(`[data-key="slice:I1.2:title"]`)
	page.waitFor(`document.querySelector('[role="dialog"] [data-slice-row="I1.1"]')`)
	page.click(`[role="dialog"] [data-slice-row="I1.1"]`)
	page.waitFor(`document.querySelector('[role="dialog"] [data-cycle-slice="I1.1"][data-cycle-time="merged"]')?.checkVisibility({visibilityProperty: true})`)
	page.check(`(() => {
		const merged = document.querySelector('[role="dialog"] [data-cycle-slice="I1.1"]');
		return merged.querySelector('[data-cycle-total]').textContent === '39m 0s' && (` + boardStagesCycleParts + `)(merged, 'data-cycle-part') &&
			!merged.querySelector('[data-cycle-elapsed]');
	})()`)
}

func TestBoardPageStagesFlowShowsCycleTimeMedians(t *testing.T) {
	page := boardStagesCyclePage(t)
	page.open("/?workstream=default&view=flow")
	page.waitFor(`document.querySelector('[data-flow-view] [data-cycle-medians="default"] [data-cycle-covered]')`)
	page.check(`(() => {
		const medians = document.querySelector('[data-cycle-medians="default"]');
		const count = name => medians.querySelector('[data-cycle-median-count="' + name + '"]')?.textContent;
		return medians.querySelector('[data-cycle-covered]').dataset.cycleCovered === '1' &&
			medians.querySelector('[data-cycle-covered]').textContent === 'Median over 1 merged PR' &&
			medians.querySelector('[data-cycle-median-total]').textContent === '39m 0s' && (` + boardStagesCycleParts + `)(medians, 'data-cycle-median-part') &&
			count('review_rounds') === '0' && count('base_conflicts') === '0' && !medians.querySelector('[data-cycle-medians-empty]');
	})()`)
}

func TestBoardPageStagesFlowCycleTimeMediansEmpty(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&view=flow")
	page.waitFor(`document.querySelector('[data-flow-view] [data-cycle-medians="default"] [data-cycle-medians-empty]')`)
	page.check(`(() => {
		const medians = document.querySelector('[data-cycle-medians="default"]');
		return medians.querySelector('[data-cycle-medians-empty]').textContent === 'No merged PR measured yet' &&
			!medians.querySelector('[data-cycle-covered], [data-cycle-median-total], [data-cycle-median-part]');
	})()`)
}

func TestBoardPageStagesDecisionOutcomes(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	tier := 1
	slices := []flow.SliceSpec{{Title: "Change", Repo: "acme/app"}}
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat"}}))
	ok(eng.StartPlan(ctx, "pat", "", "", "I1"))
	ok(eng.ProposePlan(ctx, "pat", "", "I1", slices, "merger"))
	ok(eng.ApprovePlan(ctx, "merger", "", "I1", &tier))
	ok(eng.SendBackPlan(ctx, "pat", "", "I1", "Split the change"))
	ok(eng.ProposePlan(ctx, "pat", "", "I1", slices, "merger"))
	ok(eng.ApprovePlan(ctx, "merger", "", "I1", &tier))
	var outcomes []flow.DecisionOutcome
	eng.View(func(st *flow.State) { outcomes = st.ItemView("I1").DecisionOutcomes })
	if len(outcomes) != 2 {
		t.Fatalf("decision outcomes = %+v", outcomes)
	}
	first, second := outcomes[0].Decision, outcomes[1].Decision
	ok(eng.RecordOutcomeLink(ctx, "pat", "", "I1", flow.OutcomeReversed, first, "Undone by hand"))
	key := func(ref flow.DecisionRef) string {
		return strconv.Quote(ref.AskID + ":" + strconv.FormatInt(ref.Revision, 10) + ":" + strconv.FormatInt(ref.ResolutionSeq, 10))
	}
	line := func(ref flow.DecisionRef, outcome string) string {
		return strconv.Quote("Plan approval · ask " + ref.AskID + " · revision " + strconv.FormatInt(ref.Revision, 10) + " · resolution " + strconv.FormatInt(ref.ResolutionSeq, 10) + ": " + outcome)
	}
	shows := func(scope string) string {
		return `(() => {
			const linked = document.querySelector('` + scope + ` [data-decision-outcome=' + JSON.stringify(` + key(first) + `) + ']');
			const unlinked = document.querySelector('` + scope + ` [data-decision-outcome=' + JSON.stringify(` + key(second) + `) + ']');
			if (!linked || !unlinked) return false;
			const links = [...linked.querySelectorAll('[data-outcome-link]')].map(node => [node.dataset.outcomeLink, node.dataset.outcomeSource, node.textContent].join('|'));
			return linked.dataset.outcome === 'recorded' && linked.querySelector('p').textContent === ` + line(first, "outcome recorded") + ` &&
				links.join() === 'reopened|host|Reopened · host-set,reversed|hand|Reversed · hand-recorded by pat: Undone by hand' &&
				unlinked.dataset.outcome === 'none' && unlinked.textContent === ` + line(second, "no recorded outcome") + ` &&
				!unlinked.querySelector('[data-outcome-link]');
		})()`
	}
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/items/I1?workstream=default")
	page.waitFor(`Boolean(document.querySelector('[data-key="tab:plan"]'))`)
	page.click(`[data-key="tab:plan"]`)
	page.waitFor(shows(`[data-tab-panel="plan"]`))
	page.click(`[data-key="tab:journey"]`)
	page.waitFor(shows(`[data-journey-phase="plan"] [data-journey-decisions]`))
	page.check(`document.querySelectorAll('[data-journey-decisions] [data-decision-outcome]').length === 2`)
}

func TestBoardPageStagesAsksRecordTheRecommendationResponse(t *testing.T) {
	boardBrowserPath(t)
	respond := func(b *recommendationBoard, response, reason, answer string) int64 {
		b.t.Helper()
		b.open(b.flag+".r1", "answer:"+b.flag)
		b.page.eval(`(() => {
			const select = document.querySelector('[role="dialog"] select[name="recommendation_response"]');
			select.value = ` + strconv.Quote(response) + `;
			select.dispatchEvent(new Event('change', { bubbles: true }));
		})()`)
		if reason != "" {
			b.page.waitFor(`document.querySelector('[role="dialog"] textarea[name="recommendation_response_reason"]')`)
			fillBoardAction(b.page, "recommendation_response_reason", reason)
		}
		fillWorkstreamAction(b.page, "answer:"+b.flag, "answer", answer)
		before := b.eng.LastSeq()
		b.page.click(actionSelector("answer:" + b.flag))
		return before
	}
	for _, tc := range []struct{ response, reason, answer string }{
		{flow.RecommendationEdited, "the consumers need a header row", "CSV with a header row"},
		{flow.RecommendationRejected, "", "JSON"},
	} {
		t.Run(tc.response, func(t *testing.T) {
			b := newRecommendationBoard(t, flow.RecommendationShow)
			before := respond(b, tc.response, tc.reason, tc.answer)
			b.page.waitFor(`!` + actionButton("answer:"+b.flag))
			got := b.resolution(before)
			var reason any
			if tc.reason != "" {
				reason = tc.reason
			}
			if got["answer"] != tc.answer || got["recommendation"] != b.flag+".r1" || got["recommendation_response"] != tc.response ||
				got["recommendation_response_reason"] != reason {
				t.Fatalf("resolution %v", got)
			}
		})
	}
	t.Run("a response that does not fit the answer", func(t *testing.T) {
		b := newRecommendationBoard(t, flow.RecommendationShow)
		b.page.allowErrors(browserErrorEntry{"/v1/flags/" + b.flag + "/resolve", 409})
		before := respond(b, flow.RecommendationRejected, "", "CSV")
		b.page.waitFor(`(` + actionStatus + ` ?? '').includes('takes recommendation ` + b.flag + `.r1 unchanged, so it is not rejected') && ` +
			actionStatus + `.endsWith(' Nothing changed.')`)
		b.noEventsSince(before)
	})
	t.Run("an ask without a recommendation", func(t *testing.T) {
		b := newRecommendationBoard(t, flow.RecommendationRecord)
		b.page.open("/?workstream=default")
		b.signIn()
		b.item("I1", "answer:"+b.flag)
		b.page.check(`!document.querySelector('[role="dialog"] [data-recommendation-response]') && !` + actionButton("accept:"+b.flag))
	})
}
