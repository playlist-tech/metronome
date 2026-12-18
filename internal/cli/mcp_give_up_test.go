package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestMCPDropWorkRecordsGiveUpReason(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("agent", "--runner", "laptop")...)
	p.OK("next_work", map[string]any{"slice": "I1.1"}, nil)
	token := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	for _, in := range []map[string]any{
		{"run_id": "R1", "reason": strings.Repeat("x", 501)},
		{"run_id": "R1", "reason": "bell\a"},
		{"run_id": "R1", "reason": "token " + token},
		{"run_id": "R1", "reason": "ghp_" + strings.Repeat("A", 36)},
		{"run_id": "R1", "reason": "fine", "act_next": "reviewer"},
	} {
		p.Fails("drop_work", in)
		if run := clienv.RunRecord(e, "R1"); run.Closed {
			t.Fatalf("rejected drop_work %v closed the run: %+v", in, run)
		}
	}
	p.OK("renew", map[string]any{"run_id": "R1"}, nil)
	p.OK("drop_work", map[string]any{"run_id": "R1", "reason": "Blocked on access to acme/app", "act_next": "operator"}, nil)
	if run := clienv.RunRecord(e, "R1"); !run.Closed || run.ClosedReason != flow.CloseReleased || run.GiveUpReason != "Blocked on access to acme/app" || run.ActNext != flow.ActNextOperator {
		t.Fatalf("drop_work with reason: %+v", run)
	}
	var item struct {
		GaveUp []map[string]string `json:"gave_up"`
	}
	p.OK("get_item", map[string]any{"item_id": "I1"}, &item)
	if len(item.GaveUp) != 1 || item.GaveUp[0]["run_id"] != "R1" || item.GaveUp[0]["slice_id"] != "I1.1" || item.GaveUp[0]["closed_reason"] != flow.CloseReleased ||
		item.GaveUp[0]["give_up_reason"] != "Blocked on access to acme/app" || item.GaveUp[0]["act_next"] != flow.ActNextOperator {
		t.Fatalf("get_item gave_up = %+v", item.GaveUp)
	}
	var next struct {
		Brief struct {
			History struct {
				PreviousRun  string `json:"previous_run"`
				GiveUpReason string `json:"give_up_reason"`
				ActNext      string `json:"act_next"`
			} `json:"history"`
		} `json:"brief"`
	}
	p.OK("next_work", map[string]any{"slice": "I1.1"}, &next)
	if h := next.Brief.History; h.PreviousRun != "R1" || h.GiveUpReason != "Blocked on access to acme/app" || h.ActNext != flow.ActNextOperator {
		t.Fatalf("next brief history = %+v", h)
	}
	p.OK("drop_work", map[string]any{"run_id": "R2"}, nil)
	if run := clienv.RunRecord(e, "R2"); !run.Closed || run.GiveUpReason != "" || run.ActNext != flow.ActNextRunner {
		t.Fatalf("drop_work without reason: %+v", run)
	}
	p.OK("get_item", map[string]any{"item_id": "I1"}, &item)
	if len(item.GaveUp) != 1 || item.GaveUp[0]["run_id"] != "R2" || item.GaveUp[0]["give_up_reason"] != "" || item.GaveUp[0]["act_next"] != flow.ActNextRunner {
		t.Fatalf("get_item gave_up after a drop without reason = %+v", item.GaveUp)
	}
	if code := p.Close(); code != 0 {
		t.Fatal(code, p.Stderr.String())
	}
	for _, output := range append([]string{p.Stdout.String(), p.Stderr.String()}, p.Results...) {
		if strings.Contains(output, token) || strings.Contains(output, "ghp_") {
			t.Fatalf("credential in tool output: %.200s", output)
		}
	}
}
