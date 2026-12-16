package flow

import (
	"reflect"
	"testing"
	"time"
)

func remindersFor(ws string, partial PartialReminders) ReminderConfig {
	return ReminderConfig{Workstreams: map[string]PartialReminders{ws: partial}}
}

func strp(value string) *string { return &value }
func numberp(value int) *int    { return &value }

func remindTick(t *testing.T, state *State, cfg Config, now time.Time) []Event {
	t.Helper()
	d := &decider{s: state, cfg: cfg, now: now, actor: SystemActor}
	d.remindWaits()
	for _, event := range d.events {
		applyNotifyEvent(t, state, event.Type, now, event.Data)
	}
	return d.events
}

func TestReminderPolicyInheritance(t *testing.T) {
	builtIn := ReminderConfig{}.Policy("default")
	if builtIn != (ReminderPolicy{MaxReminders: 1, EscalateTo: EscalateApprovers}) || builtIn.Enabled() {
		t.Fatalf("built-in policy = %+v; reminders must be off by default", builtIn)
	}
	config := ReminderConfig{
		Defaults: PartialReminders{RemindAfter: strp("2h"), EscalateTo: strp(EscalateOwner)},
		Workstreams: map[string]PartialReminders{
			"team":  {MaxReminders: numberp(3)},
			"quiet": {RemindAfter: strp("0s")},
		},
	}
	for ws, want := range map[string]ReminderPolicy{
		"default": {RemindAfter: 2 * time.Hour, MaxReminders: 1, EscalateTo: EscalateOwner},
		"team":    {RemindAfter: 2 * time.Hour, MaxReminders: 3, EscalateTo: EscalateOwner},
		"quiet":   {MaxReminders: 1, EscalateTo: EscalateOwner},
	} {
		if got := config.Policy(ws); got != want {
			t.Errorf("%s policy = %+v; want %+v", ws, got, want)
		}
	}
	for _, invalid := range []PartialReminders{
		{RemindAfter: strp("30s")}, {RemindAfter: strp("-1h")}, {RemindAfter: strp("soon")},
		{MaxReminders: numberp(-1)}, {MaxReminders: numberp(MaxReminders + 1)}, {EscalateTo: strp("everyone")},
	} {
		if key, err := invalid.Check(); err == nil || key == "" {
			t.Errorf("%+v was accepted", invalid)
		}
	}
	if _, err := (PartialReminders{RemindAfter: strp("0"), MaxReminders: numberp(0), EscalateTo: strp(EscalateNone)}).Check(); err != nil {
		t.Fatal(err)
	}
}

func reminderState(t *testing.T) (*State, time.Time) {
	t.Helper()
	state := NewState()
	state.Workstreams[DefaultWorkstream].Owners = []string{"olive"}
	state.Items["I1"] = &Item{ID: "I1", Workstream: DefaultWorkstream, Owner: "pat", Ref: "ACME-1"}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return state, now
}

func TestReminderIDsAndDeduplication(t *testing.T) {
	state, now := reminderState(t)
	cfg := Config{Reminders: remindersFor(DefaultWorkstream, PartialReminders{RemindAfter: strp("1h"), MaxReminders: numberp(2), EscalateTo: strp(EscalateNone)})}
	applyNotifyEvent(t, state, EvFlagRaised, now, flagRaised{FlagID: "F1", Subject: Subject{Kind: SubjectItem, ID: "I1"}, Ask: AskAnswer, Owner: "pat"})
	first := state.Waits(DefaultWorkstream)
	if len(first) != 1 || first[0].ID != WaitPairID("ask:F1", "pat") || first[0].Reminder != 0 {
		t.Fatalf("first notice = %+v", first)
	}
	applyNotifyEvent(t, state, EvWaitsNotified, now, waitsNotified{Waits: []NotifiedPair{first[0].notified()}})
	if events := remindTick(t, state, cfg, now.Add(59*time.Minute)); len(events) != 0 {
		t.Fatalf("reminded early: %v", events)
	}
	events := remindTick(t, state, cfg, now.Add(time.Hour))
	if len(events) != 1 || events[0].Type != EvWaitsReminded {
		t.Fatalf("events = %v", events)
	}
	reminder := state.Waits(DefaultWorkstream)
	want := ReminderPairID("ask:F1", "pat", 1)
	if len(reminder) != 1 || reminder[0].ID != want || reminder[0].Reminder != 1 || reminder[0].Person != "pat" || !reminder[0].Since.Equal(now) {
		t.Fatalf("reminder pair = %+v", reminder)
	}
	if want == WaitPairID("ask:F1", "pat") || want == ReminderPairID("ask:F1", "pat", 2) || want == ReminderPairID("ask:F1", "sam", 1) {
		t.Fatal("reminder ids collide with the first notice, another reminder or another person")
	}
	if state.Flags["F1"].Reminders != 1 {
		t.Fatalf("flag reminder count = %d", state.Flags["F1"].Reminders)
	}
	if events := remindTick(t, state, cfg, now.Add(time.Hour+time.Minute)); len(events) != 0 {
		t.Fatalf("reminder repeated without waiting a full interval: %v", events)
	}
	applyNotifyEvent(t, state, EvWaitsNotified, now, waitsNotified{Waits: []NotifiedPair{reminder[0].notified()}})
	if waits := state.Waits(DefaultWorkstream); len(waits) != 0 {
		t.Fatalf("delivered reminder offered again: %+v", waits)
	}
	remindTick(t, state, cfg, now.Add(2*time.Hour))
	if waits := state.Waits(DefaultWorkstream); len(waits) != 1 || waits[0].ID != ReminderPairID("ask:F1", "pat", 2) {
		t.Fatalf("second reminder = %+v", waits)
	}
	if events := remindTick(t, state, cfg, now.Add(10*time.Hour)); len(events) != 0 {
		t.Fatalf("reminded past max_reminders or escalated with escalate_to none: %v", events)
	}
}

func TestReminderStopsOnAnswerMoveAndClose(t *testing.T) {
	state, now := reminderState(t)
	cfg := Config{Reminders: remindersFor(DefaultWorkstream, PartialReminders{RemindAfter: strp("1h"), MaxReminders: numberp(3)})}
	for _, id := range []string{"F1", "F2", "F3"} {
		applyNotifyEvent(t, state, EvFlagRaised, now, flagRaised{FlagID: id, Subject: Subject{Kind: SubjectItem, ID: "I1"}, Ask: AskAnswer, Owner: "pat"})
	}
	remindTick(t, state, cfg, now.Add(time.Hour))
	if got := len(state.Waits(DefaultWorkstream)); got != 6 {
		t.Fatalf("want three notices and three reminders, got %d", got)
	}
	applyNotifyEvent(t, state, EvFlagResolved, now.Add(70*time.Minute), flagResolved{FlagID: "F1", Answer: "yes"})
	state.Flags["F2"].Closed = true
	moved := now.Add(90 * time.Minute)
	applyNotifyEvent(t, state, EvItemOwnerChanged, moved, itemOwnerChanged{ItemID: "I1", Owner: "sam", Previous: "pat", Flags: []string{"F3"}})
	waits := state.Waits(DefaultWorkstream)
	if len(waits) != 1 || waits[0].Wait != "ask:F3" || waits[0].Person != "sam" || waits[0].Reminder != 0 {
		t.Fatalf("answered, closed and moved waits still offered: %+v", waits)
	}
	if state.Flags["F3"].Reminders != 0 {
		t.Fatal("moved ask kept the previous person's reminder count")
	}
	if events := remindTick(t, state, cfg, now.Add(2*time.Hour)); len(events) != 0 {
		t.Fatalf("new person's schedule did not start from the move: %v", events)
	}
	events := remindTick(t, state, cfg, moved.Add(time.Hour))
	if len(events) != 1 {
		t.Fatalf("events = %v", events)
	}
	waits = state.Waits(DefaultWorkstream)
	if len(waits) != 2 || waits[1].Person != "sam" || waits[1].Reminder != 1 || waits[1].ID != ReminderPairID("ask:F3", "sam", 1) {
		t.Fatalf("moved ask reminder = %+v", waits)
	}
}

func TestEscalationTargets(t *testing.T) {
	state, now := reminderState(t)
	state.Items["I1"].Approver = "ada"
	state.Items["I2"] = &Item{ID: "I2", Workstream: DefaultWorkstream, Owner: "pat"}
	state.Slices["S1"] = &Slice{ID: "S1", ItemID: "I1", Workstream: DefaultWorkstream, Approvers: []string{"sam"}}
	state.Slices["S2"] = &Slice{ID: "S2", ItemID: "I2", Workstream: DefaultWorkstream}
	for _, id := range []string{"S1", "S2"} {
		applyNotifyEvent(t, state, EvPRReadyForReview, now, sliceRef{SliceID: id})
	}
	applyNotifyEvent(t, state, EvFlagRaised, now, flagRaised{FlagID: "F1", Subject: Subject{Kind: SubjectItem, ID: "I2"}, Ask: AskApprove, Owner: "pat"})
	pair := func(wait, person, item string) WaitPair { return WaitPair{Wait: wait, Person: person, ItemID: item} }
	for _, test := range []struct {
		name, to string
		pair     WaitPair
		want     []string
	}{
		{"review wait on a named reviewer goes to the item approver", EscalateApprovers, pair("review:S1@1", "sam", "I1"), []string{"ada"}},
		{"review wait on the item owner goes to the workstream owner", EscalateApprovers, pair("review:S2@2", "pat", "I2"), []string{"olive"}},
		{"unapproved plan goes to the workstream owner", EscalateApprovers, pair("ask:F1", "pat", "I2"), []string{"olive"}},
		{"owner policy always goes to the workstream owner", EscalateOwner, pair("review:S1@1", "sam", "I1"), []string{"olive"}},
		{"none escalates to nobody", EscalateNone, pair("review:S1@1", "sam", "I1"), nil},
		{"a workstream owner is never escalated to themselves", EscalateOwner, pair("ask:F1", "olive", "I2"), nil},
	} {
		if got := state.escalationTargets(DefaultWorkstream, test.pair, test.to); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: targets = %v; want %v", test.name, got, test.want)
		}
	}

	cfg := Config{Reminders: remindersFor(DefaultWorkstream, PartialReminders{RemindAfter: strp("1h")})}
	remindTick(t, state, cfg, now.Add(time.Hour))
	events := remindTick(t, state, cfg, now.Add(2*time.Hour))
	if len(events) != 1 || events[0].Type != EvWaitsEscalated {
		t.Fatalf("events = %v", events)
	}
	if !state.Flags["F1"].EscalatedAt.Equal(now.Add(2*time.Hour)) || state.Flags["F1"].Owner != "pat" {
		t.Fatal("escalation must be visible on the ask without changing who it belongs to")
	}
	var escalations []NotifiedPair
	for _, wait := range state.Waits(DefaultWorkstream) {
		if wait.EscalatedFrom != "" {
			if wait.ID != EscalationPairID(wait.Wait, wait.Person, wait.EscalatedFrom, 1) {
				t.Fatalf("escalation id = %+v", wait)
			}
			escalations = append(escalations, NotifiedPair{Wait: wait.Wait, Person: wait.Person, EscalatedFrom: wait.EscalatedFrom, Escalation: wait.Escalation})
		}
	}
	want := []NotifiedPair{
		{Wait: "ask:F1", Person: "olive", EscalatedFrom: "pat", Escalation: 1},
		{Wait: "review:S1@1", Person: "ada", EscalatedFrom: "sam", Escalation: 1},
		{Wait: "review:S2@2", Person: "olive", EscalatedFrom: "pat", Escalation: 1},
	}
	if !reflect.DeepEqual(escalations, want) {
		t.Fatalf("escalations = %+v; want %+v", escalations, want)
	}
	if events := remindTick(t, state, cfg, now.Add(10*time.Hour)); len(events) != 0 {
		t.Fatalf("escalated twice: %v", events)
	}
}
