import type { Ask, Board, Item, MergeHold, Run, Slice } from './api';

export const syntheticHost = 'https://runner.example';

export type StageState = 'moving' | 'queued' | 'waiting' | 'needs-person' | 'failed' | 'done';

export type StageStatus = { state: StageState; line: string; by?: string; link?: string };

export type ReleaseMember = { id: string; itemId: string; ref: string; title: string; stage: string; deployed: boolean; joined?: string };

export type PlannedRelease = {
  id: string; name: string; owner: string; plannedIn: 'Refine' | 'Plan'; hypothesis: string; hypothesisFrom: string;
  members: ReleaseMember[]; status: StageStatus; signoff?: string;
};

export type DeployEntry = { entry: Item | Slice; status: StageStatus };

export type Blocker = {
  slice_id: string; kind: 'slice' | 'item'; id: string; ref?: string; item_id?: string; title?: string; status?: string; owner?: string;
  waiting_for: string; last_moved?: string; behind: number; chain: string[]; end: 'actionable' | 'cycle' | 'missing';
};

export type Monitor = {
  id: string; name: string; watches: string; cadence: string; lastRun: string; findings: number;
  state: 'healthy' | 'failing' | 'alerting'; stage: string; targets: string[]; notifyError?: string; checks?: string[];
};

const minute = 60_000;
const at = (offset: number) => new Date(Date.now() + offset * minute).toISOString();

const titles = [
  'Add retry with jitter to the webhook dispatcher',
  'Fix flaky checkout totals when a coupon and a gift card are combined on a discounted order',
  'Docs: runner setup',
  'Replace the polling loop in the notifications worker with a queue consumer and backfill missed events from the last 30 days',
  'Rename account_id to tenant_id in the audit export',
  'Cache the pricing lookup',
  'Support CSV export for the usage report',
  'Handle partial failures when archiving workspaces in bulk',
  'Upgrade the image resizer to the new codec',
  'Tighten session expiry on shared devices',
  'Add a dry-run flag to the migration command',
  'Stop double-sending the receipt email on payment retry',
  'Localise date formats in the invoice PDF',
  'Reduce cold-start time for the search service',
  'Bulk invite from a spreadsheet',
  'Make the permissions matrix keyboard navigable',
];

export type RefineRunner = { name: string; where: 'cloud' | 'local'; note: string };
export type FinishBasis = 'merged-only' | 'confirmed-by-person' | 'verified-by-runner';
export type Finished = { itemId: string; at: string; how: 'merged' | 'deployed' | 'released' | 'dropped'; basis?: FinishBasis; signedOffBy?: string; line: string };
export type SyntheticBoard = {
  board: Board; releases: PlannedRelease[]; deploys: DeployEntry[]; releaseOf: Record<string, string>; monitors: Monitor[]; runners: RefineRunner[]; finished: Finished[];
};

export function syntheticBoard(base: Board, workstream: string): SyntheticBoard {
  let counter = 0;
  const items: Item[] = [];
  const slices: Slice[] = [];
  const runs: Run[] = [];
  const planRuns: Run[] = [];
  const flags: Ask[] = [];
  const owners = ['ada', 'grace', 'linus', 'margaret'];
  const item = (status: string, extra: Partial<Item> = {}): Item => {
    const n = ++counter;
    const made: Item = { id: `syn-${n}`, workstream, ref: `SYN-${100 + n}`, title: titles[(n - 1) % titles.length], owner: owners[n % owners.length],
      status, rank: n, predicted_tier: (n % 3) + 1, confirmed_tier: (n % 3) + 1, ...extra };
    items.push(made);
    return made;
  };
  const slice = (parent: Item, status: string, extra: Partial<Slice> = {}): Slice => {
    const n = slices.length + 1;
    const made: Slice = { id: `${parent.id}.${n}`, item_id: parent.id, title: ['Wire the API', 'Add tests', 'Migrate data', 'Update the client'][n % 4],
      status, workstream, repo: 'acme/service', ...extra };
    slices.push(made);
    return made;
  };
  const claim = (target: Slice, runner: string, remote: boolean, note?: string) => {
    const run: Run = { id: `run-${target.id}`, runner_id: runner, lease_until: at(remote ? 22 : 3), slice_id: target.id,
      started_at: at(-41), last_note: note, remote_url: remote ? `${syntheticHost}/tasks/${target.id}` : undefined };
    runs.push(run);
    return run;
  };
  const ask = (target: Slice | Item, kind: string, owner: string, question: string, subject = 'item_id' in target ? 'slice' : 'item'): Ask => {
    const made: Ask = { id: `ask-${target.id}-${kind}`, owner, question, ask: kind, subject: { kind: subject, id: target.id }, raised_at: at(-95) };
    flags.push(made);
    return made;
  };
  const mergeHold: MergeHold = { repo: 'acme/service', pr_number: 41, head_sha: 'abc', waits_on_pr: 38, waits_on_slice: 'syn-1.1', reason: 'waits', held_at: at(-30), expires_at: at(60) };

  item('ready', { labels: ['billing'] });
  item('ready', { front: true, labels: ['reliability', 'quick-win'] });
  item('ready');
  item('ready', { dependencies: [{ ref: 'SYN-104', status: 'planning', waiting: true }] });
  item('ready', { labels: ['docs'], predicted_tier: 1 });
  item('ready', { dependencies: [{ ref: 'SYN-112', status: 'awaiting_release', waiting: false, reason: 'released separately' }] });
  item('shelved', { shelved_reason: 'needs_product_decision' });
  item('ready', { labels: ['search'] });

  const refining = item('refining', { assignment: { runner: 'cloud-runner', by: 'ada', at: at(-12) }, claimed_by: 'cloud-runner', labels: ['onboarding'] });
  ask(refining, 'question', 'ada', 'Which export columns are required?', 'item');
  const invites = item('refining', { assignment: { runner: 'local-runner-2', by: 'grace' }, claimed_by: 'local-runner-2', title: 'Bulk invite from a spreadsheet' });
  item('refining', { owner: 'margaret' });

  const planning = item('planning', { proposal: [{ title: 'one' }, { title: 'two' }, { title: 'three' }], proposed_by: 'ada', proposal_runner: 'planner-1', approver: 'grace' });
  item('planning', { plan_resume: 'plan sent back for more detail', send_back_reason_stale: true });
  const planClaimed = item('planning');
  planRuns.push({ id: 'plan-run-1', runner_id: 'planner-2', lease_until: at(14), slice_id: '', item_id: planClaimed.id, started_at: at(-6), remote_url: `${syntheticHost}/tasks/plan-${planClaimed.id}` });
  item('planning', { proposal: [{ title: 'one' }], proposed_by: 'grace', approver: 'ada', amend: { affected: [1], phase: 'proposed' } });
  void planning;

  const running = item('in_progress');
  const executing = slice(running, 'running', { holds_execute: true, holds_review: true });
  claim(executing, 'cloud-runner-a', true, 'Running the unit tests for the dispatcher');
  const waiting = slice(running, 'queued', { waits_on: [executing.id] });
  const blockers: Blocker[] = [{ slice_id: waiting.id, kind: 'slice', id: executing.id, ref: running.ref, item_id: running.id, title: executing.title, status: 'running',
    owner: running.owner, waiting_for: 'its run to finish', last_moved: at(-41), behind: 1, chain: [executing.id], end: 'actionable' }];
  const running2 = item('in_progress');
  const local = slice(running2, 'running', { holds_execute: true, holds_review: true });
  claim(local, 'laptop-runner', false);
  const stalled = slice(running2, 'stalled', { stalled_at: at(-75), holds_execute: true, holds_review: true });
  void stalled;
  const rework = item('in_progress');
  slice(rework, 'running', { rework: true, rework_reason: 'review_changes_requested', holds_execute: true, holds_review: true });
  const flagged = item('in_progress');
  const flaggedSlice = slice(flagged, 'flagged', { holds_execute: true, holds_review: true, hold_asks: [ask(flagged, 'question', 'linus', 'Is the legacy endpoint still used?', 'item')] });
  void flaggedSlice;
  const dropped = item('in_progress');
  slice(dropped, 'dropped', { dropped_by: 'ada', dropped_at: at(-300), dropped_reason: 'covered by SYN-109' });
  slice(dropped, 'queued', { holds_execute: true, holds_review: true });
  const upNext = item('in_progress');
  slice(upNext, 'queued');

  const testA = item('in_progress');
  slice(testA, 'pr_open', { holds_execute: true, holds_review: true, pr: { repo: 'acme/service', number: 52, checks_recorded: true, checks_green: false } });
  const testB = item('in_progress');
  slice(testB, 'submitted', { holds_execute: true, holds_review: true, pr: { repo: 'acme/web', number: 7, checks_recorded: false, checks_green: false } });
  const testC = item('in_progress');
  slice(testC, 'pr_open', { holds_execute: true, holds_review: true, pr: { repo: 'acme/service', number: 53, checks_recorded: true, checks_green: true } });
  slice(testC, 'merged');

  const reviewA = item('in_progress');
  slice(reviewA, 'in_review', { holds_review: true, approvers: ['grace', 'linus'], pr: { repo: 'acme/service', number: 41, checks_recorded: true, checks_green: true },
    review_hold: { repo: 'acme/service', number: 41, head: 'abc', kind: 'threads', reason: '2 review threads are unanswered', threads_current: true, since: at(-50) } });
  const reviewB = item('in_progress');
  const approved = slice(reviewB, 'approved', { holds_review: true, approvers: ['ada'], pr: { repo: 'acme/service', number: 44, checks_recorded: true, checks_green: true, approved_by: 'ada' } });
  approved.merge_ask = ask(approved, 'merge', 'ada', 'Merge acme/service#44?');
  const reviewC = item('in_progress');
  slice(reviewC, 'approved', { approvers: ['grace'], pr: { repo: 'acme/service', number: 45, checks_recorded: true, checks_green: true },
    merge_hold: mergeHold, merge_ask: ask(reviewC, 'merge', 'grace', 'Merge acme/service#45?') });
  const reviewD = item('in_progress', { predicted_tier: 1, confirmed_tier: 1 });
  slice(reviewD, 'approved', { approvers: ['ada'], pr: { repo: 'acme/web', number: 9, checks_recorded: true, checks_green: true, approved_by: 'dependabot-reviewer', approved_kind: 'rules' },
    auto_merge_hold: { repo: 'acme/web', number: 9, head_sha: 'def', generation: 1, started_at: at(-4), expires_at: at(11),
      policy: { auto_tiers: [1], approvers: ['ada'], auto_merge_delay: '15m' }, approvals: [] } });
  const reviewE = item('in_progress');
  slice(reviewE, 'in_review', { holds_review: true, approvers: ['margaret'], pr: { repo: 'acme/service', number: 60, checks_recorded: true, checks_green: false } });
  slice(reviewE, 'dropped', { dropped_by: 'grace' });

  const checkoutDeploying = item('awaiting_release', { title: 'New checkout totals: price breakdown' });
  slice(checkoutDeploying, 'merged', { pr: { repo: 'acme/web', number: 61, checks_recorded: true, checks_green: true } });
  const checkoutDeployed = item('awaiting_release', { holds_release: true, title: 'New checkout totals: coupon stacking rules' });
  slice(checkoutDeployed, 'merged');
  const checkoutReview = item('in_progress', { title: 'New checkout totals: receipts and emails' });
  slice(checkoutReview, 'in_review', { holds_review: true, approvers: ['linus'], pr: { repo: 'acme/web', number: 64, checks_recorded: true, checks_green: true } });

  const manual = item('awaiting_release', { title: 'Rename account_id to tenant_id in the audit export' });
  slice(manual, 'merged');
  const canaryBlueGreen = item('awaiting_release', { title: 'Replace the polling loop in the notifications worker with a queue consumer' });
  slice(canaryBlueGreen, 'merged');
  const waitingDeploy = item('awaiting_release', { title: 'Cache the pricing lookup' });
  slice(waitingDeploy, 'merged');

  const bulk = item('in_progress', { title: 'Bulk archive for enterprise workspaces' });
  const bulkFirst = slice(bulk, 'merged', { title: 'Archive API' });
  const bulkSecond = slice(bulk, 'merged', { title: 'Admin screen' });
  const bulkThird = slice(bulk, 'pr_open', { title: 'Audit log entries', holds_execute: true, holds_review: true, pr: { repo: 'acme/service', number: 70, checks_recorded: false, checks_green: false } });

  const deployed = (title: string) => {
    const made = item('awaiting_release', { holds_release: true, title });
    slice(made, 'merged');
    return made;
  };
  const firstPaint = deployed('Faster first paint on the dashboard');
  const lazyCharts = deployed('Lazy-load dashboard charts');
  const smartReplies = deployed('Suggest replies in the support inbox');
  const csvExport = deployed('Support CSV export for the usage report');

  const pipeline = (id: string) => `${syntheticHost}/pipelines/${id}`;
  const deploys: DeployEntry[] = [
    { entry: checkoutDeploying, status: { state: 'moving', line: 'Started when acme/web#61 merged · pipeline step 3 of 5', by: 'CI/CD', link: pipeline(checkoutDeploying.id) } },
    { entry: bulkSecond, status: { state: 'moving', line: 'Started on merge · green is live, blue kept for 30 minutes', by: 'CI/CD', link: pipeline(bulkSecond.id) } },
    { entry: manual, status: { state: 'needs-person', line: 'Merged 40 minutes ago · ada runs this deploy by hand', by: 'ada' } },
    { entry: canaryBlueGreen, status: { state: 'failed', line: 'Canary errors rose above baseline · traffic switched back to blue', by: 'CI/CD', link: pipeline(canaryBlueGreen.id) } },
    { entry: waitingDeploy, status: { state: 'waiting', line: `Waiting until ${at(45).slice(0, 19)}Z: the production deploy waits for an approval`, by: 'deploy watcher', link: pipeline(waitingDeploy.id) } },
  ];

  const member = (entry: Item | Slice, stage: string, joined?: string): ReleaseMember => {
    const parent = 'item_id' in entry ? items.find(candidate => candidate.id === entry.item_id)! : entry;
    return { id: entry.id, itemId: parent.id, ref: parent.ref, title: 'item_id' in entry ? entry.title ?? parent.title : parent.title, stage, deployed: stage === 'Deployed', joined };
  };
  const releaseRun = (id: string) => `${syntheticHost}/releases/${id}`;
  const waitForMembers: StageStatus = { state: 'queued', line: 'Starts when every member is deployed' };
  const releases: PlannedRelease[] = [
    { id: 'R1', name: 'New checkout totals', owner: 'grace', plannedIn: 'Plan', hypothesis: 'Checkout conversion rises at least 0.2pp within two weeks.', hypothesisFrom: checkoutDeployed.ref,
      members: [member(checkoutDeployed, 'Deployed'), member(checkoutDeploying, 'Deploy'), member(checkoutReview, 'Review')], status: waitForMembers },
    { id: 'R2', name: 'Faster dashboard', owner: 'ada', plannedIn: 'Plan', hypothesis: 'Dashboard p75 first paint drops below 1.2s.', hypothesisFrom: firstPaint.ref,
      members: [member(firstPaint, 'Deployed'), member(lazyCharts, 'Deployed', 'joined 2 hours ago, after the release started')],
      status: { state: 'moving', line: 'Flag on for 10% of users, healthy so far', by: 'release-runner', link: releaseRun('R2') } },
    { id: 'R3', name: 'Smart replies', owner: 'margaret', plannedIn: 'Refine', hypothesis: 'Median first reply time falls 20%.', hypothesisFrom: smartReplies.ref,
      members: [member(smartReplies, 'Deployed')],
      status: { state: 'failed', line: 'Errors rose after the flag reached 5%; the runner turned it off', by: 'release-runner', link: releaseRun('R3') } },
    { id: 'R4', name: 'Bulk archive', owner: 'linus', plannedIn: 'Plan', hypothesis: 'Enterprise admins archive in bulk without opening support tickets.', hypothesisFrom: bulk.ref,
      members: [member(bulkFirst, 'Deployed'), member(bulkSecond, 'Deploy'), member(bulkThird, 'Test')], status: waitForMembers },
    { id: 'R5', name: 'Usage report export', owner: 'grace', plannedIn: 'Plan', hypothesis: 'CSV downloads replace export requests to support.', hypothesisFrom: csvExport.ref,
      members: [member(csvExport, 'Deployed')], status: { state: 'needs-person', line: 'Reached everyone · grace signs off to finish', by: 'grace' }, signoff: 'grace' },
    { id: 'R6', name: 'Spreadsheet invites', owner: 'grace', plannedIn: 'Refine', hypothesis: 'New teams invite 10 or more people in their first week.', hypothesisFrom: invites.ref,
      members: [member(invites, 'Refine')], status: waitForMembers },
  ];
  const releaseOf: Record<string, string> = Object.fromEntries(releases.flatMap(release => release.members.map(entry => [entry.itemId, release.id])));

  const pastReleases = [['Saved filters', 'ada'], ['Faster search', 'linus'], ['Team billing', 'grace'], ['Audit export v2', 'margaret']];
  const finished: Finished[] = Array.from({ length: 57 }, (_, index) => {
    const how: Finished['how'] = index % 9 === 4 ? 'dropped' : index % 3 === 1 ? 'released' : index % 4 === 0 ? 'deployed' : 'merged';
    const made = item(how === 'dropped' ? 'dropped' : 'done');
    const [release, signer] = pastReleases[index % pastReleases.length];
    const runnerChecked = index % 2 === 0;
    const when = at(-(18 + index * 731 + (index * 37) % 200));
    if (how === 'dropped') return { itemId: made.id, at: when, how, line: `Dropped by ${made.owner} · covered by another item` };
    if (how === 'released') return { itemId: made.id, at: when, how, basis: runnerChecked ? 'verified-by-runner' : 'confirmed-by-person', signedOffBy: signer,
      line: runnerChecked ? `Released with ${release}` : 'Released' };
    if (how === 'deployed') return { itemId: made.id, at: when, how, basis: index % 8 === 0 ? 'confirmed-by-person' : 'verified-by-runner',
      line: index % 8 === 0 ? `Deployed by hand · ${made.owner}` : 'Deployed by CI/CD' };
    return { itemId: made.id, at: when, how, basis: 'merged-only', line: 'Merged' };
  });

  const monitors: Monitor[] = [
    { id: 'M1', name: 'Error budget', watches: 'API error rate against the budget', cadence: 'every 5 minutes', lastRun: '2 minutes ago', findings: 0, state: 'healthy', stage: 'Backlog', targets: ['chat → #reliability on a new cluster or tier escalation'] },
    { id: 'M2', name: 'Dependency drift', watches: 'Outdated and vulnerable packages', cadence: 'daily', lastRun: '6 hours ago', findings: 4, state: 'alerting', stage: 'Backlog', targets: [] },
    { id: 'M3', name: 'Flaky tests', watches: 'Tests that failed then passed on retry', cadence: 'hourly', lastRun: '31 minutes ago', findings: 2, state: 'healthy', stage: 'Backlog', targets: [] },
    { id: 'M4', name: 'Support inbox', watches: 'Tagged customer reports', cadence: 'every 15 minutes', lastRun: '4 minutes ago', findings: 1, state: 'healthy', stage: 'Backlog', targets: [] },
    { id: 'M5', name: 'Release hypotheses', watches: 'The signals each release hypothesis names', cadence: 'every 2 minutes', lastRun: '1 minute ago', findings: 1, state: 'failing', stage: 'Backlog', targets: [] },
  ];

  const usage = { execute: slices.filter(made => made.holds_execute).length, review: slices.filter(made => made.holds_review).length };
  const workstreams = base.workstreams.map(stream => stream.name === workstream ? { ...stream, usage: { ...stream.usage, ...usage } } : stream);
  return { board: { ...base, workstreams, items, slices, runs, plan_runs: planRuns, release_runs: [], flags, review_reads: {}, lease_seconds: 600, blockers }, releases, deploys, releaseOf, monitors, finished,
    runners: [
      { name: 'cloud-runner', where: 'cloud', note: 'Cloud dispatcher · 2 of 3 slots free' },
      { name: 'cloud-runner-large', where: 'cloud', note: 'Cloud dispatcher for long refinements · 1 of 1 free' },
      { name: 'laptop-runner', where: 'local', note: 'Yours · checked in 1 minute ago' },
      { name: 'desktop-runner', where: 'local', note: 'Yours · last checked in 3 days ago; starts it the next time it runs' },
    ] };
}
