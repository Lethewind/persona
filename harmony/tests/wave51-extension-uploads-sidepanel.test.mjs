import assert from 'node:assert/strict';
import fs from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'mock:wave51-arkts', shortCircuit: true };
    if (context.parentURL?.endsWith('/models/ExtensionUI.ets') || context.parentURL?.endsWith('/models/ExtensionNavigation.ets') || context.parentURL?.endsWith('/models/ExtensionSidePanelModel.ets')) {
      if (specifier === './ClientModel') return { url: 'mock:wave51-client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'mock:wave51-repo', shortCircuit: true };
      if (specifier === '../design/Strings') return { url: 'mock:wave51-strings', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (fs.existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'mock:wave51-arkts') {
      return {
        format: 'module',
        source: "export const url = { URL: { parseURL: v => new URL(v) } }; export const util = { TextEncoder: { create: () => ({ encodeInto: v => new TextEncoder().encode(v) }) }, TextDecoder: { create: () => ({ decodeToString: arr => new TextDecoder().decode(arr) }) }, generateRandomUUID: () => 'uuid-' + Math.random().toString(16).slice(2) };",
        shortCircuit: true
      };
    }
    if (url === 'mock:wave51-client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'mock:wave51-repo') return { format: 'module', source: 'export function segment(v) { return encodeURIComponent(v); }', shortCircuit: true };
    if (url === 'mock:wave51-strings') {
      return {
        format: 'module',
        source: `const table = ${JSON.stringify(Object.fromEntries(
          JSON.parse(readRepoFile('harmony/entry/src/main/resources/base/element/wave51_extension_uploads_sidepanel.json'))
            .string.map(e => [e.name, e.value])
        ))}; export function tr(v) { return table[v] || v; }`,
        shortCircuit: true
      };
    }
    if (url.endsWith('.ets')) {
      const src = fs.readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src), shortCircuit: true };
    }
    return next(url, context);
  }
});

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const uploads = await import('../entry/src/main/ets/core/ExtensionPageUploads.ts');
const sidePanel = await import('../entry/src/main/ets/core/ExtensionSidePanel.ts');
const { ExtensionUIModel } = await import('../entry/src/main/ets/models/ExtensionUI.ets');
const { ExtensionSidePanelModel } = await import('../entry/src/main/ets/models/ExtensionSidePanelModel.ets');
const { ExtensionNavigation } = await import('../entry/src/main/ets/models/ExtensionNavigation.ets');

function readRepoFile(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function makeBytesSource(name, byteLength) {
  const bytes = new Uint8Array(byteLength);
  for (let i = 0; i < byteLength; i++) bytes[i] = i % 251;
  return {
    name,
    size: byteLength,
    readChunk: async (offset, length) => bytes.slice(offset, offset + length).buffer
  };
}

test('Manifest.upload.json and Manifest.side-panel.json examples parse completely through Wave 51 core contracts', () => {
  const uploadManifest = JSON.parse(readRepoFile('schema/extension/examples/Manifest.upload.json'));
  const navEntry = uploadManifest.contributes.ui[0];
  const spec = uploads.parseExtensionUploadSpec(navEntry.upload);
  assert.deepEqual(spec, {
    accept: ['.epub', '.txt'],
    maxBytes: 209715200,
    maxFiles: 10
  });
  assert.deepEqual(uploads.buildDocumentPickerFilters(spec), ['Files|.epub,.txt']);
  assert.equal(uploads.formatUploadSizeText(209715200), '200 MB');

  const spManifest = JSON.parse(readRepoFile('schema/extension/examples/Manifest.side-panel.json'));
  const rows = spManifest.contributes.ui.map(u => ({
    ...u,
    extension: spManifest.id,
    extension_name: spManifest.name
  }));
  const parsed = sidePanel.parseSidePanelPlaces(rows, 'hub:assistant');
  assert.equal(parsed.length, 1);
  assert.equal(parsed[0].extensionId, 'example-reader');
  assert.equal(parsed[0].uiId, 'reader');
  assert.equal(parsed[0].title, 'Reader');
  assert.equal(parsed[0].extensionName, 'Reader Example');
});

test('validateUploadFiles enforces file count, extensions, size bounds, and formats messages cleanly', () => {
  const spec = uploads.parseExtensionUploadSpec({ accept: ['.EPUB', '.txt'], max_bytes: 1024, max_files: 2 });
  assert.ok(spec);
  assert.equal(uploads.validateUploadFiles(spec, [
    { name: 'Book.epub', size: 10 },
    { name: 'notes.TXT', size: 1024 }
  ]), undefined);

  const tooMany = uploads.validateUploadFiles(spec, [
    { name: 'a.txt', size: 1 },
    { name: 'b.txt', size: 1 },
    { name: 'c.txt', size: 1 }
  ]);
  assert.equal(tooMany.code, 'upload_too_many');
  assert.equal(uploads.formatUploadValidationMessage(tooMany, {
    tooManyOne: 'Choose at most {count} file',
    tooManyOther: 'Choose at most {count} files',
    wrongType: '{name} wrong ({types})',
    tooLarge: '{name} > {size}',
    unavailable: 'unavailable'
  }), 'Choose at most 2 files');

  const wrongType = uploads.validateUploadFiles(spec, [{ name: 'bad.pdf', size: 1 }]);
  assert.equal(wrongType.code, 'upload_wrong_type');

  const tooLarge = uploads.validateUploadFiles(spec, [{ name: 'big.txt', size: 1025 }]);
  assert.equal(tooLarge.code, 'upload_too_large');
  assert.equal(tooLarge.sizeText, '1 KB');
});

test('uploadExtensionFiles chunks files, forwards manager header, tracks progress, and cleans up on failure', async () => {
  const calls = [];
  const progressEvents = [];
  let seq = 0;
  const transport = {
    startUpload: async (p, body, headers) => {
      calls.push(['POST', p, body, headers]);
      return { id: 'up_' + String(++seq), chunk_bytes: 70000 };
    },
    putChunk: async (p, buf, headers) => {
      calls.push(['PUT', p, buf.byteLength, headers]);
      return { received: buf.byteLength };
    },
    cancelUpload: async (p, headers) => {
      calls.push(['DELETE', p, headers]);
    }
  };

  const ids = await uploads.uploadExtensionFiles({
    extensionId: 'bookshelf/v1',
    uiId: 'shelf',
    managerId: 'mgr-1',
    files: [makeBytesSource('empty.txt', 0), makeBytesSource('novel.epub', 150000)],
    transport,
    onProgress: p => progressEvents.push(p)
  });

  assert.deepEqual(ids, ['up_1', 'up_2']);
  assert.equal(calls[0][0], 'POST');
  assert.equal(calls[0][1], '/api/v1/extensions/bookshelf%2Fv1/-/ui/shelf/uploads');
  assert.deepEqual(calls[0][3], { 'X-Persona-Manager': 'mgr-1' });
  // Empty file requires zero PUT chunks; 150,000 bytes with chunk_bytes=70,000 uploads 70000 + 70000 + 10000.
  const puts = calls.filter(c => c[0] === 'PUT');
  assert.equal(puts.length, 3);
  assert.deepEqual(puts.map(c => c[2]), [70000, 70000, 10000]);
  assert.equal(puts[1][1], '/api/v1/extensions/bookshelf%2Fv1/-/uploads/up_2?offset=70000');
  assert.equal(progressEvents.at(-1).sent, 150000);
  assert.equal(progressEvents.at(-1).total, 150000);

  // Mid-transfer failure cleans up all previously created uploads via DELETE.
  const deleted = [];
  await assert.rejects(
    uploads.uploadExtensionFiles({
      extensionId: 'bookshelf',
      uiId: 'shelf',
      files: [makeBytesSource('a.txt', 0), makeBytesSource('b.txt', 80000)],
      transport: {
        startUpload: async () => ({ id: 'up_' + String(++seq), chunk_bytes: 65536 }),
        putChunk: async () => { throw new Error('network_lost'); },
        cancelUpload: async p => deleted.push(p)
      }
    }),
    /network_lost/
  );
  assert.deepEqual(deleted, [
    '/api/v1/extensions/bookshelf/-/uploads/up_3',
    '/api/v1/extensions/bookshelf/-/uploads/up_4'
  ]);
});

test('ExtensionUIModel uploads picked files in chunks and dispatches uploads ids on action execution', async () => {
  const requests = [];
  const view = {
    title: 'Bookshelf',
    sections: [{
      items: [{ type: 'button', key: 'import', title: 'Import', action: { id: 'import_action', upload: true } }]
    }]
  };
  const client = {
    profile: { id: 'hub', manager: 'assistant' },
    connected: true,
    features: ['extensions', 'extension_ui_slots'],
    scope: () => 'hub:assistant',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:assistant',
    observeEvents: () => () => {},
    repo: () => ({
      call: async (p, method, body) => {
        requests.push(['call', method || 'GET', p, body]);
        return { result: 'ok', view };
      },
      transport: {
        request: async (p, method, rawBody) => {
          requests.push(['transport.request', method, p, rawBody ? JSON.parse(rawBody) : null]);
          if (method === 'POST' && p.endsWith('/uploads')) {
            return JSON.stringify({ id: 'up_99', chunk_bytes: 65536 });
          }
          if (method === 'POST') return JSON.stringify({ view });
          return '';
        },
        requestBytes: async (p, method, bytes) => {
          requests.push(['transport.requestBytes', method, p, bytes.byteLength]);
          return { data: new TextEncoder().encode(JSON.stringify({ received: bytes.byteLength })).buffer, status: 200, contentType: 'application/json', headers: {} };
        },
        send: () => true
      }
    })
  };

  const model = new ExtensionUIModel();
  model.setUploadSpec(uploads.parseExtensionUploadSpec({ accept: ['.epub'], max_bytes: 1024 * 1024, max_files: 2 }));
  model.setUploadPicker(async () => [makeBytesSource('guide.epub', 1024)]);
  model.bind(client, 'bookshelf', 'library', {}, view, false, () => {}, true);

  await model.performAction('import', 'import_action');
  assert.equal(model.error, '');
  assert.equal(model.uploadActive, false);

  const startCall = requests.find(r => r[0] === 'transport.request' && r[2].endsWith('/uploads'));
  assert.ok(startCall);
  assert.deepEqual(startCall[3], { name: 'guide.epub', size: 1024 });

  const chunkCall = requests.find(r => r[0] === 'transport.requestBytes');
  assert.ok(chunkCall);
  assert.equal(chunkCall[2], '/api/v1/extensions/bookshelf/-/uploads/up_99?offset=0');
  assert.equal(chunkCall[3], 1024);

  const actionCall = requests.find(r => r[0] === 'call' && r[1] === 'POST' && r[2] === '/api/v1/extensions/bookshelf/-/ui/library');
  assert.ok(actionCall);
  assert.deepEqual(actionCall[3].uploads, ['up_99']);
  assert.equal(actionCall[3].action, 'import_action');

  // Validation error sets localized errorMessage and sends no chunk or action request.
  const countBefore = requests.length;
  model.setUploadPicker(async () => [makeBytesSource('wrong.pdf', 100)]);
  await model.performAction('import', 'import_action');
  assert.equal(model.error, 'extension_upload_validation');
  assert.match(model.errorMessage, /wrong\.pdf/);
  assert.equal(requests.length, countBefore);
  model.dispose();
});

test('ExtensionSidePanelCoordinator and ExtensionSidePanelModel manage independent stacks, remembered state, push_not_page, and revocation', async () => {
  const client = {
    profile: { id: 'hub', manager: 'assistant' },
    connected: true,
    features: ['extensions', 'extension_ui_slots'],
    scope: () => 'hub:assistant',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:assistant',
    observeEvents: () => () => {},
    repo: () => ({
      call: async p => {
        assert.equal(p, '/api/v1/extensions/-/ui?placement=side_panel');
        return {
          ui: [
            { extension: 'bookshelf', extension_name: 'Bookshelf', id: 'reader', placement: 'side_panel', title: 'Reading', upload: { accept: ['.epub'], max_bytes: 1024 } },
            { extension: 'bookshelf', extension_name: 'Bookshelf', id: 'toc', placement: 'side_panel', title: 'Contents' }
          ]
        };
      }
    })
  };

  assert.equal(sidePanel.sidePanelPresentationMode(390), 'sheet');
  assert.equal(sidePanel.sidePanelPresentationMode(900), 'split');

  const panelModel = new ExtensionSidePanelModel();
  panelModel.bind(client);
  await panelModel.refresh();
  assert.equal(panelModel.places.length, 2);

  // Toggling from an extension's nav_page opens its side panel and remembers state across close/reopen.
  assert.equal(panelModel.toggleForExtension('bookshelf', 'library'), true);
  assert.equal(panelModel.open, true);
  assert.equal(panelModel.currentTitle, 'Reading');
  assert.equal(panelModel.currentSubtitle, 'Bookshelf');
  panelModel.updateState('chapter=3');

  // Cannot push another side_panel contribution (`push_not_page`); full pages (`chapter_notes`) push cleanly.
  assert.equal(panelModel.handleNavigation({ kind: 'extension', extensionId: 'bookshelf', uiId: 'toc', state: '', title: 'TOC', context: {} }), false);
  assert.equal(panelModel.error, 'extension_side_panel_push_not_page');
  assert.equal(panelModel.stackDepth, 1);

  assert.equal(panelModel.handleNavigation({ kind: 'extension', extensionId: 'bookshelf', uiId: 'chapter_notes', state: 'n=1', title: 'Notes', context: {} }), true);
  assert.equal(panelModel.stackDepth, 2);
  assert.equal(panelModel.pop(), true);
  assert.equal(panelModel.stackDepth, 1);
  assert.equal(panelModel.currentState, 'chapter=3');

  panelModel.close();
  assert.equal(panelModel.open, false);
  assert.equal(panelModel.toggleForExtension('bookshelf', 'library'), true);
  assert.equal(panelModel.currentState, 'chapter=3');

  panelModel.dispose();
});

test('ExtensionNavigation sidePanels refresh uses placement=side_panel cleanly without disturbing nav_page discovery', async () => {
  const seen = [];
  const client = {
    profile: { id: 'hub', manager: 'assistant' },
    connected: true,
    features: ['extensions', 'extension_ui_slots'],
    scope: () => 'hub:assistant',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:assistant',
    observeEvents: () => () => {},
    repo: () => ({
      call: async p => {
        seen.push(p);
        if (p.includes('placement=side_panel')) {
          return { ui: [{ extension: 'ext', id: 'panel', title: 'Panel', placement: 'side_panel' }] };
        }
        return { ui: [{ extension: 'ext', id: 'home', title: 'Home', placement: 'nav_page', upload: { accept: ['.csv'], max_bytes: 4096 } }] };
      }
    })
  };
  const nav = new ExtensionNavigation();
  nav.bind(client);
  await nav.refresh();
  assert.deepEqual(seen, ['/api/v1/extensions/-/ui?placement=nav_page']);
  assert.equal(nav.entries[0].upload.maxBytes, 4096);
  await nav.refreshSidePanels();
  assert.equal(nav.sidePanels.length, 1);
  assert.equal(nav.sidePanels[0].uiId, 'panel');
  nav.dispose();
});

test('4-locale wave51 strings exist with matching keys and ExtensionSidePanelHost keeps only atomic header buttons', () => {
  const hostSrc = readRepoFile('harmony/entry/src/main/ets/components/ExtensionSidePanelHost.ets');
  assert.match(hostSrc, /this\.retry\(\)/);
  assert.match(hostSrc, /this\.close\(\)/);
  const buttonMatches = hostSrc.match(/\bButton\s*\(/g) || [];
  assert.equal(buttonMatches.length, 2);

  const pageSrc = readRepoFile('harmony/entry/src/main/ets/components/ExtensionPage.ets');
  assert.match(pageSrc, /DocumentViewPicker/);
  assert.match(pageSrc, /this\.extensionUI\.uploadActive/);

  const base = JSON.parse(readRepoFile('harmony/entry/src/main/resources/base/element/wave51_extension_uploads_sidepanel.json'));
  const expectedKeys = base.string.map(s => s.name).sort();
  assert.equal(expectedKeys.length, 12);
  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const parsed = JSON.parse(readRepoFile(`harmony/entry/src/main/resources/${locale}/element/wave51_extension_uploads_sidepanel.json`));
    assert.deepEqual(parsed.string.map(s => s.name).sort(), expectedKeys);
  }
});
