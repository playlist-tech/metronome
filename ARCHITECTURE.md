# Architecture: what fits Metronome

This page is the lens for deciding whether a proposed change belongs in Metronome. [SPEC.md](SPEC.md) is the
design and says how things work. This page says what Metronome is for, the mechanisms everything else rests on, and
the rules a change must keep. A refine run applies it through [docs/refining.md](docs/refining.md).

## Purpose

Metronome is a control plane for AI-driven delivery work. Agents, local or cloud, pull work through one claim
protocol, and WIP limits keep planning and execution within what a team can review and release. People set the
pace through a flag and an inbox, and deterministic rules owned by each repository decide approvals.

Work moves along a fixed line of stages, Backlog, Refine, Plan, Execute, Test, Review, Deploy and Release, and each
workstream chooses which of them are on ([stages-design.md](docs/stages-design.md)). Each stage has an exit gate.

**The goal is cycle time.** Metronome exists to ship outcomes faster: to shorten the time from an item entering
Backlog to its outcome shipping. When two changes compete, prefer the one that shortens cycle time, as long as it
keeps every principle below.

**Each workstream ranks its work by its own goal.** Which outcome matters most, such as external customer revenue,
reliability, cost to serve or meeting compliance deadlines, differs between teams. An organisation sets a default goal and a workstream may choose its
own; refine and planning rank items against it.

**Metronome works on a team's backlog; it does not replace the team's tracker.** A team that tracks work in its own
issue tracker keeps doing so, and intake mirrors that tracker into a workstream. The team chooses the direction when
it connects its backlog: a one-way mirror that only reads, or a paired publisher that also writes progress back
([intake.md](docs/intake.md)). A team may also keep its work in Metronome with no tracker behind it.

Metronome is one station on an assembly line. It keeps the other parts of the line moving, such as runners, CI, a
context service or a decision-routing service, and is not those parts itself.

## Non-goals

These follow from what SPEC.md and the docs already say:

- **Metronome does not do the work.** Runners do. Metronome hands work out and records what comes back; runners
  pull, and nothing is pushed to them ([SPEC.md section 1](SPEC.md#1-goal-and-principles),
  [runners.md](docs/runners.md)).
- **People are not a stage.** A person is reached through a flag and an inbox, with an ask type, an owner and time
  waiting ([SPEC.md section 5](SPEC.md#5-humans-in-the-loop)).
- **The AI does not approve.** It produces findings; rules owned by each repository decide approvals.
- **Monitoring is not a stage, and Metronome does not replace a team's observability.** Watchers are optional
  intake sources ([stages-design.md](docs/stages-design.md#watchers), [intake.md](docs/intake.md#watcher-sources)).
  A watcher's finding can start agent work by adding a Backlog item, and a workstream can hook its watchers into the
  system that alerts its people, such as a chat tool or a paging service. Whether an alert pages someone is that
  system's and the team's choice, not Metronome's. A watcher notifies through a notifier command the operator
  registers ([intake.md](docs/intake.md#watcher-notifications)). Done is not a stage
  either; it is where finished work is shown.
- **Metronome does not run CI.** CI runs the checks and runners run tests inside their own runs. Metronome reads
  check results, records evidence, and may re-run a failed check or restart a stuck pipeline before sending work
  back for rework, as many times as the workstream allows. When a pipeline or check is broken rather than flaky,
  Metronome may notice it and open work for a runner to fix it; it does not fix CI itself.
- **Metronome does not host code.** Repositories stay on their code host; Metronome reads them and records PRs and
  checks.
- **Metronome is not a chat tool.** It takes the answers that keep work moving, through asks and the inbox, and
  does not host conversations.
- **Metronome is not specific to one organisation.** Organisation-specific adapters belong in a private repository
  ([AGENTS.md](AGENTS.md)).

## Principles

The principles are in [SPEC.md section 1](SPEC.md#1-goal-and-principles), and they stay there. What each one means
for a proposed change:

- **Pull, never push.** Work waits in the tracker until a runner claims it. A change keeps work moving by claims.
- **Agents propose and the tracker decides; state changes come from verifiable events.** A change that moves an
  item or slice does so through a recorded event that a person or a rule can check, not through an agent's say-so.
- **The AI produces findings; deterministic rules decide approvals.** A change does not let a model's verdict
  approve or merge on its own; rules and people decide.
- **Authored docs are normative; generated docs are descriptive.** A change never lets generated content override
  what a person wrote.
- **An incomplete result is never treated as clean.** A partial read, a timeout or a missing check fails closed and
  says so; it is not reported as success.
- **Humans are a flag and an inbox, not a stage.** A change that needs a person raises an ask to a named owner
  instead of adding a column or a queue people must watch.

## Pillars

The mechanisms the rest of Metronome is built on. A change that weakens one of them needs a strong reason.

- **Claims and leases.** A runner claims a slice; the run holds a lease. A lease that expires stalls the slice and
  keeps its slots until another runner claims it or the stall timeout parks it ([SPEC.md section 4](SPEC.md#4-work-model-and-backward-transitions)).
- **WIP limits, with Review as the throttle.** Each stage has a per-workstream limit. A claim reserves a Review slot
  up front and takes an Execute slot, so work is never built that nobody has capacity to review
  ([SPEC.md section 3](SPEC.md#3-orchestrator-and-wip-limits)).
- **Human asks.** Questions, approvals and notices go to a named owner as asks, with the time they have waited
  ([SPEC.md section 5](SPEC.md#5-humans-in-the-loop)). A decision owned by a team outside the workstream may be
  handed to a decision router the workstream registers, only when the workstream's off-by-default routing policy says
  so. The router gets the question, the allowed options and the evidence the policy permits, and returns a verified
  answer; Metronome keeps the ask open while it waits, settles it only at the revision it was handed off at and only
  for an answerer the policy authorizes, records who decided and how they were verified, and returns the ask to its
  owner when no answer comes. The router itself, with its owner lookup and its channels, lives outside Metronome
  ([SPEC.md section 5](SPEC.md#stored-routers)).
- **Gate evidence.** Every stage has an exit gate. Review needs evidence for each acceptance criterion before a
  slice can be approved ([review.md](docs/review.md#evidence-for-each-acceptance-criterion)).
- **The tracker decides.** Agents propose plans, decisions and results; the tracker accepts them against tiers and
  rules ([SPEC.md section 6](SPEC.md#6-risk-tiers-and-approvals)).
- **The event log.** State is built from recorded events, and replaying the log rebuilds it. New events are
  forward-only additions, so logs written before them replay to the same state.

## Invariants

Rules every change keeps, from [AGENTS.md](AGENTS.md) and the docs it points to:

- **Public and generic.** Nothing names a user's or employer's company or team, a private repository, or an internal
  host, service or tool. Tests and examples use neutral names such as `acme`, `example` and `example.com`.
- **Metronome coordinates components; it does not become them.** When a change starts growing a major component
  inside Metronome, such as owner resolution, notification delivery, CI repair or tracker-specific logic, that
  component goes behind a registered hook and lives as its own service or command. Sources, publishers,
  dispatchers and approvers already work this way. Small, decoupled parts stay easy for people and agents to
  reason about.
- **Organisation-specific adapters live elsewhere.** An integration is described by its role, such as "a
  rules-gated approver", and the organisation-specific code lives in a private repository.
- **The board contract changes only with the maintainer.** [board-stages.md](docs/board-stages.md) is the contract
  for the board's look and behaviour. A change to the experience is a question for the maintainer, raised as an
  ask, not part of a slice.
- **Behaviour and docs change together.** A change to how Metronome behaves updates SPEC.md and the docs that
  describe it in the same PR. [DECISIONS.md](DECISIONS.md) is frozen history and is not added to.
- **Open and Unverified are not guessed at.** Anything SPEC.md marks Open or Unverified is a question for the
  maintainer ([SPEC.md section 12](SPEC.md#12-status-of-defaults-and-open-items)).
- **Incomplete fails closed.** See the principle above; it applies to reads, checks and reports alike.

## Does it fit?

A change fits when the answer to each question is yes, or the maintainer has agreed an exception:

1. Does it serve the purpose above, coordinating delivery work that people supervise, rather than doing the work?
2. Does it shorten cycle time, or at least not lengthen it?
3. Does it keep every principle in SPEC.md section 1?
4. Does it keep the pillars intact, or strengthen one?
5. Does it add a hook Metronome calls, rather than a component Metronome becomes?
6. Is it generic, with any organisation-specific part kept outside this repository?
7. If it changes the board experience, has the maintainer agreed?
8. Does it avoid anything SPEC.md marks Open or Unverified, or come with the maintainer's answer?
9. Does it say how SPEC.md and the docs change with it?

## For the maintainer to decide

- Where the ranking goal is configured and how it reaches refine and planning. There is no organisation default or
  workstream goal setting yet.
