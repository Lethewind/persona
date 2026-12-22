import { useSidebarDerivedNav } from "../../../lib/labs";
import {
  resetHighlightsUnsupportedForTest as resetAgentChunkHighlightsUnsupported,
  setAgentReposLoaderForTest as setAgentChunkReposLoader,
  setHighlightsLoaderForTest as setAgentChunkHighlightsLoader,
} from "../../agents/agent-chunk-loaders";
import { pendingPlanCounts } from "../../../lib/pending-plan-counts";
import { loadFeed, useFeed } from "../../../lib/feed";
import { chooseAgentRowStyle, chooseAgentSort, useAgentRowStyle, type AgentRowStyle, shareGrouping, useAgentSort, useAgentsDisplay, useBotmuxHidden, useHideAgentIntroducedUnread, useHubGrouping, useSelectiveOnlyUnread, type AgentSort, type AgentsDisplay } from "../../../lib/agents-display";
import { priorityOrder, priorityTrees, useActivityDates, useActivityPhases, useActivityRanks, useStabilizedActivityOrder } from "../../../lib/agent-sort";
import { smartAgentOrder, smartPriorityTrees, useSmartFocusRevision } from "../../../lib/smart-agent-sort";
import { endSplitDrag, startSplitDrag } from "../../../lib/split-drag";
import { canMoveConversationToAgents, endPlacementDrag, readPlacementDrag, startPlacementDrag, useActivePlacementDrag } from "../../../lib/conversation-placement";
import { useSpaceOrder } from "../../../lib/space-order";
import { arrangePageList, SidebarPageList } from "../../SidebarPageList";
import { SidebarRowDisplayButton } from "../../SidebarDisplayControls";
import { keepAgentsSnapshot, useAgentsSnapshot, type AgentsSnapshot } from "../../../lib/agents-snapshot";
import { useSidebarEngaged } from "../../../lib/sidebar-engaged";
import { setChatList, useChatList } from "../../../lib/agent-chat-list";
import { SectionAdd } from "../../SectionAdd";
import { AgentsAdd } from "../../agents/AgentsAdd";
import { isSidebarAgent } from "../../../lib/sidebar-agent";
import { launchDisplayEngine } from "../../../lib/new-agent";
import { storedValue, storeValue } from "../../../lib/compatibility";
// Beautiful UI's Sidebar Nav: workspace row, quick search, sections, one gliding highlight. Persona's main conversation
// is the first entry (the app opens on the assistant); a new conversation and a new agent are the "+" of their sections (#1239).
import { Fragment, lazy, memo, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type CSSProperties } from "react";
import { t } from "../../../i18n";
import { NARROW, useMedia } from "../../../lib/viewport";
import { AGENT_FILTERS, agentFilter, applyFilter, arrangeSpaces, extendKept, filterCounts, isAgentIntroduced, isBotmux, isSpaceMuted, matchesFilter, matchingKeys, removeKept, shownFilters, unreadOf, withoutBotmux, type AgentFilter, type FilterCounts } from "../../../lib/agent-filter";
import type { AgentDimensionFilters, AgentFacetCounts } from "../../../lib/agent-chatlist-filter";
import { DEFAULT_DIMENSION_FILTERS, hasActiveDimensionFilters, pagedFilterOf, setAgentListFilters, useAgentListFilters } from "../../../lib/agent-list-filters";
import { activeFilterCount, agentFilterItem, agentFilterLit, AgentFilterMenuHost, chatListParts, filterChipsShown, type AgentFilterMenuControl, useAgentFilterMenu } from "../../agents/AgentFilterEntry";
import { agentGrouping, AGENT_GROUPINGS, HIGHLIGHTS_GROUPING, type AgentGrouping, type OrdinaryAgentGrouping, buildAgentGroups, buildSpaces, heldPlace, hostsOf, isHeldSeen, isQuiet, needsSeenOf, sessionHost, splitAgentSessions, type AgentGroup, type Space } from "../../../lib/agent-groups";
import { onCredentialChange } from "../../../lib/api";
import { isMuted } from "../../../lib/session-actions";
import { engineName } from "../../../lib/engine-names";
import { heldOrderFor, holdNotedSeen, noteShownUnseen, releaseAllSeen, releaseSeen, useSeenVisit } from "../../../lib/seen-rows";
import { reportBoundary } from "../../../lib/error-hook";
import { isChunkError, reloadForStaleChunk, reloadPage } from "../../PageBoundary";
import { useWorkspaceCatalog } from "../../../lib/workspace-catalog";
import { buildMachineTree, machineSessionOrder, machineSessionPresentation, type HerdrMachine } from "../../../lib/herdr-tree";
import { selectSidebarMachines } from "../../../lib/sidebar-machines";
import { machineWithHub } from "../../../lib/mesh";
import { backgroundWaiting, baseName, sessionTitle, stateOf, tabLabel } from "../../../lib/format";
import { cardState } from "../../../lib/card-focus";
import { agentKey, isSpacePinned, pinnedSessions } from "../../../lib/pins";
import { firstAndCurrent } from "../../../lib/persona-nav";
import { isAside } from "../../../lib/conversation-origin-reads";
import { availableConversation } from "../../../lib/conversation-deleted";
import { useGroupPreview } from "../../../lib/conversation-groups";
import { groupProfileCurrent } from "../../../lib/conversation-groups-scope";
import { isBackgroundSupervisor } from "../../../lib/background-supervisor";
import { type AlwaysKind, useRecentCount } from "../../../lib/sidebar-recent";
import { activeDirectionId, applyPinnedOrder, useOrderedSidebarDirections, usePinnedOrder } from "../../../lib/sidebar-directions";
import { useDirectionsOrder } from "../../../lib/sidebar-time-sort";
import { useTagGroupFolds } from "../../../lib/use-tag-group-folds";
import { countsLabel, conversationDirectionCounts, directionHint, directionLabel, useDirectionNames, useLeaderCounts, userCheckLabel, visibleSectionCounts } from "../../../lib/direction-names";
import { conversationDirections, hasConversationHomes, hasDirectionChildren, secretaryDirection, useDirectionTree } from "../../../lib/direction-tree";
import { useSidebarConversationTreeEnabled } from "../../../lib/sidebar-conversation-tree";
import { sidebarConversations, SidebarConversationRow, SidebarDirectionRow, SidebarDirectionsSection, SidebarMainChatTasks, type DirectionDragHeaderProps, type SidebarDirectionEntry } from "../../SidebarDirections";
import { conversationPage } from "../../../lib/conversation-page";
import { href, navigate, onLinkClick, routePath, showsSession, type Route } from "../../../lib/router";
import { useScrollMemory } from "../../../lib/scroll-memory";
import { boundedCounts, retryFullAgentSessions, useAgentSessions, useFullAgentSessions } from "../../../lib/sessions";
import type { FoldedCounts } from "../../../lib/folded-counts";
import { heldAsWorking, rowCards } from "../../../lib/supervisor-held";
import { isInFlightLaunch } from "../../../lib/launch-handoff";
import { getSession, getState, refresh, refreshTodos, useHubUnreachable, useStore } from "../../../lib/store";
import { SESSIONS_SIDE_FOLD_FEATURE } from "../../../lib/side-fold";
import { conversationTitle } from "../../assistant/conversations";
import { useSidebarGroups } from "../../use-sidebar-groups";
import { holdArrangeDown, preloadHoldArrange } from "../../assistant/hold-arrange-trigger";
import { sameManager, useShownManager } from "../../../lib/manager-choice";
import { agentGroupLabel, agentTreeState, buildTodoTree, shareTree, worstTreeState, type TodoTree } from "../../../lib/todo-tree";
import { openTodoFromTag, sortTodos, TODO_STATUS_INFO, TODO_TONE_CLASS, type TodoStatus } from "../../../lib/todos";
import type { Machine, Session } from "../../../lib/types";
import { Collapse, cx, Menu, SidebarFoldChevron, useMenu, useNow, type MenuItem } from "../../../ui/atoms";
import { useReorderGlide } from "../../../ui/motion";
import { StateTally, StatusMark } from "../../../ui/StatusMark";
import { Icon, type IconName } from "../../../ui/icons";
import { HubNoticeLine as HubNoticeLineContent } from "../../agents/HubNoticeRow";
import { DeleteSessionDialog, RenameDialog, RenameSpaceDialog } from "../../chat/SessionDialogs";
import { AGENT_ARCHIVES_FEATURE } from "../../../lib/agent-archives";
import { AgentRowMenu, MarkSeenDialog as MarkSeenDialogContent, NodeMenu, SpaceMenu } from "../../AgentMenus";
import { SPACE_CLOSE_FEATURE } from "../../../lib/close-space-request";
import type { MenuNode } from "../../../lib/node-actions";
import type { MenuAt } from "../../../ui/menu-model";
import { useSidebarTerminals } from "../../../lib/sidebar-terminals";
import { useShellEntry } from "../../../lib/shell-entry";
import { homeSession, noteHomeRows, spaceGroupLabel, spaceLabel } from "../../../lib/space-name";
import { usePanes } from "../../../lib/terminal-panes";
import { buildTerminalTree, filterTerminalTree, shellsOnly, type TermSpace } from "../../../lib/terminals";
import type { LinkTargetSpace } from "../../LinkTodoDialog";
import { lazyDialog } from "../../LazyOverlay";
import { lazyPage, type LazyPageComponent } from "../../../lib/lazy-page";
import { onSegmentKey, SegmentedTrack } from "../../../ui/Segmented";
import { useSidewaysRow } from "../../../ui/use-sideways-row";
import { FoldScope, LocateGeneration, useFolded } from "../../../lib/use-folded";
import { AGENTS_FOLD, onGrouping, pagedAgentList, PREVIOUS_GROUPING_KEY } from "../../../lib/sidebar-api";
import { SidebarLocateContext, useSidebarLocate, useSidebarLocateContext } from "../../../lib/sidebar-locate";
import { CODE_PROJECTS_GROUPING, setCodeProjectsView, useCodeProjectsEnabled, useCodeProjectsView } from "../../../lib/code-projects-preferences";
import { projectConversations } from "../../../lib/sidebar-code-projects";
import { jumpHint, useBindings } from "../../../lib/shortcuts";
import { markAllSeenLabel, stateCount } from "../../../lib/state-labels";
import { PagedSessionList, type PagedQuickFilters } from "../../agents/PagedSessionList";
import type { HeldSeenGroups } from "../../agents/GroupedSessions";
import { ListError, ListLoading } from "../../../ui/ListError";
import { SESSION_LIST_STYLE } from "../../../ui/list-metrics";
import { RUNTIME_AGENTS_PATH, supportsPagedAgents, runtimeActiveAt, runtimeAgents, runtimeIdentity, runtimeNeedsYou, runtimeOrder, runtimeParentIdentity, runtimePlace, runtimeRemoval } from "../../../lib/runtime-list";
import { heldGroupForSession, JUST_FINISHED_KEY, SESSIONS_AGENT_INTRODUCED_FEATURE, SESSIONS_CATALOG_FEATURE, SESSIONS_JUST_FINISHED_FEATURE, SESSIONS_QUICK_FILTERS_FEATURE, SESSIONS_TODO_FEATURE, type GroupDimension, type TodoNames } from "../../../lib/session-groups";
const AgentIntroducedUnreadControl = lazy(() => import("../../agents/AgentIntroducedUnreadControl"));
import { filterQuery, SESSIONS_LIST_FEATURE, type ListCounts, type ListFilters } from "../../../lib/session-list";
import { followHinted } from "../../../lib/hinted-read";
import { heldCounts } from "../../../lib/seen-outbox";
import { heldSidesOf, useHeldVersion } from "../../../lib/use-child-sessions";
import { NoComputers, useAddComputer } from "../../machines/AddComputerEntry";
import { BADGE_CLASS, DOT_CLASS, type GoFn, GroupCount, HISTORY_ICON, holdsRow, morePagesLabel, morePagesMenu, type NavPage, type NodeMenuFn, pageIconStyle, pageLabel, type RegFn, rowKey, type RowMenuFn, Section, SidebarGroup, useActiveKey, useGo, useGroupFoldItem, useNavPages, useSidebarGlide } from "../../SidebarParts";
import { NavPageIcon } from "../../extensions/NavPageIcon";
import { InGroupFill, InSidebarRoot, NavRow, PersonalAgents, PersonaRow, SessionRow, SidebarConversationsPlacementContext, SidebarFooterLink, SubHeading, UnreadTally, unreadShown, unreadShown as conversationUnread } from "./SidebarRows";
import { SnapshotMenu, SnapshotNote } from "../../SidebarSnapshot";
import { GROUP_FILL, groupFill } from "../../SidebarTree";
import { GroupBranch, LooseSection, MachineSection, OtherConversationsSection, RepoMachineSection, SessionTally, ShellSpaceSection, type SpaceMenuFn, type WorkspaceTreeActions, SpaceSection, TodoTreeView } from "../../SidebarTree";
import { CollapseButton, PagesTally } from "./SidebarRail";
import type { PageSection } from "../../../lib/sidebar-pages";
import { WindowedRows } from "../../WindowedRows";
import { scoped, useScope, useScoped, useScopedInteractions, useScopedMachines, useScopedTodos } from "../../../lib/current-assistant";
import { useTodoRead } from "../../../lib/todo-owner-needs";
import { AssistantSwitcher } from "../../AssistantSwitcher";
import { useSidebarTerminalGrace } from "../../sidebar-terminal-grace";
import { sidebarPending } from "../../sidebar-pending";
import { usePendingWorkSessions } from "../../sidebar-pending-sessions";
import { mainDirectionCounts, sidebarHomes, useMainWaiting } from "../../assistant/use-main-waiting";
import { ShellLive } from "../../../core/ShellSlots";
import { conversationPinIds, conversationPinsOrthogonal, isConversationPinned, matchesDisplayedPinnedConversation } from "../../../lib/assistant-conversation-pins";
import { personaChatOrder, sidebarLeaders } from "../../sidebar-persona-order";
import { useTaskChatFallback } from "../../../lib/task-chat-origins";
import { useHeldPersonaChats } from "../../use-held-persona-chats";
import { agentRowOrder } from "../../../lib/agent-row-order";
import { orderedReg } from "../../../lib/sidebar-order";
import { SidebarOrderMark, SidebarOrderScope } from "../../SidebarOrderMark";
import { usePublicUIPlacements, usePublicUIPlacementsReadOnly } from "../../../lib/ui-placements-client";
import {
  DEFAULT_SIDEBAR_AGENTS,
  DEFAULT_SIDEBAR_CONVERSATION_INDENT,
  NAV_CONVERSATION_DISPLAY,
  NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_RECENT_SECTION,
  NAV_CONVERSATION_STATUS_COUNTS,
  NAV_CONVERSATION_TAG_GROUPS,
  NAV_CONVERSATION_VIEW_ALL,
  NAV_CONVERSATION_WAITING_SECTION,
  NAV_FULLSCREEN,
  NAV_OPEN_SPLIT,
  NAV_SEARCH_CHATS,
  NAV_SIDEBAR_AGENTS_ADD,
  NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN,
  NAV_SIDEBAR_AGENTS_COUNTS,
  NAV_SIDEBAR_AGENTS_DISPLAY,
  NAV_SIDEBAR_AGENTS_PINNED_CHIP,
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
import { SIDEBAR_HEADER_BTN, SIDEBAR_HEADER_LABELED, SidebarFullscreenButton, SidebarThemeButton } from "../../SidebarFullscreenButton";
// Declared in the files split out of this one; re-exported so the files that import them from here stay as they are.
export { useNavPages, type NavPage } from "../../SidebarParts";
export { AgentRow, PersonaRow, SessionRow, ShellRow } from "./SidebarRows";
export { SidebarRail } from "./SidebarRail";

// The "herdr isn't running" rows (#1916) draw nothing until a computer's herdr is read as stopped, so their code, its
// polling and their words are off the first screen and load with the sidebar's first render (#14339). Drawn only once
// the chunk is in, never suspending: a Suspense here would hold the sidebar's other updates (a navigation) while it
// loads. A chunk that will not load is reported, and the next mount asks again.
const HerdrNoticesContent = lazyPage(() => import("../../agents/HerdrNotices").then((m) => m.HerdrNotices));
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
export const HerdrNotices = drawnWhenIn(HerdrNoticesContent, "herdr_notices");

// Skip parent pushes with unchanged props; each leaf still receives its own state and subscription updates.
const HubNoticeLine = memo(HubNoticeLineContent);
// The usage card (#2432) draws nothing until a reading is in, so its code waits off the first screen too (#20767).
const SidebarUsage = drawnWhenIn(lazyPage(() => import("../../UsageBars").then((m) => m.SidebarUsage)), "sidebar_usage");
const LinkTodoDialog = memo(lazyDialog(() => import("../../LinkTodoDialog").then((m) => m.LinkTodoDialog)));
const MoveToDirectionDialog = memo(lazyDialog(() => import("../../MoveToDirectionDialog").then((m) => m.MoveToDirectionDialog)));
// All Persona chats as a panel beside the sidebar, from its own chunk on the first open
const AllChatsPopover = lazyDialog(() => import("./AllChatsPopover").then((m) => m.AllChatsPopover));
const PinnedQuickChip = lazy(() => import("../../agents/PinnedQuickChip"));
/** The pinned Agents a press away, on the Agents title row from the first pin on (its menu: agents/PinnedQuickChip.tsx,
 *  loaded off the first screen). */
function PinnedAgentsButton({ onNavigate, sessions, placementId }: { onNavigate?: () => void; /** The complete list, where the block has it (PinnedQuickChip). */ sessions?: Session[]; placementId?: string }) {
  const hasPinned = useStore((s) => (s.pins?.sessions.length ?? 0) > 0);
  return hasPinned ? <Suspense fallback={null}><PinnedQuickChip onNavigate={onNavigate} sessions={sessions} className={PIN_BUTTON} countClassName={TITLE_COUNT} placementId={placementId} /></Suspense> : null;
}
// Menus and edit controls load on intent; the ordinary sidebar keeps its first-screen budget (#12017).
// A conversation row's menu: its code is fetched once the pointer reaches the rows, so the first ⋯ or right click opens
// it at once rather than a beat later (#23823); a lazyPage draws it on that click without a round through Suspense.
const ConversationRowMenu = lazyPage(() => import("../../ConversationRowMenu").then((m) => m.default));
const preloadRowMenu = () => void ConversationRowMenu.preload().catch(() => {});
const SidebarTagGroups = lazy(() => import("../../SidebarTagGroups"));
const ConversationGroupEditor = lazy(() => import("../../ConversationGroupEditor"));

const ClearSeenButton = lazy(() => import("../../agents/ClearSeenButton"));
const MarkSeenDialog = memo(MarkSeenDialogContent);

/** Releases held seen rows when the computer filter or assistant scope changes (#12585). */
function useReleaseSeenOnScope(machineKey: string, assistantId: string, onChange: (machineChanged: boolean) => void) {
  const prev = useRef({ machine: machineKey, assistant: assistantId });
  const cb = useRef(onChange);
  cb.current = onChange;
  useEffect(() => {
    const machineChanged = prev.current.machine !== machineKey;
    if (!machineChanged && prev.current.assistant === assistantId) return;
    prev.current = { machine: machineKey, assistant: assistantId };
    cb.current(machineChanged);
  }, [machineKey, assistantId]);
}

const NO_CONVERSATIONS: Session[] = [];
/** The fold row's words: how many the cap folds away, and of which kinds. */
function foldedLabel(folded: Record<AlwaysKind, number>): string {
  const kinds = (["waiting", "running", "unread"] as const).filter((k) => folded[k] > 0);
  const count = kinds.reduce((n, k) => n + folded[k], 0);
  if (kinds.length === 1) return t(`sidebar.more_always_${kinds[0]}`, { count });
  const parts = kinds.map((k) => t(`sidebar.always_part_${k}`, { count: folded[k] })).join(t("sidebar.always_part_separator"));
  return t("sidebar.more_always_mixed", { count, parts });
}
type SidebarGrouping = AgentGrouping | typeof CODE_PROJECTS_GROUPING | "pending";
type ChooseSidebarGrouping = (g: SidebarGrouping) => void;
const CODE_PROJECTS_GROUPING_ITEM = {
  key: CODE_PROJECTS_GROUPING,
  label: t("lib-agent-groups.by_code_projects"),
  short: t("lib-agent-groups.seg_code_projects"),
};
const PENDING_GROUPING_ITEM = {
  key: "pending" as const,
  label: t("work-entry.pending"),
  short: t("work-entry.pending"),
};

const LazySidebarDerived = lazy(() => import("./SidebarDerived").then((m) => ({ default: m.SidebarDerived })));
const LazyAgentsListDerived = lazy(() => import("./SidebarDerived").then((m) => ({ default: m.AgentsListDerived })));

type SidebarProps = { route: Route; onSearch: () => void; onNewAgent: () => void; onNavigate?: () => void; workspaceActions?: WorkspaceTreeActions; active?: boolean; hideCollapse?: boolean; opening?: boolean };
type AgentsListProps = { route: Route; onNewAgent: () => void; workspaceActions?: WorkspaceTreeActions };

export function Sidebar(props: SidebarProps) {
  const derivedNav = useSidebarDerivedNav();
  if (!derivedNav) return <SidebarDefault {...props} />;
  return (
    <Suspense fallback={<SidebarDefault {...props} />}>
      <LazySidebarDerived {...props} />
    </Suspense>
  );
}

function SidebarDefault({ route, onSearch, onNewAgent, onNavigate, workspaceActions, active = true, hideCollapse = false, opening }: SidebarProps) {
  const bindings = useBindings();
  const searchHint = jumpHint(bindings);
  // useStore shallow-compares its result. A new profile must retire previews and group actions even if its fields match.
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
  // the built-in pages are a fixed few (icons); the extensions' pages grow with what is installed (rows)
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
  const orthogonal = conversationPinsOrthogonal(assistant);
  const { treeRunningIds, treeNeedsYouIds } = useMemo(() => {
    const running = new Set(conversationNodes.filter((node) => node.running).map((node) => node.id));
    const needsYou = new Set<string>();
    if (orthogonal) {
      for (const node of directionTree?.directions ?? []) {
        if (node.secretary) continue;
        if (node.running) running.add(node.id);
        if ((node.counts?.needs_you ?? 0) > 0) needsYou.add(node.id);
      }
    }
    return { treeRunningIds: running, treeNeedsYouIds: needsYou };
  }, [conversationNodes, orthogonal, directionTree]);
  const hasConversationChildren = (c: Session) => hasDirectionChildren(conversationTrees.get(c.session_id));
  // a phone's drawer has the pages as two rows of icons, so its first screen reaches the Agents (#1996)
  const narrow = useMedia(NARROW);
  const activeKey = useActiveKey(route);
  const workBrowserReady = useStore((s) => s.features.includes("sessions_dimensions"));
  const shellEntry = useShellEntry();
  // Persona chats are the main conversation (its row above) and the leaders, "常驻" (#4331): making a chat one and ending
  // it is the menu's 设为常驻 / 取消常驻, on the hub for every device. Each says what it has open, Working and Waiting on
  // you, and an open sidebar follows the hub's `directions` (lib/store.ts). Then "最近", the newest of the user's other
  // chats (#4873): as many as the setting says, more after each Show more (#5146); every chat is under 全部对话.
  // The built-in background supervisor and scheduled task chats live in All chats (#5082) by default.
  const leaders = useMemo(() => sidebarLeaders(assistant), [assistant]);
  const isLeader = (id: string) => leaders.includes(id);
  const pinnedIdSet = useMemo(() => new Set(conversationPinIds(assistant)), [assistant]);
  const isPinned = (id: string) => isConversationPinned(assistant, id);
  const conversationById = useMemo(
    () => new Map(allConversations.map((c) => [c.session_id, c])),
    [allConversations],
  );
  const conversationOf = (id: string) => conversationById.get(id);
  // Every direction id belongs in the key: with only conversationless directions there is still a `/leaders` fallback ask.
  const directionNames = useDirectionNames(leaders.map((id) => `${id}\u0000${conversationOf(id)?.title ?? ""}`).join("\u0001"));
  const baseCounts = useLeaderCounts();
  // All Persona chats opens a panel beside the sidebar on a wide screen (the full page took the main screen for a pick);
  // a ⌘ / Ctrl click, and a phone's drawer, still open the page
  const [allChats, setAllChats] = useState<HTMLElement | null>(null);
  const closeAllChats = useCallback(() => setAllChats(null), []);
  const openAllChats: GoFn = (to, open) => (e) => {
    if (narrow || e.metaKey || e.ctrlKey || e.shiftKey) return go(to, open)(e);
    e.preventDefault();
    const row = e.currentTarget as HTMLElement;
    setAllChats((cur) => (cur ? null : row));
  };
  const listedChats = useMemo(() => allConversations.filter((c) => c.session_id !== assistant?.main && !isBackgroundSupervisor(assistant, c.session_id)), [allConversations, assistant]);
  const chatRoute = useCallback((c: Session) => conversationPage(c.session_id, c.machine_id, c.manager), []);
  const readOnlySession = useStore((s) => s.readOnlySession);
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
  const recentCount = convPlacement.recentLimit;
  // a press and hold on a Recent row moves it (hold-arrange-trigger.ts), in the order the list is drawn from
  // the sidebar's groups (#25940): the hub's list (an older hub: the filter entries, drawn but not edited), with the
  // tags this page just wrote drawn at once (lib/conversation-groups.ts)
  const canGroup = groupProfileCurrent(assistant);
  const preview = useGroupPreview(assistant);
  const codeProjectsLabs = useCodeProjectsEnabled();
  const codeProjectsView = useCodeProjectsView();
  // The separate chat-list view temporarily overrides the lens without losing the chosen local view. The same hook is
  // read by AgentsBlock, so Persona's Recent rows move back exactly when the flat list replaces repository groups.
  const chatList = useChatList();
  // On the narrow Agents page the main pane is the full list; the drawer keeps Pending and must not switch to an
  // Agents browser that this route would suppress entirely.
  const agentsPageInDrawer = narrow && route.name === "agent-list";
  const lensInSidebar = !agentsPageInDrawer;
  const codeProjectsSelected = codeProjectsLabs && codeProjectsView && lensInSidebar;
  const codeProjects = codeProjectsSelected && !chatList;
  const mutes = useStore((s) => s.mutes);
  // the chats past the cap, shown after a click on the row that folds them (this page only)
  const [alwaysOpen, setAlwaysOpen] = useState(false);
  // The block's chats, top to bottom (sidebar-persona-order.ts, which Forward to lists them by too): 常驻, the pinned tag
  // groups, 等你回复 and Recent. Recent is the newest few (the setting's count), and every chat at work or unread wherever it
  // sits, which takes none of those places (#28535); the rest are one click away under All chats, with its count: no
  // Show more row repeating what that row says. Pinned-tag chats render in their groups while ungrouped chats stay
  // capped to recentCount, so header counts only see rows actually drawn in the sidebar.
  // held still while the pointer is over the sidebar or keyboard focus is in it, as the Agents list is (the user,
  // 2026-12-11): states, times and words update in place, the order once both have left (use-held-persona-chats.ts)
  const sidebarRoot = useRef<HTMLElement>(null);
  const personaBlock = useRef<HTMLDivElement>(null);
  const chatsHeld = useSidebarEngaged(sidebarRoot);
  const heldChats = useHeldPersonaChats(allConversations, chatsHeld, mutes, activeKey?.startsWith("j:") ? activeKey.slice(2) : undefined, treeRunningIds, pinnedIdSet);
  const canArrangeRecent = !heldChats.compare;
  const taskChats = useTaskChatFallback(allConversations, assistant?.main, assistant?.background_supervisor);
  useReorderGlide(personaBlock, chatsHeld);
  const chatOrder = useMemo(
    () => personaChatOrder({ assistant, conversations: heldChats.conversations, preview, recentCount, mutes, alwaysOpen, codeProjects, treeRunningIds, treeNeedsYouIds, sections: convPlacement, timeOf: heldChats.timeOf, kindOf: heldChats.kindOf, compareRecent: heldChats.compare, taskChats }),
    // directionNames and baseCounts re-run when direction tree / leaders metadata refreshes directionExternal.
    [assistant, heldChats, preview, recentCount, mutes, alwaysOpen, codeProjects, directionNames, baseCounts, treeRunningIds, treeNeedsYouIds, convPlacement, taskChats],
  );
  const { directions: rawDirections, displayedPins: rawPinnedChats, own: ownChats, groupableChats, groupList, tagGroups: pinnedTagGroups, ungrouped: ungroupedChats, plan } = chatOrder;
  const savedPinOrder = usePinnedOrder(manager, orthogonal);
  const pinnedChats = useMemo(
    () => (orthogonal ? applyPinnedOrder(rawPinnedChats, savedPinOrder) : rawPinnedChats),
    [orthogonal, rawPinnedChats, savedPinOrder],
  );
  const directionsOrder = useDirectionsOrder();
  const directionSessionsByMachine = useStore((s) => (directionsOrder === "recent" ? s.sessions : null));
  const directionAgentSessions = useMemo(
    () => (directionSessionsByMachine ? Object.values(directionSessionsByMachine).flat() : NO_CONVERSATIONS),
    [directionSessionsByMachine],
  );
  const directions = useOrderedSidebarDirections(rawDirections, directionTree, directionAgentSessions, chatsHeld);
  const externalDirections = useMemo(() => (orthogonal ? directions.filter((d) => !d.conversation) : []), [orthogonal, directions]);
  const orthogonalPinnedEntries = useMemo<SidebarDirectionEntry[]>(
    () => (orthogonal ? [...pinnedChats.map((c) => ({ id: c.session_id, conversation: c })), ...externalDirections] : []),
    [orthogonal, pinnedChats, externalDirections],
  );
  const isHiddenFiledSession = useCallback(
    (filed: { machine_id: string; session_id: string; assistant?: true }) =>
      matchesDisplayedPinnedConversation(filed, pinnedChats, assistantMachine),
    [pinnedChats, assistantMachine],
  );
  const groups = useSidebarGroups(assistant, groupList, groupableChats);
  const arrangeDown = (e: React.PointerEvent<HTMLElement>) => holdArrangeDown(e, () => ownChats, canGroup ? groups.prepareDrop : undefined);
  const hasPinnedTags = pinnedTagGroups.length > 0;
  if (alwaysOpen && !plan.foldAt) setAlwaysOpen(false);
  const waitingChats = plan.waiting;
  const topRecent = plan.recent;
  const activeChatId = activeKey.startsWith("j:") && activeKey !== "j:new" ? activeKey.slice(2) : undefined;
  const activeInDirections = !orthogonal && directions.some((d) => d.id === activeChatId);
  const activeInPins = pinnedChats.some((c) => c.session_id === activeChatId) || externalDirections.some((d) => d.id === activeChatId);
  const activeInTags = pinnedTagGroups.some((g) => g.items.some((c) => c.session_id === activeChatId));
  const activeInRecent = topRecent.some((c) => c.session_id === activeChatId);
  const activeInWaiting = waitingChats.some((c) => c.session_id === activeChatId);
  // Code projects draws the complete ungrouped list, with its active row held even in a windowed group.
  const activeInProjects = codeProjects && ungroupedChats.some((c) => c.session_id === activeChatId);
  const activeOffWindow = useStore(() => {
    if (!activeChatId || activeChatId === assistant?.main || activeInDirections || activeInPins || activeInTags || activeInWaiting || activeInRecent || activeInProjects) return;
    const listed = conversationOf(activeChatId);
    if (listed && !listed.listed_in_agents) return listed;
    const mid = (route.name === "persona" && route.mid) || assistantMachine;
    const chat = mid ? getSession(mid, activeChatId) : undefined;
    if (chat?.assistant && !chat.space && !chat.listed_in_agents && sameManager(chat.manager, manager) && availableConversation(chat) && !isAside(chat)) return chat;
  });
  // The extra row follows navigation. The ordinary rows and the order editor both keep their original inputs.
  const recent = activeOffWindow ? [activeOffWindow, ...topRecent] : topRecent;
  const activeOffWindowId = activeOffWindow?.session_id;
  const holdsRecent = activeOffWindow ? activeKey : activeInRecent;
  // Directions, Pinned conversations, and tag groups set the section a level in. Waiting for you only adds its subheading
  // and Recent's (#28535): its rows and Recent's start where a flat list's do, so a narrow sidebar keeps the titles' room.
  const showDirectionsSubsection = !orthogonal && convPlacement.showPinnedSection && directions.length > 0;
  const showPinnedChatsSubsection = convPlacement.showPinnedSection && (pinnedChats.length > 0 || externalDirections.length > 0);
  const showPinnedSection = showDirectionsSubsection || showPinnedChatsSubsection;
  const showTagGroupsSection = convPlacement.showTagGroups && hasPinnedTags;
  const showWaitingSection = convPlacement.showWaitingSection && waitingChats.length > 0;
  const showRecentSection = convPlacement.showRecentSection;
  const indented = showPinnedSection || showTagGroupsSection;
  const convIndent = convPlacement.indent;
  const customIndent = convIndent !== DEFAULT_SIDEBAR_CONVERSATION_INDENT;
  const useConvIndent = indented || customIndent;
  const convIndentStyle = useConvIndent
    ? ({ "--conv-heading-u": convIndent.heading_units, "--conv-row-u": convIndent.row_units } as CSSProperties)
    : undefined;
  const hasSubgroups = indented || showWaitingSection;
  const hasRecentGroup = showRecentSection && hasSubgroups && (!codeProjects || Boolean(activeOffWindow));
  const [agentBrowser, setAgentBrowser] = useState(false);
  const showPending = workBrowserReady && (!agentBrowser || !codeProjectsLabs || agentsPageInDrawer) && !codeProjectsSelected;
  const showPendingBrowser = useCallback(() => setAgentBrowser(false), []);
  const showAgentBrowser = useCallback(() => setAgentBrowser(true), []);
  const botmuxHiddenForLocate = useBotmuxHidden();
  const locate = useSidebarLocate({
    active,
    activeKey,
    routeIdentity: routePath(route),
    onStart: (req) => {
      if (!showPending || !req.session || agentsPageInDrawer) return;
      const target = getSession(req.session.machineId, req.session.sessionId);
      if (botmuxHiddenForLocate && target && isBotmux(target)) return;
      showAgentBrowser();
    },
  });
  const revealKey = locate.request?.key ?? activeKey;
  const { isFolded: isTagGroupFolded, toggle: toggleTagGroup } = useTagGroupFolds(pinnedTagGroups, revealKey, locate.locateGen);
  const plans = useFeed((s) => s.plans);
  useEffect(() => { if (active && assistant?.main) void loadFeed(assistant.main); }, [active, assistant?.main, manager]);
  const counts = useMemo(() => {
    const owned = new Set(allConversations.map((c) => c.session_id));
    if (assistant?.main) owned.add(assistant.main);
    if (activeOffWindowId) owned.add(activeOffWindowId);
    const treeCounts = new Map(baseCounts);
    for (const node of conversationNodes) treeCounts.set(node.id, conversationDirectionCounts(node));
    return pendingPlanCounts(treeCounts, plans, manager, owned);
  }, [baseCounts, plans, allConversations, assistant?.main, activeOffWindowId, manager, conversationNodes]);
  // the main row sits above the pages, so"Persona chats"waits for the assistant (a hub without it has none)
  const chats = !!assistant;
  // a conversation row's ⋯ / right click (iOS: its long press)
  const { convMenu, setConvMenu, onConvMenu, onMainMenu } = groups;
  if (convMenu?.main && convMenu.s.session_id !== assistant?.main) setConvMenu(null);
  const [personaFolded, togglePersona] = useFolded("persona", false, {
    holds: revealKey === "history"
      || revealKey === "j:new"
      || activeInDirections || activeInPins || activeInTags || activeInWaiting || holdsRecent
      || (locate.request !== null && (directions.some((d) => revealKey === `j:${d.id}`) || pinnedChats.some((c) => revealKey === `j:${c.session_id}`) || pinnedTagGroups.some((g) => g.items.some((c) => revealKey === `j:${c.session_id}`)) || waitingChats.some((c) => revealKey === `j:${c.session_id}`) || recent.some((c) => revealKey === `j:${c.session_id}`))),
    locateGen: locate.locateGen,
  });
  // Recent reveals the current conversation or history without replacing the user's saved fold preference.
  const [recentFolded, toggleRecent] = useFolded("recent-chats", false, {
    holds: holdsRecent || (!codeProjects && revealKey === "history") || (locate.request !== null && recent.some((c) => revealKey === `j:${c.session_id}`)),
    locateGen: locate.locateGen,
  });
  // Folded, the Persona chats heading and Recent's still say how many of the chats they hide are Unread (#13425), with
  // the folded tally the Agents list's groups use (StateTally); open, each row marks its own. The rows are the store's,
  // which the seen outbox already holds seen (lib/store.ts holdSeen), so a chat just opened is not counted
  // A pinned direction counts through its conversation; an external one (#12557) has no chat row, so no Unread mark.
  const unreadPinned = (showDirectionsSubsection ? directions.filter((d) => d.conversation !== undefined && unreadShown(d.conversation)).length : 0)
    + (showPinnedChatsSubsection ? pinnedChats.filter(unreadShown).length : 0);
  const unreadPinnedTags = showTagGroupsSection ? pinnedTagGroups.reduce((n, g) => n + g.items.filter(unreadShown).length, 0) : 0;
  const unreadWaiting = showWaitingSection ? waitingChats.filter(unreadShown).length : 0;
  const unreadRecent = showRecentSection ? recent.filter(unreadShown).length : 0;
  const unreadDrawn = unreadPinned + unreadPinnedTags + unreadWaiting + unreadRecent;
  const visibleChatIds = [
    ...(showPinnedChatsSubsection ? pinnedChats.map((c) => c.session_id) : []),
    ...(showTagGroupsSection ? pinnedTagGroups.flatMap((g) => (isTagGroupFolded(g.tag) ? [] : g.items.map((c) => c.session_id))) : []),
    ...(showWaitingSection ? waitingChats.map((c) => c.session_id) : []),
    ...(showRecentSection && !(hasRecentGroup && recentFolded) ? recent.map((c) => c.session_id) : []),
  ];
  const visibleDirectionIds = (showDirectionsSubsection ? directions : showPinnedChatsSubsection ? externalDirections : []).map((d) => d.id);
  const leaderTotal = visibleSectionCounts(counts, visibleDirectionIds, visibleChatIds);
  const homes = sidebarHomes(directionTree, conversationNodes, new Set([...visibleDirectionIds, ...visibleChatIds]), assistant?.background_supervisor);
  const mainCounts = mainDirectionCounts(secretary, mainWaiting, homes);
  if (allChats && (personaFolded || (hasRecentGroup && recentFolded) || !convPlacement.showViewAll)) setAllChats(null);
  const { nav, track, reg, hover, hoverOver, highlight } = useSidebarGlide(activeKey, { request: locate.request, onSettled: locate.markRevealed, opening });
  const historyRef = useMemo(() => reg("history"), [reg]);
  const go = useGo(onNavigate);
  const goShell = useGoShell(go, route);

  // A conversation-backed lead's row is unchanged. An external one reuses that row, but opens only its actual outside
  // Agent (never a fabricated `/persona/<direction-id>`), has no conversation menu, and is a plain row without a pair.
  const canReorderDirections = directionsOrder === "manual" && directions.length > 1;
  const activeDirection = useMemo(
    () => activeDirectionId(directions, revealKey),
    [directions, revealKey],
  );
  const directionIds = useMemo(() => directions.map((d) => d.id), [directions]);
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
  const directionName = (d: SidebarDirectionEntry) => directionLabel(directionNames, d.id, d.conversation ? conversationTitle(d.conversation) : t("lib-format.untitled_session"));
  const directionRow = (d: SidebarDirectionEntry, toOverride?: Route, dragOverride?: boolean) => (leading: React.ReactNode) => {
    const noDrag = dragOverride ?? (orthogonal ? orthogonalPinnedEntries.length > 1 : canReorderDirections);
    if (d.conversation) {
      const c = d.conversation;
      return <SessionRow key={c.session_id} s={c} k={`j:${c.session_id}`} reg={reg} hover={hover} active={activeKey === `j:${c.session_id}`} to={toOverride ?? conversationPage(c.session_id, c.machine_id, c.manager)} go={go} label={directionName(d)} isDirection={orthogonal} directionId={d.id} hint={directionHint(counts.get(c.session_id), t) || undefined} hintFull showState={false} workingMark={counts.get(c.session_id)?.running ?? false} keepTrailing leading={leading} onMenu={onConvMenu} menuLabel={t("conversation-menu.actions")} noNativeDrag={noDrag} background={assistant?.background_supervisor} taskChats={taskChats} />;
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
    return <SessionRow key={d.id} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={mid && sid ? { name: "session", mid, sid } : null} go={go} label={label} isDirection={orthogonal} directionId={d.id} hint={directionHint(counts.get(d.id), t) || undefined} hintFull showState={false} workingMark={counts.get(d.id)?.running ?? false} keepTrailing leading={leading} noNativeDrag={noDrag} />;
  };

  // a chat's counts (in progress, waiting on you) stay beside its ⋯ (#6214); a plain chat's time gives way to it on hover
  const conversationRow = (c: Session, reserveSlot: boolean, waiting = false, pinned = false, noNativeDrag = false, dragHeaderProps?: DirectionDragHeaderProps) => {
    const id = c.session_id;
    const temporary = !waiting && !pinned && id === activeOffWindowId;
    const to = conversationPage(id, c.machine_id, c.manager, undefined, temporary && c.machine_id !== assistantMachine);
    if (orthogonal && isLeader(id)) {
      const entry: SidebarDirectionEntry = { id, conversation: c };
      return <SidebarDirectionRow key={id} id={id} name={directionName(entry)} reserveSlot={reserveSlot} directionTree={directionTree ?? null} isHiddenFiledSession={isHiddenFiledSession} dragHeaderProps={dragHeaderProps} reg={reg} hover={hover} go={go} onNavigate={onNavigate} row={directionRow(entry, to, noNativeDrag)} />;
    }
    const node = conversationTrees.get(id);
    const label = conversationTitle(c);
    const hint = directionHint(counts.get(id), t) || undefined;
    const movableToAgents = !isLeader(id) && canMoveConversationToAgents(c, assistant, readOnlySession);
    const wrappedDragHeader: DirectionDragHeaderProps | undefined = dragHeaderProps && movableToAgents ? {
      ...dragHeaderProps,
      onDragStart: (e) => {
        dragHeaderProps.onDragStart(e);
        startPlacementDrag({ sid: id, mid: c.machine_id, from: "chats", title: label }, e.dataTransfer);
      },
      onDragEnd: () => {
        dragHeaderProps.onDragEnd();
        endPlacementDrag();
      },
    } : dragHeaderProps;
    const draw = (leading?: React.ReactNode) => {
      const row = (
        <SessionRow key={id} s={c} k={`j:${id}`} reg={reg} hover={hover} active={activeKey === `j:${id}`} to={to} go={go} label={label} arrangeId={!canArrangeRecent || waiting || temporary || pinned ? undefined : id} directionId={node?.id} workingMark={node?.running} hint={hint} hintFull keepTrailing={Boolean(hint)} showState={false} leading={leading} onMenu={onConvMenu} menuLabel={t("conversation-menu.actions")} noNativeDrag={noNativeDrag} moveToAgents={movableToAgents} background={assistant?.background_supervisor} taskChats={taskChats} />
      );
      return wrappedDragHeader ? <div data-direction-drag-handle={id} {...wrappedDragHeader}>{row}</div> : row;
    };
    return conversationTreeEnabled || reserveSlot ? (
      <SidebarConversationRow key={id} id={id} name={label} node={conversationTreeEnabled ? node : undefined} reserveSlot={reserveSlot} isHiddenFiledSession={isHiddenFiledSession} reg={reg} hover={hover} go={go} onNavigate={onNavigate} row={draw} />
    ) : draw();
  };

  const historyRoute: Route = { name: "history" };
  const allChatsCount = (unarchived > 0 || assistant?.sidebar?.unarchived_chat_count === 0) && <GroupCount n={unarchived} label={t("sidebar.unarchived_chat_count", { count: unarchived })} className="ml-auto shrink-0" />;
  const allChatsFooter = (
    <SidebarFooterLink
      ref={historyRef}
      data-ui-placement={NAV_CONVERSATION_VIEW_ALL}
      label={t("sidebar.view_all_chats")}
      href={href(historyRoute)}
      onClick={openAllChats(historyRoute)}
      onMouseEnter={() => hover("history")}
      onFocus={() => hover("history")}
      onBlur={() => hover(null)}
      aria-current={activeKey === "history" || allChats !== null ? "page" : undefined}
      aria-haspopup={narrow ? undefined : "dialog"}
    >
      {allChatsCount}
    </SidebarFooterLink>
  );
  // the cap's row (#28535): what it folds away, by kind; open, Show less in the same place. It looks like View all
  // chats below it (SidebarFooterLink): the words, then a chevron, which turns around while the rest is shown; the
  // whole row is the button, 44 px tall under a finger.
  const alwaysFold = plan.foldAt && (
    // folds the sidebar's chat rows in place
    <button type="button" data-always-fold aria-expanded={alwaysOpen} onClick={() => setAlwaysOpen((open) => !open)} className="relative z-10 flex w-full sidebar-row items-center gap-1 rounded-row px-2 text-left text-label font-medium text-ink-3 transition-colors hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent motion-reduce:transition-none [@media(pointer:coarse)]:min-h-11">
      <span className="min-w-0">{alwaysOpen ? t("sidebar.show_less") : foldedLabel(plan.folded)}</span>
      <Icon name="chevronRight" size={11} stroke={2.2} className={cx("shrink-0 transition-transform motion-reduce:transition-none", alwaysOpen && "rotate-180")} />
    </button>
  );
  const hasRowDisclosure = (c: Session) => (orthogonal && isLeader(c.session_id) && Boolean(directionTree?.directions.some((d) => d.id === c.session_id && !d.secretary))) || hasConversationChildren(c);
  const pinnedSlots = pinnedChats.some(hasRowDisclosure) || externalDirections.some((d) => Boolean(directionTree?.directions.some((n) => n.id === d.id && !n.secretary)));
  const recentSlots = recent.some(hasRowDisclosure);
  const waitingSlots = waitingChats.some(hasRowDisclosure);
  const recentContent = (
    <>
      {recent.map((c) => conversationRow(c, recentSlots))}
      {plan.foldAt === "recent" && alwaysFold}
      {convPlacement.showViewAll && allChatsFooter}
    </>
  );
  // a held row moves within and between the groups and Recent: one list for the drag (hold-arrange.ts)
  const arrange = canArrangeRecent ? { onPointerDown: arrangeDown, onPointerEnter: preloadHoldArrange } : {};

  const mainChat = { active: activeKey === "persona", go, main: assistant?.main ? (conversationOf(assistant.main) ?? mainConversation) : mainConversation, chord: bindings.persona, waiting: mainWaiting.count, badge: mainCounts.needs_you, background: conversationTreeEnabled ? mainCounts : undefined, onMenu: onMainMenu, reg };
  // If an explicit locate targets a BotMux-hidden Agent while showPending is active, report filter-hidden without leaving Pending.
  useEffect(() => {
    const req = locate.request;
    if (!showPending || !req?.session) return;
    const target = getSession(req.session.machineId, req.session.sessionId);
    if (botmuxHiddenForLocate && target && isBotmux(target)) {
      locate.contextValue.report(req.id, "hidden-by-filter");
    }
  }, [showPending, locate.request, locate.contextValue, botmuxHiddenForLocate]);
  return (
    <LocateGeneration.Provider value={locate.locateGen}>
    <SidebarLocateContext.Provider value={locate.contextValue}>
    <SidebarConversationsPlacementContext.Provider value={convPlacement}>
    <InSidebarRoot.Provider value>
    <aside ref={sidebarRoot} data-sidebar-root data-sidebar-hover-card={convPlacement.showHoverCard ? undefined : "off"} className="@container flex h-full w-full flex-col bg-canvas">
      <div className="px-2.5 pt-2.5">
        {/* the head: the assistant, then search (⌘K) as an icon beside it, then the fold to the rail; the main chat is
            Persona chats' first row (a phone's drawer keeps its icon here, where the rows are further down) */}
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
                  className={cx(SIDEBAR_HEADER_BTN, "text-ink-2", labeled ? SIDEBAR_HEADER_LABELED : "size-7")}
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
                  className={cx(SIDEBAR_HEADER_BTN, labeled ? SIDEBAR_HEADER_LABELED : "size-7", route.name === "split" ? "bg-hover text-ink" : "text-ink-2")}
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
          {(narrow || !chats) && <PersonaRow {...mainChat} />}
          {/* folds the column to the rail of icons (a wide screen; macOS desktop hosts it in MacBayTools; the drawer closes by its scrim) */}
          {!narrow && !hideCollapse && <CollapseButton collapsed={false} chord={bindings["left-sidebar"]} />}
        </div>
      </div>

      {/* scroll-pt: a row reached by Tab doesn't stop under the pinned Persona row — about 62px with its 主对话 line
          (4 + 48 + 1 gap + 1 line + 8 margins), 58px on a coarse pointer (44px touch row): 64px covers both */}
      {/* isolate: the rows' own layers (the sticky Persona row and group headers at z-30, chips, segments) stay inside this
          column, so the usage popover that opens upward over it from the bottom is never drawn under them */}
      <div className="relative flex min-h-0 flex-1 flex-col">
      <div ref={nav} data-sidebar-rows onMouseOver={hoverOver} onMouseLeave={() => hover(null)} onPointerEnter={preloadRowMenu} onFocus={preloadRowMenu} className="relative isolate flex min-h-0 flex-1 flex-col scroll-pt-16 px-2.5">
        <div ref={track} data-row-scroller data-sidebar-scroller className="relative min-h-0 flex-1 -mx-2.5 overflow-x-hidden overflow-y-auto overscroll-contain px-2.5 pb-3">
        {highlight}
        {narrow ? (
          <>
            {/* a phone's drawer: the built-in pages as a grid of icons, so its first screen reaches the Agents (#1996) */}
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

        {chats && (
          // a rule over each top-level section (Persona chats, Agents) parts them from what is above
          <PlacementDropZone target="chats" className="mt-2 border-t border-line pt-2">
          <div ref={personaBlock}>
          <Section
            top
            // the rule above gives the room: no section gap over it
            first
            title={<span className={SECTION_TITLE}>{t("sidebar.persona_chats")}</span>}
            folded={personaFolded}
            onToggle={togglePersona}
            chevronOnHover={convPlacement.actions.includes(NAV_CONVERSATION_DISPLAY)}
            // the main chat, first and pinned: never folded away with the other chats
            pinned={!narrow && (
              <div className="mb-1">
                <SidebarMainChatTasks node={secretary} isHiddenFiledSession={isHiddenFiledSession} row={(leading) => <PersonaRow {...mainChat} row leading={leading} />} reg={reg} hover={hover} go={go} onNavigate={onNavigate} />
              </div>
            )}
            // New chat lives with the chats it makes (#3231, after #2303 moved it above the main chat): the "+" icon at
            // the end of the section's title, matching Agents' add button, folded or not
            right={
              <>
                {/* folded, what the leaders have going stays: the working arc while anything under one runs, and their
                    tasks waiting on you (#6626: the arc, never "在做 N" as well) */}
                {convPlacement.showStatusCounts && (countsLabel(leaderTotal, t) || userCheckLabel(leaderTotal, t) || (personaFolded && leaderTotal.running)) && (
                  <span data-direction-counts data-ui-placement={NAV_CONVERSATION_STATUS_COUNTS} data-running={leaderTotal.running || undefined} className="flex min-w-0 items-center gap-1 text-[11px] tabular-nums text-ink-3">
                    {leaderTotal.running && <StatusMark state="working" size="sm" />}
                    {countsLabel(leaderTotal, t) && <span className="truncate font-semibold text-status-needs-ink">{countsLabel(leaderTotal, t)}</span>}
                    {countsLabel(leaderTotal, t) && userCheckLabel(leaderTotal, t) && <span aria-hidden>·</span>}
                    {userCheckLabel(leaderTotal, t) && <span data-direction-user-check className="truncate">{userCheckLabel(leaderTotal, t)}</span>}
                  </span>
                )}
                {personaFolded && <UnreadTally n={unreadDrawn} />}
                {convPlacement.actions.map((id) =>
                  id === NAV_CONVERSATION_DISPLAY ? (
                    <SidebarRowDisplayButton key={id} placementId={id} />
                  ) : (
                    <SectionAdd key={id} placementId={id} label={t("sidebar.new_chat")} to={{ name: "persona-new" }} go={go} active={activeKey === "j:new"} />
                  ),
                )}
              </>
            }
          >
            {/* A flat list starts at the title's edge. Pinned directions, tags and Recent sit a level in; 等你回复 alone moves nothing in.
                Keep {...arrange} on the shared container so hold-arrange drag-and-drop works across tag groups and Recent (#25940). */}
            <div className={indented ? "sidebar-indent" : undefined} data-conv-indent={useConvIndent ? convIndent.anchor : undefined} style={convIndentStyle} {...arrange}>
              {convPlacement.sectionOrder.map((sectionId) => {
                if (sectionId === NAV_CONVERSATION_PINNED_SECTION) {
                  return showPinnedSection ? (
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
                              ? conversationRow(entry.conversation, pinnedSlots, false, true, orthogonalPinnedEntries.length > 1, dragHeaderProps)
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
                          {showDirectionsSubsection && (
                            <SidebarDirectionsSection directions={directions} nameOf={directionName} renderRow={directionRow} reg={reg} hover={hover} go={go} onNavigate={onNavigate} onReorder={directionsOrder === "manual" ? onReorderDirections : undefined} directionTree={directionTree ?? null} isHiddenFiledSession={isHiddenFiledSession} activeId={activeDirection} counts={counts} />
                          )}
                          {showPinnedChatsSubsection && (
                            <div data-pinned-conversations>
                              <SubHeading label={t("sidebar.pinned_section")} />
                              <div className="sidebar-indent" data-conv-rows="">
                                {pinnedChats.map((c) => conversationRow(c, pinnedSlots, false, true))}
                              </div>
                            </div>
                          )}
                        </>
                      )}
                    </div>
                  ) : null;
                }
                if (sectionId === NAV_CONVERSATION_TAG_GROUPS) {
                  return showTagGroupsSection ? (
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
                if (sectionId === NAV_CONVERSATION_WAITING_SECTION) {
                  return showWaitingSection ? (
                    <div key={sectionId} data-ui-placement={sectionId} data-waiting-chats>
                      <SubHeading label={t("sidebar.waiting_chats")} />
                      <div className={indented ? "sidebar-indent" : undefined} data-conv-rows="">
                        {waitingChats.map((c) => conversationRow(c, waitingSlots, true))}
                        {plan.foldAt === "waiting" && alwaysFold}
                      </div>
                    </div>
                  ) : null;
                }
                if (sectionId === NAV_CONVERSATION_RECENT_SECTION) {
                  if (!showRecentSection) return null;
                  if (hasRecentGroup) {
                    return (
                      <div key={sectionId} data-ui-placement={sectionId}>
                        <div data-arrange-group-head={showTagGroupsSection && canGroup ? "" : undefined} className="rounded-control">
                          <SubHeading
                            label={t("sidebar.recent_chats")}
                            folded={recentFolded}
                            onToggle={toggleRecent}
                            help={t("sidebar.recent_chats_help")}
                            tally={recentFolded && <UnreadTally n={unreadRecent} />}
                          />
                        </div>
                        <Collapse open={!recentFolded} sidebarFold>
                          <div className={indented ? "sidebar-indent" : undefined} data-conv-rows="" inert={recentFolded || undefined} data-arrange-group="">
                            {recentContent}
                          </div>
                        </Collapse>
                      </div>
                    );
                  }
                  if (recent.length > 0) {
                    return (
                      <div key={sectionId} data-ui-placement={sectionId}>
                        <InGroupFill.Provider value>
                          <div className={GROUP_FILL} data-conv-rows={customIndent ? "" : undefined} data-arrange-group="">
                            {recentContent}
                          </div>
                        </InGroupFill.Provider>
                      </div>
                    );
                  }
                  return convPlacement.showViewAll ? (
                    <div key={sectionId} data-ui-placement={sectionId} data-conv-rows="">{allChatsFooter}</div>
                  ) : null;
                }
                return null;
              })}
              {!showRecentSection && convPlacement.showViewAll && <div data-conv-rows="">{allChatsFooter}</div>}
            </div>
          </Section>
          </div>
          </PlacementDropZone>
        )}

        {/* kept mounted once opened (lazyDialog), so closing plays its way out instead of vanishing */}
        <AllChatsPopover open={allChats !== null} onClose={closeAllChats} anchor={allChats} main={mainChat.main} chats={listedChats} background={assistant?.background_supervisor} taskChats={taskChats} activeKey={activeKey} routeOf={chatRoute} />

        <PersonalAgents reg={reg} hover={hover} activeKey={activeKey} go={go} />

        {active && agentsPlacement.showSection && (showPending ? <PlacementDropZone target="agents"><PendingAgents route={route} reg={reg} hover={hover} go={go} onNewAgent={onNewAgent} onNavigate={onNavigate} agentsPlacement={agentsPlacement} onShowAgents={workBrowserReady && codeProjectsLabs && !agentsPageInDrawer ? showAgentBrowser : undefined} onCodeProjects={codeProjectsLabs && chats && !agentsPageInDrawer ? () => { setChatList(false); setCodeProjectsView(true); setAgentBrowser(true); } : undefined} /></PlacementDropZone>
          : !agentsPageInDrawer && <PlacementDropZone target="agents" className="mt-4 border-t border-line pt-2"><AgentsBlock reg={reg} hover={hover} activeKey={revealKey} go={go} onNewAgent={onNewAgent} onNavigate={onNavigate} workspaceActions={workspaceActions} foldable catalogNow={agentBrowser} showPendingChoice={workBrowserReady && codeProjectsLabs} onShowPending={showPendingBrowser} agentsPlacement={agentsPlacement} conversations={chats ? (codeProjects ? ungroupedChats : NO_CONVERSATIONS) : undefined} renderConversation={(c) => conversationRow(c, false)} arrangeConversationDown={canArrangeRecent ? arrangeDown : undefined} preloadConversationArrange={canArrangeRecent ? preloadHoldArrange : undefined} /></PlacementDropZone>)}
        {active && !agentsPlacement.showSection && showPending && !agentsPageInDrawer && (
          <>
            {agentsPlacement.showHistory && <NavRow k="work:all" placementId={NAV_SIDEBAR_HISTORY} reg={reg} hover={hover} active={false} to={{ name: "terminal" }} go={go} label={t("work-entry.all")} icon={HISTORY_ICON} />}
            {shellEntry && agentsPlacement.showTerminal && <NavRow k="shell" placementId={NAV_SIDEBAR_TERMINAL} reg={reg} hover={hover} active={route.name === "shell"} to={{ name: "shell" }} go={goShell} label={t("sidebar.nav_shell")} icon="terminal" />}
          </>
        )}
        {!workBrowserReady && agentsPlacement.showHistory && <NavRow k="terminal" placementId={NAV_SIDEBAR_HISTORY} reg={reg} hover={hover} active={activeKey === "terminal"} to={{ name: "terminal" }} go={go} label={t("work-entry.title")} icon={HISTORY_ICON} />}
        {/* Terminal (/shell) beside History: in the Pending section when that is drawn, else here (lib/shell-entry.ts) */}
        {shellEntry && agentsPlacement.showTerminal && (!workBrowserReady || (active && !showPending && !agentsPageInDrawer)) && <NavRow k="shell" placementId={NAV_SIDEBAR_TERMINAL} reg={reg} hover={hover} active={route.name === "shell"} to={{ name: "shell" }} go={goShell} label={t("sidebar.nav_shell")} icon="terminal" />}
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
              order={canArrangeRecent && activeSession.session_id !== activeOffWindowId && ownChats.includes(activeSession) ? ownChats : undefined}
              leaderOrder={!orthogonal && directionsOrder === "manual" && isLeader(activeSession.session_id) && directionIds.length > 1 ? directionIds : undefined}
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

/** Drop target wrapping Persona chats or Agents for dragging eligible Lark conversations across sections (#37843). */
function PlacementDropZone({
  target,
  className,
  children,
}: {
  target: "agents" | "chats";
  className?: string;
  children: React.ReactNode;
}) {
  const drag = useActivePlacementDrag();
  const [over, setOver] = useState(false);
  const accepts = Boolean(drag && drag.from !== target);
  useEffect(() => {
    if (!accepts) setOver(false);
  }, [accepts]);
  const handleDrop = (e: React.DragEvent<HTMLDivElement>) => {
    const payload = readPlacementDrag(e.dataTransfer);
    setOver(false);
    endPlacementDrag();
    if (!payload || payload.from === target) return;
    e.preventDefault();
    e.stopPropagation();
    const st = getState();
    const session = (payload.mid ? getSession(payload.mid, payload.sid) : undefined)
      ?? st.assistant?.conversations.find((c) => c.session_id === payload.sid)
      ?? {
        session_id: payload.sid,
        machine_id: payload.mid || st.assistant?.machine_id || "",
        listed_in_agents: payload.from === "agents",
      };
    void import("../../../lib/conversation-placement-save").then((m) =>
      m.moveConversationPlacement(session, target),
    );
  };
  return (
    <div
      data-sidebar-agents-dropzone={target === "agents" ? "" : undefined}
      data-sidebar-chats-dropzone={target === "chats" ? "" : undefined}
      data-placement-over={over ? "true" : undefined}
      onDragOver={(e) => {
        const payload = readPlacementDrag(e.dataTransfer);
        if (!payload || payload.from === target) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = "move";
        if (!over) setOver(true);
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setOver(false);
      }}
      onDrop={handleDrop}
      className={cx(
        className,
        accepts && "rounded-card ring-1 ring-inset ring-accent/40 transition-colors",
        over && "bg-accent-tint/50 ring-2 ring-accent",
      )}
    >
      {accepts && (
        <div
          data-placement-drop-hint={target}
          className={cx(
            "mb-1.5 flex items-center justify-center rounded-control border border-dashed px-2 py-1 text-[11px] font-medium transition-colors",
            over ? "border-accent bg-accent-tint text-accent-ink" : "border-accent/40 bg-surface/60 text-ink-2",
          )}
        >
          {t(target === "agents" ? "sidebar.drop_to_agents" : "sidebar.drop_to_persona_chats")}
        </div>
      )}
      {children}
    </div>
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
      {loaded && !rows.length && <p className="px-2 py-1.5 text-[12px] text-ink-3">{t("work-entry.pending_empty")}</p>}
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

/** The phone's "Agents" page (#1996): the sidebar's Agents block, the same components, filling the page. */
export function AgentsList(props: AgentsListProps) {
  const derivedNav = useSidebarDerivedNav();
  if (!derivedNav) return <AgentsListDefault {...props} />;
  return (
    <Suspense fallback={<AgentsListDefault {...props} />}>
      <LazyAgentsListDerived {...props} />
    </Suspense>
  );
}

function AgentsListDefault({ route, onNewAgent, workspaceActions }: AgentsListProps) {
  const activeKey = useActiveKey(route);
  const { nav, reg, hover, hoverOver, highlight } = useSidebarGlide(activeKey);
  const go = useGo();
  const agentsPlacement = projectSidebarAgents(usePublicUIPlacements(), useMedia(NARROW) ? "compact" : "regular");
  // no computer and nothing to list (docs/assistant/onboarding.md 4.5): the machines page's empty state, not a bare title
  const bare = useStore((s) => s.loaded && s.machines.length === 0 && Object.keys(s.launches).length === 0);
  const none = useAgentSessions().length === 0 && bare;
  const adding = useAddComputer();
  // Back from an Agent it opened lands where the list was; a fresh visit starts at the top
  const scroller = useRef<HTMLDivElement>(null);
  useScrollMemory(scroller, "/agents");
  return (
    <div className="relative flex h-full flex-col">
      <div ref={scroller} data-row-scroller className="min-h-0 flex-1 overflow-x-hidden overflow-y-auto overscroll-contain">
        <div ref={nav} onMouseOver={hoverOver} onMouseLeave={() => hover(null)} className="relative mx-auto max-w-[640px] px-2.5 pb-6">
          {highlight}
          {none ? <NoComputers body={t("agentspage.no_computers_body")} onAdd={adding.open} /> : <AgentsBlock agentsPlacement={agentsPlacement} reg={reg} hover={hover} activeKey={activeKey} go={go} onNewAgent={onNewAgent} workspaceActions={workspaceActions} add={false} />}
          <NavRow k="terminal" reg={reg} hover={hover} active={activeKey === "terminal"} to={{ name: "terminal" }} go={go} label={t("work-entry.title")} icon={HISTORY_ICON} />
        </div>
        {adding.dialog}
      </div>
    </div>
  );
}

/** A group of pages #9071 brought (an extension's or the user's own), folding under its own title (#2524), each fold
 *  kept apart. The Pages themselves are the grid (NavGrid) and the head's menu. */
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

/** How many columns the page grid has for `n` pages: one row up to 6, then two even rows (8 → 4 + 4), at most 6 to a row. */
export function navGridColumns(n: number): number {
  return Math.max(1, n <= 6 ? n : Math.min(6, Math.ceil(n / 2)));
}


/** The pages as a row or two of icons, in the sidebar and a phone's drawer: one tap away like a list, a third of its height. */
export function NavGrid({ pages, more = [], activeKey, go, onNavigate }: { pages: NavPage[]; more?: NavPage[]; activeKey: string; go: GoFn; onNavigate?: () => void }) {
  const [menu, setMenu] = useState<HTMLElement | null>(null);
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
            className={cx("relative z-10 flex min-h-12 min-w-0 flex-col items-center justify-center gap-1 rounded-[9px] py-1.5 transition-[background-color,transform] duration-150 active:scale-[0.96]", p.k !== "settings" && "px-0.5", active ? "bg-hover" : "hover:bg-hover")}
          >
            <span className={cx("relative", active ? "text-ink" : "text-ink-3")} style={pageIconStyle(p.color, active)}>
              <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={17} templateSize={17} stroke={1.8} />
              {p.badge !== undefined && (
                <span className={cx("absolute -top-1.5 left-2.5 flex h-4 min-w-4 items-center justify-center whitespace-nowrap rounded-full px-1 text-[10px] font-semibold tabular-nums", BADGE_CLASS[p.badgeTone ?? "accent"])}>{p.badge}</span>
              )}
            </span>
            <span className={cx("w-full truncate text-center text-[11px] leading-tight", active ? "font-medium text-ink" : "text-ink-2")}>{p.short ?? p.label}</span>
          </a>
        );
      })}
      {more.length > 0 && (
        // keeps tucked navigation pages reachable
        <button
          type="button"
          onClick={(e) => setMenu(menu ? null : e.currentTarget)}
          aria-haspopup="menu"
          aria-expanded={!!menu}
          aria-label={morePagesLabel(more)}
          className={cx("relative z-10 flex min-h-12 min-w-0 flex-col items-center justify-center gap-1 rounded-[9px] px-0.5 py-1.5 transition-[background-color,transform] duration-150 active:scale-[0.96]", moreActive || menu ? "bg-hover" : "hover:bg-hover")}
        >
          <span className={cx("relative", moreActive ? "text-ink" : "text-ink-3")}>
            <Icon name="more" size={17} stroke={1.8} />
            {moreBadge && <span aria-hidden className={cx("absolute -top-0.5 -right-1 size-2 rounded-full ring-2 ring-canvas", DOT_CLASS[moreBadge.badgeTone ?? "accent"])} />}
          </span>
          <span className={cx("w-full truncate text-center text-[11px] leading-tight", moreActive ? "font-medium text-ink" : "text-ink-2")}>{t("sidebar.more_pages")}</span>
        </button>
      )}
      {menu &&
        // lists the tucked navigation pages
        <Menu anchor={menu} onClose={() => setMenu(null)} align="right" width={220} header={t("sidebar.more_pages")} items={morePagesMenu(more, activeKey, onNavigate)} />}
    </nav>
  );
}

/** The sidebar's "Agents": grouping, the quick filter, "Pinned", "Starting", the groups (spaces, machines, repositories,
 *  states or todos) and "Recent". The drawer and the phone's Agents page both show it. `add`: the title row's "+". */
/** What Settings › Agents turned on and what the Filter holds, read once by AgentsBlock for whichever list it draws. */
type AgentsDisplayProps = { dimFilters: AgentDimensionFilters; chatList: boolean; /** the hub's display settings, for the ⋯ menu's switches (null: an older hub, or not read yet) */ displayValue: AgentsDisplay | null };
type GroupingItem = { key: SidebarGrouping; label: string; short: string };
type AgentsBlockProps = { workspaceActions?: WorkspaceTreeActions; reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn; onNewAgent: () => void; onNavigate?: () => void; add?: boolean; foldable?: boolean; catalogNow?: boolean; chooseGrouping?: ChooseSidebarGrouping; codeProjectsActive?: boolean; showPendingChoice?: boolean; onShowPending?: () => void; agentsPlacement?: ProjectedSidebarAgents; conversations?: readonly Session[]; renderConversation?: (s: Session) => React.ReactElement; arrangeConversationDown?: (e: React.PointerEvent<HTMLElement>) => void; preloadConversationArrange?: () => void; /** Resolved by AgentsBlock and passed to the selected list renderer. */ availableGroupings?: readonly GroupingItem[] };

/** The to-dos could not be read and none are known (audit item 27): By to-do has nothing to group by, so it shows By
 *  status for now, saying why with Retry (TodosUnread); a later read that answers brings it back. */
const useTodosUnread = () => useStore((s) => s.todosError !== null && s.todos.length === 0);

/** By to-do while its to-dos cannot be read: why the list is by status instead, and Retry. */
function TodosUnread() {
  const error = useStore((s) => s.todosError) ?? "";
  return <ListError text={t("sidebar.todos_read_failed")} original={error || undefined} onRetry={() => void refreshTodos()} />;
}

let highlightsUnsupported = false;
const highlightsSupportListeners = new Set<() => void>();
const readHighlightsUnsupported = () => highlightsUnsupported;
const subHighlightsUnsupported = (f: () => void) => { highlightsSupportListeners.add(f); return () => { highlightsSupportListeners.delete(f); }; };
function markHighlightsUnsupported() {
  if (highlightsUnsupported) return;
  highlightsUnsupported = true;
  highlightsSupportListeners.forEach((f) => f());
}
onCredentialChange(() => {
  if (!highlightsUnsupported) return;
  highlightsUnsupported = false;
  highlightsSupportListeners.forEach((f) => f());
});
/** Tests: clear any cached 404 fallback state for the Highlights endpoint. */
export function resetHighlightsUnsupportedForTest() {
  highlightsUnsupported = false;
  highlightsSupportListeners.forEach((f) => f());
  resetAgentChunkHighlightsUnsupported();
}
function useHighlightsEnabled(): boolean {
  const on = useStore((s) => s.assistant?.agents_highlights === true);
  const unsupported = useSyncExternalStore(subHighlightsUnsupported, readHighlightsUnsupported, () => false);
  return on && !unsupported;
}

type HighlightsMod = typeof import("../../agents/HighlightsList");
let highlightsLoader: () => Promise<HighlightsMod> = () => import("../../agents/HighlightsList");
let loadedHighlights: HighlightsMod | null = null;
let loadingHighlights: Promise<HighlightsMod> | null = null;
/** Tests: override the lazy Highlights chunk loader and reset its cache. */
export function setHighlightsLoaderForTest(loader: (() => Promise<HighlightsMod>) | null) {
  highlightsLoader = loader ?? (() => import("../../agents/HighlightsList"));
  loadedHighlights = null;
  loadingHighlights = null;
  setAgentChunkHighlightsLoader(loader);
}
function useHighlightsModule(enabled: boolean): { mod: HighlightsMod | null; error: { message: string; chunk: boolean } | null; retry: () => void } {
  const [mod, setMod] = useState<HighlightsMod | null>(() => loadedHighlights);
  const [error, setError] = useState<{ message: string; chunk: boolean } | null>(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!enabled || mod) return;
    let live = true;
    const req = (loadingHighlights ??= highlightsLoader().then((m) => { loadedHighlights = m; return m; }));
    req.then(
      (m) => { if (live) { setError(null); setMod(m); } },
      (err: unknown) => {
        if (loadingHighlights === req) loadingHighlights = null;
        if (reloadForStaleChunk(err)) return;
        const chunk = isChunkError(err);
        reportBoundary(err, "sidebar_agent_highlights", chunk);
        if (live) setError({ message: err instanceof Error ? err.message : String(err), chunk });
      },
    );
    return () => { live = false; };
  }, [enabled, mod, attempt]);
  const retry = useCallback(() => { setError(null); setAttempt((n) => n + 1); }, []);
  return enabled ? { mod, error, retry } : { mod: null, error: null, retry };
}

/** The Agents block, as Forward to lists its Agents (lib/sidebar-order.ts, #28723): every row notes itself through `reg`,
 *  and a mark at its top keeps the order it had once it goes (a phone's drawer closing). */
function AgentsBlock(props: AgentsBlockProps) {
  const reg = useMemo(() => orderedReg(props.reg), [props.reg]);
  return <SidebarOrderScope.Provider value><SidebarOrderMark /><ChosenAgentsBlock {...props} reg={reg} /></SidebarOrderScope.Provider>;
}

function ChosenAgentsBlock(props: AgentsBlockProps) {
  const bounded = useStore((s) => supportsPagedAgents(s.features));
  const byTodo = useStore((s) => s.features.includes(SESSIONS_TODO_FEATURE));
  const todosSupported = useStore((s) => s.todosSupported);
  const todosUnread = useTodosUnread();
  // never reached since the page opened (the page's Offline, the same flag): the complete list's block says so (the
  // paged one would only load), whatever features an earlier login left (audit item 36)
  const hubUnreachable = useHubUnreachable();
  const pins = useStore((s) => s.pins);
  const highlightsEnabled = useHighlightsEnabled();
  const dimFilters = useAgentListFilters();
  const chatList = useChatList();
  const displayValue = useAgentsDisplay().value;
  const [local, setGrouping] = useState(() => storedValue("persona.agentGrouping"));
  const codeProjectsEnabled = useCodeProjectsEnabled();
  const storedCodeProjectsView = useCodeProjectsView();
  useEffect(() => onGrouping((g) => {
    setCodeProjectsView(false);
    setGrouping(g);
  }), []);
  // the hub's grouping, one arrangement on every device (#18750); one this browser does not offer keeps its own
  const hubGrouping = useHubGrouping();
  const stored = hubGrouping && AGENT_GROUPINGS.some((x) => x.key === hubGrouping) ? hubGrouping : local;
  const fallbackGrouping = agentGrouping(storedValue(PREVIOUS_GROUPING_KEY));
  const grouping: AgentGrouping = stored === "highlights" ? (highlightsEnabled ? "highlights" : fallbackGrouping) : agentGrouping(stored);
  const display: AgentsDisplayProps = { dimFilters, chatList, displayValue };
  const chooseGrouping = useCallback<ChooseSidebarGrouping>((g) => {
    if (g === CODE_PROJECTS_GROUPING) {
      setCodeProjectsView(true);
      props.hover(null);
      return;
    }
    if (g === "pending") {
      setCodeProjectsView(false);
      props.onShowPending?.();
      props.hover(null);
      return;
    }
    setCodeProjectsView(false);
    if (g !== "highlights") storeValue(PREVIOUS_GROUPING_KEY, g);
    storeValue("persona.agentGrouping", g);
    setGrouping(g);
    if (g !== "highlights") shareGrouping(g);
    // By to-do while its to-dos cannot be read (shown by status): the tap reads them again, as the note's Retry does
    const { todosError, todos } = getState();
    if (g === "todo" && todosError !== null && todos.length === 0) void refreshTodos();
    props.hover(null);
  }, [props.hover, props.onShowPending]);
  // undefined: a standalone Agent list with no Assistant row renderer. An empty array is still a valid sidebar scope.
  const canPlaceConversations = props.conversations !== undefined && Boolean(props.renderConversation);
  const availableGroupings = useGroupings(codeProjectsEnabled && canPlaceConversations, props.showPendingChoice);
  const codeProjectsActive = codeProjectsEnabled && storedCodeProjectsView && canPlaceConversations;
  const effectiveGrouping: SidebarGrouping = codeProjectsActive ? CODE_PROJECTS_GROUPING : grouping;
  // several assistants: the list is the current one's (docs/assistant/managers.md "Clients"), which the hub's paged list
  // cannot ask for, so the complete list is read and filtered here
  const several = useScope().several;
  // a reload: the last list this browser showed, at once, until the hub answers (lib/agents-snapshot.ts). By to-do and
  // Highlights need what the hub sends with it, so the snapshot is drawn by machine
  const snapshot = useAgentsSnapshot();
  if (snapshot) {
    const kept: OrdinaryAgentGrouping = effectiveGrouping === CODE_PROJECTS_GROUPING ? "repo" : effectiveGrouping === "highlights" || effectiveGrouping === "todo" ? "machine" : effectiveGrouping;
    return <LegacyAgentsBlock {...props} {...display} codeProjectsActive={effectiveGrouping === CODE_PROJECTS_GROUPING} grouping={kept} hubUnreachable={hubUnreachable} chooseGrouping={chooseGrouping} availableGroupings={availableGroupings} snapshot={snapshot} />;
  }
  if (effectiveGrouping === "highlights") {
    return (
      <HighlightsAgentsBlock
        {...props}
        {...display}
        hubUnreachable={hubUnreachable}
        chooseGrouping={chooseGrouping}
        fallbackGrouping={fallbackGrouping}
        availableGroupings={availableGroupings}
      />
    );
  }
  // Code projects always uses the complete repository tree, including on a hub whose ordinary grouping would be paged.
  // a hub without todos shows by machine, a by-todo choice kept for when it has them; to-dos that cannot be read, by
  // status until they can
  const ordinaryShown: OrdinaryAgentGrouping = todosSupported === false && grouping === "todo" ? "machine" : todosUnread && grouping === "todo" ? "state" : grouping === "highlights" ? fallbackGrouping : grouping;
  const shown: OrdinaryAgentGrouping = codeProjectsActive ? "repo" : ordinaryShown;
  const legacyGrouping: OrdinaryAgentGrouping = codeProjectsActive ? "repo" : grouping === "highlights" ? fallbackGrouping : grouping;
  // One set of groupings either way (#6662): the paged list draws them all but By repository, whose worktree level needs
  // every session, and By to-do only on a hub that lists sessions by to-do; pins need the complete list too.
  // A filter or view the hub's paged list cannot ask for (model, pinned, search scope, several computers, the chat list…)
  // is answered by the complete list, which has every one of them: never a filter that half works
  const paged = shown !== "state" && pagedAgentList({ bounded, byTodo, todosSupported, pins, stored, several }) && !chatList && pagedFilterOf(dimFilters) !== null;
  // `shown !== "repo"` only tells TypeScript what pagedAgentList already rules out
  return paged && shown !== "repo" && !hubUnreachable ? <BoundedAgentsBlock {...props} {...display} grouping={shown} todosUnread={todosUnread && grouping === "todo"} chooseGrouping={chooseGrouping} availableGroupings={availableGroupings} />
    : <LegacyAgentsBlock {...props} {...display} codeProjectsActive={codeProjectsActive} grouping={legacyGrouping} hubUnreachable={hubUnreachable} chooseGrouping={chooseGrouping} availableGroupings={availableGroupings} />;
}

function HighlightsAgentsBlock({
  reg, hover, activeKey, go, onNewAgent, onNavigate, add = true, foldable = false,
  hubUnreachable, chooseGrouping, fallbackGrouping, dimFilters, displayValue, availableGroupings, agentsPlacement = DEFAULT_SIDEBAR_AGENTS,
}: AgentsBlockProps & AgentsDisplayProps & {
  hubUnreachable: boolean;
  chooseGrouping: ChooseSidebarGrouping;
  fallbackGrouping: OrdinaryAgentGrouping;
}) {
  const locateCtx = useSidebarLocateContext();
  const locateReq = locateCtx.request;
  const botmuxHidden = useBotmuxHidden();
  const locateSession = locateReq?.session ? getSession(locateReq.session.machineId, locateReq.session.sessionId) : undefined;
  const hiddenByFilter = Boolean(locateReq?.session && botmuxHidden && locateSession && isBotmux(locateSession));
  useEffect(() => {
    if (locateReq?.session && hiddenByFilter) locateCtx.report(locateReq.id, "hidden-by-filter");
  }, [locateReq, hiddenByFilter, locateCtx]);
  const [blockFolded, toggleBlock] = useFolded("agents", false, { all: false, holds: dimFilters.query.trim() !== "" || (Boolean(locateReq?.session) && !hiddenByFilter) });
  const folded = foldable && blockFolded;
  const ordinaryGroupings = useGroupings();
  const groupings = availableGroupings ?? ordinaryGroupings;
  const groupsRef = useRef<HTMLDivElement>(null);
  const listMenu = useMenu();
  const archives = useStore((s) => s.features.includes(AGENT_ARCHIVES_FEATURE)) && agentsPlacement.showArchives;
  const sort = useAgentSort();
  const rowStyle = useAgentRowStyle();
  const foldItem = useGroupFoldItem({ groups: groupsRef, onAction: () => hover(null), block: foldable ? { folded, toggle: toggleBlock } : undefined });
  const listItems = [...(foldItem ? [foldItem] : []), ...agentListItems({ archives, hover, onNavigate, display: { value: displayValue, sort, rowStyle }, grouping: { groupings, selection: "highlights", onChoose: chooseGrouping } })];
  const { mod, error, retry } = useHighlightsModule(!folded);
  const onViewAll = useCallback(() => chooseGrouping(fallbackGrouping), [chooseGrouping, fallbackGrouping]);
  const onUnsupported = useCallback(() => {
    markHighlightsUnsupported();
    chooseGrouping(fallbackGrouping);
  }, [chooseGrouping, fallbackGrouping]);
  const clearQuery = useCallback(() => setAgentListFilters({ ...dimFilters, query: "" }), [dimFilters]);

  return (
    <div data-sidebar-agents data-ui-placement={NAV_SIDEBAR_AGENTS_SECTION} ref={groupsRef}>
      <SidebarGroup className="mt-3" heading={
        <div data-sidebar-agents-controls className="pb-1">
          <div className={cx("group/sec relative flex sidebar-heading items-center gap-1 px-2", TITLE_ROW_TOUCH)}>
            {foldable ? (
              // folds the Agents list in place
              <button type="button" aria-expanded={!folded} onClick={toggleBlock} className="touch-hit relative z-10 flex min-w-0 flex-1 items-center gap-1 whitespace-nowrap text-left text-submeta font-semibold text-ink-3 hover:text-ink-2">
                <span className="min-w-0 truncate">Agents</span>
                <SidebarFoldChevron open={!folded} className="shrink-0 opacity-0 transition-[opacity,transform] group-hover/sec:opacity-100 [@media(hover:none)]:opacity-100" />
              </button>
            ) : (
              <span className={AGENTS_TITLE}>Agents</span>
            )}
            {!folded && <QuickSortButton sort={sort} hover={hover} />}
            {agentsPlacement.showDisplay && listItems.length > 0 && <ListMenuButton open={Boolean(listMenu.anchor)} onClick={listMenu.open} placementId={NAV_SIDEBAR_AGENTS_DISPLAY} />}
            {add && agentsPlacement.showAdd && <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} placementId={NAV_SIDEBAR_AGENTS_ADD} />}
          </div>
        </div>
      }>
        {listMenu.anchor &&
          // menu for the separate Agents list
          <Menu anchor={listMenu.anchor} onClose={listMenu.close} align="right" items={listItems} />}
        <FoldScope.Provider value={AGENTS_FOLD}>
          <Collapse open={!folded} sidebarFold unclipped>
            <div inert={folded || undefined}>
              {error ? (
                <ListError text={t("sidebar.agents_read_failed")} original={error.message} onRetry={error.chunk ? reloadPage : retry} />
              ) : mod ? (
                <mod.HighlightsList
                  groupsRef={groupsRef}
                  reg={reg}
                  hover={hover}
                  activeKey={activeKey}
                  go={go}
                  query={dimFilters.query}
                  hubUnreachable={hubUnreachable}
                  onClearQuery={dimFilters.query ? clearQuery : undefined}
                  onViewAll={onViewAll}
                  onUnsupported={onUnsupported}
                />
              ) : (
                <ListLoading />
              )}
            </div>
          </Collapse>
        </FoldScope.Provider>
      </SidebarGroup>
    </div>
  );
}

/** The Agents block's title, the paged list's as the complete list's (#6662): unpinning changes nothing above the list. */
/** A top-level section's title (Persona chats, Agents): the sidebar's largest words, a step above the machines and
 *  workspaces inside them, so the sections read as sections and never as one more group. */
const SECTION_TITLE = "text-base font-semibold text-ink";
const AGENTS_TITLE = `min-w-0 flex-1 ${SECTION_TITLE}`;
/** The title row's ⋯ and + keep their 12 px icons on a 28 px box, with a transparent 2 px outset (32 px total).
 *  On a touch screen each takes a real 44 px box 4 px apart, as the fold-all button has: centred touch-hit squares
 *  would overlap and the later button would take the earlier one's taps. */
const TITLE_ICON_TOUCH = "size-7 before:absolute before:-inset-0.5 before:content-[''] [@media(pointer:coarse)]:size-11";
/** A count beside a title-row icon (the ⋯'s filters, the pinned Agents'). */
const TITLE_COUNT = "text-[11px] tabular-nums leading-none";
/** The pinned Agents' button (agents/PinnedQuickChip.tsx): an icon button as the ⋯ and + beside it, so the title keeps
 *  its room in the sidebar's default width. */
const PIN_BUTTON = cx("touch-hit relative z-10 flex shrink-0 items-center justify-center gap-0.5 rounded-[5px] hover:bg-hover hover:text-ink-2", TITLE_ICON_TOUCH);
/** And the row drops its end padding there, so its last box ends where the rows' ⋯ boxes do, its icon in their column. */
const TITLE_ROW_TOUCH = "[@media(pointer:coarse)]:pr-0";

/** The Agents title row's ⋯ (Agent list options): Filter, Collapse all / Expand all, the order, the row style and the
 *  archived Agents. Lit, with the filters' count after it, while something shapes the list (`filter`), as the Filter
 *  button it took in was (2026-12-02). Ordering is stable, not an activity choice (#11801). */
function ListMenuButton({ open, onClick, buttonRef, filter, placementId }: {
  open: boolean;
  onClick: React.MouseEventHandler<HTMLButtonElement>;
  buttonRef?: React.Ref<HTMLButtonElement>;
  filter?: { filters: AgentDimensionFilters; chatList: boolean };
  placementId?: string;
}) {
  const count = filter ? activeFilterCount(filter.filters) : 0;
  const lit = filter ? agentFilterLit(filter.filters, filter.chatList) : false;
  const label = count > 0 ? `${t("sidebar.list_menu")}, ${t("lib-agent-filter.filter")} (${count})` : t("sidebar.list_menu");
  return (
    // opens the separate Agents list menu
    <button ref={buttonRef} type="button" data-ui-placement={placementId} title={label} aria-label={label} aria-haspopup="menu" aria-expanded={open} onClick={onClick} data-testid="agents-list-menu" className={cx("touch-hit relative z-10 flex shrink-0 items-center justify-center gap-0.5 rounded-[5px] hover:bg-hover hover:text-ink-2", TITLE_ICON_TOUCH, lit ? "font-semibold text-accent" : "text-ink-3", open && "bg-hover")}>
      <Icon name="more" size={12} stroke={2} />
      {count > 0 && <span className={TITLE_COUNT}>{count}</span>}
    </button>
  );
}

/** The ⋯'s click: closes the Filter's menu when that is what is open at it, else toggles the ⋯'s own. */
const listMenuClick = (listMenu: { open: (e: React.MouseEvent<HTMLElement>) => void }, filterMenu: AgentFilterMenuControl) =>
  (e: React.MouseEvent<HTMLButtonElement>) => (filterMenu.anchor ? filterMenu.close() : listMenu.open(e));

/** What the ⋯ switches show: the hub's answer (null when unread or an older hub), the order and the row style. */
type ListDisplay = { value: AgentsDisplay | null; sort: AgentSort; rowStyle: AgentRowStyle };
// the iPhone's four row styles (#18851), in its order and words
const ROW_STYLE_CHOICES: { k: AgentRowStyle; label: () => string; icon: IconName }[] = [
  { k: "avatar", label: () => t("sidebar.style_avatar"), icon: "person" },
  { k: "compact", label: () => t("sidebar.style_compact"), icon: "list" },
  { k: "cards", label: () => t("sidebar.style_cards"), icon: "square" },
  { k: "list", label: () => t("sidebar.style_list"), icon: "menu" },
];
const SORTS: { k: AgentSort; label: () => string; hint: () => string; icon: IconName }[] = [
  { k: "smart", label: () => t("sidebar.sort_smart"), hint: () => t("sidebar.sort_smart_hint"), icon: "sparkles" },
  { k: "priority", label: () => t("sidebar.sort_priority"), hint: () => t("sidebar.sort_priority_hint"), icon: "flag" },
  { k: "updated", label: () => t("sidebar.sort_updated"), hint: () => t("sidebar.sort_updated_hint"), icon: "clock" },
  { k: "structural", label: () => t("sidebar.sort_structural"), hint: () => t("sidebar.sort_structural_hint"), icon: "list" },
];

/** One-click sort switcher on the Agents heading row with concise mode hints so each ordering strategy is unmistakable. */
function QuickSortButton({ sort, hover }: { sort: AgentSort; hover: (k: string | null) => void }) {
  const menu = useMenu();
  const active = SORTS.find((o) => o.k === sort) ?? SORTS[1]!;
  const label = t("sidebar.sort_quick_label", { sort: active.label() });
  const items: MenuItem[] = [
    // heading for the Agents sort choices
    { key: "quick-sort-heading", label: t("sidebar.sort_title"), heading: true, onSelect: () => {} },
    ...SORTS.map((o): MenuItem => ({
      key: `quick-sort-${o.k}`,
      label: o.label(),
      hint: o.hint(),
      icon: o.icon,
      radio: true,
      checked: sort === o.k,
      onSelect: () => {
        chooseAgentSort(o.k);
        hover(null);
      },
    })),
  ];
  return (
    <>
      {/* opens the Agents list sort choices */}
      <button
        type="button"
        data-sidebar-sort-btn
        data-sort-mode={sort}
        title={`${label} · ${active.hint()}`}
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        onClick={menu.open}
        className={cx(
          "touch-hit relative z-10 flex shrink-0 items-center justify-center rounded-control hover:bg-hover hover:text-ink-2",
          TITLE_ICON_TOUCH,
          sort === "smart" ? "text-accent" : "text-ink-3",
          Boolean(menu.anchor) && "bg-hover",
        )}
      >
        <Icon name={active.icon} size={12} stroke={2} />
      </button>
      {menu.anchor &&
        // picks the sort order for the Agents list
        <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={264} items={items} />}
    </>
  );
}
/** Local-only By repo switch (#14607): off by default, persisted in this browser. */
type EmptyWorkspacesOption = { show: boolean; onToggle: () => void };

/** The ⋯'s items, the paged list's as the complete list's (#6662), after the Filter and Collapse all / Expand all rows
 *  each list puts first (#6447, 2026-12-02). The order and the row style are the hub's where it keeps them (#18750, #18851); the compact Filter is always available. */
function agentListItems({ archives, hover, onNavigate, display, emptyWorkspaces, grouping }: { archives: boolean; hover: (k: string | null) => void; onNavigate?: () => void; display: ListDisplay; emptyWorkspaces?: EmptyWorkspacesOption; grouping?: GroupingChoice }): MenuItem[] {
  // the order (#18750): on the hub where it keeps one, so every device follows; this browser's own on an older hub
  const sortable = true;
  const hasDisplay = sortable || Boolean(emptyWorkspaces);
  const items: MenuItem[] = [
    // the grouping, first among the ways the list is laid out (the owner, 2026-12-04: off the title row, into the ⋯)
    ...(grouping && grouping.groupings.length > 1 ? [
      // heading for the Agents grouping choices
      { key: "grouping-heading", label: t("sidebar.grouping_header"), heading: true, divider: true, onSelect: () => {} },
      ...grouping.groupings.map((g): MenuItem => ({ key: `grouping-${g.key}`, label: g.label, icon: GROUPING_ICONS[g.key], radio: true, checked: grouping.selection === g.key, onSelect: () => grouping.onChoose(g.key) })),
    ] : []),
    // heading for the Agents sort choices
    { key: "sort-heading", label: t("sidebar.sort_title"), heading: true, divider: true, onSelect: () => {} },
    ...SORTS.map((o): MenuItem => ({ key: `sort-${o.k}`, label: o.label(), icon: o.icon, radio: true, checked: display.sort === o.k, keepOpen: true, onSelect: () => { chooseAgentSort(o.k); hover(null); } })),
    // heading for the Agents row style choices
    { key: "style-heading", label: t("sidebar.style_title"), heading: true, divider: true, onSelect: () => {} },
    ...ROW_STYLE_CHOICES.map((o): MenuItem => ({ key: `style-${o.k}`, label: o.label(), icon: o.icon, radio: true, checked: display.rowStyle === o.k, keepOpen: true, onSelect: () => { chooseAgentRowStyle(o.k); hover(null); } })),
    ...(emptyWorkspaces ? [
      // browser-local filter for the Agents workspaces
      { key: "show-empty-workspaces", label: t("sidebar.show_empty_workspaces"), icon: "folder" as const, checked: emptyWorkspaces.show, keepOpen: true, divider: true, onSelect: () => { emptyWorkspaces.onToggle(); hover(null); } },
    ] : []),
    ...(archives ? [
      { key: "archived", label: t("agentmenus.archived_agents"), icon: "archive" as const, divider: hasDisplay, onSelect: () => { navigate({ name: "agent-archives" }); onNavigate?.(); hover(null); } },
    ] : []),
  ];
  return items;
}

function MarkAllSeenButton({ count, onClick }: { count: number; onClick: () => void }) {
  return (
    <button type="button" data-ui-placement={NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN} onClick={onClick} className="relative z-10 mt-1 flex w-full items-center gap-2 rounded-row px-2 sidebar-row text-left transition-[background-color,transform] duration-100 hover:bg-hover active:scale-[0.98] [@media(pointer:coarse)]:min-h-11">
      <span className="flex size-3.5 shrink-0 items-center justify-center text-green"><Icon name="check" size={13} stroke={2.4} /></span>
      <span className="min-w-0 flex-1 truncate text-[13px] text-ink">{markAllSeenLabel()}</span>
      <span className="shrink-0 text-[11px] whitespace-nowrap text-ink-3 tabular-nums">{stateCount("unread", count)}</span>
    </button>
  );
}

/** The ⋯'s grouping choices: what this hub offers, the one shown, and the choice. */
type GroupingChoice = { groupings: readonly GroupingItem[]; selection: SidebarGrouping; onChoose: ChooseSidebarGrouping };
const GROUPING_ICONS: Record<SidebarGrouping, IconName> = { pending: "inbox", "code-projects": "folder", highlights: "sparkles", todo: "todo", machine: "machine", repo: "branch", space: "folder", state: "activity" };

/** The groupings this hub offers: Highlights first when enabled in Labs, and By to-do only where the hub has to-dos. */
function useGroupings(codeProjects = false, pending = false) {
  const todosSupported = useStore((s) => s.todosSupported);
  const highlightsEnabled = useHighlightsEnabled();
  return useMemo(
    () => [
      ...(pending ? [PENDING_GROUPING_ITEM] : []),
      ...(highlightsEnabled ? [HIGHLIGHTS_GROUPING] : []),
      ...AGENT_GROUPINGS.filter((g) => g.key !== "todo" || todosSupported !== false),
      ...(codeProjects ? [CODE_PROJECTS_GROUPING_ITEM] : []),
    ],
    [codeProjects, highlightsEnabled, pending, todosSupported],
  );
}

/** What each quick filter selects on the paged list (`sessions_quick_filters`, #6662), as the complete list matches them
 *  (lib/agent-filter.ts): Working without the ones that only wait in the background, which have their own chip. */
const QUICK_SELECT: Record<AgentFilter, ListFilters> = {
  all: {}, needs: { state: "needs_you" }, unread: { state: "unread" }, working: { state: "working", waiting: "0" },
  bg_waiting: { state: "working", waiting: "1" }, feishu: { pane_source: "feishu" }, terminal: { pane_source: "terminal" },
};
/** The botmux sessions hidden: every read leaves out their origin (a botmux session is a Lark group's). */
const HIDE_BOTMUX: ListFilters = { exclude_pane_source: "feishu" };
const SHOW_ALL: ListFilters = {};
const NO_COUNTS: FilterCounts = { needs: 0, unread: 0, working: 0, bg_waiting: 0, feishu: 0, terminal: 0 };

/** The paged list's section kind for each grouping it draws (#6662): By project is the space (`group`). */
const PAGED_DIMENSION: Record<Exclude<OrdinaryAgentGrouping, "repo">, GroupDimension> = { todo: "todo", machine: "machine", space: "group", state: "state" };

const NO_EXCLUDED_IDS: ReadonlySet<string> = new Set();


/** The Filter's options on the paged list: the loaded sessions' harnesses, projects and models (the hub counts none of them)
 *  and the hub's own counts of the computers. Only drawn while the Filter is on, so the list does not follow every push
 *  for it otherwise; undefined while the rules that count them load (chatListParts). */
function usePagedFacets(machines: readonly Machine[]): AgentFacetCounts | undefined {
  const parts = chatListParts.useModule();
  const summaryAgents = useAgentSessions();
  const pins = useStore((s) => s.pins);
  const botmuxHidden = useBotmuxHidden();
  const rootCounts = useSyncExternalStore(runtimeAgents.subscribe, runtimeAgents.getSnapshot, runtimeAgents.getSnapshot).counts;
  return useMemo(() => {
    if (!parts) return undefined;
    const loaded = parts.buildAgentFacets(withoutBotmux(summaryAgents.filter(isSidebarAgent), botmuxHidden), machines, pins);
    const counted = Object.entries(rootCounts?.machine ?? {}).filter(([id, n]) => id && n > 0);
    if (!counted.length) return loaded;
    const options = counted.map(([id, count]) => ({ id, count, label: machineWithHub(id, [...machines]) || id }));
    return { ...loaded, machines: options.sort((a, b) => b.count - a.count || a.label.localeCompare(b.label)) };
  }, [parts, summaryAgents, botmuxHidden, machines, pins, rootCounts]);
}

type PagedFilterProps = { menu: AgentFilterMenuControl; filters: AgentDimensionFilters; machines: readonly Machine[]; chatList: boolean; onToggleChatList: () => void };
/** The paged list's Filter menu: its options are read only while it is open, so the list does not follow every push for them. */
function PagedFilterMenu(props: PagedFilterProps) {
  return props.menu.anchor ? <OpenPagedFilterMenu {...props} /> : null;
}
function OpenPagedFilterMenu({ menu, filters, machines, chatList, onToggleChatList }: PagedFilterProps) {
  const facets = usePagedFacets(machines);
  return <AgentFilterMenuHost menu={menu} filters={filters} onChange={setAgentListFilters} facets={facets} chatList={chatList} onToggleChatList={onToggleChatList} />;
}

function PagedFilterChips(props: { filters: AgentDimensionFilters; machines: readonly Machine[] }) {
  return filterChipsShown(props.filters) ? <ShownPagedFilterChips {...props} /> : null;
}
function ShownPagedFilterChips({ filters, machines }: { filters: AgentDimensionFilters; machines: readonly Machine[] }) {
  const parts = chatListParts.useModule();
  const facets = usePagedFacets(machines);
  return parts && facets ? <parts.AgentFilterChips filters={filters} onChange={setAgentListFilters} facets={facets} /> : null;
}

function BoundedAgentsBlock({ reg, hover, activeKey, go, onNewAgent, onNavigate, add = true, foldable = false, grouping, todosUnread = false, chooseGrouping, dimFilters, chatList, displayValue, availableGroupings, agentsPlacement = DEFAULT_SIDEBAR_AGENTS }: AgentsBlockProps & AgentsDisplayProps & { grouping: Exclude<OrdinaryAgentGrouping, "repo">; /** By to-do shown by status: its to-dos cannot be read */ todosUnread?: boolean; chooseGrouping: ChooseSidebarGrouping }) {
  const locateCtx = useSidebarLocateContext();
  const locateReq = locateCtx.request;
  const botmuxHidden = useBotmuxHidden();
  const locateTarget = locateReq?.session ? getSession(locateReq.session.machineId, locateReq.session.sessionId) : undefined;
  const quickHidden = Boolean(
    locateReq?.session && (
      (botmuxHidden && locateTarget && isBotmux(locateTarget))
      || (dimFilters.machines.length > 0 && !dimFilters.machines.includes(locateReq.session.machineId))
    ),
  );
  const [blockFolded, toggleBlock] = useFolded("agents", false, { all: false, holds: dimFilters.query.trim() !== "" || (Boolean(locateReq?.session) && !quickHidden) });
  const folded = foldable && blockFolded;
  const machines = useStore(selectSidebarMachines);
  const mutes = useStore((s) => s.mutes);
  const pins = useStore((s) => s.pins);
  const scope = useScope();
  const visit = useSeenVisit();
  const heldOrder = useMemo(() => heldOrderFor(visit), [visit]);
  const rootAgents = useSyncExternalStore(runtimeAgents.subscribe, runtimeAgents.getSnapshot, runtimeAgents.getSnapshot);
  const rootRows = rootAgents.rows;
  // the rows read so far, kept for the next reload (lib/agents-snapshot.ts)
  useEffect(() => { if (rootAgents.loaded) keepAgentsSnapshot(machines, rootRows); }, [rootAgents.loaded, machines, rootRows]);
  useEffect(() => {
    if (!folded && rootRows.length) noteShownUnseen(needsSeenOf(rootRows, mutes), rootRows);
  }, [folded, rootRows, mutes]);
  const allLaunches = useStore((s) => s.launches);
  const launches = useMemo(() => Object.values(allLaunches).filter((launch) => launch.phase !== "ready"), [allLaunches]);
  // Keep actively starting/sending launches out of the paged list and its groups until handoff completes so a newly
  // created session does not render in both Starting and its group at once.
  const inFlightLaunchIds = useMemo(() => {
    let ids: Set<string> | undefined;
    for (const launch of launches) {
      if (isInFlightLaunch(launch) && launch.session) {
        ids ??= new Set();
        ids.add(runtimeIdentity(launch.session));
      }
    }
    return ids ?? NO_EXCLUDED_IDS;
  }, [launches]);
  const [launchesFolded, toggleLaunches] = useFolded("agents-launching", false, { holds: launches.some((l) => activeKey === `s:${l.machineId}/${l.id}`), scope: AGENTS_FOLD });
  const catalog = useStore((s) => s.features.includes(SESSIONS_CATALOG_FEATURE));
  const justFinished = useStore((s) => s.features.includes(SESSIONS_JUST_FINISHED_FEATURE));
  // a hub that folds side sessions (#7944) leaves them out of the list: nothing to nest under a parent
  const sideFold = useStore((s) => s.features.includes(SESSIONS_SIDE_FOLD_FEATURE));
  const archives = useStore((s) => s.features.includes(AGENT_ARCHIVES_FEATURE)) && agentsPlacement.showArchives;
  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt; readSource?: () => Session | undefined } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [linkTarget, setLinkTarget] = useState<Session>();
  const closeLinkTarget = useCallback(() => setLinkTarget(undefined), []);
  const [moveDirectionTarget, setMoveDirectionTarget] = useState<Session>();
  const closeMoveDirectionTarget = useCallback(() => setMoveDirectionTarget(undefined), []);
  // the ⋯ toggles the menu, as in the full list
  const onRowMenu = useCallback<RowMenuFn>((s, anchor, at, readSource) => setRowMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at, readSource })), []);
  // The complete list's grouping bar (#6662): the same segments, so a pin or an unpin changes nothing above the list.
  // By repository takes the complete list (AgentsBlock).
  const ordinaryGroupings = useGroupings();
  const groupings = availableGroupings ?? ordinaryGroupings;
  // by to-do: the open to-dos' titles and the To-dos page's order; the hub counts their sessions by id
  const todos = useScopedTodos();
  const todoNames = useMemo((): TodoNames => {
    const open = sortTodos(todos.filter((td) => !td.done_at));
    const titles = new Map(open.map((td) => [td.id, td.title]));
    return { order: open.map((td) => td.id), title: (id) => titles.get(id) };
  }, [todos]);
  const quickFilters = useStore((s) => s.features.includes(SESSIONS_QUICK_FILTERS_FEATURE));
  const agentIntroducedSupported = useStore((s) => s.features.includes(SESSIONS_AGENT_INTRODUCED_FEATURE));
  const bgUnreadSupported = useStore((s) => s.features.includes("sessions_background_unread"));
  const hideAgentIntroducedPref = useHideAgentIntroducedUnread(), selectiveOnly = useSelectiveOnlyUnread() && bgUnreadSupported, [showHiddenAgentIntroduced, setShowHiddenAgentIntroduced] = useState(false), [agentIntroducedUnread, setAgentIntroducedUnread] = useState(0);
  const reportAgentIntroducedUnread = useCallback((n: number | undefined) => setAgentIntroducedUnread(n ?? 0), []);
  // an agent opened here is seen at once in the chips' numbers and By state's sections too, not only on its row, while
  // the list's last read still counts it Unread (lib/seen-outbox.ts heldCounts)
  const seenMarks = useStore((s) => s.seen);
  // and a parent whose unread side sessions were all seen here (the side rows held for its row, lib/use-child-sessions.ts)
  const heldAt = useHeldVersion();
  // eslint-disable-next-line react-hooks/exhaustive-deps -- heldAt: heldSidesOf reads the held rows, which it versions
  const holdCounts = useCallback((counts: ListCounts, rows: readonly Session[]) => heldCounts(counts, rows, seenMarks, Date.now(), heldSidesOf), [seenMarks, heldAt]);
  const [savedFilter, setFilter] = useState(() => agentFilter(storedValue("persona.agentFilter")));
  const [larkCount, setLarkCount] = useState<number>();
  const reportCounts = useCallback((counts: FilterCounts | undefined) => setLarkCount(counts?.feishu), []);
  const filter = (botmuxHidden || larkCount === 0) && savedFilter === "feishu" ? "all" : savedFilter;
  const chooseFilter = useCallback((f: AgentFilter) => {
    storeValue("persona.agentFilter", f);
    setFilter(f);
    if (f !== "unread") setShowHiddenAgentIntroduced(false);
    releaseAllSeen(needsSeenOf(runtimeAgents.getSnapshot().rows, getState().mutes));
    hover(null);
  }, [hover]);
  useReleaseSeenOnScope(dimFilters.machines.join("\u0000"), scope.id, () => {
    releaseAllSeen(needsSeenOf(runtimeAgents.getSnapshot().rows, getState().mutes));
  });
  const effectiveHideAgentIntroduced = hideAgentIntroducedPref && !showHiddenAgentIntroduced && agentIntroducedSupported;
  const quick = useMemo((): PagedQuickFilters | undefined => quickFilters || botmuxHidden ? {
    select: quickFilters ? (filter === "unread" && effectiveHideAgentIntroduced ? (selectiveOnly ? { state: "unread", background_unread: "0" } : { state: "unread", agent_introduced: "0" }) : QUICK_SELECT[filter]) : SHOW_ALL,
    exclude: botmuxHidden ? HIDE_BOTMUX : SHOW_ALL,
    onCounts: reportCounts,
    hideAgentIntroducedUnread: effectiveHideAgentIntroduced,
    selectiveOnly,
    onAgentIntroducedUnread: reportAgentIntroducedUnread,
    bar: (counts) => quickFilters ? <FilterBar selection={filter} counts={counts ?? NO_COUNTS} onChoose={chooseFilter} /> : null,
  } : undefined, [quickFilters, filter, effectiveHideAgentIntroduced, selectiveOnly, botmuxHidden, chooseFilter, reportCounts, reportAgentIntroducedUnread]);
  const groupsRef = useRef<HTMLDivElement>(null);
  // the words ⌘K's "Filter Agents list" put on the list, its search (#6589): only its words, which the hub matches as
  // text; the Filter menu's choices are the complete list's, so a chip shows here only what this list is narrowed by
  // the Filter's choices (and ⌘K's words) that the hub's paged read can express: the words as `q`, one computer as
  // `machine_id`; AgentsBlock draws the complete list for any other
  const listQuery = dimFilters.query;
  const narrowed = useMemo(() => pagedFilterOf(dimFilters) ?? {}, [dimFilters]);
  // The activity order (Settings › Agents), held still while the pointer or the keyboard is in the sidebar; off, the
  // hub pages newest first for its cursors but the sidebar presents the same stable herdr order as the complete list.
  const sort = useAgentSort();
  const rowStyle = useAgentRowStyle();
  const engaged = useSidebarEngaged(groupsRef);
  const byUpdate = sort === "updated" && grouping !== "state";
  // every order that follows activity holds still (the user, 2026-12-11), priority and smart as well as the latest update
  const activitySorted = sort !== "structural" && grouping !== "state";
  const listMenu = useMenu();
  const machineOrder = useMemo(() => machines.map((m) => m.id), [machines]);
  // smart / priority ordering: keep comparator identity stable across session clicks so open GroupedSessions never
  // rebuild their SectionLists or discard loaded pages; smartAgentOrder reads live focus scores on mode/list updates.
  const rowOrder = useMemo(
    () => (
      sort === "smart" && grouping !== "state"
        ? { compare: smartAgentOrder({ pins, mutes }) }
        : sort === "priority" && grouping !== "state"
          ? { compare: priorityOrder() }
          : machineSessionPresentation(machines)
    ),
    [machines, sort, grouping, pins, mutes],
  );
  const rowNeedsYou = useCallback((s: Session) => s.view ? s.view.counted === true : runtimeNeedsYou(s) && !rowCards(getState().interactions, s.machine_id, s.session_id).heldOnly, []);
  const filterMenu = useAgentFilterMenu();
  const listButton = useRef<HTMLButtonElement>(null);
  const foldItem = useGroupFoldItem({ groups: groupsRef, onAction: () => hover(null), block: foldable ? { folded, toggle: toggleBlock } : undefined, flat: chatList });
  const listItems = [
    agentFilterItem(dimFilters, () => filterMenu.openAt(listButton.current)),
    ...(foldItem ? [foldItem] : []),
    ...agentListItems({ archives, hover, onNavigate, display: { value: displayValue, sort, rowStyle }, grouping: { groupings, selection: grouping, onChoose: chooseGrouping } }),
  ];
  const pagedHeldRows = useMemo(() => {
    if (listQuery.trim()) return [];
    return Object.values(visit.snapshots).filter((s) =>
      isHeldSeen(s, mutes, heldOrder)
      && (!botmuxHidden || !isBotmux(s))
      && (!(filter === "unread" && effectiveHideAgentIntroduced) || !isAgentIntroduced(s))
      && (!dimFilters.machines.length || dimFilters.machines.includes(s.machine_id))
      && !inFlightLaunchIds.has(runtimeIdentity(s))
      && !isMuted(s, mutes),
    );
  }, [visit.snapshots, mutes, heldOrder, botmuxHidden, filter, effectiveHideAgentIntroduced, dimFilters.machines, inFlightLaunchIds, listQuery]);
  const onPagedSectionRows = useCallback((rows: readonly Session[]) => {
    const currentMutes = getState().mutes;
    noteShownUnseen(needsSeenOf(rows, currentMutes), rows);
    holdNotedSeen(rows);
  }, []);
  const pagedHeld = useMemo((): HeldSeenGroups<Session> => ({
    rows: pagedHeldRows,
    sectionOf: (s) => {
      const place = heldPlace(s, heldOrder);
      return place === "just_finished" ? JUST_FINISHED_KEY : place;
    },
    groupOf: (s, dim) => heldGroupForSession(dim, runtimePlace(s), {
      spaceName: spaceLabel(s),
      todoTitle: s.todo?.id ? (todoNames.title(s.todo.id) || s.todo.title) : undefined,
      catalog,
    }),
    onClear: (rows) => { releaseSeen(rows.map(agentKey)); hover(null); },
    onRows: onPagedSectionRows,
  }), [pagedHeldRows, heldOrder, todoNames, catalog, hover, onPagedSectionRows]);
  const pagedGrouping = useMemo(() => ({
    dimension: PAGED_DIMENSION[grouping],
    label: AGENT_GROUPINGS.find((g) => g.key === grouping)?.label ?? "",
    todos: todoNames,
    quick,
    // its sections follow the title row's fold-all, as the complete list's groups do
    foldScope: AGENTS_FOLD,
    rowOrder: byUpdate ? undefined : rowOrder,
    byUpdate,
    hold: engaged && activitySorted,
    filters: narrowed,
    bar: null,
    query: listQuery,
    // the to-dos' failure under the chips, lined up with the list's own errors below (the chips' row is padded)
    chips: <><PagedFilterChips filters={dimFilters} machines={machines} />{filter === "unread" && agentIntroducedUnread > 0 && <Suspense fallback={null}><AgentIntroducedUnreadControl count={agentIntroducedUnread} showing={showHiddenAgentIntroduced} onToggleShowing={() => setShowHiddenAgentIntroduced((v) => !v)} /></Suspense>}{todosUnread && <div className="-mx-1"><TodosUnread /></div>}</>,
    heldSeen: pagedHeld,
  }), [grouping, todoNames, groupings, chooseGrouping, quick, rowOrder, byUpdate, engaged, activitySorted, narrowed, listQuery, dimFilters, machines, filter, agentIntroducedUnread, showHiddenAgentIntroduced, todosUnread, pagedHeld]);
  const trimmedQuery = listQuery.trim();
  const quickSelect = quick?.select ?? SHOW_ALL;
  const quickExclude = quick?.exclude ?? SHOW_ALL;
  const tallyFilters = useMemo((): ListFilters => ({
    ...(trimmedQuery ? { q: trimmedQuery } : {}),
    ...quickSelect,
    ...narrowed,
    ...quickExclude,
  }), [trimmedQuery, quickSelect, narrowed, quickExclude]);
  const tallyScoped = Object.keys(tallyFilters).length > 0;
  const rootsMode = runtimeAgents.isRoots();
  const crossMode = runtimeAgents.isCrossMachineHierarchy();
  const tallyPath = `${RUNTIME_AGENTS_PATH}&${rootsMode ? `roots=1&${crossMode ? "cross_machine_hierarchy=1&" : ""}` : ""}${filterQuery(tallyFilters)}`;
  const [scopedTally, setScopedTally] = useState<{ path: string; counts: ListCounts } | null>(null);
  useEffect(() => {
    if (!folded || !tallyScoped) return;
    return followHinted<ListCounts>("sessions_list", tallyPath, (c) => {
      if (c?.state) setScopedTally({ path: tallyPath, counts: c });
    }, () => {});
  }, [folded, tallyScoped, tallyPath]);
  const tallyCounts = useMemo((): FoldedCounts => {
    const effective = tallyScoped
      ? (scopedTally?.path === tallyPath ? scopedTally.counts : null)
      : (rootAgents.counts && runtimeAgents.usesPageCounts() ? holdCounts(rootAgents.counts, rootRows) : rootAgents.counts);
    const base = effective ? boundedCounts(effective, false, effectiveHideAgentIntroduced, selectiveOnly) : { needs: 0, working: 0, waiting: 0, unread: 0 };
    const terms = trimmedQuery ? trimmedQuery.toLowerCase().split(/\s+/) : null;
    const pendingLaunches = (!quickSelect.state || quickSelect.state === "working") && quickSelect.waiting !== "1" && !quickSelect.pane_source
      ? launches.filter((l) =>
        isInFlightLaunch(l)
        && !l.session
        && (!dimFilters.machines.length || dimFilters.machines.includes(l.machineId))
        && (!terms || terms.every((term) => [l.text, l.nameHint, l.cwd, l.launcher, l.displayLauncher, l.displayEngine, l.model, l.displayModel, l.machineId, machines.find((m) => m.id === l.machineId)?.name].join("\n").toLowerCase().includes(term))),
      ).length
      : 0;
    return {
      needs_you: base.needs,
      working: base.working + pendingLaunches,
      bg_waiting: base.waiting,
      unread: base.unread,
    };
  }, [tallyScoped, scopedTally, tallyPath, rootAgents.counts, rootRows, holdCounts, effectiveHideAgentIntroduced, selectiveOnly, quickSelect, launches, dimFilters.machines, trimmedQuery, machines]);
  const locateSession = useMemo(() => {
    if (!locateReq?.session) return undefined;
    const { machineId, sessionId } = locateReq.session;
    return getSession(machineId, sessionId)
      ?? visit.snapshots[agentKey({ machine_id: machineId, session_id: sessionId })]
      ?? rootRows.find((s) => s.machine_id === machineId && s.session_id === sessionId);
  }, [locateReq, visit.snapshots, rootRows]);
  const pagedHiddenByFilter = useMemo(() => {
    if (!locateReq?.session) return false;
    const { machineId, sessionId } = locateReq.session;
    if (launches.some((l) => l.machineId === machineId && l.id === sessionId)) return false;
    if (botmuxHidden && locateSession && isBotmux(locateSession)) return true;
    if (dimFilters.machines.length > 0 && !dimFilters.machines.includes(machineId)) return true;
    if (filter !== "all" && locateSession) {
      const held = pagedHeldRows.some((s) => s.machine_id === machineId && s.session_id === sessionId);
      if (!held && !matchesFilter(locateSession, filter, mutes)) return true;
      if (filter === "unread" && effectiveHideAgentIntroduced && isAgentIntroduced(locateSession) && !held) return true;
    }
    return false;
  }, [locateReq, launches, botmuxHidden, locateSession, dimFilters.machines, filter, pagedHeldRows, mutes, effectiveHideAgentIntroduced]);
  useEffect(() => {
    if (locateReq?.session && pagedHiddenByFilter) {
      locateCtx.report(locateReq.id, "hidden-by-filter");
    }
  }, [locateReq, pagedHiddenByFilter, locateCtx]);
  const hasAnyPagedFilter = botmuxHidden || filter !== "all" || hasActiveDimensionFilters(dimFilters);
  const onPagedLocateMiss = useCallback(() => {
    if (!locateReq?.session) return;
    if (hasAnyPagedFilter) locateCtx.report(locateReq.id, "hidden-by-filter");
  }, [locateReq, hasAnyPagedFilter, locateCtx]);
  const openPagedSession = useMemo(() => {
    if (locateReq?.session) return locateSession;
    if (!activeKey.startsWith("s:")) return undefined;
    const slash = activeKey.indexOf("/");
    if (slash < 0) return undefined;
    return getSession(activeKey.slice(2, slash), activeKey.slice(slash + 1));
  }, [locateReq, locateSession, activeKey]);
  return <div data-sidebar-agents data-ui-placement={NAV_SIDEBAR_AGENTS_SECTION} ref={groupsRef}>
    {/* the complete list's title row (#6662): the ⋯ with Filter, fold all, its sorts and the archived Agents, and "+" */}
    <div className={cx("group/sec relative", SESSION_LIST_STYLE.heading, TITLE_ROW_TOUCH)}>
      {foldable ? (
        // folds the paged Agents list in place
        <button type="button" aria-expanded={!folded} onClick={toggleBlock} className={`touch-hit relative z-10 flex min-w-0 flex-1 items-center gap-1 whitespace-nowrap text-left ${SECTION_TITLE}`}>
          <span className="min-w-0 truncate">Agents</span>
          <SidebarFoldChevron open={!folded} className="shrink-0 transition-transform" />
        </button>
      ) : (
        <span className={AGENTS_TITLE}>Agents</span>
      )}
      {folded && agentsPlacement.showCounts && <span data-ui-placement={NAV_SIDEBAR_AGENTS_COUNTS}><StateTally counts={tallyCounts} /></span>}
      {!folded && agentsPlacement.showPinnedChip && <PinnedAgentsButton onNavigate={onNavigate} placementId={NAV_SIDEBAR_AGENTS_PINNED_CHIP} />}
      {!folded && <QuickSortButton sort={sort} hover={hover} />}
      {agentsPlacement.showDisplay && <ListMenuButton buttonRef={listButton} open={Boolean(listMenu.anchor || filterMenu.anchor)} onClick={listMenuClick(listMenu, filterMenu)} filter={{ filters: dimFilters, chatList }} placementId={NAV_SIDEBAR_AGENTS_DISPLAY} />}
      {add && agentsPlacement.showAdd && <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} placementId={NAV_SIDEBAR_AGENTS_ADD} />}
    </div>
    {listMenu.anchor &&
      // menu for the paged Agents list
      <Menu anchor={listMenu.anchor} onClose={listMenu.close} align="right" items={listItems} />}
    <PagedFilterMenu menu={filterMenu} filters={dimFilters} machines={machines} chatList={chatList} onToggleChatList={() => { setChatList(!chatList); hover(null); }} />
    {/* folds as the other Agents blocks do (Collapse sidebarFold): the chevron above was gliding over a body that
        snapped; lazy, so the paged list still mounts only while the block is open or closing */}
    <Collapse open={!folded} sidebarFold unclipped>
      <div inert={folded || undefined}>
      <HerdrNotices />
      {launches.length > 0 && <Section title={t("sidebar.launching")} folded={launchesFolded} onToggle={toggleLaunches} right={<GroupCount n={launches.length} label={t("sidebar.launching_count", { count: launches.length })} />}>
        {launches.map((launch) => <NavRow key={launch.id} k={`s:${launch.machineId}/${launch.id}`} reg={reg} hover={hover} active={activeKey === `s:${launch.machineId}/${launch.id}`} to={{ name: "session", mid: launch.machineId, sid: launch.id }} go={go} icon={launch.phase === "failed" ? "retry" : "agent"} agent={launch.phase === "failed" ? undefined : launchDisplayEngine(launch)} label={launch.text || baseName(launch.cwd) || t("sidebar.launch_untitled")} hint={launch.phase === "failed" ? t("sidebar.launch_failed") : t("sidebar.launch_background")} />)}
      </Section>}
      <PagedSessionList root={runtimeAgents} path={RUNTIME_AGENTS_PATH} identity={runtimeIdentity} compare={runtimeOrder} removeIdentity={runtimeRemoval} parentOf={sideFold ? undefined : runtimeParentIdentity} excludeIdentities={inFlightLaunchIds} event="sessions_list" grouping={pagedGrouping}
        activeAt={runtimeActiveAt} needsYou={rowNeedsYou} isOpen={(s) => activeKey === rowKey(s)}
        openSession={openPagedSession} locating={Boolean(locateReq?.session) && !pagedHiddenByFilter} onLocateMiss={onPagedLocateMiss}
        catalog={catalog} justFinished={justFinished} placeOf={runtimePlace} holdCounts={holdCounts} noteRows={noteHomeRows}
        machineOrder={machineOrder} label={(dimension, id) => dimension === "machine" ? machineWithHub(id, machines) : id}
        orderMark={(rows) => <SidebarOrderMark sessions={rows} />}
        renderRow={(s, within, group) => {
          const k = rowKey(s);
          // under a group's heading the row leaves out what the heading says: its computer (a space of the catalog's sits
          // under its computer's heading, or the list has one computer, #13522), its space, its to-do
          const where = [within === "machine" || (within === "group" && group?.places[0]?.machine) ? "" : machineWithHub(s.machine_id, machines), within === "group" ? "" : spaceLabel(s) || baseName(s.cwd)];
          return <SessionRow s={s} k={k} reg={reg} hover={hover} active={activeKey === k} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} hint={where.filter(Boolean).join(" · ")} showTodoTag={within !== "todo"} />;
        }} />
      </div>
    </Collapse>
    {rowMenu && <AgentRowMenu s={rowMenu.s} readSource={rowMenu.readSource} anchor={rowMenu.anchor} at={rowMenu.at} onClose={() => setRowMenu(null)} onRename={setRenaming} onDelete={setDeleting} onLinkTodo={setLinkTarget} onMoveToDirection={setMoveDirectionTarget} />}
    {renaming && <RenameDialog open session={renaming} onClose={() => setRenaming(null)} />}
    {deleting && <DeleteSessionDialog open session={deleting} machineName={machineWithHub(deleting.machine_id, machines)} onClose={() => setDeleting(null)} />}
    <LinkTodoDialog open={Boolean(linkTarget)} session={linkTarget} onClose={closeLinkTarget} />
    <MoveToDirectionDialog open={Boolean(moveDirectionTarget)} session={moveDirectionTarget} onClose={closeMoveDirectionTarget} />
  </div>;
}


// Tab-scoped UI memory: a reload presents the same active/Idle membership, but a new tab starts from current activity.
// Undefined means no stored membership; a stored empty set is a deliberate all-Idle layout, not a new browser tab.
const ACTIVE_SPACES_KEY = "persona.agentActiveSpaces";
const SHOW_EMPTY_WORKSPACES_KEY = "persona.showEmptyWorkspaces";
const emptyWorkspaceListeners = new Set<() => void>();
let emptyWorkspacesFallback: boolean | null = null;
function readShowEmptyWorkspaces(): boolean {
  try {
    const stored = localStorage.getItem(SHOW_EMPTY_WORKSPACES_KEY);
    if (stored !== null) return stored === "1";
    return emptyWorkspacesFallback ?? false;
  } catch { return emptyWorkspacesFallback ?? false; }
}
function toggleShowEmptyWorkspacesPref() {
  const next = !readShowEmptyWorkspaces();
  try {
    localStorage.setItem(SHOW_EMPTY_WORKSPACES_KEY, next ? "1" : "0");
    emptyWorkspacesFallback = null;
  } catch {
    emptyWorkspacesFallback = next;
  }
  emptyWorkspaceListeners.forEach((fn) => fn());
}
function subscribeShowEmptyWorkspaces(listener: () => void): () => void {
  emptyWorkspaceListeners.add(listener);
  const onStorage = (e: StorageEvent) => { if (e.key === SHOW_EMPTY_WORKSPACES_KEY || e.key === null) listener(); };
  window.addEventListener("storage", onStorage);
  return () => { emptyWorkspaceListeners.delete(listener); window.removeEventListener("storage", onStorage); };
}
function useShowEmptyWorkspaces(): boolean {
  return useSyncExternalStore(subscribeShowEmptyWorkspaces, readShowEmptyWorkspaces, () => false);
}
// By repo's catalog projection lives in its own chunk so cold first screens (which default to By to-do) do not pay for
// it. Loaded once on demand without Suspense; stale-hash chunk failures reload once via PageBoundary's recovery and offer
// Reload on repeat failure instead of retrying a deleted hash forever.
type AgentReposMod = typeof import("../../../lib/agent-repos");
let agentReposLoader: () => Promise<AgentReposMod> = () => import("../../../lib/agent-repos");
let loadedAgentRepos: AgentReposMod | null = null;
let loadingAgentRepos: Promise<AgentReposMod> | null = null;
/** Tests: override the dynamic chunk loader and reset its cache. */
export function setAgentReposLoaderForTest(loader: (() => Promise<AgentReposMod>) | null) {
  agentReposLoader = loader ?? (() => import("../../../lib/agent-repos"));
  loadedAgentRepos = null;
  loadingAgentRepos = null;
  setAgentChunkReposLoader(loader);
}
function useAgentReposModule(enabled: boolean): { mod: AgentReposMod | null; error: { message: string; chunk: boolean } | null; retry: () => void } {
  const [mod, setMod] = useState<AgentReposMod | null>(() => loadedAgentRepos);
  const [error, setError] = useState<{ message: string; chunk: boolean } | null>(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!enabled || mod) return;
    let live = true;
    const req = (loadingAgentRepos ??= agentReposLoader().then((m) => { loadedAgentRepos = m; return m; }));
    req.then(
      (m) => { if (live) { setError(null); setMod(m); } },
      (err: unknown) => {
        if (loadingAgentRepos === req) loadingAgentRepos = null;
        if (reloadForStaleChunk(err)) return;
        const chunk = isChunkError(err);
        reportBoundary(err, "sidebar_agent_repos", chunk);
        if (live) setError({ message: err instanceof Error ? err.message : String(err), chunk });
      },
    );
    return () => { live = false; };
  }, [enabled, mod, attempt]);
  const retry = useCallback(() => { setError(null); setAttempt((n) => n + 1); }, []);
  return enabled ? { mod, error, retry } : { mod: null, error: null, retry };
}
function retainedActiveSpaces(): ReadonlySet<string> | undefined {
  try {
    const stored = sessionStorage.getItem(ACTIVE_SPACES_KEY);
    if (stored === null) return undefined;
    const value: unknown = JSON.parse(stored);
    return Array.isArray(value) ? new Set(value.filter((key): key is string => typeof key === "string")) : undefined;
  } catch {
    return undefined;
  }
}

function LegacyAgentsBlock({ reg, hover, activeKey, go, onNewAgent, onNavigate, workspaceActions, add = true, foldable = false, catalogNow, grouping, hubUnreachable, chooseGrouping, dimFilters, chatList, displayValue, snapshot, codeProjectsActive = false, conversations = NO_CONVERSATIONS, renderConversation, arrangeConversationDown, preloadConversationArrange, availableGroupings, agentsPlacement = DEFAULT_SIDEBAR_AGENTS }: AgentsBlockProps & AgentsDisplayProps & { grouping: OrdinaryAgentGrouping; /** useHubUnreachable */ hubUnreachable: boolean; chooseGrouping: ChooseSidebarGrouping; /** The last list, drawn until the hub answers: read only. */ snapshot?: AgentsSnapshot }) {
  // the current assistant's computers, agents and to-dos (all of them with one assistant)
  const scope = useScope();
  const sidebarMachines = useStore(selectSidebarMachines);
  // the ids of the current assistant's computers (null with one assistant): strings, so a push of a computer's load or
  // memory leaves them equal and doesn't draw the block again
  const ownIds = useStore((s) => (scope.several ? scoped(s.machines, scope).map((m) => m.id) : null));
  const currentMachines = useMemo(() => {
    if (snapshot) return snapshot.machines;
    if (!ownIds) return sidebarMachines;
    const own = new Set(ownIds);
    return sidebarMachines.filter((m) => own.has(m.id));
  }, [ownIds, sidebarMachines, snapshot]);
  const structuralOrder = useMemo(() => machineSessionOrder(currentMachines), [currentMachines]);
  const pagedTransport = useStore((s) => s.features.includes(SESSIONS_LIST_FEATURE));
  const locateCtx = useSidebarLocateContext();
  const locateReq = locateCtx.request;
  const botmuxHidden = useBotmuxHidden();
  const locateQuickTarget = locateReq?.session ? getSession(locateReq.session.machineId, locateReq.session.sessionId) : undefined;
  const quickHidden = Boolean(
    locateReq?.session && (
      (botmuxHidden && locateQuickTarget && isBotmux(locateQuickTarget))
      || (dimFilters.machines.length > 0 && !dimFilters.machines.includes(locateReq.session.machineId))
    ),
  );
  // the whole block folds under its title in the sidebar (#2524); the phone's Agents page is the block, it doesn't
  // and opens for a search (#6589) or for the current Persona chat when Code projects is showing it
  const holdsConversation = codeProjectsActive && !chatList && conversations.some((c) => activeKey === `j:${c.session_id}`);
  const locatingThisAgent = Boolean(locateReq?.session) && !quickHidden;
  const [blockFolded, toggleBlock] = useFolded("agents", false, { all: false, holds: dimFilters.query.trim() !== "" || holdsConversation || locatingThisAgent });
  const folded = foldable && blockFolded;
  const [opened, setOpened] = useState(false);
  const [savedFilter, setFilter] = useState(() => agentFilter(storedValue("persona.agentFilter")));
  const dimActive = hasActiveDimensionFilters(dimFilters);
  const filterMenu = useAgentFilterMenu();
  const filterOpen = Boolean(filterMenu.anchor);
  const defer = foldable && !opened && !catalogNow && !chatList && !dimActive && savedFilter === "all" && !filterOpen && !locatingThisAgent;
  const full = useFullAgentSessions(!folded || !pagedTransport || filterOpen, defer);
  const { loaded, error: listError } = full;
  const every = snapshot?.sessions ?? full.sessions;
  const summaryAgents = useAgentSessions();
  const allLaunches = useStore((s) => s.launches);
  const launches = useMemo(() => Object.values(allLaunches).filter((launch) => launch.phase !== "ready"), [allLaunches]);
  // A session whose launch is still actively starting/sending is already listed under "Starting": keep it out of the
  // regular groups until handoff completes so it moves cleanly from Starting to Working without duplicating (#12380).
  const inFlightLaunchKeys = useMemo(() => {
    const keys = new Set<string>();
    for (const launch of launches) {
      if (isInFlightLaunch(launch) && launch.session) keys.add(`${launch.machineId}\u0000${launch.session.session_id}`);
    }
    return keys;
  }, [launches]);
  const [agents, previewAgents] = useMemo(() => {
    const visible = (rows: Session[]) => rows.filter((s) => isSidebarAgent(s) && (!inFlightLaunchKeys.size || !inFlightLaunchKeys.has(`${s.machine_id}\u0000${s.session_id}`)));
    const primary = folded && pagedTransport && !every.length ? summaryAgents : every;
    return [visible(primary), pagedTransport ? visible(summaryAgents) : []];
  }, [every, summaryAgents, pagedTransport, folded, inFlightLaunchKeys]);
  const all = useScoped(agents);
  const previewAll = useScoped(previewAgents);
  // the list as the hub has it now, kept for the next reload (lib/agents-snapshot.ts)
  useEffect(() => { if (!snapshot && loaded && !hubUnreachable) keepAgentsSnapshot(currentMachines, agents); }, [snapshot, loaded, hubUnreachable, currentMachines, agents]);
  const mutes = useStore((s) => s.mutes);
  const pins = useStore((s) => s.pins);
  const interactions = useStore((s) => s.interactions);
  const todos = useScopedTodos();
  const todosSupported = useStore((s) => s.todosSupported);
  const todosLoaded = useStore((s) => s.todosLoaded);
  const todosError = useStore((s) => s.todosError);
  const todosUnread = useTodosUnread();
  // The Filter menu's choices and the words ⌘K's "Filter Agents list" put on it (#6589): the list has no field of its own.
  // Both read the same always-available filter state from AgentsBlock.
  const setDimFilters = setAgentListFilters;
  // chat-list rows only for someone who picked them in the Filter menu; the grouped list is the default (#4397)
  const toggleChatList = () => {
    setChatList(!chatList);
    hover(null);
  };
  // Stable, so the Agents list menu does not rebuild its items on unrelated store pushes.
  const chooseGroupingOutOfChatList = useCallback((g: SidebarGrouping) => {
    setChatList(false);
    chooseGrouping(g);
  }, [chooseGrouping]);
  // a hub without todos shows by machine, a by-todo choice kept for when it has them; to-dos that cannot be read, by
  // status until they can (TodosUnread says so). The chat list's rows are on no grouping and need no to-dos: it is
  // drawn as it is, with no word about them
  const todosFailed = !chatList && todosUnread && grouping === "todo" && todosSupported !== false;
  const shownGrouping = todosSupported === false && grouping === "todo" ? "machine" : todosFailed ? "state" : grouping;
  const catalog = useWorkspaceCatalog(shownGrouping === "repo");
  const agentRepos = useAgentReposModule(shownGrouping === "repo");
  const byTodo = shownGrouping === "todo" && !chatList;
  const todoScope = useScope("installed");
  const { layout, board: serverBoard, foldChildren } = useTodoRead(todoScope, byTodo);
  const wantsV2Tree = byTodo && layout === true;
  const [v2Sidebar, setV2Sidebar] = useState<typeof import("../../../features/tasks/board-sidebar-tree")>();
  useEffect(() => {
    if (!wantsV2Tree || v2Sidebar) return;
    let active = true;
    void import("../../../features/tasks/board-sidebar-tree").then(
      (mod) => { if (active) setV2Sidebar(mod); },
      (err: unknown) => {
        if (active && !reloadForStaleChunk(err)) reportBoundary(err, "sidebar_todo_tree", isChunkError(err));
      },
    );
    return () => { active = false; };
  }, [wantsV2Tree, v2Sidebar]);
  const todoTreePending = byTodo && (layout === null || (wantsV2Tree && serverBoard !== null && !v2Sidebar));
  const olderClosed = useStore((s) => wantsV2Tree ? s.olderClosedTodos : undefined);
  const ordinaryGroupings = useGroupings();
  // the title row's ⋯ (#2812): the archived Agents

  const listMenu = useMenu();
  // the quick filter ("All" / "Needs you" / "Unread" / "Working"), stacked on any grouping; what it showed when chosen stays (`kept`)
  const [kept, setKept] = useState<ReadonlySet<string>>(() => new Set());
  const showEmptyWorkspaces = useShowEmptyWorkspaces();
  const hideAgentIntroducedPref = useHideAgentIntroducedUnread();
  const [showHiddenAgentIntroduced, setShowHiddenAgentIntroduced] = useState(false);
  const effectiveHideAgentIntroduced = hideAgentIntroducedPref && !showHiddenAgentIntroduced;
  // The activity order (Settings › Agents), held still while the pointer or the keyboard is in the sidebar; off, the
  // stable structural order of #11801. By status keeps its own order either way.
  const sort = useAgentSort();
  const rowStyle = useAgentRowStyle();
  const groupsRef = useRef<HTMLDivElement>(null);
  const engaged = useSidebarEngaged(groupsRef);
  const rawFocusRev = useSmartFocusRevision();
  const heldFocusRevRef = useRef(rawFocusRev);
  if (!engaged) heldFocusRevRef.current = rawFocusRev;
  const focusRev = heldFocusRevRef.current;
  const byUpdate = sort === "updated" && shownGrouping !== "state";
  const activityDates = useActivityDates(agents, engaged);
  const activityRanks = useActivityRanks(agents, engaged);
  const activityPhases = useActivityPhases(agents, engaged);
  const activity = useStabilizedActivityOrder(agents, engaged, byUpdate);
  const byPriority = useMemo(() => priorityOrder(activityRanks, activityDates), [activityRanks, activityDates]);
  // By status keeps its own order; smart / priority sort every other grouping (#18750): rows and sections inside each
  // machine (spaces, tabs, repositories) while honoring hover-frozen dates and ranks.
  const smartOn = sort === "smart" && shownGrouping !== "state";
  const priorityOn = sort === "priority" && shownGrouping !== "state";
  // the hub's order of the spaces, the iPhone's (#19150): By machine takes it where the hub sends one
  const spaceOrder = useSpaceOrder(priorityOn || smartOn);
  const bySmart = useMemo(
    () => (smartOn ? smartAgentOrder({ pins, mutes, rankOf: activityRanks, dateOf: activityDates }) : undefined),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- focusRev triggers smart comparator refresh when not hovered
    [smartOn, pins, mutes, activityRanks, activityDates, focusRev],
  );
  const smartTrees = useMemo(
    () => (smartOn ? smartPriorityTrees({ pins, mutes, rankOf: activityRanks, dateOf: activityDates }, spaceOrder) : undefined),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- focusRev triggers smart tree refresh when not hovered
    [smartOn, pins, mutes, activityRanks, activityDates, spaceOrder, focusRev],
  );
  const priority = useMemo(() => (priorityOn ? priorityTrees(activityRanks, activityDates, spaceOrder) : undefined), [priorityOn, activityRanks, activityDates, spaceOrder]);
  // the rule Forward to takes too while the sidebar has drawn nothing (lib/agent-row-order.ts)
  const rowOrder = agentRowOrder(sort, shownGrouping, { structural: structuralOrder, updated: activity.byUpdated, priority: byPriority, smart: bySmart });
  const listed = useMemo(() => heldAsWorking(withoutBotmux(all, botmuxHidden), interactions), [all, botmuxHidden, interactions]);
  const previewListed = useMemo(() => [...withoutBotmux(previewAll, botmuxHidden)].sort(rowOrder), [previewAll, botmuxHidden, rowOrder]);
  // the list menu's Filter (agentListItems below), and the filters' rules with the chat-list view's rows: a chunk of
  // their own (chatListParts), loaded once the view, a filter or the Filter's menu needs it, none of which is on at
  // first paint; a filter applies once its rules are in
  const facetsWanted = dimActive || filterOpen;
  const parts = chatListParts.useModule(chatList || facetsWanted);
  const facets = useMemo(() => (parts && facetsWanted && (loaded || !pagedTransport || snapshot) ? parts.buildAgentFacets(listed, currentMachines, pins) : undefined), [parts, facetsWanted, loaded, pagedTransport, snapshot, listed, currentMachines, pins]);
  const clock = useNow(60_000, dimActive);
  const evalCtx = useMemo(() => ({ machines: currentMachines, pins, interactions, now: Date.now() }), [listed, dimFilters, currentMachines, pins, interactions, clock]);
  const { sessions: dimFiltered, plan: searchPlan } = useMemo(
    () => (parts && dimActive ? parts.applyDimensionFilters(listed, dimFilters, evalCtx, facets) : { sessions: [...listed], plan: undefined }),
    [parts, dimActive, listed, dimFilters, evalCtx, facets],
  );
  // the chat-list view chosen before its rows are in: the list says it is loading, as By repo does for its module
  const chatRowsPending = chatList && !parts;
  const { sessions, groupMachines: machines, held } = useSidebarTerminalGrace(dimFiltered, currentMachines, Boolean(snapshot));
  // Keep only observed terminals live on a disconnected machine. Host pins also keep older repository rows.
  const { live, recent: offline } = useMemo(() => splitAgentSessions(sessions, currentMachines,
    (s) => held.has(s) || (shownGrouping === "repo" && !chatList && !!agentRepos.mod?.hasWorkspacePin(s, catalog.workspaces, catalog.manager))),
  [sessions, currentMachines, held, shownGrouping, chatList, catalog, agentRepos.mod]);
  const filter = savedFilter === "feishu" && !live.some((s) => matchesFilter(s, "feishu", mutes)) ? "all" : savedFilter;
  const visit = useSeenVisit();
  const heldOrder = useMemo(() => heldOrderFor(visit), [visit]);
  const needsSeen = useMemo(() => needsSeenOf(live, mutes), [live, mutes]);
  useEffect(() => {
    noteShownUnseen(needsSeen, live);
  }, [needsSeen, live]);
  const matching = useMemo(() => matchingKeys(live, filter, mutes, effectiveHideAgentIntroduced), [live, filter, mutes, effectiveHideAgentIntroduced]);
  const seeded = useRef<number>(null);
  const lastHiddenMode = useRef(effectiveHideAgentIntroduced);
  useLayoutEffect(() => {
    // a filter saved in this browser starts from what it matches once the list has loaded; while chosen, newly matching rows join `kept` (#12585)
    if (!loaded) return;
    if (seeded.current !== visit.generation || (filter === "unread" && lastHiddenMode.current !== effectiveHideAgentIntroduced)) {
      seeded.current = visit.generation;
      lastHiddenMode.current = effectiveHideAgentIntroduced;
      setKept(matching);
      return;
    }
    lastHiddenMode.current = effectiveHideAgentIntroduced;
    if (filter !== "all") setKept((cur) => extendKept(cur, matching));
  }, [loaded, filter, matching, visit.generation, effectiveHideAgentIntroduced]);
  const filtered = filter !== "all" || dimActive;
  const sidebarTerminals = useSidebarTerminals();
  // Shells with no Agent sit alongside Agents in their workspace only when Settings › Appearance › Show terminals in
  // sidebar is on (#14893 drew them whenever the hub had terminal panes, so a workspace of idle prompts filled the
  // list). The quick filters describe Agents only.
  const wantsShells = sidebarTerminals && !chatList && filter === "all" && (shownGrouping === "machine" || shownGrouping === "space");
  const { listing: panes, refresh: refreshPanes } = usePanes(currentMachines, wantsShells);
  const listedShellTrees = useMemo(() => {
    if (!wantsShells) return undefined;
    const machineFilter = dimFilters.machines.length > 0 ? new Set(dimFilters.machines) : null;
    const query = dimFilters.query.trim();
    const out: Record<string, TermSpace[]> = {};
    for (const m of machines) {
      if (machineFilter && !machineFilter.has(m.id)) continue;
      let spaces = shellsOnly(buildTerminalTree(panes[m.id]?.data, []));
      if (query) spaces = filterTerminalTree(spaces, query, machineWithHub(m.id, machines));
      if (spaces.length > 0) out[m.id] = spaces;
    }
    return Object.keys(out).length ? out : undefined;
  }, [wantsShells, machines, panes, dimFilters.machines, dimFilters.query]);
  // Each computer's home space (My terminals, docs/integrations/terminal.md §19) is a group of its own at the top, never
  // mixed into other spaces; when Agents run there too, the list's group of them is My terminals and holds its shells
  // (homeHeld below), so the space is never drawn twice.
  const { visibleShellTrees, homeShellTrees } = useMemo(() => {
    const rest: Record<string, TermSpace[]> = {};
    const home: { mid: string; sp: TermSpace }[] = [];
    for (const [mid, spaces] of Object.entries(listedShellTrees ?? {}))
      for (const sp of spaces) if (sp.home) home.push({ mid, sp });
      else (rest[mid] ??= []).push(sp);
    return { visibleShellTrees: Object.keys(rest).length ? rest : undefined, homeShellTrees: home };
  }, [listedShellTrees]);
  const { needs, unread, working, bg_waiting, feishu, terminal, agent_introduced_unread: legacyAgentIntroducedUnread = 0 } = useMemo(() => filterCounts(live, mutes, effectiveHideAgentIntroduced), [live, mutes, effectiveHideAgentIntroduced]);
  // A session can change its text or timestamp without changing any filter's count.
  const filterTotals = useMemo(() => ({ needs, unread, working, bg_waiting, feishu, terminal, agent_introduced_unread: legacyAgentIntroducedUnread }), [needs, unread, working, bg_waiting, feishu, terminal, legacyAgentIntroducedUnread]);
  const shown = useMemo(() => applyFilter(live, filter, mutes, kept, effectiveHideAgentIntroduced), [live, filter, mutes, kept, effectiveHideAgentIntroduced]);
  // a pinned agent shows once, under "Pinned" (an offline one too, unless a filter is on); the groups below are the rest
  const pinnedAgents = useMemo(() => pinnedSessions(filter !== "all" ? shown : [...shown, ...offline], pins), [filter, shown, offline, pins]);
  const unpinned = useMemo(() => {
    const keys = new Set(pinnedAgents.map(agentKey));
    return keys.size ? shown.filter((s) => !keys.has(agentKey(s))) : shown;
  }, [shown, pinnedAgents]);
  const chatListUnpinned = useMemo(() => [...unpinned].sort(rowOrder), [unpinned, rowOrder]);
  const recent = useMemo(() => (filter !== "all" ? [] : offline.filter((s) => !pinnedAgents.some((p) => agentKey(p) === agentKey(s)))), [filter, offline, pinnedAgents]);
  const { spaces, loose } = useMemo(() => {
    const built = buildSpaces(unpinned, machines);
    const placed = { spaces: built.spaces.map((sp) => ({ ...sp, sessions: [...sp.sessions].sort(rowOrder) })), loose: [...built.loose].sort(rowOrder) };
    return byUpdate ? activity.projectsByUpdate(placed) : smartTrees ? smartTrees.projects(placed) : priority ? priority.projects(placed) : placed;
  }, [unpinned, machines, rowOrder, byUpdate, activity, smartTrees, priority]);
  const groups = useMemo(() => {
    if (shownGrouping === "space" || shownGrouping === "repo" || shownGrouping === "machine") return [];
    if (shownGrouping === "todo") return [];
    // By status holds still under the pointer too (the user, 2026-12-11): sections, ranks and times as of the hold
    return buildAgentGroups(unpinned, machines, "state", mutes, activity.byUpdated, heldOrder, { phaseOf: activityPhases, rankOf: activityRanks });
  }, [unpinned, machines, shownGrouping, mutes, todos, rowOrder, heldOrder, activity, activityPhases, activityRanks]);
  // by todo waits for the first GET /todos: the socket pushes the sessions before it answers, and a tree drawn without
  // the todos puts every agent under No to-do for a moment, then moves them under their todos (#2812); the chat list's
  // rows are drawn at once
  const todosPending = !chatList && shownGrouping === "todo" && !todosLoaded;
  // The first summary page can orient the owner while the complete baseline is read. By to-do still waits for its
  // grouping input; neutral rows never invent provisional groups or counts, and the complete tree replaces them at once.
  const loadingPreview = !loaded && !todosPending && !chatList && !filtered && !hubUnreachable && !listError && previewListed.length > 0;
  // Keep showing progress until the grouping inputs and session list are ready. On an older hub the socket's rows
  // can already be shown while the first GET /sessions is still in flight (#2812).
  const listNote = snapshot ? null : hubUnreachable ? <p className="px-2 py-1 text-xs leading-normal text-ink-3">{t("sidebar.agents_offline")}</p>
    : !loaded && listError ? <ListError text={t("sidebar.agents_read_failed")} original={listError} onRetry={retryFullAgentSessions} />
    : shownGrouping === "repo" && !chatList && agentRepos.error ? (
      agentRepos.error.chunk
        ? <ListError text={t("pageboundary.chunk_title")} action={t("pageboundary.reload")} onRetry={reloadPage} />
        : <ListError text={t("sidebar.agents_read_failed")} original={agentRepos.error.message} onRetry={agentRepos.retry} />
    )
    : todosPending || todoTreePending || (shownGrouping === "repo" && !chatList && !agentRepos.mod) || chatRowsPending || (!loaded && every.length === 0) ? <ListLoading />
    : null;
  // Only inputs the tree reads rebuild it; unchanged nodes keep their objects so their rows' memo holds.
  const lastTodoTree = useRef<TodoTree | undefined>(undefined);
  // its groups of agents on no to-do are listed only when they hold one: an empty "Not on a to-do 0" under every list
  // said what would be there (#6458) each time, the ⓘ beside a group's title says it when there is something
  const keepEmptyGroups = false;
  const todoTree = useMemo(() => {
    if (shownGrouping !== "todo" || !todosLoaded || todoTreePending) return undefined;
    const options = { keepEmpty: keepEmptyGroups, compareSessions: rowOrder };
    const now = Date.now();
    const built = wantsV2Tree && v2Sidebar
      ? v2Sidebar.buildV2SidebarTree(unpinned, machines, todos, mutes, now, { ...options, board: serverBoard, foldChildren, olderClosed })
      : buildTodoTree(unpinned, machines, todos, mutes, now, options);
    return shareTree(lastTodoTree.current, byUpdate ? activity.todoTreeByUpdate(built) : built);
  }, [unpinned, machines, shownGrouping, mutes, todos, todosLoaded, keepEmptyGroups, rowOrder, byUpdate, activity, wantsV2Tree, v2Sidebar, foldChildren, serverBoard, olderClosed, todoTreePending]);
  lastTodoTree.current = todoTree;
  const repoMachines = useMemo(() => {
    if (shownGrouping !== "repo" || !agentRepos.mod) return [];
    const built = agentRepos.mod.buildRepoMachineTree(unpinned, machines, { ...catalog, hiddenSources: botmuxHidden ? ["botmux"] : undefined, navigationSessions: [...shown, ...pinnedAgents.filter((p) => !shown.includes(p))], hideEmpty: filtered, showEmptyWorkspaces, compareSessions: rowOrder });
    return byUpdate ? activity.repoMachinesByUpdate(built) : smartTrees ? smartTrees.repoMachines(built) : priority ? priority.repoMachines(built) : built;
  }, [unpinned, machines, shownGrouping, agentRepos.mod, catalog, shown, pinnedAgents, filtered, showEmptyWorkspaces, botmuxHidden, rowOrder, byUpdate, activity, smartTrees, priority]);
  const codeProjectsReady = !listNote && todosLoaded;
  // A failed refresh may leave older cached task links. They are not evidence of a current relation, so fail closed
  // into Other and expose the same read error/retry as By to-do instead of claiming project placement from stale data.
  const codeProjectsCurrent = codeProjectsReady && todosError === null;
  const codeProjects = useMemo(() => codeProjectsActive && !chatList && renderConversation
    ? projectConversations({
        conversations,
        todos: !snapshot && codeProjectsCurrent ? todos : [],
        machines: !snapshot && codeProjectsCurrent ? repoMachines : [],
        manager: scope.id,
      })
    : undefined, [codeProjectsActive, chatList, renderConversation, snapshot, codeProjectsCurrent, conversations, todos, repoMachines, scope.id]);
  const machineTree = useMemo(() => {
    if (shownGrouping !== "machine") return [];
    const built = buildMachineTree(machines, unpinned, {
      pins,
      hideEmpty: filtered,
      keepMachine: visibleShellTrees ? (id) => Boolean(visibleShellTrees[id]?.length) : undefined,
    });
    return byUpdate ? activity.machineTreeByUpdate(built) : smartTrees ? smartTrees.machineTree(built) : priority ? priority.machineTree(built) : built;
  }, [shownGrouping, machines, unpinned, pins, filtered, visibleShellTrees, byUpdate, activity, smartTrees, priority]);
  // By machine, the computers as tabs over the list (the owner, 2026-12-04): All, or one computer's workspaces alone
  const [machineTab, setMachineTab] = useState(() => storedValue(MACHINE_TAB_KEY) ?? "");
  const chooseMachineTab = useCallback((id: string) => {
    try { storeValue(MACHINE_TAB_KEY, id); } catch { /* this visit keeps it */ }
    setMachineTab(id);
    hover(null);
  }, [hover]);
  const tabbed = shownGrouping === "machine" && !chatList && !loadingPreview && machineTree.length > 1;
  const tabMachine = tabbed ? machineTree.find((m) => m.machine.id === machineTab) : undefined;
  // by todo a group mixes hosts (herdr, botmux…): when the list has more than one, rows outside herdr name theirs (#1836)
  const mixedHosts = useMemo(() => shownGrouping === "todo" && hostsOf(live).size > 1, [shownGrouping, live]);
  const unreadShown = filter === "unread" ? unreadOf(shown) : [];
  // Stable event handlers read the last committed list, including pushes received since the bar last rendered.
  const filterInputs = useRef({ live, mutes, needsSeen, hideAgentIntroducedPref });
  useLayoutEffect(() => { filterInputs.current = { live, mutes, needsSeen, hideAgentIntroducedPref }; }, [live, mutes, needsSeen, hideAgentIntroducedPref]);
  const choose = useCallback((f: AgentFilter) => {
    storeValue("persona.agentFilter", f);
    setFilter(f);
    if (f !== "unread") setShowHiddenAgentIntroduced(false);
    const hideNext = f === "unread" ? filterInputs.current.hideAgentIntroducedPref : false;
    setKept(matchingKeys(filterInputs.current.live, f, filterInputs.current.mutes, hideNext));
    releaseAllSeen(filterInputs.current.needsSeen);
    hover(null);
  }, [hover]);
  useReleaseSeenOnScope(dimFilters.machines.join("\u0000"), scope.id, (machineChanged) => {
    if (machineChanged) setKept(new Set());
    releaseAllSeen(filterInputs.current.needsSeen);
  });
  const clearSectionSeen = useCallback((keys: string[]) => {
    releaseSeen(keys);
    setKept((cur) => removeKept(cur, keys));
    hover(null);
  }, [hover]);
  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt; readSource?: () => Session | undefined } | null>(null);
  const [spaceMenu, setSpaceMenu] = useState<{ sp: Space; anchor: HTMLElement; at?: MenuAt; fold?: MenuNode["fold"] } | null>(null);
  const [nodeMenu, setNodeMenu] = useState<{ node: MenuNode; at: MenuAt; header?: string } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [renamingSpace, setRenamingSpace] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const archives = useStore((s) => s.features.includes(AGENT_ARCHIVES_FEATURE)) && agentsPlacement.showArchives;
  const [confirmSeen, setConfirmSeen] = useState<{ list: Session[]; release?: Session[] } | null>(null);
  // stable, like `go`: every row gets it, and a new one each render would re-render them all (SessionRow's memo)
  const onRowMenu = useCallback<RowMenuFn>((s, anchor, at, readSource) => setRowMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at, readSource })), []);
  // stable too: TabRow builds the menu of a tab with several panes on onNodeMenu, and that menu is its lead row's onMenu
  const spaceClose = useStore((s) => s.features.includes(SPACE_CLOSE_FEATURE));
  const onSpaceMenu = useCallback<SpaceMenuFn>((sp, anchor, at, fold) => setSpaceMenu((m) => (!at && m?.anchor === anchor ? null : { sp, anchor, at, fold })), []);
  const onNodeMenu = useCallback<NodeMenuFn>((node, at, header, toggle) => setNodeMenu((m) => (toggle && m?.at.anchor && m.at.anchor === at.anchor ? null : { node, at, header })), []);
  const [recentFolded, toggleRecent] = useFolded("recent", true, { holds: holdsRow(recent, activeKey), scope: AGENTS_FOLD });
  const [pinnedFolded, togglePinned] = useFolded("agents-pinned", false, { holds: holdsRow(pinnedAgents, activeKey), scope: AGENTS_FOLD });
  const [launchesFolded, toggleLaunches] = useFolded("agents-launching", false, { holds: launches.some((l) => activeKey === `s:${l.machineId}/${l.id}`), scope: AGENTS_FOLD });
  const [showAllRecent, setShowAllRecent] = useState(false);
  const recentShown = showAllRecent ? recent : firstAndCurrent(recent, 8, (s) => rowKey(s) === activeKey);
  const recentState = worstTreeState(recent.map(agentTreeState));
  const recentRows = (
    <>
      <WindowedRows items={recentShown} holds={(s) => rowKey(s) === activeKey} render={(s) => (
        <SessionRow key={s.session_id} s={s} k={`s:${s.machine_id}/${s.session_id}`} reg={reg} hover={hover} active={activeKey === `s:${s.machine_id}/${s.session_id}`} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} />
      )} />
      {recent.length > 8 && (
        // expands the local recent Agents list
        <button type="button" onClick={() => setShowAllRecent((x) => !x)} className="relative z-10 w-full rounded-row px-2 py-1 text-left text-[12px] text-ink-3 hover:text-ink-2 [@media(pointer:coarse)]:min-h-11">
          {showAllRecent ? t("sidebar.show_less") : t("sidebar.show_more", { count: recent.length - recentShown.length })}
        </button>
      )}
    </>
  );
  const [linkTargetSession, setLinkTargetSession] = useState<Session | undefined>();
  const [linkTargetSpace, setLinkTargetSpace] = useState<LinkTargetSpace | undefined>();
  const closeLinkSession = useCallback(() => setLinkTargetSession(undefined), []);
  const [moveTargetSession, setMoveTargetSession] = useState<Session | undefined>();
  const closeMoveSession = useCallback(() => setMoveTargetSession(undefined), []);
  const closeLinkSpace = useCallback(() => setLinkTargetSpace(undefined), []);
  const closeMarkSeen = useCallback(() => setConfirmSeen(null), []);
  const clearKept = useCallback(() => setKept(new Set()), []);

  // With no stored membership a new tab derives the current busy layout. Once membership exists, ordinary working does
  // not pull an Idle workspace out of its section. Attention still does: needs-you, unread, replies, Just finished and
  // background waits, as does opening a row. Quieting an already active workspace leaves its membership alone.
  const retainedActive = useRef<{ value: ReadonlySet<string> | undefined } | undefined>(undefined);
  if (retainedActive.current === undefined) retainedActive.current = { value: retainedActiveSpaces() };
  const storedActive = retainedActive.current.value;
  // My terminals with shells listed is never an idle space: its shells would leave with it
  const homeWithShells = (sp: Space) => sp.sessions.some(homeSession) && homeShellTrees.some((h) => h.mid === sp.machineId);
  const busy = (sp: Space) => homeWithShells(sp) || sp.sessions.some((s) => {
    const selected = activeKey === `s:${s.machine_id}/${s.session_id}`;
    if (storedActive === undefined) return !isQuiet(s, mutes, heldOrder) || selected;
    const state = stateOf(s);
    return selected || (!isQuiet(s, mutes, heldOrder) && (state !== "working" || backgroundWaiting(s)));
  });
  // pinned spaces lead; under a quick filter nothing folds into "Idle spaces"
  const arrangedSpaces = arrangeSpaces(spaces, { pins, mutes, filtered, busy, retainedActive: storedActive });
  // A temporary filter or another grouping is not a presentation of this list and must not replace its membership.
  useLayoutEffect(() => {
    if (!loaded || filtered || shownGrouping !== "space") return;
    const keys = arrangedSpaces.active.map((sp) => sp.key);
    retainedActive.current = { value: new Set(keys) };
    try {
      const value = JSON.stringify(keys);
      if (sessionStorage.getItem(ACTIVE_SPACES_KEY) !== value) sessionStorage.setItem(ACTIVE_SPACES_KEY, value);
    } catch { /* A blocked or full store still keeps this mount's in-memory placement. */ }
  }, [arrangedSpaces, filtered, shownGrouping, loaded]);
  const { active, idle } = arrangedSpaces;
  const idleSessions = useMemo(() => idle.flatMap((sp) => sp.sessions), [idle]);
  const [idleFolded, toggleIdle] = useFolded("idle-spaces", true, { holds: idle.some((sp) => holdsRow(sp.sessions, activeKey)), scope: AGENTS_FOLD });
  useEffect(() => {
    if (!locateReq?.session) return;
    const { machineId, sessionId } = locateReq.session;
    const match = (s: Session) => s.machine_id === machineId && s.session_id === sessionId;
    const inMachineTab = shownGrouping !== "machine" || !machineTab || machineId === machineTab;
    const inVisible = inMachineTab && (
      pinnedAgents.some(match)
      || unpinned.some(match)
      || recent.some(match)
      || launches.some((l) => l.machineId === machineId && l.id === sessionId)
    );
    if (inVisible) return;
    const target = getSession(machineId, sessionId) ?? every.find(match);
    if (botmuxHidden && target && isBotmux(target)) {
      locateCtx.report(locateReq.id, "hidden-by-filter");
      return;
    }
    if (!loaded && !snapshot) return;
    if (listNote) return;
    const anyFilter = botmuxHidden || dimActive || filter !== "all" || (shownGrouping === "machine" && Boolean(machineTab));
    if (anyFilter || all.some(match) || every.some(match)) {
      locateCtx.report(locateReq.id, "hidden-by-filter");
    }
  }, [locateReq, locateCtx, shownGrouping, machineTab, pinnedAgents, unpinned, recent, launches, every, all, botmuxHidden, loaded, snapshot, listNote, dimActive, filter, effectiveHideAgentIntroduced]);
  // the computers whose My terminals the list draws as a group of Agents (By space, By machine): their shells go there
  const drawnMachines = shownGrouping === "machine" ? (tabMachine ? [tabMachine] : machineTree) : [];
  const homeHeld = new Set(
    shownGrouping === "space" ? active.filter((sp) => sp.sessions.some(homeSession)).map((sp) => sp.machineId)
      : drawnMachines.filter((m) => m.spaces.some((sp) => sp.sessions.some(homeSession))).map((m) => m.machine.id),
  );
  const homeShellsOf = (mid: string) => homeShellTrees.filter((h) => h.mid === mid).map((h) => h.sp);
  // `held`: the pointer over the list or focus in it (#11801): busy and idle keep their members while it lasts
  const tree = { machines, reg, hover, activeKey, go, mutes, onSpaceMenu, onRowMenu, onNodeMenu, onNavigate, held: engaged, stale: Boolean(snapshot) };

  // the list menu, the paged list's too (agentListItems): the Filter and Collapse all / Expand all first
  const listButton = useRef<HTMLButtonElement>(null);
  const foldItem = useGroupFoldItem({ groups: groupsRef, onAction: () => hover(null), block: foldable ? { folded, toggle: toggleBlock } : undefined, flat: chatList });
  const listItems = [
    agentFilterItem(dimFilters, () => filterMenu.openAt(listButton.current)),
    ...(foldItem ? [foldItem] : []),
    ...agentListItems({
      archives, hover, onNavigate,
      display: { value: displayValue, sort, rowStyle },
      emptyWorkspaces: shownGrouping === "repo" && !chatList ? { show: showEmptyWorkspaces, onToggle: toggleShowEmptyWorkspacesPref } : undefined,
      grouping: { groupings: availableGroupings ?? ordinaryGroupings, selection: codeProjectsActive ? CODE_PROJECTS_GROUPING : shownGrouping, onChoose: chooseGroupingOutOfChatList },
    }),
  ];

  return (
    <div data-sidebar-agents data-ui-placement={NAV_SIDEBAR_AGENTS_SECTION} ref={groupsRef}>
    <SidebarGroup className="mt-3" heading={
      <div data-sidebar-agents-controls className="pb-1">
      {/* the sidebar's top-level heading box (#10637): its controls never make it taller than Pages' or Persona chats' */}
      <div className={cx("group/sec relative flex sidebar-heading items-center gap-1 px-2", TITLE_ROW_TOUCH)}>
        {foldable ? (
          // folds the full Agents list in place
          <button type="button" aria-expanded={!folded} onClick={() => { if (folded) setOpened(true); toggleBlock(); }} className={`touch-hit relative z-10 flex min-w-0 flex-1 items-center gap-1 whitespace-nowrap text-left ${SECTION_TITLE}`}>
            <span className="min-w-0 truncate">Agents</span>
            <SidebarFoldChevron open={!folded} className="shrink-0 transition-transform" />
          </button>
        ) : (
          <span className={AGENTS_TITLE}>Agents</span>
        )}
        {folded && agentsPlacement.showCounts && <span data-ui-placement={NAV_SIDEBAR_AGENTS_COUNTS} className="flex items-center gap-1"><SessionTally sessions={live} folded /><UnreadTally n={codeProjects ? codeProjects.other.filter(conversationUnread).length + [...codeProjects.byRepo.values()].flat().filter(conversationUnread).length : 0} /></span>}
        {!folded && agentsPlacement.showPinnedChip && <PinnedAgentsButton onNavigate={onNavigate} sessions={all} placementId={NAV_SIDEBAR_AGENTS_PINNED_CHIP} />}
        {!folded && <QuickSortButton sort={sort} hover={hover} />}
        {/* Filter and fold all are rows of the ⋯ (2026-12-02), which carries the filters' count (#6589) */}
        {agentsPlacement.showDisplay && <ListMenuButton buttonRef={listButton} open={Boolean(listMenu.anchor || filterMenu.anchor)} onClick={listMenuClick(listMenu, filterMenu)} filter={{ filters: dimFilters, chatList }} placementId={NAV_SIDEBAR_AGENTS_DISPLAY} />}
        {add && !snapshot && agentsPlacement.showAdd && <AgentsAdd onNewAgent={onNewAgent} onNavigate={onNavigate} className={TITLE_ICON_TOUCH} placementId={NAV_SIDEBAR_AGENTS_ADD} />}
      </div>
      <Collapse open={!folded} sidebarFold>
        <FilterBar selection={filter} counts={filterTotals} pending={pagedTransport && !loaded && !snapshot} onChoose={choose} />
        {tabbed && <MachineTabs machines={machineTree} all={machines} selection={tabMachine ? machineTab : ""} onChoose={chooseMachineTab} />}
      </Collapse>
      </div>
    }>
      {listMenu.anchor &&
        // menu for the full Agents list
        <Menu anchor={listMenu.anchor} onClose={listMenu.close} align="right" items={listItems} />}
      <AgentFilterMenuHost menu={filterMenu} filters={dimFilters} onChange={setDimFilters} facets={facets} chatList={chatList} onToggleChatList={toggleChatList} />
      <FoldScope.Provider value={AGENTS_FOLD}>
      <Collapse open={!folded} sidebarFold unclipped>
      <div inert={folded || undefined} className={snapshot && !loadingPreview ? "opacity-80" : undefined}>
      {snapshot && !loadingPreview && <SnapshotNote at={snapshot.at} offline={hubUnreachable} />}
      {/* what filters the list, only while something does: the chips and Reset, Search as Code's plan bar */}
      {parts && facets && filterChipsShown(dimFilters) && <parts.AgentFilterChips filters={dimFilters} onChange={setDimFilters} facets={facets} plan={searchPlan} />}
      {filter === "unread" && legacyAgentIntroducedUnread > 0 && <Suspense fallback={null}><AgentIntroducedUnreadControl count={legacyAgentIntroducedUnread} showing={showHiddenAgentIntroduced} onToggleShowing={() => setShowHiddenAgentIntroduced((v) => !v)} /></Suspense>}
      {/* "herdr is not running on <computer>" with "Start" (#1916): before a message to an agent there fails */}
      {/* a GitHub star, once this browser started enough Agents and nothing waits (#5761) */}
      {!folded && <HerdrNotices />}

      {agentsPlacement.showMarkAllSeen && unreadShown.length > 0 && !snapshot && (
        <MarkAllSeenButton count={unreadShown.length} onClick={() => setConfirmSeen({ list: unreadShown, release: shown })} />
      )}

      {todosFailed && <TodosUnread />}
      {codeProjects && todosError !== null && <TodosUnread />}

      {!listNote && filtered && shown.length === 0 && pinnedAgents.length === 0 && !listedShellTrees && (
        <div className="mt-2 flex items-center gap-2 px-2 py-1.5 text-[12px] text-ink-3">
          <span className="min-w-0 flex-1 truncate">{filter !== "all" ? t("sidebar.filter_empty", { filter: AGENT_FILTERS.find((f) => f.key === filter)!.label }) : t("sidebar.no_match")}</span>
          {/* clears the Agents filters from the empty state */}
          <button type="button" onClick={() => { choose("all"); setDimFilters(DEFAULT_DIMENSION_FILTERS); }} className="touch-hit relative z-10 shrink-0 whitespace-nowrap rounded-control px-1.5 py-0.5 text-[12px] font-medium text-accent-ink hover:bg-hover">{t("sidebar.show_all")}</button>
        </div>
      )}

      {!listNote && !loadingPreview && homeShellTrees.filter(({ mid }) => !homeHeld.has(mid)).map(({ mid, sp }) => (
        <ShellSpaceSection
          key={`home:${mid}`}
          mid={mid}
          online={machines.find((m) => m.id === mid)?.online !== false}
          sp={sp}
          machineName={machines.length > 1 ? machineWithHub(mid, machines) : undefined}
          reg={reg}
          hover={hover}
          activeKey={activeKey}
          go={go}
          onNodeMenu={onNodeMenu}
        />
      ))}

      {pinnedAgents.length > 0 && !chatRowsPending && <SidebarOrderMark title={t("sidebar.pinned_section")} sessions={pinnedAgents} />}
      {pinnedAgents.length > 0 && !chatRowsPending && (
        <Section title={<span className="flex items-center gap-1"><Icon name="pin" size={10} stroke={2.2} />{t("sidebar.pinned_section")}</span>} folded={pinnedFolded} onToggle={togglePinned} right={<SessionTally sessions={pinnedAgents} folded={pinnedFolded} />}>
          {/* the rows on one rounded fill, no frame and no rules between them, as the phone's groups */}
          <InGroupFill.Provider value={rowStyle !== "cards"}>
          <div className={groupFill(rowStyle)}>
          <PinnedRows sessions={pinnedAgents} movable={!snapshot} render={(s) => {
            const key = `s:${s.machine_id}/${s.session_id}`;
            if (parts && chatList) {
              return <parts.AgentChatListRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} pinned mutes={mutes} filters={dimFilters} ctx={evalCtx} onMenu={onRowMenu} />;
            }
            return <SessionRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} />;
          }} />
          </div>
          </InGroupFill.Provider>
        </Section>
      )}

      {launches.length > 0 && <Section title={t("sidebar.launching")} folded={launchesFolded} onToggle={toggleLaunches} right={<GroupCount n={launches.length} label={t("sidebar.launching_count", { count: launches.length })} />}>
        {launches.map((launch) => <NavRow key={launch.id} k={`s:${launch.machineId}/${launch.id}`} reg={reg} hover={hover} active={activeKey === `s:${launch.machineId}/${launch.id}`} to={{ name: "session", mid: launch.machineId, sid: launch.id }} go={go} icon={launch.phase === "failed" ? "retry" : "agent"} agent={launch.phase === "failed" ? undefined : launchDisplayEngine(launch)} label={launch.text || baseName(launch.cwd) || t("sidebar.launch_untitled")} hint={launch.phase === "failed" ? t("sidebar.launch_failed") : t("sidebar.launch_background")} />)}
      </Section>}

      {loadingPreview ? <>
        {listNote}
        <SidebarOrderMark sessions={previewListed} />
        <div data-agents-preview className="mt-1 flex flex-col gap-px">
          <WindowedRows items={previewListed} holds={(s) => rowKey(s) === activeKey} render={(s) => (
            <SessionRow key={s.session_id} s={s} k={`s:${s.machine_id}/${s.session_id}`} reg={reg} hover={hover} active={activeKey === `s:${s.machine_id}/${s.session_id}`} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} onMenu={onRowMenu} />
          )} />
        </div>
      </> : listNote ?? (chatList ? parts && (
        <div className="mt-1 flex flex-col gap-1" data-testid="agent-chatlist-section">
          <SidebarOrderMark sessions={chatListUnpinned} />
          <WindowedRows items={chatListUnpinned} holds={(s) => rowKey(s) === activeKey} render={(s) => {
            const key = `s:${s.machine_id}/${s.session_id}`;
            return <parts.AgentChatListRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} pinned={false} mutes={mutes} filters={dimFilters} ctx={evalCtx} onMenu={onRowMenu} />;
          }} />
        </div>
      ) : shownGrouping === "space" ? <>
      {active.map((sp) => {
        const matched = sp.sessions.some(homeSession) ? homeShellsOf(sp.machineId) : visibleShellTrees?.[sp.machineId]?.filter((ts) => ts.label === sp.name);
        const online = machines.find((m) => m.id === sp.machineId)?.online !== false;
        const machineName = machines.length > 1 ? machineWithHub(sp.machineId, machines) : undefined;
        return <Fragment key={sp.key}>
          <SidebarOrderMark title={[spaceGroupLabel(sp), machineName].filter(Boolean).join(" · ")} sessions={sp.sessions} />
          <SpaceSection sp={sp} machineName={machineName} shells={matched?.length ? matched : undefined} online={online} reg={reg} hover={hover} activeKey={activeKey} go={go} pinned={isSpacePinned(sp.machineId, sp.name, pins)} muted={isSpaceMuted(sp, mutes)} onMenu={onSpaceMenu} onRowMenu={onRowMenu} onNodeMenu={onNodeMenu} onNavigate={onNavigate} />
        </Fragment>;
      })}
      {visibleShellTrees && machines.flatMap((m) =>
        (visibleShellTrees[m.id] ?? [])
          .filter((ts) => !active.some((sp) => sp.machineId === m.id && sp.name === ts.label))
          .map((ts) => (
            <ShellSpaceSection
              key={`shell:${m.id}/${ts.host}:${ts.id}`}
              mid={m.id}
              online={m.online}
              sp={ts}
              machineName={machines.length > 1 ? machineWithHub(m.id, machines) : undefined}
              reg={reg}
              hover={hover}
              activeKey={activeKey}
              go={go}
              onNodeMenu={onNodeMenu}
            />
          )),
      )}

      {idle.length > 0 && <SidebarOrderMark title={t("sidebar.idle_spaces", { count: idle.length })} sessions={idleSessions} />}
      {idle.length > 0 && (
        <Section title={t("sidebar.idle_spaces", { count: idle.length })} folded={idleFolded} onToggle={toggleIdle}>
          <WindowedRows items={idle.flatMap((sp) => sp.sessions.map((s) => ({ sp, s })))} holds={({ s }) => rowKey(s) === activeKey} render={({ sp, s }) => {
            const fallback = sp.sessions.length > 1 && tabLabel(s);
            return <SessionRow key={s.session_id} s={s} k={`s:${s.machine_id}/${s.session_id}`} reg={reg} hover={hover} active={activeKey === `s:${s.machine_id}/${s.session_id}`} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} tabFallback={fallback ? `${spaceGroupLabel(sp)} › ${fallback}` : undefined} onMenu={onRowMenu} />;
          }} />
        </Section>
      )}

      {loose.length > 0 && <SidebarOrderMark title={t("sidebar.other_agents")} sessions={loose} />}
      {loose.length > 0 && <LooseSection sessions={loose} reg={reg} hover={hover} activeKey={activeKey} go={go} onRowMenu={onRowMenu} />}

      </> : shownGrouping === "machine" ? (tabMachine ? [tabMachine] : machineTree).map((m) => (
        <Fragment key={m.key}>
          <SidebarOrderMark title={tabMachine ? "" : machineWithHub(m.machine.id, machines)} sessions={m.sessions} />
          <MachineSection m={m} shells={homeHeld.has(m.machine.id) ? [...homeShellsOf(m.machine.id), ...(visibleShellTrees?.[m.machine.id] ?? [])] : visibleShellTrees?.[m.machine.id]} bare={Boolean(tabMachine)} {...tree} />
        </Fragment>
      )) : shownGrouping === "repo" ? (
        <>
          {repoMachines.map((m) => (
            <Fragment key={m.key}>
            <SidebarOrderMark title={repoMachines.length <= 1 ? "" : machineWithHub(m.machine.id, machines)} sessions={m.sessions} />
            <RepoMachineSection m={m} flat={repoMachines.length <= 1} machines={machines} reg={reg} hover={hover} activeKey={activeKey} go={go} onRowMenu={onRowMenu} conversations={codeProjects?.byRepo} renderConversation={renderConversation} arrangeConversationDown={arrangeConversationDown} preloadConversationArrange={preloadConversationArrange} {...workspaceActions} />
            </Fragment>
          ))}
        </>
      ) : todoTreePending ? null : todoTree ? (
        <TodoTreeView tree={todoTree} showHost={mixedHosts} reg={reg} hover={hover} activeKey={activeKey} go={go} onRowMenu={onRowMenu} onNavigate={onNavigate} after={recent.length > 0 && (
          // "By to-do" draws "Recent (not running)" as a row like its to-dos' and groups' (#6458); its name says what it
          // holds, so no ⓘ, and like under the other groupings it is listed only with something in it (#6447, the owner)
          <><SidebarOrderMark title={t("sidebar.recent")} sessions={recent} /><GroupBranch branch="recent" name={t("sidebar.recent")} icon="history" n={recent.length} state={recentState} label={agentGroupLabel(recent, recentState)} folded={recentFolded} onToggle={toggleRecent}>
            {recentRows}
          </GroupBranch></>
        )} />
      ) : groups.map((group) => (
        <Fragment key={group.key}>
        <SidebarOrderMark title={group.name} sessions={group.sessions} />
        <AgentSection group={group} byTodo={shownGrouping === "todo"} showHost={mixedHosts} reg={reg} hover={hover} activeKey={activeKey} go={go} onRowMenu={onRowMenu} onNavigate={onNavigate} onClearSeen={clearSectionSeen} />
        </Fragment>
      )))}

      {codeProjects && renderConversation && (
        <OtherConversationsSection conversations={codeProjects.other} renderConversation={renderConversation} activeKey={activeKey} arrangeConversationDown={arrangeConversationDown} preloadConversationArrange={preloadConversationArrange} />
      )}

      {recent.length > 0 && !todoTree && <SidebarOrderMark title={t("sidebar.recent")} sessions={recent} />}
      {recent.length > 0 && !todoTree && (
        <Section title={t("sidebar.recent")} folded={recentFolded} onToggle={toggleRecent} right={<GroupCount n={recent.length} label={t("sidebar.agent_count", { count: recent.length })} />}>
          {recentRows}
        </Section>
      )}
      </div>
      </Collapse>
      </FoldScope.Provider>
    </SidebarGroup>
      {/* the row's ⋯ (and its right click): pin, rename, mute, the todo it hangs on, close, delete — a long press on iOS
          Safari sends no contextmenu, so nothing lives only there */}
      {/* the last list (snapshot): every ⋯ says it waits for the hub; nothing it shows can be changed yet */}
      {snapshot && (rowMenu || spaceMenu || nodeMenu) && (
        <SnapshotMenu
          at={nodeMenu?.at ?? (rowMenu ? rowMenu.at ?? { anchor: rowMenu.anchor } : spaceMenu ? spaceMenu.at ?? { anchor: spaceMenu.anchor } : {})}
          onClose={() => { setRowMenu(null); setSpaceMenu(null); setNodeMenu(null); }}
        />
      )}
      {rowMenu && !snapshot && <AgentRowMenu s={rowMenu.s} readSource={rowMenu.readSource} anchor={rowMenu.anchor} at={rowMenu.at} onClose={() => setRowMenu(null)} onRename={setRenaming} onDelete={setDeleting} onLinkTodo={setLinkTargetSession} onMoveToDirection={setMoveTargetSession} />}
      {spaceMenu && !snapshot && (
        <SpaceMenu
          sp={spaceMenu.sp}
          anchor={spaceMenu.anchor}
          at={spaceMenu.at}
          fold={spaceMenu.fold}
          // Close Space… (#19207) on a space's own ⋯: By project's and, as on the iPhone, By machine's
          byProject={spaceClose && (shownGrouping === "space" || shownGrouping === "machine")}
          onClose={() => setSpaceMenu(null)}
          onRename={setRenamingSpace}
          onMarkSeen={(list, release) => setConfirmSeen({ list, release })}
          onLinkTodo={(sp) => setLinkTargetSpace({ machineId: sp.machineId, space: sp.name })}
        />
      )}
      {nodeMenu && !snapshot && <NodeMenu node={nodeMenu.node} at={nodeMenu.at} header={nodeMenu.header} onClose={() => setNodeMenu(null)} changed={() => { void refresh().catch(() => {}); void refreshPanes(); }} />}
      {renaming && <RenameDialog open session={renaming} onClose={() => setRenaming(null)} />}
      {renamingSpace && <RenameSpaceDialog open session={renamingSpace} onClose={() => setRenamingSpace(null)} />}
      {deleting && <DeleteSessionDialog open session={deleting} machineName={machineWithHub(deleting.machine_id, machines)} onClose={() => setDeleting(null)} />}
      <MarkSeenDialog list={confirmSeen?.list ?? null} release={confirmSeen?.release} onClose={closeMarkSeen} onDone={clearKept} />
      <LinkTodoDialog open={Boolean(linkTargetSession)} session={linkTargetSession} onClose={closeLinkSession} />
      <LinkTodoDialog open={Boolean(linkTargetSpace)} space={linkTargetSpace} onClose={closeLinkSpace} />
      <MoveToDirectionDialog open={Boolean(moveTargetSession)} session={moveTargetSession} onClose={closeMoveSession} />
    </div>
  );
}

/** The chips' line fades out at its end, so one cut by the sidebar's edge reads as more to scroll to; the room after the
 *  last chip keeps a line that fits clear of the fade. */
const CHIPS_FADE = { maskImage: "linear-gradient(to right, #000 calc(100% - 16px), transparent)" };

/** Where a dragged pinned row would land: the row it is over, and which half. */
type PinDrop = { key: string; over: string; after: boolean };
/** The line a dragged pinned row would land on, over the gap above or under the row (inline: no class for the first
 *  screen's CSS). */
const PIN_LINE = { position: "absolute", left: 8, right: 8, height: 2, borderRadius: 1, background: "var(--color-accent)", zIndex: 2, pointerEvents: "none" } as const;

/** The Pinned group's rows, in pin order, dragged into a new one (the owner, 2026-12-04): a line shows where the row
 *  lands, and the order goes to the hub (lib/agent-actions.ts movePin), which every device lists the pins by. A drag
 *  needs a pointer that drags (a touch scrolls the list); the row menu's Pin and Unpin stay as they are. */
function PinnedRows({ sessions, movable, render }: { sessions: Session[]; movable: boolean; render: (s: Session) => React.ReactNode }) {
  const [drop, setDrop] = useState<PinDrop | null>(null);
  if (!movable || sessions.length < 2) return <>{sessions.map(render)}</>;
  return <>{sessions.map((s) => {
    const key = agentKey(s);
    const line = drop && drop.over === key && drop.key !== key ? drop.after : undefined;
    return (
      <div
        key={key}
        data-pin-row={key}
        draggable
        onDragStart={(e) => {
          startSplitDrag({ kind: "session", mid: s.machine_id, sid: s.session_id, title: s.title }, e.dataTransfer);
          e.dataTransfer.setData("text/plain", key);
          setDrop({ key, over: key, after: false });
        }}
        onDragOver={(e) => {
          if (!drop) return;
          e.preventDefault();
          e.dataTransfer.dropEffect = "move";
          const box = e.currentTarget.getBoundingClientRect();
          const after = e.clientY > box.top + box.height / 2;
          if (drop.over !== key || drop.after !== after) setDrop({ ...drop, over: key, after });
        }}
        onDrop={(e) => {
          e.preventDefault();
          if (drop && drop.key !== key) void import("../../../lib/agent-actions").then((m) => m.movePin(drop.key, key, drop.after));
          setDrop(null);
          endSplitDrag();
        }}
        onDragEnd={() => {
          setDrop(null);
          endSplitDrag();
        }}
        style={{ position: "relative", opacity: drop?.key === key ? 0.5 : undefined }}
      >
        {line !== undefined && <span aria-hidden data-pin-line style={{ ...PIN_LINE, [line ? "bottom" : "top"]: -1.5 }} />}
        {render(s)}
      </div>
    );
  })}</>;
}

/** A segment of the sidebar's segmented rows (the quick filters, the machine tabs). */
const SEGMENT = "touch-hit relative z-[1] flex h-6 items-center gap-1 whitespace-nowrap rounded-full px-[7px] text-[11.5px] transition-colors duration-150";
const MACHINE_TAB_KEY = "persona.agentMachineTab";

/** By machine, the computers as tabs (the owner, 2026-12-04: a tap filters, where a heading only folded): All, then each
 *  computer in the list's order, a needs-you mark on one that waits for you. The quick filters' track and thumb. */
const MachineTabs = memo(function MachineTabs({ machines, all, selection, onChoose }: { machines: readonly HerdrMachine[]; all: Machine[]; selection: string; onChoose: (id: string) => void }) {
  // a filter: one computer, or all of them, picked in a radio group (#24539: not a tab bar)
  const ids = ["", ...machines.map((m) => m.machine.id)];
  // the selected tab is kept in view (#23823): past the strip's edge, or under its fade, it scrolls in — at once when the
  // strip first draws, gliding when the selection moves, as reduced motion allows; a mouse wheel scrolls the strip (#26203)
  const strip = useSidewaysRow({ chosen: selection });
  const tab = (id: string, label: React.ReactNode, name: string, dim?: boolean) => {
    const on = id === selection;
    return (
      // selects a computer within the Agents filter
      <button key={id || "all"} type="button" role="radio" aria-checked={on} tabIndex={on || (!id && !ids.includes(selection)) ? 0 : -1} data-selected={on} title={name} onClick={() => onChoose(id)}
        onKeyDown={(e) => onSegmentKey(e, ids.indexOf(id), ids.length, (j) => onChoose(ids[j]!))}
        className={cx(SEGMENT, on ? "font-medium text-ink" : dim ? "text-ink-3 hover:text-ink" : "text-ink-2 hover:text-ink")}>
        {label}
      </button>
    );
  };
  const everything = t("sidebar.machine_tabs_all");
  return (
    <div ref={strip} data-machine-tabs className="scrollbar-none mt-1 flex gap-0.5 overflow-x-auto px-1" style={CHIPS_FADE}>
      <SegmentedTrack role="radiogroup" label={t("lib-agent-groups.by_machine")} className="inline-flex shrink-0 items-center gap-0.5 rounded-full p-0.5" thumbClassName="rounded-full">
        {tab("", everything, everything)}
        {machines.map((m) => {
          const name = machineWithHub(m.machine.id, all);
          return tab(m.machine.id, <>{m.needs > 0 && <StatusMark state="needs_you" size="sm" />}{name}</>, name, !m.machine.online);
        })}
      </SegmentedTrack>
      <span aria-hidden className="w-4 shrink-0" />
    </div>
  );
});

/** Quick filters describe the visible inventory; an empty Lark filter is never offered. One segmented control (the
 *  design system's track and sliding thumb; the owner, 2026-12-02: chips read as loose and the chosen one did not stand
 *  out); the pinned Agents are a button on the title row (PinnedAgentsButton), not a filter. */
const FilterBar = memo(function FilterBar({ selection, counts, pending, onChoose }: { selection: AgentFilter; counts: FilterCounts; pending?: boolean; onChoose: (f: AgentFilter) => void }) {
  const live = shownFilters(selection, counts);
  // Hold the buttons through the current choice. New states appear to its right
  // and empty states to its left keep their slot until the user switches.
  const [held, setHeld] = useState<AgentFilter[]>([]);
  const prefix = held.at(-1) === selection ? held : live.slice(0, live.indexOf(selection) + 1);
  if (prefix !== held && !pending && counts !== NO_COUNTS && prefix.length) setHeld(prefix);
  const keys = [...prefix.filter((k) => k !== "feishu" || counts.feishu > 0), ...live.filter((k) => !prefix.includes(k))];
  const row = useSidewaysRow({ chosen: selection });
  if (keys.length < 2) return null;
  return (
    // one line that scrolls sideways, as the phone's chips do (and with a mouse wheel), never a second row under the title
    <div ref={row} className="scrollbar-none mt-1.5 flex gap-0.5 overflow-x-auto px-1" style={CHIPS_FADE}>
      <SegmentedTrack role="radiogroup" label={t("sidebar.quick_filters")} className="inline-flex shrink-0 items-center gap-0.5 rounded-full p-0.5" thumbClassName="rounded-full">
      {keys.map((k) => {
        const f = AGENT_FILTERS.find((x) => x.key === k)!;
        const on = k === selection;
        const empty = !live.includes(k);
        const n = k === "all" || (pending && !counts[k]) ? undefined : counts[k];
        return (
          // selects a status within the Agents filter
          <button
            key={k}
            type="button"
            role="radio"
            disabled={empty}
            aria-checked={on}
            data-selected={on}
            aria-label={n === undefined ? f.label : `${f.label} ${n}`}
            title={f.label}
            onClick={() => onChoose(k)}
            className={cx(SEGMENT, on ? "font-medium text-ink" : "text-ink-2 hover:text-ink", empty && "opacity-50 [&_.busy-motion]:[animation-play-state:paused]")}
          >
            {f.state && <StatusMark state={f.state} size="sm" waiting={k === "bg_waiting"} />}
            {/* a state's chip is its mark and count until chosen, so every chip fits the line; its name is the tooltip */}
            {(on || !f.state) && f.label}
            {n !== undefined && <span className={cx("tabular-nums", on ? "text-ink-2" : "text-ink-3")}>{n}</span>}
          </button>
        );
      })}
      </SegmentedTrack>
      <span aria-hidden className="w-4 shrink-0" />
    </div>
  );
});

// Every group in the sidebar is one of these: its title folds it, and the fold is kept in this browser (useFolded).
function AgentSection({ group, byTodo, showHost, reg, hover, activeKey, go, onRowMenu, onNavigate, onClearSeen }: { group: AgentGroup; byTodo?: boolean; showHost?: boolean; reg: RegFn; hover: (k: string | null) => void; activeKey: string; go: GoFn; onRowMenu: RowMenuFn; onNavigate?: () => void; onClearSeen?: (keys: string[]) => void }) {
  const [folded, toggle] = useFolded(group.key, group.folded, { follow: true, holds: holdsRow(group.sessions, activeKey) });
  const row = (s: Session) => {
    const key = `s:${s.machine_id}/${s.session_id}`;
    return <SessionRow key={key} s={s} k={key} reg={reg} hover={hover} active={activeKey === key} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go} host={showHost && sessionHost(s) !== "herdr" ? engineName(sessionHost(s)) : undefined} showTodoTag={!byTodo} onMenu={onRowMenu} />;
  };

  const statusInfo = group.todoStatus ? TODO_STATUS_INFO[group.todoStatus as TodoStatus] : undefined;
  const statusTone = statusInfo ? TODO_TONE_CLASS[statusInfo.tone] : "text-ink-3";

  const titleNode = group.todoId ? (
    <span className="flex min-w-0 items-center gap-1.5">
      <Icon name="todo" size={12} stroke={2} className="shrink-0 text-ink-3" />
      <span
        onClick={(e) => {
          e.stopPropagation();
          openTodoFromTag(group.todoId!, navigate, onNavigate);
        }}
        className="truncate normal-case tracking-normal hover:underline hover:text-ink cursor-pointer"
      >
        {group.name}
      </span>
    </span>
  ) : (
    <span className="flex min-w-0 items-center gap-1.5">
      {group.state && <span aria-hidden><StatusMark state={group.state} size="sm" waiting={group.waiting} /></span>}
      <span className="truncate">{group.name}</span>
    </span>
  );

  const heldRows = group.heldSeen ?? [];
  const counted = group.state === "needs_you" ? group.sessions.filter((s) => s.view ? s.view.counted : true).length : Math.max(0, group.sessions.length - heldRows.length);
  const countNode = <GroupCount n={counted} label={t("sidebar.agent_count", { count: counted })} />;
  const rightNode = group.todoStatus ? (
    <span className={cx("text-[11px] font-semibold tracking-normal normal-case", statusTone)}>
      {statusInfo?.label}
    </span>
  ) : heldRows.length > 0 && onClearSeen ? (
    <span className="flex shrink-0 items-center gap-1.5">
      <Suspense fallback={null}><ClearSeenButton count={heldRows.length} onClear={() => onClearSeen(heldRows.map(agentKey))} /></Suspense>
      {countNode}
    </span>
  ) : countNode;

  return (
    <Section title={titleNode} folded={folded} onToggle={toggle} right={rightNode}>
      <WindowedRows items={group.sessions} holds={(s) => rowKey(s) === activeKey} render={row} />
    </Section>
  );
}

// A section's "+" (a new conversation, a new agent): quiet, next to the section's title.
/** A small button at the end of a section's heading: "+" (add), or another page of the section (`icon`). */
/** A section title's own action as an icon (New chat on Persona chats, New group…); `active`: the page it opens is open. */
