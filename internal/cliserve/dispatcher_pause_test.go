package cliserve_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestDispatcherPausePersistsAcrossServeRestart(t *testing.T) {
	dir := t.TempDir()
	db, config := filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json")
	data := clienv.RemoteRestartConfig(dir, "stored", "10ms", "true", 1, nil)
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "add", "default", "build", "--command", "worker", "--runner", "builder", "--remote", "--poll", "10ms", "--idle", "5ms", "--max-idle", "10ms")
	const drained = "paused: true\nopen runs: 0\ndrained: true\n"
	if output := clienv.RunLoopCLI(t, client, 0, "dispatcher", "pause", "default", "build"); output != drained {
		t.Fatal(output)
	}
	clienv.SeedRemoteRestart(t, client, 1)
	stop()
	client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	clienv.WaitFor(t, func() bool { return strings.Count(log.String(), "dispatcher paused; waiting") >= 3 })
	var board api.Board
	if err := client.Get(t.Context(), "/v1/board", &board); err != nil || len(clienv.ConfigLoops(board)) != 1 || clienv.ConfigLoops(board)[0].Summary != "paused; 0 open runs" {
		t.Fatalf("restarted board health: %+v, %v", clienv.ConfigLoops(board), err)
	}
	for _, ev := range clienv.RemoteRestartEvents(t, client) {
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

func TestDispatcherResumeClearsRemovedFilePause(t *testing.T) {
	dir := t.TempDir()
	db, config := filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json")
	data := clienv.RemoteRestartConfig(dir, "config", "10ms", "true", 1, nil)
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "pause", "default", "build")
	stop()
	delete(data["workstreams"].([]any)[0].(map[string]any), "dispatch")
	client, _, _ = clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	if status := clienv.ReadPauseStatus(t, client); !status.Drained {
		t.Fatalf("stale pause: %+v", status)
	}
	if output := clienv.RunLoopCLI(t, client, 0, "dispatcher", "resume", "default", "build", "--json"); output != "null\n" {
		t.Fatal(output)
	}
	clienv.RunLoopCLI(t, client, 1, "dispatcher", "status", "default", "build")
}
