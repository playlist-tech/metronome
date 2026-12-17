package flow_test

import (
	"encoding/json"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

var releaseVerified = flow.ReleaseReport{Outcome: "released", Summary: "Deployment verified", Evidence: "https://example.com/deployments/1"}

func (h *harness) finishView(id string) flow.Item {
	h.t.Helper()
	var view flow.Item
	h.eng.View(func(s *flow.State) { view = s.ItemView(id) })
	if view.Finish == nil {
		h.t.Fatalf("%s has not finished: %s", id, view.Status)
	}
	return view
}

func (h *harness) wantFinish(id, how, basis string) {
	h.t.Helper()
	for _, eng := range []*flow.Engine{h.eng, h.reload()} {
		var view flow.Item
		var gotHow, gotBasis string
		eng.View(func(s *flow.State) {
			view = s.ItemView(id)
			if view.Finish != nil {
				gotHow, gotBasis = s.FinishHow(&view), s.FinishBasis(&view)
			}
		})
		if view.Finish == nil {
			h.t.Fatalf("%s has not finished: %s", id, view.Status)
		}
		if got := gotHow; got != how {
			h.t.Fatalf("%s how = %q, want %q", id, got, how)
		}
		if got := gotBasis; got != basis || view.FinishBasis != basis {
			h.t.Fatalf("%s basis = %q (view %q), want %q", id, got, view.FinishBasis, basis)
		}
	}
}

func (h *harness) deployVerdict(verdict flow.AdapterVerdict) {
	h.t.Helper()
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, err := h.eng.RunGrant(claim.RunToken)
	if err != nil {
		h.t.Fatal(err)
	}
	result := flow.DeployResult{Verdict: verdict, Summary: "Build 41", Build: "41", Link: "https://example.com/pipelines/41", Evidence: []string{"https://example.com/pipelines/41/health"}}
	h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, result, false))
}

func TestFinishBasisMergedOnlyIsNeverDeployed(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItemAt("I1", 1, 1)
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	if view := h.finishView("I1"); view.Deploy != nil || view.Status != flow.ItemDone {
		t.Fatalf("merge-only finish: %+v", view)
	}
	h.wantFinish("I1", flow.FinishMerged, flow.BasisMergedOnly)
}

func TestFinishBasisDeployWatcherVerifies(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	h.deployVerdict(flow.VerdictDone)
	h.wantFinish("I1", flow.FinishDeployed, flow.BasisVerifiedByRunner)
}

func TestFinishBasisDeployRecordedByHandIsConfirmedByPerson(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "https://example.com/deploys/9", "ran the script"))
	h.wantFinish("I1", flow.FinishDeployed, flow.BasisConfirmedByPerson)
}

func TestFinishBasisDeployDoneAfterAFailedWatcherIsConfirmedByPerson(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	h.deployVerdict(flow.VerdictFailed)
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", ""))
	h.wantFinish("I1", flow.FinishDeployed, flow.BasisConfirmedByPerson)
}

func TestFinishBasisReleaseReportedAndSignedOffIsVerifiedByRunner(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	run := h.claimRelease("runner", "")
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseVerified))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", h.item("I1").ReleaseSignoff, flow.SignoffAnswer))
	view := h.finishView("I1")
	if view.Finish.Release != run.RunID || view.Finish.SignedOffBy != "pat" {
		t.Fatalf("finish: %+v", view.Finish)
	}
	h.wantFinish("I1", flow.FinishReleased, flow.BasisVerifiedByRunner)
}

func TestFinishBasisFailedReleaseFinishedByHandIsConfirmedByPerson(t *testing.T) {
	h := newHarness(t, nil)
	flag, _ := h.failedRelease("https://example.com/deployments/1")
	h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", flag, flow.ReleaseChoiceReleaseDone, "checked by hand"))
	h.wantFinish("I1", flow.FinishReleased, flow.BasisConfirmedByPerson)
}

func TestFinishBasisReleasedByHandIsConfirmedByPerson(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	h.ok(h.eng.ReleaseDone(ctx(), "operator", "", "I1"))
	h.wantFinish("I1", flow.FinishReleased, flow.BasisConfirmedByPerson)
}

func TestFinishBasisDroppedHasNone(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	h.ok(h.eng.DropPlan(ctx(), "pat", "", "I1"))
	h.wantFinish("I1", flow.FinishDropped, "")
}

func TestFinishBasisPreFixForwardLogReplaysByOutcome(t *testing.T) {
	h := newHarness(t, nil)
	h.loadPreFixForwardLog()
	before, _ := json.Marshal(h.item("I1"))
	h.eng = h.reload()
	if after, _ := json.Marshal(h.item("I1")); string(before) != string(after) {
		t.Fatalf("replay changed the item:\n%s\n%s", before, after)
	}
	h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", "F2", flow.ReleaseChoiceReleaseDone, "checked by hand"))
	h.wantFinish("I1", flow.FinishReleased, flow.BasisConfirmedByPerson)
}

func TestFinishBasisReleasedReportWithoutEvidenceStillVerifies(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	run := h.claimRelease("runner", "")
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseVerified))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", h.item("I1").ReleaseSignoff, flow.SignoffAnswer))
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	stripped := 0
	for i, event := range events {
		if event.Type != flow.EvReleaseReported {
			continue
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		delete(data, "evidence")
		events[i].Data, _ = json.Marshal(data)
		stripped++
	}
	if stripped != 1 {
		t.Fatalf("stripped %d release reports", stripped)
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	if view := h.finishView("I1"); view.LastRelease == nil || view.LastRelease.Evidence != "" {
		t.Fatalf("not a pre-change log: %+v", view.LastRelease)
	}
	h.wantFinish("I1", flow.FinishReleased, flow.BasisVerifiedByRunner)
}

func TestFinishBasisRules(t *testing.T) {
	released := &flow.ReleaseOutcome{ReleaseReport: releaseVerified}
	failed := &flow.ReleaseOutcome{ReleaseReport: releaseFailed}
	for _, test := range []struct {
		name  string
		item  flow.Item
		how   string
		basis string
	}{
		{"merge only", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishDeployed}}, flow.FinishMerged, flow.BasisMergedOnly},
		{"watcher done", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishDeployed}, Deploy: &flow.DeployRecord{Verdict: flow.VerdictDone}}, flow.FinishDeployed, flow.BasisVerifiedByRunner},
		{"deploy by hand", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishDeployed}, Deploy: &flow.DeployRecord{Verdict: flow.VerdictDone, Manual: true}}, flow.FinishDeployed, flow.BasisConfirmedByPerson},
		{"release run released", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishReleased, Release: "R1"}, LastReleaseRun: "R1", LastRelease: released}, flow.FinishReleased, flow.BasisVerifiedByRunner},
		{"release run failed", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishReleased, Release: "R1", SignedOffBy: "pat"}, LastReleaseRun: "R1", LastRelease: failed}, flow.FinishReleased, flow.BasisConfirmedByPerson},
		{"released report from another run", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishReleased, Release: "R1"}, LastReleaseRun: "R2", LastRelease: released}, flow.FinishReleased, flow.BasisConfirmedByPerson},
		{"released by hand after a released report", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishReleased, SignedOffBy: "pat"}, LastReleaseRun: "R1", LastRelease: released}, flow.FinishReleased, flow.BasisConfirmedByPerson},
		{"release after a watcher deploy", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishReleased, SignedOffBy: "pat"}, Deploy: &flow.DeployRecord{Verdict: flow.VerdictDone}}, flow.FinishReleased, flow.BasisVerifiedByRunner},
		{"dropped", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishDropped}, Deploy: &flow.DeployRecord{Verdict: flow.VerdictDone}}, flow.FinishDropped, ""},
	} {
		if how, basis := flow.FinishHow(&test.item, nil), flow.FinishBasis(&test.item, nil); how != test.how || basis != test.basis {
			t.Errorf("%s: how %q basis %q, want %q %q", test.name, how, basis, test.how, test.basis)
		}
	}
	if basis := flow.FinishBasis(&flow.Item{}, nil); basis != "" {
		t.Fatalf("unfinished item basis %q", basis)
	}
}

func TestFinishBasisSliceReleaseRules(t *testing.T) {
	merged := flow.Item{Finish: &flow.ItemFinish{How: flow.FinishDeployed}}
	reported := func(outcome string) *flow.ReleaseOutcome {
		return &flow.ReleaseOutcome{ReleaseReport: flow.ReleaseReport{Outcome: outcome}}
	}
	for _, test := range []struct {
		name   string
		item   flow.Item
		slices []*flow.Slice
		how    string
		basis  string
	}{
		{"no release slices", merged, []*flow.Slice{{Status: flow.SliceMerged}}, flow.FinishMerged, flow.BasisMergedOnly},
		{"release slice reported released", merged, []*flow.Slice{{Status: flow.SliceMerged}, {Status: flow.SliceMerged, Release: true, Released: true, LastRelease: reported("released")}}, flow.FinishReleased, flow.BasisVerifiedByRunner},
		{"release slice finished by hand after a failure", merged, []*flow.Slice{{Status: flow.SliceMerged, Release: true, Released: true, LastRelease: reported("failed")}}, flow.FinishReleased, flow.BasisConfirmedByPerson},
		{"one of two release slices finished by hand", merged, []*flow.Slice{{Status: flow.SliceMerged, Release: true, Released: true, LastRelease: reported("released")}, {Status: flow.SliceMerged, Release: true, Released: true, LastRelease: reported("dropped")}}, flow.FinishReleased, flow.BasisConfirmedByPerson},
		{"dropped release slice", merged, []*flow.Slice{{Status: flow.SliceDropped, Release: true, Released: true}}, flow.FinishMerged, flow.BasisMergedOnly},
		{"release slice not yet released", merged, []*flow.Slice{{Status: flow.SliceMerged, Release: true, LastRelease: reported("failed")}}, flow.FinishMerged, flow.BasisMergedOnly},
		{"watcher deploy after a hand slice release", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishDeployed}, Deploy: &flow.DeployRecord{Verdict: flow.VerdictDone}}, []*flow.Slice{{Status: flow.SliceMerged, Release: true, Released: true}}, flow.FinishDeployed, flow.BasisVerifiedByRunner},
		{"hand deploy after a runner slice release", flow.Item{Finish: &flow.ItemFinish{How: flow.FinishDeployed}, Deploy: &flow.DeployRecord{Verdict: flow.VerdictDone, Manual: true}}, []*flow.Slice{{Status: flow.SliceMerged, Release: true, Released: true, LastRelease: reported("released")}}, flow.FinishDeployed, flow.BasisConfirmedByPerson},
	} {
		if how, basis := flow.FinishHow(&test.item, test.slices), flow.FinishBasis(&test.item, test.slices); how != test.how || basis != test.basis {
			t.Errorf("%s: how %q basis %q, want %q %q", test.name, how, basis, test.how, test.basis)
		}
	}
}

func TestFinishBasisSliceReleasedByRunnerIsVerifiedByRunner(t *testing.T) {
	h := gatedHarness(t, 0, gateChain(false, true))
	h.releaseFinalSlice()
	h.wantDone("I1")
	if view := h.finishView("I1"); view.Deploy != nil || view.LastRelease != nil || view.Finish.How != flow.FinishDeployed {
		t.Fatalf("not a slice-gate finish: %+v", view)
	}
	h.wantFinish("I1", flow.FinishReleased, flow.BasisVerifiedByRunner)
}

func TestFinishBasisSliceReleaseFinishedByHandIsConfirmedByPerson(t *testing.T) {
	h := gatedHarness(t, 0, gateChain(false, true))
	h.approveNext("I1.1", 11)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	h.approveNext("I1.2", 12)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.2", "pat"))
	run, scoped := h.claimSliceRelease("")
	if run.SliceID != "I1.2" {
		t.Fatal(run)
	}
	failure := raisedFlagID(t, h.ok(h.eng.ReportRelease(scoped, "pat", "", run.RunID, releaseFailed)))
	h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", failure, flow.ReleaseChoiceReleaseDone, "verified by hand"))
	h.wantDone("I1")
	h.wantFinish("I1", flow.FinishReleased, flow.BasisConfirmedByPerson)
}

func TestFinishBasisSliceGateWithoutReleaseSliceIsMergedOnly(t *testing.T) {
	h := gatedHarness(t, 0, gateChain(false, false))
	h.approveNext("I1.1", 11)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	h.approveNext("I1.2", 12)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.2", "pat"))
	h.wantDone("I1")
	h.wantFinish("I1", flow.FinishMerged, flow.BasisMergedOnly)
}
