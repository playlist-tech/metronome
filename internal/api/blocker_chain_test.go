package api_test

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestBoardShowsEachWaitingSlicesBlocker(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	storage := store.NewMemory()
	cfg := flow.DefaultConfig()
	cfg.Operators = []string{"operator"}
	eng, err := flow.NewEngine(ctx, cfg, storage, clock)
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	slices := func(specs ...flow.SliceSpec) []flow.SliceSpec {
		for i := range specs {
			specs[i].Title, specs[i].Repo, specs[i].Approvers = "slice", "acme/app", []string{"rev"}
		}
		return specs
	}
	intakeAt := now
	must(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "chain", Owner: "pat", Labels: []string{"chain"}, Slices: slices(flow.SliceSpec{}, flow.SliceSpec{After: []int{1}}, flow.SliceSpec{After: []int{2}})},
		{Ref: "ACME-2", Title: "prerequisite", Owner: "kim"},
		{Ref: "ACME-3", Title: "dependent", Owner: "pat", Slices: slices(flow.SliceSpec{AfterItems: []string{"ACME-2"}}, flow.SliceSpec{After: []int{1}})},
	}))
	for _, id := range []string{"I1", "I3"} {
		must(eng.StartPlan(ctx, "pat", "", "", id))
		must(eng.ApprovePlan(ctx, "pat", "", id, nil))
	}
	now = now.Add(30 * time.Minute)
	claimedAt := now
	must(eng.Claim(ctx, "runner", "", "runner", "", "I1.1"))
	now = now.Add(2 * time.Hour)

	svc := api.NewService()
	svc.Ready(eng, storage)
	server := httptest.NewServer(svc)
	t.Cleanup(server.Close)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
	read := func(path string) (api.Board, []map[string]any) {
		t.Helper()
		var raw json.RawMessage
		if err := client.Get(ctx, path, &raw); err != nil {
			t.Fatal(err)
		}
		var board api.Board
		var fields struct {
			Blockers []map[string]any `json:"blockers"`
		}
		if err := json.Unmarshal(raw, &board); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		return board, fields.Blockers
	}

	board, raw := read("/v1/board")
	want := []flow.SliceBlocker{
		{SliceID: "I1.2", Kind: flow.BlockerSlice, ID: "I1.1", Ref: "ACME-1", ItemID: "I1", Title: "slice", Status: "running", Owner: "pat",
			WaitingFor: "its run to finish", LastMoved: claimedAt, Behind: 2, Chain: []string{"I1.1"}, End: flow.BlockerActionable},
		{SliceID: "I1.3", Kind: flow.BlockerSlice, ID: "I1.1", Ref: "ACME-1", ItemID: "I1", Title: "slice", Status: "running", Owner: "pat",
			WaitingFor: "its run to finish", LastMoved: claimedAt, Behind: 2, Chain: []string{"I1.2", "I1.1"}, End: flow.BlockerActionable},
		{SliceID: "I3.1", Kind: flow.BlockerItem, ID: "I2", Ref: "ACME-2", ItemID: "I2", Title: "prerequisite", Status: "ready", Owner: "kim",
			WaitingFor: "someone to start it", LastMoved: intakeAt, Behind: 2, Chain: []string{"I2"}, End: flow.BlockerActionable},
		{SliceID: "I3.2", Kind: flow.BlockerItem, ID: "I2", Ref: "ACME-2", ItemID: "I2", Title: "prerequisite", Status: "ready", Owner: "kim",
			WaitingFor: "someone to start it", LastMoved: intakeAt, Behind: 2, Chain: []string{"I3.1", "I2"}, End: flow.BlockerActionable},
	}
	if !reflect.DeepEqual(board.Blockers, want) {
		t.Fatalf("blockers = %+v\nwant %+v", board.Blockers, want)
	}
	if len(raw) != 4 || raw[1]["owner"] != "pat" || raw[1]["waiting_for"] != "its run to finish" || raw[1]["last_moved"] != claimedAt.Format(time.RFC3339) || raw[1]["behind"] != 2.0 || raw[1]["end"] != "actionable" {
		t.Fatalf("blocker JSON = %v", raw)
	}
	for _, sl := range board.Slices {
		if sl.ID == "I1.3" && (!reflect.DeepEqual(sl.WaitsOn, []string{"I1.2"}) || sl.Status != flow.SliceQueued) {
			t.Fatalf("slice view changed: %+v", sl)
		}
	}

	now = now.Add(5 * time.Hour)
	again, _ := read("/v1/board")
	if !reflect.DeepEqual(again.Blockers, want) {
		t.Fatalf("blockers changed with the clock alone: %+v", again.Blockers)
	}
	filtered, _ := read("/v1/board?label=chain")
	if len(filtered.Blockers) != 2 || filtered.Blockers[0].SliceID != "I1.2" || filtered.Blockers[1].SliceID != "I1.3" {
		t.Fatalf("label-filtered blockers = %+v", filtered.Blockers)
	}
}
