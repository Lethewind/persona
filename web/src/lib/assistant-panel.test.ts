// A Persona chat's model pill and panel (#5033, docs/web/web.md "Model pill and model panel"): where the setup the next
// message runs on comes from (its kept pick, the default, what a side chat started with, this page's pick on an older hub
// or the new-conversation page), what the pill says, the panel's providers (what can run Persona chats, with their
// lists; what can't, off with the hub's reason; another engine than a running chat's, off) and what a pick keeps.
import { afterEach, describe, expect, it } from "vitest";
import { t } from "../i18n";
import { agentName } from "./agent-kind";
import { NEW_CONVERSATION, pickEffort, pickLauncher, pickModel } from "./assistant-chat";
import { assistantPick, assistantPillView, assistantSetup, findAssistantUnavailable, resolveSpaceDispatchDefault, type AssistantChat } from "./assistant-models";
import { assistantPanel, assistantPickOf } from "./assistant-panel";
import type { LauncherModels } from "./launcher-models";
import { panelSections } from "./model-panel";
import type { AssistantLaunchers, ModelList } from "./session-models";
import type { Session } from "./types";

const ALL = ["low", "medium", "high", "xhigh", "max"];
const claudeList: LauncherModels = {
  agent: "claude",
  models: [
    { id: "default", name: "Default (recommended)", default: true, resolved: "claude-opus-5-5", efforts: ALL },
    { id: "opus", name: "Opus 5.5", resolved: "claude-opus-5-5", efforts: ALL },
    { id: "haiku", name: "Haiku 5.5", resolved: "claude-haiku-5-5" },
    { id: "vendor/model-x", name: "vendor/model-x", description: "之前用过的模型 ID", custom: true },
  ],
};
const relayList: LauncherModels = { ...claudeList, locked: "--model" };
const info: AssistantLaunchers = {
  launchers: [
    { name: "claude", source: "builtin" },
    { name: "relay", source: "zshrc", model: "sonnet" },
    { name: "team-api", source: "persona", display_name: "Team API", model: "claude-sonnet-5-5" },
    { name: "codex", source: "builtin", agent: "codex" },
  ],
  def: { provider: "claude", model: "opus", effort: "high" },
  unavailable: [
    { name: "gpt-direct", display_name: "GPT direct", kind: "api", api: "responses", code: "api_protocol", reason: "直连 API 用的是 Responses 协议，跑不了主对话" },
    { name: "far-gw", kind: "launcher", code: "launcher_out_of_scope", reason: "这个服务商不对这台电脑开放" },
  ],
};
const read: Record<string, ModelList> = { claude: { list: claudeList }, relay: { list: relayList }, "team-api": { list: { agent: "claude", models: [] } } };
const listOf = (name: string) => read[name] ?? {};
const session = (x: Partial<Session> = {}): Session =>
  ({ machine_id: "server", session_id: "c1", title: "t", cwd: "/a", status: "idle", state: "idle", assistant: true, agent: "claude", launcher: "relay", model: "claude-sonnet-5-5", effort: "medium", ...x }) as Session;
const chat = (x: Partial<AssistantChat> = {}): AssistantChat => ({ session: session(), isMain: false, kept: true, config: "claude", ...x });

afterEach(() => {
  pickLauncher("server/c1", undefined);
  pickLauncher(NEW_CONVERSATION, undefined);
  pickEffort(NEW_CONVERSATION, undefined);
});

describe("the setup a Persona chat's next message runs on", () => {
  it("its kept pick, on every device; the main chat follows the default without one, another chat keeps what it started with", () => {
    expect(assistantSetup(chat({ session: session({ model_pick: { launcher: "team-api", effort: "low" } }) }), info)).toEqual({ provider: "team-api", model: undefined, effort: "low", source: "pick" });
    expect(assistantSetup(chat({ isMain: true }), info)).toEqual({ provider: "claude", model: "opus", effort: "high", source: "default" });
    expect(assistantSetup(chat(), info)).toEqual({ provider: "relay", model: "claude-sonnet-5-5", effort: "medium", source: "own" });
    // The catalog can omit a running launcher's entry.
    expect(assistantSetup(chat({ session: session({ launcher: "gone", model: "kimi" }) }), info)).toEqual({ provider: "gone", model: "kimi", effort: "medium", source: "own" });
  });

  it("keeps a legacy Claude session's details only on its own engine", () => {
    const c = chat({ session: session({ launcher: undefined }) });
    expect(assistantSetup(c, info)).toMatchObject({ provider: "claude", model: "claude-sonnet-5-5", effort: "medium" });
    expect(assistantSetup({ ...c, config: "agy" }, info)).toEqual({ provider: "agy", source: "own" });
  });

  it("names a Persona chat running an effort-suffixed id by its canonical model, at the effort the id carries", () => {
    const gw: ModelList = { list: { agent: "claude", models: [{
      id: "gemini-4-neon", name: "Gemini 4 Neon", efforts: ["high", "xhigh"], aliases: ["gemini-4-neon-high", "gemini-4-neon-xhigh"],
      effort_models: { high: "gemini-4-neon-high", xhigh: "gemini-4-neon-xhigh" },
    }] } };
    const running = chat({ session: session({ launcher: "relay", model: "gemini-4-neon-xhigh", effort: "medium" }) });
    expect(assistantPillView(running, assistantSetup(running, info), info, gw)).toMatchObject({ model: "Gemini 4 Neon", effort: "xhigh" });
    const picked = chat({ session: session({ model_pick: { launcher: "relay", model: "gemini-4-neon", effort: "high" } }) });
    expect(assistantPillView(picked, assistantSetup(picked, info), info, gw)).toMatchObject({ model: "Gemini 4 Neon", effort: "high" });
  });

  it("a chat running an effort-suffixed id opens the panel on its model's row at that level, and a new level picks the row's id", () => {
    const gw: ModelList = { list: { agent: "claude", models: [{
      id: "gemini-4-neon", name: "Gemini 4 Neon", efforts: ["low", "medium", "high", "xhigh"],
      aliases: ["gemini-4-neon-low", "gemini-4-neon-medium", "gemini-4-neon-high", "gemini-4-neon-xhigh"],
      effort_models: { low: "gemini-4-neon-low", medium: "gemini-4-neon-medium", high: "gemini-4-neon-high", xhigh: "gemini-4-neon-xhigh" },
    }] } };
    const running = chat({ session: session({ launcher: "relay", model: "gemini-4-neon-xhigh", effort: "medium" }) });
    const { state } = assistantPanel(assistantSetup(running, info), info, () => gw);
    expect(state.current).toMatchObject({ provider: "relay", model: "gemini-4-neon", effort: "xhigh" });
    expect(assistantPickOf({ provider: "relay", model: "gemini-4-neon", effort: "high" }, gw.list, state.current)).toEqual({ launcher: "relay", model: "gemini-4-neon", effort: "high" });
    expect(assistantPickOf({ provider: "relay", model: "gemini-4-neon", effort: "xhigh" }, gw.list, state.current)).toBeNull();
  });

  it("uses the running variant only when the requested default has no known model", () => {
    const agy: AssistantLaunchers = { launchers: [{ name: "agy", agent: "agy", source: "agy" }], unavailable: [] };
    const model = "gemini-4-neon-high";
    const c = chat({ session: session({ agent: "agy", launcher: "agy", requested_model: "", model, effort: "high" }) });
    const setup = assistantSetup(c, agy);
    expect(assistantPillView(c, setup, agy, {})).toMatchObject({ model: "Gemini 4 Neon High", effort: "high" });
    const row = { id: "gemini-4-neon", name: "Gemini 4 Neon", aliases: [model], effort_models: { high: model } };
    expect(assistantPillView(c, setup, agy, { list: { agent: "agy", models: [row] } })).toMatchObject({
      model: "Gemini 4 Neon", effort: "high",
    });
    const other = { id: "gemini-4-carbon", name: "Gemini 4 Carbon", default: true };
    expect(assistantPillView(c, setup, agy, { list: { agent: "agy", models: [row, other] } }).model).toBe("Gemini 4 Carbon");
    expect(assistantPillView(c, { provider: "agy", source: "pick" }, agy, {}).model).toBeUndefined();
  });

  it("the main chat's pill names the model asked for (the launcher's own), not the one its transcript says answered (#26534)", () => {
    const gw: AssistantLaunchers = { ...info, launchers: [...info.launchers, { name: "gate", source: "persona", model: "claude-opus-5-5" }] };
    const onGate = (x: Partial<Session>) => chat({ isMain: true, def: { provider: "gate", model: "claude-opus-5-5", effort: "high", model_source: "launcher" }, session: session({ launcher: "gate", ...x }) });
    // the launcher's own default, answered by another model on its gateway: the setup keeps what ran (the panel's row),
    // the pill names what was asked for; the reply's own label names what answered
    expect(assistantSetup(onGate({ model: "gemini-4-neon", requested_model: "" }), gw)).toMatchObject({ provider: "gate", model: "gemini-4-neon", source: "default" });
    expect(assistantPillView(onGate({ model: "gemini-4-neon", requested_model: "" }), assistantSetup(onGate({ model: "gemini-4-neon", requested_model: "" }), gw), gw, { list: { agent: "claude", models: [] } }).model).toBe("Opus 5.5");
    // started with another model than the default runs: the next message runs the default's
    expect(assistantSetup(onGate({ model: "gemini-4-neon", requested_model: "kimi" }), gw)).toMatchObject({ model: "claude-opus-5-5" });
    // a purpose that names its model: only a session started with that very model shows what answered it
    const named = (x: Partial<Session>) => chat({ isMain: true, def: { provider: "gate", model: "claude-opus-5-5", effort: "high" }, session: session({ launcher: "gate", ...x }) });
    expect(assistantSetup(named({ model: "gemini-4-neon", requested_model: "Claude-Opus-5-5" }), gw)).toMatchObject({ model: "gemini-4-neon" });
    expect(assistantSetup(named({ model: "gemini-4-neon", requested_model: "" }), gw)).toMatchObject({ model: "claude-opus-5-5" });
    expect(assistantSetup(named({ model: "gemini-4-neon" }), gw)).toMatchObject({ model: "claude-opus-5-5" });
  });

  it("a Main chat default of another agent kind keeps what the conversation runs; same-kind and unknown defaults stay unchanged", () => {
    const running = chat({ isMain: true, session: session({ agent: "codex", launcher: "codex", model: "gpt-5.5" }) });
    expect(assistantSetup(running, info)).toEqual({ provider: "codex", model: "gpt-5.5", effort: "medium", source: "own" });
    expect(assistantPillView(running, assistantSetup(running, info), info, listOf("codex"))).toMatchObject({ engine: "codex", provider: "Codex", model: "GPT-5.5" });
    const fastRunning = chat({ isMain: true, session: session({ agent: "codex", launcher: "codex", model: "gpt-5.5", service_tier: "priority" }) });
    expect(assistantSetup(fastRunning, info)).toEqual({ provider: "codex", model: "gpt-5.5", effort: "medium", speed: "fast", source: "own" });
    expect(assistantPillView(fastRunning, assistantSetup(fastRunning, info), info, listOf("codex"))).toMatchObject({ engine: "codex", model: "GPT-5.5", speed: "fast" });
    const sameKind = { ...info, def: { provider: "codex" } };
    expect(assistantSetup(running, sameKind)).toEqual({ provider: "codex", model: "gpt-5.5", effort: "medium", source: "default" });
    const sameProviderID = { ...info, launchers: [{ name: "launcher.codex", source: "builtin" }], def: { provider: "launcher.codex" } };
    expect(assistantSetup(running, sameProviderID)).toEqual({ provider: "launcher.codex", model: undefined, effort: "medium", source: "default" });
    const unknown = { ...info, def: { provider: "gone" } };
    expect(assistantSetup(running, unknown)).toEqual({ provider: "gone", model: undefined, effort: "medium", source: "default" });
  });

  it("keeps a running non-Claude runtime main or leader conversation on its actual engine even while launchers load or default is Claude", () => {
    const agySession = session({
      agent: "agy",
      launcher: undefined,
      source_kind: "runtime",
      source_instance_id: "agy",
      model: "gemini-3-pro-high",
      effort: "high",
    });
    const mainAgy = chat({ isMain: true, config: "claude", def: { provider: "claude", model: "", effort: "high" }, session: agySession });
    // Before /launchers?purpose=assistant resolves (info === undefined), never fall back to Claude + Default (recommended).
    const loadingSetup = assistantSetup(mainAgy, undefined);
    expect(loadingSetup).toEqual({ provider: "agy", model: "gemini-3-pro-high", effort: "high", source: "own" });
    expect(assistantPillView(mainAgy, loadingSetup, undefined, {})).toMatchObject({
      engine: "agy",
      provider: "Antigravity CLI",
      model: "Gemini 3 Pro High",
      effort: "high",
    });

    // Even when Claude is absent from the assistant catalog (e.g. unavailable), keep the running AGY session.
    const agyOnlyInfo: AssistantLaunchers = {
      launchers: [{ name: "agy", source: "agy", assistant: true }],
      def: { provider: "claude", model: "", effort: "high" },
      unavailable: [{ name: "claude", kind: "launcher", agent: "claude", reason: "unavailable" }],
    };
    const agyCatalog: ModelList = {
      list: { agent: "agy", models: [{ id: "gemini-3-pro-high", name: "Gemini 3 Pro (High)", default_effort: "high" }] },
    };
    const loadedSetup = assistantSetup(mainAgy, agyOnlyInfo);
    expect(loadedSetup).toEqual({ provider: "agy", model: "gemini-3-pro-high", effort: "high", source: "own" });
    expect(assistantPillView(mainAgy, loadedSetup, agyOnlyInfo, agyCatalog)).toMatchObject({
      engine: "agy",
      provider: "Antigravity CLI",
      model: "Gemini 3 Pro",
      effort: "high",
    });

    // A leader/direction chat running on AGY also keeps its own engine when Main chat defaults to Claude.
    const leaderAgy = chat({ isMain: false, followsDefault: true, config: "claude", session: agySession });
    expect(assistantSetup(leaderAgy, info)).toEqual({ provider: "agy", model: "gemini-3-pro-high", effort: "high", source: "own" });
  });

  it("resolves a default-following main chat to its concrete model instead of vague Default (recommended)", () => {
    const emptyModelDefault: AssistantLaunchers = {
      launchers: [{ name: "claude", source: "builtin" }, { name: "agy", source: "agy", agent: "agy", assistant: true }],
      def: { provider: "claude", model: "", effort: "high" },
      unavailable: [],
    };
    // No running session yet: resolve the catalog's default row to its concrete model name.
    const freshMain = chat({ isMain: true, session: undefined });
    const freshSetup = assistantSetup(freshMain, emptyModelDefault);
    expect(assistantPillView(freshMain, freshSetup, emptyModelDefault, { list: claudeList })).toMatchObject({
      engine: "claude",
      model: "Opus 5.5",
      effort: "high",
    });
    // Running Gemini main chat following launcher.gemini default with empty model keeps Gemini icon and running model.
    const geminiInfo: AssistantLaunchers = {
      launchers: [{ name: "gemini", source: "builtin", agent: "gemini" }],
      def: { provider: "launcher.gemini", model: "", effort: "high" },
      unavailable: [],
    };
    const geminiChat = chat({ isMain: true, session: session({ agent: "gemini", launcher: "gemini", model: "gemini-2.5-pro", effort: "high" }) });
    const geminiSetup = assistantSetup(geminiChat, geminiInfo);
    expect(assistantPillView(geminiChat, geminiSetup, geminiInfo, {
      list: { agent: "gemini", models: [{ id: "gemini-2.5-pro", name: "Gemini 2.5 Pro" }] },
    })).toMatchObject({
      engine: "gemini",
      provider: "Gemini CLI",
      model: "Gemini 2.5 Pro",
      effort: "high",
    });
  });

  it("an older hub keeps this page's pick; the new-conversation page has its own, the default otherwise", () => {
    pickLauncher("server/c1", "team-api");
    pickModel("server/c1", "claude-haiku-5-5");
    expect(assistantPick(chat({ kept: false }))).toEqual({ launcher: "team-api", model: "claude-haiku-5-5" });
    expect(assistantPick(chat())).toBeUndefined(); // a hub that keeps picks: only model_pick counts
    expect(assistantSetup(chat({ session: undefined }), info)).toEqual({ provider: "claude", model: "opus", effort: "high", source: "default" });
    pickLauncher(NEW_CONVERSATION, "relay");
    pickEffort(NEW_CONVERSATION, "max");
    expect(assistantSetup(chat({ session: undefined }), info)).toEqual({ provider: "relay", model: undefined, effort: "max", source: "pick" });
  });

  it("the pill: the provider's name for people, its list's name for the model (none set: what the default entry runs, else the model it is set up with)", () => {
    const view = (c: AssistantChat, launchers = info) => assistantPillView(c, assistantSetup(c, launchers), launchers, listOf(assistantSetup(c, launchers).provider));
    expect(view(chat({ isMain: true }))).toMatchObject({ engine: "claude", provider: "Claude Code", model: "Opus 5.5", effort: "high" });
    expect(view(chat({ session: session({ model_pick: { launcher: "team-api" } }) }))).toMatchObject({ provider: "Team API", model: "Sonnet 5.5" });
    // a pick of a launcher's default entry (no model): never "Default (recommended)", but what it runs. On the chat's
    // default launcher, the model Model settings name there (the hub fills it in); elsewhere, the launcher's own default
    const pickedDefault = chat({ session: session({ model_pick: { launcher: "claude" } }) });
    expect(view(pickedDefault, { ...info, def: { provider: "claude", model: "haiku" } }).model).toBe("Haiku 5.5");
    expect(view(pickedDefault, { ...info, def: { provider: "relay", model: "haiku" } }).model).toBe("Opus 5.5");
    expect(view(pickedDefault, { ...info, def: { provider: "claude" } }).model).toBe("Opus 5.5");
    // a default that names its launcher's own model (model_source "launcher") is no model of Model settings' own
    expect(view(pickedDefault, { ...info, def: { provider: "claude", model: "claude-haiku-5-5", model_source: "launcher" } }).model).toBe("Opus 5.5");
    // the chat's own default (Main chat's) over the one the launcher list gives
    expect(view(chat({ isMain: true, def: { provider: "claude", model: "haiku" }, session: session({ model_pick: { launcher: "claude" } }) })).model).toBe("Haiku 5.5");
    expect(view(chat({ session: session({ model_pick: { launcher: "codex", model: "gpt-5.5" } }) }))).toMatchObject({ engine: "codex", model: "GPT-5.5" });
    // A side conversation whose session model carries a gateway route prefix: the pill names the model (the route is in the
    // reply's detail and Session info) while the panel matches the row.
    const gwInfo: AssistantLaunchers = { launchers: [{ name: "gw", source: "persona" }], def: { provider: "claude", model: "opus" }, unavailable: [] };
    const gwList: ModelList = { list: { agent: "claude", models: [{ id: "gemini-4-carbon", name: "Gemini 4 Carbon" }] } };
    const side = chat({ isMain: false, session: session({ launcher: "gw", model: "route-a/gemini-4-carbon" }) });
    const sideSetup = assistantSetup(side, gwInfo);
    expect(assistantPillView(side, sideSetup, gwInfo, gwList).model).toBe("Gemini 4 Carbon");
    expect(assistantPanel(sideSetup, gwInfo, () => gwList).state.current?.model).toBe("gemini-4-carbon");
  });

  it("reads an Antigravity launcher's configured variant when the catalog marks no default", () => {
    const model = "gemini-4-hydrogen-xhigh";
    const launchers: AssistantLaunchers = { launchers: [{ name: "agy", agent: "agy", source: "persona", model }], unavailable: [] };
    const catalog: ModelList = { list: { agent: "agy", models: [{ id: model, name: "Gemini 4 Hydrogen (XHigh)", default_effort: "xhigh" }] } };
    const setup = { provider: "agy", source: "pick" } as const;
    expect(assistantPillView(chat({ session: undefined }), setup, launchers, catalog)).toMatchObject({ model: "Gemini 4 Hydrogen", effort: "xhigh" });
  });

  it("shows the picked variant's effort while the running session still reports the previous model", () => {
    const model = "gemini-4-neon-xhigh";
    const catalog: ModelList = { list: { agent: "agy", models: [{ id: model, name: "Gemini 4 Neon (XHigh)", default_effort: "xhigh" }] } };
    const c = chat({ session: session({ agent: "agy", launcher: "agy", model: "gemini-4-neon-medium", effort: "medium", model_pick: { launcher: "agy", model } }) });
    const setup = assistantSetup(c, undefined);
    expect(setup.effort).toBeUndefined();
    expect(assistantPillView(c, setup, undefined, catalog)).toMatchObject({ model: "Gemini 4 Neon", effort: "xhigh" });
  });
  it("treats an older node's Chinese default placeholder exactly like an empty launcher model", () => {
    const withModel = (model?: string): AssistantLaunchers => ({
      launchers: [{ name: "claude", source: "builtin", ...(model ? { model } : {}) }],
      def: { provider: "claude" },
      unavailable: [],
    });
    const c = chat({ isMain: true, session: session({ model: undefined }) });
    const emptyCatalog = (): ModelList => ({ list: { agent: "claude", models: [] } });
    const view = (launchers: AssistantLaunchers) => {
      const setup = assistantSetup(c, launchers);
      return {
        setup,
        pill: assistantPillView(c, setup, launchers, emptyCatalog()),
        panel: assistantPanel(setup, launchers, emptyCatalog),
      };
    };
    expect(view(withModel("默认"))).toEqual(view(withModel()));
  });
});

describe("the panel's providers", () => {
  it("names the configured default launcher exactly as the hub does, with a readable default model", () => {
    const { providers } = assistantPanel(assistantSetup(chat({ isMain: true }), info), info, listOf);
    expect(providers.find((p) => p.id === "claude")).toMatchObject({ isDefault: true, defaultModel: "Opus 5.5" });
    expect(providers.find((p) => p.id === "relay")?.isDefault).toBe(false);
  });

  it("Claude Code's default entry names the model a pick of it runs: Model settings' on the chat's default launcher", () => {
    // Model settings name Haiku on claude: a pick of claude's entry sends no model and the hub runs Haiku
    const haikuDefault: AssistantLaunchers = { ...info, def: { provider: "claude", model: "haiku", effort: "high" } };
    const entryOf = (providers: ReturnType<typeof assistantPanel>["providers"], id: string) => providers.find((p) => p.id === id)!.models!.find((m) => m.id === "default")!;
    const { providers } = assistantPanel(assistantSetup(chat({ isMain: true }), haikuDefault), haikuDefault, listOf);
    expect(entryOf(providers, "claude")).toMatchObject({ name: t("ui-modelpanel.default_row"), description: t("ui-modelpanel.default_row_setting", { model: "Haiku 5.5" }), runs: "Haiku 5.5", providerDefault: true });
    expect(providers.find((p) => p.id === "claude")!.defaultModel).toBe("Haiku 5.5");
    // another launcher follows its own default; one that fixes its own --model names that model
    expect(entryOf(providers, "relay")).toMatchObject({ name: t("ui-modelpanel.default_row"), description: t("ui-modelpanel.default_row_runs", { model: "Sonnet" }), runs: "Sonnet" });
    // the chat's own default (Main chat's, the supervisor's) over the one the launcher list gives
    const own = assistantPanel(assistantSetup(chat({ isMain: true }), info), info, listOf, { def: { provider: "claude", model: "haiku" } }).providers;
    expect(entryOf(own, "claude")).toMatchObject({ name: t("ui-modelpanel.default_row"), runs: "Haiku 5.5" });
    // a default that names no model of its own, or the launcher's own one (model_source "launcher"): the launcher's default
    for (const def of [{ provider: "claude" }, { provider: "claude", model: "claude-haiku-5-5", model_source: "launcher" }]) {
      const launcherDefault = assistantPanel(assistantSetup(chat({ isMain: true }), { ...info, def }), { ...info, def }, listOf).providers;
      expect(entryOf(launcherDefault, "claude")).toMatchObject({ name: t("ui-modelpanel.default_row"), description: t("ui-modelpanel.default_row_runs", { model: "Opus 5.5" }), runs: "Opus 5.5" });
    }
  });

  it("what can run Persona chats, each with its list; what can't, off with the hub's reason (not hidden)", () => {
    const { providers, state } = assistantPanel(assistantSetup(chat({ isMain: true }), info), info, listOf, { typed: true });
    expect(providers.map((p) => [p.id, p.name, p.engine, p.unavailable ?? ""])).toEqual([
      ["claude", "Claude Code", "claude", ""],
      ["relay", "relay", "claude", ""],
      ["team-api", "Team API", "claude", ""],
      ["codex", "Codex", "codex", ""],
      ["gpt-direct", "GPT direct", "api", "直连 API 用的是 Responses 协议，跑不了主对话"],
      ["far-gw", "far-gw", "claude", "这个服务商不对这台电脑开放"],
    ]);
    expect(providers.find((p) => p.id === "gpt-direct")).toMatchObject({ engine: "api", direct: true, models: null });
    // the provider it runs on is the one whose models switch "at once" (Recommended); its row is the default's model
    expect(state).toEqual({ current: { provider: "claude", model: "opus", effort: "high" }, recommended: ["claude"] });
    expect(providers.find((p) => p.id === "codex")).toMatchObject({ loading: true, models: null });
  });

  it("keeps unavailable direct API providers on engine 'api' with direct: true instead of falling back to Claude Code", () => {
    const mixed: AssistantLaunchers = {
      launchers: [
        { name: "claude", source: "builtin" },
        { name: "opencode-rt", source: "opencode", display_name: "OpenCode", agent: "opencode", assistant: true },
      ],
      def: { provider: "claude" },
      unavailable: [
        { name: "opencode", display_name: "opencode", kind: "api", agent: "", api: "chat", code: "api_protocol", reason: "Chat Completions API cannot run main chat" },
      ],
    };
    const { providers } = assistantPanel(assistantSetup(chat({ isMain: true }), mixed), mixed, listOf, {});
    expect(providers.find((p) => p.id === "opencode-rt")).toMatchObject({ engine: "opencode", name: "OpenCode" });
    expect(providers.find((p) => p.id === "opencode-rt")?.direct).toBeUndefined();
    expect(providers.find((p) => p.id === "opencode")).toMatchObject({
      id: "opencode",
      name: "opencode",
      engine: "api",
      direct: true,
      models: null,
      unavailable: "Chat Completions API cannot run main chat",
    });
  });

  it("a Paseo provider that can't run it is off as that provider, never 'paseo' (#8142)", () => {
    const paseo: AssistantLaunchers = { ...info, unavailable: [{ name: "grok", kind: "launcher", agent: "paseo", code: "not_main_chat", reason: "跑不了主对话" }, { name: "cursor", kind: "launcher", agent: "paseo", code: "not_main_chat", reason: "跑不了主对话" }] };
    const { providers } = assistantPanel(assistantSetup(chat({ isMain: true }), paseo), paseo, listOf, {});
    expect(providers.filter((p) => p.unavailable).map((p) => [p.id, p.engine])).toEqual([["grok", "grok"], ["cursor", "cursor"]]);
  });

  it("an ID typed before is listed (and can be forgotten); typed IDs only where the hub keeps them; a launcher that fixes its model offers its default only", () => {
    const { providers } = assistantPanel(assistantSetup(chat({ isMain: true }), info), info, listOf, { typed: true });
    const claude = providers.find((p) => p.id === "claude")!;
    expect(claude.models!.find((m) => m.id === "vendor/model-x")).toMatchObject({ custom: true, efforts: ALL });
    expect(claude.typable).toBe(true);
    expect(assistantPanel(assistantSetup(chat({ isMain: true }), info), info, listOf, { typed: false }).providers[0].typable).toBeUndefined();
    const relay = providers.find((p) => p.id === "relay")!;
    expect(relay.models!.map((m) => m.id)).toEqual(["default"]);
    expect(relay.typable).toBeUndefined();
    // a direct API whose list is empty: the model it is set up with
    expect(providers.find((p) => p.id === "team-api")!.models).toEqual([{ id: "claude-sonnet-5-5", name: "Sonnet 5.5", efforts: ALL }]);
  });

  it("a chat that runs keeps its engine: another engine's providers are off with why, as in an Agent's panel; the new-chat page offers every kind", () => {
    const pickable = (ps: { id: string; unavailable?: string }[]) => ps.filter((p) => !p.unavailable).map((p) => p.id);
    const claudeChat = assistantPanel(assistantSetup(chat({ isMain: true }), info), info, listOf, { typed: true, engine: "claude", running: true }).providers;
    expect(claudeChat.find((p) => p.id === "codex")).toMatchObject({ unavailable: t("chat-modelpanel.other_engine", { from: agentName("claude"), to: agentName("codex") }) });
    expect(claudeChat.find((p) => p.id === "codex")!.typable).toBeUndefined();
    expect(pickable(claudeChat)).toEqual(["claude", "relay", "team-api"]);
    // the hub's own reasons stay theirs
    expect(claudeChat.find((p) => p.id === "far-gw")!.unavailable).toBe("这个服务商不对这台电脑开放");
    // a Codex chat: the Claude Code providers are the other engine; the one it runs on stays
    const c = chat({ session: session({ agent: "codex", launcher: "codex", model: "gpt-5.5" }) });
    const codexChat = assistantPanel(assistantSetup(c, info), info, listOf, { engine: "codex", running: true }).providers;
    expect(pickable(codexChat)).toEqual(["codex"]);
    expect(codexChat.find((p) => p.id === "relay")!.unavailable).toBe(t("chat-modelpanel.other_engine", { from: agentName("codex"), to: agentName("claude") }));
    // the new-chat page runs nothing yet
    expect(pickable(assistantPanel(assistantSetup(chat({ session: undefined }), info), info, listOf, { typed: true }).providers)).toEqual(["claude", "relay", "team-api", "codex"]);
  });

  it("a pick whose launcher is gone stays shown, off, with why", () => {
    const c = chat({ session: session({ model_pick: { launcher: "old-gw", model: "glm-5" } }) });
    const { providers, state } = assistantPanel(assistantSetup(c, info), info, listOf, {});
    expect(providers[0]).toMatchObject({ id: "old-gw", unavailable: t("chat-modelpill.provider_gone"), models: [{ id: "glm-5" }] });
    expect(state.current).toEqual({ provider: "old-gw", model: "glm-5", effort: "medium" });
    expect(state.recommended).toEqual([]);
  });

  it("Codex's Fast on the model it runs, as it runs", () => {
    const c = chat({ session: session({ launcher: "codex", model: "gpt-5.5", service_tier: "priority" }) });
    const withList = (name: string) => (name === "codex" ? { list: { agent: "codex", models: [{ id: "gpt-5.5", name: "GPT-5.5", efforts: ["low", "high"] }] } } : listOf(name));
    const { providers, state } = assistantPanel(assistantSetup(c, info), info, withList, { speeds: [{ id: "standard" }, { id: "fast" }] });
    expect(providers.find((p) => p.id === "codex")!.models![0].speeds?.map((tier) => tier.id)).toEqual(["standard", "fast"]);
    expect(state.current).toMatchObject({ provider: "codex", model: "gpt-5.5", speed: "fast" });
  });
});

describe("a gateway provider's folded list (#10365)", () => {
  // what the hub sends for the captured catalog: opus, fable, sonnet and haiku all ran the gateway's one model and all read
  // "Opus 5.5"; the concrete model's row carries them, and the gateway's other route of it says its route
  const gateway: LauncherModels = {
    agent: "claude",
    models: [
      { id: "default", name: "Default (recommended)", default: true, resolved: "claude-opus-5-5", efforts: ALL },
      { id: "claude-opus-5-5", name: "Opus 5.5", description: "Custom Opus model (claude-opus-5-5)", aliases: ["opus", "fable", "sonnet", "haiku"], efforts: ALL },
      { id: "kiro/claude-opus-5-5", name: "Opus 5.5 (kiro)", description: "From gateway" },
    ],
  };
  const gw: AssistantLaunchers = { launchers: [{ name: "gateway-api", source: "persona", display_name: "Gateway API" }], def: { provider: "gateway-api" }, unavailable: [] };
  const lists = (name: string): ModelList => (name === "gateway-api" ? { list: gateway } : {});

  it("one Opus 5.5 row in All, a pick saved as an alias on it, and picking it keeps the concrete model", () => {
    const c = chat({ session: session({ launcher: "gateway-api", model_pick: { launcher: "gateway-api", model: "sonnet" } }) });
    const setup = assistantSetup(c, gw);
    const { providers, state } = assistantPanel(setup, gw, lists, { typed: true });
    expect(state.current).toEqual({ provider: "gateway-api", model: "claude-opus-5-5", effort: "medium" });
    const sections = panelSections({ providers, state, view: { kind: "all" }, query: "", favorites: [], recent: [], overrides: {} });
    const rows = sections.flatMap((s) => s.rows);
    expect(rows.map((r) => [r.model.id, r.model.name, r.current])).toEqual([
      ["claude-opus-5-5", "Opus 5.5", true],
      // Claude Code's own default entry reads as New Agent's Default row, the model it runs on its second line
      ["default", t("ui-modelpanel.default_row"), false],
      ["kiro/claude-opus-5-5", "Opus 5.5 (kiro)", false],
    ]);
    expect(rows[1].model).toMatchObject({ providerDefault: true, description: t("ui-modelpanel.default_row_runs", { model: "Opus 5.5" }), runs: "Opus 5.5" });
    expect(assistantPickOf({ provider: "gateway-api", model: "kiro/claude-opus-5-5" }, gateway, state.current)).toEqual({ launcher: "gateway-api", model: "kiro/claude-opus-5-5" });
    expect(assistantPickOf({ provider: "gateway-api", model: "claude-opus-5-5", effort: "medium" }, gateway, state.current)).toBeNull();
  });
});

describe("what a pick keeps", () => {
  const now = { provider: "claude", model: "opus", effort: "medium" };
  it("the launcher, the model unless it is the default entry, the effort the setup has", () => {
    expect(assistantPickOf({ provider: "claude", model: "haiku", effort: "low" }, claudeList, now)).toEqual({ launcher: "claude", model: "haiku", effort: "low" });
    expect(assistantPickOf({ provider: "claude", model: "default" }, claudeList, now)).toEqual({ launcher: "claude" });
    expect(assistantPickOf({ provider: "team-api", model: "claude-sonnet-5-5" }, { agent: "claude", models: [] }, now)).toEqual({ launcher: "team-api", model: "claude-sonnet-5-5" });
    expect(assistantPickOf({ provider: "claude", model: "~vendor/model-latest[1m]" }, claudeList, now)).toEqual({ launcher: "claude", model: "~vendor/model-latest[1m]" });
  });

  it("nothing for an ID the hub would refuse, or the setup the chat runs now", () => {
    expect(assistantPickOf({ provider: "claude", model: "vendor model" }, claudeList, now)).toBeNull();
    expect(assistantPickOf({ provider: "claude", model: "opus", effort: "medium" }, claudeList, now)).toBeNull();
    expect(assistantPickOf({ provider: "claude", model: "opus", effort: "max" }, claudeList, now)).toEqual({ launcher: "claude", model: "opus", effort: "max" });
  });

  it("keeps a concrete model ID even when marked default, while 'default' and locked launchers still follow launcher default (#13567)", () => {
    const concreteDefault: LauncherModels = {
      agent: "claude",
      models: [
        { id: "default", name: "Default (recommended)", default: false, resolved: "claude-opus-5-5", efforts: ALL },
        { id: "opus", name: "Opus 5.5", default: true, resolved: "claude-opus-5-5", efforts: ALL },
        { id: "claude-opus-5-5", name: "Opus 5.5 exact", default: true, efforts: ALL },
      ],
    };
    // Concrete models marked default: true keep their model ID so picking them pins the model.
    expect(assistantPickOf({ provider: "claude", model: "opus", effort: "high" }, concreteDefault, null)).toEqual({ launcher: "claude", model: "opus", effort: "high" });
    expect(assistantPickOf({ provider: "claude", model: "claude-opus-5-5" }, concreteDefault, null)).toEqual({ launcher: "claude", model: "claude-opus-5-5" });
    // Explicit "default" row omits model even when launcher settings moved default: true to a concrete row.
    expect(assistantPickOf({ provider: "claude", model: "default" }, concreteDefault, null)).toEqual({ launcher: "claude" });
    // Locked launchers fix their own --model, so picking their sole default row still omits model.
    const lockedConcrete: LauncherModels = { agent: "claude", locked: "--model", models: [{ id: "sonnet", name: "Sonnet", default: true }] };
    expect(assistantPickOf({ provider: "relay", model: "sonnet" }, lockedConcrete, null)).toEqual({ launcher: "relay" });
    // Fresh draft (current = null) pins the displayed setup instead of returning null.
    expect(assistantPickOf(now, claudeList, null)).toEqual({ launcher: "claude", model: "opus", effort: "medium" });
  });
});

it("keeps unsupported supervision connections visible with a reason", () => {
  const catalog: AssistantLaunchers = { ...info, launchers: [
    { name: "claude", source: "builtin" },
    { name: "opencode", source: "opencode", agent: "opencode", assistant: true, supervision_policy: true },
    { name: "plugin", source: "opencode", agent: "opencode", assistant: true },
    { name: "grok", source: "grok", agent: "grok", assistant: true },
  ] };
  const setup = assistantSetup(chat({ isMain: true }), catalog);
  const supervised = assistantPanel(setup, catalog, listOf, { running: true, switching: true, supervision: true }).providers;
  expect(supervised.find((p) => p.id === "opencode")?.unavailable).toBeUndefined();
  for (const name of ["plugin", "grok"]) expect(supervised.find((p) => p.id === name)?.unavailable).toBe(t("chat-modelpanel.supervision_unavailable"));
  const ordinary = assistantPanel(setup, catalog, listOf, { running: true, switching: true }).providers;
  expect(ordinary.find((p) => p.id === "plugin")?.unavailable).toBeUndefined();
});

describe("a supervised conversation keeps the provider it runs on pickable", () => {
  // A direction leader's standing conversation can run on a launcher that does not attest the supervision policy: it
  // was started with one, or the policy changed under it. `supervision_required` is the conversation's role, so every
  // launcher without the policy but the one it runs on is listed off; that one keeps its own models and effort pickable
  // (before, it was locked too, so a leader on such a provider had no model or thinking level to switch).
  const agyList: LauncherModels = { agent: "agy", models: [
    { id: "gemini-4-neon", name: "Gemini 4 Neon", efforts: ALL },
    { id: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)", efforts: ALL },
  ] };
  const otherList: LauncherModels = { agent: "claude", models: [{ id: "opus", name: "Opus 5.5", efforts: ALL }] };
  const catalog: AssistantLaunchers = { ...info, launchers: [
    { name: "claude", source: "builtin" },
    { name: "agy", source: "agy", agent: "agy", assistant: true },
    { name: "custom", source: "opencode", agent: "opencode", assistant: true },
    { name: "grok", source: "grok", agent: "grok", assistant: true },
  ] };
  const lists: Record<string, ModelList> = { agy: { list: agyList }, custom: { list: { ...otherList, agent: "opencode" } }, claude: { list: otherList } };
  const readOf = (name: string) => lists[name] ?? {};

  it("a leader running on agy (no supervision policy) has its own models and efforts pickable; other providers without the policy stay off", () => {
    const running = chat({ session: session({ launcher: "agy", agent: "agy", model: "gemini-4-neon", assistant: true }) });
    const setup = assistantSetup(running, catalog);
    expect(setup.provider).toBe("agy");
    const { providers, state } = assistantPanel(setup, catalog, readOf, { running: true, switching: true, supervision: true });
    const agy = providers.find((p) => p.id === "agy")!;
    // not "supervision_unavailable": the launcher it runs on is kept, with the models and efforts to pick from
    expect(agy.unavailable).toBeUndefined();
    expect(agy.models?.map((m) => m.id)).toEqual(["gemini-4-neon", "gemini-4-neon-xhigh"]);
    expect(agy.models?.every((m) => (m.efforts ?? []).length > 0)).toBe(true);
    expect(state.current).toMatchObject({ provider: "agy", model: "gemini-4-neon" });
    // other launchers without the policy (custom, open) are still off with the reason
    expect(providers.find((p) => p.id === "custom")?.unavailable).toBe(t("chat-modelpanel.supervision_unavailable"));
    expect(providers.find((p) => p.id === "grok")?.unavailable).toBe(t("chat-modelpanel.supervision_unavailable"));
    // the one with the policy (native claude) stays pickable
    expect(providers.find((p) => p.id === "claude")?.unavailable).toBeUndefined();
  });

  it("the same conversation on a provider that does attest the policy: every other one without it stays off", () => {
    const running = chat({ session: session({ launcher: "claude", agent: "claude", model: "opus", assistant: true }) });
    const setup = assistantSetup(running, catalog);
    const providers = assistantPanel(setup, catalog, readOf, { running: true, switching: true, supervision: true }).providers;
    expect(providers.find((p) => p.id === "claude")?.unavailable).toBeUndefined();
    for (const name of ["agy", "custom", "grok"]) expect(providers.find((p) => p.id === name)?.unavailable).toBe(t("chat-modelpanel.supervision_unavailable"));
  });

  it("an Agent-like chat (no supervision asked) sees no supervision lock at all", () => {
    const running = chat({ session: session({ launcher: "agy", agent: "agy", model: "gemini-4-neon", assistant: true }) });
    const setup = assistantSetup(running, catalog);
    const providers = assistantPanel(setup, catalog, readOf, { supervision: false }).providers;
    for (const name of ["agy", "custom", "grok", "claude"]) expect(providers.find((p) => p.id === name)?.unavailable).toBeUndefined();
  });
});


describe("non-ID display names advertised in launcher.model (#18503)", () => {
  const agyDisplayLauncher: AssistantLaunchers = {
    launchers: [{ name: "agy", source: "agy", agent: "agy", assistant: true, model: "Gemini 4 Neon (XHigh)" }],
    def: { provider: "agy" },
    unavailable: [],
  };

  it("ignores an invalid display name from launcher.model when the catalog is empty or unloaded", () => {
    const setup = assistantSetup(chat({ session: undefined }), agyDisplayLauncher);
    const unloaded = assistantPanel(setup, agyDisplayLauncher, () => ({}));
    expect(unloaded.state.current).toBeNull();

    const empty = assistantPanel(setup, agyDisplayLauncher, () => ({ list: { agent: "agy", models: [] } }));
    expect(empty.providers[0].models).toEqual([]);
    expect(empty.providers[0].defaultModel).toBe("Gemini 4 Neon (XHigh)");
    expect(empty.state.current).toBeNull();
  });

  it("resolves to the concrete model ID once the agy catalog loads", () => {
    const setup = assistantSetup(chat({ session: undefined }), agyDisplayLauncher);
    const loaded = assistantPanel(setup, agyDisplayLauncher, () => ({
      list: {
        agent: "agy",
        models: [
          { id: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)", default: true, efforts: ["low", "medium", "high", "xhigh"], default_effort: "xhigh" },
        ],
      },
    }));
    expect(loaded.state.current).toEqual({ provider: "agy", model: "gemini-4-neon-xhigh" });
  });

  it("refuses non-ID display names in assistantPickOf even if present in a list", () => {
    const corrupted: LauncherModels = {
      agent: "agy",
      models: [{ id: "Gemini 4 Neon (XHigh)", name: "Gemini 4 Neon (XHigh)", default: true }],
    };
    expect(assistantPickOf({ provider: "agy", model: "Gemini 4 Neon (XHigh)" }, corrupted, null)).toBeNull();
    expect(assistantPickOf({ provider: "agy", model: "gemini-4-neon-xhigh" }, corrupted, null)).toEqual({ launcher: "agy", model: "gemini-4-neon-xhigh" });
  });
});

describe("synthetic execution provider IDs and runtime alias matching", () => {
  it("skips listOf and provider_gone synthesis for execution:<channel>:<runtime> setups and renders pill metadata cleanly", () => {
    const requested: string[] = [];
    const trackedListOf = (name: string): ModelList => {
      requested.push(name);
      return listOf(name);
    };
    const picked = chat({
      session: session({ model_pick: { launcher: "", runtime: "claude", channel: "gw", model: "claude-sonnet-5-5" } }),
    });
    const setup = assistantSetup(picked, info);
    expect(setup.provider).toBe("execution:gw:claude");
    const panel = assistantPanel(setup, info, trackedListOf, { running: true, engine: "claude", switching: true });
    expect(requested).not.toContain("execution:gw:claude");
    expect(panel.providers.some((p) => p.id === "execution:gw:claude")).toBe(false);
    expect(assistantPillView(picked, setup, info, {})).toMatchObject({ engine: "claude", provider: "gw", model: "Sonnet 5.5" });
  });

  it("folds antigravity and agy together when evaluating cross-engine availability", () => {
    const agyCatalog: AssistantLaunchers = {
      launchers: [
        { name: "agy", source: "agy", agent: "antigravity", assistant: true },
        { name: "claude", source: "builtin", agent: "claude" },
      ],
      def: { provider: "agy" },
      unavailable: [],
    };
    const agySetup = { provider: "agy", model: "gemini-4-neon", source: "own" as const };
    const panel = assistantPanel(agySetup, agyCatalog, () => ({ list: { agent: "agy", models: [] } }), {
      running: true,
      engine: "agy",
      switching: false,
    });
    expect(panel.providers.find((p) => p.id === "agy")?.unavailable).toBeUndefined();
    expect(panel.providers.find((p) => p.id === "claude")?.unavailable).toBe(
      t("chat-modelpanel.other_engine", { from: agentName("agy"), to: agentName("claude") }),
    );
  });

  it("preserves hub-provided edge_tier on launcher models", () => {
    const relayInfo: AssistantLaunchers = {
      launchers: [{ name: "relay", source: "persona", agent: "claude", display_name: "RelayGate" }],
      def: { provider: "relay" },
      unavailable: [],
    };
    const relayList = (): ModelList => ({
      list: {
        agent: "claude",
        models: [
          { id: "claude-opus-5-5", name: "Claude Opus 5.5", efforts: ["low", "high"] },
          { id: "gemini-4-neon", name: "Gemini 4 Neon", efforts: ["low", "high"], edge_tier: "bridged_stable" },
          { id: "gpt-6.2-sol", name: "GPT-6.2 Sol", efforts: ["low", "high"], edge_tier: "bridged_experimental" },
        ],
      },
    });
    const { providers } = assistantPanel({ provider: "relay", model: "claude-opus-5-5", source: "own" }, relayInfo, relayList);
    expect(providers[0].models?.filter((m) => !m.providerDefault).map((m) => [m.id, m.edgeTier])).toEqual([
      ["claude-opus-5-5", undefined],
      ["gemini-4-neon", "bridged_stable"],
      ["gpt-6.2-sol", "bridged_experimental"],
    ]);
  });
});

it("keeps an exhausted current launcher unavailable with its reset", () => {
  const reset = "2026-12-03T06:58:15Z";
  const unavailable = { name: "agy", display_name: "Antigravity", agent: "agy", code: "launcher_unhealthy", reason: "Subscription quota exhausted", resets_at: reset };
  const result = assistantPanel({ provider: "agy", source: "pick" }, { launchers: [], unavailable: [unavailable] }, listOf);
  const provider = result.providers.find((p) => p.id === "agy")!;
  expect(result.providers.filter((p) => p.id === "agy")).toHaveLength(1);
  expect(provider.unavailable).toBe(unavailable.reason);
  expect(provider.unavailableUntil).toBe(reset);
  expect(provider.models).toBeNull();
});


it("projects hub model quota metadata without disabling AGY", () => {
  const info = { launchers: [{ name: "agy", agent: "agy" }], unavailable: [], def: { provider: "agy" } } as AssistantLaunchers;
  const result = assistantPanel({ provider: "agy", source: "own" }, info, () => ({ list: {
    agent: "agy", models: [{ id: "gemini-4-carbon", name: "Carbon" }, { id: "gemini-4-neon-high", name: "Neon" }],
    unavailable_models: { "gemini-4-carbon": new Date(Date.now() + 3600_000).toISOString() },
  } }));
  expect(result.providers[0].unavailable).toBeUndefined();
  expect(result.providers[0].models?.[0].unavailable).toContain(t("ui-modelpanel.quota_exhausted"));
  expect(result.providers[0].models?.[0].unavailable).toContain(t("ui-modelpanel.quota_reset_estimate", { reset: "" }).trim());
  expect(result.providers[0].models?.[1].unavailable).toBeUndefined();
});

describe("resolveSpaceDispatchDefault", () => {
  const globalDef = { provider: "claude", model: "claude-opus-4-6", effort: "medium" };

  it("returns undefined when dispatch is empty or null so callers fall back to global default", () => {
    expect(resolveSpaceDispatchDefault(null, globalDef)).toBeUndefined();
    expect(resolveSpaceDispatchDefault({}, globalDef)).toBeUndefined();
  });

  it("uses space launcher without leaking global model or effort across launchers", () => {
    expect(resolveSpaceDispatchDefault({ launcher: "codex" }, globalDef)).toEqual({ provider: "codex" });
    expect(resolveSpaceDispatchDefault({ launcher: "codex", model: "gpt-5.4", effort: "high" }, globalDef)).toEqual({
      provider: "codex",
      model: "gpt-5.4",
      effort: "high",
    });
  });

  it("maps runtime+channel routes into synthetic execution provider IDs", () => {
    const def = resolveSpaceDispatchDefault({ runtime: "claude", channel: "gw", model: "opus", effort: "high" }, globalDef);
    expect(def).toEqual({ provider: "execution:gw:claude", runtime: "claude", model: "opus", effort: "high" });
    const setup = assistantSetup({ session: undefined, isMain: false, kept: true, def }, info);
    expect(setup).toMatchObject({ provider: "execution:gw:claude", runtime: "claude", channel: "gw", model: "opus", effort: "high", source: "default" });
  });

  it("inherits global provider when only model or effort is overridden", () => {
    expect(resolveSpaceDispatchDefault({ model: "claude-sonnet-4-6", effort: "low" }, globalDef)).toEqual({
      provider: "claude",
      model: "claude-sonnet-4-6",
      model_source: undefined,
      effort: "low",
    });
  });
});

it("resolves a legacy misaligned agy variant pick (medium + xhigh) in assistantSetup and assistantPillView", () => {
  const agyInfo: AssistantLaunchers = {
    launchers: [{ name: "agy", agent: "agy", source: "agy", assistant: true }],
    unavailable: [],
  };
  const agyCatalog: ModelList = {
    list: {
      agent: "agy",
      models: [
        { id: "gemini-test-neon-medium", name: "Gemini Test Neon (Medium)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "medium" },
        { id: "gemini-test-neon-xhigh", name: "Gemini Test Neon (XHigh)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "xhigh" },
      ],
    },
  };
  const c = chat({
    session: session({
      agent: "agy",
      launcher: "agy",
      model: "gemini-test-neon-xhigh",
      requested_model: "gemini-test-neon-medium",
      effort: "xhigh",
      model_pick: { launcher: "agy", model: "gemini-test-neon-medium", effort: "xhigh" },
    }),
  });
  const setup = assistantSetup(c, agyInfo);
  expect(setup).toEqual({ provider: "agy", model: "gemini-test-neon-xhigh", source: "pick" });
  expect(assistantPillView(c, setup, agyInfo, agyCatalog)).toMatchObject({
    engine: "agy",
    model: "Gemini Test Neon",
    effort: "xhigh",
  });
});

it("keeps High disabled while its quota awaits verification", () => {
  const info = { launchers: [{ name: "agy", agent: "agy" }], unavailable: [], def: { provider: "agy" } } as AssistantLaunchers;
  const result = assistantPanel({ provider: "agy", source: "own" }, info, () => ({ list: {
    agent: "agy", models: [{ id: "gemini-4-neon-high", name: "High" }, { id: "other", name: "Other" }],
    unavailable_models: { "gemini-4-neon-high": "2026-12-03T06:58:00Z", other: null },
    pending_quota_models: ["gemini-4-neon-high"],
  } }));
  const rows = result.providers[0].models;
  expect(rows?.[0].unavailable).toBe(t("ui-modelpanel.quota_pending"));
  expect(rows?.[1].unavailable).toBe(t("ui-modelpanel.quota_exhausted"));
});

describe("runtime launcher without a model list (#31512)", () => {
  const sharedFixture: AssistantLaunchers = {
    launchers: [
      { name: "runtime", source: "runtime", agent: "claude", assistant: true, model: "默认" },
      { name: "codex-gw", source: "persona", agent: "codex", model: "gpt-5.5" },
      { name: "team-api", source: "persona", agent: "claude", model: "claude-sonnet-4-5" },
    ],
    def: { provider: "runtime" },
    unavailable: [],
  };
  const fixtureLists: Record<string, ModelList> = {
    runtime: { list: { agent: "claude", models: [] } },
    "codex-gw": { list: { agent: "codex", models: [] } },
    "team-api": { list: { agent: "claude", models: [] } },
  };
  const fixtureListOf = (name: string) => fixtureLists[name] ?? {};

  it("synthesizes a pickable Default model row for a runtime launcher with an empty model list and placeholder model", () => {
    const main = chat({
      isMain: true,
      followsDefault: true,
      session: session({ launcher: "claude", agent: "claude", model: "opus", effort: "high" }),
    });
    const setup = assistantSetup(main, sharedFixture);
    expect(setup).toEqual({ provider: "claude", model: "opus", effort: "high", source: "own" });

    const { providers, state } = assistantPanel(setup, sharedFixture, fixtureListOf, { running: true, engine: "claude", switching: true });
    const runtime = providers.find((p) => p.id === "runtime")!;
    expect(runtime.isDefault).toBe(true);
    expect(runtime.unavailable).toBeUndefined();
    expect(runtime.models).toEqual([
      {
        id: "default",
        name: t("ui-modelpanel.default_row"),
        description: t("ui-modelpanel.desc_use_default"),
        providerDefault: true,
        efforts: [],
      },
    ]);
    // Selecting the runtime Default row produces a model-less launcher pick that triggers the connection switch.
    expect(assistantPickOf({ provider: "runtime", model: "default" }, fixtureLists.runtime.list, state.current)).toEqual({ launcher: "runtime" });
    const sections = panelSections({ providers, state, view: { kind: "provider", provider: "runtime" }, query: "", favorites: [], recent: [], overrides: {} });
    expect(sections).toHaveLength(1);
    expect(sections[0].rows.map((r) => [r.provider.id, r.model.id])).toEqual([["runtime", "default"]]);
  });

  it("highlights the synthesized Default row as current when the conversation already runs on that runtime launcher", () => {
    const onRuntime = chat({
      isMain: true,
      followsDefault: true,
      session: session({ launcher: "runtime", agent: "claude", source_kind: "runtime", source_instance_id: "runtime", model: undefined, effort: undefined }),
    });
    const setup = assistantSetup(onRuntime, sharedFixture);
    expect(setup).toEqual({ provider: "runtime", model: undefined, effort: undefined, source: "default" });
    const { state } = assistantPanel(setup, sharedFixture, fixtureListOf, { running: true, engine: "claude", switching: true });
    expect(state.current).toEqual({ provider: "runtime", model: "default" });
    expect(assistantPickOf({ provider: "runtime", model: "default" }, fixtureLists.runtime.list, state.current)).toBeNull();
  });
});

describe("unavailable providers in assistantPillView", () => {
  it("matches unavailable entries by exact or launcher-prefixed name and ignores synthetic execution ids", () => {
    expect(findAssistantUnavailable(info, "gpt-direct")?.display_name).toBe("GPT direct");
    expect(findAssistantUnavailable(info, "launcher.gpt-direct")?.display_name).toBe("GPT direct");
    expect(findAssistantUnavailable(info, "execution:gpt-direct:claude")).toBeUndefined();
  });

  it("keeps an unavailable direct API default or pick on engine 'api' with its display_name", () => {
    const outOfScopeApi: AssistantLaunchers = {
      launchers: [{ name: "claude", source: "builtin" }],
      def: { provider: "launcher.messages-oos", model: "claude-sonnet-5-5" },
      unavailable: [
        { name: "messages-oos", display_name: "Team Messages API", kind: "api", api: "messages", code: "launcher_out_of_scope", reason: "Out of scope" },
        { name: "gpt-direct", display_name: "GPT direct", kind: "api", api: "responses", code: "api_protocol", reason: "Responses API" },
      ],
    };

    const freshDefault = chat({ isMain: true, session: undefined });
    const freshSetup = assistantSetup(freshDefault, outOfScopeApi);
    expect(freshSetup).toMatchObject({ provider: "launcher.messages-oos", model: "claude-sonnet-5-5", source: "default" });
    expect(assistantPillView(freshDefault, freshSetup, outOfScopeApi, {})).toMatchObject({
      engine: "api",
      provider: "Team Messages API",
      model: "Sonnet 5.5",
    });

    const runningClaude = chat({ isMain: true, session: session({ agent: "claude", launcher: "claude", model: "claude-opus-5-5" }) });
    const runningSetup = assistantSetup(runningClaude, outOfScopeApi);
    expect(runningSetup).toMatchObject({ provider: "launcher.messages-oos", model: "claude-sonnet-5-5", source: "default" });
    expect(assistantPillView(runningClaude, runningSetup, outOfScopeApi, { list: { agent: "claude", models: [] } })).toMatchObject({
      engine: "api",
      provider: "Team Messages API",
      model: "Sonnet 5.5",
    });

    const pickedDirect = chat({ session: session({ model_pick: { launcher: "gpt-direct", model: "gpt-5.4" } }) });
    const pickedSetup = assistantSetup(pickedDirect, outOfScopeApi);
    expect(assistantPillView(pickedDirect, pickedSetup, outOfScopeApi, { list: { agent: "claude", models: [] } })).toMatchObject({
      engine: "api",
      provider: "GPT direct",
      model: "GPT-5.4",
    });
  });

  it("never misclassifies an unavailable direct API named after a marked runtime or leaks legacy Claude session metadata", () => {
    const colliding: AssistantLaunchers = {
      launchers: [
        { name: "claude", source: "builtin" },
        { name: "opencode-rt", source: "opencode", display_name: "OpenCode", agent: "opencode", assistant: true },
      ],
      def: { provider: "opencode", model: "gpt-5.4" },
      unavailable: [
        { name: "opencode", display_name: "OpenCode Direct", kind: "api", agent: "", api: "chat", code: "api_protocol", reason: "Chat Completions API" },
      ],
    };

    const runningClaude = chat({ isMain: true, session: session({ agent: "claude", launcher: "claude", model: "claude-opus-5-5" }) });
    const setup = assistantSetup(runningClaude, colliding);
    expect(setup).toMatchObject({ provider: "opencode", model: "gpt-5.4", source: "default" });
    expect(assistantPillView(runningClaude, setup, colliding, { list: { agent: "opencode", models: [] } })).toMatchObject({
      engine: "api",
      provider: "OpenCode Direct",
      model: "GPT-5.4",
    });

    const legacyClaude = chat({
      isMain: true,
      def: { provider: "opencode" },
      session: session({ agent: "claude", launcher: undefined, model: "claude-sonnet-5-5", agent_label: "Claude Custom" }),
    });
    const legacySetup = assistantSetup(legacyClaude, colliding);
    const legacyView = assistantPillView(legacyClaude, legacySetup, colliding, {});
    expect(legacyView).toMatchObject({ engine: "api", provider: "OpenCode Direct" });
    expect(legacyView.model).toBeUndefined();
    expect(legacyView.engineLabel).toBeUndefined();
  });

  it("preserves engine and display_name for unavailable non-API providers such as Codex and Paseo", () => {
    const nonApiUnavailable: AssistantLaunchers = {
      launchers: [{ name: "claude", source: "builtin" }],
      def: { provider: "claude" },
      unavailable: [
        { name: "codex-work", display_name: "Codex Work", kind: "launcher", agent: "codex", code: "launcher_out_of_scope", reason: "Out of scope" },
        { name: "grok", display_name: "Grok", kind: "launcher", agent: "paseo", code: "not_main_chat", reason: "Cannot run main chat" },
      ],
    };

    const codexPick = chat({ session: session({ model_pick: { launcher: "codex-work", model: "gpt-5.5" } }) });
    expect(assistantPillView(codexPick, assistantSetup(codexPick, nonApiUnavailable), nonApiUnavailable, {})).toMatchObject({
      engine: "codex",
      provider: "Codex Work",
      model: "GPT-5.5",
    });

    const paseoPick = chat({ session: session({ model_pick: { launcher: "grok", model: "grok-4" } }) });
    expect(assistantPillView(paseoPick, assistantSetup(paseoPick, nonApiUnavailable), nonApiUnavailable, {})).toMatchObject({
      engine: "grok",
      provider: "Grok",
      model: "Grok 4",
    });
  });
});
