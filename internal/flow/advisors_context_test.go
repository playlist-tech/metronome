package flow_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) onlyAsk() flow.AdvisorAsk {
	h.t.Helper()
	batch := h.advisorBatch()
	if len(batch.Asks) != 1 {
		h.t.Fatalf("want one ask, got %v", batchFlags(batch))
	}
	return batch.Asks[0]
}

func partData[T any](t *testing.T, ask flow.AdvisorAsk, id string) T {
	t.Helper()
	part := advisorPart(t, ask, id)
	var value T
	if part.Missing || part.Truncated {
		t.Fatalf("ask %s part %s is not present whole: %+v", ask.FlagID, id, part)
	}
	if err := json.Unmarshal(part.Data, &value); err != nil {
		t.Fatalf("part %s: %v", id, err)
	}
	return value
}

func refFor(ask flow.AdvisorAsk, kind string) (flow.AdvisorRef, bool) {
	for _, ref := range ask.Refs {
		if ref.Kind == kind {
			return ref, true
		}
	}
	return flow.AdvisorRef{}, false
}

type ruleEntry struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Scope string `json:"scope"`
}

func TestAdvisorRulesPartCarriesSharedRulesGrantedByTheRaise(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(1)
	h.ok(h.eng.AddRule(ruleAuth("owner"), "owner", "", "default", flow.RuleSpec{Trigger: flow.EvFlagRaised}))
	h.ok(h.eng.AddRule(ruleAuth("sam"), "sam", "", "default", flow.RuleSpec{Trigger: flow.EvItemDone, ApproverOnly: true}))
	h.ok(h.eng.ShareRule(ruleAuth("sam"), "sam", "", "default", "N2"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))

	// N1 is not shared and N2 is approver-only for someone who does not approve I1, so the workstream has no rule
	// for this ask and the part is missing.
	first := h.onlyAsk()
	if part := advisorPart(t, first, flow.AdvisorPartRules); !part.Missing {
		t.Fatalf("rules with none shared and scoped to the ask: %+v", part)
	}

	h.ok(h.eng.ShareRule(ruleAuth("owner"), "owner", "", "default", "N1"))
	shared := h.onlyAsk()
	if shared.Token == first.Token {
		t.Fatal("sharing a rule granted before the raise did not change the token")
	}
	rules := partData[[]ruleEntry](t, shared, flow.AdvisorPartRules)
	if len(rules) != 1 || rules[0].ID != "N1" || rules[0].Scope != flow.AdvisorRuleScopeWorkstream || rules[0].Text == "" {
		t.Fatalf("rules = %+v", rules)
	}

	// A rule added after the ask was raised is not part of its basis.
	h.ok(h.eng.AddRule(ruleAuth("owner"), "owner", "", "default", flow.RuleSpec{Trigger: flow.EvPRReadyForReview}))
	h.ok(h.eng.ShareRule(ruleAuth("owner"), "owner", "", "default", "N3"))
	if later := h.onlyAsk(); later.Token != shared.Token {
		t.Fatal("a rule added after the raise changed the token")
	}
}

func TestAdvisorTokenCoversPRChecksAndRelations(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which rollout order?", "pat"))

	green := h.onlyAsk()
	if ref, ok := refFor(green, "pull_request"); !ok || ref.State != flow.AdvisorPROpen || ref.Checks != flow.AdvisorChecksSuccess || ref.HeadSHA != "sha-"+id {
		t.Fatalf("green pull request ref: %+v", ref)
	}
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-"+id, false))
	red := h.onlyAsk()
	if ref, _ := refFor(red, "pull_request"); ref.Checks != flow.AdvisorChecksFailure {
		t.Fatalf("red pull request ref: %+v", ref)
	}
	if red.Token == green.Token {
		t.Fatal("flipping the pull request's checks did not change the token")
	}

	// A new item that depends on I1 is related to the ask as depending on it.
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-1"}},
	}))
	dependent := h.onlyAsk()
	if related := relatedAs(dependent, flow.AdvisorRelationDependedOnBy); len(related) != 1 || related[0].ItemID != "I2" || related[0].Ref != "ACME-2" {
		t.Fatalf("depended on by: %+v", dependent.Related)
	}
	if dependent.Token == red.Token {
		t.Fatal("a reverse relation did not change the token")
	}

	// An ask on I2 sees I3, which shares its dependency on I1, as a sibling; adding I3 changes its token.
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I2"}, flow.AskAnswer, "Which format?", "pat"))
	tokenOf := func(item string) flow.AdvisorAsk {
		for _, ask := range h.advisorBatch().Asks {
			if ask.ItemID == item {
				return ask
			}
		}
		t.Fatalf("no ask on %s", item)
		return flow.AdvisorAsk{}
	}
	before := tokenOf("I2")
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-1"}},
		{Ref: "ACME-3", Title: "item 3", Owner: "pat", PredictedTier: intp(2), After: []string{"ACME-1"}},
	}))
	after := tokenOf("I2")
	if related := relatedAs(after, flow.AdvisorRelationSibling); len(related) != 1 || related[0].ItemID != "I3" {
		t.Fatalf("siblings: %+v", after.Related)
	}
	if after.Token == before.Token {
		t.Fatal("a sibling relation did not change the token")
	}
}

type decisionEntry struct {
	Question string `json:"question"`
	Assumed  string `json:"assumed"`
	Answer   string `json:"answer"`
	Affects  []int  `json:"affects"`
}

func TestAdvisorSlicePartCarriesTheDecisionsThatApplyToIt(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(2)
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	specs := []flow.SliceSpec{
		{Title: "Export", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "Guide", Repo: "acme/docs", AfterItems: []string{"ACME-2"}},
	}
	h.ok(h.eng.ProposePlanWithDecisions(ctx(), "planner", "", "I1", specs, exampleDecisions(), ""))
	proposal := h.onlyAsk()
	type proposed struct {
		AfterItems []string        `json:"after_items"`
		Assumed    []decisionEntry `json:"assumed_decisions"`
	}
	planned := partData[[]proposed](t, proposal, flow.AdvisorPartProposal)
	if len(planned) != 2 || len(planned[0].Assumed) != 2 || len(planned[1].Assumed) != 1 || planned[1].Assumed[0].Question != "Which label?" ||
		len(planned[1].AfterItems) != 1 || planned[1].AfterItems[0] != "ACME-2" {
		t.Fatalf("proposed slices: %+v", planned)
	}

	revision := h.item("I1").ProposalRevision
	h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &revision, amendAnswer(2, "JSON")))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}, flow.AskAnswer, "Which delimiter?", "pat"))
	ask := h.onlyAsk()
	slice := partData[struct {
		Position  int             `json:"position"`
		Decisions []decisionEntry `json:"decisions"`
	}](t, ask, "slice")
	if slice.Position != 1 || len(slice.Decisions) != 2 || slice.Decisions[1].Answer != "JSON" {
		t.Fatalf("slice part: %+v", slice)
	}
	// An ask that does not decide the approved plan does not carry it.
	for _, part := range ask.Context {
		if part.ID == flow.AdvisorPartPlan {
			t.Fatalf("slice question carries the plan: %+v", part)
		}
	}
}

func TestAdvisorAskCarriesTierPolicyAndEarlierAnswers(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "human_from_tier", HumanFromTier: 2}))
	h.backlog(1)
	subject := flow.Subject{Kind: flow.SubjectItem, ID: "I1"}
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", subject, flow.AskAnswer, "Which database?", "pat"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", subject, flow.AskAnswer, "Which region?", "pat"))
	first := h.advisorBatch()
	policy := partData[struct {
		PlanApproval      string `json:"plan_approval"`
		PlanHumanFromTier int    `json:"plan_human_from_tier"`
		AutoMergeTiers    []int  `json:"auto_merge_tiers"`
	}](t, first.Asks[1], flow.AdvisorPartTierPolicy)
	if policy.PlanApproval != "human_from_tier" || policy.PlanHumanFromTier != 2 || policy.AutoMergeTiers == nil {
		t.Fatalf("tier policy: %+v", policy)
	}
	if part := advisorPart(t, first.Asks[1], flow.AdvisorPartAnswered); !part.Missing {
		t.Fatalf("answered asks before any answer: %+v", part)
	}
	if part := advisorPart(t, first.Asks[1], flow.AdvisorPartRefinement); !part.Missing {
		t.Fatalf("refinement on an unrefined item: %+v", part)
	}

	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", "F1", "postgres"))
	ask := h.onlyAsk()
	answered := partData[[]struct {
		FlagID   string `json:"flag_id"`
		Question string `json:"question"`
		Answer   string `json:"answer"`
	}](t, ask, flow.AdvisorPartAnswered)
	if len(answered) != 1 || answered[0].FlagID != "F1" || answered[0].Question != "Which database?" || answered[0].Answer != "postgres" {
		t.Fatalf("answered asks: %+v", answered)
	}
	if ask.Token == first.Asks[1].Token {
		t.Fatal("an earlier answer did not change the token")
	}
}

func TestAdvisorRefinementPartCarriesTheRecordedDecision(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.ok(h.eng.SetWorkstreamStages(ctx(), "operator", "", "default", refineStages, nil))
	h.ok(h.eng.SetRefineConfirmAbove(ctx(), "operator", "", "default", 0))
	h.backlog(1)
	claim, ok := flow.RefineClaimFrom(h.ok(h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: "default", Item: "I1"})))
	if !ok {
		t.Fatal("no refine claim")
	}
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Reason: "ready to plan", Criteria: []string{"Works"}, Owner: "pat", Tier: intp(2)}, false))
	ask := h.onlyAsk()
	refinement := partData[struct {
		Outcome  string   `json:"outcome"`
		Reason   string   `json:"reason"`
		Criteria []string `json:"criteria"`
		Tier     *int     `json:"tier"`
		Accepted bool     `json:"accepted"`
	}](t, ask, flow.AdvisorPartRefinement)
	if refinement.Outcome != flow.RefineGo || refinement.Reason != "ready to plan" || refinement.Tier == nil || *refinement.Tier != 2 || refinement.Accepted {
		t.Fatalf("refinement: %+v", refinement)
	}
}

func TestAdvisorPRRefOfADroppedSliceWhosePRMergedIsMerged(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	h.ok(h.eng.DropSlice(ctx(), "pat", "", id, "Refile"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Refile where?", "pat"))
	dropped := h.onlyAsk()
	if ref, ok := refFor(dropped, "pull_request"); !ok || ref.State != flow.AdvisorPRDropped {
		t.Fatalf("dropped pull request ref: %+v (%v)", ref, ok)
	}

	// The dropped slice's PR merged on GitHub anyway: the ref reports it merged, not dropped.
	sl := projected(h, id)
	observation := flow.DroppedPRObservation{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number}
	h.ok(h.eng.DroppedPRMerged(ctx(), "github", flow.DroppedPRMergedID(observation), observation))
	for _, ask := range h.advisorBatch().Asks {
		ref, ok := refFor(ask, "pull_request")
		if !ok || ref.State != flow.AdvisorPRMerged || ref.HeadSHA != "sha-"+id {
			t.Fatalf("ask %s pull request ref after the dropped PR merged: %+v (%v)", ask.FlagID, ref, ok)
		}
	}
}

type answeredEntry struct {
	FlagID string `json:"flag_id"`
}

// An item with more answered asks than the cap carries the newest ones, newest first, and marks the part truncated;
// the attach check derives the same token as the batch, so advice on the ask is not refused as stale.
func TestAdvisorAnsweredAsksKeepTheNewestAndMarkTheCut(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(1)
	item := flow.Subject{Kind: flow.SubjectItem, ID: "I1"}
	total := flow.MaxAdvisorAnsweredAsks + 5
	for i := 1; i <= total; i++ {
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item, flow.AskAnswer, fmt.Sprintf("Question %d?", i), "pat"))
		h.clock.advance(time.Second)
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", fmt.Sprintf("F%d", i), "yes"))
	}
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item, flow.AskAnswer, "Which database?", "pat"))
	ask := h.onlyAsk()
	part := advisorPart(t, ask, flow.AdvisorPartAnswered)
	if !part.Truncated || part.Missing || part.Text != "" {
		t.Fatalf("capped answered part: %+v", part)
	}
	var entries []answeredEntry
	if err := json.Unmarshal(part.Data, &entries); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, entry := range entries {
		ids = append(ids, entry.FlagID)
	}
	if len(ids) != flow.MaxAdvisorAnsweredAsks || ids[0] != fmt.Sprintf("F%d", total) || ids[len(ids)-1] != "F6" {
		t.Fatalf("answered asks kept: %v", ids)
	}
	for i := 1; i <= 5; i++ {
		if slices.Contains(ids, fmt.Sprintf("F%d", i)) {
			t.Fatalf("an oldest answer F%d survived the cap: %v", i, ids)
		}
	}
	h.ok(h.attachAdvice(ask, nil))
}

// A list of answered asks under the count cap whose encoding is over the part limit is still cut to the limit.
func TestAdvisorAnsweredAsksOverThePartLimitAreCut(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(1)
	item := flow.Subject{Kind: flow.SubjectItem, ID: "I1"}
	for i := 1; i <= 3; i++ {
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item, flow.AskAnswer, strings.Repeat("Which export window applies? ", 120), "pat"))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", fmt.Sprintf("F%d", i), "nightly"))
	}
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item, flow.AskAnswer, "Which database?", "pat"))
	ask := h.onlyAsk()
	part := advisorPart(t, ask, flow.AdvisorPartAnswered)
	if !part.Truncated || len(part.Data) != 0 || part.Text == "" || len(part.Text) > flow.MaxAdvisorPartBytes {
		t.Fatalf("oversized answered part: truncated %v data %d text %d", part.Truncated, len(part.Data), len(part.Text))
	}
	h.ok(h.attachAdvice(ask, nil))
}

// A shared prerequisite with more dependents than the cap: the prerequisite's ask lists the first dependents in
// stable order and a dependent's ask the first siblings, each marked related_truncated, and the attach check
// derives the same token as the batch.
func TestAdvisorRelatedListIsCappedInStableOrder(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	total := flow.MaxAdvisorRelated + 6
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialLimits{Ready: intp(total + 1)}))
	items := []flow.BacklogItem{{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)}}
	for i := 2; i <= total+1; i++ {
		items = append(items, flow.BacklogItem{Ref: fmt.Sprintf("ACME-%d", i), Title: fmt.Sprintf("item %d", i), Owner: "pat", PredictedTier: intp(2),
			After: []string{"ACME-1"}})
	}
	h.intake(items...)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which region first?", "pat"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I2"}, flow.AskAnswer, "Which format?", "pat"))
	byFlag := map[string]flow.AdvisorAsk{}
	for _, ask := range h.advisorBatch().Asks {
		byFlag[ask.FlagID] = ask
	}
	want := func(from int) []string {
		var ids []string
		for i := from; len(ids) < flow.MaxAdvisorRelated; i++ {
			ids = append(ids, fmt.Sprintf("I%d", i))
		}
		return ids
	}
	ids := func(related []flow.AdvisorRelated) []string {
		var out []string
		for _, r := range related {
			out = append(out, r.ItemID)
		}
		return out
	}
	prereq := byFlag["F1"]
	if got := ids(relatedAs(prereq, flow.AdvisorRelationDependedOnBy)); !prereq.RelatedTruncated || !slices.Equal(got, want(2)) || len(prereq.Related) != flow.MaxAdvisorRelated {
		t.Fatalf("prerequisite related (truncated %v): %v", prereq.RelatedTruncated, got)
	}
	dependent := byFlag["F2"]
	if got := ids(relatedAs(dependent, flow.AdvisorRelationSibling)); !dependent.RelatedTruncated || !slices.Equal(got, want(3)) {
		t.Fatalf("dependent siblings (truncated %v): %v", dependent.RelatedTruncated, got)
	}
	// The subject's own dependency is never capped away.
	if got := relatedAs(dependent, flow.AdvisorRelationDependsOn); len(got) != 1 || got[0].ItemID != "I1" {
		t.Fatalf("dependent depends_on: %+v", got)
	}
	h.ok(h.attachAdvice(prereq, nil))
	h.ok(h.attachAdvice(dependent, nil))
}
