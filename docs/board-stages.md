# Full-stage board

Status: the board for every workstream. A workstream that lists its own `stages` (see
[configuration](configuration.md)) shows Backlog, those stages and Done. A workstream still on the built-in list
shows the full line of stages. The stage model
this board shows is proposed in [stages-design.md](stages-design.md).

This page is the contract for the board's look and behaviour. Work that makes the preview real replaces
synthetic data with real reads. It does not change the layout, wording or interactions described here. The
browser tests in `internal/api/board_stages_browser_test.go` pin this behaviour and must pass unchanged. A
change to the experience is a question for the maintainer, raised as an ask, not part of a slice.

## Opening it

| URL | Shows |
|---|---|
| `/?workstream=NAME` | The full-stage board from the workstream's real data |
| `/?workstream=NAME&fill=1` | The same board filled with synthetic cards, generated in the browser, for reviewing layout. Synthetic cards appear only with `fill=1` |
| `/?workstream=NAME&view=done` | The Done page |
| `/?workstream=NAME&off=refine,test` | The board with those stages turned off, for a workstream that has not chosen a stage list. Once it chooses one, the list decides and `off=` is ignored |

With `fill=1`, synthetic slices in Execute and Test hold both an Execute slot and a Review reservation, as real claims
do, and the Execute and Review chips are counted from the synthetic slot holders rather than from the workstream's
real usage, so they match the synthetic cards and can read over their limits.

Synthetic cards carry a "Synthetic data" chip, use `acme/*` repositories and link to `runner.example`. Nothing
on a synthetic board writes: every action ends in a "Prototype: … Nothing changed." notice. Synthetic monitors,
like real ones, add their findings to Backlog.

## Layout

- Columns in order: Backlog, Refine, Plan, Execute, Test, Review, Deploy, Release, Done.
- Columns are grouped under phase labels: Prepare (Backlog, Refine, Plan), Build (Execute, Test, Review), Ship
  (Deploy, Release) and Finished (Done).
- A stage the workstream turns off is left out, and a line under the toolbar names the stages turned off.
  Backlog and Done cannot be turned off. A workstream's stages are the ones it lists with `stages` (see
  [configuration](configuration.md)). A workstream still on the built-in list shows the full line, with
  `off=` turning stages off.
- Backlog shows its first 20 items, then an "N more in Backlog" disclosure with the rest. It ends with an "N
  shelved" disclosure that lists shelved items, when there are any; shelved items do not count toward Backlog.
- The toolbar holds the synthetic-data chip, the Monitors button, a chip for each monitor's name, the Columns
  menu and the density toggle (Compact or Comfortable).
- A monitor is one of the workstream's own watcher sources, which add findings to Backlog, or the workstream's
  built-in [flow-health loop](configuration.md#flow-health), listed after the watchers as "Flow health". A plain
  intake source, which fills Backlog from a tracker, is not a monitor, and neither is a dispatcher, a publisher
  or an instance-wide loop; they show in loop health.
- With no monitors, the Monitors button reads "Monitors" in a muted, dashed style. With monitors, it reads
  "Monitors N", plus " · K need attention" when any are alerting or failing.
- The Monitors button opens the Monitors dialog. It opens with one line: "A monitor keeps watching one part of
  your system and adds what it finds to Backlog, so problems are ranked alongside planned work."
  - With monitors, the dialog lists each one with its name, state (healthy, alerting or failing), what it
    watches, its cadence, its last run, its findings and its notification targets (each notifier, destination
    that passes the [credential check](intake.md#watcher-notifications)
    and whether it fires on a new cluster, a tier escalation or both, or "Notifies: nobody"), with the last
    notifier failure when one failed, followed by Add a monitor. See
    [watcher notifications](intake.md#watcher-notifications).
  - Flow health shows the same fields, with its findings as "N findings now" rather than in Backlog, and one line
    per check: `CHECK: off`, or `CHECK: notifies only` or `CHECK: opens Backlog items` followed by its count of
    current findings and each finding's summary and tier. It is alerting while any check holds a finding, and
    has no column badge. A `stopped_loops` finding names the stopped or failing loop and why, for example
    `stopped_loops: notifies only, 1 finding: stopped after 3 failures: LAST ERROR (tier 2)`, and disappears once
    that loop runs again. A [stage-age](configuration.md#stage-age) finding names the item or slice, its stage, how long it
    has been there and the stage's threshold, for example `stage_age: notifies only, 1 finding: acme/app#7 slice
    2 in Review for 9h, threshold 4h, no open ask (tier 1)`. The stage is the column the card is in, Up next
    excepted, and its threshold is set per stage, apart from the stall timeout. The finding stays listed while
    the card stays in that column past the threshold with no open ask, and is gone after the first round once
    it moves, unless it has already outstayed its new column by then, when that round lists it for the new column
    and notifies again. While every notifier fails for a stage-age finding, the loop retries it with a growing back-off
    and the loop's health lists it as a `flow_health_notice` gap until a notifier delivers it, or a retry sends
    nothing because the targets were removed or the item was muted. With `open_item` on, a full Ready delays
    only its Backlog item, which opens once Ready has room.
    A `drop_streak` finding's summary names the slice or item and why it fired, for example
    `slice I1.2: runs dropped 3 times in a row, no report since 2026-12-16T09:00:00Z (tier 2)`, and it clears
    once a run of that slice or item reports or is superseded.
    A [`no_runner`](configuration.md#no-runner) line reads `no_runner: off`, `no_runner: notifies only` or
    `no_runner: opens Backlog items`, and each finding names a queued or parked slice that nothing holds and no
    runner can claim, and why, for example `no_runner: notifies only, 1 finding: acme/app#7 slice 1 parked and
    unassigned, and every Execute dispatcher takes assigned work only; 3 waiting behind it (tier 1)`; the other
    reasons are `unassigned, and the workstream has no Execute dispatcher` and `assigned to runner R, and no
    Execute dispatcher or checked-in runner is R`. One blocking slice is one finding, however many slices wait
    behind it. A full Execute or Review column, a paused dispatcher and the workstream's own limits are never
    listed there, and parked is read from the slice's status, not from the stall timeout. The finding is gone
    after the first round once the slice is claimed, held, or something that could claim it is set up or
    checks in.
    A [`submitted_no_pr`](configuration.md#submitted-with-no-pr) line reads `submitted_no_pr: off`,
    `submitted_no_pr: notifies only` or `submitted_no_pr: opens Backlog items`, and each finding names a slice in
    the Test column (or Review with Test off) that has been submitted longer than the check's threshold with no PR
    recorded, for example `submitted_no_pr: notifies only, 1 finding: acme/app#7 slice 1 submitted 6h ago with no
    PR, threshold 4h (tier 1)`. The same card can also be listed under `stage_age`; the two are separate findings.
    The finding is gone after the first round once the slice's PR is recorded or it leaves submitted.
    A slice or item carrying an [intentional wait](configuration.md#intentional-waits) is not listed under
    `no_runner` or `submitted_no_pr` until its revisit date, and a finding already listed for it is gone after the
    next round; from the revisit date it is listed again. The card itself does not change: the annotation is on
    the slice or item as `intentional_wait` (`by`, `reason`, `at`, `revisit_at`) in `/v1/board`, and
    `metronome board` prints it under the slice table, for example
    `I3.1: waiting intentionally until 2026-12-24T00:00:00Z (set by pat): Opens its PR after the API review`.
  - With none, it shows three sections: Ideas (error budget, dependency drift, flaky tests, support inbox and
    release hypotheses, each with one line), What a monitor is not (not a replacement for your observability, though
    it can notify through a notifier your team registers; not your tracker sync, not a runner, and never past
    your limits), and Add a monitor.
  - Add a monitor says that an operator registers the check as a command that prints `{"findings":[…]}`, and a
    workstream owner adds it with `metronome source add WORKSTREAM NAME --command REGISTRY_NAME --every 15m
    --watch-component COMPONENT --watch-dedupe-key KEY --watch-owner OWNER`. It ends with how findings cluster
    within the watch window and a link to [watcher sources](intake.md#watcher-sources).
  - The dialog closes with its Close button, Escape or a click outside it, and returns focus to the Monitors
    button. Whether it is open is not saved and is not part of the URL.
- Below 768 pixels wide, each column takes 84% of the viewport, columns snap while scrolling, a row of stage
  chips jumps between them, columns cannot collapse, and cards always use the comfortable density.
- A card in a planned release carries a "Release · NAME" tag; when a plan tags only some slices, only those
  slices' cards carry it. Clicking it opens the Release column if it is collapsed and scrolls to the release.
  While the Release stage is turned off, the tag is not a link.

## Journey tab

The item dialog's Journey tab follows the board's stages for the item's workstream: Backlog, the stages the workstream
uses, then Done, in the board's order and with its names. A stage the workstream turns off, by its `stages` list or by
`off=` on a workstream still on the built-in list, is left out. Each stage is placed from its own events:

| Stage | Placed from |
|---|---|
| Backlog | `item_added` |
| Refine | `refine_started`, `refine_claimed`; the refine decision (`go`, `no_go` or `not_yet`) is shown in its detail |
| Plan | `plan_started`, `plan_claimed` |
| Execute | `plan_approved`, `plan_auto_approved`, `slice_claimed` |
| Test | `pr_opened`, while Test is on |
| Review | `pr_ready_for_review`, `pr_approved`, and `pr_opened` while Test is off |
| Deploy | `pr_merged` and the `deploy_*` events |
| Release | `release_slot_taken`, `release_claimed`, and `item_awaits_release` while Deploy is off |
| Done | `item_done`, `release_done` |

The stage the item is in follows its status and, for Test and Review, the same slice states as the board's columns.
A stage after it is "not yet", even if it has earlier events, so an item sent back or moved back a stage never shows a
later stage as done. A stage with no events before the item's stage is "skipped", with the workstream rule named when
the item's `skipped_stages` records one. Each stage's one-line description uses the board's column wording.

Plan lists the item's plan approvals, amend approvals and plan answer changes, and Release lists its release sign-off,
each with its outcome as described in [Decision outcomes](#decision-outcomes), whatever the stage's state. A workstream
that turns Release off lists a release sign-off under its last stage, Done.

## Decision outcomes

Every decision the host recorded for the item, from `decision_outcomes` on the item in `/v1/board`, is listed in
the order it was recorded, under a **Decision outcomes** section at the end of the Plan and decisions tab, after Plan
approval, and on the Journey tab as above. An item with a recorded decision always has the Plan and decisions tab
enabled. The board does not work any outcome out itself.

- Each decision reads "KIND · ask ASK · revision N · resolution SEQ: OUTCOME", where KIND is Plan approval, Amend
  approval, Plan answers or Release sign-off, and OUTCOME is "outcome recorded" when at least one link names the
  decision and "no recorded outcome" otherwise. A decision with no link never reads as having held.
- Under a decision with links, each link is its own line, in the order recorded: its kind (Reopened, Reversed, Rolled
  back, Reverted or Fixed forward), then "host-set" for a link the host set (`source: host`), or "hand-recorded by
  NAME: REASON" for a link a person recorded (`source: hand`), for example "Reopened · host-set" and "Reversed ·
  hand-recorded by pat: Undone by hand".
- Each decision is marked `data-decision-outcome="ASK:REVISION:RESOLUTION_SEQ"` with `data-outcome` `recorded` or
  `none`, and each link `data-outcome-link` (its kind) and `data-outcome-source` (`host` or `hand`). The browser test
  `TestBoardPageStagesDecisionOutcomes` pins this.

The section is read-only: recording a link by hand stays `metronome outcome record`, `POST /v1/items/{id}/outcome-link`
or MCP `record_outcome_link` (see [runners](runners.md)).

## Column header

- The first row never wraps. It holds one button made of a chevron, the stage name and the count, with "See all"
  at the right on Done. Clicking the button collapses the column. The name truncates with an ellipsis before
  anything wraps.
- A second row holds, in order, the stage's loop health dot, its capacity chip and its monitor badge ("3
  watching · 7"). The row is absent when there are none.
- The loop health dot appears when a loop applicable to the workstream matches the stage: intake for Backlog,
  dispatchers for Plan, Execute and Release by stage, and GitHub polling for Review. It shows the worst matching
  state; hover or focus summarizes the loops and activating it opens details for each. The flow-health loop
  matches no stage, so it adds no dot; it shows in the workstream's loop health list as "flow health", with one
  line under it per check in the same form as the Monitors dialog. `metronome board` prints the same lines
  under the loop.
- The capacity chip shows the stage's used/limit: Backlog shows the Ready limit, and Refine, Plan, Execute, Review
  and Release show their own. Refine has a limit, and a chip, only in a workstream that lists it. Test, Deploy
  and Done have no limit and no chip. Usage above the limit reads "Over
  limit" (danger); a zero limit reads "No capacity" (warning); usage equal to a positive limit reads "Full"
  (warning); other stages show only the counts (info).
- Execute and Review chips count slot holders, not cards. Below the header, a line splits the holders by where
  their slice cards are ("Slot holders: 1 here, 4 in Execute"): here, in Execute, Test or Review, in Execute's Up
  next, or with no slice card. While Test is turned off, submitted and `pr_open` slices are in Review: Execute's
  line names Review for them, and Review's line counts them as in review, never as reserved by Test. A card hidden
  by a filter keeps its slot and is marked "hidden by filter". Expanding the line lists each holder's slice,
  title, location and item link. The line also notes cards in the column that hold no slot there, as a plain line
  when usage is zero.
- Review's line reads "N in review · M reserved by Execute and Test", because a claimed slice reserves a Review
  slot at claim and holds it through Execute and Test until its PR is approved. N counts holders whose cards are in
  Review; M counts holders whose cards are in Execute (with its Up next) or Test, and the line names only the
  columns that hold a reservation, always Execute before Test ("reserved by Execute", "reserved by Test"). An approved PR that has given its
  slot back is not counted. Expanding the line lists the same holders as the other columns. Holders with no slice
  card add "· K with no slice card". Cards in Review that hold no slot (an approved PR that gave its slot back) are
  not part of that line; a plain line under it says "K cards here hold no Review slot". Execute's line keeps its own
  "Slot holders: …" wording.
- While Review is at or over its limit, Execute shows a warning line under its header: "Not claiming: Review is
  full (U/L). New work starts when a PR is approved." It disappears when a Review slot frees.
- An expanded column with no cards explains why when a matching loop applies: for example "Plan is empty:
  dispatch planner last ran 2 minutes ago; no work to claim.", or "Backlog is empty because intake has been
  failing for 5 minutes". Otherwise it shows the column's own empty line.

## Collapsing

- A collapsed column is a 44-pixel strip: a chevron pointing right, the count, a warning badge (`!N`) when
  cards in it need a person or have failed, and the stage name written vertically. The whole strip is a button
  that expands the column.
- On load, every stage with no cards is collapsed, and so is Done.
- A person's choice overrides the rule for that stage. Choices are kept in local storage for each workstream
  (see [Where choices are kept](#where-choices-are-kept)), not in the URL. Setting a stage back to what the rule
  would do removes the choice.
- A phase label is a button with a chevron and the phase's total. When any stage in the phase is open, it
  collapses them all; otherwise it expands them all.
- The Columns menu has Expand all, Collapse all and Reset. Reset clears every collapse choice saved for the
  workstream, so empty stages and Done are collapsed again, and is disabled when there is none.
- A collapsed Refine still accepts a dropped Backlog card, and a collapsed Done still accepts a finish drop.

## Where choices are kept

The URL keeps what a shared link, a bookmark and Back/Forward reproduce: the workstream, the view (such as the
Done page), the label and filter, `stages`, `fill`, `off` and the selected item. Search text is not part of the
URL.

Personal display choices are kept in the browser's local storage, one entry for each workstream, and never in
the URL:

| Choice | Kept as |
|---|---|
| Collapsed and opened columns | `collapsed` and `open` lists of stage names |
| Density | `density: compact` while Compact is chosen |

The entry is `metronome.board.NAME` for the workstream `NAME`. Choices survive a reload, moving between
workstreams and following a link that does not carry them, and each workstream opens with its own choices or the
defaults. A link copied from the address bar carries none of them, so the person who opens it sees their own
layout.

Saving a choice merges it with, rather than overwrites, the other choices another tab has saved to
`metronome.board.NAME` since this tab loaded, and an open tab picks up the choices another tab saves for the same
workstream. Unreadable storage or a failed write falls back to the defaults.

An older link that still carries `collapsed=`, `open=`, `density=compact` or `backlog=collapsed` applies those
choices once, saves them for the workstream and drops them from the address bar without adding a history entry. Following the same workstream's link again uses the saved choices.

## Cards by column

| Column | Today's data | Card |
|---|---|---|
| Backlog | Items `ready`, front of queue first, then rank | Item card; draggable to Refine |
| Refine | Items `refining` | Item card |
| Plan | Items `planning` | Item card |
| Execute | Slices queued or running | Slice card |
| Test | Slices `submitted` or `pr_open` | Slice card |
| Review | Slices `in_review` or `approved`, and `submitted` or `pr_open` while Test is turned off | Slice card |
| Deploy | Items `deploying`, with their deploy status, then items `awaiting_release` that do not hold Release | Card with the deploy status; "Finishes when deployed" unless in a release; "Mark deployed" when a person runs the deploy, on synthetic data or for a signed-in person |
| Release | One card per planned release that is not done, then items holding item-level Release | Release card: items, a bar of deployed items, hypothesis and where it came from, status, "Sign off" when it waits on a person |
| Done | Items finished in the last 30 days, from `GET /v1/board/finished` | Ref, when it finished, title, how it finished, what Done rests on, and who signed off when someone did |

A slice card waiting on a dependency also names what its wait chain ends at, from `blockers` on `/v1/board`:
"blocked by slice I1.1 · waiting for its run to finish · owner pat · moved 2h 0m ago · 2 slices wait behind it".
The line follows the chain through sibling slices and item dependencies (see
[blocker chains](configuration.md#blocker-chains)). A chain that loops or names a slice Metronome does not hold reads
"blocked: I1.1 waits on itself in a cycle (I1.2 → I1.1)" or "blocked: slice I1.9 is not in Metronome (I1.9)". It
adds a line to the card and changes nothing else.

A slice card shows the slice's PR cycle time from `cycle_time` on `/v1/board` (see SPEC.md section 2.7). While the
PR is open the card reads "PR open 2h 5m so far · waiting for a reviewer": the time since `opened_at`, the only
figure the browser works out, and the current `phase` (waiting on CI, fixing failed checks (rework run), fixing
failed checks (rerun), fixing review feedback, fixing base conflicts, waiting for a reviewer, waiting for merge,
check report incomplete, held or waiting). A merged slice has no column card, so its row on the item's Slices tab
shows the same line: "PR cycle time 39m 0s, open to merge" from `split.total_seconds`, then each part read straight
from `split` (waiting on CI; fixing failed checks, with rework runs and reruns under it; fixing review feedback;
fixing base conflicts; waiting for a reviewer; waiting for merge; other) and the review rounds and base conflicts
from `counts`. A slice whose `cycle_time` has `excluded` reads "PR cycle time excluded:" with the event that was
never recorded or could not be read, and one with `incomplete_read` reads "PR cycle time incomplete: the check
report could not be read"; neither shows a figure.

The Flow view has a "PR cycle time (median)" panel read from `GET /v1/board/cycle-times`, for the selected
workstream or, across several, for each workstream in view. Each workstream shows "Median over N merged PRs" from
its `counts.measured`, with the excluded count by missing or unreadable event when there is one, the median total
and each part of the split as above, and the median review rounds and base conflicts. A workstream with no merged
PR measured, or no `medians`, reads "No merged PR measured yet". This is a different figure from the view's
"Cycle time (median)" tile, which is an item's time from added to done.

A card whose work has no viable next actor, from `readiness` on its item or slice in `/v1/board` (see the
[readiness report](configuration.md#readiness-report)), says so with who can act and the recovery step: "No next
actor: submitted with no PR · can act: item owner pat, any operator · recovery: open a pull request from branch
metronome/I2.1 in acme/app; metronome github poll records it on slice I2.1". Work under an intentional wait reads
"Deferred (no runner) by pat until 2026-12-16: Waits for the vendor" instead, and a manual release path reads
"Manual release · …". The workstream header shows the count, "3 cards with no next actor · 1 deferred", and
opening it lists every case.

A slice card held by an open ask says "held: F4 waiting on pat". When a timed-out answer ask parked the slice
and keeps holding it, the line adds how long the ask has waited and "parked after the ask timed out, held until
it is answered"; the card shows no slots, and the line goes away once the ask is answered or closes because the
criteria or plan changed.

An item whose planning is held after the tracker refused its plan as invalid three runs in a row stays in Plan
holding no Plan slot. Its card reads "Planning held: the plan from R3 was refused as invalid", then "Last refusal:"
with the stored refusal message, then "Ask F2 waiting on pat for 1h 30m" while the hold ask is open. The lines go
away when the ask is answered with guidance, the owner or an operator lifts the hold without guidance
(`metronome plan lift ITEM`), or the plan is dropped (`metronome plan drop ITEM`). The ask is in the board's ask
list as `plan_hold: true`, `metronome inbox` marks its wait `(planning held)`, `metronome board` shows the item as
"planning (planning held on ask F2 after the plan from run R3 was refused as invalid)", and `metronome status ITEM`
prints the hold, the last refusal and the waiting ask (see [runners](runners.md)).

An item waiting on a timed-out answer ask raised during planning or an amend is parked the same way: it leaves
Plan, keeps its place at the front of its queue, and cannot be claimed. Its ask stays open in the inbox and
the board's ask list with how long it has waited, marked as parked after the ask timed out, until it is
answered or the criteria or plan change.

Each ask in an item's Asks section has a line naming who may answer it: "Who may answer: any workstream role",
"Who may answer: the item owner", "Who may answer: the release owner", "Who may answer: an operator", for an
invalid-plan hold ask on an ownerless item "Who may answer: the addressed workstream owner, a workstream owner or the
item owner", or, for a remote termination verification ask, "Who may answer: the ask owner, the item owner or a workstream owner". The value
is the ask's effective answerer from `answerer` on `/v1/board`: the recorded answerer, or for an ask raised before
asks recorded one, the answerer its kind has always had. The board does not work it out itself. An ask the answer route refuses outright (merge, review, reply, auto-merge hold, promotion,
plan approval) has no answerer (`none`), and its line is not shown. An instance
operator can answer every ask, so the line does not repeat that. `metronome inbox` and MCP `my_inbox` use the same
wording.

While the ask's workstream sets `recommendation.mode` to `show` and the ask has a current
[advisory recommendation](configuration.md#displaying-a-recommendation), the ask in the Asks section has a line under
"Who may answer" with that recommendation, labelled as advisory and naming its source, for example "Advisory
recommendation from format-advisor, run run-4 (not a decision): answer "CSV". Reason: the export already reads CSV".
A current abstention reads "Advisory abstention from format-advisor, run run-4 (not a decision): no recommendation.
Reason: the consumers are unknown. Missing facts: who reads the export; file size". The line is
`advisory_recommendation.text` on the ask in `/v1/board`; the board does not compose it. With `record` or `off`, or
when the recommendation is stale or replaced, the line is not shown. `metronome inbox`, MCP `my_inbox` and the ask's
Slack notification text show the same line under the same rules.

With a board session, the ask's owner sees an **Accept recommendation** button directly under that line, so it is
offered only while the line is shown, which is only when `recommendation.mode` is `show`. It is
[one-action accept](configuration.md#one-action-accept): the board posts `POST /v1/flags/{id}/accept-recommendation`
with the id of the recommendation on the line, the same route and permission checks as `metronome
accept-recommendation` and MCP `accept_recommendation`, and on success the ask is settled as the owner's own
decision with the response `accepted_unchanged` and the status reads "Accepted the recommendation." Apart from
showing the button only to the ask's owner, the board does not decide whether the accept is allowed. When the server refuses it, for example because the mode changed to `off`
or `record`, the recommendation went stale, it is an abstention, or it is an approval the owner could not give by
hand, the status shows the server's reason followed by "Nothing changed.", and the ask stays open.

When the owner settles the ask differently, the ask's Answer form under the same line also has a "Response to the
recommendation" choice: "No response" (the default, which records none), "Edited the recommended answer" (sent as
`edited`) or "Rejected the recommendation" (sent as `rejected`), and, once one is chosen, an optional "Reason
(optional)" field. They are sent as `recommendation_response` and `recommendation_response_reason` with the answer on
`POST /v1/flags/{id}/resolve`, the [explicit response](configuration.md#displaying-a-recommendation) the CLI and MCP
`answer_ask` take. A response the server refuses, such as `rejected` with the recommended answer word for word,
shows the server's reason followed by "Nothing changed.", and the ask stays open. Without a recommendation line, or
for anyone other than the ask's owner, the Answer form is unchanged and has neither field.

Deploy and Release statuses use one vocabulary: in progress, queued, waiting, needs a person, failed and done, with a
line of text, who acts, and an "Open ↗" link to the pipeline or rollout run when there is one. Waiting is never
shown as failed:

- A deploy whose watcher returned a `waiting` verdict, for example while the deploy waits for an approval, shows
  "waiting" with "Waiting until TIME: SUMMARY", and its `deploy` status on `/v1/board` has state `waiting`
  until a watcher claims it again, as a release that reported `waiting` does; the line keeps the wake time. A
  failed verdict shows "failed" (state `failed`). A deploy merged and not yet checked by a watcher stays "queued".
- A release that waits for its owner's sign-off shows "waiting for sign-off". Its status on `/v1/board` keeps
  state `needs-person`, since the sign-off is a person's to give. A release whose run reported `waiting` stays in
  Release with its `release_wait` line, "Release is waiting; it can be claimed again from TIME", never "failed";
  only a failed rollout shows "failed".

## Done

- The Done column shows the 20 most recent finishes, newest first, with "Show N more" adding up to 20 at a time,
  and "Search all done items" once everything loaded is shown. On real data the count is every finish in the last
  30 days, and "Show N more" fetches the next page of `GET /v1/board/finished`.
- The Done page is a third view, next to Board and Flow. It shows a table of when each item finished, the item,
  how it finished, what Done rests on, who signed off and the owner, with search, a filter for All, Merged,
  Deployed, Released and Dropped, a filter for Any basis, Merged only, Confirmed by a person and Verified by a
  runner, and "Load N more". Times under a day are relative; older ones are dates. A row opens the item dialog.
- On real data the search and both filters are sent to the read (`q`, `how` and `basis`), so they cover every
  finish in the window rather than the rows already loaded, and "Load N more" fetches the next page. How it
  finished reads "Merged" when the item finished on its last merge with no recorded deploy, never "Deployed";
  "Deployed" only when a recorded deploy finished it; "Released with RUN" when a release run finished it, or
  "Released" when no release run did or the per-slice release gate finished it with no recorded deploy; or
  "Dropped by NAME · REASON", without the reason when none was given. With `fill=1` both use the synthetic
  finishes instead.
- Every finish that is not a drop also has an evidence basis, what Done rests on: `verified-by-runner` when a
  runner recorded a successful check (a deploy watcher's done verdict, or a release run's `released` report that
  finished the release), `confirmed-by-person` when a person recorded the deploy by hand or finished or signed off
  the release without a successful runner report, and `merged-only` otherwise. An item the per-slice release gate
  finished rests on its released slices: `verified-by-runner` when each one's last release report was `released`,
  `confirmed-by-person` when a person finished any of them by hand. A failed release report is never a
  runner's check. The basis is its own `basis` field on each `GET /v1/board/finished` entry and `finish_basis` on
  the item in `GET /v1/board`, separate from how it finished and from who signed off, and the read filters by it
  server-side (`basis=`), before paging, as it does by `how=`. `metronome finished` prints the same value. See
  [SPEC.md](../SPEC.md) for the read.
- The Done column card and the Done page show the basis as "Merged only", "Confirmed by a person" or "Verified by
  a runner", and a drop shows none. Who signed off is shown on its own, as "Signed off by NAME" on the card and
  in the Signed off by column on the page, from `released.signed_off_by`; it is never part of the basis label or
  of how it finished. The evidence link a person sent with the sign-off is its own value too, `released.signoff_link`
  on the entry and `finish_signoff_link` beside `finish_signed_off_by` on the item, and never changes the basis. A release a runner verified and a person then signed off reads "Verified by a runner" and
  "Signed off by NAME".

## Finishing from the board

Dropping a card on Done is a shortcut for a sign-off that is already waiting on a person. It never moves a card
on its own.

| Dragged card | Accepted when | Confirmation |
|---|---|---|
| A release | Its status needs a person and it names who signs off | "Sign off NAME?": the items that finish with it, the hypothesis, the latest status, an optional note |
| A deploy | Its status needs a person, it is in no release, and the board shows synthetic data or a person is signed in | "Record that REF is deployed?": the status line and an optional link or note |

Every other drag is refused. Done shows a dashed grey border and the reason:

- a release still rolling out: the release runner finishes it, and ending early is a separate action;
- a failed rollout: fix forward or roll back first;
- a release waiting for its items to deploy;
- a deploy run by CI/CD: it finishes when the pipeline reports;
- a failed, queued or waiting deploy;
- a deploy of an item in a release: it finishes with the release;
- a real deploy that needs a person while no one is signed in: the reason asks the person to sign in, or names
  `metronome deploy record` (see [Record a deploy by hand](runners.md#record-a-deploy-by-hand)).

The confirmation says the action is recorded with the person's name and cannot be undone. The Sign off and Mark
deployed buttons open the same confirmation.

On real data, confirming acts as the signed-in person through the same routes, and the same permission checks, as
the CLI and MCP: a release is signed off with `POST /v1/releases/{id}/signoff` and the note, and a deploy is recorded
with `POST /v1/items/{id}/deploy-done`, sending a note that is a single `http(s)` URL as the deploy link and any other
note as the note. Both routes also take an optional evidence `link`, an absolute `http(s)` URL without credentials;
the board sends none for a release sign-off. On success the card moves to Done. A refusal, such as a person who is not the release owner, shows
the server's reason followed by "Nothing changed.", and the board does not change. Without a board session,
confirming a sign-off says to sign in and changes nothing. See [authentication](authentication.md#permission-matrix).

## Choosing who refines

Dropping a Backlog card on Refine opens "Who refines REF?" with:

- First free refine runner, which leaves the item unassigned, clearing any earlier assignment;
- Cloud: the cloud dispatchers for the stage, each with its free slots;
- Your runners: local runners owned by the signed-in person, with when each last checked in. A runner that is
  away can still be chosen and starts the work the next time it runs.

Other people's runners are not listed; the dialog says to hand the item off instead.

In place of those choices, the dialog shows one line while it cannot offer them:

- "Reading the runners for this workstream…" while the runner read is in flight, including each re-read;
- "Could not read the runners for this workstream, so none can be chosen. Close and reopen this dialog to try
  again." when the read fails, whether the request does not complete or the server answers with an error.

Neither line offers a choice, not even First free refine runner, so nothing is sent until a read succeeds. The
dialog never shows an earlier read, or another workstream's, as current. Closing and reopening it reads again.

On real data the dialog reads `GET /v1/board/refine-runners?workstream=NAME`. Cloud lists the workstream's stored
refine dispatchers with their free slots. Your runners lists the runners the signed-in person owns that
[checked in](runners.md#runner-check-ins) for Refine in this workstream or across workstreams; one with no
check-in for 15 minutes is shown as away. Choosing a runner assigns the item to it and starts refining it in one
request (`POST /v1/refine/starts` with `runner`). First free refine runner starts refining it with `unassign: true`,
so it is unassigned even if it was assigned before. Each request applies the permission checks of the assign or
unassign command and of `refine start` that the CLI and MCP use, and writes both changes or neither. When it is
refused, the board shows the reason and nothing changes. Without a signed-in session nothing is written; choosing
says to sign in.

## Activity while it loads

The board paints before its event history has been read. Until the first read of the latest events succeeds:

- The Recent activity block in the footer says "Loading activity…", not "No matching events".
- The History tab of the item dialog says "Loading activity…", not "No recent events."
- While the read keeps failing, both show the same "Not updated since TIME: REASON" line as the warning above
  the board, not an empty-history line.

Once history has loaded, a block or tab with nothing to show reads "No matching events" or "No recent events."
again. The browser test `TestBoardPageActivityLoadingState` in `internal/api` pins this.

## Data the board expects

The synthetic generator in `ui/src/syntheticBoard.ts` defines the shapes the board reads. Real reads return
the same shapes so the components do not change. The PR cycle-time shapes are typed in `ui/src/api.ts` and have
no synthetic data.

| Type | Used by | Comes from |
|---|---|---|
| `StageStatus` | Deploy and Release cards | deploy and rollout runners |
| `DeployEntry` | Deploy column | the Deploy stage: each deploying item's `deploy` status on `/v1/board` |
| `PlannedRelease`, `ReleaseMember` | Release column, release tags on cards | planned releases: `releases` on `/v1/board` (real) |
| `Finished` | Done column and page | `GET /v1/board/finished`, a paged read of recently finished items |
| `RefineRunner` | Runner picker | cloud dispatchers and runner check-ins: `GET /v1/board/refine-runners` (real) |
| `Blocker` | The blocker line on waiting slice cards | the end of each waiting slice's wait chain: `blockers` on `/v1/board` (real) |
| `CycleTime` | The PR cycle-time line on slice cards and the item's Slices tab | each slice's `cycle_time` on `/v1/board` (real) |
| `CycleTimeCounts` | Typed for the board; not rendered, since the Flow panel reads each workstream's own `counts` | `cycle_time_counts` on `/v1/board` (real): merged PRs on the board measured and excluded |
| `CycleTimesReport` | The Flow view's PR cycle time panel | `GET /v1/board/cycle-times` (real): per-workstream `counts` and `medians` |
| `DecisionOutcome`, `OutcomeLink` | Decision outcomes on the item dialog's Plan and decisions and Journey tabs | each item's `decision_outcomes` on `/v1/board` (real); no synthetic data |
| `Monitor` | Monitors dialog, toolbar chips and column badges | the workstream's watcher sources and its flow-health loop (`flow_health` on its `/v1/board` loop) |
