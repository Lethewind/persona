// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";
import { PROBE_EVERY_MS, probeHub } from "./probes";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

type TimingEntry = { name: string; requestStart: number; responseStart: number };
type MockFetchResponse = { ok: boolean; json: () => Promise<unknown> };

describe("probeHub visibility and lifecycle fencing", () => {
  let observers: Array<{ cb: (list: { getEntries: () => TimingEntry[] }) => void; gone: boolean }>;
  let visible: DocumentVisibilityState;

  const emit = (e: TimingEntry) => {
    for (const o of observers) {
      if (!o.gone) o.cb({ getEntries: () => [e] });
    }
  };

  const settle = async () => {
    for (let i = 0; i < 6; i += 1) await Promise.resolve();
  };

  beforeEach(() => {
    vi.useFakeTimers();
    // Drop any ambient timers queued during module/setup evaluation (e.g. Icon.tsx's post-paint preload RAF).
    vi.clearAllTimers();
    observers = [];
    visible = "visible";
    vi.stubGlobal(
      "PerformanceObserver",
      class {
        static supportedEntryTypes = ["resource"];
        private o: { cb: (list: { getEntries: () => TimingEntry[] }) => void; gone: boolean };
        constructor(cb: (list: { getEntries: () => TimingEntry[] }) => void) {
          this.o = { cb, gone: false };
          observers.push(this.o);
        }
        observe() {}
        disconnect() {
          this.o.gone = true;
        }
      },
    );
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => visible,
    });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    delete (document as { visibilityState?: unknown }).visibilityState;
  });

  it("aborts in-flight probes on tab hide, drops hidden completions, and probes immediately on return", async () => {
    const requests: Array<{ url: string; signal?: AbortSignal; gate: Deferred<MockFetchResponse> }> = [];
    vi.stubGlobal("fetch", (url: string, init: RequestInit) => {
      const gate = deferred<MockFetchResponse>();
      requests.push({ url, signal: init.signal ?? undefined, gate });
      return gate.promise;
    });

    const got: number[] = [];
    const stop = probeHub((ms) => got.push(ms), "http://hub");
    expect(requests).toHaveLength(1);
    expect(requests[0]!.signal?.aborted).toBe(false);

    // Hide tab while probe #1 is still in flight.
    visible = "hidden";
    document.dispatchEvent(new Event("visibilitychange"));

    // In-flight probe must be aborted immediately and no timers may remain while hidden.
    expect(requests[0]!.signal?.aborted).toBe(true);
    expect(vi.getTimerCount()).toBe(0);

    // Late timing + fetch resolution for the hidden probe must NOT emit a reading.
    emit({ name: requests[0]!.url, requestStart: 100, responseStart: 180 });
    requests[0]!.gate.resolve({ ok: true, json: async () => ({ ok: true }) });
    await settle();
    expect(got).toEqual([]);

    // Return to visible: a fresh probe MUST start immediately (not blocked by prior inFlight flag).
    visible = "visible";
    document.dispatchEvent(new Event("visibilitychange"));
    expect(requests).toHaveLength(2);
    expect(requests[1]!.signal?.aborted).toBe(false);

    emit({ name: requests[1]!.url, requestStart: 200, responseStart: 225 });
    requests[1]!.gate.resolve({ ok: true, json: async () => ({ ok: true }) });
    await settle();
    expect(got).toEqual([25]);

    stop();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("leaks zero timers when stop() is called synchronously inside fetch during tick()", async () => {
    let stopRef: (() => void) | null = null;
    let calls = 0;

    vi.stubGlobal("fetch", () => {
      calls += 1;
      if (calls === 2) {
        // Re-entrantly stop while tick() is invoking probe()
        stopRef?.();
      }
      return Promise.resolve({ ok: true, json: async () => ({ ok: true }) });
    });

    const stop = probeHub(() => {}, "http://hub");
    stopRef = stop;
    expect(calls).toBe(1);
    await settle();

    // Second tick triggers synchronous stop() inside fetch; tick() must NOT schedule another timer afterward.
    await vi.advanceTimersByTimeAsync(PROBE_EVERY_MS);
    expect(calls).toBe(2);
    expect(vi.getTimerCount()).toBe(0);

    await vi.advanceTimersByTimeAsync(PROBE_EVERY_MS * 3);
    expect(calls).toBe(2);
  });

  it("does not leak a reading if visibility flips to hidden before a probe settles or if a probe fails", async () => {
    const requests: Array<{ url: string; signal?: AbortSignal; gate: Deferred<MockFetchResponse> }> = [];
    vi.stubGlobal("fetch", (url: string, init: RequestInit) => {
      const gate = deferred<MockFetchResponse>();
      requests.push({ url, signal: init.signal ?? undefined, gate });
      return gate.promise;
    });

    const got: number[] = [];
    const stop = probeHub((ms) => got.push(ms), "http://hub");
    // Probe 1 fails with non-200 before timing arrives.
    requests[0]!.gate.resolve({ ok: false, json: async () => ({}) });
    await settle();
    // Late timing entry for failed probe 1 must be ignored.
    emit({ name: requests[0]!.url, requestStart: 10, responseStart: 42 });
    expect(got).toEqual([]);

    stop();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("bounded seeded MBT: preserves zero background/post-stop readings and zero leaked timers across visibility and timing interleavings", async () => {
    const stats = {
      validReadings: 0,
      hiddenAborts: 0,
      visibleResumes: 0,
      syncStopsDuringFetch: 0,
      staleEntriesDropped: 0,
    };

    for (const seed of [23, 59, 97]) {
      const prng = createPrng(seed);
      visible = "visible";
      let visibleEpoch = 0;
      let instanceId = 1;
      let stopped = false;
      let syncStopOnNextFetch = false;
      let stopFn: (() => void) | null = null;

      interface PendingProbe {
        url: string;
        epoch: number;
        signal?: AbortSignal;
        gate: Deferred<MockFetchResponse>;
        settled: boolean;
        timingEmitted: boolean;
      }

      const probes: PendingProbe[] = [];
      const urlEpoch = new Map<string, number>();

      vi.stubGlobal("fetch", (url: string, init: RequestInit) => {
        const gate = deferred<MockFetchResponse>();
        const p: PendingProbe = {
          url,
          epoch: visibleEpoch,
          signal: init.signal ?? undefined,
          gate,
          settled: false,
          timingEmitted: false,
        };
        probes.push(p);
        urlEpoch.set(url, visibleEpoch);
        if (syncStopOnNextFetch && stopFn && !stopped) {
          syncStopOnNextFetch = false;
          stopped = true;
          stats.syncStopsDuringFetch += 1;
          stopFn();
        }
        return gate.promise;
      });

      const onReading = (ms: number) => {
        // Core invariants: never emit while hidden or after stop, and ms must be non-negative and from current visible epoch.
        expect(stopped).toBe(false);
        expect(visible).toBe("visible");
        expect(ms).toBe(visibleEpoch * 10 + 7);
        stats.validReadings += 1;
      };

      stopFn = probeHub(onReading, `http://hub-${instanceId}`);

      for (let step = 0; step < 90; step += 1) {
        if (stopped) {
          expect(vi.getTimerCount()).toBe(0);
          visible = "visible";
          visibleEpoch += 1;
          instanceId += 1;
          stopped = false;
          syncStopOnNextFetch = false;
          stopFn = probeHub(onReading, `http://hub-${instanceId}`);
          continue;
        }

        const roll = prng.int(100);
        const unsettled = probes.filter((p) => !p.settled);
        const untimed = probes.filter((p) => !p.timingEmitted);

        if (roll < 30 && unsettled.length > 0) {
          const p = unsettled[prng.int(unsettled.length)]!;
          p.settled = true;
          if (prng.int(4) === 0) {
            p.gate.reject(new Error("network"));
          } else {
            p.gate.resolve({ ok: true, json: async () => ({ ok: true }) });
          }
          await settle();
        } else if (roll < 56 && untimed.length > 0) {
          const p = untimed[prng.int(untimed.length)]!;
          p.timingEmitted = true;
          const stale = p.epoch !== visibleEpoch || visible !== "visible";
          const rtt = p.epoch * 10 + 7;
          emit({ name: p.url, requestStart: 100, responseStart: 100 + rtt });
          if (stale) stats.staleEntriesDropped += 1;
          await settle();
        } else if (roll < 74) {
          if (visible === "visible") {
            const activeBefore = probes.filter((p) => !p.settled && !p.signal?.aborted);
            visible = "hidden";
            visibleEpoch += 1;
            document.dispatchEvent(new Event("visibilitychange"));
            expect(vi.getTimerCount()).toBe(0);
            for (const p of activeBefore) {
              expect(p.signal?.aborted).toBe(true);
              stats.hiddenAborts += 1;
            }
          } else {
            const beforeCount = probes.length;
            visible = "visible";
            visibleEpoch += 1;
            document.dispatchEvent(new Event("visibilitychange"));
            expect(probes.length).toBe(beforeCount + 1);
            stats.visibleResumes += 1;
          }
        } else if (roll < 90) {
          if (prng.int(6) === 0 && visible === "visible") {
            syncStopOnNextFetch = true;
          }
          await vi.advanceTimersByTimeAsync(PROBE_EVERY_MS);
          syncStopOnNextFetch = false;
          await settle();
          if (stopped) {
            expect(vi.getTimerCount()).toBe(0);
          }
        } else {
          stopped = true;
          stopFn();
          expect(vi.getTimerCount()).toBe(0);
        }
      }

      if (!stopped) {
        stopped = true;
        stopFn();
      }
      expect(vi.getTimerCount()).toBe(0);
    }

    // Anti-vacuity assertions
    expect(stats.validReadings).toBeGreaterThan(5);
    expect(stats.hiddenAborts).toBeGreaterThan(5);
    expect(stats.visibleResumes).toBeGreaterThan(5);
    expect(stats.syncStopsDuringFetch).toBeGreaterThan(0);
    expect(stats.staleEntriesDropped).toBeGreaterThan(3);
  });
});
