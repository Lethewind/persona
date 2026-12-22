// @vitest-environment jsdom
// Settings v2 polished ModelsPageV2 & AgentsPage (Refs #23508):
// - ModelsPageV2: sub-view switching, purpose/translation/agent jumps, consolidated Context Compaction card
// - AgentsPage: frequency-ordered consolidated cards (without duplicate Repositories), single tabbed CLI Engines
//   card (preserving #settings-* deep links without duplicate "Machines" TOC entries), 1:1 right-rail TOC.
import { act, Suspense, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false, reduced: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query === "(prefers-reduced-motion: reduce)") return mediaState.reduced;
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n } from "../../i18n";
import { clearExecutionCatalogCache } from "../../lib/execution";
import { loadPages } from "../../lib/lazy-page";
import { writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset } from "../../lib/store";
import { AgentsPage } from "./AgentsPage";
import { Group } from "../settings/SettingsParts";
import { ModelsPageV2 } from "./ModelsPageV2";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) => {
  const payload = body && typeof body === "object" && !Array.isArray(body) && "sort_by_activity" in body && !("configured" in body)
    ? { ...body, configured: true }
    : body;
  return new Response(JSON.stringify(payload), { status, headers: { "Content-Type": "application/json" } });
};

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

async function expandGroup(anchor: string) {
  const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
  const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
  expect(toggle).not.toBeNull();
  if (toggle.getAttribute("aria-expanded") === "false") {
    await act(async () => toggle.click());
    await flush();
  }
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  expect(group.querySelector(".rounded-card")!.closest("[inert]")).toBeNull();
}

function installMockObservers(scrollerWidth = 1052) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

function stubApiFetch(opts?: {
  includeCompaction?: boolean;
  failAgentsDisplay?: boolean;
  failEngine?: boolean;
}) {
  const includeCompaction = opts?.includeCompaction ?? true;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/execution/catalog")) {
        return json({
          runtimes: [{ runtime: "claude", protocols: ["anthropic_messages"], efforts: ["medium", "high"], live_switch: ["model"] }],
          channels: [],
          machines: [{ machine: "m1", name: "Mac Studio", online: true, runtimes: ["claude"] }],
        });
      }
      if (url.includes("/execution/channels")) {
        return json({ revision: 1, channels: [], rollbacks: [] });
      }
      if (url.includes("/execution/health")) {
        return json({ records: [] });
      }
      if (url.includes("/execution/discovered")) {
        return json({ version: 1, tools: [], machines: [], entries: [] });
      }
      if (url.includes("/launchers")) {
        return json({ launchers: [], sync: [] });
      }
      if (url.includes("/model-config")) {
        return json({
          providers: [{ id: "anthropic", name: "Anthropic", agent: "claude", kind: "api" }],
          purposes: [
            { id: "assistant", name: "Assistant", category: "assistant", effective: { provider: "anthropic", model: "claude-sonnet-4-5" }, override: {} },
            { id: "translate", name: "Translation", category: "assistant", effective: { provider: "anthropic", model: "claude-haiku-4-5" }, override: {} },
          ],
        });
      }
      if (url.includes("/model-profiles")) {
        return json({ revision: 1, profiles: [] });
      }
      if (url.includes("/assistant/repositories")) {
        return json({ manager: "default", repositories: [], supports_references: false });
      }
      if (url.includes("/assistant")) {
        if (!includeCompaction) return json({ manager: "default" });
        return json({
          manager: "default",
          main_compact_window: 400_000,
          idle_auto_compact: true,
          idle_auto_compact_minutes: 30,
          idle_auto_compact_tokens: 300_000,
          agy_idle_auto_compact: true,
          agy_idle_auto_compact_minutes: 10,
          agy_idle_auto_compact_tokens: 200_000,
          idle_release_minutes: 20,
        });
      }
      if (url.includes("/agent-dirs/hidden")) {
        return json({ rules: [], home: "/Users/me" });
      }
      if (url.includes("/herdr/sessions")) {
        return json({ sessions: [], blocked: [], live: true });
      }
      if (url.includes("/claude-settings") || url.includes("/codex-settings") || url.includes("/agy-settings") || url.includes("/omp-settings") || url.includes("/grok-settings")) {
        if (opts?.failEngine) return json({ error: "read failed" }, 500);
        return json({ settings: [{ key: "model", title: "Default model", detail: "Model used by new sessions", type: "string", value: "claude-sonnet-4-5" }] });
      }
      if (url.includes("/claude-live-replies")) {
        return json({ on: true });
      }
      if (url.includes("/claude-dirs")) {
        return json({ dirs: [], blocked: [], live: true, home: "/Users/me" });
      }
      if (url.includes("/workspace-board")) {
        return json({ enabled: false, can_write: true });
      }
      if (url.includes("/agents/display-settings")) {
        if (opts?.failAgentsDisplay) return json({ error: "read failed" }, 500);
        return json({ show_botmux: false, sort_by_activity: true, use_herdr_tab_name: false });
      }
      if (url.includes("/turn-changes-shown")) {
        return json({ shown: true, can_write: true });
      }
      return json({});
    }),
  );
}

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  clearExecutionCatalogCache();
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  await initI18n("en");
  reset();
  Object.assign(getState(), {
    loaded: true,
    features: ["sessions_dimensions", "herdr_client"],
    machines: [{ id: "m1", name: "Mac Studio", online: true }],
  });
  installMockObservers(1052);
  stubApiFetch();

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  reset();
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("ModelsPageV2", () => {
  it("supports modelsPage view switching and renders the consolidated Context Compaction card", async () => {
    const onNavigate = vi.fn();
    await act(async () => {
      root.render(
        <ModelsPageV2
          requested="connections"
          manager="default"
          linkedManager="default"
          purpose={null}
          onNavigate={onNavigate}
        />,
      );
    });
    await flush();

    expect(host.querySelector("[data-sv2-models-page]")).not.toBeNull();
    expect(host.querySelector('[data-models-page="connections"]')).not.toBeNull();
    expect(host.querySelector("#settings-providers")).not.toBeNull();
    expect(host.querySelector("#settings-execution-channels")).not.toBeNull();

    // Switch to Computers and Uses sub-views via the segmented control
    const radios = [...host.querySelectorAll<HTMLButtonElement>('[data-models-page] > [role="radiogroup"] [role="radio"]')];
    expect(radios.length).toBeGreaterThanOrEqual(3);
    await act(async () => radios[1].click());
    expect(onNavigate).toHaveBeenCalledWith("models", { view: "computers" });
    await act(async () => radios[2].click());
    expect(onNavigate).toHaveBeenCalledWith("models", { view: "uses" });

    // Consolidated Context Compaction card mounts with flattened nested groups
    const compaction = host.querySelector('[data-settings-group="auto-compaction"]');
    expect(compaction).not.toBeNull();
    expect(compaction?.querySelector("[data-sv2-flat-groups]")).not.toBeNull();
  });

  it("omits Context Compaction cleanly when /assistant lacks compaction fields", async () => {
    stubApiFetch({ includeCompaction: false });
    await act(async () => {
      root.render(
        <ModelsPageV2
          requested="uses"
          manager="default"
          linkedManager="default"
          purpose="translate"
          onNavigate={vi.fn()}
        />,
      );
    });
    await flush();

    expect(host.querySelector('[data-models-page="uses"]')).not.toBeNull();
    expect(host.querySelector("#settings-model-config")).not.toBeNull();
    expect(host.querySelector("[data-sv2-models-compaction]")).toBeNull();
  });

  it("rejects wrong-assistant compaction replies and ignores late saves after manager switch in ModelsPageV2 (#28109)", async () => {
    let putReply!: (response: Response) => void;
    let putCount = 0;
    let wrongAssistant = true;
    const baseFetch = globalThis.fetch;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.includes("/assistant") && !url.includes("/repositories")) {
          const mgr = new Headers(init?.headers).get("X-Persona-Manager") ?? "default";
          if (init?.method === "PUT") {
            putCount++;
            const patch = JSON.parse(String(init.body));
            if (wrongAssistant) {
              return json({ manager: "other-assistant", ...patch });
            }
            return new Promise<Response>((resolve) => {
              putReply = resolve;
            });
          }
          return json({
            manager: mgr,
            main_compact_window: mgr === "default" ? 400_000 : 600_000,
            idle_auto_compact: true,
            idle_auto_compact_minutes: 30,
            idle_auto_compact_tokens: 300_000,
            agy_idle_auto_compact: true,
            agy_idle_auto_compact_minutes: 10,
            agy_idle_auto_compact_tokens: 200_000,
            idle_release_minutes: mgr === "default" ? 20 : 35,
          });
        }
        return baseFetch(input, init);
      }),
    );

    const onNavigate = vi.fn();
    await act(async () => {
      root.render(
        <ModelsPageV2 requested="connections" manager="default" linkedManager="default" purpose={null} onNavigate={onNavigate} />,
      );
    });
    await flush();
    await expandGroup("auto-compaction");

    const releaseInput = () =>
      host.querySelector<HTMLInputElement>('[data-settings-group="idle-release"] input')!;
    const submitBtn = () =>
      host.querySelector<HTMLButtonElement>('[data-settings-chapter="auto-compaction"] button[type="submit"]')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;

    await act(async () => {
      setter.call(releaseInput(), "25");
      releaseInput().dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => submitBtn().click());
    await flush();

    // 1. Wrong-assistant reply must show an error and must NOT display Saved or overwrite state.
    const alert = host.querySelector('[data-settings-chapter="auto-compaction"] [role="alert"]')?.textContent;
    expect(alert).toContain("selected assistant");
    expect(releaseInput().valueAsNumber).toBe(25);
    expect(putCount).toBe(1);

    // 2. Switching linkedManager while a PUT is in flight resets draft/feedback and ignores the late reply.
    wrongAssistant = false;
    await act(async () => submitBtn().click());
    await flush();
    expect(putCount).toBe(2);

    await act(async () => {
      root.render(
        <ModelsPageV2 requested="connections" manager="secondary" linkedManager="secondary" purpose={null} onNavigate={onNavigate} />,
      );
    });
    await flush();
    expect(releaseInput().valueAsNumber).toBe(35);

    await act(async () => putReply(json({ manager: "default", idle_release_minutes: 25 })));
    await flush();
    expect(releaseInput().valueAsNumber).toBe(35);
  });

  it("mounts cleanly in SettingsV2Shell, preserves General -> Translation jump, and updates right-rail TOC across Models sub-views", async () => {
    installMockObservers(840);
    history.replaceState(null, "", "/settings?tab=models");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Models");
    expect(host.querySelector("[data-sv2-models-page]")).not.toBeNull();
    expect(host.querySelector('[data-models-page="connections"]')).not.toBeNull();

    const readToc = () =>
      [...host.querySelectorAll<HTMLButtonElement>('[data-settings-toc="rail"] button')].map((b) => b.textContent?.trim() ?? "");

    // Default Connections sub-view registers clear, deduplicated right-rail TOC entries.
    const connectionsToc = readToc();
    expect(connectionsToc).toEqual(["Model accounts added in Persona", "Shared model gateways", "Context Compaction"]);
    expect(new Set(connectionsToc).size).toBe(connectionsToc.length);

    // Switching to Computers replaces Connections TOC items with Computers groups (no stale hidden-panel entries).
    const radios = [...host.querySelectorAll<HTMLButtonElement>('[data-models-page] > [role="radiogroup"] [role="radio"]')];
    await act(async () => radios[1].click());
    await flush(12);
    expect(host.querySelector('[data-models-page="computers"]')).not.toBeNull();
    const computersToc = readToc();
    expect(computersToc).toEqual(["Engines", "Discovered local tools", "Context Compaction"]);
    expect(computersToc).not.toContain("Shared model gateways");

    // Switching to Uses replaces Computers TOC items with Uses groups (and omits collapsed override groups).
    await act(async () => radios[2].click());
    await flush(12);
    expect(host.querySelector('[data-models-page="uses"]')).not.toBeNull();
    const usesToc = readToc();
    expect(usesToc).toContain("Context Compaction");
    expect(usesToc.length).toBeGreaterThanOrEqual(2);
    expect(usesToc).not.toContain("Engines");
    expect(usesToc).not.toContain("Shared model gateways");
    expect(new Set(usesToc).size).toBe(usesToc.length);
  });

  it("preserves General -> Translation model jump into Uses sub-view", async () => {
    history.replaceState(null, "", "/settings?tab=models&view=uses&purpose=translate");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Models");
    expect(host.querySelector("[data-sv2-models-page]")).not.toBeNull();
    expect(host.querySelector('[data-models-page="uses"]')).not.toBeNull();
  });
});

describe("AgentsPage", () => {
  it("renders frequency-ordered consolidated cards without Repositories, tabbed CLI engines, and 1:1 right-rail TOC without duplicate Machines", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Agents");
    expect(host.querySelector("[data-sv2-agents-page]")).not.toBeNull();

    // Consolidated Agent Preferences includes opening mode, details, and workflow board
    expect(host.querySelector('[data-settings-group="agent-preferences"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="agent-open"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="agent-details"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="workflow-board"]')).not.toBeNull();

    // List Display, CLI Engines, Agent Folders, and Named Sessions (Repositories moved to dedicated page)
    expect(host.querySelector('[data-settings-group="agents-display"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="repositories"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="agent-engines"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="herdr-sessions"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="agent-folders"]')).not.toBeNull();

    // Everyday Agent preferences stay visible; specialist cards start folded with their content preserved.
    expect(host.querySelector('[data-settings-group="agent-preferences"] [data-group-title] button[aria-expanded]')).toBeNull();
    for (const anchor of ["agents-display", "agent-engines", "agent-folders"]) {
      const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
      const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
      expect(toggle.getAttribute("aria-expanded"), anchor).toBe("false");
      expect(group.querySelector("[data-row], .sv2-engine-bar")!.closest("[inert]"), anchor).not.toBeNull();
    }

    const engineToggle = host.querySelector<HTMLButtonElement>('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')!;
    await act(async () => engineToggle.click());
    await flush();
    expect(engineToggle.getAttribute("aria-expanded")).toBe("true");

    // All 5 CLI engine tabs are present with legacy #settings-* anchor IDs
    const tabs = [...host.querySelectorAll<HTMLButtonElement>("[data-testid^=\"agent-engine-tab-\"]")];
    expect(tabs.map((b) => b.dataset.tab)).toEqual(["claude", "codex", "agy", "omp", "grok"]);
    expect(host.querySelector("#settings-claude")?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector("#settings-codex")).not.toBeNull();

    // Switching tab updates active panel cleanly
    await act(async () => host.querySelector<HTMLButtonElement>("#settings-codex")!.click());
    await flush();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-agent-engine-panel="codex"]')).not.toBeNull();

    // 1:1 right-rail TOC lists top-level Groups in order and NEVER leaks duplicate "Machines" or "Repositories" entries
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocLabels = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocLabels).toEqual([
      "Agent preferences",
      "List Display",
      "CLI Engines",
      "Agent folders",
      "Named Sessions",
    ]);
    expect(tocLabels).not.toContain("Machines");
    expect(tocLabels).not.toContain("Repositories");
  });

  it("reveals CLI Engines from Settings search and still supports manual folding", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    const group = host.querySelector<HTMLElement>('[data-settings-group="agent-engines"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Codex");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((button) => button.textContent?.endsWith("›Codex"));
    expect(result).not.toBeUndefined();
    await act(async () => result!.click());
    await flush();

    expect(location.hash).toBe("#settings-codex");
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).toBeNull();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");

    await act(async () => toggle.click());
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 500));
    });
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).not.toBeNull();
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
  });

  it("reveals every folded Agents group when Modified only selects their category", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    Object.assign(getState(), {
      assistant: {
        manager: "default",
        agents_highlights: true,
        features: [{
          id: "agents_highlights",
          stage: "beta",
          effective: true,
          source: "override",
          cost: "none",
          display_placement: "advanced",
          settings_target: "agents.highlights",
        }],
      },
    });
    expect(getState().assistant?.agents_highlights).toBe(true);

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    for (const anchor of ["agents-display", "agent-engines", "agent-folders"]) {
      expect(host.querySelector(`[data-settings-group="${anchor}"] [data-group-title] button[aria-expanded]`)?.getAttribute("aria-expanded")).toBe("false");
    }
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    await flush();

    expect(host.querySelector("[data-settings-modified-filter]")?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-settings-v2-tab="agents"]')).not.toBeNull();
    for (const anchor of ["agents-display", "agent-engines", "agent-folders"]) {
      const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
      expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded"), anchor).toBe("true");
      expect(group.querySelector("[data-row], .sv2-engine-bar")!.closest("[inert]"), anchor).toBeNull();
    }
  });

  it("reveals folded Agents groups when their settings fail to load", async () => {
    stubApiFetch({ failAgentsDisplay: true, failEngine: true });
    history.replaceState(null, "", "/settings?tab=agents");
    await act(async () => {
      root.render(<AgentsPage section={null} />);
    });
    await flush(12);

    for (const anchor of ["agents-display", "agent-engines"]) {
      const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`)!;
      expect(group.querySelector('[role="alert"]'), anchor).not.toBeNull();
      expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded"), anchor).toBe("true");
      expect(group.querySelector('[role="alert"]')!.closest("[inert]"), anchor).toBeNull();
    }

    const toggle = host.querySelector<HTMLButtonElement>('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')!;
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
  });

  it("reveals CLI Engines for a direct engine section without a hash and does not undo a later manual fold", async () => {
    history.replaceState(null, "", "/settings?tab=agents");
    expect(location.hash).toBe("");
    await act(async () => {
      root.render(<AgentsPage section="codex" />);
    });
    await flush();

    const group = host.querySelector<HTMLElement>('[data-settings-group="agent-engines"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).toBeNull();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");

    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      root.render(<AgentsPage section="codex" />);
    });
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });

  it("reveals CLI Engines for a legacy engine tab route without a hash", async () => {
    history.replaceState(null, "", "/settings?tab=codex");
    expect(location.hash).toBe("");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush(12);

    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Agents");
    expect(host.querySelector('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("#settings-codex")!.closest("[inert]")).toBeNull();
    expect(host.querySelector("#settings-codex")?.getAttribute("aria-selected")).toBe("true");
  });

  it("deep-links #settings-codex directly to the Codex engine tab and supports keyboard navigation", async () => {
    history.replaceState(null, "", "/settings?tab=agents#settings-codex");
    await act(async () => {
      root.render(<AgentsPage section="codex" />);
    });
    await flush();

    const codexTab = host.querySelector<HTMLButtonElement>("#settings-codex")!;
    expect(host.querySelector('[data-settings-group="agent-engines"] [data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    expect(codexTab.closest("[inert]")).toBeNull();
    expect(codexTab.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-agent-engine-panel="codex"]')).not.toBeNull();

    // ArrowRight moves from codex -> agy
    await act(async () => {
      codexTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    });
    await flush();
    expect(host.querySelector("#settings-agy")?.getAttribute("aria-selected")).toBe("true");
    expect(host.querySelector('[data-agent-engine-panel="agy"]')).not.toBeNull();
  });
});

let updateAlertText: ((value: string) => void) | undefined;
function AlertProbe({ initial }: { initial: string }) {
  const [text, setText] = useState(initial);
  updateAlertText = setText;
  return (
    <Group title="Advanced" anchor="alert-probe" collapsible>
      <p role="alert">{text}</p>
    </Group>
  );
}

describe("Collapsible settings alert edges", () => {
  it("does not reopen for unrelated DOM changes after a manual fold", async () => {
    await act(async () => {
      root.render(<AlertProbe initial="Read failed" />);
    });
    await flush();
    const group = host.querySelector<HTMLElement>('[data-settings-group="alert-probe"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");

    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      group.querySelector(".rounded-card")!.append(document.createElement("span"));
    });
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
  });

  it("opens when an existing empty alert gains text", async () => {
    await act(async () => {
      root.render(<AlertProbe initial="" />);
    });
    await flush();
    const group = host.querySelector<HTMLElement>('[data-settings-group="alert-probe"]')!;
    const toggle = group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    await act(async () => updateAlertText?.("Read failed"));
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(group.querySelector('[role="alert"]')!.closest("[inert]")).toBeNull();
  });
});
