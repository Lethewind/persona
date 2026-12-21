// @vitest-environment jsdom
// Regression tests for #25188: after a history rewrite whose newest page is entirely unpromoted background rounds,
// splitBackgroundActivity moves every row into Background activity and the main timeline has zero rows. The old
// unconditional suppressAutoEarlier lock then stopped both automatic older-page paging and recovery gestures,
// leaving a blank white pane. Covers:
// - an all-quiet rewritten page with older history keeps auto-paging armed (loadEarlier fires without a gesture);
// - a rewritten page that still paints rows keeps the cascade guard, while an explicit upward gesture on a
//   non-scrollable view releases it and pages directly (wheel and PageUp);
// - history exhausted with only hidden background rounds shows a plain localized note whose button opens
//   Background activity instead of a blank screen.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { initI18n, t } from "../../i18n";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: q.includes("pointer: fine"), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../shell/chat/Composer", async (importOriginal) => ({ ...await importOriginal<typeof import("../shell/chat/Composer")>(), Composer: () => null }));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  history: "h1" as string | undefined,
  replaceEpoch: 0,
  reconcileEpoch: 0,
  pageEpoch: 0,
  replacing: false,
  loading: false,
  firstRead: true,
  error: "",
  hasMore: true,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
}));
// A second independent transcript for the SplitStage attribution case: the second pane mounts a ChatView under a
// distinct sid so each pane's window key handler drives its own loader spy. The sid literal duplicates SID_SPLIT_B
// below because the vi.mock factory is hoisted above the test module's const declarations.
const transcriptSplitB = vi.hoisted(() => ({
  items: [] as Item[],
  history: "h1" as string | undefined,
  replaceEpoch: 0,
  reconcileEpoch: 0,
  pageEpoch: 0,
  replacing: false,
  loading: false,
  firstRead: true,
  error: "",
  hasMore: true,
  loadingEarlier: false,
  earlierPage: undefined as symbol | undefined,
  streaming: "",
  loadEarlier: (() => Promise.resolve(undefined)) as () => Promise<symbol | undefined>,
}));
vi.mock("./useTranscript", () => ({
  useTranscript: (_mid: string, sid: string) => (sid === "blank-main-split-b" ? transcriptSplitB : transcript),
}));
vi.mock("./NavRail", async (importOriginal) => ({
  ...await importOriginal<typeof import("./NavRail")>(),
  NavRail: () => null,
}));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

import { openFirstScreenGateForRoute } from "../../lib/first-screen-gate";
import { resetRoster, setRoster } from "../../lib/managers";
import { outboxKey } from "../../lib/outbox";
import { applyCompleteSessions, getState, reset, setOutbox } from "../../lib/store";
const { ChatView } = await import("../shell/chat/ChatView");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "mac";
const SID = "blank-main";

let host: HTMLDivElement;
let root: Root;
let size = { scrollHeight: 0, clientHeight: 0 };
let top = 0;

const row = {
  machine_id: MID,
  session_id: SID,
  title: "Main conversation",
  cwd: "/code",
  status: "idle",
  state: "idle",
  assistant: true,
} as Session;

const visibleItems: Item[] = [
  { id: "u2#0", seq: 20, ts: "2026-12-07T07:02:00Z", role: "user", kind: "text", text: "What should I do today?" },
  { id: "a2#0", seq: 21, ts: "2026-12-07T07:02:10Z", role: "assistant", kind: "text", text: "Here is the plan." },
];

// A completed, unpromoted supervision round in the main conversation: its input carries supervision provenance and
// the round has no user-facing receipt, so chatLines marks it `activity` and splitBackgroundActivity moves it out
// of the main timeline into Background activity.
const quietBackgroundItems: Item[] = [
  {
    id: "quiet-u#0", seq: 100, ts: "2026-12-07T08:00:00Z", role: "user", kind: "text",
    text: "A scheduled background check", source: { kind: "supervision" },
  },
];

const flush = async (rounds = 6) => {
  for (let i = 0; i < rounds; i++) {
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  }
};

beforeEach(() => {
  localStorage.clear();
  top = 0;
  size = { scrollHeight: 2000, clientHeight: 800 };
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }))));
  // The double-rAF open of Background activity and the first-paint paging gate settle on real timer ticks.
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => window.setTimeout(() => cb(performance.now()), 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => window.clearTimeout(id));
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(() => size.scrollHeight);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(() => size.clientHeight);
  vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
  vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation((v: number) => {
    top = Math.max(0, Math.min(v, Math.max(0, size.scrollHeight - size.clientHeight)));
  });
  for (const key of Object.keys(getState().outbox)) setOutbox(key, []);
  openFirstScreenGateForRoute({ name: "persona" });
  getState().assistant = { machine_id: MID, main: SID, conversations: [] };
  applyCompleteSessions([row]);
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Assistant", online: true, feed_tail: true }] });
  Object.assign(transcript, {
    items: visibleItems,
    history: "h1",
    replaceEpoch: 0,
    reconcileEpoch: 0,
    pageEpoch: 0,
    replacing: false,
    loading: false,
    firstRead: true,
    error: "",
    hasMore: true,
    loadingEarlier: false,
    earlierPage: undefined,
    streaming: "",
    loadEarlier: vi.fn(() => Promise.resolve(undefined)),
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  resetRoster();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const renderChat = () => act(() => root.render(<ChatView mid={MID} sid={SID} assistant inPage />));
const scroller = () => host.querySelector<HTMLElement>("[data-chat-scroll]")!;

describe("ChatView blank main timeline after a background-only history rewrite (#25188)", () => {
  it("auto-loads the previous page when a rewrite leaves only hidden background rounds and history remains", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    Object.assign(transcript, { loadEarlier });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();
    expect(scroller().textContent).toContain("Here is the plan.");

    // The rewrite replaces the newest page with a page of quiet background rounds; the rendered timeline collapses.
    size = { scrollHeight: 300, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: quietBackgroundItems, history: "h2", replaceEpoch: 1 });
    renderChat();
    await flush();

    expect(loadEarlier).toHaveBeenCalledTimes(1);
    // The hidden round never paints in the main timeline, and the exhausted-history hint stays away while hasMore.
    expect(scroller().textContent).not.toContain("A scheduled background check");
    expect(host.querySelector("[data-testid='quiet-background-hint']")).toBeNull();
  });

  it("keeps the rewrite cascade guard for visible rows, but an upward wheel on a non-scrollable view pages directly", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    Object.assign(transcript, { loadEarlier });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();

    // Rewrite to a short page that still paints the owner exchange: the cascade guard must stay locked.
    size = { scrollHeight: 350, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: visibleItems, history: "h2", replaceEpoch: 1 });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();

    // An explicit upward wheel over the non-scrollable pane (the browser sends no scroll event) releases the guard
    // and pages the previous history through the gesture path.
    act(() => {
      scroller().dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true, cancelable: true }));
    });
    await flush(2);
    expect(loadEarlier).toHaveBeenCalledTimes(1);
  });

  it("pages on PageUp when the rewritten view cannot scroll", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    Object.assign(transcript, { loadEarlier });
    renderChat();
    await flush();

    size = { scrollHeight: 350, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: visibleItems, history: "h2", replaceEpoch: 1 });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();

    act(() => {
      scroller().dispatchEvent(new KeyboardEvent("keydown", { key: "PageUp", bubbles: true, cancelable: true }));
    });
    await flush(2);
    expect(loadEarlier).toHaveBeenCalledTimes(1);
  });

  it("shows a plain localized note with a Background activity entry when history is exhausted and only quiet rounds remain", async () => {
    Object.assign(transcript, { items: quietBackgroundItems, history: "h1", replaceEpoch: 0, hasMore: false });
    size = { scrollHeight: 300, clientHeight: 800 };
    renderChat();
    await flush();

    const hint = host.querySelector<HTMLElement>("[data-testid='quiet-background-hint']");
    expect(hint).not.toBeNull();
    expect(hint?.textContent).toContain(t("chat-chatview.quiet_background_only_hint"));
    const action = host.querySelector<HTMLButtonElement>("[data-testid='quiet-background-hint-action']")!;
    expect(action.textContent).toBe(t("chat-chatview.background_activity"));

    act(() => { action.click(); });
    // openActivity opens through a double rAF; let that flip activityOpen and start the lazy dialog chunk first.
    await flush(4);
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush(10);
    expect(document.body.querySelector("[role='dialog']")).not.toBeNull();
    expect(document.body.querySelector("[data-background-activity]")).not.toBeNull();
  });

  it("auto-pages after a rewrite whose only outbox entry is deduped by session.queued and paints no bubble", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    Object.assign(transcript, { loadEarlier });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();
    expect(scroller().textContent).toContain("Here is the plan.");

    // The owner sent a message that is now held in the session queue: the raw outbox entry exists (outbox.length === 1)
    // but dedupeQueuedOutbox removes it because session.queued matches, so the timeline has zero rendered bubbles.
    const queuedText = "Queue this scheduled check please";
    act(() => setOutbox(outboxKey(MID, SID), [{
      id: "ob-queued-dedup", text: queuedText, images: [], at: Date.now(), state: "sent",
    }]));
    act(() => applyCompleteSessions([{ ...row, queued: [queuedText] }]));
    await flush(2);
    expect(scroller().textContent).not.toContain(queuedText);

    // The rewrite replaces the newest page with hidden background rounds; the guard must see zero rendered surfaces
    // (not the raw outbox length) and arm automatic older-page paging while hasMore stays true.
    size = { scrollHeight: 300, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: quietBackgroundItems, history: "h2", replaceEpoch: 1 });
    renderChat();
    await flush();

    expect(loadEarlier).toHaveBeenCalledTimes(1);
    expect(scroller().textContent).not.toContain("A scheduled background check");
    expect(host.querySelector("[data-testid='quiet-background-hint']")).toBeNull();
  });

  it("releases the rewrite guard when its temporary visible outbox bubble is later deduped and pages once", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    Object.assign(transcript, { loadEarlier });
    renderChat();
    await flush();

    // Before the rewrite the outbox entry is not yet represented in session.queued, so it paints a real bubble.
    const queuedText = "A message that briefly shows as an outbox bubble";
    act(() => setOutbox(outboxKey(MID, SID), [{
      id: "ob-temp-bubble", text: queuedText, images: [], at: Date.now(), state: "sending",
    }]));
    await flush(2);
    expect(scroller().textContent).toContain(queuedText);

    // The rewrite lands on a page of only hidden background rounds. The temporary visible outbox bubble is the sole
    // rendered surface, so the rewrite guard locks and no cascade paging happens.
    size = { scrollHeight: 300, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: quietBackgroundItems, history: "h2", replaceEpoch: 1 });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();
    expect(scroller().textContent).toContain(queuedText);

    // The hub accepts the send into the session queue: dedupe removes the temporary bubble and every rendered surface
    // is now zero while hasMore remains true. The rewrite-origin lock must release and page the previous history once.
    act(() => applyCompleteSessions([{ ...row, queued: [queuedText] }]));
    await flush(4);
    expect(loadEarlier).toHaveBeenCalledTimes(1);
    expect(scroller().textContent).not.toContain(queuedText);

    // The released lock is one-shot: the settled zero-surface frame must not page again.
    await flush(4);
    expect(loadEarlier).toHaveBeenCalledTimes(1);
  });

  it("keeps the rewrite guard armed through a light tap and recovers once when the sole temporary outbox bubble is deduped", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    Object.assign(transcript, { loadEarlier });
    renderChat();
    await flush();

    // The rewrite's sole rendered surface is a temporary outbox bubble the session queue has not accepted yet.
    const queuedText = "A message that is the only bubble when the reader taps";
    act(() => setOutbox(outboxKey(MID, SID), [{
      id: "ob-tap-then-dedupe", text: queuedText, images: [], at: Date.now(), state: "sending",
    }]));
    await flush(2);
    expect(scroller().textContent).toContain(queuedText);

    size = { scrollHeight: 300, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: quietBackgroundItems, history: "h2", replaceEpoch: 1 });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();
    expect(scroller().textContent).toContain(queuedText);

    // A light tap on the short pane is a touchstart without any move. The reader-move listener releases the
    // suppress lock, but it must not disarm the rewrite-origin marker: clearing it here used to make the zero-surface
    // recovery bail after the bubble vanished, leaving the pane blank with zero paging (#25188).
    act(() => {
      scroller().dispatchEvent(new TouchEvent("touchstart", {
        touches: [{ clientY: 120 } as Touch], bubbles: true, cancelable: true,
      }));
    });
    await flush(1);
    expect(loadEarlier).not.toHaveBeenCalled();

    // The hub accepts the send into the session queue: dedupe removes the sole bubble and every rendered surface is
    // zero while hasMore remains true. The marker survived the tap, so the recovery effect pages exactly once.
    act(() => applyCompleteSessions([{ ...row, queued: [queuedText] }]));
    await flush(4);
    expect(loadEarlier).toHaveBeenCalledTimes(1);
    expect(scroller().textContent).not.toContain(queuedText);

    // The recovery release is one-shot: the settled zero-surface frame must not page again.
    await flush(4);
    expect(loadEarlier).toHaveBeenCalledTimes(1);
  });

  it("shows the quiet hint with history exhausted when the only outbox entry is deduped by the queue", async () => {
    const queuedText = "A queued background check with no timeline bubble";
    act(() => setOutbox(outboxKey(MID, SID), [{
      id: "ob-queued-hint", text: queuedText, images: [], at: Date.now(), state: "sent",
    }]));
    act(() => applyCompleteSessions([{ ...row, queued: [queuedText] }]));
    Object.assign(transcript, { items: quietBackgroundItems, history: "h1", replaceEpoch: 0, hasMore: false });
    size = { scrollHeight: 300, clientHeight: 800 };
    renderChat();
    await flush();

    const hint = host.querySelector<HTMLElement>("[data-testid='quiet-background-hint']");
    expect(hint).not.toBeNull();
    expect(hint?.textContent).toContain(t("chat-chatview.quiet_background_only_hint"));
    expect(scroller().textContent).not.toContain(queuedText);
  });
});

describe("ChatView short-page reader gestures are filtered by target and fold (#25188)", () => {
  const touchEvent = (type: string, clientY: number) =>
    new TouchEvent(type, { touches: [{ clientY } as Touch], bubbles: true, cancelable: true });

  // Renders the protected short page: a rewrite that still paints the owner exchange keeps suppressAutoEarlier locked
  // until the gesture listener clears it. Geometry makes the scroller fit the viewport (no scroll range).
  const renderProtectedShortPage = async (loadEarlier: ReturnType<typeof vi.fn>) => {
    Object.assign(transcript, { loadEarlier });
    renderChat();
    await flush();
    size = { scrollHeight: 350, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: visibleItems, history: "h2", replaceEpoch: 1 });
    renderChat();
    await flush();
    expect(loadEarlier).not.toHaveBeenCalled();
  };

  const appendEditable = (kind: "textarea" | "input" | "contenteditable"): HTMLElement => {
    const el = document.createElement(kind === "contenteditable" ? "div" : kind);
    if (kind === "contenteditable") el.setAttribute("contenteditable", "true");
    scroller().append(el);
    return el;
  };

  it.each(["textarea", "input", "contenteditable"] as const)(
    "does not page when Home or ArrowUp is pressed inside a %s in the message list",
    async (kind) => {
      const loadEarlier = vi.fn(() => Promise.resolve(undefined));
      await renderProtectedShortPage(loadEarlier);
      const editable = appendEditable(kind);
      for (const key of ["Home", "ArrowUp"] as const) {
        act(() => {
          editable.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
        });
        await flush(1);
      }
      expect(loadEarlier).not.toHaveBeenCalled();
      editable.remove();
    },
  );

  it("does not page on wheel-up inside an inner fold that can still scroll upward", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    await renderProtectedShortPage(loadEarlier);
    const fold = document.createElement("div");
    fold.setAttribute("data-fold-scroll", "");
    fold.append(document.createElement("div"));
    scroller().append(fold);
    // The fold itself is scrolled down (scrollTop > 0), so wheel-up scrolls the fold, not the chat timeline.
    Object.defineProperty(fold, "scrollTop", { configurable: true, get: () => 40 });

    act(() => {
      fold.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true, cancelable: true }));
    });
    await flush(2);
    expect(loadEarlier).not.toHaveBeenCalled();
    fold.remove();
  });

  it.each(["wheel", "PageUp", "Home", "ArrowUp"] as const)(
    "pages exactly once on an upward %s gesture over the chat timeline itself",
    async (gesture) => {
      const loadEarlier = vi.fn(() => Promise.resolve(undefined));
      await renderProtectedShortPage(loadEarlier);
      const sc = scroller();
      act(() => {
        if (gesture === "wheel") {
          sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true, cancelable: true }));
        } else {
          sc.dispatchEvent(new KeyboardEvent("keydown", { key: gesture, bubbles: true, cancelable: true }));
        }
      });
      await flush(2);
      expect(loadEarlier).toHaveBeenCalledTimes(1);
    },
  );

  it.each(["PageUp", "Home", "ArrowUp"] as const)(
    "pages once on an upward %s key dispatched from document.body when the scroller is not focused",
    async (key) => {
      const loadEarlier = vi.fn(() => Promise.resolve(undefined));
      await renderProtectedShortPage(loadEarlier);
      // A real browser keeps focus on document.body until the reader clicks the list; the key event then bubbles
      // through window without crossing the scroller-bound reader-move listener, so only the window key handler runs.
      expect(document.activeElement === document.body || document.activeElement === null).toBe(true);
      act(() => {
        document.body.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
      });
      await flush(2);
      expect(loadEarlier).toHaveBeenCalledTimes(1);
    },
  );

  it("pages once per gesture on a downward touch pull past the threshold and ignores continued moves", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    await renderProtectedShortPage(loadEarlier);
    const sc = scroller();

    act(() => { sc.dispatchEvent(touchEvent("touchstart", 100)); });
    act(() => { sc.dispatchEvent(touchEvent("touchmove", 120)); }); // 20px pull-down past TOUCH_INTENT (8px)
    await flush(2);
    expect(loadEarlier).toHaveBeenCalledTimes(1);

    // Further moves within the same gesture must not trigger another page.
    act(() => { sc.dispatchEvent(touchEvent("touchmove", 150)); });
    act(() => { sc.dispatchEvent(touchEvent("touchmove", 180)); });
    await flush(2);
    expect(loadEarlier).toHaveBeenCalledTimes(1);

    // touchend resets the per-gesture marker; a new pull in a new gesture pages again.
    act(() => { sc.dispatchEvent(touchEvent("touchend", 180)); });
    act(() => { sc.dispatchEvent(touchEvent("touchstart", 100)); });
    act(() => { sc.dispatchEvent(touchEvent("touchmove", 126)); });
    await flush(2);
    expect(loadEarlier).toHaveBeenCalledTimes(2);
  });

  it("does not page on an upward touch swipe on the non-scrollable short page", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    await renderProtectedShortPage(loadEarlier);
    const sc = scroller();

    act(() => { sc.dispatchEvent(touchEvent("touchstart", 200)); });
    act(() => { sc.dispatchEvent(touchEvent("touchmove", 160)); }); // finger moves up: older direction is not a pull-down
    await flush(2);
    expect(loadEarlier).not.toHaveBeenCalled();
  });

  it("does not page on a downward touch pull inside a fold that can still scroll upward", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    await renderProtectedShortPage(loadEarlier);
    const fold = document.createElement("div");
    fold.setAttribute("data-fold-scroll", "");
    fold.append(document.createElement("div"));
    scroller().append(fold);
    Object.defineProperty(fold, "scrollTop", { configurable: true, get: () => 40 });

    act(() => { fold.dispatchEvent(touchEvent("touchstart", 100)); });
    act(() => { fold.dispatchEvent(touchEvent("touchmove", 120)); });
    await flush(2);
    expect(loadEarlier).not.toHaveBeenCalled();
    fold.remove();
  });
});

describe("ChatView split-pane keyboard ownership (#25188)", () => {
  // Must stay in sync with the sid literal in the hoisted useTranscript mock above.
  const SID_SPLIT_B = "blank-main-split-b";
  const PANE_A = "pane-a";
  const PANE_B = "pane-b";

  // Mirrors SplitStage's pane card: each pane carries data-split-pane and data-focused, and mounts its own ChatView
  // with its own window keydown listener. The buttons stand in for a focused control inside each pane card.
  const SplitHarness = () => (
    <div>
      <div data-split-pane={PANE_A} data-focused="true">
        <button type="button" data-testid="split-pane-a-button">Pane A action</button>
        <ChatView mid={MID} sid={SID} assistant inPage />
      </div>
      <div data-split-pane={PANE_B} data-focused="false">
        <button type="button" data-testid="split-pane-b-button">Pane B action</button>
        <ChatView mid={MID} sid={SID_SPLIT_B} assistant inPage />
      </div>
    </div>
  );

  const paneCard = (id: string) => host.querySelector<HTMLElement>(`[data-split-pane="${id}"]`)!;
  const paneScroller = (id: string) => paneCard(id).querySelector<HTMLElement>("[data-chat-scroll]")!;
  const paneButton = (testid: string) => host.querySelector<HTMLButtonElement>(`[data-testid="${testid}"]`)!;

  // Mounts two short rewritten pages that each still paint the owner exchange, so each rewrite arms its guard and
  // neither auto-pages. The global geometry mock makes every scroller fit the viewport (no scroll range).
  const renderSplitShortPages = async (loadA: ReturnType<typeof vi.fn>, loadB: ReturnType<typeof vi.fn>) => {
    Object.assign(transcript, { loadEarlier: loadA });
    Object.assign(transcriptSplitB, {
      items: visibleItems,
      history: "h1",
      replaceEpoch: 0,
      reconcileEpoch: 0,
      pageEpoch: 0,
      replacing: false,
      loading: false,
      firstRead: true,
      error: "",
      hasMore: true,
      loadingEarlier: false,
      earlierPage: undefined,
      streaming: "",
      loadEarlier: loadB,
    });
    act(() => applyCompleteSessions([row, { ...row, session_id: SID_SPLIT_B, title: "Second pane" }]));
    act(() => root.render(<SplitHarness />));
    await flush();

    size = { scrollHeight: 350, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, { items: visibleItems, history: "h2", replaceEpoch: 1 });
    Object.assign(transcriptSplitB, { items: visibleItems, history: "h2", replaceEpoch: 1 });
    act(() => root.render(<SplitHarness />));
    await flush();

    expect(loadA).not.toHaveBeenCalled();
    expect(loadB).not.toHaveBeenCalled();
    expect(paneScroller(PANE_A)).not.toBeNull();
    expect(paneScroller(PANE_B)).not.toBeNull();
  };

  it("pages only the pane that owns the button-targeted PageUp key event", async () => {
    const loadA = vi.fn(() => Promise.resolve(undefined));
    const loadB = vi.fn(() => Promise.resolve(undefined));
    await renderSplitShortPages(loadA, loadB);

    act(() => {
      paneButton("split-pane-a-button").dispatchEvent(
        new KeyboardEvent("keydown", { key: "PageUp", bubbles: true, cancelable: true }),
      );
    });
    await flush(2);
    expect(loadA).toHaveBeenCalledTimes(1);
    expect(loadB).not.toHaveBeenCalled();

    // The reverse direction is owned by pane B: its button's PageUp pages B only, while A stays at one call.
    act(() => {
      paneButton("split-pane-b-button").dispatchEvent(
        new KeyboardEvent("keydown", { key: "PageUp", bubbles: true, cancelable: true }),
      );
    });
    await flush(2);
    expect(loadB).toHaveBeenCalledTimes(1);
    expect(loadA).toHaveBeenCalledTimes(1);
  });

  it("routes a document.body-focused PageUp to the data-focused pane only", async () => {
    const loadA = vi.fn(() => Promise.resolve(undefined));
    const loadB = vi.fn(() => Promise.resolve(undefined));
    await renderSplitShortPages(loadA, loadB);

    // No control is focused in jsdom, so the key target is document.body; the body fallback must pick the focused
    // pane (pane A, data-focused="true") and leave the inactive pane untouched.
    expect(document.activeElement === document.body || document.activeElement === null).toBe(true);
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "PageUp", bubbles: true, cancelable: true }));
    });
    await flush(2);
    expect(loadA).toHaveBeenCalledTimes(1);
    expect(loadB).not.toHaveBeenCalled();
  });
});

describe("ChatView when main_background_to_notifications detaches the whole page (#24004)", () => {
  const detachedPatrolItems: Item[] = [
    {
      id: "det-u#0",
      seq: 110,
      ts: "2026-12-07T08:05:00Z",
      role: "user",
      kind: "text",
      text: "Check cluster health",
      source: { kind: "patrol", title: "Health patrol", push: "asked" },
    },
    {
      id: "det-a#0",
      seq: 111,
      ts: "2026-12-07T08:05:10Z",
      role: "assistant",
      kind: "text",
      text: "All nodes are healthy.",
    },
  ];

  it("auto-pages earlier when every loaded round is detached and older history exists", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    getState().assistant = {
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
    };
    Object.assign(transcript, {
      items: [],
      loading: true,
      firstRead: false,
      hasMore: true,
      loadEarlier,
    });
    renderChat();
    await flush();

    // First transcript page arrives containing only detached routine patrols while older history remains.
    size = { scrollHeight: 300, clientHeight: 800 };
    top = 0;
    Object.assign(transcript, {
      items: detachedPatrolItems,
      loading: false,
      firstRead: true,
      hasMore: true,
    });
    renderChat();
    await flush();
    expect(loadEarlier).toHaveBeenCalledTimes(1);
    expect(scroller().textContent).not.toContain("All nodes are healthy.");
  });

  it("shows the quiet-background note instead of a blank screen when history is exhausted", async () => {
    getState().assistant = {
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
    };
    size = { scrollHeight: 300, clientHeight: 800 };
    Object.assign(transcript, {
      items: detachedPatrolItems,
      hasMore: false,
    });
    renderChat();
    await flush();
    const hint = host.querySelector<HTMLElement>("[data-testid='quiet-background-hint']");
    expect(hint).not.toBeNull();
    expect(hint?.textContent).toContain(t("chat-chatview.quiet_background_only_hint"));
  });

  it("auto-pages earlier when main_background_to_notifications toggles on for an already-open all-patrol page", async () => {
    const loadEarlier = vi.fn(() => Promise.resolve(undefined));
    getState().assistant = {
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: false,
    };
    size = { scrollHeight: 2000, clientHeight: 800 };
    top = 1200;
    Object.assign(transcript, {
      items: detachedPatrolItems,
      hasMore: true,
      loadEarlier,
    });
    renderChat();
    await flush();
    expect(scroller().textContent).toContain("All nodes are healthy.");
    expect(loadEarlier).not.toHaveBeenCalled();

    // Toggling the setting on without replacing transcript.items collapses the timeline; ChatView must page earlier.
    size = { scrollHeight: 300, clientHeight: 800 };
    top = 0;
    getState().assistant = {
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
    };
    renderChat();
    await flush();
    expect(scroller().textContent).not.toContain("All nodes are healthy.");
    expect(loadEarlier).toHaveBeenCalledTimes(1);
  });
});
