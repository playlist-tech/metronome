import { Alert, Box, Chip, CircularProgress, Stack, Typography } from '@mui/material';
import { useMemo } from 'react';
import type { Item } from './api';
import { PRLink } from './Columns';
import { duration, stageDescriptions, type Lookup } from './derive';
import { eventPlacement, eventSentence } from './events';
import { useHistory } from './history';
import { journeySteps } from './journey';
import { DecisionOutcomeList, decisionStage } from './outcomes';

const dotColor = { done: 'var(--ok)', active: 'var(--focus)', pending: 'var(--border)', skipped: 'var(--muted)' } as const;

export function Journey({ item, lookup, refreshKey }: { item: Item; lookup: Lookup; refreshKey: unknown }) {
  const { events, loading, error, truncated } = useHistory(refreshKey);
  const mine = useMemo(() => events.filter(event => eventPlacement(event, lookup).item?.id === item.id || event.data?.items?.includes(item.id)), [events, lookup, item.id]);
  const now = Date.now();
  const slices = (lookup.itemSlices.get(item.id) ?? []).filter(slice => slice.status !== 'dropped');
  const stream = lookup.workstreams.get(item.workstream);
  const search = new URLSearchParams(window.location.search).get('workstream') === item.workstream ? window.location.search : '';
  const steps = journeySteps(item, mine, lookup.itemSlices.get(item.id) ?? [], stream, search);
  const outcomeStage = (stage: string) => steps.some(step => step.stage === stage) ? stage : steps.at(-1)?.stage;
  const stageOutcomes = (stage: string) => (item.decision_outcomes ?? []).filter(outcome => outcomeStage(decisionStage(outcome)) === stage);
  const decision = mine.filter(event => event.type === 'refine_decided' && event.data?.decision?.outcome).at(-1)?.data?.decision?.outcome;
  if (error && !events.length) return <Alert severity="warning">{error}</Alert>;
  const truncatedNote = truncated && <Alert severity="warning" sx={{ mb: 1.5 }}>The event history is longer than this view reads, so recent events may be missing.</Alert>;
  return <Box component="ol" aria-label="Item journey" sx={{ m: 0, p: 0, listStyle: 'none' }}>
    {truncatedNote}
    {loading && !events.length && <Stack direction="row" gap={1} alignItems="center" mb={1.5}>
      <CircularProgress size={16} aria-label="Loading history" /><Typography variant="body2" color="text.secondary">Reading the event history</Typography>
    </Stack>}
    {steps.map((step, index) => {
      const startedAt = step.start;
      const endedAt = step.end ?? (step.state === 'active' ? now : undefined);
      const inPhase = startedAt === undefined ? [] : mine.filter(event => {
        const at = Date.parse(event.at);
        return at >= startedAt && (step.end === undefined || at < step.end);
      });
      const shown = inPhase.filter(event => eventSentence(event, lookup) && !['item_updated', 'publisher_advanced'].includes(event.type) && !event.type.includes('renew'));
      const last = index === steps.length - 1;
      return <Box component="li" key={step.stage} data-journey-phase={step.stage.toLowerCase()} data-state={step.state} sx={{ display: 'flex', gap: 2 }}>
        <Stack alignItems="center" sx={{ width: 14, flex: 'none' }}>
          <Box component="span" aria-hidden="true" sx={{
            width: 12, height: 12, borderRadius: '50%', mt: 0.5, flex: 'none', boxSizing: 'border-box',
            bgcolor: step.state === 'done' || step.state === 'active' ? dotColor[step.state] : step.state === 'stopped' ? 'var(--warn)' : 'transparent',
            border: step.state === 'pending' ? '2px solid var(--border)' : step.state === 'skipped' ? '2px dashed var(--muted)' : step.state === 'active' ? '3px solid var(--accent)' : 0,
          }} />
          {!last && <Box component="span" aria-hidden="true" sx={{ width: 2, flex: 1, minHeight: 20, bgcolor: 'var(--border)', mt: 0.5 }} />}
        </Stack>
        <Box sx={{ pb: 2.5, flex: 1, minWidth: 0 }}>
          <Stack direction="row" alignItems="center" justifyContent="space-between" gap={1.5} flexWrap="wrap">
            <Stack direction="row" alignItems="center" gap={1}>
              <Typography component="h3" sx={{ fontSize: '0.9375rem', fontWeight: 700 }}>{step.stage}</Typography>
              <Chip size="small" data-tone={step.state === 'done' ? 'ok' : step.state === 'active' ? 'info' : step.state === 'stopped' ? 'warn' : undefined}
                label={step.state === 'skipped' ? 'skipped' : step.state === 'pending' ? 'not yet' : step.state} />
            </Stack>
            {startedAt !== undefined && <Typography variant="caption" color="text.secondary">
              {new Date(startedAt).toLocaleString()}{endedAt !== undefined && step.stage !== 'Done' && ` · ${duration((endedAt - startedAt) / 1000)}${step.state === 'active' ? ' so far' : ''}`}
            </Typography>}
          </Stack>
          {step.state === 'pending' || step.state === 'skipped' ? <Typography variant="body2" color="text.secondary">
            {step.state === 'skipped' ? step.skippedBy ? `Skipped by the workstream rule: ${step.skippedBy}.` : 'No events recorded for this stage.' : stageDescriptions[step.stage]}
          </Typography> : <>
            <Typography variant="body2" color="text.secondary" sx={{ mb: 0.5 }}>{stageDescriptions[step.stage]}</Typography>
            {step.stage === 'Refine' && decision && <Typography variant="body2">Refine decision: {decision}.</Typography>}
            {step.stage === 'Plan' && (item.auto_approval ? <Typography variant="body2">Approved by the plan gate at tier {item.auto_approval.tier}.</Typography> :
              item.plan_approved_by && <Typography variant="body2">Approved by {item.plan_approved_by}.</Typography>)}
            {step.stage === 'Review' && slices.filter(slice => slice.pr).map(slice => <Typography key={slice.id} variant="body2">
              {slice.id} · <PRLink pr={slice.pr!} /> · {slice.pr!.checks_recorded ? slice.pr!.checks_green ? 'checks passed' : 'checks failed' : 'checks not recorded'}
              {slice.pr!.approved_by && ` · approved by ${slice.pr!.approved_by}`}
            </Typography>)}
            {step.stage === 'Release' && item.last_release && <Typography variant="body2">
              {item.last_release.outcome}{item.last_release.summary && `: ${item.last_release.summary}`}{item.last_release.evidence && ` · ${item.last_release.evidence}`}
            </Typography>}
            {shown.length > 0 && <Box component="ul" sx={{ m: 0, pl: 2.25, mt: 0.5, display: 'flex', flexDirection: 'column', gap: 0.25 }}>
              {shown.slice(0, 5).map(event => <Typography component="li" variant="body2" key={event.id} sx={{ color: 'var(--text)' }}>
                {eventSentence(event, lookup)}
              </Typography>)}
              {shown.length > 5 && <Typography component="li" variant="body2" color="text.secondary" sx={{ listStyle: 'none', ml: -2.25 }}>
                {shown.length - 5} more events in the Activity tab
              </Typography>}
            </Box>}
          </>}
          {stageOutcomes(step.stage).length > 0 && <Box data-journey-decisions sx={{ mt: 0.5 }}><DecisionOutcomeList outcomes={stageOutcomes(step.stage)} /></Box>}
        </Box>
      </Box>;
    })}
  </Box>;
}
