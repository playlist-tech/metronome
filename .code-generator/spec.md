# cg-5f4a2b01 — metronome slice release gate, part B2b

## Ask

Open part B2b of the opt-in per-slice release gate in `playlist-tech/metronome` as ONE new **draft** pull
request branched off current `main` (at or after 111671a, which merged B2a as #659). Azure Boards work item
`AB#1604044` goes in the PR body. B2b = (1) the failed slice release ask, carved from reference commit
`16a117c75637081a428847a11afa83bb1333a0b6` on kept branch `code-generator/cg-69ea514d-metronome` (head of closed
#524), (2) two drop fixes that are new work (Sentry findings on #524 at `internal/flow/fix_forward.go:184` and
`:185`), (3) tests that each fail without their production hunk. The full ask, with its hard constraints, is
the request text in `state.json` `ask` and is binding; this spec restates every constraint below.

No questions were asked; there are no answers.

## Assumptions

- AS1. The builder branch is `code-generator/cg-5f4a2b01-metronome`, created from `main` (111671a or later).
- AS2. "Carve" means take the 16a117c hunks for the files listed in R1–R6 verbatim, *except* where 16a117c
  predates B2a/B1/main. The two-dot diff `git diff origin/main 16a117c` also shows code that `main` added after
  16a117c was cut; those are NOT B2b changes and must not be reverted. Concretely the builder must KEEP, unchanged:
  - `func (d *decider) closeSliceReleaseRuns(it *Item)` in `internal/flow/release.go` (16a117c lacks it);
  - its call `d.closeSliceReleaseRuns(it)` in `SignOffPlannedRelease`, `internal/flow/planned_release.go:967`;
  - the item-status guard in `reportSliceRelease` (`internal/flow/release.go`, "item %s is %s; the release of
    slice %s can no longer be reported", `CodeConflict`) — 16a117c lacks it; place it before the failed/released
    branching so a late report of either outcome records nothing;
  - tests `TestSliceReleaseSignOffClosesSliceReleaseRun`, `TestSliceReleaseLateReportOnFinishedItemRecordsNothing`
    and helper `signedOffWithSliceReleaseClaimed` in `internal/flow/slice_release_gate_test.go`;
  - every hunk 16a117c shows in files outside R1–R7 (e.g. `docs/board-stages.md`, `internal/flow/watch_notify.go`,
    `internal/cli/watcher_serve_test.go`, browser tests, the SPEC Journey/notifier/Loading-activity text) — those
    are main moving on, not B2b.
  Every such adaptation is listed in the PR body under Decisions.
- AS3. Drop fix 2a is applied where `item_dropped` can be emitted while a slice release is pending or running:
  the slice-scope `drop` in the carved `sliceReleaseFailureChoice` and the item-level `drop` in
  `applyReleaseChoice` (`internal/flow/fix_forward.go`). `DropSliceExpected`'s all-slices-dropped path
  (`internal/flow/slice_drop.go`) is not changed: pending slice releases need a merged slice, and a merged slice
  cannot be dropped, so that path never meets one. `refine.go` drops happen before slices exist.
- AS4. With the gate off no slice ever has `ReleasePending`, `ReleaseRunID` or `ReleaseFailure`, so the new
  closing code emits nothing and gate-off behaviour and replay are identical to `main`.
- AS5. Slice-scope permission check reuses `canChooseReleaseFailure` as carved.
- AS6. Surface hunks of 16a117c (internal/api/brief.go, internal/api/server.go, internal/api/*_test.go,
  internal/cli/release.go, internal/cli/mcp_items.go, internal/cli/*_test.go, internal/instance/registry.go,
  ui/**, internal/api/board/assets/index.js, board browser tests) and the 16a117c docs text about the slice
  release brief, `release-history?slice=`, board Release column, next step and MCP `finish_release` are carried
  to B2c and named so in the PR body.

## Repository: playlist-tech/metronome

CI: GitHub Actions, `.github/workflows/ci.yml` (gofmt check, `go vet ./...`, `go test -race ./...`, Azure CLI
tests, cli race subset, Postgres store contract, helm, `ui/check-bundle.sh`, browser tests). Local checks per
CONTRIBUTING.md "Before you push": `gofmt -l .` empty, `go build ./...`, `go vet ./...`,
`go test ./internal/flow ./internal/api ./internal/github ./internal/instance`. PR body follows
`.github/PULL_REQUEST_TEMPLATE.md` (Summary, Files Changed, Security Impact, Decisions, Open questions).

### Change and files

Files B2b touches (expected shape ~387 non-generated lines plus the new drop-fix work):

- `internal/flow/fix_forward.go` — `SliceReleaseChoices`; slice branch in `ResolveReleaseFailure`;
  `sliceReleaseFailureChoice` (carved) + drop fixes 2a/2b; item-level drop closing (2a).
- `internal/flow/release.go` — `sliceReleased` clears `ReleaseFailure`; `sliceReleaseDone` payload type;
  `sliceReleaseFailureQuestion`; `reportSliceRelease` failed path raises the ask (interim refusal removed, status
  guard kept); `applyReleaseReported` failed slice path sets `sl.ReleaseFailure`/`run.ReleaseFailure` and keeps
  the slice pending. `PartialReleaseSettings.Check()` NOT touched.
- `internal/flow/events.go` — `EvSliceReleaseDone = "slice_release_done"`; apply case; flag-resolved clears
  `sl.ReleaseFailure`.
- `internal/flow/state.go` — `Slice.ReleaseFailure string \`json:"release_failure,omitempty"\``.
- `internal/flow/rename_internal_test.go` — add `Slice.ReleaseFailure` to the inventory (only that entry).
- `internal/flow/slice_release_gate_test.go` — carved tests + new drop tests; interim test removed.
- `SPEC.md`, `docs/runners.md`, `docs/operations.md` — B2b entries only.

Depends on: nothing outside this repository. Single repository, so no inter-repository order.

## Requirements

- R1 (playlist-tech/metronome) — Failed slice report raises the ask. In `reportSliceRelease`
  (`internal/flow/release.go`) a `failed` report emits `release_reported` (with `slice_id` and `flag_id`, summary
  cleared), closes the run (`run_closed` `CloseReported`) and emits `flag_raised` with `Ask: AskDecide`,
  `Subject{Kind: SubjectSlice, ID: sl.ID}`, `Owner: it.Owner`, `Question: sliceReleaseFailureQuestion(sl, reason)`
  whose choices are `run-again, release-done, drop` (no `fix-forward`). `applyReleaseReported` records
  `sl.LastRelease`, sets `sl.ReleaseFailure` and `run.ReleaseFailure` to the flag, resets `it.ReleaseStalls` to 0
  as carved, and leaves the slice release pending (not released). Dependents keep waiting. Carved from 16a117c.
- R2 (playlist-tech/metronome) — Remove B2a's interim: delete the 3-line `CodeInvalid` refusal ("a failed release
  of slice %s cannot be reported yet; raise an ask on run %s instead, …") in `reportSliceRelease` and delete
  `TestSliceReleaseFailedReportRefusedUntilAsk` in `internal/flow/slice_release_gate_test.go`. KEEP the
  item-status `CodeConflict` guard (AS2).
- R3 (playlist-tech/metronome) — While the slice ask is open, an automatic `ClaimRelease` finds no work and an
  `--item` (`ReleaseClaimRequest{Item: "I1"}`) claim is refused with a conflict naming the slice and "waits on
  ask". (main's `sliceEligible` already blocks on open slice asks; the requirement is that it holds for the
  failure ask, proven by test.)
- R4 (playlist-tech/metronome) — Answers. In `ResolveReleaseFailure` a flag whose subject is a slice with
  `sl.ReleaseFailure == flag.ID` routes to `sliceReleaseFailureChoice`; `fix-forward` is refused with
  `CodeConflict` naming the slice. A plain answer (choice "" or `run-again`) resolves the flag, the flag-resolved
  apply clears `sl.ReleaseFailure`, and the slice release becomes claimable again (re-runs). `release-done`
  emits `flag_resolved` + `slice_release_done` (`sliceReleaseDone{ItemID, SliceID, By, FlagID}`) and
  `finishSliceRelease`, marking the slice released and clearing dependents' waits. `drop` drops the item as
  carved (plus R6/R7). Carved from 16a117c.
- R5 (playlist-tech/metronome) — `EvSliceReleaseDone = "slice_release_done"` in `internal/flow/events.go` with
  its apply case calling `s.sliceReleased(sl)`; `sliceReleased` clears `ReleaseFailure`; `Slice.ReleaseFailure`
  in `internal/flow/state.go`; rename inventory entry `Slice.ReleaseFailure` in
  `internal/flow/rename_internal_test.go`; the test var `sliceReleaseEvents` includes `EvSliceReleaseDone`.
  Stall/attempt counting on the failed path matches 16a117c (`TestSliceReleaseCountsAttemptsAndStalls` third
  report becomes `releaseFailed`, still expecting attempts 3 / stalls 0).
- R6 (playlist-tech/metronome) — Drop fix 2a (NEW). A `drop` chosen on a failed slice release ask
  (`sliceReleaseFailureChoice`) and a `drop` on an item release failure (`applyReleaseChoice`) close every open
  slice release run of the item — including runs on MERGED siblings — by reusing `d.closeSliceReleaseRuns(it)`
  (`internal/flow/release.go`), and close the open asks on every pending slice release
  (`d.s.pendingSliceReleases(it)` + `d.closeOpenFlags(Subject{Kind: SubjectSlice, ID: sl.ID}, "", "item dropped")`),
  before `item_dropped` is emitted. A late `ReportRelease` (released or failed) on such a run afterwards is
  rejected and records nothing (the run is closed and the existing item-status guard refuses a dropped item). No
  new helper machinery beyond, at most, a tiny local loop.
- R7 (playlist-tech/metronome) — Drop fix 2b (NEW). The slice-scope drop emits
  `item_dropped` with `Reason: strings.TrimSpace(text)` (owner's drop text), exactly as the item-level drop in
  `applyReleaseChoice` does, so `Item.Finish.Reason` carries it.
- R8 (playlist-tech/metronome) — Docs, B2b entries only: SPEC.md replaces the "`failed` report cannot be reported
  yet…" clause (~line 322) with the 16a117c failed clause ("`failed` raises a decide ask on the slice for the item
  owner, and its release cannot be claimed again until that ask is answered") WITHOUT the "brief lists only that
  slice's PR and history" phrase (B2c); docs/operations.md adds `slice_release_done` to the forward-only list
  (~line 185); docs/runners.md replaces the "A `failed` report cannot be reported yet…" sentence (~line 2888)
  with the 16a117c failed text and adds the failed-ask paragraph (run-again / release-done / drop, fix-forward
  refused 409). The slice-brief, release-history `?slice=`, board Release column, next step and MCP
  `finish_release` text is NOT added (B2c). No other lines of these shared registries change. The drop paragraph
  may say a drop also closes the item's open slice release runs and asks.
- R9 (playlist-tech/metronome) — Gate stays off & gate-off identity: `PartialReleaseSettings.Check()`
  (`internal/flow/release.go:60-70`) unchanged and still returns `CodeInvalid` for `release.slice_gate: true`;
  `git diff origin/main -- internal/flow/testdata` empty; replay of existing logs unchanged.
- R10 (playlist-tech/metronome) — Boundaries: byte-identical to main (blob SHAs at 111671a):
  `internal/github/merge_pr.go` 4c0bb2d39bec25cd991edcf4d7ac2abc411c58ea, `internal/flow/merge.go`
  13e4ea9f9a6de736007921e726c9f444b701a318, `internal/github/human_review.go`
  4c59429174fa8749caf2d3594183055706bfa54d, `internal/flow/review.go` cf803f3d8dc08f9e06672d17647bb2bb4bc31f2e,
  `internal/flow/human_review.go` de62e06e66d609b7e5bd28bf1dc60ccd0a4429ca. Out-of-scope surfaces untouched:
  `internal/api/**`, `internal/cli/**`, `ui/**`, `internal/api/board/assets/index.js`. If a builder believes it
  needs one, it stops before pushing and reports `spec-issue`.
- R11 (playlist-tech/metronome) — Size: measure non-generated changed lines (`git diff --numstat origin/main`
  excluding `internal/api/board/**`) BEFORE the first push; target ~400; if > 600 do NOT push — report the count,
  per-item breakdown and a split proposal (return `spec-issue`/`draft` with no PR).
- R12 (playlist-tech/metronome) — Pull request: exactly ONE new PR from `code-generator/cg-5f4a2b01-metronome`
  into `main`, opened as DRAFT and left draft (never marked ready; do not re-apply draft as a last step). No
  rebase, no force-push. Body from `.github/PULL_REQUEST_TEMPLATE.md` with all headings; contains `AB#1604044`;
  states that the `release.slice_gate` setter still refuses `true` and B3 is the only part that makes it accept
  `true`; that API/CLI/board surfaces arrive in B2c (listing the 16a117c hunks carried to B2c); that this part
  removes B2a's interim `CodeInvalid` refusal of a failed report and its test; lists every adapted hunk under
  Decisions. Heading exactly `## Security Impact`; tick exactly "The security impact is documented below"; the
  qualifying text goes under the heading. No Slack links, no Slack usernames, no agent attribution footer.
- R13 (playlist-tech/metronome) — Mutation proof: for each production hunk of R1, R2(removal), R3, R4, R5, R6,
  R7, revert/stash it alone, run its test, record the exact failure message, restore, and report the messages.

## Acceptance checks

Level 1 = local Go toolchain in the checkout (`go test ./internal/flow -run '<regex>' -count=1`); level 2 = CI
mirror (GitHub Actions `ci` workflow on the PR). Tests marked (carved) or (new) do not exist on `main`; this
change creates them (the carved ones from 16a117c `internal/flow/slice_release_gate_test.go`, along with the carved
helpers `raisedFlagID`, `failSliceRelease`, `gateFlag`, `openFlags`).

- A1 — R1, metronome, L1: `TestSliceReleaseGateFailedRaisesDecide` (carved) passes: flag is AskDecide on subject
  slice I1.1, owner pat, question names "slice I1.1" and "run-again, release-done, drop", not fix-forward;
  `release_reported` carries `slice_id` and `flag_id`; slice pending with `ReleaseFailure` set; fix-forward
  refused naming "slice". Fails with the R1 hunk reverted.
- A2 — R1/R5, metronome, L1: `TestSliceReleaseFailedKeepsReleasePending` (carved) passes: one extra open flag,
  `last_release` failed, dependents still wait, slot held, plain answer then re-claim succeeds with a new run,
  transitions `release_claimed, release_failed, release_claimed, release_reported`, history 2 attempts.
- A3 — R2, metronome, L1: `grep -n "cannot be reported yet" internal/flow/release.go internal/flow/*_test.go
  SPEC.md docs/runners.md` prints nothing; `grep -rn TestSliceReleaseFailedReportRefusedUntilAsk internal/flow`
  prints nothing; `grep -n "can no longer be reported" internal/flow/release.go` prints the kept guard; and
  `TestSliceReleaseLateReportOnFinishedItemRecordsNothing` and `TestSliceReleaseSignOffClosesSliceReleaseRun`
  still pass.
- A4 — R3, metronome, L1: `TestSliceReleaseGateFailedBlocksReclaim` (carved) passes: automatic claim returns
  `CodeNoWork`; `--item I1` claim conflicts naming "I1.1" and "waits on ask".
- A5 — R4, metronome, L1: `TestSliceReleaseGateFailedAnsweredClaimsAgain` (carved) passes: plain answer clears
  `ReleaseFailure`, re-claim gets a new run for I1.1; second failure answered `release-done` releases the slice,
  dependents' waits clear, history attempt 0 has `FailureResolution.ID == failure`; I1.2 then claimable.
- A6 — R5/R9, metronome, L1: `TestSliceReleaseGateReplay` (including the carved subtest "gate on and off rebuild
  the live state") passes: gate-on replay identical and restores `ReleaseFailure`; gate-off run records zero
  `sliceReleaseEvents` (which includes `slice_release_done`) and replay identical; the testdata replay subtests
  pass unchanged.
- A7 — R5, metronome, L1: `TestSliceReleaseCountsAttemptsAndStalls` passes with the third report `releaseFailed`
  (attempts 3, stalls 0).
- A8 — R6, metronome, L1: new `TestSliceReleaseGateFailedDropClosesSiblingReleases` (~26 lines): an item with two
  release-marked slices that can both be pending at once (e.g. independent specs, not a chain), one slice's release
  failed with its ask open and a MERGED sibling holding an open slice release run (and/or an open ask); choosing
  `drop` on the failure ask closes every open slice release run (`run_closed` `superseded`) and every open slice
  ask, and a late `ReportRelease` on the sibling's run (released and failed) returns an error and records no
  `release_reported`. Fails if the `closeSliceReleaseRuns` call, the pending-slice ask closing, or the
  merged-sibling coverage is reverted. Also covers the item-level drop in `applyReleaseChoice` (subtest or table
  row) if that path can be reached in the harness; if unreachable, the PR says so under Decisions.
- A9 — R7, metronome, L1: a test (new, or an assertion added to the carved `TestSliceReleaseGateFailedDropEndsItem`)
  asserts `h.item("I1").Finish.Reason == "abandon"` (the TrimSpace'd owner text, e.g. given "  abandon  ") after a
  slice-scope drop. Fails with the R7 hunk reverted.
- A10 — R5, metronome, L1: `go test ./internal/flow -run 'TestRenameTypeInventory' -count=1` passes.
- A11 — R9, metronome, L1: at the final head, `sed -n 60,70p internal/flow/release.go` still shows the
  `release.slice_gate` `CodeInvalid` refusal text "the slice release gate is not yet implemented; a later change
  enables it", and `git diff origin/main -- internal/flow/testdata` is empty.
- A12 — R10, metronome, L1: `git rev-parse HEAD:<file>` equals the blob SHAs in R10 for all five boundary files,
  and `git diff --stat origin/main -- internal/api internal/cli ui` is empty.
- A13 — R11, metronome, L1: `git diff --numstat origin/main -- . ':!internal/api/board'` summed ≤ 600 (target
  ~400), measured before the first push and reported with the full per-file list.
- A14 — R1–R10, metronome, L1: `gofmt -l .` empty, `go build ./...`, `go vet ./...`,
  `go test ./internal/flow ./internal/api ./internal/github ./internal/instance -count=1` pass.
- A15 — R1–R12, metronome, L2: every job of the GitHub Actions `ci` workflow on the PR head concludes success.
- A16 — R12, metronome, L2: the PR (read back via GitHub tools) is draft, base `main`, head
  `code-generator/cg-5f4a2b01-metronome`, body contains `AB#1604044`, a heading line exactly `## Security Impact`
  with exactly one ticked box ("The security impact is documented below"), the B3/B2c/interim statements, and no
  Slack link or username.
- A17 — R13, metronome, L1: for each of A1, A2, A4, A5, A7, A8, A9 the builder reports the exact failure message
  observed with its production hunk reverted (and for A3/R2: that the interim test removal is required because the
  carved failed path makes `TestSliceReleaseFailedReportRefusedUntilAsk` fail — report that message). A check whose
  test does not fail without its hunk must be strengthened until it does.
- A18 — R8, metronome, L1: `git diff origin/main -- SPEC.md docs/runners.md docs/operations.md` shows only the
  B2b entries in R8 (no brief/board/MCP text, no other line changes).

## Out of scope

- B2c: `internal/api/brief.go` ReleaseContext, server `?slice` route, `internal/cli` release/finish, MCP
  `prepareFinishRelease`/`finish_release`, `ui/` sources, `internal/api/board/assets/index.js`, board browser
  tests, and their docs.
- B3: making `PartialReleaseSettings.Check()` accept `release.slice_gate: true`.
- Slack answer path for slice failure asks (`internal/flow/slack_answers.go` stays item-only).
- `docs/configuration.md` and any settings lists.
- Any change to the boundary files in R10.
