// Settings v2's sidebar destinations and compatibility with saved Settings links (#23352).
import { parseSettingsPath } from "../deep-links";
import type { AgentTab, CoreTab } from "../settings-href";
import { decodeURIComponentSafe } from "../uri";
import { compactionSingleEditorLab } from "./compaction-single-editor-lab";

export const SETTINGS_CATEGORY_GROUPS = {
  preferences: ["general", "appearance", "interface-layout", "notifications", "shortcuts"],
  intelligence: ["assistant", "memory", "knowledge", "automation", "safety", "background-ai"],
  capabilities: ["models", "agents", "repositories", "skills", "integrations"],
  system: ["devices", "hub", "labs"],
} as const;

export type SettingsCategoryId = (typeof SETTINGS_CATEGORY_GROUPS)[keyof typeof SETTINGS_CATEGORY_GROUPS][number];
export type SettingsV2Route = Readonly<{ category: SettingsCategoryId; anchor?: string; integrationSub?: string }>;

const CATEGORIES = Object.values(SETTINGS_CATEGORY_GROUPS).flat();
const moduleRoute = (id: string): SettingsV2Route => ({ category: "integrations", integrationSub: `builtin_module:${id}` });
const VOICE = moduleRoute("voice");
const RECORDING = moduleRoute("recording");
const TASK_WORKSPACE = moduleRoute("task-workspace");
const RECOVERY = { category: "hub", anchor: "hub-recovery" } as const;
const LEGACY_TABS = new Map<string, SettingsV2Route>(Object.entries({
  system: { category: "hub" },
  recovery: RECOVERY,
  messaging: { category: "notifications" },
  persona: { category: "assistant" },
  avatar: { category: "assistant", anchor: "avatar" },
  managers: { category: "assistant", anchor: "managers" },
  prompts: { category: "skills", anchor: "saved-prompts" },
  advanced: { category: "safety" },
  translate: { category: "general", anchor: "settings-translation" },
  "model-config": { category: "models", anchor: "settings-model-config" },
  claude: { category: "agents", anchor: "settings-claude" },
  codex: { category: "agents", anchor: "settings-codex" },
  agy: { category: "agents", anchor: "settings-agy" },
  omp: { category: "agents", anchor: "settings-omp" },
  grok: { category: "agents", anchor: "settings-grok" },
  channels: { category: "integrations" },
  connectors: { category: "integrations" },
  extensions: { category: "integrations" },
  plugins: { category: "integrations" },
  sources: { category: "integrations" },
  sent: { category: "integrations" },
  voice: VOICE,
  meetings: RECORDING,
  recordings: RECORDING,
  "weekly-review": moduleRoute("weekly-review"),
  "task-workspace": TASK_WORKSPACE,
} satisfies Record<Exclude<CoreTab, SettingsCategoryId> | AgentTab, SettingsV2Route> & Record<string, SettingsV2Route>));

// Fragments that identify a page on their own, including sections moved out of General, Advanced or Persona.
// Other fragments keep their original spelling and use the destination of their tab.
const ANCHORED_CATEGORIES = {
  general: ["settings-translation", "translate-allow", "translate-auto", "translate-model", "translate-reply-display", "templates", "template-default", "template-import", "about-persona"],
  appearance: [
    "appearance", "theme", "text-size", "chat-width", "chat-composer-width", "surface-style", "glass-translucency", "theme-color", "extension-theme",
    "typography", "font", "icons-nav", "agent-icon-backdrop", "agent-engine-badge", "sidebar-icons", "sidebar-pages", "sidebar-visibility",
    "phone-nav", "turn-loading", "turn-loading-icon", "turn-loading-surface", "assistant-token-speed", "conversation-topics-bar", "nav-rail-side",
    "recent-chats", "directions-max-visible", "directions-order", "sidebar-time-sort", "sidebar-usage", "sidebar-usage-alert", "usage",
    "sidebar-keep-place",
  ],
  "interface-layout": ["interface-layout"],
  notifications: ["messages-entry", "messages-sources", "messages-collab", "messages-collab-lark", "messages-collab-lark-template", "messages-agents", "system", "notify-system", "notify-quiet", "done", "attention-decay", "extension-alerts", "read-group"],
  shortcuts: ["shortcuts-all", "shortcuts-terminal"],
  assistant: ["avatar", "managers"],
  memory: [
    "knows", "memory-files", "memory-turn-display", "memory-turn-display-switch",
    "memory-dreaming", "memory-dreaming-switch", "standing-memory", "direction-notes", "task-lessons",
    "memory-quality", "memory-quality-repeat-memory-cooldown", "memory-quality-preference-source-evidence",
    "memory-quality-task-outcome-evidence", "memory-quality-style-regression-gate", "memory-quality-weighted-lexical-ranking",
    "memory-quality-unique-project-alias", "memory-quality-budget-fairness", "memory-quality-quality-report",
  ],
  knowledge: ["knowledge-topics", "knowledge-items", "knowledge-messages", "knowledge-docs", "knowledge-source-overrides"],
  automation: [
    "proactive", "routines", "watches", "park-watch-auto-approve", "watch-stall-guard", "inbox-twin", "quiet-tasks", "background-folded", "follow-up-behavior",
    "relay-replies", "recent-task-chats", "next-suggestions", "dashboards", "main-auto-rotate", "auto-fresh-segment",
    "dispatch-tasks", "admission", "admission-gate", "start-requested", "workspace-preference", "workspace-cleanup-retention", "workspace-naming", "task-trust", "task-attention", "reply-wake-default", "task-workspace-moved", "task-workspace-enable", "agents", "wait-until", "inbox-todo-forward",
    "advanced-automation", "main-supervises", "auto-supervision-mode", "supervision-triage",
    "supervision-digest", "supervision-batch-minutes", "supervision-todo-interval-minutes", "supervision-dedup-window-minutes",
    "delivery-gate",
    "accept-goal-landing-check", "accept-unlanded-followup", "handoff-requires-structure",
    "stale-todo-enabled", "stale-todo-after-minutes", "stale-todo-brief-after-minutes", "stale-todo-owner-after-minutes",
    "orchestration-policy", "prompt-runtime-slim", "prompt-context-dedup", "prompt-worker-slim", "schedule-conclusion-relay",
    "schedule-launcher-fallback",
    "claude-interactive", "triage", "triage-decide", "triage-auto-continue",
    "triage-wake", "triage-tool-loop", "triage-closeout", "triage-closeout-ask", "triage-reply-reminder",
  ],
  safety: [
    "default-permissions", "outward-confirmation", "readonly-mode", "approval-mirror-main", "rule-suggestions", "owner-reply-approval",
    "standing-authorizations", "assistant-write-boundary", "coding-agent-permission", "coding-agent-role-permissions", "agent-approval-routing",
  ],
  "background-ai": [],
  models: [
    "settings-providers", "settings-model-config", "settings-runtimes", "settings-execution-channels",
    "settings-model-groups", "model-profiles", "discovered-tools", "settings-discovered-tools", "execution-channels",
    "main-compact-window", "idle-auto-compact", "agy-idle-auto-compact", "idle-release",
  ],
  agents: ["settings-claude", "settings-codex", "settings-agy", "settings-omp", "settings-grok", "agent-preferences", "agent-open", "agent-default-view", "agent-details", "workflow-board", "highlights"],
  repositories: ["repositories", "repository-mirror-defaults", "repository-mirror-default-mode", "repository-mirror-default-interval"],
  skills: ["skills", "cli-skills", "saved-prompts", "context-budget", "tools-mcp", "main-tool-surface"],
  integrations: ["integrations"],
  devices: ["devices", "this-browser", "hub-address", "computers", "install-app", "disconnect"],
  hub: ["hub-recovery", "hub-version", "hub-update", "hubs"],
  labs: ["labs"],
} satisfies Record<SettingsCategoryId, readonly string[]>;

const ANCHORS = new Map<string, SettingsV2Route>([
  ...CATEGORIES.flatMap((category) => ANCHORED_CATEGORIES[category].map(
    (anchor): [string, SettingsV2Route] => [anchor, { category }],
  )),
  // The old Hub "Agents" card wrapped the workflow board; its group anchor now lands on the row itself.
  ["agent-group", { category: "agents", anchor: "workflow-board" }],
  ["meetings", RECORDING],
  ["meeting-reminders", RECORDING],
  ["voice-dictation", VOICE],
  ["recordings", RECORDING],
  ["task-workspace-settings", TASK_WORKSPACE],
]);
const LEGACY_SECTION_TABS = new Set(["general", "advanced", "persona", "assistant"]);
const COMPACTION_ANCHORS = new Set([
  "auto-compaction",
  "main-compact-window",
  "idle-auto-compact",
  "agy-idle-auto-compact",
  "idle-release",
]);

function tabRoute(tab: string | null): SettingsV2Route | undefined {
  const category = CATEGORIES.find((id) => id === tab);
  if (category) return { category };
  return tab ? LEGACY_TABS.get(tab) : undefined;
}

/** Read a Settings address after removing the app's base path. The page still owns its detail query parameters. */
export function resolveSettingsV2Route(
  { pathname, search, hash }: Pick<URL, "pathname" | "search" | "hash">,
  {
    taskWorkspace = false,
    fallbackToGeneral = true,
    compactionSingleEditor = compactionSingleEditorLab(),
  } = {},
): SettingsV2Route | null {
  if (pathname !== "/settings" && !pathname.startsWith("/settings/")) return null;
  const query = new URLSearchParams(search);
  const [, , pathTab] = pathname.split("/");
  const tab = (parseSettingsPath(pathname)?.tab ?? decodeURIComponentSafe(pathTab ?? "")) || query.get("tab");
  const fragment = hash.startsWith("#") ? hash.slice(1) : "";
  const anchor = /^[A-Za-z0-9_-]+$/.test(fragment) ? fragment : undefined;

  if (tab === "hub") {
    if (pathname === "/settings/hub/recovery" || query.get("page") === "recovery") {
      return anchor ? { ...RECOVERY, anchor } : RECOVERY;
    }
    if (anchor === "mirrors" || (!hash && query.has("manager"))) return { category: "integrations", anchor: "mirrors" };
  }

  const route = tabRoute(tab);
  const compactionAnchor = Boolean(compactionSingleEditor && anchor && COMPACTION_ANCHORS.has(anchor));
  if (!fallbackToGeneral && !route && (tab || !anchor || (!ANCHORS.has(anchor) && !compactionAnchor))) return null;
  const selected = route ?? { category: "general" };
  if (!anchor) return selected;
  if (tab === "task-workspace") {
    if (anchor === "repositories") return { category: "repositories", anchor };
    if (anchor === "workspace-naming" || anchor === "workspace-preference") return { category: "automation", anchor };
  }
  if (selected.category === "integrations" && anchor === "lark") return { ...selected, anchor: "lark-display" };
  // An explicit detail page owns its fragments, including when it reuses a Settings section's name.
  const legacyAnchored = anchor === "direction-notes" && taskWorkspace
    ? TASK_WORKSPACE
    : ANCHORS.get(anchor);
  // about-persona moved out of Hub to General, read-group (Manual mark as read) to Notifications and
  // workflow-board to Agents (#44167): old /settings/hub#… links still land on the anchor's new owner.
  const movedFromHub = selected.category === "hub" &&
    (anchor === "about-persona" || anchor === "read-group" || anchor === "workflow-board" || anchor === "agent-group");
  const legacyCanMove = !route || LEGACY_SECTION_TABS.has(tab ?? "") || movedFromHub;
  const legacyDestination: SettingsV2Route = { ...((legacyCanMove && legacyAnchored) || selected), anchor };

  if (compactionAnchor) {
    // Under the single-editor trial, legacy compaction bookmarks move to Automation unless the
    // legacy destination is Models and the address names an explicit model detail (purpose/launcher/add).
    const explicitModelDetail = Boolean(
      query.get("purpose") || query.get("launcher") || query.get("add") === "1",
    );
    const eligibleSource = !route || LEGACY_SECTION_TABS.has(tab ?? "") || legacyDestination.category === "models";
    if (eligibleSource && !(legacyDestination.category === "models" && explicitModelDetail)) {
      return { category: "automation", anchor };
    }
  }
  return legacyDestination;
}
