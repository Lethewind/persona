// Manager-owned extension metadata and settings APIs (docs/extensions/extension-settings.md).
// Configuration is schema-backed and secrets are write-only. Lifecycle management is host-owned;
// market installation and consent flows live in extension-market.ts.
import { api, ApiError, enc } from "./api";
import type { Machine } from "./types";
import { placeOf, type UIPlace } from "./extension-ui";
import { extRoot, listOf } from "./extension-api";
import { refreshExtensionPlaces } from "./extension-slots";
import { EXTENSIONS_CHANGED } from "./extension-prompts";
import type { Contribution, DependencyState, PackMember } from "./extension-model";
import type { ExtensionAuth, ExtensionTool } from "./extension-auth";
import type { Platform, SetupGuideSpec, SetupGuideStep } from "./extension-wire";
import type { ExtensionScheduleView } from "./extension-schedules-wire";
import { clock } from "./format";
import type { SecretReference } from "./secret-reference";
import type { ScopedAssistantClient } from "./scoped-assistant-api";
import { itemHeaders } from "./manager-choice";
import { t } from "../i18n";

export type Json = string | number | boolean | null | Json[] | { [k: string]: Json };
export type JsonObject = { [k: string]: Json };

/** One of GET /api/v1/extensions. */
export interface HubExtension {
  /** The manager whose extension it is, in the hub's merged list (docs/protocol/protocol.md "Per-manager routing"); none: the default. */
  manager?: string;
  id: string;
  name: string;
  kind: string;
  /** disabled | needs_setup | incompatible | stopped | starting | running | error */
  status: string;
  error?: string;
  version?: string;
  /** builtin | hub.json | installed */
  source?: string;
  enabled?: boolean;
  description?: string;
  /** Client platforms supported by the installed release's UI. Omitted means all. */
  clients?: Platform[];
  /** Public catalog artwork: absolute HTTPS without URL credentials; absent on older hubs. */
  icon_url?: string;
  /** Cumulative package downloads across all versions, not users or Persona installations. Explicit zero is meaningful. */
  downloads?: number;
  /** When the package-download statistics were last updated. */
  downloads_updated_at?: string;
  /** The extension points it contributes to, with the ids. */
  contributes?: Record<string, string[]>;
  /** What it still needs before it runs, in words. */
  needs_setup?: string[];
  warnings?: string[];
  /** An extension from a market (a hub with plugin_auto_upgrade): its own auto-upgrade switch, its newer version and what
   *  happened last with an upgrade (docs/extensions/extensions.md "Auto-upgrade"). */
  auto_upgrade?: boolean;
  /** Why its own switch does not apply now (the switch is kept either way): "market_removed" once its market is no longer
   *  registered, "disabled" while the extension is off. */
  auto_upgrade_paused?: string;
  /** The market it upgrades from, kept after that market is removed (a hub from before it: none, though `auto_upgrade` is set). */
  market?: string;
  upgrade?: ExtensionUpgrade;
  upgrade_note?: ExtensionUpgradeNote;
  /** An extension with a program on computers: how that program is on each machine it is switched on for. */
  nodes?: ExtensionNodeState[];
  /** How that program is across all its machines, aggregated by the hub; the status follows it while the hub's own
   *  process is idle, so a node-only extension does not say "stopped" while it runs on every machine. */
  node_status?: NodeStatusSummary;
  /** An installed extension's sandbox and its connections through the hub's egress proxy (hub extension_sandbox.go). */
  sandbox?: ExtensionSandbox;
  /** An extension one signs in to (hub extension_auth, #4507): its state as the hub last knew it. */
  auth?: ExtensionAuth;
  /** The command-line programs this version uses. */
  tools?: ExtensionTool[];
  /** An extension running on its own that the hub reaches on its sockets (a `remote:` install): how it is connected. */
  attached?: ExtensionAttached;
}

/** How an attached extension is connected (docs/extensions/extensions.md "Attached extensions"). */
export interface ExtensionAttached {
  online: boolean;
  /** When it came online or went offline; none while it is switched off or nothing needs it. */
  since?: string;
  /** Why it is offline, also while its status is still `starting` (the hub waits 30 seconds before it says `error`). */
  error?: string;
  /** The version the program says it is, when that is not the approved `version`: it is not used until approved. */
  version?: string;
}

/** Whether an installed extension runs isolated, and what it reached through the egress proxy (Android ExtensionSandbox). */
export interface ExtensionSandbox {
  /** It runs in a sandbox, or would: `active` says whether the sandbox is in effect on the hub's machine, `why` why not. */
  enabled: boolean;
  default?: boolean;
  chosen?: boolean;
  active: boolean;
  why?: string;
  trusted?: boolean;
  /** recent_denied: the last different hosts the proxy refused, the latest first (#5697). */
  egress?: { allowed: number; denied: number; last_denied?: string; denied_at?: string; recent_denied?: { target: string; count: number; at: string }[] };
  /** The hosts the owner allowed it in /admin (#5697): no port is any port. */
  owner_allowed?: { host: string; port?: string; at?: string }[];
}

/** The sandbox's state in words: in effect, asked for but not in effect, or off (Android ExtensionModelText.sandbox). */
export function sandboxState(s: ExtensionSandbox): string {
  if (s.active) return t("lib-extensions.sandbox_active");
  return t(s.enabled ? "lib-extensions.sandbox_inactive" : "lib-extensions.sandbox_off");
}

/** The channel an extension contributes (its first `channel` id), whose page is where it is bound. */
export function channelOf(p: Pick<HubExtension, "contributes">): string | null {
  return p.contributes?.channel?.find((id) => id.trim() !== "") ?? null;
}

/** An extension's program on one machine (docs/extensions/extensions.md "Programs running on computers"). */
export interface ExtensionNodeState {
  machine_id: string;
  version?: string;
  /** running | starting | stopped | error | missing | lease_expired | offline | outdated */
  state: string;
  error?: string;
}

/** The hub's aggregate of an extension's node program across its machines (Go ExtensionNodeStatusView). */
export interface NodeStatusSummary {
  total: number;
  running: number;
  starting: number;
  stopped: number;
  offline: number;
  abnormal: number;
}

/**
 * One line for an extension whose work happens on computers, from the hub's aggregate: "Running on 2 machines",
 * with the abnormal or offline count when there is one. Null without a node summary, so the hub-process wording stands.
 */
export function nodeStatusNote(p: Pick<HubExtension, "node_status" | "status">): string | null {
  const s = p.node_status;
  if (!s || s.total === 0) return null;
  const offlinePart = () => (s.offline > 0 ? ` · ${t("lib-extensions.node_offline_count", { count: s.offline })}` : "");
  switch (p.status) {
    case "running": {
      const main = t("lib-extensions.node_running", { count: s.running });
      const abnormal = s.abnormal > 0 ? ` · ${t("lib-extensions.node_abnormal_count", { count: s.abnormal })}` : "";
      return main + abnormal + offlinePart();
    }
    case "error": {
      const main = t("lib-extensions.node_abnormal_count", { count: s.abnormal });
      return s.offline > 0 ? `${main} · ${t("lib-extensions.node_offline_count", { count: s.offline })}` : main;
    }
    case "starting":
      return t("lib-extensions.node_starting", { count: s.starting }) + offlinePart();
    case "stopped":
      // All offline: no machine is merely stopped, so the offline count is the headline rather than "Stopped on 0".
      if (s.stopped === 0 && s.offline > 0) return t("lib-extensions.node_offline_count", { count: s.offline });
      return t("lib-extensions.node_stopped", { count: s.stopped }) + offlinePart();
    default:
      return null;
  }
}

/** A market extension's newer version and where it stands. */
export interface ExtensionUpgrade {
  id: string;
  name?: string;
  market: string;
  from: string;
  to: string;
  /** available | waiting_idle | needs_permission | off | skipped | failed | incompatible */
  state: string;
  added_permissions?: ExtensionPermission[];
  detail?: string;
  /** "user" when a skipped version is one the user rolled back from (absent: it didn't start). */
  skipped_by?: string;
  /** The new version's ID when it changes the extension's ID (`id` stays the installed one): its market lists it under this. */
  rename_to?: string;
  /** The market it was installed from, when that market no longer lists it and `market` (the official one) does: the move waits for the owner's confirmation. */
  moved_from?: string;
}

/** What happened last with an extension's upgrade. */
export interface ExtensionUpgradeNote {
  /** upgraded | rolled_back | needs_permission | failed */
  kind: string;
  from: string;
  to: string;
  detail?: string;
  at: string;
}

export interface ExtensionChoice {
  value: Json;
  title?: string;
}

export type ExtensionConfigSection = "connection" | "channel" | "inbox" | "advanced";

/** One field of the form: the hub's reading of the manifest's JSON Schema subset. */
export interface ExtensionField {
  name: string;
  /** string | integer | number | boolean | array | object */
  type: string;
  title?: string;
  description?: string;
  /** Optional UI grouping hint from the manifest configuration schema. */
  section?: ExtensionConfigSection;
  default?: Json;
  required?: boolean;
  enum?: ExtensionChoice[];
  /** uri | email | hostname | machine | launcher | model | effort */
  format?: string;
  /** format model: sibling string field (format launcher) whose models this picker lists. */
  launcher_field?: string;
  /** format model: optional sibling string field (format machine) scoping the model catalog. */
  machine_field?: string;
  /** format effort: sibling string field (format model) whose supported effort levels this picker lists. */
  model_field?: string;
  /** format machine: only machines of these systems (x-os). */
  os?: string[];
  pattern?: string;
  min_length?: number;
  max_length?: number;
  minimum?: number;
  maximum?: number;
  /** A list's item schema; an entry list has one flat object with text fields. */
  items?: ExtensionField;
  min_items?: number;
  max_items?: number;
  unique_items?: boolean;
  /** An object's fields (a group of the form, or one entry's flat text fields). */
  fields?: ExtensionField[];
  /** x-secret: one write-only secret owned by each entry of this list. */
  secret?: { name: string; title: string; description?: string; required?: boolean; hint?: string };
  /** True on an address whose change clears the entry's secret on save. */
  clears_secret?: boolean;
  /** x-confirm: what to ask before a switch of it is turned on (the extension cua's "no automatic screen lock while the extension is on"). */
  confirm?: string;
}

/** A declared secret and whether it has a value (never the value). */
export interface ExtensionSecret {
  name: string;
  title: string;
  description?: string;
  /** Optional settings section, aligned with configuration fields (`""` is equivalent to omission). */
  section?: "" | ExtensionConfigSection;
  required?: boolean;
  set: boolean;
  /** Its last four characters, when it is set and the extension asked for them (secrets[].hint "last4"); never more. */
  hint?: string;
  /** It holds a provider's reference, not a value (docs/extensions/secret-providers.md). */
  reference?: SecretReference;
  /** A live entry's storage ID is name; these associate it with its list and display title. */
  list?: string;
  entry_title?: string;
}

export type { SecretReference } from "./secret-reference";
export type { SetupGuideSpec, SetupGuideStep };

/** A setting that holds one of a provider's references: another extension's secret, or a model provider's key. */
export interface SecretUser {
  kind: "extension" | "launcher";
  extension?: string;
  extension_name?: string;
  secret?: string;
  secret_title?: string;
  /** A live entry's display title when secret is its host-owned storage ID. */
  entry_title?: string;
  launcher?: string;
  launcher_name?: string;
  machine?: string;
  reference: string;
}

/** An "Always" of a hand-off card: this reference for this launcher on this computer, asked no more. */
export interface HandoffRule {
  id: string;
  reference: string;
  launcher: string;
  machine: string;
  by?: string;
  at: string;
}

/** A line of what an extension may do. */
export interface ExtensionPermission {
  key: string;
  title: string;
  detail?: string;
}

/** GET /api/v1/extensions/{id}/-/: the extension with its form, settings, secrets and permissions. */
export interface HubExtensionDetail extends HubExtension {
  publisher?: string;
  homepage?: string;
  origin?: string;
  previous_version?: string;
  /** hub.json's: switched and set up there only. */
  read_only?: boolean;
  form?: { fields?: ExtensionField[] };
  config?: JsonObject;
  /** Opaque revision of the saved configuration returned by the manager. */
  revision?: string;
  secrets?: ExtensionSecret[];
  /** Optional declarative plain-text setup instructions declared in the manifest. */
  setup_guide?: SetupGuideSpec;
  permissions?: ExtensionPermission[];
  /** The pages it draws in its settings (placement plugin_page, docs/extensions/extensions.md "Declarative UI"). */
  ui?: UIPlace[];
  /** The field (format machine) that picks the computers its program runs on; their rows say how it is there. */
  node_machines?: string;
  contributions?: Contribution[];
  /** The extension's declared scheduled jobs with server words and state (#13402); omitted when it declares none. */
  schedules?: ExtensionScheduleView[];
  depends?: DependencyState[];
  extension_pack?: PackMember[];
  /** A pack whose Enabled switch takes its installed members along (#1830); a hub before it switches the pack alone. */
  pack_members_follow?: boolean;
  /** The members switching the pack off switched off: switching it back on turns these on again. */
  pack_off?: string[];
  /** The installed members that are on: the ones switching the pack off switches off, named in its confirmation. */
  pack_on?: { id: string; name: string }[];
  /** What turning it off or uninstalling it takes away besides its own entries, in the hub's words (e.g. the Lark bot's tokens); the
   * confirmations show them. A hub from before leaves it out. */
  turn_off_warnings?: string[];
  /** A secret provider's: the settings that hold its references, and its Always rules for hand-offs. */
  secret_users?: SecretUser[];
  handoff_rules?: HandoffRule[];
}

// ── the hub ─────────────────────────────────────────────

const base = (id: string) => `${extRoot()}/${enc(id)}/-`;
// Every detail-returning settings request uses the same capability flags. Responses without them would hide
// entry-list or plain-object-list editors immediately after a save or lifecycle operation.
const withEntryLists = (path: string) => `${path}${path.includes("?") ? "&" : "?"}entry_lists=1&object_lists=1`;

type ListAnswer = { extensions?: HubExtension[]; plugins?: HubExtension[]; can_install?: boolean; markets?: boolean };

export const listExtensions = () => api<ListAnswer>(extRoot()).then((r) => listOf(r));
/** The list with what this hub allows: installing at all (a database), and markets (docs/extensions/extensions.md "Extension marketplace"). */
export const listExtensionsInfo = (isAuthContextCurrent?: () => boolean, client?: ScopedAssistantClient) =>
  (client ? client.request<ListAnswer>(extRoot()) : api<ListAnswer>(extRoot(), { isAuthContextCurrent })).then((r) => ({
    extensions: listOf(r),
    canInstall: !!r.can_install,
    markets: !!r.markets,
  }));
/** A detail as either kind of hub sends it, its pages' places read with the new keys. */
export const detailOf = (d: HubExtensionDetail): HubExtensionDetail => (d?.ui ? { ...d, ui: d.ui.map(placeOf) } : d);
export const extensionDetail = (id: string, options?: Pick<Parameters<typeof api>[1] & object, "headers" | "signal" | "isAuthContextCurrent">, client?: ScopedAssistantClient) => {
  const path = withEntryLists(`${base(id)}/`);
  return (client ? client.request<HubExtensionDetail>(path) : api<HubExtensionDetail>(path, options)).then(detailOf);
};

/**
 * Explicit credential context for a write that belongs to a loaded credential generation (#23142). When a caller
 * loaded rows under one login and then verifies that the credential is still current at dispatch, it pins the token
 * and owner generation here so the request's `Authorization` header and the 401/redirect fencing cannot borrow a
 * replacement login's token (a cross-tab token swap whose `storage` event is still queued). Omitted, `api` reads the
 * ambient token at request time as before.
 */
export type ExtensionWriteAuth = Pick<NonNullable<Parameters<typeof api>[1]>, "token" | "tokenOwner" | "isAuthContextCurrent">;

function extensionWrite(id: string, path: string, mutation: { method: "PUT" | "DELETE"; json?: unknown }, client?: ScopedAssistantClient, preserveEntries = false, auth?: ExtensionWriteAuth) {
  const request = client?.request ?? api;
  const endpoint = withEntryLists(`${base(id)}/${path}`);
  // Merge the pinned credential context after the mutation so the method/body stay authoritative; the scoped
  // assistant client ignores these REST-only fields (the alert path always calls the ambient `api`, no client).
  const init = { ...mutation, ...(auth ?? {}) };
  return request<HubExtensionDetail>(preserveEntries ? `${endpoint}&preserve_entries=1` : endpoint, init).then(detailOf);
}
/** After a change that can start, stop or reconfigure an extension: its entries, cards and sections are asked for again. */
export const changed = <T>(r: T): T => {
  refreshExtensionPlaces();
  if (typeof window !== "undefined") window.dispatchEvent(new Event(EXTENSIONS_CHANGED));
  return r;
};
export const setExtensionEnabled = (id: string, enabled: boolean, cascade = false, client?: ScopedAssistantClient) =>
  extensionWrite(id, "enabled", { method: "PUT", json: { enabled, ...(cascade ? { cascade } : {}) } }, client).then(changed);
export const setContribution = (id: string, point: string, cid: string, enabled: boolean, client?: ScopedAssistantClient, auth?: ExtensionWriteAuth) =>
  extensionWrite(id, `contributions/${enc(point)}/${enc(cid)}`, { method: "PUT", json: { enabled } }, client, false, auth).then(changed);
export const setExtensionAutoUpgrade = (id: string, auto: boolean, client?: ScopedAssistantClient) =>
  extensionWrite(id, "auto-upgrade", { method: "PUT", json: { auto } }, client);
/** The auto-upgrade switch for all market extensions; a hub from before it has no route (null). */
export const extensionUpgrades = (manager?: string) =>
  api<{ auto: boolean; upgrades?: ExtensionUpgrade[] }>(`${extRoot()}/-/upgrades`, { headers: itemHeaders(manager) }).then((r) => r.auto, () => null);
export const setExtensionUpgrades = (auto: boolean) => api<{ auto: boolean }>(`${extRoot()}/-/upgrades`, { method: "PUT", json: { auto } }).then((r) => r.auto);
export const setExtensionConfig = (id: string, config: JsonObject, client?: ScopedAssistantClient, revision?: string) =>
  extensionWrite(id, "config", { method: "PUT", json: { config, expected_revision: revision || undefined } }, client).then(changed);
/** An immediate fixed-field save, not an entry-list edit: the hub keeps its current arrays and answers with the capable form. */
export const setExtensionConfigPreservingEntries = (id: string, config: JsonObject, client?: ScopedAssistantClient, revision?: string) =>
  extensionWrite(id, "config", { method: "PUT", json: { config, expected_revision: revision || undefined } }, client, true).then(changed);
export const setExtensionSecret = (id: string, name: string, value: string, client?: ScopedAssistantClient) =>
  extensionWrite(id, `secrets/${enc(name)}`, { method: "PUT", json: { value } }, client).then(changed);
export const setExtensionSecretReference = (id: string, name: string, reference: string, client?: ScopedAssistantClient) =>
  extensionWrite(id, `secrets/${enc(name)}`, { method: "PUT", json: { reference } }, client).then(changed);
export const removeHandoffRule = (id: string, rule: string, client?: ScopedAssistantClient) =>
  extensionWrite(id, `handoff-rules/${enc(rule)}`, { method: "DELETE" }, client).then(changed);
export const clearExtensionSecret = (id: string, name: string, client?: ScopedAssistantClient) =>
  extensionWrite(id, `secrets/${enc(name)}`, { method: "DELETE" }, client).then(changed);
export const revokeImpliedEvents = (id: string, client?: ScopedAssistantClient) =>
  extensionWrite(id, "implied-events", { method: "DELETE" }, client).then(changed);

export function isExtensionConfigConflict(error: unknown): error is ApiError {
  return error instanceof ApiError && error.status === 409 && error.code === "settings_moved";
}

/** A versioned conflict carries the configuration visible to the editor, with secrets excluded. */
export function extensionConfigConflictCurrent(error: unknown): { config: JsonObject; revision: string } | undefined {
  if (!isExtensionConfigConflict(error)) return;
  const current = error.body.current as { config?: JsonObject; revision?: unknown } | null | undefined;
  if (current?.config && typeof current.config === "object" && !Array.isArray(current.config) &&
    typeof current.revision === "string" && current.revision) {
    return { config: current.config, revision: current.revision };
  }
}

/** A 400 invalid_config: the field the hub refused (its dotted path, "" when it names none) and why. */
export function configError(e: unknown): { field: string; message: string } | null {
  if (!(e instanceof ApiError) || e.code !== "invalid_config") return null;
  const field = typeof e.body.field === "string" ? fieldErrorPath(e.body.field) : "";
  const message = typeof e.body.message === "string" && e.body.message ? e.body.message : e.message;
  return { field, message };
}

/**
 * A save the extension itself turned down (400 check_failed, in its own words), a check asked for too often (429
 * check_rate_limited), or settings changed meanwhile (409 settings_moved): nothing was saved, and the hub's words say
 * why. null for any other error.
 */
export function checkError(e: unknown): string | null {
  if (!(e instanceof ApiError)) return null;
  return e.code === "check_failed" || e.code === "check_rate_limited" || e.code === "settings_moved" ? e.message : null;
}

/**
 * The secrets a refused configuration save deleted anyway (the hub clears the ones bound to the old configuration
 * before it writes the new one, then answers 500 secret_not_cleared or 409 read_only with secrets_cleared); empty
 * when the error names none.
 */
export function clearedSecrets(e: unknown): string[] {
  if (!(e instanceof ApiError) || !Array.isArray(e.body.secrets_cleared)) return [];
  return e.body.secrets_cleared.filter((n): n is string => typeof n === "string" && n !== "");
}

// ── words ───────────────────────────────────────────────

// Running or idle (stopped: started again when something needs it) is all one to the user: it is on.
const STATES: Record<string, string> = {
  running: t("lib-extensions.state_on"),
  stopped: t("lib-extensions.state_on"),
  starting: t("lib-extensions.state_starting"),
  needs_setup: t("lib-extensions.state_needs_setup"),
  disabled: t("lib-extensions.state_disabled"),
  incompatible: t("lib-extensions.state_incompatible"),
  error: t("lib-extensions.state_error"),
};

export const extensionState = (p: HubExtension) => nodeStatusNote(p) ?? STATES[p.status] ?? t("lib-extensions.state_unknown");

/** Whether an enabled extension's program runs right now (the detail page's small print); "" for any other state. */
export const runNote = (p: HubExtension) => {
  if (p.node_status) return ""; // the node status line already says where it runs
  return p.attached ? attachedNote(p) : p.status === "running" ? t("lib-extensions.running") : p.status === "stopped" ? t("lib-extensions.idle_note") : "";
};

/** An attached extension's small print: online or offline since when, and why while it is still reconnecting (its
 *  status says no error yet); "" while it is switched off. */
export function attachedNote(p: Pick<HubExtension, "status" | "attached">): string {
  const a = p.attached;
  if (!a || p.status === "disabled") return "";
  const time = clock(a.since);
  if (!time) return p.status === "stopped" ? t("lib-extensions.attached_idle") : "";
  if (a.online) return t("lib-extensions.attached_online", { time });
  if (p.status === "starting") return a.error ? t("lib-extensions.attached_reconnecting_why", { time, why: a.error }) : t("lib-extensions.attached_reconnecting", { time });
  return t("lib-extensions.attached_offline", { time });
}

/** The version as the detail's line says it: the approved one, and the program's when it says another. */
export function versionText(p: Pick<HubExtension, "version" | "attached">): string | undefined {
  const current = p.attached?.version;
  return current ? t("lib-extensions.version_differs", { approved: p.version ?? "", current }) : p.version;
}

export const isProblem = (p: HubExtension) => p.status === "error" || p.status === "incompatible";

/** The tone of an extension's dot: red broken, orange waiting on the user, green on (running or idle), gray otherwise. */
export function extensionTone(p?: HubExtension | null): "red" | "orange" | "green" | "idle" {
  if (!p) return "idle";
  if (isProblem(p)) return "red";
  if (p.status === "needs_setup") return "orange";
  return p.status === "running" || p.status === "stopped" ? "green" : "idle";
}

export function sourceText(s?: string): string | undefined {
  return s === "builtin" ? t("lib-extensions.source_builtin") : s === "hub.json" ? "manager.json" : s === "installed" ? t("lib-extensions.source_installed") : undefined;
}

const EXTENSION_KINDS: Record<string, string> = {
  voice: "lib-extensions.kind_voice",
  connectors: "lib-extensions.kind_connectors",
  channel: "lib-extensions.kind_channel",
  api: "lib-extensions.kind_api",
  quota: "lib-extensions.kind_quota",
  usage: "lib-extensions.kind_usage",
  providers: "lib-extensions.kind_providers",
  agent_sources: "lib-extensions.kind_agent_sources",
  assistant: "lib-extensions.kind_assistant",
  ui: "lib-extensions.kind_ui",
  events: "lib-extensions.kind_events",
  extension_pack: "lib-extensions.kind_extension_pack",
};

/** The extension's contribution category in words, never the hub's internal key. */
export function extensionTypeText(kind?: string): string | undefined {
  if (!kind) return undefined;
  return t(EXTENSION_KINDS[kind] ?? "lib-extensions.kind_other");
}

/** A permission's heading with technical shortcut keys replaced by what the capability means to a person. */
export function permissionTitle(p: { key: string; title: string }): string {
  if (p.key === "network") return t("settings-extensions.permission_network_title");
  if (p.key === "agent_runtimes") return t("settings-extensions.permission_runtimes_title");
  return p.title;
}

/** A permission's explanation: the agent-runtime socket is described by what it reaches, not its internal filename. */
export function permissionDetail(p: { key: string; detail?: string }): string {
  if (p.key === "agent_runtimes") return t("settings-extensions.permission_runtimes_detail");
  return p.detail ?? "";
}

/** The extension contribution point in plain words, never the hub's internal key for the points owners see (#13402). */
export function pointText(name: string): string {
  if (name === "connectors") return t("lib-extensions.point_connectors");
  if (name === "voice") return t("lib-extensions.point_voice");
  if (name === "schedules") return t("lib-extensions.point_schedules");
  if (name === "notification_categories") return t("lib-extensions.point_notification_categories");
  return name;
}

/** The detail's line under the name: state · version · source. */
/** The "Upgrade" group's line for a newer version: what happens to it (the App's ExtensionText.upgradeDetail). */
export function upgradeDetail(u: ExtensionUpgrade): string {
  // A move to the official market is confirmed for its new source, whatever else changed (#36381).
  if (u.moved_from && (u.state === "needs_permission" || u.state === "off")) return u.detail || t("lib-extensions.upgrade_moved");
  switch (u.state) {
    // A rename is confirmed for the ID change, not for permissions (#2511).
    case "needs_permission": return u.rename_to ? u.detail || t("lib-extension-market.rename_detail", { from: u.id, to: u.rename_to }) : morePermissions(u.added_permissions ?? []);
    case "waiting_idle": return t("lib-extensions.upgrade_waiting_idle");
    case "available": return t("lib-extensions.upgrade_available");
    case "off": return t("lib-extensions.upgrade_off");
    case "skipped":
      return u.skipped_by === "user"
        ? t("lib-extensions.upgrade_skipped_user", { from: u.from ?? "" })
        : t("lib-extensions.upgrade_skipped", { from: u.from ?? "" });
    case "failed": return u.detail ? t("lib-extensions.upgrade_failed_detail", { detail: u.detail }) : t("lib-extensions.upgrade_failed");
    case "incompatible": return u.detail ? t("lib-extensions.upgrade_incompatible_detail", { detail: u.detail }) : t("lib-extensions.upgrade_incompatible");
    default: return "";
  }
}

/** When the line asks something of the user, what its button says (it opens the upgrade in the market). */
export function upgradeAction(u: ExtensionUpgrade): string | null {
  if (u.state === "needs_permission") return t("lib-extensions.action_review");
  return ["off", "skipped", "failed"].includes(u.state) ? t("lib-extensions.action_upgrade") : null;
}

/** What a newer version asks for more, as the hub says it in its notice. */
export function morePermissions(added: ExtensionPermission[]): string {
  if (!added.length) return t("lib-extensions.permissions_changed");
  // small counts in words where the language writes them so (Chinese "two items" in words, not with the digit 2)
  const words = t("lib-extensions.small_counts").split(",");
  const list = added.map((p) => (p.detail ? t("lib-extensions.permission_detail", { title: p.title, detail: p.detail }) : p.title)).join(t("lib-extensions.list_separator"));
  const count = added.length;
  return count <= words.length ? t("lib-extensions.more_permissions_small", { count, n: words[count - 1], list }) : t("lib-extensions.more_permissions", { count, list });
}

/** The last upgrade, when it is news of its own (asking and failing are the newer version's line). */
export function upgradeNote(n: ExtensionUpgradeNote): string | null {
  if (n.kind === "upgraded") return t("lib-extensions.upgraded", { to: n.to, from: n.from });
  if (n.kind === "rolled_back") return t("lib-extensions.rolled_back", { to: n.to, from: n.from });
  return null;
}

export const stateLine = (p: HubExtension) => [extensionState(p), versionText(p), sourceText(p.source)].filter(Boolean).join(" · ");

/** How many, and how many need the user. */
export function listSummary(list?: HubExtension[] | null): string {
  if (!list) return "";
  if (!list.length) return t("lib-extensions.none");
  const attention = list.filter((p) => p.status === "needs_setup" || isProblem(p)).length;
  return attention ? t("lib-extensions.count_attention", { count: list.length, attention }) : t("lib-extensions.count", { count: list.length });
}

export const fieldLabel = (f: ExtensionField) => f.title || f.name;

/** Whether flipping a switch of the field asks its x-confirm sentence first: only turning one on, and only with a sentence. */
export const asksFirst = (f: ExtensionField, on: boolean) => on && !!f.confirm;

/** The title with "(required)" when it has to be filled in and has no default to fall back to. */
export const fieldTitle = (f: ExtensionField) => (f.required && f.default === undefined ? t("lib-extensions.field_required", { label: fieldLabel(f) }) : fieldLabel(f));

export const choiceLabel = (c: ExtensionChoice) => c.title || (typeof c.value === "string" ? c.value : JSON.stringify(c.value));

/** What shows when a field is empty: the default it falls back to, or "Not set". */
export function placeholder(f: ExtensionField): string {
  if (f.default !== undefined && f.default !== null) {
    const choice = f.enum?.find((c) => same(c.value, f.default!));
    const text = choice ? choiceLabel(choice) : typeof f.default === "object" ? "" : String(f.default);
    if (text) return t("lib-extensions.default_value", { value: text });
  }
  return t("lib-extensions.not_set");
}

/** A launcher as the form's picker reads it (GET /launchers' entry). */
export interface PickerLauncher {
  name: string;
  display_name?: string;
  hidden?: boolean;
}

/** One choice of a machine or launcher picker; `missing`: the value names none of them (it still shows, to change it). */
export interface PickerChoice {
  value: string;
  label: string;
  missing?: boolean;
}

/** The picker a string field draws instead of a text box: the hub's machines (format machine, of the systems x-os names)
 *  or launchers (format launcher, the hidden ones left out), by name; a current value that names none of them comes
 *  first, so it can be seen and changed. null: the field is not one of these, or its list is not in yet. */
export function pickerChoices(f: ExtensionField, current: Json | undefined, machines: Pick<Machine, "id" | "name" | "os">[], launchers: PickerLauncher[] | null): PickerChoice[] | null {
  if (f.type !== "string" || f.enum?.length) return null;
  let out: PickerChoice[];
  if (f.format === "machine") {
    const os = f.os ?? [];
    out = machines.filter((m) => !os.length || os.includes(m.os ?? "")).map((m) => ({ value: m.id, label: m.name || m.id }));
  } else if (f.format === "launcher") {
    if (!launchers) return null;
    out = launchers.filter((l) => !l.hidden).map((l) => ({ value: l.name, label: l.display_name?.trim() && l.display_name.trim() !== l.name ? `${l.display_name.trim()} (${l.name})` : l.name }));
  } else {
    return null;
  }
  if (typeof current === "string" && current && !out.some((c) => c.value === current)) {
    out.unshift({ value: current, label: t(f.format === "machine" ? "lib-extensions.machine_missing" : "lib-extensions.launcher_missing", { name: current }), missing: true });
  }
  return out;
}

/**
 * The secret the header's "Still needs" line opens (#8853): the first one not set that is required or that the line
 * names (the hub writes a missing secret's own title into needs_setup). Undefined when nothing it names is a secret to
 * set here (a dependency, a configuration an upgrade no longer takes): the line stays plain text.
 */
export function setupSecret(needs: string[] | undefined, secrets: ExtensionSecret[] | undefined): ExtensionSecret | undefined {
  if (!needs?.length) return undefined;
  return secrets?.find((s) => !s.set && (!!s.required || needs.some((n) => !!s.title && n.includes(s.title))));
}

/** Where a reference's value comes from, in words: "From <provider> · <item>". */
export function secretState(s: ExtensionSecret): string {
  if (s.reference) return t("lib-extensions.from_provider", { provider: s.reference.provider_name || s.reference.provider });
  if (s.set) return s.hint ? t("lib-extensions.is_set_hint", { hint: s.hint }) : t("lib-extensions.is_set");
  return s.required ? t("lib-extensions.not_set_required") : t("lib-extensions.not_set");
}

// ── the draft, by path ──────────────────────────────────

export function same(a: Json | undefined, b: Json | undefined): boolean {
  if (a === b) return true;
  if (a === null || b === null || a === undefined || b === undefined || typeof a !== "object" || typeof b !== "object") return false;
  if (Array.isArray(a) || Array.isArray(b)) {
    return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((x, i) => same(x, b[i]));
  }
  const ka = Object.keys(a);
  const kb = Object.keys(b);
  return ka.length === kb.length && ka.every((k) => k in b && same(a[k], b[k]));
}

export function valueAt(draft: JsonObject, path: string[]): Json | undefined {
  let cur: Json | undefined = draft;
  for (const k of path) {
    if (Array.isArray(cur)) {
      if (!/^(0|[1-9]\d*)$/.test(k)) return undefined;
      cur = cur[Number(k)];
    } else if (cur && typeof cur === "object") {
      cur = cur[k];
    } else {
      return undefined;
    }
  }
  return cur === null ? undefined : cur;
}

/** Sets (undefined: removes) the value at path; a group left empty goes too. Numeric segments address entry rows. */
export function setAt(draft: JsonObject, path: string[], value: Json | undefined): JsonObject {
  const next = setNested(draft, path, value);
  return next && typeof next === "object" && !Array.isArray(next) ? next : {};
}

function setNested(current: Json | undefined, path: string[], value: Json | undefined): Json | undefined {
  const [key, ...rest] = path;
  if (key === undefined) return value;
  if (Array.isArray(current)) {
    if (!/^(0|[1-9]\d*)$/.test(key)) return current;
    const index = Number(key);
    const out = [...current];
    const next = rest.length ? setNested(out[index], rest, value) : value;
    if (next === undefined) out.splice(index, 1);
    else out[index] = next;
    return out;
  }
  const out: JsonObject = current && typeof current === "object" ? { ...current } : {};
  if (!rest.length) {
    if (value === undefined) delete out[key];
    else out[key] = value;
    return out;
  }
  const next = setNested(out[key], rest, value);
  if (next === undefined || (isGroup(next) && !Object.keys(next).length)) delete out[key];
  else out[key] = next;
  return out;
}

/** Without empty strings and lists the user cleared: "not set" (the schema's default applies). Lists named in
 *  keepEmptyLists (required entry lists, or array fields with non-empty defaults) keep an explicit [] so the hub
 *  receives "cleared/disabled" instead of restoring defaults. */
export function compact(obj: JsonObject, keepEmptyLists?: ReadonlySet<string>): JsonObject {
  const out: JsonObject = {};
  for (const [k, v] of Object.entries(obj)) {
    if (v === null || v === "" || (Array.isArray(v) && !v.length && !keepEmptyLists?.has(k))) continue;
    if (Array.isArray(v)) {
      out[k] = v.map((item) => (isGroup(item) ? compact(item) : item));
      continue;
    }
    if (typeof v === "object") {
      const inner = compact(v);
      if (Object.keys(inner).length) out[k] = inner;
      continue;
    }
    out[k] = v;
  }
  return out;
}

/** A number field as typed: the value it reads as (undefined: empty, not set), or why it doesn't read as one. */
export function readNumber(text: string, integer: boolean): { value?: number; error?: string } {
  const s = text.trim();
  if (!s) return {};
  const n = Number(s);
  if (!Number.isFinite(n)) return { error: t("lib-extensions.not_a_number") };
  if (integer && !Number.isInteger(n)) return { error: t("lib-extensions.not_an_integer") };
  return { value: n };
}

/** Number fields typed into that do not read as one, by dotted path. */
export function numberProblems(typed: Record<string, { text: string; integer: boolean }>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(typed)) {
    const e = readNumber(v.text, v.integer).error;
    if (e) out[k] = e;
  }
  return out;
}

/** Whether the draft differs from what the hub has (both read as sent: compacted). */
export const isDirty = (draft: JsonObject, config: JsonObject | undefined, requiredEntryLists?: ReadonlySet<string>) =>
  !same(compact(draft, requiredEntryLists), compact(config ?? {}, requiredEntryLists));

const isGroup = (v: Json | undefined): v is JsonObject => !!v && typeof v === "object" && !Array.isArray(v);

/** What a draft changes of the configuration it was made on (both read as sent): each changed field's path and its value
 *  in the draft (undefined: cleared). Groups are gone into, so a change is one field's, not its whole group's. */
export function draftEdits(draft: JsonObject, base: JsonObject, requiredEntryLists?: ReadonlySet<string>): { path: string[]; value: Json | undefined }[] {
  const out: { path: string[]; value: Json | undefined }[] = [];
  const walk = (a: JsonObject, b: JsonObject, at: string[]) => {
    for (const k of new Set([...Object.keys(a), ...Object.keys(b)])) {
      const [x, y] = [a[k], b[k]];
      if ((isGroup(x) || x === undefined) && (isGroup(y) || y === undefined)) walk(x ?? {}, y ?? {}, [...at, k]);
      else if (!same(x, y)) out.push({ path: [...at, k], value: x });
    }
  };
  walk(compact(draft, requiredEntryLists), compact(base, requiredEntryLists), []);
  return out;
}

/** Unsaved edits made on `base` (number fields as typed, by dotted path), put on what the hub has now (`fresh`): the fields
 *  they change keep the change, every other field takes the fresh value, so a change made elsewhere meanwhile shows and
 *  is not saved back over. A number still being typed stays where it does not read as one yet, or is its field's change. */
export function rebaseDraft<T extends { text: string; integer: boolean }>(
  kept: { base: JsonObject; draft: JsonObject; typed: Record<string, T> },
  fresh: JsonObject,
  requiredEntryLists?: ReadonlySet<string>,
): { draft: JsonObject; typed: Record<string, T> } {
  const edits = draftEdits(kept.draft, kept.base, requiredEntryLists);
  const edited = new Set(edits.map((e) => e.path.join(".")));
  const problems = numberProblems(kept.typed);
  return {
    draft: edits.reduce((out, e) => setAt(out, e.path, e.value), fresh),
    typed: Object.fromEntries(Object.entries(kept.typed).filter(([k]) => k in problems || edited.has(k))),
  };
}

/** Proposed values from a settings link, put only on fields the form draws: unknown fields, secrets and entry lists
 *  never enter the draft. The saved configuration stays the base; Save is still the only write. */
export function prefillDraft(draft: JsonObject, prefill: JsonObject, fields: ExtensionField[]): JsonObject {
  const apply = (out: JsonObject, values: JsonObject, at: ExtensionField[], path: string[]): JsonObject => {
    let next = out;
    for (const [name, value] of Object.entries(values)) {
      const field = at.find((f) => f.name === name);
      if (!field || field.secret || isEntryList(field) || isObjectList(field) || value === null || value === undefined) continue;
      if (field.type === "object") {
        if (typeof value !== "object" || Array.isArray(value)) continue;
        next = apply(next, value as JsonObject, field.fields ?? [], [...path, field.name]);
      } else {
        next = setAt(next, [...path, field.name], value);
      }
    }
    return next;
  };
  return apply(draft, prefill, fields, []);
}

/** The items of a list field: the draft's, else the default. */
export function listItems(draft: JsonObject, path: string[], f: ExtensionField): string[] {
  const v = valueAt(draft, path) ?? f.default;
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
}

/** Dotted field path with entry indexes in the hub's validation-error form: accounts[0].address. */
export function fieldPath(path: string[]): string {
  return path.reduce((out, part) => (/^(0|[1-9]\d*)$/.test(part) ? `${out}[${part}]` : out ? `${out}.${part}` : part), "");
}

/** Some peers spell entry indexes as dotted path segments. Share the hub's bracket form in the editor. */
export function fieldErrorPath(path: string): string {
  return path.replace(/\.(0|[1-9]\d*)(?=\.|\[|$)/g, "[$1]");
}

export function isEntryList(f: ExtensionField): boolean {
  return f.type === "array" && f.items?.type === "object" && !!f.secret && !!f.items.fields?.length;
}

export function isObjectList(f: ExtensionField): boolean {
  return f.type === "array" && f.items?.type === "object" && !f.secret && !!f.items.fields?.length;
}

/** Field names whose explicit [] must be preserved on save (required entry lists or arrays with non-empty defaults). */
export function keepEmptyArrayFields(fields?: ExtensionField[]): Set<string> {
  const out = new Set<string>();
  for (const f of fields ?? []) {
    if ((isEntryList(f) && f.required) || (isObjectList(f) && (f.required || (Array.isArray(f.default) && f.default.length > 0)))) {
      out.add(f.name);
    }
  }
  return out;
}

export function entryItems(draft: JsonObject, path: string[]): JsonObject[] {
  const value = valueAt(draft, path);
  return Array.isArray(value) ? value.filter(isGroup) : [];
}

/** Items of a plain object list: the saved/edited array (including explicit []), else the schema default array. */
export function objectListItems(draft: JsonObject, path: string[], f: ExtensionField): JsonObject[] {
  const value = valueAt(draft, path);
  if (Array.isArray(value)) return value.filter(isGroup);
  if (Array.isArray(f.default)) return f.default.filter(isGroup);
  return [];
}

export function entryID(entry: JsonObject): string | undefined {
  return typeof entry._id === "string" && entry._id ? entry._id : undefined;
}

// Browser-only identity for an entry the hub has not saved yet. Object spreading preserves the enumerable symbol through
// immutable field edits; Object.keys and JSON.stringify ignore it, so it never enters comparisons or an API payload.
const unsavedEntryKey = Symbol("personaUnsavedEntry");
type LocalEntry = JsonObject & { [unsavedEntryKey]?: string };
let nextEntryKey = 0;
export function entryKey(entry: JsonObject): string {
  const saved = entryID(entry);
  if (saved) return saved;
  const local = entry as LocalEntry;
  if (!local[unsavedEntryKey]) {
    Object.defineProperty(local, unsavedEntryKey, { value: `new-entry-${++nextEntryKey}`, enumerable: true });
  }
  return local[unsavedEntryKey]!;
}

/** A machine on an extension's machine list (format machine): online or not, and for an extension that operates computers how
 *  Cua Driver is there (known once it is turned on). */
export function machineStatus(m: Machine, computers: boolean): string {
  const parts = [m.online ? t("lib-extensions.online") : t("lib-extensions.offline")];
  const c = m.computer;
  // Every Mac's while the extension is on, once its node has said (a never-asked one has neither a verdict nor a note).
  if (computers && m.online && c && (c.ready || c.note)) {
    const missing = c.accessibility === "missing" || c.screen_recording === "missing";
    parts.push(!c.installed ? t("lib-extensions.cua_missing") : !c.daemon ? t("lib-extensions.cua_not_running") : missing ? t("lib-extensions.cua_no_permission") : c.desktop === "locked" ? t("lib-extensions.screen_locked") : c.ready ? t("lib-extensions.cua_ready") : t("lib-extensions.cua_installed"));
  }
  return parts.join(" · ");
}

/** How a plugin's program is on a machine switched on for it, for the machine's row: what the user can make of it. */
export function nodeProgramStatus(s: ExtensionNodeState | undefined): string {
  if (!s) return t("lib-extensions.program_waiting");
  const error = s.error && exitText(s.error);
  switch (s.state) {
    case "running":
      return s.version ? t("lib-extensions.program_running_version", { version: s.version }) : t("lib-extensions.program_running");
    case "starting":
      return t("lib-extensions.program_starting");
    case "missing":
      return t("lib-extensions.program_sending");
    case "offline":
      return t("lib-extensions.program_offline");
    case "lease_expired":
      return t("lib-extensions.program_lease_expired");
    case "outdated":
      return t("lib-extensions.program_outdated");
    case "error":
      return error ? t("lib-extensions.program_error_detail", { error }) : t("lib-extensions.program_error");
    default:
      return error ? t("lib-extensions.state_detail", { state: s.state, error }) : s.state;
  }
}

/** Go's words for how a program ended (exec.ExitError), in the apps' words: exit status 3 → "exit code 3". */
export function exitText(error: string): string {
  return error.replace(/\bexit status (-?\d+)/g, t("lib-extensions.exit_code", { code: "$1" })).replace(/\bsignal: ([a-z ]+)/g, t("lib-extensions.killed_by_signal", { signal: "$1" }));
}

/** Under the form: which switches take effect at once (lists of machines) and that the rest waits for "Save". Nothing
 *  when there is only such switches: the fields say so themselves, nothing waits for "Save". */
export function saveFooter(fields: ExtensionField[]): string | undefined {
  const all = fields.flatMap((f) => (f.type === "object" ? (f.fields ?? []) : [f]));
  const now = all.filter((f) => f.items?.format === "machine").map((f) => t("lib-extensions.quoted", { name: f.title || f.name }));
  if (!now.length) return t("lib-extensions.save_footer");
  if (now.length === all.length) return undefined;
  return t("lib-extensions.save_footer_switches", { names: now.join(t("lib-extensions.list_separator")) });
}
