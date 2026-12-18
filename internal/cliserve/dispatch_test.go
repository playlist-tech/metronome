package cliserve_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func TestDispatchUsage(t *testing.T) {
	e := clienv.NewEnv(t)
	for _, options := range []string{"--concurrency 0", "--concurrency 65", "--idle 6m", "--max-idle 0s", "--max-failures 0", "--slice I1.1", "--item I1", "--stage plan --open-pr", "--poll 2s", "--stage other"} {
		args := append(clienv.DispatchArgs(strings.Fields(options)...), "--", "true")
		if out, code := e.Run("pat", args...); code != 2 {
			t.Fatal(args, code, out)
		}
	}
	for _, args := range [][]string{{"dispatch", "--", "true"}, clienv.DispatchArgs(), {"--request-id", "duplicate", "dispatch", "--runner", "example", "--", "true"}} {
		if out, code := e.Run("pat", args...); code != 2 {
			t.Fatal(args, code, out)
		}
	}
	if out, code := e.Run("pat", clienv.DispatchArgs("--workstream", "missing", "--", "true")...); code != 1 || !strings.Contains(out, "workstream") {
		t.Fatal(code, out)
	}
}

func TestDispatchAssignmentRouting(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "owners", "add", "default", "pat@example.com")
	e.OK("pat", "backlog", "sync", e.File("backlog.json", api.BacklogRequest{Items: []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Assigned", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Assigned slice", Repo: "acme/app"}}},
		{Ref: "ACME-2", Title: "Unassigned", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Unassigned slice", Repo: "acme/app"}}},
	}}))
	e.OK("pat", "plan", "start", "I1")
	e.OK("pat", "plan", "approve", "I1")
	e.OK("pat@example.com", "assign", "I1", "--runner", "platform")
	deps := e.Deps()
	deps.Wait = func(context.Context, time.Duration) error { return context.Canceled }
	var output bytes.Buffer
	if code := cli.RunWithDeps(t.Context(), clienv.As("sam", "dispatch", "--runner", "laptop", "--", "false"), &output, &output, deps); code != 0 ||
		!strings.Contains(output.String(), "I1.1 is assigned to runner platform") {
		t.Fatal(code, output.String())
	}
	e.OK("pat", "plan", "start", "I2")
	e.OK("pat", "plan", "approve", "I2")
	output.Reset()
	if code := cli.RunWithDeps(t.Context(), clienv.As("sam", "dispatch", "--runner", "platform", "--assigned", "--",
		"sh", "-ec", `test "$METRONOME_RUN_AS" = pat@example.com; printf '%s\n' assigned > "$METRONOME_BRANCH_FILE"`), &output, &output, deps); code != 0 {
		t.Fatal(code, output.String())
	}
	after := e.Board().Slices
	if len(after) != 2 || after[0].Status != flow.SliceSubmitted || after[1].Status != flow.SliceQueued {
		t.Fatal(after, output.String())
	}
}

func TestDispatchBacksOffWithJitter(t *testing.T) {
	e := clienv.NewEnv(t)
	deps := e.Deps()
	deps.Random = func() float64 { return .5 }
	var delays []time.Duration
	deps.Wait = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		if len(delays) == 5 {
			return context.Canceled
		}
		return nil
	}
	var output bytes.Buffer
	code := cli.RunWithDeps(t.Context(), clienv.As("laptop", clienv.DispatchArgs("--idle", "4s", "--max-idle", "16s", "--", "true")...), &output, &output, deps)
	if code != 0 || !slices.Equal(delays, []time.Duration{3 * time.Second, 6 * time.Second, 12 * time.Second, 12 * time.Second, 12 * time.Second}) || strings.Count(output.String(), "no work (") != 5 {
		t.Fatal(code, delays, output.String())
	}
}

func TestDispatchTreatsHeldWorkAsIdle(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.ApprovedItem(e, flow.BacklogItem{Ref: "ACME-1", Title: "Example", Owner: "pat"}, []flow.SliceSpec{{Title: "Held slice", Repo: "acme/app"}})
	hold := clienv.RaiseCLIHold(e, "I1.1", "pat")
	deps := e.Deps()
	waited := false
	deps.Wait = func(context.Context, time.Duration) error {
		waited = true
		return context.Canceled
	}
	marker := filepath.Join(t.TempDir(), "started")
	var output bytes.Buffer
	code := cli.RunWithDeps(t.Context(), clienv.As("pat", clienv.DispatchArgs("--idle", "1ms", "--max-idle", "10ms", "--", "sh", "-c", `touch "$1"`, "runner", marker)...), &output, &output, deps)
	if code != 0 || !waited || !strings.Contains(output.String(), "no work (") || !strings.Contains(output.String(), hold+" waiting on pat") {
		t.Fatal(code, output.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("runner marker: %v", err)
	}
}

func TestDispatchConsecutiveFailures(t *testing.T) {
	for _, script := range []string{"exit 1", "exit 0", `case "$METRONOME_RUN_ID" in R3) echo example > "$METRONOME_BRANCH_FILE";; *) exit 1;; esac`} {
		e := clienv.NewBriefEnv(t)
		out, code := e.Run("pat", clienv.DispatchArgs("--idle", "1ms", "--max-failures", "3", "--", "sh", "-ec", script)...)
		claims := 3
		if strings.Contains(script, "R3") {
			claims = 6
		}
		if code != 1 || !strings.Contains(out, "stopped dispatching for runner example") || strings.Count(out, "metronome dispatch: run R") != 2*claims || len(e.Board().Runs) != 0 {
			t.Fatal(code, out)
		}
	}
}

func TestDispatchConflictBackoffResetsOnClaim(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	deps := e.Deps()
	original := e.HTTP.Transport
	attempts := 0
	deps.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/claims" {
			attempts++
			if attempts != 3 {
				return &http.Response{StatusCode: 409, Body: io.NopCloser(strings.NewReader(`{"code":"conflict","message":"try again"}`))}, nil
			}
		}
		return original.RoundTrip(req)
	})}
	deps.Random = func() float64 { return 0 }
	var delays []time.Duration
	deps.Wait = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		if len(delays) == 4 {
			return context.Canceled
		}
		return nil
	}
	var output bytes.Buffer
	code := cli.RunWithDeps(t.Context(), clienv.As("laptop", clienv.DispatchArgs("--idle", "4s", "--", "sh", "-c", `echo example > "$METRONOME_BRANCH_FILE"`)...), &output, &output, deps)
	if code != 0 || !slices.Equal(delays, []time.Duration{2 * time.Second, 4 * time.Second, 2 * time.Second, 4 * time.Second}) {
		t.Fatal(code, delays, output.String())
	}
	clienv.AssertRunClosed(e, flow.CloseSubmitted, "example")
}

func TestDispatchCarriesItsActor(t *testing.T) {
	for _, mode := range []string{"unset", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("USER", "")
			if err := os.Unsetenv("USER"); err != nil {
				t.Fatal(err)
			}
			t.Setenv("METRONOME_ACTOR", "someone-else")
			if mode == "unset" {
				if err := os.Unsetenv("METRONOME_ACTOR"); err != nil {
					t.Fatal(err)
				}
			}
			e := clienv.NewBriefEnv(t)
			footer := "Written by example."
			e.OK("operator", "workstream", "set", "default", "--pr-footer", footer)
			deps := e.Deps()
			source := new(clienv.RecordingPR)
			deps.PROpener, deps.GitHub = source, source
			var mu sync.Mutex
			var requests []struct{ path, actor string }
			original := e.HTTP.Transport
			deps.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				requests = append(requests, struct{ path, actor string }{req.URL.Path, req.Header.Get(api.HeaderActor)})
				mu.Unlock()
				return original.RoundTrip(req)
			})}
			deps.Wait = func(context.Context, time.Duration) error { return context.Canceled }
			var output bytes.Buffer
			args := clienv.As("dispatcher", clienv.DispatchArgs("--idle", "1ms", "--open-pr", "--", "sh", "-ec", `test "$METRONOME_ACTOR" = dispatcher; echo example > "$METRONOME_BRANCH_FILE"`)...)
			if code := cli.RunWithDeps(t.Context(), args, &output, &output, deps); code != 0 || source.Creates != 1 || source.PR.Head != "example" || !strings.HasSuffix(source.PR.Body, "\n\n"+footer) {
				t.Fatal(code, source, output.String())
			}
			clienv.AssertRunClosed(e, flow.CloseSubmitted, "example")
			mu.Lock()
			defer mu.Unlock()
			paths := map[string]bool{}
			for _, request := range requests {
				if request.actor != "dispatcher" {
					t.Errorf("%s: actor %q, want dispatcher", request.path, request.actor)
				}
				paths[request.path] = true
			}
			for _, path := range []string{"/v1/claims", "/v1/workstreams", "/v1/runs/R1"} {
				if !paths[path] {
					t.Errorf("missing request to %s", path)
				}
			}
		})
	}
}

func TestDispatchReservesSlotUntilCloseConfirmed(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	cmd := clienv.StartRun(e, clienv.DispatchArgs("--idle", "1ms", "--max-idle", "10ms", "--max-failures", "2", "--", "sh", "-ec", `echo example > "$METRONOME_BRANCH_FILE"; echo '[{"comment":"unknown","addressed":true}]' > "$METRONOME_REPLIES_FILE"`)...)
	clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "before reusing a slot") })
	if runs := e.Board().Runs; len(runs) != 1 || runs[0].ID != "R1" {
		t.Fatal(runs)
	}
	e.OK("pat", "drop", "R1")
	cmd.ExpectExit(t, 1)
	if runs := e.Board().Runs; len(runs) != 1 || runs[0].ID != "R2" {
		t.Fatal(runs)
	}
	e.OK("pat", "drop", "R2")
}

func TestDispatchTransientClaimRetriesSameRequestID(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	deps := e.Deps()
	original := e.HTTP.Transport
	var ids []string
	deps.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := original.RoundTrip(req)
		if req.URL.Path == "/v1/claims" {
			ids = append(ids, req.Header.Get(api.HeaderRequestID))
			if len(ids) == 1 {
				resp.Body.Close()
				return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
			}
		}
		return resp, err
	})}
	var output bytes.Buffer
	code := cli.RunWithDeps(t.Context(), clienv.As("laptop", clienv.DispatchArgs("--idle", "1ms", "--max-failures", "1", "--", "false")...), &output, &output, deps)
	if code != 1 || len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] || len(e.Board().Runs) != 0 {
		t.Fatal(ids, code, output.String())
	}
}

func TestDispatchConcurrencyAndWIP(t *testing.T) {
	for _, limit := range []int{1, 3} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			e := clienv.NewEnv(t)
			clienv.ApprovedItem(e, flow.BacklogItem{Title: "Example", Ref: "ACME-1", Owner: "pat", PredictedTier: clienv.Intp(1)}, []flow.SliceSpec{{Title: "first", Repo: "acme/app"}, {Title: "second", Repo: "acme/app"}, {Title: "third", Repo: "acme/app"}})
			e.OK("operator", "workstream", "set", "default", "--execute", strconv.Itoa(limit))
			command := clitest.Helper(t)
			args := clienv.DispatchArgs("--concurrency", "2", "--idle", "10ms", "--", "sh", "-ec", `if read -r input; then exit 1; fi; exec "$1" wait "$2/$METRONOME_RUN_ID" "$2/go" branch "$METRONOME_RUN_ID"`, "sh", command[0], e.Dir)
			cmd := clienv.StartRun(e, args...)
			count := min(limit, 2)
			clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, fmt.Sprintf("R%d", count))) })
			if limit == 1 {
				clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "no capacity") })
			}
			if got := len(e.Board().Runs); got != count {
				t.Fatalf("%d open, want %d", got, count)
			}
			clienv.WriteRemote(e, "go", "")
			if limit == 1 {
				for number := 1; number <= 2; number++ {
					id := fmt.Sprintf("R%d", number)
					clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "metronome dispatch: run "+id+" submitted") })
					if out, code := clienv.Poll(e, clienv.BranchPRs{id: {Repo: "acme/app", Number: number, HeadSHA: "abc1234", HeadChecks: github.ChecksSuccess, State: github.PROpen}}); code != 0 {
						t.Fatal(out)
					}
				}
			}
			for number := 1; number <= 3; number++ {
				message := fmt.Sprintf("metronome dispatch: run R%d submitted", number)
				clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), message) })
			}
			cmd.Cancel()
			cmd.ExpectExit(t, 0)
			if len(e.Board().Runs) != 0 {
				t.Fatal("open runs")
			}
		})
	}
}

func TestDispatchPlanningRemoteAndAsk(t *testing.T) {
	for _, mode := range []string{"planning", "remote", "ask"} {
		t.Run(mode, func(t *testing.T) {
			e := clienv.NewEnv(t)
			var args []string
			var reason string
			switch mode {
			case "planning":
				clienv.SeedPlanning(e)
				t.Setenv("METRONOME_SUMMARY_FILE", "stale")
				args = clienv.DispatchArgs("--stage", "plan", "--", "sh", "-ec", `test -z "${METRONOME_SUMMARY_FILE+x}"; echo '[{"title":"Example","repo":"acme/app"}]' > "$METRONOME_PLAN_FILE"`)
				reason = "proposed"
			case "remote":
				e = clienv.NewBriefEnv(t)
				clienv.WriteRemote(e, "state", "succeeded")
				clienv.WriteRemote(e, "branch", "example")
				args = clienv.RemoteArgs(e)
				args[0] = "dispatch"
				reason = "submitted"
			case "ask":
				e = clienv.NewBriefEnv(t)
				args = append(clienv.DispatchArgs("--", "sh", "-ec", `if [ "$METRONOME_RUN_ID" = R1 ]; then exec "$1" wait "$2/ready" "$2/go"; fi; echo example > "$METRONOME_BRANCH_FILE"`, "sh"), clitest.Helper(t)[0], e.Dir)
				reason = "flagged"
			}
			cmd := clienv.StartRun(e, args...)
			if mode == "ask" {
				clienv.WaitFor(t, func() bool { return clitest.FileExists(filepath.Join(e.Dir, "ready")) })
				e.OK("pat", "ask", "--run", "R1", "--type", "answer", "--question", "Which format?")
				clienv.WriteRemote(e, "go", "")
			}
			clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "no work (") })
			cmd.Cancel()
			cmd.ExpectExit(t, 0)
			if !strings.Contains(cmd.ErrOut.String(), "metronome dispatch: run R1 "+reason) {
				t.Fatal(cmd.ErrOut.String())
			}
		})
	}
}

func TestDispatchReleaseReportResetsFailureCount(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.SeedRelease(e)
	args := clienv.DispatchArgs("--stage", "release", "--max-failures", "2", "--idle", "5ms", "--max-idle", "10ms", "--", "sh", "-ec", `
case "$METRONOME_RUN_ID" in
  R2|R4) printf '%s\n' '{' > "$METRONOME_RELEASE_FILE" ;;
  R3) printf '%s\n' '{"outcome":"failed","reason":"Unhealthy"}' > "$METRONOME_RELEASE_FILE" ;;
  R5) printf '%s\n' '{"outcome":"released","summary":"Deployment verified","evidence":"https://example.com/deployments/42"}' > "$METRONOME_RELEASE_FILE" ;;
  *) exit 99 ;;
esac`)
	cmd := clienv.StartRun(e, args...)
	clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "metronome dispatch: run R3 reported") })
	board := e.Board()
	if len(board.ReleaseRuns) != 0 || board.Items[0].ReleaseFailure == "" {
		t.Fatal(board)
	}
	e.OK("pat", "answer", board.Items[0].ReleaseFailure, "Retry")
	clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "metronome dispatch: run R5 reported") })
	cmd.Cancel()
	cmd.ExpectExit(t, 0)
	log := cmd.ErrOut.String()
	if !strings.Contains(log, "run R2 failed") || !strings.Contains(log, "run R4 failed") ||
		strings.Count(log, "1/2 consecutive failures") != 2 {
		t.Fatal(log)
	}
	if board := e.Board(); len(board.ReleaseRuns) != 0 || board.Items[0].ReleaseSignoff == "" {
		t.Fatal(board)
	}
}

func TestDispatchBriefReadFailureDropsClaim(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	original := e.HTTP.Transport
	fail := true
	e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if fail && req.URL.Path == "/v1/board" {
			fail = false
			return nil, errors.New("unavailable")
		}
		return original.RoundTrip(req)
	})
	out, code := e.Run("pat", clienv.DispatchArgs("--idle", "1ms", "--max-failures", "1", "--", "false")...)
	if code != 1 || !strings.Contains(out, "brief could not be read") || len(e.Board().Runs) != 0 {
		t.Fatal(code, out)
	}
}
