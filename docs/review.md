# Review

Review behaviour is described in [runners.md](runners.md#review-comments), and every `review` setting is listed
in [configuration.md](configuration.md#file-contract). This page covers checks that gate a PR on a person's
approval.

## Review comments while checks fail

A rework queued because checks failed (`checks_failed`, or `checks_failed_after_approval`) also carries the PR's open
trusted feedback: unresolved trusted threads, conversation comments and review bodies that have passed the quiet period
before the rework is claimed, chosen by the same rules as a `review_comments` rework. The reason stays the failed
checks, and comments the run answers do not start a second rework once checks are green. Comments alone still never
start a rework while checks are red, pending or not recorded. See
[feedback in a failed-checks rework](runners.md#what-counts-as-trusted-feedback-and-when-it-is-picked-up).

## Evidence for each acceptance criterion

Review needs evidence for every acceptance criterion of the item before any of the item's slices can be
approved. This holds whether or not the workstream uses Test, and whether or not the item skipped Test by
rule: the check reads only the item's criteria and the evidence recorded for them, never the stage list.

Record evidence for one criterion at a time:

```sh
metronome criteria evidence I1 --number 1 --evidence https://ci.example.com/run/42 --source ci
metronome criteria evidence I1 --criterion "Works offline" --evidence "docs/offline.md" --source builder
```

or `POST /v1/criteria/evidence`:

```json
{"item_id":"I1","criterion":"Works offline","evidence":"https://ci.example.com/run/42","source":"ci"}
```

- `criterion` must be exactly one of the item's current criteria; `--number N` picks the Nth one.
- `evidence` is a link or short note: nonblank UTF-8, at most 2,000 characters, no control characters or
  run credentials.
- `source` is where the evidence came from: `test`, `ci`, `builder` or `reviewer`.
- With sign-in on, the item owner, the item's recorded distinct approver or an operator may record evidence.
  Run tokens are refused.
- Each record writes a `criterion_evidence_recorded` event and replaces any earlier evidence for that
  criterion. Recording the same evidence and source again writes nothing. Items that are done or dropped refuse.

The item keeps `criteria_evidence` (criterion, evidence, source, who and when), returned on `/v1/board`.
`metronome status ITEM` prints the evidence, or `evidence: missing`, under each criterion, and the board's
item history shows each record.

While a criterion has no evidence, a GitHub approval of any slice of the item is refused with a 409 whose
message starts `review needs evidence for each acceptance criterion` and lists the missing criteria. The
slice stays in review. The poller reports this as a note, not an error, carries on with the rest of the
round, and records the approval on a later poll once the evidence is in. A kept or standing approval is
not restored while evidence is missing. Evidence is matched by criterion text, so a criterion added or
reworded by a revision needs its own evidence; an approved slice whose item gains such a criterion is not
ready to merge until it has some.

An item with no acceptance criteria needs no evidence, and its Review is unchanged.

### Criteria that reference another item

An item criterion whose whole text is `item: <id>` references another item in the same workstream. The
`<id>` is a source ref (`ACME-2`, `acme/app#12`) or a Metronome item ID (`I2`) and must hold a digit; any
other text, such as `item: works offline` or `Blocked on item: ACME-2`, is a free-text criterion.

```sh
metronome criteria revise I1 --revision 0 --reason "needs the schema first" \
  --criterion "item: ACME-2" --criterion "Exports a CSV"
```

The revision is refused with `invalid` when `ACME-2` is not in Metronome, when it is in another workstream,
or when the criteria belong to a slice. A criterion may not reference its own item: `item: ACME-1` on I1
is refused as `invalid`. Criteria that come from the source are not checked when they sync and resolve when
they are read. `metronome status I1` shows the reference under the criterion:

```text
  - item: ACME-2
    reference: waiting for ACME-2 (I2 executing)
    evidence: missing
  - Exports a CSV
    evidence: missing
```

Once I2 is done the line reads `reference: satisfied (I2 done)`. A reference that resolves to nothing reads
`reference: waiting for ACME-9, unknown (not in Metronome)`, and one that resolves to another workstream
reads `reference: waiting for ACME-8, unknown (in workstream example)`. A dropped target reads
`reference: waiting for ACME-2 (I2 dropped)` and never becomes satisfied; the owner revises the criterion
while the item is executing. `metronome status I1 --json` and `/v1/board` carry the same state in the item's
`criteria_refs`:

```json
{"criterion":"item: ACME-2","kind":"item","ref":"ACME-2","item_id":"I2","status":"waiting","reason":"executing"}
```

When the target is done and in the same workstream, Metronome records the evidence itself as `metronome`
with source `builder`, naming the target and its done event, and `metronome status I1` shows both lines:

```text
  - item: ACME-2
    reference: satisfied (I2 done)
    evidence (builder, metronome): item I2 is done (event 5d1c2a8e0f3b4a6c9e7d1f20/0)
```

This happens after the command that finishes the target, or on the next tick, and before any
`release_evidence` ask is reconciled, so an ask whose last missing criterion was the reference closes in the
same cycle. Evidence already recorded for the criterion, by a person or earlier by Metronome, is never
replaced. A reference to an unknown item, to its own item, to another workstream, or to a dropped or unfinished
item is never satisfied automatically, whichever way the criterion was set; it needs evidence recorded with
`metronome criteria evidence` like any other criterion, and Review refuses approval until it has some.

A releasing item can be left holding its Release slot with an approved slice that cannot merge, because a
criterion added while Executing has no evidence and the last other slice was dropped or merged outside
Metronome. While the item is `releasing`, holds its slot, has a slice that has neither merged nor been dropped and
lacks evidence for any criterion, Metronome keeps one `release_evidence` ask open on the item. It goes to the item
owner (else its approver, else the first workstream owner) and lists each missing criterion with the command that
records it, numbered by the criterion's place in the item's full list:

```text
Release of I1 is stalled: I1.1 cannot merge until 2 of 3 acceptance criteria have evidence.
- metronome criteria evidence I1 --number 2 --evidence LINK --source test|ci|builder|reviewer ("Documented")
- metronome criteria evidence I1 --number 3 --evidence LINK --source test|ci|builder|reviewer ("Rolled out")
This ask closes by itself once every criterion has evidence.
```

The ask has no timeout and cannot be answered; it is posted to Slack with the hint "Record evidence with
`metronome criteria evidence`; this ask closes by itself." Recording one of the criteria replaces it with an ask
listing the rest; recording the last closes it with `evidence recorded`. It also closes when every slice has
merged or been dropped or the item leaves `releasing`. The ask gates nothing: release claims and fix-forward go
on while it is open. `metronome workstream ready` reports the same state as `release_evidence_missing`.

## Approval-gate checks

A slice moves from `pr_open` into review only when the checks on its PR head are green. Metronome reads
GitHub's required-check flags for the head. When at least one check is required, only required checks decide
whether the head is green.

Some repositories also make human-approval gates required status checks. For example, a repository's ruleset
might require two commit statuses, `Approval count` and `Required review`, that stay pending until a person
approves the PR. GitHub correctly reports both as required, so the head never turns green before approval, even
when every CI check has passed. The slice stays `pr_open` and never reaches review, and so never reaches the
person whose approval would turn those statuses green.

To fix this, list the gates in the workstream's `review.approval_checks`:

```json
{"name": "example", "review": {"approval_checks": ["Approval count", "Required review"]}}
```

or at runtime:

```sh
metronome workstream set example --approval-checks "Approval count,Required review"
```

Names match a status context or check-run name exactly, including case.

### When the head is green

When the poller decides whether the head is green, it leaves listed checks out:

- If the other required checks are green and the listed checks are pending, the head is green.
  Metronome records `checks_completed` as a success and the slice moves to review, just as it would on a
  repository without approval statuses.
- A failing check that is not listed still makes the head red, with the usual rerun and rework handling.
  A failing listed check does not make the head red and does not start rework.
- If the only required checks are listed ones, the poller counts the remaining checks as it would on a
  repository with no required checks. If the head reports no checks other than listed ones, the head is
  green: Metronome records `checks_completed` as a success and the slice moves to review, rather than waiting
  with "no checks reported". A head that reports no checks at all still waits as before.
- If the required-check read is unavailable, the poller falls back to the full rollup for that round, as it
  always does. Listed checks then count, and a pending gate keeps the head pending until a later round reads
  the required checks.
- Team notices read the head's checks the same way. A team's `in_review` and `review_ready` notices go out
  while listed checks are pending, so they reach the person whose approval clears the gates. `checks_green`
  and `merge_ready` still wait for the full rollup.

### When a merge waits

Merge decisions still count the listed checks, so merging respects the repository's rules:

- **Merge ask and merge readiness:** while a listed check that GitHub requires is not green, the slice is not
  ready to merge. When no check is required, any listed check that is not green counts. The reason names the
  gates, for example `no longer ready: waiting on approval checks: Approval count, Required review`.
- **Auto-merge:** the live checks read just before a merge never leaves listed checks out, so a pending gate
  keeps the merge waiting.
- **`merge_pr`:** the manual merge reads the head's required checks without the setting, so a pending gate
  refuses the merge with `required checks are not green`.

On the human-review path, GitHub reports a PR with pending required statuses as `BLOCKED`. When the poller has
recorded pending approval gates, it treats that block as explained by the gates rather than refusing the review ask.
An unresolved thread from a required AI reviewer still refuses the ask. The PR reaches `review_ready`
for team notices when its other checks turned green, read from the required-check data with the gates left out.

### Validation and display

Each name must be non-empty, at most 255 bytes, without surrounding whitespace or control characters, and listed
once, with at most 20 names. The CLI flag splits on commas, so it cannot set a name that contains a comma; use the
instance file for that. `--approval-checks ""` clears the list and `--inherit review.approval_checks` restores the
inherited value. With no `approval_checks`, every required check counts exactly as before.

`metronome workstream list` shows the setting in the review column as
`approval-checks:Approval count/Required review`. The web board shows it on the workstream's overview card and in
the workstream header, and `/v1/board` and `/v1/workstreams` return it as `review.approval_checks`.

## AI reviewer check runs

Some AI reviewers finish a pass by completing a check run on the head commit rather than submitting a GitHub
review. With `review.ai_reviewer_check_runs` (`ai_reviewer_check_runs`, off by default) set, a check run counts as
a required AI reviewer's review of the current head when all of these hold:

- its status is `COMPLETED` and its conclusion is `SUCCESS` or `NEUTRAL`;
- it is on the snapshot head commit;
- the slug of the GitHub App that posted it, normalised like logins, equals the reviewer's
  `required_ai_reviewers` login or one of its `ai_reviewer_aliases`, and is not `github-actions`.

The check name is never matched. The poller reads the app slug through the existing required-checks query only
while the setting is on. A counted check run's completion time joins the review reach time like a review's
submission time.

A check run only satisfies the "waiting for REVIEWER to review the current head" readiness step, including the
delegate-approval gate and the `merge_pr` required-reviewer check. It is never an approval: a person or a
`merge.approvers` delegate still has to approve, and threads opened by the reviewer, verdict blockers and approval
cover behave as before. A workstream owner or instance operator turns it on with
`workstream set NAME --ai-reviewer-check-runs on`, and off with `--ai-reviewer-check-runs off` or
`--inherit review.ai_reviewer_check_runs`. Run tokens cannot change it.
