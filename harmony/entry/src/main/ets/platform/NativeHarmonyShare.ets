import { validHandoffFiles } from './ShareFileAccess';
import { harmonyShare, systemShare } from '@kit.ShareKit';
import { UIContext, window } from '@kit.ArkUI';
import {
  MAX_HARMONY_SHARE_RECORDS,
  canonicalHarmonyShareUriKey,
  containsSensitiveShareData,
  isSafeHarmonyShareFileUri,
  sanitizeShareText,
  sanitizeShareTitle,
  sanitizeShareUrl,
  sanitizeShareUtd
} from '../core/HarmonySharePayload';
import type { ShareBundlePayload } from '../core/HarmonySharePayload';

export interface HarmonyShareOutcome {
  data?: systemShare.SharedData;
  clarifyMessage?: string;
}

export type HarmonyShareProvider = () => Promise<HarmonyShareOutcome>;

interface RegisteredProvider {
  id: string;
  windowId: number;
  provider: HarmonyShareProvider;
}

interface HostAppInfo {
  name?: string;
}

interface HostContextWithAppInfo {
  applicationInfo?: HostAppInfo;
  cacheDir?: string;
  filesDir?: string;
}

class WindowShareListeners {
  readonly windowId: number;
  readonly onKnock: (target: harmonyShare.SharableTarget) => void;
  readonly onGesture: (target: harmonyShare.SharableTarget) => void;
  readonly knockBound: boolean;
  readonly gestureBound: boolean;

  constructor(
    windowId: number,
    onKnock: (target: harmonyShare.SharableTarget) => void,
    onGesture: (target: harmonyShare.SharableTarget) => void,
    knockBound: boolean,
    gestureBound: boolean
  ) {
    this.windowId = windowId;
    this.onKnock = onKnock;
    this.onGesture = onGesture;
    this.knockBound = knockBound;
    this.gestureBound = gestureBound;
  }
}

class NativeHarmonyShareController {
  private providers: RegisteredProvider[] = [];
  private listeners: Map<number, WindowShareListeners> = new Map();
  private suspended: boolean = false;
  private globalGeneration: number = 0;
  private windowGenerations: Map<number, number> = new Map();
  private appBundleName: string = '';
  private roots: string[] = [];

  private isSupported(): boolean {
    try {
      return canIUse('SystemCapability.Collaboration.HarmonyShare');
    } catch (_) {
      return false;
    }
  }

  getAppBundleName(): string {
    return this.appBundleName;
  }

  setAppBundleName(name: string): void {
    this.appBundleName = (name || '').trim();
  }

  validateFiles(uris: string[], bundle: string): boolean {
    if (!uris.length) return true;
    const roots = bundle === this.appBundleName ? this.roots : [];
    return validHandoffFiles(uris, bundle, roots, true);
  }

  resolveWindowId(uiContext: UIContext | undefined): number {
    if (!uiContext) return -1;
    try {
      const host = uiContext.getHostContext() as HostContextWithAppInfo | undefined;
      if (host?.applicationInfo?.name) {
        this.appBundleName = host.applicationInfo.name.trim();
        this.roots = [host.cacheDir || '', host.filesDir || ''];
      }
    } catch (_) {}
    try {
      const name = uiContext.getWindowName();
      if (!name) return -1;
      const win = window.findWindow(name);
      const id = win.getWindowProperties().id;
      return typeof id === 'number' && Number.isFinite(id) && id > 0 ? id : -1;
    } catch (_) {
      return -1;
    }
  }

  register(id: string, windowId: number, provider: HarmonyShareProvider): void {
    if (!id || !Number.isSafeInteger(windowId) || windowId <= 0 || !this.isSupported()) return;
    const previous = this.providers.find((item: RegisteredProvider) => item.id === id);
    this.windowGenerations.set(windowId, (this.windowGenerations.get(windowId) || 0) + 1);
    this.providers = this.providers.filter((item: RegisteredProvider) => item.id !== id);
    this.providers.push({ id: id, windowId: windowId, provider: provider });
    if (previous && previous.windowId !== windowId) {
      this.windowGenerations.set(previous.windowId, (this.windowGenerations.get(previous.windowId) || 0) + 1);
      const oldStillUsed = this.providers.some((item: RegisteredProvider) => item.windowId === previous.windowId);
      if (!oldStillUsed) {
        this.removeWindowListener(previous.windowId);
      }
    }
    if (!this.suspended) {
      this.ensureWindowListener(windowId);
    }
  }

  unregister(id: string): void {
    const existing = this.providers.find((item: RegisteredProvider) => item.id === id);
    if (!existing) return;
    this.windowGenerations.set(existing.windowId, (this.windowGenerations.get(existing.windowId) || 0) + 1);
    this.providers = this.providers.filter((item: RegisteredProvider) => item.id !== id);
    const stillUsed = this.providers.some((item: RegisteredProvider) => item.windowId === existing.windowId);
    if (!stillUsed) {
      this.removeWindowListener(existing.windowId);
    }
  }

  suspend(): void {
    this.globalGeneration++;
    this.suspended = true;
    const ids = Array.from(this.listeners.keys());
    for (let i = 0; i < ids.length; i++) {
      this.removeWindowListener(ids[i]);
    }
  }

  resume(): void {
    this.globalGeneration++;
    this.suspended = false;
    if (!this.isSupported()) return;
    for (let i = 0; i < this.providers.length; i++) {
      this.ensureWindowListener(this.providers[i].windowId);
    }
  }

  unregisterAll(): void {
    this.globalGeneration++;
    this.windowGenerations.clear();
    this.appBundleName = '';
    this.roots = [];
    this.suspended = false;
    this.providers = [];
    const ids = Array.from(this.listeners.keys());
    for (let i = 0; i < ids.length; i++) {
      this.removeWindowListener(ids[i]);
    }
  }

  providerCount(): number {
    return this.providers.length;
  }

  listenerCount(): number {
    return this.listeners.size;
  }

  private topProviderForWindow(windowId: number): RegisteredProvider | undefined {
    for (let i = this.providers.length - 1; i >= 0; i--) {
      if (this.providers[i].windowId === windowId) {
        return this.providers[i];
      }
    }
    return undefined;
  }

  private ensureWindowListener(windowId: number): void {
    if (this.listeners.has(windowId)) return;
    const handler = (target: harmonyShare.SharableTarget): void => {
      // A callback already queued by the OS can arrive after off(), even after resume.
      if (this.suspended || !this.isSupported() || this.listeners.get(windowId)?.onKnock !== handler) {
        void this.clarifyOrReject(target, '');
        return;
      }
      void this.handleShareTarget(windowId, target);
    };
    let knockBound = false;
    let gestureBound = false;
    try {
      harmonyShare.on('knockShare', { windowId: windowId, sendOnly: false }, handler);
      knockBound = true;
    } catch (_) {}
    try {
      harmonyShare.on('gesturesShare', { windowId: windowId, sendOnly: false }, handler);
      gestureBound = true;
    } catch (_) {}
    if (knockBound || gestureBound) {
      const entry = new WindowShareListeners(windowId, handler, handler, knockBound, gestureBound);
      this.listeners.set(windowId, entry);
    }
  }

  private removeWindowListener(windowId: number): void {
    const entry = this.listeners.get(windowId);
    if (!entry) return;
    this.listeners.delete(windowId);
    if (entry.knockBound) {
      try {
        harmonyShare.off('knockShare', { windowId: windowId }, entry.onKnock);
      } catch (_) {}
    }
    if (entry.gestureBound) {
      try {
        harmonyShare.off('gesturesShare', { windowId: windowId }, entry.onGesture);
      } catch (_) {}
    }
  }

  private async handleShareTarget(windowId: number, target: harmonyShare.SharableTarget): Promise<void> {
    const globalGen = this.globalGeneration;
    const winGen = this.windowGenerations.get(windowId) || 0;
    const active = this.topProviderForWindow(windowId);
    if (!active) {
      await this.clarifyOrReject(target, '');
      return;
    }
    try {
      const outcome = await active.provider();
      if (
        globalGen !== this.globalGeneration ||
        (this.windowGenerations.get(windowId) || 0) !== winGen ||
        this.suspended || !this.isSupported() ||
        this.topProviderForWindow(windowId) !== active
      ) {
        await this.clarifyOrReject(target, '');
        return;
      }
      if (outcome.data) {
        await target.share(outcome.data);
        return;
      }
      await this.clarifyOrReject(target, outcome.clarifyMessage || '');
    } catch (_) {
      await this.clarifyOrReject(target, '');
    }
  }

  private async clarifyOrReject(target: harmonyShare.SharableTarget, message: string): Promise<void> {
    if (message) {
      try {
        await target.clarifyNonShare({ message: message });
        return;
      } catch (_) {}
    }
    try {
      await target.reject(harmonyShare.SharableErrorCode.NO_CONTENT_ERROR);
    } catch (_) {}
  }
}

function canBuildSharedData(): boolean {
  try {
    return canIUse('SystemCapability.Collaboration.SystemShare');
  } catch (_) {
    return false;
  }
}

export function buildTextSharedData(title: string, text: string): systemShare.SharedData | undefined {
  if (!canBuildSharedData() || containsSensitiveShareData(title || '')) return undefined;
  const safeText = sanitizeShareText(text);
  if (!safeText) return undefined;
  try {
    return new systemShare.SharedData({
      utd: 'general.plain-text',
      content: safeText,
      title: sanitizeShareTitle(title)
    });
  } catch (_) {
    return undefined;
  }
}

export function buildFileSharedData(
  utd: string,
  fileUriString: string,
  title: string,
  description: string = '',
  allowedBundleName: string = ''
): systemShare.SharedData | undefined {
  const safeUtd = sanitizeShareUtd(utd);
  const safeUri = fileUriString;
  const effectiveBundle = allowedBundleName || nativeHarmonyShare.getAppBundleName();
  if (!safeUtd || !isSafeHarmonyShareFileUri(safeUri, effectiveBundle)) return undefined;
  if (!canBuildSharedData() || containsSensitiveShareData(title || '')) return undefined;
  if (description && containsSensitiveShareData(description)) return undefined;
  if (!nativeHarmonyShare.validateFiles([safeUri], effectiveBundle)) return undefined;
  try {
    return new systemShare.SharedData({
      utd: safeUtd,
      uri: safeUri,
      title: sanitizeShareTitle(title),
      description: description ? sanitizeShareText(description) : undefined
    });
  } catch (_) {
    return undefined;
  }
}

export function buildMultiRecordSharedData(
  bundle: ShareBundlePayload,
  allowedBundleName: string = ''
): systemShare.SharedData | undefined {
  if (!canBuildSharedData() || !bundle || bundle.blockedReason !== '' || bundle.droppedCount !== 0 ||
    !Array.isArray(bundle.records) || !bundle.records.length || bundle.records.length > MAX_HARMONY_SHARE_RECORDS) {
    return undefined;
  }
  try {
    const effectiveBundle = allowedBundleName || nativeHarmonyShare.getAppBundleName();
    const safeRecords: systemShare.SharedRecord[] = [];
    const seen = new Set<string>();
    const files: string[] = [];
    for (const rec of bundle.records) {
      const title = rec.title || bundle.title;
      if (containsSensitiveShareData(title)) return undefined;
      if (rec.kind === 'text') {
        const text = sanitizeShareText(rec.text);
        if (!text || sanitizeShareUtd(rec.utd) !== 'general.plain-text') return undefined;
        safeRecords.push({ utd: 'general.plain-text', content: text, title: sanitizeShareTitle(title) });
      } else if (rec.kind === 'url') {
        const url = sanitizeShareUrl(rec.uri);
        if (!url || rec.utd !== 'general.hyperlink') return undefined;
        safeRecords.push({ utd: 'general.hyperlink', content: url, title: sanitizeShareTitle(title) });
      } else if (rec.kind === 'file') {
        const utd = sanitizeShareUtd(rec.utd);
        if (!utd || !isSafeHarmonyShareFileUri(rec.uri, effectiveBundle) || containsSensitiveShareData(rec.description)) return undefined;
        const key = canonicalHarmonyShareUriKey(rec.uri);
        if (!key || seen.has(key)) return undefined;
        seen.add(key);
        files.push(rec.uri);
        safeRecords.push({ utd: utd, uri: rec.uri, title: sanitizeShareTitle(title),
          description: rec.description ? sanitizeShareText(rec.description) : undefined });
      } else return undefined;
    }
    if (!nativeHarmonyShare.validateFiles(files, effectiveBundle)) return undefined;
    const shared = new systemShare.SharedData(safeRecords[0]);
    for (let i = 1; i < safeRecords.length; i++) shared.addRecord(safeRecords[i]);
    return shared;
  } catch (_) {
    return undefined;
  }
}

export const nativeHarmonyShare: NativeHarmonyShareController = new NativeHarmonyShareController();
