# Stages, rollout and watchers: design

Status: proposal. The full-stage board, described in [board-stages.md](board-stages.md), is the board for every workstream, and its Done column and page read real finished items. Planned releases, rollout plans and flag cleanup are implemented as described in [SPEC.md](../SPEC.md#26-release). Watchers feeding Backlog, clustering and the pluggable prioritizer are implemented as described in [intake.md](intake.md#watcher-sources) and [runners.md](runners.md#backlog). Stage presets and skip rules are implemented as described in [SPEC.md](../SPEC.md#2-the-loop-seven-stages), and so are
the refine status, refine dispatchers and the Refine decision (go, no-go or not yet, accepted automatically at or
below the workstream's `refine_confirm_above` tier), as described there and in [runners.md](runners.md#refine).
Runner check-ins and choosing who refines from the board are implemented as described in [runners.md](runners.md#runner-check-ins) and [board-stages.md](board-stages.md#choosing-who-refines). The Deploy stage, its adapter contract, the first deploy-watcher adapter and recording a manual deploy (step 5 below) are implemented behind `release.deploy`; see [Deploy work](runners.md#deploy-work). A manual deploy is recorded through the CLI, API, MCP or the full-stage board, and the board signs off a planned release that waits on its owner (step 7 below). Nothing else here is implemented. It extends the stage list in [SPEC.md](../SPEC.md) and the runner contract in [runners.md](runners.md).

## The line

Work moves through a fixed vocabulary of stages. Each workstream chooses which stages are on.

```
Backlog -> Refine -> Plan -> Execute -> Test -> Review -> Deploy -> Release
                                                                     |
Watchers (always on) -> findings, rollout results, flag cleanups -> back to Backlog
```

| Stage | Question it answers | Actor | Exit gate |
|---|---|---|---|
| Backlog | What could we do, in what order? | intake connectors, watchers, a prioritizer | ranked item with a recorded reason |
| Refine | Should we do this, and in what shape? | agent, then a person above a tier | go, no-go or not yet; testable acceptance criteria; owner and tier |
| Plan | How, in which slices? | planner agent | approved plan (auto below the plan-gate tier) |
| Execute | Build it, with its own tests | builder agents | slices submitted with evidence |
| Test | Does it meet the criteria, checked blind? | a verifier that sees only the criteria and the running change | each criterion has evidence, or a failure with a reason |
| Review | Is it good and approved to merge? | PR review, then a person above a tier | approved and merged |
| Deploy | Is the merged change healthy in production? | a deploy watcher | verdict on the build that carries the change |
| Release | Is it exposed to customers safely? | rollout steps | fully rolled out, owner signs off, flag cleanup filed |

Monitoring is not a stage. See Watchers. Done is not a stage either: it is where finished work is shown, on the
board and on a Done page.

## Which stages run

- Plan, Execute and Review are on in every workstream. Deploy is on for anything that ships.
- Refine, Test and Release are optional per workstream. A workstream lists the stages it uses; a stage that is not listed does not exist for it, so it holds no slot and creates no run.
- An item can also skip an optional stage by rule: for example Test only for items with user-facing criteria, Refine only above a tier, Release only when the plan has a rollout. A skipped stage is recorded on the item as `skipped` with the rule that skipped it.
- Review still needs evidence for each acceptance criterion, whether it came from Test, CI or the builder. This is built: no slice of an item can be approved until each of the item's criteria has recorded evidence, with or without Test (see [Review evidence](review.md#evidence-for-each-acceptance-criterion)).
- Today's board is the preset `plan, execute, review, release`. A fuller preset adds `refine`, `test` and `deploy`.

## Refine

Refine produces a decision, not a plan. It does four things:

1. Decides go, no-go or not yet. It catches duplicates, work already shipped and work that is blocked.
2. Turns a vague item into testable acceptance criteria with an owner and a tier.
3. Records scope and risk at a high level: size, services touched, dependencies, whether a design or human decision is needed. The planner starts from that shape.
4. Feeds ranking with cheap signals such as usage, incident links and age.

Below a tier, Refine accepts automatically. Above it, a person agrees the intent.

## Test and Review

Builders run tests as part of Execute; that is not a stage. Test is a separate, blind verification. A fresh agent receives the acceptance criteria and the running change and none of the implementer's reasoning, tries to break the work, and records evidence for each criterion. It adds latency and cost, and it overlaps CI, so it is optional and aimed at user-facing or risky work. Review remains the human-facing gate: code review, acceptance and the merge decision.

## Deploy and Release

Deploy covers one build reaching production: pipeline stages, canary, rollback and health. Release is exposure
to customers: flags, audiences and stages. They are separate events, because code can ship dark and be turned on
later.

### Deploy

- Deploy is a stage for anything that ships. With CI/CD it starts automatically when a slice merges, and its
  status links to the pipeline run.
- Where a person deploys by hand, Deploy waits for that person, who records the deploy with an optional link.
- One deploy usually carries several merged items, so the deploy watcher reports a verdict for the build, and
  every item in that build records the same evidence.
- Mechanism detail, such as canary steps or blue-green switches, is passed through as status text and links.
  Metronome never requires a particular mechanism.
- Slices merge as soon as they are ready. Nothing holds a merge to wait for a release.

### Planned releases

A release is planned, not discovered at the end. Refine or Plan creates a planned release, and items and slices
are tagged to it as they are created.

- A planned release has a name, an owner, the items and slices in it, a status, and a hypothesis: what should
  change, measured how. The hypothesis belongs to the release, not to any one item.
- An item that is already done can join a release that is still in progress.
- A release starts when every item in it is deployed. Release then runs its rollout plan.
- The owner signs off when the rollout completes, and every item in the release finishes with it.
  An item in its own item-level Release finishes only if the signer could finish it by hand; otherwise the sign-off is
  refused and names it.
- An item whose proposed release awaits plan approval cannot be added to a release directly.
- A started release whose items are all dropped is abandoned: it stops rolling out, holds no Release slot and
  files no flag cleanup.

When an item is done depends on the workstream: when it is deployed, or when its release completes. An item that
is in no release is done when it is deployed. The workstream's `release.finish` setting chooses `deploy` or
`release`. Until the Deploy stage exists, a merged item counts as deployed.

### Rollout plans

A rollout is not a slice. Slices are code changes that go through Execute and Review; a rollout changes no code.
A planned release that uses a flag includes a rollout plan:

- the flag or switch,
- the audiences in order, for example internal, 5%, 25%, everyone,
- a health check and an observation window at each step,
- what rollback means.

Release runs the plan step by step. Each step advances automatically when its health check holds, or waits for a
person at the tiers in `release.rollout_person_tiers`, and records evidence. A failed health check pauses the step
until the owner resumes it or rolls back. A rollout can last days, so a release that is rolling out does not
hold a Release slot while it waits; the tick wakes it when the step's observation window passes, and it holds a
slot only while the release runner checks health.

### Flag cleanup

When a rollout reaches 100% and a soak period passes (`release.cleanup_soak`, a week by default), Metronome files a
follow-up item in Backlog to remove the flag and the old code path, naming both. It is ordinary code work and goes
through the normal line, so flags do not accumulate.

### Feature flag actions

A workstream that binds a feature flag provider can run its create, read, change and archive actions at points the
line already has: plan approved, a slice started or merged, deploy finished, each rollout step, release finished, and, for
archive, the flag cleanup item finishing. An action is not a stage and adds no board column. It runs once per
occurrence through the provider's registered command, may first ask a person, may hold dependent work until it
reports, and raises one ask to the owner when it fails. See SPEC.md, "feature_flag provider run".

Metronome has no built-in rule for when a change needs a flag. An item has one only when its plan declares it or
its rollout names it, and a workstream sets its policy, always, never or case by case, in the skill it binds to its
Refine and Plan dispatchers. The provider contract is in SPEC.md, "feature_flag provider contract"; three
copyable setups and the skill binding are under [feature flag providers](configuration.md#feature-flag-providers),
and a worked adapter is in [runners](runners.md#a-worked-feature_flag-adapter).

## The board

[board-stages.md](board-stages.md) describes the full-stage board. People act on the board only where a person is
already the next step, and under the same permission check as the CLI and MCP:

- choose who refines an item when moving it from Backlog to Refine: the first free runner, a cloud dispatcher, or
  one of their own local runners;
- sign off a release that waits on them;
- record a deploy that they ran by hand.

Dragging a card is a shortcut for the same action, behind the same confirmation. Local runners check in with
Metronome, recording their name, owner, stage and last check-in, before they can be chosen on the board. Other
people's runners are not offered; handing the item to that person is.

## Existing workstreams

Nothing changes for a workstream until it chooses to.

- Today's Release stage keeps working. A workstream can later move part of it to Deploy and part to planned
  releases.
- Plan dispatchers serve Plan, and Refine when a workstream turns Refine on. Execute dispatchers serve Execute.
- A release-stage dispatcher keeps serving today's Release until its workstream moves it to Deploy or to a
  rollout.

## Watchers

A watcher is a long-running observer of one component or signal. It learns what normal looks like and reports when something is off, including things a threshold alert cannot express. Watchers are intake sources, not a stage:

- A finding enters Backlog as an item with evidence attached, or as an alert to a person, or both.
- Backlog clusters findings about the same component so many findings become one item.
- A pluggable prioritizer ranks Backlog and records a reason. It can be a person, a rule script or a model-backed runner. A person confirms above a tier.
- Rollout results and deploy verdicts can be given to the relevant watcher as context.

## Adapter contract

An adapter connects an existing tool or skill to a stage. It is a runner command plus a small contract.

| Direction | Content |
|---|---|
| Input | the stage brief: item, criteria, repository, pull request, merge commit, rollout plan, links |
| Output | a structured result: verdict (done, failed, needs a person), evidence links, optional ask for the owner, optional follow-up items |
| Waiting | an adapter that must wait returns `waiting` with a wake condition and releases its lease; it does not hold a slot |
| Notifications | the adapter posts nothing itself; Metronome's notifier and publishers post from the result, so every adapter is observable the same way |
| Credentials | declared by the adapter and supplied through stored publishers, not baked in |

The deploy watcher, the blind verifier, the prioritizer, the rollout runner and a feature flag provider are all
adapters of this shape.

## Line view

A view of the line next to the board: sources on one side, stages as stations with queue, work in progress against the limit and average time, a highlighted bottleneck, rollouts that are waiting, and the loop back to Backlog. A failed canary stops the line for that workstream until a person resumes it. A mockup exists; it is worth building only if it proves useful in a pilot.

## Open questions

- Is Test its own stage for every workstream that has a test environment, or only where acceptance is scripted?
- Does Refine replace the planner's research step, or run before it?
- Which tiers auto-accept Refine, and which auto-advance rollout steps?
- Should a stopped line pause claims only for later stations, or for the whole workstream?

## Rollout of this work

1. The full-stage board, drawn from today's data. Done.
2. Stage presets: a per-workstream stage list, per-item skip rules, and a visible skipped state. Done.
3. A paged read of recently finished items, for the Done column and page. Done: `GET /v1/board/finished` feeds both
   on real data.
4. A refine status, refine dispatchers, runner check-ins and choosing who refines from the board. Done.
5. The Deploy stage: the adapter contract and a first deploy-watcher adapter, and recording a manual deploy.
6. Planned releases with rollout plans and flag cleanup. Done; see [SPEC.md](../SPEC.md#26-release).
7. Signing off releases and recording deploys from the board. Done; see [board-stages.md](board-stages.md#finishing-from-the-board).
8. The full-stage board as the default. Done: it is the only board, for every workstream.
9. Backlog clustering and a pluggable prioritizer.
10. The line view, if a pilot shows it earns its place.
