package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestDropRecordsGiveUpReason(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	e.OK("sam", "next", "--runner", "laptop")
	token := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	for _, args := range [][]string{
		{"--reason", strings.Repeat("x", 501)},
		{"--reason", "two\nlines"},
		{"--reason", "use " + token},
		{"--reason", "ghp_" + strings.Repeat("A", 36)},
		{"--reason", "fine", "--act-next", "reviewer"},
	} {
		out, code := e.Run("sam", append([]string{"drop", "R1"}, args...)...)
		if code == 0 {
			t.Fatalf("drop %q succeeded: %s", args, out)
		}
		if strings.Contains(out, token) || strings.Contains(out, "ghp_") {
			t.Fatalf("rejection reflected the credential: %s", out)
		}
		if run := clienv.RunRecord(e, "R1"); run.Closed {
			t.Fatalf("rejected drop %q closed the run: %+v", args, run)
		}
	}
	e.OK("sam", "drop", "R1", "--reason", "Needs a person to pick the schema", "--act-next", "owner")
	if run := clienv.RunRecord(e, "R1"); !run.Closed || run.ClosedReason != flow.CloseReleased || run.GiveUpReason != "Needs a person to pick the schema" || run.ActNext != flow.ActNextOwner {
		t.Fatalf("drop with reason: %+v", run)
	}
	if out := e.OK("sam", "next", "--runner", "laptop"); !strings.Contains(out, "previous:  run R1\ngave up:   Needs a person to pick the schema (act next: owner)\n") {
		t.Fatalf("next text brief after a drop with reason:\n%s", out)
	}
	e.OK("sam", "drop", "--act-next", "operator", "R2")
	if run := clienv.RunRecord(e, "R2"); !run.Closed || run.GiveUpReason != "" || run.ActNext != flow.ActNextOperator {
		t.Fatalf("drop with act-next only: %+v", run)
	}
	if out := e.OK("sam", "next", "--runner", "laptop"); !strings.Contains(out, "gave up:   no reason given (act next: operator)\n") {
		t.Fatalf("next text brief after a drop with act-next only:\n%s", out)
	}
	e.OK("sam", "drop", "R3")
	if run := clienv.RunRecord(e, "R3"); !run.Closed || run.GiveUpReason != "" || run.ActNext != flow.ActNextRunner {
		t.Fatalf("drop without flags: %+v", run)
	}
	if out, code := e.Run("sam", "drop"); code != 2 || !strings.Contains(out, "usage: drop RUN [--reason TEXT]") {
		t.Fatalf("drop usage: %d %s", code, out)
	}
}
