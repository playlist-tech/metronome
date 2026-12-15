# cg-2a730cd8 — stopped at ask step 1

## Ask
Follow-up on draft PR playlist-tech/metronome#657 (AB#1605287). Step 1: update the stale
`.code-generator/spec.md` on branch `code-generator/cg-677cbc6d-metronome`. Step 2: latest run wins per
GitHub App slug and check name for `review.ai_reviewer_check_runs`, with a test that fails before the fix.
Answers: none.

## Where step 1 failed
- `code-generator/cg-677cbc6d-metronome` (head d97184bf63d00ccfa08b3a802f797444ed584301) has no
  `.code-generator/` directory. The stale spec is on `code-generator/cg-677cbc6d` (commit 998c5ce, "spec round 1").
- This request may only write to `code-generator/cg-2a730cd8`. Writing to either of the earlier request's branches
  is outside that scope, so the update was not attempted. Nothing was retried.

## Not started
Step 2 (latest-run-wins fix and its test). No builder was started, PR #657 was not touched.

## Notes for a follow-up
- The fix belongs in `internal/github/human_review.go` (`aiReviewerCheckRun` :155, `requiredAIReviewed` :162,
  reach loop :191), with evidence built in `internal/github/required_checks.go:174-178`.
- `CheckRunEvidence` (`internal/github/snapshot.go:54`) holds only Commit, AppSlug, Status, Conclusion, so the
  check name and an ordering field (e.g. start time) must be added to choose the newest run per (slug, name).
- The standard builder opens `code-generator/cg-2a730cd8-metronome` from `main` as a new PR. Landing the fix on
  PR #657 needs a request that is allowed to write `code-generator/cg-677cbc6d-metronome`.

## Out of scope
Everything else; PR #657 draft state, body, title, labels and reviewers were left as they were.
