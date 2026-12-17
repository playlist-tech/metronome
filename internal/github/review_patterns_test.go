package github_test

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func TestIsCICommand(t *testing.T) {
	settings := flow.ReviewSettings{CICommandPrefixes: []string{"/ci run", "/retest"}}
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{name: "body equal to a prefix", body: "/retest", want: true},
		{name: "body equal to a prefix with surrounding whitespace", body: "  /ci run\n", want: true},
		{name: "prefix followed by a space and args", body: "/ci run example-build --verbose", want: true},
		{name: "prefix as a substring of a longer first token", body: "/retesting", want: false},
		{name: "prefix as a substring of a longer later token", body: "/ci running", want: false},
		{name: "multi-line body", body: "/retest\nplease also fix the typo", want: false},
		{name: "multi-line body starting with args", body: "/ci run example\n\nand look at foo.go", want: false},
		{name: "prefix not at the start", body: "please /retest", want: false},
		{name: "empty body", body: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := github.IsCICommand(settings, tc.body); got != tc.want {
				t.Fatalf("IsCICommand(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
	for _, body := range []string{"/retest", "/ci run", ""} {
		if github.IsCICommand(flow.DefaultReviewSettings(), body) {
			t.Fatalf("an empty prefix list matched %q", body)
		}
	}
}

func TestIsNoFindings(t *testing.T) {
	configured := flow.ReviewSettings{NoFindingsPatterns: []string{"Looks good to me, ship it"}}
	nested := flow.ReviewSettings{NoFindingsPatterns: []string{"All clear", "All clear from example-reviewer"}}
	for _, tc := range []struct {
		name     string
		settings flow.ReviewSettings
		body     string
		want     bool
	}{
		{name: "all-clear body", body: "No issues found.", want: true},
		{name: "all-clear severity tally", body: "CRITICAL: 0, HIGH: 0, MEDIUM: 0, LOW: 0", want: true},
		{name: "all-clear markdown", body: "**Reviewed:** nothing to report. No findings.", want: true},
		{name: "all-clear that also lists a finding", body: "No high-severity issues found.\n\n- `internal/acme/example.go`: nil dereference when the list is empty", want: false},
		{name: "all-clear with a severity finding", body: "No issues found.\n\nHIGH: 2 issues", want: false},
		{name: "finding only", body: "MEDIUM: the retry loop never backs off", want: false},
		{name: "configured pattern only matches when configured", body: "Looks good to me, ship it!", want: false},
		{name: "workstream-configured pattern", settings: configured, body: "Looks good to me, ship it!", want: true},
		{name: "workstream-configured pattern is case-insensitive", settings: configured, body: "LOOKS GOOD TO ME, SHIP IT", want: true},
		{name: "workstream-configured pattern with all-clear wording", settings: configured, body: "Looks good to me, ship it. No issues found.", want: true},
		{name: "workstream-configured pattern beside a finding", settings: configured, body: "Looks good to me, ship it, once the race in example.go is fixed", want: false},
		{name: "workstream-configured pattern beside a severity finding", settings: configured, body: "Looks good to me, ship it\n\nHIGH: 1", want: false},
		{name: "longer workstream-configured pattern listed after a shorter one it contains", settings: nested, body: "All clear from example-reviewer", want: true},
		{name: "workstream-configured pattern beside all-clear wording without a zero", settings: nested, body: "All clear from example-reviewer. Issues found.", want: false},
		{name: "empty body", settings: configured, body: "  ", want: false},
		{name: "wording without a zero", body: "Looks good", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := github.IsNoFindings(tc.settings, tc.body); got != tc.want {
				t.Fatalf("IsNoFindings(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}
