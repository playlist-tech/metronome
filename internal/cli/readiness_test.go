package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamReadyPrintsTheReportAndReleaseSettingsPrintItWhenThereIsSomethingToReport(t *testing.T) {
	e := clienv.NewEnv(t)
	if text := e.OK("pat", "workstream", "ready", "default"); text != "workstream default ready: every queued slice, submitted slice and release has a next actor\n" {
		t.Fatalf("empty report = %q", text)
	}
	if text := e.OK("operator", "workstream", "create", "team"); strings.Contains(text, "ready:") {
		t.Fatalf("create printed an empty report: %s", text)
	}

	clienv.SeedRelease(e)
	text := e.OK("pat", "workstream", "ready", "default")
	for _, want := range []string{
		"workstream default ready: 1 with no next actor, 0 deferred, 0 manual\n",
		"problem no_release_path I1: ACME-1 waits for release, unassigned, and the workstream has no Release dispatcher, and the workstream declares no manual release path\n",
		"  who can act: operator\n",
		"  recovery: metronome dispatcher add default NAME --stage release --command REGISTERED_COMMAND --runner RUNNER\n",
		"  waiting behind: 0\n",
		"  alert: not covered: no flow-health check covers this case; no valid notification target\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("report lacks %q:\n%s", want, text)
		}
	}

	var report flow.Readiness
	if err := json.Unmarshal([]byte(e.OK("pat", "workstream", "ready", "default", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	if report.Workstream != "default" || report.Problems != 1 || len(report.Cases) != 1 || report.Cases[0].Kind != flow.ReadinessNoReleasePath || report.Cases[0].ItemID != "I1" {
		t.Fatalf("json report = %+v", report)
	}

	text = e.OK("operator", "workstream", "set", "default", "--release", "2")
	if !strings.Contains(text, "workstream default ready: 1 with no next actor, 0 deferred, 0 manual\n") ||
		!strings.Contains(text, "problem no_release_path I1: ") {
		t.Fatalf("set --release did not print the report:\n%s", text)
	}

	text = e.OK("operator", "workstream", "set", "default", "--release-manual", "true")
	if !strings.Contains(text, "workstream default ready: 0 with no next actor, 0 deferred, 1 manual\n") ||
		!strings.Contains(text, "manual no_release_path I1: ACME-1 waits for release, which a person finishes: the workstream declares a manual release path\n") ||
		!strings.Contains(text, "  recovery: metronome release-done I1\n") {
		t.Fatalf("set did not print the report:\n%s", text)
	}
	if text, code := e.Run("operator", "workstream", "set", "default", "--release-manual", "yes"); code == 0 {
		t.Fatalf("--release-manual yes accepted: %s", text)
	}

	e.OK("pat", "release-done", "I1")
	if text := e.OK("pat", "workstream", "ready", "default"); !strings.Contains(text, "has a next actor") {
		t.Fatalf("after release-done = %s", text)
	}
	if text := e.OK("operator", "workstream", "set", "default", "--release-manual", "false"); strings.Contains(text, "ready:") {
		t.Fatalf("set printed an empty report: %s", text)
	}
	if text := e.OK("operator", "workstream", "set", "default", "--release", "1"); strings.Contains(text, "ready:") {
		t.Fatalf("set --release printed an empty report: %s", text)
	}
	if text, code := e.Run("pat", "workstream", "ready", "missing"); code == 0 || !strings.Contains(text, "unknown workstream") {
		t.Fatalf("unknown workstream = %d %s", code, text)
	}
	if text := e.OK("pat", "help"); !strings.Contains(text, "workstream ready NAME [--json]") || !strings.Contains(text, "--release-manual true|false") {
		t.Fatal(text)
	}
}
