import { describe, expect, it } from "vitest";
import { DEEP_SETTINGS_TABS } from "../deep-links";
import { resolveSettingsV2Route, SETTINGS_CATEGORY_GROUPS } from "./compat-routes";

const resolve = (path: string) => resolveSettingsV2Route(new URL(path, "https://example.invalid"));

describe("Settings v2 destinations", () => {
  it("keeps the nineteen canonical categories in sidebar order", () => {
    expect(SETTINGS_CATEGORY_GROUPS).toEqual({
      preferences: ["general", "appearance", "interface-layout", "notifications", "shortcuts"],
      intelligence: ["assistant", "memory", "knowledge", "automation", "safety", "background-ai"],
      capabilities: ["models", "agents", "repositories", "skills", "integrations"],
      system: ["devices", "hub", "labs"],
    });
    for (const category of Object.values(SETTINGS_CATEGORY_GROUPS).flat()) {
      expect(resolve(`/settings?tab=${category}`)).toEqual({ category });
      expect(resolve(`/settings/${category}`)).toEqual({ category });
    }
  });

  it("resolves every shared legacy Settings tab", () => {
    for (const tab of Object.keys(DEEP_SETTINGS_TABS)) {
      const result = resolve(`/settings?tab=${tab}`);
      expect(result).not.toBeNull();
      if (tab !== "general") expect(result?.category).not.toBe("general");
    }
  });

  it.each([
    ["system", "hub", undefined],
    ["recovery", "hub", "hub-recovery"],
    ["messaging", "notifications", undefined],
    ["persona", "assistant", undefined],
    ["managers", "assistant", "managers"],
    ["avatar", "assistant", "avatar"],
    ["prompts", "skills", "saved-prompts"],
    ["advanced", "safety", undefined],
    ["translate", "general", "settings-translation"],
    ["model-config", "models", "settings-model-config"],
    ["claude", "agents", "settings-claude"],
    ["codex", "agents", "settings-codex"],
    ["agy", "agents", "settings-agy"],
    ["omp", "agents", "settings-omp"],
    ["grok", "agents", "settings-grok"],
    ["channels", "integrations", undefined],
    ["connectors", "integrations", undefined],
    ["sources", "integrations", undefined],
    ["extensions", "integrations", undefined],
    ["plugins", "integrations", undefined],
    ["sent", "integrations", undefined],
  ])("maps the historical %s tab to %s", (tab, category, anchor) => {
    expect(resolve(`/settings?tab=${tab}`)).toEqual({ category, ...(anchor && { anchor }) });
  });

  it.each([
    ["voice", "voice"],
    ["meetings", "recording"],
    ["recordings", "recording"],
    ["weekly-review", "weekly-review"],
    ["task-workspace", "task-workspace"],
  ])("resolves the existing %s client action to its integration detail", (tab, id) => {
    expect(resolve(`/settings?tab=${tab}&manager=work`)).toEqual({
      category: "integrations", integrationSub: `builtin_module:${id}`,
    });
  });

  it.each([
    ["/settings?tab=general#theme", { category: "appearance", anchor: "theme" }],
    ["/settings/appearance#sidebar-keep-place", { category: "appearance", anchor: "sidebar-keep-place" }],
    ["/settings#sidebar-keep-place", { category: "appearance", anchor: "sidebar-keep-place" }],
    ["/settings/agents#highlights", { category: "agents", anchor: "highlights" }],
    ["/settings#highlights", { category: "agents", anchor: "highlights" }],
    ["/settings#about-persona", { category: "general", anchor: "about-persona" }],
    ["/settings?tab=general#about-persona", { category: "general", anchor: "about-persona" }],
    ["/settings?tab=system&safe_ui=1#about-persona", { category: "general", anchor: "about-persona" }],
    ["/settings?tab=hub#about-persona", { category: "general", anchor: "about-persona" }],
    ["/settings/hub#about-persona", { category: "general", anchor: "about-persona" }],
    ["/settings?tab=advanced#glass-translucency", { category: "appearance", anchor: "glass-translucency" }],
    ["/settings?tab=advanced#outward-confirmation", { category: "safety", anchor: "outward-confirmation" }],
    ["/settings?tab=persona&manager=work#default-permissions", { category: "safety", anchor: "default-permissions" }],
    ["/settings/persona#repositories", { category: "repositories", anchor: "repositories" }],
    ["/settings?tab=persona#skills", { category: "skills", anchor: "skills" }],
    ["/settings#cli-skills", { category: "skills", anchor: "cli-skills" }],
    ["/settings#saved-prompts", { category: "skills", anchor: "saved-prompts" }],
    ["/settings?tab=persona#knows", { category: "memory", anchor: "knows" }],
    ["/settings?tab=persona#standing-memory", { category: "memory", anchor: "standing-memory" }],
    ["/settings?tab=persona#watches", { category: "automation", anchor: "watches" }],
    ["/settings?tab=persona#inbox-todo-forward", { category: "automation", anchor: "inbox-todo-forward" }],
    ["/settings?tab=integrations&integration=-sources%3Arules#inbox-todo-forward", { category: "integrations", anchor: "inbox-todo-forward" }],
    ["/settings?tab=persona#recordings", { category: "integrations", integrationSub: "builtin_module:recording", anchor: "recordings" }],
    ["/settings?tab=persona#task-attention", { category: "automation", anchor: "task-attention" }],
    ["/settings?tab=task-workspace#attention-prefs", { category: "integrations", integrationSub: "builtin_module:task-workspace", anchor: "attention-prefs" }],
    ["/settings?tab=task-workspace&manager=work#repositories", { category: "repositories", anchor: "repositories" }],
    ["/settings?tab=task-workspace#workspace-naming", { category: "automation", anchor: "workspace-naming" }],
    ["/settings?tab=task-workspace#workspace-preference", { category: "automation", anchor: "workspace-preference" }],
    ["/settings?tab=persona#workspace-naming", { category: "automation", anchor: "workspace-naming" }],
    ["/settings?tab=persona#workspace-preference", { category: "automation", anchor: "workspace-preference" }],
    ["/settings?tab=persona#workspace-cleanup-retention", { category: "automation", anchor: "workspace-cleanup-retention" }],
    ["/settings?tab=persona#supervision-digest", { category: "automation", anchor: "supervision-digest" }],
    ["/settings?tab=notifications#system", { category: "notifications", anchor: "system" }],
    ["/settings?tab=notifications#attention-decay", { category: "notifications", anchor: "attention-decay" }],
    ["/settings?tab=notifications#extension-alerts", { category: "notifications", anchor: "extension-alerts" }],
    ["/settings?tab=system#system", { category: "hub", anchor: "system" }],
    ["/settings?tab=messaging#messages-sources", { category: "notifications", anchor: "messages-sources" }],
    ["/settings?tab=messaging#messages-collab", { category: "notifications", anchor: "messages-collab" }],
    ["/settings?tab=translate#translate-auto", { category: "general", anchor: "translate-auto" }],
    ["/settings#settings-translation", { category: "general", anchor: "settings-translation" }],
    ["/settings#settings-providers", { category: "models", anchor: "settings-providers" }],
    ["/settings/knowledge#knowledge-items", { category: "knowledge", anchor: "knowledge-items" }],
    ["/settings/knowledge#knowledge-source-overrides", { category: "knowledge", anchor: "knowledge-source-overrides" }],
    ["/settings?tab=model-config&purpose=assistant.supervise", { category: "models", anchor: "settings-model-config" }],
    ["/settings?tab=models&view=connections&add=1", { category: "models" }],
    ["/settings?tab=models&purpose=assistant.supervise#readonly-mode", { category: "models", anchor: "readonly-mode" }],
    ["/settings?tab=hub&page=recovery#recovery-bundles", { category: "hub", anchor: "recovery-bundles" }],
    ["/settings/hub/recovery?safe_ui=1", { category: "hub", anchor: "hub-recovery" }],
    ["/settings?tab=hub&manager=work#mirrors", { category: "integrations", anchor: "mirrors" }],
    ["/settings?tab=hub&manager=work", { category: "integrations", anchor: "mirrors" }],
    ["/settings/connectors@work/github", { category: "integrations" }],
    ["/settings/channels/voice", { category: "integrations" }],
    ["/settings/plugins/calendar@work/ui/setup#options", { category: "integrations", anchor: "options" }],
    ["/settings/extensions/calendar@work/ui/setup#theme", { category: "integrations", anchor: "theme" }],
    ["/settings?tab=connectors#lark", { category: "integrations", anchor: "lark-display" }],
    ["/settings?tab=extensions&extension=-channels%2Fvoice", { category: "integrations" }],
    ["/settings/sources@work/inbox%2Fdone", { category: "integrations" }],
    ["/settings/sent", { category: "integrations" }],
  ])("resolves %s", (path, destination) => {
    expect(resolve(path)).toEqual(destination);
  });

  it("opens direction notes in Task Workspace when it owns them", () => {
    const url = new URL("https://example.invalid/settings?tab=persona#direction-notes");
    expect(resolveSettingsV2Route(url)).toEqual({ category: "memory", anchor: "direction-notes" });
    expect(resolveSettingsV2Route(url, { taskWorkspace: true })).toEqual({
      category: "integrations", integrationSub: "builtin_module:task-workspace", anchor: "direction-notes",
    });
  });

  it("leaves detail queries and non-anchor fragments for their existing owners", () => {
    const url = new URL("https://example.invalid/settings?tab=models&manager=work&purpose=assistant.supervise#import=payload");
    expect(resolveSettingsV2Route(url)).toEqual({ category: "models" });
    expect(url.searchParams.get("purpose")).toBe("assistant.supervise");
    expect(url.searchParams.get("manager")).toBe("work");
    expect(url.hash).toBe("#import=payload");
  });

  it("leaves the retired Modules tab and bookmarks without a redirect", () => {
    expect(resolve("/settings?tab=modules")).toEqual({ category: "general" });
    expect(resolve("/settings/modules")).toEqual({ category: "general" });
    expect(resolve("/settings/modules/weekly-review")).toEqual({ category: "general" });
  });

  it("uses General for a bare or unknown Settings tab and leaves other routes alone", () => {
    expect(resolve("/settings/")).toEqual({ category: "general" });
    expect(resolve("/settings?tab=constructor")).toEqual({ category: "general" });
    expect(resolve("/machines#settings-providers")).toBeNull();
  });
});
