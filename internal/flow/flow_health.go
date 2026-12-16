package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	EvWorkstreamFlowHealthSet = "workstream_flow_health_set"

	FlowHealthSource        = "metronome:flow_health"
	FlowHealthDedupeKey     = "flow_key"
	FlowHealthItemAttribute = "item_id"

	FlowCheckStoppedLoops = "stopped_loops"
	FlowCheckStageAge     = "stage_age"
	FlowCheckDropStreak   = "drop_streak"
)

var FlowHealthChecks = []string{FlowCheckStoppedLoops, FlowCheckStageAge, FlowCheckDropStreak}

type FlowHealthCheck struct {
	Enabled  bool `json:"enabled"`
	OpenItem bool `json:"open_item"`
}

type FlowHealthSettings struct {
	StoppedLoops FlowHealthCheck `json:"stopped_loops"`
	StageAge     StageAgeCheck   `json:"stage_age"`
	DropStreak   FlowHealthCheck `json:"drop_streak"`
}

func (s FlowHealthSettings) Check(name string) (FlowHealthCheck, bool) {
	switch name {
	case FlowCheckStoppedLoops:
		return s.StoppedLoops, true
	case FlowCheckStageAge:
		return s.StageAge.FlowHealthCheck, true
	case FlowCheckDropStreak:
		return s.DropStreak, true
	}
	return FlowHealthCheck{}, false
}

type PartialFlowHealthCheck struct {
	Enabled  *bool `json:"enabled,omitempty"`
	OpenItem *bool `json:"open_item,omitempty"`
}

type PartialFlowHealth struct {
	StoppedLoops PartialFlowHealthCheck `json:"stopped_loops,omitzero"`
	StageAge     PartialStageAgeCheck   `json:"stage_age,omitzero"`
	DropStreak   PartialFlowHealthCheck `json:"drop_streak,omitzero"`
}

func flowHealthCheckFields(name string, own func(*PartialFlowHealth) *PartialFlowHealthCheck, value func(*FlowHealthSettings) *FlowHealthCheck) []settingField[PartialFlowHealth, FlowHealthSettings] {
	return []settingField[PartialFlowHealth, FlowHealthSettings]{
		scalarSetting("flow_health."+name+".enabled", func(p *PartialFlowHealth) **bool { return &own(p).Enabled }, func(s *FlowHealthSettings) *bool { return &value(s).Enabled }),
		scalarSetting("flow_health."+name+".open_item", func(p *PartialFlowHealth) **bool { return &own(p).OpenItem }, func(s *FlowHealthSettings) *bool { return &value(s).OpenItem }),
	}
}

var flowHealthFields = slices.Concat(
	flowHealthCheckFields(FlowCheckStoppedLoops, func(p *PartialFlowHealth) *PartialFlowHealthCheck { return &p.StoppedLoops }, func(s *FlowHealthSettings) *FlowHealthCheck { return &s.StoppedLoops }),
	flowHealthCheckFields(FlowCheckStageAge, func(p *PartialFlowHealth) *PartialFlowHealthCheck { return &p.StageAge.PartialFlowHealthCheck }, func(s *FlowHealthSettings) *FlowHealthCheck { return &s.StageAge.FlowHealthCheck }),
	stageAgeThresholdFields(),
	flowHealthCheckFields(FlowCheckDropStreak, func(p *PartialFlowHealth) *PartialFlowHealthCheck { return &p.DropStreak }, func(s *FlowHealthSettings) *FlowHealthCheck { return &s.DropStreak }),
)

func (p PartialFlowHealth) empty() bool {
	return !slices.ContainsFunc(flowHealthFields, func(field settingField[PartialFlowHealth, FlowHealthSettings]) bool { return field.present(&p) })
}

func (ws Workstream) FlowHealthSettings() FlowHealthSettings {
	return resolveSettings(flowHealthFields, FlowHealthSettings{}, ws.settingDefaults().FlowHealth, ws.OwnFlowHealth)
}

type workstreamFlowHealthSet struct {
	Workstream string            `json:"workstream"`
	FlowHealth PartialFlowHealth `json:"flow_health"`
}

func (e *Engine) SetWorkstreamFlowHealth(ctx context.Context, actor, requestID, workstream string, settings PartialFlowHealth) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if settings.empty() {
			return fail(CodeInvalid, "give at least one flow-health setting")
		}
		if err := settings.StageAge.Thresholds.normalise(); err != nil {
			return err
		}
		submitted := resolveSettings(flowHealthFields, FlowHealthSettings{}, settings)
		own := resolveSettings(flowHealthFields, FlowHealthSettings{}, ws.OwnFlowHealth)
		for _, field := range flowHealthFields {
			if field.present(&settings) && (!field.present(&ws.OwnFlowHealth) || !field.equal(&own, &submitted)) {
				d.emit(EvWorkstreamFlowHealthSet, workstreamFlowHealthSet{Workstream: workstream, FlowHealth: settings})
				return nil
			}
		}
		return nil
	})
}

func (ws *Workstream) setFlowHealth(settings PartialFlowHealth) {
	submitted := resolveSettings(flowHealthFields, FlowHealthSettings{}, settings)
	for _, field := range flowHealthFields {
		if field.present(&settings) {
			field.save(&ws.OwnFlowHealth, &submitted)
		}
	}
}

func (s *State) applyFlowHealth(e Event) error {
	var p workstreamFlowHealthSet
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	ws := s.Workstreams[p.Workstream]
	if ws == nil {
		return errUnknown("workstream", p.Workstream)
	}
	ws.setFlowHealth(p.FlowHealth)
	return nil
}

type FlowFinding struct {
	Check    string    `json:"check"`
	Key      string    `json:"key"`
	Summary  string    `json:"summary"`
	Details  string    `json:"details,omitempty"`
	Tier     int       `json:"tier"`
	Evidence []string  `json:"evidence,omitempty"`
	Renotify bool      `json:"renotify,omitempty"`
	ItemID   string    `json:"item_id,omitempty"`
	Since    time.Time `json:"since,omitzero"`
}

func (s *State) flowHealthSpec(d *decider, workstream string) WatchSpec {
	ws := s.Workstreams[workstream]
	owner := SystemActor
	if len(ws.Owners) > 0 {
		owner = ws.Owners[0]
	}
	return WatchSpec{Component: workstream, DedupeKey: FlowHealthDedupeKey, Owner: owner, Notify: d.validNotifyDefaults(workstream, FlowHealthSource)}
}

func (e *Engine) RecordFlowFindings(ctx context.Context, workstream string, findings []FlowFinding) (Result, error) {
	return e.execute(ctx, SystemActor, "", func(d *decider) error {
		r, err := d.newFlowRecorder(workstream)
		if err != nil {
			return err
		}
		if len(findings) > maxFindingsPerBatch {
			return fail(CodeInvalid, "at most %d findings per report", maxFindingsPerBatch)
		}
		for i, ff := range findings {
			if _, err := r.record(i, ff); err != nil {
				return err
			}
		}
		r.finish()
		return nil
	})
}

type flowRecorder struct {
	d          *decider
	workstream string
	settings   FlowHealthSettings
	spec       WatchSpec
	batch      *findingBatch
	recorded   map[clusterKey]Finding
	dropped    map[clusterKey]bool
}

func (d *decider) newFlowRecorder(workstream string) (*flowRecorder, error) {
	ws := d.s.Workstreams[workstream]
	if ws == nil {
		return nil, errUnknown("workstream", workstream)
	}
	if err := archivedConflict(ws); err != nil {
		return nil, err
	}
	spec := d.s.flowHealthSpec(d, workstream)
	batch := newFindingBatch(d, workstream, FlowHealthSource, spec)
	batch.renotify = map[clusterKey]bool{}
	return &flowRecorder{
		d: d, workstream: workstream, settings: ws.FlowHealthSettings(), spec: spec,
		batch: batch, recorded: map[clusterKey]Finding{}, dropped: map[clusterKey]bool{},
	}, nil
}

func (r *flowRecorder) check(i int, ff FlowFinding) (FlowHealthCheck, error) {
	check, known := r.settings.Check(ff.Check)
	if !known {
		return check, fail(CodeInvalid, "finding %d: unknown flow-health check %q", i+1, ff.Check)
	}
	if !check.Enabled {
		return check, fail(CodeInvalid, "finding %d: flow-health check %s is off", i+1, ff.Check)
	}
	if strings.TrimSpace(ff.Key) == "" {
		return check, fail(CodeInvalid, "finding %d: a flow-health finding needs a dedupe key", i+1)
	}
	return check, nil
}

func (r *flowRecorder) record(i int, ff FlowFinding) (bool, error) {
	check, err := r.check(i, ff)
	if err != nil {
		return false, err
	}
	d, batch, workstream := r.d, r.batch, r.workstream
	tier := ff.Tier
	f := Finding{Component: workstream, Summary: ff.Summary, Details: ff.Details, Evidence: ff.Evidence, Tier: &tier, Attributes: map[string]string{
		FlowHealthDedupeKey: flowHealthKey(ff), "check": ff.Check,
	}}
	if ff.ItemID != "" {
		f.Attributes[FlowHealthItemAttribute] = ff.ItemID
	}
	if err := f.validate(r.spec); err != nil {
		return false, fail(CodeInvalid, "finding %d: %s", i+1, err.(*Error).Message)
	}
	key := clusterKey{component: workstream, key: f.Attributes[FlowHealthDedupeKey]}
	batch.renotify[key] = ff.Renotify
	if !check.OpenItem {
		return batch.notify(NotifyNewCluster, key, "", f, tier), nil
	}
	acted := batch.repeatsLastFinding(key, f, r.recorded)
	skip := acted
	if !skip && batch.wouldDrop(key) {
		skip = r.dropped[key] || d.s.flowHealthDroppedRecently(workstream, key, d.now, r.spec.WindowDuration())
		r.dropped[key] = true
	}
	if !skip {
		acted = batch.record(f)
		r.recorded[key] = f
	}
	// A skipped repeat or a joined item never reaches notify through record; a notice record already sent this batch dedupes this one.
	if ff.Renotify {
		itemID := batch.opened[key]
		if it := d.s.findingCluster(workstream, FlowHealthSource, key, d.now, r.spec.WindowDuration()); itemID == "" && it != nil {
			itemID = it.ID
		}
		if batch.notify(NotifyNewCluster, key, itemID, f, tier) {
			acted = true
		}
	}
	return acted, nil
}

func (r *flowRecorder) finish() {
	if r.batch.readyFull > 0 {
		r.d.note("%d flow-health findings would have opened items while Ready is full; dropped", r.batch.readyFull)
	}
}

func flowHealthKey(ff FlowFinding) string {
	return ff.Check + "." + strings.TrimSpace(ff.Key)
}

func (b *findingBatch) repeatsLastFinding(key clusterKey, f Finding, recorded map[clusterKey]Finding) bool {
	last, ok := recorded[key]
	if !ok {
		it := b.d.s.findingCluster(b.workstream, b.source, key, b.d.now, b.spec.WindowDuration())
		if it == nil || len(it.Watch.Findings) == 0 {
			return false
		}
		last = it.Watch.Findings[len(it.Watch.Findings)-1]
	}
	return last.Summary == f.Summary && findingTier(last) == findingTier(f)
}

func (b *findingBatch) wouldDrop(key clusterKey) bool {
	itemID := b.opened[key]
	if itemID == "" {
		if it := b.d.s.findingCluster(b.workstream, b.source, key, b.d.now, b.spec.WindowDuration()); it != nil {
			itemID = it.ID
		}
	}
	if itemID == "" {
		return b.readyRoom <= 0
	}
	return b.stored(itemID) >= maxFindingsPerItem
}

func (s *State) flowHealthDroppedRecently(workstream string, key clusterKey, now time.Time, window time.Duration) bool {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return false
	}
	since := now.Add(-window)
	return slices.ContainsFunc(ws.flowHealthDrops, func(m noticeMark) bool {
		return m.Component == key.component && m.Key == key.key && m.At.After(since)
	})
}

func (s *State) noticeMarks(workstream, source string) []noticeMark {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return nil
	}
	if source == FlowHealthSource {
		return ws.flowHealthNotices
	}
	if stored := ws.Sources[source]; stored != nil {
		return stored.notices
	}
	return nil
}

func (ws *Workstream) recordFlowHealthNotice(p WatchNotice, at time.Time) {
	ws.flowHealthNotices = appendFlowHealthMark(ws.flowHealthNotices, noticeMark{Component: p.Component, Key: p.Key, At: at})
}

func (ws *Workstream) recordFlowHealthDrop(p findingsDropped, at time.Time) {
	ws.flowHealthDrops = appendFlowHealthMark(ws.flowHealthDrops, noticeMark{Component: p.Component, Key: p.Key, At: at})
}

func appendFlowHealthMark(marks []noticeMark, mark noticeMark) []noticeMark {
	since := mark.At.Add(-DefaultWatchWindow)
	marks = slices.DeleteFunc(slices.Clone(marks), func(m noticeMark) bool { return !m.At.After(since) })
	marks = append(marks, mark)
	if len(marks) > maxNoticeMarks {
		marks = marks[len(marks)-maxNoticeMarks:]
	}
	return marks
}
