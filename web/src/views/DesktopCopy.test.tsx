// @vitest-environment jsdom
// Verifies desktop vs browser client-facing copy across AssistantSwitcherMenu, DisconnectConfirm,
// Settings About / Devices / Language / Search, Login, and PasswordLogin when window.personaDesktop is toggled.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  Object.defineProperty(window, "isSecureContext", { value: true, configurable: true, writable: true });
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const apiMock = vi.hoisted(() => ({
  fn: vi.fn<(path: string, init?: { method?: string; signal?: AbortSignal }) => Promise<unknown>>(),
}));

vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  api: (path: string, init?: { method?: string; signal?: AbortSignal }) => apiMock.fn(path, init),
}));

vi.mock("./BrowserLoginQR", () => ({ BrowserLoginQR: () => null }));
vi.mock("./Hubs", () => ({ OtherHubs: () => null }));
vi.mock("./settings/ConnectDevice", () => ({ ConnectDevice: () => null }));
vi.mock("./settings/BrowserExtensionCard", () => ({
  BrowserExtensionCard: ({ children }: { children?: React.ReactNode }) => <div>{children}</div>,
}));

import { initI18n, t } from "../i18n";
import { isDesktopApp } from "../lib/desktop-runtime";
import { AssistantSwitcherMenu } from "./AssistantSwitcherMenu";
import { DisconnectConfirm } from "./DisconnectConfirm";
import { Login } from "./Login";
import { PasswordLoginView } from "./PasswordLogin";
import { About } from "./settings/About";
import { AccountLanguageRow } from "./settings/AccountLanguageRow";
import { Devices } from "./settings/Devices";
import { LanguageRow } from "./settings/LanguageRow";
import { SEARCH_INDEX, searchSettings } from "./settings/search";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async (times = 6) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setDesktop(on: boolean) {
  if (on) {
    Object.defineProperty(window, "personaDesktop", { value: { version: 1 }, configurable: true, writable: true });
  } else {
    Reflect.deleteProperty(window, "personaDesktop");
  }
}

beforeEach(async () => {
  setDesktop(false);
  await initI18n("zh-Hans");
  apiMock.fn.mockReset().mockResolvedValue({});
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setDesktop(false);
  vi.unstubAllGlobals();
});

describe("isDesktopApp runtime detection", () => {
  it("reads window.personaDesktop dynamically on every call without module-level caching", () => {
    expect(isDesktopApp()).toBe(false);
    vi.stubGlobal("personaDesktop", { version: 1 });
    expect(isDesktopApp()).toBe(true);
    vi.unstubAllGlobals();
    expect(isDesktopApp()).toBe(false);
    setDesktop(true);
    expect(isDesktopApp()).toBe(true);
    setDesktop(false);
    expect(isDesktopApp()).toBe(false);
  });
});

describe("desktop vs browser copy across client surfaces", () => {
  it.each(["en", "zh-Hans", "ja"] as const)("switches AssistantSwitcherMenu disconnect copy in %s", async (lang) => {
    await initI18n(lang);

    const renderMenu = () =>
      act(() =>
        root.render(
          <AssistantSwitcherMenu
            mode="sidebar"
            anchor={host}
            onClose={() => {}}
            hasAssistant={false}
            roster={null}
            current=""
            badges={{}}
            now={0}
            onSwitch={() => {}}
            onShowCode={() => {}}
            onNewAssistant={() => {}}
            otherHubs={[]}
            onDisconnect={() => {}}
          />,
        ),
      );

    setDesktop(false);
    renderMenu();
    let items = [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent ?? "");
    expect(items.some((text) => text.includes(t("sidebar.disconnect")))).toBe(true);
    expect(items.some((text) => text.includes(t("sidebar.disconnect_app")))).toBe(false);

    setDesktop(true);
    renderMenu();
    items = [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent ?? "");
    expect(items.some((text) => text.includes(t("sidebar.disconnect_app")))).toBe(true);
    expect(items.some((text) => text.includes(t("sidebar.disconnect")))).toBe(false);
  });

  it.each(["en", "zh-Hans", "ja"] as const)("switches DisconnectConfirm confirm, failure, and nothing-to-revoke copy in %s", async (lang) => {
    await initI18n(lang);
    const noop = () => {};
    const dialogText = () => [...document.querySelectorAll('[role="dialog"]')].map((el) => el.textContent ?? "").join("\n");

    // Browser confirm
    setDesktop(false);
    act(() => root.render(<DisconnectConfirm open busy={false} onCancel={noop} onConfirm={noop} problem={null} onProblemClose={noop} onSignOut={noop} />));
    expect(dialogText()).toContain(t("disconnect-confirm.title"));
    expect(dialogText()).toContain(t("disconnect-confirm.body"));

    // Desktop confirm
    setDesktop(true);
    act(() => root.render(<DisconnectConfirm open busy={false} onCancel={noop} onConfirm={noop} problem={null} onProblemClose={noop} onSignOut={noop} />));
    expect(dialogText()).toContain(t("disconnect-confirm.title_app"));
    expect(dialogText()).toContain(t("disconnect-confirm.body_app"));
    expect(dialogText()).not.toContain(t("disconnect-confirm.title"));

    // Browser failed revoke
    setDesktop(false);
    act(() => root.render(<DisconnectConfirm open={false} busy={false} onCancel={noop} onConfirm={noop} problem={{ error: "HTTP 503", id: "tok_1" }} onProblemClose={noop} onSignOut={noop} />));
    expect(dialogText()).toContain(t("disconnect.failed_title"));
    expect(dialogText()).toContain(t("disconnect.failed_body"));

    // Desktop failed revoke
    setDesktop(true);
    act(() => root.render(<DisconnectConfirm open={false} busy={false} onCancel={noop} onConfirm={noop} problem={{ error: "HTTP 503", id: "tok_1" }} onProblemClose={noop} onSignOut={noop} />));
    expect(dialogText()).toContain(t("disconnect.failed_title_app"));
    expect(dialogText()).toContain(t("disconnect.failed_body_app"));
    expect(dialogText()).not.toContain(t("disconnect.failed_title"));

    // Browser nothing to revoke
    setDesktop(false);
    act(() => root.render(<DisconnectConfirm open={false} busy={false} onCancel={noop} onConfirm={noop} problem={{ nothing: true }} onProblemClose={noop} onSignOut={noop} />));
    expect(dialogText()).toContain(t("disconnect.nothing_body"));

    // Desktop nothing to revoke
    setDesktop(true);
    act(() => root.render(<DisconnectConfirm open={false} busy={false} onCancel={noop} onConfirm={noop} problem={{ nothing: true }} onProblemClose={noop} onSignOut={noop} />));
    expect(dialogText()).toContain(t("disconnect.nothing_body_app"));
    expect(dialogText()).not.toContain(t("disconnect.nothing_body"));
  });

  it.each(["en", "zh-Hans", "ja"] as const)("switches About card copy and hides PWA InstallRow on desktop in %s", async (lang) => {
    await initI18n(lang);

    setDesktop(false);
    act(() => root.render(<About />));
    const browserToggle = host.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded="false"]')!;
    act(() => browserToggle.click());
    expect(host.textContent).toContain(t("settings.this_browser"));
    expect(host.textContent).toContain(t("settings.this_browser_footer"));
    expect(host.textContent).toContain(t("settings.disconnect_browser"));
    expect(host.querySelector('[data-settings-row="install-app"]')).not.toBeNull();

    setDesktop(true);
    act(() => root.render(<About />));
    expect(host.textContent).toContain(t("settings.this_app"));
    expect(host.textContent).toContain(t("settings.this_app_footer"));
    expect(host.textContent).toContain(t("settings.disconnect_app"));
    expect(host.textContent).not.toContain(t("settings.this_browser"));
    expect(host.textContent).not.toContain(t("settings.disconnect_browser"));
    expect(host.querySelector('[data-settings-row="install-app"]')).toBeNull();
  });

  it.each(["en", "zh-Hans", "ja"] as const)("switches Devices current-client pill label in %s", async (lang) => {
    await initI18n(lang);
    apiMock.fn.mockResolvedValue({
      current: "tok-cur",
      online: ["tok-cur"],
      tokens: [{ id: "tok-cur", name: "My Client", kind: "web", role: "full" }],
    });

    setDesktop(false);
    act(() => root.render(<Devices />));
    await flush();
    expect(host.textContent).toContain(t("settings.this_browser"));
    expect(host.textContent).not.toContain(t("settings.this_app"));

    setDesktop(true);
    act(() => root.render(<Devices />));
    await flush();
    expect(host.textContent).toContain(t("settings.this_app"));
    expect(host.textContent).not.toContain(t("settings.this_browser"));
  });

  it.each(["en", "zh-Hans", "ja"] as const)("updates settings search index dynamically between browser and desktop in %s", async (lang) => {
    await initI18n(lang);

    setDesktop(false);
    expect(SEARCH_INDEX.some((g) => g.anchor === "install-app")).toBe(true);
    expect(searchSettings(t("settings.this_browser")).groups).toContainEqual(
      expect.objectContaining({ tab: "general", anchor: "this-browser", group: t("settings.this_browser") }),
    );
    expect(searchSettings(t("settings.disconnect_browser")).groups).toContainEqual(
      expect.objectContaining({ tab: "general", anchor: "disconnect", group: t("settings.disconnect_browser") }),
    );

    setDesktop(true);
    expect(SEARCH_INDEX.some((g) => g.anchor === "install-app")).toBe(false);
    expect(searchSettings(t("settings.this_app")).groups).toContainEqual(
      expect.objectContaining({ tab: "general", anchor: "this-browser", group: t("settings.this_app") }),
    );
    expect(searchSettings(t("settings.disconnect_app")).groups).toContainEqual(
      expect.objectContaining({ tab: "general", anchor: "disconnect", group: t("settings.disconnect_app") }),
    );
  });

  it("switches Login, PasswordLoginView, and Language row hints between browser and desktop", async () => {
    await initI18n("zh-Hans");
    apiMock.fn.mockImplementation((path) =>
      path === "/settings/account-language" ? Promise.resolve({ locale: "zh-Hans", configured: true }) : Promise.resolve({}),
    );

    const renderAll = () =>
      act(() =>
        root.render(
          <>
            <Login onDone={() => {}} />
            <PasswordLoginView
              native={null}
              mode="password"
              passwordEnabled
              loading={false}
              busy={false}
              token=""
              error=""
              appCallback=""
              onTokenChange={() => {}}
              onSubmit={(e) => e.preventDefault()}
              onToggleMode={() => {}}
            />
            <LanguageRow />
            <AccountLanguageRow />
          </>,
        ),
      );

    setDesktop(false);
    renderAll();
    await flush();
    expect(host.textContent).toContain(t("login.help_intro"));
    expect(host.textContent).toContain(t("login.credential_note"));
    expect(host.textContent).toContain(t("login.master_warning"));
    expect(host.textContent).toContain(t("password.browser_credential"));
    expect(host.textContent).toContain(t("language.hint"));
    expect(host.textContent).toContain(t("language.account_hint"));

    setDesktop(true);
    renderAll();
    await flush();
    expect(host.textContent).toContain(t("login.help_intro_app"));
    expect(host.textContent).toContain(t("login.credential_note_app"));
    expect(host.textContent).toContain(t("login.master_warning_app"));
    expect(host.textContent).toContain(t("password.app_credential"));
    expect(host.textContent).toContain(t("language.hint_app"));
    expect(host.textContent).toContain(t("language.account_hint_app"));
    expect(host.textContent).not.toContain(t("password.browser_credential"));
    expect(host.textContent).not.toContain(t("language.hint"));
  });
});
