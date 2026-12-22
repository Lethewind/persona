/** A small, dependency-free Markdown tree for chat and resource text. */
const SLOT_OPEN_MARK: string = '\uE010';
const MATH_URI_PREFIX: string = 'persona-math:';

function decodePersonaMathUri(uri: string): string | undefined {
  if (!uri || !uri.startsWith(MATH_URI_PREFIX)) return undefined;
  try { return decodeURIComponent(uri.slice(MATH_URI_PREFIX.length)); } catch (_) { return undefined; }
}
const SLOT_CLOSE_MARK: string = '\uE011';

function extractSlotMarker(value: string): { clean: string; slotId: string } {
  if (!value) return { clean: value, slotId: '' };
  const closeAt = value.lastIndexOf(SLOT_CLOSE_MARK);
  if (closeAt < 0) return { clean: value, slotId: '' };
  const openAt = value.lastIndexOf(SLOT_OPEN_MARK, closeAt);
  if (openAt < 0) return { clean: value, slotId: '' };
  const id = value.slice(openAt + 1, closeAt).trim();
  if (!id || id.length > 64) return { clean: value, slotId: '' };
  const before = value.slice(0, openAt);
  const after = value.slice(closeAt + 1);
  if (after.trim().length > 0) return { clean: value, slotId: '' };
  const cleanBefore = before.endsWith(' ') ? before.slice(0, -1) : before;
  return { clean: cleanBefore + after, slotId: id };
}
export type MarkdownInlineKind = 'text' | 'bold' | 'italic' | 'strikethrough' | 'code' | 'link' | 'file' | 'image' | 'math';
export type MarkdownBlockKind = 'paragraph' | 'heading' | 'code' | 'rule' | 'quote' | 'list' | 'list-item' | 'table' | 'raw';

export interface MarkdownCoreHooks {
  projectMarkdown?: (input: string) => string;
}

let markdownCoreHooks: MarkdownCoreHooks = {};

/** Binds optional native Rust Markdown parser hook (`libpersona_core_ohos.so`). */
export function bindMarkdownCoreHooks(hooks: MarkdownCoreHooks): void {
  const next: MarkdownCoreHooks = {};
  if (hooks.projectMarkdown) next.projectMarkdown = hooks.projectMarkdown;
  markdownCoreHooks = next;
}

export function hasMarkdownCoreHooks(): boolean {
  return markdownCoreHooks.projectMarkdown !== undefined;
}

// System body, the rounded MarkdownUI 17-point ScaledMetric, and the CJK fallback's measured advance.
// CoreText switches from PingFang UI Text to its optically narrower Display face at 20 points.
const replyTypeSizes: number[][] = [
  [14,15,14.883], [15,15,14.883], [16,16,15.875], [17,17,16.851], [19,19,18.834], [21,20,19.154],
  [23,22,20.945], [28,26,24.754], [33,31,29.427], [40,37,35.018], [47,43,40.656], [53,48,45.293]
];

export function agentReplyBodySize(fontScale: number, han: boolean = false): number {
  const body = Math.min(53, Math.max(14, 17 * fontScale));
  let upper = 1;
  while (upper < replyTypeSizes.length - 1 && body > replyTypeSizes[upper][0]) upper++;
  const a = replyTypeSizes[upper - 1], b = replyTypeSizes[upper], column = han ? 2 : 1;
  return a[column] + (b[column] - a[column]) * (body - a[0]) / (b[0] - a[0]);
}

/** Font advances of the native recap's mixed CJK and Latin body at standard and largest Dynamic Type. */
export function recapGlyphSize(bodyPoints: number, han: boolean): number {
  const regular = han ? 16.4 : 17;
  const largest = han ? 43.6 : 42;
  if (bodyPoints <= 17) return bodyPoints * regular / 17;
  return regular + (bodyPoints - 17) * (largest - regular) / (48 - 17);
}

export class MarkdownProseRun {
  text: string;
  han: boolean;
  constructor(text: string, han: boolean) { this.text = text; this.han = han; }
}

export function markdownProseRuns(text: string): MarkdownProseRun[] {
  const result: MarkdownProseRun[] = [];
  for (const scalar of text) {
    const point = scalar.codePointAt(0) ?? 0;
    const han = point >= 0x3400 && point <= 0x9fff || point >= 0xf900 && point <= 0xfaff ||
      point >= 0x20000 && point <= 0x323af || point >= 0x3000 && point <= 0x303f || point >= 0xff01 && point <= 0xff60;
    const previous = result[result.length - 1];
    const variation = point >= 0xfe00 && point <= 0xfe0f || point >= 0xe0100 && point <= 0xe01ef;
    if (previous && (previous.han === han || variation)) previous.text += scalar;
    else result.push(new MarkdownProseRun(scalar,han));
  }
  return result;
}

export function hasHanProse(nodes: MarkdownInline[]): boolean {
  return nodes.some((node: MarkdownInline) => node.kind === 'text' && /[\u3400-\u9fff]/.test(node.text) ||
    (node.kind === 'bold' || node.kind === 'italic' || node.kind === 'strikethrough') && hasHanProse(node.children));
}

export class MarkdownInline {
  kind: MarkdownInlineKind = 'text';
  text: string = '';
  url: string = '';
  source: string = '';
  children: MarkdownInline[] = [];
  /** Inline code (or a file label drawn as code) that meets a CJK letter directly gets a thin space on that side. */
  gapBefore: boolean = false;
  gapAfter: boolean = false;

  constructor(kind: MarkdownInlineKind = 'text', text: string = '', url: string = '', children: MarkdownInline[] = [], source: string = '') {
    this.kind = kind;
    this.text = text;
    this.url = url;
    this.children = children;
    this.source = source;
  }
}

export class MarkdownTableRow {
  cells: MarkdownInline[][] = [];
  cellSlotIds: string[] = [];
  header: boolean = false;
}

export class MarkdownBlock {
  kind: MarkdownBlockKind = 'paragraph';
  source: string = '';
  slotId: string = '';
  text: string = '';
  language: string = '';
  marker: string = '';
  ordered: boolean = false;
  level: number = 0;
  children: MarkdownBlock[] = [];
  items: MarkdownBlock[] = [];
  rows: MarkdownTableRow[] = [];
  alignments: string[] = [];
  inlines: MarkdownInline[] = [];

  constructor(kind: MarkdownBlockKind = 'paragraph', source: string = '') {
    this.kind = kind;
    this.source = source;
  }
}

class ListMarker {
  indent: number = 0;
  marker: string = '';
  content: string = '';
  contentIndent: number = 0;
  ordered: boolean = false;
}

class FenceMarker {
  character: string = '`';
  length: number = 3;
  language: string = '';
}

class LinkCandidate {
  end: number = 0;
  source: string = '';
  label: string = '';
  url: string = '';
}

function listMarker(line: string): ListMarker | undefined {
  const match = /^( *)([-+*]|[0-9]{1,9}[.)])(?:([ \t]+)(.*)|([ \t]*))$/.exec(line);
  if (!match || match[1].length > 3) return undefined;
  const marker = new ListMarker();
  marker.indent = match[1].length;
  marker.marker = match[2];
  marker.content = match[4] || '';
  const spacing = match[3] || ' ';
  marker.contentIndent = marker.indent + marker.marker.length + spacing.length;
  marker.ordered = /^[0-9]/.test(marker.marker);
  return marker;
}

function fenceMarker(line: string): FenceMarker | undefined {
  const match = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
  if (!match) return undefined;
  const character = match[1][0];
  const info = match[2].trim();
  if (character === '`' && info.includes('`')) return undefined;
  const marker = new FenceMarker();
  marker.character = character;
  marker.length = match[1].length;
  marker.language = info.split(/[ \t]+/)[0] || '';
  return marker;
}

function isFenceClose(line: string, fence: FenceMarker): boolean {
  const body = line.replace(/^ {0,3}/, '');
  let count = 0;
  while (count < body.length && body[count] === fence.character) count++;
  return count >= fence.length && body.slice(count).trim().length === 0;
}

function headingMatch(line: string): RegExpExecArray | null {
  return /^( {0,3})(#{1,6})(?:[ \t]+|$)(.*)$/.exec(line);
}

function headingBody(value: string): string {
  return value.replace(/[ \t]+#+[ \t]*$/, '').trim();
}

function isRule(line: string): boolean {
  return /^( {0,3})(?:\*[ \t]*){3,}$/.test(line) || /^( {0,3})(?:-[ \t]*){3,}$/.test(line) || /^( {0,3})(?:_[ \t]*){3,}$/.test(line);
}

function quotePrefix(line: string): RegExpExecArray | null {
  return /^ {0,3}>[ \t]?/.exec(line);
}

function splitTableCells(line: string): string[] {
  let value = line.trim();
  if (value.startsWith('|')) value = value.slice(1);
  if (value.endsWith('|') && !endsWithEscapedPipe(value)) value = value.slice(0, -1);
  const cells: string[] = [];
  let cell = '';
  let codeTicks = 0;
  for (let index = 0; index < value.length;) {
    const character = value[index];
    if (character === '\\' && index + 1 < value.length) {
      cell += codeTicks && value[index + 1] === '|' ? '|' : character + value[index + 1];
      index += 2;
      continue;
    }
    if (character === '`') {
      let end = index + 1;
      while (end < value.length && value[end] === '`') end++;
      const count = end - index;
      if (codeTicks === 0) {
        if (findCodeEnd(value, index, count) >= 0) codeTicks = count;
      } else if (codeTicks === count) {
        codeTicks = 0;
      }
      cell += value.slice(index, end);
      index = end;
      continue;
    }
    if (character === '<' && codeTicks === 0) {
      const br = /^<br\s*\/?>/i.exec(value.slice(index));
      if (br) { cell += '\n'; index += br[0].length; continue; }
    }
    if (character === '|' && codeTicks === 0) {
      cells.push(cell.trim());
      cell = '';
    } else cell += character;
    index++;
  }
  cells.push(cell.trim());
  return cells;
}

function endsWithEscapedPipe(value: string): boolean {
  if (!value.endsWith('|')) return false;
  let slashes = 0;
  for (let index = value.length - 2; index >= 0 && value[index] === '\\'; index--) slashes++;
  return slashes % 2 === 1;
}

function hasTableSeparator(line: string): boolean {
  const trimmed = line.trim();
  return !/^ {4}/.test(line) && (splitTableCells(line).length > 1 || trimmed.startsWith('|') ||
    (trimmed.endsWith('|') && !endsWithEscapedPipe(trimmed)));
}

function tableAlignments(line: string, columns: number): string[] | undefined {
  if (/^ {4}/.test(line)) return undefined;
  const cells = splitTableCells(line);
  if (cells.length !== columns || columns < 1) return undefined;
  const result: string[] = [];
  for (const cell of cells) {
    if (!/^:?-{1,}:?$/.test(cell)) return undefined;
    const left = cell.startsWith(':');
    const right = cell.endsWith(':');
    result.push(left && right ? 'center' : right ? 'end' : 'start');
  }
  return result;
}

// File references are presented separately from links that can open a web reader.
export function markdownFilePath(destination: string): string {
  if (!destination || destination.startsWith('//') || /[\u0000-\u001f\u007f\\<>?"%]/.test(destination)) return '';
  const path = destination.replace(/(?::[1-9]\d*(?::[1-9]\d*)?|#L[1-9]\d*(?:-L?[1-9]\d*)?)$/, '');
  if (path.includes(':') || path.includes('#') || path.split('/').includes('..')) return '';
  return /(?:^|\/)[^/]+\.[a-zA-Z0-9][a-zA-Z0-9_+-]{0,15}$/.test(path) ? path : '';
}

export function chatFilePath(destination: string, cwd: string): string {
  const path = markdownFilePath(destination), root = cwd.replace(/\/+$/, '');
  if (!path || !cwd.startsWith('/') || cwd.split('/').includes('..')) return '';
  if (path.startsWith('/')) return path.startsWith(root + '/') ? path : '';
  return root + '/' + path.replace(/^\.\//, '');
}

function localImageDestination(url: string): string {
  if (!/\.(png|jpe?g|gif|webp|heic|heif)$/i.test(url) || /%(?:2f|5c|2e|25)/i.test(url)) return '';
  try { return markdownFilePath(decodeURIComponent(url).replace(/\\([()])/g, '$1')); }
  catch (_) { return ''; }
}

/** Resolve images on the paired machine, including the current user’s temporary exports. */
export function chatImagePath(url: string, cwd: string): string {
  const path = localImageDestination(url);
  if (!path || path.includes('//')) return '';
  const workspacePath = chatFilePath(path, cwd);
  if (workspacePath) return workspacePath;
  const home = /^(\/(?:Users|home)\/[^/]+)(?:\/|$)/.exec(cwd);
  if (home && !cwd.split('/').includes('..') && path.startsWith(home[1] + '/tmp/')) return path;
  return /^\/(?:[^/]+\/)*\.codex(?:-[\w-]+)?\/visualizations\/\d{4}\/\d{2}\/\d{2}\/[\w-]+\/(?:[^/.][^/]*\/)*[^/]+$/.test(path) ? path : '';
}

export type MarkdownLinkProvider = 'github' | 'figma' | 'linear' | 'notion' | 'googledrive';

/** Match the provider by the URL authority, independent of the visible Markdown label. */
export function markdownLinkProvider(url: string): MarkdownLinkProvider | undefined {
  if (!safeHttpUrl(url)) return undefined;
  const match = /^https?:\/\/([a-z0-9.-]+)(?::[0-9]+)?(?:[/?#]|$)/i.exec(url);
  const host = match?.[1].toLowerCase();
  if (!host) return undefined;
  if (host === 'github.com' || host.endsWith('.github.com')) return 'github';
  if (host === 'figma.com' || host.endsWith('.figma.com')) return 'figma';
  if (host === 'linear.app') return 'linear';
  if (host === 'notion.so' || host.endsWith('.notion.so') || host === 'app.notion.com') return 'notion';
  if (['docs.google.com', 'drive.google.com', 'sheets.google.com', 'slides.google.com'].includes(host)) return 'googledrive';
  return undefined;
}

/** Keep the slash with a short command in prose. Leave URLs, paths and inline code literal. */
export function markdownProseText(text: string): string {
  return text.replace(/(^|[\s（(「“])\/(?=[a-zA-Z][\w-]{0,31}(?:$|[\s.,!?;:，。！？、；：）)”」]|[\u3400-\u9fff]))/g, '$1/\u2060');
}

/** Convert native UTF-16 offsets to source text, omitting only marks inserted by the renderer. */
export function markdownCodeSelection(nodes: readonly MarkdownInline[], start: number, end: number, transcriptMarks: boolean = false,
  workspaceRoot: string = '', hasMediaOwner: boolean = false,
  shortFileLabels?: ReadonlyMap<string, string>, streaming: boolean = false): string | undefined {
  let cursor = 0, selected = '', decoration = false;
  function append(value: string): void {
    selected += value.slice(Math.max(0, start - cursor), Math.max(0, end - cursor));
    cursor += value.length;
  }
  function pad(): void { if (cursor >= start && cursor < end) decoration = true; cursor++; }
  function prose(value: string): void {
    const rendered = transcriptMarks ? markdownProseText(value) : value;
    if (rendered === value) { append(value); return; }
    let original = 0;
    for (let i = 0; i < rendered.length; i++) {
      if (rendered[i] === value[original]) append(value[original++]);
      else pad();
    }
  }
  function code(node: MarkdownInline, value: string): void {
    if (node.gapBefore) pad();
    append(value);
    if (node.gapAfter) pad();
  }
  function read(parts: readonly MarkdownInline[]): void {
    for (const node of parts) {
      if (node.kind === 'code') code(node, node.text);
      else if (node.kind === 'text') prose(node.text);
      else if (node.kind === 'math') prose(node.text);
      else if (node.kind === 'image') prose(safeHttpUrl(node.url) ? node.source : markdownInlineText(node.children));
      else if (node.kind === 'file') {
        const label = markdownInlineText(node.children);
        if (hasMediaOwner && chatImagePath(node.url, workspaceRoot)) { pad(); pad(); append(label); }
        else if (chatFilePath(node.url, workspaceRoot)) {
          append(shortFileLabels ? shortenedFileLinkLabel(node, shortFileLabels, workspaceRoot, streaming) : label);
        }
        else code(node, label);
      } else {
        if (transcriptMarks && node.kind === 'link' && markdownLinkProvider(node.url)) pad();
        read(node.children);
      }
    }
  }
  read(nodes);
  return decoration && end <= cursor ? selected : undefined;
}

export class MarkdownMediaRun {
  nodes: MarkdownInline[] = [];
  path: string;
  label: string;
  constructor(path: string = '', label: string = '') { this.path = path; this.label = label; }
}

/** Keep text and its styling on both sides of each image in source order. */
export function markdownMediaRuns(nodes: MarkdownInline[], cwd: string): MarkdownMediaRun[] {
  const runs: MarkdownMediaRun[] = [];
  function append(node: MarkdownInline): void {
    if (!runs.length || runs[runs.length - 1].path) runs.push(new MarkdownMediaRun());
    runs[runs.length - 1].nodes.push(node);
  }
  for (const node of nodes) {
    const path = node.kind === 'image' ? chatImagePath(node.url, cwd) : '';
    if (path) runs.push(new MarkdownMediaRun(path, markdownInlineText(node.children)));
    else if (node.children.length && node.kind !== 'image') {
      const children = markdownMediaRuns(node.children, cwd);
      if (!children.some(run => !!run.path)) append(node);
      else for (const child of children) {
        if (child.path) runs.push(child);
        else append(new MarkdownInline(node.kind, node.text, node.url, child.nodes, node.source));
      }
    } else append(node);
  }
  return runs;
}

export function markdownImagePaths(blocks: MarkdownBlock[], cwd: string): string[] {
  const paths = new Set<string>();
  function inline(nodes: MarkdownInline[]): void {
    for (const node of nodes) {
      if (node.kind === 'image' || node.kind === 'file') {
        const path = chatImagePath(node.url, cwd);
        if (path) paths.add(path);
      } else inline(node.children);
    }
  }
  function visit(list: MarkdownBlock[]): void {
    for (const block of list) {
      inline(block.inlines);
      for (const row of block.rows) for (const cell of row.cells) inline(cell);
      visit(block.children); visit(block.items);
    }
  }
  visit(blocks);
  return Array.from(paths);
}

export function structuredBubble(text: string): boolean {
  return text.includes('\n') || /^ {0,3}(?:>|#{1,6}\s|[-+*]\s|\d+[.)]\s|~~~|```)/.test(text);
}

export type MarkdownEntityKind = 'task' | 'agent' | 'conversation' | 'doc';

export interface MarkdownEntityRoute {
  readonly kind: MarkdownEntityKind;
  readonly id: string;
  readonly docKind?: string;
  readonly machineId?: string;
  readonly manager?: string;
  readonly itemId?: string;
  readonly openAddress: string;
}

export interface TodoTitleEntry {
  readonly id: string;
  readonly title: string;
  readonly manager?: string;
}

export interface ReplyEntityLinkItem {
  readonly key: string;
  readonly kind: MarkdownEntityKind;
  readonly id: string;
  readonly docKind?: string;
  readonly label: string;
  readonly hoverId: string;
  readonly url: string;
  readonly openAddress: string;
  readonly machineId?: string;
  readonly manager?: string;
  readonly itemId?: string;
  readonly isCodeLabel: boolean;
}

function queryParamValue(rawQuery: string, targetKey: string): string {
  if (!rawQuery) return '';
  const clean = rawQuery.startsWith('?') ? rawQuery.slice(1) : rawQuery;
  const parts = clean.split('&');
  for (let i = 0; i < parts.length; i++) {
    const pair = parts[i];
    const eq = pair.indexOf('=');
    const k = eq >= 0 ? pair.slice(0, eq) : pair;
    const v = eq >= 0 ? pair.slice(eq + 1) : '';
    try {
      if (decodeURIComponent(k) === targetKey) return decodeURIComponent(v).trim();
    } catch (_) {
      if (k === targetKey) return v.trim();
    }
  }
  return '';
}

function safeDecodeSegment(raw: string): string {
  try {
    return decodeURIComponent(raw).trim();
  } catch (_) {
    return raw.trim();
  }
}

function appendEntityQuery(base: string, manager?: string, itemId?: string): string {
  const params: string[] = [];
  if (manager) params.push('manager=' + encodeURIComponent(manager));
  if (itemId) params.push('at=' + encodeURIComponent(itemId));
  if (params.length === 0) return base;
  return base + (base.includes('?') ? '&' : '?') + params.join('&');
}

export function stripPersonaUriQuery(address: string): string {
  const clean = (address || '').trim();
  if (!clean.startsWith('persona://')) return clean;
  const hashIdx = clean.indexOf('#');
  const withoutHash = hashIdx >= 0 ? clean.slice(0, hashIdx) : clean;
  const qIdx = withoutHash.indexOf('?');
  return qIdx >= 0 ? withoutHash.slice(0, qIdx) : withoutHash;
}

export function parseMarkdownEntityRoute(destination: string): MarkdownEntityRoute | undefined {
  const clean = (destination || '').trim();
  if (!clean || /[\u0000-\u0020\u007f<>"'\\]/.test(clean)) return undefined;
  const hashSplit = clean.split('#', 1)[0];
  const qIndex = hashSplit.indexOf('?');
  const pathOnly = qIndex >= 0 ? hashSplit.slice(0, qIndex) : hashSplit;
  const query = qIndex >= 0 ? hashSplit.slice(qIndex + 1) : '';
  const manager = queryParamValue(query, 'manager') || undefined;
  const itemId = queryParamValue(query, 'at') || undefined;

  if (pathOnly.startsWith('persona://')) {
    const rest = pathOnly.slice('persona://'.length);
    const slash = rest.indexOf('/');
    if (slash <= 0) return undefined;
    const host = rest.slice(0, slash).toLowerCase();
    const tail = rest.slice(slash + 1);
    const parts = tail.split('/').filter((p: string) => p.length > 0).map(safeDecodeSegment);
    if (host === 'task' && parts.length === 1) {
      return {
        kind: 'task',
        id: parts[0],
        manager,
        itemId,
        openAddress: appendEntityQuery('persona://task/' + encodeURIComponent(parts[0]), manager, itemId)
      };
    }
    if (host === 'session' && parts.length === 2) {
      return {
        kind: 'agent',
        id: parts[1],
        machineId: parts[0],
        manager,
        itemId,
        openAddress: appendEntityQuery('persona://session/' + encodeURIComponent(parts[0]) + '/' + encodeURIComponent(parts[1]), manager, itemId)
      };
    }
    if (host === 'kb' && parts.length >= 2) {
      return {
        kind: 'doc',
        docKind: parts[0],
        id: parts.slice(1).join('/'),
        manager,
        itemId,
        openAddress: appendEntityQuery(pathOnly, manager, itemId)
      };
    }
    return undefined;
  }

  if (!pathOnly.startsWith('/') || pathOnly.startsWith('//')) return undefined;
  const parts = pathOnly.slice(1).split('/').filter((p: string) => p.length > 0).map(safeDecodeSegment);
  if (parts.length === 2 && parts[0] === 'todos') {
    const id = parts[1];
    return { kind: 'task', id, manager, itemId, openAddress: appendEntityQuery('persona://task/' + encodeURIComponent(id), manager, itemId) };
  }
  if (parts.length === 1 && parts[0] === 'todos') {
    const todoId = queryParamValue(query, 'id');
    if (todoId) {
      return { kind: 'task', id: todoId, manager, itemId, openAddress: appendEntityQuery('persona://task/' + encodeURIComponent(todoId), manager, itemId) };
    }
  }
  if (parts.length === 3 && parts[0] === 's') {
    return {
      kind: 'agent',
      id: parts[2],
      machineId: parts[1],
      manager,
      itemId,
      openAddress: appendEntityQuery('persona://session/' + encodeURIComponent(parts[1]) + '/' + encodeURIComponent(parts[2]), manager, itemId)
    };
  }
  if (parts.length === 2 && parts[0] === 'persona') {
    const id = parts[1];
    const machine = queryParamValue(query, 'machine') || queryParamValue(query, 'machine_id');
    return { kind: 'conversation', id, machineId: machine || undefined, manager, itemId, openAddress: clean };
  }
  if (parts.length >= 2 && (parts[0] === 'docs' || parts[0] === 'kb') && !markdownFilePath(pathOnly)) {
    const isDocs = parts[0] === 'docs';
    const docKind = isDocs ? 'docs' : (parts.length >= 3 ? parts[1] : 'docs');
    const id = isDocs ? parts.slice(1).join('/') : (parts.length >= 3 ? parts.slice(2).join('/') : parts[1]);
    return {
      kind: 'doc',
      docKind,
      id,
      manager,
      itemId,
      openAddress: isDocs
        ? clean
        : appendEntityQuery('persona://kb/' + encodeURIComponent(docKind) + '/' + id.split('/').map((p: string) => encodeURIComponent(p)).join('/'), manager, itemId)
    };
  }
  return undefined;
}

export function resolveCachedTodoTitle(
  label: string,
  url: string,
  todos: readonly TodoTitleEntry[],
  defaultManager: string = ''
): { readonly text: string; readonly hoverId: string; readonly matched: boolean } {
  const cleanLabel = (label || '').trim();
  const route = parseMarkdownEntityRoute(url);
  if (!route || route.kind !== 'task' || !route.id.startsWith('todo_')) {
    return { text: cleanLabel || url, hoverId: '', matched: false };
  }
  const bare = cleanLabel === route.id || cleanLabel === url || cleanLabel === '/todos/' + route.id || cleanLabel === '/todos?id=' + route.id;
  if (!bare) return { text: cleanLabel, hoverId: '', matched: false };
  const targetManager = (route.manager || defaultManager || '').trim();
  for (let i = 0; i < todos.length; i++) {
    const entry = todos[i];
    if (entry.id !== route.id) continue;
    const entryManager = (entry.manager || '').trim();
    if (targetManager && entryManager && entryManager !== targetManager) continue;
    const title = (entry.title || '').trim();
    if (title) return { text: title, hoverId: route.id, matched: true };
  }
  return { text: cleanLabel || route.id, hoverId: '', matched: false };
}

function stripMarkdownQuotePrefix(line: string): { readonly body: string; readonly depth: number } {
  let rest = line;
  let depth = 0;
  while (true) {
    const match = quotePrefix(rest);
    if (!match) break;
    rest = rest.slice(match[0].length);
    depth++;
  }
  return { body: rest, depth };
}

function rewriteTodoLinksOutsideCode(
  line: string,
  todos: readonly TodoTitleEntry[],
  defaultManager: string
): string {
  let out = '';
  let i = 0;
  while (i < line.length) {
    if (line[i] === '\\' && i + 1 < line.length) {
      out += line.slice(i, i + 2);
      i += 2;
      continue;
    }
    if (line[i] === '`') {
      const run = delimiterRun(line, i, '`');
      const close = findCodeEnd(line, i, run);
      const end = close >= 0 ? close + run : i + run;
      out += line.slice(i, end);
      i = end;
      continue;
    }
    if (line[i] === '!' && i + 1 < line.length && line[i + 1] === '[') {
      const candidate = linkCandidate(line, i + 1);
      if (candidate) {
        out += line.slice(i, candidate.end);
        i = candidate.end;
        continue;
      }
    }
    if (line[i] === '[') {
      const candidate = linkCandidate(line, i);
      if (candidate) {
        const rawLabel = candidate.label;
        const trimmedLabel = rawLabel.trim();
        if (!(rawLabel.startsWith('`') && rawLabel.endsWith('`'))) {
          const resolved = resolveCachedTodoTitle(rawLabel, candidate.url, todos, defaultManager);
          if (resolved.matched && resolved.text !== trimmedLabel) {
            const safeTitle = resolved.text.replace(/[\[\]]/g, '');
            const destTail = candidate.source.slice(rawLabel.length + 2);
            out += '[' + safeTitle + ']' + destTail;
            i = candidate.end;
            continue;
          }
        }
        out += candidate.source;
        i = candidate.end;
        continue;
      }
    }
    out += line[i];
    i++;
  }
  return out;
}

/**
 * Replaces bare cached to-do labels (`[todo_abc](/todos/todo_abc)` / `[todo_abc](persona://task/todo_abc)`)
 * outside fenced code blocks with cached task titles while leaving code labels and authored titles untouched (`#25896`).
 */
export function resolveReplyMarkdownLinks(
  source: string,
  todos: readonly TodoTitleEntry[],
  defaultManager: string = ''
): string {
  if (!source || todos.length === 0 || (!source.includes('todo_') && !source.includes('/todos') && !source.includes('persona://task/'))) {
    return source;
  }
  const lines = source.split('\n');
  let activeFence: FenceMarker | undefined = undefined;
  let activeFenceQuoteDepth = 0;
  let changed = false;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const quoted = stripMarkdownQuotePrefix(line);
    if (activeFence) {
      if (quoted.depth < activeFenceQuoteDepth) {
        activeFence = undefined;
        activeFenceQuoteDepth = 0;
      } else {
        if (quoted.depth === activeFenceQuoteDepth && isFenceClose(quoted.body, activeFence)) {
          activeFence = undefined;
          activeFenceQuoteDepth = 0;
        }
        continue;
      }
    }
    const opened = fenceMarker(quoted.body);
    if (opened) {
      activeFence = opened;
      activeFenceQuoteDepth = quoted.depth;
      continue;
    }
    const nextLine = rewriteTodoLinksOutsideCode(line, todos, defaultManager);
    if (nextLine !== line) {
      lines[i] = nextLine;
      changed = true;
    }
  }
  return changed ? lines.join('\n') : source;
}

export function extractReplyEntityLinks(
  source: string,
  todos: readonly TodoTitleEntry[] = [],
  defaultManager: string = ''
): ReplyEntityLinkItem[] {
  if (!source) return [];
  const blocks = parseMarkdown(source);
  const items: ReplyEntityLinkItem[] = [];
  const seen = new Set<string>();

  const hasCodeChild = (nodes: readonly MarkdownInline[]): boolean => {
    for (let i = 0; i < nodes.length; i++) {
      if (nodes[i].kind === 'code') return true;
      if (nodes[i].children.length > 0 && hasCodeChild(nodes[i].children)) return true;
    }
    return false;
  };

  const visitInlines = (nodes: readonly MarkdownInline[]): void => {
    for (let i = 0; i < nodes.length; i++) {
      const node = nodes[i];
      if (node.kind === 'link') {
        const route = parseMarkdownEntityRoute(node.url);
        const isCode = hasCodeChild(node.children);
        if (route || isCode) {
          const rawLabel = markdownInlineText(node.children).trim() || node.url;
          const resolved = resolveCachedTodoTitle(rawLabel, node.url, todos, defaultManager);
          const key = node.url + '|' + resolved.text + '|' + (route?.manager || '');
          if (!seen.has(key)) {
            seen.add(key);
            items.push({
              key,
              kind: route ? route.kind : 'doc',
              id: route ? route.id : rawLabel,
              docKind: route?.docKind,
              label: isCode ? rawLabel : resolved.text,
              hoverId: isCode ? '' : resolved.hoverId,
              url: node.url,
              openAddress: route ? route.openAddress : node.url,
              machineId: route?.machineId,
              manager: route?.manager,
              itemId: route?.itemId,
              isCodeLabel: isCode
            });
          }
        }
      }
      if (node.children.length > 0) visitInlines(node.children);
    }
  };

  const visitBlocks = (list: readonly MarkdownBlock[]): void => {
    for (let i = 0; i < list.length; i++) {
      const block = list[i];
      if (block.inlines.length > 0) visitInlines(block.inlines);
      if (block.children.length > 0) visitBlocks(block.children);
      if (block.items.length > 0) visitBlocks(block.items);
      for (let r = 0; r < block.rows.length; r++) {
        const row = block.rows[r];
        for (let c = 0; c < row.cells.length; c++) visitInlines(row.cells[c]);
      }
    }
  };

  visitBlocks(blocks);
  return items;
}

export function safeHttpUrl(value: string): boolean {
  if (!/^https?:\/\//i.test(value)) return false;
  if (/[\u0000-\u0020\u007f<>"'\\]/.test(value)) return false;
  const authority = value.replace(/^https?:\/\//i, '').split(/[/?#]/, 1)[0];
  const host = authority.slice(authority.lastIndexOf('@') + 1);
  return host.length > 0 && !host.startsWith(':') && !host.startsWith('.') && !host.endsWith('.');
}

function findBracketEnd(value: string, start: number): number {
  let depth = 0;
  for (let index = start + 1; index < value.length; index++) {
    if (value[index] === '\\') { index++; continue; }
    if (value[index] === '`') {
      const run = delimiterRun(value, index, '`');
      const close = findCodeEnd(value, index, run);
      index = close >= 0 ? close + run - 1 : index + run - 1;
      continue;
    }
    if (value[index] === '[') depth++;
    else if (value[index] === ']') {
      if (depth === 0) return index;
      depth--;
    }
  }
  return -1;
}

function scanLinkTitleClose(value: string, start: number): number {
  let pos = start;
  while (pos < value.length && (value[pos] === ' ' || value[pos] === '\t')) pos++;
  if (pos < value.length && value[pos] === ')') return pos;
  if (pos === start || pos >= value.length) return -1;
  const quote = value[pos];
  if (quote !== '"' && quote !== '\'') return -1;
  pos++;
  while (pos < value.length) {
    if (value[pos] === '\\' && pos + 1 < value.length) { pos += 2; continue; }
    if (value[pos] === '\n') return -1;
    if (value[pos] === quote) {
      pos++;
      while (pos < value.length && (value[pos] === ' ' || value[pos] === '\t')) pos++;
      return pos < value.length && value[pos] === ')' ? pos : -1;
    }
    pos++;
  }
  return -1;
}

function linkCandidate(value: string, start: number): LinkCandidate | undefined {
  const closeLabel = findBracketEnd(value, start);
  if (closeLabel < 0 || value[closeLabel + 1] !== '(') return undefined;
  let urlStart = closeLabel + 2;
  while (urlStart < value.length && (value[urlStart] === ' ' || value[urlStart] === '\t')) urlStart++;
  let close = -1;
  let url = '';
  if (value[urlStart] === '<') {
    let angleEnd = -1;
    for (let index = urlStart + 1; index < value.length; index++) {
      if (value[index] === '\\' && index + 1 < value.length) { index++; continue; }
      if (value[index] === '\n' || value[index] === '<') break;
      if (value[index] === '>') { angleEnd = index; break; }
    }
    if (angleEnd < 0) return undefined;
    close = scanLinkTitleClose(value, angleEnd + 1);
    if (close < 0) return undefined;
    url = value.slice(urlStart + 1, angleEnd);
  } else {
    let depth = 0;
    let urlEnd = -1;
    for (let index = urlStart; index < value.length; index++) {
      if (value[index] === '\\') { index++; continue; }
      if (depth === 0 && (value[index] === ' ' || value[index] === '\t')) {
        const titledClose = scanLinkTitleClose(value, index);
        if (titledClose >= 0) {
          urlEnd = index;
          close = titledClose;
          break;
        }
      }
      if (value[index] === '(') depth++;
      else if (value[index] === ')') {
        if (depth === 0) { urlEnd = index; close = index; break; }
        depth--;
      }
    }
    if (close < 0 || urlEnd < 0) return undefined;
    url = value.slice(urlStart, urlEnd);
  }
  const source = value.slice(start, close + 1);
  const candidate = new LinkCandidate();
  candidate.end = close + 1;
  candidate.source = source;
  candidate.label = value.slice(start + 1, closeLabel);
  candidate.url = url;
  return candidate;
}

function delimiterRun(value: string, start: number, delimiter: string): number {
  let end = start;
  while (end < value.length && value[end] === delimiter) end++;
  return end - start;
}

function findCodeEnd(value: string, start: number, run: number): number {
  let index = start + run;
  while (index < value.length) {
    const next = value.indexOf('`', index);
    if (next < 0) return -1;
    const count = delimiterRun(value, next, '`');
    if (count === run) return next;
    index = next + count;
  }
  return -1;
}

function normalizeInlineCode(value: string): string {
  let result = value.replace(/\n/g, ' ');
  if (result.length > 2 && result.startsWith(' ') && result.endsWith(' ') && result.trim().length > 0)
    result = result.slice(1, -1);
  return result;
}

function escapedAt(value: string, index: number): boolean {
  let slashes = 0;
  for (let at = index - 1; at >= 0 && value[at] === '\\'; at--) slashes++;
  return slashes % 2 === 1;
}

function emphasisClose(value: string, start: number, delimiter: string): number {
  let index = start + delimiter.length;
  while (index < value.length) {
    if (value[index] === '\\') { index += 2; continue; }
    if (value[index] === '`') {
      const run = delimiterRun(value, index, '`');
      const close = findCodeEnd(value, index, run);
      index = close >= 0 ? close + run : index + run;
      continue;
    }
    const delimiterLength = delimiterRun(value, index, delimiter[0]);
    if (delimiterLength > 0) {
      if (escapedAt(value, index)) { index += delimiterLength; continue; }
      if (delimiterLength !== delimiter.length) { index += delimiterLength; continue; }
      const before = value[index - 1] || '';
      const after = value[index + delimiter.length] || '';
      if (before.trim().length > 0 && (delimiter.length > 1 || after !== delimiter[0])) return index;
      index += delimiterLength;
      continue;
    }
    index++;
  }
  return -1;
}

function isWordCharacter(value: string): boolean {
  return /^[A-Za-z0-9]$/.test(value);
}

function trimBareUrl(value: string): string {
  let result = value.replace(/[.,;:!?，。！？；：、"']+$/, '');
  let changed = true;
  while (changed) {
    changed = false;
    if (result.endsWith(')') && (result.match(/\)/g) || []).length > (result.match(/\(/g) || []).length) {
      result = result.slice(0, -1); changed = true;
    }
    if (result.endsWith(']') && (result.match(/\]/g) || []).length > (result.match(/\[/g) || []).length) {
      result = result.slice(0, -1); changed = true;
    }
    if (result.endsWith('}') && (result.match(/\}/g) || []).length > (result.match(/\{/g) || []).length) {
      result = result.slice(0, -1); changed = true;
    }
  }
  return result;
}

function bareUrlAt(value: string, start: number): string {
  if (start > 0 && isWordCharacter(value[start - 1])) return '';
  if (!value.startsWith('http://', start) && !value.startsWith('https://', start)) return '';
  let end = start;
  while (end < value.length && value.charCodeAt(end) <= 0x7e && !/[\s<>"'`]/.test(value[end])) end++;
  const url = trimBareUrl(value.slice(start, end));
  return safeHttpUrl(url) ? url : '';
}

function appendPlain(nodes: MarkdownInline[], text: string): void {
  if (!text) return;
  const last = nodes[nodes.length - 1];
  if (last && last.kind === 'text') {
    last.text += text;
    last.source += text;
  } else nodes.push(new MarkdownInline('text', text, '', [], text));
}

/** A Han, kana, Hangul or bopomofo letter; CJK punctuation is not one. */
function cjkLetter(ch: string | undefined): boolean {
  const code = ch === undefined ? 0 : ch.codePointAt(0) ?? 0;
  if (code === 0x30fb || code === 0x30fc) return false;
  return (code >= 0x1100 && code <= 0x11ff) || (code >= 0x3040 && code <= 0x30ff) || (code >= 0x3100 && code <= 0x318f) ||
    (code >= 0x31f0 && code <= 0x31ff) || (code >= 0x3400 && code <= 0x4dbf) || (code >= 0x4e00 && code <= 0x9fff) ||
    (code >= 0xac00 && code <= 0xd7af) || (code >= 0xf900 && code <= 0xfaff) || (code >= 0xff66 && code <= 0xff9f) ||
    (code >= 0x20000 && code <= 0x3ffff);
}

/** Mark inline code that meets a CJK letter directly, across emphasis and link edges (docs/design/DESIGN_SYSTEM.md 3.11). */
function markCodeGaps(nodes: MarkdownInline[]): MarkdownInline[] {
  const leaves: MarkdownInline[] = [];
  const walk = (parts: MarkdownInline[]): void => {
    for (const node of parts) {
      if (node.kind === 'bold' || node.kind === 'italic' || node.kind === 'strikethrough' || node.kind === 'link') walk(node.children);
      else leaves.push(node);
    }
  };
  walk(nodes);
  const words = (node: MarkdownInline | undefined): string[] => !node || node.kind === 'code' ? [] :
    Array.from(node.kind === 'text' ? node.text : markdownInlineText(node.children));
  leaves.forEach((node: MarkdownInline, index: number) => {
    if (node.kind !== 'code' && node.kind !== 'file') return;
    const before = words(leaves[index - 1]), after = words(leaves[index + 1]);
    node.gapBefore = cjkLetter(before[before.length - 1]);
    node.gapAfter = cjkLetter(after[0]);
  });
  return nodes;
}

function hydrateInlineKind(raw: Object | undefined): MarkdownInlineKind {
  const kind = typeof raw === 'string' ? raw : '';
  if (kind === 'bold' || kind === 'italic' || kind === 'strikethrough' || kind === 'code' ||
    kind === 'link' || kind === 'file' || kind === 'image' || kind === 'math') {
    return kind;
  }
  return 'text';
}

function hydrateBlockKind(raw: Object | undefined): MarkdownBlockKind {
  const kind = typeof raw === 'string' ? raw : '';
  if (kind === 'heading' || kind === 'code' || kind === 'rule' || kind === 'quote' ||
    kind === 'list' || kind === 'list-item' || kind === 'table' || kind === 'raw') {
    return kind;
  }
  return 'paragraph';
}

function hydrateInlines(raw: Object | undefined): MarkdownInline[] {
  if (!Array.isArray(raw)) return [];
  const list = raw as Object[];
  const out: MarkdownInline[] = [];
  for (let i = 0; i < list.length; i++) {
    const entry = list[i];
    if (!entry || typeof entry !== 'object') continue;
    const obj = entry as Record<string, Object>;
    const node = new MarkdownInline(
      hydrateInlineKind(obj['kind']),
      typeof obj['text'] === 'string' ? obj['text'] as string : '',
      typeof obj['url'] === 'string' ? obj['url'] as string : '',
      hydrateInlines(obj['children']),
      typeof obj['source'] === 'string' ? obj['source'] as string : ''
    );
    node.gapBefore = obj['gapBefore'] === true;
    node.gapAfter = obj['gapAfter'] === true;
    out.push(node);
  }
  return out;
}

function hydrateTableRow(entry: Object | undefined): MarkdownTableRow {
  const row = new MarkdownTableRow();
  if (!entry || typeof entry !== 'object') return row;
  const obj = entry as Record<string, Object>;
  row.header = obj['header'] === true;
  if (Array.isArray(obj['cells'])) {
    const rawCells = obj['cells'] as Object[];
    for (let i = 0; i < rawCells.length; i++) {
      row.cells.push(hydrateInlines(rawCells[i]));
    }
  }
  if (Array.isArray(obj['cellSlotIds'])) {
    const rawSlots = obj['cellSlotIds'] as Object[];
    for (let i = 0; i < rawSlots.length; i++) {
      row.cellSlotIds.push(typeof rawSlots[i] === 'string' ? rawSlots[i] as string : '');
    }
  }
  return row;
}

function hydrateBlocks(raw: Object | undefined): MarkdownBlock[] {
  if (!Array.isArray(raw)) return [];
  const list = raw as Object[];
  const out: MarkdownBlock[] = [];
  for (let i = 0; i < list.length; i++) {
    const entry = list[i];
    if (!entry || typeof entry !== 'object') continue;
    const obj = entry as Record<string, Object>;
    const block = new MarkdownBlock(
      hydrateBlockKind(obj['kind']),
      typeof obj['source'] === 'string' ? obj['source'] as string : ''
    );
    if (typeof obj['slotId'] === 'string') block.slotId = obj['slotId'] as string;
    if (typeof obj['text'] === 'string') block.text = obj['text'] as string;
    if (typeof obj['language'] === 'string') block.language = obj['language'] as string;
    if (typeof obj['marker'] === 'string') block.marker = obj['marker'] as string;
    block.ordered = obj['ordered'] === true;
    if (typeof obj['level'] === 'number') block.level = obj['level'] as number;
    if (Array.isArray(obj['alignments'])) {
      const rawAlign = obj['alignments'] as Object[];
      for (let j = 0; j < rawAlign.length; j++) {
        block.alignments.push(typeof rawAlign[j] === 'string' ? rawAlign[j] as string : 'start');
      }
    }
    block.children = hydrateBlocks(obj['children']);
    block.items = hydrateBlocks(obj['items']);
    if (Array.isArray(obj['rows'])) {
      const rawRows = obj['rows'] as Object[];
      for (let j = 0; j < rawRows.length; j++) {
        block.rows.push(hydrateTableRow(rawRows[j]));
      }
    }
    block.inlines = hydrateInlines(obj['inlines']);
    out.push(block);
  }
  return out;
}

/** A block's inline nodes, with the room inline code keeps beside CJK letters marked. */
export function parseInlines(value: string): MarkdownInline[] {
  if (!value) return [];
  const hook = markdownCoreHooks.projectMarkdown;
  if (hook) {
    try {
      const parsed = JSON.parse(hook(JSON.stringify({ text: value, inline_only: true }))) as Record<string, Object>;
      if (parsed && typeof parsed === 'object') {
        return hydrateInlines(parsed['inlines']);
      }
    } catch (_) {}
  }
  return markCodeGaps(parseInlineMarkdown(value));
}

export function parseInlineMarkdown(value: string): MarkdownInline[] {
  const nodes: MarkdownInline[] = [];
  let plain = '';
  const flush = (): void => { appendPlain(nodes, plain); plain = ''; };
  for (let index = 0; index < value.length;) {
    if (value[index] === '\\' && index + 1 < value.length && /[\\`*_[\]{}()#+.!<>|~-]/.test(value[index + 1])) {
      plain += value[index + 1];
      index += 2;
      continue;
    }
    if (value[index] === '`') {
      const run = delimiterRun(value, index, '`');
      const close = findCodeEnd(value, index, run);
      if (close >= 0) {
        flush();
        const end = close + run;
        const source = value.slice(index, end);
        nodes.push(new MarkdownInline('code', normalizeInlineCode(value.slice(index + run, close)), '', [], source));
        index = end;
        continue;
      }
      plain += value.slice(index, index + run);
      index += run;
      continue;
    }
    const imagePrefix = value[index] === '!' && value[index + 1] === '[';
    const linkStart = imagePrefix ? index + 1 : index;
    if (value[linkStart] === '[') {
      const candidate = linkCandidate(value, linkStart);
      if (candidate) {
        const source = imagePrefix ? value.slice(index, candidate.end) : candidate.source;
        flush();
        const mathTex = imagePrefix ? decodePersonaMathUri(candidate.url) : undefined;
        if (mathTex !== undefined) nodes.push(new MarkdownInline('math', mathTex, candidate.url, parseInlineMarkdown(candidate.label), source));
        else if (imagePrefix && localImageDestination(candidate.url)) nodes.push(new MarkdownInline('image', '', candidate.url, parseInlineMarkdown(candidate.label), source));
        else if (imagePrefix && safeHttpUrl(candidate.url)) nodes.push(new MarkdownInline('image', '', candidate.url, parseInlineMarkdown(candidate.label), source));
        else if (!imagePrefix && (safeHttpUrl(candidate.url) || parseMarkdownEntityRoute(candidate.url))) nodes.push(new MarkdownInline('link', '', candidate.url, parseInlineMarkdown(candidate.label), source));
        else if (!imagePrefix && (markdownFilePath(candidate.url) || localImageDestination(candidate.url))) nodes.push(new MarkdownInline('file', '', candidate.url, parseInlineMarkdown(candidate.label), source));
        else appendPlain(nodes, source);
        index = candidate.end;
        continue;
      }
    }
    if (value[index] === '<') {
      const inertHtml = /^<(script|style|iframe|object|embed)\b[^>]*>[\s\S]*?<\/\1\s*>/i.exec(value.slice(index));
      if (inertHtml) {
        plain += inertHtml[0];
        index += inertHtml[0].length;
        continue;
      }
      const close = value.indexOf('>', index + 1);
      if (close > index) {
        const url = value.slice(index + 1, close);
        if (safeHttpUrl(url)) {
          flush();
          nodes.push(new MarkdownInline('link', '', url, [new MarkdownInline('text', url, '', [], url)], value.slice(index, close + 1)));
          index = close + 1;
          continue;
        }
      }
    }
    const bareUrl = bareUrlAt(value, index);
    if (bareUrl) {
      flush();
      nodes.push(new MarkdownInline('link', '', bareUrl, [new MarkdownInline('text', bareUrl, '', [], bareUrl)], bareUrl));
      index += bareUrl.length;
      continue;
    }
    let delimiter = '';
    let kind: MarkdownInlineKind = 'italic';
    if (value.startsWith('**', index) || value.startsWith('__', index)) {
      delimiter = value.slice(index, index + 2); kind = 'bold';
    } else if ((value[index] === '*' || value[index] === '_') && value[index + 1] !== value[index]) {
      delimiter = value[index]; kind = 'italic';
    }
    if (delimiter && !escapedAt(value, index)) {
      const next = value[index + delimiter.length] || '';
      const before = value[index - 1] || '';
      const underscoreInWord = delimiter === '_' && isWordCharacter(before) && isWordCharacter(next);
      const close = next.trim().length > 0 && !underscoreInWord ? emphasisClose(value, index, delimiter) : -1;
      if (close > index + delimiter.length) {
        flush();
        const end = close + delimiter.length;
        const source = value.slice(index, end);
        nodes.push(new MarkdownInline(kind, '', '', parseInlineMarkdown(value.slice(index + delimiter.length, close)), source));
        index = end;
        continue;
      }
      plain += delimiter;
      index += delimiter.length;
      continue;
    }
    plain += value[index];
    index++;
  }
  flush();
  return nodes;
}

class MarkdownParser {
  private lines: string[] = [];
  private index: number = 0;
  private readonly extractSlots: boolean;

  constructor(source: string, extractSlots: boolean = false) {
    this.lines = source.split('\n');
    this.extractSlots = extractSlots;
  }

  parse(depth: number = 0): MarkdownBlock[] {
    if (depth > 24) {
      const source = this.lines.join('\n');
      return source ? [new MarkdownBlock('raw', source)] : [];
    }
    const blocks: MarkdownBlock[] = [];
    while (this.index < this.lines.length) {
      const line = this.lines[this.index];
      if (!line.trim()) { this.index++; continue; }
      const fence = fenceMarker(line);
      if (fence) { blocks.push(this.readFence(fence)); continue; }
      const heading = headingMatch(line);
      if (heading) {
        const block = new MarkdownBlock('heading', line);
        block.level = heading[2].length;
        const rawHeading = headingBody(heading[3]);
        const slotted = this.extractSlots ? extractSlotMarker(rawHeading) : { clean: rawHeading, slotId: '' };
        block.slotId = slotted.slotId;
        block.inlines = parseInlines(slotted.clean);
        blocks.push(block); this.index++; continue;
      }
      if (isRule(line)) { blocks.push(new MarkdownBlock('rule', line)); this.index++; continue; }
      if (quotePrefix(line)) { blocks.push(this.readQuote(depth)); continue; }
      const table = this.readTable();
      if (table) { blocks.push(table); continue; }
      if (listMarker(line)) { blocks.push(this.readList(depth)); continue; }
      blocks.push(this.readParagraph());
    }
    return blocks;
  }

  private readFence(fence: FenceMarker): MarkdownBlock {
    const start = this.index;
    let close = start + 1;
    while (close < this.lines.length && !isFenceClose(this.lines[close], fence)) close++;
    if (close >= this.lines.length) {
      this.index = this.lines.length;
      const source = this.lines.slice(start).join('\n');
      const raw = new MarkdownBlock('raw', source); raw.text = source; return raw;
    }
    const source = this.lines.slice(start, close + 1).join('\n');
    const block = new MarkdownBlock('code', source);
    block.language = fence.language;
    const codeLines = this.lines.slice(start + 1, close);
    block.text = codeLines.length > 0 ? codeLines.join('\n') + '\n' : '';
    this.index = close + 1;
    return block;
  }

  private readQuote(depth: number): MarkdownBlock {
    const start = this.index;
    const quoted: string[] = [];
    while (this.index < this.lines.length) {
      const prefix = quotePrefix(this.lines[this.index]);
      if (!prefix) break;
      quoted.push(this.lines[this.index].slice(prefix[0].length));
      this.index++;
    }
    const block = new MarkdownBlock('quote', this.lines.slice(start, this.index).join('\n'));
    block.children = new MarkdownParser(quoted.join('\n'), this.extractSlots).parse(depth + 1);
    return block;
  }

  private readList(depth: number): MarkdownBlock {
    const start = this.index;
    const first = listMarker(this.lines[this.index]);
    const block = new MarkdownBlock('list');
    if (!first) return block;
    block.ordered = first.ordered;
    while (this.index < this.lines.length) {
      const marker = listMarker(this.lines[this.index]);
      if (!marker || marker.indent !== first.indent || marker.ordered !== first.ordered) break;
      const itemStart = this.index;
      const itemLines: string[] = [marker.content];
      const item = new MarkdownBlock('list-item');
      item.marker = marker.ordered ? marker.marker : '•';
      this.index++;
      while (this.index < this.lines.length) {
        const nextLine = this.lines[this.index];
        const nextMarker = listMarker(nextLine);
        if (nextMarker && nextMarker.indent === first.indent) break;
        if (!nextLine.trim()) {
          const following = this.index + 1 < this.lines.length ? listMarker(this.lines[this.index + 1]) : undefined;
          if (following && following.indent === first.indent && following.ordered === first.ordered) break;
          if (this.index + 1 < this.lines.length && leadingSpaces(this.lines[this.index + 1]) >= marker.contentIndent) {
            itemLines.push(''); this.index++; continue;
          }
          break;
        }
        const indent = leadingSpaces(nextLine);
        if (indent < marker.contentIndent) break;
        itemLines.push(nextLine.slice(marker.contentIndent));
        this.index++;
      }
      item.source = this.lines.slice(itemStart, this.index).join('\n');
      item.children = new MarkdownParser(itemLines.join('\n'), this.extractSlots).parse(depth + 1);
      block.items.push(item);
    }
    block.source = this.lines.slice(start, this.index).join('\n');
    return block;
  }

  private readTable(): MarkdownBlock | undefined {
    const start = this.index;
    if (start + 1 >= this.lines.length || !hasTableSeparator(this.lines[start])) return undefined;
    const headerCells = splitTableCells(this.lines[start]);
    const alignments = tableAlignments(this.lines[start + 1], headerCells.length);
    if (!alignments) return undefined;
    const block = new MarkdownBlock('table');
    block.alignments = alignments;
    const header = new MarkdownTableRow();
    header.header = true;
    for (let i = 0; i < headerCells.length; i++) {
      const rawCell = headerCells[i];
      const slotted = this.extractSlots ? extractSlotMarker(rawCell) : { clean: rawCell, slotId: '' };
      header.cellSlotIds.push(slotted.slotId);
      header.cells.push(parseInlines(slotted.clean));
    }
    block.rows.push(header);
    this.index += 2;
    while (this.index < this.lines.length && this.lines[this.index].trim() &&
      !this.isNonTableBlockStart(this.lines[this.index]) && hasTableSeparator(this.lines[this.index])) {
      const cells = splitTableCells(this.lines[this.index]);
      const row = new MarkdownTableRow();
      for (let i = 0; i < headerCells.length; i++) {
        const rawCell = cells[i] || '';
        const slotted = this.extractSlots ? extractSlotMarker(rawCell) : { clean: rawCell, slotId: '' };
        row.cellSlotIds.push(slotted.slotId);
        row.cells.push(parseInlines(slotted.clean));
      }
      block.rows.push(row);
      this.index++;
    }
    block.source = this.lines.slice(start, this.index).join('\n');
    return block;
  }

  private readParagraph(): MarkdownBlock {
    const start = this.index;
    this.index++;
    while (this.index < this.lines.length && this.lines[this.index].trim() && !this.isBlockStart(this.index)) this.index++;
    const source = this.lines.slice(start, this.index).join('\n');
    const block = new MarkdownBlock('paragraph', source);
    const slotted = this.extractSlots ? extractSlotMarker(source) : { clean: source, slotId: '' };
    block.slotId = slotted.slotId;
    block.inlines = parseInlines(slotted.clean);
    return block;
  }

  private isNonTableBlockStart(line: string): boolean {
    return !!fenceMarker(line) || !!headingMatch(line) || isRule(line) || !!quotePrefix(line) || !!listMarker(line);
  }

  private isBlockStart(index: number): boolean {
    const line = this.lines[index];
    return this.isNonTableBlockStart(line) ||
      (index + 1 < this.lines.length && hasTableSeparator(line) && !!tableAlignments(this.lines[index + 1], splitTableCells(line).length));
  }
}

function leadingSpaces(value: string): number {
  const match = /^ */.exec(value);
  return match ? match[0].length : 0;
}

export function parseMarkdown(source: string, extractSlots: boolean = false): MarkdownBlock[] {
  if (!source) return [];
  const hook = markdownCoreHooks.projectMarkdown;
  if (hook) {
    try {
      const parsed = JSON.parse(hook(JSON.stringify({ text: source, extract_slots: extractSlots }))) as Record<string, Object>;
      if (parsed && typeof parsed === 'object') {
        return hydrateBlocks(parsed['blocks']);
      }
    } catch (_) {}
  }
  return new MarkdownParser(source.replace(/\r\n?/g, '\n'), extractSlots).parse();
}

export function markdownInlineText(nodes: MarkdownInline[]): string {
  let result = '';
  for (const node of nodes) {
    if (node.kind === 'text' || node.kind === 'code' || node.kind === 'math') result += node.text;
    else if (node.kind === 'image' && safeHttpUrl(node.url)) result += node.source;
    else result += markdownInlineText(node.children);
  }
  return result;
}

/** Allocate one set of column widths for the whole table. Short values leave space for prose. */
export function markdownTableWidths(measured: readonly number[], viewport: number, fontScale: number): number[] {
  if (!measured.length) return [];
  const scale = Math.max(1, fontScale);
  const ideal = measured.map(width => Math.max(52 * scale, Math.min(310 * scale, width + 18)));
  const wide = measured.length >= 4;
  const minimum = ideal.map(width => Math.min(width, wide
    ? Math.max(96 * scale, Math.min(148 * scale, width * 0.85))
    : Math.max(66 * scale, Math.min(128 * scale, width * 0.62))));
  const total = (widths: number[]): number => widths.reduce((a, b) => a + b, 0);
  const floor = total(minimum), preferred = total(ideal);
  if (viewport <= floor) return minimum;
  if (viewport >= preferred) return ideal.map(width => width * viewport / preferred);
  const fraction = (viewport - floor) / (preferred - floor);
  return minimum.map((width, index) => width + (ideal[index] - width) * fraction);
}

export function markdownVisibleText(blocks: MarkdownBlock[]): string {
  const pieces: string[] = [];
  for (const block of blocks) {
    if (block.kind === 'paragraph' || block.kind === 'heading') pieces.push(markdownInlineText(block.inlines));
    else if (block.kind === 'code' || block.kind === 'raw') pieces.push(block.text);
    else if (block.kind === 'quote') pieces.push(markdownVisibleText(block.children));
    else if (block.kind === 'list') {
      for (const item of block.items) pieces.push(markdownVisibleText(item.children));
    } else if (block.kind === 'table') {
      for (const row of block.rows) pieces.push(row.cells.map((cell: MarkdownInline[]) => markdownInlineText(cell)).join('\t'));
    }
  }
  return pieces.join('\n');
}

/**
 * A reading view owns this small cache; immutable syntax trees survive leaving and reentering the viewport.
 * `trimToBudget()` performs a one-shot snapshot trim; subsequent admissions enforce the 32-entry / 128 KiB hard cap.
 */
export class ConversationMarkdownCache {
  private documents = new Map<string, MarkdownBlock[]>();
  private characters = 0;
  parse(source: string, extractSlots: boolean = false): MarkdownBlock[] {
    const cacheKey = extractSlots ? '\x01' + source : source;
    const hit = this.documents.get(cacheKey);
    if (hit) {
      this.documents.delete(cacheKey); this.documents.set(cacheKey, hit);
      return hit;
    }
    const blocks = parseMarkdown(source, extractSlots);
    if (!source || cacheKey.length > 128 * 1024) return blocks;
    while (this.documents.size > 0 && (this.documents.size >= 32 || this.characters + cacheKey.length > 128 * 1024)) {
      const oldest = this.documents.keys().next();
      if (oldest.done) break;
      const first = oldest.value as string;
      this.documents.delete(first); this.characters = Math.max(0, this.characters - first.length);
    }
    this.documents.set(cacheKey, blocks); this.characters += cacheKey.length;
    return blocks;
  }
  trimToBudget(maxEntries: number, maxCharacters: number): number {
    const entriesCap = Number.isFinite(maxEntries) ? Math.max(0, Math.floor(maxEntries)) : 0;
    const charsCap = Number.isFinite(maxCharacters) ? Math.max(0, Math.floor(maxCharacters)) : 0;
    if (entriesCap === 0 || charsCap === 0) {
      const cleared = this.documents.size;
      this.documents.clear();
      this.characters = 0;
      return cleared;
    }
    let evicted = 0;
    while (this.documents.size > 0 && (this.documents.size > entriesCap || this.characters > charsCap)) {
      const oldest = this.documents.keys().next();
      if (oldest.done) break;
      const first = oldest.value as string;
      this.documents.delete(first);
      this.characters = Math.max(0, this.characters - first.length);
      evicted++;
    }
    if (this.documents.size === 0) this.characters = 0;
    return evicted;
  }
  clear(): number {
    return this.trimToBudget(0, 0);
  }
  entryCount(): number {
    return this.documents.size;
  }
  characterCount(): number {
    return this.characters;
  }
}

/** The selectable words of a lifted chat message. A table copies as its original Markdown. */
export function liftedMessageWords(source: string, plain: boolean): string {
  if (plain) return source;
  function words(block: MarkdownBlock): string {
    if (block.kind === 'table') return block.source;
    if (block.kind === 'list') return block.items.map((item: MarkdownBlock) =>
      (block.ordered ? item.marker : '•') + ' ' + item.children.map(words).join('\n')).join('\n');
    if (block.kind === 'quote') return block.children.map(words).join('\n');
    return markdownVisibleText([block]);
  }
  return parseMarkdown(source).map(words).filter((text: string) => text.length > 0).join('\n\n');
}

const FILE_LINE_SUFFIX_RE = /(?::[1-9]\d*(?::[1-9]\d*)?(?:-[1-9]\d*(?::[1-9]\d*)?)?|#L[1-9]\d*(?:-L?[1-9]\d*)?)$/;

export interface SplitFilePathSuffix {
  readonly path: string;
  readonly suffix: string;
}

/** Separates a file path from a trailing `:line`, `:line:col`, `:line-line`, or `#L12-L20` fragment. */
export function splitFilePathSuffix(raw: string): SplitFilePathSuffix {
  const trimmed = (raw || '').trim();
  const match = FILE_LINE_SUFFIX_RE.exec(trimmed);
  if (!match) return { path: trimmed, suffix: '' };
  return {
    path: trimmed.slice(0, match.index),
    suffix: match[0]
  };
}

/**
 * Minimal parent-folder disambiguation across distinct paths (`3b460126e5`, `PathLinks.tsx` `pathNames`).
 * Keeps filename by default and walks upward across `/` or `\` directory boundaries only on collisions.
 */
export function shortenFilePathLabels(paths: readonly string[]): Map<string, string> {
  const unique: string[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < paths.length; i++) {
    const p = paths[i];
    if (!p || seen.has(p)) continue;
    seen.add(p);
    unique.push(p);
  }
  const normalizedPairs: [string, string][] = unique.map((p: string): [string, string] => [p, p.replace(/\\/g, '/')]);
  const result = new Map<string, string>();
  for (let i = 0; i < normalizedPairs.length; i++) {
    const path = normalizedPairs[i][0];
    const normalized = normalizedPairs[i][1];
    let at = normalized.lastIndexOf('/') + 1;
    while (at > 0) {
      const candidateSuffix = normalized.slice(at);
      const collides = normalizedPairs.some((pair: [string, string]): boolean => {
        const other = pair[0];
        const otherNorm = pair[1];
        return other !== path && ('/' + otherNorm).endsWith('/' + candidateSuffix);
      });
      if (!collides) break;
      at = at > 1 ? normalized.lastIndexOf('/', at - 2) + 1 : 0;
    }
    result.set(path, path.slice(at));
  }
  return result;
}

/**
 * Returns true when a Markdown link's visible label is path-shaped for `destination` (autolinked path,
 * path with `:line` / `#L` suffix, etc.), preserving authored prose labels verbatim.
 */
export function isPathShapedLinkLabel(label: string, destination: string): boolean {
  const trimmedLabel = (label || '').trim();
  const destPath = markdownFilePath((destination || '').trim());
  if (!trimmedLabel || !destPath) return false;
  const splitLabel = splitFilePathSuffix(trimmedLabel);
  const labelPath = markdownFilePath(splitLabel.path);
  if (!labelPath) return false;
  const labelNorm = labelPath.replace(/\\/g, '/').replace(/^\.\//, '');
  const destNorm = destPath.replace(/\\/g, '/').replace(/^\.\//, '');
  if (labelNorm === destNorm) return true;
  const labelBase = labelNorm.slice(labelNorm.lastIndexOf('/') + 1);
  const destBase = destNorm.slice(destNorm.lastIndexOf('/') + 1);
  if (!labelBase || labelBase !== destBase) return false;
  return destNorm.endsWith('/' + labelNorm) || labelNorm.endsWith('/' + destNorm);
}

/** Collects resolved workspace paths of all verified inline file links across parsed blocks. */
export function collectMessageShortFileLabels(
  blocks: readonly MarkdownBlock[],
  workspaceRoot: string,
  streaming: boolean = false
): Map<string, string> {
  if (streaming || !workspaceRoot) return new Map<string, string>();
  const resolvedPaths: string[] = [];

  const scanInlines = (nodes: readonly MarkdownInline[]): void => {
    for (let i = 0; i < nodes.length; i++) {
      const node = nodes[i];
      if (node.kind === 'file') {
        const resolved = chatFilePath(node.url, workspaceRoot);
        if (resolved && isPathShapedLinkLabel(markdownInlineText(node.children), node.url)) {
          resolvedPaths.push(resolved);
        }
      } else if (node.children && node.children.length > 0) {
        scanInlines(node.children);
      }
    }
  };

  const scanBlock = (block: MarkdownBlock): void => {
    if (block.inlines && block.inlines.length > 0) scanInlines(block.inlines);
    if (block.children && block.children.length > 0) {
      for (let i = 0; i < block.children.length; i++) scanBlock(block.children[i]);
    }
    if (block.items && block.items.length > 0) {
      for (let i = 0; i < block.items.length; i++) scanBlock(block.items[i]);
    }
    if (block.rows && block.rows.length > 0) {
      for (let i = 0; i < block.rows.length; i++) {
        const cells = block.rows[i].cells;
        for (let c = 0; c < cells.length; c++) scanInlines(cells[c]);
      }
    }
  };

  for (let i = 0; i < blocks.length; i++) scanBlock(blocks[i]);
  return shortenFilePathLabels(resolvedPaths);
}

/**
 * Computes the display text for a verified inline `'file'` node (`3b460126e5`).
 * Streaming replies, unverified destinations, and custom authored labels keep their original text.
 */
export function shortenedFileLinkLabel(
  node: MarkdownInline,
  shortMap: ReadonlyMap<string, string>,
  workspaceRoot: string,
  streaming: boolean = false
): string {
  const rawLabel = markdownInlineText(node.children);
  if (streaming || !workspaceRoot) return rawLabel;
  const resolved = chatFilePath(node.url, workspaceRoot);
  if (!resolved) return rawLabel;
  const trimmed = rawLabel.trim();
  if (!isPathShapedLinkLabel(trimmed, node.url)) return rawLabel;
  const shortened = shortMap.get(resolved);
  if (!shortened) return rawLabel;
  const suffix = splitFilePathSuffix(trimmed).suffix || splitFilePathSuffix(node.url).suffix;
  return shortened + suffix;
}

/** Host (plus non-default port) for http/https links, else raw destination (#24195). */
export function outwardPlace(href: string | undefined): string {
  if (!href) return '';
  const raw = href.trim();
  if (!raw) return '';
  const match = /^(https?):\/\/([^/?#]+)/i.exec(raw);
  if (!match) return raw;
  const authority = match[2];
  const atIdx = authority.lastIndexOf('@');
  return atIdx >= 0 ? authority.slice(atIdx + 1) : authority;
}

/** Returns ` (host)` suffix for outward Markdown links unless visible label already names it. */
export function outwardLinkHostSuffix(label: string, href: string | undefined): string {
  if (!href) return '';
  const place = outwardPlace(href);
  if (!place) return '';
  const cleanLabel = (label || '').trim();
  if (cleanLabel === href.trim() || cleanLabel === place) return '';
  return ` (${place})`;
}

/** Label for an outward Markdown image that must never be fetched automatically (#24195). */
export function outwardImageLabel(baseText: string, alt: string, href: string | undefined): string {
  const host = outwardPlace(href);
  const head = baseText.replace('{host}', host);
  const cleanAlt = (alt || '').trim();
  return cleanAlt ? `${head} · ${cleanAlt}` : head;
}

const ASSISTANT_FILE_TAG_RE = /<persona-file\b([^>]*?)\/?>(?:\s*<\/persona-file>)?/gi;
const ASSISTANT_FILE_PATH_ATTR_RE = /\bpath\s*=\s*(?:"([^"]*)"|'([^']*)')/i;
const ASSISTANT_REPLY_PATH_RE = new RegExp(
  '(?:^|[\\s`\'\"(（「:：])((?:~/|/(?!/))[^\\s`\'"()（）<>「」，。；！？]*\\.(?:png|jpe?g|webp|gif|bmp|heic|heif|avif|mp4|m4v|mov|webm|mkv|mp3|m4a|aac|wav|flac|ogg|opus|pdf|docx|doc|pptx|ppt|xlsx|xls|rtf|csv|ipynb|html|zip|key|pages|numbers))(?=$|[\\s`\'\")）」，。；！？.,:;!?])',
  'gim'
);

const MAX_EXTRACTED_REPLY_FILES: number = 16;

/**
 * Extracts `<persona-file path="...">` tags and media/document/picture paths named in assistant replies (#25585, #25672),
 * preserving order and deduplicating up to 16 paths so up to 8 pictures show as thumbnails and other files fold cleanly.
 */
export function extractAssistantReplyFiles(text: string): string[] {
  if (!text) return [];
  const out: string[] = [];
  const add = (candidate: string): void => {
    const clean = candidate.trim();
    if (!clean || clean.startsWith('//') || clean.split('/').includes('..')) return;
    if (!out.includes(clean) && out.length < MAX_EXTRACTED_REPLY_FILES) out.push(clean);
  };
  if (text.includes('<persona-file')) {
    ASSISTANT_FILE_TAG_RE.lastIndex = 0;
    let m: RegExpExecArray | null = ASSISTANT_FILE_TAG_RE.exec(text);
    while (m !== null) {
      const pa = ASSISTANT_FILE_PATH_ATTR_RE.exec(m[1] || '');
      if (pa) add(pa[1] !== undefined ? pa[1] : (pa[2] || ''));
      m = ASSISTANT_FILE_TAG_RE.exec(text);
    }
  }
  ASSISTANT_REPLY_PATH_RE.lastIndex = 0;
  let pm: RegExpExecArray | null = ASSISTANT_REPLY_PATH_RE.exec(text);
  while (pm !== null) {
    add(pm[1] || '');
    if (out.length >= MAX_EXTRACTED_REPLY_FILES) break;
    pm = ASSISTANT_REPLY_PATH_RE.exec(text);
  }
  return out;
}
