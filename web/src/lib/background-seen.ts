// Per-manager monotonic merge for detached-surface read watermarks (assistant.background_seen, #24004).
// Imported only by lazy views (BackgroundActivity, Routines, RoutinesAttentionSection) so it adds 0 B to the first screen.
import type { BackgroundSeen } from "./notifications-timeline";
import { shownManager } from "./manager-choice";
import { applyBackgroundSeen, setBackgroundSeenMerger } from "./store";

const byManager = new Map<string, BackgroundSeen>();

function isoParts(ts?: string): { ms: number; subMs: string } | undefined {
  if (!ts) return undefined;
  const ms = Date.parse(ts);
  if (!Number.isFinite(ms)) return undefined;
  const frac = /\.(\d+)(?:Z|[+-]\d{2}:?\d{2})?$/i.exec(ts.trim())?.[1] ?? "";
  return { ms, subMs: frac.slice(3, 9).padEnd(6, "0") };
}

/** Compares two RFC3339 / ISO timestamps preserving sub-millisecond fractional digits up to nanoseconds. */
export function compareISO(a?: string, b?: string): number {
  const pa = isoParts(a);
  const pb = isoParts(b);
  if (!pa && !pb) return 0;
  if (!pa) return -1;
  if (!pb) return 1;
  if (pa.ms !== pb.ms) return pa.ms < pb.ms ? -1 : 1;
  return pa.subMs < pb.subMs ? -1 : pa.subMs > pb.subMs ? 1 : 0;
}

export function maxISO(a?: string, b?: string): string | undefined {
  const pa = isoParts(a);
  const pb = isoParts(b);
  if (pa && pb) return compareISO(a, b) >= 0 ? a : b;
  return pa ? a : pb ? b : undefined;
}

function mergeSessionSeen(
  prev?: Record<string, string>,
  next?: Record<string, string>,
): Record<string, string> | undefined {
  if (!prev && !next) return undefined;
  const out: Record<string, string> = {};
  let changed = !prev;
  if (prev) {
    for (const [sid, ts] of Object.entries(prev)) {
      if (isoParts(ts)) out[sid] = ts;
    }
  }
  if (next) {
    for (const [sid, ts] of Object.entries(next)) {
      const merged = maxISO(out[sid], ts);
      if (merged && merged !== out[sid]) {
        out[sid] = merged;
        changed = true;
      }
    }
  }
  const keys = Object.keys(out);
  if (!keys.length) return undefined;
  if (!changed && prev && keys.length === Object.keys(prev).length) return prev;
  return out;
}

/** Returns the effective Main Chat seen watermark for a specific conversation ID (never leaking across Main Chat switches). */
export function mainSeenForSession(seen: BackgroundSeen | undefined, sessionId: string): string | undefined {
  if (!seen || !sessionId) return undefined;
  return seen.main_seen_by_session?.[sessionId];
}

/** Monotonically merges `next` into `manager`'s stored watermarks, preserving whichever surface `next` omits. */
export function keepBackgroundSeen(manager: string, next?: BackgroundSeen): BackgroundSeen | undefined {
  const prev = byManager.get(manager);
  if (!next) return prev;
  const main_seen_at = maxISO(prev?.main_seen_at, next.main_seen_at);
  const main_seen_by_session = mergeSessionSeen(prev?.main_seen_by_session, next.main_seen_by_session);
  const routines_seen_at = maxISO(prev?.routines_seen_at, next.routines_seen_at);
  if (!main_seen_at && !main_seen_by_session && !routines_seen_at) return prev;
  if (
    prev &&
    prev.main_seen_at === main_seen_at &&
    prev.main_seen_by_session === main_seen_by_session &&
    prev.routines_seen_at === routines_seen_at
  ) {
    return prev;
  }
  const merged: BackgroundSeen = {
    ...(main_seen_at ? { main_seen_at } : {}),
    ...(main_seen_by_session ? { main_seen_by_session } : {}),
    ...(routines_seen_at ? { routines_seen_at } : {}),
  };
  byManager.set(manager, merged);
  return merged;
}

setBackgroundSeenMerger(keepBackgroundSeen, () => byManager.clear());

/** Records a detached-surface seen watermark for `manager`, updating live store state only if `manager` is currently shown. */
export function acceptBackgroundSeen(manager: string, seen?: BackgroundSeen) {
  if (!seen) return;
  const hasValue = Boolean(
    isoParts(seen.main_seen_at) ||
    isoParts(seen.routines_seen_at) ||
    (seen.main_seen_by_session && Object.values(seen.main_seen_by_session).some((ts) => Boolean(isoParts(ts)))),
  );
  if (!hasValue) return;
  const target = manager || shownManager();
  applyBackgroundSeen(target, (current) => {
    if (current) keepBackgroundSeen(target, current);
    return keepBackgroundSeen(target, seen);
  });
}
