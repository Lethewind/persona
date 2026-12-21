// @vitest-environment jsdom
// Model settings lists the background supervisor's purpose (#5082) right after Main chat, in Main chat's group, with what
// it is for. A hub since #5806 lists it in the catalog (last among its own purposes) and is asked nothing more; one before
// that answers it by its own id and leaves it out of the catalog; a hub without it lists nothing new. Each purpose
// shows the hub's description under its name (#5806).
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("./ConfigurationManager", () => ({ ConfigurationManager: ({ children }: { children: (id: string) => unknown }) => children("assistant") }));
const { flags } = vi.hoisted(() => ({ flags: {
  features: [] as string[], assistant: null as { manager: string; collaboration_roles?: boolean } | null,
  machines: [] as { id: string; manager?: string; online: boolean }[],
} }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: ({ onChanged, rolesSupported }: { onChanged: () => void; rolesSupported: boolean }) =>
  <button data-testid="profiles" data-roles-enabled={rolesSupported} onClick={onChanged} /> }));
vi.mock("../../lib/store", () => ({ useStore: (select: (s: typeof flags) => unknown) => select(flags), onHubEvent: () => () => {} }));
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { initI18n, t } from "../../i18n";
import type { ModelProvider, ModelPurpose } from "../../lib/model-config";
import { COLLABORATION_ROLES_SETTINGS_ANCHOR } from "../../lib/settings-href";
import { collaborationRolesSettingsHref } from "../../lib/labs-collaboration-workspace";
import type { ModelRole, ModelRoles } from "../../lib/model-profiles";
import { ModelConfiguration } from "./ModelConfiguration";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const providers: ModelProvider[] = [
  { id: "launcher.default", name: "Default launcher", kind: "launcher" },
  { id: "launcher.claude", name: "Claude Code", kind: "launcher", source: "builtin", agent: "claude" },
  { id: "launcher.gateway-claude", name: "Team Gateway", kind: "launcher", source: "persona", agent: "claude" },
  { id: "launcher.gateway-claude-2", name: "Team Gateway", kind: "launcher", source: "persona", agent: "claude", machines: ["primary-computer"] },
  { id: "launcher.codex", name: "Codex", kind: "launcher", source: "zshrc", agent: "codex" },
  { id: "launcher.gateway-codex", name: "Team Gateway", kind: "launcher", source: "persona", agent: "codex" },
];
const base = { group: "Default models", kind: "launcher" as const, revision: 1, override: {}, effective: { provider: "launcher.default", model: "default-model" }, fields: ["provider", "model", "effort"] };
const main: ModelPurpose = { ...base, id: "assistant", category_id: "assistant", name: "Main chat", launch: "headless" };
const agents: ModelPurpose = { ...base, id: "agent.new", category_id: "agent.new", name: "Agents", launch: "engine" };
const supervise: ModelPurpose = { ...base, id: "assistant.supervise", category_id: "assistant", parent: "assistant", name: "Background supervisor", group: "Assistant", launch: "headless", inherited_from: "Main chat" };

/** What the hub does with the purpose: answers it by id (as built, #4927), also lists it, or has none (an older hub). */
let mode: "detail" | "listed" | "described" | "used" | "none" | "failing";
let patches: Record<string, unknown>[];
let rolesRevision: number;
let roleModel: string;
let roleWrites: Record<string, unknown>[];
let additionalRoles: Record<string, ModelRole>;
let roleDefaults: Pick<ModelRoles, "default_role" | "effective_default_role">;
let roleCatalogAvailable: boolean;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const DESCRIPTIONS: Record<string, string> = {
  assistant: "Talks with you, splits work into tasks and hands them out.",
  "agent.new": "The agents that do the tasks on your computers.",
  "assistant.supervise": "Follows up and reviews the tasks Persona hands out. Nobody waits on it.",
};
// the last 7 days' calls (#10498): 1,234 calls, 61.7K + 148K + 5.43M = 5.64M tokens without the cache reads
const usage = { calls: 1234, failures: 12, input_tokens: 61_700, output_tokens: 148_080, cache_read_input_tokens: 24_680_000, cache_creation_input_tokens: 5_430_000 };
// a purpose whose calls all went through: no failure count on its line
const cleanUsage = { ...usage, calls: 3, failures: 0 };
const described = (p: ModelPurpose): ModelPurpose => ({ ...p, description: DESCRIPTIONS[p.id] });
/** The paths the page asked the hub for, in order. */
const requested = () => vi.mocked(fetch).mock.calls.map(([input]) => String(input).split("?")[0]);
const hub = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const path = String(input).split("?")[0];
  if (init?.method === "PATCH") {
    patches.push(JSON.parse(String(init.body)));
    roleModel = "purpose-edited-model";
    rolesRevision++;
    return json({ purpose: { ...supervise, override: { model: "small-model" }, effective: { ...supervise.effective, model: "small-model" }, revision: 2 }, providers });
  }
  // a hub since #5806 lists the row last among its own purposes, each with its description since #5086
  if (path.endsWith("/model-config")) return json({ purposes: mode === "listed" ? [main, agents, supervise] : mode === "used" ? [{ ...main, usage }, { ...agents, usage: cleanUsage }, supervise] : mode === "described" ? [described(main), described(agents), described(supervise)] : [main, agents], providers });
  if (path.endsWith("/purposes/agent.new")) return json({ purpose: agents, providers });
  if (path.endsWith("/purposes/assistant.supervise")) return mode === "none" ? json({ error: "not found" }, 404) : mode === "failing" ? json({ error: "hub busy" }, 503) : json({ purpose: supervise, providers });
  const roleId = path.match(/\/model-roles\/([^/]+)$/)?.[1];
  if (path.endsWith("/model-roles") || roleId) {
    if (!roleCatalogAvailable) return json({ error: "not found" }, 404);
    if (init?.method === "PUT") {
      const payload = JSON.parse(String(init.body));
      roleWrites.push(payload);
      if (roleId === "supervise") roleModel = "restored-default";
      if (payload.default === true) roleDefaults = { default_role: roleId, effective_default_role: roleId };
      if (payload.default === false) roleDefaults = { effective_default_role: "review" };
      rolesRevision++;
    }
    return json({ revision: rolesRevision, ...roleDefaults, roles: {
      supervise: { launcher: "default", model: roleModel, built_in: true, display_name: "Supervise" },
      review: { launcher: "default", model: "review-model", display_name: "Deep review", description: "Review critical tasks", speed: "fast",
        effective_resolved: { provider: "launcher.default", model: "review-model", model_name: "Review model", effort: "high" } },
      ...additionalRoles,
    } });
  }
  if (path.endsWith("/models")) return json({ error: "unavailable" }, 404);
  throw new Error(`Unexpected request: ${path}`);
};
let host: HTMLDivElement;
let root: Root;
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const rows = () => [...host.querySelectorAll<HTMLElement>("[data-model-purpose]")];
/** The fine-grained uses are a fold (Advanced overrides) whose rows mount when it opens: render() opens it. */
async function openOverrides() {
  const header = document.querySelector<HTMLButtonElement>('[data-testid="model-config-advanced-overrides"] > button[aria-expanded="false"]');
  if (header) await act(async () => header.click());
}
async function render() {
  function Harness() {
    const [open, onOpen] = useState<string | null>(null);
    return <ModelConfiguration open={open} onOpen={onOpen} onProviders={() => {}} />;
  }
  await act(async () => root.render(<Harness />));
  await flush();
  await openOverrides();
}
beforeEach(async () => {
  await initI18n("en");
  mode = "detail";
  flags.features = [];
  flags.assistant = null;
  flags.machines = [];
  patches = [];
  roleWrites = [];
  additionalRoles = {};
  roleDefaults = {};
  roleCatalogAvailable = true;
  rolesRevision = 5;
  roleModel = "role-initial-model";
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("the background supervisor's model purpose (#5082)", () => {
  it.each([
    ["before the assistant loads", null, ["model_roles"]],
    ["on an old assistant", { manager: "assistant" }, ["model_roles"]],
    ["when disabled", { manager: "assistant", collaboration_roles: false }, ["model_roles"]],
    ["when a different assistant is enabled", { manager: "other", collaboration_roles: true }, ["model_roles"]],
    ["without the role API", { manager: "assistant", collaboration_roles: true }, []],
  ] as const)("does not read collaboration roles %s", async (_condition, assistant, features) => {
    flags.assistant = assistant;
    flags.features = [...features];
    await render();
    expect(host.querySelector('[data-testid="collaboration-roles-card"]')).toBeNull();
    expect(host.querySelector('[data-testid="overview-slot-coding"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="profiles"]')?.getAttribute("data-roles-enabled")).toBe("false");
    expect(requested().some((path) => path.endsWith("/model-roles"))).toBe(false);
  });

  it.each([
    { customRoles: 11, disabled: false },
    { customRoles: 12, disabled: true },
  ])("sets Add disabled to $disabled for $customRoles custom roles plus supervise", async ({ customRoles, disabled }) => {
    flags.features = ["model_roles"];
    flags.assistant = { manager: "assistant", collaboration_roles: true };
    additionalRoles = Object.fromEntries(Array.from({ length: customRoles - 1 }, (_, index) => [`role-${index + 1}`, { launcher: "default" }]));
    await render();

    expect(host.querySelector('[data-testid="collaboration-role-supervise"]')).not.toBeNull();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="add-collaboration-role"]')?.disabled).toBe(disabled);
  });

  it("places live collaboration roles in By purpose and refreshes them after purpose or profile edits", async () => {
    flags.features = ["model_roles"];
    flags.assistant = { manager: "assistant", collaboration_roles: true };
    mode = "listed";
    await render();
    const card = host.querySelector('[data-testid="collaboration-roles-card"]')!;
    expect(card.id).toBe(COLLABORATION_ROLES_SETTINGS_ANCHOR);
    expect(new URL(collaborationRolesSettingsHref("assistant"), "https://example.invalid").hash).toBe(`#${card.id}`);
    expect(card.previousElementSibling?.getAttribute("data-testid")).toBe("model-effective-overview");
    expect(card.nextElementSibling?.getAttribute("data-testid")).toBe("profiles");
    expect(card.nextElementSibling?.getAttribute("data-roles-enabled")).toBe("true");
    expect(host.querySelector('[data-testid="overview-slot-coding"]')).not.toBeNull(); // older role API
    expect(card.textContent).toContain("Dispatch roles");
    expect(card.textContent).toContain("System roles");
    expect(card.textContent).toContain("System-triggered");
    expect(card.textContent).toContain("role-initial-model");
    const review = card.querySelector('[data-testid="collaboration-role-review"]')!;
    const name = document.getElementById(review.getAttribute("aria-labelledby")!)!;
    const [description, execution] = review.getAttribute("aria-describedby")!.split(" ").map((id) => document.getElementById(id)!);
    expect(name.textContent).toBe("@Deep review@review");
    expect(description.textContent).toBe("Review critical tasks");
    expect(execution.textContent).toContain("Claude Code · Default launcher · Review model");
    expect(execution.textContent).toContain("High · Fast");
    // Effort and speed share the model's line instead of wrapping onto one of their own.
    const summary = execution.querySelector('[data-testid="collaboration-role-summary"]')!;
    expect(summary.textContent).toBe("Claude Code · Default launcher · Review model · High · Fast");
    expect(execution.querySelectorAll(":scope > span.block")).toHaveLength(1);
    expect(execution.querySelector("[title]")?.getAttribute("title")).toContain("review-model");

    await act(async () => [...rows()[1].querySelectorAll("button")].find((b) => b.textContent?.includes("Background supervisor"))!.click());
    await flush();
    await act(async () => [...document.querySelectorAll('[role="dialog"] button')].find((b) => b.textContent === "Save")?.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await flush();
    expect(card.textContent).toContain("purpose-edited-model");

    roleModel = "profile-applied-model";
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="profiles"]')!.click());
    await flush();
    expect(card.textContent).toContain("profile-applied-model");

    await act(async () => {
      card.querySelector<HTMLButtonElement>('[data-testid="collaboration-role-supervise"]')!.click();
      await vi.dynamicImportSettled();
    });
    const editor = document.querySelector<HTMLElement>('[data-testid="collaboration-role-editor"]')!;
    expect(editor.querySelector("input")?.disabled).toBe(true);
    expect(editor.querySelector('input[type="checkbox"]')).toBeNull();
    expect(editor.textContent).toContain("Persona starts this role automatically");
    expect(editor.closest('[role="dialog"]')?.textContent).not.toContain("Delete role");
    const inherit = editor.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(inherit.getAttribute("aria-label")).toBe("Inherit main chat settings");
    await act(async () => inherit.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="save-collaboration-role"]')!.click());
    await flush();
    expect(roleWrites).toEqual([{ revision: 6, launcher: "", inherit: true, display_name: "Supervise" }]);
    expect(card.textContent).toContain("restored-default");
  });

  it("shows ordered fallback bindings and offers a fallback when an online computer lacks the primary source", async () => {
    flags.features = ["model_roles"];
    flags.assistant = { manager: "assistant", collaboration_roles: true };
    flags.machines = [
      { id: "primary-computer", manager: "assistant", online: true },
      { id: "secondary-computer", manager: "assistant", online: true },
    ];
    mode = "listed";
    roleDefaults = { effective_default_role: "dev" };
    additionalRoles = {
      dev: { launcher: "gateway-claude-2", role_kind: "worker", display_name: "Development" },
      review: { launcher: "default", candidates: [{ launcher: "default" }, { launcher: "codex", model: "fallback-model" }] },
    };
    await render();
    const worker = host.querySelector<HTMLButtonElement>('[data-testid="collaboration-role-dev"]')!;
    expect(worker.closest("section")?.textContent).toContain("Dispatch roles");
    expect(worker.textContent).toContain("Default");
    expect(host.querySelector('[data-testid="collaboration-role-review"]')?.textContent).toContain("Fallback: Codex · Built-in · fallback-model");
    await act(async () => { worker.click(); await vi.dynamicImportSettled(); });
    const editor = document.querySelector('[data-testid="collaboration-role-editor"]')!;
    expect(editor.querySelector("[data-role-fallback-hint]")?.textContent).toContain("Add a fallback");
    expect(editor.textContent).not.toContain("Primary setup");
    const add = [...editor.querySelectorAll("button")].find((button) => button.textContent?.includes("Add fallback"))!;
    await act(async () => add.click());
    expect(editor.querySelector("[data-role-fallback-hint]")?.textContent).toContain("in order");
    expect(editor.textContent).toContain("Primary setup");
    expect(editor.textContent).toContain("Fallback 1");
  });

  it("uses the server default, keeps the manual Agent settings, and saves two-axis choices for each binding", async () => {
    flags.features = ["model_roles"];
    flags.assistant = { manager: "assistant", collaboration_roles: true };
    roleDefaults = { effective_default_role: "review" };
    additionalRoles = {
      dev: {
        launcher: "gateway-claude-2",
        candidates: [
          { launcher: "gateway-claude-2", model: "precise-model", effort: "high", speed: "fast" },
          { launcher: "codex", model: "codex-model", effort: "high", speed: "fast" },
        ],
      },
      write: { launcher: "codex", model: "codex-model" },
    };
    await render();
    const role = (id: string) => host.querySelector<HTMLButtonElement>(`[data-testid="collaboration-role-${id}"]`)!;
    expect(host.querySelector('[data-testid="overview-slot-coding"]')).toBeNull();
    expect(host.querySelector('[data-model-purpose="agent.new"]')?.textContent).toContain("Assistant dispatch uses Collaboration roles.");
    expect(role("review").textContent).toContain("@Deep review@reviewDefault");
    expect(role("write").textContent).toContain("Codex · Built-in · codex-model");
    expect(role("dev").textContent).toContain("Claude Code · Team Gateway (gateway-claude-2)");

    await act(async () => {
      role("dev").click();
      await vi.dynamicImportSettled();
    });
    await flush();
    const editor = document.querySelector<HTMLElement>('[data-testid="collaboration-role-editor"]')!;
    const fallback = [...editor.querySelectorAll("button")].find((node) => node.textContent?.includes("Fallback choices"))!;
    await act(async () => fallback.click());
    await flush();
    const selects = (label: string) => [...editor.querySelectorAll("select")].filter((field) => field.labels?.[0].textContent?.includes(label));
    const optionLabels = (field: HTMLSelectElement) => [...field.options].map((option) => option.text);
    const [primaryAgent, fallbackAgent] = selects("Agent");
    const [primarySource, fallbackSource] = selects("Source");
    expect(primaryAgent.value).toBe("claude");
    expect(fallbackAgent.value).toBe("codex");
    expect(primarySource.value).toBe("launcher.gateway-claude-2");
    expect(optionLabels(primarySource)).toEqual(["Default launcher", "Built-in", "Team Gateway (gateway-claude)", "Team Gateway (gateway-claude-2)"]);
    expect(optionLabels(fallbackSource)).toEqual(["Built-in", "Team Gateway"]);
    await act(async () => {
      primaryAgent.value = "codex";
      primaryAgent.dispatchEvent(new Event("change", { bubbles: true }));
      fallbackSource.value = "launcher.gateway-codex";
      fallbackSource.dispatchEvent(new Event("change", { bubbles: true }));
      editor.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click();
    });
    expect(primarySource.value).toBe("launcher.codex");
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="save-collaboration-role"]')!.click());
    await flush();
    expect(roleWrites).toEqual([{
      revision: 5, default: true, launcher: "codex", candidate_policy: "pace",
      delegation_mode: "prefer", readonly: false,
      candidates: [{ launcher: "codex" }, { launcher: "gateway-codex" }],
    }]);
    expect(role("dev").textContent).toContain("@devDefault");
  });

  it("disambiguates providers in the purpose editor with the Labs switch off", async () => {
    await render();
    await act(async () => rows().find((row) => row.dataset.modelPurpose === "agent.new")!.querySelector("button")!.click());
    await flush();
    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
    const options = [...dialog.querySelectorAll<HTMLOptionElement>('option[value^="launcher.gateway-"]')];
    expect(options.map((option) => option.text)).toEqual([
      "Team Gateway · Claude Code (gateway-claude)",
      "Team Gateway · Claude Code (gateway-claude-2)",
      "Team Gateway · Codex",
    ]);
    expect(host.querySelector('[data-testid="overview-slot-coding"]')).not.toBeNull();
  });

  it("keeps the legacy dispatch row when the role catalog route is missing", async () => {
    flags.features = ["model_roles"];
    flags.assistant = { manager: "assistant", collaboration_roles: true };
    roleCatalogAvailable = false;
    await render();
    expect(requested().filter((path) => path.endsWith("/model-roles"))).toHaveLength(1);
    expect(host.querySelector('[data-testid="collaboration-roles-card"]')).toBeNull();
    expect(host.querySelector('[data-testid="overview-slot-coding"]')).not.toBeNull();
  });

  it("lets a user clear the configured default and follows the server's resulting default", async () => {
    flags.features = ["model_roles"];
    flags.assistant = { manager: "assistant", collaboration_roles: true };
    roleDefaults = { default_role: "write", effective_default_role: "write" };
    additionalRoles = { write: { launcher: "codex" } };
    await render();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="collaboration-role-write"]')!.click();
      await vi.dynamicImportSettled();
    });
    const checkbox = document.querySelector<HTMLInputElement>('[data-testid="collaboration-role-editor"] input[type="checkbox"]')!;
    expect(checkbox.checked).toBe(true);
    await act(async () => checkbox.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="save-collaboration-role"]')!.click());
    await flush();
    expect(roleWrites).toEqual([{ revision: 5, default: false, launcher: "codex", delegation_mode: "prefer", readonly: false }]);
    expect(host.querySelector('[data-testid="collaboration-role-review"]')?.textContent).toContain("@reviewDefault");
  });

  it("is the row after Main chat, in its group, following it, with what it is for", async () => {
    await render();
    expect(rows().map((r) => r.dataset.modelPurpose)).toEqual(["assistant", "assistant.supervise", "agent.new"]);
    const [mainRow, row] = rows();
    expect(row.parentElement).toBe(mainRow.parentElement); // one group
    expect(row.textContent).toContain("Background supervisor");
    expect(row.textContent).toContain("Follows Main chat");
    expect(row.querySelector('[data-testid="purpose-description"]')?.textContent).toContain("Follows up and reviews the tasks Persona hands out");
    expect(mainRow.querySelector('[data-testid="purpose-description"]')).toBeNull();
  });

  it("opens its own editor and saves its own record", async () => {
    await render();
    await act(async () => [...rows()[1].querySelectorAll("button")].find((b) => b.textContent?.includes("Background supervisor"))!.click());
    await flush();
    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
    expect(dialog.textContent).toContain("Background supervisor");
    await act(async () => [...dialog.querySelectorAll("button")].find((b) => b.textContent === "Save")!.click());
    await flush();
    expect(patches).toEqual([{ revision: 1, provider: null, model: null, effort: null }]);
    expect(vi.mocked(fetch).mock.calls.some(([input, init]) => (init as RequestInit | undefined)?.method === "PATCH" && String(input).endsWith("/model-config/purposes/assistant.supervise"))).toBe(true);
  });

  it("a hub that lists it in the catalog (#5806): one row, moved up to right after Main chat, and no request by its id", async () => {
    mode = "listed";
    await render();
    // the hub lists it last among its own purposes
    expect(rows().map((r) => r.dataset.modelPurpose)).toEqual(["assistant", "assistant.supervise", "agent.new"]);
    expect(rows()[1].parentElement).toBe(rows()[0].parentElement);
    expect(requested().filter((p) => p.endsWith("/purposes/assistant.supervise"))).toEqual([]);
    expect(requested().filter((p) => p.endsWith("/model-config"))).toHaveLength(1);
  });

  it("a hub that leaves it out of the catalog is still asked by its id, once", async () => {
    await render();
    expect(requested().filter((p) => p.endsWith("/purposes/assistant.supervise"))).toHaveLength(1);
  });

  it("shows each purpose's description under its name, the hub's own (#5806)", async () => {
    mode = "described";
    await render();
    const [mainRow, row, agentsRow] = rows();
    const description = (r: HTMLElement) => r.querySelector<HTMLElement>('[data-testid="purpose-description"]');
    expect(description(mainRow)!.textContent).toBe("Talks with you, splits work into tasks and hands them out.");
    // the hub's sentence, not this page's own for the background supervisor
    expect(description(row)!.textContent).toBe("Follows up and reviews the tasks Persona hands out. Nobody waits on it.");
    expect(description(agentsRow)!.textContent).toBe("The agents that do the tasks on your computers.");
    // right under the name: before the model and the pill that says how it runs
    const hint = description(mainRow)!.parentElement!;
    expect(hint.firstElementChild).toBe(description(mainRow));
    expect(hint.previousElementSibling!.textContent).toBe("Main chat");
  });

  it("has no row on a hub before it, and the rest loads as before", async () => {
    mode = "none";
    await render();
    expect(rows().map((r) => r.dataset.modelPurpose)).toEqual(["assistant", "agent.new"]);
    expect(host.querySelector('[role="alert"]')).toBeNull();
  });

  it("says the page failed when the purpose could not be read, not that the hub has none", async () => {
    mode = "failing";
    await render();
    expect(rows()).toEqual([]);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("hub busy");
  });
});

describe("collaboration role policy controls", () => {
  const enableRoles = () => {
    flags.features = ["model_roles"];
    flags.assistant = { manager: "assistant", collaboration_roles: true };
  };
  const openRole = async (id: string) => {
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-testid="collaboration-role-${id}"]`)!.click();
      await vi.dynamicImportSettled();
    });
    await flush();
    return document.querySelector<HTMLElement>('[data-testid="collaboration-role-editor"]')!;
  };
  const selectByLabel = (editor: HTMLElement, label: string) =>
    [...editor.querySelectorAll<HTMLSelectElement>("select")].find((field) => field.labels?.[0].textContent?.includes(label));

  it("shows read-only, always-delegate and ordered tags on the role rows", async () => {
    enableRoles();
    additionalRoles = {
      guarded: {
        launcher: "default", readonly: true, delegation_mode: "always", candidate_policy: "ordered",
        candidates: [{ launcher: "default" }, { launcher: "codex" }],
      },
    };
    await render();
    const row = host.querySelector('[data-testid="collaboration-role-guarded"]')!;
    expect(row.textContent).toContain("Read-only");
    expect(row.textContent).toContain("Always hands off");
    expect(row.textContent).toContain("In order");
  });

  it("saves the fallback policy, delegation mode and read-only permission", async () => {
    enableRoles();
    additionalRoles = {
      dev: { launcher: "default", candidates: [{ launcher: "default" }, { launcher: "default", model: "backup-model" }] },
    };
    await render();
    const editor = await openRole("dev");
    expect(editor.querySelector("[data-role-fallback-diversity]")?.textContent).toContain("same source");

    const strategy = selectByLabel(editor, "Fallback strategy")!;
    expect(strategy.value).toBe("pace");
    await act(async () => {
      strategy.value = "ordered";
      strategy.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const delegation = selectByLabel(editor, "Hand-off")!;
    expect(delegation.value).toBe("prefer");
    await act(async () => {
      delegation.value = "always";
      delegation.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const readonlySwitch = editor.querySelector<HTMLButtonElement>('[role="switch"]')!;
    await act(async () => readonlySwitch.click());
    expect(editor.textContent).not.toContain("Read-only roles run with Plan permission");
    expect(selectByLabel(editor, "Permission")).toBeUndefined();
    expect(editor.querySelector('a[href*="#coding-agent-role-permissions"]')).toBeNull();

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="save-collaboration-role"]')!.click());
    await flush();
    expect(roleWrites.at(-1)).toEqual({
      revision: 5, launcher: "default", permission_mode: "plan",
      delegation_mode: "always", readonly: true, candidate_policy: "ordered",
      candidates: [{ launcher: "default", permission_mode: "plan" }, { launcher: "default", model: "backup-model" }],
    });
  });

  it("edits pipeline stage defaults in a folded section, disabling the worktree for review stages", async () => {
    enableRoles();
    additionalRoles = {
      dev: { launcher: "default", pipeline_kind: "design", pipeline_worktree: true, pipeline_contract: { artifact: true } },
    };
    await render();
    const editor = await openRole("dev");
    const toggle = [...editor.querySelectorAll("button")].find((button) => button.textContent?.includes(t("settings-collaborationroles.pipeline_defaults")));
    expect(toggle).toBeDefined();
    await act(async () => toggle!.click());
    const kind = selectByLabel(editor, t("settings-collaborationroles.pipeline_kind"))!;
    expect(kind.value).toBe("design");
    const worktree = editor.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-collaborationroles.pipeline_worktree")}"]`)!;
    expect(worktree.getAttribute("aria-checked")).toBe("true");
    await act(async () => {
      kind.value = "review";
      kind.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(worktree.disabled).toBe(true);
    const verdict = [...editor.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === t("role-pipeline.contract_verdict"))!;
    await act(async () => verdict.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="save-collaboration-role"]')!.click());
    await flush();
    expect(roleWrites.at(-1)).toMatchObject({
      pipeline_kind: "review",
      pipeline_contract: { artifact: true, verdict: true },
    });
    expect(roleWrites.at(-1)).not.toHaveProperty("pipeline_worktree");
  });

  it("shows the effective implement worktree and saves turning it off", async () => {
    enableRoles();
    additionalRoles = { dev: { launcher: "default" } };
    await render();
    const editor = await openRole("dev");
    const toggle = [...editor.querySelectorAll("button")].find((button) => button.textContent?.includes(t("settings-collaborationroles.pipeline_defaults")));
    await act(async () => toggle!.click());
    const worktree = editor.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-collaborationroles.pipeline_worktree")}"]`)!;
    expect(worktree.getAttribute("aria-checked")).toBe("true");
    expect(worktree.disabled).toBe(false);
    await act(async () => worktree.click());
    expect(worktree.getAttribute("aria-checked")).toBe("false");
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="save-collaboration-role"]')!.click());
    await flush();
    expect(roleWrites.at(-1)).toMatchObject({ pipeline_worktree: false });
  });

  it("shows an opted-out implement worktree as off and locks it for review", async () => {
    enableRoles();
    additionalRoles = { dev: { launcher: "default", pipeline_kind: "implement", pipeline_worktree: false } };
    await render();
    const editor = await openRole("dev");
    const toggle = [...editor.querySelectorAll("button")].find((button) => button.textContent?.includes(t("settings-collaborationroles.pipeline_defaults")));
    await act(async () => toggle!.click());
    const worktree = editor.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-collaborationroles.pipeline_worktree")}"]`)!;
    expect(worktree.getAttribute("aria-checked")).toBe("false");
    expect(worktree.disabled).toBe(false);
    const kind = selectByLabel(editor, t("settings-collaborationroles.pipeline_kind"))!;
    await act(async () => {
      kind.value = "review";
      kind.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(worktree.getAttribute("aria-checked")).toBe("false");
    expect(worktree.disabled).toBe(true);
  });

  it("keeps pace explicit when a multi-candidate role is saved unchanged", async () => {
    enableRoles();
    additionalRoles = {
      dev: { launcher: "default", candidates: [{ launcher: "default" }, { launcher: "codex" }] },
    };
    await render();
    await openRole("dev");
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="save-collaboration-role"]')!.click());
    await flush();
    expect(roleWrites.at(-1)).toMatchObject({
      candidate_policy: "pace", delegation_mode: "prefer", readonly: false,
    });
  });
});

describe("a purpose's model usage (#10498)", () => {
  it("shows the last 7 days' calls, tokens and failed calls, says what it counts, and shows nothing without calls", async () => {
    mode = "used";
    await render();
    const [mainRow, superviseRow, agentsRow] = rows();
    const line = mainRow.querySelector<HTMLElement>('[data-testid="purpose-usage"]')!;
    expect(line.textContent).toBe("Last 7 days: 1,234 calls · 5.64M tokens · 1% failed (12)");
    // 12 of 1,234 is under 2%: said, not shown in red (#20353)
    expect(line.querySelector('[data-testid="purpose-usage-failures"]')!.className).toBe("");
    expect(line.title).toContain("24.7M cache read");
    expect(line.title).toContain("cache reads are left out");
    expect(line.title).toContain("failed calls: 12");
    const clean = agentsRow.querySelector<HTMLElement>('[data-testid="purpose-usage"]')!;
    expect(clean.textContent).toBe("Last 7 days: 3 calls · 5.64M tokens");
    expect(clean.querySelector('[data-testid="purpose-usage-failures"]')).toBeNull();
    expect(superviseRow.querySelector('[data-testid="purpose-usage"]')).toBeNull();
  });
});
