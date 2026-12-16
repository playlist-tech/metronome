package flow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	EvWaitsReminded  = "waits_reminded"
	EvWaitsEscalated = "waits_escalated"

	EscalateOwner     = "owner"
	EscalateApprovers = "approvers"
	EscalateNone      = "none"

	MaxReminders       = 10
	minimumRemindAfter = time.Minute
	maximumRemindAfter = 365 * 24 * time.Hour
)

type PartialReminders struct {
	RemindAfter  *string `json:"remind_after,omitempty"`
	MaxReminders *int    `json:"max_reminders,omitempty"`
	EscalateTo   *string `json:"escalate_to,omitempty"`
}

type ReminderPolicy struct {
	RemindAfter  time.Duration
	MaxReminders int
	EscalateTo   string
}

func DefaultReminderPolicy() ReminderPolicy {
	return ReminderPolicy{MaxReminders: 1, EscalateTo: EscalateApprovers}
}

func (p ReminderPolicy) Enabled() bool { return p.RemindAfter > 0 }

func (p PartialReminders) Check() (string, error) {
	if p.RemindAfter != nil {
		duration, err := time.ParseDuration(*p.RemindAfter)
		if err != nil || duration < 0 || (duration > 0 && (duration < minimumRemindAfter || duration > maximumRemindAfter)) {
			return "reminders.remind_after", fmt.Errorf("reminders.remind_after must be 0 (off) or a Go duration from 1m to 8760h")
		}
	}
	if p.MaxReminders != nil && (*p.MaxReminders < 0 || *p.MaxReminders > MaxReminders) {
		return "reminders.max_reminders", fmt.Errorf("reminders.max_reminders must be 0 to %d", MaxReminders)
	}
	if p.EscalateTo != nil {
		switch *p.EscalateTo {
		case EscalateOwner, EscalateApprovers, EscalateNone:
		default:
			return "reminders.escalate_to", fmt.Errorf("reminders.escalate_to must be owner, approvers or none")
		}
	}
	return "", nil
}

func (p PartialReminders) overlay(policy ReminderPolicy) ReminderPolicy {
	if p.RemindAfter != nil {
		policy.RemindAfter, _ = time.ParseDuration(*p.RemindAfter)
	}
	if p.MaxReminders != nil {
		policy.MaxReminders = *p.MaxReminders
	}
	if p.EscalateTo != nil {
		policy.EscalateTo = *p.EscalateTo
	}
	return policy
}

type ReminderConfig struct {
	Defaults    PartialReminders
	Workstreams map[string]PartialReminders
}

func (c ReminderConfig) Policy(ws string) ReminderPolicy {
	return c.Workstreams[ws].overlay(c.Defaults.overlay(DefaultReminderPolicy()))
}

type WaitReminder struct {
	Wait     string `json:"wait"`
	Person   string `json:"person"`
	Reminder int    `json:"reminder"`
}

type waitsReminded struct {
	Workstream string         `json:"workstream"`
	Waits      []WaitReminder `json:"waits"`
}

type WaitEscalation struct {
	Wait       string   `json:"wait"`
	Person     string   `json:"person"`
	Escalation int      `json:"escalation"`
	To         []string `json:"to"`
}

type waitsEscalated struct {
	Workstream string           `json:"workstream"`
	Waits      []WaitEscalation `json:"waits"`
}

type waitReminderState struct {
	start       time.Time
	at          time.Time
	lastSeq     int64
	count       int
	number      int
	escalated   bool
	escalations int
	escalatedTo []string
}

func (r waitReminderState) current(start time.Time) waitReminderState {
	if !r.start.Equal(start) {
		r.start, r.count, r.escalated, r.escalatedTo = start, 0, false, nil
	}
	return r
}

func reminderPairKey(wait, person string, reminder int) string {
	return notifyPairKey(wait, person) + "\x00" + strconv.Itoa(reminder)
}

func escalationPairKey(wait, person, from string, escalation int) string {
	return notifyPairKey(wait, person) + "\x00escalation\x00" + from + "\x00" + strconv.Itoa(escalation)
}

func ReminderPairID(wait, person string, reminder int) string {
	return pairID(reminderPairKey(wait, person, reminder))
}

func EscalationPairID(wait, person, from string, escalation int) string {
	return pairID(escalationPairKey(wait, person, from, escalation))
}

func (s *State) waitStart(wait, person string) (time.Time, bool) {
	kind, key, _ := strings.Cut(wait, ":")
	switch kind {
	case "ask":
		flag := s.Flags[key]
		if flag == nil || flag.Closed || flag.Owner != person {
			return time.Time{}, false
		}
		if moved, ok := s.flagOwnedAt[key]; ok {
			return moved, true
		}
		return flag.RaisedAt, true
	case "review":
		id, seq, _ := strings.Cut(key, "@")
		sl := s.Slices[id]
		if sl == nil || sl.Status != SliceInReview || strconv.FormatInt(s.inReviewSeq[id], 10) != seq {
			return time.Time{}, false
		}
		start := s.inReviewAt[id]
		if !slices.ContainsFunc(sl.Approvers, func(approver string) bool { return approver != "" }) {
			if moved := s.itemOwnerAt[sl.ItemID]; moved.After(start) {
				start = moved
			}
		}
		return start, true
	}
	return time.Time{}, false
}

func (s *State) reminderState(wait, person string) (waitReminderState, time.Time, bool) {
	start, open := s.waitStart(wait, person)
	if !open {
		return waitReminderState{}, start, false
	}
	return s.reminders[notifyPairKey(wait, person)].current(start), start, true
}

func (s *State) escalationTargets(ws string, pair WaitPair, to string) []string {
	var targets []string
	if to == EscalateApprovers {
		if item := s.Items[pair.ItemID]; item != nil {
			person := item.Approver
			if person == "" {
				person = item.Owner
			}
			if person != "" && person != pair.Person && ValidIdentity(person) {
				targets = append(targets, person)
			}
		}
	}
	if len(targets) == 0 && to != EscalateNone {
		if stream := s.Workstreams[ws]; stream != nil {
			for _, owner := range stream.Owners {
				if owner != "" && owner != pair.Person && ValidIdentity(owner) && !slices.Contains(targets, owner) {
					targets = append(targets, owner)
				}
			}
		}
	}
	slices.Sort(targets)
	return targets
}

func (d *decider) remindWaits() {
	names := make([]string, 0, len(d.s.Workstreams))
	for name := range d.s.Workstreams {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		policy := d.cfg.Reminders.Policy(name)
		if !policy.Enabled() || d.s.Workstreams[name].Archived {
			continue
		}
		reminded := waitsReminded{Workstream: name}
		escalated := waitsEscalated{Workstream: name}
		for _, pair := range d.s.openWaits(name) {
			if !ValidIdentity(pair.Person) || !validWaitKey(pair.Wait) {
				continue
			}
			state, start, open := d.s.reminderState(pair.Wait, pair.Person)
			if !open {
				continue
			}
			base := start
			if state.count > 0 || state.escalated {
				base = state.at
			}
			if d.now.Before(base.Add(policy.RemindAfter)) {
				continue
			}
			if state.count < policy.MaxReminders {
				reminded.Waits = append(reminded.Waits, WaitReminder{Wait: pair.Wait, Person: pair.Person, Reminder: state.number + 1})
			} else if !state.escalated && policy.EscalateTo != EscalateNone {
				if targets := d.s.escalationTargets(name, pair, policy.EscalateTo); len(targets) > 0 {
					escalated.Waits = append(escalated.Waits, WaitEscalation{Wait: pair.Wait, Person: pair.Person, Escalation: state.escalations + 1, To: targets})
				}
			}
		}
		if len(reminded.Waits) > 0 {
			d.emit(EvWaitsReminded, reminded)
		}
		if len(escalated.Waits) > 0 {
			d.emit(EvWaitsEscalated, escalated)
		}
	}
}

func decodeStrict(data json.RawMessage, payload any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(payload); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("unexpected trailing data")
	}
	return nil
}

func (s *State) applyWaitsReminded(event Event) error {
	var payload waitsReminded
	if err := decodeStrict(event.Data, &payload); err != nil {
		return err
	}
	if len(payload.Waits) == 0 {
		return fmt.Errorf("invalid waits_reminded payload")
	}
	for _, pair := range payload.Waits {
		key := notifyPairKey(pair.Wait, pair.Person)
		state, _, open := s.reminderState(pair.Wait, pair.Person)
		if !open || pair.Reminder != s.reminders[key].number+1 {
			return fmt.Errorf("invalid waits_reminded pair")
		}
		state.count++
		state.number, state.at = pair.Reminder, event.At
		state.lastSeq = event.Seq
		s.reminders[key] = state
		if flag := s.askFlag(pair.Wait); flag != nil {
			flag.Reminders = state.count
		}
	}
	return nil
}

func (s *State) applyWaitsEscalated(event Event) error {
	var payload waitsEscalated
	if err := decodeStrict(event.Data, &payload); err != nil {
		return err
	}
	if len(payload.Waits) == 0 {
		return fmt.Errorf("invalid waits_escalated payload")
	}
	for _, pair := range payload.Waits {
		key := notifyPairKey(pair.Wait, pair.Person)
		state, _, open := s.reminderState(pair.Wait, pair.Person)
		if !open || state.escalated || pair.Escalation != s.reminders[key].escalations+1 || len(pair.To) == 0 {
			return fmt.Errorf("invalid waits_escalated pair")
		}
		state.escalated, state.escalations, state.at = true, pair.Escalation, event.At
		state.escalatedTo = slices.Clone(pair.To)
		s.reminders[key] = state
		if flag := s.askFlag(pair.Wait); flag != nil {
			flag.EscalatedAt = event.At
		}
	}
	return nil
}

func (s *State) askFlag(wait string) *Flag {
	if id, ok := strings.CutPrefix(wait, "ask:"); ok {
		return s.Flags[id]
	}
	return nil
}
