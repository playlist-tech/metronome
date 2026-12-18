//go:build unix

package cliserve_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestDispatchSupersededCloseEvidence(t *testing.T) {
	for _, closeReason := range []string{flow.CloseSuperseded, flow.CloseSliceDropped} {
		for _, stage := range []string{"execute", "plan", "release"} {
			for _, mode := range []string{"clean", "nonzero", "read fails", "wrong run", "open run", "unknown reason", "invalid artifact", "output error", "flush error", "credential refusal"} {
				t.Run(closeReason+"/"+stage+"/"+mode, func(t *testing.T) {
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
					t.Setenv("TMPDIR", e.Dir)
					e.URL = "http://127.0.0.1"
					t.Setenv("METRONOME_TOKEN", "wrapper-token")
					wrapperAuth := "Bearer wrapper-token"
					if mode == "credential refusal" && stage == "plan" {
						// Secure standalone planning refuses to send without a claim token;
						// actor-authenticated planning over HTTP sends wrapper credentials.
						e.URL = "http://example.com"
						t.Setenv("METRONOME_TOKEN", "")
						wrapperAuth = ""
					}
					original := e.HTTP.Transport
					var reads, closeCalls int
					e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
						path := req.URL.Path
						if strings.HasSuffix(path, "/claims") {
							resp, err := original.RoundTrip(req)
							if err != nil || resp.StatusCode != 200 {
								return resp, err
							}
							var claim map[string]any
							if err := json.NewDecoder(resp.Body).Decode(&claim); err != nil {
								return nil, err
							}
							_ = resp.Body.Close()
							if mode != "credential refusal" || stage != "release" {
								claim["run_token"] = "run-scoped-token"
							} else {
								delete(claim, "run_token")
							}
							data, _ := json.Marshal(claim)
							resp.Body = io.NopCloser(bytes.NewReader(data))
							resp.ContentLength = int64(len(data))
							return resp, nil
						}
						if req.Method == "POST" && strings.HasPrefix(path, "/v1/runs/") && !strings.HasSuffix(path, "/heartbeat") {
							closeCalls++
							if strings.HasSuffix(path, "/propose") || strings.HasSuffix(path, "/release-report") {
								wantAuth := "Bearer run-scoped-token"
								if mode == "credential refusal" {
									wantAuth = wrapperAuth
								}
								if req.Header.Get("Authorization") != wantAuth {
									t.Error("report/proposal used unexpected credentials")
								}
								return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("unauthorized"))}, nil
							}
							if mode == "credential refusal" {
								if req.Header.Get("Authorization") != wrapperAuth {
									t.Error("execute close did not use wrapper credentials")
								}
								return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("unauthorized"))}, nil
							}
							return clienv.StopResponse(closeReason, strings.Split(path, "/")[3]), nil
						}
						if req.Method == "GET" && strings.HasPrefix(path, "/v1/runs/") && len(strings.Split(path, "/")) == 4 {
							reads++
							if req.Header.Get("Authorization") != wrapperAuth {
								t.Error("run read did not use wrapper credentials")
							}
							if mode == "read fails" {
								return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("forbidden"))}, nil
							}
							run := flow.Run{ID: strings.Split(path, "/")[3], Closed: true, ClosedReason: closeReason}
							switch mode {
							case "wrong run":
								run.ID = "R999"
							case "open run":
								run.Closed = false
							case "unknown reason":
								run.ClosedReason = "unknown"
							}
							data, _ := json.Marshal(run)
							return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
						}
						return original.RoundTrip(req)
					})
					script := `printf example > "$METRONOME_BRANCH_FILE"`
					switch stage {
					case "plan":
						script = `printf '%s' '[{"title":"Example","repo":"acme/app"}]' > "$METRONOME_PLAN_FILE"`
					case "release":
						script = `printf '%s' '{"outcome":"released","summary":"Verified","evidence":"https://example.com/release"}' > "$METRONOME_RELEASE_FILE"`
					}
					if mode == "nonzero" {
						script += "; exit 3"
					}
					if mode == "invalid artifact" {
						script = `printf invalid > "${METRONOME_PLAN_FILE:-${METRONOME_RELEASE_FILE:-$METRONOME_BRANCH_FILE}}"`
						if stage == "execute" {
							script = `printf 'first\nsecond' > "$METRONOME_BRANCH_FILE"`
						}
					}
					var output bytes.Buffer
					var stdout io.Writer = &output
					if mode == "output error" || mode == "flush error" {
						stdout = stopErrorWriter{}
						if mode == "output error" {
							script += "; printf 'output\\n'"
						} else {
							script += "; printf fragment"
						}
					}
					source := new(clienv.RecordingPR)
					deps := e.Deps()
					deps.PROpener, deps.GitHub = source, source
					deps.Wait = func(context.Context, time.Duration) error { return context.Canceled }
					args := []string{"--server", e.URL, "--as", "pat", "dispatch", "--runner", "example", "--stage", stage, "--every", "5m", "--max-failures", "1", "--", "sh", "-c", script}
					if stage == "execute" {
						args = append(args[:len(args)-4], append([]string{"--open-pr"}, args[len(args)-4:]...)...)
					}
					code := cli.RunWithDeps(t.Context(), args, stdout, &output, deps)
					if source.Creates != 0 || source.Reads != 0 {
						t.Fatalf("unexpected PR activity: %+v", source)
					}
					clean := mode == "clean"
					neutral := strings.Contains(output.String(), "closed by the server ("+closeReason+")")
					if clean != neutral || strings.Contains(output.String(), "; stopped its command") || (clean && code != 0) || (!clean && code != 1) || reads == 0 || closeCalls == 0 {
						t.Fatalf("code=%d neutral=%v reads=%d closes=%d output=%s", code, neutral, reads, closeCalls, output.String())
					}
				})
			}
		}
	}
}

type stopErrorWriter struct{}

func (stopErrorWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("output unavailable") }

func TestRunNonStoppingClosureReasons(t *testing.T) {
	for _, reason := range []string{flow.CloseSubmitted, flow.CloseFlagged, flow.CloseProposed, flow.CloseReported, "unknown", "superseded) trailing", ""} {
		t.Run(reason, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			ready, release := filepath.Join(e.Dir, "ready"), filepath.Join(e.Dir, "release")
			original := e.HTTP.Transport
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/heartbeat") && clitest.FileExists(ready) {
					return clienv.StopResponse(reason, "R1"), nil
				}
				return original.RoundTrip(req)
			})
			cmd := clienv.StartRun(e, append([]string{"run", "--runner", "example", "--every", "5ms", "--"}, clitest.Helper(t, "wait", ready, release, "stdout", "finished")...)...)
			clienv.WaitFor(t, func() bool { return strings.Contains(cmd.ErrOut.String(), "stopped renewing") })
			select {
			case <-cmd.Done:
				t.Fatal("command was stopped")
			default:
			}
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Fatal(err)
			}
			cmd.ExpectExit(t, 0)
			if cmd.Out.String() != "finished\n" {
				t.Fatal(cmd.Out.String())
			}
		})
	}
}

func TestCleanupStopHelpersShellPID(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	t.Run("cleanup", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "descendant"), []byte(fmt.Sprintf("%d\n", cmd.Process.Pid)), 0600); err != nil {
			t.Fatal(err)
		}
		clienv.CleanupStopHelpers(t, dir)
	})
	clienv.WaitFor(t, func() bool { return !clienv.ProcessRunning(cmd.Process.Pid) })
}
