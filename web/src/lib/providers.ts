// Settings › Model providers (#2455, docs/integrations/launchers.md): the add / edit wizard's form for a compatible gateway typed by hand
// (cindy's AddProviderWizard: connect → models, the rest folded under "Advanced"; the hub's presets are lib/launcher-presets.ts), its checks, the POST / PUT body, and the import preview of a computer's aliases. Pure: the views
// in views/settings/Provider*.tsx only render it.
import { ApiError, errorText } from "./api";
import type { SecretReference } from "./secret-reference";
import { hostOf as urlHost } from "./hubs";
import { displayNameProblem, launcherNameProblem, testableKey } from "./launcher-presets";
import { sameModelId } from "./model-display";
import type { ScopeView } from "./provider-scope";
import { TIER_SLOTS, type TierSource } from "./provider-tiers";
import { EFFORT_IDS } from "./session-actions";
import { formatList, t } from "../i18n";

export type ProviderAPI = "messages" | "responses" | "chat";

/** How a gateway is signed in to: `Authorization: Bearer` (ANTHROPIC_AUTH_TOKEN) or `x-api-key` (ANTHROPIC_API_KEY). */
export type AuthMethod = "bearer" | "api_key";

/** The hub's hello feature for `auth: "auto"` on the connection check (#5329): it tries Bearer, then x-api-key, and
 *  answers with the one that worked. */
export const AUTH_AUTO_FEATURE = "launcher_auth_auto";

/** The hub's hello feature for tiered cross-computer Base URLs (`remote_base_url` and `machine_base_urls`,
 *  server/internal/proto/features_launcher_remote_urls.go). An older hub silently ignores both fields, so the editor
 *  offers and sends them only when this flag is listed. */
export const LAUNCHER_REMOTE_BASE_URLS_FEATURE = "launcher_remote_base_urls";

/** Claude Code's thinking levels (proto.EffortLevels), in order. */
export const EFFORT_LEVELS = EFFORT_IDS;

/** proto.ProviderModel. */
export interface ProviderModel extends ReportedMeta {
  /** Owner reported by the gateway, for display only. */
  owned_by?: string;
  id: string;
  name?: string;
  context_window?: number;
  efforts?: string[];
  default_effort?: string;
  /** proto.ProviderModel.Manual: the row was typed by hand in the wizard rather than reported by a discovery.
   *  Persisted with the model list so reconciliation keeps it across save/reopen (#22753). */
  manual?: boolean;
  /** proto.ProviderModel.ReportedModel: known upstream model ID the gateway echoes back for this route alias (#43195). */
  reported_model?: string;
}

/** What a gateway reported of a model that the form does not show (#8778): its output limit, every thinking level in
 *  its own words when some fall outside `efforts`, that it takes none, and whether it takes images and tools. Carried
 *  through the form and saved as it came, `no_effort` always named so the hub clears what is left out (an app that
 *  names none of these keeps what is stored, #8796); the hub keeps `all_efforts` and `no_effort` only while they agree
 *  with the levels saved (assistant/models/models_discover_meta.go SettleSavedEfforts), so levels changed by hand need
 *  nothing here. */
export interface ReportedMeta {
  max_output_tokens?: number;
  all_efforts?: string[];
  no_effort?: boolean;
  image_input?: boolean;
  tool_calls?: boolean;
}

export interface ProviderModelSync {
  state: "syncing" | "ready" | "failed";
  /** The last complete, nonempty catalog from the gateway, even after a failed refresh. */
  synced_at?: string;
  /** Models still selected in current settings and absent from that catalog. */
  unlisted_models?: string[];
}

const META_KEYS = ["max_output_tokens", "all_efforts", "no_effort", "image_input", "tool_calls"] as const;

/** The reported fields of m, in a fixed order (a PUT compares models as JSON). */
function metaOf(m: ReportedMeta): ReportedMeta {
  const out: Record<string, unknown> = {};
  for (const k of META_KEYS) if (m[k] !== undefined) out[k] = m[k];
  return out;
}

/** GET /api/v1/launchers' managed launcher (hub LauncherView): never key/header/env values, only
 *  has_key / has_headers / has_env and header_names; the device scope's fields (lib/provider-scope.ts) when present. */
export interface ProviderView extends ScopeView {
  name: string;
  /** The name it shows, in any language (one added from a preset gets the provider's). */
  display_name?: string;
  kind?: "launcher" | "api";
  agent?: "claude" | "codex" | "agy" | "omp" | string;
  api?: ProviderAPI;
  base_url?: string;
  /** Base URL computers other than the Persona server's own receive (models_launchers_baseurl.go). */
  remote_base_url?: string;
  /** Per-computer Base URL overrides keyed by machine ID (models_launchers_baseurl.go). */
  machine_base_urls?: Record<string, string>;
  model?: string;
  small_model?: string;
  subagent_model?: string;
  custom_model?: string;
  custom_model_name?: string;
  custom_model_description?: string;
  args?: string[];
  has_key?: boolean;
  /** The stored key is this secret provider's reference (docs/extensions/secret-providers.md "Launcher keys"). */
  key_reference?: SecretReference;
  auth?: AuthMethod;
  models?: ProviderModel[];
  /** Full gateway catalog for the settings browser; models is the durable checked selection. */
  catalog_models?: ProviderModel[];
  model_sync?: ProviderModelSync;
  opus_model?: string;
  sonnet_model?: string;
  haiku_model?: string;
  fable_model?: string;
  subagent_force?: boolean;
  has_headers?: boolean;
  /** Configured field names only; saved values remain sealed on the hub and are never returned. */
  header_names?: string[];
  has_env?: boolean;
  proxy?: string;
  no_proxy?: string;
  timeout_ms?: number;
  compact_window?: number;
  max_context?: number;
  effort?: string;
  /** ManagedLauncher.Source: "" made by hand, "zshrc:<alias>@<machine>", "preset:<id>". */
  origin?: string;
  /** A direct API connection's "Send through": the computer whose node sends its requests; none: the hub itself. */
  via_machine?: string;
  /** The computer's own CLI (lib/local-launcher.ts) and the file it runs ("" is claude). */
  local?: boolean;
  program?: string;
}

/** One model row of step 3: numbers as typed, and what the gateway reported that the row does not show. */
export interface FormModel {
  id: string;
  name: string;
  context_window: string;
  efforts: string[];
  default_effort: string;
  checked: boolean;
  meta: ReportedMeta;
  /** Added by hand through the typed-ID row rather than from a gateway discovery; reconciliation keeps it (#22753).
   *  Serialized as ProviderModel.manual and restored by formFromView, so the protection survives save/reopen. */
  manual?: boolean;
  /** Known upstream model ID the gateway echoes back for this model when requests use a route alias (#43195). */
  reported_model: string;
  /** Set once the user manually edits or clears `reported_model` in this wizard session; prevents auto-fill from clobbering it. */
  reported_model_manual?: boolean;
}

/** One editable per-computer Base URL override row (models_launchers_baseurl.go). */
export interface MachineBaseUrlRow {
  machine_id: string;
  url: string;
}

export interface ProviderForm {
  kind: "launcher" | "api";
  agent: "claude" | "codex" | "agy" | "omp";
  api: ProviderAPI;
  /** The startup ID; left empty on a new provider, a hub with `launcher_auto_name` makes one (#5029). */
  name: string;
  /** What people see, any language; "" shows the startup ID. */
  display_name: string;
  base_url: string;
  /** Base URL computers other than the Persona server's own receive; "" clears a stored value. */
  remote_base_url: string;
  /** Per-computer Base URL overrides; kept as ordered rows so unknown/offline machine IDs stay preserved. */
  machine_base_urls: MachineBaseUrlRow[];
  /** "auto" (a hub with `launcher_auth_auto`): the connection check finds the method, `auth_found`. */
  auth: "auto" | AuthMethod;
  /** What the connection check found the gateway signs in with while `auth` is "auto"; "" until then. Cleared whenever
   *  the connection changes, and never sent as is: the probes and the save send it in place of "auto". */
  auth_found: "" | AuthMethod;
  /** What is typed for the key: a key, or with `key_by_reference` a secret provider's reference; "" keeps what is stored. */
  api_key: string;
  /** The key field takes a reference (the hub's `launcher_secret_references`). */
  key_by_reference: boolean;
  models: FormModel[];
  /** The default model: one of the checked models. */
  model: string;
  small_model: string;
  subagent_model: string;
  subagent_force: boolean;
  opus_model: string;
  sonnet_model: string;
  haiku_model: string;
  fable_model: string;
  /** Which tier models were filled in by themselves and which the user chose (lib/provider-tiers.ts); never sent. */
  tier_source: TierSource;
  /** "Name: value" a line; only sent when touched (a stored one is never shown). */
  headers: string;
  headers_touched: boolean;
  /** The provider's own environment, NAME=value a line, set last (#5953); like the headers only sent when touched. */
  env: string;
  env_touched: boolean;
  proxy: string;
  /** True once the user edits the proxy field, including changing it away and back to the masked value. */
  proxy_touched: boolean;
  no_proxy: string;
  timeout_ms: string;
  compact_window: string;
  max_context: string;
  effort: string;
  custom_model: string;
  custom_model_name: string;
  custom_model_description: string;
  args: string;
  /** Send through (kind api): a computer's id, "" the hub itself. */
  via_machine: string;
}

/** A compatible gateway's form, typed by hand (the providers the hub knows are presets, lib/launcher-presets.ts). */
export function newForm(): ProviderForm {
  return {
    kind: "launcher",
    agent: "claude",
    api: "messages",
    name: "",
    display_name: "",
    base_url: "",
    remote_base_url: "",
    machine_base_urls: [],
    // the check finds it (a hub without launcher_auth_auto takes Bearer, withoutAutoAuth)
    auth: "auto",
    auth_found: "",
    api_key: "",
    key_by_reference: false,
    models: [],
    model: "",
    small_model: "",
    subagent_model: "",
    subagent_force: false,
    opus_model: "",
    sonnet_model: "",
    haiku_model: "",
    fable_model: "",
    tier_source: {},
    headers: "",
    headers_touched: false,
    env: "",
    env_touched: false,
    proxy: "",
    proxy_touched: false,
    no_proxy: "",
    timeout_ms: "",
    compact_window: "",
    max_context: "",
    effort: "",
    custom_model: "",
    custom_model_name: "",
    custom_model_description: "",
    args: "",
    via_machine: "",
  };
}

const numText = (n?: number) => (n ? String(n) : "");

export function formModel(m: ProviderModel, checked = true): FormModel {
  return {
    id: m.id, name: m.name ?? "", context_window: numText(m.context_window), efforts: [...(m.efforts ?? [])], default_effort: m.default_effort ?? "", checked, meta: metaOf(m),
    reported_model: m.reported_model ?? "",
    // Only a persisted hand-typed marker is carried; discovered rows and older records stay without the key.
    ...(m.manual === true ? { manual: true } : {}),
  };
}


/** How a saved provider signs in: what it stores, else x-api-key (providers saved before the choice existed). */
export const storedAuth = (v: ProviderView): AuthMethod => v.auth ?? "api_key";

/** A form for a hub without `launcher_auth_auto`: "Automatic" becomes Bearer, the default for a new gateway there
 *  (gateways mostly want ANTHROPIC_AUTH_TOKEN). */
export const withoutAutoAuth = (f: ProviderForm): ProviderForm => (f.auth === "auto" ? { ...f, auth: "bearer", auth_found: "" } : f);

/** How a method is written: as the header carries it. */
export const authLabel = (m: AuthMethod) => (m === "bearer" ? "Bearer" : "x-api-key");

/** The method in use: the one chosen, or with "Automatic" the one the check found; "" while Automatic has found none. */
export const chosenAuth = (f: ProviderForm): "" | AuthMethod => (f.auth === "auto" ? f.auth_found : f.auth);

/** Whether the sign-in method matters: Claude Code (and omp) launch with the variable it picks, and the hub's own Messages
 *  calls send its header. Responses and Chat Completions always send Bearer; Codex and Antigravity launch with their
 *  own key variables (OPENAI_API_KEY, GEMINI_API_KEY), so their probes keep both headers. */
export const asksAuth = (f: Pick<ProviderForm, "kind" | "agent" | "api">): boolean =>
  f.kind === "api" ? f.api === "messages" : f.agent !== "codex" && f.agent !== "agy";

/** The form an existing provider opens with: the full gateway catalog as rows, each checked only when it is in
 *  the durable selection (v.models); the default among them even when not listed. Older servers send no
 *  catalog_models, so models doubles as the row universe and keeps the previous all-checked behavior. */
export function formFromView(v: ProviderView): ProviderForm {
  const selectedIds = new Set((v.models ?? []).map((m) => m.id));
  const savedReported = new Map<string, string>();
  for (const m of v.models ?? []) {
    if (m.id && m.reported_model) savedReported.set(m.id, m.reported_model);
  }
  if (v.model) selectedIds.add(v.model);
  const universe = v.catalog_models && v.catalog_models.length > 0 ? v.catalog_models : (v.models ?? []);
  const models: ProviderForm["models"] = [];
  const seen = new Set<string>();
  for (const m of universe) {
    if (!m.id || seen.has(m.id)) continue;
    seen.add(m.id);
    const saved = savedReported.get(m.id);
    models.push(formModel(m.reported_model || !saved ? m : { ...m, reported_model: saved }, selectedIds.has(m.id)));
  }
  // Keep selected rows the catalog omitted (hand-entered / "not listed by gateway") as checked.
  for (const m of v.models ?? []) {
    if (m.id && !seen.has(m.id)) {
      seen.add(m.id);
      models.push(formModel(m, true));
    }
  }
  if (v.model && !models.some((m) => m.id === v.model)) models.unshift(formModel({ id: v.model }, true));
  return {
    ...newForm(),
    kind: v.kind ?? "launcher",
    agent: (v.agent as ProviderForm["agent"]) || "claude",
    api: v.api ?? "messages",
    name: v.name,
    display_name: v.display_name ?? "",
    base_url: v.base_url ?? "",
    remote_base_url: v.remote_base_url ?? "",
    machine_base_urls: Object.entries(v.machine_base_urls ?? {})
      .filter(([, url]) => typeof url === "string" && url.trim() !== "")
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([machine_id, url]) => ({ machine_id, url })),
    auth: storedAuth(v),
    key_by_reference: !!v.key_reference,
    models,
    model: v.model ?? "",
    small_model: v.small_model ?? "",
    subagent_model: v.subagent_model ?? "",
    subagent_force: !!v.subagent_force,
    opus_model: v.opus_model ?? "",
    sonnet_model: v.sonnet_model ?? "",
    haiku_model: v.haiku_model ?? "",
    fable_model: v.fable_model ?? "",
    // a saved provider's tiers are its own: nothing fills them in (#4975)
    tier_source: Object.fromEntries(TIER_SLOTS.map((s) => [s, "user"])),
    proxy: v.proxy ?? "",
    proxy_touched: false,
    no_proxy: v.no_proxy ?? "",
    timeout_ms: numText(v.timeout_ms),
    compact_window: numText(v.compact_window),
    max_context: numText(v.max_context),
    effort: v.effort ?? "",
    custom_model: v.custom_model ?? "",
    custom_model_name: v.custom_model_name ?? "",
    custom_model_description: v.custom_model_description ?? "",
    via_machine: v.via_machine ?? "",
    args: (v.args ?? []).join(" "),
  };
}

/** Up to this many discovered models come checked when there were none yet; a longer list is picked by hand. */
export const AUTO_CHECK = 8;

/** Options for reconciling a re-discovery with the rows already in the form. */
export interface MergeDiscoveredOptions {
  /** Model ids the provider is bound to (default and purpose slots): kept even when the gateway no longer reports them. */
  keepIds?: string[];
  /** Reconcile/prune rows absent from the report (default true). Pass false for a partial or failed discovery that
   *  returns the models accumulated before an error, so the unreported rows are not silently dropped (#22753). */
  prune?: boolean;
}

/** Discovered models merged in: new ones added unchecked (all checked when nothing was there and the list is short),
 *  what was typed kept; what the gateway reports now replaces what a row had of it. On a complete, non-empty
 *  re-discovery the catalog is reconciled: rows of the discovered catalog that the gateway no longer reports are
 *  pruned (#22753), while hand-typed rows (`manual`) and the active bindings in `keepIds` survive. An empty report,
 *  or a partial report flagged with `prune: false`, keeps every row: a failed or partial discovery must not wipe the
 *  last known catalog. */
export function mergeDiscovered(
  models: FormModel[],
  found: ProviderModel[],
  chat = false,
  opts: MergeDiscoveredOptions = {},
): FormModel[] {
  const out = [...models];
  const first = models.length === 0 && found.length <= AUTO_CHECK;
  for (const m of found) {
    const i = out.findIndex((x) => x.id === m.id);
    if (i < 0) {
      const mismatch = chat && m.default_effort && m.efforts?.length && !m.efforts.includes(m.default_effort);
      out.push(formModel(mismatch ? { ...m, efforts: [], default_effort: "" } : m, first));
    } else {
      if (!out[i].context_window && m.context_window) {
        out[i] = { ...out[i], context_window: String(m.context_window), ...(!chat && !out[i].efforts.length ? { efforts: [...(m.efforts ?? [])] } : {}) };
      }
      const nextReported = !out[i].reported_model && !out[i].reported_model_manual && m.reported_model ? m.reported_model : out[i].reported_model;
      out[i] = { ...out[i], meta: metaOf(m), reported_model: nextReported };
    }
  }
  if (found.length === 0 || opts.prune === false) return out;
  const reported = new Set(found.map((m) => m.id));
  const keep = new Set(opts.keepIds ?? []);
  return out.filter((m) => reported.has(m.id) || m.manual === true || keep.has(m.id));
}

const WINDOW_SUFFIX_RE = /\s*(?:\[\d+(?:\.\d+)?[km]\]|\(\s*\d+(?:\.\d+)?[km]\s+context\s*\))$/i;
const trimWindow = (id: string) => id.replace(WINDOW_SUFFIX_RE, "").trim();

/** Auto-populates a model row's `reported_model` when a passing connection test echoes an upstream model ID that
 *  differs from the tested route alias (`!sameModelId`). Never overwrites a row that already has a configured value or
 *  was manually edited/cleared in this wizard session. */
export function applyTestedReportedModel(models: FormModel[], testedId: string, reportedModel?: string): FormModel[] {
  const tested = testedId.trim();
  const reported = (reportedModel ?? "").trim();
  if (!tested || !reported || sameModelId(tested, reported)) return models;
  const testedLower = tested.toLowerCase();
  const testedBase = trimWindow(tested).toLowerCase();
  let index = models.findIndex((m) => m.id.trim() === tested);
  if (index < 0) index = models.findIndex((m) => m.id.trim().toLowerCase() === testedLower);
  if (index < 0 && testedBase !== testedLower) {
    index = models.findIndex((m) => trimWindow(m.id.trim()).toLowerCase() === testedBase);
  }
  if (index < 0) return models;
  const row = models[index];
  if (row.reported_model_manual || row.reported_model.trim()) return models;
  return models.map((m, i) => (i === index ? { ...m, reported_model: reported } : m));
}

/** A model typed by hand, filled in from the hub's catalog (POST /api/v1/launchers/catalog, #4975): only what is still
 *  empty (its name, context window, thinking levels and default level), so what the user typed meanwhile stays. A Chat
 *  Completions provider takes no thinking levels. */
export function fillFromCatalog(models: FormModel[], found: ProviderModel[], chat = false): FormModel[] {
  let out = models;
  for (const m of found) {
    const i = out.findIndex((x) => x.id === m.id);
    if (i < 0) continue;
    const row = out[i];
    const patch: Partial<FormModel> = {};
    if (!row.name && m.name) patch.name = m.name;
    if (!row.context_window && m.context_window) patch.context_window = String(m.context_window);
    if (!chat && !row.efforts.length && !row.meta.no_effort && m.efforts?.length) {
      patch.efforts = [...m.efforts];
      if (!row.default_effort && m.default_effort && m.efforts.includes(m.default_effort)) patch.default_effort = m.default_effort;
    }
    if (Object.keys(patch).length) out = out.map((x, j) => (j === i ? { ...x, ...patch } : x));
  }
  return out;
}

const nonNegInt = (s: string) => s.trim() === "" || /^\d+$/.test(s.trim());

export function gatewayProblem(raw: string): string {
  const s = raw.trim();
  if (!s) return t("lib-providers.url_required");
  let u: URL;
  try {
    u = new URL(s);
  } catch {
    return t("lib-providers.url_scheme");
  }
  if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.host) return t("lib-providers.url_scheme");
  if (u.username || u.password || u.search || u.hash) return t("lib-providers.url_extras");
  return "";
}

/** True when `raw` is an http(s) address pointing at this computer's own loopback interface
 *  (localhost, *.localhost, 127.0.0.0/8, ::1), matching server `loopbackBase` in models_launchers_baseurl.go. */
export function isLoopbackBaseUrl(raw: string): boolean {
  const s = raw.trim();
  if (!s) return false;
  let u: URL;
  try {
    u = new URL(s);
  } catch {
    return false;
  }
  if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.host) return false;
  const host = u.hostname.replace(/^\[|\]$/g, "").replace(/\.$/, "").toLowerCase();
  if (!host) return false;
  if (host === "localhost" || host.endsWith(".localhost")) return true;
  if (host === "::1" || /^::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}$/.test(host)) return true;
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (v4) {
    const octets = v4.slice(1).map(Number);
    if (octets.every((n) => n >= 0 && n <= 255) && octets[0] === 127) return true;
  }
  return false;
}

/** Whether the form has any configured remote URL or per-computer override row (including half-edited rows). */
export function hasConfiguredRemoteBaseUrls(f: Pick<ProviderForm, "remote_base_url" | "machine_base_urls">): boolean {
  return !!f.remote_base_url.trim() || f.machine_base_urls.some((row) => !!row.machine_id.trim() || !!row.url.trim());
}

/** Whether the form provides at least one usable cross-computer address (either remote_base_url or a complete machine row). */
export function hasEffectiveRemoteBaseUrls(f: Pick<ProviderForm, "remote_base_url" | "machine_base_urls">): boolean {
  return !!f.remote_base_url.trim() || f.machine_base_urls.some((row) => !!row.machine_id.trim() && !!row.url.trim());
}

/** Launchers and Messages direct API providers can be delivered to remote computers; Responses/Chat direct APIs run on the server unless already configured. */
export function supportsRemoteBaseUrls(f: Pick<ProviderForm, "kind" | "api" | "remote_base_url" | "machine_base_urls">): boolean {
  return f.kind !== "api" || f.api === "messages" || hasConfiguredRemoteBaseUrls(f);
}

/** True when a loopback main URL still lacks any cross-computer address and warrants plain-language guidance. */
export function needsLoopbackRemoteHint(f: Pick<ProviderForm, "kind" | "api" | "base_url" | "remote_base_url" | "machine_base_urls">): boolean {
  return supportsRemoteBaseUrls(f) && isLoopbackBaseUrl(f.base_url) && !hasEffectiveRemoteBaseUrls(f);
}

export function remoteBaseUrlProblem(raw: string): string {
  if (!raw.trim()) return "";
  return gatewayProblem(raw);
}

export interface MachineBaseUrlRowProblem {
  machine: string;
  url: string;
}

/** Validates per-computer Base URL rows: non-empty computer ID, unique computer IDs, and valid http(s) URLs.
 *  Emptying the URL of an already-saved machine ID (`savedIds`) is allowed and clears that override on save. */
export function machineBaseUrlProblems(rows: MachineBaseUrlRow[], savedIds?: ReadonlySet<string>): MachineBaseUrlRowProblem[] {
  const counts = new Map<string, number>();
  for (const row of rows) {
    const id = row.machine_id.trim();
    if (id) counts.set(id, (counts.get(id) ?? 0) + 1);
  }
  return rows.map((row) => {
    const id = row.machine_id.trim();
    const url = row.url.trim();
    const machine = !id
      ? t("lib-providers.machine_url_pick_machine")
      : (counts.get(id) ?? 0) > 1
        ? t("lib-providers.machine_url_duplicate")
        : "";
    const urlProblem = !url
      ? id && savedIds?.has(id)
        ? ""
        : t("lib-providers.url_required")
      : gatewayProblem(url);
    return { machine, url: urlProblem };
  });
}

export function machineBaseUrlsProblem(rows: MachineBaseUrlRow[], savedIds?: ReadonlySet<string>): string {
  for (const p of machineBaseUrlProblems(rows, savedIds)) {
    if (p.machine) return p.machine;
    if (p.url) return p.url;
  }
  return "";
}

const HEADER_NAME = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/;
const RESERVED_HEADERS = new Set([
  "host", "content-length", "content-type", "authorization", "x-api-key", "anthropic-version",
  "accept", "accept-encoding", "connection", "transfer-encoding", "proxy-authorization", "trailer", "upgrade",
]);

export function headersProblem(raw: string): string {
  const lines = raw.split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].trim();
    if (!line) continue;
    const at = line.indexOf(":");
    const name = at < 0 ? "" : line.slice(0, at).trim();
    const value = at < 0 ? "" : line.slice(at + 1).trim();
    if (!HEADER_NAME.test(name) || /[\x00-\x08\x0a-\x1f\x7f]/.test(value)) return t("lib-providers.header_line", { line: i + 1 });
    if (RESERVED_HEADERS.has(name.toLowerCase())) return t("lib-providers.header_reserved", { name });
  }
  return "";
}

/** The settings-providerwizard key that explains this runtime's real header channel or its limitation. */
export function headerRuntimeHint(f: Pick<ProviderForm, "kind" | "agent" | "api" | "base_url">): string {
  if (f.kind === "api") return "headers_runtime_direct";
  if (f.agent === "codex") return "headers_runtime_codex";
  if (f.agent === "agy") return "headers_runtime_agy";
  if (f.agent === "omp") return "headers_runtime_omp";
  return "headers_runtime_claude";
}

function runtimeHeadersSupported(f: Pick<ProviderForm, "kind" | "agent" | "api" | "base_url">): boolean {
  if (f.kind === "api" || f.agent === "codex" || f.agent === "claude" || !f.agent) return true;
  if (f.agent !== "omp" || f.api !== "messages") return false;
  try {
    return new URL(f.base_url).hostname.toLowerCase() !== "api.anthropic.com";
  } catch {
    return true; // the URL's own validation reports the malformed address
  }
}

/** Structural or runtime support errors that keep checks, Next and Save from silently dropping a configured header. */
export function requestHeaderProblem(f: ProviderForm, hadHeaders = false): string {
  if (f.headers_touched) {
    const problem = headersProblem(f.headers);
    if (problem) return problem;
  }
  const configured = f.headers_touched ? !!f.headers.trim() : hadHeaders;
  if (!configured || runtimeHeadersSupported(f)) return "";
  return t(`settings-providerwizard.${headerRuntimeHint(f)}`);
}

/** The hub keeps at most this many variables in a provider's environment (checkEnv); an import leaves the rest out as `limit`. */
const ENV_LIMIT = 50;

/** The hub's checkEnv (and the node's reading of it): NAME=value a line, "export " before it is fine, a line starting
 *  with # is a comment, at most ENV_LIMIT. */
export function envProblem(raw: string): string {
  const lines = raw.split("\n");
  let count = 0;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].replace(/^[\s\uFEFF]+|[\s\uFEFF]+$/g, "");
    if (!line || line.startsWith("#")) continue;
    const rest = line.replace(/^export\s+/, "");
    const at = rest.indexOf("=");
    const name = at < 0 ? "" : rest.slice(0, at).trim();
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return t("lib-providers.env_line", { line: i + 1 });
    if (++count > ENV_LIMIT) return t("lib-providers.env_limit");
  }
  return "";
}

export function proxyProblem(raw: string): string {
  const s = raw.trim();
  if (!s) return "";
  try {
    const u = new URL(s);
    if (["http:", "https:", "socks5:", "socks5h:"].includes(u.protocol) && u.host) return "";
  } catch {
    /* falls through */
  }
  return t("lib-providers.proxy_scheme");
}

/** What keeps each step from going on ("" when it can): the same rules the hub checks (launchers.go), said earlier. */
export interface FormProblems {
  /** The names, the address and the key: what keeps "Next" and "Save" from going on. */
  connect: string;
  /** Only the address and the key: what keeps "Test connection" and "Fetch models" from running. The names play no
   *  part in reaching the gateway, so they never block them (#4881). */
  reach: string;
  models: string;
  advanced: string;
}

/** The Connect step's fields that can keep it from going on. */
export type ConnectField = "display_name" | "name" | "base_url" | "api_key" | "remote_base_url" | "machine_base_urls";

/** What is wrong with each of the Connect step's fields, in the order formProblems says them ("" when fine): Next shows
 *  each by its own field (audit item 19), not as one line under the step. */
export function connectProblems(
  f: ProviderForm,
  isNew: boolean,
  hadKey = false,
  autoName = false,
  savedMachineUrlIds?: ReadonlySet<string>,
  remoteBaseUrls = true,
): Record<ConnectField, string> {
  const requiresUrlAndKey = f.kind === "api" || !f.agent || f.agent === "claude";
  return {
    display_name: displayNameProblem(f.display_name),
    name: (!f.name.trim() && !autoName && t("lib-providers.name_required")) || (isNew && launcherNameProblem(f.name)) || "",
    base_url: ((requiresUrlAndKey || f.base_url.trim() !== "") && gatewayProblem(f.base_url)) || "",
    api_key: (requiresUrlAndKey && !f.api_key.trim() && (isNew || !hadKey) && t("lib-providers.key_required")) || "",
    // Hidden on a hub without the capability: its validation must not block saving a provider there.
    remote_base_url: remoteBaseUrls ? remoteBaseUrlProblem(f.remote_base_url) : "",
    machine_base_urls: remoteBaseUrls ? machineBaseUrlsProblem(f.machine_base_urls, savedMachineUrlIds) : "",
  };
}

/** The first of the Connect step's fields with something wrong, the one Next takes the focus to; null: none. */
export function firstConnectProblem(problems: Record<ConnectField, string>): ConnectField | null {
  return (["display_name", "name", "base_url", "api_key", "remote_base_url", "machine_base_urls"] as const).find((k) => problems[k]) ?? null;
}

/** `autoName`: the hub makes up a new provider's startup ID when none is typed (`launcher_auto_name`, #5029); an older
 *  hub needs one. */
export function formProblems(
  f: ProviderForm,
  isNew: boolean,
  hadKey = false,
  autoName = false,
  hadHeaders = false,
  savedMachineUrlIds?: ReadonlySet<string>,
  remoteBaseUrls = true,
): FormProblems {
  const fields = connectProblems(f, isNew, hadKey, autoName, savedMachineUrlIds, remoteBaseUrls);
  const reach = fields.base_url || fields.api_key || requestHeaderProblem(f, hadHeaders);
  const connect = fields.display_name || fields.name || reach || fields.remote_base_url || fields.machine_base_urls;

  const chat = f.kind === "api" && f.api === "chat";
  let models = "";
  const checked = f.models.filter((m) => m.checked);
  const ids = new Set<string>();
  for (const m of checked) {
    const id = m.id.trim();
    if (!id) models = t("lib-providers.model_no_id");
    else if (ids.has(id)) models = t("lib-providers.model_duplicate", { id });
    else if (!nonNegInt(m.context_window)) models = t("lib-providers.model_context_int", { id });
    else if (m.default_effort && m.efforts.length > 0 && !m.efforts.includes(m.default_effort)) models = t("lib-providers.model_effort_unsupported", { id });
    else if (m.reported_model) models = reportedModelProblem(id, m.reported_model);
    if (models) break;
    ids.add(id);
  }
  if (!models && !f.model.trim()) models = checked.length ? t("lib-providers.pick_default") : t("lib-providers.add_model");
  else if (!models && !ids.has(f.model.trim())) models = t("lib-providers.default_unchecked");

  const advanced =
    (!chat && f.env_touched && envProblem(f.env)) ||
    proxyProblem(f.proxy) ||
    (!chat && !nonNegInt(f.timeout_ms) && t("lib-providers.timeout_int")) ||
    (!chat && !nonNegInt(f.compact_window) && t("lib-providers.compact_int")) ||
    (!chat && !nonNegInt(f.max_context) && t("lib-providers.max_context_int")) ||
    (f.kind !== "api" && f.args.split(/\s+/).some((a) => a && !a.startsWith("-")) && t("lib-providers.args_dash")) ||
    "";
  return { connect, reach, models, advanced };
}

/** What a provider is called when its display name is left empty, for the field's placeholder: its startup ID (typed,
 *  or a saved one's), else, when the hub makes the ID up, the address's host, which the hub names it after (#5029); ""
 *  while neither is known. */
export function fallbackTitle(f: ProviderForm, autoName: boolean): string {
  const id = f.name.trim();
  if (id || !autoName || gatewayProblem(f.base_url)) return id;
  // as the hub's gatewayHost reads it: no port, no IPv6 brackets, lower case
  return new URL(f.base_url.trim()).hostname.replace(/^\[|\]$/g, "").toLowerCase();
}

/** Whether the Connect step checks the connection by itself (fetches the models, then tests one): a valid address and a
 *  key that looks whole (typed, or the stored one when editing). A saved provider is checked only once its address, key
 *  or sign-in method differs from what is stored (choosing Automatic does: it checks which one works, #5329), so opening
 *  it sends nothing (#4881). */
export function autoCheckable(f: ProviderForm, old: ProviderView | null): boolean {
  if (!f.base_url.trim() || gatewayProblem(f.base_url) || referencePending(f) || requestHeaderProblem(f, !!old?.has_headers)) return false;
  const key = f.api_key.trim();
  if (key && !testableKey(key)) return false;
  if (!old) return !!key;
  if (!key && !old.has_key) return false;
  if (f.headers_touched) return true;
  return !!key || f.base_url.trim() !== (old.base_url ?? "").trim() || f.auth !== storedAuth(old);
}

const int = (s: string) => (s.trim() ? parseInt(s.trim(), 10) : 0);

const MAX_REPORTED_MODEL = 256;

function reportedModelProblem(id: string, raw: string): string {
  for (let i = 0; i < raw.length; i++) {
    const code = raw.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) return t("lib-providers.model_reported_invalid", { id, max: MAX_REPORTED_MODEL });
  }
  if ([...raw.trim()].length > MAX_REPORTED_MODEL) return t("lib-providers.model_reported_invalid", { id, max: MAX_REPORTED_MODEL });
  return "";
}

function modelsOf(f: ProviderForm, previousReportedIds?: ReadonlySet<string>): ProviderModel[] {
  return f.models
    .filter((m) => m.checked && m.id.trim())
    .map((m) => {
      const id = m.id.trim();
      const out: ProviderModel = { id };
      if (m.name.trim()) out.name = m.name.trim();
      if (int(m.context_window)) out.context_window = int(m.context_window);
      if (m.efforts.length) out.efforts = [...m.efforts];
      if (m.default_effort) out.default_effort = m.default_effort;
      const reported = m.reported_model.trim();
      // Name reported_model when set, or explicitly as "" when clearing a previously saved value so the hub clears it
      // while omitting the key for rows that never used it.
      if (reported) out.reported_model = reported;
      else if (previousReportedIds?.has(id)) out.reported_model = "";
      // The provenance marker rides the model list to the hub and back (proto.ProviderModel.Manual).
      if (m.manual === true) out.manual = true;
      return { ...out, ...metaOf(m.meta), no_effort: !!m.meta.no_effort };
    });
}

const sameJSON = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

/** #2455's fields as the hub takes them (the pointer ones: left out keeps what is stored). */
function extraFields(f: ProviderForm, previousReportedIds?: ReadonlySet<string>): Record<string, unknown> {
  return {
    models: modelsOf(f, previousReportedIds),
    opus_model: f.opus_model.trim(),
    sonnet_model: f.sonnet_model.trim(),
    haiku_model: f.haiku_model.trim(),
    fable_model: f.fable_model.trim(),
    subagent_force: f.subagent_force,
    proxy: f.proxy.trim(),
    no_proxy: f.no_proxy.trim(),
    timeout_ms: int(f.timeout_ms),
    compact_window: int(f.compact_window),
    max_context: int(f.max_context),
    effort: f.effort,
  };
}

/** Explicit clears for settings a Chat provider cannot use for model launches. HTTP routing stays supported. */
export function legacyChatClears(v: ProviderView | null): Record<string, string | number | boolean> {
  if (!v || v.kind !== "api" || v.api !== "chat") return {};
  const clears: Record<string, string | number | boolean> = {};
  if (v.has_env) clears.env = "";
  for (const key of ["opus_model", "sonnet_model", "haiku_model", "fable_model"] as const) {
    if (v[key]) clears[key] = "";
  }
  for (const key of ["timeout_ms", "compact_window", "max_context"] as const) {
    if (v[key]) clears[key] = 0;
  }
  if (v.subagent_force) clears.subagent_force = false;
  return clears;
}

/** POST / PUT /api/v1/launchers' body. The base fields always go (the hub replaces them), the display name too ("" on a
 *  PUT clears it; on a POST with no startup ID the hub names it after the address, #5029); #2455's fields on a PUT only
 *  when they changed from `old` (left out keeps what is stored), the headers and the environment only when touched (""
 *  clears them), the key only when typed. */
export function providerBody(
  f: ProviderForm,
  old: ProviderView | null,
  clearLegacyChat = false,
  remoteBaseUrls = true,
): Record<string, unknown> {
  const api = f.kind === "api";
  const chat = api && f.api === "chat";
  const openAI = api && (f.api === "responses" || f.api === "chat");
  const body: Record<string, unknown> = {
    // empty: the hub makes the startup ID up (launcher_auto_name)
    name: f.name.trim(),
    display_name: f.display_name.trim(),
    kind: f.kind,
    ...(f.kind !== "api" && f.agent && f.agent !== "claude" ? { agent: f.agent } : {}),
    // Engine launchers do not show the protocol picker, so map the runtime to
    // its wire protocol here: Codex speaks Responses; the others use Messages.
    api: api ? f.api : f.agent === "codex" ? "responses" : "messages",
    base_url: f.base_url.trim(),
    model: f.model.trim(),
    small_model: api ? "" : f.small_model.trim(),
    subagent_model: api ? "" : f.subagent_model.trim(),
    custom_model: api ? "" : f.custom_model.trim(),
    custom_model_name: api ? "" : f.custom_model_name.trim(),
    custom_model_description: api ? "" : f.custom_model_description.trim(),
    args: api ? [] : f.args.split(/\s+/).filter(Boolean),
    // never "auto": what the check found, else Bearer for a new gateway (the old default) or what is stored
    auth: openAI ? "api_key" : chosenAuth(f) || (old ? storedAuth(old) : "bearer"),
  };
  if (f.api_key.trim()) body[f.key_by_reference ? "api_key_reference" : "api_key"] = f.api_key.trim();
  const previousReportedIds = old
    ? new Set((old.models ?? []).filter((m) => m.id && m.reported_model?.trim()).map((m) => m.id.trim()))
    : undefined;
  const extra = extraFields(f, previousReportedIds);
  const before = old && extraFields(formFromView(old));
  for (const [k, v] of Object.entries(extra)) {
    if (chat && ["timeout_ms", "compact_window", "max_context", "opus_model", "sonnet_model", "haiku_model", "fable_model", "subagent_force"].includes(k)) continue;
    if (before ? !sameJSON(before[k], v) : v !== "" && v !== 0 && v !== false && !(Array.isArray(v) && v.length === 0)) body[k] = v;
  }
  if (f.headers_touched) body.headers = f.headers.trim();
  if (f.proxy_touched) {
    // The final value may equal the masked view value after an edit away and back. Send it explicitly with the
    // touched flag so the hub replaces the stored historical userinfo instead of treating it as an unchanged echo.
    body.proxy = f.proxy.trim();
    body.proxy_changed = true;
  }
  if (!chat && f.env_touched) body.env = f.env.replace(/\s+$/, ""); // the start kept: the hub's line numbers match the box
  // The hub migrates affected purpose aliases in the same transaction as these clears.
  if (chat && clearLegacyChat) Object.assign(body, legacyChatClears(old));
  if (api && f.via_machine !== (old?.via_machine ?? "")) body.via_machine = f.via_machine;
  // Only offer the tiered cross-computer URLs on a hub that advertises launcher_remote_base_urls. An older hub
  // silently ignores both fields: leave them out of the body so an edit cannot wipe stored values by omission.
  if (remoteBaseUrls) {
    const nextRemote = f.remote_base_url.trim();
    const prevRemote = (old?.remote_base_url ?? "").trim();
    if (old ? nextRemote !== prevRemote : nextRemote !== "") body.remote_base_url = nextRemote;
    const nextMachineUrls: Record<string, string> = {};
    for (const row of f.machine_base_urls) {
      const id = row.machine_id.trim();
      const url = row.url.trim();
      if (id && url) nextMachineUrls[id] = url;
    }
    if (old) {
      const prevMachineUrls = old.machine_base_urls ?? {};
      const patch: Record<string, string> = {};
      for (const [id, url] of Object.entries(nextMachineUrls)) {
        if (url !== (prevMachineUrls[id] ?? "").trim()) patch[id] = url;
      }
      for (const [id, prevUrl] of Object.entries(prevMachineUrls)) {
        if ((prevUrl ?? "").trim() && !(id in nextMachineUrls)) patch[id] = "";
      }
      if (Object.keys(patch).length > 0) body.machine_base_urls = patch;
    } else if (Object.keys(nextMachineUrls).length > 0) {
      body.machine_base_urls = nextMachineUrls;
    }
  }
  return body;
}

/** POST /api/v1/launchers/test and /discover's body: by name when editing (the stored key and headers), what is typed over it.
 *  A reference is never sent: the probe would hand its value to the address in the request (`referencePending`).
 *  "Automatic" asks the hub to find the method until the check found it, then sends that one. */
export function probeBody(f: ProviderForm, stored: string | null, model?: string): Record<string, unknown> {
  const b: Record<string, unknown> = { base_url: f.base_url.trim(), api: f.api };
  if (asksAuth(f)) b.auth = chosenAuth(f) || "auto";
  if (stored) b.name = stored;
  // the protocol a gateway's capability report is asked about follows the agent (a Codex launcher's api is messages);
  // always named, so a stored provider's agent never stands in for the one the form has now
  b.agent = f.kind === "api" ? "" : f.agent;
  if (f.api_key.trim() && !f.key_by_reference) b.api_key = f.api_key.trim();
  if (f.headers_touched) b.headers = f.headers.trim();
  if (f.kind === "api" && (stored || f.proxy.trim() || f.no_proxy.trim())) {
    // Draft routing must match what Save stores; for an existing provider these explicit values also clear old ones.
    b.proxy = f.proxy.trim();
    b.no_proxy = f.no_proxy.trim();
  }
  if (model !== undefined) b.model = model;
  if (model !== undefined) b.effort = f.effort.trim();
  if (f.kind === "api") b.via_machine = f.via_machine; // tested from where it will be sent
  return b;
}

/** A reference is typed that is not saved yet: the connection test and the model list wait for the save, which checks
 *  that it resolves (the stored provider is then probed by name). */
export function referencePending(f: Pick<ProviderForm, "api_key" | "key_by_reference">): boolean {
  return f.key_by_reference && !!f.api_key.trim();
}

export interface TestResult {
  ok: boolean;
  ms: number;
  model?: string;
  /** Upstream echoed model ID observed during a passing connection test (#43195). */
  reported_model?: string;
  error?: string;
  /** What the hub recognised (`region_blocked`: the provider does not serve this region, #4482); the text is `error`. */
  code?: string;
  /** A passing test sent with `auth: "auto"`: the method the gateway took (#5329). */
  auth?: AuthMethod;
}

export const testText = (r: TestResult) => (r.ok ? t("lib-providers.test_ok", { ms: r.ms }) : r.error || t("lib-providers.test_failed"));

/** The model "Test connection" asks with: the default, else the first checked, else the first listed. */
export const testModel = (f: ProviderForm) => f.model.trim() || f.models.find((m) => m.checked)?.id || f.models[0]?.id || "";

// ── Import from a computer's aliases ────────────────────────

/** Why an alias's variable is not carried into the new provider's environment (the hub's rules, docs/integrations/launchers.md). */
export type SkipReason = "credential" | "shell" | "computer" | "limit";
/** What hiding an alias after the import would do: `ok` hides it, `in_use` / `elsewhere` keep it (with why), `none` has nothing to hide. */
export type HideCheck = "ok" | "in_use" | "elsewhere" | "none";

/** One alias of an imported group: the file it came from and whether it can be hidden once imported. */
export interface ImportSource {
  alias: string;
  /** "~/.zshrc", "~/.bashrc", "~/.bash_aliases". */
  file: string;
  hide: HideCheck;
  /** in_use: plain names of what uses it (a purpose, a scheduled task, a profile). */
  uses?: string[];
  /** elsewhere: the computers where the new provider would not stand in for it. */
  elsewhere?: string[];
}

/** GET /api/v1/launchers/import's provider: the aliases on one URL and key (no key, no headers, no variable values). */
export interface ImportedProvider extends Omit<ProviderView, "origin"> {
  aliases: string[];
  existing?: string;
  /** One that will be created (no `existing`) under another name than `name`: an alias Persona already lists makes the hub
   *  save "<alias>-2". `name` stays what POST takes. */
  create_as?: string;
  source?: string;
  /** Names of the variables that go into the provider's environment, sorted. */
  env_names?: string[];
  /** The alias's variables that are left out, and why. */
  skipped_env?: { name: string; reason: SkipReason | string }[];
  /** One per alias, in `aliases` order (absent from older hubs). */
  sources?: ImportSource[];
  /** Settings other than the model its aliases set differently (tiers, effort, args, limits, proxy, headers, env, auth, custom_model). */
  differs?: string[];
  /** Two or more aliases: what each becomes as a provider of its own. */
  variants?: ImportedProvider[];
}

/** POST /api/v1/launchers/import's answer. */
export interface ImportResult {
  created?: string[];
  updated?: string[];
  hidden?: string[];
  kept?: Omit<ImportSource, "file">[];
}

export interface ImportRow {
  /** What the row is called: the name a group made one provider is saved under, else the group's own. */
  name: string;
  host: string;
  models: string;
  aliases: string;
  /** "Merge into xx", "New", or how many providers a split group makes. */
  action: string;
  merge: boolean;
}

export const hostOf = (u?: string) => (u ? urlHost(u) : "");
/** Names in a line: aliases, variables, headers. */
export const names = (xs: string[]) => xs.join(t("lib-providers.alias_separator"));

/** The group asks "A provider for each alias" / "One provider": its aliases set more than the model differently. */
export const importCanSplit = (p: ImportedProvider) => !!p.differs?.length && (p.variants?.length ?? 0) > 1;

/** The providers a group becomes: its variants when split, else the group itself. */
export const importOutcome = (p: ImportedProvider, split: boolean) => (split && importCanSplit(p) ? p.variants! : [p]);

/** The name a provider of the import is saved under. */
export const importCreates = (p: ImportedProvider) => p.create_as || p.name;

export function importRow(p: ImportedProvider, split = false): ImportRow {
  const n = new Set([...(p.models ?? []).map((m) => m.id), ...(p.model ? [p.model] : [])]).size;
  const parts = split && importCanSplit(p);
  return {
    name: parts ? p.name : importCreates(p),
    host: hostOf(p.base_url) || t("lib-providers.official_host"),
    models: t("lib-providers.model_count", { count: n }),
    aliases: names(p.aliases ?? []),
    action: parts ? t("lib-providers.split_count", { count: p.variants!.length }) : p.existing ? t("lib-providers.merge_into", { name: p.existing }) : t("lib-providers.create"),
    merge: !parts && !!p.existing,
  };
}

/** Where the aliases came from, a line per file ("From a, b in ~/.zshrc"); an older hub names no file. */
export function importFrom(p: ImportedProvider): string[] {
  if (!p.sources?.length) return p.aliases?.length ? [t("lib-providers.from_aliases", { aliases: names(p.aliases) })] : [];
  const files = new Map<string, string[]>();
  for (const s of p.sources) files.set(s.file, [...(files.get(s.file) ?? []), s.alias]);
  return [...files].map(([file, aliases]) => t("lib-providers.from_file", { aliases: names(aliases), file }));
}

/** The variables the provider brings along, or "" when none. */
export const importBrings = (p: Pick<ImportedProvider, "env_names">) => (p.env_names?.length ? t("lib-providers.brings", { names: names(p.env_names) }) : "");

const SKIP_ORDER = ["credential", "shell", "computer", "limit"];

/** Names left out grouped by why: the reasons of `order` that have any, in that order, then "other" for the unknown ones. */
export function byReason(items: readonly { name: string; reason: string }[], order: readonly string[]): [string, string[]][] {
  const by = new Map<string, string[]>();
  for (const s of items) {
    const reason = order.includes(s.reason) ? s.reason : "other";
    by.set(reason, [...(by.get(reason) ?? []), s.name]);
  }
  return [...order, "other"].filter((r) => by.has(r)).map((r) => [r, by.get(r)!]);
}

/** The variables left out, a line per reason in plain words; an unknown reason reads as the generic one. */
export function importLeftOut(p: Pick<ImportedProvider, "skipped_env">): string[] {
  return byReason(p.skipped_env ?? [], SKIP_ORDER).map(([r, list]) => t(`lib-providers.left_out_${r}`, { names: names(list), max: ENV_LIMIT }));
}

const DIFFERS = ["tiers", "effort", "args", "limits", "proxy", "headers", "env", "auth", "custom_model"];

/** What the group's aliases set differently ("These aliases set the tier models and proxy differently."), or "". */
export function importDiffers(p: ImportedProvider): string {
  if (!p.differs?.length) return "";
  const what = p.differs.map((d) => (DIFFERS.includes(d) ? t(`lib-providers.differs_${d}`) : d));
  return t("lib-providers.differs", { what: formatList(what) });
}

/** The providers the picked groups become (importOutcome). */
const pickedOutcomes = (list: ImportedProvider[], picked: Set<string>, split: Set<string>) =>
  list.filter((p) => picked.has(p.name)).flatMap((p) => importOutcome(p, split.has(p.name)));

/** The sources the hide row speaks for: the picked groups', each as the provider it lands in (a split group's variants). */
export const importSources = (list: ImportedProvider[], picked: Set<string>, split: Set<string>): ImportSource[] =>
  pickedOutcomes(list, picked, split).flatMap((x) => x.sources ?? []);

/** Whether the import really merges into a provider that is there: a picked group that lands in one, or a variant of a
 *  split one that does. */
export const importMerges = (list: ImportedProvider[], picked: Set<string>, split: Set<string>) =>
  pickedOutcomes(list, picked, split).some((x) => !!x.existing);

/** How many providers the import makes or merges into: a split group counts each alias. */
export const importCount = (list: ImportedProvider[], picked: Set<string>, split: Set<string>) => pickedOutcomes(list, picked, split).length;

/** Why an alias stays when the imported ones are hidden. */
export function importStays(s: Omit<ImportSource, "file">): string {
  if (s.hide === "in_use" && s.uses?.length) return t("lib-providers.stays_in_use", { alias: s.alias, uses: formatList(s.uses) });
  if (s.hide === "elsewhere" && s.elsewhere?.length) return t("lib-providers.stays_elsewhere", { alias: s.alias, computers: formatList(s.elsewhere) });
  return t("lib-providers.stays", { alias: s.alias });
}

export const importSummary = (r: ImportResult) => {
  const counts = { created: r.created?.length ?? 0, updated: r.updated?.length ?? 0 };
  if (!r.hidden?.length && !r.kept?.length) return t("lib-providers.import_summary", counts);
  return t("lib-providers.import_summary_hide", { ...counts, hidden: r.hidden?.length ?? 0, kept: r.kept?.length ?? 0 });
};

/** What a failed import says: the two cases the hub names, otherwise its message. */
export function importErrorText(e: unknown): string {
  if (e instanceof ApiError && e.status === 409 && e.code === "node_outdated") return t("lib-providers.node_outdated");
  if (e instanceof ApiError && e.status === 503 && e.code === "offline") return t("lib-providers.offline");
  return errorText(e);
}
