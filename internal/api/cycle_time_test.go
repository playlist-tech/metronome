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

func TestBoardSlicesCarryCycleTimeSplit(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	cfg := operatedConfig()
	cfg.Lease = time.Hour
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), func() time.Time { return now })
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
	post("/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}})
	post("/v1/plan/start", api.PlanStartRequest{ItemID: "I1"})
	client.Actor = "planner"
	post("/v1/items/I1/plan/propose", api.ProposeRequest{Approver: "merger", Slices: []flow.SliceSpec{{Title: "Export", Repo: "acme/app"}, {Title: "Import", Repo: "acme/app"}}})
	client.Actor = "github"
	post("/v1/items/I1/plan/approve", api.ApproveRequest{})
	post("/v1/claims", api.ClaimRequest{RunnerID: "runner"})
	post("/v1/runs/R1/submit", api.SubmitRequest{Branch: "export"})
	post("/v1/claims", api.ClaimRequest{RunnerID: "runner"})
	post("/v1/runs/R2/submit", api.SubmitRequest{Branch: "import"})

	red := api.GitHubRequest{SliceID: "I1.1", Repo: "acme/app", Number: 7, HeadSHA: "aaa"}
	unread := api.GitHubRequest{SliceID: "I1.2", Repo: "acme/app", Number: 8, HeadSHA: "ccc"}
	post("/v1/github/pr-opened", red)
	post("/v1/github/pr-opened", unread)

	now = now.Add(10 * time.Minute)
	post("/v1/github/checks", red)
	unread.Detail = "base result unreadable"
	post("/v1/github/checks-incomplete", unread)
	post("/v1/claims", api.ClaimRequest{RunnerID: "fixer"})
	now = now.Add(20 * time.Minute)
	post("/v1/runs/R3/submit", api.SubmitRequest{Branch: "export"})
	red.HeadSHA = "bbb"
	post("/v1/github/pr-opened", red)
	unread.Reason = "complete report read"
	post("/v1/github/checks-complete", unread)

	now = now.Add(8 * time.Minute)
	red.FailedAt = now
	post("/v1/github/checks-rerun", red)
	now = now.Add(4 * time.Minute)
	red.Success, red.Ready = true, true
	post("/v1/github/checks", red)
	unread.Detail, unread.Success, unread.Ready = "", true, true
	post("/v1/github/checks", unread)
	now = now.Add(2 * time.Minute)
	post("/v1/github/ready-for-review", red)

	board := func() (map[string]*flow.CycleTime, *flow.CycleTimeCounts) {
		t.Helper()
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		cycles := map[string]*flow.CycleTime{}
		for _, sl := range board.Slices {
			cycles[sl.ID] = sl.CycleTime
		}
		return cycles, board.CycleTimes
	}
	cycles, counts := board()
	if got := cycles["I1.1"]; got == nil || got.Phase != flow.CyclePhaseWaitingForReviewer || got.Split != nil || got.Counts != nil || !got.ReadyAt.IsZero() || counts != nil {
		t.Fatalf("an unmerged slice in review must keep its clock running with no split: %+v %+v", got, counts)
	}
	if got := cycles["I1.2"]; got == nil || !got.IncompleteRead || got.Split != nil || got.Phase != flow.CyclePhaseWaiting ||
		!got.PhaseSince.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("incomplete-read slice cycle time = %+v", got)
	}

	now = now.Add(30 * time.Minute)
	red.By = "merger"
	post("/v1/github/approved", red)
	now = now.Add(15 * time.Minute)
	post("/v1/github/merged", red)
	unread.By = "pat"
	post("/v1/github/merged", unread)

	cycles, counts = board()
	got := cycles["I1.1"]
	want := flow.CycleSplit{TotalSeconds: 89 * 60, WaitingOnCISeconds: 18 * 60,
		FixingFailedChecks:        flow.FailedChecksSplit{Seconds: 24 * 60, ReworkRunsSeconds: 20 * 60, RerunsSeconds: 4 * 60},
		WaitingForReviewerSeconds: 30 * 60, WaitingForMergeSeconds: 15 * 60, OtherSeconds: 2 * 60}
	if got == nil || got.Split == nil || *got.Split != want || got.ReadyAt.Sub(got.OpenedAt) != 44*time.Minute ||
		got.MergedAt.Sub(got.OpenedAt) != 89*time.Minute || got.IncompleteRead || got.Excluded != nil {
		t.Fatalf("red slice cycle time = %+v", got)
	}
	if got.Counts == nil || *got.Counts != (flow.CycleCounts{}) {
		t.Fatalf("a merged PR with no review round or base conflict must report zero counts: %+v", got.Counts)
	}
	var raw struct {
		Slices []struct {
			CycleTime map[string]json.RawMessage `json:"cycle_time"`
		} `json:"slices"`
	}
	if err := client.Get(t.Context(), "/v1/board", &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Slices) == 0 || string(raw.Slices[0].CycleTime["counts"]) !=
		`{"review_rounds":0,"review_rounds_with_commit":0,"review_rounds_reply_only":0,"base_conflicts":0}` {
		t.Fatalf("board counts JSON = %s", raw.Slices[0].CycleTime["counts"])
	}
	got = cycles["I1.2"]
	if got == nil || got.Split != nil || got.Counts != nil || got.Excluded == nil || *got.Excluded != (flow.CycleExclusion{Reason: flow.CycleExcludedUnreadable, Event: flow.EvChecksCompleted}) {
		t.Fatalf("incomplete-read slice must be excluded, naming the unreadable event: %+v", got)
	}
	if counts == nil || counts.Measured != 1 || counts.Excluded != 1 || counts.Unreadable[flow.EvChecksCompleted] != 1 || len(counts.Missing) != 0 {
		t.Fatalf("board counts = %+v", counts)
	}
}

func TestBoardCarriesExactlyOneOpenToMergeMeasurement(t *testing.T) {
	split := reflect.TypeFor[flow.CycleSplit]()
	var paths []string
	var walk func(reflect.Type, string, map[reflect.Type]bool)
	walk = func(typ reflect.Type, path string, seen map[reflect.Type]bool) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
			typ = typ.Elem()
		}
		if typ == split {
			paths = append(paths, path)
			return
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		defer delete(seen, typ)
		for i := range typ.NumField() {
			if field := typ.Field(i); field.IsExported() {
				walk(field.Type, path+"."+field.Name, seen)
			}
		}
	}
	walk(reflect.TypeFor[api.Board](), "Board", map[reflect.Type]bool{})
	if len(paths) != 1 || paths[0] != "Board.Slices.CycleTime.Split" {
		t.Fatalf("the board must carry the open-to-merge split once, on each slice: %v", paths)
	}
}

type cycleBoard struct {
	t      *testing.T
	now    time.Time
	client api.Client
}

func newCycleBoard(t *testing.T) *cycleBoard {
	t.Helper()
	b := &cycleBoard{t: t, now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	cfg := operatedConfig()
	cfg.Lease = time.Hour
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), func() time.Time { return b.now })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler(eng))
	t.Cleanup(server.Close)
	b.client = api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "github"}
	return b
}

func (b *cycleBoard) post(path string, body any) {
	b.t.Helper()
	var result flow.Result
	if err := b.client.Post(b.t.Context(), path, "", body, &result); err != nil {
		b.t.Fatal(path, err)
	}
}

func (b *cycleBoard) cycle(id string) *flow.CycleTime {
	b.t.Helper()
	var board api.Board
	if err := b.client.Get(b.t.Context(), "/v1/board", &board); err != nil {
		b.t.Fatal(err)
	}
	for _, sl := range board.Slices {
		if sl.ID == id {
			return sl.CycleTime
		}
	}
	b.t.Fatalf("slice %s not on the board", id)
	return nil
}

func TestBoardAdoptedSliceHasNoCycleTimeAfterReworkPush(t *testing.T) {
	b := newCycleBoard(t)
	b.post("/v1/github/adopt", api.AdoptRequest{Repo: "acme/app", Number: 12, HeadRepo: "acme/app", Branch: "feature-x", HeadSHA: "abc", Author: "pat", Title: "Export"})
	pr := api.GitHubRequest{SliceID: "I1.1", Repo: "acme/app", Number: 12, HeadSHA: "abc", Success: true, Ready: true}
	b.post("/v1/github/checks", pr)
	b.post("/v1/github/ready-for-review", pr)
	pr.Success, pr.Ready = false, false
	b.post("/v1/github/checks", pr)
	b.post("/v1/claims", api.ClaimRequest{RunnerID: "fixer"})
	b.now = b.now.Add(10 * time.Minute)
	b.post("/v1/runs/R1/submit", api.SubmitRequest{Branch: "feature-x"})
	pr.HeadSHA = "def"
	b.post("/v1/github/pr-opened", pr)
	if got := b.cycle("I1.1"); got != nil {
		t.Fatalf("adopted slice reports a cycle time from a rework push after review: %+v", got)
	}
}

func TestBoardBaseRedClearDuringGuardAskStaysUnattributed(t *testing.T) {
	b := newCycleBoard(t)
	b.post("/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}})
	b.post("/v1/plan/start", api.PlanStartRequest{ItemID: "I1"})
	b.client.Actor = "planner"
	b.post("/v1/items/I1/plan/propose", api.ProposeRequest{Approver: "merger", Slices: []flow.SliceSpec{{Title: "Export", Repo: "acme/app"}}})
	b.client.Actor = "github"
	b.post("/v1/items/I1/plan/approve", api.ApproveRequest{})
	b.post("/v1/claims", api.ClaimRequest{RunnerID: "runner"})
	b.post("/v1/runs/R1/submit", api.SubmitRequest{Branch: "export"})
	pr := api.GitHubRequest{SliceID: "I1.1", Repo: "acme/app", Number: 7, HeadSHA: "aaa"}
	b.post("/v1/github/pr-opened", pr)
	b.now = b.now.Add(3 * time.Minute)
	b.post("/v1/github/checks", pr)
	b.post("/v1/claims", api.ClaimRequest{RunnerID: "fixer"})
	b.now = b.now.Add(7 * time.Minute)
	b.post("/v1/runs/R2/release", api.ReleaseRequest{})
	ask := pr
	ask.Reason, ask.Detail = flow.ReworkGuardAsk, "lint (cannot re-run)"
	b.post("/v1/github/rework-guard", ask)
	b.now = b.now.Add(5 * time.Minute)
	base := pr
	base.BaseSHA, base.BaseChecks = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", []flow.BaseCheck{{Name: "lint", State: flow.BaseCheckFailure}}
	b.post("/v1/github/base-checks", base)
	b.now = b.now.Add(4 * time.Minute)
	base.BaseSHA, base.BaseChecks = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", []flow.BaseCheck{{Name: "lint", State: flow.BaseCheckSuccess}}
	b.post("/v1/github/base-checks", base)
	b.now = b.now.Add(6 * time.Minute)
	pr.Success = true
	b.post("/v1/github/checks", pr)
	pr.By = "pat"
	b.post("/v1/github/merged", pr)

	got := b.cycle("I1.1")
	want := flow.CycleSplit{TotalSeconds: 25 * 60, WaitingOnCISeconds: 3 * 60, FixingFailedChecks: flow.FailedChecksSplit{Seconds: 7 * 60, ReworkRunsSeconds: 7 * 60}, OtherSeconds: 15 * 60}
	if got == nil || got.Split == nil || *got.Split != want {
		t.Fatalf("guard-ask time moved out of other when the base-red hold cleared: %+v", got)
	}
}
