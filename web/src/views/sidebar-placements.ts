// Pure runtime projection for `core/navigation.sidebar-header`, `core/navigation.sidebar-conversations`,
// `core/navigation.sidebar-agents`, and `core/navigation.sidebar-footer` (#28869 Phase 3-a3, Phase 7-1 & Phase 8-1).
// Keeps `core/navigation.switch-assistant`, main-chat navigation, and sidebar collapse host-protected,
// never reads or writes legacy `/navigation` page groups, and preserves zero-disturbance bundled defaults.
import type { ShellContribution } from "../core/ui-contracts";
import { DEFAULT_SIDEBAR_AGENTS, type ProjectedSidebarAgents } from "../lib/sidebar-agents-placement";
import { DEFAULT_ROW_DISPLAY, type SidebarRowDisplayPrefs } from "../lib/sidebar-display";
import { RECENT_DEFAULT } from "../lib/sidebar-recent";
import type { PublicPlacements } from "../lib/ui-placements-client";
export { orderPlacementGroup } from "../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import {
  releasedSidebarAgentsSpec,
  releasedSidebarConversationsSpec,
  releasedSidebarFooterSpec,
  releasedSidebarHeaderSpec,
} from "./ui-placements-released";
import { resolveRegionPlacements } from "../lib/ui-placements-resolve";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type {
  UIPlacementIndent,
  UIPlacementIndentAnchor,
  UIPlacementIndentChoices,
  UIPlacementVisibility,
} from "../lib/ui-placements-wire";

export { DEFAULT_SIDEBAR_AGENTS, type ProjectedSidebarAgents };

export type SidebarHeaderVariant = "icon" | "icon-label";
export type SidebarConversationVariant = "three-column" | "default" | "compact";
export type SidebarSpacesVariant = "icon-label" | "icon" | "icon-badge";
export type SidebarUsageVariant = "summary" | "compact" | "icon";

export function normalizeSidebarHeaderVariant(variant?: string): SidebarHeaderVariant {
  return variant === "icon-label" ? "icon-label" : "icon";
}

export function normalizeSidebarConversationVariant(variant?: string): SidebarConversationVariant {
  return variant === "three-column" || variant === "compact" ? variant : "default";
}

export function normalizeSidebarSpacesVariant(variant?: string): SidebarSpacesVariant {
  return variant === "icon" || variant === "icon-badge" ? variant : "icon-label";
}

export function normalizeSidebarUsageVariant(variant?: string): SidebarUsageVariant {
  return variant === "compact" || variant === "icon" ? variant : "summary";
}

export const SIDEBAR_HEADER_REGION = "core/navigation.sidebar-header" satisfies WebUIPlacementRegionID;
export const SIDEBAR_CONVERSATIONS_REGION = "core/navigation.sidebar-conversations" satisfies WebUIPlacementRegionID;
export const SIDEBAR_AGENTS_REGION = "core/navigation.sidebar-agents" satisfies WebUIPlacementRegionID;
export const SIDEBAR_FOOTER_REGION = "core/navigation.sidebar-footer" satisfies WebUIPlacementRegionID;

export const NAV_SEARCH_CHATS = "core/navigation.search-chats" satisfies WebUIPlacementEntryID;
export const NAV_OPEN_SPLIT = "core/navigation.open-split" satisfies WebUIPlacementEntryID;
export const NAV_THEME = "core/navigation.theme" satisfies WebUIPlacementEntryID;
export const NAV_FULLSCREEN = "core/navigation.fullscreen" satisfies WebUIPlacementEntryID;

export const NAV_CONVERSATION_DISPLAY = "core/navigation.conversation-display" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_CREATE = "core/navigation.conversation-create" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_STATUS_COUNTS = "core/navigation.conversation-status-counts" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_HOVER_CARD = "core/navigation.conversation-hover-card" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_VIEW_ALL = "core/navigation.conversation-view-all" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_PINNED_SECTION = "core/navigation.conversation-pinned-section" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_TAG_GROUPS = "core/navigation.conversation-tag-groups" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_WAITING_SECTION = "core/navigation.conversation-waiting-section" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_RECENT_SECTION = "core/navigation.conversation-recent-section" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_DIRECTION_TODOS = "core/navigation.conversation-direction-todos" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_DIRECTION_DETAILS = "core/navigation.conversation-direction-details" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_CREATE_DIRECTION = "core/navigation.conversation-create-direction" satisfies WebUIPlacementEntryID;
export const NAV_CONVERSATION_DIRECTION_TODO_TREE = "core/navigation.conversation-direction-todo-tree" satisfies WebUIPlacementEntryID;

type RowDecorationID = Extract<ShellContribution, {
  role: "row-decoration"; region: typeof SIDEBAR_CONVERSATIONS_REGION;
}>["id"];

export const NAV_CONVERSATION_ROW_TODO_TAG = "core/navigation.conversation-row-todo-tag" satisfies RowDecorationID;
export const NAV_CONVERSATION_ROW_MACHINE = "core/navigation.conversation-row-machine" satisfies RowDecorationID;
export const NAV_CONVERSATION_ROW_ORIGIN = "core/navigation.conversation-row-origin" satisfies RowDecorationID;
export const NAV_CONVERSATION_ROW_TIMESTAMP = "core/navigation.conversation-row-timestamp" satisfies RowDecorationID;
export const NAV_CONVERSATION_ROW_SECONDARY_HINTS = "core/navigation.conversation-row-secondary-hints" satisfies RowDecorationID;
export const NAV_CONVERSATION_ROW_DIRECTION_BADGE = "core/navigation.conversation-row-direction-badge" satisfies RowDecorationID;

export const NAV_SIDEBAR_AGENTS_SECTION = "core/navigation.sidebar-agents-section" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_COUNTS = "core/navigation.sidebar-agents-counts" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_PINNED_CHIP = "core/navigation.sidebar-agents-pinned-chip" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_DISPLAY = "core/navigation.sidebar-agents-display" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_ADD = "core/navigation.sidebar-agents-add" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_ARCHIVES = "core/navigation.sidebar-agents-archives" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN = "core/navigation.sidebar-agents-mark-all-seen" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_SNOOZED = "core/navigation.sidebar-agents-snoozed" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_AGENTS_HIDDEN = "core/navigation.sidebar-agents-hidden" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_HISTORY = "core/navigation.sidebar-history" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_TERMINAL = "core/navigation.sidebar-terminal" satisfies WebUIPlacementEntryID;

export const NAV_SIDEBAR_SPACES = "core/navigation.sidebar-spaces" satisfies WebUIPlacementEntryID;
export const NAV_SIDEBAR_USAGE = "core/navigation.sidebar-usage" satisfies WebUIPlacementEntryID;

export const sidebarHeaderPlacementBinding = {
  region: SIDEBAR_HEADER_REGION,
  entries: {
    [NAV_SEARCH_CHATS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_OPEN_SPLIT]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_THEME]: { defaultVisibility: "more" as UIPlacementVisibility },
    [NAV_FULLSCREEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export const sidebarConversationsPlacementBinding = {
  region: SIDEBAR_CONVERSATIONS_REGION,
  entries: {
    [NAV_CONVERSATION_DISPLAY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_CREATE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_STATUS_COUNTS]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_CONVERSATION_HOVER_CARD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_VIEW_ALL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_PINNED_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_TAG_GROUPS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_WAITING_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_RECENT_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_DIRECTION_TODOS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_DIRECTION_DETAILS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_TODO_TAG]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_MACHINE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_ORIGIN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_TIMESTAMP]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_SECONDARY_HINTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_CONVERSATION_ROW_DIRECTION_BADGE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_CONVERSATION_CREATE_DIRECTION]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_CONVERSATION_DIRECTION_TODO_TREE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export const sidebarAgentsPlacementBinding = {
  region: SIDEBAR_AGENTS_REGION,
  entries: {
    [NAV_SIDEBAR_AGENTS_SECTION]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_COUNTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_PINNED_CHIP]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_DISPLAY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_ADD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_HISTORY]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_SIDEBAR_TERMINAL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_ARCHIVES]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_SNOOZED]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [NAV_SIDEBAR_AGENTS_HIDDEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export const sidebarFooterPlacementBinding = {
  region: SIDEBAR_FOOTER_REGION,
  entries: {
    [NAV_SIDEBAR_SPACES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [NAV_SIDEBAR_USAGE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type SidebarHeaderEntryID = keyof typeof sidebarHeaderPlacementBinding.entries;
export type SidebarHeaderBarEntryID = SidebarHeaderEntryID;
export type SidebarConversationActionEntryID = typeof NAV_CONVERSATION_DISPLAY | typeof NAV_CONVERSATION_CREATE;
export type SidebarConversationSectionEntryID =
  | typeof NAV_CONVERSATION_PINNED_SECTION
  | typeof NAV_CONVERSATION_TAG_GROUPS
  | typeof NAV_CONVERSATION_WAITING_SECTION
  | typeof NAV_CONVERSATION_RECENT_SECTION;
export type SidebarConversationsEntryID = keyof typeof sidebarConversationsPlacementBinding.entries;
export type SidebarAgentsEntryID = keyof typeof sidebarAgentsPlacementBinding.entries;
export type SidebarFooterEntryID = keyof typeof sidebarFooterPlacementBinding.entries;

const HEADER_BAR_IDS = new Set<string>([NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, NAV_FULLSCREEN]);
const BUNDLED_HEADER_BAR: readonly SidebarHeaderBarEntryID[] = [NAV_SEARCH_CHATS, NAV_OPEN_SPLIT];
export const CONVERSATION_ACTION_IDS: readonly SidebarConversationActionEntryID[] = [NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_CREATE];
export const CONVERSATION_SECTION_IDS: readonly SidebarConversationSectionEntryID[] = [
  NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_TAG_GROUPS,
  NAV_CONVERSATION_WAITING_SECTION,
  NAV_CONVERSATION_RECENT_SECTION,
];

const DEFAULT_HEADER_VARIANTS: Readonly<Record<SidebarHeaderEntryID, SidebarHeaderVariant>> = {
  [NAV_SEARCH_CHATS]: "icon",
  [NAV_OPEN_SPLIT]: "icon",
  [NAV_THEME]: "icon",
  [NAV_FULLSCREEN]: "icon",
};

const CONVERSATION_ACTION_SET = new Set<string>(CONVERSATION_ACTION_IDS);
const CONVERSATION_SECTION_SET = new Set<string>(CONVERSATION_SECTION_IDS);

export interface ProjectedSidebarHeader {
  /** Header action buttons shown beside the host-protected AssistantSwitcher, in projected order. */
  barOrder: readonly SidebarHeaderBarEntryID[];
  showSearch: boolean;
  showSplit: boolean;
  showThemeInMenu: boolean;
  showFullscreenInBar: boolean;
  /** Whether fullscreen is allowed inside AssistantSwitcherMenu (true in bundled mode for mobile compat; follows placement when Hub-backed). */
  showFullscreenInMenu: boolean;
  /** True when `core/navigation.fullscreen` was explicitly pinned via placements (allows desktop fullscreen too). */
  fullscreenPinned: boolean;
  /** Normalized per-entry display variants (`icon` default, `icon-label` in non-rail sidebar). */
  variants: Readonly<Record<SidebarHeaderEntryID, SidebarHeaderVariant>>;
}

const BUNDLED_SIDEBAR_HEADER: ProjectedSidebarHeader = {
  barOrder: BUNDLED_HEADER_BAR,
  showSearch: true,
  showSplit: true,
  showThemeInMenu: true,
  showFullscreenInBar: false,
  showFullscreenInMenu: true,
  fullscreenPinned: false,
  variants: DEFAULT_HEADER_VARIANTS,
};

export function projectSidebarHeader(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarHeader {
  if (!placements) return BUNDLED_SIDEBAR_HEADER;
  const resolved = resolveRegionPlacements(placements, formFactor, releasedSidebarHeaderSpec());
  if (!resolved.live) return BUNDLED_SIDEBAR_HEADER;

  const rawBar: SidebarHeaderBarEntryID[] = [];
  const variants: Record<SidebarHeaderEntryID, SidebarHeaderVariant> = { ...DEFAULT_HEADER_VARIANTS };
  let themeVis: UIPlacementVisibility = "hidden";
  let fullscreenVis: UIPlacementVisibility = "hidden";

  for (const entry of resolved.entries) {
    if (entry.id === NAV_THEME) {
      themeVis = entry.visibility;
      const v = normalizeSidebarHeaderVariant(entry.variant);
      variants[NAV_THEME] = v;
      if (entry.visibility === "pinned" && v === "icon-label") {
        rawBar.push(NAV_THEME);
      }
      continue;
    }
    if (entry.id === NAV_FULLSCREEN) {
      fullscreenVis = entry.visibility;
    }
    if (HEADER_BAR_IDS.has(entry.id)) {
      const id = entry.id as SidebarHeaderEntryID;
      variants[id] = normalizeSidebarHeaderVariant(entry.variant);
      if (entry.visibility === "pinned") {
        rawBar.push(id);
      }
    }
  }

  const barOrder = resolved.limit !== undefined ? rawBar.slice(0, resolved.limit) : rawBar;
  const barSet = new Set<SidebarHeaderBarEntryID>(barOrder);

  return {
    barOrder,
    showSearch: barSet.has(NAV_SEARCH_CHATS),
    showSplit: barSet.has(NAV_OPEN_SPLIT),
    showThemeInMenu: themeVis !== "hidden",
    showFullscreenInBar: barSet.has(NAV_FULLSCREEN),
    // An untouched layout has it in the menu. With templates, only hiding it takes it away, not placing its neighbours.
    showFullscreenInMenu: fullscreenVis !== "hidden" || Boolean(placements.web_template && !resolved.adopted.has(NAV_FULLSCREEN)),
    fullscreenPinned: fullscreenVis === "pinned",
    variants,
  };
}

export interface SidebarConversationIndent {
  heading_units: number;
  row_units: number;
  anchor: UIPlacementIndentAnchor;
}

export const DEFAULT_SIDEBAR_CONVERSATION_INDENT: SidebarConversationIndent = {
  heading_units: 0,
  row_units: 0,
  anchor: "disclosure",
};

const clamp = (v: number | undefined, lo: number, hi: number, fb: number) =>
  Number.isFinite(v) ? Math.min(hi, Math.max(lo, Math.round(v!))) : fb;

export function resolveSidebarConversationIndent(
  indent: UIPlacementIndent | undefined,
  choice?: UIPlacementIndentChoices,
): SidebarConversationIndent {
  const h = clamp(indent?.heading_units, choice?.min_heading_units ?? 0, choice?.max_heading_units ?? 4, DEFAULT_SIDEBAR_CONVERSATION_INDENT.heading_units);
  const r = clamp(indent?.row_units, choice?.min_row_units ?? 0, choice?.max_row_units ?? 8, DEFAULT_SIDEBAR_CONVERSATION_INDENT.row_units);
  const a = indent?.anchor;
  const anchor = a && (choice ? choice.anchors.includes(a) : a === "disclosure" || a === "dot") ? a : (choice?.default_anchor ?? "disclosure");
  return h === 0 && r === 0 && anchor === "disclosure" ? DEFAULT_SIDEBAR_CONVERSATION_INDENT : { heading_units: h, row_units: r, anchor };
}

export interface ProjectedSidebarConversations {
  /** Visible section-header action buttons in projected order. */
  actions: readonly SidebarConversationActionEntryID[];
  /** Visible conversation subsections in projected order. */
  sectionOrder: readonly SidebarConversationSectionEntryID[];
  showDisplay: boolean;
  showCreate: boolean;
  showStatusCounts: boolean;
  showHoverCard: boolean;
  showViewAll: boolean;
  showPinnedSection: boolean;
  showTagGroups: boolean;
  showWaitingSection: boolean;
  showRecentSection: boolean;
  showDirectionTodos: boolean;
  showDirectionDetails: boolean;
  showCreateDirection: boolean;
  showDirectionTodoTree: boolean;
  rowDisplay: SidebarRowDisplayPrefs;
  /** Effective Recent conversations count (`MAX_SAFE_INTEGER` when placement limit is `0`). */
  recentLimit: number;
  /** Raw projected placement limit when available (`undefined` if unconfigured). */
  limit?: number;
  /** Effective sidebar conversation layout style (`"default"` until initialized or opted into `"three-column"` / `"compact"`). */
  variant: SidebarConversationVariant;
  /** Effective scoped list indentation in 4px units and alignment anchor. */
  indent: SidebarConversationIndent;
}

export const DEFAULT_SIDEBAR_CONVERSATIONS: ProjectedSidebarConversations = {
  actions: CONVERSATION_ACTION_IDS,
  sectionOrder: CONVERSATION_SECTION_IDS,
  showDisplay: true,
  showCreate: true,
  showStatusCounts: false,
  showHoverCard: true,
  showViewAll: true,
  showPinnedSection: true,
  showTagGroups: true,
  showWaitingSection: true,
  showRecentSection: true,
  showDirectionTodos: true,
  showDirectionDetails: true,
  showCreateDirection: false,
  showDirectionTodoTree: false,
  rowDisplay: DEFAULT_ROW_DISPLAY,
  recentLimit: RECENT_DEFAULT,
  variant: "default",
  indent: DEFAULT_SIDEBAR_CONVERSATION_INDENT,
};

export function projectSidebarConversations(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
  localRecentCount: number = RECENT_DEFAULT,
  readOnly = false,
): ProjectedSidebarConversations {
  const defaultLimit = placements && !readOnly ? RECENT_DEFAULT : localRecentCount;
  if (!placements) {
    return defaultLimit === RECENT_DEFAULT
      ? DEFAULT_SIDEBAR_CONVERSATIONS
      : { ...DEFAULT_SIDEBAR_CONVERSATIONS, recentLimit: defaultLimit };
  }
  const resolved = resolveRegionPlacements(placements, formFactor, releasedSidebarConversationsSpec());
  if (!resolved.fromServerResolved && !resolved.hasBucket) {
    return defaultLimit === RECENT_DEFAULT
      ? DEFAULT_SIDEBAR_CONVERSATIONS
      : { ...DEFAULT_SIDEBAR_CONVERSATIONS, recentLimit: defaultLimit };
  }

  const visById = new Map<string, UIPlacementVisibility>();
  for (const entry of resolved.entries) {
    visById.set(entry.id, entry.visibility);
  }
  const actions = resolved.order
    .filter((id): id is SidebarConversationActionEntryID => CONVERSATION_ACTION_SET.has(id))
    .filter((id) => visById.has(id) && visById.get(id) !== "hidden");
  const sectionOrder = resolved.order
    .filter((id): id is SidebarConversationSectionEntryID => CONVERSATION_SECTION_SET.has(id))
    .filter((id) => visById.get(id) !== "hidden");

  const limit = readOnly ? undefined : resolved.limit;
  const on = (id: string) => visById.get(id) !== "hidden";
  const pinnedOnly = (id: string) => visById.get(id) === "pinned";
  const scope = webUIPlacementScope(formFactor);
  const choice = placements.recommendation.indent_choices?.find(
    (c) => c.scope === scope && c.region_id === SIDEBAR_CONVERSATIONS_REGION,
  );
  return {
    actions,
    sectionOrder,
    showDisplay: actions.includes(NAV_CONVERSATION_DISPLAY),
    showCreate: actions.includes(NAV_CONVERSATION_CREATE),
    showStatusCounts: on(NAV_CONVERSATION_STATUS_COUNTS),
    showHoverCard: on(NAV_CONVERSATION_HOVER_CARD),
    showViewAll: visById.get(NAV_CONVERSATION_VIEW_ALL) !== "hidden",
    showPinnedSection: on(NAV_CONVERSATION_PINNED_SECTION),
    showTagGroups: on(NAV_CONVERSATION_TAG_GROUPS),
    showWaitingSection: on(NAV_CONVERSATION_WAITING_SECTION),
    showRecentSection: on(NAV_CONVERSATION_RECENT_SECTION),
    showDirectionTodos: on(NAV_CONVERSATION_DIRECTION_TODOS),
    showDirectionDetails: on(NAV_CONVERSATION_DIRECTION_DETAILS),
    showCreateDirection: visById.get(NAV_CONVERSATION_CREATE_DIRECTION) === "pinned",
    showDirectionTodoTree: visById.get(NAV_CONVERSATION_DIRECTION_TODO_TREE) === "pinned",
    rowDisplay: {
      todoTag: on(NAV_CONVERSATION_ROW_TODO_TAG),
      directionBadge: pinnedOnly(NAV_CONVERSATION_ROW_DIRECTION_BADGE),
      machineBadge: pinnedOnly(NAV_CONVERSATION_ROW_MACHINE),
      originMark: on(NAV_CONVERSATION_ROW_ORIGIN),
      timestamp: on(NAV_CONVERSATION_ROW_TIMESTAMP),
      secondaryHints: on(NAV_CONVERSATION_ROW_SECONDARY_HINTS),
    },
    recentLimit: limit === 0 ? Number.MAX_SAFE_INTEGER : limit ?? defaultLimit,
    limit,
    variant: normalizeSidebarConversationVariant(resolved.variant),
    indent: resolveSidebarConversationIndent(resolved.indent, choice),
  };
}

export function projectSidebarAgents(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarAgents {
  if (!placements) return DEFAULT_SIDEBAR_AGENTS;
  const resolved = resolveRegionPlacements(placements, formFactor, releasedSidebarAgentsSpec());
  if (!resolved.fromServerResolved && !resolved.hasBucket) return DEFAULT_SIDEBAR_AGENTS;
  const vis = new Map(Object.entries(resolved.visibility));
  const on = (id: SidebarAgentsEntryID) => resolved.visibility[id] !== "hidden";
  const sec = resolved.byId.get(NAV_SIDEBAR_AGENTS_SECTION);
  return {
    showSection: on(NAV_SIDEBAR_AGENTS_SECTION),
    ...(sec?.source === "override" && sec.visibility !== "hidden" && { explicitPinned: true }),
    showCounts: on(NAV_SIDEBAR_AGENTS_COUNTS),
    showPinnedChip: on(NAV_SIDEBAR_AGENTS_PINNED_CHIP),
    showDisplay: on(NAV_SIDEBAR_AGENTS_DISPLAY),
    showAdd: on(NAV_SIDEBAR_AGENTS_ADD),
    showArchives: on(NAV_SIDEBAR_AGENTS_ARCHIVES),
    showMarkAllSeen: on(NAV_SIDEBAR_AGENTS_MARK_ALL_SEEN),
    showSnoozed: vis.get(NAV_SIDEBAR_AGENTS_SNOOZED) !== "hidden",
    showHiddenSessions: vis.get(NAV_SIDEBAR_AGENTS_HIDDEN) === "pinned",
    showHistory: on(NAV_SIDEBAR_HISTORY),
    showTerminal: on(NAV_SIDEBAR_TERMINAL),
  };
}

export interface ProjectedSidebarFooter {
  showSpaces: boolean;
  showUsage: boolean;
  spacesVariant: SidebarSpacesVariant;
  usageVariant: SidebarUsageVariant;
}

export const DEFAULT_SIDEBAR_FOOTER: ProjectedSidebarFooter = {
  showSpaces: true,
  showUsage: true,
  spacesVariant: "icon-label",
  usageVariant: "summary",
};

export function projectSidebarFooter(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSidebarFooter {
  if (!placements) return DEFAULT_SIDEBAR_FOOTER;
  const resolved = resolveRegionPlacements(placements, formFactor, releasedSidebarFooterSpec());
  if (!resolved.fromServerResolved && !resolved.hasBucket) return DEFAULT_SIDEBAR_FOOTER;
  return {
    showSpaces: resolved.visibility[NAV_SIDEBAR_SPACES] !== "hidden",
    showUsage: resolved.visibility[NAV_SIDEBAR_USAGE] !== "hidden",
    spacesVariant: normalizeSidebarSpacesVariant(resolved.byId.get(NAV_SIDEBAR_SPACES)?.variant),
    usageVariant: normalizeSidebarUsageVariant(resolved.byId.get(NAV_SIDEBAR_USAGE)?.variant),
  };
}
