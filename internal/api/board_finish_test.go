package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func mergeExampleSlice(t *testing.T, eng *flow.Engine, slice string, pr int) {
	t.Helper()
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.Claim(ctx, "laptop", "", "laptop", "", slice))
	var run string
	eng.View(func(s *flow.State) {
		for id, r := range s.Runs {
			if r.SliceID == slice && !r.Closed {
				run = id
			}
		}
	})
	ok(eng.Submit(ctx, "laptop", "", run, "metronome/"+slice))
	ok(eng.PROpened(ctx, "github", "", slice, "acme/app", pr, "abc"))
	ok(eng.ChecksCompleted(ctx, "github", "", slice, "abc", true))
	ok(eng.ReadyForReview(ctx, "github", "", slice))
	ok(eng.PRApproved(ctx, "github", "", slice, "abc", "rev"))
	ok(eng.PRMerged(ctx, "github", "", slice, ""))
}

func finishWorkstream(t *testing.T, eng *flow.Engine, workstream string, release flow.PartialReleaseSettings, item flow.BacklogItem) string {
	t.Helper()
	ok, ctx := boardRequireResult(t), t.Context()
	if workstream != "default" {
		ok(eng.CreateWorkstream(ctx, "operator", "", workstream, flow.PartialLimits{}))
	}
	ok(eng.AddOwner(ctx, "operator", "", workstream, "pat"))
	ok(eng.AddOwner(ctx, "operator", "", workstream, "grace"))
	ok(eng.SetReleaseSettings(ctx, "operator", "", workstream, release))
	ok(eng.SyncBacklog(ctx, "pat", "", workstream, []flow.BacklogItem{item}))
	var id string
	eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if it.Workstream == workstream && it.Ref == item.Ref {
				id = it.ID
			}
		}
	})
	if id == "" {
		t.Fatalf("no item %s in %s", item.Ref, workstream)
	}
	ok(eng.StartPlan(ctx, "pat", "", workstream, id))
	return id
}

// rolledOutRelease leaves REL1, owned by grace, rolled out and waiting for its sign-off; its one member is owned by pat.
func rolledOutRelease(t *testing.T, eng *flow.Engine, workstream, ref string) string {
	t.Helper()
	ok, ctx := boardRequireResult(t), t.Context()
	finish := flow.ReleaseFinishRelease
	id := finishWorkstream(t, eng, workstream, flow.PartialReleaseSettings{Finish: &finish}, flow.BacklogItem{Ref: ref, Title: "Checkout totals", Owner: "pat"})
	tier := 1
	ok(eng.ProposePlan(ctx, "planner", "", id, []flow.SliceSpec{{Title: "Totals", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	ok(eng.ApprovePlan(ctx, "pat", "", id, &tier))
	ok(eng.CreatePlannedRelease(ctx, "pat", "", flow.CreateReleaseRequest{Workstream: workstream, Items: []string{id},
		ReleaseSpec: flow.ReleaseSpec{Name: "New checkout totals", Owner: "grace", Hypothesis: "Checkout conversion rises 0.2pp.", Rollout: &flow.ReleaseRollout{
			Flag: "new-checkout", OldPath: "checkout/legacy.go", Rollback: "turn the flag off",
			Steps: []flow.RolloutStep{{Audience: "everyone", HealthCheck: "error rate", Observe: "0s"}},
		}}}))
	mergeExampleSlice(t, eng, id+".1", 3)
	ok(eng.Tick(ctx))
	ok(eng.Tick(ctx))
	ok(eng.ReportRolloutStep(ctx, "operator", "", "REL1", flow.RolloutReport{Step: 1, Outcome: "passed", Summary: "healthy", Evidence: "https://example.com/r/1"}))
	eng.View(func(s *flow.State) {
		if r := s.PlannedReleases["REL1"]; r == nil || r.Status != flow.PlannedReleaseRolledOut {
			t.Fatalf("REL1 is not waiting for its sign-off: %+v", r)
		}
	})
	return id
}

// deployingItem leaves an item owned by pat merged and deploying, in no release.
func deployingItem(t *testing.T, eng *flow.Engine, workstream, ref string) string {
	t.Helper()
	ok, ctx := boardRequireResult(t), t.Context()
	id := finishWorkstream(t, eng, workstream, flow.PartialReleaseSettings{Deploy: new(true)},
		flow.BacklogItem{Ref: ref, Title: "Example work", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app", Approvers: []string{"rev"}}}})
	ok(eng.ApprovePlan(ctx, "pat", "", id, nil))
	mergeExampleSlice(t, eng, id+".1", 1)
	return id
}

func claimDeploy(t *testing.T, eng *flow.Engine, workstream string) (string, flow.RunGrant) {
	t.Helper()
	claim, err := eng.ClaimDeploy(t.Context(), "pat", "", flow.DeployClaimRequest{Runner: "watcher", Workstream: workstream})
	if err != nil {
		t.Fatal(err)
	}
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, err := eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	return run.RunID, grant
}

// manualDeploy leaves an item owned by pat deploying, with a deploy watcher's verdict that a person runs the deploy.
func manualDeploy(t *testing.T, eng *flow.Engine, workstream, ref string) string {
	t.Helper()
	id := deployingItem(t, eng, workstream, ref)
	run, grant := claimDeploy(t, eng, workstream)
	boardRequireResult(t)(eng.ReportDeploy(flow.WithRunGrant(t.Context(), grant), "pat", "", run, flow.DeployResult{Verdict: flow.VerdictNeedsPerson, Ask: "Run the database migration by hand"}, false))
	eng.View(func(s *flow.State) {
		if it := s.Items[id]; it.Status != flow.ItemDeploying || it.Deploy == nil || it.Deploy.Status.State != "needs-person" {
			t.Fatalf("%s is not waiting on a person to deploy: %+v", id, it)
		}
	})
	return id
}

func TestBoardSessionSignsOffRelease(t *testing.T) {
	f := newBoardFixture(t, false)
	rolledOutRelease(t, f.eng, "default", "EX-1")
	request := f.marked("/v1/releases/REL1/signoff")
	request.body = `{"note":"looks good"}`
	seq := f.eng.LastSeq()

	refused := request
	refused.cookies = []*http.Cookie{f.signIn("pat", "pat-sub", time.Hour)}
	response := f.request(refused)
	response.check(t, 403)
	if f.eng.LastSeq() != seq {
		t.Fatal("refused sign-off appended events")
	}
	if message := boardDecode[map[string]string](t, response)["message"]; message != "only release owner grace or an instance operator can do this for release REL1" {
		t.Fatalf("refusal message = %q", message)
	}

	request.cookies = []*http.Cookie{f.signIn("grace", "grace-sub", time.Hour)}
	response = f.request(request)
	response.check(t, 200)
	signed := false
	for _, event := range boardDecode[flow.Result](t, response).Events {
		if event.Type == flow.EvPlannedReleaseSignedOff {
			signed = event.Actor == "grace" && event.Auth != nil && event.Auth.Subject == "grace-sub"
		}
	}
	if !signed {
		t.Fatal("sign-off not recorded as the signed-in person")
	}
	f.eng.View(func(s *flow.State) {
		if r := s.PlannedReleases["REL1"]; r.Status != flow.PlannedReleaseDone || r.SignedOffBy != "grace" || r.SignoffNote != "looks good" || s.Items["I1"].Status != flow.ItemDone {
			t.Fatalf("release %+v, item %s", r, s.Items["I1"].Status)
		}
	})
}

func TestBoardSessionRecordsManualDeploy(t *testing.T) {
	f := newBoardFixture(t, false)
	manualDeploy(t, f.eng, "default", "EX-1")
	request := f.marked("/v1/items/I1/deploy-done")
	request.body = `{"link":"https://example.com/deploys/7"}`
	seq := f.eng.LastSeq()

	refused := request
	refused.cookies = []*http.Cookie{f.signIn("grace", "grace-sub", time.Hour)}
	response := f.request(refused)
	response.check(t, 403)
	if f.eng.LastSeq() != seq {
		t.Fatal("refused deploy record appended events")
	}
	if message := boardDecode[map[string]string](t, response)["message"]; message != "only the item owner, named approver or an instance operator can record a deploy of I1" {
		t.Fatalf("refusal message = %q", message)
	}

	request.cookies = []*http.Cookie{f.signIn("pat", "pat-sub", time.Hour)}
	response = f.request(request)
	response.check(t, 200)
	recorded := false
	for _, event := range boardDecode[flow.Result](t, response).Events {
		if event.Type == flow.EvDeployRecorded {
			recorded = event.Actor == "pat" && event.Auth != nil && event.Auth.Subject == "pat-sub"
		}
	}
	if !recorded {
		t.Fatal("deploy not recorded as the signed-in person")
	}
	f.eng.View(func(s *flow.State) {
		if it := s.Items["I1"]; it.Status != flow.ItemDone {
			t.Fatalf("I1 is %s after its deploy was recorded", it.Status)
		}
	})
}
