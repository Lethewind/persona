/**
 * Pure TypeScript core for Wave 34B — Guarded Local RAG Q&A, Semantic Image Search,
 * and Confidential Space / Secret Redaction helpers.
 * Zero ArkUI or `@kit.*` dependencies so host Node tests can import directly.
 */

import type { ArchiveSearchHit } from './OfflineArchiveSearch.ts';
import {
  decodeArchiveChatKey,
  parseArchiveScope,
  tokenizeArchiveQuery
} from './OfflineArchiveSearch.ts';

export const RAG_MAX_PROMPT_BYTES = 4000;
export const RAG_MAX_CITATIONS = 5;
export const RAG_MAX_EXCERPT_CHARS = 320;
export const VISION_SCOPE_MAX_LEN = 32;
export const VISION_QUERY_MAX_LEN = 100;
export const VISUAL_DEFAULT_SEARCH_LIMIT = 30;

export type LocalRagEngineKind = 'local_chat_model' | 'rag_kit' | 'extractive_fallback';
export type VisualSearchSource = 'vision_kit' | 'fallback_metadata';

export interface LocalRagCitation {
  readonly index: number;
  readonly targetKey: string;
  readonly sessionId: string;
  readonly machineId: string;
  readonly itemId: string;
  readonly kind: 'conversation' | 'message' | 'knowledge';
  readonly scope: string;
  readonly title: string;
  readonly excerpt: string;
}

export interface SecretRedactionResult {
  readonly redactedText: string;
  readonly redactionCount: number;
  readonly categories: string[];
}

export interface ScopedHitsResult {
  readonly accepted: ArchiveSearchHit[];
  readonly rejectedCount: number;
}

export interface AssembleRagPromptOptions {
  readonly query: string;
  readonly hits: readonly ArchiveSearchHit[];
  readonly hubId: string;
  readonly managerId: string;
  readonly expectedEpoch?: number;
  readonly maxBytes?: number;
  readonly maxCitations?: number;
  readonly scrubSecrets?: boolean;
}

export interface AssembledRagPrompt {
  readonly prompt: string;
  readonly byteLength: number;
  readonly citations: LocalRagCitation[];
  readonly rejectedCrossScopeCount: number;
  readonly redactionCount: number;
  readonly truncated: boolean;
}

export interface SynthesizeExtractiveOptions {
  readonly query: string;
  readonly hits: readonly ArchiveSearchHit[];
  readonly hubId: string;
  readonly managerId: string;
  readonly expectedEpoch?: number;
  readonly maxBytes?: number;
  readonly maxCitations?: number;
  readonly scrubSecrets?: boolean;
}

export interface LocalRagAnswer {
  readonly query: string;
  readonly answer: string;
  readonly engine: LocalRagEngineKind;
  readonly citations: LocalRagCitation[];
  readonly promptBytes: number;
  readonly redactionCount: number;
  readonly rejectedCrossScopeCount: number;
  readonly truncated: boolean;
}

export interface VisualIndexedImageEntry {
  readonly imagePath: string;
  readonly scope: string;
  readonly hubId: string;
  readonly managerId: string;
  readonly sessionId: string;
  readonly machineId: string;
  readonly itemId: string;
  readonly title: string;
  readonly caption: string;
  readonly updatedAt: number;
}

export interface VisualVisionRawHit {
  readonly imagePath: string;
  readonly scope: string;
  readonly similarity: number;
}

export interface VisualSearchHit {
  readonly imagePath: string;
  readonly scope: string;
  readonly similarity: number;
  readonly source: VisualSearchSource;
  readonly sessionId: string;
  readonly machineId: string;
  readonly itemId: string;
  readonly title: string;
  readonly snippet: string;
}

export interface RankVisualSearchOptions {
  readonly query: string;
  readonly visionHits: readonly VisualVisionRawHit[];
  readonly manifestEntries: readonly VisualIndexedImageEntry[];
  readonly hubId: string;
  readonly managerId: string;
  readonly limit?: number;
  readonly requireManifest?: boolean;
}

export function utf8ByteLength(text: string): number {
  if (!text) return 0;
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code < 0x80) {
      bytes += 1;
    } else if (code < 0x800) {
      bytes += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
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

export function truncateToUtf8Bytes(text: string, maxBytes: number): string {
  if (!text || maxBytes <= 0) return '';
  if (utf8ByteLength(text) <= maxBytes) return text;
  let bytes = 0;
  let end = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    let step = 1;
    let charLen = 1;
    if (code < 0x80) {
      step = 1;
    } else if (code < 0x800) {
      step = 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        step = 4;
        charLen = 2;
      } else {
        step = 3;
      }
    } else {
      step = 3;
    }
    if (bytes + step > maxBytes) break;
    bytes += step;
    end = i + charLen;
    if (charLen === 2) i++;
  }
  return text.slice(0, end);
}

function fnv1a32(input: string, seed: number = 0x811c9dc5): number {
  let hash = seed >>> 0;
  for (let i = 0; i < input.length; i++) {
    hash ^= input.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash >>> 0;
}

function mixHash32(input: string): number {
  let hash = 0x9e3779b9;
  for (let i = 0; i < input.length; i++) {
    const ch = input.charCodeAt(i);
    hash = Math.imul(hash ^ (ch + 0x517cc1b7), 0x85ebca6b) >>> 0;
    hash = ((hash << 13) | (hash >>> 19)) >>> 0;
  }
  return hash >>> 0;
}

/**
 * Derives a deterministic 1-32 char strictly alphanumeric `[A-Za-z0-9]` scope key
 * for `@hms.ai.vision.textSearchImage` from `(hubId, managerId)`.
 */
export function toAlphanumericVisionScope(hubId: string, managerId: string): string {
  const cleanHub = (hubId || '').trim();
  const cleanMgr = (managerId || '').trim();
  const canonical = JSON.stringify([cleanHub, cleanMgr]);
  const h1 = fnv1a32(canonical, 0x811c9dc5).toString(36).padStart(7, '0').slice(-7);
  const h2 = mixHash32(canonical).toString(36).padStart(7, '0').slice(-7);
  const hashSuffix = h1 + h2; // 14 alphanumeric chars

  const hubPrefix = cleanHub.replace(/[^A-Za-z0-9]/g, '').slice(0, 10);
  const mgrPrefix = cleanMgr.replace(/[^A-Za-z0-9]/g, '').slice(0, 6);
  const rawPrefix = (hubPrefix + mgrPrefix) || 'hs';
  const maxPrefixLen = VISION_SCOPE_MAX_LEN - hashSuffix.length;
  const prefix = rawPrefix.slice(0, Math.max(1, maxPrefixLen));
  const combined = (prefix + hashSuffix).slice(0, VISION_SCOPE_MAX_LEN);
  return combined || hashSuffix.slice(0, VISION_SCOPE_MAX_LEN);
}

interface RedactionRule {
  readonly category: string;
  readonly pattern: RegExp;
  readonly replace: (match: string, ...groups: string[]) => string;
}

const SECRET_REDACTION_RULES: readonly RedactionRule[] = [
  {
    category: 'private_key',
    pattern: /-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]{0,8192}?-----END [A-Z0-9 ]*PRIVATE KEY-----/g,
    replace: (): string => '[REDACTED:private_key]'
  },
  {
    category: 'bearer_token',
    pattern: /\bBearer\s+[A-Za-z0-9._~+/=-]{8,}/gi,
    replace: (): string => 'Bearer [REDACTED:bearer_token]'
  },
  {
    category: 'api_key',
    pattern: /\b(?:sk-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9_]{12,}|github_pat_[A-Za-z0-9_]{12,}|AIza[0-9A-Za-z\-_]{16,}|xox[baprs]-[0-9A-Za-z-]{10,}|AKIA[0-9A-Z]{16})\b/g,
    replace: (): string => '[REDACTED:api_key]'
  },
  {
    category: 'url_credential',
    pattern: /(https?:\/\/)([^:\s/@]{1,64}):([^@\s/]{1,128})@/gi,
    replace: (_m: string, scheme: string, user: string): string => `${scheme}${user}:[REDACTED:url_credential]@`
  },
  {
    category: 'secret_assignment',
    pattern: /\b(password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret)["']?\s*([:=])\s*(?:"([^"\r\n]{4,})"|'([^'\r\n]{4,})'|([^\s'"\r\n,;]{4,}))/gi,
    replace: (match: string, ...groups: string[]): string => {
      const name = groups[0] || '';
      const sep = groups[1] || '';
      const val = groups[2] || groups[3] || groups[4] || '';
      if (val.startsWith('[REDACTED:')) return match;
      return `${name}${sep}[REDACTED:secret_assignment]`;
    }
  }
];

export function redactSecretsForLocalInference(text: string): SecretRedactionResult {
  const input = typeof text === 'string' ? text : '';
  if (!input) {
    return { redactedText: '', redactionCount: 0, categories: [] };
  }
  let current = input;
  let redactionCount = 0;
  const categories = new Set<string>();

  for (let i = 0; i < SECRET_REDACTION_RULES.length; i++) {
    const rule = SECRET_REDACTION_RULES[i];
    rule.pattern.lastIndex = 0;
    current = current.replace(rule.pattern, (...args: string[]): string => {
      const replaced = rule.replace(args[0], ...args.slice(1));
      if (replaced === args[0]) return args[0];
      redactionCount++;
      categories.add(rule.category);
      return replaced;
    });
  }

  return {
    redactedText: current,
    redactionCount,
    categories: Array.from(categories.values())
  };
}

export function filterScopedArchiveHits(
  hits: readonly ArchiveSearchHit[],
  hubId: string,
  managerId: string,
  expectedEpoch?: number
): ScopedHitsResult {
  const cleanHub = (hubId || '').trim();
  const cleanMgr = (managerId || '').trim();
  const accepted: ArchiveSearchHit[] = [];
  let rejectedCount = 0;

  if (!cleanHub) {
    return { accepted: [], rejectedCount: hits.length };
  }

  for (let i = 0; i < hits.length; i++) {
    const hit = hits[i];
    const parsed = parseArchiveScope(hit.scope);
    if (!parsed || parsed.hubId !== cleanHub || parsed.managerId !== cleanMgr) {
      rejectedCount++;
      continue;
    }
    if (expectedEpoch !== undefined && parsed.epoch !== expectedEpoch) {
      rejectedCount++;
      continue;
    }
    accepted.push(hit);
  }

  return { accepted, rejectedCount };
}

function safeSliceUtf16(text: string, maxLen: number): string {
  if (maxLen <= 0) return '';
  if (text.length <= maxLen) return text;
  let end = maxLen;
  const lastCode = text.charCodeAt(end - 1);
  if (lastCode >= 0xd800 && lastCode <= 0xdbff) {
    end--;
  }
  return text.slice(0, end);
}

function cleanSingleLine(text: string, maxChars: number): string {
  const collapsed = (text || '').replace(/\s+/g, ' ').trim();
  if (collapsed.length <= maxChars) return collapsed;
  return safeSliceUtf16(collapsed, Math.max(1, maxChars - 1)) + '…';
}

function buildCitationFromHit(
  hit: ArchiveSearchHit,
  index: number,
  excerptText: string
): LocalRagCitation {
  const decoded = decodeArchiveChatKey(hit.chatKey);
  const sessionId = decoded?.sessionId || hit.refId || hit.chatKey;
  const machineId = decoded?.machineId || '';
  const itemId = hit.kind === 'message' ? hit.refId : hit.refId;
  return {
    index,
    targetKey: hit.chatKey,
    sessionId,
    machineId,
    itemId,
    kind: hit.kind,
    scope: hit.scope,
    title: cleanSingleLine(hit.title || sessionId, 80),
    excerpt: cleanSingleLine(excerptText, RAG_MAX_EXCERPT_CHARS)
  };
}

export function assembleLocalRagPrompt(options: AssembleRagPromptOptions): AssembledRagPrompt {
  const maxBytes = options.maxBytes && options.maxBytes > 0
    ? Math.min(RAG_MAX_PROMPT_BYTES, Math.floor(options.maxBytes))
    : RAG_MAX_PROMPT_BYTES;
  const maxCitations = options.maxCitations && options.maxCitations > 0
    ? Math.min(RAG_MAX_CITATIONS, Math.floor(options.maxCitations))
    : RAG_MAX_CITATIONS;
  const scrubSecrets = options.scrubSecrets !== false;

  let redactionCount = 0;
  const rawQuery = (options.query || '').trim();
  const queryClean = scrubSecrets ? redactSecretsForLocalInference(rawQuery) : { redactedText: rawQuery, redactionCount: 0, categories: [] };
  redactionCount += queryClean.redactionCount;

  const scoped = filterScopedArchiveHits(options.hits, options.hubId, options.managerId, options.expectedEpoch);
  const citations: LocalRagCitation[] = [];
  const contextLines: string[] = [];
  let truncated = false;

  const header = 'Answer the question strictly using the numbered local archive excerpts below. Cite sources as [n].\n\nContext:\n';
  const footer = '\nQuestion: ' + truncateToUtf8Bytes(queryClean.redactedText, Math.max(64, Math.floor(maxBytes * 0.25)));
  const baseOverheadBytes = utf8ByteLength(header) + utf8ByteLength(footer);

  let usedContextBytes = 0;
  const availableContextBytes = Math.max(0, maxBytes - baseOverheadBytes);

  for (let i = 0; i < scoped.accepted.length && citations.length < maxCitations; i++) {
    const hit = scoped.accepted[i];
    const rawTitle = hit.title || hit.refId;
    const rawBody = hit.body || hit.snippet || hit.title || '';
    const titleRes = scrubSecrets ? redactSecretsForLocalInference(rawTitle) : { redactedText: rawTitle, redactionCount: 0, categories: [] };
    const bodyRes = scrubSecrets ? redactSecretsForLocalInference(rawBody) : { redactedText: rawBody, redactionCount: 0, categories: [] };
    redactionCount += titleRes.redactionCount + bodyRes.redactionCount;

    const idx = citations.length + 1;
    const excerpt = cleanSingleLine(bodyRes.redactedText, RAG_MAX_EXCERPT_CHARS);
    const title = cleanSingleLine(titleRes.redactedText, 80);
    const line = `[${idx}] ${title}: ${excerpt}\n`;
    const lineBytes = utf8ByteLength(line);

    if (usedContextBytes + lineBytes <= availableContextBytes) {
      contextLines.push(line);
      usedContextBytes += lineBytes;
      citations.push(buildCitationFromHit(
        {
          scope: hit.scope,
          kind: hit.kind,
          refId: hit.refId,
          chatKey: hit.chatKey,
          title,
          body: hit.body,
          role: hit.role,
          seq: hit.seq,
          timestamp: hit.timestamp,
          score: hit.score,
          snippet: excerpt,
          ranges: hit.ranges
        },
        idx,
        excerpt
      ));
    } else {
      const remaining = availableContextBytes - usedContextBytes;
      if (remaining > 32 && citations.length === 0) {
        const clippedLine = truncateToUtf8Bytes(line, remaining - 1) + '\n';
        contextLines.push(clippedLine);
        usedContextBytes += utf8ByteLength(clippedLine);
        citations.push(buildCitationFromHit(
          {
            scope: hit.scope,
            kind: hit.kind,
            refId: hit.refId,
            chatKey: hit.chatKey,
            title,
            body: hit.body,
            role: hit.role,
            seq: hit.seq,
            timestamp: hit.timestamp,
            score: hit.score,
            snippet: excerpt,
            ranges: hit.ranges
          },
          idx,
          excerpt
        ));
      }
      truncated = true;
      break;
    }
  }

  let prompt = header + (contextLines.length > 0 ? contextLines.join('') : '(no matching local archive excerpts)\n') + footer;
  if (utf8ByteLength(prompt) > maxBytes) {
    prompt = truncateToUtf8Bytes(prompt, maxBytes);
    truncated = true;
  }

  return {
    prompt,
    byteLength: utf8ByteLength(prompt),
    citations,
    rejectedCrossScopeCount: scoped.rejectedCount,
    redactionCount,
    truncated
  };
}

interface RankedSentence {
  readonly citationIndex: number;
  readonly text: string;
  readonly score: number;
}

function splitSentences(text: string): string[] {
  const rawParts = (text || '')
    .split(/(?:[\r\n]+|(?<=[.!?。！？])\s+)/)
    .map((s: string) => s.replace(/\s+/g, ' ').trim())
    .filter((s: string) => s.length > 0);
  if (rawParts.length > 0) return rawParts;
  const fallback = (text || '').replace(/\s+/g, ' ').trim();
  return fallback ? [fallback] : [];
}

function scoreSentenceForQuery(sentence: string, tokens: readonly string[], hitScore: number, position: number): number {
  const low = sentence.toLowerCase();
  let matched = 0;
  for (let i = 0; i < tokens.length; i++) {
    if (low.includes(tokens[i])) matched++;
  }
  const coverage = tokens.length > 0 ? matched / tokens.length : 0;
  const baseHitBoost = Math.min(20, Math.max(0, hitScore * 0.2));
  const positionBoost = Math.max(0, 3 - position * 0.5);
  return coverage * 50 + matched * 10 + baseHitBoost + positionBoost;
}

export function synthesizeExtractiveAnswer(options: SynthesizeExtractiveOptions): LocalRagAnswer {
  const assembled = assembleLocalRagPrompt(options);
  const scrubSecrets = options.scrubSecrets !== false;
  const rawQuery = (options.query || '').trim();
  const queryClean = scrubSecrets ? redactSecretsForLocalInference(rawQuery).redactedText : rawQuery;
  if (assembled.citations.length === 0) {
    return {
      query: queryClean,
      answer: '',
      engine: 'extractive_fallback',
      citations: [],
      promptBytes: assembled.byteLength,
      redactionCount: assembled.redactionCount,
      rejectedCrossScopeCount: assembled.rejectedCrossScopeCount,
      truncated: assembled.truncated
    };
  }

  const tokens = tokenizeArchiveQuery(queryClean);
  const scoped = filterScopedArchiveHits(options.hits, options.hubId, options.managerId, options.expectedEpoch);
  const rankedSentences: RankedSentence[] = [];
  const seenText = new Set<string>();

  for (let i = 0; i < assembled.citations.length && i < scoped.accepted.length; i++) {
    const cit = assembled.citations[i];
    const hit = scoped.accepted[i];
    const rawSource = hit.body || hit.snippet || hit.title || '';
    const cleaned = scrubSecrets ? redactSecretsForLocalInference(rawSource).redactedText : rawSource;
    const sentences = splitSentences(cleaned);
    for (let sIdx = 0; sIdx < sentences.length; sIdx++) {
      const sentence = cleanSingleLine(sentences[sIdx], 180);
      const normKey = sentence.toLowerCase();
      if (!sentence || seenText.has(normKey)) continue;
      seenText.add(normKey);
      rankedSentences.push({
        citationIndex: cit.index,
        text: sentence,
        score: scoreSentenceForQuery(sentence, tokens, hit.score, sIdx)
      });
    }
  }

  rankedSentences.sort((a: RankedSentence, b: RankedSentence) => {
    if (b.score !== a.score) return b.score - a.score;
    return a.citationIndex - b.citationIndex;
  });

  const picked = rankedSentences.slice(0, 3);
  const answerLines: string[] = [];
  const usedCitationIndices = new Set<number>();

  for (let i = 0; i < picked.length; i++) {
    const item = picked[i];
    usedCitationIndices.add(item.citationIndex);
    answerLines.push(`${item.text} [${item.citationIndex}]`);
  }

  if (answerLines.length === 0) {
    const first = assembled.citations[0];
    usedCitationIndices.add(first.index);
    answerLines.push(`${first.excerpt || first.title} [${first.index}]`);
  }

  const usedCitations = assembled.citations.filter((c: LocalRagCitation) => usedCitationIndices.has(c.index));

  return {
    query: queryClean,
    answer: answerLines.join(' '),
    engine: 'extractive_fallback',
    citations: usedCitations.length > 0 ? usedCitations : assembled.citations,
    promptBytes: assembled.byteLength,
    redactionCount: assembled.redactionCount,
    rejectedCrossScopeCount: assembled.rejectedCrossScopeCount,
    truncated: assembled.truncated
  };
}

export function normalizeVisualQuery(query: string): string {
  const cleaned = (query || '')
    .replace(/[\u0000-\u001f\u007f]/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
  if (!cleaned) return '';
  if (cleaned.length <= VISION_QUERY_MAX_LEN) return cleaned;
  return safeSliceUtf16(cleaned, VISION_QUERY_MAX_LEN).trim();
}

function metadataScoreForEntry(entry: VisualIndexedImageEntry, tokens: readonly string[]): number {
  if (tokens.length === 0) return 0;
  const hay = [entry.title, entry.caption, entry.imagePath].join(' ').toLowerCase();
  let matched = 0;
  for (let i = 0; i < tokens.length; i++) {
    if (hay.includes(tokens[i])) matched++;
  }
  if (matched === 0) return 0;
  return Math.min(0.95, 0.25 + (matched / tokens.length) * 0.65);
}

export function rankVisualSearchHits(options: RankVisualSearchOptions): VisualSearchHit[] {
  const query = normalizeVisualQuery(options.query);
  if (!query) return [];
  const expectedScope = toAlphanumericVisionScope(options.hubId, options.managerId);
  const limit = options.limit && options.limit > 0
    ? Math.min(100, Math.floor(options.limit))
    : VISUAL_DEFAULT_SEARCH_LIMIT;

  const manifestByPath = new Map<string, VisualIndexedImageEntry>();
  const scopedManifest: VisualIndexedImageEntry[] = [];
  for (let i = 0; i < options.manifestEntries.length; i++) {
    const entry = options.manifestEntries[i];
    if (!entry.imagePath) continue;
    if (entry.hubId !== options.hubId || entry.managerId !== options.managerId || entry.scope !== expectedScope) {
      continue;
    }
    manifestByPath.set(entry.imagePath, entry);
    scopedManifest.push(entry);
  }

  const requireManifest = options.requireManifest !== false;
  const merged = new Map<string, VisualSearchHit>();
  for (let i = 0; i < options.visionHits.length; i++) {
    const raw = options.visionHits[i];
    if (!raw.imagePath || raw.scope !== expectedScope) continue;
    const meta = manifestByPath.get(raw.imagePath);
    if (requireManifest && !meta) continue;
    const clampedSim = Number.isFinite(raw.similarity) ? Math.max(-1, Math.min(1, raw.similarity)) : 0;
    const roundedSim = Math.round(clampedSim * 1000) / 1000;
    const existing = merged.get(raw.imagePath);
    if (existing && existing.similarity >= roundedSim) continue;
    const fileLabel = raw.imagePath.split('/').pop() || raw.imagePath;
    merged.set(raw.imagePath, {
      imagePath: raw.imagePath,
      scope: expectedScope,
      similarity: roundedSim,
      source: 'vision_kit',
      sessionId: meta?.sessionId || '',
      machineId: meta?.machineId || '',
      itemId: meta?.itemId || '',
      title: meta?.title || fileLabel,
      snippet: meta?.caption || fileLabel
    });
  }

  const tokens = tokenizeArchiveQuery(query);
  for (let i = 0; i < scopedManifest.length; i++) {
    const entry = scopedManifest[i];
    if (merged.has(entry.imagePath)) continue;
    const score = metadataScoreForEntry(entry, tokens);
    if (score <= 0) continue;
    const fileLabel = entry.imagePath.split('/').pop() || entry.imagePath;
    merged.set(entry.imagePath, {
      imagePath: entry.imagePath,
      scope: expectedScope,
      similarity: Math.round(score * 1000) / 1000,
      source: 'fallback_metadata',
      sessionId: entry.sessionId,
      machineId: entry.machineId,
      itemId: entry.itemId,
      title: entry.title || fileLabel,
      snippet: entry.caption || fileLabel
    });
  }

  const out = Array.from(merged.values());
  out.sort((a: VisualSearchHit, b: VisualSearchHit) => {
    if (b.similarity !== a.similarity) return b.similarity - a.similarity;
    if (a.source !== b.source) return a.source === 'vision_kit' ? -1 : 1;
    return a.imagePath.localeCompare(b.imagePath);
  });
  return out.slice(0, limit);
}
