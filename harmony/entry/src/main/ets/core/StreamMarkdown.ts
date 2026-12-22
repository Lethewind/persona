import { MarkdownBlock, MarkdownInline, MarkdownTableRow, parseMarkdown } from './Markdown';

export interface StreamChunkSplit {
  done: string[];
  tail: string;
}

export type StreamRepairEnd = 'text' | 'code' | 'table' | 'math';

export interface StreamRepairResult {
  repaired: string;
  end: StreamRepairEnd;
}

export interface StreamMarkdownCoreHooks {
  projectStreamChunks?: (input: string) => string;
  projectStreamRepair?: (input: string) => string;
  projectPlainOpenFence?: (input: string) => string;
}

export const DEFAULT_DRAWN_FENCES: readonly string[] = ['mermaid', 'math'];

let streamMarkdownCoreHooks: StreamMarkdownCoreHooks = {};

/** Binds optional native Rust projection hooks (`libpersona_core_ohos.so`) into `StreamMarkdown`. */
export function bindStreamMarkdownCoreHooks(hooks: StreamMarkdownCoreHooks): void {
  const next: StreamMarkdownCoreHooks = {};
  if (hooks.projectStreamChunks) next.projectStreamChunks = hooks.projectStreamChunks;
  if (hooks.projectStreamRepair) next.projectStreamRepair = hooks.projectStreamRepair;
  if (hooks.projectPlainOpenFence) next.projectPlainOpenFence = hooks.projectPlainOpenFence;
  streamMarkdownCoreHooks = next;
}

export function hasStreamMarkdownCoreHooks(): boolean {
  return !!(
    streamMarkdownCoreHooks.projectStreamChunks ||
    streamMarkdownCoreHooks.projectStreamRepair ||
    streamMarkdownCoreHooks.projectPlainOpenFence
  );
}

export interface KeyedMarkdownBlock {
  key: string;
  block: MarkdownBlock;
}

const CODE_LANGUAGE_BADGES: Record<string, string> = {
  'ts': 'TYPESCRIPT',
  'typescript': 'TYPESCRIPT',
  'tsx': 'TSX',
  'js': 'JAVASCRIPT',
  'javascript': 'JAVASCRIPT',
  'jsx': 'JSX',
  'py': 'PYTHON',
  'python': 'PYTHON',
  'sh': 'BASH',
  'bash': 'BASH',
  'zsh': 'BASH',
  'shell': 'BASH',
  'swift': 'SWIFT',
  'ets': 'ARKTS',
  'arkts': 'ARKTS',
  'rs': 'RUST',
  'rust': 'RUST',
  'go': 'GO',
  'golang': 'GO',
  'json': 'JSON',
  'yml': 'YAML',
  'yaml': 'YAML',
  'md': 'MARKDOWN',
  'markdown': 'MARKDOWN',
  'sql': 'SQL',
  'html': 'HTML',
  'css': 'CSS',
  'scss': 'SCSS',
  'cpp': 'C++',
  'c++': 'C++',
  'cxx': 'C++',
  'c': 'C',
  'h': 'C',
  'kt': 'KOTLIN',
  'kotlin': 'KOTLIN',
  'java': 'JAVA',
  'rb': 'RUBY',
  'ruby': 'RUBY',
  'php': 'PHP',
  'diff': 'DIFF',
  'patch': 'DIFF',
  'xml': 'XML',
  'toml': 'TOML',
  'docker': 'DOCKER',
  'dockerfile': 'DOCKER'
};

export function formatCodeLanguageBadge(language: string): string {
  const trimmed = (language || '').trim();
  if (!trimmed) return 'CODE';
  const normalized = trimmed.toLowerCase();
  const mapped = CODE_LANGUAGE_BADGES[normalized];
  return mapped ? mapped : trimmed.toUpperCase();
}

export function trimCodeForCopy(text: string): string {
  let end = (text || '').length;
  while (end > 0 && (text.charCodeAt(end - 1) === 10 || text.charCodeAt(end - 1) === 13)) {
    end--;
  }
  return end === (text || '').length ? (text || '') : text.slice(0, end);
}

export function countCodeLines(text: string): number {
  const cleaned = trimCodeForCopy(text);
  if (!cleaned) return 0;
  let count = 1;
  for (let i = 0; i < cleaned.length; i++) {
    if (cleaned.charCodeAt(i) === 10) count++;
  }
  return count;
}

export function formatCodeLineCount(lineCount: number): string {
  if (lineCount <= 0) return '';
  return lineCount === 1 ? '1 line' : String(lineCount) + ' lines';
}

class FenceState {
  character: string;
  length: number;
  lineIndex: number;
  constructor(character: string, length: number, lineIndex: number = 0) {
    this.character = character;
    this.length = length;
    this.lineIndex = lineIndex;
  }
}

function isAppleWhitespaceCode(code: number): boolean {
  return (
    code === 0x20 ||
    code === 0x09 ||
    code === 0x00a0 ||
    code === 0x1680 ||
    (code >= 0x2000 && code <= 0x200b) ||
    code === 0x202f ||
    code === 0x205f ||
    code === 0x3000
  );
}

function trimAppleWhitespaces(line: string): string {
  let start = 0;
  let end = line.length;
  while (start < end && isAppleWhitespaceCode(line.charCodeAt(start))) start++;
  while (end > start && isAppleWhitespaceCode(line.charCodeAt(end - 1))) end--;
  return start === 0 && end === line.length ? line : line.slice(start, end);
}

function isSpaceTabOrCr(code: number): boolean {
  return code === 0x20 || code === 0x09 || code === 0x0d;
}

function trimRepairLine(line: string): string {
  let start = 0;
  let end = line.length;
  while (start < end && isSpaceTabOrCr(line.charCodeAt(start))) start++;
  while (end > start && isSpaceTabOrCr(line.charCodeAt(end - 1))) end--;
  return start === 0 && end === line.length ? line : line.slice(start, end);
}

function isWhitespaceOrNewlineCode(code: number): boolean {
  return (
    (code >= 0x09 && code <= 0x0d) ||
    code === 0x20 ||
    code === 0x0085 ||
    code === 0x00a0 ||
    code === 0x1680 ||
    (code >= 0x2000 && code <= 0x200a) ||
    code === 0x2028 ||
    code === 0x2029 ||
    code === 0x202f ||
    code === 0x205f ||
    code === 0x3000
  );
}

function trimWhitespaceAndNewlines(value: string): string {
  let start = 0;
  let end = value.length;
  while (start < end && isWhitespaceOrNewlineCode(value.charCodeAt(start))) start++;
  while (end > start && isWhitespaceOrNewlineCode(value.charCodeAt(end - 1))) end--;
  return start === 0 && end === value.length ? value : value.slice(start, end);
}

function openFence(trimmed: string, lineIndex: number = 0): FenceState | undefined {
  if (trimmed.length < 3) return undefined;
  const ch = trimmed[0];
  if (ch !== '`' && ch !== '~') return undefined;
  let count = 0;
  while (count < trimmed.length && trimmed[count] === ch) count++;
  if (count < 3) return undefined;
  const info = trimmed.slice(count);
  if (ch === '`' && info.includes('`')) return undefined;
  return new FenceState(ch, count, lineIndex);
}

function closesFence(trimmed: string, fence: FenceState): boolean {
  if (trimmed.length < fence.length || trimmed[0] !== fence.character) return false;
  let count = 0;
  while (count < trimmed.length && trimmed[count] === fence.character) count++;
  if (count < fence.length) return false;
  for (let i = count; i < trimmed.length; i++) {
    const c = trimmed.charCodeAt(i);
    if (c !== 0x20 && c !== 0x09) return false;
  }
  return true;
}

function splitStreamChunksFallback(source: string): StreamChunkSplit {
  if (!source) return { done: [], tail: '' };
  const lines = source.split('\n');
  const done: string[] = [];
  let start = 0;
  let fence: FenceState | undefined;
  for (let i = 0; i < lines.length; i++) {
    const trimmed = trimAppleWhitespaces(lines[i]);
    if (fence) {
      if (closesFence(trimmed, fence)) fence = undefined;
      continue;
    }
    const opened = openFence(trimmed, i);
    if (opened) {
      fence = opened;
      continue;
    }
    if (trimmed.length > 0 || i <= start || i + 1 >= lines.length) continue;
    const next = lines[i + 1];
    if (!next || next[0] === ' ' || next[0] === '\t') continue;
    done.push(lines.slice(start, i).join('\n'));
    start = i + 1;
  }
  return { done: done, tail: lines.slice(start).join('\n') };
}

/**
 * Raw `StreamChunks.split` matching `persona_core::stream_chunks::split` without CRLF normalization.
 * Delegates to `libpersona_core_ohos.so` (`coreProjectStreamChunks`) when registered.
 */
export function splitStreamChunksRaw(source: string): StreamChunkSplit {
  if (!source) return { done: [], tail: '' };
  const hook = streamMarkdownCoreHooks.projectStreamChunks;
  if (hook) {
    try {
      const parsed = JSON.parse(hook(JSON.stringify({ text: source }))) as Record<string, Object>;
      if (parsed && Array.isArray(parsed['done']) && typeof parsed['tail'] === 'string') {
        return {
          done: (parsed['done'] as Object[]).map((chunk: Object): string => String(chunk)),
          tail: parsed['tail'] as string
        };
      }
    } catch (_) {}
  }
  return splitStreamChunksFallback(source);
}

/**
 * Mirrors iOS PersonaKit `StreamChunks.split` (apple/Packages/PersonaKit/Sources/PersonaKit/StreamChunks.swift):
 * splits a streaming reply at definite block boundaries (a blank line outside a code fence followed by an
 * unindented line). Finished chunks stay immutable so only the active tail re-parses during streaming.
 */
export function splitStreamChunks(source: string): StreamChunkSplit {
  const normalized = source.replace(/\r\n?/g, '\n');
  if (!normalized) return { done: [], tail: '' };
  return splitStreamChunksRaw(normalized);
}

function leadingIndent(line: string): string {
  let end = 0;
  while (end < line.length && (line.charCodeAt(end) === 0x20 || line.charCodeAt(end) === 0x09)) end++;
  return line.slice(0, end);
}

function countTableCells(line: string): number {
  const trimmed = trimRepairLine(line);
  if (!trimmed.includes('|')) return 0;
  let body = trimmed;
  if (body.startsWith('|')) body = body.slice(1);
  if (body.endsWith('|') && body.length > 1) body = body.slice(0, -1);
  let count = 1;
  for (let i = 0; i < body.length; i++) {
    if (body[i] === '\\') { i++; continue; }
    if (body[i] === '|') count++;
  }
  return count;
}

function isTableDelimiterLine(line: string): boolean {
  const trimmed = trimRepairLine(line);
  if (!trimmed.includes('|') || !trimmed.includes('-')) return false;
  let body = trimmed;
  if (body.startsWith('|')) body = body.slice(1);
  if (body.endsWith('|') && body.length > 1) body = body.slice(0, -1);
  const parts = body.split('|');
  for (let i = 0; i < parts.length; i++) {
    const cell = trimAppleWhitespaces(parts[i]);
    if (!/^:?-{1,}:?$/.test(cell)) return false;
  }
  return parts.length > 0;
}

function isPartialTableDelimiter(line: string): boolean {
  const trimmed = trimRepairLine(line);
  if (!trimmed.startsWith('|')) return false;
  return /^\|[\s:|-]*$/.test(trimmed);
}

function isMarkersOnlyLine(line: string): boolean {
  const trimmed = trimRepairLine(line);
  if (!trimmed) return false;
  if (/^(?:#{1,6}|>+|-+|[*_~`]+|-\s*\[\s*\]?)$/.test(trimmed)) return true;
  if (/^[-+*]\s*$/.test(trimmed)) return true;
  if (/^[0-9]{1,9}\.?$/.test(trimmed)) return true;
  return false;
}

function hasUnclosedBoldOutsideCode(line: string): boolean {
  let boldOpen = false;
  let lastOpenPos = -1;
  let i = 0;
  while (i < line.length) {
    const ch = line[i];
    if (ch === '\\' && i + 1 < line.length) {
      i += 2;
      continue;
    }
    if (ch === '`') {
      let ticks = 0;
      while (i + ticks < line.length && line[i + ticks] === '`') ticks++;
      let j = i + ticks;
      let closed = false;
      while (j < line.length) {
        if (line[j] === '`') {
          let closeTicks = 0;
          while (j + closeTicks < line.length && line[j + closeTicks] === '`') closeTicks++;
          if (closeTicks === ticks) {
            i = j + closeTicks;
            closed = true;
            break;
          }
          j += closeTicks;
        } else {
          j++;
        }
      }
      if (!closed) return false;
      continue;
    }
    if (ch === '*' && i + 1 < line.length && line[i + 1] === '*') {
      if (!boldOpen) {
        boldOpen = true;
        lastOpenPos = i;
      } else {
        boldOpen = false;
        lastOpenPos = -1;
      }
      i += 2;
      continue;
    }
    i++;
  }
  return boldOpen && lastOpenPos >= 0 && line.slice(lastOpenPos + 2).trim().length > 0;
}

function repairStreamingMarkdownFallback(text: string): StreamRepairResult {
  if (!text) return { repaired: '', end: 'text' };
  const endsWithNewline = text.endsWith('\n');
  const lines = text.split('\n');
  let fence: FenceState | undefined;
  let mathOpen = false;
  let closedLast: StreamRepairEnd | undefined;

  for (let i = 0; i < lines.length; i++) {
    const t = trimRepairLine(lines[i]);
    closedLast = undefined;
    if (fence) {
      if (closesFence(t, fence)) {
        fence = undefined;
        closedLast = 'code';
      }
      continue;
    }
    if (mathOpen) {
      if (t === '$$') {
        mathOpen = false;
        closedLast = 'math';
      }
      continue;
    }
    if (t === '$$') {
      mathOpen = true;
      continue;
    }
    const opened = openFence(t, i);
    if (opened) {
      fence = opened;
      continue;
    }
  }

  if (fence) {
    const lastLine = lines[lines.length - 1];
    const lastTrimmed = trimRepairLine(lastLine);
    // Unfinished opening fence line with no newline yet: hold back until the info string completes.
    if (fence.lineIndex === lines.length - 1 && !endsWithNewline) {
      const prefix = lines.slice(0, fence.lineIndex).join('\n');
      return { repaired: fence.lineIndex > 0 ? prefix + '\n' : '', end: 'code' };
    }
    const indent = leadingIndent(lines[fence.lineIndex]);
    const closer = indent + fence.character.repeat(fence.length);
    // Partial closing fence run or indentation-only trailing line.
    const partialClose = !endsWithNewline && lastTrimmed.length > 0 && lastTrimmed.length < fence.length &&
      lastTrimmed.split('').every((ch: string): boolean => ch === fence!.character);
    const indentOnly = !endsWithNewline && lastLine.length > 0 && lastTrimmed.length === 0;
    if (partialClose || indentOnly) {
      const head = lines.slice(0, lines.length - 1).join('\n');
      return { repaired: head + '\n' + closer, end: 'code' };
    }
    const sep = endsWithNewline ? '' : '\n';
    return { repaired: text + sep + closer, end: 'code' };
  }

  if (mathOpen) {
    return { repaired: text, end: 'math' };
  }

  if (closedLast && !endsWithNewline) {
    return { repaired: text, end: closedLast };
  }

  // Table repair: early delimiter or half-written trailing row.
  const activeLines = endsWithNewline ? lines.slice(0, lines.length - 1) : lines;
  if (activeLines.length >= 1) {
    const lastIdx = activeLines.length - 1;
    const lastTrimmed = trimRepairLine(activeLines[lastIdx]);
    // Header followed by newline (or partial delimiter line) with no delimiter yet.
    if (endsWithNewline && lastTrimmed.startsWith('|') && lastTrimmed.endsWith('|') && countTableCells(lastTrimmed) >= 2 &&
        !(lastIdx > 0 && trimRepairLine(activeLines[lastIdx - 1]).startsWith('|'))) {
      const cols = countTableCells(lastTrimmed);
      const indent = leadingIndent(activeLines[lastIdx]);
      const delim = indent + '| ' + Array.from({ length: cols }, (): string => '---').join(' | ') + ' |';
      return { repaired: text + delim, end: 'table' };
    }
    if (!endsWithNewline && lastIdx >= 1 && isPartialTableDelimiter(lastTrimmed)) {
      const prevTrimmed = trimRepairLine(activeLines[lastIdx - 1]);
      if (prevTrimmed.startsWith('|') && prevTrimmed.endsWith('|') && countTableCells(prevTrimmed) >= 2) {
        const cols = countTableCells(prevTrimmed);
        const indent = leadingIndent(activeLines[lastIdx - 1]);
        const delim = indent + '| ' + Array.from({ length: cols }, (): string => '---').join(' | ') + ' |';
        const head = lines.slice(0, lines.length - 1).join('\n');
        return { repaired: head + '\n' + delim, end: 'table' };
      }
    }
    // Complete header + delimiter table with half-written trailing row.
    for (let i = activeLines.length - 1; i >= 1; i--) {
      if (isTableDelimiterLine(activeLines[i]) && trimRepairLine(activeLines[i - 1]).startsWith('|')) {
        if (!endsWithNewline && lastIdx > i) {
          const tailLine = trimRepairLine(lines[lines.length - 1]);
          if (tailLine.startsWith('|') || tailLine.length === 0) {
            return { repaired: lines.slice(0, lines.length - 1).join('\n') + '\n', end: 'table' };
          }
        }
        return { repaired: text, end: 'table' };
      }
      if (!trimRepairLine(activeLines[i]).startsWith('|')) break;
    }
  }

  // Hold back a trailing unfinished marker-only line.
  if (!endsWithNewline) {
    const lastLine = lines[lines.length - 1];
    if (isMarkersOnlyLine(lastLine)) {
      const head = lines.slice(0, lines.length - 1).join('\n');
      return { repaired: lines.length > 1 ? head + '\n' : '', end: 'text' };
    }
    // Close simple dangling bold `**text` on the growing line outside inline code spans and escapes.
    if (!lastLine.endsWith('**') && hasUnclosedBoldOutsideCode(lastLine)) {
      return { repaired: text + '**', end: 'text' };
    }
  }

  return { repaired: text, end: 'text' };
}

/**
 * Repairs incomplete streaming Markdown tails (open fences, half-written tables, marker-only lines,
 * dangling inline spans). Delegates to `libpersona_core_ohos.so` (`coreProjectStreamRepair`) when registered.
 */
export function repairStreamingMarkdown(text: string): StreamRepairResult {
  if (!text) return { repaired: '', end: 'text' };
  const hook = streamMarkdownCoreHooks.projectStreamRepair;
  if (hook) {
    try {
      const parsed = JSON.parse(hook(JSON.stringify({ text }))) as Record<string, Object>;
      const repaired = parsed?.['repaired'];
      const end = parsed?.['end'];
      if (typeof repaired === 'string' && (end === 'text' || end === 'code' || end === 'table' || end === 'math')) {
        return { repaired, end: end as StreamRepairEnd };
      }
    } catch (_) {}
  }
  return repairStreamingMarkdownFallback(text);
}

function plainOpenFenceFallback(text: string, drawn: readonly string[]): string {
  if (!text || (!text.includes('```') && !text.includes('~~~')) || drawn.length === 0) return text;
  const lines = text.split('\n');
  let fence: FenceState | undefined;
  let mathOpen = false;
  for (let i = 0; i < lines.length; i++) {
    const t = trimRepairLine(lines[i]);
    if (fence) {
      if (closesFence(t, fence)) fence = undefined;
      continue;
    }
    if (mathOpen) {
      if (t === '$$') mathOpen = false;
      continue;
    }
    if (t === '$$') {
      mathOpen = true;
      continue;
    }
    const opened = openFence(t, i);
    if (opened) fence = opened;
  }
  if (!fence) return text;
  const line = lines[fence.lineIndex];
  let run = 0;
  while (run < line.length && (line.charCodeAt(run) === 0x20 || line.charCodeAt(run) === 0x09 || line.charCodeAt(run) === 0x0d || isAppleWhitespaceCode(line.charCodeAt(run)))) {
    if (line.charCodeAt(run) === 0x00a0) return text;
    run++;
  }
  while (run < line.length && line[run] === fence.character) run++;
  const info = trimWhitespaceAndNewlines(line.slice(run));
  if (!info || !drawn.includes(info)) return text;
  const updated = lines.slice();
  updated[fence.lineIndex] = line.slice(0, run);
  return updated.join('\n');
}

/**
 * Strips drawn diagram/math info strings (e.g. `mermaid`, `math`) from a still-open code fence
 * while streaming. Delegates to `libpersona_core_ohos.so` (`coreProjectPlainOpenFence`) when registered.
 */
export function plainOpenFenceMarkdown(text: string, drawn: readonly string[] = DEFAULT_DRAWN_FENCES): string {
  if (!text || drawn.length === 0) return text;
  const hook = streamMarkdownCoreHooks.projectPlainOpenFence;
  if (hook) {
    try {
      const parsed = JSON.parse(hook(JSON.stringify({ text, drawn: Array.from(drawn) }))) as Record<string, Object>;
      if (typeof parsed?.['text'] === 'string') return parsed['text'] as string;
    } catch (_) {}
  }
  return plainOpenFenceFallback(text, drawn);
}

/** Fast deterministic FNV-1a 32-bit digest for stable, JSON.stringify-free block keys. */
export function fastTextHash(value: string): string {
  let hash = 0x811c9dc5;
  for (let i = 0; i < value.length; i++) {
    hash ^= value.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash.toString(36) + ':' + String(value.length);
}

/** Deterministic content key for nested inline Markdown nodes (prevents ForEach from skipping streaming/recycled spans). */
export function inlineNodeContentKey(node: MarkdownInline): string {
  if (!node.children.length) {
    return node.kind + ':' + node.url + ':' + fastTextHash(node.source || node.text);
  }
  const childSig = node.children.map((child: MarkdownInline) => inlineNodeContentKey(child)).join(',');
  return node.kind + ':' + node.url + ':' + fastTextHash((node.source || node.text) + '\u001f' + childSig);
}

/** Deterministic content key for nested quote/list Markdown blocks inside Repeat-reused containers. */
export function markdownBlockContentKey(block: MarkdownBlock): string {
  if (block.source) {
    return block.kind + ':' + block.marker + ':' + block.language + ':' + fastTextHash(block.source);
  }
  const inlineSig = block.inlines.map((n: MarkdownInline) => inlineNodeContentKey(n)).join('|');
  const childSig = block.children.map((c: MarkdownBlock) => markdownBlockContentKey(c)).join('|');
  const itemSig = block.items.map((item: MarkdownBlock) => markdownBlockContentKey(item)).join('|');
  const rowSig = block.rows.map((r: MarkdownTableRow) => markdownTableRowKey(r)).join('|');
  return block.kind + ':' + block.marker + ':' + block.language + ':' +
    fastTextHash([block.text, inlineSig, childSig, itemSig, rowSig].join('\u001e'));
}

export function markdownTableCellKey(cell: MarkdownInline[]): string {
  return fastTextHash(cell.map((n: MarkdownInline) => inlineNodeContentKey(n)).join('|'));
}

export function markdownTableRowKey(row: MarkdownTableRow): string {
  return (row.header ? 'h:' : 'b:') + fastTextHash(row.cells.map((cell: MarkdownInline[]) => markdownTableCellKey(cell)).join('||'));
}

export function isMarkdownMessageReplacement(prevText: string, nextText: string): boolean {
  return prevText.length > 0 && !nextText.startsWith(prevText);
}

class CachedChunk {
  source: string;
  entries: KeyedMarkdownBlock[];
  constructor(source: string, entries: KeyedMarkdownBlock[]) {
    this.source = source;
    this.entries = entries;
  }
}

function keyedBlocks(prefix: string, blocks: MarkdownBlock[], includeHash: boolean = true): KeyedMarkdownBlock[] {
  const result: KeyedMarkdownBlock[] = [];
  for (let i = 0; i < blocks.length; i++) {
    const block = blocks[i];
    if (!includeHash) {
      result.push({ key: prefix + '.' + String(i) + '.' + block.kind, block: block });
      continue;
    }
    const body = block.source || block.text || '';
    result.push({ key: prefix + '.' + String(i) + '.' + block.kind + '.' + fastTextHash(body), block: block });
  }
  return result;
}

/**
 * Incremental Markdown block cache for streaming and static messages.
 * Reuses parsed blocks and keys for every unchanged completed chunk (`done[i]`) and parses only the active tail.
 */
export class IncrementalMarkdownCache {
  private lastText: string = '';
  private lastRepairTail: boolean = false;
  private doneChunks: CachedChunk[] = [];
  private tailSource: string = '';
  private tailChunkIndex: number = -1;
  private tailBlocks: MarkdownBlock[] = [];
  private tailEntries: KeyedMarkdownBlock[] = [];
  private flattened: KeyedMarkdownBlock[] = [];
  private parseCountValue: number = 0;

  get parseCount(): number { return this.parseCountValue; }

  update(text: string, repairTail: boolean = false): KeyedMarkdownBlock[] {
    if (text === this.lastText && repairTail === this.lastRepairTail && (this.flattened.length > 0 || !text)) {
      return this.flattened;
    }
    this.lastText = text;
    this.lastRepairTail = repairTail;
    if (!text) {
      this.doneChunks = [];
      this.tailSource = '';
      this.tailChunkIndex = -1;
      this.tailBlocks = [];
      this.tailEntries = [];
      this.flattened = [];
      return this.flattened;
    }
    const split = splitStreamChunks(text);
    const nextDone: CachedChunk[] = [];
    for (let i = 0; i < split.done.length; i++) {
      const chunk = split.done[i];
      const existing = i < this.doneChunks.length ? this.doneChunks[i] : undefined;
      if (existing && existing.source === chunk) {
        nextDone.push(existing);
      } else {
        this.parseCountValue++;
        const blocks = parseMarkdown(chunk);
        nextDone.push(new CachedChunk(chunk, keyedBlocks('c' + String(i), blocks)));
      }
    }
    this.doneChunks = nextDone;

    const effectiveTail = repairTail && split.tail
      ? repairStreamingMarkdown(plainOpenFenceMarkdown(split.tail)).repaired
      : split.tail;
    if (effectiveTail !== this.tailSource) {
      this.tailSource = effectiveTail;
      this.tailChunkIndex = nextDone.length;
      if (effectiveTail) {
        this.parseCountValue++;
        this.tailBlocks = parseMarkdown(effectiveTail);
        this.tailEntries = keyedBlocks('t' + String(nextDone.length), this.tailBlocks, false);
      } else {
        this.tailBlocks = [];
        this.tailEntries = [];
      }
    } else if (this.tailChunkIndex !== nextDone.length) {
      this.tailChunkIndex = nextDone.length;
      this.tailEntries = this.tailBlocks.length > 0
        ? keyedBlocks('t' + String(nextDone.length), this.tailBlocks, false)
        : [];
    }

    const merged: KeyedMarkdownBlock[] = [];
    for (const chunk of this.doneChunks) {
      for (const entry of chunk.entries) merged.push(entry);
    }
    for (const entry of this.tailEntries) merged.push(entry);
    this.flattened = merged;
    return this.flattened;
  }

  reset(): void {
    this.lastText = '';
    this.lastRepairTail = false;
    this.doneChunks = [];
    this.tailSource = '';
    this.tailChunkIndex = -1;
    this.tailBlocks = [];
    this.tailEntries = [];
    this.flattened = [];
  }
}
