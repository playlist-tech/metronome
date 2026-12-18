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

func TestDispatcherPauseReportsHealthAtCapacityAndDrains(t *testing.T) {
	const refresh = 100 * time.Millisecond
	t.Cleanup(cli.SetDispatchStatusRefresh(refresh))
	dir := t.TempDir()
	data := clienv.RemoteRestartConfig(dir, "config", "10ms", "true", 1, nil)
	client, _, _ := clienv.StartStoredLoopService(t, filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json"), data, cli.Deps{})
	clienv.SeedRemoteRestart(t, client, 2)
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
	if run := clienv.RemoteRestartRun(t, client, "R1"); run.Closed {
		t.Fatal("pausing closed the active run")
	}
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "resume", "default", "build")
	waitHealth("running 1/1")
	if run := clienv.RemoteRestartRun(t, client, "R1"); run.Closed {
		t.Fatal("run closed before health reflected resume")
	}
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "pause", "default", "build")
	waitHealth("paused; 1 open runs")
	clienv.WriteServeConfig(t, filepath.Join(dir, "R1.done"), "")
	clienv.WaitFor(t, func() bool { return clienv.ReadPauseStatus(t, client).Drained })
	pauseSeen := false
	for _, ev := range clienv.RemoteRestartEvents(t, client) {
		pauseSeen = pauseSeen || ev.Type == flow.EvDispatcherPaused
		if pauseSeen && ev.Type == flow.EvSliceClaimed {
			t.Fatalf("claim followed pause: %s", ev.Data)
		}
	}
	if output := clienv.RunLoopCLI(t, client, 0, "dispatcher", "resume", "default", "build"); !strings.HasPrefix(output, "paused: false\n") {
		t.Fatal(output)
	}
	if status := clienv.ReadPauseStatus(t, client); status.Paused || status.Drained {
		t.Fatalf("resumed status: %+v", status)
	}
	clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(dir, "R2.token")) })
}
