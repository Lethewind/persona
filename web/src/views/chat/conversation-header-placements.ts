import type { MessageActionID } from "../shell/chat/message-action-model";
import type { ShellHost } from "../../core/ui-contracts";
import { t } from "../../i18n";
import { onDemand } from "../../lib/on-demand";
import { bundledConversationTasks } from "../../lib/ui-placements-legacy-compat";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID } from "../../lib/ui-placements-registry";
import type { UIPlacementBucket, UIPlacementLayout, UIPlacementRecommendation, UIPlacementVisibility } from "../../lib/ui-placements-wire";
import { fixedChatKeys, headerActionsPlacementBinding, headerOverflowPlacementBinding } from "./fixed-chat-placements";
import type { IconName } from "../../ui/icons";

export const CONVERSATION_HEADER_REGION = "core/conversation.header" satisfies Extract<ShellHost, { role: "conversation-frame" }>["region"];

export const CONVERSATION_TASKS = "core/conversation.tasks" satisfies WebUIPlacementEntryID;
export const CONVERSATION_LOCATE_IN_SIDEBAR = "core/conversation.locate-in-sidebar" satisfies WebUIPlacementEntryID;
export const CONVERSATION_SESSION_OVERVIEW = "core/conversation.session-overview" satisfies WebUIPlacementEntryID;
export const CONVERSATION_FILES = "core/conversation.files" satisfies WebUIPlacementEntryID;
export const CONVERSATION_NEW_CHAT = "core/conversation.new-chat" satisfies WebUIPlacementEntryID;
export const CONVERSATION_SHARE = "core/conversation.share" satisfies WebUIPlacementEntryID;
export const CONVERSATION_FIND = "core/conversation.find" satisfies WebUIPlacementEntryID;
export const CONVERSATION_KNOWLEDGE = "core/conversation.knowledge" satisfies WebUIPlacementEntryID;
export const CONVERSATION_ASK_ON_SIDE = "core/conversation.ask-on-side" satisfies WebUIPlacementEntryID;
export const CONVERSATION_RENAME = "core/conversation.rename" satisfies WebUIPlacementEntryID;
export const CONVERSATION_AUTO_RENAME = "core/conversation.auto-rename" satisfies WebUIPlacementEntryID;
export const CONVERSATION_EXPORT = "core/conversation.export" satisfies MessageActionID<"core/conversation.header">;
export const CONVERSATION_ARCHIVE = "core/conversation.archive" satisfies WebUIPlacementEntryID;
export const CONVERSATION_TERMINAL = "core/conversation.terminal" satisfies WebUIPlacementEntryID;
export const CONVERSATION_COMPACT = "core/conversation.compact" satisfies WebUIPlacementEntryID;
export const CONVERSATION_NEW_SEGMENT = "core/conversation.new-segment" satisfies WebUIPlacementEntryID;
export const CONVERSATION_CLEAR = "core/conversation.clear" satisfies WebUIPlacementEntryID;
export const CONVERSATION_NEW_MAIN = "core/conversation.new-main" satisfies WebUIPlacementEntryID;
export const CONVERSATION_PIN = "core/conversation.pin" satisfies WebUIPlacementEntryID;
export const CONVERSATION_MUTE = "core/conversation.mute" satisfies WebUIPlacementEntryID;
export const CONVERSATION_GIT = "core/conversation.git" satisfies WebUIPlacementEntryID;
export const CONVERSATION_REVIEW_CHANGES = "core/conversation.review-changes" satisfies WebUIPlacementEntryID;
export const CONVERSATION_COPY_SESSION_ID = "core/conversation.copy-session-id" satisfies WebUIPlacementEntryID;
export const CONVERSATION_DELETE = "core/conversation.delete" satisfies WebUIPlacementEntryID;
export const CONVERSATION_MOVE_DIRECTION = "core/conversation.move-direction" satisfies WebUIPlacementEntryID;
export const CONVERSATION_BACKGROUND_ACTIVITY = "core/conversation.background-activity" satisfies WebUIPlacementEntryID;
export const CONVERSATION_DIRECTION_HANDOFF = "core/conversation.direction-handoff" satisfies WebUIPlacementEntryID;
export const CONVERSATION_CHAT_WIDTH = "core/conversation.chat-width" satisfies WebUIPlacementEntryID;
export const chatWidthControl = onDemand(() => import("./ChatWidthToggle"));

export const conversationHeaderPlacementBinding = {
  region: CONVERSATION_HEADER_REGION,
  entries: {
    [CONVERSATION_TASKS]: { label: () => t("sidepanel.conversation_tasks"), icon: "todo" },
    [CONVERSATION_LOCATE_IN_SIDEBAR]: { label: () => t("chat-chatview.locate_in_sidebar"), icon: "locate" },
    [CONVERSATION_SESSION_OVERVIEW]: { label: () => t("chat-chatview.session_overview"), icon: "list" },
    [CONVERSATION_FILES]: { label: () => t("chat-chatview.files"), icon: "folder" },
    [CONVERSATION_NEW_CHAT]: { label: () => t("chat-chatview.new_chat"), icon: "compose" },
    [CONVERSATION_SHARE]: { label: () => t("chat-chatview.share"), icon: "share" },
    [CONVERSATION_FIND]: { label: () => t("chat-chatview.search_menu"), icon: "search" },
    [CONVERSATION_KNOWLEDGE]: { label: () => t("assistant-assistantchat.knowledge"), icon: "book" },
    [CONVERSATION_ASK_ON_SIDE]: { label: () => t("chat-chatview.ask_on_side"), icon: "sideSessions" },
    [CONVERSATION_RENAME]: { label: () => t("chat-chatview.rename"), icon: "pencil" },
    [CONVERSATION_AUTO_RENAME]: { label: () => t("chat-chatview.auto_rename"), icon: "sparkles" },
    [CONVERSATION_EXPORT]: { label: () => t("chat-chatview.export"), icon: "download" },
    [CONVERSATION_ARCHIVE]: { label: () => t("conversation-menu.archive"), icon: "archive" },
    [CONVERSATION_TERMINAL]: { label: () => t("lib-terminals.terminal"), icon: "terminal" },
    [CONVERSATION_COMPACT]: { label: () => t("assistant-assistantchat.compact"), icon: "layers" },
    [CONVERSATION_NEW_SEGMENT]: { label: () => t("assistant-assistantchat.segment_menu"), icon: "plus" },
    [CONVERSATION_CLEAR]: { label: () => t("assistant-assistantchat.clear"), icon: "retry" },
    [CONVERSATION_NEW_MAIN]: { label: () => t("assistant-assistantchat.new_main_ellipsis"), icon: "compose" },
    [CONVERSATION_PIN]: { label: () => t("chat-chatview.pin"), icon: "pin" },
    [CONVERSATION_MUTE]: { label: () => t("chat-chatview.mute"), icon: "bellOff" },
    [CONVERSATION_GIT]: { label: () => "Git", icon: "git" },
    [CONVERSATION_REVIEW_CHANGES]: { label: () => t("chat-chatview.review_changes"), icon: "pullRequest" },
    [CONVERSATION_COPY_SESSION_ID]: { label: () => t("chat-chatview.copy_session_id"), icon: "copy" },
    [CONVERSATION_DELETE]: { label: () => t("chat-chatview.delete_chat"), icon: "trash" },
    [CONVERSATION_MOVE_DIRECTION]: { label: () => t("agentmenus.move_to_direction"), icon: "folder" },
    [CONVERSATION_BACKGROUND_ACTIVITY]: { label: () => t("chat-chatview.background_activity"), icon: "list" },
    [CONVERSATION_DIRECTION_HANDOFF]: { label: () => t("assistant-assistantchat.direction_handoff_ellipsis"), icon: "compose" },
    [CONVERSATION_CHAT_WIDTH]: { label: () => chatWidthControl.now()?.chatWidthLabel() ?? t("common.loading"), icon: "columns" },
  },
} as const;

const { region, entries: placements } = conversationHeaderPlacementBinding;
export type PlacementID = keyof typeof placements;
export type ConversationHeaderVariant = "icon" | "icon-label";

const HEADER_VARIANT_IDS = new Set<PlacementID>([
  CONVERSATION_TASKS,
  CONVERSATION_LOCATE_IN_SIDEBAR,
  CONVERSATION_SESSION_OVERVIEW,
  CONVERSATION_FILES,
  CONVERSATION_NEW_CHAT,
  CONVERSATION_TERMINAL,
]);

export function normalizeConversationHeaderVariant(id: PlacementID, variant?: string): ConversationHeaderVariant {
  return variant === "icon-label" && HEADER_VARIANT_IDS.has(id) ? "icon-label" : "icon";
}

/** Shipped online order when no Hub layout is available or entries are not yet adopted in a frozen baseline. */
const BUNDLED_HEADER_ORDER: readonly PlacementID[] = [
  CONVERSATION_LOCATE_IN_SIDEBAR,
  CONVERSATION_SESSION_OVERVIEW,
  CONVERSATION_FILES,
  CONVERSATION_NEW_CHAT,
  CONVERSATION_TASKS,
  CONVERSATION_SHARE,
  CONVERSATION_FIND,
  CONVERSATION_KNOWLEDGE,
  CONVERSATION_ASK_ON_SIDE,
  CONVERSATION_RENAME,
  CONVERSATION_AUTO_RENAME,
  CONVERSATION_EXPORT,
  CONVERSATION_ARCHIVE,
  CONVERSATION_TERMINAL,
  CONVERSATION_COMPACT,
  CONVERSATION_NEW_SEGMENT,
  CONVERSATION_CLEAR,
  CONVERSATION_NEW_MAIN,
  CONVERSATION_PIN,
  CONVERSATION_MUTE,
  CONVERSATION_GIT,
  CONVERSATION_REVIEW_CHANGES,
  CONVERSATION_COPY_SESSION_ID,
  CONVERSATION_DELETE,
  CONVERSATION_MOVE_DIRECTION,
  CONVERSATION_BACKGROUND_ACTIVITY,
  CONVERSATION_DIRECTION_HANDOFF,
  CONVERSATION_CHAT_WIDTH,
];

export function isHeaderPlacementID(id: string): id is PlacementID {
  return Object.prototype.hasOwnProperty.call(placements, id);
}

/**
 * Shipped online placement fallback for entries absent from the accepted Hub layout (old Hub, disconnected, or
 * pre-Phase-3 frozen baseline). Preserves exact pre-migration toolbar and overflow behavior without upgrade surprise,
 * keeping Share in More by default unless explicitly pinned in Interface Layout.
 */
function bundledHeaderVisibility(id: PlacementID, formFactor: UIPlacementFormFactor): UIPlacementVisibility {
  switch (id) {
    case CONVERSATION_DIRECTION_HANDOFF:
    case CONVERSATION_CHAT_WIDTH:
    case CONVERSATION_AUTO_RENAME:
      return "hidden";
    case CONVERSATION_TASKS:
      return bundledConversationTasks(formFactor);
    case CONVERSATION_FILES:
      return formFactor === "compact" ? "more" : "pinned";
    case CONVERSATION_LOCATE_IN_SIDEBAR:
    case CONVERSATION_SESSION_OVERVIEW:
    case CONVERSATION_NEW_CHAT:
      return "pinned";
    case CONVERSATION_SHARE:
    case CONVERSATION_FIND:
    case CONVERSATION_KNOWLEDGE:
    case CONVERSATION_ASK_ON_SIDE:
    case CONVERSATION_RENAME:
    case CONVERSATION_EXPORT:
    case CONVERSATION_ARCHIVE:
    case CONVERSATION_TERMINAL:
    case CONVERSATION_COMPACT:
    case CONVERSATION_NEW_SEGMENT:
    case CONVERSATION_CLEAR:
    case CONVERSATION_NEW_MAIN:
    case CONVERSATION_PIN:
    case CONVERSATION_MUTE:
    case CONVERSATION_GIT:
    case CONVERSATION_REVIEW_CHANGES:
    case CONVERSATION_COPY_SESSION_ID:
    case CONVERSATION_DELETE:
    case CONVERSATION_MOVE_DIRECTION:
    case CONVERSATION_BACKGROUND_ACTIVITY:
      return "more";
  }
}

export interface ChatHeaderPlacement {
  id: PlacementID;
  checked: boolean;
  onSelect: (id: PlacementID) => void;
}

export interface ChatHeaderAction {
  key: PlacementID;
  /** Menu item key used inside ChatView's grouped Agent/Assistant menus (defaults to `key`). */
  menuKey?: string;
  label: string;
  /** Menu row label when distinct from the toolbar button's accessible label (e.g. Share vs Share…). */
  menuLabel?: string;
  /** Tooltip title for the toolbar button (`null` suppresses the native title attribute when a custom tooltip is rendered). */
  title?: string | null;
  icon: IconName;
  /** Menu row icon when distinct from the toolbar button icon (e.g. link icon in Share… menu row). */
  menuIcon?: IconName;
  /** Toggle pressed state (`aria-pressed`). Omit for one-shot actions so `aria-pressed` is not rendered. */
  pressed?: boolean;
  /** Visual active highlight without `aria-pressed` (e.g. Files panel or Sharing dialog open). */
  active?: boolean;
  /** Kept for backwards compatibility with MenuItem `checked` and existing preview callers. */
  checked?: boolean;
  disabled?: boolean;
  danger?: boolean;
  detail?: string;
  testId?: string;
  tooltip?: { text: string; testId?: string };
  attentionDot?: { title?: string; terminalWaits?: boolean };
  className?: string;
  overviewTrigger?: boolean;
  ariaDescription?: string;
  ariaControls?: string;
  badgeCount?: number;
  onIntent?: () => void;
  variant?: ConversationHeaderVariant;
  onSelect: () => void;
}

export interface ChatHeaderOfferedAction {
  id: PlacementID;
  menuKey?: string;
  label?: string;
  menuLabel?: string;
  title?: string | null;
  icon?: IconName;
  menuIcon?: IconName;
  pressed?: boolean;
  active?: boolean;
  checked?: boolean;
  disabled?: boolean;
  danger?: boolean;
  detail?: string;
  testId?: string;
  tooltip?: { text: string; testId?: string };
  attentionDot?: { title?: string; terminalWaits?: boolean };
  className?: string;
  overviewTrigger?: boolean;
  ariaDescription?: string;
  ariaControls?: string;
  badgeCount?: number;
  onIntent?: () => void;
  variant?: ConversationHeaderVariant;
  onSelect: () => void;
}

export interface ProjectedHeaderEntry {
  id: PlacementID;
  visibility: UIPlacementVisibility;
  variant?: ConversationHeaderVariant;
}

export interface ProjectedHeaderFormFactor {
  entries: ProjectedHeaderEntry[];
  limit?: number;
}

export type ProjectedConversationHeader = Record<UIPlacementFormFactor, ProjectedHeaderFormFactor>;

type ConversationTasksPlacements = Record<UIPlacementFormFactor, UIPlacementVisibility>;

export function projectHeaderBucket(bucket: UIPlacementBucket | undefined): ProjectedHeaderFormFactor {
  const entries: ProjectedHeaderEntry[] = [];
  for (const entry of bucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility || !isHeaderPlacementID(entry.id)) continue;
    const variant = normalizeConversationHeaderVariant(entry.id, entry.variant);
    entries.push(variant === "icon-label" ? { id: entry.id, visibility: entry.visibility, variant } : { id: entry.id, visibility: entry.visibility });
  }
  return { entries, limit: bucket?.limit };
}

function fixedHeader(sheet: readonly UIPlacementBucket[]) {
  return {
    controls: fixedChatKeys(sheet, headerActionsPlacementBinding),
    menu: fixedChatKeys(sheet, headerOverflowPlacementBinding),
  };
}

export const bundledFixedHeader = fixedHeader([]);

export function projectConversationHeaderPlacements(
  layout: UIPlacementLayout,
  recommendation: UIPlacementRecommendation,
  effective?: readonly UIPlacementBucket[],
) {
  const forFormFactor = (formFactor: UIPlacementFormFactor) => {
    const scope = webUIPlacementScope(formFactor);
    const sheet = effective
      ? effective.filter((item) => item.scope === scope)
      : projectUIPlacements(layout, recommendation, scope);
    return { ...projectHeaderBucket(sheet.find((item) => item.region_id === region)), fixed: fixedHeader(sheet) };
  };
  return { compact: forFormFactor("compact"), regular: forFormFactor("regular") };
}

export function projectConversationTasks(
  layout: UIPlacementLayout,
  recommendation: UIPlacementRecommendation,
): ConversationTasksPlacements {
  const projected = projectConversationHeaderPlacements(layout, recommendation);
  const visibilityOf = (formFactor: UIPlacementFormFactor): UIPlacementVisibility => {
    const bucket = projected[formFactor];
    const tasks = bucket.entries.find((entry) => entry.id === CONVERSATION_TASKS);
    if (tasks?.visibility === "pinned" && bucket.limit === 0) return "more";
    return tasks?.visibility ?? "hidden";
  };
  return { compact: visibilityOf("compact"), regular: visibilityOf("regular") };
}

function toHeaderAction({ id, variant: _variant, ...action }: ChatHeaderOfferedAction): ChatHeaderAction {
  const meta = placements[id];
  return {
    ...action,
    key: id,
    label: action.label ?? meta.label(),
    icon: action.icon ?? meta.icon,
  };
}

export function resolveConversationHeaderPlacements(
  logicalWidth: number,
  offered: readonly ChatHeaderOfferedAction[],
  projected?: ProjectedConversationHeader,
): {
  compact: boolean;
  toolbar: ChatHeaderAction[];
  overflow: ChatHeaderAction[];
  /** Placement IDs resolved to overflow (either explicit `more`, spilled past `limit`, or bundled fallback). */
  overflowIds: ReadonlySet<PlacementID>;
  /** Placement IDs explicitly projected or bundled as hidden (omitted from both toolbar and More). */
  hiddenIds: ReadonlySet<PlacementID>;
} {
  // Keep the original 640 px breakpoint on the header's layout box.
  const compact = logicalWidth > 0 && logicalWidth < 640;
  const formFactor: UIPlacementFormFactor = compact ? "compact" : "regular";
  const offeredById = new Map<PlacementID, ChatHeaderAction>();
  for (const item of offered) {
    if (!isHeaderPlacementID(item.id)) continue;
    if (compact && item.id === CONVERSATION_CHAT_WIDTH) continue;
    offeredById.set(item.id, toHeaderAction(item));
  }

  const bucket = projected?.[formFactor];
  const projectedEntries = bucket?.entries ?? [];
  const projectedIds = new Set<PlacementID>(projectedEntries.map((entry) => entry.id));

  const projectedPinned: ChatHeaderAction[] = [];
  const projectedMore: ChatHeaderAction[] = [];
  const hiddenIds = new Set<PlacementID>();

  for (const entry of projectedEntries) {
    const action = offeredById.get(entry.id);
    if (!action) continue;
    if (entry.visibility === "hidden") {
      hiddenIds.add(entry.id);
    } else if (entry.visibility === "pinned") {
      projectedPinned.push(entry.variant === "icon-label" ? { ...action, variant: "icon-label" } : action);
    } else {
      projectedMore.push(action);
    }
  }

  const limit = bucket?.limit;
  const toolbarLimit = limit !== undefined ? Math.max(0, limit) : undefined;
  const toolbar: ChatHeaderAction[] = toolbarLimit !== undefined
    ? projectedPinned.slice(0, toolbarLimit)
    : [...projectedPinned];
  const spilled = toolbarLimit !== undefined
    ? projectedPinned.slice(toolbarLimit).map(({ variant: _v, ...rest }) => rest)
    : [];
  const overflow: ChatHeaderAction[] = [...spilled, ...projectedMore];

  // Unadopted entries (no Hub layout, old Hub, or frozen pre-Phase-3 baseline) retain their shipped online defaults.
  const bundledToolbar: ChatHeaderAction[] = [];
  const bundledOverflow: ChatHeaderAction[] = [];
  for (const id of BUNDLED_HEADER_ORDER) {
    if (projectedIds.has(id)) continue;
    const action = offeredById.get(id);
    if (!action) continue;
    const fallback = bundledHeaderVisibility(id, formFactor);
    if (fallback === "hidden") {
      hiddenIds.add(id);
    } else if (fallback === "pinned") {
      bundledToolbar.push(action);
    } else {
      bundledOverflow.push(action);
    }
  }

  // Keep bundled defaults in their shipped relative order while preserving projected order for adopted entries.
  const finalToolbar = [...bundledToolbar, ...toolbar];
  const finalOverflow = [...overflow, ...bundledOverflow];
  const overflowIds = new Set<PlacementID>(finalOverflow.map((action) => action.key));

  return { compact, toolbar: finalToolbar, overflow: finalOverflow, overflowIds, hiddenIds };
}

/** Single-entry helper for legacy Tasks callers. */
export function resolveChatHeaderPlacement(
  logicalWidth: number,
  placement?: ChatHeaderPlacement,
  projected?: ConversationTasksPlacements,
): {
  compact: boolean;
  toolbar?: ChatHeaderAction;
  overflow: ChatHeaderAction[];
} {
  // Keep the original 640 px breakpoint on the header's layout box.
  const compact = logicalWidth > 0 && logicalWidth < 640;
  const formFactor = compact ? "compact" : "regular";
  const visibility = projected?.[formFactor] ?? bundledConversationTasks(formFactor);
  if (!placement || visibility === "hidden") return { compact, overflow: [] };
  const { id, checked, onSelect } = placement;
  const { label, icon } = placements[id];
  const action: ChatHeaderAction = { key: id, label: label(), icon, pressed: checked, checked, onSelect: () => onSelect(id) };
  return visibility === "more" ? { compact, overflow: [action] } : { compact, toolbar: action, overflow: [] };
}
