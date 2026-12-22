import { fileIo } from '@kit.CoreFileKit';
import { image } from '@kit.ImageKit';
import { photoAccessHelper } from '@kit.MediaLibraryKit';
import { textRecognition } from '@kit.CoreVisionKit';

export const MAX_OCR_CHARS: number = 32768;
export const MAX_OCR_BLOCKS: number = 200;
export const MAX_SCAN_PAGES: number = 20;
export const MAX_SCAN_COMBINED_CHARS: number = 65536;

export interface OcrPickResult {
  cancelled: boolean;
  supported: boolean;
  text: string;
}

export interface StructuredOcrPoint {
  x: number;
  y: number;
}

export interface StructuredOcrLine {
  text: string;
  cornerPoints?: StructuredOcrPoint[];
}

export interface StructuredOcrBlock {
  text: string;
  lines: StructuredOcrLine[];
}

export interface StructuredOcrResult {
  supported: boolean;
  text: string;
  blocks: StructuredOcrBlock[];
  characters: number;
  truncated: boolean;
  onDevice: boolean;
}

export interface DocumentScanRequest {
  maxPages: number;
  docType: 'doc' | 'sheet';
}

export interface DocumentScanPageResult {
  index: number;
  uri: string;
  text: string;
  blockCount: number;
}

export interface DocumentScanResult {
  supported: boolean;
  cancelled: boolean;
  docType: 'doc' | 'sheet';
  pages: DocumentScanPageResult[];
  combinedText: string;
  truncated: boolean;
  onDevice: boolean;
}

export type InteractiveDocumentScannerHandler = (request: DocumentScanRequest) => Promise<string[]>;
export type InteractiveDocumentScannerCanceller = () => void;

class DocumentScanBridgeImpl {
  private interactiveHandler: InteractiveDocumentScannerHandler | undefined;
  private cancelHandler: InteractiveDocumentScannerCanceller | undefined;

  registerInteractiveScanner(
    handler: InteractiveDocumentScannerHandler,
    canceller?: InteractiveDocumentScannerCanceller
  ): void {
    this.interactiveHandler = handler;
    this.cancelHandler = canceller;
  }

  clearInteractiveScanner(handler?: InteractiveDocumentScannerHandler): void {
    if (!handler || this.interactiveHandler === handler) {
      this.interactiveHandler = undefined;
      this.cancelHandler = undefined;
    }
  }

  cancelActive(): void {
    try { this.cancelHandler?.(); } catch (_) { }
  }

  hasInteractiveScanner(): boolean {
    return !!this.interactiveHandler;
  }

  async captureUris(request: DocumentScanRequest): Promise<string[]> {
    if (!this.interactiveHandler) return [];
    return await this.interactiveHandler(request);
  }
}

export const documentScanBridge: DocumentScanBridgeImpl = new DocumentScanBridgeImpl();

export class NativeVisionTools {
  private static ocrQueue: Promise<void> = Promise.resolve();

  private static runSerializedOcr<T>(task: () => Promise<T>): Promise<T> {
    const previous = NativeVisionTools.ocrQueue;
    let releaseQueue: () => void = (): void => {};
    const current = new Promise<void>((resolve: () => void): void => {
      releaseQueue = resolve;
    });
    NativeVisionTools.ocrQueue = previous.then((): Promise<void> => current, (): Promise<void> => current);
    return previous.then(task, task).finally((): void => {
      releaseQueue();
    });
  }

  static isImageAnalyzerSupported(): boolean {
    try {
      return canIUse('SystemCapability.AI.VisionImageAnalyzer');
    } catch (_) {
      return false;
    }
  }

  static isOcrSupported(): boolean {
    try {
      return canIUse('SystemCapability.AI.OCR.TextRecognition');
    } catch (_) {
      return false;
    }
  }

  static isDocScanSupported(): boolean {
    try {
      return canIUse('SystemCapability.AI.Component.DocScan');
    } catch (_) {
      return false;
    }
  }

  static async recognizeStructuredFromPixelMap(pixelMap: image.PixelMap | undefined): Promise<StructuredOcrResult> {
    if (!pixelMap || !NativeVisionTools.isOcrSupported()) {
      return { supported: NativeVisionTools.isOcrSupported(), text: '', blocks: [], characters: 0, truncated: false, onDevice: true };
    }
    return NativeVisionTools.runSerializedOcr<StructuredOcrResult>(async (): Promise<StructuredOcrResult> => {
      let initialized = false;
      try {
        initialized = await textRecognition.init();
        if (!initialized) {
          return { supported: true, text: '', blocks: [], characters: 0, truncated: false, onDevice: true };
        }
        const result = await textRecognition.recognizeText({ pixelMap: pixelMap }, { isDirectionDetectionSupported: true });
        const rawText = (result?.value || '').trim();
        let truncated = rawText.length > MAX_OCR_CHARS;
        const text = truncated ? rawText.slice(0, MAX_OCR_CHARS) : rawText;
        const blocks: StructuredOcrBlock[] = [];
        const rawBlocks = result?.blocks || [];
        if (rawBlocks.length > MAX_OCR_BLOCKS) truncated = true;
        let budgetChars = MAX_OCR_CHARS;
        for (let bi = 0; bi < rawBlocks.length && blocks.length < MAX_OCR_BLOCKS && budgetChars > 0; bi++) {
          const block = rawBlocks[bi];
          const lines: StructuredOcrLine[] = [];
          const rawLines = block.lines || [];
          for (const line of rawLines) {
            if (budgetChars <= 0) { truncated = true; break; }
            const rawLineText = (line.value || '').trim();
            if (!rawLineText) continue;
            const clippedLine = rawLineText.length > budgetChars ? rawLineText.slice(0, budgetChars) : rawLineText;
            if (clippedLine.length < rawLineText.length) truncated = true;
            budgetChars -= clippedLine.length;
            const pts = (line.cornerPoints || []).map((pt: textRecognition.PixelPoint): StructuredOcrPoint => ({
              x: Math.round(pt.x),
              y: Math.round(pt.y)
            }));
            const entry: StructuredOcrLine = { text: clippedLine };
            if (pts.length > 0) entry.cornerPoints = pts;
            lines.push(entry);
          }
          const blockText = (block.value || lines.map((l: StructuredOcrLine) => l.text).join('\n')).trim().slice(0, MAX_OCR_CHARS);
          if (blockText || lines.length > 0) {
            blocks.push({ text: blockText, lines: lines });
          }
        }
        return {
          supported: true,
          text: text,
          blocks: blocks,
          characters: text.length,
          truncated: truncated,
          onDevice: true
        };
      } catch (_) {
        return { supported: true, text: '', blocks: [], characters: 0, truncated: false, onDevice: true };
      } finally {
        if (initialized) {
          try { await textRecognition.release(); } catch (_) {}
        }
      }
    });
  }

  static async recognizeTextFromPixelMap(pixelMap: image.PixelMap | undefined): Promise<string> {
    const res = await NativeVisionTools.recognizeStructuredFromPixelMap(pixelMap);
    return res.text;
  }

  static async recognizeStructuredFromUri(uri: string, maxDimension: number = 2048): Promise<StructuredOcrResult> {
    if (!uri || !NativeVisionTools.isOcrSupported()) {
      return { supported: NativeVisionTools.isOcrSupported(), text: '', blocks: [], characters: 0, truncated: false, onDevice: true };
    }
    const clampedMax = Math.max(256, Math.min(4096, Math.round(maxDimension || 2048)));
    let file: fileIo.File | undefined = undefined;
    let source: image.ImageSource | undefined = undefined;
    let pixelMap: image.PixelMap | undefined = undefined;
    try {
      file = fileIo.openSync(uri, fileIo.OpenMode.READ_ONLY);
      source = image.createImageSource(file.fd);
      const info = await source.getImageInfo();
      const maxDim = Math.max(info.size.width, info.size.height);
      const scale = maxDim > clampedMax ? clampedMax / maxDim : 1;
      pixelMap = await source.createPixelMap({
        desiredPixelFormat: image.PixelMapFormat.RGBA_8888,
        desiredSize: {
          width: Math.max(1, Math.round(info.size.width * scale)),
          height: Math.max(1, Math.round(info.size.height * scale))
        }
      });
      return await NativeVisionTools.recognizeStructuredFromPixelMap(pixelMap);
    } catch (_) {
      return { supported: true, text: '', blocks: [], characters: 0, truncated: false, onDevice: true };
    } finally {
      try { await pixelMap?.release(); } catch (_) {}
      try { await source?.release(); } catch (_) {}
      if (file) {
        try { fileIo.closeSync(file); } catch (_) {}
      }
    }
  }

  static async recognizeTextFromUri(uri: string): Promise<string> {
    const res = await NativeVisionTools.recognizeStructuredFromUri(uri, 2048);
    return res.text;
  }

  static async scanDocumentPages(
    maxPages: number = 5,
    docType: 'doc' | 'sheet' = 'doc',
    runOcr: boolean = true,
    providedUris: string[] = []
  ): Promise<DocumentScanResult> {
    if (!NativeVisionTools.isDocScanSupported()) {
      return { supported: false, cancelled: false, docType: docType, pages: [], combinedText: '', truncated: false, onDevice: true };
    }
    const clampedMax = Math.max(1, Math.min(MAX_SCAN_PAGES, Math.round(maxPages || 5)));
    let uris = providedUris.filter((u: string) => typeof u === 'string' && u.trim().length > 0).slice(0, clampedMax);
    if (uris.length === 0) {
      if (documentScanBridge.hasInteractiveScanner()) {
        try {
          uris = (await documentScanBridge.captureUris({ maxPages: clampedMax, docType: docType })).slice(0, clampedMax);
        } catch (_) {
          uris = [];
        }
      } else {
        try {
          const picker = new photoAccessHelper.PhotoViewPicker();
          const picked = await picker.select({
            MIMEType: photoAccessHelper.PhotoViewMIMETypes.IMAGE_TYPE,
            maxSelectNumber: clampedMax
          });
          uris = (picked?.photoUris || []).slice(0, clampedMax);
        } catch (_) {
          uris = [];
        }
      }
    }
    if (uris.length === 0) {
      return { supported: true, cancelled: true, docType: docType, pages: [], combinedText: '', truncated: false, onDevice: true };
    }
    const pages: DocumentScanPageResult[] = [];
    const textChunks: string[] = [];
    let combinedBudget = MAX_SCAN_COMBINED_CHARS;
    let truncated = false;
    for (let i = 0; i < uris.length; i++) {
      const uri = uris[i];
      let pageText = '';
      let blockCount = 0;
      if (runOcr && NativeVisionTools.isOcrSupported()) {
        const ocr = await NativeVisionTools.recognizeStructuredFromUri(uri, 2048);
        if (ocr.truncated) truncated = true;
        if (ocr.text.length > combinedBudget) {
          pageText = ocr.text.slice(0, Math.max(0, combinedBudget));
          truncated = true;
        } else {
          pageText = ocr.text;
        }
        combinedBudget = Math.max(0, combinedBudget - pageText.length);
        blockCount = ocr.blocks.length;
      }
      pages.push({ index: i + 1, uri: uri, text: pageText, blockCount: blockCount });
      if (pageText) textChunks.push(pageText);
    }
    return {
      supported: true,
      cancelled: false,
      docType: docType,
      pages: pages,
      combinedText: textChunks.join('\n\n'),
      truncated: truncated,
      onDevice: true
    };
  }

  static async pickImageAndRecognizeText(): Promise<OcrPickResult> {
    if (!NativeVisionTools.isOcrSupported()) {
      return { cancelled: false, supported: false, text: '' };
    }
    try {
      const picker = new photoAccessHelper.PhotoViewPicker();
      const res = await picker.select({
        MIMEType: photoAccessHelper.PhotoViewMIMETypes.IMAGE_TYPE,
        maxSelectNumber: 1
      });
      const uris = res?.photoUris || [];
      if (uris.length === 0) {
        return { cancelled: true, supported: true, text: '' };
      }
      const text = await NativeVisionTools.recognizeTextFromUri(uris[0]);
      return { cancelled: false, supported: true, text: text };
    } catch (_) {
      return { cancelled: true, supported: true, text: '' };
    }
  }
}
