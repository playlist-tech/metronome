# cg-15d67a99 — B2a: slice release runs in flow (playlist-tech/metronome)

## Ask
Open part B2a of the opt-in per-slice release gate as ONE new DRAFT pull request in `playlist-tech/metronome`,
branched off current `main` (eb63b200 at investigation time), carved verbatim from the reference branch
`code-generator/cg-69ea514d-metronome` at head `16a117c7` (PR #524; the original work is `ef35458` + `19eb0a1`
on `code-generator/cg-46ee418b-metronome`). Azure Boards: AB#1604044 (in the PR body). No answers were needed.

Reference diff base: `git merge-base origin/main 16a117c7` = `8777a87c`. Since then `main` gained 6 commits that
touch only `SPEC.md` (watch-notify sentence, lines ~169-176) and `internal/flow/watch_notify.go`; no B2a file
conflicts except SPEC.md context, which must keep main's current text. Carve with
`git diff 8777a87c 16a117c7 -- <file>` (NOT a two-dot diff against current main, which would revert main's SPEC.md).

## Assumptions
- AS1: "the planning doc" in the ask is `internal/flow/planning.go` (reference +3/-1: `SliceID` on `itemClaimed`
  and `ItemClaim`, passed through `itemClaimFrom`); there is no planning document among #524's files.
- AS2: The general slice-ask claim block in `sliceEligible` (`openFlagsFor(Subject{Kind: SubjectSlice,...})` with
  `flag.Ask.Valid()` -> "slice %s waits on ask %s") stays in B2a: the interim message promises that an ask raised on
  the run keeps the slice release from being claimed, `FlagRun`'s slice-subject hunk is in B2a, and the measured
  578 lines only reconcile with it included. What goes to B2b is the failure-ask machinery (`Slice.ReleaseFailure`,
  `sliceReleaseFailureQuestion`, `SliceReleaseChoices`, `sliceReleaseFailureChoice`, `slice_release_done`).
- AS3: `Slice.ReleaseFailure` (state.go field, events.go flag-resolved clearing hunk, applyReleaseReported failed
  branch, rename-inventory entry) is B2b; the ask lists only `Slice.LastRelease`, `Run.ReleaseSlice`,
  `Slice.ReleaseRunID` for B2a's rename inventory. `Slice.Released` (bool) is in B2a, as in the reference, with no
  inventory entry (the reference adds none for it).
- AS4: Where a doc sentence in the reference describes B2b/B2c behaviour, B2a drops that sentence/clause rather than
  rewording it; the only new wording is the interim's, which reuses the interim error message's phrasing.
- AS5: `ReleaseStalls`/`ReleaseAttempts` for slice release runs are counted on the item (`it.ReleaseAttempts++` in
  the slice branch of `release_claimed` apply; `ReleaseStalls++` on `CloseReleased`/`CloseLeaseExpired`; reset to
  0 on a `released` report), exactly as the reference does, so `releaseClaimBand` (release.go:313) deprioritises.

## Investigation (main @ eb63b200)
- Go module; CI is GitHub Actions `.github/workflows/ci.yml`: `test -z "$(gofmt -l .)"`, `go vet ./...`,
  `go test -race ./...` (plus UI bundle `ui/check-bundle.sh` and browser tests, not touched here).
- `.gitattributes`: `/internal/api/board/** linguist-generated=true` (excluded from line counts; B2a does not touch it).
- PR template: `.github/PULL_REQUEST_TEMPLATE.md` (Summary, Files Changed, `## Security Impact`, Decisions, Open questions).
- `PartialReleaseSettings.Check()` internal/flow/release.go:59-66 refuses `release.slice_gate: true` with
  "...is not yet implemented; a later change enables it"; asserted by internal/flow/slice_release_gate_test.go:110.
- `(*State).sliceGate` release.go:115; `pendingSliceReleases` release.go:120; `clearWaitsOn` release.go:151;
  `ReleaseClaim = ItemClaim` release.go:307; `ReleaseClaimFrom` release.go:309; `releaseClaimBand` release.go:313;
  `ReportReleaseWithConfirmation` release.go:477; `FlagRun` commands.go:1541; `permanentClosure`
  dispatcher_drain.go:208; `needsRemoteHold` dispatcher_drain.go:240; `TestRenameTypeInventory`
  rename_internal_test.go:563; `TestSliceReleaseGateReplay` slice_release_gate_test.go:238; replay fixtures in
  internal/flow/testdata (`pre_slice_release_gate.jsonl` + golden, others).
- Test helpers on main: `gatedHarness` slice_release_gate_test.go:336, `gateChain` :18, `wantWaits` :53,
  `identicalReplay` auto_merge_hold_test.go:48, `released`/`releaseFailed` release_test.go:14-15,
  `releaseHistory` release_test.go:445, `wantUnclaimable` merge_dependents_test.go:51, `finishAt`
  planned_release_test.go:23, `sharedRelease` planned_release_test.go:63.
- Boundary files exist and are untouched by #524: internal/github/merge_pr.go, internal/flow/merge.go,
  internal/github/human_review.go; #524 also does not touch internal/flow/settings.go or docs/configuration.md.

## Repository: playlist-tech/metronome (only repository; no ordering)
Branch `code-generator/cg-15d67a99-metronome` off `main`; one draft PR to `main`.

### Change — files (reference counts from `git diff --numstat 8777a87c 16a117c7`; B2a target in brackets)
1. internal/flow/release.go (ref +187/-16) [+164/-16]: take every hunk EXCEPT: the `sliceReleaseDone` struct;
   `sliceReleaseFailureQuestion`; in `reportSliceRelease` the `var flag flagRaised`, the failed branch that raises
   the AskDecide, `FlagID: flag.FlagID` in the emitted `releaseReported`, and the `if flag.Ask != "" {...} else`
   wrapper (call `d.finishSliceRelease(it, sl)` unconditionally after `EvRunClosed`); in `applyReleaseReported`'s
   slice branch the failed branch (`sl.ReleaseFailure, run.ReleaseFailure = ...`) — call `s.sliceReleased(sl)`;
   in `sliceReleased` drop `sl.ReleaseFailure` (`sl.ReleasePending, sl.Released = false, true`).
   Keep verbatim: `errors` import, `sliceReleased`, `finishSliceRelease`, `errorMessage`, `sliceEligible` (incl. the
   slice-ask block, AS2), `pendingTarget`, candidate struct + sort, slice `EvReleaseClaimed` emit,
   `releaseReported.SliceID` (`omitempty`), the `r.ReleaseSlice != ""` dispatch in `ReportReleaseWithConfirmation`,
   `ReleaseHistoryOf` refactor + `SliceReleaseHistoryOf` + `releaseHistory`.
   NEW (interim, 3 lines) in `reportSliceRelease`, after `report.Validate()`:
   `if report.Outcome == "failed" { return fail(CodeInvalid, "a failed release of slice %s cannot be reported yet; raise an ask on run %s instead, which keeps the slice release from being claimed again until it is answered", sl.ID, r.ID) }`
   followed by the reference's `report.Reason = ""` for the released case. `Check()` (release.go:59-70) unchanged.
2. internal/flow/events.go (ref +42) [+28]: take the slice branch in `release_claimed` apply (Stage/ReleaseSlice,
   CriteriaRevision, `sl.ReleaseRunID`, `it.ReleaseAttempts++`) and the slice branch in `run_closed` apply
   (clears `ReleaseRunID`, `ReleaseStalls++` on Released/LeaseExpired, `dropped` outcome on `LastRelease`).
   Leave out: `EvSliceReleaseDone` const, the flag-resolved `sl.ReleaseFailure` clearing hunk, the
   `case EvSliceReleaseDone` apply case (all B2b).
3. internal/flow/state.go (ref +5) [+4]: `Slice.Released`, `Slice.ReleaseRunID` (`release_run,omitempty`),
   `Slice.LastRelease` (`last_release,omitempty`), `Run.ReleaseSlice` (`release_slice,omitempty`). Not `ReleaseFailure`.
4. internal/flow/transitions.go (+3) verbatim: `withSlice(base, p.SliceID)` for slice claimed/reported.
5. internal/flow/dispatcher_drain.go (+4) verbatim: `Outcome` in the decoded payload; a slice release run is a
   permanent closure only for `release_reported` of its slice with outcome `released` and `CloseReported`.
6. internal/flow/commands.go (+5/-1) verbatim: `FlagRun` raises on `SubjectSlice` for a slice release run.
7. internal/flow/planned_release.go (+8/-1) verbatim: `plannedReleaseFinishes` split out of `finishesWithRelease`.
8. internal/flow/planning.go (+3/-1) verbatim: `SliceID` on `itemClaimed` / `ItemClaim` / `itemClaimFrom`.
9. internal/flow/rename_internal_test.go [+3/-3]: add `Slice.LastRelease{struct}`, `Run.ReleaseSlice`,
   `Slice.ReleaseRunID` (reference positions); NOT `Slice.ReleaseFailure`.
10. internal/flow/dispatcher_drain_internal_test.go (+14/-9) verbatim (`TestPendingClosureTerminalScope` gains
    released/failed `EvReleaseReported` cases; failed is not permanent).
11. internal/flow/slice_release_gate_test.go (ref +444/-2) [~+282/-1]:
    - keep: `context` import; `wantItemReleaseRefused` change (+3 claim check, refusal names
      "item I waits on the release of slice S"); helpers `claimSliceRelease`, `recorded`, `sliceReleaseHistory`,
      `wantSliceReleaseRun`, `releaseFinalSlice`; tests `TestSliceReleaseClaimAuto`,
      `TestSliceReleaseClaimExplicitItem`, `TestSliceReleaseReleasedClearsDependents`,
      `TestSliceReleaseFinalSliceFinishesItem`, `TestSliceReleaseFlagRaisesSliceAsk`,
      `TestSliceReleaseFinalSliceEntersDeploy`, `TestSliceReleaseFinalSliceAwaitsPlannedRelease`,
      `TestSliceReleaseEarlySliceFreesPlannedReleaseSlot`.
    - `TestSliceReleaseReleasedClearsDependents` gains the ~13-line transitions assertion carved from the
      reference's `TestSliceReleaseFailedKeepsReleasePending` (loop over `h.eng.Transitions`, each `release_*`
      transition has ItemID I1, SliceID I1.1, Runner release-runner) with want
      `[]string{"release_claimed", "release_reported"}`.
    - `TestSliceReleaseCountsAttemptsAndStalls`: keep the released cases only — the lease/ReleaseRun stalls part
      verbatim, and the third claim reports `released` (attempts 3, stalls 0); the `failed` variant is B2b.
    - NEW interim test (~16 lines), e.g. `TestSliceReleaseFailedReportRefusedUntilAsk`: claim the slice release,
      `ReportRelease(..., releaseFailed)` returns `CodeInvalid` naming slice I1.1 and the run id; no
      `release_reported` recorded; slice still release pending with `ReleaseRunID` = the run; `FlagRun` on the run
      then raises a slice ask and an explicit `ClaimRelease --item I1` is refused naming "waits on ask".
    - leave out (B2b): the replay subtest "gate on and off rebuild the live state", the `sliceReleaseEvents`
      change, `openFlags`, `gateFlag`, `raisedFlagID`, `failSliceRelease`, `TestSliceReleaseFailedKeepsReleasePending`,
      `TestSliceReleaseGateFailedRaisesDecide`, `...FailedBlocksReclaim`, `...FailedAnsweredClaimsAgain`,
      `...FailedDropEndsItem`.
12. SPEC.md [~+4..5]: the reference sentence after "...claiming a release run, in that order." through
    "finishes an item that needs no item-level Release", with the `failed` decide-ask clause replaced by the
    interim (a `failed` report is refused until the failed-release ask lands). Keep main's current SPEC.md text
    elsewhere (do not revert the watch-notify sentence).
13. docs/operations.md [+5]: only the new `release_claimed`/`release_reported` carrying `slice_id` + `run_closed`
    paragraph, verbatim. Do not add `slice_release_done` to the forward-only list (B2b). B2a adds no new event type.
14. docs/runners.md (ref +31/-4) [~+16/-3]: the first paragraph edit (item-level claim refusal sentence removed);
    the claim paragraph without its brief/history/`release-history?slice=`/text-output sentences (B2c);
    the report paragraph with the `failed` sentence replaced by the interim. Leave out the decide-ask paragraph
    (B2b) and the board/MCP paragraph (B2c).

Not touched: internal/api/**, internal/cli/**, ui/**, internal/flow/fix_forward.go, internal/flow/settings.go,
docs/configuration.md, internal/github/merge_pr.go, merge-settings code in internal/flow/merge.go,
internal/github/human_review.go, human-review/review settings code, internal/flow/testdata/**.
If B2a genuinely needs a boundary file, stop and report before pushing.

## Requirements
- R1 (playlist-tech/metronome): With the gate on, a release claim (auto or `--item`) takes a pending slice release of
  an item that holds its Release slot before the item-level release, records `release_claimed` with `slice_id`,
  and an explicit claim with no claimable slice release is refused "item I waits on the release of slice S: <reason>".
- R2 (metronome): A `released` report on a slice release run records `release_reported` with `slice_id`, marks the slice
  released, clears dependents' `waits_on` (`clearWaitsOn`), closes the run, records `LastRelease`, and finishes the
  item / frees or hands on its Release slot / enters deploy / awaits the planned release via `finishSliceRelease`.
- R3 (metronome): Slice release runs count `ReleaseAttempts` per claim and `ReleaseStalls` on released/lease-expired
  closes (reset on `released`), as item release runs do; a run closed without a report records `dropped` on the slice.
- R4 (metronome): `permanentClosure` treats a reported slice release run as permanently closed only on a terminal
  `released` outcome; a `failed` report stays on the unconfirmed-remote path.
- R5 (metronome): `FlagRun` on a slice release run raises the ask on the slice, and an open slice ask blocks claiming its release.
- R6 (metronome): `SliceReleaseHistoryOf` returns only that slice's attempts; `ReleaseHistoryOf` excludes slice release runs.
- R7 (metronome): Interim — a `failed` report on a slice release run returns `CodeInvalid` with exactly the message
  "a failed release of slice %s cannot be reported yet; raise an ask on run %s instead, which keeps the slice release from being claimed again until it is answered", recording nothing.
- R8 (metronome): Gate stays off: `Check()` still refuses `release.slice_gate: true` ("not yet implemented"); setter
  untouched; `ReleasePending` set only under `sliceGate()`; new JSON fields `omitempty`; behaviour, events and replay
  with the setting off identical to main; `internal/flow/testdata` unchanged.
- R9 (metronome): Shared registries hold only B2a entries (SPEC.md sentence, operations.md `slice_id` paragraph,
  runners.md claim/report paragraphs, inventory entries `Slice.LastRelease`, `Run.ReleaseSlice`, `Slice.ReleaseRunID`).
- R10 (metronome): Scope/size/boundaries — carved from 16a117c7, no B2b/B2c/B3 content, no boundary file edited,
  non-generated changed lines vs main ≈578 and ≤650 (excluding internal/api/board/assets/index.js).
- R11 (metronome): One DRAFT PR to main containing AB#1604044, the off/turned-on-later table (B2b failed-release ask
  and removal of the interim + its test; B2c surfaces; B3 setter), the interim statement, the template's
  `## Security Impact` heading with "documented below" ticked and explained, and no Slack links or Slack/agent
  attribution in PR, commits or comments. Left as draft; never converted.

## Acceptance checks
- A1 (R1, metronome, L1): `go test ./internal/flow -run 'TestSliceReleaseClaimAuto|TestSliceReleaseClaimExplicitItem|TestSliceGateExplicitClaimWaitsOnPendingRelease' -count=1` passes; reverting the `ClaimRelease` slice hunk in release.go makes TestSliceReleaseClaimAuto and TestSliceReleaseClaimExplicitItem fail (TestSliceGateExplicitClaimWaitsOnPendingRelease is a regression guard only).
- A2 (R2, metronome, L1): `go test ./internal/flow -run 'TestSliceReleaseReleasedClearsDependents|TestSliceReleaseFinalSlice|TestSliceReleaseEarlySliceFreesPlannedReleaseSlot' -count=1` passes; reverting `reportSliceRelease`'s released path / `finishSliceRelease` / transitions.go hunk / planned_release.go hunk each makes a test fail.
- A3 (R3, metronome, L1): `go test ./internal/flow -run TestSliceReleaseCountsAttemptsAndStalls -count=1` passes; reverting the events.go counting lines makes it fail.
- A4 (R4, metronome, L1): `go test ./internal/flow -run TestPendingClosureTerminalScope -count=1` passes; reverting the dispatcher_drain.go hunk makes it fail.
- A5 (R5, metronome, L1): `go test ./internal/flow -run TestSliceReleaseFlagRaisesSliceAsk -count=1` passes; reverting the commands.go hunk makes it fail.
- A6 (R6, metronome, L1): A2's `TestSliceReleaseReleasedClearsDependents` asserts `SliceReleaseHistoryOf` has 1 attempt and item history 0; passes.
- A7 (R7, metronome, L1): the new interim test passes; deleting the 3 interim lines makes it fail.
- A8 (R8, metronome, L1): `git diff origin/main -- internal/flow/testdata` is empty; `go test ./internal/flow -run 'TestSliceReleaseGateReplay|TestSliceGate' -count=1` passes (incl. the "not yet implemented" refusal at slice_release_gate_test.go:110); `grep -n 'not yet implemented' internal/flow/release.go` still matches in `Check()`.
- A9 (R9, metronome, L1): `go test ./internal/flow -run 'TestRenameTypeInventory' -count=1` passes; `grep -c 'Slice.ReleaseFailure\|slice_release_done\|SliceReleaseChoices\|sliceReleaseFailureQuestion' -r internal docs SPEC.md` finds no new occurrences vs main.
- A10 (R10, metronome, L1): `git diff --numstat origin/main...HEAD -- . ':!internal/api/board/assets/index.js'` sums to ≤650 (target ≈578); `git diff --name-only origin/main...HEAD` lists only files 1-14 above.
- A11 (R8/R10, metronome, L2 CI mirror): `test -z "$(gofmt -l .)" && go vet ./... && go test -race ./...` pass locally, and the PR's GitHub Actions `ci.yml` checks are green.
- A12 (R11, metronome, L2): PR read back via GitHub tools is draft, base main, body contains `AB#1604044`, `## Security Impact` with the second box ticked, the B2b/B2c/B3 statements, the interim statement, and no "slack" (case-insensitive) or agent attribution.

## Out of scope
B2b (failed-slice-release AskDecide, `sliceReleaseFailureQuestion`/choices, failure-ask reclaim blocking via
`Slice.ReleaseFailure`, drop choice, `slice_release_done`, replay subtest, failed cases of attempts/stalls test,
removing the interim and its test); B2c (API brief release context, server routes, CLI release/finish, MCP
prepareFinishRelease, board UI, generated bundle, browser tests); B3 (setter accepting `true`); closing PR #524;
any boundary file.
