import { useEffect, useSyncExternalStore } from "react";
import { getToken, isAppTooOld, onClientCompatRefusal } from "../lib/api";
import type { ReviewSnapshotSummary } from "./review-client";
import { listReviewShares } from "./review-list";

const POLL_MS = 45_000;

let unreadTotal = 0;
let cachedReviews: ReviewSnapshotSummary[] = [];
let listeners = new Set<() => void>();
let inFlight: Promise<void> | null = null;
let mountCount = 0;
let pollTimer: ReturnType<typeof setInterval> | null = null;
let offCompat: (() => void) | null = null;

function stopPollTimer() {
  if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
}

function notifyListeners() {
  for (const fn of listeners) fn();
}

export function sumUnreadReviewComments(reviews: readonly ReviewSnapshotSummary[] | undefined): number {
  if (!Array.isArray(reviews)) return 0;
  let total = 0;
  for (const r of reviews) {
    if (r.status === "revoked" || r.status === "expired") continue;
    total += Math.max(0, Number(r.unread_comment_count) || 0);
  }
  return total;
}

export function setReviewsUnreadCount(next: number) {
  const normalized = Math.max(0, Math.floor(next) || 0);
  if (normalized === unreadTotal) return;
  unreadTotal = normalized;
  notifyListeners();
}

export function setReviewSnapshotsCache(reviews: ReviewSnapshotSummary[]) {
  cachedReviews = reviews;
  unreadTotal = sumUnreadReviewComments(reviews);
  notifyListeners();
}

export function resetReviewsUnreadForTest() {
  unreadTotal = 0;
  cachedReviews = [];
  inFlight = null;
  notifyListeners();
}

export async function refreshReviewsUnread(): Promise<void> {
  if (!getToken()) {
    if (unreadTotal !== 0 || cachedReviews.length > 0) {
      cachedReviews = [];
      unreadTotal = 0;
      notifyListeners();
    }
    return;
  }
  if (isAppTooOld()) return;
  if (inFlight) return inFlight;
  inFlight = listReviewShares()
    .then((res) => {
      if (Array.isArray(res?.reviews)) {
        setReviewSnapshotsCache(res.reviews);
      }
    })
    .catch(() => {
      // Non-fatal: keep last known badge count across transient network blips.
    })
    .finally(() => {
      inFlight = null;
    });
  return inFlight;
}

function handleVisibilityOrFocus() {
  if (typeof document === "undefined" || document.visibilityState !== "hidden") {
    void refreshReviewsUnread();
  }
}

function useReviewLifecycle() {
  useEffect(() => {
    mountCount++;
    if (mountCount === 1) {
      void refreshReviewsUnread();
      if (typeof window !== "undefined") {
        window.addEventListener("focus", handleVisibilityOrFocus);
      }
      if (typeof document !== "undefined") {
        document.addEventListener("visibilitychange", handleVisibilityOrFocus);
      }
      if (!isAppTooOld()) {
        pollTimer = setInterval(() => {
          if (isAppTooOld()) {
            stopPollTimer();
            return;
          }
          if (typeof document === "undefined" || document.visibilityState !== "hidden") {
            void refreshReviewsUnread();
          }
        }, POLL_MS);
      }
      offCompat = onClientCompatRefusal((refusal) => {
        if (refusal.code === "app_too_old") stopPollTimer();
      });
    }
    return () => {
      mountCount--;
      if (mountCount === 0) {
        stopPollTimer();
        offCompat?.();
        offCompat = null;
        if (typeof window !== "undefined") {
          window.removeEventListener("focus", handleVisibilityOrFocus);
        }
        if (typeof document !== "undefined") {
          document.removeEventListener("visibilitychange", handleVisibilityOrFocus);
        }
      }
    };
  }, []);
}

export function useReviewsUnread(): number {
  const count = useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    () => unreadTotal,
    () => 0,
  );
  useReviewLifecycle();
  return count;
}

const EMPTY_REVIEWS: ReviewSnapshotSummary[] = [];

export function useReviewSnapshots(): ReviewSnapshotSummary[] {
  const list = useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    () => cachedReviews,
    () => EMPTY_REVIEWS,
  );
  useReviewLifecycle();
  return list;
}
