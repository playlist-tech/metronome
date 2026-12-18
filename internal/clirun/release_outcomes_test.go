package clirun_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

const (
	releaseWaitingReport     = `{"outcome":"waiting","summary":"At the production approval gate","link":"https://example.com/pipelines/42/approvals","wake":{"after":"30m"}}`
	releaseNeedsPersonReport = `{"outcome":"needs_person","ask":"Approve the production gate","link":"https://example.com/pipelines/42/approvals"}`
)

func wantReleaseWaiting(t *testing.T, e *env) {
	t.Helper()
	board := e.Board()
	it := board.Items[0]
	if it.Status != flow.ItemReleasing || it.HoldsRelease || it.ReleaseFailure != "" || it.ReleaseSignoff != "" || it.ReleaseWake.IsZero() ||
		it.LastRelease == nil || it.LastRelease.Outcome != flow.ReleaseOutcomeWaiting || len(board.Flags) != 0 || len(board.ReleaseRuns) != 0 {
		t.Fatalf("waiting release: %+v flags %+v", it, board.Flags)
	}
	if it.ReleaseWait == nil || it.ReleaseWait.Kind != flow.ReleaseWaitWaiting || !it.ReleaseWait.WakeAt.Equal(it.ReleaseWake) {
		t.Fatalf("release wait = %+v", it.ReleaseWait)
	}
	text := e.OK("pat", "board")
	if !strings.Contains(text, "release waiting until "+it.ReleaseWake.UTC().Format(time.RFC3339)) || strings.Contains(text, "release failed") {
		t.Fatal(text)
	}
	if out, code := e.Run("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1"); code == 0 || !strings.Contains(out, "waits to release until") {
		t.Fatalf("a waiting release was claimable before its wake: %d %s", code, out)
	}
}

func wantReleaseNeedsPerson(t *testing.T, e *env) {
	t.Helper()
	board := e.Board()
	it := board.Items[0]
	if it.Status != flow.ItemReleasing || !it.HoldsRelease || it.ReleaseFailure != "" || it.ReleaseSignoff != "" ||
		it.LastRelease == nil || it.LastRelease.Outcome != flow.ReleaseOutcomeNeedsPerson || len(board.Flags) != 1 ||
		board.Flags[0].Ask != flow.AskDecide || board.Flags[0].Owner != "pat" || strings.Contains(board.Flags[0].Question, "failed") {
		t.Fatalf("needs_person release: %+v flags %+v", it, board.Flags)
	}
	if text := e.OK("pat", "board"); !strings.Contains(text, "release needs a person: Approve the production gate") || strings.Contains(text, "release failed") {
		t.Fatal(text)
	}
	if inbox := e.OK("pat", "inbox", "pat"); !strings.Contains(inbox, "Release of I1 needs you: Approve the production gate") {
		t.Fatal(inbox)
	}
}

func TestReleaseReportFlagsWaitingAndNeedsPerson(t *testing.T) {
	t.Run("waiting after", func(t *testing.T) {
		e := clienv.NewReleaseServiceEnv(t)
		clienv.SeedRelease(e)
		e.OK("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
		for _, bad := range [][]string{
			{"--outcome", "waiting"},
			{"--outcome", "waiting", "--wake-after", "30m", "--wake-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
			{"--outcome", "waiting", "--wake-after", "10s"},
			{"--outcome", "waiting", "--wake-at", "tomorrow"},
			{"--outcome", "waiting", "--wake-after", "30m", "--link", "https://user:secret@example.com/p/1"},
			{"--outcome", "released", "--summary", "ok", "--evidence", "https://example.com/d/1", "--wake-after", "30m"},
		} {
			if out, code := e.Run("releaser", append([]string{"release", "report", "--run", "R2"}, bad...)...); code == 0 {
				t.Fatalf("accepted %v: %s", bad, out)
			}
		}
		e.OK("releaser", "release", "report", "--run", "R2", "--outcome", "waiting", "--wake-after", "30m", "--summary", "At the production approval gate", "--link", "https://example.com/pipelines/42/approvals")
		wantReleaseWaiting(t, e)
	})
	t.Run("waiting at", func(t *testing.T) {
		e := clienv.NewReleaseServiceEnv(t)
		clienv.SeedRelease(e)
		e.OK("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
		at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
		e.OK("releaser", "release", "report", "--run", "R2", "--outcome", "waiting", "--wake-at", at.Format(time.RFC3339))
		wantReleaseWaiting(t, e)
		if got := e.Board().Items[0].ReleaseWake; !got.Equal(at) {
			t.Fatalf("wake = %s, want %s", got, at)
		}
	})
	t.Run("needs person", func(t *testing.T) {
		e := clienv.NewReleaseServiceEnv(t)
		clienv.SeedRelease(e)
		e.OK("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
		if out, code := e.Run("releaser", "release", "report", "--run", "R2", "--outcome", "needs_person"); code == 0 {
			t.Fatalf("accepted needs_person without an ask: %s", out)
		}
		e.OK("releaser", "release", "report", "--run", "R2", "--outcome", "needs_person", "--ask", "Approve the production gate", "--link", "https://example.com/pipelines/42/approvals")
		wantReleaseNeedsPerson(t, e)
		e.OK("pat", "answer", e.Board().Flags[0].ID, "approved")
		e.OK("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
		e.OK("releaser", "release", "report", "--run", "R3", "--outcome", "released", "--summary", "Deployment verified", "--evidence", "https://example.com/deployments/42")
		if e.Board().Items[0].ReleaseSignoff == "" {
			t.Fatal("released after a needs_person answer raised no sign-off")
		}
	})
}

func TestRunReleaseWaitingAndNeedsPerson(t *testing.T) {
	for _, tc := range []struct {
		name, report, outcome string
		want                  func(*testing.T, *env)
	}{
		{"waiting", releaseWaitingReport, "waiting", wantReleaseWaiting},
		{"needs person", releaseNeedsPersonReport, "needs_person", wantReleaseNeedsPerson},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := clienv.NewReleaseServiceEnv(t)
			clienv.SeedRelease(e)
			args := append([]string{"run", "--stage", "release", "--runner", "laptop", "--"}, clitest.Helper(t, "release-report", tc.report)...)
			out := e.OK("releaser", args...)
			if !strings.Contains(out, "reported "+tc.outcome+" for I1") {
				t.Fatal(out)
			}
			tc.want(t, e)
			client := api.Client{BaseURL: e.ServerURL()}
			var history flow.ReleaseHistory
			if err := client.Get(t.Context(), "/v1/items/I1/release-history", &history); err != nil || len(history.Attempts) != 1 ||
				history.Attempts[0].Outcome != tc.outcome || history.Attempts[0].Link != "https://example.com/pipelines/42/approvals" {
				t.Fatalf("history %+v, %v", history, err)
			}
		})
	}
}
