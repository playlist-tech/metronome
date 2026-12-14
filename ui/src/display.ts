import { forgetParams } from './route';

export type BoardDisplay = { collapsed: string[]; open: string[]; compact: boolean };

const displayPrefix = 'metronome.board.';
const linkedParams = ['collapsed', 'open', 'backlog', 'density'];

function names(value: unknown) {
  return Array.isArray(value) ? value.filter((name): name is string => typeof name === 'string') : [];
}

function listed(value: string | null) {
  return (value ?? '').split(',').map(name => name.trim().toLowerCase()).filter(Boolean);
}

function savedDisplay(workstream: string): BoardDisplay {
  let parsed: Record<string, unknown> = {};
  try {
    const value: unknown = JSON.parse(localStorage.getItem(displayPrefix + workstream) ?? '{}');
    if (value && typeof value === 'object') parsed = value as Record<string, unknown>;
  } catch { parsed = {}; }
  return { collapsed: names(parsed.collapsed), open: names(parsed.open), compact: parsed.density === 'compact' };
}

export function isBoardDisplayKey(key: string | null, workstream: string) {
  return key === null || key === displayPrefix + workstream;
}

function linksDisplay(query: URLSearchParams) {
  return linkedParams.some(key => query.has(key));
}

export function boardDisplay(workstream: string): BoardDisplay {
  const display = savedDisplay(workstream);
  const query = new URLSearchParams(location.search);
  if (!linksDisplay(query)) return display;
  if (query.has('collapsed') || query.has('open') || query.has('backlog')) {
    const open = listed(query.get('open'));
    const collapsed = listed(query.get('collapsed')).filter(name => !open.includes(name));
    if (query.get('backlog') === 'collapsed' && !open.includes('backlog') && !collapsed.includes('backlog')) collapsed.unshift('backlog');
    display.collapsed = collapsed;
    display.open = open;
  }
  if (query.has('density')) display.compact = query.get('density') === 'compact';
  return display;
}

export type BoardDisplayChange = { columns?: Pick<BoardDisplay, 'collapsed' | 'open'>; compact?: boolean };

export function saveBoardDisplay(workstream: string, change: BoardDisplayChange) {
  const display = { ...savedDisplay(workstream), ...change.columns, ...(change.compact === undefined ? {} : { compact: change.compact }) };
  const value = {
    ...(display.collapsed.length ? { collapsed: display.collapsed } : {}),
    ...(display.open.length ? { open: display.open } : {}),
    ...(display.compact ? { density: 'compact' } : {}),
  };
  try {
    if (Object.keys(value).length) localStorage.setItem(displayPrefix + workstream, JSON.stringify(value));
    else localStorage.removeItem(displayPrefix + workstream);
  } catch { return; }
}

export function adoptLinkedDisplay(workstream: string) {
  if (!linksDisplay(new URLSearchParams(location.search))) return;
  const display = boardDisplay(workstream);
  saveBoardDisplay(workstream, { columns: { collapsed: display.collapsed, open: display.open }, compact: display.compact });
  forgetParams(linkedParams);
}
