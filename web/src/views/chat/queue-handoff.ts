// Pure state transitions keeping queued local sends visible across dequeue -> transcript echo handoff (#22388).
import type { Session } from "../../lib/types";
import { matchesQueuedEntry } from "./queue-match";
import type { QueueEntry } from "./queue-entries";

export interface HandoffTrackable extends QueueEntry {
  waits?: boolean;
  posting?: boolean;
  queueing?: boolean;
  queued?: boolean;
  /** Claimed by a server row in Session.queued; kept until dequeued, withdrawn, or echoed so clearing the queue causes no blackout. */
  queueAccepted?: boolean;
  /** Marked while QueuePanel runs an explicit user Delete/Pull-back on this row so an interleaved push cannot flash a bubble. */
  removing?: boolean;
  /** Dequeued from Session.queued before live.items echoed client_msg_id; rendered in shownPending with Processing feedback. */
  handoff?: boolean;
  at: number;
  acceptedAt?: number;
}

export function ownQueuedSlice(session?: Pick<Session, "queued" | "queued_relayed">): string[] {
  const queued = session?.queued;
  if (!queued?.length) return [];
  const count = queued.length;
  const own = count - Math.min(Math.max(session?.queued_relayed ?? 0, 0), count);
  return queued.slice(0, own);
}

/** Matches `queueAccepted` entries against `ownQueued` 1-to-1 (newest entries own the tail after FIFO dequeue). */
function claimedInOwnQueue<T extends Pick<HandoffTrackable, "id" | "raw" | "images" | "queueAccepted" | "removing">>(
  pending: readonly T[],
  ownQueued: readonly string[],
): Set<string> {
  const claimed = new Set<string>();
  if (!ownQueued.length) return claimed;
  const remaining = ownQueued.slice();
  for (let i = pending.length - 1; i >= 0; i--) {
    const p = pending[i];
    if (!p.queueAccepted || p.removing) continue;
    const exact = remaining.findIndex((raw) => raw === p.raw && (raw || p.images?.length));
    const idx = exact !== -1 ? exact : remaining.findIndex((raw) => matchesQueuedEntry(raw, p));
    if (idx !== -1) {
      remaining.splice(idx, 1);
      claimed.add(p.id);
    }
  }
  return claimed;
}

/** Mark entries accepted by QueuePanel into `Session.queued` without discarding local continuity tracking. */
export function acceptQueuedIds<T extends HandoffTrackable>(pending: readonly T[], ids: readonly string[]): T[] {
  if (!ids.length) return pending as T[];
  const set = new Set(ids);
  let changed = false;
  const next = pending.map((p) => {
    if (!set.has(p.id) || (p.queueAccepted && !p.handoff && !p.removing)) return p;
    changed = true;
    return { ...p, queueAccepted: true, handoff: false };
  });
  return changed ? next : (pending as T[]);
}

/** Track in-flight user removal (Delete / Pull-back) so an interleaved queue-clear push does not flash a handoff bubble. */
export function setQueuedRemoving<T extends HandoffTrackable>(pending: readonly T[], id: string, active: boolean): T[] {
  let changed = false;
  const next = pending.map((p) => {
    if (p.id !== id || Boolean(p.removing) === active) return p;
    changed = true;
    return { ...p, removing: active };
  });
  return changed ? next : (pending as T[]);
}

function withdrawnIdSet(ids?: readonly string[]): Set<string> | null {
  if (!ids?.length) return null;
  const set = new Set<string>();
  for (const raw of ids) {
    const norm = raw.trim().toLowerCase();
    if (norm) set.add(norm);
  }
  return set.size ? set : null;
}

/** Permanently drop entries explicitly removed (Delete / Pull-back) or withdrawn from a native queue (#32509). */
export function removeWithdrawnQueuedIds<T extends Pick<HandoffTrackable, "id">>(pending: readonly T[], ids: readonly string[]): T[] {
  const set = withdrawnIdSet(ids);
  if (!set) return pending as T[];
  const next = pending.filter((p) => !set.has(p.id.toLowerCase()));
  return next.length === pending.length ? (pending as T[]) : next;
}

export const QUEUE_RESTORE_RETRY_MS = [2_000, 4_000, 8_000, 16_000] as const;
export const QUEUE_RESTORE_MAX_WAIT_MS = 30_000;
/** Cumulative online ceiling across disconnect/reconnect flaps so a flapping link never keeps a phantom queue forever. */
export const QUEUE_RESTORE_MAX_ONLINE_CAP_MS = 90_000;

export interface QueueRestoreWaitState {
  /** Timestamp (ms) when the current continuous online reconciliation streak started, or null while offline/idle. */
  onlineSince: number | null;
  /** Accumulated online milliseconds spent reconciling across earlier online streaks. */
  onlineElapsedMs: number;
}

export function resetQueueRestoreWait(): QueueRestoreWaitState {
  return { onlineSince: null, onlineElapsedMs: 0 };
}

/** Tracks bounded online-only wait time for unverified restored queue rows (#44398).
 *  Offline intervals never burn recovery budget and return `remainingMs: null` (no degradation while offline).
 *  Reconnecting starts a fresh bounded online reconciliation window (`QUEUE_RESTORE_MAX_WAIT_MS`), capped across
 *  repeated disconnect/reconnect flaps at `QUEUE_RESTORE_MAX_ONLINE_CAP_MS`. */
export function syncQueueRestoreWait(
  prev: QueueRestoreWaitState,
  opts: { active: boolean; online: boolean; now: number },
): { next: QueueRestoreWaitState; remainingMs: number | null } {
  if (!opts.active) return { next: resetQueueRestoreWait(), remainingMs: null };
  if (!opts.online) {
    if (prev.onlineSince === null) return { next: prev, remainingMs: null };
    const onlineElapsedMs = Math.min(
      QUEUE_RESTORE_MAX_ONLINE_CAP_MS,
      prev.onlineElapsedMs + Math.max(0, opts.now - prev.onlineSince),
    );
    return { next: { onlineSince: null, onlineElapsedMs }, remainingMs: null };
  }
  const onlineSince = prev.onlineSince ?? opts.now;
  const next: QueueRestoreWaitState = prev.onlineSince === null ? { onlineSince, onlineElapsedMs: prev.onlineElapsedMs } : prev;
  const streakBudget = Math.min(
    QUEUE_RESTORE_MAX_WAIT_MS,
    Math.max(0, QUEUE_RESTORE_MAX_ONLINE_CAP_MS - next.onlineElapsedMs),
  );
  const streakElapsed = Math.max(0, opts.now - onlineSince);
  return { next, remainingMs: Math.max(0, streakBudget - streakElapsed) };
}

export interface QueueSurfaceLayout {
  showQueueStrip: boolean;
  hasSession: boolean;
  short: boolean;
  pickerOpen: boolean;
  composerLockedByHistory: boolean;
  takeover: boolean;
  readOnlySession: boolean;
  readOnlyContinue: boolean;
  childReadOnly: boolean;
  readOnlyTakeover: boolean;
}

/** Whether `<QueueStrip>` is actually mounted and visible in ChatView (#44398):
 *  either in the short landscape bar (`dockAbove`, hidden during picker/history lock) or in the regular
 *  composer dock (`composerBox`, hidden during takeover/picker/history lock and unmounted in read-only,
 *  continuation, child-read-only, and takeover-footer branches). */
export function isQueueSurfaceVisible(layout: QueueSurfaceLayout): boolean {
  if (!layout.showQueueStrip || !layout.hasSession) return false;
  if (layout.pickerOpen || layout.composerLockedByHistory) return false;
  if (layout.short) return true;
  return !layout.takeover
    && !layout.readOnlySession
    && !layout.readOnlyContinue
    && !layout.childReadOnly
    && !layout.readOnlyTakeover;
}

export interface QueueSnapshotStatus {
  online: boolean;
  noRow: boolean;
  hydrating: boolean;
  detailReady: boolean;
  detailLoading: boolean;
  detailError: boolean;
  detailLegacy: boolean;
  completeRow: boolean;
}

/** Whether `session.queued` can authoritatively prove a restored queued entry has left the queue.
 *  Summary rows (`waiting` boolean), incomplete lookups, offline state, and in-flight refreshes never
 *  count as authoritative dequeue evidence. */
export function isAuthoritativeQueueSnapshot(
  session: Pick<Session, "waiting" | "unlisted" | "deleted" | "archived" | "capabilities"> | undefined,
  status: QueueSnapshotStatus,
): boolean {
  if (!status.online || !session || status.noRow || status.hydrating) return false;
  if (session.unlisted || session.deleted || session.archived) return false;
  if (session.capabilities?.queue_unverified || typeof session.waiting === "boolean") return false;
  if (!status.detailReady || status.detailLoading || status.detailError) return false;
  return status.detailLegacy || status.completeRow;
}

export interface RestoredQueuedEntry {
  id: string;
  text: string;
  images: { mime: string; data: string }[];
  imageCount?: number;
  at: number;
  acceptedAt?: number;
  restoredAt?: number;
  state: "sending" | "sent" | "failed";
  queued?: true;
  inboxItemId?: string;
}

/** Partitions confirmed-queued restored outbox entries against `ownQueued` (tail-first, matching FIFO dequeue).
 *  While the queue snapshot is delayed/summary-only (`!authoritative`), unmatched confirmed-queued entries stay
 *  in `unverifiedRestored` (rendered read-only in QueueStrip). Once an authoritative complete snapshot omits one,
 *  it enters `dequeuedIds` for smooth handoff without stealing another queued row's slot. */
export function partitionRestoredQueued<T extends RestoredQueuedEntry>(
  outbox: readonly T[],
  ownQueued: readonly string[],
  opts: {
    authoritative: boolean;
    /** False when QueueStrip cannot mount yet (e.g. missing session row or hidden placement): keep unverified rows
     *  visible in `visibleOutbox` as plain sent bubbles instead of hiding them with no queue surface mounted. */
    canShowQueueSurface?: boolean;
    fullQueued?: readonly string[];
    removingIds?: ReadonlySet<string>;
    withdrawnIds?: readonly string[];
    shownItemIds?: ReadonlySet<string | undefined>;
    pending?: readonly Pick<HandoffTrackable, "id" | "raw" | "images" | "imageCount" | "queueAccepted" | "removing">[];
    matchInboxHandoff?: (raw: string, entry: T) => boolean;
  },
): {
  verifiedIds: Set<string>;
  unverifiedRestored: T[];
  dequeuedIds: string[];
  hiddenOutboxIds: Set<string>;
  unclaimedQueued: string[];
} {
  const canShowQueueSurface = opts.canShowQueueSurface ?? true;
  const withdrawn = withdrawnIdSet(opts.withdrawnIds);
  const remainingOwn = ownQueued.map((raw, index) => ({ raw, index }));
  const claimedFullIndices = new Set<number>();

  // Reserve ownQueued slots already claimed by live in-page `pending` entries (tail-first).
  const pending = opts.pending ?? [];
  for (let i = pending.length - 1; i >= 0 && remainingOwn.length; i--) {
    const p = pending[i];
    if (!p.queueAccepted || p.removing || withdrawn?.has(p.id.toLowerCase())) continue;
    const exact = remainingOwn.findIndex(({ raw }) => raw === p.raw && (raw || p.images?.length || (p.imageCount ?? 0) > 0));
    const idx = exact !== -1 ? exact : remainingOwn.findIndex(({ raw }) => matchesQueuedEntry(raw, p));
    if (idx !== -1) {
      claimedFullIndices.add(remainingOwn[idx].index);
      remainingOwn.splice(idx, 1);
    }
  }

  const restoredQueued = outbox
    .filter((e) => e.state === "sent" && e.queued === true && !opts.shownItemIds?.has(e.id) && !withdrawn?.has(e.id.toLowerCase()))
    .sort((a, b) => a.at - b.at);

  const verifiedIds = new Set<string>();
  const hiddenOutboxIds = new Set<string>();
  const unverifiedReverse: T[] = [];
  const dequeuedReverse: string[] = [];

  for (let i = restoredQueued.length - 1; i >= 0; i--) {
    const e = restoredQueued[i];
    if (opts.removingIds?.has(e.id)) {
      hiddenOutboxIds.add(e.id);
      continue;
    }
    const local = { raw: e.text, images: e.images, imageCount: e.imageCount };
    const exact = remainingOwn.findIndex(({ raw }) => raw === e.text && (raw || e.images.length || (e.imageCount ?? 0) > 0));
    const idx = exact !== -1
      ? exact
      : remainingOwn.findIndex(({ raw }) => Boolean(opts.matchInboxHandoff?.(raw, e)) || matchesQueuedEntry(raw, local));
    if (idx !== -1) {
      claimedFullIndices.add(remainingOwn[idx].index);
      remainingOwn.splice(idx, 1);
      verifiedIds.add(e.id);
      if (canShowQueueSurface) hiddenOutboxIds.add(e.id);
    } else if (opts.authoritative) {
      dequeuedReverse.push(e.id);
    } else {
      unverifiedReverse.push(e);
      if (canShowQueueSurface) hiddenOutboxIds.add(e.id);
    }
  }

  const full = opts.fullQueued ?? ownQueued;
  const unclaimedQueued = claimedFullIndices.size ? full.filter((_, index) => !claimedFullIndices.has(index)) : [...full];
  return {
    verifiedIds,
    unverifiedRestored: unverifiedReverse.reverse(),
    dequeuedIds: dequeuedReverse.reverse(),
    hiddenOutboxIds,
    unclaimedQueued,
  };
}

/** Promote `queueAccepted` entries that have left `ownQueued` (and are not mid-removal or withdrawn) to local `handoff` bubbles. */
export function promoteDequeuedToHandoff<T extends HandoffTrackable>(
  pending: readonly T[],
  ownQueued: readonly string[],
  now: number,
  withdrawnIds?: readonly string[],
  summaryRow = false,
): { nextPending: T[]; promotedIds: string[] } {
  if (summaryRow) return { nextPending: pending as T[], promotedIds: [] };
  const withdrawn = withdrawnIdSet(withdrawnIds);
  if (!pending.some((p) => p.queueAccepted && !p.removing && !withdrawn?.has(p.id.toLowerCase()))) {
    return { nextPending: pending as T[], promotedIds: [] };
  }
  const claimed = claimedInOwnQueue(pending, ownQueued);
  const promotedIds: string[] = [];
  let changed = false;
  const nextPending = pending.map((p) => {
    if (!p.queueAccepted || p.removing || withdrawn?.has(p.id.toLowerCase()) || claimed.has(p.id)) return p;
    changed = true;
    promotedIds.push(p.id);
    return {
      ...p,
      queueAccepted: false,
      queueing: false,
      queued: false,
      handoff: true,
      acceptedAt: now,
    };
  });
  return changed ? { nextPending, promotedIds } : { nextPending: pending as T[], promotedIds };
}

/** Pure render-time partition guaranteeing zero blackout frame between `Session.queued` clearing and state promotion. */
export function partitionPendingForRender<T extends HandoffTrackable>(
  pending: readonly T[],
  ownQueued: readonly string[],
  state: string,
  withdrawnIds?: readonly string[],
  summaryRow = false,
): {
  optimisticQueue: T[];
  shownPending: T[];
  inQueueIds: Set<string>;
  expiringPending: T[];
} {
  const withdrawn = withdrawnIdSet(withdrawnIds);
  const claimed = claimedInOwnQueue(pending, ownQueued);
  const optimisticQueue: T[] = [];
  const expiringPending: T[] = [];
  const inQueueIds = new Set<string>();
  const working = state === "working";
  for (const p of pending) {
    if (p.removing || withdrawn?.has(p.id.toLowerCase())) {
      inQueueIds.add(p.id);
      continue;
    }
    if (p.queueAccepted) {
      if (claimed.has(p.id)) inQueueIds.add(p.id);
      else if (summaryRow) {
        optimisticQueue.push(p);
        inQueueIds.add(p.id);
      }
      continue;
    }
    // Accepted non-queueing bubbles degrade to unconfirmed after SENT_GRACE_MS in both idle and working states;
    // optimistic queued sends degrade once the session becomes idle without QueuePanel claiming them.
    if (!p.posting && !p.waits && (!working || !p.queueing)) expiringPending.push(p);
    if (p.queueing && !p.waits && (p.posting || working || p.queued)) {
      optimisticQueue.push(p);
      inQueueIds.add(p.id);
    }
  }
  const shownPending = inQueueIds.size ? pending.filter((p) => !inQueueIds.has(p.id)) : [...pending];
  return { optimisticQueue, shownPending, inQueueIds, expiringPending };
}

/** The strip of an interactive Claude Code, whose session queue is empty: this page's sends, and what still waits from
 *  elsewhere or from before a reload (`waiting`, SessionCapabilities.queue_withdraw), in the order they go in. A waiting
 *  entry the server names by client_msg_id is positive queue evidence: a matching local row becomes `queued` even when
 *  the send reply carried no queue receipt. */
export function withWaitingInputs<T extends QueueEntry & Pick<HandoffTrackable, "posting" | "queued">>(
  optimistic: T[],
  waiting: readonly { client_msg_id: string; text: string }[] | undefined,
  known: ReadonlySet<string>,
): (T | WaitingEntry)[] {
  if (!waiting?.length) return optimistic;
  const ids = new Set(waiting.map((w) => w.client_msg_id));
  const local = new Map(optimistic.map((p) => [p.id, p]));
  let changed = false;
  const waitingRows: (T | WaitingEntry)[] = [];
  for (const { client_msg_id: id, text } of waiting) {
    const own = local.get(id);
    if (own) {
      if (own.queued !== true) changed = true;
      waitingRows.push(own.queued === true ? own : { ...own, queued: true });
    } else if (!known.has(id)) {
      changed = true;
      waitingRows.push({ id, raw: text, queued: true, posting: false });
    }
  }
  if (!changed) return optimistic;
  return [
    ...optimistic.filter((p) => !ids.has(p.id) && !p.posting),
    ...waitingRows,
    ...optimistic.filter((p) => !ids.has(p.id) && p.posting),
  ];
}

export interface WaitingEntry extends QueueEntry {
  queued: true;
  posting: false;
}
