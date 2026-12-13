package instance

import (
	"slices"
	"testing"
)

func TestGitHubProjectAddParamConnector(t *testing.T) {
	profile := Connector{Name: "issues", Kind: "github", Instance: "team", Assignee: "pat", Repos: []string{"acme/app"}, Projects: []string{"acme/3"}, Publish: true}
	policy, err := (Config{Connectors: []Connector{profile}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"github", "publish", "--project=acme/3", "--instance=team", "--assignee=pat"}
	for _, tt := range []struct {
		name   string
		params map[string]string
		want   []string
	}{
		{"absent", map[string]string{"repo": "acme/app", "project": "acme/3"}, base},
		{"false", map[string]string{"repo": "acme/app", "project": "acme/3", "project_add": "false"}, base},
		{"true", map[string]string{"repo": "acme/app", "project": "acme/3", "project_add": "true"}, append(slices.Clone(base), "--project-add")},
		{"true with comment reads", map[string]string{"repo": "acme/app", "project": "acme/3", "project_add": "true", "comment_claims": "read"}, append(slices.Clone(base), "--project-add")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resolved, err := policy.ResolveSource("default", "app", "issues", tt.params)
			if err != nil || !slices.Equal(resolved.Publish, tt.want) || resolved.PublishTarget != "github acme/app instance=team project=acme/3" {
				t.Fatal(resolved.Publish, resolved.PublishTarget, err)
			}
		})
	}
	for _, value := range []string{"yes", "1", "TRUE", "on", " true", ""} {
		if _, err := policy.ResolveSource("default", "app", "issues", map[string]string{"repo": "acme/app", "project": "acme/3", "project_add": value}); err == nil {
			t.Fatalf("accepted project_add=%q", value)
		}
	}
	for name, params := range map[string]map[string]string{
		"without a project":    {"repo": "acme/app", "project_add": "true"},
		"with comment publish": {"repo": "acme/app", "project": "acme/3", "project_add": "true", "comment_claims": "write"},
	} {
		if _, err := policy.ResolveSource("default", "app", "issues", params); err == nil {
			t.Fatalf("accepted project_add %s", name)
		}
	}
}
