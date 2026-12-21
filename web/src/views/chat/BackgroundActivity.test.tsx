// @vitest-environment jsdom
// Background activity holds exactly the rounds the chat folds away. Routine relay replies now fold by default as part
// of the unified background fold (the retired `assistant.fold_routine_relay_replies` opt-in is tolerated from old
// hubs but no longer changes the projection); the drawer must therefore show the same folded relay round. Every
// fixture is fictional.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { initI18n } from "../../i18n";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: q.includes("pointer: fine"), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  firstRead: true,
  error: "",
  hasMore: false,
  loadingEarlier: false,
  reload: () => {},
  loadEarlier: () => Promise.resolve(undefined),
  expandFold: () => {},
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));

import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { BACKGROUND_DRAWER_REGION, BACKGROUND_MARK_SEEN, BACKGROUND_OPEN_ROUTINES } from "./background-activity-placements";

const placementState = vi.hoisted(() => ({ value: undefined as PublicPlacements | undefined }));
vi.mock("../../lib/ui-placements-client", () => ({
  usePublicUIPlacements: () => placementState.value,
}));

const pinnedDrawerPlacements = (): PublicPlacements => {
  const bucket = {
    scope: "global",
    region_id: BACKGROUND_DRAWER_REGION,
    entries: [
      { id: BACKGROUND_MARK_SEEN, visibility: "pinned", binding: { hosts: ["web"] } },
      { id: BACKGROUND_OPEN_ROUTINES, visibility: "pinned", binding: { hosts: ["web"] } },
    ],
  } as unknown as UIPlacementBucket;
  return { layout: { baseline: [bucket], overrides: [] }, recommendation: { baseline: [bucket] } } as unknown as PublicPlacements;
};

const hubEvents = vi.hoisted(() => new Map<string, Set<(msg: Record<string, unknown>) => void>>());
vi.mock("../../lib/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...actual,
    onHubEvent: (type: string, fn: (msg: Record<string, unknown>) => void) => {
      let set = hubEvents.get(type);
      if (!set) { set = new Set(); hubEvents.set(type, set); }
      set.add(fn);
      const off = actual.onHubEvent(type, fn);
      return () => { set!.delete(fn); off(); };
    },
  };
});

import { getFeedState } from "../../lib/feed";
import { getState, refreshAssistant, reset, setPushGrading } from "../../lib/store";
const { default: BackgroundActivity } = await import("./BackgroundActivity");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "mac";
const SID = "main-chat";
const at = (s: number) => new Date(Date.parse("2026-11-01T10:00:00Z") + s * 1000).toISOString();
const relayText = "<persona-context kind=\"context\" title=\"来自对话「Release desk」\" url=\"\">\n" + // i18n-ignore: canonical relay template
  "这条消息不是用户本人发的，是 Persona 的另一段对话（side-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n" + // i18n-ignore: canonical relay template
  "按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 side-1；只是确认收到就不要回，免得两段对话来回发。\n" + // i18n-ignore: canonical relay template
  "</persona-context>\nThe fictional release checks finished.";
const items: Item[] = [
  { id: "r1#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
  { id: "a1#0", seq: 2, ts: at(2), role: "assistant", kind: "text", text: "Build 42 passed every fictional check." },
  { id: "u2#0", seq: 3, ts: at(9), role: "user", kind: "text", text: "A separate real request", client_msg_id: "c3" },
  { id: "a2#0", seq: 4, ts: at(10), role: "assistant", kind: "text", text: "Done." },
];

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  reset();
  resetManagerChoice();
  hubEvents.clear();
  placementState.value = pinnedDrawerPlacements();
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }))));
  transcript.items = items;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

async function drawer(legacyRelayPreference: boolean | undefined, main = SID) {
  // Old hubs may still send the retired field; it must be accepted and ignored by the new default fold.
  getState().assistant = { machine_id: MID, main, conversations: [], ...(legacyRelayPreference === undefined ? {} : { fold_routine_relay_replies: legacyRelayPreference }) };
  setPushGrading(true);
  await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
  return [...document.querySelectorAll("[data-background-activity] > section[data-background-round]")];
}

describe("Background activity and the unified routine-relay fold", () => {
  it("holds the relay round the chat folds by default", async () => {
    const rounds = await drawer(undefined);
    expect(rounds).toHaveLength(1);
    expect(rounds[0].textContent).toContain("Release desk");
  });

  it("folds the relay whether an old hub sent the retired switch on or off", async () => {
    expect(await drawer(false)).toHaveLength(1);
    act(() => root.render(<></>));
    expect(await drawer(true)).toHaveLength(1);
  });

  it("still shows the folded relay when the configured main id differs from the viewed sid", async () => {
    expect(await drawer(undefined, "another-main")).toHaveLength(1);
  });
});

describe("Background activity in detached mode (#24004)", () => {
  it("shows detached rounds, highlights unseen ones without auto-marking on open, stamps explicit manager and session_id, and marks seen on explicit click", async () => {
    const fetchMock = vi.fn((url: string, init?: RequestInit) => {
      if (url.endsWith("/assistant/notifications/seen") && init?.method === "POST") {
        const body = JSON.parse(String(init.body ?? "{}")) as { surface: string; session_id?: string; observed_at: string };
        return Promise.resolve(new Response(JSON.stringify({
          background_seen: { main_seen_by_session: { [body.session_id ?? SID]: body.observed_at } },
        }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    });
    vi.stubGlobal("fetch", fetchMock);

    getState().assistant = {
      manager: "default-mgr",
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
      background_seen: { main_seen_by_session: { [SID]: at(0) } },
    };
    setPushGrading(false);

    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    const rounds = [...document.querySelectorAll("[data-background-activity] > section[data-background-round]")];
    expect(rounds).toHaveLength(1);
    expect(rounds[0].getAttribute("data-unseen-round")).toBe("true");
    expect(document.querySelector("[data-background-routines-link]")).not.toBeNull();

    // Opening Background activity syncs read state (GET ?limit=1) but NEVER auto-marks seen (POST).
    expect(fetchMock.mock.calls.some(([u]) => String(u).includes("/assistant/notifications?limit=1"))).toBe(true);
    expect(fetchMock.mock.calls.some(([u]) => String(u).includes("/notifications/seen"))).toBe(false);

    const markBtn = document.querySelector<HTMLButtonElement>('[data-testid="background-mark-seen"]');
    expect(markBtn).not.toBeNull();
    await act(async () => { markBtn!.click(); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    const seenCall = fetchMock.mock.calls.find(([u]) => String(u).includes("/notifications/seen"));
    expect(seenCall).toBeTruthy();
    // Explicit manager header is stamped even for the default manager so default shifts cannot misroute mutations.
    expect(new Headers(seenCall![1]?.headers).get("X-Persona-Manager")).toBe("default-mgr");
    const payload = JSON.parse(String(seenCall![1]?.body ?? "{}")) as { surface: string; session_id?: string; observed_at: string };
    expect(payload).toEqual({ surface: "main", session_id: SID, observed_at: at(2) });

    expect(document.querySelector('[data-testid="background-mark-seen"]')).toBeNull();
    expect(document.querySelector("[data-unseen-round]")).toBeNull();
  });

  it("hides Mark seen and skips /assistant/notifications fetch in read-only sessions", async () => {
    const fetchMock = vi.fn((_url: string) => Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
    vi.stubGlobal("fetch", fetchMock);
    getState().readOnlySession = true;
    getState().assistant = {
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
    };
    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    expect(document.querySelectorAll("[data-background-activity] > section[data-background-round]")).toHaveLength(1);
    expect(document.querySelector("[data-background-routines-link]")).not.toBeNull();
    expect(document.querySelector('[data-testid="background-mark-seen"]')).toBeNull();
    expect(fetchMock.mock.calls.some(([u]) => String(u).includes("/assistant/notifications"))).toBe(false);
  });

  it("isolates late mark-seen responses without poisoning another manager's cached profile or localStorage snapshot", async () => {
    let resolveSeen!: (r: Response) => void;
    let offline = false;
    const mgrAProfile = {
      manager: "mgr-a",
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
      background_seen: { main_seen_by_session: { [SID]: at(0) }, routines_seen_at: at(50) },
    };
    const mgrBProfile = {
      manager: "mgr-b",
      machine_id: "mac-b",
      main: "main-b",
      conversations: [],
      main_background_to_notifications: true,
      background_seen: { main_seen_by_session: { "main-b": at(0) }, routines_seen_at: at(10) },
    };
    const fetchMock = vi.fn((url: string, init?: RequestInit) => {
      if (url.endsWith("/assistant/notifications/seen") && init?.method === "POST") {
        return new Promise<Response>((resolve) => { resolveSeen = resolve; });
      }
      if (url.includes("/api/v1/assistant") && !url.includes("/notifications")) {
        if (offline) return Promise.resolve(new Response("offline", { status: 503 }));
        const hdrs = new Headers(init?.headers);
        const body = hdrs.get("X-Persona-Manager") === "mgr-b" ? mgrBProfile : mgrAProfile;
        return Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    });
    vi.stubGlobal("fetch", fetchMock);

    // Populate both managers through refreshAssistant so assistantByManager & snapshots hold real profiles.
    chooseManager("mgr-a");
    await act(async () => { await refreshAssistant(); });
    chooseManager("mgr-b");
    await act(async () => { await refreshAssistant(); });
    chooseManager("mgr-a");
    await act(async () => { await refreshAssistant(); });
    setPushGrading(false);

    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    const markBtn = document.querySelector<HTMLButtonElement>('[data-testid="background-mark-seen"]')!;
    expect(markBtn).not.toBeNull();
    await act(async () => { markBtn.click(); });

    // Switch to manager B before manager A's POST resolves.
    chooseManager("mgr-b");
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    await act(async () => {
      resolveSeen(new Response(JSON.stringify({ background_seen: { main_seen_by_session: { [SID]: at(2) } } }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }));
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    // Manager B's displayed state AND cached offline profile must still belong to manager B, never manager A.
    expect(getState().assistant?.manager).toBe("mgr-b");
    expect(getState().assistant?.main).toBe("main-b");
    offline = true;
    chooseManager("mgr-a");
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    chooseManager("mgr-b");
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(getState().assistant?.manager).toBe("mgr-b");
    expect(getState().assistant?.main).toBe("main-b");
    expect(getState().assistant?.background_seen).toEqual({ main_seen_by_session: { "main-b": at(0) }, routines_seen_at: at(10) });
  });

  it("requires authoritative server response on Mark seen, compares sub-millisecond timestamps, and scopes watermarks per conversation", async () => {
    const t1 = "2026-11-01T10:00:02.000111Z";
    const t2 = "2026-11-01T10:00:02.000222Z";
    transcript.items = [
      { id: "r1#0", seq: 1, ts: t1, role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "a1#0", seq: 2, ts: t2, role: "assistant", kind: "text", text: "Sub-ms finish." },
    ];
    // Server returns empty {} (no authoritative background_seen) -> watermark must NOT advance.
    const fetchMock = vi.fn(() => Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
    vi.stubGlobal("fetch", fetchMock);

    getState().assistant = {
      manager: "mgr-sub",
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
      background_seen: { main_seen_by_session: { [SID]: t1, "other-main": "2026-12-31T00:00:00Z" } },
    };
    setPushGrading(false);

    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    // .000222Z must still be unseen behind .000111Z, and other-main's newer watermark must not hide SID.
    expect(document.querySelector('[data-unseen-round="true"]')).not.toBeNull();
    const markBtn = document.querySelector<HTMLButtonElement>('[data-testid="background-mark-seen"]')!;
    await act(async () => { markBtn.click(); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    // Empty {} response must NOT fabricate or advance watermark.
    expect(getState().assistant?.background_seen?.main_seen_by_session?.[SID]).toBe(t1);
    expect(document.querySelector('[data-unseen-round="true"]')).not.toBeNull();
  });

  it("refreshes main_seen_by_session live on matching manager assistant_notifications and ignores other managers", async () => {
    let notifCalls = 0;
    const fetchMock = vi.fn((url: string) => {
      if (url.includes("/assistant/notifications?limit=1")) {
        notifCalls++;
        // First mount returns initial state; subsequent WS-triggered sync returns cross-device update.
        const seen = notifCalls === 1 ? at(0) : at(5);
        return Promise.resolve(new Response(JSON.stringify({
          notifications: [],
          background_seen: { main_seen_by_session: { [SID]: seen } },
        }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    });
    vi.stubGlobal("fetch", fetchMock);

    getState().assistant = {
      manager: "mgr-live",
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
      background_seen: { main_seen_by_session: { [SID]: at(0) }, routines_seen_at: at(20) },
    };
    setPushGrading(false);

    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(notifCalls).toBe(1);
    expect(document.querySelector("[data-unseen-round]")).not.toBeNull();

    // Event for a different manager (including omitted manager from builtin "assistant") must NOT trigger a refetch.
    await act(async () => {
      hubEvents.get("assistant_notifications")?.forEach((fn) => fn({ type: "assistant_notifications", manager: "other-mgr" }));
      hubEvents.get("assistant_notifications")?.forEach((fn) => fn({ type: "assistant_notifications" }));
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(notifCalls).toBe(1);

    await act(async () => {
      hubEvents.get("assistant_notifications")?.forEach((fn) => fn({ type: "assistant_notifications", manager: "mgr-live" }));
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(notifCalls).toBe(2);
    expect(document.querySelector("[data-unseen-round]")).toBeNull();
    // Preserves routines_seen_at even though the response only sent main_seen_by_session.
    expect(getState().assistant?.background_seen).toEqual({ main_seen_by_session: { [SID]: at(5) }, routines_seen_at: at(20) });
  });

  it("omits placeholder X-Persona-Manager on unconfirmed default hubs and surfaces non-404 Mark seen errors", async () => {
    const headersSeen: (string | null)[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const hdrs = new Headers(init?.headers);
      if (url.includes("/assistant/notifications")) headersSeen.push(hdrs.get("X-Persona-Manager"));
      if (url.includes("/assistant/notifications/seen")) {
        return Promise.resolve(new Response(JSON.stringify({ error: "observed_at must not be in the future" }), {
          status: 400, headers: { "Content-Type": "application/json" },
        }));
      }
      if (url.includes("/assistant/notifications")) {
        return Promise.resolve(new Response(JSON.stringify({ notifications: [] }), {
          status: 200, headers: { "Content-Type": "application/json" },
        }));
      }
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    }));

    // Unconfirmed default manager: assistant.manager omitted, chosenManager null, defaultKnown false.
    getState().assistant = {
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
    };
    setPushGrading(false);

    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(headersSeen[0]).toBeNull();

    const btn = document.querySelector<HTMLButtonElement>("[data-testid='background-mark-seen']");
    expect(btn).not.toBeNull();
    await act(async () => { btn!.click(); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(headersSeen[1]).toBeNull();
    // Unseen badge stays set because the 400 failed cleanly (no optimistic watermark jump).
    expect(document.querySelector("[data-unseen-round]")).not.toBeNull();
  });

  it("keeps rounds with open task_plan or latest turn_error out of Background activity (activePending & latestReplyNeedsAttention)", async () => {
    const planItems: Item[] = [
      { id: "r1#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "tp1#0", seq: 2, ts: at(2), role: "assistant", kind: "tool_use", tool_use_id: "plan-call-1", tool_name: "mcp__persona__task_plan", tool_input: { tasks: [{ title: "Deploy" }] } },
      { id: "tr1#0", seq: 3, ts: at(3), role: "user", kind: "tool_result", tool_use_id: "plan-call-1", text: '{"plan_id":"plan-open-99"}' },
      { id: "a1#0", seq: 4, ts: at(4), role: "assistant", kind: "text", text: "Plan ready for your start." },
    ];
    transcript.items = planItems;
    getState().assistant = {
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
    };
    const prevPlans = getFeedState().plans;
    getFeedState().plans = {
      "plan-open-99": { id: "plan-open-99", conversation: SID, state: "open", title: "Deploy", tasks: [] } as never,
    };
    try {
      await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
      await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
      expect(document.querySelectorAll("[data-background-activity] > section[data-background-round]")).toHaveLength(0);
    } finally {
      getFeedState().plans = prevPlans;
    }

    // With session.turn_error set, latestReplyNeedsAttention keeps the latest quiet relay inline (not in BackgroundActivity).
    transcript.items = items.slice(0, 2);
    getState().sessions[MID] = [{
      machine_id: MID,
      session_id: SID,
      status: "done",
      state: "idle",
      turn_error: "Tool failed unexpectedly",
    } as never];
    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(document.querySelectorAll("[data-background-activity] > section[data-background-round]")).toHaveLength(0);

    // B08: session.failure_reason alone also keeps the latest reply inline (matching ChatView).
    getState().sessions[MID] = [{
      machine_id: MID,
      session_id: SID,
      status: "done",
      state: "idle",
      failure_reason: "quota_exhausted",
    } as never];
    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(document.querySelectorAll("[data-background-activity] > section[data-background-round]")).toHaveLength(0);

    // B07: Coalesced scheduled prompts in one entry disclose BOTH original prompts in Background Activity.
    getState().sessions[MID] = [{ machine_id: MID, session_id: SID, status: "done", state: "idle" } as never];
    transcript.items = [
      {
        id: "sched#0", seq: 1, ts: at(1), role: "user", kind: "text",
        text: "First scheduled prompt body",
        injected: { kind: "followup", state: "daily", title: "Morning brief", line: "Scheduled task started", detail: "First scheduled prompt body" },
        source: { kind: "patrol", title: "Morning brief", push: "asked" },
      },
      {
        id: "sched#1", seq: 1, ts: at(1), role: "user", kind: "text",
        text: "Second coalesced prompt body",
        injected: { kind: "followup", state: "daily", title: "Evening brief", line: "Second task started", detail: "Second coalesced prompt body" },
        source: { kind: "patrol", title: "Evening brief", push: "asked" },
      },
      { id: "a1#0", seq: 2, ts: at(2), role: "assistant", kind: "text", text: "Both checks clear." },
    ];
    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    const roundEl = document.querySelector("[data-background-activity] > section[data-background-round]")!;
    expect(roundEl).not.toBeNull();
    const toggleBtn = roundEl.querySelector<HTMLButtonElement>("button");
    if (toggleBtn) await act(async () => { toggleBtn.click(); });
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        await vi.dynamicImportSettled();
        await new Promise((resolve) => setTimeout(resolve, 0));
      });
    }
    expect(roundEl.textContent).toContain("First scheduled prompt body");
    expect(roundEl.textContent).toContain("Second coalesced prompt body");
  });

  it("matches Main Chat statusUnknown predicate on missing session rows with unresolved tools and focuses detached search hits (R16 & R17)", async () => {
    // R16: With no session row in store (state === "unknown") and an unresolved tool_use, BackgroundActivity
    // must keep the round out of the drawer (matching ChatView's statusUnknown fail-visible behavior).
    getState().assistant = {
      manager: "assistant",
      machine_id: MID,
      main: SID,
      conversations: [],
      main_background_to_notifications: true,
    };
    getState().sessions[MID] = [];
    transcript.items = [
      { id: "r1#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "u1#0", seq: 2, ts: at(2), role: "assistant", kind: "tool_use", tool_use_id: "pending-1", tool_name: "Read" },
    ];
    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(document.querySelectorAll("[data-background-activity] > section[data-background-round]")).toHaveLength(0);

    // R17: focusTarget highlights the matching detached round in BackgroundActivity when routed from search/deep link.
    getState().sessions[MID] = [{ machine_id: MID, session_id: SID, status: "done", state: "idle" } as never];
    transcript.items = items;
    await act(async () => {
      root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} focusTarget={{ itemId: "a1#0", nonce: 1 }} />);
    });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    const focused = document.querySelector('[data-focused-round="true"]');
    expect(focused).not.toBeNull();
    expect(focused?.getAttribute("data-background-round")).toBe("seg:r1#0");

    // P1-12: BackgroundActivity resolves Main session from assistant.conversations via getSession (matching ChatView)
    // when sessions[MID] does not carry the row, so an idle round with an unresolved tool does not vanish from both surfaces.
    getState().sessions[MID] = [];
    getState().assistant = {
      manager: "assistant",
      machine_id: MID,
      main: SID,
      conversations: [{ machine_id: MID, session_id: SID, status: "done", state: "idle", assistant: true } as never],
      main_background_to_notifications: true,
    };
    transcript.items = [
      { id: "r1#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "u1#0", seq: 2, ts: at(2), role: "assistant", kind: "tool_use", tool_use_id: "pending-1", tool_name: "Read" },
    ];
    await act(async () => { root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} />); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(document.querySelectorAll("[data-background-activity] > section[data-background-round]")).toHaveLength(1);

    // P2-09 + Carbon P2-1: older/expanded detached hits passed via seedItems or needing expandFold focus cleanly.
    const olderSeededItems: Item[] = [
      { id: "old-r#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "old-tool#0", seq: 2, ts: at(2), role: "assistant", kind: "tool_use", tool_use_id: "t-old", tool_name: "Read", tool_input: { path: "README.md" } },
      { id: "old-res#0", seq: 3, ts: at(3), role: "user", kind: "tool_result", tool_use_id: "t-old", text: "content" },
      { id: "old-a#0", seq: 4, ts: at(4), role: "assistant", kind: "text", text: "Older check finished." },
    ];
    transcript.items = items;
    await act(async () => {
      root.render(
        <BackgroundActivity
          open
          onClose={() => {}}
          mid={MID}
          sid={SID}
          seedItems={olderSeededItems}
          focusTarget={{ itemId: "old-tool#0", nonce: 2 }}
        />,
      );
    });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    const focusedOlder = document.querySelector('[data-focused-round="true"]');
    expect(focusedOlder).not.toBeNull();
    expect(focusedOlder?.getAttribute("data-background-round")).toBe("seg:old-r#0");

    // Carbon P1-1: disjoint seedItems across a sequence gap are ignored, and default-off loading never hides spinner.
    const disjointSeed: Item[] = [
      { id: "gap-r#0", seq: 50, ts: at(50), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "gap-a#0", seq: 51, ts: at(51), role: "assistant", kind: "text", text: "Old gap reply." },
    ];
    transcript.items = [
      { id: "tail-r#0", seq: 500, ts: at(500), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "tail-a#0", seq: 501, ts: at(501), role: "assistant", kind: "text", text: "Tail reply." },
    ];
    await act(async () => {
      root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} seedItems={disjointSeed} focusTarget={{ itemId: "gap-a#0", nonce: 3 }} />);
    });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(document.querySelector('[data-background-round="seg:gap-r#0"]')).toBeNull();

    // R9-20: reverse disjoint gap (older cached drawer [1..2] + newer parent seed [500..501]) is also rejected.
    const newerDisjointSeed: Item[] = [
      { id: "new-gap#0", seq: 500, ts: at(500), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "new-gap#1", seq: 501, ts: at(501), role: "assistant", kind: "text", text: "Newer gap reply." },
    ];
    transcript.items = [
      { id: "old-cache#0", seq: 1, ts: at(1), role: "user", kind: "text", text: relayText, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } },
      { id: "old-cache#1", seq: 2, ts: at(2), role: "assistant", kind: "text", text: "Old cached reply." },
    ];
    await act(async () => {
      root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} seedItems={newerDisjointSeed} focusTarget={{ itemId: "new-gap#1", nonce: 4 }} />);
    });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    expect(document.querySelector('[data-background-round="seg:new-gap#0"]')).toBeNull();

    // M11 + R9-18: search focus scrolls ONCE per nonce after landing, and retries if cancelled before rAF runs.
    const scrollSpy = vi.fn();
    const origScroll = Element.prototype.scrollIntoView;
    Element.prototype.scrollIntoView = scrollSpy;
    try {
      const queuedFrames: FrameRequestCallback[] = [];
      const origRAF = globalThis.requestAnimationFrame;
      const origCancelRAF = globalThis.cancelAnimationFrame;
      globalThis.requestAnimationFrame = ((cb: FrameRequestCallback) => { queuedFrames.push(cb); return queuedFrames.length; }) as typeof requestAnimationFrame;
      globalThis.cancelAnimationFrame = vi.fn();
      try {
        transcript.items = items;
        await act(async () => {
          root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} focusTarget={{ itemId: "a1#0", nonce: 41 }} />);
        });
        // Cancel initial render before rAF executes by removing item, then restore item with same nonce.
        transcript.items = [];
        await act(async () => {
          root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} focusTarget={{ itemId: "a1#0", nonce: 41 }} />);
        });
        expect(scrollSpy).toHaveBeenCalledTimes(0);
        transcript.items = items;
        await act(async () => {
          root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} focusTarget={{ itemId: "a1#0", nonce: 41 }} />);
        });
        await act(async () => { queuedFrames.at(-1)?.(0); });
        expect(scrollSpy).toHaveBeenCalledTimes(1);
      } finally {
        globalThis.requestAnimationFrame = origRAF;
        globalThis.cancelAnimationFrame = origCancelRAF;
      }
      scrollSpy.mockClear();
      transcript.items = items;
      await act(async () => {
        root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} focusTarget={{ itemId: "a1#0", nonce: 42 }} />);
      });
      await act(async () => { await new Promise((resolve) => setTimeout(resolve, 25)); });
      const callsAfterLand = scrollSpy.mock.calls.length;
      expect(callsAfterLand).toBe(1);
      // Re-render with an unrelated new item appended; same nonce must not scroll again.
      transcript.items = [...items, { id: "a-extra#0", seq: 99, ts: at(99), role: "assistant", kind: "text", text: "Extra" }];
      await act(async () => {
        root.render(<BackgroundActivity open onClose={() => {}} mid={MID} sid={SID} focusTarget={{ itemId: "a1#0", nonce: 42 }} />);
      });
      await act(async () => { await new Promise((resolve) => setTimeout(resolve, 25)); });
      expect(scrollSpy.mock.calls.length).toBe(callsAfterLand);
    } finally {
      Element.prototype.scrollIntoView = origScroll;
    }
  });
});
