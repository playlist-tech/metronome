package flow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

var refineStages = []string{"refine", "plan", "execute", "review", "release"}

func refineHarness(t *testing.T, limits flow.PartialLimits) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = loopTestPolicy{} })
	h.workstream("team", limits)
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", refineStages, nil))
	return h
}

func (h *harness) claimRefine(id string) flow.RefineClaim {
	h.t.Helper()
	claim, ok := flow.RefineClaimFrom(h.ok(h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team", Item: id})))
	if !ok {
		h.t.Fatal("no refine claim")
	}
	return claim
}

func TestWorkstreamWithoutRefinePlansAsToday(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	_, err := h.eng.StartRefine(ctx(), "pat", "", "team", id)
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team"})
	wantCode(t, err, flow.CodeConflict)
	got := eventTypes(h.ok(h.eng.StartPlan(ctx(), "pat", "", "team", id)).Events)
	if !slices.Equal(got, []string{flow.EvPlanStarted}) {
		t.Fatalf("plan start events = %v", got)
	}
	if it := h.item(id); it.Status != flow.ItemPlanning || it.HoldsRefine || it.Refinement != nil {
		t.Fatalf("item = %s holds refine %t", it.Status, it.HoldsRefine)
	}
	view := h.workstreamView("team")
	if view.Usage.Refine != 0 || view.Limits.Refine != 3 {
		t.Fatalf("refine limit and usage = %d/%d", view.Usage.Refine, view.Limits.Refine)
	}
}

func TestWorkstreamWithRefineRefinesBeforePlanning(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Refine: intp(1)})
	first := h.stageItem("team", "ACME-1", 1)
	second := h.stageItem("team", "ACME-2", 1)
	_, err := h.eng.StartPlan(ctx(), "pat", "", "team", first)
	wantCode(t, err, flow.CodeConflict)
	if _, err := h.eng.StartPlan(ctx(), "pat", "", "team", ""); flow.CodeOf(err) != flow.CodeNoWork {
		t.Fatalf("plan start without an item: %v", err)
	}
	if _, err := h.eng.ClaimPlan(ctx(), "planner", "", "planner", "team", ""); flow.CodeOf(err) != flow.CodeNoWork {
		t.Fatalf("plan claim: %v", err)
	}
	got := eventTypes(h.ok(h.eng.StartRefine(ctx(), "pat", "", "team", "")).Events)
	if !slices.Equal(got, []string{flow.EvRefineStarted}) {
		t.Fatalf("refine start events = %v", got)
	}
	if it := h.item(first); it.Status != flow.ItemRefining || !it.HoldsRefine {
		t.Fatalf("first item is %s holding refine %t", it.Status, it.HoldsRefine)
	}
	if usage := h.workstreamView("team").Usage; usage.Refine != 1 {
		t.Fatalf("refine usage = %d", usage.Refine)
	}
	_, err = h.eng.StartRefine(ctx(), "pat", "", "team", second)
	wantCode(t, err, flow.CodeNoCapacity)
	_, err = h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", []string{"plan", "execute", "review", "release"}, nil)
	wantCode(t, err, flow.CodeConflict)
	h.eng = h.reload()
	if it := h.item(first); it.Status != flow.ItemRefining || !it.HoldsRefine {
		t.Fatalf("after replay the item is %s", it.Status)
	}
}

func TestRefineSkipRuleSendsItemsStraightToPlanning(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", refineStages, []flow.StageSkipRule{{Stage: "refine", Label: "small"}}))
	id := h.stageItem("team", "ACME-1", 1, "small")
	_, err := h.eng.StartRefine(ctx(), "pat", "", "team", id)
	wantCode(t, err, flow.CodeConflict)
	got := eventTypes(h.ok(h.eng.StartPlan(ctx(), "pat", "", "team", id)).Events)
	if !slices.Equal(got, []string{flow.EvStageSkipped, flow.EvPlanStarted}) {
		t.Fatalf("plan start events = %v", got)
	}
}

func TestRefineDispatcherClaimsFromBacklog(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Refine: intp(1)})
	spec := flow.DefaultDispatcherSpec()
	spec.Name, spec.Command, spec.Runner, spec.Stage = "refiners", "refine-agent", "refine-runner", flow.StageRefine
	added := h.ok(h.eng.AddDispatcher(ctx(), "operator", "", "team", spec))
	ref := flow.DispatcherRef{Workstream: "team", Name: "refiners", Origin: "stored", Revision: added.Events[0].Seq}
	first := h.stageItem("team", "ACME-1", 1)
	h.stageItem("team", "ACME-2", 1)
	result := h.ok(h.eng.ClaimRefine(flow.WithDispatcher(ctx(), ref), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team"}))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineStarted, flow.EvRefineClaimed}) {
		t.Fatalf("claim events = %v", got)
	}
	claim, ok := flow.RefineClaimFrom(result)
	if !ok || claim.Stage != flow.StageRefine || claim.ItemID != first || claim.Workstream != "team" || result.RunToken == "" {
		t.Fatalf("claim = %+v token %q", claim, result.RunToken)
	}
	var run flow.Run
	h.eng.View(func(s *flow.State) { run = *s.Runs[claim.RunID] })
	if run.Stage != flow.StageRefine || run.Dispatcher == nil || *run.Dispatcher != ref || h.item(first).RefineRunID != claim.RunID {
		t.Fatalf("run = %+v", run)
	}
	_, err := h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team"})
	wantCode(t, err, flow.CodeNoCapacity)
	_, err = h.eng.ProposePlanForRun(ctx(), "refiner", "", claim.RunID, first, []flow.SliceSpec{{Title: "x", Repo: "acme/app"}})
	wantCode(t, err, flow.CodeConflict)

	h.clock.advance(h.cfg.Lease + 1)
	h.ok(h.eng.Tick(ctx()))
	if it := h.item(first); it.RefineRunID != "" || it.Status != flow.ItemRefining || !it.HoldsRefine {
		t.Fatalf("after lease expiry the item is %s run %q", it.Status, it.RefineRunID)
	}
	again := h.claimRefine(first)
	if again.RunID == claim.RunID {
		t.Fatal("expired run reused")
	}
}

func TestRefineDispatcherStageIsAccepted(t *testing.T) {
	settings := flow.DefaultDispatcherSettings()
	settings.Runner, settings.Stage = "refine-runner", flow.StageRefine
	if err := settings.Validate("5m", true); err != nil {
		t.Fatal(err)
	}
	settings.Stage = "deploy"
	if err := settings.Validate("5m", true); err == nil || !strings.Contains(err.Error(), "execute, refine, plan or release") {
		t.Fatalf("deploy stage: %v", err)
	}
}

func TestRefineGoBelowTierAcceptsAutomaticallyAndPlans(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	decision := flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Exports CSV", " Documented "}, Owner: "pat", Tier: intp(1), Reason: "small and clear"}
	result := h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, decision, false))
	got := eventTypes(result.Events)
	if !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvRefineAccepted, flow.EvPlanStarted}) {
		t.Fatalf("decide events = %v", got)
	}
	it := h.item(id)
	if it.Status != flow.ItemPlanning || !it.HoldsPlan || it.HoldsRefine || !it.Refined || it.RefineRunID != "" {
		t.Fatalf("item = %s plan %t refine %t", it.Status, it.HoldsPlan, it.HoldsRefine)
	}
	if !slices.Equal(it.Criteria, []string{"Exports CSV", "Documented"}) || it.Owner != "pat" || it.PredictedTier != 1 || it.TierDefaulted || it.CriteriaRevision != 1 {
		t.Fatalf("shape = %q %s %d", it.Criteria, it.Owner, it.PredictedTier)
	}
	if r := it.Refinement; r == nil || r.AcceptedBy != flow.RefineAutoAccepted || r.RunID != claim.RunID || r.DecidedBy != "refiner" || r.Outcome != flow.RefineGo {
		t.Fatalf("refinement = %+v", it.Refinement)
	}
	if len(it.SkippedStages) != 0 {
		t.Fatalf("skipped = %+v", it.SkippedStages)
	}
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", id, []flow.SliceSpec{{Title: "Export", Repo: "acme/app"}}, "pat"))
	h.eng = h.reload()
	if it := h.item(id); it.Status != flow.ItemPlanning || !it.Refined || it.Refinement.AcceptedBy != flow.RefineAutoAccepted {
		t.Fatalf("after replay the item is %s", it.Status)
	}
}

func TestRefineGoWaitsForAPlanSlot(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Plan: intp(0)})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(1)}, false))
	if it := h.item(id); it.Status != flow.ItemRefining || it.HoldsRefine || !it.Refined {
		t.Fatalf("item = %s holds refine %t refined %t", it.Status, it.HoldsRefine, it.Refined)
	}
	_, err := h.eng.StartPlan(ctx(), "pat", "", "team", id)
	wantCode(t, err, flow.CodeNoCapacity)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(1)}))
	plan, ok := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "planner", "team", "")))
	if !ok || plan.ItemID != id {
		t.Fatalf("plan claim = %+v", plan)
	}
	if it := h.item(id); it.Status != flow.ItemPlanning || !it.HoldsPlan || len(it.SkippedStages) != 0 {
		t.Fatalf("item = %s", it.Status)
	}
}

func TestRefineNoGoDropsTheItemWithAReason(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	_, err := h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNoGo}, false)
	wantCode(t, err, flow.CodeInvalid)
	result := h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNoGo, Reason: "duplicate of ACME-7", Tier: intp(1)}, false))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvRefineAccepted, flow.EvItemDropped}) {
		t.Fatalf("events = %v", got)
	}
	it := h.item(id)
	if it.Status != flow.ItemDropped || it.HoldsRefine || it.Finish == nil || it.Finish.How != flow.FinishDropped || it.Finish.Reason != "duplicate of ACME-7" {
		t.Fatalf("item = %s finish %+v", it.Status, it.Finish)
	}
	if usage := h.workstreamView("team").Usage; usage.Refine != 0 {
		t.Fatalf("refine usage = %d", usage.Refine)
	}
}

func TestRefineNotYetReturnsTheItemToBacklog(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	result := h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNotYet, Reason: "blocked on the billing API", Tier: intp(1)}, false))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvRefineAccepted}) {
		t.Fatalf("events = %v", got)
	}
	it := h.item(id)
	if it.Status != flow.ItemReady || it.HoldsRefine || it.Refined || it.Refinement == nil || it.Refinement.Reason != "blocked on the billing API" || it.Refinement.Outcome != flow.RefineNotYet {
		t.Fatalf("item = %s refinement %+v", it.Status, it.Refinement)
	}
	if usage := h.workstreamView("team").Usage; usage.Ready != 0 {
		t.Fatalf("ready usage = %d", usage.Ready)
	}
	_, err := h.eng.StartPlan(ctx(), "pat", "", "team", id)
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team"})
	wantCode(t, err, flow.CodeNoWork)
	_, err = h.eng.StartRefine(ctx(), "pat", "", "team", "")
	wantCode(t, err, flow.CodeNoWork)
	next := h.stageItem("team", "ACME-2", 1)
	if claim, ok := flow.RefineClaimFrom(h.ok(h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team"}))); !ok || claim.ItemID != next {
		t.Fatalf("bare claim after not_yet = %+v", claim)
	}
	h.ok(h.eng.StartRefine(ctx(), "pat", "", "team", id))
	if it := h.item(id); it.Status != flow.ItemRefining || it.Refinement != nil {
		t.Fatalf("refining again: %s %+v", it.Status, it.Refinement)
	}
}

func TestRefineNotYetFreesItsReadySlot(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Ready: intp(1)})
	intake := func(refs ...string) flow.Result {
		t.Helper()
		items := make([]flow.BacklogItem, 0, len(refs))
		for _, ref := range refs {
			items = append(items, flow.BacklogItem{Ref: ref, Title: ref, Owner: "pat", PredictedTier: intp(1)})
		}
		return h.ok(h.eng.IntakeBacklog(ctx(), "pat", "", "team", items))
	}
	intake("ACME-1")
	deferred := h.itemByRef("ACME-1")
	claim := h.claimRefine(deferred)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNotYet, Reason: "blocked on the billing API", Tier: intp(1)}, false))
	if it := h.item(deferred); it.Status != flow.ItemReady || it.Refinement == nil || it.Refinement.Reason != "blocked on the billing API" {
		t.Fatalf("deferred item = %s %+v", it.Status, it.Refinement)
	}
	if usage := h.workstreamView("team").Usage; usage.Ready != 0 {
		t.Fatalf("ready usage with only a deferred item = %d", usage.Ready)
	}
	_, err := h.eng.StartPlan(ctx(), "pat", "", "team", "")
	wantCode(t, err, flow.CodeNoWork)

	intake("ACME-1", "ACME-2")
	next := h.itemByRef("ACME-2")
	if next == "" || h.item(next).Status != flow.ItemReady {
		t.Fatal("intake added nothing while the only Ready item was deferred")
	}
	if usage := h.workstreamView("team").Usage; usage.Ready != 1 {
		t.Fatalf("ready usage = %d", usage.Ready)
	}

	intake("ACME-2", "ACME-3")
	if it := h.item(deferred); it.Status != flow.ItemShelved {
		t.Fatalf("deferred item left the source but is %s", it.Status)
	}
	if h.itemByRef("ACME-3") != "" {
		t.Fatal("shelving a deferred item made room past the Ready limit")
	}

	h.eng = h.reload()
	if usage := h.workstreamView("team").Usage; usage.Ready != 1 {
		t.Fatalf("ready usage after replay = %d", usage.Ready)
	}
	if claim, ok := flow.RefineClaimFrom(h.ok(h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team"}))); !ok || claim.ItemID != next {
		t.Fatalf("bare claim = %+v", claim)
	}
}

func TestRefineDefaultedTierGatesOnTheDefault(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	h.ok(h.eng.SetRefineConfirmAbove(ctx(), "pat", "", "team", 0))
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "team", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
	id := h.itemByRef("ACME-1")
	if it := h.item(id); !it.TierDefaulted || it.PredictedTier != 1 {
		t.Fatalf("item tier %d defaulted %t", it.PredictedTier, it.TierDefaulted)
	}
	claim := h.claimRefine(id)
	result := h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(0)}, false))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvFlagRaised}) {
		t.Fatalf("tier 0 on a defaulted item under confirm-above 0: %v", got)
	}
	var question string
	ask := h.item(id).Refinement.Ask
	h.eng.View(func(s *flow.State) { question = s.Flags[ask].Question })
	if !strings.Contains(question, "lowering the item's defaulted tier 1 to 0") {
		t.Fatalf("question = %q", question)
	}

	h.ok(h.eng.SetRefineConfirmAbove(ctx(), "pat", "", "team", 1))
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "team", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}, {Ref: "ACME-2", Title: "Import", Owner: "pat"}, {Ref: "ACME-3", Title: "Search", Owner: "pat"}}))
	other := h.itemByRef("ACME-2")
	claim = h.claimRefine(other)
	result = h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(0)}, false))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvFlagRaised}) {
		t.Fatalf("tier 0 on a defaulted item under confirm-above 1: %v", got)
	}
	if it := h.item(other); it.Status != flow.ItemRefining || !it.Refinement.Pending() || it.PredictedTier != 1 || !it.TierDefaulted {
		t.Fatalf("defaulted item lowered without a person = %s tier %d defaulted %t", it.Status, it.PredictedTier, it.TierDefaulted)
	}
	h.ok(h.eng.AcceptRefine(ctx(), "pat", "", other))
	if it := h.item(other); it.Status != flow.ItemPlanning || it.Refinement.AcceptedBy != "pat" || it.PredictedTier != 0 || it.TierDefaulted {
		t.Fatalf("after accept = %s tier %d defaulted %t", it.Status, it.PredictedTier, it.TierDefaulted)
	}

	third := h.itemByRef("ACME-3")
	claim = h.claimRefine(third)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(1)}, false))
	if it := h.item(third); it.Status != flow.ItemPlanning || it.Refinement.AcceptedBy != flow.RefineAutoAccepted || it.PredictedTier != 1 || it.TierDefaulted {
		t.Fatalf("defaulted item confirmed at its default = %s tier %d", it.Status, it.PredictedTier)
	}
}

func TestRefineAboveTierWaitsForAPerson(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	decision := flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(2)}
	result := h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, decision, false))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvFlagRaised}) {
		t.Fatalf("events = %v", got)
	}
	it := h.item(id)
	if it.Status != flow.ItemRefining || !it.HoldsRefine || !it.Refinement.Pending() || it.Refinement.Ask == "" {
		t.Fatalf("item = %s refinement %+v", it.Status, it.Refinement)
	}
	var question string
	h.eng.View(func(s *flow.State) { question = s.Flags[it.Refinement.Ask].Question })
	if !strings.Contains(question, "tier 2") || !strings.Contains(question, `"Agreed"`) {
		t.Fatalf("question = %q", question)
	}
	_, err := h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team", Item: id})
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.AcceptRefine(ctx(), "stranger", "", id)
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.ResolveFlag(ctx(), "pat", "", it.Refinement.Ask, "looks fine")
	wantCode(t, err, flow.CodeInvalid)
	h.clock.advance(h.cfg.AskTimeout + 1)
	h.ok(h.eng.Tick(ctx()))
	h.eng.View(func(s *flow.State) {
		if f := s.Flags[it.Refinement.Ask]; f.Closed || f.Ask != flow.AskVerify {
			t.Fatalf("refine ask after its timeout = %+v", f)
		}
	})
	if it := h.item(id); it.Status != flow.ItemRefining || !it.HoldsRefine || !it.Refinement.Pending() {
		t.Fatalf("after the ask timeout the item is %s", it.Status)
	}

	h.ok(h.eng.SendBackRefine(ctx(), "pat", "", id, "split the export from the import"))
	if it := h.item(id); it.Status != flow.ItemRefining || !it.HoldsRefine || it.Refinement != nil {
		t.Fatalf("after send-back the item is %s %+v", it.Status, it.Refinement)
	}
	again := h.claimRefine(id)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", again.RunID, decision, false))
	ask := h.item(id).Refinement.Ask
	answered := h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask, "agreed"))
	if got := eventTypes(answered.Events); !slices.Equal(got, []string{flow.EvFlagResolved, flow.EvRefineAccepted, flow.EvPlanStarted}) {
		t.Fatalf("answer events = %v", got)
	}
	if it := h.item(id); it.Status != flow.ItemPlanning || it.Refinement.AcceptedBy != "pat" || it.PredictedTier != 2 {
		t.Fatalf("item = %s accepted by %q", it.Status, it.Refinement.AcceptedBy)
	}
}

func TestRefineConfirmTierIsConfigurable(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	if got := h.workstreamView("team").RefineConfirm; got != flow.DefaultRefineConfirmAbove {
		t.Fatalf("default = %d", got)
	}
	_, err := h.eng.SetRefineConfirmAbove(ctx(), "pat", "", "team", 4)
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.SetRefineConfirmAbove(ctx(), "pat", "", "team", 2))
	h.eng = h.reload()
	if got := h.workstreamView("team").RefineConfirm; got != 2 {
		t.Fatalf("after replay = %d", got)
	}
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(2)}, false))
	if it := h.item(id); it.Status != flow.ItemPlanning || it.Refinement.AcceptedBy != flow.RefineAutoAccepted {
		t.Fatalf("tier 2 under confirm-above 2: %s", it.Status)
	}
	h.ok(h.eng.SetRefineConfirmAbove(ctx(), "pat", "", "team", -1))
	other := h.stageItem("team", "ACME-2", 0)
	claim = h.claimRefine(other)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNotYet, Reason: "later", Tier: intp(0)}, false))
	if it := h.item(other); it.Status != flow.ItemRefining || !it.Refinement.Pending() {
		t.Fatalf("tier 0 under confirm-above -1: %s", it.Status)
	}
	h.ok(h.eng.AcceptRefine(ctx(), "pat", "", other))
	if it := h.item(other); it.Status != flow.ItemReady {
		t.Fatalf("after accept: %s", it.Status)
	}
}

func TestRefineDecisionValidation(t *testing.T) {
	for _, bad := range []flow.RefineDecision{
		{Outcome: "maybe", Reason: "x"},
		{Outcome: flow.RefineGo, Owner: "pat", Tier: intp(1)},
		{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Tier: intp(1)},
		{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat"},
		{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(4)},
		{Outcome: flow.RefineGo, Criteria: []string{" "}, Owner: "pat", Tier: intp(1)},
		{Outcome: flow.RefineNotYet},
		{Outcome: flow.RefineNoGo, Reason: "two\nlines"},
		{Outcome: flow.RefineNoGo, Reason: "x", Evidence: []string{"not a url"}},
	} {
		if _, err := bad.Normalise(); flow.CodeOf(err) != flow.CodeInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestRefineRunsCannotSubmitOrApprove(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	_, err := h.eng.Submit(ctx(), "refiner", "", claim.RunID, "metronome/x")
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.FlagRun(ctx(), "refiner", "", claim.RunID, flow.AskApprove, "ok?", "")
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.FlagRun(ctx(), "refiner", "", claim.RunID, flow.AskAnswer, "Which export columns?", ""))
	if it := h.item(id); it.RefineRunID != "" || it.Status != flow.ItemRefining {
		t.Fatalf("after flag: %s %q", it.Status, it.RefineRunID)
	}
	_, err = h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "team", Item: id})
	wantCode(t, err, flow.CodeConflict)
}

func TestRefineGatesOnTheStoredTier(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	high := h.stageItem("team", "ACME-1", 3)
	claim := h.claimRefine(high)
	result := h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNoGo, Reason: "duplicate", Tier: intp(0)}, false))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvFlagRaised}) {
		t.Fatalf("tier 0 reported on a tier 3 item: %v", got)
	}
	if it := h.item(high); it.Status != flow.ItemRefining || !it.Refinement.Pending() || it.PredictedTier != 3 {
		t.Fatalf("item = %s tier %d", it.Status, it.PredictedTier)
	}

	low := h.stageItem("team", "ACME-2", 1)
	claim = h.claimRefine(low)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(0)}, false))
	it := h.item(low)
	if it.Status != flow.ItemRefining || !it.Refinement.Pending() || it.PredictedTier != 1 {
		t.Fatalf("lowered tier = %s tier %d", it.Status, it.PredictedTier)
	}
	var question string
	h.eng.View(func(s *flow.State) { question = s.Flags[it.Refinement.Ask].Question })
	if !strings.Contains(question, "lowering the item's tier 1 to 0") {
		t.Fatalf("question = %q", question)
	}
	h.ok(h.eng.AcceptRefine(ctx(), "pat", "", low))
	if it := h.item(low); it.Status != flow.ItemPlanning || it.PredictedTier != 0 {
		t.Fatalf("after accept = %s tier %d", it.Status, it.PredictedTier)
	}
}

func TestRefineOwnerChangeWaitsForTheOwner(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "team", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "kim", PredictedTier: intp(1)}}))
	id := h.itemByRef("ACME-1")
	claim := h.claimRefine(id)
	decision := flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "sam", Tier: intp(1)}
	result := h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, decision, false))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRefineDecided, flow.EvRunClosed, flow.EvFlagRaised}) {
		t.Fatalf("owner change events = %v", got)
	}
	it := h.item(id)
	var question string
	h.eng.View(func(s *flow.State) { question = s.Flags[it.Refinement.Ask].Question })
	if it.Owner != "kim" || !strings.Contains(question, "moving ownership from kim to sam") {
		t.Fatalf("owner %s question %q", it.Owner, question)
	}
	_, err := h.eng.AcceptRefine(ctx(), "pat", "", id)
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.ResolveFlag(ctx(), "pat", "", it.Refinement.Ask, flow.RefineAgreed)
	wantCode(t, err, flow.CodeForbidden)
	h.ok(h.eng.ResolveFlag(ctx(), "kim", "", it.Refinement.Ask, flow.RefineAgreed))
	if it := h.item(id); it.Status != flow.ItemPlanning || it.Owner != "sam" || it.Refinement.AcceptedBy != "kim" {
		t.Fatalf("after accept = %s owner %s", it.Status, it.Owner)
	}
}

func TestRefineOwnerMustBeACollaboratorWithSignIn(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	h.cfg.Operators = []string{"operator"}
	h.cfg.SignIn = true
	h.eng = h.reload()
	_, err := h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "stranger", Tier: intp(1)}, false)
	wantCode(t, err, flow.CodeForbidden)
	if it := h.item(id); it.Owner != "pat" || it.RefineRunID != claim.RunID {
		t.Fatalf("item owner %s run %q", it.Owner, it.RefineRunID)
	}
}

func TestBarePlanStartTakesARefinedItem(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Plan: intp(0)})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(1)}, false))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(1)}))
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "team", ""))
	if it := h.item(id); it.Status != flow.ItemPlanning || !it.HoldsPlan || len(it.SkippedStages) != 0 {
		t.Fatalf("item = %s", it.Status)
	}
}

func TestRefineRunHoldsTheItemsAsks(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	_, err := h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: id}, flow.AskAnswer, "Which columns?", "")
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNoGo, Reason: "duplicate", Tier: intp(2)}, false))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: id}, flow.AskAnswer, "Duplicate of what?", ""))
	_, err = h.eng.AcceptRefine(ctx(), "pat", "", id)
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.ResolveFlag(ctx(), "pat", "", h.item(id).Refinement.Ask, flow.RefineAgreed)
	wantCode(t, err, flow.CodeConflict)
	if it := h.item(id); it.Status != flow.ItemRefining || !it.Refinement.Pending() {
		t.Fatalf("item = %s", it.Status)
	}
}

func TestBacklogSyncFollowsRefiningItems(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	h.ok(h.eng.StartRefine(ctx(), "pat", "", "team", id))
	sync := func(items ...flow.BacklogItem) flow.Result {
		t.Helper()
		return h.ok(h.eng.IntakeBacklog(ctx(), "pat", "", "team", items))
	}
	edited := flow.BacklogItem{Ref: "ACME-1", Title: "Export records", Owner: "pat", PredictedTier: intp(1), Criteria: []string{"Source criterion"}}
	wantEventTypes(t, sync(edited), flow.EvItemUpdated)
	if it := h.item(id); it.Status != flow.ItemRefining || it.Title != "Export records" {
		t.Fatalf("refreshed item = %s %q", it.Status, it.Title)
	}
	claim := h.claimRefine(id)
	edited.Title = "Export everything"
	if result := sync(edited); len(result.Events) != 0 || h.item(id).Title != "Export records" {
		t.Fatalf("sync during a refine run = %+v", result)
	}
	if notes := strings.Join(sync().Notes, " "); !strings.Contains(notes, "ACME-1 ("+id+", refining) is no longer in the source") {
		t.Fatal(notes)
	}
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Refined criterion"}, Owner: "pat", Tier: intp(1)}, false))
	it := h.item(id)
	if it.Status != flow.ItemPlanning || it.CriteriaRevision != 1 || !slices.Equal(it.Criteria, []string{"Refined criterion"}) {
		t.Fatalf("after go = %s rev %d %q", it.Status, it.CriteriaRevision, it.Criteria)
	}
	result := sync(edited)
	if it := h.item(id); !slices.Equal(it.Criteria, []string{"Refined criterion"}) || it.Title != "Export everything" || !strings.Contains(strings.Join(result.Notes, " "), "kept refined criteria") {
		t.Fatalf("sync after go = %q %q %v", it.Criteria, it.Title, result.Notes)
	}
	h.eng = h.reload()
	if it := h.item(id); !slices.Equal(it.Criteria, []string{"Refined criterion"}) || it.CriteriaRevision != 1 {
		t.Fatalf("after replay = %q rev %d", it.Criteria, it.CriteriaRevision)
	}
}

func TestHandoffMovesRefiningItems(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim, ok := flow.RefineClaimFrom(h.ok(h.eng.ClaimRefine(ctx(), "pat", "", flow.RefineClaimRequest{Runner: "laptop", Workstream: "team", Item: id})))
	if !ok {
		t.Fatal("no refine claim")
	}
	result := h.ok(h.eng.HandOff(ctx(), "pat", "", "laptop", "cloud", "team", "", true))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvItemHandedOff, flow.EvRunClosed}) {
		t.Fatalf("handoff events = %v", got)
	}
	it := h.item(id)
	if it.Status != flow.ItemRefining || it.Assignment == nil || it.Assignment.Runner != "cloud" || it.RefineRunID != "" {
		t.Fatalf("item = %s assignment %+v run %q", it.Status, it.Assignment, it.RefineRunID)
	}
	h.eng.View(func(s *flow.State) {
		if !s.Runs[claim.RunID].Closed {
			t.Fatal("refine run stayed open")
		}
	})
	_, err := h.eng.ClaimRefine(ctx(), "pat", "", flow.RefineClaimRequest{Runner: "laptop", Workstream: "team", Item: id})
	wantCode(t, err, flow.CodeConflict)
	if next, ok := flow.RefineClaimFrom(h.ok(h.eng.ClaimRefine(ctx(), "pat", "", flow.RefineClaimRequest{Runner: "cloud", Workstream: "team", Assigned: true}))); !ok || next.ItemID != id {
		t.Fatalf("cloud claim = %+v", next)
	}
}

func TestRefineRunHistoryCarriesAnsweredAsks(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	first := h.claimRefine(id)
	var flagID string
	for _, ev := range h.ok(h.eng.FlagRun(ctx(), "refiner", "", first.RunID, flow.AskAnswer, "Which export columns?", "")).Events {
		if ev.Type == flow.EvFlagRaised {
			h.eng.View(func(s *flow.State) {
				for _, f := range s.Flags {
					if !f.Closed && f.Subject.ID == id {
						flagID = f.ID
					}
				}
			})
		}
	}
	if flagID == "" {
		t.Fatal("no ask raised")
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flagID, "Name and email"))
	second := h.claimRefine(id)
	var history flow.RefineHistory
	h.eng.View(func(s *flow.State) { history, _ = s.RefineHistoryOf(second.RunID) })
	if history.PreviousRun != first.RunID || history.SentBack != nil || len(history.Asks) != 1 {
		t.Fatalf("history = %+v", history)
	}
	if ask := history.Asks[0]; ask.ID != flagID || ask.Question != "Which export columns?" || ask.Answer != "Name and email" || ask.AnsweredBy != "pat" {
		t.Fatalf("ask = %+v", ask)
	}
	h.eng = h.reload()
	h.eng.View(func(s *flow.State) { history, _ = s.RefineHistoryOf(second.RunID) })
	if history.PreviousRun != first.RunID || len(history.Asks) != 1 || history.Asks[0].Answer != "Name and email" {
		t.Fatalf("history after replay = %+v", history)
	}
}

func TestRefineSendBackReasonReachesTheNextRun(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	first := h.claimRefine(id)
	decision := flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Exports CSV"}, Owner: "pat", Tier: intp(2), Reason: "needs a migration"}
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", first.RunID, decision, false))
	h.ok(h.eng.SendBackRefine(ctx(), "pat", "", id, "split the migration out first"))
	second := h.claimRefine(id)
	check := func(label string) {
		t.Helper()
		var history flow.RefineHistory
		h.eng.View(func(s *flow.State) { history, _ = s.RefineHistoryOf(second.RunID) })
		sent := history.SentBack
		if history.PreviousRun != first.RunID || sent == nil || sent.Reason != "split the migration out first" || sent.By != "pat" {
			t.Fatalf("%s: history = %+v", label, history)
		}
		if sent.Decision.Outcome != flow.RefineGo || sent.Decision.Reason != "needs a migration" || !slices.Equal(sent.Decision.Criteria, []string{"Exports CSV"}) || *sent.Decision.Tier != 2 {
			t.Fatalf("%s: sent-back decision = %+v", label, sent.Decision)
		}
	}
	check("live")
	h.eng = h.reload()
	check("after replay")

	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", second.RunID, flow.RefineDecision{Outcome: flow.RefineNotYet, Reason: "wait for the migration", Tier: intp(1)}, false))
	h.ok(h.eng.StartRefine(ctx(), "pat", "", "team", id))
	third := h.claimRefine(id)
	var history flow.RefineHistory
	h.eng.View(func(s *flow.State) { history, _ = s.RefineHistoryOf(third.RunID) })
	if history.SentBack != nil || history.PreviousRun != second.RunID {
		t.Fatalf("a decided send-back is carried again: %+v", history)
	}
}

func TestDropRefineDropsARefiningItem(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Plan: intp(0)})
	claimed := h.stageItem("team", "ACME-1", 1)
	refined := h.stageItem("team", "ACME-2", 1)
	ready := h.stageItem("team", "ACME-3", 1)
	claim := h.claimRefine(claimed)
	other := h.claimRefine(refined)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", other.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(1)}, false))
	if it := h.item(refined); it.Status != flow.ItemRefining || !it.Refined {
		t.Fatalf("refined item = %s", it.Status)
	}

	_, err := h.eng.DropRefine(ctx(), "pat", "", ready, "")
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.DropRefine(ctx(), "pat", "", claimed, "two\nlines")
	wantCode(t, err, flow.CodeInvalid)

	result := h.ok(h.eng.DropRefine(ctx(), "pat", "", claimed, "out of scope"))
	if got := eventTypes(result.Events); !slices.Equal(got, []string{flow.EvRunClosed, flow.EvItemDropped}) {
		t.Fatalf("drop with a run = %v", got)
	}
	if it := h.item(claimed); it.Status != flow.ItemDropped || it.HoldsRefine || it.RefineRunID != "" || it.Finish == nil || it.Finish.Reason != "out of scope" {
		t.Fatalf("dropped item = %s finish %+v", it.Status, it.Finish)
	}
	h.eng.View(func(s *flow.State) {
		if run := s.Runs[claim.RunID]; !run.Closed || run.ClosedReason != flow.CloseSuperseded {
			t.Fatalf("refine run closed %t as %q", run.Closed, run.ClosedReason)
		}
	})
	if got := eventTypes(h.ok(h.eng.DropRefine(ctx(), "pat", "", refined, "")).Events); !slices.Equal(got, []string{flow.EvItemDropped}) {
		t.Fatalf("drop of a refined item = %v", got)
	}
	if usage := h.workstreamView("team").Usage; usage.Refine != 0 {
		t.Fatalf("refine usage = %d", usage.Refine)
	}
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", []string{"plan", "execute", "review", "release"}, nil))
	h.eng = h.reload()
	if h.item(claimed).Status != flow.ItemDropped || h.item(refined).Status != flow.ItemDropped {
		t.Fatal("drops did not replay")
	}
}

func TestDeferredItemsCountAsReadyOnceRefineIsOff(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Ready: intp(1)})
	intake := func(refs ...string) {
		t.Helper()
		items := make([]flow.BacklogItem, 0, len(refs))
		for _, ref := range refs {
			items = append(items, flow.BacklogItem{Ref: ref, Title: ref, Owner: "pat", PredictedTier: intp(1)})
		}
		h.ok(h.eng.IntakeBacklog(ctx(), "pat", "", "team", items))
	}
	intake("ACME-1")
	deferred := h.itemByRef("ACME-1")
	claim := h.claimRefine(deferred)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineNotYet, Reason: "later", Tier: intp(1)}, false))
	if usage := h.workstreamView("team").Usage; usage.Ready != 0 {
		t.Fatalf("ready usage with Refine on = %d", usage.Ready)
	}
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", []string{"plan", "execute", "review", "release"}, nil))
	if usage := h.workstreamView("team").Usage; usage.Ready != 1 {
		t.Fatalf("ready usage with Refine off = %d", usage.Ready)
	}
	intake("ACME-1", "ACME-2")
	if h.itemByRef("ACME-2") != "" {
		t.Fatal("intake filled Ready past its limit around a no-longer-deferred item")
	}
	h.eng = h.reload()
	if usage := h.workstreamView("team").Usage; usage.Ready != 1 {
		t.Fatalf("ready usage after replay = %d", usage.Ready)
	}
	plan, ok := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "planner", "team", "")))
	if !ok || plan.ItemID != deferred {
		t.Fatalf("plan claim = %+v", plan)
	}
}

func TestRefineOwnerWithoutARoleIsRefusedNamingTheOwnerAndChangesNothing(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	claim := h.claimRefine(id)
	h.cfg.Operators = []string{"refiner"}
	h.cfg.SignIn = true
	h.eng = h.reload()
	before := h.item(id)
	logBefore, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}

	_, err = h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Exports CSV"}, Owner: "stranger", Tier: intp(1)}, false)
	wantCode(t, err, flow.CodeForbidden)
	if !strings.Contains(err.Error(), `"stranger"`) || !strings.Contains(err.Error(), "collaborator, owner or operator role") {
		t.Fatalf("refusal = %v", err)
	}

	after := h.item(id)
	if after.Owner != before.Owner || !slices.Equal(after.Criteria, before.Criteria) || after.PredictedTier != before.PredictedTier || after.Status != before.Status || after.Refinement != nil {
		t.Fatalf("item changed by the refused decision: before %+v after %+v", before, after)
	}
	logAfter, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(logAfter) != len(logBefore) {
		t.Fatalf("the refused decision wrote %d events", len(logAfter)-len(logBefore))
	}
	for _, ev := range logAfter {
		if ev.Type == flow.EvRefineDecided {
			t.Fatalf("refused decision recorded %s", ev.Type)
		}
	}
}

func TestRefineHistoryCarriesTheRecordedRefusalAcrossReplay(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	id := h.stageItem("team", "ACME-1", 1)
	first := h.claimRefine(id)
	reason := `refused refine decision: new item owner "stranger" requires a workstream collaborator, owner or operator role`
	h.ok(h.eng.ReleaseRunGivingUp(ctx(), "refiner", "", first.RunID, false, false, flow.GiveUp{Reason: reason}))
	second := h.claimRefine(id)

	check := func(label string) {
		var history flow.RefineHistory
		h.eng.View(func(s *flow.State) { history, _ = s.RefineHistoryOf(second.RunID) })
		if history.PreviousRun != first.RunID || history.GiveUpReason != reason || history.ActNext != flow.ActNextRunner {
			t.Fatalf("history %s = %+v", label, history)
		}
	}
	check("before replay")
	h.eng = h.reload()
	check("after replay")
}
