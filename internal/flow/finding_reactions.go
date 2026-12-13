package flow

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

const EvFindingReacted = "finding_reacted"

type FindingReactionKind string

const (
	ReactionUseful    FindingReactionKind = "useful"
	ReactionNotUseful FindingReactionKind = "not_useful"
	ReactionMute      FindingReactionKind = "mute"
)

func (r FindingReactionKind) Valid() bool {
	return r == ReactionUseful || r == ReactionNotUseful || r == ReactionMute
}

type FindingReaction struct {
	By       string              `json:"by"`
	Reaction FindingReactionKind `json:"reaction"`
	At       time.Time           `json:"at"`
}

type findingReacted struct {
	ItemID    string              `json:"item_id"`
	FindingID string              `json:"finding_id"`
	Reaction  FindingReactionKind `json:"reaction"`
}

func (e *Engine) ReactToFinding(ctx context.Context, actor, requestID, itemID, findingID string, reaction FindingReactionKind) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot react to findings")
	}
	check := commandCheck{
		precheck: func(s *State, actor string) error {
			it := s.Items[itemID]
			if it == nil {
				return errUnknown("item", itemID)
			}
			if it.Watch.finding(findingID) == nil {
				return errUnknown("finding", findingID)
			}
			if !ValidActor(actor) {
				return fail(CodeInvalid, "invalid actor")
			}
			if e.cfg.SignIn && !canContribute(s, e.cfg, s.Workstreams[it.Workstream], actor) {
				return fail(CodeForbidden, "reacting to a finding requires a workstream role")
			}
			if !reaction.Valid() {
				return fail(CodeInvalid, "reaction must be useful, not_useful or mute")
			}
			return nil
		},
		matchRetry: func(events []Event, actor string) bool {
			return matchesCommandEvent(events, actor, []string{EvFindingReacted}, func(p findingReacted) bool {
				return p.ItemID == itemID && p.FindingID == findingID && p.Reaction == reaction
			})
		},
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		f := d.s.Items[itemID].Watch.finding(findingID)
		if i := slices.IndexFunc(f.Reactions, func(r FindingReaction) bool { return r.By == d.actor }); i >= 0 && f.Reactions[i].Reaction == reaction {
			return nil
		}
		d.emit(EvFindingReacted, findingReacted{ItemID: itemID, FindingID: findingID, Reaction: reaction})
		return nil
	})
}

func (w *ItemWatch) finding(id string) *Finding {
	if w == nil {
		return nil
	}
	for i := range w.Findings {
		if w.Findings[i].ID == id {
			return &w.Findings[i]
		}
	}
	return nil
}

func (s *State) applyFindingReaction(e Event) error {
	var p findingReacted
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	if it.Watch.finding(p.FindingID) == nil {
		return errUnknown("finding", p.FindingID)
	}
	it.Watch = it.Watch.clone()
	f := it.Watch.finding(p.FindingID)
	f.Reactions = slices.DeleteFunc(slices.Clone(f.Reactions), func(r FindingReaction) bool { return r.By == e.Actor })
	f.Reactions = append(f.Reactions, FindingReaction{By: e.Actor, Reaction: p.Reaction, At: e.At})
	return nil
}
