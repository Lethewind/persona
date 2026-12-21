// @vitest-environment jsdom
// The automatic earlier pages stop after MAX_AUTO_EARLIER_FILLS in a row until the reader scrolls by hand. A scroll the
// reader did not make (the one that keeps their place after a page lands, past 300) re-armed them forever, and the chat
// kept reading and redrawing (#36511).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import type { NavRail } from "./NavRail";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: q.includes("pointer: fine"), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
vi.mock("../shell/chat/Composer", async (importOriginal) => ({ ...await importOriginal<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  error: "",
  hasMore: true,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
const rail = vi.hoisted(() => ({ props: null as React.ComponentProps<typeof NavRail> | null }));
vi.mock("./NavRail", async (importOriginal) => ({
  ...await importOriginal<typeof import("./NavRail")>(),
  NavRail: (props: React.ComponentProps<typeof NavRail>) => { rail.props = props; return null; },
}));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

import { applyCompleteSessions, reset } from "../../lib/store";
import { resetPullGatesForTests } from "../../lib/pull-gate";
const { ChatView } = await import("../shell/chat/ChatView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let size = { scrollHeight: 0, clientHeight: 0 };
beforeEach(() => {
  vi.useFakeTimers();
  rail.props = null;
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200 }))));
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(() => size.scrollHeight);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(() => size.clientHeight);
  // as a browser clamps it: a view with nothing to scroll stays at 0
  let top = 0;
  vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
  vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation((v: number) => { top = Math.max(0, Math.min(v, size.scrollHeight - size.clientHeight)); });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetPullGatesForTests(); // a case's failed index read must not hold the next case's back
  vi.restoreAllMocks();
  vi.clearAllTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const row = { machine_id: "mac", session_id: "s1", title: "s1", cwd: "/code", status: "idle", state: "idle" } as Session;
const background: Item[] = [
  { id: "u1#0", seq: 10, ts: "2026-11-11T08:00:00Z", role: "user", kind: "text", text: "a report from another conversation" },
  { id: "a1#0", seq: 11, ts: "2026-11-11T08:00:30Z", role: "assistant", kind: "text", text: "noted" },
];

async function open(view: { scrollHeight: number; clientHeight: number }, hasMore = true) {
  size = view;
  const loadEarlier = vi.fn(() => Promise.resolve(undefined));
  Object.assign(transcript, { items: [], hasMore: false, loading: true, loadingEarlier: false, earlierPage: undefined, streaming: "", loadEarlier });
  act(() => applyCompleteSessions([row]));
  act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
  // the hub's first page comes in
  Object.assign(transcript, { items: background, hasMore, loading: false });
  act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
  for (let i = 0; i < 3; i++) await act(async () => { await vi.advanceTimersByTimeAsync(100); });
  return loadEarlier;
}

describe("automatic earlier pages", () => {
  it("are not re-armed by scrolls the reader did not make, and are by the reader's own wheel", async () => {
    const loadEarlier = await open({ scrollHeight: 2000, clientHeight: 800 });
    const sc = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const scroll = () => act(() => void sc.dispatchEvent(new Event("scroll")));
    for (let i = 0; i < 8; i++) {
      // the place kept after a page lands, then back near the top: no wheel, finger or key
      sc.scrollTop = 600;
      scroll();
      sc.scrollTop = 0;
      scroll();
      await act(async () => { await vi.advanceTimersByTimeAsync(100); });
    }
    const automatic = loadEarlier.mock.calls.length;
    expect(automatic).toBeGreaterThan(0);
    expect(automatic).toBeLessThanOrEqual(4);
    // the reader's own wheel up near the top pages again
    act(() => void sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true })));
    sc.scrollTop = 600;
    scroll();
    sc.scrollTop = 0;
    scroll();
    await act(async () => { await vi.advanceTimersByTimeAsync(100); });
    expect(loadEarlier.mock.calls.length).toBeGreaterThan(automatic);
  });
});
