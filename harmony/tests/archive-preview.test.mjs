import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const stubs = new Map([
  ['w37a-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false, method = '', host = '', path = '', hint = '', message = '', rawBody = '') {
        super(code || 'request_failed');
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
        this.userMessage = message || '';
        this.rawBody = rawBody;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['w37a-stub:local-store', 'export class LocalStore {}'],
  ['w37a-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return new MutationStore(); } }'],
  ['w37a-stub:arkts', 'export const util = { generateRandomUUID: () => crypto.randomUUID(), TextDecoder: { create: (enc, opts) => ({ decodeToString: (v) => new TextDecoder(enc, opts).decode(v) }) } };'],
  ['w37a-stub:device-info', 'export default { osFullName: "HarmonyOS", sdkApiVersion: 15, marketName: "Test", brand: "Huawei" };'],
  ['w37a-stub:bundle', 'export default { getBundleInfoForSelfSync: () => ({ versionName: "1.0.0", versionCode: 100 }) };'],
  ['w37a-stub:ability', 'export const Want = {}; export const wantAgent = {}; export class common {}'],
  ['w37a-stub:notif', 'export default {};'],
  ['w37a-stub:arkdata', 'export const preferences = {};'],
  ['w37a-stub:pasteboard', 'export const pasteboard = {};'],
  ['w37a-stub:hilog', 'export const hilog = { info() {}, warn() {}, error() {} };'],
  ['w37a-stub:client', 'export class ClientModel {}'],
  ['w37a-stub:repo', 'export const segment = encodeURIComponent;']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/SessionWorkspace.ets') || context.parentURL?.endsWith('/FileTransfer.ets')) {
      if (specifier === './ClientModel') return { url: 'w37a-stub:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'w37a-stub:repo', shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') return { url: 'w37a-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w37a-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w37a-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w37a-stub:arkts', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w37a-stub:device-info', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w37a-stub:ability', shortCircuit: true };
    if (specifier === '@kit.NotificationKit') return { url: 'w37a-stub:notif', shortCircuit: true };
    if (specifier === '@kit.ArkData') return { url: 'w37a-stub:arkdata', shortCircuit: true };
    if (specifier === '@kit.PerformanceAnalysisKit') return { url: 'w37a-stub:hilog', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const tsCandidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsCandidate)) return { url: tsCandidate.href, shortCircuit: true };
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      const tsCandidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsCandidate)) return { url: tsCandidate.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) {
      return { format: 'module', shortCircuit: true, source: stubs.get(url) };
    }
    if (url.endsWith('.ts') || url.endsWith('.ets')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(raw)
      };
    }
    return next(url, context);
  }
});

const archiveMod = await import('../entry/src/main/ets/core/FileArchive.ts');
const { SessionWorkspace } = await import('../entry/src/main/ets/models/SessionWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('FileArchive format detection matches web/server archives and excludes Office/iWork ZIP containers', () => {
  const supported = [
    ['bundle.zip', 'zip'],
    ['UPPER/BUILD.TAR.GZ', 'tar.gz'],
    ['release.tgz', 'tar.gz'],
    ['logs.tar.bz2', 'tar.bz2'],
    ['logs.tbz2', 'tar.bz2'],
    ['logs.tbz', 'tar.bz2'],
    ['kernel.tar.xz', 'tar.xz'],
    ['kernel.txz', 'tar.xz'],
    ['cache.tar.zst', 'tar.zst'],
    ['cache.tzst', 'tar.zst'],
    ['snapshot.tar', 'tar'],
    ['pack.7z', '7z'],
    ['win.rar', 'rar'],
    ['single.gz', 'gz'],
    ['single.bz2', 'bz2'],
    ['single.xz', 'xz'],
    ['single.zst', 'zst']
  ];
  for (const [name, expected] of supported) {
    assert.equal(archiveMod.isArchiveFile(name), true, `expected archive true for ${name}`);
    assert.equal(archiveMod.detectArchiveFormat(name), expected, `expected format ${expected} for ${name}`);
  }

  const excludedZipContainers = [
    'report.docx',
    'macro.docm',
    'template.dotx',
    'deck.pptx',
    'macro-deck.pptm',
    'show.ppsx',
    'theme.potx',
    'sheet.xlsx',
    'macro-sheet.xlsm',
    'binary-sheet.xlsb',
    'writer.odt',
    'calc.ods',
    'impress.odp',
    'proposal.pages',
    'budget.numbers',
    'keynote.key'
  ];
  for (const name of excludedZipContainers) {
    assert.equal(archiveMod.isArchiveFile(name), false, `Office/iWork ZIP container ${name} must NOT open as archive`);
    assert.equal(archiveMod.detectArchiveFormat(`folder/${name.toUpperCase()}`), '');
  }

  for (const nonArchive of ['', 'README.md', 'image.png', 'main.ts', 'archive.zip.bak', 'archive.pdf']) {
    assert.equal(archiveMod.isArchiveFile(nonArchive), false, `${nonArchive} should not be detected as archive`);
  }
});

test('FileArchive capability gating, fallback detection, and URL builders', () => {
  assert.equal(archiveMod.supportsFileArchiveFeature(['file_download'], false), false);
  assert.equal(archiveMod.supportsFileArchiveFeature(['file_download', 'file_archive'], false), true);
  assert.equal(archiveMod.supportsFileArchiveFeature([], true), true, 'demo mode enables archive showcase cleanly');

  assert.equal(archiveMod.shouldFallbackToWholeArchiveDownload(409, 'node_outdated', 'list'), true);
  assert.equal(archiveMod.shouldFallbackToWholeArchiveDownload(409, 'node_outdated', 'entry'), true);
  assert.equal(archiveMod.shouldFallbackToWholeArchiveDownload(404, 'http_error', 'list'), true, 'old hub without route');
  assert.equal(archiveMod.shouldFallbackToWholeArchiveDownload(404, '', 'list'), true, 'plain 404 without code');
  assert.equal(archiveMod.shouldFallbackToWholeArchiveDownload(404, 'not_found', 'list'), false, 'real missing archive file');
  assert.equal(archiveMod.shouldFallbackToWholeArchiveDownload(422, 'archive_encrypted', 'list'), false);

  assert.equal(
    archiveMod.buildArchiveListPath('m/1', '/work/a b.tar.gz', '/work'),
    '/api/v1/machines/m%2F1/file/archive?path=%2Fwork%2Fa%20b.tar.gz&cwd=%2Fwork'
  );
  assert.equal(
    archiveMod.buildArchiveListPath('mac', 'bundle.zip'),
    '/api/v1/machines/mac/file/archive?path=bundle.zip'
  );
  assert.equal(
    archiveMod.buildArchiveEntryPath('mac', '/a/b.zip', 'dir/file name.txt', '/a', 'rev123', true),
    '/api/v1/machines/mac/file/archive/entry?path=%2Fa%2Fb.zip&cwd=%2Fa&entry=dir%2Ffile%20name.txt&revision=rev123&inline=1'
  );
  assert.equal(
    archiveMod.buildArchiveEntryPath('mac', '/a/b.zip', 'dir/file.bin', '', '', false),
    '/api/v1/machines/mac/file/archive/entry?path=%2Fa%2Fb.zip&entry=dir%2Ffile.bin'
  );
});

test('FileArchive tree builder synthesizes parent dirs, sorts dirs-first case-insensitively, filters & flattens', () => {
  const listing = archiveMod.parseArchiveListResponse({
    path: '/repo/release.tar.gz',
    format: 'tar.gz',
    size: 4096,
    revision: 'sha1:abc',
    total_entries: 18,
    unsafe_entries: 2,
    max_entry_bytes: 50 * 1024 * 1024,
    entries: [
      { path: '/repo-root/empty-dir', name: 'empty-dir', is_dir: true, size: 0, size_known: true },
      { path: '/repo-root/src/item10.ts', name: 'item10.ts', is_dir: false, size: 120, size_known: true, mtime: '2026-12-06T01:00:00Z' },
      { path: 'repo-root/src/item2.ts', name: 'item2.ts', is_dir: false, size: 80, size_known: true, encrypted: true },
      { path: 'repo-root/src', name: 'src', is_dir: true, size: 0, size_known: true, mtime: '2026-12-06T01:05:00Z' },
      { path: 'repo-root/README.md', name: 'README.md', is_dir: false, size: 42, size_known: true },
      { path: 'repo-root/docs/guide.md', name: 'guide.md', is_dir: false, size: 0, size_known: false, mime: 'text/markdown' },
      { path: 'repo-root/bin/current', name: 'current', is_dir: false, size: 12, size_known: true, symlink: true, link_target: '../src/item2.ts' }
    ]
  });

  assert.equal(listing.name, 'release.tar.gz');
  assert.equal(listing.unsafeEntries, 2);
  assert.equal(listing.totalEntries, 18);

  const roots = archiveMod.buildArchiveTree(listing.entries);
  assert.equal(roots.length, 1);
  assert.equal(roots[0].name, 'repo-root');
  assert.equal(roots[0].dir, true);
  assert.equal(roots[0].childCount, 5, '4 folders (bin, docs, empty-dir, src) + README.md');

  // Verify folders before files and alphabetical order (bin, docs, empty-dir, src, then README.md)
  assert.deepEqual(
    roots[0].children.map((c) => `${c.dir ? 'D' : 'F'}:${c.name}`),
    ['D:bin', 'D:docs', 'D:empty-dir', 'D:src', 'F:README.md']
  );
  const emptyDirNode = roots[0].children.find((c) => c.name === 'empty-dir');
  assert.equal(emptyDirNode.dir, true);
  assert.equal(emptyDirNode.childCount, 0);

  // Verify natural numeric sort in src/ (item2.ts before item10.ts) and explicit is_dir metadata preserved when parent already synthesized
  const srcNode = roots[0].children.find((c) => c.name === 'src');
  assert.ok(srcNode);
  assert.equal(srcNode.dir, true);
  assert.equal(srcNode.entry.mtime, '2026-12-06T01:05:00Z');
  assert.deepEqual(srcNode.children.map((c) => c.name), ['item2.ts', 'item10.ts']);
  assert.equal(srcNode.children[0].entry.encrypted, true);

  // Verify size_known: false preserved cleanly for unknown uncompressed sizes (e.g. .gz/.rar)
  const docsNode = roots[0].children.find((c) => c.name === 'docs');
  assert.equal(docsNode.children[0].entry.sizeKnown, false);
  assert.equal(docsNode.children[0].entry.mime, 'text/markdown');
  assert.equal(archiveMod.isArchiveEntryPreviewable(docsNode.children[0].entry, listing.maxEntryBytes), true);

  // Verify symlink linkTarget preserved
  const binNode = roots[0].children.find((c) => c.name === 'bin');
  assert.equal(binNode.children[0].entry.symlink, true);
  assert.equal(binNode.children[0].entry.linkTarget, '../src/item2.ts');

  // Single root folder is expanded by default; sub-folders stay collapsed
  const defaultExp = archiveMod.defaultExpandedPaths(roots);
  assert.deepEqual(Array.from(defaultExp), ['repo-root']);
  const defaultRows = archiveMod.flattenArchiveTree(roots, defaultExp, '');
  assert.deepEqual(
    defaultRows.map((r) => `${r.depth}:${r.node.name}`),
    ['0:repo-root', '1:bin', '1:docs', '1:empty-dir', '1:src', '1:README.md']
  );

  // Expand all reveals nested leaves including empty-dir
  const allFolders = archiveMod.allFolderPaths(roots);
  assert.deepEqual(
    Array.from(allFolders).sort(),
    ['repo-root', 'repo-root/bin', 'repo-root/docs', 'repo-root/empty-dir', 'repo-root/src']
  );
  const expandedRows = archiveMod.flattenArchiveTree(roots, allFolders, '');
  assert.equal(expandedRows.length, 10);

  // Search filter auto-expands matching branches and prunes non-matching branches
  const filteredRows = archiveMod.flattenArchiveTree(roots, new Set(), 'item10');
  assert.deepEqual(
    filteredRows.map((r) => `${r.depth}:${r.node.path}`),
    ['0:repo-root', '1:repo-root/src', '2:repo-root/src/item10.ts']
  );
  assert.equal(filteredRows[2].isFiltering, true);

  // Search threshold uses totalEntries > 15 or tree nodes > 15
  assert.equal(archiveMod.shouldShowArchiveFilter(listing, roots, ''), true);
  const smallListing = { ...listing, totalEntries: 5 };
  assert.equal(archiveMod.shouldShowArchiveFilter(smallListing, roots, ''), false);
  assert.equal(archiveMod.shouldShowArchiveFilter(smallListing, roots, 'q'), true);

  const counts = archiveMod.archiveTreeCounts(roots);
  assert.deepEqual(counts, { files: 5, folders: 5, encrypted: 1, symlinks: 1, totalNodes: 10 });
});

test('FileArchive entry readability, UTF-8 text decode, MIME classification, and formatting', () => {
  assert.equal(archiveMod.archiveEntryBlockReason({ path: 'dir', name: 'dir', dir: true, size: 0, mtime: '', mode: '', symlink: false, linkTarget: '', encrypted: false }), 'directory');
  assert.equal(archiveMod.archiveEntryBlockReason({ path: 'sym', name: 'sym', dir: false, size: 10, mtime: '', mode: '', symlink: true, linkTarget: 'a', encrypted: false }), 'symlink');
  assert.equal(archiveMod.archiveEntryBlockReason({ path: 'sec', name: 'sec', dir: false, size: 10, mtime: '', mode: '', symlink: false, linkTarget: '', encrypted: true }), 'encrypted');
  assert.equal(archiveMod.archiveEntryBlockReason({ path: 'huge', name: 'huge', dir: false, size: 40 * 1024 * 1024, mtime: '', mode: '', symlink: false, linkTarget: '', encrypted: false }, 50 * 1024 * 1024), 'too_large');
  assert.equal(archiveMod.isArchiveEntryPreviewable({ path: 'ok.txt', name: 'ok.txt', dir: false, size: 1024, mtime: '', mode: '', symlink: false, linkTarget: '', encrypted: false }, 50 * 1024 * 1024), true);

  // UTF-8 decode with BOM and binary NUL check
  const utf8Bom = new Uint8Array([0xef, 0xbb, 0xbf, 72, 105, 32, 0xe4, 0xb8, 0xad, 0xe6, 0x96, 0x87]);
  const decoded = archiveMod.decodeArchivePreviewText(utf8Bom);
  assert.deepEqual(decoded, { ok: true, text: 'Hi 中文', tooLarge: false, binary: false });

  const binary = archiveMod.decodeArchivePreviewText(new Uint8Array([0x41, 0x00, 0x42]));
  assert.deepEqual(binary, { ok: false, text: '', tooLarge: false, binary: true });

  const tooBigText = new Uint8Array((4 << 20) + 1);
  assert.equal(archiveMod.decodeArchivePreviewText(tooBigText).tooLarge, true);

  assert.equal(archiveMod.classifyArchiveEntryRenderKind('chart.png', 'application/octet-stream'), 'image');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('logo.svg'), 'text_or_binary');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('assets/icon.svg', 'image/svg+xml'), 'text_or_binary');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('spec.pdf'), 'pdf');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('metrics.csv'), 'table');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('analysis.ipynb'), 'notebook');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('index.html'), 'html');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('deck.pptx'), 'rich_binary');
  assert.equal(archiveMod.classifyArchiveEntryRenderKind('main.ts'), 'text_or_binary');

  assert.equal(archiveMod.formatArchiveBytes(512), '512 B');
  assert.equal(archiveMod.formatArchiveBytes(2048), '2.0 KB');
  assert.equal(archiveMod.formatArchiveBytes(5 * 1024 * 1024), '5.0 MB');
  assert.match(archiveMod.formatArchiveMtime('2026-12-06T06:00:00Z'), /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/);
  assert.equal(archiveMod.formatArchiveMtime('not-a-date'), '');
});

test('FileArchive plain-language error mapping never leaks raw RPC names or machine codes', () => {
  const cases = [
    [409, 'node_outdated', 'list', true, 'archive_preview_unsupported_node_title'],
    [415, 'archive_unsupported', 'list', false, 'archive_preview_error_unsupported_title'],
    [422, 'archive_encrypted', 'list', false, 'archive_preview_error_encrypted_title'],
    [422, 'archive_encrypted', 'entry', false, 'archive_preview_error_entry_encrypted_title'],
    [422, 'archive_corrupt', 'list', false, 'archive_preview_error_corrupt_title'],
    [413, 'archive_too_large', 'entry', false, 'archive_preview_error_too_large_title'],
    [0, 'response_too_large', 'entry', false, 'archive_preview_error_too_large_title'],
    [0, 'transfer_limit', 'entry', false, 'archive_preview_error_too_large_title'],
    [422, 'archive_symlink', 'entry', false, 'archive_preview_error_symlink_title'],
    [400, 'archive_invalid_entry', 'entry', false, 'archive_preview_error_invalid_entry_title'],
    [404, 'not_found', 'list', false, 'archive_preview_error_missing_title'],
    [404, 'not_found', 'entry', false, 'archive_preview_error_entry_missing_title'],
    [409, 'file_changed', 'entry', false, 'archive_preview_error_changed_title'],
    [500, 'internal_error', 'list', false, 'archive_preview_error_generic_title'],
    [500, 'internal_error', 'entry', false, 'archive_preview_error_entry_generic_title']
  ];

  const baseStrings = JSON.parse(
    readFileSync(new URL('../entry/src/main/resources/base/element/archive_preview.json', import.meta.url), 'utf8')
  ).string;
  const byName = new Map(baseStrings.map((item) => [item.name, item.value]));

  const forbiddenMachineTokens = [
    'file.archive_list',
    'file.archive_entry',
    'node_outdated',
    'archive_unsupported',
    'archive_encrypted',
    'archive_corrupt',
    'archive_too_large',
    'archive_symlink',
    'archive_invalid_entry',
    'file_changed'
  ];

  for (const [status, code, mode, fallback, titleKey] of cases) {
    const mapped = archiveMod.mapArchiveError(status, code, mode);
    assert.equal(mapped.fallbackToDownload, fallback, `fallback mismatch for ${status} ${code}`);
    assert.equal(mapped.titleKey, titleKey);
    const title = byName.get(mapped.titleKey) || '';
    const detail = byName.get(mapped.detailKey) || '';
    assert.ok(title.length > 0, `missing title copy for ${mapped.titleKey}`);
    assert.ok(detail.length > 0, `missing detail copy for ${mapped.detailKey}`);
    for (const token of forbiddenMachineTokens) {
      assert.equal(title.includes(token), false, `title ${mapped.titleKey} leaked ${token}`);
      assert.equal(detail.includes(token), false, `detail ${mapped.detailKey} leaked ${token}`);
    }
  }

  for (const errObj of [new Error('response_too_large'), new Error('transfer_limit'), { status: 0, code: 'response_too_large' }]) {
    const details = archiveMod.extractArchiveErrorDetails(errObj);
    const mapped = archiveMod.mapArchiveError(details.status, details.code, 'entry');
    assert.equal(mapped.kind, 'too_large');
    assert.equal(mapped.titleKey, 'archive_preview_error_too_large_title');
  }
});

test('FileArchive demo fixtures provide complete showcase data cleanly', () => {
  const listing = archiveMod.demoArchiveListing('/demo/release-bundle.zip');
  assert.equal(listing.format, 'zip');
  assert.ok(listing.entries.length > 15, 'demo fixture triggers search filter cleanly');
  const roots = archiveMod.buildArchiveTree(listing.entries);
  const counts = archiveMod.archiveTreeCounts(roots);
  assert.ok(counts.folders >= 4);
  assert.ok(counts.encrypted >= 1);
  assert.ok(counts.symlinks >= 1);

  const md = archiveMod.demoArchiveEntryData('release-bundle/README.md');
  assert.equal(md.contentType, 'text/markdown; charset=utf-8');
  assert.match(new TextDecoder().decode(md.data), /Wave 37A/);

  const png = archiveMod.demoArchiveEntryData('release-bundle/assets/preview.png');
  assert.equal(png.contentType, 'image/png');
  const sig = new Uint8Array(png.data).slice(0, 4);
  assert.deepEqual(Array.from(sig), [137, 80, 78, 71]);

  const svg = archiveMod.demoArchiveEntryData('release-bundle/assets/logo.svg');
  assert.equal(svg.contentType, 'image/svg+xml; charset=utf-8');
  assert.match(new TextDecoder().decode(svg.data), /<svg/);
});

test('SessionWorkspace integrates archive capability, openFile bypass, and archive list/entry calls', async (t) => {
  const ws = new SessionWorkspace();
  t.after(() => ws.hide());
  const row = ResourceRow.from({ id: 'sess-1', session_id: 'sess-1', machine_id: 'mac-1', manager: 'owner', cwd: '/repo', name: 'Session 1' }, 'session');
  const mach = ResourceRow.from({ id: 'mac-1', manager: 'owner', name: 'MacBook', online: true, trust: '' }, 'machine');
  const calls = [];
  const binaryCalls = [];
  const fakeModel = {
    connected: true,
    demo: false,
    selected: row,
    machines: [mach],
    features: ['file_archive', 'file_download'],
    profile: { manager: 'owner', id: 'hub1', hubId: 'hub1' },
    scope: () => 'hub1/owner',
    target: () => 'sess-1',
    connectionGeneration: () => 1,
    owns: () => true,
    viewRevision: () => 0,
    captureView: () => ({ epoch: 0, valid: () => true, read: async () => '', write: async () => {} }),
    loadView: async () => '',
    saveView: async () => {},
    observeEvents: () => () => {},
    machineName: () => 'MacBook',
    repo: () => ({
      mutations: { blocked: () => [] },
      call: async (path) => {
        calls.push(path);
        if (path.includes('/fs?')) return { path: '/repo', entries: [] };
        if (path.includes('/git/')) return { is_repo: false };
        return {
          path: '/repo/dist.zip',
          name: 'dist.zip',
          format: 'zip',
          size: 512,
          revision: 'r1',
          entries: [{ path: 'README.md', name: 'README.md', is_dir: false, size: 12, size_known: true }],
          total_entries: 1,
          unsafe_entries: 0,
          max_entry_bytes: 52428800
        };
      },
      transport: {
        requestBytes: async (path) => {
          binaryCalls.push(path);
          return { data: new TextEncoder().encode('# Dist').buffer, contentType: 'text/markdown' };
        }
      }
    })
  };

  ws.bind(fakeModel);
  ws.show();
  calls.length = 0;
  assert.equal(ws.canPreviewArchives(), true);

  // Opening an archive skips /file content fetch and sets selectedFileArchive state
  await ws.openFile('/repo/dist.zip', 'dist.zip');
  assert.equal(ws.fileSheetOpen, true);
  assert.equal(ws.isSelectedFileArchive(), true);
  assert.equal(calls.some((p) => p.includes('/file?')), false, 'openFile must not fetch /file for archives');

  const listing = await ws.loadArchiveListing('/repo/dist.zip');
  assert.equal(listing.format, 'zip');
  assert.equal(calls.find((p) => p.includes('/file/archive')), '/api/v1/machines/mac-1/file/archive?path=%2Frepo%2Fdist.zip&cwd=%2Frepo');

  const entry = await ws.downloadArchiveEntry('/repo/dist.zip', 'README.md', listing.revision, true);
  assert.equal(entry.name, 'README.md');
  assert.equal(
    binaryCalls[0],
    '/api/v1/machines/mac-1/file/archive/entry?path=%2Frepo%2Fdist.zip&cwd=%2Frepo&entry=README.md&revision=r1&inline=1'
  );
});

test('Archive preview 4-locale resources and UI sources comply with design system and i18n contracts', () => {
  const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const baseDoc = JSON.parse(readFileSync(new URL('base/element/archive_preview.json', resRoot), 'utf8'));
  const baseKeys = baseDoc.string.map((e) => e.name);
  assert.equal(new Set(baseKeys).size, baseKeys.length, 'duplicate keys in base archive_preview.json');

  const extractPlaceholders = (s) => Array.from(String(s).matchAll(/\{([a-zA-Z0-9_]+)\}/g)).map((m) => m[1]).sort();
  const basePlaceholders = new Map(baseDoc.string.map((e) => [e.name, extractPlaceholders(e.value)]));

  for (const locale of locales) {
    const fileUrl = new URL(`${locale}/element/archive_preview.json`, resRoot);
    assert.equal(existsSync(fileUrl), true, `missing ${locale}/element/archive_preview.json`);
    const doc = JSON.parse(readFileSync(fileUrl, 'utf8'));
    const keys = doc.string.map((e) => e.name);
    assert.deepEqual(keys.slice().sort(), baseKeys.slice().sort(), `${locale} keys mismatch`);
    for (const item of doc.string) {
      assert.ok(typeof item.value === 'string' && item.value.trim().length > 0, `${locale} empty value for ${item.name}`);
      assert.deepEqual(
        extractPlaceholders(item.value),
        basePlaceholders.get(item.name),
        `${locale} placeholder mismatch for ${item.name}`
      );
      if (locale === 'zh_CN') {
        assert.equal(/[\u3040-\u30ff]/.test(item.value), false, `zh_CN contains kana in ${item.name}`);
      }
    }

    // No collisions with string.json in the same locale
    const otherNames = new Set();
    for (const file of readdirSync(new URL(`${locale}/element/`, resRoot))) {
      if (!file.endsWith('.json') || file === 'color.json' || file === 'archive_preview.json') continue;
      if (file.endsWith('_colors.json')) continue;
      const other = JSON.parse(readFileSync(new URL(`${locale}/element/${file}`, resRoot), 'utf8'));
      for (const entry of other.string || []) otherNames.add(entry.name);
    }
    for (const k of keys) {
      assert.equal(otherNames.has(k), false, `key collision ${k} in ${locale}`);
    }
  }

  // UI & core guards
  const archiveViewSrc = readFileSync(new URL('../entry/src/main/ets/components/ArchivePreviewView.ets', import.meta.url), 'utf8');
  const sessionToolsSrc = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  const remoteDocPageSrc = readFileSync(new URL('../entry/src/main/ets/components/RemoteDocumentPage.ets', import.meta.url), 'utf8');
  const fileArchiveSrc = readFileSync(new URL('../entry/src/main/ets/core/FileArchive.ts', import.meta.url), 'utf8');

  assert.equal(/#[0-9A-Fa-f]{3,8}\b/.test(archiveViewSrc), false, 'ArchivePreviewView must not hardcode hex colors');
  assert.equal(/JSON\.stringify/.test(archiveViewSrc), false, 'ArchivePreviewView must not use JSON.stringify in ForEach keys');
  assert.equal(/import\s+[^;]*@kit\./.test(fileArchiveSrc), false, 'FileArchive.ts must remain free of @kit.* imports');
  assert.match(archiveViewSrc, /@Monitor\('model\.connected'\)/, 'disconnect must not trigger sourceChanged wipe');
  assert.match(archiveViewSrc, /enterTextInput\(\)/, 'filter Search must notify env on focus');
  assert.match(archiveViewSrc, /leaveTextInput\(\)/, 'filter Search must notify env on blur/disappear');
  assert.match(archiveViewSrc, /archive_preview_size_unknown/, 'unknown uncompressed sizes must use localized fallback');
  assert.match(archiveViewSrc, /row\.isFiltering\s*\?\s*'q'\s*:\s*'t'/, 'ForEach key must include filtering state and childCount');
  assert.match(sessionToolsSrc, /ArchivePreviewView\(/);
  assert.match(remoteDocPageSrc, /ArchivePreviewView\(/);
});

test('FileArchive handles malformed UTF-8 sequences, unpaired surrogates, >53-bit numeric sort, and colliding/relative paths', () => {
  const nativeDecoder = new TextDecoder('utf-8');
  const malformedSamples = [
    new Uint8Array([0xc3, 0x41]), // truncated 2-byte followed by 'A'
    new Uint8Array([0xe2, 0x41, 0x42]), // bad 3-byte followed by 'AB'
    new Uint8Array([0xe2, 0x82, 0x41]), // truncated 3-byte (valid prefix) followed by 'A'
    new Uint8Array([0xe0, 0x80, 0x41]), // overlong 3-byte prefix followed by 'A'
    new Uint8Array([0xed, 0xa0, 0x80, 0x41]), // UTF-8 surrogate bytes followed by 'A'
    new Uint8Array([0xf0, 0x9f, 0x41, 0x42]), // truncated 4-byte followed by 'AB'
    new Uint8Array([0xf0, 0x80, 0x80, 0x41]), // overlong 4-byte prefix followed by 'A'
    new Uint8Array([0xf4, 0x90, 0x80, 0x41]) // out-of-range > U+10FFFF followed by 'A'
  ];
  for (const sample of malformedSamples) {
    assert.equal(
      archiveMod.decodeUtf8Bytes(sample),
      nativeDecoder.decode(sample),
      `decodeUtf8Bytes mismatch for [${Array.from(sample).map((b) => b.toString(16)).join(',')}]`
    );
  }

  // encodeUtf8Bytes must replace unpaired UTF-16 surrogates with U+FFFD (EF BF BD), matching TextEncoder
  const unpaired = 'A\uD800B\uDC00C🚀';
  assert.deepEqual(
    Array.from(archiveMod.encodeUtf8Bytes(unpaired)),
    Array.from(new TextEncoder().encode(unpaired))
  );

  // compareArchiveNames must preserve exact ordering above Number.MAX_SAFE_INTEGER
  assert.equal(
    archiveMod.compareArchiveNames('event-9007199254740992.log', 'event-9007199254740993.log'),
    -1
  );
  assert.equal(
    archiveMod.compareArchiveNames('event-9007199254740993.log', 'event-9007199254740992.log'),
    1
  );
  assert.equal(
    archiveMod.compareArchiveNames('id-009007199254740992', 'id-9007199254740993'),
    -1
  );

  // normalizeArchiveEntryPath collapses ./ and // and rejects .. or NUL
  assert.equal(archiveMod.normalizeArchiveEntryPath('./src//app.ts'), 'src/app.ts');
  assert.equal(archiveMod.normalizeArchiveEntryPath('./.'), '');
  assert.equal(archiveMod.normalizeArchiveEntryPath('../etc/passwd'), '');
  assert.equal(archiveMod.normalizeArchiveEntryPath('src/../secret.txt'), '');
  assert.equal(archiveMod.normalizeArchiveEntryPath('src/bad\u0000name.txt'), '');

  // buildArchiveTree must not hide children when a non-dir entry precedes a child under the same path
  const tree = archiveMod.buildArchiveTree([
    { path: 'pkg', name: 'pkg', dir: false, size: 10, sizeKnown: true, mtime: '', mode: '', symlink: false, linkTarget: '', encrypted: false, mime: '' },
    { path: './pkg//index.ts', name: 'index.ts', dir: false, size: 20, sizeKnown: true, mtime: '', mode: '', symlink: false, linkTarget: '', encrypted: false, mime: '' }
  ]);
  assert.equal(tree.length, 1);
  assert.equal(tree[0].dir, true);
  assert.equal(tree[0].childCount, 1);
  assert.equal(tree[0].children[0].path, 'pkg/index.ts');
  const rows = archiveMod.flattenArchiveTree(tree, archiveMod.allFolderPaths(tree), '');
  assert.deepEqual(rows.map((r) => r.node.path), ['pkg', 'pkg/index.ts']);
});
