import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const vt = {
  engineReady: false,
  activeRecognitions: 0,
  maxConcurrentRecognitions: 0,
  recognizeHook: null,
  pickerErr: null
};

globalThis.__vt = vt;
globalThis.canIUse = () => true;

const moduleMap = new Map([
  ['@kit.CoreFileKit', 'export const fileIo = { OpenMode: { READ_ONLY: 0 }, openSync() { return { fd: 1 }; }, closeSync() {} };'],
  ['@kit.ImageKit', 'export const image = { PixelMapFormat: { RGBA_8888: 3 }, createImageSource() { return { async getImageInfo() { return { size: { width: 100, height: 100 } }; }, async createPixelMap() { return { async release() {} }; }, async release() {} }; } };'],
  ['@kit.MediaLibraryKit', `
    const s = globalThis.__vt;
    export const photoAccessHelper = {
      PhotoViewMIMETypes: { IMAGE_TYPE: 'image/*' },
      PhotoViewPicker: class PhotoViewPicker {
        async select() {
          if (s.pickerErr) throw s.pickerErr;
          return { photoUris: [] };
        }
      }
    };
  `],
  ['@kit.CoreVisionKit', `
    const s = globalThis.__vt;
    export const textRecognition = {
      async init() {
        s.engineReady = true;
        return true;
      },
      async recognizeText(visionInfo) {
        if (!s.engineReady) throw new Error('ocr_engine_not_initialized');
        s.activeRecognitions++;
        if (s.activeRecognitions > s.maxConcurrentRecognitions) {
          s.maxConcurrentRecognitions = s.activeRecognitions;
        }
        try {
          if (s.recognizeHook) await s.recognizeHook(visionInfo.pixelMap);
          if (!s.engineReady) throw new Error('ocr_engine_released_mid_call');
          return {
            value: visionInfo.pixelMap.label,
            blocks: [{ value: visionInfo.pixelMap.label, lines: [{ value: visionInfo.pixelMap.label }] }]
          };
        } finally {
          s.activeRecognitions--;
        }
      },
      async release() {
        s.engineReady = false;
      }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (moduleMap.has(specifier)) {
      return { url: 'vt:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('vt:')) {
      return { format: 'module', shortCircuit: true, source: moduleMap.get(url.slice('vt:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { NativeVisionTools, documentScanBridge } =
  await import('../entry/src/main/ets/platform/NativeVisionTools.ets');

function resetVt() {
  vt.engineReady = false;
  vt.activeRecognitions = 0;
  vt.maxConcurrentRecognitions = 0;
  vt.recognizeHook = null;
  vt.pickerErr = null;
  documentScanBridge.clearInteractiveScanner();
}

test('concurrent recognizeStructuredFromPixelMap calls serialize so release never tears down an active call', async () => {
  resetVt();
  let call1Started;
  const call1StartedP = new Promise((r) => { call1Started = r; });
  let releaseCall1;
  const releaseCall1P = new Promise((r) => { releaseCall1 = r; });
  let releaseCall2;
  const releaseCall2P = new Promise((r) => { releaseCall2 = r; });

  vt.recognizeHook = async (pm) => {
    if (pm.label === 'first-doc') {
      call1Started();
      await releaseCall1P;
    } else if (pm.label === 'second-doc') {
      if (vt.activeRecognitions > 1) {
        // Let call 1 finish and call release() while call 2 is still in flight.
        releaseCall1();
        await releaseCall2P;
      }
    }
  };

  const p1 = NativeVisionTools.recognizeStructuredFromPixelMap({ label: 'first-doc' });
  await call1StartedP;
  const p2 = NativeVisionTools.recognizeStructuredFromPixelMap({ label: 'second-doc' });

  // Wait one microtask turn so unserialized code enters call 2; then release call 1 (and call 2).
  await Promise.resolve();
  await Promise.resolve();
  releaseCall1();
  const r1 = await p1;
  releaseCall2();
  const r2 = await p2;

  assert.equal(vt.maxConcurrentRecognitions, 1, 'CoreVisionKit textRecognition init/recognize/release must run serially');
  assert.equal(r1.text, 'first-doc');
  assert.equal(r2.text, 'second-doc', 'second concurrent OCR call must not lose text due to first call releasing engine');
});

test('scanDocumentPages treats interactive documentScanBridge errors as cancelled instead of rejecting', async () => {
  resetVt();
  const failingScanner = async () => {
    throw new Error('scanner_aborted');
  };
  documentScanBridge.registerInteractiveScanner(failingScanner);
  try {
    const res = await NativeVisionTools.scanDocumentPages(3, 'doc', true, []);
    assert.equal(res.supported, true);
    assert.equal(res.cancelled, true);
    assert.deepEqual(res.pages, []);
  } finally {
    documentScanBridge.clearInteractiveScanner(failingScanner);
  }
});

test('pickImageAndRecognizeText preserves supported=true and cancelled=true when picker rejects', async () => {
  resetVt();
  vt.pickerErr = new Error('picker_cancelled_error');

  const res = await NativeVisionTools.pickImageAndRecognizeText();
  assert.equal(res.supported, true, 'picker failure on OCR-capable device must not falsely report supported=false');
  assert.equal(res.cancelled, true, 'picker failure should report cancelled=true');
  assert.equal(res.text, '');
});
