import { useRpgRoleIcons } from "../../../ui/RpgRoleIcon";
// The sidebar's rows: Persona's main conversation, the pinned heading, a page's row, an agent's row and the personal
// agents. Imports only SidebarParts among the sidebar's files.
import { lazy, Suspense, createContext, memo, useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ComponentPropsWithRef, type ReactNode } from "react";
import { formatList, t } from "../../../i18n";
import { agentRoute, agentRowOpen, noRoute, readySources, setPersonalAgentsFilteredIds, setPersonalAgentsQuery, takeDraftAlong } from "../../../lib/agent-bot";
import { awaitsReply, justFinished, sessionSource, sourceName } from "../../../lib/agent-groups";
import { arrangeSessions, botWaits, isDefaultView, refreshAgentSessions, removeSection, togglePin, totalUnread, updateAgentPrefs, useAgentList, useAgentPrefs, type AgentSession } from "../../../lib/agents";
import { composing } from "../../../lib/send-history";
import { stateCount, stateName } from "../../../lib/state-labels";
import { useAgentRowStyle } from "../../../lib/agents-display";
import { useAgentNaming } from "../../../lib/agent-naming";
import { activityOf, backgroundWorking, baseName, externalLink, sessionCanRename, sessionDisplayTab, sessionHasRenameTitle, sessionTitle, sessionTitleDetail, stateOf, tabLabel, viewOf } from "../../../lib/format";
import { useHerdrTabName } from "../../../lib/agents-display";
import { useSidebarConversationTreeEnabled } from "../../../lib/sidebar-conversation-tree";
import { firstAndCurrent } from "../../../lib/persona-nav";
import { conversationPage } from "../../../lib/conversation-page";
import { executionMachineId, isSwitchedMachine, machineWithHub } from "../../../lib/mesh";
import { pickMainChat } from "../../../lib/handoff";
import { stripBase } from "../../../lib/base";
import { href, mainChatHref, navigate, parse, routePath, type Route } from "../../../lib/router";
import { recordSmartSessionFocus } from "../../../lib/smart-agent-sort";
import { endSplitDrag, startSplitDrag } from "../../../lib/split-drag";
import { endPlacementDrag, isLarkOriginatedConversation, isMovedToAgents, startPlacementDrag } from "../../../lib/conversation-placement";
import { getState, rememberSessionRow, taskSessionLookup, useStore } from "../../../lib/store";
import { withheldRowCards } from "../../../lib/decision-pager";
import { getFeedState } from "../../../lib/feed";
import { isBackgroundSupervisor } from "../../../lib/background-supervisor";
import { conversationTitle } from "../../../lib/conversations";
import { hasFinePointer } from "../../../lib/viewport";
import { countUse } from "../../../lib/ui-placement-activation";
import { prefetchSessionItems } from "../../../lib/early-reads";
import { draftLine, rowLine } from "../../../lib/row-line";
import { usageLimitLabel } from "../../../lib/usage-limit";
import { unreadShown } from "../../../lib/session-unread";
import { useLeftDraft } from "../../../lib/drafts";
import { planInRow, planLabel, planLine } from "../../../lib/plan";
import { answeredSession, answerPending, lastAnsweredAt } from "../../assistant/answered-lookup";
import { PersonaAvatar } from "../../assistant/Persona";
import type { AgentState, Session } from "../../../lib/types";
import { cx, SidebarFoldChevron, useMenu, useNow } from "../../../ui/atoms";
import { SecondLine } from "../../../ui/SecondLine";
import { InfoTip } from "../../../ui/InfoTip";
import { askConfirm } from "../../../ui/confirm";
import { PersonaProgressOrbit, StateTally, StatusMark } from "../../../ui/StatusMark";
import { When } from "../../../ui/When";
import { runningWorkflows, workflowLine, workflowShortLine } from "../../../lib/workflow-reads";
import { waitClockTitle } from "../../../lib/background-wait-detail";
import { ultracodeMarkShown } from "../../../lib/ultracode-reads";
import { Rolling } from "../../../ui/Rolling";
import { BrandMark } from "../../../ui/BrandMark";
import { OriginMark } from "../../../ui/ChannelMark";
import { autoOrigin, type TaskChatFallback } from "../../../lib/conversation-origin-reads";
import { Icon, type IconName } from "../../../ui/icons";
import { UltraMark } from "../../chat/Ultracode";
import { useTitleEditor } from "../../chat/SessionDialogs";
import { contextMenuProps } from "../../../ui/context-menu";
import type { MenuAt } from "../../../ui/menu-model";
import { rowDetail, useAgentDetails } from "../../../lib/context-usage";
import { ContextUsageBar } from "../../../ui/ContextUsageBar";
import { CodingAgentAvatar } from "../../../ui/CodingAgentAvatar";
import { AgentAvatar } from "../../agents/AgentAvatar";
import { useFolded } from "../../../lib/use-folded";
import { ariaKeyshortcuts, formatChord } from "../../../lib/shortcuts";
import { botChatKey, botRowKey, holdSidebarScroll } from "../../../lib/sidebar-api";
import { useSidebarLocateContext } from "../../../lib/sidebar-locate";
import { BotRow, PagedSessionList, personalLines, useAccountGroups, useBotParts, usePagedListChunk } from "../../agents/paged-list";
import { runtimeIdentity } from "../../../lib/runtime-list";
import { heldSeen } from "../../../lib/seen-outbox";
import { isSessionHidden } from "../../../lib/hidden-sessions";
import { heldLaunchWorking, launchForSession } from "../../../lib/launch-handoff";
import { childRollup, sessionRowKey } from "../../../lib/child-sessions";
import { foldedRow, ownRow } from "../../../lib/folded-rows";
import { rowCards } from "../../../lib/supervisor-held";
import { countSides, foldedStateWith, hubSides, unreadSides } from "../../../lib/side-fold";
import { useChildSessions, useHeldSides } from "../../../lib/use-child-sessions";
import { askSide } from "../../../lib/side-panel";
import { askOverviewSubagents } from "../../../lib/subagent-link";
import { backgroundStall } from "../../../lib/background-work";
import { SESSIONS_LIST_FEATURE } from "../../../lib/session-list";
import { personalOrder, personalSessions, useGoingIds } from "../../../lib/agents";
import { botNews } from "../../../lib/bot-shut";
import { BADGE_CLASS, CURRENT_ROW, type GoFn, GroupCount, type RegFn, ROW_TITLE_MIN, type RowMenuFn, Section, useRowMenuSource } from "../../SidebarParts";
import { InGroupFill, NAV_ROW_CLASS, NavRowInner, SIDEBAR_FOOTER_ROW_BASE } from "../../SidebarAtoms";
export { InGroupFill };
import { sidebarRowHover } from "../../SidebarRowHover";
import { useSubtaskPreview } from "./SubtaskBadge";
import { requestDirectWaiting, requestRunningTray } from "../../../lib/direct-waiting";
import { needsYouAutoOpen } from "../../../lib/needs-you-auto-open";
import type { UIColor } from "../../../lib/extension-ui-v6";
import { deliverySummary } from "../../../lib/undelivered";
import { spaceLabel } from "../../../lib/space-name";
import { useAgentSelection } from "../../../lib/agent-selection-context";
import { directionHint, type LeaderCounts } from "../../../lib/direction-names";
import { isPureBackgroundWait, type ConversationSubtaskStatus } from "../../../lib/conversation-subtask-status";
import { conversationMachineProps, renderConversationRowDecorations, renderConversationTodoTag, useConversationRowDisplay } from "./ConversationRowDecorations";
import {
  NAV_CONVERSATION_ROW_DIRECTION_BADGE,
  NAV_CONVERSATION_ROW_MACHINE,
  NAV_CONVERSATION_ROW_ORIGIN,
  NAV_CONVERSATION_ROW_SECONDARY_HINTS,
  NAV_CONVERSATION_ROW_TIMESTAMP,
} from "../../sidebar-placements";

export { SidebarConversationsPlacementContext, useSidebarConversationsPlacement } from "./ConversationRowDecorations";

function UnseenResultMark({ small = false }: { small?: boolean }) {
  const label = t("sidebar.unseen_result");
  return (
    <span data-unseen-result="" role="img" aria-label={label} title={label} className="inline-flex shrink-0 text-[var(--status-unread)]">
      <Icon name="check" size={small ? 11 : 14} stroke={2.4} />
    </span>
  );
}

// The main conversation is an icon at the sidebar's head: the home symbol beside the assistant's name,
// its waiting count a badge on it, its state a mark when nothing waits. The shortcut is in its tooltip, not on the row.
// Its menu (Copy session ID, End…: iOS's long press on the main row) opens on a right click or the menu key.
// Memoized like SessionRow: a push that leaves the main conversation as it was does not render it again.
export const PersonaRow = memo(function PersonaRow({ active, go, main, chord, waiting, badge, background, onMenu: menuOf, row = false, leading, unarchivedCount, allChatsOpen = false, onToggleAllChats, reg }: { active: boolean; go: GoFn; main?: Session; /** The "Open Persona" shortcut as bound now ("": none). */ chord?: string; /** The main conversation's exact direct-user waiting count. */ waiting?: number; /** Sidebar-only count, independent of the aggregate tray opened on click. */ badge?: number; /** The merged tally while the conversation tree is enabled. */ background?: LeaderCounts; /** The conversation rows' menu, opened on `main`: none without it. */ onMenu?: RowMenuFn; /** The pinned row in Persona chats. The drawer uses the compact icon. */ row?: boolean; /** Optional disclosure inside the row highlight container. */ leading?: ReactNode; unarchivedCount?: number; allChatsOpen?: boolean; onToggleAllChats?: (anchor: HTMLElement) => void; reg?: RegFn }) {
  const rpgIcons = useRpgRoleIcons();
  const to: Route = { name: "persona" };
  const st = main ? activityOf(main) : undefined;
  const ownMark = st === "working" || st === "needs_you" || st === "unread" ? st : undefined;
  const directPending = waiting ?? main?.pending_interactions ?? 0;
  const pending = badge ?? background?.needs_you ?? directPending;
  const waits = main && !background?.running && isPureBackgroundWait(main);
  const waitTitle = useStore((store) => (waits && main ? waitClockTitle(main, store.todos) : ""));
  const ownBackgroundWork = Boolean(main && !waits && backgroundWorking(main));
  const ownForegroundWork = Boolean(main && st === "working" && !waits && !ownBackgroundWork && !main.background_waiting);
  const busy = Boolean(background?.running) || ownForegroundWork || ownBackgroundWork;
  const backgroundOnly = busy && !ownForegroundWork;
  const treeEnabled = background !== undefined;
  const hint = directionHint(background, t);
  const seenMark = useStore((store) => main?.unseen_result ? store.seen[runtimeIdentity(main)] : undefined);
  const execMachine = useStore((store) =>
    main && isSwitchedMachine(main, store.assistant?.machine_id) ? machineWithHub(executionMachineId(main), store.machines) : "",
  );
  const rowDisplay = useConversationRowDisplay();
  const result = directPending > 0 && main?.unseen_result && heldSeen(main, seenMark, Date.now()).unseen_result;
  const description = [t("sidebar.persona_main"), (waits || busy && treeEnabled) && (waits ? waitTitle : backgroundOnly ? stateName("background") : stateName("working")), result && t("sidebar.unseen_result")].filter(Boolean).join(" · ");
  const onMenu = main && menuOf ? (anchor: HTMLElement, at?: MenuAt) => menuOf(main, anchor, at) : undefined;
  // words left unsent in the main conversation's box, once you are not in it (#5568): its hover card says them
  const draft = draftLine(useLeftDraft(main ? `${main.machine_id}/${main.session_id}` : null));
  const label = t("sidebar.main_chat");
  const open = (e: React.MouseEvent<HTMLAnchorElement>) => {
    const plainClick = e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;
    const anchor = e.currentTarget;
    if (
      !onToggleAllChats &&
      main?.machine_id &&
      main?.session_id &&
      typeof window !== "undefined" &&
      isSplitStagePath(window.location.pathname)
    ) {
      go(to, () => {
        void import("../../../lib/split-stage").then((m) =>
          m.openInFocusedOrEmptySplitPane({
            mid: main.machine_id,
            sid: main.session_id,
            assistant: true,
            title: label,
          }),
        );
        return true;
      })(e);
      return;
    }
    // set to Full page, picked from another place it opens the page the conversation kept over it (#13164)
    go(to, () => pickMainChat(active))(e);
    if (e.defaultPrevented && main && directPending > 0 && needsYouAutoOpen()) requestDirectWaiting(main.session_id);
    if (plainClick && onToggleAllChats) onToggleAllChats(anchor);
  };
  const pendingLabel = pending > 0 ? t("sidebar.main_waiting_badge_title", { count: pending }) : label;
  const spokenLabel = background?.user_check ? [pendingLabel, directionHint({ needs_you: 0, user_check: background.user_check }, t)].join(" · ") : pendingLabel;
  const tooltip = pending > 0 || hint ? spokenLabel : chord ? `${label} ${formatChord(chord)}` : label;
  const hover = main && sidebarRowHover(() => ({ title: sessionTitle(main), session: main, draft, directionId: treeEnabled ? main.session_id : undefined }));
  const splitDragProps = row && main?.machine_id && main?.session_id ? {
    draggable: true,
    onDragStart: (event: React.DragEvent<HTMLAnchorElement>) => {
      startSplitDrag(
        { kind: "session", mid: main.machine_id, sid: main.session_id, assistant: true, title: label },
        event.dataTransfer,
      );
    },
    onDragEnd: endSplitDrag,
  } : {};
  if (row) {
    const classicTrailing = pending > 0
      ? <span aria-hidden className="flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full bg-status-needs/12 px-1 text-label font-semibold text-status-needs-ink tabular-nums">{pending}</span>
      : ownMark && <span aria-hidden={!waits || undefined} className="flex shrink-0"><StatusMark state={ownMark} waiting={waits} background={ownBackgroundWork} title={waitTitle || undefined} /></span>;
    const treeTrailing = hint
      ? <span className={cx("min-w-0 shrink-[20] truncate text-submeta tabular-nums", pending > 0 ? "font-medium text-status-needs-ink" : "text-ink-3")}>{hint}</span>
      : rowDisplay.timestamp && main?.updated_at && <When at={main.updated_at} placementId={NAV_CONVERSATION_ROW_TIMESTAMP} className="shrink-0 whitespace-nowrap text-submeta text-ink-3" />;
    const anchor = (
      <a
        ref={reg ? reg("persona") : undefined}
        href={mainChatHref()}
        onClick={open}
        data-main-chat-row
        {...splitDragProps}
        {...(onMenu ? contextMenuProps((at, el) => onMenu(el, at)) : {})}
        {...hover}
        aria-current={active ? "page" : undefined}
        aria-haspopup={onToggleAllChats ? "dialog" : undefined}
        aria-expanded={onToggleAllChats ? allChatsOpen : undefined}
        aria-keyshortcuts={chord ? ariaKeyshortcuts(chord) : undefined}
        aria-label={spokenLabel}
        aria-description={description}
        title={tooltip}
        data-main-waiting={pending > 0 ? pending : undefined}
        className={cx(
          "relative z-10 flex items-center gap-2 rounded-row sidebar-row transition-transform duration-150 active:scale-[0.98] [@media(pointer:coarse)]:min-h-11",
          leading ? "min-w-0 flex-1 pl-1 pr-2" : cx("w-full px-2", active ? CURRENT_ROW : "hover:bg-hover"),
        )}
      >
        <span className="relative inline-flex size-5 shrink-0 items-center justify-center">
          {rpgIcons ? <rpgIcons.RpgRoleIcon role="wizard" size={20} /> : <PersonaAvatar size={18} />}
          {treeEnabled && busy && <PersonaProgressOrbit shape={rpgIcons ? "tile" : "circle"} background={backgroundOnly} />}
          {result && <span className="absolute -bottom-0.5 -right-0.5 flex rounded-full bg-canvas p-px"><UnseenResultMark small /></span>}
        </span>
        <span className="min-w-(--row-title-min) flex-1 truncate text-meta font-medium text-ink">{label}</span>
        {rowDisplay.machineBadge && execMachine && main && (
          <span
            {...conversationMachineProps(main, execMachine, "@max-[320px]:hidden")}
            data-ui-placement={NAV_CONVERSATION_ROW_MACHINE}
          >
            {execMachine}
          </span>
        )}
        {treeEnabled ? <>{waits && pending === 0 && classicTrailing}{treeTrailing}</> : classicTrailing}
        {rowDisplay.secondaryHints && unarchivedCount !== undefined && unarchivedCount >= 0 && (
          <span data-ui-placement={NAV_CONVERSATION_ROW_SECONDARY_HINTS} className="shrink-0 text-submeta tabular-nums text-ink-3" title={t("sidebar.unarchived_chat_count", { count: unarchivedCount })}>{unarchivedCount}</span>
        )}
      </a>
    );
    if (!leading) return anchor;
    return (
      <div className={cx("group/row relative z-10 flex w-full items-center rounded-row pl-2 [@media(pointer:coarse)]:min-h-11", active ? CURRENT_ROW : "hover:bg-hover")}>
        {leading}
        {anchor}
      </div>
    );
  }
  // One mark on the 28 px icon: the waiting count when something waits (the work it is doing is in its name and
  // tooltip), else the working or own state mark. Two marks on one small icon overlapped.
  const compactMark = pending > 0 ? undefined : treeEnabled && busy ? "working" : ownMark;
  return (
    <a
      data-compact-main-chat
      href={mainChatHref()}
      onClick={open}
      {...(onMenu ? contextMenuProps((at, el) => onMenu(el, at)) : {})}
      {...hover}
      aria-current={active ? "page" : undefined}
      aria-keyshortcuts={chord ? ariaKeyshortcuts(chord) : undefined}
      aria-label={spokenLabel}
      aria-description={description}
      title={tooltip}
      data-main-waiting={pending > 0 ? pending : undefined}
      className={cx("touch-hit relative flex size-7 shrink-0 items-center justify-center rounded-control transition-[background-color,transform] duration-150 active:scale-[0.96]", active ? "bg-hover text-ink" : "text-ink-2 hover:bg-hover hover:text-ink")}
    >
      <Icon name="home" size={16} stroke={1.8} />
      {result && <span className="absolute -bottom-1 -left-1 flex rounded-full bg-canvas"><UnseenResultMark small /></span>}
      {pending > 0 && (
        // just outside the icon's corner, cut out of the rail by a ring in its color
        <span data-main-compact-badge aria-hidden className="absolute -top-1.5 -end-1.5 flex h-4 min-w-4 items-center justify-center rounded-full bg-surface px-1 text-submeta leading-none font-semibold text-status-needs-ink tabular-nums ring-2 ring-canvas">{pending}</span>
      )}
      {compactMark && (
        <span data-main-compact-status className="absolute -top-0.5 -end-0.5 flex"><StatusMark state={compactMark} waiting={waits} background={compactMark === "working" && (treeEnabled ? backgroundOnly : ownBackgroundWork)} label={Boolean(waits)} title={waitTitle || undefined} /></span>
      )}
    </a>
  );
});

/** A subgroup title with a tally for folded rows and optional scope help when expanded. */
const SUB_HEADING_TYPE = "text-[11px] font-semibold text-ink-3";
export function SubHeading({ label, folded, onToggle, help, tally, action, trailing }: { label: string; folded?: boolean; onToggle?: () => void; help?: string; tally?: ReactNode; action?: ReactNode; trailing?: ReactNode }) {
  return (
    <div data-conv-heading="" className="flex items-center gap-1 px-2 py-0.5">
      <div role="heading" aria-level={3} className={cx("min-w-0 flex-1", !onToggle && "truncate", SUB_HEADING_TYPE)}>
        {onToggle ? (
          <button type="button" aria-expanded={!folded} onClick={onToggle} className="touch-hit relative flex w-full min-w-0 items-center gap-1 whitespace-nowrap rounded-[5px] text-left hover:text-ink-2 [@media(pointer:coarse)]:min-h-11">
            <span className="min-w-0 truncate">{label}</span>
            <SidebarFoldChevron open={!folded} className="shrink-0 transition-transform" />
          </button>
        ) : label}
      </div>
      {tally}
      {!folded && help && <InfoTip name={label} text={help} className="justify-end [@media(pointer:coarse)]:size-11 [@media(pointer:coarse)]:justify-center" />}
      {trailing ?? action}
    </div>
  );
}

export function SidebarFooterLink({ label, align = "default", className, children, ...link }: ComponentPropsWithRef<"a"> & { label: string; align?: "default" | "branch" }) {
  const inFill = useContext(InGroupFill);
  const active = link["aria-current"] === "page";
  return (
    <a {...link} className={cx(
      SIDEBAR_FOOTER_ROW_BASE,
      align === "branch" ? "sidebar-branch-start pr-2" : "px-2",
      active ? cx(CURRENT_ROW, "text-ink") : "text-ink-3 hover:text-ink-2",
      inFill && !active && "hover:bg-hover",
      className,
    )}>
      <span className="truncate">{label}</span>
      <Icon name="chevronRight" size={11} stroke={2.2} className="shrink-0" />
      {children}
    </a>
  );
}

type NavRowProps = { onMenu?: (at: MenuAt, el: HTMLElement, button: boolean) => void; menuLabel?: string; k: string; reg: RegFn; hover: (k: string | null) => void; active: boolean; to: Route; go: GoFn; icon: IconName; /** Optional monochrome template nav icon URL (`UIPlace.nav_icon_url`, #18267). */ navIconUrl?: string; manager?: string; /** Engine mark ID shown in place of `icon` (e.g. a starting agent placeholder's resolved engine). */ agent?: string; label: string; badge?: number | string; badgeTone?: keyof typeof BADGE_CLASS; /** Spoken for the badge in place of its digits (NavPage). */ badgeLabel?: string; hint?: string; title?: string; /** A state shown as a dot before the hint ("Automatic"'s rows: some run). */ dot?: AgentState; /** A page's icon color (NavPage.color, #10822). */ color?: UIColor; placementId?: string };

/** Rows inside the sidebar (data-sidebar-root), where a pointer's hover card (SidebarRowHover) names an Agent's tab; any
 *  other list of rows (the Agents page) has no card, so the row's end names it. */
export const InSidebarRoot = createContext(false);

/** State cards' stripe down a card's side: its state's colour, grey when nothing goes on. */
type Stripe = "needs" | "error" | "working" | "done" | "idle";
const STRIPE: Record<Stripe, string> = { needs: "var(--status-needs)", error: "var(--red)", working: "var(--orange)", done: "var(--green)", idle: "var(--line-strong)" };
function stripeOf(st: string, phase: string, working: boolean): Stripe {
  return phase === "error" ? "error" : st === "needs_you" ? "needs" : st === "working" || working ? "working" : st === "unread" ? "done" : "idle";
}

export const NavRow = memo(function NavRow(props: NavRowProps) {
  const { k, reg, hover, active, to, go: rawGo, title, onMenu, menuLabel, placementId } = props;
  const inFill = useContext(InGroupFill);
  // one ref for the row's life, so a re-render does not let go of it and register it again (useGlide's reg)
  const ref = useMemo(() => reg(k), [reg, k]);
  const go: GoFn = (target, open) => {
    const h = rawGo(target, open);
    return (e) => {
      if (placementId === "core/navigation.sidebar-history" || placementId === "core/navigation.sidebar-terminal") countUse(placementId);
      h(e);
    };
  };
  const link = (
    <a
      ref={ref}
      data-ui-placement={placementId}
      {...(onMenu ? contextMenuProps((at, el) => onMenu(at, el, false)) : {})}
      href={href(to)}
      title={title}
      onClick={go(to)}
      onMouseEnter={() => hover(k)}
      onFocus={() => hover(k)}
      onBlur={() => hover(null)}
      aria-current={active ? "page" : undefined}
      // inside a group's fill the hover fill fades in (150 ms) with the press, instead of snapping
      className={cx(NAV_ROW_CLASS, "duration-100 active:scale-[0.98]", inFill ? "transition-[background-color,transform]" : "transition-transform", active && CURRENT_ROW, inFill && !active && "hover:bg-hover", onMenu && (active ? "pr-8" : "group-hover/row:pr-8"), onMenu && "[@media(hover:none)]:pr-11")}
    >
      {NavRowInner(props)}
    </a>
  );
  if (!onMenu) return link;
  // the ⋯ shows over the row's end on hover (a pointer); on a touch screen it stays, in the room the row leaves for it
  return (
    <div className="group/row relative">
      {link}
      <button
        type="button"
        aria-label={menuLabel}
        aria-haspopup="menu"
        title={t("sidebar.more")}
        tabIndex={-1}
        onClick={(e) => {
          const box = e.currentTarget.parentElement ?? e.currentTarget;
          onMenu({ anchor: box }, box, true);
        }}
        className="absolute top-1/2 right-1 z-20 hidden size-6 -translate-y-1/2 items-center justify-center rounded-chip text-ink-3 hover:bg-hover-2 hover:text-ink group-hover/row:flex [@media(hover:none)]:right-0 [@media(hover:none)]:flex [@media(hover:none)]:size-11 [@media(hover:none)]:bg-transparent"
      >
        <Icon name="more" size={14} />
      </button>
    </div>
  );
}, sameProps);

type ShellRowProps = {
  k: string;
  reg: RegFn;
  hover: (k: string | null) => void;
  active: boolean;
  to: Route;
  go: GoFn;
  label: string;
  hint?: string;
  title?: string;
  onMenu?: (at: MenuAt, el: HTMLElement, button: boolean) => void;
  menuLabel?: string;
};

/** An active non-Agent shell tab row inside a workspace group. Reserves the exact same leading column width as
 *  SessionRow (`16px` framed terminal mark + `gap-2` + `14px` status-dot slot + `gap-2`) so shell titles and
 *  Agent titles start on the exact same vertical X pixel. */
export const ShellRow = memo(function ShellRow({ k, reg, hover, active, to, go, label, hint, title, onMenu, menuLabel }: ShellRowProps) {
  const ref = useMemo(() => reg(k), [reg, k]);
  const link = (
    <a
      ref={ref}
      {...(onMenu ? contextMenuProps((at, el) => onMenu(at, el, false)) : {})}
      href={href(to)}
      title={title}
      onClick={go(to)}
      onMouseEnter={() => hover(k)}
      onFocus={() => hover(k)}
      onBlur={() => hover(null)}
      aria-current={active ? "page" : undefined}
      data-shell-row={k}
      className={cx(
        NAV_ROW_CLASS,
        "transition-transform duration-100 active:scale-[0.98]",
        active && CURRENT_ROW,
        onMenu && (active ? "pr-8" : "group-hover/row:pr-8"),
        onMenu && "[@media(hover:none)]:pr-11",
      )}
    >
      <span
        aria-hidden
        data-shell-mark
        className={cx(
          "inline-flex size-4 shrink-0 items-center justify-center rounded-[3.5px] border border-line bg-inset",
          active ? "text-ink" : "text-ink-3",
        )}
      >
        <Icon name="terminal" size={10} stroke={2} />
      </span>
      <span aria-hidden data-shell-status className="flex size-3.5 shrink-0 items-center justify-center">
        <span className="size-1.5 rounded-full bg-ink-3/50" />
      </span>
      <span className={cx("min-w-0 flex-1 truncate text-meta", active ? "font-medium text-ink" : "text-ink-2")}>{label}</span>
      {hint && <span className={cx("max-w-[72px] min-w-6 shrink-[20] truncate text-[11px] text-ink-3", !active && "group-hover/row:invisible")}>{hint}</span>}
    </a>
  );
  if (!onMenu) return link;
  return (
    <div className="group/row relative">
      {link}
      <button
        type="button"
        aria-label={menuLabel}
        aria-haspopup="menu"
        title={t("sidebar.more")}
        tabIndex={-1}
        onClick={(e) => {
          const box = e.currentTarget.parentElement ?? e.currentTarget;
          onMenu({ anchor: box }, box, true);
        }}
        className={cx(
          "absolute top-1/2 right-1 z-20 size-6 -translate-y-1/2 items-center justify-center rounded-chip text-ink-3 hover:text-ink group-hover/row:flex [@media(hover:none)]:right-0 [@media(hover:none)]:flex [@media(hover:none)]:size-11 [@media(hover:none)]:bg-transparent",
          active ? "flex hover:bg-hover" : "hidden hover:bg-hover-2",
        )}
      >
        <Icon name="more" size={14} />
      </button>
    </div>
  );
}, sameProps);

// The list's one-line notes (loading, no match), as each writes it.
const NOTE = "px-2 py-1 text-label text-ink-3";

// Two shapes as well as two tones, so they tell apart without color: a framed terminal prompt and a window with a title bar.
const SOURCE_ICON = { terminal: { name: "terminal", tone: "text-ink-3" }, desktop: { name: "appWindow", tone: "text-source-desktop" } } as const;

/** Where the agent was opened (#2526), as a mark: a terminal or a desktop app's window in its own color, Lark's mark for a
 *  Lark group (a click opens its Feishu topic). Nothing for other sources. Its name is the tooltip and what a screen reader
 *  reads. At the row's end, so the title starts where an unmarked one does (#3043). */
function SourceTag({ s, className }: { s: Session; className?: string }) {
  const source = sessionSource(s);
  if (!source) return null;
  const label = sourceName(source);
  const mark = source === "feishu" ? <BrandMark brand="lark" size={16} fit="badge" /> : <Icon name={SOURCE_ICON[source].name} size={14} className={SOURCE_ICON[source].tone} />;
  const cls = cx("flex size-4 shrink-0 items-center justify-center", className);
  const ext = source === "feishu" ? externalLink(s) : undefined;
  if (ext) {
    const open = (e: React.SyntheticEvent) => {
      e.preventDefault();
      e.stopPropagation();
      window.open(ext, "_blank", "noopener,noreferrer");
    };
    const title = t("lib-agent-groups.open_feishu_topic");
    return (
      <span data-source={source} role="link" tabIndex={0} title={`${label} · ${title}`} aria-label={`${label} · ${title}`} onClick={open} onKeyDown={(e) => e.key === "Enter" && open(e)} className={cx(cls, "cursor-pointer rounded-[4px] hover:bg-hover-2")}>
        {mark}
      </span>
    );
  }
  return <span data-source={source} role="img" title={label} aria-label={label} className={cls}>{mark}</span>;
}

export function LocalSessionBadge() {
  return <span className="shrink-0 rounded bg-hover px-1 text-submeta text-ink-3">{t("sidebar.local_session")}</span>;
}

/** Only unread chats hidden by a fold count here, not Just finished. */
export function UnreadTally({ n }: { n: number }) {
  return n > 0 ? <StateTally chats counts={{ needs_you: 0, working: 0, bg_waiting: 0, unread: n }} /> : null;
}

// The pure selector lives with the other session predicates so the Agents views can use it without the row host.
export { unreadShown };

/** Reads a parent's folded rows while its row names an unread side session (useChildSessions): they are held for the
 *  row (useHeldSides), each seen by this page's own mark, so the line can name them and a side seen here clears the row
 *  at once. Draws nothing. */
function HoldSides({ mid, sid, total }: { mid: string; sid: string; total?: number }) {
  useChildSessions(mid, sid, true, true, undefined, total);
  return null;
}

/** The line under a parent's title while a side session folded into it has a reply nobody has seen (#13299: the row's
 *  green dot was the side's, and opening the parent never cleared it). It names the most recent such side, "+N" for the
 *  others, and opens it in the parent's Side sessions panel in one click (the side's own link, lib/side-panel.ts), where
 *  it is seen as any chat is. Before the side rows are read (`sides` absent) it only says how many there are. */
function SideUnreadLine({ sides, count, open }: { sides?: readonly Session[]; count: number; open: (side: Session, e: React.MouseEvent) => void }) {
  const first = sides?.[0];
  // in the unread tint, as the dot it explains: told apart from the parent's own words under its title
  const cls = "flex h-4 min-w-0 items-center gap-1 text-submeta leading-4 text-green";
  const mark = <Icon name="sideSessions" size={10} stroke={2.2} className="shrink-0" />;
  if (!first) {
    const words = t("sidebar.side_unread_count", { count });
    return <span data-side-unread="" title={words} className={cls}>{mark}<span className="truncate">{words}</span></span>;
  }
  const name = sessionTitle(first);
  const words = t("sidebar.side_unread", { title: name });
  const rest = sides!.slice(1);
  const hint = [t("sidebar.side_unread_open", { title: name }), rest.length ? t("sidebar.side_unread_also", { titles: formatList(rest.map((w) => sessionTitle(w))) }) : ""].filter(Boolean);
  const go = (e: React.MouseEvent) => {
    // a link inside the row's link: the row does not open the parent as well
    e.stopPropagation();
    open(first, e);
  };
  // the line's own width decides whether the lead fits beside the title (a container, as the row's column can be narrow)
  return (
    <span className="@container/side-line block min-w-0">
      <span
        data-side-unread={first.session_id}
        role="link"
        tabIndex={0}
        title={hint.join("\n")}
        aria-label={[words, ...hint].join(". ")}
        onClick={go}
        onKeyDown={(e) => {
          if (e.key !== "Enter") return;
          e.preventDefault();
          e.stopPropagation();
          e.currentTarget.click();
        }}
        className={cx(cls, "w-fit max-w-full cursor-pointer rounded-[4px] hover:text-ink focus-visible:text-ink")}
      >
        {mark}
        {/* the side's title keeps the room: the lead shows only where both fit (the sentence is in the tooltip and the
            spoken name either way) */}
        <span data-side-lead className="hidden shrink-0 font-medium @[10rem]/side-line:inline">{t("todos.kicker_line", { kicker: t("sidebar.side_unread_kicker") }).trimEnd()}</span>
        <span className="min-w-0 truncate">{name}</span>
        {rest.length > 0 && <span className="shrink-0 tabular-nums">{t("sidebar.side_unread_more", { count: rest.length })}</span>}
      </span>
    </span>
  );
}

// `prefix`: a word before the title (a tab's name, a pane's agent), in `prefixClass`
type SessionRowProps = { spawned?: boolean; menuLabel?: string; /** The mark at the start of a row that does not show its state (a Persona conversation's chat icon), drawn while it neither works nor holds a reply nobody has opened (#5862, #13425). */ icon?: IconName; s: Session; k: string; reg: RegFn; hover: (k: string | null) => void; active: boolean; /** null: a targetless external direction, drawn as the same non-link row. */ to: Route | null; go: GoFn; tab?: boolean; /** Plain space and tab label for older nodes without a tab association. */ tabFallback?: string; label?: string; prefix?: string; prefixClass?: string; /** A conversation a press and hold can move (hold-arrange-trigger.ts): its id on the row. */ arrangeId?: string; /** One that has no place of its own to change, and only goes into groups. */ groupRowId?: string; hint?: string; /** A lead's hint stays whole when there is room; the title keeps its minimum and the hint truncates first. */ hintFull?: boolean; host?: string; showState?: boolean; showTodoTag?: boolean; onMenu?: RowMenuFn; endRoom?: boolean; /** A lead row whose own conversation is idle while something under it runs (the direction tree's `running`, #6626): draw the working arc anyway (#6230). An own needs-you / unread state still takes precedence. */ workingMark?: boolean;
  /** Unified subtask rollup for a Persona conversation row (needs_you > running > starting > idle). */
  subtask?: ConversationSubtaskStatus;
  /** Pinned directions (#6214): keep the attention count visible on hover, with a separate slot for the menu. */
  keepTrailing?: boolean;
  /** Do not show the hidden raw title under an intentionally substituted label. */
  hideTitleDetail?: boolean;
  /** Optional leading control (such as a direction fold chevron) rendered inside the unified row highlight container. */
  leading?: ReactNode;
  /** The direction or conversation that supplies the row's progress preview. */
  directionId?: string;
  /** Quiet fallback subtitle (e.g. Highlights reason label) shown only when no draft or active rowLine is present. */
  subline?: string;
  /** Optional plain-click callback (e.g. toggling DerivedChatsPopover beside a Persona conversation row). */
  onRowClick?: (s: Session, anchor: HTMLElement) => void;
  hasPopover?: boolean;
  popoverOpen?: boolean;
  /** When the row itself does not open the popover on click, its trailing hint acts as the keyboard-accessible opener. */
  hintAction?: { label: string; onOpen: (anchor: HTMLElement) => void; open?: boolean };
  /** Session-pinned indicator shown alongside row trailing metadata (used by Highlights). */
  pinned?: boolean;
  /** Subtle direction lead indicator shown in orthogonal mode so direction rows stay recognizable in Pinned and Recent. */
  isDirection?: boolean;
  /** Disable native anchor/split drag so an outer draggable header owns drag-and-drop reordering. */
  noNativeDrag?: boolean;
  /** Built-in background supervisor id, so its row keeps its scheduled origin mark even without `origin`. */
  background?: string;
  /** Older-hub scheduled-task fallback when `Session.origin` is absent (#25038). */
  taskChats?: TaskChatFallback;
  /** Align trailing metadata with a parent pinned direction row's end slot (`sidebar-direction-end`). */
  alignDirectionEnd?: boolean;
  /** Allow dragging this eligible Lark-originated conversation from Persona chats into Agents (#37843). */
  moveToAgents?: boolean;
  /** Running now (#16898): draw the herdr tab name on its own line above the Agent session name. */
  stackPrefix?: boolean;
  /** What waits on you here when the list counts it itself, in place of the row's own cards: the main chat's count also
   *  takes in what is asked of you outside it, as on its sidebar row (PersonaRow `badge`). */
  waiting?: number };

// Every sessions push re-renders the sidebar and the Agents list, while lib/sessions-delta.ts keeps the object of each
// session that did not change: a row renders again only when one of its props did. The props compare by identity
// (`go` and the menus are stable), except the route, which the call sites build anew and which is its path (routePath).
function sameProps<P extends { to: Route | null }>(a: P, b: P): boolean {
  const keys = Object.keys(a) as (keyof P)[];
  if (keys.length !== Object.keys(b).length) return false;
  return keys.every((key) => (key === "to" ? (a.to && b.to ? routePath(a.to) === routePath(b.to) : a.to === b.to) : Object.is(a[key], b[key])));
}

/** Base-aware Split Stage route check (supports reverse-proxy sub-paths like `/persona/split` and trailing slashes). */
export function isSplitStagePath(pathname: string, base?: string): boolean {
  return parse(stripBase(pathname, base)).name === "split";
}

/** Whether a double-click on a row's title renames it in place (#36309), as the chat's top bar does: not the main chat,
 *  the background supervisor, a read-only browser, or a session its computer will not rename, and only where the row
 *  shows the title the rename writes (not a direction's own name, a task's label, a herdr tab's name or "Renaming…",
 *  which the menu's Rename… keeps). */
function renamesInPlace(s: Session, shown: string, preferTab: boolean): boolean {
  const { assistant, readOnlySession } = getState();
  if (readOnlySession || s.session_id === assistant?.main || isBackgroundSupervisor(assistant, s.session_id) || !sessionCanRename(s)) return false;
  if (s.assistant) return shown === conversationTitle(s);
  return shown === sessionTitle(s, preferTab) && !sessionDisplayTab(s, preferTab) && sessionHasRenameTitle(s);
}

/** A row's title being renamed in place (#36309): the top bar's field (useTitleEditor), drawn at the row's size. As wide
 *  as the title's room and drawn over its line's padding rather than taller than the line, so the row keeps its height
 *  and the text its place. */
function RowTitleEditor({ session, title, onDone }: { session: Session; title: string; onDone: () => void }) {
  const [value, setValue] = useState(title);
  const field = useTitleEditor(session, title, value, onDone);
  return (
    <input
      ref={field.input}
      value={value}
      aria-label={t("chat-chatview.rename_title")}
      onChange={(e) => setValue(e.target.value)}
      onBlur={field.commit}
      onKeyDown={field.keys}
      className="-my-0.75 -ml-1.5 h-6 min-w-0 flex-1 rounded-control bg-inset px-1.5 text-meta text-ink shadow-hairline outline-none"
    />
  );
}

export const SessionRow = memo(function SessionRow({ s: row, spawned, k, reg, hover, active, to: rawTo, go, tab, tabFallback, label, prefix, prefixClass, arrangeId, groupRowId, hint, hintFull, host: rawHost, showState = true, showTodoTag, onMenu, menuLabel = t("sidebar.agent_actions"), endRoom, icon = "chat", workingMark = false, subtask, keepTrailing = false, hideTitleDetail, leading, directionId, subline, onRowClick, hasPopover = false, popoverOpen = false, hintAction, pinned = false, isDirection = false, noNativeDrag = false, background, taskChats, alignDirectionEnd = false, moveToAgents = false, stackPrefix = false, waiting }: SessionRowProps) {
  // a parent of child sessions in its folded state (#5120): one of them waiting makes it need you, one working makes it
  // work; the rows of the paged list come as the hub sends them, the other lists' folded already (lib/folded-rows.ts)
  // its side sessions' part from their rows when an open chat holds them (#7944): a side seen here shows at once
  const sides = useHeldSides(row.machine_id, row.session_id, Boolean(row.children?.sides));
  const given = foldedRow(row, sides && countSides(sides));
  // what it asks you, or what it did, under its title (#3195): no hover or click needed to see why it is red or green;
  // its own card first, else what one of its child sessions asks (the card's home is this row's page). Cards a task's
  // supervisor holds (lib/supervisor-held.ts) are not the user's yet: left out of the line, the count and the dot.
  const { ix, kidCount, ownHeld, heldOnly } = useStore((st) => {
    const { machine_id: mid, session_id: sid } = given;
    const cards = rowCards(st.interactions, mid, sid);
    if (!cards.kidCount || !given.assistant || !st.todos.length) return cards;
    const { feeds, plans, taskCards } = getFeedState();
    const withheld = withheldRowCards({
      conversation: sid, conversationMachine: mid, main: st.assistant?.main, manager: given.manager ?? st.assistant?.manager,
      todos: st.todos, interactions: st.interactions, lookup: taskSessionLookup(st), feed: feeds[sid] ?? [], plans, cards: taskCards[sid],
    });
    if (!withheld.size) return cards;
    const visible = rowCards(st.interactions.filter((ix) => !withheld.has(ix) || (ix.machine_id === mid && ix.session_id === sid)), mid, sid);
    return { ...visible, heldOnly: !visible.ix };
  });
  const pendingCount = waiting ?? Math.max(0, (given.pending_interactions ?? 0) - ownHeld) + kidCount;
  // a card answered here takes its red dot and "Has a question" line away at once, not at the hub's next push (#4286)
  const justAnswered = useStore((st) => lastAnsweredAt(st.answered, given.machine_id, given.session_id));
  const pending = useStore((st) => answerPending(st.answered, given.machine_id, given.session_id));
  // seen on this page and not yet recorded by the hub (lib/seen-outbox.ts): the paged list's rows come from the list
  // itself, not the store, so the row holds it seen too; newly launched first-turn sessions stay working across handoff (#12380)
  const seenMark = useStore((st) => st.seen[runtimeIdentity(given)]);
  const launch = useStore((st) => launchForSession(st.launches, given));
  const nowHandoff = Date.now();
  // the page's own mark on the parent clears its own part only: a side session's unread reply keeps it Unread, and its
  // line below says which (#13299). `own`: the row in its own state, as the hub sent it.
  const ownSeen = heldSeen(ownRow(row), seenMark, nowHandoff);
  const readSource = useRowMenuSource(ownSeen);
  const marked = heldSeen(answeredSession(given, Boolean(ix), justAnswered, pending), seenMark, nowHandoff);
  const keptBySide = marked.state !== given.state && activityOf(given) === "unread" && foldedStateWith(ownSeen, sides && countSides(sides)) === "unread";
  const base = heldLaunchWorking(keptBySide ? { ...marked, state: "unread" } : marked, launch, nowHandoff);
  const s = !base.view && heldOnly && stateOf(base) === "needs_you" ? { ...base, state: "working" as const, pending_interactions: 0 } : base;
  const movedLark = isMovedToAgents(row);
  const to = movedLark ? conversationPage(row.session_id, row.machine_id, row.manager) : rawTo;
  const preferTab = useHerdrTabName();
  const title = movedLark ? conversationTitle(s) : sessionTitle(s, preferTab);
  // Auto Rename asked (#32843): the row says so until the server's new name arrives
  const naming = useAgentNaming(row.machine_id, row.session_id);
  const displayTitle = naming ? t("chat-chatview.auto_renaming") : label ?? title;
  const st = activityOf(s);
  const backgroundWait = isPureBackgroundWait(s);
  const waitTitle = useStore((store) => (backgroundWait ? waitClockTitle(s, store.todos) : ""));
  // The mark draws the activity, which tells Unread, Just finished and Awaiting reply apart within `done`; an `error`
  // phase (a refused start, a usage limit, an interrupted session) has no activity of its own, so it draws the phase.
  const phase = stateOf(s);
  // Usage-limit stops keep the resting dot; other stopped errors stay visible without opening the chat.
  const actionableError = phase === "error" && viewOf(s).reason?.kind !== "usage_limit";
  // Awaiting Reply (#5096): seen, but it asked you something you have not answered
  const awaiting = useStore((x) => awaitsReply(s, x.mutes));
  // Just finished (#9751): done before you looked, less than three hours ago
  const finished = useStore((x) => justFinished(s, x.mutes));
  // A Persona conversation's row (showState off) keeps its chat icon at rest; the same slot draws its mark while it works
  // (#5862) and while it holds a reply nobody has opened (#13425): Unread's glowing dot, with the Agent rows' unread
  // weight on its title, or Just finished's plain one. Opening the chat takes it away at once: viewSession marks it
  // seen, and the seen outbox (heldSeen above) keeps it so until the hub has it.
  const unread = !showState && unreadShown(s);
  const unseen = unread || (!showState && finished);
  // A conversation row whose own chat is idle / just_finished / usage_limit reflects its subtasks' highest-priority
  // active phase: needs_you (blue alert ring-dot) > running (neutral breathing pulse) > starting (hollow orange ring).
  // The conversation's own working, needs_you, unread, or actionable error state always takes precedence.
  const subtaskPhase = !showState ? subtask?.phase : undefined;
  const ownBackgroundWork = !showState && !backgroundWait && backgroundWorking(s);
  const ownWorking = st === "working" && !backgroundWait;
  const ownPriority = ownWorking || st === "needs_you" || unread || actionableError;
  const subtaskNeeds = !showState && !ownPriority && subtaskPhase === "needs_you";
  const subtaskRunning = !showState && !ownPriority && (subtaskPhase === "running" || (!subtaskPhase && workingMark));
  const subtaskStarting = !showState && !ownPriority && subtaskPhase === "starting";
  const leadActive = subtaskNeeds || subtaskRunning || subtaskStarting;
  const rowBackgroundWork = ownBackgroundWork || subtaskRunning;
  // where it was opened, marked at the row's end: not on a tab with several panes (endRoom), where a herdr tab is a
  // terminal by definition, each pane's row under it says so, and the mark's room is the title's
  const botSession = showState && !s.assistant && Boolean(s.bot);
  const host = botSession ? undefined : rawHost;
  const source = showState && !s.assistant && !endRoom && !botSession ? sessionSource(s) : undefined;
  // a Persona conversation the hub opened by itself (#3758, #5195, #25038): what opened it, in the source mark's place;
  // a bot's session kept in the Agents list wears the Bot mark in that same registered origin slot (#42034)
  const origin = botSession ? "bot" : source ? undefined : autoOrigin(s, background, taskChats) ?? (movedLark && isLarkOriginatedConversation(s) ? "lark_agent" : undefined);
  const hasTabAssociation = !!(s.slot_id?.trim() || s.tab_id?.trim());
  const primaryTab = sessionDisplayTab(s, preferTab);
  const associatedTab = hasTabAssociation && !primaryTab ? tabLabel(s) : "";
  // A structural tab row keeps its old plain-text fallback.
  const structuralTabHint = !hasTabAssociation && tabFallback || (tab && !primaryTab ? tabLabel(s) : "");
  // the tab an Agent is associated with is in the sidebar's hover card, not the row's end: capped beside the source mark
  // it only ever read as one character and an ellipsis ("标…"), and it took the title's room. Lists without the card
  // (the Agents page, wide) keep it at the end.
  const hoverCard = useContext(InSidebarRoot);
  const tabIdentity = associatedTab && !hoverCard ? t("sidebar.tab_named", { label: associatedTab }) : "";
  const tail = [hintFull ? hint : "", stackPrefix ? "" : tabIdentity || structuralTabHint].filter(Boolean).join(" · ");
  // Settings › Appearance › show details on agent rows (#2430): a second line under an agent's title — folder · model · context · age
  const details = useAgentDetails();
  const withDetail = details && showState && !s.assistant;
  // The row ends in when it last moved (<When>, which keeps its own clock) unless something waits on you there; the
  // detail line then leaves its age out rather than say the same thing twice.
  const endsInTime = showState && (!s.assistant || movedLark) && pendingCount === 0 && !awaiting && !!s.updated_at;
  // The clock only updates rows with time-sensitive inline details or active work.
  const showsAge = withDetail && !!s.updated_at && !endsInTime;
  const now = useNow(60_000, showsAge || runningWorkflows(s).length > 0 || s.turn_error_kind === "usage_limit" || Boolean(s.background_stalled_since));
  // background commands that look stuck (#13744): it is still Working, the row says they are quiet
  const stall = showState && !s.assistant ? backgroundStall(s, now) : null;
  // a logical conversation's input that has not gone in (#17431): said on its row, never an idle row that swallowed it
  const delivery = deliverySummary(s.undelivered);
  const undelivered = delivery.expired.length
    ? { expired: true, text: t("sidebar.undelivered_expired", { count: delivery.expired.length }) }
    : delivery.waiting ? { expired: false, text: t("sidebar.undelivered_waiting", { count: delivery.waiting }) } : null;
  const detail = withDetail ? rowDetail(s, now, { age: !endsInTime }) : [];
  const workflow = showState && !s.assistant && st !== "offline" ? workflowShortLine(s) : "";
  const workflowTitle = workflow ? workflowLine(s, now) : "";
  // its own task list (#5302): 3/5 · the step in progress
  const plan = showState && !s.assistant && st !== "offline" && planInRow(s, st === "working") ? planLine(s) : "";
  // Unified parent-row subagent rollup (#27, Principle 4): waiting children > running subagents > quiet.
  // Clear an optimistic needs_you count once answered locally so the subtitle stays aligned with the status mark.
  const rollupSource = s !== given && st !== "needs_you" && s.children?.needs_you
    ? { ...s, children: { ...s.children, needs_you: 0 } }
    : s;
  const rollup = showState && !s.assistant ? childRollup(rollupSource) : null;
  const childLine = rollup
    ? t(rollup.kind === "needs_you" ? "sidebar.subagents_need_you" : "sidebar.subagents_running", { count: rollup.count })
    : "";
  const openSubagents = useCallback((e: React.MouseEvent) => {
    if (!to || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
    e.stopPropagation();
    rememberSessionRow(row);
    askOverviewSubagents(row.machine_id, row.session_id);
    go(to)(e);
  }, [row, go, to]);
  const rowDisplay = useConversationRowDisplay();
  const isConvRow = !showState;
  const subtaskNeedsBadge = subtask?.phase === "needs_you" && subtask.needsYou > 0;
  const subtaskRunBadge = Boolean(subtask && (subtask.phase === "running" || subtask.phase === "starting") && subtask.activeCount > 0);
  const subtaskDeferredBadge = (subtask?.deferred ?? 0) > 0;
  const subtaskVerifyBadge = (subtask?.userCheck ?? 0) > 0;
  const showSubtaskBadge = Boolean(
    isConvRow &&
    rowDisplay.secondaryHints &&
    !hintAction &&
    subtask &&
    (subtaskNeedsBadge || subtaskRunBadge || subtaskDeferredBadge || subtaskVerifyBadge),
  );
  const runningBadge = useSubtaskPreview({ kind: "running", status: subtask, enabled: showSubtaskBadge && !subtaskNeedsBadge && subtaskRunBadge });
  const deferredBadge = useSubtaskPreview({ kind: "deferred", status: subtask, enabled: showSubtaskBadge && subtaskDeferredBadge });
  // Rows with a leading disclosure or trailing attention state share one highlight container so active and hover pills
  // cleanly wrap the chevron and row content together.
  const linkedSource = source === "feishu" && pendingCount === 0 && Boolean(externalLink(s));
  const unified = keepTrailing || showSubtaskBadge || Boolean(leading || hintAction) || linkedSource;
  // The title is what a row is read by, so it always keeps room for a few characters (ROW_TITLE_MIN): every other
  // item at the row's end gives way first (`asideItemsGiveWay` below), and the machine capsule shrinks. Without a floor
  // a title sized `flex-1 … min-w-0` (basis 0) was squeezed to 0px — a blank row — by the shrink-0 capsule, counts and
  // time, even at the default width when a row ran on another computer (the owner's screenshot, 2026-12-07).
  // The narrow touch drawer's variant below (the hint keeps its words, the title's floor drops) belongs to the opt-in
  // conversation tree (#29760). With the switch off the row stays classic: the title keeps ROW_TITLE_MIN and the hint
  // gives way first (#15507).
  const conversationTree = useSidebarConversationTreeEnabled();
  const compactChatHint = conversationTree && !showState && Boolean(hintFull && hint && !showSubtaskBadge);
  const titleMin = cx(ROW_TITLE_MIN, compactChatHint && "[@media(pointer:coarse)_and_(width<64rem)]:min-w-8");
  // A narrow drawer keeps actionable words intact and lets a long title take the remaining room.
  const titleFirst = tail && !showSubtaskBadge ? cx("basis-auto", compactChatHint && "[@media(pointer:coarse)_and_(width<64rem)]:basis-0") : undefined;
  const heldCards = heldOnly || (s.view?.reason?.kind === "cards" && s.view.reason.held);
  const result = pendingCount > 0 && st === "needs_you" && !heldCards && s.unseen_result;
  const rpgIcons = useRpgRoleIcons();
  const role = rpgIcons ? directionId ? "wraith" : !s.assistant ? rpgIcons.sessionRpgRole(s, spawned) : undefined : undefined;
  const stateMarkState = subtaskNeeds
    ? "needs_you"
    : subtaskRunning || subtaskStarting
      ? "working"
      : phase === "error"
        ? "error"
        : usageLimitLabel(s) && st === "unread"
          ? "idle"
          : st;
  const stateMark = (
    <StatusMark
      state={stateMarkState}
      starting={subtaskStarting}
      background={rowBackgroundWork}
      awaiting={leadActive ? false : awaiting}
      finished={leadActive ? false : finished}
      waiting={!leadActive && backgroundWait}
      title={!leadActive && backgroundWait ? waitTitle : undefined}
    />
  );
  // an Agent's own row (not a Persona chat's): the one-line list of the phone's Compact List
  const thin = showState && !s.assistant;
  // the row style the list is drawn in (#18851): the one-line list, or the phone's other three for an Agent's row
  const chosenStyle = useAgentRowStyle();
  const style = thin ? chosenStyle : "list";
  const preview = style === "list" ? "" : (s.last_text ?? "").replace(/\s+/g, " ").trim();
  // a Persona chat's row (the sidebar's chat mark, the same on every row): no mark before its title, its working arc or
  // unread dot at the end as an Agent row's state
  const chatRow = !showState && icon === "chat";
  const combinedRoleAvatar = Boolean(rpgIcons && role && (!thin || alignDirectionEnd));
  const roleOrbit = ownWorking || subtaskRunning || subtaskStarting;
  const roleOrbitBackground = rowBackgroundWork && !subtaskStarting;
  const roleStatusBadge = result
    ? { result: true }
    : (unseen || st === "needs_you" || subtaskNeeds || actionableError || backgroundWait && !leadActive || (thin && (st === "unread" || awaiting || finished || phase === "error")))
      ? { state: subtaskNeeds ? "needs_you" as const : phase === "error" ? "error" as const : st, awaiting, finished, waiting: backgroundWait, title: !leadActive && backgroundWait ? waitTitle : undefined }
      : undefined;
  const showTail = Boolean((!isConvRow || rowDisplay.secondaryHints) && !showSubtaskBadge && tail);
  const hasUrgentTail = Boolean((showTail && (keepTrailing || isConvRow)) || showSubtaskBadge);
  const hasUrgentTrailing = Boolean(hasUrgentTail || pendingCount > 0);
  const hasTimestampSlot = Boolean(endsInTime || (rowDisplay.timestamp && chatRow && !tail && !showSubtaskBadge && pendingCount === 0 && s.updated_at));
  // its title renamed in place (#36309; RowTitleEditor, renames below)
  const [editing, setEditing] = useState(false);
  const titleRef = useRef<HTMLSpanElement>(null);
  // Only pure title-only rows (no timestamp and no urgent count) pad on hover so long titles stay clear of ⋯; so does a
  // row whose title is a field, which has the row's room up to its ⋯
  const needsHoverClearance = Boolean(onMenu && (editing || !hasUrgentTrailing && !hasTimestampSlot) && !endRoom);
  // Hover ⋯ fades in over R0 in place without shifting title/timestamps; only urgent counts (#6214) glide left on hover.
  const aside = onMenu && !hasUrgentTrailing
    ? "transition-opacity duration-150 group-hover/row:opacity-0 group-focus-within/row:opacity-0 [@media(hover:none)]:opacity-100"
    : undefined;
  const urgentShift = onMenu
    ? "transition-[margin] duration-150 motion-reduce:transition-none [@media(hover:hover)]:group-hover/row:mr-7 [@media(hover:hover)]:group-focus-within/row:mr-7"
    : undefined;
  const pendingLabel = pendingCount > 0 ? stateCount("needs_you", pendingCount) : "";
  const pendingBadge = pendingCount > 0 && (
    <span title={pendingLabel} className={cx("flex shrink-0 items-center justify-center rounded-full bg-status-needs/12 font-semibold text-status-needs-ink tabular-nums", chatRow ? "h-5 min-w-5 px-1.5 text-submeta" : "h-4 min-w-4 px-1 text-[10px]", !(!chatRow && result) && urgentShift)}>
      <span aria-hidden>{pendingCount}</span><span className="sr-only">{pendingLabel}</span>
    </span>
  );
  const execMachine = useStore((st) =>
    chatRow && isSwitchedMachine(s, st.assistant?.machine_id) ? machineWithHub(executionMachineId(s), st.machines) : "",
  );
  // Secondary items at the row's end step aside for the ⋯ on hover, and in a narrow sidebar give way to the title
  // instead of taking its room. The sidebar root is a container (Sidebar.tsx `@container`), so these variants test the
  // column's own width, not the window. The machine capsule goes first (its tooltip keeps "running on …") from 320px,
  // so the 284px default keeps the title, the waiting count and the time; then, at the least widths a drag allows, the
  // decorations (the source/origin/status marks, a tab's name) and finally the time. Optional, not `hidden`: a hidden
  // element still lays out for `sr-only`/`space-y` parents, and no selector here names `.hidden`, so the hover-⋯
  // overlay still hides what it hid (`.invisible(hover)`).
  const capsuleGiveWay = "@max-[320px]:hidden";
  const asideItemsGiveWay = "@max-[264px]:hidden";
  // The time outlives the capsule and the decorations: it is what the row's end says (S-D4), so it leaves last.
  const timeGiveWay = "@max-[250px]:hidden";
  // Conversation origin icons (fork / Feishu / task) sit right after the title text so short timestamps never leave a gap.
  const hasInlineOrigin = Boolean((isConvRow ? rowDisplay.originMark : movedLark) && origin);
  // The direction target icon joins the same inline title group on conversation rows (#40373): it must hug the title and
  // origin mark instead of drifting beside the variable-width timestamp / subtask column.
  const hasInlineDirection = Boolean(isConvRow && rowDisplay.directionBadge && isDirection);
  const hasInlineTitleMark = hasInlineOrigin || hasInlineDirection;
  // With an inline mark the title stays content-sized (`min-w-0`); below the 264px give-way the marks hide and the title
  // grows to fill the row so the right-hand timestamp / count column stays pinned to R0.
  const inlineTitleClass = hasInlineTitleMark ? "min-w-0 @max-[264px]:flex-1" : "flex-1";
  // a tab's name or a pane's code (#2, perf) after the title, not before it: the title is what a row is read by. A long
  // title no longer squeezes the name away (the owner, 2026-12-02): the name keeps its width up to 40% of the line,
  // truncated past that, and the title gives way. In stacked mode (#16898), the tab name sits on its own line above.
  const stackedTab = stackPrefix && prefix ? <span data-herdr-tab-line title={prefix} className={prefixClass}>{prefix}</span> : null;
  const after = !stackPrefix && prefix ? <span className={cx(prefixClass, "shrink-0")} style={{ maxWidth: "40%" }}>{prefix}</span> : null;
  // the title, or while it is renamed in place (#36309) the field in its place
  const named = (className: string) => editing
    ? <RowTitleEditor session={row} title={displayTitle} onDone={() => setEditing(false)} />
    : <span ref={titleRef} className={className}>{displayTitle}</span>;
  // one ref per key, so letting go takes out only this row's entry (keyedRefs)
  const regRow = useMemo(() => reg(k), [reg, k]);
  // words left unsent in its box, once you are not in it (#5568): in place of what it asks or did
  const draft = draftLine(useLeftDraft(`${given.machine_id}/${given.session_id}`));
  // a side session folded into it with a reply nobody has seen (#13299): named under the title while the row shows
  // Unread, read for the row while the hub's rollup or the held rows say there is one (HoldSides: kept while the hub still
  // counts it, so a side seen here does not drop the rows and bring the hub's count back for a moment)
  const sideWatch = showState && !s.assistant && to !== null;
  const hubUnread = sideWatch ? hubSides(given)?.unread ?? 0 : 0;
  const sidesUnread = useMemo(() => (sides ? unreadSides(sides) : undefined), [sides]);
  const holdSides = sideWatch && (hubUnread > 0 || (sidesUnread?.length ?? 0) > 0);
  const sideCount = sidesUnread ? sidesUnread.length : hubUnread;
  const sideLine = holdSides && st === "unread" && sideCount > 0;
  // only its sides are unread: what it did itself was seen, so its own last words do not stand under the green dot
  const sideOnly = sideLine && activityOf(ownSeen) !== "unread";
  const openSide = useCallback((side: Session, e: React.MouseEvent) => {
    if (!to || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
    rememberSessionRow(row);
    rememberSessionRow(side);
    askSide(row.machine_id, row.session_id, side.session_id);
    go(to)(e);
  }, [row, go, to]);
  const stateLine = showState && !s.assistant && !sideOnly ? rowLine(s, ix, awaiting, finished) : undefined;
  const quietState = s.view?.reason?.kind === "seen" || s.view?.reason?.kind === "not_running";
  const line = draft ?? (subline && quietState ? { text: subline } : stateLine ?? (subline ? { text: subline } : undefined));
  // ultracode on (#3428): the workflow mark in the AI colour right after the title; a row without it is drawn as before.
  // Not on an offline row: the node keeps the last value it saw after the process is gone, and a resume starts it off.
  const ultra = showState && ultracodeMarkShown(s);
  // its title renamed in place (#36309): a double-click on it with a mouse or trackpad, where renamesInPlace lets it.
  // The first click opened the row as any click does, so a single click waits for nothing; the second opens nothing
  const selection = useAgentSelection();
  const selecting = Boolean(selection?.active && showState && !row.assistant && !row.archived && !row.deleted && to !== null);
  const selected = selecting && selection!.isSelected(row);
  const rowOnMenu = selecting ? undefined : onMenu;
  const renames = (e: React.MouseEvent) => !selecting && e.detail > 1 && Boolean(onMenu) && hasFinePointer() && Boolean(titleRef.current?.contains(e.target as Node)) && renamesInPlace(row, displayTitle, preferTab);
  const RowTag = to && !editing ? "a" : "div";
  const inFill = useContext(InGroupFill);
  const linkProps = to ? {
    // the main chat as All Persona chats lists it: `/` would open the Start page in a new tab
    href: to.name === "persona" && !to.sid ? mainChatHref() : href(to),
    onPointerDown: (event: React.PointerEvent) => {
      if (!selecting && event.button === 0 && !active && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
        prefetchSessionItems(row.machine_id, row.session_id);
      }
    },
    onDoubleClick: (event: React.MouseEvent) => {
      if (renames(event)) setEditing(true);
    },
  } : {};
  const destination = to ? {
    onClick: (event: React.MouseEvent) => {
      if (selecting) {
        event.preventDefault();
        event.stopPropagation();
        selection!.toggle(row);
        return;
      }
      if (renames(event)) return event.preventDefault();
      const anchor = event.currentTarget as HTMLElement;
      if (hintAction && anchor.hasAttribute("data-derived-open")) {
        event.preventDefault();
        event.stopPropagation();
        hintAction.onOpen(anchor);
        return;
      }
      const plainClick = onRowClick && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey;
      const badgeTarget = (event.target as Element | null)?.closest?.("[data-subtask-badge]");
      if (badgeTarget && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
        const badgeKind = badgeTarget.getAttribute("data-subtask-badge");
        if (badgeKind === "deferred") {
          event.preventDefault();
          event.stopPropagation();
          const main = getState().assistant?.main;
          navigate({ name: "todos", view: "list", ...(main && row.session_id !== main ? { conversation: row.session_id } : {}) });
          return;
        }
        if (badgeKind === "running" || badgeKind === "starting") requestRunningTray(row.session_id);
      }
      rememberSessionRow(row);
      if (!row.assistant) recordSmartSessionFocus(row.machine_id, row.session_id);
      // While on Split Stage (/split), a plain click opens or focuses the session inside the active split pane
      // instead of kicking the user out of Split Stage (still running useGo's drawer-close callback on narrow screens);
      // Cmd/Ctrl/Shift+Click still opens the full single-chat page.
      if (
        !onRowClick &&
        row.machine_id &&
        row.session_id &&
        typeof window !== "undefined" &&
        isSplitStagePath(window.location.pathname)
      ) {
        go(to, () => {
          void import("../../../lib/split-stage").then((m) =>
            m.openInFocusedOrEmptySplitPane({
              mid: row.machine_id,
              sid: row.session_id,
              ...(row.assistant ? { assistant: true } : {}),
              ...(displayTitle ? { title: displayTitle } : {}),
            }),
          );
          return true;
        })(event);
        return;
      }
      go(to)(event);
      if (plainClick) onRowClick(row, anchor);
    },
  } : {};
  const placeFrom = !noNativeDrag && !selecting ? (movedLark ? "agents" : moveToAgents ? "chats" : null) : null;
  const canSplitDrag = !noNativeDrag && !selecting && Boolean(to && row.machine_id && row.session_id);
  const splitDragProps = canSplitDrag || placeFrom ? {
    draggable: true,
    ...(placeFrom ? { "data-placement-drag": placeFrom } : {}),
    onDragStart: (event: React.DragEvent) => {
      if (canSplitDrag) {
        startSplitDrag(
          {
            kind: "session",
            mid: row.machine_id,
            sid: row.session_id,
            ...(row.assistant ? { assistant: true } : {}),
            title: displayTitle,
          },
          event.dataTransfer,
        );
      }
      if (placeFrom) {
        startPlacementDrag(
          { sid: row.session_id, mid: row.machine_id, from: placeFrom, title: displayTitle },
          event.dataTransfer,
        );
      }
    },
    onDragEnd: () => {
      if (canSplitDrag) endSplitDrag();
      if (placeFrom) endPlacementDrag();
    },
  } : noNativeDrag ? { draggable: false } : {};
  // Keep the registered row actions beside the chat link so they can take focus independently.
  const secondaryHint = !editing && (
    (!isConvRow || rowDisplay.secondaryHints) && tail && (!showSubtaskBadge && (
      <span
        {...(hintAction && destination)}
        data-derived-open={hintAction ? "" : undefined}
        data-conversation-hint={compactChatHint || undefined}
        data-ui-placement={isConvRow ? NAV_CONVERSATION_ROW_SECONDARY_HINTS : undefined}
        role={hintAction ? "button" : undefined}
        tabIndex={hintAction ? 0 : undefined}
        aria-haspopup={hintAction ? "dialog" : undefined}
        aria-expanded={hintAction ? hintAction.open : undefined}
        aria-label={hintAction?.label}
        title={hintAction?.label}
        onKeyDown={hintAction ? (event) => {
          if (event.key !== "Enter" && event.key !== " ") return;
          event.preventDefault();
          // Keep keyboard activation visible to the sidebar's click-detail tracking.
          event.currentTarget.click();
        } : undefined}
        className={cx(
          hintFull ? "min-w-0 shrink-[20] truncate tabular-nums" : "max-w-[72px] min-w-6 shrink-[20] truncate",
          compactChatHint && "[@media(pointer:coarse)_and_(width<64rem)]:max-w-3/5 [@media(pointer:coarse)_and_(width<64rem)]:shrink-0",
          "text-submeta text-ink-3",
          hintAction && "ml-2 cursor-pointer rounded transition-colors hover:text-ink-2 focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent",
          hasUrgentTail ? (pendingCount === 0 ? urgentShift : undefined) : aside,
          asideItemsGiveWay,
        )}
      >
        {tail}
      </span>
    ))
  );
  const sourceMark = !editing && (
    source && source !== "terminal" && pendingCount === 0 && <SourceTag s={s} className={cx(linkedSource ? "ml-2" : aside, linkedSource && !endsInTime && urgentShift, asideItemsGiveWay)} />
  );
  const endTime = !editing && (
    endsInTime && <When at={s.updated_at} className={cx("min-w-6 shrink-0 whitespace-nowrap text-right text-submeta text-ink-3", linkedSource && "ml-2", aside, timeGiveWay)} />
  );
  const rowHover = sidebarRowHover(() => ({
    title: displayTitle, session: s, titleDetail: hideTitleDetail ? undefined : displayTitle !== title ? title : sessionTitleDetail(s, preferTab),
    draft, working: subtaskRunning, tab: associatedTab || structuralTabHint, directionId, subtask,
  }));
  const link = (
    <RowTag
      ref={unified ? undefined : regRow}
      // while its title is a field the row is not a link: pressing, dragging, holding, a right click or the pointer in
      // it does not open, move, menu or describe the row, and the keys stay in the field (a direction's row folds on ←, →)
      {...(editing ? { onKeyDown: (e: React.KeyboardEvent) => e.stopPropagation() } : {
        ...linkProps,
        ...destination,
        ...splitDragProps,
        "data-arrange-row": arrangeId,
        "data-group-row": groupRowId,
        // right click (at the pointer), the menu key and Shift+F10 (beside the row): the row's menu, the same as its ⋯
        ...(selecting
          ? { onKeyDown: (e: React.KeyboardEvent) => selection!.onRowKey?.(e, row) }
          : rowOnMenu ? contextMenuProps((at, el) => rowOnMenu(s, el, at, readSource)) : {}),
        onPointerEnter: rowHover.onPointerEnter,
        onPointerLeave: rowHover.onPointerLeave,
      })}
      role={selecting ? "checkbox" : undefined}
      aria-checked={selecting ? selected : undefined}
      aria-label={selecting ? displayTitle : undefined}
      data-agent-select-key={selecting ? `${row.machine_id}/${row.session_id}` : undefined}
      data-agent-selected={selecting ? String(selected) : undefined}
      // the row's outermost element carries its key (ui/motion.ts useReorderGlide): this link when nothing wraps it
      data-row-key={unified || rowOnMenu ? undefined : k}
      onMouseEnter={unified ? undefined : () => hover(k)}
      onFocus={editing ? undefined : (e: React.FocusEvent<HTMLElement>) => {
        if (!unified) hover(k);
        rowHover.onFocus(e);
      }}
      onBlur={editing ? undefined : (e: React.FocusEvent<HTMLElement>) => {
        if (!unified) hover(null);
        rowHover.onBlur(e);
      }}
      aria-current={!selecting && active ? "page" : undefined}
      aria-haspopup={!selecting && hasPopover ? "dialog" : undefined}
      aria-expanded={!selecting && hasPopover ? popoverOpen : undefined}
      // a touch screen: rows a finger can hit (44), and room at the end for the ⋯ that is always there; the open row
      // keeps its ⋯ too, so it has room for it
      className={cx(
        "relative z-10 flex w-full gap-2 rounded-row sidebar-row duration-150 active:scale-[0.98] [@media(pointer:coarse)]:min-h-11",
        selecting && "cursor-pointer select-none",
        // inside a group's fill the hover fill fades in (150 ms) with the press, instead of snapping
        inFill ? "transition-[background-color,transform]" : "transition-transform",
        unified ? (leading ? "pl-1" : "pl-0") : alignDirectionEnd ? "pl-2" : "px-2 sidebar-row-start",
        style === "list" ? "items-center" : "items-start py-1.5",
        style === "cards" && "rounded-[9px] pl-3.5 shadow-hairline",
        style === "cards" && !active && !selected && "bg-surface",
        selected && "bg-accent-tint ring-1 ring-inset ring-accent",
        !unified && !selected && active && CURRENT_ROW,
        !unified && inFill && !active && !selected && !rowOnMenu && "hover:bg-hover",
        // room for "N agents" and the ⋯ beside it (instead of the ⋯'s own)
        endRoom ? "pr-[108px] [@media(hover:none)]:pr-[120px]" : cx(
          !selecting && needsHoverClearance && "[@media(hover:hover)]:group-hover/row:pr-7 [@media(hover:hover)]:group-focus-within/row:pr-7",
          unified ? "pr-0" : alignDirectionEnd && "sidebar-direction-end",
          !unified && rowOnMenu && "[@media(hover:none)]:pr-11",
        ),
      )}
    >
      {selecting && selection!.checkBox?.(selected, style !== "list")}
      {/* the coding Agent's bare colored mark + bottom-right cutout hosting engine badge, before its state */}
      {/* an Agent's row is one line, as the phone's Compact List: its coding agent's mark, its state, the title, then the
          time; a row without the agent's mark keeps the state in its own slot at the start */}
      {style === "cards" && <span aria-hidden className="absolute inset-y-2 left-1 w-1 rounded-full" style={{ background: STRIPE[stripeOf(st, phase, leadActive)] }} />}
      {rpgIcons && role && !thin && (
        <rpgIcons.RpgRoleIcon role={role} size={20} slot orbit={roleOrbit} orbitBackground={roleOrbitBackground} status={roleStatusBadge} />
      )}
      {style === "avatar" ? (
        <span className="relative mt-0.5 flex shrink-0">
          {rpgIcons && role ? <rpgIcons.RpgRoleIcon role={role} size={28} /> : <CodingAgentAvatar session={s} size={28} markSize={26} ring="canvas" />}
          <span className="absolute -top-1 -left-1 flex rounded-full bg-canvas p-px">{stateMark}</span>
        </span>
      ) : thin ? (
        <>
          {rpgIcons && role ? (
            <rpgIcons.RpgRoleIcon role={role} size={18} slot={alignDirectionEnd} orbit={alignDirectionEnd && roleOrbit} orbitBackground={alignDirectionEnd && roleOrbitBackground} status={alignDirectionEnd ? roleStatusBadge : undefined} />
          ) : (
            <CodingAgentAvatar session={s} size={16} markSize={15} ring="canvas" />
          )}
          {/* the state right after the agent's mark, before the title (the phone's row, Mail's unread dot): read down
              the left edge, and never under the ⋯. Nothing to do is the grey dot; an Agent waiting on your reply is grey
              here too and says "Awaiting reply" in green at the row's end, as the phone does, so it never reads as unread */}
          {!combinedRoleAvatar && <span className="flex size-3.5 shrink-0 items-center justify-center">{stateMark}</span>}
        </>
      ) : chatRow ? (
        // a Persona chat's row shares the 20×20 leading slot with Main chat's 20px avatar so dot centers and titles align.
        !combinedRoleAvatar && <span className="flex size-5 shrink-0 items-center justify-center">{result ? <UnseenResultMark /> : st === "working" || unseen || leadActive ? stateMark : <StatusMark state={actionableError ? "error" : st === "needs_you" ? "needs_you" : "idle"} />}</span>
      ) : (
        !combinedRoleAvatar && <span className="flex size-5 shrink-0 items-center justify-center">{showState || st === "working" || unseen || leadActive ? stateMark : <Icon name={icon} size={12} className="text-ink-3" />}</span>
      )}
      {/* with the mark, the title sits in the column whether a second line shows or not: the same element through a
          workflow's start and end, so the mark does not fade in again */}
      {holdSides && <HoldSides mid={row.machine_id} sid={row.session_id} total={row.children?.total} />}
      {ultra || detail.length > 0 || stall || undelivered || style !== "list" || (thin && subline) || !thin && (workflow || line || sideLine || childLine || plan) ? (
        <span className={cx("flex flex-col", inlineTitleClass, titleMin, titleFirst)}>
          {stackedTab}
          {ultra ? (
            <span className="flex min-w-0 items-center gap-1">
              {named(cx("min-w-0 truncate text-[13px]", active ? "font-medium text-ink" : "text-ink-2", st === "unread" && !active && !usageLimitLabel(s) && "font-medium text-ink"))}
              <UltraMark size={10} />
              {after}
            </span>
          ) : (
            <span className="flex min-w-0 items-baseline gap-1.5">
              {named(cx("min-w-0 truncate text-[13px]", active ? "font-medium text-ink" : st === "offline" ? "text-ink-3" : "text-ink", (st === "unread" && !usageLimitLabel(s) || st === "needs_you") && !active && "font-medium text-ink"))}
              {after}
            </span>
          )}
          {/* Two lines and State cards: one line of what it last said; Avatar: two, then where it runs */}
          {preview && <span className={cx("text-submeta leading-4 text-ink-3", style === "avatar" ? "line-clamp-2" : "truncate")}>{preview}</span>}
          {style === "avatar" && (s.space_name || s.cwd) && <span className="truncate text-submeta leading-4 text-ink-3">{spaceLabel(s) || baseName(s.cwd)}</span>}
          {/* one line per Agent: what it said, a question's lead, side sessions and sub-agents are in its hover card; what
              went wrong (a stall, an undelivered message) and the details asked for in Settings still show */}
          {/* a one-line row keeps only a line its list asks for (Highlights' reason) */}
          {(!thin || subline) && line && <SecondLine line={line} draft={!!draft} />}
          {!thin && sideLine && <SideUnreadLine sides={sidesUnread} count={sideCount} open={openSide} />}
          {!thin && rollup && childLine && (
            <span
              data-children-line={rollup.kind}
              role={to ? "link" : undefined}
              tabIndex={to ? 0 : undefined}
              title={`${childLine} · ${t("chat-chatview.session_overview")}`}
              onClick={to ? openSubagents : undefined}
              onKeyDown={to ? (e) => {
                if (e.key !== "Enter") return;
                e.preventDefault();
                e.stopPropagation();
                e.currentTarget.click();
              } : undefined}
              className={cx(
                "flex h-4 w-fit max-w-full min-w-0 items-center gap-1 rounded-[4px] text-submeta leading-4 whitespace-nowrap",
                rollup.kind === "needs_you" ? "font-medium text-status-needs-ink" : "text-ink-3",
                to && "cursor-pointer hover:text-ink focus-visible:text-ink",
              )}
            >
              {rollup.kind === "needs_you"
                ? <Icon name="agent" size={10} stroke={2.2} className="shrink-0" />
                : <StatusMark state="working" size="sm" label={false} />}
              <span className="truncate tabular-nums">{childLine}</span>
            </span>
          )}
          {stall && (
            <span data-bg-stalled title={stall.title} className="flex h-4 min-w-0 items-center gap-1 text-submeta leading-4 text-ink-3">
              <Icon name="clock" size={10} stroke={2.2} className="shrink-0" />
              <span className="truncate">{stall.text}</span>
            </span>
          )}
          {undelivered && (
            <span data-undelivered-line={undelivered.expired ? "expired" : "waiting"} role={undelivered.expired ? "alert" : "status"} title={undelivered.text}
              className={cx("flex h-4 min-w-0 items-center gap-1 text-submeta leading-4", undelivered.expired ? "font-medium text-red" : "text-orange")}>
              <Icon name={undelivered.expired ? "warning" : "clock"} size={10} stroke={2.2} className="shrink-0" />
              <span className="truncate tabular-nums">{undelivered.text}</span>
            </span>
          )}
          {!thin && plan && (
            <span data-plan-line title={planLabel(s)} aria-label={planLabel(s)} className="flex h-4 min-w-0 items-center gap-1 text-[11px] leading-4 text-ink-3">
              <Icon name="list" size={10} stroke={2.2} className="shrink-0" />
              <span className="truncate tabular-nums">{plan}</span>
            </span>
          )}
          {/* one line high: a piece that does not fit wraps out of sight instead of squeezing the others */}
          {!thin && workflow && (
            <span data-workflow-line title={workflowTitle} aria-label={workflowTitle} className="flex h-4 min-w-0 items-center gap-1 text-[11px] leading-4 text-ai">
              <Icon name="workflow" size={10} stroke={2.2} className="shrink-0" />
              {/* its count rolls to the new one (#3434); the name and phase fade in when they change */}
              <span className="truncate tabular-nums"><Rolling value={workflow} /></span>
            </span>
          )}
          {detail.length > 0 && <span className="flex h-4 min-w-0 flex-wrap gap-x-1 overflow-hidden whitespace-nowrap text-submeta leading-4 text-ink-3">
            {detail.map((d, i) => (
              <span key={i} title={d.title} className={cx("flex shrink-0 items-center gap-1 tabular-nums", d.danger ? "font-medium text-orange" : d.warn && "font-medium text-orange")}>
                {i > 0 && <span aria-hidden="true">·</span>}
                {d.usage && <ContextUsageBar usage={d.usage} className="h-1 w-5" />}
                {d.text}
              </span>
            ))}
          </span>}
        </span>
      ) : keepTrailing ? (
        // a lead's name reads as a row, even with nothing second to say. Drawn here, in place of the plain title,
        // so the name shows once (it was drawn twice, "Per… Per…"). An unread reply or own needs-you state takes the Agent rows' emphasis weight (#13425)
        named(cx(inlineTitleClass, "truncate text-meta", titleMin, titleFirst, active || unread || st === "needs_you" ? "font-medium text-ink" : "text-ink-2"))
      ) : after ? (
        <span className={cx("flex items-baseline gap-1.5", inlineTitleClass, titleMin, titleFirst)}>
          {named(cx("min-w-0 truncate text-meta", active ? "font-medium text-ink" : st === "offline" ? "text-ink-3" : "text-ink", ((st === "unread" && !usageLimitLabel(s)) || st === "needs_you") && !active && "font-medium text-ink"))}
          {after}
        </span>
      ) : stackedTab ? (
        <span className={cx("flex flex-col", inlineTitleClass, titleMin, titleFirst)}>
          {stackedTab}
          {named(cx("min-w-0 truncate text-meta", active ? "font-medium text-ink" : st === "offline" ? "text-ink-3" : "text-ink", ((st === "unread" && !usageLimitLabel(s)) || st === "needs_you") && !active && "font-medium text-ink"))}
        </span>
      ) : (
        named(cx(inlineTitleClass, "truncate text-meta", titleMin, titleFirst, active ? "font-medium text-ink" : st === "offline" ? "text-ink-3" : "text-ink", ((st === "unread" && !usageLimitLabel(s)) || st === "needs_you") && !active && "font-medium text-ink"))
      )}
      {/* while the title is a field (#36309) it has the row's room up to the ⋯: what follows the title steps aside until it is done */}
      {!editing && (
        <>
          {(!isConvRow || rowDisplay.originMark) && origin && (
            <OriginMark
              origin={origin}
              size={isConvRow ? 14 : 16}
              placementId={NAV_CONVERSATION_ROW_ORIGIN}
              className={cx(
                isConvRow ? "-ml-1" : aside,
                // Only the last inline title mark owns the auto right margin; with the direction mark present it takes over.
                isConvRow && !hasInlineDirection && "mr-auto",
                asideItemsGiveWay,
              )}
              session={s}
            />
          )}
          {hasInlineDirection && (
            <span
              data-direction-indicator=""
              data-ui-placement={NAV_CONVERSATION_ROW_DIRECTION_BADGE}
              title={t("sidebar.direction_badge")}
              aria-label={t("sidebar.direction_badge")}
              className={cx("inline-flex shrink-0 items-center text-ink-3", "-ml-1 mr-auto", asideItemsGiveWay)}
            >
              <Icon name="target" size={11} stroke={1.9} />
            </span>
          )}
          {host && <span className={cx("shrink-0 rounded bg-hover px-1 text-[10px] leading-4 text-ink-3", aside, asideItemsGiveWay)}>{host}</span>}
          {showState && !s.assistant && isSessionHidden(s) && (
            <span data-hidden-session-tag="" title={t("sidebar.hidden_session_tag")} className={cx("shrink-0 rounded bg-hover px-1 text-[10px] leading-4 text-ink-3", aside, asideItemsGiveWay)}>
              {t("sidebar.hidden_session_tag")}
            </span>
          )}
          {isConvRow
            ? renderConversationTodoTag({
                rowDisplay, todo: showTodoTag && !thin ? s.todo : undefined, className: cx(aside, asideItemsGiveWay),
              })
            : renderConversationRowDecorations({
                rowDisplay, isDirection, todo: showTodoTag && !thin ? s.todo : undefined, className: cx(aside, asideItemsGiveWay),
              })}
          {(!isConvRow || rowDisplay.secondaryHints) && pinned && <Icon name="pin" size={10} stroke={2} className={cx("shrink-0 text-ink-3", aside, asideItemsGiveWay)} />}
          {(!isConvRow || rowDisplay.machineBadge) && execMachine && (
            <span
              {...conversationMachineProps(s, execMachine, cx(aside, capsuleGiveWay))}
              data-ui-placement={NAV_CONVERSATION_ROW_MACHINE}
            >
              {execMachine}
            </span>
          )}
          {/* Conversation subtask status pill (scheme A): blue "Needs you N" is the one strong accent; background
              running is neutral --field/--ink-2 with the arc/ring mark; briefing-held Can wait is a quiet clock; To
              verify is calm text. Each carries the same words as title/aria-label. */}
          {showSubtaskBadge && subtask && (
            <span
              data-ui-placement={NAV_CONVERSATION_ROW_SECONDARY_HINTS}
              className={cx("inline-flex shrink-0 items-center gap-1", pendingCount === 0 && urgentShift)}
            >
              {subtaskNeedsBadge && (
                <span
                  data-subtask-badge="needs_you"
                  className="inline-flex h-5 min-w-5 shrink-0 items-center justify-center whitespace-nowrap rounded-full bg-status-needs/12 px-1.5 text-submeta font-semibold leading-none text-status-needs-ink tabular-nums"
                >
                  {t("sidebar.leader_needs_you", { count: subtask.needsYou })}
                </span>
              )}
              {runningBadge}
              {deferredBadge}
              {subtaskVerifyBadge && (
                <span
                  data-subtask-badge="user_check"
                  title={t("sidebar.leader_user_check", { count: subtask.userCheck })}
                  className="shrink-0 whitespace-nowrap text-submeta text-ink-3 tabular-nums"
                >
                  {" · "}{t("sidebar.leader_user_check", { count: subtask.userCheck })}
                </span>
              )}
            </span>
          )}
          {!hintAction && secondaryHint}
          {/* the row's end says one thing (S-D4): what waits on you when something does (a count, or Awaiting reply, its mark the
              same green), else when it last moved, by the one time rule (<When>, DESIGN_SYSTEM.md "5.8 Times": "Just now",
              minutes, hours within today, the date before it; the exact time on hover), as the phone's list does;
              a Lark group or desktop app keeps its mark, which opens where it came from, while a terminal (most rows) needs none */}
          {!linkedSource && sourceMark}
          {thin && awaiting && pendingCount === 0 && <span className={cx("shrink-0 whitespace-nowrap text-submeta font-medium text-green", aside, asideItemsGiveWay)}>{stateName("awaits_reply")}</span>}
          {!linkedSource && endTime}
          {!chatRow && result ? (
            <span className={cx("inline-flex shrink-0 items-center gap-1", urgentShift)}>
              <UnseenResultMark small />
              {pendingBadge}
            </span>
          ) : pendingBadge}
          {/* Pure right-aligned timestamp column at R0 without fixed flex-basis gaps; min-w-6 clears the hover ⋯ button cleanly. */}
          {rowDisplay.timestamp && chatRow && !tail && s.updated_at && (!showSubtaskBadge && (pendingCount === 0 && (
            <When
              at={s.updated_at}
              placementId={NAV_CONVERSATION_ROW_TIMESTAMP}
              className={cx(
                "min-w-6 shrink-[20] truncate whitespace-nowrap text-right text-submeta text-ink-3 [@media(pointer:coarse)_and_(width<64rem)]:hidden",
                aside,
                timeGiveWay,
              )}
            />
          )))}
        </>
      )}
    </RowTag>
  );
  // Desktop hover/focus fades ⋯ in over R0 transparently (no double-alpha scrim over the row highlight);
  // timestamps fade to opacity-0 while holding >=24px clearance, and touch devices keep ⋯ visible with safe padding.
  const menuOverlay = onMenu ? (
    <span
      data-row-more-overlay
      className={cx(
        "pointer-events-none absolute inset-y-0 right-0 z-20 flex items-center rounded-r-row pr-2 opacity-0 transition-opacity duration-150 motion-reduce:transition-none group-hover/row:pointer-events-auto group-hover/row:opacity-100 group-focus-within/row:pointer-events-auto group-focus-within/row:opacity-100 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:pr-0 [@media(hover:none)]:opacity-100",
        selecting && "hidden",
      )}
    >
      <button
        type="button"
        aria-label={menuLabel}
        aria-haspopup="menu"
        title={t("sidebar.more")}
        tabIndex={-1}
        onClick={(e) => {
          const box = e.currentTarget.closest<HTMLElement>(".group\\/row") ?? e.currentTarget;
          onMenu(s, box, undefined, readSource);
        }}
        className={cx(
          "flex size-6 items-center justify-center rounded-chip text-ink-3 hover:text-ink [@media(hover:none)]:size-11 [@media(hover:none)]:bg-transparent",
          active ? "hover:bg-hover" : "hover:bg-hover-2",
        )}
      >
        <Icon name="more" size={14} />
      </button>
    </span>
  ) : null;
  if (unified) {
    return (
      <div
        ref={regRow}
        data-row-key={k}
        data-row-active={active ? "" : undefined}
        data-conv-leading={leading ? "" : undefined}
        data-sidebar-trailing={keepTrailing ? (onMenu ? "menu" : "plain") : undefined}
        onMouseEnter={() => hover(k)}
        onFocus={() => hover(k)}
        onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) hover(null); }}
        className={cx(
          "group/row relative z-10 flex items-center rounded-row sidebar-row-start pr-2",
          !leading && "w-full",
          onMenu && !selecting && "[@media(hover:none)]:pr-11",
          active && CURRENT_ROW,
          inFill && "transition-colors",
          inFill && !active && "hover:bg-hover",
        )}
      >
        {leading}
        <span className="min-w-0 flex-1">{link}</span>
        {hintAction && secondaryHint}
        {linkedSource && sourceMark}
        {linkedSource && endTime}
        {menuOverlay}
      </div>
    );
  }
  if (!onMenu) return link;
  return (
    <div
      data-row-key={k}
      data-row-active={active ? "" : undefined}
      className={cx("group/row relative rounded-row", inFill && "transition-colors", inFill && !active && "hover:bg-hover")}
    >
      {link}
      {menuOverlay}
    </div>
  );
}, sameProps);

// Personal agents: the Lark gateway's personal agents with a view menu (group / sort / show), a search field, pins and custom
// sections — the prefs live on the hub so iOS sees the same pins.
const PersonalAgentMenu = lazy(() => import("../../PersonalAgentMenu"));

// memoized: its props are stable (reg, hover, go) or a string, and it reads the agents from their own store, so a
// sessions push does not reach it
const personalIdentity = (s: AgentSession) => s.id;
export const PersonalAgents = memo(function PersonalAgents(props: { reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const pageable = useStore((s) => s.features.includes(SESSIONS_LIST_FEATURE));
  const { sessions, loaded: answered, sources: listed } = useAgentList();
  const sources = readySources(listed); // one source that is not set up hides only itself (#50239)
  const chunk = usePagedListChunk(pageable && answered && Boolean(sources?.length));
  const bots = sessions.some((s) => s.bot), parts = useBotParts(bots);
  const bounded = pageable && chunk === "in";
  const loaded = answered && !(pageable && chunk === "coming") && !(bots && parts === "coming"); // the section comes with its rows
  // Keep the subscription mounted while hidden so setup changes can reveal the section without a reload.
  if (!loaded || !sources?.length || sources.some((s) => !s.enabled || ["missing", "disabled", "no_accounts"].includes(s.setup ?? "") || s.accounts?.length === 0)) return null;
  return bounded ? <BoundedPersonalAgents {...props} /> : <LegacyPersonalAgents {...props} />;
});

const noteBotRows = (rows: readonly AgentSession[]) => botNews({ rows });
function BoundedPersonalAgents({ reg, hover, activeKey, go }: { reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const locateCtx = useSidebarLocateContext();
  const prefs = useAgentPrefs();
  const [rowMenu, setRowMenu] = useState<{ s: AgentSession; el: HTMLElement } | null>(null);
  const onMenu = useCallback((s: AgentSession, el: HTMLElement) => setRowMenu({ s, el }), []);
  const page = useSyncExternalStore(personalSessions.subscribe, personalSessions.getSnapshot, personalSessions.getSnapshot);
  const going = useGoingIds();
  const hasRow = useCallback((key: string) => page.loaded && page.rows.some((s) => !going.has(s.id) && agentRowOpen(s, key)), [page.loaded, page.rows, going]);
  const hasRowRef = useRef(hasRow);
  hasRowRef.current = hasRow;
  const registerFallback = locateCtx.registerFallback;
  useEffect(() => registerFallback?.((key) => hasRowRef.current(key)), [registerFallback]);
  useEffect(() => () => setPersonalAgentsFilteredIds(null), []);
  const locateBotKey = locateCtx.request ? botChatKey(locateCtx.request.key) : null;
  const locatingBot = Boolean(locateBotKey && hasRow(locateBotKey));
  const [folded, toggle] = useFolded("personal-agents", false, { holds: activeKey.startsWith("a:") || locatingBot });
  const accounts = useAccountGroups();
  // the list's own order, again when the pins change: a pin moves its row at once, without a read
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const order = useCallback((a: AgentSession, b: AgentSession) => personalOrder(a, b), [prefs.pins]);
  if (!page.loaded || !page.rows.some((s) => !going.has(s.id))) return null;
  const isOpen = (s: AgentSession) => agentRowOpen(s, locateBotKey ?? activeKey);
  return <Section top title={t("sidebar.personal_agents")} folded={folded} onToggle={toggle} right={<GroupCount n={page.total} label={t("sidebar.agent_count", { count: page.total })} />}>
    {!folded && <PagedSessionList root={personalSessions} path="/agents/sessions" identity={personalIdentity} compare={personalOrder} order={order} needsYou={botWaits} noteRows={noteBotRows} expand={personalLines} event="agents" personal label={accounts.label} accountMark={accounts.accountMark} isOpen={isOpen} locating={locatingBot} onVisibleRows={setPersonalAgentsFilteredIds}
      renderRow={(s) => (going.has(s.id) ? null : <AgentRow s={s} reg={reg} hover={hover} active={agentRowOpen(s, activeKey)} go={go} pinned={prefs.pins.includes(s.id)} onMenu={onMenu} />)} />}
    {rowMenu && <Suspense fallback={null}><PersonalAgentMenu anchor={rowMenu.el} onClose={() => setRowMenu(null)} prefs={prefs} session={rowMenu.s} /></Suspense>}
  </Section>;
}

const LegacyPersonalAgents = memo(function LegacyPersonalAgents({ reg, hover, activeKey, go }: { reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const locateCtx = useSidebarLocateContext();
  const { sessions: listed, loaded, error } = useAgentList();
  // a row removed here leaves at once, before the hub's re-pull
  const going = useGoingIds();
  const sessions = useMemo(() => (going.size ? listed.filter((s) => !going.has(s.id)) : listed), [listed, going]);
  const [retrying, setRetrying] = useState(false);
  const retry = async () => {
    if (retrying) return;
    setRetrying(true);
    try {
      await refreshAgentSessions();
    } finally {
      setRetrying(false);
    }
  };
  const prefs = useAgentPrefs();
  const [q, setQState] = useState("");
  const setQ = useCallback((next: string) => {
    setPersonalAgentsQuery(next);
    setQState(next);
  }, []);
  useEffect(() => () => setPersonalAgentsQuery(""), []);
  const [searching, setSearching] = useState(false);
  const [all, setAll] = useState<Record<string, boolean>>({});
  const groups = useMemo(() => (loaded && sessions.length ? arrangeSessions(sessions, prefs, q) : []), [loaded, sessions, prefs, q]);
  const hasRow = useCallback((key: string) => groups.some((g) => g.sessions.some((s) => agentRowOpen(s, key))), [groups]);
  const hasRowRef = useRef(hasRow);
  hasRowRef.current = hasRow;
  const registerFallback = locateCtx.registerFallback;
  useEffect(() => registerFallback?.((key) => hasRowRef.current(key)), [registerFallback]);
  const locateBotKey = locateCtx.request ? botChatKey(locateCtx.request.key) : null;
  const locatingBot = Boolean(locateBotKey && hasRow(locateBotKey));
  const [folded, toggle] = useFolded("personal-agents", false, { holds: activeKey.startsWith("a:") || locatingBot });
  const menu = useMenu();
  const [rowMenu, setRowMenu] = useState<{ s: AgentSession; el: HTMLElement } | null>(null);
  // the same function on every render, so the memoized rows skip a re-render
  const onRowMenu = useCallback((s: AgentSession, el: HTMLElement) => setRowMenu({ s, el }), []);
  if (!loaded || !sessions.length) return null;
  const unread = totalUnread(sessions);
  const providers = [...new Set(sessions.map((s) => s.provider))];
  const filtered = !isDefaultView(prefs) || !!q;
  const sectionOf = (key: string) => (key.startsWith("sec:") ? key.slice(4) : "");
  return (
    <Section
      top
      title={t("sidebar.personal_agents")}
      folded={folded}
      onToggle={toggle}
      right={
        <>
          {unread ? <span title={t("sidebar.unread_messages_count", { count: unread })} className="flex h-4 min-w-4 items-center justify-center rounded-full bg-accent-tint px-1 text-[10px] font-semibold text-accent-ink tabular-nums"><span aria-hidden>{unread}</span><span className="sr-only">{t("sidebar.unread_messages_count", { count: unread })}</span></span> : sessions.length > 0 && <GroupCount n={sessions.length} label={t("sidebar.agent_count", { count: sessions.length })} />}
          <button type="button" title={t("sidebar.search_personal")} aria-label={t("sidebar.search_personal")} onClick={() => setSearching((x) => !x || !!q)} className={cx("touch-hit relative z-10 flex size-5 items-center justify-center rounded-[5px] text-ink-3 hover:bg-hover hover:text-ink-2", (searching || q) && "text-ink-2")}>
            <Icon name="search" size={12} />
          </button>
          <button
            type="button"
            title={t("sidebar.filter_sort")}
            aria-label={t("sidebar.filter_sort")}
            aria-haspopup="menu"
            onClick={menu.open}
            className={cx("touch-hit relative z-10 flex size-5 items-center justify-center rounded-[5px] hover:bg-hover hover:text-ink-2", filtered ? "text-accent" : "text-ink-3", menu.anchor && "bg-hover")}
          >
            <Icon name="filter" size={12} />
          </button>
          {menu.anchor && <Suspense fallback={null}><PersonalAgentMenu anchor={menu.anchor} onClose={menu.close} prefs={prefs} providers={providers} /></Suspense>}
        </>
      }
    >
      {error && <div className="relative z-10 px-2 py-1">
        <p role="alert" className="text-[12px] break-words text-red">{t("sidebar.personal_failed", { reason: error })}</p>
        <button type="button" disabled={retrying} onClick={() => void retry()} className="touch-hit mt-1 rounded-control px-2 py-1 text-xs leading-normal whitespace-nowrap text-accent-ink hover:bg-hover disabled:cursor-wait disabled:opacity-50">
          {t(retrying ? "sidebar.loading" : "sidebar.retry")}
        </button>
      </div>}
      {(searching || q) && (
        <input
          autoFocus
          value={q}
          onChange={(e) => setQ(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape" && !e.defaultPrevented && !composing(e.nativeEvent)) {
              e.preventDefault();
              e.stopPropagation();
              setQ("");
              setSearching(false);
            }
          }}
          placeholder={t("sidebar.search_personal")}
          className="relative z-10 mx-1 mb-1 h-7 rounded-control bg-inset px-2 text-[12px] text-ink shadow-hairline outline-none placeholder:text-ink-3"
        />
      )}
      {loaded && !error && !groups.length && <p className={NOTE}>{t("sidebar.no_match")}</p>}
      {groups.map((g) => {
        const more = !q && !(all[g.key] ?? g.key === "needs_you") && g.key !== "pinned" && g.sessions.length > 5;
        const isOpen = (s: AgentSession) => agentRowOpen(s, locateBotKey ?? activeKey);
        const rows = more ? firstAndCurrent(g.sessions, 5, isOpen) : g.sessions;
        const sec = sectionOf(g.key);
        return (
          <div key={g.key} className="flex flex-col gap-px">
            {g.label && (groups.length > 1 || g.key === "pinned" || sec) && (
              <div className="group/g flex items-center gap-1.5 px-2 pt-1.5 pb-0.5 text-[11px] text-ink-3">
                {g.key === "pinned" && <Icon name="pin" size={10} />}
                <span className="min-w-0 flex-1 truncate">{g.label}</span>
                {g.unread > 0 && <span className="tabular-nums text-accent-ink">{g.unread}</span>}
                {sec && (
                  <button type="button" title={t("sidebar.delete_group")} aria-label={t("sidebar.delete_group_named", { name: g.label })} onClick={() => void askConfirm({ title: t("sidebar.delete_group_title"), message: t("sidebar.delete_group_confirm", { name: g.label }), confirmLabel: t("sidebar.delete_group"), destructive: true }).then((ok) => ok && updateAgentPrefs((x) => removeSection(x, sec)))} className="relative z-10 opacity-0 group-hover/g:opacity-100 hover:text-ink-2">
                    <Icon name="x" size={10} />
                  </button>
                )}
              </div>
            )}
            {rows.flatMap(personalLines).map((s) => (
              <AgentRow key={s.id} s={s} reg={reg} hover={hover} active={isOpen(s)} go={go} pinned={prefs.pins.includes(s.id)} onMenu={onRowMenu} />
            ))}
            {g.sessions.length > 5 && !q && g.key !== "pinned" && (
              <button type="button" onClick={() => setAll((x) => ({ ...x, [g.key]: !(x[g.key] ?? g.key === "needs_you") }))} className="relative z-10 w-full rounded-row px-2 py-1 text-left text-[12px] text-ink-3 hover:text-ink-2">
                {more ? t("sidebar.show_more", { count: g.sessions.length - rows.length }) : t("sidebar.show_less")}
              </button>
            )}
          </div>
        );
      })}
      {rowMenu && <Suspense fallback={null}><PersonalAgentMenu anchor={rowMenu.el} onClose={() => setRowMenu(null)} prefs={prefs} session={rowMenu.s} /></Suspense>}
    </Section>
  );
});

// memoized (props by identity: `s` is kept while the agent is unchanged, the functions are stable)
export const AgentRow = memo(function AgentRow({ s, reg, hover, active, go, pinned, onMenu }: { s: AgentSession; reg: RegFn; hover: (k: string | null) => void; active: boolean; go: GoFn; pinned: boolean; onMenu: (s: AgentSession, el: HTMLElement) => void }) {
  const k = `a:${s.id}`;
  // a bot whose chat the hub names opens that chat (#41197), which may have a row of its own in the Agents list
  const to = agentRoute(s);
  const chat = to.name === "session" ? to : undefined;
  const chatKey = chat && !s.question && sessionRowKey(chat.mid, chat.sid);
  // one ref for the row's life, so a re-render does not let go of it and register it again (useGlide's reg)
  const regRow = useMemo(() => {
    const row = reg(k), asChat = chatKey && reg(botRowKey(chatKey));
    return asChat ? (el: HTMLElement | null) => { row(el); asChat(el); } : row;
  }, [reg, k, chatKey]);
  const alongToChat = () => {
    if (chat && chatKey) {
      takeDraftAlong(s.id, chat);
      holdSidebarScroll(chatKey); // the sidebar stays as it is under the pointer
    }
    return noRoute(s); // the row's route opens as any other's
  };
  const rowDisplay = useConversationRowDisplay();
  const unread = s.unreadCount > 0;
  const title = s.title || t("lib-format.untitled_session");
  return (
    // a question's line has an id of this page's own: the menu's pin, group and removal are the bot's, on its row
    <div className="group/row relative" onContextMenu={s.question ? undefined : (e) => {
      e.preventDefault();
      onMenu(s, e.currentTarget);
    }}>
      <a
        ref={regRow}
        href={noRoute(s) ? undefined : href(to)}
        aria-disabled={noRoute(s) || undefined}
        onPointerDown={chat && ((e) => {
          if (e.button === 0 && !active && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey) prefetchSessionItems(chat.mid, chat.sid);
        })}
        onClick={go(to, alongToChat)}
        {...sidebarRowHover(() => ({ title, agent: s }))}
        onMouseEnter={() => hover(k)}
        onFocus={() => hover(k)}
        onBlur={() => hover(null)}
        aria-current={active ? "page" : undefined}
        className={cx(NAV_ROW_CLASS, "transition-transform duration-100 active:scale-[0.98]", !s.question && "[@media(hover:none)]:pr-11", active && cx(CURRENT_ROW, "pr-7"))}
      >
        {s.bot ? <BotRow s={s} open={active} ring="canvas" line={rowDisplay.secondaryHints} time={rowDisplay.timestamp} placementId={NAV_CONVERSATION_ROW_SECONDARY_HINTS} timePlacementId={NAV_CONVERSATION_ROW_TIMESTAMP} /> : (
          <>
            <AgentAvatar s={s} size={16} />
            <span className={cx("min-w-0 flex-1 truncate text-[13px]", active || unread ? "font-medium text-ink" : "text-ink-2")}>{title}</span>
            {unread && <span className={cx("flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full bg-field px-1 text-[10px] font-semibold text-ink-2 tabular-nums", !active && "group-hover/row:invisible")}>{s.unreadCount}</span>}
          </>
        )}
      </a>
      {!s.question && <button
        type="button"
        title={pinned ? t("sidebar.unpin") : t("sidebar.pin")}
        aria-label={pinned ? t("sidebar.unpin") : t("sidebar.pin")}
        onClick={() => updateAgentPrefs((x) => togglePin(x, s.id))}
        className={cx("absolute top-1/2 right-1 z-20 flex size-5 -translate-y-1/2 items-center justify-center rounded-[5px] hover:bg-hover group-hover/row:opacity-100 focus-visible:opacity-100 [@media(hover:none)]:hidden", active ? "opacity-100" : "opacity-0", pinned ? "text-accent" : "text-ink-3")}
      >
        <Icon name="pin" size={11} />
      </button>}
      {/* a touch screen has no hover pin and no right click: the row's menu ("Pin" is in it) behind a ⋯ that stays */}
      {!s.question && <button
        type="button"
        aria-label={t("sidebar.personal_actions")}
        aria-haspopup="menu"
        title={t("sidebar.more")}
        onClick={(e) => onMenu(s, e.currentTarget.parentElement ?? e.currentTarget)}
        className="absolute top-1/2 right-0 z-20 hidden size-11 -translate-y-1/2 items-center justify-center text-ink-3 [@media(hover:none)]:flex"
      >
        <Icon name="more" size={14} />
      </button>}
    </div>
  );
});
