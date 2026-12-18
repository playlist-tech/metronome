package cli_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

const pauseStatusPath = "/v1/workstreams/default/dispatchers/build/status"

func readPauseStatus(t *testing.T, client api.Client) flow.DispatcherStatus {
	t.Helper()
	var status flow.DispatcherStatus
	if err := client.Get(t.Context(), pauseStatusPath, &status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestDispatcherPausePersistsAcrossServeRestart(t *testing.T) {
	dir := t.TempDir()
	db, config := filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json")
	data := remoteRestartConfig(dir, "stored", "10ms", "true", 1, nil)
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "add", "default", "build", "--command", "worker", "--runner", "builder", "--remote", "--poll", "10ms", "--idle", "5ms", "--max-idle", "10ms")
	const drained = "paused: true\nopen runs: 0\ndrained: true\n"
	if output := clienv.RunLoopCLI(t, client, 0, "dispatcher", "pause", "default", "build"); output != drained {
		t.Fatal(output)
	}
	seedRemoteRestart(t, client, 1)
	stop()
	client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	clienv.WaitFor(t, func() bool { return strings.Count(log.String(), "dispatcher paused; waiting") >= 3 })
	var board api.Board
	if err := client.Get(t.Context(), "/v1/board", &board); err != nil || len(clienv.ConfigLoops(board)) != 1 || clienv.ConfigLoops(board)[0].Summary != "paused; 0 open runs" {
		t.Fatalf("restarted board health: %+v, %v", clienv.ConfigLoops(board), err)
	}
	for _, ev := range remoteRestartEvents(t, client) {
		if ev.Type == flow.EvSliceClaimed {
			t.Fatalf("paused service issued a claim: %s", ev.Data)
		}
	}
	out := clienv.RunLoopCLI(t, client, 0, "dispatcher", "status", "default", "build", "--json")
	var status flow.DispatcherStatus
	if err := json.Unmarshal([]byte(out), &status); err != nil || !status.Paused || !status.Drained || status.OpenRuns != 0 {
		t.Fatalf("status: %s, %v", out, err)
	}
	out = clienv.RunLoopCLI(t, client, 0, "dispatcher", "list", "default", "--json")
	var list []api.DispatcherView
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || !list[0].Paused {
		t.Fatalf("list: %s, %v", out, err)
	}
	for _, action := range []string{"pause", "resume", "status"} {
		clienv.RunLoopCLI(t, client, 2, "dispatcher", action, "default")
		clienv.RunLoopCLI(t, client, 2, "dispatcher", action, "default", "bad/name")
	}
	out = clienv.RunLoopCLI(t, client, 0, "dispatcher", "resume", "default", "build", "--json")
	if err := json.Unmarshal([]byte(out), &status); err != nil || status.Paused || status.Drained {
		t.Fatalf("resumed status: %s, %v", out, err)
	}
	clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(dir, "R1.token")) })
}

func TestDispatcherPauseReportsHealthAtCapacityAndDrains(t *testing.T) {
	const refresh = 100 * time.Millisecond
	t.Cleanup(cli.SetDispatchStatusRefresh(refresh))
	dir := t.TempDir()
	data := remoteRestartConfig(dir, "config", "10ms", "true", 1, nil)
	client, _, _ := clienv.StartStoredLoopService(t, filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json"), data, cli.Deps{})
	seedRemoteRestart(t, client, 2)
	clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(dir, "R1.token")) })
	out := clienv.RunLoopCLI(t, client, 0, "dispatcher", "pause", "default", "build", "--json")
	var status flow.DispatcherStatus
	if err := json.Unmarshal([]byte(out), &status); err != nil || !status.Paused || status.OpenRuns != 1 || status.Drained {
		t.Fatalf("paused at capacity: %s, %v", out, err)
	}
	waitHealth := func(summary string) {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for {
			var board api.Board
			if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
				t.Fatal(err)
			}
			if len(clienv.ConfigLoops(board)) == 1 && clienv.ConfigLoops(board)[0].Summary == summary {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("health did not refresh to %q at capacity: %+v", summary, clienv.ConfigLoops(board))
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitHealth("paused; 1 open runs")
	if run := remoteRestartRun(t, client, "R1"); run.Closed {
		t.Fatal("pausing closed the active run")
	}
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "resume", "default", "build")
	waitHealth("running 1/1")
	if run := remoteRestartRun(t, client, "R1"); run.Closed {
		t.Fatal("run closed before health reflected resume")
	}
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "pause", "default", "build")
	waitHealth("paused; 1 open runs")
	writeServeConfig(t, filepath.Join(dir, "R1.done"), "")
	clienv.WaitFor(t, func() bool { return readPauseStatus(t, client).Drained })
	pauseSeen := false
	for _, ev := range remoteRestartEvents(t, client) {
		pauseSeen = pauseSeen || ev.Type == flow.EvDispatcherPaused
		if pauseSeen && ev.Type == flow.EvSliceClaimed {
			t.Fatalf("claim followed pause: %s", ev.Data)
		}
	}
	if output := clienv.RunLoopCLI(t, client, 0, "dispatcher", "resume", "default", "build"); !strings.HasPrefix(output, "paused: false\n") {
		t.Fatal(output)
	}
	if status := readPauseStatus(t, client); status.Paused || status.Drained {
		t.Fatalf("resumed status: %+v", status)
	}
	clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(dir, "R2.token")) })
}

func TestDispatcherResumeClearsRemovedFilePause(t *testing.T) {
	dir := t.TempDir()
	db, config := filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json")
	data := remoteRestartConfig(dir, "config", "10ms", "true", 1, nil)
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "pause", "default", "build")
	stop()
	delete(data["workstreams"].([]any)[0].(map[string]any), "dispatch")
	client, _, _ = clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	if status := readPauseStatus(t, client); !status.Drained {
		t.Fatalf("stale pause: %+v", status)
	}
	if output := clienv.RunLoopCLI(t, client, 0, "dispatcher", "resume", "default", "build", "--json"); output != "null\n" {
		t.Fatal(output)
	}
	clienv.RunLoopCLI(t, client, 1, "dispatcher", "status", "default", "build")
}
