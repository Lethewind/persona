// @vitest-environment jsdom
// The model error a chat stopped on is cindy's banner over the composer, with Retry and ✕, and is not drawn in the chat
// at the same time (#5313). Dismissed (remembered in this browser), followed by anything, or while the Agent works, it
// is the record in the chat, without Retry. Retry puts the banner away at once; the same error again is a new banner.
import { act, useEffect, useReducer } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { LEGACY_SCHEME } from "../../lib/compatibility";
import type { Item, Session } from "../../lib/types";

// a mouse (fine pointer) or a touch screen alone, per test
const media = vi.hoisted(() => ({ fine: false }));
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  // read on each look: the app keeps one list per query
  g.matchMedia = (q: string) => ({ get matches() { return q === "(any-pointer: fine)" && media.fine; }, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const IDLE: Session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle" };
const captured = vi.hoisted(() => ({
  session: undefined as Session | undefined,
  features: [] as string[],
  assistantMain: undefined as string | undefined,
  ownerOffline: undefined as string | undefined,
}));

vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: () => <textarea aria-label="composer" data-composer-input />,
}));
// one transcript for every render; a test swaps its items and draws again
const transcript = vi.hoisted(() => ({ items: [] as unknown[], loading: false, firstRead: true, error: "", hasMore: false, streaming: "" }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) => {
      const [, changed] = useReducer((n: number) => n + 1, 0);
      useEffect(() => store.subscribe(changed), []);
      const base = store.getState();
      return select({
        ...base,
        features: captured.features,
        assistant: captured.assistantMain ? { ...(base.assistant ?? { machine_id: "hub", conversations: [] }), main: captured.assistantMain } : base.assistant,
        sessions: { hub: captured.session ? [captured.session] : [] },
      });
    },
  };
});
const openPanelSpy = vi.hoisted(() => vi.fn());
vi.mock("../../lib/panel", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/panel")>(),
  usePanel: () => null,
  openPanel: openPanelSpy,
}));
vi.mock("../manager-hooks", async (importOriginal) => ({
  ...await importOriginal<typeof import("../manager-hooks")>(),
  useManagerOffline: () => captured.ownerOffline,
}));
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  useRoute: () => ({ name: "session", mid: "hub", id: "c1" }),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));

// a refused send's toast: no toast stack is drawn here
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../ui/atoms")>(),
  toast: vi.fn(),
}));

const { ChatView } = await import("../shell/chat/ChatView");
const { turnErrorHelp } = await import("../after-paint");
// what a page asks for right after its first render
beforeAll(async () => { await turnErrorHelp.load(); });
const { toast } = await import("../../ui/atoms");
const { onModelPicker } = await import("../../lib/model-switch");
const { onPermissionPicker } = await import("../../lib/permissions-command");
const { getState, setOutbox, upsertSession } = await import("../../lib/store");
const { resetOutboxClaimsForTests, resetRestoredForTests } = await import("../../lib/outbox");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const OVERLOADED = "API Error: 529 overloaded";
const msg = (id: string, seq: number, role: "user" | "assistant", text: string, extra: Partial<Item> = {}) =>
  ({ id, seq, role, kind: "text", text, ts: "2026-11-12T08:00:00Z", ...extra }) as Item;
const failedTurn = [msg("u1", 1, "user", "接着把命名改完"), msg("e1", 2, "assistant", OVERLOADED)];

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
let bodies: { client_msg_id: string; text: string; images?: { mime: string; data: string }[] }[];
let compactCalls: string[];
let clearCalls: string[];
let switchCalls: { url: string; body: Record<string, unknown> }[];
let reply: () => Response;
let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const draw = async (assistant = false) => {
  act(() => root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />));
  await flush();
};
const waitFor = async (check: () => void) => {
  const deadline = Date.now() + 5_000;
  while (Date.now() < deadline) {
    try { check(); return; } catch { /* the lazy chat is still loading */ }
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 10)); });
  }
  check();
};
const banner = () => host.querySelector<HTMLElement>("[data-chat-dock] [data-error-banner]");
const inChat = () => host.querySelector<HTMLElement>("[data-chat-content] [data-error-notice]");
const button = (scope: Element | null, label: string) => [...(scope?.querySelectorAll("button") ?? [])].find((b) => b.textContent === label);

beforeEach(() => {
  localStorage.clear();
  resetRestoredForTests();
  resetOutboxClaimsForTests();
  captured.features = [];
  captured.assistantMain = undefined;
  captured.ownerOffline = undefined;
  openPanelSpy.mockClear();
  for (const key of Object.keys(getState().outbox)) setOutbox(key, []);
  captured.session = IDLE;
  media.fine = false;
  reply = () => json({});
  vi.mocked(toast).mockClear();
  transcript.items = failedTurn;
  bodies = [];
  compactCalls = [];
  clearCalls = [];
  switchCalls = [];
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url.endsWith("/compact") && init?.method === "POST") {
      compactCalls.push(url);
      return Promise.resolve(json({ ok: true }));
    }
    if (url.endsWith("/assistant/main/clear") && init?.method === "POST") {
      clearCalls.push(url);
      return Promise.resolve(json({ ok: true }));
    }
    if (url.includes("/assistant/conversations/c1/segments")) {
      return Promise.resolve(json({ enabled: true, epoch: 1 }));
    }
    if (url.endsWith("/assistant/conversations/c1/switch") && init?.method === "POST") {
      const body = init.body ? JSON.parse(String(init.body)) : {};
      switchCalls.push({ url, body });
      return Promise.resolve(json({ operation_id: body.operation_id, phase: "preparing", epoch: 1 }));
    }
    if (url.includes("/assistant/conversations/c1/switch/")) {
      return Promise.resolve(json({ operation_id: "op", phase: "active", expected_epoch: 1 }));
    }
    if (!url.endsWith("/messages") || !init?.body) return Promise.resolve(json({}));
    bodies.push(JSON.parse(String(init.body)));
    return Promise.resolve(reply());
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the error an Agent's chat stopped on", () => {
  it("is the banner over the composer, with Retry and ✕, and not in the chat", async () => {
    await draw();
    expect(banner()).not.toBeNull();
    expect(banner()!.textContent).toContain("重试");
    expect(banner()!.querySelector('[aria-label="关闭错误提示"]')).not.toBeNull();
    expect(inChat()).toBeNull();
    // the question that failed stays in the chat
    expect(host.querySelector("[data-chat-content]")!.textContent).toContain("接着把命名改完");
  });

  it("✕ puts it back in the chat without Retry, and the chat remembers it on this device", async () => {
    await draw();
    act(() => banner()!.querySelector<HTMLButtonElement>('[aria-label="关闭错误提示"]')!.click());
    await flush();
    expect(banner()).toBeNull();
    expect(inChat()).not.toBeNull();
    expect(button(inChat(), "重试")).toBeUndefined();
    act(() => root.unmount());
    root = createRoot(host);
    await draw();
    expect(banner()).toBeNull();
    expect(inChat()).not.toBeNull();
  });

  it("is a record in the chat once anything comes after it", async () => {
    transcript.items = [...failedTurn, msg("u2", 3, "user", "换个思路试试"), msg("a2", 4, "assistant", "好的，换成按模块改名。")];
    await draw();
    expect(banner()).toBeNull();
    expect(inChat()).not.toBeNull();
    expect(button(inChat(), "重试")).toBeUndefined();
  });

  it("hides only the current failure while this session reports a live retry", async () => {
    const { receiveLive, resetLive } = await import("../../lib/live");
    const retry = { retry_error: "stream reading error: unexpected EOF", retry_attempt: 2 };
    const push = (session_id: string, live: typeof retry | null) =>
      act(() => receiveLive({ machine_id: "hub", session_id, live }));
    const failure = msg("e1", 2, "assistant", `API Error: ${retry.retry_error}`);
    transcript.items = [failedTurn[0], failure];
    captured.session = { ...IDLE, state: "working", status: "working" };
    try {
      await draw();
      await waitFor(() => expect(inChat()).not.toBeNull());
      push("other", retry);
      expect(inChat()).not.toBeNull();
      push("c1", { ...retry, retry_attempt: 0 });
      expect(inChat()).not.toBeNull();
      push("c1", retry);
      expect(banner()).toBeNull();
      expect(inChat()).toBeNull();
      push("c1", null);
      expect(inChat()).not.toBeNull();
      push("c1", retry);
      transcript.items = [...transcript.items, msg("u2", 3, "user", "Another question")];
      await draw();
      expect(inChat()).not.toBeNull();
      transcript.items = [failedTurn[0], msg("auth", 4, "assistant", "API Error: 401 authentication_error")];
      await draw();
      expect(inChat()).not.toBeNull();
      transcript.items = [failedTurn[0], failure];
      captured.session = IDLE;
      await draw();
      expect(banner()).not.toBeNull();
    } finally {
      act(() => resetLive());
    }
  });

  it("is not a banner while the Agent works", async () => {
    captured.session = { ...IDLE, status: "working" };
    await draw();
    expect(banner()).toBeNull();
    expect(inChat()).not.toBeNull();
    expect(button(inChat(), "重试")).toBeUndefined();
  });

  it("Retry sends 继续 and puts the banner away at once; the same error after it is a new banner", async () => {
    await draw();
    await act(async () => button(banner(), "重试")!.click());
    await flush();
    expect(bodies.map((b) => b.text)).toEqual(["继续"]);
    expect(banner()).toBeNull();
    // the echo and the same error again: the line folds with a higher count, a failure to say again
    transcript.items = [...failedTurn, msg("u2", 3, "user", "继续", { client_msg_id: bodies[0].client_msg_id }), msg("e2", 4, "assistant", OVERLOADED)];
    await draw();
    expect(banner()).not.toBeNull();
    expect(inChat()).toBeNull();
  });

  it("comes back when Retry did not go, so the chat can still be retried", async () => {
    await draw();
    // the node refused the launcher switch the message was to carry out: nothing went, no bubble is left (#5035)
    reply = () => json({ error: "切换没成功", code: "switch_failed", delivered: "none" }, 409);
    await act(async () => button(banner(), "重试")!.click());
    await flush();
    expect(bodies.map((b) => b.text)).toEqual(["继续"]);
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("切换没成功"), "error");
    expect(host.querySelector("[data-user-bubble][data-send-state]")).toBeNull();
    expect(banner()).not.toBeNull();
    expect(button(banner(), "重试")).toBeDefined();
    expect(inChat()).toBeNull();
  });

  it("leaves the host's failure note to say why the turn stopped: one card over the composer", async () => {
    captured.session = { ...IDLE, failure_reason: "⚠️ API Error: 529 overloaded" };
    await draw();
    await act(async () => { await import("./BotmuxMessages"); });
    expect(host.querySelector('[data-chat-dock] [data-testid="chat-failure"]')).not.toBeNull();
    expect(banner()).toBeNull();
    expect(inChat()).not.toBeNull();
  });

  it("stays away after the failure note's Retry: the note goes, 继续 is sent, and no banner takes its place", async () => {
    captured.session = { ...IDLE, failure_reason: "⚠️ API Error: 529 overloaded" };
    await draw();
    await act(async () => { await import("./BotmuxMessages"); });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="chat-failure-retry"]')!.click());
    await flush();
    expect(bodies.map((b) => b.text)).toEqual(["继续"]);
    expect(host.querySelector('[data-testid="chat-failure"]')).toBeNull();
    expect(banner()).toBeNull();
  });

  it("is a status of its own, and its buttons hand the keyboard back to the composer with a mouse only", async () => {
    await draw();
    expect(banner()!.getAttribute("role")).toBe("status");
    // a touch screen alone: no keyboard raised
    act(() => banner()!.querySelector<HTMLButtonElement>('[aria-label="关闭错误提示"]')!.click());
    await flush();
    expect(document.activeElement).not.toBe(host.querySelector("textarea"));
    localStorage.clear();
    act(() => root.unmount());
    root = createRoot(host);
    media.fine = true;
    await draw();
    const close = banner()!.querySelector<HTMLButtonElement>('[aria-label="关闭错误提示"]')!;
    close.focus();
    act(() => close.click());
    await flush();
    expect(document.activeElement).toBe(host.querySelector("textarea"));
  });
});

describe("the error the Persona conversation stopped on", () => {
  it("reads the same in the chat after ✕: the hub's Fix it stays, without Retry", async () => {
    captured.session = { ...IDLE, turn_error_code: "auth_failed" };
    transcript.items = [msg("u1", 1, "user", "帮我看看今天的会"), msg("e1", 2, "assistant", "API Error: 401 authentication_error")];
    await draw(true);
    expect(banner()!.textContent).toContain("模型未连接：Key 无效");
    expect(banner()!.textContent).toContain("修复");
    act(() => banner()!.querySelector<HTMLButtonElement>('[aria-label="关闭错误提示"]')!.click());
    await flush();
    expect(inChat()!.textContent).toContain("模型未连接：Key 无效");
    expect(inChat()!.textContent).toContain("修复");
    expect(button(inChat(), "重试")).toBeUndefined();
  });

  it("is the banner over the composer too, and not in the chat", async () => {
    await draw(true);
    expect(banner()).not.toBeNull();
    expect(banner()!.textContent).toContain("重试");
    expect(inChat()).toBeNull();
    act(() => banner()!.querySelector<HTMLButtonElement>('[aria-label="关闭错误提示"]')!.click());
    await flush();
    expect(banner()).toBeNull();
    expect(inChat()).not.toBeNull();
    expect(button(inChat(), "重试")).toBeUndefined();
  });
});

describe("image-limit Compact and send again (#13045)", () => {
  const TOO_LARGE = "Request too large (max 32MB). Accumulated images and attachments in the conversation pushed the request over the limit.";

  const clickCompactAndResend = async (control = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]')!) => {
    act(() => control.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();
  };

  it("runs assistant_compact and resends the failed message once compaction succeeds", async () => {
    captured.features = ["assistant_compact"];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "帮我对比这几张截图"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(true);
    expect(banner()!.textContent).toContain("该对话中的图片数量过多或体积过大，超出了模型限制。");
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("压缩并重发");
    expect(button(banner(), "重试")).toBeUndefined();

    await clickCompactAndResend(btn!);
    expect(compactCalls).toHaveLength(1);
    expect(compactCalls[0]).toContain("/assistant/conversations/c1/compact");
    expect(bodies).toEqual([]);

    // Compaction runs and finishes -> resend fires automatically.
    captured.session = { ...captured.session, compaction: { state: "running", started_at: "2026-11-22T12:00:00Z" } };
    act(() => upsertSession(captured.session!));
    await flush();
    expect(bodies).toEqual([]);

    captured.session = { ...captured.session, compaction: { state: "done", started_at: "2026-11-22T12:00:00Z", finished_at: "2026-11-22T12:00:05Z" } };
    act(() => upsertSession(captured.session!));
    await flush();
    expect(bodies.map((b) => b.text)).toEqual(["帮我对比这几张截图"]);
  });

  it("does not resend when assistant compaction fails", async () => {
    captured.features = ["assistant_compact"];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "帮我对比这几张截图"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(true);
    await clickCompactAndResend();
    captured.session = { ...captured.session, compaction: { state: "failed", started_at: "2026-11-22T12:00:00Z", finished_at: "2026-11-22T12:00:03Z", error: "too short" } };
    act(() => upsertSession(captured.session!));
    await flush();
    expect(bodies).toEqual([]);
  });

  it("sends /compact and resends after boundary + idle on terminal Claude Code", async () => {
    captured.session = { ...IDLE, agent: "claude", turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "看看这些界面差异"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(false);
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("压缩并重发");
    expect(button(banner(), "重试")).toBeUndefined();

    await clickCompactAndResend(btn!);
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

    // Terminal works, writes compact_boundary, then returns idle -> resends original message.
    captured.session = { ...captured.session, status: "working", state: "working" };
    act(() => upsertSession(captured.session!));
    await draw(false);
    transcript.items = [
      ...transcript.items,
      { id: "c1", seq: 3, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-11-22T12:00:05Z" } as Item,
    ];
    captured.session = { ...captured.session, status: "idle", state: "idle", turn_error_code: undefined };
    act(() => upsertSession(captured.session!));
    await draw(false);
    expect(bodies.map((b) => b.text)).toEqual(["/compact", "看看这些界面差异"]);
  });

  it("hides Compact and send again when compaction is not supported", async () => {
    // Assistant without assistant_compact hub feature.
    captured.features = [];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "看看图"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(true);
    expect(banner()!.textContent).toContain("该对话中的图片数量过多或体积过大，超出了模型限制。");
    expect(banner()!.querySelector('[data-testid="compact-and-resend"]')).toBeNull();

    // Non-Claude agent session (Codex).
    captured.session = { ...IDLE, agent: "codex", turn_error_code: "images_too_large" };
    await draw(false);
    expect(banner()!.textContent).toContain("该对话中的图片数量过多或体积过大，超出了模型限制。");
    expect(banner()!.querySelector('[data-testid="compact-and-resend"]')).toBeNull();
    expect(button(banner(), "重试")).toBeUndefined();
  });

  it("preserves inline images and rich context/file tags when compacting and resending", async () => {
    captured.features = ["assistant_compact"];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "images_too_large" };
    const richPrompt = '<persona-context kind="edit" title="Doc">line 1</persona-context>\n<persona-file kind="file" path="/tmp/a.pdf" name="a.pdf"/>\n[Image #1] 帮我看看这张图';
    transcript.items = [
      msg("u1#0", 1, "user", richPrompt),
      { id: "u1#1", seq: 1, role: "user", kind: "image", image: { mime: "image/png", data: "UE5H" }, ts: "2026-11-12T08:00:00Z" } as Item,
      msg("e1", 2, "assistant", TOO_LARGE),
    ];
    await draw(true);
    await clickCompactAndResend();
    expect(compactCalls).toHaveLength(1);

    captured.session = { ...captured.session, compaction: { state: "done", started_at: "2026-11-22T12:00:00Z", finished_at: "2026-11-22T12:00:05Z" } };
    act(() => upsertSession(captured.session!));
    await flush();
    expect(bodies).toHaveLength(1);
    const tag = `(?:persona|${LEGACY_SCHEME})`;
    expect(bodies[0].text).toMatch(new RegExp(`<${tag}-context kind="edit" title="Doc">line 1</${tag}-context>`));
    expect(bodies[0].text).toMatch(new RegExp(`<${tag}-file kind="file" path="/tmp/a\\.pdf" name="a\\.pdf"/>`));
    expect(bodies[0].text).toContain("帮我看看这张图");
    expect(bodies[0].images).toEqual([{ mime: "image/png", data: "UE5H" }]);
  });

  it("withholds automatic resend when image bytes are unrecoverable and aborts before compaction if lazy image fetch fails", async () => {
    // Statically unrecoverable image-only message (no data, no lazy): button hidden.
    captured.features = ["assistant_compact"];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "images_too_large" };
    transcript.items = [
      { id: "u1", seq: 1, role: "user", kind: "image", ts: "2026-11-12T08:00:00Z" } as Item,
      msg("e1", 2, "assistant", TOO_LARGE),
    ];
    await draw(true);
    expect(banner()!.querySelector('[data-testid="compact-and-resend"]')).toBeNull();

    // Lazy image fetch returns 404 -> aborts BEFORE calling POST .../compact and shows error toast.
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/image")) return Promise.resolve(new Response(null, { status: 404 }));
      if (url.endsWith("/compact") && init?.method === "POST") {
        compactCalls.push(url);
        return Promise.resolve(json({ ok: true }));
      }
      if (!url.endsWith("/messages") || !init?.body) return Promise.resolve(json({}));
      bodies.push(JSON.parse(String(init.body)));
      return Promise.resolve(reply());
    }));
    transcript.items = [
      msg("u2#0", 1, "user", "看看这张截图"),
      { id: "u2#1", seq: 1, role: "user", kind: "image", image: { mime: "image/png", lazy: true }, ts: "2026-11-12T08:00:00Z" } as Item,
      msg("e2", 2, "assistant", TOO_LARGE),
    ];
    await draw(true);
    await clickCompactAndResend();
    expect(compactCalls).toEqual([]);
    expect(bodies).toEqual([]);
    expect(vi.mocked(toast)).toHaveBeenCalled();
  });

  it("resends a failed slash-command user turn verbatim instead of walking to an earlier prompt", async () => {
    captured.session = { ...IDLE, agent: "claude", turn_error_code: "images_too_large" };
    transcript.items = [
      msg("u0", 1, "user", "更早的无关消息"),
      msg("a0", 2, "assistant", "好的"),
      msg("u1", 3, "user", "/clear"),
      msg("e1", 4, "assistant", TOO_LARGE),
    ];
    await draw(false);
    await clickCompactAndResend();
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

    captured.session = { ...captured.session, status: "working", state: "working" };
    act(() => upsertSession(captured.session!));
    await draw(false);
    transcript.items = [
      ...transcript.items,
      { id: "c1", seq: 5, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-11-22T12:00:05Z" } as Item,
    ];
    captured.session = { ...captured.session, status: "idle", state: "idle", turn_error_code: undefined };
    act(() => upsertSession(captured.session!));
    await draw(false);
    expect(bodies.map((b) => b.text)).toEqual(["/compact", "/clear"]);
  });

  it("does not resend on terminal Claude Code if an older boundary is paged in while idle or if /compact fails with an API error", async () => {
    captured.session = { ...IDLE, agent: "claude", turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 10, "user", "看看这些界面差异"), msg("e1", 11, "assistant", TOO_LARGE)];
    await draw(false);
    await clickCompactAndResend();
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

    // Older boundary paged in while still idle -> must NOT trigger resend.
    transcript.items = [
      { id: "c0", seq: 3, role: "assistant", kind: "notice", compact: { trigger: "auto" }, text: "上下文已压缩", ts: "2026-11-22T11:00:00Z" } as Item,
      ...transcript.items,
    ];
    await draw(false);
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

    // Terminal works, then emits both a boundary and an API error -> must fail without resending.
    captured.session = { ...captured.session, status: "working", state: "working" };
    act(() => upsertSession(captured.session!));
    await draw(false);
    transcript.items = [
      ...transcript.items,
      { id: "c1", seq: 12, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-11-22T12:00:05Z" } as Item,
      msg("e2", 13, "assistant", "API Error: 500 compact failed"),
    ];
    captured.session = { ...captured.session, status: "idle", state: "idle" };
    act(() => upsertSession(captured.session!));
    await draw(false);
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);
  });

  it("handles main-chat /clear locally via onSend command path instead of posting it to /messages", async () => {
    captured.features = ["assistant_compact", "assistant_main_clear"];
    captured.assistantMain = "c1";
    captured.session = { ...IDLE, assistant: true, turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "/clear"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(true);
    await clickCompactAndResend();
    expect(compactCalls).toHaveLength(1);

    captured.session = { ...captured.session, compaction: { state: "done", started_at: "2026-11-22T12:00:00Z", finished_at: "2026-11-22T12:00:05Z" } };
    act(() => upsertSession(captured.session!));
    await waitFor(() => expect(clearCalls).toHaveLength(1));
    expect(bodies).toEqual([]);
  });

  it("handles agent /workflows locally via openBackgroundPanel instead of posting it to /messages", async () => {
    captured.session = { ...IDLE, agent: "claude", turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "/workflows"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(false);
    await clickCompactAndResend();
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

    captured.session = { ...captured.session, status: "working", state: "working" };
    act(() => upsertSession(captured.session!));
    await draw(false);
    transcript.items = [
      ...transcript.items,
      { id: "c1", seq: 3, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-11-22T12:00:05Z" } as Item,
    ];
    captured.session = { ...captured.session, status: "idle", state: "idle", turn_error_code: undefined };
    act(() => upsertSession(captured.session!));
    await draw(false);
    expect(openPanelSpy).toHaveBeenCalledTimes(1);
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);
  });

  it("hides Compact and send again for assistant conversations when the owning manager is offline", async () => {
    captured.features = ["assistant_compact"];
    captured.ownerOffline = "Manager offline";
    captured.session = { ...IDLE, assistant: true, manager: "m2", turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "帮我看看这张图"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(true);
    expect(banner()!.textContent).toContain("该对话中的图片数量过多或体积过大，超出了模型限制。");
    expect(banner()!.querySelector('[data-testid="compact-and-resend"]')).toBeNull();
  });

  it("opens the local /model picker instead of posting to /messages when registered", async () => {
    const modelSpy = vi.fn();
    const unsubModel = onModelPicker("hub/c1", modelSpy);
    try {
      captured.session = { ...IDLE, agent: "claude", turn_error_code: "images_too_large" };
      transcript.items = [msg("u1", 1, "user", "/model"), msg("e1", 2, "assistant", TOO_LARGE)];
      await draw(false);
      await clickCompactAndResend();
      expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

      captured.session = { ...captured.session, status: "working", state: "working" };
      act(() => upsertSession(captured.session!));
      await draw(false);
      transcript.items = [
        ...transcript.items,
        { id: "c1", seq: 3, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-11-22T12:00:05Z" } as Item,
      ];
      captured.session = { ...captured.session, status: "idle", state: "idle", turn_error_code: undefined };
      act(() => upsertSession(captured.session!));
      await draw(false);
      expect(modelSpy).toHaveBeenCalledTimes(1);
      expect(bodies.map((b) => b.text)).toEqual(["/compact"]);
    } finally {
      unsubModel();
    }
  });

  it("opens the local /permissions picker instead of posting to /messages when registered", async () => {
    const permSpy = vi.fn();
    const unsubPerm = onPermissionPicker("hub/c1", permSpy);
    try {
      captured.session = { ...IDLE, agent: "claude", turn_error_code: "images_too_large" };
      transcript.items = [msg("u2", 10, "user", "/permissions"), msg("e2", 11, "assistant", TOO_LARGE)];
      await draw(false);
      await clickCompactAndResend();
      expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

      captured.session = { ...captured.session, status: "working", state: "working" };
      act(() => upsertSession(captured.session!));
      await draw(false);
      transcript.items = [
        ...transcript.items,
        { id: "c2", seq: 12, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-11-22T12:00:10Z" } as Item,
      ];
      captured.session = { ...captured.session, status: "idle", state: "idle", turn_error_code: undefined };
      act(() => upsertSession(captured.session!));
      await draw(false);
      expect(permSpy).toHaveBeenCalledTimes(1);
      expect(bodies.map((b) => b.text)).toEqual(["/compact"]);
    } finally {
      unsubPerm();
    }
  });

  it("falls back to sending /model as text when no local model picker is registered", async () => {
    captured.session = { ...IDLE, agent: "claude", turn_error_code: "images_too_large" };
    transcript.items = [msg("u1", 1, "user", "/model"), msg("e1", 2, "assistant", TOO_LARGE)];
    await draw(false);
    await clickCompactAndResend();
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

    captured.session = { ...captured.session, status: "working", state: "working" };
    act(() => upsertSession(captured.session!));
    await draw(false);
    transcript.items = [
      ...transcript.items,
      { id: "c1", seq: 3, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-11-22T12:00:05Z" } as Item,
    ];
    captured.session = { ...captured.session, status: "idle", state: "idle", turn_error_code: undefined };
    act(() => upsertSession(captured.session!));
    await draw(false);
    expect(bodies.map((b) => b.text)).toEqual(["/compact", "/model"]);
  });

  it("surfaces session.turn_error as ErrorBanner instead of No response returned when transcript has no error line", async () => {
    captured.session = {
      ...IDLE,
      assistant: true,
      turn_error: "Assistant process exited unexpectedly: exit status 1",
      turn_error_kind: "transient",
    };
    transcript.items = [msg("u1", 1, "user", "帮我看下这个报错")];
    await draw(true);
    expect(banner()).not.toBeNull();
    expect(button(banner(), "重试")).toBeDefined();
    expect(host.textContent).not.toContain("未返回正文");

    // Non-transient user errors keep Retry hidden on the banner.
    captured.session = {
      ...IDLE,
      assistant: true,
      turn_error: "Assistant process stopped: unreadable output",
      turn_error_kind: "user",
    };
    await draw(true);
    expect(banner()).not.toBeNull();
    expect(button(banner(), "重试")).toBeUndefined();
    expect(host.textContent).not.toContain("未返回正文");
  });

  it("renders Retry and empty-turn explanation only on the latest blank turn, not historical ones", async () => {
    captured.session = { ...IDLE, assistant: true };
    transcript.items = [
      msg("u1", 1, "user", "第一条问题"),
      msg("u2", 2, "user", "第二条问题"),
    ];
    await draw(true);
    await waitFor(() => {
      const retries = [...host.querySelectorAll("button")].filter((b) => b.textContent === "重试");
      expect(retries).toHaveLength(1);
      const statuses = [...host.querySelectorAll('[data-chat-content] span[role="status"]')].filter((s) => s.textContent === "未返回正文");
      expect(statuses).toHaveLength(2);
      const hintCount = (host.querySelector("[data-chat-content]")?.textContent ?? "").split("助手本次结束了，但没有发回文字回复。可以重试一次。").length - 1;
      expect(hintCount).toBe(1);
    });
  });
});

describe("context-too-long Compact and send again (#24951)", () => {
  const CONTEXT_TOO_LONG = "API Error: 400 prompt length 1202961 exceeds max length 1040384";
  const TITLE = "这个对话已经超出模型的上下文长度上限。";

  const clickCompactAndResend = async (control = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]')!) => {
    act(() => control.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();
  };

  it("wires the context error to assistant_compact and resends the failed message once compaction succeeds", async () => {
    captured.features = ["assistant_compact"];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "context_too_long" };
    transcript.items = [msg("u1", 1, "user", "帮我整理这一长段对话的要点"), msg("e1", 2, "assistant", CONTEXT_TOO_LONG)];
    await draw(true);
    expect(banner()!.textContent).toContain(TITLE);
    expect(banner()!.textContent).toContain("Persona 可以压缩较早的消息");
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("压缩并重发");
    expect(button(banner(), "重试")).toBeUndefined();
    expect(button(banner(), "修复")).toBeUndefined();

    await clickCompactAndResend(btn!);
    expect(compactCalls).toHaveLength(1);
    expect(compactCalls[0]).toContain("/assistant/conversations/c1/compact");
    expect(bodies).toEqual([]);

    captured.session = { ...captured.session, compaction: { state: "running", started_at: "2026-12-07T12:00:00Z" } };
    act(() => upsertSession(captured.session!));
    await flush();
    expect(bodies).toEqual([]);

    captured.session = { ...captured.session, compaction: { state: "done", started_at: "2026-12-07T12:00:00Z", finished_at: "2026-12-07T12:00:05Z" } };
    act(() => upsertSession(captured.session!));
    await flush();
    expect(bodies.map((b) => b.text)).toEqual(["帮我整理这一长段对话的要点"]);
  });

  it("resends when the node settles a fileless first-turn overflow directly to done (no running state)", async () => {
    // The first-turn overflow heal removes the only transcript and settles Compaction=Done through the snapshot
    // row without ever publishing running: the waiter's `before` compaction is undefined and the fresh done row
    // must still resolve and trigger the original message resend.
    captured.features = ["assistant_compact"];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "context_too_long" };
    transcript.items = [msg("u1", 1, "user", "帮我整理这一长段对话的要点"), msg("e1", 2, "assistant", CONTEXT_TOO_LONG)];
    await draw(true);
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("压缩并重发");

    await clickCompactAndResend(btn!);
    expect(compactCalls).toHaveLength(1);
    expect(bodies).toEqual([]);

    captured.session = {
      ...captured.session,
      compaction: { state: "done", started_at: "2026-12-07T12:00:00Z", finished_at: "2026-12-07T12:00:01Z" },
    };
    act(() => upsertSession(captured.session!));
    await flush();
    expect(bodies.map((b) => b.text)).toEqual(["帮我整理这一长段对话的要点"]);
  });

  it("runs the terminal /compact flow for a raw context error on a live Claude Code session", async () => {
    captured.session = { ...IDLE, agent: "claude", turn_error_code: "context_too_long" };
    transcript.items = [msg("u1", 1, "user", "接着分析整个方案"), msg("e1", 2, "assistant", CONTEXT_TOO_LONG)];
    await draw(false);
    expect(banner()!.textContent).toContain(TITLE);
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("压缩并重发");
    expect(button(banner(), "重试")).toBeUndefined();

    await clickCompactAndResend(btn!);
    expect(bodies.map((b) => b.text)).toEqual(["/compact"]);

    captured.session = { ...captured.session, status: "working", state: "working" };
    act(() => upsertSession(captured.session!));
    await draw(false);
    transcript.items = [
      ...transcript.items,
      { id: "c1", seq: 3, role: "assistant", kind: "notice", compact: { trigger: "manual" }, text: "上下文已压缩", ts: "2026-12-07T12:00:05Z" } as Item,
    ];
    captured.session = { ...captured.session, status: "idle", state: "idle", turn_error_code: undefined };
    act(() => upsertSession(captured.session!));
    await draw(false);
    expect(bodies.map((b) => b.text)).toEqual(["/compact", "接着分析整个方案"]);
  });

  it("hides Compact and send again when compaction is unsupported and renders no ordinary retry or fix", async () => {
    // Persona conversation without the assistant_compact hub feature.
    captured.features = [];
    captured.session = { ...IDLE, assistant: true, turn_error_code: "context_too_long" };
    transcript.items = [msg("u1", 1, "user", "继续聊"), msg("e1", 2, "assistant", CONTEXT_TOO_LONG)];
    await draw(true);
    expect(banner()!.textContent).toContain(TITLE);
    expect(banner()!.querySelector('[data-testid="compact-and-resend"]')).toBeNull();
    expect(button(banner(), "重试")).toBeUndefined();
    expect(button(banner(), "修复")).toBeUndefined();

    // A non-Claude agent runtime (Codex) does not support the terminal compact flow either.
    captured.session = { ...IDLE, agent: "codex", turn_error_code: "context_too_long" };
    await draw(false);
    expect(banner()!.textContent).toContain(TITLE);
    expect(banner()!.querySelector('[data-testid="compact-and-resend"]')).toBeNull();
    expect(button(banner(), "重试")).toBeUndefined();
    expect(button(banner(), "修复")).toBeUndefined();
  });
});

describe("clean-context recovery for stalled or oversized conversations", () => {
  const MEDIA_BUDGET = "resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824";
  const TITLE = "这个对话里的视频、图片或附件总量超出了模型单次请求上限。";
  const clickRecovery = async (btn: HTMLButtonElement) => {
    await act(async () => { btn.click(); await Promise.resolve(); });
    await flush();
  };

  it.each([true, false])("rotates a stalled conversation without replaying uncertain work (exported error %s)", async (exported) => {
    captured.features = ["assistant_compact", "assistant_segments"];
    const raw = exported ? "API Error: API error (attempt 2): request failed: stream idle timeout (10m0s)" : "Result unconfirmed.";
    captured.session = { ...IDLE, assistant: true, agent: "agy", turn_error: raw, turn_error_kind: "user", turn_error_code: "context_stalled" };
    transcript.items = [msg("u1", 1, "user", "Send the report")];
    if (exported) transcript.items.push(msg("e1", 2, "assistant", raw));
    await draw(true);
    expect(banner()!.textContent).toContain("这段对话已连续超时");
    expect(button(banner(), "重试")).toBeUndefined();
    await clickRecovery(banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]')!);
    expect(switchCalls).toHaveLength(1);
    expect(switchCalls[0].body.fresh_segment).toBe(true);
    expect(compactCalls).toEqual([]);
    expect(bodies).toEqual([]);
  });

  it("rotates to a fresh clean segment and resends a plain-text follow-up without calling /compact", async () => {
    captured.features = ["assistant_compact", "assistant_segments"];
    captured.session = { ...IDLE, assistant: true, agent: "agy", turn_error_kind: "user", turn_error_code: "media_budget_exceeded" };
    transcript.items = [msg("u1", 1, "user", "总结一下刚才的视频内容"), msg("e1", 2, "assistant", MEDIA_BUDGET)];
    await draw(true);
    expect(banner()!.textContent).toContain(TITLE);
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("在干净上下文中继续");
    expect(button(banner(), "重试")).toBeUndefined();
    expect(button(banner(), "修复")).toBeUndefined();

    await clickRecovery(btn!);
    expect(compactCalls).toEqual([]);
    expect(switchCalls).toHaveLength(1);
    expect(switchCalls[0].body.fresh_segment).toBe(true);
    expect(bodies.map((b) => b.text)).toEqual(["总结一下刚才的视频内容"]);
  });

  it("preserves completed tool outputs and rotates cleanly WITHOUT resending when the failed turn already ran tools", async () => {
    captured.features = ["assistant_compact", "assistant_segments"];
    captured.session = {
      ...IDLE,
      assistant: true,
      agent: "agy",
      turn_error_kind: "user",
      turn_error_code: "media_budget_exceeded",
      turn_error_after_work: true,
    };
    transcript.items = [
      msg("u1", 1, "user", "提取视频信息并写入笔记"),
      { id: "tu1", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: "call-1", tool_input: { command: "ffprobe clip.mov" } } as Item,
      { id: "tr1", seq: 3, role: "assistant", kind: "tool_result", tool_name: "Bash", tool_use_id: "call-1", text: "duration=14.2s" } as Item,
      msg("e1", 4, "assistant", MEDIA_BUDGET),
    ];
    await draw(true);
    expect(banner()!.textContent).toContain(TITLE);
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("在干净上下文中继续");

    await clickRecovery(btn!);
    expect(compactCalls).toEqual([]);
    expect(switchCalls).toHaveLength(1);
    expect(switchCalls[0].body.fresh_segment).toBe(true);
    // Completed tool actions must NOT be re-triggered by resending the original user prompt.
    expect(bodies).toEqual([]);
    expect(toast).toHaveBeenCalledWith("已切换到干净上下文并带入文本摘要，已完成的操作已保留，不会重复执行。", "ok");
  });

  it("falls back automatically to fresh-segment recovery when /compact itself fails with mediaresolve in context summarization", async () => {
    captured.features = ["assistant_compact", "assistant_segments"];
    captured.session = { ...IDLE, assistant: true, agent: "agy", turn_error_code: "context_too_long" };
    transcript.items = [msg("u1", 1, "user", "继续整理结论"), msg("e1", 2, "assistant", "API Error: 400 prompt length 900000 exceeds max length 200000")];
    await draw(true);
    const btn = banner()!.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn?.textContent).toBe("压缩并重发");

    await clickRecovery(btn!);
    expect(compactCalls).toHaveLength(1);
    expect(switchCalls).toEqual([]);
    expect(bodies).toEqual([]);

    // Native /compact fails during pre-invocation hook: context summarization with the exact same mediaresolve error.
    captured.session = {
      ...captured.session,
      compaction: {
        state: "failed",
        started_at: "2026-12-07T12:00:00Z",
        finished_at: "2026-12-07T12:00:02Z",
        error: "pre-invocation hook: context summarization: " + MEDIA_BUDGET,
      },
    };
    act(() => upsertSession(captured.session!));
    await flush();

    expect(switchCalls).toHaveLength(1);
    expect(switchCalls[0].body.fresh_segment).toBe(true);
    expect(bodies.map((b) => b.text)).toEqual(["继续整理结论"]);
  });
});

// A safeguards refusal (#38992): nothing goes on by itself. Another model from the chat's picker, then the owner's own
// press sends the refused message again, not "continue": the hub cuts the refused turn from the conversation.
describe("a turn the safeguards refused in a Persona chat", () => {
  const REFUSED = "API Error: Sample's safeguards flagged this session. Details: [some_category]";
  const refused = (over: Partial<Session> = {}) => {
    captured.session = { ...IDLE, assistant: true, launcher: "claude", turn_error: REFUSED, ...over } as Session;
    transcript.items = [msg("u1", 1, "user", "原来的问题"), msg("e1", 2, "assistant", REFUSED)];
  };

  it("opens the chat's model picker and sends the refused message again on a press", async () => {
    refused();
    await draw(true);
    await waitFor(() => expect(banner()).not.toBeNull());
    expect(banner()!.textContent).toContain("模型的安全检查拦截了这条消息");
    expect(button(banner(), "重试")).toBeUndefined();
    const opened = vi.fn();
    const off = onModelPicker("assistant:hub/c1", opened);
    act(() => button(banner(), "换个模型")!.click());
    off();
    expect(opened).toHaveBeenCalledTimes(1);
    expect(bodies).toHaveLength(0);
    act(() => button(banner(), "重新发送")!.click());
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0].text).toBe("原来的问题");
    expect(banner()).toBeNull();
  });

  // The words say it was refused whatever code the hub read off the rest of them, and whichever service refused.
  it.each([
    ["a 429's code", "API Error: 429 Sample's safeguards flagged this session.", { turn_error_code: "rate_limited" }],
    ["another service", "API Error: This request has been flagged for possible cybersecurity risk.", {}],
    ["Gemini prohibited content guidelines", "API Error: 400 Request blocked due to prohibited content guidelines. Please modify your input and retry.", {}],
    ["no error on the session yet", REFUSED, { turn_error: undefined }],
  ])("sends the message, never \"continue\": %s", async (_, text, over) => {
    refused({ turn_error: text, ...over });
    transcript.items = [msg("u1", 1, "user", "原来的问题"), msg("e1", 2, "assistant", text)];
    await draw(true);
    await waitFor(() => expect(button(banner(), "重新发送")).toBeDefined());
    if (!("turn_error" in over)) {
      const opened = vi.fn();
      const off = onModelPicker("assistant:hub/c1", opened);
      act(() => button(banner(), "换个模型")!.click());
      off();
      expect(opened).toHaveBeenCalledTimes(1);
    }
    act(() => button(banner(), "重新发送")!.click());
    await waitFor(() => expect(bodies).toHaveLength(1));
    expect(bodies[0].text).toBe("原来的问题");
  });

  it("does not offer to send it again once the turn had done some work", async () => {
    refused({ turn_error_after_work: true });
    await draw(true);
    await waitFor(() => expect(button(banner(), "换个模型")).toBeDefined());
    expect(button(banner(), "重新发送")).toBeUndefined();
  });

  it("keeps an Agent's chat as it was", async () => {
    refused({ assistant: false });
    await draw();
    await waitFor(() => expect(banner()).not.toBeNull());
    expect(button(banner(), "换个模型")).toBeUndefined();
    expect(button(banner(), "重新发送")).toBeUndefined();
  });

  it("keeps the composer stopped-turn banner and both refusal notices without duplicating the timeline error (#51638)", async () => {
    const ts = "2024-04-15T09:03:00Z";
    refused({ turn_error_kind: "user", state_since: ts, updated_at: ts });
    transcript.items = [
      { ...msg("demo-1#0", 1, "user", "Adjust a button"), ts, turn_id: "same" },
      { ...msg("demo-2#0", 2, "assistant", REFUSED), is_error: true, ts, turn_id: "same" },
      { id: "demo-3#0", seq: 3, role: "system", kind: "notice", model_refusal: { subtype: "model_refusal_no_fallback" }, ts: "2024-04-15T09:03:01Z", turn_id: "same" },
      { id: "demo-4#0", seq: 4, role: "system", kind: "notice", model_refusal: { subtype: "model_refusal_no_fallback" }, ts: "2024-04-15T09:03:02Z", turn_id: "same" },
    ];
    await draw(true);
    await waitFor(() => {
      expect(banner()).not.toBeNull();
      expect(host.querySelectorAll('[data-testid="refusal-notice"]')).toHaveLength(2);
    });
    expect(inChat()).toBeNull();
    expect(bodies).toHaveLength(0);

    act(() => banner()!.querySelector<HTMLButtonElement>('[aria-label="关闭错误提示"]')!.click());
    await waitFor(() => expect(banner()).toBeNull());
    expect(host.querySelectorAll("[data-chat-content] [data-error-notice]")).toHaveLength(1);
    expect(host.querySelectorAll('[data-testid="refusal-notice"]')).toHaveLength(2);
    expect(bodies).toHaveLength(0);
  });
});

it("reads the assistant catalog for an embedded assistant chat's reply aliases", async () => {
  const { readModels, resetModelListsForTests } = await import("../../lib/session-models");
  const asked = "example-2-blue-route";
  const answer = "example-2";
  const launcher = "example-launcher";
  captured.session = { ...IDLE, assistant: true, requested_model: asked, model: answer, launcher };
  transcript.items = [msg("u1", 1, "user", "Question"), msg("a1", 2, "assistant", "Answer", { model: answer })];
  const off = () => host.querySelector('[data-reply-model="off"]');
  try {
    await draw();
    await waitFor(() => expect(off()).not.toBeNull());
    vi.stubGlobal("fetch", vi.fn(async (input: string) => String(input).includes("/models")
      ? json({ agent: "claude", models: [{ id: answer, name: "Example", aliases: [asked] }] }) : json({})));
    await act(async () => { await readModels("hub", launcher, { again: true }); });
    expect(off()).not.toBeNull();
    await act(async () => { await readModels("hub", launcher, { purpose: "assistant", again: true }); });
    expect(off()).toBeNull();
  } finally {
    act(() => resetModelListsForTests());
  }
});

it("reconciles the reply warning when the current launcher's aliases arrive", async () => {
  const { readModels, resetModelListsForTests } = await import("../../lib/session-models");
  const asked = "example-2-blue-route";
  const answer = "example-2";
  const launcher = "example-launcher";
  captured.session = { ...IDLE, requested_model: asked, model: answer, launcher };
  transcript.items = [msg("u1", 1, "user", "Question"), msg("a1", 2, "assistant", "Answer", { model: answer })];
  const off = () => host.querySelector('[data-reply-model="off"]');
  try {
    await draw();
    await waitFor(() => expect(off()).not.toBeNull());
    vi.stubGlobal("fetch", vi.fn(async (input: string) => String(input).includes("/models")
      ? json({ agent: "claude", models: [{ id: answer, name: "Example", aliases: [asked] }] }) : json({})));
    await act(async () => { await readModels("hub", "other", { again: true }); });
    expect(off()).not.toBeNull();
    await act(async () => { await readModels("hub", launcher, { again: true }); });
    expect(off()).toBeNull();
  } finally {
    act(() => resetModelListsForTests());
  }
});
