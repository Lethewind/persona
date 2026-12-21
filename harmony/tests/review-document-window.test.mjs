import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { MAX_REVIEW_ASSETS, parseReviewDetailResponse, rewriteReviewMarkdownAssets } from '../entry/src/main/ets/core/ReviewShares.ts';
import { ConversationMarkdownCache, parseMarkdown } from '../entry/src/main/ets/core/Markdown.ts';
import { rewriteMathMarkdown } from '../entry/src/main/ets/core/MathMarkdown.ts';
import { planMemoryTrim } from '../entry/src/main/ets/core/RuntimeMemoryBudget.ts';

const read = name => readFileSync(new URL(`../entry/src/main/ets/components/${name}.ets`, import.meta.url), 'utf8');
const parent = read('ReviewCenterPage');
const binding = parent.match(/\b(ReviewDocument|MarkdownText)\((\{[\s\S]*?\n\s*\})\)/);
assert.ok(binding, 'document builder invocation');
const modern = binding[1] === 'ReviewDocument';
const component = modern ? read('ReviewDocument') : '';
const core = modern ? await import('../entry/src/main/ets/core/ReviewMarkdownPages.ts') : {};
const compile = s => stripTypeScriptTypes(s, {mode: 'transform'});
const evaluate = (s, scope, self) => new Function(...Object.keys(scope), `return ${compile('(' + s + ')')}`).call(self, ...Object.values(scope));
const MAX = 8192, LINES = 48, FOUR_MIB = 4 * 1024 * 1024;
const END = '\n\nLast line: 終点 \u{1f680} é';
function fullSize(unit) {
  const bytes = FOUR_MIB - Buffer.byteLength(END);
  return unit.repeat(Math.floor(bytes / unit.length)) + 'x'.repeat(bytes % unit.length) + END;
}
const makeDetail = (markdown, assets = [], id = 'share') => parseReviewDetailResponse({review: {id, markdown}, assets});

// Execute the actual parent binding, child lifecycle, body condition, text/MarkdownText arguments,
// and pagination button callbacks. The host does not simulate ArkUI layout or create native nodes.
function mount(first) {
  const stats = {indexes: 0, rewrites: [], parses: []}, links = [];
  const owner = {store: {detail: first}, openExternalUrl: url => links.push(url)};
  const scope = {...core, rewriteMathMarkdown, MAX_REVIEW_ASSETS, planMemoryTrim,
    nativeEnvironment: { activePaneCount: 1 },
    nativeMemoryOptimizer: { addTrimListener: () => () => {} },
    indexReviewMarkdown: (...args) => { stats.indexes++; return core.indexReviewMarkdown(...args); },
    rewriteReviewMarkdownAssets: (value, assets) => { stats.rewrites.push(value.length); return rewriteReviewMarkdownAssets(value, assets); },
    ConversationMarkdownCache: class extends ConversationMarkdownCache {
      parse(value, ...rest) { stats.parses.push(value.length); return super.parse(value, ...rest); }
    }};
  // Deliberately keep the original builder argument after a same-visit refresh.
  const props = () => evaluate(binding[2], {...scope, bundle: first}, owner);
  if (!modern) return {stats, links, count: () => 1, move: () => {}, toggleSource: () => {}, replace: detail => { owner.store.detail = detail; },
    render: () => { const p = props(); return {text: p.text, rich: true, onLink: p.onLink}; }};
  const cls = component.slice(component.indexOf('export struct ReviewDocument'), component.indexOf('  @Builder'))
    .replace('export struct ReviewDocument', 'class ReviewDocument').replace(/@(?:Require|Param|Local|Event|Computed)\s+|@Monitor\([^)]*\)\s*/g, '') + '}';
  const Doc = new Function(...Object.keys(scope), `return ${compile(cls)}`)(...Object.values(scope));
  const view = Object.assign(new Doc(), props()); view.aboutToAppear();
  const richCall = component.match(/if \(([^\n]+)\) \{\s*MarkdownText\((\{[\s\S]*?\})\)\s*\} else \{\s*Text\(([^\n]+?)\)\s*\n/);
  assert.ok(richCall, 'selected rich/plain builder arguments');
  const control = (kind, expr) => {
    assert.ok(expr, `document ${kind} control`);
    return () => evaluate(expr, {}, view)();
  };
  const moves = {};
  for (const kind of ['first', 'previous', 'next', 'last']) {
    const id = 'review_center.doc.' + kind;
    const fn = component.match(new RegExp(`(?:identity: '${id}', action: |\\.onClick\\()(\\(\\) => this\\.selectPage\\([^)]+\\))(?: \\}|\\)\\.id\\('${id}'\\))`));
    moves[kind] = control(kind, fn?.[1]);
  }
  const toggleSource = component.match(/\.onClick\((\(\) => \{[^{}]*\})\)\.id\('review_center\.doc\.source'\)/)?.[1];
  assert.ok(toggleSource); assert.match(component, /Text\(this\.rawPage\)[\s\S]{0,450}\.enableDataDetector\(false\)/);
  return {stats, links, count: () => view.pageCount, move: kind => moves[kind](), toggleSource: () => evaluate(toggleSource, {}, view)(),
    replace(detail) { owner.store.detail = detail; Object.assign(view, props()); view.detailChanged(); },
    render() {
      if (evaluate(richCall[1], {}, view)) {
        const p = evaluate(richCall[2], {}, view);
        assert.equal(p.chatReply, true);
        return {text: p.text, rich: true, onLink: p.onLink};
      }
      return {text: evaluate(richCall[3], {}, view), rich: false};
    }};
}
function bounded(page) {
  assert.ok(page.text.length <= MAX, `builder receives ${page.text.length} UTF-16 units (budget ${MAX})`);
  assert.ok(page.text.split(/\r\n|\r|\n/).length <= LINES + 1, 'line bound');
  assert.ok(!/^[\uDC00-\uDFFF]|[\uD800-\uDBFF]$/.test(page.text), 'no torn Unicode scalar');
}
function allPages(doc) {
  const pages = [];
  for (let i = 0; i < doc.count(); i++) { const p = doc.render(); bounded(p); pages.push(p); if (i + 1 < doc.count()) doc.move('next'); }
  return pages;
}

test('4 MiB of separated sections: real first/last/previous/next inputs, exact traversal, index built once', t => {
  const source = fullSize('# Section\n\nRead **this** and [more](https://example.org). ' + 'word '.repeat(137) + '\n\n');
  assert.equal(Buffer.byteLength(source), FOUR_MIB);
  const doc = mount(makeDetail(source)), first = doc.render();
  t.diagnostic(`multi bytes=${Buffer.byteLength(source)} sha256=${createHash('sha256').update(source).digest('hex')} first=${first.text.length} pages=${doc.count()}`);
  bounded(first);
  assert.ok(doc.count() > 1); assert.equal(first.rich, true);
  assert.ok(parseMarkdown(first.text).some(b => b.kind === 'heading'));
  doc.move('last'); const last = doc.render(); bounded(last); assert.ok(last.text.endsWith(END.trimStart()));
  doc.move('previous'); assert.notEqual(doc.render().text, last.text); doc.move('next'); assert.equal(doc.render().text, last.text);
  doc.move('first'); assert.equal(doc.render().text, first.text);
  const pages = allPages(doc); assert.equal(pages.map(p => p.text).join(''), source); assert.ok(pages.at(-1).text.endsWith(END.trimStart()));
  t.diagnostic(`multi largest=${Math.max(...pages.map(p => p.text.length))} last=${last.text.length} indexes=${doc.stats.indexes} maxParserInput=${Math.max(...doc.stats.parses)}`);
  assert.ok(pages.every(p => p.rich), 'complete ordinary sections stay rich');
  assert.equal(doc.stats.indexes, 1); assert.ok(doc.stats.rewrites.every(n => n <= MAX)); assert.ok(doc.stats.parses.every(n => n <= MAX));
});

test('one 4 MiB segment is lossless selectable text, with CRLF and a supplementary character at a cut', t => {
  const prefix = 'p'.repeat(MAX - 1) + '\u{1f9ed}';
  const source = prefix + 'q'.repeat(FOUR_MIB - Buffer.byteLength(prefix + '\r\n' + END)) + '\r\n' + END;
  const doc = mount(makeDetail(source));
  t.diagnostic(`single bytes=${Buffer.byteLength(source)} sha256=${createHash('sha256').update(source).digest('hex')} first=${doc.render().text.length} pages=${doc.count()}`);
  const pages = allPages(doc);
  assert.equal(pages.map(p => p.text).join(''), source); assert.ok(pages.at(-1).text.endsWith(END.trimStart()));
  t.diagnostic(`single largest=${Math.max(...pages.map(p => p.text.length))} last=${pages.at(-1).text.length} indexes=${doc.stats.indexes} maxParserInput=${Math.max(0, ...doc.stats.parses)}`);
  assert.ok(!pages[0].rich, 'a fragment of a single oversized segment must not be reparsed as Markdown');
  assert.equal(doc.stats.indexes, 1);
});

test('oversized fenced code (including blank lines and link syntax) never becomes clickable prose', () => {
  for (const [open, close] of [['````js','````'], ['~~~~', '~~~~~'], ['```', '']]) {
    const code = 'const literal = "[do not open](https://example.org) ![x](local.png)";\r\n\r\n``` fake\r\n'.repeat(230);
    const source = '# Prelude\r\n\r\n' + open + '\r\n' + code + close + (close ? '\r\n\r\n# After\r\n' : '');
    const doc = mount(makeDetail(source, [{original_ref: 'local.png', filename: 'asset.png'}]));
    const pages = allPages(doc); assert.ok(pages.length > 1);
    for (const page of pages.filter(p => p.text.includes('do not open'))) assert.equal(page.rich, false);
    assert.ok(pages.map(p => p.text).join('').replace(/\r\n/g, '\n') === source.replace(/\r\n/g, '\n'));
    if (close) assert.equal(pages.at(-1).rich, true, 'normal reading resumes after the closing fence');
  }
});

test('normal formatting, fenced code, table, link callbacks and mapped assets retain their original renderer', () => {
  const md = '# Heading\n\nRead **bold** [site](https://example.org) ![chart](local.png).\n\n| A | B |\n|:-|--:|\n|1|2|\n\n```md\n![keep](local.png)\n```';
  const assets = [{original_ref:'local.png', filename:'a.png'}]; const doc = mount(makeDetail(md, assets));
  const first = doc.render(); bounded(first); assert.equal(first.rich, true);
  assert.equal(doc.count(), 1); assert.equal(first.text, rewriteReviewMarkdownAssets(md, assets));
  const blocks = parseMarkdown(first.text); assert.deepEqual(blocks.map(b => b.kind), ['heading','paragraph','table','code']);
  assert.ok(blocks[1].inlines.some(n => n.kind === 'image' && n.url === 'a.png'));
  first.onLink(blocks[1].inlines.find(n => n.kind === 'link').url); assert.deepEqual(doc.links, ['https://example.org']);
  assert.ok(blocks.at(-1).text.includes('![keep](local.png)'));
});

test('each formatted page exposes exact original source including asset refs, CRLF and repeated table headers', () => {
  const asset = [{original_ref:'figure.png', filename:'a.png'}];
  const rows = Array.from({length: 193}, (_, i) => `| row ${i} | ![figure](figure.png) |\r\n`);
  const table = '| Item | Figure |\r\n|--|--|\r\n' + rows.join('') + '\r\n';
  const source = table + '# Done\r\n', doc = mount(makeDetail(source, asset));
  let reconstructed = ''; const labels = [];
  for (let i = 0; i < doc.count(); i++) {
    const page = doc.render(); bounded(page);
    if (page.text.includes('row ')) {
      assert.equal(page.rich, true); const built = parseMarkdown(page.text).find(block => block.kind === 'table');
      assert.ok(built && built.rows.length >= 2 && built.rows.length <= 48);
      for (const row of built.rows.slice(1)) { labels.push(row.cells[0][0].text); assert.equal(row.cells[1][0].url, 'a.png'); }
    }
    doc.toggleSource(); const raw = doc.render(); bounded(raw); assert.equal(raw.rich, false); reconstructed += raw.text;
    doc.toggleSource(); assert.equal(doc.render().text, page.text);
    if (i + 1 < doc.count()) doc.move('next');
  }
  assert.deepEqual(labels, rows.map((_, i) => `row ${i}`)); assert.equal(reconstructed, source);
});

test('a list or quote fence ending before a bare top-level fence never exposes the latter as links', () => {
  for (const prefix of ['- ```js\n  example\n  ```\n', '> ```js\n> example\n> ```\n']) {
    const source = prefix + '\n```\n' + '# sample\n\n[never](https://example.org)\n\n'.repeat(80) + '```\n\n# After';
    const pages = allPages(mount(makeDetail(source))); assert.ok(pages.length > 1);
    const body = pages.filter(p => p.text.includes('[never]')); assert.ok(body.length && body.every(p => !p.rich));
    assert.equal(pages.at(-1).rich, true); assert.equal(pages.map(p => p.text).join(''), source);
  }
});

test('oversized and cell-dense tables stay reachable and do not inflate the native cell builders', () => {
  const row = '| a | b |\n', source = '| Column | Last |\n|--|--|\n' + row.repeat(220) + '| last | row |\n\n# Next';
  const doc = mount(makeDetail(source)), pages = allPages(doc); assert.ok(pages.length > 1);
  assert.ok(pages.map(p => p.text).join('').includes('| last | row |')); assert.ok(pages.at(-1).text.endsWith('# Next'));
  const cols = 96;
  const padded = '|' + 'a|'.repeat(cols) + '\n|' + '-|'.repeat(cols) + '\n' + '|x|\n'.repeat(32);
  const dense = mount(makeDetail(padded)).render(); bounded(dense);
  assert.equal(dense.rich, false, 'short input would otherwise materialize thousands of padded table cells'); assert.equal(dense.text, padded);
  const manyLinks = '[i](https://example.org) '.repeat(200), inline = mount(makeDetail(manyLinks)).render();
  assert.equal(inline.rich, false, 'dense inline nodes are bounded too'); assert.equal(inline.text, manyLinks);
});

test('retained document uses the current store detail, including equal-length text and asset-only changes', () => {
  const assets = [{original_ref:'x.png', filename:'1.png'}]; const first = makeDetail('Before ![pic](x.png)', assets);
  const doc = mount(first); assert.ok(doc.render().text.startsWith('Before'));
  doc.replace(makeDetail('Edited ![pic](x.png)', assets)); assert.equal(doc.render().text, 'Edited ![pic](1.png)');
  const scans = doc.stats.indexes; doc.replace(makeDetail('Edited ![pic](x.png)', [{...assets[0], filename:'2.png'}]));
  assert.equal(doc.render().text, 'Edited ![pic](2.png)'); assert.equal(doc.stats.indexes, scans);
  doc.replace(makeDetail('long '.repeat(5000))); doc.move('last'); doc.replace(makeDetail('Short')); assert.equal(doc.count(), 1); assert.equal(doc.render().text, 'Short');
});
