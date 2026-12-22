import type { TranscriptItem } from './Domain';
import { legacyContextTag, legacyFileTag } from './WireCompatibility';

export interface WithdrawnSendRecord {
  readonly id: string;
  readonly text: string;
  readonly imageCount: number;
  readonly images: string[];
  readonly context: string;
  readonly at: number;
}

export interface WithdrawnRestoreCandidate {
  readonly id: string;
  readonly text: string;
  readonly imageCount: number;
  readonly images: string[];
  readonly context: string;
}

export interface WithdrawnPendingRef {
  readonly id: string;
  readonly createdAt?: number;
}

const MAX_OWN_SENDS: number = 30;
const MAX_BOOK_LENGTH: number = 262144;
const MAX_OWN_SEND_IMAGES: number = 4;
const MAX_HANDLED_WITHDRAWN: number = 200;

function itemRecord(item: TranscriptItem): Record<string, Object> {
  return item as Object as Record<string, Object>;
}

function itemTextField(item: TranscriptItem, key: string): string {
  const value = itemRecord(item)[key];
  return typeof value === 'string' ? value.trim() : '';
}

function isInjectedUserItem(item: TranscriptItem, isExternalInjected?: (item: TranscriptItem) => boolean): boolean {
  const raw = itemRecord(item);
  if (raw['injected'] === true) return true;
  if (typeof raw['injected'] === 'string' && (raw['injected'] as string).trim().length > 0) return true;
  if (typeof raw['injected_kind'] === 'string' && (raw['injected_kind'] as string).trim().length > 0) return true;
  return isExternalInjected ? isExternalInjected(item) : false;
}

const CONTEXT_HEADER_RE = new RegExp('^\\s*<(persona-context|' + legacyContextTag + ')\\b[^>]*>[\\s\\S]*?<\\/(persona-context|' + legacyContextTag + ')>\\s*');
const FILE_PAIR_RE = new RegExp('<(persona-file|' + legacyFileTag + ')\\b[^>]*>[\\s\\S]*?<\\/(persona-file|' + legacyFileTag + ')>\\s*', 'g');
const FILE_SELF_RE = new RegExp('<(?:persona-file|' + legacyFileTag + ')\\b[^>]*\\/>\\s*', 'g');
const ATTACHED_IMAGES_RE = /\s*<attached_images>[\s\S]*?<\/attached_images>\s*/g;
const PASTED_CONTENT_RE = /<\/?pasted_content[^>]*>/g;

/**
 * Strips protocol envelope wrappers (`<persona-context>`, `<persona-file>`, `<attached_images>`,
 * `<pasted_content>`) and composer stand-in notes while retaining user words and plain uploaded paths.
 */
export function stripPreparedMessageEnvelope(
  raw: string,
  hasContext: boolean,
  hasImages: boolean,
  standIns: readonly string[] = []
): string {
  if (!raw) return '';
  let rest = raw;
  let strippedAny = false;
  for (let i = 0; i < 32; i++) {
    const match = CONTEXT_HEADER_RE.exec(rest);
    if (!match || match[1] !== match[2]) break;
    rest = rest.slice(match[0].length);
    strippedAny = true;
  }
  const withoutPasted = rest.replace(PASTED_CONTENT_RE, '');
  if (withoutPasted !== rest) { rest = withoutPasted; strippedAny = true; }
  const withoutAttached = rest.replace(ATTACHED_IMAGES_RE, '\n');
  if (withoutAttached !== rest) { rest = withoutAttached; strippedAny = true; }
  const withoutFilePairs = rest.replace(FILE_PAIR_RE, (full: string, openTag: string, closeTag: string): string => {
    return openTag === closeTag ? '' : full;
  });
  if (withoutFilePairs !== rest) { rest = withoutFilePairs; strippedAny = true; }
  const withoutFileSelf = rest.replace(FILE_SELF_RE, '');
  if (withoutFileSelf !== rest) { rest = withoutFileSelf; strippedAny = true; }
  if (!strippedAny && !hasContext && !hasImages) return raw;
  const trimmed = rest.trim();
  if ((hasContext || hasImages || strippedAny) && standIns.length > 0) {
    for (let i = 0; i < standIns.length; i++) {
      const note = standIns[i].trim();
      if (!note) continue;
      if (trimmed === note) return '';
      if (trimmed.startsWith(note) && /^[\s\u00A0]/.test(trimmed.slice(note.length))) {
        return trimmed.slice(note.length).trim();
      }
    }
  }
  return trimmed;
}

/**
 * Computes the user-editable text to store in `OwnSendsBook` for outbound messages (`#24231`):
 * prefers raw typed `draft` over `prepareMessageText` XML/stand-ins and preserves uploaded file path tokens.
 */
export function restorableTextForOwnSend(
  preparedText: string,
  draft: string | undefined,
  context: string,
  attachmentSnapshot: string,
  imageCount: number,
  standIns: readonly string[] = []
): string {
  const hasContext = !!context.trim();
  if (draft !== undefined) {
    if (!attachmentSnapshot) return draft;
    if (draft.trim().length > 0) {
      return stripPreparedMessageEnvelope(preparedText, hasContext, true, []);
    }
    return stripPreparedMessageEnvelope(preparedText, hasContext, true, standIns);
  }
  return stripPreparedMessageEnvelope(preparedText, hasContext, imageCount > 0, standIns);
}

/** True when Claude Code took the turn back before answering (`item.withdrawn === true`, #24231). */
export function isWithdrawnItem(item: TranscriptItem): boolean {
  return itemRecord(item)['withdrawn'] === true;
}

/** Drops withdrawn transcript items without disturbing unaffected arrays. */
export function filterWithdrawnItems(items: readonly TranscriptItem[]): TranscriptItem[] {
  if (!items.some((item: TranscriptItem): boolean => isWithdrawnItem(item))) {
    return items.slice();
  }
  return items.filter((item: TranscriptItem): boolean => !isWithdrawnItem(item));
}

/**
 * Extracts Codex external queue withdrawal IDs from `session.withdrawn_queued_ids` (#32591).
 * Safety invariant: these IDs settle optimistic pending/outbox bubbles and send receipts ONLY;
 * they NEVER hide authoritative transcript items and NEVER trigger composer draft restoration.
 */
export function extractWithdrawnQueuedIds(sessionData: Record<string, Object> | undefined | null): string[] {
  if (!sessionData || typeof sessionData !== 'object' || Array.isArray(sessionData)) return [];
  const raw = sessionData['withdrawn_queued_ids'];
  if (!Array.isArray(raw)) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  for (let i = 0; i < raw.length; i++) {
    const entry = raw[i];
    if (typeof entry !== 'string') continue;
    const clean = entry.trim();
    if (!clean) continue;
    const lower = clean.toLowerCase();
    if (seen.has(lower)) continue;
    seen.add(lower);
    out.push(clean);
  }
  return out;
}

/** Lower-cased Set of `withdrawn_queued_ids` for case-insensitive matching. */
export function withdrawnQueuedIdSet(sessionData: Record<string, Object> | undefined | null): Set<string> {
  const out = new Set<string>();
  const ids = extractWithdrawnQueuedIds(sessionData);
  for (let i = 0; i < ids.length; i++) {
    out.add(ids[i].toLowerCase());
  }
  return out;
}

/**
 * Preserves prior `withdrawn_queued_ids` when a partial session update omits `withdrawn_queued_ids`
 * (mirroring Apple `Session` summary merge in #32591).
 */
export function mergeWithdrawnQueuedIdsIntoSummary(
  prevData: Record<string, Object> | undefined | null,
  nextData: Record<string, Object> | undefined | null
): string[] | undefined {
  const hasArray = !!nextData && typeof nextData === 'object' && !Array.isArray(nextData) &&
    Object.keys(nextData).includes('withdrawn_queued_ids') &&
    Array.isArray(nextData['withdrawn_queued_ids']);
  if (hasArray) {
    const nextIds = extractWithdrawnQueuedIds(nextData);
    return nextIds.length > 0 ? nextIds : undefined;
  }
  const prevIds = extractWithdrawnQueuedIds(prevData);
  return prevIds.length > 0 ? prevIds : undefined;
}

export interface PendingLocalFollowUpRef {
  readonly id: string;
  readonly text: string;
}

interface WireQueueMatchEntry {
  readonly id: string;
  readonly text: string;
  consumed: boolean;
}

/**
 * Counts local follow-ups that have not yet appeared among the session's own confirmed
 * wire-projected queued entries (#34621). Uses true 1-to-1 wire-entry consumption:
 * exact normalized ID matches reserve their entry first, then text fallback only consumes
 * remaining entries that do not carry a conflicting ID.
 */
export function countUnmatchedPendingFollowUps(
  pendingLocal: readonly PendingLocalFollowUpRef[],
  sessionData: Record<string, Object> | undefined | null
): number {
  if (!pendingLocal.length) return 0;
  const rawQueued = sessionData && Array.isArray(sessionData['queued']) ? (sessionData['queued'] as Object[]) : [];
  const relayedRaw = sessionData && typeof sessionData['queued_relayed'] === 'number' && Number.isFinite(sessionData['queued_relayed'] as number)
    ? Math.max(0, Math.floor(sessionData['queued_relayed'] as number))
    : 0;
  const unconfirmedIdx = new Set<number>();
  if (sessionData && Array.isArray(sessionData['queued_unconfirmed'])) {
    const rawUnc = sessionData['queued_unconfirmed'] as Object[];
    for (let i = 0; i < rawUnc.length; i++) {
      const idx = rawUnc[i];
      if (typeof idx === 'number' && Number.isInteger(idx) && idx >= 0) unconfirmedIdx.add(idx);
    }
  }
  const ownWireLimit = Math.max(0, rawQueued.length - relayedRaw);
  const wireEntries: WireQueueMatchEntry[] = [];
  for (let i = 0; i < ownWireLimit; i++) {
    if (unconfirmedIdx.has(i)) continue;
    const item = rawQueued[i];
    if (typeof item === 'string') {
      const text = item.trim();
      if (text) wireEntries.push({ id: '', text, consumed: false });
    } else if (item && typeof item === 'object' && !Array.isArray(item)) {
      const rec = item as Record<string, Object>;
      const idRaw = typeof rec['id'] === 'string'
        ? (rec['id'] as string)
        : (typeof rec['operation_id'] === 'string' ? (rec['operation_id'] as string) : '');
      const id = idRaw.trim().toLowerCase();
      const text = typeof rec['text'] === 'string' ? (rec['text'] as string).trim() : '';
      if (id || text) wireEntries.push({ id, text, consumed: false });
    }
  }
  const matched: boolean[] = new Array<boolean>(pendingLocal.length).fill(false);
  // Pass 1: exact normalized ID matches (each wire entry consumed at most once).
  for (let i = 0; i < pendingLocal.length; i++) {
    const id = (pendingLocal[i].id || '').trim().toLowerCase();
    if (!id) continue;
    for (let w = 0; w < wireEntries.length; w++) {
      if (!wireEntries[w].consumed && wireEntries[w].id && wireEntries[w].id === id) {
        wireEntries[w].consumed = true;
        matched[i] = true;
        break;
      }
    }
  }
  // Pass 2: text fallback on remaining unmatched entries (never consume conflicting IDs).
  let unmatched = 0;
  for (let i = 0; i < pendingLocal.length; i++) {
    if (matched[i]) continue;
    const id = (pendingLocal[i].id || '').trim().toLowerCase();
    const text = (pendingLocal[i].text || '').trim();
    if (text) {
      for (let w = 0; w < wireEntries.length; w++) {
        const entry = wireEntries[w];
        if (!entry.consumed && entry.text === text && (!entry.id || !id || entry.id === id)) {
          entry.consumed = true;
          matched[i] = true;
          break;
        }
      }
    }
    if (!matched[i]) unmatched++;
  }
  return unmatched;
}

/** Collects `client_msg_id` values carried by withdrawn user items (for outbox/feedback settling). */
export function withdrawnClientMsgIds(items: readonly TranscriptItem[]): string[] {
  const seen = new Set<string>();
  const ids: string[] = [];
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (item.role !== 'user' || !isWithdrawnItem(item)) continue;
    const rawId = itemTextField(item, 'client_msg_id');
    if (!rawId) continue;
    const norm = rawId.toLowerCase();
    if (seen.has(norm)) continue;
    seen.add(norm);
    ids.push(rawId);
  }
  return ids;
}

/** Lowercase `client_msg_id` set of withdrawn user items in `items`. */
export function withdrawnClientMsgIdSet(items: readonly TranscriptItem[]): Set<string> {
  const set = new Set<string>();
  const ids = withdrawnClientMsgIds(items);
  for (let i = 0; i < ids.length; i++) {
    set.add(ids[i].toLowerCase());
  }
  return set;
}

/** Excludes withdrawn and injected items from edit-last-message eligibility (#24231). */
export function isEditableLastUserItem(item: TranscriptItem): boolean {
  if (item.role !== 'user' || item.kind !== 'text') return false;
  if (isWithdrawnItem(item)) return false;
  if (isInjectedUserItem(item)) return false;
  return itemTextField(item, 'from').length === 0;
}

export function filterEditableLastMessages(items: readonly TranscriptItem[]): TranscriptItem[] {
  return items.filter((item: TranscriptItem): boolean => isEditableLastUserItem(item));
}

/**
 * True when `clientMsgId` is a withdrawn message that is still the newest owner message in its chat:
 * - No later non-withdrawn owner user input exists after its last item;
 * - No non-matching pending outbox item on this device was created at or after `sentAt`.
 */
export function isNewestWithdrawnMessage(
  items: readonly TranscriptItem[],
  clientMsgId: string,
  pending: readonly WithdrawnPendingRef[] = [],
  sentAt?: number,
  isExternalInjected?: (item: TranscriptItem) => boolean
): boolean {
  const needle = clientMsgId.trim().toLowerCase();
  if (!needle) return false;
  let lastIdx = -1;
  for (let i = items.length - 1; i >= 0; i--) {
    const itemId = itemTextField(items[i], 'client_msg_id').toLowerCase();
    if (itemId && itemId === needle) {
      lastIdx = i;
      break;
    }
  }
  if (lastIdx < 0 || !isWithdrawnItem(items[lastIdx])) return false;

  for (let i = lastIdx + 1; i < items.length; i++) {
    const it = items[i];
    if (isWithdrawnItem(it)) continue;
    const itMsgId = itemTextField(it, 'client_msg_id').toLowerCase();
    if (itMsgId && itMsgId === needle) continue;
    if (it.role === 'user' && it.kind !== 'event' && itemTextField(it, 'from').length === 0 && !isInjectedUserItem(it, isExternalInjected)) {
      return false;
    }
  }

  const refSentAt = typeof sentAt === 'number' && Number.isFinite(sentAt) ? sentAt : 0;
  for (let i = 0; i < pending.length; i++) {
    const entry = pending[i];
    if (entry.id.trim().toLowerCase() === needle) continue;
    const entryAt = typeof entry.createdAt === 'number' && Number.isFinite(entry.createdAt)
      ? entry.createdAt
      : Number.MAX_SAFE_INTEGER;
    if (entryAt >= refSentAt) return false;
  }
  return true;
}

interface StoredOwnSend {
  target: string;
  id: string;
  text: string;
  imageCount: number;
  context: string;
  at: number;
}

interface PersistedOwnSends {
  entries?: StoredOwnSend[];
  handled?: string[];
}

/** Per-device recent-send book so only the sending device restores withdrawn messages into its composer, once. */
export class OwnSendsBook {
  private sends: StoredOwnSend[] = [];
  private memoryImages: Map<string, string[]> = new Map<string, string[]>();
  private handledOrder: string[] = [];
  private handledSet: Set<string> = new Set<string>();

  private keyFor(target: string, id: string): string {
    return target + '\n' + id.trim().toLowerCase();
  }

  noteSend(
    target: string,
    id: string,
    text: string,
    imageCount: number = 0,
    images: readonly string[] = [],
    context: string = '',
    at: number = Date.now()
  ): void {
    const cleanId = id.trim();
    if (!target || !cleanId) return;
    const normKey = this.keyFor(target, cleanId);
    if (this.handledSet.has(normKey)) return;
    const nextEntry: StoredOwnSend = {
      target,
      id: cleanId,
      text,
      imageCount: Math.max(imageCount, images.length),
      context,
      at
    };
    this.sends = this.sends
      .filter((entry: StoredOwnSend): boolean => this.keyFor(entry.target, entry.id) !== normKey)
      .concat([nextEntry]);
    if (this.sends.length > MAX_OWN_SENDS) {
      this.sends = this.sends.slice(this.sends.length - MAX_OWN_SENDS);
    }
    this.memoryImages.delete(normKey);
    if (images.length > 0) {
      this.memoryImages.set(normKey, images.slice());
      while (this.memoryImages.size > MAX_OWN_SEND_IMAGES) {
        const oldest = this.memoryImages.keys().next().value;
        if (oldest === undefined) break;
        this.memoryImages.delete(oldest);
      }
    }
  }

  hasHandled(target: string, id: string): boolean {
    if (!target || !id) return false;
    return this.handledSet.has(this.keyFor(target, id));
  }

  markHandled(target: string, id: string): void {
    const key = this.keyFor(target, id);
    if (this.handledSet.has(key)) return;
    this.handledSet.add(key);
    this.handledOrder.push(key);
    while (this.handledOrder.length > MAX_HANDLED_WITHDRAWN) {
      const removed = this.handledOrder.shift();
      if (removed !== undefined) {
        this.handledSet.delete(removed);
      }
    }
    this.sends = this.sends.filter((entry: StoredOwnSend): boolean => this.keyFor(entry.target, entry.id) !== key);
    this.memoryImages.delete(key);
  }

  takeSend(target: string, id: string): WithdrawnSendRecord | undefined {
    const key = this.keyFor(target, id);
    if (this.handledSet.has(key)) return undefined;
    const found = this.sends.find((entry: StoredOwnSend): boolean => this.keyFor(entry.target, entry.id) === key);
    if (!found) return undefined;
    const pics = this.memoryImages.get(key) || [];
    this.markHandled(target, id);
    return {
      id: found.id,
      text: found.text,
      imageCount: found.imageCount,
      images: pics.slice(),
      context: found.context,
      at: found.at
    };
  }

  peekNewestRestore(
    target: string,
    items: readonly TranscriptItem[],
    withdrawnIds: readonly string[],
    pending: readonly WithdrawnPendingRef[] = [],
    isExternalInjected?: (item: TranscriptItem) => boolean,
    standIns: readonly string[] = []
  ): { candidate?: WithdrawnRestoreCandidate; handledIds: string[] } {
    let chosen: WithdrawnRestoreCandidate | undefined = undefined;
    const handledIds: string[] = [];
    for (let i = 0; i < withdrawnIds.length; i++) {
      const id = withdrawnIds[i];
      const key = this.keyFor(target, id);
      if (this.handledSet.has(key)) continue;
      const found = this.sends.find((e: StoredOwnSend): boolean => this.keyFor(e.target, e.id) === key);
      if (!found) continue;
      const pics = (this.memoryImages.get(key) || []).slice();
      const cleanedText = stripPreparedMessageEnvelope(found.text, !!found.context.trim(), found.imageCount > 0 || pics.length > 0, standIns);
      handledIds.push(found.id);
      if (!isNewestWithdrawnMessage(items, id, pending, found.at, isExternalInjected)) continue;
      if (!cleanedText.trim() && !found.context.trim() && pics.length === 0) continue;
      chosen = {
        id: found.id,
        text: cleanedText,
        imageCount: found.imageCount,
        images: pics,
        context: found.context
      };
    }
    return { candidate: chosen, handledIds };
  }

  commitRestoreClaim(target: string, ids: readonly string[]): void {
    for (let i = 0; i < ids.length; i++) {
      this.markHandled(target, ids[i]);
    }
  }

  claimNewestRestore(
    target: string,
    items: readonly TranscriptItem[],
    withdrawnIds: readonly string[],
    pending: readonly WithdrawnPendingRef[] = [],
    isExternalInjected?: (item: TranscriptItem) => boolean,
    standIns: readonly string[] = []
  ): WithdrawnRestoreCandidate | undefined {
    const plan = this.peekNewestRestore(target, items, withdrawnIds, pending, isExternalInjected, standIns);
    this.commitRestoreClaim(target, plan.handledIds);
    return plan.candidate;
  }

  exportJson(): string {
    // Keep the newest suffix that can be read back, never evicting handled IDs for text.
    const doc: PersistedOwnSends = { entries: [], handled: this.handledOrder };
    let remaining = MAX_BOOK_LENGTH - JSON.stringify(doc).length;
    let start = this.sends.length;
    while (start > 0) {
      remaining -= JSON.stringify(this.sends[start - 1]).length + (start < this.sends.length ? 1 : 0);
      if (remaining < 0) break;
      start--;
    }
    doc.entries = this.sends.slice(start);
    return JSON.stringify(doc);
  }

  adoptJson(raw: string): void {
    if (!raw || raw.length > MAX_BOOK_LENGTH) return;
    try {
      const parsed = JSON.parse(raw) as PersistedOwnSends;
      if (!parsed || typeof parsed !== 'object') return;
      if (Array.isArray(parsed.handled)) {
        for (let i = 0; i < parsed.handled.length; i++) {
          const item = parsed.handled[i];
          if (typeof item !== 'string' || !item.includes('\n') || this.handledSet.has(item)) continue;
          this.handledSet.add(item);
          this.handledOrder.push(item);
        }
        while (this.handledOrder.length > MAX_HANDLED_WITHDRAWN) {
          const removed = this.handledOrder.shift();
          if (removed !== undefined) this.handledSet.delete(removed);
        }
      }
      if (Array.isArray(parsed.entries)) {
        const merged: StoredOwnSend[] = [];
        const seen = new Set<string>();
        const all = parsed.entries.concat(this.sends);
        for (let i = 0; i < all.length; i++) {
          const entry = all[i];
          if (!entry || typeof entry.target !== 'string' || typeof entry.id !== 'string' || typeof entry.text !== 'string') continue;
          const key = this.keyFor(entry.target, entry.id);
          if (this.handledSet.has(key) || seen.has(key)) continue;
          seen.add(key);
          merged.push({
            target: entry.target,
            id: entry.id,
            text: entry.text,
            imageCount: typeof entry.imageCount === 'number' && Number.isFinite(entry.imageCount) ? Math.max(0, Math.floor(entry.imageCount)) : 0,
            context: typeof entry.context === 'string' ? entry.context : '',
            at: typeof entry.at === 'number' && Number.isFinite(entry.at) ? entry.at : 0
          });
        }
        this.sends = merged.length > MAX_OWN_SENDS ? merged.slice(merged.length - MAX_OWN_SENDS) : merged;
      }
    } catch (_) {
      // Ignore corrupt local cache entries cleanly.
    }
  }
}
