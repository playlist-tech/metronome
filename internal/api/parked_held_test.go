package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type parkedHeldClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *parkedHeldClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *parkedHeldClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func parkedHeldBoard(t *testing.T) (*flow.Engine, *store.Memory, string) {
	t.Helper()
	storage := store.NewMemory()
	clock := &parkedHeldClock{now: time.Now().UTC()}
	cfg := operatedConfig()
	eng, err := flow.NewEngine(t.Context(), cfg, storage, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat",
		Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app"}}}}))
	ok(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	claimed, err := eng.Claim(ctx, "laptop", "", "laptop", "", "")
	if err != nil {
		t.Fatal(err)
	}
	claim, _ := flow.ClaimFrom(claimed)
	raised, err := eng.FlagRun(ctx, "laptop", "", claim.RunID, flow.AskAnswer, "Which endpoint?", "")
	if err != nil {
		t.Fatal(err)
	}
	var flag struct {
		ID string `json:"flag_id"`
	}
	for _, event := range raised.Events {
		if event.Type == flow.EvFlagRaised {
			if err := json.Unmarshal(event.Data, &flag); err != nil {
				t.Fatal(err)
			}
		}
	}
	clock.advance(cfg.AskTimeout)
	ok(eng.Tick(ctx))
	return eng, storage, flag.ID
}

func TestBoardShowsTheParkedHeldAsk(t *testing.T) {
	eng, _, id := parkedHeldBoard(t)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/board", nil)
	request.Header.Set(api.HeaderActor, "pat")
	response := httptest.NewRecorder()
	api.Handler(eng).ServeHTTP(response, request)
	var board struct {
		Slices []struct {
			ID          string           `json:"id"`
			Status      string           `json:"status"`
			HoldsExec   bool             `json:"holds_execute"`
			HoldsReview bool             `json:"holds_review"`
			HoldAsks    []map[string]any `json:"hold_asks"`
		} `json:"slices"`
		Flags []map[string]any `json:"flags"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &board); response.Code != http.StatusOK || err != nil || len(board.Slices) != 1 {
		t.Fatal(response.Code, response.Body.String(), err)
	}
	sl := board.Slices[0]
	if sl.Status != string(flow.SliceQueued) || sl.HoldsExec || sl.HoldsReview || len(sl.HoldAsks) != 1 {
		t.Fatalf("slice = %+v", sl)
	}
	ask := sl.HoldAsks[0]
	if ask["id"] != id || ask["closed"] != false || ask["parked_at"] == nil || ask["raised_at"] == nil {
		t.Fatalf("hold ask = %v", ask)
	}
	found := false
	for _, flag := range board.Flags {
		found = found || (flag["id"] == id && flag["parked_at"] != nil && flag["closed"] == false)
	}
	if !found {
		t.Fatalf("flags = %v", board.Flags)
	}
}

func TestBoardPageParkedHeld(t *testing.T) {
	boardBrowserPath(t)
	eng, storage, id := parkedHeldBoard(t)
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")
	const card = `document.querySelector('[data-kind="slice"][data-id="I1.1"]')`
	page.waitFor(fmt.Sprintf(`%s?.textContent.includes(%q)`, card, "held: "+id+" waiting on pat for "))
	page.waitFor(fmt.Sprintf(`%s?.textContent.includes(%q)`, card, "parked after the ask timed out, held until it is answered"))
	boardRequireResult(t)(eng.ResolveFlag(t.Context(), "pat", "", id, "the v2 one"))
	page.waitFor(card + ` && !` + card + `.textContent.includes('held:')`)
}
