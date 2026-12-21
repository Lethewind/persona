// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { formatDate, t } from "../../i18n";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import type { MachineUsage, UsageRange } from "../../lib/tokens";
import { UsageSection } from "./UsageSection";

// the providers' names (#5029), without a read of the model configuration among the usage reads
const providerNames = vi.hoisted(() => ({ list: [] as { name: string; display_name?: string }[] }));
const storeFake = vi.hoisted(() => ({
  features: [] as string[],
  machines: [] as { id: string; manager?: string }[],
}));
vi.mock("../../lib/provider-names", async (original) => ({ ...(await original<typeof import("../../lib/provider-names")>()), useProviderNames: () => providerNames.list }));
vi.mock("../../lib/store", () => ({
  useStore: <T,>(select: (s: typeof storeFake) => T): T => select(storeFake),
}));

const usage: MachineUsage = {
  machine_id: "computer-a", online: true, range: "24h", step: 600,
  points: [{ t: 1_788_480_000, in: 100, out: 23, req: 4 }],
  total: { in: 100, out: 23, req: 4 },
  models: [{ name: "model-a", in: 60 }, { name: "model-b", in: 40 }],
  launchers: [{ name: "launcher-a", in: 60 }, { name: "launcher-b", in: 30 }, { name: "", in: 10 }],
  launchers_known: true,
};
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), {
  status, headers: { "Content-Type": "application/json" },
});
type Read = { url: URL; headers: Headers; signal: AbortSignal; resolve: (response: Response) => void };
let reads: Read[];
let root: Root;
let host: HTMLDivElement;
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const total = () => host.querySelector("dl dd")?.textContent;
const section = () => host.querySelector('[data-testid="machine-usage"]')!;
const select = (index: number) => host.querySelectorAll<HTMLSelectElement>("select")[index];
const options = (index: number) => [...select(index).options].map((o) => o.value);
const button = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label)!;
const rangeButton = (range: UsageRange) => button(t(`machines-usage.range_${range}`));
const retryButton = () => button(t("machines-usage.retry"));
const render = async (mid = "computer-a", manager?: string) => {
  await act(async () => root.render(<UsageSection mid={mid} manager={manager} heading={(right) => <header>{right}</header>} />));
  await flush();
};
const answer = async (read: Read, response: Response) => {
  await act(async () => read.resolve(response));
  await flush();
};
const report = (overrides: Partial<MachineUsage> = {}) => json({ usage: { ...usage, ...overrides } });
const clickRange = async (range: UsageRange) => { await act(async () => rangeButton(range).click()); await flush(); };
const choose = async (index: number, value: string) => {
  await act(async () => {
    const control = select(index);
    control.value = value;
    control.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush();
};
const retry = async () => { await act(async () => retryButton().click()); await flush(); };
const visible = async (state: DocumentVisibilityState = "visible") => {
  Object.defineProperty(document, "visibilityState", { configurable: true, value: state });
  await act(async () => document.dispatchEvent(new Event("visibilitychange")));
  await flush();
};
const ready = async () => { await render(); await answer(reads[0], report()); expect(total()).toBe("123"); };

beforeEach(() => {
  vi.useFakeTimers();
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(640);
  reads = [];
  providerNames.list = [];
  storeFake.features = [];
  storeFake.machines = [];
  resetManagerChoice();
  // Keep late responses deliverable after abort, exercising ownership beyond cooperative cancellation.
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new Promise<Response>((resolve) => {
    reads.push({ url: new URL(url, "http://localhost"), headers: new Headers(init.headers), signal: init.signal!, resolve });
  })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("scope replacement through UsageSection and the REST client", () => {
  it.each([
    ["range", "7d"], ["model", "model-b"], ["launcher", "launcher-b"], ["launcher", ""],
  ])("hides the previous report during a failed %s replacement (%s) and retries the selected scope", async (filter, value) => {
    await ready();
    const catalogs = [options(0), options(1)];
    if (filter === "range") await clickRange(value as UsageRange);
    else await choose(filter === "model" ? 0 : 1, value);
    const failed = reads.at(-1)!;
    expect(failed.url.pathname).toBe("/api/v1/machines/computer-a/usage");
    expect(failed.url.searchParams.get(filter)).toBe(value === "" ? "-" : value);
    expect(total()).toBeUndefined();
    expect(host.querySelector('svg[role="img"]')).toBeNull();
    expect(section().getAttribute("aria-busy")).toBe("true");
    expect([options(0), options(1)]).toEqual(catalogs);
    expect(select(0).disabled || select(1).disabled).toBe(false);
    await answer(failed, json({ error: "Synthetic usage read failed" }, 503));
    expect(total()).toBeUndefined();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Synthetic usage read failed");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("HTTP 503");
    expect(host.textContent).not.toContain(t("machines-usage.stale_report"));
    expect(retryButton().disabled).toBe(false);
    await retry();
    expect(retryButton().disabled).toBe(true);
    expect(reads.at(-1)!.url.href).toBe(failed.url.href);
    await answer(reads.at(-1)!, report({ range: filter === "range" ? "7d" : "24h", total: { in: 4, out: 2 } }));
    expect(total()).toBe("6");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(section().getAttribute("aria-busy")).toBe("false");
    expect(host.querySelectorAll('svg[role="img"]')).toHaveLength(2);
  });

  it("keeps both filters in the scope and allows changing another selector after a failure", async () => {
    await ready();
    await choose(0, "model-b");
    await answer(reads.at(-1)!, report({ total: { in: 50 } }));
    await choose(1, "launcher-b");
    expect(total()).toBeUndefined();
    expect(reads.at(-1)!.url.searchParams.get("model")).toBe("model-b");
    expect(reads.at(-1)!.url.searchParams.get("launcher")).toBe("launcher-b");
    await answer(reads.at(-1)!, json({ error: "Synthetic combined read failed" }, 500));
    await choose(0, "model-a");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(reads.at(-1)!.url.searchParams.get("launcher")).toBe("launcher-b");
    await answer(reads.at(-1)!, report({ total: { in: 8 } }));
    expect(total()).toBe("8");
  });

  it("retires reports, catalogs, errors and requests when the actual machine prop changes", async () => {
    await ready();
    await clickRange("7d");
    const retired = reads.at(-1)!;
    await render("computer-b");
    expect(retired.signal.aborted).toBe(true);
    expect(total()).toBeUndefined();
    expect(options(0)).not.toContain("model-a");
    const current = reads.at(-1)!;
    expect(current.url.pathname).toBe("/api/v1/machines/computer-b/usage");
    await answer(current, json({ error: "Synthetic computer read failed" }, 500));
    await answer(retired, report({ range: "7d", total: { in: 999 } }));
    expect(total()).toBeUndefined();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Synthetic computer read failed");
    await retry();
    await answer(reads.at(-1)!, report({ machine_id: "computer-b", models: [{ name: "model-c" }], total: { in: 9 } }));
    expect(total()).toBe("9");
    expect(options(0)).toContain("model-c");
    expect(options(0)).not.toContain("model-a");
    await render("computer-c");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    await answer(reads.at(-1)!, json({ error: "Synthetic old hub" }, 404));
    await render("computer-a");
    expect(host.textContent).not.toContain(t("machines-usage.old_hub"));
    await answer(reads.at(-1)!, report());
    expect(total()).toBe("123");
  });

  it("exposes an initial failure and retry without disabling filter recovery", async () => {
    await render();
    expect(host.querySelector('[role="status"]')).not.toBeNull();
    await answer(reads[0], json({ error: "Synthetic initial read failed" }, 500));
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Synthetic initial read failed");
    expect(select(0).disabled).toBe(false);
    await retry();
    await answer(reads.at(-1)!, report());
    expect(total()).toBe("123");
  });

  it("keeps a selected option visible when a successful cross-filter catalog no longer contains it", async () => {
    await ready();
    await choose(0, "model-b");
    await choose(1, "launcher-b");
    await answer(reads.at(-1)!, report({ models: [], launchers: [], total: {} }));
    expect(total()).toBe("0");
    expect(select(0).value).toBe("model-b");
    expect(select(1).value).toBe("launcher-b");
    await choose(0, "\u0000all");
    expect(reads.at(-1)!.url.searchParams.has("model")).toBe(false);
    expect(reads.at(-1)!.url.searchParams.get("launcher")).toBe("launcher-b");
  });
});

describe("polling, ordering and compatibility", () => {
  it.each(["24h", "1h"] as const)("retains only same-scope data with explicit stale error and recovers on the %s poll", async (range) => {
    await ready();
    if (range === "1h") { await clickRange(range); await answer(reads.at(-1)!, report({ range })); }
    const count = reads.length;
    const interval = range === "1h" ? 20_000 : 60_000;
    await act(async () => vi.advanceTimersByTime(interval - 1));
    expect(reads).toHaveLength(count);
    await act(async () => vi.advanceTimersByTime(1));
    await answer(reads.at(-1)!, json({ error: "Synthetic poll failed" }, 503));
    expect(total()).toBe("123");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain(t("machines-usage.stale_report"));
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Synthetic poll failed");
    await retry();
    expect(total()).toBe("123");
    await answer(reads.at(-1)!, report({ range, total: { in: 12 } }));
    expect(total()).toBe("12");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    await act(async () => vi.advanceTimersByTime(interval));
    await answer(reads.at(-1)!, report({ range, total: { in: 15 } }));
    expect(total()).toBe("15");
  });

  it.each([200, 500, 404])("ignores a retired scope's late HTTP %s including its completion while the replacement is pending", async (status) => {
    await ready();
    await clickRange("7d");
    const retired = reads.at(-1)!;
    await clickRange("1h");
    const current = reads.at(-1)!;
    expect(retired.signal.aborted).toBe(true);
    await answer(retired, status === 200 ? report({ range: "7d", models: [{ name: "retired-model" }] }) : json({ error: "Retired failure" }, status));
    expect(total()).toBeUndefined();
    expect(section().getAttribute("aria-busy")).toBe("true");
    expect(host.textContent).not.toContain("Retired failure");
    expect(host.textContent).not.toContain(t("machines-usage.old_hub"));
    expect(options(0)).not.toContain("retired-model");
    await answer(current, report({ range: "1h", total: { in: 11 } }));
    expect(total()).toBe("11");
  });

  it.each([200, 500, 404])("orders overlapping same-scope refreshes even when the old HTTP %s ignores abort", async (status) => {
    await ready();
    await visible();
    const retired = reads.at(-1)!;
    await visible();
    const current = reads.at(-1)!;
    await answer(current, report({ total: { in: 14 } }));
    await answer(retired, status === 200 ? report({ total: { in: 999 } }) : json({ error: "Retired poll failure" }, status));
    expect(total()).toBe("14");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.textContent).not.toContain(t("machines-usage.old_hub"));
    expect(section().getAttribute("aria-busy")).toBe("false");
  });

  it("does not clear the current failure when an older same-scope success arrives", async () => {
    await ready();
    await visible();
    const retired = reads.at(-1)!;
    await visible();
    await answer(reads.at(-1)!, json({ error: "Current poll failure" }, 500));
    await answer(retired, report({ total: { in: 999 } }));
    expect(total()).toBe("123");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Current poll failure");
  });

  it("pauses polling while hidden, refreshes on visibility and retires work on unmount", async () => {
    await ready();
    await visible("hidden");
    await act(async () => vi.advanceTimersByTime(120_000));
    expect(reads).toHaveLength(1);
    await visible();
    expect(reads).toHaveLength(2);
    await answer(reads.at(-1)!, report({ total: { in: 10 } }));
    await visible();
    const pending = reads.at(-1)!;
    await act(async () => root.unmount());
    expect(pending.signal.aborted).toBe(true);
    await answer(pending, json({ error: "Retired unmounted failure" }, 500));
    const count = reads.length;
    await act(async () => vi.advanceTimersByTime(120_000));
    await visible();
    expect(reads).toHaveLength(count);
    root = createRoot(host);
  });

  it("keeps same-scope unsupported truth through deferred retries until a successful recovery", async () => {
    await ready();
    const catalogs = [options(0), options(1)];
    await visible();
    await answer(reads.at(-1)!, json({ error: "Synthetic endpoint unavailable" }, 404));
    expect(total()).toBeUndefined();
    expect(host.querySelector('svg[role="img"]')).toBeNull();
    expect(host.textContent).toContain(t("machines-usage.old_hub"));
    await retry();
    expect(section().getAttribute("aria-busy")).toBe("true");
    expect(total()).toBeUndefined();
    expect(host.querySelector('svg[role="img"]')).toBeNull();
    expect(host.textContent).toContain(t("machines-usage.old_hub"));
    expect([options(0), options(1)]).toEqual(catalogs);
    expect(select(0).disabled || select(1).disabled).toBe(false);
    await answer(reads.at(-1)!, json({ error: "Synthetic endpoint still unavailable" }, 404));
    expect(total()).toBeUndefined();
    expect(host.textContent).toContain(t("machines-usage.old_hub"));
    await retry();
    expect(total()).toBeUndefined();
    expect(host.textContent).toContain(t("machines-usage.old_hub"));
    await answer(reads.at(-1)!, report({ total: { in: 18 } }));
    expect(total()).toBe("18");
    expect(host.textContent).not.toContain(t("machines-usage.old_hub"));
    expect(host.querySelectorAll('svg[role="img"]')).toHaveLength(2);
  });

  it("keeps unsupported-hub guidance scoped and recoverable, and accepts old nullable catalogs", async () => {
    await ready();
    await clickRange("7d");
    await answer(reads.at(-1)!, json({ error: "Synthetic missing endpoint" }, 404));
    expect(total()).toBeUndefined();
    expect(host.textContent).toContain(t("machines-usage.old_hub"));
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(options(0)).toContain("model-b");
    await retry();
    await answer(reads.at(-1)!, json({ usage: { ...usage, range: "7d", points: null, models: null, launchers: null, launchers_known: false, total: {} } }));
    expect(total()).toBe("0");
    expect(host.textContent).not.toContain(t("machines-usage.old_hub"));
    expect(host.textContent).toContain(t("machines-usage.old_node"));
    expect(select(1).disabled).toBe(true);
    expect(select(0).disabled).toBe(false);
    await clickRange("1h");
    await answer(reads.at(-1)!, json({ error: "Synthetic upgraded read failed" }, 500));
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Synthetic upgraded read failed");
    expect(host.textContent).not.toContain(t("machines-usage.old_hub"));
  });
});

describe("hovering the usage charts", () => {
  // A day at 10-minute steps (144 points), the four kinds stacked, two offline steps.
  const step = 600;
  const points = Array.from({ length: 144 }, (_, i) =>
    i === 60 || i === 61 ? { t: 1_788_480_000 + i * step, gap: true } : { t: 1_788_480_000 + i * step, in: 4000 + 37 * i, out: 900 + 11 * i, cache_write: 300 + (i % 7) * 40, cache_read: 30_000 + 211 * i, req: 3 + (i % 4) });
  const shapes = () => [...host.querySelectorAll("polygon, polyline")].map((p) => p.getAttribute("points"));
  const charts = () => [...host.querySelectorAll<SVGSVGElement>('svg[role="img"]')];
  const crosshair = () => charts()[0].querySelector(':scope > g[pointer-events="none"] text')?.textContent;
  const move = (svg: SVGSVGElement, x: number) =>
    act(() => {
      svg.querySelector(':scope > rect[fill="transparent"]')!.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: x }));
    });

  it("redraws the crosshair and the read-outs, not the areas and lines", async () => {
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, top: 0, right: 588, bottom: 170, width: 588, height: 170, x: 0, y: 0, toJSON() {} } as DOMRect);
    await render();
    await answer(reads[0], report({ step, points, total: { in: 1e6, out: 2e5, cache_write: 5e4, cache_read: 8e6, req: 600 } }));
    expect(charts()).toHaveLength(2);
    const drawn = shapes();
    expect(drawn.length).toBeGreaterThanOrEqual(5);

    const toFixed = vi.spyOn(Number.prototype, "toFixed");
    for (let i = 0; i < 20; i++) move(charts()[i % 2], 15 + i * 27);
    const calls = toFixed.mock.calls.length;
    toFixed.mockRestore();
    // Before: both charts rebuilt every area and line on every move (51,920 toFixed calls for these 20 moves).
    expect(calls).toBeLessThan(200);
    expect(shapes()).toEqual(drawn);

    // positive control: the moment still follows the pointer
    move(charts()[1], 100);
    const first = crosshair();
    move(charts()[1], 400);
    expect(first).toMatch(/^\d\d:\d\d$/);
    expect(crosshair()).toMatch(/^\d\d:\d\d$/);
    expect(crosshair()).not.toBe(first);
  });
});

describe("launchers by their display names (#5029)", () => {
  it("names a provider by its display name with its ID; an rc alias and Other read as before", async () => {
    providerNames.list = [{ name: "launcher-a", display_name: "我的中转 站" }];
    await ready();
    expect([...select(1).options].map((o) => o.textContent)).toEqual([t("machines-usage.all_launchers"), "我的中转 站 (launcher-a)", "launcher-b", t("machines-usage.other_launcher")]);
    const card = [...host.querySelectorAll("h3")].find((h) => h.textContent === t("machines-usage.by_launcher"))!.parentElement!;
    const labels = [...card.querySelectorAll("button")].map((b) => b.querySelector("span")!);
    expect(labels.map((l) => [l.textContent, l.classList.contains("font-mono")])).toEqual([
      ["我的中转 站 launcher-a", false], ["launcher-b", true], [t("machines-usage.other_launcher"), true],
    ]);
    expect(labels[0].querySelector(".font-mono")!.textContent).toBe("launcher-a");
    // picked, then gone from the catalog: still said by its display name
    await choose(1, "launcher-a");
    await answer(reads.at(-1)!, report({ launchers: [], total: {} }));
    expect(select(1).selectedOptions[0].textContent).toBe("我的中转 站 (launcher-a)");
  });
});

describe("a week across a daylight-saving change", () => {
  // America/New_York: clocks went back on 2026-11-01 and go forward on 2027-03-14. A week of hourly steps from a local
  // midnight, read after the change: each time reads as the clock did then, not with today's offset.
  const savedTZ = process.env.TZ;
  beforeAll(() => { process.env.TZ = "America/New_York"; });
  afterAll(() => { if (savedTZ === undefined) delete process.env.TZ; else process.env.TZ = savedTZ; });

  const W = 640 - 52; // the chart's width less its axis
  const step = 3600;
  const pad = (n: number) => String(n).padStart(2, "0");
  const clock = (tSec: number) => { const d = new Date(tSec * 1000); return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`; };
  // in the app's language, not the browser's (#23634)
  const weekday = (tSec: number) => formatDate(tSec * 1000, { weekday: "short" });

  it.each([
    ["back", "2026-10-29T04:00:00Z", ["10-29", "10-30", "10-31", "11-01", "11-02", "11-03", "11-04"]],
    ["forward", "2027-03-10T05:00:00Z", ["03-10", "03-11", "03-12", "03-13", "03-14", "03-15", "03-16", "03-17"]],
  ])("puts the day ticks on local midnights and the held time on its own clock (clocks go %s)", async (_, start, days) => {
    const t0 = Date.parse(start) / 1000;
    const t1 = t0 + 168 * step;
    vi.setSystemTime((t1 + 1800) * 1000);
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, top: 0, right: W, bottom: 170, width: W, height: 170, x: 0, y: 0, toJSON() {} } as DOMRect);
    const points = Array.from({ length: 168 }, (_, i) => ({ t: t0 + i * step, in: 1000 + i, req: 4 }));
    await render();
    await answer(reads[0], report({ range: "7d", step, points, total: { in: 200_000, req: 672 } }));
    const chart = host.querySelector<SVGSVGElement>('svg[role="img"]')!;

    // the x axis: each day's tick at that day's midnight, named by that day
    const ticks = [...chart.querySelectorAll(":scope > g")].filter((g) => g.querySelector("line")?.getAttribute("y1") !== g.querySelector("line")?.getAttribute("y2"));
    const at = (g: Element) => Math.round((t0 + (Number(g.querySelector("line")!.getAttribute("x1")) / W) * (t1 - t0)) / 60) * 60;
    expect(ticks.map((g) => clock(at(g)))).toEqual(days.map((d) => `${d} 00:00`));
    expect(ticks.map((g) => g.querySelector("text")!.textContent)).toEqual(ticks.map((g) => weekday(at(g))));

    // the held step: noon on the second day, before the change
    const noon = t0 + 36 * step;
    act(() => {
      chart.querySelector(':scope > rect[fill="transparent"]')!.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: ((noon + step / 2 - t0) / (t1 - t0)) * W }));
    });
    expect(clock(noon)).toBe(`${days[1]} 12:00`);
    expect(chart.querySelector(':scope > g[pointer-events="none"] text')?.textContent).toBe(`${weekday(noon)} 12:00`);
  });
});

describe("live readout and historical RPM mode", () => {
  const liveBody = {
    window_seconds: 180,
    bucket_seconds: 5,
    series_started_at: 1_788_480_000,
    series_ended_at: 1_788_480_180,
    generated_at: 1_788_480_182,
    state: "live",
    basis: "output",
    latest_tps: 55.2,
    avg_tps: 21,
    tpm: 1260,
    latest_rpm: 8,
    avg_rpm: 4,
    active_sessions: 2,
    points: [10, 55.2],
    rpm_points: [12, 24],
    sessions: [1, 2],
    machines: [
      {
        machine: "computer-a", name: "Computer A", online: true, supported: true, state: "live",
        latest_tps: 55.2, avg_tps: 21, tpm: 1260, latest_rpm: 8, avg_rpm: 4, active_sessions: 2, output: 3780, requests: 12,
      },
    ],
    models: [],
    launchers: [],
  };

  it("shows the compact live TPS/RPM/sessions readout when machines_live_rate is enabled and stays absent on older hubs", async () => {
    await ready();
    expect(host.querySelector("[data-usage-live-strip]")).toBeNull();
    expect(reads.some((r) => r.url.pathname === "/api/v1/machines/live-rate")).toBe(false);

    await act(async () => root.unmount());
    root = createRoot(host);
    reads = [];
    storeFake.features = ["machines_live_rate"];
    await render();
    const usageRead = reads.find((r) => r.url.pathname === "/api/v1/machines/computer-a/usage")!;
    const liveRead = reads.find((r) => r.url.pathname === "/api/v1/machines/live-rate")!;
    expect(liveRead).toBeDefined();
    expect(liveRead.url.searchParams.get("machine")).toBe("computer-a");

    await answer(usageRead, report());
    await answer(liveRead, json(liveBody));

    const strip = host.querySelector<HTMLElement>("[data-usage-live-strip]")!;
    expect(strip).not.toBeNull();
    expect(strip.querySelector("[data-usage-live-tps]")?.textContent).toContain("55 tok/s");
    expect(strip.querySelector("[data-usage-live-rpm]")?.textContent).toContain("8");
    expect(strip.querySelector("[data-usage-live-sessions]")?.textContent).toContain("2");
    expect(host.querySelector("[data-live-basis-note]")?.textContent).toContain("429");
  });

  it("switches to the historical RPM chart mode reusing req across 1h, 24h and 7d", async () => {
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, top: 0, right: 588, bottom: 170, width: 588, height: 170, x: 0, y: 0, toJSON() {} } as DOMRect);
    const step = 600; // 10 minutes
    const base = 1_788_480_000;
    const pts = [
      { t: base, in: 1000, out: 200, req: 5 },
      { t: base + step, in: 2000, out: 400, req: 20 },
      { t: base + 2 * step, gap: true },
      { t: base + 3 * step, in: 500, out: 100, req: 15 },
    ];
    await render();
    await answer(reads[0], report({ range: "24h", step, points: pts, total: { in: 3500, out: 700, req: 40 } }));

    await act(async () => host.querySelector<HTMLButtonElement>('[data-usage-chart-mode="rpm"]')!.click());
    expect(host.querySelector("[data-usage-rpm-chart]")).not.toBeNull();
    expect(host.querySelectorAll('svg[role="img"]')).toHaveLength(2);
    // Latest non-gap step has 15 req over 10 min -> 1.5 req/min
    expect(host.querySelector("[data-usage-rate-readout]")?.textContent).toContain("1.5");
    expect(host.querySelector("[data-live-basis-note]")?.textContent).toContain("429");

    // Works on 1h and 7d too
    await clickRange("1h");
    await answer(reads.at(-1)!, report({ range: "1h", step: 60, points: [{ t: base, req: 6 }], total: { req: 6 } }));
    expect(host.querySelector("[data-usage-rate-readout]")?.textContent).toContain("6");

    await clickRange("7d");
    await answer(reads.at(-1)!, report({ range: "7d", step: 3600, points: [{ t: base, req: 30 }], total: { req: 30 } }));
    expect(host.querySelector("[data-usage-rate-readout]")?.textContent).toContain("0.5");
  });

  it("routes /machines/live-rate to the machine's owning manager and resubscribes when ownership changes", async () => {
    storeFake.features = ["machines_live_rate"];
    // Direct link to m-2's machine while default assistant is active
    await render("computer-a", "m-2");
    const firstLive = reads.find((r) => r.url.pathname === "/api/v1/machines/live-rate")!;
    expect(firstLive).toBeDefined();
    expect(firstLive.headers.get(MANAGER_HEADER)).toBe("m-2");
    await answer(reads.find((r) => r.url.pathname === "/api/v1/machines/computer-a/usage")!, report());
    await answer(firstLive, json(liveBody));
    expect(host.querySelector("[data-usage-live-strip]")).not.toBeNull();

    // Resubscribes with the new owner header if the machine's owning manager changes
    const prevCount = reads.length;
    await render("computer-a", "m-3");
    const nextLive = reads.slice(prevCount).find((r) => r.url.pathname === "/api/v1/machines/live-rate")!;
    expect(nextLive).toBeDefined();
    expect(nextLive.headers.get(MANAGER_HEADER)).toBe("m-3");
    expect(host.querySelector("[data-usage-live-strip]")).toBeNull();
    await answer(nextLive, json({ ...liveBody, latest_tps: 91 }));
    expect(host.querySelector("[data-usage-live-tps]")?.textContent).toContain("91 tok/s");

    // Default-owned machine still routes to default even when another assistant is selected in the switcher
    await act(async () => { chooseManager("m-1"); });
    const beforeDefault = reads.length;
    await render("computer-a", undefined);
    const defaultLive = reads.slice(beforeDefault).find((r) => r.url.pathname === "/api/v1/machines/live-rate")!;
    expect(defaultLive).toBeDefined();
    expect(defaultLive.headers.get(MANAGER_HEADER)).toBe("assistant");
  });
});
