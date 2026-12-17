package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	EvFlowFindingsHeld = "flow_findings_held"

	StageAgeOff = "off"

	minStageAgeThreshold = time.Minute
	maxStageAgeThreshold = 720 * time.Hour
	maxStageAgeRefBytes  = 100
)

type StageAgeThresholds struct {
	Backlog string `json:"backlog,omitempty"`
	Refine  string `json:"refine,omitempty"`
	Plan    string `json:"plan,omitempty"`
	Execute string `json:"execute,omitempty"`
	Test    string `json:"test,omitempty"`
	Review  string `json:"review,omitempty"`
	Deploy  string `json:"deploy,omitempty"`
	Release string `json:"release,omitempty"`
}

type PartialStageAgeThresholds struct {
	Backlog *string `json:"backlog,omitempty"`
	Refine  *string `json:"refine,omitempty"`
	Plan    *string `json:"plan,omitempty"`
	Execute *string `json:"execute,omitempty"`
	Test    *string `json:"test,omitempty"`
	Review  *string `json:"review,omitempty"`
	Deploy  *string `json:"deploy,omitempty"`
	Release *string `json:"release,omitempty"`
}

type StageAgeCheck struct {
	FlowHealthCheck
	Thresholds StageAgeThresholds `json:"thresholds"`
}

type PartialStageAgeCheck struct {
	PartialFlowHealthCheck
	Thresholds PartialStageAgeThresholds `json:"thresholds,omitzero"`
}

func (t *StageAgeThresholds) stage(name string) *string {
	switch name {
	case StageBacklog:
		return &t.Backlog
	case StageRefine:
		return &t.Refine
	case StagePlan:
		return &t.Plan
	case StageExecute:
		return &t.Execute
	case StageTest:
		return &t.Test
	case StageReview:
		return &t.Review
	case StageDeploy:
		return &t.Deploy
	case StageRelease:
		return &t.Release
	}
	return nil
}

func (t *PartialStageAgeThresholds) stage(name string) **string {
	switch name {
	case StageBacklog:
		return &t.Backlog
	case StageRefine:
		return &t.Refine
	case StagePlan:
		return &t.Plan
	case StageExecute:
		return &t.Execute
	case StageTest:
		return &t.Test
	case StageReview:
		return &t.Review
	case StageDeploy:
		return &t.Deploy
	case StageRelease:
		return &t.Release
	}
	return nil
}

func (t StageAgeThresholds) Threshold(stage string) (time.Duration, bool) {
	value := t.stage(stage)
	if value == nil || *value == "" || *value == StageAgeOff {
		return 0, false
	}
	threshold, err := time.ParseDuration(*value)
	return threshold, err == nil && threshold > 0
}

func stageAgeThresholdFields() []settingField[PartialFlowHealth, FlowHealthSettings] {
	fields := make([]settingField[PartialFlowHealth, FlowHealthSettings], 0, len(StageVocabulary))
	for _, stage := range StageVocabulary {
		fields = append(fields, scalarSetting("flow_health.stage_age.thresholds."+stage,
			func(p *PartialFlowHealth) **string { return p.StageAge.Thresholds.stage(stage) },
			func(s *FlowHealthSettings) *string { return s.StageAge.Thresholds.stage(stage) }))
	}
	return fields
}

func (t *PartialStageAgeThresholds) normalise() error {
	for _, stage := range StageVocabulary {
		value := t.stage(stage)
		if *value == nil {
			continue
		}
		normal, err := normaliseStageAgeThreshold(**value)
		if err != nil {
			return fail(CodeInvalid, "flow_health.stage_age.thresholds.%s %s", stage, err)
		}
		*value = &normal
	}
	return nil
}

func normaliseStageAgeThreshold(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == StageAgeOff {
		return StageAgeOff, nil
	}
	threshold, err := time.ParseDuration(value)
	if err != nil || threshold < minStageAgeThreshold || threshold > maxStageAgeThreshold || threshold%time.Minute != 0 {
		return "", fmt.Errorf("must be off or a whole-minute duration from 1m to 720h")
	}
	return threshold.String(), nil
}

type stageMark struct {
	Stage string
	At    time.Time
}

func (s *State) itemBoardStage(it *Item) string {
	switch it.Status {
	case ItemReady:
		return StageBacklog
	case ItemRefining:
		return StageRefine
	case ItemPlanning:
		return StagePlan
	case ItemDeploying:
		return StageDeploy
	case ItemAwaitingRelease:
		if s.usesStage(it.Workstream, StageDeploy) {
			return StageDeploy
		}
		return StageRelease
	case ItemReleasing:
		return StageRelease
	}
	return ""
}

func (s *State) sliceBoardStage(sl *Slice) string {
	switch sl.Status {
	case SliceRunning, SliceFlagged, SliceStalled:
		return StageExecute
	case SliceQueued:
		if sl.HoldsExecute {
			return StageExecute
		}
	case SliceSubmitted, SlicePROpen:
		if s.usesStage(sl.Workstream, StageTest) {
			return StageTest
		}
		return StageReview
	case SliceInReview, SliceApproved:
		return StageReview
	}
	return ""
}

func (s *State) markStages(at time.Time) {
	for id, it := range s.Items {
		markStage(s.itemStages, id, s.itemBoardStage(it), at)
	}
	for id, sl := range s.Slices {
		markStage(s.sliceStages, id, s.sliceBoardStage(sl), at)
	}
	for id := range s.itemStages {
		if s.Items[id] == nil {
			delete(s.itemStages, id)
		}
	}
	for id := range s.sliceStages {
		if s.Slices[id] == nil {
			delete(s.sliceStages, id)
		}
	}
}

func markStage(marks map[string]stageMark, id, stage string, at time.Time) {
	if stage == "" {
		delete(marks, id)
		return
	}
	if marks[id].Stage != stage {
		marks[id] = stageMark{Stage: stage, At: at}
	}
}

func (s *State) StageAgeFindings(workstream string, now time.Time) []FlowFinding {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return nil
	}
	thresholds := ws.FlowHealthSettings().StageAge.Thresholds
	asked := map[string]bool{}
	for _, wait := range s.openWaits(workstream) {
		if wait.Kind != "ask" {
			continue
		}
		if wait.SliceID != "" {
			asked[wait.SliceID] = true
		} else {
			asked[wait.ItemID] = true
		}
	}
	var findings []FlowFinding
	add := func(id string, it *Item, slice *Slice, mark stageMark) {
		threshold, on := thresholds.Threshold(mark.Stage)
		age := now.Sub(mark.At)
		if !on || age <= threshold || asked[id] || asked[it.ID] || it.Source == FlowHealthSource {
			return
		}
		subject := stageAgeRef(it)
		details := fmt.Sprintf("Item %s has been in %s since %s.", it.ID, stageTitle(mark.Stage), mark.At.UTC().Format(time.RFC3339))
		if slice != nil {
			subject += fmt.Sprintf(" slice %d", slice.Seq)
			details = fmt.Sprintf("Slice %s of item %s has been in %s since %s.", slice.ID, it.ID, stageTitle(mark.Stage), mark.At.UTC().Format(time.RFC3339))
		}
		findings = append(findings, FlowFinding{
			Check: FlowCheckStageAge, Key: id, Tier: 1, ItemID: it.ID, Since: mark.At,
			Summary: fmt.Sprintf("%s in %s for %s, threshold %s, no open ask", subject, stageTitle(mark.Stage), shortDuration(age), shortDuration(threshold)),
			Details: details + " No open ask on it accounts for the wait.",
		})
	}
	for id, mark := range s.itemStages {
		if it := s.Items[id]; it != nil && it.Workstream == workstream {
			add(id, it, nil, mark)
		}
	}
	for id, mark := range s.sliceStages {
		if sl := s.Slices[id]; sl != nil && sl.Workstream == workstream {
			if it := s.Items[sl.ItemID]; it != nil {
				add(id, it, sl, mark)
			}
		}
	}
	slices.SortFunc(findings, func(a, b FlowFinding) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return findings
}

func stageAgeRef(it *Item) string {
	ref := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, it.Ref))
	if ref == "" || HoldsRunToken(ref) {
		ref = it.ID
	}
	if len(ref) <= maxStageAgeRefBytes {
		return ref
	}
	cut := maxStageAgeRefBytes
	for cut > 0 && !utf8.RuneStart(ref[cut]) {
		cut--
	}
	return ref[:cut] + "…"
}

func stageTitle(stage string) string {
	if stage == "" {
		return stage
	}
	return strings.ToUpper(stage[:1]) + stage[1:]
}

func shortDuration(d time.Duration) string {
	d = d.Truncate(time.Minute)
	hours, minutes := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case hours > 0 && minutes > 0:
		return fmt.Sprintf("%dh%dm", hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dm", minutes)
}

const (
	heldFlowItem   = "item"
	heldFlowNotice = "notice"
)

// heldFlowFinding holds one outcome of a finding, Part naming it; an empty Part holds both.
type heldFlowFinding struct {
	Key    string    `json:"key"`
	Since  time.Time `json:"since"`
	Part   string    `json:"part,omitempty"`
	ItemID string    `json:"item_id,omitempty"`
}

type flowFindingsHeld struct {
	Workstream string            `json:"workstream"`
	Held       []heldFlowFinding `json:"held,omitempty"`
	Cleared    []string          `json:"cleared,omitempty"`
}

type flowHold struct {
	Since  time.Time
	Item   bool
	Notice bool
	ItemID string
}

func (h flowHold) done(openItem bool) bool {
	return h.Notice && (h.Item || !openItem)
}

// SkippedFlowFindings is returned by RecordHeldFlowFindings, alongside the result it committed for the other
// findings, when some findings could not be recorded.
type SkippedFlowFindings struct{ Errs []error }

func (e *SkippedFlowFindings) Error() string { return errors.Join(e.Errs...).Error() }

func (e *SkippedFlowFindings) Unwrap() []error { return e.Errs }

// RecordHeldFlowFindings records a held check's firing findings and clears the holds of those that stopped firing.
// A finding has two outcomes, each held on its own once done: its Backlog item, when open_item is on, once the item
// exists, and its notice once HoldDeliveredFlowFindings reports it delivered. Each call works only on the outcomes
// still missing. A finding named in waiting has its notice in back-off, so only its item is worked on. At most
// maxFindingsPerBatch findings that write an event are worked on per call, oldest first; the result counts the
// findings left for a later call in FlowFindingsHeldBack. FlowFindingsUnworked keys those and the findings skipped.
func (e *Engine) RecordHeldFlowFindings(ctx context.Context, workstream, check string, findings []FlowFinding, waiting []string) (Result, error) {
	var skipped []error
	var heldBack int
	var unworked []string
	res, err := e.execute(ctx, SystemActor, "", func(d *decider) error {
		skipped, heldBack, unworked = nil, 0, nil
		r, err := d.newFlowRecorder(workstream)
		if err != nil {
			return err
		}
		setting, known := r.settings.Check(check)
		if !known {
			return fail(CodeInvalid, "unknown flow-health check %q", check)
		}
		if len(findings) > 0 && !setting.Enabled {
			return fail(CodeInvalid, "flow-health check %s is off", check)
		}
		current := map[string]FlowFinding{}
		var order []string
		for i, ff := range findings {
			if ff.Check != check {
				return fail(CodeInvalid, "finding %d: check %q is not %s", i+1, ff.Check, check)
			}
			key := flowHealthKey(ff)
			if _, seen := current[key]; !seen {
				current[key] = ff
				order = append(order, key)
			}
		}
		event := flowFindingsHeld{Workstream: workstream}
		ws := d.s.Workstreams[workstream]
		for _, key := range slices.Sorted(maps.Keys(ws.flowHealthHeld)) {
			if !strings.HasPrefix(key, check+".") {
				continue
			}
			if ff, firing := current[key]; !firing || !setting.Enabled || !ff.Since.Equal(ws.flowHealthHeld[key].Since) {
				event.Cleared = append(event.Cleared, key)
			}
		}
		// The clears apply before a new episode's events, so they cannot delete the drop or notice marks it writes.
		if len(event.Cleared) > 0 {
			d.emit(EvFlowFindingsHeld, event)
			event.Cleared = nil
		}
		reported := 0
		for i, key := range order {
			ff := current[key]
			hold := ws.flowHealthHeld[key]
			if !hold.Since.Equal(ff.Since) {
				hold = flowHold{}
			}
			if hold.done(setting.OpenItem) {
				continue
			}
			needItem, needNotice := setting.OpenItem && !hold.Item, !hold.Notice
			deferred := slices.Contains(waiting, key)
			if deferred {
				if !needItem {
					continue
				}
				needNotice = false
			}
			if reported >= maxFindingsPerBatch {
				heldBack++
				unworked = append(unworked, key)
				continue
			}
			wrote := len(d.events)
			itemID, item, notice, err := r.recordHeld(i, ff, hold.ItemID, needItem, needNotice)
			if err != nil {
				skipped = append(skipped, err)
				unworked = append(unworked, key)
				continue
			}
			// A finding that wrote nothing, being muted, without a target or waiting on Ready, leaves its place to later ones.
			if len(d.events) > wrote {
				reported++
			}
			switch {
			case item && notice && !deferred:
				event.Held = append(event.Held, heldFlowFinding{Key: key, Since: ff.Since, ItemID: itemID})
			case item:
				event.Held = append(event.Held, heldFlowFinding{Key: key, Since: ff.Since, Part: heldFlowItem, ItemID: itemID})
			}
		}
		r.finish()
		if len(event.Held) > 0 {
			d.emit(EvFlowFindingsHeld, event)
		}
		return nil
	})
	if err == nil {
		res.FlowFindingsHeldBack, res.FlowFindingsUnworked = heldBack, unworked
	}
	if err != nil || len(skipped) == 0 {
		return res, err
	}
	return res, &SkippedFlowFindings{Errs: skipped}
}

// recordHeld works on the outcomes a held finding still needs and reports those now done, with the item it opened or
// joined. A notice is done only once delivered, except when the finding joins the item an earlier episode opened
// and a notifier delivered that episode's notice, which notifies only on a tier escalation. A joined finding whose
// earlier notice was never delivered still owes its notice. A notice names heldItem, the item an earlier round opened, so a retry
// still links it after that item has aged out of the clustering window.
func (r *flowRecorder) recordHeld(i int, ff FlowFinding, heldItem string, needItem, needNotice bool) (itemID string, item, notice bool, err error) {
	_, f, key, err := r.finding(i, ff)
	if err != nil {
		return "", false, false, err
	}
	batch := r.batch
	batch.renotify[key] = true
	batch.silenced[key] = !needNotice
	if needItem {
		switch existing := r.clusterItem(key); {
		case existing != "":
			if batch.stored(existing) < maxFindingsPerItem {
				batch.record(f)
			}
			// The notice is done only when a notifier delivered an earlier episode's. Otherwise it is still owed, and
			// is sent now and held only once delivered, so an earlier episode's undelivered notice is not lost.
			if !needNotice || r.d.s.flowHealthNoticeDeliveredSince(r.workstream, key, r.d.now.Add(-r.spec.WindowDuration())) {
				return existing, true, true, nil
			}
			batch.notify(NotifyNewCluster, key, existing, f, ff.Tier)
			return existing, true, false, nil
		case batch.readyRoom <= 0:
			if !r.dropped[key] && !r.d.s.flowHealthDroppedRecently(r.workstream, key, r.d.now, r.spec.WindowDuration()) {
				batch.record(f)
			}
			r.dropped[key] = true
		default:
			item = batch.record(f)
		}
	}
	itemID = heldItem
	if itemID == "" {
		itemID = r.clusterItem(key)
	}
	if needNotice {
		batch.notify(NotifyNewCluster, key, itemID, f, ff.Tier)
	}
	return itemID, item, false, nil
}

// HoldDeliveredFlowFindings holds the notices a notifier delivered, so later rounds stop notifying about them.
func (e *Engine) HoldDeliveredFlowFindings(ctx context.Context, workstream, check string, findings []FlowFinding) (Result, error) {
	return e.execute(ctx, SystemActor, "", func(d *decider) error {
		ws := d.s.Workstreams[workstream]
		if ws == nil {
			return errUnknown("workstream", workstream)
		}
		if err := archivedConflict(ws); err != nil {
			return err
		}
		event := flowFindingsHeld{Workstream: workstream}
		for i, ff := range findings {
			if ff.Check != check {
				return fail(CodeInvalid, "finding %d: check %q is not %s", i+1, ff.Check, check)
			}
			key := flowHealthKey(ff)
			hold := ws.flowHealthHeld[key]
			if (hold.Notice && hold.Since.Equal(ff.Since)) || slices.ContainsFunc(event.Held, func(h heldFlowFinding) bool { return h.Key == key }) {
				continue
			}
			event.Held = append(event.Held, heldFlowFinding{Key: key, Since: ff.Since, Part: heldFlowNotice})
		}
		if len(event.Held) > 0 {
			d.emit(EvFlowFindingsHeld, event)
		}
		return nil
	})
}

func (s *State) HoldsFlowFindings(workstream, check string) bool {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return false
	}
	for key := range ws.flowHealthHeld {
		if strings.HasPrefix(key, check+".") {
			return true
		}
	}
	return false
}

func (s *State) applyFlowFindingsHeld(e Event) error {
	var p flowFindingsHeld
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	ws := s.Workstreams[p.Workstream]
	if ws == nil {
		return errUnknown("workstream", p.Workstream)
	}
	held := maps.Clone(ws.flowHealthHeld)
	if held == nil {
		held = map[string]flowHold{}
	}
	for _, key := range p.Cleared {
		delete(held, key)
		cleared := func(m noticeMark) bool { return m.Component == p.Workstream && m.Key == key }
		ws.flowHealthNotices = slices.DeleteFunc(slices.Clone(ws.flowHealthNotices), cleared)
		ws.flowHealthDrops = slices.DeleteFunc(slices.Clone(ws.flowHealthDrops), cleared)
	}
	for _, h := range p.Held {
		hold := held[h.Key]
		if !hold.Since.Equal(h.Since) {
			hold = flowHold{Since: h.Since}
		}
		if h.ItemID != "" {
			hold.ItemID = h.ItemID
		}
		switch h.Part {
		case heldFlowItem:
			hold.Item = true
		case heldFlowNotice:
			hold.Notice = true
			// Cleared above when the episode ends, the hold forgets this delivery; the mark lets a later episode that
			// joins the item this one opened tell its notice was delivered.
			ws.recordFlowHealthOccurrence(flowHealthNotified{Workstream: p.Workstream, Component: p.Workstream, Key: h.Key, Occurrence: "episode " + h.Since.UTC().Format(time.RFC3339Nano)}, e.At)
		default:
			hold.Item, hold.Notice = true, true
		}
		held[h.Key] = hold
	}
	ws.flowHealthHeld = held
	return nil
}
