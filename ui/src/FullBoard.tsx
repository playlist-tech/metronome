import { Accordion, AccordionDetails, AccordionSummary, Box, Button, ButtonBase, Card, CardContent, Chip, Dialog, DialogActions, DialogContent, DialogTitle, Link, List, ListItemButton, ListItemText, ListSubheader, Menu, MenuItem, Paper, Stack, TextField, Tooltip, Typography } from '@mui/material';
import { useEffect, useRef, useState, type DragEvent, type ReactNode, type RefObject } from 'react';
import type { Board, Item, NotifyTarget, Slice } from './api';
import { ActionScope, useActionScope, type BoardActions } from './BoardActions';
import { CapacityChip, ItemCard, SlotHolders } from './Columns';
import { deploysOf } from './deploys';
import { donePage, Finished as FinishedAt } from './DoneView';
import { basisLabel, useFinished } from './finished';
import { useRefineRunners, type RefineRunnersRead } from './refineRunners';
import { boardStages, capacity, chosenStages, hasCapacity, sliceColumn, stageFull, stagesOffFromList, stagesOffFromSearch, stages as loopStages, type BoardStage, type Lookup, type Stage } from './derive';
import { flowCheckLine, loopEmptyStage, StageHealthDot, stageLoops, workstreamLoops } from './Health';
import type { Selection } from './route';
import { boardDisplay, isBoardDisplayKey, saveBoardDisplay, type BoardDisplay } from './display';
import { BoardLink } from './Rail';
import { useNarrow } from './viewport';
import { postAction, requestID, responseMessage } from './session';
import { syntheticHost, type Monitor, type PlannedRelease, type StageState, type StageStatus, type RefineRunner, type SyntheticBoard, type Finished } from './syntheticBoard';
import type { Tone } from './theme';

type StageName = BoardStage;
type Entry = Item | Slice;

const allStages: readonly StageName[] = boardStages;

const phaseStages: { name: string; stages: StageName[] }[] = [
  { name: 'Prepare', stages: ['Backlog', 'Refine', 'Plan'] },
  { name: 'Build', stages: ['Execute', 'Test', 'Review'] },
  { name: 'Ship', stages: ['Deploy', 'Release'] },
  { name: 'Finished', stages: ['Done'] },
];

const monitorTone: Record<Monitor['state'], Tone> = { healthy: 'ok', alerting: 'warn', failing: 'danger' };
const railWidth = 44;
const backlogShown = 20;
const populatedBasis = 220;
const emptyBasis = 150;
const releaseBasis = 250;
const compactBasis = 120;
const compactEmptyBasis = 96;
const narrowColumn = '84vw';

function healthStage(stage: StageName): Stage | undefined {
  if (stage === 'Backlog') return 'Ready';
  return loopStages.find(name => name === stage);
}

type CollapseChoices = Partial<Record<StageName, boolean>>;

function choicesFrom(display: BoardDisplay): CollapseChoices {
  const choices: CollapseChoices = {};
  for (const stage of allStages) {
    if (display.collapsed.includes(stage.toLowerCase())) choices[stage] = true;
    if (display.open.includes(stage.toLowerCase())) choices[stage] = false;
  }
  return choices;
}

function stagesChosen(choices: CollapseChoices, wanted: boolean) {
  return allStages.filter(name => choices[name] === wanted).map(name => name.toLowerCase());
}

function Chevron({ open }: { open: boolean }) {
  return <Box component="svg" viewBox="0 0 16 16" aria-hidden sx={{ width: 14, height: 14, flex: 'none', color: 'var(--muted)', transform: open ? 'none' : 'rotate(-90deg)', transition: 'transform 120ms' }}>
    <path d="M4 6l4 4 4-4" fill="none" stroke="currentColor" strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" />
  </Box>;
}

const countPill = { minWidth: 22, px: 0.5, borderRadius: 10, fontSize: '0.75rem', lineHeight: '20px', bgcolor: 'action.selected', textAlign: 'center', flex: 'none' } as const;
const toggleSx = { borderRadius: 'var(--radius-s)', '&:hover': { bgcolor: 'action.hover' }, '&.Mui-focusVisible': { outline: '2px solid var(--focus)', outlineOffset: 1 } } as const;

function ColumnsMenu({ customised, onExpandAll, onCollapseAll, onReset }: { customised: boolean; onExpandAll: () => void; onCollapseAll: () => void; onReset: () => void }) {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const choose = (action: () => void) => () => { setAnchor(null); action(); };
  return <>
    <Button size="small" data-key="columns-menu" aria-haspopup="menu" aria-expanded={!!anchor} onClick={event => setAnchor(event.currentTarget)} sx={{ flex: 'none' }}>Columns</Button>
    <Menu anchorEl={anchor} open={!!anchor} onClose={() => setAnchor(null)}>
      <MenuItem data-key="columns:expand" onClick={choose(onExpandAll)}>Expand all</MenuItem>
      <MenuItem data-key="columns:collapse" onClick={choose(onCollapseAll)}>Collapse all</MenuItem>
      <MenuItem data-key="columns:reset" disabled={!customised} onClick={choose(onReset)}>
        <ListItemText primary="Reset" secondary="Collapse empty stages and Done" />
      </MenuItem>
    </Menu>
  </>;
}

type Carry = { kind: 'release' | 'deploy'; id: string; title: string; ok: boolean; reason: string };

const notifyWhen = (on: NotifyTarget['on']) =>
  on?.includes('escalation') ? on.includes('new_cluster') ? 'a new cluster or tier escalation' : 'a tier escalation' : 'a new cluster';

function flowHealthMonitors(board: Board, workstream: string | undefined): Monitor[] {
  return (board.loops ?? []).filter(loop => loop.kind === 'flow_health' && !!workstream && loop.workstream === workstream).map((loop, index) => {
    const checks = loop.flow_health ?? [];
    const findings = checks.reduce((sum, check) => sum + check.findings.length, 0);
    return {
      id: `F${index}`, name: 'Flow health', watches: 'stopped loops, stage age and drop streaks in this workstream',
      cadence: 'every minute', lastRun: loop.last_run_at ? new Date(loop.last_run_at).toLocaleTimeString() : 'not run yet', findings,
      state: loop.state === 'failing' ? 'failing' : loop.state === 'stopped' || findings > 0 ? 'alerting' : 'healthy', stage: 'Flow',
      targets: (loop.notify_targets ?? []).map(target => `${target.notifier} → ${target.destination} on ${notifyWhen(target.on)}`),
      notifyError: loop.notifications?.failed ? loop.notifications.last_error : undefined,
      checks: checks.map(flowCheckLine),
    };
  });
}

function monitorsFromWatchers(board: Board, workstream: string | undefined): Monitor[] {
  return [...watcherMonitors(board, workstream), ...flowHealthMonitors(board, workstream)];
}

function watcherMonitors(board: Board, workstream: string | undefined): Monitor[] {
  return (board.loops ?? []).filter(loop => loop.watcher && !!workstream && loop.workstream === workstream).map((loop, index) => ({
    id: `L${index}`, name: loop.target ?? loop.name ?? 'watcher', watches: loop.summary ?? 'watcher',
    cadence: 'on its schedule', lastRun: loop.last_run_at ? new Date(loop.last_run_at).toLocaleTimeString() : 'not run yet', findings: 0,
    state: loop.state === 'failing' ? 'failing' : loop.state === 'stopped' ? 'alerting' : 'healthy', stage: 'Backlog',
    targets: (loop.notify_targets ?? []).map(target => `${target.notifier} → ${target.destination} on ${notifyWhen(target.on)}`),
    notifyError: loop.notifications?.failed ? loop.notifications.last_error : undefined,
  }));
}

const stageTone: Record<StageState, Tone | undefined> = { moving: 'info', queued: undefined, waiting: 'info', 'needs-person': 'warn', failed: 'danger', done: 'ok' };
const stageLabel: Record<StageState, string> = { moving: 'in progress', queued: 'queued', waiting: 'waiting', 'needs-person': 'needs a person', failed: 'failed', done: 'done' };
const phaseLabel = { textTransform: 'uppercase', letterSpacing: '0.08em', fontWeight: 700, color: 'var(--muted)', flex: 'none' } as const;
const chipSx = { height: 20, fontSize: '0.6875rem', flex: 'none' };

function StageStatusView({ status, compact, signoff }: { status: StageStatus; compact?: boolean; signoff?: boolean }) {
  const label = signoff && status.state === 'needs-person' ? 'waiting for sign-off' : stageLabel[status.state];
  const chip = <Chip size="small" data-tone={stageTone[status.state]} label={label} sx={chipSx} />;
  if (compact) return <Tooltip title={status.by ? `${status.line} · ${status.by}` : status.line}>{chip}</Tooltip>;
  return <Stack gap={0.25} data-stage-status={status.state} sx={{ minWidth: 0 }}>
    <Stack direction="row" gap={0.75} alignItems="center" flexWrap="wrap">
      {chip}
      {status.by && <Typography variant="caption" color="text.secondary">{status.by}</Typography>}
      {status.link && /^https?:\/\//i.test(status.link) && <Link href={status.link} target="_blank" rel="noreferrer" variant="caption">Open ↗</Link>}
    </Stack>
    <Typography variant="body2" sx={{ fontSize: '0.75rem', lineHeight: 1.35 }}>{status.line}</Typography>
  </Stack>;
}

function ReleaseTag({ release, onJump }: { release: PlannedRelease; onJump?: (id: string) => void }) {
  return <Chip size="small" variant="outlined" clickable={!!onJump} onClick={onJump && (() => onJump(release.id))} data-release-tag={release.id} label={`Release · ${release.name}`}
    sx={{ ...chipSx, maxWidth: '100%' }} />;
}

function Decorated({ children, footer, compact }: { children: ReactNode; footer: ReactNode; compact: boolean }) {
  return <Box data-decorated sx={{ border: '1px solid var(--border)', borderRadius: 'var(--radius-m)', overflow: 'hidden', bgcolor: 'background.paper',
    '& > article': { border: 0, borderRadius: 0 } }}>
    {children}
    <Stack direction={compact ? 'row' : 'column'} flexWrap="wrap" alignItems="flex-start" gap={compact ? 0.5 : 0.75}
      sx={{ px: compact ? 0.75 : 1.25, pb: compact ? 0.75 : 1.25, pt: 0.25 }}>{footer}</Stack>
  </Box>;
}

function MemberBar({ release }: { release: PlannedRelease }) {
  return <Box aria-hidden sx={{ display: 'grid', gridTemplateColumns: `repeat(${release.members.length}, 1fr)`, gap: 0.5 }}>
    {release.members.map(entry => <Box key={entry.id} sx={{ height: 6, borderRadius: 3, bgcolor: entry.deployed ? 'var(--ok)' : 'var(--border)' }} />)}
  </Box>;
}

function ReleaseCard({ release, selection, compact, onSignOff }: { release: PlannedRelease; selection: Selection; compact: boolean; onSignOff: () => void }) {
  const deployed = release.members.filter(entry => entry.deployed).length;
  const readiness = `${deployed} of ${release.members.length} deployed`;
  const borderColor = release.status.state === 'failed' ? 'var(--danger)' : undefined;
  if (compact) return <Card component="article" variant="outlined" data-release={release.id} data-release-state={release.status.state} sx={{ borderColor }}>
    <BoardLink selection={{ ...selection, item: release.members[0].itemId }} data-key={`compact-release:${release.id}`} aria-haspopup="dialog" underline="none" color="inherit"
      sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, p: 0.75 }}>
      <Typography variant="caption" color="text.secondary" noWrap>{readiness}</Typography>
      <Typography sx={{ fontSize: '0.75rem', fontWeight: 700, lineHeight: 1.3 }}>{release.name}</Typography>
      <MemberBar release={release} />
      <Box><StageStatusView status={release.status} signoff={!!release.signoff} compact /></Box>
    </BoardLink>
  </Card>;
  return <Card component="article" variant="outlined" data-release={release.id} data-release-state={release.status.state} sx={{ overflowWrap: 'anywhere', borderColor }}>
    <CardContent sx={{ p: 1.25, '&:last-child': { pb: 1.25 }, display: 'flex', flexDirection: 'column', gap: 0.75 }}>
      <Stack direction="row" justifyContent="space-between" gap={0.5}>
        <Typography variant="caption" color="text.secondary" noWrap>Planned in {release.plannedIn} · {release.owner}</Typography>
        <Typography variant="caption" color="text.secondary" sx={{ flex: 'none' }}>{readiness}</Typography>
      </Stack>
      <Typography component="h3" sx={{ fontSize: '0.8125rem', fontWeight: 700, lineHeight: 1.3 }}>{release.name}</Typography>
      <MemberBar release={release} />
      <Box component="ul" aria-label={`${release.name} members`} sx={{ m: 0, p: 0, listStyle: 'none', display: 'grid', gap: 0.25 }}>
        {release.members.map(entry => <Box component="li" key={entry.id} sx={{ fontSize: '0.75rem', display: 'flex', gap: 0.5, minWidth: 0 }}>
          <BoardLink selection={{ ...selection, item: entry.itemId }} data-key={`release:${release.id}:${entry.id}`} aria-haspopup="dialog" sx={{ flex: 'none' }}>{entry.ref}</BoardLink>
          <Box component="span" title={entry.title} sx={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{entry.title}</Box>
          <Box component="span" sx={{ flex: 'none', color: entry.deployed ? 'var(--ok)' : 'var(--muted)', fontWeight: entry.deployed ? 700 : 400 }}>{entry.deployed ? 'deployed' : entry.stage}</Box>
        </Box>)}
      </Box>
      {release.members.filter(entry => entry.joined).map(entry => <Typography key={entry.id} variant="caption" color="text.secondary">{entry.ref} {entry.joined}</Typography>)}
      <Typography variant="body2" sx={{ fontSize: '0.75rem' }}>
        <Box component="span" sx={{ color: 'var(--muted)' }}>Hypothesis, from {release.hypothesisFrom}: </Box>{release.hypothesis}
      </Typography>
      <StageStatusView status={release.status} signoff={!!release.signoff} />
      {release.signoff && <Button size="small" variant="outlined" sx={{ alignSelf: 'flex-start', minHeight: 0, py: 0.25, px: 0.75, fontSize: '0.75rem' }}
        onClick={onSignOff} data-key={`signoff:${release.id}`}>Sign off</Button>}
      <Typography variant="caption" color="text.secondary">Members finish when this release completes.</Typography>
    </CardContent>
  </Card>;
}

function signal(entry: Entry, lookup: Lookup): { label: string; tone: Tone } | undefined {
  if ('item_id' in entry) {
    const run = lookup.openRuns.get(entry.id);
    if (entry.stalled_at) return { label: 'stalled', tone: 'danger' };
    if (entry.pr?.checks_recorded && !entry.pr.checks_green) return { label: 'checks failed', tone: 'danger' };
    if (entry.status === 'flagged' || entry.hold_asks?.length) return { label: 'asks a person', tone: 'warn' };
    if (entry.rework) return { label: 'rework', tone: 'warn' };
    if (entry.merge_hold) return { label: 'merge held', tone: 'warn' };
    if (entry.auto_merge_hold) return { label: 'auto-merge soon', tone: 'info' };
    if (entry.merge_ask) return { label: 'merge ask', tone: 'warn' };
    if (entry.review_hold) return { label: 'threads open', tone: 'warn' };
    if (run) return { label: `${run.remote_url ? 'cloud' : 'local'} · ${run.runner_id}`, tone: 'info' };
    if (entry.pr && !entry.pr.checks_recorded) return { label: 'checks pending', tone: 'info' };
    if (entry.status === 'queued') return { label: entry.waits_on?.length ? 'waiting' : 'up next', tone: 'info' };
    return undefined;
  }
  const plan = lookup.openPlans.get(entry.id);
  if (entry.dependencies?.some(dependency => dependency.waiting)) return { label: 'blocked', tone: 'warn' };
  if (entry.proposal?.length) return { label: 'plan to approve', tone: 'warn' };
  if (plan) return { label: `planning · ${plan.runner_id}`, tone: 'info' };
  if (entry.assignment) return { label: entry.assignment.runner, tone: 'info' };
  if (entry.front) return { label: 'front of queue', tone: 'info' };
  return undefined;
}

function CompactCard({ entry, lookup, selection }: { entry: Entry; lookup: Lookup; selection: Selection }) {
  const item = 'item_id' in entry ? lookup.items.get(entry.item_id)! : entry;
  const tier = ['ready', 'shelved', 'planning'].includes(item.status) ? item.predicted_tier : item.confirmed_tier;
  const flag = signal(entry, lookup);
  return <Card component="article" variant="outlined" data-compact-card={entry.id} sx={{ overflowWrap: 'anywhere' }}>
    <BoardLink selection={{ ...selection, item: item.id }} data-key={`compact:${entry.id}`} aria-haspopup="dialog" underline="none" color="inherit"
      sx={{ display: 'flex', flexDirection: 'column', gap: 0.25, p: 0.75 }}>
      <Stack direction="row" justifyContent="space-between" gap={0.5}>
        <Typography variant="caption" color="text.secondary" noWrap>{'item_id' in entry ? entry.id : item.ref}</Typography>
        {tier && <Typography variant="caption" color="text.secondary" sx={{ flex: 'none' }}>T{tier}</Typography>}
      </Stack>
      <Typography sx={{ fontSize: '0.75rem', fontWeight: 700, lineHeight: 1.3, display: '-webkit-box', WebkitLineClamp: 2, WebkitBoxOrient: 'vertical', overflow: 'hidden' }}
        title={'item_id' in entry ? `${item.title} · ${entry.title}` : item.title}>{item.title}</Typography>
      {flag && <Chip size="small" data-tone={flag.tone} label={flag.label} sx={{ alignSelf: 'flex-start', maxWidth: '100%', height: 18, fontSize: '0.6875rem' }} />}
    </BoardLink>
  </Card>;
}

function DoneCard({ entry, item, selection, compact }: { entry: Finished; item: Item; selection: Selection; compact: boolean }) {
  return <Card component="article" variant="outlined" data-done-card={item.id} sx={{ overflowWrap: 'anywhere', opacity: entry.how === 'dropped' ? 0.7 : 1 }}>
    <BoardLink selection={{ ...selection, item: item.id }} data-key={`done-card:${item.id}`} aria-haspopup="dialog" underline="none" color="inherit"
      sx={{ display: 'flex', flexDirection: 'column', gap: 0.25, p: compact ? 0.75 : 1 }}>
      <Stack direction="row" justifyContent="space-between" gap={0.5}>
        <Typography variant="caption" color="text.secondary" noWrap>{item.ref}</Typography>
        <Typography variant="caption" color="text.secondary" sx={{ flex: 'none' }}><FinishedAt at={entry.at} /></Typography>
      </Stack>
      <Typography sx={{ fontSize: '0.75rem', fontWeight: 700, lineHeight: 1.3, display: '-webkit-box', WebkitLineClamp: 2, WebkitBoxOrient: 'vertical', overflow: 'hidden' }}
        title={item.title}>{item.title}</Typography>
      {!compact && <Typography variant="caption" sx={{ color: entry.how === 'dropped' ? 'var(--muted)' : 'var(--ok)' }}>{entry.line}</Typography>}
      {!compact && (entry.basis || entry.signedOffBy) && <Typography variant="caption" color="text.secondary">
        {entry.basis && <span data-basis={entry.basis}>{basisLabel[entry.basis]}</span>}
        {entry.basis && entry.signedOffBy && ' · '}
        {entry.signedOffBy && <span data-signed-off-by={entry.signedOffBy}>Signed off by {entry.signedOffBy}</span>}
      </Typography>}
    </BoardLink>
  </Card>;
}

function MonitorBadge({ monitors, stage, compact }: { monitors: Monitor[]; stage: StageName; compact?: boolean }) {
  const mine = monitors.filter(monitor => monitor.stage === stage);
  if (!mine.length) return null;
  const worst = mine.find(monitor => monitor.state === 'failing') ?? mine.find(monitor => monitor.state === 'alerting') ?? mine[0];
  const findings = mine.reduce((sum, monitor) => sum + monitor.findings, 0);
  return <Tooltip title={mine.map(monitor => `${monitor.name}: ${monitor.findings} findings, ${monitor.state}`).join('\n')} slotProps={{ tooltip: { sx: { whiteSpace: 'pre-line' } } }}>
    <Chip size="small" data-monitor-badge={stage.toLowerCase()} data-tone={monitorTone[worst.state]} label={compact ? `◉ ${mine.length}` : `${mine.length} watching${findings ? ` · ${findings}` : ''}`} aria-label={`${mine.length} monitors watching, ${findings} findings`}
      sx={{ height: 20, fontSize: '0.6875rem' }} />
  </Tooltip>;
}

const watcherSourcesDoc = 'https://github.com/playlist-tech/metronome/blob/main/docs/intake.md#watcher-sources';
const sectionTitle = { fontSize: '0.875rem', fontWeight: 700, mt: 0.5 } as const;

const monitorIdeas = [
  ['Error budget', 'Watches the error rate against its budget and adds an item when the budget burns down.'],
  ['Dependency drift', 'Finds outdated and vulnerable packages before they become an upgrade project.'],
  ['Flaky tests', 'Spots tests that failed and then passed on retry.'],
  ['Support inbox', 'Turns tagged customer reports into Backlog items.'],
  ['Release hypotheses', 'Checks the signals each release hypothesis names after it ships.'],
];

const monitorIsNot = [
  ['Not a replacement for your observability', 'it can notify through a notifier your team registers, and its findings wait in Backlog to be ranked.'],
  ['Not your tracker sync', 'mirroring a tracker\'s backlog is an intake source.'],
  ['Not a runner', 'dispatchers and runners do the work.'],
  ['Never past your limits', 'while Backlog is full, a new finding opens no item.'],
];

function MonitorSection({ title, name, children }: { title: string; name: string; children: ReactNode }) {
  return <Box component="section" data-monitors-section={name} aria-labelledby={`monitors-${name}`}>
    <Typography component="h3" id={`monitors-${name}`} sx={sectionTitle}>{title}</Typography>
    {children}
  </Box>;
}

function TermList({ entries }: { entries: string[][] }) {
  return <Box component="ul" sx={{ m: 0, mt: 0.5, pl: 2.5 }}>
    {entries.map(([term, line]) => <li key={term}><Typography variant="body2"><strong>{term}</strong>: {line}</Typography></li>)}
  </Box>;
}

function AddMonitor() {
  return <MonitorSection title="Add a monitor" name="add">
    <Typography variant="body2" sx={{ mt: 0.5 }}>
      An operator registers the check as a command that prints <code>{'{"findings":[…]}'}</code>. A workstream owner then adds it:
    </Typography>
    <Box component="pre" data-monitors-command sx={{ my: 1, p: 1, borderRadius: 'var(--radius-s)', bgcolor: theme => theme.palette.surface2, fontSize: '0.75rem', whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}>
      metronome source add WORKSTREAM NAME --command REGISTRY_NAME --every 15m --watch-component COMPONENT --watch-dedupe-key KEY --watch-owner OWNER
    </Box>
    <Typography variant="body2">
      Findings with the same dedupe key value join one Backlog item while each arrives within the watch window of the last, 24 hours by default.
      See <Link href={watcherSourcesDoc} target="_blank" rel="noreferrer" data-key="monitors-doc">watcher sources</Link>.
    </Typography>
  </MonitorSection>;
}

function MonitorsDialog({ open, monitors, onClose, onExited }: { open: boolean; monitors: Monitor[]; onClose: () => void; onExited: () => void }) {
  return <Dialog open={open} onClose={onClose} aria-labelledby="monitors-title" maxWidth="sm" fullWidth slotProps={{ transition: { onExited } }}>
    <DialogTitle id="monitors-title">Monitors</DialogTitle>
    <DialogContent data-monitors-dialog={monitors.length ? 'list' : 'empty'} sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }}>
      <Typography variant="body2" data-monitors-intro>
        A monitor keeps watching one part of your system and adds what it finds to Backlog, so problems are ranked alongside planned work.
      </Typography>
      {monitors.length > 0 ? <Stack component="ul" gap={1} sx={{ m: 0, p: 0, listStyle: 'none' }}>
        {monitors.map(monitor => <Paper component="li" key={monitor.id} variant="outlined" data-monitor={monitor.id} sx={{ p: 1, bgcolor: theme => theme.palette.surface2 }}>
          <Stack direction="row" justifyContent="space-between" alignItems="center" gap={1}>
            <Typography sx={{ fontSize: '0.8125rem', fontWeight: 700 }}>{monitor.name}</Typography>
            <Chip size="small" data-tone={monitorTone[monitor.state]} label={monitor.state} sx={{ height: 20, fontSize: '0.6875rem' }} />
          </Stack>
          <Typography variant="body2" color="text.secondary" sx={{ fontSize: '0.75rem' }}>Watches: {monitor.watches} · {monitor.cadence}</Typography>
          <Typography variant="body2" sx={{ fontSize: '0.75rem' }}>
            Last run {monitor.lastRun} · {monitor.findings} {monitor.findings === 1 ? 'finding' : 'findings'} {monitor.checks ? 'now' : 'in Backlog'}
          </Typography>
          {monitor.checks && <Box component="ul" data-monitor-checks={monitor.checks.length} sx={{ m: 0, pl: 2.5 }}>
            {monitor.checks.map(line => <Typography component="li" variant="body2" key={line} sx={{ fontSize: '0.75rem' }}>{line}</Typography>)}
          </Box>}
          <Typography variant="body2" color="text.secondary" data-monitor-targets={monitor.targets.length} sx={{ fontSize: '0.75rem' }}>
            Notifies: {monitor.targets.length ? monitor.targets.join('; ') : 'nobody'}
          </Typography>
          {monitor.notifyError && <Typography variant="body2" color="error" data-monitor-notify-error sx={{ fontSize: '0.75rem' }}>Last notifier failure: {monitor.notifyError}</Typography>}
        </Paper>)}
      </Stack> : <>
        <MonitorSection title="Ideas" name="ideas"><TermList entries={monitorIdeas} /></MonitorSection>
        <MonitorSection title="What a monitor is not" name="not"><TermList entries={monitorIsNot} /></MonitorSection>
      </>}
      <AddMonitor />
    </DialogContent>
    <DialogActions>
      <Button onClick={onClose} data-key="monitors-close">Close</Button>
    </DialogActions>
  </Dialog>;
}

function BoardToolbar({ narrow, compact, toggleCompact, monitors, synthetic, monitorsOpen, openMonitors, monitorsButton, actions }: {
  narrow: boolean; compact: boolean; toggleCompact: () => void; monitors: Monitor[]; synthetic: boolean; monitorsOpen: boolean; openMonitors: () => void;
  monitorsButton: RefObject<HTMLButtonElement | null>; actions?: ReactNode;
}) {
  const attention = monitors.filter(monitor => monitor.state !== 'healthy').length;
  const none = monitors.length === 0;
  return <Stack direction="row" alignItems="center" gap={1} flexWrap="wrap" data-board-toolbar sx={{ minWidth: 0 }}>
    {synthetic && <Tooltip title={`Every card is generated in the browser for layout review. Runner links point at ${syntheticHost}.`}>
      <Chip size="small" data-synthetic-label data-tone="warn" label="Synthetic data" sx={{ flex: 'none' }} />
    </Tooltip>}
    <Button size="small" ref={monitorsButton} onClick={openMonitors} aria-haspopup="dialog" aria-expanded={monitorsOpen} data-key="monitors-toggle" data-empty={none || undefined}
      sx={{ flex: 'none', ...(none ? { color: 'var(--muted)', border: '1px dashed var(--border)', py: 0, '&:hover': { borderStyle: 'dashed' } } : {}) }}>
      {none ? 'Monitors' : `Monitors ${monitors.length}${attention ? ` · ${attention} ${narrow ? 'alert' : 'need attention'}` : ''}`}
    </Button>
    {narrow ? <Box sx={{ flex: 1 }} /> : <Stack direction="row" gap={0.5} data-monitors sx={{ flex: '1 1 120px', minWidth: 0, overflow: 'hidden', maskImage: 'linear-gradient(to right, black 90%, transparent)' }}>
      {monitors.map(monitor => <Chip key={monitor.id} size="small" data-tone={monitorTone[monitor.state]} label={monitor.name} sx={{ flex: 'none' }} />)}
    </Stack>}
    {actions}
    {!narrow && <Button size="small" onClick={toggleCompact} aria-pressed={compact} data-key="density-toggle" sx={{ flex: 'none' }}>{compact ? 'Comfortable' : 'Compact'}</Button>}
  </Stack>;
}

function stagesOffFromURL(): StageName[] {
  return stagesOffFromSearch(window.location.search);
}

export function FullBoard({ board, full, lookup, selection, changes, framed, synthetic, revision, actions }: {
  board: Board; full: Board; lookup: Lookup; selection: Selection; changes?: Set<string>; framed?: boolean; synthetic?: SyntheticBoard; revision?: unknown; actions?: BoardActions;
}) {
  const narrow = useNarrow();
  const fill = !!synthetic;
  const shown = synthetic?.board ?? board;
  const [urlStagesOff, setStagesOff] = useState(stagesOffFromURL);
  const workstream = shown.workstreams.find(stream => stream.name === selection.workstream);
  const chosen = chosenStages(workstream);
  const loops = workstream ? workstreamLoops(board, workstream.name) : [];
  const stagesOff = chosen ? stagesOffFromList(chosen) : urlStagesOff;
  const [notice, setNotice] = useState<string>();
  const [noticeError, setNoticeError] = useState(false);
  const announce = (text: string, error = false) => { setNotice(text); setNoticeError(error); };
  const monitors = synthetic?.monitors ?? monitorsFromWatchers(board, selection.workstream);
  const displayKey = selection.workstream ?? '';
  const [initialDisplay] = useState(() => boardDisplay(displayKey));
  const [choices, setChoices] = useState(() => choicesFrom(initialDisplay));
  const [doneShown, setDoneShown] = useState(donePage);
  const finishedRead = useFinished(synthetic ? undefined : selection.workstream, selection.label, 'all', 'all', '', revision, actions);
  const [carrying, setCarrying] = useState<Carry>();
  const [confirming, setConfirming] = useState<Carry>();
  const [compactChosen, setCompactChosen] = useState(initialDisplay.compact);
  const compact = compactChosen && !narrow;
  const [monitorsOpen, setMonitorsOpen] = useState(false);
  const monitorsButton = useRef<HTMLButtonElement>(null);
  const toggleCompact = () => { saveBoardDisplay(displayKey, { compact: !compactChosen }); setCompactChosen(!compactChosen); };
  const [dragging, setDragging] = useState<string>();
  const [assigned, setAssigned] = useState<string>();
  const refineRunners = useRefineRunners(synthetic ? undefined : selection.workstream, !!assigned, revision, actions);
  const [releaseWanted, setReleaseWanted] = useState<string>();
  const scroller = useRef<HTMLDivElement>(null);
  const finishing = useRef(new Set<string>());
  useEffect(() => {
    if (!releaseWanted) return;
    scroller.current?.querySelector(`[data-release="${releaseWanted}"]`)?.scrollIntoView({ behavior: 'smooth', block: 'nearest', inline: 'nearest' });
    setReleaseWanted(undefined);
  }, [releaseWanted]);
  useEffect(() => {
    const restore = () => {
      const display = boardDisplay(displayKey);
      setStagesOff(stagesOffFromURL());
      setChoices(choicesFrom(display));
      setCompactChosen(display.compact);
    };
    const pickUp = (event: StorageEvent) => {
      if (!isBoardDisplayKey(event.key, displayKey)) return;
      const display = boardDisplay(displayKey);
      setChoices(choicesFrom(display));
      setCompactChosen(display.compact);
    };
    window.addEventListener('popstate', restore);
    window.addEventListener('storage', pickUp);
    return () => {
      window.removeEventListener('popstate', restore);
      window.removeEventListener('storage', pickUp);
    };
  }, [displayKey]);

  const releases = synthetic?.releases ?? board.releases ?? [];
  const itemReleaseOf: Record<string, string> = synthetic?.releaseOf ?? Object.fromEntries(releases.flatMap(release => release.members.map(entry => [entry.itemId, release.id])));
  const memberReleaseOf: Record<string, string> = synthetic?.releaseOf ?? Object.fromEntries(releases.flatMap(release => release.members.map(entry => [entry.id, release.id])));
  const releaseFor = (entry: Entry) => releaseById.get(('item_id' in entry ? memberReleaseOf[entry.id] ?? memberReleaseOf[entry.item_id] : itemReleaseOf[entry.id]) ?? '');
  const releaseById = new Map(releases.map(release => [release.id, release]));
  const deploys = synthetic?.deploys ?? deploysOf(shown);
  const deployStatus = new Map(deploys.map(deploy => [deploy.entry.id, deploy.status]));
  const deployOf = new Map(deploys.map(deploy => [deploy.entry.id, deploy]));
  const refOf = (entry: Entry) => 'item_id' in entry ? `${lookup.items.get(entry.item_id)?.ref ?? entry.item_id} · ${entry.title ?? entry.id}` : entry.ref;
  const releaseCarry = (release: PlannedRelease): Carry => {
    const base = { kind: 'release' as const, id: release.id, title: release.name };
    const { state } = release.status;
    if (state === 'needs-person' && release.signoff) return { ...base, ok: true, reason: `Drop to sign off ${release.name}` };
    return { ...base, ok: false, reason: state === 'moving' ? `${release.name} is still rolling out. The release runner finishes it; ending it early is a separate action on the release.`
      : state === 'failed' ? `The ${release.name} rollout failed. Fix forward or roll back first.`
      : `${release.name} starts when every member is deployed.` };
  };
  const deployCarry = (entry: Entry, status: StageStatus): Carry => {
    const ref = refOf(entry);
    const base = { kind: 'deploy' as const, id: entry.id, title: ref };
    const release = releaseFor(entry);
    if (release) return { ...base, ok: false, reason: `${ref} finishes with ${release.name}, not on its own.` };
    if (status.state === 'needs-person') return synthetic || actions ? { ...base, ok: true, reason: `Drop to record that ${ref} is deployed` }
      : { ...base, ok: false, reason: `Sign in to record that ${ref} is deployed, or record it by hand with metronome deploy record.` };
    return { ...base, ok: false, reason: status.state === 'moving' ? `CI/CD is still deploying ${ref}. It finishes when the pipeline reports.`
      : status.state === 'failed' ? `The deploy of ${ref} failed. Retry or fix forward first.` : `${ref} is waiting to deploy.` };
  };
  const carrier = (carry: Carry, key: string, child: ReactNode) => <Box key={key} draggable={!narrow} data-draggable-finish={carry.id}
    onDragStart={() => setCarrying(carry)} onDragEnd={() => setCarrying(undefined)} sx={{ cursor: narrow ? undefined : 'grab' }}>{child}</Box>;
  const releaseShown = !stagesOff.includes('Release');
  const jumpToRelease = (id: string) => {
    if (isCollapsed('Release')) setCollapsedFor(['Release'], false);
    setReleaseWanted(id);
  };
  const render = (entry: Entry, index: number) => {
    const key = `${entry.id}:${index}`;
    const card = compact ? <CompactCard key={key} {...{ entry, lookup, selection }} /> :
      <ItemCard key={key} {...{ lookup, selection, changes }} {...('item_id' in entry ? { item: lookup.items.get(entry.item_id)!, slice: entry } : { item: entry })} />;
    const release = releaseFor(entry);
    const status = deployStatus.get(entry.id);
    if (!release && !status) return card;
    return <Decorated key={key} compact={compact} footer={<>
      {status && <StageStatusView status={status} compact={compact} />}
      {release ? <ReleaseTag release={release} onJump={releaseShown ? jumpToRelease : undefined} /> : status && !compact && <Typography variant="caption" color="text.secondary">Finishes when deployed</Typography>}
      {(synthetic || actions) && status?.state === 'needs-person' && !release && !compact && <Button size="small" variant="outlined" data-key={`mark-deployed:${entry.id}`} onClick={() => setConfirming(deployCarry(entry, status))}
        sx={{ minHeight: 0, py: 0.25, px: 0.75, fontSize: '0.75rem' }}>Mark deployed</Button>}
    </>}>{card}</Decorated>;
  };
  const shelved = shown.items.filter(item => item.status === 'shelved');
  const ready = shown.items.filter(item => item.status === 'ready').sort((a, b) => Number(!!b.front) - Number(!!a.front) || a.rank - b.rank);
  const backlogCard = (item: Item, index: number) => <Box key={item.id} draggable data-draggable-backlog={item.id} onDragStart={() => setDragging(item.id)} onDragEnd={() => setDragging(undefined)}
    sx={{ cursor: 'grab' }}>{render(item, index)}</Box>;
  const disclosure = (key: string, title: string, children: ReactNode) => <Accordion key={key} disableGutters elevation={0} data-key={key} slotProps={{ transition: { unmountOnExit: true } }}
    sx={{ bgcolor: 'transparent', border: '1px dashed var(--border)', borderRadius: 'var(--radius-m)', '&::before': { display: 'none' } }}>
    <AccordionSummary sx={{ minHeight: 40, fontSize: '0.8125rem', color: 'var(--muted)' }}>{title}</AccordionSummary>
    <AccordionDetails sx={{ pt: 0 }}><Stack spacing={compact ? 0.75 : 1}>{children}</Stack></AccordionDetails>
  </Accordion>;
  const testShown = !stagesOff.includes('Test');
  const slicesIn = (column: ReturnType<typeof sliceColumn>) => shown.slices.filter(slice => sliceColumn(slice, testShown) === column);
  const releaseItems = shown.items.filter(item => item.holds_release && item.status !== 'executing' || item.release_wait?.kind === 'slice' || item.release_wait?.kind === 'waiting');
  const releaseCards: ReactNode[] = [...releases.map(release => carrier(releaseCarry(release), release.id,
    <ReleaseCard {...{ release, selection, compact }} onSignOff={() => setConfirming(releaseCarry(release))} />)),
    ...(synthetic ? [] : releaseItems.map(render))];
  const deployEntries: Entry[] = [...deploys.map(deploy => deploy.entry), ...(synthetic ? [] : shown.items.filter(item => item.status === 'awaiting_release' && !item.holds_release))];
  const needsAttention = (entries: Entry[]) => entries.filter(entry => ['warn', 'danger'].includes(signal(entry, lookup)?.tone ?? '')).length;
  const statusAttention = (states: StageState[]) => states.filter(state => state === 'needs-person' || state === 'failed').length;
  const finished = synthetic ? synthetic.finished.filter(entry => lookup.items.has(entry.itemId)) : finishedRead.entries;
  const finishedTotal = synthetic ? finished.length : finishedRead.matching;
  const finishedItem = (id: string) => lookup.items.get(id) ?? finishedRead.items.get(id)!;
  const attention: Partial<Record<StageName, number>> = {
    Refine: needsAttention(shown.items.filter(item => item.status === 'refining')),
    Plan: needsAttention(shown.items.filter(item => item.status === 'planning')),
    Execute: needsAttention(shown.slices.filter(slice => ['execute', 'up-next'].includes(sliceColumn(slice) ?? ''))),
    Test: needsAttention(slicesIn('test')),
    Review: needsAttention(slicesIn('review')),
    Deploy: statusAttention(deploys.map(deploy => deploy.status.state)),
    Release: statusAttention(releases.map(release => release.status.state)),
  };
  const columns: Record<StageName, { cards: ReactNode[]; empty: string; count?: number }> = {
    Backlog: { cards: ready.slice(0, backlogShown).map(backlogCard), count: ready.length, empty: 'Nothing waiting. Monitors and intake land new work here.' },
    Refine: { cards: shown.items.filter(item => item.status === 'refining').map(render), empty: 'Nothing being refined. Drag a Backlog card here and choose who refines it.' },
    Plan: { cards: shown.items.filter(item => item.status === 'planning').map(render), empty: 'Nothing in Plan.' },
    Execute: { cards: shown.slices.filter(slice => ['execute', 'up-next'].includes(sliceColumn(slice) ?? '') ).map(render), empty: 'No slices running.' },
    Test: { cards: slicesIn('test').map(render), empty: 'Nothing waiting for a blind check.' },
    Review: { cards: slicesIn('review').map(render), empty: 'Nothing in review.' },
    Deploy: { cards: deployEntries.map((entry, index) => { const deploy = deployOf.get(entry.id); return deploy ? carrier(deployCarry(entry, deploy.status), entry.id, render(entry, index)) : render(entry, index); }), empty: 'Nothing merged and waiting to deploy.' },
    Release: { cards: releaseCards, empty: 'No planned releases. Refine or Plan can plan one; until an item joins a release, it finishes at Deploy.' },
    Done: { cards: finished.slice(0, doneShown).map(entry => <DoneCard key={entry.itemId} entry={entry} item={finishedItem(entry.itemId)} selection={selection} compact={compact} />),
      empty: 'Nothing finished in the last 30 days.', count: finishedTotal },
  };
  const count = (stage: StageName) => columns[stage].count ?? columns[stage].cards.length;
  const unfilteredCount = (stage: StageName) => {
    const itemsIn = (status: string) => full.items.filter(item => item.status === status).length;
    const slicesIn = (column: ReturnType<typeof sliceColumn>) => full.slices.filter(slice => sliceColumn(slice, testShown) === column).length;
    switch (stage) {
      case 'Backlog': return itemsIn('ready');
      case 'Refine': return itemsIn('refining');
      case 'Plan': return itemsIn('planning');
      case 'Execute': return full.slices.filter(slice => ['execute', 'up-next'].includes(sliceColumn(slice) ?? '')).length;
      case 'Test': return slicesIn('test');
      case 'Review': return slicesIn('review');
      case 'Deploy': return deploysOf(full).length + full.items.filter(item => item.status === 'awaiting_release' && !item.holds_release).length;
      case 'Release': return full.items.filter(item => item.holds_release && item.status !== 'executing' || item.release_wait?.kind === 'slice' || item.release_wait?.kind === 'waiting').length;
      default: return 0;
    }
  };
  const collapsedByDefault = (stage: StageName) => stage === 'Done' || count(stage) === 0;
  const isCollapsed = (stage: StageName) => !narrow && (choices[stage] ?? collapsedByDefault(stage));
  const applyChoices = (next: CollapseChoices) => {
    setChoices(next);
    saveBoardDisplay(displayKey, { columns: { collapsed: stagesChosen(next, true), open: stagesChosen(next, false) } });
  };
  const setCollapsedFor = (stages: StageName[], value: boolean) => {
    const next = { ...choices };
    for (const stage of stages) {
      if (value === collapsedByDefault(stage)) delete next[stage];
      else next[stage] = value;
    }
    applyChoices(next);
  };
  const visible = (stage: StageName) => !stagesOff.includes(stage);
  const weight = (stage: StageName) => isCollapsed(stage) ? 0 : 1 + Math.min(columns[stage].cards.length, 8) * 0.35;

  const jump = (stage: StageName) => scroller.current?.querySelector(`[data-stage="${stage.toLowerCase()}"]`)?.scrollIntoView({ behavior: 'smooth', inline: 'start', block: 'nearest' });
  const dropState = (stage: StageName): 'ok' | 'refused' | undefined =>
    stage === 'Refine' && dragging ? 'ok' : stage === 'Done' && carrying ? (carrying.ok ? 'ok' : 'refused') : undefined;
  const dropHint = (stage: StageName) => stage === 'Refine' ? 'Drop, then choose a cloud or local runner' : carrying?.ok ? carrying.reason : `Can't finish here. ${carrying?.reason ?? ''}`;
  const dropProps = (stage: StageName) => {
    if (dropState(stage) !== 'ok') return {};
    return {
      onDragOver: (event: DragEvent) => event.preventDefault(),
      onDrop: () => {
        setNotice(undefined);
        if (stage === 'Refine') { setAssigned(dragging); setDragging(undefined); }
        else { setConfirming(carrying); setCarrying(undefined); }
      },
    };
  };
  const dropBorder = (stage: StageName, idle: string) => ({ ok: '2px dashed var(--focus)', refused: '2px dashed var(--muted)', none: idle })[dropState(stage) ?? 'none'];

  function column(stage: StageName) {
    const { cards, empty } = columns[stage];
    const total = count(stage);
    const needs = attention[stage] ?? 0;
    if (isCollapsed(stage)) {
      return <Paper key={stage} component="button" type="button" data-stage={stage.toLowerCase()} data-collapsed data-drop={dropState(stage)} aria-expanded={false} elevation={0}
        title={dropState(stage) ? dropHint(stage) : undefined}
        aria-label={`${stage}: ${total}${needs ? `, ${needs} need attention` : ''}. Expand`} onClick={() => setCollapsedFor([stage], false)} {...dropProps(stage)}
        sx={{ flex: `0 0 ${railWidth}px`, width: railWidth, cursor: 'pointer', bgcolor: theme => theme.palette.surface2, color: 'inherit', font: 'inherit',
          border: dropBorder(stage, '1px dashed var(--border)'), display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'flex-start', py: 1.25, gap: 1,
          '&:hover': { borderColor: 'var(--focus)' } }}>
        <Chevron open={false} />
        <Box component="span" sx={countPill}>{total}</Box>
        {needs > 0 && <Box component="span" data-attention title={`${needs} need attention`}
          sx={{ minWidth: 22, px: 0.5, borderRadius: 10, fontSize: '0.75rem', lineHeight: '20px', textAlign: 'center', bgcolor: 'var(--warn-bg)', color: 'var(--warn)' }}>!{needs}</Box>}
        <Typography component="span" sx={{ writingMode: 'vertical-rl', fontSize: '0.875rem', fontWeight: 700 }}>{stage}</Typography>
      </Paper>;
    }
    const dropTarget = dropState(stage);
    const populated = cards.length > 0;
    const health = healthStage(stage);
    const healthShown = !!health && stageLoops(loops, health).length > 0;
    const capacityShown = hasCapacity(workstream, stage);
    const monitorShown = monitors.some(monitor => monitor.stage === stage);
    const doneMore = stage === 'Done' && finishedTotal > doneShown;
    const basis = compact ? (populated ? compactBasis : compactEmptyBasis) : !populated ? emptyBasis : stage === 'Release' && releases.length > 0 ? releaseBasis : populatedBasis;
    return <Paper key={stage} data-stage={stage.toLowerCase()} data-drop={dropTarget} role="group" aria-label={`${stage}: ${total}`} elevation={0}
      {...dropProps(stage)}
      sx={{ flex: `${weight(stage)} 1 ${narrow ? narrowColumn : `${basis}px`}`, minWidth: narrow ? narrowColumn : basis,
        scrollSnapAlign: 'start', containerType: 'inline-size', contain: 'inline-size', p: compact ? 0.75 : 1.25, bgcolor: theme => theme.palette.surface2, display: 'flex', flexDirection: 'column', minHeight: 0, overflow: 'hidden',
        border: dropBorder(stage, '1px solid var(--border)') }}>
      <Box data-stage-header pb={1} sx={{ borderBottom: '1px solid var(--border)' }}>
        <Stack direction="row" alignItems="center" gap={0.5} sx={{ minWidth: 0 }}>
          <Typography component="h2" variant="h6" sx={{ flex: '1 1 auto', minWidth: 0, display: 'flex', fontSize: '0.875rem', fontWeight: 700 }}>
            {narrow ? <Stack direction="row" alignItems="center" gap={0.5} sx={{ minWidth: 0 }}>
              <Box component="span" sx={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{stage}</Box>
              <Box component="span" sx={countPill}>{total}</Box>
            </Stack> : <ButtonBase data-key={`collapse-${stage.toLowerCase()}`} aria-expanded title={`Collapse ${stage}`} onClick={() => setCollapsedFor([stage], true)}
              sx={{ ...toggleSx, gap: 0.5, minWidth: 0, maxWidth: '100%', px: 0.25, py: 0.25, ml: -0.25, font: 'inherit', justifyContent: 'flex-start' }}>
              <Chevron open />
              <Box component="span" sx={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{stage}</Box>
              <Box component="span" sx={{ ...countPill, fontWeight: 400 }}>{total}</Box>
            </ButtonBase>}
          </Typography>
          {stage === 'Done' && <BoardLink selection={{ ...selection, view: 'done', item: undefined }} data-key="done-all" variant="caption" sx={{ flex: 'none' }}>See all</BoardLink>}
        </Stack>
        {(capacityShown || healthShown || monitorShown) && <Stack direction="row" alignItems="center" gap={0.5} flexWrap="wrap" sx={{ mt: 0.75 }}>
          {health && healthShown && <StageHealthDot stage={health} label={stage} loops={loops} />}
          {workstream && capacityShown && <CapacityChip stream={workstream} stage={stage} />}
          {monitorShown && <MonitorBadge monitors={monitors} stage={stage} compact={compact} />}
        </Stack>}
      </Box>
      {workstream && stage === 'Execute' && hasCapacity(workstream, 'Review') && stageFull(workstream, 'Review') && <Typography data-execute-warning variant="body2" mt={1} sx={{ color: 'var(--warn)' }}>
        {workstream.limits.review === 0 ? 'Not claiming: Review has no capacity (limit 0).' : `Not claiming: Review is full (${capacity(workstream, 'Review')}). New work starts when a PR is approved.`}
      </Typography>}
      {workstream && (stage === 'Execute' || stage === 'Review') && <SlotHolders stage={stage === 'Execute' ? 'execute' : 'review'}
        full={synthetic ? shown : full} board={shown} used={workstream.usage[stage === 'Execute' ? 'execute' : 'review']} {...{ lookup, selection, testShown }} />}
      {dropTarget && <Typography variant="body2" data-drop-hint sx={{ mt: 1, color: dropTarget === 'ok' ? 'var(--focus)' : 'var(--muted)' }}>{dropHint(stage)}</Typography>}
      <Box sx={{ flex: 1, minHeight: 0, overflowY: 'auto', pr: 0.5, mr: -0.5, mt: compact ? 0.75 : 1.25, scrollbarWidth: 'thin' }}>
        <Stack spacing={compact ? 0.75 : 1}>{populated ? cards : <Typography data-empty={stage.toLowerCase()} color="text.secondary" variant="body2">
          {!synthetic && unfilteredCount(stage) > 0 ? `No matching cards in ${stage}` : (health && loopEmptyStage(health, loops, stage)) ?? empty}</Typography>}
          {doneMore && <Button size="small" variant="outlined" data-key="done-more-column" onClick={() => { setDoneShown(doneShown + donePage); finishedRead.more(doneShown + donePage); }}>
            Show {Math.min(donePage, finishedTotal - doneShown)} more</Button>}
          {stage === 'Backlog' && ready.length > backlogShown && disclosure(`backlog:${selection.workstream}`, `${ready.length - backlogShown} more in Backlog`,
            ready.slice(backlogShown).map((item, index) => backlogCard(item, backlogShown + index)))}
          {stage === 'Backlog' && shelved.length > 0 && disclosure(`shelved:${selection.workstream}`, `${shelved.length} shelved`, shelved.map(render))}
          {stage === 'Done' && populated && !doneMore && <BoardLink selection={{ ...selection, view: 'done', item: undefined }} data-key="done-all-footer" variant="body2">Search all done items</BoardLink>}
        </Stack>
      </Box>
    </Paper>;
  }

  return <Stack sx={{ flex: framed ? 1 : undefined, minHeight: 0 }} gap={1}>
    <BoardToolbar narrow={narrow} compact={compact} toggleCompact={toggleCompact} monitors={monitors} synthetic={fill} monitorsOpen={monitorsOpen} openMonitors={() => setMonitorsOpen(true)} monitorsButton={monitorsButton}
      actions={!narrow && <ColumnsMenu customised={Object.keys(choices).length > 0} onReset={() => applyChoices({})}
        onExpandAll={() => setCollapsedFor(allStages.filter(visible), false)} onCollapseAll={() => setCollapsedFor(allStages.filter(visible), true)} />} />
    <FinishDialog key={confirming?.id ?? 'none'} carry={confirming} release={confirming?.kind === 'release' ? releaseById.get(confirming.id) : undefined}
      deploy={confirming?.kind === 'deploy' ? deployOf.get(confirming.id) : undefined} onClose={() => setConfirming(undefined)}
      onConfirm={(carry, note) => { setConfirming(undefined); if (synthetic) announce(carry.kind === 'release'
        ? `Prototype: you would sign off ${carry.title}${note ? ` with the note "${note}"` : ''}, and it and its items would move to Done. Nothing changed.`
        : `Prototype: ${carry.title} would be recorded as deployed by you${note ? ` (${note})` : ''} and move to Done. Nothing changed.`);
      else void finishCarry(carry, note, actions, announce, finishing.current); }} />
    <MonitorsDialog open={monitorsOpen} monitors={monitors} onClose={() => setMonitorsOpen(false)} onExited={() => monitorsButton.current?.focus()} />
    {synthetic ? <RunnerPicker item={assigned ? lookup.items.get(assigned) : undefined} runners={{ state: 'read', runners: synthetic.runners }}
      onClose={() => setAssigned(undefined)}
      onPick={(item, runner) => { setAssigned(undefined); announce(runner
        ? `Prototype: ${item.ref} would be assigned to ${runner.name} (${runner.where}) and move to Refine. Nothing changed.`
        : `Prototype: ${item.ref} would move to Refine for the first free refine runner to claim. Nothing changed.`); }} />
      : <ActionScope workstream actions={actions} toast={text => announce(text)} statusAtEnd>
        <RefineChoice item={assigned ? lookup.items.get(assigned) : undefined} runners={refineRunners}
          onClose={() => setAssigned(undefined)} onUnavailable={item => announce(`Sign in to choose who refines ${item.ref}. Nothing changed.`)} />
      </ActionScope>}
    {notice && <Typography variant="body2" role="status" data-finish-error={noticeError || undefined} sx={{ color: noticeError ? 'error.main' : 'var(--focus)' }}>{notice}</Typography>}
    {stagesOff.length > 0 && <Typography variant="body2" color="text.secondary" data-stages-off>
      This workstream's preset turns off {stagesOff.join(', ')}.
    </Typography>}
    {narrow && <Stack direction="row" gap={0.75} data-stage-nav sx={{ position: 'sticky', top: 0, zIndex: 2, overflowX: 'auto', py: 0.5, bgcolor: 'var(--bg, transparent)' }}>
      {(Object.keys(columns) as StageName[]).filter(visible).map(stage => <Chip key={stage} clickable size="small" label={`${stage} ${count(stage)}`} onClick={() => jump(stage)} />)}
    </Stack>}
    <Box ref={scroller} id="columns" sx={{ display: 'flex', gap: 1.5, overflowX: 'auto', flex: 1, minHeight: framed ? 0 : 420, pb: framed ? 0 : 2,
      scrollSnapType: narrow ? 'x mandatory' : undefined, ...(framed ? undefined : { alignItems: 'stretch' }) }}>
      {phaseStages.map(phase => {
        const stages = phase.stages.filter(visible);
        if (stages.length === 0) return null;
        const grow = stages.reduce((sum, stage) => sum + weight(stage), 0);
        return <Stack key={phase.name} data-phase={phase.name.toLowerCase()} gap={0.75} sx={{ flex: grow ? `${grow} 1 auto` : '0 0 auto', minHeight: 0, minWidth: 'min-content' }}>
          <Stack direction="row" alignItems="center" flexWrap="wrap" gap={1} sx={{ position: 'sticky', left: 0, width: 'fit-content', maxWidth: '100%', px: 0.5 }}>
            {narrow ? <Typography variant="caption" sx={phaseLabel}>{phase.name}</Typography> : (() => {
              const open = stages.some(stage => !isCollapsed(stage));
              return <ButtonBase data-key={`phase:${phase.name.toLowerCase()}`} aria-expanded={open} title={`${open ? 'Collapse' : 'Expand'} ${phase.name}`}
                onClick={() => setCollapsedFor(stages, open)} sx={{ ...toggleSx, gap: 0.5, px: 0.5, py: 0.25, ml: -0.5 }}>
                <Chevron open={open} />
                <Typography component="span" variant="caption" sx={phaseLabel}>{phase.name}</Typography>
                <Typography component="span" variant="caption" sx={{ color: 'var(--muted)' }}>{stages.reduce((sum, stage) => sum + count(stage), 0)}</Typography>
              </ButtonBase>;
            })()}
          </Stack>
          <Stack direction="row" gap={1} sx={{ flex: 1, minHeight: 0 }}>{stages.map(column)}</Stack>
        </Stack>;
      })}
    </Box>
  </Stack>;
}

async function finishCarry(carry: Carry, note: string, actions: BoardActions | undefined, announce: (text: string, error?: boolean) => void, finishing: Set<string>) {
  const what = carry.kind === 'release' ? `sign off ${carry.title}` : `record that ${carry.title} is deployed`;
  if (!actions) return announce(`Sign in to ${what}. Nothing changed.`, true);
  const link = carry.kind === 'deploy' && /^https?:\/\/\S+$/.test(note);
  const body = !note ? {} : link ? { link: note } : { note };
  const path = carry.kind === 'release' ? `/v1/releases/${carry.id}/signoff` : `/v1/items/${carry.id}/deploy-done`;
  // One post per carry at a time, and none again once it succeeded: a repeat would carry a new request ID and be refused as a conflict.
  const key = `${carry.kind}:${carry.id}`;
  if (finishing.has(key)) return;
  finishing.add(key);
  let done = false;
  try {
    const response = await postAction(path, JSON.stringify(body), requestID(), new AbortController().signal);
    if (response.ok) {
      announce(carry.kind === 'release' ? `Signed off ${carry.title}. It and its items moved to Done.` : `Recorded that ${carry.title} is deployed. It moved to Done.`);
      done = true;
      actions.refresh();
      return;
    }
    announce(`Could not ${what}: ${await responseMessage(response, `the server refused (${response.status})`)}. Nothing changed.`, true);
    if (response.status === 401) actions.expired();
    if (response.status === 403) await actions.checkSession();
  } catch {
    announce(`Could not confirm whether the board could ${what}. Check the card before trying again.`, true);
  } finally {
    if (!done) finishing.delete(key);
  }
}

function FinishDialog({ carry, release, deploy, onClose, onConfirm }: {
  carry?: Carry; release?: PlannedRelease; deploy?: { entry: Entry; status: StageStatus }; onClose: () => void; onConfirm: (carry: Carry, note: string) => void;
}) {
  const [note, setNote] = useState('');
  return <Dialog open={!!carry} onClose={onClose} aria-labelledby="finish-title" maxWidth="sm" fullWidth>
    <DialogTitle id="finish-title">{release ? `Sign off ${release.name}?` : `Record that ${carry?.title} is deployed?`}</DialogTitle>
    <DialogContent sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }}>
      {release && <>
        <Typography variant="body2">It completes, and these items move to Done with it:</Typography>
        <Box component="ul" sx={{ m: 0, pl: 2.5 }}>{release.members.map(entry => <li key={entry.id}><Typography variant="body2">{entry.ref} · {entry.title}</Typography></li>)}</Box>
        <Typography variant="body2"><Box component="span" sx={{ color: 'var(--muted)' }}>Hypothesis: </Box>{release.hypothesis}</Typography>
        <Typography variant="body2"><Box component="span" sx={{ color: 'var(--muted)' }}>Latest: </Box>{release.status.line}</Typography>
      </>}
      {deploy && <>
        <Typography variant="body2">{deploy.status.line}</Typography>
        <Typography variant="body2">It is in no release, so it moves to Done once recorded.</Typography>
      </>}
      <TextField label={release ? 'Note (optional)' : 'Deploy link or note (optional)'} value={note} onChange={event => setNote(event.target.value)} multiline minRows={2} fullWidth />
      <Typography variant="body2" color="text.secondary">This is recorded with your name and cannot be undone.</Typography>
    </DialogContent>
    <DialogActions>
      <Button onClick={onClose}>Cancel</Button>
      <Button variant="contained" data-key="finish-confirm" onClick={() => carry && onConfirm(carry, note.trim())}>{release ? 'Sign off' : 'Mark deployed'}</Button>
    </DialogActions>
  </Dialog>;
}

function RefineChoice({ item, runners, onClose, onUnavailable }: {
  item?: Item; runners: RefineRunnersRead; onClose: () => void; onUnavailable: (item: Item) => void;
}) {
  const scope = useActionScope();
  const choose = (chosen: Item, runner?: RefineRunner) => {
    onClose();
    if (!scope) return onUnavailable(chosen);
    const body = JSON.stringify({ workstream: chosen.workstream, item_id: chosen.id, ...(runner ? { runner: runner.name } : { unassign: true }) });
    scope.submit({ name: 'refine-start', path: '/v1/refine/starts', body,
      success: runner ? `${chosen.ref} is assigned to ${runner.name} and moved to Refine.` : `${chosen.ref} moved to Refine for the first free refine runner.` });
  };
  return <RunnerPicker item={item} runners={runners} onClose={onClose} onPick={choose} />;
}

function RunnerPicker({ item, runners, onClose, onPick }: {
  item?: Item; runners: RefineRunnersRead; onClose: () => void; onPick: (item: Item, runner?: RefineRunner) => void;
}) {
  const group = (listed: RefineRunner[], where: RefineRunner['where'], heading: string) => {
    const shown = listed.filter(runner => runner.where === where);
    return shown.length > 0 && <>
      <ListSubheader disableSticky>{heading}</ListSubheader>
      {shown.map(runner => <ListItemButton key={runner.name} data-key={`runner:${runner.name}`} onClick={() => item && onPick(item, runner)}>
        <ListItemText primary={runner.name} secondary={runner.note} />
      </ListItemButton>)}
    </>;
  };
  return <Dialog open={!!item} onClose={onClose} aria-labelledby="runner-picker-title" maxWidth="xs" fullWidth>
    <DialogTitle id="runner-picker-title">Who refines {item?.ref}?</DialogTitle>
    <DialogContent sx={{ px: 0 }}>
      {runners.state === 'read' ? <List dense>
        <ListItemButton data-key="runner:any" onClick={() => item && onPick(item)}>
          <ListItemText primary="First free refine runner" secondary="Leave it unassigned; any refine dispatcher can claim it" />
        </ListItemButton>
        {group(runners.runners, 'cloud', 'Cloud')}
        {group(runners.runners, 'local', 'Your runners')}
      </List> : <Typography variant="body2" data-runners={runners.state} sx={{ px: 3, py: 1, color: runners.state === 'failed' ? 'error.main' : undefined }}>
        {runners.state === 'failed' ? 'Could not read the runners for this workstream, so none can be chosen. Close and reopen this dialog to try again.' : 'Reading the runners for this workstream…'}
      </Typography>}
      <Typography variant="body2" color="text.secondary" sx={{ px: 3, pt: 1 }}>
        Other people's runners are not listed. To have someone else refine it, hand it off to them.
      </Typography>
    </DialogContent>
    <DialogActions><Button onClick={onClose}>Cancel</Button></DialogActions>
  </Dialog>;
}
