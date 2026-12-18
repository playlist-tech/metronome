# Refining an item

A refine run decides whether a Backlog item should be done and in what shape, before it is planned. This page is
the rubric a refine runner applies. The run's contract, its brief and how a decision is accepted, is in
[runners.md](runners.md#refine). The stage itself is described in [stages-design.md](stages-design.md#refine).

A refine run produces a decision, not a plan. It writes one of three outcomes:

- **`go`**: the item should be done. It needs testable acceptance criteria, an owner and a tier (0 to 3).
- **`no_go`**: the item should not be done. It needs a reason. The item is dropped with that reason.
- **`not_yet`**: the item may be done later. It needs a reason. The item returns to Backlog with the reason in its
  `refinement`.

Any outcome can carry up to 20 HTTP(S) `evidence` links. Ask the item's owner a question through your run with a
flag, not as a separate item ask; the answer comes back in the next claim's `history`.

## 1. Does it fit?

Read [ARCHITECTURE.md](../ARCHITECTURE.md) and answer its "Does it fit?" questions for the item.

- If the item works against a principle, a pillar or an invariant, the outcome is `no_go`, and the reason names
  which one.
- If it fits only with an exception, or the answer depends on something ARCHITECTURE.md leaves to the maintainer,
  the outcome is `not_yet`, with a question for the maintainer.
- If the item would grow a major component inside Metronome instead of a hook Metronome calls, the outcome is
  `not_yet`, and the reason suggests the hook and the separate service or command behind it.
- If it fits, say in the reason how it serves the workstream's ranking goal, or the organisation's default goal
  when the workstream has none.
- If it fits, say in the reason how it shortens cycle time, or that it keeps cycle time where it is. An item that
  would lengthen cycle time needs a reason a person agrees with, so report a tier above `refine_confirm_above`.

## 2. Is it a duplicate, or already done?

Search before deciding:

- open issues in the workstream's repositories, and the workstream's open items;
- recently merged PRs and the current default branch, for the behaviour the item asks for;
- SPEC.md and the docs, for a decision that already covers it.

A duplicate is `no_go` with "duplicate of" and the other issue or item. Behaviour that already exists is `no_go`
with "already does this" and where. Link what you found as `evidence`.

## 3. Are the acceptance criteria testable?

A `go` sets the item's acceptance criteria, which the planner, the builders and Review check the work against.

- Each criterion states one observable result that a test, a check or a reviewer can confirm.
- Keep the item's own criteria where they are good, and sharpen the vague ones rather than replacing them.
- When the item changes how Metronome behaves, include a criterion that SPEC.md and the docs describing that
  behaviour are updated in the same PR.

## 4. Does it touch anything Open or Unverified?

If the item depends on a question SPEC.md marks Open or Unverified
([SPEC.md section 12](../SPEC.md#12-status-of-defaults-and-open-items) lists them), do not guess. The outcome is
`not_yet`, and the reason is the question for the maintainer.

If the item needs a decision that a team outside the workstream owns, say which team and what the decision is in
the reason, and return `not_yet`. Do not decide for that team.

## 5. Does it change the board experience?

[board-stages.md](board-stages.md) is the contract for the board's look and behaviour, and a change to it is a
question for the maintainer. When an item changes the board's layout, wording or interactions, report a tier above
the workstream's `refine_confirm_above`, so the decision waits for a person to agree instead of being accepted
automatically. Say in the reason which part of the contract changes.

## 6. What must happen first, and what does it overlap?

- If the item needs other work to finish first, name that issue in the reason. If the item cannot start until
  then, the outcome is `not_yet` with the blocking issue. Dependencies are recorded on the issue as standalone
  `After: #N` lines ([CONTRIBUTING.md](../CONTRIBUTING.md#1-file-an-issue)); ask the owner to add one.
- If an open PR or a running item changes the same area, name it in the reason, so the planner can sequence the
  slices and avoid a conflict.

## 7. How big is it, and what tier?

Refine records scope at a high level: size, the services touched, dependencies, and whether a design or a human
decision is needed. The planner slices the work from that shape.

- Say whether the item fits one slice or needs several. As a guide, SPEC.md's review-cost budget, a Default not yet
  built, is 400 changed lines per slice ([SPEC.md section 2.2](../SPEC.md#22-plan-and-refine)).
- Choose the tier from [SPEC.md section 6](../SPEC.md#6-risk-tiers-and-approvals). A decision is gated on the
  higher of the item's stored tier and the tier you report. Reporting a tier below the item's stored or defaulted
  tier raises a verify ask, so give a reason when you lower it.
- Say whether the change ships behind a feature flag only as the workstream's skill directs. Metronome has no rule
  for it; when the skill asks for one, record it as a criterion the planner can act on, such as
  `Ships behind the feature flag new-checkout`. See
  [choosing when an item needs a flag](configuration.md#choosing-when-an-item-needs-a-flag).

## 8. Is it generic?

This repository is public ([AGENTS.md](../AGENTS.md)). Criteria and reasons never name a user's or employer's
company or team, a private repository, or an internal host, service or tool. Describe an integration by its role.
If the item only makes sense for one organisation, the outcome is `no_go`, with a note that it belongs in a private
adapter.

## Decision examples

The decision file holds one JSON object, in the format given in [runners.md](runners.md#refine).

A `go` with criteria, an owner, a tier, a reason and evidence:

```json
{"outcome":"go","criteria":["Exports CSV"],"owner":"ada","tier":1,"reason":"small and clear","evidence":["https://example.com/acme/app/issues/12"]}
```

A `no_go` for a duplicate:

```json
{"outcome":"no_go","reason":"duplicate of ACME-7"}
```

A `not_yet` that waits on other work:

```json
{"outcome":"not_yet","reason":"blocked on the billing API","tier":2}
```
