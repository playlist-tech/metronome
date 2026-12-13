package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamStagesCLI(t *testing.T) {
	e := newEnv(t)
	e.ok("pat", "workstream", "create", "full")
	e.ok("pat", "workstream", "create", "lean")
	e.ok("pat", "workstream", "set", "full", "--stages", "refine,plan,execute,test,review,deploy,release", "--stage-skips", "test:max_tier=1;refine:label=small")
	e.ok("pat", "workstream", "set", "lean", "--stages", "plan,execute,review")

	text := e.ok("pat", "workstream", "list")
	for _, want := range []string{
		"full stages: refine, plan, execute, test, review, deploy, release\n",
		"full stage skips: test when tier at most 1; refine when label small\n",
		"lean stages: plan, execute, review\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "default stages:") {
		t.Fatalf("built-in stages listed:\n%s", text)
	}
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || !strings.Contains(fields[1], "/") {
			continue
		}
		rows++
		if fields[0] == "lean" && fields[5] != "off" {
			t.Fatalf("lean release column = %q", fields[5])
		}
		if fields[0] == "full" && fields[5] != "0/2" {
			t.Fatalf("full release column = %q", fields[5])
		}
	}
	if rows != 3 {
		t.Fatalf("table rows = %d in:\n%s", rows, text)
	}

	var views []flow.WorkstreamView
	if err := json.Unmarshal([]byte(e.ok("pat", "workstream", "list", "--json")), &views); err != nil {
		t.Fatal(err)
	}
	for _, view := range views {
		if view.Name == "lean" && strings.Join(view.Stages, ",") != "plan,execute,review" {
			t.Fatalf("lean = %+v", view.Stages)
		}
	}

	for _, args := range [][]string{
		{"workstream", "set", "lean", "--stage-skips", "test:max_tier=1"},
		{"workstream", "set", "lean", "--stages", "plan,execute,review", "--execute", "3"},
		{"workstream", "set", "lean", "--stages", "plan,execute"},
		{"workstream", "set", "lean", "--stages", "plan,execute,review", "--stage-skips", "test:when=1"},
	} {
		if _, code := e.run("pat", args...); code == 0 {
			t.Fatalf("%v succeeded", args)
		}
	}
	e.ok("pat", "workstream", "set", "lean", "--inherit", "stages")
	if text := e.ok("pat", "workstream", "list"); strings.Contains(text, "lean stages:") {
		t.Fatalf("inherited stages still listed:\n%s", text)
	}
}
