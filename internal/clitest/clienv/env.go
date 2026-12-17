package clienv

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type RunClock struct {
	mu    sync.Mutex
	now   time.Time
	Waits []time.Duration
}

func NewRunClock() *RunClock {
	return NewRunClockAt(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC))
}

func NewRunClockAt(now time.Time) *RunClock {
	return &RunClock{now: now}
}

func (clock *RunClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *RunClock) Advance(delay time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(delay)
}

func (clock *RunClock) Wait(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.Waits = append(clock.Waits, delay)
	clock.now = clock.now.Add(delay)
	return nil
}

type Env struct {
	T     *testing.T
	HTTP  *http.Client
	Dir   string
	Clock *RunClock
	URL   string
}

type HandlerTransport struct{ Handler http.Handler }

func (ht HandlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	ht.Handler.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func NewEnv(t *testing.T) *Env {
	t.Helper()
	return NewEnvWithStore(t, store.NewMemory())
}

func NewEnvWithStore(t *testing.T, events flow.Store) *Env {
	return NewEnvWithClock(t, events, nil)
}

func NewServiceEnv(t *testing.T, events interface {
	flow.Store
	api.Pinger
}) *Env {
	t.Helper()
	eng, err := flow.NewEngine(t.Context(), OperatedConfig(), events, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := api.NewService()
	svc.Ready(eng, events)
	server := httptest.NewServer(svc)
	t.Cleanup(server.Close)
	return &Env{T: t, HTTP: server.Client(), Dir: t.TempDir(), URL: server.URL}
}

func NewEnvWithClock(t *testing.T, events flow.Store, clock *RunClock) *Env {
	t.Helper()
	return NewEnvWithConfig(t, events, clock, OperatedConfig())
}

func OperatedConfig() flow.Config {
	cfg := flow.DefaultConfig()
	cfg.Operators = []string{"operator"}
	return cfg
}

func NewEnvWithConfig(t *testing.T, events flow.Store, clock *RunClock, cfg flow.Config) *Env {
	t.Helper()
	var now func() time.Time
	if clock != nil {
		now = clock.Now
	}
	eng, err := flow.NewEngine(context.Background(), cfg, events, now)
	if err != nil {
		t.Fatal(err)
	}
	return &Env{T: t, HTTP: &http.Client{Transport: HandlerTransport{api.Handler(eng)}}, Dir: t.TempDir(), Clock: clock}
}

func (e *Env) Deps() cli.Deps {
	deps := cli.Deps{HTTP: e.HTTP}
	if e.Clock != nil {
		deps.Now, deps.Wait = e.Clock.Now, e.Clock.Wait
	}
	return deps
}

func (e *Env) Run(as string, args ...string) (string, int) {
	e.T.Helper()
	out, errOut, code := e.RunOutput(as, args...)
	return out + errOut, code
}

func (e *Env) RunOutput(as string, args ...string) (string, string, int) {
	e.T.Helper()
	var out, errOut bytes.Buffer
	code := cli.RunWithDeps(context.Background(), append([]string{"--server", e.ServerURL(), "--as", as}, args...), &out, &errOut, e.Deps())
	return out.String(), errOut.String(), code
}

func (e *Env) ServerURL() string {
	if e.URL != "" {
		return e.URL
	}
	return "http://metronome.test"
}

func As(actor string, args ...string) []string {
	return append([]string{"--server", "http://metronome.test", "--as", actor}, args...)
}

func (e *Env) OK(as string, args ...string) string {
	e.T.Helper()
	out, code := e.Run(as, args...)
	if code != 0 {
		e.T.Fatalf("metronome %s exited %d:\n%s", strings.Join(args, " "), code, out)
	}
	return out
}

func (e *Env) File(name string, v any) string {
	e.T.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		e.T.Fatal(err)
	}
	path := filepath.Join(e.Dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		e.T.Fatal(err)
	}
	return path
}

func (e *Env) Board() api.Board {
	e.T.Helper()
	var b api.Board
	if err := json.Unmarshal([]byte(e.OK("pat", "board", "--json")), &b); err != nil {
		e.T.Fatal(err)
	}
	return b
}

const ReleaseTestCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

const ReleaseTestMergeTime = "2026-12-01T01:02:03Z"

func SeedRelease(e *Env) {
	SeedReleaseWithApprover(e, "")
}

func SeedReleaseWithApprover(e *Env, approver string) {
	e.T.Helper()
	tier := 2
	item := flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records\nMore context", Criteria: []string{"Records exported"}, PredictedTier: &tier, Slices: []flow.SliceSpec{{Title: "Export records", Repo: "acme/app"}}}
	e.OK("pat", "backlog", "sync", e.File("release-items.json", api.BacklogRequest{Items: []flow.BacklogItem{item}}))
	e.OK("pat", "plan", "start", "I1")
	if approver != "" {
		e.OK("planner", "plan", "propose", "I1", "--approver", approver, "--slices", e.File("release-plan.json", item.Slices))
	}
	e.OK("pat", "plan", "approve", "I1")
	e.OK("builder", "next", "--runner", "builder")
	e.OK("builder", "submit", "R1", "--branch", "feature")
	e.OK("github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "42", "--head", "abc")
	e.OK("github", "github", "merged", "--slice", "I1.1", "--by", "pat", "--merge-commit", ReleaseTestCommit, "--merged-at", ReleaseTestMergeTime)
}
