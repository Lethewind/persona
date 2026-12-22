/**
 * Opt-in per-chat offline follow-up queue persisted cleanly per `(scope, targetKey)`.
 *
 * Fail-closed safety guarantees (aligned with `Domain.ts` `mayAutomaticallyRetryOperation`
 * and `MutationStore.ts`):
 * - Only explicitly staged offline text follow-ups enter this queue (`!connected`).
 * - Once an item begins dispatch (`sending` / `dispatchedBefore`), any crash, reload,
 *   or `'unknown'` HTTP outcome transitions it to `paused` with `receiptState = 'unknown'`
 *   and `autoSendOnReconnect = false`.
 * - Items with `receiptState === 'unknown'` or `dispatchedBefore === true` are NEVER
 *   automatically retried on reconnect or re-sent blindly.
 */

import { mayAutomaticallyRetryOperation } from './Domain.ts';
import type { OperationReceiptState } from './Domain.ts';
import { isHubStateKey } from './StorageOwnership.ts';

export const OFFLINE_OUTBOX_MAX_ITEMS_PER_CHAT = 20;
export const OFFLINE_OUTBOX_MAX_TEXT_BYTES = 100_000;
export const OFFLINE_OUTBOX_STALE_MS = 7 * 24 * 60 * 60 * 1000;

export type OfflineOutboxStatus = 'pending' | 'sending' | 'paused' | 'failed';

export interface OfflineOutboxItem {
  readonly id: string;
  readonly scope: string;
  readonly targetKey: string;
  readonly text: string;
  readonly status: OfflineOutboxStatus;
  readonly autoSendOnReconnect: boolean;
  readonly receiptState: OperationReceiptState | '';
  readonly dispatchedBefore: boolean;
  readonly createdAt: number;
  readonly updatedAt: number;
  readonly lastError?: string;
}

export interface OfflineOutboxChatState {
  readonly items: OfflineOutboxItem[];
  readonly optIn: boolean;
}

export interface OfflineOutboxStorage {
  get(key: string): Promise<string>;
  put(key: string, value: string, expectedEpoch?: number): Promise<void>;
  remove(key: string, expectedEpoch?: number): Promise<void>;
  revision?(key: string): number;
  accepts?(key: string, revision: number): boolean;
}

export type OfflineOutboxDispatchOutcome = 'sent' | 'failed_pre_dispatch' | 'failed_unknown';

export function offlineOutboxIndexKey(scope: string): string {
  return 'outbox:' + scope + ':offline-targets';
}

export function offlineOutboxChatKey(scope: string, targetKey: string): string {
  return 'outbox:' + scope + ':offline-items:' + encodeURIComponent(targetKey);
}

function utf8ByteCount(value: string): number {
  let bytes = 0;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x80) {
      bytes += 1;
    } else if (code < 0x800) {
      bytes += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < value.length) {
      const next = value.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4;
        i++;
      } else {
        bytes += 3;
      }
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

export function isOfflineOutboxStale(item: OfflineOutboxItem, nowMs: number = Date.now(), maxAgeMs: number = OFFLINE_OUTBOX_STALE_MS): boolean {
  if (item.receiptState === 'unknown' || item.status === 'paused') return false;
  if (!Number.isFinite(item.updatedAt) || item.updatedAt <= 0) return false;
  return nowMs - item.updatedAt > maxAgeMs;
}

export function canAutoSendOfflineItem(
  item: OfflineOutboxItem,
  externalReceiptState?: OperationReceiptState
): boolean {
  if (!item || !item.text || !item.text.trim()) return false;
  if (item.status !== 'pending') return false;
  if (!item.autoSendOnReconnect) return false;
  if (item.dispatchedBefore) return false;
  if (item.receiptState === 'unknown' || externalReceiptState === 'unknown') {
    return mayAutomaticallyRetryOperation('unknown');
  }
  if ((item.receiptState === 'pending' || externalReceiptState === 'pending') && mayAutomaticallyRetryOperation('pending') === false) {
    return false;
  }
  return true;
}

export function canManualSendOfflineItem(
  item: OfflineOutboxItem,
  connected: boolean,
  externalReceiptState?: OperationReceiptState
): boolean {
  if (!connected || !item || !item.text || !item.text.trim()) return false;
  if (item.status === 'sending' || item.status === 'paused') return false;
  if (item.dispatchedBefore) return false;
  if (item.receiptState === 'unknown' || externalReceiptState === 'unknown') return false;
  return true;
}

export function normalizeLoadedOfflineItem(
  raw: Record<string, Object>,
  scope: string,
  targetKey: string,
  allowInFlightSending: boolean = false
): OfflineOutboxItem | null {
  const id = typeof raw['id'] === 'string' ? (raw['id'] as string).trim() : '';
  const text = typeof raw['text'] === 'string' ? (raw['text'] as string) : '';
  if (!id || !text.trim()) return null;

  const rawStatus = typeof raw['status'] === 'string' ? (raw['status'] as string) : 'pending';
  let status: OfflineOutboxStatus =
    rawStatus === 'pending' || rawStatus === 'sending' || rawStatus === 'paused' || rawStatus === 'failed'
      ? rawStatus
      : 'paused';

  const rawReceipt = typeof raw['receiptState'] === 'string' ? (raw['receiptState'] as string) : '';
  let receiptState: OperationReceiptState | '' =
    rawReceipt === 'pending' || rawReceipt === 'done' || rawReceipt === 'failed' || rawReceipt === 'unknown'
      ? rawReceipt
      : '';

  let dispatchedBefore = raw['dispatchedBefore'] === true;
  let autoSendOnReconnect = raw['autoSendOnReconnect'] === true;
  let lastError = typeof raw['lastError'] === 'string' ? (raw['lastError'] as string) : undefined;

  // Fail closed: an item persisted as `sending` across a restart may have already crossed the wire.
  if (status === 'sending' && !allowInFlightSending) {
    status = 'paused';
    dispatchedBefore = true;
    receiptState = 'unknown';
    autoSendOnReconnect = false;
    if (!lastError) lastError = 'result_unknown';
  }
  if (receiptState === 'unknown' || (dispatchedBefore && status !== 'sending')) {
    autoSendOnReconnect = false;
    if (status === 'pending') status = 'paused';
  }

  const createdAt = typeof raw['createdAt'] === 'number' && Number.isFinite(raw['createdAt']) ? (raw['createdAt'] as number) : 0;
  const updatedAt = typeof raw['updatedAt'] === 'number' && Number.isFinite(raw['updatedAt']) ? (raw['updatedAt'] as number) : createdAt;

  return {
    id,
    scope: typeof raw['scope'] === 'string' && (raw['scope'] as string) ? (raw['scope'] as string) : scope,
    targetKey: typeof raw['targetKey'] === 'string' && (raw['targetKey'] as string) ? (raw['targetKey'] as string) : targetKey,
    text,
    status,
    autoSendOnReconnect,
    receiptState,
    dispatchedBefore,
    createdAt,
    updatedAt,
    lastError
  };
}

interface StoredChatQueueDoc {
  items: OfflineOutboxItem[];
  optIn: boolean;
}

export class OfflineOutboxQueue {
  private readonly storage: OfflineOutboxStorage;
  private queues: Map<string, Promise<void>> = new Map();
  private indexQueues: Map<string, Promise<void>> = new Map();
  private knownScopes: Set<string> = new Set();
  private retiredScopes: Set<string> = new Set();
  private inFlightIds: Set<string> = new Set();

  constructor(storage: OfflineOutboxStorage) {
    this.storage = storage;
  }

  private queueKey(scope: string, targetKey: string): string {
    return scope + '\0' + targetKey;
  }

  private revisionOf(key: string): number {
    return typeof this.storage.revision === 'function' ? this.storage.revision(key) : 0;
  }

  private acceptsKey(key: string, epoch: number): boolean {
    return typeof this.storage.accepts === 'function' ? this.storage.accepts(key, epoch) : true;
  }

  private async runIndexSerialized<T>(scope: string, work: () => Promise<T>): Promise<T> {
    this.knownScopes.add(scope);
    const idxKey = offlineOutboxIndexKey(scope);
    const epoch = this.revisionOf(idxKey);
    const prev = this.indexQueues.get(scope) || Promise.resolve();
    const task = prev.catch(() => {}).then(async (): Promise<T> => {
      if (this.retiredScopes.has(scope) || !this.acceptsKey(idxKey, epoch)) {
        throw new Error('scope_retired');
      }
      const res = await work();
      if (this.retiredScopes.has(scope) || !this.acceptsKey(idxKey, epoch)) {
        throw new Error('scope_retired');
      }
      return res;
    });
    const tail = task.then(() => {}, () => {});
    this.indexQueues.set(scope, tail);
    try {
      return await task;
    } finally {
      if (this.indexQueues.get(scope) === tail) {
        this.indexQueues.delete(scope);
      }
    }
  }

  private async runSerialized<T>(
    scope: string,
    targetKey: string,
    work: (epoch: number) => Promise<T>
  ): Promise<T> {
    this.knownScopes.add(scope);
    const qKey = this.queueKey(scope, targetKey);
    const chatKey = offlineOutboxChatKey(scope, targetKey);
    const epoch = this.revisionOf(chatKey);
    const prev = this.queues.get(qKey) || Promise.resolve();
    const task = prev.catch(() => {}).then(async (): Promise<T> => {
      if (this.retiredScopes.has(scope) || !this.acceptsKey(chatKey, epoch)) {
        throw new Error('scope_retired');
      }
      const res = await work(epoch);
      if (this.retiredScopes.has(scope) || !this.acceptsKey(chatKey, epoch)) {
        throw new Error('scope_retired');
      }
      return res;
    });
    const tail = task.then(() => {}, () => {});
    this.queues.set(qKey, tail);
    try {
      return await task;
    } finally {
      if (this.queues.get(qKey) === tail) {
        this.queues.delete(qKey);
      }
    }
  }

  allowScope(scope: string): void {
    if (scope) this.knownScopes.add(scope);
    this.retiredScopes.delete(scope);
  }

  private clearInFlightForScope(scope: string): void {
    const prefix = scope + '\0';
    for (const key of Array.from(this.inFlightIds)) {
      if (key.startsWith(prefix)) {
        this.inFlightIds.delete(key);
      }
    }
  }

  forgetHub(hubId: string): void {
    if (!hubId) return;
    for (const scope of this.knownScopes) {
      if (isHubStateKey('outbox:' + scope, hubId)) {
        this.retiredScopes.add(scope);
        this.clearInFlightForScope(scope);
      }
    }
    for (const qKey of Array.from(this.queues.keys())) {
      const sep = qKey.indexOf('\0');
      const scope = sep >= 0 ? qKey.slice(0, sep) : qKey;
      if (isHubStateKey('outbox:' + scope, hubId)) {
        this.retiredScopes.add(scope);
        this.clearInFlightForScope(scope);
      }
    }
    for (const flightKey of Array.from(this.inFlightIds)) {
      const sep = flightKey.indexOf('\0');
      const scope = sep >= 0 ? flightKey.slice(0, sep) : flightKey;
      if (isHubStateKey('outbox:' + scope, hubId)) {
        this.inFlightIds.delete(flightKey);
      }
    }
  }

  private decodeDoc(raw: string, scope: string, targetKey: string, nowMs: number): { doc: StoredChatQueueDoc; changed: boolean } {
    if (!raw) return { doc: { items: [], optIn: false }, changed: false };
    try {
      const parsed = JSON.parse(raw) as Record<string, Object>;
      const optIn = parsed['optIn'] === true;
      const rawItems = Array.isArray(parsed['items']) ? (parsed['items'] as Object[]) : [];
      const items: OfflineOutboxItem[] = [];
      let changed = false;
      for (let i = 0; i < rawItems.length; i++) {
        const itemObj = rawItems[i];
        if (!itemObj || typeof itemObj !== 'object' || Array.isArray(itemObj)) {
          changed = true;
          continue;
        }
        const rawRec = itemObj as Record<string, Object>;
        const rawId = typeof rawRec['id'] === 'string' ? (rawRec['id'] as string).trim() : '';
        const inFlight = !!rawId && this.inFlightIds.has(this.queueKey(scope, targetKey) + '\0' + rawId);
        const normalized = normalizeLoadedOfflineItem(rawRec, scope, targetKey, inFlight);
        if (!normalized) {
          changed = true;
          continue;
        }
        if (isOfflineOutboxStale(normalized, nowMs)) {
          changed = true;
          continue;
        }
        if (rawRec['status'] === 'sending' && !inFlight) {
          changed = true;
        }
        items.push(normalized);
      }
      return { doc: { items, optIn }, changed };
    } catch (_) {
      return { doc: { items: [], optIn: false }, changed: false };
    }
  }

  private async saveDoc(scope: string, targetKey: string, doc: StoredChatQueueDoc, epoch: number): Promise<void> {
    const chatKey = offlineOutboxChatKey(scope, targetKey);
    if (doc.items.length === 0 && !doc.optIn) {
      await this.storage.remove(chatKey, epoch);
      await this.removeTargetFromIndex(scope, targetKey);
      return;
    }
    await this.storage.put(chatKey, JSON.stringify(doc), epoch);
    await this.addTargetToIndex(scope, targetKey);
  }

  private async addTargetToIndex(scope: string, targetKey: string): Promise<void> {
    await this.runIndexSerialized(scope, async (): Promise<void> => {
      const idxKey = offlineOutboxIndexKey(scope);
      const epoch = this.revisionOf(idxKey);
      const targets = await this.readTargetsRaw(idxKey);
      if (!targets.includes(targetKey)) {
        targets.push(targetKey);
        await this.storage.put(idxKey, JSON.stringify({ targets }), epoch);
      }
    });
  }

  private async removeTargetFromIndex(scope: string, targetKey: string): Promise<void> {
    await this.runIndexSerialized(scope, async (): Promise<void> => {
      const idxKey = offlineOutboxIndexKey(scope);
      const epoch = this.revisionOf(idxKey);
      const targets = await this.readTargetsRaw(idxKey);
      if (targets.includes(targetKey)) {
        const next = targets.filter((t: string) => t !== targetKey);
        if (next.length === 0) {
          await this.storage.remove(idxKey, epoch);
        } else {
          await this.storage.put(idxKey, JSON.stringify({ targets: next }), epoch);
        }
      }
    });
  }

  private async readTargetsRaw(idxKey: string): Promise<string[]> {
    try {
      const raw = await this.storage.get(idxKey);
      if (!raw) return [];
      const parsed = JSON.parse(raw) as Record<string, Object>;
      if (!Array.isArray(parsed['targets'])) return [];
      const out: string[] = [];
      for (const item of parsed['targets'] as Object[]) {
        if (typeof item === 'string' && item && !out.includes(item)) out.push(item);
      }
      return out;
    } catch (_) {
      return [];
    }
  }

  async listScopeTargets(scope: string): Promise<string[]> {
    if (!scope) return [];
    this.knownScopes.add(scope);
    return this.runIndexSerialized(scope, async (): Promise<string[]> => {
      return this.readTargetsRaw(offlineOutboxIndexKey(scope));
    });
  }

  async loadChat(scope: string, targetKey: string, nowMs: number = Date.now()): Promise<OfflineOutboxChatState> {
    if (!scope || !targetKey) return { items: [], optIn: false };
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
      const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
      const decoded = this.decodeDoc(raw, scope, targetKey, nowMs);
      if (decoded.changed) {
        await this.saveDoc(scope, targetKey, decoded.doc, epoch);
      }
      return { items: decoded.doc.items.slice(), optIn: decoded.doc.optIn };
    });
  }

  async setOptIn(scope: string, targetKey: string, optIn: boolean, nowMs: number = Date.now()): Promise<OfflineOutboxChatState> {
    if (!scope || !targetKey) return { items: [], optIn: false };
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
      const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
      const decoded = this.decodeDoc(raw, scope, targetKey, nowMs);
      decoded.doc.optIn = optIn;
      await this.saveDoc(scope, targetKey, decoded.doc, epoch);
      return { items: decoded.doc.items.slice(), optIn: decoded.doc.optIn };
    });
  }

  async stage(
    scope: string,
    targetKey: string,
    id: string,
    text: string,
    autoSendOnReconnect: boolean = false,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem> {
    const cleanId = (id || '').trim();
    if (!scope || !targetKey || !cleanId) throw new Error('invalid_offline_item');
    if (!text || !text.trim()) throw new Error('empty_offline_item');
    if (utf8ByteCount(text) > OFFLINE_OUTBOX_MAX_TEXT_BYTES) {
      throw new Error('chat_attachment_text_too_large');
    }
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem> => {
      const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
      const decoded = this.decodeDoc(raw, scope, targetKey, nowMs);
      const existing = decoded.doc.items.find((it: OfflineOutboxItem) => it.id === cleanId);
      if (existing) return existing;
      if (decoded.doc.items.length >= OFFLINE_OUTBOX_MAX_ITEMS_PER_CHAT) {
        throw new Error('offline_queue_full');
      }
      const item: OfflineOutboxItem = {
        id: cleanId,
        scope,
        targetKey,
        text,
        status: 'pending',
        autoSendOnReconnect: autoSendOnReconnect === true,
        receiptState: '',
        dispatchedBefore: false,
        createdAt: nowMs,
        updatedAt: nowMs
      };
      decoded.doc.items.push(item);
      await this.saveDoc(scope, targetKey, decoded.doc, epoch);
      return item;
    });
  }

  async updateText(
    scope: string,
    targetKey: string,
    id: string,
    nextText: string,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem | undefined> {
    if (!nextText || !nextText.trim()) throw new Error('empty_offline_item');
    if (utf8ByteCount(nextText) > OFFLINE_OUTBOX_MAX_TEXT_BYTES) {
      throw new Error('chat_attachment_text_too_large');
    }
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem | undefined> => {
      const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
      const decoded = this.decodeDoc(raw, scope, targetKey, nowMs);
      const idx = decoded.doc.items.findIndex((it: OfflineOutboxItem) => it.id === id);
      if (idx < 0) return undefined;
      const cur = decoded.doc.items[idx];
      if (cur.status === 'sending' || cur.status === 'paused' || cur.receiptState === 'unknown' || cur.dispatchedBefore) {
        return undefined;
      }
      const updated: OfflineOutboxItem = {
        id: cur.id,
        scope: cur.scope,
        targetKey: cur.targetKey,
        text: nextText,
        status: 'pending',
        autoSendOnReconnect: cur.autoSendOnReconnect,
        receiptState: '',
        dispatchedBefore: false,
        createdAt: cur.createdAt,
        updatedAt: nowMs
      };
      decoded.doc.items[idx] = updated;
      await this.saveDoc(scope, targetKey, decoded.doc, epoch);
      return updated;
    });
  }

  async setAutoSend(
    scope: string,
    targetKey: string,
    id: string,
    autoSendOnReconnect: boolean,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem | undefined> {
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem | undefined> => {
      const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
      const decoded = this.decodeDoc(raw, scope, targetKey, nowMs);
      const idx = decoded.doc.items.findIndex((it: OfflineOutboxItem) => it.id === id);
      if (idx < 0) return undefined;
      const cur = decoded.doc.items[idx];
      // Fail closed: unknown / previously dispatched items cannot opt back into auto-send.
      const nextAuto = (cur.receiptState === 'unknown' || cur.dispatchedBefore || cur.status === 'sending' || cur.status === 'paused')
        ? false
        : autoSendOnReconnect === true;
      const updated: OfflineOutboxItem = {
        id: cur.id,
        scope: cur.scope,
        targetKey: cur.targetKey,
        text: cur.text,
        status: cur.status,
        autoSendOnReconnect: nextAuto,
        receiptState: cur.receiptState,
        dispatchedBefore: cur.dispatchedBefore,
        createdAt: cur.createdAt,
        updatedAt: nowMs,
        lastError: cur.lastError
      };
      decoded.doc.items[idx] = updated;
      await this.saveDoc(scope, targetKey, decoded.doc, epoch);
      return updated;
    });
  }

  async markSending(
    scope: string,
    targetKey: string,
    id: string,
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxItem | undefined> {
    return this.claimForDispatch(scope, targetKey, id, 'manual', nowMs);
  }

  async claimForDispatch(scope: string, targetKey: string, id: string, mode: 'automatic' | 'manual',
    nowMs: number = Date.now()): Promise<OfflineOutboxItem | undefined> {
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxItem | undefined> => {
      const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
      const decoded = this.decodeDoc(raw, scope, targetKey, nowMs);
      const idx = decoded.doc.items.findIndex((it: OfflineOutboxItem): boolean => it.id === id);
      if (idx < 0) return undefined;
      const cur = decoded.doc.items[idx];
      // A drain snapshot can predate a revocation. Decide under the same lock as setAutoSend.
      if (cur.scope !== scope || cur.targetKey !== targetKey) return undefined;
      if (mode === 'automatic' ? !canAutoSendOfflineItem(cur) : !canManualSendOfflineItem(cur, true)) return undefined;
      const updated: OfflineOutboxItem = {
        id: cur.id,
        scope: cur.scope,
        targetKey: cur.targetKey,
        text: cur.text,
        status: 'sending',
        autoSendOnReconnect: false,
        receiptState: 'pending',
        dispatchedBefore: true,
        createdAt: cur.createdAt,
        updatedAt: nowMs
      };
      const flightKey = this.queueKey(scope, targetKey) + '\0' + id;
      decoded.doc.items[idx] = updated;
      await this.saveDoc(scope, targetKey, decoded.doc, epoch);
      if (!this.retiredScopes.has(scope) && this.acceptsKey(offlineOutboxChatKey(scope, targetKey), epoch)) {
        this.inFlightIds.add(flightKey);
      }
      return updated;
    });
  }

  async settleDispatchResult(
    scope: string,
    targetKey: string,
    id: string,
    outcome: OfflineOutboxDispatchOutcome,
    errorCode: string = '',
    nowMs: number = Date.now()
  ): Promise<OfflineOutboxChatState> {
    const flightKey = this.queueKey(scope, targetKey) + '\0' + id;
    try {
      return await this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
        const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
        const decoded = this.decodeDoc(raw, scope, targetKey, nowMs);
        this.inFlightIds.delete(flightKey);
        const idx = decoded.doc.items.findIndex((it: OfflineOutboxItem) => it.id === id);
        if (idx < 0) {
          return { items: decoded.doc.items.slice(), optIn: decoded.doc.optIn };
        }
        if (outcome === 'sent') {
          decoded.doc.items.splice(idx, 1);
        } else {
          const cur = decoded.doc.items[idx];
          const isUnknown = outcome === 'failed_unknown' ||
            cur.receiptState === 'unknown' ||
            (cur.status !== 'sending' && cur.dispatchedBefore);
          decoded.doc.items[idx] = {
            id: cur.id,
            scope: cur.scope,
            targetKey: cur.targetKey,
            text: cur.text,
            status: isUnknown ? 'paused' : 'failed',
            autoSendOnReconnect: false,
            receiptState: isUnknown ? 'unknown' : 'failed',
            dispatchedBefore: isUnknown ? true : false,
            createdAt: cur.createdAt,
            updatedAt: nowMs,
            lastError: errorCode || cur.lastError || (isUnknown ? 'result_unknown' : 'offline')
          };
        }
        await this.saveDoc(scope, targetKey, decoded.doc, epoch);
        return { items: decoded.doc.items.slice(), optIn: decoded.doc.optIn };
      });
    } finally {
      this.inFlightIds.delete(flightKey);
    }
  }

  async remove(scope: string, targetKey: string, id: string, nowMs: number = Date.now()): Promise<OfflineOutboxChatState> {
    return this.removeAfter(scope, targetKey, id, nowMs);
  }

  // Hold the dispatch lock through the durable handoff. A rejected draft write leaves the source intact.
  async transferToDraft(scope: string, targetKey: string, id: string,
    persist: (item: OfflineOutboxItem) => Promise<boolean>): Promise<OfflineOutboxChatState> {
    return this.removeAfter(scope, targetKey, id, Date.now(), persist);
  }

  private async removeAfter(scope: string, targetKey: string, id: string, nowMs: number,
    persist?: (item: OfflineOutboxItem) => Promise<boolean>): Promise<OfflineOutboxChatState> {
    return this.runSerialized(scope, targetKey, async (epoch: number): Promise<OfflineOutboxChatState> => {
      const raw = await this.storage.get(offlineOutboxChatKey(scope, targetKey));
      const doc = this.decodeDoc(raw, scope, targetKey, nowMs).doc;
      const index = doc.items.findIndex((it: OfflineOutboxItem): boolean => it.id === id);
      const item = doc.items[index];
      if (item && item.scope === scope && item.targetKey === targetKey && item.status !== 'sending') {
        if (persist) {
          if (item.dispatchedBefore || item.receiptState === 'unknown') return { items: doc.items.slice(), optIn: doc.optIn };
          // These are two independent stores. Disarm under the dispatch lock *before* committing
          // the draft, so a crash or failed final removal leaves only a recoverable, paused copy.
          const key = offlineOutboxChatKey(scope, targetKey);
          doc.items[index] = {
            id, scope, targetKey, text: item.text, status: 'paused', autoSendOnReconnect: false,
            receiptState: item.receiptState, dispatchedBefore: false, createdAt: item.createdAt, updatedAt: nowMs
          };
          await this.storage.put(key, JSON.stringify(doc), epoch);
          let committed = false;
          try { committed = await persist(item); }
          finally {
            if (!committed) {
              doc.items[index] = item;
              await this.storage.put(key, JSON.stringify(doc), epoch);
            }
          }
          if (!committed) return { items: doc.items.slice(), optIn: doc.optIn };
        }
        doc.items.splice(index, 1);
        await this.saveDoc(scope, targetKey, doc, epoch);
      }
      return { items: doc.items.slice(), optIn: doc.optIn };
    });
  }

  async clearScope(scope: string): Promise<void> {
    if (!scope) return;
    this.clearInFlightForScope(scope);
    const targets = await this.listScopeTargets(scope);
    for (let i = 0; i < targets.length; i++) {
      const targetKey = targets[i];
      await this.runSerialized(scope, targetKey, async (epoch: number): Promise<void> => {
        await this.storage.remove(offlineOutboxChatKey(scope, targetKey), epoch);
        await this.removeTargetFromIndex(scope, targetKey);
      });
    }
    await this.runIndexSerialized(scope, async (): Promise<void> => {
      const idxKey = offlineOutboxIndexKey(scope);
      await this.storage.remove(idxKey, this.revisionOf(idxKey));
    });
  }
}
