package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	EvFindingRecorded = "finding_recorded"
	EvFindingsDropped = "findings_dropped"
)

const (
	DefaultWatchWindow     = 24 * time.Hour
	maxFindingsPerBatch    = 100
	maxFindingsPerItem     = 500
	maxFindingAttributes   = 20
	maxFindingSummaryBytes = 200
)

var watchKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

type WatchSpec struct {
	Component string         `json:"component"`
	DedupeKey string         `json:"dedupe_key"`
	Window    string         `json:"window,omitempty"`
	RateLimit int            `json:"rate_limit,omitempty"`
	Owner     string         `json:"owner"`
	Notify    []NotifyTarget `json:"notify,omitempty"`
	NotifyOff bool           `json:"notify_off,omitempty"`
}

func (w WatchSpec) Validate() error {
	if strings.TrimSpace(w.Component) == "" || !singleLineText(w.Component, maxFindingSummaryBytes) {
		return fail(CodeInvalid, "a watcher needs a component of at most %d bytes without control characters", maxFindingSummaryBytes)
	}
	if !watchKeyPattern.MatchString(w.DedupeKey) {
		return fail(CodeInvalid, "a watcher dedupe key must match %s", watchKeyPattern)
	}
	if w.Window != "" {
		if window, err := time.ParseDuration(w.Window); err != nil || window <= 0 {
			return fail(CodeInvalid, "a watcher window must be a positive duration")
		}
	}
	if w.RateLimit < 0 {
		return fail(CodeInvalid, "a watcher rate limit must not be negative")
	}
	if !ValidActor(w.Owner) {
		return fail(CodeInvalid, "a watcher needs an owner for the items it opens")
	}
	if w.NotifyOff && len(w.Notify) > 0 {
		return fail(CodeInvalid, "a watcher with notifications off names no notification targets")
	}
	return nil
}

func (w WatchSpec) equal(o WatchSpec) bool {
	return w.Component == o.Component && w.DedupeKey == o.DedupeKey && w.Window == o.Window && w.RateLimit == o.RateLimit &&
		w.Owner == o.Owner && w.NotifyOff == o.NotifyOff && slices.EqualFunc(w.Notify, o.Notify, NotifyTarget.equal)
}

func (w WatchSpec) WindowDuration() time.Duration {
	if window, err := time.ParseDuration(w.Window); err == nil && window > 0 {
		return window
	}
	return DefaultWatchWindow
}

type Finding struct {
	ID         string            `json:"id,omitempty"`
	Component  string            `json:"component,omitempty"`
	Summary    string            `json:"summary"`
	Details    string            `json:"details,omitempty"`
	Evidence   []string          `json:"evidence,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
	Tier       *int              `json:"tier,omitempty"`
	ObservedAt time.Time         `json:"observed_at,omitzero"`
	RecordedAt time.Time         `json:"recorded_at,omitzero"`
	Reactions  []FindingReaction `json:"reactions,omitempty"`
}

type ItemWatch struct {
	Source        string    `json:"source"`
	Component     string    `json:"component"`
	Key           string    `json:"key"`
	Findings      []Finding `json:"findings"`
	Count         int       `json:"count,omitempty"`
	Dropped       int       `json:"dropped,omitempty"`
	LastFindingAt time.Time `json:"last_finding_at"`
}

// Summary keeps each finding's identity and reactions but drops its details, evidence and attributes.
func (w *ItemWatch) Summary() *ItemWatch {
	if w == nil {
		return nil
	}
	summary := *w
	summary.Count = len(w.Findings)
	summary.Findings = make([]Finding, len(w.Findings))
	for i, f := range w.Findings {
		summary.Findings[i] = Finding{ID: f.ID, Summary: f.Summary, Tier: f.Tier, ObservedAt: f.ObservedAt, RecordedAt: f.RecordedAt, Reactions: f.Reactions}
	}
	return &summary
}

type findingRecorded struct {
	Workstream string  `json:"workstream"`
	Source     string  `json:"source"`
	ItemID     string  `json:"item_id"`
	Component  string  `json:"component"`
	Key        string  `json:"key"`
	Finding    Finding `json:"finding"`
}

type findingsDropped struct {
	Workstream string `json:"workstream"`
	Source     string `json:"source"`
	ItemID     string `json:"item_id,omitempty"`
	Component  string `json:"component"`
	Key        string `json:"key"`
	Count      int    `json:"count"`
}

func (f Finding) validate(spec WatchSpec) error {
	if f.ID != "" || !f.RecordedAt.IsZero() || len(f.Reactions) > 0 {
		return fail(CodeInvalid, "a watcher does not set a finding's id, recorded_at or reactions")
	}
	if strings.TrimSpace(f.Summary) == "" || !singleLineText(f.Summary, maxFindingSummaryBytes) || HoldsRunToken(f.Summary) {
		return fail(CodeInvalid, "a finding needs a summary of at most %d bytes without control characters", maxFindingSummaryBytes)
	}
	if !singleLineText(f.Component, maxFindingSummaryBytes) || HoldsRunToken(f.Component) {
		return fail(CodeInvalid, "finding component must be at most %d bytes without control characters or run tokens", maxFindingSummaryBytes)
	}
	if !validDetails(f.Details) || HoldsRunToken(f.Details) {
		return fail(CodeInvalid, "finding details must be at most 4000 runes without control characters other than newline and tab")
	}
	if err := validateEvidenceLinks(f.Evidence); err != nil {
		return err
	}
	if len(f.Attributes) > maxFindingAttributes {
		return fail(CodeInvalid, "a finding has at most %d attributes", maxFindingAttributes)
	}
	for _, key := range slices.Sorted(maps.Keys(f.Attributes)) {
		if !watchKeyPattern.MatchString(key) || !singleLineText(f.Attributes[key], maxFindingSummaryBytes) || HoldsRunToken(f.Attributes[key]) {
			return fail(CodeInvalid, "finding attribute %q must match %s with a value of at most %d bytes", key, watchKeyPattern, maxFindingSummaryBytes)
		}
	}
	if strings.TrimSpace(f.Attributes[spec.DedupeKey]) == "" {
		return fail(CodeInvalid, "a finding needs the watcher's dedupe key attribute %q", spec.DedupeKey)
	}
	if f.Tier != nil && (*f.Tier < 0 || *f.Tier > 3) {
		return fail(CodeInvalid, "finding tier must be 0 to 3")
	}
	return nil
}

func (e *Engine) RecordFindings(ctx context.Context, actor, requestID, workstream, source string, findings []Finding) (Result, error) {
	ctx = e.requirePermission(ctx, "manage", Subject{}, workstream)
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		ws := d.s.Workstreams[workstream]
		if ws == nil {
			return errUnknown("workstream", workstream)
		}
		if err := archivedConflict(ws); err != nil {
			return err
		}
		stored := ws.Sources[source]
		if stored == nil {
			return errUnknown("source", source)
		}
		if rev, ok := ctx.Value(loopRevisionKey{}).(loopRevision); ok && (rev.name != source || rev.workstream != workstream || rev.seq != stored.Revision) {
			return fail(CodeConflict, "source definition was replaced")
		}
		if stored.Watch == nil {
			return fail(CodeInvalid, "source %s is not a watcher", source)
		}
		if len(findings) > maxFindingsPerBatch {
			return fail(CodeInvalid, "at most %d findings per report", maxFindingsPerBatch)
		}
		spec := *stored.Watch
		for i, f := range findings {
			if err := f.validate(spec); err != nil {
				return fail(CodeInvalid, "finding %d: %s", i+1, err.(*Error).Message)
			}
		}
		batch := newFindingBatch(d, workstream, source, spec)
		for _, f := range findings {
			batch.record(f)
		}
		if batch.readyFull > 0 {
			d.note("%d findings from watcher %s would have opened items while Ready is full; dropped", batch.readyFull, source)
		}
		if batch.noticesHeld > 0 {
			d.note("%d notifications from watcher %s held back by its rate limit", batch.noticesHeld, source)
		}
		return nil
	})
}

type findingBatch struct {
	d           *decider
	workstream  string
	source      string
	spec        WatchSpec
	budget      watchBudget
	readyRoom   int
	readyFull   int
	opened      map[clusterKey]string
	added       map[string]int
	nextRank    int
	tiers       map[string]int
	notices     []noticeMark
	noticesHeld int
	renotify    map[clusterKey]bool
	silenced    map[clusterKey]bool
}

func newFindingBatch(d *decider, workstream, source string, spec WatchSpec) *findingBatch {
	return &findingBatch{
		d: d, workstream: workstream, source: source, spec: spec,
		budget:    d.s.watchBudget(workstream, source, spec, d.now),
		readyRoom: d.s.Workstreams[workstream].Limits().Ready - d.s.StageUsage(workstream).Ready,
		opened:    map[clusterKey]string{},
		added:     map[string]int{},
		nextRank:  d.s.nextBacklogRank(workstream),
		tiers:     map[string]int{},
	}
}

func (b *findingBatch) record(f Finding) bool {
	component := strings.TrimSpace(f.Component)
	if component == "" {
		component = b.spec.Component
	}
	f.Component = component
	key := clusterKey{component: component, key: strings.TrimSpace(f.Attributes[b.spec.DedupeKey])}
	itemID := b.opened[key]
	if itemID == "" {
		if it := b.d.s.findingCluster(b.workstream, b.source, key, b.d.now, b.spec.WindowDuration()); it != nil {
			itemID = it.ID
		}
	}
	readyFull := itemID == "" && b.readyRoom <= 0
	if readyFull {
		b.readyFull++
	}
	if (itemID != "" && b.stored(itemID) >= maxFindingsPerItem) || readyFull || !b.budget.take() {
		b.d.emit(EvFindingsDropped, findingsDropped{Workstream: b.workstream, Source: b.source, ItemID: itemID, Component: key.component, Key: key.key, Count: 1})
		if readyFull {
			b.notify(NotifyNewCluster, key, "", f, findingTier(f))
		}
		return false
	}
	var trigger NotifyTrigger
	if itemID == "" {
		itemID = b.open(key, f)
		b.tiers[itemID] = findingTier(f)
		trigger = NotifyNewCluster
	} else if b.escalates(itemID, f) {
		trigger = NotifyEscalation
	}
	b.added[itemID]++
	b.d.emit(EvFindingRecorded, findingRecorded{Workstream: b.workstream, Source: b.source, ItemID: itemID, Component: key.component, Key: key.key, Finding: f})
	if trigger != "" {
		b.notify(trigger, key, itemID, f, b.tiers[itemID])
	}
	return true
}

func findingTier(f Finding) int {
	if f.Tier != nil {
		return *f.Tier
	}
	return 1
}

func (b *findingBatch) stored(itemID string) int {
	n := b.added[itemID]
	if it := b.d.s.Items[itemID]; it != nil && it.Watch != nil {
		n += len(it.Watch.Findings)
	}
	return n
}

func (b *findingBatch) open(key clusterKey, f Finding) string {
	id := b.d.nextItemID()
	tier := findingTier(f)
	rank := b.nextRank
	b.nextRank++
	b.readyRoom--
	b.d.emit(EvItemAdded, itemAdded{
		Workstream:    b.workstream,
		Source:        b.source,
		SourceTarget:  b.d.s.sourceTarget(b.workstream, b.source),
		ItemID:        id,
		Ref:           fmt.Sprintf("watch:%s:%s:%s", b.workstream, b.source, id),
		Title:         key.component + ": " + f.Summary,
		Intent:        f.Summary,
		Details:       f.Details,
		Owner:         b.spec.Owner,
		PredictedTier: tier,
		TierDefaulted: f.Tier == nil,
		Rank:          rank,
		RankReason:    "new finding from watcher " + b.source + "; not yet prioritized",
	})
	b.opened[key] = id
	return id
}

func (w *ItemWatch) clone() *ItemWatch {
	out := *w
	out.Findings = slices.Clone(w.Findings)
	return &out
}

func (s *State) nextBacklogRank(workstream string) int {
	rank := 0
	for _, it := range s.Items {
		if it.Workstream == workstream && it.Status == ItemReady && it.Rank > rank {
			rank = it.Rank
		}
	}
	return rank + 1
}

func (s *State) applyFinding(e Event) error {
	if e.Type == EvFindingsDropped {
		var p findingsDropped
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		if ws := s.Workstreams[p.Workstream]; ws != nil && p.Source == FlowHealthSource {
			ws.recordFlowHealthDrop(p, e.At)
		}
		if p.ItemID == "" {
			if ws := s.Workstreams[p.Workstream]; ws != nil && ws.Sources[p.Source] != nil {
				source := *ws.Sources[p.Source]
				source.Dropped += p.Count
				ws.Sources[p.Source] = &source
			}
			return nil
		}
		it := s.Items[p.ItemID]
		if it == nil || it.Watch == nil {
			return errUnknown("item", p.ItemID)
		}
		it.Watch = it.Watch.clone()
		it.Watch.Dropped += p.Count
		return nil
	}
	var p findingRecorded
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	if it.Watch == nil {
		it.Watch = &ItemWatch{Source: p.Source, Component: p.Component, Key: p.Key, Findings: []Finding{}}
	} else {
		it.Watch = it.Watch.clone()
	}
	f := p.Finding
	f.ID = fmt.Sprintf("%s.F%d", it.ID, len(it.Watch.Findings)+1)
	f.RecordedAt = e.At
	it.Watch.Findings = append(it.Watch.Findings, f)
	it.Watch.LastFindingAt = e.At
	if f.Tier != nil && *f.Tier > it.PredictedTier && (it.Status == ItemReady || it.Status == ItemShelved) {
		it.PredictedTier, it.TierDefaulted = *f.Tier, false
	}
	return nil
}
