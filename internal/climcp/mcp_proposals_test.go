package climcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPProposalToolsRejectInvalidIDsBeforeRequests(t *testing.T) {
	peer := clienv.StartMCPWithoutTrackerRequests(t)
	for _, tool := range []string{"get_proposal", "confirm_proposal", "decline_proposal", "withdraw_proposal"} {
		for _, id := range []string{"", " \t", ".", ".."} {
			peer.Fails(tool, map[string]any{"proposal_id": id}, "proposal_id must be a valid ID")
		}
	}
}

func TestMCPProposalAndRuleToolsRefuseTrustedLocal(t *testing.T) {
	for _, actor := range []string{"", "pat"} {
		t.Run(actor, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			deps := env.Deps()
			transport := deps.HTTP.Transport
			deps.HTTP = &http.Client{Transport: clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || (!strings.HasPrefix(req.URL.Path, "/v1/proposals") && req.URL.Path != "/v1/workstreams/default/rules") {
					t.Errorf("unexpected tracker call: %s %s", req.Method, req.URL.Path)
				}
				return transport.RoundTrip(req)
			})}
			args := clienv.MCPArgs(actor, "--write")
			if actor == "" {
				args = []string{"--server", "http://metronome.test", "mcp", "--write"}
			}
			options := clienv.MCPClientOptions{}
			if actor != "" {
				options.Elicit = func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					t.Error("trusted-local request opened a form")
					return &mcp.ElicitResult{Action: "cancel"}, nil
				}
			}
			peer := clienv.StartMCPWith(t, deps, options, args...)
			before := engine.LastSeq()
			id := map[string]any{"proposal_id": "P1"}
			rule := map[string]any{"workstream": "default", "rule_id": "N1"}
			for tool, input := range map[string]map[string]any{
				"list_proposals": {}, "get_proposal": id, "confirm_proposal": id, "decline_proposal": id, "withdraw_proposal": id,
				"propose_action": {"kind": "answer", "flag_id": "F1", "answer": "JSON"},
				"list_rules":     {"workstream": "default"}, "add_rule": {"workstream": "default", "trigger": "item_done"},
				"remove_rule": rule, "share_rule": rule, "unshare_rule": rule, "copy_rule": rule,
			} {
				kind := "proposals"
				if strings.Contains(tool, "rule") {
					kind = "rules"
				}
				clienv.VerifiedToolFailure(t, peer, tool, input, "forbidden", 403, kind+" need a verified sign-in")
			}
			if engine.LastSeq() != before {
				t.Fatal("trusted-local tool appended events")
			}
		})
	}
}

func TestMCPProposalReadsAndCloseAuthorization(t *testing.T) {
	fixture := clienv.NewVerifiedMCP(t)
	fixture.SeedProposals()
	partyID := fixture.DraftAnswer("bot", "Party answer", "Party note")
	operatorID := fixture.DraftAnswer("operator", "Operator answer", "Operator note")
	bot := fixture.Peer("bot", clienv.MCPClientOptions{Elicit: clienv.AcceptMCP})
	operator := fixture.Peer("operator", clienv.MCPClientOptions{Elicit: clienv.AcceptMCP})
	outsider := fixture.Peer("outsider", clienv.MCPClientOptions{Elicit: clienv.AcceptMCP})
	pat := fixture.Peer("pat", clienv.MCPClientOptions{Version: "2025-11-25", Elicit: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		if !strings.Contains(req.Params.Message, partyID) || strings.Contains(req.Params.Message, "Party answer") {
			t.Errorf("close preview: %s", req.Params.Message)
		}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true, "reason": "Edited close reason"}}, nil
	}})
	id := map[string]any{"proposal_id": partyID}
	before, posts := fixture.Engine.LastSeq(), fixture.Posts.Load()
	clienv.VerifiedToolFailure(t, outsider, "get_proposal", id, "not_found", 404, "unknown proposal "+partyID)
	if fixture.Posts.Load() != posts {
		t.Fatal("lookup sent a write")
	}
	clienv.VerifiedToolFailure(t, outsider, "decline_proposal", id, "forbidden", 403, "proposal decline requires its addressee or an instance operator")
	clienv.VerifiedToolFailure(t, outsider, "withdraw_proposal", id, "forbidden", 403, "proposal withdraw requires its proposer or an instance operator")
	if fixture.Engine.LastSeq() != before || fixture.Posts.Load() != posts+2 {
		t.Fatal("pending close authorization did not go through the tracker without changes")
	}
	clienv.VerifiedToolFailure(t, bot, "list_proposals", map[string]any{"all": true}, "forbidden", 403, "only operators can list every proposal")
	var list []flow.Proposal
	bot.OK("list_proposals", nil, &list)
	if len(list) != 1 || list[0].ID != partyID || list[0].Note != "Party note" || list[0].Redacted {
		t.Fatalf("party list: %+v", list)
	}
	outsider.OK("list_proposals", nil, &list)
	if len(list) != 0 {
		t.Fatalf("unrelated list: %+v", list)
	}
	var closed map[string]any
	pat.OK("decline_proposal", map[string]any{"proposal_id": partyID, "reason": "Original reason"}, &closed)
	if closed["proposal_id"] != partyID || closed["status"] != "declined" {
		t.Fatalf("decline: %+v", closed)
	}
	var record flow.Proposal
	bot.OK("get_proposal", id, &record)
	if record.Reason != "Edited close reason" || record.Status != "declined" {
		t.Fatalf("closed record: %+v", record)
	}
	var all []flow.Proposal
	text := operator.OK("list_proposals", map[string]any{"all": true}, &all)
	if len(all) != 2 || !strings.Contains(text, "Operator answer") || strings.Contains(text, "Party answer") || strings.Contains(text, "Edited close reason") {
		t.Fatalf("operator list: %s", text)
	}
	for _, proposal := range all {
		if proposal.ID == partyID && (!proposal.Redacted || len(proposal.Args) != 0 || proposal.Note != "" || proposal.Reason != "") {
			t.Fatalf("non-party list record: %+v", proposal)
		}
	}
	var redacted flow.Proposal
	operator.OK("get_proposal", id, &redacted)
	if !redacted.Redacted || len(redacted.Args) != 0 || redacted.Note != "" || redacted.Reason != "" {
		t.Fatalf("non-party detail record: %+v", redacted)
	}
	before, posts = fixture.Engine.LastSeq(), fixture.Posts.Load()
	clienv.VerifiedToolFailure(t, outsider, "get_proposal", id, "not_found", 404, "unknown proposal "+partyID)
	if fixture.Posts.Load() != posts {
		t.Fatal("lookup sent a write")
	}
	clienv.VerifiedToolFailure(t, outsider, "decline_proposal", id, "forbidden", 403, "proposal decline requires its addressee or an instance operator")
	clienv.VerifiedToolFailure(t, outsider, "withdraw_proposal", id, "forbidden", 403, "proposal withdraw requires its proposer or an instance operator")
	clienv.VerifiedToolFailure(t, bot, "decline_proposal", id, "forbidden", 403, "proposal decline requires its addressee or an instance operator")
	clienv.VerifiedToolFailure(t, bot, "withdraw_proposal", id, "conflict", 409, "proposal "+partyID+" is declined")
	clienv.VerifiedToolFailure(t, pat, "withdraw_proposal", id, "forbidden", 403, "proposal withdraw requires its proposer or an instance operator")
	clienv.VerifiedToolFailure(t, operator, "decline_proposal", id, "conflict", 409, "proposal "+partyID+" is declined")
	if fixture.Engine.LastSeq() != before || fixture.Posts.Load() != posts+6 {
		t.Fatal("close authorization did not go through the tracker without changes")
	}
	operator.OK("withdraw_proposal", map[string]any{"proposal_id": operatorID}, nil)
	thirdID := fixture.DraftAnswer("bot", "Third answer", "Third note")
	operator.OK("get_proposal", map[string]any{"proposal_id": thirdID}, &redacted)
	if !redacted.Redacted {
		t.Fatalf("operator saw non-party details: %+v", redacted)
	}
	operator.OK("withdraw_proposal", map[string]any{"proposal_id": thirdID, "reason": "Operator close"}, nil)
	fixture.Engine.View(func(state *flow.State) {
		if proposal := state.Proposal(thirdID); proposal.Status != "withdrawn" || proposal.Reason != "Operator close" {
			t.Errorf("operator did not close the redacted proposal: %+v", proposal)
		}
	})
}

func TestMCPProposeActionAndConfirmResolvedTargets(t *testing.T) {
	for _, test := range []struct {
		name, version, kind, flag string
		tier                      *int
		wantArgs                  string
		sliceTarget               bool
	}{
		{name: "answer", version: "2025-11-25", kind: "answer", flag: "F1", wantArgs: `{"answer":"Use JSON"}`},
		{name: "slice answer", kind: "answer", wantArgs: `{"answer":"Use JSON"}`, sliceTarget: true},
		{name: "predicted tier", kind: "plan_approve", flag: "F2", wantArgs: `{"tier":2}`},
		{name: "explicit zero", kind: "plan_approve", flag: "F2", tier: clienv.Intp(0), wantArgs: `{"tier":0}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := clienv.NewVerifiedMCP(t)
			fixture.SeedProposals()
			engine := fixture.Engine
			itemID, flagID := "I1", test.flag
			if test.sliceTarget {
				check := func(result flow.Result, err error) { clienv.MustWrite(t, result, err) }
				itemID = "I2"
				check(engine.StartPlan(t.Context(), "planner", "", "", itemID))
				check(engine.ProposePlan(t.Context(), "planner", "", itemID, []flow.SliceSpec{
					{Title: "Prepare data", Repo: "acme/app", Criteria: []string{"Validate inputs"}},
				}, "pat"))
				check(engine.ApprovePlan(t.Context(), "pat", "", itemID, nil))
				check(engine.RaiseFlag(t.Context(), "planner", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I2.1"}, flow.AskAnswer, "Which format?", "pat"))
				engine.View(func(state *flow.State) {
					for _, flag := range state.Flags {
						if flag.Subject == (flow.Subject{Kind: flow.SubjectSlice, ID: "I2.1"}) && flag.Question == "Which format?" {
							flagID = flag.ID
						}
					}
				})
				if flagID == "" {
					t.Fatal("missing slice ask")
				}
			}
			var revision int64
			if test.kind == "plan_approve" {
				extra, err := engine.RaiseFlag(t.Context(), "planner", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskApprove, "Unrelated approval", "unrelated")
				clienv.MustWrite(t, extra, err)
			}
			var initialStatus flow.ItemStatus
			engine.View(func(state *flow.State) {
				revision = state.Items[itemID].ProposalRevision
				initialStatus = state.Items[itemID].Status
			})
			preview := func(want ...string) clienv.MCPClientOptions {
				return clienv.MCPClientOptions{Version: test.version, Elicit: func(ctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					for _, text := range want {
						if !strings.Contains(request.Params.Message, text) {
							t.Errorf("preview missing %q: %s", text, request.Params.Message)
						}
					}
					return clienv.AcceptMCP(ctx, request)
				}}
			}
			args := map[string]any{"kind": test.kind, "note": "Draft note"}
			creationText := []string{test.kind, "Ask: " + flagID, "Item: " + itemID, "Addressee: pat", "Draft note"}
			confirmText := []string{test.kind, "proposer: bot", "Draft note"}
			var planSeq int64
			wantTier := 2
			if test.kind == "answer" {
				args["flag_id"], args["answer"] = flagID, "Use JSON"
				creationText = append(creationText, "Which format?", "Use JSON")
				if test.sliceTarget {
					creationText = append(creationText, "(slice I2.1)")
				}
				confirmText = append(confirmText, "question: Which format?", "answer: Use JSON")
			} else {
				args["item_id"], planSeq = "I1", revision
				if test.tier != nil {
					args["tier"], wantTier = *test.tier, *test.tier
				}
				creationText = append(creationText, "Export records", fmt.Sprintf("Revision: %d", revision), fmt.Sprintf("Tier: %d", wantTier))
				confirmText = append(confirmText, "Export records (I1)", fmt.Sprintf("revision: %d", revision), fmt.Sprintf("tier: %d", wantTier),
					"Export JSON", "acme/app", "Save records", "Preserve keys", "team, pat", "Document export", "acme/docs", "Show examples", "Public docs", "after: [1]", "after items: ACME-2",
					"decision 1: Which keys are public?", "assumed answer: Keep existing keys")
			}
			bot := fixture.Peer("bot", preview(creationText...))
			before := engine.LastSeq()
			var created map[string]any
			bot.OK("propose_action", args, &created)
			id, _ := created["proposal_id"].(string)
			wantRequestArgs := test.wantArgs
			if test.kind == "plan_approve" && test.tier == nil {
				wantRequestArgs = `{}`
			}
			request := fixture.Draft.Load()
			if request == nil || request.Kind != test.kind || request.Note != "Draft note" || string(request.Args) != wantRequestArgs ||
				(test.kind == "answer" && (request.FlagID != flagID || request.ItemID != "")) ||
				(test.kind == "plan_approve" && (request.ItemID != "I1" || request.FlagID != "")) {
				t.Fatalf("outgoing draft: %+v", request)
			}
			events := engine.EventsAfter(before, 0)
			var resolved struct {
				flow.Proposal
				ProposalID string `json:"proposal_id"`
			}
			if len(events) != 1 || events[0].Type != flow.EvActionProposed || json.Unmarshal(events[0].Data, &resolved) != nil ||
				id == "" || resolved.ProposalID != id || resolved.Kind != test.kind || resolved.ItemID != itemID || resolved.FlagID != flagID ||
				resolved.Addressee != "pat" || resolved.PlanSeq != planSeq || string(resolved.Args) != test.wantArgs || resolved.Note != "Draft note" {
				t.Fatalf("resolved draft: %+v, result: %+v, events: %+v", resolved, created, events)
			}
			engine.View(func(state *flow.State) {
				if state.Flags[flagID].Closed || state.Items[itemID].Status != initialStatus || state.Items[itemID].ProposalRevision != revision {
					t.Error("draft changed its target")
				}
			})
			pat := fixture.Peer("pat", preview(confirmText...))
			var confirmed map[string]any
			pat.OK("confirm_proposal", map[string]any{"proposal_id": id}, &confirmed)
			if confirmed["proposal_id"] != id || confirmed["status"] != "confirmed" || fixture.Posts.Load() != 2 {
				t.Fatalf("confirmation: %+v, POSTs %d", confirmed, fixture.Posts.Load())
			}
			engine.View(func(state *flow.State) {
				if !state.Flags[flagID].Closed || state.Proposal(id).Status != "confirmed" {
					t.Error("confirmation did not apply")
				}
				if test.kind == "answer" && state.Flags[flagID].Answer != "Use JSON" {
					t.Errorf("flag answer: %+v", state.Flags[flagID])
				}
				if test.kind == "plan_approve" {
					item := state.Items[itemID]
					if item.Status != flow.ItemExecuting || item.ConfirmedTier != wantTier || item.ApprovedRevision != revision {
						t.Errorf("approved item: %+v", item)
					}
					if len(item.Decisions) != 1 || item.Decisions[0].Question != "Which keys are public?" ||
						item.Decisions[0].Answer != "Keep existing keys" || item.Decisions[0].AnsweredBy != "pat" {
						t.Errorf("recorded decisions: %+v", item.Decisions)
					}
				}
			})
		})
	}
}

func TestMCPConfirmProposalRefusesUnavailablePreview(t *testing.T) {
	for _, test := range []struct {
		name, actor, message string
		plan                 bool
		board                func(*api.Board)
	}{
		{name: "redacted", actor: "operator", message: "proposal P1 is redacted; only the addressee can confirm it"},
		{name: "withdrawn", actor: "pat", message: "proposal P1 is not pending (withdrawn)"},
		{name: "missing item", actor: "pat", plan: true, message: "is not on the board", board: func(board *api.Board) { board.Items = nil }},
		{name: "missing plan", actor: "pat", plan: true, message: "does not show pinned plan revision", board: func(board *api.Board) {
			for index := range board.Items {
				board.Items[index].Proposal = nil
			}
		}},
		{name: "different revision", actor: "pat", plan: true, message: "does not show pinned plan revision", board: func(board *api.Board) {
			for index := range board.Items {
				board.Items[index].ProposalRevision++
			}
		}},
		{name: "missing ask", actor: "pat", message: "the pinned ask F1 is not open on the board", board: func(board *api.Board) { board.Flags = nil }},
		{name: "closed ask", actor: "pat", message: "the pinned ask F1 is not open on the board", board: func(board *api.Board) {
			for index := range board.Flags {
				board.Flags[index].Closed = true
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := clienv.NewVerifiedMCP(t)
			fixture.SeedProposals()
			check := func(result flow.Result, err error) { clienv.MustWrite(t, result, err) }
			if test.plan {
				check(fixture.Engine.ProposeAction(fixture.Actor("bot"), "bot", "", flow.ProposalRequest{Kind: "plan_approve", ItemID: "I1", Args: json.RawMessage(`{}`)}))
			} else {
				fixture.DraftAnswer("bot", "Answer", "Note")
			}
			if test.name == "withdrawn" {
				check(fixture.Engine.WithdrawAction(fixture.Actor("bot"), "bot", "", "P1", "Withdrawn"))
			}
			var boardReads atomic.Int64
			override := func(board *api.Board) {
				boardReads.Add(1)
				if test.board != nil {
					test.board(board)
				}
			}
			fixture.Board.Store(&override)
			peer := fixture.Peer(test.actor, clienv.MCPClientOptions{Elicit: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				t.Error("unavailable proposal opened a form")
				return &mcp.ElicitResult{Action: "cancel"}, nil
			}})
			before := fixture.Engine.LastSeq()
			result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "confirm_proposal", Arguments: map[string]any{"proposal_id": "P1"}})
			clienv.AssertToolError(t, result, err, "conflict", 409)
			if !strings.Contains(result.Content[0].(*mcp.TextContent).Text, test.message) || fixture.Posts.Load() != 0 || fixture.Engine.LastSeq() != before ||
				(test.board == nil && boardReads.Load() != 0) || (test.board != nil && boardReads.Load() != 1) {
				t.Fatalf("unexpected refusal: %+v; board reads %d, POSTs %d", result, boardReads.Load(), fixture.Posts.Load())
			}
		})
	}
}

func TestMCPProposalConfirmationFreshReads(t *testing.T) {
	for _, test := range []struct {
		name, version, actor, tool string
		args                       map[string]any
	}{
		{"new ask owner", "2025-11-25", "bot", "propose_action", map[string]any{"kind": "answer", "flag_id": "F1", "answer": "JSON"}},
		{"new plan revision", "", "bot", "propose_action", map[string]any{"kind": "plan_approve", "item_id": "I1"}},
		{"stale draft", "", "pat", "confirm_proposal", map[string]any{"proposal_id": "P1"}},
		{"stale plan draft", "", "pat", "confirm_proposal", map[string]any{"proposal_id": "P1"}},
		{"withdrawn draft", "2025-11-25", "pat", "confirm_proposal", map[string]any{"proposal_id": "P1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := clienv.NewVerifiedMCP(t)
			fixture.SeedProposals()
			engine := fixture.Engine
			if test.name == "stale plan draft" {
				result, err := engine.ProposeAction(fixture.Actor("bot"), "bot", "", flow.ProposalRequest{
					Kind: flow.ProposalPlanApprove, ItemID: "I1", Args: json.RawMessage(`{}`),
				})
				clienv.MustWrite(t, result, err)
			} else if test.tool == "confirm_proposal" {
				fixture.DraftAnswer("bot", "JSON", "Draft")
			}
			var checkpoint atomic.Int64
			peer := fixture.Peer(test.actor, clienv.MCPClientOptions{Version: test.version, Elicit: func(ctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				var err error
				switch test.name {
				case "new ask owner", "stale draft":
					_, err = engine.SetOwner(t.Context(), "pat", "", "I1", "new-owner")
				case "new plan revision", "stale plan draft":
					_, err = engine.ProposePlan(t.Context(), "planner", "", "I1", clienv.WriteSpec, "pat")
				case "withdrawn draft":
					_, err = engine.WithdrawAction(fixture.Actor("bot"), "bot", "", "P1", "Changed my mind")
				}
				if err != nil {
					return nil, err
				}
				checkpoint.Store(engine.LastSeq())
				return clienv.AcceptMCP(ctx, request)
			}})
			result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: test.tool, Arguments: test.args})
			clienv.AssertToolError(t, result, err, "conflict", 409)
			if checkpoint.Load() != engine.LastSeq() || fixture.Posts.Load() != 0 {
				t.Fatal("stale confirmation reached the tracker action")
			}
		})
	}
}

func TestMCPProposeActionSurfacesExcludedAskConflicts(t *testing.T) {
	for _, kind := range []string{"merge", "review", "release sign-off"} {
		t.Run(kind, func(t *testing.T) {
			fixture := clienv.NewVerifiedMCP(t)
			engine, ctx := fixture.Engine, t.Context()
			local := &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: api.Handler(engine)}}, Dir: t.TempDir()}
			var id, message string
			switch kind {
			case "merge":
				id = clienv.SeedMergeAsk(t, local).ID
			case "review":
				clienv.ApprovedItem(local, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat"},
					[]flow.SliceSpec{{Title: "Export", Repo: "acme/app", Approvers: []string{"rev"}}})
				local.OK("runner", "next", "--runner", "runner")
				local.OK("runner", "submit", "R1", "--branch", "export")
				req := flow.HumanReviewRaise{SliceID: "I1.1", Repo: "acme/app", Number: 7, HeadSHA: "head", Reviewers: []string{"ai"}}
				check := func(result flow.Result, err error) { clienv.MustWrite(t, result, err) }
				check(engine.SetReviewSettings(ctx, "operator", "", "default", flow.PartialReviewSettings{RequiredAIReviewers: &req.Reviewers}))
				check(engine.PROpened(ctx, "github", "", req.SliceID, req.Repo, req.Number, req.HeadSHA))
				check(engine.ChecksCompleted(ctx, "github", "", req.SliceID, req.HeadSHA, true))
				check(engine.ReadyForReview(ctx, "github", "", req.SliceID))
				key := flow.HumanReviewRaiseID(req.SliceID, req.Repo, req.Number, req.HeadSHA, req.Reviewers, req.AfterAskID)
				check(engine.HumanReviewNeeded(ctx, "github", key, req))
				id = local.Board().Flags[0].ID
			case "release sign-off":
				clienv.SeedRelease(local)
				local.OK("releaser", "next", "--stage", "release", "--runner", "laptop", "--item", "I1")
				local.OK("releaser", "release", "report", "--run", "R2", "--outcome", "released", "--summary", "Verified", "--evidence", "https://example.com/releases/42")
				id = local.Board().Items[0].ReleaseSignoff
			}
			message = "flag " + id + " cannot take an answer proposal"
			if kind == "release sign-off" {
				message = "flag " + id + " asks for release sign-off"
			}
			before := engine.LastSeq()
			peer := fixture.Peer("bot", clienv.MCPClientOptions{Elicit: clienv.AcceptMCP})
			clienv.VerifiedToolFailure(t, peer, "propose_action", map[string]any{"kind": "answer", "flag_id": id, "answer": "JSON"}, "conflict", 409, message)
			if engine.LastSeq() != before || fixture.Posts.Load() != 1 {
				t.Fatal("excluded ask did not reach the tracker or wrote events")
			}
		})
	}
}
