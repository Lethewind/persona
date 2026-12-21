// @vitest-environment jsdom
// The model panel's data for an Agent's chat (#5032, lib/session-models.ts and lib/session-panel.ts): the computer's
// launchers as providers, the session's own the only one that switches (others wait for #5035, another engine needs a new
// conversation, a Codex thread keeps its model), the row it runs, what a pick sends and in which order, what the pill
// says, and the lists kept and read again behind them.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import type { LauncherModels } from "./launcher-models";
import { currentModelRow, defaultRunsName, mainDefault, modelLabel, modelList, pillView, readAssistantLaunchers, readMainDefault, readModels, sessionModelHost, sessionSwitches, type ModelList } from "./session-models";
import { forgetModel } from "./session-model-more";
import { pickPlan, sessionPanel, speedStep } from "./session-panel";
import type { Launcher, Session } from "./types";

const ALL = ["low", "medium", "high", "xhigh", "max"];
const claudeList: LauncherModels = {
  agent: "claude",
  models: [
    { id: "default", name: "Default (recommended)", default: true, resolved: "claude-opus-5-5", efforts: ALL, default_effort: "high" },
    { id: "opus", name: "Opus 5.5", resolved: "claude-opus-5-5", efforts: ALL, default_effort: "high", description: "Most capable", price: { input: 4, output: 20, cache_read: 0.2 } },
    { id: "haiku", name: "Haiku 5.5", resolved: "claude-haiku-5-5", efforts: ["low", "high"] },
    { id: "vendor/model-x", name: "vendor/model-x", custom: true },
  ],
};
const codexList: LauncherModels = { agent: "codex", models: [{ id: "gpt-5.5", name: "gpt-5.5", efforts: ["low", "high"] }, { id: "gpt-5.5-mini", name: "gpt-5.5-mini" }] };
const launchers: Launcher[] = [{ name: "claude" }, { name: "gateway" }, { name: "cx", agent: "codex" }];

const session = (x: Partial<Session> = {}): Session =>
  ({ machine_id: "mac", session_id: "s1", title: "t", cwd: "/code", status: "idle", state: "idle", agent: "claude", launcher: "gateway", model: "claude-opus-5-5", effort: "high", context_window: 200000, ...x }) as Session;
const codex = (x: Partial<Session> = {}) =>
  session({ agent: "codex", source_kind: "codex_app_server", launcher: "cx", capabilities: { send: true }, model: "gpt-5.5", efforts: ["low", "medium", "high"], service_tiers: [{ id: "default", name: "Standard" }, { id: "priority", name: "Fast" }], ...x });
const lists = (m: Record<string, ModelList>) => (name: string) => m[name] ?? {};

describe("the providers of an Agent's chat", () => {
  it("are the computer's launchers in their order, the session's own the one that switches", () => {
    const { providers, state } = sessionPanel(session(), launchers, lists({ gateway: { list: claudeList }, claude: { list: claudeList }, cx: { list: codexList } }));
    expect(providers.map((p) => [p.id, p.engine])).toEqual([["claude", "claude"], ["gateway", "claude"], ["cx", "codex"]]);
    const [plain, own, cx] = providers;
    expect(own.unavailable).toBeUndefined();
    expect(own.typable).toBe(true);
    expect(plain.unavailable).toBe(t("chat-modelpanel.other_provider"));
    expect(cx.unavailable).toBe(t("chat-modelpanel.other_engine", { from: "Claude Code", to: "Codex" }));
    expect(state.recommended).toEqual(["gateway"]);
    // the alias that stands for what runs, not the default entry that does too
    expect(state.current).toEqual({ provider: "gateway", model: "opus", effort: "high" });
    expect(state.busy).toBeUndefined();
  });

  it("maps each model: its name, efforts, default effort, description; the row that runs knows its context window", () => {
    const { providers } = sessionPanel(session(), launchers, lists({ gateway: { list: claudeList } }));
    const own = providers.find((p) => p.id === "gateway")!;
    expect(own.models).toEqual([
      // Claude Code's own default entry in plain words: Default model, and the model it runs now (#26534)
      { id: "default", name: t("ui-modelpanel.default_row"), description: t("ui-modelpanel.default_row_runs", { model: "Opus 5.5" }), runs: "Opus 5.5", providerDefault: true, resolved: "claude-opus-5-5", efforts: ALL, defaultEffort: "high" },
      { id: "opus", name: "Opus 5.5", resolved: "claude-opus-5-5", efforts: ALL, defaultEffort: "high", description: "Most capable", context: 200000, price: { input: 4, output: 20, cache_read: 0.2 } },
      { id: "haiku", name: "Haiku 5.5", resolved: "claude-haiku-5-5", efforts: ["low", "high"] },
      // a typed ID's efforts aren't known: Claude Code takes any
      { id: "vendor/model-x", name: "Model X", efforts: ALL, custom: true },
    ]);
  });

  it("Claude Code's default entry names the model a launcher's own settings fix, where the node marks that model's row instead", () => {
    // the entry's own words are about the model it resolves to, not the one that runs: they are left out
    const fixedList: LauncherModels = { agent: "claude", models: [
      { id: "default", name: "Default (recommended)", description: "Opus 5.5 · Most capable for complex work", resolved: "claude-opus-5-5", efforts: ALL },
      { id: "claude-fable-5-2[1m]", name: "Fable", default: true, efforts: ALL },
    ] };
    const { providers } = sessionPanel(session(), launchers, lists({ gateway: { list: fixedList } }));
    const own = providers.find((p) => p.id === "gateway")!;
    expect(own.models!.map((m) => [m.id, m.name, m.description, m.providerDefault])).toEqual([
      ["default", t("ui-modelpanel.default_row"), t("ui-modelpanel.default_row_runs", { model: "Fable" }), true],
      // the context window its id carries is the row's line (its name no longer says it)
      ["claude-fable-5-2[1m]", "Fable", t("ui-modelpanel.context", { value: "1M" }), undefined],
    ]);
    // the launcher's summary names the same model
    expect(own.defaultModel).toBe("Fable");
  });

  it("Claude Code's default entry keeps its own description while it is what runs, naming its model once", () => {
    const described: LauncherModels = { agent: "claude", models: [
      { ...claudeList.models[0], description: "Opus 5.5 · Most capable for complex work" },
      ...claudeList.models.slice(1),
    ] };
    const own = sessionPanel(session(), launchers, lists({ gateway: { list: described } })).providers.find((p) => p.id === "gateway")!;
    expect(own.models![0]).toMatchObject({ id: "default", description: `${t("ui-modelpanel.default_row_runs", { model: "Opus 5.5" })} · Most capable for complex work`, runs: "Opus 5.5" });
    expect(own.defaultModel).toBe("Opus 5.5");
  });

  it("puts the session's own launcher first when the computer doesn't list it, and says while lists are read or failed", () => {
    const { providers } = sessionPanel(session({ launcher: "gone" }), launchers, lists({ claude: { error: "claude 没有登录" } }));
    expect(providers.map((p) => p.id)).toEqual(["gone", "claude", "gateway", "cx"]);
    // the own list on its way: the model it runs is its row meanwhile (its flyout works)
    expect(providers[0]).toMatchObject({ loading: true });
    expect(providers[0].models!.map((m) => m.id)).toEqual(["claude-opus-5-5"]);
    expect(providers[1]).toMatchObject({ models: null, error: "claude 没有登录" });
    expect(providers[1].loading).toBeUndefined();
    // before the launchers are read: the own one alone
    expect(sessionPanel(session(), undefined, lists({})).providers.map((p) => p.id)).toEqual(["gateway"]);
  });

  it("adds the model it runs when the list doesn't name it, and has no current model before one is known", () => {
    const own = (s: Session, l: ModelList) => sessionPanel(s, [], lists({ gateway: l })).providers[0];
    const sonnet = own(session({ model: "claude-sonnet-4-9" }), { list: claudeList });
    expect(sonnet.models!.at(-1)).toEqual({ id: "claude-sonnet-4-9", name: "Sonnet 4.9", efforts: ALL, context: 200000 });
    // an older hub has no list: the model still has its row
    expect(own(session(), { list: null }).models).toEqual([{ id: "claude-opus-5-5", name: "Opus 5.5", efforts: ALL, context: 200000 }]);
    // no reply and no requested model yet: no row is claimed to be the running one, even when the catalog has a default
    expect(sessionPanel(session({ model: undefined, requested_model: undefined }), [], lists({ gateway: { list: claudeList } })).state.current).toBeNull();
    expect(sessionPanel(session({ model: undefined, requested_model: undefined }), [], lists({})).state.current).toBeNull();
  });

  it("says why when the launcher fixes its model, and takes no typed ID then", () => {
    const own = sessionPanel(session(), [], lists({ gateway: { list: { ...claudeList, locked: "--model" } } })).providers[0];
    expect(own.locked).toBe(t("composer.locked"));
    expect(own.typable).toBeUndefined();
  });

  it("is busy while the agent works or waits on you", () => {
    expect(sessionPanel(session({ status: "working", state: "working" }), [], lists({})).state.busy).toBe(t("composer.busy"));
    expect(sessionPanel(session({ state: "needs_you" }), [], lists({})).state.busy).toBe(t("composer.busy"));
  });

  it("a Codex thread keeps its model: its own rows say why, the model it runs has the thread's efforts and Fast", () => {
    const { providers, state } = sessionPanel(codex({ service_tier: "priority" }), launchers, lists({ cx: { list: codexList } }));
    const own = providers.find((p) => p.id === "cx")!;
    expect(own.unavailable).toBe(t("chat-modelpanel.model_fixed", { agent: "Codex" }));
    expect(own.typable).toBeUndefined();
    expect(state.recommended).toEqual([]);
    expect(state.busy).toBeUndefined();
    expect(state.current).toEqual({ provider: "cx", model: "gpt-5.5", effort: "high", speed: "fast" });
    expect(own.models![0]).toMatchObject({ id: "gpt-5.5", efforts: ["low", "medium", "high"], speeds: [{ id: "standard" }, { id: "fast" }] });
    expect(own.models![1].speeds).toBeUndefined();
    expect(providers.find((p) => p.id === "gateway")!.unavailable).toBe(t("chat-modelpanel.other_engine", { from: "Codex", to: "Claude Code" }));
  });

  it("switches models and efforts in-place on a Codex thread whose node advertises model capability", () => {
    const multiCodex: LauncherModels = {
      agent: "codex",
      models: [
        { id: "acme/gpt-5-pro", name: "Acme gpt-5-pro", efforts: ["low", "medium"], default_effort: "medium" },
        { id: "beta/gpt-5-pro", name: "Beta gpt-5-pro", efforts: ["low", "high", "xhigh"], default_effort: "high" },
      ],
    };
    const s = codex({ status: "working", state: "working", capabilities: { send: true, model: true }, model: "acme/gpt-5-pro", effort: "medium", efforts: ["low", "medium"] });
    const { providers, state } = sessionPanel(s, launchers, lists({ cx: { list: multiCodex } }));
    const own = providers.find((p) => p.id === "cx")!;
    expect(own.unavailable).toBeUndefined();
    expect(own.typable).toBe(true);
    expect(state.recommended).toEqual(["cx"]);
    expect(state.busy).toBeUndefined();
    expect(pickPlan(s, { provider: "cx", model: "beta/gpt-5-pro", effort: "xhigh" }, () => multiCodex)).toEqual([
      { model: "beta/gpt-5-pro" },
      { effort: "xhigh" },
    ]);
  });
});

describe("what a pick sends", () => {
  it("the model first, then the effort, each only when it differs", () => {
    expect(pickPlan(session(), { provider: "gateway", model: "haiku", effort: "low" }, () => claudeList)).toEqual([{ model: "haiku" }, { effort: "low" }]);
    expect(pickPlan(session(), { provider: "gateway", model: "opus", effort: "max" }, () => claudeList)).toEqual([{ effort: "max" }]);
    expect(pickPlan(session(), { provider: "gateway", model: "opus", effort: "high" }, () => claudeList)).toEqual([]);
    // the default entry goes by its id, as the popover sent it; without a reported or requested model it is a change
    expect(pickPlan(session(), { provider: "gateway", model: "default" }, () => claudeList)).toEqual([]);
    expect(pickPlan(session({ model: "claude-haiku-5-5" }), { provider: "gateway", model: "default" }, () => claudeList)).toEqual([{ model: "default" }]);
    expect(pickPlan(session({ model: undefined, requested_model: undefined }), { provider: "gateway", model: "default" }, () => claudeList)).toEqual([{ model: "default" }]);
    // the requested start model avoids sending the same pick again before the transcript confirms it
    expect(pickPlan(session({ model: undefined, requested_model: "claude-opus-5-5" }), { provider: "gateway", model: "opus" }, () => claudeList)).toEqual([]);
    expect(pickPlan(session({ model: undefined, requested_model: "relay/ark/kuka-t[1m]" }), { provider: "gateway", model: "relay/ark/kuka-t[1m]" }, () => claudeList)).toEqual([]);
  });

  it("a model ID typed by hand goes as it is (#1644); one the hub would refuse doesn't go", () => {
    expect(pickPlan(session(), { provider: "gateway", model: "~vendor/model-latest" }, () => claudeList)).toEqual([{ model: "~vendor/model-latest" }]);
    expect(pickPlan(session(), { provider: "gateway", model: "vendor/model-x" }, () => claudeList)).toEqual([{ model: "vendor/model-x" }]);
    expect(pickPlan(session(), { provider: "gateway", model: "a;b" }, () => claudeList)).toBeNull();
    // the list couldn't be read: still offered
    expect(pickPlan(session(), { provider: "gateway", model: "vendor/model-y" }, () => undefined)).toEqual([{ model: "vendor/model-y" }]);
  });

  it("nothing for another launcher, or another model where the agent can't switch", () => {
    expect(pickPlan(session(), { provider: "claude", model: "haiku" }, () => claudeList)).toBeNull();
    expect(pickPlan(session({ status: "offline", state: "offline", agent_surface: "desktop" }), { provider: "gateway", model: "haiku" }, () => claudeList)).toBeNull();
    expect(pickPlan(codex(), { provider: "cx", model: "gpt-5.5-mini" }, () => codexList)).toBeNull();
    // Offline Claude terminal sessions save model + effort for next start on their own launcher.
    expect(pickPlan(session({ status: "offline", state: "offline" }), { provider: "gateway", model: "haiku", effort: "low" }, () => claudeList)).toEqual([{ model: "haiku" }, { effort: "low" }]);
    expect(pickPlan(session({ status: "offline", state: "offline" }), { provider: "claude", model: "haiku" }, () => claudeList, { switching: true })).toBeNull();
  });

  it("a Codex thread: its effort and its speed, Standard back from Fast", () => {
    expect(pickPlan(codex(), { provider: "cx", model: "gpt-5.5", effort: "low", speed: "fast" }, () => codexList)).toEqual([{ effort: "low" }, { service_tier: "priority" }]);
    expect(pickPlan(codex({ service_tier: "priority" }), { provider: "cx", model: "gpt-5.5", speed: "standard" }, () => codexList)).toEqual([{ service_tier: "default" }]);
    // An ordinary model pick leaves the current speed alone.
    expect(pickPlan(codex({ service_tier: "priority" }), { provider: "cx", model: "gpt-5.5" }, () => codexList)).toEqual([]);
  });

  it("an Antigravity variant brings its own thinking level", () => {
    const agy = session({ agent: "agy", launcher: "agy", source_kind: "runtime", capabilities: { send: true, model: true }, model: "future-medium", effort: "medium" });
    const list: LauncherModels = { agent: "agy", models: [
      { id: "future-medium", name: "Future Medium", efforts: ["low", "medium", "high"], default_effort: "medium" },
      { id: "future-high", name: "Future High", efforts: ["low", "medium", "high"], default_effort: "high" },
    ] };
    expect(pickPlan(agy, { provider: "agy", model: "future-high" }, () => list)).toEqual([{ model: "future-high" }]);
    expect(pickPlan(agy, { provider: "agy", model: "future-high", effort: "low" }, () => list)).toEqual([{ model: "future-high" }, { effort: "low" }]);
    expect(pickPlan(agy, { provider: "agy", model: "future-high", effort: "high" }, () => list)).toEqual([{ model: "future-high" }]);
    // its rows have no slider: the variants are the levels
    expect(sessionPanel(agy, [], lists({ agy: { list } })).providers[0].models!.every((m) => m.efforts.length === 0)).toBe(true);
    expect(sessionPanel({ ...agy, effort: undefined }, [], lists({ agy: { list } })).providers[0].models?.[0].defaultEffort).toBe("medium");

    // Live terminal agy session (no source_kind) also switches model and effort without the companion host.
    const agyTerm = session({
      agent: "agy",
      launcher: undefined,
      pane_id: "herdr:w1:p1",
      capabilities: { read: true, send: true, modes: false, model: true },
      model: "future-medium",
      effort: "medium",
      efforts: ["low", "medium", "high"],
    });
    expect(sessionModelHost(agyTerm)).toBeUndefined();
    expect(sessionModelHost(session({ agent: "agy", source_kind: "runtime", source_instance_id: "agy" }))).toBe("agy");
    expect(sessionModelHost(session({ agent: "agy", source_kind: "runtime", source_instance_id: "agy-work" }))).toBe("agy");
    expect(sessionModelHost(session({ agent: "agy", source_kind: "runtime", source_instance_id: "agy-remote" }))).toBe("agy");
    expect(sessionModelHost(session({ agent: "agy", source_kind: "runtime", source_instance_id: "orca", host: "orca" }))).toBeUndefined();
    expect(sessionModelHost(session({ agent: "antigravity-desktop", source_kind: "runtime", source_instance_id: "antigravity-desktop" }))).toBeUndefined();
    expect(sessionSwitches(agyTerm)).toEqual({ model: true, effort: true });
    expect(pickPlan(agyTerm, { provider: "agy", model: "future-high" }, () => list)).toEqual([{ model: "future-high" }]);
    expect(pickPlan(agyTerm, { provider: "agy", model: "future-high", effort: "low" }, () => list)).toEqual([{ model: "future-high" }, { effort: "low" }]);
  });
});

describe("what the pill says", () => {
  it("the list's name for the model once read, a short id before; the launcher, engine, effort and speed", () => {
    expect(pillView(session(), { list: claudeList })).toEqual({ engine: "claude", provider: "gateway", model: "Opus 5.5", effort: "high", loading: false, failed: false });
    expect(pillView(session(), {}).model).toBe("Opus 5.5");
    expect(pillView(codex({ service_tier: "priority" }), {})).toMatchObject({ engine: "codex", provider: "cx", model: "GPT-5.5", speed: "fast" });
    expect(pillView(session({ launcher: undefined, agent: undefined }), {})).toMatchObject({ engine: "claude", provider: "claude" });
  });

  it("draws one of Paseo's providers as that provider, by its label, never 'paseo' (#8142)", () => {
    const grok = session({ agent: "paseo", agent_label: "Grok", launcher: "grok", source_kind: "runtime", source_instance_id: "paseo", model: "grok-4", effort: undefined });
    expect(pillView(grok, {})).toMatchObject({ engine: "grok", engineLabel: "Grok", provider: "grok" });
    expect(pillView(session({ agent: "paseo", agent_label: "Cursor", launcher: "cursor", source_kind: "runtime" }), {}).engine).toBe("cursor");
    expect(pillView(session(), {}).engineLabel).toBeUndefined();
  });

  it("uses the effort encoded by a catalog variant when the session reports only the model", () => {
    const model = "gemini-4-neon-xhigh";
    const agy = session({ agent: "agy", launcher: "agy", model, effort: undefined });
    const list: LauncherModels = { agent: "agy", models: [{ id: model, name: "Gemini 4 Neon (XHigh)", default_effort: "xhigh" }] };
    expect(pillView(agy, { list })).toMatchObject({ model: "Gemini 4 Neon", effort: "xhigh" });
    expect(pillView({ ...agy, effort: "medium" }, { list })).toMatchObject({ model: "Gemini 4 Neon", effort: "medium" });
  });

  it("draws a model the hub folded from its effort-suffixed ids by its canonical name, at the effort the running id carries", () => {
    const list: LauncherModels = {
      agent: "claude",
      models: [{
        id: "gemini-4-neon", name: "Gemini 4 Neon", efforts: ["low", "high", "xhigh"],
        aliases: ["gemini-4-neon-low", "gemini-4-neon-high", "gemini-4-neon-xhigh"],
        effort_models: { low: "gemini-4-neon-low", high: "gemini-4-neon-high", xhigh: "gemini-4-neon-xhigh" },
      }],
    };
    // the runtime is passed no effort of its own: the suffix is the effort, even beside a stale one
    const running = session({ model: "gemini-4-neon-xhigh", effort: "medium" });
    expect(pillView(running, { list })).toMatchObject({ model: "Gemini 4 Neon", effort: "xhigh" });
    expect(pillView(session({ model: "Gemini-4-Neon-High", effort: undefined }), { list })).toMatchObject({ model: "Gemini 4 Neon", effort: "high" });
    // the base id picked with an effort: the model's name, the effort picked
    expect(pillView(session({ model: "gemini-4-neon", effort: "low" }), { list })).toMatchObject({ model: "Gemini 4 Neon", effort: "low" });
    expect(currentModelRow(list.models, "gemini-4-neon-low")?.id).toBe("gemini-4-neon");
  });

  // A new Agent started on "Seed Ultrafast" through a gateway that answers as its deployment: the pill names the model
  // picked, as a Persona chat's does; the deployment's name goes on each reply (ReplyModel), never the composer.
  it("names the model picked, not the gateway's echo, beside its launcher", () => {
    const gatewayList = { agent: "claude", models: [{ id: "default", name: "Default (recommended)", resolved: "seed-lite", default: true }, { id: "seed-ultrafast[1m]", name: "seed-ultrafast[1m]" }, { id: "seed-lite", name: "seed-lite" }] };
    const echoed = session({ model: "model_api/seed-serving-dev-test-20261128", requested_model: "seed-ultrafast[1m]" });
    for (const e of [{ list: gatewayList }, {}, { loading: true }]) {
      expect(pillView(echoed, e)).toMatchObject({ provider: "gateway", model: "Seed Ultrafast" });
    }
    // the panel ticks the model picked
    expect(sessionPanel(echoed, [], lists({ gateway: { list: gatewayList } })).state.current).toMatchObject({ model: "seed-ultrafast[1m]" });
    // started on the launcher's default: the model that default runs, and while no list names it, what the replies say
    const byDefault = session({ model: "model_api/seed-serving-dev-test-20261128", requested_model: "" });
    expect(pillView(byDefault, { list: gatewayList }).model).toBe("Seed Lite");
    expect(pillView(byDefault, {}).model).toBe("Seed Serving Dev Test");
  });

  it("does not impersonate the catalog default before any model is known; requested and launch-advertised models still show", () => {
    const unreported = { model: undefined, requested_model: undefined };
    expect(pillView(session(unreported), { loading: true })).toMatchObject({ loading: true, failed: false });
    expect(pillView(session(unreported), { loading: true }).model).toBeUndefined();
    expect(pillView(session(), { list: claudeList, loading: true }).loading).toBe(false);
    expect(pillView(session(unreported), { error: "x" })).toMatchObject({ failed: true });
    expect(pillView(session(unreported), { error: "x" }).model).toBeUndefined();
    // no transcript model, no requested model: no catalog default claim
    expect(pillView(session(unreported), { list: claudeList }).model).toBeUndefined();
    expect(pillView(session(unreported), { list: claudeList }).effort).toBe("high");
    expect(pillView(session(unreported), { list: { agent: "claude", models: [{ id: "default", name: "Default (recommended)", default: true }] } }).model).toBeUndefined();

    const requested = session({ ...unreported, requested_model: "relay/ark/kuka-t[1m]" });
    expect(pillView(requested, { list: claudeList }, "stale-local-model")).toMatchObject({ model: "Kuka T" });
    expect(pillView(requested, {}).model).toBe("Kuka T");
    expect(pillView(session({ model: "relay/ark/kuka-t", requested_model: "relay/ark/kuka-t[1m]" }), {})).toMatchObject({ model: "Kuka T" });

    // An absent field is an older node / not observed yet, so this browser's optimistic launch value may fill in.
    expect(pillView(session(unreported), { list: claudeList }, "relay/ark/kuka-t[1m]").model).toBe("Kuka T");
    // An explicit empty string means launcher default and is authoritative over a stale local launch value.
    const defaultRequested = session({ ...unreported, requested_model: "" });
    expect(pillView(defaultRequested, { list: claudeList }, "stale-model")).toMatchObject({ model: "Opus 5.5", effort: "high" });
    expect(pillView(defaultRequested, {}).model).toBeUndefined();
    expect(pillView(defaultRequested, { list: { agent: "claude", models: [{ id: "default", name: "Default (recommended)", default: true }] } }).model).toBe("Default (recommended)");
    // The model asked for wins over the one the replies report (#26534): that one goes on each reply. A node that sends
    // no requested model (an older one, an observed session): the reported model, over the local launch value.
    expect(pillView(session({ model: "claude-haiku-5-5", requested_model: "relay/ark/kuka-t[1m]" }), { list: claudeList }, "stale-model").model).toBe("Kuka T");
    expect(pillView(session({ model: "claude-haiku-5-5", requested_model: undefined }), { list: claudeList }, "stale-model").model).toBe("Haiku 5.5");
  });

  it("shows the requested model as the panel's current row without treating it as transcript-confirmed", () => {
    const requested = session({ model: undefined, requested_model: "relay/ark/kuka-t[1m]" });
    const panel = sessionPanel(requested, [], lists({ gateway: { list: claudeList } }));
    expect(panel.state.current).toMatchObject({ provider: "gateway", model: "relay/ark/kuka-t[1m]" });
    expect(panel.providers[0].models!.at(-1)).toMatchObject({ id: "relay/ark/kuka-t[1m]", name: "Kuka T" });
    expect(pickPlan(requested, { provider: "gateway", model: "relay/ark/kuka-t[1m]", effort: "high" }, () => claudeList)).toEqual([]);

    const absent = session({ model: undefined, requested_model: undefined });
    expect(sessionPanel(absent, [], lists({ gateway: { list: claudeList } }), { displayModel: "relay/ark/kuka-t[1m]" }).state.current?.model).toBe("relay/ark/kuka-t[1m]");
    const explicitDefault = session({ model: undefined, requested_model: "" });
    expect(sessionPanel(explicitDefault, [], lists({ gateway: { list: claudeList } }), { displayModel: "stale-model" }).state.current?.model).toBe("default");
    expect(sessionPanel(explicitDefault, [], lists({}), { displayModel: "stale-model" }).state.current).toBeNull();
  });

  it("names what a start with no model runs: the list's name for the default entry's model, else a short form of its id", () => {
    const entry = { id: "default", name: "Default (recommended)", resolved: "claude-opus-5-5", efforts: ALL };
    expect(defaultRunsName(claudeList)).toBe("Opus 5.5");
    expect(defaultRunsName({ agent: "claude", models: [{ ...entry, default: true, resolved: "claude-sonnet-5-5" }] })).toBe("Sonnet 5.5");
    // nothing says what it runs
    expect(defaultRunsName({ agent: "claude", models: [{ id: "default", name: "Default (recommended)", default: true }] })).toBe("");
    expect(defaultRunsName(undefined)).toBe("");
    // a launcher whose own settings fix a model: the node marks that model's row default, the entry keeps what it
    // resolves to; the row marked is named by its own name, never by the entry that resolves to it too
    const fixed = (models: LauncherModels["models"]): LauncherModels => ({ agent: "claude", models: [entry, ...models] });
    expect(defaultRunsName(fixed([{ id: "opus", name: "Opus", default: true, resolved: "claude-opus-5-5" }]))).toBe("Opus");
    expect(defaultRunsName(fixed([{ id: "opus", name: "Opus", default: true, resolved: "claude-opus-5-5" }, { id: "claude-opus-5-5", name: "Opus 5.5" }]))).toBe("Opus 5.5");
    expect(defaultRunsName(fixed([{ id: "claude-fable-5-2[1m]", name: "Fable", default: true }]))).toBe("Fable");
    // a launcher that fixes its own --model, or whose list marks no default: the launcher's model
    expect(defaultRunsName({ ...claudeList, locked: "--model" }, "claude-haiku-5-5")).toBe("Haiku 5.5");
    expect(defaultRunsName({ ...claudeList, locked: "--model" })).toBe("");
    expect(defaultRunsName({ agent: "claude", models: [{ id: "opus", name: "Opus 5.5" }] }, "glm-5.3")).toBe("GLM 5.3");
    // Model settings name a model on it: that one, by the list's name, even where the entry resolves to it too; a launcher
    // that fixes its own --model still runs that
    expect(defaultRunsName(claudeList, undefined, "haiku")).toBe("Haiku 5.5");
    expect(defaultRunsName({ agent: "claude", models: [{ ...entry, default: true }, { id: "sonnet", name: "Sonnet 5.5", resolved: "claude-sonnet-5-5" }] }, undefined, "claude-opus-5-5")).toBe("Opus 5.5");
    expect(defaultRunsName({ ...claudeList, locked: "--model" }, "claude-haiku-5-5", "opus")).toBe("Haiku 5.5");
  });

  it("names ids by their names for people where no list does: no gateway route, no context-window marker (#26534)", () => {
    expect(modelLabel("claude-opus-5-5")).toBe("Opus 5.5");
    expect(modelLabel("anthropic/claude-opus-5-5")).toBe("Opus 5.5");
    expect(modelLabel("claude-opus-5-5[1m]")).toBe("Opus 5.5");
    expect(modelLabel("claude-fable-5-2[1m]")).toBe("Fable 5.2");
    expect(modelLabel("claude-sonnet-5-5[1m]")).toBe("Sonnet 5.5");
    expect(modelLabel("claude-opus-5-5-20260101")).toBe("Opus 5.5");
    expect(modelLabel("claude-haiku-5-5")).toBe("Haiku 5.5");
    expect(modelLabel("gpt-5.5-codex")).toBe("GPT-5.5 Codex");
    expect(modelLabel("vendor/model-x")).toBe("Model X");
    expect(modelLabel("route-a/gemini-4-carbon")).toBe("Gemini 4 Carbon");
    expect(modelLabel("acme/gpt-5-pro")).toBe("GPT-5 Pro");
    expect(currentModelRow(claudeList.models, "CLAUDE-HAIKU-5-5")?.id).toBe("haiku");
    expect(currentModelRow(claudeList.models, "nothing")).toBeUndefined();
  });

  it("names a gateway's echoed route by its model on the pill (the route is in the reply's details) while still matching the declared row in the panel", () => {
    const carbonList: LauncherModels = { agent: "claude", models: [{ id: "gemini-4-carbon", name: "Gemini 4 Carbon" }] };
    const routed = session({ model: "route-a/gemini-4-carbon" });
    expect(pillView(routed, { loading: true }).model).toBe("Gemini 4 Carbon");
    expect(pillView(routed, { list: carbonList }).model).toBe("Gemini 4 Carbon");
    const { state } = sessionPanel(routed, launchers, lists({ gateway: { list: carbonList } }));
    expect(state.current).toEqual({ provider: "gateway", model: "gemini-4-carbon", effort: "high" });
    expect(pickPlan(routed, { provider: "gateway", model: "gemini-4-carbon", effort: "high" }, () => carbonList)).toEqual([]);
    // A row that explicitly declares the full slash path still uses its own alias.
    const explicitSlash: LauncherModels = { agent: "claude", models: [{ id: "vendor/model-x", name: "Vendor Model X", custom: true }] };
    expect(pillView(session({ model: "vendor/model-x" }), { list: explicitSlash }).model).toBe("Vendor Model X");
  });

  it("prefers an exact row, then folds a gateway's routed echo or 1M spelling", () => {
    expect(currentModelRow(claudeList.models, "claude-opus-5-5")?.id).toBe("opus");
    const carbon = [{ id: "gemini-4-carbon", name: "Gemini 4 Carbon" }];
    expect(currentModelRow(carbon, "passthrough/route-gemini-4-carbon/gemini-4-carbon")?.id).toBe("gemini-4-carbon");
    const oneM = [{ id: "gemini-4-carbon[1m]", name: "Gemini 4 Carbon" }];
    expect(currentModelRow(oneM, "gemini-4-carbon")?.id).toBe("gemini-4-carbon[1m]");
    // The default entry only stands in when no other row names the model, an exact hit of its own included.
    expect(currentModelRow(claudeList.models, "default")?.id).toBe("default");
    expect(currentModelRow([claudeList.models[0], ...carbon], "gemini-4-carbon")?.id).toBe("gemini-4-carbon");
  });
});

// ── the lists kept for the page's life ──
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
// One macrotask, not a fixed number of microtasks: api() resolves through a few promise steps of its own (#23003).
const flush = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

describe("reading the lists", () => {
  let waiting: { url: string; answer: (r: Response) => void }[];
  let calls: { method: string; url: string }[];
  beforeEach(() => {
    waiting = [];
    calls = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      calls.push({ method: init?.method ?? "GET", url });
      return new Promise<Response>((answer) => waiting.push({ url, answer }));
    }));
  });
  afterEach(() => vi.unstubAllGlobals());
  const answer = async (part: string | RegExp, r: Response) => {
    const at = waiting.findIndex((w) => typeof part === "string" ? w.url.includes(part) : part.test(w.url));
    waiting.splice(at, 1)[0].answer(r);
    await flush();
  };

  describe("reading the main chat's default", () => {
    const assistantRequest = /\/launchers\?purpose=assistant$/;
    const mainRequest = "/launchers?purpose=assistant.main";
    const purposes = () => calls.map(({ url }) => new URL(url, location.href).searchParams.get("purpose"));
    const main = { provider: "claude", model: "opus" };

    it("shares the assistant launcher request when it includes the main default", async () => {
      const mid = "m-main-merged";
      const reads = [readAssistantLaunchers(mid), readMainDefault(mid)];
      await flush();
      expect(purposes()).toEqual(["assistant"]);
      await answer(assistantRequest, json({ launchers, main_default: main }));
      await Promise.all(reads);
      expect(purposes()).toEqual(["assistant"]);
      expect(mainDefault(mid)).toEqual(main);
    });

    it("reads the main purpose after an older manager omits the field", async () => {
      const mid = "m-main-legacy";
      const reads = [readAssistantLaunchers(mid), readMainDefault(mid)];
      await flush();
      expect(purposes()).toEqual(["assistant"]);
      await answer(assistantRequest, json({ launchers }));
      expect(purposes()).toEqual(["assistant", "assistant.main"]);
      await answer(mainRequest, json({ default: main }));
      await Promise.all(reads);
      expect(mainDefault(mid)).toEqual(main);
    });

    it("treats an explicit null main default as a complete answer", async () => {
      const mid = "m-main-null";
      const reads = [readAssistantLaunchers(mid), readMainDefault(mid)];
      await answer(assistantRequest, json({ launchers, default: main, main_default: null }));
      expect(purposes()).toEqual(["assistant"]);
      await Promise.all(reads);
      expect(mainDefault(mid)).toBeUndefined();
    });

    it("refreshes the main default with one launcher request when the panel asks for it first", async () => {
      const mid = "m-main-refresh";
      const initial = readAssistantLaunchers(mid);
      await answer(assistantRequest, json({ launchers, main_default: main }));
      await initial;
      expect(mainDefault(mid)).toEqual(main);

      const reads = [readMainDefault(mid, { again: true }), readAssistantLaunchers(mid, { again: true })];
      const updated = { ...main, model: "sonnet" };
      await answer(assistantRequest, json({ launchers, main_default: updated }));
      expect(purposes()).toEqual(["assistant", "assistant"]);
      await Promise.all(reads);
      expect(mainDefault(mid)).toEqual(updated);
    });

    it("falls back to the main purpose after a failed launcher read", async () => {
      const mid = "m-main-failed";
      const reads = [readAssistantLaunchers(mid), readMainDefault(mid)];
      await flush();
      expect(purposes()).toEqual(["assistant"]);
      await answer(assistantRequest, json({ error: "offline" }, 500));
      expect(purposes()).toEqual(["assistant", "assistant.main"]);
      await answer(mainRequest, json({ default: main }));
      await Promise.all(reads);
      expect(mainDefault(mid)).toEqual(main);
    });

    it("reads the main purpose directly without a pending or merged launcher read", async () => {
      const mid = "m-main-only";
      const read = readMainDefault(mid);
      await flush();
      expect(purposes()).toEqual(["assistant.main"]);
      await answer(mainRequest, json({ default: main }));
      await read;
      expect(mainDefault(mid)).toEqual(main);
    });
  });

  it("reads once, then shows the last list at once and reads it again behind it", async () => {
    void readModels("m-once", "gateway");
    await flush();
    expect(modelList("m-once", "gateway")).toEqual({ list: undefined, loading: true });
    await answer("/machines/m-once/launchers/gateway/models", json(claudeList));
    expect(modelList("m-once", "gateway").list?.models).toHaveLength(4);
    await readModels("m-once", "gateway"); // kept: no second read
    expect(calls).toHaveLength(1);
    void readModels("m-once", "gateway", { again: true });
    await flush();
    expect(modelList("m-once", "gateway")).toMatchObject({ loading: true, list: { agent: "claude" } });
    // a failed read again keeps the list shown, and says nothing
    await answer("/machines/m-once/launchers/gateway/models", json({ error: "offline" }, 502));
    expect(modelList("m-once", "gateway")).toEqual({ list: expect.objectContaining({ agent: "claude" }) });
  });

  it("says why when the first read fails", async () => {
    void readModels("m-fail", "gateway");
    await flush();
    await answer("/machines/m-fail/launchers/gateway/models", json({ error: "claude 没有登录" }, 502));
    expect(modelList("m-fail", "gateway").error).toContain("claude 没有登录");
    expect(modelList("m-fail", "gateway").list).toBeUndefined();
  });

  it("settles a failed model lookup with the hub hint and clears it on retry", async () => {
    const opts = { purpose: "assistant", refresh: true } as const;
    const lookup = () => readModels("m-lookup", "agy", opts);
    const result = () => modelList("m-lookup", "agy", "assistant");
    const path = "/machines/m-lookup/launchers/agy/models";
    const first = lookup();
    await flush();
    await answer(path, json({ code: "internal", error: "private detail", user_message: "Gemini HTTP 404" }, 502));
    await first;
    expect(result()).toEqual({ error: expect.stringContaining("Gemini HTTP 404") });
    const retry = lookup();
    await flush();
    expect(result().loading).toBe(true);
    const list = { agent: "agy", models: [{ id: "gemini", name: "Gemini" }] };
    await answer(path, json(list));
    await retry;
    expect(result()).toEqual({ list });
  });

  it("keeps the previous list and reports a failed manual refresh", async () => {
    void readModels("m-refresh", "gateway");
    await flush();
    await answer("/machines/m-refresh/launchers/gateway/models", json(claudeList));

    void readModels("m-refresh", "gateway", { refresh: true });
    await flush();
    await answer("/machines/m-refresh/launchers/gateway/models?refresh=1", json({ error: "offline" }, 502));
    expect(modelList("m-refresh", "gateway")).toEqual({ list: claudeList, error: expect.stringContaining("offline") });
  });

  it("keeps an assistant's shell models separate from the same named Agent provider", async () => {
    const agent = readModels("m-purpose", "shared");
    const assistant = readModels("m-purpose", "shared", { purpose: "assistant" });
    await flush();
    expect(waiting).toHaveLength(2);
    await answer("/models?purpose=assistant", json({ agent: "claude", models: [{ id: "shell-model", name: "Shell" }] }));
    await answer("/models", json({ agent: "claude", models: [{ id: "engine-model", name: "Engine" }] }));
    await Promise.all([agent, assistant]);
    expect(modelList("m-purpose", "shared", "assistant").list?.models[0].id).toBe("shell-model");
    expect(modelList("m-purpose", "shared").list?.models[0].id).toBe("engine-model");
    await readModels("m-purpose", "shared", { purpose: "assistant" });
    expect(calls).toHaveLength(2);
  });

  it("forgets a shared custom model across hosts and purposes with one request", async () => {
    const catalogs = [{}, { purpose: "assistant" }, { host: "herdr" }] as const;
    for (const catalog of catalogs) {
      void readModels("m-shared-forget", "gateway", catalog);
      await flush();
      await answer("/models", json(claudeList));
    }
    const one = forgetModel("m-shared-forget", "gateway", "vendor/model-x", "assistant");
    const duplicate = forgetModel("m-shared-forget", "gateway", "vendor/model-x");
    await flush();
    expect(modelList("m-shared-forget", "gateway").list!.models.some((m) => m.id === "vendor/model-x")).toBe(false);
    expect(modelList("m-shared-forget", "gateway", "assistant").list!.models.some((m) => m.id === "vendor/model-x")).toBe(false);
    expect(modelList("m-shared-forget", "gateway", undefined, "herdr").list!.models.some((m) => m.id === "vendor/model-x")).toBe(false);
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
    await answer("/models/custom", json({}));
    expect(await Promise.all([one, duplicate])).toEqual(["", ""]);
  });

  it("keeps stale reads that overlap a successful Forget from restoring either catalog", async () => {
    for (const purpose of [undefined, "assistant"] as const) {
      void readModels("m-forget-stale", "gateway", { purpose });
      await flush();
      await answer("/models", json(claudeList));
    }
    const reloads = [readModels("m-forget-stale", "gateway", { again: true }),
      readModels("m-forget-stale", "gateway", { purpose: "assistant", again: true })];
    await flush();
    const deleted = forgetModel("m-forget-stale", "gateway", "vendor/model-x", "assistant");
    await flush();
    await answer("/models/custom", json({}));
    expect(await deleted).toBe("");
    await answer("/models?purpose=assistant", json(claudeList));
    await answer("/models", json(claudeList));
    await Promise.all(reloads);
    for (const purpose of [undefined, "assistant"] as const) {
      expect(modelList("m-forget-stale", "gateway", purpose).list!.models.some((m) => m.id === "vendor/model-x")).toBe(false);
    }
    // A later fresh answer can contain a model the user typed again after forgetting it.
    void readModels("m-forget-stale", "gateway", { again: true });
    await flush();
    await answer("/models", json(claudeList));
    expect(modelList("m-forget-stale", "gateway").list!.models.some((m) => m.id === "vendor/model-x")).toBe(true);
  });

  it("restores a failed Forget in a purpose first loaded while deletion was pending", async () => {
    void readModels("m-forget-new-purpose", "gateway", { purpose: "assistant" });
    await flush();
    await answer("/models", json(claudeList));
    const deleted = forgetModel("m-forget-new-purpose", "gateway", "vendor/model-x", "assistant");
    void readModels("m-forget-new-purpose", "gateway");
    await flush();
    const fresh = { agent: "claude", models: [{ id: "engine-native" }, { id: "vendor/model-x", custom: true, name: "Updated custom" }] };
    await answer(/\/models$/, json(fresh));
    expect(modelList("m-forget-new-purpose", "gateway").list!.models.map((m) => m.id)).toEqual(["engine-native"]);
    await answer("/models/custom", json({ error: "Forbidden" }, 403));
    expect(await deleted).toContain("Forbidden");
    expect(modelList("m-forget-new-purpose", "gateway").list).toEqual(fresh);
    expect(modelList("m-forget-new-purpose", "gateway", "assistant").list!.models.map((m) => m.id)).toEqual(claudeList.models.map((m) => m.id));
  });

  it("does not suppress a late catalog answer after Forget failed", async () => {
    void readModels("m-forget-late-failure", "gateway", { purpose: "assistant" });
    await flush();
    await answer("/models", json(claudeList));
    const deleted = forgetModel("m-forget-late-failure", "gateway", "vendor/model-x", "assistant");
    const reading = readModels("m-forget-late-failure", "gateway");
    await flush();
    await answer("/models/custom", json({ error: "Forbidden" }, 403));
    expect(await deleted).toContain("Forbidden");
    await answer("/models", json(claudeList));
    await reading;
    expect(modelList("m-forget-late-failure", "gateway").list!.models.some((m) => m.id === "vendor/model-x")).toBe(true);
  });

  it("reads at most three lists at a time, the session's own ahead of the queue", async () => {
    const [a, b, c, d] = ["a", "b", "c", "d"].map((name) => readModels("m-queue", name));
    const own = readModels("m-queue", "own", { first: true });
    await flush();
    expect(waiting.map((w) => w.url.split("/launchers/")[1])).toEqual(["a/models", "b/models", "c/models"]);
    await answer("/launchers/a/", json(claudeList));
    await a;
    expect(waiting.map((w) => w.url.split("/launchers/")[1])).toEqual(["b/models", "c/models", "own/models"]);
    for (const [name, read] of [["b", b], ["c", c], ["own", own], ["d", d]] as const) {
      await answer(`/launchers/${name}/`, json(claudeList));
      await read;
    }
    expect(waiting).toEqual([]);
  });

  it("forgets a typed ID at once, and puts it back with why when the hub says no", async () => {
    void readModels("m-forget", "gateway");
    await flush();
    await answer("/launchers/gateway/models", json(claudeList));
    const done = forgetModel("m-forget", "gateway", "vendor/model-x");
    await flush();
    expect(modelList("m-forget", "gateway").list!.models.some((m) => m.id === "vendor/model-x")).toBe(false);
    expect(calls.at(-1)).toEqual({ method: "DELETE", url: expect.stringContaining("/machines/m-forget/launchers/gateway/models/custom?model=vendor%2Fmodel-x") });
    await answer("/models/custom", json({ error: "只读设备不能改" }, 403));
    expect(await done).toMatch(/无法移除「vendor\/model-x」：.*只读设备不能改/);
    expect(modelList("m-forget", "gateway").list!.models.map((m) => m.id)).toEqual(["default", "opus", "haiku", "vendor/model-x"]);
  });
});

describe("a speed change", () => {
  const tiers = [{ id: "default", name: "Standard" }, { id: "priority", name: "Fast" }];
  it("is sent only where the thread has Fast and only when it changes", () => {
    expect(speedStep(session({ service_tiers: tiers }), "fast")).toEqual({ service_tier: "priority" });
    expect(speedStep(session({ service_tiers: tiers, service_tier: "default" }), "standard")).toBeUndefined();
    expect(speedStep(session({ service_tiers: tiers, service_tier: "priority" }), "standard")).toEqual({ service_tier: "default" });
    expect(speedStep(session({ service_tiers: tiers, service_tier: "priority" }), "fast")).toBeUndefined();
    expect(speedStep(session(), "fast")).toBeUndefined();
    expect(speedStep(session({ service_tiers: tiers }), undefined)).toBeUndefined();
    // the flyout's switch goes whatever the session says (its speed arrives only with the push)
    expect(speedStep(session({ service_tiers: tiers }), "standard", true)).toEqual({ service_tier: "default" });
    expect(speedStep(session(), "standard", true)).toBeUndefined();
  });
});

describe("the running model while its list is not in", () => {
  it("stays in the panel (its flyout works) while the list is read, and when it couldn't be", () => {
    for (const [e, flag] of [[{ loading: true }, "loading"], [{ error: "no CLI" }, "error"]] as const) {
      const { providers, state } = sessionPanel(session(), launchers, lists({ gateway: e }));
      const own = providers.find((p) => p.id === "gateway")!;
      expect(own[flag]).toBeTruthy();
      expect(own.models?.map((m) => m.id)).toEqual(["claude-opus-5-5"]);
      expect(own.models?.[0].efforts.length).toBeGreaterThan(1);
      expect(state.current?.model).toBe("claude-opus-5-5");
    }
    // another provider's list on its way: no rows yet
    expect(sessionPanel(session(), launchers, lists({})).providers.find((p) => p.id === "claude")!.models).toBeNull();
  });
});

describe("synthetic execution provider IDs", () => {
  it("never calls node /launchers/{name}/models or /models/custom endpoints for execution: IDs", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);
    try {
      await readModels("m-exec", "execution:gw:claude", { purpose: "assistant", refresh: true });
      expect(await forgetModel("m-exec", "execution:gw:claude", "custom/model", "assistant")).toBe("");
      expect(modelList("m-exec", "execution:gw:claude", "assistant")).toEqual({});
      expect(fetchSpy).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
