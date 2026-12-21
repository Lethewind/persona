// Official Web Interface Layout workbench catalog (#28869 Phase 2-a2).
// Every editable region and entry ID is typed against WEB_UI_PLACEMENT_REGISTRY so the workbench
// stays reconciled with the Web composition root and never invents unregistered IDs or pseudo switches.
import type { SectionId } from "../../lib/overview-cards";
import type { SettingsV2Route } from "../../lib/settings/compat-routes";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import {
  WEB_UI_PLACEMENT_REGISTRY,
  type WebUIPlacementEntryID,
  type WebUIPlacementRegion,
  type WebUIPlacementRegionID,
} from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import type { IconName } from "../../ui/icons";

export type WorkbenchDomainId = "navigation" | "chat" | "workspace" | "agents";
export type WorkbenchScene =
  | "chat"
  | "files"
  | "terminal"
  | "inbox"
  | "overview"
  | "tasks"
  | "agents"
  | "messages"
  | "schedules"
  | "devices"
  | "spaces"
  | "web_preview";
export type WorkbenchPlatform = "web" | "ios" | "android" | "harmony" | "macos";
export type WorkbenchContainerKind = "grouped_nav" | "overview_cards" | "ordered_with_more" | "ordered_pinned" | "content_surface";

export interface WorkbenchManagementLink {
  labelKey: string;
  targetNameKey?: string;
  route: SettingsV2Route;
  assistantScoped?: boolean;
}

export interface WorkbenchVariantDef {
  id: string;
  titleKey: string;
  descKey: string;
  thumb: "standard" | "compact" | "rail" | "pill" | "enhanced";
}

export interface WorkbenchLimitConfig {
  labelKey: string;
  options: readonly number[];
  defaultLimit: number;
}

export interface WorkbenchItemDef {
  /** Canonical WebUIPlacementEntryID for registered items, or a host-protected visual marker ID. */
  id: WebUIPlacementEntryID | `protected/${string}`;
  /** True only for host-protected paths that stay locked under host policy and are never written in PATCHes. */
  hostProtected?: boolean;
  /** True for registered placement entries whose visibility stays locked to `pinned` (non-hideable) while remaining reorderable. */
  visibilityLocked?: boolean;
  protectedReasonKey?: string;
  titleKey: string;
  descKey: string;
  icon: IconName;
  defaultVisibility: UIPlacementVisibility;
  /** Shipped position before first adoption, independent of the recommended default. */
  releasedVisibility?: "pinned" | "more";
  compactVisibility?: UIPlacementVisibility;
  menuOnly?: boolean;
  formFactors?: readonly UIPlacementFormFactor[];
  management?: WorkbenchManagementLink;
}

export interface WorkbenchRegionDef {
  id: WebUIPlacementRegionID;
  domain: WorkbenchDomainId;
  scene: WorkbenchScene;
  containerKind: WorkbenchContainerKind;
  owner: "navigation" | "ui_placements";
  titleKey: string;
  descKey: string;
  icon: IconName;
  clients: readonly WorkbenchPlatform[];
  hostProtectedSurface?: boolean;
  variants: readonly WorkbenchVariantDef[];
  limitConfig?: WorkbenchLimitConfig;
  items: readonly WorkbenchItemDef[];
}

export interface WorkbenchDomainDef {
  id: WorkbenchDomainId;
  titleKey: string;
}

export const WORKBENCH_DOMAINS: readonly WorkbenchDomainDef[] = [
  { id: "navigation", titleKey: "settings-ui-layout.group_nav" },
  { id: "chat", titleKey: "settings-ui-layout.group_chat" },
  { id: "workspace", titleKey: "settings-ui-layout.group_files" },
  { id: "agents", titleKey: "settings-ui-layout.group_agents" },
];

type RegistryEntryMeta = {
  id: WebUIPlacementEntryID;
  management?: { labelKey: string; route: SettingsV2Route; owner?: "source_manager" };
};

const REGISTRY_REGIONS: readonly WebUIPlacementRegion[] = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
const REGISTRY_MANAGEMENT = new Map<WebUIPlacementEntryID, WorkbenchManagementLink>();

for (const region of REGISTRY_REGIONS) {
  if (!("entries" in region)) continue;
  for (const raw of region.entries) {
    if (typeof raw === "string") continue;
    const entry = raw as RegistryEntryMeta;
    if (!entry.management) continue;
    REGISTRY_MANAGEMENT.set(entry.id, {
      labelKey: entry.management.labelKey,
      route: entry.management.route,
      assistantScoped: entry.management.owner === "source_manager",
    });
  }
}

function registryLink(
  id: WebUIPlacementEntryID,
  overrides?: { labelKey?: string; targetNameKey?: string },
): WorkbenchManagementLink | undefined {
  const found = REGISTRY_MANAGEMENT.get(id);
  if (!found) return undefined;
  return {
    ...found,
    ...(overrides?.labelKey ? { labelKey: overrides.labelKey } : {}),
    ...(overrides?.targetNameKey ? { targetNameKey: overrides.targetNameKey } : {}),
  };
}

/** Named management destinations for real sidebar navigation pages (no pseudo module switches). */
export const SIDEBAR_PAGE_MANAGEMENT: Readonly<Record<string, WorkbenchManagementLink>> = {
  inbox: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } },
  messages: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } },
  todos: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
  tasks: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
  routines: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
  kb: {
    ...(registryLink("core/navigation.knowledge", {
      labelKey: "settings-ui-layout.link_knowledge",
      targetNameKey: "settings-ui-layout.item_nav_kb",
    }) ?? {
      labelKey: "settings-ui-layout.link_knowledge",
      route: { category: "knowledge" },
      assistantScoped: true,
    }),
  },
  machines: { labelKey: "settings-ui-layout.link_devices", route: { category: "devices" } },
  "personal-todos": {
    ...(registryLink("module/personal-todos/page", {
      labelKey: "settings-ui-layout.link_personal_todos",
      targetNameKey: "settings-ui-layout.item_nav_personal_todos",
    }) ?? {
      labelKey: "settings-ui-layout.link_personal_todos",
      targetNameKey: "settings-ui-layout.item_nav_personal_todos",
      route: { category: "integrations", integrationSub: "builtin_module:personal-todos" },
      assistantScoped: true,
    }),
  },
};

/** Bi-directional mapping between built-in Overview SectionIds (`overview-cards.ts`) and registered placement IDs. */
export const OVERVIEW_PLACEMENT_ID_BY_SECTION: Readonly<Record<SectionId, WebUIPlacementEntryID>> = {
  computers: "core/overview.computers",
  tokens: "core/overview.tokens",
  knowledge: "core/overview.knowledge",
  persona: "core/overview.persona",
};

export const OVERVIEW_SECTION_BY_PLACEMENT_ID: Readonly<Record<string, SectionId>> = {
  "core/overview.computers": "computers",
  "core/overview.tokens": "tokens",
  "core/overview.knowledge": "knowledge",
  "core/overview.persona": "persona",
};

export const WORKBENCH_REGIONS: readonly WorkbenchRegionDef[] = [
  // ── Navigation & Shell ─────────────────────────────────
  {
    id: "core/navigation.sidebar-header",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_header",
    descKey: "settings-ui-layout.slot_sidebar_header_desc",
    icon: "sidebar",
    clients: ["web", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_sidebar_default", descKey: "settings-ui-layout.variant_sidebar_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_sidebar_compact", descKey: "settings-ui-layout.variant_sidebar_compact_desc", thumb: "compact" },
      { id: "rail", titleKey: "settings-ui-layout.variant_sidebar_rail", descKey: "settings-ui-layout.variant_sidebar_rail_desc", thumb: "rail" },
    ],
    items: [
      {
        id: "core/navigation.switch-assistant",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_switcher_reason",
        titleKey: "settings-ui-layout.item_sidebar_switcher",
        descKey: "settings-ui-layout.item_sidebar_switcher_desc",
        icon: "spark",
        defaultVisibility: "pinned",
        management: registryLink("core/navigation.manage-assistants", { labelKey: "settings-ui-layout.link_assistants" }),
      },
      {
        id: "core/navigation.search-chats",
        titleKey: "settings-ui-layout.item_sidebar_search",
        descKey: "settings-ui-layout.item_sidebar_search_desc",
        icon: "search",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.open-split",
        titleKey: "settings-ui-layout.item_sidebar_split",
        descKey: "settings-ui-layout.item_sidebar_split_desc",
        icon: "window",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.theme",
        titleKey: "settings-ui-layout.item_sidebar_theme",
        descKey: "settings-ui-layout.item_sidebar_theme_desc",
        icon: "sun",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_appearance", route: { category: "appearance" } },
      },
      {
        id: "core/navigation.fullscreen",
        titleKey: "settings-ui-layout.item_sidebar_fullscreen",
        descKey: "settings-ui-layout.item_sidebar_fullscreen_desc",
        icon: "expand",
        defaultVisibility: "hidden",
      },
      {
        id: "protected/sidebar.collapse",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_collapse_reason",
        titleKey: "settings-ui-layout.item_sidebar_collapse",
        descKey: "settings-ui-layout.item_sidebar_collapse_desc",
        icon: "sidebar",
        defaultVisibility: "pinned",
        formFactors: ["regular"],
      },
    ],
  },
  {
    id: "core/navigation.sidebar-pages",
    domain: "navigation",
    scene: "chat",
    containerKind: "grouped_nav",
    owner: "navigation",
    titleKey: "settings-ui-layout.slot_sidebar_nav",
    descKey: "settings-ui-layout.slot_sidebar_nav_desc",
    icon: "grid",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_nav_default", descKey: "settings-ui-layout.variant_nav_default_desc", thumb: "standard" },
    ],
    items: [],
  },
  {
    id: "core/navigation.sidebar-conversations",
    domain: "navigation",
    scene: "chat",
    containerKind: "content_surface",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_conversations",
    descKey: "settings-ui-layout.slot_sidebar_conversations_desc",
    icon: "chat",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_conv_default", descKey: "settings-ui-layout.variant_conv_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_conv_compact", descKey: "settings-ui-layout.variant_conv_compact_desc", thumb: "compact" },
    ],
    limitConfig: {
      labelKey: "settings-ui-layout.limit_recent_chats",
      options: [3, 5, 8, 12, 0],
      defaultLimit: 5,
    },
    items: [
      {
        id: "protected/sidebar.main-chat",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_main_chat_reason",
        titleKey: "settings-ui-layout.item_sidebar_main_chat",
        descKey: "settings-ui-layout.item_sidebar_main_chat_desc",
        icon: "home",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_general", route: { category: "general" } },
      },
      {
        id: "core/navigation.conversation-display",
        titleKey: "settings-ui-layout.item_sidebar_row_display",
        descKey: "settings-ui-layout.item_sidebar_row_display_desc",
        icon: "sliders",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-create",
        titleKey: "settings-ui-layout.item_sidebar_new_chat",
        descKey: "settings-ui-layout.item_sidebar_new_chat_desc",
        icon: "compose",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-status-counts",
        titleKey: "settings-ui-layout.item_sidebar_conv_status_counts",
        descKey: "settings-ui-layout.item_sidebar_conv_status_counts_desc",
        icon: "flag",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-hover-card",
        titleKey: "settings-ui-layout.item_sidebar_conv_hover_card",
        descKey: "settings-ui-layout.item_sidebar_conv_hover_card_desc",
        icon: "read",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-view-all",
        titleKey: "settings-ui-layout.item_sidebar_conv_view_all",
        descKey: "settings-ui-layout.item_sidebar_conv_view_all_desc",
        icon: "list",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-pinned-section",
        titleKey: "settings-ui-layout.item_sidebar_conv_pinned_section",
        descKey: "settings-ui-layout.item_sidebar_conv_pinned_section_desc",
        icon: "pin",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-tag-groups",
        titleKey: "settings-ui-layout.item_sidebar_conv_tag_groups",
        descKey: "settings-ui-layout.item_sidebar_conv_tag_groups_desc",
        icon: "tag",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-waiting-section",
        titleKey: "settings-ui-layout.item_sidebar_conv_waiting_section",
        descKey: "settings-ui-layout.item_sidebar_conv_waiting_section_desc",
        icon: "clock",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-recent-section",
        titleKey: "settings-ui-layout.item_sidebar_conv_recent_section",
        descKey: "settings-ui-layout.item_sidebar_conv_recent_section_desc",
        icon: "chat",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-direction-todos",
        titleKey: "settings-ui-layout.item_sidebar_conv_direction_todos",
        descKey: "settings-ui-layout.item_sidebar_conv_direction_todos_desc",
        icon: "todo",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-direction-details",
        titleKey: "settings-ui-layout.item_sidebar_conv_direction_details",
        descKey: "settings-ui-layout.item_sidebar_conv_direction_details_desc",
        icon: "arrowUpRight",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-row-todo-tag",
        titleKey: "settings-ui-layout.item_sidebar_conv_row_todo_tag",
        descKey: "settings-ui-layout.item_sidebar_conv_row_todo_tag_desc",
        icon: "todo",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-row-machine",
        titleKey: "settings-ui-layout.item_sidebar_conv_row_machine",
        descKey: "settings-ui-layout.item_sidebar_conv_row_machine_desc",
        icon: "machine",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-row-origin",
        titleKey: "settings-ui-layout.item_sidebar_conv_row_origin",
        descKey: "settings-ui-layout.item_sidebar_conv_row_origin_desc",
        icon: "fork",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-row-timestamp",
        titleKey: "settings-ui-layout.item_sidebar_conv_row_timestamp",
        descKey: "settings-ui-layout.item_sidebar_conv_row_timestamp_desc",
        icon: "clock",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-row-secondary-hints",
        titleKey: "settings-ui-layout.item_sidebar_conv_row_secondary_hints",
        descKey: "settings-ui-layout.item_sidebar_conv_row_secondary_hints_desc",
        icon: "info",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.conversation-row-direction-badge",
        titleKey: "settings-ui-layout.item_sidebar_conv_row_direction_badge",
        descKey: "settings-ui-layout.item_sidebar_conv_row_direction_badge_desc",
        icon: "target",
        defaultVisibility: "hidden",
      },
    ],
  },
  {
    id: "core/navigation.sidebar-hover-card",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_hover_card",
    descKey: "settings-ui-layout.slot_sidebar_hover_card_desc",
    icon: "read",
    clients: ["web"],
    variants: [
      {
        id: "default",
        titleKey: "settings-ui-layout.variant_hover_card_default",
        descKey: "settings-ui-layout.variant_hover_card_default_desc",
        thumb: "standard",
      },
    ],
    items: [
      {
        id: "protected/hover-card.title",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_hover_title_reason",
        titleKey: "settings-ui-layout.item_hover_title",
        descKey: "settings-ui-layout.item_hover_title_desc",
        icon: "read",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-preview",
        titleKey: "settings-ui-layout.item_hover_preview",
        descKey: "settings-ui-layout.item_hover_preview_desc",
        icon: "chat",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-chips",
        titleKey: "settings-ui-layout.item_hover_chips",
        descKey: "settings-ui-layout.item_hover_chips_desc",
        icon: "spark",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-activity",
        titleKey: "settings-ui-layout.item_hover_activity",
        descKey: "settings-ui-layout.item_hover_activity_desc",
        icon: "clock",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-machine",
        titleKey: "settings-ui-layout.item_hover_machine",
        descKey: "settings-ui-layout.item_hover_machine_desc",
        icon: "machine",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-workspace",
        titleKey: "settings-ui-layout.item_hover_workspace",
        descKey: "settings-ui-layout.item_hover_workspace_desc",
        icon: "folder",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-branch",
        titleKey: "settings-ui-layout.item_hover_branch",
        descKey: "settings-ui-layout.item_hover_branch_desc",
        icon: "branch",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-source",
        titleKey: "settings-ui-layout.item_hover_source",
        descKey: "settings-ui-layout.item_hover_source_desc",
        icon: "terminal",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.hover-todo",
        titleKey: "settings-ui-layout.item_hover_todo",
        descKey: "settings-ui-layout.item_hover_todo_desc",
        icon: "todo",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/navigation.sidebar-conversation-menu",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_conv_menu",
    descKey: "settings-ui-layout.slot_sidebar_conv_menu_desc",
    icon: "more",
    clients: ["web"],
    variants: [
      {
        id: "default",
        titleKey: "settings-ui-layout.variant_conv_menu_default",
        descKey: "settings-ui-layout.variant_conv_menu_default_desc",
        thumb: "standard",
      },
    ],
    items: [
      { id: "core/navigation.conversation-group", titleKey: "settings-ui-layout.item_conv_menu_group", descKey: "settings-ui-layout.item_conv_menu_group_desc", icon: "tag", defaultVisibility: "more" },
      { id: "core/navigation.conversation-mark-read", titleKey: "settings-ui-layout.item_conv_menu_mark_read", descKey: "settings-ui-layout.item_conv_menu_mark_read_desc", icon: "check", defaultVisibility: "more" },
      { id: "core/navigation.conversation-compact", titleKey: "settings-ui-layout.item_conv_menu_compact", descKey: "settings-ui-layout.item_conv_menu_compact_desc", icon: "layers", defaultVisibility: "more" },
      { id: "core/navigation.conversation-clear", titleKey: "settings-ui-layout.item_conv_menu_clear", descKey: "settings-ui-layout.item_conv_menu_clear_desc", icon: "retry", defaultVisibility: "more" },
      { id: "core/navigation.conversation-new-main", titleKey: "settings-ui-layout.item_conv_menu_new_main", descKey: "settings-ui-layout.item_conv_menu_new_main_desc", icon: "compose", defaultVisibility: "more" },
      { id: "core/navigation.conversation-move-direction", titleKey: "settings-ui-layout.item_conv_menu_move_direction", descKey: "settings-ui-layout.item_conv_menu_move_direction_desc", icon: "folder", defaultVisibility: "more" },
      { id: "core/navigation.conversation-rename", titleKey: "settings-ui-layout.item_conv_menu_rename", descKey: "settings-ui-layout.item_conv_menu_rename_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/navigation.conversation-archive", titleKey: "settings-ui-layout.item_conv_menu_archive", descKey: "settings-ui-layout.item_conv_menu_archive_desc", icon: "archive", defaultVisibility: "more" },
      { id: "core/navigation.conversation-copy-id", titleKey: "settings-ui-layout.item_conv_menu_copy_id", descKey: "settings-ui-layout.item_conv_menu_copy_id_desc", icon: "copy", defaultVisibility: "more" },
      { id: "core/navigation.conversation-delete", titleKey: "settings-ui-layout.item_conv_menu_delete", descKey: "settings-ui-layout.item_conv_menu_delete_desc", icon: "trash", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/navigation.sidebar-agents",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_agents",
    descKey: "settings-ui-layout.slot_sidebar_agents_desc",
    icon: "agent",
    clients: ["web"],
    variants: [
      {
        id: "default",
        titleKey: "settings-ui-layout.variant_sidebar_agents_default",
        descKey: "settings-ui-layout.variant_sidebar_agents_default_desc",
        thumb: "standard",
      },
    ],
    items: [
      {
        id: "core/navigation.sidebar-agents-section",
        titleKey: "settings-ui-layout.item_sidebar_agents_section",
        descKey: "settings-ui-layout.item_sidebar_agents_section_desc",
        icon: "agent",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.sidebar-agents-counts",
        titleKey: "settings-ui-layout.item_sidebar_agents_counts",
        descKey: "settings-ui-layout.item_sidebar_agents_counts_desc",
        icon: "gauge",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.sidebar-agents-pinned-chip",
        titleKey: "settings-ui-layout.item_sidebar_agents_pinned_chip",
        descKey: "settings-ui-layout.item_sidebar_agents_pinned_chip_desc",
        icon: "pin",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.sidebar-agents-display",
        titleKey: "settings-ui-layout.item_sidebar_agents_display",
        descKey: "settings-ui-layout.item_sidebar_agents_display_desc",
        icon: "more",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.sidebar-agents-add",
        titleKey: "settings-ui-layout.item_sidebar_agents_add",
        descKey: "settings-ui-layout.item_sidebar_agents_add_desc",
        icon: "plus",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.sidebar-history",
        titleKey: "settings-ui-layout.item_sidebar_history",
        descKey: "settings-ui-layout.item_sidebar_history_desc",
        icon: "activity",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.sidebar-terminal",
        titleKey: "settings-ui-layout.item_sidebar_terminal",
        descKey: "settings-ui-layout.item_sidebar_terminal_desc",
        icon: "terminal",
        defaultVisibility: "pinned",
      },
      { id: "core/navigation.sidebar-agents-archives", titleKey: "settings-ui-layout.item_sidebar_agents_archives", descKey: "settings-ui-layout.item_sidebar_agents_archives_desc", icon: "archive", defaultVisibility: "hidden", releasedVisibility: "pinned" },
      { id: "core/navigation.sidebar-agents-mark-all-seen", titleKey: "lib-state-labels.mark_all_seen", descKey: "settings-ui-layout.item_sidebar_agents_mark_all_seen_desc", icon: "check", defaultVisibility: "hidden", releasedVisibility: "pinned" },
    ],
  },
  {
    id: "core/navigation.sidebar-footer",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_sidebar_footer",
    descKey: "settings-ui-layout.slot_sidebar_footer_desc",
    icon: "layers",
    clients: ["web"],
    variants: [
      {
        id: "default",
        titleKey: "settings-ui-layout.variant_sidebar_footer_default",
        descKey: "settings-ui-layout.variant_sidebar_footer_default_desc",
        thumb: "standard",
      },
    ],
    items: [
      {
        id: "core/navigation.sidebar-spaces",
        titleKey: "settings-ui-layout.item_sidebar_spaces",
        descKey: "settings-ui-layout.item_sidebar_spaces_desc",
        icon: "layers",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.sidebar-usage",
        titleKey: "settings-ui-layout.item_sidebar_usage",
        descKey: "settings-ui-layout.item_sidebar_usage_desc",
        icon: "gauge",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_appearance", route: { category: "appearance" } },
      },
    ],
  },
  {
    id: "core/usage.popover",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_usage_popover",
    descKey: "settings-ui-layout.slot_usage_popover_desc",
    icon: "gauge",
    clients: ["web"],
    variants: [
      {
        id: "default",
        titleKey: "settings-ui-layout.variant_usage_popover_default",
        descKey: "settings-ui-layout.variant_usage_popover_default_desc",
        thumb: "standard",
      },
    ],
    items: [
      {
        id: "core/usage.refresh",
        titleKey: "settings-ui-layout.item_usage_refresh",
        descKey: "settings-ui-layout.item_usage_refresh_desc",
        icon: "retry",
        defaultVisibility: "pinned",
      },
      {
        id: "core/usage.view-toggle",
        titleKey: "settings-ui-layout.item_usage_view_toggle",
        descKey: "settings-ui-layout.item_usage_view_toggle_desc",
        icon: "grid",
        defaultVisibility: "pinned",
      },
      {
        id: "core/usage.scale-toggle",
        titleKey: "settings-ui-layout.item_usage_scale_toggle",
        descKey: "settings-ui-layout.item_usage_scale_toggle_desc",
        icon: "gauge",
        defaultVisibility: "pinned",
      },
      {
        id: "core/usage.pinned-bar",
        titleKey: "settings-ui-layout.item_usage_pinned_bar",
        descKey: "settings-ui-layout.item_usage_pinned_bar_desc",
        icon: "pin",
        defaultVisibility: "pinned",
      },
      {
        id: "core/usage.reset-timeline",
        titleKey: "settings-ui-layout.item_usage_reset_timeline",
        descKey: "settings-ui-layout.item_usage_reset_timeline_desc",
        icon: "clock",
        defaultVisibility: "pinned",
      },
      {
        id: "core/usage.unconnected",
        titleKey: "settings-ui-layout.item_usage_unconnected",
        descKey: "settings-ui-layout.item_usage_unconnected_desc",
        icon: "link",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/navigation.mobile-tab-bar",
    domain: "navigation",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_phone_tabs",
    descKey: "settings-ui-layout.slot_phone_tabs_desc",
    icon: "phone",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_tabs_default", descKey: "settings-ui-layout.variant_tabs_default_desc", thumb: "standard" },
      { id: "icon-only", titleKey: "settings-ui-layout.variant_tabs_icon_only", descKey: "settings-ui-layout.variant_tabs_icon_only_desc", thumb: "compact" },
    ],
    limitConfig: {
      labelKey: "settings-ui-layout.limit_phone_tabs",
      options: [3, 4, 5],
      defaultLimit: 4,
    },
    items: [
      {
        id: "protected/phone.assistant",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_main_chat_reason",
        titleKey: "settings-ui-layout.item_phone_tab_assistant",
        descKey: "settings-ui-layout.item_phone_tab_assistant_desc",
        icon: "home",
        defaultVisibility: "pinned",
      },
      {
        id: "protected/phone.agents",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_agents_reason",
        titleKey: "settings-ui-layout.item_phone_tab_agents",
        descKey: "settings-ui-layout.item_phone_tab_agents_desc",
        icon: "agent",
        defaultVisibility: "pinned",
      },
      {
        id: "core/navigation.phone-messages",
        titleKey: "settings-ui-layout.item_phone_tab_messages",
        descKey: "settings-ui-layout.item_phone_tab_messages_desc",
        icon: "chat",
        defaultVisibility: "hidden",
        management: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } },
      },
      {
        id: "core/navigation.phone-external-chats",
        titleKey: "settings-ui-layout.item_phone_tab_external",
        descKey: "settings-ui-layout.item_phone_tab_external_desc",
        icon: "at",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_integrations", route: { category: "integrations" } },
      },
      {
        id: "protected/phone.settings",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_settings_reason",
        titleKey: "settings-ui-layout.item_phone_tab_settings",
        descKey: "settings-ui-layout.item_phone_tab_settings_desc",
        icon: "gear",
        defaultVisibility: "pinned",
      },
    ],
  },

  // ── Chat & Messages ────────────────────────────────────
  {
    id: "core/conversation.header",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_chat_header",
    descKey: "settings-ui-layout.slot_chat_header_desc",
    icon: "window",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_header_default", descKey: "settings-ui-layout.variant_header_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_header_compact", descKey: "settings-ui-layout.variant_header_compact_desc", thumb: "compact" },
      { id: "status", titleKey: "settings-ui-layout.variant_header_status", descKey: "settings-ui-layout.variant_header_status_desc", thumb: "enhanced" },
    ],
    limitConfig: {
      labelKey: "settings-ui-layout.limit_header_actions",
      options: [0, 2, 3, 4, 5, 6],
      defaultLimit: 4,
    },
    items: [
      {
        id: "protected/header.back",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_back_reason",
        titleKey: "settings-ui-layout.item_header_back",
        descKey: "settings-ui-layout.item_header_back_desc",
        icon: "sidebar",
        defaultVisibility: "pinned",
        formFactors: ["compact"],
      },
      {
        id: "core/conversation.tasks",
        titleKey: "settings-ui-layout.item_header_tasks",
        descKey: "settings-ui-layout.item_header_tasks_desc",
        icon: "todo",
        defaultVisibility: "pinned",
        compactVisibility: "more",
        management: {
          labelKey: "settings-ui-layout.link_automation",
          route: { category: "automation" },
        },
      },
      {
        id: "core/conversation.locate-in-sidebar",
        titleKey: "settings-ui-layout.item_header_locate",
        descKey: "settings-ui-layout.item_header_locate_desc",
        icon: "locate",
        defaultVisibility: "pinned",
        compactVisibility: "more",
        formFactors: ["regular"],
      },
      {
        id: "core/conversation.session-overview",
        titleKey: "settings-ui-layout.item_header_overview",
        descKey: "settings-ui-layout.item_header_overview_desc",
        icon: "layers",
        defaultVisibility: "pinned",
        compactVisibility: "more",
      },
      {
        id: "core/conversation.files",
        titleKey: "settings-ui-layout.item_header_files",
        descKey: "settings-ui-layout.item_header_files_desc",
        icon: "folder",
        defaultVisibility: "pinned",
        compactVisibility: "more",
      },
      {
        id: "core/conversation.new-chat",
        titleKey: "settings-ui-layout.item_header_new_chat",
        descKey: "settings-ui-layout.item_header_new_chat_desc",
        icon: "compose",
        defaultVisibility: "pinned",
        compactVisibility: "more",
      },
      {
        id: "core/conversation.share",
        titleKey: "settings-ui-layout.item_header_share",
        descKey: "settings-ui-layout.item_header_share_desc",
        icon: "share",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.find",
        titleKey: "settings-ui-layout.item_header_search",
        descKey: "settings-ui-layout.item_header_search_desc",
        icon: "search",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.knowledge",
        titleKey: "settings-ui-layout.item_header_kb",
        descKey: "settings-ui-layout.item_header_kb_desc",
        icon: "book",
        defaultVisibility: "more",
        management: registryLink("core/conversation.knowledge", {
          labelKey: "settings-ui-layout.link_knowledge",
          targetNameKey: "settings-ui-layout.item_header_kb",
        }),
      },
      {
        id: "core/conversation.ask-on-side",
        titleKey: "settings-ui-layout.item_header_side_chat",
        descKey: "settings-ui-layout.item_header_side_chat_desc",
        icon: "sideSessions",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.rename",
        titleKey: "settings-ui-layout.item_header_rename",
        descKey: "settings-ui-layout.item_header_rename_desc",
        icon: "pencil",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.auto-rename",
        titleKey: "settings-ui-layout.item_header_auto_rename",
        descKey: "settings-ui-layout.item_header_auto_rename_desc",
        icon: "sparkles",
        defaultVisibility: "hidden",
      },
      {
        id: "core/conversation.export",
        titleKey: "settings-ui-layout.item_header_export",
        descKey: "settings-ui-layout.item_header_export_desc",
        icon: "download",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.archive",
        titleKey: "settings-ui-layout.item_header_archive",
        descKey: "settings-ui-layout.item_header_archive_desc",
        icon: "archive",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.terminal",
        titleKey: "settings-ui-layout.item_header_terminal",
        descKey: "settings-ui-layout.item_header_terminal_desc",
        icon: "terminal",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.compact",
        titleKey: "settings-ui-layout.item_header_compact",
        descKey: "settings-ui-layout.item_header_compact_desc",
        icon: "layers",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.new-segment",
        titleKey: "settings-ui-layout.item_header_new_segment",
        descKey: "settings-ui-layout.item_header_new_segment_desc",
        icon: "plus",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.clear",
        titleKey: "settings-ui-layout.item_header_clear",
        descKey: "settings-ui-layout.item_header_clear_desc",
        icon: "retry",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.new-main",
        titleKey: "settings-ui-layout.item_header_new_main",
        descKey: "settings-ui-layout.item_header_new_main_desc",
        icon: "compose",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.pin",
        titleKey: "settings-ui-layout.item_header_pin",
        descKey: "settings-ui-layout.item_header_pin_desc",
        icon: "pin",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.mute",
        titleKey: "settings-ui-layout.item_header_mute",
        descKey: "settings-ui-layout.item_header_mute_desc",
        icon: "bellOff",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.git",
        titleKey: "settings-ui-layout.item_header_git",
        descKey: "settings-ui-layout.item_header_git_desc",
        icon: "git",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.review-changes",
        titleKey: "settings-ui-layout.item_header_review_changes",
        descKey: "settings-ui-layout.item_header_review_changes_desc",
        icon: "pullRequest",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.copy-session-id",
        titleKey: "settings-ui-layout.item_header_copy_session_id",
        descKey: "settings-ui-layout.item_header_copy_session_id_desc",
        icon: "copy",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.delete",
        titleKey: "settings-ui-layout.item_header_delete",
        descKey: "settings-ui-layout.item_header_delete_desc",
        icon: "trash",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.move-direction",
        titleKey: "settings-ui-layout.item_header_move_direction",
        descKey: "settings-ui-layout.item_header_move_direction_desc",
        icon: "folder",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.background-activity",
        titleKey: "settings-ui-layout.item_header_background_activity",
        descKey: "settings-ui-layout.item_header_background_activity_desc",
        icon: "list",
        defaultVisibility: "more",
      },
      {
        id: "core/conversation.direction-handoff",
        titleKey: "settings-ui-layout.item_header_direction_handoff",
        descKey: "settings-ui-layout.item_header_direction_handoff_desc",
        icon: "compose",
        defaultVisibility: "hidden",
      },
      {
        id: "core/conversation.chat-width",
        titleKey: "settings-ui-layout.item_header_chat_width",
        descKey: "settings-ui-layout.item_header_chat_width_desc",
        icon: "columns",
        defaultVisibility: "hidden",
        formFactors: ["regular"],
      },
      {
        id: "protected/header.more",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_more_reason",
        titleKey: "settings-ui-layout.item_header_more",
        descKey: "settings-ui-layout.item_header_more_desc",
        icon: "more",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/conversation.chrome",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_chat_chrome",
    descKey: "settings-ui-layout.slot_chat_chrome_desc",
    icon: "window",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_chrome_default", descKey: "settings-ui-layout.variant_chrome_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/conversation.nav-rail", titleKey: "settings-ui-layout.item_chrome_nav_rail", descKey: "settings-ui-layout.item_chrome_nav_rail_desc", icon: "list", defaultVisibility: "pinned" },
      { id: "core/conversation.relation-bar", titleKey: "settings-ui-layout.item_chrome_relation_bar", descKey: "settings-ui-layout.item_chrome_relation_bar_desc", icon: "branch", defaultVisibility: "pinned" },
      { id: "core/conversation.topics-bar", titleKey: "settings-ui-layout.item_chrome_topics_bar", descKey: "settings-ui-layout.item_chrome_topics_bar_desc", icon: "tag", defaultVisibility: "pinned" },
      { id: "core/conversation.pinned-anchor-bar", titleKey: "settings-ui-layout.item_chrome_pinned_anchor", descKey: "settings-ui-layout.item_chrome_pinned_anchor_desc", icon: "pin", defaultVisibility: "pinned" },
      { id: "core/conversation.goal-bar", titleKey: "settings-ui-layout.item_chrome_goal_bar", descKey: "settings-ui-layout.item_chrome_goal_bar_desc", icon: "target", defaultVisibility: "pinned" },
      { id: "core/conversation.running-status-bar", titleKey: "settings-ui-layout.item_chrome_running_status", descKey: "settings-ui-layout.item_chrome_running_status_desc", icon: "sparkles", defaultVisibility: "pinned" },
      { id: "core/conversation.queue-strip", titleKey: "settings-ui-layout.item_chrome_queue_strip", descKey: "settings-ui-layout.item_chrome_queue_strip_desc", icon: "clock", defaultVisibility: "pinned" },
    ],
  },
  {
    id: "core/conversation.task-tray",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_chat_task_tray",
    descKey: "settings-ui-layout.slot_chat_task_tray_desc",
    icon: "todo",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_task_tray_default", descKey: "settings-ui-layout.variant_task_tray_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/conversation.task-tray-bar", titleKey: "settings-ui-layout.item_tray_bar", descKey: "settings-ui-layout.item_tray_bar_desc", icon: "layers", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-needs", titleKey: "lib-state-labels.needs_you", descKey: "settings-ui-layout.item_tray_needs_desc", icon: "flag", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-running", titleKey: "settings-ui-layout.item_tray_running", descKey: "settings-ui-layout.item_tray_running_desc", icon: "activity", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-verify", titleKey: "settings-ui-layout.item_tray_verify", descKey: "settings-ui-layout.item_tray_verify_desc", icon: "check", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-parked", titleKey: "settings-ui-layout.item_tray_parked", descKey: "settings-ui-layout.item_tray_parked_desc", icon: "clock", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-review", titleKey: "settings-ui-layout.item_tray_review", descKey: "settings-ui-layout.item_tray_review_desc", icon: "eye", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-finished", titleKey: "settings-ui-layout.item_tray_finished", descKey: "settings-ui-layout.item_tray_finished_desc", icon: "check", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-wrapup", titleKey: "settings-ui-layout.item_tray_wrapup", descKey: "settings-ui-layout.item_tray_wrapup_desc", icon: "inbox", defaultVisibility: "pinned" },
      { id: "core/conversation.task-tray-summary", titleKey: "settings-ui-layout.item_tray_summary", descKey: "settings-ui-layout.item_tray_summary_desc", icon: "sparkles", defaultVisibility: "pinned" },
    ],
  },
  {
    id: "core/message.process-blocks",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_message_process_blocks",
    descKey: "settings-ui-layout.slot_message_process_blocks_desc",
    icon: "layers",
    clients: ["web", "ios", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_process_blocks_default", descKey: "settings-ui-layout.variant_process_blocks_default_desc", thumb: "standard" },
    ],
    items: [
      {
        id: "core/message.background-activity",
        titleKey: "settings-ui-layout.item_process_background_activity",
        descKey: "settings-ui-layout.item_process_background_activity_desc",
        icon: "activity",
        defaultVisibility: "hidden",
        management: {
          labelKey: "settings-ui-layout.link_automation",
          route: { category: "automation", anchor: "background-folded" },
        },
      },
      { id: "core/message.thinking-block", titleKey: "settings-ui-layout.item_process_thinking", descKey: "settings-ui-layout.item_process_thinking_desc", icon: "light", defaultVisibility: "pinned" },
      { id: "core/message.work-steps", titleKey: "settings-ui-layout.item_process_work_steps", descKey: "settings-ui-layout.item_process_work_steps_desc", icon: "tool", defaultVisibility: "pinned" },
      {
        id: "core/message.answer-body",
        visibilityLocked: true,
        protectedReasonKey: "settings-ui-layout.protected_answer_body_reason",
        titleKey: "settings-ui-layout.item_process_answer_body",
        descKey: "settings-ui-layout.item_process_answer_body_desc",
        icon: "chat",
        defaultVisibility: "pinned",
      },
      { id: "core/message.turn-sources", titleKey: "settings-ui-layout.item_process_turn_sources", descKey: "settings-ui-layout.item_process_turn_sources_desc", icon: "web", defaultVisibility: "pinned" },
      { id: "core/message.turn-changes", titleKey: "settings-ui-layout.item_process_turn_changes", descKey: "settings-ui-layout.item_process_turn_changes_desc", icon: "file", defaultVisibility: "pinned" },
    ],
  },
  {
    id: "core/message.footer",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_message_actions",
    descKey: "settings-ui-layout.slot_message_actions_desc",
    icon: "copy",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_msg_default", descKey: "settings-ui-layout.variant_msg_default_desc", thumb: "standard" },
      { id: "labeled", titleKey: "settings-ui-layout.variant_msg_labeled", descKey: "settings-ui-layout.variant_msg_labeled_desc", thumb: "enhanced" },
    ],
    items: [
      { id: "core/message.copy", titleKey: "settings-ui-layout.item_msg_copy", descKey: "settings-ui-layout.item_msg_copy_desc", icon: "copy", defaultVisibility: "pinned" },
      { id: "core/message.fork", titleKey: "settings-ui-layout.item_msg_branch", descKey: "settings-ui-layout.item_msg_branch_desc", icon: "fork", defaultVisibility: "pinned" },
      { id: "core/message.quote", titleKey: "settings-ui-layout.item_msg_quote", descKey: "settings-ui-layout.item_msg_quote_desc", icon: "quote", defaultVisibility: "pinned" },
      { id: "core/message.translate", titleKey: "settings-ui-layout.item_msg_translate", descKey: "settings-ui-layout.item_msg_translate_desc", icon: "translate", defaultVisibility: "pinned", management: { labelKey: "settings-ui-layout.link_general", route: { category: "general", anchor: "settings-translation" } } },
      { id: "core/message.turn-usage", titleKey: "settings-ui-layout.item_msg_usage", descKey: "settings-ui-layout.item_msg_usage_desc", icon: "gauge", defaultVisibility: "pinned" },
      { id: "core/message.pin", titleKey: "settings-ui-layout.item_msg_pin", descKey: "settings-ui-layout.item_msg_pin_desc", icon: "pin", defaultVisibility: "more" },
      { id: "core/message.forward", titleKey: "settings-ui-layout.item_msg_forward", descKey: "settings-ui-layout.item_msg_forward_desc", icon: "forward", defaultVisibility: "more" },
      { id: "core/message.share-image", titleKey: "settings-ui-layout.item_msg_share_image", descKey: "settings-ui-layout.item_msg_share_image_desc", icon: "image", defaultVisibility: "more" },
      { id: "core/message.star", titleKey: "settings-ui-layout.item_msg_star", descKey: "settings-ui-layout.item_msg_star_desc", icon: "star", defaultVisibility: "more" },
      { id: "core/message.save-as-prompt", titleKey: "settings-ui-layout.item_msg_save_prompt", descKey: "settings-ui-layout.item_msg_save_prompt_desc", icon: "spark", defaultVisibility: "more", management: { labelKey: "settings-ui-layout.link_skills", route: { category: "skills", anchor: "saved-prompts" } } },
      { id: "core/message.edit", titleKey: "settings-ui-layout.item_msg_edit", descKey: "settings-ui-layout.item_msg_edit_desc", icon: "pencil", defaultVisibility: "pinned" },
      { id: "core/message.select-text", titleKey: "settings-ui-layout.item_msg_select_text", descKey: "settings-ui-layout.item_msg_select_text_desc", icon: "read", defaultVisibility: "more" },
      { id: "core/message.scroll-to-top", titleKey: "settings-ui-layout.item_msg_scroll_to_top", descKey: "settings-ui-layout.item_msg_scroll_to_top_desc", icon: "arrowUp", defaultVisibility: "pinned" },
      { id: "core/message.use-as-context", titleKey: "settings-ui-layout.item_msg_use_as_context", descKey: "settings-ui-layout.item_msg_use_as_context_desc", icon: "clip", defaultVisibility: "more" },
      { id: "core/message.rewind-conversation", titleKey: "settings-ui-layout.item_msg_rewind_conversation", descKey: "settings-ui-layout.item_msg_rewind_conversation_desc", icon: "undo", defaultVisibility: "more" },
      { id: "core/message.rewind-code", titleKey: "settings-ui-layout.item_msg_rewind_code", descKey: "settings-ui-layout.item_msg_rewind_code_desc", icon: "undo", defaultVisibility: "more" },
      { id: "core/message.rewind-fork", titleKey: "settings-ui-layout.item_msg_rewind_fork", descKey: "settings-ui-layout.item_msg_rewind_fork_desc", icon: "fork", defaultVisibility: "hidden" },
      { id: "core/message.delete", titleKey: "settings-ui-layout.item_msg_delete", descKey: "settings-ui-layout.item_msg_delete_desc", icon: "trash", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/message.more",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_message_more",
    descKey: "settings-ui-layout.slot_message_more_desc",
    icon: "more",
    clients: ["web"],
    variants: [],
    items: [
      { id: "core/message.read-side-threads", titleKey: "settings-ui-layout.item_msg_read_side_threads", descKey: "settings-ui-layout.item_msg_read_side_threads_desc", icon: "sidebar", defaultVisibility: "hidden", releasedVisibility: "more", menuOnly: true },
      { id: "core/message.send-to-parent", titleKey: "settings-ui-layout.item_msg_send_to_parent", descKey: "settings-ui-layout.item_msg_send_to_parent_desc", icon: "forward", defaultVisibility: "hidden", releasedVisibility: "pinned", compactVisibility: "more" },
      { id: "core/message.promote-side-question", titleKey: "settings-ui-layout.item_msg_promote_side_question", descKey: "settings-ui-layout.item_msg_promote_side_question_desc", icon: "fork", defaultVisibility: "hidden", releasedVisibility: "pinned", compactVisibility: "hidden" },
      { id: "core/message.publish-review", titleKey: "settings-ui-layout.item_msg_publish_review", descKey: "settings-ui-layout.item_msg_publish_review_desc", icon: "external", defaultVisibility: "hidden", releasedVisibility: "more", menuOnly: true },
      { id: "core/message.pick-for-forward", titleKey: "settings-ui-layout.item_msg_pick_for_forward", descKey: "settings-ui-layout.item_msg_pick_for_forward_desc", icon: "check", defaultVisibility: "hidden", releasedVisibility: "more", menuOnly: true },
    ],
  },
  {
    id: "core/message.selection-toolbar",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_selection_bar",
    descKey: "settings-ui-layout.slot_selection_bar_desc",
    icon: "pencil",
    clients: ["web", "ios", "android"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_selection_default", descKey: "settings-ui-layout.variant_selection_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_selection_compact", descKey: "settings-ui-layout.variant_selection_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/message.selection-copy", titleKey: "settings-ui-layout.item_sel_copy", descKey: "settings-ui-layout.item_sel_copy_desc", icon: "copy", defaultVisibility: "pinned" },
      { id: "core/message.selection-share", titleKey: "settings-ui-layout.item_sel_share_image", descKey: "settings-ui-layout.item_sel_share_image_desc", icon: "share", defaultVisibility: "pinned" },
      { id: "core/message.selection-translate", titleKey: "settings-ui-layout.item_sel_translate", descKey: "settings-ui-layout.item_sel_translate_desc", icon: "translate", defaultVisibility: "pinned" },
      { id: "core/message.selection-ask-on-side", titleKey: "settings-ui-layout.item_sel_side_question", descKey: "settings-ui-layout.item_sel_side_question_desc", icon: "sideSessions", defaultVisibility: "pinned" },
      { id: "core/message.selection-add-image", titleKey: "settings-ui-layout.item_sel_add_image", descKey: "settings-ui-layout.item_sel_add_image_desc", icon: "image", defaultVisibility: "pinned" },
      {
        id: "protected/selection.save",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_save_reason",
        titleKey: "settings-ui-layout.item_sel_save",
        descKey: "settings-ui-layout.item_sel_save_desc",
        icon: "check",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/conversation.interactive-cards",
    domain: "chat",
    scene: "chat",
    containerKind: "content_surface",
    owner: "ui_placements",
    hostProtectedSurface: true,
    titleKey: "settings-ui-layout.slot_interaction_card",
    descKey: "settings-ui-layout.slot_interaction_card_desc",
    icon: "shield",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_card_default", descKey: "settings-ui-layout.variant_card_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_card_compact", descKey: "settings-ui-layout.variant_card_compact_desc", thumb: "compact" },
    ],
    items: [
      {
        id: "protected/interaction.approve",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_approval_reason",
        titleKey: "settings-ui-layout.item_interaction_approve",
        descKey: "settings-ui-layout.item_interaction_approve_desc",
        icon: "shield",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_permissions", route: { category: "safety" } },
      },
      {
        id: "protected/interaction.steps",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_steps_reason",
        titleKey: "settings-ui-layout.item_interaction_tool_row",
        descKey: "settings-ui-layout.item_interaction_tool_row_desc",
        icon: "tool",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/composer.actions",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_composer",
    descKey: "settings-ui-layout.slot_composer_desc",
    icon: "compose",
    clients: ["web", "ios", "android", "harmony", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_composer_default", descKey: "settings-ui-layout.variant_composer_default_desc", thumb: "standard" },
      { id: "pill", titleKey: "settings-ui-layout.variant_composer_pill", descKey: "settings-ui-layout.variant_composer_pill_desc", thumb: "pill" },
      { id: "quick-bar", titleKey: "settings-ui-layout.variant_composer_plugin", descKey: "settings-ui-layout.variant_composer_plugin_desc", thumb: "enhanced" },
    ],
    items: [
      {
        id: "core/composer.open-attachments",
        titleKey: "settings-ui-layout.item_composer_attach",
        descKey: "settings-ui-layout.item_composer_attach_desc",
        icon: "plus",
        defaultVisibility: "pinned",
      },
      {
        id: "core/composer.model",
        titleKey: "settings-ui-layout.item_composer_model",
        descKey: "settings-ui-layout.item_composer_model_desc",
        icon: "layers",
        defaultVisibility: "pinned",
        management: registryLink("core/composer.model", {
          labelKey: "settings-ui-layout.link_models",
          targetNameKey: "settings-ui-layout.item_composer_model",
        }),
      },
      {
        id: "module/voice/dictation",
        titleKey: "settings-ui-layout.item_composer_voice",
        descKey: "settings-ui-layout.item_composer_voice_desc",
        icon: "mic",
        defaultVisibility: "pinned",
        management: registryLink("module/voice/dictation", {
          labelKey: "settings-ui-layout.link_voice_module",
          targetNameKey: "settings-ui-layout.item_composer_voice",
        }),
      },
      {
        id: "core/composer.context-meter",
        titleKey: "settings-ui-layout.item_composer_context",
        descKey: "settings-ui-layout.item_composer_context_desc",
        icon: "gauge",
        defaultVisibility: "pinned",
      },
      {
        id: "core/composer.attach-local",
        titleKey: "settings-ui-layout.item_composer_add_files",
        descKey: "settings-ui-layout.item_composer_add_files_desc",
        icon: "clip",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.attach-plan",
        titleKey: "settings-ui-layout.item_composer_plan_mode",
        descKey: "settings-ui-layout.item_composer_plan_mode_desc",
        icon: "checklist",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.reference-file",
        titleKey: "settings-ui-layout.item_composer_mention_files",
        descKey: "settings-ui-layout.item_composer_mention_files_desc",
        icon: "file",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.reference-session",
        titleKey: "settings-ui-layout.item_composer_mention_sessions",
        descKey: "settings-ui-layout.item_composer_mention_sessions_desc",
        icon: "chat",
        defaultVisibility: "more",
      },
      {
        id: "core/composer.reference-skill",
        titleKey: "settings-ui-layout.item_composer_skills",
        descKey: "settings-ui-layout.item_composer_skills_desc",
        icon: "bolt",
        defaultVisibility: "more",
        management: { labelKey: "settings-ui-layout.link_skills", route: { category: "skills" } },
      },
      {
        id: "core/composer.permission-mode",
        titleKey: "settings-ui-layout.item_composer_permission_mode",
        descKey: "settings-ui-layout.item_composer_permission_mode_desc",
        icon: "shield",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_permissions", route: { category: "safety" } },
      },
      {
        id: "core/composer.follow-up-mode",
        titleKey: "settings-ui-layout.item_composer_follow_up_mode",
        descKey: "settings-ui-layout.item_composer_follow_up_mode_desc",
        icon: "clock",
        defaultVisibility: "hidden",
      },
      {
        id: "protected/composer.send",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_send_reason",
        titleKey: "settings-ui-layout.item_composer_send",
        descKey: "settings-ui-layout.item_composer_send_desc",
        icon: "send",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/composer.status-bar",
    domain: "chat",
    scene: "chat",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_composer_status_bar",
    descKey: "settings-ui-layout.slot_composer_status_bar_desc",
    icon: "info",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_status_bar_default", descKey: "settings-ui-layout.variant_status_bar_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/composer.status-source", titleKey: "settings-ui-layout.item_status_source", descKey: "settings-ui-layout.item_status_source_desc", icon: "info", defaultVisibility: "pinned" },
      { id: "core/composer.status-workspace", titleKey: "settings-ui-layout.item_status_workspace", descKey: "settings-ui-layout.item_status_workspace_desc", icon: "git", defaultVisibility: "pinned" },
      { id: "core/composer.status-quota", titleKey: "settings-ui-layout.item_status_quota", descKey: "settings-ui-layout.item_status_quota_desc", icon: "gauge", defaultVisibility: "pinned" },
    ],
  },
  {
    id: "core/conversation.overlay",
    domain: "chat",
    scene: "chat",
    containerKind: "content_surface",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_overlays",
    descKey: "settings-ui-layout.slot_overlays_desc",
    icon: "gauge",
    clients: ["web", "ios", "android", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_overlay_native", descKey: "settings-ui-layout.variant_overlay_native_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_overlay_compact", descKey: "settings-ui-layout.variant_overlay_compact_desc", thumb: "compact" },
      { id: "breakdown", titleKey: "settings-ui-layout.variant_overlay_breakdown", descKey: "settings-ui-layout.variant_overlay_breakdown_desc", thumb: "enhanced" },
    ],
    items: [],
  },
  {
    id: "core/messages.workspace-toolbar",
    domain: "chat",
    scene: "messages",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_messages_toolbar",
    descKey: "settings-ui-layout.slot_messages_toolbar_desc",
    icon: "chat",
    clients: ["web"],
    variants: [],
    items: [
      { id: "core/messages.pin", titleKey: "settings-ui-layout.item_messages_pin", descKey: "settings-ui-layout.item_messages_pin_desc", icon: "pin", defaultVisibility: "pinned" },
      { id: "core/messages.refresh", titleKey: "settings-ui-layout.item_messages_refresh", descKey: "settings-ui-layout.item_messages_refresh_desc", icon: "retry", defaultVisibility: "pinned" },
      { id: "core/messages.new-collaboration", titleKey: "settings-ui-layout.item_messages_new_collab", descKey: "settings-ui-layout.item_messages_new_collab_desc", icon: "plus", defaultVisibility: "pinned" },
      {
        id: "core/messages.settings",
        titleKey: "settings-ui-layout.item_messages_settings",
        descKey: "settings-ui-layout.item_messages_settings_desc",
        icon: "gear",
        defaultVisibility: "pinned",
        management: registryLink("core/messages.settings", { labelKey: "settings-ui-layout.link_notifications" }),
      },
      { id: "core/messages.collaboration-mentions", titleKey: "settings-ui-layout.item_messages_collab_mentions", descKey: "settings-ui-layout.item_messages_collab_mentions_desc", icon: "at", defaultVisibility: "pinned" },
      { id: "core/messages.collaboration-quarantine", titleKey: "settings-ui-layout.item_messages_collab_quarantine", descKey: "settings-ui-layout.item_messages_collab_quarantine_desc", icon: "clock", defaultVisibility: "pinned" },
    ],
  },

  // ── Files & Workspace ──────────────────────────────────
  {
    id: "core/overview.cards-and-sections",
    domain: "workspace",
    scene: "overview",
    containerKind: "overview_cards",
    owner: "navigation",
    titleKey: "settings-ui-layout.slot_overview_cards",
    descKey: "settings-ui-layout.slot_overview_cards_desc",
    icon: "grid",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      {
        id: "default",
        titleKey: "settings-ui-layout.variant_overview_default",
        descKey: "settings-ui-layout.variant_overview_default_desc",
        thumb: "standard",
      },
    ],
    items: [
      {
        id: "core/overview.computers",
        titleKey: "settings-ui-layout.item_overview_computers",
        descKey: "settings-ui-layout.item_overview_computers_desc",
        icon: "machine",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_devices", route: { category: "devices" } },
      },
      {
        id: "core/overview.tokens",
        titleKey: "settings-ui-layout.item_overview_tokens",
        descKey: "settings-ui-layout.item_overview_tokens_desc",
        icon: "gauge",
        defaultVisibility: "pinned",
      },
      {
        id: "core/overview.knowledge",
        titleKey: "settings-ui-layout.item_overview_knowledge",
        descKey: "settings-ui-layout.item_overview_knowledge_desc",
        icon: "book",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_knowledge", route: { category: "knowledge" } },
      },
      {
        id: "core/overview.persona",
        titleKey: "settings-ui-layout.item_overview_persona",
        descKey: "settings-ui-layout.item_overview_persona_desc",
        icon: "spark",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
      },
    ],
  },
  {
    id: "core/files.browser-toolbar",
    domain: "workspace",
    scene: "files",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_file_browser",
    descKey: "settings-ui-layout.slot_file_browser_desc",
    icon: "folder",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_file_browser_default", descKey: "settings-ui-layout.variant_file_browser_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_file_browser_compact", descKey: "settings-ui-layout.variant_file_browser_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/files.tree", titleKey: "settings-ui-layout.item_file_tree", descKey: "settings-ui-layout.item_file_tree_desc", icon: "sidebar", defaultVisibility: "more" },
      { id: "core/files.hidden-files", titleKey: "settings-ui-layout.item_file_hidden", descKey: "settings-ui-layout.item_file_hidden_desc", icon: "eye", defaultVisibility: "more" },
      { id: "core/files.new-folder", titleKey: "settings-ui-layout.item_file_new_folder", descKey: "settings-ui-layout.item_file_new_folder_desc", icon: "folder", defaultVisibility: "more" },
      { id: "core/files.new-text", titleKey: "settings-ui-layout.item_file_new_text", descKey: "settings-ui-layout.item_file_new_text_desc", icon: "file", defaultVisibility: "more" },
      { id: "core/files.upload", titleKey: "settings-ui-layout.item_file_upload", descKey: "settings-ui-layout.item_file_upload_desc", icon: "upload", defaultVisibility: "pinned" },
      { id: "core/files.open", titleKey: "settings-ui-layout.item_file_open", descKey: "settings-ui-layout.item_file_open_desc", icon: "arrowRight", defaultVisibility: "more" },
      { id: "core/files.download", titleKey: "settings-ui-layout.item_file_download", descKey: "settings-ui-layout.item_file_download_desc", icon: "download", defaultVisibility: "more" },
      { id: "core/files.rename", titleKey: "settings-ui-layout.item_file_rename", descKey: "settings-ui-layout.item_file_rename_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/files.move", titleKey: "settings-ui-layout.item_file_move", descKey: "settings-ui-layout.item_file_move_desc", icon: "arrowRight", defaultVisibility: "more" },
      { id: "core/files.copy-to", titleKey: "settings-ui-layout.item_file_copy_to", descKey: "settings-ui-layout.item_file_copy_to_desc", icon: "copy", defaultVisibility: "more" },
      { id: "core/files.copy-path", titleKey: "settings-ui-layout.item_file_copy_path", descKey: "settings-ui-layout.item_file_copy_path_desc", icon: "copy", defaultVisibility: "pinned" },
      { id: "core/files.delete", titleKey: "settings-ui-layout.item_file_delete", descKey: "settings-ui-layout.item_file_delete_desc", icon: "trash", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/files.workspace-tabs",
    domain: "workspace",
    scene: "files",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_workspace_tabs",
    descKey: "settings-ui-layout.slot_workspace_tabs_desc",
    icon: "git",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_workspace_tabs_default", descKey: "settings-ui-layout.variant_workspace_tabs_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_workspace_tabs_compact", descKey: "settings-ui-layout.variant_workspace_tabs_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/files.workspace-browser", titleKey: "settings-ui-layout.item_ws_browser", descKey: "settings-ui-layout.item_ws_browser_desc", icon: "folder", defaultVisibility: "pinned" },
      { id: "core/files.workspace-git", titleKey: "settings-ui-layout.item_ws_git", descKey: "settings-ui-layout.item_ws_git_desc", icon: "git", defaultVisibility: "pinned" },
      { id: "core/files.workspace-changes", titleKey: "settings-ui-layout.item_ws_changes", descKey: "settings-ui-layout.item_ws_changes_desc", icon: "fileDiff", defaultVisibility: "pinned" },
      { id: "core/files.workspace-review", titleKey: "settings-ui-layout.item_ws_review", descKey: "settings-ui-layout.item_ws_review_desc", icon: "pullRequest", defaultVisibility: "pinned" },
      { id: "core/files.git-refresh", titleKey: "settings-ui-layout.item_ws_git_refresh", descKey: "settings-ui-layout.item_ws_git_refresh_desc", icon: "retry", defaultVisibility: "pinned" },
      { id: "core/files.git-history", titleKey: "settings-ui-layout.item_ws_git_history", descKey: "settings-ui-layout.item_ws_git_history_desc", icon: "history", defaultVisibility: "pinned" },
      { id: "core/files.diff-scope", titleKey: "settings-ui-layout.item_ws_diff_scope", descKey: "settings-ui-layout.item_ws_diff_scope_desc", icon: "filter", defaultVisibility: "pinned" },
      { id: "core/files.diff-view", titleKey: "settings-ui-layout.item_ws_diff_view", descKey: "settings-ui-layout.item_ws_diff_view_desc", icon: "list", defaultVisibility: "pinned" },
      { id: "core/files.review-commit", titleKey: "settings-ui-layout.item_ws_review_commit", descKey: "settings-ui-layout.item_ws_review_commit_desc", icon: "commit", defaultVisibility: "pinned" },
      { id: "core/files.worktree-menu", titleKey: "settings-ui-layout.item_ws_worktree_menu", descKey: "settings-ui-layout.item_ws_worktree_menu_desc", icon: "branch", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/files.preview-toolbar",
    domain: "workspace",
    scene: "files",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_file_toolbar",
    descKey: "settings-ui-layout.slot_file_toolbar_desc",
    icon: "file",
    clients: ["web", "ios", "android", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_file_toolbar_default", descKey: "settings-ui-layout.variant_file_toolbar_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_file_toolbar_compact", descKey: "settings-ui-layout.variant_file_toolbar_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/files.view-mode", titleKey: "settings-ui-layout.item_file_view_mode", descKey: "settings-ui-layout.item_file_view_mode_desc", icon: "code", defaultVisibility: "pinned" },
      { id: "core/files.edit", titleKey: "settings-ui-layout.item_file_edit", descKey: "settings-ui-layout.item_file_edit_desc", icon: "pencil", defaultVisibility: "pinned" },
      { id: "core/files.review-comments", titleKey: "settings-ui-layout.item_file_comments", descKey: "settings-ui-layout.item_file_comments_desc", icon: "chat", defaultVisibility: "pinned" },
      { id: "core/files.publish-review", titleKey: "settings-ui-layout.item_file_publish_review", descKey: "settings-ui-layout.item_file_publish_review_desc", icon: "share", defaultVisibility: "more" },
      { id: "core/files.preview-reload", titleKey: "settings-ui-layout.item_file_reload", descKey: "settings-ui-layout.item_file_reload_desc", icon: "retry", defaultVisibility: "more" },
      { id: "core/files.preview-history", titleKey: "settings-ui-layout.item_file_history", descKey: "settings-ui-layout.item_file_history_desc", icon: "history", defaultVisibility: "more" },
      { id: "core/files.preview-port", titleKey: "settings-ui-layout.item_file_preview_port", descKey: "settings-ui-layout.item_file_preview_port_desc", icon: "web", defaultVisibility: "pinned" },
      { id: "core/files.archive-entry-download", titleKey: "settings-ui-layout.item_file_archive_download", descKey: "settings-ui-layout.item_file_archive_download_desc", icon: "download", defaultVisibility: "pinned" },
      { id: "core/files.archive-filter", titleKey: "settings-ui-layout.item_file_archive_filter", descKey: "settings-ui-layout.item_file_archive_filter_desc", icon: "filter", defaultVisibility: "pinned" },
    ],
  },
  {
    id: "core/files.preview",
    domain: "workspace",
    scene: "files",
    containerKind: "content_surface",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_file_preview",
    descKey: "settings-ui-layout.slot_file_preview_desc",
    icon: "read",
    clients: ["web", "ios", "android", "macos"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_preview_native", descKey: "settings-ui-layout.variant_preview_native_desc", thumb: "standard" },
      { id: "outline", titleKey: "settings-ui-layout.variant_preview_outline", descKey: "settings-ui-layout.variant_preview_outline_desc", thumb: "compact" },
      { id: "enhanced", titleKey: "settings-ui-layout.variant_preview_enhanced", descKey: "settings-ui-layout.variant_preview_enhanced_desc", thumb: "enhanced" },
    ],
    items: [],
  },
  {
    id: "core/terminal.history-and-pane-actions",
    domain: "workspace",
    scene: "terminal",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_terminal_actions",
    descKey: "settings-ui-layout.slot_terminal_actions_desc",
    icon: "terminal",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_terminal_default", descKey: "settings-ui-layout.variant_terminal_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_terminal_compact", descKey: "settings-ui-layout.variant_terminal_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/terminal.new", titleKey: "settings-ui-layout.item_term_new", descKey: "settings-ui-layout.item_term_new_desc", icon: "plus", defaultVisibility: "pinned" },
      { id: "core/terminal.history", titleKey: "settings-ui-layout.item_term_history", descKey: "settings-ui-layout.item_term_history_desc", icon: "history", defaultVisibility: "pinned" },
      { id: "core/terminal.rename-tab", titleKey: "settings-ui-layout.item_term_rename_tab", descKey: "settings-ui-layout.item_term_rename_tab_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/terminal.close-tab", titleKey: "settings-ui-layout.item_term_close_tab", descKey: "settings-ui-layout.item_term_close_tab_desc", icon: "x", defaultVisibility: "more" },
      { id: "core/terminal.shortcuts", titleKey: "settings-ui-layout.item_term_shortcuts", descKey: "settings-ui-layout.item_term_shortcuts_desc", icon: "bolt", defaultVisibility: "pinned" },
      { id: "core/terminal.wrap", titleKey: "settings-ui-layout.item_term_wrap", descKey: "settings-ui-layout.item_term_wrap_desc", icon: "wrap", defaultVisibility: "more" },
      { id: "core/terminal.files", titleKey: "settings-ui-layout.item_term_files", descKey: "settings-ui-layout.item_term_files_desc", icon: "folder", defaultVisibility: "more" },
      { id: "core/terminal.settings", titleKey: "settings-ui-layout.item_term_settings", descKey: "settings-ui-layout.item_term_settings_desc", icon: "gear", defaultVisibility: "more" },
      { id: "core/terminal.reconnect", titleKey: "settings-ui-layout.item_term_reconnect", descKey: "settings-ui-layout.item_term_reconnect_desc", icon: "retry", defaultVisibility: "more" },
      { id: "core/terminal.pane-actions", titleKey: "settings-ui-layout.item_term_pane_actions", descKey: "settings-ui-layout.item_term_pane_actions_desc", icon: "window", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/inbox.list-toolbar",
    domain: "workspace",
    scene: "inbox",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_inbox_toolbar",
    descKey: "settings-ui-layout.slot_inbox_toolbar_desc",
    icon: "inbox",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_inbox_default", descKey: "settings-ui-layout.variant_inbox_default_desc", thumb: "standard" },
      { id: "compact", titleKey: "settings-ui-layout.variant_inbox_compact", descKey: "settings-ui-layout.variant_inbox_compact_desc", thumb: "compact" },
    ],
    items: [
      { id: "core/inbox.filters", titleKey: "settings-ui-layout.item_inbox_filters", descKey: "settings-ui-layout.item_inbox_filters_desc", icon: "filter", defaultVisibility: "pinned" },
      { id: "core/inbox.search", titleKey: "settings-ui-layout.item_inbox_search", descKey: "settings-ui-layout.item_inbox_search_desc", icon: "search", defaultVisibility: "pinned" },
      { id: "core/inbox.folders", titleKey: "settings-ui-layout.item_inbox_folders", descKey: "settings-ui-layout.item_inbox_folders_desc", icon: "folder", defaultVisibility: "pinned" },
      { id: "core/inbox.source-scopes", titleKey: "settings-ui-layout.item_inbox_sources", descKey: "settings-ui-layout.item_inbox_sources_desc", icon: "layers", defaultVisibility: "pinned", management: { labelKey: "settings-ui-layout.link_notifications", route: { category: "notifications" } } },
      { id: "core/inbox.history", titleKey: "settings-ui-layout.item_inbox_history", descKey: "settings-ui-layout.item_inbox_history_desc", icon: "history", defaultVisibility: "pinned" },
      { id: "core/inbox.history-refresh", titleKey: "settings-ui-layout.item_inbox_history_refresh", descKey: "settings-ui-layout.item_inbox_history_refresh_desc", icon: "retry", defaultVisibility: "pinned" },
      { id: "core/inbox.selection-actions", titleKey: "settings-ui-layout.item_inbox_selection_actions", descKey: "settings-ui-layout.item_inbox_selection_actions_desc", icon: "checklist", defaultVisibility: "pinned" },
      {
        id: "protected/inbox.cleanup",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_inbox_cleanup_reason",
        titleKey: "settings-ui-layout.item_inbox_cleanup",
        descKey: "settings-ui-layout.item_inbox_cleanup_desc",
        icon: "check",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/inbox.detail-toolbar",
    domain: "workspace",
    scene: "inbox",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_inbox_detail_toolbar",
    descKey: "settings-ui-layout.slot_inbox_detail_toolbar_desc",
    icon: "mail",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_inbox_detail_default", descKey: "settings-ui-layout.variant_inbox_detail_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/inbox.link-task", titleKey: "settings-ui-layout.item_inbox_link_task", descKey: "settings-ui-layout.item_inbox_link_task_desc", icon: "link", defaultVisibility: "pinned", compactVisibility: "more" },
      { id: "core/inbox.create-todo", titleKey: "settings-ui-layout.item_inbox_create_todo", descKey: "settings-ui-layout.item_inbox_create_todo_desc", icon: "todo", defaultVisibility: "pinned", compactVisibility: "more" },
      { id: "core/inbox.open-source", titleKey: "settings-ui-layout.item_inbox_open_source", descKey: "settings-ui-layout.item_inbox_open_source_desc", icon: "external", defaultVisibility: "more" },
      { id: "core/inbox.hand-off", titleKey: "settings-ui-layout.item_inbox_hand_off", descKey: "settings-ui-layout.item_inbox_hand_off_desc", icon: "hand", defaultVisibility: "more" },
      { id: "core/inbox.detail-status", titleKey: "settings-ui-layout.item_inbox_detail_status", descKey: "settings-ui-layout.item_inbox_detail_status_desc", icon: "flag", defaultVisibility: "pinned" },
      { id: "core/inbox.reply-quote", titleKey: "settings-ui-layout.item_inbox_reply_quote", descKey: "settings-ui-layout.item_inbox_reply_quote_desc", icon: "quote", defaultVisibility: "pinned" },
      { id: "core/inbox.handoff-images", titleKey: "settings-ui-layout.item_inbox_handoff_images", descKey: "settings-ui-layout.item_inbox_handoff_images_desc", icon: "clip", defaultVisibility: "hidden" },
      {
        id: "protected/inbox.reply-delivery",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_inbox_reply_reason",
        titleKey: "settings-ui-layout.item_inbox_reply_delivery",
        descKey: "settings-ui-layout.item_inbox_reply_delivery_desc",
        icon: "send",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/overview.header",
    domain: "workspace",
    scene: "overview",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_overview_header",
    descKey: "settings-ui-layout.slot_overview_header_desc",
    icon: "grid",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_overview_default", descKey: "settings-ui-layout.variant_overview_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/overview.follow-all", titleKey: "settings-ui-layout.item_overview_follow_all", descKey: "settings-ui-layout.item_overview_follow_all_desc", icon: "eye", defaultVisibility: "pinned" },
      {
        id: "protected/overview.arrange",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_overview_arrange_reason",
        titleKey: "settings-ui-layout.item_overview_arrange",
        descKey: "settings-ui-layout.item_overview_arrange_desc",
        icon: "sliders",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/tasks.board-toolbar",
    domain: "workspace",
    scene: "tasks",
    containerKind: "ordered_pinned",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_tasks_board_toolbar",
    descKey: "settings-ui-layout.slot_tasks_board_toolbar_desc",
    icon: "todo",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_tasks_board_default", descKey: "settings-ui-layout.variant_tasks_board_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/tasks.board-find", titleKey: "settings-ui-layout.item_tasks_board_find", descKey: "settings-ui-layout.item_tasks_board_find_desc", icon: "search", defaultVisibility: "pinned" },
      { id: "core/tasks.open-detail", titleKey: "settings-ui-layout.item_tasks_open_detail", descKey: "settings-ui-layout.item_tasks_open_detail_desc", icon: "external", defaultVisibility: "pinned" },
    ],
  },
  {
    id: "core/tasks.detail-toolbar",
    domain: "workspace",
    scene: "tasks",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_tasks_detail_toolbar",
    descKey: "settings-ui-layout.slot_tasks_detail_toolbar_desc",
    icon: "checklist",
    clients: ["web", "ios", "android", "harmony"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_tasks_detail_default", descKey: "settings-ui-layout.variant_tasks_detail_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/tasks.split", titleKey: "settings-ui-layout.item_tasks_split", descKey: "settings-ui-layout.item_tasks_split_desc", icon: "branch", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.merge", titleKey: "settings-ui-layout.item_tasks_merge", descKey: "settings-ui-layout.item_tasks_merge_desc", icon: "merge", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.parent", titleKey: "settings-ui-layout.item_tasks_parent", descKey: "settings-ui-layout.item_tasks_parent_desc", icon: "layers", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.subtask", titleKey: "settings-ui-layout.item_tasks_subtask", descKey: "settings-ui-layout.item_tasks_subtask_desc", icon: "plus", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.trace", titleKey: "settings-ui-layout.item_tasks_trace", descKey: "settings-ui-layout.item_tasks_trace_desc", icon: "git", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.add-gate", titleKey: "settings-ui-layout.item_tasks_add_gate", descKey: "settings-ui-layout.item_tasks_add_gate_desc", icon: "link", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.add-decision", titleKey: "settings-ui-layout.item_tasks_add_decision", descKey: "settings-ui-layout.item_tasks_add_decision_desc", icon: "plus", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.external-run", titleKey: "settings-ui-layout.item_tasks_external_run", descKey: "settings-ui-layout.item_tasks_external_run_desc", icon: "external", defaultVisibility: "hidden", releasedVisibility: "more" },
      { id: "core/tasks.done-check", titleKey: "settings-ui-layout.item_tasks_done_check", descKey: "settings-ui-layout.item_tasks_done_check_desc", icon: "check", defaultVisibility: "more" },
      { id: "core/tasks.quiet", titleKey: "settings-ui-layout.item_tasks_quiet", descKey: "settings-ui-layout.item_tasks_quiet_desc", icon: "bellOff", defaultVisibility: "more" },
      { id: "core/tasks.refresh", titleKey: "settings-ui-layout.item_tasks_refresh", descKey: "settings-ui-layout.item_tasks_refresh_desc", icon: "retry", defaultVisibility: "more" },
      { id: "core/tasks.delete", titleKey: "settings-ui-layout.item_tasks_delete", descKey: "settings-ui-layout.item_tasks_delete_desc", icon: "trash", defaultVisibility: "more" },
      { id: "core/tasks.open-deliverables", titleKey: "settings-ui-layout.item_tasks_open_deliverables", descKey: "settings-ui-layout.item_tasks_open_deliverables_desc", icon: "file", defaultVisibility: "pinned" },
      { id: "core/tasks.handoff", titleKey: "settings-ui-layout.item_tasks_handoff", descKey: "settings-ui-layout.item_tasks_handoff_desc", icon: "hand", defaultVisibility: "pinned" },
      { id: "core/tasks.watch-info", titleKey: "settings-ui-layout.item_tasks_watch_info", descKey: "settings-ui-layout.item_tasks_watch_info_desc", icon: "eye", defaultVisibility: "pinned" },
      { id: "core/tasks.role-pipeline", titleKey: "settings-ui-layout.item_tasks_role_pipeline", descKey: "settings-ui-layout.item_tasks_role_pipeline_desc", icon: "workflow", defaultVisibility: "hidden" },
      {
        id: "protected/tasks.toggle-done",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_tasks_done_reason",
        titleKey: "settings-ui-layout.item_tasks_toggle_done",
        descKey: "settings-ui-layout.item_tasks_toggle_done_desc",
        icon: "check",
        defaultVisibility: "pinned",
      },
    ],
  },
  {
    id: "core/schedules.automation-toolbar",
    domain: "workspace",
    scene: "schedules",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_schedules_toolbar",
    descKey: "settings-ui-layout.slot_schedules_toolbar_desc",
    icon: "clock",
    clients: ["web"],
    variants: [],
    items: [
      {
        id: "core/schedules.new-routine",
        titleKey: "settings-ui-layout.item_schedules_new_routine",
        descKey: "settings-ui-layout.item_schedules_new_routine_desc",
        icon: "plus",
        defaultVisibility: "pinned",
        management: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
      },
      { id: "core/schedules.run-routine", titleKey: "settings-ui-layout.item_schedules_run_routine", descKey: "settings-ui-layout.item_schedules_run_routine_desc", icon: "play", defaultVisibility: "more" },
      { id: "core/schedules.skip-next", titleKey: "settings-ui-layout.item_schedules_skip_next", descKey: "settings-ui-layout.item_schedules_skip_next_desc", icon: "clock", defaultVisibility: "more" },
      { id: "core/schedules.edit-routine", titleKey: "settings-ui-layout.item_schedules_edit_routine", descKey: "settings-ui-layout.item_schedules_edit_routine_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/schedules.delete-routine", titleKey: "settings-ui-layout.item_schedules_delete_routine", descKey: "settings-ui-layout.item_schedules_delete_routine_desc", icon: "trash", defaultVisibility: "more" },
      { id: "core/schedules.remove-watch", titleKey: "settings-ui-layout.item_schedules_remove_watch", descKey: "settings-ui-layout.item_schedules_remove_watch_desc", icon: "trash", defaultVisibility: "pinned" },
      { id: "core/schedules.refresh-subscriptions", titleKey: "settings-ui-layout.item_schedules_refresh_subscriptions", descKey: "settings-ui-layout.item_schedules_refresh_subscriptions_desc", icon: "retry", defaultVisibility: "pinned" },
      { id: "core/schedules.filter-sources", titleKey: "settings-ui-layout.item_schedules_filter_sources", descKey: "settings-ui-layout.item_schedules_filter_sources_desc", icon: "filter", defaultVisibility: "pinned" },
      {
        // The Automation settings row owning the task-outcomes switch; one row is one
        // hidden-by-default entry, pinned explicitly in this same Automation scene.
        id: "core/schedules.usage-task-outcomes",
        titleKey: "settings-ui-layout.item_schedules_usage_task_outcomes",
        descKey: "settings-ui-layout.item_schedules_usage_task_outcomes_desc",
        icon: "gauge",
        defaultVisibility: "hidden",
        management: { labelKey: "settings-ui-layout.link_automation", route: { category: "automation" } },
      },
    ],
  },
  {
    id: "core/devices.actions",
    domain: "workspace",
    scene: "devices",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_devices_actions",
    descKey: "settings-ui-layout.slot_devices_actions_desc",
    icon: "machine",
    clients: ["web"],
    variants: [],
    items: [
      { id: "core/devices.view-mode", titleKey: "settings-ui-layout.item_devices_view_mode", descKey: "settings-ui-layout.item_devices_view_mode_desc", icon: "layers", defaultVisibility: "pinned" },
      { id: "core/devices.load-definition", titleKey: "settings-ui-layout.item_devices_load_definition", descKey: "settings-ui-layout.item_devices_load_definition_desc", icon: "info", defaultVisibility: "pinned" },
      { id: "core/devices.add-computer", titleKey: "settings-ui-layout.item_devices_add_computer", descKey: "settings-ui-layout.item_devices_add_computer_desc", icon: "plus", defaultVisibility: "pinned" },
      { id: "core/devices.copy-setup", titleKey: "settings-ui-layout.item_devices_copy_setup", descKey: "settings-ui-layout.item_devices_copy_setup_desc", icon: "copy", defaultVisibility: "pinned" },
      { id: "core/devices.share-setup", titleKey: "settings-ui-layout.item_devices_share_setup", descKey: "settings-ui-layout.item_devices_share_setup_desc", icon: "send", defaultVisibility: "pinned" },
      { id: "core/devices.connection-details", titleKey: "settings-ui-layout.item_devices_connection_details", descKey: "settings-ui-layout.item_devices_connection_details_desc", icon: "activity", defaultVisibility: "pinned" },
      {
        id: "core/devices.paired-devices",
        titleKey: "settings-ui-layout.item_devices_paired_devices",
        descKey: "settings-ui-layout.item_devices_paired_devices_desc",
        icon: "phone",
        defaultVisibility: "pinned",
        management: registryLink("core/devices.paired-devices", { labelKey: "settings-ui-layout.link_devices" }),
      },
    ],
  },
  {
    id: "core/projects.spaces-actions",
    domain: "workspace",
    scene: "spaces",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_spaces_actions",
    descKey: "settings-ui-layout.slot_spaces_actions_desc",
    icon: "layers",
    clients: ["web"],
    variants: [],
    items: [
      { id: "core/projects.space-history", titleKey: "settings-ui-layout.item_spaces_history", descKey: "settings-ui-layout.item_spaces_history_desc", icon: "clock", defaultVisibility: "pinned" },
      { id: "core/projects.space-new-chat", titleKey: "settings-ui-layout.item_spaces_new_chat", descKey: "settings-ui-layout.item_spaces_new_chat_desc", icon: "compose", defaultVisibility: "pinned" },
      { id: "core/projects.space-refresh", titleKey: "settings-ui-layout.item_spaces_refresh", descKey: "settings-ui-layout.item_spaces_refresh_desc", icon: "retry", defaultVisibility: "pinned" },
      { id: "core/projects.space-pin", titleKey: "settings-ui-layout.item_spaces_pin", descKey: "settings-ui-layout.item_spaces_pin_desc", icon: "pin", defaultVisibility: "more" },
      { id: "core/projects.space-mute", titleKey: "settings-ui-layout.item_spaces_mute", descKey: "settings-ui-layout.item_spaces_mute_desc", icon: "bellOff", defaultVisibility: "more" },
      { id: "core/projects.space-edit-readme", titleKey: "settings-ui-layout.item_spaces_edit_readme", descKey: "settings-ui-layout.item_spaces_edit_readme_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/projects.space-archive", titleKey: "settings-ui-layout.item_spaces_archive", descKey: "settings-ui-layout.item_spaces_archive_desc", icon: "archive", defaultVisibility: "more" },
      { id: "core/projects.space-link-todo", titleKey: "settings-ui-layout.item_spaces_link_todo", descKey: "settings-ui-layout.item_spaces_link_todo_desc", icon: "todo", defaultVisibility: "pinned" },
      { id: "core/projects.space-unlink-todo", titleKey: "settings-ui-layout.item_spaces_unlink_todo", descKey: "settings-ui-layout.item_spaces_unlink_todo_desc", icon: "x", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/web-and-document-preview.toolbar",
    domain: "workspace",
    scene: "web_preview",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_web_preview_toolbar",
    descKey: "settings-ui-layout.slot_web_preview_toolbar_desc",
    icon: "web",
    clients: ["web"],
    variants: [],
    items: [
      { id: "core/web-and-document-preview.copy-link", titleKey: "settings-ui-layout.item_web_preview_copy_link", descKey: "settings-ui-layout.item_web_preview_copy_link_desc", icon: "link", defaultVisibility: "more" },
      { id: "core/web-and-document-preview.open-tab", titleKey: "settings-ui-layout.item_web_preview_open_tab", descKey: "settings-ui-layout.item_web_preview_open_tab_desc", icon: "external", defaultVisibility: "pinned" },
    ],
  },

  // ── Agents & Workspaces ────────────────────────────────
  {
    id: "core/agents.directory-actions",
    domain: "agents",
    scene: "agents",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_agents_directory",
    descKey: "settings-ui-layout.slot_agents_directory_desc",
    icon: "agent",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_agents_default", descKey: "settings-ui-layout.variant_agents_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/agents.directory-search", titleKey: "settings-ui-layout.item_agents_dir_search", descKey: "settings-ui-layout.item_agents_dir_search_desc", icon: "search", defaultVisibility: "pinned" },
      { id: "core/agents.directory-filters", titleKey: "settings-ui-layout.item_agents_dir_filters", descKey: "settings-ui-layout.item_agents_dir_filters_desc", icon: "filter", defaultVisibility: "pinned" },
      { id: "core/agents.directory-grouping", titleKey: "settings-ui-layout.item_agents_dir_grouping", descKey: "settings-ui-layout.item_agents_dir_grouping_desc", icon: "layers", defaultVisibility: "pinned" },
      { id: "core/agents.directory-sort", titleKey: "settings-ui-layout.item_agents_dir_sort", descKey: "settings-ui-layout.item_agents_dir_sort_desc", icon: "flag", defaultVisibility: "pinned" },
      { id: "core/agents.directory-style", titleKey: "settings-ui-layout.item_agents_dir_style", descKey: "settings-ui-layout.item_agents_dir_style_desc", icon: "sliders", defaultVisibility: "more" },
      { id: "core/agents.directory-new-agent", titleKey: "settings-ui-layout.item_agents_dir_new_agent", descKey: "settings-ui-layout.item_agents_dir_new_agent_desc", icon: "plus", defaultVisibility: "pinned", compactVisibility: "more" },
      { id: "core/agents.directory-new-terminal", titleKey: "settings-ui-layout.item_agents_dir_new_terminal", descKey: "settings-ui-layout.item_agents_dir_new_terminal_desc", icon: "terminal", defaultVisibility: "more" },
      { id: "core/agents.directory-shell", titleKey: "settings-ui-layout.item_agents_dir_shell", descKey: "settings-ui-layout.item_agents_dir_shell_desc", icon: "list", defaultVisibility: "more" },
      { id: "core/agents.directory-terminal-history", titleKey: "settings-ui-layout.item_agents_dir_terminal_history", descKey: "settings-ui-layout.item_agents_dir_terminal_history_desc", icon: "history", defaultVisibility: "pinned" },
      { id: "core/agents.directory-new-in-group", titleKey: "settings-ui-layout.item_agents_dir_new_in_group", descKey: "settings-ui-layout.item_agents_dir_new_in_group_desc", icon: "plus", defaultVisibility: "pinned" },
      { id: "core/agents.directory-group-actions", titleKey: "settings-ui-layout.item_agents_dir_group_actions", descKey: "settings-ui-layout.item_agents_dir_group_actions_desc", icon: "more", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/agents.row-menu",
    domain: "agents",
    scene: "agents",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_agents_row_menu",
    descKey: "settings-ui-layout.slot_agents_row_menu_desc",
    icon: "more",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_agents_default", descKey: "settings-ui-layout.variant_agents_default_desc", thumb: "standard" },
    ],
    items: [
      {
        id: "protected/agents.row-stop",
        hostProtected: true,
        protectedReasonKey: "settings-ui-layout.protected_agent_stop_reason",
        titleKey: "settings-ui-layout.item_agents_row_stop",
        descKey: "settings-ui-layout.item_agents_row_stop_desc",
        icon: "stop",
        defaultVisibility: "pinned",
      },
      { id: "core/agents.row-seen", titleKey: "settings-ui-layout.item_agents_row_seen", descKey: "settings-ui-layout.item_agents_row_seen_desc", icon: "check", defaultVisibility: "more" },
      { id: "core/agents.row-promote-unread", titleKey: "settings-ui-layout.item_agents_row_promote_unread", descKey: "settings-ui-layout.item_agents_row_promote_unread_desc", icon: "flag", defaultVisibility: "hidden" },
      { id: "core/agents.row-attach", titleKey: "settings-ui-layout.item_agents_row_attach", descKey: "settings-ui-layout.item_agents_row_attach_desc", icon: "link", defaultVisibility: "more" },
      { id: "core/agents.row-open-spatial", titleKey: "settings-ui-layout.item_agents_row_open_spatial", descKey: "settings-ui-layout.item_agents_row_open_spatial_desc", icon: "external", defaultVisibility: "more" },
      { id: "core/agents.row-open-split", titleKey: "settings-ui-layout.item_agents_row_open_split", descKey: "settings-ui-layout.item_agents_row_open_split_desc", icon: "grid", defaultVisibility: "more" },
      { id: "core/agents.row-pin", titleKey: "settings-ui-layout.item_agents_row_pin", descKey: "settings-ui-layout.item_agents_row_pin_desc", icon: "pin", defaultVisibility: "more" },
      { id: "core/agents.row-rename", titleKey: "settings-ui-layout.item_agents_row_rename", descKey: "settings-ui-layout.item_agents_row_rename_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/agents.row-mute", titleKey: "settings-ui-layout.item_agents_row_mute", descKey: "settings-ui-layout.item_agents_row_mute_desc", icon: "bellOff", defaultVisibility: "more" },
      { id: "core/agents.row-hand-off", titleKey: "settings-ui-layout.item_agents_row_hand_off", descKey: "settings-ui-layout.item_agents_row_hand_off_desc", icon: "spark", defaultVisibility: "more" },
      { id: "core/agents.row-link-todo", titleKey: "settings-ui-layout.item_agents_row_link_todo", descKey: "settings-ui-layout.item_agents_row_link_todo_desc", icon: "todo", defaultVisibility: "more" },
      { id: "core/agents.row-unlink-todo", titleKey: "settings-ui-layout.item_agents_row_unlink_todo", descKey: "settings-ui-layout.item_agents_row_unlink_todo_desc", icon: "x", defaultVisibility: "more" },
      { id: "core/agents.row-move-direction", titleKey: "settings-ui-layout.item_agents_row_move_direction", descKey: "settings-ui-layout.item_agents_row_move_direction_desc", icon: "folder", defaultVisibility: "more" },
      { id: "core/agents.row-copy-folder", titleKey: "settings-ui-layout.item_agents_row_copy_folder", descKey: "settings-ui-layout.item_agents_row_copy_folder_desc", icon: "copy", defaultVisibility: "more" },
      { id: "core/agents.row-copy-resume", titleKey: "settings-ui-layout.item_agents_row_copy_resume", descKey: "settings-ui-layout.item_agents_row_copy_resume_desc", icon: "terminal", defaultVisibility: "more" },
      { id: "core/agents.row-archive", titleKey: "settings-ui-layout.item_agents_row_archive", descKey: "settings-ui-layout.item_agents_row_archive_desc", icon: "archive", defaultVisibility: "more" },
      { id: "core/agents.row-close", titleKey: "settings-ui-layout.item_agents_row_close", descKey: "settings-ui-layout.item_agents_row_close_desc", icon: "x", defaultVisibility: "more" },
      { id: "core/agents.row-delete", titleKey: "settings-ui-layout.item_agents_row_delete", descKey: "settings-ui-layout.item_agents_row_delete_desc", icon: "trash", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/agents.worktree-actions",
    domain: "agents",
    scene: "agents",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_agents_worktree",
    descKey: "settings-ui-layout.slot_agents_worktree_desc",
    icon: "git",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_agents_default", descKey: "settings-ui-layout.variant_agents_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/agents.worktree-open", titleKey: "settings-ui-layout.item_agents_wt_open", descKey: "settings-ui-layout.item_agents_wt_open_desc", icon: "folder", defaultVisibility: "more" },
      { id: "core/agents.worktree-new-agent", titleKey: "settings-ui-layout.item_agents_wt_new_agent", descKey: "settings-ui-layout.item_agents_wt_new_agent_desc", icon: "agent", defaultVisibility: "more" },
      { id: "core/agents.worktree-new-child", titleKey: "settings-ui-layout.item_agents_wt_new_child", descKey: "settings-ui-layout.item_agents_wt_new_child_desc", icon: "branch", defaultVisibility: "more" },
      { id: "core/agents.worktree-rename", titleKey: "settings-ui-layout.item_agents_wt_rename", descKey: "settings-ui-layout.item_agents_wt_rename_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/agents.worktree-copy-name", titleKey: "settings-ui-layout.item_agents_wt_copy_name", descKey: "settings-ui-layout.item_agents_wt_copy_name_desc", icon: "copy", defaultVisibility: "more" },
      { id: "core/agents.worktree-copy-path", titleKey: "settings-ui-layout.item_agents_wt_copy_path", descKey: "settings-ui-layout.item_agents_wt_copy_path_desc", icon: "copy", defaultVisibility: "more" },
      { id: "core/agents.worktree-parent", titleKey: "settings-ui-layout.item_agents_wt_parent", descKey: "settings-ui-layout.item_agents_wt_parent_desc", icon: "folder", defaultVisibility: "more" },
      { id: "core/agents.worktree-close", titleKey: "settings-ui-layout.item_agents_wt_close", descKey: "settings-ui-layout.item_agents_wt_close_desc", icon: "x", defaultVisibility: "more" },
      { id: "core/agents.worktree-delete", titleKey: "settings-ui-layout.item_agents_wt_delete", descKey: "settings-ui-layout.item_agents_wt_delete_desc", icon: "trash", defaultVisibility: "more" },
      { id: "core/agents.worktree-close-space", titleKey: "settings-ui-layout.item_agents_wt_close_space", descKey: "settings-ui-layout.item_agents_wt_close_space_desc", icon: "x", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/agents.history-actions",
    domain: "agents",
    scene: "agents",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_agents_history",
    descKey: "settings-ui-layout.slot_agents_history_desc",
    icon: "history",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_agents_default", descKey: "settings-ui-layout.variant_agents_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/agents.history-filter", titleKey: "settings-ui-layout.item_agents_hist_filter", descKey: "settings-ui-layout.item_agents_hist_filter_desc", icon: "filter", defaultVisibility: "pinned" },
      { id: "core/agents.history-resume", titleKey: "settings-ui-layout.item_agents_hist_resume", descKey: "settings-ui-layout.item_agents_hist_resume_desc", icon: "terminal", defaultVisibility: "pinned" },
      { id: "core/agents.history-refresh", titleKey: "settings-ui-layout.item_agents_hist_refresh", descKey: "settings-ui-layout.item_agents_hist_refresh_desc", icon: "retry", defaultVisibility: "pinned" },
      { id: "core/agents.history-restore", titleKey: "settings-ui-layout.item_agents_hist_restore", descKey: "settings-ui-layout.item_agents_hist_restore_desc", icon: "undo", defaultVisibility: "pinned" },
      { id: "core/agents.history-compare-runs", titleKey: "settings-ui-layout.item_agents_hist_compare", descKey: "settings-ui-layout.item_agents_hist_compare_desc", icon: "fileDiff", defaultVisibility: "more" },
    ],
  },
  {
    id: "core/agents.workspace-board-toolbar",
    domain: "agents",
    scene: "agents",
    containerKind: "ordered_with_more",
    owner: "ui_placements",
    titleKey: "settings-ui-layout.slot_agents_board",
    descKey: "settings-ui-layout.slot_agents_board_desc",
    icon: "grid",
    clients: ["web"],
    variants: [
      { id: "default", titleKey: "settings-ui-layout.variant_agents_default", descKey: "settings-ui-layout.variant_agents_default_desc", thumb: "standard" },
    ],
    items: [
      { id: "core/agents.board-select", titleKey: "settings-ui-layout.item_agents_board_select", descKey: "settings-ui-layout.item_agents_board_select_desc", icon: "check", defaultVisibility: "pinned" },
      { id: "core/agents.board-move", titleKey: "settings-ui-layout.item_agents_board_move", descKey: "settings-ui-layout.item_agents_board_move_desc", icon: "layers", defaultVisibility: "more" },
      { id: "core/agents.board-pin", titleKey: "settings-ui-layout.item_agents_board_pin", descKey: "settings-ui-layout.item_agents_board_pin_desc", icon: "pin", defaultVisibility: "more" },
      { id: "core/agents.board-rename", titleKey: "settings-ui-layout.item_agents_board_rename", descKey: "settings-ui-layout.item_agents_board_rename_desc", icon: "pencil", defaultVisibility: "more" },
      { id: "core/agents.board-reorder", titleKey: "settings-ui-layout.item_agents_board_reorder", descKey: "settings-ui-layout.item_agents_board_reorder_desc", icon: "arrowUp", defaultVisibility: "more" },
    ],
  },
];

const REGION_BY_ID = new Map<string, WorkbenchRegionDef>(WORKBENCH_REGIONS.map((r) => [r.id, r]));
const ITEM_LOOKUP = new Map<string, { region: WorkbenchRegionDef; item: WorkbenchItemDef }>();

for (const region of WORKBENCH_REGIONS) {
  for (const item of region.items) {
    ITEM_LOOKUP.set(item.id, { region, item });
  }
}

export function getWorkbenchRegion(id: string): WorkbenchRegionDef | undefined {
  return REGION_BY_ID.get(id);
}

export function getWorkbenchItem(id: string): { region: WorkbenchRegionDef; item: WorkbenchItemDef } | undefined {
  return ITEM_LOOKUP.get(id);
}
