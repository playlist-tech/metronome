package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamStagesCLI(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("pat", "workstream", "create", "full")
	e.OK("pat", "workstream", "create", "lean")
	e.OK("pat", "workstream", "set", "full", "--stages", "refine,plan,execute,test,review,deploy,release", "--stage-skips", "test:max_tier=1;refine:label=small")
	e.OK("pat", "workstream", "set", "lean", "--stages", "plan,execute,review")

	text := e.OK("pat", "workstream", "list")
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
	if err := json.Unmarshal([]byte(e.OK("pat", "workstream", "list", "--json")), &views); err != nil {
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
		if _, code := e.Run("pat", args...); code == 0 {
			t.Fatalf("%v succeeded", args)
		}
	}
	e.OK("pat", "workstream", "set", "lean", "--inherit", "stages")
	if text := e.OK("pat", "workstream", "list"); strings.Contains(text, "lean stages:") {
		t.Fatalf("inherited stages still listed:\n%s", text)
	}
}

func TestCriteriaEvidenceCLI(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.ApprovedItem(e, flow.BacklogItem{Ref: "ACME-1", Title: "Offline", Owner: "pat", PredictedTier: clienv.Intp(1), Criteria: []string{"Works offline", "Documented"}},
		[]flow.SliceSpec{{Title: "Change", Repo: "acme/app", Approvers: []string{"rev"}}})
	for _, args := range [][]string{
		{"criteria", "evidence", "I1", "--evidence", "link", "--source", "ci"},
		{"criteria", "evidence", "I1", "--criterion", "Works offline", "--number", "1", "--evidence", "link", "--source", "ci"},
		{"criteria", "evidence", "I1", "--number", "3", "--evidence", "link", "--source", "ci"},
		{"criteria", "evidence", "I1", "--number", "1", "--evidence", "link", "--source", "vibes"},
	} {
		if text, code := e.Run("pat", args...); code == 0 {
			t.Fatalf("%v succeeded: %s", args, text)
		}
	}
	e.OK("pat", "criteria", "evidence", "I1", "--number", "1", "--evidence", "https://ci.example.com/run/1", "--source", "test")
	text := e.OK("pat", "status", "I1")
	for _, want := range []string{
		"  - Works offline\n    evidence (test, pat): https://ci.example.com/run/1\n",
		"  - Documented\n    evidence: missing\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	e.OK("pat", "criteria", "evidence", "I1", "--criterion", "Documented", "--evidence", "docs/offline.md", "--source", "builder")
	if text := e.OK("pat", "status", "I1"); strings.Contains(text, "evidence: missing") {
		t.Fatalf("evidence still missing:\n%s", text)
	}
}
