// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("./ConfigurationManager", () => ({ ConfigurationManager: ({ children }: { children: (id: string) => unknown }) => children("assistant") }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: () => null }));
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { initI18n, t } from "../../i18n";
import { toast } from "../../ui/atoms";
import type { ModelBinding, ModelProvider, ModelPurpose } from "../../lib/model-config";
import { modelPurposeID } from "../../lib/model-inheritance-wire";
import { getState, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { ModelConfiguration } from "./ModelConfiguration";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const agents: ModelPurpose = {
  id: "agent.new", category_id: "agent.new", name: "Agents", group: "Agents", kind: "launcher", launch: "engine", revision: 99,
  override: { provider: "launcher.default", model: "default-model", effort: "medium" },
  effective: { provider: "launcher.default", model: "default-model", effort: "medium" },
  fields: ["provider", "model", "effort"],
};
const providers: ModelProvider[] = [
  { id: "launcher.default", name: "Default launcher", kind: "launcher" },
  { id: "launcher.custom", name: "Custom launcher", kind: "launcher" },
  { id: "launcher.messages", name: "Messages provider", kind: "api", api: "messages", model: "api-default" },
  { id: "launcher.codex", name: "Codex", kind: "launcher", source: "zshrc", agent: "codex" },
  { id: "launcher.codex-responses", name: "Codex Responses", kind: "launcher", source: "persona", agent: "codex", api: "responses", has_key: true },
  { id: "launcher.codex-messages", name: "Codex Messages", kind: "launcher", source: "persona", agent: "codex", api: "messages", has_key: true },
  { id: "launcher.codex-managed-unkeyed", name: "Codex Managed Unkeyed", kind: "launcher", source: "persona", agent: "codex" },
  { id: "launcher.agy", name: "Antigravity", kind: "launcher", agent: "agy" },
  { id: "launcher.responses", name: "Responses provider", kind: "api", api: "responses" },
];
const main: ModelPurpose = {
  ...agents, id: "assistant", category_id: "assistant", name: "主对话", launch: "headless", runtimes: ["cli", "agentsdk"],
  provider_ids: providers.map((p) => p.id),
};
// The uses of Agents the hub lets the user set apart; each runs the same editor tests.
const LARK = { id: "lark.agent", name: "Lark /agent" };
const TWIN = { id: "inbox.agent", name: "AI twin runs" };
let use = LARK;
const child = (override: ModelBinding = {}, revision = 7): ModelPurpose => ({
  id: use.id, name: use.name, group: "Agents", kind: "launcher", launch: "headless",
  parent: use.id === LARK.id ? "assistant" : "agent.new", category_id: use.id === LARK.id ? "assistant" : "agent.new",
  override, effective: { ...(use.id === LARK.id ? main.effective : agents.effective), ...override }, revision,
  inherited_from: Object.keys(override).length ? undefined : use.id === LARK.id ? "assistant" : "agent.new",
  fields: ["provider", "model", "effort"], provider_ids: providers.filter((p) => p.id !== "launcher.responses").map((p) => p.id),
});
const triage = (override: ModelBinding = {}, revision = 7): ModelPurpose => ({
  id: "inbox.triage", category_id: "inbox.triage", name: "Information screening", group: "Default models", kind: "api", revision,
  override, effective: { provider: "launcher.messages", model: "api-default", ...override },
  fields: ["provider", "model", "effort"], provider_ids: ["launcher.messages", "launcher.responses"],
});
let current: ModelPurpose;
let readonly: ModelPurpose;
let conflict: boolean;
let listFails: boolean;
let writes: { path: string; method: string; body: Record<string, unknown> }[];
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const hub = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const path = String(input).split("?")[0];
  if (init?.method === "PATCH") {
    const body = JSON.parse(String(init.body)) as Record<string, unknown>;
    writes.push({ path, method: init.method, body });
    if (conflict) return json({ error: "revision conflict" }, 409);
    expect(body.revision).toBe(current.revision);
    const override: ModelBinding = {};
    for (const field of ["provider", "model", "effort"] as const) {
      if (typeof body[field] === "string") override[field] = body[field];
    }
    if (current.id === use.id) current = child(override, current.revision + 1);
    else current = { ...current, override, effective: { ...current.effective, ...override }, revision: current.revision + 1 };
    return json({ purpose: current, providers });
  }
  if (path.endsWith("/model-config")) return json({ purposes: [
    main, agents, current, readonly,
    { ...agents, id: "kb", name: "信息处理", kind: "api", effective: { provider: "launcher.messages" } },
    { ...agents, id: "extension.example", name: "Example extension", kind: "api", effective: { provider: "launcher.responses" } },
  ], providers });
  if (path.endsWith("/purposes/assistant.supervise")) return json({ error: "not found" }, 404); // a hub without the background supervisor's purpose (#5082)
  if (path.endsWith("/purposes/assistant")) return json({ purpose: main, providers });
  if (path.endsWith(`/purposes/${current.id}`)) return json({ purpose: current, providers });
  if (path.endsWith(`/purposes/${readonly.id}`)) return json({ purpose: readonly, providers });
  if (path.endsWith("/launchers/discover")) return json({ models: [
    { id: "api-model", efforts: ["off", "low", "high"] },
  ] });
  if (path.endsWith("/models")) return listFails ? json({ error: "unavailable" }, 404) : json({
    agent: "claude", models: [
      { id: "default-model", name: "Default model", default: true, efforts: ["low", "medium", "high"] },
      { id: "custom-model", name: "Custom model", efforts: ["low", "high"] },
    ],
  });
  throw new Error(`Unexpected request: ${path}`);
};
let host: HTMLDivElement;
let root: Root;
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]')!;
const button = (label: string, scope: ParentNode = document) => [...scope.querySelectorAll("button")].find((b) => b.textContent === label)!;
const row = () => [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(current.name))!;
const effort = () => [...dialog().querySelectorAll("select")]
  .find((node) => node.closest("label")?.querySelector("span")?.textContent === t("settings-modelconfiguration.effort"))!;
function changeEffort(value: string) {
  act(() => {
    effort().value = value;
    effort().dispatchEvent(new Event("change", { bubbles: true }));
  });
}
function type(input: HTMLInputElement, value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function choose(id: string) {
  await act(async () => {
    const select = dialog().querySelector("select")!;
    select.value = id;
    select.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush();
}
async function open() {
  await act(async () => row().click());
  await flush();
}
/** The fine-grained uses are a fold (Advanced overrides) whose rows mount when it opens: render() opens it. */
async function openOverrides() {
  const header = document.querySelector<HTMLButtonElement>('[data-testid="model-config-advanced-overrides"] > button[aria-expanded="false"]');
  if (header) await act(async () => header.click());
}
async function render(overrides = true) {
  function Harness() {
    const [open, onOpen] = useState<string | null>(null);
    return <ModelConfiguration open={open} onOpen={onOpen} onProviders={() => {}} />;
  }
  await act(async () => root.render(<Harness />));
  await flush();
  if (overrides) await openOverrides();
}
beforeEach(async () => {
  await initI18n("zh-Hans");
  reset();
  Object.assign(getState(), { features: [], machines: [], sessions: {}, assistant: undefined });
  writes = [];
  conflict = false;
  listFails = false;
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  reset();
  await initI18n("zh-Hans");
});

describe.each([
  // An older hub sets only Lark /agent apart: the twin stays read-only there.
  { use: LARK, other: { id: TWIN.id, name: "Inbox Agent" } },
  { use: TWIN, other: { id: LARK.id, name: "Slash agent" } },
])("$use.name model configuration", ({ use: under, other }) => {
  beforeEach(() => {
    use = under;
    current = child();
    readonly = { ...child(), ...other, fields: [] };
  });

  it("keeps three everyday roles on the main screen and folds the other execution groups", async () => {
    await render(false);
    const primary = [...host.querySelectorAll<HTMLElement>("[data-primary-purpose]")];
    expect(primary.map((el) => el.dataset.primaryPurpose)).toEqual(["assistant", "agent.new", "kb"]);
    expect(primary.map((el) => el.textContent)).toEqual([
      expect.stringContaining("主对话"),
      expect.stringContaining("编程"),
      expect.stringContaining("轻量后台任务"),
    ]);
    const advanced = host.querySelector<HTMLElement>('[data-testid="model-config-advanced-overrides"]')!;
    expect(advanced.querySelector(":scope > button")!.getAttribute("aria-expanded")).toBe("false");
    await openOverrides();
    expect(advanced.textContent).toContain("后台进程 · claude -p");
    expect(row().textContent).toContain("后台进程 · claude -p");
    expect(row().querySelector(".rounded-full")?.classList.contains("whitespace-normal")).toBe(true);
    expect(row().textContent).toContain(use.id === LARK.id ? t("settings-modelconfiguration.follows_conversation_defaults") : t("settings-modelconfiguration.lark_headless_inheritance"));
    expect(advanced.querySelector(`[data-model-purpose="${use.id}"]`)).not.toBeNull();
    expect(advanced.querySelectorAll("[data-model-purpose]")).toHaveLength(6); // the complete catalog stays reachable here
    expect(host.textContent).toContain("直接 API · Responses");
    expect(host.querySelector("button button")).toBeNull();
  });

  it("opens help on hover and click, dismisses with Escape or outside click, without opening the editor", async () => {
    await render();
    const help = host.querySelector<HTMLButtonElement>(`button[aria-label="${use.name} 的执行形态说明"]`)!;
    const details = () => document.getElementById(help.getAttribute("aria-controls")!);
    await act(async () => help.dispatchEvent(new MouseEvent("mouseover", { bubbles: true })));
    expect(help.getAttribute("aria-expanded")).toBe("true");
    expect(details()?.textContent).toContain("工作目录");
    expect(details()?.textContent).toContain("当前：claude -p（Default launcher）");
    expect(details()?.textContent).toContain("未验证");
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    await act(async () => help.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(details()).toBeNull();
    await act(async () => help.click());
    expect(details()).not.toBeNull();
    await act(async () => help.click());
    expect(details()).toBeNull();
    await act(async () => help.click());
    await act(async () => document.body.dispatchEvent(new Event("pointerdown", { bubbles: true })));
    expect(details()).toBeNull();
  });

  it("updates backend detail when the provider changes while keeping headless form and server compatibility", async () => {
    await render();
    await open();
    expect(dialog().querySelector('[data-execution-preview]')?.textContent).toBe("后台进程 · claude -p");
    expect([...dialog().querySelectorAll("select option")].map((o) => o.getAttribute("value"))).not.toContain("launcher.responses");
    await choose("launcher.codex");
    expect(dialog().querySelector('[data-execution-preview]')?.textContent).toBe("后台进程 · codex app-server");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(row().textContent).toContain("后台进程 · codex app-server");
    expect(row().textContent).toContain("单独设置");
  });

  it.each([
    ["en", "Follow Agents", "Separately configured"],
    ["zh-Hans", "跟随 Agents", "单独设置"],
    ["ja", "Agentsに従う", "個別設定"],
  ])("localizes following and independent states in %s", async (lang, agentsFollow, separate) => {
    await initI18n(lang);
    const follow = use.id === LARK.id ? t("settings-modelconfiguration.follow_conversation_defaults") : agentsFollow;
    await render();
    expect(row().textContent).toContain(use.id === LARK.id ? t("settings-modelconfiguration.follows_conversation_defaults") : t("settings-modelconfiguration.lark_headless_inheritance"));
    expect(row().querySelector("span")?.className).not.toContain("hidden");
    await open();
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.inherited_from", { name: use.id === LARK.id ? main.name : "Agents" }));
    expect(button(follow, dialog())).toBeDefined();
    await act(async () => button(t("common.cancel"), dialog()).click());
    // A model-only override is independent even when its effective value matches Agents.
    current = child({ model: "default-model" });
    await act(async () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-modelconfiguration.refresh")}"]`)!.click());
    await flush();
    expect(row().textContent).toContain(separate);
    await open();
    expect(dialog().textContent).toContain(use.id === LARK.id
      ? t("settings-modelconfiguration.picker_hint_inherit")
      : separate);
  });

  it("edits the child record's launcher, model and effort without redirecting to its category", async () => {
    await render();
    await open();
    const trigger = () => dialog().querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    expect(trigger().textContent).toContain(t("settings-modelconfiguration.follow_inherited_default"));
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.picker_hint_inherit"));
    await choose("launcher.custom");
    expect(trigger().textContent).toContain(t("settings-modelconfiguration.follow_launcher_default"));
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.picker_hint_provider"));
    await act(async () => trigger().click());
    await flush();
    const options = [...dialog().querySelectorAll<HTMLButtonElement>('[role="option"]')];
    expect(options[0].textContent).toContain(t("settings-modelconfiguration.follow_launcher_default"));
    expect(options[0].querySelector("[data-current-default-badge]")).toBeNull();
    const defaultConcrete = options.find((b) => b.textContent?.includes("Default model"))!;
    expect(defaultConcrete.querySelector("[data-current-default-badge]")?.textContent).toBe(t("ui-modelpicker.current_default"));
    const customOption = options.find((b) => b.textContent?.includes("Custom model"))!;
    expect(customOption.querySelector("[data-current-default-badge]")).toBeNull();
    await act(async () => customOption.click());
    changeEffort("high");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes).toEqual([{ path: `/api/v1/model-config/purposes/${use.id}`, method: "PATCH", body: {
      revision: 7, provider: "launcher.custom", model: "custom-model", effort: "high",
    } }]);
    expect(row().textContent).toContain(t("settings-modelconfiguration.separately_configured"));
    expect(agents.revision).toBe(99);
  });

  it("saves a discovered model and effort for an agent-capable Messages provider", async () => {
    await render();
    await open();
    await choose("launcher.messages");
    const models = [...dialog().querySelectorAll("select")].find((node) =>
      node.labels?.[0].textContent?.includes(t("settings-modelconfiguration.api_models")))!;
    expect([...models.options].map((option) => option.value)).toEqual(["", "api-model"]);
    await act(async () => {
      models.value = "api-model";
      models.dispatchEvent(new Event("change", { bubbles: true }));
    });
    changeEffort("low");
    await act(async () => button(t("common.save"), dialog()).click());
    expect(writes).toEqual([{ path: `/api/v1/model-config/purposes/${use.id}`, method: "PATCH",
      body: { revision: 7, provider: "launcher.messages", model: "api-model", effort: "low" } }]);
  });

  it("allows setting effort on a Messages direct-API purpose", async () => {
    current = triage({ provider: "launcher.messages", model: "api-model", effort: "off" });
    await render();
    await open();
    const select = [...dialog().querySelectorAll<HTMLSelectElement>("select")].find((input) => input.closest("label")?.textContent?.includes(t("settings-modelconfiguration.effort")))!;
    expect(select).not.toBeNull();
    expect([...select.options].map((option) => option.value)).toContain("off");
    await act(async () => {
      select.value = "low";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => button(t("common.save"), dialog()).click());
    expect(writes[0]).toEqual({ path: "/api/v1/model-config/purposes/inbox.triage", method: "PATCH",
      body: { revision: 7, provider: "launcher.messages", model: "api-model", effort: "low" } });
  });

  it("restores following by clearing all three fields using the child's revision", async () => {
    current = child({ provider: "launcher.custom", model: "custom-model", effort: "high" }, 12);
    await render();
    await open();
    await act(async () => button(use.id === LARK.id ? t("settings-modelconfiguration.follow_conversation_defaults") : t("settings-modelconfiguration.follow_agents"), dialog()).click());
    await flush();
    expect(writes[0].body).toEqual({ revision: 12, provider: null, model: null, effort: null });
    expect(current.override).toEqual({});
    expect(row().textContent).toContain(use.id === LARK.id ? t("settings-modelconfiguration.follows_conversation_defaults") : t("settings-modelconfiguration.lark_headless_inheritance"));
    await open();
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.inherited_from", { name: use.id === LARK.id ? main.name : "Agents" }));
    expect(dialog().querySelector("select")!.value).toBe("");
    expect(effort().value).toBe("");
  });

  it("cleared back to following, lists Agents' launcher's models, not those of the launcher it is leaving", async () => {
    current = child({ provider: "launcher.custom", model: "custom-model" }, 12);
    await render();
    await open();
    const lists = () => vi.mocked(fetch).mock.calls.map(([input]) => String(input).split("?")[0]).filter((p) => p.endsWith("/models"));
    expect(lists()).toEqual(["/api/v1/model-config/providers/launcher.custom/models"]);
    await choose("");
    expect(lists().at(-1)).toBe(use.id === LARK.id
      ? "/api/v1/model-config/providers/launcher.default/models"
      : "/api/v1/model-config/providers/launcher.default/models");
    // and its Default is Agents' model
    expect(dialog().querySelector<HTMLButtonElement>("button[aria-expanded]")!.textContent).toContain("default-model");
  });

  it("keeps conflicting edits and blocks save/reset until reloading the latest child revision", async () => {
    listFails = true;
    await render();
    await open();
    const model = () => dialog().querySelector<HTMLInputElement>(`input[aria-label="${t("settings-modelconfiguration.specific_model")}"]`)!;
    type(model(), "draft-model");
    changeEffort("high");
    conflict = true;
    await act(async () => button(t("common.save"), dialog()).click());
    expect(model().value).toBe("draft-model");
    expect(effort().value).toBe("high");
    expect(button(t("common.save"), dialog()).disabled).toBe(true);
    expect(button(use.id === LARK.id ? t("settings-modelconfiguration.follow_conversation_defaults") : t("settings-modelconfiguration.follow_agents"), dialog()).disabled).toBe(true);
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.conflict"));
    current = child({ model: "elsewhere" }, 8);
    conflict = false;
    await act(async () => button(t("settings-modelconfiguration.reload_discard"), dialog()).click());
    expect(model().value).toBe("elsewhere");
    type(model(), "new-draft");
    await act(async () => button(t("common.save"), dialog()).click());
    expect(writes.map((w) => w.body.revision)).toEqual([7, 8]);
  });

  it("keeps other children read-only when their fields are empty", async () => {
    await render();
    const sibling = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(other.name))!;
    await act(async () => sibling.click());
    expect(dialog().querySelector("select")).toBeNull();
    expect(dialog().querySelector("input")).toBeNull();
    expect(button(t("common.save"), dialog()).disabled).toBe(true);
    expect([t("settings-modelconfiguration.restore"), t("settings-modelconfiguration.follow_conversation_defaults"), t("settings-modelconfiguration.follow_agents")]
      .some((label) => button(label, dialog())?.disabled === true)).toBe(true);
    expect(writes).toEqual([]);
  });
});

describe("the Main chat editor's agent-kind mismatch", () => {
  beforeEach(() => {
    use = LARK;
    current = child();
    readonly = { ...child(), ...TWIN, fields: [] };
  });

  it("explains a default of another agent kind and clears the note for the current kind", async () => {
    const running = {
      machine_id: "hub", session_id: "main", title: "", cwd: "/", assistant: true, status: "idle", state: "idle",
      agent: "codex", launcher: "codex", model: "gpt-5.5",
    } as Session;
    Object.assign(getState(), {
      features: ["assistant_model_pick"],
      sessions: { hub: [running] },
      assistant: { machine_id: "hub", main: "main", launcher: "launcher.default", conversations: [running] },
    });
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-primary-purpose="assistant"]')!.click());
    await flush();
    const note = () => document.querySelector<HTMLElement>("[data-main-chat-agent-setting]");
    expect(note()).not.toBeNull();
    expect(note()!.textContent).toBe(t("settings-modelconfiguration.main_other_kind", { configured: "Default launcher", actual: "Codex" }));
    await choose("launcher.codex");
    expect(note()).toBeNull();
    await choose("launcher.default");
    expect(note()).not.toBeNull();
  });
});

describe("a provider this use can't pick", () => {
  beforeEach(() => {
    use = LARK;
    readonly = { ...child(), id: TWIN.id, name: "Inbox Agent", fields: [] };
  });
  const picked = () => dialog().querySelector("select")!.selectedOptions[0].textContent;

  it("is named by the provider's name (a launcher's display name, #5029)", async () => {
    current = { ...child({ provider: "launcher.custom" }), provider_ids: ["launcher.default"] };
    await render();
    await open();
    expect(picked()).toBe(t("settings-modelconfiguration.provider_unavailable", { id: "Custom launcher" }));
  });

  it("is named by its ID when the hub has it no more", async () => {
    current = child({ provider: "launcher.gone" });
    await render();
    await open();
    expect(picked()).toBe(t("settings-modelconfiguration.provider_unavailable", { id: "launcher.gone" }));
  });

  it.each([LARK, TWIN])("surfaces incompatible inherited status and blocks save on $name until a compatible launcher is chosen", async (target) => {
    use = target;
    readonly = { ...child(), ...(target === LARK ? TWIN : LARK), fields: [] };
    const statusText = `${target.name}: Antigravity incompatible — pick another launcher.`;
    current = {
      ...child(),
      effective: { provider: "launcher.agy" },
      provider_ids: ["launcher.default", "launcher.codex"],
      fields: ["provider", "model", "effort", "permission_mode"],
      status: statusText,
      provider_incompatible: true,
    };
    await render();
    expect(row().textContent).toContain(statusText);
    expect(row().querySelector(".text-red")?.textContent).toBe(statusText);

    await open();
    const banner = dialog().querySelector<HTMLElement>("[data-incompatible-provider-status]");
    expect(banner?.getAttribute("role")).toBe("alert");
    expect(banner?.textContent).toBe(statusText);
    expect(dialog().querySelector(".break-all")).toBeNull();
    expect(button(t("common.save"), dialog()).disabled).toBe(true);
    expect(dialog().querySelector("[data-permission-mode-select]")).toBeNull();
    expect(effort()).toBeUndefined();
    const modelFetches = () => vi.mocked(fetch).mock.calls.map(([input]) => String(input).split("?")[0]).filter((p) => p.endsWith("/models"));
    expect(modelFetches()).toEqual([]);

    await choose("launcher.default");
    expect(dialog().querySelector("[data-incompatible-provider-status]")).toBeNull();
    expect(button(t("common.save"), dialog()).disabled).toBe(false);
    expect(dialog().querySelector("[data-permission-mode-select]")).toBeNull();
  });

  it("blocks save for an explicit incompatible override on Lark /agent until switched or cleared", async () => {
    use = LARK;
    readonly = { ...child(), id: TWIN.id, name: "Inbox Agent", fields: [] };
    const statusText = "Custom launcher can't run Lark /agent.";
    current = {
      ...child({ provider: "launcher.custom" }),
      provider_ids: ["launcher.default"],
      status: statusText,
      provider_incompatible: true,
    };
    await render();
    await open();
    expect(dialog().querySelector("select")!.selectedOptions[0].disabled).toBe(true);
    expect(dialog().querySelector("[data-incompatible-provider-status]")?.textContent).toBe(statusText);
    expect(button(t("common.save"), dialog()).disabled).toBe(true);

    // Switching back to the compatible parent clears the preview warning and enables Save.
    current = { ...current, status: undefined, provider_incompatible: false };
    await choose("");
    expect(dialog().querySelector("[data-incompatible-provider-status]")).toBeNull();
    expect(button(t("common.save"), dialog()).disabled).toBe(false);
  });

  it("does not misclassify an offline or outdated compatible runtime on Lark /agent as incompatible", async () => {
    use = LARK;
    readonly = { ...child(), id: TWIN.id, name: "Inbox Agent", fields: [] };
    for (const statusText of ["Machine offline", "Persona on that computer needs an update"]) {
      current = {
        ...child(),
        effective: { provider: "launcher.grok" },
        provider_ids: ["launcher.default", "launcher.codex"],
        status: statusText,
      };
      await render();
      expect(row().textContent).toContain(statusText);
      expect(row().querySelector(".text-red")).toBeNull();
      await open();
      expect(dialog().querySelector("[data-incompatible-provider-status]")).toBeNull();
      expect(button(t("common.save"), dialog()).disabled).toBe(false);
      await act(async () => button(t("common.cancel"), dialog()).click());
    }
  });

  it("allows clearing an override back to Follow Agents with an alert when Agents uses an incompatible provider", async () => {
    use = TWIN;
    readonly = { ...child(), ...LARK, fields: [] };
    const prevAgents = agents.effective;
    agents.effective = { provider: "launcher.agy" };
    try {
      current = {
        ...child({ provider: "launcher.default", model: "default-model" }, 12),
        provider_ids: ["launcher.default", "launcher.codex"],
      };
      await render();
      await open();
      expect(dialog().querySelector("[data-incompatible-provider-status]")).toBeNull();

      await choose("");
      const banner = dialog().querySelector<HTMLElement>("[data-incompatible-provider-status]");
      expect(banner?.getAttribute("role")).toBe("alert");
      expect(banner?.textContent).toBe(t("settings-modelconfiguration.inherited_provider_incompatible", { provider: "Antigravity" }));
      expect(effort()).toBeUndefined();
      expect(button(t("common.save"), dialog()).disabled).toBe(false);

      await act(async () => button(t("common.save"), dialog()).click());
      await flush();
      expect(writes).toEqual([{
        path: `/api/v1/model-config/purposes/${TWIN.id}`,
        method: "PATCH",
        body: { revision: 12, provider: null, model: null, effort: null },
      }]);
    } finally {
      agents.effective = prevAgents;
    }
  });
});

describe("API-kind purpose CLI backend badges (#12027)", () => {
  beforeEach(() => {
    use = LARK;
    readonly = { ...child(), id: TWIN.id, name: "Inbox Agent", fields: [] };
    current = {
      ...triage(),
      provider_ids: ["launcher.messages", "launcher.default", "launcher.codex", "launcher.codex-responses", "launcher.codex-messages", "launcher.codex-managed-unkeyed", "launcher.agy"],
    };
  });

  it("previews and renders codex exec, agy -p, and claude -p for launcher-backed API purposes", async () => {
    await render();
    await open();
    await choose("launcher.default");
    expect(dialog().querySelector("[data-execution-preview]")?.textContent).toBe("直接 API · claude -p");
    await choose("launcher.codex");
    expect(dialog().querySelector("[data-execution-preview]")?.textContent).toBe("直接 API · codex exec");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(row().textContent).toContain("直接 API · codex exec");

    await open();
    await choose("launcher.agy");
    expect(dialog().querySelector("[data-execution-preview]")?.textContent).toBe("直接 API · agy -p");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(row().textContent).toContain("直接 API · agy -p");
  });

  it("offers minimal and ultra efforts only for Codex launchers on API-kind purposes", async () => {
    listFails = true;
    await render();
    await open();
    const effortValues = () => [...effort().options].map((o) => o.value);

    await choose("launcher.codex");
    expect(effortValues()).toContain("minimal");
    expect(effortValues()).toContain("ultra");
    expect([...effort().options].filter((option) => ["minimal", "ultra"].includes(option.value)).map((option) => option.textContent)).toEqual(["Minimal", "Ultra"]);

    await choose("launcher.codex-responses");
    expect(effortValues()).toContain("minimal");
    expect(effortValues()).toContain("ultra");

    await choose("launcher.codex-messages");
    expect(effortValues()).not.toContain("minimal");
    expect(effortValues()).not.toContain("ultra");

    await choose("launcher.codex-managed-unkeyed");
    expect(dialog().querySelector("[data-execution-preview]")?.textContent).toBe("直接 API · Messages");
    expect(effortValues()).not.toContain("minimal");
    expect(effortValues()).not.toContain("ultra");

    await choose("launcher.default");
    expect(effortValues()).not.toContain("minimal");
    expect(effortValues()).not.toContain("ultra");

    await choose("launcher.agy");
    expect(effortValues()).not.toContain("minimal");
    expect(effortValues()).not.toContain("ultra");
  });
});

describe("Server-resolved defaults, origins, warnings, and jump links (#18754)", () => {
  it("renders resolved model/effort/origin, local config warning, resolved effort inherit label, and jump buttons", async () => {
    await initI18n("en");
    reset();
    writes = [];
    conflict = false;
    listFails = false;
    use = LARK;
    readonly = { ...child(), id: TWIN.id, name: "Inbox Agent", fields: [] };
    current = {
      ...child({ provider: "launcher.codex" }),
      override: { provider: "launcher.codex" },
      effective: { provider: "launcher.codex" },
      effective_resolved: {
        provider: "launcher.codex",
        provider_name: "Codex",
        model: "gpt-6.2-sol",
        model_name: "GPT-6.2 Sol",
        effort: "high",
        origin_kind: "local_cli",
        origin_label: "Codex local config (~/.codex/config.toml)",
        origin_file: "~/.codex/config.toml",
        jump_target: "agent:codex",
        warning: `Saved model "GPT-6.2 Sol" in config.toml is invalid`,
        warning_target: "agent:codex",
        ignored_model: "GPT-6.2 Sol",
        suggested_model: "gpt-6.2-sol",
        model_efforts: ["low", "medium", "high"],
      },
    };
    const jumped: string[] = [];
    vi.stubGlobal("fetch", hub);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    try {
      await act(async () => {
        root.render(<ModelConfiguration open={LARK.id} onOpen={() => {}} onProviders={() => {}} onJump={(target) => jumped.push(target)} />);
      });
      await flush();

      const resolvedModel = dialog().querySelector('[data-testid="effective-resolved-model"]')?.textContent ?? "";
      expect(resolvedModel).toContain("GPT-6.2 Sol (gpt-6.2-sol)");
      expect(dialog().querySelector('[data-testid="effective-resolved-effort"]')?.textContent).toBe("High");
      expect(dialog().querySelector('[data-testid="effective-resolved-origin"]')?.textContent).toContain("~/.codex/config.toml");
      expect(dialog().querySelector('[data-testid="purpose-local-warning"]')?.textContent).toContain(`Saved model "GPT-6.2 Sol"`);
      const effortOptions = [...dialog().querySelectorAll("select")].map((s) => s.options[0]?.textContent ?? "");
      expect(effortOptions.some((text) => text.includes("High"))).toBe(true);

      await act(async () => dialog().querySelector<HTMLButtonElement>('[data-testid="purpose-origin-jump"]')!.click());
      expect(jumped).toEqual(["agent:codex"]);
    } finally {
      await act(async () => root.unmount());
      host.remove();
      vi.unstubAllGlobals();
    }
  });

  it("shows 5-slot effective overview, collapsed advanced section, and resets pinned child overrides while keeping runtime", async () => {
    await initI18n("en");
    current = {
      ...child({ model: "custom-model" }),
      runtimes: ["cli", "agentsdk"],
      override: { model: "custom-model", runtime: "agentsdk" },
      effective: { provider: "launcher.default", model: "custom-model", runtime: "agentsdk" },
    };
    const allPurposes = () => [
      main,
      agents,
      current,
      readonly,
      { ...agents, id: "kb", name: "Background", kind: "api", effective: { provider: "launcher.messages", model: "api-default" } },
      { ...agents, id: "extension.example", name: "Example extension", kind: "api", effective: { provider: "launcher.responses" } },
    ];
    const patches: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (init?.method === "PATCH") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        patches.push(body);
        current = {
          ...child({}),
          override: { runtime: "agentsdk" },
          effective: { provider: "launcher.default", model: "default-model", effort: "medium", runtime: "agentsdk" },
          revision: current.revision + 1,
        };
        return json({ purpose: current, providers });
      }
      if (path.endsWith("/model-config")) return json({ purposes: allPurposes(), providers });
      if (path.endsWith("/purposes/assistant.supervise")) return json({ error: "not found" }, 404);
      return json({ error: "unexpected" }, 404);
    }));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    try {
      await act(async () => {
        root.render(<ModelConfiguration open={null} onOpen={() => {}} onProviders={() => {}} />);
      });
      await flush();

      const overview = host.querySelector('[data-testid="model-effective-overview"]');
      const profilesGroup = host.querySelector('[data-testid="model-profiles-section"], [data-settings-group="model-profiles"]');
      expect(overview).not.toBeNull();
      expect(overview?.querySelector('[data-testid="overview-slot-main_chat"]')).not.toBeNull();
      expect(overview?.querySelector('[data-testid="overview-slot-scheduled"]')).toBeNull();
      expect(overview?.querySelector('[data-testid="overview-slot-assistant_default"]')).toBeNull();
      expect(overview?.querySelector('[data-testid="overview-slot-coding"]')).not.toBeNull();
      expect(overview?.querySelector('[data-testid="overview-slot-background"]')).not.toBeNull();
      expect(overview?.querySelector('[data-testid="overview-slot-presets"]')).toBeNull();
      if (profilesGroup && overview) {
        expect(Boolean(overview.compareDocumentPosition(profilesGroup) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
      }

      const advanced = host.querySelector<HTMLElement>('[data-testid="model-config-advanced"]');
      expect(advanced).not.toBeNull();
      const advancedHeader = advanced!.querySelector<HTMLButtonElement>(":scope > button[aria-expanded]")!;
      expect(advancedHeader.getAttribute("aria-expanded")).toBe("false");
      await act(async () => advancedHeader.click());
      expect(advanced?.textContent).toContain(t("settings-modelconfiguration.manage_providers"));
      await openOverrides();

      const childRow = host.querySelector(`[data-model-purpose="${current.id}"]`)!;
      expect(childRow.querySelector('[data-testid="purpose-pinned-badge"]')?.textContent).toBe(t("settings-modelconfiguration.pinned_badge"));
      expect(childRow.querySelector<HTMLButtonElement>(`[data-testid="purpose-reset-pinned-${current.id}"]`)?.textContent).toContain(t(use.id === LARK.id ? "settings-modelconfiguration.overview_assistant_default" : "settings-modelconfiguration.overview_coding"));

      await act(async () => childRow.querySelector<HTMLButtonElement>(`[data-testid="purpose-reset-pinned-${current.id}"]`)!.click());
      await flush();

      expect(patches).toHaveLength(1);
      expect(patches[0]).toMatchObject({ provider: null, model: null, effort: null });
      expect(patches[0].runtime).toBe("agentsdk");
      expect(host.querySelector(`[data-model-purpose="${current.id}"] [data-testid="purpose-pinned-badge"]`)).toBeNull();
    } finally {
      await act(async () => root.unmount());
      host.remove();
      vi.unstubAllGlobals();
    }
  });

  it("blocks Save when an Orchestrator role is invalid even with loaded agy catalog (#18756)", async () => {
    await initI18n("en");
    use = LARK;
    readonly = { ...child(), id: TWIN.id, name: "Inbox Agent", fields: [] };
    current = child({
      provider: "launcher.agy",
      model: "gemini-pro-orchestrator-neon",
      orchestrator: { planner: "gemini-pro-orchestrator-neon" },
    });
    current.effective_resolved = { ...current.effective, orchestrator: { planner: "gemini-4-neon-high" } };
    const refusal = "Use the planning model configured on this computer.";
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (init?.method === "PATCH") return json({ error: refusal, code: "orchestrator_override_unsupported" }, 400);
      if (path.endsWith("/purposes/agent.new")) {
        return json({ purpose: agents, providers });
      }
      if (path.endsWith("/models")) {
        return json({
          agent: "agy",
          models: [
            {
              id: "gemini-pro-orchestrator-neon",
              name: "Orchestrator (Neon)",
              orchestrator: { default_planner: "gemini-4-neon-high", default_executor: "claude-4" },
            },
            { id: "gemini-4-neon-high", name: "Gemini 4 Neon (High)" },
            { id: "claude-4", name: "Claude 4" },
          ],
        });
      }
      return hub(input, init);
    }));
    await render();
    await open();
    await flush();

    const plannerSelect = dialog().querySelector<HTMLSelectElement>('[data-testid="orchestrator-planner-model"]')!;
    expect(plannerSelect).not.toBeNull();
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.orchestrator_configured"));
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.orchestrator_chat_hint"));
    expect(button(t("common.save"), dialog()).disabled).toBe(true);

    await act(async () => {
      plannerSelect.value = "gemini-4-neon";
      plannerSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    expect(button(t("common.save"), dialog()).disabled).toBe(false);
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(dialog().textContent).toContain(refusal);
    expect(plannerSelect.value).toBe("gemini-4-neon");
    expect(button(t("common.save"), dialog()).disabled).toBe(false);
  });

  it("shows compact Main chat shortcut under Persona chat default and supports signed-receipt undo on reset", async () => {
    await initI18n("en");
    let mainChat: ModelPurpose = {
      id: "assistant.main",
      name: "Main chat",
      group: "Default",
      kind: "launcher",
      parent: "assistant",
      category_id: "assistant",
      override: { provider: "launcher.claude", model: "claude-opus" },
      effective: { provider: "launcher.claude", model: "claude-opus" },
      revision: 1,
      fields: ["provider", "model", "effort"],
      provider_ids: ["launcher.default", "launcher.claude"],
      inheritance: {
        kind: "child",
        root_id: "assistant",
        parent_id: modelPurposeID("assistant"),
        model_state: "overridden",
        overridden_fields: ["provider", "model"],
        reset: {
          target_kind: "purpose",
          target_id: modelPurposeID("assistant"),
          effective_resolved: { provider: "launcher.default", provider_name: "Default launcher", model: "default-model" },
          compatible: true,
        },
      },
    };
    const assistantDefault: ModelPurpose = {
      id: "assistant",
      name: "Conversation defaults",
      group: "Default",
      kind: "launcher",
      category_id: "assistant",
      override: { provider: "launcher.default" },
      effective: { provider: "launcher.default", model: "default-model" },
      revision: 2,
      fields: ["provider", "model", "effort"],
      provider_ids: ["launcher.default", "launcher.claude"],
      inheritance: {
        kind: "root",
        root_id: "assistant",
        model_state: "overridden",
        overridden_fields: ["provider"],
      },
    };
    const commands: { path: string; body: Record<string, unknown> }[] = [];
    let overridesRevision = "rev-1";
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path.endsWith("/overrides/reset") && init?.method === "POST") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        commands.push({ path, body });
        overridesRevision = "rev-2";
        mainChat = {
          ...mainChat,
          override: {},
          effective: { ...assistantDefault.effective },
          revision: 2,
          inheritance: {
            kind: "child",
            root_id: "assistant",
            parent_id: modelPurposeID("assistant"),
            model_state: "inherited",
            overridden_fields: [],
          },
        };
        return json({
          revision: overridesRevision,
          planned: [{ id: "assistant.main", target_id: "assistant", effective_resolved: { provider: "launcher.default", model: "default-model" } }],
          applied: [{ id: "assistant.main", after_revision: 2 }],
          skipped: [],
          unchanged: [],
          counts: { total: 0, by_root: { assistant: 0, "agent.new": 0, kb: 0 }, plugins: 0 },
          undo_receipt: "signed-receipt-1",
        });
      }
      if (path.endsWith("/overrides/restore") && init?.method === "POST") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        commands.push({ path, body });
        overridesRevision = "rev-3";
        mainChat = {
          ...mainChat,
          override: { provider: "launcher.claude", model: "claude-opus" },
          effective: { provider: "launcher.claude", model: "claude-opus" },
          revision: 3,
          inheritance: {
            kind: "child",
            root_id: "assistant",
            parent_id: modelPurposeID("assistant"),
            model_state: "overridden",
            overridden_fields: ["provider", "model"],
            reset: {
              target_kind: "purpose",
              target_id: modelPurposeID("assistant"),
              effective_resolved: { provider: "launcher.default", provider_name: "Default launcher", model: "default-model" },
              compatible: true,
            },
          },
        };
        return json({
          revision: overridesRevision,
          restored: [{ id: "assistant.main", after_revision: 3 }],
          counts: { total: 1, by_root: { assistant: 1, "agent.new": 0, kb: 0 }, plugins: 0 },
        });
      }
      if (path.endsWith("/model-config")) {
        const count = mainChat.inheritance?.overridden_fields.length ? 1 : 0;
        return json({
          layout_version: 1,
          overrides_revision: overridesRevision,
          override_writes: true,
          counts: { total: count, by_root: { assistant: count, "agent.new": 0, kb: 0 }, plugins: 0 },
          purposes: [
            assistantDefault,
            mainChat,
            { ...agents, inheritance: { kind: "root", root_id: "agent.new", model_state: "overridden", overridden_fields: ["provider"] } },
          ],
          providers,
        });
      }
      return json({ error: "unexpected" }, 404);
    }));
    vi.mocked(toast).mockClear();
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(<ModelConfiguration open={null} onOpen={() => {}} onProviders={() => {}} />));
      await flush();

      const overview = host.querySelector('[data-testid="model-effective-overview"]');
      expect(overview?.querySelector('[data-testid="overview-slot-assistant"]')).not.toBeNull();
      expect(overview?.querySelector('[data-testid="overview-main-chat-shortcut"]')).not.toBeNull();
      expect(overview?.querySelector('[data-testid="overview-slot-assistant"]')?.textContent).toContain(t("settings-modelconfiguration.root_assistant_name"));

      const resetBtn = overview?.querySelector<HTMLButtonElement>('[data-testid="reset-pinned-assistant.main"]')!;
      expect(resetBtn).not.toBeNull();
      expect(resetBtn.textContent).toContain(t("settings-modelconfiguration.root_assistant_name"));

      await act(async () => resetBtn.click());
      await flush();
      expect(commands).toEqual([{
        path: "/api/v1/model-config/overrides/reset",
        body: { scope: { kind: "purpose", id: "assistant.main" }, expected_revision: "rev-1", dry_run: false },
      }]);

      const undoAction = vi.mocked(toast).mock.calls[0]?.[2];
      expect(undoAction?.label).toBe(t("settings-modelconfiguration.undo"));
      await act(async () => undoAction!.run());
      await flush();
      expect(commands).toHaveLength(2);
      expect(commands[1]).toEqual({
        path: "/api/v1/model-config/overrides/restore",
        body: { undo_receipt: "signed-receipt-1" },
      });
    } finally {
      await act(async () => root.unmount());
      host.remove();
      vi.unstubAllGlobals();
    }
  });
});
