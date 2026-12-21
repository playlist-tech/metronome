# cg-0c87fe8e — record why the poller holds a green draft (`promotion_hold`)

Repository: `playlist-tech/metronome` (the only repository). Base: `main` at `32f06e5`. Work item: AB#1606145.
CI: GitHub Actions, `.github/workflows/ci.yml`, 7 PR jobs: `test (ubuntu-latest)`, `test (macos-latest)`,
`azure-cli`, `windows`, `postgres`, `helm`, `browser`.

## Ask

With `review.promote_drafts: checks_green` and `review.promotion_failures` set to `record` or `ask`, whenever the
poller does not attempt a draft promotion for a slice that is `pr_open` on an open draft PR, record the specific
condition that held it; show it in `metronome status S` and the board JSON; emit an event the first time and
again only when the reason changes; clear it when promotion is attempted or the slice no longer qualifies. `ask`
mode raises its owner ask only for failed attempts. With `promotion_failures: off`, behaviour, serialized events
and every `internal/flow/testdata` golden are byte-identical (stop and report if a golden would change). Any new
event is forward-only with a note in `docs/operations.md`. Docs: `docs/configuration.md` `promotion_failures`
entry and `SPEC.md`, current behaviour only. Tests fail first, drive the poller through its public interface,
assert the reason a user reads back from status, include an I220.1-shaped case (green draft, nothing obviously
wrong). Keep replay identical. Map the follow-path early returns and list them in the PR body. Name, from the
code alone, the conditions that most likely hold I220.1. Measure the diff before the first push; over ~400
non-generated lines (tests and docs count) means propose a split and wait. One **draft** PR, one Security Impact
box ticked, no Slack links. Report PR, head, the 7 CI jobs and the line count. The user merges.

### Answers carried from the earlier spec rounds (cg-0aec2ad0, cg-cd2964f2)

1. Triage ask: `endTriageAsk` (`internal/github/review_triage.go:313`, draft clear at :335) returns the refreshed
   slice and `internal/github/poll.go:530` reassigns `sl`, so the open triage ask is unreachable on a draft. List
   it as unreachable, test that it is cleared, unit-test its reason text.
2. Review hold: `refresh()` (poll.go:632) rereads the slice after a successful clear, so the same-poll case
   promotes. Keep only the 409 case: a 409 on `review-hold-cleared` (`postReviewHold`, review_hold.go:166/171)
   leaves the slice held for good, so record `review hold` for it. Do not change the clear path
   (`endReviewHold`, review_hold.go:115).
3. Fold in: the docs check accepting "new" for the existing "new head" reason, and the `--promotion-failures` help
   line (`internal/cli/cli.go:151`) mentioning held reasons.
4. Design confirmed: a separate `promotion_hold` record with `promotion_hold_recorded` / `promotion_hold_cleared`
   events; nothing raises an ask for a held reason; the hold stores the live head; `off` byte-identical;
   `workstream ready` deferred to a later split; the not-recorded paths listed in the PR body.
5. Stale-hold fix (required this round): record `moved back to draft` when a settled promotion is skipped; clear
   the hold when the promotion goes through; cover the clears for `promote_drafts` off and for a `DraftHistory`
   error. With `review.promotion_failures: off`, none of these paths writes a record or event; goldens stay
   byte-identical.
6. Also accepted: unit-test `head mismatch` and `live checks not green` and list them in the PR body; count
   `moved back to draft` as a held reason; tests and docs count toward ~400 lines.

## Assumptions

- AS1: No questions this round; new uncertainty is recorded here.
- AS2: Record shape: `Slice.PromotionHold *PromotionHold` (`json:"promotion_hold,omitempty"`) and
  `Slice.PromotionHoldGen int` (`json:"promotion_hold_gen,omitempty"`) next to `PromotionFailure`
  (`internal/flow/state.go:410`). `PromotionHold` holds `repo`, `number`, `head` (the **live** head,
  `snap.HeadSHA`, per answer 4), `reason`, `since`. Requests `RecordPromotionHoldRequest` /
  `ClearPromotionHoldRequest` with `RequestID()` via `holdRequestID` (`internal/flow/review_hold.go:92`), routes
  `POST /v1/github/promotion-hold` and `POST /v1/github/promotion-hold-cleared` next to
  `internal/api/server.go:902-906`. Reason for a sibling, not reuse: `promotion_failure` drives the `promotion`
  ask (`internal/flow/slack_asks.go:438`, `tickPromotionFailures` in `internal/flow/promotion_failure.go:204`),
  its path is limited to history/mark, and its wording says "failure"; reuse would need carve-outs in each.
  Omitempty fields keep off-mode JSON and goldens identical.
- AS3: Reason strings are fixed user-facing constants in `internal/flow` (exact wording is the builder's call), one
  per condition, first failing condition in `draftPromotionEligible` order
  (`internal/github/draft_promotion.go:58`) wins: `head mismatch`, `checks not recorded`, `recorded checks not
  green`, `live checks not green`, `adopted`, `slice not pr_open` (only reachable as a clear), `run in flight`,
  `review hold`, `merge ask`, `merge hold`, `auto-merge hold`, `auto-merge veto`, `triage ask open`, `amend hold`,
  `review asks open: <ids>` (redacted and capped like `PromotionFailureReason`), plus `moved back to draft`.
- AS4: `draftPromotionWaitsOnChecks` (draft_promotion.go:78) and the existing keep-on-checks behaviour of
  `promotion_failure` (`TestPromotionFailureClearsKeepRecordOnChecksAlone`) are unchanged; checks-only holds are
  still recorded as a hold reason.
- AS5 (stale-hold fix): `DraftPromotionTracker` (draft_promotion.go:19) gains a way to tell a **settled** key
  from one **already attempted this poll** (e.g. a `settled(key)` method or a richer `begin` result). In
  `promoteDraft`, when the slice is eligible and the key is settled, the poller records `moved back to draft`
  (replacing any earlier reason; no event if that is already the reason). This also replaces a stale earlier
  reason such as `review asks open` once it stops holding. When the key was only attempted this poll, nothing is
  written. The `converted` branch (draft_promotion.go:111) also records `moved back to draft`.
- AS6 (clears): `promotion_hold_cleared` is posted by the poller when (a) promotion is attempted:
  `MarkReadyForReview` is called (success → reason `promoted`; failure → the `promotion_failure` path takes over),
  or `DraftHistory` errors (the `promotion_failure` history path takes over); (b) `promote_drafts` is not
  `checks_green` or no promoter is wired (top of `promoteDraft`, draft_promotion.go:88); (c) the PR leaves draft,
  closes, merges or is missing, via an `endPromotionHold` call in the follow path next to `endPromotionFailure`
  (poll.go:596-597), mirroring `endPromotionFailure` (draft_promotion.go:147). The engine tick (next to
  `d.tickPromotionFailures()`, `internal/flow/commands.go:2899`) clears a hold when the slice leaves `pr_open`,
  `promote_drafts` leaves `checks_green`, or the mode is `off`.
- AS7 (off mode): every poller record/clear post for holds is gated on
  `review.PromotionFailureMode() != flow.PromotionFailuresOff`; with `off` the poller posts nothing new. The only
  way a hold can exist under `off` is one recorded while the mode was `record`/`ask`; the tick's clear for it is
  the only hold event under `off` and cannot occur for a workstream that was always `off`, so goldens and
  off-from-the-start event streams are byte-identical. `Engine.RecordPromotionHold` also rejects the request with
  no event when the slice's workstream has mode `off` or `promote_drafts` is not `checks_green`, closing the race
  between the poller's settings read and its post.
- AS12 (head change, follows the ask's "again only when the reason changes"): the hold's `head` is the live head
  at the poll that recorded the current reason. A live-head change with an unchanged reason emits no event and
  leaves the record as is; status and the board label it as the head the reason was recorded at (e.g.
  `... held since <time> at <short head>: <reason>`). `Engine.RecordPromotionHold` checks repo and number against
  the slice's recorded PR (`sl.MatchesPR`) but does **not** require the head to equal the slice's recorded head,
  so a `head mismatch` hold is accepted; it does not reuse `onReviewHoldHead`.
- AS13 (lag after promotion): the tracker remembers whether a key was settled by a successful
  `MarkReadyForReview` or by a convert-to-draft. For a key settled by a successful mark whose PR still shows as a
  draft, the poller (mode `record`/`ask` only) calls `DraftHistory`; only a convert-to-draft event records
  `moved back to draft` (and re-settles the key as converted, so no further calls); no event or an error writes
  nothing that poll (GitHub lag). A key settled by convert-to-draft records `moved back to draft` directly.
- AS8: Follow-path early returns that end in tracker/GitHub errors (`cachedSlice` error poll.go:329, PR lookup
  errors ~poll.go:455-470, deferred merge-identity nil/unknown ~poll.go:473-488, `!triageCurrent` poll.go:531,
  `endReviewHold` false poll.go:593, `refresh()` failures before :636, `ok == false` from `recordActions`) cannot
  write reliably and are listed in the PR body as not recorded. The `held != nil` ready-for-review branch is
  unreachable on a draft (`internal/github/reconcile.go:469` requires `!snap.Draft`). The silent
  `deferred && !replacement && ... !matchesMergePR` return (poll.go:491) is recorded only if it fits the line
  budget, otherwise listed as not recorded. `p.Drafts == nil` (the source is not a `DraftPromoter`,
  `internal/cli/cli.go:2601`) is treated as a clear (b), not a hold.
- AS9: ~400 lines = added+removed lines of `git diff --shortstat origin/main`, tests and docs included. Over that,
  the builder does not push or open a PR and returns a proposed split (record + status first, `workstream ready`
  later); the conductor relays it.
- AS10: PR text stays generic (AGENTS.md "Keep it generic"): describe the dev case as "a green draft" with no
  environment names; AB#1606145 is referenced as asked.
- AS11: Conductor's read of I220.1 from code alone (builder confirms or corrects in the PR body): with 22/22
  visible checks green, recorded head = live head, no convert-to-draft event, `pr_open`, no run, the likeliest
  silent holds are (1) `snap.HeadChecks != ChecksSuccess` on the live head although every visible check is green:
  `HeadChecks` comes from required-check reading with `ApprovalChecks`/`AIReviewerCheckRuns` (poll.go:498-499), so a
  required approval or AI-reviewer check run that is missing or pending holds it (surfaces as `recorded checks not
  green` or `live checks not green`); (2) an open review ask (`target.AskIDs`, poll.go:346-350) or a merge
  ask/hold or auto-merge hold/veto; (3) a review hold that survived a 409 on `review-hold-cleared`; (4) the
  deferred merge-identity return (poll.go:491); (5) a settled tracker key in a long-running poller (now
  `moved back to draft`).

## Change — `playlist-tech/metronome`

Files (expected; the builder may adjust within the same areas):
- `internal/flow/promotion_hold.go` (new): reason constants, `PromotionHold`, requests, `Engine.RecordPromotionHold`,
  `Engine.ClearPromotionHold`, `applyPromotionHold`, `tickPromotionHolds`.
- `internal/flow/state.go` (:410), `internal/flow/events.go` (apply case next to :511), `internal/flow/commands.go`
  (tick next to :2899), `internal/flow/rename.go` (:268) and `internal/flow/item_dependencies.go` (:266): mirror
  `PromotionFailure` handling for the new record. Applying a hold event does not bump `Slice.Version` (like
  `applyPromotionFailure`), so `draftPromotionKey` is unchanged by a hold.
- `internal/api/server.go`: two routes next to :902-906.
- `internal/github/draft_promotion.go`: reason function (same order as `draftPromotionEligible`), tracker
  settled/attempted distinction, `promoteDraft` (:87) records/clears per AS5/AS6, `recordPromotionHold`,
  `clearPromotionHold`, `endPromotionHold`; all gated per AS7.
- `internal/github/poll.go`: one `endPromotionHold` call next to `endPromotionFailure` (:596-597). No change to
  `endReviewHold`, `endTriageAsk` or other clear paths.
- `internal/cli/criteria.go` (status lines near :209): e.g. `I1.1: draft promotion held since <RFC3339>: <reason>
  (acme/app#7)`.
- `internal/cli/cli.go:151`: help line mentions held reasons.
- Tests: `internal/github/draft_promotion_test.go` (poller-driven via `newPromotionFailureRig` :264,
  `recordMode` :311, `askMode` :569, `greenDraft` :44, `fakePromoter` with `converted` :21),
  `internal/github/draft_promotion_internal_test.go` (reason function), `internal/flow/promotion_hold_test.go`
  (new), `internal/flow/promotion_docs_test.go` (new, `TestConfigurationDocNamesPromotionReasons`),
  `internal/cli/promotion_failure_test.go` (status + board JSON, like `TestStatusShowsPromotionFailure` :47).
- Docs: `docs/configuration.md` (`promotion_failures` entry :750-768), `SPEC.md` (:1994 paragraph),
  `docs/runners.md` (promotion-failure paragraph :1308-1313, one sentence on holds),
  `docs/operations.md` (forward-only note after the promotion-failure paragraphs :184-204, same style).

Depends on: nothing.

## Order between repositories

Single repository; no ordering.

## Requirements

- R1 (metronome): With `checks_green` and mode `record`/`ask`, for a `pr_open` slice on its open draft PR where
  `promoteDraft` does not attempt promotion, the poller records `promotion_hold` with the first held condition
  (AS3) and the live head. `head mismatch` and `live checks not green` are normally masked by `recordActions` +
  `refresh()` (poll.go:592-632); they are covered by a unit test of the reason function and listed in the PR
  body (a poller case only if the builder finds a reachable path). Open triage ask is unreachable (R7).
- R2 (metronome): Stale-hold fix (AS5, AS13): a settled key on an eligible draft records `moved back to draft`,
  replacing any earlier reason (for a mark-settled key only once `DraftHistory` confirms a convert-to-draft); the
  `converted` branch records the same; attempted-this-poll writes nothing.
- R3 (metronome): Events: `promotion_hold_recorded` the first time and again only when the reason changes (a
  live-head change alone emits nothing, AS12);
  `promotion_hold_cleared` on every AS6 trigger, including a successful promotion, `MarkReadyForReview` failure,
  `DraftHistory` error, `promote_drafts` off, PR not draft/closed/merged/missing, slice leaving `pr_open`, mode
  `off` (tick).
- R4 (metronome): The hold shows in `metronome status S` (text and `--json`) and the board JSON as
  `promotion_hold` with reason, since, repo, number, head.
- R5 (metronome): `ask` mode raises the `promotion` ask only for `promotion_failure`; a hold never raises an ask.
- R6 (metronome): With `promotion_failures: off`, no hold request is posted by any poller path (including R2 and
  the R3 clears) and no new event is written, except the tick's `promotion_hold_cleared` for a hold recorded
  earlier under `record`/`ask` (AS7), which cannot occur in a workstream that was always `off`; every file in `internal/flow/testdata` is byte-identical to `main`;
  replay is identical; existing tests pass unchanged.
- R7 (metronome): Review hold surviving a 409 on `review-hold-cleared` records `review hold`; an open triage ask
  on a draft is cleared before promotion (listed unreachable) and its reason text is unit-tested.
- R8 (metronome): Docs: `docs/configuration.md` `promotion_failures` entry, `SPEC.md` and `docs/runners.md` (:1308) describe the hold record
  and events as current behaviour; `docs/operations.md` names `promotion_hold_recorded` and
  `promotion_hold_cleared` as forward-only in that file's style; `--promotion-failures` help mentions held
  reasons; a new docs test checks every promotion-failure clear reason and hold reason is named in
  `docs/configuration.md`, accepting "new" for "new head".
- R9 (metronome): An I220.1-shaped case is tested, and the PR body states its reason and the likeliest conditions
  holding I220.1 from code alone (AS11).
- R10 (metronome): Follow-path early returns that skip `promoteDraft` for such a slice are mapped and listed in
  the PR body, recorded or not and why (AS8).
- R11 (metronome): Diff measured before first push; over ~400 lines → no push, proposed split. Otherwise one
  draft PR from the template, exactly one Security Impact box ticked, Decisions and Open questions headings, no
  Slack links, AB#1606145, generic wording. The builder's result reports the PR url, its head SHA, the line count,
  and the conclusion of each of the 7 CI jobs by name.

## Acceptance checks

Every `go test -run` check below is run with `-v`; each test it names that this change creates must appear as
`--- PASS: <name>` (an unmatched pattern is a failure), and each new test is shown failing or not compiling on
`main` before the code change.

- A1 (R1, metronome, level 1): `go test ./internal/github -run 'TestPromotionHold'` — table test through
  `Poller.Once` (rig `newPromotionFailureRig`), one case per poller-reachable condition (checks not recorded,
  recorded checks not green, adopted, run in flight, review hold, merge ask, merge hold, auto-merge hold,
  auto-merge veto, amend hold, review asks open); each asserts the reason read back from the slice on the board /
  `status` and one `promotion_hold_recorded`; plus `go test ./internal/github -run 'TestPromotionHoldReason'`
  (internal test) asserting every reason constant including `head mismatch`, `live checks not green`,
  `triage ask open`. Written first and shown failing on `main`. Expected: PASS.
- A2 (R2, metronome, level 1): `go test ./internal/github -run 'TestPromotionHoldMovedBackToDraft'` — (a)
  `fakePromoter{converted: true}` → `moved back to draft`; (b) a hold `review asks open` recorded, then the asks
  close while the key is settled by convert-to-draft → reason becomes `moved back to draft` on the next poll
  (a new recorded event; assert the reason change, not an absolute count), not left stale; (c) further polls emit no event; (d) after a successful promotion a
  snapshot that still shows draft with no convert-to-draft event records nothing, and with a convert-to-draft
  event records `moved back to draft`. Expected: PASS.
- A3 (R3, metronome, level 1): `go test ./internal/github -run 'TestPromotionHold(Events|Clears)'` — three polls,
  unchanged reason → 1 recorded event; reason change → 2; each R3 trigger (promoted, mark failure, DraftHistory
  error, `promote_drafts` off, not draft, closed, merged, missing) → `promotion_hold_cleared` and nil record; a
  live-head change with the same reason → no new event and the record unchanged (AS12); and
  `go test ./internal/flow -run 'TestPromotionHold'` for the tick clears (left `pr_open`, mode `off`,
  `promote_drafts` off). Expected: PASS.
- A4 (R4, metronome, level 1): `go test ./internal/cli -run 'TestStatusShowsPromotionHold'` — `status I1.1` text
  contains `draft promotion held` and the reason; `status I1.1 --json` and the board JSON contain
  `"promotion_hold"`. Expected: PASS.
- A5 (R5, metronome, level 1): `go test -v ./internal/github -run 'TestPromotionHoldAskMode'` and
  `go test -v ./internal/flow -run 'TestPromotionHoldNoAsk'` — both tests are created by this change and must
  appear as `--- PASS` in the `-v` output; in `ask` mode a hold older than `promotion_failure_ask_after` (engine
  tick run past the threshold) raises no `flag_raised` and no `promotion` ask, while a failure in the same rig
  still does. Expected: both names PASS; shown failing (or not compiling) on `main`.
- A6 (R6, metronome, level 1): `git diff --exit-code origin/main -- internal/flow/testdata` (no output);
  `go test ./internal/flow ./internal/github` (whole packages, replay and golden tests included) passes; and
  `go test -v ./internal/github -run 'TestPromotionHoldOff'` shows `--- PASS: TestPromotionHoldOff` (created by
  this change, fails or does not compile on `main`); plus `go test -v ./internal/flow -run
  'TestPromotionHoldRejectedWhenOff'` (engine rejection, AS7). `TestPromotionHoldOff` drives each R1/R2/R3 poller path in `off` mode (including `converted`, settled
  key, `promote_drafts` off, DraftHistory error) and asserts no `/v1/github/promotion-hold*` post and no
  `promotion_hold_*` event (it inspects every posted path and every event type, not only failure ones).
  Expected: empty diff, all named tests PASS.
- A7 (R7, metronome, level 1): `go test ./internal/github -run 'TestPromotionHold(ReviewHold|Triage)'` — 409 on
  `review-hold-cleared` → reason `review hold`; an open triage ask on a draft is closed and promotion attempted
  that poll. Expected: PASS.
- A8 (R8, metronome, level 1): `go test ./internal/flow -run 'TestOperationsDoc|TestConfigurationDocNamesPromotionReasons'`
  (`TestOperationsDocCoversEventTypes`, `internal/flow/operations_doc_coverage_test.go:157`; the second test is
  created by this change); manual read of the three doc files and the help line. Expected: PASS; docs describe
  current behaviour only.
- A9 (R9, metronome, level 1): `go test ./internal/github -run 'TestPromotionHoldGreenDraft'` — I220.1-shaped
  slice (green draft, recorded head = live head, no convert event, `pr_open`, no run, `record` mode); asserts the
  specific reason read back via status/board. Expected: PASS, and the PR body names it.
- A10 (R10, R11, metronome, level 2): PR body review — mapped early returns, Decisions, Open questions, exactly one
  Security Impact box ticked, no `slack.com` link, `AB#1606145`, PR is a draft; `git diff --shortstat origin/main`
  reported. Expected: all present; ≤ ~400 lines or no push.
- A11 (R1–R9, metronome, level 2): CI on the PR: `gofmt -l .` empty, `go build ./...`, `go vet ./...`, and all 7
  jobs in `.github/workflows/ci.yml` (`test` ubuntu + macos, `azure-cli`, `windows`, `postgres`, `helm`,
  `browser`) green; the builder reports the PR head SHA and each job's name and conclusion. Expected: 7/7
  success at the reported head.

## Out of scope

- `workstream ready` reporting of holds (later split).
- Any change to `endReviewHold`, `endTriageAsk` or other existing clear paths, or to off-mode behaviour.
- Raising any ask for a hold; changing `promotion_failure` semantics, `draftPromotionWaitsOnChecks` or the
  `promotion` ask.
- Recording holds on paths that end in poll errors (AS8).
- Marking the PR ready or merging (the requester does both).
