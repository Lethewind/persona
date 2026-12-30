// @vitest-environment jsdom
// Web reload/reconnect queue recovery regressions (#44284): keep confirmed-queued follow-ups stable in order near
// the composer across delayed/missing snapshots, distinguish summary vs authoritative dequeue, scope positive queue
// evidence to account/machine/conversation, bound reconciliation, and surface real cancellations and failures.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";
import { matchesQueuedEntry } from "./queue-match";
import {
  isAuthoritativeQueueSnapshot,
  isQueueSurfaceVisible,
  partitionRestoredQueued,
  QUEUE_RESTORE_MAX_ONLINE_CAP_MS,
  QUEUE_RESTORE_MAX_WAIT_MS,
  resetQueueRestoreWait,
  syncQueueRestoreWait,
} from "./queue-handoff";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null, step: null, blocked: undefined, dialog: null, help() {}, confirm() {} }),
  ReadinessCard: () => null,
  ChatOnlyNote: () => null,
  FailureCard: () => null,
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
  TaskDock: () => null,
  TaskQuestions: () => null,
}));

const store = await import("../../lib/store");
const { setPairedToken, setToken } = await import("../../lib/api");
const outbox = await import("../../lib/outbox");
const { initI18n, t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { resetMessageFeedback } = await import("../../lib/message-send");
const { loadPages } = await import("../../lib/lazy-page");
const { preloadQueuePanel } = await import("../shell/chat/QueueStrip");
const { SESSIONS_LOOKUP_FEATURE } = await import("../../lib/runtime-list");
await Promise.all([
  initI18n("en"),
  loadPages(),
  preloadQueuePanel(),
  import("../../lib/outbox-receipts"),
  import("../../lib/feed-cache-idb"),
  import("../../lib/transcript-reconcile"),
  import("./carry-over"),
]);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const NOW = Date.parse("2026-01-02T03:05:00Z");
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

describe("queue-restore pure helpers", () => {
  it("matches video-only, file-only, stand-in caption, and pre-hydration imageCount entries", () => {
    const videoTag = '<persona-file kind="video" path="/tmp/clip.mp4" name="clip.mp4" size="2048" duration="4"/>';
    expect(matchesQueuedEntry(videoTag, { raw: videoTag })).toBe(true);
    expect(matchesQueuedEntry(`${videoTag}\n请看视频`, { raw: videoTag })).toBe(true);
    expect(matchesQueuedEntry("<attached_images>\n/tmp/a.png\n</attached_images>\nCheck this", {
      raw: "Check this",
      images: [],
      imageCount: 1,
    })).toBe(true);
    expect(matchesQueuedEntry("<attached_images>\n/tmp/a.png\n</attached_images>", {
      raw: "",
      images: [],
      imageCount: 1,
    })).toBe(true);
    expect(matchesQueuedEntry("<attached_images>\n/tmp/a.png\n</attached_images>\nCheck this", {
      raw: "Check this",
      images: [],
      imageCount: 0,
    })).toBe(false);
  });

  it("distinguishes summary, loading, errored, and offline rows from authoritative snapshots", () => {
    const base = {
      online: true, noRow: false, hydrating: false,
      detailReady: true, detailLoading: false, detailError: false,
      detailLegacy: false, completeRow: true,
    };
    const fullRow = { waiting: undefined, unlisted: false, deleted: false, archived: false };
    expect(isAuthoritativeQueueSnapshot(fullRow, base)).toBe(true);
    expect(isAuthoritativeQueueSnapshot({ ...fullRow, waiting: true }, base)).toBe(false);
    expect(isAuthoritativeQueueSnapshot({ ...fullRow, waiting: false }, base)).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, detailLoading: true })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, detailReady: false })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, detailError: true })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, completeRow: false })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, online: false })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, completeRow: false, detailLegacy: true })).toBe(true);
  });

  it("partitions identical restored captions FIFO without letting dequeued head steal the tail slot", () => {
    const entries = [
      { id: "m1", text: "Same caption", images: [], at: 1_000, state: "sent" as const, queued: true as const },
      { id: "m2", text: "Same caption", images: [], at: 2_000, state: "sent" as const, queued: true as const },
    ];
    // Delayed snapshot: both remain unverified in chronological order.
    const delayed = partitionRestoredQueued(entries, [], { authoritative: false });
    expect(delayed.unverifiedRestored.map((e) => e.id)).toEqual(["m1", "m2"]);
    expect(delayed.dequeuedIds).toEqual([]);
    expect([...delayed.hiddenOutboxIds]).toEqual(["m2", "m1"]);

    // Authoritative FIFO dequeue leaves only the newer copy in ownQueued.
    const afterDequeue = partitionRestoredQueued(entries, ["Same caption"], { authoritative: true, fullQueued: ["Same caption"] });
    expect([...afterDequeue.verifiedIds]).toEqual(["m2"]);
    expect(afterDequeue.dequeuedIds).toEqual(["m1"]);
    expect(afterDequeue.unverifiedRestored).toEqual([]);
    expect(afterDequeue.unclaimedQueued).toEqual([]);
    expect(afterDequeue.hiddenOutboxIds.has("m1")).toBe(false);
    expect(afterDequeue.hiddenOutboxIds.has("m2")).toBe(true);

    // When QueueStrip cannot mount (`canShowQueueSurface: false`), neither verified nor unverified entries are hidden.
    const hiddenSurfaceDelayed = partitionRestoredQueued(entries, [], { authoritative: false, canShowQueueSurface: false });
    expect(hiddenSurfaceDelayed.unverifiedRestored.map((e) => e.id)).toEqual(["m1", "m2"]);
    expect(hiddenSurfaceDelayed.hiddenOutboxIds.size).toBe(0);
    const hiddenSurfaceVerified = partitionRestoredQueued(entries, ["Same caption", "Same caption"], {
      authoritative: true,
      canShowQueueSurface: false,
      fullQueued: ["Same caption", "Same caption"],
    });
    expect([...hiddenSurfaceVerified.verifiedIds].sort()).toEqual(["m1", "m2"]);
    expect(hiddenSurfaceVerified.hiddenOutboxIds.size).toBe(0);
  });

  it("pauses restore wait while offline, grants a full bounded window on reconnect, and caps repeated flaps", () => {
    let wait = resetQueueRestoreWait();
    // Offline reload for 2 minutes burns 0 ms and schedules no degradation.
    let step = syncQueueRestoreWait(wait, { active: true, online: false, now: 10_000 });
    expect(step.remainingMs).toBeNull();
    step = syncQueueRestoreWait(step.next, { active: true, online: false, now: 130_000 });
    expect(step.remainingMs).toBeNull();
    expect(step.next.onlineElapsedMs).toBe(0);

    // Reconnect starts a full 30s online window.
    step = syncQueueRestoreWait(step.next, { active: true, online: true, now: 130_000 });
    expect(step.remainingMs).toBe(QUEUE_RESTORE_MAX_WAIT_MS);
    // 10s online leaves 20s remaining.
    step = syncQueueRestoreWait(step.next, { active: true, online: true, now: 140_000 });
    expect(step.remainingMs).toBe(QUEUE_RESTORE_MAX_WAIT_MS - 10_000);
    // Going offline pauses and accumulates only the 10s online streak.
    step = syncQueueRestoreWait(step.next, { active: true, online: false, now: 140_000 });
    expect(step.remainingMs).toBeNull();
    expect(step.next.onlineElapsedMs).toBe(10_000);
    // Staying offline another 90s does not burn budget; reconnecting gets a fresh 30s window.
    step = syncQueueRestoreWait(step.next, { active: true, online: true, now: 230_000 });
    expect(step.remainingMs).toBe(QUEUE_RESTORE_MAX_WAIT_MS);

    // Repeated flaps still terminate once cumulative online time reaches QUEUE_RESTORE_MAX_ONLINE_CAP_MS.
    wait = { onlineSince: null, onlineElapsedMs: QUEUE_RESTORE_MAX_ONLINE_CAP_MS };
    step = syncQueueRestoreWait(wait, { active: true, online: true, now: 300_000 });
    expect(step.remainingMs).toBe(0);
  });

  it("computes queue surface visibility from every real QueueStrip mount condition", () => {
    const base = {
      showQueueStrip: true,
      hasSession: true,
      short: false,
      pickerOpen: false,
      composerLockedByHistory: false,
      takeover: false,
      readOnlySession: false,
      readOnlyContinue: false,
      childReadOnly: false,
      readOnlyTakeover: false,
    };
    expect(isQueueSurfaceVisible(base)).toBe(true);
    expect(isQueueSurfaceVisible({ ...base, showQueueStrip: false })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, hasSession: false })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, pickerOpen: true })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, composerLockedByHistory: true })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, takeover: true })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, readOnlySession: true })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, readOnlyContinue: true })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, childReadOnly: true })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, readOnlyTakeover: true })).toBe(false);
    // Landscape short bar mounts queue in dockAbove unless picker or history lock hides dockAbove.
    expect(isQueueSurfaceVisible({ ...base, short: true, readOnlySession: true, takeover: true })).toBe(true);
    expect(isQueueSurfaceVisible({ ...base, short: true, pickerOpen: true })).toBe(false);
    expect(isQueueSurfaceVisible({ ...base, short: true, composerLockedByHistory: true })).toBe(false);
  });
});

describe("ChatView Web queue recovery across reload and reconnect (#44284)", () => {
  let host: HTMLDivElement;
  let root: Root;
  let hub: SyncHub;
  let stopRechecks: () => void;
  let messagePosts: { id: string; text: string; images?: unknown[] }[];
  let detailCalls: number;
  let detailResponse: () => Promise<Response>;
  let receiptResponse: (id: string) => Response | Promise<Response>;
  let currentQueued: string[];
  let currentState: "working" | "idle";
  let seq: number;

  const baseQuestion = (): Item => ({
    id: "u-base#0", seq: 10, role: "user", kind: "text",
    text: "Run the long verification task.", ts: new Date(NOW - 120_000).toISOString(),
  });

  const completeRow = (over: Partial<Session> = {}): Session => ({
    machine_id: MID,
    session_id: SID,
    title: "Main",
    cwd: "/code",
    agent: "claude",
    assistant: true,
    status: currentState,
    state: currentState,
    updated_at: new Date(Date.now()).toISOString(),
    capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    queued: currentQueued.length ? [...currentQueued] : undefined,
    ...over,
  });

  const summaryRow = (over: Partial<Session> = {}): Session => ({
    machine_id: MID,
    session_id: SID,
    title: "Main",
    cwd: "/code",
    agent: "claude",
    assistant: true,
    status: currentState,
    state: currentState,
    waiting: currentState === "working",
    updated_at: new Date(Date.now()).toISOString(),
    capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    ...over,
  });

  async function settle(ms = 0) {
    for (let i = 0; i < 5; i++) {
      await act(async () => { await vi.advanceTimersByTimeAsync(i === 0 ? ms : 20); });
    }
    await act(async () => { await vi.dynamicImportSettled(); });
    for (let i = 0; i < 3; i++) {
      await act(async () => { await vi.advanceTimersByTimeAsync(20); });
    }
  }

  async function mountChat(sid = SID, assistant = true) {
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={sid} assistant={assistant} />));
    await settle(100);
  }

  async function setupChat(opts: {
    initialSummaryOnly?: boolean;
    initialMissingRow?: boolean;
    sid?: string;
    offline?: boolean;
    readOnlySession?: boolean;
    assistant?: boolean;
    rowOverride?: Partial<Session>;
  } = {}) {
    const sid = opts.sid ?? SID;
    const isAssistant = opts.assistant ?? true;
    const chat: SyncCase = {
      name: "queue_restore", description: "", chat: { machine_id: MID, session_id: sid, assistant: isAssistant }, devices: ["a"],
      start: {
        hub: {
          history: "h1",
          lines: [baseQuestion()],
          to_seq: 10,
          interactions: [],
          session: { state: currentState },
          event_stream: "e1",
          event_seq: 0,
        },
      },
      steps: [],
      end: {},
    };
    hub = new SyncHub(chat, "a");
    FakeSocket.hub = hub;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const op = /\/ops\/([^/?]+)$/.exec(url)?.[1];
      if (op) return receiptResponse(op);
      if (url.includes("/sessions?") && url.includes("summary=0")) {
        detailCalls++;
        return detailResponse();
      }
      if (url.endsWith("/messages")) {
        const body = JSON.parse(String(init?.body)) as { client_msg_id: string; text: string; images?: unknown[] };
        messagePosts.push({ id: body.client_msg_id, text: body.text, images: body.images });
        return json({ ok: true, queued: true });
      }
      return hub.fetch(input, init);
    });
    if (opts.offline) {
      await act(async () => { store.disconnect(); });
      await settle(50);
    } else {
      await act(async () => { store.connect(); });
      await settle(50);
    }
    // Enable sessions_lookup so exact detail fetch drives complete row authoritative status.
    await act(async () => {
      const row = opts.initialSummaryOnly
        ? summaryRow({ session_id: sid, assistant: isAssistant, ...opts.rowOverride })
        : completeRow({ session_id: sid, assistant: isAssistant, ...opts.rowOverride });
      store.applyCompleteSessions([], [], {});
      if (opts.readOnlySession) {
        (store.getState() as { readOnlySession: boolean }).readOnlySession = true;
      }
      if (opts.initialMissingRow) {
        store.patchAssistant({
          machine_id: MID,
          main: sid,
          conversations: [],
        } as unknown as Parameters<typeof store.patchAssistant>[0]);
        store.getState().sessions[MID] = [];
      } else if (opts.initialSummaryOnly) {
        // Seed summary row into assistant conversations (no complete-row mark, `waiting` boolean present).
        if (isAssistant) {
          store.patchAssistant({
            machine_id: MID,
            main: sid,
            conversations: [row],
          } as unknown as Parameters<typeof store.patchAssistant>[0]);
        }
        // Replace machine sessions with the summary row only.
        store.getState().sessions[MID] = [row];
      } else {
        store.applyCompleteSessions([row]);
      }
      const cur = store.getState().features;
      (store.getState() as { features: string[] }).features = cur.includes(SESSIONS_LOOKUP_FEATURE) ? cur : [...cur, SESSIONS_LOOKUP_FEATURE];
    });
    await mountChat(sid, isAssistant);
  }

  async function reloadChat(opts: Parameters<typeof setupChat>[0] = {}) {
    await act(async () => root.unmount());
    store.disconnect();
    store.reset();
    outbox.resetRestoredForTests();
    resetMessageFeedback();
    resetStalePullsForTests();
    await setupChat(opts);
  }

  async function sendFromComposer(text: string) {
    const box = host.querySelector<HTMLTextAreaElement>("[data-composer-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
      box.dispatchEvent(new Event("input", { bubbles: true }));
      box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await settle(50);
  }

  const queueRows = () => [...host.querySelectorAll<HTMLElement>("[data-queue-row]")].map((el) => el.textContent?.trim() ?? "");
  const outboxIds = () => [...host.querySelectorAll<HTMLElement>("[data-outbox]")].map((el) => el.dataset.outbox ?? "");

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
    vi.setSystemTime(NOW);
    vi.stubGlobal("WebSocket", FakeSocket);
    localStorage.clear();
    sessionStorage.clear();
    outbox.resetRestoredForTests();
    resetMessageFeedback();
    resetStalePullsForTests();
    setToken("tok-account-a");
    messagePosts = [];
    detailCalls = 0;
    currentQueued = [];
    currentState = "working";
    seq = 12;
    detailResponse = async () => json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-1", total: 1 });
    receiptResponse = (id) => json({
      id, kind: "message", state: "done", model_input: "unconfirmed",
      created_at: new Date(NOW).toISOString(),
      target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
      result: { status: 200, body: btoa(JSON.stringify({ ok: true, queued: true })) },
    });
    stopRechecks = outbox.startOutboxRechecks();
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(async () => {
    stopRechecks();
    await act(async () => root?.unmount());
    store.disconnect();
    store.reset();
    outbox.resetRestoredForTests();
    resetMessageFeedback();
    resetStalePullsForTests();
    host.remove();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("keeps two >60s confirmed-queued follow-ups (image + video refs) in order near the composer across delayed snapshot reload, with no Waiting-to-be-read bubbles or unsafe controls", async () => {
    const imgFollowUp = "<attached_images>\n/tmp/shot.png\n</attached_images>\nCheck the screenshot details";
    const videoFollowUp = '<persona-file kind="video" path="/tmp/demo.mp4" name="demo.mp4" size="4096" duration="6"/>\nReview this screen recording';

    await setupChat();
    await sendFromComposer(imgFollowUp);
    await sendFromComposer(videoFollowUp);
    expect(messagePosts).toHaveLength(2);
    currentQueued = [imgFollowUp, videoFollowUp];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // Turn runs past SENT_GRACE_MS (90s > 60s), then browser reloads while exact detail lookup is delayed
    // and only a summary row (without `queued`) is available.
    await settle(90_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    const postsBeforeReload = messagePosts.length;

    await reloadChat({ initialSummaryOnly: true });
    await settle(500); // Allow receipt watcher to check /ops/{id} -> state: "done", unread

    // Both follow-ups remain in order near the composer, never jumping to Waiting-to-be-read bubbles.
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain("Check the screenshot details");
    expect(queueRows()[1]).toContain("Review this screen recording");
    expect(host.querySelector('[data-queue-mark="photo"]')).not.toBeNull();
    expect(host.querySelector('[data-queue-mark="video"]')).not.toBeNull();
    expect(outboxIds()).toEqual([]);
    expect(host.textContent).not.toContain(t("lib-outbox.delivered_waiting_echo"));
    expect(host.textContent).not.toContain(t("lib-outbox.delivered_unread"));

    // While unverified, no Edit / Delete / Send now controls target stale or unverified rows.
    expect(host.querySelector("[data-queue-edit]")).toBeNull();
    expect(host.querySelector("[data-queue-delete]")).toBeNull();
    expect(host.querySelector("[data-send-now]")).toBeNull();
    // Read-only reconciliation: zero blind replay POSTs.
    expect(messagePosts).toHaveLength(postsBeforeReload);

    // Delayed authoritative complete row arrives with both queued items.
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-2", total: 1 }));
    });
    await settle(100);

    // Still exactly 2 rows in order, 0 outbox bubbles, and verified row controls are now enabled.
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain("Check the screenshot details");
    expect(queueRows()[1]).toContain("Review this screen recording");
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(2);
    expect(host.querySelectorAll("[data-queue-delete]")).toHaveLength(2);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
  });

  it("keeps a claimed Codex row through an unverified full snapshot past 60s and hands off only on a verified drain", async () => {
    const text = "Follow up after the long turn";
    const row = (unverified = false) => completeRow({
      agent: "codex",
      queued: unverified || !currentQueued.length ? undefined : [...currentQueued],
      capabilities: { ...completeRow().capabilities, queue_unverified: unverified, queue_revision: unverified ? undefined : "r1" },
    });
    await setupChat({ rowOverride: row() });
    await sendFromComposer(text);
    const id = messagePosts[0].id;
    currentQueued = [text];
    await act(async () => store.applyCompleteSessions([row()]));
    await settle(50);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();

    await act(async () => store.applyCompleteSessions([row(true)]));
    await settle(50);
    expect(queueRows()).toHaveLength(1);
    detailResponse = async () => json({ sessions: [row(true)], remove: [], has_more: false, revision: "unknown", total: 1 });
    await reloadChat({ rowOverride: row(true) });
    await settle(65_000);
    expect(queueRows()).toHaveLength(1);
    expect(queueRows()[0]).toContain(text);
    expect(outboxIds()).toEqual([]);
    expect(host.textContent).not.toContain(t("lib-outbox.delivered_waiting_echo"));
    expect(host.querySelector("[data-send-now], [data-queue-edit], [data-queue-delete]")).toBeNull();

    await act(async () => store.applyCompleteSessions([row()]));
    await settle(50);
    expect(queueRows()).toHaveLength(1);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
    currentQueued = [];
    await act(async () => store.applyCompleteSessions([row()]));
    await settle(50);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([id]);
    expect(messagePosts).toHaveLength(1);
  });

  it.each([
    { phase: "append", reload: false, partial: ["B"] },
    { phase: "append", reload: true, partial: ["B"] },
    { phase: "handoff", reload: false, partial: [] },
    { phase: "handoff", reload: true, partial: [] },
  ])("keeps A claimed through Codex $phase until a verified drain (reload=$reload)", async ({ phase, reload, partial }) => {
    const row = (queued: string[], unknown = false) => completeRow({
      agent: "codex",
      queued: queued.length ? queued : undefined,
      capabilities: {
        ...completeRow().capabilities,
        queue_unverified: unknown,
        queue_revision: unknown ? undefined : queued.join("-"),
      },
    });
    await setupChat({ rowOverride: row([]) });
    await sendFromComposer("A");
    const id = messagePosts[0].id;
    await act(async () => store.applyCompleteSessions([row(["A"])]));
    await settle(50);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
    if (phase === "append") {
      await act(async () => store.applyCompleteSessions([row([], true)]));
      await settle(50);
    }
    const pending = row(partial, true);
    detailResponse = async () => json({ sessions: [pending], remove: [], has_more: false, revision: "pending", total: 1 });
    if (reload) await reloadChat({ rowOverride: pending });
    else await act(async () => store.applyCompleteSessions([pending]));
    await settle(65_000);
    expect(outboxIds()).toEqual([]);
    expect(queueRows()).toHaveLength(1 + partial.length);
    expect(queueRows().some((text) => text.includes("A"))).toBe(true);
    expect(host.querySelector("[data-send-now], [data-queue-edit], [data-queue-delete]")).toBeNull();
    expect(host.textContent).not.toContain(t("lib-outbox.delivered_waiting_echo"));

    await act(async () => store.applyCompleteSessions([row(["A", ...partial])]));
    await settle(50);
    expect(queueRows()).toHaveLength(1 + partial.length);
    expect(queueRows()[0]).toContain("A");
    if (partial.length) expect(queueRows()[1]).toContain("B");
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
    expect(outboxIds()).toEqual([]);

    await act(async () => store.applyCompleteSessions([row(partial)]));
    await settle(50);
    expect(queueRows()).toHaveLength(partial.length);
    if (reload) expect(outboxIds()).toEqual([id]);
    else expect(host.querySelector('[data-message-feedback="processing"]')).not.toBeNull();

    const echo: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: "A", client_msg_id: id, ts: new Date(Date.now()).toISOString() };
    hub.apply({ append: [echo] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo], history: hub.truth.history, from_seq: echo.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll(`[data-user-bubble][data-items="${echo.id}"]`)).toHaveLength(1);
    expect(messagePosts).toHaveLength(1);
  });

  it("handles identical captions, rapid add during delayed restore, and FIFO dequeue-to-echo without duplication", async () => {
    const same = "Continue with the same check";
    await setupChat();
    await sendFromComposer(same);
    await settle(10);
    await sendFromComposer(same);
    const [firstId, secondId] = messagePosts.map((p) => p.id);
    currentQueued = [same, same];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later with a delayed queue snapshot.
    await settle(75_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialSummaryOnly: true });
    await settle(300);

    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // Rapidly add a third follow-up while the snapshot is still delayed.
    const third = "Third rapid follow-up";
    await sendFromComposer(third);
    const thirdId = messagePosts.at(-1)!.id;
    expect(queueRows()).toHaveLength(3);
    expect(queueRows()[0]).toContain(same);
    expect(queueRows()[1]).toContain(same);
    expect(queueRows()[2]).toContain(third);

    // Authoritative complete snapshot confirms all three.
    currentQueued = [same, same, third];
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-3", total: 1 }));
    });
    await settle(100);
    expect(queueRows()).toHaveLength(3);
    expect(outboxIds()).toEqual([]);

    // Authoritative FIFO dequeue removes the first identical follow-up before its transcript echo lands.
    currentQueued = [same, third];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([firstId]);
    // Smooth handoff: no Check / error alert while waiting for echo.
    expect(host.querySelector(`[data-outbox="${firstId}"] [role="alert"]`)).toBeNull();
    expect(host.querySelector(`[data-outbox="${firstId}"] [role="status"]`)).toBeNull();

    // First follow-up echoes into the transcript -> shown once, 0 outbox bubbles, 2 rows still queued.
    const echo1: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: same, client_msg_id: firstId, ts: new Date(Date.now()).toISOString() };
    hub.apply({ append: [echo1] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo1], history: hub.truth.history, from_seq: echo1.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(outboxIds()).toEqual([]);
    expect(queueRows()).toHaveLength(2);
    expect(host.querySelectorAll(`[data-user-bubble][data-items="${echo1.id}"]`)).toHaveLength(1);

    // Second and third dequeue and echo cleanly.
    currentQueued = [];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    const echo2: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: same, client_msg_id: secondId, ts: new Date(Date.now()).toISOString() };
    const echo3: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: third, client_msg_id: thirdId, ts: new Date(Date.now()).toISOString() };
    hub.apply({ append: [echo2, echo3] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo2, echo3], history: hub.truth.history, from_seq: echo2.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);
    expect([...host.querySelectorAll<HTMLElement>("[data-user-bubble]")].filter((el) => el.textContent?.includes(same))).toHaveLength(2);
    expect([...host.querySelectorAll<HTMLElement>("[data-user-bubble]")].filter((el) => el.textContent?.includes(third))).toHaveLength(1);
  });

  it("surfaces cancellation and definite failures immediately without hiding them in a restored queue", async () => {
    const cancelText = "Cancelled queued follow-up";
    const failText = "Failed queued follow-up";
    await setupChat();
    await sendFromComposer(cancelText);
    await sendFromComposer(failText);
    const [cancelId, failId] = messagePosts.map((p) => p.id);

    await settle(75_000);
    // Keep queue snapshot delayed while receipts report authoritative cancellation and definite failure.
    detailResponse = () => new Promise<Response>(() => {});
    receiptResponse = (id) => {
      if (id === cancelId) {
        return json({
          id, kind: "message", state: "done", model_input: "cancelled",
          created_at: new Date(NOW).toISOString(),
          target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
        });
      }
      return json({
        id, kind: "message", state: "failed",
        created_at: new Date(NOW).toISOString(),
        target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
        result: { status: 400, body: btoa(JSON.stringify({ error: "Session refused input", delivered: "none" })) },
      });
    };

    await reloadChat({ initialSummaryOnly: true });
    await settle(500);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds().sort()).toEqual([cancelId, failId].sort());
    expect(host.querySelector(`[data-outbox="${cancelId}"] [role="status"]`)?.textContent).toContain(t("lib-outbox.cancelled"));
    const failAlert = host.querySelector(`[data-outbox="${failId}"] [role="alert"]`);
    expect(failAlert?.textContent).toContain("Session refused input");
    expect([...failAlert!.querySelectorAll("button")].map((b) => b.textContent)).toContain(t("chat-outboxbubbles.retry"));
  });

  it("bounds automatic reconciliation when a queue snapshot never arrives so no phantom queue persists indefinitely", async () => {
    await setupChat();
    await sendFromComposer("Bounded reconciliation check");
    const postsBeforeReload = messagePosts.length;
    await settle(75_000);

    // Exact detail lookup keeps failing with 503; receipt stays done/unread.
    detailCalls = 0;
    detailResponse = async () => json({ error: "temporary outage" }, 503);
    await reloadChat({ initialSummaryOnly: true });
    await settle(500);

    // Initially held calmly in QueuePanel (read-only) while bounded reconciliation runs.
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Advance past QUEUE_RESTORE_MAX_WAIT_MS: bounded retries occurred, no blind POST replay,
    // and the unverified queue row exits to manual Check/Copy/Delete recovery.
    await settle(QUEUE_RESTORE_MAX_WAIT_MS + 1_000);
    expect(detailCalls).toBeGreaterThanOrEqual(2);
    expect(messagePosts).toHaveLength(postsBeforeReload);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toHaveLength(1);
    const statusButtons = [...host.querySelectorAll('[data-outbox] [role="status"] button')].map((b) => b.textContent);
    expect(statusButtons).toEqual([t("chat-outboxbubbles.check"), t("chat-outboxbubbles.copy"), t("chat-outboxbubbles.delete")]);
  });

  it("surfaces a 404 missing operation immediately instead of keeping a phantom queued row", async () => {
    await setupChat();
    await sendFromComposer("Never reached hub");
    const [missingId] = messagePosts.map((p) => p.id);
    await settle(75_000);

    detailResponse = () => new Promise<Response>(() => {});
    receiptResponse = () => json({ code: "not_found", error: "no such operation" }, 404);
    await reloadChat({ initialSummaryOnly: true });
    await settle(500);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([missingId]);
    const alert = host.querySelector(`[data-outbox="${missingId}"] [role="alert"]`);
    expect(alert?.textContent).toContain(t("lib-outbox.delivery_not_recorded"));
    expect([...alert!.querySelectorAll("button")].map((b) => b.textContent)).toContain(t("chat-outboxbubbles.retry"));
  });

  it("reconciles cleanly after reload when authoritative idle empty queue arrives and receipt confirms read", async () => {
    await setupChat();
    await sendFromComposer("Consumed while reloading");
    const [consumedId] = messagePosts.map((p) => p.id);
    await settle(75_000);

    // Reload while summary row still reports working and detail lookup is delayed.
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialSummaryOnly: true });
    await settle(400);
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Authoritative complete row arrives showing turn ended with empty queue, and receipt reports model read.
    currentState = "idle";
    currentQueued = [];
    receiptResponse = (id) => json({
      id, kind: "message", state: "done", model_input: "read",
      created_at: new Date(NOW).toISOString(),
      target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
    });
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-idle", total: 1 }));
    });
    await settle(400);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
    expect(localStorage.getItem(`outbox-msg:${MID}/${SID}/${consumedId}`)).toBeNull();
  });

  it("never infers queue membership from age alone for ordinary non-queued sends", async () => {
    const plainId = crypto.randomUUID();
    const oldAt = NOW - 90_000;
    localStorage.setItem(`outbox-msg:${MID}/${SID}/${plainId}`, JSON.stringify({
      id: plainId,
      text: "Plain non-queued message",
      at: oldAt,
      acceptedAt: oldAt,
      state: "sent",
      images: 0,
    }));

    detailResponse = () => new Promise<Response>(() => {});
    await setupChat({ initialSummaryOnly: true });
    await settle(500);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([plainId]);
  });

  it("scopes persisted positive queue evidence to account, machine, and conversation", async () => {
    await setupChat();
    await sendFromComposer("Account A private queued note");
    await settle(75_000);

    detailResponse = () => new Promise<Response>(() => {});

    // Different conversation on same account sees nothing.
    await reloadChat({ initialSummaryOnly: true, sid: "s2" });
    await settle(300);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);

    // Switching to Account B on the same (mid, sid) must not restore Account A's queued rows.
    await act(async () => setPairedToken("tok-account-b", "dev-account-b"));
    await reloadChat({ initialSummaryOnly: true, sid: SID });
    await settle(300);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);
  });

  it("hides an echoed restored row immediately before a stale queue refresh without early notice disappearance or duplicates", async () => {
    const first = "Same queued follow-up";
    const second = "Same queued follow-up";
    await setupChat();
    await sendFromComposer(first);
    await settle(10);
    await sendFromComposer(second);
    const [firstId] = messagePosts.map((p) => p.id);
    currentQueued = [first, second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later and receive the complete queue snapshot with both identical rows.
    await settle(75_000);
    await reloadChat();
    await settle(200);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // An injected/notice item tagged with firstId must NOT retire the queued row before a rendered user segment arrives.
    const notice: Item = {
      id: `n-${seq}#0`, seq: seq++, role: "user", kind: "text", text: "System notice",
      client_msg_id: firstId, injected: { kind: "system", state: "supervise", line: "Notice" },
      ts: new Date(Date.now()).toISOString(),
    };
    hub.apply({ append: [notice] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [notice], history: hub.truth.history, from_seq: notice.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // Now the real rendered user echo for firstId lands BEFORE the stale session.queued snapshot drops it.
    const echo1: Item = {
      id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: first,
      client_msg_id: firstId, ts: new Date(Date.now()).toISOString(),
    };
    hub.apply({ append: [echo1] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo1], history: hub.truth.history, from_seq: echo1.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(host.querySelectorAll(`[data-user-bubble][data-items="${echo1.id}"]`)).toHaveLength(1);
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Stale queue catches up to the remaining second row: still shown once with verified controls.
    currentQueued = [second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(1);
  });

  it("keeps restored confirmed-queued items visible instead of invisible when no session row has arrived yet", async () => {
    const first = "First while session missing";
    const second = "Second while session missing";
    await setupChat();
    await sendFromComposer(first);
    await settle(10);
    await sendFromComposer(second);
    const [firstId, secondId] = messagePosts.map((p) => p.id);
    currentQueued = [first, second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later while the main session row is completely absent (both summary and detail still pending).
    await settle(75_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialMissingRow: true });
    await settle(300);

    // QueueStrip cannot mount without a session row, so restored entries remain visible as plain sent bubbles
    // (never invisible and never degraded to Waiting-to-be-read / Check).
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([firstId, secondId]);
    expect(host.querySelector('[data-outbox] [role="status"], [data-outbox] [role="alert"]')).toBeNull();

    // Once the complete session row arrives, both move cleanly into QueueStrip with verified controls.
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-arrived", total: 1 }));
    });
    await settle(100);
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain(first);
    expect(queueRows()[1]).toContain(second);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(2);
  });

  it("keeps the socket alive via app_ping across >70s waits without spurious reconnect stripping queued evidence", async () => {
    const first = "Queued past 70s heartbeat";
    await setupChat();
    const initialSocket = hub.socket;
    await sendFromComposer(first);
    const [firstId] = messagePosts.map((p) => p.id);
    currentQueued = [first];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Advance well past the 70s quiet-socket threshold: app_ping + pong keeps the same socket open
    // so no spurious reconnect pushes an empty session row that would strip queued evidence before reload.
    await settle(85_000);
    expect(hub.socket).toBe(initialSocket);
    const keptRaw = localStorage.getItem(`outbox-msg:${MID}/${SID}/${firstId}`);
    expect(keptRaw).not.toBeNull();
    expect(JSON.parse(keptRaw!).queued).toBe(true);

    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialMissingRow: true });
    await settle(300);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([firstId]);
    expect(host.querySelector('[data-outbox] [role="status"], [data-outbox] [role="alert"]')).toBeNull();
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-alive", total: 1 }));
    });
    await settle(100);
    expect(queueRows()).toEqual([expect.stringContaining(first)]);
    expect(outboxIds()).toEqual([]);
  });

  it("does not exhaust bounded recovery wait while offline and grants a full bounded reconciliation window on reconnect (#44398)", async () => {
    const first = "Offline restored follow-up 1";
    const second = "Offline restored follow-up 2";
    await setupChat();
    await sendFromComposer(first);
    await settle(10);
    await sendFromComposer(second);
    const postsBeforeReload = messagePosts.length;
    currentQueued = [first, second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later while disconnected (`conn !== "online"`); stay offline past QUEUE_RESTORE_MAX_WAIT_MS (45s > 30s).
    await settle(75_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialSummaryOnly: true, offline: true });
    expect(store.getState().conn).not.toBe("online");

    await settle(QUEUE_RESTORE_MAX_WAIT_MS + 15_000);
    // Offline time must NOT clear queued evidence or degrade to Waiting-to-be-read / Check.
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain(first);
    expect(queueRows()[1]).toContain(second);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelector('[data-outbox] [role="status"], [data-outbox] [role="alert"]')).toBeNull();
    expect(host.querySelector("[data-queue-edit]")).toBeNull();
    expect(messagePosts).toHaveLength(postsBeforeReload);

    // Reconnect on a `sessions_lookup`-capable hub (only summary row available while exact detail lookup is delayed).
    // Must NOT degrade immediately at 0ms on reconnect; stays intact across 10s online wait.
    await act(async () => {
      hub.open = (s, resumed) => {
        s.readyState = 1;
        s.onopen?.();
        hub.socket = s;
        hub.push({
          type: "hello", server_version: "test", client_id: "c-a", hub_id: "hub1", hub_name: "Hub",
          features: ["client_msg_id", "client_ops", "send_refusals", "sessions_delta", "error_codes", "client_hello", "app_ping", "resumable_interactions", "assistant_start_ops", SESSIONS_LOOKUP_FEATURE],
          event_stream: hub.truth.stream, event_seq: hub.truth.seq, resumed,
        });
        hub.push({ type: "machines", machines: [{ id: MID, name: "Hub machine", online: true }] });
      };
      hub.accepting = true;
      store.connect();
    });
    await settle(100);
    await settle(10_000);
    expect(store.getState().conn).toBe("online");
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);
    expect(messagePosts).toHaveLength(postsBeforeReload);

    // Authoritative snapshot arrives within the post-reconnect window -> verifies smoothly with controls enabled.
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-reconnected", total: 1 }));
    });
    await settle(100);
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain(first);
    expect(queueRows()[1]).toContain(second);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(2);
  });

  it("still bounds online reconciliation to 30s after reconnecting from a long offline reload when snapshots keep failing (#44398)", async () => {
    await setupChat();
    await sendFromComposer("Offline then failed reconnect");
    const postsBeforeReload = messagePosts.length;
    await settle(75_000);

    detailCalls = 0;
    detailResponse = async () => json({ error: "still down" }, 503);
    await reloadChat({ initialSummaryOnly: true, offline: true });
    expect(store.getState().conn).not.toBe("online");

    // 45s offline: stays queued, never degraded.
    await settle(QUEUE_RESTORE_MAX_WAIT_MS + 15_000);
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Reconnect on a `sessions_lookup`-capable hub: 20s online is still inside the fresh 30s post-reconnect window.
    await act(async () => {
      hub.open = (s, resumed) => {
        s.readyState = 1;
        s.onopen?.();
        hub.socket = s;
        hub.push({
          type: "hello", server_version: "test", client_id: "c-a", hub_id: "hub1", hub_name: "Hub",
          features: ["client_msg_id", "client_ops", "send_refusals", "sessions_delta", "error_codes", "client_hello", "app_ping", "resumable_interactions", "assistant_start_ops", SESSIONS_LOOKUP_FEATURE],
          event_stream: hub.truth.stream, event_seq: hub.truth.seq, resumed,
        });
        hub.push({ type: "machines", machines: [{ id: MID, name: "Hub machine", online: true }] });
      };
      hub.accepting = true;
      store.connect();
    });
    await settle(100);
    await settle(20_000);
    expect(store.getState().conn).toBe("online");
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Past the full 30s online window: bounded fallback degrades cleanly with zero blind replay.
    await settle(12_000);
    expect(messagePosts).toHaveLength(postsBeforeReload);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toHaveLength(1);
    const statusButtons = [...host.querySelectorAll('[data-outbox] [role="status"] button')].map((b) => b.textContent);
    expect(statusButtons).toEqual([t("chat-outboxbubbles.check"), t("chat-outboxbubbles.copy"), t("chat-outboxbubbles.delete")]);
  });

  it("preserves queued evidence across a recoverable temporary missing-row lookup until revival, while terminal deletion clears immediately (#44398)", async () => {
    const first = "Recoverable miss follow-up 1";
    const second = "Recoverable miss follow-up 2";
    await setupChat();
    await sendFromComposer(first);
    await settle(10);
    await sendFromComposer(second);
    const [firstId, secondId] = messagePosts.map((p) => p.id);
    const postsBeforeReload = messagePosts.length;
    currentQueued = [first, second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later: first exact lookup returns empty (transient missing row / index lag), second revives it.
    await settle(75_000);
    detailCalls = 0;
    detailResponse = async () => {
      if (detailCalls === 1) {
        return json({ sessions: [], remove: [], has_more: false, revision: "rev-miss-1", total: 0 });
      }
      return json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-revived", total: 1 });
    };
    await reloadChat({ initialSummaryOnly: true });
    await settle(500);

    // After the first empty exact lookup, entries stay visible as calm sent bubbles with queued evidence intact
    // (never degraded to Check/Copy/Delete or failed alerts).
    expect(detailCalls).toBe(1);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([firstId, secondId]);
    expect(host.querySelector('[data-outbox] [role="status"], [data-outbox] [role="alert"]')).toBeNull();
    expect(store.getState().outbox[`${MID}/${SID}`]?.every((e) => e.state === "sent" && e.queued === true)).toBe(true);
    expect(messagePosts).toHaveLength(postsBeforeReload);

    // Next retry revives the complete row -> both move cleanly into QueueStrip with verified controls.
    await settle(2_500);
    expect(detailCalls).toBeGreaterThanOrEqual(2);
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain(first);
    expect(queueRows()[1]).toContain(second);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(2);

    // Terminal deletion clears queued evidence and outbox immediately without waiting for timeout.
    await act(async () => {
      store.markConversationDeleted(MID, SID);
    });
    await settle(50);
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
    expect(localStorage.getItem(`outbox-msg:${MID}/${SID}/${firstId}`)).toBeNull();
  });

  it("keeps restored queued messages visible once in readOnlySession without hiding them or exposing unsafe controls (#44398)", async () => {
    const first = "Read-only session follow-up 1";
    const second = "Read-only session follow-up 2";
    await setupChat();
    await sendFromComposer(first);
    await settle(10);
    await sendFromComposer(second);
    const [firstId, secondId] = messagePosts.map((p) => p.id);
    const postsBeforeReload = messagePosts.length;
    currentQueued = [first, second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later in readOnlySession mode (non-short desktop: composer replaced by read-only notice, no QueueStrip).
    await settle(75_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialSummaryOnly: true, readOnlySession: true });
    await settle(300);

    // Unverified phase: QueueStrip is NOT mounted, so both restored messages stay visible once in outbox (no blackout!).
    expect(host.querySelector("[data-readonly-session-composer]")).not.toBeNull();
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([firstId, secondId]);
    expect(host.querySelector('[data-outbox] [role="status"], [data-outbox] [role="alert"]')).toBeNull();
    expect(host.querySelector("[data-queue-edit], [data-queue-delete], [data-send-now]")).toBeNull();
    expect(messagePosts).toHaveLength(postsBeforeReload);

    // Verified phase: complete row arrives with session.queued; still no QueueStrip mounted, so both stay visible once!
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-ro", total: 1 }));
    });
    await settle(100);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([firstId, secondId]);
    expect(host.querySelector("[data-queue-edit], [data-queue-delete], [data-send-now]")).toBeNull();

    // Once message 1 echoes in the transcript, only message 2 remains in outbox (zero duplicates).
    const echo1: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: first, client_msg_id: firstId, ts: new Date(Date.now()).toISOString() };
    hub.apply({ append: [echo1] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo1], history: hub.truth.history, from_seq: echo1.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(host.querySelectorAll(`[data-user-bubble][data-items="${echo1.id}"]`)).toHaveLength(1);
    expect(outboxIds()).toEqual([secondId]);
  });

  it("keeps restored queued messages visible once in readOnlyTakeover layout when composer and QueueStrip are unmounted (#44398)", async () => {
    const queuedText = "Takeover layout follow-up";
    const codexTakeoverOverride: Partial<Session> = {
      agent: "codex",
      assistant: false,
      source_kind: "codex_history",
      capabilities: { read: true, send: false, takeover: { running: false, can_resume: true } },
    };
    await setupChat({ assistant: false });
    await sendFromComposer(queuedText);
    const [queuedId] = messagePosts.map((p) => p.id);
    currentQueued = [queuedText];
    await act(async () => store.applyCompleteSessions([completeRow({ assistant: false })]));
    await settle(50);

    // Reload >60s later when the session is now an external read-only Codex session with takeover footer (no QueueStrip).
    await settle(75_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });

    await reloadChat({
      initialSummaryOnly: true,
      assistant: false,
      rowOverride: codexTakeoverOverride,
    });
    await settle(300);

    // Non-short Codex read-only takeover renders CodexReadOnlyLine instead of CollapsibleComposer/QueueStrip.
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([queuedId]);
    expect(host.querySelector("[data-queue-edit], [data-queue-delete], [data-send-now]")).toBeNull();

    // Even after the authoritative complete row confirms `session.queued`, no QueueStrip is mounted so bubble stays visible once.
    await act(async () => {
      resolveDetail(json({
        sessions: [completeRow(codexTakeoverOverride)],
        remove: [],
        has_more: false,
        revision: "rev-takeover",
        total: 1,
      }));
    });
    await settle(100);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([queuedId]);
    expect(host.querySelector("[data-queue-edit], [data-queue-delete], [data-send-now]")).toBeNull();
  });
});
