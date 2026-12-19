# Code request cg-8df8b4ac — spec

## Ask

AB#1604044 part C (the last piece). #683 (B3) and #685 are merged; main is `8d11972`. Fresh change off `main`
at `8d11972`, opened as a draft PR.

Goal: let `merge.land_before_dependents` work for items that need Release, which
`State.landsBeforeDependents` in `internal/flow/merge.go` blocks today. With `release.slice_gate` on, an early
merge takes the Release slot first (`mergeNeedsReleaseSlot`), so it can no longer skip Release.

Scope from the requester:
1. `landsBeforeDependents` returns
   `LandBeforeDependents && (!s.releaseRequired(it) || s.sliceGate(it.Workstream))`; the comment above it
   matches. #493's reference commit `ef35458` is reference only. Check every caller.
2. Failing-first tests in `internal/flow/merge_dependents_test.go` (and/or `slice_release_gate_test.go`).
3. Docs: `SPEC.md` (~line 1953) and `docs/configuration.md` get the slice-gate exception, stated as what is.

Opt-in: both settings stay off by default; with either off, behaviour and replay are unchanged; the PR body says so.
Process: measure the diff before the first push; if over ~400 non-generated lines, propose a split and stop.
Tick one Security Impact option. `AB#1604044` in the body, no Slack links. gofmt, build, vet and
`go test ./...` pass. Draft until the requester marks it ready. The requester merges.

Answers: none (no questions asked).

## Assumptions

- AS1. The ask places `mergeNeedsReleaseSlot` at `merge.go:648`; on main `merge.go:648` is its call site in
  `mergeReadinessBlocker` and the definition is `internal/flow/release.go:194`. The spec uses the real locations.
- AS2. `ef35458` is not in the shallow clone and is not needed: the change is the one-line expression the
  requester gave, applied to main as it is now.
- AS3. The 400-line threshold counts added+deleted lines in `git diff --stat origin/main` excluding
  `testdata/`. Expected size is well under 100 lines; no split is planned.
- AS4. "All 7 CI jobs": on a PR that touches only Go and Markdown, `ci.yml` runs `test`, `azure-cli`, `windows`,
  `postgres`, `helm`, `browser` (6 jobs); `release.yml` runs on pull requests only for `Dockerfile`,
  `.dockerignore`, `go.mod`, `go.sum` changes, and its `image` job only on push. The builder reports every check
  that actually ran on the PR head, by name, and says which of the requester's 7 did not run and why.
- AS5. Security Impact: "No security impact" (scheduling/merge-order logic only; no auth, secrets, input or
  network change).
- AS6. The poller's `heldBehind` (`internal/github/poll_auto_merge.go:324`) already skips waiting siblings
  whenever `policy.LandBeforeDependents` is on and leaves release gating to the tracker; its code is unchanged,
  and its comment ("the tracker still refuses release-gated items itself") is updated, since under the slice gate
  the tracker lets release-gated items land early after taking the Release slot.
- AS7. Replay: `State.keepsReleaseSlot` (`release.go:152`) runs in the `EvApprovalWithdrawn` apply path
  (`internal/flow/events.go:1939`) and reaches `landsBeforeDependents` through `releaseSlotNeeded` ->
  `mergeNeedsReleaseSlot`. With either setting off, or the item not release-required, the result is unchanged.
  Only a log recorded with release required + `land_before_dependents` on + `slice_gate` on could project
  differently. If the builder finds that an existing `testdata` log or golden would change, it stops and returns
  `spec-issue` with the evidence; it does not edit goldens or add event fields.

## Repository: playlist-tech/metronome

Go module (`go.mod`), CI on GitHub Actions (`.github/workflows/ci.yml`, `release.yml`, `cli-race-macos.yml`
scheduled only). No CODEOWNERS file. Local checks: `CONTRIBUTING.md` "Before you push". PR body from
`.github/PULL_REQUEST_TEMPLATE.md` (Summary, Files Changed, Security Impact, Decisions, Open questions).
AGENTS.md: no narrative comments, comments describe code as it is, keep names generic.

### Change

- `internal/flow/merge.go:690-692` `State.landsBeforeDependents`: return
  `s.Workstreams[it.Workstream].MergeSettings().LandBeforeDependents && (!s.releaseRequired(it) || s.sliceGate(it.Workstream))`.
- `internal/flow/merge.go:685` the comment above `decider.landsBeforeDependents` ("Release-gated items keep
  waiting for every slice: an early merge would bypass the Release slot.") is rewritten to describe the new rule
  (release-gated items land early only under the slice gate, where the merge takes the Release slot).
- Tests (new) in `internal/flow/merge_dependents_test.go` and/or `internal/flow/slice_release_gate_test.go`.
- `SPEC.md:1952-1954` and `docs/configuration.md:890` gain the slice-gate exception.
- `internal/github/poll_auto_merge.go:323` comment only if it becomes inaccurate (AS6).

### Callers to check (all on main)

- `decider.mergeReadinessBlocker` — `merge.go:645` (dependents excused) and `merge.go:648` (release-slot wait via
  `mergeNeedsReleaseSlot`).
- `decider.heldBehind` — `merge.go:680-683`; used by `auto_merge.go:111` (`liveApprovals`), `auto_merge.go:174`,
  `:213` (`autoMergeFallbackReason`), `:228` (`autoMergeEligible`).
- `State.mergeNeedsReleaseSlot` — `release.go:194-199`: its `releaseRequired && landsBeforeDependents &&
  landsAhead` disjunct is unreachable on main and becomes live. Its callers: `commands.go:2725`, `:2730` (take the
  slot at approval), `release.go:165` (`releaseSlotNeeded`, used by `keepsReleaseSlot` and `releaseSlotIdle`),
  `release.go:263`, `release.go:313` (`wantsReleaseSlot`, used at `commands.go:2618`, `:2965`).
- Apply path: `events.go:1939` (AS7).
- Poller: `internal/github/poll_auto_merge.go:45`, `:340` call the poller's own `heldBehind` (`:324`), which does
  not call `landsBeforeDependents` (AS6).

Depends on: nothing outside this repository.

## Order

Single repository; no ordering.

## Requirements

- R1 (playlist-tech/metronome): `State.landsBeforeDependents` is true when `merge.land_before_dependents` is on and
  the item either does not require Release or its workstream has `release.slice_gate` on; otherwise false. The
  comment above it describes this rule as it is.
- R2 (playlist-tech/metronome): With release required, `land_before_dependents` on and the slice gate on, an
  approved slice whose only unapproved siblings wait on it gets its merge ask (or auto-merge hold) before those
  dependents are approved, and the item takes the Release slot (`HoldsRelease`/slot usage) before or as that
  merge becomes ready; if no Release slot is free, readiness reports `no longer ready: waiting for a release slot`.
- R3 (playlist-tech/metronome): With the slice gate off, a release-required item keeps waiting for every slice:
  `TestLandBeforeDependentsKeepsReleaseGatedItemsWaiting` passes unmodified.
- R4 (playlist-tech/metronome): With `land_before_dependents` off, behaviour is unchanged (gate on or off):
  existing tests pass unmodified and a new test shows no early merge ask for a release-required item with the gate on.
- R5 (playlist-tech/metronome): Replay is unchanged: every `internal/flow/testdata` file is byte-identical to
  `main`, existing replay tests pass, and the new R2 scenario replays identically (`identicalReplay`). AS7 governs
  a divergence.
- R6 (playlist-tech/metronome): `SPEC.md` (the `merge.land_before_dependents` paragraph, lines ~1947-1958) and
  `docs/configuration.md` (the `land_before_dependents` paragraph, ~885-894) state that release-required items
  keep waiting for every slice unless `release.slice_gate` is on, in which case an early merge first takes the
  Release slot. Present tense, no history. The readiness-reason sentence in SPEC.md stays consistent.
- R7 (playlist-tech/metronome): Every caller listed under "Callers to check" is reviewed; the PR body's Decisions
  section names which callers change behaviour and which do not.
- R8 (playlist-tech/metronome): Hygiene and process: `gofmt -l .` empty; `go build ./...`, `go vet ./...`,
  `go test ./...` pass; diff measured before first push and under ~400 non-generated lines (else stop and propose
  a split); draft PR from `code-generator/cg-8df8b4ac-metronome` to `main` built from the PR template with exactly
  one Security Impact box ticked, `AB#1604044` in the body, no Slack links, and a statement that both settings are
  off by default and with either off behaviour and replay are unchanged. The PR stays draft.

## Acceptance checks

- A1 (R1, R2; playlist-tech/metronome; level 1): new test in `internal/flow/merge_dependents_test.go` or
  `slice_release_gate_test.go` (e.g. `TestLandBeforeDependentsReleaseGatedUnderSliceGate`): release required
  (tier 2, auto tiers per harness), `land_before_dependents` on, `release.slice_gate` on, plan `[nil, [1]]`;
  approve `I1.1`; expect merge ask open (or hold started) on `I1.1` while `I1.2` is unapproved, and the item holds
  the Release slot. `go test ./internal/flow -run <name>` fails on `main` and passes on the branch.
- A2 (R2; playlist-tech/metronome; level 1): new test with the Release limit already used: readiness reports
  `no longer ready: waiting for a release slot` and no merge ask. `go test ./internal/flow -run <name>` passes.
- A3 (R3; playlist-tech/metronome; level 1): `go test ./internal/flow -run TestLandBeforeDependentsKeepsReleaseGatedItemsWaiting`
  passes and `git diff origin/main -- internal/flow/merge_dependents_test.go` shows that function unchanged.
- A4 (R4; playlist-tech/metronome; level 1): new test with `land_before_dependents` off, gate on, release
  required: no merge ask on `I1.1` before `I1.2` is approved, readiness names the dependent sibling. Passes.
- A5 (R5; playlist-tech/metronome; level 1): `git diff --exit-code origin/main -- internal/flow/testdata` exits 0;
  `go test ./internal/flow` passes; A1's test ends with `identicalReplay(h, "I1.1")`.
- A6 (R6; playlist-tech/metronome; level 1): `git diff origin/main -- SPEC.md docs/configuration.md` shows the
  slice-gate exception added inside the `merge.land_before_dependents` paragraph of SPEC.md and the
  `land_before_dependents` paragraph of docs/configuration.md, and the sentence "keep waiting for every slice" in
  each now carries the `release.slice_gate` exception; no other paragraph changes.
- A7 (R7; playlist-tech/metronome; level 1): PR body Decisions lists the callers from this spec with
  changed/unchanged behaviour.
- A8 (R8; playlist-tech/metronome; level 1): `gofmt -l .` prints nothing; `go build ./...`, `go vet ./...`,
  `go test ./...` exit 0 (`corvus-tool pkg exec --` for module downloads).
- A9 (R8; playlist-tech/metronome; level 2): CI on the PR head: every `ci.yml` job (`test`, `azure-cli`,
  `windows`, `postgres`, `helm`, `browser`) and any `release.yml` job that runs complete green; the PR is a draft
  and `git diff --stat origin/main` (excluding testdata) is under 400 lines.

- A10 (R2; playlist-tech/metronome; level 1): new test continuing A1's scenario: after `I1.1` merges early, the
  item still holds the Release slot while `I1.2` is claimed, approved and merged, and the item then goes through
  Release (it does not finish without Release). `go test ./internal/flow -run <name>` passes.

## Out of scope

- Changing defaults of `merge.land_before_dependents` or `release.slice_gate`.
- New event types, event fields, or `docs/operations.md` upgrade notes (none expected; if needed, AS7 applies).
- Poller logic changes in `internal/github/poll_auto_merge.go` beyond a comment.
- Marking the PR ready or merging it.
- `DECISIONS.md` (frozen).
