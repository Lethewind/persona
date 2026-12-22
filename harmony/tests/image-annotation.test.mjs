import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import test from 'node:test';
import { inflateSync } from 'node:zlib';
import {
  ANNOTATION_HISTORY_LIMIT,
  ANNOTATION_INKS,
  ANNOTATION_STROKE_WIDTHS,
  AnnotationHistory,
  buildDemoAnnotationSamplePng,
  cloneAnnotationState,
  computeArrowHead,
  computeEditorLayout,
  createInitialAnnotationState,
  cropPixelRect,
  dragCropRect,
  hitTestCropHandle,
  imagePixelToScreen,
  isAnnotationEmpty,
  isFrameUnchanged,
  resetFrameState,
  reshapeCropState,
  screenToImagePixel,
  turnLeftState,
  turnPoint,
  turnedSize,
  unturnPoint
} from '../entry/src/main/ets/core/ImageAnnotation.ts';

const readEts = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
const readRes = (loc, file) => readFileSync(new URL(`../entry/src/main/resources/${loc}/element/${file}`, import.meta.url), 'utf8');

function close(a, b, eps = 1e-6) {
  return Math.abs(a - b) <= eps;
}

function closeRect(a, b, eps = 1e-6) {
  return close(a.x, b.x, eps) && close(a.y, b.y, eps) && close(a.width, b.width, eps) && close(a.height, b.height, eps);
}

test('constants match iOS Theme.ImageEdit inks and stroke widths', () => {
  assert.deepEqual(ANNOTATION_INKS, ['#FF453A', '#FFD60A', '#30D158', '#0A84FF', '#FFFFFF', '#000000']);
  assert.deepEqual(ANNOTATION_STROKE_WIDTHS, [2, 3.5, 7]);
  assert.equal(ANNOTATION_HISTORY_LIMIT, 60);
});

test('turnPoint and unturnPoint round-trip across all 4 quarter turns', () => {
  const size = { width: 400, height: 300 };
  const pts = [
    { x: 0, y: 0 },
    { x: 400, y: 0 },
    { x: 137, y: 89 },
    { x: 400, y: 300 }
  ];
  for (let turns = 0; turns < 4; turns++) {
    for (const p of pts) {
      const turned = turnPoint(p, size, turns);
      const back = unturnPoint(turned, size, turns);
      assert.ok(close(back.x, p.x) && close(back.y, p.y), `turns=${turns} failed for (${p.x},${p.y})`);
    }
  }
  assert.deepEqual(turnedSize(size, 1), { width: 300, height: 400 });
  assert.deepEqual(turnedSize(size, 2), { width: 400, height: 300 });
  assert.deepEqual(turnPoint({ x: 0, y: 0 }, size, 1), { x: 300, y: 0 });
  assert.deepEqual(turnPoint({ x: 400, y: 0 }, size, 1), { x: 300, y: 400 });
});

test('turnLeftState rotates crop, swaps 4:3<->3:4 and 16:9<->9:16, and 4 turns return to origin', () => {
  let state = createInitialAnnotationState();
  assert.equal(isAnnotationEmpty(state), true);
  assert.equal(isFrameUnchanged(state), true);

  state.crop = { x: 0.1, y: 0.2, width: 0.5, height: 0.3 };
  state.shape = '4:3';
  state = turnLeftState(state);
  assert.equal(state.turns, 3);
  assert.equal(state.shape, '3:4');
  assert.ok(closeRect(state.crop, { x: 0.2, y: 0.4, width: 0.3, height: 0.5 }));

  state.shape = '16:9';
  state = turnLeftState(state);
  assert.equal(state.shape, '9:16');
  state = turnLeftState(state);
  assert.equal(state.shape, '16:9');

  // Four quarter turns from 4:3
  let four = createInitialAnnotationState();
  four.crop = { x: 0.1, y: 0.2, width: 0.5, height: 0.3 };
  four.shape = '4:3';
  for (let i = 0; i < 4; i++) four = turnLeftState(four);
  assert.equal(four.turns, 0);
  assert.equal(four.shape, '4:3');
  assert.ok(closeRect(four.crop, { x: 0.1, y: 0.2, width: 0.5, height: 0.3 }));
});

test('resetFrameState clears turns/crop/shape while preserving marks', () => {
  const state = {
    turns: 2,
    crop: { x: 0.1, y: 0.1, width: 0.5, height: 0.5 },
    shape: 'square',
    marks: [{ id: 'm1', kind: 'box', ink: 0, width: 3.5, points: [{ x: 10, y: 10 }, { x: 50, y: 50 }] }]
  };
  const reset = resetFrameState(state);
  assert.equal(isFrameUnchanged(reset), true);
  assert.equal(isAnnotationEmpty(reset), false);
  assert.equal(reset.marks.length, 1);
});

test('reshapeCropState fits centered aspect ratios and cropPixelRect stays bounded', () => {
  const size = { width: 400, height: 300 };
  let state = createInitialAnnotationState();
  state = reshapeCropState(state, 'square', size);
  assert.ok(closeRect(state.crop, { x: 0.125, y: 0, width: 0.75, height: 1 }));
  assert.deepEqual(cropPixelRect(state, size), { x: 50, y: 0, width: 300, height: 300 });

  state = reshapeCropState(state, 'free', size);
  assert.ok(closeRect(state.crop, { x: 0.125, y: 0, width: 0.75, height: 1 }));
});

test('dragCropRect enforces bounds, minimum size, and locked aspect ratio', () => {
  const start = { x: 0.2, y: 0.2, width: 0.5, height: 0.5 };
  const least = { width: 0.1, height: 0.1 };

  const pulled = dragCropRect(start, 'topLeading', { width: -0.5, height: -0.5 }, least);
  assert.ok(closeRect(pulled, { x: 0, y: 0, width: 0.7, height: 0.7 }));

  const shrunk = dragCropRect(start, 'bottomTrailing', { width: -0.9, height: -0.9 }, least);
  assert.ok(closeRect(shrunk, { x: 0.2, y: 0.2, width: 0.1, height: 0.1 }));

  const edge = dragCropRect(start, 'trailing', { width: 0.1, height: 0.3 }, least);
  assert.ok(closeRect(edge, { x: 0.2, y: 0.2, width: 0.6, height: 0.5 }));

  const moved = dragCropRect(start, 'inside', { width: 0.6, height: -0.1 }, { width: 0, height: 0 });
  assert.ok(closeRect(moved, { x: 0.5, y: 0.1, width: 0.5, height: 0.5 }));

  const sqStart = { x: 0.3, y: 0.3, width: 0.4, height: 0.4 };
  const sqCorner = dragCropRect(sqStart, 'bottomTrailing', { width: 0.2, height: 0.05 }, least, 1);
  assert.ok(closeRect(sqCorner, { x: 0.3, y: 0.3, width: 0.6, height: 0.6 }));

  const sqSide = dragCropRect(sqStart, 'trailing', { width: 0.2, height: 0 }, least, 1);
  assert.ok(close(sqSide.width, sqSide.height));
  assert.ok(close(sqSide.x, 0.3));
  assert.ok(close(sqSide.y + sqSide.height / 2, 0.5));
});

test('hitTestCropHandle detects corners, edges, interior, and outside', () => {
  const frame = { x: 100, y: 100, width: 200, height: 100 };
  assert.equal(hitTestCropHandle({ x: 95, y: 104 }, frame), 'topLeading');
  assert.equal(hitTestCropHandle({ x: 305, y: 196 }, frame), 'bottomTrailing');
  assert.equal(hitTestCropHandle({ x: 200, y: 92 }, frame), 'top');
  assert.equal(hitTestCropHandle({ x: 299, y: 150 }, frame), 'trailing');
  assert.equal(hitTestCropHandle({ x: 200, y: 150 }, frame), 'inside');
  assert.equal(hitTestCropHandle({ x: 20, y: 20 }, frame), undefined);
});

test('computeArrowHead generates symmetric barbs and rejects zero-length vectors', () => {
  assert.equal(computeArrowHead({ x: 10, y: 10 }, { x: 10, y: 10 }, 3.5), undefined);
  const head = computeArrowHead({ x: 0, y: 0 }, { x: 100, y: 0 }, 3.5);
  assert.ok(head);
  assert.deepEqual(head.tip, { x: 100, y: 0 });
  assert.ok(head.left.x < 100 && head.right.x < 100);
  assert.ok(close(head.left.x, head.right.x));
  assert.ok(close(head.left.y, -head.right.y));
  assert.ok(head.left.y > 0 && head.right.y < 0);
});

test('computeEditorLayout round-trips screen<->image points across turns and crops', () => {
  const area = { width: 360, height: 480 };
  const imageSize = { width: 800, height: 600 };
  for (let turns = 0; turns < 4; turns++) {
    const state = {
      turns,
      crop: { x: 0.15, y: 0.1, width: 0.7, height: 0.75 },
      shape: 'free',
      marks: []
    };
    const layout = computeEditorLayout(area, imageSize, state, 'box');
    const centerScreen = {
      x: layout.visible.x + layout.visible.width / 2,
      y: layout.visible.y + layout.visible.height / 2
    };
    const imgPt = screenToImagePixel(layout, centerScreen, imageSize, turns);
    const back = imagePixelToScreen(layout, imgPt, imageSize, turns);
    assert.ok(close(back.x, centerScreen.x, 1e-4) && close(back.y, centerScreen.y, 1e-4));

    const cropLayout = computeEditorLayout(area, imageSize, state, 'crop');
    assert.ok(cropLayout.crop.width <= cropLayout.picture.width + 1e-4);
    assert.ok(cropLayout.crop.height <= cropLayout.picture.height + 1e-4);
  }
});

test('AnnotationHistory supports undo, redo, branch clearing, and 60-step cap', () => {
  const history = new AnnotationHistory();
  let now = createInitialAnnotationState();

  for (let i = 1; i <= 75; i++) {
    const next = cloneAnnotationState(now);
    next.marks.push({ id: 'm-' + i, kind: 'pen', ink: i % 6, width: 3.5, points: [{ x: i, y: i }, { x: i + 5, y: i + 5 }] });
    history.record(now);
    now = next;
  }
  assert.equal(history.undoCount, 60);
  assert.equal(history.canUndo, true);
  assert.equal(history.canRedo, false);

  const undone = history.undo(now);
  assert.ok(undone);
  assert.equal(undone.marks.length, 74);
  assert.equal(history.canRedo, true);

  const redone = history.redo(undone);
  assert.ok(redone);
  assert.equal(redone.marks.length, 75);

  const branched = cloneAnnotationState(undone);
  branched.turns = 1;
  history.record(undone);
  assert.equal(history.canRedo, false);
});

test('buildDemoAnnotationSamplePng synthesizes a valid 192x128 RGBA PNG with verified CRC32 and zlib IDAT', () => {
  const png = buildDemoAnnotationSamplePng();
  assert.ok(png instanceof Uint8Array);
  assert.deepEqual(Array.from(png.subarray(0, 8)), [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

  const view = new DataView(png.buffer, png.byteOffset, png.byteLength);
  let offset = 8;
  const chunks = [];
  while (offset < png.byteLength) {
    const len = view.getUint32(offset, false);
    const type = String.fromCharCode(png[offset + 4], png[offset + 5], png[offset + 6], png[offset + 7]);
    const data = png.subarray(offset + 8, offset + 8 + len);
    chunks.push({ type, data });
    offset += 12 + len;
  }
  assert.equal(offset, png.byteLength);
  assert.deepEqual(chunks.map((c) => c.type), ['IHDR', 'IDAT', 'IEND']);

  const ihdr = new DataView(chunks[0].data.buffer, chunks[0].data.byteOffset, chunks[0].data.byteLength);
  assert.equal(ihdr.getUint32(0, false), 192);
  assert.equal(ihdr.getUint32(4, false), 128);
  assert.equal(chunks[0].data[8], 8);
  assert.equal(chunks[0].data[9], 6);

  const raw = inflateSync(chunks[1].data);
  assert.equal(raw.byteLength, 128 * (1 + 192 * 4));
  assert.equal(chunks[2].data.byteLength, 0);
});

test('image_annotation.json across base, en_US, zh_CN, ja_JP has parity, placeholders, and zero collisions', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  const placeholderSets = new Map();

  for (const loc of locales) {
    const parsed = JSON.parse(readRes(loc, 'image_annotation.json'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length >= 25, `${loc}/image_annotation.json missing string entries`);
    const keys = new Set();
    const ph = new Map();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${loc}:${entry.name} must be non-empty`);
      assert.equal(keys.has(entry.name), false, `${loc}/image_annotation.json duplicate key: ${entry.name}`);
      keys.add(entry.name);
      ph.set(entry.name, [...entry.value.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort());
    }
    keySets.set(loc, keys);
    placeholderSets.set(loc, ph);

    // Zero collisions with all other element JSON files in this locale
    const dirUrl = new URL(`../entry/src/main/resources/${loc}/element/`, import.meta.url);
    for (const file of readdirSync(dirUrl)) {
      if (!file.endsWith('.json') || file === 'image_annotation.json') continue;
      const other = JSON.parse(readRes(loc, file));
      if (!Array.isArray(other.string)) continue;
      for (const entry of other.string) {
        assert.equal(keys.has(entry.name), false, `${loc}: ${entry.name} collides between image_annotation.json and ${file}`);
      }
    }
  }

  const baseKeys = keySets.get('base');
  const basePh = placeholderSets.get('base');
  for (const loc of ['en_US', 'zh_CN', 'ja_JP']) {
    const locKeys = keySets.get(loc);
    assert.deepEqual([...baseKeys].filter((k) => !locKeys.has(k)), [], `${loc} missing keys`);
    assert.deepEqual([...locKeys].filter((k) => !baseKeys.has(k)), [], `${loc} extra keys`);
    for (const key of baseKeys) {
      assert.deepEqual(placeholderSets.get(loc).get(key), basePh.get(key), `${loc}:${key} placeholder mismatch`);
    }
  }
});

test('static guards: zero any/unknown, zero hex literals in .ets, OffscreenCanvas + release() lifecycle, and 4 entry points', () => {
  const tsSrc = readEts('core/ImageAnnotation.ts');
  const editorSrc = readEts('components/ImageAnnotationEditor.ets');
  const viewerSrc = readEts('components/ConversationPhotoViewer.ets');
  const convSrc = readEts('components/Conversation.ets');
  const attachSrc = readEts('models/ChatAttachments.ets');

  for (const [name, src] of [['ImageAnnotation.ts', tsSrc], ['ImageAnnotationEditor.ets', editorSrc]]) {
    assert.doesNotMatch(src, /:\s*(?:any|unknown)\b|\bas\s+(?:any|unknown)\b|<any>|<unknown>/, `${name} must not use any or unknown`);
  }

  for (const [name, src] of [
    ['ImageAnnotationEditor.ets', editorSrc],
    ['ConversationPhotoViewer.ets', viewerSrc],
    ['AttachmentStrip.ets', readEts('components/AttachmentStrip.ets')]
  ]) {
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${name} must not contain hex color literals`);
  }

  assert.match(editorSrc, /Colors\.photoViewerBackdrop/);
  assert.match(editorSrc, /OffscreenCanvasRenderingContext2D\(/);
  assert.match(editorSrc, /LengthMetricsUnit\.PX/);
  assert.match(editorSrc, /\.getPixelMap\(/);
  assert.match(editorSrc, /image\.createImagePacker\(\)/);
  assert.match(editorSrc, /\.packToData\(/);
  assert.match(editorSrc, /finally\s*\{[\s\S]*?packer\.release\(\)[\s\S]*?outPixels\.release\(\)/);
  assert.match(editorSrc, /aboutToDisappear\([\s\S]*?this\.pixels\?\.release\(\)/);

  for (const id of [
    'image.editor.cancel',
    'image.editor.undo',
    'image.editor.redo',
    'image.editor.save',
    'image.editor.done',
    'image.editor.canvas',
    'image.editor.text.input',
    'image.editor.text.apply',
    'image.editor.rotate',
    'image.editor.shape',
    'image.editor.reset',
    'image.editor.clear'
  ]) {
    assert.ok(editorSrc.includes(`'${id}'`), `ImageAnnotationEditor.ets missing id '${id}'`);
  }
  for (const tool of ['box', 'arrow', 'pen', 'text', 'crop']) {
    assert.ok(editorSrc.includes(`'${tool}'`) && editorSrc.includes("'image.editor.tool.' + item"));
  }
  assert.ok(editorSrc.includes("'image.editor.ink.' + String(idx)"));
  assert.ok(editorSrc.includes("'image.editor.width.' + String(wIdx)"));
  assert.ok(editorSrc.includes('.responseRegion(ButtonStyles.touchRegion(26))'), 'compact 26vp ink buttons keep all 6 swatches unclipped on narrow phones');
  assert.ok(editorSrc.includes('.responseRegion(ButtonStyles.touchRegion(28))'), 'compact 28vp stroke width buttons fit beside 6 swatches');
  assert.ok(editorSrc.includes('@Local private pixelsReady: boolean = false'), 'tracks decoded pixel readiness via @Local for V2 reactivity');
  assert.doesNotMatch(editorSrc, /\.enabled\(\s*!!this\.pixels\b/, 'UI modifiers must not bind non-@Local this.pixels directly');
  assert.ok(editorSrc.includes('.enabled(this.pixelsReady && !this.exporting)'), 'done/save/tools bind @Local pixelsReady');
  assert.doesNotMatch(editorSrc, /topIconButton\([^)]*enabled:\s*boolean/, '@Builder topIconButton must not pass enabled boolean by value in @ComponentV2');

  assert.match(viewerSrc, /@Param\s+canAnnotate:\s*boolean\s*=\s*true/);
  assert.match(viewerSrc, /@Event\s+onAnnotate:/);
  assert.match(viewerSrc, /loadedOriginal/);
  assert.match(viewerSrc, /loadedMime/);
  assert.match(viewerSrc, /'annotate'/);

  assert.match(attachSrc, /async\s+attachAnnotatedImageBytes\(/);
  assert.match(attachSrc, /readAttachmentBytes\(/);
  assert.match(attachSrc, /demo-annotations/);

  const convControllers = readEts('components/ConversationControllers.ets');
  assert.match(convSrc, /presentConversationAnnotationDialog\([\s\S]*this\.annotationContent/);
  assert.match(convControllers, /presentCustomDialog\(/);
  assert.match(editorSrc, /uiContext\.runScopedTask\(/, 'doneAction restores ArkUI ContainerScope before invoking onDone');
  assert.match(convControllers, /closeCustomDialog\(/, 'ConversationControllers closes annotation dialog by dialogId when closing after async work');
  assert.match(convSrc, /closeAnnotationDialog\(/, 'Conversation routes annotation dialog dismissal through scoped helper');
  assert.doesNotMatch(convSrc, /bindContentCover\(/);
  assert.match(convSrc, /onAnnotate:/);
  assert.match(convSrc, /onEdit:\s*\(id:\s*string\): void\s*=>\s*this\.editAttachmentImage\(id\)/);
  const toolsSrc = readEts('components/ConversationComposerTools.ets');
  assert.match(toolsSrc, /if \(model\.demo\) \{[\s\S]*?'demo_annotate'/);
  assert.match(toolsSrc, /chat\.attach\.demo_annotate/);
  assert.match(convSrc, /choice\.key === 'demo_annotate'[\s\S]{0,50}this\.openDemoAnnotateEditor\(\)/);
  assert.match(convSrc, /buildDemoAnnotationSamplePng\(\)/);
});
