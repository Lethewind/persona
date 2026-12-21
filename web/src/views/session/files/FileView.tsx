// The file viewer (docs/apple/ios.md "File viewer"): one file or folder on a machine, read through the hub. Markdown
// rendered (or its source), code with line numbers and a little coloring, JSON indented, images, PDFs, folders.
// Text files come a page (2 MB) at a time; only the lines on screen are rendered, so big files stay smooth.
import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState } from "react";
import { api, ApiError, enc, errorText, fileDownloadURL, fileThumbURL, isAbort } from "../../../lib/api";
import { downloadHubFile, isHubApiURL, signURL, useSignedURL } from "../../../lib/url-sign";
import { ModuleFilePreview } from "../../../core/ModuleFilePreview";
import {
  dirName,
  extOf,
  fileName,
  isMachineRef,
  joinPath,
  linkLine,
  resolveRef,
  type FileContent,
} from "../../../lib/files";
import { markdownChunks, simplifyHTML } from "../../../lib/markdown-doc";
import {
  base64Bytes,
  columns,
  prettyJSON,
  splitLines,
  viewKind,
} from "../../../lib/file-panels";
import { extendStates, languageOf, lexLine, type Lang, type LexState, type Token } from "../../../lib/files-syntax";
import { addCodeComment, commentKey, markedLines } from "../../../lib/comment-target";
import { codeQuote, rangeLabel, relativeTo, type MarkdownAnchor } from "../../../lib/comments";
import { useQuotes } from "../../../lib/drafts";
import { bytes, shortPath, WINDOWS_PATH } from "../../../lib/format";
import { Button, copyText, cx, IconButton, Loading, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Markdown } from "../../../ui/Markdown";
import { MarkdownFileLinks } from "../../../ui/markdown-context";
import { ImageViewer, type ViewerImage } from "../../chat/ImageViewer";
import { useImagePinch, viewTransform } from "./image-pinch";
import { PanelHeader, type PanelHeaderTitleButton } from "../../../ui/PanelHeader";
import { TOKEN_CLASS } from "./file-data";
import { GutterNumber, LineBox, useLinePick, type LinePick } from "./LineComment";
import { BackHeader, Empty, FileGlyph, Segmented, useStoredFlag, useWindow } from "./parts";
import { CODE_WRAP_KEY, firstVisibleCodeLine, scrollToCodeLine, useWrappedWindow, WRAP_DIRECT_LIMIT } from "./code-wrap";
import { HeaderActions, type HeaderAction } from "../../../ui/HeaderActions";
import type { MenuItem } from "../../../ui/menu-model";
import { parseNotebook } from "../../../lib/notebook";
import { HtmlPreview } from "./HtmlPreview";
import { FileSelection, type FileCommentTarget } from "./FileSelection";
import { MediaPlayer } from "../../../ui/Media";
import { NotebookView } from "./NotebookView";
import { SheetLoader } from "./SheetLoader";
import { editProblem, FileEdit } from "./FileEdit";
import { FILE_ARCHIVE_FEATURE, isArchiveFile } from "./archive";
import { FILE_WRITE_FEATURE } from "../../../lib/file-ops";
import { hubHas, useStore } from "../../../lib/store";
import { formatNumber, t } from "../../../i18n";
import { snapshotRevision } from "../../../lib/text-digest";
import { findMarkdownRange, revealMarkdownRange } from "./markdown-anchor";
import { keepSource, keepSpot, keptSource, keptSpot, type Spot } from "../../../lib/panel-memory";
import { takeVideoPlayback, usePanel } from "../../../lib/panel";
import { lazyOverlay } from "../../LazyOverlay";
import { defaultReviewTitle } from "../../../sharing/review-assets";
import { matchReviewSnapshotForFile } from "../../../sharing/review-file-match";
import { useReviewSnapshots } from "../../../sharing/review-unread";
import { FileExternalReviewsBanner } from "./FileExternalReviewsBanner";
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { NARROW, useMedia } from "../../../lib/viewport";
import {
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_DOWNLOAD,
  projectFileBrowserToolbar,
} from "./file-browser-toolbar-placements";
import {
  FILE_EDIT,
  FILE_PREVIEW_HISTORY,
  FILE_PREVIEW_RELOAD,
  FILE_PUBLISH_REVIEW,
  FILE_REVIEW_COMMENTS,
  FILE_VIEW_MODE,
  projectFilePreviewToolbar,
  type FileViewHeaderEntryID,
} from "./file-preview-toolbar-placements";

const ReviewShareDialog = lazyOverlay(() => import("../../../sharing/ReviewShareDialog").then((m) => m.default));

const LazyArchiveView = lazy(() => import("./ArchiveView").then((m) => ({ default: m.ArchiveView })));

const LH = 20; // px per code line
const PAD = 8; // px above the first line
const MAX_LINE = 4000; // longer lines (minified JS / JSON) are cut for display
const MAX_JSON = 24 << 20; // JSON is read whole up to this, then indented
const COLOR_LINES = 100_000;
const COLOR_BYTES = 8 << 20;
const PRETTY_BYTES = 8 << 20; // bigger JSON shows as read, not re-indented
const MAX_NOTEBOOK = 64 << 20; // a notebook is read whole up to this (its outputs' pictures are inside)
const MAX_HTML = 16 << 20; // an HTML page is read whole up to this to preview

// stream=1: a binary file comes described, its bytes from file/download by Range (docs/protocol/protocol.md "File preview"); an
// older hub ignores it and sends base64 as before.
export function fileURL(mid: string, path: string, cwd?: string, offset = 0) {
  return `/machines/${enc(mid)}/file?path=${enc(path)}&cwd=${enc(cwd ?? "")}${offset > 0 ? `&offset=${offset}` : ""}&stream=1`;
}

/** Where the browser can show a binary file itself (an image, a PDF): file/download inline, or the old base64. */
function inlineSrc(mid: string, f: FileContent, cwd?: string): string {
  if (typeof f.text === "string") return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(f.text)}`; // an SVG, read as text
  return f.stream ? fileDownloadURL(mid, f.path, cwd, { inline: true }) : `data:${f.mime};base64,${f.data ?? ""}`;
}

// ── loading ───────────────────────────────────────────────

export interface FileDoc {
  file: FileContent | null;
  error: string;
  /** The hub said the file, or a folder above it, is not on the computer (404 not_found, #18227). */
  missing: boolean;
  /** A later page proved that the file changed. Only reload can resume this read. */
  changed: boolean;
  /** A retryable continuation failure; already accepted pages remain available. */
  pageError: string;
  text: string;
  /** Where the next page starts; 0: no further page is available. */
  next: number;
  complete: boolean;
  loadingMore: boolean;
  more: () => Promise<boolean>;
  /** A bounded preview: a cap may return a prefix explicitly marked incomplete. Other failures reject. */
  read: (cap: number) => Promise<{ text: string; complete: boolean }>;
  /** Returns complete text, or rejects on change, failure, retirement or a read cap. */
  all: (cap?: number) => Promise<string>;
  reload: () => void;
}

export function useFileDoc(mid: string, path: string, cwd?: string): FileDoc {
  const [, bump] = useReducer((x: number) => x + 1, 0);
  const [reloads, setReloads] = useState(0);
  // Each identity/reload owns its pages and callbacks. An old all()/more() must never borrow a new document.
  const s = useMemo(() => ({
    mid, path, cwd, reloads,
    gen: 0, active: true, ac: null as AbortController | null, file: null as FileContent | null, pages: [] as string[], next: 0,
    pending: null as Promise<boolean> | null, complete: false, revision: "", changed: false, error: "", missing: false, pageError: "",
  }), [mid, path, cwd, reloads]);

  useEffect(() => {
    const gen = ++s.gen;
    s.active = true;
    const ac = new AbortController();
    s.ac = ac;
    api<FileContent>(fileURL(s.mid, s.path, s.cwd), { signal: ac.signal })
      .then((f) => {
        if (!s.active || gen !== s.gen) return;
        // Go omits an empty Text field. Only complete zero-byte text metadata can stand in for that missing field.
        const emptyText = f.text === undefined && f.size === 0 && !f.offset && !f.next && !f.truncated && !f.is_dir && !f.stream && f.data === undefined
          && (f.mime?.startsWith("text/") || /^application\/(?:[\w.-]+\+)?json(?:;|$)/.test(f.mime ?? ""));
        const file = emptyText ? { ...f, text: "" } : f;
        Object.assign(s, {
          file, pages: typeof file.text === "string" ? [file.text] : [], next: f.next ?? 0,
          revision: f.revision || "", complete: !f.next && !f.truncated,
        });
        bump();
      })
      .catch((e) => {
        if (!isAbort(e) && s.active && gen === s.gen) {
          s.error = errorText(e);
          s.missing = e instanceof ApiError && e.status === 404 && e.code === "not_found";
          bump();
        }
      });
    return () => {
      s.active = false;
      ++s.gen;
      ac.abort();
      if (s.ac === ac) s.ac = null;
    };
  }, [s]);

  const more = useCallback(async () => {
    if (!s.active || !s.file || s.changed || s.next <= 0 || s.pending) return false;
    const gen = s.gen;
    const offset = s.next;
    const signal = s.ac?.signal;
    s.pageError = "";
    s.pending = (async () => {
      try {
        const f = await api<FileContent>(fileURL(s.mid, s.path, s.cwd, offset), signal ? { signal } : undefined);
        if (!s.active || gen !== s.gen) return false;
        // Compare every known revision, including across legacy pages without one. Missing metadata is not proof
        // of equality: accept it for compatibility, but do not label the combined text with a verified revision.
        if (s.revision && f.revision && s.revision !== f.revision) {
          s.changed = true;
          return false;
        }
        const next = f.next ?? 0;
        if (typeof f.text !== "string" || (next > 0 && next <= offset) || (!next && f.truncated)) {
          throw new Error(t("session-files-fileview.read_incomplete"));
        }
        s.revision ||= f.revision || "";
        if (!f.revision && s.file?.revision) s.file = { ...s.file, revision: undefined };
        s.pages = [...s.pages, f.text];
        s.next = next;
        s.complete = next <= 0;
        return true;
      } catch (e) {
        if (!isAbort(e) && s.active && gen === s.gen) s.pageError = errorText(e);
        return false;
      } finally {
        if (s.active && gen === s.gen) {
          s.pending = null;
          bump();
        }
      }
    })();
    bump();
    return s.pending;
  }, [s]);

  const read = useCallback(async (cap: number) => {
    const gen = s.gen;
    const check = () => {
      if (!s.active || gen !== s.gen) throw new DOMException("aborted", "AbortError");
      if (s.changed) throw new Error(t("session-files-fileview.file_changed_detail"));
    };
    check();
    if (typeof s.file?.text !== "string") throw new Error(t("session-files-fileview.read_incomplete"));
    while (s.next > 0 && s.next < cap) {
      const accepted = await (s.pending ?? more()); // share the admitted page, including its failure
      check();
      if (!accepted) throw new Error(s.pageError || t("session-files-fileview.read_incomplete"));
    }
    check();
    if (!s.complete && s.next <= 0) throw new Error(t("session-files-fileview.read_incomplete"));
    return { text: s.pages.join(""), complete: s.complete };
  }, [more, s]);

  const all = useCallback(async (cap = 64 << 20) => {
    const gen = s.gen;
    const result = await read(cap);
    if (!s.active || gen !== s.gen) throw new DOMException("aborted", "AbortError");
    if (!result.complete) throw new Error(t("session-files-fileview.read_incomplete"));
    return result.text;
  }, [read, s]);

  const reload = useCallback(() => {
    s.active = false; // retire even a response delivered before React commits the reload
    ++s.gen;
    s.ac?.abort();
    s.ac = null;
    setReloads((n) => n + 1);
  }, [s]);
  const text = useMemo(() => s.pages.join(""), [s.pages]);
  return { file: s.file, error: s.error, missing: s.missing, changed: s.changed, pageError: s.pageError, text, next: s.next, complete: s.complete, loadingMore: !!s.pending, more, read, all, reload };
}

// ── the viewer ────────────────────────────────────────────

type Mode = "rendered" | "source";

/**
 * One file (or folder) with its header: back (in a stack) or the file's icon, the name and path, the Markdown / JSON
 * switch, copy path, download. `onOpenPath` opens another path it links to (a folder's entry, a Markdown link).
 */
export interface FileViewTitleTrigger {
  onClick: () => void;
  expanded: boolean;
  controls: string;
  buttonRef?: React.Ref<HTMLButtonElement>;
}

export function FileView({
  mid,
  sid,
  path,
  cwd,
  line,
  lineTo,
  markdown,
  leading,
  titleTrigger,
  readOnly,
  onBack,
  onClose,
  onOpenPath,
  onShowInFolder,
  onShowHistory,
  onMissing,
}: {
  mid: string;
  /** The session whose message box takes the comments made on this file's lines (else the box last used). */
  sid?: string;
  path: string;
  cwd?: string;
  line?: number;
  /** The last line of the range marked, when it is one. */
  lineTo?: number;
  markdown?: MarkdownAnchor;
  /** Optional leading control in the header (e.g. directory tree toggle in the File Workbench). */
  leading?: React.ReactNode;
  /** Optional interactive trigger on the file name/path title area (e.g. header file-tree popover). */
  titleTrigger?: FileViewTitleTrigger;
  /** Suppresses edit, Show in Files, and line comments while keeping reads and downloads available. */
  readOnly?: boolean;
  onBack?: () => void;
  onClose: () => void;
  onOpenPath: (path: string, line?: number) => void;
  /** Show in Files (#5827): the Files panel at the file's folder with the file marked. */
  onShowInFolder?: (path: string) => void;
  /** Optional file history handler for `core/files.preview-history`. */
  onShowHistory?: () => void;
  /** The file is not on the computer: the caller shows something else instead of a page saying so. */
  onMissing?: () => void;
}) {
  const doc = useFileDoc(mid, path, cwd);
  const f = doc.file;
  const kind = f ? viewKind(f) : null;
  // Where the file was asked for: a path the conversation gave relative is in its folder.
  const askedAt = !cwd || /^[/~]/.test(path) || WINDOWS_PATH.test(path) ? path : joinPath(cwd, path);
  // Preview or Source as last chosen for this file, kept in this browser (lib/panel-memory.ts, #25359); a line asked for is
  // in the source, an anchor in the preview. Scoped to the navigation target so reusing FileView across prop updates resyncs immediately.
  const markdownKey = markdown ? `${markdown.path}\0${markdown.block.join(",")}\0${markdown.offset}\0${markdown.exact}\0${markdown.prefix}\0${markdown.suffix}` : "";
  const modeTarget = `${mid}\0${askedAt}\0${line ?? ""}\0${markdownKey}`;
  const defaultMode: Mode = line ? "source" : markdown ? "rendered" : keptSource(mid, askedAt) ? "source" : "rendered";
  const [modeState, setModeState] = useState<{ target: string; mode: Mode }>(() => ({ target: modeTarget, mode: defaultMode }));
  const mode: Mode = modeState.target === modeTarget ? modeState.mode : defaultMode;
  const setMode = (m: Mode) => {
    setModeState({ target: modeTarget, mode: m });
    keepSource(mid, askedAt, m === "source");
  };
  const keep = { mid, path: askedAt, view: mode };
  useEffect(() => {
    if (doc.missing) onMissing?.();
  }, [doc.missing, onMissing]);
  const fileScope = `${mid}\0${cwd ?? ""}\0${path}`;
  const [savingScope, setSavingScope] = useState<string | null>(null);
  const saving = savingScope === fileScope;
  const downloadGen = useRef(0);
  useEffect(() => () => { downloadGen.current += 1; }, [fileScope]);
  const features = useStore((s) => s.features);
  // Edit (#5829): text files up to 1 MB read whole, where the hub writes files
  const canWrite = !readOnly && hubHas(features, FILE_WRITE_FEATURE);
  const canPreviewArchive = hubHas(features, FILE_ARCHIVE_FEATURE);
  const isArchive = Boolean(f && kind === "binary" && isArchiveFile(f.name, f.mime));
  const [editingState, setEditingState] = useState<{ scope: string; open: boolean }>({ scope: fileScope, open: false });
  const editing = !readOnly && editingState.scope === fileScope && editingState.open;
  const setEditing = (open: boolean) => setEditingState({ scope: fileScope, open });
  const [reviewDialogState, setReviewDialogState] = useState<{
    scope: string;
    value: { mode: "publish" } | { mode: "manage"; reviewId: string } | null;
  }>({ scope: fileScope, value: null });
  const reviewDialog = reviewDialogState.scope === fileScope ? reviewDialogState.value : null;
  const setReviewDialog = (value: { mode: "publish" } | { mode: "manage"; reviewId: string } | null) =>
    setReviewDialogState({ scope: fileScope, value });
  const machineName = useStore((s) => s.machines.find((m) => m.id === mid)?.name);
  const reviewSnapshots = useReviewSnapshots();

  // JSON is indented from the whole text: read the rest first (as the app does), up to a cap.
  const cap = kind === "notebook" ? MAX_NOTEBOOK : kind === "html" ? MAX_HTML : MAX_JSON;
  const wantAll = (kind === "json" || kind === "notebook" || kind === "html") && doc.next > 0 && (f?.size ?? 0) <= cap;
  const { all } = doc;
  useEffect(() => {
    if (wantAll) void all(cap).catch(() => {}); // the document exposes change/failure recovery
  }, [wantAll, all, cap]);
  const notebook = useMemo(() => {
    if (kind !== "notebook" || doc.next > 0) return null;
    try {
      return { nb: parseNotebook(doc.text), error: "" };
    } catch (e) {
      return { nb: null, error: e instanceof Error ? e.message : String(e) };
    }
  }, [kind, doc.next, doc.text]);
  const json = useMemo(() => {
    if (kind !== "json" || doc.next > 0) return null;
    if (doc.text.length > PRETTY_BYTES) return { pretty: null, error: "", big: true };
    const pretty = prettyJSON(doc.text);
    if (pretty !== null) return { pretty, error: "" };
    try {
      JSON.parse(doc.text);
      return { pretty: null, error: "" };
    } catch (e) {
      return { pretty: null, error: e instanceof Error ? e.message : String(e) };
    }
  }, [kind, doc.next, doc.text]);

  const download = async () => {
    if (!f || doc.changed || saving) return;
    // A paged text file goes through file/download too: the pages read here may stop at a cap or a failed page, which
    // would save a truncated copy. Only a node that sends `revision` with stream=1 is known to serve file.chunk (both
    // are newer than paging); an older one would answer 409 node_outdated, so it keeps the Blob of the pages read.
    const pagedWhole = typeof f.data !== "string" && doc.next > 0 && !!f.revision;
    if (f.stream || pagedWhole) {
      // the hub sends it as an attachment, by Range: the browser saves it without holding it here
      void downloadHubFile(fileDownloadURL(mid, f.path, cwd), f.name || fileName(path)).catch(
        (e) => !isAbort(e) && toast(t("session-files-fileview.download_failed", { error: errorText(e) }), "error"),
      );
      return;
    }
    const gen = ++downloadGen.current;
    const scope = fileScope;
    setSavingScope(scope);
    try {
      const blob =
        typeof f.data === "string"
          ? new Blob([base64Bytes(f.data)], { type: f.mime || "application/octet-stream" })
          : new Blob([await doc.all()], { type: `${f.mime || "text/plain"};charset=utf-8` });
      if (downloadGen.current !== gen) return;
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = f.name || fileName(path);
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 30_000);
    } catch (e) {
      if (downloadGen.current === gen && !isAbort(e)) toast(t("session-files-fileview.download_failed", { error: errorText(e) }), "error");
    } finally {
      // Release this download's own scope even when a navigation changed the
      // generation: the scope guard below only clears the flag if it still
      // belongs to this download's file, so an obsolete in-flight download can
      // never leave the revisited file's control permanently disabled (#26598 P2).
      setSavingScope((cur) => (cur === scope ? null : cur));
    }
  };

  const name = f?.name || fileName(path);
  const full = f?.path || path;
  const comment = !readOnly && f && commentKey(mid, sid) ? { path: full, mid, sid, cwd } : undefined;
  const canPublishReview = !readOnly && kind === "markdown" && typeof doc.text === "string" && doc.text.trim().length > 0 && !doc.changed && !doc.missing && !doc.error;
  const markdownTitle = kind === "markdown" && typeof doc.text === "string" && doc.text.trim().length > 0
    ? defaultReviewTitle(doc.text, name)
    : name;
  const matchedReview = useMemo(
    () => (!readOnly && kind === "markdown" ? matchReviewSnapshotForFile(reviewSnapshots, { mid, path: full, markdownTitle }) : null),
    [readOnly, kind, reviewSnapshots, mid, full, markdownTitle],
  );
  const matchedUnread = Math.max(0, Number(matchedReview?.unread_comment_count) || 0);
  const where = kind === "directory" ? shortPath(full) : shortPath(dirName(full)) || full; // the name is the title
  // the Preview / Source switch, as this kind of file names its two views
  const views: [Mode, string][] | null =
    kind === "markdown" || kind === "html" ? [["rendered", t("session-files-fileview.mode_preview")], ["source", t("session-files-fileview.mode_source")]]
    : kind === "json" && json?.pretty != null ? [["rendered", t("session-files-fileview.mode_formatted")], ["source", t("session-files-fileview.mode_raw")]]
    : kind === "image" && typeof f?.text === "string" ? [["rendered", t("session-files-fileview.mode_image")], ["source", t("session-files-fileview.mode_source")]]
    : kind === "notebook" && notebook?.nb ? [["rendered", t("session-files-fileview.mode_notebook")], ["source", t("session-files-fileview.mode_source_file")]]
    : kind === "sheet" && typeof f?.text === "string" ? [["rendered", t("session-files-fileview.mode_sheet")], ["source", t("session-files-fileview.mode_source_file")]]
    : null;
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const toolbarPlacement = useMemo(
    () => projectFilePreviewToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const browserPlacement = useMemo(
    () => projectFileBrowserToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const problem = f ? editProblem(f, doc.next === 0) : null;
  const downloadLabel = saving ? t("session-files-fileview.downloading") : t("session-files-fileview.download");
  const governedActions: Record<FileViewHeaderEntryID, HeaderAction | null> = {
    [FILE_VIEW_MODE]: views ? {
      key: "view",
      node: (
        <span data-ui-placement={FILE_VIEW_MODE} className="inline-flex shrink-0 items-center">
          <Segmented label={t("session-files-fileview.view_mode")} value={mode} onChange={setMode} options={views} />
        </span>
      ),
      menu: views.map(([v, text]): MenuItem => ({ key: `view-${v}`, label: text, icon: v === "source" ? "code" : "eye", radio: true, checked: v === mode, onSelect: () => setMode(v) })),
    } : null,
    [FILE_EDIT]: canWrite && kind !== "directory" && kind !== "image" && f ? {
      key: "edit",
      node: (
        <span data-ui-placement={FILE_EDIT} className="inline-flex shrink-0 items-center">
          {/* projected file edit action */}
          <IconButton icon="pencil" label={problem ?? t("files-editor.edit")} onClick={() => setEditing(true)} disabled={problem !== null || doc.changed} />
        </span>
      ),
      menu: [
        // overflow row for the projected file edit action
        { key: "edit", label: t("files-editor.edit"), detail: problem ?? undefined, icon: "pencil" as const, disabled: problem !== null || doc.changed, onSelect: () => setEditing(true) },
      ],
    } : null,
    [FILE_REVIEW_COMMENTS]: matchedReview ? {
      key: "review-comments",
      node: (
        <span data-ui-placement={FILE_REVIEW_COMMENTS} className="inline-flex shrink-0 items-center">
          {/* projected review comments action */}
          <Button
            size="sm"
            tone={matchedUnread > 0 ? "primary" : "secondary"}
            icon="chat"
            onClick={() => setReviewDialog({ mode: "manage", reviewId: matchedReview.id })}
          >
            {t("review-sharing.file_comments_action", { count: matchedReview.comment_count })}
          </Button>
        </span>
      ),
      menu: [
        // overflow row for the projected review comments action
        { key: "review-comments", label: t("review-sharing.file_comments_action", { count: matchedReview.comment_count }), icon: "chat" as const, onSelect: () => setReviewDialog({ mode: "manage", reviewId: matchedReview.id }) },
      ],
    } : null,
    [FILE_PUBLISH_REVIEW]: canPublishReview ? {
      key: "publish-review",
      node: (
        <span data-ui-placement={FILE_PUBLISH_REVIEW} className="inline-flex shrink-0 items-center">
          {/* projected publish-review action */}
          <IconButton icon="external" label={t("review-sharing.action")} onClick={() => setReviewDialog({ mode: "publish" })} />
        </span>
      ),
      menu: [
        // overflow row for the projected publish-review action
        { key: "publish-review", label: t("review-sharing.action"), icon: "external" as const, onSelect: () => setReviewDialog({ mode: "publish" }) },
      ],
    } : null,
    [FILE_PREVIEW_RELOAD]: f ? {
      key: "preview-reload",
      node: (
        <span data-ui-placement={FILE_PREVIEW_RELOAD} className="inline-flex shrink-0 items-center">
          {/* projected preview reload action */}
          <IconButton icon="retry" label={t("session-files-fileview.reload")} onClick={doc.reload} />
        </span>
      ),
      menu: [
        // overflow row for the projected preview reload action
        { key: "preview-reload", label: t("session-files-fileview.reload"), icon: "retry" as const, onSelect: doc.reload },
      ],
    } : null,
    [FILE_PREVIEW_HISTORY]: onShowHistory && f ? {
      key: "preview-history",
      node: (
        <span data-ui-placement={FILE_PREVIEW_HISTORY} className="inline-flex shrink-0 items-center">
          {/* projected file history action */}
          <IconButton icon="history" label={t("session-files-fileview.file_history")} onClick={onShowHistory} />
        </span>
      ),
      menu: [
        // overflow row for the projected file history action
        { key: "preview-history", label: t("session-files-fileview.file_history"), icon: "history" as const, onSelect: onShowHistory },
      ],
    } : null,
  };
  const pinnedGoverned: HeaderAction[] = toolbarPlacement.pinned
    .map((id) => governedActions[id])
    .filter((item): item is HeaderAction => item !== null);
  const moreGoverned: MenuItem[] = toolbarPlacement.more.flatMap((id) => governedActions[id]?.menu ?? []);
  const copyPathVis = browserPlacement.visibility[FILE_BROWSER_COPY_PATH];
  const downloadVis = browserPlacement.visibility[FILE_BROWSER_DOWNLOAD];
  const copyPathMenu: MenuItem =
    // keeps path copying reachable in narrow headers or when tucked into More
    { key: "copy", label: t("session-files-fileview.copy_path"), icon: "copy", onSelect: () => copyText(f?.path || path) };
  const moreItems: MenuItem[] = [
    ...moreGoverned,
    ...(copyPathVis === "more" ? [copyPathMenu] : []),
  ];
  // the buttons fold into ⋯ from the end as the panel narrows, the switch last (ui/HeaderActions.tsx)
  const items: HeaderAction[] = [
    ...pinnedGoverned,
    ...(!readOnly && onShowInFolder && kind !== "directory" ? [{
      key: "folder",
      node:
        // reveals the current preview in the file browser
        <IconButton icon="folder" label={t("files-nav.show_in_files")} onClick={() => onShowInFolder(f?.path || path)} />,
      menu: [
        // preserves the file browser route in narrow headers
        { key: "folder", label: t("files-nav.show_in_files"), icon: "folder" as const, onSelect: () => onShowInFolder(f?.path || path) },
      ],
    }] : []),
    ...(copyPathVis === "pinned" ? [{
      key: "copy",
      node:
        // projected core/files.copy-path header action
        <IconButton icon="copy" label={t("session-files-fileview.copy_path")} onClick={() => copyText(f?.path || path)} />,
      menu: [copyPathMenu],
    }] : []),
    ...(kind !== "directory" && downloadVis !== "hidden" ? [{
      key: "download",
      node:
        // projected core/files.download preview action
        <IconButton icon="arrowDown" label={downloadLabel} onClick={download} disabled={!f || saving || doc.changed} />,
      menu: [
        // keeps file download reachable in narrow headers
        { key: "download", label: downloadLabel, icon: "arrowDown" as const, disabled: !f || saving || doc.changed, onSelect: () => void download() },
      ],
    }] : []),
  ];
  const actions = <HeaderActions items={items} menu={moreItems} label={t("session-files-fileview.more_actions")} />;

  let body: React.ReactNode;
  if (doc.changed) {
    body = <Empty icon="info" title={t("session-files-fileview.file_changed")} detail={t("session-files-fileview.file_changed_detail")}
      action={
        // reloads after the previewed file changes on disk
        <Button icon="retry" onClick={doc.reload}>{t("session-files-fileview.reload")}</Button>} />;
  } else if (doc.missing && onMissing) {
    body = null; // the caller shows something else
  } else if (doc.missing) {
    // A file that is gone (#18227): say so and where it was, with no Retry; trying again would not bring it back.
    body = <Empty icon="file" title={t("session-files-fileview.open_failed")}
      detail={<>{t("lib-file-ops.not_found")}<br />{machineName ?? mid} · {shortPath(askedAt)}</>} />;
  } else if (doc.error) {
    body = (
      <Empty
        icon="info"
        title={t("session-files-fileview.open_failed")}
        detail={doc.error}
        action={
          // retries the failed file preview
          <Button icon="retry" onClick={doc.reload}>
            {t("session-files-fileview.retry")}
          </Button>
        }
      />
    );
  } else if (!f || !kind) {
    body = (
      <div className="flex flex-1 items-center justify-center">
        <Loading label={t("session-files-fileview.reading")} />
      </div>
    );
  } else if (kind === "directory") {
    body = <FolderList file={f} onOpen={onOpenPath} />;
  } else if (kind === "image" && !(typeof f.text === "string" && mode === "source")) {
    body = <ImageView file={f} src={inlineSrc(mid, f, cwd)} fallback={/^image\/hei[cf]/.test(f.mime ?? "") || /\.(heic|heif)$/i.test(f.name) ? fileThumbURL(mid, f.path, cwd, 1024) : undefined} />;
  } else if (kind === "video" || kind === "audio") {
    body = <MediaView mid={mid} cwd={cwd} requestedPath={path} file={f} kind={kind} />;
  } else if (kind === "pdf") {
    body = <PdfView file={f} src={f.stream ? inlineSrc(mid, f, cwd) : ""} />;
  } else if (kind === "html" && mode === "rendered" && !(doc.next > 0 && !wantAll)) {
    body =
      doc.next > 0 ? (
        <div className="flex flex-1 items-center justify-center">
          <Loading label={t("session-files-fileview.reading_size", { size: bytes(f.size) })} />
        </div>
      ) : (
        <HtmlPreview html={doc.text} title={f.name} mid={mid} path={f.path} />
      );
  } else if (kind === "notebook" && mode === "rendered" && !notebook?.error && !(doc.next > 0 && !wantAll)) {
    body = notebook?.nb ? (
      <NotebookView nb={notebook.nb} />
    ) : (
      <div className="flex flex-1 items-center justify-center">
        <Loading label={t("session-files-fileview.reading_notebook", { size: bytes(f.size) })} />
      </div>
    );
  } else if (kind === "sheet" && mode === "rendered") {
    body = <SheetLoader file={f} source={doc.read} />;
  } else if (kind === "binary" || kind === "office" || kind === "workbook") {
    body = (
      <Empty
        icon="read"
        title={t("session-files-fileview.no_preview")}
        detail={`${f.mime || t("session-files-fileview.binary_file")} · ${bytes(f.size)}`}
        action={
          // downloads a file with no inline preview
          <Button icon="arrowDown" onClick={download} busy={saving}>
            {t("session-files-fileview.download")}
          </Button>
        }
      />
    );
    if (kind !== "binary") {
      body = <ModuleFilePreview key={f.path} kind={kind} mid={mid} cwd={cwd} file={f} onDownload={download}>{body}</ModuleFilePreview>;
    } else if (canPreviewArchive && isArchive) {
      body = (
        <Suspense fallback={<div className="flex flex-1 items-center justify-center"><Loading label={t("session-files-fileview.reading")} /></div>}>
          <LazyArchiveView key={f.path} mid={mid} cwd={cwd} file={f} onDownload={download} fallback={body} />
        </Suspense>
      );
    }
  } else if (kind === "markdown" && mode === "rendered") {
    body = <MarkdownView doc={doc} file={f} mid={mid} onOpenPath={onOpenPath} comment={comment} jump={markdown} keep={keep} />;
  } else {
    const shown = kind === "json" && mode === "rendered" && json?.pretty != null ? json.pretty : doc.text;
    const note =
      kind === "html" && doc.next > 0 && !wantAll
        ? t("session-files-fileview.page_too_big")
        : kind === "notebook" && notebook?.error
        ? t("session-files-fileview.notebook_error", { error: notebook.error })
        : kind === "notebook" && doc.next > 0 && !wantAll
          ? t("session-files-fileview.notebook_too_big")
          : kind === "json" && wantAll
        ? t("session-files-fileview.reading_whole", { read: bytes(doc.next), size: bytes(f.size) })
        : kind === "json" && doc.next > 0
          ? t("session-files-fileview.too_big_text")
          : json && "big" in json
            ? t("session-files-fileview.too_big_unformatted")
            : json?.error
              ? t("session-files-fileview.invalid_json", { error: json.error })
              : "";
    body = <CodeView key={mode} doc={doc} file={f} text={shown} line={line} lineTo={lineTo} note={note} where={{ mid, sid, cwd, readOnly }} source={shown === doc.text} keep={keep} />;
  }

  if (editing && canWrite && f) {
    return (
      <FileEdit
        mid={mid}
        cwd={cwd}
        file={f}
        text={doc.text}
        onDone={(changed) => {
          setEditing(false);
          if (changed) doc.reload();
        }}
      />
    );
  }

  const headerTitleButton: PanelHeaderTitleButton | undefined = titleTrigger
    ? {
        ...titleTrigger,
        label: t("files-tree.switchFileHint", { name }),
        title: t("files-tree.switchFile"),
        testId: "file-header-tree-trigger",
      }
    : undefined;

  return (
    <>
      {onBack ? (
        <BackHeader title={name} subtitle={where} leading={leading} titleButton={headerTitleButton} actions={actions} onBack={onBack} onClose={onClose} />
      ) : (
        <PanelHeader icon={kind === "directory" ? "folder" : kind === "image" ? "image" : isArchive ? "archive" : "read"} title={name} subtitle={where} leading={leading} titleButton={headerTitleButton} actions={actions} onClose={onClose} />
      )}
      <div className="flex min-h-0 flex-1 flex-col" key={fileScope}>
        {kind === "markdown" && matchedReview && matchedReview.comment_count > 0 && (
          <div className="mx-auto w-full max-w-[760px] px-5 pt-4 sm:px-7 shrink-0">
            <FileExternalReviewsBanner
              review={matchedReview}
              onManage={() => setReviewDialog({ mode: "manage", reviewId: matchedReview.id })}
            />
          </div>
        )}
        {doc.pageError && !doc.changed && (kind !== "sheet" || mode === "source") && <div role="alert" className="flex shrink-0 flex-wrap items-center gap-2 border-b border-line px-3 py-2 text-xs text-ink-2">
          <span className="min-w-0 flex-1">{t("session-files-fileview.more_failed", { error: doc.pageError })}</span>
          {/* retries loading the next part of the file */}
          <Button icon="retry" busy={doc.loadingMore} onClick={() => { if (wantAll) void all(cap).catch(() => {}); else void doc.more(); }}>{t("session-files-fileview.retry")}</Button>
        </div>}
        {markdown && f && kind !== "markdown" && <MarkdownJumpNotice />}
        {body}
      </div>
      {reviewDialog && f && (
        <ReviewShareDialog
          key={`${mid}/${sid ?? ""}/${full}/${reviewDialog.mode === "manage" ? reviewDialog.reviewId : "publish"}`}
          draft={
            reviewDialog.mode === "publish"
              ? {
                  markdown: doc.text,
                  mid,
                  sid,
                  cwd: dirName(full) || cwd,
                  itemId: full,
                  defaultTitle: name,
                  ...(matchedReview && matchedReview.source_item_id === full ? { supersedesSnapshotId: matchedReview.id } : {}),
                }
              : undefined
          }
          initialReviewId={reviewDialog.mode === "manage" ? reviewDialog.reviewId : undefined}
          onClose={() => setReviewDialog(null)}
        />
      )}
    </>
  );
}

// ── code ──────────────────────────────────────────────────

/** Where a view of a file keeps how far it was scrolled (lib/panel-memory.ts). */
type KeepAt = { mid: string; path: string; view: Mode };

/** Calls `save` a moment after the scrolling of `el` stops, and once more on the way out if it had not yet. `spot` reads
 *  where it is while the element is still on the page. */
function useKeepScroll(el: React.RefObject<HTMLDivElement | null>, keep: KeepAt | undefined, spot: (el: HTMLDivElement) => Spot | undefined, shown: boolean) {
  const read = useRef(spot);
  useEffect(() => {
    read.current = spot;
  });
  const { mid, path, view } = keep ?? {};
  useEffect(() => {
    const box = el.current;
    if (!box || !mid || !path || !view) return;
    let last: Spot | undefined;
    let frame = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const save = () => {
      timer = undefined;
      keepSpot(mid, path, view, last);
    };
    const onScroll = () => {
      if (frame) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        last = box.scrollTop > 0 ? read.current(box) : undefined;
        clearTimeout(timer);
        timer = setTimeout(save, 300);
      });
    };
    box.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      box.removeEventListener("scroll", onScroll);
      cancelAnimationFrame(frame);
      if (timer !== undefined) {
        clearTimeout(timer);
        save();
      }
    };
  }, [el, mid, path, view, shown]);
}

function CodeView({ doc, file, text, line, lineTo, note, where, source, keep }: { doc: FileDoc; file: FileContent; text: string; line?: number; lineTo?: number; note: string; where: { mid: string; sid?: string; cwd?: string; readOnly?: boolean }; source: boolean; keep?: KeepAt }) {
  const name = file.name;
  const lines = useMemo(() => splitLines(text), [text]);
  const lang = useMemo<Lang | null>(() => (text.length <= COLOR_BYTES && lines.length <= COLOR_LINES ? languageOf(name, lines[0]) : null), [name, text.length, lines]);
  const plainBecauseBig = !lang && (text.length > COLOR_BYTES || lines.length > COLOR_LINES) && languageOf(name, lines[0]) !== null;
  // The lexer's state at each line start, filled as far as the window has gone (a page appended keeps the lines before).
  const states = useMemo<LexState[]>(() => [], [lang, text]); // new text or language: start over
  const width = useMemo(() => lines.reduce((m, l) => Math.max(m, l.length > MAX_LINE ? MAX_LINE + 1 : columns(l)), 0), [lines]);
  const digits = String(Math.max(lines.length, 9)).length;
  const scroller = useRef<HTMLDivElement>(null);
  const [wrapped, setWrapped] = useStoredFlag(CODE_WRAP_KEY, false);
  const wrappedWindowed = wrapped && lines.length > WRAP_DIRECT_LIMIT;
  const fixedWin = useWindow(scroller, wrapped ? 0 : lines.length, LH, PAD);
  const {
    start: wrappedStart,
    end: wrappedEnd,
    topSpace: wrappedTop,
    bottomSpace: wrappedBottom,
    offsets: wrappedOffsets,
    focusLine: focusWrappedLine,
  } = useWrappedWindow(scroller, lines, {
    enabled: wrappedWindowed,
    digits,
    lineHeight: LH,
    pad: PAD,
    maxLine: MAX_LINE,
  });
  const start = wrapped ? (wrappedWindowed ? wrappedStart : 0) : fixedWin[0];
  const end = wrapped ? (wrappedWindowed ? wrappedEnd : lines.length) : fixedWin[1];
  const topSpace = wrapped ? (wrappedWindowed ? wrappedTop : 0) : start * LH;
  const bottomSpace = wrapped ? (wrappedWindowed ? wrappedBottom : 0) : (lines.length - end) * LH;
  if (lang) extendStates(lines, lang, states, end);

  const pendingJump = useRef<{ line: number; align: "top" | "third"; smooth?: boolean } | null>(null);
  const jumpTo = useCallback(
    (targetLine: number, align: "top" | "third", smooth?: boolean) => {
      const el = scroller.current;
      if (!el || lines.length === 0) return;
      const clamped = Math.max(1, Math.min(lines.length, targetLine));
      const exact = scrollToCodeLine(el, clamped, {
        wrapped,
        pad: PAD,
        lineHeight: LH,
        align,
        smooth,
        offsets: wrappedOffsets,
      });
      if (exact) {
        pendingJump.current = null;
      } else {
        pendingJump.current = { line: clamped, align, smooth };
        focusWrappedLine(clamped);
      }
    },
    [lines.length, wrapped, wrappedOffsets, focusWrappedLine],
  );

  // Open at a line: read on until it is there, then put it a third of the way down and mark it.
  const placed = useRef<number | null>(null);
  const { more, next, loadingMore, pageError } = doc;
  useEffect(() => {
    if (!line) {
      placed.current = null;
      return;
    }
    if (placed.current === line) return;
    if (line > lines.length && next > 0 && !loadingMore && !pageError) void more();
  }, [line, lines.length, next, loadingMore, pageError, more]);
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!line || placed.current === line || !el || line > lines.length) return;
    placed.current = line;
    jumpTo(line, "third");
  }, [line, lines.length, jumpTo]);

  // Opened without a line: back where it was last scrolled (its first line on screen), read on until that is there.
  const back = useRef(line || !keep ? 0 : (keptSpot(keep.mid, keep.path, keep.view)?.line ?? 0));
  useEffect(() => {
    if (back.current > lines.length && next > 0 && !loadingMore && !pageError) void more();
  }, [lines.length, next, loadingMore, pageError, more]);
  useLayoutEffect(() => {
    const el = scroller.current;
    const want = back.current;
    if (!want || !el || (want > lines.length && next > 0 && !pageError)) return;
    back.current = 0;
    jumpTo(Math.min(want, lines.length), "top");
  }, [lines.length, next, pageError, jumpTo]);

  // Refine pending jumps (after toggling wrap, or once a large wrapped file's window mounts the target row).
  useLayoutEffect(() => {
    const pending = pendingJump.current;
    const el = scroller.current;
    if (!pending || !el || lines.length === 0) return;
    const clamped = Math.max(1, Math.min(lines.length, pending.line));
    const exact = scrollToCodeLine(el, clamped, {
      wrapped,
      pad: PAD,
      lineHeight: LH,
      align: pending.align,
      smooth: pending.smooth,
      offsets: wrappedOffsets,
    });
    if (exact) {
      pendingJump.current = null;
      if (!wrapped) el.dispatchEvent(new Event("scroll"));
    } else if (wrappedWindowed) {
      focusWrappedLine(clamped);
    }
  }, [wrapped, wrappedWindowed, start, end, lines.length, wrappedOffsets, focusWrappedLine]);

  useKeepScroll(
    scroller,
    keep,
    (el) => ({ line: wrapped ? firstVisibleCodeLine(el, PAD, LH) : Math.floor(Math.max(0, el.scrollTop - PAD) / LH) + 1 }),
    lines.length > 0,
  );

  const toggleWrap = () => {
    const el = scroller.current;
    if (el && el.scrollTop > 0 && lines.length > 0) {
      const currentLine = wrapped
        ? firstVisibleCodeLine(el, PAD, LH)
        : Math.floor(Math.max(0, el.scrollTop - PAD) / LH) + 1;
      pendingJump.current = { line: Math.max(1, Math.min(lines.length, currentLine)), align: "top" };
    } else {
      pendingJump.current = null;
    }
    setWrapped((w) => !w);
  };

  // comments on lines (LineComment.tsx): the + in the gutter, the box under the code, the cards' numbers beside their lines
  const key = where.readOnly ? null : commentKey(where.mid, where.sid);
  const pick = useLinePick(Boolean(key));
  const quotes = useQuotes(key ?? "").list;
  const marked = useMemo(() => markedLines(quotes, (s) => !s.diff && s.path === file.path), [quotes, file.path]);
  const picked = pick.sweeping ?? pick.range;

  const notes = [note, file.truncated && !file.next ? t("session-files-fileview.truncated_start") : "", plainBecauseBig ? t("session-files-fileview.too_big_uncolored") : ""].filter(Boolean);
  const rows: React.ReactNode[] = [];
  for (let i = start; i < end; i++) {
    const raw = lines[i];
    const cut = raw.length > MAX_LINE;
    const shown = cut ? raw.slice(0, MAX_LINE) : raw;
    const tokens = lang ? lexLine(shown, lang, states[i] ?? null).tokens : [];
    const n = i + 1;
    rows.push(
      <CodeRow
        key={i}
        n={n}
        digits={digits}
        text={shown}
        tokens={tokens}
        cut={cut}
        wrapped={wrapped}
        mark={line !== undefined && n >= line && n <= (lineTo ?? line)}
        picked={Boolean(picked && n >= picked.from && n <= picked.to)}
        gutter={key ? { pick, marked: marked.get(n) } : undefined}
      />,
    );
  }

  return (
    <>
      <div className="flex min-h-8 shrink-0 flex-wrap items-center gap-x-2 gap-y-0.5 border-b border-line px-3 py-1 text-submeta text-ink-3">
        <span className="whitespace-nowrap tabular-nums">{t("session-files-fileview.lines", { count: lines.length, n: formatNumber(lines.length) })}</span>
        <span>·</span>
        <span className="whitespace-nowrap">{bytes(file.size)}</span>
        {lang?.id && (
          <>
            <span>·</span>
            <span className="whitespace-nowrap">{lang.id}</span>
          </>
        )}
        {notes.map((n) => (
          <span key={n} className="min-w-0 text-orange">
            {n}
          </span>
        ))}
        {/* toggles wrapping within the current code preview */}
        <button
          type="button"
          aria-label={t("ui-markdown.toggle_wrap")}
          title={t("ui-markdown.toggle_wrap")}
          aria-pressed={wrapped}
          data-code-wrap
          onClick={toggleWrap}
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
          style={{ lineHeight: `${LH}px` }}
          data-testid="file-code"
          data-wrap={wrapped ? "true" : undefined}
        >
          <div
            className={wrapped ? "w-full min-w-0" : undefined}
            style={
              wrapped
                ? { paddingTop: PAD, paddingBottom: PAD }
                : { minWidth: `calc(${digits}ch + ${width}ch + 25px + 36px)`, paddingTop: PAD, paddingBottom: PAD }
            }
          >
            {topSpace > 0 && <div style={{ height: topSpace }} />}
            {rows}
            {bottomSpace > 0 && <div style={{ height: bottomSpace }} />}
            {doc.next > 0 && <MoreButton doc={doc} file={file} />}
          </div>
        </div>
      )}
      {key && lines.length > 0 && <FileSelection view={scroller} file={{ path: file.path, ...where }} lines={lines} source={source} maxWidth={MAX_LINE} />}
      {key && pick.range && (
        <LineBox
          where={`${relativeTo(where.cwd, file.path)}:${rangeLabel(pick.range.from, pick.range.to)}`}
          anchor={pick.anchor}
          bounds={pick.bounds}
          onJumpToSource={
            pick.anchor
              ? undefined
              : () => {
                  if (pick.range) jumpTo(pick.range.from, "third", true);
                }
          }
          onCancel={pick.clear}
          onAdd={(body) => {
            const r = pick.range!;
            const quote = codeQuote({ file: relativeTo(where.cwd, file.path), path: file.path, from: r.from, to: r.to, lines: lines.slice(r.from - 1, r.to), lang: extOf(file.name), mid: where.mid, sid: where.sid, cwd: where.cwd });
            addCodeComment(key, quote, body);
            pick.clear();
          }}
        />
      )}
    </>
  );
}

const NO_PICK: LinePick = { range: null, anchor: null, bounds: null, sweeping: null, down: () => {}, enter: () => {}, clear: () => {} };

function CodeRow({ n, digits, text, tokens, cut, wrapped, mark, picked, gutter }: { n: number; digits: number; text: string; tokens: Token[]; cut: boolean; wrapped: boolean; mark: boolean; picked: boolean; gutter?: { pick: LinePick; marked?: number } }) {
  const parts: React.ReactNode[] = [];
  let at = 0;
  for (const t of tokens) {
    if (t.from > at) parts.push(text.slice(at, t.from));
    parts.push(
      <span key={t.from} className={TOKEN_CLASS[t.kind]}>
        {text.slice(t.from, t.to)}
      </span>,
    );
    at = t.to;
  }
  if (at < text.length) parts.push(text.slice(at));
  return (
    <div
      className={cx("group/row flex", wrapped && "w-full min-w-0", (mark || picked) && "bg-accent-tint")}
      style={wrapped ? { minHeight: LH } : { height: LH }}
      data-line={n}
    >
      <GutterNumber
        n={n}
        pick={gutter?.pick ?? NO_PICK}
        marked={gutter?.marked}
        enabled={Boolean(gutter)}
        className={cx("sticky left-0 shrink-0 border-r border-line pr-3 pl-3 text-right tabular-nums select-none", mark || picked ? "font-semibold text-accent-ink" : "bg-inset text-ink-3")}
        style={{ width: `calc(${digits}ch + 25px)`, ...(mark || picked ? { background: "linear-gradient(var(--accent-tint), var(--accent-tint)), var(--inset)" } : {}) }}
      />
      <span
        data-file-code-text
        className={wrapped ? "min-w-0 flex-1 pr-4 pl-3 whitespace-pre-wrap break-words text-ink" : "pr-6 pl-3 whitespace-pre text-ink"}
      >
        {parts}
        {cut && <span data-file-truncation-marker className="text-ink-3 select-none">{t("session-files-fileview.line_cut", { max: MAX_LINE })}</span>}
      </span>
    </div>
  );
}

function MoreButton({ doc, file }: { doc: FileDoc; file: FileContent }) {
  return (
    <div className="sticky left-0 flex w-full max-w-[100vw] items-center gap-3 px-3 pt-3 pb-2 font-sans">
      {/* reads more of the current file */}
      <Button icon="arrowDown" onClick={() => void doc.more()} busy={doc.loadingMore}>
        {t("session-files-fileview.load_more")}
      </Button>
      <span className="text-submeta whitespace-nowrap text-ink-3">
        {t("session-files-fileview.read_progress", { read: bytes(doc.next), size: bytes(file.size) })}
      </span>
    </div>
  );
}

// ── Markdown ──────────────────────────────────────────────

const images = new Map<string, Promise<string | null>>();

/** An image a Markdown file refers to, read from the same machine (cached for the page's life). */
function machineImage(mid: string, path: string): Promise<string | null> {
  const key = `${mid}\u0000${path}`;
  let p = images.get(key);
  if (!p) {
    if (images.size > 64) images.clear();
    p = api<FileContent>(fileURL(mid, path))
      .then((f) => (f.mime?.startsWith("image/") ? inlineSrc(mid, f) : null))
      .catch(() => null);
    images.set(key, p);
  }
  return p;
}

const MARKDOWN_JUMP_BYTES = 8 << 20;

function MarkdownJumpNotice() {
  return <div role="status" className="px-5 py-2 text-xs text-ink-2">{t("session-files-fileview.markdown_anchor_lost")}</div>;
}

const blocksOf = (el: HTMLElement) => el.querySelectorAll<HTMLElement>("[data-markdown-chunk]");

/** The rendered block at the top of `el` and how far into it `el` is scrolled (found by halves: a long file has many). */
function blockAt(el: HTMLElement): Spot | undefined {
  const blocks = blocksOf(el);
  if (!blocks.length) return undefined;
  const top = el.getBoundingClientRect().top;
  let lo = 0;
  let hi = blocks.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (blocks[mid].getBoundingClientRect().top <= top) lo = mid;
    else hi = mid - 1;
  }
  return { block: lo, offset: Math.max(0, Math.round(top - blocks[lo].getBoundingClientRect().top)) };
}

function MarkdownView({ doc, file, mid, onOpenPath, comment, jump, keep }: {
  doc: FileDoc; file: FileContent; mid: string; onOpenPath: (p: string, line?: number) => void; comment?: FileCommentTarget; jump?: MarkdownAnchor; keep?: KeepAt;
}) {
  const chunks = useMemo(() => markdownChunks(simplifyHTML(doc.text)), [doc.text]);
  const box = useRef<HTMLDivElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const { text, complete, next, all, pageError } = doc;
  const selection = useMemo(() => ({ root: box, text, complete, revision: file.revision }), [text, complete, file.revision]);
  const [lost, setLost] = useState(false);
  useLayoutEffect(() => {
    const root = box.current;
    const scroll = scroller.current;
    if (!jump || !root || !scroll) return;
    let active = true;
    let clear: (() => void) | undefined;
    const locate = (revision: string | undefined) => {
      if (!active) return;
      const sameFile = jump.mid === mid && jump.path === file.path;
      const range = sameFile ? findMarkdownRange(root, jump, revision, complete) : null;
      if (range) {
        clear = revealMarkdownRange(scroll, range);
        setLost(false);
      } else if (sameFile && next && file.size <= MARKDOWN_JUMP_BYTES && !pageError) {
        // A prefix cannot prove uniqueness; let the file's paged reader finish before matching again.
        void all(MARKDOWN_JUMP_BYTES).catch(() => { if (active) setLost(true); });
      } else {
        setLost(true);
      }
    };
    if (complete && jump.revision?.startsWith("sha256:")) void snapshotRevision(text).then(locate);
    else locate(file.revision);
    return () => { active = false; clear?.(); };
  }, [jump, mid, file.path, file.revision, file.size, text, complete, next, all, pageError]);

  // Opened without an anchor: back where it was last scrolled (the block at the top and how far into it), read on until
  // that block is there. The blocks lay out as they come into view (content-visibility), so it settles once more a frame
  // later.
  const back = useRef(jump || !keep ? undefined : keptSpot(keep.mid, keep.path, "rendered"));
  const { more, loadingMore } = doc;
  useLayoutEffect(() => {
    const el = scroller.current;
    const want = back.current;
    if (!want || !el) return;
    const block = want.block ?? 0;
    if (block >= chunks.length && next > 0 && !pageError) {
      if (!loadingMore) void more();
      return;
    }
    back.current = undefined;
    const go = () => {
      const blocks = blocksOf(el);
      const at = blocks[Math.min(block, blocks.length - 1)];
      if (at) el.scrollTop += at.getBoundingClientRect().top - el.getBoundingClientRect().top + (want.offset ?? 0);
    };
    go();
    const frame = requestAnimationFrame(go);
    return () => cancelAnimationFrame(frame);
  }, [chunks, next, pageError, loadingMore, more]);
  useKeepScroll(scroller, keep, blockAt, true);

  const base = dirName(file.path);
  const openFile = useCallback((ref: string) => {
    const path = resolveRef(base, ref);
    if (path) {
      const line = linkLine(ref);
      if (line) onOpenPath(path, line);
      else onOpenPath(path);
    }
  }, [base, onOpenPath]);

  // Relative images point at the machine, not at this page: swap them for the bytes read from there before paint.
  useLayoutEffect(() => {
    for (const img of box.current?.querySelectorAll("img") ?? []) {
      const src = img.getAttribute("src");
      if (!src || img.dataset.machine || !isMachineRef(src)) continue;
      const p = resolveRef(base, src);
      img.dataset.machine = p;
      img.removeAttribute("src");
      img.title = p;
      void machineImage(mid, p)
        .then((url) => (url ? signURL(url).catch(() => null) : null))
        .then((url) => {
          if (url && img.dataset.machine === p) img.src = url;
        });
    }
  }, [chunks, mid, base]);

  // Keep fragment links in the viewer.
  const click = (e: React.MouseEvent) => {
    const a = e.target instanceof Element ? e.target.closest("a") : null;
    if (a?.getAttribute("href")?.startsWith("#")) e.preventDefault();
  };

  return (
    <>
      {lost && <MarkdownJumpNotice />}
      <div ref={scroller} className="min-h-0 flex-1 overflow-y-auto" onClick={click} data-testid="file-markdown">
        {/* the column is the container its narrow look asks about (#25415, styles.css "file-md"): not the scroller, whose
            floating comment button would take it as its containing block */}
        <div className="@container/file-md mx-auto max-w-[760px]">
          <div className="flex flex-col gap-4 px-4 py-5 @min-[420px]/file-md:px-7">
            <div ref={box} className="contents">
              <MarkdownFileLinks.Provider value={openFile}>
                {chunks.map((c, i) => (
                  <div key={i} data-markdown-chunk style={{ contentVisibility: "auto", containIntrinsicSize: "auto 480px" }}>
                    <Markdown text={c} />
                  </div>
                ))}
              </MarkdownFileLinks.Provider>
            </div>
            {doc.next > 0 && (
              <div className="flex items-center gap-3 pt-2">
                {/* loads the next part of the Markdown preview */}
                <Button icon="arrowDown" onClick={() => void doc.more()} busy={doc.loadingMore}>
                  {t("session-files-fileview.load_more")}
                </Button>
                <span className="text-submeta whitespace-nowrap text-ink-3">
                  {t("session-files-fileview.read_progress", { read: bytes(doc.next), size: bytes(file.size) })}
                </span>
              </div>
            )}
          </div>
        </div>
        {comment && <FileSelection view={scroller} file={comment} markdown={selection} />}
      </div>
    </>
  );
}

// ── images, PDFs, folders ─────────────────────────────────

/**
 * An image; `fallback` is what to show when this browser cannot draw it (HEIC outside Safari): the picture the machine
 * draws for its thumbnail.
 */
export function ImageView({ file, src: original, fallback }: { file: FileContent; src: string; fallback?: string }) {
  const [dims, setDims] = useState<[number, number] | null>(null);
  const [big, setBig] = useState(false);
  const [stage, setStage] = useState<"original" | "fallback" | "failed">("original");
  const src = stage === "fallback" && fallback ? fallback : original;
  const signedSrc = useSignedURL(src);
  const failed = () => setStage((s) => (s === "original" && fallback ? "fallback" : "failed"));
  const canvas = useRef<HTMLDivElement>(null);
  const picture = useRef<HTMLImageElement>(null);
  // a trackpad pinch zooms the picture here, not the page (#23169)
  const pinch = useImagePinch(canvas, picture, src);
  if (stage === "failed")
    return <Empty icon="image" title={t("session-files-fileview.image_failed")} detail={t("session-files-fileview.image_failed_detail", { type: file.mime || t("session-files-fileview.image"), size: bytes(file.size) })} />;
  // A tiny image (an icon) is drawn bigger, pixel for pixel, so it can be seen.
  const scale = dims ? Math.max(1, Math.min(8, Math.floor(160 / Math.max(dims[0], dims[1])))) : 1;
  return (
    <>
      <div className="flex min-h-8 shrink-0 items-center gap-2 border-b border-line px-3 py-1.5 text-submeta whitespace-nowrap text-ink-3 tabular-nums">
        {dims && (
          <>
            <span>
              {dims[0]} × {dims[1]}
            </span>
            <span>·</span>
          </>
        )}
        <span>{bytes(file.size)}</span>
        <span>·</span>
        <span>{file.mime}</span>
        {stage === "fallback" && <span className="truncate">· {t("session-files-fileview.image_fallback")}</span>}
        {scale > 1 && <span className="ml-auto">{t("session-files-fileview.zoomed", { scale })}</span>}
      </div>
      <div
        ref={canvas}
        data-image-zoomed={pinch.zoomed || undefined}
        className={cx("flex min-h-0 flex-1 items-center justify-center p-6", pinch.zoomed ? "touch-none overflow-hidden" : "overflow-auto")}
        style={{ backgroundImage: "conic-gradient(var(--field) 25%, var(--inset) 0 50%, var(--field) 0 75%, var(--inset) 0)", backgroundSize: "20px 20px" }}
        {...pinch.handlers}
      >
        {/* opens the currently previewed image at full size */}
        <button
          type="button"
          // zoomed, a click ends a drag; at fit it opens the full-screen viewer as before
          onClick={() => !pinch.zoomed && setBig(true)}
          aria-label={t("session-files-fileview.view_large")}
          className={cx("max-h-full max-w-full", pinch.zoomed ? (pinch.dragging ? "cursor-grabbing" : "cursor-grab") : "cursor-zoom-in")}
        >
          {(!isHubApiURL(src) || signedSrc) && (
            <img
              ref={picture}
              src={signedSrc}
              alt={file.name}
              draggable={false}
              onLoad={(e) => setDims([e.currentTarget.naturalWidth, e.currentTarget.naturalHeight])}
              onError={failed}
              className="block max-h-full max-w-full origin-top-left shadow-hairline"
              style={{ ...(dims && scale > 1 ? { width: dims[0] * scale, imageRendering: "pixelated" as const } : {}), transform: viewTransform(pinch.view) }}
            />
          )}
        </button>
      </div>
      {big && <ImageViewer images={[viewerImage(file, src, stage === "fallback")]} start={0} onClose={() => setBig(false)} />}
    </>
  );
}

/**
 * What the viewer shows for an image file. On the fallback the picture is the PNG the machine drew (file/thumb), so "Download"
 * saves it as a .png with that type; the caption on top stays the file's own name.
 */
export function viewerImage(file: FileContent, src: string, fallback: boolean): ViewerImage {
  if (!fallback) return { id: file.path, src, mime: file.mime, label: file.name, name: file.name };
  return { id: file.path, src, mime: "image/png", label: file.name, name: `${file.name.replace(/\.[^.]+$/, "") || file.name}.png` };
}

/** A video or an audio file, playing from file/download by Range (or the old base64 when it is all there). */
function MediaView({ mid, cwd, requestedPath, file, kind }: { mid: string; cwd?: string; requestedPath: string; file: FileContent; kind: "video" | "audio" }) {
  const panel = usePanel();
  const playLinkedVideo = useCallback((video: HTMLVideoElement | null) => {
    // The panel keeps the clicked path, while file.path can have the node's home directory expanded.
    if (video && takeVideoPlayback(panel, mid, requestedPath)) {
      // A browser may refuse audible playback. Leave the native controls available.
      void video.play().catch(() => {});
    }
  }, [panel, mid, requestedPath]);
  if (!file.stream && file.truncated)
    return <Empty icon="info" title={t("session-files-fileview.hub_too_old_media")} detail={t("session-files-fileview.hub_too_old_media_detail", { size: bytes(file.size) })} />;
  return (
    <>
      <div className="flex min-h-8 shrink-0 items-center gap-2 border-b border-line px-3 py-1.5 text-submeta whitespace-nowrap text-ink-3 tabular-nums">
        <span>{bytes(file.size)}</span>
        <span>·</span>
        <span>{file.mime}</span>
      </div>
      <div className={cx("flex min-h-0 flex-1 items-center justify-center overflow-auto p-6", kind === "video" ? "selection-inverted bg-black/90" : "bg-inset")}>
        {kind === "video" ? <MediaPlayer mid={mid} path={file.path} cwd={cwd} kind="video" videoRef={playLinkedVideo} className="max-h-full max-w-full" /> : (
          <div className="flex w-full max-w-[560px] flex-col items-center gap-4 rounded-[16px] bg-surface p-6 shadow-hairline">
            <span className="flex size-16 items-center justify-center rounded-full bg-accent-tint text-accent-ink">
              <Icon name="play" size={26} />
            </span>
            <div className="max-w-full truncate text-[14px] font-medium text-ink">{file.name}</div>
            <MediaPlayer mid={mid} path={file.path} cwd={cwd} kind="audio" />
          </div>
        )}
      </div>
    </>
  );
}

/** A PDF in the browser's own viewer: straight from file/download (it reads by Range), or a blob of the old base64. */
function PdfView({ file, src }: { file: FileContent; src: string }) {
  const signedSrc = useSignedURL(src || undefined);
  const [blobUrl, setBlobUrl] = useState("");
  useEffect(() => {
    if (src) {
      setBlobUrl("");
      return;
    }
    const u = URL.createObjectURL(new Blob([base64Bytes(file.data ?? "")], { type: "application/pdf" }));
    setBlobUrl(u);
    return () => URL.revokeObjectURL(u);
  }, [file, src]);
  const url = src ? signedSrc : blobUrl;
  return url ? <iframe src={url} title={file.name} className="min-h-0 w-full flex-1 border-0 bg-inset" /> : null;
}

function FolderList({ file, onOpen }: { file: FileContent; onOpen: (p: string) => void }) {
  const entries = file.entries ?? [];
  if (!entries.length) return <Empty icon="folder" title={t("session-files-fileview.empty_folder")} />;
  return (
    <div className="min-h-0 flex-1 overflow-y-auto py-1">
      {entries.map((e) => {
        const dir = e.endsWith("/");
        const n = e.replace(/\/$/, "");
        return (
          // navigates to an entry within the previewed directory
          <button
            key={e}
            type="button"
            onClick={() => onOpen(joinPath(file.path, n))}
            className="flex h-10 w-full items-center gap-3 px-4 text-left text-meta text-ink transition-colors hover:bg-hover"
          >
            <FileGlyph name={n} dir={dir} />
            <span className="min-w-0 flex-1 truncate">{n}</span>
          </button>
        );
      })}
      {entries.length >= 500 && <p className="px-4 py-2 text-submeta text-ink-3">{t("session-files-fileview.folder_truncated")}</p>}
    </div>
  );
}
