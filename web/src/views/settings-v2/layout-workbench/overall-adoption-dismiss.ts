// Local dismiss-by-digest persistence for overall layout recommendation updates (#38412).
// Records only `(hubScope, ownerManagerId, scope) -> digest` on explicit user dismissal;
// never writes on mount or render, and automatically resurfaces when `recommendation.digest` changes.
import { useSyncExternalStore } from "react";
import { browserStorage } from "../../../lib/compatibility";
import type { UIPlacementOwnerRef, UIPlacementScope } from "../../../lib/ui-placements-wire";

export const OVERALL_ADOPTION_DISMISS_STORAGE_KEY = "persona.ui-layout.dismissed-recommendations.v1";

type DismissMap = Record<string, string>;

const listeners = new Set<() => void>();
let storageListenerInstalled = false;
// Dismissals whose persistence was refused (blocked storage getter, quota or read-only writes).
// Session-local only; a successful write or a cross-tab storage event makes storage authoritative again.
let memoryFallback: DismissMap = {};

function notify() {
  for (const listener of listeners) listener();
}

function installStorageListener() {
  if (storageListenerInstalled || typeof window === "undefined") return;
  storageListenerInstalled = true;
  window.addEventListener("storage", (event) => {
    if (event.key === null || event.key === OVERALL_ADOPTION_DISMISS_STORAGE_KEY) {
      // Another tab's write or clear is the authoritative persisted state.
      memoryFallback = {};
      notify();
    }
  });
}

function dismissKey(owner: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id">, scope: UIPlacementScope): string {
  return `${owner.hub_scope}\u001f${owner.manager_id}\u001f${scope}`;
}

function readStoredDismissMap(storage: Storage | null): DismissMap {
  if (!storage) return {};
  try {
    const raw = storage.getItem(OVERALL_ADOPTION_DISMISS_STORAGE_KEY);
    if (!raw) return {};
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
    const out: DismissMap = {};
    for (const [k, v] of Object.entries(parsed)) {
      if (typeof v === "string" && v.length > 0) out[k] = v;
    }
    return out;
  } catch {
    return {};
  }
}

function readDismissMap(): DismissMap {
  return { ...readStoredDismissMap(browserStorage()), ...memoryFallback };
}

function writeDismissMap(next: DismissMap, key: string, digest: string): void {
  const storage = browserStorage();
  if (!storage) {
    memoryFallback[key] = digest;
    return;
  }
  try {
    storage.setItem(OVERALL_ADOPTION_DISMISS_STORAGE_KEY, JSON.stringify(next));
    delete memoryFallback[key];
  } catch {
    // Quota or read-only storage: keep the dismissal for this session instead of rereading the stale map.
    memoryFallback[key] = digest;
  }
}

/** Test-only: drop session-local fallbacks so cases do not share state. */
export function resetDismissFallbackForTests(): void {
  memoryFallback = {};
}

export function getDismissedRecommendationDigest(
  owner: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id"> | undefined,
  scope: UIPlacementScope,
): string | null {
  if (!owner?.hub_scope || !owner.manager_id) return null;
  const map = readDismissMap();
  return map[dismissKey(owner, scope)] ?? null;
}

export function isRecommendationDigestDismissed(
  owner: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id"> | undefined,
  scope: UIPlacementScope,
  digest: string | undefined,
): boolean {
  if (!owner || !digest) return false;
  return getDismissedRecommendationDigest(owner, scope) === digest;
}

export function dismissRecommendationDigest(
  owner: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id">,
  scope: UIPlacementScope,
  digest: string,
): void {
  if (!owner.hub_scope || !owner.manager_id || !digest) return;
  const map = readDismissMap();
  const key = dismissKey(owner, scope);
  if (map[key] === digest) return;
  map[key] = digest;
  writeDismissMap(map, key, digest);
  notify();
}

function subscribe(listener: () => void): () => void {
  installStorageListener();
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** React hook returning true when the given `(owner, scope, digest)` has been dismissed locally. */
export function useDismissedRecommendationDigest(
  owner: Pick<UIPlacementOwnerRef, "hub_scope" | "manager_id"> | undefined,
  scope: UIPlacementScope,
  digest: string | undefined,
): boolean {
  const dismissedDigest = useSyncExternalStore(
    subscribe,
    () => getDismissedRecommendationDigest(owner, scope),
    () => null,
  );
  return Boolean(digest && dismissedDigest === digest);
}
