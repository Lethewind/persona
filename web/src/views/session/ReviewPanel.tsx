// Reviewing a session's changes (docs/web/review.md, #151): every file the session changed, each with its diff, drawn
// by the same code review an extension's code page has (views/extensions/DiffReview.tsx: words that changed, whitespace,
// viewed marks, folded generated and big files, keys, ranges, suggestions). A comment on lines waits in the review
// (kept per session in this browser) or goes to the message box at once; Send review sends the summary and every
// comment as one message through the session's composer, as typing it would. Logic in lib/session-review.ts.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, enc, errorText, isAbort } from "../../lib/api";
import { changeId, LineCache } from "../../lib/code-review";
import { addCodeComment, commentKey } from "../../lib/comment-target";
import { addQuote, sendDraft } from "../../lib/drafts";
import type { UIAction, UIActionResult, UIItem, UIView } from "../../lib/extension-ui";
import type { FileContent, GitCommit } from "../../lib/files";
import { splitLines } from "../../lib/file-panels";
import { shortPath } from "../../lib/format";
import { whenComposer } from "../../lib/link-more";
import { openPanel, type ReviewSpot } from "../../lib/panel";
import { relativeTo } from "../../lib/comments";
import {
  loadReview, loadReviewFile, orderedComments, pendingComment, pendingReview, reviewDiff, reviewItems, reviewMessage, reviewQuote, reviewTotals, setPendingReview, usePendingReview,
  type GitReview, type GitReviewFile, type ReviewScope, type ReviewTarget,
} from "../../lib/session-review";
import { useFsLive } from "../../lib/use-fs-live";
import { useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { NARROW, useMedia as useViewportMedia } from "../../lib/viewport";
import { Button, cx, IconButton, Loading, Menu, toast, useMenu } from "../../ui/atoms";
import { HeaderActions, type HeaderAction } from "../../ui/HeaderActions";
import { askConfirm } from "../../ui/confirm";
import { Icon } from "../../ui/icons";
import type { MenuItem } from "../../ui/menu-model";
import { t } from "../../i18n";
import { DiffView, KeysHelp, ReviewBar, ReviewKeys, ReviewProvider, ReviewToolbar, currentDiff } from "../extensions/DiffReview";
import { useReview } from "../extensions/review-context";
import type { NativeLocal } from "../extensions/native-state";
import { PanelHeader } from "../../ui/PanelHeader";
import { Empty, Segmented } from "./files/parts";
import { fileURL } from "./files/FileView";
import {
  projectWorkspaceTabs,
  WORKSPACE_DIFF_SCOPE,
  WORKSPACE_DIFF_VIEW,
  WORKSPACE_GIT_REFRESH,
  WORKSPACE_REVIEW_COMMIT,
} from "./files/workspace-tabs-placements";
import { ReviewFileTree } from "./ReviewFileTree";
import {
  filterReviewFiles,
  REVIEW_SINGLE_FILE_KEY,
  REVIEW_TREE_OPEN_KEY,
  REVIEW_TREE_WIDTH_KEY,
  reviewFileKeyStep,
} from "./review-file-tree";
import { TreePaneSplitter, useResizableTreeWidth } from "../../ui/TreePaneSplitter";
import { useMedia } from "../../ui/media-query";

/** The panel sits beside the chat (it covers it below this width). */
const besideChat = () => typeof matchMedia === "undefined" || matchMedia("(min-width: 1024px)").matches;

const targetKey = (session: string) => `persona.review.target:${session}`;

function storedFlag(key: string, fallback: boolean): boolean {
  try {
    const value = localStorage.getItem(key);
    return value === null ? fallback : value === "1";
  } catch {
    return fallback;
  }
}

function storeFlag(key: string, value: boolean) {
  try {
    localStorage.setItem(key, value ? "1" : "0");
  } catch {
    // private mode: keep the choice for this page only
  }
}

function storedTarget(session: string, scope?: ReviewScope, base?: string, target?: string, live?: boolean): ReviewTarget {
  if (scope) return { scope, ...(base ? { base } : {}), ...(target ? { target } : {}), ...(live ? { live } : {}) };
  try {
    const v = JSON.parse(localStorage.getItem(targetKey(session)) ?? "null") as ReviewTarget | null;
    if (v && (v.scope === "uncommitted" || v.scope === "branch" || v.scope === "turn" || v.scope === "session" || (v.scope === "commit" && v.base))) {
      return v.scope === "turn" || v.scope === "session" ? { scope: v.scope } : v;
    }
  } catch {
    // another build's value
  }
  return { scope: "uncommitted" };
}

type Failure = { code?: string; message: string };
type LoadRequest = { owner: GitReview; generation: number };

/** `opened`: the panel as last opened (lib/panel.ts): an opening while the panel is already up (a changed-files card's
 *  Review or file) brings its `scope` and `at` with it. */
export function ReviewPanel({ mid, sid, cwd, scope, base, target: targetHash, live, at, opened, onClose }: { mid: string; sid: string; cwd: string; scope?: ReviewScope; base?: string; target?: string; live?: boolean; at?: ReviewSpot; opened?: object; onClose: () => void }) {
  const session = `${mid}/${sid}`;
  const [target, setTargetState] = useState<ReviewTarget>(() => storedTarget(session, scope, base, targetHash, live));
  const lastOpened = useRef(opened);
  useEffect(() => {
    if (opened === lastOpened.current) return;
    lastOpened.current = opened;
    if (scope) {
      const next: ReviewTarget = { scope, ...(base ? { base } : {}), ...(targetHash ? { target: targetHash } : {}), ...(live ? { live } : {}) };
      setTargetState((t) => (t.scope === next.scope && t.base === next.base && t.target === next.target && t.live === next.live ? t : next));
    }
  }, [opened, scope, base, targetHash, live]);
  const setTarget = (t: ReviewTarget) => {
    setTargetState(t);
    try {
      localStorage.setItem(targetKey(session), JSON.stringify(t));
    } catch {
      // private mode
    }
  };
  const [res, setRes] = useState<GitReview | null>(null);
  // Only an accepted summary or an effect transition changes the owner. A render must never revive a retired request.
  const currentReview = useRef<GitReview | null>(null);
  const activeLoad = useRef<LoadRequest | null>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [loading, setLoading] = useState(true);
  const [reloads, setReloads] = useState(0);
  const [stale, setStale] = useState(false);
  const [loaded, setLoaded] = useState<Map<string, GitReviewFile>>(() => new Map());
  const [busy, setBusy] = useState("");
  const [help, setHelp] = useState(false);
  const [inside, setInside] = useState(false);
  const wide = useMedia("(min-width: 1024px)");
  const [treeOpen, setTreeOpen] = useState(() => storedFlag(REVIEW_TREE_OPEN_KEY, true));
  const [singleFile, setSingleFile] = useState(() => storedFlag(REVIEW_SINGLE_FILE_KEY, false));
  const [fileQuery, setFileQuery] = useState("");
  const [activePath, setActivePath] = useState<string | undefined>();
  const columnsRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const treePane = useResizableTreeWidth({ storageKey: REVIEW_TREE_WIDTH_KEY, containerRef: columnsRef, observeKey: treeOpen });
  const liveTurn = useStore((state) => {
    const status = (state.sessions[mid] ?? []).find((row) => row.session_id === sid)?.status;
    return status === "working" || status === "blocked";
  });
  const caches = useRef(new Map<string, LineCache>());
  const files = useRef(new Map<string, string[] | null>());
  const fileReads = useRef(new Map<string, Promise<string[] | null>>());
  const reviewGeneration = useRef(0);
  const pending = usePendingReview(session);
  const key = commentKey(mid, sid);
  const you = t("review.you");

  useEffect(() => {
    const generation = ++reviewGeneration.current;
    // The review still rendered during a transition may finish a newly clicked file load, but the new generation
    // retires every earlier request. Accepting the summary transfers that ownership synchronously below.
    currentReview.current = res;
    const retireLoads = () => {
      activeLoad.current = null;
      setBusy((current) => current === "load" ? "" : current);
    };
    retireLoads();
    if (target.scope === "commit" && !target.base) return;
    const ac = new AbortController();
    setLoading(true);
    const request =
      target.scope === "turn" || target.scope === "session"
        ? { ...target, session: sid, ...((target.live || liveTurn) && !target.target ? { live: true } : {}) }
        : target;
    loadReview(mid, cwd, request, ac.signal)
      .then((r) => {
        if (ac.signal.aborted || generation !== reviewGeneration.current) return;
        currentReview.current = r;
        retireLoads();
        setRes(r);
        setFailure(null);
        setStale(false);
        setLoaded(new Map());
        caches.current = new Map();
        files.current = new Map();
        fileReads.current = new Map();
      })
      .catch((e) => {
        if (ac.signal.aborted || generation !== reviewGeneration.current || isAbort(e)) return;
        currentReview.current = null;
        retireLoads();
        setRes(null);
        setFailure({ code: e instanceof ApiError ? (e.body.code as string | undefined) : undefined, message: errorText(e) });
      })
      .finally(() => {
        if (!ac.signal.aborted && generation === reviewGeneration.current) setLoading(false);
      });
    return () => {
      if (generation === reviewGeneration.current) {
        reviewGeneration.current += 1;
        currentReview.current = null;
        activeLoad.current = null;
      }
      ac.abort();
    };
    // `res` is the temporary owner still displayed during this transition, not a reason to start another summary.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mid, sid, cwd, target.scope, target.base, target.target, target.session, target.live, liveTurn, reloads]);

  // the agent goes on working: say the files moved, read them again when asked (not under the reader's eyes)
  useFsLive(mid, cwd, [], true, (c) => c.git && setStale(true));

  const reload = () => setReloads((n) => n + 1);
  const toggleTree = () => setTreeOpen((open) => {
    const next = !open;
    storeFlag(REVIEW_TREE_OPEN_KEY, next);
    return next;
  });
  const toggleSingleFile = () => setSingleFile((on) => {
    const next = !on;
    storeFlag(REVIEW_SINGLE_FILE_KEY, next);
    return next;
  });
  const items = useMemo(() => (res ? reviewItems(res, loaded, key ? pending.comments : [], you) : []), [res, loaded, pending.comments, key, you]);
  const itemByPath = useMemo(() => new Map(items.map((it) => [it.path ?? "", it])), [items]);
  const effectiveQuery = wide ? fileQuery : "";
  const visibleFiles = useMemo(() => filterReviewFiles(res?.files ?? [], effectiveQuery), [res?.files, effectiveQuery]);
  const visiblePaths = useMemo(() => visibleFiles.map((file) => file.path), [visibleFiles]);
  useEffect(() => {
    setActivePath((current) => (current && res?.files.some((file) => file.path === current) ? current : res?.files[0]?.path));
  }, [res]);
  useEffect(() => {
    if (!visiblePaths.length) return;
    setActivePath((current) => (current && visiblePaths.includes(current) ? current : visiblePaths[0]));
  }, [visiblePaths]);
  const visiblePathKey = visiblePaths.join("\n");
  useEffect(() => {
    if (singleFile || !res?.files.length) return;
    const onScroll = () => requestAnimationFrame(() => {
      const current = currentDiff()?.dataset.diffPath;
      if (current) setActivePath(current);
    });
    document.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => document.removeEventListener("scroll", onScroll, { capture: true });
  }, [singleFile, res?.files.length, visiblePathKey]);
  useEffect(() => {
    if (!singleFile) return;
    contentRef.current?.scrollTo?.({ top: 0 });
  }, [singleFile, activePath]);
  const fileOf = useCallback((path: string) => (res ? (loaded.get(path) ?? res.files.find((f) => f.path === path)) : undefined), [res, loaded]);
  const count = key ? pending.comments.length : 0;
  const view = useMemo<UIView>(
    () => ({
      sections: [{ items }],
      ...(key && res
        ? {
            review: {
              count,
              name: "body",
              placeholder: t("review.summary"),
              value: pending.note,
              buttons: [
                { title: t("review.send"), action: { id: "send" } },
                { title: t("review.compose"), action: { id: "compose" } },
              ],
              discard: { id: "discard" },
            },
          }
        : {}),
    }),
    [items, key, res, count, pending.note],
  );

  // a comment's card brought the review back: its file and line; a changed-files card's file (#5157): the file, by its
  // full path, once the review of the scope it asked for is in. Each opening goes there once, also when the panel was
  // already open. A card's file the review does not list, or a review that cannot be read, opens the file instead.
  const went = useRef<ReviewSpot | undefined>(undefined);
  useEffect(() => {
    if (!at || went.current === at || loading) return;
    const showFile = () => openPanel({ kind: "file", mid, path: at.path, cwd, sid }, { replace: true });
    if (failure) {
      went.current = at;
      if (at.file) showFile();
      return;
    }
    // the scope this opening asked for, once the panel has taken it and its review is in
    const wanted = scope && scope !== "commit" ? scope : target.scope;
    if (!res || target.scope !== wanted || res.scope !== wanted) return;
    const path = relativeTo(res.root, at.path);
    const hasFile = items.some((it) => it.path === path);
    if (!hasFile) {
      went.current = at;
      if (at.file) showFile();
      return;
    }
    if (fileQuery && !visiblePaths.includes(path)) setFileQuery("");
    if (singleFile && activePath !== path) {
      setActivePath(path);
      return;
    }
    if (!singleFile && activePath !== path) setActivePath(path);
    const selector = `[data-diff-path="${CSS.escape(path)}"]`;
    if (singleFile && !(contentRef.current ?? document).querySelector(selector)) return;
    went.current = at;
    requestAnimationFrame(() => {
      const d = (contentRef.current ?? document).querySelector(selector);
      const line = at.line === undefined ? null : d?.querySelector(`[data-ln="${at.old ? "old" : "new"}"][data-n="${at.line}"]`);
      (line ?? d)?.scrollIntoView({ block: line ? "center" : "start" });
    });
  }, [at, scope, res, items, loading, failure, target.scope, mid, sid, cwd, singleFile, activePath, fileQuery, visiblePaths]);

  /** The lines of a file on disk (the new side), read once per review. */
  const fileLines = (path: string): Promise<string[] | null> => {
    const cache = files.current;
    if (cache.has(path)) return Promise.resolve(cache.get(path)!);
    const reads = fileReads.current;
    const pending = reads.get(path);
    if (pending) return pending;
    const root = res?.root ?? cwd;
    const read = (async () => {
      try {
        let offset = 0;
        let text = "";
        let revision = "";
        do {
          const f = await api<FileContent>(fileURL(mid, `${root.replace(/\/+$/, "")}/${path}`, cwd, offset));
          if (typeof f.text !== "string" || (revision && f.revision && revision !== f.revision)) return null;
          revision ||= f.revision || "";
          text += f.text;
          const next = f.next ?? 0;
          if ((next > 0 && next <= offset) || (!next && f.truncated)) return null;
          offset = next;
        } while (offset > 0);
        const lines = splitLines(text);
        if (files.current !== cache) return null;
        cache.set(path, lines);
        return lines;
      } catch {
        return null;
      }
    })();
    reads.set(path, read);
    void read.finally(() => reads.delete(path));
    return read;
  };

  const fetch = async (a: UIAction, v: Record<string, string> = {}, load?: LoadRequest): Promise<UIActionResult | null> => {
    const path = v.path ?? "";
    if (a.id === "context") {
      const lines = await fileLines(path);
      if (!lines) return null;
      return { lines: { path, side: "new", start: 1, lines, total: lines.length } };
    }
    if (a.id === "load") {
      const f = fileOf(path);
      const owner = load?.owner ?? res;
      const generation = load?.generation ?? reviewGeneration.current;
      if (!f || !owner || generation !== reviewGeneration.current || owner !== currentReview.current) return null;
      const retired = () => generation !== reviewGeneration.current || owner !== currentReview.current || Boolean(load && activeLoad.current !== load);
      try {
        const got = await loadReviewFile(mid, cwd, owner, f);
        if (!got || retired()) return null;
        // too big even on its own: said, not offered again
        setLoaded((m) => new Map(m).set(path, got.big ? { ...got, hunks: [], huge: true } : got));
        return {};
      } catch (e) {
        if (retired()) return null;
        toast(errorText(e), "error");
        return null;
      }
    }
    return null;
  };

  const shownLine = (path: string) => (n: number) => {
    const it = itemByPath.get(path);
    return it ? caches.current.get(changeId(path, it.revision, it.hunks))?.get(n) : undefined;
  };
  const pick = (v: Record<string, string>) => ({ side: (v.side === "old" ? "old" : "new") as "old" | "new", line: Number(v.line), ...(v.start_line ? { start_line: Number(v.start_line) } : {}) });
  const where = { mid, sid, cwd };

  const send = async (note: string) => {
    if (!key || !res) return;
    const list = orderedComments(pendingReview(session).comments, res.files);
    if (!list.length && !note.trim()) return;
    // kept until it has gone: a send that fails leaves the review as it was, the summary too
    setPendingReview(session, { comments: pendingReview(session).comments, note });
    const text = reviewMessage(list, note, where);
    setBusy("send");
    whenComposer(
      key,
      async (c) => {
        const ok = c.ready?.() === false ? false : await c.send(text);
        setBusy("");
        if (ok) {
          setPendingReview(session, { comments: [] });
          toast(t("review.sent", { count: list.length }), "ok");
          if (!besideChat()) onClose(); // a phone: back to the chat it went to
        } else toast(t("review.not_sent"), "error");
      },
      () => {
        setBusy("");
        toast(t("review.no_box"), "error");
      },
      1500,
    );
  };

  const compose = (note: string) => {
    if (!key || !res) return;
    const list = orderedComments(pendingReview(session).comments, res.files);
    for (const c of list) addQuote(key, reviewQuote(c, where), false);
    if (note.trim()) sendDraft(key, { type: "append", text: note.trim() });
    setPendingReview(session, { comments: [] });
    toast(t("review.composed", { count: list.length }), "ok");
    if (!besideChat()) onClose();
  };

  const act = (a: UIAction, v: Record<string, string> = {}) => {
    switch (a.id) {
      case "draft": {
        const f = fileOf(v.path ?? "");
        if (!f || !res || !v.body?.trim()) return;
        const c = pendingComment(f, pick(v), v.body.trim(), reviewDiff(res), shownLine(f.path));
        const now = pendingReview(session);
        setPendingReview(session, { ...now, comments: [...now.comments, c] });
        return;
      }
      case "comment": {
        const f = fileOf(v.path ?? "");
        if (!f || !res || !key || !v.body?.trim()) return;
        const c = pendingComment(f, pick(v), v.body.trim(), reviewDiff(res), shownLine(f.path));
        addCodeComment(key, reviewQuote(c, where), c.body);
        return;
      }
      case "remove": {
        const now = pendingReview(session);
        setPendingReview(session, { ...now, comments: now.comments.filter((c) => c.id !== v.thread) });
        return;
      }
      case "load": {
        if (!res || res !== currentReview.current) return;
        const request: LoadRequest = { owner: res, generation: reviewGeneration.current };
        activeLoad.current = request;
        setBusy("load");
        void fetch(a, v, request).finally(() => {
          if (activeLoad.current !== request) return;
          activeLoad.current = null;
          if (request.generation === reviewGeneration.current && request.owner === currentReview.current) setBusy("");
        });
        return;
      }
      case "send":
        void send(v.body ?? "");
        return;
      case "compose":
        compose(v.body ?? "");
        return;
      case "discard":
        void askConfirm({ title: t("review.discard_title"), message: t("review.discard_confirm", { count }), confirmLabel: t("review.discard_action"), destructive: true }).then((ok) => ok && setPendingReview(session, { comments: [] }));
    }
  };

  const totals = res ? reviewTotals(res.files) : null;
  const activeIndex = activePath ? visiblePaths.indexOf(activePath) : -1;
  const stepFile = (direction: -1 | 1) => {
    if (!visiblePaths.length) return;
    const current = activeIndex >= 0 ? activeIndex : direction < 0 ? 0 : -1;
    const next = Math.min(visiblePaths.length - 1, Math.max(0, current + direction));
    setActivePath(visiblePaths[next]);
  };
  const selectFile = (path: string) => {
    if (effectiveQuery && !visiblePaths.includes(path)) setFileQuery("");
    setActivePath(path);
    if (!singleFile) document.querySelector(`[data-diff-path="${CSS.escape(path)}"]`)?.scrollIntoView({ block: "start" });
  };
  const subtitle = res
    ? [res.head?.branch || (res.head ? t("review.detached") : ""), t("review.files", { count: res.files.length }), totals && res.files.length ? `+${totals.added} −${totals.deleted}` : ""].filter(Boolean).join(" · ")
    : shortPath(cwd);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useViewportMedia(NARROW);
  const workspacePlacement = useMemo(
    () => projectWorkspaceTabs(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const diffViewVis = workspacePlacement.visibility[WORKSPACE_DIFF_VIEW];
  const diffScopeVis = workspacePlacement.visibility[WORKSPACE_DIFF_SCOPE];
  const reviewCommitVis = workspacePlacement.visibility[WORKSPACE_REVIEW_COMMIT];
  const refreshVis = workspacePlacement.visibility[WORKSPACE_GIT_REFRESH];
  const filesMenu = useMenu();
  const fileItems: MenuItem[] = (res?.files ?? []).map((f) => ({
    key: f.path,
    label: f.path,
    hint: f.binary ? t("review.binary") : `+${f.added} −${f.deleted}`,
    onSelect: () => selectFile(f.path),
  }));
  const treeToggleAction: HeaderAction | null = wide && res && res.files.length > 1 && diffViewVis !== "hidden" ? {
    key: "review-tree",
    node: (
      <span data-ui-placement={WORKSPACE_DIFF_VIEW} className="inline-flex shrink-0 items-center">
        {/* projected core/files.diff-view tree toggle */}
        <IconButton icon="sidebar" label={treeOpen ? t("review.hide_tree") : t("review.show_tree")} onClick={toggleTree} />
      </span>
    ),
    menu: [
      // overflow row for projected core/files.diff-view tree toggle
      { key: "review-tree", label: treeOpen ? t("review.hide_tree") : t("review.show_tree"), icon: "sidebar", onSelect: toggleTree },
    ],
  } : null;
  const reloadAction: HeaderAction | null = refreshVis !== "hidden" ? {
    key: "review-reload",
    node: (
      <span data-ui-placement={WORKSPACE_GIT_REFRESH} className="inline-flex shrink-0 items-center">
        {/* projected core/files.git-refresh action */}
        <IconButton icon="retry" label={t("review.reload")} onClick={reload} disabled={loading && Boolean(res)} />
      </span>
    ),
    menu: [
      // overflow row for projected core/files.git-refresh
      { key: "review-reload", label: t("review.reload"), icon: "retry", disabled: loading && Boolean(res), onSelect: reload },
    ],
  } : null;
  const headerItems: HeaderAction[] = [
    ...(treeToggleAction && diffViewVis === "pinned" ? [treeToggleAction] : []),
    ...(reloadAction && refreshVis === "pinned" ? [reloadAction] : []),
  ];
  const headerMore: MenuItem[] = [
    ...(treeToggleAction && diffViewVis === "more" ? treeToggleAction.menu : []),
    ...(reloadAction && refreshVis === "more" ? reloadAction.menu : []),
  ];

  return (
    <div
      className="flex min-h-0 flex-1 flex-col outline-none"
      tabIndex={-1}
      data-review-panel=""
      onFocus={() => setInside(true)}
      onBlur={(e) => !e.currentTarget.contains(e.relatedTarget as Node | null) && setInside(false)}
      onPointerDown={(e) => {
        // the keys (n / p, j / k, v…) are the review's while the reader is in it
        if (e.target === e.currentTarget || !(e.target as HTMLElement).closest("input,textarea,button,a,[tabindex]")) e.currentTarget.focus({ preventScroll: true });
      }}
      onKeyDown={(event) => {
        if (!singleFile) return;
        const direction = reviewFileKeyStep(event);
        if (!direction) return;
        event.preventDefault();
        stepFile(direction);
      }}
    >
      <PanelHeader
        icon="pullRequest"
        title={t("review.title")}
        subtitle={subtitle}
        onClose={onClose}
        actions={
          <>
            {res && res.files.length > 1 && (
              <>
                {/* host-owned jump-to-file menu inside code review */}
                <IconButton icon="list" label={t("review.jump")} onClick={filesMenu.open} />
                {filesMenu.anchor && (
                  // jump-to-file dropdown menu inside code review
                  <Menu items={fileItems} anchor={filesMenu.anchor} onClose={filesMenu.close} align="right" width={320} header={t("review.files", { count: res.files.length })} />
                )}
              </>
            )}
            {(headerItems.length > 0 || headerMore.length > 0) && (
              <HeaderActions items={headerItems} menu={headerMore} label={t("session-filespanel.more")} />
            )}
          </>
        }
      />
      {(diffScopeVis !== "hidden" || reviewCommitVis !== "hidden") && (
        <ScopeBar
          mid={mid}
          cwd={cwd}
          target={target}
          res={res}
          showScope={diffScopeVis !== "hidden"}
          showCommitPicker={reviewCommitVis !== "hidden"}
          onChange={setTarget}
        />
      )}
      {stale && res && (
        <div className="flex shrink-0 items-center gap-2 border-b border-line bg-accent-tint/50 px-3 py-1.5 text-label text-accent-ink" data-review-stale="">
          <Icon name="info" size={13} className="shrink-0" />
          <span className="min-w-0 flex-1 truncate">{t("review.stale")}</span>
          {/* reloads stale review banner after working tree changes */}
          <button type="button" onClick={reload} className="h-6 shrink-0 rounded-chip px-2 font-medium whitespace-nowrap transition-colors hover:bg-hover">
            {t("review.reload")}
          </button>
        </div>
      )}
      <div ref={columnsRef} className="flex min-h-0 flex-1 flex-col lg:flex-row">
        {target.scope === "commit" && !target.base ? (
          <Empty icon="commit" title={t("review.pick_commit")} detail={t("review.pick_commit_detail")} />
        ) : !res && loading ? (
          <div className="flex h-40 items-center justify-center">
            <Loading label={t("review.reading")} />
          </div>
        ) : failure ? (
          <Failed failure={failure} cwd={cwd} target={target} onRetry={reload} onScope={(s) => setTarget({ scope: s })} />
        ) : res && res.files.length === 0 ? (
          <Clean res={res} onScope={(s) => setTarget({ scope: s })} />
        ) : res ? (
          <ReviewProvider view={view} page={`${session}:${target.scope}:${res.base.hash ?? ""}:${res.target?.hash ?? ""}:${reloads}`} fetch={fetch} nativeCaches={caches.current}>
            <ReviewWorkspace
              view={view}
              items={items}
              activePath={activePath}
              activeIndex={activeIndex}
              singleFile={singleFile}
              onToggleSingleFile={toggleSingleFile}
              onStepFile={stepFile}
              onHelp={() => setHelp(true)}
              act={act}
              busy={busy}
              fetch={fetch}
              fileOf={fileOf}
              noteOf={noteOf}
              loading={loading}
              truncated={res.truncated}
              truncatedCount={res.files.length}
              readOnly={!key}
              contentRef={contentRef}
              treeProps={{
                files: visibleFiles,
                activePath,
                query: fileQuery,
                onQueryChange: setFileQuery,
                onSelect: selectFile,
              }}
              wide={wide}
              treeOpen={wide && treeOpen}
              showDiffViewToggle={diffViewVis !== "hidden"}
              treePane={treePane}
            />
            {inside && <ReviewKeys onHelp={() => setHelp(true)} />}
            <KeysHelp open={help} onClose={() => setHelp(false)} />
          </ReviewProvider>
        ) : null}
      </div>
    </div>
  );
}

type ReviewWorkspaceProps = {
  view: UIView;
  items: UIItem[];
  activePath?: string;
  activeIndex: number;
  singleFile: boolean;
  onToggleSingleFile: () => void;
  onStepFile: (direction: -1 | 1) => void;
  onHelp: () => void;
  act: (action: UIAction, values?: Record<string, string>) => void;
  busy: string;
  fetch: (action: UIAction, values?: Record<string, string>, load?: LoadRequest) => Promise<UIActionResult | null>;
  fileOf: (path: string) => GitReviewFile | undefined;
  noteOf: (file: GitReviewFile | undefined) => string | undefined;
  loading: boolean;
  truncated?: boolean;
  truncatedCount: number;
  readOnly: boolean;
  contentRef: React.RefObject<HTMLDivElement | null>;
  treeProps: {
    files: ReturnType<typeof filterReviewFiles>;
    activePath?: string;
    query: string;
    onQueryChange: (query: string) => void;
    onSelect: (path: string) => void;
  };
  wide: boolean;
  treeOpen: boolean;
  showDiffViewToggle: boolean;
  treePane: ReturnType<typeof useResizableTreeWidth>;
};

/** Drawn inside the provider: the tree and diff cards therefore read and write one Viewed state. */
function ReviewWorkspace({
  view, items, activePath, activeIndex, singleFile, onToggleSingleFile, onStepFile, onHelp, act, busy, fetch, fileOf, noteOf,
  loading, truncated, truncatedCount, readOnly, contentRef, treeProps, wide, treeOpen, showDiffViewToggle, treePane,
}: ReviewWorkspaceProps) {
  const review = useReview();
  const shown = singleFile ? items.filter((item) => item.path === activePath) : items;
  return (
    <>
      {treeOpen && (
        <nav
          id="review-tree-pane"
          aria-label={t("review.files_label")}
          className="min-h-0 shrink-0 border-b border-line lg:h-full lg:border-b-0 lg:border-r"
          style={{ width: treePane.width }}
          data-review-tree-pane=""
        >
          <ReviewFileTree
            {...treeProps}
            viewed={review.viewed}
            onToggleViewed={review.setViewed}
          />
        </nav>
      )}
      {treeOpen && (
        <TreePaneSplitter
          value={treePane.width}
          min={treePane.min}
          max={treePane.max}
          onResize={treePane.setWidth}
          onCommit={treePane.commitWidth}
          onReset={treePane.resetWidth}
          label={t("review.resize_label")}
          title={t("review.resize_title")}
          controls="review-tree-pane"
          className="hidden lg:flex"
        />
      )}
      <div ref={contentRef} className="min-h-0 min-w-0 flex-1 overflow-y-auto">
        <div className={cx("@container flex flex-col gap-3 px-3 pt-3 pb-4 transition-opacity", loading && "opacity-60")} data-review-files="">
          <ReviewToolbar view={view} onHelp={onHelp} />
          {showDiffViewToggle && (
            <div className="flex flex-wrap items-center gap-2 text-tree-row" data-ui-placement={WORKSPACE_DIFF_VIEW}>
              {/* projected core/files.diff-view single-file switch */}
              <button
                type="button"
                role="switch"
                aria-checked={singleFile}
                onClick={onToggleSingleFile}
                className={cx("flex h-7 items-center gap-1.5 rounded-control px-2 whitespace-nowrap transition-colors hover:bg-hover", singleFile ? "text-accent-ink" : "text-ink-3")}
                data-review-single-file=""
              >
                <Icon name={singleFile ? "fileDiff" : "list"} size={13} />
                {t("review.one_file")}
              </button>
              {singleFile && wide && (
                <div className="flex items-center gap-0.5" aria-label={t("review.one_file")}>
                  {/* steps to previous file in single-file review mode */}
                  <button type="button" aria-label={t("review.previous_file")} onClick={() => onStepFile(-1)} disabled={activeIndex <= 0} className="flex size-7 items-center justify-center rounded-control text-ink-2 transition-colors hover:bg-hover disabled:text-ink-3">
                    <Icon name="chevronLeft" size={14} />
                  </button>
                  <span className="min-w-[4.5ch] text-center text-tree-row text-ink-2 tabular-nums">{Math.max(0, activeIndex + 1)} / {treeProps.files.length}</span>
                  {/* steps to next file in single-file review mode */}
                  <button type="button" aria-label={t("review.next_file")} onClick={() => onStepFile(1)} disabled={activeIndex < 0 || activeIndex >= treeProps.files.length - 1} className="flex size-7 items-center justify-center rounded-control text-ink-2 transition-colors hover:bg-hover disabled:text-ink-3">
                    <Icon name="chevronRight" size={14} />
                  </button>
                </div>
              )}
            </div>
          )}
          {readOnly && <p className="rounded-control bg-field px-3 py-2 text-label text-ink-3">{t("review.read_only")}</p>}
          {truncated && <p className="rounded-control bg-orange-tint px-3 py-2 text-label text-orange">{t("review.truncated", { count: truncatedCount })}</p>}
          {shown.map((it) => (
            <PersistentDiffView key={it.key} item={it} act={act} busy={busy} fetch={fetch} note={noteOf(fileOf(it.path ?? ""))} room="calc(100cqw - 1.5rem)" askToLoad />
          ))}
          <ReviewBar
            view={view}
            act={act}
            busy={busy}
            fileNav={singleFile ? { index: activeIndex, total: treeProps.files.length, onStep: onStepFile } : undefined}
          />
        </div>
      </div>
    </>
  );
}

/** A web session's DiffView gets a path-scoped local store, so unmounting in one-file mode keeps open boxes and text. */
function PersistentDiffView({ item, act, busy, fetch, note, room, askToLoad }: {
  item: UIItem;
  act: (action: UIAction, values?: Record<string, string>) => void;
  busy: string;
  fetch: (action: UIAction, values?: Record<string, string>, load?: LoadRequest) => Promise<UIActionResult | null>;
  note?: string;
  room: string;
  askToLoad: boolean;
}) {
  const review = useReview();
  const path = item.path ?? "";
  const stateStore = useMemo<NativeLocal>(() => ({
    get: <T,>(name: string): T | undefined => review.transient.get<T>(`${path}:${name}`),
    set: <T,>(name: string, value: T) => review.transient.set(`${path}:${name}`, value),
    clear: (name: string) => review.transient.set(`${path}:${name}`, undefined),
  }), [review, path]);
  return <DiffView item={item} act={act} busy={busy} stateStore={stateStore} fetch={fetch} note={note} room={room} askToLoad={askToLoad} />;
}

/** What a file shown without its lines says instead of "no changes". */
function noteOf(f: GitReviewFile | undefined): string | undefined {
  if (!f || f.hunks?.length) return undefined;
  if (f.refused) return t("review.refused");
  if (f.huge) return t("review.too_big");
  if (f.status === "added" && !f.added) return t("review.empty_file");
  if (f.status === "deleted" && !f.deleted) return t("review.empty_file");
  if (f.status === "type_changed" || f.status === "modified") return t("review.mode_only");
  return undefined;
}

type GitBranchChoice = { name: string; current?: boolean; remote?: boolean; hash?: string; subject?: string };

/** The scopes, and what the files are compared with: HEAD, a branch pair or default fork point, a commit
 *  (picked from the recent ones), the latest turn checkpoint, or the whole session. */
function ScopeBar({ mid, cwd, target, res, showScope, showCommitPicker, onChange }: {
  mid: string;
  cwd: string;
  target: ReviewTarget;
  res: GitReview | null;
  showScope: boolean;
  showCommitPicker: boolean;
  onChange: (t: ReviewTarget) => void;
}) {
  const menu = useMenu();
  const baseBranchMenu = useMenu();
  const targetBranchMenu = useMenu();
  const [commits, setCommits] = useState<GitCommit[] | null>(null);
  const [branches, setBranches] = useState<GitBranchChoice[] | null>(null);
  const anchor = useRef<HTMLElement | null>(null);
  useEffect(() => {
    setCommits(null);
    setBranches(null);
  }, [mid, cwd]);
  const openCommits = async (el: HTMLElement | null) => {
    menu.openAt(el);
    if (commits) return;
    try {
      const r = await api<{ commits: GitCommit[] }>(`/machines/${enc(mid)}/git/log?cwd=${enc(cwd)}&limit=30`);
      setCommits(r.commits);
    } catch (e) {
      menu.close();
      toast(errorText(e), "error");
    }
  };
  const loadBranches = async (closer: () => void) => {
    if (branches) return;
    try {
      const r = await api<{ branches: GitBranchChoice[] }>(`/machines/${enc(mid)}/git/branches?cwd=${enc(cwd)}`);
      setBranches(r.branches ?? []);
    } catch (e) {
      closer();
      toast(errorText(e), "error");
    }
  };
  const openBaseBranches = async (el: HTMLElement | null) => {
    baseBranchMenu.openAt(el);
    await loadBranches(baseBranchMenu.close);
  };
  const openTargetBranches = async (el: HTMLElement | null) => {
    targetBranchMenu.openAt(el);
    await loadBranches(targetBranchMenu.close);
  };
  const base = res && res.scope === target.scope ? res.base : null;
  const against =
    target.scope === "uncommitted"
      ? base?.empty
        ? t("review.against_empty")
        : t("review.against_head", { sha: base?.short ?? "HEAD" })
      : target.scope === "branch"
        ? res?.scope === "branch" && res.target?.ref && base?.ref
          ? t("review.against_branch_pair", { target: res.target.ref, ref: base.ref, sha: base.short ?? "" })
          : base?.ref
            ? t("review.against_branch", { ref: base.ref, sha: base.short ?? "" })
            : ""
        : target.scope === "turn"
          ? res?.scope === "turn" && res.target?.working
            ? t("review.turn_live", { sha: base?.short ?? "HEAD" })
            : res?.scope === "turn" && res.target?.short
              ? t("review.turn_done", { sha: res.target.short })
              : t("review.reading")
          : target.scope === "session"
            ? res?.scope === "session" && res.target?.working
              ? t("review.session_live", { sha: base?.short ?? "HEAD" })
              : res?.scope === "session" && res.target?.short
                ? t("review.session_done", { sha: res.target.short })
                : t("review.reading")
            : "";
  const items: MenuItem[] = commits
    ? commits.map((c, i) => ({
        key: c.hash,
        label: c.subject || c.short,
        hint: c.short,
        radio: true,
        checked: target.base === c.hash,
        // the newest: nothing since it but what is not committed
        detail: i === 0 ? t("review.newest_commit") : undefined,
        onSelect: () => onChange({ scope: "commit", base: c.hash }),
      }))
    : [
      // loading placeholder row for commit selector menu
      { key: "loading", label: t("review.reading"), disabled: true, onSelect: () => {} },
    ];
  const branchHint = (b: GitBranchChoice) => (b.current ? t("review.branch_current") : b.remote ? t("review.branch_remote") : b.hash);
  const baseBranchItems: MenuItem[] = branches
    ? [
        // default base branch option in review branch selector
        {
          key: "__default__",
          label: t("review.branch_default"),
          radio: true,
          checked: !target.base,
          onSelect: () => onChange({ scope: "branch", ...(target.target ? { target: target.target } : {}) }),
        },
        ...branches.map((b) => ({
          key: b.name,
          label: b.name,
          hint: branchHint(b),
          radio: true,
          checked: target.base === b.name,
          onSelect: () => onChange({ scope: "branch", base: b.name, ...(target.target ? { target: target.target } : {}) }),
        })),
      ]
    : [
      // loading placeholder row for base branch selector
      { key: "loading", label: t("review.reading"), disabled: true, onSelect: () => {} },
    ];
  const targetBranchItems: MenuItem[] = branches
    ? [
        // working tree option in review target branch selector
        {
          key: "__working__",
          label: t("review.branch_working_tree"),
          radio: true,
          checked: !target.target,
          onSelect: () => onChange({ scope: "branch", ...(target.base ? { base: target.base } : {}) }),
        },
        ...branches.map((b) => ({
          key: b.name,
          label: b.name,
          hint: branchHint(b),
          radio: true,
          checked: target.target === b.name,
          onSelect: () => onChange({ scope: "branch", ...(target.base ? { base: target.base } : {}), target: b.name }),
        })),
      ]
    : [
      // loading placeholder row for target branch selector
      { key: "loading", label: t("review.reading"), disabled: true, onSelect: () => {} },
    ];
  const baseBranchLabel = target.base || base?.ref || t("review.branch_default");
  const targetBranchLabel = target.target || res?.target?.ref || t("review.branch_working_tree");
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1.5 border-b border-line px-3 py-2">
      {showScope && (
        <span data-ui-placement={WORKSPACE_DIFF_SCOPE} className="inline-flex shrink-0 items-center">
          <Segmented<ReviewScope>
            label={t("review.scope")}
            value={target.scope}
            options={[
              ["uncommitted", t("review.uncommitted")],
              ["branch", t("review.branch")],
              ["turn", t("review.this_turn")],
              ["session", t("review.whole_session")],
              ["commit", t("review.since")],
            ]}
            onChange={(s) => {
              if (s === "commit") void openCommits(anchor.current);
              else onChange({ scope: s });
            }}
          />
        </span>
      )}
      {target.scope === "commit" ? (
        showCommitPicker && (
          // projected core/files.review-commit picker
          <button
            ref={(el) => {
              anchor.current = el;
            }}
            type="button"
            onClick={(e) => void openCommits(e.currentTarget)}
            className="flex h-7 min-w-0 flex-1 items-center gap-1.5 rounded-control px-2 text-left text-label text-ink-2 transition-colors hover:bg-hover"
            data-review-commit=""
            data-ui-placement={WORKSPACE_REVIEW_COMMIT}
          >
            <Icon name="commit" size={13} className="shrink-0 text-ink-3" />
            <span className="min-w-0 flex-1 truncate">{base?.short ? t("review.since_commit", { sha: base.short, subject: base.subject ?? "" }) : t("review.pick_commit")}</span>
            <Icon name="chevron" size={11} stroke={2.2} className="shrink-0 text-ink-3" />
          </button>
        )
      ) : target.scope === "branch" ? (
        <div
          ref={(el) => {
            anchor.current = el;
          }}
          className="flex w-full min-w-0 items-center gap-1.5 text-label text-ink-2"
        >
          {showCommitPicker && (
            <>
              {/* projected core/files.review-commit base branch selector */}
              <button
                type="button"
                onClick={(e) => void openBaseBranches(e.currentTarget)}
                className="inline-flex h-7 max-w-[180px] items-center gap-1 rounded-control border border-line bg-surface px-2 text-left text-label text-ink-2 transition-colors hover:bg-hover"
                data-review-branch-base=""
                data-ui-placement={WORKSPACE_REVIEW_COMMIT}
                title={t("review.branch_base_header")}
              >
                <Icon name="branch" size={12} className="shrink-0 text-ink-3" />
                <span className="min-w-0 truncate">{baseBranchLabel}</span>
                <Icon name="chevron" size={10} stroke={2.2} className="shrink-0 text-ink-3" />
              </button>
              <span className="text-submeta text-ink-3" aria-hidden="true">→</span>
              {/* projected core/files.review-commit target branch selector */}
              <button
                type="button"
                onClick={(e) => void openTargetBranches(e.currentTarget)}
                className="inline-flex h-7 max-w-[180px] items-center gap-1 rounded-control border border-line bg-surface px-2 text-left text-label text-ink-2 transition-colors hover:bg-hover"
                data-review-branch-target=""
                data-ui-placement={WORKSPACE_REVIEW_COMMIT}
                title={t("review.branch_target_header")}
              >
                <span className="min-w-0 truncate">{targetBranchLabel}</span>
                <Icon name="chevron" size={10} stroke={2.2} className="shrink-0 text-ink-3" />
              </button>
            </>
          )}
          {against && (
            <span className="min-w-0 flex-1 truncate text-submeta text-ink-3" title={base?.subject}>
              {against}
            </span>
          )}
        </div>
      ) : (
        <span
          ref={(el) => {
            anchor.current = el;
          }}
          className="min-w-0 flex-1 truncate text-submeta text-ink-3" title={base?.subject}>
          {against}
        </span>
      )}
      {menu.anchor && (
        // commit selector dropdown menu for core/files.review-commit
        <Menu items={items} anchor={menu.anchor} onClose={menu.close} align="right" width={300} header={t("review.since_header")} />
      )}
      {baseBranchMenu.anchor && (
        // base branch selector dropdown menu for core/files.review-commit
        <Menu items={baseBranchItems} anchor={baseBranchMenu.anchor} onClose={baseBranchMenu.close} align="left" width={260} header={t("review.branch_base_header")} />
      )}
      {targetBranchMenu.anchor && (
        // target branch selector dropdown menu for core/files.review-commit
        <Menu items={targetBranchItems} anchor={targetBranchMenu.anchor} onClose={targetBranchMenu.close} align="left" width={260} header={t("review.branch_target_header")} />
      )}
    </div>
  );
}

function Clean({ res, onScope }: { res: GitReview; onScope: (s: ReviewScope) => void }) {
  const [title, detail] =
    res.scope === "uncommitted"
      ? [t("review.clean_uncommitted"), t("review.clean_uncommitted_detail")]
      : res.scope === "branch"
        ? [t("review.clean_branch", { ref: res.base.ref ?? "" }), t("review.clean_branch_detail")]
        : res.scope === "turn"
          ? [t("review.clean_turn"), t("review.clean_turn_detail")]
          : res.scope === "session"
            ? [t("review.clean_session"), t("review.clean_session_detail")]
            : [t("review.clean_since", { sha: res.base.short ?? "" }), undefined];
  return (
    <Empty
      icon="check"
      title={title}
      detail={detail}
      action={
        res.scope === "uncommitted"
          ? // empty-state fallback switch to branch review
            <Button icon="branch" onClick={() => onScope("branch")}>{t("review.review_branch")}</Button>
          : res.scope === "branch"
            ? // empty-state fallback switch to uncommitted review
              <Button onClick={() => onScope("uncommitted")}>{t("review.review_uncommitted")}</Button>
            : undefined
      }
    />
  );
}

function Failed({ failure, cwd, target, onRetry, onScope }: { failure: Failure; cwd: string; target: ReviewTarget; onRetry: () => void; onScope: (s: ReviewScope) => void }) {
  switch (failure.code) {
    case "not_git":
      return <Empty icon="git" title={t("review.not_git")} detail={shortPath(cwd)} />;
    case "no_folder":
      return <Empty icon="folder" title={t("review.no_folder")} detail={shortPath(cwd)} />;
    case "node_outdated":
      return <Empty icon="warning" title={t("review.outdated")} detail={t("review.outdated_detail")} />;
    case "no_default_branch":
      return <Empty icon="branch" title={t("review.no_default_branch")} detail={t("review.no_default_branch_detail")} action={
        // error recovery fallback to uncommitted review
        <Button onClick={() => onScope("uncommitted")}>{t("review.review_uncommitted")}</Button>
      } />;
    case "no_merge_base":
      return <Empty icon="branch" title={t("review.no_merge_base")} detail={failure.message} action={
        // error recovery fallback to uncommitted review
        <Button onClick={() => onScope("uncommitted")}>{t("review.review_uncommitted")}</Button>
      } />;
    case "no_checkpoint":
      return <Empty icon="commit" title={t("review.no_checkpoint")} detail={t("review.no_checkpoint_detail")} action={
        // error recovery fallback to uncommitted review
        <Button onClick={() => onScope("uncommitted")}>{t("review.review_uncommitted")}</Button>
      } />;
    case "bad_base":
      return <Empty icon="commit" title={target.scope === "commit" ? t("review.bad_commit") : t("review.bad_base")} detail={failure.message} action={
        // error recovery fallback to uncommitted review
        <Button onClick={() => onScope("uncommitted")}>{t("review.review_uncommitted")}</Button>
      } />;
  }
  return <Empty icon="info" title={t("review.failed")} detail={failure.message} action={
    // retries failed git review load
    <Button icon="retry" onClick={onRetry}>{t("review.retry")}</Button>
  } />;
}
