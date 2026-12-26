package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestRecommendCommand(t *testing.T) {
	e, eng, flag := failedDeployEnv(t)
	integrity := filepath.Join(t.TempDir(), "integrity.json")
	if err := os.WriteFile(integrity, []byte("{\n  \"sig\": \"opaque\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"recommend", flag, "--owner", "pat", "--criteria-revision", "0", "--choice", flow.DeployChoiceRevert,
		"--reason", "the schema change is not backwards compatible", "--advisor", "deploy-advisor", "--run-ref", "run-9",
		"--confidence", "0.75", "--integrity-file", integrity}
	if out, code := e.Run("operator", args...); code == 0 || !strings.Contains(out, "recommendation.mode off") {
		t.Fatalf("%d %s", code, out)
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--recommendation", "loud"); code == 0 || !strings.Contains(out, "recommendation.mode must be one of off, record, show") {
		t.Fatalf("%d %s", code, out)
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--recommendation", "record", "--execute", "2"); code == 0 || !strings.Contains(out, "cannot be combined") {
		t.Fatalf("%d %s", code, out)
	}
	e.OK("operator", "workstream", "set", "default", "--recommendation", "record")
	if out, code := e.Run("pat", args...); code == 0 || !strings.Contains(out, "who may attach") {
		t.Fatalf("%d %s", code, out)
	}
	if out, code := e.Run("operator", "recommend", flag, "--criteria-revision", "0", "--choice", "revert", "--reason", "x", "--advisor", "x"); code == 0 || !strings.Contains(out, "usage: recommend") {
		t.Fatalf("%d %s", code, out)
	}
	e.OK("operator", args...)
	var rec *flow.Recommendation
	eng.View(func(s *flow.State) { rec = s.CurrentRecommendation(flag) })
	if rec == nil || rec.Choice != flow.DeployChoiceRevert || rec.Integrity != "{\n  \"sig\": \"opaque\"\n}\n" || rec.Confidence == nil || *rec.Confidence != 0.75 || rec.RunRef != "run-9" {
		t.Fatalf("%+v", rec)
	}
	e.OK("operator", "recommend", flag, "--owner", "pat", "--criteria-revision", "0", "--abstain", "--missing-fact", "pipeline logs", "--missing-fact", "schema diff",
		"--reason", "cannot read the pipeline", "--advisor", "deploy-advisor")
	eng.View(func(s *flow.State) { rec = s.CurrentRecommendation(flag) })
	if rec == nil || !rec.Abstain || rec.Replaces != flag+".r1" || strings.Join(rec.MissingFacts, "|") != "pipeline logs|schema diff" {
		t.Fatalf("%+v", rec)
	}
	if inbox := e.OK("pat", "inbox", "pat"); !strings.Contains(inbox, flag) || strings.Contains(inbox, "cannot read the pipeline") || strings.Contains(inbox, "deploy-advisor") {
		t.Fatalf("record mode showed the recommendation in the inbox: %s", inbox)
	}
	result, err := eng.ResolveDeployFailure(t.Context(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", "")
	clienv.MustWrite(t, result, err)
}

func TestHelpKeepsAnswerChoicesUnderAnswer(t *testing.T) {
	e, _, _ := failedDeployEnv(t)
	lines := strings.Split(e.OK("pat", "help"), "\n")
	answer, recommend := -1, -1
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "  answer [--choice CHOICE] FLAG TEXT"):
			answer = i
		case strings.HasPrefix(line, "  recommend FLAG"):
			recommend = i
		}
	}
	if answer < 0 || recommend < 0 || recommend < answer+4 {
		t.Fatalf("answer at %d, recommend at %d:\n%s", answer, recommend, strings.Join(lines, "\n"))
	}
	for i, want := range []string{"CHOICE (failed-release asks): run-again, fix-forward, release-done, drop", "CHOICE (failed-deploy asks): run-again, fix-forward, revert, deploy-done, drop", "revert adds one slice"} {
		if !strings.Contains(lines[answer+1+i], want) {
			t.Fatalf("answer line %d is %q, want %q", i+1, lines[answer+1+i], want)
		}
	}
	block := strings.Join(lines[recommend:recommend+4], "\n")
	if !strings.Contains(block, "attach an advisory recommendation to an open ask") || !strings.Contains(block, "approve or send-back") || strings.Contains(block, "revert adds one slice") {
		t.Fatalf("recommend block:\n%s", block)
	}
}
