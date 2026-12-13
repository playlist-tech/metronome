package flow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) mergedForDeploy(n int) {
	h.t.Helper()
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
	h.backlog(n)
	for i := 1; i <= n; i++ {
		id := "I" + string(rune('0'+i))
		h.ok(h.eng.StartPlan(ctx(), "pat", "", "", id))
		h.ok(h.eng.ProposePlan(ctx(), "planner", "", id, []flow.SliceSpec{{Title: "Export", Repo: "acme/app", Approvers: []string{"rev"}}}, "approver"))
		h.ok(h.eng.ApprovePlan(ctx(), "pat", "", id, intp(2)))
		h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	}
}

func (h *harness) deployStatus(id string) *flow.StageStatus {
	h.t.Helper()
	var status *flow.StageStatus
	h.eng.View(func(s *flow.State) { status = s.ItemView(id).DeployStatus })
	return status
}

func (h *harness) itemStatus(id string) flow.ItemStatus {
	var status flow.ItemStatus
	h.eng.View(func(s *flow.State) { status = s.Items[id].Status })
	return status
}

func TestDeployBuildCarriesSeveralItemsAndRecordsSameEvidence(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(2)
	for _, id := range []string{"I1", "I2"} {
		if got := h.itemStatus(id); got != flow.ItemDeploying {
			t.Fatalf("%s is %s, want deploying", id, got)
		}
		if status := h.deployStatus(id); status == nil || status.State != flow.StageQueued {
			t.Fatalf("%s deploy status = %+v, want queued", id, status)
		}
	}
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, items, ok := flow.DeployClaimFrom(claim)
	if !ok || len(items) != 2 || run.Stage != "deploy" {
		t.Fatalf("claim = %+v items %v", run, items)
	}
	if status := h.deployStatus("I2"); status.State != flow.StageMoving || status.By != "watcher" {
		t.Fatalf("running status = %+v", status)
	}
	grant, err := h.eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	result := flow.DeployResult{Verdict: flow.VerdictDone, Summary: "Build 41 is healthy", Build: "41", Link: "https://example.com/pipelines/41", Evidence: []string{"https://example.com/pipelines/41/health"}}
	h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, result, false))
	for _, id := range []string{"I1", "I2"} {
		if got := h.itemStatus(id); got != flow.ItemDone {
			t.Fatalf("%s is %s, want done", id, got)
		}
		status := h.deployStatus(id)
		if status.State != flow.StageDone || status.Link != result.Link || status.Line != result.Summary {
			t.Fatalf("%s status = %+v", id, status)
		}
	}
}

func TestDeployWaitingReleasesLeaseAndWakesOnCondition(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, _ := h.eng.RunGrant(claim.RunToken)
	waiting := flow.DeployResult{Verdict: flow.VerdictWaiting, Summary: "Canary at 5%", Wake: &flow.WakeCondition{After: "30m"}}
	h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, waiting, false))
	_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(t, err, flow.CodeNoWork)
	if status := h.deployStatus("I1"); status.State != flow.StageQueued {
		t.Fatalf("waiting status = %+v", status)
	}
	h.clock.advance(31 * time.Minute)
	h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
}

func TestDeployFailedAndNeedsPersonRaiseAsksAndFollowUps(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, _ := h.eng.RunGrant(claim.RunToken)
	failed := flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Canary errors rose", FollowUps: []flow.DeployFollowUp{{Title: "Investigate canary errors"}}}
	res := h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, failed, false))
	if releaseEventCount(res, flow.EvFlagRaised) != 1 {
		t.Fatalf("want one ask, got events %+v", res.Events)
	}
	if status := h.deployStatus("I1"); status.State != flow.StageFailed || status.By != "pat" {
		t.Fatalf("failed status = %+v", status)
	}
	_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(t, err, flow.CodeNoWork)
	var followUps int
	h.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if it.Source == "deploy" {
				followUps++
			}
		}
	})
	if followUps != 1 {
		t.Fatalf("follow-up items = %d, want 1", followUps)
	}
}

func TestDeployRecordedByHandFinishesItem(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	_, err := h.eng.RecordDeploy(ctx(), "outsider", "", "I1", "", "")
	wantCode(t, err, flow.CodeForbidden)
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "https://example.com/deploys/9", "ran the script"))
	if got := h.itemStatus("I1"); got != flow.ItemDone {
		t.Fatalf("item is %s", got)
	}
	if status := h.deployStatus("I1"); status.State != flow.StageDone || status.Link != "https://example.com/deploys/9" || status.By != "pat" {
		t.Fatalf("status = %+v", status)
	}
}

func TestDeployOffKeepsReleaseStageDispatcher(t *testing.T) {
	h := newHarness(t, nil)
	h.readyRelease(2)
	h.ok(h.eng.ClaimRelease(ctx(), "pat", "", flow.ReleaseClaimRequest{Runner: "release-runner", Item: "I1"}))
	if h.deployStatus("I1") != nil {
		t.Fatal("an item released through Release has no deploy status")
	}
}

func TestDeployResultValidation(t *testing.T) {
	for name, result := range map[string]flow.DeployResult{
		"done without evidence":  {Verdict: flow.VerdictDone, Summary: "ok"},
		"needs person, no ask":   {Verdict: flow.VerdictNeedsPerson},
		"waiting, no wake":       {Verdict: flow.VerdictWaiting},
		"unknown verdict":        {Verdict: "maybe"},
		"credentials in a link":  {Verdict: flow.VerdictDone, Summary: "ok", Evidence: []string{"https://user:pw@example.com/x"}},
		"wake on a done verdict": {Verdict: flow.VerdictDone, Summary: "ok", Evidence: []string{"https://example.com/x"}, Wake: &flow.WakeCondition{After: "1h"}},
	} {
		if err := result.Validate(); err == nil {
			t.Errorf("%s: want a validation error", name)
		}
	}
}

func TestDeployVerdictReachesPublishersForEveryItemInTheBuild(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(2)
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, _ := h.eng.RunGrant(claim.RunToken)
	failed := flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Build 41 failed its health check", Link: "https://example.com/pipelines/41"}
	h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, failed, false))
	transitions, _ := h.eng.Transitions(flow.DefaultWorkstream, 0, 1000)
	seen := map[string][]string{}
	for _, tr := range transitions {
		if tr.Transition == "asked" && !strings.Contains(tr.Ask.Question, failed.Summary) {
			continue
		}
		seen[tr.ItemID] = append(seen[tr.ItemID], tr.Transition)
	}
	for _, id := range []string{"I1", "I2"} {
		if !slices.Contains(seen[id], string(flow.ItemDeploying)) || !slices.Contains(seen[id], "asked") {
			t.Fatalf("%s transitions = %v, want deploying and asked", id, seen[id])
		}
		if status := h.deployStatus(id); status.State != flow.StageFailed || status.Link != failed.Link {
			t.Fatalf("%s status = %+v", id, status)
		}
	}
}

func TestPublisherStageMustBeDeploy(t *testing.T) {
	h := newHarness(t, nil)
	spec := flow.DefaultPublisherSpec()
	spec.Name, spec.Command, spec.Stage = "watcher", "watch", "release"
	_, err := h.eng.AddPublisher(ctx(), "operator", "", flow.DefaultWorkstream, spec)
	wantCode(t, err, flow.CodeInvalid)
}
