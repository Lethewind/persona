/**
 * Pure-TS sanitizer & draft merge helpers for SuperHub drag-and-drop (`@kit.ArkData` `unifiedDataChannel`).
 */

export const MAX_DROP_TEXT_CHARS: number = 16000;
export const MAX_DROP_URIS: number = 8;
export const MAX_DROP_URI_CHARS: number = 2048;

export interface RawDropRecord {
  kind: string;
  text?: string;
  uri?: string;
}

export interface SanitizedDropPayload {
  texts: string[];
  uris: string[];
  rejectedCount: number;
}

const ALLOWED_URI_SCHEMES: readonly string[] = ['file://', 'datashare://', 'dataability://'];
const ROOT_FORBIDDEN_SYSTEM_PATH_RE: RegExp =
  /^\/+(?:etc|proc|sys|dev|root|system|vendor)(?:\/|$)|^\/+data\/(?:local|system)(?:\/|$)/i;

function clipUtf16Boundary(value: string, maxUnits: number): string {
  const cap = Math.max(0, Math.floor(maxUnits));
  if (cap === 0 || !value) return '';
  if (value.length <= cap) return value;
  const lastCode = value.charCodeAt(cap - 1);
  if (lastCode >= 0xd800 && lastCode <= 0xdbff) {
    return value.slice(0, cap - 1);
  }
  return value.slice(0, cap);
}

export function sanitizeDropText(raw: string | undefined | null, limit: number = MAX_DROP_TEXT_CHARS): string {
  if (typeof raw !== 'string' || !raw) return '';
  const cap = Math.max(0, Math.floor(limit));
  let out = '';
  for (let i = 0; i < raw.length && out.length < cap; i++) {
    const ch = raw.charAt(i);
    const code = raw.charCodeAt(i);
    if (ch === '\r') {
      if (i + 1 < raw.length && raw.charAt(i + 1) === '\n') continue;
      out += '\n';
      continue;
    }
    if (code >= 0xd800 && code <= 0xdbff && i + 1 < raw.length) {
      const nextCode = raw.charCodeAt(i + 1);
      if (nextCode >= 0xdc00 && nextCode <= 0xdfff) {
        if (out.length + 2 > cap) break;
        out += ch + raw.charAt(i + 1);
        i++;
        continue;
      }
    }
    if (ch === '\n' || ch === '\t' || (code >= 0x20 && code !== 0x7f)) {
      out += ch;
    }
  }
  return out;
}

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return true;
  }
  return false;
}

function hasDotDotSegment(value: string): boolean {
  const normalized = value.replace(/\\/g, '/');
  const parts = normalized.split('/');
  for (const part of parts) {
    if (part === '..') return true;
  }
  return false;
}

function decodeNextPercentLayer(value: string): string {
  return value.replace(/(?:%[0-9a-fA-F]{2})+/g, (seq: string): string => {
    try {
      return decodeURIComponent(seq);
    } catch (_) {
      return seq.replace(/%[0-7][0-9a-fA-F]/g, (asciiHex: string): string => {
        return String.fromCharCode(parseInt(asciiHex.slice(1), 16));
      });
    }
  });
}

function decodeUriLayers(candidate: string): string | undefined {
  let current = candidate;
  for (let pass = 0; pass < 4; pass++) {
    if (hasControlChars(current) || hasDotDotSegment(current)) return undefined;
    let next = current;
    if (pass === 0) {
      try {
        next = decodeURIComponent(current);
      } catch (_) {
        return undefined;
      }
    } else {
      next = decodeNextPercentLayer(current);
    }
    if (next === current) return current;
    current = next;
  }
  if (hasControlChars(current) || hasDotDotSegment(current)) return undefined;
  return decodeNextPercentLayer(current) === current ? current : undefined;
}

function canonicalizeFileUriPath(rawPath: string): string {
  const segments = rawPath.split('/');
  const kept: string[] = [];
  for (let i = 0; i < segments.length; i++) {
    const seg = segments[i];
    if (!seg || seg === '.') continue;
    kept.push(seg);
  }
  return '/' + kept.join('/');
}

function hasTraversalSegment(candidate: string): boolean {
  if (/%2e%2e/i.test(candidate)) return true;
  return decodeUriLayers(candidate) === undefined;
}

function extractAuthorityPart(remainder: string): string {
  for (let i = 0; i < remainder.length; i++) {
    const ch = remainder.charAt(i);
    if (ch === '/' || ch === '?' || ch === '#') {
      return remainder.slice(0, i);
    }
  }
  return remainder;
}

export function isSafeDropUri(rawUri: string | undefined | null): boolean {
  if (typeof rawUri !== 'string') return false;
  const trimmed = rawUri.trim();
  if (!trimmed || trimmed.length > MAX_DROP_URI_CHARS) return false;
  for (let i = 0; i < trimmed.length; i++) {
    const code = trimmed.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f || code === 0x20) return false;
  }
  const lower = trimmed.toLowerCase();
  let matchedScheme = '';
  for (const scheme of ALLOWED_URI_SCHEMES) {
    if (lower.startsWith(scheme)) {
      matchedScheme = scheme;
      break;
    }
  }
  if (!matchedScheme) return false;
  const remainder = trimmed.slice(matchedScheme.length);
  if (!remainder) return false;
  if (extractAuthorityPart(remainder).includes('@')) return false;
  if (/%2e%2e/i.test(remainder)) return false;
  const decodedRemainder = decodeUriLayers(remainder);
  if (decodedRemainder === undefined) return false;
  if (decodedRemainder.includes('\\')) return false;
  if (extractAuthorityPart(decodedRemainder).includes('@')) return false;
  if (matchedScheme === 'file://') {
    const slashIdx = decodedRemainder.indexOf('/');
    const rawPathPart = slashIdx >= 0 ? decodedRemainder.slice(slashIdx).split(/[?#]/)[0] : '';
    if (rawPathPart) {
      const canonicalPath = canonicalizeFileUriPath(rawPathPart);
      if (ROOT_FORBIDDEN_SYSTEM_PATH_RE.test(canonicalPath)) return false;
    }
  }
  return true;
}

export function sanitizeDropRecords(records: readonly RawDropRecord[]): SanitizedDropPayload {
  const texts: string[] = [];
  const uris: string[] = [];
  const seenUris: Set<string> = new Set();
  let totalTextLen = 0;
  let rejectedCount = 0;

  for (const record of records) {
    if (!record || typeof record !== 'object') {
      rejectedCount++;
      continue;
    }
    const kind = (record.kind || '').trim().toLowerCase();
    if (record.uri !== undefined || kind === 'uri' || kind === 'image' || kind === 'file') {
      const candidate = (record.uri || '').trim();
      if (!isSafeDropUri(candidate)) {
        rejectedCount++;
        continue;
      }
      if (!seenUris.has(candidate)) {
        if (uris.length < MAX_DROP_URIS) {
          seenUris.add(candidate);
          uris.push(candidate);
        } else {
          rejectedCount++;
        }
      }
      continue;
    }
    if (record.text !== undefined || kind === 'text' || kind === 'plain_text') {
      const remaining = MAX_DROP_TEXT_CHARS - totalTextLen - (texts.length > 0 ? 1 : 0);
      if (remaining <= 0) {
        rejectedCount++;
        continue;
      }
      const cleaned = sanitizeDropText(record.text, remaining);
      if (cleaned.trim().length > 0) {
        texts.push(cleaned);
        totalTextLen += cleaned.length + (texts.length > 1 ? 1 : 0);
      } else {
        rejectedCount++;
      }
      continue;
    }
    rejectedCount++;
  }

  return {
    texts: texts,
    uris: uris,
    rejectedCount: rejectedCount
  };
}

export function mergeDroppedTextIntoDraft(
  currentDraft: string,
  droppedText: string,
  maxLength: number = 100000
): string {
  const cleanDrop = sanitizeDropText(droppedText, MAX_DROP_TEXT_CHARS).trim();
  if (!cleanDrop) return currentDraft;
  if (!currentDraft) {
    return clipUtf16Boundary(cleanDrop, maxLength);
  }
  const needsGap = !/\s$/.test(currentDraft);
  const separator = needsGap ? '\n' : '';
  const combined = currentDraft + separator + cleanDrop;
  return combined.length <= maxLength ? combined : clipUtf16Boundary(combined, maxLength);
}

export const CROSS_PANE_ENVELOPE_PREFIX: string = 'persona-dnd:v1:';
export const MAX_CROSS_PANE_BATCH: number = 8;
const MAX_CROSS_PANE_TITLE_CHARS: number = 240;
const MAX_CROSS_PANE_PREVIEW_CHARS: number = 600;
const MAX_CROSS_PANE_PATH_CHARS: number = 1024;

export type CrossPaneDropKind =
  | 'inbox_item'
  | 'todo_item'
  | 'code_file'
  | 'meeting_item'
  | 'agent_session'
  | 'swarm_worker';

export interface CrossPaneInboxPayload {
  readonly kind: 'inbox_item';
  readonly id: string;
  readonly title: string;
  readonly source?: string;
  readonly preview?: string;
  readonly manager?: string;
}

export interface CrossPaneTodoPayload {
  readonly kind: 'todo_item';
  readonly id: string;
  readonly title: string;
  readonly status?: string;
  readonly dueLabel?: string;
  readonly notes?: string;
  readonly manager?: string;
}

export interface CrossPaneCodeFilePayload {
  readonly kind: 'code_file';
  readonly path: string;
  readonly name: string;
  readonly directory?: boolean;
  readonly cwd?: string;
}

export interface CrossPaneMeetingPayload {
  readonly kind: 'meeting_item';
  readonly id: string;
  readonly title: string;
  readonly whenLabel?: string;
  readonly summary?: string;
  readonly manager?: string;
}

export interface CrossPaneAgentSessionPayload {
  readonly kind: 'agent_session';
  readonly machine: string;
  readonly session: string;
  readonly title: string;
  readonly status?: string;
  readonly manager?: string;
}

export interface CrossPaneSwarmWorkerPayload {
  readonly kind: 'swarm_worker';
  readonly machine: string;
  readonly session: string;
  readonly workerName: string;
  readonly role?: string;
  readonly state?: string;
}

export type CrossPaneDropPayload =
  | CrossPaneInboxPayload
  | CrossPaneTodoPayload
  | CrossPaneCodeFilePayload
  | CrossPaneMeetingPayload
  | CrossPaneAgentSessionPayload
  | CrossPaneSwarmWorkerPayload;

export type BoardDropColumn = 'todo' | 'in_progress' | 'done';

export interface BoardDropDecision {
  readonly action: 'move_todo' | 'promote_inbox_to_todo' | 'create_meeting_action' | 'attach_context' | 'noop';
  readonly targetColumn: BoardDropColumn;
  readonly label: string;
  readonly snippet: string;
}

export interface NormalizedComposerDrop {
  readonly structured: CrossPaneDropPayload[];
  readonly snippets: string[];
  readonly attachments: string[];
  readonly chipLabels: string[];
  readonly rejectedCount: number;
  readonly duplicateExistingCount: number;
}

export interface ComposerDropApplyResult {
  readonly nextDraft: string;
  readonly acceptedStructured: CrossPaneDropPayload[];
  readonly acceptedSnippets: string[];
  readonly acceptedPlainCount: number;
  readonly capacityRejectedCount: number;
  readonly duplicateStructuredCount: number;
}

function hasOwnKey(obj: Object, key: string): boolean {
  return Object.keys(obj).includes(key);
}

function readOwnString(obj: Record<string, Object>, key: string): string {
  return hasOwnKey(obj, key) && typeof obj[key] === 'string' ? String(obj[key]) : '';
}

export interface ExtractedCrossPaneDrops {
  readonly structured: CrossPaneDropPayload[];
  readonly remainingRecords: RawDropRecord[];
  readonly rejectedCount: number;
}

function sanitizeInlineField(raw: string | undefined | null, limit: number): string {
  return sanitizeDropText(raw, limit).replace(/[\r\n\t]+/g, ' ').trim();
}

export function isSafeCodeFilePath(rawPath: string | undefined | null): boolean {
  if (typeof rawPath !== 'string') return false;
  const trimmed = rawPath.trim();
  if (!trimmed || trimmed.length > MAX_CROSS_PANE_PATH_CHARS) return false;
  for (let i = 0; i < trimmed.length; i++) {
    const code = trimmed.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return false;
  }
  if (hasTraversalSegment(trimmed)) return false;
  return true;
}

/**
 * Serializes a typed cross-pane drag payload into a plain-text envelope carried over
 * `unifiedDataChannel.PlainText` so SuperHub / ArkUI drag-and-drop works across panes.
 */
export function serializeCrossPaneDrop(payload: CrossPaneDropPayload): string {
  if (payload.kind === 'inbox_item') {
    const clean: CrossPaneInboxPayload = {
      kind: 'inbox_item',
      id: sanitizeInlineField(payload.id, 160),
      title: sanitizeInlineField(payload.title, MAX_CROSS_PANE_TITLE_CHARS),
      source: sanitizeInlineField(payload.source, 120) || undefined,
      preview: sanitizeDropText(payload.preview, MAX_CROSS_PANE_PREVIEW_CHARS).trim() || undefined,
      manager: sanitizeInlineField(payload.manager, 120) || undefined
    };
    return CROSS_PANE_ENVELOPE_PREFIX + JSON.stringify(clean);
  }
  if (payload.kind === 'todo_item') {
    const clean: CrossPaneTodoPayload = {
      kind: 'todo_item',
      id: sanitizeInlineField(payload.id, 160),
      title: sanitizeInlineField(payload.title, MAX_CROSS_PANE_TITLE_CHARS),
      status: sanitizeInlineField(payload.status, 64) || undefined,
      dueLabel: sanitizeInlineField(payload.dueLabel, 80) || undefined,
      notes: sanitizeDropText(payload.notes, MAX_CROSS_PANE_PREVIEW_CHARS).trim() || undefined,
      manager: sanitizeInlineField(payload.manager, 120) || undefined
    };
    return CROSS_PANE_ENVELOPE_PREFIX + JSON.stringify(clean);
  }
  if (payload.kind === 'meeting_item') {
    const clean: CrossPaneMeetingPayload = {
      kind: 'meeting_item',
      id: sanitizeInlineField(payload.id, 160),
      title: sanitizeInlineField(payload.title, MAX_CROSS_PANE_TITLE_CHARS),
      whenLabel: sanitizeInlineField(payload.whenLabel, 80) || undefined,
      summary: sanitizeDropText(payload.summary, MAX_CROSS_PANE_PREVIEW_CHARS).trim() || undefined,
      manager: sanitizeInlineField(payload.manager, 120) || undefined
    };
    return CROSS_PANE_ENVELOPE_PREFIX + JSON.stringify(clean);
  }
  if (payload.kind === 'agent_session') {
    const clean: CrossPaneAgentSessionPayload = {
      kind: 'agent_session',
      machine: sanitizeInlineField(payload.machine, 120),
      session: sanitizeInlineField(payload.session, 160),
      title: sanitizeInlineField(payload.title, MAX_CROSS_PANE_TITLE_CHARS),
      status: sanitizeInlineField(payload.status, 64) || undefined,
      manager: sanitizeInlineField(payload.manager, 120) || undefined
    };
    return CROSS_PANE_ENVELOPE_PREFIX + JSON.stringify(clean);
  }
  if (payload.kind === 'swarm_worker') {
    const clean: CrossPaneSwarmWorkerPayload = {
      kind: 'swarm_worker',
      machine: sanitizeInlineField(payload.machine, 120),
      session: sanitizeInlineField(payload.session, 160),
      workerName: sanitizeInlineField(payload.workerName, 120),
      role: sanitizeInlineField(payload.role, 120) || undefined,
      state: sanitizeInlineField(payload.state, 64) || undefined
    };
    return CROSS_PANE_ENVELOPE_PREFIX + JSON.stringify(clean);
  }
  const cleanPath = sanitizeInlineField(payload.path, MAX_CROSS_PANE_PATH_CHARS);
  const cleanName = sanitizeInlineField(payload.name, 256) || cleanPath.split('/').pop() || cleanPath;
  const cleanCwd = sanitizeInlineField(payload.cwd, MAX_CROSS_PANE_PATH_CHARS) || undefined;
  const clean: CrossPaneCodeFilePayload = {
    kind: 'code_file',
    path: cleanPath,
    name: cleanName,
    directory: payload.directory === true ? true : undefined,
    cwd: cleanCwd
  };
  return CROSS_PANE_ENVELOPE_PREFIX + JSON.stringify(clean);
}

/**
 * Safely parses a `persona-dnd:v1:` envelope carried in plain-text drop records.
 * Returns `null` for ordinary plain-text drops or malformed/unsafe payloads.
 */
export function parseCrossPaneDrop(rawText: string | undefined | null): CrossPaneDropPayload | null {
  if (typeof rawText !== 'string') return null;
  const trimmed = rawText.trim();
  if (!trimmed.startsWith(CROSS_PANE_ENVELOPE_PREFIX)) return null;
  const jsonPart = trimmed.slice(CROSS_PANE_ENVELOPE_PREFIX.length);
  if (!jsonPart || jsonPart.length > MAX_DROP_TEXT_CHARS) return null;
  try {
    const parsed = JSON.parse(jsonPart) as Record<string, Object>;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
    const kind = readOwnString(parsed, 'kind');
    if (kind === 'inbox_item') {
      const id = sanitizeInlineField(readOwnString(parsed, 'id'), 160);
      const title = sanitizeInlineField(readOwnString(parsed, 'title'), MAX_CROSS_PANE_TITLE_CHARS);
      if (!id || !title) return null;
      const source = sanitizeInlineField(readOwnString(parsed, 'source'), 120);
      const preview = sanitizeDropText(readOwnString(parsed, 'preview'), MAX_CROSS_PANE_PREVIEW_CHARS).trim();
      const manager = sanitizeInlineField(readOwnString(parsed, 'manager'), 120);
      return { kind: 'inbox_item', id, title, source: source || undefined, preview: preview || undefined, manager: manager || undefined };
    }
    if (kind === 'todo_item') {
      const id = sanitizeInlineField(readOwnString(parsed, 'id'), 160);
      const title = sanitizeInlineField(readOwnString(parsed, 'title'), MAX_CROSS_PANE_TITLE_CHARS);
      if (!id || !title) return null;
      const status = sanitizeInlineField(readOwnString(parsed, 'status'), 64);
      const dueLabel = sanitizeInlineField(readOwnString(parsed, 'dueLabel'), 80);
      const notes = sanitizeDropText(readOwnString(parsed, 'notes'), MAX_CROSS_PANE_PREVIEW_CHARS).trim();
      const manager = sanitizeInlineField(readOwnString(parsed, 'manager'), 120);
      return { kind: 'todo_item', id, title, status: status || undefined, dueLabel: dueLabel || undefined, notes: notes || undefined, manager: manager || undefined };
    }
    if (kind === 'meeting_item') {
      const id = sanitizeInlineField(readOwnString(parsed, 'id'), 160);
      const title = sanitizeInlineField(readOwnString(parsed, 'title'), MAX_CROSS_PANE_TITLE_CHARS);
      if (!id || !title) return null;
      const whenLabel = sanitizeInlineField(readOwnString(parsed, 'whenLabel'), 80);
      const summary = sanitizeDropText(readOwnString(parsed, 'summary'), MAX_CROSS_PANE_PREVIEW_CHARS).trim();
      const manager = sanitizeInlineField(readOwnString(parsed, 'manager'), 120);
      return { kind: 'meeting_item', id, title, whenLabel: whenLabel || undefined, summary: summary || undefined, manager: manager || undefined };
    }
    if (kind === 'agent_session') {
      const machine = sanitizeInlineField(readOwnString(parsed, 'machine'), 120);
      const session = sanitizeInlineField(readOwnString(parsed, 'session'), 160);
      const title = sanitizeInlineField(readOwnString(parsed, 'title'), MAX_CROSS_PANE_TITLE_CHARS);
      if (!machine || !session || !title) return null;
      const status = sanitizeInlineField(readOwnString(parsed, 'status'), 64);
      const manager = sanitizeInlineField(readOwnString(parsed, 'manager'), 120);
      return { kind: 'agent_session', machine, session, title, status: status || undefined, manager: manager || undefined };
    }
    if (kind === 'swarm_worker') {
      const machine = sanitizeInlineField(readOwnString(parsed, 'machine'), 120);
      const session = sanitizeInlineField(readOwnString(parsed, 'session'), 160);
      const workerName = sanitizeInlineField(readOwnString(parsed, 'workerName'), 120);
      if (!machine || !session || !workerName) return null;
      const role = sanitizeInlineField(readOwnString(parsed, 'role'), 120);
      const state = sanitizeInlineField(readOwnString(parsed, 'state'), 64);
      return { kind: 'swarm_worker', machine, session, workerName, role: role || undefined, state: state || undefined };
    }
    if (kind === 'code_file') {
      const rawPath = readOwnString(parsed, 'path');
      if (!isSafeCodeFilePath(rawPath)) return null;
      const path = sanitizeInlineField(rawPath, MAX_CROSS_PANE_PATH_CHARS);
      const name = sanitizeInlineField(readOwnString(parsed, 'name'), 256) || path.split('/').pop() || path;
      const rawCwd = readOwnString(parsed, 'cwd');
      const cwd = rawCwd && isSafeCodeFilePath(rawCwd) ? sanitizeInlineField(rawCwd, MAX_CROSS_PANE_PATH_CHARS) : '';
      return { kind: 'code_file', path, name, directory: hasOwnKey(parsed, 'directory') && parsed['directory'] === true ? true : undefined, cwd: cwd || undefined };
    }
    return null;
  } catch (_) {
    return null;
  }
}

/**
 * Formats a clean relative `@path` reference for a dropped workbench file.
 */
export function formatCodeFileMention(path: string, cwd?: string): string {
  const cleanPath = sanitizeInlineField(path, MAX_CROSS_PANE_PATH_CHARS);
  if (!cleanPath) return '';
  let display = cleanPath;
  const cleanCwd = sanitizeInlineField(cwd, MAX_CROSS_PANE_PATH_CHARS).replace(/\/+$/, '');
  if (cleanCwd && display.startsWith(cleanCwd + '/')) {
    display = display.slice(cleanCwd.length + 1);
  }
  return /\s/.test(display) ? '@"' + display + '"' : '@' + display;
}

/**
 * Formats a typed cross-pane drop payload into a structured composer draft snippet.
 */
export function formatCrossPaneComposerSnippet(payload: CrossPaneDropPayload): string {
  if (payload.kind === 'code_file') {
    return formatCodeFileMention(payload.path, payload.cwd);
  }
  if (payload.kind === 'inbox_item') {
    const header = payload.source
      ? '[Inbox · ' + payload.source + '] ' + payload.title
      : '[Inbox] ' + payload.title;
    return payload.preview ? header + '\n> ' + payload.preview : header;
  }
  if (payload.kind === 'meeting_item') {
    const header = payload.whenLabel
      ? '[Meeting · ' + payload.whenLabel + '] ' + payload.title
      : '[Meeting] ' + payload.title;
    return payload.summary ? header + '\n> ' + payload.summary : header;
  }
  if (payload.kind === 'agent_session') {
    const meta = payload.status ? ' · ' + payload.status : '';
    return '[Agent · ' + payload.machine + meta + '] ' + payload.title + ' (@' + payload.session + ')';
  }
  if (payload.kind === 'swarm_worker') {
    const meta = [payload.role, payload.state].filter((p: string | undefined) => !!p).join(' · ');
    return meta ? '[Swarm · ' + meta + '] @' + payload.workerName : '[Swarm] @' + payload.workerName;
  }
  const meta = [payload.status, payload.dueLabel].filter((part: string | undefined) => !!part).join(' · ');
  const header = meta ? '[To-Do · ' + meta + '] ' + payload.title : '[To-Do] ' + payload.title;
  return payload.notes ? header + '\n> ' + payload.notes : header;
}

/**
 * Returns a concise display label for a visual reference chip in the chat composer.
 */
export function formatCrossPaneDropChipLabel(payload: CrossPaneDropPayload): string {
  if (payload.kind === 'code_file') {
    return formatCodeFileMention(payload.path, payload.cwd);
  }
  if (payload.kind === 'swarm_worker') {
    return '@' + payload.workerName;
  }
  return payload.title;
}

/**
 * Returns an unambiguous composite reference identity key shared by composer deduplication
 * and reference chips so distinct items sharing display text are never collapsed.
 */
export function crossPaneDropIdentityKey(payload: CrossPaneDropPayload): string {
  if (payload.kind === 'code_file') {
    return JSON.stringify(['code_file', payload.path]);
  }
  if (payload.kind === 'agent_session') {
    return JSON.stringify(['agent_session', payload.manager || '', payload.machine, payload.session]);
  }
  if (payload.kind === 'swarm_worker') {
    return JSON.stringify(['swarm_worker', payload.machine, payload.session, payload.workerName]);
  }
  return JSON.stringify([payload.kind, payload.manager || '', payload.id]);
}

/**
 * Normalizes mixed internal cross-pane envelopes and external HarmonyOS app drops into
 * deduplicated composer snippets, safe URI attachments, and reference chip labels.
 */
export function normalizeExternalDropToComposer(
  records: readonly RawDropRecord[],
  existingChipKeys?: ReadonlySet<string>
): NormalizedComposerDrop {
  const extracted = extractCrossPanePayloads(records);
  const sanitized = sanitizeDropRecords(extracted.remainingRecords);
  const structured: CrossPaneDropPayload[] = [];
  const snippets: string[] = [];
  const chipLabels: string[] = [];
  const seenStructuredIds: Set<string> = new Set();
  const seenSnippets: Set<string> = new Set();
  let rejectedCount = extracted.rejectedCount + sanitized.rejectedCount;
  let duplicateExistingCount = 0;
  // Deduplicate structured items against existing conversation chips AND within the batch
  // BEFORE applying MAX_CROSS_PANE_BATCH so duplicates never starve brand-new references.
  let acceptedStructuredCount = 0;
  for (const item of extracted.structured) {
    const snippet = formatCrossPaneComposerSnippet(item);
    if (!snippet) {
      rejectedCount++;
      continue;
    }
    // Always register every structured snippet for plain-text deduplication so neither
    // duplicates nor over-cap structured rejections can re-enter as plain fallback text.
    seenSnippets.add(snippet);
    const idKey = crossPaneDropIdentityKey(item);
    if (existingChipKeys && existingChipKeys.has(idKey)) {
      duplicateExistingCount++;
      continue;
    }
    if (seenStructuredIds.has(idKey)) {
      rejectedCount++;
      continue;
    }
    if (acceptedStructuredCount >= MAX_CROSS_PANE_BATCH) {
      rejectedCount++;
      continue;
    }
    seenStructuredIds.add(idKey);
    structured.push(item);
    snippets.push(snippet);
    chipLabels.push(formatCrossPaneDropChipLabel(item));
    acceptedStructuredCount++;
  }
  let acceptedPlainCount = 0;
  for (const text of sanitized.texts) {
    if (!text) continue;
    if (seenSnippets.has(text)) {
      rejectedCount++;
      continue;
    }
    if (acceptedPlainCount >= MAX_CROSS_PANE_BATCH) {
      rejectedCount++;
      continue;
    }
    seenSnippets.add(text);
    snippets.push(text);
    acceptedPlainCount++;
  }
  return { structured, snippets, attachments: sanitized.uris, chipLabels, rejectedCount, duplicateExistingCount };
}

/**
 * Applies a normalized drop batch to a composer draft with strict capacity checks and
 * first-reference-wins deduplication against existing conversation chips so full drafts
 * never truncate refs and repeated identities never desynchronize chip/snippet mappings.
 */
export function applyComposerDropToDraft(
  currentDraft: string,
  norm: NormalizedComposerDrop,
  maxLen: number,
  existingChipKeys?: ReadonlySet<string>
): ComposerDropApplyResult {
  const limit = Number.isFinite(maxLen) && maxLen > 0 ? Math.floor(maxLen) : 0;
  let nextDraft = currentDraft;
  const acceptedStructured: CrossPaneDropPayload[] = [];
  const acceptedSnippets: string[] = [];
  const seenKeys: Set<string> = new Set();
  let acceptedPlainCount = 0;
  let capacityRejectedCount = 0;
  let duplicateStructuredCount = 0;

  for (let i = 0; i < norm.structured.length; i++) {
    const item = norm.structured[i];
    const snippet = (norm.snippets[i] || '').trim();
    if (!snippet) continue;
    const idKey = crossPaneDropIdentityKey(item);
    if ((existingChipKeys && existingChipKeys.has(idKey)) || seenKeys.has(idKey)) {
      duplicateStructuredCount++;
      continue;
    }
    const sep = nextDraft.length > 0 && !/\s$/.test(nextDraft)
      ? (item.kind === 'code_file' ? ' ' : '\n')
      : '';
    if (nextDraft.length + sep.length + snippet.length > limit) {
      capacityRejectedCount++;
      continue;
    }
    seenKeys.add(idKey);
    nextDraft = nextDraft + sep + snippet;
    acceptedStructured.push(item);
    acceptedSnippets.push(snippet);
  }

  for (let i = norm.structured.length; i < norm.snippets.length; i++) {
    const cleanText = sanitizeDropText(norm.snippets[i], MAX_DROP_TEXT_CHARS).trim();
    if (!cleanText) continue;
    const sep = nextDraft.length > 0 && !/\s$/.test(nextDraft) ? '\n' : '';
    if (nextDraft.length + sep.length + cleanText.length > limit) {
      capacityRejectedCount++;
      continue;
    }
    nextDraft = nextDraft + sep + cleanText;
    acceptedPlainCount++;
  }

  return {
    nextDraft,
    acceptedStructured,
    acceptedSnippets,
    acceptedPlainCount,
    capacityRejectedCount,
    duplicateStructuredCount
  };
}

/**
 * Pure-TS board-drop decision helper mapping a structured payload onto a board column.
 */
export function resolveBoardDropAction(
  payload: CrossPaneDropPayload,
  targetColumn: BoardDropColumn
): BoardDropDecision {
  const label = formatCrossPaneDropChipLabel(payload);
  const snippet = formatCrossPaneComposerSnippet(payload);
  if (payload.kind === 'todo_item') {
    const cur = (payload.status || '').trim().toLowerCase();
    if (cur === targetColumn) {
      return { action: 'noop', targetColumn, label, snippet };
    }
    return { action: 'move_todo', targetColumn, label, snippet };
  }
  if (payload.kind === 'inbox_item') {
    return { action: 'promote_inbox_to_todo', targetColumn, label, snippet };
  }
  if (payload.kind === 'meeting_item') {
    return { action: 'create_meeting_action', targetColumn, label, snippet };
  }
  return { action: 'attach_context', targetColumn, label, snippet };
}

/**
 * Separates structured Persona cross-pane payloads from ordinary text/file/image drop records
 * so existing composer drops retain full backward compatibility.
 */
export function extractCrossPanePayloads(records: readonly RawDropRecord[]): ExtractedCrossPaneDrops {
  const structured: CrossPaneDropPayload[] = [];
  const remainingRecords: RawDropRecord[] = [];
  let rejectedCount = 0;
  for (const record of records) {
    if (record && typeof record.text === 'string') {
      const trimmed = record.text.trim();
      if (trimmed.startsWith(CROSS_PANE_ENVELOPE_PREFIX)) {
        const parsed = parseCrossPaneDrop(trimmed);
        if (parsed) {
          structured.push(parsed);
        } else {
          rejectedCount++;
        }
        continue;
      }
    }
    remainingRecords.push(record);
  }
  return {
    structured: structured,
    remainingRecords: remainingRecords,
    rejectedCount: rejectedCount
  };
}
