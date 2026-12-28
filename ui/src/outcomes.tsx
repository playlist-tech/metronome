import { Box, Typography } from '@mui/material';
import type { DecisionOutcome, OutcomeLink } from './api';

const decisionKinds: Record<string, string> = {
  plan_approval: 'Plan approval', amend_approval: 'Amend approval', plan_answers: 'Plan answers', release_signoff: 'Release sign-off',
};

const outcomeKinds: Record<OutcomeLink['kind'], string> = {
  reopened: 'Reopened', reversed: 'Reversed', rolled_back: 'Rolled back', reverted: 'Reverted', fixed_forward: 'Fixed forward',
};

export const noRecordedOutcome = 'no recorded outcome';

export function decisionKindText(kind: string) {
  return decisionKinds[kind] ?? kind.replaceAll('_', ' ');
}

export function outcomeLinkText(link: OutcomeLink) {
  const kind = outcomeKinds[link.kind] ?? link.kind.replaceAll('_', ' ');
  if (link.source !== 'hand') return `${kind} · host-set`;
  return `${kind} · hand-recorded${link.by ? ` by ${link.by}` : ''}${link.reason ? `: ${link.reason}` : ''}`;
}

export function decisionOutcomeText(outcome: DecisionOutcome) {
  const { ask_id, revision, resolution_seq } = outcome.decision;
  return `${decisionKindText(outcome.kind)} · ask ${ask_id} · revision ${revision} · resolution ${resolution_seq}: ${outcome.links?.length ? 'outcome recorded' : noRecordedOutcome}`;
}

export function decisionStage(outcome: DecisionOutcome) {
  return outcome.kind === 'release_signoff' ? 'Release' : 'Plan';
}

export function DecisionOutcomeList({ outcomes }: { outcomes: DecisionOutcome[] }) {
  return <Box component="ul" data-decision-outcomes sx={{ m: 0, pl: 2.25, display: 'flex', flexDirection: 'column', gap: 0.5 }}>
    {outcomes.map(outcome => {
      const { ask_id, revision, resolution_seq } = outcome.decision;
      return <li key={`${ask_id}:${revision}:${resolution_seq}`} data-decision-outcome={`${ask_id}:${revision}:${resolution_seq}`} data-outcome={outcome.links?.length ? 'recorded' : 'none'}>
        <Typography variant="body2">{decisionOutcomeText(outcome)}</Typography>
        {!!outcome.links?.length && <Box component="ul" sx={{ m: 0, pl: 2.25 }}>
          {outcome.links.map((link, index) => <Typography component="li" variant="body2" key={index} data-outcome-link={link.kind} data-outcome-source={link.source}
            sx={{ whiteSpace: 'pre-wrap' }}>{outcomeLinkText(link)}</Typography>)}
        </Box>}
      </li>;
    })}
  </Box>;
}
