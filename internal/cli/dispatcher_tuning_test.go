package cli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestServeStoredDispatcherTunesConcurrencyWithoutReclaim(t *testing.T) {
	t.Run("prompt-reconcile", func(t *testing.T) { testStoredDispatcherTunesConcurrency(t, 0) })
	// A slow stored-loop reconcile delays the lowered limit reaching the running loop; the test must
	// wait for the loop to observe it rather than assume it applies when the set returns.
	t.Run("slow-reconcile", func(t *testing.T) { testStoredDispatcherTunesConcurrency(t, time.Second) })
}

func testStoredDispatcherTunesConcurrency(t *testing.T, reconcileDelay time.Duration) {
	dir := t.TempDir()
	status := []string{"sh", "-ec", `printf '.\n' >> "$1/$METRONOME_RUN_ID.polls"
 if [ -f "$1/$METRONOME_RUN_ID.done" ]; then
 printf '%s\n' example/finished > "$METRONOME_BRANCH_FILE"
 printf '%s\n' succeeded
 else printf '%s\n' running; fi`, "sh", dir}
	data := clienv.RemoteRestartConfig(dir, "stored", "5ms", "true", 1, status)
	// Installed before the service starts so the hook is restored only after the service has stopped.
	var slow atomic.Bool
	t.Cleanup(cli.SetBeforeStoredReconcileHook(func(context.Context) {
		if slow.CompareAndSwap(true, false) {
			time.Sleep(reconcileDelay)
		}
	}))
	client, logs, _ := clienv.StartStoredLoopService(t, filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json"), data, cli.Deps{})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	clienv.SeedRemoteRestart(t, client, 4)
	clienv.RunLoopCLI(t, client, 0, "dispatcher", "add", "default", "build", "--command", "worker", "--runner", "builder", "--remote", "--poll", "5ms", "--idle", "5ms", "--max-idle", "10ms")
	submitted := func() []string {
		raw, _ := os.ReadFile(filepath.Join(dir, "submits"))
		return strings.Fields(string(raw))
	}
	clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(dir, "R1.polls")) })
	var original flow.Run
	if err := client.Get(t.Context(), "/v1/runs/R1", &original); err != nil {
		t.Fatal(err)
	}
	var defs []api.DispatcherView
	if err := client.Get(t.Context(), "/v1/workstreams/default/dispatchers", &defs); err != nil {
		t.Fatal(err)
	}
	revision := defs[0].Revision
	set := func(patch flow.DispatcherPatch, affected []string) {
		t.Helper()
		var result flow.Result
		if err := client.Post(t.Context(), "/v1/workstreams/default/dispatchers/build", "", patch, &result); err != nil {
			t.Fatal(err)
		}
		if result.Dispatcher == nil || result.Dispatcher.Outcome != "applied_in_place" || !slices.Equal(result.Dispatcher.AffectedRuns, affected) || len(result.Dispatcher.PendingRuns) != 0 {
			t.Fatalf("set = %+v", result)
		}
	}
	set(flow.DispatcherPatch{Concurrency: new(3), SourcePatch: flow.SourcePatch{Every: new("1m")}}, []string{"R1"})
	clienv.WaitFor(t, func() bool { return len(submitted()) == 3 && clitest.FileExists(filepath.Join(dir, "R3.polls")) })
	if got := clienv.RemoteRestartRun(t, client, "R1"); got.Closed || got.ID != original.ID {
		t.Fatalf("original run changed: %+v", got)
	}
	var board api.Board
	clienv.WaitFor(t, func() bool {
		return client.Get(t.Context(), "/v1/board", &board) == nil && len(clienv.ConfigLoops(board)) == 1 && clienv.ConfigLoops(board)[0].EverySeconds == 60
	})
	slow.Store(reconcileDelay > 0)
	// The lowered limit reaches the running loop asynchronously, through the stored-loop reconcile that
	// also publishes every_seconds. Changing every in the same set and waiting for the board to report it
	// proves the loop's tuning holds concurrency 1 before any run finishes and frees a slot.
	set(flow.DispatcherPatch{Concurrency: new(1), SourcePatch: flow.SourcePatch{Every: new("2m")}}, []string{"R1", "R2", "R3"})
	clienv.WaitFor(t, func() bool {
		return client.Get(t.Context(), "/v1/board", &board) == nil && len(clienv.ConfigLoops(board)) == 1 && clienv.ConfigLoops(board)[0].EverySeconds == 120
	})
	if got := submitted(); len(got) != 3 {
		t.Fatalf("claimed above lowered limit: %v", got)
	}
	for _, id := range []string{"R1", "R2"} {
		clienv.WriteServeConfig(t, filepath.Join(dir, id+".done"), "")
		clienv.WaitFor(t, func() bool { return clienv.RemoteRestartRun(t, client, id).Closed })
		raw, _ := os.ReadFile(filepath.Join(dir, "R3.polls"))
		count := len(raw)
		clienv.WaitFor(t, func() bool { raw, _ := os.ReadFile(filepath.Join(dir, "R3.polls")); return len(raw) > count+4 })
		if len(submitted()) != 3 {
			t.Fatalf("claimed above lowered limit: %v", submitted())
		}
	}
	clienv.WriteServeConfig(t, filepath.Join(dir, "R3.done"), "")
	clienv.WaitFor(t, func() bool { return len(submitted()) == 4 })
	ids := submitted()
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"R1", "R2", "R3", "R4"}) {
		t.Fatalf("duplicate submit: %v", ids)
	}
	if err := client.Get(t.Context(), "/v1/workstreams/default/dispatchers", &defs); err != nil || defs[0].Revision != revision {
		t.Fatalf("definition restarted: %+v, %v", defs, err)
	}
	for _, ev := range clienv.RemoteRestartEvents(t, client) {
		if ev.Type != flow.EvRunClosed {
			continue
		}
		var p struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(ev.Data, &p) != nil || p.Reason != flow.CloseSubmitted {
			t.Fatalf("tuning closed a run: %+v", ev)
		}
	}
}
