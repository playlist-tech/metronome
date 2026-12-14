package api_test

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func boardStagePresetsPage(t *testing.T) *boardBrowser {
	t.Helper()
	boardBrowserPath(t)
	eng, storage := boardEngine(t)
	ok, ctx := boardRequireResult(t), t.Context()
	tier := 1
	ok(eng.CreateWorkstream(ctx, "pat", "", "full", flow.PartialLimits{}))
	ok(eng.CreateWorkstream(ctx, "pat", "", "lean", flow.PartialLimits{}))
	ok(eng.SetWorkstreamStages(ctx, "pat", "", "full", []string{"refine", "plan", "execute", "test", "review", "deploy", "release"}, []flow.StageSkipRule{{Stage: "test", MaxTier: &tier}}))
	ok(eng.SetWorkstreamStages(ctx, "pat", "", "lean", []string{"plan", "execute", "review"}, nil))
	ok(eng.SyncBacklog(ctx, "pat", "", "full", []flow.BacklogItem{{Ref: "EX-1", Title: "Small change", Owner: "pat", PredictedTier: &tier,
		Slices: []flow.SliceSpec{{Title: "Change", Repo: "acme/app", Approvers: []string{"rev"}}}}}))
	claimed, err := eng.ClaimRefine(ctx, "pat", "", flow.RefineClaimRequest{Runner: "refiner", Workstream: "full", Item: "I1"})
	ok(claimed, err)
	claim, _ := flow.RefineClaimFrom(claimed)
	ok(eng.DecideRefine(ctx, "pat", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Small change works"}, Owner: "pat", Tier: &tier}, false))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", &tier))
	ok(eng.SyncBacklog(ctx, "pat", "", "lean", []flow.BacklogItem{{Ref: "EX-2", Title: "Lean work", Owner: "pat"}}))
	svc := api.NewService()
	svc.Ready(eng, storage)
	return openBoardBrowser(t, svc)
}

func TestBoardPageStagePresetsFullBoard(t *testing.T) {
	page := boardStagePresetsPage(t)
	page.open("/?workstream=lean&stages=full&off=plan")
	page.waitFor(`document.querySelector('[data-stage="done"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'backlog,plan,execute,review,done'`)
	page.check(`document.querySelector('[data-stages-off]')?.textContent === "This workstream's preset turns off Refine, Test, Deploy, Release."`)
	page.open("/?workstream=full&stages=full&off=test")
	page.waitFor(`document.querySelector('[data-stage="done"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'backlog,refine,plan,execute,test,review,deploy,release,done' && !document.querySelector('[data-stages-off]')`)
}

func TestBoardPageStagePresetsDefaultBoard(t *testing.T) {
	page := boardStagePresetsPage(t)
	page.open("/?workstream=lean")
	page.waitFor(`document.querySelector('[data-stage="backlog"] [data-id="I2"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'backlog,plan,execute,review,done'`)
	page.check(`document.querySelector('[data-key="view:done"]') && !document.querySelector('[data-synthetic-label]')`)
	page.open("/?workstream=full")
	page.waitFor(`document.querySelector('[data-stage="execute"] [data-card="I1"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'backlog,refine,plan,execute,test,review,deploy,release,done'`)
}

func TestBoardPageStagePresetsFiveColumnSetting(t *testing.T) {
	page := boardStagePresetsPage(t)
	page.open("/?workstream=lean&stages=five")
	page.waitFor(`document.querySelector('#columns [data-stage="ready"] [data-id="I2"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'ready,plan,execute,review'`)
	page.check(`!document.querySelector('[data-key="view:done"]') && new URL(document.querySelector('[data-key="view:flow"]').href).searchParams.get('stages') === 'five'`)
	page.open("/?workstream=full&stages=five")
	page.waitFor(`document.querySelector('#columns [data-stage="execute"] [data-card="I1"]')`)
	page.check(`[...document.querySelectorAll('[data-stage]')].map(node => node.dataset.stage).join() === 'ready,plan,execute,review,release'`)
}

func TestBoardPageStagePresetsTimelineShowsSkip(t *testing.T) {
	page := boardStagePresetsPage(t)
	page.open("/items/I1?workstream=full")
	page.waitFor(`document.querySelector('[data-history]')?.textContent.includes('EX-1 “Small change” skipped Test by the workstream rule: test when tier at most 1')`)
}
