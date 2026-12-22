import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const read = (path) => readFileSync(new URL(`../${path}`, import.meta.url), "utf8");

function makeNode(tag) {
  const children = [];
  const selectors = new Map();
  const node = {
    tagName: tag.toUpperCase(),
    isConnected: true,
    style: {
      setProperty() {},
      removeProperty() {},
    },
    classList: {
      add() {},
      remove() {},
      toggle() {},
    },
    setAttribute() {},
    addEventListener() {},
    contains() { return false; },
    remove() { this.isConnected = false; },
    append(...items) { children.push(...items); },
    appendChild(item) { children.push(item); return item; },
    insertBefore(item) { children.push(item); return item; },
    focus() {},
    querySelector(sel) {
      if (sel === "img") return children.find((c) => c.tagName === "IMG") || null;
      if (!selectors.has(sel)) selectors.set(sel, makeNode("div"));
      return selectors.get(sel);
    },
    querySelectorAll() { return []; },
    attachShadow() { return makeNode("shadow"); },
  };
  return node;
}

async function runCropScenario({ rect, viewport = { width: 1000, height: 800, dpr: 2 } }) {
  const draws = [];
  const listeners = new Map();
  const targetEl = {
    nodeType: 1,
    tagName: "ARTICLE",
    id: "post",
    isConnected: true,
    classList: [],
    getAttribute: () => null,
    innerText: "Article body",
    getBoundingClientRect: () => ({
      x: rect.x,
      y: rect.y,
      width: rect.width,
      height: rect.height,
    }),
  };

  const document = {
    hidden: false,
    title: "Test Page",
    documentElement: makeNode("html"),
    elementFromPoint: () => targetEl,
    addEventListener(type, fn) { listeners.set(type, fn); },
    removeEventListener(type) { listeners.delete(type); },
    createElement(tag) {
      if (tag === "canvas") {
        const canvas = {
          width: 0,
          height: 0,
          getContext() {
            return {
              drawImage(img, sx, sy, sw, sh, dx, dy, dw, dh) {
                draws.push({ imgW: img.width, imgH: img.height, sx, sy, sw, sh, dx, dy, dw, dh, canvasW: canvas.width, canvasH: canvas.height });
              },
            };
          },
          toDataURL() { return "data:image/jpeg;base64,AAAA"; },
        };
        return canvas;
      }
      return makeNode(tag);
    },
  };

  class FakeImage {
    set src(value) {
      this._src = value;
      this.width = viewport.width * viewport.dpr;
      this.height = viewport.height * viewport.dpr;
      queueMicrotask(() => this.onload?.());
    }
  }

  const world = vm.createContext({
    document,
    Image: FakeImage,
    URL,
    DOMRect: class { constructor(x, y, width, height) { Object.assign(this, { x, y, width, height }); } },
    location: { href: "https://example.com/article" },
    innerWidth: viewport.width,
    innerHeight: viewport.height,
    scrollX: 0,
    scrollY: 0,
    devicePixelRatio: viewport.dpr,
    setTimeout: (fn, ms = 0) => {
      if (ms < 500) queueMicrotask(fn);
      return 1;
    },
    clearTimeout() {},
    chrome: {
      i18n: { getMessage: (k) => k },
      runtime: {
        id: "test-ext",
        sendMessage(_msg, cb) {
          queueMicrotask(() => cb({ ok: true, dataUrl: "data:image/png;base64,FULL" }));
        },
      },
    },
    PersonaExtensionTheme: { apply() {} },
    PersonaDestinationPicker: { css: "" },
    PersonaDrafts: {
      hideForCapture: () => () => {},
      destinationControl: () => ({ section: makeNode("div"), setDisabled() {}, dispose() {} }),
      sender: () => ({ locked: () => false, send: async () => ({ ok: true }) }),
      destination: () => null,
    },
  });
  world.globalThis = world;
  world.window = world;

  for (const script of ["lib/compatibility.js", "lib/annotation-logic.js", "annotation-mode.js"]) {
    vm.runInContext(read(script), world, { filename: script });
  }

  assert.equal(world.__personaStartAnnotation(), true);
  listeners.get("mouseup")({
    button: 0,
    clientX: 100,
    clientY: 100,
    shiftKey: false,
    composedPath: () => [],
    preventDefault() {},
    stopPropagation() {},
  });
  // Flush microtasks for capture delay, screenshot callback, FakeImage onload, and crop.
  for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r));
  world.__personaStopAnnotation();
  return draws;
}

test("cropScreenshot clips negative top/left off-screen bounds to the visible element portion", async () => {
  // Element spans x=[-100..200], y=[-400..200] in a 1000x800 viewport at dpr=2 (image 2000x1600).
  // Visible intersection is x=[0..200], y=[0..200] -> device pixels (0, 0, 400, 400).
  const draws = await runCropScenario({ rect: { x: -100, y: -400, width: 300, height: 600 } });
  assert.equal(draws.length, 1);
  assert.deepEqual(
    { sx: draws[0].sx, sy: draws[0].sy, sw: draws[0].sw, sh: draws[0].sh, canvasW: draws[0].canvasW, canvasH: draws[0].canvasH },
    { sx: 0, sy: 0, sw: 400, sh: 400, canvasW: 400, canvasH: 400 },
  );
});

test("cropScreenshot omits the screenshot when an annotated element lies completely off-screen", async () => {
  const above = await runCropScenario({ rect: { x: 50, y: -500, width: 200, height: 100 } });
  const below = await runCropScenario({ rect: { x: 50, y: 900, width: 200, height: 100 } });
  const left = await runCropScenario({ rect: { x: -300, y: 50, width: 100, height: 100 } });
  const right = await runCropScenario({ rect: { x: 1100, y: 50, width: 100, height: 100 } });
  assert.deepEqual(above, [], "element completely above viewport must not crop top of page");
  assert.deepEqual(below, [], "element completely below viewport must not draw zero-height canvas");
  assert.deepEqual(left, [], "element completely left of viewport must not crop left edge of page");
  assert.deepEqual(right, [], "element completely right of viewport must not draw zero-width canvas");
});
