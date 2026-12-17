package api_test

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func mergedDeployBoard(t *testing.T) (*flow.Engine, *api.Service) {
	t.Helper()
	eng, storage := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SetReleaseSettings(ctx, "operator", "", "default", flow.PartialReleaseSettings{Deploy: new(true)}))
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat",
		Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app", Approvers: []string{"rev"}}}}}))
	ok(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	ok(eng.Claim(ctx, "runner", "", "runner", "", "I1.1"))
	ok(eng.Submit(ctx, "runner", "", "R1", "branch-I1"))
	ok(eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 1, "branch-I1"))
	ok(eng.ChecksCompleted(ctx, "github", "", "I1.1", "branch-I1", true))
	ok(eng.ReadyForReview(ctx, "github", "", "I1.1"))
	ok(eng.PRApproved(ctx, "github", "", "I1.1", "branch-I1", "rev"))
	ok(eng.PRMerged(ctx, "github", "", "I1.1", "rev"))
	svc := api.NewService()
	svc.Ready(eng, storage)
	return eng, svc
}

func TestBoardPageStagesDeployShowsRealDeployStatus(t *testing.T) {
	boardBrowserPath(t)
	_, svc := mergedDeployBoard(t)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-stage="deploy"]:not([data-collapsed]) [data-id="I1"]')`)
	page.check(`(() => {
		const column = document.querySelector('[data-stage="deploy"]');
		return !document.querySelector('[data-synthetic-label]') && column.textContent.includes('Merged · waiting for a deploy watcher') &&
			column.textContent.includes('deploy watcher') && column.textContent.includes('Finishes when deployed') && !column.querySelector('[data-key^="mark-deployed:"]');
	})()`)
}

func TestBoardPageStagesDeployOffersNoBoardRecordForRealItems(t *testing.T) {
	boardBrowserPath(t)
	eng, svc := mergedDeployBoard(t)
	ok, ctx := boardRequireResult(t), t.Context()
	claim, err := eng.ClaimDeploy(ctx, "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	if err != nil {
		t.Fatal(err)
	}
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, err := eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	ok(eng.ReportDeploy(flow.WithRunGrant(ctx, grant), "pat", "", run.RunID, flow.DeployResult{Verdict: flow.VerdictNeedsPerson, Ask: "Run the database migration by hand"}, false))
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default")
	page.waitFor(`document.querySelector('[data-stage="deploy"]:not([data-collapsed]) [data-id="I1"]')`)
	page.check(`(() => {
		const column = document.querySelector('[data-stage="deploy"]');
		return !document.querySelector('[data-synthetic-label]') && column.textContent.includes('Run the database migration by hand') &&
			!column.querySelector('[data-key^="mark-deployed:"]');
	})()`)
}

func TestBoardPageStagesDeployShowsWaitingApartFromFailed(t *testing.T) {
	boardBrowserPath(t)
	for _, verdict := range []flow.AdapterVerdict{flow.VerdictWaiting, flow.VerdictFailed} {
		t.Run(string(verdict), func(t *testing.T) {
			eng, svc := mergedDeployBoard(t)
			ok, ctx := boardRequireResult(t), t.Context()
			claim, err := eng.ClaimDeploy(ctx, "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
			if err != nil {
				t.Fatal(err)
			}
			run, _, _ := flow.DeployClaimFrom(claim)
			grant, err := eng.RunGrant(claim.RunToken)
			if err != nil {
				t.Fatal(err)
			}
			result := flow.DeployResult{Verdict: verdict, Summary: "Production deploy waits for an approval"}
			if verdict == flow.VerdictWaiting {
				result.Wake = &flow.WakeCondition{After: "30m"}
			}
			ok(eng.ReportDeploy(flow.WithRunGrant(ctx, grant), "pat", "", run.RunID, result, false))
			want, other, line := flow.StageWaiting, flow.StageFailed, ` && status.textContent.includes('Waiting until') && status.textContent.includes('Production deploy waits for an approval')`
			if verdict == flow.VerdictFailed {
				want, other, line = flow.StageFailed, flow.StageWaiting, ""
			}
			page := openBoardBrowser(t, svc)
			page.open("/?workstream=default")
			page.waitFor(`document.querySelector('[data-stage="deploy"]:not([data-collapsed]) [data-id="I1"]')`)
			page.check(`(() => {
				const column = document.querySelector('[data-stage="deploy"]');
				const status = column.querySelector('[data-stage-status="` + want + `"]');
				return status && status.textContent.startsWith('` + want + `') && !column.querySelector('[data-stage-status="` + other + `"]')` + line + `;
			})()`)
		})
	}
}
