package api_test

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardPageJourneyFollowsWorkstreamStages(t *testing.T) {
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	tier := 1
	ok(eng.CreateWorkstream(ctx, "pat", "", "refined", flow.PartialLimits{}))
	ok(eng.SetWorkstreamStages(ctx, "pat", "", "refined", []string{"refine", "plan", "execute", "review", "release"}, nil))
	ok(eng.SyncBacklog(ctx, "pat", "", "refined", []flow.BacklogItem{{Ref: "EX-1", Title: "Refined work", Owner: "pat", PredictedTier: &tier,
		Slices: []flow.SliceSpec{{Title: "Change", Repo: "acme/app", Approvers: []string{"rev"}}}}}))
	claimed, err := eng.ClaimRefine(ctx, "pat", "", flow.RefineClaimRequest{Runner: "refiner", Workstream: "refined", Item: "I1"})
	ok(claimed, err)
	claim, _ := flow.RefineClaimFrom(claimed)
	ok(eng.DecideRefine(ctx, "pat", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Change works"}, Owner: "pat", Tier: &tier}, false))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", &tier))
	svc := api.NewService()
	svc.Ready(eng, storage)
	page := openBoardBrowser(t, svc)
	page.open("/items/I1?workstream=refined")
	page.waitFor(`Boolean(document.querySelector('[data-key="tab:journey"]'))`)
	page.click(`[data-key="tab:journey"]`)
	page.waitFor(`document.querySelector('[data-journey-phase="refine"]')?.dataset.state === 'done'`)
	page.check(`[...document.querySelectorAll('[data-journey-phase]')].map(node => node.dataset.journeyPhase).join() === 'backlog,refine,plan,execute,review,release,done'`)
	page.check(`[...document.querySelectorAll('[data-journey-phase] h3')].map(node => node.textContent).join() === 'Backlog,Refine,Plan,Execute,Review,Release,Done'`)
	page.check(`document.querySelector('[data-journey-phase="refine"]').textContent.includes('Refine decision: go.')`)
	page.check(`document.querySelector('[data-journey-phase="release"]').dataset.state === 'pending'`)
}

func TestBoardPageJourneyFollowsBuiltInStages(t *testing.T) {
	boardBrowserPath(t)
	eng, _ := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "First", Owner: "pat"}}))
	page := openBoardBrowser(t, api.Handler(eng))
	page.open("/items/I1?workstream=default")
	page.waitFor(`Boolean(document.querySelector('[data-key="tab:journey"]'))`)
	page.click(`[data-key="tab:journey"]`)
	page.waitFor(`document.querySelector('[data-journey-phase="backlog"]')?.dataset.state === 'active'`)
	page.check(`[...document.querySelectorAll('[data-journey-phase] h3')].map(node => node.textContent).join() === 'Backlog,Refine,Plan,Execute,Test,Review,Deploy,Release,Done'`)
	page.check(`document.querySelector('[data-journey-phase="test"]').dataset.state === 'pending'`)
	page.open("/items/I1?workstream=default&off=test,deploy")
	page.waitFor(`Boolean(document.querySelector('[data-key="tab:journey"]'))`)
	page.click(`[data-key="tab:journey"]`)
	page.waitFor(`document.querySelector('[data-journey-phase="backlog"]')`)
	page.check(`[...document.querySelectorAll('[data-journey-phase]')].map(node => node.dataset.journeyPhase).join() === 'backlog,refine,plan,execute,review,release,done'`)
}
