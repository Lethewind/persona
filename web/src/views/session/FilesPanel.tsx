import { storedValue, storeValue } from "../../lib/compatibility";
// A folder of a computer (docs/apple/ios.md "Information architecture", iOS FilesPane): it starts at the session's folder
// (or `path`; the computer page: the home) and goes anywhere (#5827): Back, Forward, Up and the home beside a path bar that
// names every folder from the home or "/", Find for names under the folder shown, Info for an item's details and a
// symlink's target. Folders first with size, time and Git marks; hidden files off unless asked for. A file opens in the
// viewer inside the panel (back returns to the list where it was). On a wide screen the folder opens in place as a tree
// instead (files/FilesTree.tsx, Moshi's form; the menu switches back); either view refreshes itself while shown
// (lib/fs-live.ts). Both views change files too (files/FileOps.tsx, #4883): files dropped or chosen upload into the
// folder, and a row's menu (right click, its ⋯) downloads, renames, moves or moves it to the trash; "Select" picks several
// for one of those. Folders outside the home are read-only.
import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText, isAbort } from "../../lib/api";
import { t } from "../../i18n";
import type { MarkdownAnchor } from "../../lib/comments";
import { FILE_VIEWER_MIN, FILES_TREE_WIDTH_KEY, TREE_PANE_DEFAULT, TREE_PANE_MAX, TREE_PANE_MIN } from "../../lib/layout";
import { entryPayload, ENTRY_DRAG_TYPE } from "../../lib/entry-drag";
import { dirName, fileName, isImagePath, joinPath, type FsEntry, type FsListing, type GitStatus } from "../../lib/files";
import { aheadBehind, gitMark } from "../../lib/file-panels";
import { revealDirs } from "../../lib/files-tree";
import { historyBack, historyForward, historyGo, parentPath, pathSegments, writableHere, type FilesHistory } from "../../lib/files-nav";
import { hitFolder, hitName, nameEntries, searchNames, type NameHit } from "../../lib/files-find-name";
import { bytes, shortPath } from "../../lib/format";
import { When } from "../../ui/When";
import { openPanel, useSidePanelBack } from "../../lib/panel";
import { navigate } from "../../lib/router";
import { notePlace } from "../../lib/panel-memory";
import { FILE_MKDIR_FEATURE, FILE_WRITE_FEATURE } from "../../lib/file-ops";

/** New terminals take a folder (#5832). */
const PANE_CWD_FEATURE = "pane_cwd";
/** Whether the tree shows beside an open file on a wide panel ("1" / "0"; none: shown). */
export const WORKBENCH_TREE_KEY = "persona.files.workbenchTree";
/** A folder or file the computer says is not there (404 not_found, #18227). */
const gone = (e: unknown) => e instanceof ApiError && e.status === 404 && e.code === "not_found";
import { hubHas, useStore } from "../../lib/store";
import { useFsLive } from "../../lib/use-fs-live";
import { useBackStack } from "../../lib/back-stack";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { useSharedTranscript } from "../chat/transcript-share";
import { exchangeSteps, segments } from "../../lib/turns";
import { activityTint, fileActivity, type FileActivity } from "../../lib/file-activity";
import { treePathKey } from "../../lib/files-tree";
import { NARROW, useMedia } from "../../lib/viewport";
import { Button, copyText, cx, EASE, IconButton, Loading, Menu, toast, useMenu } from "../../ui/atoms";
import type { MenuAt, MenuItem } from "../../ui/menu-model";
import { Icon } from "../../ui/icons";
import { returnFocus, useEscapeClose } from "../../ui/overlay";
import { SearchField } from "../../ui/SearchField";
import { prefersReducedMotion, scrollBehavior } from "../../ui/stream/motion";
import { PanelHeader } from "../../ui/PanelHeader";
import { TreePaneSplitter, useResizableTreeWidth } from "../../ui/TreePaneSplitter";
import { HeaderActions, type HeaderAction } from "../../ui/HeaderActions";
import {
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_HIDDEN_FILES,
  FILE_BROWSER_NEW_FOLDER,
  FILE_BROWSER_NEW_TEXT,
  FILE_BROWSER_TOUCHED_ONLY,
  FILE_BROWSER_TREE,
  FILE_BROWSER_UPLOAD,
  projectFileBrowserToolbar,
  projectTouchedOnlyPlacement,
  type FileBrowserToolbarEntryID,
} from "./files/file-browser-toolbar-placements";
import { projectWorkspaceTabs, WORKSPACE_GIT } from "./files/workspace-tabs-placements";
import { FileInfoDialog } from "./files/FileInfo";
import { FILE_CHMOD_FEATURE, PermissionsDialog } from "./files/Permissions";
import { NewItemDialog, type NewKind } from "./files/NewItem";
import { FileView } from "./files/FileView";
import { ActivityDot } from "./activity-dot";
import { DropHint, dragHasFiles, RowCheck, rowClick, RowEnd, rowFrameProps, SelectionBar, useFileOps, type OpTarget, type RowOps } from "./files/FileOps";
import { FilesTree } from "./files/FilesTree";
import { Empty, FileGlyph, GitDot, GitBadge, useStoredFlag } from "./files/parts";

type Listed = { at: string; listing?: FsListing; error?: string };
type OpenFile = { path: string; line?: number; to?: number; markdown?: MarkdownAnchor };

const scopeKey = (a: string, b: string) => `${a}\u0000${b}`;

const NON_TEXT_INPUT = new Set(["checkbox", "radio", "button", "submit", "reset", "range", "file", "image", "color"]);

function isTextField(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  if (target instanceof HTMLInputElement) return !NON_TEXT_INPUT.has(target.type);
  if (target.closest("textarea, select")) return true;
  const ce = target.closest("[contenteditable]");
  return ce ? ce.getAttribute("contenteditable") !== "false" : Boolean((target as HTMLElement).isContentEditable);
}

export function FilesPanel({
  mid,
  sid,
  cwd,
  path,
  file,
  line,
  to,
  markdown,
  readOnly,
  highlight: marked,
  kept,
  onShowInFolder,
  onBrowse,
  onClose,
}: {
  mid: string;
  sid: string;
  cwd: string;
  path?: string;
  file?: string;
  line?: number;
  to?: number;
  markdown?: MarkdownAnchor;
  readOnly?: boolean;
  highlight?: string;
  /** `path` and `file` came back with the panel (lib/panel-memory.ts): one gone since falls back quietly, the file to
   *  its folder and the folder to the session's (#25359). */
  kept?: boolean;
  onShowInFolder?: (path: string) => void;
  onBrowse?: (path: string) => void;
  onClose: () => void;
}) {
  const backToPanel = useSidePanelBack();
  // Where it starts: `path` (a folder to open at) or the session's folder; Back / Forward walk what was shown since.
  const startDir = path || cwd;
  const historyScope = scopeKey(mid, startDir);
  const [historyState, setHistoryState] = useState<{ scope: string; value: FilesHistory }>(() => ({
    scope: historyScope,
    value: { current: startDir, back: [], forward: [] },
  }));
  const history = useMemo(
    () => (historyState.scope === historyScope ? historyState.value : { current: startDir, back: [], forward: [] }),
    [historyState, historyScope, startDir],
  );
  const setHistory = useCallback(
    (next: FilesHistory | ((h: FilesHistory) => FilesHistory)) =>
      setHistoryState((cur) => {
        const base = cur.scope === historyScope ? cur.value : { current: startDir, back: [], forward: [] };
        return { scope: historyScope, value: typeof next === "function" ? next(base) : next };
      }),
    [historyScope, startDir],
  );
  useEffect(() => setHistoryState({ scope: historyScope, value: { current: startDir, back: [], forward: [] } }), [historyScope, startDir]);
  const dir = history.current;
  const go = useCallback((p: string) => onBrowse ? onBrowse(p) : setHistory((h) => historyGo(h, p)), [onBrowse, setHistory]);
  const machine = useStore((s) => s.machines.find((m) => m.id === mid));
  const home = machine?.home;
  const [highlight, setHighlight] = useState(marked);
  useEffect(() => setHighlight(marked), [marked]); // the same panel asked to mark another file (Show in Files again)
  useEffect(() => {
    if (!highlight) return;
    const tm = setTimeout(() => setHighlight(undefined), 2500);
    return () => clearTimeout(tm);
  }, [highlight]);

  const [showHidden, setShowHidden] = useStoredFlag("persona.files.showHidden", false);
  // Filetree-style "only files this session touched". The placement entry defaults hidden upstream; the stored flag
  // keeps the on/off choice once the entry is exposed (owner placement or a future graduation).
  const [touchedOnly, setTouchedOnly] = useStoredFlag("persona.files.touchedOnly", false);
  // Live read/write/commit projection over the shared transcript: the same engine-agnostic Item stream the Changes
  // panel consumes, so the folder tree gets its tints without a second data source.
  const sharedTr = useSharedTranscript(mid, sid);
  const sessionActivity = useMemo(() => {
    if (!sharedTr) return new Map<string, FileActivity>();
    const steps = segments(sharedTr.items).flatMap((segment) => exchangeSteps(segment));
    return new Map(fileActivity(steps, cwd).files.map((file) => [treePathKey(file.path), file]));
  }, [sharedTr, cwd]);
  // The tree is the wide screens' view, the drill-in the narrow ones'; the menu's choice wins over both.
  const narrow = useMedia(NARROW);
  const [viewPref, setViewPref] = useState<"tree" | "drill" | null>(() => {
    const v = storedValue("persona.files.view");
    return v === "tree" || v === "drill" ? v : null;
  });
  const tree = (viewPref ?? (narrow ? "drill" : "tree")) === "tree";
  const chooseView = (v: "tree" | "drill") => {
    storeValue("persona.files.view", v);
    setViewPref(v);
  };
  const [listed, setListed] = useState<Record<string, Listed>>({});
  const [reloads, setReloads] = useState(0);
  const [dirTick, setDirTick] = useState(0); // the folder shown changed on the computer (drill-in view)
  const [gitTick, setGitTick] = useState(0); // the folder's Git status did
  const gitScope = scopeKey(mid, cwd);
  const [gitState, setGitState] = useState<{ scope: string; status: GitStatus | null }>({ scope: gitScope, status: null });
  const git = gitState.scope === gitScope ? gitState.status : null;
  const initialOpen = useMemo<OpenFile[]>(() => (file ? [{ path: file, line, to, markdown }] : []), [file, line, to, markdown]);
  const [openState, setOpenState] = useState<{ mid: string; files: OpenFile[] }>(() => ({ mid, files: initialOpen })); // files opened in the workbench, newest last
  const open = openState.mid === mid ? openState.files : initialOpen;
  const setOpen = useCallback(
    (next: OpenFile[] | ((o: OpenFile[]) => OpenFile[])) =>
      setOpenState((cur) => {
        const base = cur.mid === mid ? cur.files : initialOpen;
        return { mid, files: typeof next === "function" ? next(base) : next };
      }),
    [mid, initialOpen],
  );
  const [treePref, setTreePref] = useState<boolean | null>(null);
  // whether the tree shows beside a file on a wide panel, as last chosen there (kept in this browser, #25359); a narrow
  // panel's tree covers the file, so it starts hidden there whatever was chosen
  const [treeKept, setTreeKept] = useState<boolean | null>(() => {
    const v = storedValue(WORKBENCH_TREE_KEY);
    return v === "1" ? true : v === "0" ? false : null;
  });
  // Opening a picture starts with the tree hidden. Expanding it for that picture leaves the regular file preference intact.
  const [imageWithTree, setImageWithTree] = useState<OpenFile | null>(null);
  const [headerPopoverOpen, setHeaderPopoverOpen] = useState(false);
  const backBase = file && !kept ? 1 : 0;
  useBackStack(
    Math.max(0, open.length - backBase),
    (n) => {
      setHeaderPopoverOpen(false);
      setOpen((files) => files.slice(0, backBase + n));
    },
    narrow,
  );
  const headerPopoverId = useId();
  const headerTriggerRef = useRef<HTMLButtonElement>(null);
  const headerPopoverRef = useRef<HTMLDivElement>(null);
  const splitContainerRef = useRef<HTMLDivElement>(null);
  const [panelWidth, setPanelWidth] = useState<number | null>(null);
  useLayoutEffect(() => {
    const el = splitContainerRef.current;
    if (!el) return;
    const measure = () => {
      const w = el.getBoundingClientRect().width;
      if (w > 0) setPanelWidth(w);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const treePane = useResizableTreeWidth({
    storageKey: FILES_TREE_WIDTH_KEY,
    defaultWidth: TREE_PANE_DEFAULT,
    minWidth: TREE_PANE_MIN,
    maxWidth: TREE_PANE_MAX,
    minViewerWidth: FILE_VIEWER_MIN,
    containerRef: splitContainerRef,
  });
  // The tree sits beside a file only with room for it at its chosen width and the viewer at FILE_VIEWER_MIN (#25415);
  // without, the panel is a narrow one: the tree folds away while a file is open and lays over it when asked for.
  const compact = narrow || (panelWidth !== null && panelWidth < treePane.wanted + FILE_VIEWER_MIN);
  // where it is, kept when the page leaves the session so coming back opens it here again (#5150)
  useEffect(() => notePlace({ mid, sid, cwd }, { path: dir === cwd ? undefined : dir, file: open.at(-1)?.path }), [mid, sid, cwd, dir, open]);
  const newMenu = useMenu();
  const features = useStore((s) => s.features);
  const [newKind, setNewKind] = useState<NewKind | null>(null);
  const [info, setInfo] = useState<{ path: string; entry?: FsEntry } | null>(null);
  const [perm, setPerm] = useState<{ path: string; mode?: number } | null>(null);
  const [query, setQuery] = useState("");
  useEffect(() => setQuery(""), [dir]);

  const [selection, setSelection] = useState<{ scope: object; items: Map<string, OpTarget> } | null>(null);
  const [rowMenu, setRowMenu] = useState<{ scope: object; x: OpTarget; at: MenuAt; open: () => void } | null>(null);
  const [dropDir, setDropDir] = useState<string | null>(null);
  const prevMid = useRef(mid);
  useEffect(() => {
    if (prevMid.current === mid) return;
    prevMid.current = mid;
    setOpenState({ mid, files: initialOpen });
    setHeaderPopoverOpen(false);
    setNewKind(null);
    setInfo(null);
    setPerm(null);
    setDropDir(null);
  }, [mid, initialOpen]);
  const endSelect = useCallback(() => setSelection(null), []);
  useEffect(() => endSelect(), [dir, tree, endSelect]); // a selection is of the folder shown
  // Changing files: what changed is listed again (the live watch would too, a moment later), and a selection is done.
  const ops = useFileOps({
    mid,
    cwd,
    path: dir,
    workspace: JSON.stringify([startDir, path]),
    onChanged: () => {
      setReloads((n) => n + 1);
      endSelect();
    },
  });
  const selecting = selection?.scope === ops.scope;
  const selected = selecting ? selection.items : new Map<string, OpTarget>();
  const rowOps: RowOps = {
    selecting,
    isSelected: (p) => selected.has(p),
    toggle: (x) => {
      setSelection((before) => {
        const n = new Map(before?.scope === ops.scope ? before.items : []);
        if (n.has(x.path)) n.delete(x.path);
        else n.set(x.path, x);
        return { scope: ops.scope, items: n };
      });
    },
    menu: (x, at, open) => setRowMenu({ scope: ops.scope, x, at, open }),
  };
  const onSelectEscape = useCallback((e: { key: string; defaultPrevented: boolean; isComposing?: boolean; keyCode?: number; target: EventTarget | null; preventDefault(): void; stopPropagation(): void }) => {
    if (!selecting || e.key !== "Escape" || e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    const panel = splitContainerRef.current?.closest("[data-side-panel]");
    if (panel && getComputedStyle(panel).display === "none") return;
    if ([...document.querySelectorAll("[role=dialog],[role=menu],[role=alertdialog]")].some((el) => !el.closest("[data-closing],[inert]"))) return;
    if (isTextField(e.target)) return;
    e.preventDefault();
    e.stopPropagation();
    endSelect();
  }, [selecting, endSelect]);
  useEffect(() => {
    if (!selecting) return;
    addEventListener("keydown", onSelectEscape);
    return () => removeEventListener("keydown", onSelectEscape);
  }, [selecting, onSelectEscape]);

  const viewing = open[open.length - 1];
  const viewingImage = Boolean(viewing && isImagePath(viewing.path));
  const workbenchTreePref = viewingImage ? imageWithTree === viewing : (treePref ?? (compact ? null : treeKept));
  const setWorkbenchTree = (expanded: boolean) => {
    if (viewingImage) setImageWithTree(expanded ? viewing : null);
    else {
      setTreePref(expanded);
      if (!compact) {
        setTreeKept(expanded);
        try {
          storeValue(WORKBENCH_TREE_KEY, expanded ? "1" : "0");
        } catch {
          // storage refused: chosen for this panel only
        }
      }
    }
  };
  // a kept folder gone since: the session's folder instead
  const keptStart = kept && path && path !== cwd ? path : undefined;
  const startGone = useCallback(() => {
    if (keptStart) setHistory((h) => (h.current === keptStart ? { current: cwd, back: [], forward: [] } : h));
  }, [keptStart, cwd, setHistory]);
  const treeRoot = dir === "~" && home ? home : dir.startsWith("~/") && home ? home + dir.slice(1) : dir;
  const reveal = useMemo(() => revealDirs(treeRoot, viewing?.path), [treeRoot, viewing?.path]);

  useEffect(() => {
    if (readOnly || !dir || tree) return;
    const key = scopeKey(mid, dir);
    setListed((m) => {
      if (!m[key]?.error || m[key]?.listing) return m;
      const next = { ...m };
      delete next[key];
      return next;
    });
    const ac = new AbortController();
    api<FsListing>(`/machines/${enc(mid)}/fs?path=${enc(dir)}&cwd=${enc(cwd)}`, { signal: ac.signal })
      .then((l) => setListed((m) => ({ ...m, [key]: { at: dir, listing: l } })))
      .catch((e) => {
        if (isAbort(e)) return;
        if (gone(e) && dir === keptStart) startGone();
        else setListed((m) => ({ ...m, [key]: { at: dir, listing: m[key]?.listing, error: errorText(e) } }));
      });
    return () => ac.abort();
  }, [mid, cwd, dir, reloads, dirTick, tree, readOnly, keptStart, startGone]);

  useEffect(() => {
    if (readOnly || !cwd) return;
    const scope = scopeKey(mid, cwd);
    const ac = new AbortController();
    api<GitStatus>(`/machines/${enc(mid)}/git/status?cwd=${enc(cwd)}`, { signal: ac.signal })
      .then((status) => setGitState({ scope, status }))
      .catch((e) => {
        if (!isAbort(e)) setGitState({ scope, status: null });
      }); // marks are extra: without Git the list is the same
    return () => ac.abort();
  }, [mid, cwd, reloads, gitTick, readOnly]);

  // The drill-in view watches the folder it shows (kept live even while a file is open); the tree watches the ones it has open (FilesTree). Both want Git.
  useFsLive(mid, cwd, readOnly || tree || !dir ? [] : [dir], !readOnly, (c) => {
    if (c.git) setGitTick((n) => n + 1);
    if (!readOnly && !tree && dir && c.dirs.includes(dir)) setDirTick((n) => n + 1);
  });

  const here = listed[scopeKey(mid, dir)];
  // The folder as the computer names it (absolute) once listed; the home for "~" before that.
  const shown = here?.listing?.path ?? treeRoot;
  const sessionFolder = cwd.startsWith("/") ? cwd.replace(/\/+$/, "") || "/" : null;
  const writable = !readOnly && writableHere(shown, home);
  // permissions (#5831): where the computer takes changes, not on Windows
  const canChmod = writable && hubHas(features, FILE_CHMOD_FEATURE) && machine?.os?.toLowerCase() !== "windows";
  // Open Terminal Here (#5832): a new tab on the computer in that folder, in the session's workspace when it has one
  const canTerminal = hubHas(features, PANE_CWD_FEATURE);
  // A runtime engine's session (Paseo's) names a workspace of its own, with no terminal. It goes all the same, as iOS
  // sends it: the node then opens the tab in the terminal engine's workspace that holds the folder, where without it the
  // computer's first workspace took the tab (#8135, docs/integrations/paseo.md).
  const workspace = useStore((s) => s.sessions[mid]?.find((y) => y.session_id === sid)?.workspace_id || undefined);
  const openTerminal = async (folder: string) => {
    try {
      const r = await api<{ terminal: string }>(`/machines/${enc(mid)}/panes`, { method: "POST", json: { cwd: folder, ...(workspace ? { workspace_id: workspace } : {}) } });
      navigate({ name: "terminal", mid, id: r.terminal, view: "terminals" });
    } catch (e) {
      toast(t("files-nav.terminal_failed", { error: errorText(e) }), "error");
    }
  };
  const entries = (here?.listing?.entries ?? []).filter((e) => showHidden || !e.name.startsWith("."));
  const changes = git?.is_repo ? git.files.length : 0;
  const sync = aheadBehind(git);
  // a file the panel came back with is one opened from the list: Back returns to it
  const canGoBackInViewer = open.length > 1 || ((!file || kept) && open.length > 0);
  const canShowTree = Boolean(dir && !readOnly);
  const wantsWorkbenchTree = Boolean(viewing && canShowTree && (workbenchTreePref ?? !compact) && (tree || compact || workbenchTreePref === true));
  const showHeaderPopover = Boolean(viewing && canShowTree && headerPopoverOpen);
  const showWorkbenchTree = Boolean(wantsWorkbenchTree && !showHeaderPopover);
  const splitWorkbench = Boolean(showWorkbenchTree && !compact);
  const overlayTree = Boolean(showWorkbenchTree && compact);
  const showBrowserPane = !viewing || showWorkbenchTree;

  // A broken link says what it says (Info); a folder opens; a file opens in the viewer.
  const enter = (e: FsEntry) => (e.link_broken ? setInfo({ path: joinPath(shown, e.name), entry: e }) : e.dir ? go(joinPath(shown, e.name)) : setOpen([{ path: joinPath(shown, e.name) }]));
  // Switching files from the workbench tree or header popover updates the viewer in place; transient overlays close without touching WORKBENCH_TREE_KEY.
  const selectFile = useCallback(
    (p: string) => {
      setOpen([{ path: p }]);
      setHeaderPopoverOpen(false);
      if (overlayTree && !isImagePath(p)) setTreePref(false);
    },
    [overlayTree, setOpen],
  );
  const openFindHit = useCallback(
    (hit: NameHit) => {
      const full = joinPath(shown, hit.path);
      if (hit.dir) go(full);
      else selectFile(full);
    },
    [shown, go, selectFile],
  );
  const closeHeaderPopover = useCallback(() => {
    const el = headerPopoverRef.current;
    setHeaderPopoverOpen(false);
    if (el) returnFocus(el, headerTriggerRef.current);
  }, []);
  const toggleHeaderPopover = () => {
    if (showHeaderPopover) closeHeaderPopover();
    else setHeaderPopoverOpen(true);
  };
  const pinPopoverToSide = () => {
    setHeaderPopoverOpen(false);
    setWorkbenchTree(true);
  };
  useEscapeClose(showHeaderPopover, closeHeaderPopover);
  useEffect(() => {
    if (!showHeaderPopover) return;
    const down = (e: PointerEvent) => {
      const target = e.target;
      if (!(target instanceof Node)) return;
      if (headerPopoverRef.current?.contains(target) || headerTriggerRef.current?.contains(target)) return;
      if (target instanceof Element && target.closest("[data-menu],[role=menu],[role=dialog],[role=alertdialog]")) return;
      setHeaderPopoverOpen(false);
    };
    addEventListener("pointerdown", down, true);
    return () => removeEventListener("pointerdown", down, true);
  }, [showHeaderPopover]);

  // A path the viewer links to: a folder already listed opens in the list, anything else in the viewer.
  const openPath = (p: string, line?: number) => {
    setHeaderPopoverOpen(false);
    if (listed[scopeKey(mid, p)]?.listing) {
      setOpen([]);
      go(p);
    } else setOpen((o) => [...o, { path: p, line }]);
  };
  // The viewer's Show in Files: back to the list, at the file's folder, the file marked.
  const showInFolder = (p: string) => {
    setHeaderPopoverOpen(false);
    setOpen([]);
    go(dirName(p) || "/");
    setHighlight(fileName(p));
  };
  const goTo = (p: string, isDir: boolean) => (isDir ? go(p) : showInFolder(p));
  const treePaneId = useId();
  // where an upload goes when no folder row is meant: the folder shown (the tree's root)
  const here_dir = writable ? dir : "";
  const finding = query.trim() !== "";
  const publicPlacements = usePublicUIPlacements();
  const formFactor = narrow ? "compact" : "regular";
  const browserPlacement = useMemo(
    () => projectFileBrowserToolbar(publicPlacements, formFactor),
    [publicPlacements, formFactor],
  );
  const workspacePlacement = useMemo(
    () => projectWorkspaceTabs(publicPlacements, formFactor),
    [publicPlacements, formFactor],
  );
  const newFolderVis = browserPlacement.visibility[FILE_BROWSER_NEW_FOLDER];
  const newTextVis = browserPlacement.visibility[FILE_BROWSER_NEW_TEXT];
  const uploadVis = browserPlacement.visibility[FILE_BROWSER_UPLOAD];
  const treeVis = browserPlacement.visibility[FILE_BROWSER_TREE];
  const hiddenVis = browserPlacement.visibility[FILE_BROWSER_HIDDEN_FILES];
  const touchedOnlyPlacement = useMemo(
    () => projectTouchedOnlyPlacement(publicPlacements, formFactor),
    [publicPlacements, formFactor],
  );
  const copyPathVis = browserPlacement.visibility[FILE_BROWSER_COPY_PATH];
  // The single projection-credited face of core/files.touched-only. It is authored in this scope so the AST gate
  // binds the positive `touchedOnlyPlacement.shown` clause to projectTouchedOnlyPlacement, then handed to the
  // shared find row. It must not be authored a second time in a header builder or overflow menu.
  const touchedOnlyToggle = touchedOnlyPlacement.shown ? (
    <IconButton
      data-ui-placement={FILE_BROWSER_TOUCHED_ONLY}
      icon="filter"
      label={t("session-filespanel.touched_only")}
      active={touchedOnly}
      pressed={touchedOnly}
      onClick={() => setTouchedOnly((v) => !v)}
    />
  ) : null;
  const gitVis = workspacePlacement.visibility[WORKSPACE_GIT];
  const newFolderItem: MenuItem | undefined = here_dir && hubHas(features, FILE_MKDIR_FEATURE) && newFolderVis !== "hidden"
    ? (
        // projected core/files.new-folder menu row
        { key: "folder", label: t("files-new.new_folder"), icon: "folder" as const, onSelect: () => setNewKind("folder") }
      )
    : undefined;
  const newTextItem: MenuItem | undefined = here_dir && hubHas(features, FILE_WRITE_FEATURE) && newTextVis !== "hidden"
    ? (
        // projected core/files.new-text menu row
        { key: "text", label: t("files-new.new_text"), icon: "file" as const, onSelect: () => setNewKind("text") }
      )
    : undefined;
  const newItemById: Partial<Record<FileBrowserToolbarEntryID, MenuItem>> = {
    ...(newFolderItem ? { [FILE_BROWSER_NEW_FOLDER]: newFolderItem } : {}),
    ...(newTextItem ? { [FILE_BROWSER_NEW_TEXT]: newTextItem } : {}),
  };
  const newMenuItems: MenuItem[] = browserPlacement.order
    .filter((id) => (id === FILE_BROWSER_NEW_FOLDER || id === FILE_BROWSER_NEW_TEXT) && browserPlacement.visibility[id] === "more")
    .map((id) => newItemById[id])
    .filter((item): item is MenuItem => Boolean(item));
  const uploadItem: MenuItem | undefined = ops.canUpload && here_dir && uploadVis !== "hidden"
    ? (
        // projected core/files.upload menu row
        { key: "upload", label: t("files-ops.upload"), icon: "upload", onSelect: () => ops.choose(here_dir) }
      )
    : undefined;
  const fileActions = [
    ...(showWorkbenchTree ? newMenuItems : []),
    ...(uploadItem && (showWorkbenchTree || uploadVis === "more") ? [uploadItem] : []),
  ];
  const gitLabel = (changes ? t("session-filespanel.git_changes", { count: changes }) : "Git") + (sync ? ` ${sync}` : "");
  const gitDetails = showWorkbenchTree && "hidden @3xs/file-tree:inline-block";
  const openGit = () => openPanel({ kind: "git", mid, sid, cwd });
  // the header's buttons fold into ⋯ from the end when the panel or the tree is too narrow (ui/HeaderActions.tsx)
  const gitAction: HeaderAction = {
    key: "git",
    node: (
      // projected core/files.workspace-git switcher
      <button
        type="button"
        data-ui-placement={WORKSPACE_GIT}
        title={showWorkbenchTree ? gitLabel : "Git"}
        aria-label={gitLabel}
        onClick={openGit}
        className="flex h-7 shrink-0 items-center gap-1.5 rounded-[8px] px-2 text-xs font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
      >
        <Icon name="git" size={14} className="shrink-0" />
        <span className="shrink-0">Git</span>
        {sync && <span className={cx("text-xs text-ink-3 tabular-nums", gitDetails)}>{sync}</span>}
        {changes > 0 && <span className={cx("rounded-full bg-field px-1.5 text-xs text-ink-2 tabular-nums", gitDetails)}>{changes}</span>}
      </button>
    ),
    menu: [
      // overflow row for projected core/files.workspace-git switcher
      { key: "git", label: "Git", icon: "git", hint: [sync, changes > 0 ? String(changes) : ""].filter(Boolean).join(" ") || undefined, onSelect: openGit },
    ],
  };
  const headerActionById: Partial<Record<FileBrowserToolbarEntryID, HeaderAction>> = {
    [FILE_BROWSER_TREE]: {
      key: "tree",
      node: (
        <span data-ui-placement={FILE_BROWSER_TREE} className="inline-flex shrink-0 items-center">
          {/* projected core/files.tree toggle */}
          <IconButton icon="sidebar" label={t("files-tree.treeView")} active={tree} onClick={() => chooseView(tree ? "drill" : "tree")} />
        </span>
      ),
      menu: [
        // overflow row for projected core/files.tree toggle
        { key: "tree", label: t("files-tree.treeView"), checked: tree, onSelect: () => chooseView(tree ? "drill" : "tree") },
      ],
    },
    [FILE_BROWSER_HIDDEN_FILES]: {
      key: "hidden",
      node: (
        <span data-ui-placement={FILE_BROWSER_HIDDEN_FILES} className="inline-flex shrink-0 items-center">
          {/* projected core/files.hidden-files toggle */}
          <IconButton icon="eye" label={t("session-filespanel.show_hidden")} active={showHidden} onClick={() => setShowHidden(!showHidden)} />
        </span>
      ),
      menu: [
        // overflow row for projected core/files.hidden-files toggle
        { key: "hidden", label: t("session-filespanel.show_hidden"), checked: showHidden, onSelect: () => setShowHidden(!showHidden) },
      ],
    },
    ...(newFolderItem ? {
      [FILE_BROWSER_NEW_FOLDER]: {
        key: "new-folder",
        node: (
          <span data-ui-placement={FILE_BROWSER_NEW_FOLDER} className="inline-flex shrink-0 items-center">
            {/* projected core/files.new-folder action */}
            <IconButton icon="folder" label={newFolderItem.label} onClick={() => setNewKind("folder")} />
          </span>
        ),
        menu: [newFolderItem],
      },
    } : {}),
    ...(newTextItem ? {
      [FILE_BROWSER_NEW_TEXT]: {
        key: "new-text",
        node: (
          <span data-ui-placement={FILE_BROWSER_NEW_TEXT} className="inline-flex shrink-0 items-center">
            {/* projected core/files.new-text action */}
            <IconButton icon="file" label={newTextItem.label} onClick={() => setNewKind("text")} />
          </span>
        ),
        menu: [newTextItem],
      },
    } : {}),
    ...(uploadItem ? {
      [FILE_BROWSER_UPLOAD]: {
        key: "upload",
        node: (
          <span data-ui-placement={FILE_BROWSER_UPLOAD} className="inline-flex shrink-0 items-center">
            {/* projected core/files.upload action */}
            <IconButton icon="upload" label={uploadItem.label} onClick={() => ops.choose(here_dir)} />
          </span>
        ),
        menu: [uploadItem],
      },
    } : {}),
  };
  const pinnedBrowserHeaderActions: HeaderAction[] = browserPlacement.order
    .filter((id) => browserPlacement.visibility[id] === "pinned")
    .filter((id) => !(showWorkbenchTree && id === FILE_BROWSER_UPLOAD))
    .map((id) => headerActionById[id])
    .filter((action): action is HeaderAction => Boolean(action));
  const moreItems: MenuItem[] = [
    ...(gitVis === "more" ? gitAction.menu : []),
    ...(showWorkbenchTree && canGoBackInViewer && backToPanel ? [
      // side-panel stack back navigation in narrow tree header
      { key: "back", label: t("sidepanel.back"), icon: "arrowLeft" as const, onSelect: backToPanel },
    ] : []),
    ...(treeVis === "more" ? [
      // projected core/files.tree overflow row
      { key: "tree", label: t("files-tree.treeView"), checked: tree, onSelect: () => chooseView(tree ? "drill" : "tree") },
    ] : []),
    ...(hiddenVis === "more" ? [
      // projected core/files.hidden-files overflow row
      { key: "hidden", label: t("session-filespanel.show_hidden"), checked: showHidden, onSelect: () => setShowHidden(!showHidden) },
    ] : []),
    ...(canTerminal ? [
      // host-owned open terminal in folder shortcut
      { key: "terminal", label: t("files-nav.open_terminal"), icon: "terminal" as const, onSelect: () => void openTerminal(shown) },
    ] : []),
    // host-owned folder info dialog trigger
    { key: "info", label: t("files-info.info"), icon: "info", onSelect: () => setInfo({ path: shown }) },
    ...(copyPathVis !== "hidden" ? [
      // projected core/files.copy-path overflow row
      { key: "copy", label: t("session-filespanel.copy_path"), icon: "copy" as const, onSelect: () => copyText(shown) },
    ] : []),
    ...(sessionFolder && shown !== sessionFolder ? [
      // host-owned jump to session root folder
      { key: "session", label: t("files-nav.session_folder"), icon: "folder" as const, onSelect: () => go(sessionFolder) },
    ] : []),
    // host-owned directory reload action
    { key: "reload", label: t("session-filespanel.reload"), icon: "retry", onSelect: () => setReloads((n) => n + 1) },
    ...fileActions.map((item, index) => ({ ...item, divider: index === 0 })),
    // host-owned multi-select mode toggle
    { key: "select", label: t("files-ops.select"), checked: selecting, divider: fileActions.length === 0, onSelect: () => (selecting ? endSelect() : setSelection({ scope: ops.scope, items: new Map() })) },
  ];
  const workbenchHeaderItems: HeaderAction[] = [
    ...(gitVis === "pinned" ? [gitAction] : []),
    ...pinnedBrowserHeaderActions,
  ];
  const fullHeaderItems: HeaderAction[] = [
    ...(gitVis === "pinned" ? [gitAction] : []),
    ...(newMenuItems.length > 0 ? [{
      key: "new",
      node: (
        // opens the governed new-folder/new-text menu
        <IconButton icon="plus" label={t("files-new.new")} onClick={newMenu.open} active={Boolean(newMenu.anchor)} />
      ),
      menu: newMenuItems,
    }] : []),
    ...pinnedBrowserHeaderActions,
  ];
  const sharedBrowserProps = {
    mid,
    sid,
    cwd,
    dir,
    shown,
    home,
    sessionFolder,
    writable,
    here,
    entries,
    highlight,
    history,
    treeRoot,
    reveal,
    activePath: viewing?.path,
    showHidden,
    touchedOnly,
    touchedOnlyToggle,
    activityByPath: sessionActivity,
    git,
    reloads,
    readOnly,
    query,
    finding,
    hereDir: here_dir,
    dropDir,
    canUpload: ops.canUpload,
    rowOps,
    onRootGone: keptStart && dir === keptStart ? startGone : undefined,
    onBack: () => setHistory(historyBack),
    onForward: () => setHistory(historyForward),
    onGo: go,
    onQueryChange: setQuery,
    onOpenFindHit: openFindHit,
    onSelectFile: selectFile,
    onEnterEntry: enter,
    onShowHidden: () => setShowHidden(true),
    onReload: () => setReloads((n) => n + 1),
    onDropDirChange: setDropDir,
    onUpload: (files: File[], targetDir: string) => ops.upload(files, targetDir),
  };

  return (
    <div
      ref={splitContainerRef}
      data-files-panel
      data-testid={viewing ? "file-workbench" : undefined}
      onKeyDown={(e) => onSelectEscape({
        key: e.key,
        defaultPrevented: e.defaultPrevented,
        isComposing: e.nativeEvent.isComposing,
        keyCode: e.nativeEvent.keyCode,
        target: e.target,
        preventDefault: () => e.preventDefault(),
        stopPropagation: () => e.stopPropagation(),
      })}
      className={cx("relative flex min-h-0 flex-1 overflow-hidden", splitWorkbench ? "flex-row" : "flex-col")}
    >
      {overlayTree && <div className="absolute inset-0 z-10 bg-black/20" onClick={() => setWorkbenchTree(false)} />}
      {showBrowserPane && (
      <div
        id={treePaneId}
        data-testid={showWorkbenchTree ? "file-workbench-tree" : undefined}
        className={cx(
          "flex min-h-0 flex-col",
          showWorkbenchTree && "@container/file-tree",
          splitWorkbench
            ? "shrink-0 w-(--files-tree-w)"
            : overlayTree
              ? "absolute inset-y-0 left-0 z-20 w-[236px] shrink-0 border-r border-line bg-page shadow-overlay"
              : "flex-1",
        )}
        style={splitWorkbench ? ({ "--files-tree-w": `${treePane.width}px` } as React.CSSProperties) : undefined}
      >
        {showWorkbenchTree ? (
          <header className="flex h-14 shrink-0 items-center gap-1 border-b border-line px-3">
            <span className="min-w-0 flex-1 truncate text-label font-semibold text-ink" data-header-title>{t("session-filespanel.title")}</span>
            <HeaderActions items={workbenchHeaderItems} menu={moreItems} label={t("session-filespanel.more")} />
            {overlayTree && (
              // closes the compact file-tree overlay drawer
              <IconButton icon="x" label={t("files-tree.hideTree")} onClick={() => setWorkbenchTree(false)} />
            )}
          </header>
        ) : (
          <PanelHeader
            icon="folder"
            title={t("session-filespanel.title")}
            subtitle={shortPath(shown)}
            onClose={onClose}
            actions={
              <HeaderActions
                items={fullHeaderItems}
                menu={moreItems}
                label={t("session-filespanel.more")}
              />
            }
          />
        )}
        {newMenu.anchor && (
          // dropdown container for governed new-item actions
          <Menu
            anchor={newMenu.anchor}
            onClose={newMenu.close}
            align="right"
            items={[
              ...newMenuItems,
              ...(uploadItem ? [{ ...uploadItem, divider: true }] : []),
            ]}
          />
        )}
        {selecting && <SelectionBar ops={ops} selected={[...selected.values()]} onClear={endSelect} />}
        <FilesBrowserContent {...sharedBrowserProps} stacked={showWorkbenchTree} treeMode={tree || showWorkbenchTree} />
      </div>
      )}
      {rowMenu?.scope === ops.scope && (
        // row context menu backed by projected FileOps.rowItems
        <Menu
          items={beforeTrash(ops.rowItems(rowMenu.x, rowMenu.open), [
            // host-owned item info inspection dialog
            { key: "info", label: t("files-info.info"), icon: "info", divider: true, onSelect: () => setInfo({ path: rowMenu.x.path }) },
            ...(canChmod ? [
              // host-owned permissions dialog
              { key: "perm", label: t("files-perm.menu"), icon: "shield" as const, onSelect: () => setPerm({ path: rowMenu.x.path }) },
            ] : []),
            ...(canTerminal && rowMenu.x.dir ? [
              // host-owned open terminal in folder shortcut
              { key: "terminal", label: t("files-nav.open_terminal"), icon: "terminal" as const, onSelect: () => void openTerminal(rowMenu.x.path) },
            ] : []),
          ])}
          anchor={rowMenu.at.anchor ?? null}
          point={rowMenu.at.point}
          onClose={() => setRowMenu((current) => current === rowMenu ? null : current)}
          align="right"
        />
      )}
      {ops.ui}
      {newKind && (
        <NewItemDialog
          mid={mid}
          cwd={cwd}
          dir={shown}
          folderName={fileName(shown) || shown}
          kind={newKind}
          onClose={() => setNewKind(null)}
          onMade={(p, kind) => {
            setReloads((n) => n + 1);
            setHighlight(fileName(p));
            if (kind === "text") setOpen([{ path: p }]);
          }}
        />
      )}
      {info && (
        <FileInfoDialog
          mid={mid}
          cwd={cwd}
          path={info.path}
          entry={info.entry}
          onClose={() => setInfo(null)}
          onGoTo={goTo}
          onChangeMode={canChmod && info.path !== shown ? (mode) => { setPerm({ path: info.path, mode }); setInfo(null); } : undefined}
        />
      )}
      {perm && <PermissionsDialog mid={mid} cwd={cwd} path={perm.path} mode={perm.mode} onClose={() => setPerm(null)} onChanged={() => setReloads((n) => n + 1)} />}
      {splitWorkbench && (
        <TreePaneSplitter
          value={treePane.width}
          min={treePane.min}
          max={treePane.max}
          onResize={treePane.setWidth}
          onCommit={treePane.commitWidth}
          onReset={treePane.resetWidth}
          label={t("session-filespanel.resize_label")}
          title={t("session-filespanel.resize_title")}
          controls={treePaneId}
        />
      )}
      {viewing && (
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <FileView
            key={scopeKey(mid, viewing.path)}
            mid={mid}
            sid={sid || undefined}
            path={viewing.path}
            cwd={cwd}
            line={viewing.line}
            lineTo={viewing.to}
            markdown={viewing.markdown}
            readOnly={readOnly}
            leading={
              canShowTree ? (
                // workbench tree pane visibility toggle
                <IconButton
                  icon="sidebar"
                  label={showWorkbenchTree ? t("files-tree.hideTree") : t("files-tree.showTree")}
                  onClick={() => {
                    if (showHeaderPopover) {
                      setHeaderPopoverOpen(false);
                      setWorkbenchTree(true);
                    } else {
                      setWorkbenchTree(!showWorkbenchTree);
                    }
                  }}
                  pressed={showWorkbenchTree}
                />
              ) : undefined
            }
            titleTrigger={
              canShowTree
                ? {
                    expanded: showHeaderPopover,
                    controls: headerPopoverId,
                    onClick: toggleHeaderPopover,
                    buttonRef: headerTriggerRef,
                  }
                : undefined
            }
            onBack={
              canGoBackInViewer
                ? () => {
                    setHeaderPopoverOpen(false);
                    setOpen((o) => o.slice(0, -1));
                  }
                : undefined
            }
            // the file the panel came back with, gone since: its folder instead of a page saying so
            onMissing={kept && viewing.path === file ? () => setOpen((o) => o.filter((x) => x.path !== file)) : undefined}
            onClose={onClose}
            onOpenPath={openPath}
            onShowInFolder={readOnly ? undefined : (onShowInFolder ?? showInFolder)}
          />
        </div>
      )}
      {showHeaderPopover && (
        <div
          ref={headerPopoverRef}
          id={headerPopoverId}
          role="dialog"
          aria-label={t("files-tree.tree")}
          data-testid="file-header-tree-popover"
          tabIndex={-1}
          className="absolute top-14 left-2 z-30 mt-1 flex max-h-[min(60vh,480px,calc(100%-4.5rem))] w-[320px] max-w-[calc(100%-16px)] flex-col overflow-hidden rounded-card border border-line bg-page shadow-overlay outline-none"
          style={{
            animation: prefersReducedMotion() ? undefined : `pop-in 160ms ${EASE} both`,
            transformOrigin: "top left",
          }}
        >
          <div className="flex h-10 shrink-0 items-center gap-1 border-b border-line px-3">
            <span className="min-w-0 flex-1 truncate text-label font-semibold text-ink">{t("session-filespanel.title")}</span>
            {!compact && !wantsWorkbenchTree && (
              // pins the header tree popover beside the viewer
              <IconButton icon="sidebar" label={t("files-tree.pinToSide")} onClick={pinPopoverToSide} />
            )}
            {/* closes the header tree popover */}
            <IconButton icon="x" label={t("common.close")} onClick={closeHeaderPopover} />
          </div>
          <FilesBrowserContent {...sharedBrowserProps} stacked treeMode />
        </div>
      )}
    </div>
  );
}

/** Shared browser body (PathBar + FindField + FilesTree / FindResults / drill-in list) reused across full view, split pane, narrow drawer, and header popover. */
function FilesBrowserContent({
  mid,
  sid,
  cwd,
  dir,
  shown,
  home,
  sessionFolder,
  writable,
  here,
  entries,
  highlight,
  history,
  stacked,
  treeMode,
  treeRoot,
  reveal,
  activePath,
  showHidden,
  touchedOnly,
  touchedOnlyToggle,
  activityByPath,
  git,
  reloads,
  readOnly,
  query,
  finding,
  hereDir,
  dropDir,
  canUpload,
  rowOps,
  onRootGone,
  onBack,
  onForward,
  onGo,
  onQueryChange,
  onOpenFindHit,
  onSelectFile,
  onEnterEntry,
  onShowHidden,
  onReload,
  onDropDirChange,
  onUpload,
}: {
  mid: string;
  sid: string;
  cwd: string;
  dir: string;
  shown: string;
  home?: string;
  sessionFolder: string | null;
  writable: boolean;
  here?: Listed;
  entries: FsEntry[];
  highlight?: string;
  history: FilesHistory;
  stacked: boolean;
  treeMode: boolean;
  treeRoot: string;
  reveal: string[];
  activePath?: string;
  showHidden: boolean;
  touchedOnly: boolean;
  touchedOnlyToggle?: React.ReactNode;
  activityByPath: ReadonlyMap<string, FileActivity>;
  git: GitStatus | null;
  reloads: number;
  readOnly?: boolean;
  query: string;
  finding: boolean;
  hereDir: string;
  dropDir: string | null;
  canUpload: boolean;
  rowOps: RowOps;
  onRootGone?: () => void;
  onBack: () => void;
  onForward: () => void;
  onGo: (p: string) => void;
  onQueryChange: (v: string) => void;
  onOpenFindHit: (hit: NameHit) => void;
  onSelectFile: (p: string) => void;
  onEnterEntry: (e: FsEntry) => void;
  onShowHidden: () => void;
  onReload: () => void;
  onDropDirChange: (dir: string | null) => void;
  onUpload: (files: File[], dir: string) => void;
}) {
  // Drill-in list filter: keep touched files and folders that contain a touched file anywhere below them.
  const visibleEntries = useMemo(() => {
    if (!touchedOnly) return entries;
    return entries.filter((e) => {
      const fullKey = treePathKey(joinPath(shown, e.name));
      if (!e.dir) return activityByPath.has(fullKey);
      const prefix = `${fullKey}/`;
      for (const key of activityByPath.keys()) if (key.startsWith(prefix)) return true;
      return false;
    });
  }, [entries, touchedOnly, activityByPath, shown]);

  return (
    <>
      <PathBar
        shown={shown}
        home={home}
        session={sessionFolder}
        writable={writable || !here?.listing}
        stacked={stacked}
        history={history}
        onBack={onBack}
        onForward={onForward}
        go={onGo}
      />
      <FindField folder={fileName(shown) || shown} value={query} onChange={onQueryChange} trailing={touchedOnlyToggle} />
      <div
        className="relative flex min-h-0 flex-1 flex-col"
        // files from the computer upload into the folder under the pointer (a folder row, else the one shown)
        onDragOver={(e) => {
          if (!canUpload || !hereDir || !dragHasFiles(e)) return;
          e.preventDefault();
          e.dataTransfer.dropEffect = "copy";
          const over = (e.target as HTMLElement).closest<HTMLElement>("[data-drop-dir]")?.dataset.dropDir;
          onDropDirChange(over ?? hereDir);
        }}
        onDragLeave={(e) => !e.currentTarget.contains(e.relatedTarget as Node | null) && onDropDirChange(null)}
        onDrop={(e) => {
          if (!dropDir) return;
          e.preventDefault();
          onUpload(Array.from(e.dataTransfer.files), dropDir);
          onDropDirChange(null);
        }}
      >
        {dropDir && <DropHint dir={dropDir} />}
        <div className="scrollbar-thin flex min-h-0 flex-1 flex-col overflow-y-auto" key={finding ? "find" : treeMode ? `tree:${mid}:${sid}:${cwd}:${treeRoot}` : `dir:${mid}:${dir}`}>
          {finding ? (
            <FindResults mid={mid} dir={shown} query={query} reloads={reloads} onOpen={onOpenFindHit} />
          ) : treeMode ? (
            treeRoot ? (
              <FilesTree
                mid={mid}
                sid={sid}
                cwd={cwd}
                root={treeRoot}
                reveal={reveal}
                activePath={activePath}
                showHidden={showHidden}
                touchedOnly={touchedOnly}
                activityByPath={activityByPath}
                git={git}
                reloads={reloads}
                onOpenFile={onSelectFile}
                onShowHidden={onShowHidden}
                onRootGone={onRootGone}
                rowOps={readOnly ? undefined : rowOps}
              />
            ) : (
              <Empty icon="folder" title={t("session-filespanel.no_dir")} />
            )
          ) : here?.listing ? (
            <div className="py-1" style={{ animation: "fade-in 160ms ease-out both" }}>
              {entries.length === 0 && (
                <Empty
                  icon="folder"
                  title={here.listing.entries.length ? t("session-filespanel.only_hidden") : t("session-filespanel.empty_folder")}
                  action={here.listing.entries.length ? (
                    // empty-state recovery to reveal hidden files
                    <Button onClick={onShowHidden}>{t("session-filespanel.show_hidden")}</Button>
                  ) : undefined}
                />
              )}
              {entries.length > 0 && visibleEntries.length === 0 && (
                <Empty icon="folder" title={t("session-filespanel.touched_none")} />
              )}
              {visibleEntries.map((e) => (
                <EntryRow key={e.name} mid={mid} e={e} full={joinPath(shown, e.name)} activity={!e.dir ? activityByPath.get(treePathKey(joinPath(shown, e.name))) : undefined} mark={gitMark(git, joinPath(shown, e.name), e.dir)} marked={highlight === e.name} onOpen={() => onEnterEntry(e)} ops={rowOps} />
              ))}
              {here.listing.truncated && <p className="px-4 py-2 text-submeta text-ink-3">{t("session-filespanel.truncated")}</p>}
            </div>
          ) : here?.error ? (
            <Empty icon="folder" title={t("session-filespanel.open_failed")} detail={here.error} action={
              // retries failed directory listing
              <Button icon="retry" onClick={onReload}>{t("session-filespanel.retry")}</Button>
            } />
          ) : !dir ? (
            <Empty icon="folder" title={t("session-filespanel.no_dir")} />
          ) : (
            <div className="flex h-40 items-center justify-center">
              <Loading label={t("session-filespanel.reading")} />
            </div>
          )}
        </div>
      </div>
    </>
  );
}

/** The row menu with the panel's own items (Info…) before Move to Trash, which stays last (destructive last). */
function beforeTrash(items: MenuItem[], extra: MenuItem[]): MenuItem[] {
  const i = items.findIndex((x) => x.key === "trash");
  return i < 0 ? [...items, ...extra] : [...items.slice(0, i), ...extra, ...items.slice(i)];
}

/** Back, Forward, Up and the path from the home (a house) or "/", every folder a button; the session's folder marked. */
function PathBar({ shown, home, session, writable, stacked, history, onBack, onForward, go }: {
  shown: string;
  home?: string;
  session: string | null;
  writable: boolean;
  stacked: boolean;
  history: FilesHistory;
  onBack: () => void;
  onForward: () => void;
  go: (p: string) => void;
}) {
  const bar = useRef<HTMLDivElement>(null);
  const segments = pathSegments(shown, home);
  const up = parentPath(shown);
  useLayoutEffect(() => {
    const viewport = bar.current;
    if (!viewport) return;
    if (!stacked) {
      viewport.scrollTo?.({ left: viewport.scrollWidth, behavior: scrollBehavior() });
      return;
    }
    const revealCurrent = () => { viewport.scrollLeft = viewport.scrollWidth; };
    revealCurrent();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(revealCurrent);
    observer.observe(viewport);
    return () => observer.disconnect();
  }, [shown, home, session, stacked, writable]);
  const readOnlyChip = !writable && (
    <span className="ml-1 flex shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-field px-2 py-0.5 text-xs text-ink-2">
      <Icon name="lock" size={11} />
      {t("files-nav.read_only")}
    </span>
  );
  return (
    <div className={cx("flex shrink-0 border-b border-line px-2", stacked ? "flex-col pb-2" : "h-10 items-center gap-1.5")}>
      <div className={cx("flex shrink-0 items-center gap-0.5", stacked && "min-h-9 flex-wrap")}>
        {/* path history back navigation */}
        <IconButton icon="chevronLeft" label={t("files-nav.back")} onClick={onBack} disabled={!history.back.length} iconSize={16} />
        {/* path history forward navigation */}
        <IconButton icon="chevronRight" label={t("files-nav.forward")} onClick={onForward} disabled={!history.forward.length} iconSize={16} />
        {/* parent folder navigation */}
        <IconButton icon="up" label={t("session-filespanel.up")} onClick={() => up && go(up)} disabled={!up} iconSize={16} />
        {stacked && readOnlyChip}
      </div>
      <div ref={bar} className="flex min-w-0 flex-1 items-center gap-0.5 overflow-x-auto scrollbar-none" aria-label={t("session-filespanel.location")}>
        {segments.map((s, i) => {
          const current = i === segments.length - 1;
          return (
            <span key={s.path} className={cx("flex shrink-0 items-center gap-0.5", stacked && current && "max-w-full")}>
              {i > 0 && <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0 text-ink-3" />}
              {/* breadcrumb folder navigation */}
              <button
                type="button"
                onClick={() => !current && go(s.path)}
                aria-current={current ? "location" : undefined}
                aria-label={s.home ? t("files-nav.home") : undefined}
                title={s.path}
                className={cx(
                  "flex h-6 min-w-0 items-center gap-1 rounded-full px-2 text-xs whitespace-nowrap transition-colors",
                  current ? "bg-field font-semibold text-ink" : "text-ink-2 hover:bg-hover hover:text-ink",
                )}
              >
                {s.home ? <Icon name="home" size={13} /> : <span className="truncate">{s.title}</span>}
                {session === s.path && <span className="shrink-0 rounded-full bg-accent/15 px-1.5 text-xs font-medium text-accent">{t("files-nav.session")}</span>}
              </button>
            </span>
          );
        })}
        {!stacked && readOnlyChip}
      </div>
    </div>
  );
}

/** Finds names under the folder shown (⌘F / Ctrl+F while the panel has the focus). */
function FindField({ folder, value, onChange, trailing }: { folder: string; value: string; onChange: (v: string) => void; trailing?: React.ReactNode }) {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() !== "f" || !(e.metaKey || e.ctrlKey) || e.shiftKey || e.altKey) return;
      const panel = box.current?.closest("aside");
      if (!panel || !panel.contains(document.activeElement)) return;
      e.preventDefault();
      box.current?.querySelector("input")?.focus();
    };
    addEventListener("keydown", key);
    return () => removeEventListener("keydown", key);
  }, []);
  return (
    <div ref={box} className="flex shrink-0 items-center gap-1 border-b border-line px-2 py-1.5">
      <div className="min-w-0 flex-1">
        <SearchField value={value} onChange={onChange} placeholder={t("files-nav.find_in", { name: folder })} />
      </div>
      {trailing}
    </div>
  );
}

/** The folder's files are read once a minute at most (fs/find), the folders they are in added, matched as typed. */
const FIND_CACHE_MAX = 64;
type FindCacheEntry = { at: number; hits: NameHit[]; truncated: boolean };
const findLists = new Map<string, FindCacheEntry>();

function cacheFindList(key: string, entry: FindCacheEntry) {
  findLists.delete(key);
  findLists.set(key, entry);
  while (findLists.size > FIND_CACHE_MAX) {
    const oldest = findLists.keys().next().value;
    if (oldest === undefined) break;
    findLists.delete(oldest);
  }
}

function freshFindList(key: string): FindCacheEntry | undefined {
  const cached = findLists.get(key);
  return cached && Date.now() - cached.at < 60_000 ? cached : undefined;
}

function FindResults({ mid, dir, query, reloads, onOpen }: { mid: string; dir: string; query: string; reloads: number; onOpen: (hit: NameHit) => void }) {
  const key = scopeKey(mid, dir);
  const [retry, setRetry] = useState(0);
  const [state, setState] = useState<{ key: string; list?: FindCacheEntry; error: string }>(() => ({
    key,
    list: freshFindList(key),
    error: "",
  }));
  const lastReloads = useRef(reloads);
  const lastRetry = useRef(retry);
  useEffect(() => {
    const force = reloads !== lastReloads.current || retry !== lastRetry.current;
    lastReloads.current = reloads;
    lastRetry.current = retry;
    const cached = force ? undefined : freshFindList(key);
    if (cached) {
      setState({ key, list: cached, error: "" });
      return;
    }
    setState({ key, list: undefined, error: "" });
    const ac = new AbortController();
    api<{ files?: string[]; truncated?: boolean }>(`/machines/${enc(mid)}/fs/find?cwd=${enc(dir)}`, { signal: ac.signal })
      .then((r) => {
        const next = { at: Date.now(), hits: nameEntries(r.files ?? []), truncated: Boolean(r.truncated) };
        cacheFindList(key, next);
        setState({ key, list: next, error: "" });
      })
      .catch((e) => !isAbort(e) && setState({ key, list: undefined, error: errorText(e) }));
    return () => ac.abort();
  }, [mid, dir, key, reloads, retry]);
  const scoped = state.key === key ? state : undefined;
  const list = scoped?.list;
  const error = scoped?.error ?? "";
  const hits = useMemo(() => (list ? searchNames(list.hits, query) : []), [list, query]);
  if (error) return <Empty icon="search" title={t("files-nav.find_failed")} detail={error} action={
    // retries failed filename search
    <Button icon="retry" onClick={() => setRetry((n) => n + 1)}>{t("session-filespanel.retry")}</Button>
  } />;
  if (!list) return <div className="flex h-40 items-center justify-center"><Loading label={t("files-nav.finding")} /></div>;
  return (
    <div className="py-1" data-testid="files-find">
      <p className="px-4 py-1.5 text-[11.5px] text-ink-3">{t("files-nav.found", { name: fileName(dir) || dir, count: hits.length })}</p>
      {hits.map((h) => (
        // opens a file search result row
        <button key={h.path} type="button" onClick={() => onOpen(h)} title={h.path} className="flex w-full items-center gap-3 px-4 py-2 text-left transition-colors hover:bg-hover">
          <FileGlyph name={hitName(h)} dir={h.dir} />
          <span className="min-w-0 flex-1">
            <span className="block truncate text-xs text-ink">{hitName(h)}</span>
            <span className="block truncate font-mono text-xs text-ink-3">{(hitFolder(h) || ".") + "/"}</span>
          </span>
          {h.dir && <Icon name="chevronRight" size={13} stroke={2.2} className="shrink-0 text-ink-3" />}
        </button>
      ))}
      {list.truncated && <p className="px-4 py-2 text-xs text-ink-3">{t("files-nav.find_truncated")}</p>}
    </div>
  );
}

function EntryRow({ mid, e, full, activity, mark, marked, onOpen, ops }: { mid: string; e: FsEntry; full: string; activity?: FileActivity; mark: string | null; marked?: boolean; onOpen: () => void; ops?: RowOps }) {
  const hidden = e.name.startsWith(".");
  const x: OpTarget = { path: full, name: e.name, dir: e.dir };
  const picked = ops?.selecting && ops.isSelected(full);
  const row = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (marked) row.current?.scrollIntoView?.({ block: "center", behavior: scrollBehavior() });
  }, [marked]);
  return (
    <div
      ref={row}
      {...rowFrameProps(ops, x, onOpen)}
      className={cx("group/row relative flex items-center transition-colors hover:bg-hover", picked && "bg-hover", marked && "bg-accent/12")}
      // dragged into a terminal or the chat box it becomes `@path ` (lib/entry-drag.ts)
      draggable
      onDragStart={(ev) => {
        ev.dataTransfer.setData(ENTRY_DRAG_TYPE, entryPayload({ mid, path: full, dir: e.dir }));
        ev.dataTransfer.effectAllowed = "copy";
      }}
    >
      <RowCheck ops={ops} x={x} />
      {/* primary file or folder row activation */}
      <button type="button" onClick={rowClick(ops, x, onOpen)} data-activity={activity ? activityTint(activity) : undefined} className={cx("flex min-w-0 flex-1 items-center gap-3 py-2 pr-2 text-left", ops?.selecting ? "pl-3" : "pl-4")} title={activity ? `${full} · ${t(`session-changes.activity_${activityTint(activity)}`)}` : full}>
        <FileGlyph name={e.name} dir={e.dir} />
        {!e.dir && activity && <ActivityDot activity={activity} />}
        <span className="min-w-0 flex-1">
          <span className="flex items-center gap-1">
            <span className={cx("truncate text-xs", e.ignored ? "text-ink-3" : hidden ? "text-ink-2" : "text-ink")}>{e.name}</span>
            {e.symlink && (
              <span role="img" aria-label={e.link_broken ? t("files-nav.broken_link") : t("files-nav.link")} className="flex shrink-0">
                <Icon name={e.link_broken ? "alertCircle" : "link"} size={11} className={e.link_broken ? "text-red" : "text-ink-3"} />
              </span>
            )}
          </span>
          {e.link_broken ? (
            <span className="block truncate text-xs text-red">{t("files-nav.link_broken", { target: e.link_target ?? "" })}</span>
          ) : e.symlink && e.link_target ? (
            <span className="block truncate text-xs text-ink-3">{t("files-nav.link_to", { target: e.link_target })}</span>
          ) : (
            <span className="flex gap-2 text-xs whitespace-nowrap text-ink-3 tabular-nums">
              {!e.dir && <span>{bytes(e.size)}</span>}
              <When at={e.mtime} />
            </span>
          )}
        </span>
        {mark && (e.dir ? <GitDot letter={mark} /> : <GitBadge letter={mark} />)}
        {e.dir && <Icon name="chevronRight" size={13} stroke={2.2} className="shrink-0 text-ink-3" />}
      </button>
      <RowEnd ops={ops} x={x} open={onOpen} />
    </div>
  );
}
