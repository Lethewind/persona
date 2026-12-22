import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/StreamMarkdown.ts') && specifier === './Markdown') {
      return { url: new URL('./Markdown.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const {
  IncrementalMarkdownCache,
  fastTextHash,
  inlineNodeContentKey,
  isMarkdownMessageReplacement,
  markdownBlockContentKey,
  markdownTableCellKey,
  markdownTableRowKey,
  repairStreamingMarkdown,
  splitStreamChunks
} = await import('../entry/src/main/ets/core/StreamMarkdown.ts');
const { markdownVisibleText, parseMarkdown } = await import('../entry/src/main/ets/core/Markdown.ts');

test('splitStreamChunks mirrors iOS StreamChunks: cuts on blank lines outside fences followed by unindented text', () => {
  const prose = '第一段已完成。\n\n第二段也在输出中';
  assert.deepEqual(splitStreamChunks(prose), {
    done: ['第一段已完成。'],
    tail: '第二段也在输出中'
  });

  // Blank line inside a code fence must NOT split the fence prematurely.
  const fenced = 'Intro\n\n```ts\nconst a = 1;\n\nconst b = 2;\n```\n\nAfter fence';
  assert.deepEqual(splitStreamChunks(fenced), {
    done: ['Intro', '```ts\nconst a = 1;\n\nconst b = 2;\n```'],
    tail: 'After fence'
  });

  // Indented continuation after a blank line stays with its list item.
  const indented = '- First item\n\n  continuation line\n\nNext paragraph';
  assert.deepEqual(splitStreamChunks(indented), {
    done: ['- First item\n\n  continuation line'],
    tail: 'Next paragraph'
  });

  // Unclosed fence while streaming stays intact in tail.
  const openFence = 'Done header\n\n```python\ndef f():\n\n    return 1';
  assert.deepEqual(splitStreamChunks(openFence), {
    done: ['Done header'],
    tail: '```python\ndef f():\n\n    return 1'
  });
});

test('IncrementalMarkdownCache avoids re-parsing completed chunks across streaming deltas and keeps stable keys', () => {
  const cache = new IncrementalMarkdownCache();

  const step1 = '# 报告标题\n\n第一段已完成内容。\n\n正在流式';
  const entries1 = cache.update(step1);
  const initialParses = cache.parseCount;
  assert.equal(entries1.length, 3);
  const headingKey = entries1[0].key;
  const paraKey = entries1[1].key;
  const headingBlock = entries1[0].block;
  const paraBlock = entries1[1].block;

  // Append characters to the tail: only the tail parses (+1), done blocks reuse exact object & key,
  // and the active tail keeps a stable structural key so ArkUI updates text in place!
  const step2 = step1 + '输出更多文字';
  const entries2 = cache.update(step2);
  assert.equal(cache.parseCount, initialParses + 1);
  assert.equal(entries2[0].key, headingKey);
  assert.equal(entries2[1].key, paraKey);
  assert.equal(entries2[0].block, headingBlock);
  assert.equal(entries2[1].block, paraBlock);
  assert.equal(entries2[2].key, entries1[2].key);
  assert.equal(entries2[2].key, 't2.0.paragraph');
  assert.notEqual(entries2[2].block, entries1[2].block);
  assert.ok(markdownVisibleText(entries2.map((e) => e.block)).includes('正在流式输出更多文字'));

  // Identical text update does zero parses.
  const entriesRepeat = cache.update(step2);
  assert.equal(cache.parseCount, initialParses + 1);
  assert.equal(entriesRepeat, entries2);

  // Starting a new paragraph promotes the prior tail into a stable chunk without re-parsing earlier chunks.
  const step3 = step2 + '\n\n第四块开始';
  const entries3 = cache.update(step3);
  assert.equal(entries3[0].block, headingBlock);
  assert.equal(entries3[1].block, paraBlock);
  assert.equal(entries3.length, 4);
});

test('fastTextHash differentiates content without JSON.stringify in MarkdownText', () => {
  assert.notEqual(fastTextHash('hello'), fastTextHash('hello!'));
  assert.equal(fastTextHash('相同文本'), fastTextHash('相同文本'));

  const source = readFileSync(new URL('../entry/src/main/ets/components/MarkdownText.ets', import.meta.url), 'utf8');
  assert.ok(source.includes('IncrementalMarkdownCache'));
  assert.ok(source.includes('StreamTailCaret'));
  assert.doesNotMatch(source, /JSON\.stringify\(block\)/);
});

test('nested Markdown content keys update on streaming deltas while message replacement resets cache & UI state', () => {
  const cache = new IncrementalMarkdownCache();
  const delta1 = cache.update('Hello **wor**');
  const delta2 = cache.update('Hello **world!**');
  assert.equal(delta1[0].key, delta2[0].key, 'outer tail structural key stays stable for Repeat');
  const inlineKeys1 = delta1[0].block.inlines.map(inlineNodeContentKey);
  const inlineKeys2 = delta2[0].block.inlines.map(inlineNodeContentKey);
  assert.notDeepEqual(inlineKeys1, inlineKeys2, 'nested inline keys change so ForEach updates Span in place');

  // Lists, quotes, and tables update nested block/row/cell keys on content changes.
  const listA = parseMarkdown('- First');
  const listB = parseMarkdown('- First updated');
  assert.notEqual(markdownBlockContentKey(listA[0]), markdownBlockContentKey(listB[0]));

  const tableA = parseMarkdown('| Col |\n| --- |\n| A |');
  const tableB = parseMarkdown('| Col |\n| --- |\n| B |');
  assert.notEqual(markdownTableRowKey(tableA[0].rows[1]), markdownTableRowKey(tableB[0].rows[1]));
  assert.notEqual(markdownTableCellKey(tableA[0].rows[1].cells[0]), markdownTableCellKey(tableB[0].rows[1].cells[0]));

  // Streaming append is NOT a message replacement; unrelated message IS a replacement.
  assert.equal(isMarkdownMessageReplacement('```ts\nconst x = 1', '```ts\nconst x = 1;'), false);
  assert.equal(isMarkdownMessageReplacement('```ts\nconst x = 1;', 'Different recycled message'), true);

  const source = readFileSync(new URL('../entry/src/main/ets/components/MarkdownText.ets', import.meta.url), 'utf8');
  assert.match(source, /isMarkdownMessageReplacement\(this\.prevText,\s*nextText\)/);
  assert.match(source, /this\.cache\.reset\(\)/);
  assert.match(source, /inlineNodeContentKey/);
  assert.match(source, /markdownBlockContentKey/);
  assert.match(source, /markdownTableRowKey/);
  assert.match(source, /markdownTableCellKey/);
});

test('repairStreamingMarkdown ignores ** inside inline code/escapes and IncrementalMarkdownCache updates tail keys on chunk-count change', () => {
  // Inline code spans, unclosed code spans, and escaped asterisks must not trigger bogus bold closing.
  assert.equal(repairStreamingMarkdown('Use `a ** b` for power').repaired, 'Use `a ** b` for power');
  assert.equal(repairStreamingMarkdown('Use ``a ** b`` for power').repaired, 'Use ``a ** b`` for power');
  assert.equal(repairStreamingMarkdown('Typing `**unclosed').repaired, 'Typing `**unclosed');
  assert.equal(repairStreamingMarkdown('Literal \\**not bold').repaired, 'Literal \\**not bold');
  // Real dangling bold outside code spans still closes cleanly.
  assert.equal(repairStreamingMarkdown('Run `a ** b` and **important').repaired, 'Run `a ** b` and **important**');
  assert.equal(repairStreamingMarkdown('这是 **重要').repaired, '这是 **重要**');

  // When earlier chunks split or collapse while the tail text stays unchanged, tail keys must follow nextDone.length without extra tail parsing.
  const cache = new IncrementalMarkdownCache();
  const r1 = cache.update('Para 1\n\nSame tail');
  assert.equal(r1.length, 2);
  assert.equal(r1[1].key, 't1.0.paragraph');
  const parsesAfter1 = cache.parseCount;

  const r2 = cache.update('Para 1a\n\nPara 1b\n\nSame tail');
  assert.equal(r2.length, 3);
  assert.equal(r2[2].key, 't2.0.paragraph');
  assert.equal(cache.parseCount, parsesAfter1 + 2, 'only the two changed done chunks should parse; unchanged tail re-keys without re-parsing');

  const r3 = cache.update('Same tail');
  assert.equal(r3.length, 1);
  assert.equal(r3[0].key, 't0.0.paragraph');
  assert.equal(cache.parseCount, parsesAfter1 + 2);
});
