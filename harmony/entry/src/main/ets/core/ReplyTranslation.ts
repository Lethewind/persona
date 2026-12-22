/**
 * Pure TypeScript reply translation streaming state machine, block assembly, `text_lang` family matching,
 * and translation settings helpers (#20951 + #21746 + #21763).
 * Aligned with `apple/Persona/App/ReplyTranslation.swift`, `apple/Persona/App/Translator.swift`,
 * `web/src/lib/reply-translation-stream.ts`, `server/internal/assistant/inboxtranslate/inbox_translate_stream.go`,
 * and `docs/protocol/protocol.md`.
 * Zero ArkUI dependencies so Node host tests can import directly.
 */

export type ReplyTranslationMode = 'bilingual' | 'translation';
export type ReplyTranslationPhase = 'idle' | 'starting' | 'streaming' | 'done' | 'failed' | 'stopped';

export const BUSY_RETRY_MOST_SECONDS: number = 60;
export const POLL_RETRIES: number = 3;
export const MAX_GONE_RESTARTS: number = 3;
export const DETACH_GRACE_MS: number = 300;
export const DEFAULT_TRANSLATION_TARGET: string = 'zh-Hans';

/** Private-use slot markers inserted in bilingual Markdown and stripped by `Markdown.ts` before creating `Text`/`Span` nodes. */
export const TRANSLATION_SLOT_OPEN: string = '\uE010';
export const TRANSLATION_SLOT_CLOSE: string = '\uE011';

export interface TranslationLanguage {
  readonly code: string;
  readonly name: string;
}

/** Matches `server/internal/assistantwire/inbox.go` `TranslateLanguages`. */
export const TRANSLATION_LANGUAGES: readonly TranslationLanguage[] = [
  { code: 'zh-Hans', name: '简体中文' },
  { code: 'zh-Hant', name: '繁體中文' },
  { code: 'en', name: 'English' },
  { code: 'ja', name: '日本語' },
  { code: 'ko', name: '한국어' },
  { code: 'fr', name: 'Français' },
  { code: 'de', name: 'Deutsch' },
  { code: 'es', name: 'Español' },
  { code: 'ru', name: 'Русский' },
  { code: 'pt', name: 'Português' }
];

export interface TranslationPrefsData {
  readonly enabled: boolean;
  readonly target: string;
  readonly mail: boolean;
}

export interface ReplyTranslationBlock {
  readonly id: string;
  readonly kind: string;
  readonly prefix: string;
  readonly source: string;
  readonly cont?: string;
}

export interface ReplyTranslationEvent {
  readonly type: string;
  readonly id?: string;
  readonly text?: string;
  readonly kept?: boolean;
  readonly target?: string;
  readonly blocks?: readonly ReplyTranslationBlock[];
  readonly suffix?: string;
  readonly code?: string;
  readonly error?: string;
  readonly retry_after?: number;
}

export interface ReplyTranslationAnswer {
  readonly id?: string;
  readonly events?: readonly ReplyTranslationEvent[];
  readonly next?: number;
  readonly text?: string;
}

export interface ReplyTranslationBlockState {
  text: string;
  ended: boolean;
  kept: boolean;
}

export interface ReplyTranslationTransport {
  start(text: string, target: string): Promise<ReplyTranslationAnswer>;
  poll(id: string, after: number): Promise<ReplyTranslationAnswer>;
  cancel(id: string): Promise<void>;
  sleep?(ms: number): Promise<void>;
}

export interface ReplyTranslationSnapshot {
  readonly phase: ReplyTranslationPhase;
  readonly blocks: readonly ReplyTranslationBlock[] | null;
  readonly suffix: string;
  readonly whole: string | undefined;
  readonly error: string;
  readonly notice: string;
  readonly noticeCode: string;
  readonly shown: boolean;
  readonly mode: ReplyTranslationMode;
  readonly version: number;
  readonly slots: ReadonlyMap<string, ReplyTranslationBlockState>;
}

export function normalizeTranslationTarget(code: string | undefined | null): string {
  if (!code || typeof code !== 'string') return DEFAULT_TRANSLATION_TARGET;
  const trimmed = code.trim();
  const exact = TRANSLATION_LANGUAGES.find((entry: TranslationLanguage) => entry.code === trimmed);
  if (exact) return exact.code;
  const lower = trimmed.toLowerCase();
  const byLower = TRANSLATION_LANGUAGES.find((entry: TranslationLanguage) => entry.code.toLowerCase() === lower);
  if (byLower) return byLower.code;
  return DEFAULT_TRANSLATION_TARGET;
}

export function translationLanguageName(code: string): string {
  const found = TRANSLATION_LANGUAGES.find((entry: TranslationLanguage) => entry.code === code);
  return found ? found.name : code;
}

export function normalizeReplyTranslationMode(value: string | undefined | null): ReplyTranslationMode {
  return value === 'translation' ? 'translation' : 'bilingual';
}

/**
 * Extract the primary BCP-47 language family (`"zh-Hans"` / `"zh-Hant"` -> `"zh"`, `"en-US"` -> `"en"`).
 */
export function translationLanguageFamily(code: string | undefined | null): string {
  if (!code || typeof code !== 'string') return '';
  const trimmed = code.trim();
  if (!trimmed) return '';
  return trimmed.split(/[-_]/)[0].toLowerCase();
}

/**
 * Whether a finished reply gets an inline footer Translate button (#21763 / #21695).
 * Hides the inline button when `family(textLang) === family(targetLang)`; keeps it when `textLang` is empty/unknown.
 */
export function offersReplyTranslation(textLang: string | undefined | null, targetLang: string): boolean {
  if (!textLang || typeof textLang !== 'string' || !textLang.trim()) return true;
  const sourceFamily = translationLanguageFamily(textLang);
  const targetFamily = translationLanguageFamily(targetLang);
  if (!sourceFamily || !targetFamily) return true;
  return sourceFamily !== targetFamily;
}

/** Map a translation target BCP-47 tag into Harmony CoreSpeech/SpeechKit locale hints. */
export function ttsLocaleForTarget(targetLang: string, fallbackText: string = ''): 'zh-CN' | 'ja-JP' | 'en-US' {
  const family = translationLanguageFamily(targetLang);
  if (family === 'zh') return 'zh-CN';
  if (family === 'ja') return 'ja-JP';
  if (family === 'en') return 'en-US';
  if (/[\u3040-\u30ff]/.test(fallbackText)) return 'ja-JP';
  if (/[\u4e00-\u9fff]/.test(fallbackText)) return 'zh-CN';
  return 'en-US';
}

/** Build the isolated `{ translate: { enabled, target, mail } }` payload for `PUT /api/v1/devices/{id}/prefs`. */
export function buildTranslatePrefsPayload(prefs: TranslationPrefsData): Record<string, Object> {
  const translate: Record<string, Object> = {};
  translate['enabled'] = !!prefs.enabled;
  translate['target'] = normalizeTranslationTarget(prefs.target);
  translate['mail'] = !!prefs.mail;
  const payload: Record<string, Object> = {};
  payload['translate'] = translate;
  return payload;
}

export function parseDeviceTranslatePrefs(data: Record<string, Object> | undefined | null): TranslationPrefsData | undefined {
  if (!data || typeof data !== 'object' || Array.isArray(data)) return undefined;
  const raw = data['translate'];
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const rec = raw as Record<string, Object>;
  return {
    enabled: rec['enabled'] === true,
    target: normalizeTranslationTarget(typeof rec['target'] === 'string' ? rec['target'] as string : DEFAULT_TRANSLATION_TARGET),
    mail: typeof rec['mail'] === 'boolean' ? rec['mail'] === true : true
  };
}

export function layoutMatchesSource(
  text: string,
  blocks: readonly ReplyTranslationBlock[] | null,
  suffix: string
): boolean {
  if (!blocks) return false;
  let rebuilt = '';
  for (let i = 0; i < blocks.length; i++) {
    rebuilt += blocks[i].prefix + blocks[i].source;
  }
  rebuilt += suffix;
  return rebuilt === text;
}

function sameTranslationLayout(
  a: readonly ReplyTranslationBlock[] | null,
  aSuffix: string,
  b: readonly ReplyTranslationBlock[],
  bSuffix: string
): boolean {
  if (!a || a.length !== b.length || aSuffix !== bSuffix) return false;
  for (let i = 0; i < a.length; i++) {
    if (
      a[i].id !== b[i].id ||
      a[i].kind !== b[i].kind ||
      a[i].prefix !== b[i].prefix ||
      a[i].source !== b[i].source ||
      (a[i].cont || '') !== (b[i].cont || '')
    ) {
      return false;
    }
  }
  return true;
}

export function inPlaceBlockText(block: ReplyTranslationBlock, translated: string): string {
  if (!block.cont) return translated;
  return translated.replace(/\n/g, '\n' + block.cont);
}

/**
 * Rebuild bilingual Markdown with invisible slot markers (`\uE010id\uE011`) placed at the end of each block/cell.
 * `Markdown.ts` strips the markers into `MarkdownBlock.slotId` / `MarkdownTableRow.cellSlotIds` before creating UI text.
 */
export function bilingualSlottedMarkdown(
  blocks: readonly ReplyTranslationBlock[] | null,
  suffix: string
): string {
  if (!blocks) return '';
  let out = '';
  for (let i = 0; i < blocks.length; i++) {
    const b = blocks[i];
    const trimmedSource = b.source.trim();
    if (b.kind === 'code' || trimmedSource.startsWith('```') || trimmedSource.startsWith('~~~')) {
      out += b.prefix + b.source;
      continue;
    }
    let cut = b.source.length;
    while (cut > 0 && (b.source[cut - 1] === '\n' || b.source[cut - 1] === '\r')) {
      cut--;
    }
    out += b.prefix + b.source.slice(0, cut) + ' ' + TRANSLATION_SLOT_OPEN + b.id + TRANSLATION_SLOT_CLOSE + b.source.slice(cut);
  }
  return out + suffix;
}

export interface ExtractedTranslationSlot {
  readonly clean: string;
  readonly slotId: string;
}

export function extractTranslationSlot(value: string): ExtractedTranslationSlot {
  if (!value) return { clean: value, slotId: '' };
  const closeAt = value.lastIndexOf(TRANSLATION_SLOT_CLOSE);
  if (closeAt < 0) return { clean: value, slotId: '' };
  const openAt = value.lastIndexOf(TRANSLATION_SLOT_OPEN, closeAt);
  if (openAt < 0) return { clean: value, slotId: '' };
  const id = value.slice(openAt + 1, closeAt).trim();
  if (!id || id.length > 64) return { clean: value, slotId: '' };
  const before = value.slice(0, openAt);
  const after = value.slice(closeAt + 1);
  if (after.trim().length > 0) return { clean: value, slotId: '' };
  const cleanBefore = before.endsWith(' ') ? before.slice(0, -1) : before;
  return { clean: cleanBefore + after, slotId: id };
}

export function buildTranslatedMarkdown(
  blocks: readonly ReplyTranslationBlock[] | null,
  suffix: string,
  states: ReadonlyMap<string, ReplyTranslationBlockState>,
  running: boolean,
  whole?: string
): string {
  if (whole !== undefined) return whole;
  if (!blocks) return '';
  const settled = !running;
  let out = '';
  for (let i = 0; i < blocks.length; i++) {
    const b = blocks[i];
    const st = states.get(b.id);
    if (st && st.ended) {
      out += b.prefix + (st.kept || !st.text ? b.source : inPlaceBlockText(b, st.text));
      continue;
    }
    if (settled) {
      out += b.prefix + b.source;
      continue;
    }
    if (st && st.text) {
      out += b.prefix + inPlaceBlockText(b, st.text);
    }
    return out;
  }
  return out + suffix;
}

export function buildCopiedBilingualText(
  blocks: readonly ReplyTranslationBlock[] | null,
  suffix: string,
  states: ReadonlyMap<string, ReplyTranslationBlockState>,
  fallbackText: string
): string {
  if (!blocks) return fallbackText;
  let out = '';
  for (let i = 0; i < blocks.length; i++) {
    const b = blocks[i];
    out += b.prefix + b.source;
    const st = states.get(b.id);
    if (!st || !st.ended || st.kept || !st.text) continue;
    if (b.kind === 'cell') {
      out += '<br>' + st.text;
    } else {
      out += '\n' + (b.cont || '') + inPlaceBlockText(b, st.text);
    }
  }
  return out + suffix;
}

/**
 * Produces clean speech text of the translated blocks for Read Aloud in the target language.
 * Reads only translated (non-kept) blocks separated by blank lines so code/untranslated blocks
 * aren't read aloud verbatim, falling back to `whole` (legacy hub) or `fallbackText`.
 */
export function buildSpeakableTranslatedText(
  blocks: readonly ReplyTranslationBlock[] | null,
  _suffix: string,
  states: ReadonlyMap<string, ReplyTranslationBlockState>,
  whole?: string,
  fallbackText: string = ''
): string {
  if (whole !== undefined && whole.trim()) return whole.trim();
  if (!blocks || blocks.length === 0) return fallbackText;
  const spoken: string[] = [];
  for (let i = 0; i < blocks.length; i++) {
    const st = states.get(blocks[i].id);
    if (!st || st.kept) continue;
    const part = st.text.trim();
    if (part) spoken.push(part);
  }
  return spoken.length > 0 ? spoken.join('\n\n') : fallbackText;
}

function readFailureCode(err: Object): string {
  if (err && typeof err === 'object') {
    const rec = err as Record<string, Object>;
    if (typeof rec['code'] === 'string' && rec['code']) return rec['code'] as string;
  }
  if (err instanceof Error && err.message) return err.message;
  return 'translation_failed';
}

function readFailureStatus(err: Object): number {
  if (err && typeof err === 'object') {
    const rec = err as Record<string, Object>;
    if (typeof rec['status'] === 'number' && Number.isFinite(rec['status'] as number)) {
      return rec['status'] as number;
    }
  }
  return 0;
}

function readFailureRetryAfter(err: Object): number | undefined {
  if (err && typeof err === 'object') {
    const rec = err as Record<string, Object>;
    if (typeof rec['retry_after'] === 'number' && Number.isFinite(rec['retry_after'] as number)) {
      return rec['retry_after'] as number;
    }
    if (typeof rec['retryAfter'] === 'number' && Number.isFinite(rec['retryAfter'] as number)) {
      return rec['retryAfter'] as number;
    }
  }
  return undefined;
}

function readFailureMessage(err: Object): string {
  if (err && typeof err === 'object') {
    const rec = err as Record<string, Object>;
    if (typeof rec['userMessage'] === 'string' && (rec['userMessage'] as string).trim()) {
      return (rec['userMessage'] as string).trim();
    }
  }
  if (err instanceof Error && err.message && !/^[a-z0-9_]+$/.test(err.message)) {
    return err.message;
  }
  return '';
}

function defaultSleep(ms: number): Promise<void> {
  return new Promise<void>((resolve) => {
    setTimeout(resolve, ms);
  });
}

interface ActiveRun {
  id: string;
  cancelled: boolean;
  seq: number;
}

/**
 * Streaming reply translation state machine (`POST /api/v1/translate/message`).
 * Zero ArkUI dependencies so it can be unit tested directly in Node and wrapped by `@ObservedV2` in ArkTS.
 */
export class ReplyTranslationController {
  readonly text: string;
  readonly target: string;
  private readonly transport: ReplyTranslationTransport;
  private readonly onUpdate: (snapshot: ReplyTranslationSnapshot) => void;

  phase: ReplyTranslationPhase = 'idle';
  blocks: readonly ReplyTranslationBlock[] | null = null;
  suffix: string = '';
  whole: string | undefined = undefined;
  error: string = '';
  notice: string = '';
  noticeCode: string = '';
  shown: boolean = false;
  mode: ReplyTranslationMode = 'bilingual';
  version: number = 0;

  private readonly slots: Map<string, ReplyTranslationBlockState> = new Map<string, ReplyTranslationBlockState>();
  private everShown: boolean = false;
  private activeRun: ActiveRun | undefined = undefined;
  private runSeq: number = 0;
  private viewCount: number = 0;
  private detachTimer: number = -1;
  private resumable: boolean = false;
  private busyRetried: boolean = false;
  private goneRestarts: number = 0;
  private readonly getDefaultMode: () => ReplyTranslationMode;
  private readonly detachGraceMs: number;

  constructor(
    text: string,
    target: string,
    transport: ReplyTranslationTransport,
    onUpdate: (snapshot: ReplyTranslationSnapshot) => void = () => {},
    getDefaultMode: () => ReplyTranslationMode = (): ReplyTranslationMode => 'bilingual',
    detachGraceMs: number = DETACH_GRACE_MS
  ) {
    this.text = text;
    this.target = target;
    this.transport = transport;
    this.onUpdate = onUpdate;
    this.getDefaultMode = getDefaultMode;
    this.detachGraceMs = detachGraceMs;
  }

  get running(): boolean {
    return this.phase === 'starting' || this.phase === 'streaming';
  }

  get hasText(): boolean {
    if (this.whole !== undefined) return true;
    for (const st of this.slots.values()) {
      if (st.text.length > 0) return true;
    }
    return this.blocks !== null && this.phase === 'done';
  }

  get visible(): boolean {
    return this.shown && (this.blocks !== null || this.whole !== undefined) && !(this.phase === 'failed' && !this.hasText);
  }

  get layoutMatches(): boolean {
    return layoutMatchesSource(this.text, this.blocks, this.suffix);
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
    if (this.whole !== undefined && this.whole.trim().length > 0) return true;
    for (const st of this.slots.values()) {
      if (!st.kept && st.text.trim().length > 0) return true;
    }
    return false;
  }

  slotState(id: string): ReplyTranslationBlockState {
    let st = this.slots.get(id);
    if (!st) {
      st = { text: '', ended: false, kept: false };
      this.slots.set(id, st);
    }
    return st;
  }

  snapshot(): ReplyTranslationSnapshot {
    return {
      phase: this.phase,
      blocks: this.blocks,
      suffix: this.suffix,
      whole: this.whole,
      error: this.error,
      notice: this.notice,
      noticeCode: this.noticeCode,
      shown: this.shown,
      mode: this.mode,
      version: this.version,
      slots: this.slots
    };
  }

  private emit(): void {
    this.version++;
    this.onUpdate(this.snapshot());
  }

  setMode(next: ReplyTranslationMode): void {
    if (next === this.mode) return;
    this.mode = next;
    this.emit();
  }

  show(): void {
    if (!this.everShown) {
      this.mode = this.getDefaultMode();
    }
    this.everShown = true;
    this.shown = true;
    this.error = '';
    if (this.phase !== 'done' && !this.running) {
      this.startRun(false);
    } else {
      this.emit();
    }
  }

  hide(): void {
    this.shown = false;
    this.resumable = false;
    if (this.running) {
      this.stop(false);
    } else {
      this.emit();
    }
  }

  retry(): void {
    this.shown = true;
    this.everShown = true;
    this.error = '';
    this.goneRestarts = 0;
    this.startRun(false);
  }

  attach(): () => void {
    this.viewCount++;
    if (this.detachTimer !== -1) {
      clearTimeout(this.detachTimer);
      this.detachTimer = -1;
    }
    if (this.viewCount === 1 && this.shown && this.resumable && this.phase === 'stopped') {
      this.startRun(false);
    }
    let attached = true;
    return (): void => {
      if (!attached) return;
      attached = false;
      this.viewCount = Math.max(0, this.viewCount - 1);
      if (this.viewCount > 0 || !this.running) return;
      if (this.detachGraceMs <= 0) {
        if (this.viewCount === 0 && this.running) this.stop(true);
        return;
      }
      this.detachTimer = setTimeout(() => {
        this.detachTimer = -1;
        if (this.viewCount === 0 && this.running) this.stop(true);
      }, this.detachGraceMs) as number;
    };
  }

  pause(): void {
    if (this.running) this.stop(true);
  }

  resume(): void {
    if (this.viewCount > 0 && this.shown && this.resumable && this.phase === 'stopped') {
      this.startRun(false);
    }
  }

  stop(resumable: boolean = false): void {
    if (this.detachTimer !== -1) {
      clearTimeout(this.detachTimer);
      this.detachTimer = -1;
    }
    const current = this.activeRun;
    this.activeRun = undefined;
    if (current) {
      current.cancelled = true;
      if (current.id) {
        this.transport.cancel(current.id).catch(() => {});
      }
    }
    this.dropPartial();
    if (this.running) {
      this.phase = 'stopped';
    }
    this.resumable = resumable;
    this.notice = '';
    this.noticeCode = '';
    this.emit();
  }

  copiedText(): string {
    if (this.whole !== undefined) return this.whole;
    if (!this.blocks) return this.text;
    if (this.inPlace) {
      return buildTranslatedMarkdown(this.blocks, this.suffix, this.slots, this.running, this.whole);
    }
    return buildCopiedBilingualText(this.blocks, this.suffix, this.slots, this.text);
  }

  translatedMarkdown(): string {
    return buildTranslatedMarkdown(this.blocks, this.suffix, this.slots, this.running, this.whole);
  }

  bilingualMarkdown(): string {
    return bilingualSlottedMarkdown(this.blocks, this.suffix);
  }

  speakableText(): string {
    return buildSpeakableTranslatedText(this.blocks, this.suffix, this.slots, this.whole, this.text);
  }

  private dropPartial(): void {
    for (const st of this.slots.values()) {
      if (!st.ended && st.text) {
        st.text = '';
      }
    }
  }

  private startRun(busyRetried: boolean): void {
    if (this.detachTimer !== -1) {
      clearTimeout(this.detachTimer);
      this.detachTimer = -1;
    }
    if (this.activeRun) {
      this.activeRun.cancelled = true;
      if (this.activeRun.id) {
        this.transport.cancel(this.activeRun.id).catch(() => {});
      }
    }
    const run: ActiveRun = { id: '', cancelled: false, seq: ++this.runSeq };
    this.activeRun = run;
    this.dropPartial();
    this.phase = 'starting';
    this.error = '';
    this.notice = '';
    this.noticeCode = '';
    this.resumable = false;
    this.busyRetried = busyRetried;
    this.emit();
    void this.drive(run);
  }

  private isLive(run: ActiveRun): boolean {
    return this.activeRun === run && !run.cancelled;
  }

  private async sleepMs(ms: number): Promise<void> {
    if (ms <= 0) return;
    if (this.transport.sleep) {
      await this.transport.sleep(ms);
    } else {
      await defaultSleep(ms);
    }
  }

  private async drive(run: ActiveRun): Promise<void> {
    try {
      let answer = await this.transport.start(this.text, this.target);
      if (!this.isLive(run)) {
        if (answer.id) {
          this.transport.cancel(answer.id).catch(() => {});
        }
        return;
      }
      if (!answer.id) {
        const whole = typeof answer.text === 'string' ? answer.text : '';
        if (!whole.trim()) {
          await this.failRun(run, { type: 'error', code: 'translation_failed', error: 'translation_failed' });
          return;
        }
        this.whole = whole;
        this.finishRun(run);
        return;
      }
      run.id = answer.id;
      let cursor = 0;
      let pollFailures = 0;
      while (this.isLive(run)) {
        if (typeof answer.next === 'number' && Number.isFinite(answer.next)) {
          cursor = answer.next;
        }
        const terminal = this.applyEvents(answer.events || []);
        if (terminal) {
          if (terminal.type === 'done') {
            this.finishRun(run);
            return;
          }
          await this.failRun(run, terminal);
          return;
        }
        try {
          answer = await this.transport.poll(run.id, cursor);
          if (!this.isLive(run)) return;
          pollFailures = 0;
          if (answer.events && answer.events.length > 0) {
            this.goneRestarts = 0;
          }
        } catch (err) {
          if (!this.isLive(run)) return;
          const code = readFailureCode(err as Object);
          const status = readFailureStatus(err as Object);
          if (code === 'translation_gone' || status === 404) {
            if (this.goneRestarts < MAX_GONE_RESTARTS) {
              this.goneRestarts++;
              this.startRun(this.busyRetried);
              return;
            }
            await this.failRun(run, { type: 'error', code: 'translation_gone', error: 'translation_gone' });
            return;
          }
          if (status >= 400 && status < 500 || ['model_busy', 'model_quota', 'model_refused', 'internal', 'cancelled'].includes(code)) {
            await this.failRun(run, {
              type: 'error',
              code: code,
              error: readFailureMessage(err as Object) || code,
              retry_after: readFailureRetryAfter(err as Object)
            });
            return;
          }
          pollFailures++;
          if (pollFailures > POLL_RETRIES) {
            await this.failRun(run, {
              type: 'error',
              code: code,
              error: readFailureMessage(err as Object) || code
            });
            return;
          }
          await this.sleepMs(300 * pollFailures);
          if (!this.isLive(run)) return;
          answer = { id: run.id, events: [], next: cursor };
        }
      }
    } catch (err) {
      if (!this.isLive(run)) return;
      const code = readFailureCode(err as Object);
      await this.failRun(run, {
        type: 'error',
        code: code,
        error: readFailureMessage(err as Object) || code,
        retry_after: readFailureRetryAfter(err as Object)
      });
    }
  }

  /** Apply a batch of stream events; returns the terminal `done` or `error` event if reached. */
  applyEvents(events: readonly ReplyTranslationEvent[]): ReplyTranslationEvent | undefined {
    let terminal: ReplyTranslationEvent | undefined = undefined;
    for (let i = 0; i < events.length; i++) {
      const ev = events[i];
      if (ev.type === 'start') {
        const nextBlocks = ev.blocks ? ev.blocks.slice() : [];
        const nextSuffix = ev.suffix || '';
        if (!sameTranslationLayout(this.blocks, this.suffix, nextBlocks, nextSuffix)) {
          const prevById = new Map<string, ReplyTranslationBlock>();
          if (this.blocks) {
            for (let j = 0; j < this.blocks.length; j++) {
              prevById.set(this.blocks[j].id, this.blocks[j]);
            }
          }
          const nextById = new Map<string, ReplyTranslationBlock>();
          for (let j = 0; j < nextBlocks.length; j++) {
            nextById.set(nextBlocks[j].id, nextBlocks[j]);
          }
          for (const id of Array.from(this.slots.keys())) {
            const nextBlock = nextById.get(id);
            const prevBlock = prevById.get(id);
            const blockChanged =
              !nextBlock ||
              (prevBlock !== undefined && (
                prevBlock.kind !== nextBlock.kind ||
                prevBlock.prefix !== nextBlock.prefix ||
                prevBlock.source !== nextBlock.source ||
                (prevBlock.cont || '') !== (nextBlock.cont || '')
              ));
            if (blockChanged) {
              this.slots.delete(id);
            }
          }
        }
        this.blocks = nextBlocks;
        this.suffix = nextSuffix;
        this.phase = 'streaming';
      } else if (ev.type === 'delta') {
        if (ev.id) {
          const st = this.slotState(ev.id);
          if (!st.ended) {
            st.text += ev.text || '';
          }
        }
        this.notice = '';
        this.noticeCode = '';
      } else if (ev.type === 'end') {
        if (ev.id) {
          const st = this.slotState(ev.id);
          const kept = ev.kept === true;
          st.ended = true;
          st.kept = kept;
          st.text = kept ? '' : (ev.text || '');
        }
        this.notice = '';
        this.noticeCode = '';
      } else if (ev.type === 'wait') {
        this.noticeCode = ev.code || '';
        this.notice = ev.error || ev.code || '';
      } else if (ev.type === 'done' || ev.type === 'error') {
        terminal = ev;
        break;
      }
    }
    if (events.length > 0) {
      this.emit();
    }
    return terminal;
  }

  private finishRun(run: ActiveRun): void {
    if (this.activeRun === run) {
      this.activeRun = undefined;
    }
    this.phase = 'done';
    this.notice = '';
    this.noticeCode = '';
    this.error = '';
    this.goneRestarts = 0;
    this.emit();
  }

  private async failRun(run: ActiveRun, ev: ReplyTranslationEvent): Promise<void> {
    if (!this.isLive(run)) return;
    if (ev.code === 'cancelled') {
      if (this.activeRun === run) {
        this.activeRun = undefined;
      }
      this.dropPartial();
      if (this.running) {
        this.phase = 'stopped';
      }
      this.notice = '';
      this.noticeCode = '';
      this.emit();
      return;
    }
    this.dropPartial();
    const waitSeconds = ev.code === 'model_busy' ? ev.retry_after : undefined;
    if (
      waitSeconds !== undefined &&
      Number.isFinite(waitSeconds) &&
      waitSeconds >= 0 &&
      waitSeconds <= BUSY_RETRY_MOST_SECONDS &&
      !this.busyRetried
    ) {
      this.busyRetried = true;
      this.noticeCode = ev.code || 'model_busy';
      this.notice = ev.error || ev.code || '';
      this.phase = 'starting';
      this.emit();
      await this.sleepMs(waitSeconds * 1000);
      if (!this.isLive(run)) return;
      this.startRun(true);
      return;
    }
    if (this.activeRun === run) {
      this.activeRun = undefined;
    }
    this.phase = 'failed';
    this.notice = '';
    this.noticeCode = '';
    const msg = (ev.error || '').trim();
    this.error = msg || ev.code || 'translation_failed';
    this.emit();
  }
}
