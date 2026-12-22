/**
 * Pure protocol types, authority scope resolution, path helpers, safe Markdown sanitization,
 * opening-position (`open_at`) defaults, and plain-language guidance for Native Agent & Assistant
 * Sharing (#24445 / #24831 / #24858 / #25543 / #25558 / #25560 / #25568 / #25614).
 *
 * Zero ArkUI / @kit dependencies so full client contracts run directly in host Node tests.
 */

import { isMeaningfulTime } from './TimeRule.ts';

export type ShareTargetKind = 'agent' | 'assistant';
export type ShareSelectionMode = 'all' | 'from' | 'individual';
export type ShareStatus = 'active' | 'revoked' | 'expired';
export type SharePublicationStatus = 'frozen' | 'live' | 'paused';
export type ShareLifetimeDays = 1 | 3 | 7 | 30;
export type ShareOpenAt = 'start' | 'latest';

export const SHARE_OPEN_AT_STORAGE: string = 'persona_share_open_at';
export const SHARE_PAGE_LIMIT: number = 25;

export interface ShareSelection {
  readonly mode: ShareSelectionMode;
  readonly from_message_id?: string;
  readonly message_ids?: readonly string[];
}

export interface PublicShareExecution {
  readonly kind: 'text' | 'tool' | 'agent';
  readonly tool_id?: string;
  readonly name?: string;
  readonly arguments?: string;
  readonly text?: string;
  readonly results?: readonly string[];
}

export interface PublicShareMessage {
  readonly message_id: string;
  readonly role: 'user' | 'assistant' | 'system';
  readonly text: string;
  readonly created_at?: string;
  readonly selectable?: boolean;
  readonly execution?: readonly PublicShareExecution[];
}

export interface ShareMetadata {
  readonly share_id: string;
  readonly revision: number;
  readonly content_version: number;
  readonly selection: { readonly mode: ShareSelectionMode; readonly count: number };
  readonly include_future: boolean;
  readonly show_tools: boolean;
  readonly open_at?: ShareOpenAt;
  readonly public_url?: string;
  readonly created_at: string;
  readonly updated_at: string;
  readonly expires_at: string;
  readonly status: ShareStatus;
  readonly publication_status: SharePublicationStatus;
  readonly pause_reason: string | null;
}

export interface ShareCatalog {
  readonly agent_label?: string;
  readonly can_share: boolean;
  readonly reason: string | null;
  readonly can_include_future: boolean;
  readonly can_claim: boolean;
  readonly claim_kind?: 'candidate' | 'single_owner';
  readonly snapshot_id: string;
  readonly snapshot_version: string;
  readonly expires_at: string;
  readonly complete: boolean;
  readonly total_messages: number;
  readonly omitted_messages: number;
  readonly omissions: readonly string[];
  readonly omission_counts: Readonly<Record<string, number>>;
  readonly automated_summary_warning: boolean;
  readonly requires_insecure_transport_ack: boolean;
  readonly transport_warning: string | null;
  readonly first_message_at: string | null;
  readonly last_message_at: string | null;
  readonly recent_messages: readonly PublicShareMessage[];
  readonly messages: readonly PublicShareMessage[];
  readonly next_cursor: string | null;
}

export interface SharePreview {
  readonly agent_label?: string;
  readonly preview_id: string;
  readonly expires_at: string;
  readonly policy_version: number;
  readonly can_create: boolean;
  readonly reason: string | null;
  readonly selected_count: number;
  readonly omitted_count: number;
  readonly omissions: readonly string[];
  readonly omission_counts: Readonly<Record<string, number>>;
  readonly automated_summary_warning: boolean;
  readonly messages: readonly PublicShareMessage[];
  readonly next_cursor: string | null;
  readonly requires_insecure_transport_ack: boolean;
  readonly transport_warning: string | null;
}

export interface ShareDetailResponse {
  readonly share: ShareMetadata;
  readonly can_widen: boolean;
  readonly reason: string | null;
  readonly requires_insecure_transport_ack: boolean;
  readonly transport_warning: string | null;
}

export interface ShareMessagePage {
  readonly agent_label?: string;
  readonly revision: number;
  readonly content_version: number;
  readonly messages: readonly PublicShareMessage[];
  readonly next_cursor: string | null;
}

export interface ShareIssueLinkResponse {
  readonly share: ShareMetadata;
  readonly public_url: string;
  readonly preserved_previous: boolean;
}

export interface OwnershipClaimResult {
  readonly owner_subject: string;
  readonly owner_revision: number;
  readonly incarnation: string;
  readonly audit_id: string;
}

export interface ShareCreateResponse {
  readonly share: ShareMetadata;
  readonly url: string;
}

export interface ShareOmissionDisplayItem {
  readonly category: string;
  readonly count: number;
}

export interface ShareGuidance {
  readonly kind: 'none' | 'candidate_claim' | 'hub_outdated' | 'empty_after_filter' | 'ownership_unbound' | 'owner_enrollment_required' | 'preview_required' | 'unavailable';
  readonly titleKey: string;
  readonly bodyKey: string;
  readonly actionHintKey: string;
  readonly blocking: boolean;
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
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

export function resolveSharingManager(opts: {
  readonly sessionManager?: string;
  readonly machineManager?: string;
  readonly rosterDefaultId?: string;
  readonly rosterConfirmed?: boolean;
}): string {
  const sessionMgr = (opts.sessionManager || '').trim();
  const machineMgr = (opts.machineManager || '').trim();
  const rosterDefault = (opts.rosterDefaultId || '').trim();
  if (sessionMgr && machineMgr && sessionMgr !== machineMgr) return '';
  const candidate = sessionMgr || machineMgr || (opts.rosterConfirmed ? rosterDefault : '');
  if (!candidate) return '';
  if (!opts.rosterConfirmed && !sessionMgr) return '';
  return candidate;
}

export function canOfferChatShare(opts: {
  readonly connected: boolean;
  readonly isDemo: boolean;
  readonly kind: string;
  readonly sessionId: string;
  readonly machineId: string;
  readonly space?: string;
  readonly isSubagent?: boolean;
}): boolean {
  if (!opts.connected || opts.isDemo || !opts.sessionId.trim()) return false;
  if (opts.isSubagent) return false;
  if (opts.kind === 'session') return !!opts.machineId.trim();
  if (opts.kind === 'conversation') {
    return (opts.space || '').trim().toLowerCase() !== 'health';
  }
  return false;
}

export function shareTargetKindFor(kind: string): ShareTargetKind {
  return kind === 'conversation' ? 'assistant' : 'agent';
}

export function isInsecureShareOrigin(hubUrl: string, apiFlag: boolean = false): boolean {
  if (apiFlag) return true;
  const trimmed = (hubUrl || '').trim().toLowerCase();
  return trimmed.startsWith('http://');
}

export function normalizeShareOpenAt(raw: Object | undefined | null): ShareOpenAt {
  return typeof raw === 'string' && raw.trim().toLowerCase() === 'latest' ? 'latest' : 'start';
}

export function effectiveShareOpenAt(share: ShareMetadata | undefined | null): ShareOpenAt {
  return normalizeShareOpenAt(share?.open_at);
}

export function requiresShareTransportAck(opts: {
  readonly catalogRequiresAck?: boolean;
  readonly detailRequiresAck?: boolean;
  readonly previewRequiresAck?: boolean;
  readonly isCreate: boolean;
  readonly isWidening?: boolean;
}): boolean {
  const insecure = !!(opts.catalogRequiresAck || opts.detailRequiresAck || opts.previewRequiresAck);
  if (!insecure) return false;
  return opts.isCreate || !!opts.isWidening;
}

export function effectiveShareTransportWarning(opts: {
  readonly previewWarning?: string | null;
  readonly detailWarning?: string | null;
  readonly catalogWarning?: string | null;
}): string | null {
  return (opts.previewWarning || opts.detailWarning || opts.catalogWarning || '').trim() || null;
}

export function shareCatalogPath(targetKind: ShareTargetKind, machineId: string, sessionId: string, snapshotId: string = '', cursor: string = ''): string {
  const base = targetKind === 'assistant'
    ? `/api/v1/assistant-shares/conversations/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-catalog`
    : `/api/v1/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-catalog`;
  const params: string[] = ['limit=100'];
  if (snapshotId) params.push('snapshot_id=' + encodeURIComponent(snapshotId));
  if (cursor) params.push('cursor=' + encodeURIComponent(cursor));
  return `${base}?${params.join('&')}`;
}

export function sharePreviewPath(
  targetKind: ShareTargetKind,
  machineId: string,
  sessionId: string,
  previewId: string = '',
  cursor: string = '',
  limit: number = SHARE_PAGE_LIMIT,
  order: 'asc' | 'desc' = 'desc'
): string {
  const base = targetKind === 'assistant'
    ? `/api/v1/assistant-shares/conversations/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-preview`
    : `/api/v1/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-preview`;
  const params: string[] = [`limit=${String(limit > 0 ? limit : SHARE_PAGE_LIMIT)}`, `order=${order}`];
  if (!previewId) {
    return `${base}?${params.join('&')}`;
  }
  if (cursor) params.unshift('cursor=' + encodeURIComponent(cursor));
  return `${base}/${encodeURIComponent(previewId)}?${params.join('&')}`;
}

export function shareBasePath(targetKind: ShareTargetKind, shareId: string = ''): string {
  const root = targetKind === 'assistant' ? '/api/v1/assistant-shares' : '/api/v1/agent-shares';
  return shareId ? `${root}/${encodeURIComponent(shareId)}` : root;
}

export function shareListPath(targetKind: ShareTargetKind, machineId: string, sessionId: string): string {
  const root = shareBasePath(targetKind);
  return `${root}?machine=${encodeURIComponent(machineId)}&session_id=${encodeURIComponent(sessionId)}`;
}

export function shareDetailPath(targetKind: ShareTargetKind, shareId: string): string {
  return shareBasePath(targetKind, shareId);
}

export function shareMessagesPath(
  targetKind: ShareTargetKind,
  shareId: string,
  cursor: string = '',
  limit: number = SHARE_PAGE_LIMIT
): string {
  const base = `${shareBasePath(targetKind, shareId)}/messages`;
  const params: string[] = [`limit=${String(limit > 0 ? limit : SHARE_PAGE_LIMIT)}`];
  if (cursor) params.push('cursor=' + encodeURIComponent(cursor));
  return `${base}?${params.join('&')}`;
}

export function shareIssueLinkPath(targetKind: ShareTargetKind, shareId: string): string {
  return `${shareBasePath(targetKind, shareId)}/link`;
}

export function ownershipClaimPath(machineId: string, sessionId: string): string {
  return `/api/v1/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/ownership-claim`;
}

export function buildOwnershipClaimConfirmPayload(): Record<string, Object> {
  return { confirmed: true as Object };
}

function parsePublicMessages(rawList: Object | undefined): PublicShareMessage[] {
  const list = asArray(rawList);
  const out: PublicShareMessage[] = [];
  for (const item of list) {
    const rec = asRecord(item);
    const id = readText(rec, 'message_id');
    if (!id) continue;
    const execs: PublicShareExecution[] = [];
    for (const rawExec of asArray(rec['execution'])) {
      const ex = asRecord(rawExec);
      const kind = readText(ex, 'kind', 'text');
      const results: string[] = [];
      for (const r of asArray(ex['results'])) {
        const rr = asRecord(r);
        const rt = readText(rr, 'text');
        if (rt) results.push(rt);
      }
      execs.push({
        kind: kind === 'tool' || kind === 'agent' ? kind : 'text',
        tool_id: readText(ex, 'tool_id') || undefined,
        name: readText(ex, 'name') || undefined,
        arguments: readText(ex, 'arguments') || undefined,
        text: readText(ex, 'text') || undefined,
        results: results.length ? results : undefined
      });
    }
    const roleRaw = readText(rec, 'role');
    out.push({
      message_id: id,
      role: roleRaw === 'user' || roleRaw === 'system' ? roleRaw : 'assistant',
      text: typeof rec['text'] === 'string' ? rec['text'] as string : '',
      created_at: readText(rec, 'created_at') || undefined,
      selectable: rec['selectable'] === undefined ? true : readBool(rec, 'selectable', true),
      execution: execs.length ? execs : undefined
    });
  }
  return out;
}

function parseOmissionCounts(raw: Object | undefined): Record<string, number> {
  const rec = asRecord(raw);
  const counts: Record<string, number> = {};
  for (const key of Object.keys(rec)) {
    const val = rec[key];
    if (typeof val === 'number' && Number.isFinite(val) && val > 0) {
      counts[key] = val;
    }
  }
  return counts;
}

export function parseShareCatalog(raw: Object | undefined | null): ShareCatalog {
  const rec = asRecord(raw);
  const omissions: string[] = [];
  for (const item of asArray(rec['omissions'])) {
    if (typeof item === 'string' && item.trim()) omissions.push(item.trim());
  }
  const claimKindRaw = readText(rec, 'claim_kind');
  return {
    agent_label: readText(rec, 'agent_label') || undefined,
    can_share: readBool(rec, 'can_share'),
    reason: readText(rec, 'reason') || null,
    can_include_future: readBool(rec, 'can_include_future'),
    can_claim: readBool(rec, 'can_claim'),
    claim_kind: claimKindRaw === 'candidate' || claimKindRaw === 'single_owner' ? claimKindRaw : undefined,
    snapshot_id: readText(rec, 'snapshot_id'),
    snapshot_version: readText(rec, 'snapshot_version'),
    expires_at: readText(rec, 'expires_at'),
    complete: readBool(rec, 'complete', true),
    total_messages: readNumber(rec, 'total_messages', 0),
    omitted_messages: readNumber(rec, 'omitted_messages', 0),
    omissions,
    omission_counts: parseOmissionCounts(rec['omission_counts']),
    automated_summary_warning: readBool(rec, 'automated_summary_warning'),
    requires_insecure_transport_ack: readBool(rec, 'requires_insecure_transport_ack'),
    transport_warning: readText(rec, 'transport_warning') || null,
    first_message_at: readText(rec, 'first_message_at') || null,
    last_message_at: readText(rec, 'last_message_at') || null,
    recent_messages: parsePublicMessages(rec['recent_messages']),
    messages: parsePublicMessages(rec['messages']),
    next_cursor: readText(rec, 'next_cursor') || null
  };
}

export function parseSharePreview(raw: Object | undefined | null): SharePreview {
  const rec = asRecord(raw);
  const omissions: string[] = [];
  for (const item of asArray(rec['omissions'])) {
    if (typeof item === 'string' && item.trim()) omissions.push(item.trim());
  }
  return {
    agent_label: readText(rec, 'agent_label') || undefined,
    preview_id: readText(rec, 'preview_id'),
    expires_at: readText(rec, 'expires_at'),
    policy_version: readNumber(rec, 'policy_version', 1),
    can_create: rec['can_create'] === undefined ? true : readBool(rec, 'can_create', true),
    reason: readText(rec, 'reason') || null,
    selected_count: readNumber(rec, 'selected_count', 0),
    omitted_count: readNumber(rec, 'omitted_count', 0),
    omissions,
    omission_counts: parseOmissionCounts(rec['omission_counts']),
    automated_summary_warning: readBool(rec, 'automated_summary_warning'),
    messages: parsePublicMessages(rec['messages']),
    next_cursor: readText(rec, 'next_cursor') || null,
    requires_insecure_transport_ack: readBool(rec, 'requires_insecure_transport_ack'),
    transport_warning: readText(rec, 'transport_warning') || null
  };
}

export function parseShareMetadata(raw: Object | undefined | null): ShareMetadata {
  const rec = asRecord(raw);
  const selRec = asRecord(rec['selection']);
  const modeRaw = readText(selRec, 'mode', 'all');
  const statusRaw = readText(rec, 'status', 'active');
  const pubRaw = readText(rec, 'publication_status', 'frozen');
  const openAtRaw = readText(rec, 'open_at').toLowerCase();
  return {
    share_id: readText(rec, 'share_id') || readText(rec, 'id'),
    revision: readNumber(rec, 'revision', 1),
    content_version: readNumber(rec, 'content_version', 1),
    selection: {
      mode: modeRaw === 'from' || modeRaw === 'individual' ? modeRaw : 'all',
      count: readNumber(selRec, 'count', 0)
    },
    include_future: readBool(rec, 'include_future'),
    show_tools: readBool(rec, 'show_tools'),
    open_at: openAtRaw === 'start' || openAtRaw === 'latest' ? openAtRaw : undefined,
    public_url: readText(rec, 'public_url') || undefined,
    created_at: readText(rec, 'created_at'),
    updated_at: readText(rec, 'updated_at'),
    expires_at: readText(rec, 'expires_at'),
    status: statusRaw === 'revoked' || statusRaw === 'expired' ? statusRaw : 'active',
    publication_status: pubRaw === 'live' || pubRaw === 'paused' ? pubRaw : 'frozen',
    pause_reason: readText(rec, 'pause_reason') || null
  };
}

export function parseShareListResponse(raw: Object | undefined | null): ShareMetadata[] {
  const rec = asRecord(raw);
  const list = asArray(rec['shares']);
  return list.map((item: Object) => parseShareMetadata(item)).filter((item: ShareMetadata) => !!item.share_id);
}

export function parseShareDetailResponse(raw: Object | undefined | null): ShareDetailResponse {
  const rec = asRecord(raw);
  const shareRaw = rec['share'] !== undefined ? rec['share'] : rec;
  return {
    share: parseShareMetadata(shareRaw),
    can_widen: rec['can_widen'] === undefined ? true : readBool(rec, 'can_widen', true),
    reason: readText(rec, 'reason') || null,
    requires_insecure_transport_ack: readBool(rec, 'requires_insecure_transport_ack'),
    transport_warning: readText(rec, 'transport_warning') || null
  };
}

export function parseShareMessagePage(raw: Object | undefined | null): ShareMessagePage {
  const rec = asRecord(raw);
  return {
    agent_label: readText(rec, 'agent_label') || undefined,
    revision: readNumber(rec, 'revision', 1),
    content_version: readNumber(rec, 'content_version', 1),
    messages: parsePublicMessages(rec['messages']),
    next_cursor: readText(rec, 'next_cursor') || null
  };
}

export function parseShareIssueLinkResponse(raw: Object | undefined | null): ShareIssueLinkResponse {
  const rec = asRecord(raw);
  const share = parseShareMetadata(rec['share']);
  const publicUrl = readText(rec, 'public_url') || readText(rec, 'url') || share.public_url || '';
  return {
    share: withSharePublicUrl(share, publicUrl),
    public_url: publicUrl,
    preserved_previous: readBool(rec, 'preserved_previous', true)
  };
}

export function buildSharePreviewPayload(opts: {
  readonly operation: 'create' | 'update';
  readonly target?: ShareMetadata;
  readonly snapshotId?: string;
  readonly snapshotVersion?: string;
  readonly selection?: ShareSelection;
  readonly includeFuture: boolean;
  readonly showTools: boolean;
  readonly targetKind: ShareTargetKind;
  readonly expiresInDays?: ShareLifetimeDays;
  readonly expiresAt?: string;
}): Record<string, Object> {
  const payload: Record<string, Object> = {
    operation: opts.operation,
    include_future: opts.includeFuture,
    show_tools: opts.showTools
  };
  // Update previews resolve the sealed speaker and messages from this exact share version.
  if (opts.operation === 'update') {
    if (!opts.target?.share_id) throw new Error('invalid_request');
    payload['share_id'] = opts.target.share_id;
    payload['expected_revision'] = opts.target.revision;
    payload['expected_content_version'] = opts.target.content_version;
  }
  if (opts.snapshotId) payload['snapshot_id'] = opts.snapshotId;
  if (opts.snapshotVersion) payload['snapshot_version'] = opts.snapshotVersion;
  if (opts.selection) {
    const sel: Record<string, Object> = { mode: opts.selection.mode };
    if (opts.selection.mode === 'from' && opts.selection.from_message_id) {
      sel['from_message_id'] = opts.selection.from_message_id;
    } else if (opts.selection.mode === 'individual' && opts.selection.message_ids) {
      sel['message_ids'] = opts.selection.message_ids.slice();
    }
    payload['selection'] = sel as Object;
  }
  if (opts.operation === 'create' && opts.expiresInDays !== undefined) {
    payload['expires_in_days'] = opts.expiresInDays;
  }
  if (opts.operation === 'update' && opts.expiresAt) {
    payload['expires_at'] = opts.expiresAt;
  }
  return payload;
}

export function isWideningShareEdit(opts: {
  readonly target: ShareMetadata;
  readonly replacingSelection: boolean;
  readonly includeFuture: boolean;
  readonly showTools: boolean;
  readonly targetKind: ShareTargetKind;
  readonly expiresAt?: string;
}): boolean {
  if (opts.replacingSelection) return true;
  if (opts.showTools && !opts.target.show_tools) return true;
  if (opts.includeFuture && (!opts.target.include_future || opts.target.publication_status === 'paused')) return true;
  if (opts.expiresAt && opts.target.expires_at) {
    const nextMs = Date.parse(opts.expiresAt);
    const prevMs = Date.parse(opts.target.expires_at);
    if (Number.isFinite(nextMs) && Number.isFinite(prevMs) && nextMs > prevMs) return true;
  }
  return false;
}

export function buildSharePatchPayload(opts: {
  readonly expectedRevision: number;
  readonly expectedContentVersion?: number;
  readonly includeFuture: boolean;
  readonly showTools: boolean;
  readonly openAt?: ShareOpenAt;
  readonly targetKind: ShareTargetKind;
  readonly removeMessageIds?: readonly string[];
  readonly snapshotId?: string;
  readonly snapshotVersion?: string;
  readonly selection?: ShareSelection;
  readonly expiresAt?: string;
  readonly insecureTransportAck?: boolean;
  readonly previewId?: string;
  readonly policyVersion?: number;
}): Record<string, Object> {
  const payload: Record<string, Object> = {
    expected_revision: opts.expectedRevision,
    include_future: opts.includeFuture,
    show_tools: opts.showTools
  };
  if (opts.openAt) {
    payload['open_at'] = normalizeShareOpenAt(opts.openAt);
  }
  if (opts.removeMessageIds && opts.removeMessageIds.length > 0) {
    payload['remove_message_ids'] = opts.removeMessageIds.slice();
  }
  if (opts.snapshotId && opts.snapshotVersion && opts.selection) {
    payload['snapshot_id'] = opts.snapshotId;
    payload['snapshot_version'] = opts.snapshotVersion;
    const sel: Record<string, Object> = { mode: opts.selection.mode };
    if (opts.selection.mode === 'from' && opts.selection.from_message_id) {
      sel['from_message_id'] = opts.selection.from_message_id;
    } else if (opts.selection.mode === 'individual' && opts.selection.message_ids) {
      sel['message_ids'] = opts.selection.message_ids.slice();
    }
    payload['selection'] = sel as Object;
  }
  if (opts.expiresAt) {
    payload['expires_at'] = opts.expiresAt;
  }
  if (opts.expectedContentVersion !== undefined && opts.expectedContentVersion > 0) {
    payload['expected_content_version'] = opts.expectedContentVersion;
  }
  if (opts.insecureTransportAck) {
    const acknowledgement: Record<string, Object> = { insecure_transport: true };
    if (opts.previewId) acknowledgement['preview_id'] = opts.previewId;
    if (opts.policyVersion !== undefined) acknowledgement['policy_version'] = opts.policyVersion;
    payload['acknowledgement'] = acknowledgement as Object;
  }
  return payload;
}

export function buildShareCreatePayload(opts: {
  readonly clientRequestId: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly snapshotId: string;
  readonly snapshotVersion: string;
  readonly selection: ShareSelection;
  readonly includeFuture: boolean;
  readonly showTools: boolean;
  readonly openAt?: ShareOpenAt;
  readonly targetKind: ShareTargetKind;
  readonly expiresInDays: ShareLifetimeDays;
  readonly insecureTransportAck: boolean;
  readonly previewId?: string;
  readonly policyVersion?: number;
}): Record<string, Object> {
  const selectionPayload: Record<string, Object> = { mode: opts.selection.mode };
  if (opts.selection.mode === 'from' && opts.selection.from_message_id) {
    selectionPayload['from_message_id'] = opts.selection.from_message_id;
  } else if (opts.selection.mode === 'individual' && opts.selection.message_ids) {
    selectionPayload['message_ids'] = opts.selection.message_ids.slice();
  }

  const payload: Record<string, Object> = {
    client_request_id: opts.clientRequestId,
    machine: opts.machineId,
    session_id: opts.sessionId,
    snapshot_id: opts.snapshotId,
    snapshot_version: opts.snapshotVersion,
    selection: selectionPayload as Object,
    include_future: opts.includeFuture,
    show_tools: opts.showTools,
    open_at: normalizeShareOpenAt(opts.openAt),
    expires_in_days: opts.expiresInDays
  };

  if (opts.insecureTransportAck) {
    const acknowledgement: Record<string, Object> = { insecure_transport: true };
    if (opts.previewId) acknowledgement['preview_id'] = opts.previewId;
    if (opts.policyVersion !== undefined) acknowledgement['policy_version'] = opts.policyVersion;
    payload['acknowledgement'] = acknowledgement as Object;
  }

  return payload;
}

export function dedupeShareMessages(list: readonly PublicShareMessage[]): PublicShareMessage[] {
  const seen = new Set<string>();
  const out: PublicShareMessage[] = [];
  for (let i = 0; i < list.length; i++) {
    const item = list[i];
    if (!item.message_id || seen.has(item.message_id)) continue;
    seen.add(item.message_id);
    out.push(item);
  }
  return out;
}

/**
 * Merges a paginated `order=desc` preview response into an existing preview by prepending older
 * batches above newer ones while preserving omit metadata and preventing duplicate messages.
 */
export function mergePreviewPage(base: SharePreview, nextPage: SharePreview): SharePreview {
  const mergedMessages = dedupeShareMessages(nextPage.messages.concat(base.messages));
  return {
    agent_label: base.agent_label || nextPage.agent_label,
    preview_id: nextPage.preview_id || base.preview_id,
    expires_at: nextPage.expires_at || base.expires_at,
    policy_version: nextPage.policy_version || base.policy_version,
    can_create: nextPage.can_create,
    reason: nextPage.reason ?? base.reason,
    selected_count: nextPage.selected_count > 0 ? nextPage.selected_count : base.selected_count,
    omitted_count: nextPage.omitted_count > 0 ? nextPage.omitted_count : base.omitted_count,
    omissions: nextPage.omissions.length > 0 ? nextPage.omissions : base.omissions,
    omission_counts: Object.keys(nextPage.omission_counts).length > 0 ? nextPage.omission_counts : base.omission_counts,
    automated_summary_warning: nextPage.automated_summary_warning || base.automated_summary_warning,
    messages: mergedMessages,
    next_cursor: nextPage.next_cursor,
    requires_insecure_transport_ack: nextPage.requires_insecure_transport_ack || base.requires_insecure_transport_ack,
    transport_warning: nextPage.transport_warning ?? base.transport_warning
  };
}

export function withSharePublicUrl(share: ShareMetadata, fallbackUrl: string | undefined): ShareMetadata {
  const url = (share.public_url || fallbackUrl || '').trim();
  if (!url || share.public_url === url) return share;
  return {
    share_id: share.share_id,
    revision: share.revision,
    content_version: share.content_version,
    selection: share.selection,
    include_future: share.include_future,
    show_tools: share.show_tools,
    open_at: share.open_at,
    public_url: url,
    created_at: share.created_at,
    updated_at: share.updated_at,
    expires_at: share.expires_at,
    status: share.status,
    publication_status: share.publication_status,
    pause_reason: share.pause_reason
  };
}

export function appendShareCatalogPage(prev: ShareCatalog, next: ShareCatalog): ShareCatalog {
  const existingIds = new Set<string>(prev.messages.map((m: PublicShareMessage) => m.message_id));
  const appended = next.messages.filter((m: PublicShareMessage) => !existingIds.has(m.message_id));
  return {
    agent_label: prev.agent_label || next.agent_label,
    can_share: next.can_share,
    reason: next.reason,
    can_include_future: next.can_include_future,
    can_claim: next.can_claim,
    claim_kind: next.claim_kind,
    snapshot_id: next.snapshot_id,
    snapshot_version: next.snapshot_version,
    expires_at: next.expires_at,
    complete: next.complete,
    total_messages: next.total_messages,
    omitted_messages: next.omitted_messages,
    omissions: next.omissions,
    omission_counts: next.omission_counts,
    automated_summary_warning: next.automated_summary_warning,
    requires_insecure_transport_ack: next.requires_insecure_transport_ack,
    transport_warning: next.transport_warning,
    first_message_at: next.first_message_at ?? prev.first_message_at,
    last_message_at: next.last_message_at ?? prev.last_message_at,
    recent_messages: next.recent_messages.length > 0 ? next.recent_messages : prev.recent_messages,
    messages: prev.messages.concat(appended),
    next_cursor: next.next_cursor
  };
}

export function mergeExistingShareLink(
  shares: readonly ShareMetadata[],
  shareId: string,
  issued: ShareIssueLinkResponse
): ShareMetadata[] {
  const nextUrl = (issued.public_url || issued.share.public_url || '').trim();
  const targetShareId = issued.share.share_id || shareId;
  let matched = false;
  const out = shares.map((item: ShareMetadata): ShareMetadata => {
    if (item.share_id !== targetShareId && item.share_id !== shareId) return item;
    matched = true;
    return withSharePublicUrl(issued.share, nextUrl || item.public_url);
  });
  if (!matched && targetShareId) {
    out.unshift(withSharePublicUrl(issued.share, nextUrl));
  }
  return out;
}

export function compactSummaryRecentMessages(catalog: ShareCatalog | undefined | null): PublicShareMessage[] {
  if (!catalog) return [];
  if (catalog.recent_messages.length > 0) {
    return catalog.recent_messages.slice(-3);
  }
  return catalog.messages.slice(-3);
}

function formatCompactTimestamp(iso: string | null | undefined): string {
  const trimmed = (iso || '').trim();
  if (!trimmed) return '';
  const ms = Date.parse(trimmed);
  if (!Number.isFinite(ms)) return trimmed;
  if (!isMeaningfulTime(ms)) return '';
  const d = new Date(ms);
  const mm = String(d.getMonth() + 1).padStart(2, '0');
  const dd = String(d.getDate()).padStart(2, '0');
  const hh = String(d.getHours()).padStart(2, '0');
  const min = String(d.getMinutes()).padStart(2, '0');
  return `${mm}-${dd} ${hh}:${min}`;
}

export function formatShareTimeRange(firstAt: string | null | undefined, lastAt: string | null | undefined): string {
  const a = formatCompactTimestamp(firstAt);
  const b = formatCompactTimestamp(lastAt);
  if (a && b && a !== b) return `${a} – ${b}`;
  return a || b;
}

export function mergeShareOmissionItems(
  omissions: readonly string[],
  omissionCounts: Readonly<Record<string, number>>
): ShareOmissionDisplayItem[] {
  const seen = new Set<string>();
  const out: ShareOmissionDisplayItem[] = [];
  for (const key of Object.keys(omissionCounts)) {
    const count = omissionCounts[key];
    if (typeof count === 'number' && Number.isFinite(count) && count > 0) {
      seen.add(key);
      out.push({ category: key, count: Math.floor(count) });
    }
  }
  for (let i = 0; i < omissions.length; i++) {
    const cat = omissions[i].trim();
    if (!cat || seen.has(cat)) continue;
    seen.add(cat);
    out.push({ category: cat, count: 0 });
  }
  out.sort((a, b) => (b.count !== a.count ? b.count - a.count : a.category.localeCompare(b.category)));
  return out;
}

// ============================================================================
// Safe Read-Only Markdown Sanitization (`AgentSharingMarkdown.swift` parity)
// ============================================================================

const PROMOTED_SHARE_FENCES: readonly string[] = [
  'mermaid',
  'math',
  'persona-view',
  'persona-pictures'
];

function isValidShareTcpPort(port: string): boolean {
  if (!/^\d{1,5}$/.test(port)) return false;
  const num = Number(port);
  return Number.isInteger(num) && num >= 1 && num <= 65535;
}

function isValidShareAuthority(authority: string): boolean {
  if (!authority || authority.includes('@') || authority.includes('\\')) return false;
  if (authority.startsWith('[')) {
    const close = authority.indexOf(']');
    if (close <= 1) return false;
    const inner = authority.slice(1, close);
    if (!inner.includes(':') || !/^[0-9a-fA-F:.]+$/.test(inner)) return false;
    const tail = authority.slice(close + 1);
    if (tail && (!tail.startsWith(':') || !isValidShareTcpPort(tail.slice(1)))) return false;
    return true;
  }
  if (authority.includes('[') || authority.includes(']')) return false;
  const colonIdx = authority.indexOf(':');
  let host = authority;
  if (colonIdx >= 0) {
    if (authority.indexOf(':', colonIdx + 1) >= 0) return false;
    if (!isValidShareTcpPort(authority.slice(colonIdx + 1))) return false;
    host = authority.slice(0, colonIdx);
  }
  return host.length > 0 && !host.startsWith('.') && !host.endsWith('.') && !host.includes('..') &&
    /^[A-Za-z0-9.-]+$/.test(host);
}

export function isSafeShareLink(rawUrl: string): boolean {
  let trimmed = (rawUrl || '').trim();
  if (trimmed.startsWith('<') && trimmed.endsWith('>') && trimmed.length >= 2) {
    trimmed = trimmed.slice(1, -1).trim();
  }
  if (!trimmed || /[\u0000-\u0020\u007f\s<>"'\\]/.test(trimmed)) return false;
  if (!/^https?:\/\//i.test(trimmed)) return false;
  const withoutScheme = trimmed.replace(/^https?:\/\//i, '');
  const slashIdx = withoutScheme.search(/[/?#]/);
  const authority = slashIdx >= 0 ? withoutScheme.slice(0, slashIdx) : withoutScheme;
  return isValidShareAuthority(authority);
}

function sanitizeSafeLinkTarget(rawTarget: string, dest: string): string {
  const trimmed = (rawTarget || '').trim();
  let tail = '';
  if (trimmed.startsWith('<')) {
    const endAngle = trimmed.indexOf('>');
    tail = endAngle > 1 ? trimmed.slice(endAngle + 1) : trimmed;
  } else {
    const spaceIdx = trimmed.search(/\s/);
    tail = spaceIdx >= 0 ? trimmed.slice(spaceIdx) : '';
  }
  if (tail.includes('<') || tail.includes('>')) {
    return dest;
  }
  return rawTarget;
}

interface InlineLinkMatch {
  readonly label: string;
  readonly rawTarget: string;
  readonly endIndex: number;
}

function extractShareLinkDestination(rawTarget: string): string {
  const trimmed = (rawTarget || '').trim();
  if (!trimmed) return '';
  if (trimmed.startsWith('<')) {
    const endAngle = trimmed.indexOf('>');
    if (endAngle > 1) return trimmed.slice(1, endAngle).trim();
  }
  const spaceIdx = trimmed.search(/\s/);
  return (spaceIdx >= 0 ? trimmed.slice(0, spaceIdx) : trimmed).trim();
}

function isAsciiPunctuation(ch: string): boolean {
  const code = ch.charCodeAt(0);
  return (code >= 0x21 && code <= 0x2f) ||
    (code >= 0x3a && code <= 0x40) ||
    (code >= 0x5b && code <= 0x60) ||
    (code >= 0x7b && code <= 0x7e);
}

function findClosingBacktickRun(text: string, start: number): number {
  let ticks = 0;
  while (start + ticks < text.length && text[start + ticks] === '`') ticks++;
  if (ticks === 0) return -1;
  let j = start + ticks;
  while (j < text.length) {
    if (text[j] === '`') {
      let closeTicks = 0;
      while (j + closeTicks < text.length && text[j + closeTicks] === '`') closeTicks++;
      if (closeTicks === ticks) return j + closeTicks;
      j += closeTicks;
    } else {
      j++;
    }
  }
  return -1;
}

function parseInlineShareLink(text: string, bracketIndex: number): InlineLinkMatch | null {
  let j = bracketIndex + 1;
  let bracketDepth = 1;
  while (j < text.length) {
    if (text[j] === '\\' && j + 1 < text.length) { j += 2; continue; }
    if (text[j] === '`') {
      const codeEnd = findClosingBacktickRun(text, j);
      if (codeEnd > j) {
        j = codeEnd;
        continue;
      }
      while (j < text.length && text[j] === '`') j++;
      continue;
    }
    if (text[j] === '[') bracketDepth++;
    else if (text[j] === ']') {
      bracketDepth--;
      if (bracketDepth === 0) break;
    }
    j++;
  }
  if (bracketDepth !== 0 || j + 1 >= text.length || text[j + 1] !== '(') return null;
  const label = text.slice(bracketIndex + 1, j);
  let k = j + 2;
  while (k < text.length && (text[k] === ' ' || text[k] === '\t')) k++;
  let inAngle = false;
  if (k < text.length && text[k] === '<') {
    inAngle = true;
    k++;
  }
  let parenDepth = 1;
  while (k < text.length) {
    if (text[k] === '\\' && k + 1 < text.length) { k += 2; continue; }
    if (inAngle) {
      if (text[k] === '>') inAngle = false;
      k++;
      continue;
    }
    if (text[k] === '(') parenDepth++;
    else if (text[k] === ')') {
      parenDepth--;
      if (parenDepth === 0) break;
    }
    k++;
  }
  if (parenDepth !== 0) return null;
  return {
    label,
    rawTarget: text.slice(j + 2, k),
    endIndex: k + 1
  };
}

function isPotentialAutolink(inner: string): boolean {
  if (inner.includes(':')) {
    const colon = inner.indexOf(':');
    const scheme = inner.slice(0, colon);
    return /^[A-Za-z][A-Za-z0-9+.-]*$/.test(scheme);
  }
  return inner.includes('@') && !inner.startsWith('@') && !inner.endsWith('@');
}

function findReferenceDefColon(trimmed: string): number {
  if (!trimmed.startsWith('[')) return -1;
  let j = 1;
  while (j < trimmed.length) {
    if (trimmed[j] === '\\' && j + 1 < trimmed.length) { j += 2; continue; }
    if (trimmed[j] === '[') return -1;
    if (trimmed[j] === ']') {
      if (j > 1 && j + 1 < trimmed.length && trimmed[j + 1] === ':') return j + 1;
      return -1;
    }
    j++;
  }
  return -1;
}

function sanitizeShareReferenceDefinition(line: string): string | null {
  const split = stripBlockquotePrefix(line);
  const trimmed = split.body.trim();
  const colonIdx = findReferenceDefColon(trimmed);
  if (colonIdx < 0) return null;
  const rest = trimmed.slice(colonIdx + 1).trim();
  if (!rest) return null;
  const dest = extractShareLinkDestination(rest);
  if (isSafeShareLink(dest)) return null;
  return '';
}

function sanitizeShareLine(line: string): string {
  let out = '';
  let i = 0;
  while (i < line.length) {
    if (line[i] === '\\' && i + 1 < line.length && isAsciiPunctuation(line[i + 1])) {
      out += line.slice(i, i + 2);
      i += 2;
      continue;
    }
    if (line[i] === '`') {
      const codeEnd = findClosingBacktickRun(line, i);
      if (codeEnd > i) {
        out += line.slice(i, codeEnd);
        i = codeEnd;
      } else {
        let ticks = 0;
        while (i + ticks < line.length && line[i + ticks] === '`') ticks++;
        out += line.slice(i, i + ticks);
        i += ticks;
      }
      continue;
    }
    if (line[i] === '!' && i + 1 < line.length && line[i + 1] === '[') {
      const match = parseInlineShareLink(line, i + 1);
      if (match) {
        const alt = match.label.trim();
        if (alt) out += `[${alt}]`;
        i = match.endIndex;
        continue;
      }
    }
    if (line[i] === '[') {
      const match = parseInlineShareLink(line, i);
      if (match) {
        const dest = extractShareLinkDestination(match.rawTarget);
        if (isSafeShareLink(dest)) {
          const safeTarget = sanitizeSafeLinkTarget(match.rawTarget, dest);
          out += `[${sanitizeShareLine(match.label)}](${safeTarget})`;
        } else {
          out += sanitizeShareLine(match.label);
        }
        i = match.endIndex;
        continue;
      }
    }
    if (line[i] === '<') {
      let close = -1;
      let quote = '';
      for (let j = i + 1; j < line.length; j++) {
        const ch = line[j];
        if (quote) {
          if (ch === quote) quote = '';
          continue;
        }
        if (ch === '"' || ch === "'") {
          quote = ch;
          continue;
        }
        if (ch === '>') { close = j; break; }
        if (ch === '<') break;
      }
      if (close > i) {
        const inner = line.slice(i + 1, close);
        const hasWs = /\s/.test(inner);
        if (!hasWs && isSafeShareLink(inner)) {
          out += line.slice(i, close + 1);
        } else if (!hasWs && isPotentialAutolink(inner)) {
          out += inner;
        } else if (/^(?:\/?[A-Za-z][A-Za-z0-9-]*(?:[\s/]|$)|!--)/.test(inner)) {
          // Neutralize inline HTML tags (with or without attributes) and comments.
          out += `&lt;${inner}&gt;`;
        } else {
          out += line.slice(i, close + 1);
        }
        i = close + 1;
        continue;
      }
      if (/^(?:\/?[A-Za-z][A-Za-z0-9-]*(?:[\s/]|$)|!--)/.test(line.slice(i + 1))) {
        out += '&lt;';
        i++;
        continue;
      }
    }
    out += line[i];
    i++;
  }
  return out;
}

function parseFenceOpening(trimmed: string): { marker: string; info: string } | null {
  const m = trimmed.match(/^(```+|~~~+)(.*)$/);
  if (!m) return null;
  const marker = m[1];
  const rest = m[2] || '';
  if (marker[0] === '`' && rest.includes('`')) return null;
  return { marker, info: rest.trim() };
}

function isFenceClosing(marker: string, trimmed: string): boolean {
  const ch = marker[0];
  const minLen = marker.length;
  const re = ch === '`' ? /^(`+)\s*$/ : /^(~+)\s*$/;
  const m = trimmed.match(re);
  return !!m && m[1].length >= minLen;
}

interface BlockquoteSplit {
  readonly prefix: string;
  readonly body: string;
}

function stripBlockquotePrefix(line: string): BlockquoteSplit {
  const m = /^((?:[ \t]*>[ \t]?)+)(.*)$/.exec(line);
  if (!m) return { prefix: '', body: line };
  return { prefix: m[1], body: m[2] };
}

function blockquoteDepth(prefix: string): number {
  let depth = 0;
  for (let i = 0; i < prefix.length; i++) {
    if (prefix[i] === '>') depth++;
  }
  return depth;
}

function isReferenceDefLabelOnly(body: string): boolean {
  const trimmed = body.trim();
  const colonIdx = findReferenceDefColon(trimmed);
  return colonIdx > 0 && colonIdx === trimmed.length - 1;
}

function isThematicBreakOrHeading(trimmed: string): boolean {
  return /^#{1,6}(?:[ \t]|$)/.test(trimmed) ||
    /^(?:\*[ \t]*){3,}$/.test(trimmed) ||
    /^(?:-[ \t]*){3,}$/.test(trimmed) ||
    /^(?:_[ \t]*){3,}$/.test(trimmed);
}

/**
 * Sanitizes Markdown outside code spans/fences:
 * - keeps only `http:` / `https:` links without embedded credentials,
 * - strips images (`![alt](url)` -> `[alt]`),
 * - removes unsafe reference definitions (`[x]: javascript:...`),
 * - neutralizes inline HTML tags,
 * - downgrades live-view fences (`mermaid`, `math`, `persona-view`, `persona-pictures`) to plain code blocks.
 */
export function sanitizeShareMarkdown(markdown: string): string {
  const text = (markdown || '').replace(/\r\n?/g, '\n');
  if (!text) return '';
  const lines = text.split('\n');
  const out: string[] = [];
  let activeFence: string | null = null;
  let activeFenceQuoteDepth: number = 0;
  let inParagraph: boolean = false;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const split = stripBlockquotePrefix(line);
    const quoteDepth = blockquoteDepth(split.prefix);
    const trimmed = split.body.trim();
    if (activeFence !== null) {
      if (quoteDepth < activeFenceQuoteDepth) {
        activeFence = null;
        activeFenceQuoteDepth = 0;
      } else {
        if (quoteDepth === activeFenceQuoteDepth && isFenceClosing(activeFence, trimmed)) {
          activeFence = null;
          activeFenceQuoteDepth = 0;
        }
        out.push(line);
        continue;
      }
    }
    const opened = parseFenceOpening(trimmed);
    if (opened) {
      activeFence = opened.marker;
      activeFenceQuoteDepth = quoteDepth;
      inParagraph = false;
      const lang = opened.info.split(/\s+/, 1)[0].toLowerCase();
      if (PROMOTED_SHARE_FENCES.includes(lang)) {
        const markerIdx = split.body.indexOf(opened.marker);
        const leading = markerIdx >= 0 ? split.body.slice(0, markerIdx) : '';
        out.push(split.prefix + leading + opened.marker + 'text');
      } else {
        out.push(line);
      }
      continue;
    }
    if (!trimmed) {
      inParagraph = false;
      out.push(line);
      continue;
    }
    if (!inParagraph && quoteDepth === 0 && (line.startsWith('    ') || line.startsWith('\t'))) {
      out.push(line);
      continue;
    }
    if (isReferenceDefLabelOnly(split.body) && i + 1 < lines.length) {
      const nextSplit = stripBlockquotePrefix(lines[i + 1]);
      const nextTrimmed = nextSplit.body.trim();
      if (nextTrimmed && blockquoteDepth(nextSplit.prefix) === quoteDepth) {
        inParagraph = false;
        const dest = extractShareLinkDestination(nextTrimmed);
        if (!isSafeShareLink(dest)) {
          out.push('');
          i++;
          continue;
        }
        out.push(line);
        const safeNext = sanitizeSafeLinkTarget(nextTrimmed, dest);
        out.push(safeNext === nextTrimmed ? lines[i + 1] : nextSplit.prefix + safeNext);
        i++;
        continue;
      }
    }
    const refNeutralized = sanitizeShareReferenceDefinition(line);
    if (refNeutralized !== null) {
      inParagraph = false;
      out.push(refNeutralized);
      continue;
    }
    out.push(sanitizeShareLine(line));
    inParagraph = !isThematicBreakOrHeading(trimmed);
  }
  return out.join('\n');
}

// Limit the rendered height instead of deleting Markdown, list numbers or path characters.
export function compactShareSnippet(text: string): string {
  return text;
}

export function compactShareExcerpt(text: string): string {
  return sanitizeShareMarkdown(text);
}

function parseErrorBodyRecord(rawBody: string): Record<string, Object> {
  if (!rawBody) return {};
  try {
    const parsed: Object = JSON.parse(rawBody) as Object;
    return asRecord(parsed);
  } catch (_) {
    return {};
  }
}

function hasRetryableFieldOnError(rec: Record<string, Object>, bodyObj: Record<string, Object>): boolean {
  if (typeof rec['retryable'] === 'boolean') return true;
  const fields = asRecord(rec['fields']);
  if (typeof fields['retryable'] === 'boolean') return true;
  if (typeof bodyObj['retryable'] === 'boolean') return true;
  return false;
}

export function isMissingShareEndpointError(rawError: Object | undefined | null): boolean {
  const rec = asRecord(rawError);
  const status = readNumber(rec, 'status', 0);
  const bodyObj = parseErrorBodyRecord(readText(rec, 'rawBody'));
  const code = (readText(rec, 'code', readText(bodyObj, 'code', readText(rec, 'message')))).toLowerCase();
  if (status === 405 || status === 501) return true;
  if (code === 'route_not_found' || code === 'method_not_allowed' || code === 'not_implemented' || code === 'hub_outdated') {
    return true;
  }
  if (status === 404) {
    if (code !== 'not_found' && code !== 'share_not_found') return true;
    // Older Hubs fall through apierr.Body(404) emitting {"code":"not_found","retryable":false};
    // newer share routes use shareTransportError which omits "retryable".
    if (code === 'not_found' && hasRetryableFieldOnError(rec, bodyObj)) return true;
  }
  return false;
}

export function mapShareHttpCode(rawError: Object | undefined | null, isAssistant: boolean): string {
  const rec = asRecord(rawError);
  const status = readNumber(rec, 'status', 0);
  const bodyObj = parseErrorBodyRecord(readText(rec, 'rawBody'));
  const rawCode = readText(rec, 'code', readText(bodyObj, 'code', readText(rec, 'message'))).toLowerCase();
  const cleanCode = /^[a-z][a-z0-9_]{0,63}$/.test(rawCode) ? rawCode : '';
  if (isAssistant) {
    if (cleanCode === 'not_implemented' || cleanCode === 'route_not_found' || cleanCode === 'method_not_allowed' || cleanCode === 'hub_outdated') {
      return 'hub_outdated';
    }
    if (status === 405 || status === 501) return 'hub_outdated';
    if (status === 404 && (cleanCode !== 'not_found' || hasRetryableFieldOnError(rec, bodyObj))) {
      return 'hub_outdated';
    }
  }
  return cleanCode || 'unavailable';
}

export const PRE_COMMIT_SHARE_REFUSAL_STATUSES: Readonly<Record<string, number>> = {
  source_unsupported: 409,
  source_incomplete: 409,
  source_limit: 409,
  node_outdated: 409,
  machine_offline: 503,
  mesh_machine_unsupported: 409,
  manager_unsupported: 409,
  preview_required: 409,
  preview_changed: 409,
  insecure_transport_ack_required: 409
};

export function isPreviewRecoverableShareCode(code: string | null | undefined): boolean {
  const c = (code || '').trim().toLowerCase();
  return c === 'preview_required' || c === 'preview_changed' || c === 'insecure_transport_ack_required';
}

export interface ShareSubmitEligibilityArgs {
  readonly busy: boolean;
  readonly canShare: boolean;
  readonly preview: SharePreview | undefined;
  readonly freshPreviewRequired: boolean;
  readonly hasValidSelection: boolean;
  readonly needsHttpAck: boolean;
  readonly httpRiskAck: boolean;
}

export function extractShareHttpStatus(rawError: Object | undefined | null): number {
  const rec = asRecord(rawError);
  const bodyObj = parseErrorBodyRecord(readText(rec, 'rawBody'));
  return readNumber(rec, 'status', readNumber(bodyObj, 'status', 0));
}

export function isPreCommitShareRefusal(rawError: Object | undefined | null, isAssistant: boolean = false): boolean {
  const status = extractShareHttpStatus(rawError);
  const code = mapShareHttpCode(rawError, isAssistant);
  const expectedStatus = PRE_COMMIT_SHARE_REFUSAL_STATUSES[code];
  return expectedStatus !== undefined && status === expectedStatus;
}

export function isListPreservingShareError(code: string | null | undefined): boolean {
  return (code || '').trim().toLowerCase() === 'share_link_unrecoverable';
}

export function canSubmitShareCreate(args: ShareSubmitEligibilityArgs): boolean {
  if (args.busy || !args.canShare) return false;
  if (args.freshPreviewRequired && !args.preview) return false;
  if (args.preview && !args.preview.can_create) return false;
  if (!args.hasValidSelection) return false;
  if (args.needsHttpAck && !args.httpRiskAck) return false;
  return true;
}

export function resolveShareGuidance(
  code: string | null | undefined,
  canClaim: boolean = false,
  isAssistant: boolean = false
): ShareGuidance {
  const c = (code || '').trim().toLowerCase();
  if (!c) {
    if (canClaim && !isAssistant) {
      return {
        kind: 'candidate_claim',
        titleKey: 'share_claim_candidate_title',
        bodyKey: 'share_claim_candidate_body',
        actionHintKey: 'share_claim_candidate_action',
        blocking: true
      };
    }
    return { kind: 'none', titleKey: '', bodyKey: '', actionHintKey: '', blocking: false };
  }
  if (canClaim && !isAssistant && c === 'ownership_unbound') {
    return {
      kind: 'candidate_claim',
      titleKey: 'share_claim_candidate_title',
      bodyKey: 'share_claim_candidate_body',
      actionHintKey: 'share_claim_candidate_action',
      blocking: true
    };
  }
  switch (c) {
    case 'ownership_unbound':
      return {
        kind: 'ownership_unbound',
        titleKey: 'share_guidance_ownership_unbound_title',
        bodyKey: 'share_guidance_ownership_unbound_body',
        actionHintKey: 'share_guidance_ownership_unbound_hint',
        blocking: true
      };
    case 'owner_enrollment_required':
      return {
        kind: 'owner_enrollment_required',
        titleKey: 'share_guidance_enrollment_title',
        bodyKey: 'share_guidance_enrollment_body',
        actionHintKey: 'share_guidance_enrollment_hint',
        blocking: true
      };
    case 'manager_owner_unbound':
      return {
        kind: 'ownership_unbound',
        titleKey: 'share_guidance_manager_unbound_title',
        bodyKey: 'share_guidance_manager_unbound_body',
        actionHintKey: 'share_guidance_ownership_unbound_hint',
        blocking: true
      };
    case 'empty_after_filter':
      return {
        kind: 'empty_after_filter',
        titleKey: 'share_guidance_empty_filter_title',
        bodyKey: 'share_guidance_empty_filter_body',
        actionHintKey: '',
        blocking: true
      };
    case 'source_unsupported':
    case 'source_incomplete':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_source_unsupported_title',
        bodyKey: 'share_refusal_source_unsupported',
        actionHintKey: '',
        blocking: true
      };
    case 'source_limit':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_source_limit_title',
        bodyKey: 'share_refusal_source_limit',
        actionHintKey: '',
        blocking: true
      };
    case 'node_outdated':
      return {
        kind: 'hub_outdated',
        titleKey: 'share_guidance_node_outdated_title',
        bodyKey: 'share_refusal_node_outdated',
        actionHintKey: '',
        blocking: true
      };
    case 'machine_offline':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_machine_offline_title',
        bodyKey: 'share_refusal_machine_offline',
        actionHintKey: '',
        blocking: true
      };
    case 'mesh_machine_unsupported':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_mesh_unsupported_title',
        bodyKey: 'share_refusal_mesh_machine_unsupported',
        actionHintKey: '',
        blocking: true
      };
    case 'manager_unsupported':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_manager_unsupported_title',
        bodyKey: 'share_refusal_manager_unsupported',
        actionHintKey: '',
        blocking: true
      };
    case 'preview_required':
    case 'preview_changed':
    case 'insecure_transport_ack_required':
      return {
        kind: 'preview_required',
        titleKey: 'share_guidance_preview_required_title',
        bodyKey: 'share_refusal_preview_required',
        actionHintKey: '',
        blocking: false
      };
    case 'share_link_unrecoverable':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_link_unrecoverable_title',
        bodyKey: 'share_link_unrecoverable_notice',
        actionHintKey: '',
        blocking: true
      };
    case 'hub_outdated':
      return {
        kind: 'hub_outdated',
        titleKey: 'share_guidance_outdated_title',
        bodyKey: 'share_guidance_outdated_body',
        actionHintKey: '',
        blocking: true
      };
    case 'not_owner':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_not_owner_title',
        bodyKey: 'share_guidance_not_owner_body',
        actionHintKey: '',
        blocking: true
      };
    case 'conversation_cleared':
    case 'conversation_archived':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_archived_title',
        bodyKey: 'share_guidance_archived_body',
        actionHintKey: '',
        blocking: true
      };
    default:
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_unavailable_title',
        bodyKey: 'share_guidance_unavailable_body',
        actionHintKey: '',
        blocking: true
      };
  }
}

export function omissionLabelKey(category: string): string {
  switch ((category || '').trim().toLowerCase()) {
    case 'unknown_provenance': return 'share_omit_unknown_provenance';
    case 'unfinished_turn': return 'share_omit_unfinished_turn';
    case 'unassociated_execution': return 'share_omit_unassociated_execution';
    case 'component_incomplete': return 'share_omit_component_incomplete';
    case 'component_limit': return 'share_omit_component_limit';
    case 'context_snapshot': return 'share_omit_context_snapshot';
    case 'forwarded_content': return 'share_omit_forwarded_content';
    case 'relayed_turn': return 'share_omit_relayed_turn';
    case 'tool_output': return 'share_omit_tool_output';
    case 'unattended_turn': return 'share_omit_unattended_turn';
    case 'compaction_summary': return 'share_omit_compaction_summary';
    case 'card_or_approval': return 'share_omit_card_or_approval';
    case 'delegation_brief': return 'share_omit_delegation_brief';
    case 'incomplete_or_unclosed': return 'share_omit_incomplete_or_unclosed';
    case 'unsupported_content': return 'share_omit_unsupported_content';
    default: return 'share_omit_filtered';
  }
}

export function redactedCreateSummary(shareId: string | undefined, url: string | undefined): string {
  const id = (shareId || '').trim() || 'share';
  const hasUrl = !!(url || '').trim();
  return `Share(${id}, url=${hasUrl ? '<redacted>' : '<empty>'})`;
}

export const SHARING_SITE_PATH: string = '/api/v1/sharing/site';

export interface SharingSite {
  readonly origin: string;
  readonly defaultOrigin: string;
  readonly privateNetwork: boolean;
  readonly ready: boolean;
  readonly canEdit: boolean;
  readonly http: boolean;
  readonly reason: string;
  readonly source: string;
}

export interface ShareRequirement {
  code: string;
}

export interface ShareOpening {
  catalog?: ShareCatalog;
  shares: ShareMetadata[];
  site?: SharingSite;
  missing: ShareRequirement[];
}

export function sharingSiteHeaders(): Record<string, string> {
  const headers: Record<string, string> = {};
  // This setting belongs to the whole Hub. The transport consumes this empty override locally.
  headers['X-Persona-Manager'] = '';
  return headers;
}

// A sharing site is an origin, not a page URL. Keep this separate from the
// public /share/... link check, which also works for a same-origin link.
function validSharingOrigin(origin: string): boolean {
  const match = /^https?:\/\/([a-z0-9.-]+|\[[a-f0-9:.]+\])(?::(\d{1,5}))?$/i.exec(origin);
  return !!match && isSafeShareLink(origin) && !match[1].includes('..') &&
    (!match[2] || (Number(match[2]) > 0 && Number(match[2]) <= 65535));
}

// Check the typed and normalized hostname before suggesting a connection.
// The Hub decides whether it can serve the address.
export function isPublicSharingHost(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/^\[|\]$/g, '').replace(/\.$/, '');
  if (host.includes(':')) {
    // Only offer global unicast IPv6. This excludes mapped IPv4 and scoped addresses.
    return /^[23][0-9a-f]{3}:[0-9a-f:]+$/.test(host);
  }
  if (!host.includes('.') || host.length > 253 || host.split('.').some((part: string) =>
    !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(part))) return false;
  if (/^[0-9.]+$/.test(host)) {
    const parts = host.split('.');
    if (parts.length !== 4 || parts.some((part: string) => Number(part) > 255 || String(Number(part)) !== part)) return false;
    const a = Number(parts[0]), b = Number(parts[1]);
    return a > 0 && a < 224 && a !== 10 && a !== 127 && !(a === 100 && b >= 64 && b <= 127) &&
      !(a === 169 && b === 254) && !(a === 172 && b >= 16 && b <= 31) && !(a === 192 && b === 168);
  }
  return !/\.(?:localhost|local|home\.arpa|internal|lan|localdomain|invalid|[0-9]+|0x[a-f0-9]+)$/.test(host);
}

export function sharingAddressLabel(site: SharingSite): string {
  if (site.source === 'default') return 'sharing_address_default';
  return site.origin === site.defaultOrigin ? 'sharing_address_hub' : 'sharing_address_custom';
}

export function parseSharingSite(raw: Record<string, Object>): SharingSite | undefined {
  const origin = readText(raw, 'origin');
  const ready = readBool(raw, 'ready');
  if (typeof raw['ready'] !== 'boolean' || typeof raw['origin'] !== 'string' ||
    typeof raw['can_edit'] !== 'boolean' || (ready && !origin) || (!!origin && !validSharingOrigin(origin))) return undefined;
  const fallback = readText(raw, 'default_origin');
  const defaultOrigin = validSharingOrigin(fallback) ? fallback : '';
  const privateNetwork = readBool(raw, 'private_network');
  const source = readText(raw, 'source');
  const reason = readText(raw, 'reason');
  return { origin, defaultOrigin, privateNetwork, source, ready, reason,
    canEdit: readBool(raw, 'can_edit') && source !== 'config' && !reason,
    http: readBool(raw, 'http') || /^http:\/\//i.test(origin) };
}

export function shareSiteError(code: string): string {
  switch (code) {
    case 'site_invalid': return 'sharing_address_invalid';
    case 'site_same_as_app': return 'sharing_address_same';
    case 'site_conflict': return 'sharing_address_conflict';
    case 'site_private_address': return 'sharing_address_public';
    case 'site_private_network': case 'private_network': return 'sharing_address_private';
    case 'site_member_hub': case 'member_hub': return 'sharing_address_member';
    case 'site_config': case 'config': return 'sharing_address_config';
    case 'site_needs_admin': case 'needs_admin': case 'owner_enrollment_required': return 'sharing_address_admin';
    default: return 'sharing_address_failed';
  }
}

export function copyableShareUrl(raw: string | undefined, status: string): string {
  const value = (raw || '').trim();
  const match = /^(.+)\/share\/[A-Za-z0-9_-]{64}$/.exec(value);
  return status === 'active' && match && validSharingOrigin(match[1]) ? value : '';
}

export function shareExpiry(createdAt: string, days: number, now: number = Date.now()): string {
  const created = Date.parse(createdAt);
  const deadline = now + days * 86400000;
  if (![1, 3, 7, 30].includes(days) || !Number.isFinite(created) || !Number.isFinite(deadline) ||
    deadline > created + 30 * 86400000) return '';
  return new Date(deadline).toISOString();
}

export function shareRequirement(code: string, claimable: boolean = false): string {
  switch (code) {
    case 'owner_enrollment_required': return 'device';
    case 'ownership_unbound': return claimable ? 'claim' : 'ownership';
    case 'manager_owner_unbound': case 'not_owner': return 'ownership';
    case 'public_origin_unavailable': return 'site';
    case 'machine_offline': return 'offline';
    case 'node_outdated': case 'manager_unsupported': case 'hub_outdated': return 'update';
    case 'empty_after_filter': return 'empty';
    case 'conversation_archived': return 'archived';
    case 'source_limit': return 'limit';
    case 'source_incomplete': return 'incomplete';
    case 'source_unsupported': case 'mesh_machine_unsupported': case 'conversation_cleared': return 'unsupported';
    case 'snapshot_expired': case 'stale_snapshot': return 'stale';
    default: return '';
  }
}

interface SharingRead {
  value?: Record<string, Object>;
  error?: string;
  unavailable?: boolean;
}
type SharingReader = (path: string, site: boolean) => Promise<Record<string, Object>>;

async function readSharePart(read: SharingReader, path: string, site: boolean, assistant: boolean): Promise<SharingRead> {
  try {
    return { value: await read(path, site) };
  } catch (error) {
    const err = error as Object;
    return { error: mapShareHttpCode(err, assistant), unavailable: site && isMissingShareEndpointError(err) };
  }
}

export function shareSnapshotProblem(catalog: ShareCatalog): string {
  if (!catalog.complete || !catalog.snapshot_id || !catalog.snapshot_version) return 'incomplete';
  const until = Date.parse(catalog.expires_at);
  if (!Number.isFinite(until) || until <= Date.now()) return 'stale';
  return '';
}

// Keep the three outcomes independent. A device awaiting approval may also need an address,
// and a missing computer must never hide links the owner may wish to stop.
export async function readShareOpening(kind: ShareTargetKind, machine: string, session: string,
  read: SharingReader): Promise<ShareOpening> {
  const assistant = kind === 'assistant';
  const parts = await Promise.all([
    readSharePart(read, shareListPath(kind, machine, session), false, assistant),
    readSharePart(read, shareCatalogPath(kind, machine, session), false, assistant),
    readSharePart(read, SHARING_SITE_PATH, true, false)
  ]);
  const list = parts[0], source = parts[1], address = parts[2];
  const shares = parseShareListResponse(list.value);
  const catalog = source.value ? parseShareCatalog(source.value) : undefined;
  const site = address.value ? parseSharingSite(address.value) : undefined;
  const missing: ShareRequirement[] = [];
  const add = (code: string): void => {
    if (!code || missing.some((item: ShareRequirement) => item.code === code)) return;
    const requirement: ShareRequirement = { code };
    if (code === 'device') missing.unshift(requirement);
    else missing.push(requirement);
  };
  if (list.error) add(shareRequirement(list.error) || 'links');
  else if (!list.value || !Array.isArray(list.value['shares'])) add('links');
  if (catalog?.can_share) add(shareSnapshotProblem(catalog));
  else {
    const reason = source.error || catalog?.reason || '';
    add(shareRequirement(reason, !assistant && catalog?.can_claim === true) || 'catalog');
  }
  if (site && !site.ready) add(site.origin ? 'viewer' : 'site');
  if (!site && !address.unavailable) add('site_read');
  return { shares, catalog, site, missing };
}
