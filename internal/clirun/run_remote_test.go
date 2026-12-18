package clirun_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

const remoteReleaseReport = `{"outcome":"released","summary":"Deployment verified","evidence":"https://example.com/deployments/42"}`

func TestRunRemoteReleaseResults(t *testing.T) {
	for _, tc := range []struct {
		name, status, report, outcome, note string
		ask                                 flow.AskType
	}{
		{name: "released", status: "succeeded", report: remoteReleaseReport, outcome: "released", ask: flow.AskVerify},
		{name: "reported failure", status: "succeeded", report: `{"outcome":"failed","reason":"Unhealthy"}`, outcome: "failed", ask: flow.AskDecide},
		{name: "reported waiting", status: "succeeded", report: releaseWaitingReport, outcome: "waiting"},
		{name: "reported needs person", status: "succeeded", report: releaseNeedsPersonReport, outcome: "needs_person", ask: flow.AskDecide},
		{name: "empty", status: "succeeded", note: "invalid release report"},
		{name: "invalid", status: "succeeded", report: `{"outcome":"released"}`, note: "invalid release report"},
		{name: "platform failure", status: "failed Unavailable", report: remoteReleaseReport, note: "remote task T1 failed: Unavailable"},
		{name: "platform cancellation", status: "cancelled Interrupted", report: remoteReleaseReport, note: "remote task T1 cancelled: Interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := clienv.NewReleaseServiceEnv(t)
			clienv.SeedRelease(e)
			clienv.WriteRemote(e, "release", tc.report)
			clienv.WriteRemote(e, "state", tc.status)
			args := append([]string{"run", "--stage", "release"}, clienv.RemoteArgs(e)[1:]...)
			out, code := e.Run("releaser", args...)
			client := api.Client{BaseURL: e.ServerURL()}
			run := clienv.RemoteRestartRun(t, client, "R2")
			board := e.Board()
			var history flow.ReleaseHistory
			if err := client.Get(t.Context(), "/v1/items/I1/release-history", &history); err != nil || len(history.Attempts) != 1 || history.Attempts[0].RunID != "R2" {
				t.Fatalf("unexpected release history: %+v, %v", history, err)
			}
			if tc.outcome != "" {
				asked := len(board.Flags) == 1 && board.Flags[0].Ask == tc.ask && board.Flags[0].Owner == "pat"
				if tc.ask == "" {
					asked = len(board.Flags) == 0
				}
				if code != 0 || run.ClosedReason != flow.CloseReported || history.Attempts[0].Outcome != tc.outcome || !asked {
					t.Fatalf("exit %d, run %+v, asks %+v: %s", code, run, board.Flags, out)
				}
				switch tc.outcome {
				case flow.ReleaseOutcomeWaiting:
					wantReleaseWaiting(t, e)
				case flow.ReleaseOutcomeNeedsPerson:
					wantReleaseNeedsPerson(t, e)
				}
			} else if code != 1 || run.ClosedReason != flow.CloseReleased || history.Attempts[0].Outcome != "dropped" ||
				len(board.Flags) != 0 || !strings.Contains(out, tc.note) || !strings.Contains(run.LastNote, tc.note) {
				t.Fatalf("exit %d, run %+v, asks %+v: %s", code, run, board.Flags, out)
			}
		})
	}
}

func TestDispatchRemoteReleaseReportedFailureIsDispatchSuccess(t *testing.T) {
	e := clienv.NewReleaseServiceEnv(t)
	clienv.SeedRelease(e)
	clienv.WriteRemote(e, "release", `{"outcome":"failed","reason":"Unhealthy"}`)
	clienv.WriteRemote(e, "state", "succeeded")
	args := append([]string{"dispatch", "--stage", "release", "--max-failures", "1"}, clienv.RemoteArgs(e)[1:]...)
	deps := e.Deps()
	deps.Wait = func(_ context.Context, delay time.Duration) error {
		if delay == 10*time.Millisecond {
			return nil
		}
		return context.Canceled
	}
	var output clienv.RunOutputBuffer
	if code := cli.RunWithDeps(t.Context(), append([]string{"--server", e.ServerURL(), "--as", "releaser"}, args...), &output, &output, deps); code != 0 || !strings.Contains(output.String(), "run R2 reported") || strings.Contains(output.String(), "consecutive failed runs") {
		t.Fatalf("exit %d: %s", code, output.String())
	}
}

func waitPolls(e *env, want int) {
	e.T.Helper()
	clienv.WaitFor(e.T, func() bool {
		data, _ := os.ReadFile(filepath.Join(e.Dir, "polls"))
		count, _ := strconv.Atoi(string(data))
		return count >= want
	})
}

func checkRemoteDrop(e *env, note string) {
	e.T.Helper()
	clienv.AssertRunClosed(e, flow.CloseReleased, "")
	client := api.Client{BaseURL: "http://example.com", HTTP: e.HTTP}
	var run flow.Run
	if err := client.Get(e.T.Context(), "/v1/runs/R1", &run); err != nil {
		e.T.Fatal(err)
	}
	slice := e.Board().Slices[0]
	if slice.Status != flow.SliceStalled || !slice.HoldsExecute || !slice.HoldsReview || !strings.Contains(run.LastNote, note) || len(run.LastNote) > 500 {
		e.T.Fatalf("slice %+v, note %q", slice, run.LastNote)
	}
}

func TestRemoteFinishes(t *testing.T) {
	for _, branch := range []string{"", "example/finished"} {
		t.Run("branch="+branch, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			t.Setenv("METRONOME_TASK", "stale")
			e.OK("operator", "workstream", "set", "default", "--run-as", "svc-example")
			cmd := clienv.StartRun(e, clienv.RemoteArgs(e)...)
			waitPolls(e, 2)
			clienv.WaitFor(t, func() bool { return strings.Contains(e.OK("pat", "events"), "\theartbeat\t") })
			clienv.WriteRemote(e, "branch", branch)
			clienv.WriteRemote(e, "state", "succeeded")
			cmd.ExpectExit(t, 0)
			var submit clitest.HelperEnvironment
			data, err := os.ReadFile(filepath.Join(e.Dir, "env.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &submit); err != nil {
				t.Fatal(err)
			}
			if _, exists := submit.Vars["METRONOME_TASK"]; exists || submit.Vars["METRONOME_RUN_AS"] != "svc-example" {
				t.Fatal("wrong submit environment")
			}
			identity, err := os.ReadFile(filepath.Join(e.Dir, "identity"))
			if cmd.Out.String() != "" || string(identity) != "svc-example" || err != nil {
				t.Fatal(cmd.Out.String(), string(identity), err)
			}
			if branch == "" {
				checkRemoteDrop(e, "")
			} else {
				clienv.AssertRunClosed(e, flow.CloseSubmitted, branch)
			}
		})
	}
}

func TestRemoteFailure(t *testing.T) {
	for _, state := range []string{"failed", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			clienv.WriteRemote(e, "state", state+" by platform "+strings.Repeat("é", 512))
			out, code := e.Run("pat", clienv.RemoteArgs(e)...)
			if code != 1 || !strings.Contains(out, "dropped R1") {
				t.Fatal(code, out)
			}
			checkRemoteDrop(e, "remote task T1 "+state+": by platform")
		})
	}
}

func TestRemoteLease(t *testing.T) {
	for _, serviceSide := range []bool{true, false} {
		t.Run(fmt.Sprintf("service=%t", serviceSide), func(t *testing.T) {
			clock := clienv.NewRunClock()
			e := clienv.NewBriefEnvWithClock(t, clock)
			transport := e.HTTP.Transport
			var offline atomic.Bool
			offline.Store(true)
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/heartbeat") && offline.Load() {
					return nil, errors.New("unavailable")
				}
				return transport.RoundTrip(req)
			})
			cmd := clienv.StartRun(e, clienv.RemoteArgs(e)...)
			waitPolls(e, 1)
			clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "unavailable") })
			clock.Advance(flow.DefaultConfig().Lease + time.Second)
			if serviceSide {
				e.OK("pat", "tick")
				offline.Store(false)
			} else {
				clock.Advance(time.Minute)
			}
			cmd.ExpectExit(t, 1)
			if !strings.Contains(cmd.ErrOut.String(), "T1") || !strings.Contains(cmd.ErrOut.String(), "lease_expired") {
				t.Fatal(cmd.ErrOut.String())
			}
			if !serviceSide {
				e.OK("pat", "tick")
			}
			clienv.AssertRunClosed(e, flow.CloseLeaseExpired, "")
			if e.Board().Slices[0].Status != flow.SliceStalled {
				t.Fatal("slice not stalled")
			}
		})
	}
}

func TestRemoteSucceedsAfterLeaseExpired(t *testing.T) {
	for _, name := range []string{"submit sees closure", "renewal sees closure"} {
		t.Run(name, func(t *testing.T) {
			clock := clienv.NewRunClock()
			e := clienv.NewBriefEnvWithClock(t, clock)
			transport := e.HTTP.Transport
			var hold atomic.Bool
			var once sync.Once
			held := make(chan struct{})
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/heartbeat") {
					if !hold.Load() {
						return nil, errors.New("unavailable")
					}
					once.Do(func() { close(held) })
					select {
					case <-req.Context().Done():
						return transport.RoundTrip(req.Clone(context.Background()))
					case <-time.After(10 * time.Second):
						return nil, errors.New("timed out waiting for heartbeat cancellation")
					}
				}
				return transport.RoundTrip(req)
			})
			cmd := clienv.StartRun(e, clienv.RemoteArgs(e)...)
			waitPolls(e, 1)
			clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "unavailable") })
			clock.Advance(flow.DefaultConfig().Lease + time.Second)
			e.OK("pat", "tick")
			if name == "renewal sees closure" {
				hold.Store(true)
				select {
				case <-held:
				case <-time.After(10 * time.Second):
					t.Fatal("heartbeat was not held")
				}
			}
			clienv.WriteRemote(e, "branch", "example/finished")
			clienv.WriteRemote(e, "state", "succeeded")
			cmd.ExpectExit(t, 1)
			stderr := cmd.ErrOut.String()
			if !strings.Contains(stderr, "branch example/finished was not submitted") || !strings.HasSuffix(strings.TrimSpace(stderr), "under the new run") {
				t.Fatal(stderr)
			}
			clienv.AssertRunClosed(e, flow.CloseLeaseExpired, "")
			if e.Board().Slices[0].Status != flow.SliceStalled {
				t.Fatal("slice not stalled")
			}
		})
	}
}

func TestRemoteSubmitErrors(t *testing.T) {
	for _, text := range []string{"", "bad", `{"task":"","status":["unused"]}`, `{"task":"T1","status":[]}`, `{"task":"T1","status":[""]}`, `{"task":"T1","status":["unused"]} {}`, `{"task":"bad\nref","status":["unused"]}`, strings.Repeat(" ", 65536) + `{"task":"T1","status":["unused"]}`} {
		e := clienv.NewBriefEnv(t)
		out, code := e.Run("pat", clienv.RemoteArgs(e, "stdout", text)...)
		if code != 1 || !strings.Contains(out, "remote submit printed no valid task") || strings.Contains(out, "polling every") {
			t.Fatal(code, out)
		}
		checkRemoteDrop(e, "")
	}
	e := clienv.NewBriefEnv(t)
	if out, code := e.Run("pat", clienv.RemoteArgs(e, "exit", "3")...); code != 3 {
		t.Fatal(out, code)
	}
	checkRemoteDrop(e, "")
}

func TestRemoteStatusErrors(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	clienv.WriteRemote(e, "fail-exit", "3")
	if out, code := e.Run("pat", clienv.RemoteArgs(e)...); code != 1 {
		t.Fatal(out, code)
	}
	checkRemoteDrop(e, "status command failed 5 times")
	e = clienv.NewBriefEnv(t)
	for index, state := range []string{"", "running\nfailed bad", "unknown", strings.Repeat("a", 65537), "running", "unknown", "succeeded"} {
		clienv.WriteRemote(e, fmt.Sprintf("state-%d", index+1), state)
	}
	clienv.WriteRemote(e, "branch", "example/finished")
	e.OK("pat", clienv.RemoteArgs(e)...)
	clienv.AssertRunClosed(e, flow.CloseSubmitted, "example/finished")
}

func TestRemoteInterrupted(t *testing.T) {
	for _, external := range []bool{false, true} {
		e := clienv.NewBriefEnv(t)
		clienv.WriteRemote(e, "trap", "")
		cmd := clienv.StartRun(e, clienv.RemoteArgs(e)...)
		clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "ready")) })
		if external {
			e.OK("pat", "drop", "R1")
			cmd.ExpectExit(t, 0)
			clienv.AssertRunClosed(e, flow.CloseReleased, "")
		} else {
			cmd.Cancel()
			cmd.ExpectExit(t, 143)
			checkRemoteDrop(e, "stopped waiting for remote task T1")
		}
		if !clitest.FileExists(filepath.Join(e.Dir, "signal")) || !strings.Contains(cmd.ErrOut.String(), "T1") {
			t.Fatal(cmd.ErrOut.String())
		}
	}
}

func TestRemoteClosedDuringSubmit(t *testing.T) {
	for _, tc := range []struct {
		name string
		tail []string
		code int
		want string
	}{
		{"submitted", nil, 0, "T1"},
		{"failed submit", []string{"exit", "3"}, 3, ""},
		{"invalid output", []string{"stdout", "bad"}, 1, "remote submit printed no valid task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			tail := tc.tail
			if tail == nil {
				tail = []string{"remote-submit", e.Dir}
			}
			ready := filepath.Join(e.Dir, "ready")
			submit := append([]string{"wait", ready, filepath.Join(e.Dir, "release")}, tail...)
			cmd := clienv.StartRun(e, clienv.RemoteArgs(e, submit...)...)
			clienv.WaitFor(t, func() bool { return clitest.FileExists(ready) })
			e.OK("pat", "drop", "R1")
			clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "stopped renewing") })
			clienv.WriteRemote(e, "release", "")
			cmd.ExpectExit(t, tc.code)
			stderr := cmd.ErrOut.String()
			if clitest.FileExists(filepath.Join(e.Dir, "polls")) || strings.Contains(stderr, `remote task ""`) || strings.Contains(stderr, "polling every") || !strings.Contains(stderr, tc.want) {
				t.Fatal(stderr)
			}
			clienv.AssertRunClosed(e, flow.CloseReleased, "")
		})
	}
}

func TestRemoteFlagUsage(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	for _, flags := range [][]string{{"--poll", "1s"}, {"--remote", "--poll", "0"}} {
		args := append([]string{"run", "--runner", "example"}, flags...)
		out, code := e.Run("pat", append(args, "--", "unused")...)
		if code != 2 || !strings.Contains(out, "--poll") {
			t.Fatal(out, code)
		}
	}
	if strings.Contains(e.OK("pat", "events"), flow.EvSliceClaimed) {
		t.Fatal("usage error claimed work")
	}
}
