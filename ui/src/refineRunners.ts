import { useEffect, useRef, useState } from 'react';
import { reportDenied, type SessionChecks } from './session';
import type { RefineRunner } from './syntheticBoard';

export type RefineRunnersRead = { state: 'loading' } | { state: 'failed' } | { state: 'read'; runners: RefineRunner[] };

type Settled = { workstream: string; revision: unknown; read: RefineRunnersRead };

export function useRefineRunners(workstream: string | undefined, open: boolean, revision: unknown, session?: SessionChecks): RefineRunnersRead {
  const [settled, setSettled] = useState<Settled>();
  const sessionChecks = useRef(session);
  sessionChecks.current = session;
  useEffect(() => {
    setSettled(undefined);
    if (!workstream || !open) return;
    const controller = new AbortController();
    const settle = (read: RefineRunnersRead) => { if (!controller.signal.aborted) setSettled({ workstream, revision, read }); };
    fetch(`/v1/board/refine-runners?${new URLSearchParams({ workstream })}`, { cache: 'no-store', signal: controller.signal })
      .then(async response => {
        if (!response.ok) {
          if (!controller.signal.aborted) reportDenied(response.status, sessionChecks.current);
          return settle({ state: 'failed' });
        }
        const runners: unknown = await response.json();
        settle(Array.isArray(runners) ? { state: 'read', runners } : { state: 'failed' });
      })
      .catch(() => settle({ state: 'failed' }));
    return () => controller.abort();
  }, [workstream, open, revision]);
  return settled && settled.workstream === workstream && settled.revision === revision ? settled.read : { state: 'loading' };
}
