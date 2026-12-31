import type { MessageActionID } from "../shell/chat/message-action-model";
import type { ShellHost } from "../../core/ui-contracts";
import { t } from "../../i18n";
import { onDemand } from "../../lib/on-demand";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { bundledConversationTasks } from "../../lib/ui-placements-legacy-compat";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { releasedConversationHeaderSpec } from "../ui-placements-released";
import {
  asReleasedBy,
  findResolvedRegion,
  resolveRegionPlacements,
  type ResolvedUIPlacementRegion,
} from "../../lib/ui-placements-resolve";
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
export const CONVERSATION_GROUP = "core/conversation.group" satisfies WebUIPlacementEntryID;
export const CONVERSATION_MUTE = "core/conversation.mute" satisfies WebUIPlacementEntryID;
export const CONVERSATION_GIT = "core/conversation.git" satisfies WebUIPlacementEntryID;
export const CONVERSATION_REVIEW_CHANGES = "core/conversation.review-changes" satisfies WebUIPlacementEntryID;
export const CONVERSATION_COPY_SESSION_ID = "core/conversation.copy-session-id" satisfies WebUIPlacementEntryID;
export const CONVERSATION_DELETE = "core/conversation.delete" satisfies WebUIPlacementEntryID;
export const CONVERSATION_MOVE_DIRECTION = "core/conversation.move-direction" satisfies WebUIPlacementEntryID;
export const CONVERSATION_BACKGROUND_ACTIVITY = "core/conversation.background-activity" satisfies WebUIPlacementEntryID;
export const CONVERSATION_DIRECTION_HANDOFF = "core/conversation.direction-handoff" satisfies WebUIPlacementEntryID;
export const CONVERSATION_REWIND_LIST = "core/conversation.rewind-list" satisfies WebUIPlacementEntryID;
export const CONVERSATION_CHAT_WIDTH = "core/conversation.chat-width" satisfies WebUIPlacementEntryID;
export const CONVERSATION_BOT_CHATS = "core/conversation.bot-chats" satisfies WebUIPlacementEntryID;
export const CONVERSATION_EXTENSION_PANELS = "core/conversation.extension-panels" satisfies WebUIPlacementEntryID;
export const chatWidthControl = onDemand(() => import("./ChatWidthToggle"));

export const conversationHeaderPlacementBinding = {
  region: CONVERSATION_HEADER_REGION,
  entries: {
    [CONVERSATION_TASKS]: [() => t("sidepanel.conversation_tasks"), "todo"],
    [CONVERSATION_LOCATE_IN_SIDEBAR]: [() => t("chat-chatview.locate_in_sidebar"), "locate"],
    [CONVERSATION_SESSION_OVERVIEW]: [() => t("chat-chatview.session_overview"), "list"],
    [CONVERSATION_FILES]: [() => t("chat-chatview.files"), "folder"],
    [CONVERSATION_NEW_CHAT]: [() => t("chat-chatview.new_chat"), "compose"],
    [CONVERSATION_SHARE]: [() => t("chat-chatview.share"), "share"],
    [CONVERSATION_FIND]: [() => t("chat-chatview.search_menu"), "search"],
    [CONVERSATION_KNOWLEDGE]: [() => t("assistant-assistantchat.knowledge"), "book"],
    [CONVERSATION_ASK_ON_SIDE]: [() => t("chat-chatview.ask_on_side"), "sideSessions"],
    [CONVERSATION_RENAME]: [() => t("chat-chatview.rename"), "pencil"],
    [CONVERSATION_AUTO_RENAME]: [() => t("chat-chatview.auto_rename"), "sparkles"],
    [CONVERSATION_EXPORT]: [() => t("chat-chatview.export"), "download"],
    [CONVERSATION_ARCHIVE]: [() => t("conversation-menu.archive"), "archive"],
    [CONVERSATION_TERMINAL]: [() => t("lib-terminals.terminal"), "terminal"],
    [CONVERSATION_COMPACT]: [() => t("assistant-assistantchat.compact"), "layers"],
    [CONVERSATION_NEW_SEGMENT]: [() => t("assistant-assistantchat.segment_menu"), "plus"],
    [CONVERSATION_CLEAR]: [() => t("assistant-assistantchat.clear"), "retry"],
    [CONVERSATION_NEW_MAIN]: [() => t("assistant-assistantchat.new_main_ellipsis"), "repeat"],
    [CONVERSATION_PIN]: [() => t("chat-chatview.pin"), "pin"],
    [CONVERSATION_GROUP]: [() => t("chat-chatview.tag_group"), "tag"],
    [CONVERSATION_MUTE]: [() => t("chat-chatview.mute"), "bellOff"],
    [CONVERSATION_GIT]: [() => "Git", "git"],
    [CONVERSATION_REVIEW_CHANGES]: [() => t("chat-chatview.review_changes"), "pullRequest"],
    [CONVERSATION_COPY_SESSION_ID]: [() => t("chat-chatview.copy_session_id"), "copy"],
    [CONVERSATION_DELETE]: [() => t("chat-chatview.delete_chat"), "trash"],
    [CONVERSATION_MOVE_DIRECTION]: [() => t("agentmenus.move_to_direction"), "folder"],
    [CONVERSATION_BACKGROUND_ACTIVITY]: [() => t("chat-chatview.background_activity"), "list"],
    [CONVERSATION_DIRECTION_HANDOFF]: [() => t("assistant-assistantchat.direction_handoff_ellipsis"), "arrowLeftRight"],
    [CONVERSATION_REWIND_LIST]: [() => t("chat-rewind-list.menu"), "undo"],
    [CONVERSATION_EXTENSION_PANELS]: [() => t("chat-chatview.extension_panels"), "extension"],
    [CONVERSATION_CHAT_WIDTH]: [() => chatWidthControl.now()?.chatWidthLabel() ?? t("common.loading"), "columns"],
    [CONVERSATION_BOT_CHATS]: [() => t("bot-chats.action"), "chat"],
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
const BUNDLED_HEADER_ORDER: readonly PlacementID[] = (() => {
  const keys = Object.keys(placements) as PlacementID[];
  return [...keys.slice(1, 5), keys[0]!, ...keys.slice(5)];
})();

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
    case CONVERSATION_REWIND_LIST:
    case CONVERSATION_DIRECTION_HANDOFF:
    case CONVERSATION_CHAT_WIDTH:
    case CONVERSATION_BOT_CHATS:
    case CONVERSATION_EXTENSION_PANELS:
    case CONVERSATION_GROUP:
    case CONVERSATION_AUTO_RENAME:
      return "hidden";
    case CONVERSATION_TASKS:
      return bundledConversationTasks(formFactor);
    case CONVERSATION_FILES:
    case CONVERSATION_LOCATE_IN_SIDEBAR:
      return formFactor === "compact" ? "more" : "pinned";
    case CONVERSATION_SESSION_OVERVIEW:
      return "pinned";
    // A wide window has another way to each of these: the sidebar, the composer's branch and the session details.
    case CONVERSATION_NEW_CHAT:
    case CONVERSATION_GIT:
    case CONVERSATION_COPY_SESSION_ID:
      return formFactor === "compact" ? "more" : "hidden";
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
    case CONVERSATION_REVIEW_CHANGES:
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

interface HeaderMenuTrigger {
  children?: import("../../ui/menu-model").MenuItem["children"];
  buttonRef?: React.Ref<HTMLButtonElement>;
}

export interface ChatHeaderAction extends HeaderMenuTrigger {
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
  confirm?: string;
  confirmDetail?: string;
  inline?: boolean;
  testId?: string;
  tooltip?: { text: string; testId?: string };
  attentionDot?: { title?: string; terminalWaits?: boolean };
  className?: string;
  overviewTrigger?: boolean;
  /** Offered only at times: outside the toolbar's limit, so it never pushes a pinned button into More. */
  transient?: boolean;
  ariaDescription?: string;
  ariaControls?: string;
  badgeCount?: number;
  onIntent?: () => void;
  variant?: ConversationHeaderVariant;
  onSelect: () => void;
}

export interface ChatHeaderOfferedAction extends HeaderMenuTrigger {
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
  confirm?: string;
  confirmDetail?: string;
  inline?: boolean;
  testId?: string;
  tooltip?: { text: string; testId?: string };
  attentionDot?: { title?: string; terminalWaits?: boolean };
  className?: string;
  overviewTrigger?: boolean;
  /** Offered only at times: outside the toolbar's limit, so it never pushes a pinned button into More. */
  transient?: boolean;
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
  resolved?: ResolvedUIPlacementRegion;
  /** What an older hub releases, when `entries` are not its final answer. */
  released?: ResolvedUIPlacementRegion;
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

function projectResolvedHeaderRegion(resolved: ResolvedUIPlacementRegion): ProjectedHeaderFormFactor {
  const entries: ProjectedHeaderEntry[] = [];
  for (const entry of resolved.entries ?? []) {
    if (entry.source === "released" || !isHeaderPlacementID(entry.id)) continue;
    const variant = normalizeConversationHeaderVariant(entry.id, entry.variant);
    entries.push(variant === "icon-label" ? { id: entry.id, visibility: entry.visibility, variant } : { id: entry.id, visibility: entry.visibility });
  }
  return { entries, limit: resolved.limit, resolved };
}

function fixedHeader(
  sheet: readonly UIPlacementBucket[],
  resolved?: readonly ResolvedUIPlacementRegion[],
  formFactor: UIPlacementFormFactor = "regular",
) {
  return {
    controls: fixedChatKeys(sheet, headerActionsPlacementBinding, resolved, formFactor),
    menu: fixedChatKeys(sheet, headerOverflowPlacementBinding, resolved, formFactor),
  };
}

export const bundledFixedHeader = fixedHeader([]);

export function projectConversationHeaderPlacements(
  layout: UIPlacementLayout,
  recommendation: UIPlacementRecommendation,
  effective?: readonly UIPlacementBucket[],
  resolved?: readonly ResolvedUIPlacementRegion[],
) {
  const forFormFactor = (formFactor: UIPlacementFormFactor) => {
    const scope = webUIPlacementScope(formFactor);
    const resolvedRegion = findResolvedRegion(resolved, scope, region);
    const sheet = effective
      ? effective.filter((item) => item.scope === scope)
      : projectUIPlacements(layout, recommendation, scope);
    const header = resolvedRegion
      ? projectResolvedHeaderRegion(resolvedRegion)
      : projectHeaderBucket(sheet.find((item) => item.region_id === region));
    return { ...header, fixed: fixedHeader(sheet, resolved, formFactor) };
  };
  return { compact: forFormFactor("compact"), regular: forFormFactor("regular") };
}

export function projectConversationTasks(
  layout: UIPlacementLayout,
  recommendation: UIPlacementRecommendation,
  effective?: readonly UIPlacementBucket[],
  resolved?: readonly ResolvedUIPlacementRegion[],
): ConversationTasksPlacements {
  const snapshot: PublicPlacements = {
    layout,
    recommendation,
    ...(effective ? { effective: [...effective] } : {}),
  };
  const visibilityOf = (formFactor: UIPlacementFormFactor): UIPlacementVisibility => {
    const scope = webUIPlacementScope(formFactor);
    const applied = resolveRegionPlacements(
      snapshot,
      formFactor,
      releasedConversationHeaderSpec(BUNDLED_HEADER_ORDER, bundledHeaderVisibility, formFactor),
      {
        resolvedRegion: findResolvedRegion(resolved, scope, region),
        isAvailable: (id) => id === CONVERSATION_TASKS,
      },
    );
    return applied.visibility[CONVERSATION_TASKS];
  };
  return { compact: visibilityOf("compact"), regular: visibilityOf("regular") };
}

function toHeaderAction({ id, variant: _variant, ...action }: ChatHeaderOfferedAction): ChatHeaderAction {
  const [label, icon] = placements[id];
  return {
    ...action,
    key: id,
    label: action.label ?? label(),
    icon: action.icon ?? icon,
  };
}

export function resolveConversationHeaderPlacements(
  logicalWidth: number,
  offered: readonly ChatHeaderOfferedAction[],
  projected?: ProjectedConversationHeader,
  viewportFormFactor?: UIPlacementFormFactor,
): {
  compact: boolean;
  toolbar: ChatHeaderAction[];
  overflow: ChatHeaderAction[];
  /** Placement IDs resolved to overflow (either explicit `more`, spilled past `limit`, or bundled fallback). */
  overflowIds: ReadonlySet<PlacementID>;
  /** Placement IDs explicitly projected or bundled as hidden (omitted from both toolbar and More). */
  hiddenIds: ReadonlySet<PlacementID>;
} {
  // Window form factor chooses which placement settings apply; a <640 px header only folds exposed actions into More.
  const narrowHeader = logicalWidth > 0 && logicalWidth < 640;
  const formFactor: UIPlacementFormFactor = viewportFormFactor ?? (narrowHeader ? "compact" : "regular");
  const compact = formFactor === "compact" || narrowHeader;
  const offeredById = new Map<PlacementID, ChatHeaderAction>();
  for (const item of offered) {
    if (!isHeaderPlacementID(item.id)) continue;
    if (compact && item.id === CONVERSATION_CHAT_WIDTH) continue;
    offeredById.set(item.id, toHeaderAction(item));
  }
  const resolveFor = (targetFormFactor: UIPlacementFormFactor, available: ReadonlyMap<PlacementID, ChatHeaderAction>) => {
    const bucket = projected?.[targetFormFactor];
    const resolve = (limit?: number) => resolveRegionPlacements(
      undefined,
      targetFormFactor,
      asReleasedBy(releasedConversationHeaderSpec(BUNDLED_HEADER_ORDER, bundledHeaderVisibility, targetFormFactor), bucket?.released),
      {
        resolvedRegion: bucket?.resolved && limit !== undefined ? { ...bucket.resolved, limit } : bucket?.resolved,
        bucket: bucket ? { region_id: region, entries: bucket.entries, limit: limit ?? bucket.limit } : undefined,
        entriesPreFiltered: true,
        isAvailable: (id) => available.has(id),
      },
    );
    let applied = resolve();
    const transient = [...available].filter(([id, action]) => action.transient && applied.byId.get(id)?.visibility === "pinned").length;
    if (transient && applied.limit) applied = resolve(applied.limit + transient);
    return applied;
  };

  const applied = resolveFor(formFactor, offeredById);
  let pinnedIds = applied.pinned;
  let moreIds = applied.more;
  if (formFactor === "regular" && narrowHeader) {
    const pinnedAvailable = new Map(applied.pinned.map((id) => [id, offeredById.get(id)!]));
    const compactPinned = new Set(resolveFor("compact", pinnedAvailable).pinned);
    const kept: PlacementID[] = [];
    const folded: PlacementID[] = [];
    for (const id of applied.pinned) {
      if (compactPinned.has(id)) kept.push(id);
      else folded.push(id);
    }
    pinnedIds = kept;
    moreIds = [...folded, ...applied.more];
  }

  const toolbar: ChatHeaderAction[] = pinnedIds.map((id) => {
    const action = offeredById.get(id)!;
    const variant = normalizeConversationHeaderVariant(id, applied.byId.get(id)?.variant);
    return variant === "icon-label" ? { ...action, variant: "icon-label" } : action;
  });
  const overflow: ChatHeaderAction[] = moreIds.map((id) => offeredById.get(id)!);
  const overflowIds = new Set<PlacementID>(moreIds);
  const hiddenIds = new Set<PlacementID>(applied.hidden);

  return { compact, toolbar, overflow, overflowIds, hiddenIds };
}

/** Resolve a single registered action for hosts that only need one header command. */
export function resolveChatHeaderPlacement(
  logicalWidth: number,
  placement?: ChatHeaderPlacement | { id: typeof CONVERSATION_NEW_SEGMENT; open: () => void; disabled: boolean },
  projected?: ConversationTasksPlacements,
): {
  compact: boolean;
  toolbar?: ChatHeaderAction;
  overflow: ChatHeaderAction[];
} {
  // Keep the original 640 px breakpoint on the header's layout box.
  const compact = logicalWidth > 0 && logicalWidth < 640;
  const formFactor = compact ? "compact" : "regular";
  const visibility = projected?.[formFactor] ?? (placement?.id === CONVERSATION_NEW_SEGMENT
    ? bundledHeaderVisibility(placement.id, formFactor) : bundledConversationTasks(formFactor));
  if (!placement || visibility === "hidden") return { compact, overflow: [] };
  const { id } = placement;
  const checked = "checked" in placement ? placement.checked : undefined;
  const onSelect = "open" in placement ? placement.open : placement.onSelect;
  const [label, icon] = placements[id];
  const action: ChatHeaderAction = { key: id, label: label(), icon, pressed: checked, checked, onSelect: () => onSelect(id) };
  if ("disabled" in placement) action.disabled = placement.disabled;
  return visibility === "more" ? { compact, overflow: [action] } : { compact, toolbar: action, overflow: [] };
}
