// The socket's side of #1574: a drop is invisible inside the grace, a restart retries at once, and a resumed hello
// refetches nothing while an ordinary one refreshes everything as before.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { appSocketReady, syncConversationFeatures, applyMachine, checkSocket, connect, disconnect, evaluateHubCompat, getState, handleNetworkOffline, handleNetworkOnline, handleVisibilityChange, onAppSocket, onAppSocketOpen, onHello, onPrivateUIStream, onHubEvent, onUIPlacementMessage, reconnectNow, refresh, refreshAssistant, refreshTodos, reset, send } from "./store";
import { clientCompatRefusal, isWriteBlockedByCompat } from "./api";
import { offlineNow } from "./feedback";
import { resetRoster, setRoster } from "./managers";
import { liveEntry, resetLive } from "./live";
import { messageFeedback } from "./message-send";
import { clientInstance } from "./device-id";
import { CROSS_TAB_RELOAD_LOCK_KEY, RELOAD_LOCK_LEASE_MS, resetEdgeAuthForTests } from "./edge-auth";
import { preserveForSignInReload, registerSignInPreserver, resetSignInPreservationForTests, signInPreservationState } from "./sign-in-preservation";

let firstMessages: Promise<void> | undefined;
let mainPending = false;
vi.mock("./first-screen-gate", () => ({
  afterFirstMessages: () => firstMessages ?? Promise.resolve(),
  isFirstScreenGateOpen: () => firstMessages === undefined,
  isMainFirstScreenPending: () => mainPending,
  startupSidebarRead: (_current: unknown, read: () => Promise<void>) => read,
}));

class FakeSocket {
  static OPEN = 1;
  static all: FakeSocket[] = [];
  readyState = 0;
  url: string;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number; reason?: string }) => void) | null = null;
  sent: string[] = [];
  constructor(url: string) {
    this.url = url;
    FakeSocket.all.push(this);
  }
  send(s: string) {
    this.sent.push(s);
  }
  close() {
    this.readyState = 3;
  }
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  push(msg: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
  drop(code = 1006) {
    this.readyState = 3;
    this.onclose?.({ code });
  }
}

const last = () => FakeSocket.all[FakeSocket.all.length - 1];
const fetched = (fetcher: ReturnType<typeof vi.fn>) => fetcher.mock.calls.map((c) => new URL(String(c[0]), "http://hub").pathname);

let fetcher: ReturnType<typeof vi.fn>;

beforeEach(() => {
  vi.useFakeTimers();
  mainPending = false;
  firstMessages = undefined;
  FakeSocket.all = [];
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("location", { protocol: "http:", host: "hub" });
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem: () => {}, removeItem: () => {} });
  vi.stubGlobal("window", { setTimeout: (f: () => void, ms: number) => setTimeout(f, ms), clearTimeout: (t: number) => clearTimeout(t) });
  fetcher = vi.fn().mockImplementation(() => Promise.resolve(new Response("{}", { status: 200 })));
  vi.stubGlobal("fetch", fetcher);
});

afterEach(() => {
  reset();
  resetRoster();
  resetLive();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

/** Connects and says hello on stream s1 at event 5 (with the hub's features, if given); returns the socket. */
function online(features?: string[], receiptVersion?: number) {
  connect();
  const s = last();
  s.open();
  s.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 5, ...(features ? { features } : {}), ...(receiptVersion === undefined ? {} : { message_send_state: receiptVersion }) });
  expect(getState().conn).toBe("online");
  return s;
}

describe("personal Agents on hello", () => {
  const sources = "/api/v1/agents", prefs = `${sources}/prefs`, sessions = `${sources}/sessions`;
  const reads = () => fetched(fetcher).filter((path) => [sources, prefs, sessions].includes(path)).sort();
  const retireLogin = [
    ["logout", reset],
    ["a credential change", () => vi.stubGlobal("localStorage", { getItem: () => "replacement-token", setItem: () => {}, removeItem: () => {} })],
  ] as const;
  let openGate: () => void;

  beforeEach(() => {
    firstMessages = new Promise<void>((resolve) => {
      openGate = () => { firstMessages = undefined; resolve(); };
    });
  });

  it("waits for the first messages before reading sources and sessions, and reads prefs at hello", async () => {
    online(["sessions_list", "agents_page_counts"]);
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toEqual([prefs]);
    openGate();
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toEqual([sources, prefs, sessions]);
    expect(fetcher.mock.calls.map(([url]) => String(url))).toContain(`${sessions}?summary=1&limit=50&with_counts=1`);
  });

  it("reads immediately on a non-resumed reconnect after the gate opens", async () => {
    online();
    openGate();
    await vi.advanceTimersByTimeAsync(0);
    fetcher.mockClear();
    online();
    expect(reads()).toEqual([sources, prefs, sessions]);
  });

  it("schedules only one cold read across non-resumed hellos before the gate opens", async () => {
    online();
    online();
    openGate();
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toEqual([sources, prefs, prefs, sessions]);
  });

  it.each(retireLogin)("drops the pending read after %s", async (_reason, retire) => {
    online();
    retire();
    openGate();
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toEqual([prefs]);
  });

  it.each(retireLogin)("schedules a new read at hello after %s while the gate is still closed", async (_reason, retire) => {
    online();
    retire();
    fetcher.mockClear();
    online();
    expect(reads()).toEqual([prefs]);
    openGate();
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toEqual([sources, prefs, sessions]);
  });
});

describe("reconnecting", () => {
  it("trusts send receipts only after this socket's authenticated capability hello", () => {
    const receipt = (id: string) => ({ type: "message_send_state", machine_id: "m", session_id: "chat", client_msg_id: id, state: "processing", at: "2026-11-12T10:00:00Z" });
    const old = online(["message_send_state"], 1);
    old.push(receipt("first")); expect(messageFeedback("m", "chat", "first")).toBe("processing");
    reconnectNow(); const next = last(); next.open();
    expect(getState().features).toContain("message_send_state"); expect(appSocketReady()).toBe(false);
    next.push(receipt("before-hello")); old.push(receipt("old-socket"));
    expect(messageFeedback("m", "chat", "before-hello")).toBeUndefined();
    expect(messageFeedback("m", "chat", "old-socket")).toBeUndefined();
    next.push({ type: "hello", event_stream: "s1", features: ["message_send_state"], resumed: true }); next.push(receipt("legacy-forgery"));
    expect(messageFeedback("m", "chat", "legacy-forgery")).toBeUndefined();
    next.push({ type: "hello", event_stream: "s1", message_send_state: 1, features: ["message_send_state"], resumed: true }); next.push(receipt("trusted"));
    expect(messageFeedback("m", "chat", "trusted")).toBe("processing");
    vi.stubGlobal("localStorage", { getItem: () => "replacement-token" }); next.push(receipt("retired-credential"));
    expect(messageFeedback("m", "chat", "retired-credential")).toBeUndefined();
  });
  it("retires send receipt trust when the same token gets a new credential epoch", () => {
    const socket = online(["message_send_state"], 1);
    vi.stubGlobal("localStorage", { getItem: (key: string) => key === "persona.credentialEpoch" ? "next-epoch" : "tok" });
    expect(appSocketReady()).toBe(true);
    socket.push({ type: "message_send_state", machine_id: "m", session_id: "chat", client_msg_id: "retired-epoch", state: "processing", at: "2026-11-12T10:00:00Z" });
    expect(messageFeedback("m", "chat", "retired-epoch")).toBeUndefined();
  });
  it("gates private native frames on the current authenticated hello, not cached features or socket open", () => {
    const connections: boolean[] = [], frames: string[] = [];
    const offConnection = onAppSocket((value) => connections.push(value));
    const offFrames = onPrivateUIStream((raw) => frames.push(raw));
    try {
      const old = online(["extension_ui_stream_v1"]);
      expect(appSocketReady()).toBe(true);
      reconnectNow();
      const next = last(); next.open();
      expect(appSocketReady()).toBe(false);
      expect(getState().features).toContain("extension_ui_stream_v1");
      next.push({ type: "extension_ui_stream", event_seq: 999, kind: "snapshot" });
      old.push({ type: "extension_ui_stream", kind: "snapshot" });
      expect(frames).toEqual([]);
      next.push({ type: "hello", event_stream: "s1", event_seq: 5, resumed: true, features: ["extension_ui_stream_v1"] });
      const native = { type: "extension_ui_stream", event_seq: 999, kind: "snapshot" };
      next.push(native);
      expect(frames).toEqual([JSON.stringify(native)]);
      expect(appSocketReady()).toBe(true);
      next.drop(); vi.advanceTimersByTime(600);
      expect(last().url).toContain("event_seq=5"); // private session traffic is never broadcast replay
      expect(connections).toContain(false);
      expect(appSocketReady()).toBe(false);
    } finally { offConnection(); offFrames(); }
  });
  it("runs the hello hooks with that hello's features already in the state", () => {
    // The desktop's registration (lib/attention-signals.ts) reads them in its hook: an empty list there took a current
    // hub for one without desktop_unregister and closed this very socket.
    const seen: string[][] = [];
    const off = onHello(() => seen.push([...getState().features]));
    const s = online(["desktop_unregister"]);
    off();
    expect(seen).toEqual([["desktop_unregister"]]);
    expect(s.readyState).toBe(1);
  });

  it("refuses an existing connection after its credential changes", () => {
    online(["extension_ui_stream_v1"]);
    vi.stubGlobal("localStorage", { getItem: () => "changed-token" });
    expect(appSocketReady()).toBe(false);
  });
  it("first connect sends no resume point; reconnects resume from the last broadcast seen", () => {
    const s = online();
    expect(s.url).toBe("ws://hub/api/v1/ws?features=sessions_list,sessions_list_changes,sessions_delta,session_live,features_changed,extension_ui_stream_v1,persona_contracts_v1,approval_mirrors&platform=web&client_protocol=3&min_hub_protocol=1"); // the session list comes as deltas; status lines are pushed
    s.push({ type: "todos", event_seq: 6 });
    s.push({ type: "items", machine_id: "m", session_id: "x", items: [] });
    s.drop();
    vi.advanceTimersByTime(600);
    expect(last().url).toBe("ws://hub/api/v1/ws?event_stream=s1&event_seq=6&features=sessions_list,sessions_list_changes,sessions_delta,session_live,features_changed,extension_ui_stream_v1,persona_contracts_v1,approval_mirrors&platform=web&client_protocol=3&min_hub_protocol=1");
  });

  it("an ordinary drop stays invisible for 8 s, then shows as before", () => {
    const s = online();
    s.drop();
    expect(getState().conn).toBe("online");
    // the attempts keep failing
    for (let t = 0; t < 7_900; t += 100) {
      vi.advanceTimersByTime(100);
      const cur = last();
      if (cur !== s && cur.readyState === 0) cur.drop();
    }
    expect(getState().conn).toBe("online");
    vi.advanceTimersByTime(200);
    expect(getState().conn).not.toBe("online");
  });

  it("back within the grace: nothing changes and a resumed hello refetches nothing", () => {
    const s = online();
    const seen: string[] = [];
    const off = onHubEvent("hello", (m) => seen.push(String(m.resumed)));
    fetcher.mockClear();
    s.drop();
    vi.advanceTimersByTime(600); // the first retry is within 600 ms
    const n = last();
    expect(n).not.toBe(s);
    n.open();
    n.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 7, resumed: true });
    expect(getState().conn).toBe("online");
    expect(seen).toEqual(["true"]);
    expect(fetched(fetcher)).toEqual([]);
    off();
  });

  it("a hello that did not resume refreshes everything, as before", async () => {
    const s = online();
    await vi.advanceTimersByTimeAsync(0);
    fetcher.mockClear();
    s.drop();
    vi.advanceTimersByTime(600);
    last().open();
    last().push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 9, resumed: false });
    await vi.advanceTimersByTimeAsync(0);
    expect(fetched(fetcher)).toEqual(expect.arrayContaining(["/api/v1/interactions", "/api/v1/machines", "/api/v1/todos"]));
    expect(fetched(fetcher)).not.toContain("/api/v1/sessions"); // cached legacy rows + socket recovery, never another full-list download
  });

  it("a restart retries at once and stays invisible for 30 s", () => {
    const s = online();
    s.push({ type: "hub_restarting", back_in_ms: 2000 });
    s.drop(1001);
    expect(getState().conn).toBe("online");
    const before = FakeSocket.all.length;
    vi.advanceTimersByTime(400);
    expect(FakeSocket.all.length).toBe(before + 1); // retried within 150–400 ms
    for (let t = 400; t < 29_500; t += 100) {
      const cur = last();
      if (cur.readyState === 0) cur.drop(1006);
      vi.advanceTimersByTime(100);
    }
    expect(getState().conn).toBe("online");
    // quick retries: about one a second
    expect(FakeSocket.all.length - before).toBeGreaterThan(20);
    last().drop(1006);
    vi.advanceTimersByTime(1_000);
    expect(getState().conn).not.toBe("online"); // as before: connecting while an attempt runs, offline between
  });

  it("disconnect cancels a reconnect already scheduled (signed out after a drop: no socket with an empty token)", () => {
    const s = online();
    s.drop();
    disconnect(); // e.g. a 401 signs out before the retry fires
    const before = FakeSocket.all.length;
    vi.advanceTimersByTime(20_000);
    expect(FakeSocket.all.length).toBe(before);
  });

  it("close code 1001 alone counts as a restart", () => {
    const s = online();
    s.drop(1001);
    vi.advanceTimersByTime(20_000);
    expect(getState().conn).toBe("online");
  });

  it("keeps increasing ordinary backoff until an authenticated hello arrives", () => {
    const random = vi.spyOn(Math, "random").mockReturnValue(0.5);
    try {
      online().drop();
      vi.advanceTimersByTime(449);
      expect(FakeSocket.all).toHaveLength(1);
      vi.advanceTimersByTime(1);
      expect(FakeSocket.all).toHaveLength(2);

      last().open();
      last().drop(); // open, but no hello: the first retry must not reset the backoff
      vi.advanceTimersByTime(1199);
      expect(FakeSocket.all).toHaveLength(2);
      vi.advanceTimersByTime(1);
      expect(FakeSocket.all).toHaveLength(3);

      last().open();
      last().drop();
      vi.advanceTimersByTime(2400);
      expect(FakeSocket.all).toHaveLength(4);

      last().open();
      last().push({ type: "hello", event_stream: "s1", event_seq: 6, resumed: true });
      last().drop();
      vi.advanceTimersByTime(450);
      expect(FakeSocket.all).toHaveLength(5); // a real hello starts a fresh backoff sequence
    } finally {
      random.mockRestore();
    }
  });

  it("keeps restart backoff across pre-hello drops and resets it only after hello", () => {
    const random = vi.spyOn(Math, "random").mockReturnValue(0.5);
    try {
      const first = online();
      first.push({ type: "hub_restarting" });
      first.drop(1001);
      vi.advanceTimersByTime(275);
      expect(FakeSocket.all).toHaveLength(2);

      last().open();
      last().drop();
      vi.advanceTimersByTime(749);
      expect(FakeSocket.all).toHaveLength(2);
      vi.advanceTimersByTime(1);
      expect(FakeSocket.all).toHaveLength(3);

      last().open();
      last().push({ type: "hello", event_stream: "s1", event_seq: 6, resumed: true });
      last().drop(1001);
      vi.advanceTimersByTime(275);
      expect(FakeSocket.all).toHaveLength(4);
    } finally {
      random.mockRestore();
    }
  });
});

describe("live pushes (#1963)", () => {
  it("asks for session_live and hands each live message to lib/live", () => {
    const s = online();
    expect(s.url).toContain("session_live");
    s.push({ type: "live", machine_id: "m", session_id: "x", live: { verb: "Frosting", tokens_down: 1200 } });
    expect(liveEntry("m", "x")?.live).toEqual({ verb: "Frosting", tokens_down: 1200 });
    s.push({ type: "live", machine_id: "m", session_id: "x", live: null });
    expect(liveEntry("m", "x")).toBeUndefined();
    resetLive();
  });

  it("a hello that did not resume forgets every line; a resumed one keeps them", () => {
    const s = online();
    s.push({ type: "live", machine_id: "m", session_id: "x", live: { verb: "Frosting" } });
    s.drop(1006);
    vi.advanceTimersByTime(1000);
    last().open();
    last().push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 6, resumed: true });
    expect(liveEntry("m", "x")?.live).toEqual({ verb: "Frosting" });
    last().drop(1006);
    vi.advanceTimersByTime(1000);
    last().open();
    last().push({ type: "hello", server_version: "v1", event_stream: "s2", event_seq: 1, resumed: false });
    expect(liveEntry("m", "x")).toBeUndefined(); // nothing is replayed, so the lines from before the drop are gone
    resetLive();
  });
});

describe("the facts behind the pill (lib/connection.ts)", () => {
  it("a drop records since when and the next try; a restart is told; hello clears them", () => {
    const s = online();
    vi.setSystemTime(50_000);
    s.push({ type: "hub_restarting" });
    s.drop(1001);
    const link = getState().link;
    expect(link.lastOnline).toBe(50_000);
    expect(link.restarting).toBe(true);
    expect(link.nextTry).toBeGreaterThan(50_000);
    vi.advanceTimersByTime(400);
    last().open();
    last().push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 5, resumed: true });
    expect(getState().link.restarting).toBe(false);
    expect(getState().link.nextTry).toBe(0);
  });

  it("立即重试 opens a socket now instead of waiting for the backoff", () => {
    const s = online();
    s.drop();
    for (let i = 0; i < 4; i++) {
      vi.advanceTimersByTime(20_000);
      if (last().readyState === 0) last().drop();
    }
    const before = FakeSocket.all.length;
    reconnectNow();
    expect(FakeSocket.all.length).toBe(before + 1);
  });

  it("the phase stays put while the hub is down: a new attempt does not move offline back to connecting", () => {
    const s = online();
    s.drop();
    vi.advanceTimersByTime(9_000); // past the grace
    for (let i = 0; i < 6 && getState().conn !== "offline"; i++) {
      if (last().readyState === 0) last().drop();
      vi.advanceTimersByTime(20_000);
    }
    expect(getState().conn).toBe("offline");
    // every later attempt, while its socket is opening and after it fails
    for (let i = 0; i < 4; i++) {
      vi.advanceTimersByTime(20_000); // the next attempt has started
      expect(last().readyState).toBe(0);
      expect(getState().conn).toBe("offline");
      last().drop();
      expect(getState().conn).toBe("offline");
    }
    reconnectNow();
    expect(getState().conn).toBe("offline");
  });

  it("a restart is told for 5 minutes at most, then it is just out of reach", () => {
    const s = online();
    vi.setSystemTime(100_000);
    s.push({ type: "hub_restarting" });
    s.drop(1001);
    vi.advanceTimersByTime(60_000);
    if (last().readyState === 0) last().drop();
    expect(getState().link.restarting).toBe(true);
    for (let t = 0; t < 300_000; t += 15_000) {
      vi.advanceTimersByTime(15_000);
      if (last().readyState === 0) last().drop();
    }
    expect(getState().link.restarting).toBe(false);
    expect(getState().conn).toBe("offline");
  });

  it("an error toast while out of reach is the calm line (the probe the store registers)", () => {
    const s = online();
    expect(offlineNow()).toBeNull();
    s.drop();
    expect(offlineNow()).toBe("hub"); // inside the grace too: the socket is gone
  });
});

describe("a slow refresh() does not put back an older snapshot", () => {
  type Held = Record<string, ((body: unknown, init?: ResponseInit) => void)[]>;
  /** GETs whose path is in `held` wait until their turn is resolved; the rest answer `answers[path]` (or {}) at once. */
  function holdFetch(held: string[], answers: Record<string, unknown> = {}): Held {
    const turns: Held = Object.fromEntries(held.map((p) => [p, []]));
    const reply = (body: unknown, { status = 200, headers }: ResponseInit = {}) => ({
      ok: status === 200, status, headers: new Headers(headers), text: async () => status === 304 ? "" : JSON.stringify(body),
    });
    fetcher.mockImplementation(async (url: string) => {
      const path = new URL(String(url), "http://hub").pathname.replace(/^\/api\/v1/, "");
      if (turns[path]) return new Promise((resolve) => turns[path].push((body, init) => resolve(reply(body, init))));
      return reply(answers[path] ?? {});
    });
    return turns;
  }
  const settle = async () => {
    for (let i = 0; i < 20; i++) await Promise.resolve();
  };
  const session = (machine_id: string, session_id: string, state: string) => ({ machine_id, session_id, state, title: session_id });
  const validators = (path: string) => fetcher.mock.calls
    .filter(([url]) => new URL(String(url), "http://hub").pathname === `/api/v1${path}`)
    .map(([, init]) => new Headers(init?.headers).get("If-None-Match"));
  const todoValidators = () => validators("/todos");

  it("waits for task discovery even when another sidebar caller reads before hello", async () => {
    mainPending = true;
    const held = holdFetch(["/assistant", "/tasks"]);
    connect();
    mainPending = false;
    const pending = Promise.all([refreshTodos({ coalesce: true }), refreshTodos({ invalidate: true })]);
    await settle();
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
    last().open();
    last().push({ type: "hello", features: ["tasks_contracts_v1"] });
    await settle();
    expect(held["/tasks"]).toHaveLength(1);
    const headers = { "X-Persona-Tasks-Owner-Rows": "1" };
    for (const reply of held["/tasks"]) reply({ tasks: [] }, { headers });
    await settle();
    for (const reply of held["/tasks"]) reply({ tasks: [] }, { headers });
    await pending;
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
  });

  it("does not assume a legacy hub when hello precedes manager registration", async () => {
    mainPending = true;
    const held = holdFetch(["/assistant", "/tasks"]);
    online([]);
    await settle();
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
    held["/assistant"][0]({ main: "main" });
    await vi.advanceTimersByTimeAsync(4250);
    expect(fetched(fetcher)).not.toContain("/api/v1/tasks");
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
    last().push({ type: "features_changed", features: ["tasks_contracts_v1"] });
    await settle();
    expect(fetched(fetcher)).toContain("/api/v1/tasks");
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
  });

  it("re-reads through /tasks when the contract arrives after the legacy discovery window", async () => {
    mainPending = true;
    const turns = holdFetch(["/assistant", "/todos", "/tasks"]);
    online([]);
    await settle();
    // An empty roster keeps discovery pending for one extra interval; after the bound it releases without contracts.
    await vi.advanceTimersByTimeAsync(8000);
    expect(turns["/todos"]).toHaveLength(1);
    turns["/todos"][0]({ todos: [] });
    await settle();
    expect(fetched(fetcher)).toContain("/api/v1/todos");

    last().push({ type: "features_changed", features: ["tasks_contracts_v1"] });
    await settle();
    // The invalidating refresh must reach /tasks (the active backbone), not issue a second legacy read.
    expect(turns["/tasks"]).toHaveLength(1);
    turns["/tasks"][0]({ tasks: [], next_cursor: undefined }, { headers: { "X-Persona-Tasks-Owner-Rows": "1" } });
    await settle();
    expect(fetched(fetcher).filter((p) => p === "/api/v1/todos")).toHaveLength(1);
  });

  it("releases immediately on the first interval once the default manager roster entry is known without the contract", async () => {
    mainPending = true;
    setRoster({ default: "assistant", managers: [{ id: "assistant", name: "assistant", online: true }] });
    const held = holdFetch(["/assistant", "/tasks"]);
    online([]);
    held["/assistant"][0]({ main: "main" });
    await vi.advanceTimersByTimeAsync(3999);
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
    await vi.advanceTimersByTimeAsync(1);
    // The roster entry exists and omits the contract (hub omits false), so a legacy hub is known and does not wait
    // through the second four-second interval.
    expect(fetched(fetcher)).toContain("/api/v1/todos");
    expect(fetched(fetcher)).not.toContain("/api/v1/tasks");
  });

  it("extends discovery only while the default manager roster entry has not arrived", async () => {
    mainPending = true;
    // No roster yet: the profile alone must not settle the contract status.
    setRoster(null);
    const held = holdFetch(["/assistant", "/tasks"]);
    online([]);
    held["/assistant"][0]({ main: "main" });
    await vi.advanceTimersByTimeAsync(4000);
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
    // The roster arrives without the contract: the next interval releases to legacy.
    setRoster({ default: "assistant", managers: [{ id: "assistant", name: "assistant", online: true }] });
    await vi.advanceTimersByTimeAsync(4000);
    expect(fetched(fetcher)).toContain("/api/v1/todos");
    expect(fetched(fetcher)).not.toContain("/api/v1/tasks");
  });

  it("keeps waiting while the default manager is offline in the roster", async () => {
    mainPending = true;
    // The hub sends no task flags for a disconnected manager, so the entry says nothing about its contract yet.
    setRoster({ default: "assistant", managers: [{ id: "assistant", name: "assistant", online: false }] });
    const held = holdFetch(["/assistant", "/tasks"]);
    online([]);
    held["/assistant"][0]({ main: "main" });
    await vi.advanceTimersByTimeAsync(4250);
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
    last().push({ type: "features_changed", features: ["tasks_contracts_v1"] });
    await settle();
    expect(fetched(fetcher)).toContain("/api/v1/tasks");
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
  });

  it("bounds the wait for an older hub and drops a deferred read at logout", async () => {
    mainPending = true;
    holdFetch(["/assistant"]);
    connect();
    const pending = refreshTodos();
    await settle();
    expect(fetched(fetcher)).not.toContain("/api/v1/todos");
    await vi.advanceTimersByTimeAsync(4000);
    await pending;
    expect(todoValidators()).toHaveLength(1);
    reset();
    connect();
    const stale = refreshTodos();
    reset();
    await vi.advanceTimersByTimeAsync(4000);
    await stale;
    expect(todoValidators()).toHaveLength(1);
  });

  it("starts both cold sidebar reads before the socket opens and waits for them on hello", async () => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    const sock = last();
    expect(sock.readyState).toBe(0);
    expect(turns["/assistant"]).toHaveLength(1);
    expect(turns["/todos"]).toHaveLength(1);

    sock.open();
    sock.push({ type: "hello" });
    await settle();
    expect(turns["/assistant"]).toHaveLength(1);
    expect(turns["/todos"]).toHaveLength(1);

    turns["/assistant"][0]({ main: "initial" });
    turns["/todos"][0]({ todos: [] });
    await settle();
    expect(turns["/assistant"]).toHaveLength(2);
    expect(turns["/todos"]).toHaveLength(2);
    turns["/assistant"][1]({ main: "current" });
    turns["/todos"][1]({ todos: [] });
    await settle();
  });

  it("shows cold sidebar data before a slow hello and refreshes again on hello", async () => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    last().open();
    expect(turns["/assistant"]).toHaveLength(1);
    expect(turns["/todos"]).toHaveLength(1);
    turns["/assistant"][0]({ main: "initial" });
    turns["/todos"][0]({ todos: [{ id: "initial" }] });
    await settle();
    expect(getState().assistant?.main).toBe("initial");
    expect(getState().todos.map((todo) => todo.id)).toEqual(["initial"]);
    expect(getState().loaded).toBe(false);
    last().push({ type: "hello" });
    turns["/assistant"][1]({ main: "current" });
    turns["/todos"][1]({ todos: [{ id: "current" }] });
    await settle();
    expect(getState().assistant?.main).toBe("current");
    expect(getState().todos.map((todo) => todo.id)).toEqual(["current"]);
  });

  it("serializes the first hello reads behind their respective cold sidebar reads", async () => {
    const etag = 'W/"t1-initial"';
    const assistantETag = 'W/"a1-initial"';
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    last().open();
    expect(todoValidators()).toEqual([null]);
    expect(turns["/assistant"]).toHaveLength(1);
    last().push({ type: "hello" });
    await settle();
    expect(todoValidators()).toEqual([null]);
    expect(turns["/assistant"]).toHaveLength(1);

    turns["/todos"][0]({ todos: [{ id: "initial" }] }, { headers: { ETag: etag } });
    await settle();
    expect(todoValidators()).toEqual([null, etag]);
    expect(turns["/assistant"]).toHaveLength(1);
    const list = getState().todos;
    expect(list.map((todo) => todo.id)).toEqual(["initial"]);
    turns["/todos"][1](null, { status: 304 });
    await settle();
    expect(getState().todos).toBe(list);
    expect(getState().todosError).toBeNull();

    turns["/assistant"][0]({ manager: "assistant", main: "initial" }, { headers: { ETag: assistantETag } });
    await settle();
    expect(turns["/assistant"]).toHaveLength(2);
    expect(getState().loaded).toBe(false);
    expect(validators("/assistant")).toEqual([null, assistantETag]);
    const initial = getState().assistant;
    expect(initial?.main).toBe("initial");
    turns["/assistant"][1](null, { status: 304 });
    await settle();
    expect(getState().assistant).toEqual(initial);
    expect(getState().loaded).toBe(true);
    expect(todoValidators()).toEqual([null, etag]);
    expect(turns["/assistant"]).toHaveLength(2);
  });

  it("re-reads both lists normally when the cold reads fail after hello", async () => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    last().open();
    last().push({ type: "hello" });
    turns["/assistant"][0]({}, { status: 503 });
    turns["/todos"][0]({}, { status: 503 });
    await settle();
    expect(todoValidators()).toEqual([null, null]);
    expect(turns["/assistant"]).toHaveLength(2);
    turns["/assistant"][1]({ main: "current" });
    turns["/todos"][1]({ todos: [{ id: "current" }] });
    await settle();
    expect(getState().assistant?.main).toBe("current");
    expect(getState().todos.map((todo) => todo.id)).toEqual(["current"]);
    expect(getState().assistantError).toBeNull();
    expect(getState().todosError).toBeNull();
  });

  it("discards a cold sidebar read that finishes after a replacement socket's hello read", async () => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    last().open();
    expect(turns["/assistant"]).toHaveLength(1);
    expect(turns["/todos"]).toHaveLength(1);
    reconnectNow();
    last().open();
    last().push({ type: "hello" });
    expect(turns["/assistant"]).toHaveLength(2);
    expect(turns["/todos"]).toHaveLength(2);
    turns["/assistant"][1]({ main: "current" });
    turns["/todos"][1]({ todos: [{ id: "current" }] });
    await settle();
    turns["/assistant"][0]({ main: "old" });
    turns["/todos"][0]({ todos: [{ id: "old" }] });
    await settle();
    expect(getState().assistant?.main).toBe("current");
    expect(getState().todos.map((todo) => todo.id)).toEqual(["current"]);
    expect(getState().loaded).toBe(true);
  });

  it("coalesces passive pre-hello reads with the startup reads and detaches them on a non-resumed reconnect", async () => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    last().open();
    void refreshAssistant({ coalesce: true }).catch(() => {});
    void refreshTodos({ coalesce: true });
    expect(turns["/assistant"]).toHaveLength(1);
    expect(turns["/todos"]).toHaveLength(1);

    // Non-resumed reconnect issues fresh reads and detaches pre-hello GETs.
    reconnectNow();
    last().open();
    last().push({ type: "hello" });
    expect(turns["/assistant"]).toHaveLength(2);
    expect(turns["/todos"]).toHaveLength(2);

    // A passive read mounted after hello must not join the still-in-flight pre-hello GET and overwrite newer state.
    const postHelloPassive = refreshTodos({ coalesce: true });
    expect(turns["/todos"]).toHaveLength(3);
    turns["/assistant"][1]({ main: "post-hello" });
    turns["/todos"][1]({ todos: [{ id: "post-hello" }] });
    turns["/todos"][2]({ todos: [{ id: "post-hello" }] });
    await postHelloPassive;
    await settle();
    turns["/assistant"][0]({ main: "pre-hello-stale" });
    turns["/todos"][0]({ todos: [{ id: "pre-hello-stale" }] });
    await settle();
    expect(getState().assistant?.main).toBe("post-hello");
    expect(getState().todos.map((todo) => todo.id)).toEqual(["post-hello"]);
  });

  it("retries failed cold sidebar reads on hello", async () => {
    fetcher.mockImplementation(async () => new Response("{}", { status: 503 }));
    connect();
    last().open();
    await settle();
    expect(getState().assistantError).toBeTruthy();
    expect(getState().todosError).toBeTruthy();
    holdFetch([], { "/assistant": { main: "recovered" }, "/todos": { todos: [{ id: "recovered" }] } });
    last().push({ type: "hello" });
    await settle();
    expect(getState().assistant?.main).toBe("recovered");
    expect(getState().todos.map((todo) => todo.id)).toEqual(["recovered"]);
    expect(getState().assistantError).toBeNull();
    expect(getState().todosError).toBeNull();
  });

  it("drops cold sidebar responses after the credential changes", async () => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    vi.stubGlobal("localStorage", { getItem: () => "other-token" });
    turns["/assistant"][0]({ main: "old" });
    turns["/todos"][0]({ todos: [{ id: "old" }] });
    await settle();
    expect(getState().assistant).toBeNull();
    expect(getState().todos).toEqual([]);
    expect(getState().todosLoaded).toBe(false);
  });

  it("does not wait for cold reads from a previous credential at hello", () => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    last().open();
    vi.stubGlobal("localStorage", { getItem: () => "other-token" });
    last().push({ type: "hello" });
    expect(turns["/assistant"]).toHaveLength(2);
    expect(turns["/todos"]).toHaveLength(2);
  });

  it.each([
    ["disconnect", disconnect],
    ["a credential change", () => vi.stubGlobal("localStorage", { getItem: () => "other-token" })],
  ] as const)("drops waiting hello reads after %s", async (_reason, retire) => {
    const turns = holdFetch(["/assistant", "/todos"]);
    connect();
    last().open();
    last().push({ type: "hello" });
    retire();
    turns["/assistant"][0]({ main: "initial" });
    turns["/todos"][0]({ todos: [{ id: "initial" }] });
    await settle();
    expect(turns["/assistant"]).toHaveLength(1);
    expect(turns["/todos"]).toHaveLength(1);
  });

  it("a machines push that comes while GET /machines is out wins over its answer", async () => {
    const turns = holdFetch(["/machines"]);
    const s = online(); // the hello refreshes
    await settle();
    expect(turns["/machines"]).toHaveLength(1);
    s.push({ type: "machines", machines: [{ id: "a", name: "A", online: false }] });
    turns["/machines"][0]({ machines: [{ id: "a", name: "A", online: true }] });
    await settle();
    expect(getState().loaded).toBe(true);
    expect(getState().machines).toEqual([{ id: "a", name: "A", online: false }]);
  });

  it("applyMachine() while GET /machines is out wins over its answer", async () => {
    const turns = holdFetch(["/machines"]);
    online();
    await settle();
    turns["/machines"][0]({ machines: [{ id: "a", name: "A", online: true, engine: "herdr" }] });
    await settle();
    const later = refresh();
    await settle();
    applyMachine({ id: "a", name: "A", online: true, engine: "orca" });
    turns["/machines"][1]({ machines: [{ id: "a", name: "A", online: true, engine: "herdr" }] });
    await later;
    expect(getState().machines[0].engine).toBe("orca");
  });

  it("a hub without deltas: a sessions push while GET /sessions is out keeps that machine's pushed list", async () => {
    const turns = holdFetch(["/sessions"]);
    const s = online(); // the hello says no sessions_delta
    await settle();
    s.push({ type: "sessions", machine_id: "m", sessions: [session("m", "x", "working")] });
    turns["/sessions"][0]({ sessions: [session("m", "x", "idle"), session("n", "y", "idle")] });
    await settle();
    expect(getState().sessions.m.map((x) => x.state)).toEqual(["working"]);
    expect(getState().sessions.n.map((x) => x.session_id)).toEqual(["y"]); // a machine not pushed takes the answer
  });

  it("reset() while a refresh() is out: its answers belong to the old login and are dropped", async () => {
    const turns = holdFetch(["/sessions"], { "/machines": { machines: [{ id: "a", name: "A", online: true }] } });
    online();
    await settle();
    reset();
    turns["/sessions"][0]({ sessions: [session("a", "x", "idle")] });
    await settle();
    const st = getState();
    expect(st.loaded).toBe(false);
    expect(st.machines).toEqual([]);
    expect(st.sessions).toEqual({});
  });

  it("two overlapping refreshes: the older one answering last does not undo the newer one", async () => {
    const turns = holdFetch(["/machines"]);
    online(); // the first refresh
    await settle();
    const newer = refresh();
    await settle();
    expect(turns["/machines"]).toHaveLength(2);
    turns["/machines"][1]({ machines: [{ id: "a", name: "A", online: false }] });
    await newer;
    turns["/machines"][0]({ machines: [{ id: "a", name: "A", online: true }] });
    await settle();
    expect(getState().machines).toEqual([{ id: "a", name: "A", online: false }]);
  });

  it("refreshes answered in order are all applied", async () => {
    const turns = holdFetch(["/machines"]);
    online();
    await settle();
    turns["/machines"][0]({ machines: [{ id: "a", name: "A", online: true }] });
    await settle();
    expect(getState().machines[0].online).toBe(true);
    const next = refresh();
    await settle();
    turns["/machines"][1]({ machines: [{ id: "a", name: "A", online: false }] });
    await next;
    expect(getState().machines[0].online).toBe(false);
  });
});

describe("client_hello heartbeat", () => {
  it("asks for a 45 s pong timeout and leaves the interval to the hub, on every connection", () => {
    connect();
    last().open();
    last().drop();
    vi.advanceTimersByTime(1_000);
    last().open();
    expect(FakeSocket.all.length).toBe(2);
    for (const s of FakeSocket.all) {
      const hello = s.sent.map((m) => JSON.parse(m)).find((m) => m.type === "client_hello");
      expect(hello.heartbeat).toEqual({ pong_timeout: 45 });
    }
  });

  it("names this browser's notification device, so the hub pushes nothing to it while a page is open (#7459)", () => {
    connect();
    last().open();
    const hello = last().sent.map((m) => JSON.parse(m)).find((m) => m.type === "client_hello");
    expect(hello.device_id).toBeTruthy();
    expect(hello.device_id).toBe(localStorage.getItem("persona.notifyDevice"));
  });

  it("names this tab's instance, matching the REST capability binding", () => {
    connect();
    last().open();
    const hello = last().sent.map((m) => JSON.parse(m)).find((m) => m.type === "client_hello");
    expect(hello.instance).toBeTruthy();
    expect(hello.instance).toBe(clientInstance);
  });
});

describe("keeping a quiet connection (app_ping)", () => {
  const pings = (s: FakeSocket) => s.sent.map((m) => JSON.parse(m)).filter((m) => m.type === "ping");
  /** Lets ms go by, looking at the socket every 5 s as the page does. */
  const idle = (ms: number, onTick?: () => void) => {
    for (let t = 0; t < ms; t += 5_000) {
      vi.advanceTimersByTime(5_000);
      checkSocket();
      onTick?.();
    }
  };

  it("an idle hub that answers its pings keeps the socket: no reconnect every 70 s", () => {
    const s = online(["app_ping"]);
    const sockets = FakeSocket.all.length;
    let answered = 0;
    // five quiet minutes: the hub pushes nothing, but answers every ping it is sent
    idle(300_000, () => {
      for (const p of pings(s).slice(answered)) s.push({ type: "pong", id: p.id });
      answered = pings(s).length;
    });
    expect(answered).toBeGreaterThan(5);
    expect(FakeSocket.all.length).toBe(sockets);
  });

  it("a hub that stops answering is reconnected", () => {
    const s = online(["app_ping"]);
    const sockets = FakeSocket.all.length;
    idle(80_000); // pings go out, no pong comes back
    expect(pings(s).length).toBeGreaterThan(0);
    expect(FakeSocket.all.length).toBeGreaterThan(sockets);
  });

  it("a hub without app_ping is sent no ping, and a quiet socket is still reconnected", () => {
    const s = online([]);
    const sockets = FakeSocket.all.length;
    idle(80_000);
    expect(pings(s)).toEqual([]);
    expect(FakeSocket.all.length).toBeGreaterThan(sockets);
  });

  it("drives socket checks from the active connection timer and clears it on disconnect", () => {
    const s = online(["app_ping"]);
    const sockets = FakeSocket.all.length;
    // Advancing the connection's clock alone drives app_ping.
    vi.advanceTimersByTime(30_000);
    expect(pings(s).length).toBeGreaterThan(0);
    // Disconnecting stops the heartbeat interval so no further pings or reconnects fire.
    const pingsBeforeDisconnect = pings(s).length;
    disconnect();
    vi.advanceTimersByTime(120_000);
    expect(pings(s).length).toBe(pingsBeforeDisconnect);
    expect(FakeSocket.all.length).toBe(sockets);
  });

  it("releases each heartbeat on replacement, close and disconnect", () => {
    const start = vi.spyOn(globalThis, "setInterval");
    const stop = vi.spyOn(globalThis, "clearInterval");
    try {
      const open = () => {
        const index = start.mock.calls.length;
        last().open();
        expect(start.mock.calls[index]?.[1]).toBe(5_000);
        return start.mock.results[index].value;
      };
      connect();
      const first = open();
      connect();
      expect(stop).toHaveBeenCalledWith(first);
      const second = open();
      last().drop();
      expect(stop).toHaveBeenCalledWith(second);
      connect();
      const third = open();
      disconnect();
      expect(stop).toHaveBeenCalledWith(third);
    } finally {
      start.mockRestore();
      stop.mockRestore();
    }
  });
});

describe("stale HTTP upgrade probe races (#15754)", () => {
  const settle = async () => {
    for (let i = 0; i < 20; i++) await Promise.resolve();
  };

  function deferResponse() {
    let resolve!: (r: Response) => void;
    const promise = new Promise<Response>((r) => {
      resolve = r;
    });
    return { promise, resolve };
  }

  it("ignores a stale 5xx health probe settling after WS hello reconnect", async () => {
    const health = deferResponse();
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return health.promise;
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    last().drop(1006); // failed upgrade triggers probeEdge -> /api/v1/health
    vi.advanceTimersByTime(600);
    const recovered = last();
    recovered.open();
    recovered.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1, resumed: true });
    expect(getState().conn).toBe("online");
    expect(getState().link.lastError).toBeUndefined();

    // Late 503 from the earlier failed attempt must not poison state.link.lastError while online.
    health.resolve(
      new Response(JSON.stringify({ error: "stale gateway timeout" }), {
        status: 503,
        statusText: "Service Unavailable",
        headers: { "Content-Type": "application/json" },
      }),
    );
    await settle();
    expect(getState().link.lastError).toBeUndefined();
  });

  it("ignores a stale probeCredential failure settling after WS hello reconnect", async () => {
    const machines = deferResponse();
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return Promise.resolve(new Response("{}", { status: 200 }));
      if (String(url).endsWith("/api/v1/machines")) return machines.promise;
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    last().drop(1006); // /health returns 200 -> starts probeCredential GET /machines
    await settle();
    expect(fetched(fetcher)).toContain("/api/v1/machines");

    vi.advanceTimersByTime(600);
    const recovered = last();
    recovered.open();
    recovered.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1, resumed: true });
    expect(getState().conn).toBe("online");
    expect(getState().link.lastError).toBeUndefined();

    // Late 503 ApiError from the earlier probeCredential must not poison state.link.lastError.
    machines.resolve(
      new Response(JSON.stringify({ error: "stale credential probe failure" }), {
        status: 503,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await settle();
    expect(getState().link.lastError).toBeUndefined();
  });

  it("ignores a stale 5xx health probe settling after disconnect() and reset()", async () => {
    const health = deferResponse();
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return health.promise;
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    last().drop(1006);
    disconnect();
    reset();

    health.resolve(
      new Response(JSON.stringify({ error: "old hub error" }), {
        status: 502,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await settle();
    expect(getState().link.lastError).toBeUndefined();
  });

  it("ignores a stale probe settling after the credential token changes", async () => {
    const health = deferResponse();
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return health.promise;
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    last().drop(1006);
    vi.stubGlobal("localStorage", { getItem: () => "new-hub-token", setItem: () => {}, removeItem: () => {} });

    health.resolve(
      new Response(JSON.stringify({ error: "old token error" }), {
        status: 503,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await settle();
    expect(getState().link.lastError).toBeUndefined();
  });

  it("allows a new disconnect episode to probe even while a superseded probe from before hello is still hanging", async () => {
    const health1 = deferResponse();
    const health2 = deferResponse();
    let healthCalls = 0;
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) {
        healthCalls++;
        return healthCalls === 1 ? health1.promise : health2.promise;
      }
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    // Episode 1 fails -> starts health1 (still hanging).
    connect();
    const firstSock = last();
    firstSock.drop(1006);
    expect(healthCalls).toBe(1);

    // Reconnect succeeds with hello -> supersedes health1.
    vi.advanceTimersByTime(600);
    const live = last();
    expect(live).not.toBe(firstSock);
    live.open();
    live.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1, resumed: true });
    expect(getState().conn).toBe("online");

    // Episode 2: live socket drops, then the reconnect attempt fails upgrade while health1 is STILL unresolved.
    live.drop(1006);
    vi.advanceTimersByTime(600);
    const retrySock = last();
    expect(retrySock).not.toBe(live);
    retrySock.drop(1006);
    expect(healthCalls).toBe(2);

    // Episode 2 probe reports fresh error.
    health2.resolve(
      new Response(JSON.stringify({ error: "fresh outage error" }), {
        status: 502,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await settle();
    expect(getState().link.lastError).toBe("fresh outage error");

    // Stale health1 finally resolves with an old error — must not overwrite Episode 2's fresh error.
    health1.resolve(
      new Response(JSON.stringify({ error: "ancient outage error" }), {
        status: 503,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await settle();
    expect(getState().link.lastError).toBe("fresh outage error");
  });

  it("does not launch probeCredential when a stale 200 health settles after hello", async () => {
    const health = deferResponse();
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return health.promise;
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    const firstSock = last();
    firstSock.drop(1006);
    vi.advanceTimersByTime(600);
    const live = last();
    expect(live).not.toBe(firstSock);
    live.open();
    live.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1, resumed: true });
    fetcher.mockClear();

    health.resolve(new Response("{}", { status: 200 }));
    await settle();
    expect(fetched(fetcher)).not.toContain("/api/v1/machines");
  });

  it("ignores a stale 200 probeCredential settling during a later outage so fresh lastError stays intact", async () => {
    const machines1 = deferResponse();
    let healthCalls = 0;
    let machineCalls = 0;
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) {
        healthCalls++;
        if (healthCalls === 1) return Promise.resolve(new Response("{}", { status: 200 }));
        return Promise.resolve(new Response(JSON.stringify({ error: "episode 2 error" }), { status: 502, headers: { "Content-Type": "application/json" } }));
      }
      if (String(url).endsWith("/api/v1/machines")) {
        machineCalls++;
        if (machineCalls === 1) return machines1.promise;
        return Promise.resolve(new Response("{}", { status: 200 }));
      }
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    // Episode 1: /health -> 200, starts probeCredential GET /machines (machines1).
    connect();
    const firstSock = last();
    firstSock.drop(1006);
    await settle();
    expect(machineCalls).toBe(1);

    // Reconnect succeeds (hello resumed -> no refresh GET /machines), then drops again into Episode 2.
    vi.advanceTimersByTime(600);
    const live = last();
    expect(live).not.toBe(firstSock);
    live.open();
    live.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1, resumed: true });

    live.drop(1006);
    vi.advanceTimersByTime(600);
    last().drop(1006); // Episode 2 /health returns 502 -> sets lastError = "episode 2 error"
    await settle();
    expect(getState().link.lastError).toBe("episode 2 error");

    // Stale Episode 1 probeCredential resolves 200 OK — must NOT clear Episode 2's fresh lastError.
    machines1.resolve(new Response(JSON.stringify({ machines: [] }), { status: 200 }));
    await settle();
    expect(getState().link.lastError).toBe("episode 2 error");

    // disconnect() clears stale lastError so a later connect() starts clean.
    disconnect();
    expect(getState().link.lastError).toBeUndefined();
  });
});

it("recovers live conversation features after hello and ignores older rosters or superseded reads", () => {
  online(["assistant_model_pick"]);
  const initial = getState().features;
  const live = { online: true, assistant_segments: true, assistant_direction_clear: true, assistant_new_segment: true };
  syncConversationFeatures(initial, live);
  const ready = getState().features;
  expect(ready).toEqual(["assistant_model_pick", "assistant_segments", "assistant_direction_clear", "assistant_new_segment"]);
  syncConversationFeatures(initial, { ...live, online: false });
  syncConversationFeatures(ready, { online: true });
  expect(getState().features).toBe(ready);
  syncConversationFeatures(ready, { ...live, assistant_direction_clear: false, assistant_new_segment: false });
  expect(getState().features).toEqual(["assistant_model_pick", "assistant_segments"]);
  syncConversationFeatures(getState().features, { ...live, online: false });
  expect(getState().features).toEqual(["assistant_model_pick"]);
  disconnect();
  syncConversationFeatures(getState().features, live);
  expect(getState().features).toEqual(["assistant_model_pick"]);
});

describe("protocol reporting, runtime admission, and N-1 decoding", () => {
  it("declares the web platform and both protocols before admission and in client_hello", () => {
    connect();
    const s = last();
    expect(new URL(s.url).searchParams.get("platform")).toBe("web");
    expect(s.url).toContain("client_protocol=3");
    expect(s.url).toContain("min_hub_protocol=1");

    s.open();
    const frames = s.sent.map((raw) => JSON.parse(raw) as Record<string, unknown>);
    const hello = frames.find((f) => f.type === "client_hello");
    expect(hello).toMatchObject({
      type: "client_hello",
      platform: "web",
      client_protocol: 3,
      min_hub_protocol: 1,
    });
  });

  it("admits this protocol-3 client at a floor of 3 and rejects it at a floor of 4", () => {
    const atFloor = { protocol: 1, min_client_protocol: 3 };
    expect(evaluateHubCompat(atFloor)).toBeNull();
    // An explicitly older protocol-2 tab is still rejected by a floor of 3.
    expect(evaluateHubCompat(atFloor, 2)).toBe("app_too_old");
    expect(evaluateHubCompat({ protocol: 1, min_client_protocol: 4 })).toBe("app_too_old");
  });

  it("tolerates an N-1 protocol-1 Hub hello omitting min_client_protocol and records newer hello fields", () => {
    const s = online();
    expect(getState().hubProtocol).toBe(0);
    expect(getState().minClientProtocol).toBe(0);
    expect(getState().compatIssue).toBeNull();
    expect(isWriteBlockedByCompat()).toBe(false);

    s.push({ type: "hello", server_version: "v2", protocol: 1, min_client_protocol: 1, min_app_build: 100 });
    expect(getState().hubProtocol).toBe(1);
    expect(getState().minClientProtocol).toBe(1);
    expect(getState().minAppBuild).toBe(100);
    expect(getState().compatIssue).toBeNull();
  });

  const diagnostic = { type: "hello", server_version: "v3", build: 42, protocol: 1, min_client_protocol: 0, min_app_build: 500 };

  it.each(["error", "close"])("waits for the %s after a build-only rejection without announcing a live socket", (frame) => {
    connect();
    const socket = last();
    socket.open();
    fetcher.mockClear();
    const connected = vi.fn();
    const hello = vi.fn();
    const offSocket = onAppSocket(connected);
    const offHello = onHello(hello);
    try {
      socket.push(diagnostic);
      expect(appSocketReady()).toBe(false);
      expect(getState()).toMatchObject({ compatIssue: null, minAppBuild: 500 });
      expect(connected.mock.calls.filter(([live]) => live)).toEqual([]);
      expect(hello).not.toHaveBeenCalled();
      expect(fetcher).not.toHaveBeenCalled();
      if (frame === "error") socket.push({ type: "error", code: "app_too_old", error: "Update required" });
      else socket.onclose?.({ code: 1008, reason: "app_too_old" });
      expect(clientCompatRefusal()?.code).toBe("app_too_old");
    } finally {
      offHello();
      offSocket();
    }
  });

  it.each([{ hub_id: "hub" }, { features: [] }])("accepts a normal hello with %j despite a native build floor", (fields) => {
    connect();
    last().open();
    last().push({ ...diagnostic, ...fields });
    expect(appSocketReady()).toBe(true);
  });

  it("says when the hub was last heard as the socket goes down", () => {
    connect();
    last().open();
    const heard = Date.now();
    last().push({ ...diagnostic, hub_id: "hub" });
    const listener = vi.fn();
    const off = onAppSocket(listener);
    vi.setSystemTime(heard + 600_000);
    last().onclose?.({ code: 1006, reason: "" });
    expect(listener.mock.calls).toEqual([[false, 1006, heard]]);
    off();
  });

  it("latches app_too_old on 6-field rejection hello + error + close 1008, skips refreshOnHello, stops reconnects, and blocks sends", () => {
    connect();
    const s = last();
    s.open();
    fetcher.mockClear();

    // Server sends 6-field rejection hello, error frame, then closes with 1008 app_too_old.
    s.push({
      type: "hello",
      server_version: "v3.0.0",
      build: 42,
      protocol: 2,
      min_client_protocol: 4,
      min_app_build: 500,
    });
    expect(appSocketReady()).toBe(false);
    expect(getState().compatIssue).toMatchObject({ code: "app_too_old" });
    expect(getState().hubProtocol).toBe(2);
    expect(getState().minClientProtocol).toBe(4);
    expect(getState().minAppBuild).toBe(500);
    expect(isWriteBlockedByCompat()).toBe(true);
    expect(fetcher).not.toHaveBeenCalled();

    s.push({ type: "error", code: "app_too_old", error: "Hub requires protocol 4" });
    expect(clientCompatRefusal()).toMatchObject({ code: "app_too_old", message: "Hub requires protocol 4" });

    // Outgoing WS writes are dropped while blocked by app_too_old.
    const sentBefore = s.sent.length;
    send({ type: "subscribe", session_id: "s1" });
    expect(s.sent.length).toBe(sentBefore);

    // Close 1008 with reason app_too_old does NOT schedule reconnects or credential probes.
    s.readyState = 3;
    s.onclose?.({ code: 1008, reason: "app_too_old" });
    const countAfterClose = FakeSocket.all.length;
    vi.advanceTimersByTime(60_000);
    expect(FakeSocket.all.length).toBe(countAfterClose);
    expect(fetcher).not.toHaveBeenCalled();
  });

  it("handles hub_too_old error frame and close 1008 without reconnecting", () => {
    connect();
    const s = last();
    s.open();
    fetcher.mockClear();

    s.push({ type: "error", code: "hub_too_old", error: "Server protocol is too old" });
    expect(getState().compatIssue).toMatchObject({ code: "hub_too_old", message: "Server protocol is too old" });
    expect(clientCompatRefusal()).toMatchObject({ code: "hub_too_old", message: "Server protocol is too old" });

    s.readyState = 3;
    s.onclose?.({ code: 1008, reason: "hub_too_old" });
    const countAfterClose = FakeSocket.all.length;
    vi.advanceTimersByTime(60_000);
    expect(FakeSocket.all.length).toBe(countAfterClose);
  });
});

describe("resumed hello requires the same non-empty stream (I8_ResumedNeedsCursor)", () => {
  function watchHello() {
    const seen = {
      hello: [] as Record<string, unknown>[],
      star: [] as Record<string, unknown>[],
      placement: [] as Record<string, unknown>[],
    };
    const offs = [
      onHubEvent("hello", (m) => seen.hello.push(m)),
      onHubEvent("*", (m) => { if (m.type === "hello") seen.star.push(m); }),
      onUIPlacementMessage((m) => { if (m.type === "hello") seen.placement.push(m); }),
    ];
    return { seen, off: () => offs.forEach((off) => off()) };
  }

  const freshResumedHellos: Array<[string, Record<string, unknown>, { stream: string; seq: number } | null]> = [
    ["empty stream", { event_stream: "", event_seq: 42, resumed: true }, null],
    ["missing stream", { resumed: true }, null],
    ["non-empty stream without a cursor", { event_stream: "a", event_seq: 42, resumed: true }, { stream: "a", seq: 42 }],
  ];

  it.each(freshResumedHellos)("a fresh connection's resumed hello (%s) refetches everything and delivers resumed: false", async (_label, fields, expectedCursor) => {
    const { seen, off } = watchHello();
    try {
      resetLive();
      connect();
      const s = last();
      s.open();
      await vi.advanceTimersByTimeAsync(0);
      s.push({ type: "live", machine_id: "m", session_id: "x", live: { verb: "Frosting" } });
      expect(liveEntry("m", "x")?.live).toEqual({ verb: "Frosting" });
      fetcher.mockClear();
      s.push({ type: "hello", server_version: "v1", features: [], ...fields });
      expect(getState().conn).toBe("online");
      await vi.advanceTimersByTimeAsync(0);
      expect(fetched(fetcher)).toEqual(expect.arrayContaining(["/api/v1/interactions", "/api/v1/machines", "/api/v1/todos"]));
      expect(seen.hello).toHaveLength(1);
      expect(seen.hello[0].resumed).toBe(false);
      expect(seen.star).toHaveLength(1);
      expect(seen.star[0].resumed).toBe(false);
      expect(seen.placement).toHaveLength(1);
      expect(seen.placement[0].resumed).toBe(false);
      expect(liveEntry("m", "x")).toBeUndefined();
      s.drop();
      vi.advanceTimersByTime(600);
      const query = new URL(last().url).searchParams;
      if (expectedCursor) {
        expect(query.get("event_stream")).toBe(expectedCursor.stream);
        expect(query.get("event_seq")).toBe(String(expectedCursor.seq));
      } else {
        expect(query.has("event_stream")).toBe(false);
      }
    } finally {
      off();
    }
  });

  const invalidAfterCursorA: Array<[string, Record<string, unknown>, { stream: string; seq: number } | null]> = [
    ["empty stream", { event_stream: "", resumed: true }, null],
    ["mismatched stream", { event_stream: "b", event_seq: 3, resumed: true }, { stream: "b", seq: 3 }],
    ["missing stream", { resumed: true }, null],
  ];

  it.each(invalidAfterCursorA)("with cursor a, a resumed hello with %s refetches everything and delivers resumed: false", async (_label, fields, expectedCursor) => {
    const { seen, off } = watchHello();
    try {
      resetLive();
      connect();
      const s = last();
      s.open();
      s.push({ type: "hello", server_version: "v1", event_stream: "a", event_seq: 5, features: [] });
      expect(getState().conn).toBe("online");
      await vi.advanceTimersByTimeAsync(0);
      s.push({ type: "live", machine_id: "m", session_id: "x", live: { verb: "Frosting" } });
      expect(liveEntry("m", "x")?.live).toEqual({ verb: "Frosting" });
      seen.hello.length = 0;
      seen.star.length = 0;
      seen.placement.length = 0;
      fetcher.mockClear();
      s.push({ type: "hello", server_version: "v1", features: [], ...fields });
      await vi.advanceTimersByTimeAsync(0);
      expect(fetched(fetcher)).toEqual(expect.arrayContaining(["/api/v1/interactions", "/api/v1/machines", "/api/v1/todos"]));
      expect(seen.hello).toHaveLength(1);
      expect(seen.hello[0].resumed).toBe(false);
      expect(seen.star).toHaveLength(1);
      expect(seen.star[0].resumed).toBe(false);
      expect(seen.placement).toHaveLength(1);
      expect(seen.placement[0].resumed).toBe(false);
      expect(liveEntry("m", "x")).toBeUndefined();
      s.drop();
      vi.advanceTimersByTime(600);
      const query = new URL(last().url).searchParams;
      if (expectedCursor) {
        expect(query.get("event_stream")).toBe(expectedCursor.stream);
        expect(query.get("event_seq")).toBe(String(expectedCursor.seq));
      } else {
        expect(query.has("event_stream")).toBe(false);
      }
    } finally {
      off();
    }
  });

  it("with cursor a, a matching non-empty stream resumed hello preserves the cursor, skips refetch and keeps live entries", async () => {
    const { seen, off } = watchHello();
    try {
      resetLive();
      connect();
      const s = last();
      s.open();
      s.push({ type: "hello", server_version: "v1", event_stream: "a", event_seq: 5, features: [] });
      await vi.advanceTimersByTimeAsync(0);
      s.push({ type: "todos", event_seq: 7 });
      s.push({ type: "live", machine_id: "m", session_id: "x", live: { verb: "Frosting" } });
      expect(liveEntry("m", "x")?.live).toEqual({ verb: "Frosting" });
      seen.hello.length = 0;
      seen.star.length = 0;
      seen.placement.length = 0;
      fetcher.mockClear();
      s.push({ type: "hello", server_version: "v1", event_stream: "a", event_seq: 9, resumed: true, features: [] });
      await vi.advanceTimersByTimeAsync(0);
      expect(seen.hello).toHaveLength(1);
      expect(seen.hello[0].resumed).toBe(true);
      expect(seen.star).toHaveLength(1);
      expect(seen.star[0].resumed).toBe(true);
      expect(seen.placement).toHaveLength(1);
      expect(seen.placement[0].resumed).toBe(true);
      const requested = fetched(fetcher);
      for (const path of ["/api/v1/interactions", "/api/v1/machines", "/api/v1/todos", "/api/v1/assistant", "/api/v1/sessions", "/api/v1/agents/sessions", "/api/v1/agents/prefs", "/api/v1/mutes", "/api/v1/pins"]) {
        expect(requested).not.toContain(path);
      }
      expect(liveEntry("m", "x")?.live).toEqual({ verb: "Frosting" });
      s.drop();
      vi.advanceTimersByTime(600);
      const query = new URL(last().url).searchParams;
      expect(query.get("event_stream")).toBe("a");
      expect(query.get("event_seq")).toBe("7");
    } finally {
      off();
    }
  });

  it("clears the edge-auth reload lock and notifies recovery on WebSocket hello", () => {
    const storageMap = new Map<string, string>([
      ["persona.token", "tok"],
      [CROSS_TAB_RELOAD_LOCK_KEY, JSON.stringify({ owner: "peer-tab", nonce: "n-1", at: Date.now(), expiresAt: Date.now() + RELOAD_LOCK_LEASE_MS })],
    ]);
    const dispatchEvent = vi.fn();
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => storageMap.get(k) ?? null,
      setItem: (k: string, v: string) => void storageMap.set(k, v),
      removeItem: (k: string) => void storageMap.delete(k),
    });
    vi.stubGlobal("window", {
      setTimeout: (f: () => void, ms: number) => setTimeout(f, ms),
      clearTimeout: (t: number) => clearTimeout(t),
      dispatchEvent,
    });
    const unregister = registerSignInPreserver({ hasWork: () => true });
    try {
      expect(preserveForSignInReload()).toBe(false);
      expect(signInPreservationState().required).toBe(true);

      online();

      expect(signInPreservationState().required).toBe(false);
      expect(storageMap.has(CROSS_TAB_RELOAD_LOCK_KEY)).toBe(false);
      expect(dispatchEvent).toHaveBeenCalledWith(expect.objectContaining({ type: "persona:edge-auth-recovered" }));
    } finally {
      unregister();
      resetSignInPreservationForTests();
      resetEdgeAuthForTests(null);
    }
  });
});

describe("visibilitychange and online reconnect guards", () => {
  const settle = async () => {
    for (let i = 0; i < 20; i++) await Promise.resolve();
  };

  it("visibilitychange to visible does not close an in-flight CONNECTING socket even when lastMessage is stale", () => {
    vi.stubGlobal("document", { visibilityState: "visible" });
    // Initial handshake while lastMessage is 0 (> 40s behind Date.now())
    connect();
    const initial = last();
    expect(initial.readyState).toBe(0);
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(1);
    expect(initial.readyState).toBe(0);

    // Subsequent reconnect attempt after a stale session
    initial.open();
    initial.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1 });
    vi.advanceTimersByTime(45_000);
    initial.drop();
    vi.advanceTimersByTime(600);
    const retrying = last();
    expect(retrying).not.toBe(initial);
    expect(retrying.readyState).toBe(0);

    handleVisibilityChange();
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(2);
    expect(retrying.readyState).toBe(0);
  });

  it("visibilitychange to visible reconnects an OPEN socket only when lastMessage is older than 40 s", () => {
    vi.stubGlobal("document", { visibilityState: "visible" });
    const s = online();
    vi.advanceTimersByTime(40_000);
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(1);
    expect(s.readyState).toBe(1);

    vi.advanceTimersByTime(1);
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(2);
    expect(s.readyState).toBe(3);
  });

  it("visibilitychange to visible does not bypass active retryDelay and recovers when OS sleep froze timers", () => {
    vi.stubGlobal("document", { visibilityState: "visible" });
    const s = online();
    s.drop();
    expect(getState().link.nextTry).toBeGreaterThan(Date.now());

    // Repeated tab switches before nextTry must not bypass scheduled backoff.
    vi.advanceTimersByTime(100);
    handleVisibilityChange();
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(1);

    // Hidden tab changes nothing even once past nextTry.
    vi.setSystemTime(Math.ceil(getState().link.nextTry));
    vi.stubGlobal("document", { visibilityState: "hidden" });
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(1);

    // Returning visible once system clock reached nextTry (e.g. frozen timers during OS sleep) reconnects immediately.
    vi.stubGlobal("document", { visibilityState: "visible" });
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(2);
  });

  it("visibilitychange to visible does not bypass refusedUntil / Retry-After backoff across tab switches", async () => {
    vi.stubGlobal("document", { visibilityState: "visible" });
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return Promise.resolve(new Response("{}", { status: 200 }));
      if (String(url).endsWith("/api/v1/machines")) {
        return Promise.resolve(new Response(JSON.stringify({ error: "rate limited" }), {
          status: 429,
          headers: { "Content-Type": "application/json", "Retry-After": "30" },
        }));
      }
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    last().drop(1006);
    await settle();
    expect(getState().link.nextTry).toBeGreaterThanOrEqual(Date.now() + 30_000);

    vi.advanceTimersByTime(10_000);
    handleVisibilityChange();
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(1);

    vi.setSystemTime(Math.ceil(getState().link.nextTry));
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(2);
  });

  it("online event does not close a CONNECTING or healthy OPEN socket when already online", () => {
    connect();
    const connectingSock = last();
    expect(connectingSock.readyState).toBe(0);
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(1);
    expect(connectingSock.readyState).toBe(0);

    connectingSock.open();
    connectingSock.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1 });
    vi.advanceTimersByTime(10_000);
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(1);
    expect(connectingSock.readyState).toBe(1);

    // A stale OPEN socket (> 40s quiet) is still replaced on online.
    vi.advanceTimersByTime(31_000);
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(2);
    expect(connectingSock.readyState).toBe(3);
  });

  it("online event replaces an OPEN socket after a true offline -> online transition, but still preserves CONNECTING", () => {
    const s = online();
    handleNetworkOffline();
    expect(getState().link.networkUp).toBe(false);

    handleNetworkOnline();
    expect(getState().link.networkUp).toBe(true);
    expect(FakeSocket.all).toHaveLength(2);
    expect(s.readyState).toBe(3);

    // Second socket is still CONNECTING: another offline -> online flicker must not tear it down.
    const next = last();
    expect(next.readyState).toBe(0);
    handleNetworkOffline();
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(2);
    expect(next.readyState).toBe(0);
  });

  it("online event respects refusedUntil when disconnected but retries ordinary backoff immediately", async () => {
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return Promise.resolve(new Response("{}", { status: 200 }));
      if (String(url).endsWith("/api/v1/machines")) {
        return Promise.resolve(new Response(JSON.stringify({ error: "rate limited" }), {
          status: 429,
          headers: { "Content-Type": "application/json", "Retry-After": "30" },
        }));
      }
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    last().drop(1006);
    await settle();
    handleNetworkOffline();
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(1);

    // Once past refusedUntil, online reconnects immediately; disconnect() also resets lastMessage cleanly.
    vi.advanceTimersByTime(30_000);
    expect(FakeSocket.all).toHaveLength(2);
    disconnect();
    const s = online();
    s.drop();
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(3);
    handleNetworkOffline();
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(4);
  });

  it("stalled CONNECTING socket recovers after 40 s on visibilitychange/online and after 70 s on checkSocket while fresh CONNECTING stays protected", () => {
    vi.stubGlobal("document", { visibilityState: "visible" });
    connect();
    const s1 = last();
    expect(s1.readyState).toBe(0);

    // Fresh CONNECTING (<= 40s) is protected on both visibilitychange and online.
    vi.advanceTimersByTime(40_000);
    handleVisibilityChange();
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(1);
    expect(s1.readyState).toBe(0);

    // Once > 40s, visibilitychange replaces the stalled handshake.
    vi.advanceTimersByTime(1);
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(2);
    expect(s1.readyState).toBe(3);

    const s2 = last();
    expect(s2.readyState).toBe(0);
    vi.advanceTimersByTime(40_000);
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(2);
    expect(s2.readyState).toBe(0);

    // Once > 40s, online replaces the stalled handshake.
    vi.advanceTimersByTime(1);
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(3);
    expect(s2.readyState).toBe(3);

    // checkSocket protects <= 70s CONNECTING and replaces > 70s stalled CONNECTING.
    const s3 = last();
    expect(s3.readyState).toBe(0);
    vi.advanceTimersByTime(70_000);
    checkSocket();
    expect(FakeSocket.all).toHaveLength(3);
    expect(s3.readyState).toBe(0);

    vi.setSystemTime(Date.now() + 1);
    checkSocket();
    expect(FakeSocket.all).toHaveLength(4);
    expect(s3.readyState).toBe(3);
    expect(last().readyState).toBe(0);
  });

  it("times out a stalled handshake without an open heartbeat or a wake event", () => {
    connect();
    vi.advanceTimersByTime(70_000);
    expect(FakeSocket.all).toHaveLength(1);
    vi.advanceTimersByTime(1);
    expect(FakeSocket.all).toHaveLength(2);
    disconnect();
    vi.advanceTimersByTime(90_000);
    expect(FakeSocket.all).toHaveLength(2);
  });

  it("reschedules and clears the handshake timeout without window", () => {
    Reflect.deleteProperty(globalThis, "window");
    connect();
    // A backward clock step makes the first timeout fire before the handshake deadline.
    vi.setSystemTime(Date.now() - 1_000);
    vi.advanceTimersByTime(70_001);
    expect(FakeSocket.all).toHaveLength(1);
    vi.advanceTimersByTime(1_000);
    expect(FakeSocket.all).toHaveLength(2);
    expect(vi.getTimerCount()).toBe(1);
    disconnect();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("ignores late opens from a replaced socket and notifies once for the current handshake", () => {
    const opened = vi.fn();
    const unsubscribe = onAppSocketOpen(opened);
    try {
      connect();
      const previous = last();
      connect();
      previous.open();
      expect(opened).not.toHaveBeenCalled();
      handleNetworkOnline();
      expect(FakeSocket.all).toHaveLength(2);
      last().open();
      expect(opened).toHaveBeenCalledTimes(1);
    } finally {
      unsubscribe();
    }
  });

  it("active refusedUntil is respected when ws is OPEN (stale probeCredential 429) or CLOSING on online and visibilitychange", async () => {
    vi.stubGlobal("document", { visibilityState: "visible" });
    let resolveMachines!: (r: Response) => void;
    const machinesPromise = new Promise<Response>((r) => { resolveMachines = r; });
    fetcher.mockImplementation((url: string) => {
      if (String(url).endsWith("/api/v1/health")) return Promise.resolve(new Response("{}", { status: 200 }));
      if (String(url).endsWith("/api/v1/machines")) return machinesPromise;
      return Promise.resolve(new Response("{}", { status: 200 }));
    });

    connect();
    last().drop(1006); // /health -> 200 starts probeCredential GET /machines
    await settle();

    // Retry opens s2 to OPEN (pre-hello), then stale probeCredential resolves 429 with Retry-After: 60.
    vi.advanceTimersByTime(600);
    const s2 = last();
    expect(FakeSocket.all).toHaveLength(2);
    s2.open();
    resolveMachines(new Response(JSON.stringify({ error: "rate limited" }), {
      status: 429,
      headers: { "Content-Type": "application/json", "Retry-After": "60" },
    }));
    await settle();

    // Even offline -> online must not open a new socket during active refusedUntil while ws is OPEN.
    handleNetworkOffline();
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(2);
    expect(s2.readyState).toBe(1);

    // Even once lastMessage is > 40s stale, visibilitychange respects refusedUntil while OPEN.
    vi.advanceTimersByTime(45_000);
    handleVisibilityChange();
    expect(FakeSocket.all).toHaveLength(2);
    expect(s2.readyState).toBe(1);

    // When ws is CLOSING (readyState > WebSocket.OPEN), both visibilitychange and online respect refusedUntil.
    s2.readyState = 2;
    handleVisibilityChange();
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(2);

    // Once past refusedUntil, online reconnects immediately.
    vi.advanceTimersByTime(15_000);
    handleNetworkOnline();
    expect(FakeSocket.all).toHaveLength(3);
  });
});
