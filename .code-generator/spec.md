# Spec — code request cg-4db04a32

## Ask

Repository `playlist-tech/metronome` (public upstream Go engine), branch off `main` at `75c5d61`, ONE draft PR,
the requester merges. Work item AB#1606145 — make failed draft promotions visible (opt-in).

With `review.promote_drafts: checks_green`, `promoteDraft` (`internal/github/draft_promotion.go:77`) has two failure
paths — `DraftHistory` erroring ("draft promotion held: timeline unavailable: …", line 87) and `MarkReadyForReview`
erroring ("draft promotion failed: …", line 96). Both only append to the poll round's `res.Notes` and retry, so a
stalled promotion is visible only in pod logs. Add an opt-in, off-by-default workstream review setting with modes
`off` | `record` | `ask` plus an ask-after duration (default 15m) that records the failure on the slice, emits an event
only on first failure and on reason change (idempotent under retry/replay), shows it in `metronome status SLICE` and
the board JSON, clears it with an event on every clear path, and in `ask` mode raises an ask to the item owner after
the ask-after duration that closes itself when the record clears. Converted-to-draft is not a failure. With the
setting off, behaviour, events and replay are byte-identical to today. Tests failing first. Docs. PR body rules,
size budget (aim ≤600 non-generated lines, propose a split before pushing if >1000), PR stays draft, never touch draft
state after creation, genericity (nothing tenant- or deployment-specific).

Answers: none (no questions were asked).

## Assumptions

1. Setting names: `review.promotion_failures` (values `off` default, `record`, `ask`) and
   `review.promotion_failure_ask_after` (a duration, default 15m). Stored in `flow.ReviewSettings` as
   `PromotionFailures string json:"promotion_failures,omitempty"` and
   `PromotionFailureAskAfterSeconds int json:"promotion_failure_ask_after_seconds,omitempty"`.
2. Byte-identical off path: the built-in defaults of both new fields are their zero values (`""` means `off`,
   `0` means "use 15m"), so `DefaultReviewSettings()` and every `workstream_review_set` event marshal exactly as
   today. The effective values are read through small accessors (e.g. `PromotionFailureMode()` returning `off` for
   `""`, `PromotionFailureAskAfter()` returning 15m for 0). `ask_after` must be between 1m and 7 days when set
   (0/unset means the 15m default; there is no "never ask" value — use `record` for that).
3. CLI: `workstream set NAME --promotion-failures off|record|ask` and
   `workstream set NAME --promotion-failure-ask-after DURATION`, and `--inherit review.promotion_failures,
   review.promotion_failure_ask_after` via the existing `reviewFields` registry. Instance-config
   (`internal/instance/config.go`) wiring is NOT added in this PR; it is a workstream-owner setting as asked.
4. A new ask type `flow.AskPromotion AskType = "promotion"` is used (reusing `AskReply` is not possible: the tick at
   `internal/flow/commands.go:2638-2645` closes reply asks whenever `ReviewHold` is nil). It has no answer timeout
   (like `AskReply`), cannot be answered (refused with a hint naming the two ways forward; it closes by itself), does
   not change slice status, and is NOT in `target.AskIDs` (those come only from `AskReview`,
   `internal/github/poll.go:340-345`, `internal/flow/item_dependencies.go:259-266`), so it does not block promotion.
5. The record keeps `Since` = the first failure time for the same PR/head; a reason change updates `Reason` and emits
   an event but keeps `Since`. At most one ask is raised per record; a reason change while the ask is open does not
   re-raise it.
6. The ask is raised by the engine tick (`(*decider).tick`, `internal/flow/commands.go:2536`), which already handles
   time-based ask lifecycles, so raising is deterministic and replay-safe. The tick also clears records as a safety
   net (setting effectively off, slice no longer `pr_open`, or recorded PR/head no longer the slice's PR/head).
7. Redaction: the reason is the `DraftPromoter` error text — for the real `GH` implementation already redacted by
   `GH.call` (`internal/github/project.go:46-61`) — additionally passed through `githubapp.Redact`
   (`internal/githubapp/app.go:639`), whitespace-collapsed to one line, and capped at 300 runes by the poller. The
   engine rejects (CodeInvalid) an empty reason or one over 300 runes, so the cap holds at the API boundary too.
8. Clear reasons are a fixed set, validated by `ClearPromotionFailure` (CodeInvalid otherwise) like
   `ReviewHoldClearReason`: `promoted`, `PR is no longer a draft`, `PR was moved back to draft`,
   `draft promotion not eligible`, `PR closed`, `PR merged`, `PR not found`, `new head`, `slice left pr_open`,
   `promotion failure reporting turned off`.
9. The board UI (`ui/`) is not touched; the field appears in board JSON because `api.Board.Slices` is
   `[]flow.Slice` (`internal/api/server.go:39`).

## Repository: playlist-tech/metronome (only repository)

Builds with Go (`go.mod`); CI is GitHub Actions `.github/workflows/ci.yml`: `test -z "$(gofmt -l .)"`, `go vet ./...`,
`go test -race ./...` (ubuntu + macOS), plus a PostgreSQL job and a Windows subset. Depends on nothing else.

### Change

**flow (engine state, events, ask)** — new file `internal/flow/promotion_failure.go` (created by this change),
modelled on `internal/flow/review_hold.go`:
- Types: `PromotionFailure{Repo, Number, Head, Path ("history"|"mark"), Reason, Since time.Time, AskID string
  omitempty}` stored on `Slice` as `PromotionFailure *PromotionFailure json:"promotion_failure,omitempty"`
  (next to `ReviewHold`, `internal/flow/state.go:318`).
- Generation: `Slice.PromotionFailureGen int json:"promotion_failure_gen,omitempty"` (next to `ReviewHoldGen`,
  `internal/flow/state.go:319`), bumped in apply on every `promotion_failure_recorded` and every
  `promotion_failure_cleared`, exactly as `applyReviewHold` bumps `ReviewHoldGen`
  (`internal/flow/review_hold.go`). The engine dedupes by request ID (`Engine.executeScoped` → `requestStart`,
  `internal/flow/engine.go:366,515`), so the generation is what makes each state change a new request.
- Requests: `RecordPromotionFailureRequest{SliceID, Repo, Number, Head, Gen, Path, Reason}` and
  `ClearPromotionFailureRequest{SliceID, Repo, Number, Head, Gen, Reason}`, where `Gen` is the slice's
  `PromotionFailureGen` the poller read, each with a `RequestID()` derived by hashing the whole request like
  `holdRequestID` (`internal/flow/review_hold.go:96-99`). A retried post of the same round (same Gen) or a replay is a
  duplicate; any later change (reason A→B→A, re-record after an off→on cycle, a second clear after a re-record) has a
  new Gen and therefore a new ID. The engine refuses with CodeConflict a request whose Gen is not the slice's current
  `PromotionFailureGen` (the poller reports that as a note and retries next round with a fresh read).
- Events: `EvPromotionFailureRecorded = "promotion_failure_recorded"` and
  `EvPromotionFailureCleared = "promotion_failure_cleared"`, applied from the `State.apply` switch next to
  `case EvReviewHoldRecorded, EvReviewHoldCleared:` (`internal/flow/events.go:464`).
- `Engine.RecordPromotionFailure` (requires the `github` permission like `RecordReviewHold`): conflict unless the
  slice is `pr_open` on that repo/number/head; invalid unless the effective mode is `record` or `ask`, Path is
  `history` or `mark`, and Reason is non-empty and ≤300 runes. If a record exists with the same PR/head and Reason,
  emit nothing. Otherwise emit `promotion_failure_recorded` (keeping `Since` from an existing record for the same
  PR/head, else `d.now`).
- `Engine.ClearPromotionFailure`: no-op if no record; conflict if PR/head differ from the record; emits
  `promotion_failure_cleared` with the reason and closes the open `AskPromotion` flag of the slice
  (`d.closeOpenFlags(Subject{Kind: SubjectSlice, ID}, AskPromotion, reason)`, `internal/flow/commands.go:2714`).
- Ask: add `AskPromotion` to the `AskType` constants (`internal/flow/state.go:49-58`). In the tick
  (`internal/flow/commands.go:2536`, beside the `AskReply` loop at 2637-2645): for each slice with a record, in
  sorted order — if the effective mode is `off`, or the slice is not `pr_open`, or its PR/head no longer matches the
  record, emit a clear (and close the ask); else if the mode is `ask`, no ask has been raised for this record
  (`AskID == ""`), `d.now - Since >= ask_after`, and the item has an owner, raise
  `d.raiseFlag(Subject{Kind: SubjectSlice, ID}, AskPromotion, owner, question)` and record the flag ID on the record
  (set in apply of `EvFlagRaised` for `AskPromotion`, or via the record event — builder's choice, must replay).
  Question text names the PR as `owner/repo#N`, the reason, and the two ways forward: fix the Metronome GitHub App's
  access to the repository, or mark the PR ready for review by hand; it says the ask closes by itself.
- `raiseFlag` (`internal/flow/commands.go:2690-2696`): no timeout for `AskPromotion` (add it to the `AskReply` list).
- Slack delivery: `State.slackAsk` (`internal/flow/slack_asks.go:123`) only offers flags passing the filter at
  `internal/flow/slack_asks.go:173` (`f.Ask.Valid() || AskAutoMergeHold || AskMerge || AskReview`); add
  `AskPromotion` to that filter so `Engine.SlackAsks()` (`internal/flow/slack_asks.go:206`) returns the open
  promotion ask for the owner, and make sure `Engine.slackAskAction` (`internal/flow/slack_asks.go:427`) offers no
  answer action for it. The ask closing (record cleared) makes it terminal in Slack like other closed asks.
- Answers refused: `(*decider).resolveFlag` (`internal/flow/commands.go:1320` area, beside the `AskReply` refusal) and
  `(*decider).prepareAnswer` (`internal/flow/proposals.go:325`) refuse `AskPromotion` with a fixed hint; `State.tickWouldCloseFlag`
  (`internal/flow/slack_asks.go:382-406`) returns true for an `AskPromotion` flag whose slice has no record or whose
  mode is not `ask`; `State.sliceHistory` (`internal/flow/state.go:737`) excludes `AskPromotion` like `AskReply`.
- Settings turned off: in `SetReviewSettings` (`internal/flow/review.go:727-746`) and the inherit path
  (`internal/flow/settings.go:385-387`), when the effective mode becomes `off`, clear every record in the workstream
  with an event (mirroring `closeWorkstreamReplyAsks`, `internal/flow/review_hold.go:228`).
- Settings: `ReviewSettings`/`PartialReviewSettings` fields (`internal/flow/review.go:309-329`, `404-420`),
  validation in `PartialReviewSettings.MergeWith` (`internal/flow/review.go:573` area, message
  `review promotion_failures must be off, record or ask`), range check beside the `HoldAskAfterSeconds` check
  (`internal/flow/review.go:704`), and two `scalarSetting` entries in `reviewFields` (`internal/flow/settings.go:171`).
  Nothing is added to the `EvWorkstreamReviewSet` replay defaults (`internal/flow/events.go:603-616`).
- Rename inventory: visit `sl.PromotionFailure.Repo` with `repoIdentity` in `internal/flow/rename.go:262` area, and
  classify the new string fields in `renameFieldClassification` (`internal/flow/rename_internal_test.go:298`) so `TestRenameTypeInventory`
  (`internal/flow/rename_internal_test.go:567`) passes; extend `TestRenameStructuredStateInventory` seed if needed.

**api** — `internal/api/server.go:829-836`: `POST /v1/github/promotion-failure` → `eng.RecordPromotionFailure`
and `POST /v1/github/promotion-failure-cleared` → `eng.ClearPromotionFailure` (created by this change); add both to
the github-event list in `internal/api/permissions_test.go:128` if that test requires it.

**github poller** — `internal/github/draft_promotion.go`:
- `promoteDraft` keeps its notes and retry behaviour unchanged. When the effective mode is not `off`: on the
  `DraftHistory` error path post a record with Path `history`; on the `MarkReadyForReview` error path post a record
  with Path `mark`; on success post a clear with reason `promoted` if the slice has a record. The `converted` path
  (`DraftHistory` returns true) posts nothing.
- When the slice has a record and `DraftHistory` returns true (converted to draft), post a clear with reason
  `PR was moved back to draft` (a converted draft is never a failure).
- When the slice has a record and promotion is not attempted because it is no longer eligible
  (`review.PromoteDrafts != checks_green` or `draftPromotionEligible` false, `internal/github/draft_promotion.go:59-76`
  — e.g. a review hold, merge ask or hold, an open review or triage ask, a run in flight, adopted), post a clear with
  reason `draft promotion not eligible`, so an ask never tells the owner to mark ready while promotion is blocked for
  another reason. Check state alone does NOT clear: when the only failing conditions are the checks ones on the same
  head (`!sl.PR.ChecksRecorded`, `!sl.PR.ChecksGreen` or `snap.HeadChecks != ChecksSuccess` with
  `sl.PR.HeadSHA == snap.HeadSHA`), the record and its `Since` stay, so re-running or flapping checks never reset the
  ask timer; instead the tick raises the ask only while `sl.PR.ChecksGreen` is true (as `HoldAskNeeded` requires,
  `internal/flow/review_hold.go:181-221`). Nothing clears when the attempt is skipped only because the key was
  already attempted this round or already succeeded (`DraftPromotionTracker.begin` false).
- Beside the `endReviewHold` call at `internal/github/poll.go:567` (after `p.recordActions`, outside the
  `if ok && open` block that contains the `promoteDraft` call at `internal/github/poll.go:607`, so closed, merged and
  missing PRs are visible), when the slice has a record (any mode), post a clear when the live snapshot shows the PR
  is not a draft, is closed or merged, or has a head different from the record's
  (mirroring `endReviewHold`, `internal/github/review_hold.go:116-163`; snapshot `nil` → `PR not found` via
  `p.Adopt` as there).
- Posting goes through `p.trackerPost` (`internal/github/poll.go:1178`) with the request's `RequestID()`; events go to
  `res.Holds` when not duplicate (as `postReviewHold`, `internal/github/review_hold.go:166-182`); a conflict is a note.
- With mode `off` and no record, the poller makes no new call of any kind.

**CLI** — `internal/cli/criteria.go:198-201` (`writeSync` in `status`): print
`SLICE: draft promotion failing since <RFC3339>: <reason> (owner/repo#N)` (through `a.redact`/`sourceMetadata`)
when the slice has a record. `internal/cli/cli.go:125-131` usage lines, `2702`/`2751` flag declarations and
`3000-3012` flag handling for `--promotion-failures` and `--promotion-failure-ask-after` (duration parsed like
`--hold-ask-after`). `internal/cli/mcp_write.go:586` and `internal/cli/mcp_inbox.go:53`: treat `AskPromotion` like
`AskReply` (not answerable, no tools). `internal/slack/asks.go:127-132`: hint for `AskPromotion` ("Fix the
Metronome App's access or mark the PR ready on GitHub; this ask closes by itself.").

**Docs** — `docs/configuration.md:715-722` (new paragraph after `promote_drafts`), `docs/runners.md:29` (sources
list) and the "Draft promotion" section (`docs/runners.md:1208-1240`), and the draft-promotion sentence in
`SPEC.md:1448` ("A failed promotion is a poll note…") extended with the opt-in record/ask.

### Files touched

`internal/flow/promotion_failure.go` (new), `internal/flow/promotion_failure_test.go` (new),
`internal/flow/state.go`, `internal/flow/events.go`, `internal/flow/review.go`, `internal/flow/settings.go`,
`internal/flow/commands.go`, `internal/flow/slack_asks.go`, `internal/flow/proposals.go`, `internal/flow/rename.go`,
`internal/flow/rename_internal_test.go`, `internal/api/server.go`, `internal/github/draft_promotion.go`,
`internal/github/poll.go`, `internal/github/draft_promotion_test.go`, `internal/cli/criteria.go`,
`internal/cli/cli.go`, `internal/cli/mcp_write.go`, `internal/cli/mcp_inbox.go`, `internal/slack/asks.go`,
`internal/cli/cli_test.go`, `docs/configuration.md`, `docs/runners.md`, `SPEC.md`. Not `ui/`.

## Order between repositories

Single repository; no ordering. PR #667 (in review) touches `internal/api/server.go`, `docs/runners.md`, `SPEC.md`
and `ui/` in different hunks; keep edits in those files local to the lines named above.

## Requirements

- R1 (playlist-tech/metronome): new workstream review settings `review.promotion_failures` (`off` default | `record`
  | `ask`) and `review.promotion_failure_ask_after` (duration, default 15m, 1m–7d), settable with
  `workstream set` flags, inheritable, reported in `sources`, invalid values refused.
- R2 (playlist-tech/metronome): in `record`/`ask`, either failure path records `promotion_failure` on the slice
  (PR, head, path, reason redacted and capped at 300 runes, since) and emits `promotion_failure_recorded` once; a
  reason change emits again; a repeated round with the same reason emits nothing; a retried post or replay is a
  duplicate.
- R3 (playlist-tech/metronome): the record clears with a `promotion_failure_cleared` event when the PR leaves draft,
  closes, merges, gets a new head, the promotion succeeds, the PR turns out converted to draft, promotion stops being
  eligible, the slice leaves `pr_open`, or the effective setting becomes `off`. Every record and clear bumps a per-slice
  generation that is part of the request ID, so repeated state changes on the same head are never dropped as
  duplicates.
- R4 (playlist-tech/metronome): in `ask`, once the record is older than `ask_after`, one `promotion` ask is raised to
  the item owner via the flag mechanism (reaches Slack like other asks), naming the PR, the reason and the two ways
  forward; it has no answer timeout, cannot be answered, and closes when the record clears.
- R5 (playlist-tech/metronome): `DraftHistory` returning true (converted to draft) records nothing.
- R6 (playlist-tech/metronome): with the setting `off`, poller calls, recorded actions, events, event bytes and
  replay are identical to `main`.
- R7 (playlist-tech/metronome): the record shows in `metronome status SLICE` (text and `--json`) and in
  `/v1/board` slice JSON.
- R8 (playlist-tech/metronome): docs updated (`docs/configuration.md`, `docs/runners.md` sources list and Draft
  promotion section, `SPEC.md:1448`); rename inventory covers the new repo-bearing field.
- R9 (playlist-tech/metronome): repository CI passes (gofmt, vet, race tests) and the `CONTRIBUTING.md` "Before you
  push" checks pass (`gofmt -l .`, `go build ./...`, `go vet ./...`, `go test` of `./internal/flow ./internal/api
  ./internal/github ./internal/instance` plus every touched package); ≤1000 non-generated changed lines (aim ≤600;
  over 1000 → propose a `record`-first / `ask`-second split and stop before pushing). ONE PR, opened as a draft at
  creation and never re-drafted or otherwise state-changed afterwards. Body written from
  `.github/PULL_REQUEST_TEMPLATE.md` keeping all its headings (Summary, Files Changed, Security Impact, Decisions,
  Open questions); Summary cites AB#1606145, what it adds, that it is off by default and that a workstream owner turns
  it on with a workstream setting change; the heading is exactly `## Security Impact` with the option
  `- [x] The security impact is documented below` ticked and the other unticked, documenting that GitHub error text
  is stored in state and shown in status/board/ask text, redacted and capped at 300 runes; any "user confirms at
  review" line goes under the heading; no Slack links; nothing organisation-specific (AGENTS.md "Keep it generic");
  no new code comments beyond AGENTS.md's rule.

## Acceptance checks

All checks run in `playlist-tech/metronome`. Test names are created by this change unless noted.

- A1 — R1 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureSettings' -count=1` — default `off` from
  `built_in`; set `record`/`ask` from `workstream`; invalid mode and out-of-range ask-after refused; inherit
  restores `off`.
- A2 — R1 — level 1 — `go test ./internal/cli -run 'TestWorkstreamSetPromotionFailuresFlag' -count=1` — CLI flags
  set/inherit the settings and `help` lists `--promotion-failures off|record|ask`.
- A3 — R2, R5 — level 1 — `go test ./internal/github -run 'TestPromotionFailureRecords' -count=1` — with a fake
  `DraftPromoter`: history error and mark error each produce exactly one `promotion_failure_recorded` across three
  rounds; changing the error text produces a second event; converted-to-draft produces none; existing notes are
  unchanged.
- A4 — R2, R3 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureRecordIdempotent' -count=1` — the same
  request (same Gen) posted twice is a duplicate with no new event; a stale Gen is a conflict; a reason over 300 runes
  or empty is refused; `Since` is preserved on reason change; reason A→B→A on the same head emits three
  `promotion_failure_recorded` events and the record shows A; record → setting off (clear) → setting on → the same
  failure records again; record → clear → re-record → the same clear reason clears again; replay (reload from store)
  gives the same slice state including `PromotionFailureGen`.
- A5 — R3 — level 1 — `go test ./internal/github ./internal/flow -run 'TestPromotionFailureClears' -count=1` — each
  clear path (left draft, closed, merged, new head, promoted, converted to draft, no longer eligible because a review
  hold or merge ask appeared, slice left pr_open, setting turned off via set and via inherit) emits one `promotion_failure_cleared` and removes the record.
- A6 — R4 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureAsk' -count=1` — in `ask`, a tick before
  `ask_after` raises nothing; after, exactly one `promotion` flag for the item owner whose question contains
  `owner/repo#N`, the reason, "access" and "ready"; a later tick raises no second ask; answering is refused; clearing
  the record closes the flag; in `record` no ask is raised; `Engine.SlackAsks()` includes the open promotion ask
  (owner, question) and, after the clear, reports it terminal/closed; while `sl.PR.ChecksGreen` is false no ask is
  raised even past `ask_after`, and checks going red then green on the same head keep the record's `Since`.
- A7 — R6 — level 1 — `go test ./internal/github -run 'TestPromotionFailureOffUnchanged' -count=1` — with
  `promote_drafts: checks_green`, the new setting left unset and also explicitly `off`, and a promoter failing on
  each path in turn, over three rounds the test asserts fixed expected values: promoter call counts as today (one
  history call and one mark call per round for the mark-error case, one history call per round for the history-error
  case), notes exactly `I1.1: draft promotion held: timeline unavailable: <err>` / `I1.1: draft promotion failed:
  <err>` as today, no request to `/v1/github/promotion-failure` or `/v1/github/promotion-failure-cleared` (recorded
  by a wrapping client/transport), the engine's event type sequence equal between unset and explicit `off`, no
  `promotion_failure_*` event, no `promotion` flag, and the slice JSON has no `promotion_failure` key; existing
  `TestPromoteDraftOffMatchesNoPromoter` (`internal/github/draft_promotion_test.go:147`) still passes; plus existing `go test ./internal/flow -run 'TestAIReviewerCheckRunsReplay'`
  (existing, `internal/flow/ai_reviewer_check_runs_test.go:53`) still passes with its golden event bytes unchanged.
- A8 — R7 — level 1 — `go test ./internal/cli -run 'TestStatusShowsPromotionFailure' -count=1` — `metronome status
  I1.1` prints `draft promotion failing since` with the reason and PR; `--json` and `/v1/board` contain
  `"promotion_failure"` with `reason` and `since`.
- A9 — R8 — level 1 — `go test ./internal/flow -run 'TestRename' -count=1` (existing tests,
  `internal/flow/rename_internal_test.go:50,567`) pass; `for f in docs/configuration.md docs/runners.md SPEC.md; do
  grep -q promotion_failures "$f" || exit 1; done` exits 0 (each file matches).
- A10 — R9 — level 2 — `test -z "$(gofmt -l .)" && go vet ./... && go test -race ./...` (the `ci.yml` steps) pass
  locally, and the PR's GitHub Actions `ci.yml` checks are green; `git diff --stat origin/main` shows ≤1000
  non-generated lines; the PR is a draft; its body has every template heading, the exact `## Security Impact`
  heading with only the second option ticked, a Decisions and an Open questions section, and no Slack link.

## Out of scope

- The board UI slice card and showing poll note text on the board (`ui/`), deferred to a later PR after #667 merges.
- Any change to how promotion itself works (eligibility, keys, retry cadence, the notes' text).
- Instance-config (`internal/instance/config.go`) wiring for the new settings.
- Changing PR draft state anywhere other than the existing promotion; this run never converts or re-drafts a PR.
