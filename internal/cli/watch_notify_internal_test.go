package cli

import (
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
)

func notifierRegistry(t *testing.T) *instance.LoopRegistry {
	t.Helper()
	cfg, err := instance.ParseWith([]byte(`{"version":1,"actor":"example","commands":[` +
		`{"name":"hang","kind":"notify","command":["sleep","30"]},` +
		`{"name":"chat","kind":"notify","command":["true"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cfg.LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func notifiedResult(t *testing.T, targets ...flow.NotifyTarget) flow.Result {
	t.Helper()
	data, err := json.Marshal(flow.WatchNotice{Workstream: "default", Source: "checkout-watch", Component: "checkout", Title: "timeouts rose", Trigger: flow.NotifyNewCluster, Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	return flow.Result{Events: []flow.Event{{Type: flow.EvWatchNotified, Data: data}}}
}

func TestRunNotifierReportsATimeoutRatherThanAKilledExit(t *testing.T) {
	previous := notifierTimeout
	notifierTimeout = 100 * time.Millisecond
	t.Cleanup(func() { notifierTimeout = previous })
	a := &app{errOut: io.Discard}
	err := a.runNotifier(t.Context(), notifierRegistry(t), watchNotification{Workstream: "default", Destination: "#checkout"}, "hang")
	if err == nil || err.Error() != "did not finish within 100ms" {
		t.Fatalf("hung notifier error = %v", err)
	}
}

func TestWatchNotificationsStayWithinTheRoundBudget(t *testing.T) {
	previous := notifyRoundTimeout
	notifyRoundTimeout = 200 * time.Millisecond
	t.Cleanup(func() { notifyRoundTimeout = previous })
	a := &app{errOut: io.Discard}
	res := notifiedResult(t,
		flow.NotifyTarget{Notifier: "chat", Destination: "#first"},
		flow.NotifyTarget{Notifier: "hang", Destination: "#oncall"},
		flow.NotifyTarget{Notifier: "hang", Destination: "#oncall-2"},
		flow.NotifyTarget{Notifier: "chat", Destination: "#last"},
	)
	start := time.Now()
	sent, failures, _ := a.sendWatchNotifications(t.Context(), notifierRegistry(t), "", res)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("a hung notifier held the round for %s", elapsed)
	}
	want := []string{
		"notifier hang for #oncall: stopped: the round's notifier budget ran out",
		"notifier hang for #oncall-2: not sent: the round's 200ms notifier budget ran out",
		"notifier chat for #last: not sent: the round's 200ms notifier budget ran out",
	}
	if sent != 1 || !reflect.DeepEqual(failures, want) {
		t.Fatalf("sent %d, failures %s", sent, strings.Join(failures, "; "))
	}
}

func TestWatchNotificationSaysWhenBacklogWasFull(t *testing.T) {
	target := flow.NotifyTarget{Notifier: "chat", Destination: "#checkout"}
	full := newWatchNotification("https://board.example.com/", flow.WatchNotice{Workstream: "default", Source: "checkout-watch", Component: "checkout", Title: "timeouts rose", Tier: 2, Trigger: flow.NotifyNewCluster}, target)
	if full.OpenedItem || full.ItemID != "" || full.Link != "https://board.example.com/?workstream=default" ||
		full.Text != "checkout: timeouts rose (tier 2). Backlog is full, so watcher checkout-watch opened no item. https://board.example.com/?workstream=default" {
		t.Fatalf("Backlog-full notification = %+v", full)
	}
	escalated := newWatchNotification("", flow.WatchNotice{Workstream: "default", Source: "checkout-watch", Component: "checkout", ItemID: "I4", Title: "checkout down", Tier: 3, Trigger: flow.NotifyEscalation}, target)
	if !escalated.OpenedItem || escalated.Link != "" || escalated.Text != "checkout: checkout down raised Backlog item I4 to tier 3." {
		t.Fatalf("escalation notification = %+v", escalated)
	}
}

func TestParseNotifyTarget(t *testing.T) {
	for value, want := range map[string]flow.NotifyTarget{
		"chat=#checkout":                   {Notifier: "chat", Destination: "#checkout"},
		"chat=#checkout@escalation":        {Notifier: "chat", Destination: "#checkout", On: []flow.NotifyTrigger{flow.NotifyEscalation}},
		"pager=team@both":                  {Notifier: "pager", Destination: "team", On: []flow.NotifyTrigger{flow.NotifyNewCluster, flow.NotifyEscalation}},
		"chat=pat@example.com":             {Notifier: "chat", Destination: "pat@example.com"},
		"chat=pat@example.com@new_cluster": {Notifier: "chat", Destination: "pat@example.com", On: []flow.NotifyTrigger{flow.NotifyNewCluster}},
	} {
		got, err := parseNotifyTarget(value)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, %v", value, got, err)
		}
	}
	for _, bad := range []string{"chat", "=#checkout", "chat="} {
		if _, err := parseNotifyTarget(bad); err == nil {
			t.Errorf("%s parsed", bad)
		}
	}
}
