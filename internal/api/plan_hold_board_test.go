package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func planHoldBoard(t *testing.T, heldFor time.Duration) (*flow.Engine, *store.Memory) {
	t.Helper()
	storage := store.NewMemory()
	clock := &parkedHeldClock{now: time.Now().UTC().Add(-heldFor)}
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), storage, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat"}}))
	ok(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	for range flow.InvalidPlanHoldThreshold {
		result, err := eng.ClaimPlan(ctx, "planner", "", "laptop", "", "I1")
		if err != nil {
			t.Fatal(err)
		}
		claim, _ := flow.PlanClaimFrom(result)
		if _, err := eng.ProposeRunPlan(ctx, "planner", "", claim.RunID, "I1", []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app", AfterItems: []string{"EX-9"}}}, nil); flow.CodeOf(err) != flow.CodeInvalid {
			t.Fatalf("invalid plan = %v", err)
		}
		ok(eng.ReleaseRun(ctx, "planner", "", claim.RunID))
	}
	clock.advance(heldFor)
	return eng, storage
}

func heldBoardItem(t *testing.T, eng *flow.Engine) (flow.PlanHold, []map[string]any) {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/board", nil)
	request.Header.Set(api.HeaderActor, "pat")
	response := httptest.NewRecorder()
	api.Handler(eng).ServeHTTP(response, request)
	var board struct {
		Items []struct {
			ID       string         `json:"id"`
			Status   string         `json:"status"`
			PlanHold *flow.PlanHold `json:"plan_hold"`
		} `json:"items"`
		Flags []map[string]any `json:"flags"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &board); response.Code != http.StatusOK || err != nil || len(board.Items) != 1 {
		t.Fatal(response.Code, response.Body.String(), err)
	}
	it := board.Items[0]
	if it.Status != string(flow.ItemPlanning) || it.PlanHold == nil {
		t.Fatalf("board item = %+v", it)
	}
	return *it.PlanHold, board.Flags
}

func TestBoardShowsTheHeldPlanningItem(t *testing.T) {
	eng, _ := planHoldBoard(t, 0)
	hold, flags := heldBoardItem(t, eng)
	if hold.FlagID == "" || hold.RunID == "" || hold.Message == "" || hold.At.IsZero() {
		t.Fatalf("plan_hold = %+v", hold)
	}
	var ask map[string]any
	for _, flag := range flags {
		if flag["id"] == hold.FlagID {
			ask = flag
		}
	}
	if ask == nil || ask["plan_hold"] != true || ask["closed"] != false || ask["owner"] != "pat" || ask["raised_at"] == nil {
		t.Fatalf("hold ask on the board = %v (flags %v)", ask, flags)
	}
}

func TestBoardPagePlanHold(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := planHoldBoard(t, 90*time.Minute)
	hold, _ := heldBoardItem(t, eng)
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")
	const card = `document.querySelector('[data-kind="item"][data-id="I1"]')`
	for _, text := range []string{
		"Planning held: the plan from " + hold.RunID + " was refused as invalid",
		"Last refusal: " + hold.Message,
		"Ask " + hold.FlagID + " waiting on pat for 1h 3",
	} {
		page.waitFor(fmt.Sprintf(`%s?.textContent.includes(%q)`, card, text))
	}
	boardRequireResult(t)(eng.LiftPlanHold(t.Context(), "pat", "", "I1"))
	page.waitFor(card + ` && !` + card + `.textContent.includes('Planning held')`)
}
