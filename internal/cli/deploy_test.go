package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func deployBoardItem(e *env, id string) flow.Item {
	e.T.Helper()
	for _, it := range e.Board().Items {
		if it.ID == id {
			return it
		}
	}
	e.T.Fatalf("item %s missing from board", id)
	return flow.Item{}
}

func TestDeployWatchReportsAdapterResultAndPrintsTextBrief(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployStatus == nil || it.DeployStatus.State != flow.StageQueued {
		t.Fatalf("merged item = %s %+v, want deploying and queued", it.Status, it.DeployStatus)
	}
	saved := filepath.Join(t.TempDir(), "brief.json")
	script := `cp "$METRONOME_BRIEF" "$1"; test "$METRONOME_STAGE" = deploy; test -z "${METRONOME_TOKEN-}"
printf '%s' '{"verdict":"done","summary":"Build 41 is healthy","build":"41","link":"https://example.com/pipelines/41","evidence":["https://example.com/pipelines/41/health"]}' > "$METRONOME_DEPLOY_FILE"`
	text := e.OK("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-ec", script, "sh", saved)
	for _, want := range []string{"claimed a build of 1 item(s) for deploy", "repositories: acme/app", "commit " + clienv.ReleaseTestCommit, "rollout: none", "links:", "https://github.com/acme/app/pull/42"} {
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
	if got.ID != "I1" || !slices.Equal(got.Repositories, []string{"acme/app"}) || len(got.PRs) != 1 || got.PRs[0].MergeCommit != clienv.ReleaseTestCommit || got.PRs[0].Number != 42 || len(got.Links) != 1 || got.Attempts != 1 {
		t.Fatalf("deploy brief item = %+v", got)
	}
	it := deployBoardItem(e, "I1")
	if it.Status != flow.ItemDone || it.DeployStatus == nil || it.DeployStatus.State != flow.StageDone || it.DeployStatus.Link != "https://example.com/pipelines/41" || it.DeployStatus.By != "watcher" {
		t.Fatalf("deployed item = %s %+v", it.Status, it.DeployStatus)
	}
}

func TestDeployWatchFailedCommandReleasesTheBuild(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	if text, code := e.Run("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", "exit 3"); code == 0 || !strings.Contains(text, "deploy watcher failed") {
		t.Fatalf("failed watcher = %d %s", code, text)
	}
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployRunID != "" || it.DeployStatus.State != flow.StageQueued {
		t.Fatalf("item after a failed watcher = %s run %q %+v", it.Status, it.DeployRunID, it.DeployStatus)
	}
}

func TestDeployWatchRefusesAResultHoldingAGitHubToken(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	script := `printf '%s' '{"verdict":"needs_person","ask":"Use ghs_abcdefghijklmnopqrstuvwxyz0123 to look"}' > "$METRONOME_DEPLOY_FILE"`
	text, code := e.Run("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", script)
	if code == 0 || !strings.Contains(text, "contains the GitHub token") || strings.Contains(text, "ghs_abcdefghijklmnopqrstuvwxyz0123") {
		t.Fatalf("token result = %d %s", code, text)
	}
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployRunID != "" || it.DeployStatus.State != flow.StageQueued {
		t.Fatalf("item after a refused result = %s run %q %+v", it.Status, it.DeployRunID, it.DeployStatus)
	}
}

func TestDeployWatchChecksTheWakeWindowLocally(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	script := `printf '%s' '{"verdict":"waiting","summary":"Canary","wake":{"after":"30s"}}' > "$METRONOME_DEPLOY_FILE"`
	text, code := e.Run("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", script)
	if code == 0 || !strings.Contains(text, "invalid deploy result") || !strings.Contains(text, "1 minute and 30 days") {
		t.Fatalf("short wake = %d %s", code, text)
	}
	if it := deployBoardItem(e, "I1"); it.DeployRunID != "" {
		t.Fatalf("a locally refused result kept run %q", it.DeployRunID)
	}
}

func TestDeployWatchReleasesTheBuildWhenTheReportIsRefused(t *testing.T) {
	clock := clienv.NewRunClockAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	e := clienv.NewEnvWithClock(t, store.NewMemory(), clock)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	wake := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	script := `printf '{"verdict":"waiting","summary":"Canary","wake":{"at":"%s"}}' "$1" > "$METRONOME_DEPLOY_FILE"`
	text, code := e.Run("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", script, "sh", wake)
	if code == 0 || !strings.Contains(text, "deploy report refused") {
		t.Fatalf("refused report = %d %s", code, text)
	}
	it := deployBoardItem(e, "I1")
	if it.Status != flow.ItemDeploying || it.DeployRunID != "" {
		t.Fatalf("item after a refused report = %s run %q", it.Status, it.DeployRunID)
	}
}

func TestDeployRecordByHand(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	if text, code := e.Run("outsider", "deploy", "record", "I1"); code == 0 || !strings.Contains(text, "only the item owner") {
		t.Fatalf("outsider record = %d %s", code, text)
	}
	e.OK("pat", "deploy", "record", "I1", "--link", "https://example.com/deploys/7", "--note", "ran the deploy script")
	it := deployBoardItem(e, "I1")
	if it.Status != flow.ItemDone || it.DeployStatus.State != flow.StageDone || it.DeployStatus.By != "pat" || it.DeployStatus.Link != "https://example.com/deploys/7" || !strings.Contains(it.DeployStatus.Line, "ran the deploy script") {
		t.Fatalf("recorded item = %s %+v", it.Status, it.DeployStatus)
	}
}

func TestServeStoredDeployPublisherRunsAdapterWithPublisherCredentials(t *testing.T) {
	clienv.AppFixture(t)
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	script := `test "$GH_TOKEN" = app-read-fixture; test "${METRONOME_GITHUB_APP_PRIVATE_KEY-unset}" = unset; test "$METRONOME_PARAM_PIPELINE" = web
test "$METRONOME_PUBLISHER" = deploy-watcher; test -z "${METRONOME_TOKEN-}${METRONOME_RUN_TOKEN-}"; test "$METRONOME_CREDENTIALS" = none; cp "$METRONOME_BRIEF" "$1"
printf '%s' '{"verdict":"done","summary":"Pipeline 9 is healthy","link":"https://example.com/pipelines/9","evidence":["https://example.com/pipelines/9"]}' > "$METRONOME_DEPLOY_FILE"`
	client, logs := startStoredDeployPublisher(t, dir, []string{"sh", "-ec", script, "sh", seen})
	var item flow.Item
	clienv.WaitFor(t, func() bool {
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

func startStoredDeployPublisher(t *testing.T, dir string, command []string) (api.Client, *clienv.RunOutputBuffer) {
	t.Helper()
	data := map[string]any{
		"version": 1, "actor": "operator", "operators": []string{"operator"},
		"commands": []any{map[string]any{
			"name": "watch-pipeline", "kind": "publish", "command": command,
			"params": []any{map[string]any{"name": "pipeline", "pattern": "[a-z]+", "required": true}},
		}},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}, "release": map[string]any{"deploy": true}}},
	}
	client, logs, _ := clienv.StartStoredLoopService(t, filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json"), data, cli.Deps{})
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
	clienv.RunLoopCLI(t, client, 0, "backlog", "sync", "--workstream", "default", backlog)
	clienv.RunLoopCLI(t, client, 0, "plan", "start", "--workstream", "default", "I1")
	clienv.RunLoopCLI(t, client, 0, "plan", "approve", "I1")
	clienv.RunLoopCLI(t, client, 0, "next", "--runner", "builder")
	clienv.RunLoopCLI(t, client, 0, "submit", "R1", "--branch", "feature")
	clienv.RunLoopCLI(t, client, 0, "--as", "github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "42", "--head", "abc")
	clienv.RunLoopCLI(t, client, 0, "--as", "github", "github", "merged", "--slice", "I1.1", "--by", "owner")
	clienv.RunLoopCLI(t, client, 0, "publisher", "add", "default", "deploy-watcher", "--command", "watch-pipeline", "--stage", "deploy", "--param", "pipeline=web", "--every", "10ms")
	return client, logs
}

func TestServeStoredDeployPublisherRefusesAResultHoldingItsGitHubToken(t *testing.T) {
	clienv.AppFixture(t)
	dir := t.TempDir()
	script := `printf '{"verdict":"done","summary":"healthy %s","evidence":["https://example.com/pipelines/9"]}' "$GH_TOKEN" > "$METRONOME_DEPLOY_FILE"`
	client, logs := startStoredDeployPublisher(t, dir, []string{"sh", "-ec", script})
	var item flow.Item
	var raw []byte
	clienv.WaitFor(t, func() bool {
		var board json.RawMessage
		if client.Get(t.Context(), "/v1/board", &board) != nil {
			return false
		}
		var parsed api.Board
		if json.Unmarshal(board, &parsed) != nil {
			return false
		}
		index := slices.IndexFunc(parsed.Items, func(it flow.Item) bool { return it.ID == "I1" })
		item, raw = parsed.Items[index], board
		return item.DeployStatus != nil && item.DeployStatus.State == flow.StageNeedsPerson
	})
	if item.Status != flow.ItemDeploying || !strings.Contains(item.DeployStatus.Line, "without a verdict") {
		t.Fatalf("item after token results = %s %+v", item.Status, item.DeployStatus)
	}
	if bytes.Contains(raw, []byte("app-read-fixture")) || strings.Contains(logs.String(), "app-read-fixture") {
		t.Fatal("the adapter's GitHub token reached the board or the service log")
	}
}

func TestDeployWatchReportsWithTheClaimedRunToken(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	t.Setenv("METRONOME_RUN_TOKEN", "ambient-run-token")
	e.URL = "http://127.0.0.1:1"
	inner := e.HTTP.Transport
	var reported string
	e.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/deploy-report") {
			reported = req.Header.Get("Authorization")
		}
		return inner.RoundTrip(req)
	})}
	script := `printf '%s' '{"verdict":"done","summary":"Build 41 is healthy","evidence":["https://example.com/pipelines/41"]}' > "$METRONOME_DEPLOY_FILE"`
	e.OK("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", script)
	if !strings.HasPrefix(reported, "Bearer ") || strings.Contains(reported, "ambient-run-token") {
		t.Fatalf("deploy report authorization = %q, want the claimed run's token", reported)
	}
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDone {
		t.Fatalf("item after the report = %s", it.Status)
	}
}

func TestDeployWatchReleasesTheBuildWhenTheBriefCannotBeRead(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	inner := e.HTTP.Transport
	e.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/brief") {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		return inner.RoundTrip(req)
	})}
	if text, code := e.Run("watcher", "deploy", "watch", "--runner", "watcher", "--", "true"); code == 0 {
		t.Fatalf("watch with an unreadable brief = %d %s", code, text)
	}
	e.HTTP.Transport = inner
	if it := deployBoardItem(e, "I1"); it.DeployRunID != "" {
		t.Fatalf("an unreadable brief kept run %q", it.DeployRunID)
	}
}

func TestDeployWatchRedactsTheGitHubTokenInAdapterOutput(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	t.Setenv("GH_TOKEN", "plain-github-token-value")
	script := `echo "stdout token $GH_TOKEN"; echo "stderr token $GH_TOKEN" >&2
printf '%s' '{"verdict":"done","summary":"Build 41 is healthy","evidence":["https://example.com/pipelines/41"]}' > "$METRONOME_DEPLOY_FILE"`
	text := e.OK("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-ec", script)
	if strings.Contains(text, "plain-github-token-value") || !strings.Contains(text, "stdout token [redacted]") || !strings.Contains(text, "stderr token [redacted]") {
		t.Fatalf("adapter output was not redacted:\n%s", text)
	}
}

func TestDeployWatchReportUsesItsOwnRequestID(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	inner := e.HTTP.Transport
	ids := map[string]string{}
	e.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/deploy/claims"):
			ids["claim"] = req.Header.Get(api.HeaderRequestID)
		case strings.HasSuffix(req.URL.Path, "/deploy-report"):
			ids["report"] = req.Header.Get(api.HeaderRequestID)
		}
		return inner.RoundTrip(req)
	})}
	script := `printf '%s' '{"verdict":"done","summary":"Build 41 is healthy","evidence":["https://example.com/pipelines/41"]}' > "$METRONOME_DEPLOY_FILE"`
	e.OK("watcher", "--request-id", "shared-key", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", script)
	if ids["claim"] != "shared-key" || ids["report"] == "" || ids["report"] == ids["claim"] {
		t.Fatalf("request ids = %+v, want the report keyed apart from the claim", ids)
	}
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDone || it.DeployStatus == nil || it.DeployStatus.State != flow.StageDone {
		t.Fatalf("item after the report = %s %+v", it.Status, it.DeployStatus)
	}
}

func TestDeployWatchStoppedMidCheckIsNotAStall(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	inner := e.HTTP.Transport
	var releases []string
	e.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/release") {
			body, _ := io.ReadAll(req.Body)
			releases = append(releases, string(body))
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		return inner.RoundTrip(req)
	})}
	for range 3 {
		started := filepath.Join(t.TempDir(), "started")
		runCtx, cancel := context.WithCancel(t.Context())
		go func() {
			for runCtx.Err() == nil {
				if _, err := os.Stat(started); err == nil {
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		var out bytes.Buffer
		code := cli.RunWithDeps(runCtx, []string{"--server", e.ServerURL(), "--as", "watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", `touch "$1"; sleep 30`, "sh", started}, &out, &out, e.Deps())
		cancel()
		if code == 0 {
			t.Fatalf("a stopped watcher exited 0:\n%s", out.String())
		}
	}
	if len(releases) != 3 || !strings.Contains(releases[0], `"interrupted":true`) {
		t.Fatalf("releases = %q, want three interrupted releases", releases)
	}
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployRunID != "" || it.DeployStatus.State != flow.StageQueued {
		t.Fatalf("item after stopped watchers = %s run %q %+v", it.Status, it.DeployRunID, it.DeployStatus)
	}
	script := `printf '%s' '{"verdict":"done","summary":"Build 41 is healthy","evidence":["https://example.com/pipelines/41"]}' > "$METRONOME_DEPLOY_FILE"`
	e.OK("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-c", script)
}

func TestDeployWatchReleasesTheBuildWhenTheBriefCannotBeStaged(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if text, code := e.Run("watcher", "deploy", "watch", "--runner", "watcher", "--", "true"); code == 0 {
		t.Fatalf("watch without a temporary directory = %d %s", code, text)
	}
	if it := deployBoardItem(e, "I1"); it.DeployRunID != "" {
		t.Fatalf("a brief that could not be staged kept run %q", it.DeployRunID)
	}
}
