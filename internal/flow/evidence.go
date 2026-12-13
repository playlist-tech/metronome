package flow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	EvCriterionEvidenceRecorded = "criterion_evidence_recorded"

	MaxEvidenceRunes = 2000

	EvidenceSourceTest     = "test"
	EvidenceSourceCI       = "ci"
	EvidenceSourceBuilder  = "builder"
	EvidenceSourceReviewer = "reviewer"

	ReviewEvidenceMissing = "review needs evidence for each acceptance criterion"
)

var EvidenceSources = []string{EvidenceSourceTest, EvidenceSourceCI, EvidenceSourceBuilder, EvidenceSourceReviewer}

// CriterionEvidence is the latest evidence recorded for one acceptance criterion, matched by its text.
type CriterionEvidence struct {
	Criterion string    `json:"criterion"`
	Evidence  string    `json:"evidence"`
	Source    string    `json:"source"`
	By        string    `json:"by,omitempty"`
	At        time.Time `json:"at,omitzero"`
}

type CriterionEvidenceRequest struct {
	ItemID    string `json:"item_id"`
	Criterion string `json:"criterion"`
	Evidence  string `json:"evidence"`
	Source    string `json:"source"`
}

func (req CriterionEvidenceRequest) validate() error {
	if strings.TrimSpace(req.Evidence) == "" || !validCriteriaText(req.Evidence) {
		return fail(CodeInvalid, "evidence must be nonblank UTF-8 text without credentials or control characters")
	}
	if utf8.RuneCountInString(req.Evidence) > MaxEvidenceRunes {
		return fail(CodeInvalid, "evidence must be at most %d characters", MaxEvidenceRunes)
	}
	if !slices.Contains(EvidenceSources, req.Source) {
		return fail(CodeInvalid, "evidence source must be one of %s", strings.Join(EvidenceSources, ", "))
	}
	return nil
}

func (e *Engine) RecordCriterionEvidence(ctx context.Context, actor, requestID string, req CriterionEvidenceRequest) (Result, error) {
	req.Source = strings.ToLower(strings.TrimSpace(req.Source))
	if err := req.validate(); err != nil {
		return Result{}, err
	}
	ctx = e.requirePermission(ctx, "evidence", Subject{Kind: SubjectItem, ID: req.ItemID}, "")
	res, err := e.execute(ctx, actor, requestID, func(d *decider) error {
		it := d.s.Items[req.ItemID]
		if it == nil {
			return errUnknown("item", req.ItemID)
		}
		if it.Status == ItemDone || it.Status == ItemDropped {
			return fail(CodeConflict, "item %s is %s", it.ID, it.Status)
		}
		if !slices.Contains(it.Criteria, req.Criterion) {
			return fail(CodeInvalid, "item %s has no acceptance criterion %q", it.ID, req.Criterion)
		}
		if current := it.evidenceFor(req.Criterion); current != nil && current.Evidence == req.Evidence && current.Source == req.Source {
			return nil
		}
		d.emit(EvCriterionEvidenceRecorded, req)
		return nil
	})
	return checkConditionReplay(res, err, actor, requestID, []string{EvCriterionEvidenceRecorded}, func(p CriterionEvidenceRequest) bool { return p == req })
}

func (s *State) applyCriterionEvidence(e Event, p CriterionEvidenceRequest) error {
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	record := CriterionEvidence{Criterion: p.Criterion, Evidence: p.Evidence, Source: p.Source, By: e.Actor, At: e.At}
	it.CriteriaEvidence = slices.DeleteFunc(it.CriteriaEvidence, func(ev CriterionEvidence) bool { return ev.Criterion == p.Criterion })
	it.CriteriaEvidence = append(it.CriteriaEvidence, record)
	return nil
}

func (it *Item) evidenceFor(criterion string) *CriterionEvidence {
	for i := range it.CriteriaEvidence {
		if it.CriteriaEvidence[i].Criterion == criterion {
			return &it.CriteriaEvidence[i]
		}
	}
	return nil
}

// MissingEvidence lists the item's current acceptance criteria that have no recorded evidence.
// It does not look at the workstream's stages: Review asks for it whether or not Test is on.
func (it *Item) MissingEvidence() []string {
	var missing []string
	for _, criterion := range it.Criteria {
		if it.evidenceFor(criterion) == nil {
			missing = append(missing, criterion)
		}
	}
	return missing
}

func reviewEvidenceRefusal(it *Item, sliceID string) error {
	missing := it.MissingEvidence()
	if len(missing) == 0 {
		return nil
	}
	return fail(CodeConflict, "%s: slice %s cannot be approved until item %s records evidence for %d of %d criteria: %s",
		ReviewEvidenceMissing, sliceID, it.ID, len(missing), len(it.Criteria), quoteList(missing))
}

func quoteList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return strings.Join(quoted, ", ")
}
