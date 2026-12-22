// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { uIPlacementManagerID, uIPlacementScope } from "../../../lib/ui-placements-wire";
import {
  dismissRecommendationDigest,
  getDismissedRecommendationDigest,
  isRecommendationDigestDismissed,
  OVERALL_ADOPTION_DISMISS_STORAGE_KEY,
  resetDismissFallbackForTests,
  useDismissedRecommendationDigest,
} from "./overall-adoption-dismiss";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const originalLocalStorageDescriptor = Object.getOwnPropertyDescriptor(window, "localStorage");
let localStorageBlocked = false;

function blockLocalStorageGetter(): void {
  localStorageBlocked = true;
  Object.defineProperty(window, "localStorage", {
    configurable: true,
    get() {
      throw new DOMException("Storage access is blocked", "SecurityError");
    },
  });
}

function restoreLocalStorageGetter(): void {
  if (!localStorageBlocked) return;
  if (originalLocalStorageDescriptor) {
    Object.defineProperty(window, "localStorage", originalLocalStorageDescriptor);
  } else {
    Reflect.deleteProperty(window, "localStorage");
  }
  localStorageBlocked = false;
}

describe("overall-adoption-dismiss local persistence (#38412)", () => {
  const ownerA = { hub_scope: "hub-a", manager_id: uIPlacementManagerID("m-1") };
  const ownerB = { hub_scope: "hub-b", manager_id: uIPlacementManagerID("m-1") };
  const ownerA2 = { hub_scope: "hub-a", manager_id: uIPlacementManagerID("m-2") };
  const regular = uIPlacementScope("web:regular");
  const compact = uIPlacementScope("web:compact");

  let activeRoot: Root | null = null;
  let activeHost: HTMLDivElement | null = null;

  function DismissedProbe({ digest }: { digest: string }) {
    const dismissed = useDismissedRecommendationDigest(ownerA, regular, digest);
    return createElement("span", null, dismissed ? "dismissed" : "visible");
  }

  function mountProbe(digest: string): { root: Root; host: HTMLDivElement } {
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    activeRoot = root;
    activeHost = host;
    act(() => root.render(createElement(DismissedProbe, { digest })));
    return { root, host };
  }

  beforeEach(() => {
    resetDismissFallbackForTests();
    localStorage.clear();
  });

  afterEach(() => {
    if (activeRoot) act(() => activeRoot?.unmount());
    activeRoot = null;
    activeHost?.remove();
    activeHost = null;
    vi.restoreAllMocks();
    restoreLocalStorageGetter();
    resetDismissFallbackForTests();
    localStorage.clear();
  });

  it("keys dismissal strictly by (hubScope, ownerManagerId, scope, digest) and resurfaces on new digest", () => {
    expect(isRecommendationDigestDismissed(ownerA, regular, "digest-1")).toBe(false);
    expect(localStorage.getItem(OVERALL_ADOPTION_DISMISS_STORAGE_KEY)).toBeNull();

    dismissRecommendationDigest(ownerA, regular, "digest-1");
    expect(isRecommendationDigestDismissed(ownerA, regular, "digest-1")).toBe(true);
    expect(getDismissedRecommendationDigest(ownerA, regular)).toBe("digest-1");

    // Different digest resurfaces automatically.
    expect(isRecommendationDigestDismissed(ownerA, regular, "digest-2")).toBe(false);

    // Different scope, hub_scope, or owner manager_id remain unaffected.
    expect(isRecommendationDigestDismissed(ownerA, compact, "digest-1")).toBe(false);
    expect(isRecommendationDigestDismissed(ownerB, regular, "digest-1")).toBe(false);
    expect(isRecommendationDigestDismissed(ownerA2, regular, "digest-1")).toBe(false);

    // Dismissing a newer digest replaces the older digest for the same tuple cleanly.
    dismissRecommendationDigest(ownerA, regular, "digest-2");
    expect(isRecommendationDigestDismissed(ownerA, regular, "digest-2")).toBe(true);
    expect(isRecommendationDigestDismissed(ownerA, regular, "digest-1")).toBe(false);
  });

  it("handles malformed storage data safely without throwing", () => {
    localStorage.setItem(OVERALL_ADOPTION_DISMISS_STORAGE_KEY, "{not-valid-json");
    expect(isRecommendationDigestDismissed(ownerA, regular, "digest-1")).toBe(false);
    dismissRecommendationDigest(ownerA, regular, "digest-1");
    expect(isRecommendationDigestDismissed(ownerA, regular, "digest-1")).toBe(true);
  });

  it("renders without throwing when the localStorage getter is blocked and keeps dismissal in session memory", () => {
    blockLocalStorageGetter();
    expect(() => getDismissedRecommendationDigest(ownerA, regular)).not.toThrow();

    const { root, host } = mountProbe("digest-1");
    expect(host.textContent).toBe("visible");

    expect(() => {
      act(() => dismissRecommendationDigest(ownerA, regular, "digest-1"));
    }).not.toThrow();
    expect(host.textContent).toBe("dismissed");
    expect(getDismissedRecommendationDigest(ownerA, regular)).toBe("digest-1");

    // A changed recommendation digest must surface again even without persistent storage.
    act(() => root.render(createElement(DismissedProbe, { digest: "digest-2" })));
    expect(host.textContent).toBe("visible");
  });

  it("keeps the current digest dismissed when setItem throws QuotaExceededError and resurfaces a new digest", () => {
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Quota exceeded", "QuotaExceededError");
    });

    const { root, host } = mountProbe("digest-1");
    act(() => dismissRecommendationDigest(ownerA, regular, "digest-1"));
    expect(setItem).toHaveBeenCalled();
    expect(host.textContent).toBe("dismissed");
    expect(getDismissedRecommendationDigest(ownerA, regular)).toBe("digest-1");

    // A notification-triggered reread must not resurrect the stale persisted map.
    act(() => dismissRecommendationDigest(ownerB, regular, "digest-b"));
    expect(host.textContent).toBe("dismissed");

    act(() => root.render(createElement(DismissedProbe, { digest: "digest-2" })));
    expect(host.textContent).toBe("visible");
  });

  it("follows cross-tab storage updates and another tab's clear", () => {
    const { host } = mountProbe("digest-1");
    expect(host.textContent).toBe("visible");

    const tupleKey = `${ownerA.hub_scope}\u001f${ownerA.manager_id}\u001f${regular}`;
    const raw = JSON.stringify({ [tupleKey]: "digest-1" });
    act(() => {
      localStorage.setItem(OVERALL_ADOPTION_DISMISS_STORAGE_KEY, raw);
      window.dispatchEvent(new StorageEvent("storage", { key: OVERALL_ADOPTION_DISMISS_STORAGE_KEY, newValue: raw }));
    });
    expect(host.textContent).toBe("dismissed");

    act(() => {
      localStorage.clear();
      window.dispatchEvent(new StorageEvent("storage", { key: null, newValue: null }));
    });
    expect(host.textContent).toBe("visible");
  });
});
