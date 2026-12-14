package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	EvWatchNotified       = "watch_notified"
	EvWorkstreamNotifySet = "workstream_notify_set"
)

type NotifyTrigger string

const (
	NotifyNewCluster NotifyTrigger = "new_cluster"
	NotifyEscalation NotifyTrigger = "escalation"
)

const (
	maxNotifyTargets          = 10
	maxNotifyDestinationBytes = 256
	maxNoticeMarks            = 500
)

type NotifyTarget struct {
	Notifier    string          `json:"notifier"`
	Destination string          `json:"destination"`
	On          []NotifyTrigger `json:"on,omitempty"`
}

func (t NotifyTarget) Fires(trigger NotifyTrigger) bool {
	if len(t.On) == 0 {
		return trigger == NotifyNewCluster
	}
	return slices.Contains(t.On, trigger)
}

func (t NotifyTarget) equal(o NotifyTarget) bool {
	return t.Notifier == o.Notifier && t.Destination == o.Destination && slices.Equal(t.On, o.On)
}

type NotifierPolicy interface {
	ValidateNotifier(command, destination string) error
}

type WatchNotice struct {
	Workstream string         `json:"workstream"`
	Source     string         `json:"source"`
	Component  string         `json:"component"`
	Key        string         `json:"key"`
	ItemID     string         `json:"item_id,omitempty"`
	Trigger    NotifyTrigger  `json:"trigger"`
	Title      string         `json:"title"`
	Tier       int            `json:"tier"`
	Targets    []NotifyTarget `json:"targets"`
}

type noticeMark struct {
	Component string
	Key       string
	At        time.Time
}

type workstreamNotifySet struct {
	Workstream string         `json:"workstream"`
	Targets    []NotifyTarget `json:"targets"`
}

func (d *decider) normalizeNotifyTargets(targets []NotifyTarget) ([]NotifyTarget, error) {
	if len(targets) > maxNotifyTargets {
		return nil, fail(CodeInvalid, "at most %d notification targets", maxNotifyTargets)
	}
	if len(targets) == 0 {
		return nil, nil
	}
	policy, _ := d.cfg.Loops.(NotifierPolicy)
	out := make([]NotifyTarget, 0, len(targets))
	for _, t := range targets {
		if !ValidWorkstreamName(t.Notifier) {
			return nil, fail(CodeInvalid, "invalid notifier name")
		}
		if policy == nil {
			return nil, fail(CodeInvalid, "notifier %s is not registered", t.Notifier)
		}
		if strings.TrimSpace(t.Destination) == "" || !singleLineText(t.Destination, maxNotifyDestinationBytes) || HoldsRunToken(t.Destination) {
			return nil, fail(CodeInvalid, "a notification destination must be nonempty, at most %d bytes and without control characters", maxNotifyDestinationBytes)
		}
		if err := policy.ValidateNotifier(t.Notifier, t.Destination); err != nil {
			return nil, fail(CodeInvalid, "%s", err)
		}
		for _, trigger := range t.On {
			if trigger != NotifyNewCluster && trigger != NotifyEscalation {
				return nil, fail(CodeInvalid, "a notification fires on new_cluster, escalation or both")
			}
		}
		on := []NotifyTrigger{NotifyNewCluster}
		if slices.Contains(t.On, NotifyEscalation) {
			on = []NotifyTrigger{NotifyEscalation}
			if slices.Contains(t.On, NotifyNewCluster) {
				on = []NotifyTrigger{NotifyNewCluster, NotifyEscalation}
			}
		}
		next := NotifyTarget{Notifier: t.Notifier, Destination: t.Destination, On: on}
		if slices.ContainsFunc(out, func(o NotifyTarget) bool { return o.Notifier == next.Notifier && o.Destination == next.Destination }) {
			return nil, fail(CodeInvalid, "notifier %s names destination %q twice", next.Notifier, next.Destination)
		}
		out = append(out, next)
	}
	return out, nil
}

func (d *decider) validNotifyDefaults(ws, watcher string) []NotifyTarget {
	var out []NotifyTarget
	for _, t := range d.s.Workstreams[ws].Notify {
		valid, err := d.normalizeNotifyTargets([]NotifyTarget{t})
		if err != nil {
			reason := err.Error()
			if e, ok := err.(*Error); ok {
				reason = e.Message
			}
			d.note("watcher %s skipped workstream default notification target %s=%s: %s", watcher, t.Notifier, t.Destination, reason)
			continue
		}
		out = append(out, valid...)
	}
	return out
}

func (e *Engine) SetWorkstreamNotify(ctx context.Context, actor, requestID, workstream string, targets []NotifyTarget) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		normalized, err := d.normalizeNotifyTargets(targets)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(ws.Notify, normalized, NotifyTarget.equal) {
			d.emit(EvWorkstreamNotifySet, workstreamNotifySet{Workstream: workstream, Targets: normalized})
		}
		return nil
	})
}

func (b *findingBatch) escalates(itemID string, f Finding) bool {
	if f.Tier == nil {
		return false
	}
	tier, ok := b.tiers[itemID]
	if !ok {
		it := b.d.s.Items[itemID]
		if it == nil || (it.Status != ItemReady && it.Status != ItemShelved) {
			return false
		}
		tier = it.PredictedTier
	}
	if *f.Tier <= tier {
		return false
	}
	b.tiers[itemID] = *f.Tier
	return true
}

func (b *findingBatch) notify(trigger NotifyTrigger, key clusterKey, itemID string, f Finding, tier int) {
	var targets []NotifyTarget
	for _, t := range b.spec.Notify {
		if t.Fires(trigger) {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 || b.muted(itemID) {
		return
	}
	window := b.spec.WindowDuration()
	since := b.d.now.Add(-window)
	marks := slices.Concat(b.d.s.Workstreams[b.workstream].Sources[b.source].notices, b.notices)
	if trigger == NotifyNewCluster && slices.ContainsFunc(marks, func(m noticeMark) bool {
		return m.Component == key.component && m.Key == key.key && m.At.After(since)
	}) {
		return
	}
	if b.spec.RateLimit > 0 {
		recent := 0
		for _, m := range marks {
			if m.At.After(since) {
				recent++
			}
		}
		if recent >= b.spec.RateLimit {
			b.noticesHeld++
			return
		}
	}
	b.d.emit(EvWatchNotified, WatchNotice{
		Workstream: b.workstream, Source: b.source, Component: key.component, Key: key.key, ItemID: itemID,
		Trigger: trigger, Title: f.Summary, Tier: tier, Targets: targets,
	})
	b.notices = append(b.notices, noticeMark{Component: key.component, Key: key.key, At: b.d.now})
}

func (b *findingBatch) muted(itemID string) bool {
	it := b.d.s.Items[itemID]
	if it == nil || it.Watch == nil {
		return false
	}
	for _, f := range it.Watch.Findings {
		if slices.ContainsFunc(f.Reactions, func(r FindingReaction) bool { return r.Reaction == ReactionMute }) {
			return true
		}
	}
	return false
}

func (s *State) applyWatchNotify(e Event) error {
	if e.Type == EvWorkstreamNotifySet {
		var p workstreamNotifySet
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		ws.Notify = p.Targets
		return nil
	}
	var p WatchNotice
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	ws := s.Workstreams[p.Workstream]
	if ws == nil || ws.Sources[p.Source] == nil {
		return errUnknown("source", p.Source)
	}
	source := *ws.Sources[p.Source]
	window := DefaultWatchWindow
	if source.Watch != nil {
		window = source.Watch.WindowDuration()
	}
	since := e.At.Add(-window)
	marks := slices.DeleteFunc(slices.Clone(source.notices), func(m noticeMark) bool { return !m.At.After(since) })
	marks = append(marks, noticeMark{Component: p.Component, Key: p.Key, At: e.At})
	if len(marks) > maxNoticeMarks {
		marks = marks[len(marks)-maxNoticeMarks:]
	}
	source.notices = marks
	ws.Sources[p.Source] = &source
	return nil
}
