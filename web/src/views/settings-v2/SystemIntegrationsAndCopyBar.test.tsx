// @vitest-environment jsdom
// Settings v2 PR 4 (#23508):
// - Integrations and their configuration details, Devices, Hub and Labs.
// - AssistantScopeBar wired to #23400 multi-assistant portable settings copy API (preview, apply, conflict, all 5 statuses).
import { act, Suspense } from "react";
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

import { registerModule, resetModulesForTest } from "../../core/module-host";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetRoster, setRoster, type Manager } from "../../lib/managers";
import { writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { patchAssistant, refreshAssistant, reset as resetStore } from "../../lib/store";
import { readIntegrationsAddress } from "../settings/integrations/compat/legacy-routes";
import { AssistantScopeBar, PORTABLE_COPY_KEYS } from "./AssistantScopeBar";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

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

function makeManager(id: string, name: string, online = true, builtin = false): Manager {
  return {
    id,
    name,
    online,
    builtin,
    version: "1.0.0",
    last_seen: "2026-12-05T00:00:00Z",
  } as Manager;
}

// loadPages() imports every on-demand settings page; on a cold, loaded machine that takes longer than the 10 s hook default.
beforeAll(async () => {
  await loadPages();
}, 60_000);

beforeEach(async () => {
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  resetRoster();
  resetManagerChoice();
  resetStore();
  setRosterDefault("m-default");
  await initI18n("en");
  installMockObservers(1052);
  vi.stubGlobal("isSecureContext", true);
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      if (String(input).endsWith("/api/v1/assistant")) {
        return Promise.resolve(json({ manager: "m-default", settings_v2: true, settings_revision: "rev-0" }));
      }
      return Promise.resolve(json({}));
    }),
  );
  await refreshAssistant();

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
  resetModulesForTest();
  resetRoster();
  resetManagerChoice();
  resetStore();
  delete (window as { personaDesktop?: unknown }).personaDesktop;
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 System & Integrations pages", () => {
  it("renders Integrations lazily with route/back wiring", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/api/v1/integrations")) return Promise.resolve(json({ items: [], sources: [], extensions: [] }));
        return Promise.resolve(json({}));
      }),
    );

    history.replaceState(null, "", "/settings?tab=integrations");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector('[data-settings-v2-page="integrations"]')).not.toBeNull();
    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Integrations");
  });

  it("keeps the anchor on the Integrations list and opens a search result's detail page", async () => {
    await initI18n("zh-Hans");
    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });

    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    const pick = async (key: string) => {
      const label = t(key);
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, label);
        search.dispatchEvent(new Event("input", { bubbles: true }));
      });
      const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
        .find((button) => button.textContent?.endsWith(`›${label}`));
      expect(result).toBeDefined();
      await act(async () => result!.click());
      await flush();
    };

    await pick("settings-integrations.group_extensions");
    expect(location.search + location.hash).toBe("?tab=integrations#integrations");
    expect(host.querySelector("#integrations[data-integrations-toolbar]")).not.toBeNull();

    await pick("settings-hubsettings.mirrors");
    expect(location.search + location.hash).toBe("?tab=integrations&integration=-markets#mirrors");
    expect(readIntegrationsAddress(location.search)?.route.view).toEqual({ kind: "markets" });
  });

  it("explains why auto-end is disabled when the silence reminder is off and preserves its saved value", async () => {
    setRoster({ default: "m-default", managers: [makeManager("m-default", "Home")] });
    let profile = {
      manager: "m-default",
      meeting_quiet_minutes: 0,
      meeting_limit_minutes: 120,
      meeting_quiet_auto_end: true,
    };
    const writes: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith("/api/v1/assistant/modules")) return json({ loaded: ["recording"] });
      if (!String(input).endsWith("/api/v1/assistant")) return json({});
      if (init?.method === "PUT") {
        const patch = JSON.parse(String(init.body));
        writes.push(patch);
        profile = { ...profile, ...patch };
      }
      return json(profile);
    }));
    history.replaceState(null, "", "/settings?tab=integrations&integration=builtin_module%3Arecording");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await act(async () => vi.dynamicImportSettled());
    await flush();

    const reminders = host.querySelector('[data-settings-group="meeting-reminders"]')!;
    const quiet = reminders.querySelector("select")!;
    const autoEnd = reminders.querySelector<HTMLButtonElement>('[role="switch"]')!;
    const description = document.getElementById(autoEnd.getAttribute("aria-describedby") ?? "");
    expect(quiet.value).toBe("0");
    expect(autoEnd.disabled).toBe(true);
    expect(autoEnd.getAttribute("aria-checked")).toBe("true");
    expect(description?.textContent).toContain(t("settings-assistantsettings.meeting_quiet_auto_end_inactive_hint"));

    await act(async () => {
      quiet.value = "20";
      quiet.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(writes).toEqual([{ meeting_quiet_minutes: 20 }]);
    expect(autoEnd.disabled).toBe(false);
    expect(autoEnd.getAttribute("aria-checked")).toBe("true");
    expect(description?.textContent).not.toContain(t("settings-assistantsettings.meeting_quiet_auto_end_inactive_hint"));
  });

  it("opens migrated settings in integrations and returns to the catalog on an older Manager", async () => {
    setRoster({ default: "m-default", managers: [makeManager("m-default", "Home")] });
    for (const id of ["weekly-review", "task-workspace"]) {
      registerModule({
        id,
        title: () => id,
        description: () => "",
        settingsTabs: [{ key: id, label: () => id, hint: () => "", icon: "history", group: "assistant" }],
        load: async () => ({ settings: { [id]: ({ manager }) => <div data-testid={id}>{manager}</div> } }),
      });
    }

    let profile = {
      manager: "m-default",
      dictation_transcription_mode: "auto",
      dictation_transcription_extension: "",
      dictation_transcription_ready: true,
      meeting_attendance_default: "listener",
      meeting_transcription_extension: "",
      meeting_glossary: ["Persona"],
      meeting_quiet_minutes: 20,
      meeting_limit_minutes: 180,
      meeting_quiet_auto_end: false,
      recording_audio_days: 30,
      recording_text_days: 0,
      minutes_days: 0,
    };
    const putBodies: Array<{ owner: string | null; patch: Record<string, unknown> }> = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/api/v1/assistant/modules")) {
        return json({ loaded: ["voice", "recording", "weekly-review", "task-workspace"] });
      }
      if (url.endsWith("/api/v1/assistant")) {
        if (init?.method === "PUT") {
          const patch = JSON.parse(String(init.body));
          putBodies.push({ owner: new Headers(init.headers).get(MANAGER_HEADER), patch });
          profile = { ...profile, ...patch };
        }
        return json(profile);
      }
      if (url.endsWith("/api/v1/extensions")) return json({ extensions: [] });
      return json({});
    }));

    history.replaceState(null, "", "/settings?tab=integrations");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(host.querySelectorAll("[data-settings-v2-tab]")).toHaveLength(19);
    expect(host.querySelector('[data-settings-v2-tab="modules"]')).toBeNull();
    const clickIntegration = async (id: string) => {
      const row = host.querySelector<HTMLButtonElement>(`[data-integration-id="${id}"]`);
      expect(row).not.toBeNull();
      await act(async () => row!.click());
      await act(async () => vi.dynamicImportSettled());
      await flush();
      expect(host.querySelector(`[data-integration-detail="${id}"]`)).not.toBeNull();
    };
    const closeDetail = async () => {
      const close = host.querySelector<HTMLButtonElement>("[data-integration-detail-close] button");
      expect(close).not.toBeNull();
      await act(async () => close!.click());
      await flush();
      expect(host.querySelector("[data-integration-detail]")).toBeNull();
      expect(location.search).toBe("?tab=integrations");
    };

    await clickIntegration("voice");
    expect(host.querySelector('[data-settings-group="voice-dictation"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="meetings"]')).toBeNull();
    await closeDetail();

    await clickIntegration("recording");
    for (const anchor of ["meetings", "meeting-reminders", "recordings"]) {
      expect(host.querySelector(`[data-settings-group="${anchor}"]`)).not.toBeNull();
    }
    expect(host.querySelector('[data-settings-group="meetings"]')?.textContent).toContain(t("settings-assistantsettings.meeting_glossary"));
    expect(host.querySelector('[data-settings-group="voice-dictation"]')).toBeNull();
    const attendance = host.querySelector<HTMLSelectElement>('[data-settings-group="meetings"] select')!;
    await act(async () => {
      attendance.value = "participant";
      attendance.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(putBodies).toEqual([{ owner: "m-default", patch: { meeting_attendance_default: "participant" } }]);
    await closeDetail();

    for (const id of ["weekly-review", "task-workspace"]) {
      await clickIntegration(id);
      expect(host.querySelector(`[data-testid="${id}"]`)?.textContent).toBe("m-default");
      await closeDetail();
    }
  });

  it("renders Devices with paired tokens, DesktopSettings, This Browser, and local preferences guidance", async () => {
    const openLocal = vi.fn();
    (window as { personaDesktop?: { openLocalSettings: () => void } }).personaDesktop = {
      openLocalSettings: openLocal,
    };

    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/api/v1/auth/tokens")) {
          return Promise.resolve(
            json({
              current: "tok-1",
              online: ["tok-1"],
              tokens: [{ id: "tok-1", name: "Chrome Browser", kind: "web", role: "full" }],
            }),
          );
        }
        return Promise.resolve(json({}));
      }),
    );

    history.replaceState(null, "", "/settings?tab=devices");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector('[data-settings-v2-page="devices"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="desktop-options"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="this-browser"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="device-local-prefs"]')).not.toBeNull();

    // Clicking DesktopSettings row triggers desktop shell handler.
    const desktopRow = host.querySelector<HTMLButtonElement>('[data-settings-group="desktop-options"] button');
    expect(desktopRow).not.toBeNull();
    await act(async () => desktopRow!.click());
    expect(openLocal).toHaveBeenCalledTimes(1);

    // Clicking local appearance guidance navigates to Appearance.
    const localAppearanceRow = host.querySelector<HTMLButtonElement>('[data-settings-row="device-local-appearance"]');
    await act(async () => localAppearanceRow!.click());
    await flush();
    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Appearance");
  });

  it("renders Hub with HubSettings, HubList, and in-place Recovery subpage with Back to Hub", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/api/v1/hub/update/history")) return Promise.resolve(json({ records: [] }));
        if (url.includes("/api/v1/hub/update")) {
          return Promise.resolve(
            json({
              version: "2026.12.05",
              channel: "release",
              source: "release",
              state: "idle",
              can_update: true,
              auto: false,
            }),
          );
        }
        if (url.includes("/api/v1/hub/recovery")) {
          return Promise.resolve(
            json({
              discovery: { state: "supported" },
              capabilities: {
                inspect: { state: "supported" },
                verify: { state: "supported" },
                create: { state: "supported" },
              },
              bundles: [],
            }),
          );
        }
        return Promise.resolve(json({}));
      }),
    );

    history.replaceState(null, "", "/settings?tab=hub");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector('[data-settings-v2-page="hub"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="hub-version"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="hub-recovery"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="hubs"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="about-persona"]')).toBeNull();

    // Open Recovery subpage.
    const recoveryRow = host.querySelector<HTMLButtonElement>('[data-settings-group="hub-recovery"] button');
    expect(recoveryRow).not.toBeNull();
    await act(async () => recoveryRow!.click());
    await flush();

    expect(host.querySelector('[data-settings-v2-page="hub-recovery"]')).not.toBeNull();
    expect(host.querySelector("[data-recovery-page]")).not.toBeNull();
    expect(host.querySelector("[data-settings-subpage-back]")?.textContent).toContain("Persona server");

    // Return to Hub overview.
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-settings-subpage-back]")!.click();
    });
    await flush();
    expect(host.querySelector('[data-settings-v2-page="hub"]')).not.toBeNull();
  });

  it("renders seven category links in the Labs outline", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).endsWith("/api/v1/assistant")) {
        return json({
          manager: "m-default",
          settings_v2: false,
          todos_v2: true,
          tasks_kernel: false,
          timeline_highlights: false,
          agents_highlights: false,
          visual_answers_density: "auto",
          intelligent_ui_v1: true,
          visual_answers_lane2b: false,
        });
      }
      return json({});
    }));

    installMockObservers(840);
    act(() => patchAssistant({ machine_id: "mac-1", manager: "m-default" }));
    history.replaceState(null, "", "/settings?tab=labs");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush(12);

    expect(host.querySelector('[data-settings-v2-page="labs"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="labs"]')).not.toBeNull();

    const labsRail = host.querySelector('[data-settings-toc="rail"]')!;
    expect(labsRail).not.toBeNull();
    const labsToc = [...labsRail.querySelectorAll("button")];
    const labels = ["appearance", "interface_layout", "assistant", "knowledge", "automation", "agents", "integrations"]
      .map((id) => t(`settings-v2.cat_${id}`));
    expect(labsToc.map((button) => button.textContent?.trim())).toEqual(labels);

    await act(async () => labsToc[4].click());
    expect(labsToc[4].getAttribute("aria-current")).toBe("location");
    expect(host.querySelector('[data-configuration="assistant-todos-v2"]')).toBeNull();
    expect(host.querySelector('[data-configuration="assistant-tasks-kernel"]')).toBeNull();

    expect(host.querySelector('[data-configuration-field="settings_v2"], [data-testid="settings-v2-rollback-btn"]')).toBeNull();
  });
});

describe("AssistantScopeBar multi-assistant portable copy (#23400)", () => {
  it("hides scope bar and copy entry when only a single assistant exists", async () => {
    setRoster({
      default: "m-default",
      managers: [makeManager("m-default", "Main", true, true)],
    });

    await act(async () => {
      root.render(<AssistantScopeBar assistantScoped />);
    });
    await flush();

    expect(host.querySelector("[data-settings-scope-bar]")).toBeNull();
    expect(host.querySelector('[data-testid="settings-copy-open"]')).toBeNull();
  });

  it("previews diffs, re-previews on key selection change, applies with exact revisions, and renders all 5 per-target outcomes", async () => {
    setRoster({
      default: "m-default",
      managers: [
        makeManager("m-default", "Main", true, true),
        makeManager("m-work", "Work", true),
        makeManager("m-offline", "Travel", false),
        makeManager("m-conflict", "Studio", true),
        makeManager("m-denied", "Legacy", true),
        makeManager("m-unknown", "Remote", true),
      ],
    });

    const previewReqs: Array<{ manager: string | null; body: Record<string, unknown> }> = [];
    const applyReqs: Array<{ manager: string | null; body: Record<string, unknown> }> = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const headers = new Headers(init?.headers);
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;

        if (url.endsWith("/api/v1/assistant/settings/copy/preview")) {
          previewReqs.push({ manager: headers.get(MANAGER_HEADER), body });
          const keys = (body.keys as string[]) ?? [...PORTABLE_COPY_KEYS];
          const revSuffix = `k${keys.length}`;
          return json({
            source: "m-default",
            source_revision: `src-${revSuffix}`,
            source_values: keys.map((k) => ({ key: k, value: k === "main_tasks_quiet" || k === "idle_auto_compact" })),
            targets: [
              { manager: "m-work", status: "ok", revision: `work-${revSuffix}`, changed_keys: keys.slice(0, 2) },
              { manager: "m-offline", status: "offline" },
              { manager: "m-conflict", status: "ok", revision: `conflict-${revSuffix}`, changed_keys: [keys[0]] },
              { manager: "m-denied", status: "denied" },
              { manager: "m-unknown", status: "unknown" },
            ],
          });
        }

        if (url.endsWith("/api/v1/assistant/settings/copy")) {
          applyReqs.push({ manager: headers.get(MANAGER_HEADER), body });
          return json({
            source: "m-default",
            source_revision: body.source_revision,
            source_values: [],
            targets: [
              { manager: "m-work", status: "ok", revision: "work-after", changed_keys: ["main_tasks_quiet"] },
              { manager: "m-offline", status: "offline" },
              { manager: "m-conflict", status: "conflict" },
              { manager: "m-denied", status: "denied" },
              { manager: "m-unknown", status: "unknown" },
            ],
          });
        }

        return json({});
      }),
    );

    await act(async () => {
      root.render(<AssistantScopeBar assistantScoped />);
    });
    await flush();

    const openBtn = host.querySelector<HTMLButtonElement>('[data-testid="settings-copy-open"]');
    expect(openBtn).not.toBeNull();

    // Open copy dialog -> fires preview with X-Persona-Manager and all 5 portable keys (no source_revision).
    await act(async () => openBtn!.click());
    await flush();

    expect(previewReqs).toHaveLength(1);
    expect(previewReqs[0].manager).toBe("m-default");
    expect(previewReqs[0].body.keys).toEqual([...PORTABLE_COPY_KEYS]);
    expect(previewReqs[0].body.source_revision).toBeUndefined();
    expect(previewReqs[0].body.targets).toEqual([
      { manager: "m-work" },
      { manager: "m-offline" },
      { manager: "m-conflict" },
      { manager: "m-denied" },
      { manager: "m-unknown" },
    ]);

    // Dialog is rendered into document.body via Dialog portal.
    expect(document.body.querySelector("[data-settings-copy-dialog]")).not.toBeNull();
    expect(document.body.querySelectorAll("[data-settings-copy-key]")).toHaveLength(5);

    // Unchecking one portable key triggers a fresh preview with the 4-key subset so revisions stay valid.
    const idleCheckbox = document.body.querySelector<HTMLInputElement>(
      '[data-settings-copy-key="idle_auto_compact"] input[type="checkbox"]',
    )!;
    await act(async () => idleCheckbox.click());
    await flush();

    expect(previewReqs).toHaveLength(2);
    expect(previewReqs[1].body.keys).toEqual([
      "main_tasks_quiet",
      "supervised_tasks_quiet_unread",
      "main_background_folded",
      "recent_task_chats",
    ]);

    // Explicitly check the remaining targets so apply exercises all 5 statuses.
    for (const id of ["m-offline", "m-denied", "m-unknown"]) {
      const cb = document.body.querySelector<HTMLInputElement>(
        `[data-settings-copy-target="${id}"] input[type="checkbox"]`,
      )!;
      await act(async () => cb.click());
    }
    await flush();

    // Click Apply -> sends POST /api/v1/assistant/settings/copy with reviewed source_revision + target revisions.
    const applyBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="settings-copy-apply"]')!;
    expect(applyBtn.disabled).toBe(false);
    await act(async () => applyBtn.click());
    await flush();

    expect(applyReqs).toHaveLength(1);
    expect(applyReqs[0].manager).toBe("m-default");
    expect(Object.keys(applyReqs[0].body).sort()).toEqual(["keys", "source_revision", "targets"]);
    expect(applyReqs[0].body.source_revision).toBe("src-k4");
    expect(applyReqs[0].body.targets).toEqual([
      { manager: "m-work", revision: "work-k4" },
      { manager: "m-conflict", revision: "conflict-k4" },
      { manager: "m-offline" },
      { manager: "m-denied" },
      { manager: "m-unknown" },
    ]);

    // Per-target receipts clearly distinguish ok / offline / conflict / denied / unknown.
    expect(document.body.querySelector('[data-settings-copy-receipt="m-work"]')?.getAttribute("data-status")).toBe("ok");
    expect(document.body.querySelector('[data-settings-copy-receipt="m-offline"]')?.getAttribute("data-status")).toBe("offline");
    expect(document.body.querySelector('[data-settings-copy-receipt="m-conflict"]')?.getAttribute("data-status")).toBe("conflict");
    expect(document.body.querySelector('[data-settings-copy-receipt="m-denied"]')?.getAttribute("data-status")).toBe("denied");
    expect(document.body.querySelector('[data-settings-copy-receipt="m-unknown"]')?.getAttribute("data-status")).toBe("unknown");

    // Conflict outcome surfaces Refresh Preview button for safe re-review.
    const refreshBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="settings-copy-refresh"]');
    expect(refreshBtn).not.toBeNull();
    await act(async () => refreshBtn!.click());
    await flush();
    expect(previewReqs).toHaveLength(3);
  });

  it("handles HTTP 409 source conflict on apply without silent overwrite and offers preview refresh", async () => {
    setRoster({
      default: "m-default",
      managers: [
        makeManager("m-default", "Main", true, true),
        makeManager("m-work", "Work", true),
      ],
    });

    let previewCount = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.endsWith("/api/v1/assistant/settings/copy/preview")) {
          previewCount++;
          return json({
            source: "m-default",
            source_revision: `src-rev-${previewCount}`,
            source_values: PORTABLE_COPY_KEYS.map((key) => ({ key, value: true })),
            targets: [
              { manager: "m-work", status: "ok", revision: `work-rev-${previewCount}`, changed_keys: ["main_tasks_quiet"] },
            ],
          });
        }
        if (url.endsWith("/api/v1/assistant/settings/copy")) {
          return json({ code: "configuration_conflict", error: "Conflict" }, 409);
        }
        return json({});
      }),
    );

    await act(async () => {
      root.render(<AssistantScopeBar assistantScoped />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="settings-copy-open"]')!.click();
    });
    await flush();

    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="settings-copy-apply"]')!.click();
    });
    await flush();

    const errBox = document.body.querySelector("[data-settings-copy-apply-error]");
    expect(errBox).not.toBeNull();
    expect(errBox?.textContent).toContain("changed since preview");
    expect(document.body.querySelector('[data-testid="settings-copy-refresh"]')).not.toBeNull();
  });

  it.each([
    { step: "preview", status: 404, body: {} },
    { step: "preview", status: 403, body: { code: "settings_v2_disabled" } },
    { step: "apply", status: 404, body: {} },
    { step: "apply", status: 403, body: { code: "settings_v2_disabled" } },
  ])("invalidates a loaded preview when $step returns $status", async ({ step, status, body }) => {
    const roster = {
      default: "m-default",
      managers: [makeManager("m-default", "Main", true, true), makeManager("m-work", "Work")],
    };
    setRoster(roster);
    const copyPath = "/api/v1/assistant/settings/copy";
    const preview = {
      source: "m-default",
      source_revision: "source-revision",
      source_values: [{ key: "main_tasks_quiet", value: true }],
      targets: [{ manager: "m-work", status: "ok", revision: "work-revision", changed_keys: ["main_tasks_quiet"] }],
    };
    let rejectCopy = false;
    const fetcher = vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input);
      if (path.endsWith("/api/v1/managers")) return json(roster);
      if (path.endsWith(`${copyPath}/preview`)) return rejectCopy ? json(body, status) : json(preview);
      if (path.endsWith(copyPath)) return json(body, status);
      return json({});
    });
    vi.stubGlobal("fetch", fetcher);

    await act(async () => root.render(<AssistantScopeBar assistantScoped />));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="settings-copy-open"]')!.click());
    await flush();
    const apply = document.querySelector<HTMLButtonElement>('[data-testid="settings-copy-apply"]')!;
    const dialog = document.querySelector('[data-settings-copy-dialog]')!;
    const key = (id: string) => dialog.querySelector(`[data-settings-copy-key="${id}"]`)!;
    expect(apply.disabled).toBe(false);
    expect(key("main_tasks_quiet").textContent).toContain(t("settings-v2.copy_value_on"));

    rejectCopy = true;
    await act(async () => {
      if (step === "preview") key("idle_auto_compact").querySelector("input")!.click();
      else apply.click();
    });
    await flush();

    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain(t("settings-v2.copy_unavailable"));
    expect(key("main_tasks_quiet").textContent).toBe(t("settings-v2.copy_key_main_tasks_quiet"));
    expect(apply.disabled).toBe(true);
    await act(async () => apply.click());
    const copyPaths = fetcher.mock.calls.map(([input]) => String(input)).filter((path) => path.includes("/api/v1/assistant"));
    expect(copyPaths).toEqual([copyPath + "/preview", step === "preview" ? copyPath + "/preview" : copyPath]);
  });
});
