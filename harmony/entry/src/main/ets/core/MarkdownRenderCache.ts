/**
 * Pure TypeScript cache, serialized render queue, SHA-256 keying, CSP/URL sandbox guards,
 * and readable text fallback for offline ArkWeb KaTeX + Mermaid rendering.
 * Zero ArkUI dependencies so Node host tests execute directly.
 */

export type MarkdownRenderKind = 'inlineMath' | 'displayMath' | 'mermaid';

export const RENDER_CACHE_VERSION: string = '11';
export const RENDER_HTML_URL: string = 'resource://rawfile/render/render.html';
export const RENDER_CSP: string =
  "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src data:; img-src data:";
export const RENDER_MAX_WIDTH_VP: number = 2048;

export interface MarkdownRenderEntry {
  readonly key: string;
  readonly kind: MarkdownRenderKind;
  readonly widthVp: number;
  readonly heightVp: number;
  readonly pngBase64?: string;
  readonly svgMarkup?: string;
  readonly diskPath?: string;
  readonly byteCost: number;
}

export interface MarkdownRenderJobSpec {
  readonly key: string;
  readonly kind: MarkdownRenderKind;
  readonly source: string;
  readonly dark: boolean;
  readonly points: number;
}

function decodeNextPercentLayer(value: string): string {
  return value.replace(/(?:%[0-9a-fA-F]{2})+/g, (chunk: string): string => {
    try {
      return decodeURIComponent(chunk);
    } catch (_) {
      return chunk.replace(/%[0-9a-fA-F]{2}/g, (single: string): string => {
        const code = parseInt(single.slice(1), 16);
        return code < 0x80 ? String.fromCharCode(code) : single;
      });
    }
  });
}

function isSafeRawfilePath(rawTail: string): boolean {
  if (!rawTail || /[\u0000-\u001f\u007f\s\\]/.test(rawTail)) return false;
  const rawPath = rawTail.split(/[?#]/)[0];
  if (!rawPath) return false;
  const rawSegments = rawPath.split('/');
  for (let i = 0; i < rawSegments.length; i++) {
    const seg = rawSegments[i];
    if (seg === '..' || seg === '.') return false;
    let decodedSeg: string;
    try {
      decodedSeg = decodeURIComponent(seg);
    } catch (_) {
      return false;
    }
    if (decodedSeg.includes('/') || decodedSeg.includes('\\')) return false;
  }
  let current: string;
  try {
    current = decodeURIComponent(rawPath);
  } catch (_) {
    return false;
  }
  for (let pass = 0; pass < 4; pass++) {
    if (/[\u0000-\u001f\u007f\s\\]/.test(current)) return false;
    const parts = current.split('/');
    for (let i = 0; i < parts.length; i++) {
      if (parts[i] === '..' || parts[i] === '.') return false;
    }
    const next = decodeNextPercentLayer(current);
    if (next === current) return true;
    current = next;
  }
  return false;
}

export function isAllowedMarkdownRenderUrl(rawUrl: string): boolean {
  const trimmed = (rawUrl || '').trim();
  if (!trimmed || /[\u0000-\u001f\u007f]/.test(trimmed)) return false;
  const lower = trimmed.toLowerCase();
  if (lower === 'about:blank') return true;
  if (lower.startsWith('data:')) {
    return lower.startsWith('data:image/') || lower.startsWith('data:font/') || lower.startsWith('data:application/font');
  }
  if (lower.startsWith('resource://rawfile/')) {
    return isSafeRawfilePath(trimmed.slice('resource://rawfile/'.length));
  }
  return false;
}

function encodeUtf8Bytes(input: string): Uint8Array {
  const out: number[] = [];
  for (let i = 0; i < input.length; i++) {
    let cp = input.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff) {
      if (i + 1 < input.length) {
        const next = input.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
          i++;
        } else {
          cp = 0xfffd;
        }
      } else {
        cp = 0xfffd;
      }
    } else if (cp >= 0xdc00 && cp <= 0xdfff) {
      cp = 0xfffd;
    }
    if (cp < 0x80) {
      out.push(cp);
    } else if (cp < 0x800) {
      out.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f));
    } else if (cp < 0x10000) {
      out.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
    } else {
      out.push(
        0xf0 | (cp >> 18),
        0x80 | ((cp >> 12) & 0x3f),
        0x80 | ((cp >> 6) & 0x3f),
        0x80 | (cp & 0x3f)
      );
    }
  }
  return new Uint8Array(out);
}

const SHA256_K: readonly number[] = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2
];

function rotr(value: number, bits: number): number {
  return (value >>> bits) | (value << (32 - bits));
}

export function sha256Hex(text: string): string {
  const bytes = encodeUtf8Bytes(text);
  const bitLen = bytes.length * 8;
  const paddedLen = Math.ceil((bytes.length + 9) / 64) * 64;
  const buf = new Uint8Array(paddedLen);
  buf.set(bytes);
  buf[bytes.length] = 0x80;
  const high = Math.floor(bitLen / 0x100000000);
  const low = bitLen >>> 0;
  buf[paddedLen - 8] = (high >>> 24) & 0xff;
  buf[paddedLen - 7] = (high >>> 16) & 0xff;
  buf[paddedLen - 6] = (high >>> 8) & 0xff;
  buf[paddedLen - 5] = high & 0xff;
  buf[paddedLen - 4] = (low >>> 24) & 0xff;
  buf[paddedLen - 3] = (low >>> 16) & 0xff;
  buf[paddedLen - 2] = (low >>> 8) & 0xff;
  buf[paddedLen - 1] = low & 0xff;

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;

  const w = new Int32Array(64);
  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) {
      const p = offset + i * 4;
      w[i] = (buf[p] << 24) | (buf[p + 1] << 16) | (buf[p + 2] << 8) | buf[p + 3];
    }
    for (let i = 16; i < 64; i++) {
      const s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3);
      const s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10);
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) | 0;
    }
    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;
    let f = h5;
    let g = h6;
    let h = h7;
    for (let i = 0; i < 64; i++) {
      const S1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
      const ch = (e & f) ^ (~e & g);
      const temp1 = (h + S1 + ch + SHA256_K[i] + w[i]) | 0;
      const S0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const temp2 = (S0 + maj) | 0;
      h = g;
      g = f;
      f = e;
      e = (d + temp1) | 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) | 0;
    }
    h0 = (h0 + a) | 0;
    h1 = (h1 + b) | 0;
    h2 = (h2 + c) | 0;
    h3 = (h3 + d) | 0;
    h4 = (h4 + e) | 0;
    h5 = (h5 + f) | 0;
    h6 = (h6 + g) | 0;
    h7 = (h7 + h) | 0;
  }
  const words = [h0, h1, h2, h3, h4, h5, h6, h7];
  return words.map((word: number) => (word >>> 0).toString(16).padStart(8, '0')).join('');
}

export function renderCacheKey(kind: MarkdownRenderKind, source: string, dark: boolean, points: number): string {
  const id = [
    RENDER_CACHE_VERSION,
    kind,
    source,
    kind === 'mermaid' && dark ? 'dark' : '',
    String(Math.trunc(points * 10))
  ].join('\n');
  return sha256Hex(id).slice(0, 32);
}

const MATH_REPLACEMENTS: readonly [RegExp, string][] = [
  [/\\frac\{([^{}]+)\}\{([^{}]+)\}/g, '($1)/($2)'],
  [/\\text\{([^{}]+)\}/g, '$1'],
  [/\\mathrm\{([^{}]+)\}/g, '$1'],
  [/\\mathbf\{([^{}]+)\}/g, '$1'],
  [/\\sqrt\{([^{}]+)\}/g, '√($1)'],
  [/\\sqrt\b/g, '√'],
  [/\\sum\b/g, '∑'],
  [/\\prod\b/g, '∏'],
  [/\\int\b/g, '∫'],
  [/\\infty\b/g, '∞'],
  [/\\partial\b/g, '∂'],
  [/\\nabla\b/g, '∇'],
  [/\\alpha\b/g, 'α'],
  [/\\beta\b/g, 'β'],
  [/\\gamma\b/g, 'γ'],
  [/\\delta\b/g, 'δ'],
  [/\\Delta\b/g, 'Δ'],
  [/\\epsilon\b/g, 'ε'],
  [/\\theta\b/g, 'θ'],
  [/\\lambda\b/g, 'λ'],
  [/\\mu\b/g, 'μ'],
  [/\\pi\b/g, 'π'],
  [/\\sigma\b/g, 'σ'],
  [/\\phi\b/g, 'φ'],
  [/\\omega\b/g, 'ω'],
  [/\\Omega\b/g, 'Ω'],
  [/\\leq\b|\\le\b/g, '≤'],
  [/\\geq\b|\\ge\b/g, '≥'],
  [/\\neq\b|\\ne\b/g, '≠'],
  [/\\approx\b/g, '≈'],
  [/\\equiv\b/g, '≡'],
  [/\\times\b/g, '×'],
  [/\\cdot\b/g, '·'],
  [/\\pm\b/g, '±'],
  [/\\div\b/g, '÷'],
  [/\\rightarrow\b|\\to\b/g, '→'],
  [/\\leftarrow\b/g, '←'],
  [/\\Rightarrow\b/g, '⇒'],
  [/\\leftrightarrow\b/g, '↔'],
  [/\\in\b/g, '∈'],
  [/\\notin\b/g, '∉'],
  [/\\subset\b/g, '⊂'],
  [/\\forall\b/g, '∀'],
  [/\\exists\b/g, '∃'],
  [/\\left\(/g, '('],
  [/\\right\)/g, ')'],
  [/\\left\[/g, '['],
  [/\\right\]/g, ']']
];

export function formatMathFallback(tex: string): string {
  let out = (tex || '').trim();
  for (let i = 0; i < MATH_REPLACEMENTS.length; i++) {
    out = out.replace(MATH_REPLACEMENTS[i][0], MATH_REPLACEMENTS[i][1]);
  }
  return out.replace(/\s+/g, ' ').trim();
}

export function extractMermaidSummary(source: string): string {
  const lines = (source || '')
    .split(/\r?\n/)
    .map((line: string) => line.trim())
    .filter((line: string) => line.length > 0 && !line.startsWith('%%'));
  return lines[0] || 'mermaid';
}

export function normalizedRenderByteCost(cost: number): number {
  if (!Number.isFinite(cost)) return 0;
  return Math.max(1, Math.ceil(cost));
}

export interface RenderCacheStoreResult {
  readonly admitted: boolean;
  readonly evictedKeys: string[];
}

interface PendingJobRecord {
  readonly spec: MarkdownRenderJobSpec;
  readonly waiters: Set<string>;
}

export class MarkdownRenderMemoryCache {
  private readonly entries = new Map<string, MarkdownRenderEntry>();
  private readonly entryCosts = new Map<string, number>();
  private readonly failures = new Map<string, string>();
  private readonly jobs = new Map<string, PendingJobRecord>();
  private readonly waiting: string[] = [];
  private activeKey: string = '';
  private totalBytes: number = 0;
  private readonly maxBytes: number;
  private readonly maxFailures: number;

  constructor(maxBytes: number = 48 * 1024 * 1024, maxFailures: number = 256) {
    this.maxBytes = Number.isFinite(maxBytes) ? Math.max(0, Math.floor(maxBytes)) : 0;
    this.maxFailures = Number.isFinite(maxFailures) ? Math.max(0, Math.floor(maxFailures)) : 0;
  }

  getCached(key: string): MarkdownRenderEntry | undefined {
    const hit = this.entries.get(key);
    if (!hit) return undefined;
    this.entries.delete(key);
    this.entries.set(key, hit);
    return hit;
  }

  peekCached(key: string): MarkdownRenderEntry | undefined {
    return this.entries.get(key);
  }

  getFailure(key: string): string | undefined {
    return this.failures.get(key);
  }

  storeSuccess(entry: MarkdownRenderEntry): void {
    this.storeSuccessChecked(entry);
  }

  storeSuccessChecked(entry: MarkdownRenderEntry): RenderCacheStoreResult {
    const evictedKeys: string[] = [];
    this.failures.delete(entry.key);
    const cost = normalizedRenderByteCost(entry.byteCost);
    if (this.maxBytes <= 0) {
      this.entries.forEach((_value: MarkdownRenderEntry, key: string): void => {
        evictedKeys.push(key);
      });
      this.entries.clear();
      this.entryCosts.clear();
      this.totalBytes = 0;
      return { admitted: false, evictedKeys };
    }
    if (cost <= 0 || cost > this.maxBytes) {
      if (this.entries.has(entry.key)) {
        const oldCost = this.entryCosts.get(entry.key) ?? 1;
        this.entries.delete(entry.key);
        this.entryCosts.delete(entry.key);
        this.totalBytes = Math.max(0, this.totalBytes - oldCost);
        if (this.entries.size === 0) this.totalBytes = 0;
        evictedKeys.push(entry.key);
      }
      return { admitted: false, evictedKeys };
    }
    if (this.entries.has(entry.key)) {
      const oldCost = this.entryCosts.get(entry.key) ?? 1;
      this.entries.delete(entry.key);
      this.entryCosts.delete(entry.key);
      this.totalBytes = Math.max(0, this.totalBytes - oldCost);
      if (this.entries.size === 0) this.totalBytes = 0;
    }
    while (this.entries.size > 0 && this.totalBytes + cost > this.maxBytes) {
      const oldest = this.entries.keys().next();
      if (oldest.done) break;
      const oldestKey = oldest.value as string;
      const oldCost = this.entryCosts.get(oldestKey) ?? 1;
      this.entries.delete(oldestKey);
      this.entryCosts.delete(oldestKey);
      this.totalBytes = Math.max(0, this.totalBytes - oldCost);
      evictedKeys.push(oldestKey);
    }
    this.entries.set(entry.key, entry);
    this.entryCosts.set(entry.key, cost);
    this.totalBytes += cost;
    return { admitted: true, evictedKeys };
  }

  storeSuccessEvicting(entry: MarkdownRenderEntry): string[] {
    return this.storeSuccessChecked(entry).evictedKeys;
  }

  trimToBytes(targetMaxBytes: number): string[] {
    const budget = Number.isFinite(targetMaxBytes) ? Math.max(0, Math.floor(targetMaxBytes)) : 0;
    const evicted: string[] = [];
    while (this.entries.size > 0 && (budget === 0 || this.totalBytes > budget)) {
      const oldest = this.entries.keys().next();
      if (oldest.done) break;
      const oldestKey = oldest.value as string;
      const oldCost = this.entryCosts.get(oldestKey) ?? 1;
      this.entries.delete(oldestKey);
      this.entryCosts.delete(oldestKey);
      this.totalBytes = Math.max(0, this.totalBytes - oldCost);
      evicted.push(oldestKey);
    }
    if (this.entries.size === 0) this.totalBytes = 0;
    return evicted;
  }

  clearFailures(): number {
    const count = this.failures.size;
    this.failures.clear();
    return count;
  }

  entryCount(): number {
    return this.entries.size;
  }

  failureCount(): number {
    return this.failures.size;
  }

  maxByteBudget(): number {
    return this.maxBytes;
  }

  storeFailure(key: string, reason: string): void {
    if (this.maxFailures <= 0) return;
    if (!this.failures.has(key) && this.failures.size >= this.maxFailures) {
      const oldest = this.failures.keys().next();
      if (!oldest.done) this.failures.delete(oldest.value as string);
    }
    this.failures.set(key, reason);
  }

  enqueue(spec: MarkdownRenderJobSpec, waiterId: string): boolean {
    const existing = this.jobs.get(spec.key);
    if (existing) {
      existing.waiters.add(waiterId);
      return false;
    }
    this.jobs.set(spec.key, { spec, waiters: new Set<string>([waiterId]) });
    this.waiting.push(spec.key);
    return true;
  }

  cancelWaiter(key: string, waiterId: string): boolean {
    const job = this.jobs.get(key);
    if (!job) return false;
    job.waiters.delete(waiterId);
    if (job.waiters.size === 0 && this.activeKey !== key) {
      const idx = this.waiting.indexOf(key);
      if (idx >= 0) {
        this.waiting.splice(idx, 1);
        this.jobs.delete(key);
        return true;
      }
    }
    return false;
  }

  nextPending(): MarkdownRenderJobSpec | undefined {
    if (this.activeKey) return undefined;
    while (this.waiting.length > 0) {
      const key = this.waiting.shift()!;
      const job = this.jobs.get(key);
      if (job) {
        this.activeKey = key;
        return job.spec;
      }
    }
    return undefined;
  }

  completeActive(entry: MarkdownRenderEntry): string[] {
    this.storeSuccess(entry);
    const waiters = Array.from(this.jobs.get(entry.key)?.waiters ?? []);
    this.jobs.delete(entry.key);
    if (this.activeKey === entry.key) this.activeKey = '';
    return waiters;
  }

  completeActiveEvicting(entry: MarkdownRenderEntry): { waiters: string[]; evictedKeys: string[]; admitted: boolean } {
    const stored = this.storeSuccessChecked(entry);
    const waiters = Array.from(this.jobs.get(entry.key)?.waiters ?? []);
    this.jobs.delete(entry.key);
    if (this.activeKey === entry.key) this.activeKey = '';
    return { waiters, evictedKeys: stored.evictedKeys, admitted: stored.admitted };
  }

  failActive(key: string, reason: string): string[] {
    this.storeFailure(key, reason);
    const waiters = Array.from(this.jobs.get(key)?.waiters ?? []);
    this.jobs.delete(key);
    if (this.activeKey === key) this.activeKey = '';
    return waiters;
  }

  /** Clears the active job without recording a permanent failure (for transient host crashes/timeouts). */
  abandonActive(key: string): string[] {
    const waiters = Array.from(this.jobs.get(key)?.waiters ?? []);
    this.jobs.delete(key);
    if (this.activeKey === key) this.activeKey = '';
    return waiters;
  }

  pendingCount(): number {
    return this.waiting.length;
  }

  isDrawing(): boolean {
    return this.activeKey.length > 0;
  }

  byteSize(): number {
    return this.totalBytes;
  }
}

/**
 * Converts a rendered white-matte RGBA/BGRA snapshot of black math glyphs into a premultiplied
 * RGBA8888 alpha mask (`[0, 0, 0, alpha]`) so dark/light tint filters never draw an opaque box
 * when WebView snapshots drop the page alpha channel.
 */
export function extractMathAlphaFromWhiteMatte(
  pixels: Uint8Array,
  width: number,
  height: number,
  rowStride: number,
  isBgra: boolean
): Uint8Array {
  if (width <= 0 || height <= 0 || rowStride < width * 4) return new Uint8Array(0);
  const requiredBytes = (height - 1) * rowStride + width * 4;
  if (pixels.length < requiredBytes) return new Uint8Array(0);
  const out = new Uint8Array(width * height * 4);
  for (let y = 0; y < height; y++) {
    const rowBase = y * rowStride;
    const dstRow = y * width * 4;
    for (let x = 0; x < width; x++) {
      const srcOff = rowBase + x * 4;
      const dstOff = dstRow + x * 4;
      const r = isBgra ? pixels[srcOff + 2] : pixels[srcOff];
      const g = pixels[srcOff + 1];
      const b = isBgra ? pixels[srcOff] : pixels[srcOff + 2];
      const lum = Math.round(0.299 * r + 0.587 * g + 0.114 * b);
      const alpha = lum <= 0 ? 255 : (lum >= 255 ? 0 : 255 - lum);
      out[dstOff] = 0;
      out[dstOff + 1] = 0;
      out[dstOff + 2] = 0;
      out[dstOff + 3] = alpha;
    }
  }
  return out;
}

/**
 * Recovers true premultiplied RGBA8888 pixels via white/black difference matting (`W - B = 1 - alpha`,
 * `B = premultiplied color`) so Mermaid diagrams retain crisp colors and transparent backgrounds.
 */
export function extractRgbaFromWhiteBlackMatte(
  whitePixels: Uint8Array,
  blackPixels: Uint8Array,
  width: number,
  height: number,
  rowStride: number,
  isBgra: boolean
): Uint8Array {
  if (width <= 0 || height <= 0 || rowStride < width * 4) return new Uint8Array(0);
  const requiredBytes = (height - 1) * rowStride + width * 4;
  if (whitePixels.length < requiredBytes || blackPixels.length < requiredBytes) return new Uint8Array(0);
  const out = new Uint8Array(width * height * 4);
  for (let y = 0; y < height; y++) {
    const rowBase = y * rowStride;
    const dstRow = y * width * 4;
    for (let x = 0; x < width; x++) {
      const srcOff = rowBase + x * 4;
      const dstOff = dstRow + x * 4;
      const wR = isBgra ? whitePixels[srcOff + 2] : whitePixels[srcOff];
      const wG = whitePixels[srcOff + 1];
      const wB = isBgra ? whitePixels[srcOff] : whitePixels[srcOff + 2];
      const bR = isBgra ? blackPixels[srcOff + 2] : blackPixels[srcOff];
      const bG = blackPixels[srcOff + 1];
      const bB = isBgra ? blackPixels[srcOff] : blackPixels[srcOff + 2];
      const delta = Math.round(((wR - bR) + (wG - bG) + (wB - bB)) / 3);
      const alpha = delta <= 0 ? 255 : (delta >= 255 ? 0 : 255 - delta);
      if (alpha === 0) {
        out[dstOff] = 0;
        out[dstOff + 1] = 0;
        out[dstOff + 2] = 0;
        out[dstOff + 3] = 0;
      } else {
        out[dstOff] = bR < alpha ? bR : alpha;
        out[dstOff + 1] = bG < alpha ? bG : alpha;
        out[dstOff + 2] = bB < alpha ? bB : alpha;
        out[dstOff + 3] = alpha;
      }
    }
  }
  return out;
}

/**
 * Returns true if the cropped matte buffer contains at least one non-white foreground pixel,
 * ensuring offscreen snapshots wait until the WebView compositor has committed the painted SVG/formula.
 */
export function hasMatteForegroundPixels(
  pixels: Uint8Array,
  width: number,
  height: number,
  rowStride: number,
  isBgra: boolean
): boolean {
  if (width <= 0 || height <= 0 || rowStride < width * 4) return false;
  for (let y = 0; y < height; y++) {
    const rowBase = y * rowStride;
    for (let x = 0; x < width; x++) {
      const off = rowBase + x * 4;
      const r = isBgra ? pixels[off + 2] : pixels[off];
      const g = pixels[off + 1];
      const b = isBgra ? pixels[off] : pixels[off + 2];
      if (r < 250 || g < 250 || b < 250) {
        return true;
      }
    }
  }
  return false;
}
