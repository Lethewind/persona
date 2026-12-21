// Pure logic of a session's files / Git panels and the file viewer (docs/apple/ios.md "File viewer", the session page's
// "Files" / Git; iOS: FilesPane, GitPane, FileViewer, Persona/Code). No DOM here: tested in files.test.ts.

import { BASE } from "./base";
import { PATH_LINE_END } from "./path-refs";
import { decodeURIComponentSafe } from "./uri";

// ── wire types (docs/protocol/protocol.md: /machines/{mid}/fs, /file, /git/*) ─────────

export interface FsEntry {
  name: string;
  dir: boolean;
  symlink?: boolean;
  size: number;
  mtime?: string;
  /** Git ignores it (the tree dims it); only set inside a repository. */
  ignored?: boolean;
  /** A symlink's text and whether it leads nowhere (hub feature `file_info`, docs/protocol/protocol.md "File details and links"). */
  link_target?: string;
  link_broken?: boolean;
}

/** One path's details (`/stat?detail=1`, the Info dialog); an older node sends only path, kind and size. */
export interface FileInfo {
  path: string;
  /** file, dir, link (a broken symlink), denied, missing */
  kind: string;
  size?: number;
  /** Permission bits as chmod takes them. */
  mode?: number;
  owner?: string;
  group?: string;
  mtime?: string;
  ctime?: string;
  birthtime?: string;
  items?: number;
  items_more?: boolean;
  symlink?: boolean;
  link_target?: string;
  link_real?: string;
  link_broken?: boolean;
}

export interface FsListing {
  path: string;
  entries: FsEntry[];
  truncated: boolean;
}

export interface FileContent {
  path: string;
  name: string;
  size: number;
  mime?: string;
  text?: string;
  data?: string;
  truncated: boolean;
  is_dir: boolean;
  /** A directory's first 500 names; folders end with "/". */
  entries?: string[];
  offset?: number;
  /** Where the next page starts; 0 / missing: the end. */
  next?: number;
  /** Asked with stream=1 and binary: no `data`; the bytes come from fileDownloadURL (Range), `revision` pins them. */
  stream?: boolean;
  revision?: string;
  /** Optional client-only override URL (used by archive entry previews to reuse Office/Workbook viewers). */
  download_url?: string;
}

export interface GitFile {
  path: string;
  orig_path?: string;
  /** The staged change ("." none, "?" untracked); in a commit, the change kind. */
  index: string;
  worktree: string;
  added: number;
  deleted: number;
  binary?: boolean;
}

export interface GitCommit {
  hash: string;
  short: string;
  subject: string;
  body?: string;
  author: string;
  date?: string;
  refs?: string;
}

export interface GitStatus {
  is_repo: boolean;
  root?: string;
  branch?: string;
  head?: GitCommit;
  upstream?: string;
  ahead?: number;
  behind?: number;
  files: GitFile[];
  stashes?: number;
  commits: GitCommit[];
  /** The upstream was deleted on the remote: ahead / behind are 0 and mean nothing, a push publishes the branch again. */
  gone?: boolean;
}

export interface GitDiff {
  path: string;
  diff: string;
  truncated: boolean;
}

export interface GitShow {
  commit: GitCommit;
  files: GitFile[];
  diff: string;
  truncated: boolean;
}

// ── paths ─────────────────────────────────────────────────

export function joinPath(dir: string, name: string): string {
  if (!dir) return name;
  return dir.replace(/\/+$/, "") + "/" + name.replace(/^\/+/, "");
}

// A path from a Windows computer: a drive letter or a UNC share, the same test as baseName's in lib/format.ts. Only
// there is a backslash a separator (the node answers such paths with backslashes); in any other path it is a character
// of a name.
const WINDOWS_PATH = /^[A-Za-z]:[\\/]|^\\\\/;

/** `p` without separators at its end, and where its last separator is now (-1: none). */
function lastPart(p: string): { t: string; at: number } {
  if (!WINDOWS_PATH.test(p)) {
    const t = p.replace(/\/+$/, "");
    return { t, at: t.lastIndexOf("/") };
  }
  const t = p.replace(/[\\/]+$/, "");
  return { t, at: Math.max(t.lastIndexOf("/"), t.lastIndexOf("\\")) };
}

/** The folder `p` is in: "/" for a file at the root, a Windows drive's root with its separator (`C:\`), "" for a bare name. */
export function dirName(p: string): string {
  const { t, at } = lastPart(p);
  if (at < 0) return "";
  if (at === 0) return "/";
  const dir = t.slice(0, at);
  return /^[A-Za-z]:$/.test(dir) ? t.slice(0, at + 1) : dir;
}

export function fileName(p: string): string {
  const { t, at } = lastPart(p);
  return t.slice(at + 1) || p;
}

/** The folders of `path` below `root` (["a", "b"] for root/a/b), [] for root itself, null when it is not inside. */
export function below(root: string, path: string): string[] | null {
  const r = root.replace(/\/+$/, ""),
    p = path.replace(/\/+$/, "");
  if (p === r) return [];
  if (!p.startsWith(r + "/")) return null;
  return p.slice(r.length + 1).split("/").filter(Boolean);
}

/** Whether `ref` starts with a Windows drive letter and separator (`C:\…` or `C:/…`). */
export function isWindowsDrivePath(ref: string): boolean {
  return /^[A-Za-z]:[\\/]/.test(decodeURIComponentSafe(ref.trim()));
}

/** Whether `ref` is an internal hub API route (`/api/v1/…` or `${BASE}/api/v1/…`), not a local file path. */
function isHubRoutePath(ref: string): boolean {
  const lower = ref.toLowerCase();
  if (lower.startsWith("/api/v1/")) return true;
  if (BASE) {
    const prefix = `${BASE.toLowerCase()}/api/v1/`;
    if (lower.startsWith(prefix)) return true;
  }
  return false;
}

/** Windows file URIs name files on the target node, never on the browser's computer. */
export function windowsFilePath(ref: string): string {
  if (!/^file:\/\//i.test(ref)) return "";
  try {
    const url = new URL(ref);
    if (url.hostname) return "";
    const path = decodeURIComponent(url.pathname).replace(/^\/(?=[A-Za-z]:[\\/])/, "");
    return /^[A-Za-z]:[\\/]/.test(path) ? path : "";
  } catch {
    return "";
  }
}

/** First line from a source suffix (`:12[:5]`, `:12-20,30-40`) or Markdown fragment (`#L12[-L20]`). */
export function linkLine(ref: string): number | undefined {
  const r = ref.trim().replace(/^<|>$/g, "");
  const hash = r.indexOf("#");
  const m = hash < 0 ? null : /^#L(\d{1,7})(?:-L?\d{1,7})?$/i.exec(r.slice(hash));
  const n = Number((m ?? PATH_LINE_END.exec(r.split(/[?#]/)[0]))?.[1]);
  return n > 0 ? n : undefined;
}

/** A path a Markdown file refers to (an image, a link), resolved against the file's folder; "" for a web URL / anchor. */
export function resolveRef(baseDir: string, ref: string): string {
  const trimmed = ref.trim().replace(/^<|>$/g, "");
  const src = trimmed.split(/[?#]/)[0].replace(PATH_LINE_END, "");
  if (!src || !isMachineRef(trimmed)) return "";
  const path = windowsFilePath(src) || decodeURIComponentSafe(src);
  if (WINDOWS_PATH.test(path)) return windowsResolve(path.startsWith("\\\\") ? "\\\\" + path.slice(2).split(/[\\/]+/).slice(0, 2).join("\\") : path.slice(0, 2) + "\\", path.startsWith("\\\\") ? path.slice(2).split(/[\\/]+/).slice(2).join("\\") : path.slice(3));
  if (path.startsWith("~") || path.startsWith("/")) return normalizePath(path);
  if (WINDOWS_PATH.test(baseDir)) return windowsResolve(baseDir, path);
  return normalizePath(joinPath(baseDir, path));
}

/** `rel` inside a Windows computer's folder `dir`, either separator, in backslashes; ".." never goes above the drive or
 *  the UNC share. */
function windowsResolve(dir: string, rel: string): string {
  const unc = dir.startsWith("\\\\");
  const out = dir.split(/[\\/]+/).filter(Boolean);
  const root = unc ? 2 : 1; // the drive, or the server and its share
  for (const part of rel.split(/[\\/]+/)) {
    if (!part || part === ".") continue;
    if (part !== "..") out.push(part);
    else if (out.length > root) out.pop();
  }
  return (unc ? "\\\\" : "") + out.join("\\") + (out.length === root && !unc ? "\\" : "");
}

/** A reference that points into the machine (relative, absolute, ~/ or Windows drive), not a URL, hub route or in-page anchor. */
export function isMachineRef(ref: string): boolean {
  const r = ref.trim().replace(/^<|>$/g, "");
  if (!r || r.startsWith("#") || r.startsWith("//") || isHubRoutePath(r)) return false;
  if (isWindowsDrivePath(r) || windowsFilePath(r)) return true;
  return !/^[a-z][a-z0-9+.-]*:/i.test(r);
}

/** A path without "." parts, doubled slashes or ".." where it can go up (a file named two ways is one path). */
export function normalizePath(p: string): string {
  const abs = p.startsWith("/");
  const out: string[] = [];
  for (const part of p.split("/")) {
    if (!part || part === ".") continue;
    if (part === ".." && out.length && out[out.length - 1] !== ".." && out[out.length - 1] !== "~") out.pop();
    else if (part !== ".." || !abs) out.push(part);
  }
  return (abs ? "/" : "") + out.join("/");
}

// ── Git ───────────────────────────────────────────────────

export type DiffKind = "add" | "del" | "context" | "hunk" | "info";

export interface DiffLine {
  kind: DiffKind;
  text: string;
  old?: number;
  new?: number;
}

/** A unified diff as lines with old / new line numbers; the file headers (diff --git, index, ---, +++) are dropped. */
export function parseDiff(diff: string): DiffLine[] {
  const out: DiffLine[] = [];
  let old = 0,
    nw = 0;
  let inHunk = false;
  for (const raw of diff.split("\n")) {
    if (raw.startsWith("diff --git")) {
      inHunk = false;
      continue;
    }
    if (!inHunk && (raw.startsWith("index ") || raw.startsWith("--- ") || raw.startsWith("+++ "))) continue;
    if (raw.startsWith("@@")) {
      // @@ -12,7 +12,9 @@ context
      const m = /^@@+ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(raw);
      if (m) {
        old = Number(m[1]);
        nw = Number(m[2]);
      }
      inHunk = true;
      out.push({ kind: "hunk", text: raw });
    } else if (inHunk && raw.startsWith("+")) {
      out.push({ kind: "add", text: raw.slice(1), new: nw++ });
    } else if (inHunk && raw.startsWith("-")) {
      out.push({ kind: "del", text: raw.slice(1), old: old++ });
    } else if (inHunk && raw.startsWith(" ")) {
      out.push({ kind: "context", text: raw.slice(1), old: old++, new: nw++ });
    } else if (/^(\\|Binary|new file|deleted file|similarity|rename |old mode|new mode)/.test(raw)) {
      out.push({ kind: "info", text: raw });
    }
  }
  return out;
}

// ── the viewer ────────────────────────────────────────────

export type ViewKind = "directory" | "markdown" | "json" | "notebook" | "html" | "video" | "audio" | "code" | "image" | "pdf" | "sheet" | "workbook" | "office" | "binary";

/** Office documents drawn in the browser (docx-preview, lib/pptx.ts); the rest go through the machine's LibreOffice. */
export const OFFICE_RENDERED = ["docx", "docm", "dotx", "pptx", "pptm", "ppsx", "potx"];
export const OFFICE_CONVERTED = ["doc", "dot", "ppt", "pps", "rtf", "odt", "odp", "pages", "key", "wps", "wpd"];

/** Tables: delimited text, and workbooks SheetJS reads (lib/sheets.ts). */
export const DELIMITED_EXTS = ["csv", "tsv", "tab"];
export const WORKBOOK_EXTS = ["xlsx", "xlsm", "xlsb", "xls", "ods", "numbers"];
export const IMAGE_EXTS = ["png", "jpg", "jpeg", "gif", "webp", "heic", "heif", "avif", "svg", "bmp", "tif", "tiff", "ico"];

export function extOf(name: string): string {
  const n = fileName(name).toLowerCase();
  const i = n.lastIndexOf(".");
  return i > 0 ? n.slice(i + 1) : "";
}

export function isImagePath(path: string): boolean {
  return IMAGE_EXTS.includes(extOf(path));
}

/** The icon family of a name in a listing. */
export function glyphOf(name: string): "image" | "doc" | "data" | "sheet" | "pdf" | "code" | "file" {
  const ext = extOf(name);
  if (IMAGE_EXTS.includes(ext)) return "image";
  if (["md", "markdown", "txt", "rst", "log", "rtf"].includes(ext)) return "doc";
  if (["json", "jsonl", "yml", "yaml", "toml", "plist", "xml", "ini", "env", "lock"].includes(ext)) return "data";
  if ([...DELIMITED_EXTS, ...WORKBOOK_EXTS].includes(ext)) return "sheet";
  if ([...OFFICE_RENDERED, ...OFFICE_CONVERTED].includes(ext)) return "doc";
  if (ext === "pdf") return "pdf";
  if (!ext || NOT_CODE_EXTS.includes(ext)) return "file";
  return "code";
}

/** Archives, installers, binaries, media and fonts: a plain file, not code (#4883: a .zip drew the <> glyph). */
const NOT_CODE_EXTS = [
  ...["zip", "gz", "tgz", "tar", "bz2", "xz", "zst", "7z", "rar", "dmg", "pkg", "iso", "deb", "rpm", "apk", "ipa", "jar", "whl"],
  ...["exe", "bin", "dll", "so", "dylib", "a", "o", "class", "wasm", "dat", "sqlite", "db"],
  ...["mp3", "wav", "flac", "m4a", "aac", "ogg", "opus", "mp4", "mov", "m4v", "webm", "mkv", "avi"],
  ...["woff", "woff2", "ttf", "otf"],
];

// ── Markdown files ────────────────────────────────────────

// ── tool steps ────────────────────────────────────────────

/** The file a Read / Edit / Write / MultiEdit / NotebookEdit step works on (Codex's file changes come as Edit), and the line Read starts at. */
export function toolFile(name: string | undefined, input: unknown): { path: string; line?: number } | null {
  if (!name || !/^(Read|Edit|Write|MultiEdit|NotebookEdit)$/.test(name)) return null;
  const inp = (input ?? {}) as Record<string, unknown>;
  const p = [inp.file_path, inp.notebook_path, inp.path].find((v) => typeof v === "string" && v.trim()) as string | undefined;
  if (!p) return null;
  const off = Number(inp.offset);
  return { path: p.trim(), ...(name === "Read" && Number.isFinite(off) && off > 1 ? { line: Math.floor(off) } : {}) };
}
