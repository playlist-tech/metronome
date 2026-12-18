package clirun_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestNextReleaseBriefSkipsDroppedSlices(t *testing.T) {
	e := clienv.NewEnv(t)
	item := flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", PredictedTier: clienv.Intp(2),
		Slices: []flow.SliceSpec{{Title: "Export records", Repo: "acme/app"}, {Title: "Export docs", Repo: "acme/docs"}}}
	e.OK("pat", "backlog", "sync", e.File("release-items.json", api.BacklogRequest{Items: []flow.BacklogItem{item}}))
	e.OK("pat", "plan", "start", "I1")
	e.OK("pat", "plan", "approve", "I1")
	e.OK("builder", "next", "--runner", "builder", "--slice", "I1.1")
	e.OK("builder", "submit", "R1", "--branch", "feature")
	e.OK("github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "42", "--head", "abc")
	e.OK("pat", "slice", "drop", "I1.2", "--reason", "Refiled as its own issue")
	e.OK("github", "github", "merged", "--slice", "I1.1", "--by", "pat", "--merge-commit", clienv.ReleaseTestCommit, "--merged-at", clienv.ReleaseTestMergeTime)
	if board := e.Board(); board.Items[0].Status != flow.ItemReleasing {
		t.Fatal(board.Items[0].Status)
	}
	text := e.OK("releaser", "--request-id", "release-brief", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
	if !strings.Contains(text, "I1.1 https://github.com/acme/app/pull/42") || strings.Contains(text, "I1.2") {
		t.Fatal(text)
	}
	out := e.OK("releaser", "--request-id", "release-brief", "next", "--stage", "release", "--runner", "laptop", "--item", "I1", "--json")
	var b api.ReleaseBrief
	if err := json.Unmarshal([]byte(out), &b); err != nil || len(b.PRs) != 1 || b.PRs[0].SliceID != "I1.1" || b.PRs[0].Number != 42 {
		t.Fatal(out, err)
	}
	clienv.RequireServedBrief(e, out, clienv.ClaimToken(e, "releaser", "/v1/release/claims", "release-brief", api.ReleaseClaimRequest{Runner: "laptop", Item: "I1"}))
}

func TestDispatchReleaseSkipsItemWhoseBriefCannotBeBuilt(t *testing.T) {
	events := store.NewMemory()
	e := clienv.NewEnvWithStore(t, events)
	e.OK("operator", "workstream", "set", "default", "--release", "2")
	var items []flow.BacklogItem
	for _, ref := range []string{"ACME-1", "ACME-2"} {
		items = append(items, flow.BacklogItem{Ref: ref, Title: ref, Owner: "pat", Intent: "Ship " + ref, PredictedTier: clienv.Intp(2), Slices: []flow.SliceSpec{{Title: "Change", Repo: "acme/app"}}})
	}
	e.OK("pat", "backlog", "sync", e.File("release-items.json", api.BacklogRequest{Items: items}))
	e.OK("pat", "plan", "start", "I1")
	e.OK("pat", "plan", "approve", "I1")
	if _, err := events.Append(t.Context(), []flow.Event{
		{ID: "fixture-release-slot-taken", Type: flow.EvReleaseSlotTaken, Data: json.RawMessage(`{"item_id":"I1"}`)},
		{ID: "fixture-merged-without-pr", Type: flow.EvPRMerged, Data: json.RawMessage(`{"slice_id":"I1.1"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	e = clienv.NewEnvWithStore(t, events)
	e.OK("pat", "plan", "start", "I2")
	e.OK("pat", "plan", "approve", "I2")
	e.OK("builder", "next", "--runner", "builder", "--slice", "I2.1")
	e.OK("builder", "submit", "R1", "--branch", "feature")
	e.OK("github", "github", "pr-opened", "--slice", "I2.1", "--repo", "acme/app", "--number", "42", "--head", "abc")
	e.OK("github", "github", "merged", "--slice", "I2.1", "--by", "pat")

	reason := "Release cannot be claimed: release slice I1.1 has no PR"
	board := e.Board()
	if len(board.Items) != 2 || board.Items[0].ID != "I1" || board.Items[0].Status != flow.ItemReleasing || board.Items[0].ReleaseWait == nil ||
		board.Items[0].ReleaseWait.Kind != "blocked" || board.Items[0].ReleaseWait.Text != reason || board.Items[1].Status != flow.ItemReleasing {
		t.Fatalf("%+v", board.Items)
	}
	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var work struct {
		Items []struct {
			ID             string `json:"id"`
			ReleaseBlocked string `json:"release_blocked"`
		} `json:"items"`
	}
	p.OK("list_work", nil, &work)
	if len(work.Items) != 2 || work.Items[0].ID != "I1" || work.Items[0].ReleaseBlocked != reason || work.Items[1].ReleaseBlocked != "" {
		t.Fatalf("list_work: %+v", work)
	}

	cmd := clienv.StartRun(e, clienv.DispatchArgs("--stage", "release", "--idle", "5ms", "--max-idle", "10ms", "--", "sh", "-ec",
		`printf '%s\n' '{"outcome":"released","summary":"Deployment verified","evidence":"https://example.com/deployments/42"}' > "$METRONOME_RELEASE_FILE"`)...)
	clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "metronome dispatch: run R2 reported") })
	clienv.WaitFor(t, func() bool { return strings.Count(cmd.ErrOut.String(), "no work") >= 2 })
	cmd.Cancel()
	cmd.ExpectExit(t, 0)
	log := cmd.ErrOut.String()
	if !strings.Contains(log, "run R2 claimed item I2") || strings.Contains(log, "brief could not be read") || strings.Contains(log, "item I1") {
		t.Fatal(log)
	}
	board = e.Board()
	for _, run := range board.Runs {
		if run.ItemID == "I1" {
			t.Fatal("unbuildable release claim created run", run.ID)
		}
	}
	if board.Items[0].ReleaseWait == nil || board.Items[0].ReleaseWait.Text != reason || board.Items[1].ReleaseSignoff == "" {
		t.Fatalf("%+v", board.Items)
	}
}
