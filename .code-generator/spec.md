# Spec — code request cg-8975b245

## Ask

Repository `playlist-tech/metronome` (public upstream Go engine). Branch off `main` at `c22b99c`, ONE pull request
opened as a DRAFT; the requester merges. Work item AB#1606145 — make failed draft promotions visible (opt-in).
This is PART 2 OF 2: the `ask` mode. Part 1 (`record` mode) merged as `c22b99c` (PR #681).

Start from the approved spec on branch `code-generator/cg-4db04a32`, `.code-generator/spec.md` (its R4 and A6, its
Assumptions 2–6, and the ask parts of its "Change" section). Implement exactly what part 1 left out; do not
redesign anything that spec settles and do not change what part 1 shipped.

Scope: (1) `review.promotion_failures` accepts `ask` (now refused); `ask` does everything `record` does and also
raises an ask to the item owner once the recorded failure is older than the ask-after duration. (2) New setting
`review.promotion_failure_ask_after`, default 15m, valid 1m–7d. (3) Approved-spec R4 and A6. (4) The
`AskPromotion` ask type raised by the engine tick through the existing flag mechanism so it reaches Slack, touching
`AskPromotion`, the tick, `raiseFlag`, `resolveFlag`, `internal/flow/slack_asks.go`, `internal/flow/proposals.go`,
`internal/cli/mcp_write.go`, `internal/cli/mcp_inbox.go`, `internal/slack/asks.go`; question names the PR, the
redacted reason, and the two ways forward (fix the Metronome App's access to the repo, or mark the PR ready by
hand). (5) The ask closes itself on every clear path part 1 shipped. (6) Two carried-over clear tests: "draft
promotion not eligible" for the REVIEW-HOLD case and the MERGE-ASK case.

Must not change: everything part 1 shipped; with the setting `off` or `record`, behaviour, emitted event bytes and
replay byte-identical to `main` at `c22b99c` (pinned by a test); `off` stays the default/empty value; draft promotion
itself unchanged; no `ui/` changes; no instance-config wiring; part 1's design (generation-keyed request IDs, fixed
clear-reason list, `Since` kept across reason changes and across checks red→green, redaction + 300-rune cap at
poller and engine, `DraftHistory` true is not a failure).

Tests failing first; docs (`docs/configuration.md`, `docs/runners.md` settings list, `SPEC.md` where it enumerates
the setting, rename inventory for new fields), following part 1's wording for `record`. Genericity: nothing
organisation-specific. PR body rules, size gate (aim ≤600 non-generated lines; >1000 → stop before pushing and
propose a split), draft state absolute (opened as draft, never changed afterwards by any step). Sequencing: goes into
review after #683; a code owner approves, then the requester merges.

Answers: none (no questions were asked).

## Assumptions

1. Names and storage follow the approved spec (Assumptions 1–2 there): `PromotionFailuresAsk = "ask"`;
   `ReviewSettings.PromotionFailureAskAfterSeconds int json:"promotion_failure_ask_after_seconds,omitempty"` and
   `PartialReviewSettings.PromotionFailureAskAfterSeconds *int json:"promotion_failure_ask_after_seconds,omitempty"`;
   the zero value means "15m" through an accessor `ReviewSettings.PromotionFailureAskAfter() time.Duration`, so
   `DefaultReviewSettings()` and every `workstream_review_set` event written by `off`/`record` users marshal exactly
   as at `c22b99c`. Nothing is added to the `EvWorkstreamReviewSet` replay defaults.
2. Validation of the ask-after value happens on the partial in `PartialReviewSettings.MergeWith`: a given value must
   be 60..604800 seconds inclusive (1m and 7d accepted; 59s, 0 and 7d+1s refused) with CodeInvalid at path
   `promotion_failure_ask_after` and message `review promotion_failure_ask_after must be between one minute and seven
   days`. Inheriting restores the default. The setting is honoured only in `ask` mode but may be set in any mode.
3. The mode error message becomes `review promotion_failures must be off, record or ask`.
4. The record remembers its ask: `PromotionFailure.AskID string json:"ask_id,omitempty"` (empty, so absent, in
   `record` mode — part-1 bytes unchanged). It is set when `State.apply` applies `EvFlagRaised` for an
   `AskPromotion` flag whose slice has a record (replay-safe, no new event type), and `RecordPromotionFailure`
   carries `AskID` forward with `Since` on a reason change for the same PR/head. At most one ask per record: the
   tick raises only while `AskID == ""`. A reason change while the ask is open does not re-raise or edit it.
5. The tick (`tickPromotionFailures`, `internal/flow/promotion_failure.go:169`, called at
   `internal/flow/commands.go:2647`) raises the ask, in its existing sorted slice loop, when none of the existing
   clear cases apply and: effective mode is `ask`, `AskID == ""`, `sl.PR.ChecksGreen` (as `HoldAskNeeded` requires,
   `internal/flow/review_hold.go:181`), `d.now.Sub(f.Since) >= PromotionFailureAskAfter()`, and the item has a
   non-empty `Owner`. It calls `d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskPromotion, item.Owner,
   question)`. The tick also closes an open `AskPromotion` flag whose slice has no record or whose mode is no longer
   `ask` (reason `promotion failure asks turned off` for the mode case), mirroring the `AskReply` loop at
   `internal/flow/commands.go:2648-2656`. Switching `ask`→`record` therefore closes the ask and keeps the record;
   switching back to `ask` does not re-raise for that record (its `AskID` is set) — a new record after a clear does.
6. Question text (exported helper, e.g. `PromotionAskQuestion(f PromotionFailure) string`):
   `Draft promotion of <owner/repo>#<N> has failed since <RFC3339 Since>: <reason>` then a line
   `Fix the Metronome App's access to <owner/repo>, or mark the PR ready for review by hand. This ask closes by
   itself once the failure clears.` The reason is the record's already redacted, ≤300-rune reason.
7. The ask cannot be answered. One exported refusal string (e.g. `PromotionAskRefusal`) is used by `resolveFlag`
   (`internal/flow/commands.go:1320` area, beside the `AskReply` refusal) and `mcp_write.go`
   (`internal/cli/mcp_write.go:586` area); `prepareAnswer` (`internal/flow/proposals.go:325`) refuses it like
   `AskReply`; `mcp_inbox.go:53` gives it no tools; `canAnswerSlackFlag` (`internal/flow/slack_answers.go:12`)
   already returns false for it (its `default:` case), so Slack offers no answer action. No change to
   `Engine.RaiseFlag`.
8. "Every clear path" means: `Engine.ClearPromotionFailure` (all ten reasons in `promotionFailureClearReasons`,
   `internal/flow/promotion_failure.go:38`, which covers every poller clear) and the decider
   `clearPromotionFailure` (`internal/flow/promotion_failure.go:156`, used by the tick safety net and by
   `clearWorkstreamPromotionFailures` for setting-off via set at `internal/flow/review.go:752` and via inherit at
   `internal/flow/settings.go:391`). Both close the slice's open `AskPromotion` flag with
   `d.closeOpenFlags(Subject{Kind: SubjectSlice, ID: sl.ID}, AskPromotion, reason)` right after emitting
   `promotion_failure_cleared`. With no open flag this emits nothing, so `off`/`record` bytes are unchanged.
9. The poller records in `record` and `ask` alike: `recording` at `internal/github/draft_promotion.go:102` becomes
   "mode is not `off`", and `RecordPromotionFailure` (`internal/flow/promotion_failure.go:112`) accepts mode
   `record` or `ask`. No other poller change.
10. Requested wording for the ask: "the Metronome App" is the public product name used in docs; nothing
    organisation-specific is introduced.
11. No CODEOWNERS file exists in the repository (checked at root and `.github/`); the "code owner approves" step is
    the requester's.
12. #683 edits `internal/cli/cli.go` usage near line 116 and `docs/configuration.md`/`docs/runners.md` in other
    sections; keep edits local to the lines named below to avoid conflicts.
13. (Spec reopen, builder evidence) On a draft PR no review hold survives to `promoteDraft` in a poll round:
    `endReviewHold` clears any hold with reason `PR is a draft` (`internal/github/review_hold.go:151`) at
    `internal/github/poll.go:567`, before `promoteDraft` at `poll.go:610`, and holds are recorded only off drafts.
    Merge asks are raised only for slices ready to merge (`internal/flow/merge.go:492`), not `pr_open`, and the
    tick clears such records as `slice left pr_open` first. So the two carried-over clear tests are written at the
    `promoteDraft` level (A8), not as full poll rounds, and no poller code changes to make them reachable.

## Repository: playlist-tech/metronome (only repository)

Go module (`go.mod`). CI is GitHub Actions `.github/workflows/ci.yml`: `test -z "$(gofmt -l .)"` (line 22),
`go vet ./...` (23), `go test -race ./...` (24), plus postgres, Windows-subset and other jobs. `CONTRIBUTING.md`
"Before you push" (line 152): `gofmt -l .`, `go build ./...`, `go vet ./...`, `go test ./internal/flow ./internal/api
./internal/github ./internal/instance` plus every touched package. Depends on nothing else.

### Change

**flow** —
- `internal/flow/promotion_failure.go`: `PromotionFailuresAsk`; `PromotionFailure.AskID`; accessor
  `PromotionFailureAskAfter()`; default constant 15m and bounds 1m/7d; `RecordPromotionFailure` accepts `ask` and
  carries `AskID`; `ClearPromotionFailure` and `clearPromotionFailure` close the ask; `tickPromotionFailures` raises
  and closes asks (Assumption 5); question and refusal helpers.
- `internal/flow/state.go:49-58`: `AskPromotion AskType = "promotion"`; `sliceHistory` filter at `state.go:739`
  excludes `AskPromotion` like `AskReply`.
- `internal/flow/events.go:1133` (`case EvFlagRaised`): set `PromotionFailure.AskID` for an `AskPromotion` flag on a
  slice with a record.
- `internal/flow/review.go`: fields at `:312`/`:407`; `MergeWith` mode switch at `:585-590` accepts `ask` with the
  new message; ask-after range check on the partial (Assumption 2).
- `internal/flow/settings.go:172`: add `scalarSetting("review.promotion_failure_ask_after", ...)` beside
  `review.promotion_failures` (so `--inherit` and `sources` work).
- `internal/flow/commands.go`: `resolveFlag` refusal (`:1320` area); `raiseFlag` no timeout for `AskPromotion`
  (`:2703`).
- `internal/flow/slack_asks.go`: add `AskPromotion` to the post filter at `:173`; `tickWouldCloseFlag` (`:403`
  area) returns true for an `AskPromotion` flag whose slice has no record, is not `pr_open`, or whose mode is not
  `ask`.
- `internal/flow/proposals.go:325`: refuse `AskPromotion`.
- `internal/flow/rename_internal_test.go`: classify `PromotionFailure.AskID` (with the other flag-ID fields, e.g.
  near `TriageAsk.FlagID` at `:443`) and the new settings fields beside `ReviewSettings.PromotionFailures` (`:501`)
  and `PartialReviewSettings.PromotionFailures` (`:484`) as the inventory requires.

**cli** — `internal/cli/cli.go`: usage line at `:132` becomes `--promotion-failures off|record|ask`, plus a usage
line `workstream set NAME --promotion-failure-ask-after DURATION`; flag declared beside `promotion-failures` at
`:2754`, parsed like `hold-ask-after` (`:3006-3012`) into seconds and posted as
`promotion_failure_ask_after_seconds`. `internal/cli/mcp_write.go:586`: refuse `AskPromotion` with the refusal
string. `internal/cli/mcp_inbox.go:53`: `AskPromotion` has no tools. `internal/cli/serve_config_test.go:309`: add
`review.promotion_failure_ask_after` to the list beside `review.promotion_failures`.

**slack** — `internal/slack/asks.go:127-132`: hint for `AskPromotion`: "Fix the Metronome App's access or mark the
PR ready on GitHub; this ask closes by itself."

**github poller** — `internal/github/draft_promotion.go:102`: record when mode is not `off` (Assumption 9).

**Docs** — `docs/configuration.md:724-733`: extend the `promotion_failures` paragraph with `ask` and add the
`promotion_failure_ask_after` sentence(s) in the same style; `docs/runners.md:29` settings list gains
`review.promotion_failure_ask_after`; `docs/runners.md:1229-1235` Draft promotion paragraph gains the `ask`
behaviour; `SPEC.md:1449` sentence about `review.promotion_failures: record` extended with `ask`. Part 1's wording
for `record` is kept and the new text reads consistently with it.

### Files touched

`internal/flow/promotion_failure.go`, `internal/flow/promotion_failure_test.go`, `internal/flow/state.go`,
`internal/flow/events.go`, `internal/flow/review.go`, `internal/flow/settings.go`, `internal/flow/commands.go`,
`internal/flow/slack_asks.go`, `internal/flow/proposals.go`, `internal/flow/rename_internal_test.go`,
`internal/github/draft_promotion.go`, `internal/github/draft_promotion_test.go`,
`internal/github/draft_promotion_internal_test.go`, `internal/cli/cli.go`,
`internal/cli/mcp_write.go`, `internal/cli/mcp_inbox.go`, `internal/cli/promotion_failure_test.go`,
`internal/cli/serve_config_test.go`, `internal/slack/asks.go`, `internal/slack/asks_test.go`,
`docs/configuration.md`, `docs/runners.md`, `SPEC.md`. Not `ui/`, not `internal/instance/`.

## Order between repositories

Single repository; no ordering. Sequencing note only: the PR goes into review after #683.

## Requirements

- R1 (playlist-tech/metronome): `review.promotion_failures` accepts `ask` (previously refused); `off` stays the
  default/empty value; other values still refused with `review promotion_failures must be off, record or ask`;
  `workstream set NAME --promotion-failures ask` works.
- R2 (playlist-tech/metronome): new setting `review.promotion_failure_ask_after`, default 15m, 1m–7d inclusive,
  CodeInvalid outside, settable with `--promotion-failure-ask-after DURATION`, inheritable, reported in sources.
- R3 (playlist-tech/metronome): in `ask` mode the poller records failures exactly as in `record` (same events,
  `Since`, redaction, cap, generation IDs).
- R4 (playlist-tech/metronome) [approved-spec R4]: in `ask`, once the record is older than `ask_after` (and recorded
  checks are green and the item has an owner), the tick raises exactly one `promotion` ask to the item owner via the
  flag mechanism, which reaches Slack (`Engine.SlackAsks()`), naming `owner/repo#N`, the redacted reason and the two
  ways forward; it has no answer timeout, cannot be answered (engine, proposals, MCP, Slack), and does not block
  promotion or change slice status.
- R5 (playlist-tech/metronome): the ask is not raised in `record` or `off`; switching `ask`→`record` closes an open
  ask and keeps the record.
- R6 (playlist-tech/metronome): the ask closes itself (flag resolved, closed without answer) on every clear path:
  every reason accepted by `ClearPromotionFailure`, the tick safety-net clears, and the setting turned off via set
  and via inherit.
- R7 (playlist-tech/metronome): the "draft promotion not eligible" clear in `promoteDraft` is tested for a
  REVIEW-HOLD and for a MERGE-ASK making promotion ineligible (test only; no poller change).
- R8 (playlist-tech/metronome): with `off` or `record`, behaviour, emitted event bytes and replay are byte-identical
  to `main` at `c22b99c`, pinned by a test. Part 1's existing tests keep every assertion except exactly these, which
  asserted the part-1-only refusals this change lifts (the "Permitted part-1 test edits"):
  (a) `internal/flow/promotion_failure_test.go:78-84` (`TestPromotionFailureSettings`): the refused-values loop drops
  `"ask"` (keeps `"bogus"`) and expects the message `review promotion_failures must be off, record or ask`;
  (b) `internal/flow/promotion_failure_test.go:88-89`: the assertion that inheriting
  `review.promotion_failure_ask_after` is CodeInvalid is replaced by one that it succeeds;
  (c) `internal/cli/promotion_failure_test.go:29-33` (`TestWorkstreamSetPromotionFailuresFlag`): the loop drops
  `"ask"` and expects `promotion_failures must be off, record or ask`;
  (d) `internal/cli/promotion_failure_test.go:38-40`: the help check expects `--promotion-failures off|record|ask`
  and `--promotion-failure-ask-after` instead of their absence. No other line of a part-1 test is removed or
  changed.
- R9 (playlist-tech/metronome): docs (`docs/configuration.md`, `docs/runners.md` settings list and Draft promotion
  section, `SPEC.md:1449`) describe `ask` and `promotion_failure_ask_after` consistently with part 1; rename
  inventory covers the new fields.
- R10 (playlist-tech/metronome): CI passes; diff ≤1000 non-generated lines (aim ≤600), measured against `main`
  before the first push, stop and propose a split if over 1000; ONE PR opened as a draft and its draft state never
  set, re-applied or changed afterwards; body from `.github/PULL_REQUEST_TEMPLATE.md` keeping all headings
  (Summary, Files Changed, Security Impact, Decisions, Open questions); Summary cites AB#1606145, "part 2 of 2",
  part 1 merged as c22b99c, what it adds, off by default, turned on by a workstream setting change (the workstream
  owner's config); heading exactly `## Security Impact` with nothing appended, second option ticked, the line `The
  security impact is documented below`, then: GitHub error text is stored, shown and now included in an ask,
  redacted and capped at 300 runes; no Slack links; nothing organisation-specific; no new code comments beyond
  AGENTS.md's rule.

## Acceptance checks

All checks run in `playlist-tech/metronome`. Test names are created by this change unless noted "existing". Every
new test fails before the change (compile failure on new symbols or assertion failure) and passes after.

- A1 — R1 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureAskMode' -count=1` — `SetReviewSettings`
  with `ask` succeeds and `PromotionFailureMode()` returns `ask` from source `workstream`; `bogus` is refused with
  CodeInvalid and the message `must be off, record or ask`; inherit restores `off` from `built_in`.
- A2 — R2 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureAskAfterSettings' -count=1` — default
  accessor 15m from `built_in`; 60 and 604800 seconds accepted; 59, 0 and 604801 refused with CodeInvalid at
  `promotion_failure_ask_after` and no event; inherit restores 15m.
- A3 — R1, R2 — level 1 — `go test ./internal/cli -run 'TestWorkstreamSetPromotionFailureAskFlags' -count=1` —
  `workstream set default --promotion-failures ask` posts `{"promotion_failures":"ask"}`;
  `--promotion-failure-ask-after 1m` posts `{"promotion_failure_ask_after_seconds":60}`; an unparsable duration is a
  usage error with no post; `--inherit review.promotion_failure_ask_after` posts the inherit; help lists
  `--promotion-failures off|record|ask` and `--promotion-failure-ask-after`.
- A4 — R3 — level 1 — `go test ./internal/github -run 'TestPromotionFailureRecordsInAskMode' -count=1` — with a
  fake `DraftPromoter` in `ask` mode, history and mark errors each produce exactly one `promotion_failure_recorded`
  over three rounds, notes as in record mode.
- A5 — R4 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureAsk$' -count=1` — in `ask` with the
  default 15m: a tick at Since+14m59s raises nothing; at Since+15m exactly one `promotion` flag for the item owner,
  no timeout, question containing `acme/app#7`, the reason, `access` and `ready`; a later tick and a reason change
  raise no second flag and keep `AskID`; answering via `Engine.ResolveFlag` (`internal/flow/commands.go:1245`) returns CodeConflict with
  the refusal text; an answer proposal via `Engine.ProposeAction` (`internal/flow/proposals.go:275`) made with a verified sign-in is
  refused with CodeConflict containing `cannot take an answer proposal` (the `proposals.go:325` refusal, not the
  sign-in refusal); `Engine.SlackAsks()` includes the open ask (owner, question) with no
  answer action, and after the record clears reports it closed; with `ChecksGreen` false no ask is raised past
  ask_after; with a 1m ask_after the ask is raised at Since+1m; replay (reload from store) gives the same slice
  `PromotionFailure` (incl. `AskID`) and flag.
- A6 — R5 — level 1 — `go test ./internal/flow -run 'TestPromotionFailureNoAskUnlessAskMode' -count=1` — in `record`
  and in `off`-with-no-record, ticks far past 15m raise no `promotion` flag; `ask`→`record` closes the open ask
  (flag closed without answer) and keeps the record; back to `ask` raises no second ask for that record.
- A7 — R6 — level 1 — `go test ./internal/flow ./internal/github -run 'TestPromotionFailureAskClosesOnClear'
  -count=1` — with an open promotion ask, for each of the ten clear reasons via `ClearPromotionFailure`, the tick
  clears (slice left pr_open, PR missing, new head) and setting off via `SetReviewSettings` and via
  `InheritWorkstreamSettings`: one `promotion_failure_cleared` and the flag resolved closed-without-answer; in the
  github package, at least the poller clear paths (left draft, closed, promoted, converted to draft) close the ask
  end to end.
- A8 — R7 — level 1 — `go test ./internal/github -run 'TestPromoteDraftNotEligibleClears' -count=1` — a
  package-internal test (in `internal/github/draft_promotion_internal_test.go`, beside `TestPromoteDraftEligibility`,
  which already drives `promoteDraft` directly with its `"review hold"` and `"merge ask"` cases) calls
  `Poller.promoteDraft` with `promote_drafts: checks_green`, the eligible slice from `eligibleDraftSlice()` plus a
  `PromotionFailure` record for `acme/app#7` head `aaa` and a `PromotionFailureGen`, and (a) `sl.ReviewHold` set,
  (b) `sl.MergeAsk` set. For each: no `DraftHistory`/`MarkReadyForReview` call, and exactly one POST to
  `/v1/github/promotion-failure-cleared` (recorded through the poller's `Client`, e.g. an `api.Client` on an
  `httptest` server or recording transport) whose body is a `ClearPromotionFailureRequest` with reason
  `draft promotion not eligible`, the record's repo/number/head and the slice's gen. The test exercises the
  shipped clear at `internal/github/draft_promotion.go:92-94` and fails if that clear is removed or its reason
  changed. (A full poll round cannot reach either state on a draft PR — see Assumption 13 — so the check is at the
  `promoteDraft` level, the same level as part 1's eligibility tests.)
- A9 — R8 — level 1 — `go test ./internal/flow ./internal/github -run 'TestPromotionFailureRecordModeBytesUnchanged|TestPromotionFailureOffUnchanged|TestPromotionFailureRecords|TestPromotionFailureClears|TestPromotionFailureRecordIdempotent|TestPromotionFailureClearsInEngine' -count=1` —
  the new test, in `record` mode, records then clears a failure across ticks far past 15m and asserts the exact
  JSON bytes of the `promotion_failure_recorded` and `promotion_failure_cleared` event data against fixed expected
  strings equal to what `c22b99c` emits (no `ask_id` key), the event type sequence contains no `flag_raised` /
  `flag_resolved`, the slice JSON has no `ask_id`, and replay reproduces the state; the listed existing part-1
  tests pass, as do the edited `TestPromotionFailureSettings` (`go test ./internal/flow -run
  TestPromotionFailureSettings -count=1`) and `TestWorkstreamSetPromotionFailuresFlag` (`go test ./internal/cli -run
  TestWorkstreamSetPromotionFailuresFlag -count=1`); `git diff c22b99c -- internal/github/draft_promotion_test.go
  internal/github/draft_promotion_internal_test.go | grep -c '^-[^-]'` prints 0; and in
  `git diff c22b99c -- internal/flow/promotion_failure_test.go internal/cli/promotion_failure_test.go` every removed
  line lies inside the four ranges (a)–(d) of R8 (reviewer and builder check this by reading the diff hunks). Existing
  `go test ./internal/flow -run TestAIReviewerCheckRunsReplay` (`internal/flow/ai_reviewer_check_runs_test.go:53`)
  passes with its golden bytes unchanged.
- A10 — R4 — level 1 — `go test ./internal/slack ./internal/cli -run 'TestPromotionAsk' -count=1` — the Slack text
  for an `AskPromotion` ask carries the hint `this ask closes by itself` and no `metronome answer` hint;
  `inboxTools` returns no tools for it; the MCP answer path refuses it with the refusal string.
- A11 — R9 — level 1 — `go test ./internal/flow -run 'TestRename' -count=1` passes (existing,
  `internal/flow/rename_internal_test.go:50,567`); `for f in docs/configuration.md docs/runners.md SPEC.md; do grep
  -q promotion_failure_ask_after "$f" || exit 1; done` exits 0; `grep -q 'promotion_failures: ask' docs/runners.md
  && grep -q 'promotion_failures: ask' SPEC.md && grep -q '`ask` also raises' docs/configuration.md` exits 0 (the
  docs name the ask mode in these exact phrasings: runners.md and SPEC.md say `review.promotion_failures: ask`,
  configuration.md's `promotion_failures` paragraph says "`ask` also raises ...").
- A12 — R10 — level 2 — `test -z "$(gofmt -l .)" && go build ./... && go vet ./... && go test -race ./...` pass
  locally and the PR's GitHub Actions `ci.yml` checks are green; `git diff --stat c22b99c` measured before the first
  push shows ≤1000 non-generated changed lines; the PR is a draft; its body has every template heading, a line that
  is exactly `## Security Impact`, the second option ticked, `The security impact is documented below`, AB#1606145,
  `part 2 of 2`, `c22b99c`, and no `slack.com` link; `git grep -n -i` on the diff finds no organisation-specific
  names.

## Builder notes (from approved review round 2)

1. A5's proposal refusal must be exercised with a verified sign-in so it hits the `proposals.go:325` refusal
   (CodeConflict `cannot take an answer proposal`), not the earlier sign-in refusal.
2. When `RecordPromotionFailure` replaces a record for a different PR or head (`SamePR` false), it closes the
   slice's open `AskPromotion` flag (`closeOpenFlags`, reason `new head`) before emitting the new record, whose
   `AskID` is empty. With no open flag this emits nothing, so `off`/`record` bytes are unchanged.
3. `RecordPromotionFailure` carries `AskID` forward on a reason change only while the effective mode is `ask`; in
   `record` mode the emitted record never has `ask_id`, so record-mode event bytes stay identical to `c22b99c` even
   for a workstream that used `ask` before. (Assumption 4 is refined accordingly: after `ask`→`record`→reason change
   →`ask`, that record may get one new ask.) A9's record-mode byte test also covers an `ask`→`record` switch followed
   by a reason change.

## Out of scope

- `ui/` (board card) changes; instance-config (`internal/instance/config.go`) wiring.
- Any change to how draft promotion works (eligibility, keys, retry cadence, note text) or to what part 1 shipped
  for `off`/`record`.
- Answering the promotion ask; editing an open ask's text on reason change.
- Changing PR draft state anywhere other than the existing promotion; this run never converts, re-drafts or
  readies a PR.
