// @vitest-environment jsdom
// PR-D1 wiring check: the Overview's four sections (Tokens, Computers, PersonaRunning) render the new charts through
// the lazy ExtensionChart engine against the real data hooks, with the Hub API routed to deterministic fixtures.
// The pure spec mapping is covered in the charts/*.test.ts files; this file proves MorningSystem wires the data in.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import type { TodoBoardCounts, TodoBoardProjection } from "../../lib/todo-board-wire";
import type { Machine } from "../../lib/types";
import { ExtensionChart } from "../extensions/view-sections-lazy";
import { Computers, PersonaRunning, Tokens } from "./MorningSystem";

vi.mock("../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/api")>();
  return { ...actual, api: vi.fn() };
});
const apiMock = vi.mocked(api);

// The overview reads the feature flag and the server board projection through the custom store hook; drive both
// from a hoisted fake state (the real store has no public setState).
const storeFake = vi.hoisted(() => ({
  features: ["usage_day"] as string[],
  todoBoard: null as TodoBoardProjection | null,
}));
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: typeof storeFake) => T): T => select(storeFake),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  g.matchMedia ??= (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", { configurable: true, get: () => 360 });
});

const DAY = 86_400_000;
const localKey = (d: Date) => d.toLocaleDateString("sv");

function tokenDays() {
  const now = new Date();
  return Array.from({ length: 8 }, (_, i) => {
    const at = new Date(now.getTime() - (7 - i) * DAY);
    return { date: localKey(at), in: 1000 + i * 100, out: 2000 + i * 100, cache_write: 3000 + i * 100, cache_read: 4000 + i * 100, req: 12 };
  });
}

function pushRows() {
  const now = new Date();
  const todayUtc = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate());
  return Array.from({ length: 7 }, (_, i) => ({
    date: new Date(todayUtc - (6 - i) * DAY).toISOString().slice(0, 10),
    manager: "default",
    sent: 10 + i,
    intercepted: 2 + (i % 3),
    by_reason: { ln_p1_held: 1, ln_p2_silent: 1, ln_dedup_12h: 1 },
  }));
}

function cpuPoints() {
  const nowSec = Math.floor(Date.now() / 1000);
  return Array.from({ length: 24 }, (_, i) => ({ t: nowSec - i * 3600, cpu: 20 + ((i * 7) % 60), gap: false }));
}

const todoCounts: TodoBoardCounts = {
  needs_you: 3, can_wait: 5, in_progress: 2, pending_review: 1, waiting: 4, todo: 7, someday: 9,
  done: 42, cancelled: 2, open_total: 31,
};

const machines: Machine[] = [
  { id: "mac-a", name: "Mac A", online: true } as Machine,
  { id: "mac-b", name: "Mac B", online: true } as Machine,
];

function routeApi(path: string): Promise<unknown> {
  const p = path.split("?")[0]!;
  if (p === "/usage/days") return Promise.resolve({ usage: { zone: "Asia/Shanghai", days: tokenDays() } });
  if (p === "/usage/day") {
    const tokens = { in: 1000, out: 2000, cache_write: 3000, cache_read: 4000 };
    return Promise.resolve({ usage: { date: localKey(new Date()), total: tokens, machines: [{ key: "mac-a", name: "Mac A", tokens }] } });
  }
  if (p === "/push/stats/daily") return Promise.resolve({ since: new Date(Date.now() - 6 * DAY).toISOString(), days: pushRows() });
  if (p.startsWith("/machines/") && p.endsWith("/metrics")) {
    return Promise.resolve({ metrics: { machine_id: decodeURIComponent(p.split("/")[2]!), online: true, points: cpuPoints() } });
  }
  if (p === "/metrics") return Promise.resolve({ machines: [] });
  if (p === "/usage/windows") return Promise.resolve({ accounts: [] });
  if (p === "/extensions" || p === "/plugins") return Promise.resolve({ extensions: [], plugins: [] });
  if (p === "/hub/update") return Promise.resolve({});
  return Promise.reject(new Error(`MorningSystem chart test: unmocked api path ${p}`));
}

let host: HTMLDivElement;
let root: Root | undefined;

beforeEach(() => {
  apiMock.mockImplementation((path: string) => routeApi(path));
  storeFake.features = ["usage_day"];
  storeFake.todoBoard = { counts: todoCounts, status_groups: [], direction_groups: [], sidebar_tree: [] } as TodoBoardProjection;
});

afterEach(() => {
  if (root) act(() => root!.unmount());
  host?.remove();
  storeFake.todoBoard = null;
  apiMock.mockReset();
});

describe("MorningSystem overview charts", () => {
  it("draws the token stack, fleet CPU lines, push stack and todo donut from real hooks", async () => {
    // only the chart engine's own idle chunk is needed; preloading every lazy page would fan out to ViewBody and
    // race an unrelated circular module init under parallel test load.
    await ExtensionChart.preload();
    host = document.createElement("div");
    document.body.append(host);
    const r = createRoot(host);
    root = r;
    await act(async () => {
      r.render(
        <>
          <Tokens />
          <Computers machines={machines} offlineText={(m) => m.id} />
          <PersonaRunning routines={[]} now={new Date()} />
        </>,
      );
    });
    const until = async (check: () => void) => {
      for (let i = 0; i < 200; i++) {
        await act(async () => { await new Promise((ok) => setTimeout(ok, 10)); });
        try { check(); return; } catch { /* charts still loading */ }
      }
      check();
    };
    await until(() => expect(host.querySelectorAll("svg[role='img']")).toHaveLength(4));
    const labels = [...host.querySelectorAll("svg[role='img']")].map((s) => s.getAttribute("aria-label") ?? "");
    // token stacked chart: zh-Hans series names from machines-usage
    expect(labels.some((l) => l.includes("输入"))).toBe(true);
    // push grading stacked chart
    expect(labels.some((l) => l.includes("已送达"))).toBe(true);
    // todo donut title and legend
    expect(labels.some((l) => l.includes("待办状态"))).toBe(true);
    expect(host.textContent).toContain("需要你");
    expect(host.textContent).not.toContain("等你处理");
    // fleet multi-machine line: machine names in the ARIA series summary
    expect(labels.some((l) => l.includes("Mac A") && l.includes("Mac B"))).toBe(true);
    // every chart's lazy placeholder has been replaced by the engine
    expect(host.querySelector("[data-overview-chart-placeholder]")).toBeNull();
    // the existing per-machine rows and the yesterday share bars still render
    expect(host.textContent).toContain("Mac A");
    expect(host.textContent).toContain(t("overview-morning.by_computer"));
  }, 60_000);
});

describe("MorningSystem Hub errors", () => {
  async function renderErrors(errors: number) {
    apiMock.mockImplementation((path) => {
      if (path === "/hub/update") {
        return Promise.resolve({ process: { started_at: "2026-11-30T09:00:00Z", errors, errors_hours: 24 } });
      }
      if (path === "/hub/errors/summary") return Promise.resolve({ errors, errors_hours: 24, buckets: [] });
      return routeApi(path);
    });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<PersonaRunning routines={[]} now={new Date()} />));
  }

  it("keeps the running status informational at zero errors", async () => {
    await renderErrors(0);
    expect(apiMock).toHaveBeenCalledWith("/hub/update", undefined);
    expect(host.querySelector("button[aria-haspopup='dialog']")).toBeNull();
    expect(apiMock.mock.calls.some(([path]) => path === "/hub/errors/summary")).toBe(false);
  });

  it("only reads the summary after the named error count button is chosen", async () => {
    await renderErrors(3);
    const button = host.querySelector<HTMLButtonElement>("button[aria-haspopup='dialog']")!;
    expect(button).not.toBeNull();
    expect(button.getAttribute("aria-label")).toContain(t("overview-morning.hub_errors", { count: 3, hours: 24 }));
    expect(apiMock.mock.calls.some(([path]) => path === "/hub/errors/summary")).toBe(false);
    await act(async () => button.click());
    await act(async () => { await import("./HubErrorSummaryDialog"); });
    expect(apiMock.mock.calls.filter(([path]) => path === "/hub/errors/summary")).toHaveLength(1);
    expect(button.getAttribute("aria-expanded")).toBe("true");
    expect(document.querySelector("[role='dialog']")).not.toBeNull();
  });
});

describe("MorningSystem live rate", () => {
  const liveReport = {
    window_seconds: 180,
    bucket_seconds: 5,
    series_started_at: 1_788_480_000,
    series_ended_at: 1_788_480_180,
    generated_at: 1_788_480_182,
    state: "live",
    basis: "output",
    latest_tps: 64.2,
    avg_tps: 31.5,
    tpm: 1890,
    latest_rpm: 9,
    avg_rpm: 5.2,
    active_sessions: 3,
    points: [20, 40, 64.2],
    rpm_points: [12, 12, 24],
    sessions: [1, 2, 3],
    machines: [
      {
        machine: "mac-a", name: "Mac A", online: true, supported: true, state: "live",
        latest_tps: 64.2, avg_tps: 31.5, tpm: 1890, latest_rpm: 9, avg_rpm: 5.2, active_sessions: 3, output: 5670, requests: 15,
      },
      {
        machine: "mac-b", name: "Mac B", online: true, supported: true, state: "idle",
        latest_tps: 0, avg_tps: 0, tpm: 0, latest_rpm: 0, avg_rpm: 0, active_sessions: 0, output: 0, requests: 0,
      },
    ],
    models: [{ name: "claude-sonnet-4-6", output: 5670, requests: 15, tps: 31.5, rpm: 5.2 }],
    launchers: [],
  };

  it("stays quiet without requesting live-rate on older hubs", async () => {
    storeFake.features = ["usage_day"];
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <>
          <Tokens />
          <Computers machines={machines} offlineText={(m) => m.id} />
        </>,
      );
    });
    expect(apiMock.mock.calls.some(([p]) => p.startsWith("/machines/live-rate"))).toBe(false);
    expect(host.querySelector("[data-overview-live-rate]")).toBeNull();
    expect(host.querySelector("[data-computer-live-rate]")).toBeNull();
  });

  it("shows fleet live TPS/RPM in Tokens and inline live rate only on active machines in Computers", async () => {
    storeFake.features = ["usage_day", "machines_live_rate"];
    apiMock.mockImplementation((path: string) => {
      if (path.startsWith("/machines/live-rate")) return Promise.resolve(liveReport);
      return routeApi(path);
    });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <>
          <Tokens />
          <Computers machines={machines} offlineText={(m) => m.id} />
        </>,
      );
    });
    await act(async () => {});
    const fleetStrip = host.querySelector<HTMLAnchorElement>("[data-overview-live-rate]")!;
    expect(fleetStrip).not.toBeNull();
    expect(fleetStrip.textContent).toContain("64 tok/s");
    expect(fleetStrip.textContent).toContain("9");
    expect(fleetStrip.textContent).toContain("3");
    expect(fleetStrip.getAttribute("href")).toContain("/machines");
    expect(fleetStrip.title).toBe(t("machines-usage.live_basis_note"));

    const activeRow = host.querySelector<HTMLElement>('[data-computer-live-rate="mac-a"]')!;
    expect(activeRow).not.toBeNull();
    expect(activeRow.textContent).toContain("64 tok/s");
    expect(activeRow.textContent).toContain("9");
    // Idle machine stays quiet
    expect(host.querySelector('[data-computer-live-rate="mac-b"]')).toBeNull();
  });
});
