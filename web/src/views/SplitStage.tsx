// Multi-session Split Stage view (/split): monitor and interact with up to 6 live Agent
// sessions side by side with recursive splits, drag-resize dividers, 5-region drag docking,
// preset layouts, and compact auto-collapsed composers per pane.
import {
  memo,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type DragEvent,
  type KeyboardEvent,
  type PointerEvent as ReactPointerEvent,
} from "react";
import { t } from "../i18n";
import { useHerdrTabName } from "../lib/agents-display";
import { isBackgroundSupervisor } from "../lib/background-supervisor";
import { ComposerSurfaceContext } from "../lib/composer-collapse";
import { conversationRoute } from "../lib/conversation-page";
import { conversationTitle, newestFirst } from "../lib/conversations";
import { ago, sessionTitle, shortPath, stateOf } from "../lib/format";
import { toggleSidebarColumn } from "../lib/layout";
import { useShownManager } from "../lib/manager-choice";
import { machineWithHub } from "../lib/mesh";
import { agentKey } from "../lib/pins";
import { navigate } from "../lib/router";
import { composing } from "../lib/send-history";
import { useAgentSessions } from "../lib/sessions";
import { recordSmartSessionFocus, smartAgentOrder } from "../lib/smart-agent-sort";
import { NARROW, useMedia } from "../lib/viewport";
import {
  addSplitPane,
  applySplitPreset,
  assignSplitPane,
  autoFillSplitPanes,
  closeSplitPane,
  collectPanes,
  countPanes,
  dockSessionIntoSplitPane,
  equalizeAllSplitBranches,
  equalizeSplitBranch,
  MAX_SPLIT_PANES,
  MIN_PANE_RATIO,
  moveOrDockPane,
  normalizeSizes,
  resolveFiveRegionDropDirection,
  setFocusedSplitPane,
  setSplitBranchSizes,
  splitStagePane,
  swapSplitPanes,
  toggleMaximizeSplitPane,
  useSplitStageState,
  type SplitContainerNode,
  type SplitDockRegion,
  type SplitPaneNode,
  type SplitPresetId,
  type SplitSessionTarget,
  type SplitStageNode,
} from "../lib/split-stage";
import {
  endSplitDrag,
  hasSplitDragData,
  readSplitDragPayload,
  startSplitDrag,
  useActiveSplitDrag,
  type SplitDragPayload,
} from "../lib/split-drag";
import { getState, useStore } from "../lib/store";
import type { Machine, Session } from "../lib/types";
import { Button, cx, IconButton, Menu, useMenu } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { SEARCH_FOCUS } from "../ui/SearchField";
import { StatusMark } from "../ui/StatusMark";
import { ChatView } from "./chat/ChatView";
import { SwarmBoardSlot } from "./chat/SwarmBoardSlot";
import { spaceLabel } from "../lib/space-name";
import { sidebarConversations } from "./SidebarDirections";

const PRESETS: readonly { id: SplitPresetId; key: string }[] = [
  { id: "auto", key: "split-stage.preset_auto" },
  { id: "cols-2", key: "split-stage.preset_cols_2" },
  { id: "cols-3", key: "split-stage.preset_cols_3" },
  { id: "rows-2", key: "split-stage.preset_rows_2" },
  { id: "grid-2x2", key: "split-stage.preset_grid_2x2" },
  { id: "focus-left", key: "split-stage.preset_focus_left" },
];
const NO_SESSIONS: readonly Session[] = [];

const splitSessionTitle = (s: Session, preferTab: boolean) => s.assistant ? conversationTitle(s) : sessionTitle(s, preferTab);

function openFullSession({ mid, sid }: SplitSessionTarget, row?: Session) {
  const { sessions, assistant } = getState();
  navigate(conversationRoute(mid, sid, sessions, assistant, row));
}

function dropOverlayClasses(region: SplitDockRegion): string {
  switch (region) {
    case "left":
      return "inset-y-1 left-1 w-1/2";
    case "right":
      return "inset-y-1 right-1 w-1/2";
    case "top":
      return "inset-x-1 top-1 h-1/2";
    case "bottom":
      return "inset-x-1 bottom-1 h-1/2";
    case "center":
      return "inset-1";
  }
}

function dropRegionLabel(region: SplitDockRegion, isPaneMove: boolean): string {
  if (isPaneMove) {
    switch (region) {
      case "left":
        return t("split-stage.drop_move_left");
      case "right":
        return t("split-stage.drop_move_right");
      case "top":
        return t("split-stage.drop_move_top");
      case "bottom":
        return t("split-stage.drop_move_bottom");
      case "center":
        return t("split-stage.drop_swap");
    }
  }
  switch (region) {
    case "left":
      return t("split-stage.drop_left");
    case "right":
      return t("split-stage.drop_right");
    case "top":
      return t("split-stage.drop_top");
    case "bottom":
      return t("split-stage.drop_bottom");
    case "center":
      return t("split-stage.drop_center");
  }
}

interface SessionPickerProps {
  sessions: readonly Session[];
  machines: readonly Machine[];
  current: SplitSessionTarget | null;
  preferTab: boolean;
  onPick: (target: SplitSessionTarget) => void;
  onClose: () => void;
}

function SessionPickerPopover({ sessions, machines, current, preferTab, onPick, onClose }: SessionPickerProps) {
  const [filter, setFilter] = useState("");
  const [activeKey, setActiveKey] = useState<string>();
  const inputRef = useRef<HTMLInputElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  const listId = useId();

  useEffect(() => {
    inputRef.current?.focus();
  }, []);

  useEffect(() => {
    const onPointerDown = (e: PointerEvent) => {
      if (!popoverRef.current?.contains(e.target as Node)) onClose();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    return () => document.removeEventListener("pointerdown", onPointerDown, true);
  }, [onClose]);

  const handleDialogKeyDown = useCallback(
    (e: KeyboardEvent<HTMLDivElement>) => {
      if (composing(e.nativeEvent)) return;
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        onClose();
        return;
      }
      if (e.key === "Tab" && popoverRef.current) {
        const focusables = Array.from(
          popoverRef.current.querySelectorAll<HTMLElement>(
            'input:not([disabled]), button:not([disabled]), [tabindex]:not([tabindex="-1"])',
          ),
        );
        if (focusables.length === 0) return;
        const first = focusables[0]!;
        const last = focusables[focusables.length - 1]!;
        if (e.shiftKey && document.activeElement === first) {
          e.preventDefault();
          last.focus();
        } else if (!e.shiftKey && document.activeElement === last) {
          e.preventDefault();
          first.focus();
        }
      }
    },
    [onClose],
  );

  const groups = useMemo(() => {
    const q = filter.trim().toLowerCase();
    const list = q
      ? sessions.filter((s) => {
          const hay = [
            splitSessionTitle(s, preferTab),
            s.title,
            spaceLabel(s),
            s.slot_name,
            s.cwd,
            machineWithHub(s.machine_id, machines as Machine[]),
          ]
            .filter(Boolean)
            .join(" ")
            .toLowerCase();
          return hay.includes(q);
        })
      : sessions;
    return [
      { key: "sidebar.persona_chats", items: list.filter((s) => s.assistant).slice(0, 60) },
      { key: "split-stage.coding_agents", items: list.filter((s) => !s.assistant).slice(0, 60) },
    ].filter((group) => group.items.length > 0);
  }, [filter, machines, preferTab, sessions]);
  const options = useMemo(() => groups.flatMap((group) => group.items), [groups]);
  const isCurrent = (s: Session) => current?.mid === s.machine_id && current?.sid === s.session_id;
  const active = options.find((s) => agentKey(s) === activeKey) ?? (!filter.trim() ? options.find(isCurrent) : undefined) ?? options[0];
  const optionId = (s: Session) => `${listId}-${encodeURIComponent(agentKey(s))}`;
  const activeId = active && optionId(active);
  useLayoutEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" });
  }, [activeId]);

  const search = (value: string) => {
    setFilter(value);
    setActiveKey(undefined);
  };
  const pick = (s: Session) => {
    if (!s.assistant) recordSmartSessionFocus(s.machine_id, s.session_id);
    onPick({ mid: s.machine_id, sid: s.session_id });
    onClose();
  };
  const handleSearchKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (!active || composing(e.nativeEvent)) return;
    if (e.key === "Enter") {
      e.preventDefault();
      pick(active);
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const step = e.key === "ArrowDown" ? 1 : -1;
      const index = Math.max(0, Math.min(options.length - 1, options.indexOf(active) + step));
      setActiveKey(agentKey(options[index]));
    }
  };

  return (
    <div
      ref={popoverRef}
      role="dialog"
      aria-label={t("split-stage.pick_session")}
      data-split-session-picker
      onKeyDown={handleDialogKeyDown}
      className="absolute left-2 top-full z-30 mt-1 flex max-h-80 w-72 max-w-full flex-col overflow-hidden rounded-card border border-line bg-surface shadow-card"
    >
      <div className="flex items-center gap-1.5 border-b border-line px-2.5 py-1.5">
        <label className={cx("flex h-8 min-w-0 flex-1 items-center gap-1.5 rounded-chip bg-field px-2.5 pointer-coarse:h-11", SEARCH_FOCUS)}>
          <Icon name="search" size={13} className="shrink-0 text-ink-3" />
          <input
            ref={inputRef}
            role="combobox"
            aria-label={t("split-stage.search_sessions")}
            aria-autocomplete="list"
            aria-expanded={options.length > 0}
            aria-controls={listId}
            aria-activedescendant={activeId}
            value={filter}
            onChange={(e) => search(e.target.value)}
            onKeyDown={handleSearchKeyDown}
            placeholder={t("split-stage.search_sessions")}
            className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
          />
          {filter && (
            <IconButton
              icon="x"
              size={20}
              iconSize={11}
              label={t("assistant-history.clear_search")}
              className="pointer-coarse:min-h-11 pointer-coarse:min-w-11"
              onClick={() => {
                search("");
                inputRef.current?.focus({ preventScroll: true });
              }}
            />
          )}
        </label>
        <IconButton icon="x" size={24} iconSize={13} label={t("split-stage.close_picker")} className="pointer-coarse:min-h-11 pointer-coarse:min-w-11" onClick={onClose} />
      </div>
      <div id={listId} role="listbox" aria-label={t("split-stage.pick_session")} hidden={options.length === 0} className="min-h-0 flex-1 overflow-y-auto overscroll-contain p-1">
        {groups.map(({ key, items }) => (
          <div key={key} role="group" aria-label={t(key)}>
            <div className="px-2 pt-2 pb-1 text-label font-semibold text-ink-3">{t(key)}</div>
            {items.map((s) => {
              const assigned = isCurrent(s);
              return (
                <button
                  key={agentKey(s)}
                  id={optionId(s)}
                  type="button"
                  role="option"
                  aria-selected={s === active}
                  aria-current={assigned || undefined}
                  onFocus={() => setActiveKey(agentKey(s))}
                  onClick={() => pick(s)}
                  className={cx(
                    "flex w-full items-center gap-2 rounded-control px-2 py-1.5 text-left transition-colors pointer-coarse:min-h-11",
                    s === active ? "bg-hover-2" : "hover:bg-hover",
                  )}
                >
                  <StatusMark state={stateOf(s)} size="sm" />
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-xs font-medium text-ink">{splitSessionTitle(s, preferTab)}</div>
                    <div className="truncate text-xs text-ink-3">
                      {machineWithHub(s.machine_id, machines as Machine[])}
                      {s.cwd ? ` · ${shortPath(s.cwd)}` : ""}
                    </div>
                  </div>
                  {s.updated_at && <span className="shrink-0 text-xs text-ink-3">{ago(s.updated_at)}</span>}
                  {assigned && <Icon name="check" size={13} className="shrink-0 text-ink-3" />}
                </button>
              );
            })}
          </div>
        ))}
      </div>
      {options.length === 0 && (
        <div role="status" className="px-2.5 py-4 text-center text-xs text-ink-3">{t("split-stage.no_matching_sessions")}</div>
      )}
    </div>
  );
}

interface PaneViewProps {
  pane: SplitPaneNode;
  allPanes: readonly SplitPaneNode[];
  sessions: readonly Session[];
  machines: readonly Machine[];
  sessionIndex: ReadonlyMap<string, Session>;
  preferTab: boolean;
  totalPanes: number;
  focused: boolean;
  maximized: boolean;
}

const SplitPaneCard = memo(function SplitPaneCard({
  pane,
  allPanes,
  sessions,
  machines,
  sessionIndex,
  preferTab,
  totalPanes,
  focused,
  maximized,
}: PaneViewProps) {
  const [pickerOpen, setPickerOpen] = useState(false);
  const [dropRegion, setDropRegion] = useState<SplitDockRegion | null>(null);
  const activeDrag = useActiveSplitDrag();
  const cardRef = useRef<HTMLDivElement>(null);

  const session = pane.target ? sessionIndex.get(`${pane.target.mid}\u0000${pane.target.sid}`) : undefined;
  const hostLabel = pane.target ? machineWithHub(pane.target.mid, machines as Machine[]) : "";
  const title = session ? splitSessionTitle(session, preferTab) : pane.target ? pane.target.sid.slice(0, 10) : t("split-stage.pick_session");
  const canSplitMore = totalPanes < MAX_SPLIT_PANES;
  const isSelfDragged = activeDrag?.kind === "pane" && activeDrag.paneId === pane.id;
  const isPaneMove = activeDrag?.kind === "pane";
  const isDropCandidate = Boolean(activeDrag && !isSelfDragged);

  const nextPaneId = useMemo(() => {
    if (allPanes.length < 2) return null;
    const idx = allPanes.findIndex((p) => p.id === pane.id);
    return allPanes[(idx + 1) % allPanes.length]?.id ?? null;
  }, [allPanes, pane.id]);

  // Clear stale drop overlay when drag ends anywhere in the window.
  useEffect(() => {
    if (!activeDrag) setDropRegion(null);
  }, [activeDrag]);

  const resolveAllowedRegion = useCallback(
    (rawRegion: SplitDockRegion, drag: SplitDragPayload | null): SplitDockRegion | null => {
      if (drag?.kind === "pane") {
        if (drag.paneId === pane.id) return null;
        return rawRegion;
      }
      if (drag?.kind === "session") {
        const alreadyOpenElsewhere = allPanes.some(
          (p) => p.id !== pane.id && p.target?.mid === drag.mid && p.target?.sid === drag.sid,
        );
        const sameAsSelf = pane.target?.mid === drag.mid && pane.target?.sid === drag.sid;
        if (sameAsSelf) return null;
        if (!canSplitMore && !alreadyOpenElsewhere) return "center";
      }
      return rawRegion;
    },
    [allPanes, canSplitMore, pane.id, pane.target?.mid, pane.target?.sid],
  );

  const handleDragOver = useCallback(
    (e: DragEvent<HTMLDivElement>) => {
      if (!hasSplitDragData(e.dataTransfer)) return;
      const rect = cardRef.current?.getBoundingClientRect();
      if (!rect) return;
      const rawRegion = resolveFiveRegionDropDirection(
        e.clientX - rect.left,
        e.clientY - rect.top,
        rect.width,
        rect.height,
      );
      const allowed = resolveAllowedRegion(rawRegion, activeDrag);
      if (!allowed) {
        setDropRegion(null);
        return;
      }
      e.preventDefault();
      e.dataTransfer.dropEffect = "move";
      setDropRegion(allowed);
    },
    [activeDrag, resolveAllowedRegion],
  );

  const handleDragLeave = useCallback((e: DragEvent<HTMLDivElement>) => {
    if (cardRef.current?.contains(e.relatedTarget as Node | null)) return;
    setDropRegion(null);
  }, []);

  const handleDrop = useCallback(
    (e: DragEvent<HTMLDivElement>) => {
      const dragged = readSplitDragPayload(e.dataTransfer);
      const rect = cardRef.current?.getBoundingClientRect();
      const computed = rect
        ? resolveFiveRegionDropDirection(e.clientX - rect.left, e.clientY - rect.top, rect.width, rect.height)
        : (dropRegion ?? "center");
      const region = resolveAllowedRegion(dropRegion ?? computed, dragged);
      setDropRegion(null);
      endSplitDrag();
      if (!dragged || !region) return;
      e.preventDefault();
      e.stopPropagation();
      if (dragged.kind === "pane") {
        moveOrDockPane(dragged.paneId, pane.id, region);
      } else {
        recordSmartSessionFocus(dragged.mid, dragged.sid);
        dockSessionIntoSplitPane(pane.id, region, { mid: dragged.mid, sid: dragged.sid });
      }
    },
    [dropRegion, pane.id, resolveAllowedRegion],
  );

  const handlePaneDragStart = useCallback(
    (e: DragEvent<HTMLElement>) => {
      startSplitDrag({ kind: "pane", paneId: pane.id, target: pane.target, title }, e.dataTransfer);
    },
    [pane.id, pane.target, title],
  );

  const panelClose = useCallback(() => closeSplitPane(pane.id), [pane.id]);

  return (
    <div
      ref={cardRef}
      data-split-pane={pane.id}
      data-focused={focused ? "true" : "false"}
      data-drop-region={dropRegion ?? undefined}
      onMouseDown={() => {
        setFocusedSplitPane(pane.id);
        if (pane.target && !session?.assistant) recordSmartSessionFocus(pane.target.mid, pane.target.sid);
      }}
      onFocusCapture={() => {
        setFocusedSplitPane(pane.id);
        if (pane.target && !session?.assistant) recordSmartSessionFocus(pane.target.mid, pane.target.sid);
      }}
      onDragOver={handleDragOver}
      onDragLeave={handleDragLeave}
      onDrop={handleDrop}
      className={cx(
        "@container relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden rounded-card border bg-surface transition-[border-color,opacity]",
        focused ? "border-accent-ink" : isDropCandidate ? "border-dashed border-accent-ink" : "border-line",
        isSelfDragged && "opacity-55",
      )}
    >
      <div className="relative flex h-9 shrink-0 items-center gap-1 border-b border-line bg-inset px-1.5">
        <span
          draggable
          data-split-pane-drag-handle={pane.id}
          title={t("split-stage.drag_pane_handle")}
          aria-label={t("split-stage.drag_pane_handle")}
          onDragStart={handlePaneDragStart}
          onDragEnd={() => endSplitDrag()}
          className="flex h-6 w-5 shrink-0 cursor-grab items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink active:cursor-grabbing"
        >
          <Icon name="grip" size={13} />
        </span>

        <button
          type="button"
          draggable
          data-split-pane-picker-trigger
          onDragStart={handlePaneDragStart}
          onDragEnd={() => endSplitDrag()}
          onClick={() => setPickerOpen((v) => !v)}
          className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden rounded-control px-1.5 py-1 text-left transition-colors hover:bg-hover"
        >
          {session ? <StatusMark state={stateOf(session)} size="sm" /> : <Icon name="plus" size={12} className="shrink-0 text-ink-3" />}
          <span className="min-w-0 flex-1 truncate text-xs font-medium text-ink">{title}</span>
          {hostLabel && (
            <span className="hidden max-w-[36%] shrink-0 truncate text-xs text-ink-3 @[320px]:inline">{hostLabel}</span>
          )}
          <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
        </button>

        <div className="flex shrink-0 items-center gap-0.5">
          <div className="hidden items-center gap-0.5 @[380px]:flex">
            {canSplitMore && (
              <>
                <IconButton
                  icon="sidebar"
                  size={24}
                  iconSize={13}
                  label={t("split-stage.split_horizontal")}
                  onClick={() => splitStagePane(pane.id, "horizontal")}
                />
                <IconButton
                  icon="layers"
                  size={24}
                  iconSize={13}
                  label={t("split-stage.split_vertical")}
                  onClick={() => splitStagePane(pane.id, "vertical")}
                />
              </>
            )}
            {nextPaneId && (
              <IconButton
                icon="arrowLeftRight"
                size={24}
                iconSize={13}
                label={t("split-stage.swap_pane")}
                onClick={() => swapSplitPanes(pane.id, nextPaneId)}
              />
            )}
          </div>
          {pane.target && (
            <SwarmBoardSlot
              mid={pane.target.mid}
              sid={pane.target.sid}
              assistant={session?.assistant}
              manager={session?.manager}
              session={session}
              working={session ? stateOf(session) === "working" : false}
              variant="header"
              dense
            />
          )}
          <IconButton
            icon={maximized ? "collapse" : "expand"}
            size={24}
            iconSize={13}
            label={t(maximized ? "split-stage.restore_pane" : "split-stage.maximize_pane")}
            onClick={() => toggleMaximizeSplitPane(pane.id)}
          />
          {pane.target && (
            <span className="hidden @[230px]:inline-flex">
              <IconButton
                icon="external"
                size={24}
                iconSize={13}
                label={t("split-stage.open_full_page")}
                onClick={() => pane.target && openFullSession(pane.target, session)}
              />
            </span>
          )}
          <IconButton
            icon="x"
            size={24}
            iconSize={13}
            label={t(totalPanes > 1 ? "split-stage.close_pane" : "split-stage.clear_pane")}
            onClick={panelClose}
          />
        </div>

        {pickerOpen && (
          <SessionPickerPopover
            sessions={sessions}
            machines={machines}
            current={pane.target}
            preferTab={preferTab}
            onPick={(target) => assignSplitPane(pane.id, target)}
            onClose={() => setPickerOpen(false)}
          />
        )}
      </div>

      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
        {pane.target ? (
          <ComposerSurfaceContext.Provider value="split">
            <ChatView
              key={`${pane.target.mid}/${pane.target.sid}`}
              mid={pane.target.mid}
              sid={pane.target.sid}
              assistant={session?.assistant}
              assistantManager={session?.manager}
              embedded
              swarmInHeader
            />
          </ComposerSurfaceContext.Provider>
        ) : (
          <div className="flex min-h-0 min-w-0 flex-1 flex-col items-center justify-center gap-3 overflow-y-auto overflow-x-hidden p-4">
            <div className="flex items-center gap-1.5 text-xs text-ink-3">
              <Icon name="plus" size={14} />
              <span>{t("split-stage.empty_pane_title")}</span>
            </div>
            <div className="grid w-full max-w-sm min-w-0 grid-cols-[minmax(0,1fr)] gap-1">
              {sessions.filter((s) => !s.assistant).slice(0, 6).map((s) => (
                <button
                  key={`${s.machine_id}/${s.session_id}`}
                  type="button"
                  onClick={() => {
                    recordSmartSessionFocus(s.machine_id, s.session_id);
                    assignSplitPane(pane.id, { mid: s.machine_id, sid: s.session_id });
                  }}
                  className="flex w-full min-w-0 items-center gap-2 overflow-hidden rounded-control border border-line bg-inset px-2.5 py-1.5 text-left transition-colors hover:bg-hover"
                >
                  <StatusMark state={stateOf(s)} size="sm" />
                  <span className="min-w-0 flex-1 truncate text-xs font-medium text-ink">{sessionTitle(s, preferTab)}</span>
                  {s.updated_at && <span className="shrink-0 text-xs text-ink-3">{ago(s.updated_at)}</span>}
                </button>
              ))}
            </div>
          </div>
        )}
      </div>

      {dropRegion && (
        <div
          aria-hidden="true"
          data-split-drop-overlay={dropRegion}
          className={cx(
            "pointer-events-none absolute z-30 flex items-center justify-center rounded-card border-2 border-accent-ink bg-ai-tint backdrop-blur-[1px] transition-all duration-100",
            dropOverlayClasses(dropRegion),
          )}
        >
          <span className="rounded-control border border-line bg-surface px-2.5 py-1 text-xs font-medium text-ink shadow-card">
            {dropRegionLabel(dropRegion, isPaneMove)}
          </span>
        </div>
      )}
    </div>
  );
});

interface SplitNodeViewProps {
  node: SplitStageNode;
  allPanes: readonly SplitPaneNode[];
  sessions: readonly Session[];
  machines: readonly Machine[];
  sessionIndex: ReadonlyMap<string, Session>;
  preferTab: boolean;
  totalPanes: number;
  focusedPaneId: string | null;
  maximizedPaneId: string | null;
}

const SplitNodeView = memo(function SplitNodeView(props: SplitNodeViewProps) {
  const { node, allPanes, sessions, machines, sessionIndex, preferTab, totalPanes, focusedPaneId, maximizedPaneId } = props;
  const containerRef = useRef<HTMLDivElement>(null);
  const [previewSizes, setPreviewSizes] = useState<number[] | null>(null);

  if (node.kind === "pane") {
    return (
      <SplitPaneCard
        pane={node}
        allPanes={allPanes}
        sessions={sessions}
        machines={machines}
        sessionIndex={sessionIndex}
        preferTab={preferTab}
        totalPanes={totalPanes}
        focused={focusedPaneId === node.id}
        maximized={maximizedPaneId === node.id}
      />
    );
  }

  return (
    <SplitBranchView
      branch={node}
      containerRef={containerRef}
      previewSizes={previewSizes}
      setPreviewSizes={setPreviewSizes}
      allPanes={allPanes}
      sessions={sessions}
      machines={machines}
      sessionIndex={sessionIndex}
      preferTab={preferTab}
      totalPanes={totalPanes}
      focusedPaneId={focusedPaneId}
      maximizedPaneId={maximizedPaneId}
    />
  );
});

function SplitBranchView({
  branch,
  containerRef,
  previewSizes,
  setPreviewSizes,
  allPanes,
  sessions,
  machines,
  sessionIndex,
  preferTab,
  totalPanes,
  focusedPaneId,
  maximizedPaneId,
}: {
  branch: SplitContainerNode;
  containerRef: React.RefObject<HTMLDivElement | null>;
  previewSizes: number[] | null;
  setPreviewSizes: React.Dispatch<React.SetStateAction<number[] | null>>;
  allPanes: readonly SplitPaneNode[];
  sessions: readonly Session[];
  machines: readonly Machine[];
  sessionIndex: ReadonlyMap<string, Session>;
  preferTab: boolean;
  totalPanes: number;
  focusedPaneId: string | null;
  maximizedPaneId: string | null;
}) {
  const activeSizes =
    previewSizes && previewSizes.length === branch.children.length
      ? previewSizes
      : normalizeSizes(branch.sizes, branch.children.length);
  const horizontal = branch.direction === "horizontal";
  const [draggingIdx, setDraggingIdx] = useState<number | null>(null);
  const cleanupDragRef = useRef<(() => void) | null>(null);

  useEffect(() => {
    return () => {
      cleanupDragRef.current?.();
      cleanupDragRef.current = null;
    };
  }, [branch.id, branch.children.length]);

  const startResize = useCallback(
    (index: number, e: ReactPointerEvent<HTMLDivElement>) => {
      if (e.button !== 0) return;
      const box = containerRef.current?.getBoundingClientRect();
      if (!box) return;
      const totalPx = horizontal ? box.width : box.height;
      if (totalPx <= 0) return;

      cleanupDragRef.current?.();
      e.preventDefault();
      const pointerId = e.pointerId;
      const target = e.currentTarget;
      target.setPointerCapture?.(pointerId);
      setDraggingIdx(index);
      const startCoord = horizontal ? e.clientX : e.clientY;
      const base = normalizeSizes(branch.sizes, branch.children.length);
      const pairSum = (base[index] ?? 0.5) + (base[index + 1] ?? 0.5);
      const minShare = Math.min(MIN_PANE_RATIO, pairSum * 0.45);
      let latest = base;

      const onMove = (ev: PointerEvent) => {
        if (ev.pointerId !== pointerId) return;
        const delta = ((horizontal ? ev.clientX : ev.clientY) - startCoord) / totalPx;
        const left = Math.max(minShare, Math.min(pairSum - minShare, (base[index] ?? 0.5) + delta));
        const right = pairSum - left;
        const candidate = [...base];
        candidate[index] = left;
        candidate[index + 1] = right;
        latest = normalizeSizes(candidate, branch.children.length);
        setPreviewSizes(latest);
      };

      const teardown = () => {
        window.removeEventListener("pointermove", onMove);
        window.removeEventListener("pointerup", onEnd);
        window.removeEventListener("pointercancel", onCancel);
        target.removeEventListener("lostpointercapture", onLost);
        cleanupDragRef.current = null;
        setDraggingIdx(null);
      };

      let finished = false;
      const commitDrag = () => {
        if (finished) return;
        finished = true;
        teardown();
        setPreviewSizes(null);
        setSplitBranchSizes(branch.id, latest);
      };

      const cancelDrag = () => {
        if (finished) return;
        finished = true;
        teardown();
        setPreviewSizes(null);
      };

      const onEnd = (ev: PointerEvent) => {
        if (ev.pointerId !== pointerId) return;
        commitDrag();
      };

      const onCancel = (ev: PointerEvent) => {
        if (ev.pointerId !== pointerId) return;
        cancelDrag();
      };

      const onLost = () => {
        cancelDrag();
      };

      cleanupDragRef.current = () => {
        cancelDrag();
      };

      window.addEventListener("pointermove", onMove);
      window.addEventListener("pointerup", onEnd);
      window.addEventListener("pointercancel", onCancel);
      target.addEventListener("lostpointercapture", onLost);
    },
    [branch.children.length, branch.id, branch.sizes, containerRef, horizontal, setPreviewSizes],
  );

  const nudgeResize = useCallback(
    (index: number, e: KeyboardEvent<HTMLDivElement>) => {
      const step = 0.04;
      const decKey = horizontal ? "ArrowLeft" : "ArrowUp";
      const incKey = horizontal ? "ArrowRight" : "ArrowDown";
      if (e.key !== decKey && e.key !== incKey) return;
      e.preventDefault();
      const base = normalizeSizes(branch.sizes, branch.children.length);
      const pairSum = (base[index] ?? 0.5) + (base[index + 1] ?? 0.5);
      const minShare = Math.min(MIN_PANE_RATIO, pairSum * 0.45);
      const delta = e.key === incKey ? step : -step;
      const left = Math.max(minShare, Math.min(pairSum - minShare, (base[index] ?? 0.5) + delta));
      const next = [...base];
      next[index] = left;
      next[index + 1] = pairSum - left;
      setSplitBranchSizes(branch.id, normalizeSizes(next, branch.children.length));
    },
    [branch.children.length, branch.id, branch.sizes, horizontal],
  );

  return (
    <div
      ref={containerRef}
      className={cx("flex min-h-0 min-w-0 flex-1", horizontal ? "flex-row" : "flex-col")}
    >
      {branch.children.map((child, idx) => (
        <div key={child.id} className="contents">
          <div
            style={{ flexGrow: activeSizes[idx], flexBasis: 0 }}
            className="flex min-h-0 min-w-0 flex-col"
          >
            <SplitNodeView
              node={child}
              allPanes={allPanes}
              sessions={sessions}
              machines={machines}
              sessionIndex={sessionIndex}
              preferTab={preferTab}
              totalPanes={totalPanes}
              focusedPaneId={focusedPaneId}
              maximizedPaneId={maximizedPaneId}
            />
          </div>
          {idx < branch.children.length - 1 && (
            <div
              role="separator"
              tabIndex={0}
              data-split-divider={`${branch.id}:${idx}`}
              aria-orientation={horizontal ? "vertical" : "horizontal"}
              aria-label={t("split-stage.resize_handle")}
              aria-valuemin={Math.round(MIN_PANE_RATIO * 100)}
              aria-valuemax={Math.round((1 - MIN_PANE_RATIO) * 100)}
              aria-valuenow={Math.round((activeSizes[idx] ?? 0.5) * 100)}
              onPointerDown={(e) => startResize(idx, e)}
              onDoubleClick={() => equalizeSplitBranch(branch.id)}
              onKeyDown={(e) => nudgeResize(idx, e)}
              className={cx(
                "group relative flex shrink-0 select-none items-center justify-center transition-colors hover:bg-hover",
                horizontal ? "w-2.5 cursor-col-resize" : "h-2.5 cursor-row-resize",
                draggingIdx === idx && "bg-hover",
              )}
            >
              <div
                className={cx(
                  "rounded-full transition-all",
                  draggingIdx === idx ? "bg-accent-ink" : "bg-line group-hover:bg-accent-ink",
                  horizontal ? (draggingIdx === idx ? "h-12 w-1" : "h-8 w-0.5") : (draggingIdx === idx ? "h-1 w-12" : "h-0.5 w-8"),
                )}
              />
              {draggingIdx === idx && (
                <span
                  aria-hidden="true"
                  className="pointer-events-none absolute z-50 rounded-full border border-line bg-surface px-2 py-0.5 text-xs font-medium whitespace-nowrap text-ink shadow-card tabular-nums"
                >
                  {Math.round((activeSizes[idx] ?? 0.5) * 100)}% / {Math.round((activeSizes[idx + 1] ?? 0.5) * 100)}%
                </span>
              )}
            </div>
          )}
        </div>
      ))}
      {draggingIdx !== null && (
        <div
          aria-hidden="true"
          className={cx("fixed inset-0 z-40 select-none", horizontal ? "cursor-col-resize" : "cursor-row-resize")}
        />
      )}
    </div>
  );
}

export function SplitStage({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  const stage = useSplitStageState();
  const rawSessions = useAgentSessions();
  const assistant = useStore((s) => s.assistant);
  const personaMachine = assistant?.machine_id;
  const liveChats = useStore((s) => (personaMachine ? s.sessions[personaMachine] ?? NO_SESSIONS : NO_SESSIONS));
  const manager = useShownManager();
  const machines = useStore((s) => s.machines);
  const pins = useStore((s) => s.pins);
  const mutes = useStore((s) => s.mutes);
  const preferTab = useHerdrTabName();
  const narrow = useMedia(NARROW);
  const handleToggleSidebar = useCallback(() => {
    if (narrow) onToggleSidebar();
    else toggleSidebarColumn();
  }, [narrow, onToggleSidebar]);

  const sortedSessions = useMemo(() => {
    return [...rawSessions].sort(smartAgentOrder({ pins, mutes }));
  }, [mutes, pins, rawSessions]);
  const pickerSessions = useMemo(() => {
    const chats = sidebarConversations(assistant?.conversations ?? NO_SESSIONS, liveChats, manager)
      .filter((s) => !isBackgroundSupervisor(assistant, s.session_id));
    return [...sortedSessions, ...newestFirst(chats)];
  }, [assistant, liveChats, manager, sortedSessions]);

  const sessionIndex = useMemo(() => {
    const map = new Map<string, Session>();
    for (const s of pickerSessions) {
      map.set(`${s.machine_id}\u0000${s.session_id}`, s);
    }
    return map;
  }, [pickerSessions]);

  const allPanes = useMemo(() => collectPanes(stage.layout), [stage.layout]);
  const totalPanes = countPanes(stage.layout);
  const maximizedPane = stage.maximizedPaneId
    ? allPanes.find((p) => p.id === stage.maximizedPaneId) ?? null
    : null;

  // On first open: auto-seed empty panes only when no session is assigned yet.
  // Never clear an assigned target solely because it is absent from a paged sidebar snapshot
  // (for example, a historical session opened from AI Search).
  const seededRef = useRef(false);
  useEffect(() => {
    if (seededRef.current) return;
    if (sortedSessions.length === 0) return;
    seededRef.current = true;
    const anyAssigned = allPanes.some((p) => p.target !== null);
    if (!anyAssigned) {
      autoFillSplitPanes(sortedSessions, false);
    }
  }, [allPanes, sortedSessions]);

  const moreMenu = useMenu(); // ⋯ below sm: the layouts, Equalize and Smart fill

  const handleExit = useCallback(() => {
    const active = allPanes.find((p) => p.id === stage.focusedPaneId)?.target ?? allPanes.find((p) => p.target)?.target;
    if (active) {
      openFullSession(active, sessionIndex.get(`${active.mid}\u0000${active.sid}`));
    } else {
      navigate({ name: "home" });
    }
  }, [allPanes, sessionIndex, stage.focusedPaneId]);

  return (
    <div data-split-stage className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden bg-canvas">
      <header className="flex h-14 shrink-0 items-center justify-between gap-1.5 border-b border-line bg-surface px-3 sm:px-4">
        <div className="flex min-w-0 items-center gap-1.5">
          <button
            type="button"
            data-split-sidebar-toggle
            aria-label={t("split-stage.sidebar")}
            title={t("split-stage.sidebar")}
            onClick={handleToggleSidebar}
            className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon name="sidebar" size={15} />
          </button>
          <h1 className="truncate text-sm font-semibold text-ink">{t("split-stage.title")}</h1>
          <span className="shrink-0 rounded-full border border-line bg-inset px-1.5 py-0.5 text-xs font-medium text-ink-3 tabular-nums">
            {t("split-stage.pane_count", { count: totalPanes, max: MAX_SPLIT_PANES })}
          </span>
        </div>

        {/* Below sm the layouts, Equalize and Smart fill go into ⋯; the way back (Exit split) always stays in sight. */}
        <div className="hidden shrink-0 items-center gap-0.5 rounded-control border border-line bg-inset p-0.5 sm:flex">
          {PRESETS.map((preset) => {
            const active = stage.activePreset === preset.id;
            return (
              <button
                key={preset.id}
                type="button"
                aria-pressed={active}
                data-split-preset={preset.id}
                onClick={() => applySplitPreset(preset.id, sortedSessions)}
                className={cx(
                  "rounded-control px-1.5 py-1 text-xs whitespace-nowrap transition-colors",
                  active ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-3 hover:text-ink",
                )}
              >
                {t(preset.key)}
              </button>
            );
          })}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          {totalPanes < MAX_SPLIT_PANES && (
            <IconButton
              icon="plus"
              size={26}
              iconSize={13}
              label={t("split-stage.add_pane")}
              onClick={() => addSplitPane()}
            />
          )}
          <div className="hidden items-center gap-1 sm:flex">
            {totalPanes > 1 && (
              <Button
                size="sm"
                tone="quiet"
                onClick={() => equalizeAllSplitBranches()}
                data-split-equalize
              >
                {t("split-stage.equalize")}
              </Button>
            )}
            <Button
              size="sm"
              tone="quiet"
              onClick={() => autoFillSplitPanes(sortedSessions, true)}
              data-split-autofill
            >
              {t("split-stage.auto_fill")}
            </Button>
          </div>
          <span className="sm:hidden">
            <IconButton icon="more" size={26} iconSize={13} label={t("split-stage.more_actions")} onClick={moreMenu.open} active={Boolean(moreMenu.anchor)} />
          </span>
          {moreMenu.anchor && (
            <Menu
              anchor={moreMenu.anchor}
              onClose={moreMenu.close}
              align="right"
              items={[
                ...PRESETS.map((preset) => ({
                  key: `preset-${preset.id}`,
                  label: t(preset.key),
                  radio: true,
                  checked: stage.activePreset === preset.id,
                  onSelect: () => applySplitPreset(preset.id, sortedSessions),
                })),
                ...(totalPanes > 1
                  ? [{ key: "equalize", label: t("split-stage.equalize"), divider: true, onSelect: () => equalizeAllSplitBranches() }]
                  : []),
                { key: "autofill", label: t("split-stage.auto_fill"), divider: totalPanes <= 1, onSelect: () => autoFillSplitPanes(sortedSessions, true) },
              ]}
            />
          )}
          <Button size="sm" tone="quiet" onClick={handleExit} data-split-exit>
            {t("split-stage.exit")}
          </Button>
        </div>
      </header>

      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden p-1.5">
        {maximizedPane ? (
          <SplitPaneCard
            pane={maximizedPane}
            allPanes={allPanes}
            sessions={pickerSessions}
            machines={machines}
            sessionIndex={sessionIndex}
            preferTab={preferTab}
            totalPanes={totalPanes}
            focused
            maximized
          />
        ) : (
          <SplitNodeView
            node={stage.layout}
            allPanes={allPanes}
            sessions={pickerSessions}
            machines={machines}
            sessionIndex={sessionIndex}
            preferTab={preferTab}
            totalPanes={totalPanes}
            focusedPaneId={stage.focusedPaneId}
            maximizedPaneId={stage.maximizedPaneId}
          />
        )}
      </div>
    </div>
  );
}
