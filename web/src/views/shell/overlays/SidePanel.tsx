// The right-hand panel next to the page (docs/web/web.md "Side panels"): one at a time, chosen in lib/panel.ts.
// Wide screens (lg+) get a resizable column that pushes the page; narrower ones an overlay over the page.
import { lazy, Suspense, useCallback, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore, type CSSProperties, type KeyboardEvent as ReactKeyboardEvent, type KeyboardEventHandler, type ReactNode, type Ref } from "react";
import { closePanel, directoryPanelKey, openPanel, panelOpener, popPanel, SidePanelHeaderContext, usePanel, usePanelCanGoBack, type Panel } from "../../../lib/panel";
import { SidesPanel } from "./side-panel-chunks";
import { ComposerSurfaceContext } from "../../../lib/composer-collapse";
import { activeComposer } from "../../../lib/link-more";
import { returnFocus } from "../../../ui/overlay";
import { CHAT_MIN, PANEL_MIN, useLayout, type Layout } from "../../../lib/layout";
import { navigate } from "../../../lib/router";
import { sameValue } from "../../../lib/stable-lines";
import { cx, IconButton, Loading } from "../../../ui/atoms";
import { usePanelMotion } from "../../../ui/use-panel-motion";
import { ResizeHandle } from "../../../ui/ResizeHandle";
import { useCloseOnBack } from "../../../lib/back-close";
import { mediaMatches, NARROW, PHONE, useMedia } from "../../../lib/viewport";
import { t } from "../../../i18n";
import { KeptPanelShownContext } from "../../KeptPanelShown";
import { PageBoundary } from "../../PageBoundary";
import { ConversationTasksPanel } from "../../chat/ConversationTasksPanel";
import { panelLabel, useWorkspaceRow, type WorkspaceView } from "../../WorkspaceTabs";
import { useWorkspaceLab } from "../../../lib/workspace";
import "./SidePanel.css";

// Files, Git, the file viewer and a link load when one is first opened (#2673): with their viewers (sheets, Office,
// compare, documents) they are a large part of the main bundle no first screen needs. So do a task's and an Agent's
// panels (#5424), opened from a conversation while Agents open in the side panel (lib/agent-open.ts).
const FilesPanel = lazy(() => import("../../session/FilesPanel").then((m) => ({ default: m.FilesPanel })));
const FileViewerPanel = lazy(() => import("../../session/FileViewer").then((m) => ({ default: m.FileViewerPanel })));
const GitPanel = lazy(() => import("../../session/GitPanel").then((m) => ({ default: m.GitPanel })));
const PreviewPanel = lazy(() => import("../../session/PreviewPanel").then((m) => ({ default: m.PreviewPanel })));
const ReviewPanel = lazy(() => import("../../session/ReviewPanel").then((m) => ({ default: m.ReviewPanel })));
const ChangesPanel = lazy(() => import("../../session/ChangesPanel").then((m) => ({ default: m.ChangesPanel })));
const LinkPanel = lazy(() => import("../../link/LinkPanel").then((m) => ({ default: m.LinkPanel })));
const ScreenPanel = lazy(() => import("../../machines/ScreenPanel").then((m) => ({ default: m.ScreenPanel })));
const TaskPanel = lazy(() => import("../../assistant/TaskPanel").then((m) => ({ default: m.TaskPanel })));
const AgentPanel = lazy(() => import("../../assistant/TaskPanel").then((m) => ({ default: m.AgentPanel })));
const TerminalPanel = lazy(() => import("../../session/TerminalPanel").then((m) => ({ default: m.TerminalPanel })));
// a lead's Team (#5180): only on a lead's page, outside the first screen
const TeamPanel = lazy(() => import("../../chat/TeamPanel").then((m) => ({ default: m.TeamPanel })));
// an Agent's Background tasks (#5421): opened by hand, outside the first screen
const BackgroundPanel = lazy(() => import("../../chat/BackgroundPanel").then((m) => ({ default: m.BackgroundPanel })));
// a subagent's full conversation (#14323): shares SessionOverview's lazy chunk so overview -> detail needs no extra load
const SubagentPanel = lazy(() => import("../../chat/SessionOverview").then((m) => ({ default: m.SubagentPanel })));
// subscription usage limits and unconnected providers (#19348): stays outside FIRST_SCREEN_BUDGET in the lazy UsagePopover chunk
const ExtensionSidePanel = lazy(() => import("../../extensions/ExtensionSidePanel").then((m) => ({ default: m.ExtensionSidePanel })));
const UsagePanel = lazy(() => import("../../UsagePopover").then((m) => ({ default: m.UsagePanel })));
// an Inbox chat item's conversation, beside the item (views/inbox/chat-panel.ts)
const InboxChatPanel = lazy(() => import("../../inbox/InboxChatPanel").then((m) => ({ default: m.InboxChatPanel })));
const ExtensionConversationPanel = lazy(() => import("../../chat/ExtensionConversationPanel"));
const CardDetailsPanel = lazy(() => import("../../chat/CardDetailsPanel").then((m) => ({ default: m.CardDetailsPanel })));
// a pinned or referenced message opened beside the chat for side-by-side reading (#25420)
const PinnedMessagePanel = lazy(() => import("../../chat/PinnedMessagePanel"));

const WIDTH_KEY = "persona.panelWidth";
const DEFAULT_WIDTH = 600;
const noopSubscribe = () => () => {};
// the panel's least and the conversation's least beside it live with the shell's other widths (lib/layout.ts)
export { CHAT_MIN };

export interface SidePanelRenderActions {
  onClose: () => void;
  onBack?: () => void;
}

export interface SidePanelViewProps {
  panel: Panel | null;
  maximized?: boolean;
  canGoBack?: boolean;
  width: number;
  minWidth?: number;
  maxWidth: number;
  expandedRoom?: number;
  onToggleExpanded?: () => void;
  onOpenTerminal?: (mid: string, sid: string) => void;
  asideId?: string;
  asideRef?: Ref<HTMLElement>;
  pageKey?: string;
  contentKey?: string | number;
  onClose: () => void;
  onBack?: () => void;
  onResize: (width: number) => void;
  onCommitWidth: (width: number) => void;
  onResetWidth: () => void;
  onKeyDown?: KeyboardEventHandler<HTMLElement>;
  renderPanel?: (panel: Panel, actions: SidePanelRenderActions) => ReactNode;
  fallback?: ReactNode;
  /** Over the page instead of beside it, while it opens or closes (ui/panel-motion.ts): the page keeps its layout. */
  floating?: boolean;
  /** It is closing: drawn as it goes, nothing in it takes the focus or a click. */
  leaving?: boolean;
  /** The workspace (#30419, views/WorkspaceTabs.tsx): its tab row, given ⤢ and × for its end, drawn over the panel (whose
   *  own header is then a slim bar without them), and the Terminal tab's terminal, kept mounted under another tab. */
  workspace?: WorkspaceView;
}

/** A wide screen's panel over the page while it moves: where its place beside the page is (the shell's padding and
 *  the panel's own margins), with the gap to the page drawn around it, since it now covers the page's edge. */
const FLOAT: CSSProperties = { position: "absolute", top: "var(--panel-gap)", bottom: "var(--panel-gap)", right: "var(--panel-gap)", margin: 0, zIndex: 20, boxShadow: "0 0 0 var(--panel-gap) var(--canvas)" };

/** The page beside the panel: `<main>`, its sibling in the shell (App.tsx). */
const pageBeside = (el: HTMLElement) => el.parentElement?.querySelector<HTMLElement>(":scope > main") ?? null;

/** Resolves once what the panel shows is in, when it is still loading (its part's first use); nothing when it is. */
function loaded(el: HTMLElement): Promise<void> | undefined {
  const loading = () => Boolean(el.querySelector("[data-panel-loading]"));
  if (!loading()) return undefined;
  return new Promise((done) => {
    const watch = new MutationObserver(() => {
      if (loading()) return;
      watch.disconnect();
      done();
    });
    watch.observe(el, { childList: true, subtree: true });
  });
}

/** Puts the panel over the page (or back beside it) at once, outside React: what the motion reads layouts around. */
function floatAside(el: HTMLElement, over: boolean) {
  for (const [k, v] of Object.entries(FLOAT)) el.style.setProperty(k.replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`), over ? String(v) : "");
}

export interface SidePanelDeps {
  /** Optional scope partition (value or getter); switching it resets transient panel/width/back state and fences callbacks. */
  scopeKey?: string | (() => string);
  /** Subscribe to scope changes when `scopeKey` is a getter. */
  subscribeScopeKey?: (listener: () => void) => () => void;
  /** Controlled active panel or reader (`null` for closed; bypasses `usePanel` when supplied). */
  panel?: Panel | null | (() => Panel | null | undefined);
  /** Subscribe to controlled panel updates when `panel` is a getter. */
  subscribePanel?: (listener: () => void) => () => void;
  /** Controlled back-stack availability or reader (bypasses `usePanelCanGoBack` when supplied). */
  canGoBack?: boolean | (() => boolean);
  /** Subscribe to `canGoBack` updates when `canGoBack` is a getter. */
  subscribeCanGoBack?: (listener: () => void) => () => void;
  /** Controlled maximized layout flag or reader (bypasses `useLayout` when supplied). */
  maximized?: boolean | (() => boolean);
  /** Subscribe to `maximized` updates when `maximized` is a getter. */
  subscribeMaximized?: (listener: () => void) => () => void;
  /** Controlled narrow-viewport flag or reader (bypasses `useMedia(NARROW)` when supplied). */
  narrow?: boolean | (() => boolean);
  /** Subscribe to `narrow` updates when `narrow` is a getter. */
  subscribeNarrow?: (listener: () => void) => () => void;
  /** Controlled phone-viewport flag or reader used for close focus fallback (bypasses `mediaMatches(PHONE)`). */
  isPhone?: boolean | (() => boolean);
  /** Close the panel (defaults to `panel.closePanel`). */
  closePanel?: () => void;
  /** Pop one level of the side-panel stack (defaults to `panel.popPanel`). */
  popPanel?: () => boolean | void;
  /** Read the element that opened the panel for close focus restoration (defaults to `panel.panelOpener`). */
  getOpener?: () => Element | null;
  /** Fallback focus target on close (`null` disables fallback; defaults to `activeComposer()?.focus()`). */
  focusFallback?: (() => void) | null;
  /** Custom focus restoration handler on close (defaults to `overlay.returnFocus`). */
  restoreFocus?: (aside: HTMLElement, opener: Element | null, fallback?: () => void) => void;
  /** Whether narrow-screen Back closes/pops the panel (defaults to `true`). */
  closeOnBack?: boolean;
  /** Custom back-overlay registration (replaces `useCloseOnBack` / `history.pushState` when supplied). */
  registerBackOverlay?: (onBack: () => void) => () => void;
  /** Controlled panel width (bypasses `localStorage` width state when supplied). */
  width?: number;
  /** Default reset width (defaults to `600`). */
  defaultWidth?: number;
  /** Controlled combined room width (bypasses `innerWidth` and `ResizeObserver` when supplied). */
  room?: number;
  /** Custom width storage reader (replaces `localStorage.getItem`). */
  readStoredWidth?: () => number | null;
  /** Custom width storage writer (replaces `localStorage.setItem`). */
  writeStoredWidth?: (width: number) => void;
  /** Custom width storage clearer (replaces `localStorage.removeItem`). */
  clearStoredWidth?: () => void;
  /** Invoked on live resize, commit, and reset width updates. */
  onWidthChange?: (width: number) => void;
  /** Invoked when a resize gesture or keyboard adjustment commits. */
  onWidthCommit?: (width: number) => void;
  /** Invoked when width resets to default. */
  onWidthReset?: () => void;
  /** Custom panel content renderer (bypasses built-in lazy panels). */
  renderPanel?: (panel: Panel, actions: SidePanelRenderActions) => ReactNode;
  /** Custom Suspense fallback renderer. */
  renderFallback?: () => ReactNode;
  /** Custom outer view renderer (defaults to `<SidePanelView>`). */
  renderView?: (props: SidePanelViewProps) => ReactNode;
}

export interface SidePanelProps {
  deps?: SidePanelDeps;
}

/**
 * The width the panel is drawn at: the one asked for (dragged, or remembered), within what leaves the page beside it
 * CHAT_MIN. `room` is the page's width plus the panel's, the part of the shell the two share (the sidebar's is not in
 * it), so a folded or hidden sidebar gives the panel more. Never under PANEL_MIN.
 */
export function panelWidth(want: number, room: number) {
  return Math.round(Math.max(PANEL_MIN, Math.min(want, room - CHAT_MIN)));
}

function fallbackRoom(): number {
  return (typeof innerWidth === "number" ? innerWidth : 1280) * 0.72 + CHAT_MIN;
}

function readInitialWidth(deps: SidePanelDeps | undefined): number {
  const fallback = Math.max(PANEL_MIN, deps?.defaultWidth ?? DEFAULT_WIDTH);
  if (deps?.width !== undefined) return Math.max(PANEL_MIN, deps.width);
  try {
    const raw = deps?.readStoredWidth
      ? deps.readStoredWidth()
      : deps?.writeStoredWidth || deps?.clearStoredWidth
        ? null
        : Number(localStorage.getItem(WIDTH_KEY));
    return raw !== null && Number.isFinite(raw) && raw > 0 ? Math.max(PANEL_MIN, raw) : fallback;
  } catch {
    return fallback;
  }
}

function useTrackedScope(
  source: string | (() => string) | undefined,
  subscribe: ((listener: () => void) => () => void) | undefined,
) {
  const isGetter = typeof source === "function";
  const read = useCallback(() => (typeof source === "function" ? source() : (source ?? "")), [source]);
  const committedRef = useRef<{ value: string; version: number } | null>(null);
  const snapRef = useRef<{ value: string; version: number } | null>(null);
  const sub = useCallback((listener: () => void) => {
    if (!subscribe || !isGetter) return noopSubscribe();
    return subscribe(() => {
      const next = read();
      const cur = committedRef.current;
      if (!cur || next !== cur.value) {
        committedRef.current = { value: next, version: (cur?.version ?? 0) + 1 };
      }
      listener();
    });
  }, [subscribe, isGetter, read]);
  const getSnapshot = useCallback(() => {
    const next = read();
    const cur = committedRef.current;
    if (cur && next === cur.value) return cur;
    const nextVersion = cur ? cur.version + 1 : 0;
    if (snapRef.current && snapRef.current.value === next && snapRef.current.version === nextVersion) {
      return snapRef.current;
    }
    snapRef.current = { value: next, version: nextVersion };
    return snapRef.current;
  }, [read]);
  const snap = useSyncExternalStore(sub, getSnapshot, getSnapshot);
  useLayoutEffect(() => {
    committedRef.current = snap;
  }, [snap]);
  const readToken = useCallback(() => {
    const cur = read();
    const committed = committedRef.current;
    return committed && committed.value === cur ? `${committed.version}:${cur}` : `drift:${cur}`;
  }, [read]);
  return { value: snap.value, token: `${snap.version}:${snap.value}`, readToken };
}

function useCachedExternalValue<T>(
  source: T | (() => T) | undefined,
  subscribe: ((listener: () => void) => () => void) | undefined,
): T | undefined {
  const cache = useRef<{ has: boolean; value: T | undefined }>({ has: false, value: undefined });
  const getSnapshot = useCallback((): T | undefined => {
    const next = typeof source === "function" ? (source as () => T)() : source;
    if (cache.current.has && sameValue(cache.current.value, next)) {
      return cache.current.value;
    }
    cache.current = { has: true, value: next };
    return next;
  }, [source]);
  const sub = subscribe && typeof source === "function" ? subscribe : noopSubscribe;
  return useSyncExternalStore(sub, getSnapshot, getSnapshot);
}

function DefaultPanelBridge({ render }: { render: (panel: Panel | null) => ReactNode }) {
  return <>{render(usePanel())}</>;
}

function DefaultCanGoBackBridge({ render }: { render: (canGoBack: boolean) => ReactNode }) {
  return <>{render(usePanelCanGoBack())}</>;
}

function DefaultLayoutBridge({ render }: { render: (layout: Layout) => ReactNode }) {
  return <>{render(useLayout())}</>;
}

function DefaultNarrowBridge({ render }: { render: (narrow: boolean) => ReactNode }) {
  return <>{render(useMedia(NARROW))}</>;
}

const NON_TEXT_INPUT = new Set(["checkbox", "radio", "button", "submit", "reset", "range", "file", "image", "color"]);

function isTextField(target: EventTarget | null): boolean {
  if (!(target instanceof Element)) return false;
  if (target instanceof HTMLInputElement) return !NON_TEXT_INPUT.has(target.type);
  if (target.closest("textarea, select")) return true;
  const ce = target.closest("[contenteditable]");
  return ce ? ce.getAttribute("contenteditable") !== "false" : Boolean((target as HTMLElement).isContentEditable);
}

function dismissOnEscape(e: KeyboardEvent | ReactKeyboardEvent<HTMLElement>, aside: HTMLElement, dismiss: () => void) {
  const native = "nativeEvent" in e ? e.nativeEvent : e;
  if (e.key !== "Escape" || e.defaultPrevented || native.isComposing || native.keyCode === 229) return;
  if ([...document.querySelectorAll("[role=menu],[role=dialog],[role=alertdialog]")].some((el) => !el.closest("[data-closing],[inert]"))) return;
  // Keep the panel open in fields and keep the conversation's global Escape from interrupting an Agent.
  e.stopPropagation();
  if (isTextField(e.target)) return;
  e.preventDefault();
  if (e.repeat) return;
  const unsaved = aside.querySelector("[data-unsaved-edit]");
  if (unsaved && !unsaved.dispatchEvent(new CustomEvent("persona:escape-unsaved", { cancelable: true }))) return;
  dismiss();
}

/** Pure presentational view for the right-hand side panel. */
export function SidePanelView({
  panel,
  maximized = false,
  canGoBack = false,
  width,
  minWidth = PANEL_MIN,
  maxWidth,
  expandedRoom,
  onToggleExpanded,
  onOpenTerminal,
  asideId,
  asideRef,
  pageKey,
  contentKey,
  onClose,
  onBack,
  onResize,
  onCommitWidth,
  onResetWidth,
  onKeyDown,
  renderPanel,
  fallback,
  floating,
  leaving,
  workspace,
}: SidePanelViewProps) {
  if (!panel) return null;
  const back = canGoBack ? onBack : undefined;
  const expanded = expandedRoom !== undefined;
  const expandButton = onToggleExpanded && (
    // host-protected side-panel expand/restore control
    <IconButton
      icon={expanded ? "collapse" : "expand"}
      label={t(expanded ? "sidepanel.restore_split" : "sidepanel.expand_fullscreen")}
      pressed={expanded}
      onClick={onToggleExpanded}
    />
  );
  const closeButton = (
    // host-protected side-panel close control
    <IconButton icon="x" label={t("sidepanel.close")} onClick={onClose} />
  );
  const row = workspace?.row(<>{expandButton}{closeButton}</>);
  // the Terminal and Screen tabs' own panels stay mounted while another tab is shown (#30419, KeptPanel)
  const kept = row ? [workspace?.terminal, workspace?.screen].filter((p): p is NonNullable<typeof p> => Boolean(p)) : [];
  const keptShown = kept.some((p) => keptKey(p) === keptKey(panel));
  const loading = fallback ?? <div data-panel-loading className="flex flex-1 items-center justify-center"><Loading /></div>;
  const header = {
    back,
    backButton: back && (
      // host-protected side-panel stack back navigation
      <IconButton icon="arrowLeft" label={t("sidepanel.back")} onClick={back} />
    ),
    expandButton: row ? undefined : expandButton,
    closeButton: row ? undefined : closeButton,
    compact: row ? true : undefined,
    openTerminal: onOpenTerminal,
  };
  // beside a Persona chat, each of the followed Agent's panels has its picker as its bar's title (#30419, D12): one
  // provider per panel drawn, always there under the tabs so a picker coming or going never mounts a panel again
  const own = (p: Panel, node: ReactNode) => <SidePanelHeaderContext.Provider value={{ ...header, picker: workspace?.pickerFor?.(p) }}>{node}</SidePanelHeaderContext.Provider>;
  const content = (
    <PageBoundary key={contentKey} page={pageKey ?? JSON.stringify(panel)}>
      <Suspense fallback={loading}>
        {keptShown ? null : panel.kind === "new-tab" ? workspace?.newTab : renderPanel ? renderPanel(panel, { onClose, onBack: back }) : body(panel, onClose)}
      </Suspense>
    </PageBoundary>
  );
  return (
    <aside
      ref={asideRef}
      id={asideId}
      data-side-panel=""
      data-panel-kind={panel.kind}
      data-panel-expanded={expanded || undefined}
      aria-label={panelLabel(panel)}
      inert={leaving || undefined}
      tabIndex={-1}
      onKeyDown={onKeyDown ?? ((e) => dismissOnEscape(e, e.currentTarget, expanded && onToggleExpanded ? onToggleExpanded : onClose))}
      // narrow: over the visible part of the page (--kb-top / --kb-h, lib/viewport.ts), so on iOS the terminal's key
      // bar sits on the keyboard instead of under it; fixed, it is outside #root's safe-area padding, so it keeps clear
      // of a landscape notch itself, as the drawer does
      className={cx(
        "fixed inset-x-0 top-(--kb-top) z-30 flex h-(--kb-h) flex-col bg-page shadow-overlay max-lg:pr-[env(safe-area-inset-right)] max-lg:pl-[env(safe-area-inset-left)] lg:relative lg:inset-auto lg:top-auto lg:z-auto lg:h-auto lg:w-(--panel-w) lg:shrink-0 lg:border-l lg:border-line lg:shadow-none",
        maximized && "lg:hidden",
      )}
      style={{ "--panel-w": `${width}px`, "--panel-room": expanded ? `${expandedRoom}px` : undefined, ...(floating ? FLOAT : null) } as CSSProperties}
    >
      {/* the panel is on the right: dragging its left edge left (or ArrowLeft) widens it */}
      {!expanded && <ResizeHandle
        edge="left"
        value={width}
        min={minWidth}
        max={maxWidth}
        onResize={onResize}
        onCommit={onCommitWidth}
        onReset={onResetWidth}
        label={t("sidepanel.resize_label")}
        title={t("sidepanel.resize_title")}
        controls={asideId}
        className="hidden lg:flex"
      />}
      <div className="flex min-h-0 flex-1 flex-col">
        {row}
        {/* a chunk gone after a hub redeploy reloads once, else shows a retry; never a blank panel */}
        <ComposerSurfaceContext.Provider value="side-panel">
          <SidePanelHeaderContext.Provider value={header}>
            {row ? (
              <div className="relative flex min-h-0 flex-1 flex-col">
                {own(panel, content)}
                {kept.map((p) => (
                  <KeptPanel key={keptKey(p)} kind={p.kind} shown={keptKey(p) === keptKey(panel)} releaseAfter={p.kind === "screen" ? SCREEN_KEPT_MS : TERMINAL_KEPT_MS}>
                    {own(p, (
                      <PageBoundary page={keptKey(p)}>
                        <Suspense fallback={loading}>
                          {renderPanel ? renderPanel(p, { onClose, onBack: back }) : body(p, onClose)}
                        </Suspense>
                      </PageBoundary>
                    ))}
                  </KeptPanel>
                ))}
              </div>
            ) : content}
          </SidePanelHeaderContext.Provider>
        </ComposerSurfaceContext.Provider>
      </div>
    </aside>
  );
}

// Keep short tab switches instant, then release the hidden stream and its DOM.
const TERMINAL_KEPT_MS = 30_000;
const SCREEN_KEPT_MS = 30_000;

/** A workspace tab's own panel's identity: the Terminal tab's terminal, the Screen tab's screen; "" for any other. */
function keptKey(p: Panel): string {
  return p.kind === "terminal" ? `terminal:${p.mid}/${p.sid}` : p.kind === "screen" ? `screen:${p.mid}` : "";
}

/**
 * A workspace tab's own panel kept mounted while another tab is shown (#30419), so its stream and picture are there the
 * moment it is chosen again: in one place whether shown or not (moving it would mount it again), at the size it is shown
 * at, invisible and out of reach (not display:none: xterm measures 100px in a hidden box and would resize the pane).
 * `releaseAfter`: let go that long after it was hidden.
 */
function KeptPanel({ kind, shown, releaseAfter, children }: { kind: string; shown: boolean; releaseAfter: number; children: ReactNode }) {
  const [alive, setAlive] = useState(shown);
  if (shown && !alive) setAlive(true);
  useEffect(() => {
    if (shown) return;
    const timer = setTimeout(() => setAlive(false), releaseAfter);
    return () => clearTimeout(timer);
  }, [shown, releaseAfter]);
  if (!alive) return null;
  return (
    <div
      data-kept-panel={kind}
      data-workspace-kept={shown ? "shown" : "kept"}
      inert={!shown || undefined}
      aria-hidden={!shown || undefined}
      className={shown ? "flex min-h-0 flex-1 flex-col" : "pointer-events-none invisible absolute inset-0 flex flex-col"}
    >
      <KeptPanelShownContext.Provider value={shown}>{children}</KeptPanelShownContext.Provider>
    </div>
  );
}

interface SidePanelBodyProps {
  panel: Panel | null;
  canGoBack: boolean;
  layout: Layout;
  narrow: boolean;
  deps?: SidePanelDeps;
  scopeEpoch: number;
  outerScopeToken: string;
  readOuterScopeToken: () => string;
  hasScope: boolean;
}

function SidePanelBody({
  panel,
  canGoBack,
  layout,
  narrow,
  deps,
  scopeEpoch,
  outerScopeToken,
  readOuterScopeToken,
  hasScope,
}: SidePanelBodyProps) {
  const { maximized } = layout;
  const controlledWidth = deps?.width;
  const controlledRoom = deps?.room;
  const hasWidthReader = deps?.readStoredWidth !== undefined;
  const [widthSource, setWidthSource] = useState<{ epoch: number; controlled: boolean; hasReader: boolean; gen: number }>(() => ({
    epoch: scopeEpoch,
    controlled: controlledWidth !== undefined,
    hasReader: hasWidthReader,
    gen: 1,
  }));
  const widthSourceChanged = widthSource.epoch !== scopeEpoch
    || widthSource.controlled !== (controlledWidth !== undefined)
    || widthSource.hasReader !== hasWidthReader;
  const widthGen = widthSourceChanged ? widthSource.gen + 1 : widthSource.gen;
  if (widthSourceChanged) {
    setWidthSource({ epoch: scopeEpoch, controlled: controlledWidth !== undefined, hasReader: hasWidthReader, gen: widthGen });
  }

  const [localWidth, setLocalWidth] = useState<{ gen: number; value: number }>(() => ({
    gen: widthGen,
    value: readInitialWidth(deps),
  }));
  if (localWidth.gen !== widthGen) {
    setLocalWidth({ gen: widthGen, value: readInitialWidth(deps) });
  }

  const [roomSource, setRoomSource] = useState<{ epoch: number; controlled: boolean; gen: number }>(() => ({
    epoch: scopeEpoch,
    controlled: controlledRoom !== undefined,
    gen: 1,
  }));
  const roomSourceChanged = roomSource.epoch !== scopeEpoch || roomSource.controlled !== (controlledRoom !== undefined);
  const roomGen = roomSourceChanged ? roomSource.gen + 1 : roomSource.gen;
  if (roomSourceChanged) {
    setRoomSource({ epoch: scopeEpoch, controlled: controlledRoom !== undefined, gen: roomGen });
  }

  const [measuredRoom, setMeasuredRoom] = useState<{ gen: number; value: number }>(() => ({
    gen: roomGen,
    value: fallbackRoom(),
  }));

  const [backState, setBackState] = useState<{ epoch: number; step: number }>(() => ({ epoch: scopeEpoch, step: 0 }));
  const backStep = backState.epoch === scopeEpoch ? backState.step : 0;

  const effectiveLocalWidth = localWidth.gen === widthGen ? localWidth.value : readInitialWidth(deps);
  const width = controlledWidth !== undefined ? Math.max(PANEL_MIN, controlledWidth) : effectiveLocalWidth;
  const room = controlledRoom !== undefined
    ? controlledRoom
    : (measuredRoom.gen === roomGen ? measuredRoom.value : fallbackRoom());
  const shown = panelWidth(width, room);
  const id = useId();
  const aside = useRef<HTMLElement>(null);
  const open = Boolean(panel);

  const canExpand = !narrow && !maximized;
  const [expandedEpoch, setExpandedEpoch] = useState<number | null>(null);
  const expanded = canExpand && expandedEpoch === scopeEpoch;

  // Opening and closing move (ui/panel-motion.ts): a closed panel stays drawn while it goes, and a new one is drawn
  // over the page first, so nothing on the page is laid out before it moves. Without Web Animations (tests) or with
  // reduced motion, it comes and goes at once. Closing from the expanded layout reveals the chat in one step.
  const presence = usePanelMotion(panel, { enabled: !maximized && !expanded, side: "right", push: !narrow, page: pageBeside, float: floatAside, ready: loaded });
  const drawn = presence.shown;
  if (expandedEpoch !== null && (!drawn || !expanded)) setExpandedEpoch(null);
  const leaving = presence.leaving;
  const motionRef = presence.ref;
  const setAside = useCallback((el: HTMLElement | null) => {
    aside.current = el;
    motionRef(el);
  }, [motionRef]);

  const activeEpochRef = useRef(scopeEpoch);
  const minValidEpochRef = useRef(scopeEpoch);
  const activeWidthGenRef = useRef(widthGen);
  const depsRef = useRef(deps);
  const roomRef = useRef(room);
  const narrowRef = useRef(narrow);
  const canGoBackRef = useRef(canGoBack);
  const readScopeTokenRef = useRef(readOuterScopeToken);
  const extensionConversationRef = useRef(panel?.kind === "extension-conversation" ? panel.conversation : undefined);

  const capturedEpoch = scopeEpoch;
  const capturedScopeToken = outerScopeToken;
  const isCurrent = () => activeEpochRef.current === capturedEpoch && readScopeTokenRef.current() === capturedScopeToken;

  const toggleExpanded = () => {
    if (isCurrent()) setExpandedEpoch(expanded ? null : scopeEpoch);
  };

  // Clicking a non-focusable part of the expanded panel can leave focus on the document. Listen after inner handlers
  // and before the chat's window listener, then return focus to the panel so the next press uses its ordinary close.
  useEffect(() => {
    if (!expanded) return;
    const onEscape = (e: KeyboardEvent) => {
      const el = aside.current;
      if (!el || !(e.target instanceof Node) || el.contains(e.target)) return;
      dismissOnEscape(e, el, () => {
        setExpandedEpoch(null);
        el.focus({ preventScroll: true });
      });
    };
    document.addEventListener("keydown", onEscape);
    return () => document.removeEventListener("keydown", onEscape);
  }, [expanded]);

  const handleClose = () => {
    if (!isCurrent()) return;
    (depsRef.current?.closePanel ?? closePanel)();
  };

  const handleOpenTerminal = (mid: string, sid: string) => {
    if (!isCurrent()) return;
    if (narrow) {
      navigate({ name: "session", mid, sid, view: "term" });
      handleClose();
    } else {
      openPanel({ kind: "terminal", mid, sid }, { push: true });
    }
  };

  const handleContextBack = () => {
    if (!isCurrent()) return;
    (depsRef.current?.popPanel ?? popPanel)();
  };

  const handleBack = (navigating?: boolean) => {
    // On a link to another page useSessionPanels saves the current panel and closes it there.
    if (navigating || !isCurrent()) return;
    const overlays = [...document.querySelectorAll<HTMLElement>("[data-menu],[role=menu],[role=dialog]")].filter(
      (el) => !el.closest("[data-closing],[inert]"),
    );
    const topOverlay = overlays[overlays.length - 1];
    if (topOverlay) {
      topOverlay.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      setBackState((prev) => ({ epoch: capturedEpoch, step: prev.epoch === capturedEpoch ? prev.step + 1 : 1 }));
      return;
    }
    const customPop = depsRef.current?.popPanel;
    const popped = customPop ? customPop() : popPanel();
    if (popped === true || (popped === undefined && canGoBackRef.current)) {
      setBackState((prev) => ({ epoch: capturedEpoch, step: prev.epoch === capturedEpoch ? prev.step + 1 : 1 }));
    }
  };

  const handleBackRef = useRef(handleBack);

  useLayoutEffect(() => {
    depsRef.current = deps;
    roomRef.current = room;
    narrowRef.current = narrow;
    canGoBackRef.current = canGoBack;
    activeWidthGenRef.current = widthGen;
    readScopeTokenRef.current = readOuterScopeToken;
    handleBackRef.current = handleBack;
    if (panel) {
      extensionConversationRef.current = panel.kind === "extension-conversation" ? panel.conversation : undefined;
    }
  });

  useLayoutEffect(() => {
    activeEpochRef.current = scopeEpoch;
    if (scopeEpoch > minValidEpochRef.current) {
      minValidEpochRef.current = scopeEpoch;
    }
    return () => {
      if (activeEpochRef.current === scopeEpoch) activeEpochRef.current = 0;
    };
  }, [scopeEpoch]);

  const closeOnBack = deps?.closeOnBack !== false;
  const customRegisterBack = deps?.registerBackOverlay;
  const backOverlayStep = scopeEpoch * 1_000_000 + backStep;
  const useDefaultBack = open && narrow && closeOnBack && !customRegisterBack;
  // narrow, it covers the page: Back closes any open inner menu/dialog without its own Back entry first, then pops
  // one level in the side-panel stack, and finally closes the panel (staying on the conversation)
  useCloseOnBack(useDefaultBack, handleBack, useDefaultBack, backOverlayStep);

  useEffect(() => {
    if (!open || !narrow || !closeOnBack || !customRegisterBack) return;
    const runEpoch = scopeEpoch;
    const runScopeToken = outerScopeToken;
    let active = true;
    const cleanup = customRegisterBack(() => {
      if (!active || activeEpochRef.current !== runEpoch || readScopeTokenRef.current() !== runScopeToken) return;
      handleBackRef.current();
    });
    return () => {
      active = false;
      cleanup?.();
    };
  }, [open, narrow, closeOnBack, customRegisterBack, backOverlayStep, scopeEpoch, outerScopeToken]);

  // Closed (×, Esc, its button again): the focus goes back to the button that opened it, else to the message box, not
  // to the page (#5155). Not the message box on a phone: that would bring the keyboard up.
  useEffect(() => {
    const el = aside.current;
    if (!open || !el) return;
    const openedEpoch = scopeEpoch;
    return () => {
      if (
        openedEpoch < minValidEpochRef.current
        || (activeEpochRef.current !== 0 && activeEpochRef.current !== openedEpoch)
      ) return;
      const cur = depsRef.current;
      const convTarget = extensionConversationRef.current?.getReturnTarget();
      extensionConversationRef.current = undefined;
      const opener = cur?.getOpener
        ? cur.getOpener()
        : (convTarget?.opener?.isConnected ? convTarget.opener : null) ?? panelOpener();
      const phone = cur?.isPhone !== undefined
        ? (typeof cur.isPhone === "function" ? cur.isPhone() : cur.isPhone)
        : mediaMatches(PHONE);
      const fallback = phone
        ? undefined
        : cur?.focusFallback !== undefined
          ? (cur.focusFallback ?? undefined)
          : () => activeComposer()?.focus();
      if (cur?.restoreFocus) cur.restoreFocus(el, opener, fallback);
      else returnFocus(el, opener, fallback);
      if (narrowRef.current && convTarget?.scroll?.element.isConnected) {
        convTarget.scroll.element.scrollTop = convTarget.scroll.top;
      }
    };
  }, [open, scopeEpoch]);

  // The page (<main>, the panel's sibling, App.tsx) and the panel share the room: measure it before paint, and again
  // whenever the page's width changes (window resized, sidebar folded / hidden / back). Their sum does not change with
  // the panel's own width, so this does not feed back on itself.
  useLayoutEffect(() => {
    if (controlledRoom !== undefined) return;
    const el = aside.current;
    const main = el?.parentElement?.querySelector<HTMLElement>(":scope > main");
    if (!el || !main) {
      setMeasuredRoom({ gen: roomGen, value: fallbackRoom() });
      return;
    }
    // over the page while it moves, the page has the whole room (less the gap the panel keeps from it)
    // (the same room again draws nothing again: the page widening as a panel closes would redraw what is in it)
    const measure = () => {
      const style = getComputedStyle(el);
      const gap = parseFloat(style.getPropertyValue("--panel-gap")) || 0;
      // Include the margin: while expanded, its negative margin cancels out the width added over the chat.
      const taken = el.style.position === "absolute" ? 0 : el.getBoundingClientRect().width + (parseFloat(style.marginLeft) || 0);
      const value = main.getBoundingClientRect().width + taken - gap;
      setMeasuredRoom((was) => (was.gen === roomGen && Math.abs(was.value - value) < 0.5 ? was : { gen: roomGen, value }));
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(main);
    return () => ro.disconnect();
  }, [open, controlledRoom, roomGen]);

  const handleResize = (w: number) => {
    if (!isCurrent()) return;
    if (depsRef.current?.width === undefined) {
      setLocalWidth({ gen: activeWidthGenRef.current, value: w });
    }
    depsRef.current?.onWidthChange?.(w);
  };

  const handleCommitWidth = (w: number) => {
    if (!isCurrent()) return;
    const cur = depsRef.current;
    const next = panelWidth(w, roomRef.current);
    if (cur?.width === undefined) {
      setLocalWidth({ gen: activeWidthGenRef.current, value: next });
    }
    try {
      if (cur?.writeStoredWidth) {
        cur.writeStoredWidth(next);
      } else if (cur?.width === undefined && !cur?.readStoredWidth && !cur?.clearStoredWidth) {
        localStorage.setItem(WIDTH_KEY, String(next));
      }
    } catch {
      // storage refused (private mode / quota): width lasts this session
    } finally {
      cur?.onWidthChange?.(next);
      cur?.onWidthCommit?.(next);
    }
  };

  const handleResetWidth = () => {
    if (!isCurrent()) return;
    const cur = depsRef.current;
    const next = Math.max(PANEL_MIN, cur?.defaultWidth ?? DEFAULT_WIDTH);
    if (cur?.width === undefined) {
      setLocalWidth({ gen: activeWidthGenRef.current, value: next });
    }
    try {
      if (cur?.clearStoredWidth) {
        cur.clearStoredWidth();
      } else if (cur?.width === undefined && !cur?.readStoredWidth && !cur?.writeStoredWidth) {
        localStorage.removeItem(WIDTH_KEY);
      }
    } catch {
      // storage refused (private mode / quota): reset lasts this session
    } finally {
      cur?.onWidthChange?.(next);
      cur?.onWidthReset?.();
    }
  };

  // the workspace's tabs (#30419): only for the store's panel (not a controlled one), while the Labs trial is on
  const workspace = useWorkspaceRow(deps?.panel !== undefined ? null : drawn, narrow, !narrow && !maximized && !layout.sidebarCollapsed);
  const lab = useWorkspaceLab();
  // a New tab (#35847) is the workspace's: with the trial switched off there is none to draw it, so it closes
  const orphan = drawn?.kind === "new-tab" && !lab;
  useEffect(() => {
    if (orphan) handleClose();
  });
  const target = drawn?.kind === "extension-conversation" ? drawn.conversation.key : drawn;
  const pageKey = target ? (hasScope ? JSON.stringify([scopeEpoch, target]) : JSON.stringify(target)) : undefined;
  const viewProps: SidePanelViewProps = {
    panel: drawn,
    floating: presence.floating,
    leaving,
    maximized,
    canGoBack,
    width: shown,
    minWidth: PANEL_MIN,
    maxWidth: panelWidth(Infinity, room),
    expandedRoom: expanded ? room : undefined,
    onToggleExpanded: canExpand && open ? toggleExpanded : undefined,
    onOpenTerminal: open ? handleOpenTerminal : undefined,
    asideId: id,
    asideRef: setAside,
    pageKey,
    contentKey: hasScope ? scopeEpoch : undefined,
    onClose: handleClose,
    onBack: handleContextBack,
    onResize: handleResize,
    onCommitWidth: handleCommitWidth,
    onResetWidth: handleResetWidth,
    renderPanel: deps?.renderPanel,
    fallback: deps?.renderFallback?.(),
    workspace,
  };
  if (deps?.renderView) return <>{deps.renderView(viewProps)}</>;
  return <SidePanelView {...viewProps} />;
}

export function SidePanel({ deps }: SidePanelProps = {}) {
  const trackedScope = useTrackedScope(deps?.scopeKey, deps?.subscribeScopeKey);
  const panelScope = trackedScope.token;
  const [scope, setScope] = useState<{ key: string; epoch: number }>(() => ({ key: panelScope, epoch: 1 }));
  const effectiveEpoch = scope.key === panelScope ? scope.epoch : scope.epoch + 1;
  if (scope.key !== panelScope) {
    setScope({ key: panelScope, epoch: effectiveEpoch });
  }

  const controlledPanel = useCachedExternalValue(deps?.panel, deps?.subscribePanel);
  const controlledCanGoBack = useCachedExternalValue(deps?.canGoBack, deps?.subscribeCanGoBack);
  const controlledMaximized = useCachedExternalValue(deps?.maximized, deps?.subscribeMaximized);
  const controlledNarrow = useCachedExternalValue(deps?.narrow, deps?.subscribeNarrow);

  const needDefaultPanel = deps?.panel === undefined;
  const needDefaultCanGoBack = deps?.canGoBack === undefined;
  const needDefaultMaximized = deps?.maximized === undefined;
  const needDefaultNarrow = deps?.narrow === undefined;
  const hasScope = deps?.scopeKey !== undefined;

  const renderBody = (panel: Panel | null, canGoBack: boolean, layout: Layout, narrow: boolean) => (
    <SidePanelBody
      panel={panel}
      canGoBack={canGoBack}
      layout={layout}
      narrow={narrow}
      deps={deps}
      scopeEpoch={effectiveEpoch}
      outerScopeToken={trackedScope.token}
      readOuterScopeToken={trackedScope.readToken}
      hasScope={hasScope}
    />
  );

  const renderWithNarrow = (panel: Panel | null, canGoBack: boolean, layout: Layout) => {
    if (needDefaultNarrow) {
      return <DefaultNarrowBridge render={(narrow) => renderBody(panel, canGoBack, layout, narrow)} />;
    }
    return renderBody(panel, canGoBack, layout, Boolean(controlledNarrow));
  };

  const renderWithMaximized = (panel: Panel | null, canGoBack: boolean) => {
    if (needDefaultMaximized) {
      return <DefaultLayoutBridge render={(layout) => renderWithNarrow(panel, canGoBack, layout)} />;
    }
    return renderWithNarrow(panel, canGoBack, { maximized: Boolean(controlledMaximized), sidebarCollapsed: true });
  };

  const renderWithCanGoBack = (panel: Panel | null) => {
    if (needDefaultCanGoBack) {
      return <DefaultCanGoBackBridge render={(canGoBack) => renderWithMaximized(panel, canGoBack)} />;
    }
    return renderWithMaximized(panel, Boolean(controlledCanGoBack));
  };

  if (needDefaultPanel) {
    return <DefaultPanelBridge render={renderWithCanGoBack} />;
  }
  return renderWithCanGoBack(controlledPanel ?? null);
}


/** The right-hand workspace's Overview tab (#30419, D3): the place the Agent's chat (views/shell/chat/ChatView.tsx) draws its
 *  session overview into, so the overview keeps the chat's transcript and its jumps. It tells the window when it comes and
 *  goes; the chat looks for it by its session. */
function OverviewSlot({ mid, sid }: { mid: string; sid: string }) {
  useEffect(() => {
    const told = () => void window.dispatchEvent(new Event("persona:overview-slot"));
    told();
    return told;
  }, []);
  return <div data-overview-slot={`${mid}/${sid}`} className="flex min-h-0 flex-1 flex-col" />;
}

function body(p: Panel, onClose: () => void) {
  switch (p.kind) {
    case "extension-conversation":
      return <ExtensionConversationPanel key={p.conversation.key} conversation={p.conversation} onClose={onClose} />;
    case "files":
      return <FilesPanel key={directoryPanelKey(p)} mid={p.mid} sid={p.sid} cwd={p.cwd} path={p.path} file={p.file} highlight={p.highlight} kept={p.kept} onClose={onClose} />;
    case "git":
      return <GitPanel key={directoryPanelKey(p)} mid={p.mid} sid={p.sid} cwd={p.cwd} at={p.at} onClose={onClose} />;
    case "review":
      return <ReviewPanel key={directoryPanelKey(p)} mid={p.mid} sid={p.sid} cwd={p.cwd} scope={p.scope} base={p.base} target={p.target} live={p.live} at={p.at} opened={p} onClose={onClose} />;
    case "changes":
      return <ChangesPanel key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} opened={p} onClose={onClose} />;
    case "file":
      return <FileViewerPanel key={`${p.mid}:${p.path}:${p.line ?? ""}-${p.to ?? ""}${p.readOnly ? ":ro" : ""}:${p.navigationId ?? ""}`} mid={p.mid} sid={p.sid} path={p.path} cwd={p.cwd} line={p.line} to={p.to} markdown={p.markdown} readOnly={p.readOnly} onClose={onClose} />;
    case "link":
      return <LinkPanel key={`${p.manager ?? ""} ${p.url}`} url={p.url} title={p.title} manager={p.manager} onClose={onClose} />;
    case "conversation-tasks":
      return <ConversationTasksPanel key={JSON.stringify([p.manager, p.mid, p.sid])} sid={p.sid} manager={p.manager} onClose={onClose} />;
    case "task":
      return <TaskPanel key={`${p.manager ?? ""}:${p.todo}`} todoId={p.todo} manager={p.manager} agent={p.agent} onClose={onClose} />;
    case "agent":
      // never a subagent's own conversation: openPanel opens its parent's instead (#5030, lib/subagent-link.ts)
      return <AgentPanel key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} onClose={onClose} />;
    case "terminal":
      return <TerminalPanel key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} onClose={onClose} />;
    case "overview":
      return <OverviewSlot key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} />;
    case "team":
      return <TeamPanel key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} worker={p.worker} at={p.at} onClose={onClose} />;
    case "sides":
      // keyed by the parent, not the side: picking another pill keeps the strip where it is
      return <SidesPanel key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} side={p.side} at={p.at} onClose={onClose} />;
    case "background":
      // keyed by the session, not the run: asking for another run (a new object) goes to its detail without a remount
      return <BackgroundPanel key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} opened={p} onClose={onClose} />;
    case "subagent":
      return <SubagentPanel key={`${p.mid}/${p.sid}`} mid={p.mid} sid={p.sid} parentMid={p.parentMid} parentSid={p.parentSid} call={p.call} from={p.from} onClose={onClose} />;
    case "inbox-chat":
      return <InboxChatPanel key={p.key} chatKey={p.key} onClose={onClose} />;
    case "card-details":
      return <CardDetailsPanel key={p.key} detailsKey={p.key} onClose={onClose} />;
    case "message":
      // keyed by the conversation, not the message: switching pinned anchors keeps the panel mounted without remounting
      return <PinnedMessagePanel key={`${p.mid}/${p.sid}`} panel={p} onClose={onClose} />;
    case "preview":
      return <PreviewPanel key={`${p.mid}/${p.sid}/${p.port ?? ""}${p.path ?? ""}`} mid={p.mid} sid={p.sid} cwd={p.cwd} port={p.port} path={p.path} onClose={onClose} />;
    case "usage":
      return <UsagePanel key="usage" onClose={onClose} />;
    case "screen":
      return <ScreenPanel key={p.mid} mid={p.mid} onClose={onClose} />;
    case "extension":
      // keyed by the page: moving between the app's pages keeps it mounted, with its state
      return <ExtensionSidePanel key={`${p.manager ?? ""}:${p.extension}/${p.ui}`} panel={p} onClose={onClose} />;
  }
}
