import { IconActions } from '../design/IconActions';
import { Symbols } from '../design/Symbols';
import { SecondOpinionPanel } from './SecondOpinionPanel';
import { decisionContentHash, decisionInputFromRawAsk, supportsSecondOpinion } from '../core/CrossModelReview';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { TaskTrayStartActions } from './TaskTrayStartActions';
import { AssistantViewCard } from './AssistantViewCard';
import { CardLinksView } from './CardLinksView';
import { DisclosureChevron } from './Disclosure';
import {
  acceptanceRecheckDetailKey,
  acceptanceRecheckReasonKey,
  parseAcceptanceRecheck
} from '../core/AcceptVerifications';
import { extractBriefRowDeliverables } from '../core/CardLinks';
import type { DecisionCardActions } from '../core/CardActions';
import {
  DecisionEvidenceRetryTracker,
  changedDecisionEvidenceUrls,
  decisionEvidenceShotsKey
} from '../core/DecisionEvidenceState';
import { foldCardText, resolveBlockedDecisionRound } from '../core/CardActions';
import { LengthMetrics } from '@kit.ArkUI';
import { image } from '@kit.ImageKit';
import {
  RowStepsModel,
  RowStepsSubtask,
  SupersededInfo,
  VisualEvidenceScreenshot,
  extractVisualEvidenceScreenshots,
  fileBaseName,
  formatRowStepsLine,
  parseDecisionProse,
  shouldClampDecisionText,
  startFailureRowLine
} from '../core/AssistantCardText';
import { ClientModel } from '../models/ClientModel';
import { AssistantFeedModel, DecisionImageFetchResult } from '../models/AssistantFeed';
import { ResourceRow, Wire } from '../models/Wire';
import { Tokens } from '../design/Tokens';
import { plainPreview } from '../core/AgentRowPreview';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { Motion } from '../design/Motion';
import {
  PinnedProgressView,
  summaryEntryCount,
  summaryEnvelopeItem,
  summaryTrayHeaderText,
  summaryTrayTitle
} from '../core/PinnedProgressModel';
import type { ProgressCardActionSpec } from '../core/PinnedProgressModel';
import { PinnedProgressActionStrip } from './PinnedProgressCard';
import { Haptics } from '../platform/Haptics';
import { TaskTrayRow } from '../models/AssistantTrays';
import { tr } from '../design/Strings';
import type { AgentDecisionCard, AgentDecisionQueue } from '../models/AgentDecisionQueue';
import {
  NeedsYouTimePart,
  NeedsYouTimeStrings,
  NeedsYouTimeTone,
  formatNeedsYouTimeLine,
  interactionNeedsYouTime,
  sessionNeedsYouTime,
  todoAskNeedsYouTime
} from '../core/NeedsYouTime';
import { AssistantPlanOutline, startFailureStrings } from './AssistantPlanCard';
import type { ProgressAgentMeta } from '../core/ProgressAgentMeta';
import { HandoffAgentAvatar, HandoffAgentMetaStrip, resolveTrayRowAgentMeta } from './HandoffAgentVisuals';

export function todoIsHeldDelivery(todo: Record<string, Object>): boolean {
  const delivery = Wire.object(todo, 'delivery');
  const done = !!Wire.text(todo, 'done_at') || Wire.bool(todo, 'done');
  return !done && Wire.text(delivery, 'unblock') === 'user' && ['pr', 'merged', 'off'].includes(Wire.text(delivery, 'state'));
}

export function todoIsUserCheck(todo: Record<string, Object>): boolean {
  const sup = Wire.object(todo, 'supervision');
  const ask = Wire.object(todo, 'ask');
  const outcome = Wire.text(ask, 'outcome');
  const opts = Wire.rows(ask, 'options');
  return Wire.text(sup, 'state') === 'user_check' && !Wire.text(ask, 'question') && opts.length === 0 && (!outcome || outcome !== 'decide');
}

export function todoDecisionOptions(todo: Record<string, Object>): Record<string, Object>[] {
  const ask = Wire.object(todo, 'ask');
  return Wire.rows(ask, 'options').filter((opt: Record<string, Object>) => !!Wire.text(opt, 'label').trim());
}

export function todoVerifyRow(todo: Record<string, Object>): Record<string, Object> {
  const ask = Wire.object(todo, 'ask');
  const sup = Wire.object(todo, 'supervision');
  const latest = Wire.object(sup, 'latest_review');
  const artifacts = Wire.rows(todo, 'artifacts');
  return Wire.payload(
    ['id', 'title', 'verdict', 'detail', 'asked_at', 'recommend', 'outcome', 'artifacts'],
    [
      Wire.text(todo, 'id'),
      Wire.text(todo, 'title'),
      Wire.text(ask, 'summary') || Wire.text(latest, 'summary') || Wire.text(ask, 'verdict'),
      Wire.text(ask, 'detail') || Wire.text(latest, 'note'),
      Wire.text(ask, 'asked_at'),
      Wire.text(ask, 'recommend'),
      Wire.text(ask, 'outcome'),
      artifacts
    ]
  );
}

export function todoAcceptanceRecheckWaiting(feed: AssistantFeedModel, entry: TaskTrayRow, todo: Record<string, Object>): boolean {
  if (parseAcceptanceRecheck(todo)) return true;
  const key = feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
  return feed.decisionOutcome(key) === 'recheck_waiting';
}

export function decisionHashFor(todoId: string, title: string, ask: Record<string, Object>, fallbackAskedAt: string = ''): string {
  return decisionContentHash(decisionInputFromRawAsk(todoId, title, ask, fallbackAskedAt));
}

// The dock owns this cache across tray openings. Read the live scope again after each async boundary.
@ObservedV2
export class TrayDecisionImages {
  @Trace decisionImagePixels: Record<string, image.PixelMap> = {};
  @Trace private decisionImageFailed: Record<string, boolean> = {};
  @Trace private decisionImageAttempt: Record<string, number> = {};
  @Trace enlargedImageOpen: boolean = false;
  @Trace enlargedImageTitle: string = '';
  @Trace enlargedImageCaption: string = '';
  @Trace enlargedImageUrl: string = '';
  @Trace enlargedImageKey: string = '';
  private decisionImageOrder: string[] = [];
  decisionImagesUnmounted: boolean = false;
  private decisionImagesGeneration: number = 0;
  private loadingDecisionImageKeys: Set<string> = new Set<string>();
  private loadingDecisionImageTokens: Map<string, number> = new Map<string, number>();
  private decisionEvidenceTracker: DecisionEvidenceRetryTracker = new DecisionEvidenceRetryTracker();
  private decisionShotsKeys: Map<string, string> = new Map<string, string>();
  private readonly currentFeed: () => AssistantFeedModel;
  private readonly currentMachine: () => string;
  private readonly trayScope: () => string;
  private readonly isActive: () => boolean;

  constructor(feed: () => AssistantFeedModel, machine: () => string, scope: () => string, active: () => boolean) {
    this.currentFeed = feed;
    this.currentMachine = machine;
    this.trayScope = scope;
    this.isActive = active;
  }

  decisionMachineId(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    const from = Wire.object(ask, 'from');
    const fromMid = Wire.text(from, 'machine_id') || Wire.text(from, 'machine');
    if (fromMid) return fromMid;
    const agents = Wire.rows(todo, 'agents');
    for (let i = 0; i < agents.length; i++) {
      const m = Wire.text(agents[i], 'machine_id');
      if (m) return m;
    }
    return this.currentMachine();
  }

  releaseDecisionImages(): void {
    const entries = Object.values(this.decisionImagePixels);
    for (let i = 0; i < entries.length; i++) {
      try { entries[i].release(); } catch (_) {}
    }
    this.decisionImagePixels = {};
    this.decisionImageOrder = [];
    this.decisionImageFailed = {};
    this.decisionImageAttempt = {};
    this.decisionImagesGeneration++;
    this.loadingDecisionImageKeys.clear();
    this.loadingDecisionImageTokens.clear();
    this.decisionEvidenceTracker.clearScope();
    this.decisionShotsKeys.clear();
    this.enlargedImageKey = '';
    this.enlargedImageUrl = '';
    this.enlargedImageOpen = false;
  }

  private markDecisionImageFailed(cacheKey: string, scope: string, loadGen: number, reqToken: number): void {
    if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) return;
    const failNext: Record<string, boolean> = {};
    Object.keys(this.decisionImageFailed).forEach((k: string) => { failNext[k] = this.decisionImageFailed[k]; });
    failNext[cacheKey] = true;
    this.decisionImageFailed = failNext;
  }

  private isDecisionImageRequestCurrent(cacheKey: string, scope: string, loadGen: number, reqToken: number): boolean {
    return !this.decisionImagesUnmounted &&
      this.isActive() &&
      this.trayScope() === scope &&
      this.decisionImagesGeneration === loadGen &&
      this.loadingDecisionImageTokens.get(cacheKey) === reqToken;
  }

  private retireDecisionImageBaseKey(scope: string, baseKey: string): void {
    this.decisionEvidenceTracker.resetForManualRetry(scope, baseKey);
    const keyPrefix = baseKey + '#';
    const dropLoading: string[] = [];
    this.loadingDecisionImageKeys.forEach((k: string) => {
      if (k.startsWith(keyPrefix)) dropLoading.push(k);
    });
    for (let i = 0; i < dropLoading.length; i++) {
      this.loadingDecisionImageKeys.delete(dropLoading[i]);
      this.loadingDecisionImageTokens.delete(dropLoading[i]);
    }
    const dropPixels: image.PixelMap[] = [];
    const nextPixels: Record<string, image.PixelMap> = {};
    let droppedPixel = false;
    Object.keys(this.decisionImagePixels).forEach((k: string) => {
      if (k.startsWith(keyPrefix)) {
        dropPixels.push(this.decisionImagePixels[k]);
        droppedPixel = true;
      } else {
        nextPixels[k] = this.decisionImagePixels[k];
      }
    });
    if (droppedPixel) {
      this.decisionImagePixels = nextPixels;
      this.decisionImageOrder = this.decisionImageOrder.filter((k: string) => !k.startsWith(keyPrefix));
      if (this.enlargedImageKey.startsWith(keyPrefix)) this.enlargedImageKey = '';
      for (let i = 0; i < dropPixels.length; i++) {
        try { dropPixels[i].release(); } catch (_) {}
      }
    }
    const nextFail: Record<string, boolean> = {};
    let droppedFail = false;
    Object.keys(this.decisionImageFailed).forEach((k: string) => {
      if (k.startsWith(keyPrefix)) {
        droppedFail = true;
      } else {
        nextFail[k] = this.decisionImageFailed[k];
      }
    });
    if (droppedFail) this.decisionImageFailed = nextFail;
    if (this.decisionImageAttempt[baseKey] !== undefined) {
      const nextAttempt: Record<string, number> = {};
      Object.keys(this.decisionImageAttempt).forEach((k: string) => {
        if (k !== baseKey) nextAttempt[k] = this.decisionImageAttempt[k];
      });
      this.decisionImageAttempt = nextAttempt;
    }
  }

  private async decodeDecisionImageBytes(
    cacheKey: string,
    bytes: ArrayBuffer,
    scope: string,
    loadGen: number,
    reqToken: number
  ): Promise<void> {
    if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) return;
    if (!bytes || bytes.byteLength === 0) {
      this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
      return;
    }
    let source: image.ImageSource | undefined;
    let pixels: image.PixelMap | undefined = undefined;
    try {
      source = image.createImageSource(bytes);
      const info = await source.getImageInfo();
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) return;
      const w = info.size.width;
      const h = info.size.height;
      if (!(w > 0 && h > 0) || w * h > 40000000) throw new Error('preview_unavailable');
      const factor = Math.min(1, 2048 / Math.max(w, h));
      pixels = await source.createPixelMap({
        desiredSize: { width: Math.max(1, Math.round(w * factor)), height: Math.max(1, Math.round(h * factor)) }
      });
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
        try { pixels.release(); } catch (_) {}
        pixels = undefined;
        return;
      }
      const nextOrder = this.decisionImageOrder.filter((k: string) => k !== cacheKey);
      nextOrder.push(cacheKey);
      const evictedKeys = new Set<string>();
      while (nextOrder.length > 24) {
        const evictIdx = nextOrder.findIndex((k: string) => k !== cacheKey && k !== this.enlargedImageKey);
        if (evictIdx < 0) break;
        evictedKeys.add(nextOrder.splice(evictIdx, 1)[0]);
      }
      const next: Record<string, image.PixelMap> = {};
      const evicted: image.PixelMap[] = [];
      const prev = this.decisionImagePixels[cacheKey];
      Object.keys(this.decisionImagePixels).forEach((k: string) => {
        if (k === cacheKey) return;
        if (evictedKeys.has(k)) {
          evicted.push(this.decisionImagePixels[k]);
        } else {
          next[k] = this.decisionImagePixels[k];
        }
      });
      next[cacheKey] = pixels;
      pixels = undefined;
      this.decisionImageOrder = nextOrder;
      this.decisionImagePixels = next;
      if (prev) {
        try { prev.release(); } catch (_) {}
      }
      for (let i = 0; i < evicted.length; i++) {
        try { evicted[i].release(); } catch (_) {}
      }
      if (this.decisionImageFailed[cacheKey]) {
        const cleanFail: Record<string, boolean> = {};
        Object.keys(this.decisionImageFailed).forEach((k: string) => {
          if (k !== cacheKey) cleanFail[k] = this.decisionImageFailed[k];
        });
        this.decisionImageFailed = cleanFail;
      }
    } catch (_) {
      if (pixels) {
        try { pixels.release(); } catch (_) {}
        pixels = undefined;
      }
      this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
    } finally {
      try { if (source) await source.release(); } catch (_) {}
    }
  }

  private ensureVisualShotLoaded(todoId: string, shot: VisualEvidenceScreenshot): void {
    if (!shot.imageUrl || this.decisionImagesUnmounted) return;
    const baseKey = 'vs:' + todoId + ':' + shot.imageUrl;
    const scope = this.trayScope();
    const attempt = this.decisionImageAttempt[baseKey] || 0;
    const cacheKey = baseKey + '#' + String(attempt);
    if (this.decisionImagePixels[cacheKey] || this.loadingDecisionImageKeys.has(cacheKey)) return;
    if (!this.decisionEvidenceTracker.shouldFetch(scope, baseKey)) return;
    if (this.decisionImageFailed[cacheKey]) {
      const cleanFail: Record<string, boolean> = {};
      Object.keys(this.decisionImageFailed).forEach((k: string) => {
        if (k !== cacheKey) cleanFail[k] = this.decisionImageFailed[k];
      });
      this.decisionImageFailed = cleanFail;
    }
    const loadGen = this.decisionImagesGeneration;
    const reqToken = this.decisionEvidenceTracker.markLoading(scope, baseKey);
    this.loadingDecisionImageKeys.add(cacheKey);
    this.loadingDecisionImageTokens.set(cacheKey, reqToken);
    void this.currentFeed().fetchDecisionVisualImageResult(todoId, shot.imageUrl).then(async (res: DecisionImageFetchResult): Promise<void> => {
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (res.bytes) {
        await this.decodeDecisionImageBytes(cacheKey, res.bytes, scope, loadGen, reqToken);
        if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
          this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
          return;
        }
        if (this.decisionImagePixels[cacheKey]) {
          this.decisionEvidenceTracker.markLoaded(scope, baseKey, reqToken);
        } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, true, Date.now(), reqToken)) {
          this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
        }
      } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, res.status, res.permanent, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
      }
    }).catch(() => {
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, false, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
      }
    }).finally(() => {
      if (this.loadingDecisionImageTokens.get(cacheKey) === reqToken) {
        this.loadingDecisionImageTokens.delete(cacheKey);
        this.loadingDecisionImageKeys.delete(cacheKey);
      }
    });
  }

  private ensureInlineImageLoaded(todoId: string, machineId: string, filePath: string): void {
    if (!machineId || !filePath || this.decisionImagesUnmounted) return;
    const baseKey = 'in:' + todoId + ':' + machineId + ':' + filePath;
    const scope = this.trayScope();
    const attempt = this.decisionImageAttempt[baseKey] || 0;
    const cacheKey = baseKey + '#' + String(attempt);
    if (this.decisionImagePixels[cacheKey] || this.loadingDecisionImageKeys.has(cacheKey)) return;
    if (!this.decisionEvidenceTracker.shouldFetch(scope, baseKey)) return;
    if (this.decisionImageFailed[cacheKey]) {
      const cleanFail: Record<string, boolean> = {};
      Object.keys(this.decisionImageFailed).forEach((k: string) => {
        if (k !== cacheKey) cleanFail[k] = this.decisionImageFailed[k];
      });
      this.decisionImageFailed = cleanFail;
    }
    const loadGen = this.decisionImagesGeneration;
    const reqToken = this.decisionEvidenceTracker.markLoading(scope, baseKey);
    this.loadingDecisionImageKeys.add(cacheKey);
    this.loadingDecisionImageTokens.set(cacheKey, reqToken);
    void this.currentFeed().fetchDecisionMachineImageResult(machineId, filePath).then(async (res: DecisionImageFetchResult): Promise<void> => {
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (res.bytes) {
        await this.decodeDecisionImageBytes(cacheKey, res.bytes, scope, loadGen, reqToken);
        if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
          this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
          return;
        }
        if (this.decisionImagePixels[cacheKey]) {
          this.decisionEvidenceTracker.markLoaded(scope, baseKey, reqToken);
        } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, true, Date.now(), reqToken)) {
          this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
        }
      } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, res.status, res.permanent, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
      }
    }).catch(() => {
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, false, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope, loadGen, reqToken);
      }
    }).finally(() => {
      if (this.loadingDecisionImageTokens.get(cacheKey) === reqToken) {
        this.loadingDecisionImageTokens.delete(cacheKey);
        this.loadingDecisionImageKeys.delete(cacheKey);
      }
    });
  }

  prefetchDecisionImages(todo: Record<string, Object>): void {
    const todoId = Wire.text(todo, 'id');
    if (!todoId || !this.isActive() || this.decisionImagesUnmounted) return;
    const shots = this.visualScreenshotsFor(todoId, todo);
    const scope = this.trayScope();
    const scopeKey = scope + ':' + todoId;
    const nextShotsKey = decisionEvidenceShotsKey(shots);
    const prevShotsKey = this.decisionShotsKeys.get(scopeKey);
    if (prevShotsKey !== nextShotsKey) {
      if (prevShotsKey !== undefined) {
        const changedUrls = changedDecisionEvidenceUrls(prevShotsKey, nextShotsKey);
        for (let i = 0; i < changedUrls.length; i++) {
          this.retireDecisionImageBaseKey(scope, 'vs:' + todoId + ':' + changedUrls[i]);
        }
      }
      this.decisionShotsKeys.delete(scopeKey);
      this.decisionShotsKeys.set(scopeKey, nextShotsKey);
      while (this.decisionShotsKeys.size > 128) {
        const dropKeys: string[] = [];
        this.decisionShotsKeys.forEach((_val: string, k: string) => {
          if (dropKeys.length === 0) dropKeys.push(k);
        });
        if (dropKeys.length === 0) break;
        this.decisionShotsKeys.delete(dropKeys[0]);
      }
    }
    for (let i = 0; i < shots.length; i++) {
      if (shots[i].hasFetchableImage && shots[i].imageUrl) {
        this.ensureVisualShotLoaded(todoId, shots[i]);
      }
    }
    const mid = this.decisionMachineId(todo);
    if (mid) {
      const paths = this.decisionInlineImagePaths(todo);
      for (let i = 0; i < paths.length; i++) {
        this.ensureInlineImageLoaded(todoId, mid, paths[i]);
      }
    }
  }

  private retryDecisionImage(baseKey: string): void {
    const prevAttempt = this.decisionImageAttempt[baseKey] || 0;
    const prevCacheKey = baseKey + '#' + String(prevAttempt);
    this.loadingDecisionImageKeys.delete(prevCacheKey);
    this.loadingDecisionImageTokens.delete(prevCacheKey);
    this.decisionEvidenceTracker.resetForManualRetry(this.trayScope(), baseKey);
    const prevPixel = this.decisionImagePixels[prevCacheKey];
    if (prevPixel) {
      const nextPixels: Record<string, image.PixelMap> = {};
      Object.keys(this.decisionImagePixels).forEach((k: string) => {
        if (k !== prevCacheKey) nextPixels[k] = this.decisionImagePixels[k];
      });
      this.decisionImagePixels = nextPixels;
      this.decisionImageOrder = this.decisionImageOrder.filter((k: string) => k !== prevCacheKey);
      if (this.enlargedImageKey === prevCacheKey) this.enlargedImageKey = '';
      try { prevPixel.release(); } catch (_) {}
    }
    if (this.decisionImageFailed[prevCacheKey]) {
      const cleanFail: Record<string, boolean> = {};
      Object.keys(this.decisionImageFailed).forEach((k: string) => {
        if (k !== prevCacheKey) cleanFail[k] = this.decisionImageFailed[k];
      });
      this.decisionImageFailed = cleanFail;
    }
    const next: Record<string, number> = {};
    Object.keys(this.decisionImageAttempt).forEach((k: string) => { next[k] = this.decisionImageAttempt[k]; });
    next[baseKey] = prevAttempt + 1;
    this.decisionImageAttempt = next;
  }

  private openEnlargedDecisionImage(title: string, caption: string, cacheKey: string, url: string = ''): void {
    const hasPixel = Boolean(cacheKey && this.decisionImagePixels[cacheKey]);
    if (!hasPixel && !url) return;
    Haptics.selection();
    this.enlargedImageTitle = title;
    this.enlargedImageCaption = caption;
    this.enlargedImageKey = hasPixel ? cacheKey : '';
    this.enlargedImageUrl = url;
    this.enlargedImageOpen = true;
  }

  decisionAskText(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    return Wire.text(ask, 'verdict') || Wire.text(ask, 'question') || Wire.text(ask, 'headline');
  }

  private decisionSourceText(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    const from = Wire.object(ask, 'from');
    return Wire.text(from, 'message');
  }

  decisionProseText(todo: Record<string, Object>, rawText: string): string {
    return parseDecisionProse(rawText, this.decisionSourceText(todo)).text;
  }

  decisionInlineImagePaths(todo: Record<string, Object>): string[] {
    const ask = Wire.object(todo, 'ask');
    const combined = [
      this.decisionAskText(todo),
      Wire.text(ask, 'detail'),
      Wire.text(ask, 'background'),
      this.decisionSourceText(todo)
    ].filter((part: string) => part.length > 0).join('\n');
    return parseDecisionProse(combined, this.decisionSourceText(todo)).imagePaths as string[];
  }

  visualScreenshotsFor(todoId: string, todo: Record<string, Object>): VisualEvidenceScreenshot[] {
    const ask = Wire.object(todo, 'ask');
    return extractVisualEvidenceScreenshots(ask, todoId, tr('w42b2_image_label'));
  }

  private visualShotCacheKey(todoId: string, shot: VisualEvidenceScreenshot): string {
    const attempt = this.decisionImageAttempt['vs:' + todoId + ':' + shot.imageUrl] || 0;
    return 'vs:' + todoId + ':' + shot.imageUrl + '#' + String(attempt);
  }

  visualShotPixel(todoId: string, shot: VisualEvidenceScreenshot): image.PixelMap | undefined {
    return this.decisionImagePixels[this.visualShotCacheKey(todoId, shot)];
  }

  visualShotFailed(todoId: string, shot: VisualEvidenceScreenshot): boolean {
    if (!shot.imageUrl || shot.previewUrl) return false;
    return Boolean(this.decisionImageFailed[this.visualShotCacheKey(todoId, shot)]);
  }

  private inlineImageCacheKey(todoId: string, machineId: string, filePath: string): string {
    const attemptKey = 'in:' + todoId + ':' + machineId + ':' + filePath;
    const attempt = this.decisionImageAttempt[attemptKey] || 0;
    return attemptKey + '#' + String(attempt);
  }

  inlineImagePixel(todoId: string, machineId: string, filePath: string): image.PixelMap | undefined {
    return this.decisionImagePixels[this.inlineImageCacheKey(todoId, machineId, filePath)];
  }

  inlineImageFailed(todoId: string, machineId: string, filePath: string): boolean {
    return Boolean(this.decisionImageFailed[this.inlineImageCacheKey(todoId, machineId, filePath)]);
  }

  retryVisualShot(todoId: string, shot: VisualEvidenceScreenshot): void {
    this.retryDecisionImage('vs:' + todoId + ':' + shot.imageUrl);
    this.ensureVisualShotLoaded(todoId, shot);
  }

  previewVisualShot(todoId: string, shot: VisualEvidenceScreenshot): void {
    this.openEnlargedDecisionImage(
      shot.label,
      shot.caption,
      this.visualShotCacheKey(todoId, shot),
      shot.previewUrl
    );
  }

  retryInlineImage(todoId: string, mid: string, filePath: string): void {
    this.retryDecisionImage('in:' + todoId + ':' + mid + ':' + filePath);
    this.ensureInlineImageLoaded(todoId, mid, filePath);
  }

  previewInlineImage(todoId: string, mid: string, filePath: string): void {
    this.openEnlargedDecisionImage(
      fileBaseName(filePath),
      '',
      this.inlineImageCacheKey(todoId, mid, filePath),
      ''
    );
  }
}

@Builder
export function visualShotContent(images: TrayDecisionImages, todoId: string, shot: VisualEvidenceScreenshot,
  environment: NativeEnvironment) {
  Column({ space: Tokens.fine }) {
    if (images.visualShotPixel(todoId, shot)) {
      Image(images.visualShotPixel(todoId, shot)!)
        .width(152)
        .height(96)
        .objectFit(ImageFit.Contain)
        .borderRadius(Tokens.radiusControl)
        .backgroundColor(Colors.subtle)
    } else if (shot.previewUrl) {
      Image(shot.previewUrl)
        .width(152)
        .height(96)
        .objectFit(ImageFit.Contain)
        .borderRadius(Tokens.radiusControl)
        .backgroundColor(Colors.subtle)
    } else if (images.visualShotFailed(todoId, shot)) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(IconActions.symbol('retry')).fontSize('14vp').fontColor([Colors.link])
        Text(tr('w42b2_image_retry'))
          .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
      }
      .width(152)
      .height(96)
      .justifyContent(FlexAlign.Center)
      .backgroundColor(Colors.subtle)
      .borderRadius(Tokens.radiusControl)
    } else if (shot.hasFetchableImage) {
      Column() {
        LoadingProgress().width(20).height(20).color(Colors.activity)
      }
      .width(152)
      .height(96)
      .justifyContent(FlexAlign.Center)
      .backgroundColor(Colors.subtle)
      .borderRadius(Tokens.radiusControl)
    }
    Text(shot.label)
      .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontWeight(FontWeight.Medium)
      .fontColor(Colors.ink)
      .maxLines(1)
      .textOverflow({ overflow: TextOverflow.Ellipsis })
      .width(152)
    if (shot.caption) {
      Text(shot.caption)
        .fontSize(Tokens.typeSize('label', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
        .maxLines(2)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .width(152)
    }
  }.alignItems(HorizontalAlign.Start)
}

@Builder
export function inlineImageContent(images: TrayDecisionImages, todoId: string, todo: Record<string, Object>,
  filePath: string, environment: NativeEnvironment) {
  if (images.inlineImagePixel(todoId, images.decisionMachineId(todo), filePath)) {
    Image(images.inlineImagePixel(todoId, images.decisionMachineId(todo), filePath)!)
      .constraintSize({ maxWidth: '100%', maxHeight: 160 })
      .objectFit(ImageFit.Contain)
      .borderRadius(Tokens.radiusControl)
  } else if (images.inlineImageFailed(todoId, images.decisionMachineId(todo), filePath)) {
    Row({ space: Tokens.spaceXs }) {
      SymbolGlyph(IconActions.symbol('retry')).fontSize('14vp').fontColor([Colors.link])
      Text(tr('w42b2_image_retry') + ' · ' + fileBaseName(filePath))
        .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.link)
    }
    .padding(Tokens.spaceS)
    .backgroundColor(Colors.subtle)
    .borderRadius(Tokens.radiusControl)
  } else {
    Row({ space: Tokens.spaceXs }) {
      LoadingProgress().width(16).height(16).color(Colors.activity)
      Text(fileBaseName(filePath))
        .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary)
    }
    .padding(Tokens.spaceS)
    .backgroundColor(Colors.subtle)
    .borderRadius(Tokens.radiusControl)
  }
}

@ComponentV2
export struct AssistantTrayImageViewer {
  @Require @Param images: TrayDecisionImages;
  @BuilderParam closeButton: () => void;
  @Local environment: NativeEnvironment = nativeEnvironment;

  @Builder enlargedImageSheetBuilder() {
    Column({ space: 0 }) {
      Row({ space: Tokens.spaceS }) {
        Text(this.images.enlargedImageTitle || tr('image'))
          .fontSize(Tokens.typeSize('navTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        this.closeButton()
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceS })

      if (this.images.enlargedImageCaption) {
        Text(this.images.enlargedImageCaption)
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.spaceS })
      }

      Column() {
        if (this.images.enlargedImageKey && this.images.decisionImagePixels[this.images.enlargedImageKey]) {
          Image(this.images.decisionImagePixels[this.images.enlargedImageKey]!)
            .width('100%')
            .height('100%')
            .objectFit(ImageFit.Contain)
        } else if (this.images.enlargedImageUrl) {
          Image(this.images.enlargedImageUrl)
            .width('100%')
            .height('100%')
            .objectFit(ImageFit.Contain)
        }
      }
      .width('100%')
      .layoutWeight(1)
      .padding(Tokens.page)
      .backgroundColor(Colors.canvas)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('tray.decision.image_viewer')
  }

  build() {
    this.enlargedImageSheetBuilder()
  }
}

@ComponentV2
export struct AssistantTrayDecisionMenu {
  @Require @Param actions: DecisionCardActions;
  @Param showResponses: boolean = false;
  @BuilderParam asideItems: () => void;
  @BuilderParam responseItems: () => void;

  @Builder trayDecisionMenu() {
    Menu() {
      if (this.actions.later || this.actions.dismiss) {
        MenuItemGroup({ header: tr('card_action_put_it_aside') }) {
          this.asideItems()
        }
      }
      if (this.showResponses) {
        MenuItemGroup({ header: tr('card_action_answer_another_way') }) {
          this.responseItems()
        }
      }
    }
  }

  build() {
    this.trayDecisionMenu()
  }
}

function needsYouTimeStrings(): NeedsYouTimeStrings {
  return {
    justNow: tr('agent_time_just_now'),
    minutesAgo: tr('needs_time_minutes_ago'),
    hoursAgo: tr('needs_time_hours_ago'),
    askedPrefix: tr('needs_time_asked'),
    dueAt: tr('needs_time_due'),
    leftUnderMin: tr('needs_time_left_under_min'),
    leftSpan: tr('needs_time_left_span'),
    justOverdue: tr('needs_time_just_overdue'),
    overdueSpan: tr('needs_time_overdue_span'),
    stillWaiting: tr('needs_time_still_waiting'),
    unitMinutes: tr('needs_time_unit_minutes'),
    unitHours: tr('needs_time_unit_hours'),
    unitDays: tr('needs_time_unit_days')
  };
}

export function trayTimeInfo(entry: TaskTrayRow, now: number, requests: AgentDecisionQueue,
  blockedChoiceFor: (todo: Record<string, Object>) => string): NeedsYouTimePart {
  if (entry.bucket !== 'needs' && entry.status !== 'needs_you') {
    const empty: NeedsYouTimePart = { text: '', tone: 'normal' };
    return empty;
  }
  let model = entry.kind === 'todo' ? todoAskNeedsYouTime(entry.data) : undefined;
  if (model && entry.kind === 'todo' && blockedChoiceFor(entry.data)) {
    model = { since: model.since, asked: model.asked, deadline: undefined, holds: true };
  }
  if (!model && entry.kind === 'question') {
    const card = requests.cards.find((c: AgentDecisionCard) => c.request.id === entry.id);
    if (card) model = interactionNeedsYouTime(Wire.parse(card.request.raw));
  }
  if (!model && entry.kind === 'agent') model = sessionNeedsYouTime(entry.data);
  if (!model && entry.kind === 'plan') {
    const created = Wire.text(entry.data, 'created_at');
    if (created) model = { since: created, asked: false, holds: false };
  }
  if (!model && entry.kind === 'message') {
    const at = Wire.text(entry.data, 'at');
    if (at) model = { since: at, asked: false, holds: false };
  }
  return formatNeedsYouTimeLine(model, now, needsYouTimeStrings());
}

export function needsTimeTint(tone: NeedsYouTimeTone): ResourceColor {
  if (tone === 'overdue') return Colors.danger;
  if (tone === 'soon') return Colors.working;
  return Colors.secondary;
}

export function trayColor(bucket: string): ResourceColor {
  if (bucket === 'needs') return Colors.needs;
  if (bucket === 'verify') return Colors.link;
  if (bucket === 'review') return Colors.ai;
  if (bucket === 'parked') return Colors.secondary;
  if (bucket === 'done') return Colors.positive;
  return Colors.working;
}

@Builder
function taskMark(entry: TaskTrayRow, environment: NativeEnvironment, color: ResourceColor) {
  Stack({alignContent:Alignment.Center}) {
    if (entry.kind==='message') {
      SymbolGlyph(Wire.text(Wire.object(entry.data,'body'),'source')==='mail' ? $r('sys.symbol.envelope') : Symbols.persona)
        .fontSize(Tokens.cappedFontVp('secondary', environment.fontScale, environment.isCompactSlab)).fontColor([Colors.link])
    } else {
      Circle().width(9).height(9).fill(color)
    }
  }.width(14).accessibilityLevel('no')
}

@Builder
export function trayRowContent(entry: TaskTrayRow, environment: NativeEnvironment, state: () => string,
  detail: () => string, note: () => string, time: () => NeedsYouTimePart,
  expandable: () => boolean, expanded: () => boolean,
  agentMeta?: () => ProgressAgentMeta | undefined) {
  Row({ space: Tokens.spaceM }) {
    if (agentMeta && agentMeta()?.showAvatar) {
      HandoffAgentAvatar({
        meta: agentMeta()!,
        surface: environment.dark ? Colors.sheetCard : Colors.surface
      })
    } else {
      taskMark(entry, environment, trayColor(entry.bucket))
    }
    Column({space:2}) {
      Text(entry.title || state())
        .fontSize(Tokens.typeSize('cardTitle', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontColor(Colors.ink)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).width('100%')
      if (agentMeta && agentMeta()) {
        HandoffAgentMetaStrip({ meta: agentMeta()!, compact: environment.isCompactSlab })
      }
      if (note()) Text(note())
        .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary).textAlign(TextAlign.Start).width('100%').maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
      if (time().text) {
        Text(time().text)
          .fontSize(Tokens.typeSize('label', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(needsTimeTint(time().tone))
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('chat.tasks.time.' + entry.kind + '.' + entry.id)
      }
    }.alignItems(HorizontalAlign.Start).layoutWeight(1)
    Row({ space: Tokens.spaceXs }) {
      if (detail()) {
        Text(detail())
          .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(trayColor(entry.bucket)).maxLines(1)
          .flexShrink(1).textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      if (expandable()) {
        DisclosureChevron({
          open: expanded(),
          tint: Colors.secondary,
          chevronSize: '12vp'
        }).flexShrink(0)
      } else {
        SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
          .width(Tokens.spaceL).flexShrink(0).accessibilityLevel('no')
      }
    }.alignItems(VerticalAlign.Center).constraintSize({ maxWidth: '38%' }).flexShrink(0)
  }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: 8, bottom: 8 }).constraintSize({ minHeight: note() || (agentMeta && agentMeta()) ? 54 : Tokens.touch }).alignItems(VerticalAlign.Center)
}

@ComponentV2
export struct AssistantTrayPanel {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Require @Param images: TrayDecisionImages;
  @Require @Param visibleRows: TaskTrayRow[];
  @Require @Param trayScroller: Scroller;
  @Param active: boolean = false;
  @Param trayOpen: boolean = false;
  @Param trayOwner: string = '';
  @Param trayBucket: string = '';
  @Param expandedEntry: string = '';
  @Param pinnedTrayPlan: TaskTrayRow | undefined = undefined;
  @Param panelHeight: number = 0;
  @Param showTitleCount: boolean = false;
  @Param bucketCount: number = 0;
  @Param bucketLabel: string = '';
  @Local environment: NativeEnvironment = nativeEnvironment;
  private readonly summaryViewIds: WeakMap<Object, number> = new WeakMap<Object, number>();
  private nextSummaryViewId: number = 1;

  @Event trayIsCurrent: (owner: string) => boolean = (): boolean => false;
  @Event onContentHeight: (height: number) => void = (): void => {};
  @Event onLink: (address: string) => void = (): void => {};
  @Event summaryProgressView: () => PinnedProgressView | null = (): PinnedProgressView | null => null;
  @Event runProgressStripAction: (view: PinnedProgressView, spec: ProgressCardActionSpec, current: () => boolean) => void = (): void => {};
  @Event openCardResource: (address: string) => void = (): void => {};
  @Event setWaveTrayInputFocus: (focused: boolean) => void = (): void => {};
  @Event alignOpenedTrayPlan: (entry: TaskTrayRow, area: Area) => void = (): void => {};
  @Event rowStepsFor: (entry: TaskTrayRow) => RowStepsModel | undefined = (): RowStepsModel | undefined => undefined;
  @Event rowState: (entry: TaskTrayRow) => string = (): string => '';
  @Event supersededInfoForTodo: (todo: Record<string, Object>, todoId: string) => SupersededInfo | undefined = (): SupersededInfo | undefined => undefined;
  @Event canWriteOther: (todo: Record<string, Object>) => boolean = (): boolean => false;
  @Event blockedChoiceFor: (todo: Record<string, Object>) => string = (): string => '';
  @Event todoFixedResponses: (todo: Record<string, Object>) => string[] = (): string[] => [];

  @BuilderParam visualShotButton: (todoId: string, todo: Record<string, Object>, shot: VisualEvidenceScreenshot) => void;
  @BuilderParam inlineImageButton: (todoId: string, todo: Record<string, Object>, filePath: string, idx: number) => void;
  @BuilderParam restoreButton: (entry: TaskTrayRow, todo: Record<string, Object>) => void;
  @BuilderParam blockedButtons: (entry: TaskTrayRow, todo: Record<string, Object>) => void;
  @BuilderParam decisionButtons: (entry: TaskTrayRow, todo: Record<string, Object>, confirmationKey: string) => void;
  @BuilderParam replyButtons: (entry: TaskTrayRow, todo: Record<string, Object>) => void;
  @BuilderParam returnButtons: (entry: TaskTrayRow, todo: Record<string, Object>) => void;
  @BuilderParam verifyButtons: (entry: TaskTrayRow, todo: Record<string, Object>) => void;
  @BuilderParam expandedTaskButtons: (entry: TaskTrayRow) => void;
  @BuilderParam headerButtons: () => void;
  @BuilderParam traySubtaskButton: (sub: RowStepsSubtask) => void;
  @BuilderParam trayOpenTaskButton: (entry: TaskTrayRow) => void;
  @BuilderParam rowButton: (entry: TaskTrayRow, detail: () => string, note: () => string, expandable: () => boolean) => void;
  @BuilderParam message: (item: Record<string, Object>) => void;
  @BuilderParam renderPlan: (item: Record<string, Object>, summary: boolean, pinned: boolean) => void;
  @BuilderParam pinnedPlanActions: (entry: TaskTrayRow, owner: string) => void;

  build() {
    this.trayList()
  }

  private decisionReceipt(todo: Record<string, Object>): string {
    if (this.blockedChoiceFor(todo)) return '';
    const key = this.feed.decisionRoundKey(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
    const outcome = this.feed.decisionOutcome(key);
    const reply = this.feed.decisionReplyState(key);
    if (outcome === 'pending' || reply === 'pending') return 'pending';
    if (outcome === 'recorded' || reply === 'recorded') return 'recorded';
    if (['accepted', 'handled', 'already_handled', 'dismissed'].includes(outcome) || reply === 'done') return 'done';
    return '';
  }

  private todoDecisionHeadline(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    const kept = this.blockedChoiceFor(todo);
    if (kept) {
      return tr('w42b2_ask_blocked_kept').replace('{option}', kept);
    }
    const key = this.feed.decisionRoundKey(Wire.text(todo, 'id'), Wire.text(ask, 'asked_at'));
    if (this.feed.decisionBlocker(key)?.recorded) {
      return tr('w42b2_recorded_refused_short');
    }
    return Wire.text(ask, 'headline') || Wire.text(ask, 'verdict') || Wire.text(ask, 'question');
  }

  private isTrayRowExpandableInPlace(entry: TaskTrayRow): boolean {
    return ((entry.bucket === 'needs' || entry.bucket === 'verify') && entry.kind === 'todo' && entry.status !== 'failed') ||
      (entry.bucket === 'progress' && entry.kind === 'todo' && Boolean(this.rowStepsFor(entry)?.opens)) ||
      entry.kind === 'message' ||
      entry.kind === 'plan';
  }

  private todoIsDecisionInteractive(todo: Record<string, Object>): boolean {
    if (todoIsUserCheck(todo)) return false;
    const ask = Wire.object(todo, 'ask');
    const opts = todoDecisionOptions(todo);
    const fixed = this.todoFixedResponses(todo);
    const blocked = resolveBlockedDecisionRound(Wire.text(ask, 'delivery'), Wire.text(ask, 'chosen')).blocked || Boolean(this.blockedChoiceFor(todo));
    return opts.length > 0 ||
      Wire.text(ask, 'outcome') === 'decide' ||
      fixed.length > 0 ||
      blocked ||
      (!!Wire.text(ask, 'asked_at') && this.canWriteOther(todo));
  }

  private rowNote(entry: TaskTrayRow): string {
    if (entry.kind === 'todo') {
      const superseded = this.supersededInfoForTodo(entry.data, entry.id);
      if (superseded) return superseded.text;
      if (entry.status === 'failed') {
        const rawErr = Wire.text(entry.data, 'start_error') || entry.note;
        return startFailureRowLine(rawErr, startFailureStrings());
      }
      if (todoIsHeldDelivery(entry.data) && entry.note) {
        return plainPreview(entry.note);
      }
      const headline = this.todoDecisionHeadline(entry.data);
      if (headline) return plainPreview(headline);
      if (entry.bucket === 'progress') {
        const detail = entry.waitingForOwner ? tr('tray_waiting_answer') : plainPreview(entry.note);
        const stepsLine = formatRowStepsLine(this.rowStepsFor(entry), detail);
        if (stepsLine) return stepsLine;
      }
    }
    return entry.waitingForOwner ? tr('tray_waiting_answer') : plainPreview(entry.note);
  }
  private trayDetail(entry: TaskTrayRow): string {
    const state=entry.kind==='message' ? tr('tray_draft_reply') : entry.status==='needs_you' ? tr('needs_you') : this.rowState(entry);
    return state+(entry.agentCount>1 ? ' · '+tr('project_agent_count').replace('{count}',String(entry.agentCount)) : '');
  }
  private trayGroupTitle(id:string):string {
    return this.model.conversations.find((r:ResourceRow) => r.id===id && r.manager===this.feed.owner && (!r.group || r.group===this.model.profile.id))?.title || tr('chat_tray_other');
  }
  private todoHasNeedsUserDecision(todo: Record<string, Object>): boolean {
    if (Wire.text(todo, 'done_at') || Wire.text(todo, 'cancelled_at')) return false;
    const ask = Wire.object(todo, 'ask');
    if (Object.keys(ask).length === 0) return false;
    return Wire.text(ask, 'verdict') === 'needs_user' ||
      !!Wire.text(ask, 'question') ||
      !!Wire.text(ask, 'headline');
  }
  @Builder decisionVisualEvidenceSection(todoId: string, todo: Record<string, Object>) {
    if (this.images.visualScreenshotsFor(todoId, todo).length > 0) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('w42b2_images_section').replace('{count}', String(this.images.visualScreenshotsFor(todoId, todo).length)))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .width('100%')
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Start,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
        }) {
          ForEach(this.images.visualScreenshotsFor(todoId, todo), (shot: VisualEvidenceScreenshot) => {
            this.visualShotButton(todoId, todo, shot)
          }, (shot: VisualEvidenceScreenshot) => todoId + ':' + shot.id + ':' + shot.imageUrl + ':' + shot.previewUrl)
        }.width('100%')
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .onAppear(() => this.images.prefetchDecisionImages(todo))
      .id('tray.decision.visual_evidence.' + todoId)
    }
  }

  @Builder decisionInlineImagesSection(todoId: string, todo: Record<string, Object>) {
    if (this.images.decisionMachineId(todo) && this.images.decisionInlineImagePaths(todo).length > 0) {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Start,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
      }) {
        ForEach(this.images.decisionInlineImagePaths(todo), (filePath: string, idx: number) => {
          this.inlineImageButton(todoId, todo, filePath, idx)
        }, (filePath: string, idx: number) => String(idx) + ':' + filePath)
      }.width('100%').onAppear(() => this.images.prefetchDecisionImages(todo))
    }
  }

  @Builder trayProgressStepsBody(entry: TaskTrayRow, steps: RowStepsModel) {
    AssistantPlanOutline({
      entry: entry, steps: steps,
      avatarAligned: Boolean(resolveTrayRowAgentMeta(this.model, this.feed, entry, Date.now(), this.environment.isCompactSlab)),
      subtaskButton: (sub: RowStepsSubtask): void => this.traySubtaskButton(sub),
      openTaskButton: (row: TaskTrayRow): void => this.trayOpenTaskButton(row)
    })
  }

  @Builder trayTodoDecisionBody(entry: TaskTrayRow, todo: Record<string, Object>) {
    Column({ space: Tokens.spaceS }) {
      if (this.feed.isDecisionPutAside(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          justifyContent: FlexAlign.SpaceBetween,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          Text(tr('card_action_later'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          this.restoreButton(entry, todo)
        }.width('100%')
      } else if (this.decisionReceipt(todo) === 'pending') {
        Text(tr('card_action_recorded_pending'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .width('100%')
          .id('tray.decision.pending.' + entry.id)
      } else if (this.decisionReceipt(todo) === 'recorded') {
        Text(tr('card_action_recorded_supervisor'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('tray.decision.outcome.' + entry.id)
      } else if (this.decisionReceipt(todo) === 'done') {
        Text(tr('card_action_answer_recorded'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('tray.decision.outcome.' + entry.id)
      } else {
        if (this.images.decisionAskText(todo)) {
          Text(this.images.decisionProseText(todo, this.images.decisionAskText(todo)))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.environment.isCompactSlab))
            .fontColor(Colors.ink)
            .maxLines(shouldClampDecisionText(this.images.decisionProseText(todo, this.images.decisionAskText(todo)), false) ? 30 : 200)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .id('tray.decision.question.' + entry.id)
        }
        if (Wire.text(Wire.object(todo, 'ask'), 'detail')) {
          Text(this.images.decisionProseText(todo, Wire.text(Wire.object(todo, 'ask'), 'detail')))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.environment.isCompactSlab))
            .fontColor(Colors.secondary)
            .maxLines(shouldClampDecisionText(this.images.decisionProseText(todo, Wire.text(Wire.object(todo, 'ask'), 'detail')), false) ? 30 : 200)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .id('tray.decision.detail.' + entry.id)
        }
        if (Wire.text(Wire.object(todo, 'ask'), 'follow_up')) {
          Text(this.images.decisionProseText(todo, Wire.text(Wire.object(todo, 'ask'), 'follow_up')))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
            .padding(Tokens.spaceS)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .id('tray.decision.follow_up.' + entry.id)
        }
        this.decisionVisualEvidenceSection(entry.id, todo)
        this.decisionInlineImagesSection(entry.id, todo)
        if (!this.blockedChoiceFor(todo) && this.feed.decisionBlocker(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
          Column({ space: Tokens.spaceXxs }) {
            Text(tr('w42b2_recorded_refused_short'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needs)
              .width('100%')
          }
          .width('100%')
          .padding(Tokens.spaceS)
          .backgroundColor(Colors.needsWash)
          .borderRadius(Tokens.radiusControl)
          .id('tray.decision.blocker.' + entry.id)
        }
        if (this.blockedChoiceFor(todo)) {
          Column({ space: Tokens.spaceXs }) {
            Column({ space: Tokens.spaceXxs }) {
              Text(tr('w42b2_ask_blocked_kept').replace('{option}', this.blockedChoiceFor(todo)))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.needs)
                .width('100%')
              if (this.feed.decisionBlocker(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))?.dialog) {
                Text(this.feed.decisionBlocker(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))?.dialog || '')
                  .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontColor(Colors.needs)
                  .width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.spaceS)
            .backgroundColor(Colors.needsWash)
            .borderRadius(Tokens.radiusControl)
            .id('tray.decision.blocked_banner.' + entry.id)
            Text(tr('w42b2_dismiss_blocked_detail').replace('{option}', this.blockedChoiceFor(todo)))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
              this.blockedButtons(entry, todo)
            }.width('100%')
          }.width('100%').alignItems(HorizontalAlign.Start)
        } else {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
            this.decisionButtons(entry, todo, this.trayOwner + ':' + entry.key() + ':' + this.decisionRoundSuffix(entry))
          }.width('100%')

          if (this.canWriteOther(todo) &&
            this.feed.isDecisionReplyOpen(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
            Column({ space: Tokens.spaceXs }) {
              TextInput({
                text: this.feed.decisionReplyDraft(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))),
                placeholder: tr('card_action_reply_placeholder')
              })
                .width('100%')
                .constraintSize({ minHeight: Tokens.touch })
                .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyReading'))
                .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                .backgroundColor(Colors.subtle)
                .borderRadius(Tokens.radiusControl)
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .enabled(this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'sending')
                .onFocus(() => this.setWaveTrayInputFocus(true))
                .onBlur(() => this.setWaveTrayInputFocus(false))
                .onChange((val: string) => {
                  const key = this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
                  this.feed.setDecisionReplyDraft(key, val);
                })
                .id('tray.decision.reply_input.' + entry.id)

              if (this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'unsure') {
                Text(tr('card_action_reply_unsure'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.needsMark)
                  .width('100%')
                  .id('tray.decision.reply_unsure.' + entry.id)
              } else if (this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
                Text(
                  this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'card_action_recorded_refused'
                    ? tr('card_action_recorded_refused')
                    : this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))
                )
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(
                    this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'card_action_recorded_refused'
                      ? Colors.secondary
                      : Colors.danger
                  )
                  .width('100%')
              }

              Flex({
                wrap: FlexWrap.Wrap,
                justifyContent: FlexAlign.End,
                alignItems: ItemAlign.Center,
                alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
              }) {
                this.replyButtons(entry, todo)
              }.width('100%')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }
        }
        if (this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
          Text(this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  private todoAcceptanceRecheckHeadline(todo: Record<string, Object>): string {
    const recheck = parseAcceptanceRecheck(todo);
    if (!recheck) return tr('brief_row_recheck_loading');
    return tr('brief_row_recheck_returned').replace('{reason}', tr(acceptanceRecheckReasonKey(recheck.reason)));
  }

  @Builder trayTodoVerifyBody(entry: TaskTrayRow, todo: Record<string, Object>) {
    Column({ space: Tokens.spaceS }) {
      if (todoAcceptanceRecheckWaiting(this.feed, entry, todo)) {
        Column({ space: Tokens.spaceXs }) {
          Text(this.todoAcceptanceRecheckHeadline(todo))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .width('100%')
          if (parseAcceptanceRecheck(todo)) {
            Text(tr(acceptanceRecheckDetailKey(parseAcceptanceRecheck(todo)?.queued === true)))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
        }
        .width('100%')
        .padding(Tokens.spaceS)
        .backgroundColor(Colors.subtle)
        .borderRadius(Tokens.radiusControl)
        .id('tray.verify.recheck.' + entry.id)
      }
      if (todoVerifyRow(todo)['verdict']) {
        Text(foldCardText(Wire.text(todoVerifyRow(todo), 'verdict'), { maxLines: 3 }).text)
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .maxLines(3)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('tray.verify.summary.' + entry.id)
      }
      if (extractBriefRowDeliverables(todoVerifyRow(todo), entry.id).length > 0) {
        CardLinksView({
          links: extractBriefRowDeliverables(todoVerifyRow(todo), entry.id),
          todoId: entry.id,
          idPrefix: 'tray.verify.link.' + entry.id,
          compact: true,
          onLink: (address: string) => this.onLink(address)
        })
      }
      if (['returned', 'pending', 'already'].includes(
        this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))
      )) {
        Text(tr(
          this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'pending'
            ? 'card_action_verify_returned_delivering'
            : this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'already'
              ? 'brief_row_already'
              : 'card_action_verify_returned'
        ))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else if (this.feed.isVerifyReturnOpen(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
        Column({ space: Tokens.spaceXs }) {
          TextArea({
            text: this.feed.verifyReturnDraft(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))),
            placeholder: tr('card_action_verify_return_placeholder')
          })
            .width('100%')
            .constraintSize({ minHeight: 68 })
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .padding(Tokens.spaceS)
            .enabled(this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy')
            .onFocus(() => this.setWaveTrayInputFocus(true))
            .onBlur(() => this.setWaveTrayInputFocus(false))
            .onChange((v: string) => {
              const key = this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
              this.feed.setVerifyReturnDraft(key, v);
            })
            .id('tray.verify.return_input.' + entry.id)
          if (this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'stale') {
            Text(tr('card_action_verify_stale'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needsMark)
              .width('100%')
          } else if (this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'failed') {
            Text(
              this.feed.verifyReturnError(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) ||
              tr('failed')
            )
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
          Flex({
            wrap: FlexWrap.Wrap,
            justifyContent: FlexAlign.End,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
            this.returnButtons(entry, todo)
          }.width('100%')
        }.width('100%').alignItems(HorizontalAlign.Start)
      } else if (this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'pending') {
        Text(tr('card_action_recorded_pending'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else if (this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'recorded') {
        Text(tr('card_action_recorded_supervisor'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else if (['accepted', 'handled', 'already_handled'].includes(
        this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))
      )) {
        Text(tr('card_action_answer_recorded'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          this.verifyButtons(entry, todo)
        }.width('100%')
        if (this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
          Text(this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder trayTodoExpanded(entry: TaskTrayRow, owner: string) {
    Column({ space: Tokens.spaceS }) {
      if (entry.status === 'failed' && entry.resource) {
        TaskTrayStartActions({
          model: this.model,
          feed: this.feed,
          row: entry.resource!,
          visible: (): boolean => this.trayIsCurrent(owner)
        })
      }
      if (this.todoIsDecisionInteractive(entry.data)) {
        this.trayTodoDecisionBody(entry, entry.data)
      } else if (todoIsUserCheck(entry.data)) {
        this.trayTodoVerifyBody(entry, entry.data)
      } else if (entry.note && entry.note !== this.rowNote(entry)) {
        Text(entry.note)
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
      if (this.todoHasNeedsUserDecision(entry.data) && supportsSecondOpinion(this.model.features)) {
        SecondOpinionPanel({
          model: this.model,
          kind: 'decision',
          todoId: entry.id,
          decisionTitle: entry.title || Wire.text(entry.data, 'title'),
          decisionAsk: Wire.object(entry.data, 'ask'),
          askedAt: Wire.text(Wire.object(entry.data, 'ask'), 'asked_at'),
          currentHash: decisionHashFor(
            entry.id,
            entry.title || Wire.text(entry.data, 'title'),
            Wire.object(entry.data, 'ask'),
            Wire.text(Wire.object(entry.data, 'ask'), 'asked_at')
          ),
          manager: Wire.text(entry.data, 'manager') || this.feed.owner,
          readOnly: !this.active || !this.model.canApprove(),
          idPrefix: 'assistant.tray.second_opinion.' + entry.id
        })
      }
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
      }) {
        this.expandedTaskButtons(entry)
      }.width('100%')
    }
    .width('100%')
    .padding({ left: 42, right: Tokens.page, top: 4, bottom: 10 })
    .alignItems(HorizontalAlign.Start)
    .id('action-tray.todo-expanded.' + entry.id)
  }

  // ForEach retains the original todo and option callbacks even when the row's display text is unchanged.
  private decisionRoundSuffix(row: TaskTrayRow): string {
    if (row.kind !== 'todo') return '';
    const ask = Wire.object(row.data, 'ask');
    const review = Wire.object(row.data, 'decision_review');
    if (!Object.keys(ask).length && !Object.keys(review).length) return '';
    const card = Wire.object(ask, 'card');
    const parts: string[] = [Wire.text(ask, 'id') || Wire.text(ask, 'ask_id'), Wire.text(ask, 'asked_at'),
      Wire.text(row.data, 'origin'), Wire.text(ask, 'outcome'), Wire.text(ask, 'verdict'), Wire.text(ask, 'headline'),
      Wire.text(ask, 'question'), Wire.text(ask, 'detail'), Wire.text(ask, 'follow_up'), Wire.text(ask, 'recommend'),
      Wire.text(ask, 'delivery'), Wire.text(ask, 'chosen'), Wire.text(ask, 'deadline'), Wire.text(ask, 'state'),
      Wire.text(review, 'review_at'), Wire.text(review, 'dismissal_id'), Wire.text(card, 'card_class'),
      String(Array.isArray(card['actions'])), String(Wire.bool(row.data, 'done')), Wire.text(row.data, 'done_at')];
    for (const option of todoDecisionOptions(row.data)) {
      const permission = Wire.object(option, 'execution_permission');
      parts.push('option', Wire.identifier(option, 'id'), Wire.text(option, 'label'),
        Wire.text(permission, 'revision'), Wire.text(permission, 'mode'), Wire.text(permission, 'reason'));
    }
    for (const action of Wire.rows(card, 'actions')) {
      parts.push('action', Wire.text(action, 'key'), Wire.text(action, 'target'), String(Wire.bool(action, 'disabled')));
    }
    for (const response of this.todoFixedResponses(row.data)) parts.push('response', response);
    return parts.map((part: string): string => String(part.length) + ':' + part).join('');
  }

  @Builder taskRow(entry: TaskTrayRow) {
    Column() {
      this.rowButton(entry, (): string => this.trayDetail(entry), (): string => this.rowNote(entry),
        (): boolean => this.isTrayRowExpandableInPlace(entry))
      if (this.expandedEntry === entry.key() && entry.kind === 'todo' && (entry.bucket === 'needs' || entry.bucket === 'verify')) this.trayTodoExpanded(entry, this.trayOwner)
      if (this.expandedEntry === entry.key() && entry.kind === 'todo' && entry.bucket === 'progress' && this.rowStepsFor(entry)?.opens) this.trayProgressStepsBody(entry, this.rowStepsFor(entry)!)
      if (this.expandedEntry===entry.key() && entry.kind==='message') this.message(entry.data)
      if (this.expandedEntry === entry.key() && entry.kind === 'plan') this.renderPlan(entry.data, false, this.pinnedTrayPlan?.id === entry.id)
    }.width('100%').alignItems(HorizontalAlign.Start)
      .onAreaChange((_before:Area,area:Area) => this.alignOpenedTrayPlan(entry,area))
  }

  private summarySnapshotKey(summaryView: PinnedProgressView, owner: string): string {
    const viewRef = summaryView.view as Object | undefined;
    let refId = 0;
    if (viewRef && typeof viewRef === 'object') {
      const existing = this.summaryViewIds.get(viewRef);
      if (existing !== undefined) {
        refId = existing;
      } else {
        refId = this.nextSummaryViewId++;
        this.summaryViewIds.set(viewRef, refId);
      }
    }
    return owner + '\u0000' + summaryView.id + '\u0000' + summaryView.conversation + '\u0000' +
      String(summaryView.version) + '\u0000' + String(refId);
  }

  @Builder summaryStrip(summaryView: PinnedProgressView, owner: string) {
    PinnedProgressActionStrip({
      view: summaryView,
      onTriggerAction: (spec: ProgressCardActionSpec): void => {
        const isCurrent = (): boolean => {
          if (this.trayBucket !== 'summary' || !this.trayIsCurrent(owner)) return false;
          const current = this.summaryProgressView();
          return current !== null && current.id === summaryView.id && current.conversation === summaryView.conversation &&
            current.version === summaryView.version && current.view === summaryView.view;
        };
        if (isCurrent()) this.runProgressStripAction(summaryView, spec, isCurrent);
      }
    })
  }

  @Local private headerHeight: number = Tokens.controlBar;
  @Local private measuredRows: number = 0;

  // For a pinned plan the host has already capped the whole dock and set
  // aside the composer, action bar and measured plan footer.
  @Computed get pinnedBodyHeight(): number {
    const panelEdges = Tokens.spaceS + Tokens.spaceL + 2 * Tokens.hairline;
    const dockGaps = 3 * Tokens.gap + 3 * Tokens.fine;
    return Math.max(0, Math.floor(this.panelHeight - panelEdges - dockGaps));
  }

  @Computed get combinePinnedScroll(): boolean {
    return !!this.pinnedTrayPlan && (this.pinnedBodyHeight - this.headerHeight) < Tokens.touch;
  }

  @Computed get rowsHeight(): number {
    if (!this.pinnedTrayPlan) return this.panelHeight;
    if (this.combinePinnedScroll) return this.pinnedBodyHeight;
    const remaining = Math.max(0, this.pinnedBodyHeight - this.headerHeight);
    return Math.min(remaining, Math.ceil(this.measuredRows) || Tokens.touch);
  }

  @Builder trayHeader() {
    Flex({
      wrap: FlexWrap.Wrap,
      alignItems: ItemAlign.Center,
      alignContent: FlexAlign.Center,
      space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) }
    }) {
      Text(
        this.trayBucket === 'summary'
          ? summaryTrayHeaderText(
              summaryTrayTitle(this.summaryProgressView(), tr('summary_entry_title')),
              summaryEntryCount(this.summaryProgressView())
            )
          : this.showTitleCount
            ? tr('card_action_section_count')
                .replace('{title}', this.bucketLabel)
                .replace('{count}', String(this.bucketCount))
            : this.bucketLabel
      )
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary)
        .flexGrow(1)
        .flexShrink(1)
        .id('action-tray.title')
      this.headerButtons()
    }.width('100%').padding({ left: Tokens.page, right: Tokens.fine }).constraintSize({ minHeight: Tokens.controlBar })
      .onAreaChange((_old: Area, area: Area): void => { this.headerHeight = Math.ceil(Number(area.height)); })
  }

  @Builder trayList() {
    Column() {
      if (!this.combinePinnedScroll) {
        this.trayHeader()
      }
      Scroll(this.trayScroller) {
        Column() {
          if (this.combinePinnedScroll) {
            this.trayHeader()
          }
          Column() {
            if (this.trayBucket === 'summary') {
              if (this.summaryProgressView()) {
                Column({ space: Tokens.spaceS }) {
                  if (this.summaryProgressView()?.status) {
                    Text(this.summaryProgressView()?.status || '')
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                      .width('100%')
                      .padding({ left: Tokens.page, right: Tokens.page, top: 2 })
                      .id('action-tray.summary-status')
                  }
                  ForEach(this.summaryProgressView() ? [this.summaryProgressView()!] : [], (summaryView: PinnedProgressView) => {
                    this.summaryStrip(summaryView, this.trayOwner)
                  }, (summaryView: PinnedProgressView): string => this.summarySnapshotKey(summaryView, this.trayOwner))
                  AssistantViewCard({
                    model: this.model,
                    feed: this.feed,
                    item: summaryEnvelopeItem(this.summaryProgressView()),
                    cardKey: this.summaryProgressView()?.id || '',
                    active: this.active && this.trayOpen && this.trayBucket === 'summary',
                    showTitle: false,
                    stripLeadingStatus: true,
                    onLink: (address: string): void => this.onLink(address),
                    onOpenResource: (address: string): void => this.openCardResource(address)
                  })
                }
                .width('100%')
                .padding({ left: 8, right: 8, bottom: 8 })
                .alignItems(HorizontalAlign.Start)
                .id('action-tray.summary-card')
              } else {
                Text(tr('summary_empty'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .padding(16)
                  .id('action-tray.empty')
              }
            } else {
              ForEach(this.visibleRows,(row:TaskTrayRow) => {
                if (row.groupHeading) Text(this.trayGroupTitle(row.groupHeading))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium).fontColor(Colors.secondary).textAlign(TextAlign.Start)
                  .padding({left:Tokens.page,right:Tokens.page,top:6,bottom:2}).width('100%').constraintSize({minHeight:24}).id('chat.tasks.group.'+row.groupHeading)
                this.taskRow(row)
              }, (row: TaskTrayRow): string => this.trayOwner + ':' + row.bucket + ':' + row.key() + ':' + row.title + ':' +
                row.status + ':' + row.note + ':' + row.groupHeading + ':' + String(row.agentCount) + ':' +
                String(row.waitingForOwner) + ':' + this.decisionRoundSuffix(row))
              if (!this.visibleRows.length) Text(this.trayEmptyText(this.trayBucket))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary).padding(16)
              if (this.feed.todoError) Text(tr(this.feed.todoError))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
            }
          }.width('100%').padding({ bottom: Tokens.spaceM })
            .onAreaChange((_old: Area, area: Area): void => {
              this.measuredRows = Number(area.height);
              this.onContentHeight(this.measuredRows);
            })
        }.width('100%')
      }.width('100%').height(this.rowsHeight)
        .align(Alignment.TopStart).scrollBar(BarState.Auto).fadingEdge(true).id('action-tray.rows')
      if (this.pinnedTrayPlan) this.pinnedPlanActions(this.pinnedTrayPlan!,this.trayOwner)
    }.width('100%').alignItems(HorizontalAlign.Start).padding({ bottom: Tokens.spaceS }).margin({ bottom: Tokens.spaceL })
      .backgroundColor(this.environment.dark ? Colors.sheetCard : Colors.surface)
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.environment.dark),radius:Tokens.radiusPanel})
      .borderRadius(Tokens.radiusPanel)
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .transition(Motion.slideFade(this.environment.reduceMotion, 8))
      .id('chat.tasks.tray')
  }

  private trayEmptyText(bucket: string): string {
    if (bucket === 'verify') return tr('chat_tray_empty_verify');
    if (bucket === 'parked') return tr('chat_tray_empty_parked');
    if (bucket === 'review') return tr('chat_tray_empty_review');
    return tr('empty');
  }
}
