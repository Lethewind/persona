// @vitest-environment jsdom
// Settings › Labs (#9877) through the generic configuration form: the terminal renderer module's choice kept in this
// browser (Standard as an explicit opt-out), the old WebGL switch shown as WebGL, a value from another version named and left until a
// choice replaces it, a browser that won't keep the choice saying the save is unconfirmed, and another tab's change.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches } from "../../core/module-switch";
import { t } from "../../i18n";
import { allTypes } from "../../lib/configuration/fixtures/shared";
import type { ConfigurationUpdate } from "../../lib/configuration/contract";
import { TERMINAL_LOCAL_OUTPUT_KEY, terminalLocalOutputEnabled } from "../../lib/labs";
import { chooseManager, MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { HEALTH_DASHBOARD_KEY } from "../../lib/labs-health-dashboard";
import { HEALTH_WORKSPACE_KEY } from "../../lib/labs-health-workspace";
import { resetRoster } from "../../lib/managers";
import { MODEL_ROLES_FEATURE } from "../../lib/model-profiles";
import { COLLABORATION_ROLES_SETTINGS_ANCHOR } from "../../lib/settings-href";
import { getState, reset as resetStore } from "../../lib/store";
import * as placementsClient from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import { ONLINE_MEETINGS, ONLINE_MEETINGS_REGION } from "../meetings/online-meetings-placements";
import { MEETING_AUTO_JOIN, MEETING_AUTO_JOIN_REGION } from "./integrations/meeting-auto-join-placements";
import { SEARCH_INDEX, searchSettings } from "./search";
import { LabsDialog, LabsSettings, type LabsModule } from "./Labs";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const KEY = "persona.terminal.webgl";
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  resetStore();
  resetRoster();
  resetManagerChoice();
  resetModulesForTest();
  forgetModuleSwitches();
  localStorage.clear();
});

const EXAMPLE_ROSTER = {
  default: "assistant",
  managers: [
    { id: "assistant", name: "Personal", online: true },
    { id: "example", name: "Example", online: true },
  ],
};

const settle = async () => {
  for (let i = 0; i < 4; i++) await act(async () => {});
};
const field = () => host.querySelector<HTMLElement>('[data-configuration-field="renderer"]')!;
const radios = () => [...field().querySelectorAll<HTMLButtonElement>('[role="radio"]')];
const chosen = () => radios().find((r) => r.getAttribute("aria-checked") === "true")?.textContent;
const render = async () => {
  act(() => root.render(<LabsSettings />));
  await settle();
};
const click = async (el: HTMLElement) => {
  act(() => el.click());
  await settle();
};

const detailsButton = (row: Element) =>
  row.querySelector<HTMLButtonElement>("[data-configuration-details] button")!;

describe("Settings › Labs", () => {
  it("places all experiments in the seven Settings categories with their original search targets", async () => {
    setRosterDefault("assistant");
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json({ manager: "assistant" }));
    await render();

    const categories = [...host.querySelectorAll<HTMLElement>('section[id^="labs-category-"]')];
    const cards = categories.map((category) =>
      [...category.querySelectorAll<HTMLElement>("[data-configuration]")].map((form) => form.dataset.configuration));
    expect(cards).toEqual([
      ["rpg_role_icons", "assistant-visual-answers", "assistant-readable-work-rows", "graph-narrow"],
      ["focused_directions", "sidebar-keep-place", "code-projects", "sidebar-derived-nav", "side-workspace", "todo-detail-layout", "task_detail_tabs", "verify-drawer"],
      ["assistant-timeline-highlights", "assistant-main-context-menu", "session-insights", "selection-menu", "selection-autofocus"],
      ["kb-topic-tree"],
      ["assistant-collaboration-workspace", "assistant-covered-by-task", "review-report"],
      ["assistant-agents-highlights", "terminal", "terminal-local-output"],
      ["meeting-auto-join", "online-meetings", "health-main-chat", "health-workspace", "health-dashboard", "assistant-health-strength-atlas"],
    ]);
    expect(host.querySelectorAll("[data-configuration]")).toHaveLength(30);
    expect(host.querySelectorAll("[data-configuration] h2")).toHaveLength(0);
    expect([...host.querySelectorAll("[data-configuration] h3")].map((heading) => heading.textContent)).toEqual([
      t("settings-labs.visual_answers_group"),
      t("settings-labs.collaboration_workspace_title"),
    ]);

    for (const { anchor } of SEARCH_INDEX.filter(({ tab }) => tab === "labs")) {
      expect(host.querySelectorAll(`[data-settings-group="${anchor}"], [data-settings-row="${anchor}"], [id="${anchor}"]`), anchor).toHaveLength(1);
    }

    const disclosures = [...host.querySelectorAll<HTMLElement>("[data-configuration-details]")];
    // Phase 3B retired the leader-timeline lab card and the hide-leader-view-bar card (#35466), removing two disclosures.
    expect(disclosures).toHaveLength(34);
    expect(disclosures.every((item) => item.querySelector('button[aria-expanded="false"]'))).toBe(true);
    expect(host.querySelector("details, [data-configuration] dl")).toBeNull();
    act(() => disclosures.forEach((item) => item.querySelector("button")!.click()));
    for (const item of disclosures) {
      expect([...item.querySelectorAll("dt")].map((term) => term.textContent)).toEqual([
        t("settings-labs.scope"), t("settings-labs.activation"), t("settings-labs.rollback"),
      ]);
    }
  });

  it("retires the leader-timeline bar switch and the hide-leader-view-bar lab from UI and search (#35466)", async () => {
    setRosterDefault("assistant");
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json({ manager: "assistant" }));
    await render();

    // No cards or anchors for the retired top-bar controls.
    expect(host.querySelector('[data-settings-group="leader-timeline-lab"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="hide-leader-view-bar-lab"]')).toBeNull();
    expect(host.querySelector('[data-configuration="leader_timeline"]')).toBeNull();
    expect(host.querySelector('[data-configuration="hide_leader_view_bar"]')).toBeNull();
    for (const anchor of ["leader-timeline-lab", "hide-leader-view-bar-lab"]) {
      expect(SEARCH_INDEX.some((group) => group.anchor === anchor)).toBe(false);
    }
    // Search by the retired feature names surfaces no settings destination.
    for (const query of ["leader timeline", "hide leader view bar", "leader-timeline", "hide_leader_view_bar"]) {
      const { groups } = searchSettings(query);
      expect(groups.some((group) => /leader[-_ ]?timeline|hide[-_ ]?leader[-_ ]?view[-_ ]?bar/i.test(`${group.anchor} ${group.group ?? ""}`)), query).toBe(false);
    }
  });

  it("previews the default-off task tabs and reflects the saved selection", async () => {
    setRosterDefault("assistant");
    let task_detail_tabs: boolean | null = null;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      if (init?.method === "PUT") task_detail_tabs = JSON.parse(String(init.body)).task_detail_tabs;
      return Response.json({ manager: "assistant", task_detail_tabs });
    });
    await render();
    const lab = host.querySelector('[data-settings-group="task-detail-tabs-lab"]')!;
    const toggle = lab.querySelector<HTMLButtonElement>('[role="switch"]')!;
    const preview = () => lab.querySelector("[data-preview-value]")?.getAttribute("data-preview-value");
    expect(preview()).toBe("off");
    await click(toggle);
    expect(task_detail_tabs).toBe(true);
    expect(preview()).toBe("on");
    await click(toggle);
    expect(task_detail_tabs).toBe(false);
    expect(preview()).toBe("off");
  });

  it("switches the default assistant's ongoing Health conversation on and off", async () => {
    registerModule({ id: "health", title: () => "Health", description: () => "Health", load: async () => ({}) });
    setRosterDefault("assistant");
    let health_main_chat: boolean | null = null;
    const writes: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      if (init?.method === "PUT") {
        const patch = JSON.parse(String(init.body));
        writes.push(patch);
        health_main_chat = patch.health_main_chat;
      }
      return Response.json({ manager: "assistant", health_main_chat });
    });
    await render();
    const lab = host.querySelector('[data-settings-group="health-main-chat-lab"]')!;
    const toggle = () => lab.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    await click(detailsButton(lab));
    expect(lab.textContent).toContain(t("settings-labs.health_main_chat_rollback"));
    await click(toggle());
    expect(toggle().getAttribute("aria-checked")).toBe("true");
    await click(toggle());
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    expect(writes).toEqual([
      { health_main_chat: true, expected_ui_labs: { health_main_chat: null } },
      { health_main_chat: false, expected_ui_labs: { health_main_chat: true } },
    ]);
  });

  it("shows the ongoing Health switch as unavailable on an older assistant", async () => {
    registerModule({ id: "health", title: () => "Health", description: () => "Health", load: async () => ({}) });
    setRosterDefault("assistant");
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json({ manager: "assistant" }));
    await render();
    const lab = host.querySelector('[data-settings-group="health-main-chat-lab"]')!;
    expect(lab.textContent).toContain(t("settings-labs.health_main_chat_unsupported"));
    expect(lab.querySelector<HTMLButtonElement>('[role="switch"]')!.disabled).toBe(true);
  });

  it("previews and saves the Health layout as a browser-only opt-in", async () => {
    registerModule({ id: "health", title: () => "Health", description: () => "Health", load: async () => ({}) });
    await render();
    const lab = host.querySelector('[data-settings-group="health-workspace-lab"]')!;
    const toggle = () => lab.querySelector<HTMLButtonElement>('[role="switch"]')!;
    const preview = () => lab.querySelector('[data-settings-preview="health-workspace"]')!;
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    expect(preview().getAttribute("data-preview-value")).toBe("off");
    await click(detailsButton(lab));
    expect(lab.textContent).toContain(t("settings-labs.scope_browser"));
    expect(lab.textContent).toContain(t("settings-labs.health_workspace_activation"));
    expect(lab.textContent).toContain(t("settings-labs.health_workspace_rollback"));
    expect(localStorage.getItem(HEALTH_WORKSPACE_KEY)).toBeNull();

    await click(toggle());
    expect(localStorage.getItem(HEALTH_WORKSPACE_KEY)).toBe("1");
    expect(toggle().getAttribute("aria-checked")).toBe("true");
    expect(preview().getAttribute("data-preview-value")).toBe("on");
    expect(preview().querySelector('[aria-current="true"]')?.textContent).toContain(t("settings-labs.graph_preview_after"));

    await click(toggle());
    expect(localStorage.getItem(HEALTH_WORKSPACE_KEY)).toBeNull();
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    expect(preview().querySelector('[aria-current="true"]')?.textContent).toContain(t("settings-labs.graph_preview_before"));
  });

  it("previews the new Health dashboard and saves its choice independently of the workspace", async () => {
    registerModule({ id: "health", title: () => "Health", description: () => "Health", load: async () => ({}) });
    await render();
    const lab = host.querySelector('[data-settings-group="health-dashboard-lab"]')!;
    const toggle = () => lab.querySelector<HTMLButtonElement>('[role="switch"]')!;
    const preview = () => lab.querySelector('[data-settings-preview="health-dashboard"]')!;
    expect(toggle().disabled).toBe(true);
    expect(lab.textContent).toContain(t("settings-labs.health_dashboard_requires_workspace"));
    expect(localStorage.getItem(HEALTH_DASHBOARD_KEY)).toBeNull();
    const workspace = host.querySelector<HTMLButtonElement>('[data-settings-group="health-workspace-lab"] [role="switch"]')!;
    await click(workspace);
    expect(toggle().disabled).toBe(false);
    expect(preview().getAttribute("data-preview-value")).toBe("off");
    expect(preview().textContent?.split(t("settings-labs.health_dashboard_sample_sets"))).toHaveLength(3);
    await click(toggle());
    expect(toggle().getAttribute("aria-checked")).toBe("true");
    expect(preview().getAttribute("data-preview-value")).toBe("on");
    expect(localStorage.getItem(HEALTH_DASHBOARD_KEY)).toBe("1");
    await click(toggle());
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    expect(preview().getAttribute("data-preview-value")).toBe("off");
    expect(localStorage.getItem(HEALTH_DASHBOARD_KEY)).toBe("0");
    expect(localStorage.getItem(HEALTH_WORKSPACE_KEY)).toBe("1");
  });

  it("explains where Health has to be enabled when its layout trial is unavailable", async () => {
    await render();
    const lab = host.querySelector('[data-settings-group="health-workspace-lab"]')!;
    expect(lab.querySelector<HTMLButtonElement>('[role="switch"]')?.disabled).toBe(true);
    expect(lab.textContent).toContain(t("settings-labs.health_workspace_requires_health"));
  });

  it("keeps shipped module switches out of Labs and its dialog", async () => {
    registerModule({ id: "garden", title: () => "Garden", description: () => "A synthetic module", load: async () => ({}) });
    try {
      await render();
      expect(host.querySelector('[data-configuration="features"]')).toBeNull();
      await act(async () => root.render(<LabsDialog open onClose={() => {}} />));
      const terminal = document.querySelector('[data-labs-dialog] [data-configuration="terminal"]')!;
      expect(terminal.querySelector("h2")?.textContent).toBe(t("settings-labs.area_agents"));
      expect(terminal.querySelector("[data-group-title]")?.textContent).toBe(t("settings-labs.terminal_group"));
      expect(document.querySelector('[data-labs-dialog] [data-configuration="features"]')).toBeNull();
    } finally {
      resetModulesForTest();
    }
  });

  it("starts with the labs when the assistant has no feature channel, and shows the terminal renderer under Agents", async () => {
    await render();
    expect(host.querySelector("[data-feature-channel]")).toBeNull();
    expect(host.querySelector('[data-settings-group="labs"]')).not.toBeNull();
    expect(host.querySelector('#labs-category-agents [data-configuration="terminal"]')).not.toBeNull();
    expect(field().textContent).toContain(t("settings-labs.terminal_renderer"));
    expect(field().textContent).toContain(t("settings-labs.terminal_renderer_hint"));
  });

  it("opens and closes the terminal scope, activation and rollback without changing the choice", async () => {
    await render();
    const disclosure = detailsButton(field());
    expect(disclosure.getAttribute("aria-expanded")).toBe("false");
    expect(field().querySelector("dl")).toBeNull();
    await click(disclosure);
    expect(disclosure.getAttribute("aria-expanded")).toBe("true");
    expect([...field().querySelectorAll("dt")].map((d) => d.textContent)).toEqual([t("settings-labs.scope"), t("settings-labs.activation"), t("settings-labs.rollback")]);
    expect([...field().querySelectorAll("dd")].map((d) => d.textContent)).toEqual([
      t("settings-labs.scope_browser"),
      t("settings-labs.terminal_renderer_activation"),
      t("settings-labs.terminal_renderer_rollback"),
    ]);
    await click(disclosure);
    expect(disclosure.getAttribute("aria-expanded")).toBe("false");
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
    expect(localStorage.getItem(KEY)).toBeNull();
  });

  it("offers Standard and WebGL as one named choice, WebGL chosen with nothing saved", async () => {
    await render();
    expect(field().querySelector('[role="radiogroup"]')?.getAttribute("aria-label")).toBe(t("settings-labs.terminal_renderer"));
    expect(radios().map((r) => r.textContent)).toEqual([t("settings-labs.terminal_renderer_standard"), t("settings-labs.terminal_renderer_webgl")]);
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
  });

  it("saves Standard as an explicit opt-out and Reset restores the WebGL default", async () => {
    await render();
    await click(radios()[0]);
    expect(localStorage.getItem(KEY)).toBe("0");
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_standard"));
    expect(field().textContent).toContain(t("settings-configuration.saved"));
    const reset = [...field().querySelectorAll("button")].find((b) => b.textContent === t("settings-configuration.reset"))!;
    await click(reset);
    expect(localStorage.getItem(KEY)).toBeNull();
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
  });

  it("offers faster local terminal output as a default-off Desktop trial", async () => {
    await render();
    const row = host.querySelector('[data-settings-row="configuration-terminal-local-output-local_output"]')!;
    const label = t("settings-labs.terminal_local_output_title");
    const toggle = row.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${label}"]`)!;
    expect(row.textContent).toContain(t("settings-labs.terminal_local_output_hint"));
    await click(detailsButton(row));
    expect([...row.querySelectorAll("dd")].map((d) => d.textContent)).toEqual([
      t("settings-labs.terminal_local_output_scope"),
      t("settings-labs.terminal_local_output_activation"),
      t("settings-labs.terminal_local_output_rollback"),
    ]);
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    await click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    expect(terminalLocalOutputEnabled()).toBe(true);
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
    await click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(localStorage.getItem(TERMINAL_LOCAL_OUTPUT_KEY)).toBeNull();
  });

  it("keeps the sidebar conversation tree switch out of Labs", async () => {
    await render();
    expect(host.querySelector('[data-configuration="sidebar-main-tasks"]')).toBeNull();
  });

  it("shows WebGL for the WebGL switch saved before Labs", async () => {
    localStorage.setItem(KEY, "1");
    await render();
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
    expect(field().textContent).not.toContain(t("settings-labs.invalid"));
  });

  it("names a saved value it doesn't recognize, leaves it, and replaces it once a choice is made", async () => {
    localStorage.setItem(KEY, "webgl2");
    await render();
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
    expect(field().textContent).toContain(t("settings-labs.invalid"));
    expect(localStorage.getItem(KEY)).toBe("webgl2");
    await click(radios()[0]);
    expect(localStorage.getItem(KEY)).toBe("0");
    expect(field().textContent).not.toContain(t("settings-labs.invalid"));
  });

  it("says when the browser won't keep the choice, and shows what is still in effect", async () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("full", "QuotaExceededError");
    });
    await render();
    await click(radios()[0]);
    expect(field().querySelector('[role="alert"]')?.textContent).toBe(t("settings-labs.save_failed"));
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
    expect(field().querySelector("[aria-live]")?.textContent).not.toContain(t("settings-configuration.saved"));
  });

  it("says when the browser won't let it read what is saved", async () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("denied", "SecurityError");
    });
    await render();
    expect(field().textContent).toContain(t("settings-labs.unreadable"));
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_webgl"));
  });

  it("follows a choice made in another tab", async () => {
    await render();
    localStorage.setItem(KEY, "0");
    act(() => void window.dispatchEvent(new StorageEvent("storage", { key: KEY })));
    await settle();
    expect(chosen()).toBe(t("settings-labs.terminal_renderer_standard"));
  });

  it.each([false, true])("omits the graduated Integrations, todos_v2, and tasks_kernel cards when their flags are %s", async (enabled) => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (url.endsWith("/api/v1/assistant")) {
        return Response.json({
          manager: "example",
          integrations_v2: enabled,
          todos_v2: enabled,
          tasks_kernel: enabled,
          timeline_highlights: false,
        });
      }
      return new Response("{}", { status: 404 });
    });
    chooseManager("example");
    try {
      await render();
      expect(host.querySelector('[data-configuration-field="timeline_highlights"]')).not.toBeNull();
      expect(host.querySelector('[data-configuration-field="integrations_v2"]')).toBeNull();
      expect(host.querySelector('[data-configuration="assistant-todos-v2"]')).toBeNull();
      expect(host.querySelector('[data-configuration-field="todos_v2"]')).toBeNull();
      expect(host.querySelector('[data-configuration="assistant-tasks-kernel"]')).toBeNull();
      expect(host.querySelector('[data-configuration-field="tasks_kernel"]')).toBeNull();
      expect(host.querySelector('[data-tasks-kernel-modules]')).toBeNull();
      expect(host.querySelector('[data-todos-v2-attention-prefs]')).toBeNull();
      expect(fetchMock.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false);
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("keeps assistant trials read-only when an older manager omits their flags", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (url.endsWith("/api/v1/assistant")) {
        return new Response(JSON.stringify({ manager: "example" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response("{}", { status: 404 });
    });
    chooseManager("example");
    try {
      await render();
      for (const [field, hint] of [
        ["timeline_highlights", t("settings-labs.timeline_highlights_unsupported")],
        ["collaboration_roles", t("settings-labs.collaboration_roles_unsupported")],
        ["workspace_checkpoint_rewind", t("settings-labs.checkpoint_rewind_unsupported")],
        ["worktree_build_cache", t("settings-labs.worktree_build_cache_unsupported")],
        ["agents_highlights", t("settings-labs.agents_highlights_unsupported")],
      ]) {
        const row = host.querySelector<HTMLElement>(`[data-configuration-field="${field}"]`)!;
        expect(row.textContent).toContain(hint);
        const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
        expect(toggle.disabled).toBe(true);
        expect(toggle.getAttribute("aria-checked")).toBe("false");
      }
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("draws one combined orchestration card in place of the old roles and build-cache cards", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (url.endsWith("/api/v1/assistant")) {
        return Response.json({ manager: "example", collaboration_roles: false, workspace_checkpoint_rewind: false, worktree_build_cache: false });
      }
      return new Response("{}", { status: 404 });
    });
    chooseManager("example");
    try {
      await render();
      expect(host.querySelector('[data-configuration="assistant-collaboration-roles"]')).toBeNull();
      expect(host.querySelector('[data-configuration="assistant-worktree-build-cache"]')).toBeNull();
      const cards = host.querySelectorAll('[data-configuration="assistant-collaboration-workspace"]');
      expect(cards).toHaveLength(1);
      expect([...cards[0].querySelectorAll("[data-configuration-field]")].map((row) => row.getAttribute("data-configuration-field")))
        .toEqual(["collaboration_roles", "workspace_checkpoint_rewind", "worktree_build_cache"]);
      expect(cards[0].textContent).toContain(t("settings-labs.collaboration_workspace_intro"));
      expect(cards[0].querySelector("[data-collaboration-workspace-status]")?.textContent)
        .toBe(t("settings-labs.collaboration_workspace_status_off"));
      expect(cards[0].querySelector("[data-collaboration-roles-link]")).toBeNull();
      for (const field of ["collaboration_roles", "workspace_checkpoint_rewind", "worktree_build_cache"]) {
        const preview = cards[0].querySelector<HTMLElement>(`[data-settings-preview="${field}"]`)!;
        expect(preview, field).not.toBeNull();
        expect(preview.getAttribute("data-preview-value")).toBe("off");
        const before = preview.querySelector<HTMLElement>('[data-preview-option="before"]')!;
        const after = preview.querySelector<HTMLElement>('[data-preview-option="after"]')!;
        expect(before.getAttribute("aria-current")).toBe("true");
        expect(before.className).toContain("ring-1");
        expect(before.className).toContain("ring-accent");
        expect(after.getAttribute("aria-current")).toBeNull();
        expect(after.className).toContain("border-line");
      }
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("writes each orchestration switch on its own with that field's expected value", async () => {
    const values: Record<string, boolean> = { collaboration_roles: false, workspace_checkpoint_rewind: false, worktree_build_cache: false };
    const writes: Record<string, unknown>[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        writes.push(body);
        expect(new Headers(init.headers).get(MANAGER_HEADER)).toBe("example");
        for (const key of Object.keys(values)) if (typeof body[key] === "boolean") values[key] = body[key] as boolean;
      }
      return Response.json({ manager: "example", ...values });
    });
    chooseManager("example");
    try {
      await render();
      const workspace = () => host.querySelector<HTMLElement>('[data-configuration="assistant-collaboration-workspace"]')!;
      const toggle = (field: string) => workspace().querySelector<HTMLButtonElement>(`[data-configuration-field="${field}"] [role="switch"]`)!;
      const status = () => workspace().querySelector("[data-collaboration-workspace-status]")?.textContent;
      const preview = (field: string) => workspace().querySelector<HTMLElement>(`[data-settings-preview="${field}"]`)!;
      const previewValue = (field: string) => preview(field).getAttribute("data-preview-value");
      const currentOption = (field: string) => preview(field).querySelector<HTMLElement>('[aria-current="true"]')?.getAttribute("data-preview-option");
      expect(toggle("collaboration_roles").getAttribute("aria-checked")).toBe("false");
      expect(toggle("workspace_checkpoint_rewind").getAttribute("aria-checked")).toBe("false");
      expect(toggle("worktree_build_cache").getAttribute("aria-checked")).toBe("false");

      await click(toggle("collaboration_roles"));
      expect(status()).toBe(t("settings-labs.collaboration_workspace_status", { count: 1, total: 3 }));
      expect(previewValue("collaboration_roles")).toBe("on");
      expect(previewValue("workspace_checkpoint_rewind")).toBe("off");
      expect(previewValue("worktree_build_cache")).toBe("off");
      expect(currentOption("collaboration_roles")).toBe("after");
      expect(currentOption("workspace_checkpoint_rewind")).toBe("before");
      await click(toggle("workspace_checkpoint_rewind"));
      expect(status()).toBe(t("settings-labs.collaboration_workspace_status", { count: 2, total: 3 }));
      expect(previewValue("collaboration_roles")).toBe("on");
      expect(previewValue("workspace_checkpoint_rewind")).toBe("on");
      expect(previewValue("worktree_build_cache")).toBe("off");
      expect(currentOption("workspace_checkpoint_rewind")).toBe("after");
      await click(toggle("worktree_build_cache"));
      expect(status()).toBe(t("settings-labs.collaboration_workspace_status", { count: 3, total: 3 }));
      expect(previewValue("worktree_build_cache")).toBe("on");
      expect(currentOption("worktree_build_cache")).toBe("after");
      expect(writes).toEqual([
        { collaboration_roles: true, expected_collaboration_roles: false },
        { workspace_checkpoint_rewind: true, expected_workspace_checkpoint_rewind: false },
        { worktree_build_cache: true, expected_worktree_build_cache: false },
      ]);
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("turns all three on and off as one atomic compare-and-swap update", async () => {
    const values: Record<string, boolean> = { collaboration_roles: false, workspace_checkpoint_rewind: false, worktree_build_cache: false };
    const writes: Record<string, unknown>[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        writes.push(body);
        for (const key of Object.keys(values)) if (typeof body[key] === "boolean") values[key] = body[key] as boolean;
      }
      return Response.json({ manager: "example", ...values });
    });
    chooseManager("example");
    try {
      await render();
      const workspace = () => host.querySelector<HTMLElement>('[data-configuration="assistant-collaboration-workspace"]')!;
      const status = () => workspace().querySelector("[data-collaboration-workspace-status]")?.textContent;
      const enable = workspace().querySelector<HTMLButtonElement>("[data-collaboration-workspace-enable]")!;
      const disable = workspace().querySelector<HTMLButtonElement>("[data-collaboration-workspace-disable]")!;
      const previewValues = () => ["collaboration_roles", "workspace_checkpoint_rewind", "worktree_build_cache"]
        .map((field) => workspace().querySelector(`[data-settings-preview="${field}"]`)?.getAttribute("data-preview-value"));
      expect(disable.disabled).toBe(true);
      await click(enable);
      expect(status()).toBe(t("settings-labs.collaboration_workspace_status", { count: 3, total: 3 }));
      expect(previewValues()).toEqual(["on", "on", "on"]);
      expect(enable.disabled).toBe(true);
      await click(disable);
      expect(status()).toBe(t("settings-labs.collaboration_workspace_status_off"));
      expect(previewValues()).toEqual(["off", "off", "off"]);
      expect(writes).toEqual([
        {
          collaboration_roles: true, expected_collaboration_roles: false,
          workspace_checkpoint_rewind: true, expected_workspace_checkpoint_rewind: false,
          worktree_build_cache: true, expected_worktree_build_cache: false,
        },
        {
          collaboration_roles: false, expected_collaboration_roles: true,
          workspace_checkpoint_rewind: false, expected_workspace_checkpoint_rewind: true,
          worktree_build_cache: false, expected_worktree_build_cache: true,
        },
      ]);
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("shows all three previews and the summary at their target while a shortcut write is still on the way", async () => {
    let resolvePut!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { resolvePut = resolve; });
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") return pending;
      return Response.json({ manager: "example", collaboration_roles: false, workspace_checkpoint_rewind: false, worktree_build_cache: false });
    });
    chooseManager("example");
    try {
      await render();
      const workspace = () => host.querySelector<HTMLElement>('[data-configuration="assistant-collaboration-workspace"]')!;
      const previewValue = (field: string) => workspace().querySelector(`[data-settings-preview="${field}"]`)?.getAttribute("data-preview-value");
      const enable = workspace().querySelector<HTMLButtonElement>("[data-collaboration-workspace-enable]")!;
      act(() => enable.click());
      expect(workspace().querySelector("[data-collaboration-workspace-status]")?.textContent)
        .toBe(t("settings-labs.collaboration_workspace_status", { count: 3, total: 3 }));
      expect(["collaboration_roles", "workspace_checkpoint_rewind", "worktree_build_cache"].map(previewValue))
        .toEqual(["on", "on", "on"]);
      expect(enable.disabled).toBe(true);
      await act(async () => {
        resolvePut(Response.json({ manager: "example", collaboration_roles: true, workspace_checkpoint_rewind: true, worktree_build_cache: true }));
      });
      await settle();
      expect(["collaboration_roles", "workspace_checkpoint_rewind", "worktree_build_cache"].map(previewValue))
        .toEqual(["on", "on", "on"]);
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("leaves a switch an older manager omits read-only and out of the group shortcuts", async () => {
    const values: Record<string, boolean> = { collaboration_roles: false, workspace_checkpoint_rewind: false };
    const writes: Record<string, unknown>[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        writes.push(body);
        for (const key of Object.keys(values)) if (typeof body[key] === "boolean") values[key] = body[key] as boolean;
      }
      return Response.json({ manager: "example", ...values });
    });
    chooseManager("example");
    try {
      await render();
      const workspace = () => host.querySelector<HTMLElement>('[data-configuration="assistant-collaboration-workspace"]')!;
      const cache = workspace().querySelector<HTMLElement>('[data-configuration-field="worktree_build_cache"]')!;
      expect(cache.textContent).toContain(t("settings-labs.worktree_build_cache_unsupported"));
      expect(cache.querySelector<HTMLButtonElement>('[role="switch"]')?.disabled).toBe(true);
      const enable = workspace().querySelector<HTMLButtonElement>("[data-collaboration-workspace-enable]")!;
      expect(enable.textContent).toContain(t("settings-labs.collaboration_workspace_enable_all"));
      await click(enable);
      expect(workspace().querySelector("[data-collaboration-workspace-status]")?.textContent)
        .toBe(t("settings-labs.collaboration_workspace_status", { count: 2, total: 2 }));
      expect(writes).toEqual([{
        collaboration_roles: true, expected_collaboration_roles: false,
        workspace_checkpoint_rewind: true, expected_workspace_checkpoint_rewind: false,
      }]);
      await click(workspace().querySelector<HTMLButtonElement>('[data-configuration-field="collaboration_roles"] [role="switch"]')!);
      expect(workspace().querySelector("[data-collaboration-workspace-status]")?.textContent)
        .toBe(t("settings-labs.collaboration_workspace_status", { count: 1, total: 2 }));
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("offers the collaboration roles card only while roles are on, through the standard Models route", async () => {
    let roles = true;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") roles = JSON.parse(String(init.body ?? "{}")).collaboration_roles === true;
      return Response.json({ manager: "example", collaboration_roles: roles, workspace_checkpoint_rewind: false, worktree_build_cache: false });
    });
    history.replaceState(null, "", "/");
    chooseManager("example");
    await settle();
    Object.assign(getState(), {
      features: [MODEL_ROLES_FEATURE],
      labsSeen: undefined,
      assistant: { manager: "example", machine_id: "example", conversations: [], collaboration_roles: true },
    });
    try {
      await render();
      const workspace = () => host.querySelector<HTMLElement>('[data-configuration="assistant-collaboration-workspace"]')!;
      const link = () => workspace().querySelector<HTMLAnchorElement>("[data-collaboration-roles-link]");
      expect(link()?.getAttribute("href"))
        .toBe(`/settings?tab=models&manager=example&view=uses#${COLLABORATION_ROLES_SETTINGS_ANCHOR}`);
      expect(link()?.textContent).toContain(t("settings-labs.collaboration_workspace_manage_roles"));
      await click(workspace().querySelector<HTMLButtonElement>('[data-configuration-field="collaboration_roles"] [role="switch"]')!);
      expect(link()).toBeNull();
    } finally {
      act(() => chooseManager(null));
    }
  });

  it.each([
    ["the hub does not offer model roles", [], true, "example", false],
    ["the feature is offered for the selected assistant", [MODEL_ROLES_FEATURE], true, "example", true],
    ["the store assistant has roles off", [MODEL_ROLES_FEATURE], false, "example", false],
    ["the store assistant belongs to another manager", [MODEL_ROLES_FEATURE], true, "other", false],
  ] as const)("gates the collaboration roles link when %s", async (_case, features, collaborationRoles, assistantManager, shown) => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (url.endsWith("/api/v1/assistant")) {
        return Response.json({ manager: "example", collaboration_roles: true, workspace_checkpoint_rewind: false, worktree_build_cache: false });
      }
      return new Response("{}", { status: 404 });
    });
    chooseManager("example");
    await settle();
    Object.assign(getState(), {
      features: [...features],
      labsSeen: undefined,
      assistant: { manager: assistantManager, machine_id: "example", conversations: [], collaboration_roles: collaborationRoles },
    });
    try {
      await render();
      const link = host.querySelector<HTMLAnchorElement>("[data-collaboration-roles-link]");
      if (shown) {
        expect(link?.getAttribute("href"))
          .toBe(`/settings?tab=models&manager=example&view=uses#${COLLABORATION_ROLES_SETTINGS_ANCHOR}`);
      } else {
        expect(link).toBeNull();
      }
    } finally {
      act(() => chooseManager(null));
    }
  });

  it.each([
    ["timeline_highlights", "assistant-timeline-highlights"],
  ])("mounts the assistant-scoped %s toggle and persists compare-and-swap updates", async (field, id) => {
    let enabled = false;
    const writes: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        writes.push(body);
        expect(new Headers(init.headers).get(MANAGER_HEADER)).toBe("example");
        enabled = body[field] === true;
      }
      return Response.json({ manager: "example", todos_v2: false, integrations_v2: true, [field]: enabled });
    });
    chooseManager("example");
    try {
      await render();
      const form = host.querySelector<HTMLElement>(`[data-configuration="${id}"]`)!;
      expect(form).not.toBeNull();
      const row = form.querySelector<HTMLElement>(`[data-configuration-field="${field}"]`)!;
      expect(row.textContent).toContain(t(`settings-labs.${field}_title`));
      expect(row.textContent).toContain(t(`settings-labs.${field}_hint`));
      await click(detailsButton(row));
      expect([...row.querySelectorAll("dd")].map((d) => d.textContent)).toEqual([
        t(`settings-labs.${field}_scope`),
        t(`settings-labs.${field}_activation`),
        t(`settings-labs.${field}_rollback`),
      ]);
      const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      await click(toggle);
      expect(toggle.getAttribute("aria-checked")).toBe("true");
      expect(row.textContent).toContain(t(`settings-labs.${field}_saved`));
      await click(toggle);
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      expect(writes).toEqual([
        { [field]: true, [`expected_${field}`]: false },
        { [field]: false, [`expected_${field}`]: true },
      ]);
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("keeps the strength trial off until the default assistant accepts an explicit change", async () => {
    let enabled = false;
    const writes: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json({ ...EXAMPLE_ROSTER, default: "example" });
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      if (manager !== "example") return Response.json({ manager });
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body));
        writes.push(body);
        enabled = body.health_strength_atlas;
      }
      return Response.json({ manager, health_strength_atlas: enabled });
    });
    setRosterDefault("example");
    chooseManager("assistant");
    await render();
    const row = host.querySelector<HTMLElement>('[data-configuration-field="health_strength_atlas"]')!;
    await click(detailsButton(row));
    expect([...row.querySelectorAll("dd")].map((detail) => detail.textContent)).toEqual([
      t("settings-labs.health_strength_atlas_scope"),
      t("settings-labs.health_strength_atlas_activation"),
      t("settings-labs.health_strength_atlas_rollback"),
    ]);
    const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    await click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    await click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(writes).toEqual([
      { health_strength_atlas: true, expected_health_strength_atlas: false },
      { health_strength_atlas: false, expected_health_strength_atlas: true },
    ]);
  });

  it("previews focused directions and keeps the switch local on an older manager", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      if (String(input).endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      return Response.json({ manager: "example" });
    });
    chooseManager("example");
    await render();
    const row = host.querySelector<HTMLElement>('[data-configuration-field="focused_directions"]')!;
    const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
    const current = () => row.querySelector('[data-settings-preview] [aria-current="true"]')?.textContent;
    await click(detailsButton(row));
    expect(row.textContent).toContain(t("settings-labs.scope_browser"));
    expect(current()).toContain(t("settings-labs.graph_preview_before"));
    await click(toggle);
    expect(current()).toContain(t("settings-labs.graph_preview_after"));
    expect(localStorage.getItem("persona.labs.focused_directions")).toBe("1");
    await click(toggle);
    expect(localStorage.getItem("persona.labs.focused_directions")).toBeNull();
    expect(fetchMock.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false);
  });

  it("shows the Agents Highlights tab off by default and toggles it with expected_agents_highlights", async () => {
    let enabled = false;
    const writes: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { agents_highlights: boolean };
        writes.push(body);
        expect(new Headers(init.headers).get(MANAGER_HEADER)).toBe("example");
        enabled = body.agents_highlights;
      }
      return Response.json({ manager: "example", agents_highlights: enabled });
    });
    chooseManager("example");
    try {
      await render();
      const row = host.querySelector<HTMLElement>('[data-configuration-field="agents_highlights"]')!;
      expect(row.textContent).toContain(t("settings-labs.agents_highlights_title"));
      expect(row.textContent).toContain(t("settings-labs.agents_highlights_hint"));
      const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      await click(toggle);
      expect(toggle.getAttribute("aria-checked")).toBe("true");
      await click(toggle);
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      expect(writes).toEqual([
        { agents_highlights: true, expected_agents_highlights: false },
        { agents_highlights: false, expected_agents_highlights: true },
      ]);
    } finally {
      act(() => chooseManager(null));
    }
  });

  it("syncs sidebar_derived_nav with the selected assistant when supported and reacts to assistant_settings", async () => {
    let enabled = false;
    const writes: unknown[] = [];
    localStorage.setItem("persona.labs.sidebar_derived_nav", "1");
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { sidebar_derived_nav: boolean };
        writes.push(body);
        expect(new Headers(init.headers).get(MANAGER_HEADER)).toBe("example");
        enabled = body.sidebar_derived_nav;
      }
      return Response.json({ manager: "example", sidebar_derived_nav: enabled });
    });
    chooseManager("example");
    try {
      await render();
      const row = host.querySelector<HTMLElement>('[data-configuration-field="derived_nav"]')!;
      expect(row.textContent).toContain(t("settings-labs.sidebar_derived_nav_title"));
      const preview = () => row.querySelector<HTMLElement>('[data-settings-preview="sidebar-derived-nav"]')!;
      expect(preview().getAttribute("data-preview-value")).toBe("off");
      expect(preview().querySelector('[data-preview-side="current"]')?.getAttribute("data-preview-option")).toBe("before");
      expect(preview().textContent).toContain(t("sidebar.camp_chats"));
      expect(preview().textContent).toContain(t("sidebar.camp_dispatched"));
      expect(preview().textContent).toContain(t("sidebar.camp_local"));
      await click(detailsButton(row));
      expect([...row.querySelectorAll("dd")].map((d) => d.textContent)).toEqual([
        t("settings-labs.sidebar_derived_nav_scope"),
        t("settings-labs.sidebar_derived_nav_activation"),
        t("settings-labs.sidebar_derived_nav_rollback"),
      ]);
      const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      await click(toggle);
      expect(toggle.getAttribute("aria-checked")).toBe("true");
      expect(preview().getAttribute("data-preview-value")).toBe("on");
      expect(preview().querySelector('[data-preview-side="current"]')?.getAttribute("data-preview-option")).toBe("after");
      expect(row.textContent).toContain(t("settings-labs.sidebar_derived_nav_saved"));
      expect(localStorage.getItem("persona.labs.sidebar_derived_nav")).toBeNull();
      await click(toggle);
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      expect(preview().getAttribute("data-preview-value")).toBe("off");
      expect(writes).toEqual([
        { sidebar_derived_nav: true, expected_sidebar_derived_nav: false },
        { sidebar_derived_nav: false, expected_sidebar_derived_nav: true },
      ]);
    } finally {
      act(() => chooseManager(null));
      localStorage.removeItem("persona.labs.sidebar_derived_nav");
    }
  });

  it("shows the sidebar_derived_nav preview at the pending choice before the save completes", async () => {
    let resolvePut!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { resolvePut = resolve; });
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (!url.endsWith("/api/v1/assistant")) return new Response("{}", { status: 404 });
      if (init?.method === "PUT") return pending;
      return Response.json({ manager: "example", sidebar_derived_nav: false });
    });
    chooseManager("example");
    try {
      await render();
      const row = host.querySelector<HTMLElement>('[data-configuration-field="derived_nav"]')!;
      const preview = () => row.querySelector<HTMLElement>('[data-settings-preview="sidebar-derived-nav"]')!;
      expect(preview().getAttribute("data-preview-value")).toBe("off");
      const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
      act(() => toggle.click());
      expect(preview().getAttribute("data-preview-value")).toBe("on");
      expect(preview().querySelector('[data-preview-side="current"]')?.getAttribute("data-preview-option")).toBe("after");
      await act(async () => {
        resolvePut(Response.json({ manager: "example", sidebar_derived_nav: true }));
      });
      await settle();
      expect(preview().getAttribute("data-preview-value")).toBe("on");
    } finally {
      act(() => chooseManager(null));
      localStorage.removeItem("persona.labs.sidebar_derived_nav");
    }
  });

  it("falls back to browser localStorage for sidebar_derived_nav when an older manager omits it", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(EXAMPLE_ROSTER);
      if (url.endsWith("/api/v1/assistant")) return Response.json({ manager: "example" });
      return new Response("{}", { status: 404 });
    });
    chooseManager("example");
    try {
      await render();
      const row = host.querySelector<HTMLElement>('[data-configuration-field="derived_nav"]')!;
      await click(detailsButton(row));
      expect([...row.querySelectorAll("dd")].map((d) => d.textContent)).toEqual([
        t("settings-labs.scope_browser"),
        t("settings-labs.sidebar_derived_nav_activation"),
        t("settings-labs.sidebar_derived_nav_rollback"),
      ]);
      const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      await click(toggle);
      expect(toggle.getAttribute("aria-checked")).toBe("true");
      expect(localStorage.getItem("persona.labs.sidebar_derived_nav")).toBe("1");
    } finally {
      act(() => chooseManager(null));
      localStorage.removeItem("persona.labs.sidebar_derived_nav");
    }
  });

  it("shows the Feishu bot's auto-join rules only through their own hidden placement", async () => {
    const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };
    const region_id = uIPlacementRegionID(MEETING_AUTO_JOIN_REGION);
    const id = uIPlacementID(MEETING_AUTO_JOIN);
    const baseline = [{ scope: uIPlacementScope("global"), region_id, entries: [{ id, visibility: "hidden" as const, binding: { hosts: ["web"] } }] }];
    let snapshot: placementsClient.PublicPlacements = {
      layout: { owner, revision: uIPlacementRevision("rev-1"), baseline: [], overrides: [] },
      recommendation: { digest: "digest-rules", baseline },
    };
    const listeners = new Set<() => void>();
    vi.spyOn(placementsClient, "publicPlacementsSnapshot").mockImplementation(() => snapshot);
    vi.spyOn(placementsClient, "publicPlacementsReadOnly").mockReturnValue(undefined);
    vi.spyOn(placementsClient, "subscribePublicUIPlacements").mockImplementation((fn) => {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    });
    const patch = vi.spyOn(placementsClient, "patchPublicUIPlacements").mockImplementation(async ({ operations }) => {
      const op = operations.find((o) => o.op === "set_visibility");
      const visibility = op && op.op === "set_visibility" ? op.visibility : "hidden";
      const revision = uIPlacementRevision(visibility === "pinned" ? "rev-2" : "rev-3");
      snapshot = {
        ...snapshot,
        layout: { ...snapshot.layout, revision, baseline, overrides: [{ scope: uIPlacementScope("web:regular"), region_id, entries: [{ id, visibility }] }] },
      };
      listeners.forEach((fn) => fn());
      return { status: "saved", revision };
    });
    setRosterDefault("assistant");
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json({ manager: "assistant" }));
    await render();

    const lab = host.querySelector<HTMLElement>('[data-settings-group="meeting-auto-join-lab"]')!;
    const toggle = () => lab.querySelector<HTMLButtonElement>('[role="switch"]')!;
    // off on a fresh install and after an upgrade: the rules' settings start hidden
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    await click(toggle());
    expect(patch.mock.calls[0][0].operations).toEqual([
      {
        op: "adopt_recommendation",
        revision: uIPlacementRevision("rev-1"),
        recommendation_digest: "digest-rules",
        confirmed: [{ target: { region_id, id }, leaf: "binding" }],
      },
      { op: "set_visibility", target: { region_id, id }, visibility: "pinned" },
    ]);
    expect(toggle().getAttribute("aria-checked")).toBe("true");
    expect(localStorage.length).toBe(0);
    await click(toggle());
    expect(patch.mock.calls[1][0].operations).toEqual([{ op: "set_visibility", target: { region_id, id }, visibility: "hidden" }]);
    expect(toggle().getAttribute("aria-checked")).toBe("false");

    // a Persona server whose catalog has no such entry: the switch is off and says why
    snapshot = { layout: { owner, revision: uIPlacementRevision("rev-old"), baseline: [], overrides: [] }, recommendation: { digest: "old", baseline: [] } };
    await act(async () => { listeners.forEach((fn) => fn()); });
    await settle();
    expect(toggle().disabled).toBe(true);
    expect(lab.textContent).toContain(t("settings-labs.meeting_auto_join_unsupported"));
  });

  it("turns the Meetings page's Online meetings card on and off through its own hidden placement", async () => {
    const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };
    const region_id = uIPlacementRegionID(ONLINE_MEETINGS_REGION);
    const id = uIPlacementID(ONLINE_MEETINGS);
    const baseline = [{ scope: uIPlacementScope("global"), region_id, entries: [{ id, visibility: "hidden" as const, binding: { hosts: ["web"] } }] }];
    let snapshot: placementsClient.PublicPlacements = {
      layout: { owner, revision: uIPlacementRevision("rev-1"), baseline: [], overrides: [] },
      recommendation: { digest: "digest-meetings", baseline },
    };
    const listeners = new Set<() => void>();
    vi.spyOn(placementsClient, "publicPlacementsSnapshot").mockImplementation(() => snapshot);
    vi.spyOn(placementsClient, "publicPlacementsReadOnly").mockReturnValue(undefined);
    vi.spyOn(placementsClient, "subscribePublicUIPlacements").mockImplementation((fn) => {
      listeners.add(fn);
      return () => { listeners.delete(fn); };
    });
    const patch = vi.spyOn(placementsClient, "patchPublicUIPlacements").mockImplementation(async ({ operations }) => {
      const op = operations.find((o) => o.op === "set_visibility");
      const visibility = op && op.op === "set_visibility" ? op.visibility : "hidden";
      const revision = uIPlacementRevision(visibility === "pinned" ? "rev-2" : "rev-3");
      snapshot = {
        ...snapshot,
        layout: { ...snapshot.layout, revision, baseline, overrides: [{ scope: uIPlacementScope("web:regular"), region_id, entries: [{ id, visibility }] }] },
      };
      listeners.forEach((fn) => fn());
      return { status: "saved", revision };
    });
    setRosterDefault("assistant");
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json({ manager: "assistant" }));
    await render();

    const lab = host.querySelector<HTMLElement>('[data-settings-group="online-meetings-lab"]')!;
    const toggle = () => lab.querySelector<HTMLButtonElement>('[role="switch"]')!;
    // off on a fresh install and after an upgrade: the card starts hidden
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    await click(toggle());
    expect(patch.mock.calls[0][0].operations).toEqual([
      {
        op: "adopt_recommendation",
        revision: uIPlacementRevision("rev-1"),
        recommendation_digest: "digest-meetings",
        confirmed: [{ target: { region_id, id }, leaf: "binding" }],
      },
      { op: "set_visibility", target: { region_id, id }, visibility: "pinned" },
    ]);
    expect(toggle().getAttribute("aria-checked")).toBe("true");
    expect(localStorage.length).toBe(0);
    await click(toggle());
    expect(patch.mock.calls[1][0].operations).toEqual([{ op: "set_visibility", target: { region_id, id }, visibility: "hidden" }]);
    expect(toggle().getAttribute("aria-checked")).toBe("false");

    // a Persona server whose catalog has no such card: the switch is off and says why
    snapshot = { layout: { owner, revision: uIPlacementRevision("rev-old"), baseline: [], overrides: [] }, recommendation: { digest: "old", baseline: [] } };
    await act(async () => { listeners.forEach((fn) => fn()); });
    await settle();
    expect(toggle().disabled).toBe(true);
    expect(lab.textContent).toContain(t("settings-labs.online_meetings_unsupported"));
  });
});

describe.each(["settings", "feature dialog"])("experiment guidance from %s", (entry) => {
  it("shows notes, asks only for the trial and reports its timing after saving", async () => {
    const update = vi.fn(async (u: ConfigurationUpdate) => ({
      ...allTypes, revision: "next", values: { ...allTypes.values, ...u.changes },
    }));
    const module: LabsModule = {
      source: { key: "example", read: async () => allTypes, update },
      guidance: {
        notes: [{ kind: "info", text: "Try different layouts." }, { kind: "info", text: " " }],
        fields: { compact: {
          notes: [{ kind: "warning", text: "Cards show less detail." }],
          rules: [{
            when: { action: "change", to: true },
            confirm: { title: "Use compact cards?", body: "Cards will show a shorter preview.", scope: "This browser", impact: "Shorter previews", activation: "New views", confirmLabel: "Save compact layout" },
            afterSave: "Saved. New views will use compact cards.",
          }],
        } },
      },
    };
    const outerClose = vi.fn();
    await act(async () => root.render(entry === "settings" ? <LabsSettings modules={[module]} /> : <LabsDialog modules={[module]} open onClose={outerClose} />));
    const form = document.querySelector<HTMLElement>('[data-configuration="example-preferences"]')!;
    const row = form.querySelector<HTMLElement>('[data-configuration-field="compact"]')!;
    expect(form.textContent?.split("Try different layouts.")).toHaveLength(2);
    expect(row.textContent).toContain("Cards show less detail.");
    const toggle = row.querySelector<HTMLButtonElement>('[role="switch"]')!;
    toggle.focus();
    const dialog = () => [...document.querySelectorAll<HTMLElement>('[role="dialog"]')].find(d => d.querySelector("h2")?.textContent === "Use compact cards?")!;
    await click(toggle);
    const modal = dialog();
    expect(document.activeElement).toBe(modal);
    expect(document.getElementById(modal.getAttribute("aria-describedby")!)?.textContent).toBe("Cards will show a shorter preview.");
    expect(update).not.toHaveBeenCalled();
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(dialog()).toBeUndefined();
    expect(document.activeElement).toBe(toggle);
    expect(outerClose).not.toHaveBeenCalled();
    await click(toggle);
    const submit = [...dialog().querySelectorAll("button")].find(b => b.textContent === "Save compact layout")!;
    await click(submit);
    expect(update).toHaveBeenCalledTimes(1);
    expect(row.querySelector("[aria-live]")?.textContent).toBe("Saved. New views will use compact cards.");
    await click(toggle);
    expect(dialog()).toBeUndefined();
    expect(update).toHaveBeenCalledTimes(2);
    expect(row.querySelector("[aria-live]")?.textContent).toBe(t("settings-configuration.saved"));
  });
});
