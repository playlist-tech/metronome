//go:build unix

package cliserve_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestDispatchProfileSignalsReachBothStages(t *testing.T) {
	for _, name := range []string{"drain", "terminate"} {
		t.Run(name, func(t *testing.T) {
			e := newProfileEnv(t)
			planReady, executeReady, proceed := filepath.Join(e.Dir, "plan-ready"), filepath.Join(e.Dir, "execute-ready"), filepath.Join(e.Dir, "go")
			path := clienv.ProfileFile(e, map[string]any{
				"plan":    map[string]any{"command": clitest.Helper(t, "wait", planReady, proceed, "plan", profilePlan), "workstream": "example"},
				"execute": map[string]any{"command": clitest.Helper(t, "wait", executeReady, proceed, "branch", "example")},
			})
			cmd := clienv.StartRun(e, "dispatch", "--profile", path)
			clienv.WaitFor(t, func() bool { return clitest.FileExists(planReady) && clitest.FileExists(executeReady) })
			dispatchSignal(t)
			clienv.WaitFor(t, func() bool {
				out := cmd.ErrOut.String()
				const draining = ": metronome dispatch: stopping; waiting for 1 running"
				return strings.Contains(out, "plan"+draining) && strings.Contains(out, "execute"+draining)
			})
			wantPlan, wantExecute := flow.CloseProposed, flow.CloseSubmitted
			if name == "drain" {
				clienv.WriteRemote(e, "go", "")
				cmd.ExpectExit(t, 0)
				assertProfileSummary(t, cmd.ErrOut.String(), "0: plan stopped on signal; execute stopped on signal")
			} else {
				dispatchSignal(t)
				cmd.ExpectExit(t, 1)
				wantPlan, wantExecute = flow.CloseReleased, flow.CloseReleased
			}
			client := api.Client{BaseURL: "http://metronome.test", Actor: "pat", HTTP: e.HTTP}
			closed := map[string]string{}
			for _, id := range []string{"R1", "R2"} {
				var run flow.Run
				if err := client.Get(t.Context(), "/v1/runs/"+id, &run); err != nil || !run.Closed {
					t.Fatalf("run %s not closed: %+v, %v", id, run, err)
				}
				closed[run.SliceID] = run.ClosedReason
			}
			if closed[""] != wantPlan || closed["I1.1"] != wantExecute || len(e.Board().Runs) != 0 {
				t.Fatalf("unexpected run state: %v\n%s", closed, cmd.ErrOut.String())
			}
		})
	}
}

func TestDispatchProfileFailuresWhileDraining(t *testing.T) {
	for _, terminate := range []bool{false, true} {
		name := "child failure"
		if terminate {
			name = "second signal"
		}
		t.Run(name, func(t *testing.T) {
			e := newProfileEnv(t)
			stop := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(stop) })
			transport := e.HTTP.Transport
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/claims" {
					if err := waitProfileBarrier(req.Context(), stop); err != nil {
						return nil, err
					}
					return profileRefusal(""), nil
				}
				return transport.RoundTrip(req)
			})
			ready, proceed := filepath.Join(e.Dir, "plan-ready"), filepath.Join(e.Dir, "go")
			path := profileWithMode(e, "exit", map[string]any{
				"plan":    map[string]any{"command": clitest.Helper(t, "wait", ready, proceed, "exit", "1"), "workstream": "example"},
				"execute": map[string]any{"command": []string{"true"}},
			})
			cmd := clienv.StartRun(e, "dispatch", "--profile", path)
			t.Cleanup(unblock)
			clienv.WaitFor(t, func() bool { return clitest.FileExists(ready) })
			unblock()
			clienv.WaitFor(t, func() bool {
				return strings.Contains(cmd.ErrOut.String(), "execute: metronome dispatch: POST /v1/claims: 403 Forbidden")
			})
			if terminate {
				dispatchSignal(t)
				clienv.WaitFor(t, func() bool {
					return strings.Contains(cmd.ErrOut.String(), "plan: metronome dispatch: stopping; waiting for 1 running")
				})
				assertProfileRunning(t, cmd)
				dispatchSignal(t)
			} else {
				clienv.WriteRemote(e, "go", "")
			}
			cmd.ExpectExit(t, 1)
			out := cmd.ErrOut.String()
			if terminate {
				var run flow.Run
				client := api.Client{BaseURL: e.ServerURL(), Actor: "pat", HTTP: e.HTTP}
				if err := client.Get(t.Context(), "/v1/runs/R1", &run); err != nil || !run.Closed || run.ClosedReason != flow.CloseReleased {
					t.Fatalf("plan run not released after second signal: %+v, %v", run, err)
				}
			} else {
				assertProfileSummary(t, out, "1: plan drained (on_stage_stop exit) with failures while draining; execute stopped itself (claim refused: POST /v1/claims: 403 Forbidden: not allowed)")
			}
		})
	}
}
