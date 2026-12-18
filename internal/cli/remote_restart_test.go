package cli_test

import (
	"context"
	"os"
	"path/filepath"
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

func TestServeRemoteStoredDefinitionChangeBeforeShutdown(t *testing.T) {
	for _, operation := range []string{"replace", "remove"} {
		t.Run(operation, func(t *testing.T) {
			dir := t.TempDir()
			db, config := filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json")
			data := clienv.RemoteRestartConfig(dir, "stored", "10ms", "true", 1, nil)
			clienv.WriteServeConfig(t, filepath.Join(dir, "block"), "")
			var hold atomic.Bool
			held := make(chan struct{})
			t.Cleanup(cli.SetBeforeStoredReconcileHook(func(ctx context.Context) {
				if hold.Load() {
					close(held)
					<-ctx.Done()
				}
			}))
			client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
			clienv.SeedRemoteRestart(t, client, 1)
			clienv.RunLoopCLI(t, client, 0, "dispatcher", "add", "default", "build", "--command", "worker", "--runner", "builder", "--remote", "--poll", "10ms", "--idle", "5ms", "--max-idle", "10ms")
			clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(dir, "status-blocked")) })
			hold.Store(true)
			path := "/v1/workstreams/default/dispatchers/build"
			var body any = flow.DispatcherPatch{Assigned: new(true)}
			if operation == "remove" {
				path += "/remove"
				body = struct{}{}
			}
			var result flow.Result
			if err := client.Post(t.Context(), path, "change", body, &result); err != nil {
				t.Fatal(err)
			}
			select {
			case <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("reconcile did not reach the hold")
			}
			if operation == "replace" {
				if len(result.Events) != 1 || result.Events[0].Type != flow.EvDispatcherUpdatePending {
					t.Fatalf("change = %+v", result)
				}
				clienv.RunLoopCLI(t, client, 0, "dispatcher", "set", "default", "build", "--link-template", "https://example.com/pending/{task}")
				stop()
				hold.Store(false)
				client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
				clienv.WaitFor(t, func() bool { return strings.Contains(log.String(), "resumed polling") })
				var board api.Board
				if err := client.Get(t.Context(), "/v1/board", &board); err != nil || len(board.Runs) != 1 || board.Runs[0].RemoteURL != "https://example.com/pending/T1" {
					t.Fatalf("pending template lost on restart: %+v %v", board.Runs, err)
				}
				var defs []api.DispatcherView
				if err := client.Get(t.Context(), "/v1/workstreams/default/dispatchers", &defs); err != nil || len(defs) != 1 || defs[0].Pending == nil || !defs[0].Pending.Spec.Assigned || defs[0].Pending.Spec.LinkTemplate != "https://example.com/pending/{task}" {
					t.Fatalf("pending update lost on restart: %+v %v", defs, err)
				}
				raw, err := os.ReadFile(filepath.Join(dir, "submits"))
				if err != nil || string(raw) != "R1\n" {
					t.Fatalf("pending restart duplicated submission: %q %v", raw, err)
				}
				if run := clienv.RemoteRestartRun(t, client, "R1"); run.Closed {
					t.Fatalf("pending run closed on restart: %+v", run)
				}
				return
			}
			if len(result.Events) != 2 || result.Events[1].Type != flow.EvRunClosed || !strings.Contains(string(result.Events[1].Data), "remote task T1") {
				t.Fatalf("change result = %+v", result)
			}
			stop()
			hold.Store(false)
			client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
			if run := clienv.RemoteRestartRun(t, client, "R1"); run.ClosedReason != flow.CloseReleased || !strings.Contains(run.LastNote, "remote task T1") {
				t.Fatalf("released run = %+v", run)
			}
			if strings.Contains(log.String(), "resumed polling") {
				t.Fatal(log.String())
			}
		})
	}
}
