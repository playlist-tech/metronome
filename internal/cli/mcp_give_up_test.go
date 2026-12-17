package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestMCPDropWorkRecordsGiveUpReason(t *testing.T) {
	e := newBriefEnv(t)
	p := startMCP(t, e.deps(), mcpArgs("agent", "--runner", "laptop")...)
	p.ok("next_work", map[string]any{"slice": "I1.1"}, nil)
	token := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	for _, in := range []map[string]any{
		{"run_id": "R1", "reason": strings.Repeat("x", 501)},
		{"run_id": "R1", "reason": "bell\a"},
		{"run_id": "R1", "reason": "token " + token},
		{"run_id": "R1", "reason": "ghp_" + strings.Repeat("A", 36)},
		{"run_id": "R1", "reason": "fine", "act_next": "reviewer"},
	} {
		p.fails("drop_work", in)
		if run := e.runRecord("R1"); run.Closed {
			t.Fatalf("rejected drop_work %v closed the run: %+v", in, run)
		}
	}
	p.ok("renew", map[string]any{"run_id": "R1"}, nil)
	p.ok("drop_work", map[string]any{"run_id": "R1", "reason": "Blocked on access to acme/app", "act_next": "operator"}, nil)
	if run := e.runRecord("R1"); !run.Closed || run.ClosedReason != flow.CloseReleased || run.GiveUpReason != "Blocked on access to acme/app" || run.ActNext != flow.ActNextOperator {
		t.Fatalf("drop_work with reason: %+v", run)
	}
	p.ok("next_work", map[string]any{"slice": "I1.1"}, nil)
	p.ok("drop_work", map[string]any{"run_id": "R2"}, nil)
	if run := e.runRecord("R2"); !run.Closed || run.GiveUpReason != "" || run.ActNext != flow.ActNextRunner {
		t.Fatalf("drop_work without reason: %+v", run)
	}
	if code := p.close(); code != 0 {
		t.Fatal(code, p.stderr.String())
	}
	for _, output := range append([]string{p.stdout.String(), p.stderr.String()}, p.results...) {
		if strings.Contains(output, token) || strings.Contains(output, "ghp_") {
			t.Fatalf("credential in tool output: %.200s", output)
		}
	}
}
