// @vitest-environment jsdom
// The Resources page's first screen (#21789): today's tokens with the hub's pace (#21788) and without it, the
// computers' CPU and memory together with only the exceptions under them, and the quotas left in their tones.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Machine, MachineMetrics } from "../../lib/types";
import type { UsageHours } from "../../lib/usage-history";
import type { UsageAccount } from "../../lib/usage-windows";

const hub = vi.hoisted(() => ({ hours: null as unknown, accounts: [] as unknown[], features: [] as string[], liveRate: null as unknown }));
vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string, opts?: Parameters<typeof real.api>[1]) => {
      if (path.startsWith("/machines/live-rate")) {
        return hub.liveRate ? Promise.resolve(hub.liveRate) : Promise.reject(new real.ApiError(404, "not found", {}));
      }
      return real.api(path, opts);
    },
  };
});
vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return { ...real, useStore: <T,>(select: (s: { features: string[] }) => T): T => select({ features: hub.features }) };
});
vi.mock("../../lib/usage-history", async (orig) => ({
  ...(await orig<typeof import("../../lib/usage-history")>()),
  fetchUsageHours: () => (hub.hours ? Promise.resolve(hub.hours) : Promise.reject(new Error("an older hub"))),
}));
vi.mock("../../lib/usage-windows", async (orig) => ({
  ...(await orig<typeof import("../../lib/usage-windows")>()),
  useUsageWindows: () => hub.accounts,
}));
import { fleetOf, ResourcesSummary, windowName, type ResourcesSection } from "./ResourcesSummary";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const GB = 2 ** 30;
let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  // the chart measures its width
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  hub.hours = null;
  hub.accounts = [];
  hub.features = [];
  hub.liveRate = null;
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const machine = (id: string, online = true, cores = 8): Machine => ({ id, name: id, online, system: { cores, memory: 16 * GB } }) as Machine;
const metric = (id: string, cpu: number, memUsed: number, memTotal = 16 * GB, today = 0): MachineMetrics => ({
  machine_id: id,
  online: true,
  points: [],
  latest: { t: 1, cpu, mem_used: memUsed, mem_total: memTotal },
  usage: { today: { in: today, cache_read: today * 9, req: 3 }, per_minute: 1000, recent: [] },
});

async function show(machines: Machine[], metrics: MachineMetrics[], sections: ResourcesSection[] = [], opened: string[] = []) {
  await act(async () => root.render(<ResourcesSummary machines={machines} metrics={metrics} onSection={(s) => sections.push(s)} onMachine={(id) => opened.push(id)} />));
  await act(async () => {});
}

describe("computers together", () => {
  it("weighs CPU by cores, adds memory up, and lists only the busy and the offline ones", () => {
    const f = fleetOf(
      [machine("a", true, 8), machine("b", true, 24), machine("c", false)],
      [metric("a", 95, 10 * GB), metric("b", 15, 4 * GB, 48 * GB)],
    );
    expect(f.cpu).toBeCloseTo((95 * 8 + 15 * 24) / 32);
    expect(f.cores).toBe(32);
    expect(f.mem).toBeCloseTo((14 / 64) * 100);
    expect([f.online, f.total]).toEqual([2, 3]);
    expect(f.exceptions.map((e) => [e.id, e.level])).toEqual([["a", "critical"], ["c", "offline"]]);
    expect(f.exceptions[0].detail).toBe("CPU 95%");
  });

  it("says memory alone when only memory is high, and nothing when all are well", () => {
    expect(fleetOf([machine("a")], [metric("a", 10, 13.5 * GB)]).exceptions.map((e) => [e.level, e.detail])).toEqual([["warning", "内存 84%"]]);
    expect(fleetOf([machine("a")], [metric("a", 10, 2 * GB)]).exceptions).toEqual([]);
  });

  it("opens an exception's computer, and each card's title goes to its section", async () => {
    const sections: ResourcesSection[] = [];
    const opened: string[] = [];
    await show([machine("a"), machine("b", false)], [metric("a", 96, 2 * GB)], sections, opened);
    act(() => host.querySelector<HTMLButtonElement>('[data-rs-exception="critical"]')!.click());
    expect(opened).toEqual(["a"]);
    expect(host.querySelector('[data-rs-exception="offline"]')?.textContent).toContain("离线");
    for (const id of ["rs-today-title", "rs-computers-title"]) act(() => host.querySelector<HTMLButtonElement>(`#${id}`)!.click());
    expect(sections).toEqual(["tokens", "computers"]);
  });

  it("says all is normal when no computer is busy or offline, and not beside an exception", async () => {
    await show([machine("a")], [metric("a", 10, 2 * GB)]);
    expect(host.querySelector("[data-rs-all-normal]")?.textContent).toBe("一切正常");
    await show([machine("a"), machine("b", false)], [metric("a", 10, 2 * GB)]);
    expect(host.querySelector("[data-rs-all-normal]")).toBeNull();
    expect(host.querySelector('[data-rs-exception="offline"]')).not.toBeNull();
  });
});

describe("today's tokens", () => {
  const hours = (pace?: UsageHours["pace"]): UsageHours => ({
    zone: "UTC",
    hours: [
      { t: 0, date: "2026-12-02", hour: 23, cache_read: 5 },
      { t: 3600, date: "2026-12-03", hour: 0, cache_read: 400 },
      { t: 7200, date: "2026-12-03", hour: 1, cache_read: 600 },
    ],
    machines: [],
    total: {},
    stored: true,
    pace,
  });

  it("says today's tokens, the day's projection and how far ahead of a usual day it is (the hub's pace)", async () => {
    hub.hours = hours({ today: 1_200_000, usual_by_now: 1_000_000, usual_day: 3_000_000, projected: 3_200_000, days: 7, usual_hours: Array(24).fill(125_000) });
    await show([machine("a")], [metric("a", 10, 2 * GB, 16 * GB, 10)]);
    expect(host.querySelector("[data-rs-used]")?.textContent).toBe("1.2M");
    expect(host.querySelector("[data-rs-projected]")?.textContent).toBe("≈ 3.2M");
    const ahead = host.querySelector("[data-rs-ahead]")!;
    expect(ahead.getAttribute("data-rs-ahead")).toBe("20");
    expect(ahead.textContent).toContain("比平时同一时刻多 20%");
  });

  describe("drawn at a width", () => {
    beforeEach(() => {
      vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(600);
    });
    afterEach(() => {
      vi.restoreAllMocks();
    });
    const top = (sel: string) => parseFloat(host.querySelector<HTMLElement>(sel)!.style.top);

    it("puts the larger end value's label above its point and the smaller's below, so the two never cover each other", async () => {
      // a usual day larger than today's projection: its label goes above, the projection's below
      hub.hours = hours({ today: 1_000_000, usual_by_now: 1_200_000, usual_day: 3_300_000, projected: 3_200_000, days: 7, usual_hours: Array(24).fill(137_500) });
      await show([machine("a")], [metric("a", 10, 2 * GB)]);
      expect(top('[data-rs-end="usual"]')).toBeLessThan(top('[data-rs-end="projected"]') - 14);
      // and the other way round (a new page: the hours are read when it opens)
      act(() => root.unmount());
      root = createRoot(host);
      hub.hours = hours({ today: 1_200_000, usual_by_now: 1_000_000, usual_day: 3_000_000, projected: 3_100_000, days: 7, usual_hours: Array(24).fill(125_000) });
      await show([machine("a")], [metric("a", 10, 2 * GB)]);
      expect(top('[data-rs-end="projected"]')).toBeLessThan(top('[data-rs-end="usual"]') - 14);
    });

    it("reads the curves at the hour under the pointer, and with the arrow keys once it has focus", async () => {
      hub.hours = hours({ today: 1_000, usual_by_now: 1_000, usual_day: 24_000, projected: 24_000, days: 7, usual_hours: Array(24).fill(1_000) });
      await show([machine("a")], [metric("a", 10, 2 * GB)]);
      const chart = host.querySelector<HTMLElement>(".rs-chart")!;
      chart.getBoundingClientRect = () => ({ left: 0, top: 0, width: 600, height: 112, right: 600, bottom: 112, x: 0, y: 0, toJSON() {} });
      expect(host.querySelector(".rs-tip")).toBeNull();
      act(() => chart.dispatchEvent(new MouseEvent("pointermove", { bubbles: true, clientX: 300 })));
      // noon is after now (the hours end at 2:00): the projection's value (shaped as a usual rest of the day) and a usual day's
      expect(host.querySelector("[data-rs-read]")?.getAttribute("data-rs-read")).toBe("12");
      expect(host.querySelector(".rs-tip")?.textContent).toBe("12:00预计 11.5K平时 12K");
      expect(host.querySelector("[data-rs-end]")).toBeNull(); // the end labels step aside
      act(() => chart.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Home" })));
      expect(host.querySelector(".rs-tip")?.textContent).toBe("0:00已用 0平时 0");
      act(() => chart.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "ArrowRight" })));
      expect(host.querySelector("[data-rs-read]")?.getAttribute("data-rs-read")).toBe("1");
      act(() => chart.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Escape" })));
      expect(host.querySelector(".rs-tip")).toBeNull();
      expect(host.querySelector("[data-rs-end]")).not.toBeNull();
    });
  });

  it("without a pace (an older hub): today's hours added up, no projection", async () => {
    hub.hours = hours();
    await show([machine("a")], [metric("a", 10, 2 * GB, 16 * GB, 10)]);
    expect(host.querySelector("[data-rs-used]")?.textContent).toBe("1K");
    expect(host.querySelector("[data-rs-projected]")).toBeNull();
    expect(host.querySelector("[data-rs-ahead]")).toBeNull();
  });

  it("without the hours: the computers' cards added up", async () => {
    await show([machine("a"), machine("b")], [metric("a", 10, 2 * GB, 16 * GB, 10), metric("b", 10, 2 * GB, 16 * GB, 20)]);
    expect(host.querySelector("[data-rs-used]")?.textContent).toBe("300"); // (10 + 90) + (20 + 180)
  });

  it("integrates live output TPS and approximate RPM in TodayCard when machines_live_rate is supported, and hides them on older hubs", async () => {
    await show([machine("a")], [metric("a", 10, 2 * GB, 16 * GB, 10)]);
    expect(host.querySelector("[data-rs-live-tps]")).toBeNull();
    expect(host.querySelector("[data-rs-live-rpm]")).toBeNull();

    act(() => root.unmount());
    root = createRoot(host);
    hub.features = ["machines_live_rate"];
    hub.liveRate = {
      window_seconds: 180, bucket_seconds: 5, series_started_at: 1_788_480_000, series_ended_at: 1_788_480_180, generated_at: 1_788_480_182,
      state: "live", basis: "output", latest_tps: 88.4, avg_tps: 40, tpm: 2400, latest_rpm: 11, avg_rpm: 6, active_sessions: 2,
      points: [40, 88.4], rpm_points: [12, 24], sessions: [1, 2],
      machines: [{ machine: "a", name: "a", online: true, supported: true, state: "live", latest_tps: 88.4, avg_tps: 40, tpm: 2400, latest_rpm: 11, avg_rpm: 6, active_sessions: 2, output: 7200, requests: 18 }],
      models: [], launchers: [],
    };
    await show([machine("a")], [metric("a", 10, 2 * GB, 16 * GB, 10)]);
    const tps = host.querySelector<HTMLElement>("[data-rs-live-tps]")!;
    const rpm = host.querySelector<HTMLElement>("[data-rs-live-rpm]")!;
    expect(tps).not.toBeNull();
    expect(rpm).not.toBeNull();
    expect(tps.textContent).toContain("88");
    expect(tps.querySelector(".rs-live")).not.toBeNull();
    expect(rpm.textContent).toContain("~11");
    expect(tps.title).toContain("429");
  });
});

describe("subscription quotas", () => {
  const soon = new Date(Date.now() + 50 * 60_000).toISOString();
  const account = (id: string, windows: UsageAccount["windows"]): UsageAccount => ({ id, provider: "claude", name: id, windows, sampled_at: new Date().toISOString() });

  it("draws each window left in its tone, a reset time only on the ones running low, the tightest account first", async () => {
    hub.accounts = [
      account("calm", [{ label: "7d", window_minutes: 10080, used_percent: 30 }]),
      account("tight", [{ label: "5h", window_minutes: 300, used_percent: 86, resets_at: soon }, { label: "7d", window_minutes: 10080, used_percent: 41, resets_at: soon }]),
    ];
    await show([], []);
    const accounts = [...host.querySelectorAll("[data-rs-account]")].map((a) => a.getAttribute("data-rs-account"));
    expect(accounts).toEqual(["tight", "calm"]);
    const rows = [...host.querySelectorAll("[data-rs-account=tight] [data-rs-tone]")];
    expect(rows.map((r) => r.getAttribute("data-rs-tone"))).toEqual(["orange", "green"]);
    expect(rows[0].textContent).toContain("14%");
    expect(host.querySelector("[data-rs-account=tight]")?.textContent).toMatch(/后重置/);
    expect(host.querySelector("[data-rs-account=calm]")?.textContent).not.toMatch(/重置/);
  });

  it("groups the accounts by provider under its mark, the tightest group first, and marks each model pool's windows", async () => {
    const pool = (label: string, minutes: number, used: number, model: string) => ({ label, window_minutes: minutes, used_percent: used, model });
    hub.accounts = [
      { ...account("ultra", [pool("5h", 300, 0, "Claude and GPT models"), pool("5h", 300, 9, "Gemini Models"), pool("7d", 10080, 50, "Claude and GPT models")]), provider: "agy", account_label: "me@example.com" },
      { ...account("codex-pro", [{ label: "7d", window_minutes: 10080, used_percent: 3 }]), provider: "codex", account_label: "you@example.com" },
      { ...account("ultra-2", [pool("7d", 10080, 86, "Gemini Models")]), provider: "agy" },
    ];
    await show([], []);
    const groups = [...host.querySelectorAll<HTMLElement>("[data-rs-provider]")];
    expect(groups.map((g) => g.dataset.rsProvider)).toEqual(["antigravity", "codex"]);
    // several accounts: the provider's name and their count over their names; one: its own name beside the mark
    expect(groups[0].querySelector(".rs-group-head")?.textContent).toBe("Antigravity2 个账号");
    expect([...groups[0].querySelectorAll("[data-rs-account]")].map((a) => a.getAttribute("data-rs-account"))).toEqual(["ultra-2", "ultra"]);
    expect(groups[1].querySelector(".rs-group-head")?.textContent).toBe("codex-proyou@example.com");
    // the account's identity beside its name (the name is the plan for some providers, #29085)
    expect(host.querySelector("[data-rs-account=ultra] [data-rs-account-label]")?.textContent).toBe("me@example.com");
    expect(host.querySelector("[data-rs-account=ultra-2] [data-rs-account-label]")).toBeNull();
    expect(groups[0].querySelector(".rs-group-head [data-agent-mark]")).not.toBeNull();
    // a pool's windows together, each with the pool's mark and its span; the pool's whole name on hover
    const rows = [...host.querySelectorAll<HTMLElement>("[data-rs-account=ultra] .rs-window")];
    expect(rows.map((r) => r.title)).toEqual(["5 小时 · Claude and GPT models", "7 天 · Claude and GPT models", "5 小时 · Gemini Models"]);
    expect(rows.every((r) => r.querySelector("[data-agent-mark]"))).toBe(true);
    expect(rows[0].querySelector(".rs-window-name")?.textContent).toBe("5 小时Claude and GPT models"); // the span shown, the pool for a screen reader
  });

  it("shows a usage extension's headline and notice, and an account with only a notice", async () => {
    hub.accounts = [
      { ...account("pool", [{ label: "5h", window_minutes: 300, used_percent: 40 }]), provider: "codex", headline: "Highest 40% · mean 22%" },
      { ...account("down", []), provider: "codex", notice: "Unavailable: the gateway is updating" },
    ];
    await show([], []);
    expect(host.querySelector("[data-rs-account=pool] [data-rs-headline]")?.textContent).toBe("Highest 40% · mean 22%");
    expect(host.querySelector("[data-rs-account=down] [data-rs-notice]")?.textContent).toBe("Unavailable: the gateway is updating");
    expect(host.querySelectorAll("[data-rs-account=down] .rs-window")).toHaveLength(0);
  });

  it("has no card without an account, and no computers card without a computer", async () => {
    await show([], []);
    expect(host.querySelector(".rs-quotas")).toBeNull();
    expect(host.querySelector(".rs-computers")).toBeNull();
    expect(host.querySelector(".rs-today")).not.toBeNull();
  });

  it("names windows in words", () => {
    expect(windowName({ label: "5h", window_minutes: 300, used_percent: 0 })).toBe("5 小时");
    expect(windowName({ label: "7d", window_minutes: 10080, used_percent: 0 })).toBe("7 天");
    expect(windowName({ label: "7d", window_minutes: 10080, used_percent: 0, model: "opus" })).toBe("7 天 · opus");
    expect(windowName({ label: "x", window_minutes: 0, used_percent: 0, title: "Daily" })).toBe("Daily");
  });
});
