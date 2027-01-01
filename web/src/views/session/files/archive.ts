// Pure archive-preview helpers and wire types (docs/protocol/protocol.md "File preview", #23801).
// Kept outside lib/files.ts and lib/api.ts so the first screen carries zero bytes for archive preview.
import { ApiError, enc, errorText } from "../../../lib/api";
import { BASE } from "../../../lib/base";
import { extOf, IMAGE_EXTS } from "../../../lib/files";
import { OFFICE_RENDERED } from "../../../lib/file-links";
import { t } from "../../../i18n";

export const FILE_ARCHIVE_FEATURE = "file_archive";

/** Maximum bytes fetched into memory when previewing a text/code/markdown/json/html/csv entry inside an archive. */
export const ARCHIVE_TEXT_PREVIEW_MAX = 4 << 20;

export interface ArchiveEntry {
  path: string;
  name: string;
  is_dir: boolean;
  size: number;
  size_known: boolean;
  compressed_size?: number;
  mtime?: string;
  encrypted?: boolean;
  symlink?: boolean;
  link_target?: string;
  mime?: string;
}

export interface ArchiveListing {
  path: string;
  name: string;
  format: string;
  size: number;
  revision: string;
  entries: ArchiveEntry[];
  total_entries: number;
  unsafe_entries?: number;
  max_entry_bytes: number;
}

export interface ArchiveTreeNode {
  path: string;
  name: string;
  isDir: boolean;
  depth: number;
  size: number;
  sizeKnown: boolean;
  compressedSize?: number;
  mtime?: string;
  encrypted: boolean;
  symlink: boolean;
  linkTarget?: string;
  mime?: string;
  childCount: number;
  children: ArchiveTreeNode[];
}

const COMPOUND_ARCHIVE_SUFFIXES = [".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"];
const SINGLE_ARCHIVE_EXTS = new Set(["zip", "tar", "tgz", "tbz2", "tbz", "txz", "tzst", "7z", "rar", "gz", "bz2", "xz", "zst"]);
const OFFICE_AND_DOCUMENT_ZIP_EXTS = new Set([
  "docx", "docm", "dotx", "pptx", "pptm", "ppsx", "potx",
  "xlsx", "xlsm", "xlsb", "odt", "ods", "odp", "pages", "numbers", "key",
]);

/** Whether a file should open in the archive browser when the hub advertises `file_archive`.
 *  Matches the node's extension-based archive format detection and excludes Office / iWork ZIP containers. */
export function isArchiveFile(name: string, _mime?: string): boolean {
  const lower = name.trim().toLowerCase();
  const ext = extOf(lower);
  if (OFFICE_AND_DOCUMENT_ZIP_EXTS.has(ext)) return false;
  if (COMPOUND_ARCHIVE_SUFFIXES.some((s) => lower.endsWith(s))) return true;
  return SINGLE_ARCHIVE_EXTS.has(ext);
}

/** Hub API path (passed to `api(...)`) for listing an archive's contents. */
export function archiveListPath(mid: string, path: string, cwd?: string): string {
  return `/machines/${enc(mid)}/file/archive?path=${enc(path)}&cwd=${enc(cwd ?? "")}`;
}

/** Tokenless URL for streaming or downloading one entry inside an archive (signed on use via `lib/url-sign.ts`). */
export function archiveEntryURL(
  mid: string,
  path: string,
  entry: string,
  cwd?: string,
  opts: { revision?: string; inline?: boolean } = {},
): string {
  const rev = opts.revision ? `&revision=${enc(opts.revision)}` : "";
  const inline = opts.inline ? "&inline=1" : "";
  return `${BASE}/api/v1/machines/${enc(mid)}/file/archive/entry?path=${enc(path)}&cwd=${enc(cwd ?? "")}&entry=${enc(entry)}${rev}${inline}`;
}

const VIDEO_EXTS = new Set(["mp4", "m4v", "mov", "webm", "mkv", "ogv", "avi"]);
const AUDIO_EXTS = new Set(["mp3", "m4a", "aac", "wav", "flac", "ogg", "oga", "opus", "caf", "aiff", "aif"]);
const BROWSER_WORKBOOK_EXTS = new Set(["xlsx", "xlsm", "xlsb", "xls", "ods"]);
const BROWSER_OFFICE_EXTS = new Set(OFFICE_RENDERED);

export type ArchiveEntryKind = "image" | "pdf" | "video" | "audio" | "office" | "workbook" | "text_or_binary";

/** Determines which existing previewer can render an archive entry directly. */
export function archiveEntryKind(name: string, mime?: string): ArchiveEntryKind {
  const ext = extOf(name);
  const mt = (mime ?? "").split(";")[0].trim().toLowerCase();
  if (ext === "svg" || IMAGE_EXTS.includes(ext) || mt.startsWith("image/")) return "image";
  if (ext === "pdf" || mt === "application/pdf") return "pdf";
  if (VIDEO_EXTS.has(ext) || mt.startsWith("video/")) return "video";
  if (AUDIO_EXTS.has(ext) || mt.startsWith("audio/")) return "audio";
  if (BROWSER_WORKBOOK_EXTS.has(ext)) return "workbook";
  if (BROWSER_OFFICE_EXTS.has(ext)) return "office";
  return "text_or_binary";
}

/** Builds a sorted directory tree from flat archive entries, synthesizing missing parent folders. */
export function buildArchiveTree(entries: ArchiveEntry[]): ArchiveTreeNode[] {
  const byPath = new Map<string, ArchiveTreeNode>();
  const roots: ArchiveTreeNode[] = [];

  const ensureDir = (dirPath: string): ArchiveTreeNode => {
    const existing = byPath.get(dirPath);
    if (existing) return existing;
    const slash = dirPath.lastIndexOf("/");
    const name = slash >= 0 ? dirPath.slice(slash + 1) : dirPath;
    const node: ArchiveTreeNode = {
      path: dirPath,
      name,
      isDir: true,
      depth: 0,
      size: 0,
      sizeKnown: true,
      encrypted: false,
      symlink: false,
      childCount: 0,
      children: [],
    };
    byPath.set(dirPath, node);
    if (slash < 0) roots.push(node);
    else ensureDir(dirPath.slice(0, slash)).children.push(node);
    return node;
  };

  for (const raw of entries) {
    const p = raw.path.replace(/^\/+|\/+$/g, "");
    if (!p) continue;
    const slash = p.lastIndexOf("/");
    const name = raw.name || (slash >= 0 ? p.slice(slash + 1) : p);
    if (raw.is_dir && !raw.symlink) {
      const dir = ensureDir(p);
      if (raw.mtime) dir.mtime = raw.mtime;
      continue;
    }
    if (byPath.has(p)) continue;
    const node: ArchiveTreeNode = {
      path: p,
      name,
      isDir: false,
      depth: 0,
      size: raw.size,
      sizeKnown: raw.size_known,
      compressedSize: raw.compressed_size,
      mtime: raw.mtime,
      encrypted: Boolean(raw.encrypted),
      symlink: Boolean(raw.symlink),
      linkTarget: raw.link_target,
      mime: raw.mime,
      childCount: 0,
      children: [],
    };
    byPath.set(p, node);
    if (slash < 0) roots.push(node);
    else ensureDir(p.slice(0, slash)).children.push(node);
  }

  // One for the whole tree: localeCompare with options builds a collator on every comparison.
  const byName = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });
  const compareNodes = (a: ArchiveTreeNode, b: ArchiveTreeNode) => (a.isDir !== b.isDir ? (a.isDir ? -1 : 1) : byName.compare(a.name, b.name));
  const finalize = (list: ArchiveTreeNode[], depth: number): number => {
    list.sort(compareNodes);
    let count = 0;
    for (const node of list) {
      node.depth = depth;
      if (node.isDir) {
        node.childCount = finalize(node.children, depth + 1);
        count += node.childCount;
      } else {
        count += 1;
      }
    }
    return count;
  };
  finalize(roots, 0);
  return roots;
}

/** Auto-expands a single root folder (common for release tarballs) while keeping multi-root listings tidy. */
export function defaultExpandedPaths(roots: ArchiveTreeNode[]): Set<string> {
  const expanded = new Set<string>();
  if (roots.length === 1 && roots[0].isDir) expanded.add(roots[0].path);
  return expanded;
}

/** Collects every folder path in the tree for Expand all. */
export function allFolderPaths(roots: ArchiveTreeNode[]): Set<string> {
  const out = new Set<string>();
  const walk = (list: ArchiveTreeNode[]) => {
    for (const node of list) {
      if (node.isDir) {
        out.add(node.path);
        walk(node.children);
      }
    }
  };
  walk(roots);
  return out;
}

/** Flattens visible rows in display order; when `query` is non-empty, keeps matching rows and their ancestors. */
export function flattenArchiveTree(
  roots: ArchiveTreeNode[],
  expanded: ReadonlySet<string>,
  query = "",
): ArchiveTreeNode[] {
  const q = query.trim().toLowerCase();
  const out: ArchiveTreeNode[] = [];
  if (!q) {
    const walk = (list: ArchiveTreeNode[]) => {
      for (const node of list) {
        out.push(node);
        if (node.isDir && expanded.has(node.path)) walk(node.children);
      }
    };
    walk(roots);
    return out;
  }

  const walkFiltered = (list: ArchiveTreeNode[]): boolean => {
    let any = false;
    for (const node of list) {
      const selfMatch = node.path.toLowerCase().includes(q) || node.name.toLowerCase().includes(q);
      if (!node.isDir) {
        if (selfMatch) {
          out.push(node);
          any = true;
        }
        continue;
      }
      const pos = out.length;
      out.push(node);
      const childMatch = walkFiltered(node.children);
      if (selfMatch || childMatch) {
        any = true;
      } else {
        out.length = pos;
      }
    }
    return any;
  };
  walkFiltered(roots);
  return out;
}

/** Counts files and folders across the tree. */
export function archiveTreeCounts(roots: ArchiveTreeNode[]): { files: number; folders: number } {
  let files = 0;
  let folders = 0;
  const walk = (list: ArchiveTreeNode[]) => {
    for (const node of list) {
      if (node.isDir) {
        folders++;
        walk(node.children);
      } else {
        files++;
      }
    }
  };
  walk(roots);
  return { files, folders };
}

export interface ArchiveErrorPresentation {
  fallbackToDownload?: boolean;
  icon: "lock" | "info" | "read" | "file";
  title: string;
  detail: string;
  retryable: boolean;
  reload?: boolean;
}

/** Maps hub/node errors into plain-language copy without exposing raw error codes or internal RPC names. */
export function archiveErrorCopy(err: unknown, mode: "list" | "entry" = "list"): ArchiveErrorPresentation {
  if (err instanceof ApiError) {
    const code = err.code;
    if (code === "node_outdated") {
      return { fallbackToDownload: true, icon: "read", title: "", detail: "", retryable: false };
    }
    // An older hub without the archive route answers plain 404 with no structured code.
    if (mode === "list" && err.status === 404 && !code) {
      return { fallbackToDownload: true, icon: "read", title: "", detail: "", retryable: false };
    }
    switch (code) {
      case "archive_encrypted":
        return { icon: "lock", title: t("session-files-archiveview.encrypted_title"), detail: t("session-files-archiveview.encrypted_detail"), retryable: false };
      case "archive_corrupt":
        return { icon: "info", title: t("session-files-archiveview.corrupt_title"), detail: t("session-files-archiveview.corrupt_detail"), retryable: false };
      case "archive_unsupported":
        return { icon: "read", title: t("session-files-archiveview.unsupported_title"), detail: t("session-files-archiveview.unsupported_detail"), retryable: false };
      case "archive_too_large":
        return { icon: "info", title: t("session-files-archiveview.too_large_title"), detail: t("session-files-archiveview.too_large_detail"), retryable: false };
      case "archive_symlink":
        return { icon: "info", title: t("session-files-archiveview.symlink_title"), detail: t("session-files-archiveview.symlink_detail"), retryable: false };
      case "archive_invalid_entry":
        return { icon: "info", title: t("session-files-archiveview.invalid_entry_title"), detail: t("session-files-archiveview.invalid_entry_detail"), retryable: false };
      case "not_found":
        return { icon: "file", title: t("session-files-archiveview.not_found_title"), detail: t("session-files-archiveview.not_found_detail"), retryable: false };
      case "file_changed":
        return { icon: "info", title: t("session-files-archiveview.changed_title"), detail: t("session-files-archiveview.changed_detail"), retryable: true, reload: true };
    }
  }
  return {
    icon: "info",
    title: mode === "list" ? t("session-files-archiveview.load_failed_title") : t("session-files-archiveview.entry_failed_title"),
    detail: errorText(err),
    retryable: true,
  };
}

/** Decodes bytes as UTF-8 text when they contain no NUL bytes and valid UTF-8; returns null for binary data. */
export function decodePreviewText(bytes: Uint8Array): string | null {
  for (let i = 0; i < bytes.length; i++) {
    if (bytes[i] === 0) return null;
  }
  try {
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    return null;
  }
}

/** Formats an ISO timestamp for the archive table. */
export function formatArchiveTime(iso: string | undefined, format: Intl.DateTimeFormat): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "—";
  return format.format(d);
}
