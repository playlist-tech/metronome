package cli_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestIntentionalWaitCLI(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.ApprovedItem(e, flow.BacklogItem{Ref: "EX-1", Title: "Example", Owner: "pat", PredictedTier: clienv.Intp(1)}, []flow.SliceSpec{{Title: "Example", Repo: "acme/app", Approvers: []string{"rev"}}})
	day := time.Now().UTC().AddDate(0, 0, 7).Format(time.DateOnly)
	revisit, _ := time.Parse(time.DateOnly, day)

	e.OK("pat", "--request-id", "wait-1", "wait", "I1.1", "--reason", "Waiting on the vendor", "--revisit", day)
	e.OK("pat", "--request-id", "wait-1", "wait", "I1.1", "--reason", "Waiting on the vendor", "--revisit", day)
	board := e.Board()
	if w := board.Slices[0].IntentionalWait; w == nil || w.By != "pat" || w.Reason != "Waiting on the vendor" || !w.RevisitAt.Equal(revisit) {
		t.Fatalf("slice wait = %+v", w)
	}
	e.OK("operator", "wait", "I1", "--reason", "Item waits too", "--revisit", revisit.Add(time.Hour).Format(time.RFC3339))
	text := e.OK("pat", "board")
	for _, want := range []string{
		"I1: waiting intentionally until " + revisit.Add(time.Hour).Format(time.RFC3339) + " (set by operator): Item waits too",
		"I1.1: waiting intentionally until " + revisit.Format(time.RFC3339) + " (set by pat): Waiting on the vendor",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("board does not show %q:\n%s", want, text)
		}
	}
	if output, code := e.Run("stranger", "wait", "I1.1", "--clear"); code != 1 || !strings.Contains(output, "intentional wait requires") {
		t.Fatal(code, output)
	}
	if output, code := e.Run("pat", "wait", "I1.1", "--reason", "Late", "--revisit", "2020-01-01"); code != 1 || !strings.Contains(output, "revisit date must be in the future") {
		t.Fatal(code, output)
	}
	e.OK("pat", "wait", "I1.1", "--clear")
	e.OK("pat", "wait", "I1.1", "--clear")
	if board := e.Board(); board.Slices[0].IntentionalWait != nil || board.Items[0].IntentionalWait == nil {
		t.Fatalf("after clear: slice %+v item %+v", board.Slices[0].IntentionalWait, board.Items[0].IntentionalWait)
	}
	for _, args := range [][]string{{"wait"}, {"wait", "I1.1"}, {"wait", "I1.1", "--reason", "x"}, {"wait", "I1.1", "--revisit", day}, {"wait", "I1.1", "--clear", "--reason", "x"},
		{"wait", "I1.1", "--reason", "x", "--revisit", "next week"}, {"wait", "I1.1", "I1.2", "--clear"}} {
		if output, code := e.Run("pat", args...); code != 2 {
			t.Fatal(args, output, code)
		}
	}
}

func TestIntentionalWaitMCPTools(t *testing.T) {
	e, engine := clienv.NewWriteEnv(t)
	ctx := t.Context()
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(engine.SyncBacklog(ctx, "operator", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
	must(engine.StartPlan(ctx, "pat", "", "", "I1"))
	must(engine.ProposePlan(ctx, "planner", "", "I1", []flow.SliceSpec{{Title: "Export API", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	must(engine.ApprovePlan(ctx, "pat", "", "I1", nil))
	var forms atomic.Int32
	var messages []string
	options := clienv.MCPClientOptions{Elicit: func(_ context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		forms.Add(1)
		messages = append(messages, request.Params.Message)
		content := map[string]any{"confirm": true}
		if strings.HasPrefix(request.Params.Message, "Record") {
			content["reason"] = "Edited in form"
		}
		return &mcp.ElicitResult{Action: "accept", Content: content}, nil
	}}
	revisit := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
	peer := clienv.StartMCPWith(t, e.Deps(), options, clienv.MCPArgs("pat", "--write")...)
	var out map[string]any
	peer.OK("set_intentional_wait", map[string]any{"target_id": "I1.1", "reason": "Waiting", "revisit": revisit.Format(time.RFC3339)}, &out)
	if out["status"] != "wait_annotated" || out["changed"] != true {
		t.Fatal(out)
	}
	if !strings.Contains(messages[0], "slice I1.1") || !strings.Contains(messages[0], revisit.Format(time.RFC3339)) {
		t.Fatal(messages[0])
	}
	var wait *flow.IntentionalWait
	engine.View(func(s *flow.State) { wait = s.Slices["I1.1"].IntentionalWait })
	if wait == nil || wait.Reason != "Edited in form" || wait.By != "pat" || !wait.RevisitAt.Equal(revisit) {
		t.Fatalf("wait = %+v", wait)
	}
	peer.Fails("set_intentional_wait", map[string]any{"target_id": "I1.1", "reason": "Waiting", "revisit": "soon"}, "revisit takes a date")
	peer.Fails("set_intentional_wait", map[string]any{"target_id": "I9.9", "reason": "Waiting", "revisit": revisit.Format(time.RFC3339)}, "unknown slice")
	peer.Fails("set_intentional_wait", map[string]any{"target_id": "I1", "reason": "Waiting", "revisit": "2020-01-01"}, "future")

	peer.OK("clear_intentional_wait", map[string]any{"target_id": "I1.1"}, &out)
	if out["status"] != "wait_cleared" || !strings.Contains(messages[len(messages)-1], "Edited in form") {
		t.Fatal(out, messages[len(messages)-1])
	}
	peer.OK("clear_intentional_wait", map[string]any{"target_id": "I1.1"}, &out)
	if out["changed"] != false || !strings.Contains(messages[len(messages)-1], "None is set") {
		t.Fatal(out, messages[len(messages)-1])
	}

	stranger := clienv.StartMCPWith(t, e.Deps(), options, clienv.MCPArgs("stranger", "--write")...)
	stranger.Fails("set_intentional_wait", map[string]any{"target_id": "I1.1", "reason": "Waiting", "revisit": revisit.Format(time.RFC3339)}, "intentional wait requires")
	stranger.Fails("clear_intentional_wait", map[string]any{"target_id": "I1"}, "intentional wait requires")
}
