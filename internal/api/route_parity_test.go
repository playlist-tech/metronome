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
	groupPoller  = "poller"
	groupLoop    = "loop"
	groupPage    = "page"
	groupCLIOnly = "cli-only"
	groupHMAC    = "hmac"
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

func runnerRoute(pattern, cli, why string) routeParity {
	return routeParity{pattern: pattern, cli: cli, group: groupPage, reason: "not a person-facing operation: " + why}
}

func cliOnly(pattern, cli, why string) routeParity {
	return routeParity{pattern: pattern, cli: cli, group: groupCLIOnly, reason: "kept to the CLI: " + why}
}

const (
	whySSE        = "board and browser feed"
	whyAsset      = "static board asset"
	whyLocal      = "local-only route guarded by localRequest"
	whyNotify     = "team-notify loop guarded by localRequest"
	whyPublish    = "source publisher guarded by localRequest"
	whyAdvise     = "stored advisor host guarded by localRequest"
	whyRoute      = "stored router host guarded by localRequest"
	whyRunPropose = "run-propose-scoped (the run-propose permission in internal/flow/permissions.go allows a scoped run token or the run's claimant) " +
		"and operates on a planning run, so it is runner-facing like propose_plan"
	whyReleaseRun = "a release runner's callback on a run claimed with next --stage release (the run permission in internal/flow/permissions.go); " +
		"next_work does not claim release runs, so no MCP session holds one"
	whyDeploy          = "the deploy watcher claims and reports deploy runs for its registered watcher command; a person records a deploy with record_deploy"
	whyPublisherCursor = "the cursor protocol metronome publish drives for an operator-registered publish command; advancing it by hand would skip or replay tracker transitions the command has not written"
	whyMachineAdmin    = "instance-operator administration of trusted machine identities; revoking or restoring one changes which remote execution platform tokens the service accepts, and an agent session must not do that"
	whySkillAdmin      = "instance-operator administration of the skill registry runners execute; the operator reviews the CLI's printed diff before pinning, and an agent session must not pin or re-pin runner code"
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
		mapped("GET /v1/board/finished", "finished", "list_finished"),
		mapped("GET /v1/board/cycle-times", "cycle-times", "get_cycle_times"),
		notAnOperation("GET /v1/board/refine-runners", whySSE),
		notAnOperation("GET /v1/events", whySSE+": the event log feed behind the board poll, also read by the events command"),
		notAnOperation("GET /v1/workstreams/{name}/people/suggestions", "people picker data for the board"),
		mapped("GET "+ws+"/ready", "workstream ready", "get_workstream_readiness"),
		mapped("POST /v1/slices/{id}/drop", "slice drop", "drop_slice"),
		mapped("POST /v1/slices/{id}/retry", "slice retry", "retry_slice"),
		mapped("POST /v1/slices/{id}/retry-create", "slice retry-create", "retry_slice_create"),
		mapped("POST "+ws+"/sources/{loop}/retry-creates", "slice retry-creates", "retry_slice_creates"),
		mapped("POST /v1/release/claims", "next --stage release", "next_work"),
		runnerRoute("POST /v1/runs/{id}/release-report", "release report", whyReleaseRun),
		runnerRoute("POST /v1/deploy/claims", "deploy", whyDeploy),
		runnerRoute("POST /v1/runs/{id}/deploy-report", "deploy", whyDeploy),
		mapped("POST /v1/items/{id}/deploy-done", "deploy record", "record_deploy"),
		mapped("POST /v1/items/{id}/feature-flag-rolled-out", "feature-flag rolled-out", "report_feature_flag_rolled_out"),
		runnerRoute("GET /v1/items/{id}/release-history", "next --stage release", "the release history a release runner reads into its brief after next --stage release claims; next_work does not claim release runs"),
		mapped("POST /v1/refine/starts", "refine start", "start_refine"),
		mapped("POST /v1/refine/claims", "next --stage refine", "next_work"),
		mapped("POST /v1/runs/{id}/refine", "refine decide", "decide_refine"),
		mapped("POST /v1/items/{id}/refine-accept", "refine accept", "accept_refine"),
		mapped("POST /v1/items/{id}/refine-send-back", "refine send-back", "send_back_refine"),
		mapped("POST /v1/items/{id}/refine-drop", "refine drop", "drop_refine"),
		mapped("POST "+ws+"/refine-confirm-above", "workstream set", "set_workstream_refine_confirm_above"),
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
		mapped("POST "+ws+"/repos", "workstream set", "set_workstream_repos"),
		mapped("POST "+ws+"/groups", "workstream set", "set_workstream_groups"),
		mapped("POST "+ws+"/stages", "workstream set", "set_workstream_stages"),
		mapped("GET /v1/runs/{id}/plan-history", "next --stage plan", "get_brief"),
		mapped("GET /v1/workstreams", "workstream list", "list_work"),
		cliOnly("POST /v1/repos/rename", "repo rename", "an instance-operator-only rewrite of a repository name across every workstream's recorded slices, PRs and settings; TestMCPWriteToolSurface in internal/climcp refuses any MCP tool named for rename"),
		mapped("POST "+ws+"/archive", "workstream archive", "archive_workstream"),
		mapped("POST "+ws+"/unarchive", "workstream unarchive", "unarchive_workstream"),
		mapped("POST "+ws+"/sources/{loop}/adopt", "source adopt", "adopt_source_items"),
		mapped("GET "+ws+"/owners", "workstream owners", "list_owners"),
		mapped("POST "+ws+"/owners/add", "workstream owners", "add_owner"),
		mapped("POST "+ws+"/owners/remove", "workstream owners", "remove_owner"),
		mapped("GET "+ws+"/members", "workstream members", "list_members"),
		mapped("POST "+ws+"/members/remove", "workstream members", "remove_member"),
		mapped("POST "+ws+"/members/add", "workstream members", "add_member"),
		mapped("GET "+ws+"/collaborators", "workstream collaborators", "list_collaborators"),
		mapped("POST "+ws+"/collaborators/add", "workstream collaborators", "add_collaborator"),
		mapped("POST "+ws+"/collaborators/remove", "workstream collaborators", "remove_collaborator"),
		mapped("GET "+ws+"/access", "workstream access", "list_access_requests"),
		mapped("POST "+ws+"/access/request", "workstream access", "request_access"),
		mapped("POST "+ws+"/access/{id}/approve", "workstream access", "approve_access"),
		mapped("POST "+ws+"/access/{id}/decline", "workstream access", "decline_access"),
		mapped("POST "+ws+"/access/{id}/withdraw", "workstream access", "withdraw_access"),
		mapped("GET "+ws+"/sources", "source", "list_sources"),
		mapped("POST "+ws+"/sources", "source", "add_source"),
		mapped("POST "+ws+"/sources/{loop}", "source", "set_source"),
		mapped("POST "+ws+"/sources/{loop}/remove", "source", "remove_source"),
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
		mapped("GET "+ws+"/advisors", "advisor", "list_advisors"),
		mapped("POST "+ws+"/advisors", "advisor", "add_advisor"),
		mapped("POST "+ws+"/advisors/{loop}", "advisor", "set_advisor"),
		mapped("POST "+ws+"/advisors/{loop}/remove", "advisor", "remove_advisor"),
		mapped("POST "+ws+"/advisors/{loop}/pause", "advisor", "pause_advisor"),
		mapped("POST "+ws+"/advisors/{loop}/resume", "advisor", "resume_advisor"),
		inLoop("GET "+ws+"/routes/{router}/batch", whyRoute),
		inLoop("POST "+ws+"/routes/{router}/handoff", whyRoute),
		inLoop("POST "+ws+"/routes/{router}/return", whyRoute),
		inLoop("POST "+ws+"/routes/{router}/release", whyRoute),
		inLoop("POST "+ws+"/routes/{router}/answer", whyRoute),
		mapped("POST "+ws+"/routing", "workstream set", "set_workstream_routing"),
		inLoop("GET "+ws+"/advisors/{advisor}/batch", whyAdvise),
		inLoop("POST "+ws+"/advisors/{advisor}/advance", whyAdvise),
		inLoop("POST "+ws+"/advisors/{advisor}/dispatched", whyAdvise),
		inLoop("POST "+ws+"/advisors/{advisor}/finished", whyAdvise),
		inLoop("POST "+ws+"/advisors/{advisor}/failed", whyAdvise),
		inLoop("POST "+ws+"/advisors/{advisor}/attach", whyAdvise),
		mapped("GET "+ws+"/routes", "route", "list_route"),
		mapped("POST "+ws+"/routes", "route", "add_route"),
		mapped("POST "+ws+"/routes/{loop}", "route", "set_route"),
		mapped("POST "+ws+"/routes/{loop}/remove", "route", "remove_route"),
		mapped("POST "+ws+"/routes/{loop}/pause", "route", "pause_route"),
		mapped("POST "+ws+"/routes/{loop}/resume", "route", "resume_route"),
		mapped("POST "+ws+"/dispatchers/{loop}/skill-preview", "dispatcher", "set_dispatcher"),
		mapped("GET "+ws+"/dispatchers/{loop}/status", "dispatcher", "dispatcher_status"),
		mapped("POST "+ws+"/rules", "rule", "add_rule"),
		mapped("POST "+ws+"/rules/{id}/remove", "rule", "remove_rule"),
		mapped("POST "+ws+"/rules/{id}/share", "rule", "share_rule"),
		mapped("POST "+ws+"/rules/{id}/unshare", "rule", "unshare_rule"),
		mapped("POST "+ws+"/rules/{id}/copy", "rule", "copy_rule"),
		mapped("GET "+ws+"/rules", "rule", "list_rules"),
		runnerRoute("GET "+ws+"/publishers/{publisher}/batch", "publish", whyPublisherCursor),
		inLoop("GET "+ws+"/sources/{loop}/publisher/batch", whyPublish),
		runnerRoute("POST "+ws+"/publishers/{publisher}/advance", "publish", whyPublisherCursor),
		inLoop("POST "+ws+"/sources/{loop}/publisher/advance", whyPublish),
		inLoop("GET /v1/team-notify/state", whyNotify),
		mapped("GET /v1/team-notify/unroutable", "board", "list_unroutable_prs"),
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
		mapped("POST /v1/workstreams", "workstream create", "create_workstream"),
		mapped("POST "+ws+"/limits", "workstream set", "set_workstream_limits"),
		mapped("POST "+ws+"/inherit", "workstream set", "set_workstream_inherit"),
		mapped("POST "+ws+"/adopt-label", "workstream set", "set_workstream_adopt_label"),
		mapped("POST "+ws+"/run-as", "workstream set", "set_workstream_run_as"),
		mapped("POST "+ws+"/owner-on-claim", "workstream set", "set_workstream_owner_on_claim"),
		mapped("POST "+ws+"/plan-auto-start", "workstream set", "set_workstream_plan_auto_start"),
		mapped("POST "+ws+"/rank-confirm-above", "workstream set", "set_workstream_rank_confirm_above"),
		mapped("POST "+ws+"/notify", "workstream set", "set_workstream_notify"),
		mapped("POST "+ws+"/flow-health", "workstream set", "set_workstream_flow_health"),
		mapped("POST "+ws+"/branch-check", "workstream set", "set_workstream_branch_check"),
		mapped("POST "+ws+"/recommendation", "workstream set", "set_workstream_recommendation"),
		mapped("POST "+ws+"/merge", "workstream set", "set_workstream_merge"),
		mapped("POST "+ws+"/plan-gate", "workstream set", "set_workstream_plan_gate"),
		mapped("POST "+ws+"/feature_flag", "workstream set", "set_feature_flag"),
		mapped("POST "+ws+"/release", "workstream set", "set_workstream_release"),
		mapped("POST "+ws+"/review", "workstream set", "set_workstream_review"),
		mapped("GET /v1/inbox/{owner}", "inbox", "my_inbox"),
		mapped("POST /v1/proposals", "proposal", "propose_action"),
		mapped("GET /v1/proposals", "proposal", "list_proposals"),
		mapped("GET /v1/proposals/{id}", "proposal", "get_proposal"),
		mapped("POST /v1/proposals/{id}/confirm", "proposal", "confirm_proposal"),
		mapped("POST /v1/proposals/{id}/decline", "proposal", "decline_proposal"),
		mapped("POST /v1/proposals/{id}/withdraw", "proposal", "withdraw_proposal"),
		mapped("GET /v1/me/settings", "settings", "get_my_settings"),
		mapped("POST /v1/me/settings/notify-slack", "settings", "set_slack_notifications"),
		mapped("GET /v1/runs/{id}", "run", "get_run"),
		mapped("GET /v1/runs/{id}/history", "run", "get_run_history"),
		mapped("GET /v1/runs/{id}/brief", "next", "get_brief"),
		runnerRoute("GET /v1/runs/{id}/skill", "run", "the skill bundle a dispatched runner downloads for the run it holds; a person has nothing to do with the archive"),
		mapped("GET /v1/skills", "skill", "list_skills"),
		cliOnly("POST /v1/skills/pin", "skill", whySkillAdmin),
		cliOnly("POST /v1/skills/diff", "skill", whySkillAdmin),
		cliOnly("POST /v1/skills/verify", "skill", whySkillAdmin),
		{pattern: "POST /v1/remote-tasks/nudge", group: groupHMAC, reason: "public route authenticated only by an HMAC-SHA256 signature over the raw body with a shared secret from the secret store; it is neither local-only, a run-token route nor a person route, and it only asks for another coalesced status check"},
		inLoop("POST /v1/runs/{id}/dispatch-tokens", whyLocal),
		inLoop("POST /v1/runs/{id}/remote-task", whyLocal),
		inLoop("GET /v1/runs/{id}/remote-nudge", whyLocal),
		inLoop("GET "+ws+"/dispatchers/{dispatcher}/recoverable-runs", whyLocal),
		cliOnly("POST /v1/machines/{runner}/revoke", "machine revoke", whyMachineAdmin),
		cliOnly("POST /v1/machines/{runner}/restore", "machine restore", whyMachineAdmin),
		cliOnly("POST /v1/tick", "tick", "an instance-operator maintenance trigger that expires leases and asks now; the server already ticks on its --tick schedule, and agent sessions are kept from forcing it"),
		cliOnly("POST /v1/backlog/sync", "backlog sync", "a bulk import that reads a backlog file from the local disk; stored sources and the intake command keep the backlog in step"),
		runnerRoute("POST /v1/backlog/intake", "intake", "the intake command posts the output of a source command it runs; named intake and watcher findings require an in-process source, and an external monitor pushes watcher findings through POST /v1/workstreams/{name}/sources/{source}/findings instead"),
		notAnOperation("POST "+ws+"/sources/{source}/findings", "machine-facing watcher intake: an external monitor pushes findings into a named watcher source with a machine identity holding the push_findings grant for that workstream and source; person and run tokens are refused"),
		runnerRoute("GET /v1/items/{id}/rank-brief", "backlog rank", "the brief backlog rank --by rule|runner hands to a prioritizer command it runs"),
		mapped("POST /v1/items/{id}/rank", "backlog rank", "rank_item"),
		mapped("POST /v1/items/{id}/rank/confirm", "backlog confirm-rank", "confirm_rank"),
		mapped("POST /v1/items/{id}/findings/{finding}/reaction", "backlog react", "react_to_finding"),
		mapped("POST /v1/plan/start", "plan start", "start_plan"),
		mapped("POST /v1/items/{id}/assign", "assign", "assign_runner"),
		mapped("GET /v1/handoffs/preview", "handoff", "hand_off"),
		mapped("GET /v1/handoffs/{id}/take-back/preview", "handoff take-back preview", "preview_take_back_handoff"),
		mapped("POST /v1/handoffs", "handoff", "hand_off"),
		mapped("POST /v1/handoffs/{id}/take-back", "handoff", "take_back_handoff"),
		mapped("POST /v1/items/{id}/owner", "owner", "change_owner"),
		mapped("POST /v1/items/{id}/unassign", "unassign", "unassign_runner"),
		mapped("POST /v1/items/{id}/plan/propose", "plan propose", "propose_item_plan"),
		mapped("POST /v1/items/{id}/plan/approve", "plan approve", "approve_plan"),
		mapped("POST /v1/items/{id}/plan/send-back", "plan send-back", "send_back_plan"),
		mapped("POST /v1/items/{id}/plan/decide", "plan decide", "decide_plan"),
		mapped("POST /v1/items/{id}/plan/drop", "plan drop", "drop_plan"),
		mapped("POST /v1/items/{id}/plan/lift", "plan lift", "lift_plan_hold"),
		mapped("POST /v1/items/{id}/release-done", "release-done", "finish_release"),
		mapped("POST /v1/items/{id}/release-fix", "release fix", "fix_forward_release"),
		mapped("POST /v1/items/{id}/outcome-link", "outcome record", "record_outcome_link"),
		mapped("POST /v1/items/{id}/deploy-fix", "deploy fix", "fix_deploy"),
		mapped("POST /v1/flags", "ask", "ask_question"),
		mapped("POST /v1/flags/{id}/resolve", "answer", "answer_ask"),
		mapped("POST /v1/flags/{id}/recommendation", "recommend", "attach_recommendation"),
		mapped("POST /v1/flags/{id}/accept-recommendation", "accept-recommendation", "accept_recommendation"),
		notAnOperation("POST /v1/flags/{id}/recommendation/receipt", "the board records that it displayed an ask's advisory recommendation to the signed-in viewer"),
		mapped("POST /v1/claims", "next", "next_work"),
		mapped("POST /v1/runs/{id}/heartbeat", "report", "renew"),
		mapped("POST /v1/runs/{id}/flag", "ask", "ask_human"),
		mapped("POST /v1/runs/{id}/submit", "submit", "submit_work"),
		mapped("POST /v1/runs/{id}/release", "drop", "drop_work"),
		cliOnly("POST /v1/github/adopt", "github adopt", "records PR facts (head SHA, branch, author and title) that metronome github adopt reads from GitHub itself; an agent must not be able to supply them"),
		mapped("POST /v1/slices/{id}/auto-merge/veto", "merge veto", "veto_auto_merge"),
		mapped("POST /v1/slices/{id}/auto-merge/veto/clear", "merge veto --clear", "clear_auto_merge_veto"),
		mapped("POST /v1/items/{id}/intentional-wait", "wait", "set_intentional_wait"),
		mapped("POST /v1/items/{id}/intentional-wait/clear", "wait", "clear_intentional_wait"),
		mapped("POST /v1/slices/{id}/intentional-wait", "wait", "set_intentional_wait"),
		mapped("POST /v1/slices/{id}/intentional-wait/clear", "wait", "clear_intentional_wait"),
		poller("POST /v1/github/auto-merge-start"),
		poller("POST /v1/github/auto-merge-result"),
		poller("POST /v1/github/auto-merge-hold-expire"),
		mapped("POST /v1/slices/{id}/merge-hold/release", "merge-hold release", "release_merge_hold"),
		poller("POST /v1/github/observe-prs"),
		mapped("POST /v1/criteria/revise", "criteria revise", "revise_criteria"),
		mapped("POST /v1/criteria/evidence", "criteria evidence", "record_criterion_evidence"),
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
		poller("POST /v1/github/review-thread-reopened"),
		poller("POST /v1/github/review-reopen-ask-cleared"),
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
		case groupHMAC:
			if row.cli != "" || row.mcp != "" || route != "POST /v1/remote-tasks/nudge" {
				t.Errorf("%s: only the remote nudge route is a public HMAC route, and it has no CLI command or MCP tool", route)
			}
		case groupLoop, groupPage:
			if row.mcp != "" {
				t.Errorf("%s has an MCP tool: drop its exclusion entry", route)
			}
		case groupCLIOnly:
			if row.cli == "" || row.mcp != "" {
				t.Errorf("%s: a cli-only exclusion names its CLI command and has no MCP tool", route)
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
