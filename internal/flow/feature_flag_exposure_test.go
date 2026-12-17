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
	if r := x.h.release("REL1"); r.Phase != flow.RolloutExposure || !r.WakeAt.IsZero() {
		x.t.Fatalf("%s: release = %s wake %s, want waiting for exposure", context, r.Phase, r.WakeAt)
	}
}

func TestRolloutStepWaitsForTheReadToReportItsExposureBeforeObserving(t *testing.T) {
	x := startExposureRollout(t, true)
	h := x.h
	x.wantWaiting("before any read")
	if view, _ := h.boardRelease("REL1"); !strings.Contains(view.Status.Line, "waiting for the feature_flag read to report exposure internal") {
		t.Fatalf("board status = %+v", view.Status)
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

func TestRolloutExposureWaitFailsClosedWhenNoReadIsQueued(t *testing.T) {
	x := startExposureRollout(t, true, func(h *harness) { h.ok(h.eng.RemovePublisher(ctx(), "owner", "", "default", "flags")) })
	if runs := x.runs(); len(runs) != 0 {
		t.Fatalf("runs = %+v, want none queued without a provider", runs)
	}
	for range 2 {
		x.h.clock.advance(2 * time.Hour)
		x.wantWaiting("with no read queued")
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
