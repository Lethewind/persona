import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const sfi = {
  dirs: new Set(),
  files: new Map(),
  statHook: null,
  decodedBytes: new Uint8Array([1, 2, 3, 4]),
  createImageSourceBuffers: [],
  createPixelMapErr: null,
  imageInfoSize: { width: 200, height: 100 },
  packerReleaseErr: null,
  bitmapReleaseErr: null,
  released: [],
  drawn: [],
  shown: []
};

globalThis.__sfi = sfi;
globalThis.canIUse = () => true;
globalThis.RenderingContextSettings = class RenderingContextSettings {
  constructor(antialias) { this.antialias = antialias; }
};
globalThis.OffscreenCanvasRenderingContext2D = class OffscreenCanvasRenderingContext2D {
  constructor(w, h) {
    this.width = w;
    this.height = h;
    this.fillStyle = '';
    this.font = '';
  }
  fillRect() {}
  fillText() {}
  measureText(text) { return { width: text.length * 10 }; }
  drawImage(_bitmap, x, y, w, h) {
    sfi.drawn.push({ x, y, w, h });
  }
  getPixelMap() {
    return {
      async release() {
        sfi.released.push('page-pixels');
      }
    };
  }
};

const moduleMap = new Map([
  ['@kit.ArkUI', 'export const LengthMetricsUnit = { PX: 1 };'],
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkTS', `
    const s = globalThis.__sfi;
    let uuidSeq = 0;
    export const util = {
      generateRandomUUID() { return '11111111-1111-4111-8111-' + String(++uuidSeq).padStart(12, '0'); },
      Base64Helper: class Base64Helper {
        decodeSync() { return s.decodedBytes; }
      }
    };
  `],
  ['@kit.CoreFileKit', `
    const s = globalThis.__sfi;
    export const fileIo = {
      OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
      accessSync(p) { return s.dirs.has(p); },
      mkdirSync(p) { s.dirs.add(p); },
      listFileSync(p) {
        return [...s.files.keys()].filter((k) => k.startsWith(p + '/')).map((k) => k.slice(p.length + 1));
      },
      lstatSync() { return { isSymbolicLink: () => false }; },
      statSync(p) {
        if (s.statHook) return s.statHook(p);
        const entry = s.files.get(p);
        if (!entry) throw Object.assign(new Error('ENOENT'), { code: 13900002 });
        return { mtime: entry.mtime };
      },
      openSync(p) { return { fd: p }; },
      writeSync(fd, data) { s.files.set(fd, { data, mtime: Math.floor(Date.now() / 1000) }); return data.byteLength; },
      closeSync() {},
      unlinkSync(p) { s.files.delete(p); }
    };
    export const fileUri = { getUriFromPath(p) { return 'file://' + p; } };
  `],
  ['@kit.ImageKit', `
    const s = globalThis.__sfi;
    export const image = {
      createImagePacker() {
        return {
          async packToData() { return new Uint8Array([137, 80, 78, 71]).buffer; },
          async release() {
            s.released.push('packer');
            if (s.packerReleaseErr) throw s.packerReleaseErr;
          }
        };
      },
      createImageSource(buf) {
        s.createImageSourceBuffers.push(new Uint8Array(buf));
        return {
          async createPixelMap() {
            if (s.createPixelMapErr) throw s.createPixelMapErr;
            return {
              async getImageInfo() { return { size: { ...s.imageInfoSize } }; },
              async release() {
                s.released.push('photo-bitmap');
                if (s.bitmapReleaseErr) throw s.bitmapReleaseErr;
              }
            };
          },
          async release() {
            s.released.push('photo-input');
          }
        };
      }
    };
  `],
  ['@kit.ShareKit', `
    const s = globalThis.__sfi;
    export const systemShare = {
      SharedData: class SharedData {
        constructor(first) { this.records = [first]; }
        addRecord(rec) { this.records.push(rec); }
      },
      ShareController: class ShareController {
        constructor(data) { this.data = data; }
        async show(_ctx, _opts) { s.shown.push(this.data.records); }
      }
    };
  `],
  ['@kit.ArkData', 'export const uniformTypeDescriptor = { UniformDataType: { PNG: "general.png" } };'],
  ['../models/Wire', `
    export const Wire = {
      text(obj, key) { return typeof obj?.[key] === 'string' ? obj[key] : ''; }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (moduleMap.has(specifier)) {
      return { url: 'sfi:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL && !context.parentURL.startsWith('sfi:')) {
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) {
          return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('sfi:')) {
      return { format: 'module', shortCircuit: true, source: moduleMap.get(url.slice('sfi:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { shareForwardImages } = await import('../entry/src/main/ets/platform/ShareForwardImages.ets');

function resetSfi() {
  sfi.dirs.clear();
  sfi.files.clear();
  sfi.statHook = null;
  sfi.decodedBytes = new Uint8Array([1, 2, 3, 4]);
  sfi.createImageSourceBuffers = [];
  sfi.createPixelMapErr = null;
  sfi.imageInfoSize = { width: 200, height: 100 };
  sfi.packerReleaseErr = null;
  sfi.bitmapReleaseErr = null;
  sfi.released = [];
  sfi.drawn = [];
  sfi.shown = [];
}

function makeReady(withImage = false) {
  return {
    refs: [{ msg: 'm1', author: 'Alice', text: 'Hello' }],
    images: withImage ? [{ item: 'm1', data: 'AQIDBA==' }] : []
  };
}

test('concurrently removed stale export file during statSync does not crash export', async () => {
  resetSfi();
  const dir = '/cache/chat-export';
  sfi.dirs.add(dir);
  const vanished = dir + '/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa-1.png';
  sfi.files.set(vanished, { data: new ArrayBuffer(4), mtime: 1 });
  sfi.statHook = (p) => {
    if (p === vanished) {
      sfi.files.delete(vanished);
      throw Object.assign(new Error('ENOENT'), { code: 13900002 });
    }
    return { mtime: Math.floor(Date.now() / 1000) };
  };

  await shareForwardImages({ cacheDir: '/cache' }, makeReady(false), () => true);
  assert.equal(sfi.shown.length, 1, 'export must complete despite concurrent stale-file ENOENT');
});

test('failing createPixelMap still releases native ImageSource and sliced Uint8Array views pass exact slice', async () => {
  resetSfi();
  const backing = new Uint8Array([99, 99, 10, 20, 30, 88]);
  sfi.decodedBytes = backing.subarray(2, 5);
  sfi.createPixelMapErr = new Error('corrupt_image');

  await assert.rejects(
    () => shareForwardImages({ cacheDir: '/cache' }, makeReady(true), () => true),
    /corrupt_image/
  );
  assert.deepEqual(
    Array.from(sfi.createImageSourceBuffers[0]),
    [10, 20, 30],
    'createImageSource must receive only the decoded subarray bytes, not the full backing ArrayBuffer'
  );
  assert.ok(
    sfi.released.includes('photo-input'),
    'ImageSource must be released even when createPixelMap() rejects'
  );
});

test('failing release on packer or bitmap still releases paired PixelMap and ImageSource handles', async () => {
  resetSfi();
  sfi.packerReleaseErr = new Error('packer_release_failed');
  sfi.bitmapReleaseErr = new Error('bitmap_release_failed');

  await shareForwardImages({ cacheDir: '/cache' }, makeReady(true), () => true);
  assert.ok(sfi.released.includes('photo-input'), 'input ImageSource must be released even if bitmap.release() throws');
  assert.ok(sfi.released.includes('page-pixels'), 'page PixelMap must be released even if packer.release() throws');
  assert.equal(sfi.shown.length, 1, 'non-fatal native release errors must not abort sharing');
});

test('zero-dimension decoded photo is skipped instead of producing Infinity/NaN layout coordinates', async () => {
  resetSfi();
  sfi.imageInfoSize = { width: 0, height: 100 };

  await shareForwardImages({ cacheDir: '/cache' }, makeReady(true), () => true);
  assert.equal(sfi.drawn.length, 0, 'zero-width image must not be drawn with Infinity scale');
  assert.equal(sfi.shown.length, 1);
  assert.ok(sfi.released.includes('photo-bitmap'));
  assert.ok(sfi.released.includes('photo-input'));
});
