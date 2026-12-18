package clienv

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/supervise"
)

type ServeOutput struct {
	io.Writer
	Started chan string
}

func (out ServeOutput) Write(data []byte) (int, error) {
	if strings.HasPrefix(string(data), "metronome serving on ") {
		out.Started <- strings.Fields(string(data))[3]
	}
	return out.Writer.Write(data)
}

func StartStoredLoopService(t *testing.T, db, config string, data map[string]any, deps cli.Deps, extraArgs ...string) (api.Client, *RunOutputBuffer, func()) {
	t.Helper()
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, body, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	started, done := make(chan string, 1), make(chan int, 1)
	var log RunOutputBuffer
	go func() {
		done <- cli.RunWithDeps(ctx, append([]string{"serve", "--config", config, "--addr", "127.0.0.1:0", "--db", db, "--tick", "1h"}, extraArgs...),
			ServeOutput{Writer: &log, Started: started}, &log, deps)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("serve exit %d: %s", code, log.String())
		}
	})
	t.Cleanup(stop)
	select {
	case address := <-started:
		client := api.Client{BaseURL: address, Actor: "owner"}
		WaitFor(t, func() bool { return client.Get(ctx, "/v1/board", new(api.Board)) == nil })
		return client, &log, stop
	case code := <-done:
		done <- code
		t.Fatalf("service did not start: %s", log.String())
		return api.Client{}, nil, nil
	case <-time.After(10 * time.Second):
		t.Fatalf("service did not start: %s", log.String())
		return api.Client{}, nil, nil
	}
}

func RunLoopCLI(t *testing.T, client api.Client, want int, args ...string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := cli.Run(t.Context(), append([]string{"--server", client.BaseURL, "--as", client.Actor}, args...), &out, &errOut); code != want {
		t.Fatalf("%v: exit %d != %d: %s%s", args, code, want, out.String(), errOut.String())
	}
	return out.String() + errOut.String()
}

func ServeSecretFile(t *testing.T, name, value string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal("could not unset", name)
	}
	path := filepath.Join(t.TempDir(), "secret-fixture")
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal("could not write fixture", name)
	}
	t.Setenv(name+"_FILE", path)
}

func WaitServeReady(t *testing.T, client api.Client) {
	t.Helper()
	WaitFor(t, func() bool {
		var status struct{ Status string }
		return client.Get(t.Context(), "/readyz", &status) == nil && status.Status == "ready"
	})
}

func ConfigLoops(board api.Board) []supervise.LoopStatus {
	return slices.DeleteFunc(slices.Clone(board.Loops), func(loop supervise.LoopStatus) bool { return loop.Kind == "flow_health" })
}
