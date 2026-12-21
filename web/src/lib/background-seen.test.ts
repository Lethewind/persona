// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { chooseManager, resetManagerChoice } from "./manager-choice";
import { getState, refreshAssistant, reset } from "./store";

beforeEach(() => {
  reset();
  resetManagerChoice();
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.resetModules();
});

describe("background-seen lazy registration and precision (#24004)", () => {
  it("seeds existing profile watermarks when the lazy module loads so stale profiles cannot regress or drop fields", async () => {
    let stale = false;
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response(JSON.stringify(
      stale
        ? {
            manager: "mgr-seed",
            machine_id: "mac",
            main: "main-1",
            conversations: [],
            background_seen: { main_seen_at: "2026-12-19T02:00:00Z" },
          }
        : {
            manager: "mgr-seed",
            machine_id: "mac",
            main: "main-1",
            conversations: [],
            background_seen: {
              main_seen_at: "2026-12-19T05:00:00Z",
              main_seen_by_session: { "main-1": "2026-12-19T05:00:00.000222Z" },
              routines_seen_at: "2026-12-19T03:00:00Z",
            },
          },
    ), { status: 200, headers: { "Content-Type": "application/json" } }))));

    chooseManager("mgr-seed");
    await refreshAssistant();
    expect(getState().assistant?.background_seen?.main_seen_at).toBe("2026-12-19T05:00:00Z");
    expect(getState().assistant?.background_seen?.routines_seen_at).toBe("2026-12-19T03:00:00Z");

    // Dynamically import the lazy module AFTER the initial profile was already loaded into store.
    const { compareISO, mainSeenForSession } = await import("./background-seen");
    expect(compareISO("2026-12-19T05:00:00.000222Z", "2026-12-19T05:00:00.000111Z")).toBeGreaterThan(0);
    expect(mainSeenForSession(getState().assistant?.background_seen, "main-1")).toBe("2026-12-19T05:00:00.000222Z");
    expect(mainSeenForSession(getState().assistant?.background_seen, "main-2")).toBeUndefined();

    // Now apply a stale profile with an older main watermark and omitted routines watermark.
    stale = true;
    await refreshAssistant();
    expect(getState().assistant?.background_seen).toEqual({
      main_seen_at: "2026-12-19T05:00:00Z",
      main_seen_by_session: { "main-1": "2026-12-19T05:00:00.000222Z" },
      routines_seen_at: "2026-12-19T03:00:00Z",
    });
  });
});
