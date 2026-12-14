# cg-677cbc6d — AI reviewer check runs count as a head review (readiness only)

Repository: `playlist-tech/metronome` (public upstream Go engine), base `main`. Task AB#1605287. The requester merges.

## Ask

When `review.required_ai_reviewers` is set, the merge hold and merge start only once each required AI reviewer
has a GitHub *review* on the head commit (`humanReviewReadiness` / `qualifyingAIReview` in
`internal/github/human_review.go`, also reached from `internal/github/poll_auto_merge.go`,
`internal/github/auto_merge_approval.go` and `internal/github/merge_pr.go`). Some AI reviewers that hand a PR to a
human with no inline findings only edit a verdict comment and complete a check run, without submitting a review, so
the poller keeps reporting `waiting for REVIEWER to review the current head` forever.

Add a generic, opt-in, off-by-default workstream review setting `review.ai_reviewer_check_runs` (bool, on|off). When
on, a completed `success`/`neutral` check run on the head commit posted by the GitHub App whose slug equals the
required reviewer's login or one of its `ai_reviewer_aliases` counts as that reviewer's review of the head, for
readiness only. It never approves, never settles findings or threads, and never matches by check name or the
`github-actions` app. With the setting off, events, replay and behaviour stay identical.

No questions were asked; answers: none.

## Assumptions

- AS1 Name: `review.ai_reviewer_check_runs` (JSON `ai_reviewer_check_runs`, CLI `--ai-reviewer-check-runs on|off`),
  next to the existing `review.ai_reviewer_aliases`. Modelled exactly on the bool setting
  `review.approval_covers_bot_summaries` (`omitempty` bool in `ReviewSettings`, `*bool` in `PartialReviewSettings`,
  `scalarSetting` registry entry), so an off setting is absent from `workstream_review_set` event JSON and old logs
  replay unchanged.
- AS2 App slug comparison uses `flow.NormalizeBotLogin` on both sides (lowercase, trim, strip `[bot]`), and the
  candidate logins come from `settings.RequiredAIReviewerLogins(reviewer)` (reviewer plus aliases), the same set
  `qualifyingAIReview` uses today.
- AS3 The slug is read only when needed so the off path issues the same GraphQL query text as today: `Snapshot`
  gains a request flag (for example `CheckRunApps bool`, set from the workstream setting by callers exactly where
  `snap.ApprovalChecks` is set today) and `GH.RequiredChecks` / `GH.manualMergeChecks` select a query that adds
  `slug` to `checkSuite{app{...}}` when the flag is set. The builder may instead always fetch `slug` if it shows that
  off-path behaviour and existing query-matching tests stay identical; either way record the choice in the PR
  Decisions.
- AS4 The head check runs needed for this are kept on the `Snapshot` by `applyRequiredChecks` (for example
  `HeadCheckRuns []CheckRunEvidence{Commit, AppSlug, Status, Conclusion, CompletedAt}`), taken from every observed
  `CheckRun` node before any required/approval-check filtering. `parseRequiredChecks` already rejects a response
  whose commit is not the snapshot head; the evidence still carries its commit SHA and readiness compares it to
  `snap.HeadSHA`, so evidence from an older head never counts.
- AS5 Because the check run counts as the reviewer's review "wherever `qualifyingAIReview` decides readiness", it
  also satisfies the existing delegate-approval pre-gate (`approvalPolicy.requiredReviewReady`) and the
  `merge_pr` required-AI-reviewer gate. The delegate or human still has to approve; `CanApprove`, approval kinds,
  `PR.Approvals`, approval cover (`ApprovalCoversBotSummaries` in `internal/github/reconcile.go`), verdict
  blockers and thread handling do not see check runs.
- AS6 Toggling the setting is added to `reviewAskSettingsChanged` in `internal/flow/human_review.go`, so changing it
  closes open review asks the same way changing `ai_reviewer_aliases` does.
- AS7 `MergeTarget` gains a bool for the setting (populated in `poll_auto_merge.go` and
  `internal/cli/mcp_merge.go`, compared in `sameMergeTarget`) so `merge_pr` evaluates the same rule.
- AS8 `workstream list` shows `ai-reviewer-check-runs:on` in its triggers column when on, like
  `approval-covers-bot-summaries:on` (`internal/cli/cli.go` ~3001).
- AS9 Who may set it: workstream owners and instance operators, through the existing `workstream set` /
  `POST /v1/workstreams/{name}/review` path, which already enforces that; run tokens cannot. No new authorization
  code.

## playlist-tech/metronome — the change

Files (all exist on `main` unless marked new):

- `internal/flow/review.go` — `ReviewSettings.AIReviewerCheckRuns bool \`json:"ai_reviewer_check_runs,omitempty"\``;
  `PartialReviewSettings.AIReviewerCheckRuns *bool \`json:"ai_reviewer_check_runs,omitempty"\``; apply it in
  `PartialReviewSettings` merge next to `ApprovalCoversBotSummaries` (review.go ~594).
- `internal/flow/settings.go` — add `scalarSetting("review.ai_reviewer_check_runs", ...)` to `reviewFields`
  (only this entry), which gives `--inherit review.ai_reviewer_check_runs`.
- `internal/flow/human_review.go` — `reviewAskSettingsChanged` also compares the new bool (AS6).
- `internal/instance/config.go` — `reviewWire.AIReviewerCheckRuns *bool \`json:"ai_reviewer_check_runs"\`` mapped
  into `PartialReviewSettings` (instance file).
- `internal/cli/cli.go` — usage line `workstream set NAME --ai-reviewer-check-runs on|off`, flag parse like
  `approval-covers-bot-summaries` (cli.go ~2660, ~2877), error `ai-reviewer-check-runs must be on or off`, and the
  list trigger (AS8).
- `internal/api/server.go` — no code change expected: `POST /v1/workstreams/{name}/review` decodes
  `flow.PartialReviewSettings` (server.go:652), so the field flows through; covered by a test.
- `internal/github/required_checks.go` — read the app slug via the existing check-runs query
  (`requiredChecksPrefix`/`mergeChecksQuery`, `requiredCheckNode.CheckSuite.App`), carry it in `checkObs`, and keep
  head check-run evidence on the snapshot in `applyRequiredChecks` (AS3, AS4).
- `internal/github/snapshot.go` — new `Snapshot` fields (AS3, AS4).
- `internal/github/human_review.go` — one helper, for example
  `requiredAIReviewAt(settings, snap, activity, reviewer) (time.Time, bool)`, used by `humanReviewReadiness`
  (the `waiting for %s to review the current head` loop) and `humanReviewReach`. It returns a qualifying review
  (`qualifyingAIReview`, unchanged) or, only when `settings.AIReviewerCheckRuns`, a head check run with
  `Status == COMPLETED`, conclusion `SUCCESS` or `NEUTRAL`, commit `== snap.HeadSHA`, and normalised app slug in
  `settings.RequiredAIReviewerLogins(reviewer)` and not `github-actions`. In `humanReviewReach`, a counted check's
  `CompletedAt` is included like a review's `CreatedAt` (zero time → no reach, as today).
- `internal/github/poll.go` (~491), `internal/github/poll_auto_merge.go` (~57, ~350) and
  `internal/cli/team_notify.go` (~645, ~675) — set the snapshot flag from the workstream review setting where
  `ApprovalChecks` is set (AS3).
- `internal/github/merge_pr.go` — `MergeTarget` bool (AS7), `manualMergeChecks` reads the slug when set,
  `manualMergeReviews` uses the same helper for the required-AI loop (~206–214).
- `internal/cli/mcp_merge.go` — populate the `MergeTarget` bool (~82) and compare it in `sameMergeTarget` (~129).
- Tests (new files allowed, e.g. `internal/github/ai_reviewer_check_runs_test.go`,
  `internal/flow/ai_reviewer_check_runs_test.go`), following `internal/github/ai_reviewer_alias_test.go`,
  `internal/flow/ai_reviewer_alias_test.go`, `internal/instance/ai_reviewer_alias_test.go`,
  `internal/cli/ai_reviewer_alias_cli_test.go` and `internal/github/required_checks_test.go`.
- Docs: `docs/configuration.md` (review settings list next to `ai_reviewer_aliases`, ~666),
  `docs/review.md` (a short section on the new readiness signal), `docs/runners.md` (human review readiness,
  ~777, and the settings list at line 28–29), and `SPEC.md` (the required-AI-reviewer readiness text near the
  `review_ready` / delegate-gate paragraphs ~2518–2550, and the review bullet list near line 267). Each says what it
  does, that it is off by default, how to turn it off (`--ai-reviewer-check-runs off` or
  `--inherit review.ai_reviewer_check_runs`), and that a workstream owner or instance operator sets it.

Depends on: nothing. Single repository, no ordering.

Stay out of #524's files: `internal/flow/release*.go`, the release parts of `internal/flow/commands.go`, `ui/` and
the board bundle. In shared registries (`reviewFields`, CLI usage, flag sets) add only this setting's entries.

## Requirements

- R1 (playlist-tech/metronome) New review setting `review.ai_reviewer_check_runs`, default off, settable through
  the setter (`Engine.SetReviewSettings`), `--inherit review.ai_reviewer_check_runs`, CLI
  `workstream set NAME --ai-reviewer-check-runs on|off`, API `POST /v1/workstreams/{name}/review`, and the instance
  file `review.ai_reviewer_check_runs`; recorded in the `workstream_review_set` event; off is omitted from event JSON.
- R2 (playlist-tech/metronome) With the setting on, a completed `success` or `neutral` check run on the head
  commit whose app slug (normalised) equals the required reviewer's login or one of its `ai_reviewer_aliases`
  satisfies that reviewer's head review in `humanReviewReadiness` (and so in `HumanReviewReadiness`,
  `SliceHumanReviewReadiness`, `EvaluateHumanReview`, the auto-merge live readiness and `merge_pr`).
- R3 (playlist-tech/metronome) Matching is by app slug only, never check name; check runs from the
  `github-actions` app never count; pending checks, other conclusions, and check runs on another commit never
  count.
- R4 (playlist-tech/metronome) `humanReviewReach` uses a counted check run's `completedAt` as that reviewer's
  review time.
- R5 (playlist-tech/metronome) A check run is never an approval: `CanApprove`, approval kinds, recorded approvals,
  approval cover and thread/finding handling are unchanged; unresolved threads opened by a required reviewer still
  block readiness; without a qualifying approval the slice is not approved or merged.
- R6 (playlist-tech/metronome) With the setting off, readiness still waits for a review, events are byte-identical
  and replaying an existing log produces identical state.
- R7 (playlist-tech/metronome) The app slug is read through the existing check-runs GraphQL query in
  `internal/github/required_checks.go`.
- R8 (playlist-tech/metronome) Docs: `docs/configuration.md`, `docs/review.md`, `docs/runners.md` and `SPEC.md`
  describe the setting, its default, how to turn it off, and that a workstream owner or operator sets it; wording
  is generic (no organisation or product names).
- R9 (playlist-tech/metronome) PR constraints: draft PR from `code-generator/cg-677cbc6d-metronome` to `main`,
  left draft; body from `.github/PULL_REQUEST_TEMPLATE.md` with `AB#1605287`, heading exactly `## Security Impact`,
  "The security impact is documented below" ticked with the impact (a new readiness signal bound to the GitHub App
  identity via its slug) described under the heading; any "user confirms at review" line under the heading, not in
  it; no Slack links; fewer than 1000 non-generated changed lines (aim a few hundred), measured before the first
  push; no changes to #524's files.

## Acceptance checks

Level 1 = toolchain (`go` in the checkout); level 2 = CI mirror (the `ci.yml` test job commands). Each new test
must fail with the production change reverted.

- A1 (R2, R6; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/off_still_waiting'` — setting
  off, matching app check run `neutral` on head, no review → `NotReady` with reason
  `waiting for <reviewer> to review the current head`. Pass.
- A2 (R2; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/on_matching_app_neutral'` — on,
  app slug == reviewer, `COMPLETED`/`NEUTRAL` on head → `Ready`. Pass. (Also a `SUCCESS` case.)
- A3 (R2; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/alias_app'` — on, slug is an
  `ai_reviewer_aliases` login (given with `[bot]`/mixed case to exercise normalisation) → `Ready`. Pass.
- A4 (R3; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/wrong_app'` — on, check run
  named like the reviewer but from another app slug → `NotReady`. Pass.
- A5 (R3; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/github_actions_app'` — on,
  `github-actions` app (also when `github-actions` is configured as the reviewer login) → `NotReady`. Pass.
- A6 (R3; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/(pending|failure)'` — on,
  matching app with `IN_PROGRESS` and with `FAILURE` → `NotReady`. Pass.
- A7 (R3; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/older_head'` — on, matching app
  `SUCCESS` evidence whose commit is not `snap.HeadSHA` → `NotReady`. Pass.
- A8 (R4; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/reach_uses_completed_at'` — on,
  `EvaluateHumanReview` (or `humanReviewReach`) `ReachAt` equals the check run's `CompletedAt` when it is later than
  `ChecksGreenAt` and thread comments. Pass.
- A9 (R5; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns/approval_still_required'` — on,
  ready via check run, no approval: no `approved` action/verdict and no approvals recorded; with an unresolved
  thread opened by the required reviewer → `NotReady` (`a required reviewer's thread is unresolved`). Pass.
- A10 (R7; metronome; L1) `go test ./internal/github -run 'TestRequiredChecks.*AppSlug|TestAIReviewerCheckRuns/parse'`
  — `parseRequiredChecks` / `applyRequiredChecks` carry `checkSuite.app.slug`, conclusion, status and
  `completedAt` onto the snapshot; the off query text equals today's `requiredChecksQuery` (or AS3 alternative
  documented). Pass.
- A11 (R2, R5; metronome; L1) `go test ./internal/github -run 'TestAIReviewerCheckRuns.*Merge'` — `merge_pr`
  (`manualMergeReviews`) passes the required-AI gate with a matching check run when the target's flag is on, and
  still refuses with `waiting for <reviewer> to review the current head` when off. Pass.
- A12 (R1; metronome; L1) `go test ./internal/flow -run 'TestAIReviewerCheckRuns'` — set on via
  `SetReviewSettings`, `--inherit` clears the override, event JSON contains `"ai_reviewer_check_runs":true` when on
  and no such key when off; toggling closes open review asks (AS6). Pass.
- A13 (R6; metronome; L1) `go test ./internal/flow -run 'TestAIReviewerCheckRuns.*Replay'` — a log recorded without
  the setting replays to identical state and re-encodes byte-identical `workstream_review_set` events. Pass.
- A14 (R1; metronome; L1) `go test ./internal/cli -run 'TestAIReviewerCheckRuns'` — `workstream set NAME
  --ai-reviewer-check-runs on|off` posts `{"ai_reviewer_check_runs":true|false}` to
  `/v1/workstreams/NAME/review`; an invalid value fails with `ai-reviewer-check-runs must be on or off`. Pass.
- A15 (R1; metronome; L1) `go test ./internal/instance ./internal/api -run 'AIReviewerCheckRuns'` — the instance
  file key `review.ai_reviewer_check_runs` is accepted and applied; the API review endpoint accepts the field. Pass.
- A16 (R1–R8; metronome; L2) `test -z "$(gofmt -l .)" && go build ./... && go vet ./... && go test -race ./...`
  (the `ci.yml` `test` job). All pass; CI on the PR green.
- A17 (R8; metronome; L1) `grep -n "ai_reviewer_check_runs" SPEC.md docs/configuration.md docs/review.md
  docs/runners.md` — each file matches, and the configuration text mentions `--ai-reviewer-check-runs off` and
  `--inherit review.ai_reviewer_check_runs`. Pass.
- A18 (R9; metronome; L1) `git diff --stat origin/main...HEAD -- . ':!**/*_test.go'` plus tests — total changed
  non-generated lines < 1000; `git diff --name-only origin/main...HEAD` lists none of `internal/flow/release*.go`,
  `ui/`; the PR is a draft with base `main`, body contains `AB#1605287` and a line exactly `## Security Impact`, no
  `slack.com` links. Pass.

## Out of scope

- Treating check runs as approvals, approval kinds, approval cover, verdict blockers or settling threads/findings.
- Matching check runs by name, or any per-organisation or per-reviewer hardcoding.
- Reading verdict comments.
- Anything in #524's files (`internal/flow/release*.go`, release parts of `internal/flow/commands.go`, `ui/`, the
  board bundle) and the web board display of the new setting.
- Marking the PR ready for review.
