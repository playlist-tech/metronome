package cli

import (
	"reflect"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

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
