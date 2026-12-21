// @vitest-environment jsdom
// An open chat on a paging hub reads its row again only for a sessions_list hint about it (#6685): every other
// session's change used to cost one exact lookup per hint.
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useCodexThread } from "./codex-waiting";
import { DETAIL_HINT_MS, useRuntimeSession } from "./runtime-session";
import { AWAY_HINT_MS } from "./session-list";
import { applyCompleteSessions, connect, getState, reset } from "./store";
import type { Session } from "./types";

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor(public url: string) { Socket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
}
const open: Session = { machine_id: "demo", session_id: "open", title: "Open chat", cwd: "/demo", status: "idle", state: "idle" };
let lookups: number;
let indexAt: string;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  lookups = 0;
  indexAt = "r1";
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("localStorage", { getItem: () => "demo-token", setItem: () => {}, removeItem: () => {} });
  vi.stubGlobal("fetch", vi.fn(async (path: string) => {
    const url = new URL(path, "http://demo");
    if (url.pathname.endsWith("/api/v1/sessions") && url.searchParams.get("session_id") === "open") {
      lookups++;
      return Response.json({ sessions: [open], remove: [], total: 1, has_more: false, revision: indexAt });
    }
    return Response.json({});
  }));
});
afterEach(() => { reset(); vi.useRealTimers(); vi.unstubAllGlobals(); });
const settle = () => act(() => vi.advanceTimersByTimeAsync(200));
// how long a read a hint started holds the next one (#36064): one a hint asked for has gone by then
const windowEnd = () => act(() => vi.advanceTimersByTimeAsync(DETAIL_HINT_MS));

describe("an open chat and sessions_list hints", () => {
  it("follows a waiting Codex into a compact list row and reads its complete controls", async () => {
    const waiting = { ...open, session_id: "waiting", agent: "codex", pane_id: "p1", awaiting_first_message: true };
    const thread = { ...open, agent: "codex", pane_id: "p1", capabilities: { model: true }, model: "gpt-test", effort: "high", efforts: ["high"] };
    let attached = false;
    vi.stubGlobal("fetch", vi.fn(async (path: string) => {
      const url = new URL(path, "http://demo");
      if (!url.pathname.endsWith("/api/v1/sessions") || url.searchParams.has("counts")) return Response.json({});
      const exact = url.searchParams.get("session_id");
      const row = attached ? (exact === "waiting" ? undefined : exact ? thread : { ...thread, waiting: false }) : exact ? waiting : { ...waiting, waiting: false };
      const sessions = row ? [row] : [];
      return Response.json({ sessions, remove: url.searchParams.has("since") ? ['["demo","waiting"]'] : [], total: sessions.length, has_more: false, revision: attached ? "r2" : "r1" });
    }));
    connect();
    Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    applyCompleteSessions([waiting]);
    const Probe = () => {
      const sid = useCodexThread(waiting) ?? waiting.session_id;
      const { session } = useRuntimeSession("demo", sid);
      return createElement("div", null, session?.capabilities?.model ? `${session.model} ${session.effort}` : "Waiting");
    };
    const container = document.createElement("div");
    const root = createRoot(container);
    try {
      await act(async () => root.render(createElement(Probe)));
      await settle();
      expect(container.textContent).toBe("Waiting");
      attached = true;
      Socket.last.push({ type: "sessions_list", since: "r1", revision: "r2", changed: [["demo", "waiting"], ["demo", "open"]] });
      await act(() => vi.advanceTimersByTimeAsync(2_100));
      await settle();
      expect(container.textContent).toBe("gpt-test high");
      expect(getState().sessions.demo.find((row) => row.session_id === "open")?.efforts).toEqual(["high"]);
    } finally {
      act(() => root.unmount());
    }
  });

  it("asks for the changed rows, and reads its row only when a hint names it or cannot say", async () => {
    connect();
    expect(new URL(Socket.last.url).searchParams.get("features")?.split(",")).toContain("sessions_list_changes");
    Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    await settle();
    const Probe = () => { useRuntimeSession("demo", "open"); return null; };
    const root = createRoot(document.createElement("div"));
    try {
      await act(async () => root.render(createElement(Probe)));
      await settle();
      expect(lookups).toBe(1);

      // ten other sessions change, one hint each, in an unbroken chain from the revision the answer stands at
      for (let i = 1; i <= 10; i++) {
        indexAt = `r${i + 1}`;
        Socket.last.push({ type: "sessions_list", revision: indexAt, since: `r${i}`, changed: [["demo", `other-${i}`]] });
        await settle();
      }
      expect(lookups).toBe(1);

      // this chat changes
      indexAt = "r12";
      Socket.last.push({ type: "sessions_list", revision: "r12", since: "r11", changed: [["demo", "other-11"], ["demo", "open"]] });
      await settle();
      expect(lookups).toBe(2);

      // a gap in the chain (a hint this page missed or a change no hint listed), then a hint without the fields
      indexAt = "r14";
      Socket.last.push({ type: "sessions_list", revision: "r14", since: "r13", changed: [["demo", "other-12"]] });
      await windowEnd();
      expect(lookups).toBe(3);
      indexAt = "r15";
      Socket.last.push({ type: "sessions_list", revision: "r15" });
      await windowEnd();
      expect(lookups).toBe(4);
      // and back in the chain
      Socket.last.push({ type: "sessions_list", revision: "r16", since: "r15", changed: [["other-machine", "open"]] });
      await settle();
      expect(lookups).toBe(4);
    } finally {
      act(() => root.unmount());
    }
  });

  it("reads its row once a window while hints keep naming it, and at once after a quiet one (#36064)", async () => {
    connect();
    Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    await settle();
    const Probe = () => { useRuntimeSession("demo", "open"); return null; };
    const root = createRoot(document.createElement("div"));
    try {
      await act(async () => root.render(createElement(Probe)));
      await settle();
      expect(lookups).toBe(1);
      // the first hint that names the chat reads at once
      indexAt = "r2";
      Socket.last.push({ type: "sessions_list", revision: "r2", since: "r1", changed: [["demo", "open"]] });
      await act(() => vi.advanceTimersByTimeAsync(0));
      expect(lookups).toBe(2);
      // its agent at work: five more hints name it inside the window, and share one read at its end
      for (let i = 3; i <= 7; i++) {
        indexAt = `r${i}`;
        Socket.last.push({ type: "sessions_list", revision: indexAt, since: `r${i - 1}`, changed: [["demo", "open"]] });
        await act(() => vi.advanceTimersByTimeAsync(100));
      }
      expect(lookups).toBe(2);
      await windowEnd();
      expect(lookups).toBe(3);
      await windowEnd();
      expect(lookups).toBe(3);
      // quiet again: the next one reads at once
      indexAt = "r8";
      Socket.last.push({ type: "sessions_list", revision: "r8", since: "r7", changed: [["demo", "open"]] });
      await act(() => vi.advanceTimersByTimeAsync(0));
      expect(lookups).toBe(4);
    } finally {
      act(() => root.unmount());
    }
  });

  it("waits AWAY_HINT_MS for its row's read while the window has no focus, and reads it at the shown pace when it has it again (#36064)", async () => {
    connect();
    Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup"] });
    await settle();
    const Probe = () => { useRuntimeSession("demo", "open"); return null; };
    const root = createRoot(document.createElement("div"));
    try {
      await act(async () => root.render(createElement(Probe)));
      await settle();
      expect(lookups).toBe(1);
      window.dispatchEvent(new Event("blur")); // jsdom's document.hasFocus() is false: nothing has the focus
      indexAt = "r2";
      Socket.last.push({ type: "sessions_list", revision: "r2", since: "r1", changed: [["demo", "open"]] });
      await act(() => vi.advanceTimersByTimeAsync(0));
      expect(lookups).toBe(2); // the first after a quiet window reads at once
      indexAt = "r3";
      Socket.last.push({ type: "sessions_list", revision: "r3", since: "r2", changed: [["demo", "open"]] });
      await act(() => vi.advanceTimersByTimeAsync(DETAIL_HINT_MS + 1_000));
      expect(lookups).toBe(2); // past the shown pace, inside the away one
      act(() => { window.dispatchEvent(new Event("focus")); });
      await act(() => vi.advanceTimersByTimeAsync(0));
      expect(lookups).toBe(3);
      await act(() => vi.advanceTimersByTimeAsync(AWAY_HINT_MS));
      expect(lookups).toBe(3);
    } finally {
      window.dispatchEvent(new Event("focus"));
      act(() => root.unmount());
    }
  });
});
