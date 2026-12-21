import { uniformTypeDescriptor } from '@kit.ArkData';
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
}

class WindowShareListeners {
  readonly windowId: number;
  readonly onKnock: (target: harmonyShare.SharableTarget) => void;
  readonly onGesture: (target: harmonyShare.SharableTarget) => void;

  constructor(
    windowId: number,
    onKnock: (target: harmonyShare.SharableTarget) => void,
    onGesture: (target: harmonyShare.SharableTarget) => void
  ) {
    this.windowId = windowId;
    this.onKnock = onKnock;
    this.onGesture = onGesture;
  }
}

class NativeHarmonyShareController {
  private providers: RegisteredProvider[] = [];
  private listeners: Map<number, WindowShareListeners> = new Map();
  private suspended: boolean = false;
  private globalGeneration: number = 0;
  private windowGenerations: Map<number, number> = new Map();
  private appBundleName: string = '';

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

  resolveWindowId(uiContext: UIContext | undefined): number {
    if (!uiContext) return -1;
    try {
      const host = uiContext.getHostContext() as HostContextWithAppInfo | undefined;
      if (host?.applicationInfo?.name) {
        this.appBundleName = host.applicationInfo.name.trim();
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
    if (!id || windowId <= 0 || !this.isSupported()) return;
    this.windowGenerations.set(windowId, (this.windowGenerations.get(windowId) || 0) + 1);
    this.providers = this.providers.filter((item: RegisteredProvider) => item.id !== id);
    this.providers.push({ id: id, windowId: windowId, provider: provider });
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
      void this.handleShareTarget(windowId, target);
    };
    const entry = new WindowShareListeners(windowId, handler, handler);
    try {
      harmonyShare.on('knockShare', { windowId: windowId, sendOnly: false }, entry.onKnock);
      harmonyShare.on('gesturesShare', { windowId: windowId, sendOnly: false }, entry.onGesture);
      this.listeners.set(windowId, entry);
    } catch (_) {}
  }

  private removeWindowListener(windowId: number): void {
    const entry = this.listeners.get(windowId);
    if (!entry) return;
    this.listeners.delete(windowId);
    try {
      harmonyShare.off('knockShare', { windowId: windowId }, entry.onKnock);
    } catch (_) {}
    try {
      harmonyShare.off('gesturesShare', { windowId: windowId }, entry.onGesture);
    } catch (_) {}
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
        this.suspended ||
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

export function buildTextSharedData(title: string, text: string): systemShare.SharedData | undefined {
  if (containsSensitiveShareData(title || '')) return undefined;
  const safeText = sanitizeShareText(text);
  if (!safeText) return undefined;
  try {
    return new systemShare.SharedData({
      utd: uniformTypeDescriptor.UniformDataType.PLAIN_TEXT,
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
  const safeUri = (fileUriString || '').trim();
  const effectiveBundle = allowedBundleName || nativeHarmonyShare.getAppBundleName();
  if (!safeUtd || !isSafeHarmonyShareFileUri(safeUri, effectiveBundle)) return undefined;
  if (containsSensitiveShareData(title || '')) return undefined;
  if (description && containsSensitiveShareData(description)) return undefined;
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
  if (!bundle || bundle.blockedReason !== '' || !bundle.records || bundle.records.length === 0) {
    return undefined;
  }
  const effectiveBundle = allowedBundleName || nativeHarmonyShare.getAppBundleName();
  const safeRecords: systemShare.SharedRecord[] = [];
  const seenFileKeys = new Set<string>();
  for (let i = 0; i < bundle.records.length && safeRecords.length < MAX_HARMONY_SHARE_RECORDS; i++) {
    const rec = bundle.records[i];
    if (!rec) continue;
    const recTitle = rec.title || bundle.title;
    if (containsSensitiveShareData(recTitle)) continue;
    if (rec.kind === 'text') {
      const safeText = sanitizeShareText(rec.text);
      if (!safeText) continue;
      safeRecords.push({
        utd: uniformTypeDescriptor.UniformDataType.PLAIN_TEXT,
        content: safeText,
        title: sanitizeShareTitle(recTitle)
      });
    } else if (rec.kind === 'url') {
      const safeUrl = sanitizeShareUrl(rec.uri);
      const safeUtd = sanitizeShareUtd(rec.utd, 'general.hyperlink');
      if (!safeUrl || !safeUtd) continue;
      safeRecords.push({
        utd: safeUtd,
        content: safeUrl,
        title: sanitizeShareTitle(recTitle)
      });
    } else if (rec.kind === 'file') {
      const safeUtd = sanitizeShareUtd(rec.utd);
      const safeUri = (rec.uri || '').trim();
      if (!safeUtd || !isSafeHarmonyShareFileUri(safeUri, effectiveBundle)) continue;
      if (rec.description && containsSensitiveShareData(rec.description)) continue;
      const fileKey = canonicalHarmonyShareUriKey(safeUri);
      if (!fileKey || seenFileKeys.has(fileKey)) continue;
      seenFileKeys.add(fileKey);
      safeRecords.push({
        utd: safeUtd,
        uri: safeUri,
        title: sanitizeShareTitle(recTitle),
        description: rec.description ? sanitizeShareText(rec.description) : undefined
      });
    }
  }
  if (safeRecords.length === 0) return undefined;
  let shared: systemShare.SharedData;
  try {
    shared = new systemShare.SharedData(safeRecords[0]);
  } catch (_) {
    return undefined;
  }
  if (safeRecords.length > 1) {
    if (typeof shared.addRecord !== 'function') {
      return undefined;
    }
    for (let i = 1; i < safeRecords.length; i++) {
      try {
        shared.addRecord(safeRecords[i]);
      } catch (_) {
        return undefined;
      }
    }
  }
  return shared;
}

export const nativeHarmonyShare: NativeHarmonyShareController = new NativeHarmonyShareController();
