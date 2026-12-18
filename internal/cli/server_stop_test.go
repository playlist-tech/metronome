//go:build unix

package cli_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestRunServerStopFencesArtifacts(t *testing.T) {
	for _, stage := range []string{"execute", "plan", "release"} {
		for _, reason := range []string{flow.CloseSuperseded, flow.CloseSliceDropped, flow.CloseReleased, flow.CloseLeaseExpired} {
			t.Run(stage+"/"+reason, func(t *testing.T) {
				t.Cleanup(cli.SetServerStopGrace(2 * time.Second))
				var e *env
				switch stage {
				case "plan":
					e = clienv.NewEnv(t)
					clienv.SeedPlanning(e)
				case "release":
					e = clienv.NewEnv(t)
					clienv.SeedRelease(e)
				default:
					e = clienv.NewBriefEnv(t)
				}
				dir := t.TempDir()
				clienv.CleanupStopHelpers(t, dir)
				original := e.HTTP.Transport
				var closed atomic.Bool
				var writes, reads atomic.Int32
				e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
					if strings.HasSuffix(req.URL.Path, "/heartbeat") && clitest.FileExists(filepath.Join(dir, "ready")) {
						closed.Store(true)
						return clienv.StopResponse(reason, strings.Split(req.URL.Path, "/")[3]), nil
					}
					if closed.Load() {
						if req.Method == "POST" {
							writes.Add(1)
						}
						if req.URL.Path == "/v1/runs/R1" {
							reads.Add(1)
						}
					}
					return original.RoundTrip(req)
				})
				source := new(clienv.RecordingPR)
				deps := e.Deps()
				deps.PROpener, deps.GitHub = source, source
				options := []string{"run", "--runner", "example", "--stage", stage, "--every", "5ms"}
				if stage == "execute" {
					options = append(options, "--open-pr")
				}
				options = append(options, "--")
				options = append(options, clitest.Helper(t, "server-stop-helper", "trap", dir)...)
				var out bytes.Buffer
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				defer cancel()
				start := time.Now()
				code := cli.RunWithDeps(ctx, clienv.As("pat", options...), &out, &out, deps)
				if code != 7 || time.Since(start) > 6*time.Second || !clitest.FileExists(filepath.Join(dir, "cleaned")) || clitest.FileExists(filepath.Join(dir, "repeated")) || writes.Load() != 0 || reads.Load() != 0 {
					t.Fatalf("code=%d writes=%d reads=%d output=%s", code, writes.Load(), reads.Load(), out.String())
				}
				signals, _ := os.ReadFile(filepath.Join(dir, "signals"))
				if string(signals) != "TERM\n" {
					t.Fatalf("signals %q", signals)
				}
				// The PR source records calls; no PR was created from the prewritten branch.
				if source.Creates != 0 || source.Reads != 0 {
					t.Fatalf("unexpected PR calls: %+v", source)
				}
				if strings.Contains(out.String(), "submitted") || strings.Contains(out.String(), "proposed plan") || strings.Contains(out.String(), "reported released") {
					t.Fatal(out.String())
				}
			})
		}
	}
}

func TestServerStopBoundedTeardown(t *testing.T) {
	for _, reason := range []string{flow.CloseSuperseded, flow.CloseSliceDropped} {
		for _, mode := range []string{"ignore-tree", "early-tree", "redirected-tree", "escaped-tree", "pipe", "ignore-pipe"} {
			t.Run(reason+"/"+mode, func(t *testing.T) {
				grace := 2 * time.Second
				if mode == "ignore-tree" || mode == "ignore-pipe" {
					grace = 150 * time.Millisecond
				}
				t.Cleanup(cli.SetServerStopGrace(grace))
				e := clienv.NewBriefEnv(t)
				dir := t.TempDir()
				clienv.CleanupStopHelpers(t, dir)
				original := e.HTTP.Transport
				var reads atomic.Int32
				e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
					if strings.HasSuffix(req.URL.Path, "/heartbeat") && clitest.FileExists(filepath.Join(dir, "ready")) {
						return clienv.StopResponse(reason, "R1"), nil
					}
					if req.URL.Path == "/v1/runs/R1" {
						reads.Add(1)
						return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("forbidden"))}, nil
					}
					if req.URL.Path == "/v1/claims" && clitest.FileExists(filepath.Join(dir, "ready")) {
						return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("finished"))}, nil
					}
					return original.RoundTrip(req)
				})
				command := "dispatch"
				if mode == "pipe" || mode == "ignore-pipe" {
					command = "run"
				}
				options := []string{command, "--runner", "example", "--every", "5ms", "--"}
				options = append(options, clitest.Helper(t, "server-stop-helper", mode, dir)...)
				start := time.Now()
				out, code := e.Run("pat", options...)
				elapsed := time.Since(start)
				if elapsed > 2*grace+4*time.Second || reads.Load() != 0 {
					t.Fatalf("elapsed=%s reads=%d code=%d: %s", elapsed, reads.Load(), code, out)
				}
				if command == "dispatch" && !strings.Contains(out, "closed by the server ("+reason+"); stopped its command") {
					t.Fatal(out)
				}
				if mode == "pipe" && code != 7 {
					t.Fatal(code, out)
				}
				if mode == "ignore-pipe" {
					if code != 128+int(syscall.SIGKILL) || elapsed < grace {
						t.Fatalf("code=%d elapsed=%s: %s", code, elapsed, out)
					}
					data, err := os.ReadFile(filepath.Join(dir, "ready"))
					if err != nil {
						t.Fatal(err)
					}
					pid, err := strconv.Atoi(string(data))
					if err != nil {
						t.Fatal(err)
					}
					if clienv.ProcessRunning(pid) {
						t.Fatal("standalone leader survived SIGKILL")
					}
				}
				data, err := os.ReadFile(filepath.Join(dir, "descendant"))
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(string(data))
				if err != nil {
					t.Fatal(err)
				}
				if mode == "pipe" || mode == "ignore-pipe" || mode == "escaped-tree" {
					if !clienv.ProcessRunning(pid) {
						t.Fatal("escaped descendant should survive PID/group-only stop")
					}
				} else {
					clienv.WaitFor(t, func() bool { return !clienv.ProcessRunning(pid) })
					if elapsed < grace {
						t.Fatalf("did not allow grace: %s", elapsed)
					}
				}
				if mode != "ignore-tree" && mode != "ignore-pipe" && !clitest.FileExists(filepath.Join(dir, "cleaned")) {
					t.Fatal("leader cleanup missing")
				}
			})
		}
	}
}

func TestDispatchServerStopFailureAccounting(t *testing.T) {
	for _, reason := range []string{flow.CloseSuperseded, flow.CloseSliceDropped, flow.CloseReleased, flow.CloseLeaseExpired} {
		t.Run(reason, func(t *testing.T) {
			t.Cleanup(cli.SetServerStopGrace(2 * time.Second))
			e := clienv.NewBriefEnv(t)
			dir := t.TempDir()
			clienv.CleanupStopHelpers(t, dir)
			original := e.HTTP.Transport
			var reads, stops atomic.Int32
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/runs/R2/heartbeat" && clitest.FileExists(filepath.Join(dir, "ready")) {
					// Release tracker capacity while the fake server reports the chosen reason.
					clone := req.Clone(req.Context())
					clone.URL.Path = "/v1/runs/R2/release"
					resp, err := original.RoundTrip(clone)
					if err != nil {
						return nil, err
					}
					_ = resp.Body.Close()
					stops.Add(1)
					return clienv.StopResponse(reason, "R2"), nil
				}
				if req.URL.Path == "/v1/runs/R2" {
					reads.Add(1)
					return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("forbidden"))}, nil
				}
				if req.URL.Path == "/v1/runs/R3/release" && !clitest.FileExists(filepath.Join(dir, "cleaned")) {
					t.Error("slot reused before cleanup")
				}
				return original.RoundTrip(req)
			})
			script := `if [ "$METRONOME_RUN_ID" = R2 ]; then exec "$1" server-stop-helper trap "$2"; fi; exit 3`
			clitest.Helper(t) // Give the shell's Go helper the helper environment.
			out, code := e.Run("pat", "dispatch", "--runner", "example", "--max-failures", "2", "--idle", "1ms", "--every", "5ms", "--", "sh", "-c", script, "runner", os.Args[0], dir)
			wantLast := "R2"
			if reason == flow.CloseSuperseded || reason == flow.CloseSliceDropped {
				wantLast = "R3"
			}
			if code != 1 || reads.Load() != 0 || stops.Load() != 1 || !strings.Contains(out, "last: "+wantLast+" (") || !strings.Contains(out, "after 2 consecutive failed runs") {
				t.Fatal(code, reads.Load(), stops.Load(), out)
			}
			if (reason == flow.CloseSuperseded || reason == flow.CloseSliceDropped) && !strings.Contains(out, "closed by the server ("+reason+"); stopped its command") {
				t.Fatal(out)
			}
		})
	}
}

func TestDispatchServerStopDrain(t *testing.T) {
	t.Cleanup(cli.SetServerStopGrace(2 * time.Second))
	e := clienv.NewBriefEnv(t)
	dir := t.TempDir()
	clienv.CleanupStopHelpers(t, dir)
	original := e.HTTP.Transport
	var reads atomic.Int32
	e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/heartbeat") && clitest.FileExists(filepath.Join(dir, "ready")) {
			// The first interrupt starts a drain without signalling the child.
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				return nil, err
			}
			return clienv.StopResponse(flow.CloseSuperseded, "R1"), nil
		}
		if req.URL.Path == "/v1/runs/R1" {
			reads.Add(1)
			return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("forbidden"))}, nil
		}
		return original.RoundTrip(req)
	})
	args := append([]string{"dispatch", "--runner", "example", "--every", "5ms", "--"}, clitest.Helper(t, "server-stop-helper", "trap", dir)...)
	out, code := e.Run("pat", args...)
	if code != 0 || reads.Load() != 0 || !strings.Contains(out, "closed by the server (superseded); stopped its command") || !strings.Contains(out, "stopping; waiting for 1 running runs") {
		t.Fatal(code, reads.Load(), out)
	}
}

func TestSuccessfulCommandInheritedOutput(t *testing.T) {
	for _, command := range []string{"run", "dispatch"} {
		t.Run(command, func(t *testing.T) {
			t.Cleanup(cli.SetServerStopGrace(50 * time.Millisecond))
			e := clienv.NewBriefEnv(t)
			dir := t.TempDir()
			clienv.CleanupStopHelpers(t, dir)
			script := `echo example > "$METRONOME_BRANCH_FILE"; sleep 30 & echo $! > "$1"`
			args := []string{command, "--runner", "example"}
			if command == "dispatch" {
				// Success between failures must reset the ordinary failure count.
				script = `if [ "$METRONOME_RUN_ID" != R3 ]; then exit 1; fi; ` + script
				args = append(args, "--idle", "1ms", "--max-failures", "3")
			}
			args = append(args, "--", "sh", "-c", script, "runner", filepath.Join(dir, "descendant"))
			out, code := e.Run("pat", args...)
			if !strings.Contains(out, "output drain timed out; closed inherited output pipes") ||
				strings.Contains(out, "WaitDelay") || strings.Contains(out, "failed (submitted") {
				t.Fatal(code, out)
			}
			if command == "run" {
				if code != 0 || !strings.Contains(out, "submitted") {
					t.Fatal(code, out)
				}
			} else if code != 1 || !strings.Contains(out, "last: R6 (") || !strings.Contains(out, "after 3 consecutive failed runs") {
				t.Fatal(code, out)
			}
		})
	}
}
