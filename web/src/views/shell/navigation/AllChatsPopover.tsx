// Every Persona chat in a panel beside the sidebar (Persona chats › All Persona chats): search them, pick one and go,
// while the chat on the main screen and the sidebar stay as they are. The full page (tags, archiving, many at once) is
// the link at the panel's foot, and a ⌘ / Ctrl click on the sidebar row still opens it. Loaded on the first open.
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import { useCloseOnBack } from "../../../lib/back-close";
import { autoOrigin, matchesOrigin, PRIMARY_ORIGIN_FILTERS, primaryOriginLabel, type OriginFilter, type TaskChatFallback } from "../../../lib/conversation-origins";
import { useTaskChatFallback } from "../../../lib/task-chat-origins";
import { conversationPinsOrthogonal, resolveSidebarPinnedConversations } from "../../../lib/assistant-conversation-pins";
import { conversationTitle, groupByDay } from "../../../lib/conversations";
import { sidebarLeaders } from "../../sidebar-persona-order";
import { activityOf, shortTime } from "../../../lib/format";
import { executionMachineId, isSwitchedMachine, machineWithHub } from "../../../lib/mesh";
import { href, mainChatHref, navigate, type Route } from "../../../lib/router";
import { composing } from "../../../lib/send-history";
import { useStore } from "../../../lib/store";
import type { Session } from "../../../lib/types";
import { cx, IconButton, useExit } from "../../../ui/atoms";
import { OriginMark } from "../../../ui/ChannelMark";
import { Icon } from "../../../ui/icons";
import { Chip } from "../../inbox/InboxParts";
import { conversationMachineProps, renderConversationRowDecorations, useConversationRowDisplay } from "./ConversationRowDecorations";
import { useEscapeClose } from "../../../ui/overlay";
import { SEARCH_FOCUS } from "../../../ui/SearchField";
import { StatusMark } from "../../../ui/StatusMark";
import { usePopoverPointerLeave } from "../../assistant/usePopoverPointerLeave";
import { currentMacTitlebarInset } from "../../../lib/mac-chrome";

const WIDTH = 340;
const GAP = 6;
const NO_CHATS: Session[] = [];
/** It grows out from beside the row it opens from, as a menu grows from its button (pop-in, styles.css), on a curve
 *  that does not overshoot; it goes back the same way, a little quicker. */
const ENTER = "pop-in 180ms var(--ease-out-strong) both";
const OUT_MS = 140;
const OUT: Keyframe[] = [{ opacity: 1, transform: "none" }, { opacity: 0, transform: "translateY(-2px) scale(0.96)" }];

export function AllChatsPopover({ open, onClose, anchor, main, chats, background, taskChats, activeKey, routeOf, originFilters = false, closeOnPointerLeave = false, openedByKeyboard = false, initialPointerOutside = false }: {
  open: boolean;
  onClose: () => void;
  /** The sidebar row it opens from: the panel sits right of the sidebar, level with it. */
  anchor: HTMLElement | null;
  /** The main chat, listed once above the others as the full page does: the count beside View all chats includes it. */
  main?: Session;
  /** Every other chat. */
  chats: Session[];
  background?: string;
  /** Older-hub scheduled-task fallback when `Session.origin` is absent (#25038). */
  taskChats?: TaskChatFallback;
  /** The sidebar's open row (`j:<session id>` for a chat), drawn lit. */
  activeKey: string;
  routeOf: (s: Session) => Route;
  originFilters?: boolean;
  /** Auto-close after a short debounce once a mouse pointer leaves both anchor and panel. */
  closeOnPointerLeave?: boolean;
  /** True when opened from keyboard or non-mouse input so an outside resting cursor does not dismiss it. */
  openedByKeyboard?: boolean;
  /** True when a mouse pointer already left the anchor before this lazy popover finished mounting. */
  initialPointerOutside?: boolean;
}) {
  const panel = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const machines = useStore((st) => st.machines);
  const assistant = useStore((st) => st.assistant);
  const assistantMachine = assistant?.machine_id;
  const effectiveBackground = background ?? assistant?.background_supervisor;
  const fallbackTaskChats = useTaskChatFallback(open && !taskChats ? chats : NO_CHATS, assistant?.main, effectiveBackground);
  const resolvedTaskChats = taskChats ?? fallbackTaskChats;
  const [query, setQuery] = useState("");
  const [composingSearch, setComposingSearch] = useState(false);
  const [filter, setFilter] = useState<OriginFilter>("all");
  const [directionsOnly, setDirectionsOnly] = useState(false);
  const [at, setAt] = useState(0);
  const [place, setPlace] = useState<{ left: number; top: number; maxHeight: number; origin: string } | null>(null);
  const orthogonal = conversationPinsOrthogonal(assistant);
  const rowDisplay = useConversationRowDisplay();
  const leaderIds = useMemo(() => sidebarLeaders(assistant), [assistant]);
  const leaderSet = useMemo(() => new Set(leaderIds), [leaderIds]);
  const hasDirections = useMemo(() => chats.some((s) => leaderSet.has(s.session_id)), [chats, leaderSet]);
  useCloseOnBack(open, onClose);
  // closed, it stays on screen while it goes back toward its row (useExit), then leaves the page
  const { mounted, leaving } = useExit(open, OUT_MS, () => [panel.current?.animate(OUT, { duration: OUT_MS, easing: "cubic-bezier(0.4, 0, 1, 1)", fill: "forwards" })]);
  // Escape through the shared stack, so the topmost overlay closes first; the row that opened it gets the focus back
  const opener = useRef<HTMLElement | null>(null);
  if (anchor) opener.current = anchor;
  useEscapeClose(open, () => {
    onClose();
    opener.current?.focus({ preventScroll: true });
  });

  // Filter first, then separate Pinned (and legacy Directions) ahead of date groups.
  const groups = useMemo(() => {
    const q = query.trim().toLowerCase();
    const matches = (s: Session, title: string) => (!originFilters || matchesOrigin(s, filter, effectiveBackground, resolvedTaskChats))
      && (!orthogonal || !directionsOnly || leaderSet.has(s.session_id))
      && (!q || `${title}\n${s.last_text ?? ""}`.toLowerCase().includes(q));
    const shown = chats.filter((s) => matches(s, conversationTitle(s)));
    const mainShown = main && matches(main, t("sidebar.main_chat")) ? [main] : [];
    const byId = new Map(shown.map((s) => [s.session_id, s]));
    const directions = orthogonal
      ? []
      : leaderIds.flatMap((id) => {
          const chat = byId.get(id);
          if (!chat) return [];
          byId.delete(id);
          return [chat];
        });
    const pinned = resolveSidebarPinnedConversations({
      pins: assistant?.pinned_conversations,
      main: assistant?.main,
      backgroundSupervisor: assistant?.background_supervisor,
      leaders: leaderIds,
      conversations: [...byId.values()],
      orthogonal,
    });
    for (const chat of pinned) byId.delete(chat.session_id);
    const days = groupByDay([...byId.values()], new Date());
    const out: { title: string; items: Session[]; untitled?: boolean }[] = [{ title: t("sidebar.main_chat"), items: mainShown, untitled: true }];
    if (directions.length) out.push({ title: t("sidebar.directions"), items: directions });
    if (pinned.length) out.push({ title: t("sidebar.pinned_section"), items: pinned });
    out.push(...days);
    return out.filter((g) => g.items.length > 0);
  }, [main, chats, query, originFilters, filter, effectiveBackground, resolvedTaskChats, assistant, orthogonal, directionsOnly, leaderIds, leaderSet]);
  const flat = useMemo(() => groups.flatMap((g) => g.items), [groups]);

  useLayoutEffect(() => {
    if (!open || !anchor) return;
    const side = anchor.closest("[data-sidebar-root]")?.getBoundingClientRect() ?? anchor.getBoundingClientRect();
    const row = anchor.getBoundingClientRect();
    // its top stays below the macOS titlebar strip, where clicks would drag the window
    const lo = currentMacTitlebarInset() + 8;
    const tall = Math.min(560, innerHeight - lo - 8);
    const top = Math.max(lo, Math.min(row.top - 48, innerHeight - tall - 8));
    // its left edge, level with the row's middle: where it grows from and goes back to
    const origin = `0 ${Math.round(row.top + row.height / 2 - top)}px`;
    setPlace({ left: Math.min(side.right + GAP, innerWidth - WIDTH - 8), top, maxHeight: innerHeight - top - 8, origin });
    setQuery("");
    setComposingSearch(false);
    setDirectionsOnly(false);
    setAt(0);
  }, [open, anchor]);
  // the search field takes the keys once the panel is there: on its first open it is drawn only after `place` is set
  useLayoutEffect(() => {
    if (open && place) input.current?.focus({ preventScroll: true });
  }, [open, place]);

  usePopoverPointerLeave({
    enabled: closeOnPointerLeave,
    open,
    anchor,
    panelRef: panel,
    panelReady: mounted && Boolean(place),
    keepOpen: query.trim().length > 0 || composingSearch,
    onClose,
    openedByKeyboard,
    initialPointerOutside,
  });

  useEffect(() => {
    if (!open) return;
    const away = (e: PointerEvent) => {
      const el = e.target as Node;
      if (!panel.current?.contains(el) && !anchor?.contains(el)) onClose();
    };
    document.addEventListener("pointerdown", away, true);
    return () => document.removeEventListener("pointerdown", away, true);
  }, [open, anchor, onClose]);

  if (!mounted || !place) return null;
  const isMain = (s: Session) => s === main;
  const go = (s: Session) => {
    navigate(isMain(s) ? { name: "persona" } : routeOf(s));
    onClose();
  };
  const onKey = (e: React.KeyboardEvent) => {
    if (composing(e.nativeEvent) || (e.target as HTMLElement).closest("button")) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setAt((i) => Math.max(0, Math.min(flat.length - 1, i + (e.key === "ArrowDown" ? 1 : -1))));
    } else if (e.key === "Enter" && flat[at]) {
      e.preventDefault();
      go(flat[at]);
    }
  };
  let index = -1;
  const history: Route = { name: "history", origin: originFilters && filter !== "all" ? filter : undefined };
  return createPortal(
    <div
      ref={panel}
      role="dialog"
      aria-label={t("sidebar.all_chats")}
      onKeyDown={onKey}
      data-all-chats
      className="fixed z-50 flex flex-col rounded-card bg-surface shadow-overlay"
      inert={leaving || undefined}
      style={{
        left: place.left, top: place.top, width: WIDTH, maxHeight: place.maxHeight, transformOrigin: place.origin,
        // the enter plays once per open (reduced motion: the global 1 ms rule); leaving, the exit holds its last frame
        animation: leaving ? undefined : ENTER,
      }}
    >
      {/* the field's 6 px corner: the card's 14 px less the 8 px padding (concentric) */}
      <div className="p-2 pb-1">
        <label className={cx("flex h-8 items-center gap-2 rounded-chip bg-field px-2.5 text-ink-3 pointer-coarse:h-11", SEARCH_FOCUS)}>
          <Icon name="search" size={13} stroke={2} />
          <input
            ref={input}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setAt(0);
            }}
            onCompositionStart={() => setComposingSearch(true)}
            onCompositionEnd={() => setComposingSearch(false)}
            aria-label={t("assistant-history.search_label")}
            placeholder={t("assistant-history.search_placeholder")}
            className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
          />
          {query && (
            <IconButton
              icon="x"
              label={t("assistant-history.clear_search")}
              size={20}
              iconSize={11}
              className="pointer-coarse:min-h-11 pointer-coarse:min-w-11"
              onClick={() => {
                setQuery("");
                setAt(0);
                input.current?.focus({ preventScroll: true });
              }}
            />
          )}
        </label>
      </div>
      {(originFilters || (orthogonal && hasDirections)) && (
        <div role="group" aria-label={t("assistant-conversations.origin_filter")} className="flex flex-wrap gap-1.5 px-2 pb-1">
          {originFilters && PRIMARY_ORIGIN_FILTERS.map((f) => <Chip key={f} on={f === filter} onClick={() => { setFilter(f); setAt(0); }}>{primaryOriginLabel(f)}</Chip>)}
          {orthogonal && hasDirections && (
            <Chip
              on={directionsOnly}
              onClick={() => { setDirectionsOnly((v) => !v); setAt(0); }}
            >
              <span data-all-chats-directions-filter="" className="inline-flex items-center gap-1">
                <Icon name="target" size={11} stroke={2} />
                {t("assistant-history.directions_only")}
              </span>
            </Chip>
          )}
        </div>
      )}
      <div role="listbox" aria-label={t("sidebar.all_chats")} className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-1.5 pb-1.5">
        {groups.map((g) => (
          <div key={g.title} role="group" aria-label={g.title}>
            {!g.untitled && <div className="px-2 pt-2 pb-1 text-label font-semibold text-ink-3">{g.title}</div>}
            {g.items.map((s) => {
              index++;
              const i = index;
              const current = activeKey === (isMain(s) ? "persona" : `j:${s.session_id}`);
              // the same marks the sidebar row beside it carries (#25035): its state, and what opened it. The row stays
              // one line, so a scheduled task's clock mark and the time say what the phone's second line says.
              const st = activityOf(s);
              const origin = isMain(s) ? undefined : autoOrigin(s, effectiveBackground, resolvedTaskChats);
              const computer = isSwitchedMachine(s, assistantMachine) ? machineWithHub(executionMachineId(s), machines) : undefined;
              return (
                <a
                  key={s.session_id}
                  role="option"
                  aria-selected={i === at}
                  aria-current={current ? "page" : undefined}
                  href={isMain(s) ? mainChatHref() : href(routeOf(s))}
                  onClick={(e) => {
                    if (e.metaKey || e.ctrlKey || e.shiftKey) return;
                    e.preventDefault();
                    go(s);
                  }}
                  onMouseMove={() => setAt(i)}
                  className={cx("flex h-8 items-center gap-2 rounded-[7px] px-2 text-meta", current ? "bg-hover-2 font-medium text-ink" : i === at ? "bg-hover text-ink" : "text-ink")}
                >
                  {/* the state in the sidebar row's place, read down the left edge: working, unread or needing you draws
                      its mark, everything else the grey dot, so every title starts in the same column */}
                  <span className="flex size-3.5 shrink-0 items-center justify-center">
                    <StatusMark state={st === "working" || st === "unread" || st === "needs_you" ? st : "idle"} />
                  </span>
                  <span className={cx("min-w-0 flex-1 truncate", st === "needs_you" || st === "unread" ? "font-medium" : undefined)}>{isMain(s) ? t("sidebar.main_chat") : conversationTitle(s)}</span>
                  {renderConversationRowDecorations({ rowDisplay, isDirection: orthogonal && leaderSet.has(s.session_id) })}
                  {origin && <OriginMark origin={origin} size={16} session={s} />}
                  {computer !== undefined && <span {...conversationMachineProps(s, computer)}>{computer}</span>}
                  <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{shortTime(s.updated_at)}</span>
                </a>
              );
            })}
          </div>
        ))}
        {flat.length === 0 && <p role="status" className="px-2 py-6 text-center text-meta text-ink-3">{t("sidebar.no_match")}</p>}
      </div>
      <a
        href={href(history)}
        onClick={(e) => {
          if (e.metaKey || e.ctrlKey) return;
          e.preventDefault();
          navigate(history);
          onClose();
        }}
        className="flex h-10 shrink-0 items-center gap-2 border-t border-line px-3.5 text-meta text-ink-2 hover:text-ink"
      >
        <Icon name="list" size={13} stroke={2} />
        <span className="min-w-0 flex-1 truncate">{t("sidebar.all_chats")}</span>
        <Icon name="chevronRight" size={12} stroke={2.2} />
      </a>
    </div>,
    document.body,
  );
}
