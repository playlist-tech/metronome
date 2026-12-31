# Route, CLI and MCP operations

Every registered route, with the `metronome` command and the MCP tool that perform it, or the reason it has none.
`TestRouteCLIMCPParity` in `internal/api` fails when a route is registered that is not in this table's source
list, and `TestRouteOperationsDocListsEveryRoute` fails when a row here is missing for a listed route. See the
parity invariant in [SPEC.md section 10](../SPEC.md#10-local-connector-and-tool-adapters).

What each MCP tool does, and what the person confirms before a write tool acts, is in
[Connect an agent over MCP](runners.md#connect-an-agent-over-mcp): the tool table, and [Clear your inbox over MCP](runners.md#clear-your-inbox-over-mcp): the `--write` confirmation table. This page does not
repeat them. Tools in the second table need `metronome mcp --write`.

The Status column is one of:

- `mapped`: the route has both a CLI command and an MCP tool.
- `poller`: a GitHub poller fact recorder. An agent must not be able to claim a merge, a green head or any other PR
  fact the poller observes, so the route is gated by `CheckGitHubWrite` or the `github` permission and has no tool.
- `loop`: needs an in-process loop (the `localRequest` guard), so it has no person-facing command.
- `page`: a board page, static asset, feed, or runner-facing route that is not a person-facing operation.
- `cli-only`: a person-facing operation deliberately kept to the CLI, for the reason given: operator
  administration an agent session must not perform, or a write whose facts the CLI reads from somewhere else.

A route with a CLI command and no MCP tool is always one of `page` or `cli-only`, with a reason; the parity test
fails for any other route without both.

A CLI command given as a bare group name, such as `metronome dispatcher`, is the subcommand family; the
subcommand that sends the request is in `metronome help`. The parity test checks only the top-level command (the first
word) against the CLI dispatch switch, so the subcommand shown is informational and not asserted.

| REST route | CLI command | MCP tool | Status | Reason |
| --- | --- | --- | --- | --- |
| `GET /brand/logo` | none | none | page | not a person-facing operation: static board asset |
| `GET /brand/logo-dark` | none | none | page | not a person-facing operation: static board asset |
| `GET /brand/favicon` | none | none | page | not a person-facing operation: static board asset |
| `GET /brand/theme.css` | none | none | page | not a person-facing operation: static board asset |
| `GET /{$}` | none | none | page | not a person-facing operation: board page |
| `GET /items/{id}` | none | none | page | not a person-facing operation: board item page |
| `GET /ui-v2` | none | none | page | not a person-facing operation: board redirect |
| `GET /ui-v2/{$}` | none | none | page | not a person-facing operation: board redirect |
| `GET /ui-v2/items/{id}` | none | none | page | not a person-facing operation: board redirect |
| `GET /assets/index.css` | none | none | page | not a person-facing operation: static board asset |
| `GET /assets/index.js` | none | none | page | not a person-facing operation: static board asset |
| `GET /favicon.svg` | none | none | page | not a person-facing operation: static board asset |
| `GET /v1/whoami` | none | none | page | not a person-facing operation: identity probe used internally by login, adopt and the MCP inbox |
| `GET /v1/board` | `metronome board` | `list_work` | mapped |  |
| `GET /v1/board/finished` | `metronome finished` | `list_finished` | mapped |  |
| `GET /v1/board/cycle-times` | `metronome cycle-times` | `get_cycle_times` | mapped |  |
| `GET /v1/board/refine-runners` | none | none | page | not a person-facing operation: board and browser feed |
| `GET /v1/events` | none | none | page | not a person-facing operation: board and browser feed: the event log feed behind the board poll, also read by the events command |
| `GET /v1/workstreams/{name}/people/suggestions` | none | none | page | not a person-facing operation: people picker data for the board |
| `GET /v1/workstreams/{name}/ready` | `metronome workstream ready` | `get_workstream_readiness` | mapped |  |
| `POST /v1/slices/{id}/drop` | `metronome slice drop` | `drop_slice` | mapped |  |
| `POST /v1/slices/{id}/retry` | `metronome slice retry` | `retry_slice` | mapped |  |
| `POST /v1/slices/{id}/retry-create` | `metronome slice retry-create` | `retry_slice_create` | mapped |  |
| `POST /v1/workstreams/{name}/sources/{loop}/retry-creates` | `metronome slice retry-creates` | `retry_slice_creates` | mapped |  |
| `POST /v1/release/claims` | `metronome next --stage release` | `next_work` | mapped |  |
| `POST /v1/runs/{id}/release-report` | `metronome release report` | none | page | not a person-facing operation: a release runner's callback on a run claimed with next --stage release (the run permission in internal/flow/permissions.go); next_work does not claim release runs, so no MCP session holds one |
| `POST /v1/deploy/claims` | `metronome deploy` | none | page | not a person-facing operation: the deploy watcher claims and reports deploy runs for its registered watcher command; a person records a deploy with record_deploy |
| `POST /v1/runs/{id}/deploy-report` | `metronome deploy` | none | page | not a person-facing operation: the deploy watcher claims and reports deploy runs for its registered watcher command; a person records a deploy with record_deploy |
| `POST /v1/items/{id}/deploy-done` | `metronome deploy record` | `record_deploy` | mapped |  |
| `POST /v1/items/{id}/feature-flag-rolled-out` | `metronome feature-flag rolled-out` | `report_feature_flag_rolled_out` | mapped |  |
| `GET /v1/items/{id}/release-history` | `metronome next --stage release` | none | page | not a person-facing operation: the release history a release runner reads into its brief after next --stage release claims; next_work does not claim release runs |
| `POST /v1/refine/starts` | `metronome refine start` | `start_refine` | mapped |  |
| `POST /v1/refine/claims` | `metronome next --stage refine` | `next_work` | mapped |  |
| `POST /v1/runs/{id}/refine` | `metronome refine decide` | `decide_refine` | mapped |  |
| `POST /v1/items/{id}/refine-accept` | `metronome refine accept` | `accept_refine` | mapped |  |
| `POST /v1/items/{id}/refine-send-back` | `metronome refine send-back` | `send_back_refine` | mapped |  |
| `POST /v1/items/{id}/refine-drop` | `metronome refine drop` | `drop_refine` | mapped |  |
| `POST /v1/workstreams/{name}/refine-confirm-above` | `metronome workstream set` | `set_workstream_refine_confirm_above` | mapped |  |
| `POST /v1/runners/check-ins` | `metronome next` | `next_work` | mapped |  |
| `GET /v1/workstreams/{name}/runners` | `metronome runners` | `list_runners` | mapped |  |
| `GET /v1/releases` | `metronome release planned list` | `list_planned_releases` | mapped |  |
| `GET /v1/releases/{id}` | `metronome release planned show` | `get_planned_release` | mapped |  |
| `POST /v1/releases` | `metronome release planned create` | `create_planned_release` | mapped |  |
| `POST /v1/releases/{id}/join` | `metronome release planned join` | `join_planned_release` | mapped |  |
| `POST /v1/items/{id}/planned-release` | `metronome release propose` | `propose_release` | mapped |  |
| `POST /v1/runs/{id}/planned-release` | none | none | page | not a person-facing operation: run-propose-scoped (the run-propose permission in internal/flow/permissions.go allows a scoped run token or the run's claimant) and operates on a planning run, so it is runner-facing like propose_plan |
| `POST /v1/releases/{id}/steps` | `metronome release planned step` | `report_rollout_step` | mapped |  |
| `POST /v1/releases/{id}/advance` | `metronome release planned advance` | `advance_rollout` | mapped |  |
| `POST /v1/releases/{id}/resume` | `metronome release planned resume` | `resume_rollout` | mapped |  |
| `POST /v1/releases/{id}/signoff` | `metronome release planned signoff` | `sign_off_planned_release` | mapped |  |
| `POST /v1/plan/claims` | `metronome next --stage plan` | `next_work` | mapped |  |
| `POST /v1/runs/{id}/propose` | `metronome plan propose` | `propose_plan` | mapped |  |
| `POST /v1/workstreams/{name}/repos` | `metronome workstream set` | `set_workstream_repos` | mapped |  |
| `POST /v1/workstreams/{name}/groups` | `metronome workstream set` | `set_workstream_groups` | mapped |  |
| `POST /v1/workstreams/{name}/stages` | `metronome workstream set` | `set_workstream_stages` | mapped |  |
| `GET /v1/runs/{id}/plan-history` | `metronome next --stage plan` | `get_brief` | mapped |  |
| `GET /v1/workstreams` | `metronome workstream list` | `list_work` | mapped |  |
| `POST /v1/repos/rename` | `metronome repo rename` | none | cli-only | kept to the CLI: an instance-operator-only rewrite of a repository name across every workstream's recorded slices, PRs and settings; TestMCPWriteToolSurface in internal/climcp refuses any MCP tool named for rename |
| `POST /v1/workstreams/{name}/archive` | `metronome workstream archive` | `archive_workstream` | mapped |  |
| `POST /v1/workstreams/{name}/unarchive` | `metronome workstream unarchive` | `unarchive_workstream` | mapped |  |
| `POST /v1/workstreams/{name}/sources/{loop}/adopt` | `metronome source adopt` | `adopt_source_items` | mapped |  |
| `GET /v1/workstreams/{name}/owners` | `metronome workstream owners` | `list_owners` | mapped |  |
| `POST /v1/workstreams/{name}/owners/add` | `metronome workstream owners` | `add_owner` | mapped |  |
| `POST /v1/workstreams/{name}/owners/remove` | `metronome workstream owners` | `remove_owner` | mapped |  |
| `GET /v1/workstreams/{name}/members` | `metronome workstream members` | `list_members` | mapped |  |
| `POST /v1/workstreams/{name}/members/remove` | `metronome workstream members` | `remove_member` | mapped |  |
| `POST /v1/workstreams/{name}/members/add` | `metronome workstream members` | `add_member` | mapped |  |
| `GET /v1/workstreams/{name}/collaborators` | `metronome workstream collaborators` | `list_collaborators` | mapped |  |
| `POST /v1/workstreams/{name}/collaborators/add` | `metronome workstream collaborators` | `add_collaborator` | mapped |  |
| `POST /v1/workstreams/{name}/collaborators/remove` | `metronome workstream collaborators` | `remove_collaborator` | mapped |  |
| `GET /v1/workstreams/{name}/access` | `metronome workstream access` | `list_access_requests` | mapped |  |
| `POST /v1/workstreams/{name}/access/request` | `metronome workstream access` | `request_access` | mapped |  |
| `POST /v1/workstreams/{name}/access/{id}/approve` | `metronome workstream access` | `approve_access` | mapped |  |
| `POST /v1/workstreams/{name}/access/{id}/decline` | `metronome workstream access` | `decline_access` | mapped |  |
| `POST /v1/workstreams/{name}/access/{id}/withdraw` | `metronome workstream access` | `withdraw_access` | mapped |  |
| `GET /v1/workstreams/{name}/sources` | `metronome source` | `list_sources` | mapped |  |
| `POST /v1/workstreams/{name}/sources` | `metronome source` | `add_source` | mapped |  |
| `POST /v1/workstreams/{name}/sources/{loop}` | `metronome source` | `set_source` | mapped |  |
| `POST /v1/workstreams/{name}/sources/{loop}/remove` | `metronome source` | `remove_source` | mapped |  |
| `GET /v1/workstreams/{name}/dispatchers` | `metronome dispatcher` | `list_dispatchers` | mapped |  |
| `POST /v1/workstreams/{name}/dispatchers` | `metronome dispatcher` | `add_dispatcher` | mapped |  |
| `POST /v1/workstreams/{name}/dispatchers/{loop}` | `metronome dispatcher` | `set_dispatcher` | mapped |  |
| `POST /v1/workstreams/{name}/dispatchers/{loop}/remove` | `metronome dispatcher` | `remove_dispatcher` | mapped |  |
| `POST /v1/workstreams/{name}/dispatchers/{loop}/pause` | `metronome dispatcher` | `pause_dispatcher` | mapped |  |
| `POST /v1/workstreams/{name}/dispatchers/{loop}/resume` | `metronome dispatcher` | `resume_dispatcher` | mapped |  |
| `GET /v1/workstreams/{name}/publishers` | `metronome publisher` | `list_publishers` | mapped |  |
| `POST /v1/workstreams/{name}/publishers` | `metronome publisher` | `add_publisher` | mapped |  |
| `POST /v1/workstreams/{name}/publishers/{loop}` | `metronome publisher` | `set_publisher` | mapped |  |
| `POST /v1/workstreams/{name}/publishers/{loop}/remove` | `metronome publisher` | `remove_publisher` | mapped |  |
| `POST /v1/workstreams/{name}/publishers/{loop}/pause` | `metronome publisher` | `pause_publisher` | mapped |  |
| `POST /v1/workstreams/{name}/publishers/{loop}/resume` | `metronome publisher` | `resume_publisher` | mapped |  |
| `GET /v1/workstreams/{name}/advisors` | `metronome advisor` | `list_advisors` | mapped |  |
| `POST /v1/workstreams/{name}/advisors` | `metronome advisor` | `add_advisor` | mapped |  |
| `POST /v1/workstreams/{name}/advisors/{loop}` | `metronome advisor` | `set_advisor` | mapped |  |
| `POST /v1/workstreams/{name}/advisors/{loop}/remove` | `metronome advisor` | `remove_advisor` | mapped |  |
| `POST /v1/workstreams/{name}/advisors/{loop}/pause` | `metronome advisor` | `pause_advisor` | mapped |  |
| `POST /v1/workstreams/{name}/advisors/{loop}/resume` | `metronome advisor` | `resume_advisor` | mapped |  |
| `GET /v1/workstreams/{name}/advisors/{advisor}/batch` | none | none | loop | requires an in-process loop (stored advisor host guarded by localRequest) |
| `POST /v1/workstreams/{name}/advisors/{advisor}/advance` | none | none | loop | requires an in-process loop (stored advisor host guarded by localRequest) |
| `POST /v1/workstreams/{name}/advisors/{advisor}/dispatched` | none | none | loop | requires an in-process loop (stored advisor host guarded by localRequest) |
| `POST /v1/workstreams/{name}/advisors/{advisor}/finished` | none | none | loop | requires an in-process loop (stored advisor host guarded by localRequest) |
| `POST /v1/workstreams/{name}/advisors/{advisor}/failed` | none | none | loop | requires an in-process loop (stored advisor host guarded by localRequest) |
| `POST /v1/workstreams/{name}/advisors/{advisor}/attach` | none | none | loop | requires an in-process loop (stored advisor host guarded by localRequest) |
| `GET /v1/workstreams/{name}/routes` | `metronome route` | `list_route` | mapped |  |
| `POST /v1/workstreams/{name}/routes` | `metronome route` | `add_route` | mapped |  |
| `POST /v1/workstreams/{name}/routes/{loop}` | `metronome route` | `set_route` | mapped |  |
| `POST /v1/workstreams/{name}/routes/{loop}/remove` | `metronome route` | `remove_route` | mapped |  |
| `POST /v1/workstreams/{name}/routes/{loop}/pause` | `metronome route` | `pause_route` | mapped |  |
| `POST /v1/workstreams/{name}/routes/{loop}/resume` | `metronome route` | `resume_route` | mapped |  |
| `POST /v1/workstreams/{name}/dispatchers/{loop}/skill-preview` | `metronome dispatcher` | `set_dispatcher` | mapped |  |
| `GET /v1/workstreams/{name}/dispatchers/{loop}/status` | `metronome dispatcher` | `dispatcher_status` | mapped |  |
| `POST /v1/workstreams/{name}/rules` | `metronome rule` | `add_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/remove` | `metronome rule` | `remove_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/share` | `metronome rule` | `share_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/unshare` | `metronome rule` | `unshare_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/copy` | `metronome rule` | `copy_rule` | mapped |  |
| `GET /v1/workstreams/{name}/rules` | `metronome rule` | `list_rules` | mapped |  |
| `GET /v1/workstreams/{name}/publishers/{publisher}/batch` | `metronome publish` | none | page | not a person-facing operation: the cursor protocol metronome publish drives for an operator-registered publish command; advancing it by hand would skip or replay tracker transitions the command has not written |
| `GET /v1/workstreams/{name}/sources/{loop}/publisher/batch` | none | none | loop | requires an in-process loop (source publisher guarded by localRequest) |
| `POST /v1/workstreams/{name}/publishers/{publisher}/advance` | `metronome publish` | none | page | not a person-facing operation: the cursor protocol metronome publish drives for an operator-registered publish command; advancing it by hand would skip or replay tracker transitions the command has not written |
| `POST /v1/workstreams/{name}/sources/{loop}/publisher/advance` | none | none | loop | requires an in-process loop (source publisher guarded by localRequest) |
| `GET /v1/team-notify/state` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `GET /v1/team-notify/unroutable` | `metronome board` | `list_unroutable_prs` | mapped |  |
| `POST /v1/workstreams/{name}/notify/rules/batch` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/workstreams/{name}/notify/rules/record` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/workstreams/{name}/notify/batch` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/workstreams/{name}/notify/record` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/team-notify/repos` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/team-notify/candidates` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/team-notify/observe` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/team-notify/ended` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/team-notify/reopened` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/team-notify/record` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `POST /v1/workstreams` | `metronome workstream create` | `create_workstream` | mapped |  |
| `POST /v1/workstreams/{name}/limits` | `metronome workstream set` | `set_workstream_limits` | mapped |  |
| `POST /v1/workstreams/{name}/inherit` | `metronome workstream set` | `set_workstream_inherit` | mapped |  |
| `POST /v1/workstreams/{name}/adopt-label` | `metronome workstream set` | `set_workstream_adopt_label` | mapped |  |
| `POST /v1/workstreams/{name}/run-as` | `metronome workstream set` | `set_workstream_run_as` | mapped |  |
| `POST /v1/workstreams/{name}/owner-on-claim` | `metronome workstream set` | `set_workstream_owner_on_claim` | mapped |  |
| `POST /v1/workstreams/{name}/plan-auto-start` | `metronome workstream set` | `set_workstream_plan_auto_start` | mapped |  |
| `POST /v1/workstreams/{name}/rank-confirm-above` | `metronome workstream set` | `set_workstream_rank_confirm_above` | mapped |  |
| `POST /v1/workstreams/{name}/notify` | `metronome workstream set` | `set_workstream_notify` | mapped |  |
| `POST /v1/workstreams/{name}/flow-health` | `metronome workstream set` | `set_workstream_flow_health` | mapped |  |
| `POST /v1/workstreams/{name}/branch-check` | `metronome workstream set` | `set_workstream_branch_check` | mapped |  |
| `GET /v1/workstreams/{name}/routes/{router}/batch` | none | none | loop | requires an in-process loop (stored router host guarded by localRequest) |
| `POST /v1/workstreams/{name}/routes/{router}/handoff` | none | none | loop | requires an in-process loop (stored router host guarded by localRequest) |
| `POST /v1/workstreams/{name}/routes/{router}/return` | none | none | loop | requires an in-process loop (stored router host guarded by localRequest) |
| `POST /v1/workstreams/{name}/routes/{router}/release` | none | none | loop | requires an in-process loop (stored router host guarded by localRequest) |
| `POST /v1/workstreams/{name}/routes/{router}/answer` | none | none | loop | requires an in-process loop (stored router host guarded by localRequest) |
| `POST /v1/workstreams/{name}/routing` | `metronome workstream set` | `set_workstream_routing` | mapped |  |
| `POST /v1/workstreams/{name}/recommendation` | `metronome workstream set` | `set_workstream_recommendation` | mapped |  |
| `POST /v1/workstreams/{name}/merge` | `metronome workstream set` | `set_workstream_merge` | mapped |  |
| `POST /v1/workstreams/{name}/plan-gate` | `metronome workstream set` | `set_workstream_plan_gate` | mapped |  |
| `POST /v1/workstreams/{name}/feature_flag` | `metronome workstream set` | `set_feature_flag` | mapped |  |
| `POST /v1/workstreams/{name}/release` | `metronome workstream set` | `set_workstream_release` | mapped |  |
| `POST /v1/workstreams/{name}/review` | `metronome workstream set` | `set_workstream_review` | mapped |  |
| `GET /v1/inbox/{owner}` | `metronome inbox` | `my_inbox` | mapped |  |
| `POST /v1/proposals` | `metronome proposal` | `propose_action` | mapped |  |
| `GET /v1/proposals` | `metronome proposal` | `list_proposals` | mapped |  |
| `GET /v1/proposals/{id}` | `metronome proposal` | `get_proposal` | mapped |  |
| `POST /v1/proposals/{id}/confirm` | `metronome proposal` | `confirm_proposal` | mapped |  |
| `POST /v1/proposals/{id}/decline` | `metronome proposal` | `decline_proposal` | mapped |  |
| `POST /v1/proposals/{id}/withdraw` | `metronome proposal` | `withdraw_proposal` | mapped |  |
| `GET /v1/me/settings` | `metronome settings` | `get_my_settings` | mapped |  |
| `POST /v1/me/settings/notify-slack` | `metronome settings` | `set_slack_notifications` | mapped |  |
| `GET /v1/runs/{id}` | `metronome run` | `get_run` | mapped |  |
| `GET /v1/runs/{id}/history` | `metronome run` | `get_run_history` | mapped |  |
| `GET /v1/runs/{id}/brief` | `metronome next` | `get_brief` | mapped |  |
| `GET /v1/runs/{id}/skill` | `metronome run` | none | page | not a person-facing operation: the skill bundle a dispatched runner downloads for the run it holds; a person has nothing to do with the archive |
| `GET /v1/skills` | `metronome skill` | `list_skills` | mapped |  |
| `POST /v1/skills/pin` | `metronome skill` | none | cli-only | kept to the CLI: instance-operator administration of the skill registry runners execute; the operator reviews the CLI's printed diff before pinning, and an agent session must not pin or re-pin runner code |
| `POST /v1/skills/diff` | `metronome skill` | none | cli-only | kept to the CLI: instance-operator administration of the skill registry runners execute; the operator reviews the CLI's printed diff before pinning, and an agent session must not pin or re-pin runner code |
| `POST /v1/skills/verify` | `metronome skill` | none | cli-only | kept to the CLI: instance-operator administration of the skill registry runners execute; the operator reviews the CLI's printed diff before pinning, and an agent session must not pin or re-pin runner code |
| `POST /v1/runs/{id}/dispatch-tokens` | none | none | loop | requires an in-process loop (local-only route guarded by localRequest) |
| `POST /v1/remote-tasks/nudge` | none | none | hmac | public route authenticated only by an HMAC-SHA256 signature over the raw body with a shared secret from the secret store; it is neither local-only, a run-token route nor a person route, and it only asks for another coalesced status check |
| `POST /v1/runs/{id}/remote-task` | none | none | loop | requires an in-process loop (local-only route guarded by localRequest) |
| `GET /v1/runs/{id}/remote-nudge` | none | none | loop | requires an in-process loop (local-only route guarded by localRequest) |
| `GET /v1/workstreams/{name}/dispatchers/{dispatcher}/recoverable-runs` | none | none | loop | requires an in-process loop (local-only route guarded by localRequest) |
| `POST /v1/machines/{runner}/revoke` | `metronome machine revoke` | none | cli-only | kept to the CLI: instance-operator administration of trusted machine identities; revoking or restoring one changes which remote execution platform tokens the service accepts, and an agent session must not do that |
| `POST /v1/machines/{runner}/restore` | `metronome machine restore` | none | cli-only | kept to the CLI: instance-operator administration of trusted machine identities; revoking or restoring one changes which remote execution platform tokens the service accepts, and an agent session must not do that |
| `POST /v1/tick` | `metronome tick` | none | cli-only | kept to the CLI: an instance-operator maintenance trigger that expires leases and asks now; the server already ticks on its --tick schedule, and agent sessions are kept from forcing it |
| `POST /v1/backlog/sync` | `metronome backlog sync` | none | cli-only | kept to the CLI: a bulk import that reads a backlog file from the local disk; stored sources and the intake command keep the backlog in step |
| `POST /v1/backlog/intake` | `metronome intake` | none | page | not a person-facing operation: the intake command posts the output of a source command it runs; named intake and watcher findings require an in-process source, and an external monitor pushes watcher findings through POST /v1/workstreams/{name}/sources/{source}/findings instead |
| `POST /v1/workstreams/{name}/sources/{source}/findings` | none | none | page | not a person-facing operation: machine-facing watcher intake: an external monitor pushes findings into a named watcher source with a machine identity holding the push_findings grant for that workstream and source; person and run tokens are refused |
| `GET /v1/items/{id}/rank-brief` | `metronome backlog rank` | none | page | not a person-facing operation: the brief backlog rank --by rule|runner hands to a prioritizer command it runs |
| `POST /v1/items/{id}/rank` | `metronome backlog rank` | `rank_item` | mapped |  |
| `POST /v1/items/{id}/rank/confirm` | `metronome backlog confirm-rank` | `confirm_rank` | mapped |  |
| `POST /v1/items/{id}/findings/{finding}/reaction` | `metronome backlog react` | `react_to_finding` | mapped |  |
| `POST /v1/plan/start` | `metronome plan start` | `start_plan` | mapped |  |
| `POST /v1/items/{id}/assign` | `metronome assign` | `assign_runner` | mapped |  |
| `GET /v1/handoffs/preview` | `metronome handoff` | `hand_off` | mapped |  |
| `GET /v1/handoffs/{id}/take-back/preview` | `metronome handoff take-back preview` | `preview_take_back_handoff` | mapped |  |
| `POST /v1/handoffs` | `metronome handoff` | `hand_off` | mapped |  |
| `POST /v1/handoffs/{id}/take-back` | `metronome handoff` | `take_back_handoff` | mapped |  |
| `POST /v1/items/{id}/owner` | `metronome owner` | `change_owner` | mapped |  |
| `POST /v1/items/{id}/unassign` | `metronome unassign` | `unassign_runner` | mapped |  |
| `POST /v1/items/{id}/plan/propose` | `metronome plan propose` | `propose_item_plan` | mapped |  |
| `POST /v1/items/{id}/plan/approve` | `metronome plan approve` | `approve_plan` | mapped |  |
| `POST /v1/items/{id}/plan/send-back` | `metronome plan send-back` | `send_back_plan` | mapped |  |
| `POST /v1/items/{id}/plan/decide` | `metronome plan decide` | `decide_plan` | mapped |  |
| `POST /v1/items/{id}/plan/drop` | `metronome plan drop` | `drop_plan` | mapped |  |
| `POST /v1/items/{id}/plan/lift` | `metronome plan lift` | `lift_plan_hold` | mapped |  |
| `POST /v1/items/{id}/release-done` | `metronome release-done` | `finish_release` | mapped |  |
| `POST /v1/items/{id}/release-fix` | `metronome release fix` | `fix_forward_release` | mapped |  |
| `POST /v1/items/{id}/outcome-link` | `metronome outcome record` | `record_outcome_link` | mapped |  |
| `POST /v1/items/{id}/deploy-fix` | `metronome deploy fix` | `fix_deploy` | mapped |  |
| `POST /v1/flags` | `metronome ask` | `ask_question` | mapped |  |
| `POST /v1/flags/{id}/resolve` | `metronome answer` | `answer_ask` | mapped |  |
| `POST /v1/flags/{id}/recommendation` | `metronome recommend` | `attach_recommendation` | mapped |  |
| `POST /v1/flags/{id}/accept-recommendation` | `metronome accept-recommendation` | `accept_recommendation` | mapped |  |
| `POST /v1/flags/{id}/recommendation/receipt` | none | none | page | not a person-facing operation: the board records that it displayed an ask's advisory recommendation to the signed-in viewer |
| `POST /v1/claims` | `metronome next` | `next_work` | mapped |  |
| `POST /v1/runs/{id}/heartbeat` | `metronome report` | `renew` | mapped |  |
| `POST /v1/runs/{id}/flag` | `metronome ask` | `ask_human` | mapped |  |
| `POST /v1/runs/{id}/submit` | `metronome submit` | `submit_work` | mapped |  |
| `POST /v1/runs/{id}/release` | `metronome drop` | `drop_work` | mapped |  |
| `POST /v1/github/adopt` | `metronome github adopt` | none | cli-only | kept to the CLI: records PR facts (head SHA, branch, author and title) that metronome github adopt reads from GitHub itself; an agent must not be able to supply them |
| `POST /v1/slices/{id}/auto-merge/veto` | `metronome merge veto` | `veto_auto_merge` | mapped |  |
| `POST /v1/slices/{id}/auto-merge/veto/clear` | `metronome merge veto --clear` | `clear_auto_merge_veto` | mapped |  |
| `POST /v1/items/{id}/intentional-wait` | `metronome wait` | `set_intentional_wait` | mapped |  |
| `POST /v1/items/{id}/intentional-wait/clear` | `metronome wait` | `clear_intentional_wait` | mapped |  |
| `POST /v1/slices/{id}/intentional-wait` | `metronome wait` | `set_intentional_wait` | mapped |  |
| `POST /v1/slices/{id}/intentional-wait/clear` | `metronome wait` | `clear_intentional_wait` | mapped |  |
| `POST /v1/github/auto-merge-start` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/auto-merge-result` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/auto-merge-hold-expire` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/slices/{id}/merge-hold/release` | `metronome merge-hold release` | `release_merge_hold` | mapped |  |
| `POST /v1/github/observe-prs` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/criteria/revise` | `metronome criteria revise` | `revise_criteria` | mapped |  |
| `POST /v1/criteria/evidence` | `metronome criteria evidence` | `record_criterion_evidence` | mapped |  |
| `POST /v1/github/criteria-synced` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/submitted-branch` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/review-replies` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/review-hold` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/review-hold-cleared` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/promotion-failure` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/promotion-failure-cleared` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/hold-ask` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/triage-ask` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/triage-ask-cleared` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/review-thread-reopened` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/review-reopen-ask-cleared` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/review-read` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/{event}` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |

