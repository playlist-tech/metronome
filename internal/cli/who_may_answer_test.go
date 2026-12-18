package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func whoMayAnswerEnv(t *testing.T) (*env, string, string) {
	t.Helper()
	e := clienv.NewEnv(t)
	clienv.SeedRelease(e)
	e.OK("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
	e.OK("releaser", "release", "report", "--run", "R2", "--outcome", "released", "--summary", "Deployment verified", "--evidence", "https://example.com/deployments/42")
	e.OK("planner", "ask", "--item", "I1", "--type", "answer", "--question", "Which format?", "--owner", "pat")
	var signoff, open string
	for _, f := range e.Board().Flags {
		switch f.Ask {
		case flow.AskVerify:
			signoff = f.ID
		case flow.AskAnswer:
			open = f.ID
		}
	}
	if signoff == "" || open == "" {
		t.Fatalf("flags = %+v", e.Board().Flags)
	}
	return e, signoff, open
}

func TestInboxShowsWhoMayAnswer(t *testing.T) {
	e, signoff, open := whoMayAnswerEnv(t)
	out := e.OK("pat", "inbox", "pat")
	lines := strings.Split(out, "\n")
	if !strings.Contains(lines[0], "WHO MAY ANSWER") {
		t.Fatalf("inbox header:\n%s", out)
	}
	want := map[string]string{signoff: "the item owner", open: "any workstream role"}
	for id, label := range want {
		found := false
		for _, line := range lines[1:] {
			if strings.HasPrefix(line, id+" ") {
				found = true
				if !strings.Contains(line, label) {
					t.Errorf("inbox row for %s lacks %q:\n%s", id, label, line)
				}
			}
		}
		if !found {
			t.Errorf("inbox has no row for %s:\n%s", id, out)
		}
	}

	peer := startMCP(t, e.Deps(), mcpArgs("pat")...)
	var inbox struct {
		Asks []map[string]any `json:"asks"`
	}
	peer.ok("my_inbox", nil, &inbox)
	if peer.close() != 0 {
		t.Fatal(peer.stderr.String())
	}
	got := map[string]string{}
	for _, ask := range inbox.Asks {
		got[ask["id"].(string)] = ask["who_may_answer"].(string)
		if ask["id"] == signoff && ask["answerer"] != string(flow.AnswererItemOwner) {
			t.Errorf("my_inbox answerer for %s = %v", signoff, ask["answerer"])
		}
		if ask["id"] == open && ask["answerer"] != nil {
			t.Errorf("my_inbox answerer for %s = %v, want omitted", open, ask["answerer"])
		}
	}
	for id, label := range want {
		if got[id] != label {
			t.Errorf("my_inbox who_may_answer for %s = %q, want %q", id, got[id], label)
		}
	}
}

func TestAnswerRefusalNamesWhoMayAnswer(t *testing.T) {
	e, signoff, _ := whoMayAnswerEnv(t)
	out, code := e.Run("sam", "answer", signoff, flow.SignoffAnswer)
	if code == 0 || !strings.Contains(out, "requires the item owner") || !strings.Contains(out, "(who may answer: the item owner)") {
		t.Fatalf("answer by sam exited %d:\n%s", code, out)
	}
	if help, _ := e.Run("pat", "help"); !strings.Contains(help, "inbox shows who may answer it, and a refusal names them") {
		t.Fatalf("help:\n%s", help)
	}
	e.OK("pat", "answer", signoff, flow.SignoffAnswer)
}
