/**
 * Pure domain types, API path/payload builders, URL helpers, thread grouping,
 * unread summation, local asset parsing, and Design System 5.8 time formatting
 * for External Review Sharing & Review Center (#25936, #25220).
 *
 * Zero `@kit.*` dependencies so all contracts execute directly under Node tests.
 */

import { interfaceIntlLocale } from './ClientLocale.ts';
import { formatCodeCommentTime } from './ExtensionReviewPayload.ts';
import { formatWhen, formatWhenAhead, isMeaningfulTime, parseTimeMs } from './TimeRule.ts';

export type ReviewSnapshotStatus = 'active' | 'locked' | 'expired' | 'revoked';
export type ReviewCommentResolutionStatus = 'open' | 'in_progress' | 'resolved' | 'wontfix';
export type ReviewCommentVisibility = 'public' | 'internal';
export type ReviewListFilter = 'all' | 'open' | 'unread' | 'archived';
export type ReviewDetailTab = 'open' | 'all' | 'resolved' | 'ledger' | 'invites' | 'doc';

type ReviewCommentAuthorRole = 'reviewer' | 'owner';
type ReviewInviteStatus = 'active' | 'expired' | 'revoked';

export const REVIEW_EXPIRY_PRESETS_HOURS: readonly number[] = [24, 72, 168, 720, 0];
export const MAX_REVIEW_ASSETS: number = 32;
export const MAX_REVIEW_ASSET_BYTES: number = 8 * 1024 * 1024;
export const MAX_REVIEW_TOTAL_ASSET_BYTES: number = 16 * 1024 * 1024;
// Creation includes asset uploads; this is the Hub's request limit, not a bound on an owner GET.
export const MAX_REVIEW_BODY_BYTES: number = 24 * 1024 * 1024;
// Local memory ceiling for the complete, unpaged owner response. Never decode a prefix as a bundle.
export const REVIEW_OWNER_READ_BUDGET_BYTES: number = 32 * 1024 * 1024;
// A full owner response can take minutes on mobile. The native transport keeps its normal idle timeout.
export const REVIEW_OWNER_READ_TRANSFER_MS: number = 5 * 60 * 1000;
export const MAX_REVIEW_DIRECT_HTTP_BYTES: number = 3_800_000;

const MIN_REVIEW_PASSCODE_BYTES: number = 4;
const MAX_REVIEW_PASSCODE_BYTES: number = 128;
const ALLOWED_IMAGE_MIMES: readonly string[] = [
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
  'image/svg+xml'
];

export interface ReviewSnapshotSummary {
  readonly id: string;
  readonly token_preview: string;
  readonly title: string;
  readonly source_machine: string;
  readonly source_session: string;
  readonly source_item_id: string;
  readonly supersedes_snapshot_id: string;
  readonly has_passcode: boolean;
  readonly locked: boolean;
  readonly status: ReviewSnapshotStatus;
  readonly expires_at: string;
  readonly revoked_at: string;
  readonly owner_seen_at: string;
  readonly created_at: string;
  readonly updated_at: string;
  readonly comment_count: number;
  readonly unread_comment_count: number;
  readonly open_comment_count: number;
  readonly resolved_comment_count: number;
  readonly asset_count: number;
}

export interface ReviewSnapshotDetail extends ReviewSnapshotSummary {
  readonly markdown: string;
}

interface ReviewAssetInfo {
  readonly id: string;
  readonly snapshot_id: string;
  readonly original_ref: string;
  readonly filename: string;
  readonly mime_type: string;
  readonly size_bytes: number;
  readonly created_at: string;
}

export interface ReviewExternalComment {
  readonly id: string;
  readonly parent_id: string;
  readonly section_key: string;
  readonly section_label: string;
  readonly author_name: string;
  readonly author_role: ReviewCommentAuthorRole;
  readonly visibility: ReviewCommentVisibility;
  readonly body: string;
  readonly quote_text: string;
  readonly quote_prefix: string;
  readonly quote_suffix: string;
  readonly quote_start: number;
  readonly quote_end: number;
  readonly invite_id: string;
  readonly invite_label: string;
  readonly resolution_status: ReviewCommentResolutionStatus;
  readonly resolution_note: string;
  readonly resolved_by: string;
  readonly resolved_at: string;
  readonly resolved_in_snapshot_id: string;
  readonly created_at: string;
  readonly updated_at: string;
}

export interface ReviewCommentEvent {
  readonly id: string;
  readonly snapshot_id: string;
  readonly comment_id: string;
  readonly actor_role: string;
  readonly actor_name: string;
  readonly event_kind: string;
  readonly from_status: string;
  readonly to_status: string;
  readonly note: string;
  readonly ref_snapshot_id: string;
  readonly ref_session_id: string;
  readonly created_at: string;
}

export interface ReviewInviteSummary {
  readonly id: string;
  readonly snapshot_id: string;
  readonly reviewer_label: string;
  readonly bypass_passcode: boolean;
  readonly signed_token: string;
  readonly status: ReviewInviteStatus;
  readonly expires_at: string;
  readonly revoked_at: string;
  readonly last_used_at: string;
  readonly created_at: string;
}

export interface ReviewDetailBundle {
  readonly review: ReviewSnapshotDetail;
  readonly assets: readonly ReviewAssetInfo[];
  readonly comments: readonly ReviewExternalComment[];
  readonly events: readonly ReviewCommentEvent[];
  readonly invites: readonly ReviewInviteSummary[];
  readonly section_titles: Readonly<Record<string, string>>;
}

export interface ReviewThreadGroup {
  readonly root: ReviewExternalComment;
  readonly replies: readonly ReviewExternalComment[];
  readonly resolvedStatus: ReviewCommentResolutionStatus;
}

interface ReviewShareCreateAsset {
  readonly original_ref: string;
  readonly filename: string;
  readonly mime_type: string;
  readonly data_base64: string;
}

export interface ReviewShareDraft {
  readonly title: string;
  readonly markdown: string;
  readonly source_machine?: string;
  readonly source_session?: string;
  readonly source_item_id?: string;
  readonly cwd?: string;
  readonly supersedes_snapshot_id?: string;
}

export interface ReviewCreateResult {
  readonly review: ReviewSnapshotDetail;
  readonly public_url: string;
}

export interface ReviewDigestResult {
  readonly digested_count: number;
  readonly total_comments: number;
  readonly summary: string;
  readonly notified: boolean;
}

interface ReviewDigestSignal {
  readonly shouldRefresh: boolean;
  readonly snapshotId: string;
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function asArray(value: Object | undefined | null): Object[] {
  return Array.isArray(value) ? (value as Object[]) : [];
}

function readText(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v : fallback;
}

function readTrimmed(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v.trim() : fallback;
}

function readBool(rec: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const v = rec[key];
  return typeof v === 'boolean' ? v : fallback;
}

function readInt(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v) ? Math.floor(v) : fallback;
}

function normalizeSnapshotStatus(raw: string): ReviewSnapshotStatus {
  const clean = raw.trim().toLowerCase();
  if (clean === 'locked' || clean === 'expired' || clean === 'revoked') return clean;
  return 'active';
}

function normalizeInviteStatus(raw: string): ReviewInviteStatus {
  const clean = raw.trim().toLowerCase();
  if (clean === 'expired' || clean === 'revoked') return clean;
  return 'active';
}

function normalizeResolutionStatus(raw: string): ReviewCommentResolutionStatus {
  const clean = raw.trim().toLowerCase();
  if (clean === 'in_progress' || clean === 'resolved' || clean === 'wontfix') return clean;
  return 'open';
}

function normalizeVisibility(raw: string): ReviewCommentVisibility {
  return raw.trim().toLowerCase() === 'internal' ? 'internal' : 'public';
}

function normalizeAuthorRole(raw: string): ReviewCommentAuthorRole {
  return raw.trim().toLowerCase() === 'owner' ? 'owner' : 'reviewer';
}

function encodeSegment(value: string): string {
  return encodeURIComponent(value.trim());
}

export function reviewSharesListPath(sourceMachine: string = '', sourceSession: string = ''): string {
  const params: string[] = [];
  if (sourceMachine.trim()) params.push('source_machine=' + encodeSegment(sourceMachine));
  if (sourceSession.trim()) params.push('source_session=' + encodeSegment(sourceSession));
  return params.length > 0 ? '/api/v1/review-shares?' + params.join('&') : '/api/v1/review-shares';
}

export function reviewSharePath(id: string): string {
  return '/api/v1/review-shares/' + encodeSegment(id);
}

export function reviewShareSeenPath(id: string): string {
  return reviewSharePath(id) + '/seen';
}

export function reviewShareCommentsPath(id: string): string {
  return reviewSharePath(id) + '/comments';
}

export function reviewShareResolutionPath(id: string, commentId: string): string {
  return reviewSharePath(id) + '/comments/' + encodeSegment(commentId) + '/resolution';
}

export function reviewShareInvitesPath(id: string): string {
  return reviewSharePath(id) + '/invites';
}

export function reviewShareInvitePath(id: string, inviteId: string): string {
  return reviewShareInvitesPath(id) + '/' + encodeSegment(inviteId);
}

export function reviewShareDigestPath(id: string): string {
  return reviewSharePath(id) + '/digest';
}

export function parseReviewSnapshotSummary(raw: Record<string, Object>): ReviewSnapshotSummary {
  const id = readTrimmed(raw, 'id');
  const status = normalizeSnapshotStatus(readText(raw, 'status', 'active'));
  const locked = readBool(raw, 'locked', status === 'locked');
  return {
    id,
    token_preview: readTrimmed(raw, 'token_preview'),
    title: readTrimmed(raw, 'title'),
    source_machine: readTrimmed(raw, 'source_machine'),
    source_session: readTrimmed(raw, 'source_session'),
    source_item_id: readTrimmed(raw, 'source_item_id'),
    supersedes_snapshot_id: readTrimmed(raw, 'supersedes_snapshot_id'),
    has_passcode: readBool(raw, 'has_passcode'),
    locked,
    status: locked && status === 'active' ? 'locked' : status,
    expires_at: readTrimmed(raw, 'expires_at'),
    revoked_at: readTrimmed(raw, 'revoked_at'),
    owner_seen_at: readTrimmed(raw, 'owner_seen_at'),
    created_at: readTrimmed(raw, 'created_at'),
    updated_at: readTrimmed(raw, 'updated_at'),
    comment_count: Math.max(0, readInt(raw, 'comment_count')),
    unread_comment_count: Math.max(0, readInt(raw, 'unread_comment_count')),
    open_comment_count: Math.max(0, readInt(raw, 'open_comment_count')),
    resolved_comment_count: Math.max(0, readInt(raw, 'resolved_comment_count')),
    asset_count: Math.max(0, readInt(raw, 'asset_count'))
  };
}

function parseReviewSnapshotDetail(raw: Record<string, Object>): ReviewSnapshotDetail {
  const base = parseReviewSnapshotSummary(raw);
  return {
    id: base.id,
    token_preview: base.token_preview,
    title: base.title,
    source_machine: base.source_machine,
    source_session: base.source_session,
    source_item_id: base.source_item_id,
    supersedes_snapshot_id: base.supersedes_snapshot_id,
    has_passcode: base.has_passcode,
    locked: base.locked,
    status: base.status,
    expires_at: base.expires_at,
    revoked_at: base.revoked_at,
    owner_seen_at: base.owner_seen_at,
    created_at: base.created_at,
    updated_at: base.updated_at,
    comment_count: base.comment_count,
    unread_comment_count: base.unread_comment_count,
    open_comment_count: base.open_comment_count,
    resolved_comment_count: base.resolved_comment_count,
    asset_count: base.asset_count,
    markdown: readText(raw, 'markdown')
  };
}

function parseReviewAssetInfo(raw: Record<string, Object>): ReviewAssetInfo {
  return {
    id: readTrimmed(raw, 'id'),
    snapshot_id: readTrimmed(raw, 'snapshot_id'),
    original_ref: readText(raw, 'original_ref'),
    filename: readText(raw, 'filename'),
    mime_type: readTrimmed(raw, 'mime_type'),
    size_bytes: Math.max(0, readInt(raw, 'size_bytes')),
    created_at: readTrimmed(raw, 'created_at')
  };
}

export function parseReviewExternalComment(raw: Record<string, Object>): ReviewExternalComment {
  return {
    id: readTrimmed(raw, 'id'),
    parent_id: readTrimmed(raw, 'parent_id'),
    section_key: readTrimmed(raw, 'section_key'),
    section_label: readTrimmed(raw, 'section_label'),
    author_name: readTrimmed(raw, 'author_name'),
    author_role: normalizeAuthorRole(readText(raw, 'author_role')),
    visibility: normalizeVisibility(readText(raw, 'visibility')),
    body: readText(raw, 'body'),
    quote_text: readText(raw, 'quote_text'),
    quote_prefix: readText(raw, 'quote_prefix'),
    quote_suffix: readText(raw, 'quote_suffix'),
    quote_start: Math.max(0, readInt(raw, 'quote_start')),
    quote_end: Math.max(0, readInt(raw, 'quote_end')),
    invite_id: readTrimmed(raw, 'invite_id'),
    invite_label: readTrimmed(raw, 'invite_label'),
    resolution_status: normalizeResolutionStatus(readText(raw, 'resolution_status')),
    resolution_note: readText(raw, 'resolution_note'),
    resolved_by: readTrimmed(raw, 'resolved_by'),
    resolved_at: readTrimmed(raw, 'resolved_at'),
    resolved_in_snapshot_id: readTrimmed(raw, 'resolved_in_snapshot_id'),
    created_at: readTrimmed(raw, 'created_at'),
    updated_at: readTrimmed(raw, 'updated_at')
  };
}

export function parseReviewCommentEvent(raw: Record<string, Object>): ReviewCommentEvent {
  return {
    id: readTrimmed(raw, 'id'),
    snapshot_id: readTrimmed(raw, 'snapshot_id'),
    comment_id: readTrimmed(raw, 'comment_id'),
    actor_role: readTrimmed(raw, 'actor_role'),
    actor_name: readTrimmed(raw, 'actor_name'),
    event_kind: readTrimmed(raw, 'event_kind'),
    from_status: readTrimmed(raw, 'from_status'),
    to_status: readTrimmed(raw, 'to_status'),
    note: readText(raw, 'note'),
    ref_snapshot_id: readTrimmed(raw, 'ref_snapshot_id'),
    ref_session_id: readTrimmed(raw, 'ref_session_id'),
    created_at: readTrimmed(raw, 'created_at')
  };
}

export function parseReviewInviteSummary(raw: Record<string, Object>): ReviewInviteSummary {
  return {
    id: readTrimmed(raw, 'id'),
    snapshot_id: readTrimmed(raw, 'snapshot_id'),
    reviewer_label: readTrimmed(raw, 'reviewer_label'),
    bypass_passcode: readBool(raw, 'bypass_passcode'),
    signed_token: readTrimmed(raw, 'signed_token'),
    status: normalizeInviteStatus(readText(raw, 'status')),
    expires_at: readTrimmed(raw, 'expires_at'),
    revoked_at: readTrimmed(raw, 'revoked_at'),
    last_used_at: readTrimmed(raw, 'last_used_at'),
    created_at: readTrimmed(raw, 'created_at')
  };
}

export function parseReviewListResponse(raw: Record<string, Object>): ReviewSnapshotSummary[] {
  const out: ReviewSnapshotSummary[] = [];
  for (const row of asArray(raw['reviews'])) {
    const rec = asRecord(row);
    if (readTrimmed(rec, 'id')) out.push(parseReviewSnapshotSummary(rec));
  }
  return out;
}

export function parseReviewDetailResponse(raw: Record<string, Object>): ReviewDetailBundle {
  const review = parseReviewSnapshotDetail(asRecord(raw['review']));
  const assets: ReviewAssetInfo[] = [];
  for (const row of asArray(raw['assets'])) {
    const item = parseReviewAssetInfo(asRecord(row));
    if (item.id || item.filename) assets.push(item);
  }
  const comments: ReviewExternalComment[] = [];
  for (const row of asArray(raw['comments'])) {
    const item = parseReviewExternalComment(asRecord(row));
    if (item.id) comments.push(item);
  }
  const events: ReviewCommentEvent[] = [];
  for (const row of asArray(raw['events'])) {
    const item = parseReviewCommentEvent(asRecord(row));
    if (item.id || item.event_kind) events.push(item);
  }
  const invites: ReviewInviteSummary[] = [];
  for (const row of asArray(raw['invites'])) {
    const item = parseReviewInviteSummary(asRecord(row));
    if (item.id) invites.push(item);
  }
  const rawTitles = asRecord(raw['section_titles']);
  const sectionTitles: Record<string, string> = {};
  for (const key of Object.keys(rawTitles)) {
    const val = rawTitles[key];
    if (typeof val === 'string' && val.trim()) sectionTitles[key] = val.trim();
  }
  return {
    review,
    assets,
    comments,
    events,
    invites,
    section_titles: sectionTitles
  };
}

export function parseReviewCreateResponse(raw: Record<string, Object>): ReviewCreateResult {
  return {
    review: parseReviewSnapshotDetail(asRecord(raw['review'])),
    public_url: readTrimmed(raw, 'public_url') || readTrimmed(raw, 'url')
  };
}

export function parseReviewDigestResponse(raw: Record<string, Object>): ReviewDigestResult {
  return {
    digested_count: Math.max(0, readInt(raw, 'digested_count')),
    total_comments: Math.max(0, readInt(raw, 'total_comments')),
    summary: readText(raw, 'summary'),
    notified: readBool(raw, 'notified')
  };
}

export function utf8ByteLength(text: string): number {
  let count = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        count += 4;
        i++;
        continue;
      }
    }
    if (code < 0x80) count += 1;
    else if (code < 0x800) count += 2;
    else count += 3;
  }
  return count;
}

export function encodeUtf8ToBytes(text: string): Uint8Array {
  const out: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let cp = text.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
        i++;
      }
    }
    if (cp >= 0xd800 && cp <= 0xdfff) {
      cp = 0xfffd;
    }
    if (cp < 0x80) {
      out.push(cp);
    } else if (cp < 0x800) {
      out.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f));
    } else if (cp < 0x10000) {
      out.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
    } else {
      out.push(
        0xf0 | (cp >> 18),
        0x80 | ((cp >> 12) & 0x3f),
        0x80 | ((cp >> 6) & 0x3f),
        0x80 | (cp & 0x3f)
      );
    }
  }
  return new Uint8Array(out);
}

/** Hub requires empty passcode (disabled) OR non-blank 4..128 UTF-8 bytes. */
export function validateReviewPasscode(passcode: string): boolean {
  if (passcode.length === 0) return true;
  if (!passcode.trim()) return false;
  const bytes = utf8ByteLength(passcode);
  return bytes >= MIN_REVIEW_PASSCODE_BYTES && bytes <= MAX_REVIEW_PASSCODE_BYTES;
}

/** Enforces Hub `validateDisplayName`: trimmed, zero control chars, max 40 code points. */
export function sanitizeReviewDisplayName(raw: string): string {
  const clean = Array.from((raw || '').trim())
    .filter((ch: string) => {
      const cp = ch.codePointAt(0) || 0;
      return cp >= 0x20 && cp !== 0x7f;
    })
    .slice(0, 40)
    .join('')
    .trim();
  return clean;
}

export function canSubmitReviewCreate(opts: {
  readonly title: string;
  readonly markdown: string;
  readonly passcode: string;
  readonly confirmed: boolean;
}): boolean {
  return opts.confirmed &&
    opts.title.trim().length > 0 &&
    opts.markdown.trim().length > 0 &&
    validateReviewPasscode(opts.passcode);
}

export function buildReviewCreatePayload(opts: {
  readonly title: string;
  readonly markdown: string;
  readonly source_machine?: string;
  readonly source_session?: string;
  readonly source_item_id?: string;
  readonly supersedes_snapshot_id?: string;
  readonly passcode?: string;
  readonly expires_in_hours?: number;
  readonly confirmed: boolean;
  readonly assets?: readonly ReviewShareCreateAsset[];
}): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['title'] = opts.title.trim();
  payload['markdown'] = opts.markdown;
  payload['confirmed'] = opts.confirmed;
  if (opts.source_machine && opts.source_machine.trim()) payload['source_machine'] = opts.source_machine.trim();
  if (opts.source_session && opts.source_session.trim()) payload['source_session'] = opts.source_session.trim();
  if (opts.source_item_id && opts.source_item_id.trim()) payload['source_item_id'] = opts.source_item_id.trim();
  if (opts.supersedes_snapshot_id && opts.supersedes_snapshot_id.trim()) {
    payload['supersedes_snapshot_id'] = opts.supersedes_snapshot_id.trim();
  }
  if (opts.passcode && opts.passcode.trim()) payload['passcode'] = opts.passcode;
  if (opts.expires_in_hours !== undefined && opts.expires_in_hours > 0) {
    payload['expires_in_hours'] = Math.min(8760, Math.floor(opts.expires_in_hours));
  }
  if (opts.assets && opts.assets.length > 0) {
    const assetRows: Object[] = [];
    for (const asset of opts.assets.slice(0, MAX_REVIEW_ASSETS)) {
      const row: Record<string, Object> = {};
      row['original_ref'] = asset.original_ref;
      row['filename'] = asset.filename;
      row['mime_type'] = asset.mime_type;
      row['data_base64'] = asset.data_base64;
      assetRows.push(row as Object);
    }
    payload['assets'] = assetRows;
  } else {
    payload['assets'] = [];
  }
  return payload;
}

export function buildReviewPatchPayload(opts: {
  readonly title?: string;
  readonly locked?: boolean;
  readonly passcode?: string;
  readonly clear_passcode?: boolean;
  readonly expires_in_hours?: number;
  readonly clear_expiry?: boolean;
}): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (opts.title !== undefined && opts.title.trim()) payload['title'] = opts.title.trim();
  if (opts.locked !== undefined) payload['locked'] = opts.locked;
  if (opts.clear_passcode) payload['clear_passcode'] = true;
  else if (opts.passcode !== undefined && opts.passcode.trim()) payload['passcode'] = opts.passcode;
  if (opts.clear_expiry) payload['clear_expiry'] = true;
  else if (opts.expires_in_hours !== undefined && opts.expires_in_hours > 0) {
    payload['expires_in_hours'] = Math.min(8760, Math.floor(opts.expires_in_hours));
  }
  return payload;
}

export function buildReviewReplyPayload(opts: {
  readonly parent_id?: string;
  readonly section_key?: string;
  readonly body: string;
  readonly author_name?: string;
  readonly visibility?: ReviewCommentVisibility;
}): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['body'] = opts.body.trim();
  if (opts.parent_id && opts.parent_id.trim()) payload['parent_id'] = opts.parent_id.trim();
  if (opts.section_key && opts.section_key.trim()) payload['section_key'] = opts.section_key.trim();
  const safeName = opts.author_name ? sanitizeReviewDisplayName(opts.author_name) : '';
  if (safeName) payload['author_name'] = safeName;
  payload['visibility'] = opts.visibility || 'public';
  return payload;
}

export function buildReviewResolutionPayload(opts: {
  readonly resolution_status?: ReviewCommentResolutionStatus;
  readonly resolution_note?: string;
  readonly resolved_in_snapshot_id?: string;
  readonly actor_name?: string;
}): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (opts.resolution_status) payload['resolution_status'] = opts.resolution_status;
  if (opts.resolution_note !== undefined) payload['resolution_note'] = opts.resolution_note.trim();
  if (opts.resolved_in_snapshot_id && opts.resolved_in_snapshot_id.trim()) {
    payload['resolved_in_snapshot_id'] = opts.resolved_in_snapshot_id.trim();
  }
  const safeActor = opts.actor_name ? sanitizeReviewDisplayName(opts.actor_name) : '';
  if (safeActor) payload['actor_name'] = safeActor;
  return payload;
}

export function buildReviewInviteCreatePayload(opts: {
  readonly reviewer_label: string;
  readonly bypass_passcode: boolean;
  readonly expires_in_hours?: number;
}): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['reviewer_label'] = opts.reviewer_label.trim();
  payload['bypass_passcode'] = opts.bypass_passcode;
  if (opts.expires_in_hours !== undefined && opts.expires_in_hours > 0) {
    payload['expires_in_hours'] = Math.min(8760, Math.floor(opts.expires_in_hours));
  }
  return payload;
}

export function isSafeExternalReviewUrl(url: string): boolean {
  const clean = (url || '').trim();
  if (!clean) return false;
  for (let i = 0; i < clean.length; i++) {
    const code = clean.charCodeAt(i);
    if (code <= 0x20 || code === 0x7f || code === 0x22 || code === 0x27 || code === 0x3c || code === 0x3e) {
      return false;
    }
  }
  const lower = clean.toLowerCase();
  let prefixLen = 0;
  if (lower.startsWith('https://')) prefixLen = 8;
  else if (lower.startsWith('http://')) prefixLen = 7;
  else return false;
  const afterScheme = clean.slice(prefixLen);
  if (!afterScheme) return false;
  let authEnd = afterScheme.length;
  for (let i = 0; i < afterScheme.length; i++) {
    const ch = afterScheme.charAt(i);
    if (ch === '/' || ch === '?' || ch === '#') {
      authEnd = i;
      break;
    }
  }
  const authority = afterScheme.slice(0, authEnd);
  if (!authority || authority.includes('@') || authority.includes('\\')) return false;
  if (authority.startsWith('[')) {
    const closeIdx = authority.indexOf(']');
    if (closeIdx <= 1) return false;
    const inner = authority.slice(1, closeIdx);
    if (!inner.includes(':') || !/^[0-9a-fA-F:.]+$/.test(inner)) return false;
    const tail = authority.slice(closeIdx + 1);
    if (tail) {
      if (!/^:\d{1,5}$/.test(tail)) return false;
      const port = Number(tail.slice(1));
      if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
    }
    return true;
  }
  if (authority.includes('[') || authority.includes(']')) return false;
  const firstColon = authority.indexOf(':');
  let host = authority;
  if (firstColon >= 0) {
    if (authority.indexOf(':', firstColon + 1) >= 0) return false;
    const portStr = authority.slice(firstColon + 1);
    if (!/^\d{1,5}$/.test(portStr)) return false;
    const port = Number(portStr);
    if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
    host = authority.slice(0, firstColon);
  }
  if (!host || host.startsWith('.') || host.endsWith('.') || host.includes('..') || host.includes('%')) {
    return false;
  }
  return /^[A-Za-z0-9.-]+$/.test(host);
}

/** Extracts `/r/<token>` path cleanly from a hub-returned relative path or full URL. */
export function extractReviewTokenPath(rawUrl: string): string {
  const clean = (rawUrl || '').trim();
  if (!clean) return '';
  const match = clean.match(/(\/r\/[A-Za-z0-9._~-]+)/);
  return match ? match[1] : '';
}

export function resolveReviewPublicUrl(baseUrl: string, rawUrl: string): string {
  const raw = (rawUrl || '').trim();
  if (!raw) return '';
  if (isSafeExternalReviewUrl(raw)) return raw;
  const tokenPath = extractReviewTokenPath(raw);
  const path = tokenPath || (raw.startsWith('/') ? raw : '');
  const base = (baseUrl || '').trim().replace(/\/+$/, '');
  if (!path) return '';
  if (!base || !/^https?:\/\//i.test(base)) return path;
  return base + path;
}

export function buildReviewInviteUrl(baseShareUrl: string, signedToken: string): string {
  const token = (signedToken || '').trim();
  if (!token) return '';
  const base = (baseShareUrl || '').trim();
  const encoded = 'inv=' + encodeURIComponent(token);
  if (!base) return '?' + encoded;
  const noHash = base.split('#')[0];
  const queryIdx = noHash.indexOf('?');
  if (queryIdx < 0) return noHash + '?' + encoded;
  const pathPart = noHash.slice(0, queryIdx);
  const existingParams = noHash.slice(queryIdx + 1).split('&').filter((part: string) => {
    const clean = part.trim();
    return clean.length > 0 && !clean.startsWith('inv=');
  });
  existingParams.push(encoded);
  return pathPart + '?' + existingParams.join('&');
}

export function defaultReviewTitle(sourcePath: string = '', fallbackTitle: string = ''): string {
  const path = (sourcePath || '').trim().replace(/\\/g, '/');
  if (path) {
    const parts = path.split('/').filter((segment: string) => segment.length > 0);
    const leaf = parts.length > 0 ? parts[parts.length - 1] : '';
    const cleaned = leaf.replace(/\.[^.]+$/, '');
    if (cleaned) return cleaned;
  }
  const fb = (fallbackTitle || '').trim();
  return fb || 'Document Review';
}

function normalizePosixPath(pathValue: string): string {
  const parts: string[] = [];
  for (const segment of pathValue.split('/')) {
    if (!segment || segment === '.') continue;
    if (segment === '..') {
      if (parts.length > 0 && parts[parts.length - 1] !== '..') parts.pop();
      else parts.push('..');
    } else {
      parts.push(segment);
    }
  }
  return (pathValue.startsWith('/') ? '/' : '') + parts.join('/');
}

function isRemoteOrSpecialRef(ref: string): boolean {
  const trimmed = ref.trim();
  if (!trimmed || trimmed.startsWith('#') || trimmed.startsWith('//')) return true;
  return /^(https?|data|blob|mailto|tel|javascript|file):/i.test(trimmed);
}

function mimeFromImageExtension(filename: string): string {
  const clean = (filename || '').trim().split(/[?#]/)[0].toLowerCase();
  if (clean.endsWith('.png')) return 'image/png';
  if (clean.endsWith('.jpg') || clean.endsWith('.jpeg')) return 'image/jpeg';
  if (clean.endsWith('.gif')) return 'image/gif';
  if (clean.endsWith('.webp')) return 'image/webp';
  if (clean.endsWith('.svg')) return 'image/svg+xml';
  return '';
}

/** Validates MIME against Hub's `validateAndSanitizeReviewAsset` allowlist; returns `''` if unsupported. */
export function resolveAllowedReviewAssetMime(headerContentType: string, filename: string): string {
  const ct = (headerContentType || '').split(';')[0].trim().toLowerCase();
  if (ALLOWED_IMAGE_MIMES.includes(ct)) return ct;
  return mimeFromImageExtension(filename);
}

/**
 * Extracts local image refs from Markdown outside fenced and inline code spans:
 * - Markdown images (`![alt](ref)`)
 * - Markdown links targeting allowed image extensions (`[label](ref.svg)`)
 * - Inline HTML `<img src="...">`
 */
export function extractLocalReviewAssetRefs(markdown: string): string[] {
  const refs: string[] = [];
  const seen = new Set<string>();
  const addRef = (raw: string, requireImageExt: boolean): void => {
    const cleaned = (raw || '').trim();
    if (!cleaned || isRemoteOrSpecialRef(cleaned) || seen.has(cleaned)) return;
    if (requireImageExt && !mimeFromImageExtension(cleaned)) return;
    seen.add(cleaned);
    refs.push(cleaned);
  };

  let fence: string | null = null;
  for (const line of (markdown || '').split(/\r?\n/)) {
    const trimmed = line.trim();
    const fenceMatch = /^(`{3,}|~{3,})/.exec(trimmed);
    const open = fenceMatch ? fenceMatch[1] : '';
    if (fence) {
      if (open && open[0] === fence[0] && open.length >= fence.length && trimmed.slice(open.length).trim() === '') {
        fence = null;
      }
      continue;
    }
    if (open && !(open[0] === '`' && trimmed.slice(open.length).includes('`'))) {
      fence = open;
      continue;
    }
    const noCode = line.replace(/`[^`]*`/g, '');
    const mdRe = /(!?)\[[^\]]*\]\(\s*(?:<([^>\n]+)>|([^\s)]+))(?:\s+["'][^"'\n]*["'])?\s*\)/g;
    let m: RegExpExecArray | null = mdRe.exec(noCode);
    while (m !== null) {
      const isImg = m[1] === '!';
      const rawRef = (m[2] || m[3] || '').trim();
      addRef(rawRef, !isImg);
      m = mdRe.exec(noCode);
    }
    const imgRe = /<img\b[^>]*\bsrc\s*=\s*(?:"([^"]*)"|'([^']*)')/gi;
    let im: RegExpExecArray | null = imgRe.exec(noCode);
    while (im !== null) {
      addRef(im[1] || im[2] || '', false);
      im = imgRe.exec(noCode);
    }
  }
  return refs;
}

export function resolveLocalReviewAssetPath(docPath: string, ref: string, cwd: string = ''): string {
  const cleanRef = (ref || '').trim().split(/[?#]/)[0];
  if (!cleanRef) return '';
  if (cleanRef.startsWith('/')) return normalizePosixPath(cleanRef);
  const cleanDoc = (docPath || '').trim().replace(/\\/g, '/');
  const slash = cleanDoc.lastIndexOf('/');
  const baseDir = slash >= 0 ? cleanDoc.slice(0, slash) : (cwd || '').trim().replace(/\\/g, '/');
  if (!baseDir) return '';
  return normalizePosixPath(baseDir + '/' + cleanRef);
}

export function encodeBytesToBase64(bytes: Uint8Array): string {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  let out = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const b0 = bytes[i];
    const has1 = i + 1 < bytes.length;
    const has2 = i + 2 < bytes.length;
    const b1 = has1 ? bytes[i + 1] : 0;
    const b2 = has2 ? bytes[i + 2] : 0;
    const triplet = (b0 << 16) | (b1 << 8) | b2;
    out += alphabet[(triplet >> 18) & 0x3f];
    out += alphabet[(triplet >> 12) & 0x3f];
    out += has1 ? alphabet[(triplet >> 6) & 0x3f] : '=';
    out += has2 ? alphabet[triplet & 0x3f] : '=';
  }
  return out;
}

/**
 * Rewrites local image references in owner preview Markdown outside fenced and inline code spans,
 * using function-based replacement so `$` characters in filenames cannot corrupt replacement strings.
 */
export function rewriteReviewMarkdownAssets(markdown: string, assets: readonly ReviewAssetInfo[]): string {
  if (!markdown || !assets || assets.length === 0) return markdown;
  const byRef = new Map<string, string>();
  for (const a of assets) {
    if (a.original_ref && a.filename) byRef.set(a.original_ref, a.filename);
  }
  if (byRef.size === 0) return markdown;

  const lines = markdown.split(/\r?\n/);
  let fence: string | null = null;
  const rewritten = lines.map((line: string): string => {
    const trimmed = line.trim();
    const fenceMatch = /^(`{3,}|~{3,})/.exec(trimmed);
    const open = fenceMatch ? fenceMatch[1] : '';
    if (fence) {
      if (open && open[0] === fence[0] && open.length >= fence.length && trimmed.slice(open.length).trim() === '') {
        fence = null;
      }
      return line;
    }
    if (open && !(open[0] === '`' && trimmed.slice(open.length).includes('`'))) {
      fence = open;
      return line;
    }
    return line
      .split(/(`[^`]*`)/g)
      .map((seg: string, idx: number): string => {
        if (idx % 2 === 1) return seg;
        const afterMd = seg.replace(
          /(!?\[[^\]]*\]\()\s*(?:<([^>\n]+)>|([^\s)]+))(\s+["'][^"'\n]*["'])?(\s*\))/g,
          (
            full: string,
            head: string,
            angRef: string | undefined,
            plainRef: string | undefined,
            title: string | undefined,
            tail: string
          ): string => {
            const rawRef = (angRef || plainRef || '').trim();
            if (!rawRef || isRemoteOrSpecialRef(rawRef)) return full;
            const mapped = byRef.get(rawRef);
            if (!mapped) return full;
            return head + mapped + (title || '') + tail;
          }
        );
        return afterMd.replace(
          /(<img\b[^>]*\bsrc\s*=\s*)(?:"([^"]*)"|'([^']*)')/gi,
          (full: string, prefix: string, dqRef: string | undefined, sqRef: string | undefined): string => {
            const quote = dqRef !== undefined ? '"' : "'";
            const rawRef = (dqRef !== undefined ? dqRef : (sqRef || '')).trim();
            if (!rawRef || isRemoteOrSpecialRef(rawRef)) return full;
            const mapped = byRef.get(rawRef);
            if (!mapped) return full;
            return prefix + quote + mapped + quote;
          }
        );
      })
      .join('');
  });
  return rewritten.join('\n');
}

/** Matches upstream `sumUnreadReviewComments` in `review-unread.ts`: excludes revoked & expired snapshots. */
export function sumUnreadReviewComments(reviews: readonly ReviewSnapshotSummary[]): number {
  let total = 0;
  for (const r of reviews) {
    if (r.status === 'revoked' || r.status === 'expired') continue;
    total += Math.max(0, r.unread_comment_count);
  }
  return total;
}

export function matchReviewSnapshotForFile(
  reviews: readonly ReviewSnapshotSummary[],
  sourceItemId: string,
  sourceMachine: string = '',
  sourceSession: string = ''
): ReviewSnapshotSummary | undefined {
  const targetPath = sourceItemId.trim();
  if (!targetPath) return undefined;
  const candidates = reviews.filter((r: ReviewSnapshotSummary) =>
    r.source_item_id === targetPath && r.status !== 'revoked' && r.status !== 'expired'
  );
  if (candidates.length === 0) return undefined;
  const sorted = candidates.slice().sort((a: ReviewSnapshotSummary, b: ReviewSnapshotSummary) => {
    const score = (r: ReviewSnapshotSummary): number => {
      let s = 0;
      if (sourceMachine && r.source_machine === sourceMachine) s += 2;
      if (sourceSession && r.source_session === sourceSession) s += 1;
      return s;
    };
    const diff = score(b) - score(a);
    if (diff !== 0) return diff;
    return parseTimeMsOrZero(b.updated_at || b.created_at) - parseTimeMsOrZero(a.updated_at || a.created_at);
  });
  return sorted[0];
}

function parseTimeMsOrZero(raw: string): number {
  const ms = parseTimeMs(raw);
  return Number.isFinite(ms) ? ms : 0;
}

export function filterReviewSnapshots(
  reviews: readonly ReviewSnapshotSummary[],
  filter: ReviewListFilter,
  query: string
): ReviewSnapshotSummary[] {
  const q = (query || '').trim().toLowerCase();
  const filtered = reviews.filter((r: ReviewSnapshotSummary) => {
    if (filter === 'archived') {
      if (r.status !== 'revoked' && r.status !== 'expired') return false;
    } else {
      if (r.status === 'revoked' || r.status === 'expired') return false;
      if (filter === 'open' && r.open_comment_count <= 0) return false;
      if (filter === 'unread' && r.unread_comment_count <= 0) return false;
    }
    if (!q) return true;
    return r.title.toLowerCase().includes(q) ||
      r.source_item_id.toLowerCase().includes(q) ||
      r.source_machine.toLowerCase().includes(q) ||
      r.token_preview.toLowerCase().includes(q);
  });
  return filtered.slice().sort((a: ReviewSnapshotSummary, b: ReviewSnapshotSummary) => {
    return parseTimeMsOrZero(b.updated_at || b.created_at) - parseTimeMsOrZero(a.updated_at || a.created_at);
  });
}

export function buildReviewThreadGroups(comments: readonly ReviewExternalComment[]): ReviewThreadGroup[] {
  const roots: ReviewExternalComment[] = [];
  const byId = new Map<string, ReviewExternalComment>();
  const repliesByParent = new Map<string, ReviewExternalComment[]>();
  for (const c of comments) byId.set(c.id, c);

  const rootIdOf = new Map<string, string>();
  for (const c of comments) {
    const visited = new Set<string>([c.id]);
    let cur: ReviewExternalComment = c;
    let rootId = c.id;
    while (true) {
      const pid = cur.parent_id.trim();
      if (!pid || !byId.has(pid)) {
        rootId = cur.id;
        break;
      }
      if (visited.has(pid)) {
        let anchor = cur.id;
        let walk = byId.get(pid);
        while (walk && walk.id !== cur.id) {
          if (walk.id < anchor) anchor = walk.id;
          walk = byId.get(walk.parent_id.trim());
        }
        rootId = anchor;
        break;
      }
      visited.add(pid);
      const next = byId.get(pid);
      if (!next) {
        rootId = cur.id;
        break;
      }
      cur = next;
    }
    rootIdOf.set(c.id, rootId);
  }

  for (const c of comments) {
    const rootId = rootIdOf.get(c.id) || c.id;
    if (rootId === c.id) {
      roots.push(c);
    } else {
      const bucket = repliesByParent.get(rootId);
      if (bucket) bucket.push(c);
      else repliesByParent.set(rootId, [c]);
    }
  }

  roots.sort((a: ReviewExternalComment, b: ReviewExternalComment) => {
    return parseTimeMsOrZero(b.created_at) - parseTimeMsOrZero(a.created_at);
  });

  return roots.map((root: ReviewExternalComment): ReviewThreadGroup => {
    const replies = (repliesByParent.get(root.id) || []).slice().sort((a: ReviewExternalComment, b: ReviewExternalComment) => {
      return parseTimeMsOrZero(a.created_at) - parseTimeMsOrZero(b.created_at);
    });
    return {
      root,
      replies,
      resolvedStatus: normalizeResolutionStatus(root.resolution_status)
    };
  });
}

export function filterReviewThreadGroups(
  groups: readonly ReviewThreadGroup[],
  tab: 'open' | 'all' | 'resolved',
  sectionFilter: string
): ReviewThreadGroup[] {
  const cleanSection = (sectionFilter || '').trim();
  return groups.filter((g: ReviewThreadGroup) => {
    if (cleanSection && g.root.section_key !== cleanSection) return false;
    if (tab === 'open') return g.resolvedStatus === 'open' || g.resolvedStatus === 'in_progress';
    if (tab === 'resolved') return g.resolvedStatus === 'resolved' || g.resolvedStatus === 'wontfix';
    return true;
  });
}

export function isResolvedStatus(status: ReviewCommentResolutionStatus): boolean {
  return status === 'resolved' || status === 'wontfix';
}

export function nextToggleResolutionStatus(current: ReviewCommentResolutionStatus): ReviewCommentResolutionStatus {
  return isResolvedStatus(current) ? 'open' : 'resolved';
}

export function replaceSummaryInList(
  list: readonly ReviewSnapshotSummary[],
  review: ReviewSnapshotSummary
): ReviewSnapshotSummary[] {
  // A detail is structurally a summary, but retaining it here would pin its Markdown after close.
  const summary = cloneSummaryWithCounts(review, review.open_comment_count, review.resolved_comment_count);
  let replaced = false;
  const next = list.map((item: ReviewSnapshotSummary): ReviewSnapshotSummary => {
    if (item.id === summary.id) {
      replaced = true;
      return reconcileReviewSummary(item, summary);
    }
    return item;
  });
  return replaced ? next : [summary].concat(next);
}

/** Matches Hub SQL (`review_snapshots.go`): counts only root (`parent_id === ''`) reviewer comments. */
export function countThreadStatuses(comments: readonly ReviewExternalComment[]): { open: number; resolved: number } {
  let open = 0;
  let resolved = 0;
  for (const c of comments) {
    if (c.parent_id.trim() || c.author_role !== 'reviewer') continue;
    const status = normalizeResolutionStatus(c.resolution_status);
    if (isResolvedStatus(status)) resolved++;
    else open++;
  }
  return { open, resolved };
}

function cloneSummaryWithCounts(
  base: ReviewSnapshotSummary,
  open: number,
  resolved: number
): ReviewSnapshotSummary {
  return {
    id: base.id,
    token_preview: base.token_preview,
    title: base.title,
    source_machine: base.source_machine,
    source_session: base.source_session,
    source_item_id: base.source_item_id,
    supersedes_snapshot_id: base.supersedes_snapshot_id,
    has_passcode: base.has_passcode,
    locked: base.locked,
    status: base.status,
    expires_at: base.expires_at,
    revoked_at: base.revoked_at,
    owner_seen_at: base.owner_seen_at,
    created_at: base.created_at,
    updated_at: base.updated_at,
    comment_count: base.comment_count,
    unread_comment_count: base.unread_comment_count,
    open_comment_count: open,
    resolved_comment_count: resolved,
    asset_count: base.asset_count
  };
}

function cloneDetailWithCounts(
  base: ReviewSnapshotDetail,
  open: number,
  resolved: number
): ReviewSnapshotDetail {
  return {
    id: base.id,
    token_preview: base.token_preview,
    title: base.title,
    source_machine: base.source_machine,
    source_session: base.source_session,
    source_item_id: base.source_item_id,
    supersedes_snapshot_id: base.supersedes_snapshot_id,
    has_passcode: base.has_passcode,
    locked: base.locked,
    status: base.status,
    expires_at: base.expires_at,
    revoked_at: base.revoked_at,
    owner_seen_at: base.owner_seen_at,
    created_at: base.created_at,
    updated_at: base.updated_at,
    comment_count: base.comment_count,
    unread_comment_count: base.unread_comment_count,
    open_comment_count: open,
    resolved_comment_count: resolved,
    asset_count: base.asset_count,
    markdown: base.markdown
  };
}

export function isReviewReceiptTime(stamp: string): boolean {
  const parts = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.\d{1,9})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(stamp);
  if (!parts || !isMeaningfulTime(stamp, undefined, true)) return false;
  // Date.parse normalizes February 30 and 24:00. Round-trip the local fields before applying the offset.
  const wall = new Date(parts[1] + 'Z');
  return Number.isFinite(wall.getTime()) && wall.toISOString().slice(0, 19) === parts[1];
}

// A comment resolution need not change the snapshot's updated_at. Compare the
// available server evidence, then use request ordering for otherwise tied observations.
export function compareReviewStamp(a: string, b: string): number {
  if (a === b) return 0;
  const left = Date.parse(a), right = Date.parse(b);
  if (!Number.isFinite(left)) return Number.isFinite(right) ? -1 : 0;
  if (!Number.isFinite(right)) return 1;
  if (left !== right) return left - right;
  const fraction = (stamp: string): string => (stamp.match(/\.(\d+)/)?.[1] || '').padEnd(9, '0');
  const x = fraction(a), y = fraction(b);
  return x < y ? -1 : x > y ? 1 : 0;
}

export function reconcileReviewSummary(current: ReviewSnapshotSummary, incoming: ReviewSnapshotSummary,
  preferCurrentOnTie: boolean = false): ReviewSnapshotSummary {
  // The Hub cannot reactivate a revoked share ID. Never combine fields from two observations.
  if (current.status !== incoming.status) {
    if (current.status === 'revoked') return current;
    if (incoming.status === 'revoked') return incoming;
  }
  const seen = compareReviewStamp(current.owner_seen_at, incoming.owner_seen_at);
  const metadata = compareReviewStamp(current.updated_at, incoming.updated_at);
  if (seen > 0 || metadata > 0 || current.comment_count > incoming.comment_count) return current;
  if (seen < 0 || metadata < 0 || current.comment_count < incoming.comment_count) return incoming;
  return preferCurrentOnTie ? current : incoming;
}

export function reconcileReviewListSeen(current: readonly ReviewSnapshotSummary[], incoming: ReviewSnapshotSummary[],
  atRequest: readonly ReviewSnapshotSummary[] = current): ReviewSnapshotSummary[] {
  const known = new Map<string, ReviewSnapshotSummary>();
  for (const row of current) known.set(row.id, row);
  // A detail read or mutation may have installed a row missing from this earlier list.
  const initial = new Map<string, ReviewSnapshotSummary>();
  for (const row of atRequest) initial.set(row.id, row);
  const result = incoming.map((row: ReviewSnapshotSummary): ReviewSnapshotSummary => {
    const previous = known.get(row.id);
    known.delete(row.id);
    return previous ? reconcileReviewSummary(previous, row, initial.get(row.id) !== previous) : row;
  });
  known.forEach((row: ReviewSnapshotSummary) => { if (initial.get(row.id) !== row) result.push(row); });
  return result;
}

export function applyOptimisticCommentResolution(
  bundle: ReviewDetailBundle,
  commentId: string,
  status: ReviewCommentResolutionStatus,
  note: string,
  resolvedBy?: string,
  resolvedAt?: string,
  resolvedInSnapshotId?: string
): ReviewDetailBundle {
  const updatedComments = bundle.comments.map((c: ReviewExternalComment): ReviewExternalComment => {
    if (c.id !== commentId) return c;
    return {
      id: c.id,
      parent_id: c.parent_id,
      section_key: c.section_key,
      section_label: c.section_label,
      author_name: c.author_name,
      author_role: c.author_role,
      visibility: c.visibility,
      body: c.body,
      quote_text: c.quote_text,
      quote_prefix: c.quote_prefix,
      quote_suffix: c.quote_suffix,
      quote_start: c.quote_start,
      quote_end: c.quote_end,
      invite_id: c.invite_id,
      invite_label: c.invite_label,
      resolution_status: status,
      resolution_note: note,
      resolved_by: resolvedBy !== undefined ? resolvedBy : c.resolved_by,
      resolved_at: resolvedAt !== undefined ? resolvedAt : c.resolved_at,
      resolved_in_snapshot_id: resolvedInSnapshotId !== undefined ? resolvedInSnapshotId : c.resolved_in_snapshot_id,
      created_at: c.created_at,
      updated_at: c.updated_at
    };
  });
  const counts = countThreadStatuses(updatedComments);
  return {
    review: cloneDetailWithCounts(bundle.review, counts.open, counts.resolved),
    assets: bundle.assets,
    comments: updatedComments,
    events: bundle.events,
    invites: bundle.invites,
    section_titles: bundle.section_titles
  };
}

/** Matches Hub `notify_api` / web `attention-signals-runtime.ts` (`review-digest-*` IDs & `/review-center/<id>` links). */
export function isReviewDigestNotification(type: string, payload: string): ReviewDigestSignal {
  const cleanType = (type || '').trim();
  if (cleanType === 'hello') return { shouldRefresh: true, snapshotId: '' };
  if (cleanType.startsWith('review_share') || cleanType.startsWith('review_comment')) {
    return { shouldRefresh: true, snapshotId: '' };
  }
  if (cleanType !== 'notify' || !payload) return { shouldRefresh: false, snapshotId: '' };
  try {
    const parsed = JSON.parse(payload) as Object;
    const rec = asRecord(parsed);
    const id = readTrimmed(rec, 'id');
    const link = readTrimmed(rec, 'link');
    const tag = readTrimmed(rec, 'tag');
    if (id.startsWith('review-digest-') || tag.startsWith('review-digest')) {
      const m = link.match(/\/review-center\/([A-Za-z0-9._-]+)/);
      return { shouldRefresh: true, snapshotId: m ? m[1] : '' };
    }
    const m = link.match(/\/review-center\/([A-Za-z0-9._-]+)/);
    if (m) return { shouldRefresh: true, snapshotId: m[1] };
  } catch (_) {}
  return { shouldRefresh: false, snapshotId: '' };
}

/**
 * Design System 5.8 Time Rule formatting for Review Center timestamps & comment timestamps:
 * - Drops `0001-01-01`, `1970-01-01`, `2001-01-01`, pre-2020 dates, and empty strings -> returns `''`.
 * - Past timestamps format via `formatCodeCommentTime` / `formatWhen`.
 * - Future expiry timestamps (`allowFuture = true`) use `formatWhenAhead` when in the future, else `formatWhen`.
 */
export function formatReviewTime(
  raw: string | undefined | null,
  nowMs: number = Date.now(),
  locale: string = interfaceIntlLocale(),
  allowFuture: boolean = false
): string {
  if (typeof raw !== 'string' || !raw.trim()) return '';
  const trimmed = raw.trim();
  const parsed = parseTimeMs(trimmed);
  if (!Number.isFinite(parsed)) return '';
  if (!isMeaningfulTime(parsed, nowMs, allowFuture)) return '';
  if (allowFuture && parsed > nowMs) {
    return formatWhenAhead(parsed, locale, nowMs);
  }
  if (allowFuture) return formatWhen(parsed, nowMs, locale);
  return formatCodeCommentTime(trimmed, nowMs, locale);
}

export function classifyReviewError(error: Object | undefined | null): string {
  if (!error) return 'review_share_error_generic';
  const rec = asRecord(error);
  const status = readInt(rec, 'status', 0);
  const code = readTrimmed(rec, 'code').toLowerCase();
  const message = error instanceof Error ? error.message.trim().toLowerCase() : '';
  if (status === 410 || code === 'revoked' || code === 'expired' || code === 'review_revoked' || code === 'review_expired') {
    return 'review_share_error_unavailable';
  }
  if (status === 423 || code === 'locked' || code === 'review_locked') {
    return 'review_share_error_locked';
  }
  if (code === 'response_too_large' || message === 'response_too_large') return 'response_too_large';
  if (code === 'request_too_large' || code === 'asset_limit' || code === 'invalid_markdown' || code === 'invalid_asset' || message === 'request_too_large') {
    return 'review_share_error_too_large';
  }
  if (code === 'review_receipt_unknown' || rec['resultUnknown'] === true) return 'w44c_review_receipt_unknown';
  if (code === 'invalid_title') return 'review_share_title_required';
  if (status === 404 || status === 405 || status === 501) return 'review_share_error_not_found';
  if (status === 401 || status === 403 || code === 'permission_denied') return 'review_share_error_forbidden';
  if (code === 'invalid_passcode' || message === 'invalid_passcode') return 'review_share_passcode_hint';
  if (code === 'confirmation_required') return 'review_share_confirm_required';
  if (message === 'offline' || message === 'demo_unsupported' || code === 'demo_unsupported') return 'review_share_error_offline';
  return 'review_share_error_generic';
}

export function withBundleReview(bundle: ReviewDetailBundle, review: ReviewSnapshotSummary | ReviewSnapshotDetail): ReviewDetailBundle {
  const markdown = 'markdown' in review && typeof (review as ReviewSnapshotDetail).markdown === 'string'
    ? (review as ReviewSnapshotDetail).markdown
    : bundle.review.markdown;
  const merged: ReviewSnapshotDetail = {
    id: review.id,
    token_preview: review.token_preview,
    title: review.title,
    source_machine: review.source_machine,
    source_session: review.source_session,
    source_item_id: review.source_item_id,
    supersedes_snapshot_id: review.supersedes_snapshot_id,
    has_passcode: review.has_passcode,
    locked: review.locked,
    status: review.status,
    expires_at: review.expires_at,
    revoked_at: review.revoked_at,
    owner_seen_at: review.owner_seen_at,
    created_at: review.created_at,
    updated_at: review.updated_at,
    comment_count: review.comment_count,
    unread_comment_count: review.unread_comment_count,
    open_comment_count: review.open_comment_count,
    resolved_comment_count: review.resolved_comment_count,
    asset_count: review.asset_count,
    markdown
  };
  return {
    review: merged,
    assets: bundle.assets,
    comments: bundle.comments,
    events: bundle.events,
    invites: bundle.invites,
    section_titles: bundle.section_titles
  };
}

export function appendBundleComment(bundle: ReviewDetailBundle, comment: ReviewExternalComment): ReviewDetailBundle {
  const comments = bundle.comments.filter((c: ReviewExternalComment) => c.id !== comment.id).concat([comment]);
  const counts = countThreadStatuses(comments);
  const nextReview: ReviewSnapshotDetail = {
    id: bundle.review.id,
    token_preview: bundle.review.token_preview,
    title: bundle.review.title,
    source_machine: bundle.review.source_machine,
    source_session: bundle.review.source_session,
    source_item_id: bundle.review.source_item_id,
    supersedes_snapshot_id: bundle.review.supersedes_snapshot_id,
    has_passcode: bundle.review.has_passcode,
    locked: bundle.review.locked,
    status: bundle.review.status,
    expires_at: bundle.review.expires_at,
    revoked_at: bundle.review.revoked_at,
    owner_seen_at: bundle.review.owner_seen_at,
    created_at: bundle.review.created_at,
    updated_at: bundle.review.updated_at,
    comment_count: Math.max(bundle.review.comment_count + (comments.length > bundle.comments.length ? 1 : 0), comments.length),
    unread_comment_count: bundle.review.unread_comment_count,
    open_comment_count: counts.open,
    resolved_comment_count: counts.resolved,
    asset_count: bundle.review.asset_count,
    markdown: bundle.review.markdown
  };
  return {
    review: nextReview,
    assets: bundle.assets,
    comments,
    events: bundle.events,
    invites: bundle.invites,
    section_titles: bundle.section_titles
  };
}

export function reconcileBundleResolution(
  bundle: ReviewDetailBundle,
  comment: ReviewExternalComment,
  event?: ReviewCommentEvent
): ReviewDetailBundle {
  const updatedComments = bundle.comments.map((c: ReviewExternalComment): ReviewExternalComment =>
    c.id === comment.id ? comment : c
  );
  const counts = countThreadStatuses(updatedComments);
  let nextEvents = bundle.events;
  if (event && event.id) {
    // The owner GET returns (created_at ASC, id ASC). Insert only the confirmed event;
    // an already observed receipt must not jump to the start or disturb the other rows.
    const rows = bundle.events.filter((e: ReviewCommentEvent) => e.id !== event.id);
    const index = rows.findIndex((e: ReviewCommentEvent): boolean => {
      const order = compareReviewStamp(e.created_at, event.created_at);
      return order > 0 || (order === 0 && e.id > event.id);
    });
    rows.splice(index < 0 ? rows.length : index, 0, event);
    nextEvents = rows;
  }
  return {
    review: cloneDetailWithCounts(bundle.review, counts.open, counts.resolved),
    assets: bundle.assets,
    comments: updatedComments,
    events: nextEvents,
    invites: bundle.invites,
    section_titles: bundle.section_titles
  };
}

export function withBundleInvites(bundle: ReviewDetailBundle, invites: readonly ReviewInviteSummary[]): ReviewDetailBundle {
  return {
    review: bundle.review,
    assets: bundle.assets,
    comments: bundle.comments,
    events: bundle.events,
    invites,
    section_titles: bundle.section_titles
  };
}
