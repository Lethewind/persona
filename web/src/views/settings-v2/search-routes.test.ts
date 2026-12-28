import { describe, expect, it } from "vitest";
import { t } from "../../i18n";
import { resolveSettingsV2Route, type SettingsV2Route } from "../../lib/settings/compat-routes";
import { LOCAL_SHORTCUTS, SHORTCUTS } from "../../lib/shortcut-catalog";
import { MODULES } from "../../modules";
import { requestedModelsPage } from "../settings/models-pages";
import type { Tab } from "../settings/nav";
import { SEARCH_INDEX, searchSettings, type SearchGroup } from "../settings/search";
import { detectModifiedCategories, searchV2Settings, V2_EXTRA_SEARCH } from "./registry";

// The rendered owners in CategoryContent and its pages, independent of the compatibility map.
// Include unchanged routes so a new indexed address requires an explicit ownership decision.
const owners: readonly [tab: Tab, route: SettingsV2Route, anchors: readonly string[]][] = [
  ["general", { category: "general" }, [
    "general-basics", "language", "account-language", "reply-motion", "starred-messages", "needs-you-auto-open",
    "main-chat-return-position", "start-page", "open-on", "settings-translation", "translate-allow", "translate-auto", "translate-model",
    "translate-reply-display", "templates", "about-persona",
  ]],
  ["general", { category: "appearance" }, ["recent-chats", "sidebar-usage", "sidebar-usage-alert", "usage", "sidebar-pages"]],
  ["general", { category: "agents" }, ["agent-preferences", "agent-open", "agent-default-view", "agent-details"]],
  ["general", { category: "devices" }, ["this-browser", "hub-address", "computers", "install-app", "disconnect"]],
  ["general", { category: "hub" }, ["hubs"]],
  ["general", { category: "safety" }, ["outward-confirmation"]],
  ["appearance", { category: "appearance" }, [
    "appearance", "theme", "surface-style", "theme-color", "reply-highlight", "extension-theme", "typography", "text-size", "chat-width", "chat-composer-width", "tray-height", "font",
    "icons-nav", "agent-icon-backdrop", "agent-engine-badge", "sidebar-icons", "directions-max-visible", "directions-order", "sidebar-time-sort", "phone-nav", "turn-loading",
    "turn-loading-icon", "turn-loading-surface", "assistant-token-speed", "conversation-topics-bar", "nav-rail-side",
  ]],
  ["persona", { category: "automation" }, [
    "inbox-twin", "routines", "watches", "park-watch-auto-approve", "watch-stall-guard", "quiet-tasks", "background-folded", "follow-up-behavior",
    // relay-replies was retired into the unified default background fold (#35466); old deep links still resolve via
    // compat-routes, but it is no longer a current searchable anchor.
    "recent-task-chats", "next-suggestions", "dashboards", "start-requested", "workspace-preference", "workspace-cleanup-retention", "workspace-naming", "task-trust", "task-attention",
    "reply-wake-default",
    "agents", "wait-until", "inbox-todo-forward", "advanced-automation", "main-supervises", "auto-supervision-mode", "supervision-triage",
    "supervision-digest", "delivery-gate", "orchestration-policy", "prompt-runtime-slim", "prompt-context-dedup", "prompt-worker-slim", "schedule-conclusion-relay", "schedule-launcher-fallback",
    "claude-interactive", "main-auto-rotate", "auto-fresh-segment", "triage", "triage-decide",
    "triage-auto-continue", "triage-wake", "triage-tool-loop", "triage-closeout", "triage-closeout-ask", "triage-reply-reminder",
    // Landing guards sit on their own line a few stable lines below the prompt/schedule line
    // where upstream keeps appending anchors, so those appends merge without touching this block.
    "accept-goal-landing-check", "accept-unlanded-followup", "handoff-requires-structure",
    "stale-todo-enabled", "stale-todo-after-minutes", "stale-todo-brief-after-minutes", "stale-todo-owner-after-minutes",
  ]],
  ["persona", { category: "models" }, ["main-compact-window", "idle-auto-compact", "agy-idle-auto-compact", "idle-release"]],
  ["persona", { category: "safety" }, [
    "coding-agent-permission", "coding-agent-role-permissions", "agent-approval-routing", "default-permissions", "readonly-mode", "approval-mirror-main", "rule-suggestions", "owner-reply-approval", "standing-authorizations",
  ]],
  ["persona", { category: "memory" }, ["knows", "memory-dreaming", "memory-turn-display", "standing-memory", "direction-notes", "task-lessons"]],
  ["persona", { category: "repositories" }, ["repositories", "repository-mirror-defaults"]],
  ["persona", { category: "skills" }, ["skills"]],
  ["persona", { category: "assistant" }, ["runs-on", "runs-on-machine", "runs-on-cwd"]],
  ["avatar", { category: "assistant" }, ["avatar"]],
  ["hub", { category: "hub" }, [
    "hub-recovery", "hub-version", "hub-channel", "hub-check-interval", "hub-update", "hub-auto-update", "hub-computer-auto-update", "hub-hide-update-notice", "hub-dev-backup", "hub-sharing-site",
  ]],
  ["models", { category: "models" }, [
    "settings-providers", "settings-model-config", "settings-voice-model", "settings-runtimes", "settings-execution-channels", "settings-model-groups", "model-profiles",
  ]],
  ["agents", { category: "agents" }, [
    "workflow-board",
    "settings-claude", "settings-codex", "settings-agy", "settings-omp", "settings-grok", "turn-changes-card",
    "botmux-display", "botmux-transcript-format", "agents-sort-by-activity", "herdr-tab-session-name",
    "agents-keep-seen-unread", "quiet-agent-introduced-unread", "quiet-background-unread", "quiet-routine-task-unread",
    "quiet-unread-origins", "quiet-unread-prefixes", "quiet-unread-settle-hours", "settings-herdr-sessions", "hide-dispatched-agents",
  ]],
  ["knowledge", { category: "knowledge" }, [
    "knowledge-topics", "knowledge-topics-switch", "knowledge-items", "knowledge-messages", "knowledge-docs", "knowledge-source-overrides",
  ]],
  ["messaging", { category: "notifications" }, ["messages-entry", "messages-sources", "messages-collab", "messages-agents"]],
  ["notifications", { category: "notifications" }, [
    "system", "notify-system", "notify-system-always", "notify-sound", "notify-urgent-computers", "notify-input",
    "done", "notify-quiet", "low-distraction", "attention-decay", "extension-alerts", "read-group",
  ]],
  ["shortcuts", { category: "shortcuts" }, [
    "shortcuts-all", "shortcuts-terminal", ...[...SHORTCUTS, ...LOCAL_SHORTCUTS].map((shortcut) => `shortcut-${shortcut.id}`),
  ]],
  ["labs", { category: "labs" }, [
    "labs", "verify-drawer-lab", "review-report-lab", "readable-work-rows-lab", "session-insights-lab",
    "meeting-auto-join-lab",
    "online-meetings-lab",
    "compaction-single-editor-lab",
    "task-detail-tabs-lab",
    "collaboration-workspace-lab",
    "configuration-assistant-main-context-menu-main_context_menu",
    "configuration-assistant-timeline-highlights-timeline_highlights",
    "configuration-assistant-agents-highlights-agents_highlights",
    "configuration-sidebar-keep-place-keep_place",
    "configuration-kb-topic-tree-topic_tree",
    "configuration-terminal-local-output-local_output",
    "health-main-chat-lab",
  ]],
  ["devices", { category: "devices" }, ["devices", "browser-extension"]],
  ["integrations", { category: "integrations" }, [
    "", "mirrors", "mail", "lark-display", "sent", "inbox-sources", "inbox-todo-forward", "integrations",
    "meetings", "meeting-companion", "meeting-reminders", "recordings", "voice-dictation",
    "configuration-channel-routing-feishu-thread_mode", "configuration-channel-routing-feishu-private_policy", "configuration-channel-routing-feishu-group_policy", "configuration-channel-routing-feishu-thread_idle_hours",
  ]],
];

const keyOf = ({ tab, anchor }: SearchGroup) => `${tab}#${anchor}`;
const routeByKey = new Map<string, SettingsV2Route>(owners.flatMap(([tab, route, anchors]) =>
  anchors.map((anchor) => [`${tab}#${anchor}`, route] as const),
));
const address = ({ tab, anchor }: SearchGroup) =>
  new URL(`/settings?tab=${tab}${anchor ? `#${anchor}` : ""}`, "https://example.invalid");

function verifyResult(group: SearchGroup, route: SettingsV2Route, hasInboxSources = false, taskWorkspace = false) {
  expect(resolveSettingsV2Route(address(group), { taskWorkspace }), keyOf(group)).toEqual({
    ...route,
    ...(group.anchor && { anchor: group.anchor }),
  });
  expect(searchV2Settings(group.group, hasInboxSources, true, taskWorkspace).items, keyOf(group)).toContainEqual(
    expect.objectContaining({
      category: route.category,
      anchor: group.anchor,
      integrationSub: group.sub ?? route.integrationSub,
      title: group.group,
    }),
  );
}

describe("Settings v2 search destinations", () => {
  it("holds every shared anchor to its audited page and preserves detail links", () => {
    expect(new Set(SEARCH_INDEX.map(keyOf))).toEqual(new Set(routeByKey.keys()));

    for (const group of SEARCH_INDEX) {
      const hasInboxSources = group.sub?.startsWith("-sources") ?? false;
      if (group.anchor === "mail" && !MODULES.length) continue;
      expect(searchSettings(group.group, hasInboxSources, true).groups, keyOf(group)).toContainEqual(group);
      verifyResult(group, routeByKey.get(keyOf(group))!, hasInboxSources);
    }
  });

  it.each([
    ["settings-assistantsettings.dictation_engine", "voice", "voice-dictation"],
    ["settings-assistantsettings.meeting_attendance", "recording", "meetings"],
    ["settings-assistantsettings.meeting_transcription_title", "recording", "meetings"],
    ["settings-assistantsettings.meeting_companion_title", "recording", "meeting-companion"],
    ["settings-assistantsettings.meeting_quiet_reminder", "recording", "meeting-reminders"],
    ["settings-assistantsettings.recordings_title", "recording", "recordings"],
  ])("opens %s in its capability detail", (key, module, anchor) => {
    expect(searchV2Settings(t(key)).items).toContainEqual(expect.objectContaining({
      category: "integrations", integrationSub: `builtin_module:${module}`, anchor, title: t(key),
    }));
  });

  it("holds every v2-only index entry to the page with its group or row", () => {
    const extraOwners: Record<string, SettingsV2Route["category"]> = {
      // AppearanceCustomization + AppearancePage (and its Show in sidebar & More group)
      "ui-customization": "appearance", "safe-ui-escape": "appearance", "scroll-mode": "appearance", "sidebar-visibility": "appearance",
      "interface-layout": "interface-layout",
      // MemoryPage, RepositoriesPage, SkillsPage, AutomationPage (Admission subpage)
      knows: "memory", repositories: "repositories", "main-tool-surface": "skills", "tools-mcp": "skills", "cli-skills": "skills", "saved-prompts": "skills", admission: "automation", "admission-global": "automation", "admission-per-machine": "automation",
    };
    expect(new Set(V2_EXTRA_SEARCH.map(({ anchor }) => anchor))).toEqual(new Set(Object.keys(extraOwners)));
    for (const { anchor, labelKey } of V2_EXTRA_SEARCH) {
      expect(searchV2Settings(t(labelKey)).items).toContainEqual(
        expect.objectContaining({ anchor, category: extraOwners[anchor], title: t(labelKey) }),
      );
    }
    for (const query of ["compact focus", "preset", "简洁聚焦", "预设"]) {
      expect(searchV2Settings(query).items).toContainEqual(
        expect.objectContaining({ category: "interface-layout", anchor: "interface-layout" }),
      );
    }
  });

  it("routes conditional search entries to their owning pages", () => {
    const shell = searchSettings(t("settings-webshell.label"), false, true).groups.find(({ anchor }) => anchor === "web-shell")!;
    verifyResult(shell, { category: "appearance" });

    const directions = SEARCH_INDEX.find(({ anchor }) => anchor === "direction-notes")!;
    verifyResult(directions, { category: "integrations", integrationSub: "builtin_module:task-workspace" }, false, true);

    for (const anchor of ["workspace-preference", "workspace-cleanup-retention", "workspace-naming"]) {
      const entry = SEARCH_INDEX.find((item) => item.anchor === anchor)!;
      verifyResult(entry, { category: "automation" }, false, false);
      verifyResult(entry, { category: "automation" }, false, true);
    }

    for (const module of MODULES) {
      const sub = `builtin_module:${module.id}`;
      const entry = searchSettings(module.title()).groups.find((item) => item.sub === sub);
      expect(entry, sub).toBeDefined();
      verifyResult(entry!, { category: "integrations" });
    }

    for (const entry of MODULES.flatMap((module) => module.settingsSearch ?? [])) {
      const group = searchSettings(entry.group()).groups.find((item) => item.anchor === entry.anchor);
      expect(group, entry.anchor).toBeDefined();
      verifyResult(group!, { category: "models" });
      expect(requestedModelsPage("", `#${entry.anchor}`, null)).toBe(entry.modelsPage);
    }
  });

  it("keeps legacy compaction search on persona while routing Settings v2 search and Modified-only to Automation when single-editor trial is on", () => {
    const compactionAnchors = [
      "main-compact-window",
      "idle-auto-compact",
      "agy-idle-auto-compact",
      "idle-release",
    ] as const;

    // Trial OFF: V2 search and Modified-only stay on Models.
    for (const anchor of compactionAnchors) {
      const entry = SEARCH_INDEX.find((item) => item.anchor === anchor)!;
      expect(searchSettings(entry.group).groups, anchor).toContainEqual(expect.objectContaining({ tab: "persona", anchor }));
      expect(searchV2Settings(entry.group, false, true, false, null, false).items, anchor).toContainEqual(
        expect.objectContaining({ category: "models", anchor }),
      );
    }
    const offModified = detectModifiedCategories({ main_compact_window: 250_000 }, false, false);
    expect(offModified.has("models")).toBe(true);
    expect(offModified.has("automation")).toBe(false);
    expect(detectModifiedCategories({ main_compact_window: 0 }, false, false).has("models")).toBe(true);

    // Trial ON: legacy search stays on persona, V2 search and Modified-only move to Automation.
    for (const anchor of compactionAnchors) {
      const entry = SEARCH_INDEX.find((item) => item.anchor === anchor)!;
      expect(searchSettings(entry.group).groups, anchor).toContainEqual(expect.objectContaining({ tab: "persona", anchor }));
      expect(searchV2Settings(entry.group, false, true, false, null, true).items, anchor).toContainEqual(
        expect.objectContaining({ category: "automation", anchor }),
      );
      expect(
        searchV2Settings(entry.group, false, true, false, null, true).items.some(
          (item) => item.category === "models" && item.anchor === anchor,
        ),
        anchor,
      ).toBe(false);
    }

    const onModified = detectModifiedCategories({ main_compact_window: 250_000 }, false, true);
    expect(onModified.has("automation")).toBe(true);
    expect(onModified.has("models")).toBe(false);

    for (const customized of [
      { main_compact_window: 0 },
      { idle_auto_compact: false },
      { idle_auto_compact_minutes: 45 },
      { idle_auto_compact_tokens: 450_000 },
      { agy_idle_auto_compact: false },
      { agy_idle_auto_compact_minutes: 15 },
      { agy_idle_auto_compact_tokens: 250_000 },
      { idle_release_minutes: 35 },
    ]) {
      const set = detectModifiedCategories(customized, false, true);
      expect(set.has("automation"), JSON.stringify(customized)).toBe(true);
      expect(set.has("models"), JSON.stringify(customized)).toBe(false);
    }
    expect(detectModifiedCategories({
      main_compact_window: 400_000,
      idle_auto_compact: true,
      idle_auto_compact_minutes: 30,
      idle_auto_compact_tokens: 300_000,
      agy_idle_auto_compact: true,
      agy_idle_auto_compact_minutes: 10,
      agy_idle_auto_compact_tokens: 200_000,
      idle_release_minutes: 20,
    }, false, true).has("automation")).toBe(false);
  });
});
