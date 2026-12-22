import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'rich-files-test:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'rich-files-test:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'rich-files-test:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'rich-files-test:mutation-store', shortCircuit: true };
    if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (base.href.endsWith('.ts') || base.href.endsWith('.ets')) {
        return { url: base.href, shortCircuit: true };
      }
      const ts = new URL(base.href + '.ts');
      return { url: existsSync(ts) ? ts.href : base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'rich-files-test:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const util = {
            TextDecoder: { create: (encoding, options) => ({ decodeToString: value => new TextDecoder(encoding, options).decode(value) }) }
          };
        `
      };
    }
    if (url === 'rich-files-test:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(b, h, t, p, m = '') { Object.assign(this, { baseUrl: b, hubId: h, token: t, pin: p, managerId: m }); } }
          export class HttpFailure extends Error { constructor(status, code) { super(code || 'failed'); this.status = status; this.code = code; } }
          export class HubTransport { constructor(c) { this.config = c; } }
        `
      };
    }
    if (url === 'rich-files-test:local-store') {
      return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    }
    if (url === 'rich-files-test:mutation-store') {
      return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore {}' };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  AUDIO_PLAYBACK_SPEEDS,
  detectRichFileKind,
  formatAudioClock,
  formatPlaybackSpeed,
  isAudioFile,
  isDelimitedTableFile,
  isHTMLFile,
  isNotebookFile
} = await import('../entry/src/main/ets/core/RichFileTypes.ts');

const {
  DelimitedTableParser,
  TABLE_MAX_ROWS,
  appendTableRows,
  createTableSheet,
  detectTableDelimiter,
  estimateColumnWidths,
  filterTableRows,
  isNumericCell,
  sortTableRowIndices,
  spreadsheetColumnName
} = await import('../entry/src/main/ets/core/TableFile.ts');

const {
  NOTEBOOK_FOLDED_LINES,
  buildNotebookHtmlSnippet,
  foldNotebookOutputLines,
  parseNotebook,
  stripAnsiEscapes,
  stripNotebookHtmlToText
} = await import('../entry/src/main/ets/core/NotebookFile.ts');

const {
  HTML_INLINE_MAX_FILE_BYTES,
  HTML_INLINE_MAX_FILES,
  HTML_INLINE_MAX_IMPORT_DEPTH,
  HTML_INLINE_MAX_TOTAL_BYTES,
  inlineHTMLFileResources,
  wrapIsolatedHTMLFile
} = await import('../entry/src/main/ets/core/HTMLFileResources.ts');

const {
  DEMO_NOTEBOOK_IPYNB,
  buildDemoPngBytes,
  buildDemoWavBytes
} = await import('../entry/src/main/ets/core/DemoRichMediaFixtures.ts');

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { loadRemoteDocument } = await import('../entry/src/main/ets/models/RemoteDocument.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('RichFileTypes detects file kinds and formats audio clocks and playback speeds', () => {
  assert.equal(isDelimitedTableFile('metrics.csv'), true);
  assert.equal(isDelimitedTableFile('bench.tsv'), true);
  assert.equal(isDelimitedTableFile('data.tab'), true);
  assert.equal(isNotebookFile('analysis.ipynb'), true);
  assert.equal(isAudioFile('chime.wav'), true);
  assert.equal(isAudioFile('track.m4a', 'audio/mp4'), true);
  assert.equal(isHTMLFile('report.htm'), true);

  assert.equal(detectRichFileKind('metrics.csv', 'text/plain', true), 'table');
  assert.equal(detectRichFileKind('release.ipynb', 'application/json', true), 'notebook');
  assert.equal(detectRichFileKind('report.html', 'text/html', true), 'html');
  assert.equal(detectRichFileKind('chime.wav', 'audio/wav', false), 'audio');
  assert.equal(detectRichFileKind('photo.png', 'image/png', false), 'image');
  assert.equal(detectRichFileKind('notes.md', 'text/markdown', true), 'text');
  assert.equal(detectRichFileKind('archive.bin', 'application/octet-stream', false), 'binary');

  assert.equal(formatAudioClock(-1), '0:00');
  assert.equal(formatAudioClock(65), '1:05');
  assert.equal(formatAudioClock(3723), '1:02:03');
  assert.deepEqual(AUDIO_PLAYBACK_SPEEDS, [0.75, 1, 1.25, 1.5, 2]);
  assert.equal(formatPlaybackSpeed(0.75), '0.75×');
  assert.equal(formatPlaybackSpeed(1), '1×');
  assert.equal(formatPlaybackSpeed(1.5), '1.5×');
});

test('TableFile handles RFC 4180 streaming, delimiters, 200k row cap, widths, filtering, and numeric sorting', () => {
  assert.equal(spreadsheetColumnName(0), 'A');
  assert.equal(spreadsheetColumnName(25), 'Z');
  assert.equal(spreadsheetColumnName(26), 'AA');
  assert.equal(detectTableDelimiter('data.tsv', 'a,b,c'), '\t');
  assert.equal(detectTableDelimiter('eu.csv', 'a;b;c'), ';');
  assert.equal(detectTableDelimiter('us.csv', 'a,b,c'), ',');

  const parser = new DelimitedTableParser(',');
  const chunk1 = '\ufeffname,score,note\r\n"Alice, Bob",100,"line1\n';
  const chunk2 = 'line2""q"\r\n\r\nCarol,25.5,ok\r\n';
  const rows1 = parser.feed(chunk1, false);
  const rows2 = parser.feed(chunk2, true);
  const allRows = rows1.concat(rows2);
  assert.deepEqual(allRows, [
    ['name', 'score', 'note'],
    ['Alice, Bob', '100', 'line1\nline2"q'],
    ['Carol', '25.5', 'ok']
  ]);

  const sheet = createTableSheet('test');
  appendTableRows(sheet, allRows);
  assert.equal(sheet.columns, 3);
  assert.equal(sheet.capped, false);
  const widths = estimateColumnWidths(sheet);
  assert.equal(widths.length, 3);
  assert.ok(widths.every((w) => w >= 76 && w <= 280));

  assert.equal(isNumericCell('1,234.50'), true);
  assert.equal(isNumericCell('0.05%'), true);
  assert.equal(isNumericCell('healthy'), false);

  const filtered = filterTableRows(sheet.rows, 'carol');
  assert.deepEqual(filtered, [2]);
  const asc = sortTableRowIndices(sheet.rows, [1, 2], 1, 'asc');
  assert.deepEqual(asc, [2, 1]);
  const desc = sortTableRowIndices(sheet.rows, [1, 2], 1, 'desc');
  assert.deepEqual(desc, [1, 2]);

  const bigSheet = createTableSheet('big');
  const bulk = Array.from({ length: TABLE_MAX_ROWS + 5 }, (_, i) => [String(i)]);
  appendTableRows(bigSheet, bulk);
  assert.equal(bigSheet.rows.length, TABLE_MAX_ROWS);
  assert.equal(bigSheet.capped, true);
});

test('NotebookFile parses nbformat >= 4, strips ANSI, folds >60 lines, and isolates HTML snippets', () => {
  assert.throws(() => parseNotebook('{bad'), /notebook_invalid_json/);
  assert.throws(() => parseNotebook(JSON.stringify({ nbformat: 3, cells: [] })), /notebook_unsupported_version/);

  const doc = parseNotebook(DEMO_NOTEBOOK_IPYNB);
  assert.equal(doc.language, 'python');
  assert.equal(doc.cells.length, 3);
  assert.equal(doc.cells[0].kind, 'markdown');
  assert.equal(doc.cells[1].executionCount, 1);
  assert.deepEqual(doc.cells[1].outputs.map((o) => o.kind), ['stream', 'html', 'image']);
  assert.equal(doc.cells[2].outputs[0].kind, 'error');
  assert.doesNotMatch(doc.cells[2].outputs[0].traceback, /\u001b\[/);

  assert.equal(stripAnsiEscapes('\u001b[31mRed\u001b[0m'), 'Red');
  assert.equal(NOTEBOOK_FOLDED_LINES, 60);
  const longText = Array.from({ length: 75 }, (_, i) => 'line ' + i).join('\n');
  const folded = foldNotebookOutputLines(longText);
  assert.equal(folded.folded, true);
  assert.equal(folded.totalLines, 75);
  assert.equal(folded.text.split('\n').length, 60);

  assert.equal(stripNotebookHtmlToText('<p>Hello &amp; <b>world</b></p>'), 'Hello & world');
  const snippet = buildNotebookHtmlSnippet('<table><tr><td>1</td></tr></table>', true);
  assert.match(snippet, /default-src 'none'/);
  assert.match(snippet, /color-scheme:dark/);
});

test('HTMLFileResources inlines relative siblings, respects depth/file/byte caps, and wraps isolated HTML', async () => {
  assert.equal(HTML_INLINE_MAX_FILES, 64);
  assert.equal(HTML_INLINE_MAX_FILE_BYTES, 8 * 1024 * 1024);
  assert.equal(HTML_INLINE_MAX_TOTAL_BYTES, 24 * 1024 * 1024);
  assert.equal(HTML_INLINE_MAX_IMPORT_DEPTH, 3);

  const enc = new TextEncoder();
  const files = new Map([
    ['/site/a.css', enc.encode('@import "sub/b.css"; body { color: red; }')],
    ['/site/sub/b.css', enc.encode('@import "c.css"; .b { background: url("icon.svg"); }')],
    ['/site/sub/c.css', enc.encode('@import "d.css"; .c { padding: 4px; }')],
    ['/site/sub/d.css', enc.encode('@import "e.css"; .d { margin: 2px; }')],
    ['/site/sub/e.css', enc.encode('.should-not-inline-depth-4 { color: blue; }')],
    ['/site/sub/icon.svg', enc.encode('<svg/>')],
    ['/site/pic.png', new Uint8Array([1, 2, 3, 4])]
  ]);
  const html = '<link rel="stylesheet" href="a.css"><img src="pic.png"><img src="https://cdn.example/x.png"><img src="missing.png">';
  const result = await inlineHTMLFileResources(html, '/site', async (path) => files.get(path));
  assert.match(result.html, /<style>/);
  assert.match(result.html, /data:image\/png;base64,/);
  assert.match(result.html, /data:image\/svg\+xml;base64,/);
  assert.match(result.html, /https:\/\/cdn\.example\/x\.png/);
  assert.doesNotMatch(result.html, /should-not-inline-depth-4/);
  assert.ok(result.loaded >= 5);
  assert.equal(result.missing, 1);

  const isolated = wrapIsolatedHTMLFile('<p>Hi</p>', false, false, false);
  assert.match(isolated, /default-src 'none'; script-src 'none'; style-src 'unsafe-inline' data: blob:; img-src data: blob:/);
  assert.match(isolated, /connect-src 'none'/);
  assert.match(isolated, /name="viewport"/);
});

test('HTMLFileResources blocks root-dir traversal, comment/pre-head CSP bypass, style @import breakout, and UTF-8 byte loss', async () => {
  const enc = new TextEncoder();
  const fetchedPaths = [];
  const files = new Map([
    ['/site/sub/b.css', enc.encode('.x { background: url("../shared.png"); }')],
    ['/site/shared.png', new Uint8Array([1, 2, 3, 4])],
    ['/site/report%.png', new Uint8Array([5, 6, 7, 8])],
    ['/site/evil.css', enc.encode('body{color:red}</style><script>alert(1)</script>')],
    ['/site/bom-bad.css', new Uint8Array([0xef, 0xbb, 0xbf, 0xc3, 0x2f, 0x2a, 0x2a, 0x2f, ...enc.encode('p{color:green}')])],
    ['/etc/passwd', enc.encode('root:x:0:0')],
    ['/site-other/secret.txt', enc.encode('SECRET')]
  ]);

  const html = [
    '<style>@import "sub/b.css"; @import "evil.css";</style>',
    '<link rel="stylesheet" href="bom-bad.css">',
    '<img src="report%25.png">',
    '<img src="../../../../etc/passwd">',
    '<img src="..\\..\\etc\\passwd">',
    '<img src="%2e%2e/site-other/secret.txt">',
    '<link rel="stylesheet" href="../site-other/secret.txt">'
  ].join('\n');

  const res = await inlineHTMLFileResources(html, '/site', async (p) => {
    fetchedPaths.push(p);
    return files.get(p);
  });

  // 1. Paths escaping /site must NEVER be fetched or inlined, while in-root siblings (incl. literal %25) still load
  assert.equal(fetchedPaths.includes('/etc/passwd'), false, 'must not fetch parent traversal /etc/passwd');
  assert.equal(fetchedPaths.includes('/site-other/secret.txt'), false, 'must not fetch sibling prefix /site-other/secret.txt');
  assert.equal(res.html.includes('root:x:0:0'), false);
  assert.equal(res.html.includes('SECRET'), false);
  assert.equal(fetchedPaths.includes('/site/shared.png'), true, 'in-root ../shared.png from sub/b.css must still load');
  assert.equal(fetchedPaths.includes('/site/report%.png'), true, 'valid sibling file report%25.png must resolve to /site/report%.png');

  // 2. @import inside inline <style> must escape </style breakout
  assert.equal(/<\/style><script>/i.test(res.html), false, 'imported CSS must not break out of inline <style>');
  assert.equal(res.html.includes('<\\/style><script>'), true);

  // 3. UTF-8 BOM stripped & malformed lead byte 0xc3 must not swallow following '/' in '/**/'
  assert.equal(res.html.includes('\ufeff'), false, 'UTF-8 BOM should be stripped from decoded CSS');
  assert.equal(res.html.includes('\ufffd/**/p{color:green}'), true, 'malformed lead byte must not swallow valid ASCII');

  // 4. wrapIsolatedHTMLFile must never inject CSP inside an HTML comment or after an earlier <script>
  const commentHead = '<!-- <head> --><!doctype html><html><head><script>alert(1)</script></head><body>ok</body></html>';
  const wrappedCommentHead = wrapIsolatedHTMLFile(commentHead, false, false, false);
  const commentEnd = wrappedCommentHead.indexOf('-->');
  const cspIdx = wrappedCommentHead.indexOf('Content-Security-Policy');
  assert.ok(cspIdx > commentEnd, 'CSP meta tag must not be injected inside leading HTML comment');

  const commentHtml = '<!-- <html> --><html><body><p>ok</p></body></html>';
  const wrappedCommentHtml = wrapIsolatedHTMLFile(commentHtml, false, false, false);
  assert.ok(
    wrappedCommentHtml.indexOf('Content-Security-Policy') > wrappedCommentHtml.indexOf('-->'),
    'CSP meta tag must not be injected inside commented <html>'
  );

  const preHeadScript = '<script>early()</script><head></head>';
  const wrappedPreHead = wrapIsolatedHTMLFile(preHeadScript, false, false, false);
  assert.ok(
    wrappedPreHead.indexOf('Content-Security-Policy') < wrappedPreHead.indexOf('<script>early()</script>'),
    'CSP meta tag must precede any script appearing before <head>'
  );
});

test('DemoRichMediaFixtures, DemoRepository, RemoteDocument, and 4 locales are complete and consistent', async () => {
  const wav = buildDemoWavBytes();
  assert.equal(String.fromCharCode(...wav.slice(0, 4)), 'RIFF');
  assert.equal(String.fromCharCode(...wav.slice(8, 12)), 'WAVE');
  assert.equal(wav[22], 1);
  assert.equal(wav[24] | (wav[25] << 8), 8000);
  assert.equal(wav[34], 16);

  const png = buildDemoPngBytes();
  assert.deepEqual(Array.from(png.slice(0, 8)), [137, 80, 78, 71, 13, 10, 26, 10]);
  assert.equal(String.fromCharCode(...png.slice(12, 16)), 'IHDR');
  const width = (png[16] << 24) | (png[17] << 16) | (png[18] << 8) | png[19];
  const height = (png[20] << 24) | (png[21] << 16) | (png[22] << 8) | png[23];
  assert.equal(width, 192);
  assert.equal(height, 128);

  const repo = new DemoRepository();
  const dir = await repo.call('/api/v1/machines/demo-mac/fs?path=%2Fdemo%2FReleaseDesk');
  for (const name of ['metrics.csv', 'benchmarks.tsv', 'release-analysis.ipynb', 'release-report.html', 'report.css', 'diagram.svg', 'release-chime.wav', 'preview-card.png']) {
    assert.ok(dir.entries.some((e) => e.name === name), `missing ${name} in /demo/ReleaseDesk`);
  }

  const demoModel = {
    demo: true,
    profile: { manager: 'demo' },
    repo: () => repo,
    connectionGeneration: () => 1,
    scope: () => 'demo',
    owns: () => true
  };
  for (const name of ['metrics.csv', 'benchmarks.tsv', 'release-analysis.ipynb', 'release-report.html']) {
    const row = new ResourceRow(name, name, 'file');
    row.manager = 'demo';
    row.machine = 'demo-mac';
    row.path = '/demo/ReleaseDesk/' + name;
    const doc = await loadRemoteDocument(demoModel, row, () => true);
    assert.ok(doc.text.length > 0, `${name} decoded in demo RemoteDocument`);
  }

  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const placeholderSet = (text) => Array.from(text.matchAll(/\{[^}]+\}/g)).map((m) => m[0]).sort();
  const baseItems = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/element/chat_rich_media.json', import.meta.url), 'utf8')).string;
  const baseKeys = baseItems.map((i) => i.name);
  assert.equal(new Set(baseKeys).size, baseKeys.length, 'no duplicate keys in base/chat_rich_media.json');
  for (const locale of locales) {
    const items = JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/chat_rich_media.json`, import.meta.url), 'utf8')).string;
    const keys = items.map((i) => i.name);
    assert.equal(new Set(keys).size, keys.length, `no duplicate keys in ${locale}`);
    assert.deepEqual(keys, baseKeys, `matching key set in ${locale}`);
    for (let i = 0; i < items.length; i++) {
      assert.deepEqual(placeholderSet(items[i].value), placeholderSet(baseItems[i].value), `matching placeholders for ${items[i].name} in ${locale}`);
    }
  }

  const expectedIds = [
    ['TableFileView.ets', ['file.table.root', 'file.table.search', 'file.table.header', 'file.table.footer', 'file.table.copy_cell']],
    ['NotebookFileView.ets', ['file.notebook.root', 'file.notebook.cell.', 'file.notebook.output.expand.', 'file.notebook.html.toggle.']],
    ['AudioFileView.ets', ['file.audio.slider', 'file.audio.speed']],
    ['HTMLFileView.ets', ['file.html.root', 'file.html.status', 'file.html.scripts', 'file.html.network', 'file.html.web']],
    ['RichFileContentView.ets', ['file.viewer.mode_toggle', 'file.image.annotate']]
  ];
  for (const [file, ids] of expectedIds) {
    const src = readFileSync(new URL(`../entry/src/main/ets/components/${file}`, import.meta.url), 'utf8');
    for (const id of ids) {
      assert.ok(src.includes(id), `missing ${id} in ${file}`);
    }
  }

  const toolsSrc = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(toolsSrc, /\.constraintSize\(\{minHeight:Math\.max\(34,20\*Math\.min\(this\.env\.fontScale/);
  assert.ok(toolsSrc.includes('.height(Math.max(40, 20 * Math.min(this.env.fontScale, Tokens.interfaceScaleFor(15)) + 12))'));

  const findRes = await repo.call('/api/v1/machines/demo-mac/fs/find?cwd=%2Fdemo%2FReleaseDesk');
  assert.ok(findRes.files.includes('metrics.csv'));
  assert.ok(findRes.files.includes('release-analysis.ipynb'));
  assert.ok(findRes.files.includes('release-report.html'));
  assert.ok(findRes.files.includes('release-chime.wav'));

  for (const viewer of ['HTMLFileView.ets', 'NotebookFileView.ets']) {
    const vSrc = readFileSync(new URL(`../entry/src/main/ets/components/${viewer}`, import.meta.url), 'utf8');
    assert.ok(vSrc.includes("Web({ src: '', controller: this.controller, incognitoMode: true })"), `${viewer} avoids src=about:blank race`);
    assert.ok(vSrc.includes("url === 'about:blank'"), `${viewer} ignores initial blank onPageEnd`);
    assert.ok(vSrc.includes("loadData(encodeHtmlUtf8Base64(doc), 'text/html', 'base64')"), `${viewer} uses base64 loadData`);
    assert.ok(vSrc.includes('isSandboxInitialLoadUrl'), `${viewer} checks isSandboxInitialLoadUrl`);
    assert.ok(vSrc.includes('.onPageEnd('), `${viewer} clears doc latch in onPageEnd`);
  }
  const htmlViewSrc = readFileSync(new URL('../entry/src/main/ets/components/HTMLFileView.ets', import.meta.url), 'utf8');
  assert.ok(htmlViewSrc.includes('.blockNetwork(!this.networkEnabled)'), 'HTMLFileView keeps network blocked when disabled');
  assert.ok(htmlViewSrc.includes('isAllowedSandboxSubresourceUrl'), 'HTMLFileView filters subresources via allowlist');
});

test('NotebookFile sanitizes HTML snippets against meta-refresh, active tags, and handlers, and hardens HTML-to-text', () => {
  const malicious = [
    '<meta http-equiv="refresh" content="0;url=https://evil.example">',
    '<base href="https://evil.example/">',
    '<link rel="stylesheet" href="https://evil.example/x.css">',
    '<script>alert(1)</script >',
    '<iframe src="https://evil.example/frame">bad</iframe>',
    '<object data="https://evil.example/obj">obj</object>',
    '<embed src="https://evil.example/emb">',
    '</body></html>',
    '<a href="javascript:alert(1)" onclick="alert(2)">Click</a>',
    '<img src="data:image/png;base64,AA==" onerror=alert(3) alt="chart">',
    '<table><tr><th>Metric</th><td>42</td></tr></table>'
  ].join('');

  const snippet = buildNotebookHtmlSnippet(malicious, false);
  const bodyStart = snippet.indexOf('<body>') + '<body>'.length;
  const bodyEnd = snippet.lastIndexOf('</body>');
  const body = snippet.slice(bodyStart, bodyEnd);

  assert.equal(/<meta\b/i.test(body), false, 'meta refresh must be stripped from notebook body');
  assert.equal(/<base\b/i.test(body), false, 'base tag must be stripped');
  assert.equal(/<link\b/i.test(body), false, 'link tag must be stripped');
  assert.equal(/<script\b/i.test(body), false, 'script tag must be stripped');
  assert.equal(body.includes('alert(1)'), false, 'script contents must be stripped');
  assert.equal(/<iframe\b/i.test(body), false, 'iframe must be stripped');
  assert.equal(/<object\b/i.test(body), false, 'object must be stripped');
  assert.equal(/<embed\b/i.test(body), false, 'embed must be stripped');
  assert.equal(/<\/?(?:html|head|body)\b/i.test(body), false, 'wrapper breakout tags must be stripped');
  assert.equal(/\bon(?:click|error)\s*=/i.test(body), false, 'inline event handlers must be stripped');
  assert.equal(/javascript:/i.test(body), false, 'javascript: URLs must be stripped');
  assert.equal(body.includes('data:image/png;base64,AA=='), true, 'inline data:image should remain');
  assert.equal(body.includes('<table><tr><th>Metric</th><td>42</td></tr></table>'), true, 'safe table HTML should remain');

  // stripNotebookHtmlToText handles spaced closing tags, unclosed blocks/comments, and quoted '>' in attributes
  assert.equal(
    stripNotebookHtmlToText('<p>Hello</p><script>secret()</script ><style>.x{color:red}</style ><img alt="a>b" onerror="x"><p>World</p>'),
    'Hello\nWorld'
  );
  assert.equal(stripNotebookHtmlToText('Visible<script>unclosed_secret()'), 'Visible');
  assert.equal(stripNotebookHtmlToText('Visible<!-- unclosed comment'), 'Visible');
});
