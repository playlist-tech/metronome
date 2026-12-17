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
	EvFlowHealthNotified      = "flow_health_notified"

	FlowHealthSource        = "metronome:flow_health"
	FlowHealthDedupeKey     = "flow_key"
	FlowHealthItemAttribute = "item_id"

	FlowCheckStoppedLoops  = "stopped_loops"
	FlowCheckStageAge      = "stage_age"
	FlowCheckDropStreak    = "drop_streak"
	FlowCheckNoRunner      = "no_runner"
	FlowCheckSubmittedNoPR = "submitted_no_pr"
)

var FlowHealthChecks = []string{FlowCheckStoppedLoops, FlowCheckStageAge, FlowCheckDropStreak, FlowCheckNoRunner, FlowCheckSubmittedNoPR}

type FlowHealthCheck struct {
	Enabled  bool `json:"enabled"`
	OpenItem bool `json:"open_item"`
}

type DropStreakCheck struct {
	FlowHealthCheck
	Threshold int `json:"threshold"`
}

type FlowHealthSettings struct {
	StoppedLoops  FlowHealthCheck    `json:"stopped_loops"`
	StageAge      StageAgeCheck      `json:"stage_age"`
	DropStreak    DropStreakCheck    `json:"drop_streak"`
	NoRunner      FlowHealthCheck    `json:"no_runner"`
	SubmittedNoPR SubmittedNoPRCheck `json:"submitted_no_pr"`
}

var defaultFlowHealthSettings = FlowHealthSettings{DropStreak: DropStreakCheck{Threshold: DefaultDropStreakThreshold}}

func (s FlowHealthSettings) Check(name string) (FlowHealthCheck, bool) {
	switch name {
	case FlowCheckStoppedLoops:
		return s.StoppedLoops, true
	case FlowCheckStageAge:
		return s.StageAge.FlowHealthCheck, true
	case FlowCheckDropStreak:
		return s.DropStreak.FlowHealthCheck, true
	case FlowCheckNoRunner:
		return s.NoRunner, true
	case FlowCheckSubmittedNoPR:
		return s.SubmittedNoPR.FlowHealthCheck, true
	}
	return FlowHealthCheck{}, false
}

type PartialFlowHealthCheck struct {
	Enabled  *bool `json:"enabled,omitempty"`
	OpenItem *bool `json:"open_item,omitempty"`
}

type PartialDropStreakCheck struct {
	PartialFlowHealthCheck
	Threshold *int `json:"threshold,omitempty"`
}

type PartialFlowHealth struct {
	StoppedLoops  PartialFlowHealthCheck    `json:"stopped_loops,omitzero"`
	StageAge      PartialStageAgeCheck      `json:"stage_age,omitzero"`
	DropStreak    PartialDropStreakCheck    `json:"drop_streak,omitzero"`
	NoRunner      PartialFlowHealthCheck    `json:"no_runner,omitzero"`
	SubmittedNoPR PartialSubmittedNoPRCheck `json:"submitted_no_pr,omitzero"`
}

func (p PartialFlowHealth) Check() (string, error) {
	if t := p.DropStreak.Threshold; t != nil && (*t < 1 || *t > maxDropStreakThreshold) {
		return "flow_health.drop_streak.threshold", fail(CodeInvalid, "flow_health.drop_streak.threshold must be 1 to %d", maxDropStreakThreshold)
	}
	return "", nil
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
	flowHealthCheckFields(FlowCheckDropStreak, func(p *PartialFlowHealth) *PartialFlowHealthCheck { return &p.DropStreak.PartialFlowHealthCheck }, func(s *FlowHealthSettings) *FlowHealthCheck { return &s.DropStreak.FlowHealthCheck }),
	[]settingField[PartialFlowHealth, FlowHealthSettings]{
		scalarSetting("flow_health.drop_streak.threshold", func(p *PartialFlowHealth) **int { return &p.DropStreak.Threshold }, func(s *FlowHealthSettings) *int { return &s.DropStreak.Threshold }),
	},
	flowHealthCheckFields(FlowCheckNoRunner, func(p *PartialFlowHealth) *PartialFlowHealthCheck { return &p.NoRunner }, func(s *FlowHealthSettings) *FlowHealthCheck { return &s.NoRunner }),
	flowHealthCheckFields(FlowCheckSubmittedNoPR, func(p *PartialFlowHealth) *PartialFlowHealthCheck { return &p.SubmittedNoPR.PartialFlowHealthCheck }, func(s *FlowHealthSettings) *FlowHealthCheck { return &s.SubmittedNoPR.FlowHealthCheck }),
	[]settingField[PartialFlowHealth, FlowHealthSettings]{
		scalarSetting("flow_health.submitted_no_pr.threshold", func(p *PartialFlowHealth) **string { return &p.SubmittedNoPR.Threshold }, func(s *FlowHealthSettings) *string { return &s.SubmittedNoPR.Threshold }),
	},
)

func (p PartialFlowHealth) empty() bool {
	return !slices.ContainsFunc(flowHealthFields, func(field settingField[PartialFlowHealth, FlowHealthSettings]) bool { return field.present(&p) })
}

func (ws Workstream) FlowHealthSettings() FlowHealthSettings {
	return resolveSettings(flowHealthFields, defaultFlowHealthSettings, ws.settingDefaults().FlowHealth, ws.OwnFlowHealth)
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
		if _, err := settings.Check(); err != nil {
			return err
		}
		if err := settings.StageAge.Thresholds.normalise(); err != nil {
			return err
		}
		if err := settings.SubmittedNoPR.normalise(); err != nil {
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

// MaxFlowFindingsPerBatch is the most findings RecordFlowFindings accepts in one call.
const MaxFlowFindingsPerBatch = maxFindingsPerBatch

type FlowFinding struct {
	Check    string    `json:"check"`
	Key      string    `json:"key"`
	Summary  string    `json:"summary"`
	Details  string    `json:"details,omitempty"`
	Tier     int       `json:"tier"`
	ItemID   string    `json:"item_id,omitempty"`
	Evidence []string  `json:"evidence,omitempty"`
	Renotify bool      `json:"renotify,omitempty"`
	Since    time.Time `json:"since,omitzero"`
	// A notify-only finding with an Occurrence notifies once per occurrence rather than once per window.
	Occurrence string `json:"occurrence,omitempty"`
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
			if err := r.record(i, ff); err != nil {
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
	occurred   map[clusterKey]string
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
	batch.silenced = map[clusterKey]bool{}
	return &flowRecorder{
		d: d, workstream: workstream, settings: ws.FlowHealthSettings(), spec: spec,
		batch: batch, recorded: map[clusterKey]Finding{}, dropped: map[clusterKey]bool{}, occurred: map[clusterKey]string{},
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

func (r *flowRecorder) finding(i int, ff FlowFinding) (FlowHealthCheck, Finding, clusterKey, error) {
	check, err := r.check(i, ff)
	if err != nil {
		return check, Finding{}, clusterKey{}, err
	}
	tier := ff.Tier
	f := Finding{Component: r.workstream, Summary: ff.Summary, Details: ff.Details, Evidence: ff.Evidence, Tier: &tier, Attributes: map[string]string{
		FlowHealthDedupeKey: flowHealthKey(ff), "check": ff.Check,
	}}
	if ff.ItemID != "" {
		f.Attributes[FlowHealthItemAttribute] = ff.ItemID
	}
	if err := f.validate(r.spec); err != nil {
		return check, f, clusterKey{}, fail(CodeInvalid, "finding %d: %s", i+1, err.(*Error).Message)
	}
	return check, f, clusterKey{component: r.workstream, key: f.Attributes[FlowHealthDedupeKey]}, nil
}

func (r *flowRecorder) record(i int, ff FlowFinding) error {
	check, f, key, err := r.finding(i, ff)
	if err != nil {
		return err
	}
	d, batch, workstream, tier := r.d, r.batch, r.workstream, ff.Tier
	batch.renotify[key] = ff.Renotify
	if !check.OpenItem {
		if ff.Occurrence != "" {
			if r.occurred[key] == ff.Occurrence || d.s.flowHealthDelivered(workstream, key, ff.Occurrence) {
				return nil
			}
			r.occurred[key] = ff.Occurrence
		}
		batch.notifyAbout(NotifyNewCluster, key, "", f, tier, ff.ItemID, ff.Occurrence)
		return nil
	}
	skip := batch.repeatsLastFinding(key, f, r.recorded)
	if !skip && batch.wouldDrop(key) {
		skip = r.dropped[key] || d.s.flowHealthDroppedRecently(workstream, key, d.now, r.spec.WindowDuration())
		r.dropped[key] = true
	}
	if !skip {
		batch.record(f)
		r.recorded[key] = f
	}
	// A skipped repeat or a joined item never reaches notify through record; a notice record already sent this batch dedupes this one.
	if ff.Renotify {
		batch.notify(NotifyNewCluster, key, r.clusterItem(key), f, tier)
	}
	return nil
}

func (r *flowRecorder) clusterItem(key clusterKey) string {
	if itemID := r.batch.opened[key]; itemID != "" {
		return itemID
	}
	if it := r.d.s.findingCluster(r.workstream, FlowHealthSource, key, r.d.now, r.spec.WindowDuration()); it != nil {
		return it.ID
	}
	return ""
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

// recordFlowHealthNotice stores the window mark, with its occurrence, when a notice is decided. The occurrence mark
// that dedupes a streak is stored separately, by recordFlowHealthOccurrence, once a notifier has delivered the notice.
func (ws *Workstream) recordFlowHealthNotice(p WatchNotice, at time.Time) {
	ws.flowHealthNotices = appendFlowHealthMark(ws.flowHealthNotices, noticeMark{Component: p.Component, Key: p.Key, Occurrence: p.Occurrence, At: at})
}

func (ws *Workstream) recordFlowHealthOccurrence(p flowHealthNotified, at time.Time) {
	since := at.Add(-DefaultWatchWindow)
	marks := slices.DeleteFunc(slices.Clone(ws.flowHealthFired), func(m occurrenceMark) bool {
		return m.Component == p.Component && m.Key == p.Key && (m.Occurrence == p.Occurrence || !m.At.After(since))
	})
	marks = append(marks, occurrenceMark{Component: p.Component, Key: p.Key, Occurrence: p.Occurrence, At: at})
	if len(marks) > maxNoticeMarks {
		marks = marks[len(marks)-maxNoticeMarks:]
	}
	ws.flowHealthFired = marks
}

type flowHealthNotified struct {
	Workstream string `json:"workstream"`
	Component  string `json:"component"`
	Key        string `json:"key"`
	Occurrence string `json:"occurrence"`
}

// RecordFlowHealthNotified marks a notify-only finding's occurrence as delivered, so later rounds stop
// notifying about it. The caller records it only after a notifier has sent the notice: a notice whose
// delivery failed leaves no mark and fires again once its 24-hour window mark expires.
func (e *Engine) RecordFlowHealthNotified(ctx context.Context, workstream, component, key, occurrence string) (Result, error) {
	return e.execute(ctx, SystemActor, "", func(d *decider) error {
		ws := d.s.Workstreams[workstream]
		if ws == nil {
			return errUnknown("workstream", workstream)
		}
		if err := archivedConflict(ws); err != nil {
			return err
		}
		if strings.TrimSpace(key) == "" || occurrence == "" {
			return fail(CodeInvalid, "a delivered flow-health notice needs a key and an occurrence")
		}
		if d.s.flowHealthDelivered(workstream, clusterKey{component: component, key: key}, occurrence) {
			return nil
		}
		d.emit(EvFlowHealthNotified, flowHealthNotified{Workstream: workstream, Component: component, Key: key, Occurrence: occurrence})
		return nil
	})
}

type occurrenceMark struct {
	Component  string
	Key        string
	Occurrence string
	At         time.Time
}

func (s *State) flowHealthDelivered(workstream string, key clusterKey, occurrence string) bool {
	ws := s.Workstreams[workstream]
	if ws == nil || occurrence == "" {
		return false
	}
	return slices.ContainsFunc(ws.flowHealthFired, func(m occurrenceMark) bool {
		return m.Component == key.component && m.Key == key.key && m.Occurrence == occurrence
	})
}

// flowHealthNoticeDeliveredSince reports whether a notifier delivered a notice for the key at or after since.
func (s *State) flowHealthNoticeDeliveredSince(workstream string, key clusterKey, since time.Time) bool {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return false
	}
	return slices.ContainsFunc(ws.flowHealthFired, func(m occurrenceMark) bool {
		return m.Component == key.component && m.Key == key.key && !m.At.Before(since)
	})
}

// FlowFindingDelivered reports whether a notifier has already delivered the finding's occurrence.
func (s *State) FlowFindingDelivered(workstream string, f FlowFinding) bool {
	if f.Occurrence == "" {
		return false
	}
	key := clusterKey{component: workstream, key: f.Check + "." + strings.TrimSpace(f.Key)}
	return s.flowHealthDelivered(workstream, key, f.Occurrence)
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
