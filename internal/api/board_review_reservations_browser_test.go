package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func boardLiveSnapshotServer(t *testing.T, current func() api.Board) http.Handler {
	t.Helper()
	eng, storage := boardEngine(t)
	svc := api.NewService()
	svc.Ready(eng, storage)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveEmptyFinished(t, w, r) {
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/board" {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(current()); err != nil {
				t.Error(err)
			}
			return
		}
		svc.ServeHTTP(w, r)
	})
}

func reservationBoard(limits map[string]int, slices ...flow.Slice) api.Board {
	snapshot := api.Board{Slices: slices}
	usage := make(map[string]flow.StageUsage)
	for _, slice := range slices {
		stream := slice.Workstream
		used := usage[stream]
		if slice.HoldsExecute {
			used.Execute++
		}
		if slice.HoldsReview {
			used.Review++
		}
		usage[stream] = used
		snapshot.Items = append(snapshot.Items, flow.Item{ID: slice.ItemID, Workstream: stream, Status: flow.ItemExecuting,
			Ref: "EX-" + slice.ItemID[1:], Title: "Item " + slice.ItemID})
	}
	for name, limit := range limits {
		snapshot.Workstreams = append(snapshot.Workstreams, flow.WorkstreamView{Name: name,
			Limits: flow.StageLimits{Execute: 5, Review: limit, Release: 2}, Usage: usage[name]})
	}
	return snapshot
}

func TestBoardPageReviewShowsReservationsFromExecuteAndTest(t *testing.T) {
	snapshot := reservationBoard(map[string]int{"mixed": 8, "building": 8, "tested": 8},
		flow.Slice{ID: "I1.1", ItemID: "I1", Workstream: "mixed", Title: "Running", Status: flow.SliceRunning, HoldsExecute: true, HoldsReview: true},
		flow.Slice{ID: "I2.1", ItemID: "I2", Workstream: "mixed", Title: "Submitted", Status: flow.SliceSubmitted, HoldsExecute: true, HoldsReview: true},
		flow.Slice{ID: "I3.1", ItemID: "I3", Workstream: "mixed", Title: "In review", Status: flow.SliceInReview, HoldsReview: true},
		flow.Slice{ID: "I4.1", ItemID: "I4", Workstream: "mixed", Title: "Approved", Status: flow.SliceApproved},
		flow.Slice{ID: "I5.1", ItemID: "I5", Workstream: "building", Title: "Running", Status: flow.SliceRunning, HoldsExecute: true, HoldsReview: true},
		flow.Slice{ID: "I6.1", ItemID: "I6", Workstream: "tested", Title: "Open PR", Status: flow.SlicePROpen, HoldsExecute: true, HoldsReview: true},
		flow.Slice{ID: "I6.2", ItemID: "I6", Workstream: "tested", Title: "In review", Status: flow.SliceInReview, HoldsReview: true},
	)
	page := openBoardBrowser(t, boardSnapshotServer(t, nil, snapshot))
	page.open("/?workstream=mixed&open=execute%2Creview")
	page.waitFor(`location.search === '?workstream=mixed'`)
	page.reducedMotion(true)
	text := func(selector string) string {
		return fmt.Sprintf(`document.querySelector(%q)?.textContent`, selector)
	}
	page.waitFor(text(`[data-stage="review"] [data-capacity]`) + ` === '3/8' && ` +
		text(`[data-stage="review"] [data-slot-holders] button[aria-expanded]`) + ` === '1 in review · 2 reserved by Execute and Test'`)
	page.check(text(`[data-stage="execute"] [data-capacity]`) + ` === '2/5' && ` +
		text(`[data-stage="execute"] [data-slot-holders] button[aria-expanded]`) + ` === 'Slot holders: 1 here, 1 in Test' && ` +
		`!document.querySelector('[data-stage="review"] [data-id="I4.1"]')?.closest('[data-slot-holders]') && !!document.querySelector('[data-stage="review"] [data-id="I4.1"]')`)
	page.click(`[data-stage="review"] [data-slot-holders] button[aria-expanded]`)
	page.waitFor(`document.querySelectorAll('[data-stage="review"] [data-slot-holders] li').length === 3 &&
		Array.from(document.querySelectorAll('[data-stage="review"] [data-slot-holders] li')).map(li => li.textContent).join('|') ===
		'I1.1 · Running · EX-1 · in Execute|I2.1 · Submitted · EX-2 · in Test|I3.1 · In review · EX-3 · here'`)

	boardSetView(page, "/?workstream=building&open=execute%2Creview")
	page.waitFor(text(`[data-stage="review"] [data-slot-holders] button[aria-expanded]`) + ` === '0 in review · 1 reserved by Execute'`)
	boardSetView(page, "/?workstream=tested&open=execute%2Creview")
	page.waitFor(text(`[data-stage="review"] [data-slot-holders] button[aria-expanded]`) + ` === '1 in review · 1 reserved by Test'`)
}

func TestBoardPageExecuteWarnsWhenReviewIsFull(t *testing.T) {
	var mu sync.Mutex
	approved := false
	current := func() api.Board {
		mu.Lock()
		defer mu.Unlock()
		second := flow.Slice{ID: "I2.1", ItemID: "I2", Workstream: "full", Title: "Waiting for review", Status: flow.SliceInReview, HoldsReview: true}
		if approved {
			second.Status = flow.SliceApproved
			second.HoldsReview = false
		}
		return reservationBoard(map[string]int{"full": 2, "over": 1, "room": 3, "zero": 0},
			flow.Slice{ID: "I1.1", ItemID: "I1", Workstream: "full", Title: "Running", Status: flow.SliceRunning, HoldsExecute: true, HoldsReview: true},
			second,
			flow.Slice{ID: "I3.1", ItemID: "I3", Workstream: "over", Title: "Running", Status: flow.SliceRunning, HoldsExecute: true, HoldsReview: true},
			flow.Slice{ID: "I4.1", ItemID: "I4", Workstream: "over", Title: "In review", Status: flow.SliceInReview, HoldsReview: true},
			flow.Slice{ID: "I5.1", ItemID: "I5", Workstream: "room", Title: "Running", Status: flow.SliceRunning, HoldsExecute: true, HoldsReview: true},
			flow.Slice{ID: "I6.1", ItemID: "I6", Workstream: "room", Title: "In review", Status: flow.SliceInReview, HoldsReview: true},
			flow.Slice{ID: "I7.1", ItemID: "I7", Workstream: "zero", Title: "Running", Status: flow.SliceRunning, HoldsExecute: true},
		)
	}
	page := openBoardBrowser(t, boardLiveSnapshotServer(t, current))
	page.open("/?workstream=full&open=execute%2Creview")
	page.waitFor(`location.search === '?workstream=full'`)
	page.reducedMotion(true)
	const warning = `[data-stage="execute"] [data-execute-warning]`
	page.waitFor(fmt.Sprintf(`document.querySelector(%q)?.textContent === 'Not claiming: Review is full (2/2). New work starts when a PR is approved.'`, warning))
	page.check(`!document.querySelector('[data-stage="review"] [data-execute-warning]') && document.querySelectorAll('[data-execute-warning]').length === 1 &&
		document.querySelector('[data-stage="execute"] [data-slot-holders] button[aria-expanded]').textContent === 'Slot holders: 1 here'`)

	mu.Lock()
	approved = true
	mu.Unlock()
	boardRefresh(page)
	page.waitFor(fmt.Sprintf(`!document.querySelector(%q) && document.querySelector('[data-stage="review"] [data-capacity]').textContent === '1/2'`, warning))

	boardSetView(page, "/?workstream=over&open=execute%2Creview")
	page.waitFor(fmt.Sprintf(`document.querySelector(%q)?.textContent === 'Not claiming: Review is full (2/1). New work starts when a PR is approved.'`, warning))
	boardSetView(page, "/?workstream=room&open=execute%2Creview")
	page.waitFor(`document.querySelector('[data-stage="review"] [data-capacity]')?.textContent === '2/3'`)
	page.check(`!document.querySelector('[data-execute-warning]')`)
	boardSetView(page, "/?workstream=zero&open=execute%2Creview")
	page.waitFor(`document.querySelector('[data-stage="review"] [data-capacity]')?.textContent === '0/0 · No capacity'`)
	page.check(fmt.Sprintf(`document.querySelector(%q)?.textContent === 'Not claiming: Review has no capacity (limit 0).' && !document.body.textContent.includes('New work starts when a PR is approved')`, warning))
}

func TestBoardPageSyntheticReservationsCountedFromHolders(t *testing.T) {
	page := boardStagesPage(t)
	page.open("/?workstream=default&fill=1&open=execute%2Creview")
	page.waitFor(`document.querySelector('[data-synthetic-label]') && location.search === '?workstream=default&fill=1'`)
	page.reducedMotion(true)
	text := func(selector string) string {
		return fmt.Sprintf(`document.querySelector(%q)?.textContent`, selector)
	}
	page.waitFor(text(`[data-stage="execute"] [data-capacity]`) + ` === '10/5 · Over limit' && ` +
		text(`[data-stage="review"] [data-capacity]`) + ` === '14/8 · Over limit'`)
	page.check(text(`[data-stage="execute"] [data-slot-holders] button[aria-expanded]`) + ` === 'Slot holders: 6 here, 4 in Test' && ` +
		text(`[data-stage="review"] [data-slot-holders] button[aria-expanded]`) + ` === '4 in review · 10 reserved by Execute and Test' && ` +
		text(`[data-stage="execute"] [data-execute-warning]`) + ` === 'Not claiming: Review is full (14/8). New work starts when a PR is approved.'`)
	page.click(`[data-stage="review"] [data-slot-holders] button[aria-expanded]`)
	page.click(`[data-stage="execute"] [data-slot-holders] button[aria-expanded]`)
	page.waitFor(`document.querySelectorAll('[data-stage="review"] [data-slot-holders] li').length === 14 &&
		document.querySelectorAll('[data-stage="execute"] [data-slot-holders] li').length === 10`)
}
