// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "./api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "./manager-choice";
import {
  formatRateAxis,
  formatRpm,
  formatTps,
  hasLiveRateSupport,
  isMachineLive,
  LIVE_RATE_FEATURE,
  liveRatePath,
  useLiveRate,
  type LiveRateOptions,
  type LiveRateReport,
  type LiveRateResult,
} from "./live-rate";

vi.mock("./api", async (orig) => {
  const real = await orig<typeof import("./api")>();
  return { ...real, api: vi.fn() };
});
const apiMock = vi.mocked(api);

const storeFake = vi.hoisted(() => ({
  features: [] as string[],
  machines: [] as { id: string; manager?: string }[],
}));
vi.mock("./store", () => ({
  useStore: <T,>(select: (s: typeof storeFake) => T): T => select(storeFake),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function sampleReport(overrides: Partial<LiveRateReport> = {}): LiveRateReport {
  return {
    window_seconds: 180,
    bucket_seconds: 5,
    series_started_at: 1_788_480_000,
    series_ended_at: 1_788_480_180,
    generated_at: 1_788_480_182,
    state: "live",
    basis: "output",
    latest_tps: 42.6,
    avg_tps: 18.2,
    tpm: 1092,
    latest_rpm: 7,
    avg_rpm: 4.5,
    active_sessions: 2,
    points: [0, 20, 42.6],
    rpm_points: [0, 12, 24],
    sessions: [0, 1, 2],
    machines: [
      {
        machine: "mac-a",
        name: "Mac A",
        online: true,
        supported: true,
        state: "live",
        latest_tps: 42.6,
        avg_tps: 18.2,
        tpm: 1092,
        latest_rpm: 7,
        avg_rpm: 4.5,
        active_sessions: 2,
        output: 3276,
        requests: 14,
      },
    ],
    models: [{ name: "claude-sonnet-4-6", output: 3276, requests: 14, tps: 18.2, rpm: 4.5 }],
    launchers: [{ name: "claude", output: 3276, requests: 14, tps: 18.2, rpm: 4.5 }],
    ...overrides,
  };
}

let host: HTMLDivElement;
let root: Root;
const flush = async () => { for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); }); };

beforeEach(() => {
  vi.useFakeTimers();
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
  storeFake.features = [];
  storeFake.machines = [];
  resetManagerChoice();
  apiMock.mockReset();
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
});

describe("live-rate helpers", () => {
  it("builds query strings with window and optional machine, model and launcher filters", () => {
    expect(liveRatePath()).toBe("/machines/live-rate?window=3m");
    expect(liveRatePath({ window: "10m", machine: "mac-a", model: "claude-opus-4-6", launcher: "claude" })).toBe(
      "/machines/live-rate?window=10m&machine=mac-a&model=claude-opus-4-6&launcher=claude",
    );
    expect(liveRatePath({ window: "30m", launcher: "" })).toBe("/machines/live-rate?window=30m&launcher=-");
  });

  it("formats TPS, RPM and axis ticks consistently", () => {
    expect(formatTps(undefined)).toBe("—");
    expect(formatTps(0)).toBe("0");
    expect(formatTps(4.24)).toBe("4.2");
    expect(formatTps(42.6)).toBe("43");
    expect(formatTps(1420)).toBe("1.42K");

    expect(formatRpm(undefined)).toBe("—");
    expect(formatRpm(0)).toBe("0");
    expect(formatRpm(0.5)).toBe("0.5");
    expect(formatRpm(3)).toBe("3");
    expect(formatRpm(28.4)).toBe("28");

    expect(formatRateAxis(0)).toBe("0");
    expect(formatRateAxis(0.5)).toBe("0.5");
    expect(formatRateAxis(25)).toBe("25");
    expect(formatRateAxis(1500)).toBe("1.5K");
  });

  it("distinguishes supported live machines from idle or unsupported nodes", () => {
    const live = sampleReport();
    expect(hasLiveRateSupport(live)).toBe(true);
    expect(isMachineLive(live.machines[0])).toBe(true);
    expect(isMachineLive({ ...live.machines[0], state: "idle" })).toBe(false);
    expect(isMachineLive({ ...live.machines[0], supported: false })).toBe(false);
    expect(isMachineLive({ ...live.machines[0], online: false })).toBe(false);
    expect(hasLiveRateSupport(sampleReport({ machines: [{ ...live.machines[0], supported: false, state: "idle" }] }))).toBe(false);
  });
});

describe("useLiveRate", () => {
  function Probe({ opts, out }: { opts: LiveRateOptions; out: { latest?: LiveRateResult } }) {
    out.latest = useLiveRate(opts);
    return null;
  }

  function mount(options: LiveRateOptions, out: { latest?: LiveRateResult }) {
    return act(async () => root.render(<Probe opts={options} out={out} />));
  }

  it("stays silent on older hubs without the machines_live_rate feature flag", async () => {
    const out: { latest?: LiveRateResult } = {};
    await mount({ window: "3m" }, out);
    await flush();
    expect(apiMock).not.toHaveBeenCalled();
    expect(out.latest).toEqual({ report: null, supported: false, featureEnabled: false, loading: false });
  });

  it("polls only while visible, refreshes on visibility return, and stops cleanly on 404", async () => {
    storeFake.features = [LIVE_RATE_FEATURE];
    apiMock.mockResolvedValue(sampleReport());
    const out: { latest?: LiveRateResult } = {};
    await mount({ window: "3m", pollMs: 5_000 }, out);
    await flush();
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][0]).toBe("/machines/live-rate?window=3m");
    expect(out.latest?.supported).toBe(true);
    expect(out.latest?.report?.latest_tps).toBe(42.6);

    // Pause while hidden
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await act(async () => vi.advanceTimersByTime(20_000));
    expect(apiMock).toHaveBeenCalledTimes(1);

    // Resume and get 404 from an older manager -> stops polling cleanly
    apiMock.mockRejectedValueOnce(new ApiError(404, "not found", {}));
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await flush();
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(out.latest?.report).toBeNull();
    expect(out.latest?.supported).toBe(false);

    await act(async () => vi.advanceTimersByTime(20_000));
    expect(apiMock).toHaveBeenCalledTimes(2);
  });

  it("keeps the chart populated across window changes and clears stale data across machine changes", async () => {
    storeFake.features = [LIVE_RATE_FEATURE];
    let resolveNext!: (r: LiveRateReport) => void;
    apiMock.mockResolvedValueOnce(sampleReport({ window_seconds: 180 }));
    const out: { latest?: LiveRateResult } = {};
    await mount({ window: "3m", machine: "mac-a" }, out);
    await flush();
    expect(out.latest?.report?.window_seconds).toBe(180);

    // Switching window retains previous report while new window loads
    apiMock.mockImplementationOnce(() => new Promise<LiveRateReport>((r) => { resolveNext = r; }));
    await mount({ window: "10m", machine: "mac-a" }, out);
    expect(out.latest?.report?.window_seconds).toBe(180);
    await act(async () => resolveNext(sampleReport({ window_seconds: 600 })));
    await flush();
    expect(out.latest?.report?.window_seconds).toBe(600);

    // Switching machine immediately clears mac-a's report
    apiMock.mockImplementationOnce(() => new Promise<LiveRateReport>(() => {}));
    await mount({ window: "10m", machine: "mac-b" }, out);
    expect(out.latest?.report).toBeNull();
  });

  it("routes fleet reads to the shown manager, clears stale data on manager switch, and recovers after a 404", async () => {
    storeFake.features = [LIVE_RATE_FEATURE];
    apiMock.mockResolvedValueOnce(sampleReport({ latest_tps: 12 }));
    const out: { latest?: LiveRateResult } = {};
    await mount({ window: "3m" }, out);
    await flush();

    // Default manager sends no X-Persona-Manager header
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][1]?.headers).toBeUndefined();
    expect(out.latest?.report?.latest_tps).toBe(12);

    // Switching to a non-default manager clears stale data and sends X-Persona-Manager
    let resolveM1!: (r: LiveRateReport) => void;
    apiMock.mockImplementationOnce(() => new Promise<LiveRateReport>((r) => { resolveM1 = r; }));
    await act(async () => { chooseManager("m-1"); });
    expect(out.latest?.report).toBeNull();
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[1][1]?.headers).toEqual({ [MANAGER_HEADER]: "m-1" });

    await act(async () => resolveM1(sampleReport({ latest_tps: 77 })));
    await flush();
    expect(out.latest?.report?.latest_tps).toBe(77);

    // A 404 on m-2 stops polling for m-2, then switching back to default resets and omits the header
    apiMock.mockRejectedValueOnce(new ApiError(404, "not found", {}));
    await act(async () => { chooseManager("m-2"); });
    await flush();
    expect(apiMock.mock.calls[2][1]?.headers).toEqual({ [MANAGER_HEADER]: "m-2" });
    expect(out.latest?.report).toBeNull();

    apiMock.mockResolvedValueOnce(sampleReport({ latest_tps: 25 }));
    await act(async () => { chooseManager("assistant"); });
    await flush();
    expect(apiMock).toHaveBeenCalledTimes(4);
    expect(apiMock.mock.calls[3][1]?.headers).toBeUndefined();
    expect(out.latest?.report?.latest_tps).toBe(25);
  });

  it("routes machine-scoped reads to the machine's owning manager and resubscribes when owner changes", async () => {
    storeFake.features = [LIVE_RATE_FEATURE];
    storeFake.machines = [{ id: "mac-b", manager: "m-2" }];
    apiMock.mockResolvedValueOnce(sampleReport({ latest_tps: 33 }));
    const out: { latest?: LiveRateResult } = {};

    // Direct link to m-2's machine while default is active resolves owner from store.machines
    await mount({ window: "3m", machine: "mac-b" }, out);
    await flush();
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][1]?.headers).toEqual({ [MANAGER_HEADER]: "m-2" });
    expect(out.latest?.report?.latest_tps).toBe(33);

    // Explicit manager prop overrides and clears stale data when ownership changes
    apiMock.mockResolvedValueOnce(sampleReport({ latest_tps: 64 }));
    await mount({ window: "3m", machine: "mac-b", manager: "m-3" }, out);
    await flush();
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[1][1]?.headers).toEqual({ [MANAGER_HEADER]: "m-3" });
    expect(out.latest?.report?.latest_tps).toBe(64);

    // Direct link to a default-owned machine while a non-default assistant is chosen explicitly names the default
    storeFake.machines = [{ id: "mac-a" }];
    apiMock.mockResolvedValueOnce(sampleReport({ latest_tps: 19 }));
    await act(async () => {
      setRosterDefault("assistant");
      chooseManager("m-1");
    });
    await mount({ window: "3m", machine: "mac-a" }, out);
    await flush();
    expect(apiMock).toHaveBeenCalledTimes(3);
    expect(apiMock.mock.calls[2][1]?.headers).toEqual({ [MANAGER_HEADER]: "assistant" });
    expect(out.latest?.report?.latest_tps).toBe(19);
  });
});
