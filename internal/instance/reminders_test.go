package instance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamRemindersInheritDefaults(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"version":1,
		"workstream_defaults":{"reminders":{"remind_after":"24h","escalate_to":"owner"}},
		"workstreams":[
			{"name":"team","owners":["pat"],"reminders":{"max_reminders":2}},
			{"name":"quiet","owners":["pat"],"reminders":{"remind_after":"0s"}},
			{"name":"plain","owners":["pat"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	reminders := cfg.ReminderConfig()
	for ws, want := range map[string]flow.ReminderPolicy{
		"team":    {RemindAfter: 24 * time.Hour, MaxReminders: 2, EscalateTo: flow.EscalateOwner},
		"quiet":   {MaxReminders: 1, EscalateTo: flow.EscalateOwner},
		"plain":   {RemindAfter: 24 * time.Hour, MaxReminders: 1, EscalateTo: flow.EscalateOwner},
		"runtime": {RemindAfter: 24 * time.Hour, MaxReminders: 1, EscalateTo: flow.EscalateOwner},
	} {
		if got := reminders.Policy(ws); got != want {
			t.Errorf("%s = %+v; want %+v", ws, got, want)
		}
	}
	empty, err := Parse(strings.NewReader(`{"version":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if empty.ReminderConfig().Policy("default").Enabled() {
		t.Fatal("reminders must be off without a policy")
	}
}

func TestWorkstreamRemindersInvalid(t *testing.T) {
	for _, test := range []struct{ name, config, want string }{
		{"defaults interval", `"workstream_defaults":{"reminders":{"remind_after":"10s"}}`, "reminders.remind_after"},
		{"defaults escalation", `"workstream_defaults":{"reminders":{"escalate_to":"team"}}`, "reminders.escalate_to"},
		{"workstream count", `"workstreams":[{"name":"team","owners":["pat"],"reminders":{"max_reminders":11}}]`, "reminders.max_reminders"},
		{"workstream interval", `"workstreams":[{"name":"team","owners":["pat"],"reminders":{"remind_after":"later"}}]`, "reminders.remind_after"},
		{"unknown field", `"workstreams":[{"name":"team","owners":["pat"],"reminders":{"remind_every":"1h"}}]`, "remind_every"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(`{"version":1,`+test.config+`}`), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatal(err)
			}
		})
	}
}
