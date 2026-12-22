import type { common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { pasteboard } from '@kit.BasicServicesKit';
import type { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import type {
  ClipboardMachineTarget,
  ClipboardOfferBannerState,
  ClipboardPatternKind
} from '../core/ClipboardOffer';
import {
  CLIPBOARD_OFFER_ENABLED_KEY,
  CLIPBOARD_OFFER_LAST_MACHINE_KEY,
  CLIPBOARD_OFFER_PREFS_NAME,
  CLIPBOARD_OFFER_SEEN_COUNT_KEY,
  createClipboardOfferState,
  selectClipboardTarget,
  shouldOfferClipboard
} from '../core/ClipboardOffer';
import { inferInlinePasteKindFromMimeTypes } from '../core/ComposerPastePrompt';
import type { InlinePasteKind } from '../core/ComposerPastePrompt';

function safePasteboardCapable(): boolean {
  try {
    return canIUse('SystemCapability.MiscServices.Pasteboard');
  } catch (_) {
    return false;
  }
}

function mapDetectedPatterns(raw: pasteboard.Pattern[]): ClipboardPatternKind[] {
  const out: ClipboardPatternKind[] = [];
  for (const p of raw || []) {
    if (p === pasteboard.Pattern.URL && !out.includes('url')) out.push('url');
    else if (p === pasteboard.Pattern.HTTP_URL && !out.includes('http_url')) out.push('http_url');
    else if (p === pasteboard.Pattern.EMAIL_ADDRESS && !out.includes('email')) out.push('email');
    else if (p === pasteboard.Pattern.NUMBER && !out.includes('number')) out.push('number');
    else if (p === pasteboard.Pattern.FLIGHT_NUMBER && !out.includes('flight_number')) out.push('flight_number');
  }
  return out;
}

function extractClipboardMachines(rows: ResourceRow[]): ClipboardMachineTarget[] {
  const out: ClipboardMachineTarget[] = [];
  for (const row of rows) {
    const data = row.data();
    const id = row.id || Wire.text(data, 'id');
    if (!id) continue;
    const online = Wire.bool(data, 'online') || row.state === 'online' || row.state === 'connected';
    const pending = Wire.bool(data, 'pending') || Wire.bool(data, 'is_pending');
    const clipObj = Wire.object(data, 'clipboard');
    const clipboardUsable = Wire.bool(clipObj, 'usable') || Wire.bool(clipObj, 'enabled');
    out.push({
      id: id,
      name: row.title || Wire.text(data, 'name') || id,
      path: Wire.text(data, 'path') || id,
      online: online,
      pending: pending,
      clipboardUsable: clipboardUsable
    });
  }
  return out;
}

export interface RawInlinePastePayload {
  readonly text: string;
  readonly uri: string;
  readonly pixelMap: Object | undefined;
}

interface PasteboardMetadataBridge {
  hasDataSync?: () => boolean;
  getMimeTypes?: () => string[];
}

interface PasteDataImageBridge {
  getPrimaryPixelMap?: () => Object | undefined;
  getPrimaryUri?: () => string;
}

@ObservedV2
export class NativeClipboardOfferWatcher {
  @Trace enabled: boolean = false;
  @Trace activeOffer: ClipboardOfferBannerState | undefined = undefined;
  @Trace busy: boolean = false;
  @Trace inlineComposerFocused: boolean = false;
  @Trace inlineKind: InlinePasteKind | undefined = undefined;
  @Trace inlineChangeCount: number = -1;
  @Trace inlineConsumedCount: number = -1;
  private context: common.Context | undefined = undefined;
  private seenChangeCount: number | undefined = undefined;
  private lastMachinePath: string = '';
  private away: boolean = true;
  private loaded: boolean = false;
  private checkGeneration: number = 0;
  private inlineGeneration: number = 0;

  async initialize(context: common.Context | undefined): Promise<void> {
    this.context = context;
    if (!context) return;
    try {
      const store = await preferences.getPreferences(context, CLIPBOARD_OFFER_PREFS_NAME);
      const rawEnabled = store.getSync(CLIPBOARD_OFFER_ENABLED_KEY, false);
      this.enabled = rawEnabled === true;
      const rawSeen = store.getSync(CLIPBOARD_OFFER_SEEN_COUNT_KEY, -1);
      this.seenChangeCount = typeof rawSeen === 'number' && rawSeen >= 0 ? rawSeen : undefined;
      const rawMachine = store.getSync(CLIPBOARD_OFFER_LAST_MACHINE_KEY, '');
      this.lastMachinePath = typeof rawMachine === 'string' ? rawMachine : '';
      this.loaded = true;
    } catch (_) {
      this.loaded = true;
    }
  }

  async setEnabled(context: common.Context | undefined, next: boolean): Promise<void> {
    if (context) this.context = context;
    this.enabled = next;
    if (!next) this.activeOffer = undefined;
    if (this.context) {
      try {
        const store = await preferences.getPreferences(this.context, CLIPBOARD_OFFER_PREFS_NAME);
        store.putSync(CLIPBOARD_OFFER_ENABLED_KEY, next);
        if (next && safePasteboardCapable()) {
          const nowCount = pasteboard.getSystemPasteboard().getChangeCount();
          this.seenChangeCount = nowCount;
          store.putSync(CLIPBOARD_OFFER_SEEN_COUNT_KEY, nowCount);
        }
        await store.flush();
      } catch (_) { }
    }
  }

  private async persistSeen(count: number): Promise<void> {
    this.seenChangeCount = count;
    if (!this.context) return;
    try {
      const store = await preferences.getPreferences(this.context, CLIPBOARD_OFFER_PREFS_NAME);
      store.putSync(CLIPBOARD_OFFER_SEEN_COUNT_KEY, count);
      await store.flush();
    } catch (_) { }
  }

  private async persistLastMachine(path: string): Promise<void> {
    this.lastMachinePath = path;
    if (!this.context) return;
    try {
      const store = await preferences.getPreferences(this.context, CLIPBOARD_OFFER_PREFS_NAME);
      store.putSync(CLIPBOARD_OFFER_LAST_MACHINE_KEY, path);
      await store.flush();
    } catch (_) { }
  }

  /** Record current pasteboard changeCount when leaving foreground and dismiss any stale offer. */
  onBackground(): void {
    this.away = true;
    this.activeOffer = undefined;
    this.checkGeneration++;
    this.inlineGeneration++;
    if (!safePasteboardCapable()) return;
    try {
      const count = pasteboard.getSystemPasteboard().getChangeCount();
      if (count !== this.seenChangeCount) {
        this.persistSeen(count).catch(() => {});
      }
    } catch (_) { }
  }

  /**
   * Called on app foreground return: inspects `changeCount` and `detectPatterns` first
   * (zero privacy dialog unless an actionable pattern changed while away and user taps an action).
   */
  async onForeground(context: common.Context | undefined, model: ClientModel | undefined): Promise<void> {
    if (context && (!this.loaded || this.context !== context)) {
      await this.initialize(context);
    }
    if (!safePasteboardCapable()) {
      this.activeOffer = undefined;
      return;
    }
    const generation = ++this.checkGeneration;
    let board: pasteboard.SystemPasteboard;
    let nowCount: number;
    try {
      board = pasteboard.getSystemPasteboard();
      nowCount = board.getChangeCount();
    } catch (_) {
      this.activeOffer = undefined;
      return;
    }
    if (this.activeOffer && this.activeOffer.changeCount !== nowCount) {
      this.activeOffer = undefined;
    }
    const previousSeen = this.seenChangeCount;
    const wasAway = this.away;
    this.away = false;
    await this.persistSeen(nowCount);
    if (this.inlineComposerFocused) {
      void this.refreshInlineMetadata();
    }

    if (!this.enabled || !wasAway || previousSeen === undefined || previousSeen === nowCount) {
      if (!this.enabled || (this.activeOffer && this.activeOffer.changeCount !== nowCount)) {
        this.activeOffer = undefined;
      }
      return;
    }

    let detected: ClipboardPatternKind[] = [];
    try {
      if (typeof board.detectPatterns === 'function') {
        const wanted: pasteboard.Pattern[] = [
          pasteboard.Pattern.URL,
          pasteboard.Pattern.HTTP_URL,
          pasteboard.Pattern.EMAIL_ADDRESS,
          pasteboard.Pattern.NUMBER,
          pasteboard.Pattern.FLIGHT_NUMBER
        ];
        const matched = await board.detectPatterns(wanted);
        detected = mapDetectedPatterns(matched);
      }
    } catch (_) {
      detected = [];
    }

    if (generation !== this.checkGeneration) return;
    const ok = shouldOfferClipboard({
      enabled: this.enabled,
      away: wasAway,
      seenChangeCount: previousSeen,
      currentChangeCount: nowCount,
      detectedPatterns: detected,
      assistiveActive: false
    });
    if (!ok) {
      this.activeOffer = undefined;
      return;
    }

    const machines = model ? extractClipboardMachines(model.machines) : [];
    const target = selectClipboardTarget(machines, this.lastMachinePath);
    this.activeOffer = createClipboardOfferState(nowCount, detected, target);
  }

  dismiss(): void {
    this.activeOffer = undefined;
  }

  /**
   * Read raw text from pasteboard ONLY after explicit user tap AND ONLY if `changeCount` still
   * matches `expectedChangeCount` so a subsequent sensitive copy (e.g. password) is never exfiltrated.
   */
  async readClipboardTextOnTap(expectedChangeCount?: number): Promise<string> {
    if (!safePasteboardCapable()) return '';
    try {
      const board = pasteboard.getSystemPasteboard();
      if (expectedChangeCount !== undefined && board.getChangeCount() !== expectedChangeCount) {
        this.activeOffer = undefined;
        return '';
      }
      const data = await board.getData();
      if (expectedChangeCount !== undefined && board.getChangeCount() !== expectedChangeCount) {
        this.activeOffer = undefined;
        return '';
      }
      const mime = data.getPrimaryMimeType();
      if (!mime || !mime.includes('text')) return '';
      return (data.getPrimaryText() || '').trim();
    } catch (_) {
      return '';
    }
  }

  async sendOfferToMachine(model: ClientModel): Promise<boolean> {
    const offer = this.activeOffer;
    if (!offer || !offer.machineId || this.busy || !model.connected || model.demo) return false;
    const generation = typeof model.connectionGeneration === 'function' ? model.connectionGeneration() : -1;
    const scope = typeof model.scope === 'function' ? model.scope() : '';
    const profileId = model.profile?.id || '';
    this.busy = true;
    try {
      const text = await this.readClipboardTextOnTap(offer.changeCount);
      if (!text) {
        if (this.activeOffer === offer) this.activeOffer = undefined;
        return false;
      }
      if (
        this.activeOffer !== offer ||
        !model.connected ||
        model.demo ||
        (model.profile?.id || '') !== profileId ||
        (typeof model.owns === 'function' && !model.owns(generation, scope))
      ) {
        if (this.activeOffer === offer) this.activeOffer = undefined;
        return false;
      }
      const repo = model.repo();
      await repo.call(
        '/api/v1/machines/' + encodeURIComponent(offer.machineId) + '/clipboard',
        'PUT',
        Wire.payload(['text'], [text])
      );
      await this.persistLastMachine(offer.machinePath || offer.machineId);
      if (this.activeOffer === offer) this.activeOffer = undefined;
      return true;
    } catch (_) {
      return false;
    } finally {
      this.busy = false;
    }
  }

  async insertOfferIntoChat(): Promise<string> {
    const offer = this.activeOffer;
    if (!offer || this.busy) return '';
    this.busy = true;
    try {
      const text = await this.readClipboardTextOnTap(offer.changeCount);
      if (this.activeOffer !== offer) return '';
      this.activeOffer = undefined;
      return text;
    } finally {
      this.busy = false;
    }
  }

  setInlineComposerFocus(focused: boolean): void {
    this.inlineComposerFocused = focused;
    if (focused) {
      void this.refreshInlineMetadata();
    } else {
      this.inlineGeneration++;
      this.inlineKind = undefined;
    }
  }

  /**
   * Prompt-free passive metadata inspection for empty focused composer paste placeholder.
   * Uses only `getChangeCount`, `hasDataSync`, `getMimeTypes`, and `detectPatterns` without calling `getData()`.
   */
  async refreshInlineMetadata(): Promise<void> {
    const gen = ++this.inlineGeneration;
    if (!safePasteboardCapable()) {
      this.inlineKind = undefined;
      return;
    }
    try {
      const board = pasteboard.getSystemPasteboard();
      const count = board.getChangeCount();
      this.inlineChangeCount = count;
      if (count === this.inlineConsumedCount) {
        this.inlineKind = undefined;
        return;
      }
      const bridge = board as Object as PasteboardMetadataBridge;
      if (typeof bridge.hasDataSync === 'function' && !bridge.hasDataSync()) {
        this.inlineKind = undefined;
        return;
      }
      let nextKind: InlinePasteKind | undefined = undefined;
      if (typeof bridge.getMimeTypes === 'function') {
        try {
          const mimes = bridge.getMimeTypes();
          if (Array.isArray(mimes)) {
            nextKind = inferInlinePasteKindFromMimeTypes(mimes);
          }
        } catch (_) {}
      }
      if (!nextKind && typeof board.detectPatterns === 'function') {
        try {
          const matched = await board.detectPatterns([
            pasteboard.Pattern.URL,
            pasteboard.Pattern.HTTP_URL,
            pasteboard.Pattern.EMAIL_ADDRESS,
            pasteboard.Pattern.NUMBER,
            pasteboard.Pattern.FLIGHT_NUMBER
          ]);
          if (gen !== this.inlineGeneration || count === this.inlineConsumedCount) return;
          if (Array.isArray(matched) && matched.length > 0) {
            nextKind = 'text';
          }
        } catch (_) {}
      }
      if (gen !== this.inlineGeneration || count === this.inlineConsumedCount) return;
      if (!nextKind && this.activeOffer && this.activeOffer.changeCount === count) {
        nextKind = 'text';
      }
      if (!nextKind && typeof bridge.hasDataSync === 'function' && bridge.hasDataSync()) {
        nextKind = 'text';
      }
      this.inlineKind = nextKind;
    } catch (_) {
      if (gen === this.inlineGeneration) {
        this.inlineKind = undefined;
      }
    }
  }

  consumeInlineOffer(): void {
    this.inlineGeneration++;
    if (this.inlineChangeCount >= 0) {
      this.inlineConsumedCount = this.inlineChangeCount;
    }
    this.inlineKind = undefined;
    this.activeOffer = undefined;
  }

  /** Consent-bearing read executed strictly when the user explicitly taps the inline paste prompt. */
  async readInlinePasteOnTap(): Promise<RawInlinePastePayload> {
    this.inlineGeneration++;
    const empty: RawInlinePastePayload = { text: '', uri: '', pixelMap: undefined };
    if (!safePasteboardCapable()) return empty;
    try {
      const board = pasteboard.getSystemPasteboard();
      const currentCount = board.getChangeCount();
      this.inlineConsumedCount = currentCount;
      this.inlineKind = undefined;
      this.activeOffer = undefined;
      const data = await board.getData();
      const bridge = data as Object as PasteDataImageBridge;
      const mime = (data.getPrimaryMimeType() || '').toLowerCase();
      if (typeof bridge.getPrimaryPixelMap === 'function') {
        try {
          const pm = bridge.getPrimaryPixelMap();
          if (pm) return { text: '', uri: '', pixelMap: pm };
        } catch (_) {}
      }
      if ((mime.includes('image') || mime.includes('uri')) && typeof bridge.getPrimaryUri === 'function') {
        try {
          const uri = (bridge.getPrimaryUri() || '').trim();
          if (uri) return { text: '', uri: uri, pixelMap: undefined };
        } catch (_) {}
      }
      const primaryText = (data.getPrimaryText() || '').trim();
      return { text: primaryText, uri: '', pixelMap: undefined };
    } catch (_) {
      return empty;
    }
  }

  resetForTests(): void {
    this.enabled = false;
    this.activeOffer = undefined;
    this.busy = false;
    this.seenChangeCount = undefined;
    this.lastMachinePath = '';
    this.away = true;
    this.loaded = false;
    this.checkGeneration = 0;
    this.inlineGeneration = 0;
    this.inlineComposerFocused = false;
    this.inlineKind = undefined;
    this.inlineChangeCount = -1;
    this.inlineConsumedCount = -1;
  }
}

export const clipboardOfferWatcher: NativeClipboardOfferWatcher = new NativeClipboardOfferWatcher();
