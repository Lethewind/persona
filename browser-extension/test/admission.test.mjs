import assert from "node:assert/strict";
import test from "node:test";
import { setImmediate } from "node:timers/promises";
import { STORAGE_KEYS } from "../lib/storage.js";

const hubUrl = "https://hub.example.com";
const upgrades = [["app_too_old", "errorUpdateExtension"], ["hub_too_old", "errorUpdateServer"]];
const conflict = (code) => Response.json({ code, error: "remote detail" }, { status: 409 });

function installChrome(t, storage) {
  globalThis.chrome = {
    i18n: { getMessage: (key) => key },
    storage: { local: {
      get: async () => storage,
      remove: async (keys) => keys.forEach((key) => delete storage[key]),
    } },
  };
  t.after(() => { delete globalThis.chrome; });
}

test("background routes upgrade guidance through destination, preparation and submission errors", async (t) => {
  installChrome(t, { [STORAGE_KEYS.hubUrl]: hubUrl, [STORAGE_KEYS.token]: "fixture", [STORAGE_KEYS.deviceId]: "browser" });
  let receive;
  const event = { addListener() {} };
  chrome.storage.onChanged = event;
  chrome.contextMenus = { onClicked: event };
  chrome.runtime = { onInstalled: event, onStartup: event, onMessage: { addListener(fn) { receive = fn; } } };
  await import("../background.js");
  const send = (message) => new Promise((resolve) => receive(message, {}, resolve));
  const target = { hubUrl, machineId: "box", sessionId: "chat" };
  const { attempt } = await send({ type: "persona.prepareComment", text: "a note", target });
  const submit = { type: "persona.submitComment", attempt };
  let refusal;
  t.mock.method(globalThis, "fetch", async () => conflict(refusal));
  for (const [code, error] of upgrades) {
    refusal = code;
    for (const message of [
      { type: "persona.listDestinations" }, { type: "persona.prepareComment", text: "a note" },
      submit, { ...submit, retry: true },
    ]) {
      assert.deepEqual(await send(message), { ok: false, preserveOpId: false, error });
    }
  }
  refusal = "annotation_target_unavailable";
  assert.deepEqual(await send(submit), { ok: false, preserveOpId: false, error: "errorTargetUnavailable" });
  assert.deepEqual(await send({ ...submit, retry: true }), { ok: false, preserveOpId: true, error: "errorSendUncertain" });
});

// Opening a popup with an unfinished pairing polls immediately. Drive the actual
// popup listeners and advance the clock without waiting for a real poll interval.
async function openPopup(t, fetchFn) {
  const storage = { [STORAGE_KEYS.pendingPairing]: { hubUrl, id: "request", secret: "fixture" } };
  installChrome(t, storage);
  t.mock.method(globalThis, "fetch", fetchFn);
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const elements = {};
  globalThis.document = {
    head: { append() {} }, createElement: () => ({}),
    querySelector: () => null, querySelectorAll: () => [],
    getElementById: (id) => elements[id] ??= {
      addEventListener(type, fn) { this[type] = fn; },
      focus() {},
    },
  };
  globalThis.window = { addEventListener() {} };
  t.after(() => { delete globalThis.document; delete globalThis.window; });
  await import(`../popup.js?${t.name}`);
  await setImmediate();
  return { elements, storage };
}

for (const [code, key] of upgrades) {
  test(`popup stops polling on ${code} and forgets the pending challenge`, async (t) => {
    let polls = 0;
    const { elements, storage } = await openPopup(t, async () => {
      polls++;
      return conflict(code);
    });
    t.mock.timers.tick(3000);
    assert.equal(polls, 1);
    assert.equal(storage[STORAGE_KEYS.pendingPairing], undefined);
    assert.equal(elements["view-setup"].hidden, false);
    assert.equal(elements["setup-error"].textContent, key);
    assert.equal(elements["hub-url-input"].value, hubUrl);
  });
}

test("a transient poll retries, but a confirmation refusal invalidates even an in-flight poll", async (t) => {
  const pending = Promise.withResolvers();
  let polls = 0;
  const { elements, storage } = await openPopup(t, async (url) => {
    if (url.endsWith("/confirm")) return conflict("hub_too_old");
    if (++polls === 1) throw new Error("offline");
    if (polls === 2) return Response.json({ state: "confirm" });
    return pending.promise;
  });
  t.mock.timers.tick(1500);
  await setImmediate();
  assert.equal(elements["confirm-form"].hidden, false);
  t.mock.timers.tick(1500);
  assert.equal(polls, 3);
  elements["confirm-number"].value = "42";
  await elements["confirm-form"].submit({ preventDefault() {} });
  pending.resolve(Response.json({ state: "scanned" }));
  await setImmediate();
  t.mock.timers.tick(3000);
  assert.equal(polls, 3);
  assert.equal(elements["qr-status"].textContent, "");
  assert.equal(elements["setup-error"].textContent, "errorUpdateServer");
  assert.equal(storage[STORAGE_KEYS.pendingPairing], undefined);
});

for (const [label, confirmReply, expectedError] of [
  ["voided", () => Response.json({ state: "voided", error: "voided" }, { status: 400 }), "popupQrVoided"],
  ["expired (410)", () => Response.json({ error: "expired" }, { status: 410 }), "popupQrExpired"],
]) {
  test(`confirm ${label} invalidates an in-flight poll so it cannot reopen confirmForm or restart polling`, async (t) => {
    const pending = Promise.withResolvers();
    let polls = 0;
    const { elements, storage } = await openPopup(t, async (url) => {
      if (url.endsWith("/confirm")) return confirmReply();
      if (++polls === 1) return Response.json({ state: "confirm" });
      return pending.promise;
    });
    assert.equal(elements["confirm-form"].hidden, false);
    t.mock.timers.tick(1500);
    assert.equal(polls, 2);
    elements["confirm-number"].value = "42";
    await elements["confirm-form"].submit({ preventDefault() {} });
    assert.equal(elements["confirm-form"].hidden, true);
    assert.equal(elements["qr-error"].textContent, expectedError);
    assert.equal(storage[STORAGE_KEYS.pendingPairing], undefined);

    // Late resolution of the already in-flight poll must not re-open confirmForm or restart polling.
    pending.resolve(Response.json({ state: "confirm" }));
    await setImmediate();
    t.mock.timers.tick(3000);
    assert.equal(polls, 2);
    assert.equal(elements["confirm-form"].hidden, true);
    assert.equal(elements["qr-error"].textContent, expectedError);
  });
}

test("poll denied invalidates an in-flight confirmation so its late error cannot overwrite the terminal state", async (t) => {
  const pendingConfirm = Promise.withResolvers();
  let polls = 0;
  const { elements, storage } = await openPopup(t, async (url) => {
    if (url.endsWith("/confirm")) return pendingConfirm.promise;
    if (++polls === 1) return Response.json({ state: "confirm" });
    return Response.json({ state: "denied" });
  });
  elements["confirm-number"].value = "42";
  const confirmTask = elements["confirm-form"].submit({ preventDefault() {} });
  t.mock.timers.tick(1500);
  await setImmediate();
  assert.equal(elements["confirm-form"].hidden, true);
  assert.equal(elements["qr-error"].textContent, "popupQrDenied");
  assert.equal(storage[STORAGE_KEYS.pendingPairing], undefined);

  pendingConfirm.reject(new Error("late network error"));
  await confirmTask;
  assert.equal(elements["qr-error"].textContent, "popupQrDenied");
  assert.equal(elements["confirm-form"].hidden, true);
});
