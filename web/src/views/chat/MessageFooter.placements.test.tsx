// @vitest-environment jsdom
// Runtime projection and DOM regressions for `core/message.footer` (#28869 Phase 3-a2).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../lib/early-contract";
import { messagePick } from "../../lib/message-pick";
import { resetMessagePinsForTests } from "../../lib/message-pins";
import { setStarredEnabled, setStarredSummary } from "../../lib/starred-summary";
import { setStarredRows } from "../../lib/starred-rows";
import { connect, reset as resetStore } from "../../lib/store";
import { usageKey } from "../../lib/turn-usage";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementOwnerRef,
} from "../../lib/ui-placements-wire";
import { clearCheckpointSession, registerCheckpointSession, watchCheckpointSession } from "../../lib/rewind-checkpoints";
import { ChatActionsContext, liveValue, type ChatActions } from "./chat-actions";
import { LatestReplyId } from "./latest-message-time";
import { MessageActions } from "../shell/chat/MessageActions";
import {
  MESSAGE_FOOTER_DEFAULTS,
  MESSAGE_FOOTER_ENTRY_IDS,
  MESSAGE_FOOTER_REGION,
  resolveMessageFooterPlacements,
} from "./message-footer-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = FakeSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() { FakeSocket.last = this; }
  send(message: string) { this.sent.push(message); }
  close() { this.readyState = 3; }
  push(message: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(message) }); }
}

const PUBLIC_OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-footer-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

function footerDefaultEntries(): NonNullable<UIPlacementBucket["entries"]> {
  return MESSAGE_FOOTER_ENTRY_IDS.map((id) => ({
    id: uIPlacementID(id),
    visibility: MESSAGE_FOOTER_DEFAULTS[id],
    binding: { hosts: ["web"] },
  }));
}

function makePublicSnapshot(opts?: {
  revision?: string;
  adopted?: boolean;
  overrides?: UIPlacementBucket[];
  limit?: number;
}): PublicPlacements {
  const rev = opts?.revision ?? "rev-1";
  const recBucket: UIPlacementBucket = {
    scope: uIPlacementScope("global"),
    region_id: MESSAGE_FOOTER_REGION,
    ...(opts?.limit !== undefined ? { limit: opts.limit } : {}),
    entries: footerDefaultEntries(),
  };
  const headerOnlyBucket: UIPlacementBucket = {
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID("core/conversation.header"),
    entries: [{ id: uIPlacementID("core/conversation.tasks"), visibility: "pinned", binding: { hosts: ["web"] } }],
  };
  return {
    layout: {
      owner: PUBLIC_OWNER,
      revision: uIPlacementRevision(rev),
      baseline: opts?.adopted === false ? [headerOnlyBucket] : [headerOnlyBucket, recBucket],
      overrides: opts?.overrides ?? [],
    },
    recommendation: {
      digest: `digest-${rev}`,
      baseline: [headerOnlyBucket, recBucket],
    },
  };
}

let host: HTMLDivElement;
let root: Root;
let phoneMode = false;
let touchMode = false;
const mediaListeners = new Set<() => void>();

const setViewport = (opts: { phone?: boolean; touch?: boolean }) => {
  if (opts.phone !== undefined) phoneMode = opts.phone;
  if (opts.touch !== undefined) touchMode = opts.touch;
  mediaListeners.forEach((fn) => fn());
};

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      await new Promise((r) => setTimeout(r, 5));
    });
  }
};

function installPlacementsFetch(getSnapshot: () => PublicPlacements) {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const path = new URL(url, "http://localhost").pathname;
    if (path === "/api/v1/navigation/placements") {
      return new Response(JSON.stringify(getSnapshot()), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }
    if (path === "/api/v1/launchers/catalog") {
      return new Response(JSON.stringify({ models: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }
    return new Response("{}", { status: 404 });
  }));
}

async function connectHub(withPlacements = true) {
  setPairedToken("footer-test-token");
  connect();
  FakeSocket.last.onopen?.();
  FakeSocket.last.push({
    type: "hello",
    features: withPlacements ? [UI_PLACEMENTS_FEATURE] : [],
    ...(withPlacements ? { ui_placements_owner: PUBLIC_OWNER } : {}),
  });
  await flush();
}

const chat: ChatActions = {
  draftKey: "m/s",
  canCompose: true,
  speaker: "Persona",
  title: "Chat",
  fork: vi.fn(),
  forward: vi.fn(),
  shareImage: vi.fn(),
  images: () => [],
};

const SAMPLE_USAGE = usageKey({
  entries: [{ model: "claude-haiku-5-5", in: 100, out: 1200, cache_read: 0, cache_write: 0, cache_write_1h: 0 }],
});

beforeEach(async () => {
  await initI18n("en");
  phoneMode = false;
  touchMode = false;
  mediaListeners.clear();
  localStorage.clear();
  resetStore();
  resetMessagePinsForTests();
  clearCheckpointSession("m/s");
  setStarredRows(new Map());
  setStarredSummary(0, true);
  setStarredEnabled(true);
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("matchMedia", (q: string) => ({
    get matches() {
      if (q === "(hover: none)") return touchMode;
      if (q.includes("max-width: 639px")) return phoneMode;
      return q.includes("fine") && !touchMode;
    },
    media: q,
    addEventListener(_ev: string, fn: () => void) { mediaListeners.add(fn); },
    removeEventListener(_ev: string, fn: () => void) { mediaListeners.delete(fn); },
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetMessagePinsForTests();
  setStarredRows(new Map());
  setStarredSummary(undefined, false);
  setStarredEnabled(false);
  resetStore();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("resolveMessageFooterPlacements (pure projection)", () => {
  it("falls back to legacy bundled defaults when snapshot is absent or unadopted", () => {
    const none = resolveMessageFooterPlacements(undefined, "regular");
    expect(none.live).toBe(false);
    expect(none.pinned).toEqual([
      "core/message.copy",
      "core/message.fork",
      "core/message.quote",
      "core/message.translate",
      "core/message.turn-usage",
      "core/message.edit",
      "core/message.scroll-to-top",
    ]);

    const unadopted = resolveMessageFooterPlacements(makePublicSnapshot({ adopted: false }), "regular");
    expect(unadopted.live).toBe(false);
  });

  it("isolates Option A per-client scopes (web:regular vs web:compact) and honors order + limit", () => {
    const snapshot = makePublicSnapshot({
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          limit: 2,
          order: [uIPlacementID("core/message.star"), uIPlacementID("core/message.copy"), uIPlacementID("core/message.quote")],
          entries: [
            { id: uIPlacementID("core/message.star"), visibility: "pinned" },
            { id: uIPlacementID("core/message.fork"), visibility: "hidden" },
          ],
        },
        {
          scope: uIPlacementScope("web:compact"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [
            { id: uIPlacementID("core/message.pin"), visibility: "pinned" },
            { id: uIPlacementID("core/message.copy"), visibility: "more" },
          ],
        },
      ],
    });

    const regular = resolveMessageFooterPlacements(snapshot, "regular");
    expect(regular.live).toBe(true);
    expect(regular.pinned).toEqual(["core/message.star", "core/message.copy"]);
    expect(regular.visibility["core/message.fork"]).toBe("hidden");
    expect(regular.more).toContain("core/message.quote");
    expect(regular.more).not.toContain("core/message.fork");

    const compact = resolveMessageFooterPlacements(snapshot, "compact");
    expect(compact.live).toBe(true);
    expect(compact.visibility["core/message.fork"]).toBe("pinned");
    expect(compact.visibility["core/message.pin"]).toBe("pinned");
    expect(compact.visibility["core/message.copy"]).toBe("more");
    expect(compact.visibility["core/message.star"]).toBe("more");
  });

  it("projects core/message.turn-usage summary/compact variants and falls back on unknown variants", () => {
    expect(resolveMessageFooterPlacements(undefined, "regular").turnUsageVariant).toBe("summary");
    expect(resolveMessageFooterPlacements(makePublicSnapshot(), "regular").turnUsageVariant).toBe("summary");

    const variantSnap = makePublicSnapshot({
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [{ id: uIPlacementID("core/message.turn-usage"), variant: uIPlacementEntryVariantID("compact") }],
        },
        {
          scope: uIPlacementScope("web:compact"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [{ id: uIPlacementID("core/message.turn-usage"), variant: uIPlacementEntryVariantID("unknown-style") }],
        },
      ],
    });
    expect(resolveMessageFooterPlacements(variantSnap, "regular").turnUsageVariant).toBe("compact");
    expect(resolveMessageFooterPlacements(variantSnap, "compact").turnUsageVariant).toBe("summary");
  });
});

describe("MessageActions + ReplyBar live `core/message.footer` integration", () => {
  const renderReply = async (actions = chat) => {
    await act(async () => {
      root.render(
        <ChatActionsContext.Provider value={actions}>
          <LatestReplyId.Provider value="a1#0">
            <MessageActions
              text="Architecture summary ready."
              ts="2026-11-12T09:59:00Z"
              itemId="a1#0"
              bar
              usage={SAMPLE_USAGE}
              starSource={{ mid: "m", sid: "s", item: "a1#0" }}
              pinSource={{ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }}
            >
              <p>Architecture summary ready.</p>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await flush();
  };

  const sideChat: ChatActions = {
    ...chat, parent: { draftKey: "parent", main: true, title: "Parent" },
    promoteSideQuestion: vi.fn(), publishReview: vi.fn(),
  };
  const overflowLabels = () => [
    t("chat-messagepins.open_side_panel"), t("side-question.insert"), t("side-question.promote"),
    t("review-sharing.action"), t("chat-messageactions.pick"),
  ];
  const menuLabels = () => [...document.querySelectorAll('[role="menuitem"]')].map(el => el.textContent?.trim());

  it.each([false, true])("shares live forward and image choices with the pick bar (compact %s)", async compact => {
    const { PickBar } = await import("../shell/chat/Picking");
    setViewport({ phone: compact, touch: compact });
    let current = makePublicSnapshot({ adopted: false });
    installPlacementsFetch(() => current);
    await connectHub();
    const pick = messagePick();
    pick.start({ itemId: "a1#0", text: "Summary", isUser: false });
    const from = () => ({ mid: "m", sid: "s", title: "Chat", assistant: true, items: [] });
    const onEnd = vi.fn();
    await act(async () => root.render(<PickBar pick={pick} chat={from} onEnd={onEnd} />));
    const buttons = () => [...host.querySelectorAll("button")].map(el => el.dataset.testid);
    const bundled = ["pick-cancel", "pick-forward", "pick-copy", "pick-export"];
    expect(buttons()).toEqual(bundled);
    const update = async (visible: boolean) => {
      current = makePublicSnapshot({ revision: visible ? "show" : "hide", overrides: [{
        scope: uIPlacementScope(compact ? "web:compact" : "web:regular"), region_id: MESSAGE_FOOTER_REGION,
        entries: ["copy", "forward", "share-image"].map(key => ({
          id: uIPlacementID("core/message." + key), visibility: visible ? "more" : "hidden",
        })),
      }] });
      await act(async () => FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER }));
      await flush();
    };
    await update(false);
    expect(buttons()).toEqual(["pick-cancel", "pick-copy"]);
    await update(true);
    expect(buttons()).toEqual(bundled);
    await update(false);
    expect(buttons()).toEqual(["pick-cancel", "pick-copy"]);
    expect(pick.count()).toBe(1);
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="pick-cancel"]')!.click());
    expect(onEnd).toHaveBeenCalledOnce();
  });

  it("keeps Select messages governed in the forward picker and the image preview", async () => {
    const { ForwardDialog } = await import("./ForwardDialog");
    const { ExportImage } = await import("../shell/chat/ExportImage");
    const first = { itemId: "a1#0", text: "Summary", isUser: false };
    const from = { mid: "m", sid: "s", title: "Chat", assistant: true, items: [] };
    const start = vi.fn();
    const batch = { from: { chat: from, picks: [first] }, select: { first, start } };
    const source = { kind: "messages" as const, chat: from, without: [first], with: [first], onPickInChat: vi.fn() };
    let current = makePublicSnapshot({ adopted: false });
    installPlacementsFetch(() => current);
    await connectHub();
    await act(async () => root.render(<>
      <ForwardDialog open batch={batch} onClose={vi.fn()} />
      <ExportImage source={source} onClose={vi.fn()} />
    </>));
    const entries = () => document.querySelectorAll('[data-forward-select], [data-testid="export-pick-in-chat"]');
    expect(entries()).toHaveLength(2);
    for (const visibility of ["hidden", "more", "hidden"] as const) {
      current = makePublicSnapshot({ adopted: false, revision: visibility });
      const bucket: UIPlacementBucket = {
        scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID("core/message.more"),
        entries: [{ id: uIPlacementID("core/message.pick-for-forward"), visibility, binding: { hosts: ["web"] } }],
      };
      current.layout.baseline.push(bucket);
      current.recommendation.baseline.push(bucket);
      await act(async () => FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER }));
      await flush();
      expect(entries()).toHaveLength(visibility === "hidden" ? 0 : 2);
      expect(document.querySelector('[data-testid="export-download"]')).toBeTruthy();
    }
    act(() => root.render(<ForwardDialog open batch={{ ...batch, now: true }} onClose={vi.fn()} />));
    expect(start).not.toHaveBeenCalled();
  });

  it("keeps released inline and context shortcuts on a legacy hub", async () => {
    installPlacementsFetch(() => makePublicSnapshot());
    await connectHub(false);
    await renderReply(sideChat);
    const [read, parent, promote, review, pick] = overflowLabels();
    const inline = [...host.querySelectorAll("[data-reply-bar] button")].map(el => el.getAttribute("aria-label"));
    expect(inline).toEqual(expect.arrayContaining([parent, promote]));
    act(() => { host.querySelector("p")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })); });
    await flush(2);
    expect(menuLabels().filter(label => overflowLabels().includes(label!))).toEqual([read, parent, review, pick]);
  });

  it.each(["desktop", "context", "touch", "long press"])("uses the same five choices for %s even before footer adoption", async surface => {
    const touch = surface === "touch" || surface === "long press";
    setViewport({ phone: touch, touch });
    const snapshot = (hidden: boolean) => {
      const result = makePublicSnapshot({ revision: hidden ? "hide" : "show", adopted: false });
      const bucket: UIPlacementBucket = {
        scope: uIPlacementScope(touch ? "web:compact" : "web:regular"),
        region_id: uIPlacementRegionID("core/message.more"),
        entries: ["read-side-threads", "send-to-parent", "promote-side-question", "publish-review", "pick-for-forward"]
          .map(key => ({ id: uIPlacementID("core/message." + key), binding: { hosts: ["web"] }, visibility: hidden ? "hidden" : "more" })),
      };
      result.layout.baseline.push(bucket);
      result.recommendation.baseline.push(bucket);
      return result;
    };
    let current = snapshot(false);
    installPlacementsFetch(() => current);
    await connectHub(true);
    await renderReply(sideChat);
    const text = host.querySelector("p")!;
    if (surface === "long press") {
      vi.useFakeTimers();
      try {
        act(() => {
          text.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" }));
          vi.advanceTimersByTime(451);
        });
      } finally {
        vi.useRealTimers();
      }
    } else if (surface === "context") {
      act(() => { text.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })); });
    } else {
      const label = t(touch ? "chat-messageactions.more" : "chat-replybar.more_actions");
      const bar = touch ? "[data-reply-touch-bar]" : "[data-reply-bar]";
      act(() => host.querySelector<HTMLButtonElement>(`${bar} button[aria-label="${label}"]`)!.click());
    }
    await flush(3);
    expect(menuLabels().filter(label => overflowLabels().includes(label!))).toEqual(overflowLabels());
    current = snapshot(true);
    FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    await flush();
    expect(menuLabels().length).toBeGreaterThan(0);
    expect(menuLabels().filter(label => overflowLabels().includes(label!))).toEqual([]);
    expect([...host.querySelectorAll("[data-reply-bar] button")].map(el => el.getAttribute("aria-label")))
      .not.toContain(t("side-question.insert"));
  });

  it("gates the checkpoint fork by its own placement and never surfaces the rewind submenu when all rewind entries are hidden", async () => {
    const rewindRun = vi.fn(async () => {});
    const checkpointFork = vi.fn();
    const richChat: ChatActions = {
      ...chat,
      rewind: { block: liveValue(""), code: true, run: rewindRun, checkpointFork },
    };
    registerCheckpointSession("m/s", [
      { id: "u1", role: "user", kind: "text", text: "one" },
      { id: "u2", role: "user", kind: "text", text: "two" },
    ] as unknown as Parameters<typeof registerCheckpointSession>[1], [
      { turn: 1, changed: 1 },
    ] as unknown as Parameters<typeof registerCheckpointSession>[2]);
    const snapshot = (forkVisibility: "hidden" | "more", order?: string[]) => makePublicSnapshot({
      revision: `rev-fork-${forkVisibility}-${order ? "ordered" : "default"}`,
      overrides: [{
        scope: uIPlacementScope("web:regular"),
        region_id: MESSAGE_FOOTER_REGION,
        ...(order ? { order: order.map((id) => uIPlacementID(id)) } : {}),
        entries: [
          { id: uIPlacementID("core/message.rewind-conversation"), visibility: "hidden" },
          { id: uIPlacementID("core/message.rewind-code"), visibility: "hidden" },
          { id: uIPlacementID("core/message.rewind-fork"), visibility: forkVisibility },
        ],
      }],
    });
    let current = snapshot("hidden");
    installPlacementsFetch(() => current);
    await connectHub(true);
    await act(async () => {
      root.render(
        <ChatActionsContext.Provider value={richChat}>
          <MessageActions text="Rewindable message" isUser side messageId="u2" onDelete={() => {}}>
            <p>Rewindable message</p>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await flush();
    act(() => { host.querySelector("p")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })); });
    await flush(3);
    expect(menuLabels()).not.toContain(t("rewind.menu"));

    current = snapshot("more", ["core/message.rewind-fork", "core/message.copy", "core/message.quote"]);
    FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    await flush();
    act(() => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    act(() => { host.querySelector("p")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })); });
    await flush(3);
    expect(menuLabels()[0]).toBe(t("rewind.menu"));
  });

  it("reads the chat's checkpoints only when a menu that can rewind opens, and updates the open menu (#36533)", async () => {
    const rewindRun = vi.fn(async () => {});
    const richChat: ChatActions = {
      ...chat,
      rewind: { block: liveValue(""), code: true, run: rewindRun, checkpointFork: vi.fn() },
    };
    const load = vi.fn(async () => [{ turn: 1, ref: "refs/persona/checkpoints/s/1", hash: "a", created_at: "", changed: 1 }]);
    watchCheckpointSession("m/s", [
      { id: "u1", role: "user", kind: "text", text: "one" },
      { id: "u2", role: "user", kind: "text", text: "two" },
    ] as unknown as Parameters<typeof watchCheckpointSession>[1], load);
    const current = makePublicSnapshot({
      revision: "rev-fork-on-request",
      overrides: [{
        scope: uIPlacementScope("web:regular"),
        region_id: MESSAGE_FOOTER_REGION,
        order: ["core/message.rewind-fork", "core/message.copy", "core/message.quote"].map((id) => uIPlacementID(id)),
        entries: [
          { id: uIPlacementID("core/message.rewind-conversation"), visibility: "hidden" },
          { id: uIPlacementID("core/message.rewind-code"), visibility: "hidden" },
          { id: uIPlacementID("core/message.rewind-fork"), visibility: "more" },
        ],
      }],
    });
    installPlacementsFetch(() => current);
    await connectHub(true);
    await act(async () => {
      root.render(
        <ChatActionsContext.Provider value={richChat}>
          <MessageActions text="Rewindable message" isUser side messageId="u2" onDelete={() => {}}>
            <p>Rewindable message</p>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await flush();
    expect(load).not.toHaveBeenCalled();

    act(() => { host.querySelector("p")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })); });
    await flush(3);
    expect(load).toHaveBeenCalledTimes(1);
    expect(menuLabels()[0]).toBe(t("rewind.menu"));

    act(() => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    act(() => { host.querySelector("p")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })); });
    await flush(3);
    expect(load).toHaveBeenCalledTimes(1);
    clearCheckpointSession("m/s");
  });

  it("shows More when selection is the only adopted action available on a user bubble", async () => {
    const snapshot = makePublicSnapshot({ overrides: [{
      scope: uIPlacementScope("web:regular"), region_id: MESSAGE_FOOTER_REGION,
      entries: MESSAGE_FOOTER_ENTRY_IDS.map(id => ({ id: uIPlacementID(id), visibility: "hidden" })),
    }] });
    const menu: UIPlacementBucket = {
      scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID("core/message.more"),
      entries: [{ id: uIPlacementID("core/message.pick-for-forward"), binding: { hosts: ["web"] }, visibility: "more" }],
    };
    snapshot.layout.baseline.push(menu);
    snapshot.recommendation.baseline.push(menu);
    installPlacementsFetch(() => snapshot);
    await connectHub(true);
    await act(async () => root.render(
      <ChatActionsContext.Provider value={chat}>
        <MessageActions text="Ready" isUser side messageId="u1#0"><p>Ready</p></MessageActions>
      </ChatActionsContext.Provider>,
    ));
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-side-bar] button[aria-haspopup="menu"]')!.click());
    await flush(3);
    expect(menuLabels()).toEqual([t("chat-messageactions.pick")]);
  });

  it("preserves legacy ReplyBar layout identically on older Hubs without ui_placements_v1", async () => {
    installPlacementsFetch(() => makePublicSnapshot());
    await connectHub(false);
    await renderReply();

    const bar = host.querySelector<HTMLElement>("[data-reply-bar]")!;
    const labels = [...bar.querySelectorAll("button")].map((b) => b.getAttribute("aria-label"));
    expect(labels).toEqual([
      t("chat-messageactions.copy_message"),
      t("chat-messageactions.fork"),
      t("chat-messageactions.translate"),
      t("chat-messagepins.pin"),
      t("chat-replybar.more_actions"),
      null, // TurnUsage readout button has data-turn-usage
    ]);
    expect(bar.querySelector("[data-turn-usage]")).not.toBeNull();
  });

  it("applies live pin, collapse-to-More, hide (including turn-usage), and reorder in ReplyBar", async () => {
    let current = makePublicSnapshot({
      revision: "rev-10",
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          order: [
            uIPlacementID("core/message.star"),
            uIPlacementID("core/message.pin"),
            uIPlacementID("core/message.copy"),
          ],
          entries: [
            { id: uIPlacementID("core/message.star"), visibility: "pinned" },
            { id: uIPlacementID("core/message.pin"), visibility: "pinned" },
            { id: uIPlacementID("core/message.copy"), visibility: "more" },
            { id: uIPlacementID("core/message.fork"), visibility: "hidden" },
            { id: uIPlacementID("core/message.quote"), visibility: "hidden" },
            { id: uIPlacementID("core/message.translate"), visibility: "more" },
            { id: uIPlacementID("core/message.turn-usage"), visibility: "hidden" },
            { id: uIPlacementID("core/message.forward"), visibility: "hidden" },
          ],
        },
      ],
    });
    installPlacementsFetch(() => current);
    await connectHub(true);
    await renderReply();

    const bar = host.querySelector<HTMLElement>("[data-reply-bar]")!;
    const inlineIds = [...bar.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(inlineIds).toEqual(["core/message.star", "core/message.pin"]);
    expect(bar.querySelector("[data-turn-usage]")).toBeNull();
    expect(bar.querySelector('[data-testid="reply-translate"]')).toBeNull();

    // Open More menu: contains collapsed `copy`, `translate`, `share-image`, and excludes hidden `fork`, `quote`, `forward`.
    const moreBtn = bar.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-replybar.more_actions")}"]`)!;
    act(() => moreBtn.click());
    await flush(3);
    const menuLabels = [...document.querySelectorAll('[role="menuitem"]')].map((el) => el.textContent?.trim());
    expect(menuLabels).toContain(t("chat-messageactions.copy"));
    expect(menuLabels).toContain(t("chat-messageactions.translate"));
    expect(menuLabels).toContain(t("chat-messageactions.share_image"));
    expect(menuLabels).not.toContain(t("chat-messageactions.fork"));
    expect(menuLabels).not.toContain(t("chat-messageactions.quote"));
    expect(menuLabels).not.toContain(t("chat-forward.forward"));

    // Switch to phone/touch (`web:compact`): web:regular overrides do not leak into web:compact.
    act(() => setViewport({ phone: true, touch: true }));
    await flush();
    const touchBar = host.querySelector<HTMLElement>("[data-reply-touch-bar]")!;
    const touchIds = [...touchBar.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(touchIds).toEqual(["core/message.copy", "core/message.fork", "core/message.quote"]);
    expect(touchBar.querySelector("[data-turn-usage]")).not.toBeNull();

    // Live invalidation updates without reload.
    current = makePublicSnapshot({
      revision: "rev-11",
      overrides: [
        {
          scope: uIPlacementScope("web:compact"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [{ id: uIPlacementID("core/message.turn-usage"), visibility: "hidden" }],
        },
      ],
    });
    FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    await flush();
    expect(host.querySelector("[data-reply-touch-bar] [data-turn-usage]")).toBeNull();
  });

  it("applies live placements on user bubble side bar and its More menu", async () => {
    installPlacementsFetch(() => makePublicSnapshot({
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          order: [uIPlacementID("core/message.save-as-prompt"), uIPlacementID("core/message.copy")],
          entries: [
            { id: uIPlacementID("core/message.save-as-prompt"), visibility: "pinned" },
            { id: uIPlacementID("core/message.quote"), visibility: "hidden" },
            { id: uIPlacementID("core/message.forward"), visibility: "more" },
          ],
        },
      ],
    }));
    await connectHub(true);

    await act(async () => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <MessageActions text="Review this patch carefully." isUser side messageId="u1#0">
            <p>Review this patch carefully.</p>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await flush();

    const sideBar = host.querySelector<HTMLElement>("[data-side-bar]")!;
    const sideIds = [...sideBar.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(sideIds).toEqual(["core/message.save-as-prompt", "core/message.copy", "core/message.edit"]);
    expect(sideBar.querySelector(`button[aria-label="${t("chat-messageactions.quote")}"]`)).toBeNull();
  });

  it("preserves pre-Phase-4 frozen baseline for unadopted message tail entries even under a limit", async () => {
    const phase3OnlyIds = MESSAGE_FOOTER_ENTRY_IDS.slice(0, 10);
    const phase3Bucket: UIPlacementBucket = {
      scope: uIPlacementScope("global"),
      region_id: MESSAGE_FOOTER_REGION,
      limit: 2,
      entries: phase3OnlyIds.map((id) => ({
        id: uIPlacementID(id),
        visibility: MESSAGE_FOOTER_DEFAULTS[id],
        binding: { hosts: ["web"] },
      })),
    };
    const frozenSnapshot: PublicPlacements = {
      layout: {
        owner: PUBLIC_OWNER,
        revision: uIPlacementRevision("rev-frozen-p3"),
        baseline: [phase3Bucket],
        overrides: [],
      },
      recommendation: {
        digest: "digest-p4",
        baseline: [{
          scope: uIPlacementScope("global"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: footerDefaultEntries(),
        }],
      },
    };
    const resolved = resolveMessageFooterPlacements(frozenSnapshot, "regular");
    expect(resolved.live).toBe(true);
    expect(resolved.adopted.has("core/message.edit")).toBe(false);
    expect(resolved.adopted.has("core/message.scroll-to-top")).toBe(false);
    // Unadopted edit and scroll-to-top remain pinned without spilling under the pre-Phase-4 limit.
    expect(resolved.visibility["core/message.edit"]).toBe("pinned");
    expect(resolved.visibility["core/message.scroll-to-top"]).toBe("pinned");
    expect(resolved.visibility["core/message.use-as-context"]).toBe("more");
    expect(resolved.visibility["core/message.select-text"]).toBe("more");
    expect(resolved.visibility["core/message.rewind-conversation"]).toBe("more");
    expect(resolved.visibility["core/message.rewind-code"]).toBe("more");
    expect(resolved.visibility["core/message.delete"]).toBe("more");
  });

  it("projects Phase 4-A0 message tail entries (edit, use-as-context, select-text, scroll-to-top, rewind-*, delete) in real time", async () => {
    const rewindRun = vi.fn(async () => {});
    const onDelete = vi.fn();
    const richChat: ChatActions = {
      ...chat,
      rewind: { block: liveValue(""), code: true, run: rewindRun },
    };

    // 1. User bubble: collapse edit to More, pin use-as-context + rewind-conversation + delete; hide rewind-code.
    let current = makePublicSnapshot({
      revision: "rev-p4-1",
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          order: [
            uIPlacementID("core/message.use-as-context"),
            uIPlacementID("core/message.rewind-conversation"),
            uIPlacementID("core/message.delete"),
            uIPlacementID("core/message.copy"),
          ],
          entries: [
            { id: uIPlacementID("core/message.use-as-context"), visibility: "pinned" },
            { id: uIPlacementID("core/message.rewind-conversation"), visibility: "pinned" },
            { id: uIPlacementID("core/message.delete"), visibility: "pinned" },
            { id: uIPlacementID("core/message.edit"), visibility: "more" },
            { id: uIPlacementID("core/message.rewind-code"), visibility: "hidden" },
            { id: uIPlacementID("core/message.quote"), visibility: "hidden" },
          ],
        },
      ],
    });
    installPlacementsFetch(() => current);
    await connectHub(true);

    await act(async () => {
      root.render(
        <ChatActionsContext.Provider value={richChat}>
          <MessageActions text="Rewindable message" isUser side messageId="u1#0" onDelete={onDelete}>
            <p>Rewindable message</p>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await flush();

    const sideBar = host.querySelector<HTMLElement>("[data-side-bar]")!;
    const sideIds = [...sideBar.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(sideIds).toEqual([
      "core/message.use-as-context",
      "core/message.rewind-conversation",
      "core/message.delete",
      "core/message.copy",
    ]);

    // Clicking pinned rewind-conversation and delete runs the real handlers.
    act(() => sideBar.querySelector<HTMLButtonElement>('[data-ui-placement="core/message.rewind-conversation"]')!.click());
    expect(rewindRun).toHaveBeenCalledWith("u1#0", "Rewindable message", "conversation");
    act(() => sideBar.querySelector<HTMLButtonElement>('[data-ui-placement="core/message.delete"]')!.click());
    expect(onDelete).toHaveBeenCalledOnce();

    // More menu has collapsed edit, omits pinned delete/context/rewind-conversation and hidden rewind-code.
    const moreBtn = sideBar.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-messageactions.more")}"]`)!;
    act(() => moreBtn.click());
    await flush(3);
    const moreLabels = [...document.querySelectorAll('[role="menuitem"]')].map((el) => el.textContent?.trim());
    expect(moreLabels).toContain(t("chat-messageactions.edit"));
    expect(moreLabels).not.toContain(t("chat-outboxbubbles.delete"));
    expect(moreLabels).not.toContain(t("rewind.menu"));

    // 2. Corner bar: scroll-to-top defaults to pinned, and moving it to More / hidden updates in real time.
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
      root.render(
        <ChatActionsContext.Provider value={richChat}>
          <MessageActions text="Task card summary" corner>
            <p>Task card summary</p>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await flush();
    expect(host.querySelector('[data-ui-placement="core/message.scroll-to-top"]')).not.toBeNull();

    current = makePublicSnapshot({
      revision: "rev-p4-2",
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [
            { id: uIPlacementID("core/message.scroll-to-top"), visibility: "hidden" },
            { id: uIPlacementID("core/message.select-text"), visibility: "pinned" },
            { id: uIPlacementID("core/message.use-as-context"), visibility: "pinned" },
          ],
        },
      ],
    });
    FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    await flush();
    expect(host.querySelector('[data-ui-placement="core/message.scroll-to-top"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/message.select-text"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/message.use-as-context"]')).not.toBeNull();
  });

  it("renders core/message.turn-usage compact variant with full a11y tooltip/details and suppresses empty placeholders", async () => {
    let current = makePublicSnapshot({
      revision: "rev-compact-1",
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [{ id: uIPlacementID("core/message.turn-usage"), variant: uIPlacementEntryVariantID("compact") }],
        },
      ],
    });
    installPlacementsFetch(() => current);
    await connectHub(true);
    await renderReply();

    const usageBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-turn-usage]")!;
    expect(usageBtn).not.toBeNull();
    expect(usageBtn.dataset.turnUsageVariant).toBe("compact");
    // Compact omits the trailing "tokens" word while retaining full aria-label and title.
    expect(usageBtn.textContent).toBe("1.3K");
    expect(usageBtn.getAttribute("aria-label")).toBe("1.3K tokens");
    expect(usageBtn.getAttribute("title")).toBe("1.3K tokens");

    // Keyboard focus still opens the details tooltip with token breakdown.
    act(() => usageBtn.focus());
    await flush(2);
    expect(document.querySelector('[role="tooltip"]')).not.toBeNull();
    act(() => usageBtn.blur());

    // Unknown variant falls back cleanly to summary readout without compact marker.
    current = makePublicSnapshot({
      revision: "rev-compact-2",
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [{ id: uIPlacementID("core/message.turn-usage"), variant: uIPlacementEntryVariantID("unknown") }],
        },
      ],
    });
    FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    await flush();
    const summaryBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-turn-usage]")!;
    expect(summaryBtn.dataset.turnUsageVariant).toBeUndefined();
    expect(summaryBtn.textContent).toBe("1.3K tokens");
    expect(summaryBtn.getAttribute("aria-label")).toBeNull();

    // Compact with no usage data renders no empty placeholder.
    current = makePublicSnapshot({
      revision: "rev-compact-3",
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: MESSAGE_FOOTER_REGION,
          entries: [{ id: uIPlacementID("core/message.turn-usage"), variant: uIPlacementEntryVariantID("compact") }],
        },
      ],
    });
    FakeSocket.last.push({ type: "ui_placements_changed", owner: PUBLIC_OWNER });
    await act(async () => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <LatestReplyId.Provider value="a1#0">
            <MessageActions text="No usage reply." ts="2026-11-12T09:59:00Z" itemId="a1#0" bar>
              <p>No usage reply.</p>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await flush();
    expect(host.querySelector("[data-reply-bar] [data-turn-usage]")).toBeNull();
  });
});
