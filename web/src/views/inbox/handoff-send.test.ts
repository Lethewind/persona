// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { InboxItem } from "../../lib/inbox";
import { handOffToMain } from "../../lib/inbox-more";
import { HANDOFF_PRESETS, handOffMessage } from "../../lib/inbox-page";
import { machineID, sessionID } from "../../lib/ids-wire";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { adoptConversation, inSendOrder, notePendingHandoff, noteSent, outboxEntry, outboxKey, queueToSession, retryOutboxEntry, type OutboxImage } from "../../lib/outbox";
import { navigate } from "../../lib/router";
import { getState, refreshAssistant } from "../../lib/store";
import { readItemPage } from "./item-page";
import { HANDOFF_IMAGES_FEATURE, handOffs, handOffToNewAgent, queueHandOff, queueRowHandOff, recallInboxHandOff, rememberInboxHandOff } from "./handoff-send";

const hoisted = vi.hoisted(() => ({
  startConversation: vi.fn(),
  askPersonaOf: vi.fn(),
  openNewAgent: vi.fn(),
}));

vi.mock("../../lib/router", () => ({ navigate: vi.fn() }));
vi.mock("../../lib/assistant-start", async (original) => ({
  ...await original<typeof import("../../lib/assistant-start")>(),
  startConversation: (...args: unknown[]) => hoisted.startConversation(...args),
}));
vi.mock("../../lib/ask-persona", async (original) => ({
  ...await original<typeof import("../../lib/ask-persona")>(),
  askPersonaOf: (...args: unknown[]) => hoisted.askPersonaOf(...args),
}));
vi.mock("../../lib/new-agent", async (original) => ({
  ...await original<typeof import("../../lib/new-agent")>(),
  openNewAgent: (...args: unknown[]) => hoisted.openNewAgent(...args),
}));
vi.mock("./handoff-agents", async (original) => ({
  ...await original<typeof import("./handoff-agents")>(),
  validateAgent: vi.fn(async (_item, target: { machine_id: string; session_id: string }) => ({ ...target, title: "Agent 1", machine: "Studio" })),
}));
vi.mock("../../lib/outbox", async (original) => ({
  ...await original<typeof import("../../lib/outbox")>(),
  adoptConversation: vi.fn(), notePendingHandoff: vi.fn(() => vi.fn()), noteSent: vi.fn(), outboxEntry: vi.fn(), queueToSession: vi.fn(), retryOutboxEntry: vi.fn(),
}));
vi.mock("../../lib/store", async (original) => ({ ...await original<typeof import("../../lib/store")>(), refreshAssistant: vi.fn(async () => {}) }));

const item: InboxItem = {
  id: "github:shared", manager: "team-two", source: "github", kind: "mention", account: "github", account_name: "GitHub",
  title: "Review the schedule", preview: "Check the dates", count: 1, mutes: [{ tag: "repo", value: "example/weather", name: "Weather" }],
};
const target = { kind: "conversation" as const, machine_id: machineID("studio"), session_id: sessionID("planning"), title: "Project planning" };
const ask = { id: "background", title: "Look into it", ask: "Look into the dates" };
const legacyWrites = () => requests.filter((r) => r.method === "POST" && r.url.pathname.endsWith("/handoff"));
const requests: { url: URL; method: string; manager: string | null; body: Record<string, unknown> }[] = [];

function hub(offered = true) {
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const request = { url: new URL(url, "http://hub"), method: init?.method ?? "GET", manager: new Headers(init?.headers).get("X-Persona-Manager"), body: JSON.parse(String(init?.body ?? "{}")) };
    requests.push(request);
    if (request.url.pathname.endsWith("/handoff/queue")) return new Response(null, { status: 404 });
    const all = request.url.searchParams.get("handoff_conversations") === "all";
    return new Response(JSON.stringify({ ...item, handoff: {
      presets: [ask], targets: [], more: 0, more_conversations: all ? 0 : 1,
      conversations: all && offered ? [{ ...target, active_at: "2026-12-01T00:00:00Z" }] : [],
    } }), { headers: { "Content-Type": "application/json" } });
  }));
}

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  setRosterDefault("assistant");
  localStorage.clear();
  requests.length = 0;
  vi.clearAllMocks();
  hub();
});

afterEach(() => {
  handOffs.reset();
  getState().features = [];
  getState().machines = [];
  getState().sessions = {};
  vi.unstubAllGlobals();
  resetManagerChoice();
});

describe("Hand off to an existing Persona conversation", () => {
  it("retries the same outbox entry then records, remembers and opens the owner's conversation", async () => {
    vi.mocked(queueToSession).mockReturnValueOnce({ id: "queued-message", sent: Promise.resolve(false) });
    vi.mocked(retryOutboxEntry).mockReturnValueOnce({ id: "queued-message", sent: Promise.resolve(true) });
    const id = queueHandOff(item, target, { text: "Check the dates" }, { sendNow: true, markDone: false });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("failed"));
    expect(legacyWrites()).toHaveLength(0);
    expect(adoptConversation).toHaveBeenCalledWith("team-two", "planning", "studio");
    expect(queueToSession).toHaveBeenCalledWith("studio", "planning", { text: expect.stringContaining("<persona-context") });

    handOffs.retry(id);
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
    expect(queueToSession).toHaveBeenCalledTimes(1);
    expect(retryOutboxEntry).toHaveBeenCalledWith("studio", "planning", "queued-message");
    expect(requests.filter((r) => r.method === "GET")).toHaveLength(3);
    expect(requests.every((r) => r.manager === "team-two")).toBe(true);
    const writes = legacyWrites();
    expect(writes).toHaveLength(1);
    expect(writes[0].url.pathname).toBe("/api/v1/inbox/github:shared/handoff");
    expect(writes[0].body).toEqual({ session: { machine_id: "studio", session_id: "planning" }, kind: "conversation", title: "Project planning", client_id: expect.any(String) });
    expect(refreshAssistant).toHaveBeenCalledOnce();
    expect(recallInboxHandOff(item)).toBe("conversation:studio/planning");
    expect(recallInboxHandOff({ ...item, manager: "assistant" })).toBeNull();
    expect(navigate).not.toHaveBeenCalled();
    handOffs.view(id);
    expect(navigate).toHaveBeenCalledWith({ name: "persona", mid: "studio", sid: "planning", manager: "team-two" });
  });

  it.each([["archived", "Archived"], ["stopped", "Stopped"], ["read_only", "Read-only"]])(
    "reports %s if eligibility changed after selection and sends nothing", async (reason, label) => {
      const post = vi.fn();
      vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
        if (init?.method === "POST") post();
        return Response.json({ ...item, handoff: { conversations: [] }, handoff_unavailable: [{ ...target, reason }] });
      }));
      queueHandOff(item, target, { text: "Check" }, { sendNow: true, page: { ...item, context: "Original" } });
      await vi.waitFor(() => expect(handOffs.snapshot()[0]?.error).toBe(label));
      expect(post).not.toHaveBeenCalled();
      expect(queueToSession).not.toHaveBeenCalled();
      expect(recallInboxHandOff(item)).toBeNull();
    },
  );

  it("stops if a selected conversation is no longer offered and leaves a retryable hand-off", async () => {
    hub(false);
    queueHandOff(item, target, { text: "Check the dates" }, { sendNow: true, markDone: false });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("failed"));
    expect(handOffs.snapshot()[0]?.error).toBe(t("inbox-quick.conversation_unavailable"));
    expect(queueToSession).not.toHaveBeenCalled();
    expect(requests.some((r) => r.method === "POST")).toBe(false);
    expect(legacyWrites()).toHaveLength(0);
  });

  it.each([
    ["another item", { id: "github:other" }, target],
    ["another owner", { manager: "team-one" }, target],
    ["another machine", {}, { ...target, machine_id: "laptop" }],
  ] as const)("rejects offers from %s before queue admission", async (_, change, offered) => {
    const post = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
      if (init?.method === "POST") post();
      return Response.json({ ...item, ...change, handoff: { conversations: [offered] } });
    }));
    queueHandOff(item, target, { text: "Check" }, { sendNow: true, page: { ...item, context: "Original" } });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.error).toBe(t("inbox-quick.conversation_unavailable")));
    expect(post).not.toHaveBeenCalled();
    expect(queueToSession).not.toHaveBeenCalled();
    expect(recallInboxHandOff(item)).toBeNull();
  });

  it("never shares an older picker read with a delivery check", async () => {
    let release!: (r: Response) => void;
    const stale = new Promise<Response>((resolve) => { release = resolve; });
    const fetcher = vi.fn().mockReturnValueOnce(stale).mockResolvedValueOnce(Response.json({ ...item, handoff: { conversations: [] } }));
    vi.stubGlobal("fetch", fetcher);
    const picker = readItemPage(item, "picker");
    queueHandOff(item, target, { text: "Check" }, { sendNow: true, page: { ...item, context: "Original" } });
    try {
      await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("failed"));
      expect(fetcher).toHaveBeenCalledTimes(2);
      expect(queueToSession).not.toHaveBeenCalled();
    } finally {
      release(Response.json({ ...item, handoff: { conversations: [target] } }));
      await picker;
    }
  });

  it("checks the destination after earlier sends have cleared", async () => {
    let release!: () => void;
    const gate = inSendOrder(outboxKey("studio", "planning"), () => new Promise<void>((done) => { release = done; }));
    queueHandOff(item, target, { text: "Check" }, { sendNow: true });
    await vi.waitFor(() => expect(requests.length).toBeGreaterThan(0));
    hub(false);
    release();
    await gate;
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("failed"));
    expect(requests.some((r) => r.method === "POST")).toBe(false);
    expect(queueToSession).not.toHaveBeenCalled();
  });

  it("keeps the original destination, text and operation after an unknown receipt", async () => {
    const posts: Record<string, unknown>[] = [];
    const reads = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method !== "POST") {
        reads();
        return Response.json({ ...item, handoff: { conversations: [target] } });
      }
      expect(url).toContain("/handoff/queue");
      const body = JSON.parse(String(init.body));
      posts.push(body);
      return Response.json({ operation_id: body.client_id, state: "unknown" });
    }));
    const id = queueHandOff(item, target, { text: "Check" }, { sendNow: true, page: { ...item, context: "Original" } });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("failed"));
    handOffs.retry(id);
    await vi.waitFor(() => expect(posts).toHaveLength(2));
    expect(reads).toHaveBeenCalledOnce();
    expect(posts[0]).toMatchObject({ session: { machine_id: "studio", session_id: "planning" }, client_id: expect.any(String), text: expect.stringContaining("Original") });
    expect(posts[1]).toEqual(posts[0]);
    expect(queueToSession).not.toHaveBeenCalled();
    expect(recallInboxHandOff(item)).toBeNull();
  });

  it("refuses an incomplete remembered address instead of queuing main chat", async () => {
    rememberInboxHandOff(item, "agent:studio/");
    await expect(queueRowHandOff(item, ask)).rejects.toThrow();
    expect(handOffs.snapshot()).toHaveLength(0);
  });

  it("uses a remembered overflow conversation for a row action", async () => {
    rememberInboxHandOff(item, "conversation:studio/planning");
    await queueRowHandOff(item, ask);
    expect(handOffs.snapshot()[0]?.target).toEqual(target);
    expect(requests.map((r) => r.url.searchParams.get("handoff_conversations"))).toEqual(["all"]);
    expect(requests[0].url.searchParams.get("handoff_resume")).toBe("1");
    expect(requests.every((r) => r.manager === "team-two")).toBe(true);
    expect(outboxEntry).not.toHaveBeenCalled();
  });
});

describe("Hand off with images", () => {
  const imgA: OutboxImage = { mime: "image/png", data: "QUFB" };
  const imgB: OutboxImage = { mime: "image/jpeg", data: "QkJC" };
  const images = [imgA, imgB];

  const enableFeature = () => { getState().features = [HANDOFF_IMAGES_FEATURE]; };

  it("omits HANDOFF_PRESETS[0] only for image-only handOffMessage", () => {
    expect(handOffMessage(item, "", false)).toContain(HANDOFF_PRESETS[0]);
    const only = handOffMessage(item, "", true);
    expect(only).toContain("<persona-context");
    expect(only).not.toContain(HANDOFF_PRESETS[0]);
    expect(handOffMessage(item, "Check this", true)).toContain("Check this");
  });

  it("rejects main and conversation when inbox_handoff_images is missing instead of dropping", async () => {
    const settle = vi.fn();
    queueHandOff(item, { kind: "main" }, { text: "", images }, { sendNow: true, page: item, settleImages: settle });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.error).toBe(t("inbox-quick.images_unsupported")));
    expect(settle).not.toHaveBeenCalled();
    expect(requests.some((r) => r.method === "POST")).toBe(false);

    handOffs.reset();
    expect(settle).toHaveBeenCalledExactlyOnceWith(false);

    queueHandOff(item, target, { text: "hi", images }, { sendNow: true, page: item });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.error).toBe(t("inbox-quick.images_unsupported")));
    expect(queueToSession).not.toHaveBeenCalled();
    expect(requests.some((r) => r.method === "POST")).toBe(false);
  });

  it("forwards images through enqueueInboxTurn for main and conversation (and notePendingHandoff/noteSent)", async () => {
    enableFeature();
    const pendingDone = vi.fn();
    vi.mocked(notePendingHandoff).mockReturnValueOnce(pendingDone);
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const req = { url: new URL(url, "http://hub"), method: init?.method ?? "GET", manager: new Headers(init?.headers).get("X-Persona-Manager"), body: JSON.parse(String(init?.body ?? "{}")) };
      requests.push(req);
      if (req.url.pathname.endsWith("/handoff/queue")) {
        const sid = req.body.main ? "main-1" : "planning";
        return Response.json({ operation_id: req.body.client_id, state: "done", session: { machine_id: "studio", session_id: sid } });
      }
      return Response.json({ ...item, handoff: { conversations: [target] } });
    }));

    const settleMain = vi.fn();
    queueHandOff(item, { kind: "main" }, { text: "", images }, { sendNow: true, page: item, settleImages: settleMain });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
    const mainPost = requests.find((r) => r.url.pathname.endsWith("/handoff/queue"))!;
    expect(mainPost.body.images).toEqual(images);
    expect(String(mainPost.body.text)).not.toContain(HANDOFF_PRESETS[0]);
    expect(noteSent).toHaveBeenCalledWith("studio", "main-1", expect.objectContaining({ images, inboxItemId: item.id }));
    expect(settleMain).toHaveBeenCalledExactlyOnceWith(false);

    requests.length = 0;
    queueHandOff(item, target, { text: "see attached", images }, { sendNow: true, page: item });
    await vi.waitFor(() => expect(handOffs.snapshot().some((j) => j.target.kind === "conversation" && j.phase === "sent")).toBe(true));
    const convPost = requests.find((r) => r.url.pathname.endsWith("/handoff/queue"))!;
    expect(convPost.body.images).toEqual(images);
    expect(notePendingHandoff).toHaveBeenCalledWith("studio", "planning", expect.any(String), expect.any(String), item.id, images);
    expect(pendingDone).toHaveBeenCalledWith(true);
  });

  it("forwards images through direct agent queueToSession without feature and strips them from recordHandOff", async () => {
    getState().machines = [{ id: "studio", name: "Studio", online: true, manager: "team-two" } as never];
    getState().sessions = { studio: [{ machine_id: "studio", session_id: "ag-1", manager: "team-two", title: "Agent 1", status: "idle", state: "idle" } as never] };
    vi.mocked(queueToSession).mockReturnValueOnce({ id: "ob-1", sent: Promise.resolve(true) });
    const agentTarget = { kind: "agent" as const, machine_id: machineID("studio"), session_id: sessionID("ag-1"), title: "Agent 1", machine: "Studio" };
    queueHandOff(item, agentTarget, { text: "", images }, { sendNow: true, page: item });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
    expect(queueToSession).toHaveBeenCalledWith("studio", "ag-1", { text: expect.not.stringContaining(HANDOFF_PRESETS[0]), images });
    await vi.waitFor(() => expect(legacyWrites()).toHaveLength(1));
    expect(legacyWrites()[0].body).not.toHaveProperty("images");
    expect(legacyWrites()[0].body).not.toHaveProperty("text");
  });

  it("forwards images through legacy conversation, legacy main, oldest main, and new paths without putting images in recordHandOff", async () => {
    enableFeature();
    // Legacy conversation (queue 404 -> queueToSession)
    vi.mocked(queueToSession).mockReturnValueOnce({ id: "ob-c", sent: Promise.resolve(true) });
    queueHandOff(item, target, { text: "", images: [imgA] }, { sendNow: true, page: item });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
    expect(queueToSession).toHaveBeenCalledWith("studio", "planning", { text: expect.any(String), images: [imgA] });
    await vi.waitFor(() => expect(legacyWrites()).toHaveLength(1));
    expect(legacyWrites()[0].body).not.toHaveProperty("images");

    // Legacy main (queue 404 -> POST /handoff 200)
    handOffs.reset();
    requests.length = 0;
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const req = { url: new URL(url, "http://hub"), method: init?.method ?? "GET", manager: null, body: JSON.parse(String(init?.body ?? "{}")) };
      requests.push(req);
      if (req.url.pathname.endsWith("/handoff/queue")) return new Response(null, { status: 404 });
      return Response.json({ session: { machine_id: "studio", session_id: "main-legacy" } });
    }));
    queueHandOff(item, { kind: "main" }, { text: "", images: [imgA] }, { sendNow: true, page: item });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
    expect(legacyWrites()[0].body.images).toEqual([imgA]);
    expect(noteSent).toHaveBeenCalledWith("studio", "main-legacy", expect.objectContaining({ images: [imgA] }));

    // Oldest main (queue 404 -> /handoff 404 -> askPersonaOf)
    handOffs.reset();
    requests.length = 0;
    hoisted.askPersonaOf.mockResolvedValueOnce({ sent: Promise.resolve(true) });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 404 })));
    queueHandOff(item, { kind: "main" }, { text: "help", images: [imgB] }, { sendNow: true, page: { ...item, context: "Original" } });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
    expect(hoisted.askPersonaOf).toHaveBeenCalledWith("team-two", expect.stringContaining("help"), [imgB]);

    // New conversation without feature skips /handoff/queue and calls startConversation directly
    handOffs.reset();
    requests.length = 0;
    getState().features = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      requests.push({ url: new URL(url, "http://hub"), method: init?.method ?? "GET", manager: null, body: JSON.parse(String(init?.body ?? "{}")) });
      return Response.json({});
    }));
    hoisted.startConversation.mockResolvedValueOnce({ session: { machine_id: "studio", session_id: "new-1", title: "Fresh" } });
    queueHandOff(item, { kind: "new" }, { text: "", images: [imgA] }, { sendNow: true, page: item });
    await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
    expect(requests.some((r) => r.url.pathname.endsWith("/handoff/queue"))).toBe(false);
    expect(hoisted.startConversation).toHaveBeenCalledWith({ prompt: expect.not.stringContaining(HANDOFF_PRESETS[0]), images: [imgA] }, expect.anything(), expect.any(String));
    await vi.waitFor(() => expect(legacyWrites()).toHaveLength(1));
    expect(legacyWrites()[0].body).not.toHaveProperty("images");
  });

  it("threads images to handOffToNewAgent and keeps recordHandOff free of images", async () => {
    const draftImages = [{ name: "a.png", ...imgA }];
    const onStarted = vi.fn();
    await handOffToNewAgent(item, "look", onStarted, draftImages);
    expect(hoisted.openNewAgent).toHaveBeenCalledOnce();
    const arg = hoisted.openNewAgent.mock.calls[0][0] as { images?: unknown; onStarted: (s: unknown) => void };
    expect(arg.images).toEqual(draftImages);
    expect(onStarted).not.toHaveBeenCalled();
    arg.onStarted({ machine_id: "studio", session_id: "ag-new", title: "New Agent", cwd: "/tmp" });
    expect(onStarted).toHaveBeenCalledOnce();
    await vi.waitFor(() => expect(legacyWrites()).toHaveLength(1));
    expect(legacyWrites()[0].body).not.toHaveProperty("images");
  });

  it("handles settleImages for undo, retry, dismiss, replacement, reset, and plural image-only labels", async () => {
    enableFeature();
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    try {
      // Singular label + Undo calls settle(true) once
      const settleUndo = vi.fn();
      const undoId = queueHandOff(item, { kind: "main" }, { text: "   ", images: [imgA] }, { page: item, settleImages: settleUndo });
      expect(handOffs.snapshot()[0]?.label).toBe(t("inbox-quick.images_label_one", { count: 1 }));
      handOffs.undo(undoId);
      expect(settleUndo).toHaveBeenCalledExactlyOnceWith(true);

      // Plural label + replacement settles replaced job with false
      const settleFirst = vi.fn();
      const settleSecond = vi.fn();
      queueHandOff(item, { kind: "main" }, { text: "", images }, { page: item, settleImages: settleFirst });
      expect(handOffs.snapshot()[0]?.label).toBe(t("inbox-quick.images_label_other", { count: 2 }));
      queueHandOff(item, { kind: "main" }, { text: "replace" }, { page: item, settleImages: settleSecond });
      expect(settleFirst).toHaveBeenCalledExactlyOnceWith(false);
      handOffs.reset();
      expect(settleSecond).toHaveBeenCalledExactlyOnceWith(false);

      // Failed keeps settler alive; Retry retains images; Sent settles false
      let attempt = 0;
      const seenImages: unknown[] = [];
      vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
        if (url.endsWith("/handoff/queue")) {
          const body = JSON.parse(String(init?.body ?? "{}"));
          seenImages.push(body.images);
          if (++attempt === 1) return new Response(JSON.stringify({ error: "boom" }), { status: 500, headers: { "Content-Type": "application/json" } });
          return Response.json({ operation_id: body.client_id, state: "done", session: { machine_id: "studio", session_id: "m1" } });
        }
        return Response.json(item);
      }));
      const settleRetry = vi.fn();
      const retryId = queueHandOff(item, { kind: "main" }, { text: "", images: [imgA] }, { sendNow: true, page: item, settleImages: settleRetry });
      await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("failed"));
      expect(settleRetry).not.toHaveBeenCalled();
      handOffs.retry(retryId);
      await vi.waitFor(() => expect(handOffs.snapshot()[0]?.phase).toBe("sent"));
      expect(settleRetry).toHaveBeenCalledExactlyOnceWith(false);
      expect(seenImages).toEqual([[imgA], [imgA]]);

      // Dismiss of failed job settles false
      vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: "boom" }), { status: 500, headers: { "Content-Type": "application/json" } })));
      const settleDismiss = vi.fn();
      const dismissId = queueHandOff(item, { kind: "main" }, { text: "", images: [imgA] }, { sendNow: true, page: item, settleImages: settleDismiss });
      await vi.waitFor(() => expect(handOffs.snapshot().find((j) => j.id === dismissId)?.phase).toBe("failed"));
      expect(settleDismiss).not.toHaveBeenCalled();
      handOffs.dismiss(dismissId);
      expect(settleDismiss).toHaveBeenCalledExactlyOnceWith(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it("deduplicates concurrent identical handOffToMain images without colliding on distinct same-length images", async () => {
    const resolvers: (() => void)[] = [];
    const fetcher = vi.fn(async () => {
      await new Promise<void>((r) => resolvers.push(r));
      return Response.json({ session: { machine_id: "studio", session_id: "m1" } });
    });
    vi.stubGlobal("fetch", fetcher);
    const shared: OutboxImage = { mime: "image/png", data: "AAAA" };
    const distinct: OutboxImage = { mime: "image/png", data: "BBBB" };
    const p1 = handOffToMain(item, "", "cid-1", false, [shared]);
    const p2 = handOffToMain(item, "", "cid-1", false, [shared]);
    const p3 = handOffToMain(item, "", "cid-1", false, [distinct]);
    expect(p1).toBe(p2);
    expect(p1).not.toBe(p3);
    expect(fetcher).toHaveBeenCalledTimes(2);
    resolvers.splice(0).forEach((r) => r());
    await Promise.all([p1, p2, p3]);
  });
});
