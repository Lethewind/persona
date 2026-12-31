// The four dimensions a run is made of (docs/assistant/execution-spec.md): runtime × channel × model × effort, as the
// hub declares them. Kept apart from lib/api.ts: the wire types of /api/v1/execution/*, the requests, and the pure
// rules the pickers share (the main chat's model + effort, the "Advanced / route" fields, the three-level check of
// POST /execution/validate). Every option comes from the hub's declarations; nothing here lists models or channels.
import { useSyncExternalStore } from "react";
import { t } from "../i18n";
import { api, ApiError, enc } from "./api";
import { executionProviderId } from "./execution-id";
import { modelName } from "./launcher-models";
import type { LauncherHealthRecord } from "./machine-alerts";
import type { PanelProvider } from "./model-panel";
import type { ModelPick, Session } from "./types";
export { EXECUTION_PROVIDER_PREFIX, executionProviderId, isExecutionProviderId, parseExecutionProviderId } from "./execution-id";

// ── wire types (server/internal/proto/execspec.go) ───────────────────────────

/** ExecutionSpec: an empty dimension is inherited (the hub fills it in). */
export interface ExecutionSpec {
  runtime?: string;
  channel?: string;
  model?: string;
  effort?: string;
}

export type ChannelKind = "native" | "managed" | "external_shell";
export type CombinationLevel = "allowed" | "notice" | "blocked";
export type EdgeTier = "native" | "bridged_stable" | "bridged_experimental";

export interface RuntimeCapability {
  runtime: string;
  protocols?: string[];
  effort_via?: string;
  efforts?: string[];
  live_switch?: string[];
  managed?: boolean;
}

export interface ChannelEdge {
  protocol: string;
  tier: EdgeTier;
  wire_model?: string;
  effort_via?: string;
  warnings?: string[];
}

export interface ChannelModel {
  /** Owner reported by the gateway, for display only. */
  owned_by?: string;
  canonical: string;
  name?: string;
  efforts?: string[];
  default_effort?: string;
  context_window?: number;
  max_output_tokens?: number;
  quota_pool?: string;
  family?: string;
  caps?: { tools?: boolean; thinking?: boolean; thinking_text?: boolean; images?: boolean };
  effort_wire?: { via: "param" | "model_suffix" | "none" | string; map?: Record<string, string> };
  edges?: ChannelEdge[];
}

export type ModelPolicyMode = "fixed" | "passthrough";

/** Where a channel's models are read from, and what of them it keeps (docs/assistant/execution-spec.md "Model discovery"). */
export interface ModelDiscover {
  path: string;
  protocol?: string;
  refresh?: string;
  /** Keep only models whose id matches one of these ("*" any run, "?" one character, case-insensitive). */
  include?: string[];
  /** Then skip models whose id matches one of these. */
  exclude?: string[];
  /** Thinking levels for a discovered model neither the upstream nor the built-in catalog knows. */
  efforts?: string[];
  default_effort?: string;
}

/** What the last refresh kept of what the upstream listed (read-only). */
export interface DiscoveryReport {
  listed: number;
  filtered?: number;
  kept: number;
  over_limit?: number;
  limit: number;
  filled?: number;
}

export interface ModelPolicy {
  mode: ModelPolicyMode;
  discover?: ModelDiscover;
  discovered_at?: string;
  /** Read-only: the hub ignores it on save. */
  last_discovery?: DiscoveryReport;
}

/** One protocol a managed channel serves, where, and whether direct API calls may use it. */
export interface ChannelEndpoint {
  protocol: string;
  base_url?: string;
  api?: boolean;
}

export interface ChannelQuota {
  source: string;
  provider: string;
}

export type ChannelExtensionMode = "live" | "detached";
export type ChannelExtensionHealthState = "live" | "cached_degraded";

export interface ChannelExtensionSource {
  extension_id: string;
  contribution_id: string;
  mode: ChannelExtensionMode;
  snapshot_version?: string;
  snapshot_hash?: string;
  snapshot_etag?: string;
  last_synced_at?: string;
  health_state?: ChannelExtensionHealthState;
  degraded_reason?: string;
  degraded_since?: string;
  last_error?: string;
}

export interface ChannelSupply {
  name: string;
  display_name?: string;
  kind: ChannelKind;
  /** The one runtime of a native sign-in, a shell launcher or a launcher of its own. */
  runtime?: string;
  /** The runtimes that run on it, computed by the hub from the protocols. */
  runtimes?: string[];
  endpoints?: string[];
  models?: ChannelModel[];
  model_policy?: ModelPolicy;
  quota?: ChannelQuota;
  extension_source?: ChannelExtensionSource;
  rev?: string;
}

export interface MachineReadiness {
  machine: string;
  name?: string;
  online: boolean;
  known: boolean;
  runtimes?: string[];
  channels?: string[];
}

export interface CombinationReason {
  code: string;
  dimension?: string;
  text: string;
}

export interface CombinationVerdict {
  spec: ExecutionSpec;
  level: CombinationLevel;
  tier?: EdgeTier;
  protocol?: string;
  wire_model?: string;
  wire_effort?: string;
  recommended: boolean;
  reasons?: CombinationReason[];
  alternatives?: ExecutionSpec[];
}

export interface ExecutionCatalog {
  runtimes: RuntimeCapability[];
  channels: ChannelSupply[];
  machines: MachineReadiness[];
  /** With ?machine=: every runtime × channel pair's verdict there, per listed model and effort. */
  verdicts?: CombinationVerdict[];
}

/** The launch settings of one runtime (or direct API) a channel runs: what its launcher alias starts with
 *  (docs/assistant/execution-spec.md "Runtime settings"). A view names every field that is set; a save names only the
 *  fields it changes (one left out keeps what the hub has, "" / 0 / false / [] clears it). */
export interface ChannelRuntimeSettings {
  runtime?: string;
  api?: string;
  /** Read-only: the launcher name it runs under. */
  alias?: string;
  model?: string;
  effort?: string;
  small_model?: string;
  subagent_model?: string;
  subagent_force?: boolean;
  opus_model?: string;
  sonnet_model?: string;
  haiku_model?: string;
  fable_model?: string;
  compact_window?: number;
  max_context?: number;
  disable_one_million_suffix?: boolean;
  args?: string[];
}

/** ChannelConfig as Settings reads it: the key and headers are write-only, a view says only has_key / has_headers. */
export interface ChannelConfig {
  name: string;
  display_name?: string;
  base_url: string;
  api_key?: string;
  api_key_reference?: string;
  has_key?: boolean;
  headers?: string;
  has_headers?: boolean;
  auth?: string;
  proxy?: string;
  /** True when proxy is a host-only mask of a credentialed historical value. */
  proxy_masked?: boolean;
  no_proxy?: string;
  share?: string;
  scope_machines?: string[];
  delivery?: string;
  endpoints: ChannelEndpoint[];
  models?: ChannelModel[];
  model_policy?: ModelPolicy;
  quota?: ChannelQuota;
  extension_source?: ChannelExtensionSource;
  replace_launchers?: string[];
  /** Each runtime's launch settings; absent from an older hub, which keeps them unchanged. */
  runtime_settings?: ChannelRuntimeSettings[];
  /** Read-only: models discovery lists that the owner removed; a save that lists one again brings it back. */
  removed_models?: ChannelModel[];
  rev?: string;
  updated?: string;
}

export interface ChannelRevision {
  revision: number;
  at: string;
  action: "save" | "delete" | "rollback" | string;
  channel?: string;
  channels: string[];
}

export interface ChannelCatalogView {
  revision: number;
  channels: ChannelConfig[];
  rollbacks: ChannelRevision[];
}

export interface LastGoodSpec {
  spec: ExecutionSpec;
  machine: string;
  at: string;
}

export type DiscoveredSourceKind = "runtime_socket" | "shell_path" | "desktop_app";

export interface DiscoveredOptInEntry {
  key?: string;
  machine: string;
  source?: string;
  launcher?: string;
  enabled: boolean;
  auto_grandfathered?: boolean;
  reason?: string;
  updated_at?: string;
}

export interface DiscoveredToolView {
  key: string;
  machine: string;
  machine_name?: string;
  online: boolean;
  launcher: string;
  display_name?: string;
  agent?: string;
  source: string;
  source_kind: DiscoveredSourceKind;
  enabled: boolean;
  hidden?: boolean;
  auto_grandfathered?: boolean;
  reason?: string;
  references?: string[];
  updated_at?: string;
}

export interface DiscoveredMachineView {
  machine: string;
  name?: string;
  online: boolean;
  tools: DiscoveredToolView[];
}

export interface DiscoveredToolsResponse {
  ok?: boolean;
  version: number;
  tools: DiscoveredToolView[];
  machines: DiscoveredMachineView[];
  entries: DiscoveredOptInEntry[];
}

export interface DiscoveredOptInUpdate {
  machine: string;
  source?: string;
  launcher?: string;
  enabled: boolean;
  reason?: string;
}

/** A ModelPick with the two dimensions the hub takes besides the launcher (#17368). */
export type SpecPick = ModelPick & { runtime?: string; channel?: string };

// ── requests ─────────────────────────────────────────────────────────────────

/** GET /execution/catalog (?machine= adds every pair's verdict on that computer; ?purpose= narrows to a surface). */
export const executionCatalog = (machine?: string, purpose?: string) => {
  const query: Record<string, string> = {};
  if (machine) query.machine = machine;
  if (purpose) query.purpose = purpose;
  return api<ExecutionCatalog>("/execution/catalog", Object.keys(query).length ? { query } : {});
};

/** POST /execution/validate: one combination's verdict, its text in the request's language. */
export const validateExecution = (spec: ExecutionSpec, machine?: string, purpose?: string) =>
  api<CombinationVerdict>("/execution/validate", {
    method: "POST",
    json: {
      spec: cleanSpec(spec),
      ...(machine ? { machine } : {}),
      ...(purpose ? { purpose } : {}),
    },
  });

const CATALOG_CACHE_TTL_MS = 60_000;

interface CatalogCacheEntry {
  catalog: ExecutionCatalog | null;
  at: number;
}

const catalogCache = new Map<string, CatalogCacheEntry>();
const catalogInFlight = new Map<string, Promise<ExecutionCatalog | null>>();

const catalogCacheKey = (machine?: string, purpose?: string) => `${machine ?? ""}\u0000${purpose ?? ""}`;

/** Synchronously returns a fresh cached catalog (or null if 404/unsupported); undefined when not yet cached. */
export function peekExecutionCatalog(machine?: string, purpose?: string): ExecutionCatalog | null | undefined {
  const hit = catalogCache.get(catalogCacheKey(machine, purpose));
  if (!hit) return undefined;
  if (Date.now() - hit.at > CATALOG_CACHE_TTL_MS) return hit.catalog; // return stale value immediately; caller refreshes in background
  return hit.catalog;
}

/** Reads GET /execution/catalog with in-memory caching and deduplication across mounts. */
export function readExecutionCatalog(machine?: string, purpose?: string, opts?: { force?: boolean }): Promise<ExecutionCatalog | null> {
  const key = catalogCacheKey(machine, purpose);
  const hit = catalogCache.get(key);
  if (!opts?.force && hit && Date.now() - hit.at < CATALOG_CACHE_TTL_MS) {
    return Promise.resolve(hit.catalog);
  }
  const existing = !opts?.force ? catalogInFlight.get(key) : undefined;
  if (existing) return existing;
  const req = executionCatalog(machine || undefined, purpose || undefined)
    .then((c) => {
      const normalized = c && Array.isArray(c.runtimes) ? c : null;
      catalogCache.set(key, { catalog: normalized, at: Date.now() });
      return normalized;
    })
    .catch((e) => {
      if (e instanceof ApiError && e.status === 404) {
        catalogCache.set(key, { catalog: null, at: Date.now() });
        return null;
      }
      throw e;
    })
    .finally(() => {
      catalogInFlight.delete(key);
    });
  catalogInFlight.set(key, req);
  return req;
}

export function clearExecutionCatalogCache(): void {
  catalogCache.clear();
  catalogInFlight.clear();
}

export const refreshExecutionChannelModels = (name: string, revision?: number) =>
  api<{ ok: boolean; revision: number; discovery?: DiscoveryReport }>(`/execution/channels/${enc(name)}/refresh-models`, { method: "POST", json: revision !== undefined ? { revision } : {} });

export const syncExecutionChannelExtension = (name: string, revision?: number) => {
  clearExecutionCatalogCache();
  return api<{ ok: boolean; revision: number; changed?: boolean; health_state?: ChannelExtensionHealthState; channel?: ChannelConfig }>(
    `/execution/channels/${enc(name)}/sync-extension`,
    { method: "POST", json: revision !== undefined ? { revision } : {} },
  );
};

export const detachExecutionChannelExtension = (name: string, revision?: number) => {
  clearExecutionCatalogCache();
  return api<{ ok: boolean; revision: number; channel?: ChannelConfig }>(
    `/execution/channels/${enc(name)}/detach-extension`,
    { method: "POST", json: revision !== undefined ? { revision } : {} },
  );
};

/** GET /execution/health (?machine=&channel=&state=): channel × computer health records. */
export const executionHealth = (params?: { machine?: string; channel?: string; state?: string }) => {
  const query: Record<string, string> = {};
  if (params?.machine) query.machine = params.machine;
  if (params?.channel) query.channel = params.channel;
  if (params?.state) query.state = params.state;
  return api<{ records?: LauncherHealthRecord[] }>("/execution/health", Object.keys(query).length ? { query } : {});
};

/** POST /execution/health/check (?machine=&channel=): trigger an immediate channel × computer health probe. */
export const checkExecutionHealth = (params?: { machine?: string; channel?: string }) => {
  const query: Record<string, string> = {};
  if (params?.machine) query.machine = params.machine;
  if (params?.channel) query.channel = params.channel;
  return api<{ records?: LauncherHealthRecord[] }>("/execution/health/check", {
    method: "POST",
    timeout: 180_000,
    ...(Object.keys(query).length ? { query } : {}),
  });
};

export const executionChannels = () => api<ChannelCatalogView>("/execution/channels");

/** Hub hello feature for proxy_changed preservation of historical credentialed proxies. */
export const CHANNEL_PROXY_PRESERVE_FEATURE = "channel_proxy_preserve_v1";

/** PUT /execution/channels/{name}; `revision`: the catalog's revision the change was made on (409 when it moved). */
export const saveExecutionChannel = (config: ChannelConfig, revision?: number, proxyTouched = false, existing = true) => {
  clearExecutionCatalogCache();
  return api<{ ok: boolean; revision: number; channel?: ChannelConfig }>(`/execution/channels/${enc(config.name)}`, {
    method: "PUT",
    json: { ...writableChannel(config, proxyTouched, existing), ...(revision !== undefined ? { revision } : {}) },
  });
};

export const deleteExecutionChannel = (name: string, revision?: number) => {
  clearExecutionCatalogCache();
  return api<{ ok: boolean; revision: number }>(`/execution/channels/${enc(name)}`, {
    method: "DELETE",
    ...(revision !== undefined ? { query: { revision: String(revision) } } : {}),
  });
};

/** POST /execution/channels/rollback: `revision` none is the newest point. */
export const rollbackExecutionChannels = (revision?: number) => {
  clearExecutionCatalogCache();
  return api<{ ok: boolean; revision: number }>("/execution/channels/rollback", { method: "POST", json: revision !== undefined ? { revision } : {} });
};

/** GET /execution/discovered: auto-scanned external local tools per computer and their opt-in state. */
export const executionDiscovered = (machine?: string) =>
  api<DiscoveredToolsResponse>("/execution/discovered", machine ? { query: { machine } } : {});

/** PUT /execution/discovered: toggle one or more discovered external tools and refresh the execution catalog. */
export const saveExecutionDiscovered = (
  payload: DiscoveredOptInUpdate | { updates: DiscoveredOptInUpdate[] } | { enabled: DiscoveredOptInEntry[] },
) => {
  clearExecutionCatalogCache();
  return api<DiscoveredToolsResponse>("/execution/discovered", { method: "PUT", json: payload });
};

const conversationPath = (s: Pick<Session, "session_id">) => `/assistant/conversations/${enc(s.session_id)}/model`;

/** GET …/model/last-good: the setup the chat last finished a turn on without an error; null when none. */
export async function conversationLastGood(s: Pick<Session, "session_id">): Promise<LastGoodSpec | null> {
  try {
    return (await api<{ last_good: LastGoodSpec | null }>(`${conversationPath(s)}/last-good`)).last_good ?? null;
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}

/** POST …/model/restore: back to the last working setup; null when the hub keeps none (404). */
export async function restoreConversationLastGood(s: Pick<Session, "session_id">): Promise<{ model_pick?: SpecPick; last_good?: LastGoodSpec } | null> {
  try {
    return await api<{ ok: boolean; model_pick?: SpecPick; last_good?: LastGoodSpec }>(`${conversationPath(s)}/restore`, { method: "POST" });
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}

// ── rules ────────────────────────────────────────────────────────────────────

/** The spec without its empty dimensions (they are inherited). */
export function cleanSpec(spec: ExecutionSpec): ExecutionSpec {
  const out: ExecutionSpec = {};
  for (const k of ["runtime", "channel", "model", "effort"] as const) {
    const v = spec[k]?.trim();
    if (v) out[k] = v;
  }
  return out;
}

export const sameSpec = (a: ExecutionSpec, b: ExecutionSpec) => JSON.stringify(cleanSpec(a)) === JSON.stringify(cleanSpec(b));

/** What a PUT writes: never the read-only fields (has_key, has_headers, rev, updated); empty secrets are left out so the
 *  hub keeps the stored ones. */
export function writableChannel(c: ChannelConfig, proxyTouched = false, existing = true): ChannelConfig {
  const { name, display_name, base_url, auth, proxy, no_proxy, share, scope_machines, delivery, endpoints, models, model_policy, quota, replace_launchers, runtime_settings, api_key, api_key_reference, headers } = c;
  // A historical credentialed proxy is masked to host-only in the view. Send proxy only when the user edits it;
  // omitting it preserves the stored credentials for unrelated edits. An explicit empty string clears it.
  // Existing channels always send the view's proxy so N-1 hubs do not clear a normal stored value by omission.
  // When a proxy value is present, proxy_changed tells new hubs whether it is a real edit or an unchanged view.
  // If proxy is absent, omit this flag too: channel full PUT uses its absence to preserve N-1 Android clears.
  // New channels send proxy only when the wizard supplied a value.
  const sendProxy = existing ? proxy !== undefined : proxy !== undefined && proxy !== "";
  // runtime_settings is sent only when it names a change (lib/channel-runtime.ts runtimeSettingsPatch): left out, the hub keeps them
  const settings = runtime_settings?.length ? runtime_settings.map(({ alias: _alias, ...rest }) => rest) : undefined;
  const rest = Object.fromEntries(Object.entries({ name, display_name, base_url, auth, ...(sendProxy ? { proxy, ...(proxy !== undefined ? { proxy_changed: proxyTouched } : {}) } : {}), no_proxy, share, scope_machines, delivery, endpoints, models, model_policy, quota, replace_launchers, runtime_settings: settings }).filter(([, value]) => value !== undefined));
  const keyField = api_key_reference?.trim()
    ? { api_key_reference: api_key_reference.trim() }
    : api_key?.trim()
      ? { api_key: api_key.trim() }
      : {};
  return { ...rest, ...keyField, ...(headers?.trim() ? { headers: headers.trim() } : {}) } as ChannelConfig;
}

/** One choice of the main chat's model picker: a model and an effort, and the combination behind it. */
export interface RecommendedPick {
  model: string;
  effort: string;
  spec: ExecutionSpec;
  verdict: CombinationVerdict;
}

/** The main chat's default choices: the catalog's verdicts (?machine=) that are not blocked and recommended, one per
 *  model + effort, in the hub's order. An experimental bridge is never recommended, so it never shows here. */
export function recommendedPicks(catalog: ExecutionCatalog | null | undefined): RecommendedPick[] {
  const out: RecommendedPick[] = [];
  const seen = new Set<string>();
  for (const v of catalog?.verdicts ?? []) {
    if (v.level === "blocked" || !v.recommended || v.tier === "bridged_experimental") continue;
    const model = v.spec.model ?? "";
    const effort = v.spec.effort ?? "";
    const key = `${model}\u0000${effort}`;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push({ model, effort, spec: cleanSpec(v.spec), verdict: v });
  }
  return out;
}

/** The distinct models of `picks`, in order. */
export const pickModels = (picks: readonly RecommendedPick[]) => [...new Set(picks.map((p) => p.model))];

/** The efforts `picks` offer for `model`, in order. */
export const pickEfforts = (picks: readonly RecommendedPick[], model: string) => [...new Set(picks.filter((p) => p.model === model).map((p) => p.effort))];

/** The pick for model + effort: that one, else the model's first (its effort then is the closest the hub offers). */
export function choosePick(picks: readonly RecommendedPick[], model: string, effort: string): RecommendedPick | undefined {
  return picks.find((p) => p.model === model && p.effort === effort) ?? picks.find((p) => p.model === model);
}

/** "Advanced / route": the runtime choices are the catalog's runtimes. */
export const runtimeOptions = (catalog: ExecutionCatalog | null | undefined) => (catalog?.runtimes ?? []).map((r) => r.runtime);

/** The channel choices: the computer's channels (machines[m].channels) that run `runtime`; every channel that runs it
 *  when the hub has not seen the computer. */
export function channelOptions(catalog: ExecutionCatalog | null | undefined, machine: string | undefined, runtime: string | undefined): ChannelSupply[] {
  const m = machine ? catalog?.machines.find((x) => x.machine === machine) : undefined;
  const onMachine = m?.channels ? new Set(m.channels) : null;
  return (catalog?.channels ?? []).filter((c) => (!runtime || (c.runtimes ?? []).includes(runtime)) && (!onMachine || onMachine.has(c.name)));
}

/** Match the hub's effective policy for channels written before model_policy existed. */
export const channelAllowsModelID = (channel: ChannelSupply | undefined): boolean =>
  !!channel && (channel.model_policy?.mode ?? (channel.models?.length ? "fixed" : "passthrough")) === "passthrough";

const EDGE_TIER_RANK: Record<EdgeTier, number> = { native: 0, bridged_stable: 1, bridged_experimental: 2 };

/** Resolves a passthrough catalog model's compatibility tier for `(channel, runtime)`:
 *  prefers the hub-authoritative `catalog.verdicts` when present (dropping models where every verdict is blocked and
 *  reading `v.tier` directly from the hub), and falls back to matching declared `model.edges` against the runtime's
 *  protocols only when `catalog.verdicts` has no entry for that model. */
function passthroughModelTier(
  catalog: ExecutionCatalog,
  channel: ChannelSupply,
  runtime: string,
  model: ChannelModel,
): EdgeTier | null | undefined {
  const verdicts = (catalog.verdicts ?? []).filter(
    (v) => v.spec.channel === channel.name && v.spec.runtime === runtime && v.spec.model === model.canonical,
  );
  if (verdicts.length > 0) {
    const runnable = verdicts.filter((v) => v.level !== "blocked");
    if (runnable.length === 0) return null;
    let best: EdgeTier | undefined;
    for (const v of runnable) {
      if (!v.tier) continue;
      if (!best || EDGE_TIER_RANK[v.tier] < EDGE_TIER_RANK[best]) best = v.tier;
    }
    return best;
  }
  const protocols = catalog.runtimes.find((r) => r.runtime === runtime)?.protocols ?? [];
  if (!model.edges?.length || !protocols.length) return undefined;
  let best: ChannelEdge | undefined;
  for (const e of model.edges) {
    if (!protocols.includes(e.protocol)) continue;
    if (
      !best ||
      EDGE_TIER_RANK[e.tier] < EDGE_TIER_RANK[best.tier] ||
      (EDGE_TIER_RANK[e.tier] === EDGE_TIER_RANK[best.tier] &&
        protocols.indexOf(e.protocol) < protocols.indexOf(best.protocol))
    ) {
      best = e;
    }
  }
  return best ? best.tier : null;
}

/** Passthrough routes stay directly selectable even after discovery returns recommendations.
 * IDs identify picker rows only; submissions carry explicit dimensions, never these IDs as launchers. */
export function passthroughModelProviders(catalog: ExecutionCatalog | null | undefined, machine?: string): PanelProvider[] {
  if (!catalog) return [];
  return channelOptions(catalog, machine, undefined).filter((c) => c.kind === "managed" && channelAllowsModelID(c)).flatMap((c) =>
    (c.runtimes ?? []).map((runtime): PanelProvider => {
      const models = (c.models ?? []).flatMap((m) => {
        const tier = passthroughModelTier(catalog, c, runtime, m);
        if (tier === null) return [];
        const bridged = tier === "bridged_stable" || tier === "bridged_experimental" ? tier : undefined;
        return [{
          id: m.canonical,
          name: modelLabel(catalog, m.canonical),
          ...(m.owned_by ? { owner: m.owned_by } : {}),
          efforts: m.efforts ?? [],
          ...(m.default_effort ? { defaultEffort: m.default_effort } : {}),
          ...(bridged ? { edgeTier: bridged } : {}),
        }];
      });
      return {
        id: executionProviderId(c.name, runtime),
        name: `${channelLabel(catalog, c.name)} · ${runtimeLabel(runtime)}`,
        engine: runtime,
        runtime,
        channel: c.name,
        typable: true,
        models,
      };
    }),
  );
}

/** The model choices: the channel's models (none listed: any, typed). */
export function modelOptions(catalog: ExecutionCatalog | null | undefined, channel: string | undefined): ChannelModel[] {
  return channel ? (catalog?.channels.find((c) => c.name === channel)?.models ?? []) : [];
}

/** The effort choices: the model's, else the runtime's. */
export function effortOptions(catalog: ExecutionCatalog | null | undefined, channel: string | undefined, model: string | undefined, runtime: string | undefined): string[] {
  const m = modelOptions(catalog, channel).find((x) => x.canonical === model);
  if (m?.efforts?.length) return m.efforts;
  return catalog?.runtimes.find((r) => r.runtime === runtime)?.efforts ?? [];
}

/** A change in one dimension, the dependent ones cleared when they no longer fit (runtime → channel → model → effort). */
export function narrowSpec(catalog: ExecutionCatalog | null | undefined, machine: string | undefined, spec: ExecutionSpec, patch: ExecutionSpec): ExecutionSpec {
  const next = { ...spec, ...patch };
  if (patch.runtime !== undefined && next.channel && !channelOptions(catalog, machine, next.runtime).some((c) => c.name === next.channel)) next.channel = "";
  if (patch.runtime === "") { next.channel = ""; next.model = ""; next.effort = ""; }
  if (patch.channel === "" || (patch.runtime !== undefined && !next.channel)) { next.model = ""; next.effort = ""; }
  if (patch.model === "") next.effort = "";
  const passthrough = channelAllowsModelID(catalog?.channels.find((c) => c.name === next.channel));
  const models = modelOptions(catalog, next.channel);
  if (next.model === "default" && !models.some((m) => m.canonical === "default")) { next.model = ""; next.effort = ""; }
  if (!passthrough && (patch.runtime !== undefined || patch.channel !== undefined) && next.model && models.length && !models.some((m) => m.canonical === next.model)) { next.model = ""; next.effort = ""; }
  const efforts = effortOptions(catalog, next.channel, next.model, next.runtime);
  if (patch.effort === undefined && next.effort && efforts.length && !efforts.includes(next.effort)) next.effort = "";
  return next;
}

const RUNTIME_NAMES: Record<string, string> = { claude: "Claude Code", codex: "Codex", agy: "Antigravity", omp: "Oh My Pi", pi: "Pi", grok: "Grok", cursor: "Cursor" };

/** Whether a launcher's name is an engine's own, not one the owner gave or an account's. */
export const plainEngine = (launcher: string | undefined) => Boolean(launcher && Object.hasOwn(RUNTIME_NAMES, launcher));

/** Whether a block is about the computer, so that another one can lift it: not about the model, the channel or the two
 *  not fitting together. */
export const blockedByComputer = (verdict: CombinationVerdict | null) =>
  ["runtime_not_ready", "channel_not_ready", "channel_not_logged_in", "channel_out_of_scope", "machine_offline"].includes(verdict?.reasons?.[0]?.code ?? "");

/** A runtime's product name (not translated). */
export const runtimeLabel = (runtime: string | undefined) => (runtime ? (RUNTIME_NAMES[runtime] ?? runtime) : "");

/** A channel's name as people read it: a native sign-in and a computer's own launcher in words, a managed one by its
 *  display name. */
export function channelLabel(catalog: ExecutionCatalog | null | undefined, name: string | undefined): string {
  if (!name) return "";
  const c = catalog?.channels.find((x) => x.name === name);
  if (c?.display_name) return c.display_name;
  if (name.startsWith("native:")) return t("execution.channel_native", { runtime: runtimeLabel(name.slice("native:".length)) });
  if (name.startsWith("shell:")) return t("execution.channel_shell", { name: name.slice("shell:".length) });
  return name;
}

/** A model's name: the channel's word for it, else human-formatted from its id (GPT-6.2 Sol, etc.). */
export function modelLabel(catalog: ExecutionCatalog | null | undefined, model: string): string {
  if (!model) return t("execution.model_default");
  for (const c of catalog?.channels ?? []) {
    const m = c.models?.find((x) => x.canonical === model);
    if (m?.name) return modelName({ id: model, name: m.name });
  }
  return modelName({ id: model });
}

/** Whether a verdict carries the experimental bridge mark ("Compatibility bridge (experimental)"). */
export const bridgedExperimental = (v: CombinationVerdict | null | undefined) =>
  Boolean(v && (v.tier === "bridged_experimental" || v.reasons?.some((r) => r.code === "bridged_experimental")));

/** What a verdict asks of the form: blocked ones can't be confirmed. */
export const verdictBlocks = (v: CombinationVerdict | null | undefined) => v?.level === "blocked";

/** Carry explicit dimensions to the hub, which resolves legacy launchers at the API boundary. */
export function pickOfSpec(spec: ExecutionSpec): SpecPick {
  const s = cleanSpec(spec);
  return {
    launcher: "",
    ...(s.model ? { model: s.model } : {}),
    ...(s.effort ? { effort: s.effort } : {}),
    ...(s.runtime ? { runtime: s.runtime } : {}),
    ...(s.channel ? { channel: s.channel } : {}),
  };
}

/** A machine's readiness for a runtime: how many of the computers that have it are online. */
export function runtimeReadiness(catalog: ExecutionCatalog | null | undefined, runtime: string): { online: MachineReadiness[]; offline: MachineReadiness[] } {
  const with_ = (catalog?.machines ?? []).filter((m) => (m.runtimes ?? []).includes(runtime));
  return { online: with_.filter((m) => m.online), offline: with_.filter((m) => !m.online) };
}

/** A channel save or delete refused because another change came first (409). */
export const isRevisionConflict = (e: unknown) => e instanceof ApiError && e.status === 409;

// ── forms that hold a blocked combination ────────────────────────────────────

const blocked = new Map<string, Set<string>>();
const listeners = new Set<() => void>();
const versions = new Map<string, number>();

/** A form's part (`key`, e.g. one candidate of a preset) says whether its combination is blocked; the form (`scope`)
 *  disables its confirm button while any part is. */
export function reportBlocked(scope: string, key: string, on: boolean) {
  const set = blocked.get(scope) ?? new Set<string>();
  if (set.has(key) === on) return;
  if (on) set.add(key);
  else set.delete(key);
  blocked.set(scope, set);
  versions.set(scope, (versions.get(scope) ?? 0) + 1);
  for (const l of listeners) l();
}

export const anyBlocked = (scope: string) => (blocked.get(scope)?.size ?? 0) > 0;

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

/** Whether any part of form `scope` holds a blocked combination. */
export function useAnyBlocked(scope: string): boolean {
  return useSyncExternalStore(subscribe, () => anyBlocked(scope), () => false);
}
