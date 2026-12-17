import { useEffect, useRef, useState } from 'react';
import type { Item } from './api';
import { reportDenied, type SessionChecks } from './session';
import type { FinishBasis, Finished } from './syntheticBoard';

export type FinishedHow = Finished['how'];

export const basisLabel: Record<FinishBasis, string> = {
  'merged-only': 'Merged only',
  'confirmed-by-person': 'Confirmed by a person',
  'verified-by-runner': 'Verified by a runner',
};

type FinishedEntry = {
  item: Item; at: string; how: FinishedHow; basis?: FinishBasis; by?: string;
  released?: { run?: string; signed_off_by?: string };
  dropped?: { by?: string; reason?: string };
};

type FinishedPage = { finished?: FinishedEntry[]; total: number; matching: number; next?: string };

export type FinishedRead = { entries: Finished[]; items: Map<string, Item>; total: number; matching: number; more: (wanted: number) => void };

function line(entry: FinishedEntry) {
  if (entry.how === 'dropped') return [`Dropped${entry.dropped?.by ? ` by ${entry.dropped.by}` : ''}`, entry.dropped?.reason].filter(Boolean).join(' · ');
  if (entry.how === 'released') return entry.released?.run ? `Released with ${entry.released.run}` : 'Released';
  if (entry.how === 'merged') return 'Merged';
  return 'Deployed';
}

type State = { key: string; entries: FinishedEntry[]; total: number; matching: number; next?: string };

const pageSize = 20;
const searchDelay = 250;

export function useFinished(workstream: string | undefined, label: string | undefined, how: 'all' | FinishedHow, basis: 'all' | FinishBasis, query: string, revision: unknown, session?: SessionChecks): FinishedRead {
  const key = workstream === undefined ? '' : JSON.stringify([workstream, label, how, basis, query]);
  const [state, setState] = useState<State>({ key: '', entries: [], total: 0, matching: 0 });
  const wanted = useRef(pageSize);
  const loading = useRef<AbortController>(null);
  const failed = useRef('');
  const current = useRef(state);
  current.current = state;
  const sessionChecks = useRef(session);
  sessionChecks.current = session;

  const fetchPage = async (cursor: string | undefined, limit: number, signal: AbortSignal): Promise<FinishedPage> => {
    const params = new URLSearchParams({ workstream: workstream!, limit: String(limit) });
    if (label) params.set('label', label);
    if (how !== 'all') params.set('how', how);
    if (basis !== 'all') params.set('basis', basis);
    if (query) params.set('q', query);
    if (cursor) params.set('cursor', cursor);
    const response = await fetch(`/v1/board/finished?${params}`, { cache: 'no-store', signal });
    if (!response.ok) {
      if (!signal.aborted) reportDenied(response.status, sessionChecks.current);
      throw new Error(`Finished items could not be loaded (${response.status}).`);
    }
    return response.json();
  };

  const load = (restart: boolean) => {
    if (!key) return;
    loading.current?.abort();
    const controller = new AbortController();
    loading.current = controller;
    void (async () => {
      try {
        const base = restart || current.current.key !== key ? { key, entries: [], total: 0, matching: 0 } : current.current;
        let entries = base.entries;
        let next = restart ? undefined : base.next;
        let page: FinishedPage | undefined;
        do {
          page = await fetchPage(next, Math.min(100, Math.max(pageSize, wanted.current - entries.length)), controller.signal);
          entries = [...entries, ...(page.finished ?? [])];
          next = page.next;
        } while (next && entries.length < wanted.current && !controller.signal.aborted);
        if (!controller.signal.aborted) {
          failed.current = '';
          setState({ key, entries, total: page.total, matching: page.matching, next });
        }
      } catch {
        if (!controller.signal.aborted) failed.current = key;
      } finally {
        if (loading.current === controller) loading.current = null;
      }
    })();
  };

  useEffect(() => {
    wanted.current = pageSize;
    if (!key) return;
    const timer = window.setTimeout(() => load(true), current.current.key && query ? searchDelay : 0);
    return () => { window.clearTimeout(timer); loading.current?.abort(); };
  }, [key]);

  useEffect(() => {
    if (key && (current.current.key === key || failed.current === key)) load(true);
  }, [revision]);

  const shown: State = key && state.key === key ? state : { key, entries: [], total: 0, matching: 0 };
  return {
    entries: shown.entries.map(entry => ({ itemId: entry.item.id, at: entry.at, how: entry.how, basis: entry.basis, signedOffBy: entry.released?.signed_off_by, line: line(entry) })),
    items: new Map(shown.entries.map(entry => [entry.item.id, entry.item])),
    total: shown.total,
    matching: shown.matching,
    more: (count: number) => {
      wanted.current = Math.max(wanted.current, count);
      if (shown.entries.length < count && shown.next) load(false);
    },
  };
}
