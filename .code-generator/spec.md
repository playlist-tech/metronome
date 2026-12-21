# cg-9d8070bb spec — release evidence ask (Gap 1 of PBI AB#1607414, Task AB#1607415)

## Ask

Gap 1 of PBI AB#1607414, Task AB#1607415, in `playlist-tech/metronome` from `main` at `32f06e5`. A Metronome item
stalled in `releasing` with criterion evidence missing and nothing reached the owner's inbox. Build a Slack ask to
the item owner listing each missing criterion and the evidence command that satisfies it; the ask closes when
`MissingEvidence()` is empty; a readiness case shows the stall on the board; SPEC.md section 2.6 and
`docs/review.md` are updated; tests cover the cases. Only Gap 1 — Gap 2 (structured `gate:` / `item:` criteria)
is out of scope. Draft PR, conventional title with `AB#1607415`, diff measured before the first push.

### Premise check (done during investigation)

- Slot take is not the stall. `EvReleaseSlotTaken` is emitted at `internal/flow/commands.go:2678, 2735, 2739` and
  `internal/flow/slice_drop.go:140` without reading evidence, and `ReleaseDone` (commands.go:2543-2557) refuses only
  on unmerged slices.
- The real stall: the item is `releasing`, holds its Release slot (`Item.HoldsRelease`), at least one slice is
  neither merged nor dropped (`State.unmergedSlices`, `internal/flow/readiness.go:315`), and `Item.MissingEvidence()`
  (`internal/flow/evidence.go:104`) is not empty. In that state `mergeReadinessBlocker` (`internal/flow/merge.go:632`)
  returns "no longer ready: acceptance criteria need evidence", `mergeReadiness` closes the `merge` ask and cancels
  the auto-merge hold, `release-done` refuses, and no ask or flow-health check covers it.

### Answers (from the requester)

1. Trigger: agreed. Derive the ask from the condition (item `releasing`, holds its slot, at least one slice
   neither merged nor dropped, `MissingEvidence()` not empty), checked after every event. No ask once every slice
   has merged or been dropped.
2. Re-raise on removal: (b). Drop the fourth test and add no code for removal, since nothing can produce it. Keep
   the ask a pure function of the condition, so it re-opens by itself if the condition ever recurs. Mention in the
   PR body that removal is unreachable today.
3. Board signal: the new `release_evidence_missing` readiness case is enough. No flow-health alert, because the
   ask is the signal. Use the real command (`metronome criteria evidence ...`) in the ask and the recovery. Leave
   the `no_release_path` recovery text alone unless that same case fires for this state, and then fix only what is
   wrong for it.

## Assumptions

- A1-asm. "The condition" below always means: `it.Status == ItemReleasing && it.HoldsRelease &&
  len(s.unmergedSlices(it)) > 0 && len(it.MissingEvidence()) > 0`, for an item whose source is not
  `FlowHealthSource`.
- A2-asm. The ask is a new ask type `release_evidence` (Go const `AskReleaseEvidence`) on the item subject
  (`Subject{Kind: SubjectItem, ID: item}`), modelled on the `promotion` ask (`internal/flow/promotion_failure.go`):
  it has no timeout (excluded in `askTimeout`, `internal/flow/commands.go:2981`), every answer route refuses it
  (`answerRouteRefuses` in `internal/flow/answerer.go:73`, the answer path in `internal/flow/commands.go:1381-1392`,
  `internal/cli/mcp_write.go:611`, `internal/cli/mcp_inbox.go:59`), and it closes by itself.
- A3-asm. The ask owner is the item owner, else the item's approver, else the lowest-sorted workstream owner. With
  none of them, no ask is raised (the readiness case still shows the stall).
- A4-asm. The ask's question lists every missing criterion, each with a copy-paste command using the criterion's 1-based
  position in the item's full `Criteria` list (the numbering `metronome criteria evidence --number` resolves,
  `internal/cli/criteria.go:75-95`): `metronome criteria evidence ITEM --number N --evidence LINK --source test|ci|builder|reviewer`
  (the CLI at `internal/cli/criteria.go:28`; `metronome evidence record` does not exist). `--number` avoids shell
  quoting of criterion text; the criterion text is shown beside each command.
- A5-asm. The ask is a pure function of the condition, reconciled after every committed command and on every tick:
  condition holds and no open `release_evidence` ask on the item → raise one; condition does not hold and one is
  open → close it without answer ("evidence recorded" when `MissingEvidence()` is empty, otherwise a reason naming
  what changed, e.g. "item left releasing" / "every slice merged or dropped"). When the condition still holds but the
  set of missing criteria changed, the open ask is closed and a new one raised listing the current set, so the ask
  never shows a stale list. The decider's `d.s` is the pre-commit state (`d.emit` only appends, engine.go:680), so
  the reconcile must run against committed state: as a follow-up system decider after `e.commit` in
  `commitThenAutoStart` (`internal/flow/plan_auto_start.go:28`, the existing post-commit pattern) and in the tick
  flag loop next to `d.tickPromotionAsk(f)` (`internal/flow/commands.go:2909`). The builder may pick an equivalent
  placement as long as A-checks below hold and replay stays deterministic (the ask is recorded as `flag_raised` /
  `flag_resolved` events, never derived at replay).
- A6-asm. Because the ask is an open item-subject flag, `releaseUnclaimable` (`internal/flow/readiness.go:365`)
  already stops `no_release_path` from firing for the item while the ask is open. `no_release_path` therefore fires
  for this state only when no ask could be raised (A3-asm). In that case only its manual-path recovery text is wrong
  ("merge the pull request ..."), and it is changed to name recording evidence first; nothing else in
  `no_release_path` changes.
- A7-asm. Readiness case `release_evidence_missing` (const `ReadinessReleaseEvidenceMissing`), status `problem`
  (or `deferred` under an intentional wait, like the other cases via `itemCase`), item-level (no `slice_id`),
  `who_can_act` = item owner, recorded distinct approver, operator (the evidence permission set in
  `docs/review.md`), `recovery` = the evidence commands from A4-asm joined with "; ", `alert` = `{notify_target}`
  only, no check (like `no_release_path`). `since` = the item's last move (`s.itemMoves[it.ID].At`).
- A8-asm. The board UI's readiness kind label map (`ui/src/Readiness.tsx:6`) and type union (`ui/src/api.ts:20`)
  gain the new kind, and the ask type is treated as self-closing in `ui/src/derive.ts:109` and
  `ui/src/events.ts:153`, so the board does not offer an answer box. The Slack hint in `internal/slack/asks.go`
  (switch near line 133) says "Record evidence with `metronome criteria evidence`; this ask closes by itself."
- A9-asm. A new `ask` value on `flag_raised` is a value an older binary replays differently, so per AGENTS.md
  `docs/operations.md` gains an upgrade/rollback note, mirroring the `promotion` ask note (docs/operations.md:191-203).
- A11-asm. An open item-subject flag gates claims today: `ClaimRelease`'s item path (`internal/flow/release.go:482`)
  and slice path `sliceEligible` (`internal/flow/release.go:507`) refuse with "item X waits on ask Y", and fix-forward
  refuses at `internal/flow/fix_forward.go:269`. The `release_evidence` ask is informational and must not add a gate:
  those three loops skip an open `release_evidence` flag (via a small shared predicate, e.g.
  `(*Flag).gatesItem()` or an `AskReleaseEvidence` check). It still counts as an open ask in `releaseUnclaimable`
  (`internal/flow/readiness.go:365`), which is read-side only. The other item-subject readers
  (`planning.go:168`, `refine.go:277/407/611`, `plan_auto_start.go:82`, `commands.go:726/758/2886`,
  `deploy.go:340/344/443`, `amend.go:225`, `state.go:754/1242`, `slack_asks.go:344/362/376`) apply to items in
  planning, refining, ready or deploying, never `releasing`, so they are untouched.
- A12-asm. Merges recorded by the GitHub poller go through `PRMerged`/`PRMergedWith` (`internal/flow/commands.go:2357,
  2365`), which call `e.execute` → `executeScoped` → `commitThenAutoStart` (`internal/flow/engine.go:351`,
  `internal/flow/plan_auto_start.go:28`), so the post-commit reconcile covers them; the tick covers time-only paths.
- A10-asm. Evidence removal is unreachable: `applyCriterionEvidence` (`internal/flow/evidence.go:85`) only replaces,
  blank evidence is refused, and `ItemCriteriaRevisable` (`internal/flow/criteria.go:84`) refuses revisions while
  `releasing`. No removal code and no removal test are added; the PR body says so.

## playlist-tech/metronome

Only repository; no cross-repository dependencies. Go module (`go.mod`, go 1.26.12); CI on GitHub Actions
(`.github/workflows/ci.yml`). Local checks per `CONTRIBUTING.md` "Before you push".

Change: derived `release_evidence` ask + `release_evidence_missing` readiness case + docs.

Files it touches (expected):
- `internal/flow/state.go` — `AskReleaseEvidence AskType = "release_evidence"` next to `AskPromotion` (state.go:60).
- `internal/flow/evidence.go` (or a new `internal/flow/release_evidence.go`, created by this change) — condition
  predicate, question text builder, reconcile function.
- `internal/flow/plan_auto_start.go` and/or `internal/flow/commands.go` — reconcile call sites (A5-asm); `askTimeout`
  exclusion; answer refusal.
- `internal/flow/answerer.go` — `answerRouteRefuses`.
- `internal/flow/slack_asks.go` — include the new ask in the post filter (slack_asks.go:173) and the closed-without-
  answer resolution rendering where appropriate.
- `internal/flow/readiness.go` — new const, new `releaseEvidenceMissing()` case appended in `readiness()`, and the
  `no_release_path` manual recovery fix (A6-asm).
- `internal/slack/asks.go` — hint text.
- `internal/cli/mcp_inbox.go`, `internal/cli/mcp_write.go` — treat as self-closing / refuse answers.
- `ui/src/Readiness.tsx`, `ui/src/api.ts`, `ui/src/derive.ts`, `ui/src/events.ts` — kind label/type and
  self-closing ask handling; the rebuilt embedded bundle under `internal/api/board` (generated by `npm run build`,
  checked by `ui/check-bundle.sh`; generated lines do not count toward the 1000-line limit).
- Tests: `internal/flow/release_evidence_test.go` (created by this change) or additions to
  `internal/flow/readiness_test.go`.
- Docs: `SPEC.md` section 2.6 (`### 2.6 Release`, SPEC.md:343) and the Workstream readiness section (SPEC.md:930-
  1000, "It reports three cases" → four); `docs/review.md` section "Evidence for each acceptance criterion"
  (docs/review.md:16); `docs/configuration.md` readiness kind table (docs/configuration.md:1998-2005);
  `docs/operations.md` upgrade/rollback note.

Depends on: nothing.

## Order

Single repository; no ordering.

## Requirements

- R1 (playlist-tech/metronome): When an item meets the condition (A1-asm) after a committed command or tick, an open
  `release_evidence` ask exists on the item subject, owned per A3-asm, with no timeout, whose question lists every
  missing criterion with its `metronome criteria evidence ITEM --number N --evidence LINK --source ...` command.
  Exactly one such ask is open at a time.
- R2 (playlist-tech/metronome): When `MissingEvidence()` becomes empty (the last evidence is recorded), the open
  `release_evidence` ask closes without answer in the same command's follow-up, and no new one is raised.
- R3 (playlist-tech/metronome): No `release_evidence` ask is raised when the item has every criterion evidenced, or
  when every slice has merged or been dropped, or when the item is not `releasing` / does not hold its slot; an open
  one closes when any of those becomes true. The ask is a pure function of the condition: if the condition recurs it
  is raised again, with no removal-specific code.
- R4 (playlist-tech/metronome): The ask cannot be answered through any route (engine answer, MCP write, Slack
  answer); it is posted to Slack like the `promotion` ask with a hint naming `metronome criteria evidence`.
- R5 (playlist-tech/metronome): Workstream readiness reports a `release_evidence_missing` case (A7-asm) for every
  item meeting the condition, on `GET /v1/workstreams/{name}/ready`, `metronome workstream ready`, and the board's
  item `readiness`; the UI labels it. `no_release_path` is unchanged except the manual recovery text when it fires
  for an item meeting the condition (A6-asm).
- R8 (playlist-tech/metronome): An open `release_evidence` ask gates nothing: a pending slice release under
  `release.slice_gate` can still be claimed (`ClaimRelease`, `sliceEligible`), and fix-forward is not refused, while
  the ask is open (A11-asm).
- R6 (playlist-tech/metronome): SPEC.md section 2.6, the SPEC.md Workstream readiness section, `docs/review.md`
  (evidence section), `docs/configuration.md` (readiness kinds) and `docs/operations.md` (new ask value) describe
  the behaviour.
- R7 (playlist-tech/metronome): The change passes the local checks and CI; the diff is measured before the first
  push, and if it exceeds 1000 non-generated changed lines the builder does not push and reports a proposed split
  along a real seam. The PR is a draft, titled conventionally with `AB#1607415` (e.g.
  `feat(flow): ask the item owner for missing release evidence (AB#1607415)`), its body follows
  `.github/PULL_REQUEST_TEMPLATE.md` with Decisions and Open questions headings, says evidence removal is
  unreachable today, links no Slack thread, and names roles not people.

## Acceptance checks

- A1 — R1, playlist-tech/metronome, level 1: `go test ./internal/flow -run 'TestReleaseEvidenceAsk'`. A test drives
  an item with two slices, evidence recorded for its original criteria and slice 1 approved; while the item is
  `executing`, `criteria revise` (item criteria revisable while executing, `internal/flow/criteria.go:84`) adds two
  criteria with no evidence; then slice 2 is dropped (`internal/flow/slice_drop.go:140` takes the Release slot) — or
  merged outside Metronome via `PRMerged`, whose `approve()` skips the evidence check — so the item is `releasing`,
  holds its slot, slice 1 is approved and unmerged, and two criteria lack evidence. Building that state through public
  engine commands is required; no test-only state mutation;
  expects exactly one open `release_evidence` flag on the item, owner = item owner, zero `TimeoutAt`, question
  containing both missing criteria and, for each, `metronome criteria evidence I<n> --number N` where N is that
  criterion's 1-based position in the item's full `Criteria` list (with one evidenced original followed by the two
  added criteria: `--number 2` and `--number 3`), and no command for the evidenced criterion. ("raised")
- A2 — R2, playlist-tech/metronome, level 1: same package/run pattern; recording evidence for the first missing criterion
  (via its listed `--number`) replaces the ask with one listing only the second, still under its full-list number;
  recording the second leaves no open `release_evidence` flag and the
  last one resolved without answer. ("closed on the last evidence")
- A3 — R3, playlist-tech/metronome, level 1: same pattern; an item reaching `releasing` with every criterion
  evidenced has no `release_evidence` flag; and an item meeting the condition whose remaining slices all merge has its
  ask closed and none re-raised. ("none when all evidence is present")
- A4 — R4, playlist-tech/metronome, level 1: `go test ./internal/flow ./internal/slack ./internal/cli -run
  'ReleaseEvidence'` — answering the ask via the engine answer command returns a conflict error; the Slack ask view
  posts it with the evidence hint; MCP inbox/write treat it as self-closing.
- A5 — R5, playlist-tech/metronome, level 1: `go test ./internal/flow ./internal/api -run 'Readiness'` — a
  readiness test asserts a `release_evidence_missing` case with status `problem`, item_id, who_can_act (item owner,
  approver, operator) and recovery listing each evidence command; and that existing readiness tests still pass.
  Plus `corvus-tool pkg exec -- ui/check-bundle.sh` passes (the CI `ui` step at `.github/workflows/ci.yml:151`): the type union and label map compile and the rebuilt embedded bundle under `internal/api/board` is committed.
- A6 — R6, playlist-tech/metronome, level 1: `grep -n release_evidence SPEC.md docs/review.md docs/configuration.md
  docs/operations.md` finds the new behaviour in each file (each file has at least one hit describing it; the
  operations note names the `release_evidence` value of `flag_raised` and its rollback behaviour).
- A8 — R8, playlist-tech/metronome, level 1: `go test ./internal/flow -run 'TestReleaseEvidenceAsk'` — with the ask
  open on an item whose workstream sets `release.slice_gate` and has a merged slice awaiting its own release,
  `ClaimRelease` for that slice succeeds; with the ask open, fix-forward is not refused for the ask (any refusal it
  returns names a different cause).
- A7 — R7, playlist-tech/metronome, level 2: `gofmt -l .` empty; `go build ./...` and `go vet ./...` pass; `go test
  ./internal/flow ./internal/api ./internal/github ./internal/instance ./internal/clitest/... ./internal/slack
  ./internal/cli` passes; `git diff --stat origin/main` measured and ≤ 1000 non-generated changed lines before the
  first push; PR checks on GitHub Actions (`.github/workflows/ci.yml`) green; PR is draft with the title and body
  rules above.

## Out of scope

- Gap 2 (structured `gate:` / `item:` criteria).
- Any evidence-removal command or code path, and a removal test (answer 2).
- A flow-health check or alert for this state (answer 3).
- Changes to `no_release_path` beyond the manual recovery text for this state (answer 3).
- Changing evidence gating at approval or merge readiness.
- Merging the PR or marking it ready.
