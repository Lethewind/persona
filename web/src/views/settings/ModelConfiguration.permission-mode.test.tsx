// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("./ConfigurationManager", () => ({ ConfigurationManager: ({ children }: { children: (id: string) => unknown }) => children("assistant") }));
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { setToken } from "../../lib/api";
import { initI18n, t } from "../../i18n";
import { toast } from "../../ui/atoms";
import { agentApprovalModeTitle } from "../../lib/agent-permission-copy";
import { bypassWarning, modeTitle } from "../../lib/session-actions";
import { agyModels, claudeModels, codexModels, neon } from "../../lib/launcher-model-binding.fixture";
import type { ModelBinding, ModelProvider, ModelPurpose } from "../../lib/model-config";
import type { ModelRoles } from "../../lib/model-profiles";
import { modelPurposeID } from "../../lib/model-inheritance-wire";
import { getState, reset } from "../../lib/store";
import { ModelConfiguration } from "./ModelConfiguration";
import { SafetyApprovalsSettings } from "./SafetyApprovalsSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const PROVIDERS: ModelProvider[] = [
  { id: "launcher.claude", name: "Claude Code", kind: "launcher", agent: "claude" },
  { id: "launcher.codex", name: "Codex", kind: "launcher", agent: "codex" },
  { id: "launcher.traex", name: "TRAE CLI", kind: "launcher", agent: "traex" },
  { id: "launcher.agy", name: "Antigravity", kind: "launcher", agent: "agy" },
  { id: "launcher.omp", name: "omp", kind: "launcher", agent: "omp" },
  { id: "launcher.grok", name: "Grok", kind: "launcher", agent: "paseo", permission_modes: ["default", "bypassPermissions"] },
  { id: "launcher.claude-narrowed", name: "Claude narrowed", kind: "launcher", agent: "claude", permission_modes: ["default", "plan"] },
  { id: "launcher.single", name: "Single mode", kind: "launcher", agent: "custom", permission_modes: ["default"] },
  { id: "launcher.messages", name: "Direct API", kind: "api", api: "messages", model: "api-model", has_key: true },
];

let agents: ModelPurpose;
let lark: ModelPurpose;
let inbox: ModelPurpose;
let triage: ModelPurpose;
let extraPurposes: ModelPurpose[] = [];
let twinEnabled: boolean;
let roles: ModelRoles;
let writes: { path: string; body: Record<string, unknown> }[] = [];
let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };

function makeAgents(binding: ModelBinding = { provider: "launcher.claude", permission_mode: "acceptEdits" }): ModelPurpose {
  return {
    id: "agent.new", name: "Agents", group: "Agents", kind: "launcher", launch: "engine", category_id: "agent.new",
    override: binding, effective: { provider: "launcher.claude", ...binding }, revision: 3,
    fields: ["provider", "model", "effort", "permission_mode"],
    provider_ids: ["launcher.claude", "launcher.codex", "launcher.traex", "launcher.agy", "launcher.omp", "launcher.grok"],
  };
}

function makeLark(override: ModelBinding = {}, revision = 5): ModelPurpose {
  const effective = override.provider && override.provider !== agents.effective.provider
    ? override
    : { ...agents.effective, ...override };
  return {
    id: "lark.agent", name: "Lark /agent", group: "Agents", kind: "launcher", launch: "headless",
    parent: "agent.new", category_id: "agent.new",
    override, effective, revision, inherited_from: override.provider ? "" : "Agents",
    fields: ["provider", "model", "effort", "permission_mode"],
    provider_ids: ["launcher.claude", "launcher.codex", "launcher.agy", "launcher.omp", "launcher.grok"],
  };
}

function makeInbox(override: ModelBinding = {}, revision = 4): ModelPurpose {
  return { ...makeLark(override, revision), id: "inbox.agent", name: "AI twin runs" };
}

function makeTriage(): ModelPurpose {
  return {
    id: "inbox.triage", name: "Sorting", group: "Sorting", kind: "api", category_id: "inbox.triage",
    override: { provider: "launcher.messages", model: "api-model" },
    effective: { provider: "launcher.messages", model: "api-model" },
    revision: 2, fields: ["provider", "model", "effort"], provider_ids: ["launcher.messages"],
  };
}

async function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const path = String(input).split("?")[0];
  if (path === "/api/v1/settings/inbox-twin") return json({ enabled: twinEnabled, writable: true });
  if (path === "/api/v1/model-roles") return json(roles);
  if (path === "/api/v1/model-roles/dev" && init?.method === "PUT") {
    const { revision, ...role } = JSON.parse(String(init.body));
    writes.push({ path, body: { revision, ...role } });
    roles = { ...roles, revision: roles.revision + 1, roles: { ...roles.roles, dev: role } };
    return json(roles);
  }
  if (path === "/api/v1/model-profiles") return json({ error: "not found" }, 404);
  if (path === "/api/v1/execution/catalog") return json({ runtimes: [], channels: [], machines: [] });
  if (path === "/api/v1/model-config") return json({ purposes: [agents, lark, inbox, triage, ...extraPurposes], providers: PROVIDERS });
  if (path.endsWith("/models")) {
    const providerId = decodeURIComponent(path.split("/").slice(-2)[0] ?? "");
    const provider = PROVIDERS.find((p) => p.id === providerId);
    if (provider?.agent === "traex") return json({ agent: "traex", models: [{ id: "example-fast", name: "Example Fast", efforts: ["medium", "xhigh"] }] });
    const catalog = [agyModels, claudeModels, codexModels].find((list) => list.agent === provider?.agent);
    return json(catalog ?? { agent: provider?.agent ?? "claude", models: [{ id: "default", name: "Default", default: true }] });
  }
  const purpose = [agents, lark, inbox, triage, ...extraPurposes].find((p) => path === `/api/v1/model-config/purposes/${p.id}`);
  if (purpose && init?.method === "PATCH") {
    const body = JSON.parse(String(init.body)) as Record<string, unknown>;
    if (body.revision !== purpose.revision) return json({ error: "revision conflict" }, 409);
    writes.push({ path, body });
    const next: ModelBinding = { ...purpose.override };
    if ("provider" in body && String(body.provider ?? "") !== (purpose.override.provider ?? "")) {
      // Match the real hub's patchModel: a provider change clears model, effort, and permission before applying fields.
      delete next.model;
      delete next.effort;
      delete next.permission_mode;
    }
    for (const k of ["provider", "model", "effort", "permission_mode"] as const) {
      if (k in body) {
        if (body[k] == null) delete next[k];
        else next[k] = String(body[k]);
      }
    }
    if (purpose.id === "lark.agent") lark = makeLark(next, purpose.revision + 1);
    else if (purpose.id === "inbox.agent") inbox = makeInbox(next, purpose.revision + 1);
    else if (purpose.id === "agent.new") agents = makeAgents(next);
    else {
      const at = extraPurposes.findIndex((p) => p.id === purpose.id);
      if (at >= 0) extraPurposes[at] = {
        ...purpose,
        override: next,
        effective: { ...purpose.effective, ...next },
        revision: purpose.revision + 1,
      };
    }
    return json({ purpose: [agents, lark, inbox, triage, ...extraPurposes].find((p) => p.id === purpose.id), providers: PROVIDERS });
  }
  if (purpose) return json({ purpose, providers: PROVIDERS });
  if (path.startsWith("/api/v1/model-config/purposes/")) return json({ error: "not found" }, 404);
  return json({ error: `unexpected ${path}` }, 500);
}

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]')!;
const button = (label: string, scope: ParentNode = document) => [...scope.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label)!;
const permSelect = () => dialog().querySelector<HTMLSelectElement>("[data-permission-mode-select]");
const providerSelect = () => dialog().querySelector<HTMLSelectElement>("select")!;
const modelPicker = () => dialog().querySelector<HTMLButtonElement>("button[aria-expanded]")!;
const effortSelect = () => [...dialog().querySelectorAll("select")]
  .find((el) => el.closest("label")?.querySelector("span")?.textContent === t("settings-modelconfiguration.effort"))!;

/** The fine-grained uses are a fold (Advanced overrides) whose rows mount when it opens: render() opens it. */
async function openOverrides() {
  const header = document.querySelector<HTMLButtonElement>('[data-testid="model-config-advanced-overrides"] > button[aria-expanded="false"]');
  if (header) await act(async () => header.click());
}
async function render(initialOpen: string | null = null, overrides = true) {
  function Harness() {
    const [open, onOpen] = useState<string | null>(initialOpen);
    return <ModelConfiguration open={open} onOpen={onOpen} onProviders={() => {}} />;
  }
  await act(async () => root.render(<Harness />));
  await flush();
  if (overrides) await openOverrides();
}

async function openPurpose(id: string) {
  await act(async () => {
    const primary = host.querySelector<HTMLButtonElement>(`[data-primary-purpose="${id}"]`);
    const advanced = host.querySelector<HTMLButtonElement>(`[data-model-purpose="${id}"] button`);
    (primary ?? advanced)!.click();
  });
  await flush();
}

async function renderSafety() {
  await act(async () => root.render(<SafetyApprovalsSettings manager="assistant" />));
  await flush();
}

async function openSafety(id: string) {
  if (!host.querySelector('[data-testid="safety-approvals"]')) await renderSafety();
  const selector = id === "agent.new"
    ? '[data-settings-group="coding-agent-permission"] button'
    : `[data-safety-purpose="${id}"] button`;
  await vi.waitFor(() => expect(host.querySelector<HTMLButtonElement>(selector)).not.toBeNull());
  await act(async () => host.querySelector<HTMLButtonElement>(selector)!.click());
  await flush();
}

async function selectValue(el: HTMLSelectElement, value: string) {
  await act(async () => {
    el.value = value;
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush();
}

async function pickModel(name: string) {
  await vi.waitFor(() => expect(modelPicker()).not.toBeNull());
  await act(async () => modelPicker().click());
  const row = [...dialog().querySelectorAll<HTMLButtonElement>('[role="option"]')].find((el) => el.textContent?.startsWith(name))!;
  await act(async () => row.click());
}

beforeEach(async () => {
  await initI18n("en");
  reset();
  setToken("synthetic-A");
  Object.assign(getState(), { features: [], machines: [], sessions: {}, assistant: undefined });
  agents = makeAgents();
  lark = makeLark();
  inbox = makeInbox();
  triage = makeTriage();
  extraPurposes = [];
  twinEnabled = true;
  roles = { revision: 0, roles: {} };
  writes = [];
  vi.mocked(toast).mockClear();
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

it.each([false, true])("shows the switch link in the AI twin model and permission editors when enabled=%s", async (enabled) => {
  twinEnabled = enabled;
  await render("inbox.agent");
  await act(async () => vi.dynamicImportSettled());
  await flush();
  const link = () => dialog().querySelector<HTMLAnchorElement>('a[href$="#inbox-twin"]');
  const check = () => {
    if (enabled) expect(link()).toBeNull();
    else expect(link()?.getAttribute("href")).toContain("?tab=persona&manager=assistant#inbox-twin");
  };
  check();
  expect(providerSelect().disabled).toBe(false);
  await act(async () => button("Cancel", dialog()).click());
  await openSafety("inbox.agent");
  check();
  expect(permSelect()?.disabled).toBe(false);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setToken("");
  reset();
  await initI18n("zh-Hans");
});

describe("Safety & approvals permission mode", () => {
  it("explains native modes and saves the coding-agent permission on the Permissions page", async () => {
    await renderSafety();
    const group = host.querySelector<HTMLElement>('[data-settings-group="coding-agent-permission"]')!;
    expect(group.textContent).toContain(t("settings-agent-permissions.mode_full_detail"));
    expect(group.textContent).toContain(t("settings-agent-permissions.persona_task_limit"));
    expect(group.querySelector("code")).toBeNull();

    const radio = group.querySelector<HTMLInputElement>('input[value="default"]')!;
    await act(async () => radio.click());
    expect(radio.checked).toBe(true);
    expect(writes).toEqual([]);
    await act(async () => button(t("common.save"), group).click());
    await flush();
    expect(writes).toEqual([{ path: "/api/v1/model-config/purposes/agent.new", body: { revision: 3, permission_mode: "default" } }]);
  });

  it("edits the existing role's primary mode and preserves its fallback mode", async () => {
    Object.assign(getState(), {
      features: ["model_roles"],
      assistant: { manager: "assistant", collaboration_roles: true },
    });
    const primary = { launcher: "claude", model: "primary", permission_mode: "auto" };
    const fallback = { launcher: "claude", model: "fallback", permission_mode: "acceptEdits" };
    roles = { revision: 4, effective_default_role: "dev", roles: {
      dev: { ...primary, display_name: "Development", candidates: [primary, fallback] },
    } };
    await renderSafety();
    const row = host.querySelector<HTMLButtonElement>('[data-settings-group="coding-agent-role-permissions"] button')!;
    expect(row.textContent).toContain(agentApprovalModeTitle("auto"));
    await act(async () => row.click());
    await selectValue(dialog().querySelector("select")!, "default");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes).toEqual([{
      path: "/api/v1/model-roles/dev",
      body: { ...primary, revision: 4, display_name: "Development", permission_mode: "default",
        candidates: [{ ...primary, permission_mode: "default" }, fallback] },
    }]);
  });

  it("shows roles following the Agent default and lets a stricter exception follow it again", async () => {
    Object.assign(getState(), {
      features: ["model_roles"],
      assistant: { manager: "assistant", collaboration_roles: true },
    });
    const strict = { launcher: "claude", model: "strict", permission_mode: "default" };
    roles = { revision: 4, effective_default_role: "dev", roles: {
      dev: { ...strict, display_name: "Development", candidates: [strict] },
      docs: { launcher: "claude", model: "docs", display_name: "Docs" },
    } };
    await renderSafety();
    const group = host.querySelector<HTMLElement>('[data-settings-group="coding-agent-role-permissions"]')!;
    const dev = group.querySelector<HTMLElement>('[data-role-permission="dev"]')!;
    const docs = group.querySelector<HTMLElement>('[data-role-permission="docs"]')!;
    expect(docs.textContent).toContain(t("settings-agent-permissions.role_follow", { mode: agentApprovalModeTitle("acceptEdits") }));
    expect(docs.querySelector("[data-role-permission-exception]")).toBeNull();
    expect(dev.querySelector("[data-role-permission-exception]")?.textContent).toBe(t("settings-agent-permissions.role_exception"));
    expect(dev.querySelector("[data-role-permission-stricter]")?.textContent).toContain(t("settings-agent-permissions.role_stricter"));
    await act(async () => button(t("settings-agent-permissions.role_reset"), dev).click());
    await flush();
    expect(writes).toEqual([{
      path: "/api/v1/model-roles/dev",
      body: { launcher: "claude", model: "strict", revision: 4, display_name: "Development", candidates: [{ launcher: "claude", model: "strict" }] },
    }]);
  });

  it("shows permission mode outside the model editor, inherits parent mode, warns on bypass, and saves sparse patches", async () => {
    await render();
    expect(host.querySelector('[data-testid="safety-approvals"]')).toBeNull();
    expect(host.querySelector('a[href$="#coding-agent-permission"]')).not.toBeNull();
    await openPurpose("lark.agent");
    expect(permSelect()).toBeNull();
    await act(async () => button(t("common.cancel"), dialog()).click());
    await flush();

    await openSafety("lark.agent");
    const select = permSelect()!;
    expect(select).not.toBeNull();
    expect(select.options[0].textContent).toContain(modeTitle("acceptEdits"));
    expect([...select.options].map((o) => o.value)).toEqual(["", "default", "acceptEdits", "plan", "auto", "bypassPermissions"]);

    await selectValue(select, "bypassPermissions");
    expect(dialog().textContent).toContain(bypassWarning());
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes[0]).toEqual({
      path: "/api/v1/model-config/purposes/lark.agent",
      body: { revision: 5, permission_mode: "bypassPermissions" },
    });

    await openSafety("lark.agent");
    await selectValue(permSelect()!, "");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes[1].body).toEqual({ revision: 6, permission_mode: null });
  });

  it("keeps the AI twin on default instead of inheriting Agents bypass and saves only its own choice", async () => {
    agents = makeAgents({ provider: "launcher.claude", permission_mode: "bypassPermissions" });
    inbox = makeInbox();
    await render();
    await openSafety("inbox.agent");
    let select = permSelect()!;
    expect(select.options[0].textContent).toContain(agentApprovalModeTitle("default"));
    expect(select.options[0].textContent).not.toContain(modeTitle("bypassPermissions"));
    expect([...select.options].map((o) => o.value)).toEqual(["", "default", "acceptEdits", "auto", "bypassPermissions"]);

    await selectValue(select, "bypassPermissions");
    expect(dialog().textContent).toContain(bypassWarning());
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes[0]).toEqual({
      path: "/api/v1/model-config/purposes/inbox.agent",
      body: { revision: 4, permission_mode: "bypassPermissions" },
    });

    await openSafety("inbox.agent");
    await selectValue(permSelect()!, "");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes[1].body).toEqual({ revision: 5, permission_mode: null });
    await openSafety("inbox.agent");
    select = permSelect()!;
    expect(select.options[0].textContent).toContain(agentApprovalModeTitle("default"));
    expect(select.options[0].textContent).not.toContain(modeTitle("bypassPermissions"));
  });

  it("does not promise parent inheritance after the child chose another provider", async () => {
    lark = makeLark({ provider: "launcher.codex" });
    await render();
    await openSafety("lark.agent");
    expect(permSelect()!.options[0].textContent).toBe(t("settings-modelconfiguration.follow_default"));
    expect(permSelect()!.options[0].textContent).not.toContain(modeTitle("acceptEdits"));
  });

  it("can clear a legacy mode even when the current provider offers no permission modes", async () => {
    lark = makeLark({ provider: "launcher.omp", permission_mode: "acceptEdits" });
    await render();
    await openSafety("lark.agent");
    expect([...permSelect()!.options].map((option) => option.value)).toEqual(["", "acceptEdits"]);
    await selectValue(permSelect()!, "");
    expect(button(t("common.save"), dialog()).disabled).toBe(false);
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes[0].body).toEqual({ revision: 5, permission_mode: null });
  });

  it("reads the latest purpose revision before opening Safety & approvals", async () => {
    await render();
    lark = makeLark({ permission_mode: "acceptEdits" }, 6);
    await openSafety("lark.agent");
    await selectValue(permSelect()!, "bypassPermissions");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes[0].body).toEqual({ revision: 6, permission_mode: "bypassPermissions" });
  });

  it("keeps the opening revision so a later external permission change conflicts instead of being overwritten", async () => {
    await render();
    await openSafety("lark.agent");
    lark = makeLark({ permission_mode: "acceptEdits" }, 6);
    await selectValue(permSelect()!, "bypassPermissions");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes).toEqual([]);
    expect(dialog().querySelector('[role="alert"]')?.textContent).toBe(t("settings-modelconfiguration.conflict"));
  });

  it("does not show a delayed success toast after the credential changes", async () => {
    await render();
    await openSafety("lark.agent");
    const fetcher = globalThis.fetch;
    let release: (() => void) | undefined;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method !== "PATCH") return fetcher(input, init);
      return new Promise<Response>((resolve) => {
        release = () => { void fetcher(input, init).then(resolve); };
      });
    }));
    await selectValue(permSelect()!, "bypassPermissions");
    await act(async () => button(t("common.save"), dialog()).click());
    await act(async () => setToken("synthetic-B"));
    await flush();
    expect(release).toBeDefined();
    await act(async () => release!());
    await flush();
    expect(toast).not.toHaveBeenCalled();
  });

  it("resets the Safety editor when the credential changes", async () => {
    await render();
    await openSafety("lark.agent");
    expect(dialog()).not.toBeNull();
    await act(async () => setToken("synthetic-B"));
    await flush();
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(host.querySelector('[data-safety-purpose="lark.agent"]')).not.toBeNull();
  });

  it("refreshes the parent mode used by the inherit label before opening a child", async () => {
    await render();
    agents = makeAgents({ provider: "launcher.claude", permission_mode: "bypassPermissions" });
    lark = makeLark({}, 5);
    await openSafety("lark.agent");
    expect(permSelect()!.options[0].textContent).toContain(modeTitle("bypassPermissions"));
    expect(permSelect()!.options[0].textContent).not.toContain(modeTitle("acceptEdits"));
  });

  it("treats a legacy AI-twin Plan override as default and does not offer Plan again", async () => {
    inbox = makeInbox({ permission_mode: "plan" });
    await render();
    await openSafety("inbox.agent");
    const select = permSelect()!;
    expect(select.value).toBe("");
    expect([...select.options].map((o) => o.value)).toEqual(["", "default", "acceptEdits", "auto", "bypassPermissions"]);
    expect(host.querySelector('[data-safety-purpose="inbox.agent"]')?.textContent).toContain(agentApprovalModeTitle("default"));
  });

  it.each([
    ["launcher.claude-narrowed", ["", "default", "acceptEdits", "plan", "auto", "bypassPermissions"]],
    ["launcher.single", ["", "default"]],
  ])("offers the hub's actual choices for %s and allows a first save", async (provider, expected) => {
    agents = makeAgents({ provider });
    await render();
    await openSafety("agent.new");
    expect([...permSelect()!.options].map((option) => option.value)).toEqual(expected);
    expect(button(t("common.save"), dialog()).disabled).toBe(false);
  });

  it("filters Safety & approvals by the current provider and keeps every model editor free of permission controls", async () => {
    agents = makeAgents({ provider: "launcher.grok", permission_mode: "default" });
    await renderSafety();
    expect(host.querySelector('[data-safety-purpose="inbox.triage"]')).toBeNull();
    await openSafety("agent.new");
    expect([...permSelect()!.options].map((o) => o.value)).toEqual(["", "default", "bypassPermissions"]);
    await act(async () => button(t("common.cancel"), dialog()).click());
    await flush();

    await render();
    await openPurpose("inbox.triage");
    expect(permSelect()).toBeNull();
    await act(async () => button(t("common.cancel"), dialog()).click());
    await flush();
    await openPurpose("agent.new");
    expect(permSelect()).toBeNull();
    await selectValue(providerSelect(), "launcher.omp");
    expect(permSelect()).toBeNull();
    await selectValue(providerSelect(), "launcher.codex");
    expect(permSelect()).toBeNull();
  });
});

describe("Advanced overrides", () => {
  it("does not expand when a deep link opens one of the three primary roles", async () => {
    await render("agent.new", false);
    expect(dialog()).not.toBeNull();
    expect(host.querySelector('[data-testid="model-config-advanced-overrides"] > button')!.getAttribute("aria-expanded")).toBe("false");
  });

  it("folds 24 fine-grained uses, counts custom choices, and preserves the full saved binding while closed", async () => {
    const named = ["kb.dedupe", "todo.title", "capture.sort"];
    extraPurposes = Array.from({ length: 24 }, (_, index): ModelPurpose => {
      const id = named[index] ?? `background.use.${index + 1}`;
      const override: ModelBinding = index === 0
        ? { provider: "launcher.claude", model: "custom-model", effort: "high", permission_mode: "bypassPermissions" }
        : index === 1
          ? { model: "custom-model" }
          : {};
      return {
        id, name: `Background use ${index + 1}`, group: "Background", kind: "launcher", launch: "headless",
        category_id: id, override, effective: { provider: "launcher.claude", ...override }, revision: index + 10,
        fields: index === 0 ? ["provider", "model", "effort", "permission_mode"] : ["provider", "model", "effort"],
        provider_ids: ["launcher.claude", "launcher.codex"],
      };
    });
    await render(null, false);
    const advanced = host.querySelector<HTMLElement>('[data-testid="model-config-advanced-overrides"]')!;
    const header = advanced.querySelector<HTMLButtonElement>(":scope > button[aria-expanded]")!;
    expect(header.getAttribute("aria-expanded")).toBe("false");
    // folded, its rows stay mounted but inert
    expect(advanced.querySelector("[data-model-purpose]")?.closest("[inert]")).not.toBeNull();
    expect(host.querySelector('[data-testid="advanced-configured-count"]')?.textContent).toBe(t("settings-modelconfiguration.advanced_configured", { count: 4 }));
    await act(async () => header.click());
    await flush();
    expect(advanced.querySelectorAll("[data-model-purpose]")).toHaveLength(28); // the four catalog rows and 24 added uses
    expect(advanced.querySelector('[data-model-purpose="kb.dedupe"]')).not.toBeNull();
    expect(advanced.querySelector('[data-model-purpose="todo.title"]')).not.toBeNull();
    expect(advanced.querySelector('[data-model-purpose="capture.sort"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="advanced-configured-count"]')?.textContent).toBe(t("settings-modelconfiguration.advanced_configured", { count: 4 }));
    expect(host.querySelectorAll("[data-primary-purpose]")).toHaveLength(2); // Coding and Background lightweight in this catalog

    expect(header.getAttribute("aria-expanded")).toBe("true");
    for (const p of extraPurposes) {
      expect(advanced.querySelector<HTMLButtonElement>(`[data-model-purpose="${p.id}"] button`)?.disabled).toBe(false);
    }

    await openPurpose("kb.dedupe");
    expect(dialog().querySelector("[data-permission-mode-select]")).toBeNull();
    await act(async () => header.click());
    await flush();
    expect(header.getAttribute("aria-expanded")).toBe("false");
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
    expect(writes[0]).toEqual({
      path: "/api/v1/model-config/purposes/kb.dedupe",
      body: { revision: 10, provider: "launcher.claude", model: "custom-model", effort: "high" },
    });
    expect(extraPurposes[0].override).toEqual({
      provider: "launcher.claude", model: "custom-model", effort: "high", permission_mode: "bypassPermissions",
    });
  });
});

describe("Model configuration model and effort", () => {
  async function save() {
    await act(async () => button(t("common.save"), dialog()).click());
    await flush();
  }

  it("saves the picked variant and offers only the family's effort levels", async () => {
    agents = makeAgents({ provider: "launcher.agy" });
    await render();
    await openPurpose("agent.new");
    await pickModel("Gemini 4 Neon");
    expect(modelPicker().textContent).toBe(`Gemini 4 Neon${neon}-medium`);
    expect(effortSelect().value).toBe("medium");
    expect([...effortSelect().options].slice(1).map((option) => option.textContent)).toEqual(["Low", "Medium", "High", "XHigh"]);
    await selectValue(effortSelect(), "xhigh");
    await save();
    expect(writes[0].body).toMatchObject({ model: `${neon}-xhigh`, effort: null });
  });

  it.each([["", "medium"], ["high", "high"]])("loads the saved variant and clears standalone effort %j on Save", async (effort, level) => {
    agents = makeAgents({ provider: "launcher.agy", model: `${neon}-medium`, effort });
    await render();
    await openPurpose("agent.new");
    await vi.waitFor(() => expect(modelPicker()?.textContent).toBe(`Gemini 4 Neon${neon}-${level}`));
    expect(effortSelect().value).toBe(level);
    await save();
    expect(writes[0].body).toMatchObject({ model: `${neon}-${level}`, effort: null });
  });

  it("turns an effort-only change on a child purpose into a sibling variant", async () => {
    agents = makeAgents({ provider: "launcher.agy", model: `${neon}-medium` });
    lark = makeLark();
    await render();
    await openPurpose("lark.agent");
    expect(modelPicker()?.textContent).toContain(t("settings-modelconfiguration.follow_inherited_default"));
    expect(effortSelect().value).toBe("");
    expect(effortSelect().options[0].textContent).toContain("Medium");
    await selectValue(effortSelect(), "high");
    await save();
    expect(writes[0].body).toMatchObject({ provider: null, model: `${neon}-high`, effort: null });
  });

  it.each([
    ["claude", "Sonnet", "sonnet", "high"],
    ["codex", "GPT-5.5", "gpt-5.5", "xhigh"],
    ["traex", "Example Fast", "example-fast", "xhigh"],
  ])("writes %s model and effort separately", async (agent, name, model, effort) => {
    agents = makeAgents({ provider: `launcher.${agent}` });
    await render();
    await openPurpose("agent.new");
    await pickModel(name);
    await selectValue(effortSelect(), effort);
    await save();
    expect(writes[0].body).toMatchObject({ model, effort });
  });

  it.each(["save", "provider_change", "reset"])("normalizes a legacy Inbox Plan override on %s", async (action) => {
    inbox = makeInbox({ permission_mode: "plan" });
    await render();
    await openPurpose("inbox.agent");
    if (action === "provider_change") await selectValue(providerSelect(), "launcher.codex");
    if (action === "reset") {
      await act(async () => button(t("settings-modelconfiguration.follow_agents"), dialog()).click());
    } else {
      await act(async () => button(t("common.save"), dialog()).click());
    }
    await flush();
    expect(writes[0].body.permission_mode).toBeNull();
    expect(inbox.override.permission_mode).toBeUndefined();
  });

  it("saves and resets the Inbox TRAE model without changing its permission policy", async () => {
    inbox = {
      ...makeInbox({ permission_mode: "acceptEdits" }),
      provider_ids: [...(makeInbox().provider_ids ?? []), "launcher.traex"],
    };
    await render();
    await openPurpose("inbox.agent");
    await selectValue(providerSelect(), "launcher.traex");
    await pickModel("Example Fast");
    await selectValue(effortSelect(), "xhigh");
    expect(dialog().querySelector("[data-permission-mode-select]")).toBeNull();
    await save();
    expect(writes[0].body).toEqual({ revision: 4, provider: "launcher.traex", model: "example-fast", effort: "xhigh", permission_mode: "acceptEdits" });
    expect(inbox.override.permission_mode).toBe("acceptEdits");

    await openPurpose("inbox.agent");
    await act(async () => button(t("settings-modelconfiguration.follow_agents"), dialog()).click());
    await flush();
    expect(writes[1].body).toEqual({ revision: 5, provider: null, model: null, effort: null, permission_mode: "acceptEdits" });
    expect(inbox.override.permission_mode).toBe("acceptEdits");
  });

  it("keeps a legacy Inbox TRAE binding visible as unavailable and allows switching away", async () => {
    inbox = { ...makeInbox({ provider: "launcher.traex", model: "example-fast", effort: "xhigh" }), status: "Provider unavailable" };
    await render();
    await openPurpose("inbox.agent");
    expect(providerSelect().selectedOptions[0].textContent).toContain("TRAE CLI");
    expect(dialog().textContent).toContain("Provider unavailable");
    expect(modelPicker()).toBeNull();
    expect(button(t("common.save"), dialog()).disabled).toBe(true);
    await selectValue(providerSelect(), "launcher.codex");
    expect([...providerSelect().options].map((o) => o.value)).not.toContain("launcher.traex");
    await save();
    expect(writes[0].body).toMatchObject({ provider: "launcher.codex", model: null, effort: null });
  });

  it("disables effort when a known model offers none", async () => {
    agents = makeAgents({ provider: "launcher.agy" });
    await render();
    await openPurpose("agent.new");
    await pickModel("Gemini 4 Flash");
    expect(effortSelect().disabled).toBe(true);
    expect(dialog().textContent).toContain(t("settings-modelconfiguration.api_effort_unsupported"));
  });

  it("renders global default permission control, hides meeting.room, and displays effective_permission provenance and warnings", async () => {
    let globalDefault = "";
    const roomPurpose: ModelPurpose = {
      id: "meeting.room", name: "In-meeting conversation", group: "Main chat", kind: "launcher", launch: "headless",
      parent: "assistant", category_id: "assistant", override: {}, effective: { provider: "launcher.claude" },
      revision: 1, fields: ["provider", "model", "effort"], provider_ids: ["launcher.claude"],
    };
    const mainChatBroken: ModelPurpose = {
      id: "assistant.main", name: "Main chat", group: "Main chat", kind: "launcher", launch: "headless",
      parent: "assistant", category_id: "assistant", override: { provider: "launcher.codex" }, effective: { provider: "launcher.codex" },
      effective_permission: {
        mode: "bypassPermissions",
        source_kind: "implicit_fallback",
        source_label: "Implicit fallback (no Global default set)",
        parent_broken: true,
        broken_parent_id: "assistant",
        broken_parent_name: "New Persona chats",
        implicit_bypass: true,
      },
      revision: 2, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude", "launcher.codex"],
    };
    extraPurposes = [roomPurpose, mainChatBroken];
    const assistantCalls: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/assistant" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        assistantCalls.push(body);
        globalDefault = String(body.default_permission_mode ?? "");
        mainChatBroken.effective_permission = {
          mode: globalDefault,
          source_kind: "global_default",
          source_label: "Global default permission",
          parent_broken: true,
          broken_parent_id: "assistant",
          broken_parent_name: "New Persona chats",
          implicit_bypass: false,
        };
        return json({ manager: "assistant", default_permission_mode: globalDefault });
      }
      if (path === "/api/v1/model-config") {
        return json({ purposes: [agents, lark, inbox, triage, ...extraPurposes], providers: PROVIDERS, default_permission_mode: globalDefault });
      }
      return hub(input, init);
    }));
    await renderSafety();

    expect(host.querySelector('[data-safety-purpose="meeting.room"]')).toBeNull();
    expect(host.querySelector('[data-testid="safety-global-default-warning"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="coding-agent-permission"]')?.textContent).toContain(t("settings-agent-permissions.manual_title"));
    const mainRow = host.querySelector('[data-safety-purpose="assistant.main"]')!;
    expect(mainRow.querySelector('[data-safety-source]')?.textContent).toContain("Implicit fallback");
    expect(mainRow.querySelector('[data-safety-parent-broken]')?.textContent).toContain("New Persona chats");
    expect(mainRow.querySelector('[data-safety-current-mode]')?.className).toContain("text-red");

    const globalSelect = host.querySelector<HTMLSelectElement>('[data-testid="safety-global-default-select"]')!;
    await selectValue(globalSelect, "acceptEdits");
    expect(assistantCalls).toEqual([{ default_permission_mode: "acceptEdits" }]);
    expect(host.querySelector('[data-testid="safety-global-default-warning"]')).toBeNull();
    expect(host.querySelector('[data-safety-purpose="assistant.main"] [data-safety-source]')?.textContent).toBe("Global default permission");
  });

  it("warns about fallback implicit bypass and broken parent before saving when switching an explicit child back to default", async () => {
    const assistantParent: ModelPurpose = {
      id: "assistant", name: "New Persona chats", group: "Main chat", kind: "launcher", launch: "headless",
      category_id: "assistant",
      override: { provider: "launcher.claude", permission_mode: "plan" },
      effective: { provider: "launcher.claude", permission_mode: "plan" },
      revision: 1, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude"],
    };
    const mainPinnedCrossProvider: ModelPurpose = {
      id: "assistant.main", name: "Main chat", group: "Main chat", kind: "launcher", launch: "headless",
      parent: "assistant", category_id: "assistant",
      override: { provider: "launcher.codex", permission_mode: "default" },
      effective: { provider: "launcher.codex", permission_mode: "default" },
      effective_permission: {
        mode: "default",
        source_kind: "explicit",
        source_label: "Set specifically for Main chat",
        parent_broken: true,
        broken_parent_id: "assistant",
        broken_parent_name: "New Persona chats",
        fallback_mode: "bypassPermissions",
        fallback_source_kind: "implicit_fallback",
        fallback_source_label: "Implicit fallback (no Global default set)",
        fallback_implicit_bypass: true,
      },
      revision: 3, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude", "launcher.codex"],
    };
    extraPurposes = [assistantParent, mainPinnedCrossProvider];
    await renderSafety();

    // Pinned child's list row does not display the parent-broken notice until it unpins.
    const mainRow = host.querySelector('[data-safety-purpose="assistant.main"]')!;
    expect(mainRow.querySelector('[data-safety-parent-broken]')).toBeNull();

    await openSafety("assistant.main");
    expect(dialog().textContent).not.toContain(bypassWarning());
    expect(dialog().querySelector('[data-safety-editor-parent-broken]')).toBeNull();

    const select = permSelect()!;
    expect(select.options[0].textContent).toContain(modeTitle("bypassPermissions"));
    expect(select.options[0].textContent).toContain("Implicit fallback");

    await selectValue(select, "");
    expect(dialog().textContent).toContain(bypassWarning());
    expect(dialog().querySelector('[data-safety-editor-parent-broken]')?.textContent).toContain("New Persona chats");
  });

  it("surfaces unconfirmed error and suppresses saved toast when PUT /assistant mismatches manager or mode", async () => {
    extraPurposes = [
      {
        id: "assistant", name: "New Persona chats", group: "Main chat", kind: "launcher", launch: "headless",
        category_id: "assistant", override: { provider: "launcher.claude" }, effective: { provider: "launcher.claude" },
        revision: 1, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude"],
      },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/assistant" && init?.method === "PUT") {
        return json({ manager: "assistant", default_permission_mode: "plan" });
      }
      if (path === "/api/v1/model-config") {
        return json({ purposes: [agents, lark, inbox, triage, ...extraPurposes], providers: PROVIDERS, default_permission_mode: "" });
      }
      return hub(input, init);
    }));
    await renderSafety();

    const globalSelect = host.querySelector<HTMLSelectElement>('[data-testid="safety-global-default-select"]')!;
    await selectValue(globalSelect, "acceptEdits");
    expect(vi.mocked(toast)).not.toHaveBeenCalledWith(t("settings-modelconfiguration.global_default_saved"), "ok");
    expect(host.querySelector('[data-testid="safety-approvals"] [role="alert"]')?.textContent).toContain(t("settings-assistantsettings.default_permissions_unconfirmed"));
  });

  it("ignores double-clicked Undo on signed reset so only one restore POST is sent", async () => {
    const assistantDefault: ModelPurpose = {
      id: "assistant", name: "Conversation defaults", group: "Main chat", kind: "launcher", launch: "headless",
      category_id: "assistant", override: { provider: "launcher.claude" }, effective: { provider: "launcher.claude" },
      revision: 1, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude"],
      inheritance: { kind: "root", root_id: "assistant", model_state: "overridden", overridden_fields: ["provider"] },
    };
    let mainPinned: ModelPurpose = {
      id: "assistant.main", name: "Main chat", group: "Main chat", kind: "launcher", launch: "headless",
      parent: "assistant", category_id: "assistant",
      override: { provider: "launcher.codex" }, effective: { provider: "launcher.codex" },
      revision: 2, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude", "launcher.codex"],
      inheritance: {
        kind: "child",
        root_id: "assistant",
        parent_id: modelPurposeID("assistant"),
        model_state: "overridden",
        overridden_fields: ["provider"],
        reset: {
          target_kind: "purpose",
          target_id: modelPurposeID("assistant"),
          effective_resolved: { provider: "launcher.claude", provider_name: "Claude Code" },
          compatible: true,
        },
      },
    };
    const commandCalls: { path: string; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/model-config/overrides/reset" && init?.method === "POST") {
        commandCalls.push({ path, body: JSON.parse(String(init.body)) as Record<string, unknown> });
        mainPinned = {
          ...mainPinned,
          override: {},
          effective: { provider: "launcher.claude" },
          revision: 3,
          inheritance: { kind: "child", root_id: "assistant", parent_id: modelPurposeID("assistant"), model_state: "inherited", overridden_fields: [] },
        };
        return json({
          revision: "rev-after-reset",
          planned: [{ id: "assistant.main", target_id: "assistant", effective_resolved: { provider: "launcher.claude" } }],
          applied: [{ id: "assistant.main", after_revision: 3 }],
          skipped: [],
          unchanged: [],
          counts: { total: 0, by_root: { assistant: 0, "agent.new": 0, kb: 0 }, plugins: 0 },
          undo_receipt: "receipt-double-click",
        });
      }
      if (path === "/api/v1/model-config/overrides/restore" && init?.method === "POST") {
        commandCalls.push({ path, body: JSON.parse(String(init.body)) as Record<string, unknown> });
        return json({
          revision: "rev-after-undo",
          restored: [{ id: "assistant.main", after_revision: 4 }],
          counts: { total: 1, by_root: { assistant: 1, "agent.new": 0, kb: 0 }, plugins: 0 },
        });
      }
      if (path === "/api/v1/model-config") {
        const count = mainPinned.inheritance?.overridden_fields.length ? 1 : 0;
        return json({
          layout_version: 1,
          overrides_revision: "rev-before",
          override_writes: true,
          counts: { total: count, by_root: { assistant: count, "agent.new": 0, kb: 0 }, plugins: 0 },
          purposes: [
            assistantDefault,
            mainPinned,
            { ...agents, inheritance: { kind: "root", root_id: "agent.new", model_state: "overridden", overridden_fields: ["provider"] } },
          ],
          providers: PROVIDERS,
        });
      }
      return hub(input, init);
    }));
    await render();

    const resetBtn = host.querySelector<HTMLButtonElement>('[data-testid="reset-pinned-assistant.main"]')!;
    await act(async () => resetBtn.click());
    await flush();
    expect(commandCalls).toHaveLength(1);

    const undoAction = vi.mocked(toast).mock.calls.at(-1)?.[2] as { label: string; run: () => void } | undefined;
    expect(undoAction?.label).toBe(t("settings-modelconfiguration.undo"));
    await act(async () => {
      undoAction!.run();
      undoAction!.run();
    });
    await flush();
    expect(commandCalls).toHaveLength(2);
    expect(commandCalls[1]).toEqual({
      path: "/api/v1/model-config/overrides/restore",
      body: { undo_receipt: "receipt-double-click" },
    });
  });

  it("places Everyday models before Model profiles and includes active scheme name on follow buttons", async () => {
    const assistantDefault: ModelPurpose = {
      id: "assistant", name: "Conversation defaults", group: "Main chat", kind: "launcher", launch: "headless",
      category_id: "assistant", override: { provider: "launcher.claude" }, effective: { provider: "launcher.claude" },
      revision: 1, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude"],
    };
    const mainPinned: ModelPurpose = {
      id: "assistant.main", name: "Main chat", group: "Main chat", kind: "launcher", launch: "headless",
      parent: "assistant", category_id: "assistant",
      override: { provider: "launcher.codex" }, effective: { provider: "launcher.codex" },
      revision: 2, fields: ["provider", "model", "effort", "permission_mode"], provider_ids: ["launcher.claude", "launcher.codex"],
    };
    extraPurposes = [assistantDefault, mainPinned];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path === "/api/v1/model-profiles") {
        return json({ revision: 1, active: "work", profiles: [{ id: "work", name: "Work", purposes: {}, tiers: {} }] });
      }
      return hub(input, init);
    }));
    await render();

    const overview = host.querySelector('[data-testid="model-effective-overview"]');
    const profiles = host.querySelector('[data-settings-group="model-profiles"]');
    expect(overview).not.toBeNull();
    expect(profiles).not.toBeNull();
    expect(Boolean(overview!.compareDocumentPosition(profiles!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);

    const resetBtn = overview?.querySelector<HTMLButtonElement>('[data-testid="reset-pinned-assistant.main"]')!;
    expect(resetBtn).not.toBeNull();
    expect(resetBtn.textContent).toContain("New Persona chats");
    expect(resetBtn.textContent).toContain("Work");
  });
});
