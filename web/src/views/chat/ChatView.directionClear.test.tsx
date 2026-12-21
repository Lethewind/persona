// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { forgetSharedConversationStates } from "../../lib/conversation-switch";
import type { Session } from "../../lib/types";
import type { Outgoing } from "../shell/chat/Composer";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  modern: false,
  items: undefined as { id: string; seq: number; role: "user" | "assistant"; kind: "text"; text: string }[] | undefined,
  onSend: undefined as ((out: Outgoing) => Promise<boolean>) | undefined,
  session: {
    machine_id: "hub",
    session_id: "dir-1",
    title: "Direction chat",
    cwd: "/example/assistant",
    status: "idle",
    assistant: true,
  } as Session,
}));

vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: ({ onSend }: { onSend: (out: Outgoing) => Promise<boolean> }) => {
    captured.onSend = onSend;
    return <textarea aria-label="composer" data-composer-input />;
  },
}));
vi.mock("./useTranscript", () => ({
  useTranscript: () => ({
    items: captured.items ?? (captured.modern ? [
      { id: "earlier", seq: 1, role: "user", kind: "text", text: "Plan a visit." },
      { id: "answer", seq: 2, role: "assistant", kind: "text", text: "I found two places." },
    ] : []),
    loading: false,
    firstRead: true,
    error: "",
    hasMore: false,
    streaming: "",
    history: "before",
    reload: vi.fn(),
  }),
}));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    refreshAssistant: vi.fn(async () => true),
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) =>
      select({
        ...store.getState(),
        sessions: { hub: [captured.session] },
        features: captured.modern ? ["assistant_direction_clear", "assistant_new_segment", "assistant_compact"] : ["assistant_direction_clear"],
        assistant: {
          machine_id: "hub",
          main: "main-chat",
          leaders: ["dir-1"],
          conversations: [captured.session],
        } as unknown as ReturnType<typeof store.getState>["assistant"],
      }),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/panel")>(),
  usePanel: () => null,
}));
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  useRoute: () => ({ name: "persona", sid: "dir-1" }),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../assistant/AssistantChat", async (original) => ({
  ...await original<typeof import("../assistant/AssistantChat")>(),
  AssistantFace: () => null,
  AssistantLauncherChip: () => null,
  CompactionStrip: () => null,
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));

const { ChatView } = await import("../shell/chat/ChatView");
const { keepFailed, outboxKey } = await import("../../lib/outbox");
const { getState, setOutbox } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("ChatView direction clear error banner", () => {
  let host: HTMLDivElement;
  let root: Root;
  let clearReplies: { status: number; body: Record<string, unknown> }[];

  beforeEach(() => {
    forgetSharedConversationStates(); // each test answers /segments its own way; a read shared from the last one would answer instead
    captured.modern = false;
    captured.items = undefined;
    captured.session.session_id = "dir-1";
    captured.onSend = undefined;
    clearReplies = [];
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/segments?machine_id=hub")) {
        return Response.json({ enabled: true, direction_clear: true, epoch: 2 });
      }
      if (url.endsWith("/assistant/conversations/dir-1/clear") && init?.method === "POST") {
        const body = JSON.parse(String(init.body));
        const reply = clearReplies.shift()!;
        return Response.json({ operation_id: body.operation_id, ...reply.body }, { status: reply.status });
      }
      return Response.json({});
    }));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  });

  const flush = async () => {
    await act(async () => { await vi.dynamicImportSettled(); });
    for (let i = 0; i < 6; i++) {
      await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    }
  };

  it.each(["dir-1", "side"])("opens the same dialog from /clear and folds the old messages immediately in %s", async (sid) => {
    captured.modern = true;
    captured.session.session_id = sid;
    let activate!: () => void;
    let active = false;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/segments?")) return Response.json({
        enabled: true, reference_carry: true, direction_clear: true, epoch: active ? 3 : 2,
        fresh_sessions: active ? [{ ordinal: 3, after_seq: 2, kind: "reference" }] : [],
      });
      if (url.endsWith("/new-segment")) {
        expect(JSON.parse(String(init?.body)).carry).toBe("reference");
        await new Promise<void>((resolve) => { activate = resolve; });
        active = true;
      }
      return Response.json({ phase: "active" });
    }));
    await act(async () => { root.render(<ChatView mid="hub" sid={sid} assistant />); });
    await flush();
    const scroll = host.querySelector("[data-chat-scroll]")!;
    expect(scroll.textContent).toContain("I found two places.");
    await act(async () => { expect(await captured.onSend!({ text: "/clear", images: [] })).toBe(true); });
    await flush();
    const choice = Array.from(document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button'))
      .find((b) => b.textContent === t("assistant-assistantchat.segment_summary"));
    expect(choice).toBeDefined();
    await act(async () => choice!.click());
    expect(scroll.textContent).not.toContain("I found two places.");
    expect(scroll.textContent).toContain(t("assistant-assistantchat.segment_starting"));
    await act(async () => activate());
    await flush();
    expect(scroll.textContent).toContain(t("assistant-assistantchat.segment_continued"));
    const fold = scroll.querySelector<HTMLButtonElement>("button[aria-expanded=false]")!;
    expect(fold.textContent).toContain(t("assistant-assistantchat.segment_earlier"));
    await act(async () => fold.click());
    expect(scroll.textContent).toContain("I found two places.");
    expect(scroll.querySelector('[role="separator"]')?.textContent).toBe(t("assistant-assistantchat.segment_continued"));
    await act(async () => fold.click());
    expect(scroll.textContent).not.toContain("Plan a visit.");
  });

  it("renders a visible dismissible error alert with the server Chinese message on 409 and non-409 failures", async () => {
    const refusal409 = "这台电脑无法安全地只中断这一轮。请等对话结束。";
    const refusal500 = "暂时无法清理对话，请重试。";
    clearReplies = [
      {
        status: 409,
        body: {
          epoch: 2,
          code: "segment_turn_unverified",
          message: refusal409,
          state: { status: "unknown", reason: "segment_turn_unverified" },
        },
      },
      {
        status: 500,
        body: {
          code: "segment_clear_unavailable",
          message: refusal500,
        },
      },
    ];

    await act(async () => { root.render(<ChatView mid="hub" sid="dir-1" assistant />); });
    await flush();
    expect(captured.onSend).toBeTypeOf("function");

    await act(async () => { expect(await captured.onSend!({ text: "/clear", images: [] })).toBe(false); });
    await flush();

    const alert = host.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert?.textContent).toContain(refusal409);

    const closeBtn = alert?.querySelector("button");
    expect(closeBtn).not.toBeNull();
    await act(async () => { closeBtn!.click(); });
    expect(host.querySelector('[role="alert"]')).toBeNull();

    await act(async () => { expect(await captured.onSend!({ text: "/clear", images: [] })).toBe(false); });
    await flush();

    const alert500 = host.querySelector('[role="alert"]');
    expect(alert500).not.toBeNull();
    expect(alert500?.textContent).toContain(refusal500);
  });

  it("shows the server message when triggered from the More actions menu and receiving 409", async () => {
    const refusal409 = "这台电脑无法安全地只中断这一轮。请等对话结束。";
    clearReplies = [
      {
        status: 409,
        body: {
          epoch: 2,
          code: "segment_turn_unverified",
          message: refusal409,
          state: { status: "unknown", reason: "segment_turn_unverified" },
        },
      },
    ];

    await act(async () => { root.render(<ChatView mid="hub" sid="dir-1" assistant />); });
    await flush();

    const moreButton = host.querySelector<HTMLButtonElement>('button[aria-label="更多操作"], button[aria-label="More actions"]');
    expect(moreButton).not.toBeNull();
    await act(async () => { moreButton!.click(); });
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    const menuItem = (label: string) => [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')]
      .find((item) => item.textContent === label);
    expect(menuItem(t("assistant-assistantchat.clear"))).toBeUndefined();
    await act(async () => menuItem(t("assistant-assistantchat.context_menu"))!.click());
    const clearItem = menuItem(t("assistant-assistantchat.clear"));
    expect(clearItem).toBeDefined();
    await act(async () => { clearItem!.click(); });
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    const alert = host.querySelector('[role="alert"]');
    expect(alert).not.toBeNull();
    expect(alert?.textContent).toContain(refusal409);
  });

  it("prunes failed outbox entries older than a completed direction clear floor", async () => {
    const floor = Date.now() - 60_000;
    const clearFloorAt = new Date(floor).toISOString();
    const key = outboxKey("hub", "dir-1");
    for (const chat of Object.keys(getState().outbox)) setOutbox(chat, []);
    const refusal = () => new ApiError(409, "refused", { error: "refused", delivered: "none" });
    keepFailed("hub", "dir-1", { id: "before-clear", text: "Before clear", images: [], at: floor - 60_000 }, refusal());
    keepFailed("hub", "dir-1", { id: "after-clear", text: "After clear", images: [], at: floor + 60_000 }, refusal());
    clearReplies = [{ status: 200, body: { phase: "accepted", epoch: 3, history: "after", clear_floor_seq: 9, clear_floor_at: clearFloorAt } }];
    try {
      await act(async () => { root.render(<ChatView mid="hub" sid="dir-1" assistant />); });
      await flush();
      await act(async () => { expect(await captured.onSend!({ text: "/clear", images: [] })).toBe(true); });
      await flush();
      expect(getState().outbox[key]?.map((e) => e.id)).toEqual(["after-clear"]);
      expect(localStorage.getItem(`outbox-msg:${key}/before-clear`)).toBeNull();
      expect(localStorage.getItem(`outbox-msg:${key}/after-clear`)).not.toBeNull();
    } finally {
      setOutbox(key, []);
      localStorage.removeItem(`outbox-msg:${key}/before-clear`);
      localStorage.removeItem(`outbox-msg:${key}/after-clear`);
    }
  });

  it("shows an inline collapse button beside the active manual divider and lands at scrollTop 0 when collapsed", async () => {
    captured.modern = true;
    captured.items = [
      { id: "old-u1", seq: 1, role: "user", kind: "text", text: "Earlier question one." },
      { id: "old-a1", seq: 2, role: "assistant", kind: "text", text: "Earlier reply one." },
      { id: "new-u1", seq: 3, role: "user", kind: "text", text: "Fresh session question." },
      { id: "new-a1", seq: 4, role: "assistant", kind: "text", text: "Fresh session reply." },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes("/segments?")) {
        return Response.json({
          enabled: true,
          reference_carry: true,
          direction_clear: true,
          epoch: 3,
          fresh_sessions: [{ ordinal: 3, after_seq: 2, kind: "none" }],
        });
      }
      return Response.json({});
    }));

    await act(async () => { root.render(<ChatView mid="hub" sid="dir-1" assistant />); });
    await flush();

    const scroller = host.querySelector<HTMLDivElement>("[data-chat-scroll]")!;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 400 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 1200 });

    // Collapsed by default: no inline divider collapse button, top button shows no trailing hide hint.
    expect(scroller.querySelector("[data-collapse-earlier-divider]")).toBeNull();
    const topToggle = scroller.querySelector<HTMLButtonElement>("[data-earlier-sessions-toggle]")!;
    expect(topToggle.getAttribute("aria-expanded")).toBe("false");
    expect(topToggle.textContent).not.toContain(t("assistant-assistantchat.segment_collapse"));

    // Expand earlier sessions.
    await act(async () => { topToggle.click(); });
    await flush();

    expect(topToggle.getAttribute("aria-expanded")).toBe("true");
    expect(topToggle.textContent).toContain(t("assistant-assistantchat.segment_collapse"));
    expect(scroller.querySelector('[role="separator"]')?.textContent).toBe(t("assistant-assistantchat.segment_fresh"));

    const dividerCollapse = scroller.querySelector<HTMLButtonElement>("[data-collapse-earlier-divider]")!;
    expect(dividerCollapse).not.toBeNull();
    expect(dividerCollapse.closest('[role="separator"]')).toBeNull();

    // Simulate the reader being scrolled down near the divider when collapsing.
    scroller.scrollTop = 640;
    await act(async () => { dividerCollapse.click(); });
    await flush();

    expect(scroller.scrollTop).toBe(0);
    expect(scroller.textContent).not.toContain("Earlier reply one.");
    expect(scroller.querySelector("[data-collapse-earlier-divider]")).toBeNull();
    expect(scroller.querySelector<HTMLButtonElement>("[data-earlier-sessions-toggle]")?.getAttribute("aria-expanded")).toBe("false");
  });

  it("shows the floating collapse pill only while scrolled inside earlier history and collapses back to top", async () => {
    const rect = (top: number, height: number): DOMRect => ({
      top, bottom: top + height, left: 0, right: 400, width: 400, height, x: 0, y: top, toJSON: () => ({}),
    });
    captured.modern = true;
    captured.items = [
      { id: "old-u1", seq: 1, role: "user", kind: "text", text: "Earlier history alpha." },
      { id: "old-a1", seq: 2, role: "assistant", kind: "text", text: "Earlier history beta." },
      { id: "new-u1", seq: 3, role: "user", kind: "text", text: "Current session start." },
      { id: "new-a1", seq: 4, role: "assistant", kind: "text", text: "Current session reply." },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes("/segments?")) {
        return Response.json({
          enabled: true,
          reference_carry: true,
          direction_clear: true,
          epoch: 3,
          fresh_sessions: [{ ordinal: 3, after_seq: 2, kind: "reference" }],
        });
      }
      return Response.json({});
    }));

    await act(async () => { root.render(<ChatView mid="hub" sid="dir-1" assistant />); });
    await flush();

    const scroller = host.querySelector<HTMLDivElement>("[data-chat-scroll]")!;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 600 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 2400 });
    scroller.getBoundingClientRect = () => rect(0, 600);

    const topToggle = scroller.querySelector<HTMLButtonElement>("[data-earlier-sessions-toggle]")!;
    await act(async () => { topToggle.click(); });
    await flush();

    const divider = scroller.querySelector<HTMLElement>('[data-manual-boundary="true"]')!;
    let topToggleY = 16;
    let dividerY = 1200;
    topToggle.getBoundingClientRect = () => rect(topToggleY, 44);
    divider.getBoundingClientRect = () => rect(dividerY, 28);

    // At the top: top toggle is visible -> floating pill stays hidden.
    await act(async () => { scroller.dispatchEvent(new Event("scroll")); });
    expect(host.querySelector("[data-collapse-earlier-pill]")).toBeNull();

    // Scrolled into earlier history: top toggle above viewport, divider below viewport -> floating pill appears.
    scroller.scrollTop = 420;
    topToggleY = -404;
    dividerY = 780;
    await act(async () => { scroller.dispatchEvent(new Event("scroll")); });
    const pill = host.querySelector<HTMLButtonElement>("[data-collapse-earlier-pill]");
    expect(pill).not.toBeNull();
    expect(pill!.closest("[data-chat-scroll]")).toBeNull();
    expect(pill!.textContent).toContain(t("assistant-assistantchat.segment_collapse_earlier"));

    // Scrolled until the boundary divider enters the viewport -> floating pill hides.
    scroller.scrollTop = 760;
    topToggleY = -744;
    dividerY = 440;
    await act(async () => { scroller.dispatchEvent(new Event("scroll")); });
    expect(host.querySelector("[data-collapse-earlier-pill]")).toBeNull();

    // Scrolled past the divider into the new session -> floating pill remains hidden.
    scroller.scrollTop = 1400;
    topToggleY = -1384;
    dividerY = -200;
    await act(async () => { scroller.dispatchEvent(new Event("scroll")); });
    expect(host.querySelector("[data-collapse-earlier-pill]")).toBeNull();

    // Scroll back up into earlier history and click the floating pill -> collapses and lands at scrollTop 0.
    scroller.scrollTop = 500;
    topToggleY = -484;
    dividerY = 700;
    await act(async () => { scroller.dispatchEvent(new Event("scroll")); });
    const activePill = host.querySelector<HTMLButtonElement>("[data-collapse-earlier-pill]")!;
    expect(activePill).not.toBeNull();
    await act(async () => { activePill.click(); });
    await flush();

    expect(scroller.scrollTop).toBe(0);
    expect(host.querySelector("[data-collapse-earlier-pill]")).toBeNull();
    expect(scroller.textContent).not.toContain("Earlier history alpha.");
  });

  it("tracks the floating collapse pill across virtualized long histories and resets scrollTop on collapse", async () => {
    const rect = (top: number, height: number): DOMRect => ({
      top, bottom: top + height, left: 0, right: 400, width: 400, height, x: 0, y: top, toJSON: () => ({}),
    });
    const longItems: { id: string; seq: number; role: "user" | "assistant"; kind: "text"; text: string }[] = [];
    for (let turn = 1; turn <= 34; turn++) {
      const base = (turn - 1) * 2;
      longItems.push(
        { id: `u-${turn}`, seq: base + 1, role: "user", kind: "text", text: `Earlier prompt #${turn}` },
        { id: `a-${turn}`, seq: base + 2, role: "assistant", kind: "text", text: `Earlier response #${turn}` },
      );
    }
    const boundaryAfterSeq = longItems.at(-1)!.seq;
    for (let turn = 1; turn <= 6; turn++) {
      const base = boundaryAfterSeq + (turn - 1) * 2;
      longItems.push(
        { id: `nu-${turn}`, seq: base + 1, role: "user", kind: "text", text: `Fresh prompt #${turn}` },
        { id: `na-${turn}`, seq: base + 2, role: "assistant", kind: "text", text: `Fresh response #${turn}` },
      );
    }
    captured.modern = true;
    captured.items = longItems;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes("/segments?")) {
        return Response.json({
          enabled: true,
          reference_carry: true,
          direction_clear: true,
          epoch: 3,
          fresh_sessions: [{ ordinal: 3, after_seq: boundaryAfterSeq, kind: "none" }],
        });
      }
      return Response.json({});
    }));

    await act(async () => { root.render(<ChatView mid="hub" sid="dir-1" assistant />); });
    await flush();

    const scroller = host.querySelector<HTMLDivElement>("[data-chat-scroll]")!;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 600 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 6000 });
    scroller.getBoundingClientRect = () => rect(0, 600);

    const topToggle = scroller.querySelector<HTMLButtonElement>("[data-earlier-sessions-toggle]")!;
    await act(async () => { topToggle.click(); });
    await flush();

    // Virtualizer mounts a bounded window (not all 41 rows).
    expect(scroller.querySelector("[data-virtual-transcript]")).not.toBeNull();
    topToggle.getBoundingClientRect = () => rect(-360, 44);

    // Near the upper earlier history: manual boundary is unmounted and strictly below the viewport -> pill shows.
    scroller.scrollTop = 420;
    await act(async () => { scroller.dispatchEvent(new Event("scroll")); });
    await flush();
    expect(scroller.querySelector('[data-manual-boundary="true"]')).toBeNull();
    const pill = host.querySelector<HTMLButtonElement>("[data-collapse-earlier-pill]");
    expect(pill).not.toBeNull();

    // Click pill -> collapses back to the new session at scrollTop 0.
    await act(async () => { pill!.click(); });
    await flush();
    expect(scroller.scrollTop).toBe(0);
    expect(host.querySelector("[data-collapse-earlier-pill]")).toBeNull();
    expect(scroller.querySelector<HTMLButtonElement>("[data-earlier-sessions-toggle]")?.getAttribute("aria-expanded")).toBe("false");
  });
});
