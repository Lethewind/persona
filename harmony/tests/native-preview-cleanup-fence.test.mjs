import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const np = {
  dirs: new Set(),
  files: new Map(),
  uuidSeq: 0,
  writeMode: 'full',
  unlinkHook: null,
  rmdirHook: null,
  opened: []
};

globalThis.__npTest = np;
globalThis.canIUse = () => true;

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/NativePreview.ets')) {
      if (specifier === '../core/AttachmentTypes' || specifier === '../core/MessageImageGallery') {
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      return { url: 'nptest:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('nptest:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__npTest;
          export const tr = (k) => k;
          export const common = {};
          export class BusinessError extends Error {}
          export const util = {
            generateRandomUUID() {
              return '22222222-2222-4222-8222-' + String(++s.uuidSeq).padStart(12, '0');
            }
          };
          export const fileIo = {
            OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
            statSync(p) {
              if (!s.dirs.has(p)) throw Object.assign(new Error('ENOENT'), { code: 13900002 });
              return {};
            },
            mkdirSync(p) { s.dirs.add(p); },
            listFileSync(p) {
              if (!s.dirs.has(p)) throw Object.assign(new Error('ENOENT'), { code: 13900002 });
              return [...s.files.keys()].filter((k) => k.startsWith(p + '/')).map((k) => k.slice(p.length + 1));
            },
            openSync(p) {
              s.files.set(p, new ArrayBuffer(0));
              return { fd: p };
            },
            writeSync(fd, data) {
              if (s.writeMode === 'short') {
                s.files.set(fd, data.slice(0, 1));
                return 1;
              }
              if (s.writeMode === 'throw') {
                throw new Error('disk_full');
              }
              s.files.set(fd, data);
              return data.byteLength;
            },
            closeSync() {},
            unlinkSync(p) {
              if (s.unlinkHook) s.unlinkHook(p);
              if (!s.files.has(p)) throw Object.assign(new Error('ENOENT'), { code: 13900002 });
              s.files.delete(p);
            },
            rmdirSync(p) {
              if (s.rmdirHook) s.rmdirHook(p);
              if (!s.dirs.has(p)) throw Object.assign(new Error('ENOENT'), { code: 13900002 });
              s.dirs.delete(p);
            }
          };
          export const fileUri = { getUriFromPath(p) { return 'file://' + p; } };
          export const filePreview = {
            async canPreview() { return true; },
            async openPreview(_c, info) { s.opened.push(info); },
            async closePreview() {}
          };
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')) };
    }
    return next(url, context);
  }
});

const {
  clearImagePreviews,
  previewMessageImage,
  previewDocument
} = await import('../entry/src/main/ets/platform/NativePreview.ets');

function resetNp() {
  np.dirs.clear();
  np.files.clear();
  np.uuidSeq = 0;
  np.writeMode = 'full';
  np.unlinkHook = null;
  np.rmdirHook = null;
  np.opened.length = 0;
}

test('messagePreviewDirectory rejects "." and ".." hub traversal IDs', async () => {
  resetNp();
  const ctx = { cacheDir: '/cache' };
  const data = new Uint8Array([1, 2, 3, 4]).buffer;

  assert.throws(() => clearImagePreviews(ctx, '..'), /preview_unavailable/);
  assert.throws(() => clearImagePreviews(ctx, '.'), /preview_unavailable/);
  await assert.rejects(() => previewMessageImage(ctx, '..', data, 'image/png', () => true), /preview_unavailable/);
  await assert.rejects(() => previewDocument(ctx, '.', data, 'notes.pdf', 'application/pdf', () => true), /preview_unavailable/);
  assert.equal(np.files.size, 0);
});

test('previewMessageImage eviction loop ignores concurrent ENOENT instead of aborting preview', async () => {
  resetNp();
  const ctx = { cacheDir: '/cache' };
  const dir = '/cache/message-images/hub-1';
  np.dirs.add(dir);
  for (let i = 1; i <= 16; i++) {
    const name = '11111111-1111-4111-8111-' + String(i).padStart(12, '0') + '.png';
    np.files.set(dir + '/' + name, new ArrayBuffer(4));
  }
  const firstEvicted = dir + '/11111111-1111-4111-8111-000000000001.png';
  np.unlinkHook = (p) => {
    if (p === firstEvicted) np.files.delete(firstEvicted);
  };

  await previewMessageImage(ctx, 'hub-1', new Uint8Array([1, 2, 3, 4]).buffer, 'image/png', () => true);
  assert.equal(np.opened.length, 1, 'concurrent eviction ENOENT must not abort preview open');
});

test('clearImagePreviews ignores concurrent ENOENT during unlink/rmdir and deletes all remaining private files', () => {
  resetNp();
  const ctx = { cacheDir: '/cache' };
  const dir = '/cache/message-images/hub-1';
  np.dirs.add(dir);
  const partFile = dir + '/thumb-' + 'a'.repeat(64) + '.img.part';
  const remainingFile = dir + '/11111111-1111-4111-8111-000000000002.png';
  np.files.set(partFile, new ArrayBuffer(4));
  np.files.set(remainingFile, new ArrayBuffer(4));

  // Simulate another writer deleting the .part file right before unlinkSync runs on it.
  np.unlinkHook = (p) => {
    if (p === partFile) np.files.delete(partFile);
  };
  np.rmdirHook = (p) => {
    if (p === dir) np.dirs.delete(dir);
  };

  clearImagePreviews(ctx, 'hub-1');
  assert.equal(np.files.has(remainingFile), false, 'remaining private preview file must still be deleted after ENOENT on an earlier entry');
  assert.equal(np.files.size, 0);
});

test('previewMessageImage and previewDocument unlink partial/corrupt files when writeSync fails or writes short', async () => {
  resetNp();
  const ctx = { cacheDir: '/cache' };
  const data = new Uint8Array([1, 2, 3, 4]).buffer;

  np.writeMode = 'short';
  await assert.rejects(() => previewMessageImage(ctx, 'hub-1', data, 'image/png', () => true), /preview_unavailable/);
  assert.equal(np.files.size, 0, 'previewMessageImage must unlink short-written file');

  np.writeMode = 'throw';
  await assert.rejects(() => previewDocument(ctx, 'hub-1', data, 'report.pdf', 'application/pdf', () => true), /disk_full/);
  assert.equal(np.files.size, 0, 'previewDocument must unlink partial file when writeSync throws');
});
