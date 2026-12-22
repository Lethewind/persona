import assert from "node:assert/strict";
import { setImmediate } from "node:timers/promises";
import test from "node:test";
import "../lib/actions.js";
import "../lib/destination-picker.js";

const { popup, shortcuts } = globalThis.PersonaActions;

// Exercise the real module's DOM bindings, storage writes and tab dispatch.
test("connected popup retains navigation and explicit comments with every optional entry off", async t => {
  const elements = new Map(), bindings = [], opened = [], sent = [];
  const data = { "persona.hubUrl": "https://hub.example.com", "persona.deviceToken": "fixture" };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      addEventListener(event, handler) {
        bindings.push([id, event]);
        this[event] = handler;
      },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} }, createElement: () => ({}),
  };
  globalThis.window = { addEventListener() {}, close() {} };
  globalThis.chrome = {
    storage: { local: { get: async () => data, set: async patch => Object.assign(data, patch) } },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([{ name: shortcuts.toggle.command, shortcut: "Ctrl+Alt+K" }]) },
    tabs: {
      create: ({ url }) => opened.push(url),
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: (_, message) => { sent.push(message.type); return { ok: true }; },
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {} }));
  t.after(() => { delete globalThis.chrome; delete globalThis.document; delete globalThis.window; });
  await import("../popup.js");
  await setImmediate();
  const expected = Object.values(popup).filter(control => control.event).map(({ elementId, event }) => [elementId, event]);
  expected.push(["confirm-number", "input"], ["url-rules-list", "input"], ["url-rules-mode", "change"]);
  assert.deepEqual(bindings.sort(), expected.sort());

  const set = async (id, checked) => {
    element(id).checked = checked;
    await element(id).change();
  };
  for (const [id, key] of [
    [popup.toggleSelectionBtn.elementId, "persona.showSelectionButton"], [popup.toggleContextMenus.elementId, "persona.contextMenusEnabled"],
    [popup.toggleAnnotateBtn.elementId, "persona.annotateEnabled"], [popup.toggleInPageHotkeys.elementId, "persona.inPageHotkeys"],
  ]) {
    assert.equal(element(id).checked, false);
    await set(id, true);
    assert.equal(data[key], true);
    if (id === popup.toggleInPageHotkeys.elementId) {
      assert.equal(element(shortcuts.toggle.label).textContent, "Ctrl+Alt+K");
      assert.equal(element(shortcuts.toggle.label).closest().hidden, false);
      assert.equal(element(shortcuts.annotate.label).closest().hidden, true);
    }
    await set(id, false);
    assert.equal(data[key], false);
  }
  assert.equal(element("view-connected").hidden, false);
  assert.equal(element(popup.pickElementBtn.elementId).hidden, true);
  assert.equal(element(shortcuts.toggle.label).closest().hidden, true);
  assert.equal(element(".shortcuts-hint").hidden, true);
  element(popup.pickElementBtn.elementId).click();
  element(popup.openPersonaBtn.elementId).click();
  element(popup.shortcutsSettingsBtn.elementId).click();
  assert.deepEqual(opened, [data["persona.hubUrl"], "chrome://extensions/shortcuts"]);
  await element(popup.commentForm.elementId).submit({ preventDefault() {} });
  assert.deepEqual(sent, ["persona.getDestination", popup.commentForm.message]);
});

test("changing URL rules mode within the input debounce window does not cancel saving edited rules", async t => {
  const elements = new Map();
  const data = { "persona.hubUrl": "https://hub.example.com", "persona.deviceToken": "fixture" };
  const element = id => {
    if (!elements.has(id)) elements.set(id, {
      classList: { toggle() {} },
      dataset: {},
      closest: () => element(id + "-line"),
      replaceChildren() {},
      appendChild() {},
      addEventListener(event, handler) { this[event] = handler; },
    });
    return elements.get(id);
  };
  globalThis.document = {
    getElementById: element, querySelector: element, querySelectorAll: () => [],
    head: { append() {} },
    createElement: () => ({
      className: "", textContent: "",
      setAttribute() {}, addEventListener() {}, append() {},
    }),
  };
  globalThis.window = { addEventListener() {}, close() {} };
  globalThis.chrome = {
    storage: { local: { get: async () => data, set: async patch => Object.assign(data, patch) } },
    i18n: { getUILanguage: () => "en", getMessage: key => key },
    runtime: {},
    commands: { getAll: cb => cb([]) },
    tabs: {
      create() {},
      query: (_, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: () => ({ ok: true }),
    },
  };
  t.mock.method(globalThis.PersonaDestinationPicker, "create", () => ({ setSelected() {}, setDisabled() {}, dispose() {} }));
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.after(() => { delete globalThis.chrome; delete globalThis.document; delete globalThis.window; });
  await import("../popup.js?url-rules-timer");
  await setImmediate();

  // Type a new URL rule, then switch mode before the 350ms debounce fires.
  element("url-rules-list").value = "docs.example.com";
  element("url-rules-list").input();
  element("url-rules-mode").value = "whitelist";
  await element("url-rules-mode").change();
  assert.equal(data["persona.urlRulesMode"], "whitelist");
  assert.equal(element("url-rules-saved").hidden, false);

  t.mock.timers.tick(350);
  await setImmediate();
  assert.equal(data["persona.urlRulesList"], "docs.example.com", "mode change flash must not cancel pending debounced rulesText save");
  assert.equal(element("url-rules-saved").hidden, false);

  t.mock.timers.tick(1400);
  assert.equal(element("url-rules-saved").hidden, true);
});
