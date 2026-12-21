# cg-cd2964f2 — record why the poller holds a green draft (`promotion_hold`)

Repository: `playlist-tech/metronome` (the only repository). Base: `main` at `32f06e5`. Work item: AB#1606145.
CI: GitHub Actions, `.github/workflows/ci.yml`, 7 PR jobs: `test (ubuntu-latest)`, `test (macos-latest)`,
`azure-cli`, `windows`, `postgres`, `helm`, `browser`.

## Ask

With `review.promote_drafts: checks_green` and `review.promotion_failures` set to `record` or `ask`, when the
poller does not attempt a draft promotion for a slice that is `pr_open` on an open draft PR, record the specific
condition that held it, show it in `metronome status S` and the board JSON, emit an event the first time and
again only when the reason changes, and clear it when promotion is attempted or the slice no longer qualifies.
`ask` mode raises its owner ask only for failed attempts. With `promotion_failures: off` behaviour, serialized
events and every `internal/flow/testdata` golden are byte-identical. Docs: `docs/configuration.md`
`promotion_failures` entry, `SPEC.md` where the record/events are described, `docs/operations.md`
forward-only note. Tests fail first, drive the poller through its public interface, include an I220.1-shaped
case (green draft, nothing obviously wrong). Open one **draft** PR. Measure the diff before the first push;
over ~400 non-generated lines means propose a split and stop. Tick one Security Impact option. No Slack links.

### Answers given in the ask (from the requester's read of `internal/github` at 32f06e5)

1. Triage ask: `endTriageAsk` (`internal/github/review_triage.go:313`) clears an open triage ask when the PR is a
   draft and returns the refreshed slice; `internal/github/poll.go:530` reassigns `sl`. List it as unreachable on
   a draft, test that it is cleared, unit-test its reason text.
   Review hold: decide whether to record the review-hold reason when `promoteDraft` sees it (tested through the
   poller), or say why not. Do not change the clear path (`endReviewHold`, `internal/github/review_hold.go:115`).
2. Fold in: a docs check that accepts "new" for the existing "new head" clear reason, and the
   `--promotion-failures` help line (`internal/cli/cli.go:151`) mentioning held reasons.
3. Design accepted: a separate `promotion_hold` record and events, nothing raising an ask, `off` byte-identical,
   `workstream ready` deferred to a later split, not-recorded paths listed in the PR body.

### Conductor's verification of answer 1 (evidence at 32f06e5)

- Triage: confirmed. `endTriageAsk` clears when `snap.Draft` (review_triage.go:335) and returns `cachedSlice`.
- Review hold, same-poll claim: **not confirmed**. `endReviewHold` (poll.go:593) posts `review-hold-cleared` via
  `postReviewHold` → `trackerPost` (poll.go:1224), which sets `res.round.stale = true` whenever the post returns
  events or errors. Before `promoteDraft` (poll.go:636) the follow path calls `refresh()` (poll.go:632), which
  calls `cachedSlice` → `freshSlice` on a stale round, so `sl.ReviewHold` is already nil on the poll whose clear
  succeeded. Promotion is attempted that same poll.
- Review hold, 409 claim: **confirmed**. `postReviewHold` (review_hold.go:164) turns a 409 into a note and returns
  `ok=false`; `endReviewHold` ignores that and returns true. The hold survives, `promoteDraft` sees `ReviewHold`
  and returns silently, every poll.
- Decision: record the `review hold` reason when `promoteDraft` sees one (it covers the 409-surviving case and any
  other way a hold is present on a draft). Test it through the poller with a 409 on `review-hold-cleared`, and
  add the same-poll successful-clear case asserting promotion is attempted that poll and no hold is recorded.
  The clear path is not changed.

## Assumptions

- AS1: No questions this round: the requester's answers cover the design; new uncertainty is recorded here.
- AS2: The record is a sibling of `promotion_failure`: `Slice.PromotionHold *PromotionHold`
  (`json:"promotion_hold,omitempty"`) and `Slice.PromotionHoldGen int` (`json:"promotion_hold_gen,omitempty"`),
  events `promotion_hold_recorded` / `promotion_hold_cleared`, routes `POST /v1/github/promotion-hold` and
  `POST /v1/github/promotion-hold-cleared`. Reason: `promotion_failure` drives the `promotion` ask
  (`tickPromotionFailures`, `slack_asks.go:438`), its `Path` is validated to `history|mark`, and
  `workstream ready`/status wording says "failing"; reusing it would need a carve-out in each. Omitempty fields
  keep `off` state JSON and goldens identical.
- AS3: Reason strings are fixed, user-facing constants in `internal/flow` (one per condition), e.g.
  `head mismatch`, `checks not recorded`, `recorded checks not green`, `live checks not green`, `run in flight`,
  `adopted`, `review hold`, `merge ask`, `merge hold`, `auto-merge hold`, `auto-merge veto`, `triage ask open`,
  `amend hold`, `review asks open` (with IDs appended, redacted and capped at 300 runes like
  `PromotionFailureReason`), `merge identity mismatch` (poll.go:492). Exact wording is the builder's call; the
  first failing condition in `draftPromotionEligible` order wins.
- AS4: "Checks not green on the live head" is still a held reason, but the existing `promotion_failure`
  keep-on-checks behaviour (`draftPromotionWaitsOnChecks`, test `TestPromotionFailureClearsKeepRecordOnChecksAlone`)
  stays unchanged.
- AS5: The hold clears (`promotion_hold_cleared`) when `promoteDraft` attempts promotion (`MarkReadyForReview`
  is called, or `DraftHistory` errors and the existing failure path records), is replaced by `moved back to draft`
  when `DraftHistory` reports a convert-to-draft event, when the PR leaves draft/closes/merges/disappears
  (`endPromotionHold` in the follow path), when the slice leaves `pr_open`, when the setting becomes `off` or
  `promote_drafts` leaves `checks_green` (tick, like `tickPromotionFailures`), and when the slice's recorded head
  moves off the record's head (tick). The live head differing from the recorded head is the `head mismatch` hold. Only one record per slice; a changed reason re-emits
  `promotion_hold_recorded`.
- AS6: The in-memory `DraftPromotionTracker.begin` returning false (already settled or attempted this poll) writes
  nothing and leaves any existing hold as is; after a convert-to-draft the `moved back to draft` hold therefore
  persists without further events, and a restarted poller re-derives the same reason (no event).
- AS7: Follow-path early returns that happen on tracker/GitHub errors (cachedSlice error poll.go:329, lookup error
  ~poll.go:459, deferred merge-identity errors/nil ~poll.go:470-485, `!triageCurrent` poll.go:532,
  `endReviewHold` false poll.go:594, `refresh()` failures poll.go:618/627/633, `ok == false` from `recordActions`)
  surface as poll errors and cannot write reliably; they are listed in the PR body as not recorded. The
  ready-for-review `held != nil` branch is unreachable on a draft (`internal/github/reconcile.go:469` requires `!snap.Draft`).
  The silent `deferred && !replacement && !matchesMergePR` return (poll.go:492) is recorded if it fits the line
  budget, otherwise listed as not recorded.
- AS8: "~400 non-generated lines" counts added+removed lines in the PR diff including tests and docs, excluding
  nothing (no generated files expected). If the measured diff exceeds ~400, the builder does not push, does not
  open a PR, and returns with a proposed split (record + status first, `workstream ready` later); the conductor
  reports that to the requester.
- AS9: The PR title/body stay generic (public repo, AGENTS.md "Keep it generic"): describe the dev case as "a
  green draft" without environment names; AB#1606145 is kept as the requester asked.
- AS10: Conductor's read of I220.1 from code alone (builder confirms or corrects in the PR body): given 22/22
  green, matching head, no convert-to-draft, `pr_open`, no run, the remaining silent holds most likely are
  (a) live `snap.HeadChecks != ChecksSuccess` although every visible check is green (it would surface as
  `recorded checks not green`, since the `checks` action copies it before `promoteDraft`) — `HeadChecks` comes from
  required-check reading with `ApprovalChecks`/`AIReviewerCheckRuns` (poll.go:498) and can be pending/none;
  (b) an open review ask (`target.AskIDs`, poll.go:346) or merge ask/hold; (c) a review hold that survived a
  409 on `review-hold-cleared`; (d) `sl.PR.ChecksRecorded/ChecksGreen` stale on the recorded side;
  (e) the deferred merge-identity return (poll.go:492) when `land_older_first` is on.

## Change — `playlist-tech/metronome`

Files (expected; builder may adjust within the same areas):
- `internal/flow/promotion_hold.go` (new): constants, `PromotionHold`, `RecordPromotionHoldRequest`,
  `ClearPromotionHoldRequest` (+ `RequestID()` via `holdRequestID`, `internal/flow/review_hold.go:92`),
  `Engine.RecordPromotionHold`, `Engine.ClearPromotionHold`, tick clearing, `applyPromotionHold`.
- `internal/flow/state.go`: `PromotionHold`, `PromotionHoldGen` on `Slice` next to `PromotionFailure` (:410).
- `internal/flow/events.go`: apply case next to :511.
- `internal/flow/commands.go`: tick call next to `d.tickPromotionFailures()` (:2899).
- `internal/flow/rename.go` (:268) and `internal/flow/item_dependencies.go` (:266): mirror `PromotionFailure`
  handling for the new record.
- `internal/api/server.go`: two routes next to :902-906.
- `internal/github/draft_promotion.go`: a function returning the first held condition (same order as
  `draftPromotionEligible` :58), `promoteDraft` (:87) records/clears the hold when `PromotionFailureMode() != off`
  and `PromoteDrafts == checks_green`; nothing is written when off.
- `internal/github/poll.go`: one `if ok && observed.PromotionHold != nil { p.endPromotionHold(...) }` call next to
  `endPromotionFailure` (:596), where `endPromotionHold` (in draft_promotion.go) mirrors `endPromotionFailure`
  (draft_promotion.go:147) for PR missing/merged/closed/not draft; plus the poll.go:492 path only if recorded. No
  change to `endReviewHold`, `endTriageAsk` or any existing clear path. In `off` mode no slice carries a hold, so
  the new call never runs.
- `internal/cli/criteria.go` (writeSync :205): a status line such as
  `I1.1: draft promotion held since <RFC3339>: <reason> (acme/app#7)`.
- `internal/cli/cli.go:151`: help line mentions held reasons.
- Tests: `internal/flow/promotion_docs_test.go` (new, `TestConfigurationDocNamesPromotionReasons`),
  `internal/github/draft_promotion_test.go` (poller-driven, using `newPromotionFailureRig` :264,
  `recordMode` :311, `askMode` :569, `greenDraft` :44), `internal/flow/promotion_hold_test.go` (new) or
  `internal/flow/promotion_failure_test.go`, `internal/cli/promotion_failure_test.go` (status + board JSON, like
  `TestStatusShowsPromotionFailure` :47).
- Docs: `docs/configuration.md` (`promotion_failures` entry :750-764), `SPEC.md` (:1994 paragraph),
  `docs/operations.md` (forward-only note after the promotion-failure paragraphs :184-204, same style).

Depends on: nothing.

## Order between repositories

Single repository; no ordering.

## Requirements

- R1 (`playlist-tech/metronome`): With `promote_drafts: checks_green` and `promotion_failures` `record` or `ask`,
  for a `pr_open` slice on its recorded open draft PR where `promoteDraft` does not attempt promotion, the poller
  records `promotion_hold` naming the first held condition among: head mismatch, checks not recorded, recorded
  checks not green, live checks not green, run in flight, adopted, review hold, merge ask, merge hold,
  auto-merge hold, auto-merge veto, amend hold, open review ask IDs, and `moved back to draft` (the `converted`
  branch of `promoteDraft`, draft_promotion.go:111, which never marks ready and settles the key). The record stores the slice's recorded head
  (`sl.PR.HeadSHA`), like `recordPromotionFailure`. An open triage ask is not a poller-reachable held reason on a
  draft (R7). `head mismatch` and `live checks not green` are usually masked before `promoteDraft`: `follow`
  records `pr-opened`/`checks` via `recordActions` and `refresh()`es (poll.go:592-632) so the recorded head and
  recorded checks follow the live ones; they keep their reason constants (first failing condition in
  `draftPromotionEligible` order) and are covered by an internal unit test of the reason function; a poller case is
  required only if the builder finds a reachable path, otherwise the PR body lists them as not reachable through
  the poller. `merge identity mismatch` (poll.go:492) is recorded only if it fits the line budget (AS7); A1 needs
  a case for it only if it is recorded.
- R2 (`playlist-tech/metronome`): `promotion_hold_recorded` is emitted the first time and again only when the
  reason changes (no event on an unchanged poll); `promotion_hold_cleared`
  is emitted when promotion is attempted (`MarkReadyForReview` is called, or `DraftHistory` errors and the
  `promotion_failure` path takes over), the PR leaves draft/closes/merges/is missing (via an `endPromotionHold`
  call in the follow path next to `endPromotionFailure`, poll.go:596), the slice's *recorded* head
  (`sl.PR.HeadSHA`) differs from the record's head (tick), the slice leaves `pr_open`, or the setting turns `off` /
  `promote_drafts` leaves `checks_green` (tick). A live head that differs from the recorded head is the
  `head mismatch` hold, not a clear. When `DraftPromotionTracker.begin` returns false, an existing hold is left as
  is (no event).
- R3 (`playlist-tech/metronome`): The hold shows in `metronome status S` (text and `--json`) and the board JSON
  under `promotion_hold` with reason, since, repo, number, head.
- R4 (`playlist-tech/metronome`): `ask` mode raises the `promotion` ask only for `promotion_failure` records; a
  `promotion_hold` never raises an ask.
- R5 (`playlist-tech/metronome`): With `promotion_failures: off` no new request is posted and no new event is
  written; every file in `internal/flow/testdata` is byte-identical to `main`; existing tests pass unchanged.
- R6 (`playlist-tech/metronome`): Review hold seen by `promoteDraft` is recorded (409-surviving case); a hold
  cleared successfully on the same poll leads to an attempted promotion that poll. The clear path is unchanged.
- R7 (`playlist-tech/metronome`): An open triage ask on a draft is cleared before promotion (unreachable as a held
  reason); its reason text is unit-tested.
- R8 (`playlist-tech/metronome`): Docs: `docs/configuration.md` `promotion_failures` entry and `SPEC.md` describe
  the hold record and events as current behaviour (no history); `docs/operations.md` names
  `promotion_hold_recorded` and `promotion_hold_cleared` as forward-only in that file's style;
  `--promotion-failures` help mentions held reasons; a docs-coverage test created by this change checks that each
  promotion clear/hold reason is named in `docs/configuration.md`, accepting "new" for the "new head" reason (no
  such test exists at 32f06e5).
- R9 (`playlist-tech/metronome`): An I220.1-shaped case (green draft, recorded head = live head, no convert event,
  `pr_open`, no run, `record` mode) is tested and the PR body states which reason it gets and which conditions
  most likely hold I220.1, from the code alone.
- R10 (`playlist-tech/metronome`): Follow-path early returns that skip `promoteDraft` for such a slice are mapped
  and listed in the PR body with recorded / not recorded and why.
- R11 (`playlist-tech/metronome`): The diff is measured before the first push; if over ~400 lines the builder
  stops without pushing and proposes a split. Otherwise one draft PR from the PR template, one Security Impact box
  ticked, Decisions and Open questions headings, no Slack links, AB#1606145 referenced, generic wording.

## Acceptance checks

- A1 (R1, metronome, level 1): `go test ./internal/github -run 'TestPromotionHold'` — table test through
  `Poller.Once` with one case per condition in R1; each asserts `slice(...).PromotionHold.Reason` equals the
  condition's constant (read back via the slice on the board) and that `promotion_hold_recorded` was emitted once;
  no triage-ask case (R7); `head mismatch` / `live checks not green` poller cases only if reachable (R1), plus
  `go test ./internal/github -run 'TestPromotionHoldReason'` in `draft_promotion_internal_test.go` asserting every
  reason constant from the reason function for a hand-built slice/snapshot, including `head mismatch` and
  `live checks not green`. `moved back to draft` is a poller case (fakePromoter `converted: true`). Written first and shown failing on
  `main` code. Expected: PASS.
- A2 (R2, metronome, level 1): `go test ./internal/github -run 'TestPromotionHold(Events|Clears)'` — three polls
  with an unchanged reason (e.g. `amend hold`, and `moved back to draft` across polls where `begin` is false) → 1
  recorded event; reason change → 2; each clear trigger in R2 (attempted promotion, PR not draft, closed, merged, missing,
  recorded head moved, left `pr_open`, setting `off`) → `promotion_hold_cleared` and nil record. Expected: PASS.
- A3 (R3, metronome, level 1): `go test ./internal/cli -run 'TestStatusShowsPromotionHold'` — `status I1.1`
  text contains `draft promotion held` and the reason; `status I1.1 --json` and the board JSON contain
  `"promotion_hold"`. Expected: PASS.
- A4 (R4, metronome, level 1): `go test ./internal/flow -run 'TestPromotionHold.*Ask'` and
  `go test ./internal/github -run 'TestPromotionHold.*AskMode'` — in `ask` mode a hold older than
  `promotion_failure_ask_after` raises no `flag_raised`; existing `TestPromotionFailureRecordsInAskMode` passes.
  Expected: PASS.
- A5 (R5, metronome, level 1): `git diff --exit-code origin/main -- internal/flow/testdata` (no output) and
  `go test ./internal/flow ./internal/github -run 'Replay|Golden|PromotionFailureOffUnchanged|PromotionHoldOff'`
  where `TestPromotionHoldOff…` asserts no `/v1/github/promotion-hold` post and no new event type in off mode.
  Expected: empty diff, PASS.
- A6 (R6, metronome, level 1): `go test ./internal/github -run 'TestPromotionHoldReviewHold'` — (a) a 409 on
  `review-hold-cleared` leaves the hold and records reason `review hold`; (b) a successful clear on the same poll
  leads to `DraftHistory` being called that poll and no hold recorded. Expected: PASS.
- A7 (R7, metronome, level 1): `go test ./internal/github -run 'TestPromotionHoldTriage'` and
  `go test ./internal/flow -run 'TestPromotionHoldReason'` — triage ask closed on the draft poll, promotion
  attempted; the triage reason constant's text is asserted. Expected: PASS.
- A8 (R8, metronome, level 1): `go test ./internal/flow -run 'TestOperationsDoc|TestConfigurationDocNamesPromotionReasons'`,
  where `TestConfigurationDocNamesPromotionReasons` is created by this change in `internal/flow` and fails if any
  promotion-failure clear reason or promotion-hold reason is not named in `docs/configuration.md` (accepting
  "new" for "new head"); plus (`TestOperationsDocCoversEventTypes`,
  internal/flow/operations_doc_coverage_test.go:157, fails for an event type docs/operations.md does not name); manual read of the three doc files and
  `internal/cli/cli.go` help. Expected: PASS; docs describe current behaviour only.
- A9 (R9, metronome, level 1): `go test ./internal/github -run 'TestPromotionHoldGreenDraft'` — the I220.1-shaped
  slice; asserts the specific reason read back via status/board. Expected: PASS, and the PR body names it.
- A10 (R10, R11, metronome, level 2): PR body review — lists the mapped early returns, Decisions, Open questions,
  exactly one Security Impact box ticked, no `slack.com` link, `AB#1606145` present, PR is a draft; diff size
  measured with `git diff --shortstat origin/main` and reported. Expected: all present; ≤ ~400 lines or no push.
- A11 (R1–R9, metronome, level 2): CI on the PR: `gofmt -l .` empty, `go vet ./...`, `go test -race ./...` and
  all 7 jobs in `.github/workflows/ci.yml` (`test` ubuntu + macos, `azure-cli`, `windows`, `postgres`, `helm`,
  `browser`) green. Expected: 7/7 success.

## Out of scope

- `workstream ready` reporting of holds (later split).
- Any change to `endReviewHold`, `endTriageAsk` or other clear paths, or to the off-mode behaviour.
- Raising any ask for a hold; changing `promotion_failure` semantics, `draftPromotionWaitsOnChecks`, or the
  `promotion` ask.
- Recording holds on paths that end in poll errors (AS7).
- Marking the PR ready or merging (the requester does both).
