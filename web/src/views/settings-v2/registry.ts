// Settings v2 information architecture registry (#23352, #24153, #28869):
// - 19 categories across 4 groups, matching SETTINGS_CATEGORY_GROUPS
// - Zero compound "A & B" / "与" labels; zero group/item name collisions
import { readModuleSwitches } from "../../core/module-switch";
import { t } from "../../i18n";
import { localUILabChoice } from "../../lib/labs-catalog";
import { resolveFeaturePlacement, type NamedFeatureSettingsTargetId } from "../../lib/settings/feature-targets";
import { hasModifiedAppearancePreferences, hasModifiedGeneralPreferences, hasModifiedShortcuts } from "../../lib/settings/modified-preferences";
import { chosen, getSidebarPrefs } from "../../lib/sidebar-pages";
import type { FeatureDecision } from "../../lib/types";
import { publicPlacementsSnapshot } from "../../lib/ui-placements-client";
import {
  resolveSettingsV2Route,
  SETTINGS_CATEGORY_GROUPS,
  type SettingsCategoryId,
} from "../../lib/settings/compat-routes";
import type { IconName } from "../../ui/icons";
import { searchSettings } from "../settings/search";

export type V2GroupId = keyof typeof SETTINGS_CATEGORY_GROUPS;
export type V2CategoryId = SettingsCategoryId;

export interface V2GroupMeta {
  id: V2GroupId;
  labelKey: string;
}

export interface V2CategoryMeta {
  id: V2CategoryId;
  group: V2GroupId;
  icon: IconName;
  labelKey: string;
  hintKey: string;
  /** Whether this category holds assistant-scoped settings (shows multi-assistant switcher when >1 assistant). */
  assistantScoped?: boolean;
}

export interface V2SearchResult {
  key: string;
  category: V2CategoryId;
  integrationSub?: string;
  anchor?: string;
  title: string;
  target?: NamedFeatureSettingsTargetId;
}

export const V2_GROUPS: readonly V2GroupMeta[] = [
  { id: "preferences", labelKey: "settings-v2.group_preferences" },
  { id: "intelligence", labelKey: "settings-v2.group_intelligence" },
  { id: "capabilities", labelKey: "settings-v2.group_capabilities" },
  { id: "system", labelKey: "settings-v2.group_system" },
];

/** Strictly 19 concise categories: 5 + 6 + 5 + 3. */
export const V2_CATEGORIES: readonly V2CategoryMeta[] = [
  // Preferences (5)
  { id: "general", group: "preferences", icon: "gear", labelKey: "settings-v2.cat_general", hintKey: "settings-v2.hint_general" },
  { id: "appearance", group: "preferences", icon: "sun", labelKey: "settings-v2.cat_appearance", hintKey: "settings-v2.hint_appearance" },
  { id: "interface-layout", group: "preferences", icon: "window", labelKey: "settings-v2.cat_interface_layout", hintKey: "settings-v2.hint_interface_layout" },
  { id: "notifications", group: "preferences", icon: "bell", labelKey: "settings-v2.cat_notifications", hintKey: "settings-v2.hint_notifications" },
  { id: "shortcuts", group: "preferences", icon: "keyboard", labelKey: "settings-v2.cat_shortcuts", hintKey: "settings-v2.hint_shortcuts" },

  // Intelligence (6)
  { id: "assistant", group: "intelligence", icon: "spark", labelKey: "settings-v2.cat_assistant", hintKey: "settings-v2.hint_assistant", assistantScoped: true },
  { id: "memory", group: "intelligence", icon: "book", labelKey: "settings-v2.cat_memory", hintKey: "settings-v2.hint_memory", assistantScoped: true },
  { id: "knowledge", group: "intelligence", icon: "filter", labelKey: "settings-v2.cat_knowledge", hintKey: "settings-v2.hint_knowledge", assistantScoped: true },
  { id: "automation", group: "intelligence", icon: "loop", labelKey: "settings-v2.cat_automation", hintKey: "settings-v2.hint_automation", assistantScoped: true },
  { id: "safety", group: "intelligence", icon: "shield", labelKey: "settings-v2.cat_safety", hintKey: "settings-v2.hint_safety", assistantScoped: true },
  { id: "background-ai", group: "intelligence", icon: "sparkles", labelKey: "settings-v2.cat_background_ai", hintKey: "settings-v2.hint_background_ai", assistantScoped: true },

  // Capabilities (5)
  { id: "models", group: "capabilities", icon: "layers", labelKey: "settings-v2.cat_models", hintKey: "settings-v2.hint_models", assistantScoped: true },
  { id: "agents", group: "capabilities", icon: "terminal", labelKey: "settings-v2.cat_agents", hintKey: "settings-v2.hint_agents", assistantScoped: true },
  { id: "repositories", group: "capabilities", icon: "git", labelKey: "settings-v2.cat_repositories", hintKey: "settings-v2.hint_repositories", assistantScoped: true },
  { id: "skills", group: "capabilities", icon: "bolt", labelKey: "settings-v2.cat_skills", hintKey: "settings-v2.hint_skills", assistantScoped: true },
  { id: "integrations", group: "capabilities", icon: "plug", labelKey: "settings-v2.cat_integrations", hintKey: "settings-v2.hint_integrations", assistantScoped: true },

  // System (3)
  { id: "devices", group: "system", icon: "key", labelKey: "settings-v2.cat_devices", hintKey: "settings-v2.hint_devices" },
  { id: "hub", group: "system", icon: "hub", labelKey: "settings-v2.cat_hub", hintKey: "settings-v2.hint_hub" },
  { id: "labs", group: "system", icon: "sparkles", labelKey: "settings-v2.cat_labs", hintKey: "settings-v2.hint_labs" },
];

const BY_ID = new Map<V2CategoryId, V2CategoryMeta>(V2_CATEGORIES.map((c) => [c.id, c]));

export function categoryMeta(id: V2CategoryId): V2CategoryMeta {
  return BY_ID.get(id) ?? V2_CATEGORIES[0];
}

export function categoryLabel(meta: V2CategoryMeta): string {
  return t(meta.labelKey);
}

export function categoryHint(meta: V2CategoryMeta): string {
  return t(meta.hintKey);
}

export function groupLabel(group: V2GroupMeta): string {
  return t(group.labelKey);
}

/** Extra Settings v2-specific search entries beyond the shared Settings index. */
export const V2_EXTRA_SEARCH: readonly {
  category: V2CategoryId;
  anchor: string;
  labelKey: string;
  keywordsKey: string;
}[] = [
  { category: "appearance", anchor: "ui-customization", labelKey: "settings-v2.presets_title", keywordsKey: "settings-v2.search_presets_keywords" },
  { category: "interface-layout", anchor: "interface-layout", labelKey: "settings-v2.cat_interface_layout", keywordsKey: "settings-v2.search_interface_layout_keywords" },
  { category: "appearance", anchor: "safe-ui-escape", labelKey: "settings-v2.safe_ui_title", keywordsKey: "settings-v2.search_safe_ui_keywords" },
  { category: "appearance", anchor: "scroll-mode", labelKey: "settings-v2.scroll_mode_label", keywordsKey: "settings-v2.search_scroll_mode_keywords" },
  { category: "appearance", anchor: "sidebar-visibility", labelKey: "sidebar-display.nav_header", keywordsKey: "settings-v2.search_sidebar_visibility_keywords" },
  { category: "memory", anchor: "knows", labelKey: "settings-assistantsettings.about_me", keywordsKey: "settings-v2.search_about_me_keywords" },
  { category: "repositories", anchor: "repositories", labelKey: "settings-repositories.title", keywordsKey: "settings-v2.search_repositories_keywords" },
  { category: "skills", anchor: "main-tool-surface", labelKey: "settings-v2.cap_surface_title", keywordsKey: "settings-v2.cap_surface_hint" },
  { category: "skills", anchor: "tools-mcp", labelKey: "settings-v2.cap_tools_mcp_title", keywordsKey: "settings-v2.search_tools_mcp_keywords" },
  { category: "skills", anchor: "cli-skills", labelKey: "settings-v2.skills_cli_title", keywordsKey: "settings-v2.search_cli_skills_keywords" },
  { category: "skills", anchor: "saved-prompts", labelKey: "settings-savedprompts.title", keywordsKey: "settings-v2.search_saved_prompts_keywords" },
  { category: "automation", anchor: "admission", labelKey: "settings-admission.title", keywordsKey: "settings-admission.search_keywords" },
];

const norm = (s: string) => s.toLocaleLowerCase().replace(/\s+/g, "");

/** Live cross-page search across all 19 categories, shared Settings rows, and v2 controls. */
export function searchV2Settings(
  rawQuery: string,
  hasInboxSources?: boolean,
  hasWebShells?: boolean,
  taskWorkspace?: boolean,
  features?: readonly FeatureDecision[] | null,
): { categories: V2CategoryMeta[]; items: V2SearchResult[] } {
  const q = rawQuery.trim().toLocaleLowerCase();
  const compact = norm(rawQuery);
  if (!q) return { categories: [], items: [] };

  const categories = V2_CATEGORIES.filter((meta) => {
    const hay = `${meta.id} ${categoryLabel(meta)} ${categoryHint(meta)}`.toLocaleLowerCase();
    return hay.includes(q) || norm(hay).includes(compact);
  });

  const seen = new Set<string>();
  const items: V2SearchResult[] = [];
  const push = (item: V2SearchResult) => {
    if (seen.has(item.key)) return;
    seen.add(item.key);
    items.push(item);
  };

  for (const extra of V2_EXTRA_SEARCH) {
    const title = t(extra.labelKey);
    const hay = `${title} ${t(extra.keywordsKey)}`.toLocaleLowerCase();
    if (hay.includes(q) || norm(hay).includes(compact)) {
      push({
        key: `${extra.category}/${extra.anchor}/${title}`,
        category: extra.category,
        anchor: extra.anchor,
        title,
      });
    }
  }

  const shared = searchSettings(rawQuery, hasInboxSources, hasWebShells, features);
  for (const g of shared.groups) {
    const url = new URL(`/settings?tab=${encodeURIComponent(g.tab)}${g.anchor ? `#${encodeURIComponent(g.anchor)}` : ""}`, "https://example.invalid");
    const route = resolveSettingsV2Route(url, { taskWorkspace });
    const category: V2CategoryId = route?.category ?? "general";
    const integrationSub = category === "integrations" ? g.sub ?? route?.integrationSub : undefined;
    const anchor = route?.anchor ?? g.anchor;
    push({
      key: `${category}/${integrationSub ?? ""}/${anchor ?? ""}/${g.group}`,
      category,
      integrationSub,
      anchor,
      title: g.group,
      ...(g.target && { target: g.target }),
    });
  }

  return { categories, items: items.slice(0, 40) };
}

/** Lazily computes which categories currently have user-modified (non-default) settings. */
export function detectModifiedCategories(
  assistant?: Record<string, unknown> | null,
  hasHiddenModules = readModuleSwitches().some(Boolean),
): Set<V2CategoryId> {
  const modified = new Set<V2CategoryId>();
  if (hasHiddenModules) modified.add("integrations");
  try {
    if (hasModifiedAppearancePreferences()) modified.add("appearance");
    if (hasModifiedGeneralPreferences()) modified.add("general");
    if (hasModifiedShortcuts()) modified.add("shortcuts");
    if (chosen(getSidebarPrefs()) || (publicPlacementsSnapshot()?.layout.overrides.length ?? 0) > 0) {
      modified.add("interface-layout");
    }
  } catch {
    // ignore storage failures
  }
  if (assistant) {
    if (assistant.notes) modified.add("memory");
    if (assistant.memory_dreaming === true || (typeof assistant.memory_extension_standing_bytes === "number" && assistant.memory_extension_standing_bytes !== 4096)) {
      modified.add("memory");
    }
    if (assistant.main_tasks_quiet === false || assistant.idle_auto_rotate === true) modified.add("general");
    if (assistant.kb_topics === true) modified.add("knowledge");
    if (assistant.auto_supervision_mode && assistant.auto_supervision_mode !== "all") modified.add("automation");
    if (assistant.supervision_digest_enabled === true) modified.add("automation");
    if (assistant.stale_todo_enabled === false
      || assistant.stale_todo_after_minutes !== undefined && assistant.stale_todo_after_minutes !== 1440
      || assistant.stale_todo_brief_after_minutes !== undefined && assistant.stale_todo_brief_after_minutes !== 4320
      || assistant.stale_todo_owner_after_minutes !== undefined && assistant.stale_todo_owner_after_minutes !== 10080) {
      modified.add("automation");
    }
    if (typeof assistant.workspace_cleanup_retention === "string" && assistant.workspace_cleanup_retention && assistant.workspace_cleanup_retention !== "24h") {
      modified.add("automation");
    }
    if ((typeof assistant.todos_v2_auto_seen === "string" && assistant.todos_v2_auto_seen !== "all_autonomous")
      || (typeof assistant.todos_v2_pending_review_sla_hours === "number" && assistant.todos_v2_pending_review_sla_hours !== 24)
      || (typeof assistant.todos_v2_can_wait_sla_hours === "number" && assistant.todos_v2_can_wait_sla_hours !== 48)
      || assistant.todos_v2_fold_children === false
      || (typeof assistant.todos_v2_quiet_hours === "string" && assistant.todos_v2_quiet_hours.trim() !== "")
      || (typeof assistant.todos_v2_digest_window_minutes === "number" && assistant.todos_v2_digest_window_minutes !== 0)) {
      modified.add("automation");
    }
    if (assistant.default_permission_mode && assistant.default_permission_mode !== "default") modified.add("safety");
    if (assistant.owner_reply_approval === true) modified.add("safety");
    if (assistant.meeting_attendance_default && assistant.meeting_attendance_default !== "off") modified.add("integrations");
    if (typeof assistant.main_compact_window === "number" && assistant.main_compact_window !== 400_000) modified.add("models");
  }
  const decisions = Array.isArray(assistant?.features)
    ? (assistant.features as FeatureDecision[])
    : undefined;
  let sidebarLocalChoice: boolean | null = null;
  try {
    sidebarLocalChoice = localUILabChoice("sidebar_keep_place");
  } catch {
    // ignore storage failures
  }
  const sidebarDecision = decisions?.find((d) => d.id === "sidebar_keep_place");
  const sidebarHubValue = assistant?.sidebar_keep_place;
  // An upgraded hub can return the field as null while this browser still keeps a pre-upgrade local choice.
  // ui-lab-source resolves `raw ?? local ?? channel`, so that local choice stays the effective value until the
  // hub stores one; it must count as modified even when the decision projection is present (#35626 review).
  const sidebarLocalWins = typeof sidebarHubValue !== "boolean" && sidebarLocalChoice !== null;
  const sidebarKeepPlaceModified = sidebarDecision
    ? sidebarDecision.source === "override" || typeof sidebarHubValue === "boolean" || sidebarLocalWins
    : typeof sidebarHubValue === "boolean" || sidebarLocalWins;
  if (sidebarKeepPlaceModified) {
    const placed = resolveFeaturePlacement("sidebar_keep_place", decisions);
    modified.add(placed.placement === "advanced" ? placed.target.category : "labs");
  }
  const highlightsDecision = decisions?.find((d) => d.id === "agents_highlights");
  const agentsHighlightsModified = highlightsDecision
    ? highlightsDecision.source === "override"
    : assistant?.agents_highlights === true;
  if (agentsHighlightsModified) {
    const placed = resolveFeaturePlacement("agents_highlights", decisions);
    modified.add(placed.placement === "advanced" ? placed.target.category : "labs");
  }
  return modified;
}
