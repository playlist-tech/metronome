package flow_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type exposureRollout struct {
	*featureFlagProvider
	fake *fakeFeatureFlags
}

func startExposureRollout(t *testing.T, wait bool, beforeStart ...func(h *harness)) *exposureRollout {
	t.Helper()
	settings := flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}}
	if wait {
		settings.ExposureWait = new(true)
	}
	x := &exposureRollout{featureFlagProvider: newFeatureFlagProvider(t, settings), fake: newFakeFeatureFlags(flow.FeatureFlagActions...)}
	h := x.h
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.mergeItem("I1", 50)
	for _, before := range beforeStart {
		before(h)
	}
	h.sharedRelease(checkoutRollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	return x
}

func (x *exposureRollout) runReads() int {
	x.t.Helper()
	reported, err := x.h.eng.RunFeatureFlags(ctx(), "flags-loop", "default", allFeatureFlagActions, featureFlagSecret, x.fake.run)
	x.h.ok(flow.Result{}, err)
	return reported
}

func (x *exposureRollout) wantWaiting(context string) {
	x.t.Helper()
	x.h.ok(x.h.eng.Tick(ctx()))
	if r := x.h.release("REL1"); r.Phase != flow.RolloutExposure {
		x.t.Fatalf("%s: release = %s wake %s, want waiting for exposure", context, r.Phase, r.WakeAt)
	}
}

func TestRolloutStepWaitsForTheReadToReportItsExposureBeforeObserving(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.wantWaiting("before any read")
	deadline := h.clock.Now().Add(time.Hour)
	if view, _ := h.boardRelease("REL1"); !strings.Contains(view.Status.Line, "waiting for the feature_flag read to report exposure internal") ||
		!strings.Contains(view.Status.Line, "next check "+deadline.UTC().Format("2006-01-02 15:04 UTC")) || !h.release("REL1").WakeAt.Equal(deadline) {
		t.Fatalf("board status = %+v wake %s, want the deadline %s shown", view.Status, h.release("REL1").WakeAt, deadline)
	}
	h.clock.advance(3 * time.Hour)
	x.wantWaiting("with the read not yet run")
	x.fake.states["new-checkout"] = "Internal"
	if x.runReads() != 1 || x.fake.calls[0].Key != "new-checkout" || x.fake.calls[0].Environment != "production" {
		t.Fatalf("reads = %+v", x.fake.calls)
	}
	h.ok(h.eng.Tick(ctx()))
	started := h.clock.Now()
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || r.Step != 0 || !r.WakeAt.Equal(started.Add(time.Hour)) {
		t.Fatalf("release = %s step %d wake %s, want observing step 1 for an hour from %s", r.Phase, r.Step, r.WakeAt, started)
	}
	h.eng = h.reload()
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(started.Add(time.Hour)) {
		t.Fatalf("replayed release = %s wake %s", r.Phase, r.WakeAt)
	}
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutChecking {
		t.Fatalf("release = %s after the window, want checking", r.Phase)
	}
	report := passedCheck
	report.Step = 1
	h.ok(h.eng.ReportRolloutStep(ctx(), "operator", "", "REL1", report))
	x.wantWaiting("at step 2 before its read")
	x.fake.states["new-checkout"] = "25%"
	if x.runReads() != 1 {
		t.Fatal("step 2's read did not run")
	}
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || r.Step != 1 || !r.WakeAt.Equal(h.clock.Now().Add(2*time.Hour)) {
		t.Fatalf("release = %s step %d wake %s, want observing step 2", r.Phase, r.Step, r.WakeAt)
	}
}

func TestRolloutStepKeepsItsTimerWithoutTheExposureWait(t *testing.T) {
	x := startExposureRollout(t, false)
	h := x.h
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(h.clock.Now().Add(time.Hour)) {
		t.Fatalf("release = %s wake %s, want observing for an hour", r.Phase, r.WakeAt)
	}
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutChecking || len(x.fake.calls) != 0 {
		t.Fatalf("release = %s with reads %+v, want checking with no read run", r.Phase, x.fake.calls)
	}
	for _, event := range h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvRolloutExposureAwaited || event.Type == flow.EvRolloutExposureReached {
			t.Fatalf("the timer path wrote %s", event.Type)
		}
	}
}

func TestRolloutExposureWaitFailsClosedOnAMissingOrIncompleteRead(t *testing.T) {
	for name, read := range map[string]func(x *exposureRollout){
		"incomplete": func(x *exposureRollout) { x.fake.output = []byte(`{"action":"read","verdict":"done"`) },
		"no state": func(x *exposureRollout) {
			x.fake.output = []byte(`{"action":"read","verdict":"done","summary":"read"}`)
		},
		"failed": func(x *exposureRollout) { x.fake.err = errors.New("acme-flags unreachable") },
		"another exposure": func(x *exposureRollout) {
			x.fake.states["new-checkout"] = "off"
		},
		"unsummarised": func(x *exposureRollout) {
			x.fake.states["new-checkout"] = "internal"
			x.fake.foreign["new-checkout"] = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := startExposureRollout(t, true)
			read(x)
			if x.runReads() != 1 {
				t.Fatal("the step's read did not run")
			}
			for range 2 {
				x.h.clock.advance(2 * time.Hour)
				x.wantWaiting(name)
			}
			x.h.eng = x.h.reload()
			x.wantWaiting(name + " after replay")
		})
	}
}

func TestRolloutExposureQueuesTheStepsReadOnceAProviderIsBoundLate(t *testing.T) {
	x := startExposureRollout(t, true, func(h *harness) { h.ok(h.eng.RemovePublisher(ctx(), "owner", "", "default", "flags")) })
	h := x.h
	if runs := x.runs(); len(runs) != 0 {
		t.Fatalf("runs = %+v, want none queued without a provider", runs)
	}
	h.clock.advance(10 * time.Minute)
	x.wantWaiting("with no provider bound")
	if runs := x.runs(); len(runs) != 0 {
		t.Fatalf("runs = %+v, want none queued while no provider is bound", runs)
	}
	spec := flagProviderPublisher("flags")
	spec.Params = map[string]string{"project": "web"}
	h.ok(h.eng.AddPublisher(ctx(), "owner", "", "default", spec))
	x.wantWaiting("right after the provider is bound")
	runs := x.runs()
	if read, ok := runs["FF1"]; len(runs) != 1 || !ok || read.Request.IdempotencyKey != "metronome/default/REL1/read/rollout_step/step-1/production" ||
		read.Request.Project != "web" || read.Request.Key != "new-checkout" || read.Occurrence != "step-1" {
		t.Fatalf("runs = %+v, want the step's read queued once the provider is bound", runs)
	}
	x.fake.states["new-checkout"] = "internal"
	if x.runReads() != 1 {
		t.Fatal("the late read did not run")
	}
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(h.clock.Now().Add(time.Hour)) {
		t.Fatalf("release = %s wake %s, want observing for an hour", r.Phase, r.WakeAt)
	}
	if open := h.openFlags(); open != 0 {
		t.Fatalf("open asks = %d, want none", open)
	}
}

func TestRolloutExposureReadThatFailsOnceIsReadAgainWithBackoff(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.fake.err = errors.New("acme-flags unreachable")
	if x.runReads() != 1 {
		t.Fatal("the step's read did not run")
	}
	failed := h.clock.Now()
	if run := x.runs()["FF1"]; run.Result == nil || run.Result.Succeeded() || run.FailureFlag != "" {
		t.Fatalf("FF1 = %+v (result %+v), want failed with no ask of its own", run, run.Result)
	}
	if open := h.openFlags(); open != 0 {
		t.Fatalf("open asks = %d after one failed read, want none", open)
	}
	x.wantWaiting("right after the failed read")
	if r := h.release("REL1"); !r.WakeAt.Equal(failed.Add(5 * time.Minute)) {
		t.Fatalf("wake = %s, want the retry at %s", r.WakeAt, failed.Add(5*time.Minute))
	}
	h.clock.advance(4 * time.Minute)
	x.wantWaiting("before the backoff passes")
	if len(x.runs()) != 1 {
		t.Fatalf("runs = %+v, want no retry before the backoff", x.runs())
	}
	h.clock.advance(time.Minute)
	x.wantWaiting("with the retry queued")
	retry, ok := x.runs()["FF2"]
	if !ok || retry.Request.IdempotencyKey != x.runs()["FF1"].Request.IdempotencyKey+"/2" || retry.Occurrence != "step-1" {
		t.Fatalf("runs = %+v, want a fresh read of step 1", x.runs())
	}
	x.fake.err = nil
	x.fake.states["new-checkout"] = "internal"
	if x.runReads() != 1 {
		t.Fatal("the retry did not run")
	}
	h.ok(h.eng.Tick(ctx()))
	started := h.clock.Now()
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(started.Add(time.Hour)) {
		t.Fatalf("release = %s wake %s, want observing for an hour", r.Phase, r.WakeAt)
	}
	h.eng = h.reload()
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(started.Add(time.Hour)) || len(x.runs()) != 2 || h.openFlags() != 0 {
		t.Fatalf("replayed release = %s wake %s with runs %d and %d open asks", r.Phase, r.WakeAt, len(x.runs()), h.openFlags())
	}
}

func TestRolloutExposureBackoffDoublesUpToAnHour(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.fake.states["new-checkout"] = "off"
	var gaps []time.Duration
	last := h.clock.Now()
	for len(gaps) < 6 {
		if x.runReads() == 1 {
			last = h.clock.Now()
		}
		h.clock.advance(time.Minute)
		before := len(x.runs())
		h.ok(h.eng.Tick(ctx()))
		if len(x.runs()) > before {
			gaps = append(gaps, h.clock.Now().Sub(last))
		}
	}
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour}
	for i := range want {
		if gaps[i] != want[i] {
			t.Fatalf("retry gaps = %v, want %v", gaps, want)
		}
	}
}

func rolloutExposureAsks(h *harness) []flow.Flag {
	var out []flow.Flag
	for _, f := range h.engFlags() {
		if strings.Contains(f.Question, "is still waiting for feature_flag reads") {
			out = append(out, f)
		}
	}
	return out
}

// timeOutExposureRollout leaves step 1 reading off past its deadline and returns its one deadline ask.
func timeOutExposureRollout(t *testing.T) (*exposureRollout, flow.Flag) {
	t.Helper()
	x := startExposureRollout(t, true)
	h := x.h
	deadline := h.clock.Now().Add(time.Hour)
	x.fake.states["new-checkout"] = "off"
	for h.clock.Now().Before(deadline) {
		x.runReads()
		if r := h.release("REL1"); r.Phase != flow.RolloutExposure || r.WakeAt.IsZero() || r.WakeAt.After(deadline) {
			t.Fatalf("release = %s wake %s before the deadline, want a wake no later than %s", r.Phase, r.WakeAt, deadline)
		}
		if view, _ := h.boardRelease("REL1"); !strings.Contains(view.Status.Line, "next check "+h.release("REL1").WakeAt.UTC().Format("2006-01-02 15:04 UTC")) {
			t.Fatalf("board status = %+v, want the wake shown", view.Status)
		}
		if asks := rolloutExposureAsks(h); len(asks) != 0 {
			t.Fatalf("asks = %+v before the deadline", asks)
		}
		h.clock.advance(5 * time.Minute)
		x.wantWaiting("before the deadline")
	}
	asks := rolloutExposureAsks(h)
	if len(asks) != 1 {
		t.Fatalf("asks = %+v, want one deadline ask", asks)
	}
	ask := asks[0]
	for _, text := range []string{"REL1 step 1", "production: read FF", "reported exposure off", "Answer wait", "advance", "rollback", "turn new-checkout off for everyone"} {
		if !strings.Contains(ask.Question, text) {
			t.Fatalf("ask = %q, want it to say %q", ask.Question, text)
		}
	}
	if ask.Owner != "grace" || ask.Closed || h.release("REL1").ExposureFlag != ask.ID {
		t.Fatalf("ask = %+v, release ask %q, want an open ask to the release owner", ask, h.release("REL1").ExposureFlag)
	}
	if view, _ := h.boardRelease("REL1"); !strings.Contains(view.Status.Line, "asked grace to keep waiting, advance or roll back") {
		t.Fatalf("board status = %+v", view.Status)
	}
	return x, ask
}

func TestRolloutExposureDeadlineAsksTheReleaseOwnerOnce(t *testing.T) {
	x, ask := timeOutExposureRollout(t)
	h := x.h
	for range 3 {
		x.runReads()
		h.clock.advance(2 * time.Hour)
		x.wantWaiting("after the deadline")
	}
	if asks := rolloutExposureAsks(h); len(asks) != 1 || h.openFlags() != 1 {
		t.Fatalf("asks = %+v with %d open, want the one deadline ask", asks, h.openFlags())
	}
	h.eng = h.reload()
	x.wantWaiting("after replay")
	if asks := rolloutExposureAsks(h); len(asks) != 1 || h.release("REL1").ExposureFlag != ask.ID {
		t.Fatalf("replayed asks = %+v", asks)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "grace", "", ask.ID, "keep waiting"))
	for range 2 {
		x.runReads()
		h.clock.advance(2 * time.Hour)
		x.wantWaiting("after the owner chose to keep waiting")
	}
	if asks := rolloutExposureAsks(h); len(asks) != 1 || h.openFlags() != 0 {
		t.Fatalf("asks = %+v with %d open after keep waiting, want no new ask", asks, h.openFlags())
	}
	x.fake.states["new-checkout"] = "internal"
	x.runReads()
	h.clock.advance(2 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || r.ExposureFlag != "" {
		t.Fatalf("release = %s with ask %q, want observing once a read reports the audience", r.Phase, r.ExposureFlag)
	}
}

func TestRolloutExposureDeadlineAnswers(t *testing.T) {
	t.Run("advance", func(t *testing.T) {
		x, ask := timeOutExposureRollout(t)
		h := x.h
		h.ok(h.eng.ResolveFlag(ctx(), "grace", "", ask.ID, "Advance"))
		h.ok(h.eng.Tick(ctx()))
		if r := h.release("REL1"); r.Phase != flow.RolloutObserving || r.Step != 0 || !r.WakeAt.Equal(h.clock.Now().Add(time.Hour)) {
			t.Fatalf("release = %s step %d wake %s, want step 1 observing for an hour", r.Phase, r.Step, r.WakeAt)
		}
	})
	t.Run("roll back", func(t *testing.T) {
		x, ask := timeOutExposureRollout(t)
		h := x.h
		h.ok(h.eng.ResolveFlag(ctx(), "grace", "", ask.ID, "roll back"))
		h.ok(h.eng.Tick(ctx()))
		r := h.release("REL1")
		if r.Phase != flow.RolloutPaused || len(r.Results) != 1 || r.Results[0].Outcome != "failed" || !strings.Contains(r.Results[0].Reason, "grace chose to roll back") {
			t.Fatalf("release = %s results %+v, want paused for the owner to roll back", r.Phase, r.Results)
		}
		if view, _ := h.boardRelease("REL1"); !strings.Contains(view.Status.Line, "turn new-checkout off for everyone") {
			t.Fatalf("board status = %+v", view.Status)
		}
		h.eng = h.reload()
		if r := h.release("REL1"); r.Phase != flow.RolloutPaused {
			t.Fatalf("replayed release = %s", r.Phase)
		}
	})
}

func TestRolloutExposureWaitIsRefusedWithoutAReadToQueue(t *testing.T) {
	x := startExposureRollout(t, false)
	h := x.h
	refused(h, flow.CodeInvalid, "exposure_wait needs read on at rollout_step with at least one environment", func() (flow.Result, error) {
		return h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Environments: &[]string{}}, ExposureWait: new(true)})
	})
	if _, err := (flow.WorkstreamDefaults{FeatureFlag: flow.PartialFeatureFlagSettings{
		Read:         flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep)},
		ExposureWait: new(true),
	}}).Canonical(); flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), "at least one environment") {
		t.Fatalf("defaults with no read environment = %v, want refused", err)
	}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{ExposureWait: new(true)}))
	refused(h, flow.CodeInvalid, "at least one environment", func() (flow.Result, error) {
		return h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Environments: &[]string{}}})
	})
}

func TestRolloutExposureWaitInheritedWithoutAReadEnvironmentIsRefusedBeforeTheProvider(t *testing.T) {
	x := startExposureRollout(t, false, func(h *harness) {
		h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Environments: &[]string{}}}))
		h.cfg.WorkstreamDefaults.FeatureFlag = flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}, ExposureWait: new(true)}
		h.eng = h.reload()
		if view := workstreamView(h.eng, "default"); !view.FeatureFlag.ExposureWait || len(view.FeatureFlag.Read.Environments) != 0 {
			t.Fatalf("feature_flag = %+v, want exposure_wait from the defaults over no read environment", view.FeatureFlag)
		}
	})
	h := x.h
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(h.clock.Now().Add(time.Hour)) {
		t.Fatalf("release = %s wake %s, want observing for an hour", r.Phase, r.WakeAt)
	}
	reasons := refusedFeatureFlagEvents(h)
	if len(reasons) != 1 || !strings.Contains(reasons[0], "release REL1 step 1 keeps its timer") || !strings.Contains(reasons[0], "at least one environment") {
		t.Fatalf("refusals = %v, want one for the step", reasons)
	}
	for _, event := range h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvRolloutExposureAwaited {
			t.Fatalf("a wait with no read to queue wrote %s", event.Type)
		}
	}
	x.runReads()
	if len(x.fake.calls) != 0 || len(x.runs()) != 0 {
		t.Fatalf("provider calls = %+v, runs = %+v, want none", x.fake.calls, x.runs())
	}
}

func TestTurningTheExposureWaitOffStartsAWaitingStepsTimer(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.wantWaiting("before any read")
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{ExposureWait: new(false)}))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(h.clock.Now().Add(time.Hour)) {
		t.Fatalf("release = %s wake %s, want observing for an hour", r.Phase, r.WakeAt)
	}
}

func TestFeatureFlagExposureWaitIsAReportedSettingOnlyOwnersChange(t *testing.T) {
	h := featureFlagHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.FeatureFlag.Read = flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}
	})
	if view := workstreamView(h.eng, "default"); view.FeatureFlag.ExposureWait || view.Sources["feature_flag.exposure_wait"] != flow.SettingSourceBuiltIn {
		t.Fatalf("exposure_wait = %t from %q", view.FeatureFlag.ExposureWait, view.Sources["feature_flag.exposure_wait"])
	}
	wait := flow.PartialFeatureFlagSettings{ExposureWait: new(true)}
	refused(h, flow.CodeForbidden, "owner or operator", func() (flow.Result, error) {
		return h.eng.SetFeatureFlagSettings(ctx(), "stranger", "", "default", wait)
	})
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", wait))
	h.eng = h.reload()
	if view := workstreamView(h.eng, "default"); !view.FeatureFlag.ExposureWait || view.Sources["feature_flag.exposure_wait"] != flow.SettingSourceWorkstream {
		t.Fatalf("exposure_wait = %t from %q", view.FeatureFlag.ExposureWait, view.Sources["feature_flag.exposure_wait"])
	}
	refused(h, flow.CodeInvalid, "exposure_wait needs read on at rollout_step", func() (flow.Result, error) {
		return h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{At: new(flow.FeatureFlagAtReleaseFinished)}})
	})
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "owner", "", "default", []string{"feature_flag.exposure_wait"}))
	if view := workstreamView(h.reload(), "default"); view.FeatureFlag.ExposureWait || view.Sources["feature_flag.exposure_wait"] != flow.SettingSourceBuiltIn {
		t.Fatalf("inherited exposure_wait = %t from %q", view.FeatureFlag.ExposureWait, view.Sources["feature_flag.exposure_wait"])
	}
}

func TestRolloutExposureReadsAgainAfterAReadThatRanBeforeTheRunnerExposedTheStep(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.fake.states["new-checkout"] = "off"
	if x.runReads() != 1 {
		t.Fatal("the step's read did not run")
	}
	x.wantWaiting("right after the early read")
	if len(x.runs()) != 1 {
		t.Fatalf("runs = %+v, want no re-read before the retry interval", x.runs())
	}
	h.clock.advance(5 * time.Minute)
	x.wantWaiting("with the re-read queued")
	reread, ok := x.runs()["FF2"]
	if !ok || reread.Request.IdempotencyKey != x.runs()["FF1"].Request.IdempotencyKey+"/2" || reread.Occurrence != "step-1" || reread.Request.Environment != "production" {
		t.Fatalf("runs = %+v, want a fresh read of step 1", x.runs())
	}
	if open := h.openFlags(); open != 0 {
		t.Fatalf("open asks = %d after one early read, want none", open)
	}
	x.fake.states["new-checkout"] = "internal"
	if x.runReads() != 1 {
		t.Fatal("the re-read did not run")
	}
	h.ok(h.eng.Tick(ctx()))
	started := h.clock.Now()
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(started.Add(time.Hour)) {
		t.Fatalf("release = %s wake %s, want observing for an hour", r.Phase, r.WakeAt)
	}
	h.eng = h.reload()
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(started.Add(time.Hour)) || len(x.runs()) != 2 {
		t.Fatalf("replayed release = %s wake %s with runs %d", r.Phase, r.WakeAt, len(x.runs()))
	}
}

func TestRolloutExposureWaitFromWorkstreamDefaultsNeedsTheWorkstreamsReadAtRolloutStep(t *testing.T) {
	for name, own := range map[string]flow.PartialFeatureFlagAction{
		"read off":        {Enabled: new(false)},
		"read at another": {At: new(flow.FeatureFlagAtReleaseFinished)},
	} {
		t.Run(name, func(t *testing.T) {
			x := startExposureRollout(t, false, func(h *harness) {
				h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: own}))
				h.cfg.WorkstreamDefaults.FeatureFlag = flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}, ExposureWait: new(true)}
				h.eng = h.reload()
				if view := workstreamView(h.eng, "default"); !view.FeatureFlag.ExposureWait || view.Sources["feature_flag.exposure_wait"] != flow.SettingSourceDefaults {
					t.Fatalf("exposure_wait = %t from %q, want on from the defaults", view.FeatureFlag.ExposureWait, view.Sources["feature_flag.exposure_wait"])
				}
			})
			h := x.h
			if r := h.release("REL1"); r.Phase != flow.RolloutObserving || !r.WakeAt.Equal(h.clock.Now().Add(time.Hour)) {
				t.Fatalf("release = %s wake %s, want observing for an hour", r.Phase, r.WakeAt)
			}
			for _, event := range h.eng.EventsAfter(0, 100000) {
				if event.Type == flow.EvRolloutExposureAwaited {
					t.Fatalf("a workstream with no read at rollout_step wrote %s", event.Type)
				}
			}
			if reasons := refusedFeatureFlagEvents(h); len(reasons) != 1 || !strings.Contains(reasons[0], "exposure_wait needs read on at rollout_step") {
				t.Fatalf("refusals = %v, want the step's refused wait recorded", reasons)
			}
		})
	}
}

func TestRolloutExposureUnsummarisedReadAsksTheReleaseOwnerOnceWithoutWaitingForTheDeadline(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.fake.states["new-checkout"] = "internal"
	x.fake.foreign["new-checkout"] = true
	if x.runReads() != 1 {
		t.Fatal("the step's read did not run")
	}
	x.wantWaiting("after an unsummarised read")
	asks := rolloutExposureAsks(h)
	if len(asks) != 1 || h.openFlags() != 1 || asks[0].Owner != "grace" || !strings.Contains(asks[0].Question, "reported exposure "+flow.FeatureFlagUnsummarised) {
		t.Fatalf("asks = %+v with %d open, want the one step ask", asks, h.openFlags())
	}
	if run := x.runs()["FF1"]; run.StepFlag != "" || run.FailureFlag != "" {
		t.Fatalf("FF1 = %+v, want no ask of its own", run)
	}
	h.clock.advance(2 * time.Hour)
	x.wantWaiting("after the deadline")
	if len(rolloutExposureAsks(h)) != 1 || h.openFlags() != 1 || len(x.runs()) != 1 {
		t.Fatalf("asks = %+v runs = %d, want no repeat ask and no re-read", rolloutExposureAsks(h), len(x.runs()))
	}
	h.ok(h.eng.ResolveFlag(ctx(), "grace", "", asks[0].ID, "advance"))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving {
		t.Fatalf("release = %s, want observing after the owner advanced", r.Phase)
	}
}
