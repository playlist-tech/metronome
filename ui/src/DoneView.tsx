import { Box, Button, Chip, Paper, Stack, Table, TableBody, TableCell, TableHead, TableRow, TextField, ToggleButton, ToggleButtonGroup, Typography } from '@mui/material';
import { useState } from 'react';
import { RelativeTime } from './Columns';
import type { Lookup } from './derive';
import type { Selection } from './route';
import { BoardLink } from './Rail';
import { basisLabel, useFinished } from './finished';
import type { SessionChecks } from './session';
import type { FinishBasis, Finished, SyntheticBoard } from './syntheticBoard';

export const donePage = 20;

const day = 86_400_000;

export function Finished({ at }: { at: string }) {
  const when = new Date(at);
  if (Date.now() - when.getTime() < day) return <RelativeTime at={at} />;
  return <time dateTime={at} title={when.toLocaleString()}>{when.toLocaleDateString(undefined, { month: 'short', day: 'numeric' })}</time>;
}

type HowFilter = 'all' | Finished['how'];

const howFilters: { value: HowFilter; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'merged', label: 'Merged' },
  { value: 'deployed', label: 'Deployed' },
  { value: 'released', label: 'Released' },
  { value: 'dropped', label: 'Dropped' },
];

type BasisFilter = 'all' | FinishBasis;

const basisFilters: { value: BasisFilter; label: string }[] = [
  { value: 'all', label: 'Any basis' },
  ...(['merged-only', 'confirmed-by-person', 'verified-by-runner'] as const).map(value => ({ value, label: basisLabel[value] })),
];

export function DoneView({ synthetic, lookup, selection, revision, session }: { synthetic?: SyntheticBoard; lookup: Lookup; selection: Selection; revision?: unknown; session?: SessionChecks }) {
  const [query, setQuery] = useState('');
  const [how, setHow] = useState<HowFilter>('all');
  const [basis, setBasis] = useState<BasisFilter>('all');
  const [shown, setShown] = useState(donePage);
  const read = useFinished(synthetic ? undefined : selection.workstream, selection.label, how, basis, query.trim(), revision, session);
  const needle = query.trim().toLowerCase();
  const loaded = synthetic ? synthetic.finished.filter(entry => {
    const item = lookup.items.get(entry.itemId);
    return item && (how === 'all' || entry.how === how) && (basis === 'all' || entry.basis === basis) && (!needle || `${item.ref} ${item.title} ${item.owner} ${entry.line} ${entry.signedOffBy ?? ''}`.toLowerCase().includes(needle));
  }) : read.entries;
  const matching = synthetic ? loaded.length : read.matching;
  const total = synthetic ? synthetic.finished.length : read.total;
  const itemOf = (id: string) => lookup.items.get(id) ?? read.items.get(id)!;
  const page = loaded.slice(0, shown);
  const restart = () => setShown(donePage);
  return <Stack gap={1.5} sx={{ pb: 1 }} data-done-view>
    <Stack direction="row" alignItems="baseline" gap={1.5} flexWrap="wrap">
      <Typography component="h2" variant="h6">Done</Typography>
      <Typography variant="body2" color="text.secondary">{total} finished in the last 30 days</Typography>
      <Box sx={{ flex: 1 }} />
      <BoardLink selection={{ ...selection, view: undefined, item: undefined }} data-key="done-back">Back to the board</BoardLink>
    </Stack>
    <Stack direction="row" gap={1.5} flexWrap="wrap" alignItems="center">
      <TextField size="small" label="Search done items" value={query} onChange={event => { setQuery(event.target.value); restart(); }} sx={{ minWidth: 260 }} />
      <ToggleButtonGroup size="small" exclusive value={how} aria-label="How it finished"
        onChange={(_, value: HowFilter | null) => { if (value) { setHow(value); restart(); } }}>
        {howFilters.map(filter => <ToggleButton key={filter.value} value={filter.value} data-key={`done-filter:${filter.value}`}>{filter.label}</ToggleButton>)}
      </ToggleButtonGroup>
      <ToggleButtonGroup size="small" exclusive value={basis} aria-label="What Done rests on"
        onChange={(_, value: BasisFilter | null) => { if (value) { setBasis(value); restart(); } }}>
        {basisFilters.map(filter => <ToggleButton key={filter.value} value={filter.value} data-key={`done-basis:${filter.value}`}>{filter.label}</ToggleButton>)}
      </ToggleButtonGroup>
    </Stack>
    <Paper variant="outlined" sx={{ overflowX: 'auto' }}>
      <Table size="small" aria-label="Done items">
        <TableHead><TableRow>
          <TableCell sx={{ width: 110 }}>Finished</TableCell>
          <TableCell>Item</TableCell>
          <TableCell>How it finished</TableCell>
          <TableCell sx={{ width: 170 }}>Done rests on</TableCell>
          <TableCell sx={{ width: 130 }}>Signed off by</TableCell>
          <TableCell sx={{ width: 110 }}>Owner</TableCell>
        </TableRow></TableHead>
        <TableBody>
          {page.map(entry => {
            const item = itemOf(entry.itemId);
            return <TableRow key={entry.itemId} data-done-row={item.id} sx={{ opacity: entry.how === 'dropped' ? 0.7 : 1 }}>
              <TableCell sx={{ whiteSpace: 'nowrap' }}><Finished at={entry.at} /></TableCell>
              <TableCell>
                <BoardLink selection={{ ...selection, item: item.id }} data-key={`done:${item.id}`} aria-haspopup="dialog">{item.ref}</BoardLink>{' '}{item.title}
              </TableCell>
              <TableCell>
                <Stack direction="row" gap={1} alignItems="center">
                  <Chip size="small" data-tone={entry.how === 'dropped' ? undefined : 'ok'} label={entry.how} sx={{ height: 20, fontSize: '0.6875rem', flex: 'none' }} />
                  <Typography variant="body2">{entry.line}</Typography>
                </Stack>
              </TableCell>
              <TableCell>{entry.basis && <Chip size="small" variant="outlined" data-basis={entry.basis} label={basisLabel[entry.basis]} sx={{ height: 20, fontSize: '0.6875rem' }} />}</TableCell>
              <TableCell data-signed-off-by={entry.signedOffBy}>{entry.signedOffBy}</TableCell>
              <TableCell>{item.owner}</TableCell>
            </TableRow>;
          })}
          {page.length === 0 && <TableRow><TableCell colSpan={6}><Typography color="text.secondary" variant="body2">No done items match.</Typography></TableCell></TableRow>}
        </TableBody>
      </Table>
    </Paper>
    <Stack direction="row" alignItems="center" gap={1.5}>
      <Typography variant="body2" color="text.secondary" role="status">Showing {page.length} of {matching}</Typography>
      {matching > page.length && <Button size="small" variant="outlined" onClick={() => { setShown(shown + donePage); read.more(shown + donePage); }} data-key="done-more">Load {Math.min(donePage, matching - page.length)} more</Button>}
    </Stack>
  </Stack>;
}
