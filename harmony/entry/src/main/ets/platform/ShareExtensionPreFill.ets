import type { TodoEntityPrefill } from '../core/NlpEntityFallback';
import { buildTodoPrefillFromEntities, extractFallbackEntities } from '../core/NlpEntityFallback';
import type {
  ShareExtensionPayload,
  SharePrefillMergeResult
} from '../core/ShareExtensionFlow';
import {
  MAX_SHARE_EXT_OCR_TEXT,
  isSharedProviderUri,
  mergeSharePrefill
} from '../core/ShareExtensionFlow';
import { NativeNlpEntities } from './NativeNlpEntities';
import { NativeVisionTools } from './NativeVisionTools';

const MAX_OCR_SHARE_IMAGES: number = 3;

export interface SharePreFillRunResult {
  ocrSupported: boolean;
  nlpSupported: boolean;
  ocrAttempted: boolean;
  ocrText: string;
  prefill: TodoEntityPrefill;
  merged: SharePrefillMergeResult;
}

/**
 * Lightweight reactive bridge connecting PersonaShareExtensionAbility.onSessionCreate
 * (including async systemShare.getSharedData resolution) to ShareSheetPage without leaks.
 */
export class ShareLaunchBridge {
  payloadJson: string = '';
  disposed: boolean = false;
  private listener: ((json: string) => void) | undefined = undefined;

  subscribe(fn: (json: string) => void): void {
    this.listener = fn;
  }

  unsubscribe(): void {
    this.listener = undefined;
  }

  publish(json: string): void {
    if (this.disposed) return;
    this.payloadJson = json;
    if (this.listener) {
      this.listener(json);
    }
  }
}

/**
 * On-device pre-upload Vision OCR and NaturalLanguageKit entity extraction for ShareExtensionAbility.
 * Gracefully degrades to filename summaries and pure-TS fallback entity parsing when device kits
 * or SystemCapabilities are unavailable (e.g., emulators or older HarmonyOS releases).
 */
export class ShareExtensionPreFill {
  static isOcrAvailable(): boolean {
    try {
      return canIUse('SystemCapability.AI.OCR.TextRecognition') && NativeVisionTools.isOcrSupported();
    } catch (_) {
      return false;
    }
  }

  static isNlpAvailable(): boolean {
    try {
      return canIUse('SystemCapability.AI.NaturalLanguage.TextProcessing') && NativeNlpEntities.isSupported();
    } catch (_) {
      return false;
    }
  }

  static async recognizeSharedImages(payload: ShareExtensionPayload): Promise<string> {
    if (!ShareExtensionPreFill.isOcrAvailable()) return '';
    const imageUris: string[] = [];
    for (let i = 0; i < payload.mediaItems.length && imageUris.length < MAX_OCR_SHARE_IMAGES; i++) {
      const item = payload.mediaItems[i];
      if (item.isImage && isSharedProviderUri(item.uri)) {
        imageUris.push(item.uri);
      }
    }
    if (imageUris.length === 0) return '';

    const chunks: string[] = [];
    let budget = MAX_SHARE_EXT_OCR_TEXT;
    for (let i = 0; i < imageUris.length && budget > 0; i++) {
      try {
        const res = await NativeVisionTools.recognizeStructuredFromUri(imageUris[i], 2048);
        const text = (res?.text || '').trim();
        if (!text) continue;
        const clipped = text.length > budget ? text.slice(0, budget) : text;
        chunks.push(clipped);
        budget -= clipped.length;
      } catch (_) {
        // Ignore single-image OCR errors and continue with remaining images or fallback summary.
      }
    }
    return chunks.join('\n\n').slice(0, MAX_SHARE_EXT_OCR_TEXT).trim();
  }

  static async extractTextAndEntities(
    payload: ShareExtensionPayload,
    runOcr: boolean = true,
    referenceMs: number = Date.now()
  ): Promise<SharePreFillRunResult> {
    const ocrSupported = ShareExtensionPreFill.isOcrAvailable();
    const nlpSupported = ShareExtensionPreFill.isNlpAvailable();
    let ocrText = '';
    if (runOcr && ocrSupported) {
      ocrText = await ShareExtensionPreFill.recognizeSharedImages(payload);
    }

    const nlpInputParts: string[] = [];
    if (payload.title) nlpInputParts.push(payload.title);
    if (payload.text) nlpInputParts.push(payload.text);
    if (ocrText) nlpInputParts.push(ocrText);
    if (payload.url) nlpInputParts.push(payload.url);
    const combinedInput = nlpInputParts.join('\n').trim();

    let prefill: TodoEntityPrefill;
    if (combinedInput) {
      try {
        prefill = await NativeNlpEntities.extractTodoPrefill(combinedInput, referenceMs);
      } catch (_) {
        prefill = buildTodoPrefillFromEntities(extractFallbackEntities(combinedInput, referenceMs), 'fallback');
      }
    } else {
      prefill = buildTodoPrefillFromEntities([], 'fallback');
    }

    const merged = mergeSharePrefill(payload, ocrText, prefill);
    return {
      ocrSupported: ocrSupported,
      nlpSupported: nlpSupported,
      ocrAttempted: runOcr,
      ocrText: merged.ocrText,
      prefill: prefill,
      merged: merged
    };
  }
}
