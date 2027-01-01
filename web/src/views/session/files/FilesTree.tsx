// The Files panel's tree view (#2439, Moshi's form): folders open in place under their parent, folders first, what Git
// ignores dimmed. Listings are fetched folder by folder when one opens, kept in a small cache (lib/files-tree.ts) and
// kept fresh while the panel shows them (lib/fs-live.ts). The open folders are remembered per session. Pictures,
// PDFs, videos and documents show the machine's thumbnail instead of their glyph (#2907, lib/file-thumbs.ts).
import { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText, isAbort } from "../../../lib/api";
import { t } from "../../../i18n";
import { entryPayload, ENTRY_DRAG_TYPE } from "../../../lib/entry-drag";
import { FILE_THUMB_FEATURE, markThumbFailed, thumbFailed, thumbSlots, thumbSrc } from "../../../lib/file-thumbs";
import { type FsListing, type GitStatus } from "../../../lib/files";
import { thumbable } from "../../../lib/file-panels";
import { markFor } from "../../../lib/git-marks";
import { ancestorKeysOfKey, listingCache, pruneRowsToTouched, sameTreePath, toggleExpanded, treePathKey, treeRows, visibleDirs, withExpanded, type Listed, type TreeRow } from "../../../lib/files-tree";
import { keepOpen, keptOpen } from "../../../lib/panel-memory";
import { hubHas, useStore } from "../../../lib/store";
import { sameValue } from "../../../lib/stable-lines";
import { useFsLive } from "../../../lib/use-fs-live";
import { activityTint, type FileActivity } from "../../../lib/file-activity";
import { ActivityDot } from "../activity-dot";
import { Button, cx, Loading, Spinner } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { SignedImg } from "../../../ui/SignedImg";
import { scrollBehavior } from "../../../ui/stream/motion";
import { RowCheck, rowClick, RowEnd, rowFrameProps, type OpTarget, type RowOps } from "./FileOps";
import { fileKinds } from "./file-glyph";
import { Empty, FileGlyph, GitBadge, GitDot } from "./parts";

export function FilesTree({
  mid,
  sid,
  cwd,
  root,
  reveal,
  activePath,
  showHidden,
  touchedOnly = false,
  activityByPath,
  git,
  reloads,
  onOpenFile,
  onShowHidden,
  onRootGone,
  rowOps,
}: {
  mid: string;
  sid: string;
  cwd: string;
  /** The tree's top folder. */
  root: string;
  /** Folders to open so a path shows (the panel was opened at a path inside the root). */
  reveal: string[];
  /** Currently viewed file path, highlighted in the tree. */
  activePath?: string;
  showHidden: boolean;
  /** Filetree filter: show only session-touched files and their ancestor folders. */
  touchedOnly?: boolean;
  /** Canonical-path-keyed activity projection for the read/write/commit dots. */
  activityByPath?: ReadonlyMap<string, FileActivity>;
  git: GitStatus | null;
  /** The panel's refresh button: every folder shown is listed again. */
  reloads: number;
  onOpenFile: (path: string) => void;
  onShowHidden: () => void;
  /** The top folder is not on the computer (404 not_found): the panel goes elsewhere instead of saying so. */
  onRootGone?: () => void;
  /** Selecting, a row's menu, where dropped files go (files/FileOps.tsx). */
  rowOps?: RowOps;
}) {
  const cache = useMemo(() => listingCache(mid, cwd), [mid, cwd]);
  const thumbs = useStore((s) => hubHas(s.features, FILE_THUMB_FEATURE));
  // the open folders are the session's, kept in this browser (lib/panel-memory.ts)
  const openScope = `${mid}\u0000${sid}`;
  const [openState, setOpenState] = useState<{ scope: string; dirs: string[] }>(() => ({
    scope: openScope,
    dirs: withExpanded(keptOpen(mid, sid), reveal),
  }));
  const open = useMemo(
    () => (openState.scope === openScope ? openState.dirs : withExpanded(keptOpen(mid, sid), reveal)),
    [openState, openScope, mid, sid, reveal],
  );
  const prevOpenScope = useRef(openScope);
  useEffect(() => {
    if (prevOpenScope.current !== openScope) {
      prevOpenScope.current = openScope;
      setOpenState({ scope: openScope, dirs: withExpanded(keptOpen(mid, sid), reveal) });
      return;
    }
    setOpenState((cur) => {
      const base = cur.scope === openScope ? cur.dirs : keptOpen(mid, sid);
      const next = withExpanded(base, reveal);
      return cur.scope === openScope && next === base ? cur : { scope: openScope, dirs: next };
    });
  }, [openScope, mid, sid, reveal]);
  useEffect(() => {
    if (openState.scope === openScope) keepOpen(mid, sid, openState.dirs);
  }, [openScope, mid, sid, openState]);

  // What was listed before shows at once; each folder is listed again once per mount (stale while revalidating).
  const treeScope = `${mid}\u0000${cwd}\u0000${root}`;
  const seedLists = useCallback(
    (dirs: string[]) => {
      const seed: Record<string, Listed> = {};
      for (const d of dirs) {
        const l = cache.get(d);
        if (l) seed[d] = { listing: l };
      }
      return seed;
    },
    [cache],
  );
  const [listsState, setListsState] = useState<{ scope: string; map: Record<string, Listed> }>(() => ({
    scope: treeScope,
    map: seedLists([root, ...open]),
  }));
  const lists = useMemo(
    () => (listsState.scope === treeScope ? listsState.map : seedLists([root, ...open])),
    [listsState, treeScope, seedLists, root, open],
  );
  const scopeRef = useRef(treeScope);
  scopeRef.current = treeScope;
  const asked = useRef(new Set<string>());
  const rootGone = useRef({ root, onRootGone });
  useEffect(() => {
    rootGone.current = { root, onRootGone };
  });
  const aborts = useRef(new Map<string, AbortController>());
  const generation = useRef(new Map<string, number>());
  const prevTreeScope = useRef(treeScope);
  useEffect(() => {
    const live = aborts.current;
    if (prevTreeScope.current !== treeScope) {
      prevTreeScope.current = treeScope;
      asked.current.clear();
      generation.current.clear();
      setListsState({ scope: treeScope, map: seedLists([root, ...open]) });
    }
    return () => {
      live.forEach((a) => a.abort());
      live.clear();
    };
    // Reset/abort on scope change or unmount; `open` is read only when reseeding.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [treeScope, seedLists]);

  const fetchDir = useCallback(
    (dir: string) => {
      const scope = scopeRef.current;
      asked.current.add(dir);
      const n = (generation.current.get(dir) ?? 0) + 1;
      generation.current.set(dir, n);
      aborts.current.get(dir)?.abort();
      const ac = new AbortController();
      aborts.current.set(dir, ac);
      setListsState((cur) => {
        const base = cur.scope === scope ? cur.map : {};
        if (!base[dir]?.error || base[dir]?.listing) return cur.scope === scope ? cur : { scope, map: base };
        const next = { ...base };
        delete next[dir];
        return { scope, map: next };
      });
      api<FsListing>(`/machines/${enc(mid)}/fs?path=${enc(dir)}&cwd=${enc(cwd)}`, { signal: ac.signal })
        .then((l) => {
          if (scopeRef.current !== scope || generation.current.get(dir) !== n) return;
          cache.set(dir, l);
          setListsState((cur) => ({
            scope,
            map: { ...(cur.scope === scope ? cur.map : {}), [dir]: { listing: l } },
          }));
        })
        .catch((e) => {
          if (isAbort(e) || scopeRef.current !== scope || generation.current.get(dir) !== n) return;
          const top = rootGone.current;
          if (top.onRootGone && dir === top.root && e instanceof ApiError && e.status === 404 && e.code === "not_found") top.onRootGone();
          else {
            setListsState((cur) => {
              const base = cur.scope === scope ? cur.map : {};
              return { scope, map: { ...base, [dir]: { listing: base[dir]?.listing, error: errorText(e) } } };
            });
          }
        })
        .finally(() => {
          if (aborts.current.get(dir) === ac) aborts.current.delete(dir);
        });
    },
    [mid, cwd, cache],
  );

  // Touched-only mode reveals every ancestor folder of a touched file even when the user has not expanded it.
  const touchedKeys = useMemo(() => new Set(activityByPath ? activityByPath.keys() : []), [activityByPath]);
  const forcedDirs = useMemo(() => {
    if (!touchedOnly) return [] as string[];
    const dirs = new Set<string>();
    for (const key of touchedKeys) {
      for (const ancestor of ancestorKeysOfKey(key)) dirs.add(ancestor);
    }
    return [...dirs];
  }, [touchedOnly, touchedKeys]);
  const effectiveOpen = useMemo(
    () => (touchedOnly ? withExpanded(open, forcedDirs) : open),
    [touchedOnly, open, forcedDirs],
  );
  const openSet = useMemo(() => new Set(effectiveOpen), [effectiveOpen]);
  const at = useCallback((d: string) => lists[d], [lists]);
  const visible = useMemo(() => visibleDirs(root, openSet, at), [root, openSet, at]);
  const allRows = useMemo(() => treeRows(root, openSet, at, showHidden), [root, openSet, at, showHidden]);
  const rows = useMemo(
    () => (touchedOnly ? pruneRowsToTouched(allRows, touchedKeys) : allRows),
    [touchedOnly, allRows, touchedKeys],
  );

  // A folder that shows and was not listed in this mount is listed.
  useEffect(() => {
    for (const d of visible) if (!asked.current.has(d)) fetchDir(d);
  }, [visible, fetchDir, treeScope]);

  const reloadAll = useCallback(() => visible.forEach(fetchDir), [visible, fetchDir]);
  const first = useRef(true);
  useEffect(() => {
    if (first.current) first.current = false;
    else reloadAll();
    // only the refresh button: `reloadAll` changes whenever a folder opens
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reloads]);

  // The folders shown are watched; the ones that change are listed again (a folder closed meanwhile is not). The Git
  // half is the panel's (it holds the status the marks come from).
  useFsLive(mid, cwd, visible, false, (c) => {
    for (const d of c.dirs) if (visible.includes(d)) fetchDir(d);
  });

  const toggle = useCallback((dir: string) => setOpenState((cur) => ({ ...cur, dirs: toggleExpanded(cur.dirs, dir) })), []);
  // A table of icons that failed to load is asked for again as the tree renders: its rows may not (onDemand).
  fileKinds.useModule(rows.some((r) => r.kind === "entry" && !r.entry.dir));
  const treeRef = useRef<HTMLDivElement>(null);
  const lastScrolledPath = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!activePath) {
      lastScrolledPath.current = undefined;
      return;
    }
    const key = treePathKey(activePath);
    if (lastScrolledPath.current === key) return;
    const el = treeRef.current?.querySelector<HTMLElement>('[data-active="true"]');
    if (!el) return;
    lastScrolledPath.current = key;
    el.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
  }, [activePath, rows]);

  const top = rows[0];
  if (top?.depth === 0 && top.kind === "loading") {
    return (
      <div className="flex h-40 items-center justify-center">
        <Loading label={t("files-tree.loading")} />
      </div>
    );
  }
  if (top?.depth === 0 && top.kind === "error") {
    return <Empty icon="folder" title={t("files-tree.openFailed")} detail={top.error} action={<Button icon="retry" onClick={() => fetchDir(root)}>{t("files-tree.retry")}</Button>} />;
  }
  if (top?.depth === 0 && top.kind === "empty") {
    const hiddenOnly = (lists[root]?.listing?.entries?.length ?? 0) > 0;
    return <Empty icon="folder" title={hiddenOnly ? t("files-tree.hiddenOnly") : t("files-tree.emptyFolder")} action={hiddenOnly ? <Button onClick={onShowHidden}>{t("files-tree.showHidden")}</Button> : undefined} />;
  }

  return (
    <div ref={treeRef} role="tree" aria-label={t("files-tree.tree")} className="px-1.5 py-1" style={{ animation: "fade-in 160ms ease-out both" }}>
      {rows.map((r) => (
        <Row key={r.key} r={r} mid={mid} thumb={thumbs && r.kind === "entry" && !r.entry.dir && thumbable(r.entry.name, r.entry.size) ? thumbSrc(mid, r.path, cwd, THUMB_PX, r.entry.size, r.entry.mtime) : undefined} mark={r.kind === "entry" ? markFor(git, r.path, r.entry.dir) : null} activity={r.kind === "entry" ? activityByPath?.get(treePathKey(r.path)) : undefined} active={r.kind === "entry" && !r.entry.dir && sameTreePath(activePath, r.path)} onToggle={toggle} onOpenFile={onOpenFile} onRetry={fetchDir} ops={rowOps} />
      ))}
    </div>
  );
}

/** Where a row's content starts: 8px inset plus 12px per depth level (shared with ChangesPanel). */
const indent = (depth: number, extra = 0) => ({ paddingLeft: `${8 + depth * 12 + extra}px` });

/** Drawn again only when its props differ by value. The panel renders with every update of a running chat, a tree can have
 *  thousands of rows, and treeRows or a folder listed again makes equal rows and entries anew. */
const Row = memo(function Row({
  r,
  mid,
  thumb,
  mark,
  activity,
  active,
  onToggle,
  onOpenFile,
  onRetry,
  ops,
}: {
  r: TreeRow;
  mid: string;
  /** The address of its thumbnail, when the hub can ask the machine for one (`file_thumb`). */
  thumb?: string;
  /** Its letter in the Git status (lib/git-marks.ts). */
  mark: string | null;
  /** Session read/write/commit activity for this file row, when the transcript has it. */
  activity?: FileActivity;
  active: boolean;
  onToggle: (dir: string) => void;
  onOpenFile: (path: string) => void;
  onRetry: (dir: string) => void;
  ops?: RowOps;
}) {
  if (r.kind === "loading") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="flex h-7 items-center gap-2 text-[12px] text-ink-3">
        <Spinner />
        {t("files-tree.loading")}
      </div>
    );
  }
  if (r.kind === "empty") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="flex h-7 items-center text-[12px] text-ink-3">
        {t("files-tree.emptyFolder")}
      </div>
    );
  }
  if (r.kind === "more") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="py-1.5 text-[11.5px] text-ink-3">
        {t("files-tree.tooMany")}
      </div>
    );
  }
  if (r.kind === "error") {
    return (
      <div role="none" style={indent(r.depth, 28)} className="flex min-h-7 items-center gap-2 pr-3 text-[12px] text-ink-3">
        <span className="min-w-0 flex-1 truncate" title={r.error}>
          {t("files-tree.openFailedInline", { error: r.error })}
        </span>
        <Button onClick={() => onRetry(r.path)}>{t("files-tree.retry")}</Button>
      </div>
    );
  }
  const e = r.entry;
  const hidden = e.name.startsWith(".");
  const x: OpTarget = { path: r.path, name: e.name, dir: e.dir };
  const open = () => (e.dir ? onToggle(r.path) : onOpenFile(r.path));
  const picked = ops?.selecting && ops.isSelected(r.path);
  return (
    <div
      {...rowFrameProps(ops, x, open)}
      role="treeitem"
      aria-level={r.depth + 1}
      aria-expanded={e.dir ? r.expanded : undefined}
      aria-selected={ops?.selecting ? ops.isSelected(r.path) : active || undefined}
      data-active={active ? "true" : undefined}
      className={cx(
        "group/row relative flex h-7 items-center rounded-md transition-colors hover:bg-hover [@media(pointer:coarse)]:min-h-11",
        (active || picked) && "bg-hover-2 font-medium text-ink",
      )}
      // dragged into a terminal or the chat box it becomes `@path ` (lib/entry-drag.ts)
      draggable
      onDragStart={(ev) => {
        ev.dataTransfer.setData(ENTRY_DRAG_TYPE, entryPayload({ mid, path: r.path, dir: e.dir }));
        ev.dataTransfer.effectAllowed = "copy";
      }}
    >
      <RowCheck ops={ops} x={x} />
      <button
        type="button"
        onClick={rowClick(ops, x, open)}
        style={indent(r.depth)}
        data-activity={activity ? activityTint(activity) : undefined}
        className="flex h-full min-w-0 flex-1 items-center gap-1.5 pr-2 text-left text-tree-row"
        title={e.ignored ? t("files-tree.gitIgnored", { path: r.path }) : activity ? `${r.path} · ${t(`session-changes.activity_${activityTint(activity)}`)}` : r.path}
      >
        {e.dir ? <Icon name={r.expanded ? "chevron" : "chevronRight"} size={12} stroke={2.2} className="shrink-0 text-ink-3" /> : <span aria-hidden className="size-3 shrink-0" />}
        <span className={cx("flex shrink-0", e.ignored && "opacity-50")}>
          {thumb ? <ThumbGlyph src={thumb} name={e.name} /> : <FileGlyph name={e.name} dir={e.dir} size={14} />}
        </span>
        <span className={cx("truncate", active || picked ? "font-medium text-ink" : e.ignored ? "text-ink-3" : hidden ? "text-ink-2" : "text-ink")}>{e.name}</span>
        {e.symlink && <Icon name="link" size={11} className="shrink-0 text-ink-3" />}
        {!e.dir && activity && <ActivityDot activity={activity} />}
        <span className="flex-1" />
        {mark && (e.dir ? <GitDot letter={mark} /> : <GitBadge letter={mark} />)}
      </button>
      <RowEnd ops={ops} x={x} open={open} />
    </div>
  );
}, sameValue);

/** A row's thumbnail: 64px from the machine (sharp at 3x), drawn a little larger than the glyph without moving the
 *  name. The glyph shows until the picture has loaded, and stays when the machine cannot draw one. */
const THUMB_PX = 64;

function ThumbGlyph({ src, name }: { src: string; name: string }) {
  const box = useRef<HTMLSpanElement>(null);
  const [asked, setAsked] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [failed, setFailed] = useState(() => thumbFailed(src));
  const give = useRef<(() => void) | null>(null);
  useEffect(() => {
    setAsked(false);
    setLoaded(false);
    setFailed(thumbFailed(src));
    if (thumbFailed(src)) return;
    // asked once the row is near the panel's visible part, then in turn with the other rows
    const ask = () => {
      give.current = thumbSlots.take(() => setAsked(true));
    };
    const el = box.current;
    let io: IntersectionObserver | undefined;
    if (!el || typeof IntersectionObserver === "undefined") ask();
    else {
      io = new IntersectionObserver(
        (es) => {
          if (!es.some((x) => x.isIntersecting)) return;
          io?.disconnect();
          ask();
        },
        { rootMargin: "200px 0px" },
      );
      io.observe(el);
    }
    return () => {
      io?.disconnect();
      give.current?.();
      give.current = null;
    };
  }, [src]);
  const finish = (ok: boolean) => {
    give.current?.();
    give.current = null;
    if (ok) setLoaded(true);
    else {
      markThumbFailed(src);
      setFailed(true);
    }
  };
  return (
    <span ref={box} className="relative flex size-4 shrink-0 items-center justify-center" data-file-thumb={loaded ? "shown" : failed ? "failed" : "waiting"}>
      <span className={cx("flex transition-opacity duration-150", loaded && "opacity-0")}>
        <FileGlyph name={name} />
      </span>
      {asked && !failed && (
        <SignedImg
          src={src}
          alt=""
          decoding="async"
          draggable={false}
          onLoad={() => finish(true)}
          onError={() => finish(false)}
          className={cx("absolute -inset-0.5 size-5 max-w-none rounded-[5px] bg-field object-cover shadow-hairline transition-opacity duration-150", loaded ? "opacity-100" : "opacity-0")}
        />
      )}
    </span>
  );
}
