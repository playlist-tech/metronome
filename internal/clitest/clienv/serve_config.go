package clienv

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/flow"
)

func NewReleaseServiceEnv(t *testing.T) *Env {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan string, 1)
	done := make(chan int, 1)
	config := filepath.Join(dir, "config.json")
	if err := os.WriteFile(config, []byte(`{"version":1,"actor":"metronome","operators":["operator"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var log RunOutputBuffer
	go func() {
		done <- cli.Run(ctx, []string{"serve", "--addr", "127.0.0.1:0", "--db", filepath.Join(dir, "metronome.db"), "--config", config}, ServeOutput{Writer: &log, Started: started}, &log)
	}()
	t.Cleanup(func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("serve exited %d: %s", code, log.String())
		}
	})
	probeCtx, stopProbe := context.WithTimeout(ctx, 5*time.Second)
	defer stopProbe()
	var address string
	select {
	case address = <-started:
	case <-probeCtx.Done():
		t.Fatal("serve did not start:", log.String())
	}
	client := api.Client{BaseURL: address}
	for {
		var readiness struct{ Status string }
		err := client.Get(probeCtx, "/readyz", &readiness)
		if err == nil && readiness.Status == "ready" {
			return &Env{T: t, Dir: dir, URL: address}
		}
		select {
		case <-probeCtx.Done():
			t.Fatalf("serve did not become ready: %+v, %v\n%s", readiness, err, log.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func StartConfiguredReleaseService(t *testing.T, db, config string) (api.Client, func()) {
	t.Helper()
	client, _, stop := StartConfiguredService(t, db, config)
	return client, stop
}

func WriteServeConfig(t *testing.T, path, config string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
}

func WorkstreamViews(t *testing.T, client api.Client) []flow.WorkstreamView {
	t.Helper()
	var views []flow.WorkstreamView
	if err := client.Get(t.Context(), "/v1/workstreams", &views); err != nil {
		t.Fatal(err)
	}
	return views
}

func WorkstreamList(t *testing.T, client api.Client, flags ...string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{"--server", client.BaseURL, "--as", client.Actor, "workstream", "list"}, flags...)
	if code := cli.Run(t.Context(), args, &out, &errOut); code != 0 {
		t.Fatalf("workstream list exited %d: %s", code, errOut.String())
	}
	return out.String()
}

func CreateRuntimeWorkstream(t *testing.T, client api.Client) {
	t.Helper()
	if err := client.Post(t.Context(), "/v1/workstreams", "", api.WorkstreamCreateRequest{Name: "runtime"}, nil); err != nil {
		t.Fatal(err)
	}
}

func ScheduledManager(name, every string, cap int, script string, args ...string) map[string]any {
	return map[string]any{"name": name, "manager": map[string]any{
		"every": every, "max_failures": cap, "command": append([]string{"sh", "-ec", script, "sh"}, args...),
	}}
}

func StartManagerServe(t *testing.T, db string, streams ...map[string]any) (api.Client, *RunOutputBuffer) {
	t.Helper()
	return StartManagerServeWith(t, db, cli.Deps{}, streams...)
}

func WaitManagerState(t *testing.T, client api.Client, ws, state string) api.Board {
	t.Helper()
	var board api.Board
	WaitFor(t, func() bool {
		board = api.Board{}
		return client.Get(t.Context(), "/v1/board?workstream="+ws, &board) == nil &&
			len(ConfigLoops(board)) == 1 && ConfigLoops(board)[0].State == state
	})
	loop := ConfigLoops(board)[0]
	if loop.Kind != "manager" || loop.Name != "manager "+ws || loop.Workstream != ws {
		t.Fatalf("unexpected loop: %+v", loop)
	}
	return board
}

func StartConfiguredService(t *testing.T, db, config string) (api.Client, *RunOutputBuffer, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	started, done := make(chan string, 1), make(chan int, 1)
	var log RunOutputBuffer
	go func() {
		done <- cli.Run(ctx, []string{"serve", "--config", config, "--addr", "127.0.0.1:0", "--db", db, "--tick", "1h"},
			ServeOutput{Writer: &log, Started: started}, &log)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("serve exited %d: %s", code, log.String())
		}
	})
	t.Cleanup(stop)
	probe, stopProbe := context.WithTimeout(ctx, 5*time.Second)
	defer stopProbe()
	var client api.Client
	select {
	case address := <-started:
		client = api.Client{BaseURL: address, Actor: "owner"}
	case code := <-done:
		done <- code
		t.Fatalf("serve exited before listening: %s", log.String())
	case <-probe.Done():
		t.Fatalf("serve did not start: %s", log.String())
	}
	WaitFor(t, func() bool {
		var readiness struct{ Status string }
		return client.Get(probe, "/readyz", &readiness) == nil && readiness.Status == "ready"
	})
	return client, &log, stop
}

func StartManagerServeWith(t *testing.T, db string, deps cli.Deps, streams ...map[string]any) (api.Client, *RunOutputBuffer) {
	t.Helper()
	config := filepath.Join(t.TempDir(), "config.json")
	data, err := json.Marshal(map[string]any{"version": 1, "actor": "pat", "workstreams": streams})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	started, done := make(chan string, 1), make(chan int, 1)
	var log RunOutputBuffer
	go func() {
		done <- cli.RunWithDeps(ctx, []string{"serve", "--config", config, "--addr", "127.0.0.1:0", "--db", db, "--tick", "1h"},
			ServeOutput{Writer: &log, Started: started}, &log, deps)
	}()
	t.Cleanup(func() {
		cancel()
		if code := <-done; code != 0 {
			t.Error(code, log.String())
		}
	})
	select {
	case address := <-started:
		return api.Client{BaseURL: address, Actor: "pat"}, &log
	case <-ctx.Done():
		t.Fatal("service did not start:", log.String())
		return api.Client{}, nil
	}
}
