// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import "./start-page";

const events = vi.hoisted(() => new Map<string, (msg: Record<string, unknown>) => void>());
vi.mock("./ui-placements-client", () => ({ usePublicUIPlacementsReadOnly: () => "unsupported" }));
vi.mock("./store", () => ({ onHubEvent: (type: string, handler: (msg: Record<string, unknown>) => void) => events.set(type, handler), useStore: vi.fn() }));
const flush = async () => { for (let i = 0; i < 30; i++) await Promise.resolve(); };
const local = { order: ["home"], shown: [], hidden: [], more: false };
const remote = { ...local, hidden: ["inbox"], more: true };

beforeEach(() => { vi.resetModules(); events.clear(); localStorage.clear(); });
afterEach(async () => { await flush(); vi.useRealTimers(); vi.unstubAllGlobals(); });

async function setup() {
  const auth = await import("./api");
  auth.setPairedToken("test-owner");
  const pages = { ...(await import("./sidebar-pages")), ...(await import("./sidebar-page-more")) };
  await import("./start-page");
  pages.adoptSidebarPrefs(local);
  type Request = { body: { pages?: unknown }; resolve: (value: unknown) => void; reject: (error: Error) => void };
  const reads: Request[] = [], writes: Request[] = [];
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => new Promise<Response>((resolve, reject) => {
    const request = { body: JSON.parse(String(init?.body ?? "{}")), resolve: (value: unknown) => resolve(Response.json(value)), reject };
    (init?.method === "PUT" ? writes : reads).push(request);
    init?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true });
  })));
  const hello = async () => { events.get("hello")!({}); await flush(); };
  const push = (value: unknown) => events.get("navigation")!({ pages: value });
  const finish = async () => { for (const request of writes) request.resolve(request.body); await flush(); };
  return { ...pages, ...auth, reads, writes, hello, push, finish };
}

it("Case A: shows edits immediately and merges the hello's hub copy before one full PUT", async () => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  expect(s.getSidebarPrefs()).toEqual({ ...local, shown: ["kb"] });
  expect(s.writes).toHaveLength(0);
  const observed: unknown[] = [];
  const original = Storage.prototype.setItem;
  const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, key, value) {
    if (key === "sidebar.pages") observed.push(JSON.parse(value));
    original.call(this, key, value);
  });
  s.reads[0].resolve({ pages: remote });
  await flush();
  spy.mockRestore();
  const merged = { ...remote, shown: ["kb"] };
  expect(observed).toEqual([merged]);
  expect(s.getSidebarPrefs()).toEqual(merged);
  expect(s.writes.map(r => r.body)).toEqual([{ pages: merged }]);
  await s.finish();
  expect(s.getSidebarPrefs()).toEqual(merged);
});

it("Case B: a PUT and its push that overtake a hello read cannot be rolled back", async () => {
  const s = await setup();
  s.setPageShown("kb", true);
  await flush();
  await s.hello();
  const latest = { ...local, shown: ["kb"] };
  s.push(latest);
  await s.finish();
  s.reads[0].resolve({ pages: remote });
  await flush();
  expect(s.getSidebarPrefs()).toEqual(latest);
  expect(s.writes).toHaveLength(1);
});

it.each(["failure", "timeout"])("sends the local edit after the hello read's %s", async (kind) => {
  const s = await setup();
  vi.useFakeTimers();
  await s.hello();
  s.setPageShown("kb", true);
  expect(s.writes).toHaveLength(0);
  if (kind === "timeout") await vi.advanceTimersByTimeAsync(s.READ_TIMEOUT_MS + 1);
  else s.reads[0].reject(new TypeError("Network unavailable"));
  await flush();
  expect(s.writes.map(r => r.body)).toEqual([{ pages: { ...local, shown: ["kb"] } }]);
  await s.finish();
});

it("replays multiple edits in order while retaining the hub's unrelated order, groups and fields", async () => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  s.setPageShown("kb", false);
  s.placePage(["home", "kb", "todos"], "kb", { near: "home", group: "u:work" });
  const hub = { ...remote, order: ["todos", "home", "kb"], groups: [{ id: "u:work", title: "Work" }], assign: { todos: "u:work" }, layoutHint: { compact: true } };
  s.reads[0].resolve({ pages: hub });
  await flush();
  const merged = { ...hub, order: ["todos", "kb", "home"], shown: ["kb"], assign: { ...hub.assign, kb: "u:work" } };
  expect(s.getSidebarPrefs()).toEqual(merged);
  expect(s.writes.map(r => r.body)).toEqual([{ pages: merged }]);
  await s.finish();
});

it("uses a push newer than the hello read without hiding the queued edit", async () => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  const latest = { ...remote, order: ["todos", "home"] };
  s.push(latest);
  expect(s.getSidebarPrefs()).toEqual({ ...latest, shown: ["kb"] });
  s.reads[0].resolve({ pages: local });
  await flush();
  expect(s.writes.map(r => r.body)).toEqual([{ pages: { ...latest, shown: ["kb"] } }]);
  await s.finish();
});

it("keeps pending edits for the latest reconnect and retries a failed PUT on the next hello", async () => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  await s.hello();
  s.reads[0].resolve({ pages: local });
  await flush();
  expect(s.writes).toHaveLength(0);
  s.reads[1].resolve({ pages: remote });
  await flush();
  s.writes[0].reject(new TypeError("Network unavailable"));
  await flush();
  await s.hello();
  const latest = { ...remote, hidden: ["inbox", "todos"] };
  s.reads[2].resolve({ pages: latest });
  await flush();
  expect(s.writes[1].body).toEqual({ pages: { ...latest, shown: ["kb"] } });
  s.writes[1].resolve(s.writes[1].body);
  await flush();
});

it("serializes edits made during a PUT without adopting its older answer", async () => {
  const s = await setup();
  s.setPageShown("kb", true);
  s.setPageShown("todos", false);
  await flush();
  expect(s.writes).toHaveLength(1);
  s.writes[0].resolve(s.writes[0].body);
  await flush();
  expect(s.getSidebarPrefs().hidden).toEqual(["todos"]);
  expect(s.writes).toHaveLength(2);
  s.writes[1].resolve(s.writes[1].body);
  await flush();
});

it.each([false, true])("retires queued edits and old reads/PUTs on credential replacement (same token: %s)", async (same) => {
  const s = await setup();
  s.setPageShown("kb", true);
  await flush();
  await s.hello();
  s.setPageShown("todos", false);
  s.setPairedToken(same ? "test-owner" : "test-other");
  await s.hello();
  s.writes[0].resolve(s.writes[0].body);
  s.reads[0].resolve({ pages: remote });
  await flush();
  s.reads[1].resolve({});
  await flush();
  expect(s.getSidebarPrefs()).toEqual({ order: [], shown: [], hidden: [] });
  expect(s.writes).toHaveLength(1);
  s.setPageShown("routines", true);
  await flush();
  expect(s.writes[1].body).toEqual({ pages: { order: [], shown: ["routines"], hidden: [] } });
  s.writes[1].resolve(s.writes[1].body);
  await flush();
});

it.each([false, true])("settles a newer push around the PUT answer (answer first: %s)", async (answerFirst) => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  s.reads[0].resolve({ pages: remote });
  await flush();
  const own = { ...remote, shown: ["kb"] };
  const latest = { ...own, order: ["todos", "home"] };
  if (answerFirst) { s.writes[0].resolve({ pages: own }); await flush(); }
  s.push(remote);
  expect(s.getSidebarPrefs().shown).toEqual(["kb"]);
  s.push(own);
  s.push(latest);
  if (!answerFirst) { s.writes[0].resolve({ pages: own }); await flush(); }
  expect(s.getSidebarPrefs()).toEqual(latest);
});

it("replays group edits on the fetched titles, order and assignments with a stable new group ID", async () => {
  const s = await setup();
  s.adoptSidebarPrefs({ ...local, groups: [{ id: "" }, { id: "u:work", title: "Work" }], assign: { home: "u:work" } });
  await s.hello();
  const id = s.addPageGroup(["", "u:work"], " New ");
  s.renamePageGroup(["", "u:work", id], "u:work", "Renamed");
  s.clearPageGroup("home");
  s.setPageGroup("kb", id);
  s.removePageGroup("old");
  const hub = { ...remote, groups: [{ id: "u:work", title: "Remote", appearance: { accent: "blue" } }, { id: "u:other", title: "Other" }, { id: "" }, { id: "old" }], assign: { home: "u:work", inbox: "u:other", todos: "old" } };
  s.reads[0].resolve({ pages: hub });
  await flush();
  expect(s.getSidebarPrefs()).toMatchObject({ ...remote, groups: [{ id: "u:work", title: "Renamed", appearance: { accent: "blue" } }, { id: "u:other", title: "Other" }, { id: "" }, { id, title: "New" }], assign: { inbox: "u:other", kb: id }, removed: ["old"] });
  expect(s.writes).toHaveLength(1);
  await s.finish();
});

it("treats an explicit reset as replacement and preserves edits made after it", async () => {
  const s = await setup();
  await s.hello();
  s.resetSidebarPrefs();
  s.setPageShown("kb", true);
  s.reads[0].resolve({ pages: remote });
  await flush();
  expect(s.writes.map(r => r.body)).toEqual([{ pages: { order: [], shown: ["kb"], hidden: [] } }]);
  await s.finish();
});

it("keeps edits browser-only when the hello read finds an unsupported route", async () => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  s.reads[0].reject(new s.ApiError(404, "Not found", {}));
  await flush();
  expect(s.writes).toHaveLength(0);
  expect(s.getSidebarPrefs().shown).toEqual(["kb"]);
});

it("a page enabled during hello respects a placement already saved on the hub", async () => {
  const s = await setup();
  await s.hello();
  s.showTurnedOnPage("messages");
  expect(s.getSidebarPrefs().shown).toEqual(["messages"]);
  s.reads[0].resolve({ pages: { ...remote, hidden: ["inbox", "messages"] } });
  await flush();
  expect(s.writes[0].body).toEqual({ pages: { ...remote, hidden: ["inbox", "messages"] } });
  await s.finish();
});

it("a resumed hello leaves the pending read and its edits intact", async () => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  events.get("hello")!({ resumed: true });
  await flush();
  expect(s.reads).toHaveLength(1);
  s.reads[0].resolve({ pages: remote });
  await flush();
  expect(s.writes[0].body).toEqual({ pages: { ...remote, shown: ["kb"] } });
  await s.finish();
});

it.each([false, true])("replays edits during hello over an earlier PUT (answer first: %s)", async (answerFirst) => {
  const s = await setup();
  s.setPageShown("routines", true);
  await flush();
  await s.hello();
  s.setPageShown("kb", true);
  if (answerFirst) { s.writes[0].resolve(s.writes[0].body); await flush(); }
  s.reads[0].resolve({ pages: remote });
  await flush();
  const merged = { ...remote, shown: ["routines", "kb"] };
  expect(s.getSidebarPrefs()).toEqual(merged);
  if (!answerFirst) { s.writes[0].resolve(s.writes[0].body); await flush(); }
  expect(s.writes[1].body).toEqual({ pages: merged });
  s.writes[1].resolve(s.writes[1].body);
  await flush();
});

it("merges newer pushes with queued edits before the next PUT after a reconnect", async () => {
  const s = await setup();
  s.setPageShown("routines", true);
  await flush();
  await s.hello();
  s.setPageShown("kb", true);
  s.push(s.writes[0].body.pages);
  const latest = { ...remote, shown: ["routines"], order: ["todos", "home"] };
  s.push(latest);
  s.writes[0].resolve(s.writes[0].body);
  await flush();
  s.reads[0].resolve({ pages: local });
  await flush();
  expect(s.writes[1].body).toEqual({ pages: { ...latest, shown: ["routines", "kb"] } });
  s.writes[1].resolve(s.writes[1].body);
  await flush();
});

it("retires queued-only edits and a late failure on sign-out", async () => {
  const s = await setup();
  await s.hello();
  s.setPageShown("kb", true);
  s.setPairedToken("");
  expect(s.getSidebarPrefs()).toEqual({ order: [], shown: [], hidden: [] });
  s.reads[0].reject(new TypeError("Disconnected"));
  await flush();
  expect(s.writes).toHaveLength(0);
  s.setPairedToken("next-owner");
  await s.hello();
  s.reads[1].resolve({ pages: remote });
  await flush();
  expect(s.getSidebarPrefs()).toEqual(remote);
  expect(s.writes).toHaveLength(0);
});

it("an explicit reset during hello still wins when the browser already shows defaults", async () => {
  const s = await setup();
  s.adoptSidebarPrefs({});
  await s.hello();
  s.resetSidebarPrefs();
  s.reads[0].resolve({ pages: remote });
  await flush();
  expect(s.writes[0].body).toEqual({ pages: { order: [], shown: [], hidden: [] } });
  await s.finish();
});
