import {
  buildTranslatePrefsPayload,
  DEFAULT_TRANSLATION_TARGET,
  normalizeReplyTranslationMode,
  normalizeTranslationTarget,
  parseDeviceTranslatePrefs,
  ReplyTranslationController
} from '../core/ReplyTranslation';
import type {
  ReplyTranslationAnswer,
  ReplyTranslationBlock,
  ReplyTranslationEvent,
  ReplyTranslationMode,
  ReplyTranslationPhase,
  ReplyTranslationSnapshot,
  ReplyTranslationTransport,
  TranslationPrefsData
} from '../core/ReplyTranslation';
import { Wire } from './Wire';
import { LocalStore } from '../platform/LocalStore';
import { HttpFailure } from '../platform/HubTransport';

export const TRANSLATE_MESSAGE_PATH: string = '/api/v1/translate/message';
export const TRANSLATE_START_TIMEOUT_MS: number = 180000;
export const TRANSLATE_POLL_TIMEOUT_MS: number = 20000;
export const TRANSLATE_CANCEL_TIMEOUT_MS: number = 10000;
export const REPLY_TRANSLATION_CACHE_LIMIT: number = 200;

const DEVICE_REPLY_MODE_KEY: string = 'device:translate.replyMode';
const DEVICE_PREFS_KEY: string = 'device:translate.prefs';

export class ReplyTranslationOwner {
  readonly scopeKey: string;
  readonly callDirect: (path: string, method: string, body: Record<string, Object>, timeout: number) => Promise<Record<string, Object>>;
  readonly deviceId: () => Promise<string>;

  constructor(
    scopeKey: string,
    callDirect: (path: string, method: string, body: Record<string, Object>, timeout: number) => Promise<Record<string, Object>>,
    deviceId: () => Promise<string>
  ) {
    this.scopeKey = scopeKey;
    this.callDirect = callDirect;
    this.deviceId = deviceId;
  }
}

function asTranslationBlocks(raw: readonly ReplyTranslationBlock[] | Object[] | undefined): ReplyTranslationBlock[] | null {
  if (!Array.isArray(raw)) return null;
  const blocks: ReplyTranslationBlock[] = [];
  for (let i = 0; i < raw.length; i++) {
    const rec = raw[i] as Record<string, Object>;
    if (!rec || typeof rec !== 'object') continue;
    const id = Wire.text(rec, 'id');
    if (!id) continue;
    const cont = Wire.has(rec, 'cont') ? Wire.text(rec, 'cont') : undefined;
    blocks.push({
      id: id,
      kind: Wire.text(rec, 'kind', 'block'),
      prefix: typeof rec['prefix'] === 'string' ? rec['prefix'] as string : '',
      source: typeof rec['source'] === 'string' ? rec['source'] as string : '',
      cont: cont
    });
  }
  return blocks;
}

function parseTranslationAnswer(raw: Record<string, Object>): Record<string, Object> {
  return raw || Wire.payload([], []);
}

/** Reactive per-slot holder so streaming deltas only re-render the actively mutating paragraph or table cell. */
@ObservedV2
export class ReplyTranslationSlot {
  readonly id: string;
  @Trace text: string = '';
  @Trace ended: boolean = false;
  @Trace kept: boolean = false;

  constructor(id: string) {
    this.id = id;
  }
}

/** Reactive wrapper around `ReplyTranslationController` for ArkUI V2 message & Markdown components. */
@ObservedV2
export class ReplyTranslationEntry {
  readonly cacheKey: string;
  readonly text: string;
  readonly target: string;
  @Trace phase: ReplyTranslationPhase = 'idle';
  @Trace blocks: readonly ReplyTranslationBlock[] | null = null;
  @Trace suffix: string = '';
  @Trace whole: string | undefined = undefined;
  @Trace error: string = '';
  @Trace notice: string = '';
  @Trace noticeCode: string = '';
  @Trace shown: boolean = false;
  @Trace mode: ReplyTranslationMode = 'bilingual';
  @Trace version: number = 0;

  private readonly controller: ReplyTranslationController;
  private readonly slotMap: Map<string, ReplyTranslationSlot> = new Map<string, ReplyTranslationSlot>();
  private readonly onChanged: () => void;

  constructor(
    cacheKey: string,
    text: string,
    target: string,
    transport: ReplyTranslationTransport,
    getDefaultMode: () => ReplyTranslationMode,
    onChanged: () => void
  ) {
    this.cacheKey = cacheKey;
    this.text = text;
    this.target = target;
    this.onChanged = onChanged;
    this.controller = new ReplyTranslationController(
      text,
      target,
      transport,
      (snapshot: ReplyTranslationSnapshot) => this.syncFromSnapshot(snapshot),
      getDefaultMode
    );
  }

  private syncFromSnapshot(snapshot: ReplyTranslationSnapshot): void {
    this.phase = snapshot.phase;
    this.blocks = snapshot.blocks;
    this.suffix = snapshot.suffix;
    this.whole = snapshot.whole;
    this.error = snapshot.error;
    this.notice = snapshot.notice;
    this.noticeCode = snapshot.noticeCode;
    this.shown = snapshot.shown;
    this.mode = snapshot.mode;
    snapshot.slots.forEach((st, id) => {
      let slot = this.slotMap.get(id);
      if (!slot) {
        slot = new ReplyTranslationSlot(id);
        this.slotMap.set(id, slot);
      }
      if (slot.text !== st.text) slot.text = st.text;
      if (slot.ended !== st.ended) slot.ended = st.ended;
      if (slot.kept !== st.kept) slot.kept = st.kept;
    });
    for (const pair of this.slotMap.entries()) {
      if (!snapshot.slots.has(pair[0])) {
        if (pair[1].text !== '') pair[1].text = '';
        if (pair[1].ended) pair[1].ended = false;
        if (pair[1].kept) pair[1].kept = false;
      }
    }
    this.version = snapshot.version;
    this.onChanged();
  }

  slot(id: string): ReplyTranslationSlot {
    let existing = this.slotMap.get(id);
    if (!existing) {
      existing = new ReplyTranslationSlot(id);
      this.slotMap.set(id, existing);
    }
    return existing;
  }

  get running(): boolean {
    return this.phase === 'starting' || this.phase === 'streaming';
  }

  get busy(): boolean {
    return this.noticeCode === 'model_busy' || this.notice === 'model_busy';
  }

  get hasText(): boolean {
    if (this.whole !== undefined) return true;
    const _v = this.version;
    return _v >= 0 && this.controller.hasText;
  }

  get visible(): boolean {
    return this.shown && (this.blocks !== null || this.whole !== undefined) && !(this.phase === 'failed' && !this.hasText);
  }

  get layoutMatches(): boolean {
    const _v = this.version;
    return _v >= 0 && this.controller.layoutMatches;
  }

  get inPlace(): boolean {
    if (this.blocks === null && this.whole === undefined) return false;
    return this.whole !== undefined || this.mode === 'translation' || !this.layoutMatches;
  }

  get nothingToTranslate(): boolean {
    return this.blocks !== null && this.blocks.length === 0 && this.phase === 'done';
  }

  get switchable(): boolean {
    return this.whole === undefined && this.blocks !== null && this.blocks.length > 0 && this.layoutMatches;
  }

  get hasSpeakableText(): boolean {
    const _v = this.version;
    return _v >= 0 && this.controller.hasSpeakableText;
  }

  show(): void { this.controller.show(); }
  hide(): void { this.controller.hide(); }
  retry(): void { this.controller.retry(); }
  setMode(mode: ReplyTranslationMode): void { this.controller.setMode(mode); }
  attach(): () => void { return this.controller.attach(); }
  pause(): void { this.controller.pause(); }
  resume(): void { this.controller.resume(); }
  stop(resumable: boolean = false): void { this.controller.stop(resumable); }

  bilingualMarkdown(): string {
    const _v = this.version;
    return _v >= 0 ? this.controller.bilingualMarkdown() : '';
  }

  translatedMarkdown(): string {
    const _v = this.version;
    return _v >= 0 ? this.controller.translatedMarkdown() : '';
  }

  copiedText(): string {
    const _v = this.version;
    return _v >= 0 ? this.controller.copiedText() : this.text;
  }

  speakableText(): string {
    const _v = this.version;
    return _v >= 0 ? this.controller.speakableText() : this.text;
  }
}

/** Stores active and cached reply translations plus device-wide Translation settings (`replyMode` + hub `prefs`). */
@ObservedV2
export class ReplyTranslationStore {
  @Trace replyMode: ReplyTranslationMode = 'bilingual';
  @Trace prefs: TranslationPrefsData = { enabled: false, target: DEFAULT_TRANSLATION_TARGET, mail: true };
  @Trace prefsLoaded: boolean = false;
  @Trace savingPrefs: boolean = false;
  @Trace prefsError: string = '';
  @Trace revision: number = 0;

  private readonly entriesByKey: Map<string, ReplyTranslationEntry> = new Map<string, ReplyTranslationEntry>();
  private readonly keyByRow: Map<string, string> = new Map<string, string>();
  private readonly ownersByKey: Map<string, ReplyTranslationOwner> = new Map<string, ReplyTranslationOwner>();
  private prefsSaveSeq: number = 0;
  private prefsEpoch: number = 0;
  private confirmedPrefs: TranslationPrefsData = { enabled: false, target: DEFAULT_TRANSLATION_TARGET, mail: true };
  private confirmedSaveSeq: number = 0;

  rowKey(scope: string, rowId: string, historical: boolean = false): string {
    return JSON.stringify([scope, historical ? 'hist' : 'live', rowId]);
  }

  cacheKey(scope: string, text: string, target: string): string {
    return JSON.stringify([scope, target, text]);
  }

  private bump(): void {
    this.revision++;
  }

  private createTransport(cacheKey: string, owner: ReplyTranslationOwner): ReplyTranslationTransport {
    const getOwner = (): ReplyTranslationOwner => this.ownersByKey.get(cacheKey) || owner;
    const transport: ReplyTranslationTransport = {
      start: async (text: string, target: string): Promise<ReplyTranslationAnswer> => {
        const body = Wire.payload(['text', 'target', 'stream'], [text, target, true]);
        const raw = parseTranslationAnswer(
          await getOwner().callDirect(TRANSLATE_MESSAGE_PATH, 'POST', body, TRANSLATE_START_TIMEOUT_MS)
        );
        return this.decodeWireAnswer(raw);
      },
      poll: async (id: string, after: number): Promise<ReplyTranslationAnswer> => {
        const body = Wire.payload(['id', 'after'], [id, after]);
        const raw = parseTranslationAnswer(
          await getOwner().callDirect(TRANSLATE_MESSAGE_PATH, 'POST', body, TRANSLATE_POLL_TIMEOUT_MS)
        );
        return this.decodeWireAnswer(raw);
      },
      cancel: async (id: string): Promise<void> => {
        const body = Wire.payload(['id', 'cancel'], [id, true]);
        await getOwner().callDirect(TRANSLATE_MESSAGE_PATH, 'POST', body, TRANSLATE_CANCEL_TIMEOUT_MS);
      }
    };
    return transport;
  }

  private decodeWireAnswer(raw: Record<string, Object>): ReplyTranslationAnswer {
    const id = Wire.text(raw, 'id');
    const next = Wire.has(raw, 'next') ? Wire.number(raw, 'next', 0) : undefined;
    const text = Wire.has(raw, 'text') ? Wire.text(raw, 'text') : undefined;
    const rawEvents = Array.isArray(raw['events']) ? raw['events'] as Record<string, Object>[] : undefined;
    const events: ReplyTranslationEvent[] | undefined = rawEvents ? rawEvents.map((ev: Record<string, Object>): ReplyTranslationEvent => {
      const event: ReplyTranslationEvent = {
        type: Wire.text(ev, 'type'),
        id: Wire.has(ev, 'id') ? Wire.text(ev, 'id') : undefined,
        text: Wire.has(ev, 'text') ? (typeof ev['text'] === 'string' ? ev['text'] as string : '') : undefined,
        kept: ev['kept'] === true,
        target: Wire.has(ev, 'target') ? Wire.text(ev, 'target') : undefined,
        blocks: ev['blocks'] !== undefined ? (asTranslationBlocks(ev['blocks'] as Object[]) || []) : undefined,
        suffix: Wire.has(ev, 'suffix') ? (typeof ev['suffix'] === 'string' ? ev['suffix'] as string : '') : undefined,
        code: Wire.has(ev, 'code') ? Wire.text(ev, 'code') : undefined,
        error: Wire.has(ev, 'error') ? Wire.text(ev, 'error') : undefined,
        retry_after: Wire.has(ev, 'retry_after') ? Wire.number(ev, 'retry_after', 0) : undefined
      };
      return event;
    }) : undefined;
    const answer: ReplyTranslationAnswer = {
      id: id || undefined,
      events: events,
      next: next,
      text: text
    };
    return answer;
  }

  private ensureEntry(
    owner: ReplyTranslationOwner,
    rowId: string,
    text: string,
    target: string,
    historical: boolean = false
  ): ReplyTranslationEntry {
    const scope = owner.scopeKey;
    const rowKey = this.rowKey(scope, rowId, historical);
    const key = this.cacheKey(scope, text, target);
    const previousKey = this.keyByRow.get(rowKey);
    if (previousKey && previousKey !== key) {
      const previousEntry = this.entriesByKey.get(previousKey);
      const stillReferenced = Array.from(this.keyByRow.values()).filter((candidate) => candidate === previousKey).length > 1;
      if (previousEntry && !stillReferenced && previousEntry.running) {
        previousEntry.stop(false);
      }
    }
    this.ownersByKey.set(key, owner);
    this.keyByRow.set(rowKey, key);
    let entry = this.entriesByKey.get(key);
    if (entry) {
      // Touch insertion order for LRU bounding.
      this.entriesByKey.delete(key);
      this.entriesByKey.set(key, entry);
      return entry;
    }
    this.evictIfNeeded();
    entry = new ReplyTranslationEntry(
      key,
      text,
      target,
      this.createTransport(key, owner),
      () => this.replyMode,
      () => this.bump()
    );
    this.entriesByKey.set(key, entry);
    return entry;
  }

  private evictIfNeeded(): void {
    if (this.entriesByKey.size < REPLY_TRANSLATION_CACHE_LIMIT) return;
    for (const pair of this.entriesByKey.entries()) {
      if (this.entriesByKey.size < REPLY_TRANSLATION_CACHE_LIMIT) break;
      const key = pair[0];
      const entry = pair[1];
      if (entry.running || entry.shown) continue;
      this.removeKey(key);
    }
    if (this.entriesByKey.size >= REPLY_TRANSLATION_CACHE_LIMIT) {
      const oldest = this.entriesByKey.keys().next();
      if (!oldest.done && oldest.value) {
        this.removeKey(oldest.value);
      }
    }
  }

  private removeKey(key: string): void {
    const entry = this.entriesByKey.get(key);
    if (entry) {
      entry.stop(false);
      this.entriesByKey.delete(key);
    }
    this.ownersByKey.delete(key);
    for (const pair of Array.from(this.keyByRow.entries())) {
      if (pair[1] === key) this.keyByRow.delete(pair[0]);
    }
  }

  /** Read-only lookup used by message views when deciding whether an inline/lifted translation is active or available. */
  entryFor(scope: string, rowId: string, text: string, target: string, historical: boolean = false): ReplyTranslationEntry | undefined {
    const _rev = this.revision;
    if (_rev < 0 || !text) return undefined;
    const key = this.cacheKey(scope, text, target);
    const direct = this.entriesByKey.get(key);
    if (direct) return direct;
    const rowKey = this.rowKey(scope, rowId, historical);
    const mapped = this.keyByRow.get(rowKey);
    if (mapped) {
      const entry = this.entriesByKey.get(mapped);
      if (entry && entry.text === text && entry.target === target) return entry;
    }
    return undefined;
  }

  toggle(
    owner: ReplyTranslationOwner,
    rowId: string,
    text: string,
    target: string,
    historical: boolean = false
  ): ReplyTranslationEntry | undefined {
    if (!text.trim()) return undefined;
    const entry = this.ensureEntry(owner, rowId, text, target, historical);
    if (entry.shown && !entry.error) entry.hide();
    else if (entry.error) entry.retry();
    else entry.show();
    this.bump();
    return entry;
  }

  show(
    owner: ReplyTranslationOwner,
    rowId: string,
    text: string,
    target: string,
    historical: boolean = false
  ): ReplyTranslationEntry | undefined {
    if (!text.trim()) return undefined;
    const entry = this.ensureEntry(owner, rowId, text, target, historical);
    entry.show();
    this.bump();
    return entry;
  }

  hide(scope: string, rowId: string, text: string, target: string, historical: boolean = false): void {
    const entry = this.entryFor(scope, rowId, text, target, historical);
    if (entry) {
      entry.hide();
      this.bump();
    }
  }

  retry(
    owner: ReplyTranslationOwner,
    rowId: string,
    text: string,
    target: string,
    historical: boolean = false
  ): ReplyTranslationEntry | undefined {
    if (!text.trim()) return undefined;
    const entry = this.ensureEntry(owner, rowId, text, target, historical);
    entry.retry();
    this.bump();
    return entry;
  }

  pauseAll(): void {
    for (const entry of this.entriesByKey.values()) {
      entry.pause();
    }
  }

  resumeAll(): void {
    for (const entry of this.entriesByKey.values()) {
      entry.resume();
    }
  }

  resetAll(): void {
    for (const entry of this.entriesByKey.values()) {
      entry.stop(false);
    }
    this.entriesByKey.clear();
    this.keyByRow.clear();
    this.ownersByKey.clear();
    this.prefsEpoch++;
    this.bump();
  }

  async loadLocalPrefs(local: LocalStore): Promise<void> {
    const epoch = this.prefsEpoch;
    try {
      const savedMode = await local.get(DEVICE_REPLY_MODE_KEY);
      if (savedMode) this.replyMode = normalizeReplyTranslationMode(savedMode);
    } catch (_) {}
    try {
      const savedPrefs = await local.get(DEVICE_PREFS_KEY);
      if (savedPrefs && epoch === this.prefsEpoch) {
        const parsed = Wire.parse(savedPrefs);
        const maybe = parseDeviceTranslatePrefs(Wire.payload(['translate'], [parsed]));
        if (maybe) {
          this.prefs = maybe;
          this.confirmedPrefs = maybe;
          this.prefsLoaded = true;
        }
      }
    } catch (_) {}
  }

  async setDefaultReplyMode(local: LocalStore, next: ReplyTranslationMode): Promise<void> {
    const normalized = normalizeReplyTranslationMode(next);
    if (this.replyMode === normalized) return;
    this.replyMode = normalized;
    try {
      await local.put(DEVICE_REPLY_MODE_KEY, normalized);
    } catch (_) {}
  }

  async fetchRemotePrefs(owner: ReplyTranslationOwner): Promise<TranslationPrefsData> {
    const epoch = ++this.prefsEpoch;
    const deviceId = await owner.deviceId();
    if (!deviceId || epoch !== this.prefsEpoch) return this.prefs;
    const raw = await owner.callDirect('/api/v1/devices/' + encodeURIComponent(deviceId) + '/prefs', 'GET', {}, 15000);
    if (epoch !== this.prefsEpoch) return this.prefs;
    const parsed = parseDeviceTranslatePrefs(raw);
    if (parsed) {
      this.prefs = parsed;
      this.confirmedPrefs = parsed;
    }
    this.prefsLoaded = true;
    this.prefsError = '';
    return this.prefs;
  }

  async saveRemotePrefs(
    owner: ReplyTranslationOwner,
    local: LocalStore,
    next: TranslationPrefsData
  ): Promise<boolean> {
    const normalized: TranslationPrefsData = {
      enabled: !!next.enabled,
      target: normalizeTranslationTarget(next.target),
      mail: !!next.mail
    };
    this.prefs = normalized;
    this.prefsError = '';
    const seq = ++this.prefsSaveSeq;
    this.prefsEpoch++;
    this.savingPrefs = true;
    try {
      const deviceId = await owner.deviceId();
      if (!deviceId) throw new Error('device_unavailable');
      const payload = buildTranslatePrefsPayload(normalized);
      const raw = await owner.callDirect('/api/v1/devices/' + encodeURIComponent(deviceId) + '/prefs', 'PUT', payload, 15000);
      const serverPrefs = parseDeviceTranslatePrefs(raw);
      const confirmed = serverPrefs || normalized;
      if (seq > this.confirmedSaveSeq) {
        this.confirmedSaveSeq = seq;
        this.confirmedPrefs = confirmed;
      }
      if (seq !== this.prefsSaveSeq) return true;
      this.prefs = confirmed;
      this.prefsLoaded = true;
      await local.put(DEVICE_PREFS_KEY, JSON.stringify(confirmed)).catch(() => {});
      return true;
    } catch (error) {
      if (seq === this.prefsSaveSeq) {
        if (error instanceof HttpFailure) {
          this.prefsError = error.userMessage || error.code || 'failed';
        } else {
          const msg = error instanceof Error ? error.message : 'failed';
          this.prefsError = msg || 'failed';
        }
        // Revert optimistic update to the last confirmed state if no newer change superseded it.
        this.prefs = this.confirmedPrefs;
      }
      return false;
    } finally {
      if (seq === this.prefsSaveSeq) this.savingPrefs = false;
    }
  }
}

export const replyTranslationStore: ReplyTranslationStore = new ReplyTranslationStore();
