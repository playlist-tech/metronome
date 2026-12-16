# Spec — code request cg-d1d837d1

## Ask

Repository `playlist-tech/metronome` (public upstream Go engine), branch off `main` at `75c5d61`, ONE draft PR, the
requester merges. Work item AB#1606145 — make failed draft promotions visible (opt-in). This request is PART 1 OF 2:
`record` mode only.

Build to the approved spec at `.code-generator/spec.md` on branch `code-generator/cg-4db04a32`, with the requester's
corrections applied: split now; setting `review.promotion_failures` with values `off` (default) and `record` only;
`ask` refused with the usual invalid-value error; no `review.promotion_failure_ask_after` setting; keep R2, R3, R5–R9
and A1–A5, A7–A10 as written minus their ask-related parts; keep the tick's safety-net clears (setting turned off,
slice left `pr_open`, PR or head no longer matches). Out of this PR and left untouched: `AskPromotion`, the tick's ask
raising, `raiseFlag`, `internal/flow/slack_asks.go`, `internal/flow/proposals.go`, `resolveFlag`,
`internal/cli/mcp_write.go`, `internal/cli/mcp_inbox.go`, `internal/slack/asks.go`, original R4 and A6.

`promoteDraft` (`internal/github/draft_promotion.go:77`) has two failure paths — `DraftHistory` erroring
("draft promotion held: timeline unavailable: …", line 87) and `MarkReadyForReview` erroring
("draft promotion failed: …", line 95). Both only append to `res.Notes` and retry. Under `record`, each failure is
recorded on the slice (reason, redacted and capped, plus since-when); one event is emitted the first time and again
only when the reason changes; it shows in `metronome status SLICE` and the board JSON. `DraftHistory` returning true
(converted to draft) is not a failure. Promotion itself does not change. With the setting `off`, behaviour, events and
replay are byte-identical to today, pinned by a test. Tests failing first. Docs. PR body rules. Size aim ≤600
non-generated lines, stop and propose a further split if >1000. The PR is opened as a draft and its draft state is
never changed by any run.

Part 2 (later, separate request off `main` after part 1 merges, NOT this PR): `ask` mode and `ask_after`.

Answers: none (no questions were asked).

## Assumptions

1. Setting name `review.promotion_failures`, values `off` (default) and `record`. Stored in `flow.ReviewSettings`
   (`internal/flow/review.go:309`) as `PromotionFailures string json:"promotion_failures,omitempty"` and in
   `PartialReviewSettings` (`internal/flow/review.go:403`) as `PromotionFailures *string
   json:"promotion_failures,omitempty"`. Any other value, including `ask`, is refused in `PartialReviewSettings.MergeWith`
   (`internal/flow/review.go:562`, beside the `promote_drafts` switch at :573) with the existing invalid-value style,
   message `review promotion_failures must be off or record`.
2. Byte-identical off path: the built-in default is the zero value `""` (meaning `off`), so `DefaultReviewSettings()`
   (`internal/flow/review.go:331`) and every `workstream_review_set` event marshal exactly as today. The effective value is
   read through an accessor `PromotionFailureMode()` that returns `off` for `""`. Nothing is added to the
   `EvWorkstreamReviewSet` replay defaults (`internal/flow/events.go:602`).
3. CLI: `workstream set NAME --promotion-failures off|record`, and `--inherit review.promotion_failures` through the
   existing `reviewFields` registry (`internal/flow/settings.go:169`). Instance config (`internal/instance/config.go`,
   explicit wire struct at :215-252) is not wired; it is a workstream-owner setting.
4. The record keeps `Since` = the first failure time for the same PR/head; a reason change updates `Reason`, emits an
   event, and keeps `Since`. Checks going red and green again on the same head do not clear or reset the record.
5. Redaction: the reason is the `DraftPromoter` error text (for the real `GH` implementation already redacted by
   `GH.call`, `internal/github/project.go:46`), additionally passed through `githubapp.Redact`
   (`internal/githubapp/app.go:639`), whitespace-collapsed to one line and capped at 300 runes by the poller. The engine
   also applies `githubapp.Redact` and rejects (CodeInvalid) an empty reason or one over 300 runes, so redaction and the
   cap hold at the API boundary too (if `internal/flow` cannot import `internal/githubapp` without a cycle, the engine
   uses an equivalent redaction function in `internal/flow` sharing the same pattern; builder's choice, tested either way).
6. Clear reasons are a fixed set validated by `ClearPromotionFailure` (CodeInvalid otherwise), like
   `ReviewHoldClearReason` (`internal/flow/review_hold.go:263`): `promoted`, `PR is no longer a draft`,
   `PR was moved back to draft`, `draft promotion not eligible`, `PR closed`, `PR merged`, `PR not found`, `new head`,
   `slice left pr_open`, `promotion failure reporting turned off`.
7. The board UI (`ui/`) is not touched; the field appears in board JSON because `api.Board.Slices` is `[]flow.Slice`
   (`internal/api/server.go:39`) populated from `st.SliceView` (`internal/api/server.go:1181`).
8. PR #667 (in review) also edits shared registries (`internal/api/server.go` routes, `internal/api/permissions_test.go`
   github-event list, `docs/runners.md`, `SPEC.md`). Edits to those files stay minimal and local: append new entries
   next to the review-hold entries, no reordering or reformatting of the existing lists.
9. The PR body cites AB#1606145 as the requester asked; no other organisation-specific text (AGENTS.md "Keep it generic").

## Repository: playlist-tech/metronome (only repository)

Go module (`go.mod`); CI is GitHub Actions `.github/workflows/ci.yml`: `test -z "$(gofmt -l .)"` (:22),
`go vet ./...` (:23), `go test -race ./...` (:24), plus Postgres, Windows-subset, Helm and browser jobs. No CODEOWNERS.
Depends on nothing else.

### Change

**flow (engine state, events)** — new file `internal/flow/promotion_failure.go` (created by this change), modelled on
`internal/flow/review_hold.go`:
- Type `PromotionFailure{Repo, Number, Head, Path ("history"|"mark"), Reason, Since time.Time}` stored on `Slice` as
  `PromotionFailure *PromotionFailure json:"promotion_failure,omitempty"` next to `ReviewHold`
  (`internal/flow/state.go:318`). No ask ID field.
- Generation `Slice.PromotionFailureGen int json:"promotion_failure_gen,omitempty"` next to `ReviewHoldGen`
  (`internal/flow/state.go:319`), bumped in apply on every `promotion_failure_recorded` and every
  `promotion_failure_cleared`, as `applyReviewHold` (`internal/flow/review_hold.go:278`) bumps `ReviewHoldGen`. The
  engine dedupes by request ID (`Engine.executeScoped` → `requestStart`, `internal/flow/engine.go:366,392`), so the
  generation makes each state change a new request.
- Requests `RecordPromotionFailureRequest{SliceID, Repo, Number, Head, Gen, Path, Reason}` and
  `ClearPromotionFailureRequest{SliceID, Repo, Number, Head, Gen, Reason}` (`Gen` = the slice's `PromotionFailureGen`
  the poller read), each with a `RequestID()` hashing the whole request through `holdRequestID`
  (`internal/flow/review_hold.go:92`). A retried post of the same round (same Gen) or a replay is a duplicate; any
  later change (reason A→B→A, re-record after an off→on cycle, a second clear after a re-record) has a new Gen and
  therefore a new ID. A request whose Gen is not the slice's current `PromotionFailureGen` is refused with
  CodeConflict (the poller reports it as a note and retries next round with a fresh read).
- Events `EvPromotionFailureRecorded = "promotion_failure_recorded"` and
  `EvPromotionFailureCleared = "promotion_failure_cleared"`, applied from the `State.apply` switch next to
  `case EvReviewHoldRecorded, EvReviewHoldCleared:` (`internal/flow/events.go:464`).
- `Engine.RecordPromotionFailure` (requires the `github` permission like `RecordReviewHold`,
  `internal/flow/review_hold.go:125`): conflict unless the slice is `pr_open` on that repo/number/head; invalid unless
  the effective mode is `record`, Path is `history` or `mark`, and the redacted Reason is non-empty and ≤300 runes. If a
  record exists with the same PR/head and Reason, emit nothing. Otherwise emit `promotion_failure_recorded` (keeping
  `Since` from an existing record for the same PR/head, else `d.now`).
- `Engine.ClearPromotionFailure` (`github` permission): no-op if no record; conflict if PR/head differ from the record;
  invalid unless Reason is in the fixed set (Assumption 6); emits `promotion_failure_cleared` with the reason.
- Tick safety net in `(*decider).tick` (`internal/flow/commands.go:2536`, beside the `AskReply` loop at :2637-2645):
  for each slice with a record, in sorted slice-ID order, emit a clear when the effective mode is `off`
  (`promotion failure reporting turned off`), the slice is not `pr_open` (`slice left pr_open`), or its PR/head no
  longer matches the record (`new head`, or `PR not found` when the slice's PR repo/number differ). No ask is raised.
- Settings turned off: in `SetReviewSettings` (`internal/flow/review.go:727-746`) and the inherit path
  (`internal/flow/settings.go:385-387`), when the effective mode becomes `off`, clear every record in the workstream
  with an event (reason `promotion failure reporting turned off`), mirroring `closeWorkstreamReplyAsks`
  (`internal/flow/review_hold.go:228`).
- Settings field: `ReviewSettings`/`PartialReviewSettings` fields, `MergeWith` validation, accessor, and one
  `scalarSetting("review.promotion_failures", …)` entry in `reviewFields` after `review.promote_drafts`
  (`internal/flow/settings.go:171`).
- Rename inventory: visit `sl.PromotionFailure.Repo` with `repoIdentity` next to `sl.ReviewHold.Repo`
  (`internal/flow/rename.go:262-264`), and classify the new fields in `renameFieldClassification`
  (`internal/flow/rename_internal_test.go:298`) so `TestRenameTypeInventory` (`:567`) passes; extend the
  `TestRenameStructuredStateInventory` (`:50`) seed if it requires every repo-bearing field.

**api** — `internal/api/server.go`, next to the review-hold routes at :829-834: `POST /v1/github/promotion-failure` →
`eng.RecordPromotionFailure` and `POST /v1/github/promotion-failure-cleared` → `eng.ClearPromotionFailure` (both
created by this change); append `"promotion-failure", "promotion-failure-cleared"` to the github-event list in
`internal/api/permissions_test.go:128`.

**github poller** — `internal/github/draft_promotion.go`:
- `promoteDraft` keeps its notes, keys and retry behaviour unchanged. When the effective mode is `record`: on the
  `DraftHistory` error path post a record with Path `history`; on the `MarkReadyForReview` error path post a record
  with Path `mark`; on success post a clear with reason `promoted` if the slice has a record. Converted to draft
  (`DraftHistory` returns true) posts no record; if the slice has a record it posts a clear with reason
  `PR was moved back to draft`.
- When the slice has a record and promotion is not attempted because it is not eligible
  (`review.PromoteDrafts != checks_green`, or `draftPromotionEligible` false, `internal/github/draft_promotion.go:58-76`,
  e.g. a review hold, merge ask or hold, an open review or triage ask, a run in flight, adopted), post a clear with
  reason `draft promotion not eligible`. Check state alone does NOT clear: when the only failing conditions are the
  checks ones on the same head (`!sl.PR.ChecksRecorded`, `!sl.PR.ChecksGreen` or `snap.HeadChecks != ChecksSuccess`
  with `sl.PR.HeadSHA == snap.HeadSHA`), the record and its `Since` stay. Nothing clears when the attempt is skipped
  only because `DraftPromotionTracker.begin` (`internal/github/draft_promotion.go:25`) returned false.
- Beside the `endReviewHold` call at `internal/github/poll.go:567` (after `p.recordActions`, outside the
  `if ok && open` block containing the `promoteDraft` call at `internal/github/poll.go:607`, so closed, merged and
  missing PRs are seen), when the slice has a record (any mode), post a clear when the live snapshot shows the PR is
  not a draft (`PR is no longer a draft`), closed (`PR closed`), merged (`PR merged`), or has a head different from the
  record's (`new head`), mirroring `endReviewHold` (`internal/github/review_hold.go:116-163`; snapshot `nil` →
  `PR not found` via `p.Adopt` as there).
- Posting goes through `p.trackerPost` (`internal/github/poll.go`, used by `postReviewHold`) with the request's
  `RequestID()`; events go to `res.Holds` when not duplicate, as `postReviewHold`
  (`internal/github/review_hold.go:166-182`); a conflict is a note.
- With mode `off` and no record, the poller makes no new call of any kind.

**CLI** — `internal/cli/criteria.go:199-200` (status sync lines): print
`SLICE: draft promotion failing since <RFC3339>: <reason> (owner/repo#N)` through `a.redact` when the slice has a
record. `internal/cli/cli.go`: usage line beside :131 (`workstream set NAME --promotion-failures off|record`), flag
declaration beside :2751 and handling beside :3011-3012.

**Docs** — `docs/configuration.md` new paragraph after the `promote_drafts` paragraph (:715-722);
`docs/runners.md:29` settings list gets `review.promotion_failures`, and the Draft promotion section
(`docs/runners.md:1210`) gets one paragraph; `SPEC.md:1448` sentence "A failed promotion is a poll note, retried on a
later round, never twice in one round." extended with the opt-in `review.promotion_failures: record`.

### Files touched

`internal/flow/promotion_failure.go` (new), `internal/flow/promotion_failure_test.go` (new),
`internal/flow/state.go`, `internal/flow/events.go`, `internal/flow/review.go`, `internal/flow/settings.go`,
`internal/flow/commands.go` (tick only), `internal/flow/rename.go`, `internal/flow/rename_internal_test.go`,
`internal/api/server.go`, `internal/api/permissions_test.go`, `internal/github/draft_promotion.go`,
`internal/github/poll.go`, `internal/github/draft_promotion_test.go`, `internal/cli/criteria.go`,
`internal/cli/cli.go`, `internal/cli/serve_config_test.go`, `internal/cli/cli_test.go` (or a new `internal/cli/promotion_failure_test.go`),
`docs/configuration.md`, `docs/runners.md`, `SPEC.md`. Not `ui/`. Not `internal/instance/`.

### Builder notes (from spec review round 1, non-blocking)

- `internal/cli/serve_config_test.go:309` lists the settings that are not sourced from instance `defaults`; append
  `review.promotion_failures` to that list (it is not instance-config wired, so it reports `built_in`).
- R6 byte-identity is for the unset setting; an explicit `off` writes `"promotion_failures":"off"` into its own
  `workstream_review_set` event, which is expected. A7 compares event types between unset and explicit `off`.
- `RecordPromotionFailure` when the effective mode is no longer `record` (setting turned off between the poller's read
  and its post) refuses with CodeConflict, not CodeInvalid, so the poller files it as a note.
- The not-eligible clear uses the slice state the poller re-read after `endReviewHold` (or skips it when a review hold
  was cleared in the same round), so a review hold cleared earlier in the round does not clear the record.

## Order between repositories

Single repository; no ordering.

## Requirements

Numbering follows the approved spec; R4 (ask) is part 2 and absent here.

- R1 (playlist-tech/metronome): new workstream review setting `review.promotion_failures` (`off` default | `record`),
  settable with `workstream set --promotion-failures`, inheritable, reported in `sources`; `ask` and any other value
  refused with the invalid-value error. No `review.promotion_failure_ask_after` setting exists.
- R2 (playlist-tech/metronome): in `record`, either failure path records `promotion_failure` on the slice (PR, head,
  path, reason redacted and capped at 300 runes at both poller and engine, since) and emits
  `promotion_failure_recorded` once; a reason change emits again; a repeated round with the same reason emits nothing;
  a retried post or replay is a duplicate.
- R3 (playlist-tech/metronome): the record clears with a `promotion_failure_cleared` event when the PR leaves draft,
  closes, merges, gets a new head, the promotion succeeds, the PR turns out converted to draft, promotion stops being
  eligible (not checks alone), the slice leaves `pr_open`, or the effective setting becomes `off` (by set, by inherit,
  or found by the tick). Every record and clear bumps a per-slice generation that is part of the request ID.
- R5 (playlist-tech/metronome): `DraftHistory` returning true (converted to draft) records nothing.
- R6 (playlist-tech/metronome): with the setting `off` (unset or explicit), poller calls, recorded actions, events,
  event bytes and replay are identical to `main`.
- R7 (playlist-tech/metronome): the record shows in `metronome status SLICE` (text and `--json`) and in `/v1/board`
  slice JSON.
- R8 (playlist-tech/metronome): docs updated (`docs/configuration.md`, `docs/runners.md` settings list and Draft
  promotion section, `SPEC.md:1448`); rename inventory covers the new repo-bearing field.
- R9 (playlist-tech/metronome): CI passes (gofmt, vet, race tests) and the `CONTRIBUTING.md` "Before you push" checks
  pass (`gofmt -l .`, `go build ./...`, `go vet ./...`, `go test ./internal/flow ./internal/api ./internal/github
  ./internal/instance ./internal/cli`); ≤1000 non-generated changed lines measured before the first push (aim ≤600;
  over 1000 → stop and propose a further split). ONE PR, opened as a draft and its draft state never changed afterwards.
  Body from `.github/PULL_REQUEST_TEMPLATE.md` keeping all headings (Summary, Files Changed, Security Impact,
  Decisions, Open questions). Summary cites AB#1606145, says what it adds, that it is PART 1 OF 2, off by default,
  that a workstream setting change by the workstream owner turns it on, and that part 2 adds the `ask` mode and
  `ask_after`. The heading is exactly `## Security Impact`, with `- [x] The security impact is documented below`
  ticked and the other unticked, documenting that GitHub error text is stored in state and shown in status and board
  JSON, redacted and capped at 300 runes. No Slack links. Nothing organisation-specific beyond AB#1606145. No new code
  comments beyond AGENTS.md's rule.

## Acceptance checks

All checks run in `playlist-tech/metronome`. Test names are created by this change unless noted. Numbering follows
the approved spec; A6 (ask) is part 2 and absent here.

- A1 — R1 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureSettings' -count=1` — default `off` from
  `built_in`; `record` set from `workstream`; `ask` and `bogus` refused with `review promotion_failures must be off or
  record`; inherit restores `off`.
- A2 — R1 — level 1 — `go test ./internal/cli -run 'TestWorkstreamSetPromotionFailuresFlag' -count=1` — the CLI flag
  sets/inherits the setting, `--promotion-failures ask` fails, and `help` lists `--promotion-failures off|record` and
  does not list `ask_after`.
- A3 — R2, R5 — level 1 — `go test ./internal/github -run 'TestPromotionFailureRecords' -count=1` — with a fake
  `DraftPromoter`: history error and mark error each produce exactly one `promotion_failure_recorded` across three
  rounds; changing the error text produces a second event; an error containing a token-shaped secret and over 300 runes
  is stored redacted and ≤300 runes; converted-to-draft produces none; existing notes are unchanged.
- A4 — R2, R3 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureRecordIdempotent' -count=1` — the same
  request (same Gen) posted twice is a duplicate with no new event; a stale Gen is a conflict; a reason over 300 runes
  or empty is refused and a secret in the reason is stored redacted; `Since` is preserved on reason change; reason
  A→B→A on the same head emits three `promotion_failure_recorded` events and the record shows A; record → setting off
  (clear) → setting on → the same failure records again; record → clear → re-record → the same clear reason clears
  again; an unknown clear reason is refused; replay (reload from store) gives the same slice state including
  `PromotionFailureGen`.
- A5 — R3 — level 1 — `go test ./internal/github ./internal/flow -run 'TestPromotionFailureClears' -count=1` — each
  clear path (left draft, closed, merged, missing, new head, promoted, converted to draft, no longer eligible because
  a review hold or merge ask appeared, slice left pr_open via the tick, setting turned off via set, via inherit and
  found by the tick) emits one `promotion_failure_cleared` with its fixed reason and removes the record; checks going
  red then green on the same head emit nothing and keep `Since`.
- A7 — R6 — level 1 — `go test ./internal/github -run 'TestPromotionFailureOffUnchanged' -count=1` — with
  `promote_drafts: checks_green`, the new setting unset and also explicitly `off`, and a promoter failing on each path
  in turn, over three rounds: promoter call counts as today (one history and one mark call per round for the
  mark-error case, one history call per round for the history-error case), notes exactly
  `I1.1: draft promotion held: timeline unavailable: <err>` / `I1.1: draft promotion failed: <err>`, no request to
  `/v1/github/promotion-failure` or `/v1/github/promotion-failure-cleared` (recorded by a wrapping client/transport),
  the engine's event type sequence equal between unset and explicit `off`, no `promotion_failure_*` event, and the
  slice JSON has no `promotion_failure` key; existing `TestPromoteDraftOffMatchesNoPromoter`
  (`internal/github/draft_promotion_test.go:147`) and existing `TestAIReviewerCheckRunsReplay`
  (`internal/flow/ai_reviewer_check_runs_test.go:53`) pass with golden event bytes unchanged.
- A8 — R7 — level 1 — `go test ./internal/cli -run 'TestStatusShowsPromotionFailure' -count=1` — `metronome status
  I1.1` prints `draft promotion failing since` with the reason and PR; `--json` and `/v1/board` contain
  `"promotion_failure"` with `reason` and `since`.
- A9 — R8 — level 1 — `go test ./internal/flow -run 'TestRename' -count=1` (existing tests,
  `internal/flow/rename_internal_test.go:50,567`) pass; `for f in docs/configuration.md docs/runners.md SPEC.md; do
  grep -q promotion_failures "$f" || exit 1; done` exits 0.
- A10 — R9 — level 2 — `test -z "$(gofmt -l .)" && go build ./... && go vet ./... && go test -race ./...` pass locally
  and the PR's GitHub Actions `ci.yml` checks are green; `git diff --stat origin/main` shows ≤1000 non-generated lines;
  the PR is a draft; its body has every template heading, the exact `## Security Impact` heading with only the second
  option ticked, "PART 1 OF 2", "AB#1606145", a Decisions and an Open questions section, and no Slack link; `git diff
  origin/main --stat` lists none of `internal/flow/slack_asks.go`, `internal/flow/proposals.go`,
  `internal/cli/mcp_write.go`, `internal/cli/mcp_inbox.go`, `internal/slack/asks.go`, `ui/`, `internal/instance/`.

## Out of scope

- `ask` mode, `review.promotion_failure_ask_after`, `AskPromotion`, the tick's ask raising, `raiseFlag`,
  `resolveFlag`, `internal/flow/slack_asks.go`, `internal/flow/proposals.go`, `internal/cli/mcp_write.go`,
  `internal/cli/mcp_inbox.go`, `internal/slack/asks.go` (part 2, a later request).
- The board UI (`ui/`) and instance-config wiring.
- Any change to how promotion itself works (eligibility, keys, retry cadence, the notes' text).
- Changing PR draft state anywhere other than the existing promotion; no run marks the PR ready or converts it to draft.
