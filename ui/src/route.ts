import { useEffect, useState } from 'react';

const boardPath = '/';
const itemPath = '/items/';

export type Filter = 'all' | 'favorites' | 'mine';
export type View = 'flow' | 'done';
export type Selection = { workstream?: string; group?: string; item?: string; label?: string; filter?: Filter; view?: View; attention?: boolean; stages?: 'full' | 'five'; fill?: boolean;
  collapsed?: string; open?: string; off?: string; density?: 'compact'; monitors?: 'open'; backlog?: 'collapsed';
};

const routeChange = 'metronome:route';

export function boardURL({ workstream, group, item, label, filter, view, attention, stages, fill, collapsed, open, off, density, monitors, backlog }: Selection = {}) {
  const path = item ? itemPath + encodeURIComponent(item) : boardPath;
  const params = new URLSearchParams();
  if (workstream) params.set('workstream', workstream);
  else if (group !== undefined) params.set('group', group);
  if (label) params.set('label', label);
  if (filter && filter !== 'all') params.set('filter', filter);
  if (view) params.set('view', view);
  if (attention) params.set('attention', '1');
  if (stages) params.set('stages', stages);
  if (fill) params.set('fill', '1');
  if (stages !== 'five' && workstream && workstream === new URLSearchParams(location.search).get('workstream')) {
    if (backlog === 'collapsed') params.set('backlog', 'collapsed');
    if (collapsed) params.set('collapsed', collapsed);
    if (open) params.set('open', open);
    if (off) params.set('off', off);
    if (density === 'compact') params.set('density', 'compact');
    if (monitors === 'open') params.set('monitors', 'open');
  }
  return params.size ? `${path}?${params}` : path;
}

function readRoute() {
  const params = new URLSearchParams(location.search);
  const filter = params.get('filter');
  let item = params.get('item') || '';
  if (location.pathname.startsWith(itemPath)) {
    const path = location.pathname.slice(itemPath.length);
    try { item = decodeURIComponent(path); } catch { item = path; }
  }
  const workstream = params.get('workstream') || undefined;
  const group = !workstream && params.has('group') ? params.get('group')!.trim().toLowerCase() : undefined;
  return {
    item, workstream, group,
    proposal: params.get('proposal') ?? undefined,
    view: (['flow', 'done'].includes(params.get('view') ?? '') ? params.get('view') : undefined) as View | undefined,
    attention: params.get('attention') === '1' ? true : undefined,
    stages: (['full', 'five'].includes(params.get('stages') ?? '') ? params.get('stages') : undefined) as 'full' | 'five' | undefined,
    fill: params.get('fill') === '1' ? true : undefined,
    collapsed: params.get('collapsed') || undefined,
    open: params.get('open') || undefined,
    off: params.get('off') || undefined,
    density: (params.get('density') === 'compact' ? 'compact' : undefined) as 'compact' | undefined,
    monitors: (params.get('monitors') === 'open' ? 'open' : undefined) as 'open' | undefined,
    backlog: (params.get('backlog') === 'collapsed' ? 'collapsed' : undefined) as 'collapsed' | undefined,
    label: params.get('label')?.trim().replace(/\s+/g, ' ').toLowerCase(),
    filter: (filter === 'favorites' || filter === 'mine' ? filter : 'all') as Filter,
    fromCard: history.state?.fromCard as string | undefined,
  };
}

export function rememberParam(key: string, value?: string) {
  const next = new URLSearchParams(location.search);
  if (value) next.set(key, value);
  else next.delete(key);
  history.replaceState(history.state, '', next.size ? `${location.pathname}?${next}` : location.pathname);
  window.dispatchEvent(new Event(routeChange));
}

export function useRoute() {
  const [route, setRoute] = useState(readRoute);
  useEffect(() => {
    const update = () => setRoute(readRoute());
    window.addEventListener('popstate', update);
    window.addEventListener(routeChange, update);
    return () => {
      window.removeEventListener('popstate', update);
      window.removeEventListener(routeChange, update);
    };
  }, []);
  return {
    route,
    navigate(url: string, fromCard?: string, replace = false) {
      if (replace) history.replaceState(null, '', url);
      else history.pushState(fromCard ? { fromCard } : null, '', url);
      setRoute(readRoute());
    },
  };
}
