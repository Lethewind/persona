import test from "node:test";
import assert from "node:assert/strict";
import "../lib/actions.js";
import "../lib/hotkeys.js";

const H = globalThis.PersonaHotkeys;

function evt(over = {}) {
  return {
    key: "e",
    ctrlKey: false,
    metaKey: false,
    shiftKey: true,
    altKey: false,
    target: { nodeType: 1, tagName: "BODY" },
    ...over,
  };
}

test("resolveHotkeyAction maps the default annotate/toggle chords per platform", () => {
  assert.equal(H.resolveHotkeyAction(evt({ key: "e", metaKey: true }), { isMac: true }), "annotate");
  assert.equal(H.resolveHotkeyAction(evt({ key: "P", metaKey: true }), { isMac: true }), "toggle");
  assert.equal(H.resolveHotkeyAction(evt({ key: "e", ctrlKey: true }), { isMac: false }), "annotate");
  assert.equal(H.resolveHotkeyAction(evt({ key: "p", ctrlKey: true }), { isMac: false }), "toggle");
});

test("default annotate chord is Mod+Shift+E (A is reserved by Chromium tab search)", () => {
  assert.equal(H.defaultBindings(false).annotate.key, "e");
  assert.equal(H.defaultBindings(true).annotate.key, "e");
});

test("resolveHotkeyAction rejects missing modifier, missing shift, alt combos and wrong keys", () => {
  assert.equal(H.resolveHotkeyAction(evt({ metaKey: false }), { isMac: true }), null);
  assert.equal(H.resolveHotkeyAction(evt({ metaKey: true, shiftKey: false }), { isMac: true }), null);
  assert.equal(H.resolveHotkeyAction(evt({ ctrlKey: true, altKey: true }), { isMac: false }), null);
  assert.equal(H.resolveHotkeyAction(evt({ key: "x", ctrlKey: true }), { isMac: false }), null);
  // On Mac the primary modifier is Cmd; a Ctrl-only chord is not the fallback.
  assert.equal(H.resolveHotkeyAction(evt({ ctrlKey: true }), { isMac: true }), null);
  assert.equal(H.resolveHotkeyAction(evt({ metaKey: true, ctrlKey: true }), { isMac: true }), null);
});

test("resolveHotkeyAction never hijacks typing in fields or contenteditable", () => {
  assert.equal(
    H.resolveHotkeyAction(evt({ ctrlKey: true, target: { nodeType: 1, tagName: "TEXTAREA" } }), { isMac: false }),
    null,
  );
  assert.equal(
    H.resolveHotkeyAction(evt({ metaKey: true, target: { nodeType: 1, tagName: "INPUT", isContentEditable: false } }), { isMac: true }),
    null,
  );
  assert.equal(
    H.resolveHotkeyAction(evt({ ctrlKey: true, target: { nodeType: 1, tagName: "DIV", isContentEditable: true } }), { isMac: false }),
    null,
  );
});

test("resolveHotkeyAction inspects event.composedPath() for Shadow DOM editable fields", () => {
  const shadowHost = { nodeType: 1, tagName: "DIV", isContentEditable: false };
  const shadowTextarea = { nodeType: 1, tagName: "TEXTAREA", isContentEditable: false };
  const shadowInput = { nodeType: 1, tagName: "INPUT", isContentEditable: false };
  const shadowEditable = { nodeType: 1, tagName: "DIV", isContentEditable: true };
  const shadowButton = { nodeType: 1, tagName: "BUTTON", isContentEditable: false };

  assert.equal(
    H.resolveHotkeyAction(
      evt({ ctrlKey: true, target: shadowHost, composedPath: () => [shadowTextarea, shadowHost] }),
      { isMac: false },
    ),
    null,
  );
  assert.equal(
    H.resolveHotkeyAction(
      evt({ metaKey: true, target: shadowHost, composedPath: () => [shadowInput, shadowHost] }),
      { isMac: true },
    ),
    null,
  );
  assert.equal(
    H.resolveHotkeyAction(
      evt({ ctrlKey: true, target: shadowHost, composedPath: () => [shadowEditable, shadowHost] }),
      { isMac: false },
    ),
    null,
  );
  assert.equal(
    H.resolveHotkeyAction(
      evt({ ctrlKey: true, target: shadowHost, composedPath: () => [shadowButton, shadowHost] }),
      { isMac: false },
    ),
    "annotate",
  );
});

test("enabled:false disables the fallback entirely", () => {
  assert.equal(H.resolveHotkeyAction(evt({ ctrlKey: true }), { isMac: false, enabled: false }), null);
});

test("parseShortcut reads chrome.commands strings including Mac glyphs", () => {
  assert.deepEqual(H.parseShortcut("Ctrl+Shift+P"), { key: "p", ctrl: true, meta: false, alt: false, shift: true });
  assert.deepEqual(H.parseShortcut("⌘⇧E"), { key: "e", ctrl: false, meta: true, alt: false, shift: true });
  assert.equal(H.parseShortcut(""), null);
  assert.equal(H.parseShortcut("Not set"), null);
});

test("resolveHotkeyAction follows a parsed real binding (rebind to Ctrl+Alt+G)", () => {
  const b = H.parseShortcut("Ctrl+Alt+G");
  assert.equal(
    H.resolveHotkeyAction(
      { key: "g", ctrlKey: true, altKey: true, shiftKey: false, metaKey: false, target: { nodeType: 1, tagName: "BODY" } },
      { isMac: false, bindings: { annotate: b } },
    ),
    "annotate",
  );
  assert.equal(
    H.resolveHotkeyAction(evt({ key: "e", ctrlKey: true }), { isMac: false, bindings: { annotate: b } }),
    null,
  );
});

test("isMacPlatform sniffs navigator platform/userAgent", () => {
  assert.equal(H.isMacPlatform({ platform: "MacIntel" }), true);
  assert.equal(H.isMacPlatform({ userAgent: "Mozilla (Macintosh; Intel Mac OS X 10_15_7)" }), true);
  assert.equal(H.isMacPlatform({ platform: "Linux x86_64" }), false);
});

test("only catalog chords resolve, including after a user rebinds a command", () => {
  const { shortcuts } = globalThis.PersonaActions;
  const commands = [{ name: shortcuts.toggle.command, shortcut: "Ctrl+Alt+K" }, { name: "extra", shortcut: "Ctrl+Alt+J" }];
  for (const isMac of [false, true]) {
    const bindings = H.commandBindings(commands, isMac);
    assert.deepEqual(Object.keys(bindings), Object.keys(shortcuts));
    assert.deepEqual(bindings.toggle, H.parseShortcut("Ctrl+Alt+K"));
    assert.deepEqual(bindings.annotate, H.defaultBindings(isMac).annotate);
    assert.equal(H.resolveHotkeyAction(evt({ key: "p", metaKey: isMac, ctrlKey: !isMac }), { isMac, bindings }), null);
    bindings.extra = H.parseShortcut("Ctrl+Alt+J");
    const chord = key => evt({ key, ctrlKey: true, altKey: true, shiftKey: false });
    assert.equal(H.resolveHotkeyAction(chord("j"), { isMac, bindings }), null);
    assert.equal(H.resolveHotkeyAction(chord("k"), { isMac, bindings }), "toggle");
  }
});

test("the resolver accepts exactly the catalog's default chords on each platform", () => {
  const { shortcuts } = globalThis.PersonaActions;
  const keys = [..."abcdefghijklmnopqrstuvwxyz0123456789 ", "Enter", "Escape", "ArrowUp", "ArrowDown"];
  for (const isMac of [false, true]) {
    const expected = Object.fromEntries(Object.entries(shortcuts).map(([name, { key }]) => [key, name]));
    for (let mask = 0; mask < 16; mask++) {
      const mods = { ctrlKey: !!(mask & 1), metaKey: !!(mask & 2), shiftKey: !!(mask & 4), altKey: !!(mask & 8) };
      const primaryShift = mask === (isMac ? 6 : 5);
      for (const key of keys) {
        const action = H.resolveHotkeyAction(evt({ key, ...mods }), { isMac });
        assert.equal(action, primaryShift ? expected[key] ?? null : null, JSON.stringify({ isMac, key, ...mods }));
      }
    }
  }
});
