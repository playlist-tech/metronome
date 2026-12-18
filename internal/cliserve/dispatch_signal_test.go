//go:build unix

package cliserve_test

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
	cmd := clienv.StartRun(e, append(clienv.DispatchArgs("--"), clitest.Helper(t, "wait", filepath.Join(e.Dir, "ready"), filepath.Join(e.Dir, "go"), "branch", "example")...)...)
	clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "ready")) })
	dispatchSignal(t)
	clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "waiting for 1 running") })
	clienv.WriteRemote(e, "go", "")
	cmd.ExpectExit(t, 0)
	clienv.AssertRunClosed(e, flow.CloseSubmitted, "example")
	if strings.Count(cmd.ErrOut.String(), "metronome dispatch: run R2") != 0 {
		t.Fatal(cmd.ErrOut.String())
	}
}

func TestDispatchSignalsReachGrandchildAndClose(t *testing.T) {
	for _, abort := range []bool{false, true} {
		e := clienv.NewBriefEnv(t)
		if abort {
			transport := e.HTTP.Transport
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if clienv.IsCloseRequest(req) {
					return nil, errors.New("unavailable")
				}
				return transport.RoundTrip(req)
			})
		}
		cmd := clienv.StartRun(e, clienv.DispatchArgs("--", "sh", "-c", `trap ':' TERM; "$1" trap "$2/ready" "$2/signal"; exit 7`, "sh", clitest.Helper(t)[0], e.Dir)...)
		clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "ready")) })
		dispatchSignal(t)
		clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "waiting for 1 running") })
		dispatchSignal(t)
		clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "signal")) })
		if abort {
			clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "retrying in") })
			dispatchSignal(t)
		}
		cmd.ExpectExit(t, 1)
		if !abort {
			clienv.AssertRunClosed(e, flow.CloseReleased, "")
		}
	}
}
