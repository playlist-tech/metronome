package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

type nudgeTestTransport struct {
	next   http.RoundTripper
	refuse bool
	mu     sync.Mutex
	reads  int
}

func (tr *nudgeTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/remote-nudge") {
		tr.mu.Lock()
		tr.reads++
		refuse := tr.refuse
		tr.mu.Unlock()
		if refuse {
			return nil, errors.New("remote-nudge read refused by test")
		}
	}
	return tr.next.RoundTrip(req)
}

func (tr *nudgeTestTransport) nudgeReads() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.reads
}

type remoteNudgeFixture struct {
	engine    *flow.Engine
	ctx       context.Context
	local     *app
	transport *nudgeTestTransport
	runID     string
	dir       string
	steps     chan time.Duration
	ticks     chan time.Duration
	onStatus  func()
	// mu guards entered and released. entered counts short-check waits the poll has begun; released counts
	// the ones the test has let go. The poll reads the nudge after each released wait, so entered > released
	// means that read has finished and the poll is parked in its next wait.
	mu       sync.Mutex
	entered  int
	released int
	entry    chan struct{}
}

func newRemoteNudgeFixture(t *testing.T, refuse bool) *remoteNudgeFixture {
	t.Helper()
	f := &remoteNudgeFixture{engine: diagnosticEngine(t, time.Now, true), dir: t.TempDir(), steps: make(chan time.Duration), ticks: make(chan time.Duration), entry: make(chan struct{}, 1)}
	f.ctx = flow.WithDispatcher(t.Context(), flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"})
	f.transport = &nudgeTestTransport{next: api.LocalHTTP(api.Handler(f.engine)).Transport, refuse: refuse}
	f.local = &app{group: true, now: time.Now, nudgeCheck: time.Second,
		client: &api.Client{BaseURL: "http://example.com", Actor: "pat", HTTP: &http.Client{Transport: f.transport}},
		wait: func(ctx context.Context, step time.Duration) error {
			waits := f.ticks
			if step == time.Second {
				waits = f.steps
				f.mu.Lock()
				f.entered++
				f.mu.Unlock()
				select {
				case f.entry <- struct{}{}:
				default:
				}
			}
			select {
			case waits <- step:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		errOut: remoteTestWriter(func(data []byte) (int, error) {
			if strings.Contains(string(data), "status-ran") && f.onStatus != nil {
				f.onStatus()
			}
			return len(data), nil
		}),
	}
	claim, err := f.local.claimWork(f.ctx, "execute", "example", "", "default", "", false)
	if err != nil {
		t.Fatal(err)
	}
	f.runID = claim.Claim.RunID
	if _, err := f.engine.RecordRemoteTask(f.ctx, "pat", "", f.runID, "T1", []string{"status"}); err != nil {
		t.Fatal(err)
	}
	f.setState(t, "running")
	return f
}

func (f *remoteNudgeFixture) setState(t *testing.T, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "state"), []byte(state+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *remoteNudgeFixture) statusRuns(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, "count"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

func (f *remoteNudgeFixture) start(poll time.Duration) <-chan remoteOutcome {
	task := remoteTask{Task: "T1", Status: []string{"sh", "-c", `printf x >> "$1/count"; printf status-ran >&2; cat "$1/state"`, "sh", f.dir}}
	done := make(chan remoteOutcome, 1)
	go func() { done <- f.local.waitRemote(f.ctx, task, f.runID, os.Environ(), poll, nil, nil, true) }()
	return done
}

func (f *remoteNudgeFixture) step(t *testing.T) time.Duration {
	t.Helper()
	select {
	case step := <-f.steps:
		f.release()
		return step
	case <-time.After(10 * time.Second):
		t.Fatal("poll did not wait again")
		return 0
	}
}

func (f *remoteNudgeFixture) release() {
	f.mu.Lock()
	f.released++
	f.mu.Unlock()
}

// parked waits until the poll has finished the nudge read that follows the last released short check and
// has begun its next one, so a nudge recorded now is not delivered until the test releases that wait.
func (f *remoteNudgeFixture) parked(t *testing.T) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		f.mu.Lock()
		ready := f.entered > f.released
		f.mu.Unlock()
		if ready {
			return
		}
		select {
		case <-f.entry:
		case <-timeout:
			t.Fatal("poll did not wait again")
		}
	}
}

func (f *remoteNudgeFixture) nudge(t *testing.T, task string) int {
	t.Helper()
	f.parked(t)
	result, err := f.engine.NudgeRemoteTask(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	return len(result.Events)
}

func (f *remoteNudgeFixture) settle(t *testing.T) time.Duration {
	t.Helper()
	return f.step(t) + f.step(t)
}

func (f *remoteNudgeFixture) finish(t *testing.T, done <-chan remoteOutcome) remoteOutcome {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case <-f.steps:
			f.release()
		case outcome := <-done:
			return outcome
		case <-timeout:
			t.Fatal("nudged poll did not finish")
		}
	}
}

func TestRemoteNudgeWakesStatusPollBeforeTickAndCoalesces(t *testing.T) {
	f := newRemoteNudgeFixture(t, false)
	done := f.start(time.Hour)
	var waited time.Duration
	for range 5 {
		step := f.step(t)
		if step != time.Second {
			t.Fatalf("short check waited %s, want 1s", step)
		}
		waited += step
		if runs := f.statusRuns(t); runs != 0 {
			t.Fatalf("status ran %d times without a nudge", runs)
		}
	}
	if f.nudge(t, "T-unknown") != 0 {
		t.Fatal("unknown task recorded a nudge")
	}
	waited += f.settle(t)
	if runs := f.statusRuns(t); runs != 0 {
		t.Fatalf("unknown task woke the poll: %d status runs", runs)
	}
	if f.nudge(t, "T1") != 1 || f.nudge(t, "T1") != 0 || f.nudge(t, "T1") != 0 {
		t.Fatal("repeated nudges were not coalesced into one request")
	}
	waited += f.settle(t)
	if runs := f.statusRuns(t); runs != 1 || waited >= time.Hour {
		t.Fatalf("nudge after %s gave %d status runs, want 1 before the 1h tick", waited, runs)
	}
	for range 5 {
		f.step(t)
	}
	if runs := f.statusRuns(t); runs != 1 {
		t.Fatalf("three coalesced nudges gave %d status runs, want 1", runs)
	}
	var once sync.Once
	f.onStatus = func() {
		once.Do(func() {
			for range 3 {
				_, _ = f.engine.NudgeRemoteTask(context.Background(), "T1")
			}
		})
	}
	if f.nudge(t, "T1") != 1 {
		t.Fatal("nudge after delivery recorded no new request")
	}
	f.settle(t)
	f.settle(t)
	if runs := f.statusRuns(t); runs != 3 {
		t.Fatalf("a nudge, then three nudges while its status command ran, gave %d status runs in total, want 3", runs)
	}
	for range 5 {
		f.step(t)
	}
	if runs := f.statusRuns(t); runs != 3 {
		t.Fatalf("nudges recorded while a status command ran woke the poll more than once: %d", runs)
	}
	f.setState(t, "succeeded")
	f.nudge(t, "T1")
	if outcome := f.finish(t, done); !outcome.succeeded || f.statusRuns(t) != 4 {
		t.Fatalf("outcome = %+v after %d status runs", outcome, f.statusRuns(t))
	}
	var run flow.Run
	f.engine.View(func(state *flow.State) { run = *state.Runs[f.runID] })
	if run.RemoteNudged || run.Closed {
		t.Fatalf("run after the poll = %+v", run)
	}
}

func TestRemoteNudgePollTickStillChecksWithoutNudge(t *testing.T) {
	f := newRemoteNudgeFixture(t, false)
	f.setState(t, "succeeded")
	done := f.start(time.Hour)
	f.settle(t)
	if runs := f.statusRuns(t); runs != 0 {
		t.Fatalf("status ran %d times before the poll tick", runs)
	}
	select {
	case tick := <-f.ticks:
		if tick != time.Hour {
			t.Fatalf("poll tick waited %s, want 1h", tick)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("poll tick did not start")
	}
	if outcome := f.finish(t, done); !outcome.succeeded || f.statusRuns(t) != 1 {
		t.Fatalf("outcome = %+v after %d status runs", outcome, f.statusRuns(t))
	}
}

func TestRemoteNudgeWakeIsPullOnly(t *testing.T) {
	f := newRemoteNudgeFixture(t, true)
	done := f.start(time.Hour)
	f.step(t)
	if f.nudge(t, "T1") != 1 {
		t.Fatal("nudge recorded nothing")
	}
	f.step(t)
	for range 5 {
		f.step(t)
	}
	if runs := f.statusRuns(t); runs != 0 {
		t.Fatalf("a nudge the run could not read woke it: %d status runs", runs)
	}
	var run flow.Run
	f.engine.View(func(state *flow.State) { run = *state.Runs[f.runID] })
	if !run.RemoteNudged {
		t.Fatal("the nudge was cleared without the run reading it")
	}
	if reads := f.transport.nudgeReads(); reads < 5 {
		t.Fatalf("the run made %d nudge reads, want one per short check", reads)
	}
	f.transport.mu.Lock()
	f.transport.refuse = false
	f.transport.mu.Unlock()
	f.settle(t)
	if runs := f.statusRuns(t); runs != 1 {
		t.Fatalf("the run's own read of the recorded nudge gave %d status runs, want 1", runs)
	}
	f.engine.View(func(state *flow.State) { run = *state.Runs[f.runID] })
	if run.RemoteNudged {
		t.Fatal("reading the nudge did not deliver it")
	}
	f.setState(t, "succeeded")
	f.nudge(t, "T1")
	if outcome := f.finish(t, done); !outcome.succeeded {
		t.Fatalf("outcome = %+v", outcome)
	}
}
