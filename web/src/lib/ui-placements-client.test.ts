// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { READ_TIMEOUT_MS, setPairedToken } from "./api";
import { UI_PLACEMENTS_FEATURE } from "./early-contract";
import { chooseManager, fromShownManager, setRosterDefault } from "./manager-choice";
import { connect, reset } from "./store";
import {
  patchPrivateUIPlacements, patchPublicUIPlacements, privatePlacementsGeneration, privatePlacementsReadOnly,
  privatePlacementsSnapshot, publicPlacementsReadOnly, publicPlacementsSnapshot, subscribePrivateUIPlacements,
  type PrivatePlacements, type PublicPlacements,
} from "./ui-placements-client";
import { copyUIPlacementRegion, type UIPlacementEdit } from "./ui-placements-edits";
import { projectUIPlacements, webUIPlacementScope } from "./ui-placements-projection";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementPresetID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, uIPlacementVariantID,
  type UIPlacementBucket, type UIPlacementID, type UIPlacementOwnerRef, type UIPlacementPatch,
} from "./ui-placements-wire";

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = Socket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() { Socket.last = this; }
  send(message: string) { this.sent.push(message); }
  close() { this.readyState = 3; }
  push(message: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(message) }); }
}

const owner: UIPlacementOwnerRef = { kind: "hub_public", hub_scope: "hub-a", manager_id: uIPlacementManagerID("shared-owner") };
const path = "/api/v1/navigation/placements";
const revision = () => publicPlacementsSnapshot()?.layout.revision;
const response = (value: string, source: object = owner) => Response.json({
  layout: { owner: source, revision: value, baseline: [], overrides: [] },
  recommendation: { digest: "example", baseline: [] },
});
const unavailable = () => Response.json({ code: "assistant_offline" }, { status: 503 });
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

function open() {
  connect();
  const socket = Socket.last;
  socket.onopen!();
  return socket;
}

function hello(socket: Socket, source?: object, supported = false) {
  socket.push({
    type: "hello", features: supported ? [UI_PLACEMENTS_FEATURE] : [],
    ui_placements_owner: source,
  });
}

function invalidate(socket: Socket, source = { ...owner }) {
  socket.push({
    type: "ui_placements_changed", manager: source.manager_id, owner: source,
    revision: "changed", scopes: ["web:regular"],
  });
}

type Pending = { url: string; init: RequestInit; finish: (response: Response) => void; fail: (error: Error) => void };
let reads: Pending[];
let writes: Pending[];
let privateReads: Pending[];
let privateWrites: Pending[];
const fetcher = vi.fn((url: string, init: RequestInit) => {
  const { pathname, search } = new URL(url, window.location.origin);
  if (pathname === path) {
    return new Promise<Response>((finish, fail) => {
      (init.method === "PATCH" ? writes : reads).push({ url: pathname + search, init, finish, fail });
    });
  }
  if (/^\/api\/v1\/managers\/[^/]+\/navigation\/placements$/.test(pathname)) {
    return new Promise<Response>((finish, fail) => {
      (init.method === "PATCH" ? privateWrites : privateReads).push({ url: pathname + search, init, finish, fail });
    });
  }
  return Promise.resolve(Response.json({}));
});

beforeEach(() => {
  localStorage.clear();
  setPairedToken("test-session");
  chooseManager(null);
  reads = [];
  writes = [];
  privateReads = [];
  privateWrites = [];
  fetcher.mockClear();
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("fetch", fetcher);
});

afterEach(() => {
  reset();
  for (const request of [...reads, ...writes, ...privateReads, ...privateWrites]) request.finish(unavailable());
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("the public UI placements reader", () => {
  it("opts in on the socket and reads invalidations from the public owner while a different assistant is shown", async () => {
    setRosterDefault("default-assistant");
    chooseManager("shown-assistant");
    expect(fromShownManager({ type: "ui_placements_changed", manager: owner.manager_id })).toBe(false);

    const socket = open();
    expect(JSON.parse(socket.sent[0]).features).toContain(UI_PLACEMENTS_FEATURE);
    hello(socket, owner, true);
    expect(reads).toHaveLength(1);
    reads[0].finish(response("first"));
    await vi.waitFor(() => expect(revision()).toBe("first"));

    invalidate(socket, { ...owner, kind: "assistant_private" });
    invalidate(socket, { ...owner, hub_scope: "other-hub" });
    invalidate(socket, { ...owner, manager_id: uIPlacementManagerID("shown-assistant") });
    expect(reads).toHaveLength(1);
    invalidate(socket);
    expect(reads).toHaveLength(2);
    expect(new Headers(reads[1].init.headers).has("X-Persona-Manager")).toBe(false);
    reads[1].finish(response("second"));
    await vi.waitFor(() => expect(revision()).toBe("second"));
    const navigation = fetcher.mock.calls.filter(([url]) => url.includes("/navigation"));
    expect(navigation.map(([url, init]) => [url, init.method ?? "GET"])).toEqual([[path, "GET"], [path, "GET"]]);
  });

  it("requires hello capability and uses cached state only when hello confirms the owner", async () => {
    const socket = open();
    invalidate(socket);
    hello(socket);
    invalidate(socket);
    expect(reads).toHaveLength(0);
    expect(revision()).toBeUndefined();

    hello(open(), owner, true);
    reads[0].finish(response("cached"));
    await vi.waitFor(() => expect(revision()).toBe("cached"));

    const offline = open();
    hello(offline, owner);
    invalidate(offline);
    expect(reads).toHaveLength(1);
    expect(revision()).toBe("cached");
    hello(open());
    expect(revision()).toBeUndefined();
    expect(reads).toHaveLength(1);
  });

  it("uses the same-owner cache on HTTP or network failures, including a mismatched response", async () => {
    const socket = open();
    hello(socket, owner, true);
    reads[0].finish(response("cached"));
    await vi.waitFor(() => expect(revision()).toBe("cached"));

    invalidate(socket);
    reads[1].finish(unavailable());
    await settle();
    expect(revision()).toBe("cached");

    invalidate(socket);
    reads[2].finish(Response.json({ code: "internal" }, { status: 500 }));
    await settle();
    expect(revision()).toBe("cached");

    invalidate(socket);
    reads[3].fail(new TypeError("fetch failed"));
    await settle();
    expect(revision()).toBe("cached");

    invalidate(socket);
    reads[4].finish(response("wrong-source", { ...owner, manager_id: "other-carrier" }));
    await settle();
    expect(revision()).toBe("cached");
  });

  it.each([
    { dimension: "Hub scope", scope: { hub_scope: "hub-b" } },
    { dimension: "owner identity", scope: { manager_id: "replacement-owner" } },
  ])("partitions the cache when hello changes the $dimension", async ({ scope }) => {
    hello(open(), owner, true);
    reads[0].finish(response("cached"));
    await vi.waitFor(() => expect(revision()).toBe("cached"));

    hello(open(), { ...owner, ...scope }, true);
    expect(revision()).toBeUndefined();
    reads[1].finish(unavailable());
    await settle();
    expect(revision()).toBeUndefined();

    hello(open(), owner);
    expect(revision()).toBe("cached");
    expect(reads).toHaveLength(2);
  });

  it("retires a pending read on invalidation and on a new sign-in, including when the token is reused", async () => {
    const socket = open();
    hello(socket, owner, true);
    invalidate(socket);
    expect(reads[0].init.signal?.aborted).toBe(true);
    reads[1].finish(response("fresh"));
    await vi.waitFor(() => expect(revision()).toBe("fresh"));

    reads[0].finish(response("stale"));
    await settle();
    expect(revision()).toBe("fresh");
    invalidate(socket);
    expect(reads).toHaveLength(3);
    setPairedToken("test-session");
    expect(reads[2].init.signal?.aborted).toBe(true);
    expect(revision()).toBeUndefined();
    hello(socket, owner, true);
    invalidate(socket);
    reads[2].finish(response("retired"));
    await settle();
    expect(revision()).toBeUndefined();

    hello(open(), owner, true);
    reads[3].finish(response("new-session"));
    await vi.waitFor(() => expect(revision()).toBe("new-session"));
    expect(reads).toHaveLength(4);
  });
});

const region_id = uIPlacementRegionID("core/conversation.header");
const tasks = uIPlacementID("core/conversation.tasks");
const search = uIPlacementID("core/conversation.find");
const future = uIPlacementID("core/conversation.future");
const dense = uIPlacementVariantID("dense");
const webRegular = webUIPlacementScope("regular");
const macRegular = uIPlacementScope("macos:regular");
const binding = { hosts: ["web", "macos"] };

function bucket(scope: string, leaves: Partial<UIPlacementBucket>): UIPlacementBucket {
  return { region_id, scope: uIPlacementScope(scope), ...leaves };
}

function state(value = "first", overrides: UIPlacementBucket[] = [], digest = "recommended"): PublicPlacements {
  const baseline = [bucket("global", { entries: [
    { id: tasks, binding, visibility: "pinned" },
    { id: search, binding, visibility: "more" },
  ] })];
  return {
    layout: { owner, revision: uIPlacementRevision(value), baseline, overrides },
    recommendation: { digest, baseline },
  };
}

async function load(base = state()) {
  const socket = open();
  hello(socket, { ...owner }, true);
  reads.at(-1)!.finish(Response.json(base));
  await vi.waitFor(() => expect(revision()).toBe(base.layout.revision));
  return socket;
}

const sent = (n = 0): UIPlacementPatch => JSON.parse(String(writes[n].init.body));
const reject = (code?: string) => Response.json(code ? { code, reread: true } : {}, { status: 409 });
const hide: UIPlacementEdit = { op: "set_visibility", target: { region_id, id: tasks }, visibility: "hidden" };
const move: UIPlacementEdit = { op: "move_before", target: { region_id, id: search }, before_id: tasks };
const limit: UIPlacementEdit = { op: "set_limit", target: { region_id }, limit: 0 };
const variant: UIPlacementEdit = { op: "set_variant", target: { region_id }, variant: dense };
const clear: UIPlacementEdit = { op: "clear_override", target: { region_id, id: search }, leaf: "visibility" };
const edit = (base = state(), operations: readonly UIPlacementEdit[] = [hide]) =>
  patchPublicUIPlacements({ base, formFactor: "regular", operations });

describe("atomic public UI placement writes", () => {
  it("negotiates the public GET and PATCH together and retires that view on downgrade", async () => {
    const view = "ui_placements_entry_presentation_v1";
    const socket = open();
    const announce = (...features: string[]) => socket.push({ type: "hello", features, ui_placements_owner: owner });
    announce(view);
    expect(reads).toHaveLength(0);
    announce(UI_PLACEMENTS_FEATURE, view);
    expect(reads[0].url).toBe(`${path}?view=${view}`);
    const effective = [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] })];
    const canonical = { ...state(), effective };
    reads[0].finish(Response.json(canonical));
    await settle();
    const base = publicPlacementsSnapshot()!;
    expect(base).toEqual(canonical);
    const saved = edit(base);
    expect(writes[0].url).toBe(reads[0].url);
    writes[0].finish(response("second"));
    expect((await saved).status).toBe("saved");
    expect(reads[1].url).toBe(reads[0].url);
    announce(UI_PLACEMENTS_FEATURE);
    expect(publicPlacementsSnapshot()).toBeUndefined();
    expect(reads[2].url).toBe(path);
    reads[2].finish(Response.json(canonical));
    await settle();
    expect(publicPlacementsSnapshot()).toEqual(state());
    expect((await edit(base)).status).toBe("read_only");
    const legacy = edit(publicPlacementsSnapshot());
    expect(writes[1].url).toBe(path);
    writes[1].finish(response("third"));
    expect((await legacy).status).toBe("saved");
  });

  it("sends only named intents using the public owner and current Web scope", async () => {
    chooseManager("shown-assistant");
    const mac = bucket(macRegular, { entries: [{ id: tasks, visibility: "more" }] });
    const base = state("first", [mac]);
    await load(base);
    const saved = edit(base, [hide, move, limit, variant, clear]);
    expect(sent()).toEqual({
      owner, revision: "first", operations: [hide, move, limit, variant, clear].map((op) => ({
        ...op, target: { ...op.target, scope: "web:regular" },
      })),
    });
    expect(new Headers(writes[0].init.headers).has("X-Persona-Manager")).toBe(false);
    const next = state("saved", [
      mac,
      bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }], order: [search, tasks], limit: 0, variant: dense }),
    ]);
    writes[0].finish(Response.json({ layout: next.layout }));
    expect(await saved).toEqual({ status: "saved", revision: "saved" });
    reads.at(-1)!.finish(Response.json(next));
    await vi.waitFor(() => expect(revision()).toBe("saved"));
    const current = publicPlacementsSnapshot()!;
    expect(projectUIPlacements(current.layout, current.recommendation, macRegular)[0].entries?.[0].visibility).toBe("more");
    expect(projectUIPlacements(current.layout, current.recommendation, webRegular)[0].entries?.find((row) => row.id === tasks)?.visibility).toBe("hidden");
    expect(fetcher.mock.calls.filter(([url]) => url.includes("/navigation")).map(([url]) => url)).toEqual([path, path, path]);
  });

  it.each([
    { formFactor: "compact", expected: "web:compact" },
    { formFactor: "regular", scope: "compact", expected: "compact" },
    { formFactor: "compact", scope: "regular", expected: "regular" },
    { formFactor: "regular", scope: "global", expected: "global" },
  ] as const)("uses $expected when explicitly selected or editing the compact Web layout", async (options) => {
    const base = state();
    await load(base);
    const pending = patchPublicUIPlacements({
      base, formFactor: options.formFactor, operations: [hide], scope: "scope" in options ? options.scope : undefined,
    });
    expect(sent().operations).toEqual([{ ...hide, target: { ...hide.target, scope: options.expected } }]);
    writes[0].finish(unavailable());
    await pending;
  });

  it("rereads a 409, ignores edits in another client scope and replays only once", async () => {
    await load();
    const saving = edit();
    writes[0].finish(reject());
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(state("other-client", [bucket(macRegular, { limit: 1, order: [search, tasks] })])));
    await vi.waitFor(() => expect(writes).toHaveLength(2));
    expect(sent(1)).toEqual({ ...sent(), revision: "other-client" });
    writes[1].finish(reject("revision_conflict"));
    await vi.waitFor(() => expect(reads).toHaveLength(3));
    const latest = state("second-conflict");
    reads[2].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: "revision_conflict", latest });
    expect(writes).toHaveLength(2);
  });

  it.each([
    { name: "the edited property differs", op: hide, code: "revision_conflict", latest: state("changed", [bucket(webRegular, { entries: [{ id: tasks, visibility: "more" }] })]) },
    { name: "an inherited property differs", op: hide, code: "revision_conflict", latest: state("changed", [bucket("regular", { entries: [{ id: tasks, visibility: "more" }] })]) },
    { name: "the sparse override became explicit", op: hide, code: "revision_conflict", latest: state("changed", [bucket(webRegular, { entries: [{ id: tasks, visibility: "pinned" }] })]) },
    { name: "the order changed", op: move, code: "revision_conflict", latest: state("changed", [bucket(webRegular, { order: [search, tasks] })]) },
    { name: "the anchor is no longer available", op: move, code: "anchor_unavailable", latest: { ...state(), recommendation: { digest: "new", baseline: [bucket("global", { entries: [{ id: search, binding, visibility: "more" }] })] } } },
  ])("returns the canonical conflict when $name", async ({ op, code, latest }) => {
    await load();
    const saving = edit(state(), [op]);
    writes[0].finish(reject(code));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: code, latest });
    expect(writes).toHaveLength(1);
  });

  it("can replay an anchored move after an unrelated visibility edit", async () => {
    await load();
    const saving = edit(state(), [move]);
    writes[0].finish(reject("revision_conflict"));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(state("visibility-change", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] })])));
    await vi.waitFor(() => expect(writes).toHaveLength(2));
    expect(sent(1).operations).toEqual(sent(0).operations);
    writes[1].finish(Response.json({ layout: state("moved").layout }));
    expect(await saving).toEqual({ status: "saved", revision: "moved" });
  });

  it("rereads a lost receipt and leaves its outcome unresolved", async () => {
    await load();
    const saving = edit();
    writes[0].fail(new TypeError("connection dropped"));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    const latest = state("possibly-saved", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] })]);
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: "outcome_unknown", latest });
    expect(writes).toHaveLength(1);
  });

  it("rereads when the receipt never arrives before the request deadline", async () => {
    await load();
    vi.useFakeTimers();
    const saving = edit();
    const { fail, init } = writes[0];
    init.signal?.addEventListener("abort", () => fail(new DOMException("aborted", "AbortError")), { once: true });
    await vi.advanceTimersByTimeAsync(READ_TIMEOUT_MS);
    expect(reads).toHaveLength(2);
    const latest = state("after-timeout");
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: "outcome_unknown", latest });
    expect(writes).toHaveLength(1);
  });

  it("keeps the newest canonical state when concurrent save receipts arrive out of order", async () => {
    const socket = await load();
    const first = edit();
    invalidate(socket);
    const nextBase = state("first-commit", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] })]);
    reads[1].finish(Response.json(nextBase));
    await vi.waitFor(() => expect(revision()).toBe("first-commit"));
    const second = edit(nextBase, [limit]);
    const newest = state("second-commit", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }], limit: 0 })]);
    writes[1].finish(Response.json({ layout: newest.layout }));
    expect(await second).toEqual({ status: "saved", revision: "second-commit" });
    reads.at(-1)!.finish(Response.json(newest));
    await vi.waitFor(() => expect(revision()).toBe("second-commit"));
    writes[0].finish(Response.json({ layout: nextBase.layout }));
    expect(await first).toEqual({ status: "saved", revision: "first-commit" });
    expect(revision()).toBe("second-commit");
  });

  it.each([
    { hub_scope: "other-hub" },
    { manager_id: uIPlacementManagerID("other-owner") },
    { resign: true },
  ])("does not apply or replay a receipt after the active context changes (%j)", async (change) => {
    const base = state();
    await load(base);
    const saving = edit(base);
    if ("resign" in change) setPairedToken("test-session");
    hello(open(), { ...owner, ...change }, true);
    reads.at(-1)!.finish(response("other-owner"));
    writes[0].finish(reject("revision_conflict"));
    expect(await saving).toEqual({ status: "read_only", reason: "owner_changed" });
    expect(writes).toHaveLength(1);
    expect(reads).toHaveLength(2);
  });

  it("blocks an older Hub and a 503 carrier without falling back to old navigation writes", async () => {
    hello(open());
    expect(publicPlacementsReadOnly()).toBe("unsupported");
    expect(await edit()).toEqual({ status: "read_only", reason: "unsupported" });
    expect(reads).toHaveLength(0);
    expect(writes).toHaveLength(0);
    hello(open(), { ...owner });
    expect(publicPlacementsReadOnly()).toBe("owner_unavailable");
    expect(await edit()).toEqual({ status: "read_only", reason: "owner_unavailable" });
    expect(writes).toHaveLength(0);

    const socket = await load();
    expect(publicPlacementsReadOnly()).toBeUndefined();
    invalidate(socket);
    const saving = edit();
    writes[0].finish(unavailable());
    expect(await saving).toEqual({ status: "read_only", reason: "owner_unavailable" });
    expect(publicPlacementsReadOnly()).toBe("owner_unavailable");
    reads.at(-1)!.finish(Response.json(state("pre-outage")));
    await settle();
    expect(await edit()).toEqual({ status: "read_only", reason: "owner_unavailable" });
    expect(writes).toHaveLength(1);
    expect(revision()).toBe("first");

    invalidate(socket);
    const recovered = state("owner-returned");
    reads.at(-1)!.finish(Response.json(recovered));
    await vi.waitFor(() => expect(revision()).toBe("owner-returned"));
    expect(publicPlacementsReadOnly()).toBeUndefined();
    const editing = edit(recovered);
    expect(sent(1).revision).toBe("owner-returned");
    writes[1].finish(unavailable());
    await editing;
    expect(fetcher.mock.calls.filter(([url]) => url.includes("/navigation")).map(([url]) => url)).not.toContain("/api/v1/navigation");
  });

  it("blocks writing a same-owner cached revision when the fresh read answers 503", async () => {
    await load();
    hello(open(), { ...owner }, true);
    reads.at(-1)!.finish(unavailable());
    await vi.waitFor(async () => expect(await edit()).toEqual({ status: "read_only", reason: "owner_unavailable" }));
    expect(writes).toHaveLength(0);
    expect(revision()).toBe("first");
  });

  const adopt: UIPlacementEdit = {
    op: "adopt_recommendation", revision: uIPlacementRevision("first"), recommendation_digest: "recommended",
    confirmed: [{ target: { region_id, id: tasks }, leaf: "visibility" }],
  };

  it("sends only confirmed recommendation leaves and both preconditions at the default scope", async () => {
    await load();
    const saving = edit(state(), [adopt]);
    expect(sent()).toEqual({ owner, revision: "first", operations: [{
      ...adopt, confirmed: [{ target: { region_id, id: tasks, scope: webRegular }, leaf: "visibility" }],
    }] });
    writes[0].finish(Response.json({ layout: state("adopted").layout }));
    expect(await saving).toEqual({ status: "saved", revision: "adopted" });
  });

  it.each([
    { code: "revision_conflict", latest: state("unrelated-change") },
    { code: "recommendation_conflict", latest: state("first", [], "different-digest") },
  ])("requires fresh confirmation after a server $code, even when the edited leaf matches", async ({ code, latest }) => {
    await load();
    const saving = edit(state(), [adopt]);
    writes[0].finish(reject(code));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: code, latest });
    expect(writes).toHaveLength(1);
  });

  it.each([
    { code: "revision_conflict", current: state("unrelated-change") },
    { code: "recommendation_conflict", current: state("first", [], "different-digest") },
  ])("does not send a preview with a stale local $code", async ({ code, current }) => {
    await load(current);
    const saving = edit(state(), [adopt]);
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(current));
    expect(await saving).toEqual({ status: "conflict", reason: code, latest: current });
    expect(writes).toHaveLength(0);
  });
});

describe("copying a region to another scope", () => {
  it("builds a batch for the explicit target with recognized shared entries and defined styles", async () => {
    const base = state("first", [
      bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }], order: [search, tasks], limit: 0, variant: dense }),
    ]);
    base.layout.baseline[0].entries!.push({ id: future, binding, visibility: "pinned" });
    base.recommendation.variant_choices = [{ scope: macRegular, region_id, variants: [dense] }];
    const before = JSON.stringify(base);
    const copy = copyUIPlacementRegion(base, { region_id, from: webRegular, to: macRegular, entryIDs: [tasks, search] });
    expect(copy).toEqual({ scope: macRegular, operations: [hide, limit, variant, move] });
    expect(JSON.stringify(base)).toBe(before);

    await load(base);
    const saving = patchPublicUIPlacements({ base, formFactor: "regular", ...copy });
    expect(sent().operations.map((op) => "target" in op && op.target.scope)).toEqual(Array(4).fill(macRegular));
    writes[0].finish(Response.json({ layout: state("copied").layout }));
    await saving;
  });

  it("leaves inherited target styles and unmatched or unchanged entries alone", () => {
    const base = state("first", [bucket(macRegular, { limit: 2, variant: dense })]);
    expect(copyUIPlacementRegion(base, {
      region_id, from: webRegular, to: macRegular, entryIDs: [tasks, future],
    })).toEqual({ scope: macRegular, operations: [] });
  });

  it("omits styles and entries the destination does not offer", () => {
    const sourceOnly: UIPlacementBucket = bucket(webRegular, { variant: dense,
      entries: [{ id: future, binding: { hosts: ["web"] }, visibility: "pinned" }],
    });
    const base = state();
    base.layout.baseline.push(sourceOnly);
    expect(copyUIPlacementRegion(base, {
      region_id, from: webRegular, to: macRegular, entryIDs: [tasks, future],
    })).toEqual({ scope: macRegular, operations: [] });
  });
});

describe("assistant-private UI placements isolation and atomic writes", () => {
  const promptRegion = uIPlacementRegionID("core/composer.saved-prompts");
  const promptA = uIPlacementID("saved-prompt/fill_draft/sp-a");
  const promptB = uIPlacementID("saved-prompt/fill_draft/sp-b");
  const privateOwnerOf = (manager: string, hubScope = owner.hub_scope): UIPlacementOwnerRef => ({
    kind: "assistant_private",
    hub_scope: hubScope,
    manager_id: uIPlacementManagerID(manager),
  });
  const privateState = (
    manager: string,
    rev: string,
    opts?: { adopted?: boolean; overrides?: UIPlacementBucket[]; digest?: string; promptIds?: UIPlacementID[] },
  ): PrivatePlacements => {
    const ids = opts?.promptIds ?? [promptA];
    const recEntries = ids.map((id) => ({ id, binding: { hosts: ["web"] }, visibility: "more" as const }));
    return {
      layout: {
        owner: privateOwnerOf(manager),
        revision: uIPlacementRevision(rev),
        baseline: opts?.adopted ? [{ region_id: promptRegion, scope: uIPlacementScope("global"), entries: recEntries }] : [],
        overrides: opts?.overrides ?? [],
      },
      recommendation: {
        digest: opts?.digest ?? `digest-${manager}`,
        baseline: [{ region_id: promptRegion, scope: uIPlacementScope("global"), entries: recEntries }],
      },
    };
  };

  it("isolates active assistant caches, aborts in-flight reads on switch and switch-back, and refreshes on assistant_saved_prompts", async () => {
    setRosterDefault("assistant-a");
    chooseManager(null);
    const unsub = subscribePrivateUIPlacements(() => {});
    try {
      const socket = open();
      hello(socket, owner, true);
      await vi.waitFor(() => expect(privateReads).toHaveLength(1));
      expect(privateReads[0].url).toBe("/api/v1/managers/assistant-a/navigation/placements");
      expect(new Headers(privateReads[0].init.headers).has("X-Persona-Manager")).toBe(false);

      const genA1 = privatePlacementsGeneration();
      // Switch to assistant B while A's read is still in flight
      chooseManager("assistant-b");
      expect(privatePlacementsGeneration()).toBeGreaterThan(genA1);
      expect(privateReads[0].init.signal?.aborted).toBe(true);
      expect(privatePlacementsSnapshot()).toBeUndefined();
      await vi.waitFor(() => expect(privateReads).toHaveLength(2));
      expect(privateReads[1].url).toBe("/api/v1/managers/assistant-b/navigation/placements");

      // Late response from A must NEVER leak into B
      privateReads[0].finish(Response.json(privateState("assistant-a", "rev-a-stale", { adopted: true })));
      await settle();
      expect(privatePlacementsSnapshot()).toBeUndefined();

      // B resolves cleanly
      const snapB = privateState("assistant-b", "rev-b-1", { adopted: true, promptIds: [promptB] });
      privateReads[1].finish(Response.json(snapB));
      await vi.waitFor(() => expect(privatePlacementsSnapshot()?.layout.owner.manager_id).toBe("assistant-b"));
      expect(privatePlacementsSnapshot()?.layout.revision).toBe("rev-b-1");

      // Public invalidation or A's invalidation must NOT refresh B
      invalidate(socket, owner);
      invalidate(socket, privateOwnerOf("assistant-a"));
      expect(privateReads).toHaveLength(2);

      // Matching private invalidation and assistant_saved_prompts for B DO refresh B
      invalidate(socket, privateOwnerOf("assistant-b"));
      await vi.waitFor(() => expect(privateReads).toHaveLength(3));
      privateReads[2].finish(Response.json(privateState("assistant-b", "rev-b-2", { adopted: true, promptIds: [promptB] })));
      await vi.waitFor(() => expect(privatePlacementsSnapshot()?.layout.revision).toBe("rev-b-2"));

      socket.push({ type: "assistant_saved_prompts", manager: "assistant-b" });
      await vi.waitFor(() => expect(privateReads).toHaveLength(4));
      privateReads[3].finish(Response.json(privateState("assistant-b", "rev-b-3", { adopted: true, promptIds: [promptB] })));
      await vi.waitFor(() => expect(privatePlacementsSnapshot()?.layout.revision).toBe("rev-b-3"));

      // Switch back to A -> B's snapshot disappears immediately; switch A -> B -> A retires stale first-A generation
      chooseManager(null);
      expect(privatePlacementsSnapshot()).toBeUndefined();
      await vi.waitFor(() => expect(privateReads).toHaveLength(5));
      const staleA = privateReads[4];
      chooseManager("assistant-b");
      chooseManager(null);
      expect(staleA.init.signal?.aborted).toBe(true);
      staleA.finish(Response.json(privateState("assistant-a", "rev-a-late")));
      await settle();
      expect(privatePlacementsSnapshot()).toBeUndefined();
      await vi.waitFor(() => expect(privateReads.at(-1)!.url).toBe("/api/v1/managers/assistant-a/navigation/placements"));
      privateReads.at(-1)!.finish(Response.json(privateState("assistant-a", "rev-a-fresh", { adopted: true })));
      await vi.waitFor(() => expect(privatePlacementsSnapshot()?.layout.revision).toBe("rev-a-fresh"));
    } finally {
      unsub();
    }
  });

  it("writes Option A scopes exclusively to the active assistant's private path, adopts in one transaction, and never touches the public owner", async () => {
    setRosterDefault("assistant-a");
    const unsub = subscribePrivateUIPlacements(() => {});
    try {
      const socket = open();
      socket.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1"], ui_placements_owner: owner });
      await vi.waitFor(() => expect(privateReads).toHaveLength(1));
      expect(privateReads[0].url).toBe("/api/v1/managers/assistant-a/navigation/placements");
      const base = privateState("assistant-a", "rev-1", { adopted: false });
      privateReads[0].finish(Response.json(base));
      await vi.waitFor(() => expect(privatePlacementsSnapshot()?.layout.revision).toBe("rev-1"));

      // Rejects a mismatched public owner base without issuing any network call
      const wrongOwner = await patchPrivateUIPlacements({
        base: state("first"),
        formFactor: "regular",
        operations: [{ op: "set_visibility", target: { region_id: promptRegion, id: promptA }, visibility: "pinned" }],
      });
      expect(wrongOwner).toEqual({ status: "read_only", reason: "owner_changed" });
      expect(privateWrites).toHaveLength(0);
      expect(writes).toHaveLength(0);

      // Same-transaction adopt_recommendation + set_visibility under Option A web:compact
      const pending = patchPrivateUIPlacements({
        base,
        formFactor: "compact",
        operations: [
          {
            op: "adopt_recommendation",
            revision: base.layout.revision,
            recommendation_digest: base.recommendation.digest,
            confirmed: [{ target: { region_id: promptRegion, id: promptA }, leaf: "binding" }],
          },
          { op: "set_visibility", target: { region_id: promptRegion, id: promptA }, visibility: "pinned" },
        ],
      });
      await vi.waitFor(() => expect(privateWrites).toHaveLength(1));
      expect(privateWrites[0].url).toBe("/api/v1/managers/assistant-a/navigation/placements");
      expect(writes).toHaveLength(0);
      const body = JSON.parse(String(privateWrites[0].init.body)) as UIPlacementPatch;
      expect(body.owner).toEqual(privateOwnerOf("assistant-a"));
      expect(body.operations).toEqual([
        {
          op: "adopt_recommendation",
          revision: "rev-1",
          recommendation_digest: "digest-assistant-a",
          confirmed: [{ target: { region_id: promptRegion, scope: "web:compact", id: promptA }, leaf: "binding" }],
        },
        { op: "set_visibility", target: { region_id: promptRegion, scope: "web:compact", id: promptA }, visibility: "pinned" },
      ]);
      const next = privateState("assistant-a", "rev-2", {
        adopted: true,
        overrides: [{ region_id: promptRegion, scope: uIPlacementScope("web:compact"), entries: [{ id: promptA, visibility: "pinned" }] }],
      });
      privateWrites[0].finish(Response.json({ layout: next.layout }));
      expect(await pending).toEqual({ status: "saved", revision: "rev-2" });
    } finally {
      unsub();
    }
  });

  it("handles 409 single reread & replay, 503 offline read-only, and legacy Hub unsupported degradation", async () => {
    setRosterDefault("assistant-a");
    const unsub = subscribePrivateUIPlacements(() => {});
    try {
      // Legacy Hub without ui_placements_v1 / ui_placements_owner -> unsupported read-only, zero requests
      const legacy = open();
      hello(legacy);
      expect(privatePlacementsReadOnly()).toBe("unsupported");
      expect(privateReads).toHaveLength(0);

      // Connected Hub -> load adopted state, trigger 409 on leaf edit, reread once and replay once
      const socket = open();
      hello(socket, owner, true);
      await vi.waitFor(() => expect(privateReads).toHaveLength(1));
      const base = privateState("assistant-a", "rev-1", { adopted: true });
      privateReads[0].finish(Response.json(base));
      await vi.waitFor(() => expect(privatePlacementsSnapshot()?.layout.revision).toBe("rev-1"));

      const replayed = patchPrivateUIPlacements({
        base,
        formFactor: "regular",
        operations: [{ op: "set_visibility", target: { region_id: promptRegion, id: promptA }, visibility: "pinned" }],
      });
      await vi.waitFor(() => expect(privateWrites).toHaveLength(1));
      privateWrites[0].finish(reject("revision_conflict"));
      await vi.waitFor(() => expect(privateReads).toHaveLength(2));
      // Unrelated compact change -> safe to replay regular edit once
      const latest = privateState("assistant-a", "rev-2", {
        adopted: true,
        overrides: [{ region_id: promptRegion, scope: uIPlacementScope("web:compact"), entries: [{ id: promptA, visibility: "hidden" }] }],
      });
      privateReads[1].finish(Response.json(latest));
      await vi.waitFor(() => expect(privateWrites).toHaveLength(2));
      expect(JSON.parse(String(privateWrites[1].init.body)).revision).toBe("rev-2");
      privateWrites[1].finish(Response.json({ layout: privateState("assistant-a", "rev-3", { adopted: true }).layout }));
      expect(await replayed).toEqual({ status: "saved", revision: "rev-3" });
      await vi.waitFor(() => expect(privateReads).toHaveLength(3));
      privateReads[2].finish(unavailable());
      await vi.waitFor(() => expect(privatePlacementsReadOnly()).toBe("owner_unavailable"));
      // Cached same-owner snapshot remains readable while 503 blocks writes
      expect(privatePlacementsSnapshot()?.layout.owner.manager_id).toBe("assistant-a");
      expect(await patchPrivateUIPlacements({
        base: latest,
        formFactor: "regular",
        operations: [{ op: "set_visibility", target: { region_id: promptRegion, id: promptA }, visibility: "hidden" }],
      })).toEqual({ status: "read_only", reason: "owner_unavailable" });
    } finally {
      unsub();
    }
  });
});

describe("server-protected grouped adoption undo (#35732)", () => {
  it("projects revision-matching protected_undo on GET, drops mismatched markers, and degrades cleanly on older Hubs", async () => {
    // Older Hub response without protected_undo
    const base = state("rev-old");
    await load(base);
    expect(publicPlacementsSnapshot()?.protected_undo).toBeUndefined();

    // Newer Hub response with matching protected_undo
    const adopted: PublicPlacements = {
      ...state("rev-adopted"),
      protected_undo: { revision: uIPlacementRevision("rev-adopted"), scopes: [webRegular] },
    };
    invalidate(Socket.last);
    reads.at(-1)!.finish(Response.json(adopted));
    await vi.waitFor(() => expect(revision()).toBe("rev-adopted"));
    expect(publicPlacementsSnapshot()?.protected_undo).toEqual({
      revision: "rev-adopted",
      scopes: [webRegular],
    });

    // Fail-closed: mismatched protected_undo revision is stripped client-side too
    const staleMarker: PublicPlacements = {
      ...state("rev-newer"),
      protected_undo: { revision: uIPlacementRevision("rev-adopted"), scopes: [webRegular] },
    };
    invalidate(Socket.last);
    reads.at(-1)!.finish(Response.json(staleMarker));
    await vi.waitFor(() => expect(revision()).toBe("rev-newer"));
    expect(publicPlacementsSnapshot()?.protected_undo).toBeUndefined();
  });

  it("sends undo_grouped_adoption without a target field and refreshes canonical state after save", async () => {
    const adopted: PublicPlacements = {
      ...state("rev-adopted"),
      protected_undo: { revision: uIPlacementRevision("rev-adopted"), scopes: [webRegular] },
    };
    await load(adopted);

    const pending = patchPublicUIPlacements({
      base: adopted,
      formFactor: "regular",
      scope: webRegular,
      operations: [{ op: "undo_grouped_adoption", revision: adopted.layout.revision }],
    });
    expect(writes).toHaveLength(1);
    const body = sent(0);
    expect(body).toEqual({
      owner,
      revision: "rev-adopted",
      operations: [{ op: "undo_grouped_adoption", revision: "rev-adopted" }],
    });
    expect("target" in body.operations[0]).toBe(false);

    const restored = state("rev-restored");
    writes[0].finish(Response.json({ layout: restored.layout }));
    expect(await pending).toEqual({ status: "saved", revision: "rev-restored" });

    // Canonical GET clears protected_undo and publishes restored layout
    await vi.waitFor(() => expect(reads.length).toBeGreaterThanOrEqual(2));
    reads.at(-1)!.finish(Response.json(restored));
    await vi.waitFor(() => expect(revision()).toBe("rev-restored"));
    expect(publicPlacementsSnapshot()?.protected_undo).toBeUndefined();
  });

  it("rereads canonical state without replaying when undo_grouped_adoption conflicts with a concurrent edit", async () => {
    const adopted: PublicPlacements = {
      ...state("rev-adopted"),
      protected_undo: { revision: uIPlacementRevision("rev-adopted"), scopes: [webRegular] },
    };
    await load(adopted);

    const pending = patchPublicUIPlacements({
      base: adopted,
      formFactor: "regular",
      scope: webRegular,
      operations: [{ op: "undo_grouped_adoption", revision: adopted.layout.revision }],
    });
    expect(writes).toHaveLength(1);
    writes[0].finish(reject("revision_conflict"));

    await vi.waitFor(() => expect(reads).toHaveLength(2));
    const concurrent = state("rev-concurrent", [
      bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] }),
    ]);
    reads[1].finish(Response.json(concurrent));

    expect(await pending).toEqual({
      status: "conflict",
      reason: "revision_conflict",
      latest: concurrent,
    });
    // Must NEVER replay undo_grouped_adoption over concurrent edit
    expect(writes).toHaveLength(1);
    expect(publicPlacementsSnapshot()?.layout.revision).toBe("rev-concurrent");
    expect(publicPlacementsSnapshot()?.protected_undo).toBeUndefined();
  });

  it("detects stale local revision before sending undo_grouped_adoption and rereads latest state", async () => {
    const adopted: PublicPlacements = {
      ...state("rev-adopted"),
      protected_undo: { revision: uIPlacementRevision("rev-adopted"), scopes: [webRegular] },
    };
    await load(adopted);
    const newer = state("rev-newer");
    invalidate(Socket.last);
    reads.at(-1)!.finish(Response.json(newer));
    await vi.waitFor(() => expect(revision()).toBe("rev-newer"));

    const pending = patchPublicUIPlacements({
      base: adopted,
      formFactor: "regular",
      scope: webRegular,
      operations: [{ op: "undo_grouped_adoption", revision: adopted.layout.revision }],
    });
    expect(writes).toHaveLength(0);
    await vi.waitFor(() => expect(reads).toHaveLength(3));
    reads[2].finish(Response.json(newer));
    expect(await pending).toEqual({
      status: "conflict",
      reason: "revision_conflict",
      latest: newer,
    });
    expect(writes).toHaveLength(0);
  });

  it("preserves protected_undo.preset_id on GET, forwards preset_id with mixed explicit op scopes, and never replays preset 409s (#36368)", async () => {
    const presetId = uIPlacementPresetID("compact_focus");
    const processRegion = uIPlacementRegionID("core/message.process-blocks");
    const bgId = uIPlacementID("core/message.background-activity");
    const globalScope = uIPlacementScope("global");

    const base = state("rev-preset-base");
    await load(base);

    // 1. Sends preset_id and preserves explicit target.scope (global) alongside default client scope (web:regular).
    const ops: UIPlacementEdit[] = [
      { op: "set_limit", target: { region_id }, limit: 2 },
      { op: "set_visibility", target: { region_id, id: tasks }, visibility: "more" },
      { op: "set_visibility", target: { scope: globalScope, region_id: processRegion, id: bgId }, visibility: "hidden" },
    ];
    const applyPending = patchPublicUIPlacements({
      base,
      formFactor: "regular",
      scope: webRegular,
      presetId,
      operations: ops,
    });
    expect(writes).toHaveLength(1);
    expect(sent(0)).toEqual({
      owner,
      revision: "rev-preset-base",
      preset_id: "compact_focus",
      operations: [
        { op: "set_limit", target: { scope: webRegular, region_id }, limit: 2 },
        { op: "set_visibility", target: { scope: webRegular, region_id, id: tasks }, visibility: "more" },
        { op: "set_visibility", target: { scope: globalScope, region_id: processRegion, id: bgId }, visibility: "hidden" },
      ],
    });

    const applied: PublicPlacements = {
      ...state("rev-preset-applied"),
      protected_undo: {
        revision: uIPlacementRevision("rev-preset-applied"),
        scopes: [webRegular, globalScope],
        preset_id: presetId,
      },
    };
    writes[0].finish(Response.json({ layout: applied.layout, protected_undo: applied.protected_undo }));
    expect(await applyPending).toEqual({ status: "saved", revision: "rev-preset-applied" });

    // Canonical GET retains protected_undo.preset_id alongside revision and scopes.
    await vi.waitFor(() => expect(reads.length).toBeGreaterThanOrEqual(2));
    reads.at(-1)!.finish(Response.json(applied));
    await vi.waitFor(() => expect(revision()).toBe("rev-preset-applied"));
    expect(publicPlacementsSnapshot()?.protected_undo).toEqual({
      revision: "rev-preset-applied",
      scopes: [webRegular, globalScope],
      preset_id: "compact_focus",
    });

    // 2. Rejects combining presetId with undo_grouped_adoption without sending any request.
    await expect(patchPublicUIPlacements({
      base: applied,
      formFactor: "regular",
      scope: webRegular,
      presetId,
      operations: [{ op: "undo_grouped_adoption", revision: applied.layout.revision }],
    })).rejects.toThrow(/preset_id/);
    expect(writes).toHaveLength(1);

    // 3. On 409 conflict, a preset batch MUST reread canonical state and fail closed without silently replaying,
    //    even when the concurrent edit touched an unrelated scope.
    const conflictPending = patchPublicUIPlacements({
      base: applied,
      formFactor: "regular",
      scope: webRegular,
      presetId,
      operations: [{ op: "set_limit", target: { region_id }, limit: 2 }],
    });
    expect(writes).toHaveLength(2);
    writes[1].finish(reject("revision_conflict"));
    await vi.waitFor(() => expect(reads.length).toBeGreaterThanOrEqual(3));
    const latestAfterOtherScope = state("rev-other-scope", [bucket(macRegular, { limit: 1 })]);
    reads.at(-1)!.finish(Response.json(latestAfterOtherScope));
    expect(await conflictPending).toEqual({
      status: "conflict",
      reason: "revision_conflict",
      latest: latestAfterOtherScope,
    });
    expect(writes).toHaveLength(2);
  });
});
