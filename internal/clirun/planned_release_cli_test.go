package clirun_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func plannedReleaseCLIEnv(t *testing.T) (*clienv.Env, *clienv.RunClock) {
	t.Helper()
	clock := clienv.NewRunClockAt(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	e := clienv.NewEnvWithClock(t, store.NewMemory(), clock)
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Export", Owner: "pat"},
		{Ref: "ACME-2", Title: "Import", Owner: "pat"},
		{Ref: "ACME-3", Title: "Report", Owner: "pat"},
	}}))
	return e, clock
}

func showPlannedRelease(t *testing.T, e *clienv.Env, id string) flow.PlannedRelease {
	t.Helper()
	var release flow.PlannedRelease
	if err := json.Unmarshal([]byte(e.OK("pat", "release", "planned", "show", id)), &release); err != nil {
		t.Fatal(err)
	}
	return release
}

func TestReleasePlannedCreateJoinListShow(t *testing.T) {
	e, _ := plannedReleaseCLIEnv(t)
	out := e.OK("pat", "release", "planned", "create", "--workstream", "default", "--item", "I1", "--name", "Usage export", "--owner", "pat",
		"--hypothesis", "CSV downloads replace export requests.", "--hypothesis-from", "I1")
	if !strings.Contains(out, flow.EvPlannedReleaseCreated) {
		t.Fatal(out)
	}
	e.OK("pat", "release", "planned", "join", "REL1", "--item", "I2")
	release := showPlannedRelease(t, e, "REL1")
	if release.Name != "Usage export" || release.Owner != "pat" || release.HypothesisFrom != "I1" || release.Status != flow.PlannedReleasePlanned ||
		len(release.Members) != 2 || release.Members[0].ItemID != "I1" || release.Members[1].ItemID != "I2" {
		t.Fatalf("release = %+v", release)
	}
	table := e.OK("pat", "release", "planned", "list", "--workstream", "default")
	if !strings.Contains(table, "REL1") || !strings.Contains(table, "planned") || !strings.Contains(table, "I1,I2") || !strings.Contains(table, "Usage export") {
		t.Fatal(table)
	}
	var listed []flow.PlannedRelease
	if err := json.Unmarshal([]byte(e.OK("pat", "release", "planned", "list", "--json")), &listed); err != nil || len(listed) != 1 || listed[0].ID != "REL1" {
		t.Fatal(listed, err)
	}
	if empty := e.OK("pat", "release", "planned", "list", "--workstream", "other", "--json"); strings.TrimSpace(empty) != "[]" {
		t.Fatal(empty)
	}
	if out, code := e.Run("pat", "release", "planned", "show", "REL9"); code == 0 || !strings.Contains(out, `unknown release "REL9"`) {
		t.Fatal(out, code)
	}
	if out, code := e.Run("pat", "release", "planned", "create", "--workstream", "default", "--name", "x", "--owner", "pat", "--hypothesis", "h"); code != 2 || !strings.Contains(out, "--item") {
		t.Fatal(out, code)
	}
	if len(e.Board().Releases) != 1 {
		t.Fatal("a refused create recorded a release")
	}
}

func TestReleaseProposeTagsAPlanningItem(t *testing.T) {
	e, _ := plannedReleaseCLIEnv(t)
	e.OK("pat", "release", "planned", "create", "--workstream", "default", "--item", "I1", "--name", "Usage export", "--owner", "pat", "--hypothesis", "CSV downloads replace export requests.")
	if out, code := e.Run("pat", "release", "propose", "I2", "--release", "REL1"); code == 0 || !strings.Contains(out, "a plan tags its release while it is planning") {
		t.Fatal(out, code)
	}
	e.OK("pat", "plan", "start", "I2")
	e.OK("pat", "plan", "start", "I3")
	e.OK("pat", "release", "propose", "I2", "--release", "REL1", "--slice", "1")
	rollout := e.File("rollout.json", flow.ReleaseRollout{Flag: "report", OldPath: "report/legacy.go", Rollback: "turn report off",
		Steps: []flow.RolloutStep{{Audience: "everyone", HealthCheck: "report errors", Observe: "1h"}}})
	e.OK("pat", "release", "propose", "I3", "--name", "Reports", "--owner", "pat", "--hypothesis", "Reports replace exports.", "--rollout", rollout)
	for _, item := range e.Board().Items {
		switch item.ID {
		case "I2":
			if item.ProposedRelease == nil || item.ProposedRelease.Release != "REL1" || len(item.ProposedRelease.Slices) != 1 || item.ProposedRelease.Slices[0] != 1 {
				t.Fatalf("I2 = %+v", item.ProposedRelease)
			}
		case "I3":
			if item.ProposedRelease == nil || item.ProposedRelease.New == nil || item.ProposedRelease.New.Name != "Reports" || item.ProposedRelease.New.Rollout == nil {
				t.Fatalf("I3 = %+v", item.ProposedRelease)
			}
		}
	}
	if out, code := e.Run("pat", "release", "propose", "I2", "--release", "REL1", "--name", "Other"); code != 2 || !strings.Contains(out, "cannot be combined") {
		t.Fatal(out, code)
	}
}

func TestReleasePlannedRolloutStepResumeAndSignoff(t *testing.T) {
	clock := clienv.NewRunClockAt(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	e := clienv.NewEnvWithClock(t, store.NewMemory(), clock)
	clienv.SeedRelease(e)
	rollout := e.File("rollout.json", flow.ReleaseRollout{Flag: "csv-export", OldPath: "export/legacy.go", Rollback: "turn csv-export off",
		Steps: []flow.RolloutStep{{Audience: "everyone", HealthCheck: "export errors", Observe: "1h"}}})
	e.OK("pat", "release", "planned", "create", "--workstream", "default", "--item", "I1", "--name", "Usage export", "--owner", "pat",
		"--hypothesis", "CSV downloads replace export requests.", "--rollout", rollout)
	if out, code := e.Run("pat", "release", "planned", "signoff", "REL1"); code == 0 || !strings.Contains(out, "the owner signs off once the rollout completes") {
		t.Fatal(out, code)
	}
	if out, code := e.Run("pat", "release", "planned", "step", "REL1", "--step", "1", "--outcome", "passed"); code != 2 || !strings.Contains(out, "a passed health check needs a summary") {
		t.Fatal(out, code)
	}
	check := func() {
		t.Helper()
		e.OK("operator", "tick")
		clock.Advance(2 * time.Hour)
		e.OK("operator", "tick")
		if release := showPlannedRelease(t, e, "REL1"); release.Status != flow.PlannedReleaseRolling || release.Phase != flow.RolloutChecking {
			t.Fatalf("release = %+v", release)
		}
	}
	check()
	if out, code := e.Run("pat", "release", "planned", "advance", "REL1", "--step", "2"); code == 0 || !strings.Contains(out, "release REL1 is not waiting for a person to advance it") {
		t.Fatal(out, code)
	}
	e.OK("pat", "release", "planned", "step", "REL1", "--step", "1", "--outcome", "failed", "--reason", "error rate doubled")
	if release := showPlannedRelease(t, e, "REL1"); release.Phase != flow.RolloutPaused || len(release.Results) != 1 || release.Results[0].Reason != "error rate doubled" {
		t.Fatalf("release = %+v", release)
	}
	e.OK("pat", "release", "planned", "resume", "REL1", "--step", "1")
	check()
	e.OK("pat", "release", "planned", "step", "REL1", "--step", "1", "--outcome", "passed", "--summary", "errors flat", "--evidence", "https://example.com/dash/1")
	if release := showPlannedRelease(t, e, "REL1"); release.Status != flow.PlannedReleaseRolledOut {
		t.Fatalf("release = %+v", release)
	}
	e.OK("pat", "release", "planned", "signoff", "REL1", "--note", "hypothesis held", "--link", "https://example.com/report/1")
	release := showPlannedRelease(t, e, "REL1")
	if release.Status != flow.PlannedReleaseDone || release.SignedOffBy != "pat" || release.SignoffNote != "hypothesis held" || release.SignoffLink != "https://example.com/report/1" {
		t.Fatalf("release = %+v", release)
	}
	if item := e.Board().Items[0]; item.Status != flow.ItemDone {
		t.Fatalf("item = %+v", item)
	}
}
