import { Accordion, AccordionDetails, AccordionSummary, Card, CardActionArea, CardContent, Chip, Link, Stack, Typography } from '@mui/material';
import { useContext } from 'react';
import { type Ask, type Board, type HeldThread, type Item, type PR, type ReviewRead, type Run, type Slice, type Workstream } from './api';
import { criteriaAskRevisions } from './criteria';
import { useNow } from './clock';
import { capacity, capacityState, hasCapacity, duration, itemAsks, itemRelease, leaseState, skillRef, skillText, slotHolders, validRepo, type Lookup } from './derive';
import { autoMergeHoldText, mergeHoldText, proposalText, reviewHoldReleaseHint } from './nextStep';
import { BoardLink, Navigation } from './Rail';
import { ReadinessLine } from './Readiness';
import { boardURL } from './route';
import type { Selection } from './route';
import type { Blocker } from './syntheticBoard';
import type { Tone } from './theme';
import { CycleTimeView } from './CycleTime';

export function statusText(status: string) {
  return status.replaceAll('_', ' ');
}

export function CapacityChip({ stream, stage, named }: { stream: Workstream; stage: string; named?: boolean }) {
  if (!hasCapacity(stream, stage)) return null;
  const { state, tone } = capacityState(stream, stage);
  return <Chip size="small" data-capacity={stage.toLowerCase()} data-tone={tone}
    label={[named && stage, capacity(stream, stage), state].filter(Boolean).join(' · ')} />;
}

export function RelativeTime({ at }: { at: string }) {
  const now = useNow();
  return <time dateTime={at} title={new Date(at).toLocaleString()}>{duration((now - Date.parse(at)) / 1000)} ago</time>;
}

export function safeRemoteURL(raw?: string): string | undefined {
  if (!raw?.trim() || raw.includes('#')) return;
  try {
    const url = new URL(raw);
    if (url.username || url.password || url.hash) return;
    const loopback = ['localhost', '[::1]', '::1'].includes(url.hostname) || /^127(?:\.\d{1,3}){3}$/.test(url.hostname);
    if (url.protocol === 'https:' || url.protocol === 'http:' && loopback) return url.href;
  } catch {
    return;
  }
}

export function RemoteRunLink({ run }: { run: Run }) {
  const href = safeRemoteURL(run.remote_url);
  return href ? <Link href={href} target="_blank" rel="noopener noreferrer" data-remote-run={run.id}>
    Remote task · {run.id}
  </Link> : null;
}

export function RunView({ run, state, now, leaseSeconds, full }: {
  run: Run; state: string; now: number; leaseSeconds: number; full?: boolean;
}) {
  const { left, state: lease } = leaseState(run, now, leaseSeconds);
  const expired = lease === 'lease-expired';
  const countdown = expired ? `expired ${duration(-left)} ago · stale` :
    `${duration(Math.ceil(left))} left${lease === 'lease-expiring' ? ' · expiring' : ''}`;
  const wrapChip = { height: 'auto', maxWidth: '100%', '& .MuiChip-label': {
    whiteSpace: 'normal', overflowWrap: 'anywhere', textOverflow: 'clip', overflow: 'visible', py: 0.25, lineHeight: 1.3,
  } };
  return <Stack gap={0.5} mt={1}>
    <Stack direction="row" gap={0.75} flexWrap="wrap">
      <Chip data-tone="info" label={`claimed by ${run.runner_id} · ${run.id}`} size="small" sx={wrapChip} />
      <Chip data-tone="info" className="lease-countdown" label={`${state} · ${countdown}`} size="small" sx={wrapChip} />
      {expired && <Chip data-tone="danger" label="Stale lease" size="small" />}
      {run.skill_pin && <Chip data-tone="info" data-skill-ref={skillRef(run.skill_pin)} label={skillText(run.skill_pin)} size="small" sx={wrapChip}
        title={`${run.skill_pin.repo}//${run.skill_pin.path} at ${run.skill_pin.commit} · ${run.skill_pin.digest}`} />}
      {full && <RemoteRunLink run={run} />}
    </Stack>
    {full && run.started_at && <Typography color="text.secondary">Started <RelativeTime at={run.started_at} /></Typography>}
    {full && run.last_note && <Typography>{run.last_note}</Typography>}
  </Stack>;
}

export function PRLink({ pr, ask, linkKey }: { pr: PR; ask?: Ask; linkKey?: string }) {
  const label = `${pr.repo}#${pr.number}`;
  if (!validRepo(pr.repo) || !Number.isInteger(pr.number) || pr.number <= 0) return <>{label}</>;
  const origin = ask?.question?.split(' ').at(-1)?.match(/^https?:\/\/[A-Za-z0-9.:\[\]-]+\//)?.[0];
  return <Link href={`${origin || 'https://github.com/'}${pr.repo}/pull/${pr.number}`} data-key={linkKey}
    title={label} target="_blank" rel="noopener noreferrer">#{pr.number}</Link>;
}

export function ReleaseReport({ item }: { item: Item }) {
  const report = item.last_release;
  if (!report) return null;
  if (report.outcome === 'failed') return <Typography color="error">Release failed: {report.reason}</Typography>;
  if (report.outcome !== 'released') return <Typography color="text.secondary">Release run {statusText(report.outcome)}</Typography>;
  return <Typography>Released: {report.summary}{item.release_signoff && ` · awaiting sign-off ${item.release_signoff}`}
    {report.evidence && /^https?:\/\//i.test(report.evidence) && <> · <Link href={report.evidence} target="_blank" rel="noopener noreferrer">Evidence</Link></>}
  </Typography>;
}

export function reviewReadLine(note: ReviewRead) {
  const parts = note.parts.map(part => {
    const threads = part.threads ? `${part.threads} threads ` : '';
    const total = part.total === -1 ? '?' : part.total ?? 0;
    const reason = part.reason?.trim().replace(/\s+/g, ' ');
    return `${part.part} ${threads}${part.read ?? 0}/${total} (${reason})`;
  });
  return `review data incomplete: ${note.repo}#${note.number} · ${parts.join(' · ')}`;
}

export function threadLocation(thread: HeldThread) {
  return thread.path ? `${thread.path}${thread.line ? `:${thread.line}` : ''}` : thread.id;
}

export function SliceState({ slice, lookup, claimed, dialog }: { slice: Slice; lookup: Lookup; claimed?: boolean; dialog?: boolean }) {
  const now = useNow();
  if (slice.status === 'dropped') return <Typography variant="body2" color="text.secondary" data-slice-dropped>
    dropped{slice.dropped_by && ` by ${slice.dropped_by}`}{slice.dropped_at && <> · <RelativeTime at={slice.dropped_at} /></>}
    {slice.dropped_reason && <> · {slice.dropped_reason}</>}
  </Typography>;
  const reviewRead = lookup.reviewReads.get(slice.id);
  const blocker = lookup.blockers.get(slice.id);
  const hold = slice.review_hold;
  const slots = [slice.holds_execute && 'Execute', slice.holds_review && 'Review'].filter(Boolean);
  return <>
    {!['merged', 'dropped'].includes(slice.status) && slice.auto_merge_hold && <Typography data-auto-merge-hold variant="body2">{autoMergeHoldText(slice.auto_merge_hold, now)}</Typography>}
    {!['merged', 'dropped'].includes(slice.status) && slice.auto_merge_veto && <Typography data-auto-merge-veto variant="body2">Auto-merge vetoed by {slice.auto_merge_veto.by}: {slice.auto_merge_veto.reason}</Typography>}
    {(!claimed || slots.length > 0) && <Typography variant="body2" color="text.secondary">
      {claimed ? `Holds ${slots.join(' + ')}` : `${statusText(slice.status)}${slots.length ? ` · holds ${slots.join(' + ')}` : ''}`}
    </Typography>}
    {reviewRead && <Typography variant="body2" color="text.secondary" data-review-read>{reviewReadLine(reviewRead)}</Typography>}
    {hold && <Typography variant="body2" color="text.secondary" data-review-hold>
      review held: {hold.reason}{!dialog && !hold.reason.startsWith('review threads still unanswered after fix command: ') && !!hold.threads?.length &&
        ` · ${hold.threads_current ? '' : 'stale: '}${hold.threads.map(threadLocation).join(', ')}`}
      {hold.kind === 'threads' && <> · {reviewHoldReleaseHint(lookup.workstreams.get(slice.workstream ?? 'default')?.review?.command)}</>}
    </Typography>}
    {slice.amend_hold && <Typography variant="body2" color="text.secondary">Held for a plan amend</Typography>}
    {!!slice.waits_on?.length && <Typography variant="body2" color="text.secondary">
      waits on {slice.waits_on.map(id => slice.waits_for?.includes(`release of ${id}`) ? `release of ${id}` : `${id} (${lookup.slices.get(id)?.status ?? 'unknown'})`).join(', ')}
      {slice.waits_on.some(id => lookup.slices.get(id)?.status === 'dropped') && '; a person must decide how to change the plan.'}
    </Typography>}
    {blocker && <Typography variant="body2" color="text.secondary" data-blocker={blocker.id}>
      {blockerText(blocker)}{blocker.end === 'actionable' && blocker.last_moved && <> · moved <RelativeTime at={blocker.last_moved} /></>}
      {blocker.end === 'actionable' && ` · ${blocker.behind} ${blocker.behind === 1 ? 'slice waits' : 'slices wait'} behind it`}
    </Typography>}
    {!!slice.hold_asks?.length && <Typography variant="body2" color="text.secondary">
      held: {slice.hold_asks.map(ask => holdAskText(ask, now)).join(', ')}
    </Typography>}
    {slice.item_dependencies?.map(dependency => {
      const waiting = slice.waits_on_items?.includes(dependency.ref);
      return (waiting || !dependency.waiting && dependency.reason) && <Typography key={dependency.ref} variant="body2" color="text.secondary">
        {waiting ? `waits on item ${dependency.ref} (${dependency.status}${dependency.reason ? `: ${dependency.reason}` : ''})` :
          `not waiting on item ${dependency.ref}: ${dependency.reason}`}
      </Typography>;
    })}
    {!!slice.approvers?.length && <Typography variant="body2" color="text.secondary">Approvers: {slice.approvers.join(', ')}</Typography>}
  </>;
}

export function blockerText(blocker: Blocker) {
  const chain = blocker.chain.join(' → ');
  if (blocker.end === 'cycle') return `blocked: ${blocker.id} waits on itself in a cycle (${chain})`;
  if (blocker.end === 'missing') return `blocked: ${blocker.kind} ${blocker.id} is not in Metronome (${chain})`;
  const name = blocker.kind === 'item' && blocker.ref ? `item ${blocker.id} (${blocker.ref})` : `${blocker.kind} ${blocker.id}`;
  return `blocked by ${name} · waiting for ${blocker.waiting_for}${blocker.owner ? ` · owner ${blocker.owner}` : ''}`;
}

function PlanHoldView({ item, asks, now }: { item: Item; asks: Ask[]; now: number }) {
  const hold = item.plan_hold!;
  const ask = asks.find(candidate => candidate.id === hold.flag_id);
  const waited = ask?.raised_at ? ` for ${duration((now - Date.parse(ask.raised_at)) / 1000)}` : '';
  return <>
    <Typography variant="body2" data-plan-hold>Planning held: the plan from {hold.run_id} was refused as invalid</Typography>
    <Typography variant="body2" color="text.secondary" data-plan-hold-refusal>Last refusal: {hold.message}</Typography>
    {ask && <Typography variant="body2" color="text.secondary" data-plan-hold-ask>
      Ask {ask.id} waiting{ask.owner ? ` on ${ask.owner}` : ''}{waited}
    </Typography>}
  </>;
}

function holdAskText(ask: Ask, now: number) {
  const text = ask.owner ? `${ask.id} waiting on ${ask.owner}` : ask.id;
  if (!ask.parked_at) return text;
  const waited = ask.raised_at ? ` for ${duration((now - Date.parse(ask.raised_at)) / 1000)}` : '';
  return `${text}${waited} · parked after the ask timed out, held until it is answered`;
}

export function prChips(pr: PR, slice: Slice) {
  const chips: { label: string; tone: Tone }[] = [!pr.checks_recorded ? { label: 'Checks not recorded', tone: 'info' } :
    pr.checks_green ? { label: 'Checks passed', tone: 'ok' } : { label: 'Checks failed', tone: 'danger' }];
  if (slice.merge_hold) chips.push({ label: mergeHoldText(slice.merge_hold), tone: 'warn' });
  else if (slice.merge_ask && !slice.merge_ask.criteria_out_of_date) chips.push({ label: 'Ready to merge', tone: 'ok' });
  if (slice.merge_ask?.criteria_out_of_date) chips.push({ label: 'Merge ask out of date', tone: 'warn' });
  return chips;
}

function badges(slices: Slice[], askCount: number, now: number, slice?: Slice) {
  const chips: { label: string; tone: Tone }[] = [];
  const add = (label: string, tone: Tone) => chips.push({ label, tone });
  const remaining = slices.filter(part => part.status !== 'dropped');
  const dropped = slices.length - remaining.length;
  if (remaining.length) add(`${remaining.filter(part => part.status === 'merged').length}/${remaining.length} slices merged`, 'info');
  if (dropped) add(`${dropped} ${dropped === 1 ? 'slice' : 'slices'} dropped`, 'info');
  if (askCount) add(`${askCount} ${askCount === 1 ? 'ask' : 'asks'}`, 'warn');
  if (slice?.status === 'stalled') {
    add(slice.stalled_at ? `Stalled ${duration((now - Date.parse(slice.stalled_at)) / 1000)} ago` : 'Stalled', 'warn');
  }
  if (slice?.rework) add(slice.rework_reason ? `Rework: ${statusText(slice.rework_reason)}` : 'Rework', 'warn');
  if (slice?.pr) chips.push(...prChips(slice.pr, slice));
  return chips;
}

export function ItemCard({ item, slice, lookup, selection, changes }: {
  item: Item; slice?: Slice; lookup: Lookup; selection: Selection; changes?: Set<string>;
}) {
    const open = useContext(Navigation);
    const now = useNow();
    const id = slice?.id ?? item.id;
    const kind = slice ? 'slice' : 'item';
    const cardID = `card-${kind}-${id}`;
    const url = boardURL({ ...selection, workstream: item.workstream, item: item.id });
    const parts = lookup.itemSlices.get(item.id) ?? [];
    const tier = ['ready', 'shelved', 'planning'].includes(item.status) ? item.predicted_tier : item.confirmed_tier;
    const plan = !slice && item.status === 'planning' ? lookup.openPlans.get(item.id) : undefined;
    const release = !slice ? itemRelease(lookup, item.id) : undefined;
    const runs = (slice ? [slice] : parts).filter(part => part.status !== 'dropped').flatMap(part => {
      const run = lookup.openRuns.get(part.id);
      return run ? [{ run, state: statusText(part.status) }] : [];
    });
    if (release) runs.unshift({ run: release, state: 'release' });
    if (plan) runs.unshift({ run: plan, state: 'planning' });
    const remoteRuns = runs.filter(({ run }) => safeRemoteURL(run.remote_url));
    const asks = itemAsks(lookup, item.id);
    const chips = badges(parts, asks.length, now, slice);
    const prParts = (slice ? [slice] : parts).filter(part => part.status !== 'dropped' && part.pr);
    const changed = changes?.has(`item:${item.id}`) || slice && changes?.has(`slice:${slice.id}`) || runs.some(({ run }) => changes?.has(`run:${run.id}`));
    const classes = new Set(runs.map(({ run }) => leaseState(run, now, lookup.leaseSeconds).state).filter(Boolean));
    return <Card component="article" variant="outlined" className={[changed ? 'changed' : '', ...classes].filter(Boolean).join(' ')}
      sx={{ overflowWrap: 'anywhere', '&.changed': { borderColor: 'var(--focus)' },
        '& .MuiCardContent-root': { p: 1.25, '&:last-child': { pb: 1.25 }, display: 'flex', flexDirection: 'column', gap: 0.25 },
        '& .MuiTypography-subtitle1': { fontSize: '0.8125rem', lineHeight: 1.3 },
        '& .MuiTypography-body2': { fontSize: '0.75rem', lineHeight: 1.4 },
        '& .MuiTypography-caption': { fontSize: '0.6875rem' },
        '& .MuiChip-root': { height: 20, fontSize: '0.6875rem' },
        '&.lease-expiring': { borderColor: 'var(--warn)' }, '&.lease-expired': { borderColor: 'var(--danger)' } }}>
      <CardActionArea component="a" href={url} onClick={event => open(event, url, cardID)}
        id={cardID} className="card-title" data-key={`${kind}:${id}:title`} data-card={item.id} data-kind={kind} data-id={id} aria-haspopup="dialog">
        <CardContent>
          <Typography className="card-ref" variant="caption" color="text.secondary">{item.ref}</Typography>
          <Typography component="h3" variant="subtitle1" fontWeight={700}>{item.title}</Typography>
          {slice && <Typography variant="body2">{slice.id} · {slice.title}</Typography>}
          {slice ? <SliceState {...{ slice, lookup }} claimed={runs.length > 0} /> : <Typography variant="body2" color="text.secondary">{statusText(item.status)}</Typography>}
          {item.owner && <Typography variant="body2" color="text.secondary">Owner: {item.owner}{item.previous_owner && item.previous_owner !== item.owner ? ` (was ${item.previous_owner})` : ''}</Typography>}
          {!!tier && <Typography variant="body2" color="text.secondary">Tier {tier}</Typography>}
          {item.assignment && <Typography variant="body2">assigned to {item.assignment.runner} by {item.assignment.by}</Typography>}
          {item.claimed_by && <Typography variant="body2">claimed by {item.claimed_by}</Typography>}
          {!slice && item.status === 'planning' && item.plan_hold && <PlanHoldView {...{ item, asks, now }} />}
          {!slice && item.status === 'planning' && !!item.proposal?.length && <Typography variant="body2">{proposalText(item)}</Typography>}
          {!slice && item.status === 'planning' && !plan && !item.proposal?.length && item.plan_resume &&
            <Typography variant="body2" color="text.secondary">{statusText(item.plan_resume)}</Typography>}
          {!slice && item.send_back_reason_stale && (item.status === 'ready' || item.status === 'planning' && !plan && !item.proposal?.length) &&
            <Typography variant="body2">Refreshed since send-back</Typography>}
          {!slice && item.status === 'shelved' && item.shelved_reason &&
            <Typography variant="body2" color="text.secondary">{statusText(item.shelved_reason)}</Typography>}
          {!!item.dependencies?.length && <Typography variant="body2" color="text.secondary">
            after {item.dependencies.map(dependency => `${dependency.ref} (${[dependency.status,
              dependency.reason !== dependency.status && dependency.reason, !dependency.waiting && dependency.reason && 'not waited on'].filter(Boolean).join(', ')})`).join(', ')}
          </Typography>}
          {runs.map(({ run, state }) => <RunView key={run.id} {...{ run, state, now }} leaseSeconds={lookup.leaseSeconds} />)}
          {!slice && item.release_wait && <Typography variant="body2" className="release-wait">{item.release_wait.text}</Typography>}
          <ReadinessLine readiness={slice ? slice.readiness : item.readiness} />
          {slice?.merge_ask && !slice.merge_hold && <Typography variant="body2">for @{slice.merge_ask.owner}</Typography>}
          {slice && slice.status !== 'dropped' && <CycleTimeView id={slice.id} cycle={slice.cycle_time} />}
          {chips.length > 0 && <Stack direction="row" gap={0.75} flexWrap="wrap" mt={1}>
            {chips.map(({ label, tone }) => <Chip key={label} data-tone={tone} label={label} size="small" />)}
          </Stack>}
        </CardContent>
      </CardActionArea>
      {!!remoteRuns.length && <Stack px={1.25} pb={1} gap={0.5}>
        {remoteRuns.map(({ run }) => <RemoteRunLink key={run.id} run={run} />)}
      </Stack>}
      {!slice && item.last_release && <Stack px={1.25} pb={1}><ReleaseReport item={item} /></Stack>}
      {!!item.labels?.length && <Stack direction="row" flexWrap="wrap" gap={1} px={1.25} pb={1}>
        {item.labels.map(label => <BoardLink key={label} variant="body2"
          selection={{ ...selection, workstream: item.workstream, item: undefined, label }}>{label}</BoardLink>)}
      </Stack>}
      {!!prParts.length && <Stack px={1.25} pb={1} gap={0.5}>
        {prParts.map(part => <Stack key={part.id} direction="row" gap={0.75} alignItems="center" flexWrap="wrap">
          <PRLink pr={part.pr!} ask={part.merge_hold ? undefined : part.merge_ask} />
          {part.merge_ask?.criteria_out_of_date && <Typography variant="body2" component="span" data-criteria-ask>{criteriaAskRevisions(part.merge_ask)}</Typography>}
          {!slice && prChips(part.pr!, part).map(({ label, tone }) => <Chip key={label} label={label} size="small" data-tone={tone} />)}
          {!slice && part.merge_ask && !part.merge_hold && <Typography variant="body2" component="span">for @{part.merge_ask.owner}</Typography>}
        </Stack>)}
      </Stack>}
    </Card>;
}

const holderLocations = { execute: 'in Execute', test: 'in Test', review: 'in Review', 'up-next': 'in Execute’s Up next (not counted)' };

export function SlotHolders({ full, board, stage, used, lookup, selection, testShown = true }: {
  full: Board; board: Board; stage: 'execute' | 'review'; used: number; lookup: Lookup; selection: Selection; testShown?: boolean;
}) {
  const { holders, uncounted, hiddenUncounted } = slotHolders(full, board, stage, testShown);
  const stageName = stage === 'execute' ? 'Execute' : 'Review';
  const nonholders = `${uncounted} ${uncounted === 1 ? 'card' : 'cards'} here${hiddenUncounted ? ' before filtering' : ''} ${uncounted === 1 ? 'holds' : 'hold'}`;
  if (!used) return uncounted > 0 ? <Typography data-slot-note variant="body2" color="text.secondary" mt={1}>
    {nonholders} no {stageName} slot
  </Typography> : null;

  const locations = ['here', ...Object.values(holderLocations).flatMap(location => [location, `${location} (hidden by filter)`]), 'with no slice card'];
  const counts = new Map<string, number>();
  const rows = holders.map(({ slice, column, hidden }) => {
    const mark = hidden ? ' (hidden by filter)' : '';
    const location = column ? (column === stage && !hidden ? 'here' : holderLocations[column]) + mark : 'with no slice card';
    counts.set(location, (counts.get(location) ?? 0) + 1);
    return { slice, location: location + (!column ? mark : '') };
  });
  const split = locations.filter(location => counts.has(location)).map(location => `${counts.get(location)} ${location}`).join(', ');
  const reserved = new Set<string>();
  let inReview = 0;
  let reservedCount = 0;
  let unplaced = 0;
  for (const { column } of holders) {
    if (column === 'review') inReview++;
    else if (column === 'execute' || column === 'up-next') { reserved.add('Execute'); reservedCount++; }
    else if (column === 'test') { reserved.add('Test'); reservedCount++; }
    else unplaced++;
  }
  const reviewLine = `${inReview} in review${reservedCount ? ` · ${reservedCount} reserved by ${['Execute', 'Test'].filter(name => reserved.has(name)).join(' and ')}` : ''}${unplaced ? ` · ${unplaced} with no slice card` : ''}`;
  // Review's line is exactly the reservation summary; cards holding no slot are noted on their own line below it.
  const summary = stage === 'review' ? reviewLine : `Slot holders: ${split}${uncounted ? `. ${nonholders} none` : ''}`;
  return <>
    <Accordion data-slot-holders disableGutters elevation={0}
    sx={{ mt: 1, bgcolor: 'transparent', border: '1px dashed var(--border)', borderRadius: 'var(--radius-m)', '&::before': { display: 'none' } }}>
    <AccordionSummary id={`holders-${stage}`} aria-controls={`holders-${stage}-details`}
      sx={{ minHeight: 40, fontSize: '0.8125rem', color: 'var(--muted)' }}>{summary}</AccordionSummary>
    <AccordionDetails sx={{ pt: 0 }}>
      <Stack component="ul" spacing={1} sx={{ m: 0, pl: 2 }}>
        {rows.map(({ slice, location }) => <Typography key={slice.id} component="li" variant="body2">
          {slice.id} · {slice.title} · <BoardLink selection={{ ...selection, item: slice.item_id }}
            data-key={`holder:${stage}:${slice.id}`} aria-haspopup="dialog">{lookup.items.get(slice.item_id)?.ref}</BoardLink> · {location}
        </Typography>)}
      </Stack>
    </AccordionDetails>
  </Accordion>
    {stage === 'review' && uncounted > 0 && <Typography data-slot-note variant="body2" color="text.secondary" mt={1}>
      {nonholders} no {stageName} slot
    </Typography>}
  </>;
}
