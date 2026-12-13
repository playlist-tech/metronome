package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	EvItemRanked               = "item_ranked"
	EvItemRankProposed         = "item_rank_proposed"
	EvWorkstreamRankConfirmSet = "workstream_rank_confirm_set"
)

const (
	DefaultRankConfirmAbove = 1
	RankAutoConfirmed       = "auto"
	RankStage               = "backlog"
	maxRank                 = 1_000_000
)

type RankSource string

const (
	RankBySource RankSource = "source"
	RankByPerson RankSource = "person"
	RankByRule   RankSource = "rule"
	RankByRunner RankSource = "runner"
)

func (r RankSource) Valid() bool {
	return r == RankByPerson || r == RankByRule || r == RankByRunner
}

type Ranking struct {
	Rank        int        `json:"rank"`
	Reason      string     `json:"reason"`
	By          RankSource `json:"by"`
	Actor       string     `json:"actor,omitempty"`
	Evidence    []string   `json:"evidence,omitempty"`
	Ask         string     `json:"ask,omitempty"`
	At          time.Time  `json:"at,omitzero"`
	ConfirmedBy string     `json:"confirmed_by,omitempty"`
}

type RankResult struct {
	AdapterResult
	Rank int `json:"rank"`
}

type RankBrief struct {
	Stage        string           `json:"stage"`
	Workstream   string           `json:"workstream"`
	ConfirmAbove int              `json:"confirm_above"`
	Item         Item             `json:"item"`
	Backlog      []RankBriefEntry `json:"backlog"`
}

type RankBriefEntry struct {
	ID            string  `json:"id"`
	Ref           string  `json:"ref"`
	Title         string  `json:"title"`
	PredictedTier int     `json:"predicted_tier"`
	Ranking       Ranking `json:"ranking"`
}

type itemRanked struct {
	ItemID  string  `json:"item_id"`
	Ranking Ranking `json:"ranking"`
}

type rankConfirmSet struct {
	Workstream   string `json:"workstream"`
	ConfirmAbove int    `json:"confirm_above"`
}

func (ws Workstream) RankConfirmAboveTier() int {
	if ws.RankConfirmAbove == nil {
		return DefaultRankConfirmAbove
	}
	return *ws.RankConfirmAbove
}

func (it Item) EffectiveRanking() Ranking {
	if it.Ranking != nil {
		return *it.Ranking
	}
	reason := "intake order"
	if it.Source != "" {
		reason = "order from source " + it.Source
	}
	return Ranking{Rank: it.Rank, Reason: reason, By: RankBySource, At: it.AddedAt}
}

func (it *Item) applySourceRank(rank int) {
	it.sourceRank = rank
	if it.Ranking == nil {
		it.Rank = rank
	} else if it.Ranking.By == RankBySource {
		ranking := *it.Ranking
		ranking.Rank = rank
		it.Rank, it.Ranking = rank, &ranking
	}
}

func (e *Engine) SetRankConfirmAbove(ctx context.Context, actor, requestID, workstream string, tier int) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if tier < -1 || tier > 3 {
			return fail(CodeInvalid, "rank confirmation tier must be -1 to 3")
		}
		if ws.RankConfirmAbove == nil || *ws.RankConfirmAbove != tier {
			d.emit(EvWorkstreamRankConfirmSet, rankConfirmSet{Workstream: workstream, ConfirmAbove: tier})
		}
		return nil
	})
}

func (e *Engine) RankItem(ctx context.Context, actor, requestID, itemID string, by RankSource, result RankResult) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot rank backlog items")
	}
	return e.executeChecked(ctx, actor, requestID, e.rankCheck(itemID, EvItemRanked, EvItemRankProposed), func(d *decider) error {
		it := d.s.Items[itemID]
		if err := validateRankResult(by, result); err != nil {
			return err
		}
		ranking := Ranking{Rank: result.Rank, Reason: strings.TrimSpace(result.Reason), By: by, Actor: d.actor, Evidence: slices.Clone(result.Evidence), Ask: result.Ask, At: d.now}
		if by == RankByPerson {
			ranking.ConfirmedBy = d.actor
			d.emit(EvItemRanked, itemRanked{ItemID: itemID, Ranking: ranking})
			return nil
		}
		confirmAbove := d.s.Workstreams[it.Workstream].RankConfirmAboveTier()
		if result.Verdict == VerdictNeedsPerson || it.PredictedTier > confirmAbove {
			d.emit(EvItemRankProposed, itemRanked{ItemID: itemID, Ranking: ranking})
			d.note("%s (%s): rank %d from the %s prioritizer waits for a person to confirm", it.Ref, it.ID, ranking.Rank, by)
			return nil
		}
		ranking.ConfirmedBy = RankAutoConfirmed
		d.emit(EvItemRanked, itemRanked{ItemID: itemID, Ranking: ranking})
		return nil
	})
}

func (e *Engine) ConfirmRank(ctx context.Context, actor, requestID, itemID string, rank *int, reason string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot confirm a rank")
	}
	return e.executeChecked(ctx, actor, requestID, e.rankCheck(itemID, EvItemRanked), func(d *decider) error {
		it := d.s.Items[itemID]
		if it.PendingRank == nil {
			return fail(CodeConflict, "item %s has no rank waiting for confirmation", itemID)
		}
		ranking := *it.PendingRank
		reason = strings.TrimSpace(reason)
		if !singleLineText(reason, maxAdapterTextBytes) || HoldsRunToken(reason) {
			return fail(CodeInvalid, "reason must be single-line text of at most %d bytes", maxAdapterTextBytes)
		}
		if rank != nil && *rank != ranking.Rank {
			if *rank < 1 || *rank > maxRank {
				return fail(CodeInvalid, "rank must be 1 to %d", maxRank)
			}
			if reason == "" {
				return fail(CodeInvalid, "changing the proposed rank needs a reason")
			}
			ranking = Ranking{Rank: *rank, By: RankByPerson, Actor: d.actor}
		}
		if reason != "" {
			ranking.Reason = reason
		}
		ranking.At, ranking.ConfirmedBy, ranking.Ask = d.now, d.actor, ""
		d.emit(EvItemRanked, itemRanked{ItemID: itemID, Ranking: ranking})
		return nil
	})
}

func validateRankResult(by RankSource, result RankResult) error {
	if !by.Valid() {
		return fail(CodeInvalid, "a rank comes from a person, a rule or a runner")
	}
	if err := result.validate(); err != nil {
		return err
	}
	switch result.Verdict {
	case VerdictDone:
	case VerdictNeedsPerson:
		if by == RankByPerson {
			return fail(CodeInvalid, "a person's rank needs verdict done")
		}
	default:
		return fail(CodeInvalid, "a %s prioritizer result records no rank", result.Verdict)
	}
	if result.Rank < 1 || result.Rank > maxRank {
		return fail(CodeInvalid, "rank must be 1 to %d", maxRank)
	}
	if strings.TrimSpace(result.Reason) == "" {
		return fail(CodeInvalid, "a rank needs a reason")
	}
	return nil
}

func (e *Engine) rankCheck(itemID string, eventTypes ...string) commandCheck {
	return commandCheck{
		precheck: func(s *State, actor string) error {
			it := s.Items[itemID]
			if it == nil {
				return errUnknown("item", itemID)
			}
			if !e.canAssign(s, it, actor) {
				return fail(CodeForbidden, "only the item owner, a workstream owner or an instance operator can rank %s", itemID)
			}
			if err := archivedConflict(s.Workstreams[it.Workstream]); err != nil {
				return err
			}
			if it.Status != ItemReady {
				return fail(CodeConflict, "item %s is %s; only Backlog items are ranked", itemID, it.Status)
			}
			return nil
		},
		matchRetry: func(events []Event, actor string) bool {
			return matchesCommandEvent(events, actor, eventTypes, func(payload itemRanked) bool {
				return payload.ItemID == itemID
			})
		},
	}
}

func (s *State) applyRanking(e Event) error {
	if e.Type == EvWorkstreamRankConfirmSet {
		var p rankConfirmSet
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		tier := p.ConfirmAbove
		ws.RankConfirmAbove = &tier
		return nil
	}
	var p itemRanked
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	if e.Type == EvItemRankProposed {
		ranking := p.Ranking
		it.PendingRank = &ranking
		return nil
	}
	ranking := p.Ranking
	it.Ranking = &ranking
	it.Rank = ranking.Rank
	it.PendingRank = nil
	return nil
}

func (s *State) RankBriefOf(itemID string) (RankBrief, bool) {
	it := s.Items[itemID]
	if it == nil || s.Workstreams[it.Workstream] == nil {
		return RankBrief{}, false
	}
	brief := RankBrief{Stage: RankStage, Workstream: it.Workstream, ConfirmAbove: s.Workstreams[it.Workstream].RankConfirmAboveTier(), Item: s.ItemView(itemID), Backlog: []RankBriefEntry{}}
	for _, other := range s.Items {
		if other.Workstream == it.Workstream && other.Status == ItemReady {
			brief.Backlog = append(brief.Backlog, RankBriefEntry{ID: other.ID, Ref: other.Ref, Title: other.Title, PredictedTier: other.PredictedTier, Ranking: other.EffectiveRanking()})
		}
	}
	slices.SortFunc(brief.Backlog, func(a, b RankBriefEntry) int {
		if a.Ranking.Rank != b.Ranking.Rank {
			return a.Ranking.Rank - b.Ranking.Rank
		}
		return strings.Compare(a.ID, b.ID)
	})
	return brief, true
}
