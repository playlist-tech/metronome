//go:build unix

package clirun_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
)

func TestRunSignalStopsCloseRetry(t *testing.T) {
	clock := clienv.NewRunClock()
	e := clienv.NewBriefEnvWithClock(t, clock)
	handler := e.HTTP.Transport.(clienv.HandlerTransport).Handler
	e.HTTP.Transport = clienv.HandlerTransport{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if clienv.IsCloseRequest(r) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	})}
	deps := e.Deps()
	deps.Wait = func(ctx context.Context, delay time.Duration) error {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
			t.Fatal("signal did not cancel close")
			return errors.New("signal timeout")
		}
	}
	var out bytes.Buffer
	args := append([]string{"--server", "http://metronome.test", "--as", "laptop", "run", "--runner", "laptop", "--"}, clitest.Helper(t, "branch", "metronome/I1.1")...)
	code := cli.RunWithDeps(context.Background(), args, &out, &out, deps)
	if code != 1 || !strings.Contains(out.String(), "gave up submitting run R1 on branch metronome/I1.1") || !strings.Contains(out.String(), "(signal)") {
		t.Fatalf("exit %d: %s", code, &out)
	}
}
