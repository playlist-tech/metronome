package flow

import (
	"encoding/json"
	"strings"
	"time"
)

const EvFeatureFlagRecorded = "feature_flag_recorded"

// FeatureFlagDeclaration is the one feature_flag a plan may name.
type FeatureFlagDeclaration struct {
	Key     string `json:"key"`
	Project string `json:"project,omitempty"`
	Owner   string `json:"owner,omitempty"`
}

// FeatureFlagRecord is the feature_flag recorded on an item and its planned release; state and link follow the
// latest done action on its key.
type FeatureFlagRecord struct {
	Key        string    `json:"key"`
	Project    string    `json:"project,omitempty"`
	Owner      string    `json:"owner"`
	State      string    `json:"state,omitempty"`
	Link       string    `json:"link,omitempty"`
	RecordedBy string    `json:"recorded_by"`
	RecordedAt time.Time `json:"recorded_at"`
	Action     string    `json:"action,omitempty"`
	UpdatedBy  string    `json:"updated_by,omitempty"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
}

type featureFlagRecorded struct {
	ItemID string `json:"item_id"`
	FeatureFlagDeclaration
}

func (f FeatureFlagDeclaration) Validate() error {
	if strings.TrimSpace(f.Key) == "" {
		return fail(CodeInvalid, "a plan's feature_flag needs a key")
	}
	for _, field := range []struct {
		name, text string
		limit      int
	}{{"key", f.Key, 200}, {"project", f.Project, 200}, {"owner", f.Owner, 100}} {
		if err := checkFeatureFlagText(field.name, field.text, field.limit); err != nil {
			return err
		}
	}
	return nil
}

// declareFeatureFlag checks the plan's feature_flag and holds it for the proposal this decision emits.
func (d *decider) declareFeatureFlag(it *Item, declared *FeatureFlagDeclaration) error {
	if declared == nil {
		return nil
	}
	flag := *declared
	if flag.Owner == "" {
		flag.Owner = it.Owner
	}
	if err := flag.Validate(); err != nil {
		return err
	}
	if flag.Owner != it.Owner {
		if err := d.ownerCanAct(it.Workstream, flag.Owner); err != nil {
			return fail(CodeInvalid, "feature_flag owner %s has no role in workstream %s", flag.Owner, it.Workstream)
		}
	}
	if d.planFeatureFlags == nil {
		d.planFeatureFlags = map[string]*FeatureFlagDeclaration{}
	}
	d.planFeatureFlags[it.ID] = &flag
	return nil
}

// recordFeatureFlag records the approved plan's feature_flag on the item, taking the provider project from the
// workstream's bound provider when the plan names none.
func (d *decider) recordFeatureFlag(it *Item) {
	declared, ok := d.planFeatureFlags[it.ID]
	if !ok {
		declared = it.ProposedFeatureFlag
	}
	if declared == nil {
		return
	}
	flag := *declared
	if ws := d.s.Workstreams[it.Workstream]; flag.Project == "" && ws != nil && ws.featureFlagPublisher() != nil {
		flag.Project = ws.featureFlagPublisher().Params["project"]
	}
	d.emit(EvFeatureFlagRecorded, featureFlagRecorded{ItemID: it.ID, FeatureFlagDeclaration: flag})
	if d.featureFlagRecords == nil {
		d.featureFlagRecords = map[string]FeatureFlagDeclaration{}
	}
	d.featureFlagRecords[it.ID] = flag
}

// featureFlagOf is the item's recorded feature_flag, including one this decision records.
func (d *decider) featureFlagOf(it *Item) *FeatureFlagDeclaration {
	if flag, ok := d.featureFlagRecords[it.ID]; ok {
		return &flag
	}
	if it.FeatureFlag == nil {
		return nil
	}
	return &FeatureFlagDeclaration{Key: it.FeatureFlag.Key, Project: it.FeatureFlag.Project, Owner: it.FeatureFlag.Owner}
}

func (s *State) applyFeatureFlagRecorded(e Event) error {
	var p featureFlagRecorded
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	record := FeatureFlagRecord{Key: p.Key, Project: p.Project, Owner: p.Owner, RecordedBy: e.Actor, RecordedAt: e.At}
	it.FeatureFlag, it.ProposedFeatureFlag = carryFeatureFlagState(record, it.FeatureFlag), nil
	if r := s.PlannedReleases[it.PlannedRelease]; r != nil && (r.FeatureFlag == nil || r.FeatureFlag.Key == record.Key) {
		r.FeatureFlag = carryFeatureFlagState(record, r.FeatureFlag)
	}
	return nil
}

// carryFeatureFlagState is record with the known state and link, and the action that set them, of current when
// current names the same key, so recording the same flag again does not forget what the provider last reported.
func carryFeatureFlagState(record FeatureFlagRecord, current *FeatureFlagRecord) *FeatureFlagRecord {
	if current != nil && current.Key == record.Key {
		record.State, record.Link = current.State, current.Link
		record.Action, record.UpdatedBy, record.UpdatedAt = current.Action, current.UpdatedBy, current.UpdatedAt
	}
	return &record
}

// updateFeatureFlagRecords carries a done action's state and link, and who reported it and when, onto the records
// of its item and that item's planned release that name the action's key.
func (s *State) updateFeatureFlagRecords(run *FeatureFlagRun, e Event) {
	if run.Result == nil || !run.Result.Succeeded() {
		return
	}
	update := func(current *FeatureFlagRecord) *FeatureFlagRecord {
		if current == nil || current.Key != run.Request.Key {
			return current
		}
		next := *current
		if run.Result.State != "" {
			next.State = run.Result.State
		}
		if run.Result.Link != "" {
			next.Link = run.Result.Link
		}
		next.Action, next.UpdatedBy, next.UpdatedAt = run.ID, e.Actor, e.At
		return &next
	}
	it := s.Items[run.ItemID]
	if it == nil {
		return
	}
	it.FeatureFlag = update(it.FeatureFlag)
	if r := s.PlannedReleases[it.PlannedRelease]; r != nil {
		r.FeatureFlag = update(r.FeatureFlag)
	}
}
