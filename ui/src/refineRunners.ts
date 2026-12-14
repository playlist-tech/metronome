import { useEffect, useState } from 'react';
import type { RefineRunner } from './syntheticBoard';

export function useRefineRunners(workstream: string | undefined, open: boolean, revision: unknown): RefineRunner[] {
  const [read, setRead] = useState<{ workstream?: string; runners: RefineRunner[] }>({ runners: [] });
  useEffect(() => {
    if (!workstream || !open) return;
    const controller = new AbortController();
    fetch(`/v1/board/refine-runners?${new URLSearchParams({ workstream })}`, { cache: 'no-store', signal: controller.signal })
      .then(response => response.ok ? response.json() : [])
      .then((runners: RefineRunner[]) => setRead({ workstream, runners: Array.isArray(runners) ? runners : [] }))
      .catch(() => {});
    return () => controller.abort();
  }, [workstream, open, revision]);
  return read.workstream === workstream ? read.runners : [];
}
