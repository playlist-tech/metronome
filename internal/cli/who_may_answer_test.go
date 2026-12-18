package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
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

	peer := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var inbox struct {
		Asks []map[string]any `json:"asks"`
	}
	peer.OK("my_inbox", nil, &inbox)
	if peer.Close() != 0 {
		t.Fatal(peer.Stderr.String())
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

func TestRefusedKindAsksAreNotLabelledAnyWorkstreamRole(t *testing.T) {
	e, _, _ := whoMayAnswerEnv(t)
	e.OK("planner", "ask", "--item", "I1", "--type", "approve", "--question", "Approve the plan?", "--owner", "pat")
	var approval string
	for _, f := range e.Board().Flags {
		if f.Ask == flow.AskApprove {
			approval = f.ID
			if f.Answerer != flow.AnswererNone {
				t.Errorf("board answerer for %s = %q, want none", f.ID, f.Answerer)
			}
		}
	}
	if approval == "" {
		t.Fatalf("flags = %+v", e.Board().Flags)
	}
	out := e.OK("pat", "inbox", "pat")
	found := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, approval+" ") {
			found = true
			if strings.Contains(line, "any workstream role") || !strings.Contains(line, " -  ") {
				t.Errorf("inbox row for the approval ask:\n%s", line)
			}
		}
	}
	if !found {
		t.Fatalf("inbox has no row for %s:\n%s", approval, out)
	}

	peer := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var inbox struct {
		Asks []map[string]any `json:"asks"`
	}
	peer.OK("my_inbox", nil, &inbox)
	if peer.Close() != 0 {
		t.Fatal(peer.Stderr.String())
	}
	for _, ask := range inbox.Asks {
		if ask["id"] == approval {
			if _, ok := ask["who_may_answer"]; ok {
				t.Errorf("my_inbox who_may_answer for %s = %v, want omitted", approval, ask["who_may_answer"])
			}
			if ask["answerer"] != string(flow.AnswererNone) {
				t.Errorf("my_inbox answerer for %s = %v, want none", approval, ask["answerer"])
			}
		}
	}

	for _, actor := range []string{"sam", "stranger"} {
		out, code := e.Run(actor, "answer", approval, "yes")
		if code == 0 || strings.Contains(out, "who may answer") {
			t.Errorf("%s answering the approval ask exited %d:\n%s", actor, code, out)
		}
	}
}

func TestRemoteTerminationHoldShowsItsResolvers(t *testing.T) {
	events := store.NewMemory()
	e := clienv.NewEnvWithStore(t, events)
	clienv.SeedRelease(e)
	hold := `{"flag_id":"F90","subject":{"kind":"item","id":"I1"},"ask":"verify","owner":"pat","question":"Has the remote task ended?",` +
		`"unconfirmed_remote":{"run_id":"R1","dispatcher":{"workstream":"default","name":"build"}}}`
	if _, err := events.Append(t.Context(), []flow.Event{{ID: "fixture-remote-hold", Type: flow.EvFlagRaised, Data: json.RawMessage(hold)}}); err != nil {
		t.Fatal(err)
	}
	e = clienv.NewEnvWithStore(t, events)
	const label = "the ask owner, the item owner or a workstream owner"
	found := false
	for _, f := range e.Board().Flags {
		if f.ID == "F90" {
			found = true
			if f.UnconfirmedRemote == nil || f.Answerer != flow.AnswererRemoteHoldResolver {
				t.Errorf("board hold = %+v, want answerer %q", f, flow.AnswererRemoteHoldResolver)
			}
		}
	}
	if !found {
		t.Fatalf("board has no remote hold: %+v", e.Board().Flags)
	}

	out := e.OK("pat", "inbox", "pat")
	found = false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "F90 ") {
			found = true
			if !strings.Contains(line, label) {
				t.Errorf("inbox row for the remote hold lacks %q:\n%s", label, line)
			}
		}
	}
	if !found {
		t.Fatalf("inbox has no row for F90:\n%s", out)
	}

	peer := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var inbox struct {
		Asks []map[string]any `json:"asks"`
	}
	peer.OK("my_inbox", nil, &inbox)
	if peer.Close() != 0 {
		t.Fatal(peer.Stderr.String())
	}
	found = false
	for _, ask := range inbox.Asks {
		if ask["id"] == "F90" {
			found = true
			if ask["answerer"] != string(flow.AnswererRemoteHoldResolver) || ask["who_may_answer"] != label {
				t.Errorf("my_inbox remote hold = %v", ask)
			}
		}
	}
	if !found {
		t.Fatalf("my_inbox has no remote hold: %v", inbox.Asks)
	}

	out, code := e.Run("stranger", "answer", "F90", "ended")
	if code == 0 || !strings.Contains(out, "only the ask owner, item owner, workstream owner or an instance operator can resolve remote termination verification") ||
		!strings.Contains(out, "(who may answer: "+label+")") {
		t.Errorf("stranger answering the remote hold exited %d:\n%s", code, out)
	}
}
