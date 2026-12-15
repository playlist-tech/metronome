package api_test

import (
	"net/http"
	"sync"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
)

func TestBoardPageActivityLoadingState(t *testing.T) {
	boardBrowserPath(t)
	eng, _, _ := eventsTailFixture(t, 0)
	handler := api.Handler(eng)
	var lock sync.Mutex
	hold := make(chan struct{})
	failing := true
	page := openBoardBrowser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" || !r.URL.Query().Has("tail") {
			handler.ServeHTTP(w, r)
			return
		}
		lock.Lock()
		gate, broken := hold, failing
		lock.Unlock()
		if gate != nil {
			<-gate
		}
		if broken {
			http.Error(w, "tail unavailable", http.StatusInternalServerError)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	// The tail read is held and then answered with 500; how many polls hit the
	// failing window depends on timing, so the 500 is tolerated rather than required.
	page.allowOptionalErrors(browserErrorEntry{"/v1/events", http.StatusInternalServerError})
	release := sync.OnceFunc(func() {
		lock.Lock()
		close(hold)
		hold = nil
		lock.Unlock()
	})
	t.Cleanup(release)

	page.navigate("/items/I1")
	page.waitFor(`document.querySelector('[role="dialog"]')?.textContent.includes('Example work') && !document.querySelector('[aria-label="Loading board"]')`)
	page.check(`document.querySelector('#updated').textContent === 'Loading activity…' &&
		document.querySelector('#events').textContent.includes('Loading activity…') &&
		!document.querySelector('#events').textContent.includes('No matching events') &&
		document.querySelector('[data-tab-panel="activity"]').textContent.includes('Loading activity…') &&
		!document.querySelector('[data-tab-panel="activity"]').textContent.includes('No recent events.')`)

	release()
	page.waitFor(`[...document.querySelectorAll('[role="status"]')].some(node => node.textContent.includes('Events could not be loaded (500)'))`)
	page.check(`(() => {
		const failure = [...document.querySelectorAll('[role="status"]')].find(node => node.textContent.includes('Events could not be loaded (500)')).textContent;
		const footer = document.querySelector('#events').textContent;
		const history = document.querySelector('[data-tab-panel="activity"]').textContent;
		return footer.includes(failure) && history.includes(failure) &&
			!footer.includes('No matching events') && !footer.includes('Loading activity…') &&
			!history.includes('No recent events.') && !history.includes('Loading activity…');
	})()`)

	lock.Lock()
	failing = false
	lock.Unlock()
	boardRefresh(page)
	page.waitFor(`document.querySelector('#updated').textContent.startsWith('Last updated')`)
	page.check(`!document.querySelector('#events').textContent.includes('Loading activity…') &&
		!document.querySelector('#events').textContent.includes('Events could not be loaded') &&
		!document.querySelector('[data-tab-panel="activity"]').textContent.includes('Loading activity…') &&
		!document.querySelector('[data-tab-panel="activity"]').textContent.includes('Events could not be loaded') &&
		document.querySelector('[data-history]')`)
}
