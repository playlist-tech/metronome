package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type readinessClock struct{ now time.Time }

func (c *readinessClock) Now() time.Time { return c.now }

func stuckBoardEngine(t *testing.T) (*flow.Engine, *store.Memory, *readinessClock) {
	t.Helper()
	clock := &readinessClock{now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)}
	storage := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), storage, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ok, ctx := boardRequireResult(t), t.Context()
	tier := 2
	var items []flow.BacklogItem
	for _, ref := range []string{"ACME-1", "ACME-2", "ACME-3"} {
		items = append(items, flow.BacklogItem{Ref: ref, Title: "item " + ref, Owner: "pat", PredictedTier: &tier})
	}
	ok(eng.SyncBacklog(ctx, "operator", "", "", items))
	approve := func(id string) {
		t.Helper()
		ok(eng.StartPlan(ctx, "operator", "", "", id))
		ok(eng.ProposePlan(ctx, "operator", "", id, []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
		ok(eng.ApprovePlan(ctx, "pat", "", id, &tier))
	}
	claim := func(sliceID string) flow.Claim {
		t.Helper()
		result, err := eng.Claim(ctx, "runner", "", "runner", "", sliceID)
		if err != nil {
			t.Fatal(err)
		}
		c, found := flow.ClaimFrom(result)
		if !found {
			t.Fatalf("no claim for %s", sliceID)
		}
		return c
	}
	approve("I1")
	c := claim("I1.1")
	ok(eng.Submit(ctx, "runner", "", c.RunID, "metronome/I1.1"))
	ok(eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 10, "sha-1"))
	ok(eng.ChecksCompleted(ctx, "github", "", "I1.1", "sha-1", true))
	ok(eng.ReadyForReview(ctx, "github", "", "I1.1"))
	ok(eng.PRApproved(ctx, "github", "", "I1.1", "sha-1", "rev"))
	ok(eng.PRMerged(ctx, "github", "", "I1.1", ""))
	approve("I2")
	c = claim("I2.1")
	ok(eng.Submit(ctx, "runner", "", c.RunID, "metronome/I2.1"))
	approve("I3")
	clock.now = clock.now.Add(time.Hour)
	return eng, storage, clock
}

func withoutBoardReadiness(t *testing.T, views []flow.WorkstreamView) []flow.WorkstreamView {
	t.Helper()
	out := make([]flow.WorkstreamView, len(views))
	for i, view := range views {
		if view.Readiness == nil || view.Readiness.Workstream != view.Name {
			t.Fatalf("board workstream %s readiness = %+v", view.Name, view.Readiness)
		}
		view.Readiness = nil
		out[i] = view
	}
	return out
}

func readBoard(t *testing.T, handler http.Handler) api.Board {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/board", nil)
	req.Header.Set(api.HeaderActor, "pat")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/board: %d %s", rec.Code, rec.Body.String())
	}
	var board api.Board
	if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil {
		t.Fatal(err)
	}
	return board
}

func boardCase(t *testing.T, board api.Board, id string) *flow.ReadinessCase {
	t.Helper()
	for _, it := range board.Items {
		if it.ID == id {
			return it.Readiness
		}
	}
	for _, sl := range board.Slices {
		if sl.ID == id {
			return sl.Readiness
		}
	}
	t.Fatalf("%s missing from the board", id)
	return nil
}

func TestBoardCarriesReadinessFromTheReadOnlyReport(t *testing.T) {
	eng, storage, _ := stuckBoardEngine(t)
	svc := api.NewService()
	svc.Ready(eng, storage)

	before := eng.LastSeq()
	board := readBoard(t, svc)
	if eng.LastSeq() != before {
		t.Fatalf("the board wrote events: %d -> %d", before, eng.LastSeq())
	}
	if board.Workstreams[0].Readiness != nil && !board.Workstreams[0].Readiness.At.IsZero() {
		t.Fatalf("the board carries the report time: %+v", board.Workstreams[0].Readiness)
	}
	report, err := eng.WorkstreamReadiness("default")
	if err != nil {
		t.Fatal(err)
	}
	if report.Problems != 3 || report.Deferred != 0 || report.Manual != 0 || len(report.Cases) != 3 {
		t.Fatalf("report = %+v", report)
	}
	shown := report.Board()
	if len(board.Workstreams) != 1 || !reflect.DeepEqual(board.Workstreams[0].Readiness, &shown) {
		t.Fatalf("workstream readiness = %+v, want %+v", board.Workstreams[0].Readiness, shown)
	}
	for i, want := range shown.Cases {
		if want.Summary != "" || report.Cases[i].Summary == "" {
			t.Fatalf("board case %d keeps the summary: %+v", i, want)
		}
		want.Summary = report.Cases[i].Summary
		if !reflect.DeepEqual(want, report.Cases[i]) {
			t.Fatalf("board case %d = %+v, report case = %+v", i, want, report.Cases[i])
		}
	}
	for _, want := range shown.Cases {
		id := want.SliceID
		if id == "" {
			id = want.ItemID
		}
		if got := boardCase(t, board, id); got == nil || !reflect.DeepEqual(*got, want) {
			t.Fatalf("%s card readiness = %+v, want %+v", id, got, want)
		}
	}
	for id, want := range map[string]struct {
		kind, recovery string
		who            []flow.ReadinessActor
	}{
		"I1": {flow.ReadinessNoReleasePath, "metronome dispatcher add default NAME --stage release --command REGISTERED_COMMAND --runner RUNNER",
			[]flow.ReadinessActor{{Role: flow.ReadinessOperator}}},
		"I2.1": {flow.ReadinessSubmittedNoPR, "open a pull request from branch metronome/I2.1 in acme/app; metronome github poll records it on slice I2.1",
			[]flow.ReadinessActor{{Role: flow.ReadinessItemOwner, Name: "pat"}, {Role: flow.ReadinessOperator}}},
		"I3.1": {flow.ReadinessNoRunner, "metronome dispatcher add default NAME --command REGISTERED_COMMAND --runner RUNNER",
			[]flow.ReadinessActor{{Role: flow.ReadinessOperator}}},
	} {
		got := boardCase(t, board, id)
		if got.Kind != want.kind || got.Status != flow.ReadinessProblem || got.Recovery != want.recovery || !reflect.DeepEqual(got.WhoCanAct, want.who) {
			t.Fatalf("%s card readiness = %+v", id, got)
		}
	}
	for _, id := range []string{"I2", "I3", "I1.1"} {
		if got := boardCase(t, board, id); got != nil {
			t.Fatalf("%s card has readiness %+v", id, got)
		}
	}
	eng.View(func(st *flow.State) {
		for _, it := range st.Items {
			if it.Readiness != nil {
				t.Fatalf("board readiness persisted on item %s", it.ID)
			}
		}
		for _, sl := range st.Slices {
			if sl.Readiness != nil {
				t.Fatalf("board readiness persisted on slice %s", sl.ID)
			}
		}
	})
	var views []flow.WorkstreamView
	eng.View(func(st *flow.State) { views = st.WorkstreamViews() })
	if views[0].Readiness != nil {
		t.Fatalf("workstream views carry readiness outside the board: %+v", views[0].Readiness)
	}
}

func TestBoardShowsDeferredWorkAsDeferredNotAsAProblem(t *testing.T) {
	eng, storage, clock := stuckBoardEngine(t)
	svc := api.NewService()
	svc.Ready(eng, storage)
	revisit := clock.now.Add(48 * time.Hour)
	boardRequireResult(t)(eng.SetIntentionalWait(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I3.1"}, "Waits for the vendor", revisit))

	board := readBoard(t, svc)
	if r := board.Workstreams[0].Readiness; r == nil || r.Problems != 2 || r.Deferred != 1 || r.Manual != 0 || len(r.Cases) != 3 {
		t.Fatalf("workstream readiness = %+v", r)
	}
	got := boardCase(t, board, "I3.1")
	if got == nil || got.Kind != flow.ReadinessNoRunner || got.Status != flow.ReadinessDeferred || got.Wait == nil ||
		got.Wait.Reason != "Waits for the vendor" || got.Wait.By != "pat" || !got.Wait.RevisitAt.Equal(revisit) {
		t.Fatalf("I3.1 card readiness = %+v", got)
	}
	if got := boardCase(t, board, "I2.1"); got == nil || got.Status != flow.ReadinessProblem {
		t.Fatalf("I2.1 card readiness = %+v", got)
	}
}

func TestBoardReadinessCountsTheWholeWorkstreamUnderALabelFilter(t *testing.T) {
	eng, storage, _ := stuckBoardEngine(t)
	svc := api.NewService()
	svc.Ready(eng, storage)
	boardRequireResult(t)(eng.SyncBacklog(t.Context(), "operator", "", "", []flow.BacklogItem{{Ref: "ACME-9", Title: "quiet", Owner: "pat", Labels: []string{"quiet"}}}))

	req := httptest.NewRequest(http.MethodGet, "/v1/board?label=quiet", nil)
	req.Header.Set(api.HeaderActor, "pat")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	var board api.Board
	if err := json.Unmarshal(rec.Body.Bytes(), &board); rec.Code != http.StatusOK || err != nil {
		t.Fatal(rec.Code, rec.Body.String(), err)
	}
	if r := board.Workstreams[0].Readiness; len(board.Items) != 1 || board.Items[0].Readiness != nil || len(board.Slices) != 0 || r == nil || r.Problems != 3 || len(r.Cases) != 3 {
		t.Fatalf("filtered board = %+v %+v", board.Items, r)
	}
}
