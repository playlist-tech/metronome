//go:build unix

package cli_test

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func dispatchSignal(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchFirstSignalDrains(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	cmd := startRun(e, append(dispatchArgs("--"), clitest.Helper(t, "wait", filepath.Join(e.Dir, "ready"), filepath.Join(e.Dir, "go"), "branch", "example")...)...)
	clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "ready")) })
	dispatchSignal(t)
	clienv.WaitFor(t, func() bool { return strings.Contains(cmd.errOut.String(), "waiting for 1 running") })
	writeRemote(e, "go", "")
	cmd.expectExit(t, 0)
	assertRunClosed(e, flow.CloseSubmitted, "example")
	if strings.Count(cmd.errOut.String(), "metronome dispatch: run R2") != 0 {
		t.Fatal(cmd.errOut.String())
	}
}

func TestDispatchSignalsReachGrandchildAndClose(t *testing.T) {
	for _, abort := range []bool{false, true} {
		e := clienv.NewBriefEnv(t)
		if abort {
			transport := e.HTTP.Transport
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if isCloseRequest(req) {
					return nil, errors.New("unavailable")
				}
				return transport.RoundTrip(req)
			})
		}
		cmd := startRun(e, dispatchArgs("--", "sh", "-c", `trap ':' TERM; "$1" trap "$2/ready" "$2/signal"; exit 7`, "sh", clitest.Helper(t)[0], e.Dir)...)
		clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "ready")) })
		dispatchSignal(t)
		clienv.WaitFor(t, func() bool { return strings.Contains(cmd.errOut.String(), "waiting for 1 running") })
		dispatchSignal(t)
		clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "signal")) })
		if abort {
			clienv.WaitFor(t, func() bool { return strings.Contains(cmd.errOut.String(), "retrying in") })
			dispatchSignal(t)
		}
		cmd.expectExit(t, 1)
		if !abort {
			assertRunClosed(e, flow.CloseReleased, "")
		}
	}
}
