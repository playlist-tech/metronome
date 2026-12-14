package api_test

import "testing"

const boardMonitorsIntro = "A monitor keeps watching one part of your system and adds what it finds to Backlog, so problems are ranked alongside planned work."

const boardMonitorsClosedWithFocus = `!document.querySelector('[role="dialog"]') && document.activeElement?.dataset.key === 'monitors-toggle' &&
	document.querySelector('[data-key="monitors-toggle"]').getAttribute('aria-expanded') === 'false'`

func (b *boardBrowser) clickAt(x, y float64) {
	b.t.Helper()
	params := map[string]any{"x": x, "y": y, "button": "left", "clickCount": 1, "type": "mousePressed"}
	b.call("Input.dispatchMouseEvent", params, true)
	params["type"] = "mouseReleased"
	b.call("Input.dispatchMouseEvent", params, true)
}

func (b *boardBrowser) pressEnter() {
	b.t.Helper()
	params := map[string]any{"type": "keyDown", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r"}
	b.call("Input.dispatchKeyEvent", params, true)
	params = map[string]any{"type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13}
	b.call("Input.dispatchKeyEvent", params, true)
}

func TestBoardPageMonitorsEmptyDialog(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&monitors=open")
	page.waitFor(`document.querySelector('[data-key="monitors-toggle"]')`)
	page.check(`(() => {
		const button = document.querySelector('[data-key="monitors-toggle"]');
		const style = getComputedStyle(button);
		return button.textContent.trim() === 'Monitors' && button.hasAttribute('data-empty') && style.borderTopStyle === 'dashed' &&
			button.getAttribute('aria-haspopup') === 'dialog' && !document.querySelector('[data-monitors] .MuiChip-root');
	})()`)
	page.check(`!document.querySelector('[role="dialog"]') && ` + boardStagesSaved("default", `{}`))
	page.focus(`[data-key="monitors-toggle"]`)
	page.pressEnter()
	page.waitFor(`document.querySelector('[role="dialog"] [data-monitors-dialog="empty"]')`)
	page.check(`(() => {
		const dialog = document.querySelector('[role="dialog"]');
		const sections = [...dialog.querySelectorAll('[data-monitors-section]')];
		const items = name => [...dialog.querySelectorAll('[data-monitors-section="' + name + '"] li')].map(node => node.textContent);
		const ideas = items('ideas');
		const not = items('not');
		const add = dialog.querySelector('[data-monitors-section="add"]');
		const link = add.querySelector('a[data-key="monitors-doc"]');
		return document.getElementById('monitors-title').textContent === 'Monitors' &&
			dialog.querySelector('[data-monitors-intro]').textContent.trim() === ` + "`" + boardMonitorsIntro + "`" + ` &&
			sections.map(node => node.querySelector('h3').textContent).join('|') === 'Ideas|What a monitor is not|Add a monitor' &&
			ideas.length === 5 && ['Error budget: ', 'Dependency drift: ', 'Flaky tests: ', 'Support inbox: ', 'Release hypotheses: '].every((term, index) => ideas[index].startsWith(term)) &&
			not.length === 4 && not[0].startsWith('Not a replacement for your observability') && not[0].includes('Backlog') && !/paging or alerting/i.test(dialog.textContent) && not[1].includes('intake source') &&
			not[2].includes('dispatchers and runners') && not[3].includes('while Backlog is full, a new finding opens no item') &&
			add.textContent.includes('{"findings":[…]}') &&
			add.querySelector('[data-monitors-command]').textContent.trim() === 'metronome source add WORKSTREAM NAME --command REGISTRY_NAME --every 15m --watch-component COMPONENT --watch-dedupe-key KEY --watch-owner OWNER' &&
			add.textContent.includes('within the watch window') && link.href.endsWith('/docs/intake.md#watcher-sources') &&
			!dialog.querySelector('[data-monitor]');
	})()`)
	page.key("Escape")
	page.waitFor(boardMonitorsClosedWithFocus)
	page.check(boardStagesSaved("default", `{}`))
}

func TestBoardPageMonitorsListDialog(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-key="monitors-toggle"]')`)
	page.check(`(() => {
		const button = document.querySelector('[data-key="monitors-toggle"]');
		const chips = [...document.querySelectorAll('[data-monitors] .MuiChip-label')].map(node => node.textContent);
		return button.textContent.trim() === 'Monitors 5 · 2 need attention' && !button.hasAttribute('data-empty') &&
			getComputedStyle(button).borderTopStyle !== 'dashed' && chips.join() === 'Error budget,Dependency drift,Flaky tests,Support inbox,Release hypotheses';
	})()`)
	page.click(`[data-key="monitors-toggle"]`)
	page.waitFor(`document.querySelector('[role="dialog"] [data-monitors-dialog="list"]')`)
	page.check(`(() => {
		const dialog = document.querySelector('[role="dialog"]');
		const monitors = [...dialog.querySelectorAll('[data-monitor]')];
		const first = monitors[0].textContent;
		const add = dialog.querySelector('[data-monitors-section="add"]');
		return dialog.querySelector('[data-monitors-intro]').textContent.trim() === ` + "`" + boardMonitorsIntro + "`" + ` &&
			monitors.map(node => node.querySelector('.MuiChip-label').textContent).join() === 'healthy,alerting,healthy,healthy,failing' &&
			first.startsWith('Error budget') && first.includes('API error rate against the budget') && first.includes('every 5 minutes') &&
			first.includes('Last run 2 minutes ago') && first.includes('0 findings in Backlog') &&
			first.includes('Notifies: chat → #reliability on a new cluster or tier escalation') && monitors[1].textContent.includes('Notifies: nobody') &&
			monitors.every(node => node.textContent.includes('in Backlog') && !/person/i.test(node.textContent)) &&
			[...dialog.querySelectorAll('[data-monitors-section]')].map(node => node.dataset.monitorsSection).join() === 'add' &&
			(monitors[monitors.length - 1].compareDocumentPosition(add) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
			add.querySelector('h3').textContent === 'Add a monitor' &&
			!document.querySelector('[data-monitor-panel]');
	})()`)
	page.check(`document.querySelectorAll('[data-monitors] .MuiChip-root').length === 5`)
	page.click(`[data-key="monitors-close"]`)
	page.waitFor(boardMonitorsClosedWithFocus)
	page.click(`[data-key="monitors-toggle"]`)
	page.waitFor(`document.querySelector('[role="dialog"] [data-monitor]')`)
	page.clickAt(4, 4)
	page.waitFor(boardMonitorsClosedWithFocus)
	page.check(boardStagesSaved("default", `{}`) + ` && ` + boardStagesNoDisplayInURL)
}

func TestBoardPageMonitorsSavedOpenChoiceIgnored(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1")
	page.check(`(localStorage.setItem('metronome.board.default', '{"monitors":"open"}'), true)`)
	page.open("/?workstream=default&fill=1")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && document.querySelector('[data-key="monitors-toggle"]')`)
	page.check(`!document.querySelector('[role="dialog"]') && document.querySelector('[data-key="monitors-toggle"]').getAttribute('aria-expanded') === 'false'`)
	page.click(`[data-key="density-toggle"]`)
	page.waitFor(boardStagesSaved("default", `{"density":"compact"}`))
}
