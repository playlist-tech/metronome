package flow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func submittedNoPRHarness(t *testing.T, threshold string) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow"}}))
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}, Threshold: new(threshold),
	}}))
	return h
}

func (h *harness) submittedNoPRFindings() []flow.FlowFinding {
	var findings []flow.FlowFinding
	h.eng.View(func(s *flow.State) { findings = s.SubmittedNoPRFindings("default", h.clock.Now()) })
	return findings
}

// heldRound records one held check's findings and holds every notice as delivered, as a round whose notifier works does.
func (h *harness) heldRound(check string, findings []flow.FlowFinding) flow.Result {
	h.t.Helper()
	result := h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", check, findings, nil))
	var delivered []flow.FlowFinding
	for _, notice := range notices(h.t, result) {
		for _, f := range findings {
			if notice.Key == check+"."+f.Key {
				delivered = append(delivered, f)
			}
		}
	}
	held := h.ok(h.eng.HoldDeliveredFlowFindings(ctx(), "default", check, delivered))
	result.Events = append(result.Events, held.Events...)
	return result
}

func (h *harness) submittedNoPRRound() flow.Result {
	h.t.Helper()
	return h.heldRound(flow.FlowCheckSubmittedNoPR, h.submittedNoPRFindings())
}

func TestSubmittedNoPRThresholdIsOffByDefaultInheritsAndValidates(t *testing.T) {
	h := newHarness(t, nil)
	view := workstreamView(h.eng, "default")
	if view.FlowHealth.SubmittedNoPR != (flow.SubmittedNoPRCheck{}) || view.Sources["flow_health.submitted_no_pr.threshold"] != flow.SettingSourceBuiltIn {
		t.Fatalf("built in = %+v %v", view.FlowHealth.SubmittedNoPR, view.Sources)
	}
	if _, on := view.FlowHealth.SubmittedNoPR.After(); on {
		t.Fatal("an unset threshold is on")
	}
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}}}))
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I1.1").RunID, "metronome/I1.1"))
	h.clock.advance(720 * time.Hour)
	if got := h.submittedNoPRFindings(); len(got) != 0 {
		t.Fatalf("the check fired with no threshold: %+v", got)
	}

	h = newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.FlowHealth.SubmittedNoPR.Threshold = new("4h0m0s")
	})
	view = workstreamView(h.eng, "default")
	if view.FlowHealth.SubmittedNoPR.Threshold != "4h0m0s" || view.FlowHealth.SubmittedNoPR.Enabled ||
		view.Sources["flow_health.submitted_no_pr.threshold"] != flow.SettingSourceDefaults || view.Sources["flow_health.submitted_no_pr.enabled"] != flow.SettingSourceBuiltIn {
		t.Fatalf("defaults = %+v %v", view.FlowHealth.SubmittedNoPR, view.Sources)
	}

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{Threshold: new(" 90M ")}}))
	view = workstreamView(h.reload(), "default")
	if after, on := view.FlowHealth.SubmittedNoPR.After(); !on || after != 90*time.Minute || view.FlowHealth.SubmittedNoPR.Threshold != "1h30m0s" ||
		view.Sources["flow_health.submitted_no_pr.threshold"] != flow.SettingSourceWorkstream {
		t.Fatalf("own = %+v %v", view.FlowHealth.SubmittedNoPR, view.Sources)
	}
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{Threshold: new("OFF")}}))
	if view = workstreamView(h.reload(), "default"); view.FlowHealth.SubmittedNoPR.Threshold != "off" {
		t.Fatalf("off = %+v", view.FlowHealth.SubmittedNoPR)
	}
	if _, on := view.FlowHealth.SubmittedNoPR.After(); on {
		t.Fatal("off is on")
	}

	for _, bad := range []string{"30s", "721h", "90s", "soon", ""} {
		_, err := h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{Threshold: new(bad)}})
		wantCode(t, err, flow.CodeInvalid)
	}
	_, err := (flow.WorkstreamDefaults{FlowHealth: flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{Threshold: new("1s")}}}).Canonical()
	wantCode(t, err, flow.CodeInvalid)

	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"flow_health.submitted_no_pr.threshold"}))
	if view = workstreamView(h.reload(), "default"); view.FlowHealth.SubmittedNoPR.Threshold != "4h0m0s" || view.Sources["flow_health.submitted_no_pr.threshold"] != flow.SettingSourceDefaults {
		t.Fatalf("inherited = %+v %v", view.FlowHealth.SubmittedNoPR, view.Sources)
	}
}

func TestSubmittedNoPRFiresFromTheSubmitAndClearsOnceAPRIsRecorded(t *testing.T) {
	h := submittedNoPRHarness(t, "4h")
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.claim("runner")
	submitted := h.clock.Now()
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I1.1").RunID, "metronome/I1.1"))

	h.clock.advance(4 * time.Hour)
	if got := h.submittedNoPRFindings(); len(got) != 0 {
		t.Fatalf("fired at the threshold: %+v", got)
	}
	wantEventTypes(t, h.submittedNoPRRound())

	h.clock.advance(2 * time.Hour)
	findings := h.submittedNoPRFindings()
	if len(findings) != 1 || findings[0].Check != flow.FlowCheckSubmittedNoPR || findings[0].Key != "I1.1" || findings[0].ItemID != "I1" || findings[0].Tier != 1 ||
		!findings[0].Since.Equal(submitted) || findings[0].Summary != "ACME-1 slice 1 submitted 6h ago with no PR, threshold 4h" {
		t.Fatalf("findings = %+v", findings)
	}
	result := h.submittedNoPRRound()
	wantEventTypes(t, result, flow.EvWatchNotified, flow.EvFlowFindingsHeld)
	got := notices(t, result)
	if got[0].Source != flow.FlowHealthSource || got[0].Component != "default" || got[0].Key != "submitted_no_pr.I1.1" || got[0].Title != findings[0].Summary || len(got[0].Targets) != 1 {
		t.Fatalf("notice = %+v", got)
	}
	if n := workstreamView(h.eng, "default").Usage.Ready; n != 0 {
		t.Fatalf("a notify-only finding took Ready: %d", n)
	}

	h.clock.advance(time.Hour)
	wantEventTypes(t, h.submittedNoPRRound())
	h.eng = h.reload()
	if again := h.submittedNoPRFindings(); len(again) != 1 || !again[0].Since.Equal(submitted) {
		t.Fatalf("replayed findings = %+v", again)
	}
	h.clock.advance(flow.DefaultWatchWindow)
	wantEventTypes(t, h.submittedNoPRRound())

	h.newHead("I1.1", "sha-1")
	if sl := h.slice("I1.1"); sl.Status != flow.SlicePROpen || sl.PR == nil {
		t.Fatalf("slice = %s %+v", sl.Status, sl.PR)
	}
	if got := h.submittedNoPRFindings(); len(got) != 0 {
		t.Fatalf("findings once the PR is recorded = %+v", got)
	}
	wantEventTypes(t, h.submittedNoPRRound(), flow.EvFlowFindingsHeld)
	wantEventTypes(t, h.submittedNoPRRound())
	var holds bool
	h.eng.View(func(s *flow.State) { holds = s.HoldsFlowFindings("default", flow.FlowCheckSubmittedNoPR) })
	if holds {
		t.Fatal("the cleared finding is still held")
	}
}

func TestSubmittedNoPRSkipsASliceResubmittedOnItsRecordedPR(t *testing.T) {
	h := submittedNoPRHarness(t, "1h")
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.claim("runner")
	h.toReview("I1.1")
	h.ok(h.eng.PRChangesRequested(ctx(), "github", "", "I1.1", "rev"))
	h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I1.1").RunID, "metronome/I1.1"))
	if sl := h.slice("I1.1"); sl.Status != flow.SliceSubmitted || sl.PR == nil {
		t.Fatalf("slice = %s %+v", sl.Status, sl.PR)
	}
	h.clock.advance(3 * time.Hour)
	if got := h.submittedNoPRFindings(); len(got) != 0 {
		t.Fatalf("a slice with a recorded PR fired: %+v", got)
	}
}

func TestSubmittedNoPRAndStageAgeAreSeparateFindingsOnTheSameSlice(t *testing.T) {
	h := submittedNoPRHarness(t, "2h")
	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true)}, Thresholds: flow.PartialStageAgeThresholds{Test: new("1h"), Review: new("1h")},
	}}))
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I1.1").RunID, "metronome/I1.1"))
	h.clock.advance(3 * time.Hour)

	noPR, stageAge := h.submittedNoPRFindings(), h.stageAgeFindings()
	if len(noPR) != 1 || len(stageAge) != 1 || noPR[0].Key != "I1.1" || stageAge[0].Key != "I1.1" || noPR[0].Summary == stageAge[0].Summary {
		t.Fatalf("submitted_no_pr = %+v, stage_age = %+v", noPR, stageAge)
	}
	first := h.heldRound(flow.FlowCheckStageAge, stageAge)
	second := h.submittedNoPRRound()
	keys := []string{}
	for _, n := range slices.Concat(notices(t, first), notices(t, second)) {
		keys = append(keys, n.Key)
	}
	if !slices.Equal(keys, []string{"stage_age.I1.1", "submitted_no_pr.I1.1"}) {
		t.Fatalf("notice keys = %v", keys)
	}

	h.newHead("I1.1", "sha-1")
	if got := h.submittedNoPRFindings(); len(got) != 0 {
		t.Fatalf("submitted_no_pr after the PR = %+v", got)
	}
	if got := h.stageAgeFindings(); len(got) != 1 || got[0].Key != "I1.1" {
		t.Fatalf("recording the PR cleared stage_age: %+v", got)
	}
	wantEventTypes(t, h.submittedNoPRRound(), flow.EvFlowFindingsHeld)
	wantEventTypes(t, h.heldRound(flow.FlowCheckStageAge, h.stageAgeFindings()))
	var stageAgeHeld bool
	h.eng.View(func(s *flow.State) { stageAgeHeld = s.HoldsFlowFindings("default", flow.FlowCheckStageAge) })
	if !stageAgeHeld {
		t.Fatal("clearing submitted_no_pr cleared the stage_age hold")
	}
}

func TestSubmittedNoPRCheckOffReportsNothingAndClearsWhatItHeld(t *testing.T) {
	h := submittedNoPRHarness(t, "1h")
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I1.1").RunID, "metronome/I1.1"))
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.submittedNoPRRound(), flow.EvWatchNotified, flow.EvFlowFindingsHeld)

	h.ok(h.eng.SetWorkstreamFlowHealth(ctx(), "operator", "", "default", flow.PartialFlowHealth{SubmittedNoPR: flow.PartialSubmittedNoPRCheck{PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(false)}}}))
	_, err := h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckSubmittedNoPR, h.submittedNoPRFindings(), nil)
	wantCode(t, err, flow.CodeInvalid)
	wantEventTypes(t, h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckSubmittedNoPR, nil, nil)), flow.EvFlowFindingsHeld)
	wantEventTypes(t, h.ok(h.eng.RecordHeldFlowFindings(ctx(), "default", flow.FlowCheckSubmittedNoPR, nil, nil)))
}
