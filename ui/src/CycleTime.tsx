import { Box, Stack, Typography } from '@mui/material';
import type { CycleSplit, CycleTime, CycleTimeMedians, WorkstreamCycleTimes } from './api';
import { useNow } from './clock';
import { duration } from './derive';

const phaseText: Record<string, string> = {
  waiting_on_ci: 'waiting on CI',
  rework_run: 'fixing failed checks (rework run)',
  rerun: 'fixing failed checks (rerun)',
  fixing_review_feedback: 'fixing review feedback',
  fixing_base_conflicts: 'fixing base conflicts',
  waiting_for_reviewer: 'waiting for a reviewer',
  waiting_for_merge: 'waiting for merge',
  unread: 'check report incomplete',
  held: 'held',
  waiting: 'waiting',
};

export function cyclePhaseLabel(phase: string) {
  return phaseText[phase] ?? phase.replaceAll('_', ' ');
}

type Part = { key: string; label: string; seconds: (split: CycleSplit) => number; sub?: boolean };

export const cycleParts: Part[] = [
  { key: 'waiting_on_ci', label: 'Waiting on CI', seconds: split => split.waiting_on_ci_seconds },
  { key: 'fixing_failed_checks', label: 'Fixing failed checks', seconds: split => split.fixing_failed_checks.seconds },
  { key: 'rework_runs', label: 'Rework runs', seconds: split => split.fixing_failed_checks.rework_runs_seconds, sub: true },
  { key: 'reruns', label: 'Reruns', seconds: split => split.fixing_failed_checks.reruns_seconds, sub: true },
  { key: 'fixing_review_feedback', label: 'Fixing review feedback', seconds: split => split.fixing_review_feedback_seconds },
  { key: 'fixing_base_conflicts', label: 'Fixing base conflicts', seconds: split => split.fixing_base_conflicts_seconds },
  { key: 'waiting_for_reviewer', label: 'Waiting for a reviewer', seconds: split => split.waiting_for_reviewer_seconds },
  { key: 'waiting_for_merge', label: 'Waiting for merge', seconds: split => split.waiting_for_merge_seconds },
  { key: 'other', label: 'Other', seconds: split => split.other_seconds },
];

export function exclusionText(excluded: NonNullable<CycleTime['excluded']>) {
  return excluded.reason === 'missing' ? `${excluded.event} was never recorded` :
    excluded.reason === 'unreadable' ? `${excluded.event} could not be read` : `${excluded.reason} ${excluded.event}`;
}

function PartList({ split, marker }: { split: CycleSplit; marker: string }) {
  return <Box component="dl" sx={{ m: 0, display: 'grid', gridTemplateColumns: 'auto auto', columnGap: 1, rowGap: 0, fontSize: '0.75rem',
    fontVariantNumeric: 'tabular-nums', '& dt': { color: 'var(--muted)' }, '& dt.sub': { pl: 1.5 }, '& dd': { m: 0, textAlign: 'right', color: 'var(--text)' } }}>
    {cycleParts.map(part => <Box key={part.key} sx={{ display: 'contents' }} {...{ [marker]: part.key }}>
      <dt className={part.sub ? 'sub' : undefined}>{part.label}</dt>
      <dd>{duration(part.seconds(split))}</dd>
    </Box>)}
  </Box>;
}

export function CycleTimeView({ id, cycle }: { id: string; cycle?: CycleTime }) {
  const now = useNow();
  if (!cycle) return null;
  const caption = { variant: 'body2' as const, color: 'text.secondary' };
  if (cycle.excluded) return <Typography {...caption} data-cycle-time="excluded" data-cycle-slice={id}>
    PR cycle time excluded: <span data-cycle-reason={cycle.excluded.reason}>{exclusionText(cycle.excluded)}</span>
  </Typography>;
  if (cycle.incomplete_read) return <Typography {...caption} data-cycle-time="incomplete" data-cycle-slice={id}>
    PR cycle time incomplete: <span data-cycle-reason="unreadable">the check report could not be read</span>
  </Typography>;
  if (cycle.split) return <Stack gap={0.25} data-cycle-time="merged" data-cycle-slice={id}>
    <Typography {...caption}>PR cycle time <Box component="span" data-cycle-total sx={{ color: 'var(--text)', fontWeight: 600 }}>{duration(cycle.split.total_seconds)}</Box>, open to merge</Typography>
    <PartList split={cycle.split} marker="data-cycle-part" />
    {cycle.counts && <Typography {...caption} data-cycle-counts>
      {cycle.counts.review_rounds} review {cycle.counts.review_rounds === 1 ? 'round' : 'rounds'} · {cycle.counts.base_conflicts} base {cycle.counts.base_conflicts === 1 ? 'conflict' : 'conflicts'}
    </Typography>}
  </Stack>;
  if (cycle.phase && cycle.opened_at) return <Typography {...caption} data-cycle-time="open" data-cycle-slice={id}>
    PR open <Box component="span" data-cycle-elapsed sx={{ color: 'var(--text)', fontWeight: 600 }}>{duration((now - Date.parse(cycle.opened_at)) / 1000)}</Box> so far
    {' · '}<span data-cycle-phase={cycle.phase}>{cyclePhaseLabel(cycle.phase)}</span>
  </Typography>;
  return null;
}

function excludedText(entry: WorkstreamCycleTimes) {
  const by = [...Object.entries(entry.counts.missing ?? {}).map(([event, count]) => `${count} missing ${event}`),
    ...Object.entries(entry.counts.unreadable ?? {}).map(([event, count]) => `${count} unreadable ${event}`)];
  return `${entry.counts.excluded} excluded${by.length ? ` (${by.join(', ')})` : ''}`;
}

function Medians({ medians }: { medians: CycleTimeMedians }) {
  return <>
    <Typography variant="body2">Total <Box component="span" data-cycle-median-total sx={{ fontWeight: 700 }}>{duration(medians.total_seconds)}</Box></Typography>
    <PartList split={medians} marker="data-cycle-median-part" />
    <Typography variant="body2" color="text.secondary">
      <span data-cycle-median-count="review_rounds">{medians.review_rounds}</span> review {medians.review_rounds === 1 ? 'round' : 'rounds'}
      {' · '}<span data-cycle-median-count="base_conflicts">{medians.base_conflicts}</span> base {medians.base_conflicts === 1 ? 'conflict' : 'conflicts'}
    </Typography>
  </>;
}

export function CycleMedians({ entry }: { entry: WorkstreamCycleTimes }) {
  const measured = entry.counts.measured;
  return <Stack gap={0.5} data-cycle-medians={entry.workstream} sx={{ flex: '1 1 240px', minWidth: 0 }}>
    <Typography variant="body2" fontWeight={700} className="mono">{entry.workstream}</Typography>
    {measured > 0 && entry.medians ? <>
      <Typography variant="body2" color="text.secondary" data-cycle-covered={measured}>
        Median over {measured} merged {measured === 1 ? 'PR' : 'PRs'}{entry.counts.excluded ? ` · ${excludedText(entry)}` : ''}
      </Typography>
      <Medians medians={entry.medians} />
    </> : <Typography variant="body2" color="text.secondary" data-cycle-medians-empty>
      No merged PR measured yet{entry.counts.excluded ? ` · ${excludedText(entry)}` : ''}
    </Typography>}
  </Stack>;
}
