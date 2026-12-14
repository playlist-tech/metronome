package api_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

const (
	groupsSummary = `document.querySelector('[data-groups-summary]')`
	groupsDialog  = `document.querySelector('[data-dialog="groups"] [role="dialog"]')`
	groupsClosed  = `!document.querySelector('[data-dialog="groups"]')`
	groupsLabel   = groupsSummary + `?.querySelector('[data-groups-label]')?.textContent`
	groupsStatus  = `document.querySelector('[data-dialog="groups"] [data-workstream-status]')?.textContent`
	groupsEditing = `document.querySelector('[data-dialog="groups"] :is(input, [data-group-remove], [data-action])')`
)

func railGroup(name string) string {
	return `document.querySelector('#rail [data-key=` + strconv.Quote("group:"+name) + `]')`
}

func groupRow(name string) string {
	return `document.querySelector('[data-dialog="groups"] [data-group=` + strconv.Quote(name) + `]')`
}

func openGroups(page *boardBrowser) {
	page.t.Helper()
	page.click(`[data-groups-summary]`)
	page.waitFor(groupsDialog)
}

func closeGroups(page *boardBrowser) {
	page.t.Helper()
	page.key("Escape")
	page.waitFor(groupsClosed)
}

func groupsFixture(t *testing.T) *boardSessionBrowser {
	t.Helper()
	fixture := newBoardSessionBrowser(t, true, false, func(cfg *flow.Config) { cfg.SignIn = true; cfg.Operators = append(cfg.Operators, "planner") })
	ok := boardRequireResult(t)
	ok(fixture.eng.CreateWorkstream(t.Context(), "pat", "", "other", flow.PartialLimits{}))
	ok(fixture.eng.SetWorkstreamGroups(t.Context(), "operator", "", "other", []string{"platform"}))
	return fixture
}

func addGroup(page *boardBrowser, name string) {
	page.t.Helper()
	fillWorkstreamAction(page, "set-groups", "group", name)
	page.click(actionSelector("set-groups"))
}

func TestBoardPageGroupsOwnerAddsAndRemoves(t *testing.T) {
	boardBrowserPath(t)
	fixture := groupsFixture(t)
	page := fixture.page
	page.open("/?workstream=default")
	fixture.signIn()
	page.waitFor(groupsLabel + ` === 'Groups: none' && ` + groupsSummary + `.getAttribute('aria-label') === 'Manage groups: none'`)
	page.check(`!document.querySelector('[data-key="header-group:platform"]')`)
	openGroups(page)
	page.check(`document.querySelector('[data-groups-empty]') && ` + actionButton("set-groups") + `.disabled`)

	before := fixture.eng.LastSeq()
	addGroup(page, "platform")
	page.waitFor(groupRow("platform") + ` && ` + groupsLabel + ` === 'Groups: platform' && ` + toastText + ` === 'Added default to platform.'`)
	page.waitFor(`document.querySelector('[data-key="header-group:platform"]') && ` + railGroup("platform"))
	events := fixture.eng.EventsAfter(before, 0)
	if len(events) != 1 || events[0].Type != flow.EvWorkstreamGroupsSet || events[0].Actor != "pat" {
		t.Fatalf("events after add: %+v", events)
	}
	page.check(`!document.querySelector('[data-dialog="groups"] [data-groups-empty]')`)

	before = fixture.eng.LastSeq()
	page.click(`[data-group-remove="platform"]`)
	page.waitFor(`!` + groupRow("platform") + ` && ` + groupsLabel + ` === 'Groups: none' && ` + toastText + ` === 'Removed default from platform.'`)
	page.waitFor(`!document.querySelector('[data-key="header-group:platform"]')`)
	events = fixture.eng.EventsAfter(before, 0)
	if len(events) != 1 || events[0].Type != flow.EvWorkstreamGroupsSet {
		t.Fatalf("events after remove: %+v", events)
	}
	closeGroups(page)
}

func TestBoardPageGroupsNewGroupName(t *testing.T) {
	boardBrowserPath(t)
	fixture := groupsFixture(t)
	page := fixture.page
	page.open("/?workstream=default")
	fixture.signIn()
	page.waitFor(groupsLabel + ` === 'Groups: none'`)
	openGroups(page)
	addGroup(page, "Fresh-Team")
	page.waitFor(groupRow("fresh-team") + ` && ` + groupsLabel + ` === 'Groups: fresh-team'`)
	page.waitFor(railGroup("fresh-team") + ` && ` + railGroup("platform"))
	var got []string
	fixture.eng.View(func(s *flow.State) { got = s.Workstreams["default"].Groups })
	if len(got) != 1 || got[0] != "fresh-team" {
		t.Fatalf("groups = %v", got)
	}
	addGroup(page, "platform")
	page.waitFor(groupRow("platform") + ` && ` + groupRow("fresh-team") + ` && ` + groupsLabel + ` === 'Groups: fresh-team, platform'`)
}

func TestBoardPageGroupsCollaboratorReadOnly(t *testing.T) {
	boardBrowserPath(t)
	fixture := groupsFixture(t)
	ok := boardRequireResult(t)
	ok(fixture.eng.AddCollaborator(t.Context(), "operator", "", "default", "sam"))
	ok(fixture.eng.SetWorkstreamGroups(t.Context(), "operator", "", "default", []string{"platform"}))
	page := fixture.page
	page.open("/?workstream=default")
	fixture.issue("sam", time.Now().Add(time.Hour))
	fixture.signIn()
	page.waitFor(sessionUI + `?.textContent === 'Signed in as sam' && ` + groupsSummary + `?.getAttribute('aria-label') === 'View groups: platform'`)
	openGroups(page)
	page.check(groupRow("platform") + ` && !` + groupsEditing)
	closeGroups(page)
}

func TestBoardPageGroupsRefusedChange(t *testing.T) {
	boardBrowserPath(t)
	fixture := groupsFixture(t)
	page := fixture.page
	page.open("/?workstream=default")
	fixture.signIn()
	page.waitFor(groupsLabel + ` === 'Groups: none'`)
	openGroups(page)
	before := fixture.eng.LastSeq()
	page.allowErrors(browserErrorEntry{"/v1/workstreams/default/groups", 400})
	addGroup(page, "Not A Group!")
	page.waitFor(`(` + groupsStatus + `)?.length > 0 && document.querySelector('[data-dialog="groups"] [data-workstream-status]').getAttribute('aria-live') === 'polite'`)
	page.check(`!` + groupRow("not a group!") + ` && ` + groupsLabel + ` === 'Groups: none' && !` + toastText)
	if events := fixture.eng.EventsAfter(before, 0); len(events) != 0 {
		t.Fatalf("refused change wrote events: %+v", events)
	}
}

func TestBoardPageGroupsQuickEditsKeepEachOther(t *testing.T) {
	boardBrowserPath(t)
	fixture := groupsFixture(t)
	page := fixture.page
	page.open("/?workstream=default")
	fixture.signIn()
	page.waitFor(groupsLabel + ` === 'Groups: none'`)
	openGroups(page)
	// Hold board reads so the second edit is made before the first one's refresh reaches the dialog.
	page.eval(`(() => {
		window.heldReads = [];
		const fetch = window.fetch;
		window.unholdReads = () => { window.fetch = fetch; window.heldReads.forEach(release => release()); window.heldReads = []; };
		window.fetch = (url, options) => {
			const path = String(url);
			if (path !== '/v1/board' && !path.startsWith('/v1/events')) return fetch(url, options);
			return new Promise(resolve => window.heldReads.push(() => resolve(fetch(url, options))));
		};
		return true;
	})()`)
	addGroup(page, "alpha")
	page.waitFor(toastText + ` === 'Added default to alpha.' && !` + actionButton("set-groups") + `.getAttribute('aria-disabled')`)
	page.check(groupsLabel + ` === 'Groups: none'`)
	addGroup(page, "beta")
	page.waitFor(toastText + ` === 'Added default to beta.'`)
	var got []string
	fixture.eng.View(func(s *flow.State) { got = s.Workstreams["default"].Groups })
	if len(got) != 2 || got[0] != "alpha" || got[1] != "beta" {
		t.Fatalf("groups after two quick adds = %v", got)
	}
	page.eval(`(() => { window.unholdReads(); return true; })()`)
	page.waitFor(groupRow("alpha") + ` && ` + groupRow("beta") + ` && ` + groupsLabel + ` === 'Groups: alpha, beta'`)
}

func TestBoardPageGroupsStaleRefreshKeepsLastSave(t *testing.T) {
	boardBrowserPath(t)
	fixture := groupsFixture(t)
	page := fixture.page
	page.open("/?workstream=default")
	fixture.signIn()
	page.waitFor(groupsLabel + ` === 'Groups: none'`)
	openGroups(page)
	// Board reads queue until readHeld() sends them; their responses then wait until deliverReads() hands them to the page.
	page.eval(`(() => {
		window.queuedReads = [];
		window.sentReads = [];
		const fetch = window.fetch;
		window.readHeld = () => { const queued = window.queuedReads; window.queuedReads = [];
			queued.forEach(read => fetch(read.url, read.options).then(response => window.sentReads.push(() => read.resolve(response)), read.reject)); return queued.length; };
		window.deliverReads = () => { const sent = window.sentReads; window.sentReads = []; sent.forEach(deliver => deliver()); return sent.length; };
		window.unholdReads = () => { window.fetch = fetch; window.deliverReads();
			window.queuedReads.forEach(read => fetch(read.url, read.options).then(read.resolve, read.reject)); window.queuedReads = []; };
		window.fetch = (url, options) => {
			if (String(url) !== '/v1/board') return fetch(url, options);
			return new Promise((resolve, reject) => window.queuedReads.push({ url, options, resolve, reject }));
		};
		return true;
	})()`)
	addGroup(page, "alpha")
	page.waitFor(toastText + ` === 'Added default to alpha.' && !` + actionButton("set-groups") + `.getAttribute('aria-disabled') && window.queuedReads.length > 0`)
	page.eval(`window.readHeld()`)
	page.waitFor(`window.sentReads.length > 0`)
	addGroup(page, "beta")
	page.waitFor(toastText + ` === 'Added default to beta.' && !` + actionButton("set-groups") + `.getAttribute('aria-disabled')`)
	page.eval(`window.deliverReads()`)
	page.waitFor(groupsLabel + ` === 'Groups: alpha'`)
	addGroup(page, "gamma")
	page.waitFor(toastText + ` === 'Added default to gamma.'`)
	var got []string
	fixture.eng.View(func(s *flow.State) { got = s.Workstreams["default"].Groups })
	if len(got) != 3 || got[0] != "alpha" || got[1] != "beta" || got[2] != "gamma" {
		t.Fatalf("groups after a stale refresh between edits = %v", got)
	}
	page.eval(`(() => { window.unholdReads(); return true; })()`)
	page.waitFor(groupsLabel + ` === 'Groups: alpha, beta, gamma'`)
}

func TestBoardPageGroupsNewerRefreshReplacesLastSave(t *testing.T) {
	boardBrowserPath(t)
	fixture := groupsFixture(t)
	page := fixture.page
	page.open("/?workstream=default")
	fixture.signIn()
	page.waitFor(groupsLabel + ` === 'Groups: none'`)
	openGroups(page)
	addGroup(page, "alpha")
	page.waitFor(toastText + ` === 'Added default to alpha.' && ` + groupsLabel + ` === 'Groups: alpha'`)
	boardRequireResult(t)(fixture.eng.SetWorkstreamGroups(t.Context(), "operator", "", "default", []string{"alpha", "ops"}))
	page.waitFor(groupRow("ops") + ` && ` + groupsLabel + ` === 'Groups: alpha, ops'`)
	addGroup(page, "beta")
	page.waitFor(toastText + ` === 'Added default to beta.'`)
	var got []string
	fixture.eng.View(func(s *flow.State) { got = s.Workstreams["default"].Groups })
	if len(got) != 3 || got[0] != "alpha" || got[1] != "beta" || got[2] != "ops" {
		t.Fatalf("groups after another person's change = %v", got)
	}
}
