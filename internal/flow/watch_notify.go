package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type DestinationPolicy interface {
	CredentialDestination(destination string) bool
}

// CredentialDestinationError is what a NotifierPolicy returns when it refuses
// a destination because it holds a credential or a secret the instance holds.
// Its message never carries the destination, and callers that would otherwise
// echo the destination use the type to leave it out.
type CredentialDestinationError struct{ Notifier string }

func (e *CredentialDestinationError) Error() string {
	return fmt.Sprintf("notifier %s has an invalid destination", e.Notifier)
}

type WatchNotice struct {
	Workstream string         `json:"workstream"`
	Source     string         `json:"source"`
	Component  string         `json:"component"`
	Key        string         `json:"key"`
	ItemID     string         `json:"item_id,omitempty"`
	Subject    string         `json:"subject_item,omitempty"`
	Trigger    NotifyTrigger  `json:"trigger"`
	Title      string         `json:"title"`
	Tier       int            `json:"tier"`
	Targets    []NotifyTarget `json:"targets"`
	AboutItem  string         `json:"about_item,omitempty"`
	Occurrence string         `json:"occurrence,omitempty"`
}

type noticeMark struct {
	Component  string
	Key        string
	Occurrence string
	At         time.Time
}

type workstreamNotifySet struct {
	Workstream string         `json:"workstream"`
	Targets    []NotifyTarget `json:"targets"`
}

func (d *decider) normalizeNotifyTargets(targets []NotifyTarget) ([]NotifyTarget, error) {
	return normalizeNotifyTargets(d.cfg, targets)
}

func normalizeNotifyTargets(cfg Config, targets []NotifyTarget) ([]NotifyTarget, error) {
	if len(targets) > maxNotifyTargets {
		return nil, fail(CodeInvalid, "at most %d notification targets", maxNotifyTargets)
	}
	if len(targets) == 0 {
		return nil, nil
	}
	policy, _ := cfg.Loops.(NotifierPolicy)
	out := make([]NotifyTarget, 0, len(targets))
	for _, t := range targets {
		if !ValidWorkstreamName(t.Notifier) {
			return nil, fail(CodeInvalid, "invalid notifier name")
		}
		if policy == nil {
			return nil, fail(CodeInvalid, "notifier %s is not registered", t.Notifier)
		}
		if strings.TrimSpace(t.Destination) == "" || !singleLineText(t.Destination, maxNotifyDestinationBytes) {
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
			if d.credentialDestination(t) {
				d.note("watcher %s skipped workstream default notification target %s (destination withheld): %s", watcher, t.Notifier, reason)
				continue
			}
			d.note("watcher %s skipped workstream default notification target %s=%s: %s", watcher, t.Notifier, t.Destination, reason)
			continue
		}
		out = append(out, valid...)
	}
	return out
}

// credentialDestination reports whether the target's destination is a
// credential or instance secret. It asks the policies directly so a destination
// that is also too long or multi-line, such as a private key, or that a removed
// or re-kinded notifier names, is withheld too.
func (d *decider) credentialDestination(t NotifyTarget) bool {
	if dp, ok := d.cfg.Loops.(DestinationPolicy); ok && dp.CredentialDestination(t.Destination) {
		return true
	}
	policy, _ := d.cfg.Loops.(NotifierPolicy)
	if policy == nil || !ValidWorkstreamName(t.Notifier) {
		return false
	}
	var credential *CredentialDestinationError
	return errors.As(policy.ValidateNotifier(t.Notifier, t.Destination), &credential)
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

func (b *findingBatch) notify(trigger NotifyTrigger, key clusterKey, itemID string, f Finding, tier int) bool {
	return b.notifyAbout(trigger, key, itemID, f, tier, "", "")
}

func (b *findingBatch) notifyAbout(trigger NotifyTrigger, key clusterKey, itemID string, f Finding, tier int, aboutItem, occurrence string) bool {
	var targets []NotifyTarget
	for _, t := range b.spec.Notify {
		if t.Fires(trigger) {
			targets = append(targets, t)
		}
	}
	if len(targets) == 0 || b.muted(itemID) || b.silenced[key] {
		return false
	}
	window := b.spec.WindowDuration()
	since := b.d.now.Add(-window)
	delivered := func(m noticeMark) bool {
		return occurrence != "" && b.d.s.flowHealthDelivered(b.workstream, key, m.Occurrence)
	}
	stored := b.d.s.noticeMarks(b.workstream, b.source)
	// A renotified occurrence notice clears only delivered occurrences' marks: an undelivered earlier
	// notice keeps its window mark, so the refire still waits out that window.
	if b.renotify[key] {
		stored = slices.DeleteFunc(slices.Clone(stored), func(m noticeMark) bool {
			return m.Component == key.component && m.Key == key.key && (occurrence == "" || delivered(m))
		})
	}
	marks := slices.Concat(stored, b.notices)
	// An occurrence notice passes only the window marks of occurrences a notifier delivered, so a notice
	// that no notifier delivers is repeated once per window rather than once per round.
	if trigger == NotifyNewCluster && slices.ContainsFunc(marks, func(m noticeMark) bool {
		return m.Component == key.component && m.Key == key.key && m.At.After(since) && (occurrence == "" || !delivered(m))
	}) {
		return true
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
			return false
		}
	}
	notice := WatchNotice{
		Workstream: b.workstream, Source: b.source, Component: key.component, Key: key.key, ItemID: itemID,
		Trigger: trigger, Title: f.Summary, Tier: tier, Targets: targets, AboutItem: aboutItem, Occurrence: occurrence,
	}
	if b.source == FlowHealthSource && f.Attributes["check"] == FlowCheckStageAge {
		notice.Subject = f.Attributes[FlowHealthItemAttribute]
	}
	b.d.emit(EvWatchNotified, notice)
	b.notices = append(b.notices, noticeMark{Component: key.component, Key: key.key, Occurrence: occurrence, At: b.d.now})
	return true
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
	if e.Type == EvFlowHealthNotified {
		var p flowHealthNotified
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		ws.recordFlowHealthOccurrence(p, e.At)
		return nil
	}
	var p WatchNotice
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	ws := s.Workstreams[p.Workstream]
	if ws != nil && p.Source == FlowHealthSource {
		ws.recordFlowHealthNotice(p, e.At)
		return nil
	}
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
