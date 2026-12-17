package api_test

import (
	"net/http/httptest"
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

	var board api.Board
	if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
		t.Fatal(err)
	}
	cycles := map[string]*flow.CycleTime{}
	for _, sl := range board.Slices {
		cycles[sl.ID] = sl.CycleTime
	}
	got := cycles["I1.1"]
	if got == nil || got.WaitingOnCISeconds != 18*60 || got.ReworkRunsSeconds != 20*60 || got.RerunsSeconds != 4*60 ||
		got.UnattributedSeconds != 2*60 || got.ReadyAt.Sub(got.OpenedAt) != 44*time.Minute || got.IncompleteRead {
		t.Fatalf("red slice cycle time = %+v", got)
	}
	got = cycles["I1.2"]
	if got == nil || got.WaitingOnCISeconds != 22*60 || got.ReworkRunsSeconds != 0 || got.RerunsSeconds != 0 ||
		got.UnattributedSeconds != 20*60 || !got.IncompleteRead || !got.ReadyAt.IsZero() ||
		got.Phase != flow.CyclePhaseWaiting || !got.PhaseSince.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("incomplete-read slice cycle time = %+v", got)
	}
}
