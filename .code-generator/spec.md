# Spec — code request cg-0aec2ad0

Repository: `playlist-tech/metronome` (only repository). Base: `main` at `32f06e5`. Work item: AB#1606145.
Builder branch: `code-generator/cg-0aec2ad0-metronome`. The pull request is opened as a **draft**; the requester reviews it, marks it ready, and merges it.

## Ask

With `review.promote_drafts: checks_green`, the poller skips a draft it decides not to promote and leaves no record. `promoteDraft` (`internal/github/draft_promotion.go:87`) returns without a record whenever `draftPromotionEligible` (`internal/github/draft_promotion.go:58`) is false, and `promotion_failures` records only a promotion that was tried and failed. A slice that has been a green draft for days (all checks green, recorded head equal to live head, no convert-to-draft event, slice `pr_open` with no run, workstream `promotion_failures: record`) has no events and nothing in `metronome status`.

Required outcome (from the requester):
1. With `promote_drafts: checks_green` and `promotion_failures` set to `record` or `ask`, record the reason whenever the poller does not attempt a promotion for a slice that is `pr_open` on an open draft PR. Name the specific condition that held it (head mismatch, checks not recorded or not green on the live head, a run in flight, adopted, a review/merge/auto-merge hold, ask or veto, an open triage ask, an amend hold, open ask IDs). Also cover any early return in the poller's per-slice follow path that skips `promoteDraft` for such a slice; map those paths first and list them in the PR body.
2. The reason shows in `metronome status S` and the board JSON. An event is emitted the first time and again only when the reason changes, and the record clears when promotion is attempted or the slice no longer qualifies. Reuse the `promotion_failure` record or add a sibling record; say why in the PR body.
3. `ask` mode raises its owner ask only for failed attempts, as now. A held reason raises no ask.
4. With `promotion_failures: off`, behaviour and serialized events are unchanged, and the existing testdata goldens stay byte-identical. **Stop and report if a golden would change.** Any new event is forward-only, with a note in `docs/operations.md` in that file's style.
5. Docs: the `promotion_failures` entry in `docs/configuration.md`, plus `SPEC.md` where the record or events are described. State what is true, with no history.

Tests, failing first, drive the poller through its public interface (`github.Poller.Once`). For each held condition covered, assert the reason a user reads back from status. One case for a slice shaped like the reported one (draft, green, nothing obviously wrong) shows which reason it gets. Replay stays identical.

Process constraints from the requester: measure the diff before the first push; if it is over ~400 non-generated lines, **do not push** — propose a split (for example, record and status first, `workstream ready` later) and stop. Tick exactly one Security Impact option. No Slack links in the PR. Report the PR, head, all 7 CI jobs and the line count.

Answers: none (no questions were asked).

## Assumptions

- AS1. A **sibling record** is added rather than a new path on `promotion_failure`. Reason: `promotion_failure` drives the `ask` mode (`tickPromotionFailures` in `internal/flow/promotion_failure.go` raises a `promotion` ask once a record is old enough with checks green, and `PromotionAskQuestion` says "has failed"); `RecordPromotionFailure` accepts only paths `history`/`mark`; and `draftPromotionWaitsOnChecks` deliberately keeps a failure record while only checks are pending. Putting a held reason in the same slot would either replace a real failure (closing its ask and resetting `since`) or need special cases in the tick and the ask. A separate record keeps requirement 3 and the off-mode behaviour true by construction. The builder may reverse this only with evidence that reuse is cleaner, and must say why in the PR body.
- AS2. Names (builder may adjust spelling but must keep them consistent across code and docs): slice fields `promotion_hold` (`*flow.PromotionHold` with `repo`, `number`, `head`, `reason`, `since`) and `promotion_hold_gen`; events `promotion_hold_recorded` and `promotion_hold_cleared`; API routes `POST /v1/github/promotion-hold` and `POST /v1/github/promotion-hold-cleared`, both under the `github` permission like the existing promotion-failure routes in `internal/api/server.go:902-906`.
- AS3. A reason is a fixed phrase per condition (exported constants in `internal/flow`), optionally followed by stable detail (for example the live check state, or the open ask IDs). The first matching condition in `draftPromotionEligible`'s order is reported, so one slice has one reason at a time. Dedup is the same as for failures: no new event while the record's repo, number, head and reason are unchanged; `since` is kept across a reason change on the same PR and head (as `RecordPromotionFailure` does for a failure).
- AS4. Follow-path early returns in `Poller.follow` (`internal/github/poll.go:328`) that happen because a read or write failed (`res.Errors` / `res.repoError`) already surface as poll errors and record no hold: an API write in that state is not reliable, and the slice may not be known to be on an open draft. The builder lists every such path in the PR body with its line and why it records nothing. Non-error paths that skip `promoteDraft` or an attempt inside it for a qualifying slice do record a reason; at least: the per-poll/once-per-head tracker refusal in `DraftPromotionTracker.begin` (`internal/github/draft_promotion.go:25`) and the `held != nil` (held `ready-for-review`) branch at `internal/github/poll.go:635` if it is reachable for a draft (the builder states whether it is).
- AS5. A held reason clears (`promotion_hold_cleared`, with a clear reason from a closed list like `promotionFailureClearReasons`) when: a promotion attempt starts (the tracker admits it and `DraftHistory` is called); the PR is no longer an open draft at the recorded number/head (not draft, closed, merged, missing, new head); the slice leaves `pr_open`; `promote_drafts` is not `checks_green`; or `promotion_failures` becomes `off` (both on the settings change, mirroring `clearWorkstreamPromotionFailures`, and in the tick, mirroring `tickPromotionFailures`).
- AS6. `metronome status S` prints one line next to the existing promotion-failure line in `internal/cli/criteria.go:209`, in the form `<slice>: draft promotion held since <RFC3339>: <reason> (<repo>#<n>)`, redacted the same way. The board JSON shows it because `api.Board` serializes `flow.Slice`; the field is `omitempty` so no existing JSON changes.
- AS7. `workstream ready` (`internal/cli/readiness.go:17`) is out of scope; the requester named it as a later split.
- AS8. Repository renames: the new record's `repo` is visited in `internal/flow/rename.go` like `PromotionFailure` (around line 268).
- AS9. The PR body may mention AB#1606145 because the requester asked for it; otherwise it follows AGENTS.md "Keep it generic" (no private names, no Slack links), uses `.github/PULL_REQUEST_TEMPLATE.md` with all headings, and ticks "No security impact" unless the builder finds otherwise (new routes reuse the existing `github` permission).

## Change — playlist-tech/metronome

Depends on: nothing.

Files it touches (expected):
- `internal/flow/promotion_failure.go` (or a new `internal/flow/promotion_hold.go`, created by this change): `PromotionHold`, request types with `RequestID()` via `holdRequestID`, `Engine.RecordPromotionHold` / `Engine.ClearPromotionHold`, reason/clear-reason constants, apply function, tick and settings-change clears.
- `internal/flow/state.go`: slice fields next to `PromotionFailure` (`state.go:410-411`).
- `internal/flow/events.go`: apply cases next to `EvPromotionFailureRecorded` (`events.go:511`).
- `internal/flow/commands.go`: tick call next to `d.tickPromotionFailures()` (`commands.go:2899`).
- `internal/flow/review.go`: clear on `off` next to `clearWorkstreamPromotionFailures` (`review.go:851-852`).
- `internal/flow/rename.go`: visit the new repo field.
- `internal/api/server.go`: two routes next to `:902-906`.
- `internal/github/draft_promotion.go`: `promoteDraft` computes a held reason when not eligible (and on tracker refusal) and records/clears it when the mode is `record`/`ask`; `endPromotionFailure`-like clearing for the hold.
- `internal/github/poll.go`: only if a non-error early return needs a reason (AS4).
- `internal/cli/criteria.go`: status line.
- Tests: `internal/github/draft_promotion_test.go` (or a new `internal/github/promotion_hold_test.go`), `internal/flow/promotion_failure_test.go` (or a new `internal/flow/promotion_hold_test.go`), a replay test, and a status test in `internal/cli` or `internal/clitest`.
- Docs: `docs/configuration.md` (`promotion_failures` entry, lines ~750-764), `SPEC.md` (the draft-promotion paragraph at line 1994), `docs/operations.md` (forward-only note next to the promotion-failure notes at lines ~184-204).

## Order between repositories

Single repository; no ordering.

## Requirements

- R1 (playlist-tech/metronome): With `promote_drafts: checks_green` and `promotion_failures` in {`record`, `ask`}, when the poller does not attempt a promotion for a slice that is `pr_open` and whose recorded PR is an open draft, the slice carries a held-reason record naming the first condition that held it. Conditions covered, each with a distinct reason: recorded head differs from live head; checks not recorded at the recorded head; recorded checks not green; live checks not green on the head (naming the live state); run in flight; adopted; review-entry hold; merge ask; merge hold; auto-merge hold; auto-merge veto; open triage ask; amend hold; open review ask IDs (naming them); tracker refusal (already attempted this poll or already promoted at this head and version) per AS4.
- R2 (playlist-tech/metronome): The early returns in `Poller.follow` and `promoteDraft` that skip a promotion attempt for such a slice are mapped; each non-error path records a reason (R1); each error path is listed with why it records nothing (AS4). The list is in the PR body.
- R3 (playlist-tech/metronome): The record shows in `metronome status S` (line per AS6) and in the board JSON (`GET /v1/board`, slice field `promotion_hold`).
- R4 (playlist-tech/metronome): `promotion_hold_recorded` is emitted the first time and again only when the reason (or PR/head) changes; repeated polls with the same reason emit nothing. `promotion_hold_cleared` is emitted when a promotion attempt starts or the slice no longer qualifies (AS5).
- R5 (playlist-tech/metronome): In `ask` mode a held reason raises no ask; the `promotion` ask is raised only for a recorded failure, exactly as today.
- R6 (playlist-tech/metronome): With `promotion_failures: off` (and with `promote_drafts` off), behaviour and serialized events are unchanged; no new event is written; every existing file under any `testdata/` directory is byte-identical (`git diff --stat origin/main -- '**/testdata/**'` is empty). If any golden would change, the builder stops without pushing and reports it.
- R7 (playlist-tech/metronome): Replaying the event log reproduces the same state including the new record (replay identical).
- R8 (playlist-tech/metronome): `docs/operations.md` names the new event types with a forward-only upgrade/rollback note in that file's style (so `internal/flow/operations_doc_coverage_test.go` passes); `docs/configuration.md`'s `promotion_failures` entry and `SPEC.md`'s draft-promotion paragraph describe the held record and its events as current behaviour, with no history.
- R9 (playlist-tech/metronome): Tests are written failing first and drive the poller through `github.Poller.Once`; one test per covered condition asserts the reason read back from status; one test for a slice shaped like the reported case (draft, live and recorded checks green, recorded head = live head, no convert-to-draft, `pr_open`, no run, `promotion_failures: record`) shows the reason it gets.
- R10 (playlist-tech/metronome): Before the first push the builder measures non-generated changed lines (`git diff --numstat origin/main` excluding generated files); if over ~400 it does not push and returns a split proposal. The PR is a draft, uses the PR template with every heading, ticks exactly one Security Impact option, lists the mapped paths (R2) and the reuse-vs-sibling decision (AS1) under Decisions, has no Slack links, and all 7 CI jobs (`test` ubuntu-latest, `test` macos-latest, `azure-cli`, `windows`, `postgres`, `helm`, `browser` in `.github/workflows/ci.yml`) pass.

## Acceptance checks

- A1 — R1, R9 — metronome — level 1 — `go test ./internal/github -run 'TestPromotionHold' -count=1`: a table test drives `Poller.Once` for each R1 condition and asserts the status/record reason; passes (and failed before the implementation).
- A2 — R9 — metronome — level 1 — `go test ./internal/github -run 'TestPromotionHoldGreenDraft' -count=1`: the reported-case shape gets a named reason, asserted exactly; passes.
- A3 — R2 — metronome — level 1 — `go test ./internal/github -run 'TestPromotionHold' -count=1` includes the tracker-refusal case (second attempt in the same poll, or after a successful promotion at the same head) and asserts its reason; passes. PR body lists every early return with file:line.
- A4 — R3 — metronome — level 1 — `go test ./internal/cli ./internal/clitest/... -run 'PromotionHold' -count=1`: `metronome status S` prints `S: draft promotion held since …: <reason> (acme/app#7)`; and a `GET /v1/board` assertion (in the github or api test) shows `promotion_hold.reason`; passes.
- A5 — R4 — metronome — level 1 — `go test ./internal/github ./internal/flow -run 'PromotionHold' -count=1`: three polls with the same reason yield one `promotion_hold_recorded`; a changed reason yields a second; turning checks green and eligible makes the next poll emit `promotion_hold_cleared` before the attempt; leaving `pr_open`, PR leaving draft, new head, and setting `off` each clear; passes.
- A6 — R5 — metronome — level 1 — `go test ./internal/github ./internal/flow -run 'PromotionHold.*Ask|PromotionFailure' -count=1`: in `ask` mode a held record older than `promotion_failure_ask_after` raises no `flag_raised`; existing `TestPromotionFailureAsk*` tests pass unchanged.
- A7 — R6 — metronome — level 1 — `go test ./internal/github -run 'TestPromotionFailureOffUnchanged|TestPromoteDraftOffMatchesNoPromoter|TestPromotionHoldOff' -count=1` passes, the off case asserting no `promotion_hold` event; and `git diff --stat origin/main -- '*testdata*'` prints nothing; `go test ./internal/flow ./cmd/metronome -count=1` passes.
- A8 — R7 — metronome — level 1 — `go test ./internal/flow -run 'PromotionHold.*Replay' -count=1`: state after replaying the log equals live state (record and gen); passes.
- A9 — R8 — metronome — level 1 — `go test ./internal/flow -run 'Operations' -count=1` passes (the doc-coverage test in `internal/flow/operations_doc_coverage_test.go` finds both new event types in `docs/operations.md`); manual read: `docs/configuration.md` and `SPEC.md` describe the held record without history words ("now", "previously", "used to", "new").
- A10 — R1–R9 — metronome — level 1 — `test -z "$(gofmt -l .)" && go build ./... && go vet ./... && go test ./internal/flow ./internal/api ./internal/github ./internal/instance ./internal/clitest/... ./internal/cli -count=1` (CONTRIBUTING.md "Before you push"): all pass.
- A11 — R10 — metronome — level 1 — before the first push, `git diff --numstat origin/main` summed over non-generated files is reported; if > ~400, nothing is pushed and the builder returns the split proposal.
- A12 — R10 — metronome — level 2 — GitHub Actions on the draft PR: all 7 jobs of `.github/workflows/ci.yml` (`test` ubuntu-latest, `test` macos-latest, `azure-cli`, `windows`, `postgres`, `helm`, `browser`) conclude success; PR body has every template heading, exactly one Security Impact box ticked, no `slack.com` link.

## Out of scope

- `workstream ready` reporting (`internal/cli/readiness.go`), the board UI rendering of the new field, and any change to how `promotion_failure` records, clears or asks.
- Changing which conditions make a draft eligible for promotion.
- Recording a reason when `promotion_failures` is `off` or `promote_drafts` is not `checks_green`.
- Regenerating any golden file.
