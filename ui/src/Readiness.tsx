import { Box, Button, Dialog, DialogActions, DialogContent, DialogTitle, IconButton, Stack, Typography } from '@mui/material';
import { useId, useState } from 'react';
import type { Readiness, ReadinessActor, ReadinessCase, ReadinessCount, Workstream } from './api';
import { RelativeTime } from './Columns';

const kinds: Record<ReadinessCase['kind'], string> = {
  no_runner: 'no runner', submitted_no_pr: 'submitted with no PR', no_release_path: 'no release path',
  release_evidence_missing: 'release evidence missing',
};

const roles: Record<ReadinessActor['role'], string> = {
  item_owner: 'item owner', approver: 'approver', workstream_owner: 'workstream owner', operator: 'operator', runner: 'runner',
};

export function readinessActor(actor: ReadinessActor) {
  const role = roles[actor.role] ?? actor.role.replaceAll('_', ' ');
  return actor.name ? `${role} ${actor.name}` : `any ${role}`;
}

export function readinessText(c: ReadinessCase) {
  const kind = kinds[c.kind] ?? c.kind.replaceAll('_', ' ');
  if (c.status === 'deferred') {
    return c.wait ? `Deferred (${kind}) by ${c.wait.by} until ${c.wait.revisit_at.slice(0, 10)}: ${c.wait.reason}` : `Deferred (${kind})`;
  }
  const lead = c.status === 'manual' ? 'Manual release' : `No next actor: ${kind}`;
  const behind = c.behind > 0 ? ` · ${c.behind} waiting behind it` : '';
  return `${lead}${behind} · can act: ${c.who_can_act.map(readinessActor).join(', ')} · recovery: ${c.recovery}`;
}

export function ReadinessLine({ readiness }: { readiness?: ReadinessCase }) {
  if (!readiness) return null;
  return <Typography variant="body2" className="readiness" data-readiness={readiness.kind} data-readiness-status={readiness.status}
    sx={{ color: readiness.status === 'problem' ? 'var(--warn)' : 'text.secondary' }}>{readinessText(readiness)}</Typography>;
}

const plural = (count: number, noun: string) => `${count} ${count === 1 ? noun : `${noun}s`}`;

export function readinessCountText(count: ReadinessCount) {
  return [`${plural(count.problems, 'card')} with no next actor`, count.deferred && `${count.deferred} deferred`,
    count.manual && `${count.manual} manual`].filter(Boolean).join(' · ');
}

export function ReadinessSummary({ workstream }: { workstream: Workstream }) {
  const [open, setOpen] = useState(false);
  const report = workstream.readiness;
  if (!report) return null;
  const text = readinessCountText(report);
  return <>
    <Button data-readiness-count={workstream.name} data-problems={report.problems} variant="outlined" size="small" aria-haspopup="dialog"
      aria-label={`Readiness report: ${text}`} onClick={() => setOpen(true)}
      sx={{ textTransform: 'none', borderRadius: '999px', gap: 1, bgcolor: 'var(--surface)',
        color: report.problems ? 'var(--warn)' : 'var(--text)', borderColor: report.problems ? 'var(--warn)' : 'var(--border)' }}>
      <span data-readiness-text>{text}</span>
      <span aria-hidden="true">▾</span>
    </Button>
    <ReadinessDialog report={report} open={open} onClose={() => setOpen(false)} />
  </>;
}

function ReadinessDialog({ report, open, onClose }: { report: Readiness; open: boolean; onClose: () => void }) {
  const title = useId();
  return <Dialog open={open} onClose={onClose} aria-labelledby={title} data-dialog="readiness" fullWidth maxWidth="md">
    <Stack direction="row" alignItems="center" justifyContent="space-between" pr={1}>
      <DialogTitle id={title}>Readiness of <span className="mono">{report.workstream}</span></DialogTitle>
      <IconButton aria-label="Close" onClick={onClose}><span aria-hidden="true">×</span></IconButton>
    </Stack>
    <DialogContent>
      <Typography variant="body2" color="text.secondary" data-readiness-report-count>{readinessCountText(report)}</Typography>
      {report.cases.length ? <Stack component="ul" spacing={1.5} sx={{ listStyle: 'none', m: 0, p: 0, mt: 1.5 }}>
        {report.cases.map(c => <Box component="li" key={`${c.kind}:${c.slice_id || c.item_id}`} data-readiness-case={c.slice_id || c.item_id}
          sx={{ borderTop: '1px solid var(--border)', pt: 1 }}>
          <Typography variant="subtitle2">{[c.ref, c.slice_id || c.item_id].filter(Boolean).join(' · ')}</Typography>
          {c.summary && <Typography variant="body2">{c.summary}</Typography>}
          {c.since && <Typography variant="body2" color="text.secondary">In this state since <RelativeTime at={c.since} /></Typography>}
          <Typography variant="body2" color="text.secondary">{readinessText(c)}</Typography>
          <Typography variant="body2" color="text.secondary">
            {c.alert.covered ? 'Flow health alerts on it' : 'No flow health alert covers it'}
          </Typography>
        </Box>)}
      </Stack> : <Typography variant="body2" mt={1.5}>Every card has a next actor.</Typography>}
    </DialogContent>
    <DialogActions><Button data-key="readiness-done" onClick={onClose}>Done</Button></DialogActions>
  </Dialog>;
}
