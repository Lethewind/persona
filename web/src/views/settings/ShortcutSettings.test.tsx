// @vitest-environment jsdom
// Settings › Shortcuts with a command that has no default key: "Switch to computer N" in a browser tab (#23189,
// lib/shortcuts.ts machineChord). The tests run as a browser tab, on Windows / Linux (Ctrl is Mod).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import { getBindings, getConfigured } from "../../lib/shortcuts";
import { resetAllBindings, setShortcutEnabled } from "../../lib/shortcuts-edit";
import { ShortcutSettings } from "./ShortcutSettings";

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  resetAllBindings();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root.render(<ShortcutSettings />));
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetAllBindings();
  await initI18n("zh-Hans");
});

const row = () => host.querySelector<HTMLElement>('[data-settings-row="shortcut-machine"]')!;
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
