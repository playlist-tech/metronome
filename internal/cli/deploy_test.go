package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func deployBoardItem(e *env, id string) flow.Item {
	e.t.Helper()
	for _, it := range e.board().Items {
		if it.ID == id {
			return it
		}
	}
	e.t.Fatalf("item %s missing from board", id)
	return flow.Item{}
}

func TestDeployWatchReportsAdapterResultAndPrintsTextBrief(t *testing.T) {
	e := newEnv(t)
	e.ok("operator", "workstream", "set", "default", "--release-deploy", "true")
	seedRelease(e)
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployStatus == nil || it.DeployStatus.State != flow.StageQueued {
		t.Fatalf("merged item = %s %+v, want deploying and queued", it.Status, it.DeployStatus)
	}
	saved := filepath.Join(t.TempDir(), "brief.json")
	script := `cp "$METRONOME_BRIEF" "$1"; test "$METRONOME_STAGE" = deploy; test -z "${METRONOME_TOKEN-}"
printf '%s' '{"verdict":"done","summary":"Build 41 is healthy","build":"41","link":"https://example.com/pipelines/41","evidence":["https://example.com/pipelines/41/health"]}' > "$METRONOME_DEPLOY_FILE"`
	text := e.ok("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-ec", script, "sh", saved)
	for _, want := range []string{"claimed a build of 1 item(s) for deploy", "repositories: acme/app", "commit " + releaseTestCommit, "rollout: none", "links:", "https://github.com/acme/app/pull/42"} {
		if !strings.Contains(text, want) {
			t.Fatalf("deploy watch text missing %q:\n%s", want, text)
		}
	}
	var brief api.DeployBrief
	body, err := os.ReadFile(saved)
	if err != nil || json.Unmarshal(body, &brief) != nil || len(brief.Items) != 1 {
		t.Fatalf("brief = %s, %v", body, err)
	}
	got := brief.Items[0]
	if got.ID != "I1" || !slices.Equal(got.Repositories, []string{"acme/app"}) || len(got.PRs) != 1 || got.PRs[0].MergeCommit != releaseTestCommit || got.PRs[0].Number != 42 || len(got.Links) != 1 || got.Attempts != 1 {
		t.Fatalf("deploy brief item = %+v", got)
	}
	it := deployBoardItem(e, "I1")
	if it.Status != flow.ItemDone || it.DeployStatus == nil || it.DeployStatus.State != flow.StageDone || it.DeployStatus.Link != "https://example.com/pipelines/41" || it.DeployStatus.By != "watcher" {
		t.Fatalf("deployed item = %s %+v", it.Status, it.DeployStatus)
	}
}

func TestDeployWatchFailedCommandReleasesTheBuild(t *testing.T) {
	e := newEnv(t)
	e.ok("operator", "workstream", "set", "default", "--release-deploy", "true")
	seedRelease(e)
	if text, code := e.run("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", "exit 3"); code == 0 || !strings.Contains(text, "deploy watcher failed") {
		t.Fatalf("failed watcher = %d %s", code, text)
	}
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployRunID != "" || it.DeployStatus.State != flow.StageQueued {
		t.Fatalf("item after a failed watcher = %s run %q %+v", it.Status, it.DeployRunID, it.DeployStatus)
	}
}

func TestDeployRecordByHand(t *testing.T) {
	e := newEnv(t)
	e.ok("operator", "workstream", "set", "default", "--release-deploy", "true")
	seedRelease(e)
	if text, code := e.run("outsider", "deploy", "record", "I1"); code == 0 || !strings.Contains(text, "only the item owner") {
		t.Fatalf("outsider record = %d %s", code, text)
	}
	e.ok("pat", "deploy", "record", "I1", "--link", "https://example.com/deploys/7", "--note", "ran the deploy script")
	it := deployBoardItem(e, "I1")
	if it.Status != flow.ItemDone || it.DeployStatus.State != flow.StageDone || it.DeployStatus.By != "pat" || it.DeployStatus.Link != "https://example.com/deploys/7" || !strings.Contains(it.DeployStatus.Line, "ran the deploy script") {
		t.Fatalf("recorded item = %s %+v", it.Status, it.DeployStatus)
	}
}

func TestServeStoredDeployPublisherRunsAdapterWithPublisherCredentials(t *testing.T) {
	appFixture(t)
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	script := `test "$GH_TOKEN" = app-read-fixture; test "${METRONOME_GITHUB_APP_PRIVATE_KEY-unset}" = unset; test "$METRONOME_PARAM_PIPELINE" = web
test "$METRONOME_PUBLISHER" = deploy-watcher; test -z "${METRONOME_TOKEN-}${METRONOME_RUN_TOKEN-}"; test "$METRONOME_CREDENTIALS" = none; cp "$METRONOME_BRIEF" "$1"
printf '%s' '{"verdict":"done","summary":"Pipeline 9 is healthy","link":"https://example.com/pipelines/9","evidence":["https://example.com/pipelines/9"]}' > "$METRONOME_DEPLOY_FILE"`
	data := map[string]any{
		"version": 1, "actor": "operator", "operators": []string{"operator"},
		"commands": []any{map[string]any{
			"name": "watch-pipeline", "kind": "publish", "command": []string{"sh", "-ec", script, "sh", seen},
			"params": []any{map[string]any{"name": "pipeline", "pattern": "[a-z]+", "required": true}},
		}},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}, "release": map[string]any{"deploy": true}}},
	}
	client, logs, _ := startStoredLoopService(t, filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json"), data, cli.Deps{})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	backlog := filepath.Join(dir, "backlog.json")
	body, err := json.Marshal(api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "owner", Slices: []flow.SliceSpec{{Title: "Change", Repo: "acme/app"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backlog, body, 0o600); err != nil {
		t.Fatal(err)
	}
	runLoopCLI(t, client, 0, "backlog", "sync", "--workstream", "default", backlog)
	runLoopCLI(t, client, 0, "plan", "start", "--workstream", "default", "I1")
	runLoopCLI(t, client, 0, "plan", "approve", "I1")
	runLoopCLI(t, client, 0, "next", "--runner", "builder")
	runLoopCLI(t, client, 0, "submit", "R1", "--branch", "feature")
	runLoopCLI(t, client, 0, "--as", "github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "42", "--head", "abc")
	runLoopCLI(t, client, 0, "--as", "github", "github", "merged", "--slice", "I1.1", "--by", "owner")
	runLoopCLI(t, client, 0, "publisher", "add", "default", "deploy-watcher", "--command", "watch-pipeline", "--stage", "deploy", "--param", "pipeline=web", "--every", "10ms")
	var item flow.Item
	waitFor(t, func() bool {
		var board api.Board
		if client.Get(t.Context(), "/v1/board", &board) != nil {
			return false
		}
		index := slices.IndexFunc(board.Items, func(it flow.Item) bool { return it.ID == "I1" })
		item = board.Items[index]
		return item.Status == flow.ItemDone
	})
	if item.DeployStatus == nil || item.DeployStatus.State != flow.StageDone || item.DeployStatus.By != "deploy-watcher" || item.DeployStatus.Link != "https://example.com/pipelines/9" {
		t.Fatalf("deployed item = %+v", item.DeployStatus)
	}
	brief, err := os.ReadFile(seen)
	if err != nil || !bytes.Contains(brief, []byte(`"repositories":["acme/app"]`)) {
		t.Fatalf("adapter brief = %s, %v", brief, err)
	}
	var board api.Board
	if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(board.Loops, func(row supervise.LoopStatus) bool { return row.Name == "stored publisher default/deploy-watcher" })
	if index < 0 || board.Loops[index].Kind != "publish" {
		t.Fatalf("deploy publisher loop missing: %+v", board.Loops)
	}
	if strings.Contains(logs.String(), "app-read-fixture") {
		t.Fatal("GitHub App token leaked into the service log")
	}
}
