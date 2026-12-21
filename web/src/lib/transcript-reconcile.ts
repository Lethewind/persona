// Fail-closed prefix-preserving tail reconciliation across history token rotations (#20900).
// Distinguishes live projected tail graduation (where the committed prefix is unchanged) from true
// rewinds, compactions, or source edits, preventing destructive reloads and history wipes.

import { insideFold, mergeItems, withoutFolded } from "./turns";
import type { Item, ItemsPage } from "./types";

export interface ReconcileTailInput {
  prevItems: readonly Item[];
  prevHistory: string;
  prevCommittedToSeq?: number;
  prevHasMore: boolean;
  expanded: ReadonlyMap<string, Item["fold"]>;
  page: ItemsPage;
  pushes: readonly Item[];
}

export type ReconcileTailRejectReason =
  | "empty"
  | "fallback"
  | "tail_branches"
  | "committed_shrank"
  | "untracked_shrink"
  | "no_overlap"
  | "no_committed_overlap"
  | "overlap_mismatch"
  | "prefix_removed";

export type ReconcileTailResult =
  | {
      reconciled: true;
      items: Item[];
      nextHasMore: boolean;
      overlapEnd: number;
      pageFirstSeq: number;
      incomingCommitted: number;
    }
  | {
      reconciled: false;
      reason: ReconcileTailRejectReason;
    };

function sameValue(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (!a || !b || typeof a !== "object" || typeof b !== "object") return false;
  if (Array.isArray(a) || Array.isArray(b)) {
    return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((v, i) => sameValue(v, b[i]));
  }
  const ka = Object.keys(a);
  const kb = Object.keys(b);
  if (ka.length !== kb.length) return false;
  const ra = a as Record<string, unknown>;
  const rb = b as Record<string, unknown>;
  return ka.every((k) => Object.hasOwn(rb, k) && sameValue(ra[k], rb[k]));
}

function sameCommittedItem(a: Item, b: Item): boolean {
  return (
    a.seq === b.seq &&
    a.id === b.id &&
    a.role === b.role &&
    a.kind === b.kind &&
    (a.text ?? "") === (b.text ?? "") &&
    (a.tool_use_id ?? "") === (b.tool_use_id ?? "") &&
    (a.source_fingerprint ?? "") === (b.source_fingerprint ?? "") &&
    Boolean(a.before_compact) === Boolean(b.before_compact) &&
    Boolean(a.retired_segment) === Boolean(b.retired_segment) &&
    Boolean(a.queued) === Boolean(b.queued) &&
    Boolean(a.wake) === Boolean(b.wake) &&
    Boolean(a.is_error) === Boolean(b.is_error) &&
    (a.tool_name ?? "") === (b.tool_name ?? "") &&
    (a.full_size ?? 0) === (b.full_size ?? 0) &&
    sameValue(a.tool_input, b.tool_input) &&
    (a.image?.mime ?? "") === (b.image?.mime ?? "") &&
    Boolean(a.image?.lazy) === Boolean(b.image?.lazy) &&
    (a.image?.size ?? 0) === (b.image?.size ?? 0) &&
    (a.image?.width ?? 0) === (b.image?.width ?? 0) &&
    (a.image?.height ?? 0) === (b.image?.height ?? 0) &&
    (a.image?.data ?? "") === (b.image?.data ?? "") &&
    a.fold?.through_seq === b.fold?.through_seq &&
    (a.fold?.through_id ?? "") === (b.fold?.through_id ?? "") &&
    (a.fold?.scope ?? "") === (b.fold?.scope ?? "") &&
    (a.fold?.rounds ?? 0) === (b.fold?.rounds ?? 0) &&
    sameValue(a.fold?.categories ?? [], b.fold?.categories ?? []) &&
    a.fold?.items === b.fold?.items &&
    a.fold?.tools === b.fold?.tools &&
    a.fold?.thoughts === b.fold?.thoughts &&
    (a.fold?.errors ?? 0) === (b.fold?.errors ?? 0) &&
    Boolean(a.fold?.supervision_user) === Boolean(b.fold?.supervision_user) &&
    (a.fold?.owner_alert ?? "") === (b.fold?.owner_alert ?? "") &&
    (a.fold?.unrecovered_error ?? "") === (b.fold?.unrecovered_error ?? "") &&
    (a.fold?.until ?? "") === (b.fold?.until ?? "") &&
    (a.compact?.trigger ?? "") === (b.compact?.trigger ?? "") &&
    (a.compact?.pre_tokens ?? 0) === (b.compact?.pre_tokens ?? 0) &&
    sameValue(a.compact?.notes ?? [], b.compact?.notes ?? [])
  );
}

/** Reconciles an incoming newest page with already-loaded history when the committed prefix matches verbatim. */
export function reconcileHistoryTail(input: ReconcileTailInput): ReconcileTailResult {
  const { prevItems, prevCommittedToSeq, prevHasMore, expanded, page, pushes } = input;
  const pageItems = page.items ?? [];
  if (!prevItems.length || !pageItems.length) {
    return { reconciled: false, reason: "empty" };
  }
  if (page.fallback) {
    return { reconciled: false, reason: "fallback" };
  }
  if (page.tail_branches?.length) {
    return { reconciled: false, reason: "tail_branches" };
  }

  const prevFirstSeq = prevItems[0]!.seq;
  const prevLastSeq = prevItems[prevItems.length - 1]!.seq;
  const pageFirstSeq = pageItems[0]!.seq;
  const incomingToSeq = page.to_seq ?? pageItems[pageItems.length - 1]!.seq;
  const incomingCommitted = page.committed_to_seq ?? incomingToSeq;

  if (prevCommittedToSeq !== undefined && incomingCommitted < prevCommittedToSeq) {
    return { reconciled: false, reason: "committed_shrank" };
  }
  if (prevCommittedToSeq === undefined && incomingToSeq < prevLastSeq) {
    return { reconciled: false, reason: "untracked_shrink" };
  }
  if (pageFirstSeq < prevFirstSeq || pageFirstSeq > prevLastSeq) {
    return { reconciled: false, reason: "no_overlap" };
  }

  const overlapEnd = Math.min(
    prevCommittedToSeq ?? pageItems[pageItems.length - 1]!.seq,
    incomingCommitted,
    prevLastSeq,
  );
  if (overlapEnd < pageFirstSeq) {
    return { reconciled: false, reason: "no_committed_overlap" };
  }

  const pageOverlap = pageItems.filter((item) => item.seq <= overlapEnd);
  if (!pageOverlap.length) {
    return { reconciled: false, reason: "no_committed_overlap" };
  }

  const prevInOverlap = prevItems.filter((item) => item.seq >= pageFirstSeq && item.seq <= overlapEnd);
  const prevByKey = new Map<string, Item>();
  for (const item of prevInOverlap) {
    prevByKey.set(`${item.seq}:${item.id}`, item);
  }

  const matchedExpandedIds = new Set<string>();
  const matchedExpandedFolds: Item[] = [];

  for (const pItem of pageOverlap) {
    const prevMatch = prevByKey.get(`${pItem.seq}:${pItem.id}`);
    if (prevMatch && sameCommittedItem(prevMatch, pItem)) continue;

    const openFold = pItem.fold ? expanded.get(pItem.id) : undefined;
    if (
      pItem.fold &&
      openFold &&
      pItem.fold.through_seq <= overlapEnd &&
      openFold.through_seq === pItem.fold.through_seq &&
      openFold.through_id === pItem.fold.through_id &&
      openFold.items === pItem.fold.items &&
      openFold.tools === pItem.fold.tools &&
      openFold.thoughts === pItem.fold.thoughts &&
      (openFold.errors ?? 0) === (pItem.fold.errors ?? 0) &&
      Boolean(openFold.supervision_user) === Boolean(pItem.fold.supervision_user) &&
      (openFold.owner_alert ?? "") === (pItem.fold.owner_alert ?? "") &&
      (openFold.unrecovered_error ?? "") === (pItem.fold.unrecovered_error ?? "") &&
      prevInOverlap.some((item) => insideFold(item, pItem))
    ) {
      matchedExpandedIds.add(pItem.id);
      matchedExpandedFolds.push(pItem);
      continue;
    }

    return { reconciled: false, reason: "overlap_mismatch" };
  }

  const pageOverlapKeys = new Set(pageOverlap.map((item) => `${item.seq}:${item.id}`));
  for (const prevItem of prevInOverlap) {
    if (pageOverlapKeys.has(`${prevItem.seq}:${prevItem.id}`)) continue;
    if (!matchedExpandedFolds.some((fold) => insideFold(prevItem, fold))) {
      return { reconciled: false, reason: "prefix_removed" };
    }
  }

  const preservedExpanded = matchedExpandedFolds.length
    ? prevInOverlap.filter((item) => matchedExpandedFolds.some((fold) => insideFold(item, fold)))
    : [];
  const visiblePage = matchedExpandedIds.size
    ? pageItems.filter((item) => !matchedExpandedIds.has(item.id))
    : pageItems;
  const expandedIds = new Set(preservedExpanded.map((item) => item.id));
  const protectedOverlap = withoutFolded(
    prevInOverlap.filter((item) => !expandedIds.has(item.id) && Boolean(item.supervisionUser || item.ownerAlertAttempt || item.unrecoveredError || item.protectedSpan)),
    visiblePage,
  );
  const prefix = [
    ...prevItems.filter((item) => item.seq < pageFirstSeq),
    ...preservedExpanded,
    ...protectedOverlap,
  ];

  const tailPushes = pushes.filter((item) => item.seq >= pageFirstSeq);
  const items = mergeItems(mergeItems(prefix, visiblePage), withoutFolded(tailPushes, pageItems));
  const nextHasMore = prevFirstSeq < pageFirstSeq ? prevHasMore : Boolean(page.has_more);

  return {
    reconciled: true,
    items,
    nextHasMore,
    overlapEnd,
    pageFirstSeq,
    incomingCommitted,
  };
}

// Re-exported so the chat view's existing lazy reconcile chunk also carries the IndexedDB feed cache orchestration.
export { runFeedCacheSync } from "./feed-cache-sync";
