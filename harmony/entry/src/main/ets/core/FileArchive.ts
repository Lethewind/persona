// Pure archive format detection, capability/fallback gating, tree building, and error mapping
// for Wave 37A (file-archive-preview). Zero ArkUI or @kit.* imports.

export const FILE_ARCHIVE_FEATURE: string = 'file_archive';
export const ARCHIVE_MAX_ENTRIES: number = 10000;
export const ARCHIVE_MAX_ENTRY_BYTES: number = 50 * 1024 * 1024;
export const ARCHIVE_ENTRY_DOWNLOAD_MAX: number = 32 * 1024 * 1024;
export const ARCHIVE_TEXT_PREVIEW_MAX: number = 4 << 20;
export const ARCHIVE_FILTER_THRESHOLD: number = 15;

export type ArchiveOperationMode = 'list' | 'entry';

export interface ArchiveEntry {
  path: string;
  name: string;
  dir: boolean;
  size: number;
  sizeKnown: boolean;
  mtime: string;
  mode: string;
  symlink: boolean;
  linkTarget: string;
  encrypted: boolean;
  mime: string;
}

export interface ArchiveListing {
  path: string;
  name: string;
  format: string;
  size: number;
  revision: string;
  entries: ArchiveEntry[];
  totalEntries: number;
  unsafeEntries: number;
  maxEntryBytes: number;
}

export interface ArchiveTreeNode {
  path: string;
  name: string;
  dir: boolean;
  entry: ArchiveEntry;
  children: ArchiveTreeNode[];
  childCount: number;
}

export interface ArchiveFlatRow {
  node: ArchiveTreeNode;
  depth: number;
  expanded: boolean;
  isFiltering: boolean;
}

export interface ArchiveTreeCounts {
  files: number;
  folders: number;
  encrypted: number;
  symlinks: number;
  totalNodes: number;
}

export type ArchiveEntryBlockReason = 'directory' | 'symlink' | 'encrypted' | 'too_large' | '';

export type ArchiveEntryRenderKind = 'image' | 'audio' | 'table' | 'notebook' | 'html' | 'pdf' | 'rich_binary' | 'text_or_binary';

export interface ArchiveTextDecodeResult {
  ok: boolean;
  text: string;
  tooLarge: boolean;
  binary: boolean;
}

export type ArchiveErrorKind =
  | 'node_outdated'
  | 'unsupported'
  | 'encrypted'
  | 'encrypted_entry'
  | 'corrupt'
  | 'too_large'
  | 'symlink'
  | 'invalid_entry'
  | 'missing'
  | 'entry_missing'
  | 'changed'
  | 'generic'
  | 'generic_entry';

export interface ArchiveMappedError {
  fallbackToDownload: boolean;
  kind: ArchiveErrorKind;
  titleKey: string;
  detailKey: string;
  retryable: boolean;
}

export interface ArchiveErrorDetails {
  status: number;
  code: string;
}

export interface DemoArchiveEntryPayload {
  data: ArrayBuffer;
  contentType: string;
  name: string;
}

interface ArchiveFormatRule {
  suffix: string;
  format: string;
}

const ARCHIVE_SUFFIX_RULES: ArchiveFormatRule[] = [
  { suffix: '.tar.gz', format: 'tar.gz' },
  { suffix: '.tar.bz2', format: 'tar.bz2' },
  { suffix: '.tar.xz', format: 'tar.xz' },
  { suffix: '.tar.zst', format: 'tar.zst' },
  { suffix: '.zip', format: 'zip' },
  { suffix: '.tar', format: 'tar' },
  { suffix: '.tgz', format: 'tar.gz' },
  { suffix: '.tbz2', format: 'tar.bz2' },
  { suffix: '.tbz', format: 'tar.bz2' },
  { suffix: '.txz', format: 'tar.xz' },
  { suffix: '.tzst', format: 'tar.zst' },
  { suffix: '.7z', format: '7z' },
  { suffix: '.rar', format: 'rar' },
  { suffix: '.gz', format: 'gz' },
  { suffix: '.bz2', format: 'bz2' },
  { suffix: '.xz', format: 'xz' },
  { suffix: '.zst', format: 'zst' }
];

// Office Open XML, OpenDocument, and Apple iWork ZIP-packaged documents open in document viewers instead of archive trees.
const EXCLUDED_ZIP_CONTAINER_SUFFIXES: string[] = [
  '.docx',
  '.docm',
  '.dotx',
  '.pptx',
  '.pptm',
  '.ppsx',
  '.potx',
  '.xlsx',
  '.xlsm',
  '.xlsb',
  '.odt',
  '.ods',
  '.odp',
  '.pages',
  '.numbers',
  '.key'
];

export function archiveBaseName(pathOrName: string): string {
  const trimmed = pathOrName.trim();
  if (!trimmed) return '';
  const parts = trimmed.split(/[\\/]/);
  return parts[parts.length - 1] || '';
}

export function detectArchiveFormat(pathOrName: string): string {
  const base = archiveBaseName(pathOrName).toLowerCase();
  if (!base) return '';
  for (let i = 0; i < EXCLUDED_ZIP_CONTAINER_SUFFIXES.length; i++) {
    if (base.endsWith(EXCLUDED_ZIP_CONTAINER_SUFFIXES[i])) return '';
  }
  for (let i = 0; i < ARCHIVE_SUFFIX_RULES.length; i++) {
    const rule = ARCHIVE_SUFFIX_RULES[i];
    if (base.endsWith(rule.suffix)) return rule.format;
  }
  return '';
}

export function isArchiveFile(pathOrName: string): boolean {
  return detectArchiveFormat(pathOrName) !== '';
}

export function supportsFileArchiveFeature(features: string[], isDemo: boolean = false): boolean {
  if (isDemo) return true;
  return features.includes(FILE_ARCHIVE_FEATURE);
}

export function shouldFallbackToWholeArchiveDownload(
  status: number,
  code: string,
  mode: ArchiveOperationMode = 'list'
): boolean {
  const normalized = code.trim().toLowerCase();
  if (normalized === 'node_outdated') return true;
  if (mode === 'list' && status === 404 && (!normalized || normalized === 'http_error')) {
    return true;
  }
  return false;
}

export function extractArchiveErrorDetails(error: Object | undefined | null): ArchiveErrorDetails {
  if (!error || typeof error !== 'object') {
    return { status: 0, code: '' };
  }
  const record = error as Record<string, Object>;
  const rawStatus = record['status'];
  const status = typeof rawStatus === 'number' && Number.isFinite(rawStatus) ? rawStatus : 0;
  const rawCode = record['code'];
  let code = typeof rawCode === 'string' ? rawCode.trim() : '';
  if (!code) {
    const rawMsg = record['message'];
    if (typeof rawMsg === 'string') {
      const candidate = rawMsg.trim();
      if (candidate.startsWith('archive_') || candidate === 'node_outdated' || candidate === 'not_found' ||
        candidate === 'file_changed' || candidate === 'response_too_large' || candidate === 'transfer_limit') {
        code = candidate;
      }
    }
  }
  return { status, code };
}

export function mapArchiveError(
  status: number,
  code: string,
  mode: ArchiveOperationMode = 'list'
): ArchiveMappedError {
  if (shouldFallbackToWholeArchiveDownload(status, code, mode)) {
    return {
      fallbackToDownload: true,
      kind: 'node_outdated',
      titleKey: 'archive_preview_unsupported_node_title',
      detailKey: 'archive_preview_unsupported_node_detail',
      retryable: false
    };
  }
  const normalized = code.trim().toLowerCase();
  if (normalized === 'archive_unsupported') {
    return {
      fallbackToDownload: false,
      kind: 'unsupported',
      titleKey: 'archive_preview_error_unsupported_title',
      detailKey: 'archive_preview_error_unsupported_detail',
      retryable: false
    };
  }
  if (normalized === 'archive_encrypted') {
    if (mode === 'entry') {
      return {
        fallbackToDownload: false,
        kind: 'encrypted_entry',
        titleKey: 'archive_preview_error_entry_encrypted_title',
        detailKey: 'archive_preview_error_entry_encrypted_detail',
        retryable: false
      };
    }
    return {
      fallbackToDownload: false,
      kind: 'encrypted',
      titleKey: 'archive_preview_error_encrypted_title',
      detailKey: 'archive_preview_error_encrypted_detail',
      retryable: false
    };
  }
  if (normalized === 'archive_corrupt') {
    return {
      fallbackToDownload: false,
      kind: 'corrupt',
      titleKey: 'archive_preview_error_corrupt_title',
      detailKey: 'archive_preview_error_corrupt_detail',
      retryable: false
    };
  }
  if (normalized === 'archive_too_large' || normalized === 'response_too_large' || normalized === 'transfer_limit') {
    return {
      fallbackToDownload: false,
      kind: 'too_large',
      titleKey: 'archive_preview_error_too_large_title',
      detailKey: 'archive_preview_error_too_large_detail',
      retryable: false
    };
  }
  if (normalized === 'archive_symlink') {
    return {
      fallbackToDownload: false,
      kind: 'symlink',
      titleKey: 'archive_preview_error_symlink_title',
      detailKey: 'archive_preview_error_symlink_detail',
      retryable: false
    };
  }
  if (normalized === 'archive_invalid_entry') {
    return {
      fallbackToDownload: false,
      kind: 'invalid_entry',
      titleKey: 'archive_preview_error_invalid_entry_title',
      detailKey: 'archive_preview_error_invalid_entry_detail',
      retryable: false
    };
  }
  if (normalized === 'not_found') {
    if (mode === 'entry') {
      return {
        fallbackToDownload: false,
        kind: 'entry_missing',
        titleKey: 'archive_preview_error_entry_missing_title',
        detailKey: 'archive_preview_error_entry_missing_detail',
        retryable: true
      };
    }
    return {
      fallbackToDownload: false,
      kind: 'missing',
      titleKey: 'archive_preview_error_missing_title',
      detailKey: 'archive_preview_error_missing_detail',
      retryable: true
    };
  }
  if (normalized === 'file_changed') {
    return {
      fallbackToDownload: false,
      kind: 'changed',
      titleKey: 'archive_preview_error_changed_title',
      detailKey: 'archive_preview_error_changed_detail',
      retryable: true
    };
  }
  if (mode === 'entry') {
    return {
      fallbackToDownload: false,
      kind: 'generic_entry',
      titleKey: 'archive_preview_error_entry_generic_title',
      detailKey: 'archive_preview_error_entry_generic_detail',
      retryable: true
    };
  }
  return {
    fallbackToDownload: false,
    kind: 'generic',
    titleKey: 'archive_preview_error_generic_title',
    detailKey: 'archive_preview_error_generic_detail',
    retryable: true
  };
}

export function buildArchiveListPath(machineId: string, path: string, cwd?: string): string {
  const queryParts: string[] = ['path=' + encodeURIComponent(path)];
  if (cwd && cwd.length > 0) queryParts.push('cwd=' + encodeURIComponent(cwd));
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/file/archive?' + queryParts.join('&');
}

export function buildArchiveEntryPath(
  machineId: string,
  path: string,
  entry: string,
  cwd?: string,
  revision?: string,
  inline: boolean = false
): string {
  const queryParts: string[] = ['path=' + encodeURIComponent(path)];
  if (cwd && cwd.length > 0) queryParts.push('cwd=' + encodeURIComponent(cwd));
  queryParts.push('entry=' + encodeURIComponent(entry));
  if (revision && revision.length > 0) queryParts.push('revision=' + encodeURIComponent(revision));
  if (inline) queryParts.push('inline=1');
  return '/api/v1/machines/' + encodeURIComponent(machineId) + '/file/archive/entry?' + queryParts.join('&');
}

function readStringField(record: Record<string, Object>, key: string, fallback: string = ''): string {
  const val = record[key];
  return typeof val === 'string' ? val : fallback;
}

function readNumberField(record: Record<string, Object>, key: string, fallback: number = 0): number {
  const val = record[key];
  return typeof val === 'number' && Number.isFinite(val) ? val : fallback;
}

function readBoolField(record: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const val = record[key];
  return typeof val === 'boolean' ? val : fallback;
}

export function normalizeArchiveEntryPath(rawPath: string): string {
  if (!rawPath || rawPath.indexOf('\u0000') >= 0) return '';
  const unixPath = rawPath.replace(/\\/g, '/');
  const rawParts = unixPath.split('/');
  const kept: string[] = [];
  for (let i = 0; i < rawParts.length; i++) {
    const seg = rawParts[i];
    if (!seg || seg === '.') continue;
    if (seg === '..') return '';
    kept.push(seg);
  }
  return kept.join('/');
}

export function parseArchiveEntry(raw: Object | undefined | null): ArchiveEntry | undefined {
  if (!raw || typeof raw !== 'object') return undefined;
  const record = raw as Record<string, Object>;
  const path = normalizeArchiveEntryPath(readStringField(record, 'path'));
  if (!path) return undefined;
  const nameFromPath = archiveBaseName(path) || path;
  const name = readStringField(record, 'name', nameFromPath) || nameFromPath;
  const linkTarget = readStringField(record, 'link_target') || readStringField(record, 'linkTarget');
  const isDir = readBoolField(record, 'is_dir', readBoolField(record, 'dir'));
  const sizeKnown = readBoolField(record, 'size_known', readBoolField(record, 'sizeKnown', true));
  return {
    path,
    name,
    dir: isDir,
    size: Math.max(0, readNumberField(record, 'size', 0)),
    sizeKnown,
    mtime: readStringField(record, 'mtime'),
    mode: readStringField(record, 'mode'),
    symlink: readBoolField(record, 'symlink'),
    linkTarget,
    encrypted: readBoolField(record, 'encrypted'),
    mime: readStringField(record, 'mime')
  };
}

export function parseArchiveListResponse(raw: Object | undefined | null): ArchiveListing {
  const record: Record<string, Object> = raw && typeof raw === 'object' ? (raw as Record<string, Object>) : {};
  const path = readStringField(record, 'path');
  const name = readStringField(record, 'name', archiveBaseName(path)) || archiveBaseName(path);
  const format = readStringField(record, 'format', detectArchiveFormat(name || path));
  const size = Math.max(0, readNumberField(record, 'size', 0));
  const revision = readStringField(record, 'revision');
  const rawEntries = record['entries'];
  const entries: ArchiveEntry[] = [];
  if (Array.isArray(rawEntries)) {
    for (let i = 0; i < rawEntries.length; i++) {
      const parsed = parseArchiveEntry(rawEntries[i] as Object);
      if (parsed) entries.push(parsed);
    }
  }
  const totalEntries = Math.max(
    entries.length,
    readNumberField(record, 'total_entries', readNumberField(record, 'totalEntries', entries.length))
  );
  const unsafeEntries = Math.max(
    0,
    readNumberField(record, 'unsafe_entries', readNumberField(record, 'unsafeEntries', 0))
  );
  const maxEntryBytes = Math.max(
    0,
    readNumberField(record, 'max_entry_bytes', readNumberField(record, 'maxEntryBytes', ARCHIVE_MAX_ENTRY_BYTES))
  ) || ARCHIVE_MAX_ENTRY_BYTES;

  return {
    path,
    name,
    format,
    size,
    revision,
    entries,
    totalEntries,
    unsafeEntries,
    maxEntryBytes
  };
}

function isAsciiDigit(code: number): boolean {
  return code >= 48 && code <= 57;
}

export function compareArchiveNames(a: string, b: string): number {
  let ia = 0;
  let ib = 0;
  while (ia < a.length && ib < b.length) {
    const ca = a.charCodeAt(ia);
    const cb = b.charCodeAt(ib);
    if (isAsciiDigit(ca) && isAsciiDigit(cb)) {
      let ja = ia;
      while (ja < a.length && isAsciiDigit(a.charCodeAt(ja))) ja++;
      let jb = ib;
      while (jb < b.length && isAsciiDigit(b.charCodeAt(jb))) jb++;
      let sa = ia;
      while (sa < ja && a.charCodeAt(sa) === 48) sa++;
      let sb = ib;
      while (sb < jb && b.charCodeAt(sb) === 48) sb++;
      const sigLenA = ja - sa;
      const sigLenB = jb - sb;
      if (sigLenA !== sigLenB) return sigLenA < sigLenB ? -1 : 1;
      for (let k = 0; k < sigLenA; k++) {
        const da = a.charCodeAt(sa + k);
        const db = b.charCodeAt(sb + k);
        if (da !== db) return da < db ? -1 : 1;
      }
      const la = ja - ia;
      const lb = jb - ib;
      if (la !== lb) return la < lb ? -1 : 1;
      ia = ja;
      ib = jb;
      continue;
    }
    const sa = a.charAt(ia).toLowerCase();
    const sb = b.charAt(ib).toLowerCase();
    if (sa !== sb) return sa < sb ? -1 : 1;
    ia++;
    ib++;
  }
  if (a.length !== b.length) return a.length < b.length ? -1 : 1;
  if (a === b) return 0;
  return a < b ? -1 : 1;
}

function compareArchiveNodes(a: ArchiveTreeNode, b: ArchiveTreeNode): number {
  if (a.dir !== b.dir) return a.dir ? -1 : 1;
  return compareArchiveNames(a.name, b.name);
}

function sortArchiveNodesInPlace(nodes: ArchiveTreeNode[]): void {
  nodes.sort(compareArchiveNodes);
  for (let i = 0; i < nodes.length; i++) {
    const node = nodes[i];
    if (node.dir) {
      sortArchiveNodesInPlace(node.children);
      node.childCount = node.children.length;
    } else {
      node.childCount = 0;
    }
  }
}

export function buildArchiveTree(entries: ArchiveEntry[]): ArchiveTreeNode[] {
  const byPath = new Map<string, ArchiveTreeNode>();
  const roots: ArchiveTreeNode[] = [];

  const attachToParent = (node: ArchiveTreeNode, parentPath: string): void => {
    if (!parentPath) {
      roots.push(node);
      return;
    }
    let parent = byPath.get(parentPath);
    if (!parent) {
      parent = ensureFolderNode(parentPath);
    } else if (!parent.dir) {
      parent.dir = true;
    }
    parent.children.push(node);
  };

  const ensureFolderNode = (dirPath: string): ArchiveTreeNode => {
    const existing = byPath.get(dirPath);
    if (existing) return existing;
    const slashIdx = dirPath.lastIndexOf('/');
    const parentPath = slashIdx >= 0 ? dirPath.slice(0, slashIdx) : '';
    const folderName = slashIdx >= 0 ? dirPath.slice(slashIdx + 1) : dirPath;
    const node: ArchiveTreeNode = {
      path: dirPath,
      name: folderName,
      dir: true,
      entry: {
        path: dirPath,
        name: folderName,
        dir: true,
        size: 0,
        sizeKnown: true,
        mtime: '',
        mode: '',
        symlink: false,
        linkTarget: '',
        encrypted: false,
        mime: ''
      },
      children: [],
      childCount: 0
    };
    byPath.set(dirPath, node);
    attachToParent(node, parentPath);
    return node;
  };

  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    const normalizedPath = normalizeArchiveEntryPath(entry.path);
    if (!normalizedPath) continue;
    const slashIdx = normalizedPath.lastIndexOf('/');
    const parentPath = slashIdx >= 0 ? normalizedPath.slice(0, slashIdx) : '';
    const leafName = slashIdx >= 0 ? normalizedPath.slice(slashIdx + 1) : normalizedPath;
    const resolvedEntry: ArchiveEntry = {
      path: normalizedPath,
      name: entry.name || leafName,
      dir: entry.dir,
      size: entry.size,
      sizeKnown: entry.sizeKnown,
      mtime: entry.mtime,
      mode: entry.mode,
      symlink: entry.symlink,
      linkTarget: entry.linkTarget,
      encrypted: entry.encrypted,
      mime: entry.mime
    };
    const existing = byPath.get(normalizedPath);
    if (existing) {
      if (entry.dir) {
        existing.name = resolvedEntry.name;
        existing.entry = resolvedEntry;
      }
      continue;
    }
    const node: ArchiveTreeNode = {
      path: normalizedPath,
      name: resolvedEntry.name,
      dir: entry.dir,
      entry: resolvedEntry,
      children: [],
      childCount: 0
    };
    byPath.set(normalizedPath, node);
    attachToParent(node, parentPath);
  }

  sortArchiveNodesInPlace(roots);
  return roots;
}

export function defaultExpandedPaths(roots: ArchiveTreeNode[]): Set<string> {
  if (roots.length === 1 && roots[0].dir) {
    return new Set<string>([roots[0].path]);
  }
  return new Set<string>();
}

function collectFolderPaths(nodes: ArchiveTreeNode[], out: Set<string>): void {
  for (let i = 0; i < nodes.length; i++) {
    const node = nodes[i];
    if (node.dir) {
      out.add(node.path);
      collectFolderPaths(node.children, out);
    }
  }
}

export function allFolderPaths(roots: ArchiveTreeNode[]): Set<string> {
  const out = new Set<string>();
  collectFolderPaths(roots, out);
  return out;
}

function filterNodeRecursive(node: ArchiveTreeNode, lowerQuery: string): ArchiveTreeNode | undefined {
  const selfMatches = node.name.toLowerCase().includes(lowerQuery) || node.path.toLowerCase().includes(lowerQuery);
  const filteredChildren: ArchiveTreeNode[] = [];
  if (node.dir) {
    for (let i = 0; i < node.children.length; i++) {
      const kept = filterNodeRecursive(node.children[i], lowerQuery);
      if (kept) filteredChildren.push(kept);
    }
  }
  if (!selfMatches && filteredChildren.length === 0) return undefined;
  return {
    path: node.path,
    name: node.name,
    dir: node.dir,
    entry: node.entry,
    children: filteredChildren,
    childCount: node.dir ? filteredChildren.length : 0
  };
}

export function filterArchiveTree(roots: ArchiveTreeNode[], query: string): ArchiveTreeNode[] {
  const needle = query.trim().toLowerCase();
  if (!needle) return roots;
  const out: ArchiveTreeNode[] = [];
  for (let i = 0; i < roots.length; i++) {
    const kept = filterNodeRecursive(roots[i], needle);
    if (kept) out.push(kept);
  }
  return out;
}

function appendFlattenedRows(
  nodes: ArchiveTreeNode[],
  depth: number,
  expanded: Set<string>,
  forceExpand: boolean,
  out: ArchiveFlatRow[]
): void {
  for (let i = 0; i < nodes.length; i++) {
    const node = nodes[i];
    const isExpanded = node.dir && (forceExpand || expanded.has(node.path));
    out.push({
      node,
      depth,
      expanded: isExpanded,
      isFiltering: forceExpand
    });
    if (isExpanded && node.children.length > 0) {
      appendFlattenedRows(node.children, depth + 1, expanded, forceExpand, out);
    }
  }
}

export function flattenArchiveTree(
  roots: ArchiveTreeNode[],
  expanded: Set<string>,
  query: string = ''
): ArchiveFlatRow[] {
  const isFiltering = query.trim().length > 0;
  const visibleRoots = isFiltering ? filterArchiveTree(roots, query) : roots;
  const out: ArchiveFlatRow[] = [];
  appendFlattenedRows(visibleRoots, 0, expanded, isFiltering, out);
  return out;
}

function walkCounts(nodes: ArchiveTreeNode[], counts: ArchiveTreeCounts): void {
  for (let i = 0; i < nodes.length; i++) {
    const node = nodes[i];
    counts.totalNodes++;
    if (node.dir) {
      counts.folders++;
      walkCounts(node.children, counts);
    } else {
      counts.files++;
      if (node.entry.encrypted) counts.encrypted++;
      if (node.entry.symlink) counts.symlinks++;
    }
  }
}

export function archiveTreeCounts(roots: ArchiveTreeNode[]): ArchiveTreeCounts {
  const counts: ArchiveTreeCounts = {
    files: 0,
    folders: 0,
    encrypted: 0,
    symlinks: 0,
    totalNodes: 0
  };
  walkCounts(roots, counts);
  return counts;
}

export function shouldShowArchiveFilter(
  listing: ArchiveListing,
  roots: ArchiveTreeNode[],
  currentQuery: string = ''
): boolean {
  if (currentQuery.trim().length > 0) return true;
  if (listing.totalEntries > ARCHIVE_FILTER_THRESHOLD) return true;
  return archiveTreeCounts(roots).totalNodes > ARCHIVE_FILTER_THRESHOLD;
}

export function effectiveArchiveEntryLimit(maxEntryBytes: number): number {
  if (maxEntryBytes > 0) return Math.min(maxEntryBytes, ARCHIVE_ENTRY_DOWNLOAD_MAX);
  return ARCHIVE_ENTRY_DOWNLOAD_MAX;
}

export function archiveEntryBlockReason(
  entry: ArchiveEntry,
  maxEntryBytes: number = ARCHIVE_MAX_ENTRY_BYTES
): ArchiveEntryBlockReason {
  if (entry.dir) return 'directory';
  if (entry.symlink) return 'symlink';
  if (entry.encrypted) return 'encrypted';
  const limit = effectiveArchiveEntryLimit(maxEntryBytes);
  if (limit > 0 && entry.size > limit) return 'too_large';
  return '';
}

export function isArchiveEntryPreviewable(
  entry: ArchiveEntry,
  maxEntryBytes: number = ARCHIVE_MAX_ENTRY_BYTES
): boolean {
  return archiveEntryBlockReason(entry, maxEntryBytes) === '';
}

export function decodeUtf8Bytes(bytes: Uint8Array): string {
  let out = '';
  let i = 0;
  // Skip UTF-8 BOM if present at offset 0.
  if (bytes.length >= 3 && bytes[0] === 0xef && bytes[1] === 0xbb && bytes[2] === 0xbf) {
    i = 3;
  }
  while (i < bytes.length) {
    const b0 = bytes[i++];
    if (b0 < 0x80) {
      out += String.fromCharCode(b0);
    } else if (b0 >= 0xc2 && b0 <= 0xdf) {
      if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
        const b1 = bytes[i++];
        out += String.fromCharCode(((b0 & 0x1f) << 6) | (b1 & 0x3f));
      } else {
        out += '\uFFFD';
      }
    } else if (b0 >= 0xe0 && b0 <= 0xef) {
      const minB1 = b0 === 0xe0 ? 0xa0 : 0x80;
      const maxB1 = b0 === 0xed ? 0x9f : 0xbf;
      if (i < bytes.length && bytes[i] >= minB1 && bytes[i] <= maxB1) {
        const b1 = bytes[i++];
        if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
          const b2 = bytes[i++];
          out += String.fromCharCode(((b0 & 0x0f) << 12) | ((b1 & 0x3f) << 6) | (b2 & 0x3f));
        } else {
          out += '\uFFFD';
        }
      } else {
        out += '\uFFFD';
      }
    } else if (b0 >= 0xf0 && b0 <= 0xf4) {
      const minB1 = b0 === 0xf0 ? 0x90 : 0x80;
      const maxB1 = b0 === 0xf4 ? 0x8f : 0xbf;
      if (i < bytes.length && bytes[i] >= minB1 && bytes[i] <= maxB1) {
        const b1 = bytes[i++];
        if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
          const b2 = bytes[i++];
          if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
            const b3 = bytes[i++];
            const cp = ((b0 & 0x07) << 18) | ((b1 & 0x3f) << 12) | ((b2 & 0x3f) << 6) | (b3 & 0x3f);
            const adj = cp - 0x10000;
            out += String.fromCharCode(0xd800 + (adj >> 10), 0xdc00 + (adj & 0x3ff));
          } else {
            out += '\uFFFD';
          }
        } else {
          out += '\uFFFD';
        }
      } else {
        out += '\uFFFD';
      }
    } else {
      out += '\uFFFD';
    }
  }
  return out;
}

export function encodeUtf8Bytes(text: string): Uint8Array {
  const bytes: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let cp = text.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
        i++;
      }
    }
    if (cp >= 0xd800 && cp <= 0xdfff) {
      cp = 0xfffd;
    }
    if (cp < 0x80) bytes.push(cp);
    else if (cp < 0x800) { bytes.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f)); }
    else if (cp < 0x10000) { bytes.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f)); }
    else { bytes.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f)); }
  }
  return new Uint8Array(bytes);
}

export function decodeArchivePreviewText(raw: Uint8Array | ArrayBuffer): ArchiveTextDecodeResult {
  const bytes = raw instanceof Uint8Array ? raw : new Uint8Array(raw);
  if (bytes.byteLength > ARCHIVE_TEXT_PREVIEW_MAX) {
    return { ok: false, text: '', tooLarge: true, binary: false };
  }
  for (let i = 0; i < bytes.byteLength; i++) {
    if (bytes[i] === 0) {
      return { ok: false, text: '', tooLarge: false, binary: true };
    }
  }
  return { ok: true, text: decodeUtf8Bytes(bytes), tooLarge: false, binary: false };
}

export function inferArchiveEntryMime(nameOrPath: string, serverMime: string = ''): string {
  const cleanServer = serverMime.split(';')[0].trim().toLowerCase();
  if (cleanServer && cleanServer !== 'application/octet-stream') return cleanServer;
  const lower = archiveBaseName(nameOrPath).toLowerCase();
  if (lower.endsWith('.png')) return 'image/png';
  if (lower.endsWith('.jpg') || lower.endsWith('.jpeg')) return 'image/jpeg';
  if (lower.endsWith('.gif')) return 'image/gif';
  if (lower.endsWith('.webp')) return 'image/webp';
  if (lower.endsWith('.svg')) return 'image/svg+xml';
  if (lower.endsWith('.bmp')) return 'image/bmp';
  if (lower.endsWith('.ico')) return 'image/x-icon';
  if (lower.endsWith('.heic') || lower.endsWith('.heif')) return 'image/heic';
  if (lower.endsWith('.avif')) return 'image/avif';
  if (lower.endsWith('.pdf')) return 'application/pdf';
  if (lower.endsWith('.mp3')) return 'audio/mpeg';
  if (lower.endsWith('.wav')) return 'audio/wav';
  if (lower.endsWith('.m4a')) return 'audio/mp4';
  if (lower.endsWith('.aac')) return 'audio/aac';
  if (lower.endsWith('.ogg')) return 'audio/ogg';
  if (lower.endsWith('.flac')) return 'audio/flac';
  if (lower.endsWith('.csv')) return 'text/csv';
  if (lower.endsWith('.tsv')) return 'text/tab-separated-values';
  if (lower.endsWith('.ipynb')) return 'application/x-ipynb+json';
  if (lower.endsWith('.html') || lower.endsWith('.htm')) return 'text/html';
  if (lower.endsWith('.md') || lower.endsWith('.markdown')) return 'text/markdown';
  if (lower.endsWith('.json')) return 'application/json';
  if (lower.endsWith('.docx')) return 'application/vnd.openxmlformats-officedocument.wordprocessingml.document';
  if (lower.endsWith('.xlsx')) return 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet';
  if (lower.endsWith('.pptx')) return 'application/vnd.openxmlformats-officedocument.presentationml.presentation';
  return cleanServer || 'application/octet-stream';
}

export function classifyArchiveEntryRenderKind(nameOrPath: string, mime: string = ''): ArchiveEntryRenderKind {
  const effective = inferArchiveEntryMime(nameOrPath, mime);
  const lower = archiveBaseName(nameOrPath).toLowerCase();
  // RichFileTypes.isImageFile treats SVG as source text rather than bitmap image.
  if (effective === 'image/svg+xml' || lower.endsWith('.svg')) return 'text_or_binary';
  if (effective.startsWith('image/')) return 'image';
  if (effective.startsWith('audio/')) return 'audio';
  if (effective === 'application/pdf' || lower.endsWith('.pdf')) return 'pdf';
  if (lower.endsWith('.csv') || lower.endsWith('.tsv') || effective === 'text/csv' || effective === 'text/tab-separated-values') {
    return 'table';
  }
  if (lower.endsWith('.ipynb') || effective === 'application/x-ipynb+json') return 'notebook';
  if (lower.endsWith('.html') || lower.endsWith('.htm') || effective === 'text/html') return 'html';
  for (let i = 0; i < EXCLUDED_ZIP_CONTAINER_SUFFIXES.length; i++) {
    if (lower.endsWith(EXCLUDED_ZIP_CONTAINER_SUFFIXES[i])) return 'rich_binary';
  }
  if (effective.startsWith('video/') || lower.endsWith('.mp4') || lower.endsWith('.mov') || lower.endsWith('.webm')) {
    return 'rich_binary';
  }
  return 'text_or_binary';
}

export function formatArchiveBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B';
  if (bytes < 1024) return String(Math.round(bytes)) + ' B';
  const kb = bytes / 1024;
  if (kb < 1024) return kb.toFixed(1) + ' KB';
  const mb = kb / 1024;
  if (mb < 1024) return mb.toFixed(1) + ' MB';
  const gb = mb / 1024;
  return gb.toFixed(1) + ' GB';
}

export function formatArchiveMtime(iso: string): string {
  const trimmed = iso.trim();
  if (!trimmed) return '';
  const date = new Date(trimmed);
  if (Number.isNaN(date.getTime())) return '';
  const y = String(date.getFullYear());
  const m = String(date.getMonth() + 1).padStart(2, '0');
  const d = String(date.getDate()).padStart(2, '0');
  const hh = String(date.getHours()).padStart(2, '0');
  const mm = String(date.getMinutes()).padStart(2, '0');
  return y + '-' + m + '-' + d + ' ' + hh + ':' + mm;
}

// Built-in demo archive showcase fixtures (kept self-contained inside FileArchive.ts).
const DEMO_PNG_1X1: number[] = [
  137, 80, 78, 71, 13, 10, 26, 10,
  0, 0, 0, 13, 73, 72, 68, 82,
  0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 31, 21, 196, 137,
  0, 0, 0, 13, 73, 68, 65, 84,
  120, 156, 99, 248, 207, 192, 240, 31, 0, 5, 0, 1, 255, 137, 153, 61, 29,
  0, 0, 0, 0, 73, 69, 78, 68, 174, 66, 96, 130
];

const DEMO_ARCHIVE_ENTRIES: ArchiveEntry[] = [
  { path: 'release-bundle', name: 'release-bundle', dir: true, size: 0, sizeKnown: true, mtime: '2026-12-06T06:00:00Z', mode: 'drwxr-xr-x', symlink: false, linkTarget: '', encrypted: false, mime: '' },
  { path: 'release-bundle/docs', name: 'docs', dir: true, size: 0, sizeKnown: true, mtime: '2026-12-06T06:00:00Z', mode: 'drwxr-xr-x', symlink: false, linkTarget: '', encrypted: false, mime: '' },
  { path: 'release-bundle/src', name: 'src', dir: true, size: 0, sizeKnown: true, mtime: '2026-12-06T06:00:00Z', mode: 'drwxr-xr-x', symlink: false, linkTarget: '', encrypted: false, mime: '' },
  { path: 'release-bundle/assets', name: 'assets', dir: true, size: 0, sizeKnown: true, mtime: '2026-12-06T06:00:00Z', mode: 'drwxr-xr-x', symlink: false, linkTarget: '', encrypted: false, mime: '' },
  { path: 'release-bundle/scripts', name: 'scripts', dir: true, size: 0, sizeKnown: true, mtime: '2026-12-06T06:00:00Z', mode: 'drwxr-xr-x', symlink: false, linkTarget: '', encrypted: false, mime: '' },
  { path: 'release-bundle/README.md', name: 'README.md', dir: false, size: 512, sizeKnown: true, mtime: '2026-12-06T05:55:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'text/markdown' },
  { path: 'release-bundle/manifest.json', name: 'manifest.json', dir: false, size: 320, sizeKnown: true, mtime: '2026-12-06T05:54:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'application/json' },
  { path: 'release-bundle/metrics.csv', name: 'metrics.csv', dir: false, size: 248, sizeKnown: true, mtime: '2026-12-06T05:52:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'text/csv' },
  { path: 'release-bundle/docs/changelog.md', name: 'changelog.md', dir: false, size: 410, sizeKnown: true, mtime: '2026-12-06T05:50:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'text/markdown' },
  { path: 'release-bundle/docs/architecture.md', name: 'architecture.md', dir: false, size: 390, sizeKnown: true, mtime: '2026-12-06T05:49:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'text/markdown' },
  { path: 'release-bundle/src/index.ts', name: 'index.ts', dir: false, size: 360, sizeKnown: true, mtime: '2026-12-06T05:45:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'text/plain' },
  { path: 'release-bundle/src/config.ts', name: 'config.ts', dir: false, size: 280, sizeKnown: true, mtime: '2026-12-06T05:44:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'text/plain' },
  { path: 'release-bundle/src/verify.ts', name: 'verify.ts', dir: false, size: 295, sizeKnown: true, mtime: '2026-12-06T05:43:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'text/plain' },
  { path: 'release-bundle/scripts/deploy.sh', name: 'deploy.sh', dir: false, size: 210, sizeKnown: true, mtime: '2026-12-06T05:40:00Z', mode: '-rwxr-xr-x', symlink: false, linkTarget: '', encrypted: false, mime: 'text/plain' },
  { path: 'release-bundle/assets/preview.png', name: 'preview.png', dir: false, size: DEMO_PNG_1X1.length, sizeKnown: true, mtime: '2026-12-06T05:38:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'image/png' },
  { path: 'release-bundle/assets/logo.svg', name: 'logo.svg', dir: false, size: 118, sizeKnown: true, mtime: '2026-12-06T05:37:00Z', mode: '-rw-r--r--', symlink: false, linkTarget: '', encrypted: false, mime: 'image/svg+xml' },
  { path: 'release-bundle/assets/secret.env', name: 'secret.env', dir: false, size: 128, sizeKnown: true, mtime: '2026-12-06T05:35:00Z', mode: '-rw-------', symlink: false, linkTarget: '', encrypted: true, mime: 'text/plain' },
  { path: 'release-bundle/scripts/current', name: 'current', dir: false, size: 14, sizeKnown: true, mtime: '2026-12-06T05:30:00Z', mode: 'lrwxr-xr-x', symlink: true, linkTarget: '../src/index.ts', encrypted: false, mime: '' }
];

export function demoArchiveListing(path: string, fileName: string = ''): ArchiveListing {
  const resolvedName = fileName || archiveBaseName(path) || 'release-bundle.zip';
  const format = detectArchiveFormat(resolvedName || path) || 'zip';
  const copied: ArchiveEntry[] = [];
  for (let i = 0; i < DEMO_ARCHIVE_ENTRIES.length; i++) {
    const item = DEMO_ARCHIVE_ENTRIES[i];
    copied.push({
      path: item.path,
      name: item.name,
      dir: item.dir,
      size: item.size,
      sizeKnown: item.sizeKnown,
      mtime: item.mtime,
      mode: item.mode,
      symlink: item.symlink,
      linkTarget: item.linkTarget,
      encrypted: item.encrypted,
      mime: item.mime
    });
  }
  return {
    path,
    name: resolvedName,
    format,
    size: 4820,
    revision: 'demo-rev-1',
    entries: copied,
    totalEntries: copied.length,
    unsafeEntries: 0,
    maxEntryBytes: ARCHIVE_MAX_ENTRY_BYTES
  };
}

export function demoArchiveEntryData(entryPath: string): DemoArchiveEntryPayload {
  const normalized = normalizeArchiveEntryPath(entryPath);
  const name = archiveBaseName(normalized) || normalized;
  if (normalized.endsWith('/preview.png') || name === 'preview.png') {
    const u8 = new Uint8Array(DEMO_PNG_1X1);
    return {
      data: u8.buffer.slice(u8.byteOffset, u8.byteOffset + u8.byteLength) as ArrayBuffer,
      contentType: 'image/png',
      name
    };
  }
  let text = '# ' + name + '\n\nDemo preview content for `' + normalized + '`.\n';
  let contentType = 'text/plain; charset=utf-8';
  if (normalized.endsWith('.md')) {
    text = '# Release Bundle\n\n- Built with HarmonyOS Wave 37A archive inspection.\n- Inspect individual files before downloading the full archive.\n';
    contentType = 'text/markdown; charset=utf-8';
  } else if (normalized.endsWith('.json')) {
    text = '{\n  "name": "release-bundle",\n  "version": "1.0.0",\n  "capability": "file_archive"\n}\n';
    contentType = 'application/json; charset=utf-8';
  } else if (normalized.endsWith('.csv')) {
    text = 'step,status,duration_ms\nlist,ok,18\nentry,ok,12\nverify,ok,24\n';
    contentType = 'text/csv; charset=utf-8';
  } else if (normalized.endsWith('.svg')) {
    text = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="9"/></svg>\n';
    contentType = 'image/svg+xml; charset=utf-8';
  } else if (normalized.endsWith('.ts') || normalized.endsWith('.sh')) {
    text = '// ' + normalized + '\nexport const READY = true;\n';
    contentType = 'text/plain; charset=utf-8';
  }
  const u8 = encodeUtf8Bytes(text);
  return {
    data: u8.buffer.slice(u8.byteOffset, u8.byteOffset + u8.byteLength) as ArrayBuffer,
    contentType,
    name
  };
}
