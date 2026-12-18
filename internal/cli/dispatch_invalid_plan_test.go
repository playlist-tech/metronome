package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
)

const invalidPlanChild = `ready="$1/$METRONOME_RUN_ID"
: > "$ready.tmp"
mv "$ready.tmp" "$ready.ready"
while [ ! -e "$ready.go" ]; do sleep 0.01; done
if [ "$(cat "$ready.go")" = kill ]; then kill -KILL $$; fi
exit 3
`

type lockedBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

func invalidPlanSpecs() []flow.SliceSpec {
	return []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", AfterItems: []string{"ACME-9"}}}
}

func refusePlan(t *testing.T, engine *flow.Engine, runID string) {
	t.Helper()
	if _, err := engine.ProposeRunPlan(context.Background(), "planner", "", runID, "I1", invalidPlanSpecs(), nil); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("invalid plan for %s = %v", runID, err)
	}
	var run flow.Run
	engine.View(func(s *flow.State) { run = *s.Runs[runID] })
	if run.InvalidPlan == "" {
		t.Fatalf("run %s holds no invalid-plan fact", runID)
	}
}

// The engine has two refused planning runs on I1 behind it, so the dispatcher's first run is the item's third.
func invalidPlanDispatchEngine(t *testing.T, now func() time.Time) *flow.Engine {
	t.Helper()
	ctx := t.Context()
	cfg := flow.DefaultConfig()
	cfg.Limits.Plan = 1
	engine, err := flow.NewEngine(ctx, cfg, store.NewMemory(), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}, {Ref: "ACME-2", Title: "Other", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.StartPlan(ctx, "pat", "", "default", "I1"); err != nil {
		t.Fatal(err)
	}
	for range flow.InvalidPlanHoldThreshold - 1 {
		claim, ok := flow.PlanClaimFrom(must(t)(engine.ClaimPlan(ctx, "planner", "", "planner", "", "I1")))
		if !ok {
			t.Fatal("no plan claim")
		}
		refusePlan(t, engine, claim.RunID)
		if _, err := engine.ReleaseRun(ctx, "planner", "", claim.RunID); err != nil {
			t.Fatal(err)
		}
	}
	return engine
}

func must(t *testing.T) func(flow.Result, error) flow.Result {
	return func(result flow.Result, err error) flow.Result {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
}

func TestDispatchInvalidPlanCloseIsNotAFailure(t *testing.T) {
	for _, test := range []struct {
		name    string
		act     func(t *testing.T, engine *flow.Engine, runID string, advance func(time.Duration)) string
		counted bool
	}{
		{name: "invalid plan", act: func(t *testing.T, engine *flow.Engine, runID string, _ func(time.Duration)) string {
			refusePlan(t, engine, runID)
			return "exit"
		}},
		{name: "exits before proposing", counted: true, act: func(*testing.T, *flow.Engine, string, func(time.Duration)) string { return "exit" }},
		{name: "killed runner", counted: true, act: func(*testing.T, *flow.Engine, string, func(time.Duration)) string { return "kill" }},
		{name: "lease timeout", counted: true, act: func(t *testing.T, engine *flow.Engine, runID string, advance func(time.Duration)) string {
			advance(flow.DefaultConfig().Lease + time.Second)
			if _, err := engine.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			var run flow.Run
			engine.View(func(s *flow.State) { run = *s.Runs[runID] })
			if run.ClosedReason != flow.CloseLeaseExpired {
				t.Fatalf("run = %+v", run)
			}
			return "exit"
		}},
		{name: "refusal not about plan content", counted: true, act: func(t *testing.T, engine *flow.Engine, runID string, _ func(time.Duration)) string {
			decisions := []flow.PlanDecision{{Question: "", Assumed: "CSV"}}
			if _, err := engine.ProposeRunPlan(context.Background(), "planner", "", runID, "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app"}}, decisions); flow.CodeOf(err) != flow.CodeInvalid {
				t.Fatalf("invalid decision = %v", err)
			}
			return "exit"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			start := time.Now()
			var offset atomic.Int64
			now := func() time.Time { return start.Add(time.Duration(offset.Load())) }
			engine := invalidPlanDispatchEngine(t, now)
			dir := t.TempDir()
			var stderr lockedBuffer
			local := app{client: &api.Client{BaseURL: "http://example.com", Actor: "planner", HTTP: api.LocalHTTP(api.Handler(engine))},
				out: io.Discard, errOut: &stderr, now: now, wait: waitDelay, random: func() float64 { return 0 }}
			config := instance.Dispatcher{Concurrency: 1, MaxFailures: 1, Idle: "1ms", MaxIdle: "1ms"}
			options := runOptions{stage: "plan", runner: "planner", every: time.Hour, args: []string{"sh", "-c", invalidPlanChild, "sh", dir}}
			done := make(chan error, 1)
			go func() { done <- local.dispatchRuns(ctx, config, options, nil, nil) }()

			const third = "R3"
			if err := waitDiagnosticFile(ctx, filepath.Join(dir, third+".ready")); err != nil {
				t.Fatal(err, stderr.String())
			}
			action := test.act(t, engine, third, func(d time.Duration) { offset.Add(int64(d)) })
			if err := os.WriteFile(filepath.Join(dir, third+".go"), []byte(action), 0o600); err != nil {
				t.Fatal(err)
			}

			if test.counted {
				select {
				case err := <-done:
					if err == nil || !strings.Contains(stderr.String(), "stopped dispatching for runner planner (plan) after 1 consecutive failed runs; last: "+third) ||
						!strings.Contains(stderr.String(), "1/1 consecutive failures") {
						t.Fatalf("dispatch = %v\n%s", err, stderr.String())
					}
				case <-ctx.Done():
					t.Fatalf("dispatch did not stop after a counted failure:\n%s", stderr.String())
				}
				var it flow.Item
				engine.View(func(s *flow.State) { it = *s.Items["I1"] })
				if it.PlanHold != nil {
					t.Fatalf("a %s close held the item: %+v", test.name, it.PlanHold)
				}
				return
			}

			if err := waitDiagnosticFile(ctx, filepath.Join(dir, "R4.ready")); err != nil {
				t.Fatalf("no further claim after the invalid-plan close: %v\n%s", err, stderr.String())
			}
			var it flow.Item
			var next flow.Run
			engine.View(func(s *flow.State) { it, next = *s.Items["I1"], *s.Runs["R4"] })
			if next.ItemID != "I2" || it.PlanHold == nil {
				t.Fatalf("next run = %+v, I1 hold = %+v", next, it.PlanHold)
			}
			log := stderr.String()
			if !strings.Contains(log, "run "+third+" closed after the tracker refused its plan as invalid (released); not counted as a failure") ||
				strings.Contains(log, "consecutive failures") || strings.Contains(log, "stopped dispatching") {
				t.Fatal(log)
			}
			cancel()
			<-done
		})
	}
}
