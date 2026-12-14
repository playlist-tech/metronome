package api_test

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardPagePlannedReleaseFromRealData(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	finish := flow.ReleaseFinishRelease
	ok(eng.SetReleaseSettings(ctx, "operator", "", "default", flow.PartialReleaseSettings{Finish: &finish}))
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{
		{Ref: "EX-1", Title: "Checkout totals: price breakdown", Owner: "pat"},
		{Ref: "EX-2", Title: "Checkout totals: receipts", Owner: "pat"},
	}))
	tier := 1
	for _, id := range []string{"I1", "I2"} {
		ok(eng.StartPlan(ctx, "pat", "", "", id))
		ok(eng.ProposePlan(ctx, "planner", "", id, []flow.SliceSpec{{Title: "Totals", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
		ok(eng.ApprovePlan(ctx, "pat", "", id, &tier))
	}
	ok(eng.CreatePlannedRelease(ctx, "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I1", "I2"},
		ReleaseSpec: flow.ReleaseSpec{Name: "New checkout totals", Owner: "grace", Hypothesis: "Checkout conversion rises 0.2pp.", Rollout: &flow.ReleaseRollout{
			Flag: "new-checkout", OldPath: "checkout/legacy.go", Rollback: "turn the flag off",
			Steps: []flow.RolloutStep{{Audience: "everyone", HealthCheck: "error rate", Observe: "1h"}},
		}}}))
	ok(eng.Claim(ctx, "laptop", "", "laptop", "", "I1.1"))
	ok(eng.Submit(ctx, "laptop", "", "R1", "metronome/I1.1"))
	ok(eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 3, "abc"))
	ok(eng.ChecksCompleted(ctx, "github", "", "I1.1", "abc", true))
	ok(eng.ReadyForReview(ctx, "github", "", "I1.1"))
	ok(eng.PRApproved(ctx, "github", "", "I1.1", "abc", "rev"))
	ok(eng.PRMerged(ctx, "github", "", "I1.1", ""))
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default&stages=full")
	page.waitFor(`document.querySelector('[data-stage="release"] [data-release="REL1"]')`)
	page.check(`!document.querySelector('[data-synthetic-label]')`)
	page.check(`!document.querySelector('[data-stage="release"][data-collapsed]')`)
	page.check(`(() => {
		const card = document.querySelector('[data-release="REL1"]');
		const text = card.textContent;
		return card.dataset.releaseState === 'queued' && text.includes('New checkout totals') && text.includes('1 of 2 deployed') &&
			text.includes('Planned in Refine · grace') && text.includes('Hypothesis, from EX-1: Checkout conversion rises 0.2pp.') &&
			text.includes('Starts when every member is deployed') && text.includes('EX-1') && text.includes('EX-2');
	})()`)
	page.check(`document.querySelector('[data-stage="deploy"] [data-release-tag="REL1"]')?.textContent === 'Release · New checkout totals'`)
	page.check(`[...document.querySelectorAll('[data-release-tag="REL1"]')].length === 2`)
}

func TestBoardPageTagsOnlyTheSlicesInARelease(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Bulk archive", Owner: "pat"}}))
	tier := 1
	ok(eng.StartPlan(ctx, "pat", "", "", "I1"))
	ok(eng.ProposeRelease(ctx, "planner", "", "I1", flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Bulk archive", Owner: "grace", Hypothesis: "Admins archive in bulk."}, Slices: []int{2}}))
	ok(eng.ProposePlan(ctx, "planner", "", "I1", []flow.SliceSpec{
		{Title: "Archive API", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "Admin screen", Repo: "acme/app", Approvers: []string{"rev"}},
	}, ""))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", &tier))
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/?workstream=default&stages=full")
	page.waitFor(`document.querySelector('[data-stage="release"] [data-release="REL1"]')`)
	page.check(`[...document.querySelectorAll('[data-release-tag="REL1"]')].length === 1`)
	page.check(`[...document.querySelectorAll('[data-decorated]')].some(card => card.textContent.includes('Admin screen') && card.querySelector('[data-release-tag="REL1"]'))`)
	page.check(`![...document.querySelectorAll('[data-decorated]')].some(card => card.textContent.includes('Archive API'))`)
}
