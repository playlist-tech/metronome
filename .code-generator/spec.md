# Code request cg-463a0214 — metronome PART B2c (slice release gate surfaces)

## Ask
Build PART B2c of the opt-in per-slice release gate in playlist-tech/metronome as a fresh branch off main
at 5dc3bd9, opened as ONE draft pull request (Azure Boards AB#1604044). B2c is exactly the SURFACE hunks of
reference commit 16a117c7 (branch code-generator/cg-69ea514d-metronome, head of closed PR #524) that A
(fc5145a), B1 (897215e), B2a (111671a) and B2b (5dc3bd9) did not already land. Carry B2c's behaviour into
main's current structure where main moved. No answers were needed.

## Assumptions
- The reference's own changes are `git diff 8777a87c 16a117c7` (8777a87c = merge-base of 16a117c7 and
  origin/main). `git diff origin/main 16a117c7` is NOT the carve: it also reverts main's later work.
- From that set, already on main (do not re-add): every internal/flow hunk; docs/operations.md
  (`slice_release_done` and the `release_claimed`/`release_reported` carrying `slice_id` paragraph,
  docs/operations.md:185-193); the first, third and fourth slice-release paragraphs of docs/runners.md
  (### Slice releases, ~docs/runners.md:2884-2910); the SPEC.md slice_gate bullet (SPEC.md:321-325) except
  the brief clause.
- Missing on main, and therefore B2c: internal/api/brief.go, internal/api/server.go, internal/cli/release.go,
  internal/cli/mcp_items.go, ui/src/{nextStep.ts,derive.ts,api.ts,FullBoard.tsx,Columns.tsx,MyWork.tsx},
  the new test file internal/api/board_slice_release_browser_test.go, the added tests in
  internal/api/slice_release_gate_test.go and internal/cli/slice_release_gate_test.go, the brief/history
  paragraph and board/MCP sentences of docs/runners.md, and the SPEC.md brief clause.
- Main's board already uses FullBoard.tsx (releaseItems at ui/src/FullBoard.tsx:472, Release count at :515)
  and Columns.tsx ItemCard (ui/src/Columns.tsx:181); the reference hunks apply to those lines directly.
- The bundle internal/api/board/assets/index.js (linguist-generated per .gitattributes) is rebuilt with
  `(cd ui && npm ci && npm run build)` (README.md:529) wrapped in `corvus-tool pkg exec --`; ui/.nvmrc pins
  Node 24.13.0 while the image has Node 22, so the builder uses Node 24.13.0 (e.g. via
  `corvus-tool pkg exec -- npx -y node@24.13.0 ...`) when Node 22 output differs, and verifies with
  ui/check-bundle.sh after committing.
- Branch: code-generator/cg-463a0214-metronome off main 5dc3bd9; PR base main; draft.

## Repository playlist-tech/metronome (only repository; no ordering)
CI: GitHub Actions, .github/workflows/ci.yml (gofmt, go vet, `go test -race ./...`, postgres, windows,
azure-cli, browser). PR template: .github/PULL_REQUEST_TEMPLATE.md. No CODEOWNERS.

Change (carve from 16a117c7, adapting to main):
1. internal/api/brief.go: `ReleaseSlice` type and `ReleaseBrief.Slice *ReleaseSlice json:"slice,omitempty"`
   (type ReleaseBrief at :362); `SliceID: c.SliceID` in `PlanBriefClaim` (:279) and `ReleaseBriefClaim`
   (:371); in `ReleaseContext` (:376) rename param to `boardSlices`, and when `c.SliceID != ""` error if the
   slice is not on the item, set `p.Slice` (id, title, repo, criteria, dependents = non-dropped item slices
   whose `After` contains it, using the repo's `flow.SliceDropped` status as `flow.ReleaseSliceIDs`
   (internal/flow/release.go:345) does) and restrict `prs` to that slice.
2. internal/api/server.go: `releaseHistory` (:1320, route :487) honours `?slice=ID` — 404 unless the slice
   exists on that item, else `st.SliceReleaseHistoryOf` (internal/flow/release.go:716); `releaseRunBrief`
   (:1469) sets `SliceID: run.ReleaseSlice` and uses the slice history for a slice release run.
3. internal/cli/release.go: `claimRelease` (:20) fetches `/release-history?slice=` (url.QueryEscape) for a
   slice claim; `writeReleaseText` (:55) prints `run R claimed slice S of item I for release; lease until ...`
   and `dependents waiting on this release: ...`.
4. internal/cli/mcp_items.go: `prepareFinishRelease` (:120) refuses with CodeConflict
   `item I waits on the release of slice S` when any board slice of the item has `ReleasePending`, or the
   item's `ReleaseWait.Kind == "slice"` — the same pending-slice check `ReleaseDoneIf`
   (internal/flow/commands.go:2382) applies. The check runs BEFORE the existing `planStatusError` status check,
   so an executing item is refused naming the slice, not with the generic status error.
5. ui/src/api.ts: `release_pending?: boolean` on Slice (:94), `release_slice?: string` on Run (:109).
6. ui/src/derive.ts: `openReleases` (:81) keeps only item-level runs; new `openSliceReleases` keyed by
   `release_slice`; `mineItems` (:112) matches a slice release runner.
7. ui/src/nextStep.ts `nextStepAction` (:43): capture `raised = flags` before the merged/dropped filter; for an
   executing/releasing item with a `release_pending` slice: open slice release run → wait text; else an
   answerable ask on the pending slice id from `raised`, else an item-level (`subject.kind === 'item'`)
   answerable ask → answer; else `metronome next --stage release --runner R --item ID`. Never release-done.
8. ui/src/FullBoard.tsx (:472, :515): Release column/count = `holds_release && status !== 'executing' ||
   release_wait?.kind === 'slice'`. ui/src/Columns.tsx (:181) falls back to a part's open slice release run.
   ui/src/MyWork.tsx (:48) adds a `release` row for each part's open slice release run.
9. internal/api/board/assets/index.js (+ any other internal/api/board/ output) rebuilt, never hand-edited.
10. docs/runners.md: B2c's brief/history paragraph and board/MCP sentences from 16a117c7 inserted into
    `### Slice releases` without changing the existing landed paragraphs. SPEC.md: the `whose brief lists only
    that slice's PR and history` clause in the slice_gate bullet (SPEC.md:322-323).
11. Tests (from 16a117c7, adapted): internal/api/slice_release_gate_test.go `mergedMarkedSlice` helper
    (refactor of TestBoardNamesSliceReleaseWait :91), `TestSliceReleaseBrief`, `TestSliceReleaseHistoryRoute`;
    internal/cli/slice_release_gate_test.go `mergedMarkedSliceEnv`, `publishThenConsume`,
    `TestNextSliceReleaseBrief`, `TestPrepareFinishReleaseRefusesSliceWait`; new
    internal/api/board_slice_release_browser_test.go `TestBoardPageSliceReleasePending`,
    `TestBoardPageSliceReleaseLastSlicePending` (uses boardBrowserPath, openBoardBrowser,
    boardSnapshotServer from internal/api/board_page_browser_test.go), including fixtures where every slice is
    merged and the last is release_pending, for an executing and a releasing item, asserting the slice-release
    claim (or open run, or answering an open ask) and never release-done.

Depends on: flow symbols already on main — `Run.ReleaseSlice` (internal/flow/state.go:457),
`Slice.ReleasePending` (state.go:355), `Item.SliceReleaseSlot` (state.go:182), `ItemClaim.SliceID`,
`State.SliceReleaseHistoryOf`, `ReleaseWait` kind `slice`.

## Requirements
- R1 (playlist-tech/metronome): a slice release brief carries `slice` {id,title,repo,criteria,dependents with
  dropped siblings skipped}, `claim.slice_id`, and `prs` with only that slice's PR; item briefs unchanged.
- R2 (playlist-tech/metronome): `GET /v1/items/{id}/release-history?slice=ID` returns that slice's history,
  404 for a slice not on the item; the run brief of a slice release run uses it.
- R3 (playlist-tech/metronome): `metronome next --stage release` fetches the slice history and prints the slice
  claim text and dependents.
- R4 (playlist-tech/metronome): MCP `finish_release` (prepareFinishRelease) refuses an item with a pending slice
  release naming the slice, for executing and releasing items (carried item 2).
- R5 (playlist-tech/metronome): board Release column shows Releasing items plus gated Executing items with a
  pending slice release / `slice` release_wait; nextStep never offers release-done while a slice release is
  pending (carried item 1).
- R6 (playlist-tech/metronome): nextStep's pending branch finds an open ask on the pending slice from the list
  captured before the merged-slice filter (carried item 3), and its fallback matches only item-level asks
  (carried item 4).
- R7 (playlist-tech/metronome): derive.ts openReleases/openSliceReleases include slice release runs so My Work
  shows the row and lease timer for the runner's own slice release run (carried item 5).
- R8 (playlist-tech/metronome): the embedded board bundle is rebuilt from ui/ with the repo's build and is
  reproducible (ui/check-bundle.sh clean).
- R9 (playlist-tech/metronome): docs/runners.md and SPEC.md gain only B2c's entries.
- R10 (playlist-tech/metronome): constraints — gate stays off (PartialReleaseSettings.Check at
  internal/flow/release.go:60 still refuses slice_gate true with CodeInvalid, untouched); no internal/flow
  changes; internal/flow/testdata identical to main; TestRenameTypeInventory passes; boundary files
  internal/github/merge_pr.go (blob d98b4e03), internal/flow/merge.go (13e4ea9f), internal/github/human_review.go
  (2160c0d7) and internal/flow/review.go byte-identical and absent from the PR.
- R11 (playlist-tech/metronome): non-generated diff vs main ≈361 lines and ≤600 (else push nothing and report a
  split); exactly one DRAFT PR whose body has `AB#1604044`, states the setter still refuses
  release.slice_gate: true and B3 enables it, has `## Security Impact` exactly with "documented below" ticked,
  no Slack links; every behavioural change has a test proven to fail without it (stash hunk, record failure).

## Acceptance checks
- A1 (R1, metronome, level 1): `go test -count=1 -run 'TestSliceReleaseBrief' ./internal/api` → PASS; fails with
  the brief.go hunk stashed.
- A2 (R2, metronome, level 1): `go test -count=1 -run 'TestSliceReleaseHistoryRoute|TestBoardNamesSliceReleaseWait' ./internal/api`
  → PASS; fails with the server.go hunk stashed.
- A3 (R3, metronome, level 1): `go test -count=1 -run 'TestNextSliceReleaseBrief|TestListWorkNamesSliceReleaseWait' ./internal/cli`
  → PASS; fails with the release.go hunk stashed.
- A4 (R4, metronome, level 1): `go test -count=1 -run 'TestPrepareFinishReleaseRefusesSliceWait' ./internal/cli`
  → PASS (executing and releasing subtests, each asserting the text `item I1 waits on the release of slice I1.1`);
  fails with the mcp_items.go hunk stashed.
- A5 (R5, R6, R7, metronome, level 2): `METRONOME_BROWSER=<chromium> go test -count=1 -run '^TestBoardPageSliceRelease' ./internal/api`
  → PASS; each of the nextStep/derive/FullBoard hunks reverted (and bundle rebuilt) makes it fail; if no
  Chromium is available locally, obtain one (e.g. via `corvus-tool pkg exec --` with Playwright/puppeteer's
  Chromium) so the fail-without-hunk runs can be done; if that is impossible, the CI `browser` job proves
  the pass and the builder reports the UI fail-without proofs as a gap.
- A6 (R8, metronome, level 2): `(cd ui && npm ci && npm run build)` then `ui/check-bundle.sh` on the committed
  head → exit 0, no diff under internal/api/board.
- A7 (R9, metronome, level 1): `git diff origin/main -- SPEC.md docs/` shows only additions/edits inside the
  slice_gate bullet and `### Slice releases`; docs/operations.md and docs/configuration.md unchanged.
- A8 (R10, metronome, level 1): `git diff --name-only origin/main -- internal/flow` empty;
  `git diff origin/main -- internal/flow/testdata` empty; `go test -count=1 -run 'TestRenameTypeInventory' ./internal/flow`
  PASS; `git rev-parse HEAD:internal/github/merge_pr.go HEAD:internal/flow/merge.go HEAD:internal/github/human_review.go HEAD:internal/flow/review.go`
  equal to origin/main's; `grep -n 'slice_gate cannot be true' internal/flow/release.go` present.
- A9 (R1-R10, metronome, level 2): `test -z "$(gofmt -l .)" && go vet ./... && go test -race ./...` → PASS;
  CI (.github/workflows/ci.yml) green on the PR head.
- A10 (R11, metronome, level 1): `git diff --numstat origin/main -- . ':!internal/api/board'` total ≤600
  (target ≈361) measured before first push; PR is draft, body contains `AB#1604044`, exact `## Security Impact`
  heading with the second option ticked, no `slack.com` text.

## Out of scope
internal/flow (all of it, including PartialReleaseSettings.Check — B3 changes the setter); docs/operations.md
and docs/configuration.md; merge/review settings code; any refactor beyond the carved hunks. If a surface hunk
needs a flow change to work, the builder stops and reports `spec-issue` before pushing.
