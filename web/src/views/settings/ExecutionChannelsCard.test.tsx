// @vitest-environment jsdom
// Settings › Models › Engines and Channels: the engines the hub declares and where they are ready; the managed channels
// listed without their secrets (only whether there are any), written with the catalog's revision and never with a
// secret that was not typed again, a 409 read as "changed elsewhere", deleted with the revision, the last ten points
// to go back to; and a launcher that is a channel's alias marked read-only, its refusal pointing to the channel.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { ChannelCatalogView, ExecutionCatalog } from "../../lib/execution";
import { EXTENSIONS_CHANGED } from "../../lib/extension-prompts";
import { LAUNCHER_HEALTH_STALE_MS } from "../../lib/machine-alerts";
import {
  chooseManager,
  MANAGER_HEADER,
  resetManagerChoice,
  setRosterDefault,
  settleRosterDefault,
} from "../../lib/manager-choice";
import type { Machine } from "../../lib/types";
import { ChannelAliasNote, ChannelAliasPill, launcherWriteFailed } from "./ChannelAliasNote";
import { ExecutionChannelsCard, openExecutionChannel } from "./ExecutionChannelsCard";
import { RuntimesCard } from "./RuntimesCard";

const toast = vi.hoisted(() => vi.fn());
const fakeStore = vi.hoisted(() => ({ loaded: false, machines: [] as Machine[] }));
const hubFeatures = vi.hoisted(() => [] as string[]);
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: fakeStore.loaded, machines: fakeStore.machines, features: hubFeatures }),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const points = Array.from({ length: 12 }, (_, i) => ({ revision: 12 - i, at: "2026-11-27T00:00:00Z", action: "save", channel: "gw", channels: ["gw"] }));
let view: ChannelCatalogView;
type Call = { url: string; method: string; body?: Record<string, unknown> };
let calls: Call[];
let writeStatus: number;
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  toast.mockClear();
  fakeStore.loaded = false;
  fakeStore.machines = [];
  hubFeatures.length = 0;
  calls = [];
  writeStatus = 200;
  view = {
    revision: 7,
    channels: [
      { name: "gw", display_name: "Team gateway", base_url: "https://gw.example", endpoints: [{ protocol: "anthropic_messages" }], has_key: true, has_headers: true, share: "all" },
      { name: "bare", base_url: "https://bare.example", endpoints: [{ protocol: "openai_responses" }], models: [{ canonical: "gpt-x" }], share: "none" },
    ],
    rollbacks: points,
  };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const call: Call = { url, method: init?.method ?? "GET", body: init?.body ? JSON.parse(String(init.body)) : undefined };
    calls.push(call);
    if (call.method === "GET" && url.endsWith("/execution/channels")) return json(view);
    if (call.method === "GET" && url.includes("/execution/health")) return json({ records: [] });
    if (writeStatus !== 200) return json({ error: "revision changed" }, writeStatus);
    return json({ ok: true, revision: 8 });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  resetManagerChoice();
  vi.unstubAllGlobals();
});

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const testId = <T extends Element = HTMLElement>(id: string) => document.querySelector<T>(`[data-testid="${id}"]`);
const click = async (el: HTMLElement | null) => {
  await act(async () => el!.click());
  await flush();
};
async function type(id: string, value: string) {
  await act(async () => {
    const el = testId<HTMLInputElement | HTMLTextAreaElement>(id)!;
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
}
const writes = () => calls.filter((c) => c.method !== "GET");
/** The editor's folded section titled `title`. */
const disclosure = (title: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("[data-channel-editor] button[aria-expanded]")].find((b) => b.textContent?.includes(title)) ?? null;
const selectValue = (id: string) => {
  const el = testId<HTMLElement>(id)!;
  return el instanceof HTMLSelectElement ? el.value : el.dataset.value ?? "";
};
async function choose(id: string, value: string, label?: string) {
  const el = testId<HTMLElement>(id)!;
  if (el instanceof HTMLSelectElement) {
    await act(async () => {
      el.value = value;
      el.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    return;
  }
  await click(el);
  const items = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
  const want = label ?? value;
  const item = items.find((b) => b.textContent?.trim() === want) ?? items.find((b) => b.textContent?.toLowerCase().includes(want.toLowerCase()));
  expect(item, `SettingsSelect option ${want} for ${id}`).toBeDefined();
  await click(item!);
}
async function card(catalog?: ExecutionCatalog | null) {
  await act(async () => root.render(<ExecutionChannelsCard catalog={catalog} />));
  await flush();
}

it("refreshes a saved channel and reloads authoritative models, with recoverable errors", async () => {
  await card();
  await click(testId("channel-refresh-gw"));
  expect(writes()).toEqual([expect.objectContaining({ method: "POST", body: { revision: 7 }, url: expect.stringMatching(/execution\/channels\/gw\/refresh-models$/) })]);
  expect(calls.filter((c) => c.method === "GET" && c.url.endsWith("/execution/channels"))).toHaveLength(2);
  writeStatus = 500;
  await click(testId("channel-refresh-gw"));
  expect(toast).toHaveBeenLastCalledWith(expect.any(String), "error");
  expect(testId<HTMLButtonElement>("channel-refresh-gw")!.disabled).toBe(false);
});

it("says how many models a refresh left out over the limit, and points to the filter", async () => {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, method: init?.method ?? "GET", body: init?.body ? JSON.parse(String(init.body)) : undefined });
    if (url.endsWith("/refresh-models")) return json({ ok: true, revision: 8, discovery: { listed: 264, kept: 256, over_limit: 8, limit: 256 } });
    if (url.includes("/execution/health")) return json({ records: [] });
    return json(view);
  }));
  await card();
  await click(testId("channel-refresh-gw"));
  expect(toast).toHaveBeenLastCalledWith(t("execution.models_refreshed_over_limit", { kept: 256, listed: 264, left: 8, limit: 256 }), "info");
  expect(toast.mock.lastCall![0]).toContain("264");
});

it("shows the last refresh's cut on the row and says a filtered refresh in a sentence", async () => {
  view.channels[0].model_policy = { mode: "passthrough", discover: { path: "/v1/models" }, last_discovery: { listed: 264, kept: 256, over_limit: 8, limit: 256 } };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, method: init?.method ?? "GET" });
    if (url.endsWith("/refresh-models")) return json({ ok: true, revision: 8, discovery: { listed: 264, kept: 200, filtered: 64, limit: 256 } });
    if (url.includes("/execution/health")) return json({ records: [] });
    return json(view);
  }));
  await card();
  expect(testId("channel-over-limit-gw")!.textContent).toContain("256");
  expect(testId("channel-over-limit-bare")).toBeNull();
  await click(testId("channel-refresh-gw"));
  expect(toast).toHaveBeenLastCalledWith(t("execution.models_refreshed_filtered", { kept: 200, skipped: 64 }), "ok");
});

describe("Channels", () => {
  it("lists the channels with only whether a key and headers are kept, and ten points to go back to", async () => {
    await card();
    const gw = document.querySelector('[data-channel="gw"]')!;
    expect(gw.textContent).toContain("Team gateway");
    expect(gw.textContent).toContain(t("execution.key_saved"));
    expect(gw.textContent).toContain(t("execution.headers_saved"));
    expect(gw.textContent).not.toContain("gw-claude");
    expect(document.querySelector('[data-channel="bare"]')!.textContent).toContain(t("execution.key_none"));
    expect(document.querySelectorAll("[data-rollback]")).toHaveLength(10);
    expect(document.body.textContent).toContain(t("execution.channels_footer"));
  });

  it("saves with the catalog's revision, keeping the secrets it was not given again", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    expect(document.body.textContent).toContain(t("execution.channels_live_note"));
    const key = testId<HTMLInputElement>("channel-key")!;
    expect(key.type).toBe("password");
    expect(key.value).toBe("");
    expect(key.placeholder).toBe(t("execution.secret_kept"));
    expect(testId<HTMLInputElement>("channel-name")!.disabled).toBe(true);
    await type("channel-base-url", "https://gw2.example");
    await click(testId("channel-save"));
    const [put] = writes();
    expect(put.method).toBe("PUT");
    expect(put.url).toMatch(/\/api\/v1\/execution\/channels\/gw$/);
    expect(put.body).toMatchObject({ name: "gw", base_url: "https://gw2.example", revision: 7 });
    for (const k of ["api_key", "headers", "has_key", "has_headers"]) expect(put.body).not.toHaveProperty(k);
    expect(toast).toHaveBeenCalledWith(t("execution.channel_saved", { channel: "gw" }), "ok");
    expect(document.querySelector("[data-channel-editor]")).toBeNull();
  });

  it("sends an unchanged masked proxy for old hubs and explicit edits with changed=true", async () => {
    view.channels[0].proxy = "http://proxy.example:8080";
    view.channels[0].proxy_masked = true;
    hubFeatures.push("channel_proxy_preserve_v1");
    await card();
    await click(testId("channel-edit-gw"));
    expect(testId<HTMLInputElement>("channel-proxy")?.value).toBe("http://proxy.example:8080");

    await type("channel-display", "Renamed gateway");
    await click(testId("channel-save"));
    expect(writes().at(-1)?.body).toMatchObject({ proxy: "http://proxy.example:8080", proxy_changed: false });

    await card();
    await click(testId("channel-edit-gw"));
    await type("channel-proxy", "");
    await click(testId("channel-save"));
    expect(writes().at(-1)?.body).toMatchObject({ proxy: "", proxy_changed: true });

    await card();
    await click(testId("channel-edit-gw"));
    await type("channel-proxy", "http://new-proxy.example:8080");
    await click(testId("channel-save"));
    expect(writes().at(-1)?.body).toMatchObject({ proxy: "http://new-proxy.example:8080", proxy_changed: true });
  });

  it("blocks unrelated proxy saves on an old manager even before it can return a mask marker", async () => {
    view.channels[0].proxy = "http://proxy.example:8080";
    // An older manager has neither proxy_masked nor the capability. The unchanged proxy may be its only visible
    // host-only representation, so the Web's N-1 guard must fail closed without waiting for the new marker.
    view.channels[0].proxy_masked = undefined;
    await card();
    await click(testId("channel-edit-gw"));
    await type("channel-display", "Renamed gateway");
    await click(testId("channel-save"));
    expect(writes().filter((c) => c.method === "PUT")).toHaveLength(0);
    expect(document.body.textContent).toContain(t("execution.channel_proxy_upgrade_required"));
  });

  it("opts into hourly refresh alongside filters and allows switching back to manual", async () => {
    await card();
    for (const mode of ["hourly", "manual"] as const) {
      await click(testId("channel-edit-gw"));
      await click(disclosure(t("execution.discovery_rules")));
      expect(selectValue("channel-discovery-refresh")).toBe(mode === "hourly" ? "manual" : "hourly");
      await choose("channel-discovery-refresh", mode, t(`execution.discovery_${mode}`));
      expect(document.body.textContent?.includes(t("execution.discovery_hourly_note"))).toBe(mode === "hourly");
      await type("channel-discovery-include", "vendor/*");
      const policy = { mode: "passthrough" as const, discover: { path: "/v1/models", refresh: mode, include: ["vendor/*"] } };
      view.channels[0].model_policy = policy;
      await click(testId("channel-save"));
      expect(writes().at(-1)?.body?.model_policy).toEqual(policy);
    }
  });

  it("saves which models a refresh keeps and the levels for unknown models, and leaves an untouched channel's discovery alone", async () => {
    view.channels[0].model_policy = { mode: "passthrough", discover: { path: "/v1/models", refresh: "save" } };
    await card();
    await click(testId("channel-edit-gw"));
    await click(testId("channel-save"));
    expect(writes()[0].body!.model_policy).toEqual({ mode: "passthrough", discover: { path: "/v1/models", refresh: "save" } });
    calls = [];
    await click(testId("channel-edit-gw"));
    await click(disclosure(t("execution.discovery_rules")));
    await type("channel-discovery-include", "vendor/*\n\n vendor/* ");
    await type("channel-discovery-exclude", "*-region, *-preview");
    await click(testId("channel-default-effort-high"));
    await click(testId("channel-default-effort-low"));
    await choose("channel-default-effort", "high");
    await click(testId("channel-save"));
    expect(writes()[0].body!.model_policy).toEqual({ mode: "passthrough", discover: { path: "/v1/models", refresh: "save",
      include: ["vendor/*"], exclude: ["*-region", "*-preview"], efforts: ["low", "high"], default_effort: "high" } });
  });

  it("sends a typed key once, and checks a new channel before writing", async () => {
    await card();
    await click(testId("channel-add"));
    expect(document.querySelectorAll("[data-channel-editor] select")).toHaveLength(0);
    // Computer scope defaults to all computers and stays folded for a new channel.
    expect(disclosure(t("execution.channel_scope"))?.getAttribute("aria-expanded")).toBe("false");
    await click(testId("channel-save"));
    expect(document.querySelector('[data-channel-editor] [role="alert"]')?.textContent).toBe(t("execution.err_name"));
    expect(writes()).toEqual([]);
    await type("channel-name", "new-gw");
    await type("channel-base-url", "https://new.example");
    await type("endpoint-base-url-anthropic_messages", "https://new.example/anthropic");
    await type("channel-key", "sk-example");
    await click(testId("channel-save"));
    const body = writes()[0].body!;
    expect(body).toMatchObject({ name: "new-gw", api_key: "sk-example", share: "all", endpoints: [{ protocol: "anthropic_messages", base_url: "https://new.example/anthropic" }],
      model_policy: { mode: "passthrough" }, revision: 7 });
    expect(body).not.toHaveProperty("bindings");
    expect(body).not.toHaveProperty("aliases");
  });

  it("sends server-accepted auth values ('api_key' for x-api-key, 'bearer' for Bearer) instead of 'x-api-key'", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    await choose("channel-auth", "api_key", "x-api-key");
    expect(selectValue("channel-auth")).toBe("api_key");
    await click(testId("channel-save"));
    expect(writes().at(-1)?.body?.auth).toBe("api_key");

    await click(testId("channel-edit-gw"));
    await choose("channel-auth", "bearer", "Bearer");
    expect(selectValue("channel-auth")).toBe("bearer");
    await click(testId("channel-save"));
    expect(writes().at(-1)?.body?.auth).toBe("bearer");
  });

  it("folds computer scope for default all-computer channels and auto-expands for custom selected/none isolation", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    expect(disclosure(t("execution.channel_scope"))?.getAttribute("aria-expanded")).toBe("false");
    await click(testId("channel-edit-bare"));
    expect(disclosure(t("execution.channel_scope"))?.getAttribute("aria-expanded")).toBe("true");
    expect(selectValue("channel-scope")).toBe("none");
  });

  it.each(["save", "hourly"] as const)("allows the first discovery to populate a fixed channel on %s", async (refresh) => {
    await card();
    await click(testId("channel-add"));
    await type("channel-name", "fixed-gw");
    await type("channel-base-url", "https://fixed.example");
    await choose("channel-model-policy", "fixed", t("execution.model_policy_fixed"));
    await click(disclosure(t("execution.discovery_rules")));
    await choose("channel-discovery-refresh", refresh, t(`execution.discovery_${refresh}`));
    await click(testId("channel-save"));
    expect(writes()[0]?.body?.model_policy).toEqual({ mode: "fixed", discover: { path: "/v1/models", refresh } });
  });

  it("refuses an empty fixed channel with manual refresh", async () => {
    await card();
    await click(testId("channel-add"));
    await type("channel-name", "fixed-gw");
    await type("channel-base-url", "https://fixed.example");
    await choose("channel-model-policy", "fixed", t("execution.model_policy_fixed"));
    await click(testId("channel-save"));
    expect(document.querySelector('[data-channel-editor] [role="alert"]')?.textContent).toBe(t("execution.err_fixed_needs_models"));
    expect(writes()).toEqual([]);
  });

  it("says another change came first (409) and reads the catalog again", async () => {
    await card();
    const reads = calls.length;
    await click(testId("channel-edit-bare"));
    writeStatus = 409;
    await click(testId("channel-save"));
    expect(document.querySelector('[data-channel-editor] [role="alert"]')?.textContent).toBe(t("execution.conflict"));
    expect(testId<HTMLButtonElement>("channel-save")!.disabled).toBe(true);
    expect(calls.slice(reads).filter((c) => c.method === "GET" && c.url.endsWith("/execution/channels"))).toHaveLength(1);
  });

  it("deletes with the revision after a confirm, and goes back to a point or undoes the last change", async () => {
    await card();
    await click(testId("channel-delete-bare"));
    expect(writes()).toEqual([]);
    await click(testId("channel-delete-confirm-bare"));
    expect(writes()[0].method).toBe("DELETE");
    expect(writes()[0].url).toMatch(/\/execution\/channels\/bare\?revision=7$/);
    await click(testId("channel-rollback-11"));
    await click(testId("channel-undo"));
    expect(writes().slice(1).map((c) => [c.url.replace(/^.*\/api\/v1/, ""), c.body])).toEqual([
      ["/execution/channels/rollback", { revision: 11 }],
      ["/execution/channels/rollback", {}],
    ]);
    expect(toast).toHaveBeenCalledWith(t("execution.rolled_back"), "ok");
    writeStatus = 409;
    await click(testId("channel-undo"));
    expect(toast).toHaveBeenCalledWith(t("execution.conflict"), "error");
  });

  it("renders per-computer green/gray/red health pills on managed and native channels", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/execution/channels")) return json(view);
      if (url.includes("/execution/health")) {
        return json({
          records: [
            { machine: "m1", launcher: "gw", channel: "gw", channel_kind: "managed", state: "ok" },
            { machine: "m2", launcher: "gw", channel: "gw", channel_kind: "managed", state: "failing", kind: "auth", error: "401 invalid key" },
            { machine: "m1", launcher: "claude", channel: "native:claude", channel_kind: "native", state: "ok" },
            { machine: "m2", launcher: "claude", channel: "native:claude", channel_kind: "native", state: "not_logged_in", kind: "not_logged_in" },
          ],
        });
      }
      return json({ ok: true });
    }));
    await card();
    const gwHealth = testId("channel-health-gw")!;
    expect(gwHealth.querySelector('[data-machine-health="m1"]')?.getAttribute("data-state")).toBe("ok");
    expect(gwHealth.querySelector('[data-machine-health="m1"]')?.textContent).toContain(t("execution.health_ok"));
    expect(gwHealth.querySelector('[data-machine-health="m2"]')?.getAttribute("data-state")).toBe("failing");
    expect(gwHealth.querySelector('[data-machine-health="m2"]')?.textContent).toContain(t("execution.health_failing"));

    const nativeSection = document.querySelector('[data-native-channel="native:claude"]')!;
    expect(nativeSection.querySelector('[data-machine-health="m2"]')?.getAttribute("data-state")).toBe("not_logged_in");
    expect(nativeSection.querySelector('[data-machine-health="m2"]')?.textContent).toContain(t("execution.health_not_logged_in"));
    expect(nativeSection.textContent).toContain(t("execution.not_logged_in_managed_hint"));
  });

  it("filters unpaired machines, stale failures, and unexposed native residuals while keeping paired offline machines and active limits", async () => {
    const now = Date.now();
    const freshAt = new Date(now - 10 * 60_000).toISOString();
    const staleAt = new Date(now - LAUNCHER_HEALTH_STALE_MS - 30 * 60_000).toISOString();
    const futureReset = new Date(now + 12 * 3600_000).toISOString();

    fakeStore.loaded = true;
    fakeStore.machines = [
      { id: "win-box", name: "Windows PC", online: true },
      { id: "offline-mac", name: "Offline Mac", online: false },
    ];
    const catalog: ExecutionCatalog = {
      runtimes: [],
      channels: [],
      machines: [
        { machine: "win-box", name: "Windows PC", online: true, known: true, runtimes: ["codex", "agy"], channels: ["native:codex", "native:agy", "gw"] },
        { machine: "offline-mac", name: "Offline Mac", online: false, known: true, runtimes: ["claude"], channels: ["native:claude", "gw"] },
      ],
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/execution/channels")) return json(view);
      if (url.includes("/execution/health")) {
        return json({
          records: [
            // Unpaired/removed machine -> must be hidden everywhere.
            { machine: "removed-runner", launcher: "claude", channel: "native:claude", channel_kind: "native", state: "failing", kind: "other", error: "old error", checked_at: freshAt },
            { machine: "removed-runner", launcher: "gw", channel: "gw", channel_kind: "managed", state: "failing", kind: "auth", error: "401", checked_at: freshAt },
            // Stale (>6h) failure on paired machine -> hidden, not shown red.
            { machine: "win-box", launcher: "gw", channel: "gw", channel_kind: "managed", state: "failing", kind: "timeout", error: "timed out long ago", checked_at: staleAt },
            // Unexposed native:claude residual (not_in_terminal) on online Windows host -> hidden.
            { machine: "win-box", launcher: "claude", channel: "native:claude", channel_kind: "native", state: "blocked", kind: "not_in_terminal", error: "bash: claude: command not found", checked_at: freshAt },
            // Paired offline machine keeps neutral not_logged_in even when checked_at is old.
            { machine: "offline-mac", launcher: "claude", channel: "native:claude", channel_kind: "native", state: "not_logged_in", kind: "not_logged_in", checked_at: staleAt },
            // Active usage limit past 6h with future resets_at stays visible.
            { machine: "win-box", launcher: "codex", channel: "native:codex", channel_kind: "native", state: "failing", kind: "usage_limit", error: "usage limit reached", checked_at: staleAt, resets_at: futureReset },
            // Active AGY model quota past 6h stays visible as a model limit, not a whole-channel error.
            { machine: "win-box", launcher: "agy", channel: "native:agy", channel_kind: "native", agent: "agy", state: "failing", kind: "usage_limit", error: "Third-party quota reached. Please switch to Gemini models.", checked_at: staleAt, fails: 221, limit_models: ["model:claude-opus-5-5-high"], limit_resets: { "model:claude-opus-5-5-high": futureReset } },
          ],
        });
      }
      return json({ ok: true });
    }));

    await card(catalog);

    // Managed channel gw has neither removed-runner nor stale win-box pills.
    expect(testId("channel-health-gw")).toBeNull();

    // native:claude keeps paired offline-mac (not_logged_in) and hides both removed-runner and win-box's unexposed residual.
    const claudeSection = document.querySelector('[data-native-channel="native:claude"]')!;
    expect(claudeSection.querySelector('[data-machine-health="offline-mac"]')?.getAttribute("data-state")).toBe("not_logged_in");
    expect(claudeSection.querySelector('[data-machine-health="removed-runner"]')).toBeNull();
    expect(claudeSection.querySelector('[data-machine-health="win-box"]')).toBeNull();
    expect(claudeSection.textContent).not.toContain("command not found");

    // Active usage_limit (future resets_at) and active AGY quota remain visible.
    const codexSection = document.querySelector('[data-native-channel="native:codex"]')!;
    expect(codexSection.querySelector('[data-machine-health="win-box"]')?.getAttribute("data-state")).toBe("failing");
    const agySection = document.querySelector('[data-native-channel="native:agy"]')!;
    const agyPill = agySection.querySelector('[data-machine-health="win-box"]')!;
    expect(agyPill.getAttribute("data-state")).toBe("failing");
    expect(agyPill.textContent).toContain(t("execution.health_model_limited"));
    expect(agyPill.textContent).not.toContain(t("execution.health_failing"));
    expect(agySection.querySelector('[data-testid="model-quota-note"]')?.textContent).toContain("Third-party quota reached");
    expect(agySection.querySelector(".text-red")).toBeNull();
  });

  it("is not there on a hub without channels", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "not found" }, 404)));
    await card();
    expect(host.textContent).toBe("");
  });

  it("shows live extension source, degraded cached-config notice with actions, and detached state", async () => {
    view = {
      revision: 9,
      channels: [
        {
          name: "live-gw",
          display_name: "Live Gateway",
          base_url: "https://live.example",
          endpoints: [{ protocol: "anthropic_messages", api: true }, { protocol: "gemini_native" }],
          has_key: true,
          share: "all",
          extension_source: {
            extension_id: "example-gw",
            contribution_id: "main",
            mode: "live",
            snapshot_version: "2.12.0",
            health_state: "live",
          },
        },
        {
          name: "degraded-gw",
          display_name: "Degraded Gateway",
          base_url: "https://cached.example",
          endpoints: [{ protocol: "anthropic_messages", api: true }],
          has_key: true,
          share: "all",
          extension_source: {
            extension_id: "example-gw",
            contribution_id: "backup",
            mode: "live",
            snapshot_version: "2.12.0",
            health_state: "cached_degraded",
            degraded_reason: "extension_crashed",
            last_error: "exit status 1",
          },
        },
        {
          name: "manual-gw",
          display_name: "Manual Gateway",
          base_url: "https://manual.example",
          endpoints: [{ protocol: "openai_responses" }],
          has_key: true,
          share: "all",
          extension_source: {
            extension_id: "example-gw",
            contribution_id: "old",
            mode: "detached",
          },
        },
      ],
      rollbacks: [],
    };
    await card();
    const liveRow = document.querySelector('[data-channel="live-gw"]')!;
    expect(liveRow.textContent).toContain(t("execution.ext_live_badge", { extension: "example-gw" }));
    expect(liveRow.textContent).toContain("v2.12.0");

    const degradedRow = document.querySelector('[data-channel="degraded-gw"]')!;
    expect(degradedRow.textContent).toContain(t("execution.ext_degraded_badge"));
    expect(degradedRow.textContent).toContain(t("execution.ext_reason_crashed"));
    expect(degradedRow.textContent).toContain("exit status 1");
    expect(document.querySelector('[data-channel="manual-gw"]')!.textContent).toContain(t("execution.ext_detached_badge"));

    await click(testId("channel-ext-sync-degraded-gw"));
    await click(testId("channel-ext-detach-degraded-gw"));
    expect(writes().map((c) => [c.method, c.url.replace(/^.*\/api\/v1/, ""), c.body])).toEqual([
      ["POST", "/execution/channels/degraded-gw/sync-extension", { revision: 9 }],
      ["POST", "/execution/channels/degraded-gw/detach-extension", { revision: 9 }],
    ]);

    // Verify zh-Hans displays exact required degraded notice copy.
    await initI18n("zh-Hans");
    await card();
    const zhDegraded = document.querySelector('[data-channel="degraded-gw"]')!;
    expect(zhDegraded.textContent).toContain("使用缓存配置（扩展不可用）");
    expect(zhDegraded.textContent).toContain("重试同步");
    expect(zhDegraded.textContent).toContain("转为手动托管");
  });
});

describe("a launcher that is a channel's alias", () => {
  it("is marked read-only and opens the channel's editor", async () => {
    const onLeave = vi.fn();
    await act(async () => root.render(
      <>
        <ChannelAliasPill channel="gw" />
        <ChannelAliasNote channel="gw" onLeave={onLeave} />
        <ExecutionChannelsCard />
      </>,
    ));
    await flush();
    expect(document.querySelector('[data-channel-alias="gw"]')?.textContent).toBe(t("execution.alias_readonly", { channel: "gw" }));
    expect(document.querySelector('[role="note"]')?.textContent).toContain(t("execution.alias_readonly_detail", { channel: "gw" }));
    await click(testId("alias-edit-in-channels"));
    expect(onLeave).toHaveBeenCalled();
    expect(testId<HTMLInputElement>("channel-name")?.value).toBe("gw");
  });

  it("answers the hub's refusal with the way to the channel", () => {
    launcherWriteFailed(new ApiError(400, "alias is read-only", { error: "alias is read-only", code: "err_alias_read_only" }), "gw");
    expect(toast).toHaveBeenLastCalledWith(expect.any(String), "error", { label: t("execution.alias_edit_in_channels"), run: expect.any(Function) });
    launcherWriteFailed(new Error("boom"));
    expect(toast).toHaveBeenLastCalledWith(expect.any(String), "error");
  });
});

describe("Engines", () => {
  it("lists each engine, what it speaks, and where it is ready", async () => {
    const catalog: ExecutionCatalog = {
      runtimes: [{ runtime: "codex", protocols: ["openai_responses"], efforts: ["low", "high"] }, { runtime: "pi", protocols: [] }],
      channels: [],
      machines: [
        { machine: "m1", name: "Mac", online: true, known: true, runtimes: ["codex"] },
        { machine: "m2", name: "Linux box", online: false, known: true, runtimes: ["codex"] },
      ],
    };
    await act(async () => root.render(<RuntimesCard catalog={catalog} />));
    const codex = document.querySelector('[data-runtime="codex"]')!;
    expect(codex.textContent).toContain("Codex");
    expect(codex.textContent).toContain("OpenAI Responses");
    expect(codex.textContent).toContain(t("execution.runtime_ready", { online: 1, total: 2 }));
    expect(codex.textContent).toContain(t("execution.machine_offline", { machine: "Linux box" }));
    expect(document.querySelector('[data-runtime="pi"]')!.textContent).toContain(t("execution.runtime_nowhere"));
    await act(async () => root.render(<RuntimesCard catalog={null} />));
    expect(host.textContent).toBe("");
  });
});

describe("the channel editor's models and Claude Code settings", () => {
  const claudeSlot = { runtime: "claude", alias: "gw-claude", model: "claude-opus-5-5", compact_window: 150000, opus_model: "claude-opus-5-5" };
  beforeEach(() => {
    view.channels[0].models = [
      { canonical: "claude-opus-5-5", context_window: 200000, efforts: ["low", "high"], default_effort: "high" },
      { canonical: "claude-haiku-5-5" },
    ];
    view.channels[0].removed_models = [{ canonical: "claude-old-4" }];
    view.channels[0].runtime_settings = [claudeSlot, { runtime: "omp", alias: "gw-omp" }];
  });

  it("leaves models and runtime settings it did not change exactly as the hub sent them", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    await click(testId("channel-save"));
    const body = writes()[0].body!;
    expect(body.models).toEqual(view.channels[0].models);
    expect(body).not.toHaveProperty("runtime_settings");
    expect(body).not.toHaveProperty("removed_models");
  });

  it("edits a model's context window and levels, adds and removes models, and offers a removed one back", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    await click(disclosure(t("execution.channel_models")));
    expect(document.querySelectorAll("[data-channel-model]")).toHaveLength(2);
    await click(document.querySelector<HTMLButtonElement>('[data-channel-model="claude-opus-5-5"] button[aria-label]'));
    await type("channel-model-context-claude-opus-5-5", "1,000,000");
    await click(testId("channel-model-level-claude-opus-5-5-medium"));
    await click(testId("channel-model-level-claude-opus-5-5-high"));
    expect(selectValue("channel-model-default-level-claude-opus-5-5")).toBe("");
    await choose("channel-model-default-level-claude-opus-5-5", "medium");
    await click(testId("channel-model-on-claude-haiku-5-5"));
    await type("channel-model-add", "bad id");
    expect(testId<HTMLButtonElement>("channel-model-add-button")!.disabled).toBe(true);
    expect(document.querySelector('[data-channel-editor] [role="alert"]')).not.toBeNull();
    await type("channel-model-add", "vendor/house-1");
    await click(testId("channel-model-add-button"));
    await click(testId("channel-model-offer-claude-old-4"));
    await click(testId("channel-save"));
    expect(writes()[0].body!.models).toEqual([
      { canonical: "claude-opus-5-5", context_window: 1000000, efforts: ["low", "medium"], default_effort: "medium" },
      { canonical: "vendor/house-1" },
      { canonical: "claude-old-4" },
    ]);
  });

  it("sends only the Claude Code fields that changed, clears one on purpose, and makes a model the default", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    await click(disclosure(t("execution.channel_claude_code")));
    expect(document.querySelector('[data-channel-claude-code="gw-claude"]')).not.toBeNull();
    expect(testId<HTMLInputElement>("channel-claude-compact_window")!.value).toBe("150000");
    await type("channel-claude-sonnet_model", "claude-sonnet-5-5");
    await type("channel-claude-compact_window", "");
    await choose("channel-claude-effort", "high");
    await click(testId("channel-claude-subagent_force"));
    await type("channel-claude-args", "--verbose  --debug");
    await click(disclosure(t("execution.channel_models")));
    await click(document.querySelector<HTMLButtonElement>('[data-channel-model="claude-haiku-5-5"] button[aria-label]'));
    await click(testId("channel-model-make-default-claude-haiku-5-5"));
    await click(testId("channel-save"));
    expect(writes()[0].body!.runtime_settings).toEqual([{ runtime: "claude", model: "claude-haiku-5-5", effort: "high", sonnet_model: "claude-sonnet-5-5",
      compact_window: 0, subagent_force: true, args: ["--verbose", "--debug"] }]);
  });

  it("refuses a window or argument it would only send back refused, before writing", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    await click(disclosure(t("execution.channel_claude_code")));
    await type("channel-claude-max_context", "12k");
    await click(testId("channel-save"));
    expect(writes()).toEqual([]);
    expect(document.body.textContent).toContain(t("execution.err_runtime_window"));
    await type("channel-claude-max_context", "");
    await type("channel-claude-args", "verbose");
    await click(testId("channel-save"));
    expect(writes()).toEqual([]);
    expect(document.body.textContent).toContain(t("execution.err_runtime_args"));
  });

  it("shows Claude Code settings only on a channel Claude Code runs on", async () => {
    await card();
    await click(testId("channel-edit-bare")); // Responses only: the hub lists no Claude Code slot
    expect(disclosure(t("execution.channel_claude_code"))).toBeNull();
    expect(disclosure(t("execution.channel_models"))).not.toBeNull();
  });

  it("hides Claude Code settings once the draft no longer serves Messages", async () => {
    await card();
    await click(testId("channel-edit-gw"));
    expect(disclosure(t("execution.channel_claude_code"))).not.toBeNull();
    await click(testId("channel-endpoint-anthropic_messages"));
    expect(disclosure(t("execution.channel_claude_code"))).toBeNull();
  });
});

describe("extension detail jumps", () => {
  const extChannelsView = (overrides?: Partial<ChannelCatalogView>): ChannelCatalogView => ({
    revision: 12,
    channels: [
      {
        name: "live-gw",
        display_name: "Live Gateway",
        base_url: "https://live.example",
        endpoints: [{ protocol: "anthropic_messages", api: true }],
        has_key: true,
        share: "all",
        extension_source: {
          extension_id: "example-gw",
          contribution_id: "main",
          mode: "live",
          snapshot_version: "2.12.0",
          health_state: "live",
        },
      },
      {
        name: "degraded-setup-gw",
        display_name: "Setup Needed Gateway",
        base_url: "https://setup.example",
        endpoints: [{ protocol: "anthropic_messages", api: true }],
        has_key: true,
        share: "all",
        extension_source: {
          extension_id: "example-gw",
          contribution_id: "setup",
          mode: "live",
          snapshot_version: "2.12.0",
          health_state: "cached_degraded",
          degraded_reason: "unconfigured",
        },
      },
      {
        name: "degraded-disabled-gw",
        display_name: "Disabled Ext Gateway",
        base_url: "https://disabled.example",
        endpoints: [{ protocol: "anthropic_messages", api: true }],
        has_key: true,
        share: "all",
        extension_source: {
          extension_id: "example-gw",
          contribution_id: "disabled",
          mode: "live",
          snapshot_version: "2.12.0",
          health_state: "cached_degraded",
          degraded_reason: "extension_disabled",
        },
      },
      {
        name: "detached-gw",
        display_name: "Detached Gateway",
        base_url: "https://detached.example",
        endpoints: [{ protocol: "openai_responses" }],
        has_key: true,
        share: "all",
        extension_source: {
          extension_id: "example-gw",
          contribution_id: "old",
          mode: "detached",
        },
      },
    ],
    rollbacks: [],
    ...overrides,
  });

  it("isolates same extension ID across two managers and routes each click to its own host five-section detail page", async () => {
    const extRequests: Array<{ url: string; manager: string | null }> = [];
    const extByManager: Record<string, Array<{ id: string; manager: string; enabled: boolean; status: string }>> = {
      "mgr-a": [{ id: "example-gw", manager: "mgr-a", enabled: true, status: "running" }],
      "mgr-b": [{ id: "example-gw", manager: "mgr-b", enabled: true, status: "running" }],
    };
    view = extChannelsView();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.endsWith("/execution/channels")) return json(view);
      if (url.includes("/execution/health")) return json({ records: [] });
      if (url.endsWith("/extensions") || url.endsWith("/plugins")) {
        extRequests.push({ url, manager: mgr });
        return json({ extensions: extByManager[mgr ?? ""] ?? [] });
      }
      return json({});
    }));

    const onOpenIntegration = vi.fn();
    await act(async () => root.render(<ExecutionChannelsCard manager="mgr-a" onOpenIntegration={onOpenIntegration} />));
    await flush();

    // Live and unconfigured-degraded channels expose the jump; disabled-degraded and detached channels do not.
    const liveJumpA = testId<HTMLButtonElement>("channel-ext-open-live-gw");
    expect(liveJumpA).not.toBeNull();
    expect(liveJumpA?.getAttribute("data-extension-jump-manager")).toBe("mgr-a");
    expect(liveJumpA?.textContent).toContain(t("execution.ext_manage_in_extension"));
    expect(testId("channel-ext-open-degraded-setup-gw")).not.toBeNull();
    expect(testId("channel-ext-open-degraded-disabled-gw")).toBeNull();
    expect(testId("channel-ext-open-detached-gw")).toBeNull();

    await click(liveJumpA);
    expect(onOpenIntegration).toHaveBeenLastCalledWith({
      scope: { kind: "owned", manager: "mgr-a" },
      view: { kind: "extension", id: "example-gw" },
      filter: "all",
    });

    // Switching owning manager to mgr-b routes strictly to mgr-b without leaking mgr-a.
    await act(async () => root.render(<ExecutionChannelsCard manager="mgr-b" onOpenIntegration={onOpenIntegration} />));
    await flush();

    const liveJumpB = testId<HTMLButtonElement>("channel-ext-open-live-gw");
    expect(liveJumpB?.getAttribute("data-extension-jump-manager")).toBe("mgr-b");
    await click(liveJumpB);
    expect(onOpenIntegration).toHaveBeenLastCalledWith({
      scope: { kind: "owned", manager: "mgr-b" },
      view: { kind: "extension", id: "example-gw" },
      filter: "all",
    });
    expect(extRequests.map((r) => r.manager)).toEqual(["mgr-a", "mgr-b"]);
  });

  it("retracts extension jump automatically when disabled, uninstalled, or when extensions catalog is unavailable", async () => {
    let extRows: Array<{ id: string; manager: string; enabled: boolean; status: string }> = [
      { id: "example-gw", manager: "mgr-a", enabled: true, status: "running" },
    ];
    let extStatus = 200;
    view = extChannelsView();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/execution/channels")) return json(view);
      if (url.includes("/execution/health")) return json({ records: [] });
      if (url.endsWith("/extensions") || url.endsWith("/plugins")) {
        return extStatus === 200 ? json({ extensions: extRows }) : json({ error: "not found" }, extStatus);
      }
      return json({});
    }));

    const onOpenIntegration = vi.fn();
    await act(async () => root.render(<ExecutionChannelsCard manager="mgr-a" onOpenIntegration={onOpenIntegration} />));
    await flush();
    expect(testId("channel-ext-open-live-gw")).not.toBeNull();

    // Disable extension -> jump retracts, channel row and metadata remain intact
    extRows = [{ id: "example-gw", manager: "mgr-a", enabled: false, status: "disabled" }];
    await act(async () => {
      window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
    });
    await flush();
    expect(testId("channel-ext-open-live-gw")).toBeNull();
    expect(testId("channel-ext-open-degraded-setup-gw")).toBeNull();
    expect(document.querySelector('[data-channel="live-gw"]')?.textContent).toContain("Live Gateway");

    // Remove extension -> still retracted
    extRows = [];
    await act(async () => {
      window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
    });
    await flush();
    expect(testId("channel-ext-open-live-gw")).toBeNull();
    expect(document.querySelector('[data-channel="live-gw"]')).not.toBeNull();

    // Older hub returning 404 -> degrades cleanly with no crash or dead button
    extStatus = 404;
    await act(async () => {
      window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
    });
    await flush();
    expect(testId("channel-ext-open-live-gw")).toBeNull();
    expect(document.querySelector('[data-channel="live-gw"]')).not.toBeNull();
  });

  it("waits for the roster default on cold default channel links instead of querying placeholder assistant", async () => {
    resetManagerChoice();
    const extRequests: Array<string | null> = [];
    const extByManager: Record<string, Array<{ id: string; manager: string; enabled: boolean; status: string }>> = {
      assistant: [{ id: "example-gw", manager: "assistant", enabled: true, status: "running" }],
      "mgr-b": [{ id: "example-gw", manager: "mgr-b", enabled: true, status: "running" }],
    };
    view = extChannelsView();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.endsWith("/execution/channels")) return json(view);
      if (url.includes("/execution/health")) return json({ records: [] });
      if (url.endsWith("/extensions") || url.endsWith("/plugins")) {
        extRequests.push(mgr);
        return json({ extensions: extByManager[mgr ?? ""] ?? [] });
      }
      return json({});
    }));

    const onOpenIntegration = vi.fn();
    await act(async () => root.render(<ExecutionChannelsCard onOpenIntegration={onOpenIntegration} />));
    await flush();

    // Channels render immediately, but no extension catalog request or jump button fires while /managers is unsettled.
    expect(document.querySelector('[data-channel="live-gw"]')).not.toBeNull();
    expect(extRequests).toEqual([]);
    expect(testId("channel-ext-open-live-gw")).toBeNull();

    // Once the roster settles to another online manager, only that real default is queried and targeted.
    await act(async () => setRosterDefault("mgr-b"));
    await flush();

    expect(extRequests).toEqual(["mgr-b"]);
    const liveJump = testId<HTMLButtonElement>("channel-ext-open-live-gw");
    expect(liveJump).not.toBeNull();
    expect(liveJump?.getAttribute("data-extension-jump-manager")).toBe("mgr-b");
    await click(liveJump);
    expect(onOpenIntegration).toHaveBeenLastCalledWith({
      scope: { kind: "owned", manager: "mgr-b" },
      view: { kind: "extension", id: "example-gw" },
      filter: "all",
    });
  });

  it("resolves default channel jump after legacy roster settlement and respects saved non-builtin picks immediately", async () => {
    resetManagerChoice();
    const extRequests: Array<string | null> = [];
    view = extChannelsView();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.endsWith("/execution/channels")) return json(view);
      if (url.includes("/execution/health")) return json({ records: [] });
      if (url.endsWith("/extensions") || url.endsWith("/plugins")) {
        extRequests.push(mgr);
        return json({ extensions: mgr ? [{ id: "example-gw", manager: mgr, enabled: true, status: "running" }] : [] });
      }
      return json({});
    }));

    const onOpenIntegration = vi.fn();
    await act(async () => root.render(<ExecutionChannelsCard onOpenIntegration={onOpenIntegration} />));
    await flush();
    expect(extRequests).toEqual([]);
    expect(testId("channel-ext-open-live-gw")).toBeNull();

    // Legacy hub with no /managers endpoint settles default to built-in "assistant".
    await act(async () => settleRosterDefault());
    await flush();
    expect(extRequests).toEqual(["assistant"]);
    expect(testId("channel-ext-open-live-gw")?.getAttribute("data-extension-jump-manager")).toBe("assistant");

    // A saved non-builtin pick resolves immediately even before /managers settles.
    resetManagerChoice();
    chooseManager("mgr-c");
    extRequests.length = 0;
    await act(async () => root.render(<ExecutionChannelsCard onOpenIntegration={onOpenIntegration} />));
    await flush();
    expect(extRequests).toEqual(["mgr-c"]);
    expect(testId("channel-ext-open-live-gw")?.getAttribute("data-extension-jump-manager")).toBe("mgr-c");
  });
});

describe("ExecutionChannelsCard and ChannelEditor concurrency fencing", () => {
  const deferred = <T,>() => {
    let resolve!: (v: T) => void;
    let reject!: (e: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  };

  const clickSync = (el: HTMLElement) => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };

  it("blocks duplicate rollback/delete/save submits, resets editor on channel switch, and suppresses stale settlements", async () => {
    const rollbackGate = deferred<Response>();
    const deleteGate = deferred<Response>();
    const saveGate = deferred<Response>();
    let rollbackCalls = 0;
    let deleteCalls = 0;
    let saveCalls = 0;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        if (method === "GET" && url.endsWith("/execution/channels")) return Promise.resolve(json(view));
        if (method === "GET" && url.includes("/execution/health")) return Promise.resolve(json({ records: [] }));
        if (method === "POST" && url.endsWith("/execution/channels/rollback")) {
          rollbackCalls++;
          return rollbackGate.promise;
        }
        if (method === "DELETE" && url.includes("/execution/channels/bare")) {
          deleteCalls++;
          return deleteGate.promise;
        }
        if (method === "PUT" && url.endsWith("/execution/channels/gw")) {
          saveCalls++;
          return saveGate.promise;
        }
        return Promise.resolve(json({ ok: true, revision: 8 }));
      }),
    );

    await card();

    // 1. Synchronous double-click on Undo last rollback must issue only 1 POST /rollback.
    const undoBtn = testId<HTMLButtonElement>("channel-undo")!;
    const refreshBtn = testId<HTMLButtonElement>("channel-refresh-gw")!;
    await act(async () => {
      clickSync(undoBtn);
      clickSync(undoBtn);
      clickSync(refreshBtn);
    });
    expect(rollbackCalls).toBe(1);
    await act(async () => rollbackGate.resolve(json({ ok: true, revision: 8 })));
    await flush();

    // 2. Synchronous double-click on channel delete confirm must issue only 1 DELETE.
    await click(testId("channel-delete-bare"));
    const delConfirm = testId<HTMLButtonElement>("channel-delete-confirm-bare")!;
    await act(async () => {
      clickSync(delConfirm);
      clickSync(delConfirm);
    });
    expect(deleteCalls).toBe(1);

    // Unmount while delete is pending and reject it: must not emit stale toast.
    toast.mockClear();
    act(() => root.unmount());
    await act(async () => deleteGate.reject(new Error("late delete failure")));
    await flush();
    expect(toast).not.toHaveBeenCalled();

    // 3. Re-mount, open gw in editor, double-click Save (only 1 PUT), then switch to bare via openExecutionChannel mid-save.
    root = createRoot(host);
    await card();
    await click(testId("channel-edit-gw"));
    const saveBtn = testId<HTMLButtonElement>("channel-save")!;
    await act(async () => {
      clickSync(saveBtn);
      clickSync(saveBtn);
    });
    expect(saveCalls).toBe(1);

    await act(async () => openExecutionChannel("bare"));
    await flush();
    expect(testId<HTMLInputElement>("channel-name")?.value).toBe("bare");
    expect(testId<HTMLInputElement>("channel-base-url")?.value).toBe("https://bare.example");

    // Resolve gw's stale PUT: must NOT close bare's editor or emit gw's saved toast.
    toast.mockClear();
    await act(async () => saveGate.resolve(json({ ok: true, revision: 8 })));
    await flush();
    expect(document.querySelector("[data-channel-editor]")).not.toBeNull();
    expect(testId<HTMLInputElement>("channel-name")?.value).toBe("bare");
    expect(toast).not.toHaveBeenCalled();
  });

  it("preserves single-flight card mutations and editor epoch/unmount fencing across seeded interleavings", async () => {
    const mulberry32 = (seed: number) => {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let value = state;
        value = Math.imul(value ^ (value >>> 15), value | 1);
        value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
        return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
      };
    };

    const makeRichView = (): ChannelCatalogView => ({
      revision: 10,
      channels: [
        { name: "gw", display_name: "Team gateway", base_url: "https://gw.example", endpoints: [{ protocol: "anthropic_messages" }], has_key: true, share: "all" },
        { name: "bare", display_name: "Bare gateway", base_url: "https://bare.example", endpoints: [{ protocol: "openai_responses" }], models: [{ canonical: "gpt-x" }], share: "none" },
        {
          name: "deg",
          display_name: "Degraded gateway",
          base_url: "https://deg.example",
          endpoints: [{ protocol: "anthropic_messages" }],
          has_key: true,
          share: "all",
          extension_source: { extension_id: "ext-1", contribution_id: "c1", mode: "live", health_state: "cached_degraded", degraded_reason: "extension_crashed" },
        },
      ],
      rollbacks: [{ revision: 9, at: "2026-11-27T00:00:00Z", action: "save", channel: "gw", channels: ["gw"] }],
    });

    const channelNames = ["gw", "bare", "deg"] as const;
    const baseURLByName: Record<string, string> = {
      gw: "https://gw.example",
      bare: "https://bare.example",
      deg: "https://deg.example",
    };

    const hits = {
      duplicateCardWriteBlocked: 0,
      duplicateEditorSaveBlocked: 0,
      editorSwitchDuringSave: 0,
      abaEditorSwitch: 0,
      staleEditorSaveBlocked: 0,
      currentEditorSaveSucceeded: 0,
      currentCardWriteSucceeded: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 7907);
      view = makeRichView();

      type PendingKind = "card" | "editor";
      interface PendingWrite {
        kind: PendingKind;
        op: string;
        channel: string;
        editorEpoch: number;
        resolve: (r: Response) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingWrite[] = [];
      let mounted = true;
      let openChannel: string | null = null;
      let prevChannel = "";
      let editorEpoch = 0;
      let cardWritesIssued = 0;
      let editorWritesInEpoch = 0;

      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input);
          const method = (init?.method ?? "GET").toUpperCase();
          if (method === "GET" && url.endsWith("/execution/channels")) return Promise.resolve(json(view));
          if (method === "GET" && url.includes("/execution/health")) return Promise.resolve(json({ records: [] }));

          if (method === "PUT" && url.includes("/execution/channels/")) {
            const name = url.split("/execution/channels/")[1] ?? "";
            editorWritesInEpoch++;
            return new Promise<Response>((resolve, reject) => {
              pending.push({ kind: "editor", op: "save", channel: name, editorEpoch, resolve, reject });
            });
          }

          cardWritesIssued++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "card", op: `${method} ${url}`, channel: "", editorEpoch: 0, resolve, reject });
          });
        }),
      );

      await card();

      const settle = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const outcome = rng();
        toast.mockClear();

        if (item.kind === "card") {
          await act(async () => {
            if (outcome < 0.25) item.reject(new Error("card network fail"));
            else if (outcome < 0.4) item.resolve(json({ error: "conflict" }, 409));
            else item.resolve(json({ ok: true, revision: 11, health_state: "live" }));
          });
          await flush();
          if (!mounted) {
            expect(toast, `seed=${seed}: unmounted card emitted toast`).not.toHaveBeenCalled();
            hits.unmountSettledSafely++;
          } else {
            expect(toast).toHaveBeenCalledTimes(1);
            hits.currentCardWriteSucceeded++;
          }
        } else {
          const stale = !mounted || openChannel === null || item.editorEpoch !== editorEpoch;
          await act(async () => {
            if (outcome < 0.25) item.reject(new Error("save network fail"));
            else if (outcome < 0.4) item.resolve(json({ error: "conflict" }, 409));
            else item.resolve(json({ ok: true, revision: 11 }));
          });
          await flush();
          if (stale) {
            expect(toast, `seed=${seed}: stale editor save emitted toast`).not.toHaveBeenCalled();
            if (mounted && openChannel !== null) {
              expect(document.querySelector("[data-channel-editor]"), `seed=${seed}: stale save closed active editor`).not.toBeNull();
              expect(testId<HTMLInputElement>("channel-name")?.value).toBe(openChannel);
            }
            if (!mounted) hits.unmountSettledSafely++;
            else hits.staleEditorSaveBlocked++;
          } else if (outcome >= 0.4) {
            expect(toast).toHaveBeenCalledWith(t("execution.channel_saved", { channel: item.channel }), "ok");
            expect(document.querySelector("[data-channel-editor]")).toBeNull();
            openChannel = null;
            hits.currentEditorSaveSucceeded++;
          }
        }
      };

      for (let step = 0; step < 12; step++) {
        const roll = rng();
        const hasCardPending = pending.some((p) => p.kind === "card");
        const hasEditorPending = openChannel !== null && pending.some((p) => p.kind === "editor" && p.editorEpoch === editorEpoch);

        if (roll < 0.35 && !hasCardPending) {
          const cardOp = Math.floor(rng() * 5);
          const before = cardWritesIssued;
          if (cardOp === 0) {
            const btn = testId<HTMLButtonElement>("channel-undo");
            if (btn && !btn.disabled) {
              await act(async () => { clickSync(btn); clickSync(btn); });
              expect(cardWritesIssued).toBe(before + 1);
              hits.duplicateCardWriteBlocked++;
            }
          } else if (cardOp === 1) {
            const btn = testId<HTMLButtonElement>("channel-refresh-gw");
            const undo = testId<HTMLButtonElement>("channel-undo");
            if (btn && !btn.disabled && undo && !undo.disabled) {
              await act(async () => { clickSync(btn); clickSync(undo); });
              expect(cardWritesIssued).toBe(before + 1);
              hits.duplicateCardWriteBlocked++;
            }
          } else if (cardOp === 2) {
            const btn = testId<HTMLButtonElement>("channel-ext-sync-deg");
            if (btn && !btn.disabled) {
              await act(async () => { clickSync(btn); clickSync(btn); });
              expect(cardWritesIssued).toBe(before + 1);
              hits.duplicateCardWriteBlocked++;
            }
          } else if (cardOp === 3) {
            const btn = testId<HTMLButtonElement>("channel-ext-detach-deg");
            if (btn && !btn.disabled) {
              await act(async () => { clickSync(btn); clickSync(btn); });
              expect(cardWritesIssued).toBe(before + 1);
              hits.duplicateCardWriteBlocked++;
            }
          } else {
            const openDel = testId<HTMLButtonElement>("channel-delete-bare");
            if (openDel && !openDel.disabled) {
              await act(async () => { clickSync(openDel); });
              const confirm = testId<HTMLButtonElement>("channel-delete-confirm-bare");
              if (confirm && !confirm.disabled) {
                await act(async () => { clickSync(confirm); clickSync(confirm); });
                expect(cardWritesIssued).toBe(before + 1);
                hits.duplicateCardWriteBlocked++;
              }
            }
          }
        } else if (roll < 0.65) {
          if (openChannel === null) {
            const pick = channelNames[Math.floor(rng() * channelNames.length)]!;
            await act(async () => openExecutionChannel(pick));
            await flush();
            openChannel = pick;
            editorEpoch++;
            editorWritesInEpoch = 0;
            expect(testId<HTMLInputElement>("channel-name")?.value).toBe(pick);
            expect(testId<HTMLInputElement>("channel-base-url")?.value).toBe(baseURLByName[pick]);
          } else if (!hasEditorPending && rng() < 0.55) {
            const saveBtn = testId<HTMLButtonElement>("channel-save");
            if (saveBtn && !saveBtn.disabled) {
              const before = editorWritesInEpoch;
              await act(async () => { clickSync(saveBtn); clickSync(saveBtn); });
              expect(editorWritesInEpoch).toBe(before + 1);
              hits.duplicateEditorSaveBlocked++;
            }
          } else {
            if (hasEditorPending) hits.editorSwitchDuringSave++;
            const others = channelNames.filter((n) => n !== openChannel);
            const next: string = prevChannel && prevChannel !== openChannel && rng() < 0.5 ? prevChannel : others[Math.floor(rng() * others.length)]!;
            if (next === prevChannel) hits.abaEditorSwitch++;
            prevChannel = openChannel;
            openChannel = next;
            editorEpoch++;
            editorWritesInEpoch = 0;
            await act(async () => openExecutionChannel(next));
            await flush();
            expect(testId<HTMLInputElement>("channel-name")?.value).toBe(next);
            expect(testId<HTMLInputElement>("channel-base-url")?.value).toBe(baseURLByName[next]);
          }
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.kind === "editor" && (openChannel === null || p.editorEpoch !== editorEpoch));
          const idx = staleIdx >= 0 && rng() < 0.7 ? staleIdx : Math.floor(rng() * pending.length);
          await settle(idx);
        }
      }

      if (seed % 3 === 0 && pending.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pending.length > 0) await settle(0);
      } else {
        while (pending.length > 0) await settle(0);
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateCardWriteBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.duplicateEditorSaveBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.editorSwitchDuringSave).toBeGreaterThanOrEqual(3);
    expect(hits.abaEditorSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.staleEditorSaveBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.currentEditorSaveSucceeded).toBeGreaterThanOrEqual(2);
    expect(hits.currentCardWriteSucceeded).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(2);
  });
});
