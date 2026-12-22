package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

func (e *Engine) reconcileCriterionRefsLocked(ctx context.Context, now time.Time) (Result, error) {
	d := e.newDecider(now, SystemActor, "")
	d.reconcileCriterionRefs(e.itemDoneEventID)
	if len(d.events) == 0 {
		return Result{}, nil
	}
	return e.commit(context.WithValue(ctx, authContextKey{}, (*EventAuth)(nil)), d)
}

func (e *Engine) itemDoneEventID(itemID string) string {
	for i := len(e.events) - 1; i >= 0; i-- {
		ev := e.events[i]
		if ev.Type != EvItemDone && ev.Type != EvReleaseDone {
			continue
		}
		var p itemRef
		if json.Unmarshal(ev.Data, &p) == nil && p.ItemID == itemID {
			return ev.ID
		}
	}
	return ""
}

// CriterionRefEvidence is the builder evidence recorded for a structured criterion whose target item is done.
func CriterionRefEvidence(target *Item, doneEventID string) string {
	if doneEventID == "" {
		return fmt.Sprintf("item %s is done", target.ID)
	}
	return fmt.Sprintf("item %s is done (event %s)", target.ID, doneEventID)
}

// reconcileCriterionRefs runs on committed state and records evidence only for criteria that have none, so
// human evidence is never replaced and a second pass records nothing.
func (d *decider) reconcileCriterionRefs(doneEventID func(string) string) {
	var items []*Item
	for _, it := range d.s.Items {
		if it.Status != ItemDone && it.Status != ItemDropped && slices.ContainsFunc(it.Criteria, func(c string) bool { return strings.HasPrefix(c, "item: ") }) {
			items = append(items, it)
		}
	}
	slices.SortFunc(items, func(a, b *Item) int { return cmpFlagIDs(a.ID, b.ID) })
	for _, it := range items {
		recorded := map[string]bool{}
		for _, criterion := range it.Criteria {
			if recorded[criterion] || it.evidenceFor(criterion) != nil {
				continue
			}
			_, id, ok := parseCriterionRef(criterion)
			if !ok {
				continue
			}
			target := d.s.criterionRefTarget(id)
			if target == nil || target.ID == it.ID || target.Workstream != it.Workstream || target.Status != ItemDone {
				continue
			}
			recorded[criterion] = true
			d.emit(EvCriterionEvidenceRecorded, CriterionEvidenceRequest{ItemID: it.ID, Criterion: criterion, Evidence: CriterionRefEvidence(target, doneEventID(target.ID)), Source: EvidenceSourceBuilder})
		}
	}
}
