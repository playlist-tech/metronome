import type { Board } from './api';
import type { DeployEntry } from './syntheticBoard';

export const deploysOf = (board: Board): DeployEntry[] =>
  board.items.flatMap(item => item.status === 'deploying' && item.deploy ? [{ entry: item, status: item.deploy }] : []);
