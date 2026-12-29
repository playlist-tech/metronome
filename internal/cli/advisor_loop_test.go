package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func advisorAsks(ids ...string) []flow.AdvisorAsk {
	var asks []flow.AdvisorAsk
	for _, id := range ids {
		asks = append(asks, flow.AdvisorAsk{FlagID: id, Token: "v1." + id, Delivery: 1})
	}
	return asks
}

func TestParseAdvisorReply(t *testing.T) {
	asks := advisorAsks("F1", "F2", "F3", "F4")
	body := `{"recommendations":[
		{"flag_id":"F1","token":"v1.F1","answer":"postgres","reason":"read the item","confidence":"high"},
		{"flag_id":"F9","token":"v1.F9","answer":"outside the batch","reason":"r"},
		{"flag_id":"F2","token":"v1.stale","answer":"wrong token","reason":"r"},
		{"flag_id":"F3","token":"v1.F3","answer":"first","reason":"r"},
		{"flag_id":"F3","token":"v1.F3","answer":"second","reason":"r"},
		{"flag_id":"F4","token":"v1.F4","answer":"x","abstain":true,"reason":"two kinds"},
		{"flag_id":"F4","token":"v1.F4","answer":"x","reason":"r","approve_plan":true},
		"not an object"
	]}`
	parsed, ok := parseAdvisorReply([]byte(body), asks)
	replies, dropped, named := parsed.replies, parsed.dropped, parsed.named
	if !ok || len(replies) != 1 || replies[0].FlagID != "F1" || replies[0].Confidence != "high" {
		t.Fatalf("replies %+v ok %t", replies, ok)
	}
	// F9 and the wrong F2 token are outside the batch; both F3 entries; F4's two-kind entry; the second F4
	// entry carries a field no recommendation has; the bare string is not a recommendation. F1, F3 and F4 were named.
	if dropped != 7 || named != 3 {
		t.Fatalf("dropped %d named %d", dropped, named)
	}
	for _, body := range []string{
		``, `[]`, `{}`, `{"recommendations":null}`, `{"recommendations":[],"answers":[]}`, `{"recommendations":[]} {}`, "{\"recommendations\":[\"\xff\"]}",
	} {
		if _, ok := parseAdvisorReply([]byte(body), asks); ok {
			t.Errorf("accepted %q", body)
		}
	}
	if parsed, ok := parseAdvisorReply([]byte(`{"recommendations":[]}`), asks); !ok || len(parsed.replies) != 0 || parsed.dropped != 0 || parsed.named != 0 {
		t.Fatal("an empty reply is an omission, not an error")
	}
}

func TestAdvisorEnvHoldsNoCredential(t *testing.T) {
	base := []string{"METRONOME_TOKEN=secret-token", "METRONOME_RUN_TOKEN=run-token", "METRONOME_CREDENTIALS=/home/example/.metronome", "METRONOME_URL=https://metronome.example.com",
		"METRONOME_BOARD_URL=https://board.example.com", "GH_TOKEN=ambient", "GITHUB_TOKEN=ambient", "METRONOME_PARAM_STALE=x", "METRONOME_NOTICE_STATE=/tmp/x", "KEEP=value"}
	env := advisorEnv(base, []string{"METRONOME_PARAM_MODEL=small"}, "default", "advice")
	for _, entry := range env {
		for _, secret := range []string{"secret-token", "run-token", "/home/example/.metronome", "metronome.example.com", "board.example.com", "ambient", "METRONOME_PARAM_STALE", "METRONOME_NOTICE_STATE"} {
			if strings.Contains(entry, secret) {
				t.Errorf("advisor env carries %s", entry)
			}
		}
	}
	for _, want := range []string{"KEEP=value", "METRONOME_PARAM_MODEL=small", "METRONOME_WORKSTREAM=default", "METRONOME_ADVISOR=advice", "METRONOME_CREDENTIALS=none"} {
		if !slices.Contains(env, want) {
			t.Errorf("advisor env lacks %s: %v", want, env)
		}
	}
}

const advisorScript = `#!/bin/sh
cat > "$ADVISOR_DIR/stdin.json"
printf '%s\n' "$0" "$@" > "$ADVISOR_DIR/argv.txt"
env > "$ADVISOR_DIR/env.txt"
if [ -f "$ADVISOR_DIR/fail" ]; then
	exit 3
fi
if [ -f "$ADVISOR_DIR/block" ]; then
	touch "$ADVISOR_DIR/blocked"
	i=0
	while [ ! -f "$ADVISOR_DIR/release" ] && [ "$i" -lt 500 ]; do
		sleep 0.02
		i=$((i + 1))
	done
	printf '{"recommendations":[]}'
	exit 0
fi
if [ -f "$ADVISOR_DIR/empty" ]; then
	printf '{"recommendations":[]}'
	exit 0
fi
if [ -f "$ADVISOR_DIR/slow" ]; then
	echo run >> "$ADVISOR_DIR/slow_runs"
	sleep 5
fi
if grep -q POISON "$ADVISOR_DIR/stdin.json"; then
	exit 4
fi
if grep -q FLAKY "$ADVISOR_DIR/stdin.json"; then
	n=$(cat "$ADVISOR_DIR/flaky" 2>/dev/null || echo 0)
	n=$((n + 1))
	echo "$n" > "$ADVISOR_DIR/flaky"
	if [ "$n" -le "$(cat "$ADVISOR_DIR/flaky_failures" 2>/dev/null || echo 0)" ]; then
		exit 5
	fi
fi
if grep -q HANG "$ADVISOR_DIR/stdin.json"; then
	if [ "$(grep -o '"flag_id"' "$ADVISOR_DIR/stdin.json" | wc -l)" -gt 1 ]; then
		exit 6
	fi
	touch "$ADVISOR_DIR/hanging"
	sleep 30
fi
flag=$(sed -n 's/.*"flag_id":"\([^"]*\)","token":"\([^"]*\)".*/\1/p' "$ADVISOR_DIR/stdin.json" | head -n 1)
token=$(sed -n 's/.*"flag_id":"\([^"]*\)","token":"\([^"]*\)".*/\2/p' "$ADVISOR_DIR/stdin.json" | head -n 1)
if [ -f "$ADVISOR_DIR/questions" ]; then
	printf '{"recommendations":[{"flag_id":"%s","token":"%s","answer":"postgres","reason":"r","questions":[{"owner":"ops","question":"How many rows?"},{"owner":"ops","question":"q","urgent":true},{"owner":"","question":"no owner"}]}]}' "$flag" "$token"
	exit 0
fi
printf '{"recommendations":[{"flag_id":"%s","token":"%s","answer":"postgres","reason":"the item stores rows","confidence":"medium"},{"flag_id":"F99","token":"v1.outside","answer":"x","reason":"r"}]}' "$flag" "$token"
`

type advisorFixture struct {
	t       *testing.T
	dir     string
	engine  *flow.Engine
	loops   *storedLoops
	health  *supervise.Health
	service http.Handler
	privacy string
	// hold, once set, keeps the loop waiting after its current round, so that round's summary stays in loop health.
	hold *atomic.Bool
	// waits records every delay the supervisor waited out between rounds.
	waits *waitLog
}

type waitLog struct {
	mu     sync.Mutex
	delays []time.Duration
}

func (w *waitLog) add(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.delays = append(w.delays, d)
}

func (w *waitLog) snapshot() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Duration(nil), w.delays...)
}

func newAdvisorFixture(t *testing.T) *advisorFixture {
	t.Helper()
	return newAdvisorFixtureEvery(t, "1s")
}

func newAdvisorFixtureEvery(t *testing.T, every string) *advisorFixture {
	t.Helper()
	return newAdvisorFixtureSpec(t, func(spec *flow.AdvisorSpec) { spec.Every = every })
}

// newAdvisorFixtureSpec is newAdvisorFixture with the stored advisor's spec adjusted by tune before it is added.
func newAdvisorFixtureSpec(t *testing.T, tune func(*flow.AdvisorSpec)) *advisorFixture {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "advise.sh")
	if err := os.WriteFile(script, []byte(advisorScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ADVISOR_DIR", dir)
	t.Setenv("METRONOME_TOKEN", "host-secret-token")
	t.Setenv("METRONOME_URL", "https://metronome.example.com")
	t.Setenv("GITHUB_TOKEN", "host-github-token")
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "advice", Kind: "advise", Command: []string{script, "--mode", "review"}, Actor: "operator", Params: []instance.Parameter{{Name: "model", Pattern: "[a-z]+"}}},
	}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	config.Loops = registry
	storage := store.NewMemory()
	engine, err := flow.NewEngine(t.Context(), config, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(engine.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"pat"}}))
	mode := flow.RecommendationRecord
	must(engine.SetWorkstreamRecommendation(t.Context(), "pat", "", "default", flow.PartialRecommendationSettings{Mode: &mode}))
	spec := flow.DefaultAdvisorSpec()
	spec.Name, spec.Command, spec.Params, spec.MaxFailures, spec.Timeout, spec.Every = "advice", "advice", map[string]string{"model": "small"}, 2, "10s", "1s"
	tune(&spec)
	must(engine.AddAdvisor(t.Context(), "pat", "", "default", spec))
	must(engine.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}}))
	privacy := "Private: which acme billing key do we rotate first?"
	must(engine.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, privacy, "pat"))
	service := api.NewService()
	service.Ready(engine, storage)
	health := supervise.NewHealth(time.Now, nil)
	hold := &atomic.Bool{}
	waits := &waitLog{}
	a := &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: "operator", HTTP: api.LocalHTTP(service)}, out: io.Discard, errOut: io.Discard,
		dispatchSecrets: &dispatchSecrets{}, envSecrets: []string{}}
	super := supervise.New(t.Context(), supervise.Options{Health: health, Wait: func(ctx context.Context, d time.Duration) error {
		waits.add(d)
		if hold.Load() {
			<-ctx.Done()
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
			return nil
		}
	}})
	loops := &storedLoops{app: a, registry: registry, super: super, health: health, current: map[string]int64{}}
	t.Cleanup(func() {
		for name := range loops.current {
			super.Stop(name)
		}
	})
	return &advisorFixture{t: t, dir: dir, engine: engine, loops: loops, health: health, service: service, privacy: privacy, hold: hold, waits: waits}
}

func (f *advisorFixture) status() supervise.LoopStatus {
	for _, loop := range f.health.Snapshot().Loops {
		if loop.Name == api.StoredAdvisorLoopName("default", "advice") {
			return loop
		}
	}
	return supervise.LoopStatus{}
}

func (f *advisorFixture) waitFor(what string, done func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s; loop: %+v", what, f.status())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStoredAdvisorAttachesAndKeepsSecretsOffArgvAndEnv(t *testing.T) {
	f := newAdvisorFixture(t)
	f.hold.Store(true)
	f.loops.reconcile(f.engine)
	f.waitFor("an attached recommendation", func() bool {
		var rec *flow.Recommendation
		f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F1") })
		return rec != nil
	})
	var rec flow.Recommendation
	f.engine.View(func(st *flow.State) { rec = *st.CurrentRecommendation("F1") })
	if rec.By != "operator" || rec.Advisor != "advice" || rec.Answer != "postgres" || rec.Owner != "pat" || rec.ConfidenceLevel != "medium" {
		t.Fatalf("attached: %+v", rec)
	}
	f.waitFor("the round summary", func() bool { return strings.Contains(f.status().Summary, "1 attached") })
	if status := f.status(); status.Kind != "advise" || status.Origin != "stored" || !strings.Contains(status.Summary, "1 dropped") || !strings.Contains(status.Summary, "0 refused") ||
		!strings.Contains(status.Summary, "0 questions dropped") {
		t.Fatalf("loop health: %+v", status)
	}
	stdin, _ := os.ReadFile(filepath.Join(f.dir, "stdin.json"))
	argv, _ := os.ReadFile(filepath.Join(f.dir, "argv.txt"))
	env, _ := os.ReadFile(filepath.Join(f.dir, "env.txt"))
	if !strings.Contains(string(stdin), f.privacy) || !strings.Contains(string(stdin), `"schema_version":1`) {
		t.Fatalf("stdin lacks the batch: %s", stdin)
	}
	if !strings.Contains(string(argv), "--mode\nreview") || !strings.Contains(string(env), "METRONOME_PARAM_MODEL=small") {
		t.Fatalf("argv %q env lacks the declared param", argv)
	}
	for name, data := range map[string][]byte{"argv": argv, "env": env} {
		for _, private := range []string{f.privacy, "billing key", "host-secret-token", "metronome.example.com", "host-github-token", `"token":"v1.`} {
			if strings.Contains(string(data), private) {
				t.Errorf("advisor %s carries %q", name, private)
			}
		}
	}
	// The ask was advanced, so an unchanged ask is not handed over again.
	batch, err := f.engine.AdvisorBatch(t.Context(), "operator", "default", "advice", 10)
	if err != nil || len(batch.Asks) != 0 {
		t.Fatalf("batch after a round: %+v, %v", batch.Asks, err)
	}
}

func TestStoredAdvisorStopsAfterMaxFailuresAndResumeRestartsIt(t *testing.T) {
	f := newAdvisorFixture(t)
	if err := os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.loops.reconcile(f.engine)
	f.waitFor("the loop to stop", func() bool { return f.status().State == "stopped" })
	status := f.status()
	if !strings.Contains(status.LastError, "stopped after 2 failed rounds in a row") || !strings.Contains(status.LastError, "advisor command failed") ||
		!strings.Contains(status.LastError, "resume the advisor") {
		t.Fatalf("stopped loop: %+v", status)
	}
	// The ask stays open and answerable while the advisor is stopped.
	var open bool
	f.engine.View(func(st *flow.State) { open = !st.Flags["F1"].Closed && st.CurrentRecommendation("F1") == nil })
	if !open {
		t.Fatal("a failing advisor changed the ask")
	}
	if err := os.Remove(filepath.Join(f.dir, "fail")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.ResumeAdvisor(t.Context(), "pat", "", "default", "advice"); err != nil {
		t.Fatal(err)
	}
	f.loops.reconcile(f.engine)
	f.waitFor("the resumed loop to attach", func() bool {
		var rec *flow.Recommendation
		f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F1") })
		return rec != nil
	})
	if status := f.status(); status.State == "stopped" {
		t.Fatalf("resume left the loop stopped: %+v", status)
	}
}

// A failed advisor round retries on the advisor's own schedule, not the supervisor's 1s, 2s, 4s backoff, so
// max_failures counts scheduled rounds rather than tripping seconds after the first failure.
func TestStoredAdvisorRetriesAFailedRoundOnItsSchedule(t *testing.T) {
	f := newAdvisorFixtureEvery(t, "1m")
	if err := os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.loops.reconcile(f.engine)
	f.waitFor("the loop to stop", func() bool { return f.status().State == "stopped" })
	if status := f.status(); !strings.Contains(status.LastError, "stopped after 2 failed rounds in a row") {
		t.Fatalf("stopped loop: %+v", status)
	}
	waits := f.waits.snapshot()
	if len(waits) == 0 {
		t.Fatal("the loop never waited between its failed rounds")
	}
	// The first failed round waits out the rest of the 1m schedule; the supervisor's backoff would wait 1s.
	if waits[0] < 30*time.Second || waits[0] > time.Minute {
		t.Fatalf("delay after a failed round = %s, want the remainder of the 1m schedule; all waits %v", waits[0], waits)
	}
}

func TestStoredAdvisorPausedRunsNothing(t *testing.T) {
	f := newAdvisorFixture(t)
	if _, err := f.engine.PauseAdvisor(t.Context(), "pat", "", "default", "advice"); err != nil {
		t.Fatal(err)
	}
	f.loops.reconcile(f.engine)
	if len(f.loops.current) != 0 {
		t.Fatalf("a paused advisor started: %v", f.loops.current)
	}
	if _, err := f.engine.ResolveFlag(t.Context(), "pat", "", "F1", "rotate the oldest key"); err != nil {
		t.Fatal("a paused advisor held the ask", err)
	}
}

func TestRunAdvisorTimeoutAndFailures(t *testing.T) {
	batch := flow.AdvisorBatch{SchemaVersion: flow.AdvisorSchemaVersion, Asks: advisorAsks("F1")}
	for name, tc := range map[string]struct {
		args []string
		want error
	}{
		"timeout":  {[]string{"sleep", "5"}, errAdvisorTimeout},
		"exit":     {[]string{"false"}, errAdvisorCommand},
		"not json": {[]string{"echo", "recommend approve"}, errAdvisorReport},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, _, err := runAdvisor(t.Context(), tc.args, os.Environ(), batch, 200*time.Millisecond)
			if err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func (f *advisorFixture) adviseOnce(actor string, handler http.Handler) error {
	f.t.Helper()
	return f.adviseOnceCtx(f.t.Context(), actor, handler)
}

func (f *advisorFixture) adviseOnceCtx(ctx context.Context, actor string, handler http.Handler) error {
	f.t.Helper()
	var stored flow.StoredAdvisor
	f.engine.View(func(st *flow.State) { stored = *st.Workstreams["default"].Advisors["advice"] })
	cmd, err := f.loops.registry.Resolve("default", "advice", "advise", stored.Command, stored.Params)
	if err != nil {
		f.t.Fatal(err)
	}
	a := &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: actor, HTTP: api.LocalHTTP(handler)}, out: io.Discard, errOut: io.Discard,
		dispatchSecrets: &dispatchSecrets{}, envSecrets: []string{}}
	return a.adviseOnce(ctx, "/v1/workstreams/default/advisors/advice", "default", stored, cmd.Command, nil, nil)
}

// adviseOnceSummary runs one advisor round and returns its loop health summary.
func (f *advisorFixture) adviseOnceSummary(actor string, handler http.Handler) (string, error) {
	f.t.Helper()
	var stored flow.StoredAdvisor
	f.engine.View(func(st *flow.State) { stored = *st.Workstreams["default"].Advisors["advice"] })
	cmd, err := f.loops.registry.Resolve("default", "advice", "advise", stored.Command, stored.Params)
	if err != nil {
		f.t.Fatal(err)
	}
	a := &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: actor, HTTP: api.LocalHTTP(handler)}, out: io.Discard, errOut: io.Discard,
		dispatchSecrets: &dispatchSecrets{}, envSecrets: []string{}}
	var summary string
	err = a.adviseOnce(f.t.Context(), "/v1/workstreams/default/advisors/advice", "default", stored, cmd.Command, nil, &summary)
	return summary, err
}

func (f *advisorFixture) storedAdvisor() flow.StoredAdvisor {
	var stored flow.StoredAdvisor
	f.engine.View(func(st *flow.State) { stored = *st.Workstreams["default"].Advisors["advice"] })
	return stored
}

func (f *advisorFixture) offered() []flow.AdvisorAsk {
	f.t.Helper()
	batch, err := f.engine.AdvisorBatch(f.t.Context(), "operator", "default", "advice", 10)
	if err != nil {
		f.t.Fatal(err)
	}
	return batch.Asks
}

func TestAdviseOnceKeepsAsksOfferedWhenTheServerFailsAnAttach(t *testing.T) {
	for _, tc := range []struct {
		code   flow.ErrorCode
		status int
	}{
		{"internal", http.StatusInternalServerError},
		{"unavailable", http.StatusServiceUnavailable},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			f := newAdvisorFixture(t)
			failing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/attach") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(flow.Error{Code: tc.code, Message: "try again"})
					return
				}
				f.service.ServeHTTP(w, r)
			})
			if err := f.adviseOnce("operator", failing); err != errAdvisorAttach {
				t.Fatalf("got %v, want %v", err, errAdvisorAttach)
			}
			if asks := f.offered(); len(asks) != 1 || asks[0].FlagID != "F1" || asks[0].Delivery != 1 {
				t.Fatalf("an ask whose attach the server failed was advanced: %+v", asks)
			}
			if err := f.adviseOnce("operator", f.service); err != nil {
				t.Fatal(err)
			}
			var rec *flow.Recommendation
			f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F1") })
			if rec == nil || rec.Answer != "postgres" || len(f.offered()) != 0 {
				t.Fatalf("the next round did not attach and advance: %+v", rec)
			}
		})
	}
}

func TestAdviseOnceAdvancesARefusedReply(t *testing.T) {
	f := newAdvisorFixture(t)
	if _, err := f.engine.SetOwner(t.Context(), "pat", "", "I1", "operator"); err != nil {
		t.Fatal(err)
	}
	stale := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/attach") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(flow.Error{Code: flow.CodeConflict, Message: "the reply is stale"})
			return
		}
		f.service.ServeHTTP(w, r)
	})
	if err := f.adviseOnce("operator", stale); err != nil {
		t.Fatal(err)
	}
	if asks := f.offered(); len(asks) != 0 {
		t.Fatalf("a refused reply left its ask offered: %+v", asks)
	}
}

// An advisor reconfigured (advisor set) while a round is in flight is offered every ask of that round: the reply refused
// as built under the old definition is not advanced, and the advance of the round's other asks is refused, so none is
// recorded as handed over to a definition that never saw it, whether or not recheck is set. Loop health counts them
// as re-offered after a reconfigure.
func TestAdviseOnceOffersTheRoundsAsksToTheDefinitionSetMidRound(t *testing.T) {
	for _, recheck := range []string{"", "1h"} {
		t.Run("recheck "+cmp.Or(recheck, "unset"), func(t *testing.T) {
			f := newAdvisorFixture(t)
			if recheck != "" {
				if _, err := f.engine.SetAdvisor(t.Context(), "pat", "", "default", "advice", flow.AdvisorPatch{Recheck: &recheck}); err != nil {
					t.Fatal(err)
				}
			}
			f.raise("Which region?")
			before := f.storedAdvisor().CursorRevision
			var reconfigured atomic.Bool
			reconfiguring := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/attach") && reconfigured.CompareAndSwap(false, true) {
					model := map[string]string{"model": "large"}
					if _, err := f.engine.SetAdvisor(t.Context(), "pat", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}); err != nil {
						t.Error(err)
					}
				}
				f.service.ServeHTTP(w, r)
			})
			summary, err := f.adviseOnceSummary("operator", reconfiguring)
			if err != nil {
				t.Fatal(err)
			}
			if !reconfigured.Load() {
				t.Fatal("the round attached nothing")
			}
			after := f.storedAdvisor()
			if after.CursorRevision == before || after.Params["model"] != "large" {
				t.Fatalf("advisor set did not change the definition: %+v", after)
			}
			// The command replies for F2 only: its reply is refused as built under the old definition, and F1, omitted,
			// is left with it.
			if !strings.Contains(summary, "1 refused") || !strings.Contains(summary, "2 re-offered after a reconfigure") {
				t.Fatalf("loop health does not count the asks re-offered after the reconfigure: %q", summary)
			}
			var rec *flow.Recommendation
			f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F2") })
			if rec != nil {
				t.Fatalf("a reply from before the reconfigure was attached: %+v", rec)
			}
			asks := f.offered()
			if len(asks) != 2 || asks[0].FlagID != "F1" || asks[1].FlagID != "F2" {
				t.Fatalf("after the reconfigure the offered asks are %+v, want F1 and F2", asks)
			}
			for _, ask := range asks {
				if ask.Delivery != 1 || ask.Recheck {
					t.Fatalf("the new definition is not offered %s as a first delivery: %+v", ask.FlagID, ask)
				}
			}
			summary, err = f.adviseOnceSummary("operator", f.service)
			if err != nil {
				t.Fatal(err)
			}
			f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F2") })
			if rec == nil || rec.Answer != "postgres" || len(f.offered()) != 0 {
				t.Fatalf("the reconfigured advisor did not advise the asks: %+v, offered %+v", rec, f.offered())
			}
			if strings.Contains(summary, "re-offered") {
				t.Fatalf("a round with no reconfigure counted re-offered asks: %q", summary)
			}
		})
	}
}

// The questions the host drops from a reply are stored with the recommendation it attaches.
func TestAdviseOnceStoresTheQuestionsTheHostDropped(t *testing.T) {
	f := newAdvisorFixture(t)
	f.touch("questions")
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatal(err)
	}
	var rec *flow.Recommendation
	f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F1") })
	if rec == nil || len(rec.Questions) != 1 || rec.QuestionsDropped != 2 {
		t.Fatalf("stored recommendation: %+v", rec)
	}
}

func TestAdviseOnceRefusesAnActorThatCannotAttach(t *testing.T) {
	f := newAdvisorFixture(t)
	err := f.adviseOnce("stranger", f.service)
	if !errors.Is(err, errAdvisorBatch) || flow.CodeOf(err) != flow.CodeForbidden || !strings.Contains(err.Error(), "stranger may not be handed") {
		t.Fatalf("got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(f.dir, "stdin.json")); !os.IsNotExist(statErr) {
		t.Fatal("the advisor command was handed asks for an actor that cannot attach", statErr)
	}
}

// A productive round's own attach and advance writes wake the loop, and the empty round that follows keeps the
// productive round's counts in loop health instead of replacing them.
func TestStoredAdvisorKeepsTheRoundCountsAfterTheWakeItCaused(t *testing.T) {
	f := newAdvisorFixture(t)
	f.loops.reconcile(f.engine)
	f.waitFor("an empty round after the productive one", func() bool {
		return strings.HasPrefix(f.status().Summary, "no asks to advise")
	})
	if summary := f.status().Summary; !strings.Contains(summary, "advised 1 ask(s)") || !strings.Contains(summary, "1 attached") || !strings.Contains(summary, "1 dropped") {
		t.Fatalf("the empty round dropped the productive round's counts: %q", summary)
	}
}

// A round that reads a full batch*concurrency of asks may have left some behind, and its own writes do not wake the
// loop, so it runs the next round within a second; the round that reads fewer waits out the advisor's `every`.
func TestStoredAdvisorRunsAgainPromptlyAfterAFullRound(t *testing.T) {
	f := newAdvisorFixtureSpec(t, func(spec *flow.AdvisorSpec) { spec.Every, spec.Batch, spec.Concurrency = "1m", 2, 1 })
	// Three open asks against a limit of two per round: a full round of two, then a round of the one left.
	f.raise("Which region?")
	f.raise("Which tier?")
	f.loops.reconcile(f.engine)
	f.waitFor("both rounds with asks to finish and the loop to wait after each", func() bool {
		return len(f.waits.snapshot()) >= 2 && len(f.offered()) == 0
	})
	waits := f.waits.snapshot()
	if waits[0] > time.Second {
		t.Fatalf("delay after the round that filled its limit = %s, want a second at most; all waits %v", waits[0], waits)
	}
	if waits[1] < 30*time.Second || waits[1] > time.Minute {
		t.Fatalf("delay after the round that did not fill its limit = %s, want the rest of the 1m schedule; all waits %v", waits[1], waits)
	}
	var advised int
	f.engine.View(func(st *flow.State) {
		for id := range st.Flags {
			if st.CurrentRecommendation(id) != nil {
				advised++
			}
		}
	})
	// The command replies for the first ask of each run, so each of the two rounds attached one recommendation.
	if advised != 2 {
		t.Fatalf("recommendations attached = %d, want one per round", advised)
	}
}

func (f *advisorFixture) raisePoison() {
	f.t.Helper()
	f.raise("POISON: an ask the command always fails on")
}

func (f *advisorFixture) raise(question string) {
	f.t.Helper()
	if _, err := f.engine.RaiseFlag(f.t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, question, "pat"); err != nil {
		f.t.Fatal(err)
	}
}

// A lone ask whose run fails once, while another run of the round succeeded, is run again before it is skipped, so
// a one-off failure of the command does not cost it its advice.
func TestAdviseOnceRetriesALoneAskThatFailedOnce(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raise("FLAKY: an ask the command fails on once")
	// The run of both asks fails, then the run of the flaky ask alone fails once more; its retry succeeds.
	if err := os.WriteFile(filepath.Join(f.dir, "flaky_failures"), []byte("2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatalf("round failed: %v", err)
	}
	var good, flaky *flow.Recommendation
	f.engine.View(func(st *flow.State) { good, flaky = st.CurrentRecommendation("F1"), st.CurrentRecommendation("F2") })
	if good == nil || flaky == nil || flaky.Answer != "postgres" {
		t.Fatalf("recommendations: F1 %+v, F2 %+v", good, flaky)
	}
	if runs, _ := os.ReadFile(filepath.Join(f.dir, "flaky")); strings.TrimSpace(string(runs)) != "3" {
		t.Fatalf("runs with the flaky ask = %q, want 3", runs)
	}
	if asks := f.offered(); len(asks) != 0 {
		t.Fatalf("asks still offered after the round: %+v", asks)
	}
}

// A lone ask that fails its retry too is skipped after exactly one retry.
func TestAdviseOnceSkipsALoneAskOnlyAfterItsRetryFails(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raise("FLAKY: an ask the command keeps failing on")
	if err := os.WriteFile(filepath.Join(f.dir, "flaky_failures"), []byte("100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatalf("round failed: %v", err)
	}
	if runs, _ := os.ReadFile(filepath.Join(f.dir, "flaky")); strings.TrimSpace(string(runs)) != "3" {
		t.Fatalf("runs with the failing ask = %q, want 3 (both asks, alone, one retry)", runs)
	}
	var good, failing *flow.Recommendation
	f.engine.View(func(st *flow.State) { good, failing = st.CurrentRecommendation("F1"), st.CurrentRecommendation("F2") })
	if good == nil || failing != nil {
		t.Fatalf("recommendations: F1 %+v, F2 %+v", good, failing)
	}
	if asks := f.offered(); len(asks) != 0 {
		t.Fatalf("a persistently failing lone ask was not skipped: %+v", asks)
	}
}

// A lone ask whose run is cut short because the loop is shutting down is neither skipped nor advanced, even though
// another run of the round succeeded, so it is offered again when the loop starts again.
func TestAdviseOnceDoesNotSkipAnAskInterruptedByShutdown(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raise("HANG: an ask whose run is still going at shutdown")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(filepath.Join(f.dir, "hanging")); err == nil {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	if err := f.adviseOnceCtx(ctx, "operator", f.service); err == nil {
		t.Fatal("a round cut short by shutdown reported success")
	}
	var good, hung *flow.Recommendation
	f.engine.View(func(st *flow.State) { good, hung = st.CurrentRecommendation("F1"), st.CurrentRecommendation("F2") })
	if good == nil || hung != nil {
		t.Fatalf("recommendations: F1 %+v, F2 %+v", good, hung)
	}
	asks := f.offered()
	if len(asks) != 1 || asks[0].FlagID != "F2" || asks[0].Delivery != 1 {
		t.Fatalf("the interrupted ask was advanced or skipped: offered %+v", asks)
	}
}

// One ask that reliably fails the command is isolated and skipped, so the asks offered with it are still advised
// and advanced, the round does not fail, and the skipped ask is not offered again at the same token.
func TestAdviseOnceSkipsAnAskThatAloneFailsTheCommand(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raisePoison()
	if asks := f.offered(); len(asks) != 2 {
		t.Fatalf("fixture offers %+v", asks)
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatalf("a single failing ask failed the round: %v", err)
	}
	var good, poison *flow.Recommendation
	f.engine.View(func(st *flow.State) { good, poison = st.CurrentRecommendation("F1"), st.CurrentRecommendation("F2") })
	if good == nil || good.Answer != "postgres" || poison != nil {
		t.Fatalf("recommendations: F1 %+v, F2 %+v", good, poison)
	}
	if asks := f.offered(); len(asks) != 0 {
		t.Fatalf("asks still offered after the round: %+v", asks)
	}
	// A later ask is advised even though the failing ask was raised first.
	if _, err := f.engine.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which region?", "pat"); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatal(err)
	}
	var later *flow.Recommendation
	f.engine.View(func(st *flow.State) { later = st.CurrentRecommendation("F3") })
	if later == nil {
		t.Fatal("an ask raised after the failing one was not advised")
	}
}

// Two asks that each reliably fail the command, one in each half of a chunk, are each split down to a run by
// itself and skipped, so the other asks of the chunk, and an ask raised after them, are still advised and the round
// does not fail.
func TestAdviseOnceIsolatesAFailingAskInEachHalf(t *testing.T) {
	f := newAdvisorFixture(t)
	// F1 is the fixture's good ask; F2 and F4 fail the command and fall in different halves of [F1 F2 | F3 F4].
	f.raisePoison()
	f.raise("Which region?")
	f.raisePoison()
	if asks := f.offered(); len(asks) != 4 {
		t.Fatalf("fixture offers %+v", asks)
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatalf("two failing asks in different halves failed the round: %v", err)
	}
	recs := map[string]*flow.Recommendation{}
	f.engine.View(func(st *flow.State) {
		for _, id := range []string{"F1", "F2", "F3", "F4"} {
			recs[id] = st.CurrentRecommendation(id)
		}
	})
	if recs["F1"] == nil || recs["F3"] == nil || recs["F2"] != nil || recs["F4"] != nil {
		t.Fatalf("recommendations: %+v", recs)
	}
	if asks := f.offered(); len(asks) != 0 {
		t.Fatalf("asks still offered after the round: %+v", asks)
	}
	if _, err := f.engine.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which queue?", "pat"); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatal(err)
	}
	var later *flow.Recommendation
	f.engine.View(func(st *flow.State) { later = st.CurrentRecommendation("F5") })
	if later == nil {
		t.Fatal("an ask raised after the failing ones was not advised")
	}
}

// When the command fails for every ask, nothing is skipped: the round fails and every ask is offered again, so
// max_failures still stops the loop on a genuine outage.
func TestAdviseOnceFailsTheRoundWhenEveryRunFails(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raisePoison()
	if err := os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != errAdvisorCommand {
		t.Fatalf("got %v, want %v", err, errAdvisorCommand)
	}
	if asks := f.offered(); len(asks) != 2 || asks[0].Delivery != 1 || asks[1].Delivery != 1 {
		t.Fatalf("an outage advanced asks: %+v", asks)
	}
}

// A run that times out is not split: a hung command would time out every half as well, so the round fails after
// one timeout per chunk, every ask is offered again, and max_failures stops the loop promptly on a backend hang.
func TestAdviseOnceDoesNotSplitATimedOutRun(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raise("Which region?")
	f.raise("Which queue?")
	timeout := "1s"
	if _, err := f.engine.SetAdvisor(t.Context(), "pat", "", "default", "advice", flow.AdvisorPatch{Timeout: &timeout}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "slow"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != errAdvisorTimeout {
		t.Fatalf("got %v, want %v", err, errAdvisorTimeout)
	}
	if runs, _ := os.ReadFile(filepath.Join(f.dir, "slow_runs")); strings.Count(string(runs), "run") != 1 {
		t.Fatalf("a timed-out chunk of three asks ran %d times, want once", strings.Count(string(runs), "run"))
	}
	if asks := f.offered(); len(asks) != 3 {
		t.Fatalf("a timed-out round advanced asks: %+v", asks)
	}
}

// missingAdvice is the recommendation_missing a resolution of flag recorded.
func (f *advisorFixture) missingAdvice(flag string) string {
	f.t.Helper()
	for _, event := range f.engine.EventsAfter(0, 100000) {
		if event.Type != flow.EvFlagResolved {
			continue
		}
		var link struct {
			FlagID  string `json:"flag_id"`
			Missing string `json:"recommendation_missing"`
		}
		if err := json.Unmarshal(event.Data, &link); err == nil && link.FlagID == flag {
			return link.Missing
		}
	}
	f.t.Fatalf("no resolution of %s", flag)
	return ""
}

func (f *advisorFixture) touch(name string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), nil, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// An ask decided while the command that was handed it is still running is counted in flight, not never sent: the
// host records the dispatch before the run starts, apart from the cursor it advances afterwards.
func TestAdviseOnceCountsAnAskDecidedDuringTheRunInFlight(t *testing.T) {
	f := newAdvisorFixture(t)
	f.touch("block")
	done := make(chan error, 1)
	go func() { done <- f.adviseOnce("operator", f.service) }()
	f.waitFor("the command to read its batch", func() bool {
		_, err := os.Stat(filepath.Join(f.dir, "blocked"))
		return err == nil
	})
	if _, err := f.engine.ResolveFlag(t.Context(), "pat", "", "F1", "sqlite"); err != nil {
		t.Fatal(err)
	}
	f.touch("release")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if missing := f.missingAdvice("F1"); missing != flow.AdvisorMissingInFlight {
		t.Fatalf("an ask decided while its run was going recorded %q, want %q", missing, flow.AdvisorMissingInFlight)
	}
}

// An ask the command left out of a successful reply, decided afterwards, is counted as finished without a
// recommendation, not in flight: the host records that the run finished before it attaches and advances.
func TestAdviseOnceCountsAnOmittedAskFinishedWithoutARecommendation(t *testing.T) {
	f := newAdvisorFixture(t)
	f.touch("empty")
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatal(err)
	}
	if asks := f.offered(); len(asks) != 0 {
		t.Fatalf("an omitted ask was not advanced: %+v", asks)
	}
	if _, err := f.engine.ResolveFlag(t.Context(), "pat", "", "F1", "sqlite"); err != nil {
		t.Fatal(err)
	}
	if missing := f.missingAdvice("F1"); missing != flow.AdvisorMissingFinished {
		t.Fatalf("an ask the advisor omitted recorded %q, want %q", missing, flow.AdvisorMissingFinished)
	}
}

// A run that fails outright does not finish its asks: they are recorded as failed and waiting to be offered again, so
// an ask decided before the next run picks it up is told apart from one whose run is still going.
func TestAdviseOnceRecordsTheAsksOfAFailedRunAsFailed(t *testing.T) {
	f := newAdvisorFixture(t)
	f.touch("fail")
	if err := f.adviseOnce("operator", f.service); err != errAdvisorCommand {
		t.Fatalf("got %v, want %v", err, errAdvisorCommand)
	}
	if _, err := f.engine.ResolveFlag(t.Context(), "pat", "", "F1", "sqlite"); err != nil {
		t.Fatal(err)
	}
	if missing := f.missingAdvice("F1"); missing != flow.AdvisorMissingRunFailed {
		t.Fatalf("an ask of a failed run recorded %q, want %q", missing, flow.AdvisorMissingRunFailed)
	}
}

// A run that times out is not recorded as failed: its asks stay in flight.
func TestAdviseOnceLeavesTheAsksOfATimedOutRunInFlight(t *testing.T) {
	f := newAdvisorFixture(t)
	timeout := "1s"
	if _, err := f.engine.SetAdvisor(t.Context(), "pat", "", "default", "advice", flow.AdvisorPatch{Timeout: &timeout}); err != nil {
		t.Fatal(err)
	}
	f.touch("slow")
	if err := f.adviseOnce("operator", f.service); err != errAdvisorTimeout {
		t.Fatalf("got %v, want %v", err, errAdvisorTimeout)
	}
	if _, err := f.engine.ResolveFlag(t.Context(), "pat", "", "F1", "sqlite"); err != nil {
		t.Fatal(err)
	}
	if missing := f.missingAdvice("F1"); missing != flow.AdvisorMissingInFlight {
		t.Fatalf("an ask of a timed-out run recorded %q, want %q", missing, flow.AdvisorMissingInFlight)
	}
}

const advisorConcurrentScript = `#!/bin/sh
in=$(cat)
case "$in" in
*HOLD*)
	touch "$ADVISOR_DIR/held"
	i=0
	while [ ! -f "$ADVISOR_DIR/release" ] && [ "$i" -lt 1000 ]; do
		sleep 0.02
		i=$((i + 1))
	done
	;;
esac
flag=$(printf '%s' "$in" | sed -n 's/.*"flag_id":"\([^"]*\)","token":"\([^"]*\)".*/\1/p' | head -n 1)
token=$(printf '%s' "$in" | sed -n 's/.*"flag_id":"\([^"]*\)","token":"\([^"]*\)".*/\2/p' | head -n 1)
printf '{"recommendations":[{"flag_id":"%s","token":"%s","answer":"postgres","reason":"r"}]}' "$flag" "$token"
`

// With a batch of one and two commands at once, the first command's recommendation is attached while the second is
// still running, not after both return.
func TestAdviseOnceAttachesACommandsRepliesWithoutWaitingForItsSiblings(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raise("HOLD: an ask whose command is slow")
	if err := os.WriteFile(filepath.Join(f.dir, "advise.sh"), []byte(advisorConcurrentScript), 0o700); err != nil {
		t.Fatal(err)
	}
	batch, concurrency := 1, 2
	if _, err := f.engine.SetAdvisor(t.Context(), "pat", "", "default", "advice", flow.AdvisorPatch{Batch: &batch, Concurrency: &concurrency}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.adviseOnce("operator", f.service) }()
	attached := func(flag string) bool {
		var rec *flow.Recommendation
		f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation(flag) })
		return rec != nil
	}
	f.waitFor("the first command's recommendation while the second command runs", func() bool {
		_, err := os.Stat(filepath.Join(f.dir, "held"))
		return err == nil && attached("F1")
	})
	select {
	case err := <-done:
		t.Fatalf("the round returned before the slow command was released: %v", err)
	default:
	}
	if attached("F2") {
		t.Fatal("the held command's recommendation was attached before it returned")
	}
	f.touch("release")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !attached("F2") {
		t.Fatal("the slow command's recommendation was not attached once it returned")
	}
}

// The host's wake for a stored advisor closes for a change in the advisor's own workstream, and not for a change in
// another workstream or for the writes of the round it just ran.
func TestStoredAdvisorWakeIgnoresOtherWorkstreamsAndItsOwnRound(t *testing.T) {
	f := newAdvisorFixture(t)
	ctx := t.Context()
	if _, err := f.engine.CreateWorkstream(ctx, "operator", "", "other", flow.PartialLimits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.SeedOwners(ctx, "operator", map[string][]string{"other": {"pat"}}); err != nil {
		t.Fatal(err)
	}
	woken := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		case <-time.After(20 * time.Millisecond):
			return false
		}
	}
	wake := f.engine.AdvisorChanged("default", "advice")
	if _, err := f.engine.SyncBacklog(ctx, "pat", "", "other", []flow.BacklogItem{{Ref: "ACME-2", Title: "Elsewhere", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	if woken(wake) {
		t.Fatal("the advisor was woken by a change in another workstream")
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatal(err)
	}
	if woken(wake) {
		t.Fatal("the advisor was woken by the dispatch, attach and advance writes of its own round")
	}
	f.raise("Which region?")
	if !woken(wake) {
		t.Fatal("the advisor was not woken by a new ask in its own workstream")
	}
}

// An ask the command omitted, decided while the host is still attaching the run's other replies and before it
// advances the cursor, is counted as finished without a recommendation: the finish is recorded as the run returns.
func TestAdviseOnceRecordsTheFinishBeforeAttaching(t *testing.T) {
	f := newAdvisorFixture(t)
	f.raise("Which region?")
	var resolved atomic.Bool
	deciding := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/attach") && resolved.CompareAndSwap(false, true) {
			if _, err := f.engine.ResolveFlag(t.Context(), "pat", "", "F2", "eu-west"); err != nil {
				t.Error(err)
			}
		}
		f.service.ServeHTTP(w, r)
	})
	if err := f.adviseOnce("operator", deciding); err != nil {
		t.Fatal(err)
	}
	if !resolved.Load() {
		t.Fatal("the round attached nothing")
	}
	if missing := f.missingAdvice("F2"); missing != flow.AdvisorMissingFinished {
		t.Fatalf("an omitted ask decided during the attach recorded %q, want %q", missing, flow.AdvisorMissingFinished)
	}
}

// A malformed question is dropped and counted without dropping the reply that carried it, and a repeated ask drops
// both of its entries while the replies for the other asks in the same output are kept.
func TestParseAdvisorReplyDropsMalformedQuestionsAndRepeatedAsksOnly(t *testing.T) {
	asks := advisorAsks("F1", "F2", "F3")
	body := `{"recommendations":[
		{"flag_id":"F1","token":"v1.F1","choice":"approve","missing_facts":["approver availability"],"reason":"r","questions":[
			{"owner":"data-team","question":"Does the export keep running?","blocker":"export-cutover"},
			{"owner":"data-team","question":"an unknown field","urgent":true},
			{"owner":"","question":"no owner"},
			{"owner":"data-team","question":""},
			"not a question"
		]},
		{"flag_id":"F2","token":"v1.F2","answer":"first","reason":"r"},
		{"flag_id":"F2","token":"v1.F2","answer":"second","reason":"r"},
		{"flag_id":"F3","token":"v1.F3","abstain":true,"missing_facts":["row count"],"reason":"r","questions":[{"owner":"ops","question":"How many rows?"}]}
	]}`
	parsed, ok := parseAdvisorReply([]byte(body), asks)
	if !ok || len(parsed.replies) != 2 || parsed.replies[0].FlagID != "F1" || parsed.replies[1].FlagID != "F3" {
		t.Fatalf("replies %+v ok %t", parsed.replies, ok)
	}
	first, third := parsed.replies[0], parsed.replies[1]
	if len(first.Questions) != 1 || first.Questions[0] != (flow.OwnerQuestion{Owner: "data-team", Question: "Does the export keep running?", Blocker: "export-cutover"}) ||
		len(first.MissingFacts) != 1 || first.Choice != "approve" {
		t.Fatalf("F1 reply: %+v", first)
	}
	if len(third.Questions) != 1 || !third.Abstain {
		t.Fatalf("F3 reply: %+v", third)
	}
	if parsed.dropped != 2 || parsed.questionsDropped != 4 || parsed.named != 3 {
		t.Fatalf("dropped %d, questions dropped %d, named %d", parsed.dropped, parsed.questionsDropped, parsed.named)
	}
}

func TestAdvisorResendTellsARetryFromARecheck(t *testing.T) {
	for _, tc := range []struct {
		ask     flow.AdvisorAsk
		retried bool
		want    string
	}{
		{flow.AdvisorAsk{Delivery: 1}, false, ""},
		{flow.AdvisorAsk{Delivery: 1}, true, flow.RecommendationRetry},
		{flow.AdvisorAsk{Delivery: 1, Retry: true}, false, flow.RecommendationRetry},
		{flow.AdvisorAsk{Delivery: 2, Recheck: true}, false, flow.RecommendationRecheck},
		{flow.AdvisorAsk{Delivery: 2, Recheck: true}, true, flow.RecommendationRecheck},
	} {
		if got := advisorResend(tc.ask, tc.retried); got != tc.want {
			t.Errorf("ask %+v retried %t: got %q, want %q", tc.ask, tc.retried, got, tc.want)
		}
	}
}

// The host records a first run of a delivery plainly, and a run of the same delivery after a round that failed as a
// retry, with the delivery number and the advisor definition it read the batch under.
func TestAdviseOnceRecordsARetryOfTheSameDelivery(t *testing.T) {
	f := newAdvisorFixture(t)
	if err := os.WriteFile(filepath.Join(f.dir, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != errAdvisorCommand {
		t.Fatalf("got %v, want %v", err, errAdvisorCommand)
	}
	if asks := f.offered(); len(asks) != 1 || !asks[0].Retry || asks[0].Delivery != 1 {
		t.Fatalf("the failed delivery is not offered again as a retry: %+v", asks)
	}
	if err := os.Remove(filepath.Join(f.dir, "fail")); err != nil {
		t.Fatal(err)
	}
	if err := f.adviseOnce("operator", f.service); err != nil {
		t.Fatal(err)
	}
	var rec *flow.Recommendation
	f.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F1") })
	if rec == nil || rec.Resend != flow.RecommendationRetry || rec.Delivery != 1 || rec.AskToken == "" {
		t.Fatalf("retried delivery: %+v", rec)
	}

	fresh := newAdvisorFixture(t)
	if err := fresh.adviseOnce("operator", fresh.service); err != nil {
		t.Fatal(err)
	}
	fresh.engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F1") })
	if rec == nil || rec.Resend != "" || rec.Delivery != 1 {
		t.Fatalf("first delivery: %+v", rec)
	}
}
