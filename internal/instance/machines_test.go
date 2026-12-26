package instance_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/validation"
)

func TestAuthMachines(t *testing.T) {
	valid := func() map[string]any {
		return map[string]any{
			"issuer": "https://platform.example.com", "audience": "metronome-runners", "subject": "repo:acme/app:*", "runner": "build-farm",
			"workstreams": []string{"default"}, "stages": []string{"plan", "execute"},
			"grants": []any{map[string]any{"action": "push_findings", "sources": []string{"alerts"}}, map[string]any{"action": "nudge_runs"}},
		}
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		path   string
	}{
		{"valid", func(map[string]any) {}, ""},
		{"grants only", func(m map[string]any) { delete(m, "stages") }, ""},
		{"sign-in issuer with its own audience", func(m map[string]any) { m["issuer"] = "https://issuer.example.com" }, ""},
		{"missing issuer", func(m map[string]any) { delete(m, "issuer") }, "auth.machines.0.issuer"},
		{"invalid issuer", func(m map[string]any) { m["issuer"] = "http://platform.example.com" }, "auth.machines.0.issuer"},
		{"issuer with query", func(m map[string]any) { m["issuer"] = "https://platform.example.com/?a=b" }, "auth.machines.0.issuer"},
		{"missing audience", func(m map[string]any) { delete(m, "audience") }, "auth.machines.0.audience"},
		{"blank audience", func(m map[string]any) { m["audience"] = " " }, "auth.machines.0.audience"},
		{"people audience on the sign-in issuer", func(m map[string]any) {
			m["issuer"], m["audience"] = "https://issuer.example.com", "metronome"
		}, "auth.machines.0.audience"},
		{"missing subject", func(m map[string]any) { delete(m, "subject") }, "auth.machines.0.subject"},
		{"wildcard subject", func(m map[string]any) { m["subject"] = "*" }, "auth.machines.0.subject"},
		{"subject with spaces", func(m map[string]any) { m["subject"] = "repo acme" }, "auth.machines.0.subject"},
		{"missing runner", func(m map[string]any) { delete(m, "runner") }, "auth.machines.0.runner"},
		{"blank runner", func(m map[string]any) { m["runner"] = " build " }, "auth.machines.0.runner"},
		{"operator runner", func(m map[string]any) { m["runner"] = "pat" }, "auth.machines.0.runner"},
		{"instance actor runner", func(m map[string]any) { m["runner"] = "metronome" }, "auth.machines.0.runner"},
		{"missing workstreams", func(m map[string]any) { delete(m, "workstreams") }, "auth.machines.0.workstreams"},
		{"invalid workstream", func(m map[string]any) { m["workstreams"] = []string{"Team"} }, "auth.machines.0.workstreams.0"},
		{"duplicate workstream", func(m map[string]any) { m["workstreams"] = []string{"default", "default"} }, "auth.machines.0.workstreams.1"},
		{"unknown stage", func(m map[string]any) { m["stages"] = []string{"review"} }, "auth.machines.0.stages.0"},
		{"duplicate stage", func(m map[string]any) { m["stages"] = []string{"plan", "plan"} }, "auth.machines.0.stages.1"},
		{"unknown grant", func(m map[string]any) { m["grants"] = []any{map[string]any{"action": "merge"}} }, "auth.machines.0.grants.0.action"},
		{"duplicate grant", func(m map[string]any) {
			m["grants"] = []any{map[string]any{"action": "nudge_runs"}, map[string]any{"action": "nudge_runs"}}
		}, "auth.machines.0.grants.1.action"},
		{"findings grant without sources", func(m map[string]any) { m["grants"] = []any{map[string]any{"action": "push_findings"}} }, "auth.machines.0.grants.0.sources"},
		{"nudge grant with sources", func(m map[string]any) {
			m["grants"] = []any{map[string]any{"action": "nudge_runs", "sources": []string{"alerts"}}}
		}, "auth.machines.0.grants.0.sources"},
		{"invalid source", func(m map[string]any) {
			m["grants"] = []any{map[string]any{"action": "push_findings", "sources": []string{"Alerts"}}}
		}, "auth.machines.0.grants.0.sources.0"},
		{"unknown field", func(m map[string]any) { m["token"] = "example" }, "decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			machine := valid()
			tc.change(machine)
			raw, _ := json.Marshal(map[string]any{"version": 1, "actor": "metronome", "operators": []string{"pat"}, "auth": map[string]any{
				"issuer": "https://issuer.example.com", "audience": "metronome", "actor_claim": "email", "machines": []any{machine},
			}})
			_, err := instance.Parse(strings.NewReader(string(raw)))
			if tc.path == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("malformed machine entry accepted")
			}
			cfg, err := instance.Decode(raw)
			if tc.path == "decode" {
				if err == nil || !strings.Contains(err.Error(), "unknown field") {
					t.Fatalf("want a decode refusal, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			issues := &validation.Issues{All: true}
			cfg.Check(raw, issues)
			var paths []string
			for _, issue := range issues.List {
				paths = append(paths, issue.Path)
			}
			if !slices.Contains(paths, tc.path) {
				t.Fatalf("want a refusal at %s, got %v", tc.path, paths)
			}
		})
	}
	t.Run("duplicate runner", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]any{"version": 1, "actor": "metronome", "auth": map[string]any{
			"issuer": "https://issuer.example.com", "audience": "metronome", "actor_claim": "email", "machines": []any{valid(), valid()},
		}})
		if _, err := instance.Parse(strings.NewReader(string(raw))); err == nil || !strings.Contains(err.Error(), "more than once") {
			t.Fatalf("duplicate runner accepted: %v", err)
		}
	})
	t.Run("scopes", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]any{"version": 1, "actor": "metronome", "auth": map[string]any{
			"issuer": "https://issuer.example.com", "audience": "metronome", "actor_claim": "email", "machines": []any{valid()},
		}})
		cfg, err := instance.Parse(strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]flow.MachineScope{"build-farm": {
			Workstreams: []string{"default"}, Stages: []string{"plan", "execute"},
			Grants: map[string][]string{flow.GrantPushFindings: {"alerts"}, flow.GrantNudgeRuns: nil},
		}}
		if got := cfg.Auth.MachineScopes(); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
}
