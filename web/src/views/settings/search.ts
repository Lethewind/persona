import { agentApprovalModeTitle, CODING_AGENT_PERMISSION_ANCHOR, ROLE_PERMISSIONS_ANCHOR } from "../../lib/agent-permission-copy";
import { isDesktopApp } from "../../lib/desktop-runtime";
import { mailReading } from "../../lib/mail";
import { MEMORY_QUALITY_KEYS } from "../../lib/memory-quality";
import { REPLY_HIGHLIGHTS } from "../../ui/look";
import { catalogSnapshot, currentLanguage, t } from "../../i18n";
import { commandLabel } from "../../lib/shortcut-labels";
import { SHORTCUTS as STRUCTURAL_SHORTCUTS } from "../../lib/shortcuts";
import { LOCAL_SHORTCUTS as STRUCTURAL_LOCAL_SHORTCUTS } from "../../lib/shortcuts-edit";
import { enabledSettingsSearch } from "../../core/module-settings";
import { registeredModules } from "../../core/module-host";
import { integrationSearchGroups, integrationSearchKeywords } from "./integrations-registration";
import { isLegacyIntegrationTab } from "../../lib/deep-links";
import { HOME_FEATURE } from "../../lib/shell-entry";
import { tabInfo, TABS, type Tab } from "./nav";
import { resolveNamedSettingsLocation, type NamedFeatureSettingsTargetId } from "../../lib/settings/feature-targets";
import type { FeatureDecision } from "../../lib/types";

// ── search ──────────────────────────────────────────────

/** A group (or a models/agents section), or one setting's row, inside a page that the search box can jump to. */
export interface SearchGroup {
  tab: Tab;
  /** The group's heading or the row's label, as the page shows it ("A › B" for a row inside a named part of the page). */
  group: string;
  /** The `data-settings-group` marker of a Group, the `data-settings-row` marker of a row, or the element id of a
   *  models/agents section. A row a page draws only sometimes is found by its group, which is always there. */
  anchor: string;
  /** More words it is found by (the choices a row offers, the rows only shown once it is on), never shown. */
  hint?: string;
  /** Optional item sub-route to open when selecting this search result. */
  sub?: string;
  /** Optional named advanced settings destination for a windowed Labs trial (lib/settings/feature-targets.ts). */
  target?: NamedFeatureSettingsTargetId;
}

const path = (...parts: string[]) => parts.join(" › ");
const words = (...parts: string[]) => parts.join(" / ");

// Each agent's own settings the node lists by their catalog names (lib/agent-settings.ts settingTitle), found in that
// agent's section of Agents.
const AGENT_SETTINGS: { name: string; anchor: string; keys: string[] }[] = [
  { name: "Claude Code", anchor: "settings-claude", keys: ["effortLevel", "alwaysThinkingEnabled", "awaySummaryEnabled", "language", "promptSuggestionEnabled", "spinnerTipsEnabled", "prefersReducedMotion", "autoUpdatesChannel"] },
  { name: "Codex", anchor: "settings-codex", keys: ["model", "model_reasoning_effort", "service_tier", "model_reasoning_summary", "model_verbosity", "approval_policy", "sandbox_mode", "hide_agent_reasoning", "show_raw_agent_reasoning"] },
  { name: "Antigravity", anchor: "settings-agy", keys: ["model", "orchestrator.planner", "orchestrator.executor", "agentMode"] },
  { name: "Grok", anchor: "settings-grok", keys: ["models.default", "models.default_reasoning_effort", "ui.permission_mode", "ui.yolo", "ui.compact_mode"] },
];

/** Builds the curated static index in the active language so dynamic language switches refresh every label and hint. */
function buildSharedIndex(desktop: boolean): SearchGroup[] {
  return [
  // General
  { tab: "general", group: t("settings-nav.tab_general"), anchor: "general-basics" },
  { tab: "general", group: t("language.label"), anchor: "language" },
  { tab: "general", group: t("language.account_label"), anchor: "account-language" },
  { tab: "general", group: t("settings.reply_motion"), hint: t("settings.reply_motion_hint"), anchor: "reply-motion" },
  { tab: "general", group: t("settings.starred_messages"), hint: t("settings.starred_messages_hint"), anchor: "starred-messages" },
  { tab: "general", group: t("ui-look.recent_chats"), hint: t("ui-look.recent_chats_hint"), anchor: "recent-chats" },
  { tab: "general", group: t("ui-look.sidebar_usage"), hint: t("ui-look.sidebar_usage_hint"), anchor: "sidebar-usage" },
  { tab: "general", group: t("ui-look.sidebar_usage_alert"), hint: t("ui-look.sidebar_usage_alert_hint"), anchor: "sidebar-usage-alert" },
  { tab: "general", group: t("usage.title"), hint: t("usage.settings_hint"), anchor: "usage" },
  { tab: "general", group: t("settings.needs_you_auto_open"), hint: t("settings.needs_you_auto_open_hint"), anchor: "needs-you-auto-open" },
  { tab: "general", group: t("settings.main_chat_return_position"), hint: words(t("settings.main_chat_return_position_hint"), t("settings.main_chat_return_latest"), t("settings.main_chat_return_restore")), anchor: "main-chat-return-position" },
  { tab: "general", group: t("settings.start_page"), anchor: "start-page" },
  { tab: "general", group: t("settings.start_page_open_on"), hint: words(t("settings.start_page_new_chat"), t("settings.start_page_main")), anchor: "open-on" },
  { tab: "general", group: t("settings-templates.title"), hint: words(t("settings-templates.default_name"), t("settings-templates.import")), anchor: "templates" },
  { tab: "general", group: t("settings.sidebar_pages"), anchor: "sidebar-pages" },
  { tab: "general", group: t("settings-devmode.title"), hint: words(t("settings-devmode.hint"), t("settings-devmode.recorded"), t("settings-devmode.export")), anchor: "developing-persona" },
  // Appearance
  { tab: "appearance", group: t("settings.appearance"), anchor: "appearance" },
  { tab: "appearance", group: words(t("settings.theme_light"), t("settings.theme_dark")), hint: words(t("language.system"), t("settings.appearance"), "theme", "light", "dark"), anchor: "theme" },
  { tab: "appearance", group: t("ui-look.tone"), hint: words(t("ui-look.tone_hint"), t("ui-look.tone_light"), t("ui-look.tone_dark")), anchor: "tone" },
  { tab: "appearance", group: t("ui-look.surface_style"), hint: words(t("ui-look.surface_style_hint"), t("ui-look.surface_default"), t("ui-look.surface_liquid_glass"), t("ui-look.glass_translucency")), anchor: "surface-style" },
  { tab: "appearance", group: t("ui-look.glass_translucency"), hint: t("ui-look.glass_translucency_hint"), anchor: "glass-translucency" },
  { tab: "appearance", group: t("ui-look.accent"), hint: t("ui-look.accent_hint"), anchor: "theme-color" },
  { tab: "appearance", group: t("ui-look.reply_highlight"), hint: words(t("ui-look.reply_highlight_hint"), ...REPLY_HIGHLIGHTS.map((v) => t(`ui-look.reply_highlight_${v}`))), anchor: "reply-highlight" },
  { tab: "appearance", group: t("ui-extensionthemepicker.label"), anchor: "extension-theme" },
  { tab: "appearance", group: t("ui-look.typography"), anchor: "typography" },
  { tab: "appearance", group: t("ui-look.text_size"), hint: t("ui-look.text_size_hint"), anchor: "text-size" },
  { tab: "appearance", group: t("ui-look.chat_width"), hint: t("ui-look.chat_width_hint"), anchor: "chat-width" },
  { tab: "appearance", group: t("ui-look.chat_composer_width"), hint: t("ui-look.chat_composer_hint"), anchor: "chat-composer-width" },
  { tab: "appearance", group: t("ui-look.tray_height"), hint: t("ui-look.tray_height_hint"), anchor: "tray-height" },
  { tab: "appearance", group: t("ui-look.font"), hint: words(t("ui-look.font_sans"), t("ui-look.font_mono"), t("ui-look.font_browser")), anchor: "font" },
  { tab: "appearance", group: t("ui-look.icons_and_nav"), anchor: "icons-nav" },
  { tab: "appearance", group: t("ui-look.agent_icon_backdrop"), hint: words(t("ui-look.agent_icon_backdrop_hint"), t("ui-look.agent_icon_backdrop_none"), t("ui-look.agent_icon_backdrop_circle")), anchor: "agent-icon-backdrop" },
  { tab: "appearance", group: t("ui-look.agent_engine_badge"), hint: t("ui-look.agent_engine_badge_hint"), anchor: "agent-engine-badge" },
  { tab: "appearance", group: t("ui-look.sidebar_icons"), hint: words(t("ui-look.sidebar_icons_monochrome"), t("ui-look.sidebar_icons_colored")), anchor: "sidebar-icons" },
  { tab: "appearance", group: t("ui-look.sidebar_conversation_tree"), hint: t("ui-look.sidebar_conversation_tree_hint"), anchor: "sidebar-conversation-tree" },
  { tab: "appearance", group: t("ui-look.directions_order"), hint: words(t("ui-look.directions_order_manual"), t("ui-look.directions_order_recent"), t("ui-look.directions_order_hint")), anchor: "directions-order" },
  {
    tab: "appearance",
    group: t("ui-look.sidebar_time_sort"),
    hint: words(
      t("ui-look.sidebar_time_sort_hint"),
      t("ui-look.sidebar_time_sort_off"),
      t("ui-look.sidebar_time_sort_minute"),
      t("ui-look.sidebar_time_sort_hour"),
      t("ui-look.sidebar_time_sort_day"),
    ),
    anchor: "sidebar-time-sort",
  },
  { tab: "appearance", group: t("ui-look.phone_nav"), hint: words(t("ui-look.phone_nav_switch"), t("ui-look.phone_nav_tabs")), anchor: "phone-nav" },
  { tab: "appearance", group: t("ui-look.turn_loading"), anchor: "turn-loading" },
  { tab: "appearance", group: t("ui-look.turn_loading_icon"), hint: words(t("ui-look.turn_loading_icon_auto"), t("ui-look.turn_loading_icon_persona"), t("ui-look.turn_loading_icon_arc"), t("ui-look.turn_loading_icon_ring"), t("ui-look.turn_loading_icon_grid"), t("ui-look.turn_loading_icon_pulse")), anchor: "turn-loading-icon" },
  { tab: "appearance", group: t("ui-look.turn_loading_surface"), hint: words(t("ui-look.turn_loading_surface_plain"), t("ui-look.turn_loading_surface_capsule"), t("ui-look.turn_loading_surface_glow")), anchor: "turn-loading-surface" },
  { tab: "appearance", group: t("ui-look.assistant_token_speed"), hint: words(t("ui-look.assistant_token_speed_hint"), "tps", "tok/s", "token speed"), anchor: "assistant-token-speed" },
  { tab: "appearance", group: t("ui-look.conversation_topics_bar"), hint: t("ui-look.conversation_topics_bar_hint"), anchor: "conversation-topics-bar" },
  { tab: "appearance", group: t("settings-ui-layout.item_msg_react"), hint: t("settings-ui-layout.item_msg_react_desc"), anchor: "message-reactions" },
  { tab: "appearance", group: t("ui-look.nav_rail_side"), hint: words(t("ui-look.nav_rail_side_right"), t("ui-look.nav_rail_side_left"), t("ui-look.nav_rail_side_hint")), anchor: "nav-rail-side" },
  { tab: "appearance", group: t("settings-v2.appearance_layout_card_row"), hint: words(t("settings-v2.appearance_layout_card_title"), t("settings-v2.appearance_layout_card_hint")), anchor: "interface-layout-entry" },
  { tab: "appearance", group: t("settings-pref-scope.toggle_label"), hint: words(t("settings-pref-scope.title"), t("settings-pref-scope.toggle_hint")), anchor: "preference-scope-toggle" },
  { tab: "appearance", group: t("settings-v2.surfaces_toggle"), hint: words(t("settings-v2.surfaces_title"), t("settings-v2.surfaces_hint")), anchor: "surface-host" },
  {
    tab: "appearance",
    group: t("ui-look.composer_quota_window"),
    hint: words(
      t("ui-look.composer_quota_window_hint"),
      t("ui-look.composer_quota_window_tightest"),
      t("ui-look.composer_quota_window_5h"),
      t("ui-look.composer_quota_window_7d"),
      "5h",
      "7d",
    ),
    anchor: "composer-quota-window",
  },
  // General › Translation (its language and what it translates show once it is on)
  { tab: "general", group: t("settings-nav.tab_translate"), anchor: "settings-translation" },
  { tab: "general", group: t("settings-translationsettings.allow"), anchor: "translate-allow" },
  { tab: "general", group: t("settings-translationsettings.auto"), anchor: "translate-auto" },
  { tab: "general", group: t("settings-translationsettings.model"), anchor: "translate-model" },
  { tab: "general", group: t("settings-translationsettings.reply_display"), hint: words(t("settings-translationsettings.reply_group"), t("chat-messageactions.translation_bilingual"), t("chat-messageactions.translation_only")), anchor: "translate-reply-display" },
  { tab: "general", group: t("settings-translationsettings.target"), hint: words(t("settings-translationsettings.mail"), t("settings-translationsettings.mail_switch"), t("settings-translationsettings.lark_chats")), anchor: "settings-translation" },
  // Capabilities › Agents
  { tab: "general", group: t("settings.agent_preferences"), hint: words(t("terminal-full.mode_group"), t("settings.sidebar_terminals"), t("settings.sidebar_shell"), t("settings.sidebar_shell_hint"), t("settings.put_in_terminal"), t("settings.put_in_terminal_hint")), anchor: "agent-preferences" },
  { tab: "general", group: t("settings-agentopen.label"), hint: words(t("settings-agentopen.hint"), t("settings-agentopen.panel"), t("settings-agentopen.page")), anchor: "agent-open" },
  { tab: "general", group: t("settings-agentview.label"), hint: words(t("settings-agentview.hint"), t("settings-agentview.chat"), t("settings-agentview.term")), anchor: "agent-default-view" },
  { tab: "agents", group: t("terminal-full.mode_group"), hint: words(t("terminal-full.pref_hint"), t("terminal-full.mode_full"), t("terminal-full.mode_pane"), t("terminal-full.pref_last")), anchor: "terminal-mode" },
  { tab: "agents", group: t("settings-agents.sidebar_agents_always_show"), hint: words(t("settings-agents.sidebar_agents_always_show_hint"), t("settings.agent_preferences"), "sidebar agents"), anchor: "sidebar-agents-always-show" },
  { tab: "agents", group: t("settings-agents.sidebar_terminals"), hint: words(t("settings.sidebar_terminals"), t("settings.sidebar_terminals_hint"), t("settings-agents.sidebar_terminals_off")), anchor: "sidebar-terminals" },
  { tab: "agents", group: t("settings-agents.sidebar_shell"), hint: words(t("settings-agents.sidebar_shell_hint"), t("settings.sidebar_shell"), t("settings.sidebar_shell_hint")), anchor: "sidebar-shell" },
  { tab: "agents", group: t("settings.put_in_terminal"), hint: t("settings.put_in_terminal_hint"), anchor: "put-in-terminal" },
  { tab: "general", group: t("context.details"), hint: t("context.details_hint"), anchor: "agent-details" },
  // Legacy General bookmarks for linked hubs and client connection settings resolve to Hub and Devices.
  { tab: "general", group: t("hubs.group_title"), hint: t("hubs.add_hub"), anchor: "hubs" },
  { tab: "general", group: t(desktop ? "settings.this_app" : "settings.this_browser"), hint: words(t("settings.hub"), t("settings.linked_hubs")), anchor: "this-browser" },
  { tab: "general", group: t("settings.hub_address"), anchor: "hub-address" },
  { tab: "general", group: t("settings.computers"), anchor: "computers" },
  ...(desktop ? [] : [{ tab: "general" as const, group: t("settings.install_app"), anchor: "install-app" }]),
  { tab: "general", group: t(desktop ? "settings.disconnect_app" : "settings.disconnect_browser"), hint: t("disconnect.sign_out"), anchor: "disconnect" },
  // General owns About Persona and its source link.
  { tab: "general", group: t("settings.source_code"), hint: t("settings.about_persona"), anchor: "about-persona" },
  // Advanced
  { tab: "general", group: t("approval-impact.setting"), hint: t("approval-impact.hint"), anchor: "outward-confirmation" },
  // the assistant's profile
  {
    tab: "persona",
    group: t("settings-inbox-twin.title"),
    hint: words(
      t("settings-inbox-twin.search"),
      t("settings-inbox-twin.machine"),
      t("settings-inbox-twin.machine_default"),
      t("settings-inbox-twin.auto_start_agent_title"),
      t("settings-inbox-twin.auto_start_delay_title"),
      t("settings-inbox-twin.off_hours_only_title"),
      t("settings-inbox-twin.off_hours_delay_title"),
      t("settings-inbox-twin.concurrency_title"),
      t("settings-inbox-twin.group_debounce_title"),
      t("settings-inbox-twin.dm_debounce_title"),
      t("settings-inbox-twin.active_chat_cooldown_title"),
      t("settings-inbox-twin.session_reuse_title"),
      t("settings-inbox-twin.advanced_title"),
    ),
    anchor: "inbox-twin",
  },
  { tab: "persona", group: t("settings-assistantsettings.routines"), hint: t("settings-assistantsettings.proactive_title"), anchor: "routines" },
  { tab: "persona", group: t("assistant-watches.title"), hint: t("settings-assistantsettings.proactive_title"), anchor: "watches" },
  { tab: "persona", group: t("settings-assistantsettings.quiet_tasks"), anchor: "quiet-tasks" },
  { tab: "persona", group: t("settings-assistantsettings.background_folded"), anchor: "background-folded" },
  { tab: "persona", group: t("settings-assistantsettings.main_background_to_notifications"), hint: t("settings-assistantsettings.main_background_to_notifications_footer"), anchor: "main-background-to-notifications" },
  {
    tab: "persona",
    group: t("settings-assistantsettings.follow_up_behavior"),
    hint: words(
      t("settings-assistantsettings.follow_up_behavior_queue"),
      t("settings-assistantsettings.follow_up_behavior_immediate"),
      t("settings-assistantsettings.follow_up_behavior_footer"),
      "queue",
      "steer",
      "follow-up",
      "interject",
    ),
    anchor: "follow-up-behavior",
  },
  { tab: "persona", group: t("settings-assistantsettings.recent_task_chats"), anchor: "recent-task-chats" },
  { tab: "persona", group: t("settings-assistantsettings.next_suggestions"), anchor: "next-suggestions" },
  { tab: "persona", group: t("settings-autocompact.main_title"), hint: words(t("settings-autocompact.title"), t("settings-autocompact.main_window")), anchor: "main-compact-window" },
  { tab: "persona", group: t("settings-autocompact.idle_title"), hint: words(t("settings-autocompact.idle_enabled"), t("settings-autocompact.idle_minutes"), t("settings-autocompact.context_tokens")), anchor: "idle-auto-compact" },
  { tab: "persona", group: t("settings-autocompact.release_title"), hint: t("settings-autocompact.release_minutes"), anchor: "idle-release" },
  { tab: "persona", group: t("settings-assistantsettings.dashboards"), anchor: "dashboards" },
  { tab: "persona", group: t("settings-assistantsettings.start_requested"), hint: t("settings-assistantsettings.start_title"), anchor: "start-requested" },
  { tab: "persona", group: t("settings-assistantsettings.workspace_preference"), anchor: "workspace-preference" },
  {
    tab: "persona",
    group: t("settings-assistantsettings.reply_wake_default"),
    hint: words(
      t("settings-assistantsettings.reply_wake_default_hint"),
      t("settings-assistantsettings.reply_wake_immediate"),
      t("settings-assistantsettings.reply_wake_deferred"),
      t("settings-assistantsettings.reply_wake_none"),
    ),
    anchor: "reply-wake-default",
  },
  {
    tab: "persona",
    group: t("settings-assistantsettings.workspace_cleanup_retention"),
    hint: words(
      t("settings-assistantsettings.workspace_cleanup_retention_hint"),
      t("settings-assistantsettings.workspace_cleanup_retention_off"),
      t("settings-assistantsettings.workspace_cleanup_retention_immediate"),
      t("settings-assistantsettings.workspace_cleanup_retention_24h"),
      t("settings-assistantsettings.workspace_cleanup_retention_168h"),
      t("settings-assistantsettings.workspace_reclaim_on_pr_merged"),
      t("settings-assistantsettings.workspace_reclaim_on_archive"),
      t("settings-assistantsettings.workspace_reclaim_summary_label"),
    ),
    anchor: "workspace-cleanup-retention",
  },
  {
    tab: "persona",
    group: t("workspace-naming.title"),
    hint: words(
      t("workspace-naming.base_directory"),
      t("workspace-naming.task_directory_template"),
      t("workspace-naming.branch_template"),
    ),
    anchor: "workspace-naming",
  },
  { tab: "persona", group: t("settings-assistantsettings.trust_title"), anchor: "task-trust" },
  {
    tab: "persona",
    group: t("settings-assistantsettings.task_attention_title"),
    hint: words(
      t("settings-labs.todos_v2_prefs_title"),
      t("settings-labs.todos_v2_auto_seen_label"),
      t("settings-labs.todos_v2_pending_review_sla_label"),
      t("settings-labs.todos_v2_can_wait_sla_label"),
      t("settings-labs.todos_v2_quiet_hours_label"),
      t("settings-labs.todos_v2_digest_window_label"),
      t("settings-labs.todos_v2_fold_children_label"),
    ),
    anchor: "task-attention",
  },
  { tab: "integrations", group: t("settings-nav.tab_integrations"), hint: words(
    t("settings-features.features_group"), t("settings-features.manager_modules_title"),
    t("settings-features.manager_modules_search_hint"),
  ), anchor: "integrations" },
  { tab: "integrations", sub: "builtin_module:personal-todos", group: t("settings-labs.personal_todos_module_title"), hint: t("settings-labs.personal_todos_module_hint"), anchor: "" },
  { tab: "integrations", sub: "builtin_module:task-workspace", group: t("settings-labs.task_workspace_module_title"), hint: t("settings-labs.task_workspace_module_hint"), anchor: "" },
  {
    tab: "persona",
    group: t("settings-assistantsettings.agents_title"),
    hint: words(
      t("settings-assistantsettings.auto_naming"), t("settings-assistantsettings.auto_naming_max"), t("settings-assistantsettings.auto_naming_periodic"),
      t("settings-assistantsettings.auto_naming_interval"), t("settings-assistantsettings.agent_tasks"), t("settings-assistantsettings.close_ended_terminals"),
      t("settings-assistantsettings.inbox_signals"), t("settings-assistantsettings.idle_close"), t("settings-assistantsettings.done_close"), t("settings-assistantsettings.archive_closed"),
      t("settings-assistantsettings.keep_open_pr_sessions"), t("settings-assistantsettings.archive_merged_pr"),
    ),
    anchor: "agents",
  },
  {
    tab: "persona",
    group: path(t("settings-assistantsettings.agents_title"), t("settings-assistantsettings.wait_until")),
    hint: t("settings-assistantsettings.wait_until_hint"),
    anchor: "wait-until",
  },
  { tab: "persona", group: t("settings-assistantsettings.inbox_todo_forward"), anchor: "inbox-todo-forward" },
  { tab: "persona", group: t("settings-assistantsettings.advanced_automation"), anchor: "advanced-automation" },
  ...([
    ["main_supervises", "main-supervises"],
    ["auto_supervision_mode", "auto-supervision-mode"],
    ["supervision_triage", "supervision-triage"],
    ["supervision_digest", "supervision-digest"],
    ["stale_todo_enabled", "stale-todo-enabled"],
    ["stale_todo_supervisor", "stale-todo-after-minutes"],
    ["stale_todo_brief", "stale-todo-brief-after-minutes"],
    ["stale_todo_owner", "stale-todo-owner-after-minutes"],
    ["direction_decisions_wait", "direction-decisions-wait"],
    ["delivery_gate", "delivery-gate"],
    ["accept_goal_landing_check", "accept-goal-landing-check"],
    ["accept_unlanded_followup_required", "accept-unlanded-followup"],
    ["handoff_requires_structure", "handoff-requires-structure"],
    ["usage_task_outcomes", "usage-task-outcomes"],
    ["claude_interactive", "claude-interactive"],
  ] as const).map(([key, anchor]): SearchGroup => ({
    tab: "persona", group: path(t("settings-assistantsettings.advanced_automation"), t(`settings-assistantsettings.${key}`)), anchor,
  })),
  {
    tab: "persona",
    group: path(t("settings-assistantsettings.advanced_automation"), t("settings-assistantsettings.orchestration_policy")),
    hint: words(
      t("settings-assistantsettings.orchestration_policy_guided"),
      t("settings-assistantsettings.orchestration_policy_autonomous"),
    ),
    anchor: "orchestration-policy",
  },
  ...([
    ["prompt_runtime_slim", "prompt-runtime-slim", false],
    ["prompt_context_dedup", "prompt-context-dedup", false],
    ["prompt_worker_slim", "prompt-worker-slim", false],
    ["schedule_conclusion_relay", "schedule-conclusion-relay", true],
    ["schedule_launcher_fallback", "schedule-launcher-fallback", true],
  ] as const).map(([key, anchor, tiedToAutonomous]): SearchGroup => ({
    tab: "persona",
    group: path(t("settings-assistantsettings.advanced_automation"), t(`settings-assistantsettings.${key}`)),
    hint: tiedToAutonomous
      ? words(t(`settings-assistantsettings.${key}_hint`), t("settings-assistantsettings.prompt_slim_with_autonomous"))
      : t(`settings-assistantsettings.${key}_hint`),
    anchor,
  })),
  { tab: "persona", group: t("settings-agent-permissions.manual_title"), hint: words(agentApprovalModeTitle("default"), agentApprovalModeTitle("auto"), agentApprovalModeTitle("bypassPermissions")), anchor: CODING_AGENT_PERMISSION_ANCHOR },
  { tab: "persona", group: t("settings-agent-permissions.role_title"), anchor: ROLE_PERMISSIONS_ANCHOR },
  { tab: "persona", group: t("settings-agent-approval-routing.title"), hint: t("settings-assistantsettings.agent_card_supervision"), anchor: "agent-approval-routing" },
  { tab: "persona", group: t("settings-assistantsettings.default_permissions"), hint: words(t("settings-directionnotes.title"), t("settings-directionnotes.permissions")), anchor: "default-permissions" },
  { tab: "persona", group: t("settings-v2.cli_write_boundary_title"), hint: t("settings-v2.cli_write_boundary_owner"), anchor: "assistant-write-boundary" },
  { tab: "persona", group: t("settings-assistantsettings.readonly_mode"), anchor: "readonly-mode" },
  { tab: "persona", group: t("settings-assistantsettings.approval_mirror_main"), anchor: "approval-mirror-main" },
  { tab: "persona", group: t("settings-assistantsettings.approval_inline_preview"), hint: t("settings-assistantsettings.approval_inline_preview_hint"), anchor: "approval-inline-preview" },
  { tab: "persona", group: t("settings-assistantsettings.approval_inline_preview_max_chars"), hint: t("settings-assistantsettings.approval_inline_preview_max_chars_hint"), anchor: "approval-inline-preview" },
  { tab: "persona", group: t("settings-assistantsettings.rule_suggestions"), hint: t("assistant-rulesuggestion.label"), anchor: "rule-suggestions" },
  {
    tab: "persona",
    group: t("settings-assistantsettings.owner_approval_title"),
    hint: words(
      t("settings-assistantsettings.owner_approval_switch"),
      t("settings-assistantsettings.owner_approval_persistent"),
      t("settings-assistantsettings.owner_approval_phrases"),
    ),
    anchor: "owner-reply-approval",
  },
  { tab: "persona", group: t("settings-standing.title"), anchor: "standing-authorizations" },
  { tab: "integrations", sub: "builtin_module:recording", group: t("settings-assistantsettings.meeting_attendance"), hint: t("settings-assistantsettings.meetings_title"), anchor: "meetings" },
  {
    tab: "integrations",
    sub: "builtin_module:recording",
    group: t("settings-assistantsettings.meeting_companion_title"),
    hint: words(
      t("settings-assistantsettings.meeting_live_explainer"),
      t("settings-assistantsettings.meeting_live_explainer_context"),
      t("settings-assistantsettings.meeting_private_ask_enabled"),
      t("settings-assistantsettings.meeting_private_ask_mode"),
    ),
    anchor: "meeting-companion",
  },
  { tab: "integrations", sub: "builtin_module:recording", group: t("settings-assistantsettings.meeting_quiet_reminder"), hint: t("settings-assistantsettings.meeting_reminders_title"), anchor: "meeting-reminders" },
  { tab: "integrations", sub: "builtin_module:recording", group: t("settings-assistantsettings.meeting_limit_reminder"), hint: t("settings-assistantsettings.meeting_reminders_title"), anchor: "meeting-reminders" },
  { tab: "integrations", sub: "builtin_module:recording", group: t("settings-assistantsettings.meeting_quiet_auto_end"), hint: t("settings-assistantsettings.meeting_reminders_title"), anchor: "meeting-reminders" },
  { tab: "integrations", sub: "builtin_module:recording", group: t("settings-assistantsettings.meeting_transcription_title"), hint: words(t("settings-assistantsettings.meeting_service"), t("settings-assistantsettings.meeting_glossary")), anchor: "meetings" },
  { tab: "integrations", sub: "builtin_module:voice", group: t("settings-assistantsettings.dictation_engine"), anchor: "voice-dictation" },
  { tab: "integrations", sub: "builtin_module:voice", group: t("settings-assistantsettings.dictation_service"), anchor: "voice-dictation" },
  { tab: "integrations", sub: "builtin_module:recording", group: t("settings-assistantsettings.recordings_title"), hint: words(t("settings-assistantsettings.recording_days"), t("settings-assistantsettings.recording_audio_days"), t("settings-assistantsettings.recording_text_days"), t("settings-assistantsettings.minutes_days")), anchor: "recordings" },
  { tab: "persona", group: t("settings-assistantsettings.knows_title"), hint: words(t("settings-assistantsettings.about_me"), t("settings-assistantsettings.memory")), anchor: "knows" },
  { tab: "persona", group: t("settings-assistantsettings.memory_dreaming"), hint: t("settings-assistantsettings.memory_dreaming_hint"), anchor: "memory-dreaming" },
  { tab: "persona", group: t("settings-assistantsettings.memory_turn_display"), hint: t("settings-assistantsettings.memory_turn_display_hint"), anchor: "memory-turn-display" },
  { tab: "persona", group: t("settings-memory-quality.title"), hint: t("settings-memory-quality.intro"), anchor: "memory-quality" },
  ...MEMORY_QUALITY_KEYS.map((key): SearchGroup => ({
    tab: "persona",
    group: path(t("settings-memory-quality.title"), t(`settings-memory-quality.${key}`)),
    hint: t(`settings-memory-quality.${key}_hint`),
    anchor: `memory-quality-${key.replaceAll("_", "-")}`,
  })),
  { tab: "persona", group: t("settings-assistantsettings.idle_auto_rotate"), hint: t("settings-assistantsettings.idle_auto_rotate_hint"), anchor: "main-auto-rotate" },
  { tab: "persona", group: t("settings-assistantsettings.fresh_section_title"), hint: t("settings-assistantsettings.fresh_section_hint"), anchor: "auto-fresh-segment" },
  { tab: "persona", group: t("settings-assistantsettings.standing_memory"), hint: t("settings-assistantsettings.standing_memory_hint"), anchor: "standing-memory" },
  { tab: "persona", group: t("settings-directionnotes.title"), anchor: "direction-notes" },
  { tab: "persona", group: t("settings-assistantsettings.task_lessons"), hint: t("settings-assistantsettings.task_lessons_hint"), anchor: "task-lessons" },
  { tab: "persona", group: t("settings-repositories.title"), anchor: "repositories" },
  { tab: "persona", group: t("settings-repositories.mirror_defaults_title"), hint: t("settings-repositories.mirror_defaults_mode_hint"), anchor: "repository-mirror-defaults" },
  { tab: "persona", group: t("settings-repositories.mirror_defaults_mode"), hint: t("settings-repositories.mirror_defaults_mode_hint"), anchor: "repository-mirror-default-mode" },
  { tab: "persona", group: t("settings-repositories.mirror_defaults_interval"), hint: t("settings-repositories.mirror_defaults_interval_hint"), anchor: "repository-mirror-defaults" },
  // Each skill row carries its pin state as a pill: manually pinned, or the default folded state (#28673).
  { tab: "persona", group: t("settings-skills.title"), hint: words(t("settings-v2.cap_manual_pinned"), t("settings-v2.cap_default_folded")), anchor: "skills" },
  // Write-boundary row inside Active CLI Capabilities only mounts when the hub reports cliCaps.write_boundary;
  // point to the always-rendered #cli-skills card that hosts it.
  { tab: "persona", group: path(t("settings-v2.cat_skills"), t("settings-v2.cli_write_boundary_title")), hint: t("settings-v2.cli_write_boundary_title"), anchor: "cli-skills" },
  { tab: "persona", group: t("settings-assistantsettings.machine"), hint: t("settings-assistantsettings.runs_on_title"), anchor: "runs-on-machine" },
  { tab: "persona", group: t("settings-assistantsettings.migration_entry"), hint: t("settings-assistantsettings.migration_entry_hint"), anchor: "runs-on" },
  { tab: "persona", group: t("settings-assistantsettings.cwd"), anchor: "runs-on-cwd" },
  { tab: "persona", group: t("settings-assistantsettings.main_place"), anchor: "runs-on" },
  { tab: "persona", group: t("settings-assistantsettings.main_runtime"), anchor: "runs-on" },
  { tab: "persona", group: t("settings-assistantsettings.timezone"), hint: words(t("settings-assistantsettings.timezone_follow"), t("settings-assistantsettings.timezone_hint")), anchor: "runs-on" },
  // the assistant's profile › Session triage
  { tab: "persona", group: t("settings-triagesettings.title"), anchor: "triage" },
  { tab: "persona", group: t("settings-triagesettings.decide"), anchor: "triage-decide" },
  { tab: "persona", group: t("settings-triagesettings.auto_continue"), anchor: "triage-auto-continue" },
  { tab: "persona", group: t("settings-triagesettings.wake"), anchor: "triage-wake" },
  { tab: "persona", group: t("settings-triagesettings.tool_loop"), anchor: "triage-tool-loop" },
  { tab: "persona", group: t("settings-triagesettings.closeout"), anchor: "triage-closeout" },
  { tab: "persona", group: t("settings-triagesettings.closeout_ask"), anchor: "triage-closeout-ask" },
  { tab: "persona", group: t("settings-triagesettings.transient_retry"), anchor: "triage-transient-retry" },
  { tab: "persona", group: t("settings-triagesettings.reply_reminder"), anchor: "triage-reply-reminder" },
  // the hub's
  { tab: "avatar", group: t("settings.avatar"), anchor: "avatar" },
  // Models' sections and Agents' sections (their element ids)
  { tab: "models", group: t("settings-nav.tab_providers"), hint: words(t("execution.channels_title"), t("execution.channel_base_url"), t("execution.rollback")), anchor: "settings-providers" },
  // a provider's key is "API Key" in every language, and people call it a key or a secret too
  { tab: "models", group: t("settings.add_provider"), hint: words("API Key", t("settings.search_key_words"), t("settings-providerimport.import")), anchor: "settings-providers" },
  { tab: "models", group: t("settings-nav.tab_model_config"), anchor: "settings-model-config" },
  { tab: "models", group: path(t("settings-nav.tab_model_config"), t("settings-modelconfiguration.voice_model")), hint: words(t("settings-modelconfiguration.voice_extension"), "voice"), anchor: "settings-voice-model" },
  { tab: "models", group: path(t("settings-nav.tab_model_config"), t("settings-modelconfiguration.effort")), hint: words(t("settings-modelconfiguration.model_provider"), t("settings-modelconfiguration.model"), t("settings-modelconfiguration.search_effort_words")), anchor: "settings-model-config" },
  { tab: "models", group: t("execution.runtimes_title"), anchor: "settings-runtimes" },
  { tab: "models", group: t("settings-modelgroups.title"), hint: words(t("settings-modelgroups.pattern"), t("settings-modelgroups.search_words")), anchor: "settings-model-groups" },
  { tab: "models", group: t("settings-modelprofiles.title"), hint: t("settings-modelprofiles.search_profile_words"), anchor: "model-profiles" },
  { tab: "agents", group: "Claude Code", anchor: "settings-claude" },
  { tab: "agents", group: "Codex", anchor: "settings-codex" },
  { tab: "agents", group: "Antigravity", anchor: "settings-agy" },
  { tab: "agents", group: "omp", anchor: "settings-omp" },
  { tab: "agents", group: "Grok", anchor: "settings-grok" },
  ...AGENT_SETTINGS.flatMap(({ name, anchor, keys }) => keys.map((key): SearchGroup => ({ tab: "agents", group: path(name, t(`lib-agent-settings.setting_${key}`)), anchor }))),
  { tab: "knowledge", group: t("settings-knowledge.topics_title"), anchor: "knowledge-topics" },
  { tab: "knowledge", group: t("settings-knowledgetopics.open_map"), hint: t("settings-v2.knowledge_map_hint"), anchor: "knowledge-map" },
  { tab: "knowledge", group: t("settings-knowledge.items"), anchor: "knowledge-items" },
  { tab: "knowledge", group: t("settings-knowledge.messages"), hint: words(t("settings-knowledge.include_all"), t("settings-knowledge.context")), anchor: "knowledge-messages" },
  { tab: "knowledge", group: t("settings-knowledge.docs"), anchor: "knowledge-docs" },
  { tab: "knowledge", group: t("settings-knowledge.source_overrides"), hint: words(t("settings-knowledge.override_source"), t("settings-knowledge.reset_rule")), anchor: "knowledge-source-overrides" },
  // Messages (independent device-local Messages settings)
  { tab: "messaging", group: t("settings-messages.entry_group"), hint: t("settings-messages.show_label"), anchor: "messages-entry" },
  { tab: "messaging", group: t("settings-messages.sources_group"), anchor: "messages-sources" },
  { tab: "messaging", group: t("settings-messages.collab_group"), hint: words(t("settings-messages.collab_label"), t("settings-messages.collab_keywords"), t("settings-messages.collab_lark_label"), t("settings-messages.collab_lark_template"), t("settings-messages.collab_lark_access")), anchor: "messages-collab" },
  { tab: "messaging", group: t("settings-messages.agents_group"), hint: words(t("settings-messages.mix_label"), t("settings-messages.coding_mix_label")), anchor: "messages-agents" },
  { tab: "messaging", group: t("settings-messages.coding_mix_label"), hint: words(t("settings-messages.coding_mix_hint"), t("settings-messages.agents_group")), anchor: "messages-mix-coding" },
  // Notifications
  { tab: "notifications", group: t("settings-notifications.system_title"), anchor: "system" },
  { tab: "notifications", group: t("settings-notifications.system"), anchor: "notify-system" },
  { tab: "notifications", group: t("settings-notifications.system_always"), anchor: "notify-system-always" },
  { tab: "notifications", group: t("settings-notifications.webpush_title"), hint: t("settings-notifications.webpush_test_label"), anchor: "system" },
  { tab: "notifications", group: t("settings-notifications.sound"), anchor: "notify-sound" },
  { tab: "notifications", group: t("settings-notifications.island"), hint: t("settings-notifications.island_hint"), anchor: "system" },
  { tab: "notifications", group: t("settings-notifications.urgent_computers"), anchor: "notify-urgent-computers" },
  { tab: "notifications", group: t("settings-notifications.input"), anchor: "notify-input" },
  { tab: "notifications", group: t("settings-notifications.done_title"), anchor: "done" },
  { tab: "notifications", group: t("settings-notifications.quiet"), hint: words(t("settings-notifications.quiet_start"), t("settings-notifications.quiet_end")), anchor: "notify-quiet" },
  // the hub's switch (#8157), by its group, which it draws on any hub and while it loads (LowDistractionSettings.tsx)
  { tab: "notifications", group: t("settings-notifications.low_distraction"), hint: t("settings-notifications.low_distraction_hint"), anchor: "low-distraction" },
  { tab: "notifications", group: t("push-intercepts.held_entry"), hint: t("push-intercepts.held_entry_hint"), anchor: "low-distraction" },
  { tab: "notifications", group: t("settings-notifications.decay_title"), hint: words(t("settings-notifications.decay_toggle"), t("settings-notifications.decay_toggle_hint")), anchor: "attention-decay" },
  { tab: "notifications", group: t("settings-notifications.extension_alerts_title"), hint: t("settings-notifications.extension_alerts_footer"), anchor: "extension-alerts" },
  // manual mark as read moved from Persona Server to Notifications (#44167); the switch is the hub's
  { tab: "notifications", group: t("settings-manualread.group"), hint: words(t("settings-manualread.label"), t("settings-manualread.hint")), anchor: "read-group" },
  // Shortcuts: each command by its name (evaluated dynamically via commandLabel / t so language switches refresh)
  { tab: "shortcuts", group: t("settings-shortcutsettings.enable_all"), anchor: "shortcuts-all" },
  { tab: "shortcuts", group: t("settings-shortcutsettings.escape"), hint: words("Escape", t("settings-shortcutsettings.escape_hint")), anchor: "shortcuts-escape" },
  ...STRUCTURAL_SHORTCUTS.map((s): SearchGroup => ({ tab: "shortcuts", group: commandLabel(s.id), anchor: `shortcut-${s.id}` })),
  { tab: "shortcuts", group: t("settings-shortcutsettings.terminal_title"), anchor: "shortcuts-terminal" },
  ...STRUCTURAL_LOCAL_SHORTCUTS.map((s): SearchGroup => ({ tab: "shortcuts", group: t(`lib-shortcuts.local_${s.id.replaceAll("-", "_")}`), anchor: `shortcut-${s.id}` })),
  // Labs: each module's settings by their names and choices (Labs.tsx; the form marks a field's row
  // configuration-<document>-<field>)
  { tab: "labs", group: t("settings-nav.tab_labs"), hint: t("settings-labs.trial"), anchor: "labs" },
  { tab: "labs", group: path(t("tasks-core.title"), t("settings-labs.task_tabs_title")), hint: t("settings-labs.task_tabs_hint"), anchor: "task-detail-tabs-lab" },
  { tab: "labs", group: path(t("settings-labs.work_area"), t("settings-labs.verify_drawer_title")), anchor: "verify-drawer-lab" },
  { tab: "labs", group: path(t("settings-labs.area_task_reviews"), t("settings-labs.review_report_title")), anchor: "review-report-lab" },
  { tab: "labs", group: path(t("settings-labs.work_area"), t("settings-labs.session_insights_title")), hint: t("settings-labs.session_insights_hint"), anchor: "session-insights-lab" },
  { tab: "labs", group: path(t("settings-labs.work_area"), t("settings-labs.timeline_highlights_title")), anchor: "configuration-assistant-timeline-highlights-timeline_highlights" },
  { tab: "labs", group: path(t("settings-labs.work_area"), t("settings-labs.main_context_menu_title")), hint: t("settings-labs.main_context_menu_hint"), anchor: "configuration-assistant-main-context-menu-main_context_menu" },
  { tab: "labs", group: path(t("settings-labs.work_area"), t("settings-labs.main_tray_exclude_directions_title")), hint: t("settings-labs.main_tray_exclude_directions_hint"), anchor: "main-tray-exclude-directions-lab" },
  { tab: "labs", group: path(t("settings-labs.work_area"), t("settings-labs.readable_work_rows_title")), hint: t("settings-labs.readable_work_rows_hint"), anchor: "readable-work-rows-lab" },
  { tab: "labs", group: path(t("settings-labs.work_area"), t("settings-labs.collaboration_workspace_title")), hint: words(t("settings-labs.collaboration_roles_title"), t("settings-labs.checkpoint_rewind_title"), t("settings-labs.worktree_build_cache_title")), anchor: "collaboration-workspace-lab" },
  { tab: "labs", group: path(t("settings-labs.area_agents"), t("settings-labs.agents_highlights_title")), hint: t("settings-labs.agents_highlights_hint"), anchor: "configuration-assistant-agents-highlights-agents_highlights", target: "agents.highlights" },
  { tab: "labs", group: path(t("settings-labs.area_sidebar"), t("settings-labs.sidebar_keep_place_title")), hint: t("settings-labs.sidebar_keep_place_hint"), anchor: "configuration-sidebar-keep-place-keep_place", target: "appearance.sidebar-keep-place" },
  { tab: "labs", group: path(t("settings-labs.area_knowledge"), t("settings-labs.kb_topic_tree_title")), hint: t("settings-labs.kb_topic_tree_hint"), anchor: "configuration-kb-topic-tree-topic_tree" },
  { tab: "labs", group: path(t("settings-labs.area_agents"), t("settings-labs.terminal_local_output_title")), hint: t("settings-labs.terminal_local_output_hint"), anchor: "configuration-terminal-local-output-local_output" },
  { tab: "labs", group: path(t("settings-labs.meeting_auto_join_area"), t("settings-labs.meeting_auto_join_title")), hint: t("settings-labs.meeting_auto_join_hint"), anchor: "meeting-auto-join-lab" },
  { tab: "labs", group: path(t("settings-labs.online_meetings_area"), t("settings-labs.online_meetings_title")), hint: t("settings-labs.online_meetings_hint"), anchor: "online-meetings-lab" },
  // This hub
  { tab: "hub", group: t("settings-hubsettings.sharing_title"), hint: words(t("settings-hubsettings.sharing_address"), t("settings-hubsettings.sharing_address_hint")), anchor: "hub-sharing-site" },
  { tab: "hub", group: t("settings-recovery.title"), hint: t("settings-recovery.entry_hint"), anchor: "hub-recovery" },
  { tab: "hub", group: t("settings-hubsettings.version"), hint: t("settings-hubsettings.last_check"), anchor: "hub-version" },
  { tab: "hub", group: t("settings-hubsettings.channel"), hint: words(t("settings-hubsettings.source"), t("settings-hubsettings.web_dev"), t("settings-hubsettings.branch"), t("settings-hubsettings.current_commit"), t("settings-hubsettings.latest_commit")), anchor: "hub-channel" },
  { tab: "hub", group: t("settings-hubsettings.check_interval"), hint: t("settings-hubsettings.source"), anchor: "hub-check-interval" },
  { tab: "hub", group: t("settings-hubsettings.update"), hint: words(t("settings-hubsettings.update_version"), t("settings-hubsettings.target_commit"), t("settings-hubsettings.backup_created_at")), anchor: "hub-update" },
  { tab: "hub", group: t("settings-hubsettings.auto_update"), anchor: "hub-auto-update" },
  { tab: "hub", group: t("settings-hubsettings.computer_auto"), anchor: "hub-computer-auto-update" },
  { tab: "hub", group: t("settings-hubsettings.hide_update_notice"), anchor: "hub-hide-update-notice" },
  { tab: "hub", group: t("settings-hubsettings.dev_backup"), hint: words(t("settings-hubsettings.backup_folder"), t("settings-hubsettings.backup_retain"), t("settings-hubsettings.backup_contents")), anchor: "hub-dev-backup" },
  { tab: "agents", group: t("settings.turn_changes_card"), hint: t("settings.turn_changes_card_hint"), anchor: "turn-changes-card" },
  { tab: "agents", group: t("settings.show_botmux"), hint: t("settings.show_botmux_hint"), anchor: "botmux-display" },
  { tab: "agents", group: t("settings.show_raw_botmux"), hint: t("settings.show_raw_botmux_hint"), anchor: "botmux-transcript-format" },
  { tab: "agents", group: t("settings.sort_by_activity"), hint: t("settings.sort_by_activity_hint"), anchor: "agents-sort-by-activity" },
  { tab: "agents", group: t("settings.use_herdr_tab_name"), hint: t("settings.use_herdr_tab_name_hint"), anchor: "herdr-tab-session-name" },
  { tab: "agents", group: t("settings.keep_seen_unread"), hint: t("settings.keep_seen_unread_hint"), anchor: "agents-keep-seen-unread" },
  { tab: "agents", group: t("settings.hide_dispatched_agents"), hint: t("settings.hide_dispatched_agents_hint"), anchor: "hide-dispatched-agents" },
  { tab: "agents", group: t("settings.hide_agent_introduced_unread"), hint: t("settings.hide_agent_introduced_unread_hint"), anchor: "quiet-agent-introduced-unread" },
  { tab: "agents", group: t("settings-agents.hide_background_unread"), hint: t("settings-agents.hide_background_unread_hint"), anchor: "quiet-background-unread" },
  { tab: "agents", group: t("settings-agents.hide_routine_task_unread"), hint: t("settings-agents.hide_routine_task_unread_hint"), anchor: "quiet-routine-task-unread" },
  { tab: "agents", group: t("settings-agents.unread_quiet_origins"), hint: t("settings-agents.unread_quiet_origins_hint"), anchor: "quiet-unread-origins" },
  { tab: "agents", group: t("settings-agents.unread_quiet_prefixes"), hint: t("settings-agents.unread_quiet_prefixes_hint"), anchor: "quiet-unread-prefixes" },
  { tab: "agents", group: t("settings-agents.unread_settle_hours"), hint: t("settings-agents.unread_settle_hours_hint"), anchor: "quiet-unread-settle-hours" },
  { tab: "agents", group: t("herdr-sessions.title"), hint: t("herdr-sessions.footer"), anchor: "settings-herdr-sessions" },
  { tab: "agents", group: t("workspace-board.setting_label"), hint: t("workspace-board.setting_hint"), anchor: "workflow-board" },
  { tab: "integrations", sub: "-markets", group: t("settings-hubsettings.mirrors"), hint: words(t("settings-hubsettings.registry_mirror"), t("settings-hubsettings.catalog_mirror")), anchor: "mirrors" },
  // Devices: the list (each with its own token, revoked there), browser-local pointers, and pairing a new one
  { tab: "devices", group: t("settings.device_tokens"), anchor: "devices" },
  { tab: "devices", group: t("settings.revoke"), anchor: "devices" },
  { tab: "devices", group: t("settings-connectdevice.add"), anchor: "devices" },
  { tab: "devices", group: t("settings-browser-extension.title"), hint: words(t("settings-browser-extension.download"), t("settings-browser-extension.setup"), "Chrome", "Chromium"), anchor: "browser-extension" },
  { tab: "devices", group: t("settings-v2.devices_local_appearance"), hint: t("settings-v2.devices_local_appearance_hint"), anchor: "device-local-appearance" },
  { tab: "devices", group: t("settings-v2.devices_local_shortcuts"), hint: t("settings-v2.devices_local_shortcuts_hint"), anchor: "device-local-shortcuts" },
  { tab: "devices", group: t("settings-v2.devices_local_scope"), hint: t("settings-v2.devices_local_scope_hint"), anchor: "device-local-scope" },
  {
    tab: "persona",
    group: t("settings-park-watch.auto_approve"),
    hint: t("settings-park-watch.hint"),
    anchor: "park-watch-auto-approve",
  },
  {
    tab: "persona",
    group: t("settings-watch-stall.enable"),
    hint: t("settings-watch-stall.hint"),
    anchor: "watch-stall-guard",
  },
  ];
}

let cachedIndexKey = "";
let cachedIndex: SearchGroup[] = [];

/** Live curated Settings index cached per active language, catalog snapshot, and runtime surface. */
export function getSearchIndex(): SearchGroup[] {
  const desktop = isDesktopApp();
  const key = `${currentLanguage()}:${catalogSnapshot()}:${desktop ? "desktop" : "browser"}`;
  if (key !== cachedIndexKey) {
    cachedIndexKey = key;
    cachedIndex = [...buildSharedIndex(desktop), ...integrationSearchGroups()];
  }
  return cachedIndex;
}

/** A hidden browser interface is still discoverable through the module's integration detail. */
function moduleDetailEntries(): SearchGroup[] {
  return registeredModules().map((d) => ({
    tab: "integrations", sub: `builtin_module:${d.id}`, group: d.title(), anchor: "",
    hint: words(d.description(), t("settings-integrations.hide_in_browser_title"),
      ...(d.settingsTabs ?? []).flatMap((tab) => [tab.label(), tab.hint()])),
  }));
}

/** Settings search entries contributed by enabled feature modules inside core Settings categories. */
function moduleSearchEntries(): SearchGroup[] {
  return enabledSettingsSearch().map((e): SearchGroup => ({
    tab: e.tab,
    group: e.group(),
    hint: e.hint?.(),
    anchor: e.anchor,
  }));
}

// What is typed and what is matched, compared without case or spaces: "timezone" finds "Time zone", "apikey" "API Key".
const fold = (s: string) => s.toLocaleLowerCase().replace(/\s+/g, "");
const tokenize = (s: string) => s.trim().toLocaleLowerCase().split(/[\s/›·,，、:：]+/).filter(Boolean);

/**
 * Scores a settings entry against a raw query:
 * - Supports compact space-folded matching ("timezone" -> "Time zone", "apikey" -> "API Key")
 * - Supports multi-word tokenization across title, hint/keywords, and (for multi-word queries) parent category context
 * - Ranks exact title > title prefix > title substring > all tokens in title > hint match > cross-field multi-token
 */
export function scoreSettingsMatch(
  rawQuery: string,
  title: string,
  secondary: readonly (string | undefined)[] = [],
  context: readonly (string | undefined)[] = [],
): number {
  const compact = fold(rawQuery);
  if (!compact) return 0;
  const titleFold = fold(title);
  if (titleFold === compact) return 110;
  if (titleFold.startsWith(compact)) return 100;
  if (titleFold.includes(compact)) return 90;

  const tokens = tokenize(rawQuery);
  if (tokens.length > 1 && tokens.every((tok) => titleFold.includes(tok))) return 85;

  const secFolds = secondary.filter((s): s is string => Boolean(s)).map(fold);
  if (secFolds.some((s) => s === compact)) return 78;
  if (secFolds.some((s) => s.includes(compact))) return 68;

  if (tokens.length > 1) {
    const ownFold = [titleFold, ...secFolds].join(" ");
    const ctxFold = context.filter((s): s is string => Boolean(s)).map(fold).join(" ");
    const allFold = ctxFold ? `${ownFold} ${ctxFold}` : ownFold;
    if (tokens.some((tok) => ownFold.includes(tok)) && tokens.every((tok) => allFold.includes(tok))) {
      const titleHits = tokens.filter((tok) => titleFold.includes(tok)).length;
      return titleHits > 0 ? 60 + Math.min(12, titleHits * 4) : 52;
    }
  }
  return 0;
}

/** Live proxy over `getSearchIndex()` so callers reading `SEARCH_INDEX` always see the active language. */
export const SEARCH_INDEX: SearchGroup[] = new Proxy([] as SearchGroup[], {
  get(_target, prop) {
    const list = getSearchIndex();
    const val = Reflect.get(list, prop, list);
    return typeof val === "function" ? val.bind(list) : val;
  },
  has(_target, prop) {
    return prop in getSearchIndex();
  },
  ownKeys() {
    return Reflect.ownKeys(getSearchIndex());
  },
  getOwnPropertyDescriptor(_target, prop) {
    return Reflect.getOwnPropertyDescriptor(getSearchIndex(), prop);
  },
});

export interface SettingsSearchOptions {
  hasInboxSources?: boolean;
  hasWebShells?: boolean;
  features?: readonly FeatureDecision[] | null;
  hasDirectionDecisionsWait?: boolean;
  hubFeatures?: readonly string[] | null;
}

/** Collects every Settings search entry available in the active configuration, without legacy-tab prefiltering. */
export function collectSearchableGroups(opts: SettingsSearchOptions = {}): SearchGroup[] {
  const {
    hasInboxSources = false,
    hasWebShells = false,
    features,
    hasDirectionDecisionsWait = true,
    hubFeatures,
  } = opts;
  const baseIndexed = getSearchIndex().filter((g) => {
    if (g.sub === "-sources" || g.sub?.startsWith("-sources:")) return hasInboxSources;
    if (g.tab === "persona" && g.anchor === "inbox-todo-forward") return !hasInboxSources;
    if (g.anchor === "direction-decisions-wait") return hasDirectionDecisionsWait;
    if (hubFeatures) {
      if (g.anchor === "terminal-mode") return hubFeatures.includes("herdr_client");
      if (g.anchor === "sidebar-terminals") return !hubFeatures.includes("sessions_dimensions");
      if (g.anchor === "sidebar-shell" || g.anchor === "put-in-terminal") return hubFeatures.includes(HOME_FEATURE);
    }
    return true;
  }).map((g): SearchGroup => {
    if (!g.target) return g;
    const resolved = resolveNamedSettingsLocation(g.target, features);
    return { ...g, tab: resolved.category, anchor: resolved.anchor };
  });
  const indexed: SearchGroup[] = hasWebShells
    ? [...baseIndexed, { tab: "appearance", group: t("settings-webshell.label"), anchor: "web-shell" }]
    : baseIndexed;
  const showMailbox = mailReading().kind === "full";
  return [...indexed, ...moduleSearchEntries(), ...moduleDetailEntries()].filter(
    (g) => g.anchor !== "mail" || showMailbox,
  );
}

/** The search box's matches: categories by label / hint, and page groups and settings by their heading, label, or hint.
 *  `hasWebShells` exposes the Appearance Web Shell row only when at least one web_shells extension is installed.
 *  `hasDirectionDecisionsWait` is false when the assistant's profile has no `direction_decisions_wait` (an older hub, or not
 *  read yet): no page draws the row then.
 *  `hubFeatures` filters hub-capability-gated rows (`terminal-mode`, `sidebar-terminals`, `sidebar-shell`, `put-in-terminal`)
 *  when provided. */
export function searchSettings(
  query: string,
  hasInboxSources = false,
  hasWebShells = false,
  features?: readonly FeatureDecision[] | null,
  hasDirectionDecisionsWait = true,
  hubFeatures?: readonly string[] | null,
): { tabs: Tab[]; groups: SearchGroup[] } {
  if (!fold(query)) return { tabs: [], groups: [] };
  const searchableTabs = TABS.filter((k) => !isLegacyIntegrationTab(k));
  const scoredTabs: { tab: Tab; score: number; order: number }[] = [];
  searchableTabs.forEach((k, order) => {
    const info = tabInfo(k);
    const extra: (string | undefined)[] = [info.hint];
    if (k === "appearance") extra.push(t("settings-nav.search_advanced_appearance"));
    if (k === "integrations") extra.push(...integrationSearchKeywords());
    const s = scoreSettingsMatch(query, info.label, extra);
    if (s > 0) scoredTabs.push({ tab: k, score: s, order });
  });
  scoredTabs.sort((a, b) => b.score - a.score || a.order - b.order);

  const allGroups = collectSearchableGroups({
    hasInboxSources,
    hasWebShells,
    features,
    hasDirectionDecisionsWait,
    hubFeatures,
  });
  const scoredGroups: { group: SearchGroup; score: number; order: number }[] = [];
  allGroups.forEach((g, order) => {
    const cat = tabInfo(g.tab);
    const s = scoreSettingsMatch(query, g.group, [g.hint], [cat.label, g.tab]);
    if (s > 0) scoredGroups.push({ group: g, score: s, order });
  });
  scoredGroups.sort((a, b) => b.score - a.score || a.order - b.order);
  return {
    tabs: scoredTabs.map((x) => x.tab),
    groups: scoredGroups.map((x) => x.group),
  };
}
