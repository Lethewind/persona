/// <reference types="node" />
// The settings search's index (audit item 18): every setting a page shows by a fixed label is found by that label, in
// every language, and every entry lands on something a page draws.
import { readdirSync, readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";

const read = (path: string) => readFileSync(new URL(path, import.meta.url), "utf8");

// The pages the search covers, by the files that draw their rows. Lists of things (connectors, channels, extensions,
// assistants, purposes, profiles) are named by what is in them, not by fixed labels, and are left out.
const PAGES = [
  "../settings-v2/GeneralPage.tsx",
  "./About.tsx",
  "./Devices.tsx",
  "./LocalApprovalSettings.tsx",
  "./ModelProviders.tsx",
  "./LookSettings.tsx",
  "./LanguageRow.tsx",
  "./AccountLanguageRow.tsx",
  "./TranslationSettings.tsx",
  "./AgentOpenSetting.tsx",
  "./TerminalModeSetting.tsx",
  "./SidebarPages.tsx",
  "./AssistantSettings.tsx",
  "./PromptSlimSwitches.tsx",
  "./WorkspaceCleanupRetention.tsx",
  "./InboxTwinSettings.tsx",
  "./AgentAutoNaming.tsx",
  "./TaskTrust.tsx",
  "./StandingAuthorizations.tsx",
  "./Repositories.tsx",
  "./Skills.tsx",
  "./TriageSettings.tsx",
  "./NotificationSettings.tsx",
  "./WebPushSettings.tsx",
  "./ShortcutSettings.tsx",
  "./HubSettings.tsx",
  "./AgentGroup.tsx",
  "./ExtensionDownloadMirrors.tsx",
  "./KnowledgeTopics.tsx",
  "./KnowledgeSelection.tsx",
];
// The helpers some pages read their words through: name → the catalog key it puts before its argument.
const WRAPPERS: Record<string, string> = { text: "settings-knowledge.", word: "settings-assistantsettings.trust_" };
// Row labels that are not settings, with why.
const NOT_SETTINGS: Record<string, string> = {
  "settings-desktop.open": "opens the native Desktop app's local options window",
  "settings-notifications.load_failed": "the row that says the page could not be read, with its retry",
  "settings-assistantsettings.cache_keepalive": "a recovery row mounted only while a persisted cache keepalive value differs from the Hub default",
  "settings-assistantsettings.work_guide": "a recovery row mounted only while the persisted work_guide value differs from the Hub default",
};

/** From `from` (just after an opening "{" or after "<Row"), the index of the "}" or ">" that closes it, past nested braces and strings. */
function closing(source: string, from: number, end: "}" | ">"): number {
  let depth = 0;
  for (let i = from; i < source.length; i++) {
    const c = source[i];
    if (c === '"' || c === "'" || c === "`") {
      for (i++; i < source.length && source[i] !== c; i++) if (source[i] === "\\") i++;
    } else if (c === "{") depth++;
    else if (c === "}" && depth-- === 0 && end === "}") return i;
    else if (c === ">" && depth === 0 && end === ">") return i;
  }
  return source.length;
}

/** The catalog keys of every `<Row label={…}>` in `source` whose label is a fixed string (no values put in it). */
function rowLabelKeys(source: string): string[] {
  const keys: string[] = [];
  for (const m of source.matchAll(/<Row\b/g)) {
    const tag = source.slice(m.index, closing(source, m.index + m[0].length, ">"));
    const at = tag.search(/\slabel=\{/);
    if (at < 0) continue;
    const start = tag.indexOf("{", at) + 1;
    const label = tag.slice(start, closing(tag, start, "}"));
    for (const k of label.matchAll(/\b(t|text|word)\("([^"]+)"\)/g)) keys.push(k[1] === "t" ? k[2] : WRAPPERS[k[1]] + k[2]);
  }
  return keys;
}

// TriageSettings draws its follow-up rows from a list (#28349): each field's row is labelled by its catalog key and
// anchored by its name. Its fields as the page lists them, while the page still draws them that way.
const triage = read("./TriageSettings.tsx");
const triageFields = triage.includes("const label = t(`settings-triagesettings.${field}`);") &&
  triage.includes('<Row anchor={`triage-${field.replaceAll("_", "-")}`} label={label}')
  ? Array.from(/const FOLLOW_UP = \[([^\]]*)\]/.exec(triage)?.[1].matchAll(/"([^"]+)"/g) ?? [], (m) => m[1])
  : [];
const labels = [...new Set([...PAGES.flatMap((p) => rowLabelKeys(read(p))), ...triageFields.map((f) => `settings-triagesettings.${f}`)])]
  .filter((k) => !(k in NOT_SETTINGS));
const views = new URL("../", import.meta.url);
const sources = (readdirSync(views, { recursive: true }) as string[])
  .filter((f) => f.endsWith(".tsx") && !f.includes(".test."))
  .map((f) => readFileSync(new URL(f, views), "utf8"))
  .concat(read("../../modules/mail/MailSettings.tsx"))
  // Advanced › Appearance's extension theme row is drawn by ui/ExtensionThemePicker.tsx when a theme is installed
  .concat(readFileSync(new URL("../../ui/ExtensionThemePicker.tsx", import.meta.url), "utf8"))
  .join("\n");

// The index reads t() at module scope, just as it does after the page loads its catalog. Build an independent
// fixture for each language during collection; these tests check the index, not cold module-loading latency.
async function inLanguage(lang: string) {
  vi.resetModules();
  const { initI18n, t } = await import("../../i18n");
  await initI18n(lang);
  const { SEARCH_INDEX, searchSettings } = await import("./search");
  const { registerModule, resetModulesForTest } = await import("../../core/module-host");
  return { lang, t, SEARCH_INDEX, searchSettings, registerModule, resetModulesForTest };
}
const languages: Awaited<ReturnType<typeof inLanguage>>[] = [];
// resetModules changes the registry: constructing these fixtures concurrently would mix their catalogs.
for (const lang of ["en", "zh-Hans", "ja"]) languages.push(await inLanguage(lang));
const [english, chinese] = languages;

it.each(languages)("finds the ongoing Health conversation in $lang", ({ searchSettings, t }) => {
  const title = t("settings-labs.health_main_chat_title");
  expect(searchSettings(title).groups).toEqual(expect.arrayContaining([expect.objectContaining({ anchor: "health-main-chat-lab" })]));
});

const { SHORTCUTS } = await import("../../lib/shortcuts");
const { LOCAL_SHORTCUTS } = await import("../../lib/shortcuts-edit");
const { TERMINAL_LABS_ID } = await import("../../lib/labs-terminal");
const terminalLocalOutputAnchor = "configuration-terminal-local-output-local_output";
// PromptSlimRows draws one row per field of PROMPT_SLIM_FIELDS, anchored from its own table. Each field's anchors are read
// from what it draws with only that switch reported, not listed here: a hand list here missed new switches (#30661, #30660).
const { PROMPT_SLIM_FIELDS, PromptSlimRows } = await import("./PromptSlimSwitches");
const { createElement } = await import("react");
const { renderToStaticMarkup } = await import("react-dom/server");
const slimAnchors = new Map(PROMPT_SLIM_FIELDS.map((field) => {
  const html = renderToStaticMarkup(createElement(PromptSlimRows, { info: { [field]: false }, onChange: () => {} }));
  return [field, Array.from(html.matchAll(/data-settings-row="([^"]*)"/g), (m) => m[1])] as const;
}));
const slimDrawn = new Set([...slimAnchors.values()].flat());

describe("the settings search's index", () => {
  it.each(languages)("finds both Advanced pages by name and task in $lang", ({ lang, t, searchSettings }) => {
    const tasks = { en: ["pairing", "manage assistants"], "zh-Hans": ["设备配对", "助手管理"], ja: ["ペアリング", "アシスタントの管理"] };
    const [pairing, assistants] = tasks[lang as keyof typeof tasks];
    expect(searchSettings(t("settings-nav.search_advanced_appearance")).tabs).toContain("appearance");
    if (lang === "en") expect(searchSettings("online").tabs).toContain("managers");
    for (const [tab, task] of [["devices", pairing], ["managers", assistants]]) {
      for (const query of [t(`settings-nav.tab_${tab}`), task]) {
        expect(searchSettings(query).tabs).toContain(tab);
      }
    }
  });

  it.each(languages)("finds the browser extension download and setup under Devices in $lang", ({ lang, t, searchSettings }) => {
    const download = { en: "download", "zh-Hans": "下载", ja: "ダウンロード" };
    for (const query of [t("settings-browser-extension.title"), download[lang as keyof typeof download], "chrome"]) {
      expect(searchSettings(query).groups, query).toContainEqual(expect.objectContaining({
        tab: "devices", anchor: "browser-extension", group: t("settings-browser-extension.title"),
      }));
    }
  });

  it("reads the pages' row labels (the scan finds what it should)", () => {
    expect(labels).toEqual(expect.arrayContaining([
      "settings-assistantsettings.timezone", "settings-triagesettings.auto_continue", "settings-notifications.quiet",
      "settings-hubsettings.auto_update", "settings-knowledge.topics_switch", "settings-knowledge.include_all",
      "settings-assistantsettings.trust_title", "settings-translationsettings.auto", "settings-hubsettings.registry_mirror",
    ]));
    expect(labels.length).toBeGreaterThan(60);
  });

  it.each(languages)("has every fixed row label of the pages it covers in $lang", ({ t, SEARCH_INDEX }) => {
    const words = new Set(SEARCH_INDEX.flatMap((g) => [...g.group.split(/ › | \/ /), ...(g.hint?.split(" / ") ?? [])]));
    const missing = labels.filter((k) => !words.has(t(k)));
    expect(missing).toEqual([]);
  });

  it.each(languages)("finds the words the audit searched for, and each label's own words, in $lang", ({ lang, t, searchSettings }) => {
    const finds = (q: string, tab: string, anchor: string) => expect(searchSettings(q).groups, q).toContainEqual(expect.objectContaining({ tab, anchor }));
    finds(t("settings.main_chat_return_position"), "general", "main-chat-return-position");
    finds(t("settings.main_chat_return_restore"), "general", "main-chat-return-position");
    finds(t("settings.show_raw_botmux"), "agents", "botmux-transcript-format");
    finds(t("lib-agent-settings.setting_effortLevel"), "agents", "settings-claude");
    finds(t("lib-agent-settings.setting_model_reasoning_effort"), "agents", "settings-codex");
    finds(t("settings-modelconfiguration.effort"), "models", "settings-model-config");
    finds(t("settings-assistantsettings.timezone"), "persona", "runs-on");
    finds(t("settings-assistantsettings.recent_task_chats"), "persona", "recent-task-chats");
    finds(t("settings-assistantsettings.workspace_preference"), "persona", "workspace-preference");
    finds(t("settings-assistantsettings.workspace_cleanup_retention"), "persona", "workspace-cleanup-retention");
    finds(t("workspace-naming.title"), "persona", "workspace-naming");
    finds(t("settings-assistantsettings.default_permissions"), "persona", "default-permissions");
    finds(t("settings-assistantsettings.approval_mirror_main"), "persona", "approval-mirror-main");
    finds(t("settings-triagesettings.auto_continue"), "persona", "triage-auto-continue");
    finds(t("settings-notifications.quiet"), "notifications", "notify-quiet");
    finds(t("settings-notifications.system_always"), "notifications", "notify-system-always");
    finds(t("settings-notifications.input"), "notifications", "notify-input");
    finds(t("settings-hubsettings.auto_update"), "hub", "hub-auto-update");
    finds(t("settings-hubsettings.hide_update_notice"), "hub", "hub-hide-update-notice");
    finds(t("settings-hubsettings.channel"), "hub", "hub-channel");
    finds(t("approval-impact.setting"), "general", "outward-confirmation");
    for (const key of ["mirrors", "registry_mirror", "catalog_mirror"]) {
      const result = searchSettings(t(`settings-hubsettings.${key}`)).groups;
      expect(result).toContainEqual(expect.objectContaining({ tab: "integrations", sub: "-markets", anchor: "mirrors" }));
      expect(result.some((group) => group.tab === "hub" && group.anchor === "mirrors")).toBe(false);
    }
    finds(t("settings-knowledge.topics_switch"), "knowledge", "knowledge-topics-switch");
    finds(t("settings-extensions.secrets_title"), "integrations", "integrations");
    finds(t("settings.revoke"), "devices", "devices");
    finds(t("lib-shortcuts.cmd_jump"), "shortcuts", "shortcut-jump");
    finds(t("settings.device_tokens"), "devices", "devices");
    finds("API Key", "models", "settings-providers");
    if (lang !== "ja") finds("token", "devices", "devices");
  });

  it.each(languages)("finds the assistant compaction chapter and its four groups in $lang", ({ t, searchSettings }) => {
    for (const [key, anchor] of [
      ["title", "main-compact-window"],
      ["main_title", "main-compact-window"],
      ["idle_title", "idle-auto-compact"],
      ["agy_title", "agy-idle-auto-compact"],
      ["release_title", "idle-release"],
    ]) {
      const label = t(`settings-autocompact.${key}`);
      expect(searchSettings(label).groups, label).toContainEqual(expect.objectContaining({ tab: "persona", anchor }));
    }
  });

  it.each(languages)("finds the AI twin by name and related words in $lang", ({ lang, t, searchSettings }) => {
    const queries: Record<string, string> = { en: "draft replies", "zh-Hans": "分身总开关", ja: "AI ツイン" };
    for (const label of [t("settings-inbox-twin.title"), t("settings-inbox-twin.chapter"), queries[lang]]) {
      expect(searchSettings(label).groups).toContainEqual(expect.objectContaining({ tab: "persona", anchor: "inbox-twin" }));
    }
  });

  it.each(languages)("finds browser visibility preferences in integration details in $lang", ({ t, searchSettings, registerModule, resetModulesForTest }) => {
    const group = t("settings-features.features_group");
    const title = t("sidebar.nav_health");
    expect(searchSettings(group).groups).toContainEqual(expect.objectContaining({ tab: "integrations", anchor: "integrations" }));
    registerModule({ id: "sample", title: () => title, description: () => "A synthetic module", load: async () => ({}) });
    try {
      for (const query of [title, t("settings-integrations.hide_in_browser_title")]) {
        expect(searchSettings(query).groups).toContainEqual(expect.objectContaining({
          tab: "integrations", sub: "builtin_module:sample", group: title,
        }));
      }
    } finally {
      resetModulesForTest();
    }
  });

  it("finds the words people searched for in Chinese (audit item 18), each under a label that says it", () => {
    const { searchSettings } = chinese;
    const found = (q: string) => searchSettings(q).groups.map((g) => `${g.tab}/${g.anchor}/${g.group}`);
    for (const q of ["主题", "主题色", "深色", "字号", "语言", "思考强度", "思考", "时区", "token", "API Key", "密钥", "撤销", "退出", "免打扰", "自动更新", "默认权限", "出错自动继续"])
      expect(found(q), q).not.toEqual([]);
    expect(found("思考强度")).toEqual(expect.arrayContaining([
      "agents/settings-claude/Claude Code › 思考强度", "agents/settings-codex/Codex › 思考强度", "models/settings-model-config/模型配置 › 思考深度",
    ]));
    expect(found("时区")).toContain("persona/runs-on/时区");
    // Revoke is named Revoke, not Connect a new device; the API key is found as a key and a secret
    expect(found("撤销")).toEqual(["devices/devices/撤销"]);
    expect(found("密钥")).toEqual(expect.arrayContaining(["integrations/integrations/密钥", "models/settings-providers/新增供应商"]));
    expect(found("token")).toEqual(expect.arrayContaining(["devices/devices/设备 token", "integrations//管理市场"]));
  });

  it("finds a label typed without its spaces, or with other case", () => {
    const { searchSettings } = english;
    expect(searchSettings("timezone").groups).toContainEqual(expect.objectContaining({ anchor: "runs-on" }));
    expect(searchSettings("QUIET HOURS").groups).toContainEqual(expect.objectContaining({ anchor: "notify-quiet" }));
    expect(searchSettings("effort").groups.map((g) => g.anchor)).toEqual(expect.arrayContaining(["settings-claude", "settings-codex", "settings-model-config"]));
  });

  it.each(languages)("finds Inbox Sources in Integrations in $lang", ({ t, searchSettings }) => {
    const label = t("settings-nav.tab_sources");
    const on = searchSettings(label, true);
    expect(on.tabs).toContain("integrations");
    expect(on.tabs).not.toContain("sources");
    expect(on.groups).toContainEqual(expect.objectContaining({ tab: "integrations", anchor: "inbox-sources", sub: "-sources" }));

    const flow = searchSettings(t("settings-integrations.view_sources"), true);
    expect(flow.groups).toContainEqual(expect.objectContaining({ tab: "integrations", anchor: "inbox-sources", sub: "-sources" }));

    const fwdLabel = t("settings-assistantsettings.inbox_todo_forward");
    expect(searchSettings(fwdLabel, false).groups).toContainEqual(expect.objectContaining({ tab: "persona", anchor: "inbox-todo-forward" }));
    expect(searchSettings(fwdLabel, true).groups).toContainEqual(expect.objectContaining({ tab: "integrations", anchor: "inbox-todo-forward", sub: "-sources:rules" }));
  });

  it.each(languages)("uses the available Data flow destination once in $lang", ({ t, searchSettings }) => {
    const forward = t("settings-assistantsettings.inbox_todo_forward");
    const flow = t("settings-integrations.view_sources");
    expect(searchSettings(forward, true).groups).toEqual([
      expect.objectContaining({ tab: "integrations", group: `${flow} › ${forward}`, sub: "-sources:rules" }),
    ]);
    expect(searchSettings(forward, false).groups).toEqual([expect.objectContaining({ tab: "persona" })]);
    for (const key of ["settings-nav.tab_sources", "settings-integrations.view_sources", "external-sources.flows"]) {
      expect(searchSettings(t(key), false).groups.filter((g) => g.sub === "-sources" || g.sub?.startsWith("-sources:"))).toEqual([]);
    }
  });

  it.each(languages)("finds each integration setting at its own destination in $lang", ({ t, searchSettings }) => {
    for (const [key, sub] of [
      ["settings-connectors.lark", "builtin:lark"], ["settings-larksync.title", "builtin:feishu-bot"],
      ["settings-extensions.market_title", "-market"], ["settings-extensionmarket.manage_markets", "-markets"],
      ["settings-feishubot.title", "builtin:feishu-bot"], ["settings-larkdisplay.anti_recall", "builtin:lark"],
      ["settings-larkdisplay.edit_history", "builtin:lark"], ["external-sources.flows", "-sources:rules"],
      ["settings-integrations.thread_mode_title", "builtin:feishu-bot"], ["settings-integrations.thread_idle_hours_title", "builtin:feishu-bot"],
    ]) {
      expect(searchSettings(t(key), true).groups, key).toContainEqual(expect.objectContaining({ tab: "integrations", sub }));
    }
    for (const field of ["thread_mode", "thread_idle_hours"]) {
      expect(searchSettings(field, true).groups).toEqual([
        expect.objectContaining({ sub: "builtin:feishu-bot", anchor: `configuration-channel-routing-feishu-${field}` }),
      ]);
    }
    expect(searchSettings(t("settings-extensions.title"), true).groups).toContainEqual(expect.objectContaining({
      tab: "integrations", anchor: "integrations", group: t("settings-integrations.group_extensions"),
    }));
  });

  it("hides the Web Shell search entry until at least one web_shells extension is installed", () => {
    const { t, searchSettings } = english;
    const label = t("settings-webshell.label");
    expect(searchSettings(label, undefined, false).groups.some((g) => g.anchor === "web-shell")).toBe(false);
    expect(searchSettings(label, undefined, true).groups).toContainEqual(expect.objectContaining({ tab: "appearance", anchor: "web-shell" }));
    expect(searchSettings(label, false, true).groups).toContainEqual(expect.objectContaining({ tab: "appearance", anchor: "web-shell" }));
  });

  it.each(languages)("finds the Agents Highlights tab switch in Labs in $lang", ({ t, searchSettings }) => {
    const title = t("settings-labs.agents_highlights_title");
    expect(searchSettings(title).groups).toContainEqual(expect.objectContaining({
      tab: "labs",
      anchor: "configuration-assistant-agents-highlights-agents_highlights",
      group: `${t("settings-labs.area_agents")} › ${title}`,
      target: "agents.highlights",
    }));
  });

  it.each(languages)("finds the keep sidebar in place switch in Labs in $lang", ({ t, searchSettings }) => {
    const title = t("settings-labs.sidebar_keep_place_title");
    expect(searchSettings(title).groups).toContainEqual(expect.objectContaining({
      tab: "labs",
      anchor: "configuration-sidebar-keep-place-keep_place",
      group: `${t("settings-labs.area_sidebar")} › ${title}`,
      target: "appearance.sidebar-keep-place",
    }));
  });

  it.each(languages)("finds the strength muscle maps trial in Labs in $lang", ({ t, searchSettings }) => {
    expect(searchSettings(t("settings-labs.health_strength_atlas_title")).groups).toContainEqual(expect.objectContaining({
      tab: "labs",
      anchor: "configuration-assistant-health-strength-atlas-health_strength_atlas",
    }));
  });

  it.each(languages)("finds the combined orchestration card by any of its switches in $lang", ({ t, searchSettings }) => {
    const group = `${t("settings-labs.work_area")} › ${t("settings-labs.collaboration_workspace_title")}`;
    for (const key of ["collaboration_roles_title", "checkpoint_rewind_title", "worktree_build_cache_title"]) {
      expect(searchSettings(t(`settings-labs.${key}`)).groups, key).toContainEqual(expect.objectContaining({
        tab: "labs", anchor: "collaboration-workspace-lab", group,
      }));
    }
  });

  it.each(languages)("finds each task review trial at its own Labs card in $lang",({ t, searchSettings }) => {
    for (const [key, anchor] of [["verify_drawer_title", "verify-drawer-lab"], ["review_report_title", "review-report-lab"]]) {
      expect(searchSettings(t(`settings-labs.${key}`)).groups).toContainEqual(expect.objectContaining({ tab: "labs", anchor }));
    }
  });

  it.each(languages)("routes Personal To-dos and Task Attention searches to formal settings without retired Labs anchors in $lang", ({ t, searchSettings }) => {
    const modules = searchSettings(t("settings-labs.personal_todos_module_title")).groups;
    expect(modules).toContainEqual(expect.objectContaining({ tab: "integrations", sub: "builtin_module:personal-todos" }));
    expect(modules.some((g) => g.anchor === "configuration-assistant-tasks-kernel-tasks_kernel")).toBe(false);

    const attention = searchSettings(t("settings-labs.todos_v2_prefs_title")).groups;
    expect(attention).toContainEqual(expect.objectContaining({ tab: "persona", anchor: "task-attention" }));
    expect(attention.some((g) => g.anchor === "configuration-assistant-todos-v2-todos_v2")).toBe(false);
  });

  it.each(languages)("finds the terminal renderer opt-out in Labs in $lang", ({ t, searchSettings }) => {
    const title = t("settings-labs.terminal_renderer");
    expect(searchSettings(title).groups).toContainEqual(expect.objectContaining({
      tab: "labs",
      anchor: `configuration-${TERMINAL_LABS_ID}-renderer`,
      group: `${t("settings-labs.area_agents")} › ${title}`,
    }));
  });

  it.each(languages)("finds the local terminal output trial in Labs in $lang", ({ t, searchSettings }) => {
    const title = t("settings-labs.terminal_local_output_title");
    expect(searchSettings(title).groups).toContainEqual(expect.objectContaining({
      tab: "labs",
      anchor: terminalLocalOutputAnchor,
      group: `${t("settings-labs.area_agents")} › ${title}`,
    }));
  });

  it.each(languages)("finds the Health layout trial in Labs in $lang", ({ t, searchSettings }) => {
    const title = t("settings-labs.health_workspace_title");
    expect(searchSettings(title).groups).toContainEqual(expect.objectContaining({
      tab: "labs", anchor: "health-workspace-lab",
      group: `${t("settings-labs.health_workspace_area")} › ${title}`,
    }));
  });

  it.each(languages)("finds both the to-do detail and verification drawer trials in $lang", ({ t, searchSettings }) => {
    expect(searchSettings(t("settings-labs.todo_detail_title")).groups).toContainEqual(expect.objectContaining({
      tab: "labs", anchor: "todo-detail-layout-lab",
    }));
    expect(searchSettings(t("settings-labs.verify_drawer_title")).groups).toContainEqual(expect.objectContaining({
      tab: "labs", anchor: "verify-drawer-lab",
    }));
  });

  it.each(languages)("finds the 3-tab derived sidebar switch in Labs in $lang", ({ t, searchSettings }) => {
    const title = t("settings-labs.sidebar_derived_nav_title");
    expect(searchSettings(title).groups).toContainEqual(expect.objectContaining({
      tab: "labs",
      anchor: "configuration-sidebar-derived-nav-derived_nav",
      group: `${t("settings-labs.area_sidebar")} › ${title}`,
    }));
  });

  it.each(languages)("finds each internal automation control at its own disclosed row in $lang", ({ t, searchSettings }) => {
    for (const [key, anchor] of [
      ["main_supervises", "main-supervises"], ["auto_supervision_mode", "auto-supervision-mode"],
      ["supervision_triage", "supervision-triage"], ["delivery_gate", "delivery-gate"],
      ["orchestration_policy", "orchestration-policy"], ["claude_interactive", "claude-interactive"],
    ]) {
      expect(searchSettings(t(`settings-assistantsettings.${key}`)).groups).toEqual([
        expect.objectContaining({ tab: "persona", anchor }),
      ]);
    }
  });

  it("reads one anchored row from PromptSlimRows for each of its switches (the render finds what it should)", () => {
    expect(slimDrawn).toContain("prompt-runtime-slim");
    expect([...slimAnchors].filter(([, drawn]) => drawn.length !== 1).map(([field]) => field)).toEqual([]);
  });

  it.each(languages)("finds each switch PromptSlimRows draws at its row, with its words, in $lang", ({ lang, t, searchSettings }) => {
    const catalog = JSON.parse(read(`../../i18n/locales/${lang}/settings-assistantsettings.json`)) as Record<string, unknown>;
    for (const [field, [anchor]] of slimAnchors) {
      for (const key of [field, `${field}_hint`]) {
        expect(typeof catalog[key] === "string" && catalog[key] !== "", `settings-assistantsettings.${key} in ${lang}`).toBe(true);
      }
      const label = t(`settings-assistantsettings.${field}`);
      expect(searchSettings(label).groups, label).toContainEqual(expect.objectContaining({ tab: "persona", anchor }));
    }
  });

  it.each(languages)("finds the follow-up behavior setting in $lang", ({ t, searchSettings }) => {
    const groups = searchSettings(t("settings-assistantsettings.follow_up_behavior")).groups;
    expect(groups).toContainEqual(expect.objectContaining({
      tab: "persona",
      anchor: "follow-up-behavior",
    }));
  });

  it("lands every entry on something a page draws, and lists each once", { timeout: 20_000 }, () => {
    const { SEARCH_INDEX } = english;
    const literals = new Set(Array.from(sources.matchAll(/\b(?:anchor|data-settings-row|data-settings-group|id)="([^"]*)"/g), (match) => match[1]));
    // anchors a page writes from a value: each one's source, and the values it takes
    const made: [RegExp, string, (rest: string) => boolean][] = [
      [/^shortcut-(.+)$/, "anchor={`shortcut-${s.id}`}", (id) => [...SHORTCUTS, ...LOCAL_SHORTCUTS].some((s) => s.id === id)],
      [/^knowledge-(.+)$/, "anchor={`knowledge-${kind}`}", (kind) => kind === "messages" || kind === "docs"],
      [/^settings-(.+)$/, "tab: (id: AgentTab) => `settings-${id}`", (id) => ["claude", "codex", "agy", "omp", "grok"].includes(id)],
      [/^stale-todo-(after|brief-after|owner-after)-minutes$/, 'anchor={field.replaceAll("_", "-")}', () => true],
      [/^(.+)$/, "<PromptSlimRows", (anchor) => slimDrawn.has(anchor)],
      [/^triage-(.+)$/, 'anchor={`triage-${field.replaceAll("_", "-")}`}', (name) => triageFields.some((f) => f.replaceAll("_", "-") === name)],
      [/^coding-agent-permission$/, "anchor={CODING_AGENT_PERMISSION_ANCHOR}", () => true],
      [/^coding-agent-role-permissions$/, "anchor={ROLE_PERMISSIONS_ANCHOR}", () => true],
      // Labs' anchored(group, child) draws its first argument as the card's data-settings-group.
      [/^(.+-lab)$/, "data-settings-group={group}", (group) => sources.includes(`anchored("${group}",`)],
      [/^configuration-(.+)$/, "data-settings-row={`configuration-${doc.id}-${field.id}`}", (id) => id === `${TERMINAL_LABS_ID}-renderer` || `configuration-${id}` === terminalLocalOutputAnchor || id === "sidebar-derived-nav-derived_nav" || id === "sidebar-keep-place-keep_place" || /^channel-routing-feishu-thread_(mode|idle_hours)$/.test(id) || id === "assistant-main-context-menu-main_context_menu" || id === "assistant-timeline-highlights-timeline_highlights" || id === "assistant-agents-highlights-agents_highlights" || id === "kb-topic-tree-topic_tree" || id === "assistant-health-strength-atlas-health_strength_atlas"],
    ];
    const drawn = (anchor: string) =>
      literals.has(anchor) ||
      made.some(([re, code, takes]) => {
        const m = re.exec(anchor);
        return !!m && sources.includes(code) && takes(m[1]);
      });
    expect(SEARCH_INDEX.filter((g) => g.anchor ? !drawn(g.anchor) : !g.sub).map((g) => g.anchor)).toEqual([]);
    const keys = SEARCH_INDEX.map((g) => `${g.tab}/${g.anchor}/${g.group}`);
    expect(keys.length).toBe(new Set(keys).size);
  });
});
