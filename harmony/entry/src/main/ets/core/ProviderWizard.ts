/**
 * Pure TypeScript Provider Setup Wizard & Model Launchers Directory logic aligned with
 * `apple/Shared/LauncherConfig.swift`, `apple/Persona/Views/Settings/ProviderWizardModel.swift`,
 * `apple/Persona/Views/Settings/ModelLaunchersView.swift`, and `apple/Persona/Views/Settings/LauncherQuotaViews.swift`.
 * Zero ArkUI dependencies and zero `any`/`unknown` types so host Node tests and ArkTS both compile cleanly.
 */

export const ANTHROPIC_OFFICIAL_URL = 'https://api.anthropic.com';
export const PRESETS_FEATURE = 'builtin_presets';
export const SCOPE_FEATURE = 'launcher_scope';
export const SECRET_REFERENCES_FEATURE = 'launcher_secret_references';
export const ASSIGN_PURPOSES: readonly string[] = ['assistant', 'agent.new'];
export const RESERVED_LAUNCHER_NAMES: readonly string[] = ['claude', 'presets', 'test', 'discover', 'import'];

const LAUNCHER_NAME_REGEX = /^[A-Za-z_][A-Za-z0-9_-]*$/;

export type WizardStep =
  | 'pick'
  | 'key'
  | 'done'
  | 'connect'
  | 'models'
  | 'import'
  | 'claude'
  | 'getModel';

export type ProviderKind = 'anthropic' | 'custom';
export type ProxyMode = 'follow' | 'direct' | 'manual';
export type ScopeShare = 'all' | 'selected' | 'none';
export type ScopeDelivery = 'on_demand' | 'push';
export type ScopeOwnService = 'skip' | 'use';

export interface SecretReference {
  readonly provider?: string;
  readonly ref?: string;
  readonly key?: string;
  readonly label?: string;
}

export interface ProviderModel {
  readonly id: string;
  readonly name?: string;
  readonly context_window?: number;
  readonly efforts?: readonly string[];
  readonly default_effort?: string;
}

export interface LauncherDetailModelTier {
  readonly role: string;
  readonly env: string;
  readonly model: string;
}

export interface LauncherDetailEnvVar {
  readonly key: string;
  readonly value: string;
}

export interface LauncherDetail {
  readonly agent?: string;
  readonly base_url?: string;
  readonly auth?: string;
  readonly models?: readonly LauncherDetailModelTier[];
  readonly context_window?: number;
  readonly compact_window?: number;
  readonly effort?: string;
  readonly timeout_ms?: number;
  readonly args?: readonly string[];
  readonly env?: readonly LauncherDetailEnvVar[];
  readonly error?: string;
}

export interface LauncherView {
  readonly name: string;
  readonly source: string;
  readonly base_url?: string;
  readonly model?: string;
  readonly small_model?: string;
  readonly subagent_model?: string;
  readonly custom_model?: string;
  readonly custom_model_name?: string;
  readonly custom_model_description?: string;
  readonly args?: readonly string[];
  readonly has_key?: boolean;
  readonly kind?: string;
  readonly api?: string;
  readonly auth?: string;
  readonly machines?: readonly string[];
  readonly hidden?: boolean;
  readonly definitions?: Record<string, string>;
  readonly details?: Record<string, LauncherDetail>;
  readonly models?: readonly ProviderModel[];
  readonly opus_model?: string;
  readonly sonnet_model?: string;
  readonly haiku_model?: string;
  readonly fable_model?: string;
  readonly subagent_force?: boolean;
  readonly has_headers?: boolean;
  readonly has_env?: boolean;
  readonly proxy?: string;
  readonly no_proxy?: string;
  readonly timeout_ms?: number;
  readonly compact_window?: number;
  readonly max_context?: number;
  readonly effort?: string;
  readonly origin?: string;
  readonly display_name?: string;
  readonly rc_files?: readonly string[];
  readonly stale?: readonly string[];
  readonly versions?: Record<string, string>;
  readonly agent?: string;
  readonly share?: string;
  readonly scope_machines?: readonly string[];
  readonly delivery?: string;
  readonly own_service?: string;
  readonly key_machines?: readonly string[];
  readonly key_reference?: SecretReference;
  readonly machine_key_references?: Record<string, SecretReference>;
  readonly legacy_scope?: boolean;
  readonly via_machine?: string;
}

export interface LauncherSync {
  readonly machine: string;
  readonly name?: string;
  readonly state: string;
  readonly error?: string;
  readonly shell?: string;
  readonly rc_file?: string;
  readonly synced_at?: string;
}

export interface LauncherPresetModel {
  readonly id: string;
  readonly name?: string;
}

export interface LauncherPreset {
  readonly id: string;
  readonly plugin: string;
  readonly name: string;
  readonly description?: string;
  readonly kind: string;
  readonly api?: string;
  readonly base_url: string;
  readonly model?: string;
  readonly small_model?: string;
  readonly models?: readonly LauncherPresetModel[];
  readonly key_hint?: string;
  readonly models_error?: string;
  readonly auth?: string;
  readonly signup_url?: string;
  readonly display_name?: string;
}

export interface LauncherProbe {
  readonly name?: string;
  readonly base_url?: string;
  readonly auth?: string;
  readonly api_key?: string;
  readonly headers?: string;
  readonly model?: string;
  readonly preset?: string;
  readonly via_machine?: string;
}

export interface LauncherProbeResult {
  readonly ok: boolean;
  readonly ms?: number;
  readonly model?: string;
  readonly error?: string;
  readonly code?: string;
}

export interface LauncherAddedKept {
  readonly purpose: string;
  readonly reason: string;
}

export interface LauncherAdded {
  readonly launcher?: LauncherView;
  readonly assigned?: readonly string[];
  readonly kept?: readonly LauncherAddedKept[];
}

export interface LauncherCheck {
  readonly ok: boolean;
  readonly agent?: string;
  readonly model?: string;
  readonly answer?: string;
  readonly millis: number;
  readonly error?: string;
}

export interface LauncherQuotaUsage {
  readonly label: string;
  readonly period?: string;
  readonly requests: number;
  readonly tokens: number;
  readonly cost_usd?: number;
}

export interface LauncherQuotaWindow {
  readonly label: string;
  readonly used_ratio?: number;
  readonly used?: number;
  readonly limit?: number;
  readonly unit?: string;
  readonly resets_at?: string;
  readonly exhausted?: boolean;
}

export interface LauncherQuotaModelWindows {
  readonly model: string;
  readonly windows: readonly LauncherQuotaWindow[];
}

export interface LauncherQuotaPool {
  readonly name: string;
  readonly state?: string;
  readonly detail?: string;
  readonly windows?: readonly LauncherQuotaWindow[];
  readonly models?: readonly LauncherQuotaModelWindows[];
}

export interface LauncherQuota {
  readonly gateway: string;
  readonly gateway_name?: string;
  readonly key_name?: string;
  readonly usage?: readonly LauncherQuotaUsage[];
  readonly budget?: readonly LauncherQuotaWindow[];
  readonly pools?: readonly LauncherQuotaPool[];
  readonly note?: string;
}

export interface LauncherQuotaAnswer {
  readonly machine?: string;
  readonly checked_at?: string;
  readonly quota?: LauncherQuota;
  readonly error?: string;
  readonly unsupported?: boolean;
}

export interface ProviderScopeState {
  share: ScopeShare;
  machines: string[];
  work: string[];
  delivery: ScopeDelivery;
  ownService?: ScopeOwnService;
  keys: Record<string, string>;
  keyRefs: Record<string, boolean>;
  remove: string[];
}

export interface ScopeMachineInfo {
  readonly id: string;
  readonly name: string;
  readonly trust?: string;
  readonly pending?: boolean;
}

export interface LauncherNameValidation {
  readonly valid: boolean;
  readonly value: string;
  readonly problem: string;
}

export interface ProxyServerValidation {
  readonly valid: boolean;
  readonly problem: string;
}

export interface RcFileLauncherGroup {
  readonly file: string;
  readonly items: LauncherView[];
}

export interface GroupedLaunchersDirectory {
  readonly managed: LauncherView[];
  readonly rcFiles: RcFileLauncherGroup[];
  readonly onPath: LauncherView[];
  readonly builtin: LauncherView[];
  readonly hidden: LauncherView[];
  readonly totalMatched: number;
}

export interface AssignSummary {
  readonly assigned: string;
  readonly kept: readonly string[];
}

export interface ProbePayloadParams {
  readonly name?: string;
  readonly baseUrl?: string;
  readonly auth?: string;
  readonly apiKey?: string;
  readonly apiKeyByReference?: boolean;
  readonly headers?: string;
  readonly model?: string;
  readonly preset?: string;
  readonly viaMachine?: string;
}

export interface PresetSaveParams {
  readonly preset: LauncherPreset;
  readonly key: string;
  readonly keyByReference?: boolean;
  readonly name?: string;
  readonly displayName?: string;
  readonly model?: string;
  readonly assign?: boolean;
  readonly scopeShown?: boolean;
  readonly scope?: ProviderScopeState;
  readonly machines?: readonly ScopeMachineInfo[];
}

export interface LauncherSaveParams {
  readonly existing?: LauncherView;
  readonly name: string;
  readonly displayName?: string;
  readonly kind: ProviderKind;
  readonly baseUrl: string;
  readonly auth: string;
  readonly apiKey?: string;
  readonly apiKeyByReference?: boolean;
  readonly models: readonly ProviderModel[];
  readonly defaultModel: string;
  readonly smallModel?: string;
  readonly subagentModel?: string;
  readonly subagentForce?: boolean;
  readonly opusModel?: string;
  readonly sonnetModel?: string;
  readonly haikuModel?: string;
  readonly fableModel?: string;
  readonly effort?: string;
  readonly headers?: string;
  readonly clearHeaders?: boolean;
  readonly env?: string;
  readonly clearEnv?: boolean;
  readonly proxyMode: ProxyMode;
  readonly proxy?: string;
  readonly noProxy?: string;
  readonly timeoutMs?: string;
  readonly compactWindow?: string;
  readonly maxContext?: string;
  readonly providerKind?: string;
  readonly providerAgent?: string;
  readonly viaMachine?: string;
  readonly scopeShown?: boolean;
  readonly scope?: ProviderScopeState;
  readonly scopeMachinesAll?: readonly ScopeMachineInfo[];
}

export interface AssistantReadinessStep {
  readonly id?: string;
  readonly state: string;
  readonly title?: string;
  readonly detail?: string;
}

export interface AssistantReadinessProbe {
  readonly ok: boolean;
  readonly model?: string;
  readonly answer?: string;
  readonly millis?: number;
  readonly error?: string;
}

export interface AssistantReadiness {
  readonly claudeWorks: boolean;
  readonly machineName?: string;
  readonly probe?: AssistantReadinessProbe;
  readonly steps: readonly AssistantReadinessStep[];
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function hasOwn(rec: Record<string, Object>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(rec, key);
}

function strVal(rec: Record<string, Object>, key: string): string {
  const v = rec[key];
  return typeof v === 'string' ? v : '';
}

function optStr(rec: Record<string, Object>, key: string): string | undefined {
  const v = rec[key];
  return typeof v === 'string' ? v : undefined;
}

function optBool(rec: Record<string, Object>, key: string): boolean | undefined {
  const v = rec[key];
  return typeof v === 'boolean' ? v : undefined;
}

function optNum(rec: Record<string, Object>, key: string): number | undefined {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : undefined;
}

function strArray(rec: Record<string, Object>, key: string): string[] | undefined {
  const v = rec[key];
  if (!Array.isArray(v)) return undefined;
  const out: string[] = [];
  for (const item of v as Object[]) {
    if (typeof item === 'string') out.push(item);
  }
  return out;
}

function strRecord(rec: Record<string, Object>, key: string): Record<string, string> | undefined {
  const v = rec[key];
  if (!v || typeof v !== 'object' || Array.isArray(v)) return undefined;
  const src = v as Record<string, Object>;
  const out: Record<string, string> = {};
  for (const k of Object.keys(src)) {
    const val = src[k];
    if (typeof val === 'string') out[k] = val;
  }
  return out;
}

function hasControlOrWhitespace(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code <= 0x20 || code === 0x7f) return true;
  }
  return false;
}

function isValidPortStr(portStr: string): boolean {
  if (!/^\d{1,5}$/.test(portStr)) return false;
  const port = Number(portStr);
  return Number.isInteger(port) && port >= 1 && port <= 65535;
}

function isValidIpv6Literal(inner: string): boolean {
  return inner.includes(':') && /^[0-9a-fA-F:.]+$/.test(inner);
}

export function extractUrlHost(rawUrl: string | undefined | null): string {
  if (!rawUrl) return '';
  const trimmed = rawUrl.trim();
  if (!trimmed || hasControlOrWhitespace(trimmed)) return '';
  const match = /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\/([^/?#]+)/.exec(trimmed);
  if (!match) return '';
  let authority = match[1];
  if (authority.includes('\\')) return '';
  const atIdx = authority.lastIndexOf('@');
  if (atIdx >= 0) authority = authority.slice(atIdx + 1);
  if (!authority) return '';
  if (authority.startsWith('[')) {
    const closeIdx = authority.indexOf(']');
    if (closeIdx <= 1) return '';
    const inner = authority.slice(1, closeIdx);
    if (!isValidIpv6Literal(inner)) return '';
    const afterBracket = authority.slice(closeIdx + 1);
    if (afterBracket && (!afterBracket.startsWith(':') || !isValidPortStr(afterBracket.slice(1)))) return '';
    return inner.toLowerCase();
  }
  if (authority.includes('[') || authority.includes(']')) return '';
  const colonIdx = authority.indexOf(':');
  let host = authority;
  if (colonIdx >= 0) {
    if (authority.indexOf(':', colonIdx + 1) >= 0) return '';
    const portStr = authority.slice(colonIdx + 1);
    if (!isValidPortStr(portStr)) return '';
    host = authority.slice(0, colonIdx);
  }
  if (!host || !/^[A-Za-z0-9.-]+$/.test(host)) return '';
  return host.toLowerCase();
}

export function isHttpUrl(rawUrl: string | undefined | null): boolean {
  if (!rawUrl) return false;
  const trimmed = rawUrl.trim();
  if (!trimmed || hasControlOrWhitespace(trimmed)) return false;
  const match = /^(https?):\/\/([^/?#]+)/i.exec(trimmed);
  if (!match) return false;
  return extractUrlHost(trimmed).length > 0;
}

export function launcherNameProblem(name: string): string {
  const n = name.trim();
  if (!n) return '';
  if (!LAUNCHER_NAME_REGEX.test(n)) {
    return 'Names can only use letters, digits, _, and -, and must start with a letter or _';
  }
  if (RESERVED_LAUNCHER_NAMES.includes(n)) {
    return `Can't be named ${n}`;
  }
  return '';
}

export function validateLauncherName(name: string): LauncherNameValidation {
  const value = name.trim();
  if (!value) {
    return { valid: false, value: '', problem: 'Name is required' };
  }
  const problem = launcherNameProblem(value);
  return {
    valid: problem === '',
    value: value,
    problem: problem
  };
}

export function isManagedLauncher(l: LauncherView): boolean {
  return l.source === 'persona' || l.source === 'jarvis';
}

export function isBuiltinLauncher(l: LauncherView): boolean {
  return l.source === 'builtin';
}

export function launcherTitle(l: LauncherView): string {
  const display = l.display_name ? l.display_name.trim() : '';
  return display || l.name;
}

export function launcherRcFileTitle(l: LauncherView): string {
  if (l.rc_files && l.rc_files.length > 0) {
    return l.rc_files.join(' / ');
  }
  return '~/.zshrc';
}

export function groupLaunchersForDirectory(
  launchers: readonly LauncherView[],
  query: string,
  machineNames: Record<string, string> = {}
): GroupedLaunchersDirectory {
  const q = query.trim().toLowerCase();
  const matched = launchers.filter((l: LauncherView): boolean => {
    if (!q) return true;
    const fields: string[] = [
      l.name,
      l.display_name || '',
      l.model || '',
      l.small_model || '',
      l.base_url || ''
    ];
    for (const id of (l.machines || [])) {
      fields.push(machineNames[id] || id);
    }
    return fields.some((f: string): boolean => f.toLowerCase().includes(q));
  });

  const managed: LauncherView[] = [];
  const builtin: LauncherView[] = [];
  const rcFileMap: Record<string, LauncherView[]> = {};
  const onPath: LauncherView[] = [];
  const hidden: LauncherView[] = [];

  for (const l of matched) {
    if (isManagedLauncher(l)) {
      managed.push(l);
    } else if (isBuiltinLauncher(l)) {
      builtin.push(l);
    } else if (l.hidden === true) {
      hidden.push(l);
    } else if (l.source === 'zshrc') {
      const fileTitle = launcherRcFileTitle(l);
      if (!hasOwn(rcFileMap, fileTitle)) rcFileMap[fileTitle] = [];
      rcFileMap[fileTitle].push(l);
    } else {
      onPath.push(l);
    }
  }

  const rcFiles: RcFileLauncherGroup[] = Object.keys(rcFileMap)
    .sort()
    .map((file: string): RcFileLauncherGroup => ({ file: file, items: rcFileMap[file] }));

  return {
    managed: managed,
    rcFiles: rcFiles,
    onPath: onPath,
    builtin: builtin,
    hidden: hidden,
    totalMatched: matched.length
  };
}

export function deriveProxyMode(proxy: string, noProxy: string, gatewayHost: string): ProxyMode {
  if (proxy.trim().length > 0) return 'manual';
  const hosts = noProxy
    .toLowerCase()
    .split(/[,\s]+/)
    .filter((item: string): boolean => item.length > 0);
  const gw = gatewayHost.trim().toLowerCase();
  if (gw && hosts.length === 1 && hosts[0] === gw) return 'direct';
  return 'follow';
}

export function proxyValues(
  mode: ProxyMode,
  proxy: string,
  noProxy: string,
  gatewayHost: string
): { proxy: string; no_proxy: string } {
  if (mode === 'follow') {
    return { proxy: '', no_proxy: noProxy.trim() };
  }
  if (mode === 'direct') {
    return { proxy: '', no_proxy: gatewayHost.trim().toLowerCase() };
  }
  return { proxy: proxy.trim(), no_proxy: noProxy.trim() };
}

export function validateProxyServer(rawServer: string, mode: ProxyMode = 'manual'): ProxyServerValidation {
  if (mode !== 'manual') return { valid: true, problem: '' };
  const server = rawServer.trim();
  if (!server) {
    return {
      valid: false,
      problem: 'Enter the proxy server, or choose Follow This Computer.'
    };
  }
  const formatErr: ProxyServerValidation = {
    valid: false,
    problem: 'The proxy starts with http://, https:// or socks5://, like http://127.0.0.1:7890.'
  };
  if (hasControlOrWhitespace(server)) {
    return formatErr;
  }
  const schemeMatch = /^(https?|socks5h?):\/\/(.*)$/i.exec(server);
  if (!schemeMatch) {
    return formatErr;
  }
  const rest = schemeMatch[2];
  const authority = rest.split(/[/?#]/)[0];
  if (!authority) {
    return formatErr;
  }
  if (authority.includes('@')) {
    return {
      valid: false,
      problem: "The proxy can't include a user name or password."
    };
  }
  if (authority.includes('\\')) {
    return formatErr;
  }
  if (authority.startsWith('[')) {
    const closeIdx = authority.indexOf(']');
    if (closeIdx <= 1) {
      return formatErr;
    }
    const inner = authority.slice(1, closeIdx);
    if (!isValidIpv6Literal(inner)) {
      return formatErr;
    }
    const afterBracket = authority.slice(closeIdx + 1);
    if (afterBracket && (!afterBracket.startsWith(':') || !isValidPortStr(afterBracket.slice(1)))) {
      return formatErr;
    }
    return { valid: true, problem: '' };
  }
  if (authority.includes('[') || authority.includes(']')) {
    return formatErr;
  }
  if (authority.startsWith(':')) {
    if (!isValidPortStr(authority.slice(1))) {
      return formatErr;
    }
    return { valid: true, problem: '' };
  }
  const colonIdx = authority.indexOf(':');
  let host = authority;
  if (colonIdx >= 0) {
    host = authority.slice(0, colonIdx);
    const portStr = authority.slice(colonIdx + 1);
    if (!host || !isValidPortStr(portStr)) {
      return formatErr;
    }
  }
  if (!/^[A-Za-z0-9.-]+$/.test(host)) {
    return formatErr;
  }
  return { valid: true, problem: '' };
}

export function buildProbePayload(params: ProbePayloadParams): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (params.name) payload['name'] = params.name;
  if (params.baseUrl) payload['base_url'] = params.baseUrl;
  if (params.auth) payload['auth'] = params.auth;
  const trimmedKey = params.apiKey ? params.apiKey.trim() : '';
  if (trimmedKey && !params.apiKeyByReference) {
    payload['api_key'] = trimmedKey;
  }
  if (params.headers !== undefined && params.headers !== '') {
    payload['headers'] = params.headers;
  }
  if (params.model) payload['model'] = params.model;
  if (params.preset) payload['preset'] = params.preset;
  if (params.viaMachine !== undefined && params.viaMachine !== '') {
    payload['via_machine'] = params.viaMachine;
  }
  return payload;
}

export function presetRunsClaude(preset: LauncherPreset): boolean {
  return preset.kind !== 'api' || !preset.api || preset.api === 'messages';
}

export function presetIsTestable(preset: LauncherPreset): boolean {
  if (!preset.api) return true;
  return ['messages', 'responses', 'chat'].includes(preset.api);
}

export function presetDefaultModel(preset: LauncherPreset): string {
  if (preset.model && preset.model.length > 0) return preset.model;
  if (preset.models && preset.models.length > 0) return preset.models[0].id;
  return '';
}

export function presetTitle(preset: LauncherPreset): string {
  const d = preset.display_name ? preset.display_name.trim() : '';
  return d || preset.name;
}

export function defaultProviderScopeState(): ProviderScopeState {
  return {
    share: 'all',
    machines: [],
    work: [],
    delivery: 'on_demand',
    ownService: undefined,
    keys: {},
    keyRefs: {},
    remove: []
  };
}

export interface ScopeStatePatch {
  readonly share?: ScopeShare;
  readonly machines?: string[];
  readonly work?: string[];
  readonly delivery?: ScopeDelivery;
  readonly ownService?: ScopeOwnService;
}

export function cloneScopeState(scope: ProviderScopeState, patch: ScopeStatePatch = {}): ProviderScopeState {
  return {
    share: patch.share !== undefined ? patch.share : scope.share,
    machines: patch.machines !== undefined ? patch.machines.slice() : scope.machines.slice(),
    work: patch.work !== undefined ? patch.work.slice() : scope.work.slice(),
    delivery: patch.delivery !== undefined ? patch.delivery : scope.delivery,
    ownService: patch.ownService !== undefined ? patch.ownService : scope.ownService,
    keys: scope.keys,
    keyRefs: scope.keyRefs,
    remove: scope.remove.slice()
  };
}

export function toggleScopeMachine(scope: ProviderScopeState, machineId: string): ProviderScopeState {
  const exists = scope.machines.includes(machineId);
  const next = exists
    ? scope.machines.filter((id: string): boolean => id !== machineId)
    : scope.machines.concat([machineId]);
  return cloneScopeState(scope, { machines: next });
}

export function choosableScopeMachines(
  all: readonly ScopeMachineInfo[],
  chosen: readonly string[]
): ScopeMachineInfo[] {
  const out: ScopeMachineInfo[] = [];
  const seen = new Set<string>();
  for (const m of all) {
    if ((!m.pending || chosen.includes(m.id)) && !seen.has(m.id)) {
      seen.add(m.id);
      out.push(m);
    }
  }
  for (const id of chosen) {
    if (!seen.has(id)) {
      seen.add(id);
      out.push({ id: id, name: id });
    }
  }
  return out;
}

export function scopeStateFromLauncher(view: LauncherView | undefined): ProviderScopeState | undefined {
  if (!view || !view.share) return undefined;
  const rawShare = view.share;
  if (rawShare !== 'all' && rawShare !== 'selected' && rawShare !== 'none') return undefined;
  const ids = (view.scope_machines || []).slice();
  const keyRefs: Record<string, boolean> = {};
  if (view.machine_key_references) {
    for (const k of Object.keys(view.machine_key_references)) {
      keyRefs[k] = true;
    }
  }
  return {
    share: rawShare,
    machines: rawShare === 'selected' ? ids : [],
    work: rawShare === 'all' ? ids : [],
    delivery: view.delivery === 'push' ? 'push' : 'on_demand',
    ownService: view.own_service === 'use' ? 'use' : 'skip',
    keys: {},
    keyRefs: keyRefs,
    remove: []
  };
}

function scopeMachinesForState(scope: ProviderScopeState): string[] {
  if (scope.share === 'selected') return scope.machines.slice();
  if (scope.share === 'all') return scope.work.slice();
  return [];
}

function effectiveOwnService(scope: ProviderScopeState, assign: boolean, kind: string): ScopeOwnService {
  if (scope.ownService !== undefined) return scope.ownService;
  return assign || kind === 'api' ? 'use' : 'skip';
}

function keyAllowedMachines(scope: ProviderScopeState, all: readonly ScopeMachineInfo[]): string[] {
  if (scope.share === 'none') return [];
  if (scope.share === 'selected') return scope.machines.slice();
  const out = all
    .filter((m: ScopeMachineInfo): boolean => !m.pending && m.trust !== 'work')
    .map((m: ScopeMachineInfo): string => m.id);
  for (const id of scope.work) {
    if (!out.includes(id)) out.push(id);
  }
  return out;
}

function applyScopeFields(
  payload: Record<string, Object>,
  scope: ProviderScopeState,
  old: LauncherView | undefined,
  all: readonly ScopeMachineInfo[],
  assign: boolean,
  kind: string
): void {
  const ids = scopeMachinesForState(scope);
  const own = effectiveOwnService(scope, assign, kind);
  if (old && old.share) {
    const shareChanged = scope.share !== old.share;
    const oldIds = old.scope_machines || [];
    const sameIds = ids.length === oldIds.length && ids.every((id: string): boolean => oldIds.includes(id));
    if (shareChanged) payload['share'] = scope.share;
    if (shareChanged || !sameIds) payload['scope_machines'] = ids;
    if (scope.delivery !== (old.delivery || 'on_demand')) payload['delivery'] = scope.delivery;
    if (own !== (old.own_service || 'skip')) payload['own_service'] = own;
  } else {
    if (scope.share !== 'all') payload['share'] = scope.share;
    if (ids.length > 0) payload['scope_machines'] = ids;
    if (scope.delivery !== 'on_demand') payload['delivery'] = scope.delivery;
    if (scope.ownService !== undefined && own !== (assign || kind === 'api' ? 'use' : 'skip')) {
      payload['own_service'] = own;
    }
  }

  const allowed = keyAllowedMachines(scope, all).concat(old?.key_machines || []);
  const machineKeys: Record<string, Object> = {};
  const machineRefs: Record<string, Object> = {};
  let hasKeys = false;
  let hasRefs = false;
  for (const id of Object.keys(scope.keys)) {
    const trimmed = scope.keys[id].trim();
    if (!trimmed || !allowed.includes(id)) continue;
    if (scope.keyRefs[id]) {
      machineRefs[id] = trimmed;
      hasRefs = true;
    } else {
      machineKeys[id] = trimmed;
      hasKeys = true;
    }
  }
  for (const id of scope.remove) {
    if (!hasOwn(machineKeys, id) && !hasOwn(machineRefs, id)) {
      machineKeys[id] = '';
      hasKeys = true;
    }
  }
  if (hasKeys) payload['machine_keys'] = machineKeys;
  if (hasRefs) payload['machine_key_references'] = machineRefs;
}

export function buildPresetSavePayload(params: PresetSaveParams): Record<string, Object> {
  const p = params.preset;
  const trimmedKey = params.key.trim();
  const model = (params.model || '').trim();
  const defModel = presetDefaultModel(p);
  const assigning = presetRunsClaude(p) && params.assign === true;

  const payload: Record<string, Object> = {};
  payload['name'] = (params.name || '').trim();
  payload['base_url'] = '';
  payload['model'] = model === defModel ? '' : model;
  payload['small_model'] = '';
  payload['subagent_model'] = '';
  payload['custom_model'] = '';
  payload['custom_model_name'] = '';
  payload['custom_model_description'] = '';
  payload['args'] = [];
  payload['preset'] = p.id;
  payload['display_name'] = (params.displayName || '').trim();
  if (params.keyByReference) {
    payload['api_key_reference'] = trimmedKey;
  } else {
    payload['api_key'] = trimmedKey;
  }
  if (assigning) {
    payload['assign'] = ASSIGN_PURPOSES.slice();
  }
  if (params.scopeShown && params.scope) {
    applyScopeFields(payload, params.scope, undefined, params.machines || [], assigning, p.kind);
  }
  return payload;
}

function parseIntOrZero(raw: string | undefined): number {
  if (!raw) return 0;
  const n = Number.parseInt(raw.trim(), 10);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

export function resolveHeadersValue(headers: string | undefined, clearHeaders: boolean | undefined): string | undefined {
  const trimmed = (headers || '').trim();
  if (trimmed.length > 0) return trimmed;
  return clearHeaders ? '' : undefined;
}

export function resolveEnvValue(env: string | undefined, clearEnv: boolean | undefined): string | undefined {
  const raw = env || '';
  if (raw.trim().length > 0) {
    return raw.replace(/\s+$/, '');
  }
  return clearEnv ? '' : undefined;
}

export function buildLauncherSavePayload(params: LauncherSaveParams): Record<string, Object> {
  const e = params.existing;
  const address = params.kind === 'anthropic' ? ANTHROPIC_OFFICIAL_URL : params.baseUrl.trim();
  const authMode = params.kind === 'anthropic' ? 'api_key' : (params.auth || 'api_key');
  const gatewayHost = extractUrlHost(address);
  const pv = proxyValues(params.proxyMode, params.proxy || '', params.noProxy || '', gatewayHost);
  const providerKind = params.providerKind || e?.kind || 'launcher';

  const modelsOut: Record<string, Object>[] = params.models.map((m: ProviderModel): Record<string, Object> => {
    const rec: Record<string, Object> = {};
    rec['id'] = m.id;
    if (m.name !== undefined && m.name !== '') rec['name'] = m.name;
    if (m.context_window !== undefined && m.context_window > 0) rec['context_window'] = m.context_window;
    if (m.efforts && m.efforts.length > 0) rec['efforts'] = m.efforts.slice();
    if (m.default_effort !== undefined && m.default_effort !== '') rec['default_effort'] = m.default_effort;
    return rec;
  });

  const payload: Record<string, Object> = {};
  payload['name'] = params.name.trim();
  if (params.displayName !== undefined && params.displayName.trim() !== '') {
    payload['display_name'] = params.displayName.trim();
  }
  payload['base_url'] = address;
  payload['model'] = params.defaultModel.trim();
  payload['small_model'] = (params.smallModel || '').trim();
  payload['subagent_model'] = (params.subagentModel || '').trim();
  payload['custom_model'] = e?.custom_model || '';
  payload['custom_model_name'] = e?.custom_model_name || '';
  payload['custom_model_description'] = e?.custom_model_description || '';
  payload['args'] = e?.args ? e.args.slice() : [];
  payload['kind'] = providerKind;
  payload['api'] = e?.api || 'messages';
  payload['auth'] = authMode;
  payload['models'] = modelsOut;
  payload['opus_model'] = (params.opusModel || '').trim();
  payload['sonnet_model'] = (params.sonnetModel || '').trim();
  payload['haiku_model'] = (params.haikuModel || '').trim();
  payload['fable_model'] = (params.fableModel || '').trim();
  payload['subagent_force'] = params.subagentForce === true;
  payload['proxy'] = pv.proxy;
  payload['no_proxy'] = pv.no_proxy;
  payload['timeout_ms'] = parseIntOrZero(params.timeoutMs);
  payload['compact_window'] = parseIntOrZero(params.compactWindow);
  payload['max_context'] = parseIntOrZero(params.maxContext);
  payload['effort'] = (params.effort || '').trim();

  const trimmedKey = (params.apiKey || '').trim();
  if (trimmedKey) {
    if (params.apiKeyByReference) {
      payload['api_key_reference'] = trimmedKey;
    } else {
      payload['api_key'] = trimmedKey;
    }
  }

  const headersVal = resolveHeadersValue(params.headers, params.clearHeaders);
  if (headersVal !== undefined) payload['headers'] = headersVal;
  const envVal = resolveEnvValue(params.env, params.clearEnv);
  if (envVal !== undefined) payload['env'] = envVal;

  if (!e && params.providerAgent) {
    payload['agent'] = params.providerAgent;
  } else if (e?.agent) {
    payload['agent'] = e.agent;
  }

  if (params.scopeShown && params.scope) {
    applyScopeFields(payload, params.scope, e, params.scopeMachinesAll || [], false, providerKind);
  }
  if (providerKind === 'api' && params.viaMachine !== undefined && params.viaMachine !== (e?.via_machine || '')) {
    payload['via_machine'] = params.viaMachine;
  }
  return payload;
}

export function assignPurposeLabel(id: string): string {
  if (id === 'assistant') return 'Main Chat';
  if (id === 'agent.new') return 'New agents';
  return id;
}

export function formatAssignSummary(added: LauncherAdded | undefined, asked: boolean): AssignSummary {
  if (!asked || !added || !added.assigned) {
    return { assigned: '', kept: [] };
  }
  const list = added.assigned;
  let assignedText = '';
  if (ASSIGN_PURPOSES.every((p: string): boolean => list.includes(p)) && list.length === ASSIGN_PURPOSES.length) {
    assignedText = 'The main conversation and new agents now use it.';
  } else if (list.length > 0) {
    assignedText = `${list.map(assignPurposeLabel).join(', ')} now uses it.`;
  }

  const keptLines = (added.kept || []).map((k: LauncherAddedKept): string => {
    const p = assignPurposeLabel(k.purpose);
    switch (k.reason) {
      case 'customized':
        return `${p} unchanged: you had changed it, so your choice stays.`;
      case 'incompatible':
        return `${p} unchanged: it can't use this provider.`;
      case 'failed':
        return `${p} wasn't switched: you can pick it yourself in Model Settings.`;
      default:
        return `${p} unchanged.`;
    }
  });

  return {
    assigned: assignedText,
    kept: keptLines
  };
}

function parseQuotaWindow(raw: Object | undefined): LauncherQuotaWindow {
  const rec = asRecord(raw);
  return {
    label: strVal(rec, 'label'),
    used_ratio: optNum(rec, 'used_ratio'),
    used: optNum(rec, 'used'),
    limit: optNum(rec, 'limit'),
    unit: optStr(rec, 'unit'),
    resets_at: optStr(rec, 'resets_at'),
    exhausted: optBool(rec, 'exhausted')
  };
}

function parseQuotaPool(raw: Object | undefined): LauncherQuotaPool {
  const rec = asRecord(raw);
  const rawWindows = rec['windows'];
  const windows: LauncherQuotaWindow[] = [];
  if (Array.isArray(rawWindows)) {
    for (const w of rawWindows as Object[]) windows.push(parseQuotaWindow(w));
  }
  const rawModels = rec['models'];
  const models: LauncherQuotaModelWindows[] = [];
  if (Array.isArray(rawModels)) {
    for (const item of rawModels as Object[]) {
      const mRec = asRecord(item);
      const mWins: LauncherQuotaWindow[] = [];
      if (Array.isArray(mRec['windows'])) {
        for (const w of mRec['windows'] as Object[]) mWins.push(parseQuotaWindow(w));
      }
      models.push({ model: strVal(mRec, 'model'), windows: mWins });
    }
  }
  return {
    name: strVal(rec, 'name'),
    state: optStr(rec, 'state'),
    detail: optStr(rec, 'detail'),
    windows: windows.length > 0 ? windows : undefined,
    models: models.length > 0 ? models : undefined
  };
}

function parseQuotaUsage(raw: Object | undefined): LauncherQuotaUsage {
  const rec = asRecord(raw);
  return {
    label: strVal(rec, 'label'),
    period: optStr(rec, 'period'),
    requests: optNum(rec, 'requests') || 0,
    tokens: optNum(rec, 'tokens') || 0,
    cost_usd: optNum(rec, 'cost_usd')
  };
}

export function parseLauncherQuota(raw: Object | undefined | null): LauncherQuotaAnswer | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const rec = asRecord(raw);
  const qRaw = rec['quota'];
  let quota: LauncherQuota | undefined;
  if (qRaw && typeof qRaw === 'object' && !Array.isArray(qRaw)) {
    const qRec = asRecord(qRaw);
    const usage: LauncherQuotaUsage[] = [];
    if (Array.isArray(qRec['usage'])) {
      for (const u of qRec['usage'] as Object[]) usage.push(parseQuotaUsage(u));
    }
    const budget: LauncherQuotaWindow[] = [];
    if (Array.isArray(qRec['budget'])) {
      for (const w of qRec['budget'] as Object[]) budget.push(parseQuotaWindow(w));
    }
    const pools: LauncherQuotaPool[] = [];
    if (Array.isArray(qRec['pools'])) {
      for (const p of qRec['pools'] as Object[]) pools.push(parseQuotaPool(p));
    }
    quota = {
      gateway: strVal(qRec, 'gateway'),
      gateway_name: optStr(qRec, 'gateway_name'),
      key_name: optStr(qRec, 'key_name'),
      usage: usage.length > 0 ? usage : undefined,
      budget: budget.length > 0 ? budget : undefined,
      pools: pools.length > 0 ? pools : undefined,
      note: optStr(qRec, 'note')
    };
  }
  return {
    machine: optStr(rec, 'machine'),
    checked_at: optStr(rec, 'checked_at'),
    quota: quota,
    error: optStr(rec, 'error'),
    unsupported: optBool(rec, 'unsupported')
  };
}

export function parseProviderModel(raw: Object | undefined): ProviderModel | undefined {
  const rec = asRecord(raw);
  const id = strVal(rec, 'id');
  if (!id) return undefined;
  return {
    id: id,
    name: optStr(rec, 'name'),
    context_window: optNum(rec, 'context_window'),
    efforts: strArray(rec, 'efforts'),
    default_effort: optStr(rec, 'default_effort')
  };
}

function parseSecretReference(raw: Object | undefined): SecretReference | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const rec = asRecord(raw);
  return {
    provider: optStr(rec, 'provider'),
    ref: optStr(rec, 'ref'),
    key: optStr(rec, 'key'),
    label: optStr(rec, 'label')
  };
}

function parseLauncherDetail(raw: Object | undefined): LauncherDetail {
  const rec = asRecord(raw);
  const models: LauncherDetailModelTier[] = [];
  if (Array.isArray(rec['models'])) {
    for (const item of rec['models'] as Object[]) {
      const mRec = asRecord(item);
      models.push({
        role: strVal(mRec, 'role'),
        env: strVal(mRec, 'env'),
        model: strVal(mRec, 'model')
      });
    }
  }
  const env: LauncherDetailEnvVar[] = [];
  if (Array.isArray(rec['env'])) {
    for (const item of rec['env'] as Object[]) {
      const eRec = asRecord(item);
      env.push({ key: strVal(eRec, 'key'), value: strVal(eRec, 'value') });
    }
  }
  return {
    agent: optStr(rec, 'agent'),
    base_url: optStr(rec, 'base_url'),
    auth: optStr(rec, 'auth'),
    models: models.length > 0 ? models : undefined,
    context_window: optNum(rec, 'context_window'),
    compact_window: optNum(rec, 'compact_window'),
    effort: optStr(rec, 'effort'),
    timeout_ms: optNum(rec, 'timeout_ms'),
    args: strArray(rec, 'args'),
    env: env.length > 0 ? env : undefined,
    error: optStr(rec, 'error')
  };
}

export function parseLauncherView(raw: Object | undefined): LauncherView | undefined {
  const rec = asRecord(raw);
  const name = strVal(rec, 'name');
  if (!name) return undefined;

  const models: ProviderModel[] = [];
  if (Array.isArray(rec['models'])) {
    for (const item of rec['models'] as Object[]) {
      const m = parseProviderModel(item);
      if (m) models.push(m);
    }
  }

  let details: Record<string, LauncherDetail> | undefined;
  const rawDetails = rec['details'];
  if (rawDetails && typeof rawDetails === 'object' && !Array.isArray(rawDetails)) {
    const detRec = asRecord(rawDetails);
    const out: Record<string, LauncherDetail> = {};
    for (const k of Object.keys(detRec)) {
      out[k] = parseLauncherDetail(detRec[k]);
    }
    details = out;
  }

  let machineKeyRefs: Record<string, SecretReference> | undefined;
  const rawMRefs = rec['machine_key_references'];
  if (rawMRefs && typeof rawMRefs === 'object' && !Array.isArray(rawMRefs)) {
    const mrRec = asRecord(rawMRefs);
    const out: Record<string, SecretReference> = {};
    for (const k of Object.keys(mrRec)) {
      const ref = parseSecretReference(mrRec[k]);
      if (ref) out[k] = ref;
    }
    machineKeyRefs = out;
  }

  return {
    name: name,
    source: strVal(rec, 'source'),
    base_url: optStr(rec, 'base_url'),
    model: optStr(rec, 'model'),
    small_model: optStr(rec, 'small_model'),
    subagent_model: optStr(rec, 'subagent_model'),
    custom_model: optStr(rec, 'custom_model'),
    custom_model_name: optStr(rec, 'custom_model_name'),
    custom_model_description: optStr(rec, 'custom_model_description'),
    args: strArray(rec, 'args'),
    has_key: optBool(rec, 'has_key'),
    kind: optStr(rec, 'kind'),
    api: optStr(rec, 'api'),
    auth: optStr(rec, 'auth'),
    machines: strArray(rec, 'machines'),
    hidden: optBool(rec, 'hidden'),
    definitions: strRecord(rec, 'definitions'),
    details: details,
    models: Array.isArray(rec['models']) ? models : undefined,
    opus_model: optStr(rec, 'opus_model'),
    sonnet_model: optStr(rec, 'sonnet_model'),
    haiku_model: optStr(rec, 'haiku_model'),
    fable_model: optStr(rec, 'fable_model'),
    subagent_force: optBool(rec, 'subagent_force'),
    has_headers: optBool(rec, 'has_headers'),
    has_env: optBool(rec, 'has_env'),
    proxy: optStr(rec, 'proxy'),
    no_proxy: optStr(rec, 'no_proxy'),
    timeout_ms: optNum(rec, 'timeout_ms'),
    compact_window: optNum(rec, 'compact_window'),
    max_context: optNum(rec, 'max_context'),
    effort: optStr(rec, 'effort'),
    origin: optStr(rec, 'origin'),
    display_name: optStr(rec, 'display_name'),
    rc_files: strArray(rec, 'rc_files'),
    stale: strArray(rec, 'stale'),
    versions: strRecord(rec, 'versions'),
    agent: optStr(rec, 'agent'),
    share: optStr(rec, 'share'),
    scope_machines: strArray(rec, 'scope_machines'),
    delivery: optStr(rec, 'delivery'),
    own_service: optStr(rec, 'own_service'),
    key_machines: strArray(rec, 'key_machines'),
    key_reference: parseSecretReference(rec['key_reference']),
    machine_key_references: machineKeyRefs,
    legacy_scope: optBool(rec, 'legacy_scope'),
    via_machine: optStr(rec, 'via_machine')
  };
}

export function parseLauncherSyncList(raw: Object | undefined): LauncherSync[] {
  if (!Array.isArray(raw)) return [];
  const out: LauncherSync[] = [];
  for (const item of raw as Object[]) {
    const rec = asRecord(item);
    const machine = strVal(rec, 'machine');
    if (!machine) continue;
    out.push({
      machine: machine,
      name: optStr(rec, 'name'),
      state: strVal(rec, 'state') || 'error',
      error: optStr(rec, 'error'),
      shell: optStr(rec, 'shell'),
      rc_file: optStr(rec, 'rc_file'),
      synced_at: optStr(rec, 'synced_at')
    });
  }
  return out;
}

export function parseLauncherPreset(raw: Object | undefined): LauncherPreset | undefined {
  const rec = asRecord(raw);
  const id = strVal(rec, 'id');
  if (!id) return undefined;
  const models: LauncherPresetModel[] = [];
  if (Array.isArray(rec['models'])) {
    for (const item of rec['models'] as Object[]) {
      const mRec = asRecord(item);
      const mid = strVal(mRec, 'id');
      if (mid) models.push({ id: mid, name: optStr(mRec, 'name') });
    }
  }
  return {
    id: id,
    plugin: strVal(rec, 'plugin'),
    name: strVal(rec, 'name') || id,
    description: optStr(rec, 'description'),
    kind: strVal(rec, 'kind') || 'launcher',
    api: optStr(rec, 'api'),
    base_url: strVal(rec, 'base_url'),
    model: optStr(rec, 'model'),
    small_model: optStr(rec, 'small_model'),
    models: Array.isArray(rec['models']) ? models : undefined,
    key_hint: optStr(rec, 'key_hint'),
    models_error: optStr(rec, 'models_error'),
    auth: optStr(rec, 'auth'),
    signup_url: optStr(rec, 'signup_url'),
    display_name: optStr(rec, 'display_name')
  };
}

export function parseLauncherProbeResult(raw: Object | undefined): LauncherProbeResult {
  const rec = asRecord(raw);
  return {
    ok: optBool(rec, 'ok') === true,
    ms: optNum(rec, 'ms'),
    model: optStr(rec, 'model'),
    error: optStr(rec, 'error'),
    code: optStr(rec, 'code')
  };
}

export function parseLauncherAdded(raw: Object | undefined): LauncherAdded {
  const rec = asRecord(raw);
  const kept: LauncherAddedKept[] = [];
  if (Array.isArray(rec['kept'])) {
    for (const item of rec['kept'] as Object[]) {
      const kRec = asRecord(item);
      const purpose = strVal(kRec, 'purpose');
      if (purpose) kept.push({ purpose: purpose, reason: strVal(kRec, 'reason') });
    }
  }
  return {
    launcher: parseLauncherView(rec['launcher']),
    assigned: strArray(rec, 'assigned'),
    kept: kept.length > 0 ? kept : undefined
  };
}

export function parseLauncherCheck(raw: Object | undefined): LauncherCheck {
  const rec = asRecord(raw);
  const inner = hasOwn(rec, 'check') ? asRecord(rec['check']) : rec;
  return {
    ok: optBool(inner, 'ok') === true,
    agent: optStr(inner, 'agent'),
    model: optStr(inner, 'model'),
    answer: optStr(inner, 'answer'),
    millis: optNum(inner, 'millis') || 0,
    error: optStr(inner, 'error')
  };
}

export function parseAssistantReadiness(raw: Object | undefined): AssistantReadiness {
  const rec = asRecord(raw);
  const steps: AssistantReadinessStep[] = [];
  if (Array.isArray(rec['steps'])) {
    for (const item of rec['steps'] as Object[]) {
      const sRec = asRecord(item);
      steps.push({
        id: optStr(sRec, 'id'),
        state: strVal(sRec, 'state'),
        title: optStr(sRec, 'title'),
        detail: optStr(sRec, 'detail')
      });
    }
  }
  const probeRec = asRecord(rec['probe']);
  const probe: AssistantReadinessProbe | undefined = Object.keys(probeRec).length > 0
    ? {
        ok: optBool(probeRec, 'ok') === true,
        model: optStr(probeRec, 'model'),
        answer: optStr(probeRec, 'answer'),
        millis: optNum(probeRec, 'millis'),
        error: optStr(probeRec, 'error')
      }
    : undefined;
  const machineRec = asRecord(rec['machine']);
  const claudeStep = steps.find((s: AssistantReadinessStep): boolean => s.id === 'claude');
  const claudeWorks = optBool(rec, 'claude_works') === true ||
    (claudeStep?.state === 'ok' && probe?.ok === true);
  return {
    claudeWorks: claudeWorks,
    machineName: optStr(machineRec, 'name'),
    probe: probe,
    steps: steps
  };
}

export function formatQuotaAmount(w: LauncherQuotaWindow): string {
  if (w.exhausted === true && (w.used_ratio ?? 1) >= 1) return 'Used up';
  if (w.used !== undefined && w.limit !== undefined) {
    if (w.unit === 'usd') {
      const fmt = (v: number): string => v >= 100 ? v.toFixed(0) : v.toFixed(2);
      return `$${fmt(w.used)} / $${fmt(w.limit)}`;
    }
    if (w.unit === 'tokens') return `${Math.round(w.used)} / ${Math.round(w.limit)} tokens`;
    if (w.unit === 'requests') return `${Math.round(w.used)} / ${Math.round(w.limit)} requests`;
    if (w.unit === 'credits') return `${Math.round(w.used)} / ${Math.round(w.limit)}`;
  }
  if (w.used_ratio !== undefined) return `${Math.round(w.used_ratio * 100)}% used`;
  return '—';
}
