import type { Item, Slice, Workstream } from './api';
import { sliceColumn, shownStages, type BoardStage } from './derive';
import { skipRuleText, type BoardEvent } from './events';

export type JourneyState = 'done' | 'active' | 'stopped' | 'pending' | 'skipped';
export type JourneyStep = { stage: BoardStage; state: JourneyState; start?: number; end?: number; skippedBy?: string };

function stageOfEvent(type: string, shown: BoardStage[], testSkipped: boolean): BoardStage | undefined {
  const has = (stage: BoardStage) => shown.includes(stage);
  switch (type) {
    case 'item_added': return 'Backlog';
    case 'refine_started': case 'refine_claimed': return 'Refine';
    case 'plan_started': case 'plan_claimed': return 'Plan';
    case 'plan_approved': case 'plan_auto_approved': case 'slice_claimed': return 'Execute';
    case 'pr_opened': return has('Test') && !testSkipped ? 'Test' : 'Review';
    case 'pr_ready_for_review': case 'pr_approved': return 'Review';
    case 'pr_merged': case 'deploy_started': case 'deploy_claimed': case 'deploy_reported': case 'deploy_recorded': return 'Deploy';
    case 'item_awaits_release': return has('Deploy') ? undefined : 'Release';
    case 'release_slot_taken': case 'release_claimed': return 'Release';
    case 'item_done': case 'release_done': return 'Done';
  }
}

function statusStage(item: Item, slices: Slice[], shown: BoardStage[]): BoardStage | undefined {
  switch (item.status) {
    case 'ready': return 'Backlog';
    case 'refining': return 'Refine';
    case 'planning': return 'Plan';
    case 'executing': {
      const order: BoardStage[] = ['Execute', 'Test', 'Review'];
      const live = slices.filter(slice => slice.status !== 'dropped');
      if (!live.length) return undefined;
      const testShown = shown.includes('Test');
      const levels = live.map(slice => {
        const column = slice.status === 'merged' ? 'review' : sliceColumn(slice, testShown);
        return column === 'test' ? 1 : column === 'review' ? 2 : 0;
      });
      return order[Math.max(...levels)];
    }
    case 'awaiting_release': case 'deploying': return item.status === 'deploying' || shown.includes('Deploy') ? 'Deploy' : 'Release';
    case 'releasing': return 'Release';
  }
}

export function journeySteps(item: Item, events: BoardEvent[], slices: Slice[], stream: Workstream | undefined, search: string): JourneyStep[] {
  const shown = shownStages(stream, search);
  const skips = new Map((item.skipped_stages ?? []).map(skip => [skip.stage.toLowerCase(), skip.rule]));
  const found = new Map<BoardStage, number>();
  for (const event of events) {
    const stage = stageOfEvent(event.type, shown, skips.has('test'));
    if (!stage || !shown.includes(stage)) continue;
    const at = Date.parse(event.at);
    if (!found.has(stage) || at < found.get(stage)!) found.set(stage, at);
  }
  let floor = 0;
  for (const stage of shown) {
    const at = found.get(stage);
    if (at === undefined) continue;
    found.set(stage, Math.max(at, floor));
    floor = found.get(stage)!;
  }
  let reached = 0;
  shown.forEach((stage, index) => { if (found.has(stage)) reached = index; });
  let current = reached;
  const capped = statusStage(item, slices, shown);
  if (capped && shown.indexOf(capped) >= 0 && shown.indexOf(capped) < reached) current = shown.indexOf(capped);
  if (item.status === 'done') current = shown.length - 1;
  const active = !['done', 'dropped', 'shelved'].includes(item.status) && !(item.status === 'ready' && current !== 0);
  return shown.map((stage, index): JourneyStep => {
    const start = found.get(stage);
    const rule = skips.get(stage.toLowerCase());
    if (start === undefined && rule) return { stage, state: 'skipped', skippedBy: skipRuleText(rule) };
    if (index > current) return { stage, state: 'pending' };
    if (index < current) return start === undefined ? { stage, state: 'skipped' } : { stage, state: 'done', start,
      end: shown.slice(index + 1, current + 1).map(next => found.get(next)).find(at => at !== undefined) };
    if (stage === 'Done') return { stage, state: 'done', start };
    return { stage, state: active ? 'active' : item.status === 'done' ? 'done' : 'stopped', start };
  });
}
