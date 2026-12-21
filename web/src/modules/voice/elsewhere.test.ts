// @vitest-environment jsdom
// Calls on the owner's other devices (#21320): read once the module is in, only the ones not here; read again on the
// live_calls message and on the socket's hello; an older hub (404) is not asked again; ending one shows it ending at
// once and asks the hub; a device without a name goes by what it is. A render starts nothing: the first subscriber does.
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { LiveCall } from "../../lib/live-calls-wire";

const hub = vi.hoisted(() => ({ listeners: new Map<string, ((m: Record<string, unknown>) => void)[]>(), calls: [] as unknown[], status: 200, posts: [] as string[] }));
vi.mock("../../lib/store", () => ({
  onHubEvent: (type: string, l: (m: Record<string, unknown>) => void) => {
    hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
    return () => hub.listeners.set(type, (hub.listeners.get(type) ?? []).filter((x) => x !== l));
  },
}));
vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn(async (path: string, init?: { method?: string }) => {
      if (init?.method === "POST") {
        hub.posts.push(path);
        return {};
      }
      if (hub.status !== 200) throw new real.ApiError(hub.status, "no", {});
      return { calls: hub.calls };
    }),
  };
});

import { ApiError, api, setToken } from "../../lib/api";
import { callsElsewhere, deviceLabel, endCallElsewhere, readCallsElsewhere, resetCallsElsewhere, useCallsElsewhere } from "./elsewhere";

const call = (id: string, more: Record<string, unknown> = {}) => ({
  id, kind: "voice", device: { id: "dev_phone", name: "iPhone", kind: "phone" }, machine_id: "server", session_id: "main1",
  started_at: "2026-12-03T09:00:00Z", ...more,
}) as unknown as LiveCall;
const settle = async () => {
  for (let i = 0; i < 5; i++) await Promise.resolve();
};
const tell = (type: string, m: Record<string, unknown> = {}) => hub.listeners.get(type)?.forEach((l) => l({ type, ...m }));

beforeEach(() => {
  resetCallsElsewhere();
  hub.listeners.clear();
  hub.calls = [];
  hub.status = 200;
  hub.posts = [];
  vi.mocked(api).mockClear();
});
afterEach(() => {
  resetCallsElsewhere();
  setToken("");
});

describe("calls on the owner's other devices", () => {
  it("shows only the calls not here, and reads again on live_calls and hello", async () => {
    hub.calls = [call("voice-1"), call("voice-2", { here: true })];
    expect(callsElsewhere()).toEqual([]); // the first look starts the read
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-1"]);
    hub.calls = [];
    tell("live_calls");
    await settle();
    expect(callsElsewhere()).toEqual([]);
    hub.calls = [call("voice-3")];
    tell("hello");
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-3"]);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(3);
  });

  it("starts reading when the first component subscribes, not while one renders", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    hub.calls = [call("voice-1")];
    function Calls() {
      return createElement("span", null, useCallsElsewhere().map((c) => c.id).join(","));
    }
    expect(renderToStaticMarkup(createElement(Calls))).toBe("<span></span>"); // a render alone: no read, no listener
    expect(vi.mocked(api)).not.toHaveBeenCalled();
    expect(hub.listeners.size).toBe(0);
    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => root.render(createElement(Calls)));
    await act(settle);
    expect(host.textContent).toBe("voice-1");
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
    act(() => root.unmount());
  });

  it("asks an older hub once (404) and shows nothing", async () => {
    hub.status = 404;
    callsElsewhere();
    await settle();
    tell("live_calls");
    await readCallsElsewhere();
    expect(callsElsewhere()).toEqual([]);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
  });

  it("keeps what shows when a read fails otherwise", async () => {
    hub.calls = [call("voice-1")];
    callsElsewhere();
    await settle();
    hub.status = 503;
    tell("live_calls");
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-1"]);
  });

  it("shows a call ending at once and asks the hub to end it", async () => {
    hub.calls = [call("voice-1")];
    callsElsewhere();
    await settle();
    const done = endCallElsewhere(callsElsewhere()[0]!);
    expect(callsElsewhere()[0]!.ending).toBe(true);
    await done;
    expect(hub.posts).toEqual(["/assistant/live-calls/voice-1/end"]);
  });

  it("names a device by the hub's name, else by what it is", () => {
    expect(deviceLabel(call("a"))).toBe("iPhone");
    expect(deviceLabel(call("a", { device: { id: "d", kind: "phone" } }))).toBe(t("voice.device_phone"));
    expect(deviceLabel(call("a", { device: { id: "d", name: "  ", kind: "web" } }))).toBe(t("voice.device_web"));
    expect(deviceLabel(call("a", { device: { id: "d" } }))).toBe(t("voice.device_other"));
  });

  it("ignores a stale 404 rejection from a superseded read without latching missing", async () => {
    let rejectFirst!: (err: unknown) => void;
    const first = new Promise<never>((_resolve, reject) => {
      rejectFirst = reject;
    });
    vi.mocked(api).mockImplementationOnce(() => first);

    const p1 = readCallsElsewhere();
    hub.calls = [call("voice-2")];
    await readCallsElsewhere();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-2"]);

    rejectFirst(new ApiError(404, "not found", {}));
    await p1;
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-2"]);

    hub.calls = [call("voice-3")];
    await readCallsElsewhere();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-3"]);
  });

  it("clears calls, drops stale in-flight reads, and resets the 404 latch on credential change", async () => {
    setToken("owner-a");
    hub.calls = [call("voice-a")];
    callsElsewhere();
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-a"]);

    let resolveStale!: (value: { calls: unknown[] }) => void;
    const stale = new Promise<{ calls: unknown[] }>((resolve) => {
      resolveStale = resolve;
    });
    vi.mocked(api).mockImplementationOnce(() => stale);
    const pending = readCallsElsewhere();

    setToken("owner-b");
    expect(callsElsewhere()).toEqual([]);

    resolveStale({ calls: [call("voice-stale")] });
    await pending;
    expect(callsElsewhere()).toEqual([]);

    // Latch 404 on an older hub, then switch credentials to a newer hub.
    hub.status = 404;
    await readCallsElsewhere();
    expect(callsElsewhere()).toEqual([]);

    hub.status = 200;
    hub.calls = [call("voice-c")];
    setToken("owner-c");
    tell("hello");
    await settle();
    expect(callsElsewhere().map((c) => c.id)).toEqual(["voice-c"]);
  });
});
