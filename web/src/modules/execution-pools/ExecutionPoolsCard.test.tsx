// @vitest-environment jsdom
// Settings › Models › Execution Pools: saved pools only (no default slots, #18707), saves with revision checking,
// routing tests, and clean 404 handling.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n, t } from "../../i18n";
import type { ExecutionPoolCatalogView } from "./api";
import { MANAGER_HEADER, pinManager } from "../../lib/manager-choice";
import { ExecutionPoolsCard } from "./ExecutionPoolsCard";
import { executionPools } from "./module";

const toast = vi.hoisted(() => vi.fn());
const storeMachines = vi.hoisted(() => ({
  value: [] as Array<{ id: string; name: string; online: boolean }>,
}));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      select({
        ...real.getState(),
        machines: storeMachines.value.length
          ? (storeMachines.value as ReturnType<typeof real.getState>["machines"])
          : real.getState().machines,
      }),
  };
});
vi.mock("../../views/execution/hooks", () => ({
  useExecutionCatalog: () => ({
    catalog: {
      runtimes: [{ runtime: "claude" }, { runtime: "codex" }],
      channels: [{ name: "gw", display_name: "Team Gateway", kind: "managed", runtimes: ["claude", "codex"] }],
      machines: [{ machine: "m1", online: true, known: true, runtimes: ["claude", "codex"], channels: ["gw", "native:claude"] }],
    },
    loading: false,
    error: "",
  }),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Call = { url: string; method: string; body?: Record<string, unknown>; manager?: string | null; signal?: AbortSignal | null };
let calls: Call[];
let poolsStatus: number;
/** The answers the next pool saves get, in order; a 200 once it is empty. */
let poolSaves: number[];
let fetchOverride: ((call: Call) => Promise<Response> | null) | null;
let view: ExecutionPoolCatalogView;
let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  await addCatalogs(executionPools.locales!);
  toast.mockClear();
  calls = [];
  poolsStatus = 200;
  poolSaves = [];
  fetchOverride = null;
  view = {
    revision: 3,
    pools: [
      {
        id: "claude-local",
        name: "Claude Local",
        kind: "node",
        member_mode: "auto_matching",
        spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" },
        source: "explicit",
        ready_machines: ["m1"],
        active_tasks: 0,
        available_slots: -1,
      },
      {
        id: "core",
        name: "Core Tier",
        kind: "node",
        member_mode: "auto_matching",
        spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
        source: "explicit",
        ready_machines: ["m1"],
        active_tasks: 0,
        available_slots: -1,
      },
    ],
    rollbacks: [{ revision: 2, at: "2026-11-28T00:00:00Z", action: "save", pool: "claude-local", ids: ["claude-local"] }],
  };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const call: Call = {
      url,
      method: init?.method ?? "GET",
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
      signal: init?.signal ?? null,
    };
    calls.push({ ...call, manager: new Headers(init?.headers).get(MANAGER_HEADER) });
    const custom = fetchOverride?.(call);
    if (custom) return custom;
    if (call.method === "PUT" && /\/execution\/pools\/[^/?]+$/.test(url) && poolSaves.length) {
      const status = poolSaves.shift()!;
      if (status !== 200) return json({ error: "revision changed" }, status);
    }
    if (call.method === "GET" && url.endsWith("/execution/pools")) {
      return poolsStatus === 200 ? json(view) : json({ error: "not found" }, poolsStatus);
    }
    if (call.method === "POST" && url.endsWith("/execution/pools/resolve")) {
      return json({
        pool_id: "claude-local",
        kind: "node",
        machine: "m1",
        candidate: 0,
        of: 1,
        spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" },
        reason: "first",
        verdict: { spec: { runtime: "claude", model: "claude-sonnet-4-6" }, level: "allowed", recommended: true },
        active_tasks: 0,
      });
    }
    return json({ ok: true, revision: 4 });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("ExecutionPoolsCard", () => {
  it("hides cleanly and reports older hubs returning 404", async () => {
    poolsStatus = 404;
    const onMissing = vi.fn();
    await act(async () => { root.render(<ExecutionPoolsCard onMissing={onMissing} />); });
    await flush();
    expect(host.textContent).toBe("");
    expect(onMissing).toHaveBeenCalledTimes(1);
  });

  it("renders the pools group without default slots or topology", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    expect(host.querySelector('[data-settings-group="execution-pool-defaults"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="execution-pools"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="execution-zones"]')).toBeNull();
    expect(host.textContent).not.toContain(t("execution-pools.zones_title"));
    expect(calls.some((c) => c.url.endsWith("/execution/topology"))).toBe(false);
  });

  it("opens model-provider setup from the empty state", async () => {
    view.pools = [];
    const onConnections = vi.fn();
    await act(async () => { root.render(<ExecutionPoolsCard onConnections={onConnections} />); });
    await flush();

    const connectBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_empty_connections"));
    expect(connectBtn).toBeTruthy();
    await act(async () => { connectBtn!.click(); });
    expect(onConnections).toHaveBeenCalledTimes(1);
  });

  it("renders saved pools and tests routing", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    expect(host.textContent).toContain("Claude Local");
    expect(host.textContent).toContain("Core Tier");

    const testBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("execution-pools.pool_test_resolve")));
    expect(testBtn).toBeTruthy();
    await act(async () => { testBtn!.click(); });
    await flush();
    expect(host.textContent).toContain("m1");
    expect(calls.some((c) => c.url.endsWith("/execution/pools/slots"))).toBe(false);
  });

  it("preserves candidate speed and permission_mode when editing and saving a pool", async () => {
    view.pools = [
      {
        id: "core",
        name: "Core Tier",
        kind: "node",
        member_mode: "auto_matching",
        spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
        speed: "fast",
        permission_mode: "acceptEdits",
        candidates: [
          {
            spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6", effort: "high" },
            launcher: "custom-claude",
            speed: "fast",
            permission_mode: "acceptEdits",
          },
          {
            spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
            launcher: "gw-claude",
            speed: "standard",
            permission_mode: "plan",
          },
        ],
        source: "explicit",
        ready_machines: ["m1"],
        active_tasks: 0,
        available_slots: -1,
      },
    ];

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    expect(nameInput).toBeTruthy();
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(nameInput, "Core Tier Custom");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save"));
    expect(saveBtn).toBeTruthy();
    expect((saveBtn as HTMLButtonElement).disabled).toBe(false);
    await act(async () => { saveBtn!.click(); });
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.url.endsWith("/execution/pools/core"));
    expect(putCall).toBeTruthy();
    expect(putCall?.body?.candidates).toEqual([
      {
        spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6", effort: "high" },
        launcher: "custom-claude",
        speed: "fast",
        permission_mode: "acceptEdits",
      },
      {
        spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
        launcher: "gw-claude",
        speed: "standard",
        permission_mode: "plan",
      },
    ]);
  });

  it("keeps a route's channel and launcher when the mode it already has is clicked again", async () => {
    view.pools = [
      {
        id: "gw-pool",
        name: "Gateway Pool",
        kind: "node",
        member_mode: "auto_matching",
        candidates: [{ spec: { runtime: "codex", channel: "gw", model: "model-1" }, launcher: "gw-codex" }],
        source: "explicit",
        ready_machines: [],
        active_tasks: 0,
        available_slots: -1,
      },
    ];

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const gatewayBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_mode_gateway"));
    await act(async () => { gatewayBtn!.click(); });
    await flush();
    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(nameInput, "Renamed Gateway Pool");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save"));
    await act(async () => { saveBtn!.click(); });
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.url.endsWith("/execution/pools/gw-pool"));
    expect(putCall?.body?.candidates).toEqual([
      { spec: { runtime: "codex", channel: "gw", model: "model-1" }, launcher: "gw-codex" },
    ]);
  });

  it("preserves an API candidate runtime and effort when only the pool name changes", async () => {
    view.pools = [
      {
        id: "api-pool",
        name: "API Pool",
        kind: "api",
        candidates: [
          {
            spec: { runtime: "remote-runtime", channel: "gw", model: "model-1", effort: "high" },
            launcher: "custom-api",
            speed: "fast",
            permission_mode: "plan",
          },
        ],
        source: "explicit",
        ready_machines: [],
        active_tasks: 0,
        available_slots: -1,
      },
    ];

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(nameInput, "Renamed API Pool");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save"));
    await act(async () => { saveBtn!.click(); });
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.url.endsWith("/execution/pools/api-pool"));
    expect(putCall?.body?.candidates).toEqual([
      {
        spec: { runtime: "remote-runtime", channel: "gw", model: "model-1", effort: "high" },
        launcher: "custom-api",
        speed: "fast",
        permission_mode: "plan",
      },
    ]);
  });

  it("gives a new pool with a non-ASCII name an unused id and sends the loaded revision", async () => {
    view.pools = [{ ...view.pools[0], id: "pool", name: "Existing Pool" }];
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const addBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("execution-pools.pool_add")));
    await act(async () => { addBtn!.click(); });
    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(nameInput, "代码池");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save"));
    await act(async () => { saveBtn!.click(); });
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.url.includes("/execution/pools/"));
    expect(putCall?.url).toBe("/api/v1/execution/pools/pool-2");
    expect(putCall?.body).toMatchObject({ id: "pool-2", revision: 3 });
  });

  it.each(["slots", "rollback", "resolve"])("never creates a pool with the reserved id %s", async (reserved) => {
    view.pools = [];
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const addBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("execution-pools.pool_add")));
    await act(async () => { addBtn!.click(); });
    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(nameInput, reserved);
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save"));
    await act(async () => { saveBtn!.click(); });
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.url.includes("/execution/pools/"));
    expect(putCall?.url).toBe(`/api/v1/execution/pools/${reserved}-2`);
  });

  it("refuses to save a new draft whose explicit id already exists", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const addBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("execution-pools.pool_add")));
    await act(async () => { addBtn!.click(); });
    const idInput = host.querySelector('input[placeholder="pool"]') as HTMLInputElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(idInput, "core");
      idInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save"));
    await act(async () => { saveBtn!.click(); });
    await flush();

    expect(calls.filter((c) => c.method === "PUT" && c.url.includes("/execution/pools/"))).toHaveLength(0);
  });

  const typeName = async (value: string) => {
    const input = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
  };
  const save = async () => {
    const button = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save"));
    await act(async () => { button!.click(); });
    await flush();
  };
  const poolPuts = () => calls.filter((c) => c.method === "PUT" && /\/execution\/pools\/[^/?]+$/.test(c.url));

  it("keeps a pool draft through a revision conflict and saves it against the revision the reload brings", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    await typeName("Renamed while someone else saved");
    poolSaves = [409];
    view = { ...view, revision: 7 }; // what the reload after the conflict reads
    await save();
    expect(poolPuts()).toHaveLength(1);
    expect(poolPuts()[0].body).toMatchObject({ revision: 3 });
    expect((host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement).value).toBe("Renamed while someone else saved");
    await save();
    expect(poolPuts()).toHaveLength(2);
    expect(poolPuts()[1].body).toMatchObject({ name: "Renamed while someone else saved", revision: 7 });
  });

  it("after a conflict keeps only the fields typed here and takes the rest from the latest version", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    await typeName("Renamed here");
    poolSaves = [409];
    // another device capped the pool meanwhile: the reload brings it
    view = { ...view, revision: 7, pools: view.pools.map((p, i) => (i === 0 ? { ...p, max_concurrent_tasks: 1 } : p)) };
    await save();
    await save();
    expect(poolPuts()).toHaveLength(2);
    expect(poolPuts()[1].body).toMatchObject({ name: "Renamed here", max_concurrent_tasks: 1, revision: 7 });
    expect(toast).toHaveBeenCalledWith(t("execution-pools.pool_conflict_kept"));
  });

  it("says so when the other device changed what was typed here, and keeps what was typed", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    await typeName("Mine");
    poolSaves = [409];
    view = { ...view, revision: 7, pools: view.pools.map((p, i) => (i === 0 ? { ...p, name: "Theirs" } : p)) };
    await save();
    expect(toast).toHaveBeenCalledWith(t("execution-pools.pool_conflict_clash"));
    await save();
    expect(poolPuts()[1].body).toMatchObject({ name: "Mine", revision: 7 });
  });

  it("keeps a pool deleted elsewhere as a new one, and says saving creates it again", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    await typeName("Still wanted");
    poolSaves = [409];
    view = { ...view, revision: 7, pools: view.pools.slice(1) };
    await save();
    expect(toast).toHaveBeenCalledWith(t("execution-pools.pool_deleted_elsewhere"));
    expect((host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement).value).toBe("Still wanted");
    await save();
    expect(poolPuts()).toHaveLength(2);
    expect(poolPuts()[1].url).toMatch(/\/execution\/pools\/claude-local$/);
    expect(poolPuts()[1].body).toMatchObject({ name: "Still wanted", revision: 7 });
  });

  it("sends its reads and writes to the assistant Settings is showing", async () => {
    const unpin = pinManager("/execution", "work");
    try {
      await act(async () => { root.render(<ExecutionPoolsCard />); });
      await flush();
      await typeName("Work pool");
      await save();
      const ours = calls.filter((c) => c.url.includes("/execution/"));
      expect(ours.length).toBeGreaterThan(1);
      for (const c of ours) expect(c.manager, `${c.method} ${c.url}`).toBe("work");
    } finally {
      unpin();
    }
  });

  it("ignores rapid double-clicks on save and delete while a mutation is already in flight", async () => {
    let releasePut: ((res: Response) => void) | undefined;
    let releaseDel: ((res: Response) => void) | undefined;
    fetchOverride = (call) => {
      if (call.method === "PUT" && /\/execution\/pools\/[^/?]+$/.test(call.url)) {
        return new Promise<Response>((resolve) => { releasePut = resolve; });
      }
      if (call.method === "DELETE" && call.url.includes("/execution/pools/")) {
        return new Promise<Response>((resolve) => { releaseDel = resolve; });
      }
      return null;
    };

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    await typeName("Edited once");

    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save")) as HTMLButtonElement;
    await act(async () => {
      saveBtn.click();
      saveBtn.click();
    });
    expect(poolPuts()).toHaveLength(1);
    await act(async () => { releasePut?.(json({ ok: true, revision: 4 })); });
    await flush();

    const delBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_delete")) as HTMLButtonElement;
    await act(async () => {
      delBtn.click();
      delBtn.click();
    });
    expect(calls.filter((c) => c.method === "DELETE" && c.url.includes("/execution/pools/"))).toHaveLength(1);
    await act(async () => { releaseDel?.(json({ ok: true, revision: 5 })); });
    await flush();
  });

  it("discards stale routing-test results after switching pools and preserves newer in-flight resolving state", async () => {
    const pendingResolves: Array<{ pool: string; resolve: (res: Response) => void }> = [];
    fetchOverride = (call) => {
      if (call.method === "POST" && call.url.endsWith("/execution/pools/resolve")) {
        const pool = String(call.body?.pool ?? "");
        return new Promise<Response>((resolve) => { pendingResolves.push({ pool, resolve }); });
      }
      return null;
    };

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const findTestBtn = () =>
      Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("execution-pools.pool_test_resolve"))) as HTMLButtonElement;

    // Trigger resolve on first pool ("claude-local")
    await act(async () => { findTestBtn().click(); });
    expect(pendingResolves).toHaveLength(1);
    expect(pendingResolves[0].pool).toBe("claude-local");

    // Switch to "Core Tier" and trigger a second resolve while the first is still pending
    const coreBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("Core Tier")) as HTMLButtonElement;
    await act(async () => { coreBtn.click(); });
    await flush();
    expect(findTestBtn().disabled).toBe(false);

    await act(async () => { findTestBtn().click(); });
    expect(pendingResolves).toHaveLength(2);
    expect(pendingResolves[1].pool).toBe("core");
    expect(findTestBtn().disabled).toBe(true);

    // Resolve the stale "claude-local" request first
    await act(async () => {
      pendingResolves[0].resolve(json({
        pool_id: "claude-local",
        kind: "node",
        machine: "stale-machine",
        candidate: 0,
        of: 1,
        spec: { runtime: "claude", channel: "native:claude", model: "stale-model" },
        reason: "first",
        verdict: { spec: { runtime: "claude", model: "stale-model" }, level: "allowed", recommended: true },
        active_tasks: 0,
      }));
    });
    await flush();

    expect(host.textContent).not.toContain("stale-machine");
    expect(findTestBtn().disabled).toBe(true);

    // Now resolve the fresh "core" request
    await act(async () => {
      pendingResolves[1].resolve(json({
        pool_id: "core",
        kind: "node",
        machine: "fresh-machine",
        candidate: 0,
        of: 1,
        spec: { runtime: "claude", channel: "gw", model: "fresh-model" },
        reason: "first",
        verdict: { spec: { runtime: "claude", model: "fresh-model" }, level: "allowed", recommended: true },
        active_tasks: 0,
      }));
    });
    await flush();

    expect(host.textContent).toContain("fresh-machine");
    expect(findTestBtn().disabled).toBe(false);
  });

  it("drops stale route model fetch results and keeps loading state when route config changes before discovery settles", async () => {
    const pendingFetches: Array<{ url: string; resolve: (res: Response) => void; reject: (err: Error) => void }> = [];
    fetchOverride = (call) => {
      if (call.url.includes("/models") || call.url.includes("/execution/channels/")) {
        return new Promise<Response>((resolve, reject) => {
          pendingFetches.push({ url: call.url, resolve, reject });
        });
      }
      return null;
    };

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const findFetchBtn = () =>
      Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.trim() === t("execution-pools.pool_fetch_models") ||
        b.textContent?.trim() === t("execution-pools.pool_fetching_models"),
      ) as HTMLButtonElement;

    // Trigger discovery on route 1 (local claude)
    await act(async () => { findFetchBtn().click(); });
    expect(pendingFetches).toHaveLength(1);
    expect(findFetchBtn().disabled).toBe(true);

    // Switch route 1 from Local to Gateway while the first discovery is still pending
    const gwBtn = Array.from(host.querySelectorAll("button")).find((b) =>
      b.textContent?.trim() === t("execution-pools.pool_mode_gateway"),
    ) as HTMLButtonElement;
    await act(async () => { gwBtn.click(); });
    await flush();

    // Reject the obsolete local-claude discovery after switching route 1 to Gateway
    await act(async () => { pendingFetches[0].reject(new Error("stale local timeout")); });
    await flush();

    expect(host.textContent).not.toContain("stale local timeout");
    expect(findFetchBtn().disabled).toBe(false);
  });

  it("does not clobber newly selected pool edits when an earlier pool save resolves or hits 409", async () => {
    let releasePut: ((res: Response) => void) | undefined;
    fetchOverride = (call) => {
      if (call.method === "PUT" && call.url.endsWith("/execution/pools/claude-local")) {
        return new Promise<Response>((resolve) => { releasePut = resolve; });
      }
      return null;
    };

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    await typeName("Local Edited");

    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution-pools.pool_save")) as HTMLButtonElement;
    await act(async () => { saveBtn.click(); });
    expect(releasePut).toBeDefined();

    // Switch to Core Tier and edit it while claude-local save is still in flight
    const coreBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("Core Tier")) as HTMLButtonElement;
    await act(async () => { coreBtn.click(); });
    await flush();
    await typeName("Core Tier Edited");

    // Settle the earlier claude-local save with 200
    await act(async () => { releasePut?.(json({ ok: true, revision: 4 })); });
    await flush();

    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    expect(nameInput.value).toBe("Core Tier Edited");
  });

  it("fences rollback completion so switching pools preserves unsaved edits and in-flight resolve state", async () => {
    let releaseRollback: ((res: Response) => void) | undefined;
    let releaseResolve: ((res: Response) => void) | undefined;
    fetchOverride = (call) => {
      if (call.method === "POST" && call.url.endsWith("/execution/pools/rollback")) {
        return new Promise<Response>((resolve) => { releaseRollback = resolve; });
      }
      if (call.method === "POST" && call.url.endsWith("/execution/pools/resolve")) {
        return new Promise<Response>((resolve) => { releaseResolve = resolve; });
      }
      return null;
    };

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    // Open rollback history and start a rollback while viewing "Claude Local".
    const undoBtn = Array.from(host.querySelectorAll("button")).find((b) =>
      b.textContent?.includes(t("execution.undo_last")),
    ) as HTMLButtonElement;
    await act(async () => { undoBtn.click(); });
    await flush();

    const rollbackBtn = Array.from(host.querySelectorAll("button")).find((b) =>
      b.textContent?.trim() === t("execution.rollback"),
    ) as HTMLButtonElement;
    await act(async () => { rollbackBtn.click(); });
    expect(releaseRollback).toBeDefined();

    // Switch to "Core Tier", edit its draft, and start a routing test while rollback is still in flight.
    const coreBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("Core Tier")) as HTMLButtonElement;
    await act(async () => { coreBtn.click(); });
    await flush();
    await typeName("Core Tier Unsaved");

    const testBtn = Array.from(host.querySelectorAll("button")).find((b) =>
      b.textContent?.includes(t("execution-pools.pool_test_resolve")),
    ) as HTMLButtonElement;
    await act(async () => { testBtn.click(); });
    expect(releaseResolve).toBeDefined();

    // Complete rollback: its reload must not wipe Core Tier's unsaved edits or discard its pending resolve.
    await act(async () => { releaseRollback?.(json({ ok: true, revision: 4 })); });
    await flush();

    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    expect(nameInput.value).toBe("Core Tier Unsaved");

    await act(async () => {
      releaseResolve?.(json({
        pool_id: "core",
        kind: "node",
        machine: "core-fresh-machine",
        candidate: 0,
        of: 1,
        spec: { runtime: "claude", channel: "gw", model: "fresh-model" },
        reason: "first",
        verdict: { spec: { runtime: "claude", model: "fresh-model" }, level: "allowed", recommended: true },
        active_tasks: 0,
      }));
    });
    await flush();
    expect(host.textContent).toContain("core-fresh-machine");
  });

  it("drops stale all-machine native discovery results when explicit pool machine membership changes", async () => {
    storeMachines.value = [
      { id: "m1", name: "M1", online: true },
      { id: "m2", name: "M2", online: true },
      { id: "m3", name: "M3", online: true },
    ];
    try {
      view.pools[0] = {
        ...view.pools[0],
        member_mode: "explicit",
        machines: ["m1", "m2", "m3"],
        spec: { runtime: "codex", channel: "native:codex", model: "gpt-5" },
      };

      const pendingFetches: Array<{ url: string; resolve: (res: Response) => void }> = [];
      fetchOverride = (call) => {
        if (call.url.includes("/models") || call.url.includes("/execution/channels/")) {
          return new Promise<Response>((resolve) => {
            pendingFetches.push({ url: call.url, resolve });
          });
        }
        return null;
      };

      await act(async () => { root.render(<ExecutionPoolsCard />); });
      await flush();

      // Select "All machines" pull scope so the cache key stays codex@__all__ after unchecking m3.
      const scopeSelect = Array.from(host.querySelectorAll("select")).find((s) =>
        Array.from(s.options).some((o) => o.value === "__all__"),
      ) as HTMLSelectElement;
      expect(scopeSelect).toBeTruthy();
      await act(async () => {
        scopeSelect.value = "__all__";
        scopeSelect.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await flush();

      const findFetchBtn = () =>
        Array.from(host.querySelectorAll("button")).find((b) =>
          b.textContent?.trim() === t("execution-pools.pool_fetch_models") ||
          b.textContent?.trim() === t("execution-pools.pool_fetching_models"),
        ) as HTMLButtonElement;

      await act(async () => { findFetchBtn().click(); });
      expect(pendingFetches.length).toBeGreaterThan(0);
      expect(findFetchBtn().disabled).toBe(true);

      // Uncheck M3 while all-machine discovery is still pending (M1 and M2 remain, so scope is still __all__).
      const m3Checkbox = Array.from(host.querySelectorAll("label")).find((l) =>
        l.textContent?.trim() === "M3",
      )?.querySelector('input[type="checkbox"]') as HTMLInputElement;
      expect(m3Checkbox).toBeTruthy();
      await act(async () => { m3Checkbox.click(); });
      await flush();
      expect(findFetchBtn().disabled).toBe(false);

      // Resolve the obsolete M1+M2+M3 discovery; its stale M3 model must be discarded.
      await act(async () => {
        for (const p of pendingFetches) {
          p.resolve(json({
            models: [{ id: "stale-m3-model", name: "Stale M3 Model" }],
            machines: ["m1", "m2", "m3"],
          }));
        }
      });
      await flush();

      expect(host.textContent).not.toContain("stale-m3-model");
    } finally {
      storeMachines.value = [];
    }
  });

  it("aborts in-flight multi-machine native discovery on runtime switch without querying remaining machines or showing gateway_error", async () => {
    storeMachines.value = [
      { id: "m1", name: "M1", online: true },
      { id: "m2", name: "M2", online: true },
      { id: "m3", name: "M3", online: true },
    ];
    try {
      view.pools[0] = {
        ...view.pools[0],
        member_mode: "explicit",
        machines: ["m1", "m2", "m3"],
        spec: { runtime: "codex", channel: "native:codex", model: "gpt-5" },
      };

      let m2Signal: AbortSignal | null | undefined;
      const queriedMachines: string[] = [];
      fetchOverride = (call) => {
        const match = call.url.match(/\/machines\/([^/]+)\/launchers\/([^/]+)\/models/);
        if (!match) return null;
        const [, machineId, runtime] = match;
        queriedMachines.push(`${machineId}:${runtime}`);
        if (runtime === "codex" && machineId === "m1") {
          return Promise.resolve(json({ models: [{ id: "gpt-5", name: "GPT-5" }] }));
        }
        if (runtime === "codex" && machineId === "m2") {
          m2Signal = call.signal;
          return new Promise<Response>((_resolve, reject) => {
            const onAbort = () => reject(new DOMException("aborted", "AbortError"));
            if (call.signal?.aborted) {
              onAbort();
              return;
            }
            call.signal?.addEventListener("abort", onAbort, { once: true });
          });
        }
        return Promise.resolve(json({ models: [{ id: `${runtime}-${machineId}`, name: `${runtime} ${machineId}` }] }));
      };

      await act(async () => { root.render(<ExecutionPoolsCard />); });
      await flush();

      const scopeSelect = Array.from(host.querySelectorAll("select")).find((s) =>
        Array.from(s.options).some((o) => o.value === "__all__"),
      ) as HTMLSelectElement;
      await act(async () => {
        scopeSelect.value = "__all__";
        scopeSelect.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await flush();

      const findFetchBtn = () =>
        Array.from(host.querySelectorAll("button")).find((b) =>
          b.textContent?.trim() === t("execution-pools.pool_fetch_models") ||
          b.textContent?.trim() === t("execution-pools.pool_fetching_models"),
        ) as HTMLButtonElement;

      await act(async () => { findFetchBtn().click(); });
      await flush();
      expect(queriedMachines).toEqual(["m1:codex", "m2:codex"]);
      expect(m2Signal?.aborted).toBe(false);

      // Switch the route's runtime from codex to claude while m2 is in flight.
      const runtimeSelect = Array.from(host.querySelectorAll("select")).find((s) =>
        s.value === "codex" && Array.from(s.options).some((o) => o.value === "claude"),
      ) as HTMLSelectElement;
      expect(runtimeSelect).toBeTruthy();
      await act(async () => {
        runtimeSelect.value = "claude";
        runtimeSelect.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await flush();

      expect(m2Signal?.aborted).toBe(true);
      expect(queriedMachines).toEqual(["m1:codex", "m2:codex"]);
      expect(host.textContent).not.toContain(t("execution-pools.pool_fetch_err_gateway", { detail: "" }).split(":")[0]);
      expect(findFetchBtn().disabled).toBe(false);

      // Re-fetching the same route now queries claude cleanly.
      await act(async () => { findFetchBtn().click(); });
      await flush();
      expect(queriedMachines).toContain("m1:claude");
      expect(host.textContent).toContain("claude-m1");
    } finally {
      storeMachines.value = [];
    }
  });

  it("aborts in-flight native discovery when draft closes via empty pool list and on unmount", async () => {
    storeMachines.value = [
      { id: "m1", name: "M1", online: true },
      { id: "m2", name: "M2", online: true },
      { id: "m3", name: "M3", online: true },
    ];
    try {
      const basePool = view.pools[0];
      const makePool = () => ({
        ...basePool,
        member_mode: "explicit" as const,
        machines: ["m1", "m2", "m3"],
        spec: { runtime: "codex", channel: "native:codex", model: "gpt-5" },
      });

      const startMultiMachineFetch = async () => {
        let m2Signal: AbortSignal | null | undefined;
        const queriedMachines: string[] = [];
        fetchOverride = (call) => {
          const match = call.url.match(/\/machines\/([^/]+)\/launchers\/([^/]+)\/models/);
          if (match) {
            const [, machineId] = match;
            queriedMachines.push(machineId);
            if (machineId === "m1") {
              return Promise.resolve(json({ models: [{ id: "gpt-5", name: "GPT-5" }] }));
            }
            if (machineId === "m2") {
              m2Signal = call.signal;
              return new Promise<Response>((_resolve, reject) => {
                const onAbort = () => reject(new DOMException("aborted", "AbortError"));
                if (call.signal?.aborted) {
                  onAbort();
                  return;
                }
                call.signal?.addEventListener("abort", onAbort, { once: true });
              });
            }
            return Promise.resolve(json({ models: [{ id: "m3-model", name: "M3 Model" }] }));
          }
          if (call.method === "DELETE" && call.url.includes("/execution/pools/")) {
            view = { ...view, revision: view.revision + 1, pools: [] };
            return Promise.resolve(json({ ok: true, revision: view.revision }));
          }
          return null;
        };

        view = { ...view, pools: [makePool()] };
        await act(async () => { root.render(<ExecutionPoolsCard />); });
        await flush();

        const scopeSelect = Array.from(host.querySelectorAll("select")).find((s) =>
          Array.from(s.options).some((o) => o.value === "__all__"),
        ) as HTMLSelectElement;
        await act(async () => {
          scopeSelect.value = "__all__";
          scopeSelect.dispatchEvent(new Event("change", { bubbles: true }));
        });
        await flush();

        const fetchBtn = Array.from(host.querySelectorAll("button")).find((b) =>
          b.textContent?.trim() === t("execution-pools.pool_fetch_models"),
        ) as HTMLButtonElement;
        await act(async () => { fetchBtn.click(); });
        await flush();

        expect(queriedMachines).toEqual(["m1", "m2"]);
        expect(m2Signal?.aborted).toBe(false);
        return { getSignal: () => m2Signal, queriedMachines };
      };

      // 1. Closing the draft by deleting the only pool (setDraft(null)).
      const first = await startMultiMachineFetch();
      const delBtn = Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.trim() === t("execution-pools.pool_delete"),
      ) as HTMLButtonElement;
      await act(async () => { delBtn.click(); });
      await flush();

      expect(first.getSignal()?.aborted).toBe(true);
      expect(first.queriedMachines).toEqual(["m1", "m2"]);
      expect(host.textContent).toContain(t("execution-pools.pools_empty"));

      // 2. Unmounting the card while multi-machine discovery is still in flight.
      act(() => root.unmount());
      root = createRoot(host);
      const second = await startMultiMachineFetch();
      await act(async () => { root.unmount(); });
      await flush();

      expect(second.getSignal()?.aborted).toBe(true);
      expect(second.queriedMachines).toEqual(["m1", "m2"]);
    } finally {
      storeMachines.value = [];
    }
  });

  it("ignores AbortError in handleFetchRouteModels without showing a gateway_error issue", async () => {
    fetchOverride = (call) => {
      if (call.url.includes("/models")) {
        return Promise.reject(new DOMException("aborted", "AbortError"));
      }
      return null;
    };

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const findFetchBtn = () =>
      Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.trim() === t("execution-pools.pool_fetch_models") ||
        b.textContent?.trim() === t("execution-pools.pool_fetching_models"),
      ) as HTMLButtonElement;

    await act(async () => { findFetchBtn().click(); });
    await flush();

    expect(findFetchBtn().disabled).toBe(false);
    expect(host.querySelector(".bg-red-tint.text-red")).toBeNull();
  });
});
