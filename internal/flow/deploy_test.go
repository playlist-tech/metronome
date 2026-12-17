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
	if status := h.deployStatus("I1"); status.State != flow.StageWaiting || !strings.HasPrefix(status.Line, "Waiting until ") {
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

func TestDeployRolloutFollowsTheSource(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	rollout := func() *flow.RolloutPlan {
		var plan *flow.RolloutPlan
		h.eng.View(func(s *flow.State) { plan = s.Items["I1"].Rollout })
		return plan
	}
	item := flow.BacklogItem{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2), Rollout: &flow.RolloutPlan{Flag: "export-v2", Audiences: []string{"beta"}, Rollback: "turn the flag off"}}
	h.ok(h.eng.IntakeBacklog(ctx(), "test", "", flow.DefaultWorkstream, []flow.BacklogItem{item}))
	if got := rollout(); got == nil || got.Flag != "export-v2" || !slices.Equal(got.Audiences, []string{"beta"}) || got.Rollback != "turn the flag off" {
		t.Fatalf("rollout after the source added it = %+v", got)
	}
	item.Rollout = &flow.RolloutPlan{Flag: "export-v2", Audiences: []string{"beta", "everyone"}}
	h.ok(h.eng.IntakeBacklog(ctx(), "test", "", flow.DefaultWorkstream, []flow.BacklogItem{item}))
	if got := rollout(); got == nil || !slices.Equal(got.Audiences, []string{"beta", "everyone"}) || got.Rollback != "" {
		t.Fatalf("rollout after the source edited it = %+v", got)
	}
	item.Rollout = nil
	h.ok(h.eng.IntakeBacklog(ctx(), "test", "", flow.DefaultWorkstream, []flow.BacklogItem{item}))
	if got := rollout(); got != nil {
		t.Fatalf("rollout after the source removed it = %+v", got)
	}
	if got := h.itemStatus("I1"); got != flow.ItemDeploying {
		t.Fatalf("item is %s, want deploying", got)
	}
}

func TestDeployRolloutIsBoundedSingleLineText(t *testing.T) {
	h := newHarness(t, nil)
	for name, plan := range map[string]flow.RolloutPlan{
		"multi-line rollback": {Rollback: "step one\nstep two"},
		"long health check":   {HealthCheck: strings.Repeat("x", 501)},
		"long flag":           {Flag: strings.Repeat("x", 201)},
		"empty audience":      {Audiences: []string{" "}},
		"too many audiences":  {Audiences: slices.Repeat([]string{"beta"}, 21)},
	} {
		_, err := h.eng.IntakeBacklog(ctx(), "test", "", flow.DefaultWorkstream, []flow.BacklogItem{{Ref: "ACME-1", Title: "item 1", Owner: "pat", Rollout: &plan}})
		if flow.CodeOf(err) != flow.CodeInvalid {
			t.Errorf("%s: err = %v, want invalid", name, err)
		}
	}
	h.ok(h.eng.IntakeBacklog(ctx(), "test", "", flow.DefaultWorkstream, []flow.BacklogItem{{Ref: "ACME-1", Title: "item 1", Owner: "pat", Rollout: &flow.RolloutPlan{}}}))
	h.eng.View(func(s *flow.State) {
		if plan := s.Items["I1"].Rollout; plan != nil {
			t.Fatalf("an empty rollout is stored as %+v, want none", plan)
		}
	})
}

func TestDeployRecordedByHandKeepsTheBuildRunForOtherItems(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(2)
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, items, _ := flow.DeployClaimFrom(claim)
	if len(items) != 2 {
		t.Fatalf("claimed items %v", items)
	}
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "https://example.com/deploys/9", ""))
	h.eng.View(func(s *flow.State) {
		if r := s.Runs[run.RunID]; r.Closed {
			t.Fatalf("recording one item closed the build's run (%s)", r.ClosedReason)
		}
		if s.Items["I1"].DeployRunID != "" || s.Items["I2"].DeployRunID != run.RunID {
			t.Fatalf("deploy runs I1=%q I2=%q", s.Items["I1"].DeployRunID, s.Items["I2"].DeployRunID)
		}
	})
	_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "other"})
	wantCode(t, err, flow.CodeNoWork)
	grant, _ := h.eng.RunGrant(claim.RunToken)
	result := flow.DeployResult{Verdict: flow.VerdictDone, Summary: "Build 41 is healthy", Evidence: []string{"https://example.com/pipelines/41"}}
	h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, result, false))
	if got := h.itemStatus("I2"); got != flow.ItemDone {
		t.Fatalf("I2 is %s, want done", got)
	}
	if status := h.deployStatus("I1"); status.Link != "https://example.com/deploys/9" || status.By != "pat" {
		t.Fatalf("the watcher's verdict replaced I1's manual record: %+v", status)
	}
}

func TestDeployRecordedByHandClosesARunItAlone(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", ""))
	h.eng.View(func(s *flow.State) {
		if r := s.Runs[run.RunID]; !r.Closed || r.ClosedReason != flow.CloseSuperseded {
			t.Fatalf("run = closed %t reason %q, want superseded", r.Closed, r.ClosedReason)
		}
	})
}

func TestDeployStallsRaiseAnAskInsteadOfReclaiming(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	for stall := 1; stall <= 2; stall++ {
		claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
		run, _, _ := flow.DeployClaimFrom(claim)
		grant, _ := h.eng.RunGrant(claim.RunToken)
		res := h.ok(h.eng.ReleaseRun(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID))
		if asks := releaseEventCount(res, flow.EvFlagRaised); asks != stall-1 {
			t.Fatalf("stall %d raised %d asks", stall, asks)
		}
	}
	_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(t, err, flow.CodeNoWork)
	status := h.deployStatus("I1")
	if status.State != flow.StageNeedsPerson || status.By != "pat" || !strings.Contains(status.Line, "without a verdict") {
		t.Fatalf("stalled status = %+v", status)
	}
	var flagID string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1" {
				flagID = f.ID
			}
		}
	})
	if flagID == "" {
		t.Fatal("no open ask for the stalled deploy")
	}
}

func TestDeployStallAsksAfterLeaseExpiry(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(t, err, flow.CodeNoWork)
	if status := h.deployStatus("I1"); status.State != flow.StageNeedsPerson {
		t.Fatalf("status after two expired leases = %+v", status)
	}
}

func TestDeployWakeWindowIsCheckedBeforeReporting(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, wake := range map[string]flow.WakeCondition{
		"after too short":    {After: "30s"},
		"after too long":     {After: "721h"},
		"after not duration": {After: "soon"},
	} {
		result := flow.DeployResult{Verdict: flow.VerdictWaiting, Summary: "Canary", Wake: &wake}
		if err := result.Validate(); err == nil {
			t.Errorf("%s: Validate accepted it", name)
		}
	}
	for name, wake := range map[string]flow.WakeCondition{
		"at in the past": {At: now.Add(-time.Hour)},
		"at too far":     {At: now.Add(31 * 24 * time.Hour)},
	} {
		result := flow.DeployResult{Verdict: flow.VerdictWaiting, Summary: "Canary", Wake: &wake}
		if err := result.ValidateAt(now); err == nil {
			t.Errorf("%s: ValidateAt accepted it", name)
		}
	}
	ok := flow.DeployResult{Verdict: flow.VerdictWaiting, Summary: "Canary", Wake: &flow.WakeCondition{At: now.Add(time.Hour)}}
	if err := ok.ValidateAt(now); err != nil {
		t.Fatalf("a wake in an hour: %v", err)
	}
}

func TestDeployFlagAsksEveryItemTheBuildStillHolds(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(3)
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, items, _ := flow.DeployClaimFrom(claim)
	if len(items) != 3 {
		t.Fatalf("claimed items %v", items)
	}
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", ""))
	grant, _ := h.eng.RunGrant(claim.RunToken)
	res := h.ok(h.eng.FlagRun(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, flow.AskDecide, "Is the canary safe?", ""))
	if releaseEventCount(res, flow.EvFlagRaised) != 2 {
		t.Fatalf("want an ask on each item still deploying, got events %+v", res.Events)
	}
	h.eng.View(func(s *flow.State) {
		asked := map[string]bool{}
		for _, flag := range s.Flags {
			if !flag.Closed && flag.Subject.Kind == flow.SubjectItem {
				asked[flag.Subject.ID] = true
			}
		}
		if asked["I1"] || !asked["I2"] || !asked["I3"] {
			t.Fatalf("asked items = %v, want I2 and I3 only", asked)
		}
	})
}

func TestDeployTextRefusesControlCharacters(t *testing.T) {
	for name, summary := range map[string]string{"escape": "build \x1b[31mred", "nul": "build\x00", "line separator": "build\u2028next", "newline": "build\nnext"} {
		result := flow.DeployResult{Verdict: flow.VerdictFailed, Summary: summary}
		if err := result.Validate(); err == nil {
			t.Errorf("%s: want a validation error", name)
		}
	}
	if err := (flow.DeployResult{Verdict: flow.VerdictNeedsPerson, Ask: "Approve\tthe rollout?"}).Validate(); err == nil {
		t.Error("tab in an ask: want a validation error")
	}
	for name, link := range map[string]string{"line separator": "https://ci.example/run\u2028next", "paragraph separator": "https://ci.example/run\u2029next", "c1 control": "https://ci.example/run\u0085next"} {
		valid := flow.DeployResult{Verdict: flow.VerdictDone, Summary: "deployed", Link: "https://ci.example/run", Evidence: []string{"https://ci.example/run"}}
		if err := valid.Validate(); err != nil {
			t.Fatalf("valid result: %v", err)
		}
		withLink, withEvidence := valid, valid
		withLink.Link, withEvidence.Evidence = link, []string{link}
		if err := withLink.Validate(); flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), "deploy link") {
			t.Errorf("%s in a link: got %v, want the link refused", name, err)
		}
		if err := withEvidence.Validate(); flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), "deploy evidence") {
			t.Errorf("%s in evidence: got %v, want the evidence refused", name, err)
		}
	}
}

func TestDeployInterruptedReleaseCountsNoStall(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	for range 3 {
		claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
		run, _, _ := flow.DeployClaimFrom(claim)
		grant, _ := h.eng.RunGrant(claim.RunToken)
		res := h.ok(h.eng.ReleaseRunInterrupted(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, false))
		if asks := releaseEventCount(res, flow.EvFlagRaised); asks != 0 {
			t.Fatalf("an interrupted release raised %d asks", asks)
		}
	}
	if status := h.deployStatus("I1"); status.State != flow.StageQueued {
		t.Fatalf("status after interrupted releases = %+v, want queued", status)
	}
	h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
}

func TestDeployInterruptedReleaseIsRefusedOutsideDeploy(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	claim := h.claim("laptop")
	_, err := h.eng.ReleaseRunInterrupted(ctx(), "laptop", "", claim.RunID, false)
	wantCode(t, err, flow.CodeInvalid)
}

func TestDeployFlagAsksEachItemsOwnOwnerOnAnAssignedClaim(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(2)
	h.ok(h.eng.SetOwner(ctx(), "pat", "", "I2", "sam"))
	h.ok(h.eng.Assign(ctx(), "operator", "", "I1", "watcher"))
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, items, _ := flow.DeployClaimFrom(claim)
	if len(items) != 2 || run.AssignedBy != "operator" {
		t.Fatalf("claim = %+v items %v", run, items)
	}
	grant, _ := h.eng.RunGrant(claim.RunToken)
	h.ok(h.eng.FlagRun(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, flow.AskDecide, "Is the canary safe?", ""))
	h.eng.View(func(s *flow.State) {
		owners := map[string]string{}
		for _, flag := range s.Flags {
			if !flag.Closed && flag.Subject.Kind == flow.SubjectItem {
				owners[flag.Subject.ID] = flag.Owner
			}
		}
		if owners["I1"] != "pat" || owners["I2"] != "sam" {
			t.Fatalf("ask owners = %v, want I1 to pat and I2 to sam", owners)
		}
	})
}

func TestDeployFlagAfterAnAnsweredStallIsNotShownAsAStall(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	for range 2 {
		claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
		run, _, _ := flow.DeployClaimFrom(claim)
		grant, _ := h.eng.RunGrant(claim.RunToken)
		h.ok(h.eng.ReleaseRun(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID))
	}
	openAsk := func() string {
		var id string
		h.eng.View(func(s *flow.State) {
			for _, f := range s.Flags {
				if !f.Closed && f.Subject.ID == "I1" {
					id = f.ID
				}
			}
		})
		return id
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", openAsk(), "watcher fixed"))
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, _ := h.eng.RunGrant(claim.RunToken)
	h.ok(h.eng.FlagRun(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, flow.AskDecide, "Is the canary safe?", ""))
	if openAsk() == "" {
		t.Fatal("no open ask for the watcher's question")
	}
	status := h.deployStatus("I1")
	if status.State != flow.StageNeedsPerson || status.Line != "Is the canary safe?" {
		t.Fatalf("watcher question status = %+v, want needs-person showing the watcher's question", status)
	}
}

func (h *harness) openDeployAsk(id string) *flow.Flag {
	h.t.Helper()
	var open *flow.Flag
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == id {
				copied := *f
				open = &copied
			}
		}
	})
	return open
}

func (h *harness) tickPastAskTimeout() flow.Result {
	h.t.Helper()
	h.clock.advance(48 * time.Hour)
	return h.ok(h.eng.Tick(ctx()))
}

func TestDeployAsksPastTheAskTimeoutKeepTheBuildWaitingForAPerson(t *testing.T) {
	for name, tc := range map[string]struct {
		state string
		raise func(h *harness)
	}{
		"failed deploy": {flow.StageFailed, func(h *harness) {
			claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
			run, _, _ := flow.DeployClaimFrom(claim)
			grant, _ := h.eng.RunGrant(claim.RunToken)
			h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Canary errors rose"}, false))
		}},
		"stalled watcher": {flow.StageNeedsPerson, func(h *harness) {
			for range 2 {
				claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
				run, _, _ := flow.DeployClaimFrom(claim)
				grant, _ := h.eng.RunGrant(claim.RunToken)
				h.ok(h.eng.ReleaseRun(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID))
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.mergedForDeploy(1)
			tc.raise(h)
			ask := h.openDeployAsk("I1")
			if ask == nil {
				t.Fatal("no deploy ask was raised")
			}
			before := *h.deployStatus("I1")
			if res := h.tickPastAskTimeout(); releaseEventCount(res, flow.EvFlagTimedOut) != 0 || releaseEventCount(res, flow.EvItemParked) != 0 {
				t.Fatalf("tick past the ask timeout closed the deploy ask: %+v", res.Events)
			}
			if h.openDeployAsk("I1") == nil {
				t.Fatal("the deploy ask closed without an answer")
			}
			for range 3 {
				_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
				wantCode(t, err, flow.CodeNoWork)
				h.tickPastAskTimeout()
			}
			if got := h.itemStatus("I1"); got != flow.ItemDeploying {
				t.Fatalf("item status = %s, want deploying", got)
			}
			status := h.deployStatus("I1")
			if *status != before || status.State != tc.state || status.By != "pat" || strings.Contains(status.Line, "answered") {
				t.Fatalf("status after the ask timeout = %+v, want %+v", status, before)
			}
			h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "watcher fixed"))
			h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
		})
	}
}

func TestDeployWatcherAnswerAskDoesNotTimeOutIntoAnotherClaim(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, _ := h.eng.RunGrant(claim.RunToken)
	h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Canary errors rose"}, false))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", h.openDeployAsk("I1").ID, "retry"))
	if status := h.deployStatus("I1"); status.Line != "Queued again after the owner answered" {
		t.Fatalf("status after the owner answered = %+v", status)
	}
	claim = h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ = flow.DeployClaimFrom(claim)
	grant, _ = h.eng.RunGrant(claim.RunToken)
	h.ok(h.eng.FlagRun(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, flow.AskAnswer, "Which region failed?", ""))
	ask := h.openDeployAsk("I1")
	if ask == nil || !ask.TimeoutAt.IsZero() {
		t.Fatalf("watcher's answer ask = %+v, want an open ask without a timeout", ask)
	}
	if res := h.tickPastAskTimeout(); releaseEventCount(res, flow.EvFlagTimedOut) != 0 {
		t.Fatalf("the watcher's answer ask timed out: %+v", res.Events)
	}
	_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(t, err, flow.CodeNoWork)
	status := h.deployStatus("I1")
	if status.By != "pat" || status.Line != "Which region failed?" {
		t.Fatalf("status with the watcher's ask open = %+v", status)
	}
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", "deployed by hand"))
	if got := h.itemStatus("I1"); got != flow.ItemDone {
		t.Fatalf("item status after a recorded deploy = %s", got)
	}
}
