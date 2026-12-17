package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

var deployFailedWithEvidence = flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Schema publish failed", Link: "https://example.com/pipelines/7", Evidence: []string{"https://example.com/logs/7", "https://example.com/logs/8"}}

func (h *harness) failedDeployWith(result flow.DeployResult) string {
	h.t.Helper()
	h.mergedForDeploy(1)
	h.reportDeploy(result)
	flag := h.deployFailure("I1")
	if flag == "" {
		h.t.Fatal("the failed deploy raised no failed-deploy ask")
	}
	return flag
}

func TestDeployFixForwardWaitsForPlanApprovalUnderManualGate(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	merged := h.item("I1").Slices[0]
	res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "ff", flag, flow.DeployChoiceFixForward, "the schema needs a default", ""))
	if releaseEventCount(res, flow.EvDeployFixForward) != 1 || releaseEventCount(res, flow.EvReleaseFixForward) != 0 || releaseEventCount(res, flow.EvAmendProposed) != 1 {
		t.Fatal(res.Events)
	}
	if h.deployStatus("I1") != nil || h.deployFailure("I1") != "" {
		t.Fatal("the item still shows a failed deploy", h.deployStatus("I1"))
	}
	it := h.item("I1")
	if it.Status != flow.ItemExecuting || it.DeployRunID != "" || len(it.Slices) != 1 || !it.AmendPending() || len(it.Amend.Patch) != 1 {
		t.Fatalf("%+v", it)
	}
	spec := it.Amend.Patch[0]
	for _, want := range []string{"Schema publish failed", "https://example.com/pipelines/7", "https://example.com/logs/7", "https://example.com/logs/8", "the schema needs a default", "pat"} {
		if !strings.Contains(spec.Notes, want) {
			t.Fatalf("slice notes miss %q: %s", want, spec.Notes)
		}
	}
	var ask *flow.Flag
	h.eng.View(func(s *flow.State) { ask = s.Flags[it.Amend.Flag] })
	if ask == nil || ask.Closed || ask.Ask != flow.AskApprove || ask.Owner != "pat" || !strings.Contains(ask.Question, "plan gate (always)") {
		t.Fatalf("approval ask: %+v", ask)
	}
	_, err := h.eng.Claim(ctx(), "laptop", "", "laptop", "", "")
	wantCode(t, err, flow.CodeNoWork)
	_, err = h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(t, err, flow.CodeNoWork)
	h.approveFixForward()
	it = h.item("I1")
	if len(it.Slices) != 2 || it.Amend != nil {
		t.Fatalf("%+v", it)
	}
	added := h.slice(it.Slices[1])
	if added.Status != flow.SliceQueued || added.Repo != h.slice(merged).Repo || !reflect.DeepEqual(added.Criteria, []string{"The failure recorded in the slice notes no longer occurs."}) {
		t.Fatalf("%+v", added)
	}
	if id := h.claim("laptop").SliceID; id != added.ID {
		t.Fatal(id)
	}
}

func TestDeployFixForwardAutomaticPlanGate(t *testing.T) {
	for _, gate := range []flow.PlanGate{{Approval: "never"}, {Approval: "human_from_tier", HumanFromTier: 3}} {
		t.Run(gate.String(), func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeployWith(deployFailedWithEvidence)
			h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", gate))
			res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "fix it", ""))
			for _, ev := range res.Events {
				if ev.Type == flow.EvDeployFixForward && !strings.Contains(string(ev.Data), `"gate":{"approval":"`+gate.Approval) {
					t.Fatal(string(ev.Data))
				}
				if ev.Type == flow.EvAmendProposed || ev.Type == flow.EvAmendQueued {
					t.Fatal("an automatic gate proposed an amend")
				}
			}
			it := h.item("I1")
			if it.Status != flow.ItemExecuting || len(it.Slices) != 2 || it.Amend != nil || h.slice(it.Slices[1]).Status != flow.SliceQueued {
				t.Fatalf("%+v", it)
			}
			if !strings.Contains(h.slice(it.Slices[1]).Notes, "fix it") {
				t.Fatal(h.slice(it.Slices[1]).Notes)
			}
			h.claim("laptop")
		})
	}
	t.Run("a tier at the human threshold still waits", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeployWith(deployFailed)
		h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "human_from_tier", HumanFromTier: h.item("I1").ConfirmedTier}))
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "fix it", ""))
		if it := h.item("I1"); len(it.Slices) != 1 || !it.AmendPending() {
			t.Fatalf("%+v", it)
		}
	})
}

func TestDeployFixForwardReturnsToDeployingWhenTheFixMerges(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "the schema needs a default", ""))
	h.approveFixForward()
	if h.itemStatus("I1") != flow.ItemExecuting {
		t.Fatal(h.item("I1"))
	}
	fix := h.claimAndApprove()
	if fix != h.item("I1").Slices[1] {
		t.Fatal(fix)
	}
	res := h.ok(h.eng.PRMerged(ctx(), "github", "", fix, ""))
	if releaseEventCount(res, flow.EvDeployStarted) != 1 {
		t.Fatal(res.Events)
	}
	status := h.deployStatus("I1")
	if h.itemStatus("I1") != flow.ItemDeploying || status == nil || status.State != flow.StageQueued || status.Line != "Merged · waiting for a deploy watcher" {
		t.Fatalf("%s %+v", h.itemStatus("I1"), status)
	}
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	if _, items, ok := flow.DeployClaimFrom(claim); !ok || !reflect.DeepEqual(items, []string{"I1"}) {
		t.Fatal(items)
	}
	h.eng.View(func(s *flow.State) {
		if attempts := s.Items["I1"].Deploy.Attempts; attempts != 2 {
			t.Fatalf("deploy attempts = %d, want the earlier attempt kept", attempts)
		}
	})
}

func TestDeployFixForwardRequestIDAddsNoSecondSlice(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailed)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "ff-1", flag, flow.DeployChoiceFixForward, "fix it", ""))
	h.approveFixForward()
	res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "ff-1", flag, flow.DeployChoiceFixForward, "fix it", ""))
	if !res.Duplicate || len(h.item("I1").Slices) != 2 {
		t.Fatal(res, h.item("I1").Slices)
	}
	_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "ff-2", flag, flow.DeployChoiceFixForward, "fix it again", "")
	wantCode(t, err, flow.CodeConflict)
	if len(h.item("I1").Slices) != 2 {
		t.Fatal(h.item("I1").Slices)
	}
}

func TestDeployFixForwardRefusedWhileAnotherAskIsOpen(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailed)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Hold the deploy?", "pat"))
	before := h.eng.LastSeq()
	_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "fix it", "")
	wantCode(t, err, flow.CodeConflict)
	if h.eng.LastSeq() != before || !h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying {
		t.Fatal("a refused fix-forward changed state", h.item("I1"))
	}
}

func TestDeployFixForwardReplaysAcrossAReload(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "fix it", ""))
	snapshot := func() []byte {
		var raw []byte
		h.eng.View(func(s *flow.State) {
			var err error
			if raw, err = json.Marshal(s); err != nil {
				t.Fatal(err)
			}
		})
		return raw
	}
	before := snapshot()
	h.eng = h.reload()
	if after := snapshot(); string(before) != string(after) {
		t.Fatalf("replay differs:\n%s\n%s", before, after)
	}
	if it := h.item("I1"); it.Status != flow.ItemExecuting || len(it.Slices) != 2 {
		t.Fatal(it)
	}
}

func TestPreDeployChoiceLogFixesForward(t *testing.T) {
	h := newHarness(t, nil)
	h.loadPreDeployChoiceLog()
	before := h.eng.LastSeq()
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", "F2", flow.DeployChoiceFixForward, "fix it", ""))
	it := h.item("I1")
	if it.Status != flow.ItemExecuting || !it.AmendPending() || h.flagOpen("F2") {
		t.Fatal(it)
	}
	fixForwards := 0
	for _, event := range h.eng.EventsAfter(before, 0) {
		if event.Type == flow.EvDeployFixForward {
			fixForwards++
		}
	}
	if fixForwards != 1 {
		t.Fatal(fixForwards)
	}
}
