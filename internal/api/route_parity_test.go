package api_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
)

const (
	groupPoller = "poller"
	groupLoop   = "loop"
	groupPage   = "page"
	groupGap    = "gap-316"
)

type routeParity struct {
	pattern, cli, mcp, group, reason string
}

func mapped(pattern, cli, mcp string) routeParity {
	return routeParity{pattern: pattern, cli: cli, mcp: mcp}
}

func poller(pattern string) routeParity {
	return routeParity{pattern: pattern, group: groupPoller,
		reason: "GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission"}
}

func inLoop(pattern, why string) routeParity {
	return routeParity{pattern: pattern, group: groupLoop, reason: "requires an in-process loop (" + why + ")"}
}

func notAnOperation(pattern, why string) routeParity {
	return routeParity{pattern: pattern, group: groupPage, reason: "not a person-facing operation: " + why}
}

func gap(pattern, cli, mcp string) routeParity {
	reason := "#316 slice: needs a CLI command and an MCP tool"
	switch {
	case cli != "" && mcp == "":
		reason = "#316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason"
	case cli == "" && mcp != "":
		reason = "#316 slice: has an MCP tool, needs a CLI command"
	}
	return routeParity{pattern: pattern, cli: cli, mcp: mcp, group: groupGap, reason: reason}
}

const (
	whySSE        = "board and browser feed"
	whyAsset      = "static board asset"
	whyLocal      = "local-only route guarded by localRequest"
	whyNotify     = "team-notify loop guarded by localRequest"
	whyPublish    = "source publisher guarded by localRequest"
	whyRunPropose = "run-propose-scoped (the run-propose permission in internal/flow/permissions.go allows a scoped run token or the run's claimant) " +
		"and operates on a planning run, so it is runner-facing like propose_plan"
)

func routeParityTable() []routeParity {
	ws := "/v1/workstreams/{name}"
	return []routeParity{
		notAnOperation("GET /brand/logo", whyAsset),
		notAnOperation("GET /brand/logo-dark", whyAsset),
		notAnOperation("GET /brand/favicon", whyAsset),
		notAnOperation("GET /brand/theme.css", whyAsset),
		notAnOperation("GET /{$}", "board page"),
		notAnOperation("GET /items/{id}", "board item page"),
		notAnOperation("GET /ui-v2", "board redirect"),
		notAnOperation("GET /ui-v2/{$}", "board redirect"),
		notAnOperation("GET /ui-v2/items/{id}", "board redirect"),
		notAnOperation("GET /assets/index.css", whyAsset),
		notAnOperation("GET /assets/index.js", whyAsset),
		notAnOperation("GET /favicon.svg", whyAsset),
		notAnOperation("GET /v1/whoami", "identity probe used internally by login, adopt and the MCP inbox"),
		mapped("GET /v1/board", "board", "list_work"),
		gap("GET /v1/board/finished", "finished", ""),
		gap("GET /v1/board/cycle-times", "cycle-times", ""),
		notAnOperation("GET /v1/board/refine-runners", whySSE),
		notAnOperation("GET /v1/events", whySSE+": the event log feed behind the board poll, also read by the events command"),
		notAnOperation("GET /v1/workstreams/{name}/people/suggestions", "people picker data for the board"),
		gap("GET "+ws+"/ready", "workstream ready", ""),
		mapped("POST /v1/slices/{id}/drop", "slice drop", "drop_slice"),
		gap("POST /v1/slices/{id}/retry", "slice retry", ""),
		mapped("POST /v1/release/claims", "next --stage release", "next_work"),
		gap("POST /v1/runs/{id}/release-report", "release report", ""),
		gap("POST /v1/deploy/claims", "deploy", ""),
		gap("POST /v1/runs/{id}/deploy-report", "deploy", ""),
		mapped("POST /v1/items/{id}/deploy-done", "deploy record", "record_deploy"),
		mapped("POST /v1/items/{id}/feature-flag-rolled-out", "feature-flag rolled-out", "report_feature_flag_rolled_out"),
		gap("GET /v1/items/{id}/release-history", "next --stage release", ""),
		gap("POST /v1/refine/starts", "refine start", ""),
		mapped("POST /v1/refine/claims", "next --stage refine", "next_work"),
		mapped("POST /v1/runs/{id}/refine", "refine decide", "decide_refine"),
		gap("POST /v1/items/{id}/refine-accept", "refine accept", ""),
		gap("POST /v1/items/{id}/refine-send-back", "refine send-back", ""),
		gap("POST /v1/items/{id}/refine-drop", "refine drop", ""),
		gap("POST "+ws+"/refine-confirm-above", "workstream set", ""),
		mapped("POST /v1/runners/check-ins", "next", "next_work"),
		mapped("GET "+ws+"/runners", "runners", "list_runners"),
		mapped("GET /v1/releases", "release planned list", "list_planned_releases"),
		mapped("GET /v1/releases/{id}", "release planned show", "get_planned_release"),
		mapped("POST /v1/releases", "release planned create", "create_planned_release"),
		mapped("POST /v1/releases/{id}/join", "release planned join", "join_planned_release"),
		mapped("POST /v1/items/{id}/planned-release", "release propose", "propose_release"),
		notAnOperation("POST /v1/runs/{id}/planned-release", whyRunPropose),
		mapped("POST /v1/releases/{id}/steps", "release planned step", "report_rollout_step"),
		mapped("POST /v1/releases/{id}/advance", "release planned advance", "advance_rollout"),
		mapped("POST /v1/releases/{id}/resume", "release planned resume", "resume_rollout"),
		mapped("POST /v1/releases/{id}/signoff", "release planned signoff", "sign_off_planned_release"),
		mapped("POST /v1/plan/claims", "next --stage plan", "next_work"),
		mapped("POST /v1/runs/{id}/propose", "plan propose", "propose_plan"),
		gap("POST "+ws+"/repos", "workstream set", ""),
		gap("POST "+ws+"/groups", "workstream set", ""),
		gap("POST "+ws+"/stages", "workstream set", ""),
		mapped("GET /v1/runs/{id}/plan-history", "next --stage plan", "get_brief"),
		mapped("GET /v1/workstreams", "workstream list", "list_work"),
		gap("POST /v1/repos/rename", "repo rename", ""),
		gap("POST "+ws+"/archive", "workstream archive", ""),
		gap("POST "+ws+"/unarchive", "workstream archive", ""),
		gap("POST "+ws+"/sources/{loop}/adopt", "source adopt", ""),
		gap("GET "+ws+"/owners", "workstream owners", ""),
		gap("POST "+ws+"/owners/add", "workstream owners", ""),
		gap("POST "+ws+"/owners/remove", "workstream owners", ""),
		gap("GET "+ws+"/members", "workstream members", ""),
		gap("POST "+ws+"/members/remove", "workstream members", ""),
		gap("POST "+ws+"/members/add", "workstream members", ""),
		mapped("GET "+ws+"/collaborators", "workstream collaborators", "list_collaborators"),
		mapped("POST "+ws+"/collaborators/add", "workstream collaborators", "add_collaborator"),
		mapped("POST "+ws+"/collaborators/remove", "workstream collaborators", "remove_collaborator"),
		gap("GET "+ws+"/access", "workstream access", ""),
		gap("POST "+ws+"/access/request", "workstream access", ""),
		gap("POST "+ws+"/access/{id}/approve", "workstream access", ""),
		gap("POST "+ws+"/access/{id}/decline", "workstream access", ""),
		gap("POST "+ws+"/access/{id}/withdraw", "workstream access", ""),
		gap("GET "+ws+"/sources", "source", ""),
		gap("POST "+ws+"/sources", "source", ""),
		gap("POST "+ws+"/sources/{loop}", "source", ""),
		gap("POST "+ws+"/sources/{loop}/remove", "source", ""),
		mapped("GET "+ws+"/dispatchers", "dispatcher", "list_dispatchers"),
		mapped("POST "+ws+"/dispatchers", "dispatcher", "add_dispatcher"),
		mapped("POST "+ws+"/dispatchers/{loop}", "dispatcher", "set_dispatcher"),
		mapped("POST "+ws+"/dispatchers/{loop}/remove", "dispatcher", "remove_dispatcher"),
		mapped("POST "+ws+"/dispatchers/{loop}/pause", "dispatcher", "pause_dispatcher"),
		mapped("POST "+ws+"/dispatchers/{loop}/resume", "dispatcher", "resume_dispatcher"),
		mapped("GET "+ws+"/publishers", "publisher", "list_publishers"),
		mapped("POST "+ws+"/publishers", "publisher", "add_publisher"),
		mapped("POST "+ws+"/publishers/{loop}", "publisher", "set_publisher"),
		mapped("POST "+ws+"/publishers/{loop}/remove", "publisher", "remove_publisher"),
		mapped("POST "+ws+"/publishers/{loop}/pause", "publisher", "pause_publisher"),
		mapped("POST "+ws+"/publishers/{loop}/resume", "publisher", "resume_publisher"),
		mapped("POST "+ws+"/dispatchers/{loop}/skill-preview", "dispatcher", "set_dispatcher"),
		mapped("GET "+ws+"/dispatchers/{loop}/status", "dispatcher", "dispatcher_status"),
		mapped("POST "+ws+"/rules", "rule", "add_rule"),
		mapped("POST "+ws+"/rules/{id}/remove", "rule", "remove_rule"),
		mapped("POST "+ws+"/rules/{id}/share", "rule", "share_rule"),
		mapped("POST "+ws+"/rules/{id}/unshare", "rule", "unshare_rule"),
		mapped("POST "+ws+"/rules/{id}/copy", "rule", "copy_rule"),
		mapped("GET "+ws+"/rules", "rule", "list_rules"),
		gap("GET "+ws+"/publishers/{publisher}/batch", "publish", ""),
		inLoop("GET "+ws+"/sources/{loop}/publisher/batch", whyPublish),
		gap("POST "+ws+"/publishers/{publisher}/advance", "publish", ""),
		inLoop("POST "+ws+"/sources/{loop}/publisher/advance", whyPublish),
		inLoop("GET /v1/team-notify/state", whyNotify),
		gap("GET /v1/team-notify/unroutable", "board", ""),
		inLoop("POST "+ws+"/notify/rules/batch", whyNotify),
		inLoop("POST "+ws+"/notify/rules/record", whyNotify),
		inLoop("POST "+ws+"/notify/batch", whyNotify),
		inLoop("POST "+ws+"/notify/record", whyNotify),
		inLoop("POST /v1/team-notify/repos", whyNotify),
		inLoop("POST /v1/team-notify/candidates", whyNotify),
		inLoop("POST /v1/team-notify/observe", whyNotify),
		inLoop("POST /v1/team-notify/ended", whyNotify),
		inLoop("POST /v1/team-notify/reopened", whyNotify),
		inLoop("POST /v1/team-notify/record", whyNotify),
		gap("POST /v1/workstreams", "workstream create", ""),
		gap("POST "+ws+"/limits", "workstream set", ""),
		gap("POST "+ws+"/inherit", "workstream set", ""),
		gap("POST "+ws+"/adopt-label", "workstream set", ""),
		gap("POST "+ws+"/run-as", "workstream set", ""),
		gap("POST "+ws+"/owner-on-claim", "workstream set", ""),
		gap("POST "+ws+"/plan-auto-start", "workstream set", ""),
		gap("POST "+ws+"/rank-confirm-above", "workstream set", ""),
		gap("POST "+ws+"/notify", "workstream set", ""),
		gap("POST "+ws+"/flow-health", "workstream set", ""),
		gap("POST "+ws+"/branch-check", "workstream set", ""),
		gap("POST "+ws+"/merge", "workstream set", ""),
		gap("POST "+ws+"/plan-gate", "workstream set", ""),
		gap("POST "+ws+"/feature_flag", "", ""),
		gap("POST "+ws+"/release", "workstream set", ""),
		gap("POST "+ws+"/review", "workstream set", ""),
		mapped("GET /v1/inbox/{owner}", "inbox", "my_inbox"),
		mapped("POST /v1/proposals", "proposal", "propose_action"),
		mapped("GET /v1/proposals", "proposal", "list_proposals"),
		mapped("GET /v1/proposals/{id}", "proposal", "get_proposal"),
		mapped("POST /v1/proposals/{id}/confirm", "proposal", "confirm_proposal"),
		mapped("POST /v1/proposals/{id}/decline", "proposal", "decline_proposal"),
		mapped("POST /v1/proposals/{id}/withdraw", "proposal", "withdraw_proposal"),
		gap("GET /v1/me/settings", "settings", ""),
		gap("POST /v1/me/settings/notify-slack", "settings", ""),
		gap("GET /v1/runs/{id}", "run", ""),
		gap("GET /v1/runs/{id}/history", "run", ""),
		mapped("GET /v1/runs/{id}/brief", "next", "get_brief"),
		gap("GET /v1/runs/{id}/skill", "run", ""),
		gap("GET /v1/skills", "skill", ""),
		gap("POST /v1/skills/pin", "skill", ""),
		gap("POST /v1/skills/diff", "skill", ""),
		gap("POST /v1/skills/verify", "skill", ""),
		inLoop("POST /v1/runs/{id}/dispatch-tokens", whyLocal),
		inLoop("POST /v1/runs/{id}/remote-task", whyLocal),
		inLoop("GET "+ws+"/dispatchers/{dispatcher}/recoverable-runs", whyLocal),
		gap("POST /v1/tick", "tick", ""),
		gap("POST /v1/backlog/sync", "backlog", ""),
		gap("POST /v1/backlog/intake", "intake", ""),
		gap("GET /v1/items/{id}/rank-brief", "backlog", ""),
		gap("POST /v1/items/{id}/rank", "backlog", ""),
		gap("POST /v1/items/{id}/rank/confirm", "backlog", ""),
		gap("POST /v1/items/{id}/findings/{finding}/reaction", "backlog", ""),
		mapped("POST /v1/plan/start", "plan start", "start_plan"),
		mapped("POST /v1/items/{id}/assign", "assign", "assign_runner"),
		mapped("GET /v1/handoffs/preview", "handoff", "hand_off"),
		mapped("GET /v1/handoffs/{id}/take-back/preview", "handoff take-back preview", "preview_take_back_handoff"),
		mapped("POST /v1/handoffs", "handoff", "hand_off"),
		mapped("POST /v1/handoffs/{id}/take-back", "handoff", "take_back_handoff"),
		mapped("POST /v1/items/{id}/owner", "owner", "change_owner"),
		mapped("POST /v1/items/{id}/unassign", "unassign", "unassign_runner"),
		gap("POST /v1/items/{id}/plan/propose", "plan propose", ""),
		mapped("POST /v1/items/{id}/plan/approve", "plan approve", "approve_plan"),
		mapped("POST /v1/items/{id}/plan/send-back", "plan send-back", "send_back_plan"),
		gap("POST /v1/items/{id}/plan/decide", "plan decide", ""),
		mapped("POST /v1/items/{id}/plan/drop", "plan drop", "drop_plan"),
		gap("POST /v1/items/{id}/plan/lift", "plan lift", ""),
		mapped("POST /v1/items/{id}/release-done", "release-done", "finish_release"),
		mapped("POST /v1/items/{id}/release-fix", "release fix", "fix_forward_release"),
		mapped("POST /v1/items/{id}/deploy-fix", "deploy fix", "fix_deploy"),
		mapped("POST /v1/flags", "ask", "ask_question"),
		mapped("POST /v1/flags/{id}/resolve", "answer", "answer_ask"),
		mapped("POST /v1/claims", "next", "next_work"),
		mapped("POST /v1/runs/{id}/heartbeat", "report", "renew"),
		mapped("POST /v1/runs/{id}/flag", "ask", "ask_human"),
		mapped("POST /v1/runs/{id}/submit", "submit", "submit_work"),
		mapped("POST /v1/runs/{id}/release", "drop", "drop_work"),
		gap("POST /v1/github/adopt", "github adopt", ""),
		gap("POST /v1/slices/{id}/auto-merge/veto", "merge", ""),
		gap("POST /v1/slices/{id}/auto-merge/veto/clear", "merge", ""),
		mapped("POST /v1/items/{id}/intentional-wait", "wait", "set_intentional_wait"),
		mapped("POST /v1/items/{id}/intentional-wait/clear", "wait", "clear_intentional_wait"),
		mapped("POST /v1/slices/{id}/intentional-wait", "wait", "set_intentional_wait"),
		mapped("POST /v1/slices/{id}/intentional-wait/clear", "wait", "clear_intentional_wait"),
		poller("POST /v1/github/auto-merge-start"),
		poller("POST /v1/github/auto-merge-result"),
		poller("POST /v1/github/auto-merge-hold-expire"),
		gap("POST /v1/slices/{id}/merge-hold/release", "merge-hold", ""),
		poller("POST /v1/github/observe-prs"),
		gap("POST /v1/criteria/revise", "criteria", ""),
		gap("POST /v1/criteria/evidence", "criteria", ""),
		poller("POST /v1/github/criteria-synced"),
		poller("POST /v1/github/submitted-branch"),
		poller("POST /v1/github/review-replies"),
		poller("POST /v1/github/review-hold"),
		poller("POST /v1/github/review-hold-cleared"),
		poller("POST /v1/github/promotion-failure"),
		poller("POST /v1/github/promotion-failure-cleared"),
		poller("POST /v1/github/hold-ask"),
		poller("POST /v1/github/triage-ask"),
		poller("POST /v1/github/triage-ask-cleared"),
		poller("POST /v1/github/review-read"),
		poller("POST /v1/github/{event}"),
	}
}

func dispatchCommands(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../cli/cli.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var commands []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "dispatch" || fn.Body == nil {
			continue
		}
		for _, stmt := range fn.Body.List {
			sw, ok := stmt.(*ast.SwitchStmt)
			if !ok {
				continue
			}
			if tag, ok := sw.Tag.(*ast.Ident); !ok || tag.Name != "cmd" {
				continue
			}
			for _, clause := range sw.Body.List {
				for _, expr := range clause.(*ast.CaseClause).List {
					if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						value, err := strconv.Unquote(lit.Value)
						if err != nil {
							t.Fatal(err)
						}
						commands = append(commands, value)
					}
				}
			}
		}
	}
	if len(commands) < 20 {
		t.Fatalf("found only %d dispatch commands in internal/cli/cli.go: %v", len(commands), commands)
	}
	return commands
}

func liveMCPTools(t *testing.T) map[string]bool {
	t.Helper()
	tools := map[string]bool{}
	for _, extra := range [][]string{nil, {"--write"}} {
		peer := clienv.StartMCP(t, clienv.NewBriefEnv(t).Deps(), clienv.MCPArgs("pat", extra...)...)
		res, err := peer.Session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range res.Tools {
			tools[tool.Name] = true
		}
		if code := peer.Close(); code != 0 {
			t.Fatal(code, peer.Stderr.String())
		}
	}
	return tools
}

func TestRouteCLIMCPParity(t *testing.T) {
	eng, _ := boardEngine(t)
	// A non-nil Theme registers GET /brand/theme.css, so the parity
	// table has to account for it like every other registered route.
	branding := boardBrand()
	branding.Theme = []byte(":root {}")
	routes := api.RoutePatterns(eng, branding)
	commands := dispatchCommands(t)
	tools := liveMCPTools(t)

	table := map[string]routeParity{}
	for _, row := range routeParityTable() {
		if _, dup := table[row.pattern]; dup {
			t.Errorf("%s is listed twice", row.pattern)
		}
		table[row.pattern] = row
	}

	for _, route := range routes {
		row, ok := table[route]
		if !ok {
			t.Errorf("%s has no CLI command or MCP tool and is not in the exclusion list: add a command and a tool, or list it with a reason", route)
			continue
		}
		if row.cli != "" {
			if first, _, _ := strings.Cut(row.cli, " "); !slices.Contains(commands, first) {
				t.Errorf("%s: CLI command %q is not a dispatch case in internal/cli/cli.go", route, row.cli)
			}
		}
		if row.mcp != "" && !tools[row.mcp] {
			t.Errorf("%s: MCP tool %q is not listed by metronome mcp or metronome mcp --write", route, row.mcp)
		}
		switch row.group {
		case "":
			if row.cli == "" || row.mcp == "" {
				t.Errorf("%s: a route without both a CLI command and an MCP tool needs an exclusion group and reason", route)
			}
		case groupPoller:
			if !strings.HasPrefix(route, "POST /v1/github/") {
				t.Errorf("%s: only POST /v1/github/ routes are poller fact recorders", route)
			}
		case groupLoop, groupPage:
		case groupGap:
			if row.cli != "" && row.mcp != "" {
				t.Errorf("%s has both a CLI command and an MCP tool: drop its exclusion entry", route)
			}
		default:
			t.Errorf("%s: unknown exclusion group %q", route, row.group)
		}
		if row.group != "" && strings.TrimSpace(row.reason) == "" {
			t.Errorf("%s: exclusion has no reason", route)
		}
	}
	for pattern := range table {
		if !slices.Contains(routes, pattern) {
			t.Errorf("%s is in the parity table but is not a registered route", pattern)
		}
	}
}

// docRow renders the Markdown table row that docs/route-operations.md carries
// for row: REST route, CLI command, MCP tool, Status and Reason.
func docRow(row routeParity) string {
	cli, mcp, status := "none", "none", "mapped"
	if row.cli != "" {
		cli = "`metronome " + row.cli + "`"
	}
	if row.mcp != "" {
		mcp = "`" + row.mcp + "`"
	}
	if row.group != "" {
		status = row.group
	}
	return "| `" + row.pattern + "` | " + cli + " | " + mcp + " | " + status + " | " + row.reason + " |"
}

func TestRouteOperationsDocListsEveryRoute(t *testing.T) {
	data, err := os.ReadFile("../../docs/route-operations.md")
	if err != nil {
		t.Fatal(err)
	}
	docRows := map[string]bool{}
	docPatterns := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(line, "| `")
		if !ok {
			continue
		}
		pattern, _, ok := strings.Cut(rest, "` |")
		if !ok {
			continue
		}
		docRows[line] = true
		if docPatterns[pattern] {
			t.Errorf("docs/route-operations.md has more than one row for %s", pattern)
		}
		docPatterns[pattern] = true
	}

	tablePatterns := map[string]bool{}
	for _, row := range routeParityTable() {
		tablePatterns[row.pattern] = true
		want := docRow(row)
		if docRows[want] {
			continue
		}
		if docPatterns[row.pattern] {
			t.Errorf("docs/route-operations.md row for %s does not match the parity table; want:\n%s", row.pattern, want)
		} else {
			t.Errorf("docs/route-operations.md has no row for %s; want:\n%s", row.pattern, want)
		}
	}
	for pattern := range docPatterns {
		if !tablePatterns[pattern] {
			t.Errorf("docs/route-operations.md has a row for %s, which is not in the parity table: remove or rename the row", pattern)
		}
	}
}
