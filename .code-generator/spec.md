# Spec — cg-d0c99493 (Part B3 of the opt-in per-slice release gate)

## Ask
Build PART B3, the final part of the opt-in per-slice release gate in `playlist-tech/metronome`, as a new branch off `main` at `659fb46`, opened as ONE DRAFT pull request (Azure Boards AB#1604044). Parts A, B1, B2a, B2b and B2c are merged. B3 removes the setter's refusal of `release.slice_gate: true` so the gate can be set. It also stops printing an empty dependents line in the CLI release text and updates the docs. No answers were given; there were no questions.

## Assumptions
- AS0 The ask's SIZE rule, verbatim: "Aim for 300 non-generated lines or fewer — this should be a small part. Measure the non-generated diff against main BEFORE the first push (the board bundle internal/api/board/assets/index.js is linguist-generated and excluded from the count). If it would exceed 300, do not silently push past it: report the measured per-file counts and why, and push only if the overage is genuinely test coverage rather than scope creep." So the limit is 300 non-generated lines. Going over is allowed ONLY when every line beyond 300 is in `_test.go` files. In that case the builder reports per-file counts and the reason in its result and in the PR's Decisions section. If any non-test overage remains, the builder must not push and returns `spec-issue` with the counts.
- AS1 The ask's item 2 reads, verbatim: "when the slice has no dependents, do not print an empty `dependents waiting on this release:` line. Either omit the line entirely or print "none" — your choice, pick whichever reads better next to the surrounding output and say which you chose and why." So printing "none" is an option the requester granted, not a deviation. Choice: print `dependents waiting on this release: none` when the slice has no dependents, instead of leaving the line out. The surrounding release text already states empty facts explicitly (`history: no earlier release attempt`). A release runner reading the brief learns that nothing waits on this slice, which an absent line would not tell them.
- AS2 There is exactly ONE refusal site in production code: `PartialReleaseSettings.Check()` at `internal/flow/release.go:66-68`. It is reached by all three paths:
  - `workstream set` → API → `Engine.SetReleaseSettings` → `partial.Validate()` → `Check()` (release.go:86, 55-56);
  - the instance file's `workstream_defaults.release` → `internal/instance/config.go:562` and `internal/flow/settings.go:50`; `--inherit` makes those defaults effective;
  - the instance file's `workstreams[].release` → `internal/instance/config.go:680`.
  Replay goes through `ReleaseSettings.Validate()` (release.go:33, events.go:576), which only checks `claim_tiers` and never refused `slice_gate`. Removing the one `if` block covers every path. The builder must re-grep and confirm this.
- AS3 Text that is not a refusal, but states the refusal, also has to change so it stays true:
  - the CLI help line `internal/cli/cli.go:119` ("reserved for the slice release gate; true is refused for now");
  - the test-helper comments that say "the setter refuses true": `internal/flow/slice_release_gate_test.go:324`, `internal/cli/slice_release_gate_test.go:88` and `internal/api/slice_release_gate_test.go:54`.
  The builder fixes only those comments and keeps the log-rewrite helpers' bodies as they are, so the B1–B2c tests are untouched in behaviour.
- AS4 Four existing tests assert the refusal and are inverted to assert acceptance. Running each inverted assertion against unchanged code is the failing-first evidence:
  - `TestReleaseSliceGateSetting` (internal/flow/slice_release_gate_test.go:76);
  - `TestWorkstreamSetReleaseSliceGate` (internal/cli/slice_release_gate_test.go:44);
  - `TestReleaseSettingsRoutePartial` (internal/api/slice_release_gate_test.go:28);
  - `TestReleaseSliceGateConfigRefusesTrue` (internal/instance/config_test.go:1595), renamed to say it accepts true.
- AS5 The edits to SPEC.md and docs/runners.md trip PR Sentry's `agent-instructions` person-review guard (.github/pr-sentry/rules.yaml). This is expected and accepted, because the requester reviews the draft themself.
- AS7 Switching the gate while slices are in flight is a consequence of B3, and it uses only the live reads that B1–B2c already have:
  - `sliceGate` at merge (commands.go:2342), which emits `slice_release_pending` and calls `holdReleaseSlot`;
  - `mergeNeedsReleaseSlot` at approval (commands.go:2522/2527) and in auto-merge readiness (merge.go:547);
  - `keepsReleaseSlot` (release.go:132).
  Release claims never consult the gate. A local probe (refusal removed in scratch only, not committed) showed two things:
  - (a) gate ON after a marked slice is approved: the human merge records it release pending, the item takes a slot, and dependents wait until `released` frees them;
  - (b) gate OFF while a slice is release pending: the pending release still drains (claim → `released` frees dependents and the slot).
  B3 therefore adds no in-flight handling. It pins (a) and (b) with tests (T9, T10). One edge stays as it is, because fixing it would change B-part behaviour, which the ask says to report rather than build: an approved marked slice whose gate was turned on after approval, in an auto-merge workstream with free release capacity, shows auto-merge readiness `no longer ready: waiting for a release slot` until the next release-slot fill or a human merge. The builder reports it under the PR's `## Open questions`. If T9/T10 show anything stranded, the builder STOPS and returns `spec-issue`.
- AS8 "Review settings" means `internal/flow/review.go` (ReviewSettings/SetReviewSettings). "Merge settings" means `internal/flow/merge.go`. Neither is touched.
- AS6 The reference commits ef35458 and 19eb0a1 are intent only. The change is applied against main at 659fb46.

## Repository: playlist-tech/metronome (the only repository)
Go module `github.com/jystringfellow/metronome`. CI is GitHub Actions `.github/workflows/ci.yml`: `test -z "$(gofmt -l .)"`, `go vet ./...` and `go test -race ./...`, plus postgres, helm, ui bundle and browser jobs. The PR template is `.github/PULL_REQUEST_TEMPLATE.md`. The board bundle `internal/api/board/**` is linguist-generated (.gitattributes). It does not change here.

### Change
1. `internal/flow/release.go`: delete the `if p.SliceGate != nil && *p.SliceGate { return "release.slice_gate", fail(CodeInvalid, ...) }` block in `PartialReleaseSettings.Check()`. Do NOT change:
   - the `omitempty` on `ReleaseSettings.SliceGate`;
   - `settingsUpdate` and `scalarSetting("release.slice_gate", ...)` (internal/flow/settings.go:206), which handle forward-only recording and the "own" lists.
   So `false`/unset serialises exactly as today.
2. `internal/cli/release.go` `writeReleaseText` (line 64): when `len(p.Slice.Dependents) == 0`, print `dependents waiting on this release: none`; otherwise print as today.
3. `internal/cli/cli.go:119` help text: describe `--release-slice-gate true|false` as turning the opt-in per-slice release gate on or off (default false). The help must still contain the substring `--release-slice-gate true|false`, which `internal/cli/slice_release_gate_test.go:83` asserts.
4. Docs, stating only what is true now:
   - `docs/configuration.md` ~926-933: `slice_gate` (default `false`) is an opt-in per-slice release gate for slices planned with `"release": true`; setting it to `true` turns it on. Make the forward-only sentence cover setting it to `true` or `false`, inheriting it, or pinning it.
   - `docs/runners.md` ~2890 (### Slice releases): replace "cannot be turned on yet … refused" with: the gate is off by default and is turned on per workstream with `release.slice_gate` (see configuration.md). Keep "This section describes what the gate records once it is on", or an equivalent.
   - `SPEC.md:321`: drop "(not yet settable)"; say it is opt-in and off by default.
   - `docs/operations.md:174-177`: "once any instance sets that setting to `false`" → "sets that setting". This is the only other spot found; it is not a can't-set claim but becomes incomplete.
   - Re-grep docs for any other can't-set claim.
5. Tests (each new or inverted assertion run FAILING FIRST against unchanged production code, with the exact failure message captured):
   - T1 flow: in `TestReleaseSliceGateSetting`, `SetReleaseSettings{SliceGate: true}` succeeds. It emits exactly one `workstream_release_set`, whose `settings.slice_gate == true` and whose own list includes `release.slice_gate`, and `ReleaseSettings().SliceGate` is true. Setting true again records nothing (count unchanged). Set false → `slice_gate` is omitted from the settings JSON again.
   - T2 cli: in `TestWorkstreamSetReleaseSliceGate`, `workstream set default --release-slice-gate true` exits 0 and posts exactly once `{"slice_gate":true}` to `/v1/workstreams/default/release`.
   - T3 inherit: a flow test whose harness config has `WorkstreamDefaults.Release.SliceGate = true` (via `newHarness(t, func(c *flow.Config){...})`). The engine starts (today the refusal at settings.go:50 makes it fail). `InheritWorkstreamSettings(..., []string{"release.slice_gate"})` after a workstream-level `false` makes the effective gate true with source not workstream, recorded once. Add a CLI `--inherit release.slice_gate` check if a CLI env can carry the defaults.
   - T4 instance file: `TestReleaseSliceGateConfigRefusesTrue` → accepts `{"slice_gate":true}` under both `workstream_defaults.release` and `workstreams[].release`: no `Check` issues, `ParseWith` succeeds, and the parsed value is true.
   - T5 api: `TestReleaseSettingsRoutePartial` posts `{"slice_gate":true}`, succeeds, and the view shows `SliceGate: true`.
   - T6 end-to-end flow test (new, in internal/flow/slice_release_gate_test.go), with the gate turned on ONLY through `SetReleaseSettings{SliceGate: true}` and NOT through `enableSliceGate`:
     - `gateChain(true, false)`; merge I1.1; `wantWaits("I1.2","I1.1")`; claiming I1.2 conflicts;
     - `claimSliceRelease` takes I1.1; a `released` report clears I1.2's wait and I1.2 becomes claimable;
     - then a second item (or a fresh harness) where a `failed` report raises an `AskDecide` flag on subject slice I1.1 with the run-again/release-done/drop choices;
     - `identicalReplay` holds.
   - T7 cli text (new `TestReleaseTextNoDependents` in internal/cli/slice_release_gate_test.go): `mergedMarkedSliceEnv(t, 0, flow.SliceSpec{Title: "Publish A", Repo: "acme/app", Release: true}, flow.SliceSpec{Title: "Publish B", Repo: "acme/app", Release: true})`, with no `After`. I1.1 is merged, release pending and non-final, and has no dependents. Then `e.ok("deploy", "next", "--stage", "release", "--runner", "deploy")`: the text contains `claimed slice I1.1 of item I1 for release` and `dependents waiting on this release: none`, and does not contain `dependents waiting on this release: \n`. If that fixture yields no slice release claim, the builder may use any fixture whose claimed slice has empty `Dependents`, and reports it.
   - T9 flow (new `TestSliceGateTurnedOnAfterApproval`): turn the gate on through the setter AFTER I1.1 (marked) is approved; a human `PRMerged` records I1.1 release pending, I1.2 waits on it, the item holds a slot, and a `released` report clears the wait.
   - T10 flow (new `TestSliceGateTurnedOffWhilePending`): turn the gate on, merge I1.1, turn the gate off; I1.1 stays release pending and I1.2 still waits; the slice release can still be claimed, and `released` clears the wait and frees the slot (release usage 0).
   - T8 gate off: all existing tests pass unchanged. `git diff origin/main -- internal/flow/testdata` is empty. `go test ./internal/flow -run TestRenameTypeInventory` passes.

### Files touched
`internal/flow/release.go`, `internal/cli/release.go`, `internal/cli/cli.go` (help line only), `docs/configuration.md`, `docs/runners.md`, `SPEC.md`, `docs/operations.md`, `internal/flow/slice_release_gate_test.go`, `internal/cli/slice_release_gate_test.go`, `internal/api/slice_release_gate_test.go`, `internal/instance/config_test.go`.

### Depends on
Nothing; there is a single repository.

## Order
Single repository; no ordering.

## Requirements
- R1 (playlist-tech/metronome) `release.slice_gate: true` is accepted through `workstream set` (CLI/API), through `--inherit` of instance defaults and through the instance file (defaults and per-workstream). The refusal in `PartialReleaseSettings.Check` is removed. Every refusal site found is reported.
- R2 (playlist-tech/metronome) Setting true records exactly one `workstream_release_set`. Recording stays forward-only as today. `false`/unset is still omitted from the settings JSON and from recorded policy, serialising byte-identically to today.
- R3 (playlist-tech/metronome) With the gate turned on through the setter, the full slice release flow composes end to end: dependents wait, the release run is claimed, `released` frees the dependents, and `failed` raises the existing decide ask.
- R4 (playlist-tech/metronome) The CLI release text prints `dependents waiting on this release: none` instead of an empty dependents line.
- R5 (playlist-tech/metronome) The docs (configuration.md, runners.md, SPEC.md, operations.md) and the CLI help describe the gate as settable and opt-in, default `false`, with no history narrative. No remaining text claims it cannot be set.
- R6 (playlist-tech/metronome) With the gate false/unset, behaviour and replay are unchanged: the goldens under internal/flow/testdata are byte-identical and TestRenameTypeInventory passes.
- R8 (playlist-tech/metronome) Switching the gate on after a marked slice is approved, or off while a slice release is pending, strands nothing: the pending release drains and dependents are freed (pinned by T9, T10, with no production change). The auto-merge readiness edge in AS7 is reported in the PR's Open questions, not fixed.
- R7 (playlist-tech/metronome) Delivery:
  - one DRAFT PR off main 659fb46, left as a draft;
  - the body follows `.github/PULL_REQUEST_TEMPLATE.md`, contains `AB#1604044`, says this part makes the gate settable, that it stays OFF by default and that turning it on is the workstream owner's config change;
  - the heading is exactly `## Security Impact` with the ticked option explained beneath it;
  - no Slack links anywhere;
  - at most 300 non-generated lines against main, measured before the first push; going over is allowed only when the overage is entirely `_test.go` lines and is reported per file with the reason (AS0, quoting the ask's SIZE rule);
  - `internal/github/merge_pr.go`, `internal/flow/merge.go`, `internal/github/human_review.go` and `internal/flow/review.go` (review settings) are byte-identical to main by blob SHA.

## Acceptance checks
Test names `TestReleaseSliceGateInherit`, `TestSliceReleaseGateOnThroughSetter` and `TestReleaseTextNoDependents` and `TestSliceGateTurnedOnAfterApproval`, `TestSliceGateTurnedOffWhilePending` are CREATED by this change (builder may choose equivalent names and must report them). All other names exist at main 659fb46.

- A1 (R1, metronome, level 1) `go test ./internal/flow -run 'TestReleaseSliceGateSetting|TestReleaseSliceGateInherit' -count=1` (T1, T3) → PASS. Against unchanged release.go → FAIL, with the "not yet implemented" error captured.
- A2 (R1, metronome, level 1) `go test ./internal/cli -run TestWorkstreamSetReleaseSliceGate -count=1` (T2) → PASS; failed first.
- A3 (R1, metronome, level 1) `go test ./internal/instance -run TestReleaseSliceGateConfig -count=1` (T4) → PASS; failed first.
- A4 (R1, metronome, level 1) `go test ./internal/api -run TestReleaseSettingsRoutePartial -count=1` (T5) → PASS; failed first.
- A5 (R1, R5, metronome, level 1) `grep -rn -i "not yet implemented\|refused for now\|is refused\|cannot be turned on\|not yet settable\|reserved for the slice release gate\|reserved for a per-slice\|setter refuses true\|later change enables" --include=*.go --include=*.md .` → no hits that concern slice_gate.
- A6 (R2, metronome, level 1) T1 asserts exactly one `workstream_release_set` for true, none for a repeated true, and `slice_gate` absent from the JSON when false. `go test ./internal/flow -run TestReleaseSliceGateSetting` → PASS.
- A7 (R3, metronome, level 1) `go test ./internal/flow -run TestSliceReleaseGateOnThroughSetter -count=1` (T6) → PASS; failed first with the setter refusal.
- A8 (R4, metronome, level 1) `go test ./internal/cli -run TestReleaseTextNoDependents -count=1` (T7) → PASS; failed first with the empty dependents line shown.
- A9 (R5, metronome, level 1) Reading the diff of docs/configuration.md, docs/runners.md, SPEC.md, docs/operations.md and internal/cli/cli.go:119 shows each stating that the gate is opt-in, default false and settable. A5's grep is clean.
- A10 (R6, metronome, level 1) `git diff origin/main -- internal/flow/testdata` → empty. `go test ./internal/flow -run TestRenameTypeInventory -count=1` → PASS.
- A11 (R6, metronome, level 2, CI mirror) `test -z "$(gofmt -l .)" && go vet ./... && go test -race ./...` → all pass. GitHub Actions `ci` is green on the PR.
- A13 (R8, metronome, level 1) `go test ./internal/flow -run 'TestSliceGateTurnedOnAfterApproval|TestSliceGateTurnedOffWhilePending' -count=1` → PASS. These pin current behaviour, so they fail first only on the setter refusal, and that refusal message is captured.
- A12 (R7, metronome, level 2) The PR is open as a draft against main. The body contains `AB#1604044` and `## Security Impact` on its own line, and no `slack.com`. Before the first push, `git diff --numstat origin/main -- . ':(exclude)internal/api/board/**' ':(exclude).code-generator/**'` sums to ≤ 300. If it sums to more, the non-test (`*_test.go` excluded) subtotal is still ≤ 300, and per-file counts with the reason appear in the result and in the PR's Decisions section (AS0). Otherwise the builder does not push and returns spec-issue. `git rev-parse origin/main:<path>` equals `git rev-parse HEAD:<path>` for internal/github/merge_pr.go, internal/flow/merge.go, internal/github/human_review.go and internal/flow/review.go, and none of them is in `git diff --name-only origin/main`.

## Out of scope
- Part C (`land_before_dependents` working with Release).
- Any behaviour change to what A, B1, B2a, B2b or B2c landed beyond the items above. If a builder finds that one is needed, it STOPS and returns `spec-issue`.
- `internal/github/merge_pr.go`, `internal/flow/merge.go` (merge settings), `internal/github/human_review.go` and `internal/flow/review.go` (review settings).
- Changing in-flight handling when the gate is switched (AS7), including the auto-merge readiness edge.
- Rewriting the existing log-rewrite test helpers (`enableSliceGate`, `sliceGateStore`) beyond their stale comments.
- Marking the PR ready for review.
