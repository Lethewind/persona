import { pendingPlanCounts } from "../../../lib/pending-plan-counts";
import { loadFeed, useFeed } from "../../../lib/feed";
import { arrangePageList, SidebarPageList } from "../../SidebarPageList";
import { SidebarRowDisplayButton } from "../../SidebarDisplayControls";
import { storedValue, storeValue } from "../../../lib/compatibility";
// Beautiful UI's Sidebar Nav: workspace row, quick search, sections, one gliding highlight. Persona's main conversation
// is the first entry (the app opens on the assistant); a new conversation and a new agent are the "+" of their sections (#1239).
import { lazy, memo, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { t } from "../../../i18n";
import { NARROW, useMedia } from "../../../lib/viewport";
import { reportBoundary } from "../../../lib/error-hook";
import { isChunkError } from "../../PageBoundary";
import { isBotmux } from "../../../lib/agent-filter";
import { useBotmuxHidden } from "../../../lib/agents-display";
import { agentKey } from "../../../lib/pins";
import { machineWithHub } from "../../../lib/mesh";
import { activityOf, baseName, sessionTitle } from "../../../lib/format";
import { cardState } from "../../../lib/card-focus";
import { firstAndCurrent } from "../../../lib/persona-nav";
import { autoOrigin, isContinuation, recentConversations } from "../../../lib/conversation-origins";
import { useTaskChatFallback } from "../../../lib/task-chat-origins";
import { conversationGroups, groupConversations, useGroupPreview, withPendingTags } from "../../../lib/conversation-groups";
import { groupProfileCurrent } from "../../../lib/conversation-groups-scope";
import { isBackgroundSupervisor } from "../../../lib/background-supervisor";
import { useRecentCount } from "../../../lib/sidebar-recent";
import { activeDirectionId, applyPinnedOrder, useOrderedSidebarDirections, usePinnedOrder } from "../../../lib/sidebar-directions";
import { useSidebarEngaged } from "../../../lib/sidebar-engaged";
import { useDirectionsOrder } from "../../../lib/sidebar-time-sort";
import { useHeldPersonaChats } from "../../use-held-persona-chats";
import { useTagGroupFolds } from "../../../lib/use-tag-group-folds";
import { conversationPinsOrthogonal, isConversationPinned, matchesDisplayedPinnedConversation, resolveSidebarPinnedConversations } from "../../../lib/assistant-conversation-pins";
import { sidebarLeaders } from "../../sidebar-persona-order";
import { conversationDirectionCounts, directionExternal, directionHint, directionLabel, useDirectionNames, useLeaderCounts } from "../../../lib/direction-names";
import { conversationDirections, hasConversationHomes, hasDirectionChildren, secretaryDirection, useDirectionTree } from "../../../lib/direction-tree";
import { useSidebarConversationTreeEnabled } from "../../../lib/sidebar-conversation-tree";
import { resolveSidebarDirections, sidebarConversations, SidebarConversationRow, SidebarDirectionRow, SidebarDirectionsSection, SidebarMainChatTasks, type DirectionDragHeaderProps, type SidebarDirectionEntry } from "../../SidebarDirections";
import { conversationPage } from "../../../lib/conversation-page";
import { href, navigate, onLinkClick, routePath, showsSession, type Route } from "../../../lib/router";
import { useScrollMemory } from "../../../lib/scroll-memory";
import { useAgentSessions, useFullAgentSessions } from "../../../lib/sessions";
import { getSession, getState, useHubUnreachable, useStore } from "../../../lib/store";
import { conversationTitle, newestFirst } from "../../assistant/conversations";
import { useSidebarGroups } from "../../use-sidebar-groups";
import { holdArrangeDown, preloadHoldArrange } from "../../assistant/hold-arrange-trigger";
import { sameManager, useShownManager } from "../../../lib/manager-choice";
import type { Session } from "../../../lib/types";
import { Collapse, cx, Menu } from "../../../ui/atoms";
import { onSegmentKey, SegmentedTrack } from "../../../ui/Segmented";
import { Icon } from "../../../ui/icons";
import { ListLoading } from "../../../ui/ListError";
import { StateTally } from "../../../ui/StatusMark";
import { HubNoticeLine as HubNoticeLineContent } from "../../agents/HubNoticeRow";
import { useShellEntry } from "../../../lib/shell-entry";
import { lazyDialog } from "../../LazyOverlay";
import { lazyPage, type LazyPageComponent } from "../../../lib/lazy-page";
import { LocateGeneration, useFolded } from "../../../lib/use-folded";
import { SidebarLocateContext, useSidebarLocate } from "../../../lib/sidebar-locate";
import { jumpHint, useBindings } from "../../../lib/shortcuts";
import { DispatchedTasksPanel } from "../../agents/DispatchedTasksPanel";
import { buildDispatchedTasksModel, type DispatchedTaskItem } from "../../../lib/agent-task-view";
import type { DerivedPopoverTarget } from "../../assistant/DerivedChatsPopover";
import { POPOVER_POINTER_LEAVE_MS } from "../../assistant/usePopoverPointerLeave";
import { AgentsAdd } from "../../agents/AgentsAdd";
import { hasActiveDimensionFilters } from "../../../lib/agent-chatlist-filter";
import { useAgentListFilters } from "../../../lib/agent-list-filters";
import { indexDerivedByConversation } from "../../../lib/conversation-derived";
import { useSidebarDerivedClickPopover } from "../../../lib/ui-lab-preferences";
import { NoComputers, useAddComputer } from "../../machines/AddComputerEntry";
import { SectionAdd } from "../../SectionAdd";
import { SidebarFilterSegments } from "../../SidebarFilterSegments";
import { BADGE_CLASS, DOT_CLASS, type GoFn, GROUP_FILL, HISTORY_ICON, morePagesLabel, morePagesMenu, type NavPage, pageIconStyle, pageLabel, type RegFn, Section, TITLE_ICON_TOUCH, useActiveKey, useGo, useNavPages, useSidebarGlide } from "../../SidebarParts";
import { GroupCount } from "../../SidebarSection";
import { NavPageIcon } from "../../extensions/NavPageIcon";
import { InGroupFill, InSidebarRoot, NavRow, PersonalAgents, PersonaRow, SessionRow, SidebarConversationsPlacementContext, SidebarFooterLink, SubHeading, unreadShown } from "./SidebarRows";
import type { WorkspaceTreeActions } from "../../SidebarTree";
import { CollapseButton, PagesTally } from "./SidebarRail";
import type { PageSection } from "../../../lib/sidebar-pages";
import { useScope, useScoped, useScopedInteractions, useScopedMachines, useScopedTodos } from "../../../lib/current-assistant";
import { AssistantSwitcher } from "../../AssistantSwitcher";
import { sidebarPending } from "../../sidebar-pending";
import { usePendingWorkSessions } from "../../sidebar-pending-sessions";
import { mainDirectionCounts, sidebarHomes, useMainWaiting } from "../../assistant/use-main-waiting";
import { ShellLive } from "../../../core/ShellSlots";
import { usePublicUIPlacements, usePublicUIPlacementsReadOnly } from "../../../lib/ui-placements-client";
import {
  DEFAULT_SIDEBAR_AGENTS,
  DEFAULT_SIDEBAR_CONVERSATION_INDENT,
  NAV_CONVERSATION_DISPLAY,
  NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_RECENT_SECTION,
  NAV_CONVERSATION_TAG_GROUPS,
  NAV_CONVERSATION_VIEW_ALL,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_SIDEBAR_AGENTS_ADD,
  NAV_SIDEBAR_AGENTS_SECTION,
  NAV_SIDEBAR_HISTORY,
  NAV_SIDEBAR_TERMINAL,
  NAV_THEME,
  projectSidebarAgents,
  projectSidebarConversations,
  projectSidebarFooter,
  projectSidebarHeader,
  type ProjectedSidebarAgents,
} from "../../sidebar-placements";
import { SidebarFullscreenButton, SidebarThemeButton } from "../../SidebarFullscreenButton";

// Secondary derived sidebar helpers are lazy-loaded when the Labs flag is active.
const SidebarSpacesLazy = lazy(() => import("../../SidebarSpaces").then((m) => ({ default: m.SidebarSpaces })));
/** A lazy part of the sidebar drawn only once its chunk is in, never suspending (see HerdrNotices above). */
function drawnWhenIn<P extends object>(Content: LazyPageComponent<P>, report: string) {
  return memo(function DrawnWhenIn(props: P) {
    const [ready, setReady] = useState(Content.ready);
    useEffect(() => {
      if (ready) return;
      let live = true;
      Content.preload().then(
        () => live && setReady(true),
        (error: unknown) => reportBoundary(error, report, isChunkError(error)),
      );
      return () => {
        live = false;
      };
    }, [ready]);
    return ready ? <Content {...props} /> : null;
  });
}
const HubNoticeLine = memo(HubNoticeLineContent);
const SidebarUsage = drawnWhenIn(lazyPage(() => import("../../UsageBars").then((m) => m.SidebarUsage)), "sidebar_usage");

const AllChatsPopover = lazyDialog(() => import("./AllChatsPopover").then((m) => m.AllChatsPopover));
const DerivedChatsPopover = lazyDialog(() => import("../../assistant/DerivedChatsPopover").then((m) => m.DerivedChatsPopover));
const LocalAgentsTab = lazy(() => import("../../agents/LocalAgentsTab").then((m) => ({ default: m.LocalAgentsTab })));
// A conversation row's menu: its code is fetched once the pointer reaches the rows, so the first ⋯ or right click opens
// it at once rather than a beat later (#23823); a lazyPage draws it on that click without a round through Suspense.
const ConversationRowMenu = lazyPage(() => import("../../ConversationRowMenu").then((m) => m.default));
const preloadRowMenu = () => void ConversationRowMenu.preload().catch(() => {});
const SidebarTagGroups = lazy(() => import("../../SidebarTagGroups"));
const ConversationGroupEditor = lazy(() => import("../../ConversationGroupEditor"));


const NO_CONVERSATIONS: Session[] = [];

function personaChatState(c: Session) {
  const state = activityOf(c);
  if (state === "needs_you" || c.status === "needs_you") return "needs_you";
  if (state === "working" || c.status === "working" || c.starting) return "working";
  return state;
}

const SIDEBAR_PRIMARY_TAB_KEY = "persona.sidebarPrimaryTab";
type PrimaryTab = "chats" | "dispatched" | "local";
type ChatSubTab = "mine" | "continuations" | "tasks";
export function SidebarDerived({ route, onSearch, onNewAgent, onNavigate, workspaceActions, active = true, hideCollapse = false, opening }: { route: Route; onSearch: () => void; onNewAgent: () => void; onNavigate?: () => void; workspaceActions?: WorkspaceTreeActions; active?: boolean; hideCollapse?: boolean; opening?: boolean }) {
  const bindings = useBindings();
  const searchHint = jumpHint(bindings);
  // Preserve profile identity across useStore's shallow comparison, as in SidebarDefault.
  const { assistant } = useStore((s) => ({ assistant: s.assistant }));
  const manager = useShownManager();
  const assistantMachine = assistant?.machine_id;
  const liveChats = useStore((s) => (assistantMachine ? s.sessions[assistantMachine] ?? NO_CONVERSATIONS : NO_CONVERSATIONS));
  const allConversations = useMemo(
    () => sidebarConversations(assistant?.conversations ?? NO_CONVERSATIONS, liveChats, manager),
    [assistant?.conversations, liveChats, manager],
  );
  const unarchived = assistant?.sidebar?.unarchived_chat_count ?? allConversations.length;
  const { phase, online, total, main: mainConversation, sections, more, order } = useNavPages();
  // every page is in the list again, the ones used now and then (Scheduled tasks, Knowledge, Machines, Settings) under
  // More with the others (the owner, 2026-12-01: as before, folded away)
  const gridPages = useMemo(() => sections.find((g) => !g.id)?.pages ?? [], [sections]);
  const gridMore = more;
  const builtInPages = useMemo(() => gridPages.filter((p) => !p.k.startsWith("p:")), [gridPages]);
  const extensionPages = useMemo(() => gridPages.filter((p) => p.k.startsWith("p:")), [gridPages]);
  // a wide screen lists the pages in groups, as Lark does (SidebarPageList); a phone's drawer keeps the icons
  const pageList = useMemo(() => arrangePageList(sections, gridMore, order), [sections, gridMore, order]);
  const mainWaiting = useMainWaiting(active ? mainConversation : undefined);
  const directionTree = useDirectionTree();
  const conversationTreeEnabled = useSidebarConversationTreeEnabled();
  const unifiedTree = conversationTreeEnabled && hasConversationHomes(directionTree) ? directionTree : undefined;
  const secretary = secretaryDirection(unifiedTree, assistant?.main);
  const conversationNodes = conversationDirections(unifiedTree);
  const conversationTrees = useMemo(() => new Map(conversationNodes.map((node) => [node.id, node])), [conversationNodes]);
  const hasConversationChildren = (c: Session) => hasDirectionChildren(conversationTrees.get(c.session_id));
  const narrow = useMedia(NARROW);
  const clickPopoverEnabled = useSidebarDerivedClickPopover(manager);
  const routeKey = useActiveKey(route);
  const activeKey = route.name === "history" ? "history" : routeKey;
  const workBrowserReady = useStore((s) => s.features.includes("sessions_dimensions"));
  const shellEntry = useShellEntry();
  const background = assistant?.background_supervisor;
  const leaders = useMemo(() => sidebarLeaders(assistant), [assistant]);
  const isLeader = (id: string) => leaders.includes(id);
  const isPinned = (id: string) => isConversationPinned(assistant, id);
  const publicPlacements = usePublicUIPlacements();
  const readOnly = Boolean(usePublicUIPlacementsReadOnly());
  const localRecentCount = useRecentCount();
  const placementFormFactor = narrow ? "compact" : "regular";
  const headerPlacement = useMemo(
    () => projectSidebarHeader(publicPlacements, placementFormFactor),
    [publicPlacements, placementFormFactor],
  );
  const convPlacement = useMemo(
    () => projectSidebarConversations(publicPlacements, placementFormFactor, localRecentCount, readOnly),
    [publicPlacements, placementFormFactor, localRecentCount, readOnly],
  );
  const agentsPlacement = useMemo(
    () => projectSidebarAgents(publicPlacements, placementFormFactor),
    [publicPlacements, placementFormFactor],
  );
  const footerPlacement = useMemo(
    () => projectSidebarFooter(publicPlacements, placementFormFactor),
    [publicPlacements, placementFormFactor],
  );
  const orthogonal = conversationPinsOrthogonal(assistant);
  const pinnedChats = useMemo(
    () => resolveSidebarPinnedConversations({
      pins: assistant?.pinned_conversations,
      main: assistant?.main,
      backgroundSupervisor: background,
      leaders,
      conversations: allConversations,
      orthogonal,
    }),
    [assistant?.pinned_conversations, assistant?.main, background, leaders, allConversations, orthogonal],
  );
  const savedPinOrder = usePinnedOrder(manager, orthogonal);
  const orderedPinnedChats = useMemo(
    () => (orthogonal ? applyPinnedOrder(pinnedChats, savedPinOrder) : pinnedChats),
    [orthogonal, pinnedChats, savedPinOrder],
  );
  const displayedPinnedChats = convPlacement.showPinnedSection ? orderedPinnedChats : NO_CONVERSATIONS;
  const displayedPinIds = useMemo(() => new Set(displayedPinnedChats.map((c) => c.session_id)), [displayedPinnedChats]);
  const isHiddenFiledSession = useCallback(
    (filed: { machine_id: string; session_id: string; assistant?: true }) =>
      matchesDisplayedPinnedConversation(filed, displayedPinnedChats, assistantMachine),
    [displayedPinnedChats, assistantMachine],
  );
  const taskChats = useTaskChatFallback(allConversations, assistant?.main, background);
  const { mainline, continuations, tasks } = useMemo(() => {
    const live = new Map(liveChats.filter((c) => c.assistant && sameManager(c.manager, manager)).map((c) => [c.session_id, c]));
    const current = (c: Session) => ({ ...c, ...live.get(c.session_id) });
    const leaderIds = new Set(leaders);
    const mainline: Session[] = [];
    const continuations: Session[] = [];
    const tasks: Session[] = [];
    for (const c of allConversations) {
      const leader = leaderIds.has(c.session_id);
      if (c.session_id === assistant?.main || displayedPinIds.has(c.session_id) || (leader && !orthogonal)) continue;
      // A direction belongs in Mine regardless of how its conversation was created.
      const origin = leader ? undefined : autoOrigin(c, background, taskChats);
      if (origin !== "task" && isContinuation(c)) continuations.push(current(c));
      else if (origin) tasks.push(current(c));
      else mainline.push(c);
    }
    return { mainline, continuations: newestFirst(continuations), tasks: newestFirst(tasks) };
  }, [allConversations, liveChats, manager, assistant?.main, background, taskChats, leaders, displayedPinIds, orthogonal]);
  const conversationById = useMemo(
    () => new Map(allConversations.map((c) => [c.session_id, c])),
    [allConversations],
  );
  const conversationOf = (id: string) => conversationById.get(id);
  const directionNames = useDirectionNames(leaders.map((id) => `${id}\u0000${conversationOf(id)?.title ?? ""}`).join("\u0001"));
  const baseCounts = useLeaderCounts();
  const sidebarRoot = useRef<HTMLElement>(null);
  const chatsHeld = useSidebarEngaged(sidebarRoot);
  const mutes = useStore((s) => s.mutes);
  const directionsOrder = useDirectionsOrder();
  const directionSessionsByMachine = useStore((s) => (directionsOrder === "recent" ? s.sessions : null));
  const directionAgentSessions = useMemo(
    () => (directionSessionsByMachine ? Object.values(directionSessionsByMachine).flat() : NO_CONVERSATIONS),
    [directionSessionsByMachine],
  );
  const rawDirections = useMemo(
    () => resolveSidebarDirections({
      leaders,
      main: assistant?.main,
      backgroundSupervisor: background,
      conversations: allConversations,
      externalOf: directionExternal,
    }),
    // directionNames and baseCounts re-run when direction tree / leaders metadata refreshes directionExternal.
    [leaders, assistant?.main, background, allConversations, directionNames, baseCounts],
  );
  const directions = useOrderedSidebarDirections(rawDirections, directionTree, directionAgentSessions, chatsHeld);
  const externalDirections = useMemo(() => (orthogonal ? directions.filter((d) => !d.conversation) : []), [orthogonal, directions]);
  const orthogonalPinnedEntries = useMemo<SidebarDirectionEntry[]>(
    () => (orthogonal ? [...displayedPinnedChats.map((c) => ({ id: c.session_id, conversation: c })), ...externalDirections] : []),
    [orthogonal, displayedPinnedChats, externalDirections],
  );
  const lastPointerType = useRef("");
  const lastClickDetail = useRef(1);
  const consumeNonMouseActivation = useCallback(() => {
    const nonMouse = lastClickDetail.current === 0 || (lastPointerType.current !== "" && lastPointerType.current !== "mouse");
    lastPointerType.current = "";
    return nonMouse;
  }, []);
  const [allChats, setAllChats] = useState<{ anchor: HTMLElement; keyboard: boolean; source: "main" | "footer" } | null>(null);
  const [derivedPopover, setDerivedPopover] = useState<{ target: DerivedPopoverTarget; anchor: HTMLElement; keyboard: boolean } | null>(null);
  const [allChatsReady, setAllChatsReady] = useState(AllChatsPopover.ready);
  const [derivedReady, setDerivedReady] = useState(DerivedChatsPopover.ready);
  const [preMountLeftAnchor, setPreMountLeftAnchor] = useState<HTMLElement | null>(null);
  const closeAllChats = useCallback(() => {
    setAllChats(null);
    setPreMountLeftAnchor(null);
  }, []);
  const closeDerivedPopover = useCallback(() => {
    setDerivedPopover(null);
    setPreMountLeftAnchor(null);
  }, []);
  const toggleAllChats = useCallback((el: HTMLElement) => {
    const keyboard = consumeNonMouseActivation();
    setDerivedPopover(null);
    setPreMountLeftAnchor(null);
    setAllChats((cur) => (cur?.source === "main" ? null : { anchor: el, keyboard, source: "main" }));
  }, [consumeNonMouseActivation]);
  const onChatRowClick = useCallback((s: Session, anchor: HTMLElement) => {
    const keyboard = consumeNonMouseActivation();
    setAllChats(null);
    setPreMountLeftAnchor(null);
    setDerivedPopover((cur) => (cur?.target.kind === "conversation" && cur.target.conversation.session_id === s.session_id
      ? null
      : { target: { kind: "conversation", conversation: s }, anchor, keyboard }));
  }, [consumeNonMouseActivation]);
  const onOpenTaskPopover = useCallback((item: DispatchedTaskItem, anchor: HTMLElement) => {
    const keyboard = consumeNonMouseActivation();
    setAllChats(null);
    setPreMountLeftAnchor(null);
    const title = item.isFallback ? t("sidebar.other_dispatched") : item.title;
    setDerivedPopover((cur) => (cur?.target.kind === "task" && cur.target.key === item.key
      ? null
      : { target: { kind: "task", key: item.key, title, todo: item.todo, sessions: item.sessions }, anchor, keyboard }));
  }, [consumeNonMouseActivation]);
  useLayoutEffect(() => {
    const pending = allChats && !allChatsReady
      ? { anchor: allChats.anchor, autoClose: allChats.source === "main" && !allChats.keyboard, close: closeAllChats, preload: AllChatsPopover.preload, markReady: () => setAllChatsReady(true) }
      : derivedPopover && !derivedReady
        ? { anchor: derivedPopover.anchor, autoClose: !derivedPopover.keyboard, close: closeDerivedPopover, preload: DerivedChatsPopover.preload, markReady: () => setDerivedReady(true) }
        : null;
    if (!pending) return;

    let alive = true;
    let timer = 0;
    const clear = () => {
      if (timer) {
        window.clearTimeout(timer);
        timer = 0;
      }
    };
    void pending.preload().then(() => {
      if (!alive) return;
      clear();
      pending.markReady();
    }).catch(() => {});

    if (!pending.autoClose) {
      return () => { alive = false; };
    }

    const onLeave = (e: PointerEvent) => {
      if (e.pointerType !== "mouse") return;
      setPreMountLeftAnchor(pending.anchor);
      if (!timer) {
        timer = window.setTimeout(() => {
          timer = 0;
          if (alive) pending.close();
        }, POPOVER_POINTER_LEAVE_MS);
      }
    };
    const onEnter = (e: PointerEvent) => {
      if (e.pointerType !== "mouse") return;
      clear();
      setPreMountLeftAnchor((cur) => (cur === pending.anchor ? null : cur));
    };

    pending.anchor.addEventListener("pointerleave", onLeave);
    pending.anchor.addEventListener("pointerenter", onEnter);
    return () => {
      alive = false;
      clear();
      pending.anchor.removeEventListener("pointerleave", onLeave);
      pending.anchor.removeEventListener("pointerenter", onEnter);
    };
  }, [allChats, allChatsReady, derivedPopover, derivedReady, closeAllChats, closeDerivedPopover]);
  const listedChats = useMemo(() => allConversations.filter((c) => c.session_id !== assistant?.main), [allConversations, assistant?.main]);
  const chatRoute = useCallback((c: Session) => conversationPage(c.session_id, c.machine_id, c.manager), []);
  const recentCount = convPlacement.recentLimit;
  const heldMainline = useHeldPersonaChats(
    mainline,
    chatsHeld,
    mutes,
    activeKey.startsWith("j:") ? activeKey.slice(2) : undefined,
    undefined,
    displayedPinIds,
  );
  const canArrangeRecent = !heldMainline.compare;
  const ownChats = recentConversations(
    heldMainline.conversations,
    assistant?.main,
    orthogonal ? [] : leaders,
    background,
    true, // Already classified above. Keep directions that started as scheduled tasks.
    canArrangeRecent ? assistant?.conversation_order : undefined,
    heldMainline.timeOf,
    displayedPinIds,
    heldMainline.compare,
    taskChats,
  );
  // the conversation groups (#25940), as in Sidebar.tsx
  const canGroup = groupProfileCurrent(assistant);
  const preview = useGroupPreview(assistant);
  const groupList = useMemo(() => preview.groups ?? conversationGroups(assistant), [assistant, preview]);
  const shownChats = withPendingTags(ownChats, preview.tags);
  const groupableChats = displayedPinnedChats.length > 0 ? withPendingTags([...displayedPinnedChats, ...ownChats], preview.tags) : shownChats;
  const groups = useSidebarGroups(assistant, groupList, groupableChats, () => setChatSubTab("mine"));
  const arrangeDown = (e: React.PointerEvent<HTMLElement>) => holdArrangeDown(e, () => ownChats, canGroup ? groups.prepareDrop : undefined);
  const { groups: pinnedTagGroups, ungrouped: ungroupedChats } = useMemo(
    () => (convPlacement.showTagGroups ? groupConversations(shownChats, groupList) : { groups: [], ungrouped: [...shownChats] }),
    [convPlacement.showTagGroups, shownChats, groupList],
  );
  const hasPinnedTags = pinnedTagGroups.length > 0;
  const botmuxHidden = useBotmuxHidden();
  const plans = useFeed((s) => s.plans);
  const scopedTodos = useScopedTodos();
  const agentSessions = useAgentSessions();
  useEffect(() => { if (active && assistant?.main) void loadFeed(assistant.main); }, [active, assistant?.main, manager]);
  const counts = useMemo(() => {
    const owned = new Set(allConversations.map((c) => c.session_id));
    if (assistant?.main) owned.add(assistant.main);
    const treeCounts = new Map(baseCounts);
    for (const node of conversationNodes) treeCounts.set(node.id, conversationDirectionCounts(node));
    return pendingPlanCounts(treeCounts, plans, manager, owned);
  }, [baseCounts, plans, allConversations, assistant?.main, manager, conversationNodes]);
  const derivedByConv = useMemo(
    () => indexDerivedByConversation(allConversations, agentSessions, scopedTodos),
    [allConversations, agentSessions, scopedTodos],
  );
  const resolvedDerivedTarget = useMemo<DerivedPopoverTarget | null>(() => {
    if (!derivedPopover) return null;
    const tgt = derivedPopover.target;
    if (tgt.kind === "conversation") {
      return { kind: "conversation", conversation: conversationOf(tgt.conversation.session_id) ?? tgt.conversation };
    }
    const freshTodo = tgt.todo ? scopedTodos.find((td) => td.id === tgt.todo!.id) ?? tgt.todo : undefined;
    return { ...tgt, todo: freshTodo, title: freshTodo?.title || tgt.title };
  }, [derivedPopover, conversationOf, scopedTodos]);
  const chats = !!assistant;
  const todosSupported = useStore((s) => s.todosSupported);
  const hubUnreachable = useHubUnreachable();
  const dimFilters = useAgentListFilters();
  const hasDimFilter = hasActiveDimensionFilters(dimFilters);
  const [includeDispatched, setIncludeDispatched] = useState(false);
  const toggleIncludeDispatched = useCallback(() => setIncludeDispatched((v) => !v), []);
  const go = useGo(onNavigate);
  const goShell = useGoShell(go, route);
  const [savedPrimaryTab, setSavedPrimaryTab] = useState<PrimaryTab>(() => {
    if (hasDimFilter) return "local";
    const raw = storedValue(SIDEBAR_PRIMARY_TAB_KEY);
    if (raw === "chats" || raw === "dispatched" || raw === "local") return raw;
    return chats ? "chats" : "dispatched";
  });
  const [chatSubTab, setChatSubTab] = useState<ChatSubTab>("mine");
  const prevDimFilter = useRef(hasDimFilter);
  useEffect(() => {
    const was = prevDimFilter.current;
    prevDimFilter.current = hasDimFilter;
    if (!was && hasDimFilter) {
      storeValue(SIDEBAR_PRIMARY_TAB_KEY, "local");
      setSavedPrimaryTab("local");
    }
  }, [hasDimFilter]);
  const showWorkTabs = active && agentsPlacement.showSection && !(narrow && route.name === "agent-list");
  const primaryTab: PrimaryTab = !chats && savedPrimaryTab === "chats"
    ? (todosSupported === false ? "local" : "dispatched")
    : !showWorkTabs && chats
      ? "chats"
      : todosSupported === false && savedPrimaryTab === "dispatched"
        ? "local"
        : savedPrimaryTab;
  const needFullWork = primaryTab !== "chats" || hasDimFilter || Boolean(derivedPopover);
  const fullWorkTab = useFullAgentSessions(needFullWork, !hasDimFilter);
  const rawWorkSessions = fullWorkTab.loaded || fullWorkTab.sessions.length > 0 ? fullWorkTab.sessions : agentSessions;
  const scopedWorkSessions = useScoped(rawWorkSessions);
  const dispatchedModel = useMemo(
    () => buildDispatchedTasksModel({ sessions: scopedWorkSessions, todos: scopedTodos }),
    [scopedWorkSessions, scopedTodos],
  );
  const localOnly = useMemo(
    () => ({ includeDispatched, onToggleIncludeDispatched: toggleIncludeDispatched, dispatchedKeys: dispatchedModel.dispatchedKeys }),
    [includeDispatched, toggleIncludeDispatched, dispatchedModel.dispatchedKeys],
  );
  const locate = useSidebarLocate({
    active,
    activeKey,
    routeIdentity: routePath(route),
    onStart: (req) => {
      if (req.key === "persona") return;
      if (req.key.startsWith("j:")) {
        const sid = req.key.slice(2);
        if (chats) {
          storeValue(SIDEBAR_PRIMARY_TAB_KEY, "chats");
          setSavedPrimaryTab("chats");
        }
        if (continuations.some((c) => c.session_id === sid)) setChatSubTab("continuations");
        else if (tasks.some((c) => c.session_id === sid)) setChatSubTab("tasks");
        else setChatSubTab("mine");
        return;
      }
      if (req.session) {
        const { machineId, sessionId } = req.session;
        const target = getSession(machineId, sessionId);
        if (botmuxHidden && target && isBotmux(target)) return;
        if (!showWorkTabs) return;
        const key = agentKey({ machine_id: machineId, session_id: sessionId });
        const inDispatched = todosSupported !== false && dispatchedModel.dispatchedKeys.has(key);
        if (inDispatched && !(primaryTab === "local" && includeDispatched)) {
          storeValue(SIDEBAR_PRIMARY_TAB_KEY, "dispatched");
          setSavedPrimaryTab("dispatched");
        } else {
          storeValue(SIDEBAR_PRIMARY_TAB_KEY, "local");
          setSavedPrimaryTab("local");
        }
      }
    },
  });
  const revealKey = locate.request?.key ?? activeKey;
  const { nav, track, reg, hover, hoverOver, highlight } = useSidebarGlide(activeKey, { request: locate.request, onSettled: locate.markRevealed, opening });
  const historyRef = useMemo(() => reg("history"), [reg]);
  const openAllChats = useCallback<GoFn>((to, open) => (e) => {
    if (narrow || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return go(to, open)(e);
    e.preventDefault();
    const anchor = e.currentTarget as HTMLElement;
    const keyboard = consumeNonMouseActivation();
    setDerivedPopover(null);
    setPreMountLeftAnchor(null);
    setAllChats((cur) => (cur?.source === "footer" ? null : { anchor, keyboard, source: "footer" }));
  }, [narrow, go, consumeNonMouseActivation]);
  const footerAllChatsVisible = chats && primaryTab === "chats" && convPlacement.showViewAll;
  useEffect(() => {
    if (allChats?.source === "footer" && (!footerAllChatsVisible || narrow)) closeAllChats();
  }, [allChats?.source, footerAllChatsVisible, narrow, closeAllChats]);
  const allChatsOpen = allChats !== null && (allChats.source !== "footer" || (footerAllChatsVisible && !narrow));
  const allChatsAutoClose = allChats?.source === "main";
  const footerAllChatsOpen = allChatsOpen && allChats?.source === "footer";
  const regularRecent = firstAndCurrent(ungroupedChats, recentCount, (c) => revealKey === `j:${c.session_id}`);
  const recent = conversationNodes.length
    ? ungroupedChats.filter((c) => regularRecent.includes(c) || conversationTrees.get(c.session_id)?.running)
    : regularRecent;
  const hasRowDisclosure = (c: Session) => (orthogonal && isLeader(c.session_id) && Boolean(directionTree?.directions.some((d) => d.id === c.session_id && !d.secretary))) || hasConversationChildren(c);
  const pinnedSlots = displayedPinnedChats.some(hasRowDisclosure) || externalDirections.some((d) => Boolean(directionTree?.directions.some((n) => n.id === d.id && !n.secretary)));
  const recentSlots = recent.some(hasRowDisclosure);
  const { isFolded: isTagGroupFolded, toggle: toggleTagGroup } = useTagGroupFolds(pinnedTagGroups, revealKey, locate.locateGen);
  useEffect(() => {
    const req = locate.request;
    if (!req?.session) return;
    const target = getSession(req.session.machineId, req.session.sessionId);
    if (botmuxHidden && target && isBotmux(target)) {
      locate.contextValue.report(req.id, "hidden-by-filter");
    }
  }, [locate.request, locate.contextValue, botmuxHidden]);
  const { convMenu, setConvMenu, onConvMenu, onMainMenu } = groups;
  if (convMenu?.main && convMenu.s.session_id !== assistant?.main) setConvMenu(null);
  const hasDirections = !orthogonal && convPlacement.showPinnedSection && directions.length > 0;
  const hasPinnedChats = convPlacement.showPinnedSection && (displayedPinnedChats.length > 0 || externalDirections.length > 0);
  const hasPinnedSection = hasDirections || hasPinnedChats;
  const showTagGroups = convPlacement.showTagGroups && hasPinnedTags;
  const showRecent = convPlacement.showRecentSection;
  const hasSubgroups = hasPinnedSection || showTagGroups;
  const convIndent = convPlacement.indent;
  const customIndent = convIndent !== DEFAULT_SIDEBAR_CONVERSATION_INDENT;
  const useConvIndent = hasSubgroups || customIndent;
  const convIndentStyle = useConvIndent
    ? ({ "--conv-heading-u": convIndent.heading_units, "--conv-row-u": convIndent.row_units } as CSSProperties)
    : undefined;
  const hasMineRows = hasPinnedSection || showTagGroups || (showRecent && recent.length > 0);
  const [recentFolded, toggleRecent] = useFolded("recent-chats", false, { holds: recent.some((c) => revealKey === `j:${c.session_id}`), locateGen: locate.locateGen });
  const unreadRecent = recent.filter(unreadShown).length;
  const effectiveChatSubTab: ChatSubTab = chatSubTab === "continuations" && continuations.length === 0
    ? "mine"
    : chatSubTab === "tasks" && tasks.length === 0
      ? "mine"
      : chatSubTab;
  const { chatsActiveCount, chatsBadgeCount } = useMemo(() => {
    const activeCount = listedChats.filter((c) => {
      const st = personaChatState(c);
      return st === "working" || st === "needs_you";
    }).length;
    const unreadCount = listedChats.filter(unreadShown).length;
    return { chatsActiveCount: activeCount, chatsBadgeCount: activeCount > 0 ? activeCount : unreadCount };
  }, [listedChats]);
  const choosePrimaryTab = useCallback((tab: PrimaryTab) => {
    storeValue(SIDEBAR_PRIMARY_TAB_KEY, tab);
    setSavedPrimaryTab(tab);
    hover(null);
  }, [hover]);

  const chatRow = (c: Session, showState = false, opts?: { label?: string; leading?: React.ReactNode; noNativeDrag?: boolean; pinned?: boolean }) => {
    const count = counts.get(c.session_id);
    const derived = derivedByConv.get(c.session_id);
    const hint = directionHint(count, t)
      || (derived?.needs ? t("sidebar.derived_needs", { count: derived.needs })
        : derived?.working ? t("sidebar.derived_running", { count: derived.working })
        : undefined);
    // When row clicks no longer open the popover, an idle derived total still offers a numeric opener.
    const entryHint = hint ?? (derived && derived.total > 0 ? String(derived.total) : undefined);
    const derivedOpenLabel = hint ?? t("sidebar.derived_open", { count: derived?.total ?? 0 });
    const isDir = isLeader(c.session_id);
    const isPin = Boolean(opts?.pinned) || displayedPinIds.has(c.session_id);
    const title = opts?.label ?? conversationTitle(c);
    // Wide screens historically open the derived popover from the row click. The Labs sub-switch lets the owner opt
    // out; the count hint then becomes the popover's explicit, keyboard-reachable opener.
    const rowOpensPopover = !narrow && clickPopoverEnabled;
    const popoverOpen = derivedPopover?.target.kind === "conversation" && derivedPopover.target.conversation.session_id === c.session_id;
    // With click-to-popover off, the trailing slot becomes the explicit opener and may show a bare total count.
    const rowHint = rowOpensPopover ? hint : entryHint;
    return <SessionRow key={c.session_id} s={c} k={`j:${c.session_id}`} reg={reg} hover={hover} active={activeKey === `j:${c.session_id}`} to={chatRoute(c)} go={go}
      label={isDir && !opts?.label ? directionLabel(directionNames, c.session_id, title) : title} isDirection={orthogonal && isDir} arrangeId={!canArrangeRecent || isDir || isPin ? undefined : c.session_id} hint={rowHint} hintFull keepTrailing={isDir || Boolean(rowHint)}
      showState={showState} directionId={isDir || conversationTrees.has(c.session_id) ? c.session_id : undefined} workingMark={Boolean(count?.running || (derived && derived.working > 0))} leading={opts?.leading} onMenu={onConvMenu} menuLabel={t("conversation-menu.actions")} noNativeDrag={opts?.noNativeDrag}
      background={background} taskChats={taskChats}
      onRowClick={rowOpensPopover ? onChatRowClick : undefined} hasPopover={rowOpensPopover} popoverOpen={rowOpensPopover && popoverOpen}
      hintAction={!rowOpensPopover && !narrow && entryHint ? { label: derivedOpenLabel, open: popoverOpen, onOpen: (anchor) => onChatRowClick(c, anchor) } : undefined} />;
  };
  const conversationRow = (c: Session, reserveSlot: boolean, pinned = false, noNativeDrag = false, dragHeaderProps?: DirectionDragHeaderProps) => {
    if (orthogonal && isLeader(c.session_id)) {
      const label = directionLabel(directionNames, c.session_id, conversationTitle(c));
      return (
        <SidebarDirectionRow
          key={c.session_id}
          id={c.session_id}
          name={label}
          reserveSlot={reserveSlot}
          directionTree={directionTree ?? null}
          isHiddenFiledSession={isHiddenFiledSession}
          dragHeaderProps={dragHeaderProps}
          reg={reg}
          hover={hover}
          go={go}
          onNavigate={onNavigate}
          row={(leading) => chatRow(c, false, { label, leading, pinned, noNativeDrag })}
        />
      );
    }
    const draw = (leading?: React.ReactNode) => {
      const row = chatRow(c, false, { leading, pinned, noNativeDrag });
      return dragHeaderProps ? <div data-direction-drag-handle={c.session_id} {...dragHeaderProps}>{row}</div> : row;
    };
    return conversationTreeEnabled || reserveSlot
      ? <SidebarConversationRow key={c.session_id} id={c.session_id} name={conversationTitle(c)} node={conversationTreeEnabled ? conversationTrees.get(c.session_id) : undefined} reserveSlot={reserveSlot} isHiddenFiledSession={isHiddenFiledSession} reg={reg} hover={hover} go={go} onNavigate={onNavigate} row={draw} />
      : draw();
  };

  const canReorderDirections = directionsOrder === "manual" && directions.length > 1;
  const onReorderDirections = useCallback((visibleOrder: string[]) => {
    void import("../../../lib/leader-order-save").then((m) => {
      const merged = m.mergeHiddenLeaders(visibleOrder, getState().assistant?.leaders);
      return m.saveLeaderOrder(merged);
    }).catch(() => {});
  }, []);
  const onReorderOrthogonalPins = useCallback((visibleOrder: string[]) => {
    void import("../../../lib/leader-order-save").then((m) => {
      m.savePinnedOrder(manager, visibleOrder);
      const dirOnly = visibleOrder.filter((id) => leaders.includes(id));
      if (directionsOrder === "manual" && dirOnly.length > 1) {
        const merged = m.mergeHiddenLeaders(dirOnly, getState().assistant?.leaders);
        return m.saveLeaderOrder(merged);
      }
    }).catch(() => {});
  }, [manager, leaders, directionsOrder]);
  const directionName = (d: SidebarDirectionEntry) =>
    directionLabel(directionNames, d.id, d.conversation ? conversationTitle(d.conversation) : t("lib-format.untitled_session"));
  const directionRow = (d: SidebarDirectionEntry) => (leading: React.ReactNode) => {
    if (d.conversation) {
      return chatRow(d.conversation, false, { label: directionName(d), leading, noNativeDrag: canReorderDirections });
    }
    const { machine_id: mid, session_id: sid } = d.external ?? {};
    const key = mid && sid ? `s:${mid}/${sid}` : `j:${d.id}`;
    const label = directionName(d);
    const s: Session = {
      machine_id: mid ?? assistant?.machine_id ?? "",
      session_id: sid ?? d.id,
      title: label,
      cwd: "",
      status: "idle",
      state: "idle",
      assistant: !mid || !sid,
    };
    return <SessionRow key={d.id} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={mid && sid ? { name: "session", mid, sid } : null} go={go} label={label} directionId={d.id} hint={directionHint(counts.get(d.id), t) || undefined} hintFull showState={false} workingMark={counts.get(d.id)?.running ?? false} keepTrailing leading={leading} noNativeDrag={canReorderDirections} />;
  };

  const visible = new Set([
    ...(hasDirections ? directions : hasPinnedChats ? externalDirections : []).map((d) => d.id),
    ...displayedPinnedChats.map((c) => c.session_id),
    ...pinnedTagGroups.flatMap((g) => isTagGroupFolded(g.tag) ? [] : g.items.map((c) => c.session_id)),
    ...(showRecent && !(hasSubgroups && recentFolded) ? recent.map((c) => c.session_id) : []),
  ]);
  const historyRoute: Route = { name: "history" };
  const mainCounts = mainDirectionCounts(secretary, mainWaiting, sidebarHomes(directionTree, conversationNodes, visible, background));
  const mainChat = {
    active: activeKey === "persona",
    go,
    main: assistant?.main ? (conversationOf(assistant.main) ?? mainConversation) : mainConversation,
    chord: bindings.persona,
    waiting: mainWaiting.count,
    badge: mainCounts.needs_you,
    background: conversationTreeEnabled ? mainCounts : undefined,
    onMenu: onMainMenu,
    unarchivedCount: chats ? unarchived : undefined,
    allChatsOpen: allChatsOpen && allChats?.source === "main",
    onToggleAllChats: narrow ? undefined : toggleAllChats,
    reg,
  };
  const showPrimaryTabBar = (chats ? 1 : 0) + (showWorkTabs ? (todosSupported !== false ? 2 : 1) : 0) > 1;
  return (
    <LocateGeneration.Provider value={locate.locateGen}>
    <SidebarLocateContext.Provider value={locate.contextValue}>
    <SidebarConversationsPlacementContext.Provider value={convPlacement}>
    <InSidebarRoot.Provider value>
    <aside
      ref={sidebarRoot}
      data-sidebar-root
      data-sidebar-hover-card={convPlacement.showHoverCard ? undefined : "off"}
      onPointerDownCapture={(e) => { lastPointerType.current = e.pointerType; }}
      onClickCapture={(e) => { lastClickDetail.current = e.detail; }}
      className="@container flex h-full w-full flex-col bg-canvas"
    >
      <div className="px-2.5 pt-2.5">
        <div className={cx("flex items-center gap-0.5", headerPlacement.barOrder.some((id) => headerPlacement.variants[id] === "icon-label") && "flex-wrap", hideCollapse ? "mb-1" : "mb-2")}>
          <div className="min-w-0 flex-1" data-ui-placement="core/navigation.switch-assistant" data-ui-protected="true"><AssistantSwitcher phase={phase} online={online} total={total} route={route} settingsInSidebar={gridPages.some((p) => p.k === "settings")} /></div>
          {!hideCollapse && headerPlacement.barOrder.map((id) => {
            if (id === NAV_SEARCH_CHATS) {
              const labeled = headerPlacement.variants[NAV_SEARCH_CHATS] === "icon-label";
              return (
                // projected sidebar search
                <button
                  key={id}
                  type="button"
                  data-ui-placement={id}
                  data-ui-variant={labeled ? "icon-label" : undefined}
                  onClick={onSearch}
                  aria-label={t("sidebar.search_sessions")}
                  title={`${t("sidebar.search_sessions")} ${searchHint}`}
                  className={cx(
                    "touch-hit flex shrink-0 items-center justify-center rounded-control text-ink-2 transition-[background-color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.96]",
                    labeled ? "h-7 gap-1 px-1.5 text-label font-medium whitespace-nowrap" : "size-7",
                  )}
                >
                  <Icon name="search" size={labeled ? 14 : 16} stroke={1.8} className="shrink-0" />
                  {labeled && <span data-sidebar-header-label className="max-w-16 truncate @max-[200px]:hidden">{t("sidebar.search_sessions")}</span>}
                </button>
              );
            }
            if (id === NAV_OPEN_SPLIT) {
              const labeled = headerPlacement.variants[NAV_OPEN_SPLIT] === "icon-label";
              return (
                // projected split-view action
                <button
                  key={id}
                  type="button"
                  data-sidebar-split-btn
                  data-ui-placement={id}
                  data-ui-variant={labeled ? "icon-label" : undefined}
                  aria-label={t("sidebar.open_split")}
                  aria-current={route.name === "split" ? "page" : undefined}
                  title={t("sidebar.open_split")}
                  onClick={() => {
                    navigate({ name: "split" });
                    onNavigate?.();
                  }}
                  className={cx(
                    "touch-hit flex shrink-0 items-center justify-center rounded-control transition-[background-color,transform] duration-150 hover:bg-hover hover:text-ink active:scale-[0.96]",
                    labeled ? "h-7 gap-1 px-1.5 text-label font-medium whitespace-nowrap" : "size-7",
                    route.name === "split" ? "bg-hover text-ink" : "text-ink-2",
                  )}
                >
                  <Icon name="grid" size={labeled ? 14 : 15} stroke={1.8} className="shrink-0" />
                  {labeled && <span data-sidebar-header-label className="max-w-16 truncate @max-[200px]:hidden">{t("sidebar.open_split")}</span>}
                </button>
              );
            }
            if (id === NAV_THEME) {
              return <SidebarThemeButton key={id} placementId={id} />;
            }
            if (id === NAV_FULLSCREEN) {
              return <SidebarFullscreenButton key={id} placementId={id} variant={headerPlacement.variants[NAV_FULLSCREEN]} />;
            }
            return null;
          })}
          {!chats && <PersonaRow {...mainChat} />}
          {!narrow && !hideCollapse && <CollapseButton collapsed={false} chord={bindings["left-sidebar"]} />}
        </div>
      </div>

      <div className="relative flex min-h-0 flex-1 flex-col">
      <div ref={nav} data-sidebar-rows onMouseOver={hoverOver} onMouseLeave={() => hover(null)} onPointerEnter={preloadRowMenu} onFocus={preloadRowMenu} className="relative isolate flex min-h-0 flex-1 flex-col scroll-pt-16 px-2.5">
        <div ref={track} data-row-scroller data-sidebar-scroller className="relative min-h-0 flex-1 -mx-2.5 overflow-x-hidden overflow-y-auto overscroll-contain px-2.5 pb-3">
        {highlight}
        {narrow ? (
          <>
            <NavGrid pages={builtInPages} more={gridMore} activeKey={activeKey} go={go} onNavigate={onNavigate} />
            {extensionPages.length > 0 && (
              <div className="mb-1 flex flex-col gap-px">
                {extensionPages.map((p) => <NavRow key={p.k} {...p} reg={reg} hover={hover} active={activeKey === p.k} go={go} />)}
              </div>
            )}
          </>
        ) : (
          <SidebarPageList list={pageList} reg={reg} hover={hover} activeKey={activeKey} go={go} />
        )}
        {footerPlacement.showSpaces && <Suspense fallback={null}><SidebarSpacesLazy route={route} reg={reg} hover={hover} activeKey={activeKey} go={go} onNavigate={onNavigate} variant={footerPlacement.spacesVariant} /></Suspense>}
        {narrow && sections
          .filter((g) => g.id && g.pages.length > 0)
          .map((g) => <PageGroup key={g.id} group={g} reg={reg} hover={hover} activeKey={activeKey} go={go} />)}

        {(chats || showWorkTabs) && (
          <div data-sidebar-workspace className="mt-2 border-t border-line pt-2">
            {chats && (
              <div className="mb-1.5 flex items-start gap-0.5">
                <div className="min-w-0 flex-1">
                  {narrow ? (
                    <PersonaRow {...mainChat} row />
                  ) : (
                    <SidebarMainChatTasks node={secretary} isHiddenFiledSession={isHiddenFiledSession} row={(leading) => <PersonaRow {...mainChat} row leading={leading} />} reg={reg} hover={hover} go={go} onNavigate={onNavigate} />
                  )}
                </div>
                {convPlacement.actions.map((id) =>
                  id === NAV_CONVERSATION_DISPLAY ? (
                    <SidebarRowDisplayButton key={id} placementId={id} />
                  ) : (
                    <SectionAdd key={id} placementId={id} label={t("sidebar.new_chat")} to={{ name: "persona-new" }} go={go} active={activeKey === "j:new"} className="[@media(pointer:coarse)]:size-11" />
                  ),
                )}
              </div>
            )}

            {showPrimaryTabBar && (
              <CampSegments
                label={t("sidebar.camp_chats")}
                value={primaryTab}
                onChange={choosePrimaryTab}
                data-primary-tabs
                className="mb-1.5 flex min-w-0 items-center gap-0.5 rounded-control p-0.5"
                options={[
                  ...(chats ? [{ id: "chats" as const, label: t("sidebar.camp_chats"), count: chatsBadgeCount, countClass: chatsActiveCount > 0 ? "text-orange" : undefined, segment: "flex-[0.82] gap-1 px-1.5", attrs: { "data-primary-tab": "chats" } }] : []),
                  ...(showWorkTabs && todosSupported !== false ? [{ id: "dispatched" as const, label: t("sidebar.camp_dispatched"), count: dispatchedModel.activeBadgeCount, segment: "flex-[1.09] gap-1 px-1.5", attrs: { "data-primary-tab": "dispatched", "data-work-tab": "dispatched" } }] : []),
                  ...(showWorkTabs ? [{ id: "local" as const, label: t("sidebar.camp_local"), count: dispatchedModel.localActiveCount, segment: "flex-[1.09] gap-1 px-1.5", attrs: { "data-primary-tab": "local", "data-work-tab": "local" } }] : []),
                ]}
              />
            )}

            {chats && primaryTab === "chats" && (
              <div data-sidebar-chats-panel className="flex flex-col gap-1.5">
                <SidebarFilterSegments
                  label={t("sidebar.camp_chats")}
                  value={effectiveChatSubTab}
                  onChange={setChatSubTab}
                  data-chat-sub-tabs
                  className="px-1"
                  options={[
                    { id: "mine", label: t("sidebar.chat_tab_mine"), attrs: { "data-chat-sub-tab": "mine" } },
                    ...(continuations.length > 0 ? [{ id: "continuations" as const, label: t("sidebar.chat_tab_continuations"), count: continuations.length, attrs: { "data-chat-sub-tab": "continuations" } }] : []),
                    ...(tasks.length > 0 ? [{ id: "tasks" as const, label: t("sidebar.chat_tab_tasks"), count: tasks.length, attrs: { "data-chat-sub-tab": "tasks" } }] : []),
                  ]}
                />

                {effectiveChatSubTab === "mine" && (
                  <>
                    {hasMineRows ? (
                      <InGroupFill.Provider value>
                        <div className={GROUP_FILL} onPointerDown={canArrangeRecent ? arrangeDown : undefined} onPointerEnter={canArrangeRecent ? preloadHoldArrange : undefined}>
                          <div
                            className="flex flex-col gap-px"
                            data-conv-indent={useConvIndent ? convIndent.anchor : undefined}
                            style={convIndentStyle}
                          >
                          {convPlacement.sectionOrder.map((sectionId) => {
                            if (sectionId === NAV_CONVERSATION_PINNED_SECTION) {
                              return hasPinnedSection ? (
                                <div key={sectionId} data-ui-placement={sectionId}>
                                  {orthogonal ? (
                                    <SidebarDirectionsSection
                                      dataAttr="pinned"
                                      foldKey="pinned-conversations"
                                      label={t("sidebar.pinned_section")}
                                      directions={orthogonalPinnedEntries}
                                      nameOf={directionName}
                                      renderRow={directionRow}
                                      renderItem={(entry, dragHeaderProps) =>
                                        entry.conversation
                                          ? conversationRow(entry.conversation, pinnedSlots, true, orthogonalPinnedEntries.length > 1, dragHeaderProps)
                                          : <SidebarDirectionRow id={entry.id} name={directionName(entry)} row={directionRow(entry)} reg={reg} hover={hover} go={go} onNavigate={onNavigate} directionTree={directionTree ?? null} isHiddenFiledSession={isHiddenFiledSession} dragHeaderProps={dragHeaderProps} reserveSlot={pinnedSlots} />
                                      }
                                      reg={reg}
                                      hover={hover}
                                      go={go}
                                      onNavigate={onNavigate}
                                      onReorder={orthogonalPinnedEntries.length > 1 ? onReorderOrthogonalPins : undefined}
                                      directionTree={directionTree ?? null}
                                      isHiddenFiledSession={isHiddenFiledSession}
                                      activeId={activeDirectionId(orthogonalPinnedEntries, revealKey)}
                                      counts={counts}
                                      maxVisible={0}
                                    />
                                  ) : (
                                    <>
                                      {hasDirections && (
                                        <SidebarDirectionsSection
                                          directions={directions}
                                          nameOf={directionName}
                                          renderRow={directionRow}
                                          reg={reg}
                                          hover={hover}
                                          go={go}
                                          onNavigate={onNavigate}
                                          onReorder={directionsOrder === "manual" ? onReorderDirections : undefined}
                                          directionTree={directionTree ?? null}
                                          isHiddenFiledSession={isHiddenFiledSession}
                                          activeId={activeDirectionId(directions, revealKey)}
                                          counts={counts}
                                        />
                                      )}
                                      {hasPinnedChats && (
                                        <div data-pinned-conversations>
                                          <SubHeading label={t("sidebar.pinned_section")} />
                                          <div className="sidebar-indent" data-conv-rows="">
                                            {displayedPinnedChats.map((c) => conversationRow(c, pinnedSlots, true))}
                                          </div>
                                        </div>
                                      )}
                                    </>
                                  )}
                                </div>
                              ) : null;
                            }
                            if (sectionId === NAV_CONVERSATION_TAG_GROUPS) {
                              return showTagGroups ? (
                                <div key={sectionId} data-ui-placement={sectionId}>
                                  <Suspense fallback={null}>
                                    <SidebarTagGroups
                                      groups={pinnedTagGroups}
                                      isGroupFolded={isTagGroupFolded}
                                      onToggleGroup={toggleTagGroup}
                                      counts={counts}
                                      isExpandable={hasConversationChildren}
                                      renderRow={conversationRow}
                                      editable={canGroup}
                                      {...groups.capsule}
                                    />
                                  </Suspense>
                                </div>
                              ) : null;
                            }
                            if (sectionId === NAV_CONVERSATION_RECENT_SECTION) {
                              if (!showRecent) return null;
                              return hasSubgroups ? (
                                recent.length > 0 ? (
                                  <div key={sectionId} data-ui-placement={sectionId}>
                                    <div data-arrange-group-head={canGroup ? "" : undefined} className="rounded-control">
                                      <SubHeading
                                        label={t("sidebar.recent_chats")}
                                        folded={recentFolded}
                                        onToggle={toggleRecent}
                                        help={t("sidebar.recent_chats_help")}
                                        tally={recentFolded && unreadRecent > 0 ? <StateTally chats counts={{ needs_you: 0, working: 0, bg_waiting: 0, unread: unreadRecent }} /> : undefined}
                                      />
                                    </div>
                                    <Collapse open={!recentFolded} sidebarFold>
                                      <div className="sidebar-indent" data-conv-rows="" inert={recentFolded || undefined} data-arrange-group="">
                                        {recent.map((c) => conversationRow(c, recentSlots))}
                                      </div>
                                    </Collapse>
                                  </div>
                                ) : null
                              ) : (
                                <div key={sectionId} data-ui-placement={sectionId} data-conv-rows={customIndent ? "" : undefined}>
                                  {recent.map((c) => conversationRow(c, recentSlots))}
                                </div>
                              );
                            }
                            return null;
                          })}
                          </div>
                        </div>
                      </InGroupFill.Provider>
                    ) : (
                      <p className="px-2 py-3 text-center text-label text-ink-3">{t("sidebar.no_match")}</p>
                    )}
                  </>
                )}

                {effectiveChatSubTab === "continuations" && (
                  <InGroupFill.Provider value>
                    <div className={GROUP_FILL}>
                      {continuations.map((c) => chatRow(c, true))}
                    </div>
                  </InGroupFill.Provider>
                )}

                {effectiveChatSubTab === "tasks" && (
                  <InGroupFill.Provider value>
                    <div className={GROUP_FILL}>
                      {tasks.map((c) => chatRow(c, true))}
                    </div>
                  </InGroupFill.Provider>
                )}

                {convPlacement.showViewAll && (
                  <SidebarFooterLink
                    ref={historyRef}
                    data-ui-placement={NAV_CONVERSATION_VIEW_ALL}
                    label={t("sidebar.view_all_chats")}
                    href={href(historyRoute)}
                    onClick={openAllChats(historyRoute)}
                    onMouseEnter={() => hover("history")}
                    onFocus={() => hover("history")}
                    onBlur={() => hover(null)}
                    aria-current={activeKey === "history" || footerAllChatsOpen ? "page" : undefined}
                    aria-haspopup={narrow ? undefined : "dialog"}
                    aria-expanded={narrow ? undefined : footerAllChatsOpen}
                  >
                    {(unarchived > 0 || assistant?.sidebar?.unarchived_chat_count === 0) && (
                      <GroupCount n={unarchived} label={t("sidebar.unarchived_chat_count", { count: unarchived })} className="ml-auto shrink-0" />
                    )}
                  </SidebarFooterLink>
                )}
              </div>
            )}

            {showWorkTabs && primaryTab === "dispatched" && (
              <div data-sidebar-agents data-ui-placement={NAV_SIDEBAR_AGENTS_SECTION}>
                <DispatchedTasksPanel
                  model={dispatchedModel}
                  activeKey={revealKey}
                  activePopoverKey={derivedPopover?.target.kind === "task" ? derivedPopover.target.key : undefined}
                  onOpenTask={narrow ? undefined : onOpenTaskPopover}
                  onNavigate={onNavigate}
                  reg={reg}
                  trailing={!workBrowserReady && agentsPlacement.showAdd ? <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} placementId={NAV_SIDEBAR_AGENTS_ADD} /> : undefined}
                />
              </div>
            )}

            {showWorkTabs && primaryTab === "local" && (
              <div data-sidebar-agents data-ui-placement={NAV_SIDEBAR_AGENTS_SECTION}>
                <Suspense fallback={<ListLoading />}>
                  <LocalAgentsTab
                    workspaceActions={workspaceActions}
                    reg={reg}
                    hover={hover}
                    activeKey={revealKey}
                    go={go}
                    onNewAgent={onNewAgent}
                    onNavigate={onNavigate}
                    add={!workBrowserReady && agentsPlacement.showAdd}
                    foldable
                    localOnly={localOnly}
                    hubUnreachable={hubUnreachable}
                    agentsPlacement={agentsPlacement}
                  />
                </Suspense>
              </div>
            )}
          </div>
        )}

        {/* kept mounted once opened (lazyDialog), so closing plays its way out instead of vanishing */}
        <AllChatsPopover
          open={allChatsOpen}
          onClose={closeAllChats}
          anchor={allChats?.anchor ?? null}
          main={mainChat.main}
          chats={listedChats}
          background={background}
          taskChats={taskChats}
          activeKey={activeKey}
          routeOf={chatRoute}
          originFilters
          closeOnPointerLeave={allChatsAutoClose}
          openedByKeyboard={allChats?.keyboard}
          initialPointerOutside={Boolean(allChatsAutoClose && allChats && preMountLeftAnchor === allChats.anchor)}
        />
        {derivedPopover && resolvedDerivedTarget && (
          <DerivedChatsPopover
            open
            onClose={closeDerivedPopover}
            anchor={derivedPopover.anchor}
            target={resolvedDerivedTarget}
            conversations={allConversations}
            activeKey={activeKey}
            closeOnPointerLeave
            openedByKeyboard={derivedPopover.keyboard}
            initialPointerOutside={preMountLeftAnchor === derivedPopover.anchor}
          />
        )}

        <PersonalAgents reg={reg} hover={hover} activeKey={activeKey} go={go} />

        {active && workBrowserReady && agentsPlacement.showSection && <PendingAgents route={route} reg={reg} hover={hover} go={go} onNewAgent={onNewAgent} onNavigate={onNavigate} agentsPlacement={agentsPlacement} />}
        {active && workBrowserReady && !agentsPlacement.showSection && (
          <>
            {agentsPlacement.showHistory && <NavRow k="work:all" placementId={NAV_SIDEBAR_HISTORY} reg={reg} hover={hover} active={false} to={{ name: "terminal" }} go={go} label={t("work-entry.all")} icon={HISTORY_ICON} />}
            {shellEntry && agentsPlacement.showTerminal && <NavRow k="shell" placementId={NAV_SIDEBAR_TERMINAL} reg={reg} hover={hover} active={route.name === "shell"} to={{ name: "shell" }} go={goShell} label={t("sidebar.nav_shell")} icon="terminal" />}
          </>
        )}
        {!workBrowserReady && agentsPlacement.showHistory && <NavRow k="terminal" placementId={NAV_SIDEBAR_HISTORY} reg={reg} hover={hover} active={activeKey === "terminal"} to={{ name: "terminal" }} go={go} label={t("work-entry.title")} icon={HISTORY_ICON} />}
        {/* Terminal (/shell) beside History: in the Pending section when that is drawn, else here (lib/shell-entry.ts) */}
        {shellEntry && agentsPlacement.showTerminal && !(active && workBrowserReady) && <NavRow k="shell" placementId={NAV_SIDEBAR_TERMINAL} reg={reg} hover={hover} active={route.name === "shell"} to={{ name: "shell" }} go={goShell} label={t("sidebar.nav_shell")} icon="terminal" />}
        </div>
      </div>
      </div>
      {convMenu && (() => {
        const activeSession = conversationOf(convMenu.s.session_id) ?? convMenu.s;
        return (
          <Suspense fallback={null}>
            <ConversationRowMenu
              s={activeSession}
              main={activeSession.session_id === assistant?.main}
              leader={isLeader(activeSession.session_id)}
              pinned={isPinned(activeSession.session_id)}
              builtIn={isBackgroundSupervisor(assistant, activeSession.session_id)}
              anchor={convMenu.anchor}
              at={convMenu.at}
              onClose={() => setConvMenu(null)}
              onNavigate={onNavigate}
              order={canArrangeRecent && ownChats.includes(activeSession) ? ownChats : undefined}
              groupSource={groups.groupSource}
            />
          </Suspense>
        );
      })()}
      {groups.editor && (
        <Suspense fallback={null}>
          <ConversationGroupEditor key={groups.editor.action.opId} source={groups.editor} conversations={groupableChats} onClose={groups.closeEditor} />
        </Suspense>
      )}
      {/* what a module keeps live away from its page (a voice call, #20622): nothing is drawn while nothing is */}
      <ShellLive place="sidebar" />
      {/* hub update notice (#30097): quiet single-line footer strip, outside every fold */}
      {active && <HubNoticeLine onNavigate={onNavigate} />}
      {/* subscription rate-limit windows (#2432): nothing is drawn without data */}
      {(readOnly || footerPlacement.showUsage) && <SidebarUsage variant={footerPlacement.usageVariant} synced={!readOnly} />}
    </aside>
    </InSidebarRoot.Provider>
    </SidebarConversationsPlacementContext.Provider>
    </SidebarLocateContext.Provider>
    </LocateGeneration.Provider>
  );
}

/** The Terminal row's way there (lib/shell-entry.ts): from the Terminal page itself it takes the place of the shell on
 *  screen, which the page then puts back, so Back does not land on the same shell again. It is lit on any of the page's
 *  addresses; a shell of the opt-in listing is lit too (lib/persona-nav.ts sidebarActiveKey). */
function useGoShell(go: GoFn, route: Route): GoFn {
  const onShell = route.name === "shell";
  return useCallback<GoFn>((to, open) => go(to, () => {
    if (open?.()) return true;
    if (!onShell) return false;
    navigate(to, true);
    return true;
  }), [go, onShell]);
}

function PendingAgents({ route, reg, hover, go, onNewAgent, onNavigate, onShowAgents, onCodeProjects, agentsPlacement = DEFAULT_SIDEBAR_AGENTS }: {
  route: Route; reg: RegFn; hover: (key: string | null) => void; go: GoFn; onNewAgent: () => void; onNavigate?: () => void; onShowAgents?: () => void; onCodeProjects?: () => void; agentsPlacement?: ProjectedSidebarAgents;
}) {
  const scope = useScope();
  const { sessions, loaded } = usePendingWorkSessions(scope.several ? scope.id : undefined);
  const interactions = useScopedInteractions();
  const answered = useStore((s) => s.answered);
  const machines = useScopedMachines();
  const rows = useMemo(() => sidebarPending(sessions, interactions, answered), [sessions, interactions, answered]);
  const shellEntry = useShellEntry();
  const goShell = useGoShell(go, route);
  const [folded, toggle] = useFolded("work-pending", false, { all: false });
  return (
    <div data-ui-placement={NAV_SIDEBAR_AGENTS_SECTION}>
    <Section top title={t("work-entry.pending")} folded={folded} onToggle={toggle} right={<>{onCodeProjects && <SectionAdd icon="folder" label={t("lib-agent-groups.by_code_projects")} onClick={onCodeProjects} />}{onShowAgents && <SectionAdd icon="agent" label={t("work-entry.all")} onClick={onShowAgents} />}{agentsPlacement.showAdd && <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} placementId={NAV_SIDEBAR_AGENTS_ADD} />}</>}>
      {loaded && !rows.length && <p className="px-2 py-1.5 text-label text-ink-3">{t("work-entry.pending_empty")}</p>}
      {rows.map((row) => {
        const card = row.cards[0];
        const label = card?.session_title || (row.session && sessionTitle(row.session)) || baseName(card?.cwd) || t("work-entry.pending_request");
        const active = row.to.name === "request" ? route.name === "request" && route.id === row.to.id
          : row.to.name === "session" && showsSession(route, row.to.mid, row.to.sid);
        return <NavRow key={row.key} k={row.key} reg={reg} hover={hover} active={active} to={row.to}
          go={(to) => (e) => { onLinkClick(e, to, card ? cardState(card.id) : null); if (e.defaultPrevented) onNavigate?.(); }}
          label={label} title={[label, machineWithHub(row.machineId, machines), row.cards.length > 1 ? t("sidebar.pending_requests_badge_title", { count: row.cards.length }) : ""].filter(Boolean).join(" · ")} icon="chat" dot="needs_you"
          badge={row.cards.length > 1 ? row.cards.length : undefined} badgeTone="attention" badgeLabel={row.cards.length > 1 ? t("sidebar.pending_requests_badge_title", { count: row.cards.length }) : undefined} />;
      })}
      {agentsPlacement.showHistory && <NavRow k="work:all" placementId={NAV_SIDEBAR_HISTORY} reg={reg} hover={hover} active={false} to={{ name: "terminal" }} go={go} label={t("work-entry.all")} icon={HISTORY_ICON} />}
      {shellEntry && agentsPlacement.showTerminal && <NavRow k="shell" placementId={NAV_SIDEBAR_TERMINAL} reg={reg} hover={hover} active={route.name === "shell"} to={{ name: "shell" }} go={goShell} label={t("sidebar.nav_shell")} icon="terminal" />}
    </Section>
    </div>
  );
}

export function AgentsListDerived({ route, onNewAgent, workspaceActions }: { route: Route; onNewAgent: () => void; workspaceActions?: WorkspaceTreeActions }) {
  const activeKey = useActiveKey(route);
  const { nav, reg, hover, hoverOver, highlight } = useSidebarGlide(activeKey);
  const go = useGo();
  const bare = useStore((s) => s.loaded && s.machines.length === 0 && Object.keys(s.launches).length === 0);
  const none = useAgentSessions().length === 0 && bare;
  const adding = useAddComputer();
  const scroller = useRef<HTMLDivElement>(null);
  useScrollMemory(scroller, "/agents");
  return (
    <div className="relative flex h-full flex-col">
      <div ref={scroller} data-row-scroller className="min-h-0 flex-1 overflow-x-hidden overflow-y-auto overscroll-contain">
        <div ref={nav} onMouseOver={hoverOver} onMouseLeave={() => hover(null)} className="relative mx-auto max-w-[640px] px-2.5 pb-6">
          {highlight}
          {none ? <NoComputers body={t("agentspage.no_computers_body")} onAdd={adding.open} /> : <AgentsBlock reg={reg} hover={hover} activeKey={activeKey} go={go} onNewAgent={onNewAgent} workspaceActions={workspaceActions} add={false} />}
          <NavRow k="terminal" reg={reg} hover={hover} active={activeKey === "terminal"} to={{ name: "terminal" }} go={go} label={t("work-entry.title")} icon={HISTORY_ICON} />
        </div>
        {adding.dialog}
      </div>
    </div>
  );
}

function PageGroup({ group, reg, hover, activeKey, go }: { group: PageSection<NavPage>; reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn }) {
  const [folded, toggle] = useFolded(`pages:${group.id}`, false, { all: false });
  return (
    <Section top title={group.title ?? t("sidebar.pages")} folded={folded} onToggle={toggle} right={folded ? <PagesTally pages={group.pages} /> : undefined}>
      {group.pages.map((p) => (
        <NavRow key={p.k} {...p} reg={reg} hover={hover} active={activeKey === p.k} go={go} />
      ))}
    </Section>
  );
}

function navGridColumns(n: number): number {
  return Math.max(1, n <= 6 ? n : Math.min(6, Math.ceil(n / 2)));
}

function NavGrid({ pages, more = [], activeKey, go, onNavigate }: { pages: NavPage[]; more?: NavPage[]; activeKey: string; go: GoFn; onNavigate?: () => void }) {
  const [menuEl, setMenuEl] = useState<HTMLElement | null>(null);
  const moreActive = more.some((p) => p.k === activeKey);
  const moreBadge = more.find((p) => p.badge !== undefined);
  const columns = navGridColumns(pages.length + (more.length ? 1 : 0));
  return (
    <nav aria-label={t("sidebar.pages")} className="mb-1 grid gap-0.5" style={{ gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))` }}>
      {pages.map((p) => {
        const active = activeKey === p.k;
        return (
          <a
            key={p.k}
            href={href(p.to)}
            onClick={go(p.to)}
            title={p.title ?? p.label}
            aria-label={pageLabel(p)}
            aria-current={active ? "page" : undefined}
            className={cx("relative z-10 flex min-h-12 min-w-0 flex-col items-center justify-center gap-1 rounded-control py-1.5 transition-[background-color,transform] duration-150 active:scale-[0.96]", p.k !== "settings" && "px-0.5", active ? "bg-hover" : "hover:bg-hover")}
          >
            <span className={cx("relative", active ? "text-ink" : "text-ink-3")} style={pageIconStyle(p.color, active)}>
              <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={17} templateSize={17} stroke={1.8} />
              {p.badge !== undefined && (
                <span className={cx("absolute -top-1.5 left-2.5 flex h-4 min-w-4 items-center justify-center whitespace-nowrap rounded-full px-1 text-submeta font-semibold tabular-nums", BADGE_CLASS[p.badgeTone ?? "accent"])}>{p.badge}</span>
              )}
            </span>
            <span className={cx("w-full truncate text-center text-submeta leading-tight", active ? "font-medium text-ink" : "text-ink-2")}>{p.short ?? p.label}</span>
          </a>
        );
      })}
      {more.length > 0 && (
        // keeps tucked navigation pages reachable
        <button
          type="button"
          onClick={(e) => setMenuEl(menuEl ? null : e.currentTarget)}
          aria-haspopup="menu"
          aria-expanded={!!menuEl}
          aria-label={morePagesLabel(more)}
          className={cx("relative z-10 flex min-h-12 min-w-0 flex-col items-center justify-center gap-1 rounded-control px-0.5 py-1.5 transition-[background-color,transform] duration-150 active:scale-[0.96]", moreActive || menuEl ? "bg-hover" : "hover:bg-hover")}
        >
          <span className={cx("relative", moreActive ? "text-ink" : "text-ink-3")}>
            <Icon name="more" size={17} stroke={1.8} />
            {moreBadge && <span aria-hidden className={cx("absolute -top-0.5 -right-1 size-2 rounded-full ring-2 ring-canvas", DOT_CLASS[moreBadge.badgeTone ?? "accent"])} />}
          </span>
          <span className={cx("w-full truncate text-center text-submeta leading-tight", moreActive ? "font-medium text-ink" : "text-ink-2")}>{t("sidebar.more_pages")}</span>
        </button>
      )}
      {menuEl && (
        // lists the tucked navigation pages
        <Menu anchor={menuEl} onClose={() => setMenuEl(null)} align="right" width={220} header={t("sidebar.more_pages")} items={morePagesMenu(more, activeKey, onNavigate)} />
      )}
    </nav>
  );
}

type AgentsBlockProps = {
  workspaceActions?: WorkspaceTreeActions;
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  onNewAgent: () => void;
  onNavigate?: () => void;
  add?: boolean;
  foldable?: boolean;
  onOpenTaskPopover?: (item: DispatchedTaskItem, anchor: HTMLElement) => void;
  activeTaskPopoverKey?: string;
};

const SIDEBAR_WORK_TAB_KEY = "persona.sidebarWorkTab";
type WorkTab = "dispatched" | "local";

/** Which list the sidebar shows (Chats, Dispatched, Local): a value picked on the design system's segmented track, not a
 *  hand-written tab list (src/ui/Tabs.guard.test.ts); each segment carries its live count. */
function CampSegments<T extends string>({ options, value, onChange, label, className, ...rest }: {
  options: readonly { id: T; label: string; count: number; countClass?: string; segment: string; attrs: Record<string, string> }[];
  value: T;
  onChange: (id: T) => void;
  label: string;
  className: string;
} & Record<`data-${string}`, unknown>) {
  return (
    <SegmentedTrack role="radiogroup" label={label} className={className} thumbClassName="rounded-chip" {...rest}>
      {options.map((o, i) => {
        const on = o.id === value;
        return (
          // switches tabs within the current sidebar view
          <button
            key={o.id}
            type="button"
            role="radio"
            aria-checked={on}
            data-selected={on}
            tabIndex={on ? 0 : -1}
            {...o.attrs}
            onClick={() => onChange(o.id)}
            onKeyDown={(e) => onSegmentKey(e, i, options.length, (j) => onChange(options[j]!.id))}
            className={cx("relative z-[1] flex h-7 min-w-0 items-center justify-center rounded-chip text-label transition-colors", o.segment, on ? "font-medium text-ink" : "text-ink-2 hover:text-ink")}
          >
            <span className="truncate">{o.label}</span>
            {o.count > 0 && <span className={cx("shrink-0 rounded-full bg-field px-1.5 text-submeta font-medium tabular-nums", o.countClass ?? "text-ink-2")}>{o.count}</span>}
          </button>
        );
      })}
    </SegmentedTrack>
  );
}

function AgentsBlock(props: AgentsBlockProps) {
  const agentsPlacement = projectSidebarAgents(usePublicUIPlacements(), useMedia(NARROW) ? "compact" : "regular");
  const todosSupported = useStore((s) => s.todosSupported);
  const hubUnreachable = useHubUnreachable();
  const dimFilters = useAgentListFilters();
  const hasDimFilter = hasActiveDimensionFilters(dimFilters);
  const [savedWorkTab, setSavedWorkTab] = useState<WorkTab>(() => (hasDimFilter || storedValue(SIDEBAR_WORK_TAB_KEY) === "local" ? "local" : "dispatched"));
  const prevDimFilter = useRef(hasDimFilter);
  useEffect(() => {
    const was = prevDimFilter.current;
    prevDimFilter.current = hasDimFilter;
    if (!was && hasDimFilter) {
      storeValue(SIDEBAR_WORK_TAB_KEY, "local");
      setSavedWorkTab("local");
    }
  }, [hasDimFilter]);
  const workTab: WorkTab = todosSupported === false ? "local" : savedWorkTab;
  const chooseWorkTab = useCallback((tab: WorkTab) => {
    storeValue(SIDEBAR_WORK_TAB_KEY, tab);
    setSavedWorkTab(tab);
    props.hover(null);
  }, [props.hover]);
  const [includeDispatched, setIncludeDispatched] = useState(false);
  const toggleIncludeDispatched = useCallback(() => setIncludeDispatched((v) => !v), []);

  const fullTab = useFullAgentSessions(true, !hasDimFilter);
  const summaryTab = useAgentSessions();
  const rawTabSessions = fullTab.loaded || fullTab.sessions.length > 0 ? fullTab.sessions : summaryTab;
  const scopedTabSessions = useScoped(rawTabSessions);
  const tabTodos = useScopedTodos();
  const dispatchedModel = useMemo(
    () => buildDispatchedTasksModel({ sessions: scopedTabSessions, todos: tabTodos }),
    [scopedTabSessions, tabTodos],
  );

  const localOnly = useMemo(
    () => ({ includeDispatched, onToggleIncludeDispatched: toggleIncludeDispatched, dispatchedKeys: dispatchedModel.dispatchedKeys }),
    [includeDispatched, toggleIncludeDispatched, dispatchedModel.dispatchedKeys],
  );

  const tabSwitcher = todosSupported !== false && (
    <div className="flex items-center gap-1 px-1">
      <CampSegments
        label={t("sidebar.camp_dispatched")}
        value={workTab}
        onChange={chooseWorkTab}
        data-work-tabs
        className="grid min-w-0 flex-1 grid-cols-2 gap-1 rounded-control p-0.5"
        options={[
          { id: "dispatched" as const, label: t("sidebar.camp_dispatched"), count: dispatchedModel.activeBadgeCount, segment: "gap-1.5 px-2", attrs: { "data-work-tab": "dispatched" } },
          { id: "local" as const, label: t("sidebar.camp_local"), count: dispatchedModel.localActiveCount, segment: "gap-1.5 px-2", attrs: { "data-work-tab": "local" } },
        ]}
      />
      {workTab === "dispatched" && props.add && (
        <AgentsAdd onNewAgent={props.onNewAgent} onNavigate={props.onNavigate} className={TITLE_ICON_TOUCH} />
      )}
    </div>
  );

  if (workTab === "dispatched") {
    return (
      <div data-sidebar-agents>
        {tabSwitcher}
        <DispatchedTasksPanel
          model={dispatchedModel}
          activeKey={props.activeKey}
          activePopoverKey={props.activeTaskPopoverKey}
          onOpenTask={props.onOpenTaskPopover}
          onNavigate={props.onNavigate}
          trailing={props.add ? <AgentsAdd onNewAgent={props.onNewAgent} onNavigate={props.onNavigate} className={TITLE_ICON_TOUCH} /> : undefined}
        />
      </div>
    );
  }

  return (
    <div data-sidebar-agents>
      {tabSwitcher}
      <Suspense fallback={<ListLoading />}>
        <LocalAgentsTab
          agentsPlacement={agentsPlacement}
          workspaceActions={props.workspaceActions}
          reg={props.reg}
          hover={props.hover}
          activeKey={props.activeKey}
          go={props.go}
          onNewAgent={props.onNewAgent}
          onNavigate={props.onNavigate}
          add={props.add}
          foldable={props.foldable}
          localOnly={localOnly}
          hubUnreachable={hubUnreachable}
        />
      </Suspense>
    </div>
  );
}
