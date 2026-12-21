/**
 * Negotiated `feed_tail` & `plans=ref` conversation feed protocol helpers.
 * Pure TypeScript with zero ArkUI imports so host tests and ArkTS models share one implementation.
 *
 * Wire contracts (`docs/protocol/protocol.md`, commits `0ffddcf005` & `c9c8904213`):
 * - Managers supporting tail reads advertise capability/roster flag `feed_tail: true`.
 * - `?tail=N` (1..500), `?older_cursor=...`, and `?pending_cursor=...` are mutually exclusive with
 *   `paginate`, `cursor`, `since`, and `before_clear=1`.
 * - `&plans=ref` hoists full `TaskPlan` bodies for same-conversation plan items into `plans[ref]`
 *   while leaving `body.plan` present as fallback for deleted or cross-conversation plans.
 */

import { sha256Hex } from './DraftSha256.ts';

/** Manager-authored routed text, not the localized button caption. Keep the full UTC round; Date truncates nanoseconds. */
export function decisionRelayEchoId(todo: string, askedAt: string, session: string, relayText: string): string {
  return 'task-decision:' + todo + ':' + askedAt + ':' + session + ':' + sha256Hex(relayText);
}

export const FEED_TAIL_FEATURE: string = 'feed_tail';
export const MAIN_FEED_TAIL_LIMIT: number = 40;
export const DEFAULT_FEED_TAIL_LIMIT: number = 200;
export const MIN_FEED_TAIL_LIMIT: number = 1;
export const MAX_FEED_TAIL_LIMIT: number = 500;
export const PLANS_REF_VALUE: string = 'ref';

export interface FeedPathOptions {
  readonly tail?: number;
  readonly olderCursor?: string;
  readonly pendingCursor?: string;
  readonly beforeClear?: boolean;
  readonly plansRef?: boolean;
}

export interface PagedFeedSnapshot {
  readonly items: Record<string, Object>[];
  readonly pendingItems: Record<string, Object>[];
  readonly hydratedItems: Record<string, Object>[];
  readonly hydratedPendingItems: Record<string, Object>[];
  readonly plans: Record<string, Record<string, Object>>;
  readonly hasMore: boolean;
  readonly nextCursor: string;
  readonly olderCursor: string;
  readonly pendingCursor: string;
  readonly watermark: string;
  readonly pendingPlanIds: string[];
  readonly hasPendingPlanIds: boolean;
  readonly usedTailLane: boolean;
}

export interface TailReadState {
  readonly tailSupported: boolean;
  readonly olderCursor: string;
  readonly pendingCursor: string;
  readonly watermark: string;
  readonly pendingComplete: boolean;
  readonly planIndex: Record<string, Record<string, Object>>;
}

function encodeSegment(value: string): string {
  return encodeURIComponent(value);
}

function asRecord(value: Object | undefined): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function copyRecord(source: Record<string, Object>): Record<string, Object> {
  const copy: Record<string, Object> = {};
  const keys = Object.keys(source);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    copy[key] = source[key];
  }
  return copy;
}

function asString(value: Object | undefined): string {
  return typeof value === 'string' ? value : '';
}

function asTimestampMs(value: Object | undefined): number {
  const text = asString(value).trim();
  if (!text) return 0;
  const parsed = Date.parse(text);
  return Number.isFinite(parsed) ? parsed : 0;
}

function parseFractionalNanos(text: string): number {
  const match = /\.(\d+)(?:Z|[+-]\d{2}:?\d{2})?$/i.exec(text);
  if (!match) return 0;
  const padded = (match[1] + '000000000').slice(0, 9);
  return Number.parseInt(padded, 10);
}

function comparePlanTimestamps(aValue: Object | undefined, bValue: Object | undefined): number {
  const aText = asString(aValue).trim();
  const bText = asString(bValue).trim();
  const aMs = asTimestampMs(aText);
  const bMs = asTimestampMs(bText);
  if (aMs !== bMs) return aMs > bMs ? 1 : -1;
  if (aMs === 0) return 0;
  const aNanos = parseFractionalNanos(aText);
  const bNanos = parseFractionalNanos(bText);
  if (aNanos !== bNanos) return aNanos > bNanos ? 1 : -1;
  return 0;
}

/** Clamps a requested `tail` count to the server-enforced `[1, 500]` range. */
export function clampFeedTailLimit(tail: number): number {
  if (!Number.isFinite(tail)) return DEFAULT_FEED_TAIL_LIMIT;
  const whole = Math.floor(tail);
  if (whole < MIN_FEED_TAIL_LIMIT) return MIN_FEED_TAIL_LIMIT;
  if (whole > MAX_FEED_TAIL_LIMIT) return MAX_FEED_TAIL_LIMIT;
  return whole;
}

/** Detects whether a manager roster entry advertises negotiated `feed_tail` support. */
export function supportsFeedTail(managerInfo?: Record<string, Object> | undefined): boolean {
  if (!managerInfo) return false;
  if (managerInfo['feed_tail'] === true) return true;
  const rawCaps = managerInfo['capabilities'];
  if (Array.isArray(rawCaps)) {
    for (let i = 0; i < rawCaps.length; i++) {
      if (rawCaps[i] === FEED_TAIL_FEATURE) return true;
    }
  }
  return false;
}

/**
 * Builds a conversation feed path cleanly handling both legacy `?paginate=1` reads
 * and negotiated `?tail=N` / `?older_cursor=` / `?pending_cursor=` / `&plans=ref` reads.
 */
export function buildConversationFeedPath(
  conversation: string,
  manager: string,
  cursor: string = '',
  since: string = '',
  options?: FeedPathOptions
): string {
  const base = '/api/v1/assistant/conversations/' + encodeSegment(conversation) + '/feed?';
  const pendingCursor = (options?.pendingCursor || '').trim();
  const olderCursor = (options?.olderCursor || '').trim();
  const hasTailCount = options?.tail !== undefined && Number.isFinite(options.tail) && options.tail > 0;
  const plansSuffix = options?.plansRef ? '&plans=' + PLANS_REF_VALUE : '';
  const managerSuffix = manager ? '&manager=' + encodeSegment(manager) : '';

  if (pendingCursor) {
    return base + 'pending_cursor=' + encodeSegment(pendingCursor) + managerSuffix + plansSuffix;
  }
  if (olderCursor) {
    return base + 'older_cursor=' + encodeSegment(olderCursor) + managerSuffix + plansSuffix;
  }
  if (hasTailCount) {
    const clamped = clampFeedTailLimit(options!.tail!);
    return base + 'tail=' + String(clamped) + managerSuffix + plansSuffix;
  }

  let path = base + 'paginate=1' + managerSuffix;
  if (cursor) path += '&cursor=' + encodeSegment(cursor);
  else if (since) path += '&since=' + encodeSegment(since);
  if (options?.beforeClear) path += '&before_clear=1';
  if (plansSuffix) path += plansSuffix;
  return path;
}

/** Extracts `plans` index map from a feed payload, omitting malformed entries. */
export function extractFeedPlansIndex(raw: Record<string, Object> | undefined): Record<string, Record<string, Object>> {
  const out: Record<string, Record<string, Object>> = {};
  const plansObj = raw ? asRecord(raw['plans']) : undefined;
  if (!plansObj) return out;
  const keys = Object.keys(plansObj);
  for (let i = 0; i < keys.length; i++) {
    const id = keys[i];
    const plan = asRecord(plansObj[id]);
    if (plan) out[id] = plan;
  }
  return out;
}

/**
 * Resolves the authoritative `TaskPlan` for a feed item, preserving cross-conversation and
 * deleted-plan embedded fallbacks while preferring fresher same-conversation `plans[ref]` entries.
 */
export function resolveFeedItemPlan(
  item: Record<string, Object>,
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object> | undefined {
  const body = asRecord(item['body']);
  const embedded = body ? asRecord(body['plan']) : undefined;
  const ref = asString(item['ref']).trim();
  const indexed = ref ? asRecord(planIndex[ref]) : undefined;
  const itemConversation = (conversation || asString(item['conversation']) || (embedded ? asString(embedded['conversation']) : '')).trim();
  const indexedConversation = indexed ? asString(indexed['conversation']).trim() : '';
  const sameConversation = !itemConversation || !indexedConversation || indexedConversation === itemConversation;

  if (embedded && indexed) {
    if (!sameConversation) return embedded;
    const cmp = comparePlanTimestamps(indexed['updated_at'], embedded['updated_at']);
    if (cmp > 0) return indexed;
    if (cmp === 0 && asString(indexed['state']) && asString(indexed['state']) !== asString(embedded['state'])) {
      return indexed;
    }
    return embedded;
  }
  if (embedded) return embedded;
  if (indexed && sameConversation) return indexed;
  return undefined;
}

/**
 * Hydrates `item.body.plan` from `plans[ref]` for `kind === 'plan'` items when missing or superseded,
 * leaving non-plan items and all sibling `body` fields untouched.
 */
export function hydrateFeedItemWithPlans(
  item: Record<string, Object>,
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object> {
  if (asString(item['kind']) !== 'plan') return item;
  const resolved = resolveFeedItemPlan(item, planIndex, conversation);
  if (!resolved) return item;
  const body = asRecord(item['body']);
  const existing = body ? asRecord(body['plan']) : undefined;
  if (existing === resolved) return item;
  const nextBody = body ? copyRecord(body) : {};
  nextBody['plan'] = resolved;
  const nextItem = copyRecord(item);
  nextItem['body'] = nextBody;
  return nextItem;
}

/** Hydrates all items in a feed page using `planIndex`. */
export function hydrateFeedItemsWithPlans(
  items: readonly Record<string, Object>[],
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object>[] {
  const out: Record<string, Object>[] = [];
  for (let i = 0; i < items.length; i++) {
    out.push(hydrateFeedItemWithPlans(items[i], planIndex, conversation));
  }
  return out;
}

/** Parses legacy or negotiated `feed_tail` / `plans=ref` feed payloads into a typed snapshot. */
export function parsePagedFeedSnapshot(
  raw: Record<string, Object> | undefined,
  conversation: string = ''
): PagedFeedSnapshot {
  const source: Record<string, Object> = raw || {};
  const rawItems = source['items'];
  const items: Record<string, Object>[] = [];
  if (Array.isArray(rawItems)) {
    for (let i = 0; i < rawItems.length; i++) {
      const rec = asRecord(rawItems[i] as Object);
      if (rec) items.push(rec);
    }
  }
  const rawPendingItems = source['pending_items'];
  const hasPendingItemsField = Array.isArray(rawPendingItems);
  const pendingItems: Record<string, Object>[] = [];
  if (hasPendingItemsField) {
    const arr = rawPendingItems as Object[];
    for (let i = 0; i < arr.length; i++) {
      const rec = asRecord(arr[i] as Object);
      if (rec) pendingItems.push(rec);
    }
  }
  const plans = extractFeedPlansIndex(source);
  const hydratedTimeline = hydrateFeedItemsWithPlans(items, plans, conversation);
  const hydratedPendingItems = hydrateFeedItemsWithPlans(pendingItems, plans, conversation);
  const hydratedItems: Record<string, Object>[] = [];
  const seenIds = new Set<string>();
  for (let i = 0; i < hydratedTimeline.length; i++) {
    const entry = hydratedTimeline[i];
    const id = asString(entry['id']).trim();
    if (id) seenIds.add(id);
    hydratedItems.push(entry);
  }
  for (let i = 0; i < hydratedPendingItems.length; i++) {
    const entry = hydratedPendingItems[i];
    const id = asString(entry['id']).trim();
    if (id && seenIds.has(id)) continue;
    if (id) seenIds.add(id);
    hydratedItems.push(entry);
  }
  const olderCursor = asString(source['older_cursor']).trim();
  const pendingCursor = asString(source['pending_cursor']).trim();
  const watermark = asString(source['watermark']).trim();
  const nextCursor = asString(source['next_cursor']).trim();
  const hasMore = source['has_more'] === true;

  const rawPendingPlanIds = source['pending_plan_ids'];
  const hasPendingPlanIds = Array.isArray(rawPendingPlanIds);
  const pendingPlanIds: string[] = [];
  if (hasPendingPlanIds) {
    const arr = rawPendingPlanIds as Object[];
    for (let i = 0; i < arr.length; i++) {
      const id = asString(arr[i]).trim();
      if (id && !pendingPlanIds.includes(id)) pendingPlanIds.push(id);
    }
  }

  return {
    items,
    pendingItems,
    hydratedItems,
    hydratedPendingItems,
    plans,
    hasMore,
    nextCursor,
    olderCursor,
    pendingCursor,
    watermark,
    pendingPlanIds,
    hasPendingPlanIds,
    usedTailLane: Boolean(hasPendingItemsField || olderCursor || pendingCursor || watermark || Object.keys(plans).length > 0)
  };
}

/** Creates initial cursor/watermark/plan state for opening a conversation feed. */
export function createInitialTailReadState(tailSupported: boolean): TailReadState {
  return {
    tailSupported,
    olderCursor: '',
    pendingCursor: '',
    watermark: '',
    pendingComplete: !tailSupported,
    planIndex: {}
  };
}

function mergePlanIndex(
  existing: Record<string, Record<string, Object>>,
  incoming: Record<string, Record<string, Object>>
): Record<string, Record<string, Object>> {
  const next = copyRecord(existing as Record<string, Object>) as Record<string, Record<string, Object>>;
  const keys = Object.keys(incoming);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    const prev = next[key];
    const inc = incoming[key];
    if (prev && comparePlanTimestamps(inc['updated_at'], prev['updated_at']) < 0) {
      continue;
    }
    next[key] = inc;
  }
  return next;
}

export type TailPageLane = 'initial' | 'pending' | 'older' | 'since';

/**
 * Advances tail/pending/watermark state cleanly without overwriting unrelated cursors:
 * - `initial` tail updates `olderCursor`, `pendingCursor`, and `watermark`
 * - `pending` updates `pendingCursor` only
 * - `older` updates `olderCursor` only
 * - `since` advances `watermark` only after `nextCursor` drains so capped delta reads never skip items
 */
export function advanceTailReadState(
  state: TailReadState,
  snapshot: PagedFeedSnapshot,
  lane: TailPageLane
): TailReadState {
  const planIndex = mergePlanIndex(state.planIndex, snapshot.plans);
  let olderCursor = state.olderCursor;
  let pendingCursor = state.pendingCursor;
  let watermark = state.watermark;
  let pendingComplete = state.pendingComplete;

  if (lane === 'initial') {
    olderCursor = snapshot.olderCursor;
    pendingCursor = snapshot.pendingCursor;
    pendingComplete = pendingCursor === '';
    if (snapshot.watermark) watermark = snapshot.watermark;
  } else if (lane === 'pending') {
    pendingCursor = snapshot.pendingCursor;
    pendingComplete = pendingCursor === '';
  } else if (lane === 'older') {
    olderCursor = snapshot.olderCursor;
  } else if (lane === 'since') {
    if (!snapshot.nextCursor && snapshot.watermark) {
      watermark = snapshot.watermark;
    }
  }

  return {
    tailSupported: state.tailSupported,
    olderCursor,
    pendingCursor,
    watermark,
    pendingComplete,
    planIndex
  };
}

/**
 * Only allow pruning missing pending plans once `pending_cursor` has fully drained
 * and the hub explicitly reported `pending_plan_ids`.
 */
export function shouldPrunePendingPlans(state: TailReadState, snapshot: PagedFeedSnapshot): boolean {
  return state.pendingComplete && snapshot.hasPendingPlanIds;
}

/** Chooses the optimal next sync path (pending continuation -> watermark delta -> legacy `since`). */
export function buildNextFeedSyncPath(
  state: TailReadState,
  conversation: string,
  manager: string,
  legacySince: string = '',
  plansRef: boolean = true
): string {
  if (state.pendingCursor) {
    return buildConversationFeedPath(conversation, manager, '', '', {
      pendingCursor: state.pendingCursor,
      plansRef
    });
  }
  if (state.watermark) {
    return buildConversationFeedPath(conversation, manager, '', state.watermark, {
      plansRef
    });
  }
  return buildConversationFeedPath(conversation, manager, '', legacySince, {
    plansRef
  });
}
