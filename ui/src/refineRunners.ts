import { useEffect, useRef, useState } from 'react';
import { reportDenied, type SessionChecks } from './session';
import type { RefineRunner } from './syntheticBoard';

export function useRefineRunners(workstream: string | undefined, open: boolean, revision: unknown, session?: SessionChecks): RefineRunner[] {
  const [read, setRead] = useState<{ workstream?: string; runners: RefineRunner[] }>({ runners: [] });
  const sessionChecks = useRef(session);
  sessionChecks.current = session;
  useEffect(() => {
    if (!workstream || !open) return;
    const controller = new AbortController();
    fetch(`/v1/board/refine-runners?${new URLSearchParams({ workstream })}`, { cache: 'no-store', signal: controller.signal })
      .then(response => {
        if (response.ok) return response.json();
        if (!controller.signal.aborted) reportDenied(response.status, sessionChecks.current);
        return [];
      })
      .then((runners: RefineRunner[]) => setRead({ workstream, runners: Array.isArray(runners) ? runners : [] }))
      .catch(() => {});
    return () => controller.abort();
  }, [workstream, open, revision]);
  return read.workstream === workstream ? read.runners : [];
}
