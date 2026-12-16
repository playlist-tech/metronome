package flow_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func reminderHarness(t *testing.T, partial flow.PartialReminders) *harness {
	t.Helper()
	return newHarness(t, func(cfg *flow.Config) {
		cfg.Reminders = flow.ReminderConfig{Defaults: partial}
	})
}

func remindAfter(value string) *string { return &value }

func TestWaitRemindersAreOffByDefault(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Which first?", ""))
	h.clock.advance(23 * time.Hour)
	for _, event := range h.ok(h.eng.Tick(ctx())).Events {
		if event.Type == flow.EvWaitsReminded || event.Type == flow.EvWaitsEscalated {
			t.Fatalf("reminded without a policy: %s", event.Type)
		}
	}
}

func TestWaitReminderDeliveryThroughNotifyCommand(t *testing.T) {
	h := reminderHarness(t, flow.PartialReminders{RemindAfter: remindAfter("1h"), MaxReminders: intp(1), EscalateTo: remindAfter(flow.EscalateNone)})
	h.backlog(1)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Which first?", ""))
	record := func(waits []flow.WaitPair) flow.Result {
		t.Helper()
		var pairs []flow.NotifiedPair
		for _, wait := range waits {
			pairs = append(pairs, flow.NotifiedPair{Wait: wait.Wait, Person: wait.Person, Reminder: wait.Reminder, EscalatedFrom: wait.EscalatedFrom, Escalation: wait.Escalation})
		}
		return h.ok(h.eng.RecordWaitsNotified(ctx(), "instance", "default", pairs))
	}
	first, err := h.eng.NotifyBatch("default", nil, 100)
	if err != nil || len(first) != 1 || first[0].ID != flow.WaitPairID("ask:F1", "pat") {
		t.Fatalf("first notice = %+v, %v", first, err)
	}
	record(first)
	if _, err := h.eng.RecordWaitsNotified(ctx(), "instance", "default", []flow.NotifiedPair{{Wait: "ask:F1", Person: "pat", Reminder: 1}}); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("recorded a reminder that was never sent: %v", err)
	}
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvWaitsReminded)
	h.eng = h.reload()
	reminder, err := h.eng.NotifyBatch("default", nil, 100)
	if err != nil || len(reminder) != 1 || reminder[0].ID != flow.ReminderPairID("ask:F1", "pat", 1) || reminder[0].Reminder != 1 || reminder[0].Person != "pat" {
		t.Fatalf("reminder = %+v, %v", reminder, err)
	}
	wantEventTypes(t, record(reminder), flow.EvWaitsNotified)
	wantEventTypes(t, record(reminder))
	if waits, _ := h.eng.NotifyBatch("default", nil, 100); len(waits) != 0 {
		t.Fatalf("delivered reminder offered again: %+v", waits)
	}
	h.clock.advance(5 * time.Hour)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
	h.eng.View(func(s *flow.State) {
		if flag := s.Flags["F1"]; flag.Reminders != 1 || !flag.EscalatedAt.IsZero() || flag.Owner != "pat" {
			t.Fatalf("flag = %+v", flag)
		}
	})
}

func TestWaitReminderSlackDMAndPersonalSettings(t *testing.T) {
	h := reminderHarness(t, flow.PartialReminders{RemindAfter: remindAfter("1h"), MaxReminders: intp(3)})
	signed := flow.WithAuth(t.Context(), "https://example.com", "pat")
	h.backlog(1)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Which first?", ""))
	posted := h.eng.SlackAsks()
	if len(posted) != 1 || posted[0].Op != flow.SlackAskPost {
		t.Fatalf("asks = %+v", posted)
	}
	post := flow.SlackAskCoordinates{Team: "T1", Channel: "D1", TS: "1.1"}
	h.ok(h.eng.RecordSlackAskMessage(ctx(), flow.SlackAskMessage{SlackAskSpan: posted[0].SlackAskSpan, Op: flow.SlackAskPost, SlackAskCoordinates: post}))
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvWaitsReminded)
	asks := h.eng.SlackAsks()
	if len(asks) != 1 || asks[0].Op != flow.SlackAskRemind || asks[0].Reminder != 1 || asks[0].Post != post || asks[0].Action != "" {
		t.Fatalf("reminder DM = %+v", asks)
	}
	reminder := flow.SlackAskMessage{SlackAskSpan: asks[0].SlackAskSpan, Op: flow.SlackAskRemind, Reminder: 1, SlackAskCoordinates: flow.SlackAskCoordinates{Team: "T1", Channel: "D1", TS: "2.1"}}
	if reminder.RequestID() == (flow.SlackAskMessage{SlackAskSpan: asks[0].SlackAskSpan, Op: flow.SlackAskPost}).RequestID() {
		t.Fatal("a reminder receipt shares the first notice's receipt key")
	}
	h.ok(h.eng.RecordSlackAskMessage(ctx(), reminder))
	if _, err := h.eng.RecordSlackAskMessage(ctx(), flow.SlackAskMessage{SlackAskSpan: asks[0].SlackAskSpan, Op: flow.SlackAskRemind, Reminder: 2, SlackAskCoordinates: flow.SlackAskCoordinates{Team: "T1", Channel: "D1", TS: "3.1"}}); err == nil {
		t.Fatal("accepted a receipt for a reminder that was never recorded")
	}
	h.eng = h.reload()
	if asks := h.eng.SlackAsks(); len(asks) != 1 || asks[0].Op != flow.SlackAskPost {
		t.Fatalf("delivered Slack reminder offered again: %+v", asks)
	}

	h.ok(h.eng.SetSlackPreference(signed, "pat", "", flow.SlackPreference{Mode: "off"}))
	h.clock.advance(time.Hour)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvWaitsReminded)
	for _, ask := range h.eng.SlackAsks() {
		if ask.Op == flow.SlackAskRemind {
			t.Fatal("settings slack off still sends reminder DMs")
		}
	}
	if waits, _ := h.eng.NotifyBatch("default", nil, 100); len(waits) != 2 || waits[1].Reminder != 2 {
		t.Fatalf("Slack settings must not change the notify command's reminders: %+v", waits)
	}

	h.ok(h.eng.SetSlackPreference(signed, "pat", "", flow.SlackPreference{Mode: "digest", Every: "1h"}))
	h.clock.advance(time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if asks := h.eng.SlackAsks(); len(asks) != 0 {
		t.Fatalf("digest mode sent a separate reminder DM: %+v", asks)
	}
	keys := h.eng.DueSlackDigests()
	if len(keys) != 1 {
		t.Fatalf("digest not due: %+v", keys)
	}
	inbox := h.eng.SlackDigestInbox(keys[0])
	raised := newClock().now
	if len(inbox) != 1 || inbox[0].Reminders != 3 || !inbox[0].Since.Equal(raised) || inbox[0].Op != flow.SlackAskPost {
		t.Fatalf("digest does not list the reminded ask with its age: %+v", inbox)
	}
}
