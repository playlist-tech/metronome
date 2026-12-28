package instance

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/validation"
)

func TestRegisteredRouteCommands(t *testing.T) {
	for _, tc := range []struct {
		command, want string
	}{
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com"}`, ""},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","params":[{"name":"team","pattern":"[a-z]+"}]}`, ""},
		{`{"name":"router","kind":"route","command":["cat"]}`, errRouteActor("router").Error()},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","github_owner":"acme"}`, "github_owner requires intake or publish"},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","github_permissions":"read"}`, "github_permissions requires intake or publish"},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","github_token":{"permissions":{"contents":"read"}}}`, "github_token requires dispatch"},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","cancel":["true"]}`, "cancel requires dispatch"},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","destination_pattern":".*"}`, "destination_pattern requires notify"},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","credential_env":"ACME_FLAGS_TOKEN"}`, "credential_env requires publish"},
		{`{"name":"router","kind":"route","command":[],"actor":"owner@example.com"}`, "registered command router"},
		{`{"name":"router","kind":"route","command":["cat"],"actor":"owner@example.com","params":[{"name":"Team","pattern":"[a-z]+"}]}`, "invalid or duplicate parameter name"},
		{`{"name":"router","kind":"routes","command":["cat"],"actor":"owner@example.com"}`, "kind must be intake, dispatch, publish, notify, advise or route"},
		{`{"name":"router","kind":"Route","command":["cat"],"actor":"owner@example.com"}`, "kind must be intake, dispatch, publish, notify, advise or route"},
	} {
		_, err := Parse(strings.NewReader(`{"version":1,"commands":[` + tc.command + `]}`))
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.command, err, tc.want)
		}
	}
}

func TestRouteActorCheckedBeforeActorDefault(t *testing.T) {
	cfg := Config{Commands: []RegisteredCommand{
		{Name: "advice", Kind: "advise", Command: []string{"cat"}},
		{Name: "router", Kind: "route", Command: []string{"cat"}},
		{Name: "chat", Kind: "publish", Command: []string{"cat"}},
	}}
	issues := &validation.Issues{All: true}
	cfg.checkAdviseActors(issues)
	want := []validation.Issue{
		{Path: "commands.0.actor", Err: errAdviseActor("advice")},
		{Path: "commands.1.actor", Err: errRouteActor("router")},
	}
	if len(issues.List) != len(want) {
		t.Fatalf("actor issues: %+v", issues.List)
	}
	for i, issue := range issues.List {
		if issue.Path != want[i].Path || issue.Err.Error() != want[i].Err.Error() {
			t.Errorf("issue %d: %s %v, want %s %v", i, issue.Path, issue.Err, want[i].Path, want[i].Err)
		}
	}
}

func TestLoopRegistryRouteCommands(t *testing.T) {
	registry, err := (Config{
		Commands: []RegisteredCommand{
			{Name: "router", Kind: "route", Command: []string{"cat"}, Actor: "owner@example.com", Params: []Parameter{{Name: "team", Pattern: "[a-z]+", Required: true}}},
			{Name: "advice", Kind: "advise", Command: []string{"cat"}, Actor: "owner@example.com"},
		},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := registry.Resolve("default", "owners", "route", "router", map[string]string{"team": "data"})
	if err != nil || cmd.Actor != "owner@example.com" || cmd.Kind != "route" {
		t.Fatal(cmd, err)
	}
	for _, tc := range []struct {
		kind, command string
		params        map[string]string
		want          string
	}{
		{"route", "advice", nil, "command advice is not registered for route"},
		{"advise", "router", map[string]string{"team": "data"}, "command router is not registered for advise"},
		{"publish", "router", map[string]string{"team": "data"}, "command router is not registered for publish"},
		{"route", "router", nil, "command router requires parameter team"},
		{"route", "router", map[string]string{"team": "Data!"}, "command router has an invalid parameter team"},
		{"route", "router", map[string]string{"team": "data", "extra": "x"}, "command router has an undeclared parameter"},
		{"route", "missing", nil, "command missing is not registered"},
	} {
		if err := registry.ValidateLoop("default", "owners", tc.kind, tc.command, tc.params); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s/%s: %v, want %q", tc.kind, tc.command, err, tc.want)
		}
	}
}
