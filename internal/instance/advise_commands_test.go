package instance

import (
	"strings"
	"testing"
)

func TestRegisteredAdviseCommands(t *testing.T) {
	for _, tc := range []struct {
		command, want string
	}{
		{`{"name":"advice","kind":"advise","command":["cat"],"actor":"owner@example.com"}`, ""},
		{`{"name":"advice","kind":"advise","command":["cat"],"actor":"owner@example.com","params":[{"name":"model","pattern":"[a-z]+"}]}`, ""},
		{`{"name":"advice","kind":"advise","command":["cat"]}`, "an advise command needs the actor"},
		{`{"name":"advice","kind":"advise","command":["cat"],"actor":"owner@example.com","github_owner":"acme"}`, "github_owner requires intake or publish"},
		{`{"name":"advice","kind":"advise","command":["cat"],"actor":"owner@example.com","github_permissions":"read"}`, "github_permissions requires intake or publish"},
		{`{"name":"advice","kind":"advise","command":["cat"],"actor":"owner@example.com","cancel":["true"]}`, "cancel requires dispatch"},
		{`{"name":"advice","kind":"advise","command":["cat"],"actor":"owner@example.com","destination_pattern":".*"}`, "destination_pattern requires notify"},
	} {
		_, err := Parse(strings.NewReader(`{"version":1,"commands":[` + tc.command + `]}`))
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.command, err, tc.want)
		}
	}
}

func TestLoopRegistryAdviseCommands(t *testing.T) {
	registry, err := (Config{
		Commands: []RegisteredCommand{
			{Name: "advice", Kind: "advise", Command: []string{"cat"}, Actor: "owner@example.com", Params: []Parameter{{Name: "model", Pattern: "[a-z]+", Required: true}}},
			{Name: "chat", Kind: "publish", Command: []string{"cat"}},
		},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := registry.Resolve("default", "review-advice", "advise", "advice", map[string]string{"model": "small"})
	if err != nil || cmd.Actor != "owner@example.com" || cmd.Kind != "advise" {
		t.Fatal(cmd, err)
	}
	for _, tc := range []struct {
		kind, command string
		params        map[string]string
		want          string
	}{
		{"advise", "chat", nil, "command chat is not registered for advise"},
		{"publish", "advice", map[string]string{"model": "small"}, "command advice is not registered for publish"},
		{"notify", "advice", nil, "command advice is not registered for notify"},
		{"advise", "advice", nil, "command advice requires parameter model"},
		{"advise", "advice", map[string]string{"model": "Small!"}, "command advice has an invalid parameter model"},
		{"advise", "advice", map[string]string{"model": "small", "extra": "x"}, "command advice has an undeclared parameter"},
		{"advise", "missing", nil, "command missing is not registered"},
	} {
		if err := registry.ValidateLoop("default", "review-advice", tc.kind, tc.command, tc.params); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s/%s: %v, want %q", tc.kind, tc.command, err, tc.want)
		}
	}
	if err := registry.ValidateNotifier("advice", "#general"); err == nil || !strings.Contains(err.Error(), "not registered for notify") {
		t.Fatal(err)
	}
}
