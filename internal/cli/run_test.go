package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestMain(m *testing.M) {
	clitest.Main(m, func(ctx context.Context, args []string, out, errOut io.Writer, stdin io.Reader, notionBaseURL string) int {
		return cli.RunWithDeps(ctx, args, out, errOut, cli.Deps{Stdin: stdin, NotionBaseURL: notionBaseURL})
	})
}

func TestRunCloseNeverRecovers(t *testing.T) {
	clock := clienv.NewRunClock()
	start := clock.Now()
	e := clienv.NewBriefEnvWithClock(t, clock)
	original := e.HTTP.Transport.(clienv.HandlerTransport)
	e.HTTP.Transport = clienv.HandlerTransport{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if clienv.IsCloseRequest(r) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		original.Handler.ServeHTTP(w, r)
	})}
	t.Setenv("TMPDIR", e.Dir)
	out, code := runWithin(e, runChildBound, "laptop", append([]string{"run", "--runner", "laptop", "--"}, clitest.Helper(t, "branch", "metronome/I1.1")...)...)
	bound := flow.DefaultConfig().Lease + time.Minute
	if code != 1 || clock.Now().Sub(start) != bound || !strings.Contains(out, "lease on run R1 expired") || !strings.Contains(out, "branch metronome/I1.1 was not submitted") {
		t.Fatalf("%s, elapsed %s (want exit 1 after %s); output:\n%s", cli.DescribeChildExit(code), clock.Now().Sub(start), bound, out)
	}
	remaining, delay := bound, time.Second
	for _, waited := range clock.Waits {
		if want := min(remaining, delay); waited != want {
			t.Fatalf("waited %s, want %s", waited, want)
		}
		remaining -= waited
		delay = min(2*delay, 30*time.Second)
	}
	if remaining != 0 {
		t.Fatalf("remaining time %s", remaining)
	}
	e.HTTP.Transport = original
	e.OK("pat", "tick")
	clienv.AssertRunClosed(e, flow.CloseLeaseExpired, "")
}

func TestRunPlanningCloseReplayAndUnauthorized(t *testing.T) {
	const plan = `[{"title":"Export","repo":"acme/app"}]`
	for _, test := range []struct {
		name, message, closedReason string
		attempts, reads, exit       int
		preserve                    bool
	}{
		{"lost response", "proposed plan for I1", flow.CloseProposed, 2, 0, 0, false},
		{"unticked expiry", "lease expired on R1", "", 1, 1, 1, true},
		{"replaced", "proposal could not be confirmed", "", 1, 1, 1, true},
		{"read fails", "proposal could not be confirmed", "", 1, 1, 1, true},
		{"concurrent run drop", "proposal could not be confirmed", flow.CloseReleased, 1, 1, 1, true},
		{"concurrent plan drop", "proposal could not be confirmed", flow.CloseSuperseded, 1, 1, 1, true},
		{"prior proposal", "already closed", flow.CloseProposed, 1, 1, 0, false},
		{"prior ask", "already closed", flow.CloseFlagged, 1, 1, 0, false},
		{"missing token", "did not return a run token", flow.CloseReleased, 0, 0, 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			clock := clienv.NewRunClock()
			log := store.NewMemory()
			e := clienv.NewEnvWithClock(t, log, clock)
			clienv.SeedPlanning(e)
			t.Setenv("TMPDIR", e.Dir)
			issuer := oidctest.New(t)
			personToken := oidctest.Sign(t, "RS256", "first", map[string]any{
				"iss": issuer.URL, "aud": "metronome", "exp": time.Now().Add(time.Hour).Unix(), "sub": "pat-id", "preferred_username": "pat",
			})
			person := "Bearer " + personToken
			t.Setenv("METRONOME_TOKEN", personToken)
			t.Setenv("METRONOME_RUN_TOKEN", "inherited-token")
			eng, err := flow.NewEngine(t.Context(), flow.DefaultConfig(), log, clock.Now)
			if err != nil {
				t.Fatal(err)
			}
			svc := api.NewService(api.AuthOptions{Authenticator: oidc.Issuers{issuer.URL: {
				Keys: &oidc.KeySet{Issuer: issuer.URL}, Audience: "metronome", Mapping: oidc.Mapping{Claim: "preferred_username"},
			}}})
			svc.Ready(eng, log)
			original := clienv.HandlerTransport{Handler: svc}
			var claim flow.Result
			var proposeCount, readCount int
			var requestID string
			prior := func(req *http.Request, path string, body any, id, bearer string, result any) {
				t.Helper()
				client := api.Client{BaseURL: "http://127.0.0.1", Actor: "pat", ExplicitActor: true, HTTP: &http.Client{Transport: original}, Token: func(context.Context) (string, error) { return bearer, nil }}
				if err := client.Post(req.Context(), path, id, body, result); err != nil {
					t.Fatal(err)
				}
			}
			e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				auth := req.Header.Get("Authorization")
				switch req.URL.Path {
				case "/v1/plan/claims":
					if auth != person {
						t.Fatal("claim did not use person credentials")
					}
					resp, err := original.RoundTrip(req)
					if err != nil {
						return nil, err
					}
					if err := json.NewDecoder(resp.Body).Decode(&claim); err != nil || claim.RunToken == "" {
						t.Fatal("claim did not return a token", err)
					}
					_ = resp.Body.Close()
					shown := claim
					if test.name == "missing token" {
						shown.RunToken = ""
					}
					payload, err := json.Marshal(shown)
					if err != nil {
						t.Fatal(err)
					}
					resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(payload)), int64(len(payload))
					return resp, nil
				case "/v1/runs/R1/propose":
					proposeCount++
					id := req.Header.Get(api.HeaderRequestID)
					if auth != "Bearer "+claim.RunToken || id == "" || (requestID != "" && requestID != id) {
						t.Fatal("proposal or retry did not use the fresh run token and stable request ID")
					}
					requestID = id
					switch test.name {
					case "lost response":
						if proposeCount == 1 {
							resp, err := original.RoundTrip(req)
							if err != nil || resp.StatusCode != http.StatusOK {
								t.Fatal("first proposal did not commit", err)
							}
							_ = resp.Body.Close()
							return nil, errors.New("lost response")
						}
					case "unticked expiry":
						clock.Advance(flow.DefaultConfig().Lease)
					case "replaced", "read fails":
						var replacement flow.Result
						prior(req, "/v1/plan/claims", api.PlanClaimRequest{RunnerID: "laptop", ItemID: "I1"}, "claim", personToken, &replacement)
						if replacement.RunToken == "" || replacement.RunToken == claim.RunToken {
							t.Fatal("expected a replacement token")
						}
					case "concurrent run drop":
						prior(req, "/v1/runs/R1/release", struct{}{}, "drop", personToken, nil)
					case "concurrent plan drop":
						prior(req, "/v1/items/I1/plan/drop", struct{}{}, "drop", personToken, nil)
					case "prior proposal":
						prior(req, req.URL.Path, api.RunProposeRequest{ItemID: "I1", Slices: []flow.SliceSpec{{Title: "Export", Repo: "acme/app"}}}, "prior", claim.RunToken, nil)
					case "prior ask":
						prior(req, "/v1/runs/R1/flag", api.FlagRequest{Ask: flow.AskAnswer, Question: "CSV?"}, "prior", claim.RunToken, nil)
					}
				case "/v1/runs/R1":
					readCount++
					if auth != person {
						t.Fatal("reconciliation did not use person credentials")
					}
					if test.name == "read fails" {
						return nil, errors.New("read unavailable")
					}
				case "/v1/runs/R1/release":
					if auth != person {
						t.Fatal("drop did not use person credentials")
					}
				}
				return original.RoundTrip(req)
			})
			args := append([]string{"--server", "http://127.0.0.1", "--as", "pat", "--request-id", "claim", "run", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--"}, clitest.Helper(t, "plan", plan)...)
			var out bytes.Buffer
			code := cli.RunWithDeps(t.Context(), args, &out, &out, e.Deps())
			if code != test.exit || proposeCount != test.attempts || readCount != test.reads || !strings.Contains(out.String(), test.message) {
				shown := out.String()
				for _, bearer := range []string{claim.RunToken, personToken} {
					if bearer != "" {
						shown = strings.ReplaceAll(shown, bearer, "[bearer]")
					}
				}
				t.Fatalf("%s proposals=%d reads=%d; expected exit %d, %d/%d and %q; output:\n%s", cli.DescribeChildExit(code), proposeCount, readCount, test.exit, test.attempts, test.reads, test.message, shown)
			}
			if strings.Contains(out.String(), claim.RunToken) || strings.Contains(out.String(), personToken) {
				t.Fatal("wrapper printed the bearer")
			}
			copies, err := filepath.Glob(filepath.Join(e.Dir, "metronome-plan-*.json"))
			if err != nil || (test.preserve && len(copies) != 1) || (!test.preserve && len(copies) != 0) {
				t.Fatal("unexpected preserved-plan count", len(copies), err)
			}
			if test.preserve {
				data, readErr := os.ReadFile(copies[0])
				info, statErr := os.Stat(copies[0])
				if readErr != nil || statErr != nil || string(data) != plan || info.Mode().Perm() != 0600 || !strings.Contains(out.String(), "metronome plan propose I1 --run NEW --slices "+copies[0]) {
					t.Fatal("plan was not preserved privately with recovery instructions", readErr, statErr)
				}
			}
			client := api.Client{BaseURL: "http://127.0.0.1", Actor: "pat", HTTP: &http.Client{Transport: original}, Token: func(context.Context) (string, error) { return personToken, nil }}
			var run flow.Run
			if err := client.Get(t.Context(), "/v1/runs/R1", &run); err != nil || run.ClosedReason != test.closedReason {
				t.Fatal("unexpected run close reason", run.ClosedReason, err)
			}
			events, err := log.Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var proposals, asks int
			for _, event := range events {
				if event.Type == flow.EvPlanProposed {
					proposals++
				}
				if event.Type == flow.EvFlagRaised {
					asks++
				}
			}
			wantProposals, wantAsks := 0, 0
			if test.closedReason == flow.CloseProposed {
				wantProposals, wantAsks = 1, 1
			}
			if test.closedReason == flow.CloseFlagged {
				wantAsks = 1
			}
			if proposals != wantProposals || asks != wantAsks {
				t.Fatal("unexpected proposal/ask counts", proposals, asks)
			}
			eng.View(func(s *flow.State) {
				if len(s.Slices) != 0 {
					t.Fatal("planning wrapper created slices")
				}
			})
			if test.name == "concurrent run drop" {
				var result flow.Result
				if err := client.Post(t.Context(), "/v1/plan/claims", "recovery", api.PlanClaimRequest{RunnerID: "laptop", ItemID: "I1"}, &result); err != nil {
					t.Fatal(err)
				}
				if fresh, ok := flow.PlanClaimFrom(result); !ok || fresh.RunID == run.ID {
					t.Fatal("dropped run did not allow a fresh claim")
				}
			}
		})
	}
}

const runChildBound = time.Minute

func runWithin(e *env, bound time.Duration, as string, args ...string) (string, int) {
	e.T.Helper()
	var out, errOut clienv.RunOutputBuffer
	done := make(chan int, 1)
	go func() {
		done <- cli.RunWithDeps(context.Background(), append([]string{"--server", e.ServerURL(), "--as", as}, args...), &out, &errOut, e.Deps())
	}()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case code := <-done:
		return out.String() + errOut.String(), code
	case <-timer.C:
	}
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	phase := "the goroutine dump shows where it was blocked"
	if bytes.Contains(stacks, []byte("syscall.forkExec")) {
		phase = "os/exec was still inside fork/exec starting the runner child (blocked reading the exec status pipe), so the child had not run any code"
	}
	branches, _ := filepath.Glob(filepath.Join(e.Dir, "metronome-run-*", "branch"))
	childRan := false
	for _, path := range branches {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			childRan = true
		}
	}
	e.T.Fatalf("`metronome run` did not return within %s: it was waiting for the runner child to start, exit and for the run to close; %s\nchild exit status: none observed, the run has not reported one\nchild wrote its branch file: %t\nstdout so far: %q\nstderr so far: %q\ngoroutines:\n%s",
		bound, phase, childRan, out.String(), errOut.String(), stacks)
	return "", 0
}
