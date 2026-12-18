package cli_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPRuleToolsRejectInvalidIDsBeforeRequests(t *testing.T) {
	peer := clienv.StartMCPWithoutTrackerRequests(t)
	for _, tool := range []string{"remove_rule", "share_rule", "unshare_rule", "copy_rule"} {
		for _, id := range []string{"", " \t", ".", ".."} {
			peer.Fails(tool, map[string]any{"workstream": "default", "rule_id": id}, "rule_id must be a valid ID")
		}
	}
}

func TestMCPPersonalRuleLifecycle(t *testing.T) {
	fixture := clienv.NewVerifiedMCP(t)
	engine := fixture.Engine
	pat := fixture.Peer("pat", clienv.MCPClientOptions{Version: "2025-11-25", Elicit: func(ctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		if !strings.Contains(request.Params.Message, "default") {
			t.Errorf("missing workstream: %s", request.Params.Message)
		}
		return clienv.AcceptMCP(ctx, request)
	}})
	bot := fixture.Peer("bot", clienv.MCPClientOptions{Elicit: clienv.AcceptMCP})
	operator := fixture.Peer("operator", clienv.MCPClientOptions{Elicit: clienv.AcceptMCP})
	listInput := map[string]any{"workstream": "default"}
	sharedInput := map[string]any{"workstream": "default", "shared": true}
	var created map[string]any
	pat.OK("add_rule", map[string]any{"workstream": "default", "trigger": "item_done", "approver_only": true}, &created)
	id, _ := created["rule_id"].(string)
	if id == "" || created["status"] != "added" || created["changed"] != true {
		t.Fatalf("add result: %+v", created)
	}
	var own []flow.Rule
	pat.OK("list_rules", listInput, &own)
	if len(own) != 1 || own[0].ID != id || own[0].Trigger != "item_done" || !own[0].ApproverOnly || own[0].Shared || fixture.Queries.Load() != "" {
		t.Fatalf("own rules: %+v, query %v", own, fixture.Queries.Load())
	}
	bot.OK("list_rules", listInput, &own)
	if len(own) != 0 {
		t.Fatalf("unrelated own rules: %+v", own)
	}
	args := map[string]any{"workstream": "default", "rule_id": id}
	before := engine.LastSeq()
	clienv.VerifiedToolFailure(t, bot, "copy_rule", args, "not_found", 404, `unknown shared rule "`+id+`"`)
	clienv.VerifiedToolFailure(t, operator, "share_rule", args, "forbidden", 403, "only the rule owner can share or unshare it")
	clienv.VerifiedToolFailure(t, bot, "remove_rule", args, "forbidden", 403, "only the rule owner can remove it")
	if engine.LastSeq() != before {
		t.Fatal("rule refusals wrote events")
	}
	checkAction := func(name, status string, changed bool) {
		t.Helper()
		before := engine.LastSeq()
		var result struct {
			ID      string       `json:"rule_id"`
			Status  string       `json:"status"`
			Changed bool         `json:"changed"`
			Events  []flow.Event `json:"events"`
		}
		pat.OK(name, args, &result)
		if result.ID != id || result.Status != status || result.Changed != changed || len(result.Events) != len(engine.EventsAfter(before, 0)) || (len(result.Events) == 1) != changed {
			t.Fatalf("%s: %+v", name, result)
		}
	}
	checkAction("share_rule", "shared", true)
	checkAction("share_rule", "no_change", false)
	var shared []map[string]any
	bot.OK("list_rules", sharedInput, &shared)
	if len(shared) != 1 || len(shared[0]) != 5 || shared[0]["id"] != id || shared[0]["owner"] != "pat" ||
		shared[0]["trigger"] != "item_done" || shared[0]["approver_only"] != true || shared[0]["copy_count"] != float64(0) || fixture.Queries.Load() != "shared=1" {
		t.Fatalf("shared projection: %+v, query %v", shared, fixture.Queries.Load())
	}
	var copied map[string]any
	bot.OK("copy_rule", args, &copied)
	copyID, _ := copied["rule_id"].(string)
	bot.OK("list_rules", listInput, &own)
	if copyID == "" || copyID == id || copied["status"] != "added" || len(own) != 1 || own[0].ID != copyID ||
		own[0].Owner != "bot" || own[0].Trigger != "item_done" || !own[0].ApproverOnly || own[0].Shared || own[0].CopiedFrom == nil || own[0].CopiedFrom.RuleID != id {
		t.Fatalf("copy result: %+v, own rules: %+v", copied, own)
	}
	checkAction("unshare_rule", "unshared", true)
	checkAction("unshare_rule", "no_change", false)
	checkAction("remove_rule", "removed", true)
	checkAction("remove_rule", "no_change", false)
	pat.OK("list_rules", listInput, &own)
	if len(own) != 0 {
		t.Fatalf("removed rule is still live: %+v", own)
	}
}

func TestMCPRuleConfirmationFreshReads(t *testing.T) {
	for _, test := range []struct{ name, version, actor, tool string }{
		{"removed target", "2025-11-25", "pat", "share_rule"},
		{"already shared", "", "pat", "share_rule"},
		{"unshared copy source", "", "bot", "copy_rule"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := clienv.NewVerifiedMCP(t)
			engine, ctx := fixture.Engine, fixture.Actor("pat")
			check := func(result flow.Result, err error) { clienv.MustWrite(t, result, err) }
			check(engine.AddRule(ctx, "pat", "", "default", flow.RuleSpec{Trigger: "item_done"}))
			if test.tool == "copy_rule" {
				check(engine.ShareRule(ctx, "pat", "", "default", "N1"))
			}
			before := engine.LastSeq()
			peer := fixture.Peer(test.actor, clienv.MCPClientOptions{Version: test.version, Elicit: func(formctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				if !strings.Contains(request.Params.Message, "Trigger: item_done") {
					t.Errorf("missing rule settings: %s", request.Params.Message)
				}
				var err error
				switch test.name {
				case "removed target":
					_, err = engine.RemoveRule(ctx, "pat", "", "default", "N1")
				case "already shared":
					_, err = engine.ShareRule(ctx, "pat", "", "default", "N1")
				case "unshared copy source":
					_, err = engine.UnshareRule(ctx, "pat", "", "default", "N1")
				}
				if err != nil {
					return nil, err
				}
				return clienv.AcceptMCP(formctx, request)
			}})
			clienv.VerifiedToolFailure(t, peer, test.tool, map[string]any{"workstream": "default", "rule_id": "N1"}, "conflict", 409, "the confirmed details changed; review them in a new tool call")
			if engine.LastSeq() != before+1 || fixture.Posts.Load() != 0 {
				t.Fatal("stale rule reached the tracker action")
			}
		})
	}
}

func TestMCPProposalAndRuleFormDeclineAndCancel(t *testing.T) {
	for _, action := range []string{"decline", "cancel"} {
		t.Run(action, func(t *testing.T) {
			fixture := clienv.NewVerifiedMCP(t)
			fixture.SeedProposals()
			version, outcome := "", "declined"
			if action == "cancel" {
				version, outcome = "2025-11-25", "cancelled"
			}
			peer := fixture.Peer("pat", clienv.MCPClientOptions{Version: version, Elicit: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				return &mcp.ElicitResult{Action: action}, nil
			}})
			before := fixture.Engine.LastSeq()
			for tool, args := range map[string]map[string]any{
				"propose_action": {"kind": "answer", "flag_id": "F1", "answer": "Use JSON"},
				"add_rule":       {"workstream": "default", "trigger": "item_done"},
			} {
				var result map[string]any
				peer.OK(tool, args, &result)
				if result["outcome"] != outcome || result["changed"] != false {
					t.Fatalf("%s: %+v", tool, result)
				}
			}
			if fixture.Engine.LastSeq() != before || fixture.Posts.Load() != 0 {
				t.Fatal("dismissed form wrote events")
			}
		})
	}
}
