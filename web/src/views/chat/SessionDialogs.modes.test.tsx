// @vitest-environment jsdom
// A model write whose response never arrives cannot leave Apply busy forever. Its result is uncertain, so the optimistic
// pick stays visible for the session push instead of being rolled back as though the hub had refused it.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { pastHub, setToken } from "../../lib/api";
import { reset, getSession, upsertSession } from "../../lib/store";
import type { Session } from "../../lib/types";
import { applyModes } from "./SessionDialogs";

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (load) => ({ ...await load<typeof import("../../ui/atoms")>(), toast }));

beforeEach(async () => {
  await initI18n("en");
  setToken("synthetic-mode-owner");
  reset();
  toast.mockClear();
  vi.useFakeTimers();
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => new Promise<Response>((_resolve, reject) => {
    init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
  })));
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("rolls back an optimistic pick when the hub explicitly refuses it", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ code: "timeout", error: "Request timed out" }), { status: 502, headers: { "Content-Type": "application/json" } })));
  const session = { machine_id: "m", session_id: "s", title: "Probe", status: "idle", model: "old-model" } as Session;
  upsertSession(session);
  await expect(applyModes(() => session, { model: "new-model" })).resolves.toBe(false);
  expect(getSession("m", "s")?.model).toBe("old-model");
  expect(toast).toHaveBeenCalledWith("Couldn't change: The request timed out. The computer may be busy or the network unstable. Check whether it went through, then try again later.", "error");
  expect(toast).not.toHaveBeenCalledWith(expect.stringContaining("may have been applied"), "error");
});

it("ends an unconfirmed model write with a reason without rolling back a change that may have run", async () => {
  const session = { machine_id: "m", session_id: "s", title: "Probe", status: "idle", model: "old-model" } as Session;
  upsertSession(session);
  let result: boolean | "pending" = "pending";
  void applyModes(() => session, { model: "new-model" }).then((ok) => { result = ok; });
  await vi.advanceTimersByTimeAsync(pastHub(90_000) - 1);
  expect(result).toBe("pending");
  await vi.advanceTimersByTimeAsync(1);
  expect(result).toBe(false);
  expect(getSession("m", "s")?.model).toBe("new-model");
  expect(toast).toHaveBeenCalledWith("The Persona server didn't confirm the change within 95 seconds. It may have been applied; check the current settings before trying again.", "error");
});

it("toasts next-start confirmation and reconciles session when node answers applied=resume", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ ok: true, changed: true, applied: "resume" }), { status: 200, headers: { "Content-Type": "application/json" } })));
  const session = {
    machine_id: "m",
    session_id: "s",
    title: "Stopped",
    agent: "claude",
    status: "offline",
    state: "offline",
    permission_mode: "default",
    capabilities: { read: true, terminal: true },
  } as Session;
  upsertSession(session);
  await expect(applyModes(() => getSession("m", "s") ?? session, { permission_mode: "bypassPermissions", model: "claude-opus-4-6", effort: "high" })).resolves.toBe(true);
  const updated = getSession("m", "s");
  expect(updated?.permission_mode).toBe("bypassPermissions");
  expect(updated?.requested_model).toBe("claude-opus-4-6");
  expect(updated?.effort).toBe("high");
  expect(updated?.bypass_pending).toBeUndefined();
  expect(toast).toHaveBeenCalledWith("Saved. Takes effect on next start.");
});

// A model picked while the Agent works waits for its turn (#38181): drawn as pending_model, the model it runs kept.
it("draws a queued model as pending, keeps it when queued, drops it on cancel, and puts it back when refused", async () => {
  const sent: unknown[] = [];
  const answers = [{ ok: true, queued: true }, { ok: true, cancelled: true }];
  vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
    sent.push(JSON.parse(String(init?.body)));
    const answer = answers.shift();
    return answer
      ? new Response(JSON.stringify(answer), { status: 200, headers: { "Content-Type": "application/json" } })
      : new Response(JSON.stringify({ code: "busy", error: "Antigravity session is busy" }), { status: 409, headers: { "Content-Type": "application/json" } });
  }));
  upsertSession({ machine_id: "m", session_id: "s", title: "Probe", status: "working", model: "old-model" } as Session);
  const latest = () => getSession("m", "s")!;
  await expect(applyModes(latest, { model: "new-model", effort: "high", queue: true })).resolves.toBe(true);
  expect(latest()).toMatchObject({ model: "old-model", pending_model: { model: "new-model", effort: "high" } });
  await expect(applyModes(latest, { cancel_queued_model: true })).resolves.toBe(true);
  expect(latest().pending_model).toBeUndefined();
  await expect(applyModes(latest, { model: "new-model", queue: true })).resolves.toBe(false);
  expect(latest().pending_model).toBeUndefined();
  expect(sent).toEqual([{ model: "new-model", effort: "high", queue: true }, { cancel_queued_model: true }, { model: "new-model", queue: true }]);
});

it("draws a queued pick the session took at once (no queued in the answer) as its model", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } })));
  upsertSession({ machine_id: "m", session_id: "s", title: "Probe", status: "working", model: "old-model" } as Session);
  await expect(applyModes(() => getSession("m", "s")!, { model: "new-model", queue: true })).resolves.toBe(true);
  expect(getSession("m", "s")).toMatchObject({ model: "new-model" });
  expect(getSession("m", "s")?.pending_model).toBeUndefined();
});
