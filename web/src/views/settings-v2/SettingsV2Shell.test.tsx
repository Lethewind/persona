// @vitest-environment jsdom
// Settings v2 Shell, SSOT Right-Rail TOC, default-OFF Continuous Scroll Mode,
// polished Appearance (+ ?safe_ui=1) & Shortcuts, Modules subpage, and Mobile back stack (#23352).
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

import { resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches, MODULE_SWITCH_KEY } from "../../core/module-switch";
import { initI18n, setLanguagePreference } from "../../i18n";
import { setAssistantTokenSpeedShown } from "../../lib/assistant-token-speed";
import { loadPages } from "../../lib/lazy-page";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getConfigured, isShortcutsHeld } from "../../lib/shortcuts";
import { clearBinding, resetAllBindings } from "../../lib/shortcuts-edit";
import { readSettingsFocusMode, writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { readSettingsScrollMode, writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { keepStartPage } from "../../lib/start-page";
import { setAccentChoice, setSurfaceStyle, setTextSize, setUiPreset, SURFACE_STYLE_KEY, TEXT_SIZE_KEY } from "../../ui/look";
import { setTheme } from "../theme";
import { SEARCH_INDEX } from "../settings/search";
import { categoryHint, categoryLabel, detectModifiedCategories, groupLabel, searchV2Settings, V2_CATEGORIES, V2_GROUPS } from "./registry";
import { SETTINGS_V2_TOC_RAIL_MIN_WIDTH, SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

const flush = async (times = 8) => {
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

beforeAll(async () => {
  await loadPages();
});

beforeEach(async () => {
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  forgetModuleSwitches();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  await initI18n("en");
  installMockObservers(1052);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({}))));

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
  resetManagerChoice();
  resetAllBindings();
  localStorage.clear();
  forgetModuleSwitches();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("Settings v2 information architecture", () => {
  it.each(["en", "zh-Hans", "ja"])("keeps 19 categories in four groups with zero compound labels or collisions in %s", async (lang) => {
    await initI18n(lang);
    expect(V2_GROUPS).toHaveLength(4);
    expect(V2_CATEGORIES).toHaveLength(19);
    expect(V2_CATEGORIES.filter(({ group }) => group === "system").map(({ id }) => id)).toEqual(["devices", "hub", "labs"]);

    const groupNames = new Set(V2_GROUPS.map((g) => groupLabel(g)));
    expect(groupNames.size).toBe(4);

    const catNames = new Set<string>();
    for (const cat of V2_CATEGORIES) {
      const label = categoryLabel(cat);
      const hint = categoryHint(cat);
      // Issue #28440: Capabilities › Skills was explicitly consolidated into "Skills & Tools" / "技能与工具".
      if (cat.id !== "skills") {
        expect(label).not.toMatch(/[&与]/);
      }
      expect(hint.length).toBeGreaterThan(0);
      expect(hint).not.toBe(label);
      expect(groupNames.has(label), `collision with group name: ${label}`).toBe(false);
      expect(catNames.has(label), `duplicate category name: ${label}`).toBe(false);
      catNames.add(label);
    }
  });

  it("routes v2 search queries for About me, Repositories, Skills, and Saved Prompts to their new homes", async () => {
    await initI18n("zh-Hans");
    expect(searchV2Settings("关于我").items).toContainEqual(expect.objectContaining({ category: "memory", anchor: "knows" }));
    expect(searchV2Settings("仓库").items).toContainEqual(expect.objectContaining({ category: "repositories", anchor: "repositories" }));
    expect(searchV2Settings("Skills").items).toContainEqual(expect.objectContaining({ category: "skills", anchor: "cli-skills" }));
    expect(searchV2Settings("常用提示词").items).toContainEqual(expect.objectContaining({ category: "skills", anchor: "saved-prompts" }));
  });
});

describe("Settings v2 shell behavior", () => {
  it("defaults focus mode OFF (no data-settings-focused or Back button), toggles ON with Back button, and cleans up on unmount", async () => {
    history.replaceState(null, "", "/settings?tab=appearance");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Default OFF: outer app sidebar stays visible, no redundant Back to Persona button in Settings sidebar.
    expect(readSettingsFocusMode()).toBe(false);
    expect(appShell.hasAttribute("data-settings-focused")).toBe(false);
    expect(host.querySelectorAll("[data-settings-nav-group]")).toHaveLength(4);
    const navTabs = [...host.querySelectorAll<HTMLButtonElement>("[data-settings-v2-tab]")];
    expect(navTabs).toHaveLength(19);
    // Sidebar items expose each category's concise mental-model summary on hover (categoryHint, never repeating label).
    for (const cat of V2_CATEGORIES) {
      const tab = host.querySelector<HTMLButtonElement>(`[data-settings-v2-tab="${cat.id}"]`)!;
      expect(tab.getAttribute("title")).toBe(categoryHint(cat));
      expect(tab.querySelector("span[title]")).toBeNull();
    }
    const sidebarTop = host.querySelector(".sv2-sidebar-top");
    const sidebarHead = sidebarTop?.querySelector(".sv2-sidebar-head");
    expect(sidebarHead).not.toBeNull();
    expect(sidebarHead!.nextElementSibling?.classList.contains("sv2-search-box")).toBe(true);
    expect(sidebarHead!.querySelector("[data-settings-sidebar-title]")?.textContent).toBe("Settings");
    expect(host.querySelector("[data-settings-back-home]")).toBeNull();
    expect(host.querySelector("[data-settings-search-input]")).not.toBeNull();
    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Appearance");

    const focusToggle = host.querySelector<HTMLButtonElement>("[data-settings-focus-mode-toggle]");
    expect(focusToggle).not.toBeNull();
    expect(focusToggle!.getAttribute("aria-pressed")).toBe("false");

    // Toggle focus mode ON: sets data-settings-focused and reveals Back to Persona inline inside .sv2-sidebar-head.
    await act(async () => focusToggle!.click());
    await flush();
    expect(readSettingsFocusMode()).toBe(true);
    expect(appShell.hasAttribute("data-settings-focused")).toBe(true);
    expect(focusToggle!.getAttribute("aria-pressed")).toBe("true");
    expect(sidebarHead!.querySelector("[data-settings-sidebar-title]")?.textContent).toBe("Settings");
    expect(sidebarHead!.querySelector("[data-settings-back-home]")?.textContent).toContain("Back to Persona");

    // Toggle focus mode OFF: removes data-settings-focused and hides Back to Persona while keeping the Settings heading.
    await act(async () => focusToggle!.click());
    await flush();
    expect(readSettingsFocusMode()).toBe(false);
    expect(appShell.hasAttribute("data-settings-focused")).toBe(false);
    expect(sidebarHead!.querySelector("[data-settings-sidebar-title]")?.textContent).toBe("Settings");
    expect(host.querySelector("[data-settings-back-home]")).toBeNull();

    // Turning ON then unmounting always removes data-settings-focused cleanly.
    await act(async () => focusToggle!.click());
    await flush();
    expect(appShell.hasAttribute("data-settings-focused")).toBe(true);

    act(() => root.unmount());
    expect(appShell.hasAttribute("data-settings-focused")).toBe(false);
    // Re-create root so afterEach unmount stays clean.
    root = createRoot(host);
  });

  it("never sets data-settings-focused on mobile even when focus mode preference is enabled", async () => {
    mediaState.phone = true;
    writeSettingsFocusMode(true);
    history.replaceState(null, "", "/settings?tab=appearance");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(appShell.hasAttribute("data-settings-focused")).toBe(false);
    expect(host.querySelector("[data-settings-focus-mode-toggle]")).toBeNull();
    expect(host.querySelector("[data-settings-sidebar-title]")).toBeNull();
  });

  it.each([
    ["en", "Settings", "Back to Persona"],
    ["zh-Hans", "设置", "返回 Persona"],
    ["ja", "設定", "Persona に戻る"],
  ])("renders localized sidebar heading and inline focus-mode Back button in %s", async (lang, expectedTitle, expectedBack) => {
    await initI18n(lang);
    history.replaceState(null, "", "/settings?tab=general");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const sidebarHead = host.querySelector(".sv2-sidebar-top > .sv2-sidebar-head");
    expect(sidebarHead).not.toBeNull();
    expect(sidebarHead!.querySelector("[data-settings-sidebar-title]")?.textContent).toBe(expectedTitle);
    expect(sidebarHead!.querySelector("[data-settings-back-home]")).toBeNull();

    const focusToggle = host.querySelector<HTMLButtonElement>("[data-settings-focus-mode-toggle]")!;
    await act(async () => focusToggle.click());
    await flush();

    expect(sidebarHead!.querySelector("[data-settings-sidebar-title]")?.textContent).toBe(expectedTitle);
    expect(sidebarHead!.querySelector("[data-settings-back-home]")?.textContent).toContain(expectedBack);
  });

  it("shows right-rail TOC on 2-3 group pages (Shortcuts) at >= 840px and hides it below 840px to prevent clipping", async () => {
    installMockObservers(SETTINGS_V2_TOC_RAIL_MIN_WIDTH - 1);
    history.replaceState(null, "", "/settings?tab=shortcuts");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();
    expect(host.querySelector('[data-settings-toc="rail"]')).toBeNull();

    act(() => root.unmount());
    root = createRoot(host);

    installMockObservers(SETTINGS_V2_TOC_RAIL_MIN_WIDTH);
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(appShell.hasAttribute("data-settings-focused")).toBe(false);
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const main = host.querySelector("[data-settings-toc-main]")!;
    expect(main.className).toContain("flex-1");
    expect(main.className).not.toContain("w-full");
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems.length).toBeGreaterThanOrEqual(2);

    const globalRow = host.querySelector<HTMLElement>('[data-settings-row="shortcut-jump"]')!;
    const globalGroup = globalRow.closest<HTMLElement>("[data-settings-advanced]")!;
    expect(globalGroup.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("false");
    const globalTitle = globalGroup.querySelector("[data-group-title]")!.textContent;
    const globalTocItem = [...rail!.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === globalTitle)!;
    await act(async () => globalTocItem.click());
    await flush();
    expect(globalGroup.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    expect(globalRow.closest("[inert]")).toBeNull();
  });

  it("renders polished Appearance controls, auto-registers SSOT right-rail TOC, and supports ?safe_ui=1", async () => {
    history.replaceState(null, "", "/settings?tab=appearance&safe_ui=1");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Native Appearance controls
    expect(host.querySelector('[data-settings-row="theme"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="tone"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="theme-color"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="surface-style"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="font"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="sidebar-pages"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="turn-loading-icon"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="scroll-mode"]')).not.toBeNull();

    // Safe UI banner & disabled static presets
    expect(host.querySelector("[data-safe-ui-banner]")).not.toBeNull();
    const presetBtn = host.querySelector<HTMLButtonElement>('[data-ui-preset-option="compact"]');
    expect(presetBtn?.disabled).toBe(true);

    // SSOT right-rail TOC populated directly from top-level <Group title> cards (>= 4)
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems.length).toBeGreaterThanOrEqual(6);
    expect(tocItems).toContain("Appearance");
    expect(tocItems).toContain("Text & Fonts");
    expect(tocItems).toContain("Safe UI");
  });

  it("renders Shortcuts with key recorder and supports live cross-page search & Modified filter", async () => {
    localStorage.setItem("persona.theme", "dark");
    history.replaceState(null, "", "/settings?tab=shortcuts");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    expect(host.querySelector('[data-settings-row="shortcuts-all"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="shortcuts-terminal"]')).not.toBeNull();

    // Cmd+K focuses search input
    const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "k", metaKey: true, bubbles: true }));
    });
    expect(document.activeElement).toBe(input);

    // Modified-only filter narrows sidebar categories
    const filterBtn = host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!;
    expect(filterBtn.getAttribute("aria-pressed")).toBe("false");
    await act(async () => filterBtn.click());
    expect(filterBtn.getAttribute("aria-pressed")).toBe("true");
    const filteredTabs = [...host.querySelectorAll<HTMLElement>("[data-settings-v2-tab]")].map((el) => el.dataset.settingsV2Tab);
    expect(filteredTabs).toContain("appearance");
    expect(filteredTabs.length).toBeLessThan(19);
  });

  it("reveals the matching folded scope and terminal reference from Settings search", async () => {
    history.replaceState(null, "", "/settings?tab=shortcuts");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const searchLabel = (anchor: string) => SEARCH_INDEX.find((item) => item.tab === "shortcuts" && item.anchor === anchor)!.group;
    const searchFor = async (query: string) => {
      const input = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, query);
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
      const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
        .find((button) => button.textContent === `Shortcuts›${query}`);
      expect(result).not.toBeUndefined();
      await act(async () => result!.click());
      await flush();
    };

    await searchFor(searchLabel("shortcut-help"));
    expect(location.hash).toBe("#shortcut-help");
    const helpRow = host.querySelector<HTMLElement>('[data-settings-row="shortcut-help"]')!;
    const globalGroup = helpRow.closest<HTMLElement>("[data-settings-advanced]")!;
    expect(globalGroup.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    expect(helpRow.closest("[inert]")).toBeNull();

    await searchFor(searchLabel("shortcuts-terminal"));
    expect(location.hash).toBe("#shortcuts-terminal");
    const terminalRow = host.querySelector<HTMLElement>('[data-settings-row="shortcut-terminal-find"]')!;
    const terminalGroup = host.querySelector<HTMLElement>('[data-settings-group="shortcuts-terminal"]')!;
    expect(terminalGroup.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    expect(terminalRow.closest("[inert]")).toBeNull();
  });

  it("reveals every shortcut catalog when Modified only selects Shortcuts", async () => {
    clearBinding("jump");
    history.replaceState(null, "", "/settings?tab=shortcuts");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const groups = ["jump", "terminal-chat", "sidebar-grouping", "terminal-find"].map((id) =>
      host.querySelector<HTMLElement>(`[data-settings-row="shortcut-${id}"]`)!.closest<HTMLElement>("[data-settings-advanced]")!,
    );
    expect(groups[0]!.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
    for (const group of groups.slice(1)) {
      expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("false");
    }

    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    await flush();
    expect(host.querySelector("[data-settings-modified-filter]")?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-settings-v2-tab="shortcuts"]')).not.toBeNull();
    for (const group of groups) {
      expect(group.querySelector('[data-group-title] button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("true");
      expect(group.querySelector(".rounded-card")!.closest("[inert]")).toBeNull();
    }
  });

  it("defaults to paginated mode and lazily mounts sections in optional continuous-scroll mode", async () => {
    history.replaceState(null, "", "/settings?tab=appearance");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Default OFF: paginated view, no stream DOM
    expect(readSettingsScrollMode()).toBe(false);
    expect(host.querySelector("[data-settings-v2-stream]")).toBeNull();

    // Toggle continuous scroll ON
    const toggle = host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!;
    expect(toggle.getAttribute("aria-pressed")).toBe("false");
    await act(async () => toggle.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(readSettingsScrollMode()).toBe(true);
    const stream = host.querySelector("[data-settings-v2-stream]");
    expect(stream).not.toBeNull();
    expect(host.querySelectorAll("[data-settings-v2-stream-group]")).toHaveLength(4);
    expect(host.querySelectorAll("[data-settings-v2-stream-section]")).toHaveLength(19);

    // Progressive mounting: only initial category ('appearance') is mounted; off-screen 'shortcuts' stays placeholder
    expect(host.querySelector('[data-settings-v2-stream-section="appearance"]')?.getAttribute("data-settings-v2-mounted")).toBe("true");
    expect(host.querySelector('[data-settings-v2-stream-section="shortcuts"]')?.getAttribute("data-settings-v2-mounted")).toBe("false");

    // Clicking 'shortcuts' in the left sidebar mounts & jumps to it
    const shortcutsTab = host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="shortcuts"]')!;
    await act(async () => shortcutsTab.click());
    await flush();
    expect(host.querySelector('[data-settings-v2-stream-section="shortcuts"]')?.getAttribute("data-settings-v2-mounted")).toBe("true");
    expect(shortcutsTab.getAttribute("aria-current")).toBe("page");

    // Toggle back to paginated mode
    const streamToggle = host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!;
    await act(async () => streamToggle.click());
    await flush();
    expect(readSettingsScrollMode()).toBe(false);
    expect(host.querySelector("[data-settings-v2-stream]")).toBeNull();
  });

  async function openSettings(url: string) {
    history.replaceState(null, "", url);
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
  }

  async function leaveSettings() {
    history.replaceState(null, "", "/persona");
    await act(async () => root.render(null));
  }

  it("reopens the last desktop category without pushing history or losing Safe UI", async () => {
    await openSettings("/settings");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="shortcuts"]')!.click());
    await leaveSettings();
    const length = history.length;
    await openSettings("/settings/?safe_ui=1");
    expect(location.pathname + location.search).toBe("/settings?tab=shortcuts&safe_ui=1");
    expect(history.length).toBe(length);
    expect(host.querySelector('[data-settings-row="shortcuts-all"]')).not.toBeNull();
  });

  it.each([
    ["?tab=models&view=uses", '[data-models-page="uses"]'],
    ["?tab=hub&page=recovery", '[data-settings-v2-page="hub-recovery"]'],
    ["?tab=automation&sub=admission", '[data-settings-v2-page="automation-admission"]'],
  ])("restores the page shown by %s", async (search, selector) => {
    setRosterDefault("assistant");
    vi.stubGlobal("fetch", async () => new Response(null, { status: 404 }));
    await openSettings(`/settings${search}`);
    expect(host.querySelector(selector)).not.toBeNull();
    await leaveSettings();
    await openSettings("/settings");
    expect(host.querySelector(selector)).not.toBeNull();
  });

  it.each(["/settings?tab=general", "/settings/appearance", "/settings#theme", "/settings?page=recovery"])(
    "leaves the explicit destination %s alone", async (destination) => {
      await openSettings("/settings?tab=shortcuts");
      await leaveSettings();
      await openSettings(destination);
      expect(location.pathname + location.search + location.hash).toBe(destination);
      expect(host.querySelector('[data-settings-row="shortcuts-all"]')).toBeNull();
    },
  );

  it("does not reopen another assistant's integration after leaving Settings", async () => {
    await openSettings("/settings?tab=integrations&integration=builtin:mail");
    await leaveSettings();
    chooseManager("work");
    await openSettings("/settings");
    expect(location.search).toBe("?tab=integrations");
  });

  it("remembers the settled integration, never a conflicting link or sign-in return", async () => {
    await openSettings("/settings/connectors/mail?code=auth&state=nonce");
    await leaveSettings();
    await openSettings("/settings?tab=integrations&manager=work&integration=ext:demo@other");
    await leaveSettings();
    await openSettings("/settings");
    expect(location.search).toBe("?tab=integrations&integration=builtin%3Amail");
  });

  it("stays on the phone index after backing out of a restored page", async () => {
    mediaState.phone = true;
    await openSettings("/settings?tab=shortcuts");
    await leaveSettings();
    await openSettings("/settings");
    expect(host.querySelector('[data-settings-row="shortcuts-all"]')).not.toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>("header button")!.click());
    expect(host.querySelector("[data-settings-v2-mobile-list]")).not.toBeNull();
    await leaveSettings();
    await openSettings("/settings");
    expect(host.querySelector("[data-settings-v2-mobile-list]")).not.toBeNull();
  });

  it("renders crisp mobile category list and detail back stack on narrow viewports", async () => {
    mediaState.phone = true;
    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Bare /settings on mobile shows category list, no desktop sidebar
    expect(host.querySelector("[data-settings-v2-sidebar]")).toBeNull();
    expect(host.querySelector("[data-settings-v2-mobile-list]")).not.toBeNull();

    // Tapping Shortcuts opens detail page with back button
    const buttons = [...host.querySelectorAll<HTMLButtonElement>("[data-settings-v2-mobile-list] button")];
    const shortcutsBtn = buttons.find((b) => b.textContent?.includes("Shortcuts"));
    expect(shortcutsBtn).not.toBeUndefined();
    await act(async () => shortcutsBtn!.click());
    await flush();

    expect(host.querySelector("[data-settings-v2-mobile-list]")).toBeNull();
    expect(host.querySelector('[data-settings-row="shortcuts-all"]')).not.toBeNull();
    const header = host.querySelector("header");
    expect(header?.className).toContain("h-14");
  });

  it.each([
    ["theme", "appearance", () => setTheme("dark"), () => setTheme("system")],
    ["accent", "appearance", () => setAccentChoice("rose"), () => setAccentChoice("default")],
    ["surface", "appearance", () => setSurfaceStyle("liquid-glass"), () => setSurfaceStyle("default")],
    ["preset", "appearance", () => setUiPreset("compact"), () => setUiPreset("default")],
    ["text size", "appearance", () => setTextSize("large"), () => setTextSize("standard")],
    ["token speed", "appearance", () => setAssistantTokenSpeedShown(true), () => setAssistantTokenSpeedShown(false)],
    ["scroll mode", "appearance", () => writeSettingsScrollMode(true), () => writeSettingsScrollMode(false)],
    ["language", "general", () => setLanguagePreference("ja", vi.fn()), () => setLanguagePreference("system", vi.fn())],
    ["start page", "general", () => keepStartPage("tasks"), () => keepStartPage("")],
    ["shortcuts", "shortcuts", () => clearBinding("jump"), resetAllBindings],
  ] as const)("tracks %s through the preference writer and reset", (_, category, change, reset) => {
    expect([...detectModifiedCategories()]).toEqual([]);
    change();
    expect([...detectModifiedCategories()]).toEqual([category]);
    reset();
    expect([...detectModifiedCategories()]).toEqual([]);
  });

  it.each([
    ["persona.theme", "system", "sepia", "appearance"],
    ["persona.accent", "default", "rose", "appearance"],
    ["persona.surface-style", "default", "liquid-glass", "appearance"],
    ["persona.uiPreset", "default", "compact", "appearance"],
    ["persona.text-size", "standard", "large", "appearance"],
    ["persona.assistantTokenSpeed", "0", "true", "appearance"],
    ["persona.settings.scroll-mode", "true", "1", "appearance"],
    ["persona.language", "system", "future-locale", "general"],
    ["persona.startPage", "", "p:example/removed", "general"],
    ["persona.shortcuts", "", '{"jump":"Mod+Shift+O"}', "shortcuts"],
  ])("recognizes existing %s choices without rewriting them", (key, unchanged, saved, category) => {
    localStorage.setItem(key, unchanged);
    expect([...detectModifiedCategories()]).toEqual([]);
    localStorage.setItem(key, saved);
    expect([...detectModifiedCategories()]).toEqual([category]);
    expect(localStorage.getItem(key)).toBe(saved);
    localStorage.removeItem(key);
    expect([...detectModifiedCategories()]).toEqual([]);
  });

  it("keeps non-storage indicators when saved preferences cannot be read", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked"); });
    expect([...detectModifiedCategories({ notes: "saved" }, true)]).toEqual(["integrations", "memory"]);
  });

  it("shows the Appearance dot only while continuous scrolling is enabled", async () => {
    await openSettings("/settings?tab=appearance");
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    const dot = () => host.querySelector('[data-settings-v2-tab="appearance"] .sv2-modified-dot');
    expect(dot()).toBeNull();
    await act(async () => writeSettingsScrollMode(true));
    expect(dot()).not.toBeNull();
    await act(async () => writeSettingsScrollMode(false));
    expect(dot()).toBeNull();
  });

  it("detects modified categories from real surface-style, text-size, and modules.off storage keys", () => {
    expect([...detectModifiedCategories()]).toEqual([]);

    localStorage.setItem(SURFACE_STYLE_KEY, "default");
    localStorage.setItem(TEXT_SIZE_KEY, "standard");
    localStorage.setItem(MODULE_SWITCH_KEY, "[]");
    expect([...detectModifiedCategories()]).toEqual([]);

    localStorage.setItem(MODULE_SWITCH_KEY, "{not json");
    expect([...detectModifiedCategories()]).toEqual([]);

    localStorage.setItem(SURFACE_STYLE_KEY, "liquid-glass");
    expect(detectModifiedCategories().has("appearance")).toBe(true);

    localStorage.removeItem(SURFACE_STYLE_KEY);
    localStorage.setItem(TEXT_SIZE_KEY, "large");
    expect(detectModifiedCategories().has("appearance")).toBe(true);

    localStorage.removeItem(TEXT_SIZE_KEY);
    localStorage.setItem(MODULE_SWITCH_KEY, JSON.stringify(["weekly-review"]));
    forgetModuleSwitches();
    expect(detectModifiedCategories().has("integrations")).toBe(true);
    expect(detectModifiedCategories().has("appearance")).toBe(false);
  });

  it("marks Integrations modified when the recording defaults were customized", () => {
    expect(detectModifiedCategories({ meeting_attendance_default: "off" }).has("integrations")).toBe(false);
    expect(detectModifiedCategories({ meeting_attendance_default: "listener" }).has("integrations")).toBe(true);
  });

  it("marks Automation modified when stale-todo supervision differs from its defaults", () => {
    expect(detectModifiedCategories({ stale_todo_enabled: true }).has("automation")).toBe(false);
    expect(detectModifiedCategories({ stale_todo_after_minutes: 1440 }).has("automation")).toBe(false);
    expect(detectModifiedCategories({ stale_todo_enabled: false }).has("automation")).toBe(true);
    expect(detectModifiedCategories({ stale_todo_brief_after_minutes: 1000 }).has("automation")).toBe(true);
    expect(detectModifiedCategories({ stale_todo_owner_after_minutes: 20000 }).has("automation")).toBe(true);
  });

  it("ignores retired settings_v2, todos_v2, and tasks_kernel flags when detecting modified Labs settings", () => {
    expect(detectModifiedCategories({}).has("labs")).toBe(false);
    expect(detectModifiedCategories({ settings_v2: true }).has("labs")).toBe(false);
    expect(detectModifiedCategories({ settings_v2: false }).has("labs")).toBe(false);
    expect(detectModifiedCategories({ todos_v2: true, tasks_kernel: true }).has("labs")).toBe(false);
    expect(detectModifiedCategories({ todos_v2: false, tasks_kernel: false }).has("labs")).toBe(false);
  });

  it("does not steal Cmd+K or Ctrl+K into the search box while recording a shortcut chord", async () => {
    clearBinding("jump");
    history.replaceState(null, "", "/settings?tab=shortcuts");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    const searchInput = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    const helpRow = host.querySelector<HTMLElement>('[data-settings-row="shortcut-help"]')!;
    const rowButtons = [...helpRow.querySelectorAll<HTMLButtonElement>('button:not([role="switch"])')];
    const recorderBtn = rowButtons[rowButtons.length - 1]!;

    await act(async () => recorderBtn.click());
    await flush();
    expect(isShortcutsHeld()).toBe(true);
    expect(document.activeElement).toBe(recorderBtn);

    // Pressing Ctrl+K (Mod+K on jsdom non-Mac) binds the shortcut instead of focusing search.
    await act(async () => {
      recorderBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "k", code: "KeyK", ctrlKey: true, bubbles: true, cancelable: true }));
    });
    await flush();

    expect(document.activeElement).not.toBe(searchInput);
    expect(getConfigured().help).toBe("Mod+K");
    expect(isShortcutsHeld()).toBe(false);

    // Also verify Cmd+K (metaKey) is ignored while recording and never steals focus to search.
    const settingsRow = host.querySelector<HTMLElement>('[data-settings-row="shortcut-settings"]')!;
    const settingsButtons = [...settingsRow.querySelectorAll<HTMLButtonElement>('button:not([role="switch"])')];
    const settingsRecorder = settingsButtons[settingsButtons.length - 1]!;
    await act(async () => settingsRecorder.click());
    await flush();
    expect(isShortcutsHeld()).toBe(true);
    await act(async () => {
      settingsRecorder.dispatchEvent(new KeyboardEvent("keydown", { key: "k", code: "KeyK", metaKey: true, bubbles: true, cancelable: true }));
    });
    await flush();
    expect(document.activeElement).not.toBe(searchInput);
  });

  it("clears the Modified-only filter and jumps cleanly when picking a hidden category in continuous-scroll mode", async () => {
    localStorage.setItem("persona.theme", "dark");
    writeSettingsScrollMode(true);
    history.replaceState(null, "", "/settings?tab=appearance");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Turn on Modified-only filter: only appearance is visible, shortcuts is hidden.
    const filterBtn = host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!;
    await act(async () => filterBtn.click());
    await flush();
    expect(filterBtn.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-settings-v2-stream-section="shortcuts"]')).toBeNull();

    // Search for hidden category "Shortcuts" and pick it.
    const searchInput = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    const nativeSetter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      nativeSetter.call(searchInput, "Shortcuts");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const shortcutsResult = host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="shortcuts"]')!;
    expect(shortcutsResult).not.toBeNull();
    await act(async () => shortcutsResult.click());
    await flush();

    // Filter turns off automatically, hidden section mounts in the DOM, and sidebar highlights shortcuts.
    expect(host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")?.getAttribute("aria-pressed")).toBe("false");
    expect(host.querySelectorAll("[data-settings-v2-stream-section]")).toHaveLength(19);
    expect(host.querySelector('[data-settings-v2-stream-section="shortcuts"]')?.getAttribute("data-settings-v2-mounted")).toBe("true");
    expect(host.querySelector('[data-settings-v2-tab="shortcuts"]')?.getAttribute("aria-current")).toBe("page");
  });

  it("keeps rendered category, page title, sidebar selection, and URL in sync when returning from continuous scroll to paginated mode", async () => {
    history.replaceState(null, "", "/settings?tab=appearance");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush();

    // Switch to continuous-scroll mode from Appearance.
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector("[data-settings-v2-stream]")).not.toBeNull();

    // 1. Jump to Shortcuts via sidebar click, then switch back to paginated mode.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="shortcuts"]')!.click());
    await flush();
    expect(location.search).toBe("?tab=shortcuts");

    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!.click());
    await flush();
    expect(host.querySelector("[data-settings-v2-stream]")).toBeNull();
    expect(location.search).toBe("?tab=shortcuts");
    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Shortcuts");
    expect(host.querySelector('[data-settings-row="shortcuts-all"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-v2-tab="shortcuts"]')?.getAttribute("aria-current")).toBe("page");

    // 2. Re-enter continuous-scroll mode, trigger scroll-spy onto Memory, and switch back to paginated mode.
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!.click());
    await flush();
    const scroller = host.querySelector<HTMLElement>('[role="region"]')!;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 800 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 4000 });
    Object.defineProperty(scroller, "scrollTop", { configurable: true, writable: true, value: 1200 });
    vi.spyOn(scroller, "getBoundingClientRect").mockReturnValue({ top: 0, bottom: 800, left: 0, right: 1000, width: 1000, height: 800, x: 0, y: 0, toJSON: () => ({}) });

    const sections = [...host.querySelectorAll<HTMLElement>("[data-settings-v2-stream-section]")];
    const memoryIndex = sections.findIndex((el) => el.dataset.settingsV2StreamSection === "memory");
    sections.forEach((el, idx) => {
      const top = idx <= memoryIndex ? -200 + idx * 40 : 400 + idx * 100;
      vi.spyOn(el, "getBoundingClientRect").mockReturnValue({ top, bottom: top + 200, left: 0, right: 700, width: 700, height: 200, x: 0, y: top, toJSON: () => ({}) });
    });

    const rafSpy = vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => {
      cb(performance.now());
      return 1;
    });
    const nowSpy = vi.spyOn(Date, "now").mockReturnValue(Date.now() + 2000);
    await act(async () => {
      scroller.dispatchEvent(new Event("scroll"));
    });
    await flush();
    rafSpy.mockRestore();
    nowSpy.mockRestore();

    expect(location.search).toBe("?tab=memory");
    expect(host.querySelector('[data-settings-v2-tab="memory"]')?.getAttribute("aria-current")).toBe("page");
    expect(JSON.parse(localStorage.getItem("persona.settings.lastPage")!)).toMatchObject({ href: "/settings?tab=memory" });

    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-scroll-mode-toggle]")!.click());
    await flush();
    expect(host.querySelector("[data-settings-v2-stream]")).toBeNull();
    expect(location.search).toBe("?tab=memory");
    expect(host.querySelector("[data-settings-page-title]")?.textContent).toBe("Memory");
    expect(host.querySelector('[data-settings-v2-tab="memory"]')?.getAttribute("aria-current")).toBe("page");
  });
});
