// @vitest-environment jsdom
// Verifies lazy dynamic import() guards in ChatView compactAndResend: load-failure catch and stale-snapshot cancellation.
import { act, useEffect, useReducer } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";

const IDLE: Session = { machine_id: "hub", session_id: "c1", title: "Chat", cwd: "/work", status: "idle" };
const TOO_LARGE = "API Error: 400 request too large";
const msg = (id: string, seq: number, role: "user" | "assistant", text: string): Item =>
  ({ id, seq, role, kind: "text", text, ts: "2026-12-07T12:00:00Z" }) as Item;

const state = vi.hoisted(() => ({
  session: undefined as Session | undefined,
  features: ["assistant_compact"] as string[],
  transcript: {
    items: [] as Item[],
    history: "h1",
    replaceEpoch: 0,
    loading: false,
    firstRead: true,
    error: "",
    hasMore: false,
    streaming: "",
  },
}));

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: () => <textarea aria-label="composer" data-composer-input />,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => state.transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => state.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) => {
      const [, bump] = useReducer((n: number) => n + 1, 0);
      useEffect(() => store.subscribe(bump), []);
      const base = store.getState();
      return select({
        ...base,
        features: state.features,
        sessions: { hub: state.session ? [state.session] : [] },
      });
    },
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/panel")>(),
  usePanel: () => null,
}));
vi.mock("../ManagerParts", async (importOriginal) => ({
  ...await importOriginal<typeof import("../ManagerParts")>(),
  useManagerOffline: () => undefined,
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

const toastSpy = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../ui/atoms")>(),
  toast: toastSpy,
}));

const waitForCompactionMock = vi.hoisted(() => ({
  handler: null as (() => Promise<typeof import("../../lib/wait-for-compaction")>) | null,
}));
vi.mock("../../lib/wait-for-compaction", async (importOriginal) => {
  if (waitForCompactionMock.handler) return await waitForCompactionMock.handler();
  return await importOriginal<typeof import("../../lib/wait-for-compaction")>();
});

const { ChatView } = await import("../shell/chat/ChatView");
const { t } = await import("../../i18n");
const { loadPages } = await import("../../lib/lazy-page");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let compactCalls: string[];
let sentTexts: string[];

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};

beforeAll(async () => {
  await loadPages();
});

beforeEach(() => {
  toastSpy.mockClear();
  compactCalls = [];
  sentTexts = [];
  state.features = ["assistant_compact"];
  state.session = { ...IDLE, assistant: true, turn_error_code: "images_too_large" };
  state.transcript = {
    items: [msg("u1", 1, "user", "Failed prompt"), msg("e1", 2, "assistant", TOO_LARGE)],
    history: "h1",
    replaceEpoch: 0,
    loading: false,
    firstRead: true,
    error: "",
    hasMore: false,
    streaming: "",
  };
  waitForCompactionMock.handler = null;
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.includes("/compact")) {
      compactCalls.push(url);
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }
    if (url.includes("/messages") && init?.method === "POST") {
      const body = JSON.parse(String(init.body ?? "{}")) as { text?: string };
      if (body.text) sentTexts.push(body.text);
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }
    return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
  }));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("ChatView compactAndResend lazy dynamic import guards", () => {
  it("catches first-click dynamic import() rejection with compact_start_failed toast and resets button state", async () => {
    const unhandled: unknown[] = [];
    const onUnhandled = (reason: unknown) => { unhandled.push(reason); };
    process.on("unhandledRejection", onUnhandled);
    try {
      let importStarted = false;
      waitForCompactionMock.handler = async () => {
        importStarted = true;
        throw new Error("chunk load failed");
      };
      act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
      await flush();

      const btn = host.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
      expect(btn).not.toBeNull();
      expect(btn!.disabled).toBe(false);

      act(() => { btn!.click(); });
      await act(async () => { await vi.dynamicImportSettled(); });
      await flush();

      expect(importStarted).toBe(true);
      expect(unhandled).toEqual([]);
      expect(toastSpy).toHaveBeenCalledTimes(1);
      const [toastMsg, toastKind] = toastSpy.mock.calls[0];
      expect(toastKind).toBe("error");
      expect(String(toastMsg)).toContain(t("assistant-assistantchat.compact_start_failed", { error: "" }));
      const afterBtn = host.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
      expect(afterBtn?.disabled).toBe(false);
    } finally {
      process.off("unhandledRejection", onUnhandled);
    }
  });

  it("cancels cleanly when transcript changes while dynamic import() is in flight instead of resending an unrelated turn", async () => {
    let releaseImport!: () => void;
    let importStarted = false;
    const importGate = new Promise<void>((resolve) => { releaseImport = resolve; });
    waitForCompactionMock.handler = async () => {
      importStarted = true;
      await importGate;
      return await vi.importActual<typeof import("../../lib/wait-for-compaction")>("../../lib/wait-for-compaction");
    };

    const draw = async () => {
      act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
      await flush();
    };
    await draw();

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="compact-and-resend"]');
    expect(btn).not.toBeNull();
    act(() => { btn!.click(); });
    await vi.waitFor(async () => {
      await flush();
      expect(importStarted).toBe(true);
    }, { timeout: 4000 });

    // While dynamic import() is still pending, the error disappears and a new unrelated user turn arrives.
    state.session = { ...IDLE, assistant: true, turn_error_code: undefined };
    state.transcript = {
      ...state.transcript,
      items: [
        msg("u1", 1, "user", "Failed prompt"),
        msg("a1", 2, "assistant", "Recovered"),
        msg("u2", 3, "user", "Unrelated newer message"),
      ],
    };
    await draw();

    // Now release the dynamic import(): must cancel silently without calling /compact or resending u2.
    releaseImport();
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    expect(compactCalls).toEqual([]);
    expect(sentTexts).toEqual([]);
    expect(toastSpy).not.toHaveBeenCalled();
  });
});
