package flow_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) mergeFollowUp(number int) string {
	h.t.Helper()
	id := h.claim("laptop").SliceID
	sha := fmt.Sprintf("sha-%s-%d", id, number)
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(id).RunID, "metronome/"+id))
	h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", number, sha))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, sha, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", id))
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, sha, "rev"))
	h.ok(h.eng.PRMerged(ctx(), "github", "", id, ""))
	return id
}

func (h *harness) deployPRs(id string) []string {
	h.t.Helper()
	var prs []string
	h.eng.View(func(s *flow.State) {
		for _, sid := range s.Items[id].Slices {
			if sl := s.Slices[sid]; sl.Status == flow.SliceMerged && sl.PR != nil {
				prs = append(prs, fmt.Sprintf("%s#%d", sl.PR.Repo, sl.PR.Number))
			}
		}
	})
	return prs
}

func TestDeployRevertAddsOneSliceNamingTheMergedPRs(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "rv", flag, flow.DeployChoiceRevert, "roll back until the schema is fixed", ""))
	if releaseEventCount(res, flow.EvDeployRevert) != 1 || releaseEventCount(res, flow.EvDeployFixForward) != 0 || releaseEventCount(res, flow.EvAmendProposed) != 1 {
		t.Fatal(res.Events)
	}
	if h.deployStatus("I1") != nil || h.deployFailure("I1") != "" || h.flagOpen(flag) {
		t.Fatal("the item still shows a failed deploy", h.deployStatus("I1"))
	}
	it := h.item("I1")
	if it.Status != flow.ItemExecuting || it.DeployRunID != "" || len(it.Slices) != 1 || !it.AmendPending() || len(it.Amend.Patch) != 1 {
		t.Fatalf("%+v", it)
	}
	spec := it.Amend.Patch[0]
	for _, want := range []string{"Revert pull request: acme/app#10 https://github.com/acme/app/pull/10", "Schema publish failed", "https://example.com/pipelines/7", "https://example.com/logs/7", "https://example.com/logs/8", "roll back until the schema is fixed", "pat"} {
		if !strings.Contains(spec.Notes, want) {
			t.Fatalf("slice notes miss %q: %s", want, spec.Notes)
		}
	}
	if spec.Title != "Revert: Schema publish failed" || !reflect.DeepEqual(spec.Criteria, []string{"The changes of the pull requests named in the slice notes are reverted."}) {
		t.Fatalf("%+v", spec)
	}
	var ask *flow.Flag
	h.eng.View(func(s *flow.State) { ask = s.Flags[it.Amend.Flag] })
	if ask == nil || ask.Closed || ask.Ask != flow.AskApprove || !strings.Contains(ask.Question, "Approve the revert slice") {
		t.Fatalf("approval ask: %+v", ask)
	}
	h.approveFixForward()
	it = h.item("I1")
	if len(it.Slices) != 2 || it.Amend != nil {
		t.Fatalf("%+v", it)
	}
	if added := h.slice(it.Slices[1]); added.Status != flow.SliceQueued || added.Repo != "acme/app" || added.Title != spec.Title {
		t.Fatalf("%+v", added)
	}
	for _, event := range res.Events {
		if event.Type == flow.EvDeployRevert && !strings.Contains(string(event.Data), `"reverts":["acme/app#10"]`) {
			t.Fatal(string(event.Data))
		}
	}
}

func TestDeployRevertAutomaticPlanGateQueuesAtOnce(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
	if releaseEventCount(res, flow.EvAmendProposed) != 0 || releaseEventCount(res, flow.EvDeployRevert) != 1 {
		t.Fatal(res.Events)
	}
	it := h.item("I1")
	if it.Status != flow.ItemExecuting || len(it.Slices) != 2 || it.Amend != nil || h.slice(it.Slices[1]).Status != flow.SliceQueued {
		t.Fatalf("%+v", it)
	}
	if id := h.claim("laptop").SliceID; id != it.Slices[1] {
		t.Fatal(id)
	}
}

func TestDeployRevertNamesEveryMergedPRAndReturnsToDeploying(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "add the default", ""))
	h.mergeFollowUp(11)
	if h.itemStatus("I1") != flow.ItemDeploying {
		t.Fatal(h.item("I1"))
	}
	h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Schema publish still fails", Evidence: []string{"https://example.com/logs/9"}})
	flag = h.deployFailure("I1")
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll both back", ""))
	it := h.item("I1")
	if it.Status != flow.ItemExecuting || len(it.Slices) != 3 {
		t.Fatalf("%+v", it)
	}
	notes := h.slice(it.Slices[2]).Notes
	for _, want := range []string{"acme/app#10", "acme/app#11", "Schema publish still fails", "https://example.com/logs/9", "roll both back", "(deploy attempt 2)"} {
		if !strings.Contains(notes, want) {
			t.Fatalf("revert notes miss %q: %s", want, notes)
		}
	}
	h.mergeFollowUp(12)
	status := h.deployStatus("I1")
	if h.itemStatus("I1") != flow.ItemDeploying || status == nil || status.State != flow.StageQueued {
		t.Fatalf("%s %+v", h.itemStatus("I1"), status)
	}
	if prs := h.deployPRs("I1"); !reflect.DeepEqual(prs, []string{"acme/app#10", "acme/app#11", "acme/app#12"}) {
		t.Fatal(prs)
	}
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	if _, items, ok := flow.DeployClaimFrom(claim); !ok || !reflect.DeepEqual(items, []string{"I1"}) {
		t.Fatal(items)
	}
	h.eng.View(func(s *flow.State) {
		if attempts := s.Items["I1"].Deploy.Attempts; attempts != 3 {
			t.Fatalf("deploy attempts = %d, want the earlier attempts kept", attempts)
		}
	})
}

func TestDeployRevertNeedsText(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeploy()
	before := h.eng.LastSeq()
	_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "  ", "")
	wantCode(t, err, flow.CodeInvalid)
	if h.eng.LastSeq() != before || !h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying {
		t.Fatal("a refused revert changed state", h.item("I1"))
	}
}

func TestDeployRevertRequestIDAddsNoSecondSlice(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeploy()
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "rv-1", flag, flow.DeployChoiceRevert, "roll back", ""))
	h.approveFixForward()
	res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "rv-1", flag, flow.DeployChoiceRevert, "roll back", ""))
	if !res.Duplicate || len(h.item("I1").Slices) != 2 {
		t.Fatal(res, h.item("I1").Slices)
	}
	_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "rv-2", flag, flow.DeployChoiceRevert, "roll back again", "")
	wantCode(t, err, flow.CodeConflict)
	if len(h.item("I1").Slices) != 2 {
		t.Fatal(h.item("I1").Slices)
	}
}

func TestFixDeployAddsEitherFollowUpSlice(t *testing.T) {
	for _, tc := range []struct {
		choice, event string
	}{{"", flow.EvDeployFixForward}, {flow.DeployChoiceFixForward, flow.EvDeployFixForward}, {flow.DeployChoiceRevert, flow.EvDeployRevert}} {
		t.Run("choice "+tc.choice, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeploy()
			h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
			res := h.ok(h.eng.FixDeploy(ctx(), "pat", "fix-1", "I1", tc.choice, "repair it"))
			if releaseEventCount(res, tc.event) != 1 || h.flagOpen(flag) {
				t.Fatal(res.Events)
			}
			if it := h.item("I1"); it.Status != flow.ItemExecuting || len(it.Slices) != 2 {
				t.Fatalf("%+v", it)
			}
			again := h.ok(h.eng.FixDeploy(ctx(), "pat", "fix-1", "I1", tc.choice, "repair it"))
			if !again.Duplicate || len(h.item("I1").Slices) != 2 {
				t.Fatal(again, h.item("I1").Slices)
			}
			_, err := h.eng.FixDeploy(ctx(), "pat", "fix-2", "I1", tc.choice, "repair it again")
			wantCode(t, err, flow.CodeConflict)
			if len(h.item("I1").Slices) != 2 {
				t.Fatal(h.item("I1").Slices)
			}
		})
	}
	t.Run("refusals", func(t *testing.T) {
		h := newHarness(t, nil)
		h.mergedForDeploy(1)
		before := h.eng.LastSeq()
		_, err := h.eng.FixDeploy(ctx(), "pat", "", "I1", flow.DeployChoiceRevert, "roll back")
		wantCode(t, err, flow.CodeConflict)
		h.reportDeploy(deployFailed)
		before = h.eng.LastSeq()
		for _, choice := range []string{flow.DeployChoiceDeployDone, flow.DeployChoiceDrop, flow.DeployChoiceRunAgain, "nonsense"} {
			_, err = h.eng.FixDeploy(ctx(), "pat", "", "I1", choice, "x")
			wantCode(t, err, flow.CodeInvalid)
		}
		_, err = h.eng.FixDeploy(ctx(), "pat", "", "I1", flow.DeployChoiceRevert, " ")
		wantCode(t, err, flow.CodeInvalid)
		_, err = h.eng.FixDeploy(ctx(), "pat", "", "I9", flow.DeployChoiceRevert, "roll back")
		wantCode(t, err, flow.CodeNotFound)
		if h.eng.LastSeq() != before || h.itemStatus("I1") != flow.ItemDeploying {
			t.Fatal("a refused deploy fix changed state")
		}
	})
}

func TestDeployRevertReplaysAcrossAReload(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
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
	if it := h.item("I1"); it.Status != flow.ItemExecuting || len(it.Slices) != 2 || !strings.HasPrefix(h.slice(it.Slices[1]).Title, "Revert: ") {
		t.Fatal(it)
	}
}

func TestPreDeployChoiceLogReverts(t *testing.T) {
	h := newHarness(t, nil)
	h.loadPreDeployChoiceLog()
	before := h.eng.LastSeq()
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", "F2", flow.DeployChoiceRevert, "roll back", ""))
	it := h.item("I1")
	if it.Status != flow.ItemExecuting || !it.AmendPending() || h.flagOpen("F2") || !strings.Contains(it.Amend.Patch[0].Notes, "Revert pull request: ") {
		t.Fatal(it)
	}
	reverts := 0
	for _, event := range h.eng.EventsAfter(before, 0) {
		if event.Type == flow.EvDeployRevert {
			reverts++
		}
	}
	if reverts != 1 {
		t.Fatal(reverts)
	}
}

func TestDeployRevertAfterARevertNamesOnlyWhatMergedSince(t *testing.T) {
	for _, gate := range []string{"never", ""} {
		t.Run("approval "+gate, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeployWith(deployFailedWithEvidence)
			if gate != "" {
				h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: gate}))
			}
			h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
			if gate == "" {
				h.approveFixForward()
			}
			h.mergeFollowUp(11)
			if h.itemStatus("I1") != flow.ItemDeploying {
				t.Fatal(h.item("I1"))
			}
			h.eng = h.reload()
			h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Still failing after the revert"})

			// Revert #11 already undid forward #10, and #11 is a revert's own PR: nothing is left to revert.
			failure := h.deployFailure("I1")
			before := h.eng.LastSeq()
			_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", failure, flow.DeployChoiceRevert, "roll back again", "")
			wantCode(t, err, flow.CodeConflict)
			if h.eng.LastSeq() != before || !h.flagOpen(failure) || len(h.item("I1").Slices) != 2 {
				t.Fatal("a refused revert changed state")
			}

			// A fix forward that merged after the revert is the only pull request a later revert names.
			h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", failure, flow.DeployChoiceFixForward, "patch it", ""))
			if gate == "" {
				h.approveFixForward()
			}
			h.mergeFollowUp(12)
			if h.itemStatus("I1") != flow.ItemDeploying {
				t.Fatal(h.item("I1"))
			}
			h.eng = h.reload()
			h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Still failing after the fix"})
			res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceRevert, "roll back the fix", ""))
			if gate == "" {
				h.approveFixForward()
			}
			it := h.item("I1")
			if len(it.Slices) != 4 {
				t.Fatalf("%+v", it)
			}
			notes := h.slice(it.Slices[3]).Notes
			if !strings.Contains(notes, "Revert pull request: acme/app#12 ") || strings.Contains(notes, "acme/app#10") || strings.Contains(notes, "acme/app#11") {
				t.Fatalf("second revert notes: %s", notes)
			}
			found := false
			for _, event := range res.Events {
				if event.Type == flow.EvDeployRevert {
					found = true
					if !strings.Contains(string(event.Data), `"reverts":["acme/app#12"]`) {
						t.Fatal(string(event.Data))
					}
				}
			}
			if !found {
				t.Fatal("no deploy_revert event")
			}
		})
	}
}

func TestDeployRevertDeclinedThenReplacedCountsTheReplacementAsForward(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
	revision := h.item("I1").Amend.Revision
	h.ok(h.eng.SendBackPlanAtRevision(ctx(), "pat", "", "I1", "fix it instead", &revision))
	claim, result := claimAmend(h, "planner", "", "I1")
	h.ok(h.eng.ProposeRunPlan(amendToken(h, result), "planner", "", claim.RunID, "I1", []flow.SliceSpec{{Title: "Different fix", Repo: "acme/app"}}, nil))
	h.approveFixForward()
	h.mergeFollowUp(11)
	if h.itemStatus("I1") != flow.ItemDeploying {
		t.Fatal(h.item("I1"))
	}
	h.eng = h.reload()
	h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Still failing"})
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceRevert, "roll back both", ""))
	notes := h.item("I1").Amend.Patch[0].Notes
	for _, want := range []string{"Revert pull request: acme/app#10 ", "Revert pull request: acme/app#11 "} {
		if !strings.Contains(notes, want) {
			t.Fatalf("revert notes miss %q: %s", want, notes)
		}
	}
}

func TestDeployRevertAfterADroppedRevertStillNamesTheForwardPRs(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
	revert := h.item("I1").Slices[1]
	h.ok(h.eng.DropSlice(ctx(), "pat", "", revert, ""))
	if h.slice(revert).Status != flow.SliceDropped || h.itemStatus("I1") != flow.ItemDeploying {
		t.Fatal(h.slice(revert), h.item("I1"))
	}
	h.eng = h.reload()
	h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Still failing without the revert"})

	// The dropped revert undid nothing, so forward #10 is still deployed and a second revert names it.
	res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceRevert, "roll back again", ""))
	it := h.item("I1")
	if len(it.Slices) != 3 {
		t.Fatalf("%+v", it)
	}
	if notes := h.slice(it.Slices[2]).Notes; !strings.Contains(notes, "Revert pull request: acme/app#10 ") {
		t.Fatalf("second revert notes: %s", notes)
	}
	found := false
	for _, event := range res.Events {
		if event.Type == flow.EvDeployRevert {
			found = true
			if !strings.Contains(string(event.Data), `"reverts":["acme/app#10"]`) {
				t.Fatal(string(event.Data))
			}
		}
	}
	if !found {
		t.Fatal("no deploy_revert event")
	}
}
