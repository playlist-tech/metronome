package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func ownerProposedAmend(t *testing.T) (*env, string, string) {
	t.Helper()
	env := clienv.MCPDecisionPlan(t)
	baseline := strconv.FormatInt(env.Board().Items[0].ProposalRevision, 10)
	env.OK("pat", "plan", "approve", "I1")
	env.OK("pat", "criteria", "revise", "I1.1", "--revision", "0", "--reason", "clarified format", "--criterion", "owner criterion")
	env.OK("pat", "plan", "decide", "I1", "--revision", baseline, "--decide", "2=JSON")
	if got := env.Board().Items[0]; got.Decisions[1].Answer != "JSON" || got.Amend == nil {
		t.Fatal(got)
	}
	brief := env.OK("pat", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1")
	for _, fragment := range []string{"resume: amend", "affected positions: [1]", `"position":1,"id":"I1.1"`, "previous answer: CSV", "final answer: JSON"} {
		if !strings.Contains(brief, fragment) {
			t.Fatalf("missing %q in %s", fragment, brief)
		}
	}
	patch := env.File("patch.json", []flow.SliceSpec{{Replaces: 1, Title: "Export JSON", Repo: "acme/app"}})
	env.OK("pat", "plan", "propose", "I1", "--run", "R1", "--slices", patch)
	return env, baseline, patch
}

func TestAmendApproval(t *testing.T) {
	env, baseline, patch := ownerProposedAmend(t)
	first := strconv.FormatInt(env.Board().Items[0].Amend.Revision, 10)
	env.OK("pat", "plan", "propose", "I1", "--approver", "sam", "--slices", patch)
	before := env.Board()
	for _, revision := range []string{"", baseline, first} {
		var pin []string
		if revision != "" {
			pin = []string{"--revision", revision}
		}
		for _, command := range [][]string{{"plan", "approve", "I1"}, {"plan", "send-back", "I1", "--reason", "Needs detail"}} {
			if out, code := env.Run("sam", append(command, pin...)...); code == 0 || !strings.Contains(out, "exact amend revision") {
				t.Fatal(out, code)
			}
		}
	}
	if after := env.Board(); !reflect.DeepEqual(after, before) {
		t.Fatal("stale CLI command changed the board")
	}
	current := strconv.FormatInt(env.Board().Items[0].Amend.Revision, 10)
	env.OK("sam", "plan", "approve", "I1", "--revision", current)
	if board := env.Board(); board.Items[0].Amend != nil || board.Slices[0].Title != "Export JSON" || board.Slices[0].AmendHold {
		t.Fatal(board)
	}
}

func TestAmendFencingMCP(t *testing.T) {
	t.Run("tokenless owner-proposer", func(t *testing.T) {
		env, _, patch := ownerProposedAmend(t)
		before := env.Board()
		peer := clienv.StartMCPWith(t, env.Deps(), clienv.MCPClientOptions{
			Caps: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}},
			Elicit: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				return nil, fmt.Errorf("ineligible action unexpectedly requested confirmation")
			},
		}, clienv.MCPArgs("pat", "--write")...)
		var inbox struct {
			Asks []struct {
				ID       string          `json:"id"`
				Question string          `json:"question"`
				Tool     string          `json:"tool"`
				Other    []string        `json:"other_tools"`
				Amend    *flow.PlanAmend `json:"amend"`
			} `json:"asks"`
		}
		peer.OK("my_inbox", nil, &inbox)
		if len(inbox.Asks) != 1 {
			t.Fatal(inbox)
		}
		ask := inbox.Asks[0]
		if ask.Tool != "" || len(ask.Other) != 0 || ask.Amend == nil || !strings.Contains(ask.Question, "plan propose --approver") {
			t.Fatal(ask)
		}
		args := map[string]any{"item_id": "I1", "revision": ask.Amend.Revision}
		peer.Fails("approve_plan", args, "needs a different actor")
		args["reason"] = "Revise"
		peer.Fails("send_back_plan", args, "did not propose")
		peer.Fails("answer_ask", map[string]any{"ask_id": ask.ID, "answer": "Approved"}, "plan propose --approver")
		if after := env.Board(); !reflect.DeepEqual(after, before) {
			t.Fatal("ineligible MCP action changed the board")
		}
		env.OK("pat", "plan", "propose", "I1", "--approver", "sam", "--slices", patch)
		named := clienv.StartMCPWith(t, env.Deps(), clienv.MCPClientOptions{
			Caps: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}},
			Elicit: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				for _, text := range []string{"Warning:", "I1.1 criteria revision 1", "pat", "clarified format", "owner criterion", "Proposed criteria:"} {
					if !strings.Contains(req.Params.Message, text) {
						t.Errorf("confirmation missing %q: %s", text, req.Params.Message)
					}
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
			},
		}, clienv.MCPArgs("sam", "--write")...)
		if named.OK("my_inbox", nil, &inbox); len(inbox.Asks) != 1 || inbox.Asks[0].Tool != "approve_plan" ||
			!reflect.DeepEqual(inbox.Asks[0].Other, []string{"send_back_plan"}) || inbox.Asks[0].Amend == nil {
			t.Fatal(inbox)
		}
		named.OK("approve_plan", map[string]any{"item_id": "I1", "revision": inbox.Asks[0].Amend.Revision}, nil)
	})
	for _, tool := range []string{"approve_plan", "send_back_plan"} {
		t.Run(tool, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			fail := func(result flow.Result, err error) flow.Result {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			ctx := t.Context()
			fail(engine.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", PredictedTier: new(1)}}))
			fail(engine.SetPlanGate(ctx, "operator", "", "default", flow.PlanGate{Approval: "never"}))
			baselineClaim := fail(engine.ClaimPlan(ctx, "planner", "", "laptop", "", "I1"))
			grant, err := engine.RunGrant(baselineClaim.RunToken)
			if err != nil {
				t.Fatal(err)
			}
			var plan struct {
				Slices    []flow.SliceSpec    `json:"slices"`
				Decisions []flow.PlanDecision `json:"decisions"`
			}
			if err := json.Unmarshal([]byte(clienv.DecisionPlan), &plan); err != nil {
				t.Fatal(err)
			}
			fail(engine.ProposeRunPlan(flow.WithRunGrant(ctx, grant), "planner", "", grant.RunID, "I1", plan.Slices, plan.Decisions))
			baseline := env.Board().Items[0]
			if baseline.AutoApproval == nil {
				t.Fatal(baseline)
			}
			env.OK("pat", "plan", "decide", "I1", "--revision", strconv.FormatInt(baseline.DecisionRevision, 10), "--decide", "2=JSON")
			amend := fail(engine.ClaimPlan(ctx, "planner", "", "laptop", "", "I1"))
			grant, err = engine.RunGrant(amend.RunToken)
			if err != nil {
				t.Fatal(err)
			}
			patch := []flow.SliceSpec{{Replaces: 1, Title: "Export JSON", Repo: "acme/app"}, {Title: "Validate JSON", Repo: "acme/app"}}
			fail(engine.ProposePlanForRun(flow.WithRunGrant(ctx, grant), "planner", "", grant.RunID, "I1", patch))
			first := env.Board().Items[0].Amend.Revision
			var supersededAt atomic.Int64
			peer := clienv.StartMCPWith(t, env.Deps(), clienv.MCPClientOptions{
				Caps: &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}},
				Elicit: func(_ context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					if !strings.Contains(request.Params.Message, "Replace position 1") || !strings.Contains(request.Params.Message, "Append position 2") {
						return nil, fmt.Errorf("wrong amend confirmation: %s", request.Params.Message)
					}
					if supersededAt.Load() != 0 {
						return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
					}
					if _, err := engine.SendBackPlanAtRevision(ctx, "pat", "", "I1", "Revise", &first); err != nil {
						return nil, err
					}
					claim, err := engine.ClaimPlan(ctx, "planner", "", "laptop", "", "I1")
					if err != nil {
						return nil, err
					}
					next, err := engine.RunGrant(claim.RunToken)
					if err != nil {
						return nil, err
					}
					if _, err := engine.ProposePlanForRun(flow.WithRunGrant(ctx, next), "planner", "", next.RunID, "I1", patch); err != nil {
						return nil, err
					}
					supersededAt.Store(engine.LastSeq())
					return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
				},
			}, clienv.MCPArgs("pat", "--write")...)
			var inbox struct {
				Asks []struct {
					ID       string          `json:"id"`
					Question string          `json:"question"`
					Tool     string          `json:"tool"`
					Tools    []string        `json:"other_tools"`
					Amend    *flow.PlanAmend `json:"amend"`
				} `json:"asks"`
			}
			peer.OK("my_inbox", map[string]any{}, &inbox)
			if len(inbox.Asks) != 2 {
				t.Fatal(inbox)
			}
			for _, ask := range inbox.Asks {
				if ask.ID == baseline.AutoApproval.NoticeID {
					if ask.Tool != "answer_ask" || len(ask.Tools) != 0 || strings.Contains(ask.Question, "send-back") {
						t.Fatal(ask)
					}
				} else if ask.Tool != "approve_plan" || !reflect.DeepEqual(ask.Tools, []string{"send_back_plan"}) || ask.Amend == nil || ask.Amend.Revision != first {
					t.Fatal(ask)
				}
			}
			args := map[string]any{"item_id": "I1", "revision": baseline.ProposalRevision}
			if tool == "send_back_plan" {
				args["reason"] = "Please revise"
			}
			seq := engine.LastSeq()
			peer.Fails(tool, args, "changed: revision")
			if engine.LastSeq() != seq {
				t.Fatal("baseline pin wrote events")
			}
			args["revision"] = first
			peer.Fails(tool, args, "cannot apply the confirmed action")
			seq = engine.LastSeq()
			if seq != supersededAt.Load() {
				t.Fatal("stale confirmation wrote events after the replacement")
			}
			peer.Fails(tool, args, "changed: revision")
			if board := env.Board(); engine.LastSeq() != seq || len(board.Slices) != 1 || board.Slices[0].Title == patch[0].Title || !board.Slices[0].AmendHold {
				t.Fatal("stale amend altered slices or emitted events", board.Slices)
			}
			current := env.Board().Items[0].Amend.Revision
			if current == first {
				t.Fatal("confirmation race did not replace revision")
			}
			args["revision"] = current
			var result struct {
				Status string `json:"status"`
			}
			peer.OK(tool, args, &result)
			if tool == "send_back_plan" && result.Status != "amend_declined" {
				t.Fatalf("send_back_plan status = %q, want amend_declined", result.Status)
			}
		})
	}
}
