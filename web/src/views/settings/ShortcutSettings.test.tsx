// @vitest-environment jsdom
// Settings › Shortcuts with a command that has no default key: "Switch to computer N" in a browser tab (#23189,
// lib/shortcuts.ts machineChord). The tests run as a browser tab, on Windows / Linux (Ctrl is Mod).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import { getBindings, getConfigured } from "../../lib/shortcuts";
import { resetAllBindings, setBinding, setShortcutEnabled, setShortcutsOn } from "../../lib/shortcuts-edit";
import { SettingsAdvancedReveal } from "./SettingsParts";
import { ShortcutSettings } from "./ShortcutSettings";

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  resetAllBindings();
  history.replaceState(null, "", "/settings?tab=shortcuts");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root.render(<ShortcutSettings />));
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetAllBindings();
  history.replaceState(null, "", "/settings?tab=shortcuts");
  await initI18n("zh-Hans");
});

const flush = async (times = 5) => {
  for (let i = 0; i < times; i++) await act(async () => void await Promise.resolve());
};
const row = (id = "machine") => host.querySelector<HTMLElement>(`[data-settings-row="shortcut-${id}"]`)!;
const scopeGroup = (id: string) => row(id).closest<HTMLElement>("[data-settings-advanced]")!;
const terminalGroup = () => host.querySelector<HTMLElement>('[data-settings-group="shortcuts-terminal"]')!;
const foldedGroups = () => [scopeGroup("jump"), scopeGroup("terminal-chat"), scopeGroup("sidebar-grouping"), terminalGroup()];
const groupToggle = (group: HTMLElement) => group.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
const expectGroupOpen = (group: HTMLElement, open: boolean) => {
  expect(groupToggle(group).getAttribute("aria-expanded")).toBe(String(open));
  expect(group.querySelector(".rounded-card")!.closest("[inert]") !== null).toBe(!open);
};
const settleFold = async () => {
  await act(async () => void await new Promise((resolve) => setTimeout(resolve, 500)));
  await flush();
};
// the row's chord button: its label says what the key is or that it is awaited (the names were read at import, in zh-Hans)
const chordButton = () => [...row().querySelectorAll<HTMLButtonElement>("button")].find((b) => /click to (set one|change)|press the new shortcut/.test(b.getAttribute("aria-label") ?? ""))!;
const press = (key: string, code: string) =>
  act(async () => void chordButton().dispatchEvent(new KeyboardEvent("keydown", { key, code, ctrlKey: true, bubbles: true, cancelable: true })));

it("shows no key for the computers in a browser tab, and records one with the digits", async () => {
  expect(getConfigured().machine).toBe("");
  expect(chordButton().getAttribute("aria-label")).toMatch(/no shortcut, click to set one/);
  expect(chordButton().textContent).toBe("None");
  // as it came: nothing to reset, nothing to clear
  expect(row().querySelector('[aria-label^="Reset"]')).toBeNull();
  expect(row().querySelector('[aria-label^="Clear"]')).toBeNull();

  await act(async () => chordButton().click());
  expect(chordButton().textContent).toBe("Press new shortcut…");
  // a letter is refused: the command takes the digits
  await press("k", "KeyK");
  expect(row().textContent).toContain("Use a number key 1–9 for this one");
  await press("3", "Digit3");
  expect(getConfigured().machine).toBe("Mod+1-9");
  expect(getBindings().machine).toBe("Mod+1-9");
  expect([...chordButton().querySelectorAll("kbd")].map((k) => k.textContent)).toEqual(["Ctrl", "1–9"]);

  // back to its default: no key again
  await act(async () => row().querySelector<HTMLButtonElement>('[aria-label^="Reset"]')!.click());
  expect(getConfigured().machine).toBe("");
  expect(chordButton().textContent).toBe("None");
});

it("keeps a command with no key turned off or on as the user sets it", async () => {
  await act(async () => setShortcutEnabled("machine", false));
  expect(row().textContent).toContain("None");
  expect(row().querySelector('[aria-label^="Reset"]')).not.toBeNull();
  await act(async () => row().querySelector<HTMLButtonElement>('[aria-label^="Reset"]')!.click());
  expect(getConfigured().machine).toBe("");
  expect(row().querySelector('[aria-label^="Reset"]')).toBeNull();
});

it("keeps the main controls direct and folds every catalog with a one-click round trip", async () => {
  const allRow = host.querySelector<HTMLElement>('[data-settings-row="shortcuts-all"]')!;
  const mainGroup = allRow.closest<HTMLElement>("[data-group]")!;
  expect(allRow.closest("[inert]")).toBeNull();
  expect(mainGroup.querySelector('[data-group-title] button[aria-expanded]')).toBeNull();
  const reset = [...mainGroup.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "Reset all")!;
  expect(reset.disabled).toBe(true);

  for (const group of foldedGroups()) expectGroupOpen(group, false);
  for (const group of foldedGroups()) {
    await act(async () => groupToggle(group).click());
    expectGroupOpen(group, true);
  }
  for (const group of foldedGroups()) {
    await act(async () => groupToggle(group).click());
    expect(groupToggle(group).getAttribute("aria-expanded")).toBe("false");
  }
  await settleFold();
  for (const group of foldedGroups()) expectGroupOpen(group, false);
});

it("keeps Enable all and Reset all available without opening a catalog", async () => {
  const allRow = host.querySelector<HTMLElement>('[data-settings-row="shortcuts-all"]')!;
  const mainGroup = allRow.closest<HTMLElement>("[data-group]")!;
  const allSwitch = allRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
  const reset = [...mainGroup.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "Reset all")!;

  await act(async () => setShortcutEnabled("jump", false));
  await flush();
  expect(reset.disabled).toBe(false);
  expectGroupOpen(scopeGroup("jump"), true);
  expect(row("jump").querySelector('[aria-label^="Reset"]')).not.toBeNull();

  await act(async () => allSwitch.click());
  expect(allSwitch.getAttribute("aria-checked")).toBe("false");
  expect(allRow.closest("[inert]")).toBeNull();
  expect(mainGroup.textContent).toContain("All shortcuts are off");

  await act(async () => reset.click());
  await flush();
  expect(reset.disabled).toBe(true);
  expect(allSwitch.getAttribute("aria-checked")).toBe("true");
  expect(row("jump").querySelector('[aria-label^="Reset"]')).toBeNull();
});

it.each(["jump", "terminal-chat", "sidebar-grouping"])("reveals the %s scope on mount when it has a custom shortcut", async (id) => {
  await act(async () => setShortcutEnabled(id, false));
  await act(async () => root.render(<ShortcutSettings key={`custom-${id}`} />));
  await flush();

  expectGroupOpen(scopeGroup(id), true);
  for (const group of foldedGroups()) {
    if (group !== scopeGroup(id)) expectGroupOpen(group, false);
  }
});

it("keeps a scope visible while one of its shortcuts is being recorded", async () => {
  const group = scopeGroup("help");
  await act(async () => groupToggle(group).click());
  const buttons = [...row("help").querySelectorAll<HTMLButtonElement>('button:not([role="switch"])')];
  const recorder = buttons[buttons.length - 1]!;
  await act(async () => recorder.click());
  await flush();

  expect(recorder.textContent).toBe("Press new shortcut…");
  expectGroupOpen(group, true);
  await act(async () => setShortcutEnabled("commands", false));
  await flush();
  expect(recorder.textContent).toBe("Press new shortcut…");
  expectGroupOpen(group, true);
});

it("respects a manual fold during unrelated updates but reveals a newly arriving conflict", async () => {
  await act(async () => setBinding("jump", "Mod+Shift+J"));
  await act(async () => root.render(<ShortcutSettings key="custom-conflict" />));
  await flush();
  const group = scopeGroup("jump");
  expectGroupOpen(group, true);

  await act(async () => groupToggle(group).click());
  await settleFold();
  expectGroupOpen(group, false);
  await act(async () => setShortcutsOn(false));
  await flush();
  expectGroupOpen(group, false);
  await act(async () => setShortcutsOn(true));
  await flush();
  expectGroupOpen(group, false);

  // setBinding is the storage-level writer: it lets this regression construct a duplicate that the recorder would refuse.
  await act(async () => setBinding("commands", "Mod+Shift+J"));
  await flush();
  expectGroupOpen(group, true);
  expect(row("jump").querySelector('[role="alert"]')?.textContent).toContain("Already used by");
  expect(row("commands").querySelector('[role="alert"]')?.textContent).toContain("Already used by");
  expect(row("jump").closest("[inert]")).toBeNull();

  await act(async () => groupToggle(group).click());
  await settleFold();
  expectGroupOpen(group, false);
  await act(async () => setShortcutsOn(false));
  await flush();
  expectGroupOpen(group, false);
});

it.each([
  { anchor: "shortcut-jump", id: "jump" },
  { anchor: "shortcut-terminal-chat", id: "terminal-chat" },
  { anchor: "shortcut-sidebar-grouping", id: "sidebar-grouping" },
  { anchor: "shortcuts-terminal", id: "terminal-find" },
])("reveals the catalog containing a direct #$anchor link", async ({ anchor, id }) => {
  history.replaceState(null, "", `/settings?tab=shortcuts#${anchor}`);
  await act(async () => root.render(<ShortcutSettings key={anchor} />));
  await flush();

  const group = id === "terminal-find" ? terminalGroup() : scopeGroup(id);
  expectGroupOpen(group, true);
  expect(row(id).closest("[inert]")).toBeNull();
});

it("reveals every folded catalog when Modified only selects Shortcuts", async () => {
  await act(async () => root.render(
    <SettingsAdvancedReveal.Provider value={true}>
      <ShortcutSettings key="modified-only" />
    </SettingsAdvancedReveal.Provider>,
  ));
  await flush();

  for (const group of foldedGroups()) expectGroupOpen(group, true);
});
