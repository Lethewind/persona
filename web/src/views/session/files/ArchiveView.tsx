// Read-only archive browser and single-entry preview (docs/protocol/protocol.md "File preview", #23801).
// Loaded lazily from FileView / FileBrowserPanel only when an archive is opened and the hub advertises `file_archive`.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, isAbort } from "../../../lib/api";
import { downloadHubFile, fetchWithAuth, useSignedURL } from "../../../lib/url-sign";
import { ModuleFilePreview } from "../../../core/ModuleFilePreview";
import {
  extOf,
  type FileContent,
} from "../../../lib/files";
import { markdownChunks, simplifyHTML } from "../../../lib/markdown-doc";
import {
  columns,
  prettyJSON,
  splitLines,
  viewKind,
} from "../../../lib/file-panels";
import { extendStates, languageOf, lexLine, type Lang, type LexState } from "../../../lib/files-syntax";
import { bytes } from "../../../lib/format";
import { parseNotebook } from "../../../lib/notebook";
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { NARROW, useMedia } from "../../../lib/viewport";
import { Button, cx, IconButton, Loading, Menu, useMenu } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Markdown } from "../../../ui/Markdown";
import { currentLanguage, formatNumber, t } from "../../../i18n";
import {
  FILE_ARCHIVE_ENTRY_DOWNLOAD,
  FILE_ARCHIVE_FILTER,
  projectFilePreviewToolbar,
} from "./file-preview-toolbar-placements";
import {
  allFolderPaths,
  ARCHIVE_TEXT_PREVIEW_MAX,
  archiveEntryKind,
  archiveEntryURL,
  archiveErrorCopy,
  archiveListPath,
  archiveTreeCounts,
  buildArchiveTree,
  decodePreviewText,
  defaultExpandedPaths,
  flattenArchiveTree,
  formatArchiveTime,
  type ArchiveListing,
  type ArchiveTreeNode,
} from "./archive";
import { TOKEN_CLASS } from "./file-data";
import { ImageView } from "./FileView";
import { HtmlPreview } from "./HtmlPreview";
import { NotebookView } from "./NotebookView";
import { Empty, FileGlyph, Segmented, useStoredFlag, useWindow } from "./parts";
import { CODE_WRAP_KEY, useWrappedWindow, WRAP_DIRECT_LIMIT } from "./code-wrap";
import { SheetLoader } from "./SheetLoader";

const ROW_H = 38;
const CODE_LH = 20;
const CODE_PAD = 8;
const MAX_LINE = 4000;
const COLOR_LINES = 50_000;
const PRETTY_BYTES = 4 << 20;

export interface ArchiveViewProps {
  mid: string;
  cwd?: string;
  file: FileContent;
  onDownload: () => void;
  fallback: React.ReactNode;
}

type ListState =
  | { kind: "loading" }
  | { kind: "fallback" }
  | { kind: "error"; err: unknown }
  | { kind: "ready"; listing: ArchiveListing; roots: ArchiveTreeNode[] };

function triggerBrowserDownload(url: string, filename: string) {
  void downloadHubFile(url, filename).catch(() => {});
}

export function ArchiveView({ mid, cwd, file, onDownload, fallback }: ArchiveViewProps) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const toolbarPlacement = useMemo(
    () => projectFilePreviewToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const archiveFilterVis = toolbarPlacement.archiveFilter;
  const archiveDownloadVis = toolbarPlacement.archiveEntryDownload;
  const [state, setState] = useState<ListState>({ kind: "loading" });
  const [reloadTick, setReloadTick] = useState(0);
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set());
  const [filter, setFilter] = useState("");
  const [filterOpen, setFilterOpen] = useState(false);
  const [selected, setSelected] = useState<ArchiveTreeNode | null>(null);
  const scroller = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const ac = new AbortController();
    setState({ kind: "loading" });
    setSelected(null);
    setFilter("");
    api<ArchiveListing>(archiveListPath(mid, file.path, cwd), { signal: ac.signal })
      .then((listing) => {
        if (ac.signal.aborted) return;
        const roots = buildArchiveTree(listing.entries ?? []);
        setExpanded(defaultExpandedPaths(roots));
        setState({ kind: "ready", listing, roots });
      })
      .catch((err) => {
        if (isAbort(err) || ac.signal.aborted) return;
        const copy = archiveErrorCopy(err, "list");
        if (copy.fallbackToDownload) {
          setState({ kind: "fallback" });
          return;
        }
        setState({ kind: "error", err });
      });
    return () => ac.abort();
  }, [mid, file.path, cwd, reloadTick]);

  const roots = state.kind === "ready" ? state.roots : [];
  const counts = useMemo(() => archiveTreeCounts(roots), [roots]);
  const allFolders = useMemo(() => (counts.folders > 0 ? allFolderPaths(roots) : null), [counts, roots]);
  const visibleRows = useMemo(() => flattenArchiveTree(roots, expanded, filter), [roots, expanded, filter]);
  const [winStart, winEnd] = useWindow(scroller, visibleRows.length, ROW_H, 0);

  const toggleDir = useCallback((dirPath: string) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(dirPath)) next.delete(dirPath);
      else next.add(dirPath);
      return next;
    });
  }, []);

  if (state.kind === "fallback") return <>{fallback}</>;

  if (state.kind === "loading") {
    return (
      <div className="flex flex-1 items-center justify-center">
        <Loading label={t("session-files-archiveview.reading")} />
      </div>
    );
  }

  if (state.kind === "error") {
    const copy = archiveErrorCopy(state.err, "list");
    return (
      <Empty
        icon={copy.icon}
        title={copy.title}
        detail={copy.detail}
        action={
          <div className="flex flex-wrap items-center justify-center gap-2">
            {copy.retryable && (
              // retries failed archive listing
              <Button icon="retry" onClick={() => setReloadTick((n) => n + 1)}>
                {copy.reload ? t("session-files-archiveview.reload") : t("session-files-archiveview.retry")}
              </Button>
            )}
            {/* fallback download of archive file */}
            <Button icon="arrowDown" onClick={onDownload}>
              {t("session-files-archiveview.download_archive")}
            </Button>
          </div>
        }
      />
    );
  }

  const { listing } = state;

  if (selected) {
    return (
      <ArchiveEntryPreview
        mid={mid}
        cwd={cwd}
        listing={listing}
        entry={selected}
        onBack={() => setSelected(null)}
        onReloadArchive={() => {
          setSelected(null);
          setReloadTick((n) => n + 1);
        }}
        onDownloadArchive={onDownload}
        downloadVisibility={archiveDownloadVis}
      />
    );
  }

  const unsafeCount = listing.unsafe_entries ?? 0;
  if (roots.length === 0) {
    return (
      <Empty
        icon="archive"
        title={t("session-files-archiveview.empty_title")}
        detail={
          unsafeCount > 0
            ? t("session-files-archiveview.unsafe_skipped", { count: unsafeCount, n: formatNumber(unsafeCount) })
            : t("session-files-archiveview.empty_detail")
        }
        action={
          // fallback download for empty archive
          <Button icon="arrowDown" onClick={onDownload}>
            {t("session-files-archiveview.download_archive")}
          </Button>
        }
      />
    );
  }

  const allOpen = allFolders ? expanded.size >= allFolders.size : false;
  const showFilter = ((listing.entries?.length ?? 0) > 15 || filter.length > 0) && archiveFilterVis !== "hidden";

  // One for all the rows of a draw, not kept longer: a format keeps the time zone it was built in.
  const timeFormat = new Intl.DateTimeFormat(currentLanguage(), { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" });
  const rows: React.ReactNode[] = [];
  for (let i = winStart; i < winEnd; i++) {
    const node = visibleRows[i];
    const isExpanded = node.isDir && (filter.trim().length > 0 || expanded.has(node.path));
    const tooLarge = !node.isDir && !node.symlink && !node.encrypted && node.sizeKnown && listing.max_entry_bytes > 0 && node.size > listing.max_entry_bytes;
    const readable = !node.isDir && !node.symlink && !node.encrypted && !tooLarge;
    const downloadUrl = readable
      ? archiveEntryURL(mid, listing.path, node.path, cwd, { revision: listing.revision })
      : "";
    const rowTitle = node.symlink
      ? node.linkTarget
        ? `${t("session-files-archiveview.symlink_hint")} (${t("session-files-archiveview.symlink_target", { target: node.linkTarget })})`
        : t("session-files-archiveview.symlink_hint")
      : node.encrypted
        ? t("session-files-archiveview.encrypted_entry_hint")
        : tooLarge
          ? t("session-files-archiveview.too_large_entry_hint", { max: bytes(listing.max_entry_bytes) })
          : node.path;
    const sizeTitle = node.compressedSize !== undefined
      ? t("session-files-archiveview.compressed_size", { size: bytes(node.compressedSize) })
      : undefined;

    rows.push(
      <div
        key={node.path}
        data-archive-row={node.path}
        style={{ height: ROW_H }}
        className="group/arow flex items-center border-b border-line/50 px-3 text-tree-row text-ink transition-colors hover:bg-hover"
      >
        {/* archive tree directory toggle or entry preview activation */}
        <button
          type="button"
          onClick={() => {
            if (node.isDir) toggleDir(node.path);
            else if (readable) setSelected(node);
          }}
          disabled={!node.isDir && !readable}
          aria-expanded={node.isDir ? isExpanded : undefined}
          title={rowTitle}
          style={{ paddingLeft: node.depth * 16 }}
          className={cx(
            "flex h-full min-w-0 flex-1 items-center gap-2 text-left",
            !node.isDir && !readable ? "cursor-default opacity-70" : "cursor-pointer",
          )}
        >
          <span className="flex size-4 shrink-0 items-center justify-center text-ink-3">
            {node.isDir ? (
              <Icon name={isExpanded ? "chevron" : "chevronRight"} size={13} />
            ) : null}
          </span>
          {node.encrypted ? (
            <Icon name="lock" size={15} className="shrink-0 text-orange" />
          ) : (
            <FileGlyph name={node.name} dir={node.isDir} />
          )}
          <span className={cx("min-w-0 truncate", node.isDir && "font-medium")}>{node.name}</span>
          {node.isDir && (
            <span className="hidden shrink-0 text-submeta text-ink-3 tabular-nums @md:inline">
              {t("session-files-archiveview.items", { count: node.childCount, n: formatNumber(node.childCount) })}
            </span>
          )}
          {node.symlink && (
            <span className="shrink-0 rounded bg-field px-1.5 py-0.5 text-submeta text-ink-3">
              {t("session-files-archiveview.badge_symlink")}
            </span>
          )}
          {node.encrypted && (
            <span className="shrink-0 rounded bg-orange-tint px-1.5 py-0.5 text-submeta text-orange">
              {t("session-files-archiveview.badge_encrypted")}
            </span>
          )}
          {tooLarge && (
            <span className="shrink-0 rounded bg-field px-1.5 py-0.5 text-submeta text-ink-3">
              {t("session-files-archiveview.badge_too_large")}
            </span>
          )}
        </button>

        <span
          title={sizeTitle}
          className="w-16 shrink-0 text-right text-submeta text-ink-3 tabular-nums @lg:w-20"
        >
          {node.isDir || node.symlink ? "—" : node.sizeKnown ? bytes(node.size) : "—"}
        </span>
        <span className="hidden w-36 shrink-0 pl-3 text-right text-submeta text-ink-3 tabular-nums @lg:inline">
          {formatArchiveTime(node.mtime, timeFormat)}
        </span>
        <span className="ml-2 flex w-7 shrink-0 items-center justify-end">
          {readable && archiveDownloadVis === "pinned" && (
            <span data-ui-placement={FILE_ARCHIVE_ENTRY_DOWNLOAD} className="inline-flex shrink-0 items-center">
              {/* projected core/files.archive-entry-download row action */}
              <IconButton
                icon="arrowDown"
                label={t("session-files-archiveview.download_entry")}
                onClick={(e) => {
                  e.stopPropagation();
                  triggerBrowserDownload(downloadUrl, node.name);
                }}
                iconSize={14}
              />
            </span>
          )}
        </span>
      </div>,
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col @container" data-testid="archive-view">
      <div className="flex min-h-9 shrink-0 flex-wrap items-center gap-x-2 gap-y-1.5 border-b border-line px-3 py-1.5 text-submeta text-ink-3">
        <span className="rounded bg-field px-1.5 py-0.5 font-mono font-medium uppercase text-ink-2">
          {listing.format}
        </span>
        <span className="whitespace-nowrap tabular-nums">
          {t("session-files-archiveview.files", { count: counts.files, n: formatNumber(counts.files) })}
        </span>
        {counts.folders > 0 && (
          <>
            <span>·</span>
            <span className="whitespace-nowrap tabular-nums">
              {t("session-files-archiveview.folders", { count: counts.folders, n: formatNumber(counts.folders) })}
            </span>
          </>
        )}
        <span>·</span>
        <span className="whitespace-nowrap tabular-nums">{bytes(listing.size)}</span>
        {unsafeCount > 0 && (
          <span className="text-orange">
            · {t("session-files-archiveview.unsafe_skipped", { count: unsafeCount, n: formatNumber(unsafeCount) })}
          </span>
        )}
        <div className="ml-auto flex items-center gap-1.5">
          {showFilter && (archiveFilterVis === "pinned" || filterOpen || filter.length > 0 ? (
            <input
              type="search"
              data-ui-placement={FILE_ARCHIVE_FILTER}
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              placeholder={t("session-files-archiveview.filter_placeholder")}
              aria-label={t("session-files-archiveview.filter_placeholder")}
              className="h-7 w-40 rounded-control border border-line bg-field px-2 text-label text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
            />
          ) : (
            <span data-ui-placement={FILE_ARCHIVE_FILTER} className="inline-flex shrink-0 items-center">
              {/* reveals tucked core/files.archive-filter search field */}
              <IconButton icon="search" label={t("session-files-archiveview.filter_placeholder")} onClick={() => setFilterOpen(true)} size={26} iconSize={13} />
            </span>
          ))}
          {allFolders && allFolders.size > 0 && !filter.trim() && (
            <Button
              onClick={() => setExpanded(allOpen ? new Set() : new Set(allFolders))}
            >
              {allOpen ? t("session-files-archiveview.collapse_all") : t("session-files-archiveview.expand_all")}
            </Button>
          )}
        </div>
      </div>

      <div className="flex h-8 shrink-0 items-center border-b border-line bg-surface px-3 text-submeta font-medium text-ink-3">
        <span className="min-w-0 flex-1 pl-6">{t("session-files-archiveview.col_name")}</span>
        <span className="w-16 shrink-0 text-right @lg:w-20">{t("session-files-archiveview.col_size")}</span>
        <span className="hidden w-36 shrink-0 pl-3 text-right @lg:inline">{t("session-files-archiveview.col_modified")}</span>
        <span className="ml-2 w-7 shrink-0" />
      </div>

      {visibleRows.length === 0 ? (
        <Empty
          icon="search"
          title={t("session-files-archiveview.no_matches")}
          detail={t("session-files-archiveview.no_matches_detail")}
          action={
            <Button onClick={() => setFilter("")}>
              {t("session-files-archiveview.clear_filter")}
            </Button>
          }
        />
      ) : (
        <div ref={scroller} className="min-h-0 flex-1 overflow-y-auto" data-testid="archive-tree">
          <div style={{ height: winStart * ROW_H }} />
          {rows}
          <div style={{ height: (visibleRows.length - winEnd) * ROW_H }} />
        </div>
      )}
    </div>
  );
}

// ── single-entry preview ──────────────────────────────────

type EntryLoadState =
  | { kind: "loading" }
  | { kind: "text"; text: string; mime: string; size: number }
  | { kind: "binary"; mime: string; size: number; tooLarge?: boolean }
  | { kind: "error"; err: unknown };

async function readBoundedResponse(
  res: Response,
  signal: AbortSignal,
  maxBytes: number,
): Promise<{ bytes: Uint8Array | null; tooLarge: boolean }> {
  const lenHeader = res.headers.get("Content-Length");
  if (lenHeader !== null && Number(lenHeader) > maxBytes) {
    await res.body?.cancel();
    return { bytes: null, tooLarge: true };
  }
  if (!res.body) {
    const ab = await res.arrayBuffer();
    if (ab.byteLength > maxBytes) return { bytes: null, tooLarge: true };
    return { bytes: new Uint8Array(ab), tooLarge: false };
  }
  const reader = res.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    for (;;) {
      signal.throwIfAborted();
      const { done, value } = await reader.read();
      if (done) break;
      if (!value) continue;
      total += value.byteLength;
      if (total > maxBytes) {
        await reader.cancel();
        return { bytes: null, tooLarge: true };
      }
      chunks.push(value);
    }
  } finally {
    reader.releaseLock();
  }
  const out = new Uint8Array(total);
  let offset = 0;
  for (const c of chunks) {
    out.set(c, offset);
    offset += c.byteLength;
  }
  return { bytes: out, tooLarge: false };
}

async function parseFetchApiError(res: Response): Promise<ApiError> {
  let raw = "";
  try {
    raw = (await res.text()).slice(0, 16 << 10);
  } catch {
    raw = "";
  }
  let body: Record<string, unknown> = {};
  let isJson = false;
  try {
    const parsed = raw ? JSON.parse(raw) : {};
    if (typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)) {
      body = parsed as Record<string, unknown>;
      isJson = true;
    }
  } catch {
    body = { error: /^\s*</.test(raw) ? "" : raw };
  }
  const msg = typeof body.error === "string" && body.error ? body.error : `HTTP ${res.status}`;
  return new ApiError(res.status, msg, body, isJson, res.headers.get("X-Request-Id") ?? undefined);
}

function ArchiveEntryPreview({
  mid,
  cwd,
  listing,
  entry,
  onBack,
  onReloadArchive,
  onDownloadArchive,
  downloadVisibility,
}: {
  mid: string;
  cwd?: string;
  listing: ArchiveListing;
  entry: ArchiveTreeNode;
  onBack: () => void;
  onReloadArchive: () => void;
  onDownloadArchive: () => void;
  downloadVisibility: "pinned" | "more" | "hidden";
}) {
  const entryMoreMenu = useMenu();
  const kind = useMemo(() => archiveEntryKind(entry.name, entry.mime), [entry.name, entry.mime]);
  const downloadUrl = useMemo(
    () => archiveEntryURL(mid, listing.path, entry.path, cwd, { revision: listing.revision }),
    [mid, listing.path, listing.revision, entry.path, cwd],
  );
  const inlineUrl = useMemo(
    () => archiveEntryURL(mid, listing.path, entry.path, cwd, { revision: listing.revision, inline: true }),
    [mid, listing.path, listing.revision, entry.path, cwd],
  );
  const signedInlineUrl = useSignedURL(kind === "pdf" || kind === "video" || kind === "audio" ? inlineUrl : undefined);
  const [load, setLoad] = useState<EntryLoadState>({ kind: "loading" });
  const [mode, setMode] = useState<"rendered" | "source">("rendered");
  const [retryTick, setRetryTick] = useState(0);

  const isSvg = extOf(entry.name) === "svg";
  const needsFetch = kind === "text_or_binary" || isSvg;

  useEffect(() => {
    setMode("rendered");
    if (!needsFetch) {
      setLoad({ kind: "binary", mime: entry.mime ?? "application/octet-stream", size: entry.size });
      return;
    }
    const ac = new AbortController();
    setLoad({ kind: "loading" });
    fetchWithAuth(downloadUrl, { signal: ac.signal })
      .then(async (res) => {
        if (!res.ok) throw await parseFetchApiError(res);
        const mime = res.headers.get("Content-Type")?.split(";")[0].trim() || entry.mime || "application/octet-stream";
        const { bytes: raw, tooLarge } = await readBoundedResponse(res, ac.signal, ARCHIVE_TEXT_PREVIEW_MAX);
        if (ac.signal.aborted) return;
        if (tooLarge || !raw) {
          setLoad({ kind: "binary", mime, size: entry.sizeKnown ? entry.size : ARCHIVE_TEXT_PREVIEW_MAX, tooLarge: true });
          return;
        }
        const text = decodePreviewText(raw);
        if (text !== null) {
          setLoad({ kind: "text", text, mime, size: raw.byteLength });
        } else {
          setLoad({ kind: "binary", mime, size: raw.byteLength });
        }
      })
      .catch((err) => {
        if (isAbort(err) || ac.signal.aborted) return;
        setLoad({ kind: "error", err });
      });
    return () => ac.abort();
  }, [downloadUrl, needsFetch, entry.mime, entry.size, entry.sizeKnown, retryTick]);

  const downloadEntry = useCallback(() => {
    triggerBrowserDownload(downloadUrl, entry.name);
  }, [downloadUrl, entry.name]);

  const entryFile: FileContent = useMemo(
    () => ({
      path: `${listing.path}#${entry.path}`,
      name: entry.name,
      size: load.kind === "text" || load.kind === "binary" ? load.size : entry.size,
      mime: load.kind === "text" || load.kind === "binary" ? load.mime : entry.mime,
      text: load.kind === "text" ? load.text : undefined,
      truncated: false,
      is_dir: false,
      stream: true,
      revision: listing.revision,
      download_url: downloadUrl,
    }),
    [listing.path, listing.revision, entry.path, entry.name, entry.size, entry.mime, load, downloadUrl],
  );

  const textViewKind = load.kind === "text" ? viewKind(entryFile) : null;
  const formattedJson = useMemo(() => {
    if (textViewKind !== "json" || load.kind !== "text") return null;
    if (load.text.length > PRETTY_BYTES) return null;
    return prettyJSON(load.text);
  }, [textViewKind, load]);
  const parsedNotebook = useMemo(() => {
    if (textViewKind !== "notebook" || load.kind !== "text") return null;
    try {
      return parseNotebook(load.text);
    } catch {
      return null;
    }
  }, [textViewKind, load]);

  const binaryFallback = (
    <Empty
      icon="read"
      title={load.kind === "binary" && load.tooLarge ? t("session-files-archiveview.text_too_large_title") : t("session-files-archiveview.binary_entry_title")}
      detail={
        load.kind === "binary" && load.tooLarge
          ? t("session-files-archiveview.text_too_large_detail")
          : `${entryFile.mime || t("session-files-fileview.binary_file")}${entry.sizeKnown ? ` · ${bytes(entry.size)}` : ""} · ${t("session-files-archiveview.binary_entry_detail")}`
      }
      action={
        // fallback download for binary archive entry with no preview
        <Button icon="arrowDown" onClick={downloadEntry}>
          {t("session-files-archiveview.download_entry")}
        </Button>
      }
    />
  );

  let body: React.ReactNode;
  if (load.kind === "error") {
    const copy = archiveErrorCopy(load.err, "entry");
    body = (
      <Empty
        icon={copy.icon}
        title={copy.title}
        detail={copy.detail}
        action={
          <div className="flex flex-wrap items-center justify-center gap-2">
            {copy.retryable && (
              // If the archive changed, reload its listing and clear the selection and filter. Otherwise retry this entry.
              <Button
                icon="retry"
                onClick={() => (copy.reload ? onReloadArchive() : setRetryTick((n) => n + 1))}
              >
                {copy.reload ? t("session-files-archiveview.reload") : t("session-files-archiveview.retry")}
              </Button>
            )}
            {/* fallback download of parent archive */}
            <Button icon="arrowDown" onClick={onDownloadArchive}>
              {t("session-files-archiveview.download_archive")}
            </Button>
          </div>
        }
      />
    );
  } else if (kind === "image" && !(isSvg && load.kind === "text" && mode === "source")) {
    const src = isSvg && load.kind === "text"
      ? `data:image/svg+xml;charset=utf-8,${encodeURIComponent(load.text)}`
      : inlineUrl;
    body = isSvg && load.kind === "loading" ? (
      <div className="flex flex-1 items-center justify-center">
        <Loading label={t("session-files-archiveview.reading_entry")} />
      </div>
    ) : (
      <ImageView file={entryFile} src={src} />
    );
  } else if (kind === "pdf") {
    body = signedInlineUrl ? (
      <iframe src={signedInlineUrl} title={entry.name} className="min-h-0 w-full flex-1 border-0 bg-inset" />
    ) : (
      <div className="flex flex-1 items-center justify-center">
        <Loading label={t("session-files-archiveview.reading_entry")} />
      </div>
    );
  } else if (kind === "video") {
    body = (
      <div className="selection-inverted flex min-h-0 flex-1 items-center justify-center overflow-auto bg-black/90 p-6">
        {signedInlineUrl ? <video controls src={signedInlineUrl} className="max-h-full max-w-full" /> : <Loading label={t("session-files-archiveview.reading_entry")} />}
      </div>
    );
  } else if (kind === "audio") {
    body = (
      <div className="flex min-h-0 flex-1 items-center justify-center overflow-auto bg-inset p-6">
        <div className="flex w-full max-w-[560px] flex-col items-center gap-4 rounded-card bg-surface p-6 shadow-hairline">
          <span className="flex size-16 items-center justify-center rounded-full bg-accent-tint text-accent-ink">
            <Icon name="play" size={26} />
          </span>
          <div className="max-w-full truncate text-meta font-medium text-ink">{entry.name}</div>
          {signedInlineUrl && <audio controls src={signedInlineUrl} className="w-full" />}
        </div>
      </div>
    );
  } else if (kind === "office" || kind === "workbook") {
    body = (
      <ModuleFilePreview key={entryFile.path} kind={kind} mid={mid} cwd={cwd} file={entryFile} onDownload={downloadEntry}>
        {binaryFallback}
      </ModuleFilePreview>
    );
  } else if (load.kind === "loading") {
    body = (
      <div className="flex flex-1 items-center justify-center">
        <Loading label={t("session-files-archiveview.reading_entry")} />
      </div>
    );
  } else if (load.kind === "binary") {
    body = binaryFallback;
  } else if (textViewKind === "markdown" && mode === "rendered") {
    body = <ArchiveMarkdownBody text={load.text} />;
  } else if (textViewKind === "html" && mode === "rendered") {
    body = <HtmlPreview html={load.text} title={entry.name} mid={mid} path={entryFile.path} />;
  } else if (textViewKind === "notebook" && parsedNotebook && mode === "rendered") {
    body = <NotebookView nb={parsedNotebook} />;
  } else if (textViewKind === "sheet" && mode === "rendered") {
    body = <SheetLoader file={entryFile} source={async () => ({ text: load.text, complete: true })} />;
  } else {
    const shown = textViewKind === "json" && mode === "rendered" && formattedJson !== null ? formattedJson : load.text;
    body = <ArchiveCodeBody name={entry.name} size={load.size} text={shown} />;
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-testid="archive-entry-preview">
      <div className="flex min-h-10 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 py-1.5">
        <Button icon="chevronLeft" onClick={onBack}>
          {t("session-files-archiveview.back_to_archive")}
        </Button>
        <div className="min-w-0 flex-1">
          <div className="truncate text-meta font-medium text-ink" title={entry.path}>
            {entry.path}
          </div>
          {entry.sizeKnown && (
            <div className="truncate text-submeta text-ink-3 tabular-nums">{bytes(entry.size)}</div>
          )}
        </div>
        {textViewKind === "markdown" && (
          <Segmented
            label={t("session-files-fileview.view_mode")}
            value={mode}
            onChange={setMode}
            options={[["rendered", t("session-files-fileview.mode_preview")], ["source", t("session-files-fileview.mode_source")]]}
          />
        )}
        {textViewKind === "json" && formattedJson !== null && (
          <Segmented
            label={t("session-files-fileview.view_mode")}
            value={mode}
            onChange={setMode}
            options={[["rendered", t("session-files-fileview.mode_formatted")], ["source", t("session-files-fileview.mode_raw")]]}
          />
        )}
        {textViewKind === "html" && (
          <Segmented
            label={t("session-files-fileview.view_mode")}
            value={mode}
            onChange={setMode}
            options={[["rendered", t("session-files-fileview.mode_preview")], ["source", t("session-files-fileview.mode_source")]]}
          />
        )}
        {textViewKind === "notebook" && parsedNotebook && (
          <Segmented
            label={t("session-files-fileview.view_mode")}
            value={mode}
            onChange={setMode}
            options={[["rendered", t("session-files-fileview.mode_notebook")], ["source", t("session-files-fileview.mode_source_file")]]}
          />
        )}
        {textViewKind === "sheet" && (
          <Segmented
            label={t("session-files-fileview.view_mode")}
            value={mode}
            onChange={setMode}
            options={[["rendered", t("session-files-fileview.mode_sheet")], ["source", t("session-files-fileview.mode_source_file")]]}
          />
        )}
        {isSvg && load.kind === "text" && (
          <Segmented
            label={t("session-files-fileview.view_mode")}
            value={mode}
            onChange={setMode}
            options={[["rendered", t("session-files-fileview.mode_image")], ["source", t("session-files-fileview.mode_source")]]}
          />
        )}
        {downloadVisibility === "pinned" && (
          <span data-ui-placement={FILE_ARCHIVE_ENTRY_DOWNLOAD} className="inline-flex shrink-0 items-center">
            {/* projected core/files.archive-entry-download header action */}
            <IconButton
              icon="arrowDown"
              label={t("session-files-archiveview.download_entry")}
              onClick={downloadEntry}
            />
          </span>
        )}
        {downloadVisibility === "more" && (
          <span data-ui-placement={FILE_ARCHIVE_ENTRY_DOWNLOAD} className="inline-flex shrink-0 items-center">
            {/* overflow trigger for tucked core/files.archive-entry-download */}
            <IconButton icon="more" label={t("session-files-fileview.more_actions")} onClick={entryMoreMenu.open} active={Boolean(entryMoreMenu.anchor)} />
            {entryMoreMenu.anchor && (
              // overflow menu for tucked core/files.archive-entry-download
              <Menu
                anchor={entryMoreMenu.anchor}
                onClose={entryMoreMenu.close}
                align="right"
                items={[
                  // projected core/files.archive-entry-download overflow row
                  { key: "download-entry", label: t("session-files-archiveview.download_entry"), icon: "arrowDown", onSelect: downloadEntry },
                ]}
              />
            )}
          </span>
        )}
      </div>
      <div className="flex min-h-0 flex-1 flex-col">{body}</div>
    </div>
  );
}

function ArchiveMarkdownBody({ text }: { text: string }) {
  const chunks = useMemo(() => markdownChunks(simplifyHTML(text)), [text]);
  return (
    <div className="min-h-0 flex-1 overflow-y-auto" data-testid="archive-entry-markdown">
      <div className="mx-auto flex max-w-[760px] flex-col gap-4 px-5 py-5 sm:px-7">
        {chunks.map((c, i) => (
          <div key={i} style={{ contentVisibility: "auto", containIntrinsicSize: "auto 480px" }}>
            <Markdown text={c} />
          </div>
        ))}
      </div>
    </div>
  );
}

function ArchiveCodeBody({ name, size, text }: { name: string; size: number; text: string }) {
  const lines = useMemo(() => splitLines(text), [text]);
  const lang = useMemo<Lang | null>(
    () => (lines.length <= COLOR_LINES ? languageOf(name, lines[0]) : null),
    [name, lines],
  );
  const states = useMemo<LexState[]>(() => [], [lang, text]);
  const width = useMemo(
    () => lines.reduce((m, l) => Math.max(m, l.length > MAX_LINE ? MAX_LINE + 1 : columns(l)), 0),
    [lines],
  );
  const digits = String(Math.max(lines.length, 9)).length;
  const scroller = useRef<HTMLDivElement>(null);
  const [wrapped, setWrapped] = useStoredFlag(CODE_WRAP_KEY, false);
  const wrappedWindowed = wrapped && lines.length > WRAP_DIRECT_LIMIT;
  const fixedWin = useWindow(scroller, wrapped ? 0 : lines.length, CODE_LH, CODE_PAD);
  const wrappedWin = useWrappedWindow(scroller, lines, {
    enabled: wrappedWindowed,
    digits,
    lineHeight: CODE_LH,
    pad: CODE_PAD,
    maxLine: MAX_LINE,
  });
  const start = wrapped ? (wrappedWindowed ? wrappedWin.start : 0) : fixedWin[0];
  const end = wrapped ? (wrappedWindowed ? wrappedWin.end : lines.length) : fixedWin[1];
  const topSpace = wrapped ? (wrappedWindowed ? wrappedWin.topSpace : 0) : start * CODE_LH;
  const bottomSpace = wrapped ? (wrappedWindowed ? wrappedWin.bottomSpace : 0) : (lines.length - end) * CODE_LH;
  if (lang) extendStates(lines, lang, states, end);

  const rows: React.ReactNode[] = [];
  for (let i = start; i < end; i++) {
    const raw = lines[i];
    const cut = raw.length > MAX_LINE;
    const shown = cut ? raw.slice(0, MAX_LINE) : raw;
    const tokens = lang ? lexLine(shown, lang, states[i] ?? null).tokens : [];
    const parts: React.ReactNode[] = [];
    let at = 0;
    for (const tok of tokens) {
      if (tok.from > at) parts.push(shown.slice(at, tok.from));
      parts.push(
        <span key={tok.from} className={TOKEN_CLASS[tok.kind]}>
          {shown.slice(tok.from, tok.to)}
        </span>,
      );
      at = tok.to;
    }
    if (at < shown.length) parts.push(shown.slice(at));
    rows.push(
      <div
        key={i}
        className={cx("flex", wrapped && "w-full min-w-0")}
        style={wrapped ? { minHeight: CODE_LH } : { height: CODE_LH }}
        data-line={i + 1}
      >
        <span
          className="sticky left-0 shrink-0 border-r border-line bg-inset pr-3 pl-3 text-right text-ink-3 tabular-nums select-none"
          style={{ width: `calc(${digits}ch + 25px)` }}
        >
          {i + 1}
        </span>
        <span className={wrapped ? "min-w-0 flex-1 pr-4 pl-3 whitespace-pre-wrap break-words text-ink" : "pr-6 pl-3 whitespace-pre text-ink"}>
          {parts}
          {cut && <span className="text-ink-3 select-none">{t("session-files-fileview.line_cut", { max: MAX_LINE })}</span>}
        </span>
      </div>,
    );
  }

  return (
    <>
      <div className="flex min-h-8 shrink-0 flex-wrap items-center gap-x-2 border-b border-line px-3 py-1 text-submeta text-ink-3">
        <span className="whitespace-nowrap tabular-nums">
          {t("session-files-fileview.lines", { count: lines.length, n: formatNumber(lines.length) })}
        </span>
        <span>·</span>
        <span className="whitespace-nowrap">{bytes(size)}</span>
        {lang?.id && (
          <>
            <span>·</span>
            <span className="whitespace-nowrap">{lang.id}</span>
          </>
        )}
        {/* local code-line wrap toggle inside archive entry viewer */}
        <button
          type="button"
          aria-label={t("ui-markdown.toggle_wrap")}
          title={t("ui-markdown.toggle_wrap")}
          aria-pressed={wrapped}
          data-code-wrap
          onClick={() => setWrapped((w) => !w)}
          className={cx(
            "touch-hit ml-auto inline-flex h-6 shrink-0 items-center gap-1 whitespace-nowrap rounded-chip px-1.5 text-submeta transition-colors duration-150",
            wrapped ? "bg-hover-2 text-ink" : "text-ink-3 hover:bg-hover-2 hover:text-ink focus-visible:text-ink",
          )}
        >
          <Icon name="wrap" size={12.5} />
          {t("ui-markdown.wrap")}
        </button>
      </div>
      {lines.length === 0 ? (
        <Empty icon="read" title={t("session-files-fileview.empty_file")} />
      ) : (
        <div
          ref={scroller}
          className="min-h-0 flex-1 overflow-auto bg-inset font-mono text-label"
          style={{ lineHeight: `${CODE_LH}px` }}
          data-testid="archive-entry-code"
          data-wrap={wrapped ? "true" : undefined}
        >
          <div
            className={wrapped ? "w-full min-w-0" : undefined}
            style={
              wrapped
                ? { paddingTop: CODE_PAD, paddingBottom: CODE_PAD }
                : { minWidth: `calc(${digits}ch + ${width}ch + 25px + 36px)`, paddingTop: CODE_PAD, paddingBottom: CODE_PAD }
            }
          >
            {topSpace > 0 && <div style={{ height: topSpace }} />}
            {rows}
            {bottomSpace > 0 && <div style={{ height: bottomSpace }} />}
          </div>
        </div>
      )}
    </>
  );
}
