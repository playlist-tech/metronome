package flow_test

import (
	"reflect"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func rankResult(verdict flow.AdapterVerdict, rank int, reason string, evidence ...string) flow.RankResult {
	return flow.RankResult{AdapterResult: flow.AdapterResult{Verdict: verdict, Reason: reason, Evidence: evidence}, Rank: rank}
}

func tieredItems(tiers ...int) []flow.BacklogItem {
	items := sourceItems()
	for i, tier := range tiers {
		item := sourceItems(i + 1)[0]
		item.PredictedTier = intp(tier)
		items = append(items, item)
	}
	return items
}

func TestAutomatedRankStandsAtOrBelowTheConfirmTierAndWaitsAboveIt(t *testing.T) {
	h := newHarness(t, nil)
	h.intake(tieredItems(1, 3, 0)...)

	low := h.ok(h.eng.RankItem(ctx(), "pat", "", "I1", flow.RankByRule, rankResult(flow.VerdictDone, 7, "rule: tier 1 checkout fix", "https://example.com/rules/1")))
	wantEventTypes(t, low, flow.EvItemRanked)
	if it := h.item("I1"); it.Rank != 7 || it.Ranking == nil || it.Ranking.By != flow.RankByRule || it.Ranking.ConfirmedBy != flow.RankAutoConfirmed || it.Ranking.Reason != "rule: tier 1 checkout fix" || it.PendingRank != nil {
		t.Fatalf("auto-confirmed rank = %+v", it.Ranking)
	}

	high := h.ok(h.eng.RankItem(ctx(), "pat", "", "I2", flow.RankByRunner, rankResult(flow.VerdictDone, 1, "model: customer impact")))
	wantEventTypes(t, high, flow.EvItemRankProposed)
	wantNote(t, high, "waits for a person to confirm")
	if it := h.item("I2"); it.Rank != 2 || it.Ranking != nil || it.PendingRank == nil || it.PendingRank.Rank != 1 || it.PendingRank.By != flow.RankByRunner {
		t.Fatalf("pending rank = %+v %+v", it.Ranking, it.PendingRank)
	}
	if brief, ok := stateOf(h).RankBriefOf("I2"); !ok || brief.Stage != flow.RankStage || brief.ConfirmAbove != 1 || len(brief.Backlog) != 3 || brief.Backlog[0].Ranking.Reason != "intake order" {
		t.Fatalf("rank brief = %+v", brief)
	}

	_, err := h.eng.ConfirmRank(ctx(), "sam", "", "I2", nil, "")
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.ConfirmRank(ctx(), "pat", "", "I2", intp(4), "")
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.ConfirmRank(ctx(), "pat", "", "I2", nil, ""))
	if it := h.item("I2"); it.Rank != 1 || it.Ranking.ConfirmedBy != "pat" || it.Ranking.By != flow.RankByRunner || it.Ranking.Reason != "model: customer impact" || it.PendingRank != nil {
		t.Fatalf("confirmed rank = %+v", it.Ranking)
	}
	_, err = h.eng.ConfirmRank(ctx(), "pat", "", "I2", nil, "")
	wantCode(t, err, flow.CodeConflict)

	asks := h.ok(h.eng.RankItem(ctx(), "pat", "", "I3", flow.RankByRunner, rankResult(flow.VerdictNeedsPerson, 2, "model: unsure")))
	wantEventTypes(t, asks, flow.EvItemRankProposed)
	h.ok(h.eng.ConfirmRank(ctx(), "pat", "", "I3", intp(9), "deprioritised after triage"))
	if it := h.item("I3"); it.Rank != 9 || it.Ranking.By != flow.RankByPerson || it.Ranking.Reason != "deprioritised after triage" || it.Ranking.ConfirmedBy != "pat" {
		t.Fatalf("replaced rank = %+v", it.Ranking)
	}
}

func TestRankConfirmTierIsConfigurable(t *testing.T) {
	h := newHarness(t, nil)
	h.intake(tieredItems(3, 0)...)
	_, err := h.eng.SetRankConfirmAbove(ctx(), "operator", "", "default", 4)
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.SetRankConfirmAbove(ctx(), "operator", "", "default", 3))
	wantEventTypes(t, h.ok(h.eng.RankItem(ctx(), "pat", "", "I1", flow.RankByRule, rankResult(flow.VerdictDone, 3, "rule"))), flow.EvItemRanked)
	h.ok(h.eng.SetRankConfirmAbove(ctx(), "operator", "", "default", -1))
	wantEventTypes(t, h.ok(h.eng.RankItem(ctx(), "pat", "", "I2", flow.RankByRule, rankResult(flow.VerdictDone, 3, "rule"))), flow.EvItemRankProposed)
	if views := stateOf(h).WorkstreamViews(); views[0].RankConfirmAbove != -1 {
		t.Fatalf("view = %+v", views[0])
	}
	h.reload().View(func(s *flow.State) {
		if s.Items["I2"].PendingRank == nil || s.Workstreams["default"].RankConfirmAboveTier() != -1 {
			t.Fatal("replay lost the pending rank or the confirm tier")
		}
	})
}

func TestPersonRankAppliesAndSurvivesSourceReorder(t *testing.T) {
	h := newHarness(t, nil)
	items := tieredItems(3, 1)
	h.intake(items...)
	wantEventTypes(t, h.ok(h.eng.RankItem(ctx(), "pat", "", "I1", flow.RankByPerson, rankResult(flow.VerdictDone, 5, "blocks the launch"))), flow.EvItemRanked)
	if it := h.item("I1"); it.Rank != 5 || it.Ranking.ConfirmedBy != "pat" || it.Ranking.By != flow.RankByPerson {
		t.Fatalf("person rank = %+v", it.Ranking)
	}
	h.intake(items[1], items[0])
	if it := h.item("I1"); it.Rank != 5 {
		t.Fatalf("source reorder replaced the person's rank: %d", it.Rank)
	}
	if it := h.item("I2"); it.Rank != 1 || it.EffectiveRanking().Reason != "intake order" {
		t.Fatalf("source rank = %d %+v", it.Rank, it.EffectiveRanking())
	}
	wantEventTypes(t, h.intake(items[1], items[0]))

	for _, bad := range []struct {
		by     flow.RankSource
		result flow.RankResult
	}{
		{flow.RankByPerson, rankResult(flow.VerdictNeedsPerson, 1, "x")},
		{flow.RankByRule, rankResult(flow.VerdictFailed, 1, "x")},
		{flow.RankByRule, rankResult(flow.VerdictWaiting, 1, "x")},
		{flow.RankByRule, rankResult(flow.VerdictDone, 0, "x")},
		{flow.RankByRule, rankResult(flow.VerdictDone, 1, " ")},
		{flow.RankBySource, rankResult(flow.VerdictDone, 1, "x")},
		{flow.RankByRunner, rankResult(flow.VerdictDone, 1, "x", "not a link")},
	} {
		_, err := h.eng.RankItem(ctx(), "pat", "", "I2", bad.by, bad.result)
		wantCode(t, err, flow.CodeInvalid)
	}
	_, err := h.eng.RankItem(ctx(), "sam", "", "I2", flow.RankByPerson, rankResult(flow.VerdictDone, 1, "x"))
	wantCode(t, err, flow.CodeForbidden)
}

func stateOf(h *harness) *flow.State {
	var out *flow.State
	h.eng.View(func(s *flow.State) { out = s })
	return out
}

func TestRankBriefCarriesTheDeepCopiedItemView(t *testing.T) {
	h := newHarness(t, nil)
	items := sourceItems(1)
	items[0].Criteria = []string{"first criterion", "second criterion"}
	h.intake(items...)

	var brief flow.RankBrief
	var view flow.Item
	var ok bool
	h.eng.View(func(s *flow.State) {
		s.Items["I1"].RetiredCriteria = map[string]flow.RetiredCriteria{"old": {}}
		brief, ok = s.RankBriefOf("I1")
		view = s.ItemView("I1")
	})
	if !ok {
		t.Fatal("no rank brief for I1")
	}
	if !reflect.DeepEqual(brief.Item, view) {
		t.Fatalf("brief item = %+v, want the item view %+v", brief.Item, view)
	}

	h.eng.View(func(s *flow.State) {
		live := s.Items["I1"]
		live.Criteria[0] = "mutated"
		live.RetiredCriteria["later"] = flow.RetiredCriteria{}
	})
	if !reflect.DeepEqual(brief.Item.Criteria, []string{"first criterion", "second criterion"}) || len(brief.Item.RetiredCriteria) != 1 {
		t.Fatalf("brief item shares live state: criteria %v retired %v", brief.Item.Criteria, brief.Item.RetiredCriteria)
	}
}
