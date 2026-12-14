package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
)

func TestBoardPageLargeEventLog(t *testing.T) {
	boardBrowserPath(t)
	eng, runID, _ := eventsTailFixture(t, 1200)
	if eng.LastSeq() <= 1000 {
		t.Fatalf("expected a log of more than two event pages, got %d events", eng.LastSeq())
	}
	handler := api.Handler(eng)
	var lock sync.Mutex
	var reads []string
	hold := make(chan struct{})
	broken := true
	page := openBoardBrowser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" {
			handler.ServeHTTP(w, r)
			return
		}
		lock.Lock()
		reads = append(reads, r.URL.RawQuery)
		gate, damaged := hold, broken
		lock.Unlock()
		if gate != nil {
			<-gate
		}
		if !damaged || !r.URL.Query().Has("tail") {
			handler.ServeHTTP(w, r)
			return
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		var tail api.EventTail
		if err := json.Unmarshal(recorder.Body.Bytes(), &tail); err != nil {
			t.Error(err)
		}
		tail.Events = slices.Delete(tail.Events, 100, 101)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(tail); err != nil {
			t.Error(err)
		}
	}))
	release := sync.OnceFunc(func() {
		lock.Lock()
		close(hold)
		hold = nil
		lock.Unlock()
	})
	t.Cleanup(release)
	readsSoFar := func() []string {
		lock.Lock()
		defer lock.Unlock()
		return slices.Clone(reads)
	}

	page.navigate("/?workstream=default")
	page.waitFor(`document.querySelector('[data-id="I1.1"]') && !document.querySelector('[aria-label="Loading board"]')`)
	page.check(`document.querySelector('#updated').textContent === 'Loading activity…' &&
		document.querySelector('.last-activity')?.textContent === 'Loading activity…'`)
	if got := readsSoFar(); !slices.Equal(got, []string{"tail=300"}) {
		t.Fatalf("first paint must not wait on the event read, and must request only the tail: %v", got)
	}
	release()
	page.waitFor(`[...document.querySelectorAll('[role="status"]')].some(node => node.textContent.includes('Event sequence changed'))`)
	page.check(`document.querySelector('#updated').textContent === 'Loading activity…' &&
		document.querySelector('.last-activity')?.textContent === 'Loading activity…'`)

	lock.Lock()
	broken = false
	reads = nil
	lock.Unlock()
	boardRefresh(page)
	page.waitFor(`document.querySelector('#updated').textContent.startsWith('Last updated')`)
	if got := readsSoFar(); !slices.Equal(got, []string{"tail=300"}) {
		t.Fatalf("expected one bounded tail read regardless of log size, got %v", got)
	}
	page.check(`document.querySelector('.last-activity')?.textContent.includes(` + strconv.Quote(runID+" was dropped") + `) &&
		![...document.querySelectorAll('[role="status"]')].some(node => node.textContent.includes('Event sequence changed'))`)
	page.eval(`document.querySelector('[data-key="events:toggle"]').click(); true`)
	page.waitFor(`document.querySelector('#events-list li')`)
	page.check(`(() => {
		const caption = document.querySelector('#activity-title').nextElementSibling.textContent;
		const rows = [...document.querySelectorAll('#events-list li')].map(row => row.textContent);
		return caption === 'default · 300 events' && rows.length === 30 && rows[0].includes(` + strconv.Quote(runID+" was dropped") + `) &&
			rows[1].includes('pat answered') && !document.querySelector('#events-list').textContent.includes('could not be placed');
	})()`)

	expected := page.eval(`(async () => {
		const events = [];
		for (let after = 0; ; ) {
			const page = await (await fetch('/v1/events?after=' + after + '&limit=500')).json();
			events.push(...page);
			if (page.length < 500) break;
			after = page[page.length - 1].seq;
		}
		return JSON.stringify(events.slice(-300).map(event => event.id));
	})()`)
	shown := page.eval(`(async () => JSON.stringify((await (await fetch('/v1/events?tail=300')).json()).events.map(event => event.id)))()`)
	if string(expected) != string(shown) {
		t.Fatalf("tail read differs from the last 300 events of a serial full read")
	}

	ok := boardRequireResult(t)
	ok(eng.SetOwner(t.Context(), "operator", "", "I2", "sam"))
	lock.Lock()
	reads = nil
	lock.Unlock()
	boardRefresh(page)
	page.waitFor(`document.querySelector('.last-activity')?.textContent.includes('to sam')`)
	got := readsSoFar()
	if len(got) != 2 || got[0] != "after="+strconv.FormatInt(eng.LastSeq()-2, 10)+"&limit=1" || got[1] != "after="+strconv.FormatInt(eng.LastSeq()-1, 10)+"&limit=500" {
		t.Fatalf("expected an anchor check and one incremental page after the tail, got %v", got)
	}
}

// eventTailFromPages answers tail reads for a fake event feed that only serves after/limit pages.
func eventTailFromPages(t *testing.T, feed http.Handler) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" || !r.URL.Query().Has("tail") {
			feed.ServeHTTP(w, r)
			return
		}
		limit, err := strconv.Atoi(r.URL.Query().Get("tail"))
		if err != nil || limit < 1 {
			t.Errorf("unexpected tail read: %s", r.URL)
			http.Error(w, "bad tail", http.StatusBadRequest)
			return
		}
		type entry struct {
			raw json.RawMessage
			seq int64
			typ string
			ref eventRefs
		}
		var log []entry
		for after := int64(0); ; {
			page := httptest.NewRequestWithContext(r.Context(), http.MethodGet, "/v1/events?after="+strconv.FormatInt(after, 10)+"&limit=500", nil)
			page.Header = r.Header.Clone()
			recorder := httptest.NewRecorder()
			feed.ServeHTTP(recorder, page)
			if recorder.Code != http.StatusOK {
				w.WriteHeader(recorder.Code)
				_, _ = w.Write(recorder.Body.Bytes())
				return
			}
			var events []json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &events); err != nil {
				t.Errorf("fake event page: %v", err)
				http.Error(w, "bad page", http.StatusInternalServerError)
				return
			}
			for _, raw := range events {
				var event struct {
					Seq  int64     `json:"seq"`
					Type string    `json:"type"`
					Data eventRefs `json:"data"`
				}
				_ = json.Unmarshal(raw, &event)
				log = append(log, entry{raw, event.Seq, event.Type, event.Data})
			}
			if len(events) < 500 {
				break
			}
			after = log[len(log)-1].seq
		}
		start := max(len(log)-limit, 0)
		runs, flags := map[string]bool{}, map[string]bool{}
		for _, event := range log[start:] {
			runs[event.ref.RunID], flags[event.ref.FlagID] = true, true
		}
		context := []json.RawMessage{}
		for _, event := range log[:start] {
			claim := event.typ == "slice_claimed" || event.typ == "plan_claimed" || event.typ == "release_claimed"
			if claim && event.ref.RunID != "" && runs[event.ref.RunID] || event.typ == "flag_raised" && event.ref.FlagID != "" && flags[event.ref.FlagID] {
				context = append(context, event.raw)
			}
		}
		events := []json.RawMessage{}
		for _, event := range log[start:] {
			events = append(events, event.raw)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"events": events, "context": context, "truncated": start > 0}); err != nil {
			t.Error(err)
		}
	})
}

type eventRefs struct {
	RunID  string `json:"run_id"`
	FlagID string `json:"flag_id"`
}
