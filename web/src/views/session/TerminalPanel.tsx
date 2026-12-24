// A session's terminal in the side panel (docs/integrations/terminal.md, docs/web/web.md "Side panel"), as iOS's terminal: the pane live
// over the hub's stream (polling the screen where it cannot stream), driven at the panel's size ("Take control") or watched at the
// pane's ("View only"). Watching, scrolling up reads herdr's history above the screen and "Wrap" folds long rows at the panel's
// width; driving, the key bar has the keys a phone's keyboard lacks. The logic is in terminal/feed.ts; xterm loads only
// when a terminal opens.
//
// Beside that single-pane surface the panel has a second, "Full view" (docs/integrations/terminal.md "Full herdr UI"): herdr's own
// client with its sidebar, tabs and splits (terminal/FullTerminal.tsx). The header's switch chooses, and the two give
// way to each other with a short slide and fade. Each surface draws its own controls into the header's slot.
import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { resumeAgent, useResume } from "../../lib/agent-resume";
import { isStoppedAgent, sessionTitle, activityOf } from "../../lib/format";
import { machineWithHub } from "../../lib/mesh";
import { registerShortcut } from "../../lib/shortcuts";
import { getSession, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { NARROW, useMedia } from "../../lib/viewport";
import { lineCount } from "../../lib/terminal";
import { isPaneAddress } from "../../lib/terminals";
import { schemeScope, useTerminalAppearance } from "../../lib/terminal-appearance";
import { shouldRefocus, terminalMenu, wantsOwnMenu, type TerminalMenuKey } from "../../lib/terminal-details";
import { FIND_CLOSED, findReducer, isFindShortcut, queryFromSelection } from "../../lib/terminal-search";
import {
  LAST_MODE_KEY,
  PREFERENCE_KEY,
  SURFACE_MS,
  inHerdrClient,
  noFullClient,
  otherMode,
  pickMode,
  parseMode,
  parsePreference,
  slideFrom,
  surfacesReducer,
  type TerminalMode,
} from "../../lib/terminal-mode";
import { Button, cx, Dialog, IconButton, Loading, Menu, ShimmerBand, Spinner, toast, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { prefersReducedMotion } from "../../ui/stream/motion";
import { PanelHeader } from "../../ui/PanelHeader";
import { useKeptPanelShown } from "../KeptPanelShown";
import { DrawnRows, rowsStyle } from "./terminal/DrawnRows";
import { TerminalFeed, type FeedView } from "./terminal/feed";
import { FindBar } from "./terminal/FindBar";
import { focusFacts, selectionInside } from "./terminal/focus";
import { FullTerminal, useUnseen } from "./terminal/FullTerminal";
import { KeyBar } from "./terminal/KeyBar";
import { KEYBAR_KEY, savedKeyBar } from "./terminal/keybar-pref";
import { LinkStatus } from "./terminal/LinkStatus";
import { PaneActions } from "./terminal/PaneActions";
import { ModeToggle } from "./terminal/ModeToggle";
import { ShortcutsEditor, ShortcutsPopover } from "./terminal/Shortcuts";
import { Surface } from "./terminal/Surface";
import { TerminalOptions } from "./terminal/TerminalOptions";
import { UploadStatus } from "./terminal/UploadStatus";
import { t } from "../../i18n";
import { useSidePanelHeader } from "../../lib/panel";
import { SegmentedTrack } from "../../ui/Segmented";
import {
  projectTerminalActions,
  TERMINAL_FILES,
  TERMINAL_HISTORY,
  TERMINAL_RECONNECT,
  TERMINAL_SETTINGS,
  TERMINAL_SHORTCUTS,
  TERMINAL_WRAP,
  type TerminalActionEntryID,
} from "../terminal/terminal-actions-placements";

const nothing = () => () => {};

function useFeed(feed: TerminalFeed | null, shown: boolean): FeedView | null {
  // Pin the last frame even across unrelated renders. Showing the panel reads the live snapshot before paint.
  const frozen = useMemo(() => shown ? null : feed?.snapshot() ?? null, [feed, shown]);
  return useSyncExternalStore(shown && feed ? feed.subscribe : nothing, () => shown ? feed?.snapshot() ?? null : frozen);
}

/** The single-pane surface: the panel as it has always been, less its header (the panel draws that; this draws its controls
 *  into `slot`). The Terminal page (`/shell`, views/terminal/ShellPage.tsx) draws it alone: no Full view, no mode switch. */
export function PaneTerminal({
  mid,
  sid,
  cwd,
  onFiles,
  slot,
  live,
  resumable,
  onOffline,
  onUnsupported,
  compact,
  watchFirst,
  fullSupported,
  onSplit,
  aboveKeyBar,
  shortcutDefaults,
  shortcutsInHeader,
  tabItems,
  omitPaneItems,
  onFeed,
}: {
  mid: string;
  sid: string;
  cwd?: string;
  onFiles?: () => void;
  slot: HTMLElement | null;
  /** False while this surface is on its way out. */
  live: boolean;
  /** The panel offers Resume for this Agent (#4754): its own line says why the terminal is not running, not the link's. */
  resumable?: boolean;
  /** Whether the stream says the session is not running (the panel's Resume line says the terminal is gone). */
  onOffline?: (offline: boolean) => void;
  onUnsupported?: () => void;
  /** Compact standalone header: fold secondary actions into a single overflow menu. */
  compact?: boolean;
  /** Start watching (the workspace's Terminal tab, #30419; TerminalFeed `watch`). */
  watchFirst?: boolean;
  fullSupported?: boolean;
  onSplit?: () => void;
  /** Drawn under the terminal, over the key bar (the Terminal page's bar of shells on a phone). */
  aboveKeyBar?: ReactNode;
  /** The saved commands shown while nobody edited them (the Terminal page's are a shell's, lib/terminal.ts). */
  shortcutDefaults?: readonly string[];
  /** The saved commands from a button in the header too, wherever the key bar is not shown (the Terminal page: a mouse
   *  has no key bar by default), so every pointer reaches them. */
  shortcutsInHeader?: boolean;
  /** The tab's own items (the Terminal page's Rename tab…, Close tab), first in the compact header's ⋯. */
  tabItems?: MenuItem[];
  /** The pane's items the ⋯ leaves out, by key (PaneActions `omit`). */
  omitPaneItems?: readonly string[];
  /** Hands the terminal's feed to the page while this surface has it (the Terminal page types a command waiting for it,
   *  views/terminal/pending-paste.ts); null once it goes. */
  onFeed?: (feed: TerminalFeed | null) => void;
}) {
  const session = useStore(() => getSession(mid, sid));
  const canDrive = useStore((s) => s.features.includes("terminal_control"));
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const terminalPlacement = useMemo(
    () => projectTerminalActions(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const host = useRef<HTMLDivElement>(null);
  const viewport = useRef<HTMLDivElement>(null);
  const overflowAnchor = useRef<HTMLElement | null>(null);
  const [feed, setFeed] = useState<TerminalFeed | null>(null);
  const panelShown = useKeptPanelShown();
  const snapshot = useFeed(feed, panelShown);
  const v = snapshot?.unavailable ? null : snapshot;
  const [keyBar, setKeyBar] = useState(savedKeyBar);
  const [options, setOptions] = useState<HTMLElement | null>(null);
  const [editing, setEditing] = useState(false);
  const [headerShortcuts, setHeaderShortcuts] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const [find, dispatchFind] = useReducer(findReducer, FIND_CLOSED);
  const [menu, setMenu] = useState<{ x: number; y: number; selection: boolean } | null>(null);
  const atBottom = useRef(true);
  const lastTop = useRef(0);
  const lastHeight = useRef(0);
  const lastOlder = useRef(0);
  // the terminal's own light / dark (Terminal settings › Appearance): its screen takes that scheme's tokens
  const scheme = schemeScope(useTerminalAppearance());

  // read when the terminal opens: a tab switch that would change it later does not reconnect the feed
  const watchStart = useRef(watchFirst);
  useEffect(() => {
    const f = new TerminalFeed(mid, sid, { watch: watchStart.current });
    setFeed(f);
    void f.mount(host.current!, viewport.current!);
    return () => f.dispose();
  }, [mid, sid]);

  const dir = cwd || session?.cwd || "";
  useEffect(() => {
    if (feed) feed.cwd = dir;
  }, [feed, dir]);
  useLayoutEffect(() => {
    feed?.setShown?.(panelShown && live);
  }, [feed, panelShown, live]);
  useEffect(() => {
    if (!onFeed || !feed) return;
    onFeed(feed);
    return () => onFeed(null);
  }, [feed, onFeed]);

  // Resume (#4754): once the Agent is back (the hub answered, or its row no longer says stopped) the stream is asked for
  // again at once instead of after the back-off.
  const offline = Boolean(v?.offline);
  useEffect(() => onOffline?.(offline), [offline, onOffline]);
  useEffect(() => {
    if (snapshot?.unavailable) onUnsupported?.();
  }, [snapshot?.unavailable, onUnsupported]);
  const resumedAt = useResume(mid, sid);
  const back = resumedAt.phase === "done" ? resumedAt.at : 0;
  const stopped = isStoppedAgent(session);
  // read when they change, not on the feed's arrival: its first subscribe is its own
  const feedNow = useRef(feed);
  feedNow.current = feed;
  useEffect(() => {
    if (back || !stopped) feedNow.current?.retry();
  }, [back, stopped]);

  const streaming = v?.mode === "stream";
  // The switch: a stream the hub lets this page drive, or a screen read that takes keys through /keys (#19343).
  const switching = Boolean(v && ((streaming && canDrive) || v.screenKeys));
  // Taken from this page: Take control again (a screen read only where it is fitted to the panel again: a touch device).
  const takeBack = Boolean(v && (streaming || v.phoneFit) && v.wants && v.control === "declined" && v.why !== "unsupported");
  // driving (or about to): no history above the screen; a terminal fitted to the panel too, which keeps the panel's size
  const driving = v?.control === "active" || v?.control === "starting" || v?.control === "fitted";
  const typing = Boolean(v?.typing);
  const drawn = Boolean(v?.screen);
  const older = v?.older ?? [];
  const showKeyBar = Boolean(feed && v && keyBar && switching && v.wants);
  // the header's saved commands: where they are asked for and the key bar (which has them) is off;
  // kept mounted while switching so toggling Take control / View only never shifts ModeSwitch horizontally (#27676)
  const headerCommands = Boolean(shortcutsInHeader && feed && v && switching && !keyBar);
  useEffect(() => {
    if (!typing || !headerCommands) setHeaderShortcuts(false);
  }, [typing, headerCommands]);

  // A page of history placed above keeps what is on screen where it was; the drawn screen follows its end unless the
  // user scrolled up.
  useLayoutEffect(() => {
    const el = viewport.current;
    if (!panelShown || !el) return;
    const height = el.scrollHeight;
    if (older.length > lastOlder.current) el.scrollTop += height - lastHeight.current;
    else if (drawn && atBottom.current && !v?.paused) el.scrollTop = height;
    lastOlder.current = older.length;
    lastHeight.current = height;
    lastTop.current = el.scrollTop;
  }, [panelShown, older, drawn, v?.screen, v?.paused]);

  const nearTop = () => {
    if (feed && v && !driving && v.loaded && v.hasOlder && !v.loadingOlder && !v.offline) void feed.loadOlder();
  };
  const onScroll = (e: React.UIEvent<HTMLDivElement>) => {
    if (!panelShown) return;
    const el = e.currentTarget;
    atBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < 8;
    if (el.scrollTop < lastTop.current && el.scrollTop < 24) nearTop(); // scrolled up to the top
    lastTop.current = el.scrollTop;
  };
  const onWheel = (e: React.WheelEvent<HTMLDivElement>) => {
    if (e.deltaY < 0 && e.currentTarget.scrollTop <= 0) nearTop(); // nothing to scroll: the wheel still asks for more
  };
  const backToLatest = () => {
    atBottom.current = true;
    feed?.resume();
  };
  const chooseKeyBar = (on: boolean) => {
    localStorage.setItem(KEYBAR_KEY, on ? "1" : "0");
    setKeyBar(on);
  };

  // ── focus: driving, the keyboard goes back to the terminal after a click in the panel and when the window returns ──
  const refocus = useCallback(() => {
    const el = root.current;
    if (el && feed && shouldRefocus(focusFacts(el, feed.driving, feed.hasSelection()))) feed.focus();
  }, [feed]);
  useEffect(() => {
    addEventListener("focus", refocus);
    return () => removeEventListener("focus", refocus);
  }, [refocus]);

  // ── find (lib/terminal-search.ts): ⌘F / Ctrl+Shift+F in the panel, or "Find…" in the right-click menu ──
  const openFind = () => {
    const picked = feed?.selectedText() || (viewport.current && selectionInside(viewport.current) ? (window.getSelection()?.toString() ?? "") : "");
    dispatchFind({ type: "open", query: queryFromSelection(picked) ?? undefined });
  };
  const closeFind = () => {
    dispatchFind({ type: "close" });
    feed?.clearFind();
    if (feed?.driving) feed.focus();
  };
  const onKeyDownCapture = (e: React.KeyboardEvent) => {
    if (!isFindShortcut(e.nativeEvent, { mac: /Mac|iPhone|iPad/.test(navigator.platform), driving: Boolean(feed?.driving) })) return;
    e.preventDefault(); // not the browser's own find
    e.stopPropagation(); // nor xterm's: the program does not get the key
    openFind();
  };
  // The current match is brought into view: a marked row of the page's, or xterm's screen under the history.
  const current = v?.marks?.current ?? null;
  useEffect(() => {
    if (current === null) return;
    viewport.current?.querySelector('[data-find="current"]')?.scrollIntoView({ block: "center" });
  }, [current]);
  const screenMatch = v?.find && v.find.index >= 0 && current === null ? v.find.index : -1;
  useEffect(() => {
    if (screenMatch >= 0) host.current?.scrollIntoView({ block: "nearest" });
  }, [screenMatch]);

  // ── right-click menu ──
  const onContextMenu = (e: React.MouseEvent) => {
    const pointerType = (e.nativeEvent as PointerEvent).pointerType;
    if (!(feed ? feed.wantsMenu(e.nativeEvent, pointerType) : wantsOwnMenu({ shiftKey: e.shiftKey, pointerType }))) return; // Shift / the mouse mode decide while the mouse goes to the program
    e.preventDefault();
    const own = Boolean(viewport.current && selectionInside(viewport.current));
    // xterm stops the keys it has focus for (Esc would go to the program): the menu takes them while it is open
    (document.activeElement as HTMLElement | null)?.blur();
    setMenu({ x: e.clientX, y: e.clientY, selection: Boolean(feed?.hasSelection()) || own });
  };
  const closeMenu = useCallback(() => setMenu(null), []);
  const menuItems = (): MenuItem[] => {
    const icons: Record<TerminalMenuKey, MenuItem["icon"]> = { copy: "copy", paste: "paste", selectAll: "list", search: "search", clearSelection: "x" };
    const run: Record<TerminalMenuKey, () => void> = {
      copy: () => {
        if (feed?.hasSelection()) feed.copySelection();
        else feed?.copyText(window.getSelection()?.toString() ?? "");
      },
      paste: () => void feed?.pasteClipboard(),
      selectAll: () => {
        if (drawn && viewport.current) window.getSelection()?.selectAllChildren(viewport.current);
        else feed?.selectAll();
      },
      search: openFind,
      clearSelection: () => {
        feed?.clearSelection();
        window.getSelection()?.removeAllRanges();
      },
    };
    return terminalMenu({ selection: menu?.selection ?? false, driving: typing }).map((m) => ({
      key: m.key,
      label: m.label,
      icon: icons[m.key],
      disabled: m.disabled || !feed,
      divider: m.divider,
      onSelect: run[m.key],
    }));
  };

    const vis = terminalPlacement.visibility;
    const shortcutsVis = vis[TERMINAL_SHORTCUTS];
    const historyVis = vis[TERMINAL_HISTORY];
    const renderToolbarControl = (id: TerminalActionEntryID): ReactNode => {
      switch (id) {
        case TERMINAL_SHORTCUTS:
          if (!headerCommands || !feed) return null;
          return (
            <span key={id} data-ui-placement={id} className="relative flex shrink-0">
              {/* projected core/terminal.shortcuts header trigger */}
              <IconButton
                icon="bolt"
                label={t("session-terminal-keybar.shortcuts")}
                active={headerShortcuts}
                disabled={!typing}
                onClick={() => setHeaderShortcuts((o) => !o)}
              />
              {headerShortcuts && (
                <ShortcutsPopover
                  placement="header"
                  defaults={shortcutDefaults}
                  // a pick types it and the terminal has the keyboard again: Return (or ↵) runs it, as at the prompt
                  onPick={(text, run) => {
                    feed.typeText(text, run);
                    setHeaderShortcuts(false);
                    feed.focus();
                  }}
                  onEdit={() => {
                    setHeaderShortcuts(false);
                    setEditing(true);
                  }}
                  onClose={() => setHeaderShortcuts(false)}
                />
              )}
            </span>
          );
        case TERMINAL_WRAP:
          if (!feed || !v || driving || typing) return null;
          return (
            <span key={id} data-ui-placement={id} className="inline-flex shrink-0 items-center">
              {/* projected core/terminal.wrap toggle */}
              <IconButton
                icon="wrap"
                label={v.wrap ? t("session-terminalpanel.wrap_on") : t("session-terminalpanel.wrap_off")}
                active={v.wrap}
                onClick={() => feed.setWrap(!v.wrap)}
              />
            </span>
          );
        case TERMINAL_FILES:
          if (!onFiles || !dir) return null;
          return (
            <span key={id} data-ui-placement={id} className={cx("inline-flex shrink-0 items-center", !compact && "max-lg:hidden")}>
              {/* projected core/terminal.files action */}
              <IconButton icon="folder" label={t("session-terminalpanel.files")} onClick={onFiles} />
            </span>
          );
        case TERMINAL_SETTINGS:
          return (
            <span key={id} data-ui-placement={id} className="inline-flex shrink-0 items-center">
              {/* projected core/terminal.settings action */}
              <IconButton
                icon="gear"
                label={t("session-terminalpanel.settings")}
                active={Boolean(options)}
                disabled={!feed}
                onClick={(e) => {
                  const target = e.currentTarget;
                  setOptions((o) => (o ? null : target));
                }}
              />
            </span>
          );
        case TERMINAL_RECONNECT:
          return (
            <span key={id} data-ui-placement={id} className="inline-flex shrink-0 items-center">
              {/* projected core/terminal.reconnect action */}
              <IconButton icon="retry" label={t("session-terminalpanel.reconnect")} onClick={() => feed?.retry()} disabled={!feed} />
            </span>
          );
        default:
          return null;
      }
    };
    const compactOverflowItems: MenuItem[] = [];
    if (compact) {
      for (const id of terminalPlacement.order) {
        if (vis[id] !== "more") continue;
        if (id === TERMINAL_SHORTCUTS && headerCommands && feed) {
          compactOverflowItems.push(
            // overflow row for tucked core/terminal.shortcuts
            { key: "shortcuts", label: t("session-terminal-keybar.shortcuts"), icon: "bolt", disabled: !typing, onSelect: () => setHeaderShortcuts(true) },
          );
        } else if (id === TERMINAL_WRAP && feed && v && !driving && !typing) {
          compactOverflowItems.push(
            // projected core/terminal.wrap overflow row
            {
              key: "wrap",
              label: v.wrap ? t("session-terminalpanel.wrap_on") : t("session-terminalpanel.wrap_off"),
              icon: "wrap",
              checked: v.wrap,
              onSelect: () => feed.setWrap(!v.wrap),
            },
          );
        } else if (id === TERMINAL_FILES && onFiles && dir) {
          compactOverflowItems.push(
            // projected core/terminal.files overflow row
            { key: "files", label: t("session-terminalpanel.files"), icon: "folder", onSelect: onFiles },
          );
        } else if (id === TERMINAL_SETTINGS) {
          compactOverflowItems.push(
            // projected core/terminal.settings overflow row
            { key: "settings", label: t("session-terminalpanel.settings"), icon: "gear", disabled: !feed, onSelect: () => setOptions(overflowAnchor.current) },
          );
        } else if (id === TERMINAL_RECONNECT) {
          compactOverflowItems.push(
            // projected core/terminal.reconnect overflow row
            { key: "reconnect", label: t("session-terminalpanel.reconnect"), icon: "retry", disabled: !feed, onSelect: () => feed?.retry() },
          );
        }
      }
    }

  return (
    <div
      ref={root}
      onKeyDownCapture={onKeyDownCapture}
      onClick={(e) => !(e.target as Element).closest('[role="search"]') && setTimeout(refocus, 0)} // the find bar keeps its own focus
      tabIndex={-1} // a click anywhere in the panel leaves the focus in it, so ⌘F finds in the terminal (watching, nothing else takes it)
      className="@container flex min-h-0 flex-1 flex-col outline-none"
    >
      {slot && live && createPortal(
          <>
            {v && <SizeLabel v={v} switching={Boolean(feed && switching)} />}
            {feed && v && switching && <ModeSwitch v={v} onChange={(on) => feed.setWants(on)} />}
            {compact ? (
              <>
                {terminalPlacement.order
                  .filter((id) =>
                    (id === TERMINAL_SHORTCUTS || id === TERMINAL_WRAP || id === TERMINAL_FILES || id === TERMINAL_SETTINGS || id === TERMINAL_RECONNECT) &&
                    vis[id] === "pinned",
                  )
                  .map((id) => renderToolbarControl(id))}
                {headerCommands && feed && shortcutsVis === "more" && headerShortcuts && (
                  <span className="relative flex shrink-0">
                    <ShortcutsPopover
                      placement="header"
                      defaults={shortcutDefaults}
                      onPick={(text, run) => {
                        feed.typeText(text, run);
                        setHeaderShortcuts(false);
                        feed.focus();
                      }}
                      onEdit={() => {
                        setHeaderShortcuts(false);
                        setEditing(true);
                      }}
                      onClose={() => setHeaderShortcuts(false)}
                    />
                  </span>
                )}
                <PaneActions
                  mid={mid}
                  sid={sid}
                  fullSupported={Boolean(fullSupported)}
                  onSplit={onSplit ?? (() => {})}
                  compact
                  omit={omitPaneItems}
                  onButton={(el) => { overflowAnchor.current = el; }}
                  extraItems={withTabItems(tabItems, compactOverflowItems)}
                />
              </>
            ) : (
              <>
                {terminalPlacement.order
                  .filter((id) =>
                    (id === TERMINAL_SHORTCUTS || id === TERMINAL_WRAP || id === TERMINAL_FILES || id === TERMINAL_SETTINGS || id === TERMINAL_RECONNECT) &&
                    vis[id] !== "hidden",
                  )
                  .map((id) => renderToolbarControl(id))}
              </>
            )}
          </>,
          slot,
        )}
      <div className="relative flex min-h-0 flex-1 flex-col">
        <div
          ref={viewport}
          onScroll={onScroll}
          onWheel={onWheel}
          onContextMenu={onContextMenu}
          data-terminal-scheme={scheme}
          className={cx(
            "relative min-h-0 flex-1 p-2 transition-[opacity,filter] duration-300 [overflow-anchor:none]",
            scheme && "bg-page",
            drawn ? "overflow-x-hidden overflow-y-auto" : v?.pinned || older.length ? "overflow-auto" : "overflow-hidden",
            v?.stale && v.loaded && "opacity-45 grayscale",
            v?.dropping && "ring-2 ring-inset ring-accent",
          )}
        >
          {snapshot?.unavailable && <p role="status" className="p-4 text-center text-ink-2">{t("chat-chatview.terminal_unsupported")}</p>}
          {v && older.length > 0 && (
            <div className={cx("font-mono", !drawn && "w-max min-w-full")} style={rowsStyle(v.palette, v.fontFamily, v.fontSize)}>
              <DrawnRows rows={older} fold={drawn} fromEnd marks={v.marks} />
            </div>
          )}
          {v?.screen && (
            <div className="font-mono" style={rowsStyle(v.palette, v.fontFamily, v.fontSize)}>
              <DrawnRows rows={v.screen.rows} fold cursor={v.screen.cursor} marks={v.marks} offset={older.length} />
            </div>
          )}
          <div
            ref={host}
            aria-hidden={drawn || undefined}
            className={cx("w-full font-mono", drawn ? "pointer-events-none invisible absolute inset-2 overflow-hidden" : "h-full")}
          />
        </div>
        {feed && v && find.open && (
          <FindBar
            feed={feed}
            v={v}
            state={find}
            onQuery={(query) => dispatchFind({ type: "query", query })}
            onToggleCase={() => dispatchFind({ type: "toggleCase" })}
            onClose={closeFind}
          />
        )}
        {feed && v && (
          <div className="pointer-events-none absolute inset-x-2 top-2 z-10 flex flex-col gap-1.5">
            {v.stale && !(resumable && v.offline) && <LinkStatus feed={feed} />}
            {v.uploading && <UploadStatus text={v.uploading} />}
            {takeBack && (
              <div className="pointer-events-auto flex items-center gap-2 rounded-[12px] bg-surface py-1.5 pr-1.5 pl-2.5 text-[12px] text-ink-2 shadow-raised" style={{ animation: "fade-in 160ms ease-out both" }}>
                <Icon name="info" size={13} className="shrink-0 text-ink-3" />
                {/* a stream taken by another device says so; a terminal fitted to this panel says who took it (the hub's words: someone at the computer, Orca's phone app) */}
                <span className="min-w-0 flex-1 truncate" title={v.note || undefined}>{v.why === "taken" && streaming ? t("session-terminalpanel.taken_elsewhere") : v.note}</span>
                {/* host-protected terminal control takeover button */}
                <button
                  type="button"
                  onClick={() => feed.takeOver()}
                  className="h-6 shrink-0 whitespace-nowrap rounded-chip bg-ink px-2.5 text-[12px] font-medium text-surface transition-transform duration-150 active:scale-[0.96]"
                >
                  {t("session-terminalpanel.take_control")}
                </button>
              </div>
            )}
            {!driving && v.loaded && !v.offline && !find.open && historyVis !== "hidden" && (
              <span data-ui-placement={TERMINAL_HISTORY} className="inline-flex self-end">
                <HistoryStatus v={v} scheme={scheme} onLoad={() => void feed.loadOlder()} />
              </span>
            )}
          </div>
        )}
        {v?.paused && (
          <div className="pointer-events-none absolute inset-x-0 bottom-3 z-10 flex justify-center">
            {/* host-protected terminal live scroll resume button */}
            <button
              type="button"
              onClick={backToLatest}
              className="pointer-events-auto inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-full bg-surface px-3 text-[12px] font-medium text-ink shadow-raised transition-transform duration-150 active:scale-[0.96]"
              style={{ animation: "fade-up 180ms ease-out both" }}
            >
              <Icon name="arrowDown" size={13} />
              {t("session-terminalpanel.back_to_latest")}
            </button>
          </div>
        )}
        {(!v || !v.loaded) && (
          <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
            <Loading label={t("session-terminalpanel.connecting")} />
          </div>
        )}
      </div>
      {aboveKeyBar === undefined ? (
        showKeyBar && feed && v && <KeyBar feed={feed} v={v} onEditShortcuts={() => setEditing(true)} shortcutDefaults={shortcutDefaults} />
      ) : (
        // the page's bar and the key bar, one block the toasts keep clear of on a phone (ui/toast-lift.tsx); a page
        // with no bar here (a desktop's, a layer behind) leaves the toasts where they are
        <div data-toast-clear={aboveKeyBar !== null || undefined} className="shrink-0">
          {aboveKeyBar}
          {showKeyBar && feed && v && <KeyBar feed={feed} v={v} onEditShortcuts={() => setEditing(true)} shortcutDefaults={shortcutDefaults} />}
        </div>
      )}
      {options && feed && v && (
        <TerminalOptions
          anchor={options}
          feed={feed}
          v={v}
          keyBar={keyBar}
          onKeyBar={chooseKeyBar}
          onEditShortcuts={() => setEditing(true)}
          onClose={() => setOptions(null)}
        />
      )}
      {menu && (
        // host-protected terminal clipboard and selection context menu
        <Menu
          items={menuItems()}
          anchor={null}
          point={{ x: menu.x, y: menu.y }}
          onClose={() => {
            closeMenu();
            setTimeout(refocus, 0); // after Esc or a choice: back to the terminal, unless the choice went elsewhere (the find field)
          }}
          width={176}
        />
      )}
      <ShortcutsEditor
        open={editing}
        defaults={shortcutDefaults}
        onClose={() => {
          setEditing(false);
          feed?.focus();
        }}
      />

      <Dialog
        open={v?.control === "busy"}
        onClose={() => feed?.watchOnly()}
        title={t("session-terminalpanel.busy_title")}
        footer={
          <>
            {/* dialog watch-only confirmation choice */}
            <Button tone="quiet" onClick={() => feed?.watchOnly()}>
              {t("session-terminalpanel.watch_only")}
            </Button>
            {/* dialog take-control confirmation choice */}
            <Button tone="primary" onClick={() => feed?.takeOver()}>
              {t("session-terminalpanel.take_control")}
            </Button>
          </>
        }
      >
        {/* read by screen, what holds it is Orca's own phone app: taking control fits the terminal to this screen instead */}
        <p className="text-[13px] leading-relaxed text-ink-2">{v?.mode === "poll" ? t("session-terminalpanel.busy_detail_screen") : t("session-terminalpanel.busy_detail")}</p>
      </Dialog>

      <Dialog
        open={Boolean(v?.pasting)}
        onClose={() => feed?.confirmPaste(false)}
        title={t("session-terminalpanel.paste_title", { count: v?.pasting ? lineCount(v.pasting) : 0 })}
        footer={
          <>
            {/* dialog cancel multi-line paste */}
            <Button tone="quiet" onClick={() => feed?.confirmPaste(false)}>
              {t("common.cancel")}
            </Button>
            {/* dialog confirm multi-line paste */}
            <Button tone="primary" onClick={() => feed?.confirmPaste(true)}>
              {t("session-terminalpanel.paste")}
            </Button>
          </>
        }
      >
        <p className="text-[13px] leading-relaxed text-ink-2">{t("session-terminalpanel.paste_detail")}</p>
      </Dialog>
    </div>
  );
}

/** The tab's own items first in the ⋯, a hairline, then the terminal's. */
function withTabItems(tab: MenuItem[] | undefined, rest: MenuItem[]): MenuItem[] {
  if (!tab?.length) return rest;
  return [...tab.map((it, i) => (i === 0 ? { ...it, divider: false } : it)), ...rest.map((it, i) => (i === 0 ? { ...it, divider: true } : it))];
}

/** Terminals whose mode was chosen with the switch in this page's life (the last choice and Settings decide for the others). */
const chosen = new Map<string, TerminalMode>();

function modeFor(key: string, mid: string, supported: boolean): TerminalMode {
  return pickMode({
    own: chosen.get(key),
    supported,
    noFull: noFullClient.has(mid),
    pref: parsePreference(localStorage.getItem(PREFERENCE_KEY)),
    last: parseMode(localStorage.getItem(LAST_MODE_KEY)),
  });
}

export function TerminalPanel({
  mid,
  sid,
  label,
  context,
  cwd,
  onFiles,
  onClose,
  embedded,
  onUnsupported,
  standalone,
  onToggleSidebar,
}: {
  mid: string;
  sid: string;
  label?: string;
  /** Secondary workspace / machine breadcrumb for the compact standalone header. */
  context?: string;
  /** The pane's working directory when the page knows it (else the session's): dropped Files entries are named relative to it. */
  cwd?: string;
  /** Opens the Files panel beside the terminal (the terminal page; as a side panel the Files panel would replace this one). */
  onFiles?: () => void;
  onClose: () => void;
  /** Shown under a header of the page's own (a session's terminal view): this panel's header shrinks to a toolbar of its controls. */
  embedded?: boolean;
  onUnsupported?: () => void;
  /** Standalone terminal workspace card (/terminal/<mid>/<id>): collapses header and toolbar into one compact 44px bar. */
  standalone?: boolean;
  /** Narrow-screen sidebar drawer button inside the compact standalone bar. */
  onToggleSidebar?: () => void;
}) {
  const session = useStore(() => getSession(mid, sid));
  const machine = useStore((s) => machineWithHub(mid, s.machines));
  const supported = useStore((s) => s.features.includes("herdr_client")) && inHerdrClient(sid, session?.pane_id);
  const key = `${mid}\n${sid}`;
  // the workspace's Terminal tab beside a chat (#30419, the panel's header is the tab row's slim bar): a single pane,
  // watched, until the switch or Take control says otherwise; a herdr client per view is scarce, and a narrow panel
  // must not resize the Agent's pane unasked
  const side = Boolean(useSidePanelHeader().compact);
  const startMode = (): TerminalMode => (side && !chosen.has(key) ? "pane" : modeFor(key, mid, supported));
  const root = useRef<HTMLDivElement>(null);
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  const [surfaces, dispatch] = useReducer(surfacesReducer, undefined, () => ({ shown: startMode(), leaving: null, from: null }));
  const unseen = useUnseen(root);

  // The hub's features can arrive after the panel does: a terminal nobody chose a mode for takes the one Settings says then.
  useEffect(() => {
    const want = side && !chosen.has(key) ? "pane" : modeFor(key, mid, supported);
    if (surfaces.leaving === null && want !== surfaces.shown && (!supported || !chosen.has(key))) dispatch({ type: "adopt", mode: want });
  }, [key, mid, supported, side, surfaces.shown, surfaces.leaving]);

  const choose = useCallback(
    (mode: TerminalMode) => {
      if (!supported) return;
      chosen.set(key, mode);
      if (mode === "full") noFullClient.delete(mid); // asked for by hand: tried again
      try {
        localStorage.setItem(LAST_MODE_KEY, mode);
      } catch {
        // not kept: the next terminal starts as Settings says
      }
      dispatch({ type: "choose", mode });
    },
    [key, mid, supported],
  );
  const toggle = useCallback(() => choose(otherMode(surfaces.shown)), [choose, surfaces.shown]);

  // Mod+Alt+F (lib/shortcuts.ts), while this panel is the one in front.
  useEffect(() => {
    if (!supported || unseen) return;
    return registerShortcut("terminal-mode", () => void toggle());
  }, [supported, unseen, toggle]);

  // The surface that gave way is let go once it has faded (at once under reduced motion).
  useEffect(() => {
    if (!surfaces.leaving) return;
    if (prefersReducedMotion()) return void dispatch({ type: "done" });
    const t = setTimeout(() => dispatch({ type: "done" }), SURFACE_MS + 60);
    return () => clearTimeout(t);
  }, [surfaces.leaving]);

  // The client did not start (an old node, no herdr, a refusal): this terminal is a single pane after all, and says why once.
  const fallBack = useCallback(
    (why: string) => {
      noFullClient.add(mid);
      chosen.set(key, "pane");
      dispatch({ type: "choose", mode: "pane" });
      toast(t("terminal-full.fallback", { why }), "info");
    },
    [key, mid],
  );

  // A stopped Agent (#4754), or an Agent the stream says is not running: Resume, the one way it runs again, sits over the
  // terminal in either surface, and stays while a Resume is out (the row may say running before the hub answers). A
  // failed one shows its error there for as long as the Agent is still not running.
  const [paneOffline, setPaneOffline] = useState(false);
  const resume = useResume(mid, sid);
  const agentRow = Boolean(session && (!session.source_kind || isStoppedAgent(session)) && !session.assistant && !isPaneAddress(sid));
  const resumable = agentRow && (isStoppedAgent(session) || (paneOffline && activityOf(session!) === "offline") || resume.phase === "resuming");

  const dir = cwd || session?.cwd || "";
  const primaryTitle = label || (session ? sessionTitle(session) : "") || t("session-terminalpanel.title");
  const contextText = context ?? machine;
  const subtitle = [label ?? (session ? sessionTitle(session) : ""), machine].filter(Boolean).join(" · ");
  // pane → full: the pane surface still drives its own pane while it fades, so the other opens after it
  const waitFor = (mode: TerminalMode) => (surfaces.from === "pane" && mode === "full" ? SURFACE_MS + 40 : 0);
  const order: TerminalMode[] = surfaces.leaving ? [surfaces.leaving, surfaces.shown] : [surfaces.shown];

  return (
    <div ref={root} className="@container flex min-h-0 flex-1 flex-col">
      {standalone ? (
        <header data-terminal-header className="flex h-11 shrink-0 items-center gap-2 border-b border-line bg-page/85 px-3 backdrop-blur-md">
          {onToggleSidebar && (
            // host-protected mobile sidebar drawer toggle
            <IconButton icon="sidebar" label={t("shellswitch.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
          )}
          <span aria-hidden data-terminal-icon className="flex size-6 shrink-0 items-center justify-center rounded-[6px] border border-line bg-inset text-ink-2">
            <Icon name="terminal" size={13} />
          </span>
          <div className="flex min-w-0 flex-1 items-baseline gap-1.5 overflow-hidden text-meta" title={[primaryTitle, contextText].filter(Boolean).join(" · ")}>
            <span className="truncate font-medium text-ink">{primaryTitle}</span>
            {contextText && <span className="min-w-0 shrink truncate text-label text-ink-3">· {contextText}</span>}
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            {supported && <ModeToggle mode={surfaces.shown} onChange={choose} />}
            <span ref={setSlot} className="flex shrink-0 items-center gap-1.5" />
          </div>
        </header>
      ) : (
        <>
          {!embedded && <PanelHeader icon="terminal" title={t("session-terminalpanel.title")} subtitle={subtitle} onClose={onClose} />}
          <div className="flex min-h-10 shrink-0 flex-wrap items-center gap-2 border-b border-line px-3 py-1" data-terminal-toolbar>
            {supported && <ModeToggle mode={surfaces.shown} onChange={choose} />}
            <PaneActions key={key} mid={mid} sid={sid} fullSupported={supported} onSplit={() => choose("full")} />
            <span ref={setSlot} className="ml-auto flex max-w-full flex-wrap items-center justify-end gap-2" />
          </div>
        </>
      )}
      {resumable && <ResumeLine mid={mid} sid={sid} closed={paneOffline} />}
      <div className="relative min-h-0 flex-1 overflow-hidden">
        {order.map((mode) => {
          const leaving = mode === surfaces.leaving;
          return (
            <Surface key={mode} leaving={leaving} enter={!leaving && surfaces.from !== null} dir={slideFrom(surfaces.shown)}>
              {mode === "pane" ? (
                <PaneTerminal
                  mid={mid}
                  sid={sid}
                  cwd={cwd}
                  onFiles={onFiles}
                  slot={slot}
                  live={!leaving}
                  resumable={resumable}
                  onOffline={setPaneOffline}
                  onUnsupported={onUnsupported}
                  compact={standalone}
                  watchFirst={side}
                  fullSupported={supported}
                  onSplit={() => choose("full")}
                />
              ) : (
                <FullTerminal
                  mid={mid}
                  sid={sid}
                  cwd={dir}
                  onFiles={onFiles}
                  slot={slot}
                  live={!leaving}
                  delay={waitFor(mode)}
                  onFallback={() => choose("pane")}
                  onFailed={fallBack}
                  compact={standalone}
                />
              )}
            </Surface>
          );
        })}
      </div>
    </div>
  );
}

/** A stopped Agent's terminal (#4754): what happened, and Resume (`POST /sessions` with its id, no message). The chat's
 *  read-only line starts the same Resume, so both show its progress and its error (lib/agent-resume.ts). `closed`: the
 *  stream says the terminal it left is gone, so Resume opens a new tab. */
function ResumeLine({ mid, sid, closed }: { mid: string; sid: string; closed: boolean }) {
  const resume = useResume(mid, sid);
  return (
    <div role="status" data-resume-line className="flex shrink-0 flex-wrap items-center gap-x-2 gap-y-1.5 border-b border-line bg-inset px-3 py-2 text-xs text-ink-2">
      <Icon name="stop" size={13} className="shrink-0 text-ink-3" />
      <span className="min-w-0 flex-1 basis-48 break-words">{t(closed ? "session-terminalpanel.stopped_closed" : "session-terminalpanel.stopped")}</span>
      {/* host-protected stopped agent resume recovery action */}
      <Button tone="secondary" icon="play" busy={resume.phase === "resuming"} onClick={() => void resumeAgent(mid, sid)}>
        {t("session-terminalpanel.resume")}
      </Button>
      {resume.phase === "failed" && <p role="alert" className="w-full break-words text-red">{t("session-terminalpanel.resume_failed", { error: resume.error })}</p>}
    </div>
  );
}

/**
 * Over the terminal while watching (iOS historyStatus): scrolling up reads the page before (or a click does), and
 * where history ends. Rendered as a right-aligned floating overlay pill inside the viewport stack so toggling
 * Take control / View only causes zero vertical CLS and leaves the top-left shell prompt unobstructed (#27676).
 */
function HistoryStatus({ v, scheme, onLoad }: { v: FeedView; scheme?: "light" | "dark"; onLoad: () => void }) {
  const pill =
    "inline-flex h-6 max-w-full items-center gap-1.5 self-end whitespace-nowrap rounded-full bg-surface/90 px-2.5 text-submeta text-ink-3 shadow-raised backdrop-blur-sm";
  const motion = { animation: "fade-in 160ms ease-out both" };
  if (v.loadingOlder) {
    const text = t("session-terminalpanel.loading_older");
    return (
      <div data-history-status="" data-terminal-scheme={scheme} role="status" title={text} className={pill} style={motion}>
        <Spinner size={11} />
        <span className="truncate">{text}</span>
      </div>
    );
  }
  if (v.dropped || v.atLimit || !v.hasOlder) {
    const text = v.dropped
      ? t("session-terminalpanel.history_dropped")
      : v.atLimit
        ? t("session-terminalpanel.history_limit")
        : t("session-terminalpanel.history_start");
    return (
      <div data-history-status="" data-terminal-scheme={scheme} title={text} className={pill} style={motion}>
        <span className="truncate">{text}</span>
      </div>
    );
  }
  const text = t("session-terminalpanel.load_older");
  return (
    // projected core/terminal.history load-older trigger
    <button
      type="button"
      data-history-status=""
      data-terminal-scheme={scheme}
      title={text}
      onClick={onLoad}
      className={cx(pill, "pointer-events-auto gap-1 transition-colors duration-150 hover:bg-surface hover:text-ink-2")}
      style={motion}
    >
      <Icon name="up" size={12} className="shrink-0" />
      <span className="truncate">{text}</span>
    </button>
  );
}

/**
 * Read-only indicator when no "Take control" / "View only" switch is shown (#3667). When the switch is mounted,
 * transient taking-control state lives inside ModeSwitch so nothing mounts beside it and shifts the segmented control
 * horizontally (#27676).
 */
function SizeLabel({ v, switching }: { v: FeedView; switching: boolean }) {
  if (!v.ready || !v.loaded || switching) return null;
  const title =
    v.mode !== "poll" ? t("session-terminalpanel.size_watch_hint") : v.pollFast ? t("session-terminalpanel.size_poll_fast_hint") : t("session-terminalpanel.size_poll_hint");
  return (
    <span title={title} className="hidden shrink-0 whitespace-nowrap text-submeta text-ink-3 @md:inline">
      {t("session-terminalpanel.size_watch_only")}
    </span>
  );
}

/**
 * "Take control (can type)": the pane takes the panel's size and keys go in; "View only": the pane as the computer has it. The words say
 * the difference; the hint adds the grid in plain columns and rows (#3667). A terminal read by screen (#19343): Control types
 * into it through `/keys`, fitted to the panel where the hub fitted it (a touch device) and at the computer's size elsewhere;
 * the hints say which, and how often the screen is read.
 */
function ModeSwitch({ v, onChange }: { v: FeedView; onChange: (drive: boolean) => void }) {
  const drive = v.wants;
  const starting = v.control === "starting";
  const read = v.mode === "poll";
  // a screen read has a grid of its own only fitted (the panel's xterm is not the pane's size)
  const grid = read ? (v.control === "fitted" ? v.fit : null) : v.cols && v.rows ? { cols: v.cols, rows: v.rows } : null;
  const pace = !read ? "" : v.pollFast ? t("session-terminalpanel.size_poll_fast_hint") : t("session-terminalpanel.size_poll_hint");
  const lines = (...parts: string[]) => parts.filter(Boolean).join("\n");
  const control = read && !grid ? t("session-terminalpanel.mode_control_read_hint") : t("session-terminalpanel.mode_control_hint");
  const status = starting ? t("session-terminalpanel.size_starting") : v.wants && !v.typing && v.loaded ? t("session-terminalpanel.size_watch_only") : "";
  const options: [string, boolean, string][] = [
    [t("session-terminalpanel.mode_control"), true, lines(status, control, grid ? t("session-terminalpanel.grid_panel", grid) : "", pace)],
    [t("session-terminalpanel.mode_watch"), false, lines(t("session-terminalpanel.mode_watch_hint"), grid && !read ? t("session-terminalpanel.grid_pane", grid) : "", pace)],
  ];
  return (
    <SegmentedTrack
      role="radiogroup"
      label={t("session-terminalpanel.mode_label")}
      data-grid={grid ? `${grid.cols}x${grid.rows}` : undefined}
      className="flex h-7 shrink-0 items-center rounded-control p-0.5"
      thumbClassName="rounded-chip"
    >
      {options.map(([label, value, title]) => {
        const busy = value && drive && starting;
        return (
          // host-protected active-pane Take control / View only mode toggle
          <button
            key={label}
            type="button"
            role="radio"
            aria-checked={drive === value}
            aria-busy={busy || undefined}
            data-selected={drive === value}
            data-starting={busy ? "" : undefined}
            title={title}
            onClick={() => onChange(value)}
            className={cx(
              "relative z-[1] h-6 whitespace-nowrap rounded-chip px-2 text-label font-medium transition-colors duration-150",
              drive === value ? (busy ? "text-ink-2" : "text-ink") : "text-ink-3 hover:text-ink",
            )}
          >
            {drive === value && busy ? <span className="chat-shimmer block">{label}<ShimmerBand text={label} /></span> : label}
          </button>
        );
      })}
    </SegmentedTrack>
  );
}
