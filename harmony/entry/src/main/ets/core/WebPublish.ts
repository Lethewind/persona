/**
 * Pure models, origin safety checks, permanent-deletion helpers for Web Publishing
 * (#25081 / #25174 / #25266 / #25333 / #6d9ba8e03b), AND pure presentation/wire
 * helpers for Hub Web-Dev Update Source Picker & Progress (#25464 / #25503).
 *
 * Zero ArkUI / @kit dependencies so every origin rule, version check, and
 * update-source contract runs in host Node tests.
 */

import { isMeaningfulTime } from './TimeRule.ts';

export const WEB_PUBLISH_TOOL_NAME = 'web_publish';

export type WebPublishEffectiveStatus = 'active' | 'expired' | 'revoked';
export type WebPublishNetworkLevel = 'offline' | 'standard' | 'open' | 'unknown';
export type WebPublishLifetime = 'keep' | '1d' | '7d' | '30d' | 'long_term';
export type WebPublishSourceKind = 'owner_upload' | 'assistant_tool' | 'agent_session' | 'unknown';
export type WebPublishDraftStatus = 'pending' | 'published' | 'declined' | 'withdrawn' | 'expired' | 'unknown';

export interface WebPublishLimits {
  readonly maxSiteBytes: number;
  readonly maxFileBytes: number;
  readonly maxFilesPerSite: number;
}

export interface WebPublishConfig {
  readonly enabled: boolean;
  readonly publicOrigin: string;
  readonly mode: string;
  readonly limits: WebPublishLimits;
}

export interface WebPublishWarning {
  readonly kind: 'secret_suspected' | 'absolute_asset_path' | 'other';
  readonly file: string;
  readonly line: number;
  readonly message: string;
}

export interface WebPublishOrigin {
  readonly sourceKind: WebPublishSourceKind;
  readonly sourceMachineId: string;
  readonly sourceMachineName: string;
  readonly sourceSessionId: string;
  readonly sourceSessionTitle: string;
  readonly sourceTodoId: string;
  readonly sourceTodoTitle: string;
  readonly isAgentSession: boolean;
}

export interface WebPublishArtifact {
  readonly id: string;
  readonly title: string;
  readonly summary: string;
  readonly status: 'active' | 'revoked' | 'unknown';
  readonly expired: boolean;
  readonly effectiveStatus: WebPublishEffectiveStatus;
  readonly currentVersion: number;
  readonly revokedByKind: 'owner' | 'admin' | '';
  readonly revision: number;
  readonly url: string;
  readonly fileCount: number;
  readonly totalBytes: number;
  readonly networkLevel: WebPublishNetworkLevel;
  readonly allowDownloads: boolean;
  readonly autoUpdate: boolean;
  readonly autoUpdateSourceKind: string;
  readonly autoUpdateMachineId: string;
  readonly views: number;
  readonly expiresAt: string;
  readonly createdAt: string;
  readonly updatedAt: string;
  readonly origin: WebPublishOrigin;
}

export interface WebPublishDraft {
  readonly id: string;
  readonly title: string;
  readonly summary: string;
  readonly status: WebPublishDraftStatus;
  readonly revision: number;
  readonly contentSha256: string;
  readonly fileCount: number;
  readonly totalBytes: number;
  readonly networkLevel: WebPublishNetworkLevel;
  readonly allowDownloads: boolean;
  readonly allowAutoUpdateOptIn: boolean;
  readonly fallbackReasons: readonly string[];
  readonly warnings: readonly WebPublishWarning[];
  readonly targetArtifactId: string;
  readonly targetArtifactTitle: string;
  readonly suggestedExpiryDays: number;
  readonly currentExpiresAt: string;
  readonly currentExpiryLongTerm: boolean;
  readonly previewUrl: string;
  readonly origin: WebPublishOrigin;
}

export interface WebPublishVersion {
  readonly version: number;
  readonly kind: 'owner' | 'restore' | 'assistant_confirmed' | 'assistant_auto' | 'agent_confirmed' | 'agent_auto' | 'unknown';
  readonly title: string;
  readonly summary: string;
  readonly createdAt: string;
  readonly fileCount: number;
  readonly totalBytes: number;
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function asArray(value: Object | undefined | null): Object[] {
  return Array.isArray(value) ? value : [];
}

function readText(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v.trim() : fallback;
}

function readBool(rec: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const v = rec[key];
  return typeof v === 'boolean' ? v : fallback;
}

function readNumber(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = rec[key];
  if (typeof v === 'number' && Number.isFinite(v)) return v;
  if (typeof v === 'string' && v.trim()) {
    const n = Number(v.trim());
    if (Number.isFinite(n)) return n;
  }
  return fallback;
}

function readMeaningfulIso(rec: Record<string, Object>, key: string, allowFuture: boolean = false): string {
  const raw = readText(rec, key);
  if (!raw) return '';
  return isMeaningfulTime(raw, Date.now(), allowFuture) ? raw : '';
}

function parseNetworkLevel(raw: string): WebPublishNetworkLevel {
  const v = raw.trim().toLowerCase();
  if (v === 'offline' || v === 'standard' || v === 'open') return v;
  return 'unknown';
}

function parseSourceKind(raw: string): WebPublishSourceKind {
  const v = raw.trim().toLowerCase();
  if (v === 'owner_upload' || v === 'assistant_tool' || v === 'agent_session') return v;
  return 'unknown';
}

export function parseWebPublishOrigin(rec: Record<string, Object>): WebPublishOrigin {
  const sourceKind = parseSourceKind(readText(rec, 'source_kind'));
  return {
    sourceKind,
    sourceMachineId: readText(rec, 'source_machine_id'),
    sourceMachineName: readText(rec, 'source_machine_name'),
    sourceSessionId: readText(rec, 'source_session_id'),
    sourceSessionTitle: readText(rec, 'source_session_title'),
    sourceTodoId: readText(rec, 'source_todo_id'),
    sourceTodoTitle: readText(rec, 'source_todo_title'),
    isAgentSession: sourceKind === 'agent_session'
  };
}

export function parseWebPublishConfig(raw: Object | undefined | null): WebPublishConfig {
  const rec = asRecord(raw);
  const limitsRec = asRecord(rec['limits']);
  return {
    enabled: readBool(rec, 'enabled'),
    publicOrigin: readText(rec, 'public_origin'),
    mode: readText(rec, 'mode'),
    limits: {
      maxSiteBytes: readNumber(limitsRec, 'max_site_bytes'),
      maxFileBytes: readNumber(limitsRec, 'max_file_bytes'),
      maxFilesPerSite: readNumber(limitsRec, 'max_files_per_site')
    }
  };
}

export function parseWebPublishArtifact(raw: Object | undefined | null): WebPublishArtifact {
  const rec = asRecord(raw);
  const statusRaw = readText(rec, 'status', 'active').toLowerCase();
  const status: 'active' | 'revoked' | 'unknown' =
    statusRaw === 'active' || statusRaw === 'revoked' ? statusRaw : 'unknown';
  const expired = readBool(rec, 'expired');
  const effectiveStatus: WebPublishEffectiveStatus =
    status === 'revoked' ? 'revoked' : (expired ? 'expired' : 'active');
  const revokedRaw = readText(rec, 'revoked_by_kind').toLowerCase();
  const files = asArray(rec['files']);
  let computedBytes = readNumber(rec, 'total_bytes');
  if (!computedBytes && files.length) {
    let sum = 0;
    for (const f of files) sum += readNumber(asRecord(f), 'size_bytes');
    computedBytes = sum;
  }
  return {
    id: readText(rec, 'artifact_id') || readText(rec, 'id'),
    title: readText(rec, 'title'),
    summary: readText(rec, 'summary'),
    status,
    expired,
    effectiveStatus,
    currentVersion: readNumber(rec, 'current_version'),
    revokedByKind: revokedRaw === 'owner' || revokedRaw === 'admin' ? revokedRaw : '',
    revision: readNumber(rec, 'revision', 1),
    url: readText(rec, 'url'),
    fileCount: readNumber(rec, 'file_count', files.length),
    totalBytes: computedBytes,
    networkLevel: parseNetworkLevel(readText(rec, 'network_level')),
    allowDownloads: readBool(rec, 'allow_downloads'),
    autoUpdate: rec['auto_update_enabled'] !== undefined ? readBool(rec, 'auto_update_enabled') : readBool(rec, 'auto_update'),
    autoUpdateSourceKind: readText(rec, 'auto_update_source_kind'),
    autoUpdateMachineId: readText(rec, 'auto_update_machine_id'),
    views: readNumber(rec, 'view_count', readNumber(rec, 'views', 0)),
    expiresAt: readMeaningfulIso(rec, 'expires_at', true),
    createdAt: readMeaningfulIso(rec, 'created_at', false),
    updatedAt: readMeaningfulIso(rec, 'updated_at', false),
    origin: parseWebPublishOrigin(rec)
  };
}

export function parseWebPublishDraft(raw: Object | undefined | null, previewUrl: string = ''): WebPublishDraft {
  const rec = asRecord(raw);
  const stRaw = readText(rec, 'status', 'pending').toLowerCase();
  const status: WebPublishDraftStatus =
    ['pending', 'published', 'declined', 'withdrawn', 'expired'].includes(stRaw)
      ? (stRaw as WebPublishDraftStatus)
      : 'unknown';
  const warnings: WebPublishWarning[] = [];
  for (const rawW of asArray(rec['warnings'])) {
    const w = asRecord(rawW);
    const kindRaw = readText(w, 'kind');
    warnings.push({
      kind: kindRaw === 'secret_suspected' || kindRaw === 'absolute_asset_path' ? kindRaw : 'other',
      file: readText(w, 'file'),
      line: readNumber(w, 'line'),
      message: readText(w, 'message')
    });
  }
  const reasons: string[] = [];
  for (const r of asArray(rec['fallback_reasons'])) {
    if (typeof r === 'string' && r.trim()) reasons.push(r.trim());
  }
  const singleReason = readText(rec, 'fallback_reason');
  if (singleReason && !reasons.includes(singleReason)) reasons.push(singleReason);
  const files = asArray(rec['files']);
  let bytes = readNumber(rec, 'total_bytes');
  if (!bytes && files.length) {
    let sum = 0;
    for (const f of files) sum += readNumber(asRecord(f), 'size_bytes');
    bytes = sum;
  }
  return {
    id: readText(rec, 'draft_id') || readText(rec, 'id'),
    title: readText(rec, 'title'),
    summary: readText(rec, 'summary'),
    status,
    revision: readNumber(rec, 'revision', 1),
    contentSha256: readText(rec, 'content_sha256'),
    fileCount: readNumber(rec, 'file_count', files.length),
    totalBytes: bytes,
    networkLevel: parseNetworkLevel(readText(rec, 'network_level')),
    allowDownloads: readBool(rec, 'allow_downloads'),
    allowAutoUpdateOptIn: readBool(rec, 'allow_auto_update_opt_in'),
    fallbackReasons: reasons,
    warnings,
    targetArtifactId: readText(rec, 'target_artifact_id'),
    targetArtifactTitle: readText(rec, 'target_artifact_title'),
    suggestedExpiryDays: readNumber(rec, 'suggested_expiry_days', -1),
    currentExpiresAt: readMeaningfulIso(rec, 'current_expires_at', true),
    currentExpiryLongTerm: readBool(rec, 'current_expiry_long_term'),
    previewUrl: previewUrl || readText(rec, 'preview_url'),
    origin: parseWebPublishOrigin(rec)
  };
}

export function parseWebPublishVersion(raw: Object | undefined | null): WebPublishVersion {
  const rec = asRecord(raw);
  const k = readText(rec, 'by_kind', readText(rec, 'kind', 'unknown')).toLowerCase();
  const kind: WebPublishVersion['kind'] =
    ['owner', 'restore', 'assistant_confirmed', 'assistant_auto', 'agent_confirmed', 'agent_auto'].includes(k)
      ? (k as WebPublishVersion['kind'])
      : 'unknown';
  return {
    version: readNumber(rec, 'version', 1),
    kind,
    title: readText(rec, 'title'),
    summary: readText(rec, 'summary'),
    createdAt: readMeaningfulIso(rec, 'created_at', false),
    fileCount: readNumber(rec, 'file_count'),
    totalBytes: readNumber(rec, 'total_bytes')
  };
}

interface ParsedOriginParts {
  readonly scheme: string;
  readonly host: string;
  readonly port: number;
  readonly path: string;
}

function stripTrailingDots(host: string): string {
  let end = host.length;
  while (end > 0 && host[end - 1] === '.') end--;
  return host.slice(0, end);
}

function isIpv4Loopback(name: string): boolean {
  const parts = name.split('.');
  if (parts.length !== 4) return false;
  for (let i = 0; i < 4; i++) {
    if (!/^\d{1,3}$/.test(parts[i])) return false;
    const n = Number(parts[i]);
    if (!Number.isInteger(n) || n < 0 || n > 255) return false;
  }
  return Number(parts[0]) === 127;
}

function isIpv6Loopback(inner: string): boolean {
  if (inner === '::1') return true;
  if (/^0{1,4}(?::0{1,4}){6}:0{0,3}1$/.test(inner)) return true;
  if (inner.startsWith('::ffff:')) return isIpv4Loopback(inner.slice(7));
  if (/^0{1,4}(?::0{1,4}){4}:ffff:/.test(inner)) {
    const tail = inner.slice(inner.lastIndexOf(':') + 1);
    return isIpv4Loopback(tail);
  }
  return false;
}

function isLoopbackHost(host: string): boolean {
  if (host.startsWith('[') && host.endsWith(']')) {
    return isIpv6Loopback(host.slice(1, -1));
  }
  const name = stripTrailingDots(host);
  if (!name) return false;
  return name === 'localhost' || name.endsWith('.localhost') || isIpv4Loopback(name);
}

function parseAppHost(rawUrl: string): string | undefined {
  const trimmed = (rawUrl || '').trim();
  if (!trimmed || /[\u0000-\u001f\u007f\s\\<>]/.test(trimmed)) return undefined;
  const match = /^https?:\/\/(?:[^/?#@]*@)?(\[[0-9a-fA-F:.]+\]|[^/?#:@]+)(?::\d+)?(?:[/?#]|$)/i.exec(trimmed);
  if (!match) return undefined;
  const host = match[1].toLowerCase();
  if (!host || host.includes('%')) return undefined;
  return stripTrailingDots(host);
}

function parseOriginParts(rawUrl: string): ParsedOriginParts | undefined {
  const trimmed = (rawUrl || '').trim();
  if (!trimmed || /[\u0000-\u001f\u007f\s\\<>?#]/.test(trimmed)) return undefined;
  const match = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/(\[[0-9a-fA-F:.]+\]|[^/?#:@]+)(?::(\d+))?([^?#]*)?$/.exec(trimmed);
  if (!match) return undefined;
  const scheme = match[1].toLowerCase();
  if (scheme !== 'https' && scheme !== 'http') return undefined;
  const host = match[2].toLowerCase();
  if (!host || host.includes('%')) return undefined;
  const defaultPort = scheme === 'https' ? 443 : 80;
  const port = match[3] ? Number(match[3]) : defaultPort;
  if (!Number.isInteger(port) || port < 1 || port > 65535) return undefined;
  if (scheme === 'http' && !isLoopbackHost(host)) return undefined;
  const path = match[4] || '';
  return { scheme, host, port, path };
}

export function webPublishLifetimeDays(lifetime: WebPublishLifetime): number {
  switch (lifetime) {
    case 'keep': return -1;
    case '1d': return 1;
    case '7d': return 7;
    case '30d': return 30;
    case 'long_term': return 0;
  }
}

export function initialWebPublishLifetime(draft: WebPublishDraft): WebPublishLifetime {
  switch (draft.suggestedExpiryDays) {
    case 0: return 'long_term';
    case 1: return '1d';
    case 7: return '7d';
    case 30: return '30d';
    default: return draft.targetArtifactId ? 'keep' : '7d';
  }
}

export function canUpdateWebPage(artifact: WebPublishArtifact, now: number = Date.now()): boolean {
  return !!artifact.id && artifact.status === 'active' && artifact.effectiveStatus === 'active' &&
    (!artifact.expiresAt || Date.parse(artifact.expiresAt) > now);
}

export interface WebPublishUpload {
  readonly title: string;
  readonly summary: string;
  readonly targetId: string;
  readonly draftId: string;
}

// The upload endpoint accepts the same metadata in the query for files and the body for pasted HTML.
// An explicitly cleared summary is distinct from inheriting the existing page's summary.
function webPublishUploadFields(upload: WebPublishUpload): Record<string, string> {
  const fields: Record<string, string> = {};
  if (upload.targetId) fields['target_artifact_id'] = upload.targetId;
  if (upload.draftId) fields['draft_id'] = upload.draftId;
  if (upload.title.trim()) fields['title'] = upload.title.trim();
  if (upload.targetId || upload.summary.trim()) fields['summary'] = upload.summary.trim();
  return fields;
}

export function webPublishUploadPath(upload: WebPublishUpload): string {
  const fields = webPublishUploadFields(upload);
  const query = Object.keys(fields).map((key: string): string => key + '=' + encodeURIComponent(fields[key]));
  return '/api/v1/artifact-drafts' + (query.length ? '?' + query.join('&') : '');
}

export function webPublishHtmlBody(upload: WebPublishUpload, html: string): Record<string, string> {
  const fields = webPublishUploadFields(upload);
  fields['html'] = html;
  return fields;
}

function validateOriginUrl(
  rawUrl: string,
  prefix: 'p' | 's',
  config: WebPublishConfig,
  appUrl: string
): string | undefined {
  if (!config.enabled) return undefined;
  const origin = parseOriginParts(config.publicOrigin);
  if (!origin || (origin.path !== '' && origin.path !== '/')) return undefined;
  const target = parseOriginParts(rawUrl);
  if (!target) return undefined;
  if (origin.scheme !== target.scheme || origin.host !== target.host || origin.port !== target.port) {
    return undefined;
  }
  if ((appUrl || '').trim()) {
    const appHost = parseAppHost(appUrl);
    if (!appHost || stripTrailingDots(target.host) === appHost) {
      return undefined;
    }
  }
  const segments = (target.path || '/').split('/');
  if (segments.length !== 4 || segments[0] !== '' || segments[1] !== prefix || !segments[2] || segments[3] !== '') {
    return undefined;
  }
  if (!/^[A-Za-z0-9_-]+$/.test(segments[2])) {
    return undefined;
  }
  return rawUrl.trim();
}

export function validatedPreviewURL(rawUrl: string, config: WebPublishConfig, appUrl: string): string | undefined {
  return validateOriginUrl(rawUrl, 'p', config, appUrl);
}

export function validatedPublishedURL(rawUrl: string, config: WebPublishConfig, appUrl: string): string | undefined {
  return validateOriginUrl(rawUrl, 's', config, appUrl);
}

export function canPermanentlyDeleteArtifact(artifact: WebPublishArtifact | undefined | null): boolean {
  return !!artifact && artifact.effectiveStatus === 'revoked' && !!artifact.id;
}

export function permanentDeleteArtifactPath(artifactId: string): string {
  return '/api/v1/artifacts/' + encodeURIComponent(artifactId.trim()) + '/permanent-delete';
}

export function buildPermanentDeletePayload(expectedRevision: number): Record<string, Object> {
  return { expected_revision: expectedRevision };
}

export function mapWebPublishConflict(rawError: Object | undefined | null): string {
  const rec = asRecord(rawError);
  const status = readNumber(rec, 'status');
  if (status === 403 && readText(rec, 'code') === 'owner_enrollment_required') return 'web_publish_owner_enrollment';
  const code = readText(rec, 'code', readText(rec, 'message')).toLowerCase();
  if (status === 409 && code === 'not_active') return 'web_publish_not_active';
  if (status === 413 || code === 'request_too_large') return 'web_publish_too_large';
  if (code === 'draft_changed') return 'web_publish_draft_changed';
  if (code === 'revision_conflict' || (status === 409 && code.includes('revision'))) return 'web_publish_revision_conflict';
  if (code === 'link_key_unavailable') return 'web_publish_link_key_unavailable';
  if (code === 'not_revoked') return 'web_publish_not_revoked';
  if (code === 'disabled') return 'web_publish_disabled';
  if (code === 'not_found' || status === 404) return 'web_publish_not_found';
  return 'web_publish_action_failed';
}

export function formatWebPublishBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function filterWebPublishArtifacts(
  artifacts: readonly WebPublishArtifact[],
  filter: 'all' | WebPublishEffectiveStatus,
  query: string
): WebPublishArtifact[] {
  const q = query.trim().toLowerCase();
  return artifacts.filter((item: WebPublishArtifact) => {
    if (filter !== 'all' && item.effectiveStatus !== filter) return false;
    if (!q) return true;
    const haystack = [
      item.title,
      item.summary,
      item.origin.sourceSessionTitle,
      item.origin.sourceMachineName,
      item.origin.sourceTodoTitle
    ].join(' ').toLowerCase();
    return haystack.includes(q);
  });
}

// ============================================================================
// Hub Web-Dev Update Source Picker & Progress Helpers (#25464 / #25503)
// ============================================================================

export type HubUpdateSource = 'release' | 'beta' | 'web-dev';

export interface HubSourceOption {
  readonly source: HubUpdateSource;
  readonly titleKey: string;
  readonly selected: boolean;
  readonly enabled: boolean;
}

export interface HubDevelopmentStatus {
  readonly configured: boolean;
  readonly why: string;
  readonly branch: string;
  readonly currentCommit: string;
  readonly currentUpdatedAt: string;
}

export interface HubDevelopmentProgress {
  readonly phase: string;
  readonly step: string;
  readonly stepIndex: number;
  readonly stepTotal: number;
  readonly elapsedSeconds: number;
  readonly itemLabel: string;
  readonly itemDone: number;
  readonly itemTotal: number;
  readonly bytesDone: number;
  readonly bytesTotal: number;
  readonly bytesPerSecond: number;
  readonly percent: number | undefined;
}

export function parseHubUpdateSource(raw: Record<string, Object>): HubUpdateSource {
  const value = readText(raw, 'source', 'release').toLowerCase();
  if (value === 'beta' || value === 'web-dev') return value;
  const channel = readText(raw, 'channel').toLowerCase();
  if (channel === 'beta') return 'beta';
  return 'release';
}

export function parseHubDevelopment(raw: Record<string, Object>): HubDevelopmentStatus | undefined {
  if (!raw['development'] || typeof raw['development'] !== 'object' || Array.isArray(raw['development'])) {
    return undefined;
  }
  const dev = asRecord(raw['development']);
  return {
    configured: readBool(dev, 'configured'),
    why: readText(dev, 'why'),
    branch: readText(dev, 'branch'),
    currentCommit: readText(dev, 'current_commit'),
    currentUpdatedAt: readMeaningfulIso(dev, 'current_updated_at', false)
  };
}

export function parseHubDevelopmentProgress(raw: Record<string, Object>): HubDevelopmentProgress | undefined {
  if (!raw['development_progress'] || typeof raw['development_progress'] !== 'object' || Array.isArray(raw['development_progress'])) {
    return undefined;
  }
  const dp = asRecord(raw['development_progress']);
  const pct = dp['percent'];
  return {
    phase: readText(dp, 'phase'),
    step: readText(dp, 'step'),
    stepIndex: readNumber(dp, 'step_index'),
    stepTotal: readNumber(dp, 'step_total'),
    elapsedSeconds: readNumber(dp, 'elapsed_seconds'),
    itemLabel: readText(dp, 'item_label'),
    itemDone: readNumber(dp, 'item_done'),
    itemTotal: readNumber(dp, 'item_total'),
    bytesDone: readNumber(dp, 'bytes_done'),
    bytesTotal: readNumber(dp, 'bytes_total'),
    bytesPerSecond: readNumber(dp, 'bytes_per_second'),
    percent: typeof pct === 'number' && Number.isFinite(pct) ? Math.max(0, Math.min(100, pct)) : undefined
  };
}

export function hubSourceOptions(raw: Record<string, Object>): HubSourceOption[] {
  const active = parseHubUpdateSource(raw);
  const dev = parseHubDevelopment(raw);
  const options: HubSourceOption[] = [
    { source: 'release', titleKey: 'hub_source_release', selected: active === 'release', enabled: true },
    { source: 'beta', titleKey: 'hub_source_beta', selected: active === 'beta', enabled: true }
  ];
  if (dev) {
    options.push({
      source: 'web-dev',
      titleKey: 'hub_source_web_dev',
      selected: active === 'web-dev',
      enabled: dev.configured || active === 'web-dev'
    });
  }
  return options;
}

export function hubShortCommit(commit: string): string {
  const clean = (commit || '').trim();
  return clean.length > 12 ? clean.slice(0, 12) : clean;
}

export function canShowHubUpdateSourcePicker(raw: Record<string, Object>): boolean {
  const src = readText(raw, 'source').toLowerCase();
  const ch = readText(raw, 'channel').toLowerCase();
  return !!src && ch === 'release';
}

export function buildHubUpdateSourcePayload(source: HubUpdateSource): Record<string, Object> {
  return { source };
}

export function buildHubCheckPayload(source: HubUpdateSource): Record<string, Object> {
  return source === 'web-dev' ? { preview: true } : {};
}
