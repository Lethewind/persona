// @vitest-environment jsdom
// Queue-to-turn handoff continuity tests: zero blackout on dequeue before echo, no resurrection on delete/pull-back,
// and immediate non-queued bubble placement during background supervision rounds (#22388).
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { initI18n } from "../../i18n";
import {
  acceptQueuedIds,
  ownQueuedSlice,
  partitionPendingForRender,
  promoteDequeuedToHandoff,
  removeWithdrawnQueuedIds,
  withWaitingInputs,
  setQueuedRemoving,
  type HandoffTrackable,
} from "./queue-handoff";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  HTMLElement.prototype.scrollTo = () => {};
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  session: { machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code", status: "working", state: "working", assistant: true, capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true }, queued: [] } as Session,
  send: undefined as undefined | ((out: { text: string; images: [] }) => Promise<boolean>),
  interrupt: undefined as undefined | (() => Promise<void> | void),
}));
const transcript = vi.hoisted(() => ({ items: [] as Item[], firstRead: true, loading: false, error: "", hasMore: false, streaming: "", streamEnded: false, streamEndedThrough: undefined as number | undefined }));
vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: ({ onSend, onStop, top }: { onSend: NonNullable<typeof captured.send>; onStop?: () => Promise<void> | void; top?: ReactNode }) => {
    captured.send = onSend;
    captured.interrupt = onStop;
    return <>{top}</>;
  },
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) =>
      select({ ...store.getState(), conn: "online", assistant: { ...store.getState().assistant, main: "c1" } as typeof store.getState extends never ? never : ReturnType<typeof store.getState>["assistant"], sessions: { hub: [captured.session] } }),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView } = await import("../shell/chat/ChatView");
const { QueuePanel } = await import("../shell/chat/QueuePanel");
const { preloadQueuePanel } = await import("../shell/chat/QueueStrip");
const { configureMessageFeedback, resetMessageFeedback } = await import("../../lib/message-send");
const { outboxKey, resetOutboxClaimsForTests, resetRestoredForTests, SENT_GRACE_MS } = await import("../../lib/outbox");
const { setOutbox } = await import("../../lib/store");
await preloadQueuePanel();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("queue-handoff pure transitions", () => {
  const entry = (id: string, raw: string, extra: Partial<HandoffTrackable> = {}): HandoffTrackable => ({
    id, raw, at: 1_000, queueing: true, posting: false, ...extra,
  });

  it("keeps queueAccepted visible as handoff the instant session.queued empties", () => {
    const p1 = acceptQueuedIds([entry("m1", "Check comments")], ["m1"])[0];
    const inQueue = partitionPendingForRender([p1], ["Check comments"], "working");
    expect(inQueue.optimisticQueue).toHaveLength(0);
    expect(inQueue.shownPending).toHaveLength(0);
    expect(inQueue.inQueueIds.has("m1")).toBe(true);

    // Server dequeues before items echoes: zero gap even in the same render frame.
    const handedOff = partitionPendingForRender([p1], [], "working");
    expect(handedOff.shownPending.map((p) => p.id)).toEqual(["m1"]);
    expect(handedOff.inQueueIds.size).toBe(0);

    const { nextPending, promotedIds } = promoteDequeuedToHandoff([p1], [], 25_000);
    expect(promotedIds).toEqual(["m1"]);
    expect(nextPending[0]).toMatchObject({ id: "m1", handoff: true, queueAccepted: false, queueing: false, queued: false, acceptedAt: 25_000 });
  });

  it("handles duplicate queued texts FIFO (tail remains claimed) and prevents removing entries from stealing claims", () => {
    const items = acceptQueuedIds([entry("m1", "same"), entry("m2", "same")], ["m1", "m2"]);
    // FIFO dequeues the oldest entry (m1); newer tail entry (m2) stays in ownQueued.
    const oneLeft = partitionPendingForRender(items, ["same"], "working");
    expect(oneLeft.inQueueIds.has("m2")).toBe(true);
    expect(oneLeft.inQueueIds.has("m1")).toBe(false);
    expect(oneLeft.shownPending.map((p) => p.id)).toEqual(["m1"]);
    const dequeued = promoteDequeuedToHandoff(items, ["same"], 25_000);
    expect(dequeued.promotedIds).toEqual(["m1"]);

    // While m2 is being removed, m2 must not consume the remaining slot needed by m1.
    const removingTail = setQueuedRemoving(items, "m2", true);
    expect(promoteDequeuedToHandoff(removingTail, ["same"], 5_000).promotedIds).toEqual([]);
    const withdrawn = removeWithdrawnQueuedIds(removingTail, ["m2"]);
    expect(withdrawn.map((p) => p.id)).toEqual(["m1"]);
  });

  it("makes an unconfirmed queue receipt eligible to expire while keeping one visible owner", () => {
    const unconfirmed = entry("unconfirmed", "Missing from queue", { queued: true });
    const posting = entry("posting", "Still posting", { posting: true });
    const accepted = entry("accepted", "On the server", { queued: true, queueAccepted: true });
    const pending = [unconfirmed, posting, accepted];
    const ownQueued = [accepted.raw];
    const idle = partitionPendingForRender(pending, ownQueued, "idle");
    expect(idle.expiringPending).toEqual([unconfirmed]);
    expect(idle.optimisticQueue).toEqual([unconfirmed, posting]);
    expect(idle.shownPending).toEqual([]);
    expect(partitionPendingForRender(pending, ownQueued, "idle")).toEqual(idle);
    expect(partitionPendingForRender(pending, ownQueued, "working").expiringPending).toEqual([]);
  });

  it("excludes relayed rows when computing own queued slice", () => {
    expect(ownQueuedSlice({ queued: ["mine", "relay"], queued_relayed: 1 })).toEqual(["mine"]);
    expect(ownQueuedSlice(undefined)).toEqual([]);
  });
});

describe("ChatView queue-to-turn handoff continuity", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    transcript.items = [];
    transcript.firstRead = true;
    transcript.streaming = "";
    captured.send = undefined;
    captured.interrupt = undefined;
    resetOutboxClaimsForTests();
    resetRestoredForTests();
    setOutbox(outboxKey("hub", "c1"), []);
    resetMessageFeedback();
    localStorage.clear();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("expires an unconfirmed queue receipt in an idle chat with an empty queue and no transcript echo", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => Response.json(
      String(url).endsWith("/messages") ? { queued: true } : {},
    )));
    captured.session = {
      ...captured.session,
      state: "working", status: "working", failure_reason: undefined, queued: [],
    };
    const render = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    const text = "Queued without a matching echo";
    await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
    expect(host.querySelector("[data-queue-row]")?.textContent).toContain(text);

    captured.session = { ...captured.session, state: "idle", status: "idle" };
    await act(async () => render());
    await act(async () => { await vi.advanceTimersByTimeAsync(SENT_GRACE_MS - 1); });
    expect(host.querySelector("[data-queue-row]")?.textContent).toContain(text);

    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(host.querySelector("[data-queue-panel]")).toBeNull();
    expect(host.querySelector("[data-outbox] [data-in-doubt='unknown']")).not.toBeNull();
    expect(host.querySelector("[data-user-bubble]")?.textContent).toContain(text);
  });

  it("promotes dequeued queued sends back to UserBubble with Processing before late transcript echo", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response(JSON.stringify({ queued: true }), { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
      queued: [],
    } as Session;
    const render = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    const text = "Check my queued comments";
    await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
    const req = fetchMock.mock.calls.find(([url]) => String(url).endsWith("/messages"))!;
    const msgId = JSON.parse(String(req[1]?.body)).client_msg_id as string;

    captured.session = { ...captured.session, state: "idle", status: "idle" };
    await act(async () => render());
    await act(async () => { await vi.advanceTimersByTimeAsync(SENT_GRACE_MS - 1); });

    // Queue ownership confirmed just before the deadline keeps the pending send available for handoff.
    captured.session = { ...captured.session, queued: [text] };
    await act(async () => render());
    await act(async () => { await vi.advanceTimersByTimeAsync(2); });
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(0);

    // The same full row with a failed queue read is not a dequeue.
    const verified = { ...captured.session, agent: "codex", state: "working", status: "working",
      capabilities: { ...captured.session.capabilities, queue_revision: "original" } } as Session;
    captured.session = { ...verified, queued: undefined,
      capabilities: { ...verified.capabilities, queue_revision: undefined, queue_unverified: true } };
    await act(async () => render());
    await act(async () => { await vi.advanceTimersByTimeAsync(SENT_GRACE_MS + 1); });
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
    expect(host.querySelector("[data-send-now], [data-queue-delete], [data-queue-edit], [data-user-bubble], [data-in-doubt]")).toBeNull();
    captured.session = verified;
    await act(async () => render());
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
    expect(host.querySelector("[data-user-bubble]")).toBeNull();

    // Server shifts queue and spends seconds preparing turn before USER_INPUT echoes:
    // UserBubble + Processing feedback must appear immediately with zero blackout frame.
    captured.session = { ...captured.session, state: "working", status: "working", queued: [] };
    await act(async () => render());
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(1);
    expect(host.querySelector("[data-user-bubble]")?.textContent).toContain(text);
    expect(host.querySelector('[data-message-feedback="processing"]')).not.toBeNull();

    // Transcript finally echoes USER_INPUT with client_msg_id: settled to single shown bubble.
    transcript.items = [{ id: "u-echo#0", seq: 1, role: "user", kind: "text", text, client_msg_id: msgId, ts: new Date().toISOString() }];
    await act(async () => render());
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(1);
    expect(host.querySelector('[data-user-bubble][data-items="u-echo#0"]')).not.toBeNull();
  });

  it("shows UserBubble immediately instead of silent queue mode during a background supervision round", async () => {
    let resolvePost!: (res: Response) => void;
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      if (String(url).endsWith("/messages")) return await new Promise<Response>((resolve) => { resolvePost = resolve; });
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    transcript.items = [
      { id: "sup#0", seq: 1, role: "user", kind: "text", text: "Patrol task", injected: { kind: "system", state: "supervise", line: "@patrol" }, ts: new Date().toISOString() },
    ];
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
      queued: [],
    } as Session;
    const render = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    await act(async () => render());

    let sendDone = false;
    let sendPromise!: Promise<boolean>;
    await act(async () => {
      sendPromise = captured.send!({ text: "Check comments now", images: [] }).then((ok) => { sendDone = true; return ok; });
    });
    expect(sendDone).toBe(false);
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(1);
    expect(host.querySelector("[data-user-bubble]")?.textContent).toContain("Check comments now");

    await act(async () => {
      resolvePost(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
      expect(await sendPromise).toBe(true);
    });
  });

  it("calls onQueueRemoving and onQueueRemoved on Delete without resurrecting", async () => {
    const removing = vi.fn();
    const removed = vi.fn();
    const s = {
      machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code",
      agent: "claude", state: "working", status: "working",
      capabilities: { send: true, queue_edit: true },
      queued: ["First"],
    } as Session;
    const edit = vi.fn(async () => ({ queue: ["First"] }));
    await act(async () => root.render(
      <QueuePanel
        session={s}
        draftKey="qp-remove-test"
        canEdit
        pending={[{ id: "m1", raw: "First", before: [] }]}
        onEditQueue={edit}
        onQueueRemoving={removing}
        onQueueRemoved={removed}
      />,
    ));
    const delBtn = [...host.querySelectorAll("button")].find((b) => b.getAttribute("aria-label")?.toLowerCase().includes("delete") || b.title.toLowerCase().includes("delete"))!;
    expect(delBtn).toBeDefined();
    await act(async () => { delBtn.click(); });
    expect(removing).toHaveBeenCalledWith("m1", true);
    expect(removed).toHaveBeenCalledWith(["m1"]);
  });

  it("never creates a failed bubble on late HTTP error after Session.queued accepted the message", async () => {
    let rejectPost!: (err: unknown) => void;
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      if (String(url).endsWith("/messages")) {
        return await new Promise<Response>((_resolve, reject) => { rejectPost = reject; });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
      queued: [],
    } as Session;
    const render = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    let sendResult: boolean | undefined;
    let sendPromise!: Promise<boolean>;
    await act(async () => {
      sendPromise = captured.send!({ text: "Queued via WS first", images: [] }).then((ok) => { sendResult = ok; return ok; });
    });

    captured.session = { ...captured.session, queued: ["Queued via WS first"] };
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);

    await act(async () => {
      rejectPost(new Error("late HTTP timeout"));
      await sendPromise;
    });
    expect(sendResult).toBe(true);
    expect(host.querySelector('[data-send-state="failed"]')).toBeNull();
    expect(host.querySelector("[data-outbox]")).toBeNull();
  });

  it("drops queued entries without promoting phantom bubbles when interrupt clears the queue", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      if (String(url).endsWith("/messages")) return new Response(JSON.stringify({ queued: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
      queued: [],
    } as Session;
    const render = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    await act(async () => { expect(await captured.send!({ text: "Queued before interrupt", images: [] })).toBe(true); });
    captured.session = { ...captured.session, queued: ["Queued before interrupt"] };
    await act(async () => render());
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);

    await act(async () => { await captured.interrupt!(); });
    captured.session = { ...captured.session, queued: [], state: "idle", status: "idle" };
    await act(async () => render());

    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(0);
    expect(host.querySelector("[data-message-feedback]")).toBeNull();
  });

  it("clears handoff Processing feedback immediately when user interrupts before transcript echo", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      if (String(url).endsWith("/messages")) return new Response(JSON.stringify({ queued: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
      queued: [],
    } as Session;
    const render = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    await act(async () => { expect(await captured.send!({ text: "Queued then interrupted during handoff", images: [] })).toBe(true); });
    captured.session = { ...captured.session, queued: ["Queued then interrupted during handoff"] };
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);

    captured.session = { ...captured.session, queued: [] };
    await act(async () => render());
    expect(host.querySelector('[data-message-feedback="processing"]')).not.toBeNull();

    await act(async () => { await captured.interrupt!(); });
    captured.session = { ...captured.session, state: "idle", status: "idle" };
    await act(async () => render());

    expect(host.querySelector("[data-message-feedback]")).toBeNull();
  });

  it("clears handoff Processing feedback immediately on session failure or idle completion before echo", async () => {
    let notifySession!: () => void;
    configureMessageFeedback({
      getSession: (mid, sid) => (mid === "hub" && sid === "c1" ? captured.session : undefined),
      onHubEvent: () => {},
      send: vi.fn(),
      subscribe: (fn) => { notifySession = fn; return () => {}; },
      receiptsAllowed: () => true,
    });
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      if (String(url).endsWith("/messages")) return new Response(JSON.stringify({ queued: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Main", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
      queued: [],
    } as Session;
    const render = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    await act(async () => { expect(await captured.send!({ text: "Queued then failed during setup", images: [] })).toBe(true); });
    captured.session = { ...captured.session, queued: ["Queued then failed during setup"] };
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    captured.session = { ...captured.session, queued: [] };
    await act(async () => render());
    expect(host.querySelector('[data-message-feedback="processing"]')).not.toBeNull();

    captured.session = { ...captured.session, state: "idle", status: "idle", failure_reason: "setup failed" } as Session;
    await act(async () => {
      notifySession();
      render();
    });

    expect(host.querySelector("[data-message-feedback]")).toBeNull();
  });

  it("drops ghost bubble and Processing feedback when a queued Codex message is deleted externally (#32509)", async () => {
    const fetchMock = vi.fn(async (url: string | URL | Request, _init?: RequestInit) => {
      if (String(url).endsWith("/messages")) {
        return new Response(JSON.stringify({ queued: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Codex", cwd: "/code",
      agent: "codex", state: "working", status: "working",
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
      queued: [],
    } as Session;
    const render = () => root.render(<ChatView mid="hub" sid="c1" />);
    await act(async () => render());
    await act(async () => { await vi.dynamicImportSettled(); });

    const text = "Queued follow-up deleted in Codex App";
    await act(async () => { expect(await captured.send!({ text, images: [] })).toBe(true); });
    const req = fetchMock.mock.calls.find(([url]) => String(url).endsWith("/messages"))!;
    const msgId = JSON.parse(String(req[1]?.body)).client_msg_id as string;

    // Enters Codex's native queue while the current turn is running.
    captured.session = { ...captured.session, queued: [text] };
    await act(async () => render());
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(0);

    // User deletes it inside Codex App: first the queue clears (promoting to handoff briefly),
    // then node confirms departure via withdrawn_queued_ids (case-insensitive UUID match).
    captured.session = { ...captured.session, queued: [] };
    await act(async () => render());
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(1);
    expect(host.querySelector('[data-message-feedback="processing"]')).not.toBeNull();

    captured.session = { ...captured.session, queued: [], withdrawn_queued_ids: [msgId.toUpperCase()] };
    await act(async () => render());
    expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-user-bubble]")).toHaveLength(0);
    expect(host.querySelector("[data-message-feedback]")).toBeNull();
  });
});

describe("withWaitingInputs", () => {
  const waiting = [{ client_msg_id: "here", text: "A" }, { client_msg_id: "elsewhere", text: "B" }];
  const here = { id: "here", raw: "A", posting: false }, typed = { id: "typed", raw: "T", posting: false }, next = { id: "next", raw: "N", posting: true };

  it("lists what waits from another device, between what was typed and what is being sent", () => {
    expect(withWaitingInputs([typed, here, next], waiting, new Set(["typed", "here", "next"])).map((p) => [p.id, p.raw]))
      .toEqual([["typed", "T"], ["here", "A"], ["elsewhere", "B"], ["next", "N"]]);
  });

  it("marks a local row named by the server's waiting list as queued and adds nothing already drawn or taken back", () => {
    const own = [typed, here];
    const marked = withWaitingInputs(own, waiting, new Set(["here", "elsewhere"]));
    expect(marked.map((p) => [p.id, p.raw, "queued" in p ? p.queued : undefined])).toEqual([["typed", "T", undefined], ["here", "A", true]]);
    expect("queued" in here).toBe(false);
    expect(withWaitingInputs(own, [{ client_msg_id: "elsewhere", text: "B" }], new Set(["here", "elsewhere"]))).toBe(own);
    expect(withWaitingInputs(own, undefined, new Set())).toBe(own);
  });
});
