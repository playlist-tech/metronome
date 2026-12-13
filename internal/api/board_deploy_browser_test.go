package api_test

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardPageStagesDeployShowsRealDeployStatus(t *testing.T) {
	boardBrowserPath(t)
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
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default&stages=full")
	page.waitFor(`document.querySelector('[data-stage="deploy"]:not([data-collapsed]) [data-id="I1"]')`)
	page.check(`(() => {
		const column = document.querySelector('[data-stage="deploy"]');
		return !document.querySelector('[data-synthetic-label]') && column.textContent.includes('Merged · waiting for a deploy watcher') &&
			column.textContent.includes('deploy watcher') && column.textContent.includes('Finishes when deployed') && !column.querySelector('[data-key^="mark-deployed:"]');
	})()`)
}
