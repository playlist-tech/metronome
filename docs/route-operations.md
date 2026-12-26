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
- `gap-316`: a gap the planned parity work closes. The CLI column shows the command that exists today, if any;
  `none` in the MCP column means no tool yet. Each change that closes a gap deletes that route's exclusion entry.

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
| `GET /v1/board/finished` | `metronome finished` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/board/cycle-times` | `metronome cycle-times` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/board/refine-runners` | none | none | page | not a person-facing operation: board and browser feed |
| `GET /v1/events` | none | none | page | not a person-facing operation: board and browser feed: the event log feed behind the board poll, also read by the events command |
| `GET /v1/workstreams/{name}/people/suggestions` | none | none | page | not a person-facing operation: people picker data for the board |
| `GET /v1/workstreams/{name}/ready` | `metronome workstream ready` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/slices/{id}/drop` | `metronome slice drop` | `drop_slice` | mapped |  |
| `POST /v1/slices/{id}/retry` | `metronome slice retry` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/release/claims` | `metronome next --stage release` | `next_work` | mapped |  |
| `POST /v1/runs/{id}/release-report` | `metronome release report` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/deploy/claims` | `metronome deploy` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/runs/{id}/deploy-report` | `metronome deploy` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/deploy-done` | `metronome deploy record` | `record_deploy` | mapped |  |
| `POST /v1/items/{id}/feature-flag-rolled-out` | `metronome feature-flag rolled-out` | `report_feature_flag_rolled_out` | mapped |  |
| `GET /v1/items/{id}/release-history` | `metronome next --stage release` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/refine/starts` | `metronome refine start` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/refine/claims` | `metronome next --stage refine` | `next_work` | mapped |  |
| `POST /v1/runs/{id}/refine` | `metronome refine decide` | `decide_refine` | mapped |  |
| `POST /v1/items/{id}/refine-accept` | `metronome refine accept` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/refine-send-back` | `metronome refine send-back` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/refine-drop` | `metronome refine drop` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/refine-confirm-above` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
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
| `POST /v1/workstreams/{name}/repos` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/groups` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/stages` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/runs/{id}/plan-history` | `metronome next --stage plan` | `get_brief` | mapped |  |
| `GET /v1/workstreams` | `metronome workstream list` | `list_work` | mapped |  |
| `POST /v1/repos/rename` | `metronome repo rename` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/archive` | `metronome workstream archive` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/unarchive` | `metronome workstream archive` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/sources/{loop}/adopt` | `metronome source adopt` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/workstreams/{name}/owners` | `metronome workstream owners` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/owners/add` | `metronome workstream owners` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/owners/remove` | `metronome workstream owners` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/workstreams/{name}/members` | `metronome workstream members` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/members/remove` | `metronome workstream members` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/members/add` | `metronome workstream members` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/workstreams/{name}/collaborators` | `metronome workstream collaborators` | `list_collaborators` | mapped |  |
| `POST /v1/workstreams/{name}/collaborators/add` | `metronome workstream collaborators` | `add_collaborator` | mapped |  |
| `POST /v1/workstreams/{name}/collaborators/remove` | `metronome workstream collaborators` | `remove_collaborator` | mapped |  |
| `GET /v1/workstreams/{name}/access` | `metronome workstream access` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/access/request` | `metronome workstream access` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/access/{id}/approve` | `metronome workstream access` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/access/{id}/decline` | `metronome workstream access` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/access/{id}/withdraw` | `metronome workstream access` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/workstreams/{name}/sources` | `metronome source` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/sources` | `metronome source` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/sources/{loop}` | `metronome source` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/sources/{loop}/remove` | `metronome source` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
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
| `POST /v1/workstreams/{name}/dispatchers/{loop}/skill-preview` | `metronome dispatcher` | `set_dispatcher` | mapped |  |
| `GET /v1/workstreams/{name}/dispatchers/{loop}/status` | `metronome dispatcher` | `dispatcher_status` | mapped |  |
| `POST /v1/workstreams/{name}/rules` | `metronome rule` | `add_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/remove` | `metronome rule` | `remove_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/share` | `metronome rule` | `share_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/unshare` | `metronome rule` | `unshare_rule` | mapped |  |
| `POST /v1/workstreams/{name}/rules/{id}/copy` | `metronome rule` | `copy_rule` | mapped |  |
| `GET /v1/workstreams/{name}/rules` | `metronome rule` | `list_rules` | mapped |  |
| `GET /v1/workstreams/{name}/publishers/{publisher}/batch` | `metronome publish` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/workstreams/{name}/sources/{loop}/publisher/batch` | none | none | loop | requires an in-process loop (source publisher guarded by localRequest) |
| `POST /v1/workstreams/{name}/publishers/{publisher}/advance` | `metronome publish` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/sources/{loop}/publisher/advance` | none | none | loop | requires an in-process loop (source publisher guarded by localRequest) |
| `GET /v1/team-notify/state` | none | none | loop | requires an in-process loop (team-notify loop guarded by localRequest) |
| `GET /v1/team-notify/unroutable` | `metronome board` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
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
| `POST /v1/workstreams` | `metronome workstream create` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/limits` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/inherit` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/adopt-label` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/run-as` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/owner-on-claim` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/plan-auto-start` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/rank-confirm-above` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/notify` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/flow-health` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/branch-check` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/merge` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/plan-gate` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/feature_flag` | none | none | gap-316 | #316 slice: needs a CLI command and an MCP tool |
| `POST /v1/workstreams/{name}/release` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/workstreams/{name}/review` | `metronome workstream set` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/inbox/{owner}` | `metronome inbox` | `my_inbox` | mapped |  |
| `POST /v1/proposals` | `metronome proposal` | `propose_action` | mapped |  |
| `GET /v1/proposals` | `metronome proposal` | `list_proposals` | mapped |  |
| `GET /v1/proposals/{id}` | `metronome proposal` | `get_proposal` | mapped |  |
| `POST /v1/proposals/{id}/confirm` | `metronome proposal` | `confirm_proposal` | mapped |  |
| `POST /v1/proposals/{id}/decline` | `metronome proposal` | `decline_proposal` | mapped |  |
| `POST /v1/proposals/{id}/withdraw` | `metronome proposal` | `withdraw_proposal` | mapped |  |
| `GET /v1/me/settings` | `metronome settings` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/me/settings/notify-slack` | `metronome settings` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/runs/{id}` | `metronome run` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/runs/{id}/history` | `metronome run` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/runs/{id}/brief` | `metronome next` | `get_brief` | mapped |  |
| `GET /v1/runs/{id}/skill` | `metronome run` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/skills` | `metronome skill` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/skills/pin` | `metronome skill` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/skills/diff` | `metronome skill` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/skills/verify` | `metronome skill` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/runs/{id}/dispatch-tokens` | none | none | loop | requires an in-process loop (local-only route guarded by localRequest) |
| `POST /v1/runs/{id}/remote-task` | none | none | loop | requires an in-process loop (local-only route guarded by localRequest) |
| `GET /v1/workstreams/{name}/dispatchers/{dispatcher}/recoverable-runs` | none | none | loop | requires an in-process loop (local-only route guarded by localRequest) |
| `POST /v1/tick` | `metronome tick` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/backlog/sync` | `metronome backlog` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/backlog/intake` | `metronome intake` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `GET /v1/items/{id}/rank-brief` | `metronome backlog` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/rank` | `metronome backlog` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/rank/confirm` | `metronome backlog` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/findings/{finding}/reaction` | `metronome backlog` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/plan/start` | `metronome plan start` | `start_plan` | mapped |  |
| `POST /v1/items/{id}/assign` | `metronome assign` | `assign_runner` | mapped |  |
| `GET /v1/handoffs/preview` | `metronome handoff` | `hand_off` | mapped |  |
| `GET /v1/handoffs/{id}/take-back/preview` | `metronome handoff take-back preview` | `preview_take_back_handoff` | mapped |  |
| `POST /v1/handoffs` | `metronome handoff` | `hand_off` | mapped |  |
| `POST /v1/handoffs/{id}/take-back` | `metronome handoff` | `take_back_handoff` | mapped |  |
| `POST /v1/items/{id}/owner` | `metronome owner` | `change_owner` | mapped |  |
| `POST /v1/items/{id}/unassign` | `metronome unassign` | `unassign_runner` | mapped |  |
| `POST /v1/items/{id}/plan/propose` | `metronome plan propose` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/plan/approve` | `metronome plan approve` | `approve_plan` | mapped |  |
| `POST /v1/items/{id}/plan/send-back` | `metronome plan send-back` | `send_back_plan` | mapped |  |
| `POST /v1/items/{id}/plan/decide` | `metronome plan decide` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/plan/drop` | `metronome plan drop` | `drop_plan` | mapped |  |
| `POST /v1/items/{id}/plan/lift` | `metronome plan lift` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/release-done` | `metronome release-done` | `finish_release` | mapped |  |
| `POST /v1/items/{id}/release-fix` | `metronome release fix` | `fix_forward_release` | mapped |  |
| `POST /v1/items/{id}/deploy-fix` | `metronome deploy fix` | `fix_deploy` | mapped |  |
| `POST /v1/flags` | `metronome ask` | `ask_question` | mapped |  |
| `POST /v1/flags/{id}/resolve` | `metronome answer` | `answer_ask` | mapped |  |
| `POST /v1/claims` | `metronome next` | `next_work` | mapped |  |
| `POST /v1/runs/{id}/heartbeat` | `metronome report` | `renew` | mapped |  |
| `POST /v1/runs/{id}/flag` | `metronome ask` | `ask_human` | mapped |  |
| `POST /v1/runs/{id}/submit` | `metronome submit` | `submit_work` | mapped |  |
| `POST /v1/runs/{id}/release` | `metronome drop` | `drop_work` | mapped |  |
| `POST /v1/github/adopt` | `metronome github adopt` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/slices/{id}/auto-merge/veto` | `metronome merge` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/slices/{id}/auto-merge/veto/clear` | `metronome merge` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/items/{id}/intentional-wait` | `metronome wait` | `set_intentional_wait` | mapped |  |
| `POST /v1/items/{id}/intentional-wait/clear` | `metronome wait` | `clear_intentional_wait` | mapped |  |
| `POST /v1/slices/{id}/intentional-wait` | `metronome wait` | `set_intentional_wait` | mapped |  |
| `POST /v1/slices/{id}/intentional-wait/clear` | `metronome wait` | `clear_intentional_wait` | mapped |  |
| `POST /v1/github/auto-merge-start` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/auto-merge-result` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/auto-merge-hold-expire` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/slices/{id}/merge-hold/release` | `metronome merge-hold` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/github/observe-prs` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/criteria/revise` | `metronome criteria` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
| `POST /v1/criteria/evidence` | `metronome criteria` | none | gap-316 | #316 slice: has a CLI command, needs an MCP tool or a deliberate CLI-only reason |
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
| `POST /v1/github/review-read` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
| `POST /v1/github/{event}` | none | none | poller | GitHub poller fact recorder: an agent must not be able to claim a merge, a green head or any PR fact the poller observes; gated by CheckGitHubWrite or the github permission |
