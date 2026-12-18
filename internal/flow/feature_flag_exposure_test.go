package flow_test

import (
	"encoding/json"
	"errors"
	"fmt"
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
	return startExposureRolloutWith(t, settings, beforeStart...)
}

func startExposureRolloutWith(t *testing.T, settings flow.PartialFeatureFlagSettings, beforeStart ...func(h *harness)) *exposureRollout {
	t.Helper()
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
	h.ok(h.eng.Tick(ctx()))
	answered := h.clock.Now()
	x.runReads()
	h.clock.advance(30 * time.Minute)
	x.wantWaiting("before the new deadline")
	if asks := rolloutExposureAsks(h); len(asks) != 1 || h.openFlags() != 0 {
		t.Fatalf("asks = %+v with %d open after keep waiting, want no new ask before the new deadline", asks, h.openFlags())
	}
	h.clock.advance(31 * time.Minute)
	x.wantNewExposureAsk(ask.ID, "after the new deadline "+answered.Add(time.Hour).String())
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

func TestRolloutExposureWaitInheritedFromDefaultsDoesNotRefuseUnrelatedSettingChanges(t *testing.T) {
	x := startExposureRollout(t, false, func(h *harness) {
		h.cfg.WorkstreamDefaults.FeatureFlag = flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}, ExposureWait: new(true)}
		h.eng = h.reload()
	})
	h := x.h
	if view := workstreamView(h.eng, "default"); !view.FeatureFlag.ExposureWait || view.Sources["feature_flag.exposure_wait"] != flow.SettingSourceDefaults {
		t.Fatalf("exposure_wait = %t from %q, want on from the defaults", view.FeatureFlag.ExposureWait, view.Sources["feature_flag.exposure_wait"])
	}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(false)}}))
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Create: flow.PartialFeatureFlagAction{Confirm: new(true)}}))
	refused(h, flow.CodeInvalid, "exposure_wait needs read on at rollout_step", func() (flow.Result, error) {
		return h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{ExposureWait: new(true)})
	})
}

func TestInheritingAnUnrelatedFeatureFlagSettingDoesNotRefuseAnInheritedExposureWait(t *testing.T) {
	x := startExposureRollout(t, false, func(h *harness) {
		h.cfg.WorkstreamDefaults.FeatureFlag = flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}, ExposureWait: new(true)}
		h.eng = h.reload()
	})
	h := x.h
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(false)}}))
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Create: flow.PartialFeatureFlagAction{Confirm: new(true)}}))
	view := workstreamView(h.eng, "default")
	if view.Sources["feature_flag.exposure_wait"] != flow.SettingSourceDefaults || view.Sources["feature_flag.create.confirm"] != flow.SettingSourceWorkstream {
		t.Fatalf("sources = %v, want exposure_wait from the defaults and create.confirm from the workstream", view.Sources)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "owner", "", "default", []string{"feature_flag.create.confirm"}))
	if view := workstreamView(h.eng, "default"); view.Sources["feature_flag.create.confirm"] == flow.SettingSourceWorkstream || !view.FeatureFlag.ExposureWait || view.FeatureFlag.Read.Enabled {
		t.Fatalf("feature_flag = %+v, sources = %v, want create.confirm inherited and the inherited wait over the read that is off", view.FeatureFlag, view.Sources)
	}
}

func TestInheritingTheReadEnvironmentsBehindTheWorkstreamsOwnExposureWaitIsRefused(t *testing.T) {
	x := startExposureRollout(t, false, func(h *harness) {
		h.cfg.WorkstreamDefaults.FeatureFlag = flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep)}}
		h.eng = h.reload()
	})
	h := x.h
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Environments: &[]string{"production"}}, ExposureWait: new(true)}))
	view := workstreamView(h.eng, "default")
	if view.Sources["feature_flag.exposure_wait"] != flow.SettingSourceWorkstream || view.Sources["feature_flag.read.environments"] != flow.SettingSourceWorkstream {
		t.Fatalf("sources = %v, want exposure_wait and read.environments from the workstream", view.Sources)
	}
	refused(h, flow.CodeInvalid, "at least one environment", func() (flow.Result, error) {
		return h.eng.InheritWorkstreamSettings(ctx(), "owner", "", "default", []string{"feature_flag.read.environments"})
	})
	if view := workstreamView(h.eng, "default"); view.Sources["feature_flag.read.environments"] != flow.SettingSourceWorkstream || len(view.FeatureFlag.Read.Environments) != 1 {
		t.Fatalf("read environments = %v from %q, want the refused inherit to leave them", view.FeatureFlag.Read.Environments, view.Sources["feature_flag.read.environments"])
	}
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

// wantNewExposureAsk ticks and returns the deadline ask the release now waits on, which must differ from old.
func (x *exposureRollout) wantNewExposureAsk(old, context string) flow.Flag {
	x.t.Helper()
	x.wantWaiting(context)
	id := x.h.release("REL1").ExposureFlag
	if id == "" || id == old {
		x.t.Fatalf("%s: release ask = %q, want an ask other than %q", context, id, old)
	}
	for _, f := range rolloutExposureAsks(x.h) {
		if f.ID == id && !f.Closed {
			return f
		}
	}
	x.t.Fatalf("%s: ask %s is not open: %+v", context, id, rolloutExposureAsks(x.h))
	return flow.Flag{}
}

func TestRolloutExposureUnsummarisedReadAnsweredWaitIsAskedAgainLater(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.fake.states["new-checkout"] = "internal"
	x.fake.foreign["new-checkout"] = true
	x.runReads()
	x.wantWaiting("after an unsummarised read")
	ask := rolloutExposureAsks(h)[0]
	h.ok(h.eng.ResolveFlag(ctx(), "grace", "", ask.ID, "wait"))
	h.ok(h.eng.Tick(ctx()))
	answered := h.clock.Now()
	if r := h.release("REL1"); r.Phase != flow.RolloutExposure || !r.WakeAt.Equal(answered.Add(time.Hour)) {
		t.Fatalf("release = %s wake %s, want waiting with a next check an hour after the answer", r.Phase, r.WakeAt)
	}
	if view, _ := h.boardRelease("REL1"); !strings.Contains(view.Status.Line, "next check "+answered.Add(time.Hour).UTC().Format("2006-01-02 15:04 UTC")) {
		t.Fatalf("board status = %+v, want the next check shown", view.Status)
	}
	h.clock.advance(30 * time.Minute)
	x.wantWaiting("before the next check")
	if len(rolloutExposureAsks(h)) != 1 || h.openFlags() != 0 || len(x.runs()) != 1 {
		t.Fatalf("asks = %+v with %d open, want no ask yet and no re-read", rolloutExposureAsks(h), h.openFlags())
	}
	h.eng = h.reload()
	h.clock.advance(30 * time.Minute)
	second := x.wantNewExposureAsk(ask.ID, "at the next check")
	if second.Owner != "grace" || len(rolloutExposureAsks(h)) != 2 || h.openFlags() != 1 {
		t.Fatalf("second ask = %+v, asks = %d, open = %d, want one new open ask to the release owner", second, len(rolloutExposureAsks(h)), h.openFlags())
	}
	h.clock.advance(time.Hour)
	x.wantWaiting("while the second ask is open")
	if len(rolloutExposureAsks(h)) != 2 {
		t.Fatalf("asks = %d, want no ask while one is open", len(rolloutExposureAsks(h)))
	}
	h.ok(h.eng.ResolveFlag(ctx(), "grace", "", second.ID, "keep waiting"))
	h.ok(h.eng.Tick(ctx()))
	h.clock.advance(time.Hour)
	x.wantNewExposureAsk(second.ID, "an hour after the second ask was answered")
	if len(rolloutExposureAsks(h)) != 3 || h.openFlags() != 1 {
		t.Fatalf("asks = %d with %d open, want a third ask only after the second was answered", len(rolloutExposureAsks(h)), h.openFlags())
	}
}

// closeAskWithoutAnswer records the closure the engine writes when it closes an open ask without anyone answering it
// (closeOpenFlags: an item parked, dropped or finished by hand): a flag_resolved event carrying the
// closed_without_answer resolution. No command in this harness closes a release's deadline ask that way while the
// step still waits, since the engine's own closers also end the step, so the event is appended to the log directly
// and the engine reloaded from it.
func (x *exposureRollout) closeAskWithoutAnswer(flagID, reason string) {
	x.t.Helper()
	h := x.h
	data, err := json.Marshal(map[string]string{"flag_id": flagID, "answer": reason, "resolution": "closed_without_answer"})
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := h.store.Append(ctx(), []flow.Event{{ID: "close-without-answer-" + flagID, Type: flow.EvFlagResolved, At: h.clock.Now(), Actor: "system", Data: data}}); err != nil {
		x.t.Fatal(err)
	}
	h.eng = h.reload()
	for _, f := range h.engFlags() {
		if f.ID == flagID && (!f.Closed || f.Answer != reason) {
			x.t.Fatalf("flag = %+v, want it closed by %q", f, reason)
		}
	}
}

func TestRolloutExposureAskClosedWithoutAnAnswerIsAskedAgainLater(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(t *testing.T) *exposureRollout
	}{
		{"unsummarised read", func(t *testing.T) *exposureRollout {
			x := startExposureRollout(t, true)
			x.fake.states["new-checkout"] = "internal"
			x.fake.foreign["new-checkout"] = true
			x.runReads()
			return x
		}},
		{"read stopped by a declined confirm", func(t *testing.T) *exposureRollout {
			x := startExposureRolloutWith(t, flow.PartialFeatureFlagSettings{ExposureWait: new(true),
				Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}, Confirm: new(true)}})
			for _, f := range x.h.engFlags() {
				if strings.Contains(f.Question, "Confirm feature_flag read") {
					x.h.ok(x.h.eng.ResolveFlag(ctx(), "pat", "", f.ID, "no"))
				}
			}
			x.runReads()
			return x
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := tc.start(t)
			h := x.h
			x.wantWaiting("before the ask closes")
			asks := rolloutExposureAsks(h)
			if len(asks) != 1 || asks[0].Closed {
				t.Fatalf("asks = %+v, want the one open deadline ask", asks)
			}
			reads := len(x.runs())
			x.closeAskWithoutAnswer(asks[0].ID, "item parked")
			x.wantWaiting("right after the ask closed")
			closedAt := h.clock.Now()
			r := h.release("REL1")
			if !r.WakeAt.Equal(closedAt.Add(time.Hour)) {
				t.Fatalf("release = %s wake %s, want a next check an hour after the ask closed (%s)", r.Phase, r.WakeAt, closedAt.Add(time.Hour))
			}
			if len(rolloutExposureAsks(h)) != 1 || h.openFlags() != 0 || len(x.runs()) != reads {
				t.Fatalf("asks = %+v with %d open, %d runs, want no new ask and no new read yet", rolloutExposureAsks(h), h.openFlags(), len(x.runs()))
			}
			h.clock.advance(30 * time.Minute)
			x.runReads()
			x.wantWaiting("before the next check")
			if len(rolloutExposureAsks(h)) != 1 || h.openFlags() != 0 || len(x.runs()) != reads {
				t.Fatalf("asks = %d with %d open, %d runs, want nothing before the next check", len(rolloutExposureAsks(h)), h.openFlags(), len(x.runs()))
			}
			h.eng = h.reload()
			if r := h.release("REL1"); !r.WakeAt.Equal(closedAt.Add(time.Hour)) {
				t.Fatalf("wake after replay = %s, want %s", r.WakeAt, closedAt.Add(time.Hour))
			}
			h.clock.advance(30 * time.Minute)
			second := x.wantNewExposureAsk(asks[0].ID, "an hour after the ask closed")
			if second.Owner != "grace" || len(rolloutExposureAsks(h)) != 2 || h.openFlags() != 1 || len(x.runs()) != reads {
				t.Fatalf("second ask = %+v, asks = %d, open = %d, runs = %d, want one new open ask to the release owner", second, len(rolloutExposureAsks(h)), h.openFlags(), len(x.runs()))
			}
			h.clock.advance(3 * time.Hour)
			x.wantWaiting("while the second ask is open")
			if len(rolloutExposureAsks(h)) != 2 || h.openFlags() != 1 {
				t.Fatalf("asks = %d with %d open, want no ask while one is open", len(rolloutExposureAsks(h)), h.openFlags())
			}
			h.eng = h.reload()
			x.wantWaiting("after replay with the second ask open")
			if len(rolloutExposureAsks(h)) != 2 || h.openFlags() != 1 || h.release("REL1").ExposureFlag != second.ID {
				t.Fatalf("asks = %d with %d open after replay, want the second ask still the only open one", len(rolloutExposureAsks(h)), h.openFlags())
			}
			x.closeAskWithoutAnswer(second.ID, "item parked")
			h.clock.advance(time.Hour)
			x.wantNewExposureAsk(second.ID, "an hour after the second ask closed")
			if len(rolloutExposureAsks(h)) != 3 || h.openFlags() != 1 {
				t.Fatalf("asks = %d with %d open, want a third ask only after the second closed", len(rolloutExposureAsks(h)), h.openFlags())
			}
		})
	}
}

func TestRolloutExposureAnswerFromAnotherContributorIsIgnoredAndTheAskStaysOpen(t *testing.T) {
	for _, answer := range []string{"advance", "roll back", "wait"} {
		t.Run(answer, func(t *testing.T) {
			x, ask := timeOutExposureRollout(t)
			h := x.h
			if ask.Answerer != flow.AnswererReleaseOwner {
				t.Fatalf("deadline ask answerer = %q, want %q", ask.Answerer, flow.AnswererReleaseOwner)
			}
			_, err := h.eng.ResolveFlag(ctx(), "sam", "", ask.ID, answer)
			wantCode(t, err, flow.CodeForbidden)
			h.ok(h.eng.Tick(ctx()))
			r := h.release("REL1")
			if r.Phase != flow.RolloutExposure || len(r.Results) != 0 || r.ExposureFlag != ask.ID || h.openFlags() != 1 || len(rolloutExposureAsks(h)) != 1 {
				t.Fatalf("release = %s ask %q results %+v, %d open, want it waiting on the same open ask", r.Phase, r.ExposureFlag, r.Results, h.openFlags())
			}
			h.eng = h.reload()
			x.wantWaiting("after replay")
			if h.release("REL1").ExposureFlag != ask.ID || h.openFlags() != 1 {
				t.Fatalf("ask %q with %d open after replay, want the same ask still open", h.release("REL1").ExposureFlag, h.openFlags())
			}
		})
	}
}

func TestRolloutExposureAdvanceOrRollbackCountsFromTheReleaseOwnerAWorkstreamOwnerOrAnOperator(t *testing.T) {
	for _, who := range []string{"grace", "owner", "operator"} {
		for _, answer := range []string{"advance", "roll back"} {
			t.Run(who+" "+answer, func(t *testing.T) {
				x, ask := timeOutExposureRollout(t)
				h := x.h
				h.ok(h.eng.ResolveFlag(ctx(), who, "", ask.ID, answer))
				h.ok(h.eng.Tick(ctx()))
				want := flow.RolloutObserving
				if answer != "advance" {
					want = flow.RolloutPaused
				}
				if r := h.release("REL1"); r.Phase != want {
					t.Fatalf("release = %s, want %s once %s answered %q", r.Phase, want, who, answer)
				}
			})
		}
	}
}

func TestRolloutExposureAnswerOtherThanAdvanceOrRollbackStartsANewDeadline(t *testing.T) {
	for _, answer := range []string{"wait", "keep waiting", "maybe later"} {
		t.Run(answer, func(t *testing.T) {
			x, ask := timeOutExposureRollout(t)
			h := x.h
			h.ok(h.eng.ResolveFlag(ctx(), "grace", "", ask.ID, answer))
			h.ok(h.eng.Tick(ctx()))
			answered := h.clock.Now()
			deadline := answered.Add(time.Hour)
			if r := h.release("REL1"); r.Phase != flow.RolloutExposure || r.WakeAt.IsZero() || r.WakeAt.After(deadline) {
				t.Fatalf("release = %s wake %s, want a next read or deadline no later than %s", r.Phase, r.WakeAt, deadline)
			}
			x.runReads()
			for h.clock.Now().Add(5 * time.Minute).Before(deadline) {
				h.clock.advance(5 * time.Minute)
				x.wantWaiting("before the new deadline")
				if r := h.release("REL1"); r.WakeAt.IsZero() || r.WakeAt.After(deadline) {
					t.Fatalf("wake = %s before the new deadline %s", r.WakeAt, deadline)
				}
				x.runReads()
				if len(rolloutExposureAsks(h)) != 1 {
					t.Fatalf("asks = %d before the new deadline, want no new ask", len(rolloutExposureAsks(h)))
				}
			}
			h.clock.advance(deadline.Sub(h.clock.Now()))
			x.wantNewExposureAsk(ask.ID, "at the new deadline")
		})
	}
}

func TestRolloutExposureTimedOutAskStartsANewDeadline(t *testing.T) {
	x, ask := timeOutExposureRollout(t)
	h := x.h
	timeout := ask.TimeoutAt
	if r := h.release("REL1"); r.WakeAt.IsZero() || r.WakeAt.After(timeout) {
		t.Fatalf("wake = %s with the ask open, want a next read or the ask's timeout %s", r.WakeAt, timeout)
	}
	for h.clock.Now().Before(timeout) {
		h.clock.advance(time.Hour)
		x.runReads()
		x.wantWaiting("while the ask is open")
		if r := h.release("REL1"); r.WakeAt.IsZero() {
			t.Fatalf("release = %s with no next read or deadline at %s", r.Phase, h.clock.Now())
		}
	}
	if len(rolloutExposureAsks(h)) != 1 {
		t.Fatalf("asks = %d, want the ask timed out and no new one yet", len(rolloutExposureAsks(h)))
	}
	timedOut := h.clock.Now()
	var closed flow.Flag
	for _, f := range rolloutExposureAsks(h) {
		closed = f
	}
	if !closed.Closed || closed.Outcome != "timed_out" || h.openFlags() != 0 {
		t.Fatalf("ask = %+v with %d open, want it timed out", closed, h.openFlags())
	}
	deadline := timedOut.Add(time.Hour)
	if r := h.release("REL1"); r.Phase != flow.RolloutExposure || r.WakeAt.IsZero() || r.WakeAt.After(deadline) {
		t.Fatalf("release = %s wake %s, want a next read or deadline no later than %s", r.Phase, r.WakeAt, deadline)
	}
	h.eng = h.reload()
	if r := h.release("REL1"); r.WakeAt.IsZero() || r.WakeAt.After(deadline) {
		t.Fatalf("wake after replay = %s, want no later than %s", r.WakeAt, deadline)
	}
	h.clock.advance(30 * time.Minute)
	x.wantWaiting("before the new deadline")
	if len(rolloutExposureAsks(h)) != 1 {
		t.Fatalf("asks = %d before the new deadline, want no new ask", len(rolloutExposureAsks(h)))
	}
	h.clock.advance(30 * time.Minute)
	second := x.wantNewExposureAsk(ask.ID, "at the new deadline")
	if len(rolloutExposureAsks(h)) != 2 || second.Owner != "grace" {
		t.Fatalf("asks = %d, second = %+v, want one new ask to the release owner", len(rolloutExposureAsks(h)), second)
	}
}

func TestRolloutExposureUnsummarisedReadKeepsRereadingAndAsksAgainAtTheNewDeadline(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.fake.states["new-checkout"] = "internal"
	x.fake.foreign["new-checkout"] = true
	x.runReads()
	x.wantWaiting("after an unsummarised read")
	ask := rolloutExposureAsks(h)[0]
	h.ok(h.eng.ResolveFlag(ctx(), "grace", "", ask.ID, "wait"))
	h.ok(h.eng.Tick(ctx()))
	deadline := h.clock.Now().Add(time.Hour)
	if r := h.release("REL1"); r.Phase != flow.RolloutExposure || !r.WakeAt.Equal(deadline) {
		t.Fatalf("release = %s wake %s, want the new deadline %s", r.Phase, r.WakeAt, deadline)
	}
	h.clock.advance(59 * time.Minute)
	x.wantWaiting("before the new deadline")
	if len(rolloutExposureAsks(h)) != 1 {
		t.Fatalf("asks = %d, want no new ask before the new deadline", len(rolloutExposureAsks(h)))
	}
	h.clock.advance(time.Minute)
	x.wantNewExposureAsk(ask.ID, "at the new deadline")
}

func TestRolloutExposureReadStoppedByADeclinedConfirmIsNotReadAgain(t *testing.T) {
	x := startExposureRolloutWith(t, flow.PartialFeatureFlagSettings{ExposureWait: new(true),
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}, Confirm: new(true)}})
	h := x.h
	var confirm flow.Flag
	for _, f := range h.engFlags() {
		if strings.Contains(f.Question, "Confirm feature_flag read") {
			confirm = f
		}
	}
	if confirm.ID == "" || confirm.Closed || confirm.Answerer != flow.AnswererItemOwner {
		t.Fatalf("flags = %+v, want the open confirm ask of the step's read answered by its item owner", h.engFlags())
	}
	for _, who := range []string{"owner", "sam"} {
		_, err := h.eng.ResolveFlag(ctx(), who, "", confirm.ID, "no")
		wantCode(t, err, flow.CodeForbidden)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", confirm.ID, "no"))
	x.runReads()
	x.wantWaiting("after the owner declined the read")
	run := x.runs()["FF1"]
	if run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Result.Summary, "declined by pat") {
		t.Fatalf("FF1 = %+v, want it stopped by the declined confirmation", run)
	}
	// A declined read goes straight to the deadline ask, without waiting for the deadline.
	ask := rolloutExposureAsks(h)
	if len(ask) != 1 || !strings.Contains(ask[0].Question, "declined by pat") {
		t.Fatalf("asks = %+v, want the one deadline ask naming the decline", ask)
	}
	confirms := func() int {
		n := 0
		for _, f := range h.engFlags() {
			if strings.Contains(f.Question, "Confirm feature_flag read") {
				n++
			}
		}
		return n
	}
	for range 6 {
		h.clock.advance(30 * time.Minute)
		x.wantWaiting("after the decline")
		x.runReads()
	}
	if len(x.runs()) != 1 || confirms() != 1 {
		t.Fatalf("runs = %d, confirm asks = %d, want the declined read neither queued again nor confirmed again", len(x.runs()), confirms())
	}
	if r := h.release("REL1"); r.Phase != flow.RolloutExposure {
		t.Fatalf("release = %s, want it waiting for the owner", r.Phase)
	}
	h.eng = h.reload()
	x.wantWaiting("after replay")
	if len(x.runs()) != 1 {
		t.Fatalf("runs = %d after replay", len(x.runs()))
	}
}

// startDependentExposureRollout starts REL1 with dependents_wait on and a second item, I2, that waits on I1.
func startDependentExposureRollout(t *testing.T) *exposureRollout {
	t.Helper()
	settings := flow.PartialFeatureFlagSettings{ExposureWait: new(true),
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}, DependentsWait: new(true)}}
	return startExposureRolloutWith(t, settings, func(h *harness) {
		h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
			{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)},
			{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-1"}},
		}))
	})
}

func (x *exposureRollout) dependentWaits(context string, want bool) {
	x.t.Helper()
	var deps []flow.ItemDependency
	x.h.eng.View(func(s *flow.State) { deps = s.ItemDependenciesOf("I2") })
	if len(deps) != 1 || deps[0].Waiting != want || want && !strings.Contains(deps[0].Reason, "waiting for feature_flag") {
		x.t.Fatalf("%s: dependencies of I2 = %+v, want waiting = %v", context, deps, want)
	}
}

func TestRolloutExposureHoldsDependentsThroughTheBackoffAfterAFailedRead(t *testing.T) {
	x := startDependentExposureRollout(t)
	h := x.h
	x.dependentWaits("before the read runs", true)
	x.fake.err = errors.New("acme-flags unreachable")
	if x.runReads() != 1 {
		t.Fatal("the step's read did not run")
	}
	if run := x.runs()["FF1"]; run.Result == nil || run.Result.Succeeded() || run.FailureFlag != "" {
		t.Fatalf("FF1 = %+v, want a failed read with no ask of its own", run)
	}
	x.wantWaiting("right after the failed read")
	x.dependentWaits("right after the failed read", true)
	h.clock.advance(4 * time.Minute)
	x.wantWaiting("inside the backoff gap")
	x.dependentWaits("inside the backoff gap", true)
	h.eng = h.reload()
	x.dependentWaits("inside the backoff gap after replay", true)
	h.clock.advance(time.Minute)
	x.wantWaiting("with the retry queued")
	x.fake.err = nil
	x.fake.states["new-checkout"] = "off"
	x.runReads()
	x.wantWaiting("after a read of another exposure")
	x.dependentWaits("after a read of another exposure", true)
	h.clock.advance(10 * time.Minute)
	x.wantWaiting("inside the second backoff gap")
	x.dependentWaits("inside the second backoff gap", true)
	x.fake.states["new-checkout"] = "internal"
	x.runReads()
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving {
		t.Fatalf("release = %s, want observing once the read reports the audience", r.Phase)
	}
	x.dependentWaits("once exposure is reached", false)
}

func TestRolloutExposureDependentsAreReleasedWhenTheOwnerAdvances(t *testing.T) {
	x := startDependentExposureRollout(t)
	h := x.h
	x.fake.err = errors.New("acme-flags unreachable")
	deadline := h.clock.Now().Add(time.Hour)
	for h.clock.Now().Before(deadline) {
		x.runReads()
		x.wantWaiting("before the deadline")
		x.dependentWaits("before the deadline", true)
		h.clock.advance(5 * time.Minute)
	}
	x.wantWaiting("at the deadline")
	asks := rolloutExposureAsks(h)
	if len(asks) != 1 {
		t.Fatalf("asks = %+v, want the one deadline ask", asks)
	}
	x.dependentWaits("while the deadline ask is open", true)
	h.ok(h.eng.ResolveFlag(ctx(), "grace", "", asks[0].ID, "advance"))
	h.ok(h.eng.Tick(ctx()))
	if r := h.release("REL1"); r.Phase != flow.RolloutObserving {
		t.Fatalf("release = %s, want observing after the owner advanced", r.Phase)
	}
	x.dependentWaits("after the owner advanced", false)
}

func TestRolloutExposureAsksAgainWhenTheReadCannotBeQueuedAnyMore(t *testing.T) {
	x, ask := timeOutExposureRollout(t)
	h := x.h
	h.ok(h.eng.ResolveFlag(ctx(), "grace", "", ask.ID, "wait"))
	h.ok(h.eng.Tick(ctx()))
	// Run the read the step had queued so its latest read is reported with a re-read due after a backoff.
	for range 3 {
		h.clock.advance(5 * time.Minute)
		x.wantWaiting("while reads continue")
		x.runReads()
	}
	last := h.clock.Now()
	if r := h.release("REL1"); !r.WakeAt.After(last) {
		t.Fatalf("wake = %s, want a re-read due after %s", r.WakeAt, last)
	}
	h.ok(h.eng.RemovePublisher(ctx(), "owner", "", "default", "flags"))
	r := h.release("REL1")
	if !r.WakeAt.After(last) {
		t.Fatalf("wake = %s after the provider was removed, want a future next check after %s", r.WakeAt, last)
	}
	wake := r.WakeAt
	if view, _ := h.boardRelease("REL1"); !strings.Contains(view.Status.Line, "next check "+wake.UTC().Format("2006-01-02 15:04 UTC")) {
		t.Fatalf("board status = %+v, want the next check %s shown", view.Status, wake)
	}
	before := len(x.runs())
	h.clock.advance(wake.Sub(last) - time.Minute)
	x.wantWaiting("before the next check")
	if len(rolloutExposureAsks(h)) != 1 || h.openFlags() != 0 || len(x.runs()) != before {
		t.Fatalf("asks = %d with %d open and %d runs, want no ask yet and no read queued without a provider", len(rolloutExposureAsks(h)), h.openFlags(), len(x.runs()))
	}
	h.eng = h.reload()
	if got := h.release("REL1").WakeAt; !got.Equal(wake) {
		t.Fatalf("replayed wake = %s, want %s", got, wake)
	}
	h.clock.advance(time.Minute)
	second := x.wantNewExposureAsk(ask.ID, "at the next check")
	if second.Owner != "grace" || len(rolloutExposureAsks(h)) != 2 || h.openFlags() != 1 || !strings.Contains(second.Question, "no feature_flag provider is bound") && !strings.Contains(second.Question, "read FF") {
		t.Fatalf("second ask = %+v, asks = %d, open = %d, want one new open ask to the release owner", second, len(rolloutExposureAsks(h)), h.openFlags())
	}
	h.clock.advance(3 * time.Hour)
	x.wantWaiting("while the new ask is open")
	if len(rolloutExposureAsks(h)) != 2 || h.openFlags() != 1 {
		t.Fatalf("asks = %d with %d open, want one ask open at a time", len(rolloutExposureAsks(h)), h.openFlags())
	}
}

func TestRolloutExposureReadOfAProjectThePlanNamedIsNotReadAgainstTheBoundProject(t *testing.T) {
	for name, late := range map[string]bool{"retry": false, "late first read": true} {
		t.Run(name, func(t *testing.T) {
			x := &exposureRollout{featureFlagProvider: newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true),
				At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}, ExposureWait: new(true)}), fake: newFakeFeatureFlags(flow.FeatureFlagActions...)}
			h := x.h
			h.backlog(1)
			h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
			h.ok(h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", nil,
				&flow.FeatureFlagDeclaration{Key: "new-checkout", Project: "other"}))
			h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
			h.mergeItem("I1", 50)
			if late {
				h.ok(h.eng.RemovePublisher(ctx(), "owner", "", "default", "flags"))
			}
			h.sharedRelease(checkoutRollout, "I1")
			h.ok(h.eng.Tick(ctx()))
			if late {
				spec := flagProviderPublisher("flags")
				spec.Params = map[string]string{"project": "web"}
				h.ok(h.eng.AddPublisher(ctx(), "owner", "", "default", spec))
			}
			x.fake.states["new-checkout"] = "internal"
			for attempt := 1; attempt <= 2; attempt++ {
				x.wantWaiting(fmt.Sprintf("before read %d", attempt))
				id := fmt.Sprintf("FF%d", attempt)
				read, ok := x.runs()[id]
				if !ok || !read.DeclaredProject || read.Request.Project != "other" || read.Request.Key != "new-checkout" {
					t.Fatalf("read %d = %+v, want the step's read of the project the plan named", attempt, read)
				}
				if x.runReads() != 1 {
					t.Fatalf("read %d was not reported", attempt)
				}
				if run := x.runs()[id]; run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Refused, `project "other" is not the project "web" bound`) {
					t.Fatalf("read %d = %+v (result %+v), want it refused", attempt, run, run.Result)
				}
				h.clock.advance(5 * time.Minute)
			}
			x.wantWaiting("after both reads were refused")
			if len(x.fake.calls) != 0 {
				t.Fatalf("the provider was called against the bound project: %+v", x.fake.calls)
			}
			if record := h.item("I1").FeatureFlag; record == nil || record.Project != "other" || record.State != "" || record.Action != "" {
				t.Fatalf("a refused read changed the plan's record: %+v", record)
			}
		})
	}
}

func TestRolloutExposureAnswerRetriedOrRepeatedAfterTheReleaseMovesOnIsReplayedOrAlreadyClosedWithSignIn(t *testing.T) {
	for _, answer := range []string{"advance", "roll back"} {
		t.Run(answer, func(t *testing.T) {
			x, ask := timeOutExposureRollout(t)
			h := x.h
			h.cfg.SignIn = true
			h.eng = h.reload()
			first, err := h.eng.ResolveFlag(ctx(), "grace", "answer-1", ask.ID, answer)
			h.ok(first, err)
			h.ok(h.eng.Tick(ctx()))
			if r := h.release("REL1"); r.ExposureFlag == ask.ID {
				t.Fatalf("release still waits on ask %s after %q, want the tick to move it on", ask.ID, answer)
			}
			retried, err := h.eng.ResolveFlag(ctx(), "grace", "answer-1", ask.ID, answer)
			h.ok(retried, err)
			if len(retried.Events) != len(first.Events) {
				t.Fatalf("retry events = %d, want the %d recorded for the original answer", len(retried.Events), len(first.Events))
			}
			for i := range first.Events {
				if retried.Events[i].ID != first.Events[i].ID {
					t.Fatalf("retry event %d = %s, want %s", i, retried.Events[i].ID, first.Events[i].ID)
				}
			}
			_, err = h.eng.ResolveFlag(ctx(), "grace", "answer-2", ask.ID, answer)
			wantCode(t, err, flow.CodeConflict)
			_, err = h.eng.ResolveFlag(ctx(), "sam", "answer-3", ask.ID, answer)
			wantCode(t, err, flow.CodeForbidden)
		})
	}
}

func exposureReachedEvents(h *harness) int {
	reached := 0
	for _, event := range h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvRolloutExposureReached {
			reached++
		}
	}
	return reached
}

func TestRolloutExposureMatchesTheStepsAudienceAmongTheAudiencesTheReadServes(t *testing.T) {
	const state = "internal at 100%, beta at 25%, everyone else off"
	for name, served := range map[string][]string{"first": {" Internal ", "beta"}, "among several": {"beta", "INTERNAL", "staff"}} {
		t.Run(name, func(t *testing.T) {
			x := startExposureRollout(t, true)
			h := x.h
			x.fake.states["new-checkout"], x.fake.audiences["new-checkout"] = state, served
			if x.runReads() != 1 {
				t.Fatal("the step's read did not run")
			}
			h.ok(h.eng.Tick(ctx()))
			if r := h.release("REL1"); r.Phase != flow.RolloutObserving || exposureReachedEvents(h) != 1 {
				t.Fatalf("release = %s with %d exposure reached, want observing once the read serves internal", r.Phase, exposureReachedEvents(h))
			}
			if run := x.runs()["FF1"]; run.Result == nil || run.Result.State != state {
				t.Fatalf("FF1 = %+v, want the provider's state kept verbatim", run.Result)
			}
		})
	}
	for name, read := range map[string]struct {
		state  string
		served []string
	}{
		"another audience":                {"beta at 25%, internal requested", []string{"beta"}},
		"state alone names the audience":  {"internal", []string{"beta", "staff"}},
		"another audience at 100 percent": {"everyone", []string{"everyone"}},
	} {
		t.Run(name, func(t *testing.T) {
			x := startExposureRollout(t, true)
			h := x.h
			x.fake.states["new-checkout"], x.fake.audiences["new-checkout"] = read.state, read.served
			if x.runReads() != 1 {
				t.Fatal("the step's read did not run")
			}
			for range 2 {
				h.clock.advance(10 * time.Minute)
				x.wantWaiting(name)
				x.runReads()
			}
			if r := h.release("REL1"); r.HoldsRelease || h.usage().Release != 0 || exposureReachedEvents(h) != 0 {
				t.Fatalf("release holds=%t usage=%d reached=%d, want it waiting without a Release slot", r.HoldsRelease, h.usage().Release, exposureReachedEvents(h))
			}
			h.eng = h.reload()
			x.wantWaiting(name + " after replay")
		})
	}
}

func TestRolloutExposureUnsummarisedReadNeverMatchesTheAudiencesItReported(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.fake.states["new-checkout"], x.fake.audiences["new-checkout"] = "internal", []string{"internal"}
	x.fake.foreign["new-checkout"] = true
	if x.runReads() != 1 {
		t.Fatal("the step's read did not run")
	}
	if run := x.runs()["FF1"]; run.Result == nil || run.Result.State != flow.FeatureFlagUnsummarised || len(run.Result.Audiences) != 0 {
		t.Fatalf("FF1 = %+v, want it unsummarised with no audiences", run.Result)
	}
	x.wantWaiting("after the unsummarised read")
	if asks := rolloutExposureAsks(h); len(asks) != 1 || !strings.Contains(asks[0].Question, "reported exposure "+flow.FeatureFlagUnsummarised) {
		t.Fatalf("asks = %+v, want the step's ask naming the unsummarised read", asks)
	}
}

func TestRolloutExposureReadReportingOnlyTheAudienceAsItsStateStillMatches(t *testing.T) {
	for audience, states := range map[string][]string{
		"internal": {"internal", " Internal ", "INTERNAL"},
		"everyone": {"everyone", " Everyone", "100%", " 100% "},
		"100%":     {"everyone", "100%", "EVERYONE "},
	} {
		for _, state := range states {
			t.Run(audience+"/"+state, func(t *testing.T) {
				rollout := *checkoutRollout
				rollout.Steps = []flow.RolloutStep{{Audience: audience, HealthCheck: "checkout error rate", Observe: "1h"}, {Audience: "everyone", HealthCheck: "checkout error rate", Observe: "1h"}}
				x := startExposureRolloutOf(t, &rollout)
				h := x.h
				x.fake.states["new-checkout"] = state
				if x.runReads() != 1 {
					t.Fatal("the step's read did not run")
				}
				h.ok(h.eng.Tick(ctx()))
				if r := h.release("REL1"); r.Phase != flow.RolloutObserving || exposureReachedEvents(h) != 1 {
					t.Fatalf("release = %s, want observing once the read reports %q for %q", r.Phase, state, audience)
				}
			})
		}
	}
	x := startExposureRollout(t, true)
	x.fake.states["new-checkout"] = "internal and beta"
	x.runReads()
	x.wantWaiting("a state naming more than the audience")
}

func startExposureRolloutOf(t *testing.T, rollout *flow.ReleaseRollout) *exposureRollout {
	t.Helper()
	x := &exposureRollout{featureFlagProvider: newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true),
		At: new(flow.FeatureFlagAtRolloutStep), Environments: &[]string{"production"}}, ExposureWait: new(true)}), fake: newFakeFeatureFlags(flow.FeatureFlagActions...)}
	h := x.h
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", nil,
		&flow.FeatureFlagDeclaration{Key: "new-checkout"}))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	h.mergeItem("I1", 50)
	h.sharedRelease(rollout, "I1")
	h.ok(h.eng.Tick(ctx()))
	return x
}

func TestRolloutExposureDisplaysShowTheProvidersStateNotItsAudiences(t *testing.T) {
	const state = "internal off pending review, beta at 25%"
	x := startExposureRolloutOf(t, checkoutRollout)
	h := x.h
	x.fake.states["new-checkout"], x.fake.audiences["new-checkout"] = state, []string{"beta"}
	deadline := h.clock.Now().Add(time.Hour)
	for h.clock.Now().Before(deadline) {
		x.runReads()
		h.clock.advance(5 * time.Minute)
		x.wantWaiting("before the deadline")
	}
	asks := rolloutExposureAsks(h)
	if len(asks) != 1 {
		t.Fatalf("asks = %+v, want one deadline ask", asks)
	}
	runs := x.runs()
	latest := fmt.Sprintf("FF%d", len(runs))
	if want := "production: read " + latest + " reported exposure " + state; !strings.Contains(asks[0].Question, want) || strings.Contains(asks[0].Question, "exposure beta") {
		t.Fatalf("ask = %q, want it to say %q", asks[0].Question, want)
	}
	if record := h.item("I1").FeatureFlag; record == nil || record.State != state || record.Action != latest {
		t.Fatalf("record = %+v, want the latest read's state %q shown by status", record, state)
	}
	view, _ := h.boardRelease("REL1")
	if !strings.Contains(view.Status.Line, "waiting for the feature_flag read to report exposure internal") || strings.Contains(view.Status.Line, "beta") {
		t.Fatalf("board status = %+v, want the step's audience and nothing from the read's audiences", view.Status)
	}
}
