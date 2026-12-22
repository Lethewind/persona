import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import type { DecisionBlockerState, PlanEditTask } from './AssistantFeed';

export interface AssistantRouteSnapshot {
  revision: number;
  admit: (() => boolean) | undefined;
}

/** Feed-scoped capabilities. The observable state itself always stays on AssistantFeedModel. */
export interface AssistantFeedHost {
  client: () => ClientModel | undefined;
  repository: () => HubRepository | undefined;
  generation: () => number;
  current: (run: number) => boolean;
  routeSnapshot: () => AssistantRouteSnapshot;
  routeIsCurrent: (snapshot: AssistantRouteSnapshot) => boolean;
  routeAdmitted: () => boolean;
  ownerPath: (path: string) => string;
  blocked: (path: string) => boolean;
  markBusy: (key: string, value: boolean) => void;
  markUncertain: (path: string, value: boolean) => void;
  refreshTodos: (run: number) => Promise<void>;
  refreshDecisionTodos: (run: number) => Promise<boolean>;
  errorKey: (error: Error) => string;
  isMainConversation: () => boolean;
  editTask: (task: Record<string, Object>) => PlanEditTask;
  recordedBlocker: (error: Record<string, Object>, choice: string, round: string, fixedResponse?: string, askId?: string, origin?: string) => DecisionBlockerState;
  nextMessageId: () => string;
}

export function segment(value: string): string { return encodeURIComponent(value); }

export function hasId(values: string[], id: string): boolean { return values.includes(id); }

export function updated(values: string[], id: string, add: boolean): string[] {
  const next = values.filter((value: string): boolean => value !== id);
  if (add && id) next.push(id);
  return next;
}

export function timestamp(value: string): number {
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : 0;
}

export function replaceStringMap(entries: Record<string, string>, key: string, value: string): Record<string, string> {
  const next: Record<string, string> = {};
  Object.keys(entries).forEach((other: string): void => {
    if (other !== key) next[other] = entries[other];
  });
  if (value) next[key] = value;
  return next;
}

/** A failed snapshot cannot authorize an edit or a receipt retry. */
export function feedSnapshot(value: Object): string {
  try { return JSON.stringify(value); } catch (_) { return ''; }
}
