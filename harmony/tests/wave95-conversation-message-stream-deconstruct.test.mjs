import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { hidesBotmuxSentinel } from '../entry/src/main/ets/core/BotmuxPresentation.ts';
import { evaluateBubbleFold } from '../entry/src/main/ets/core/BubbleFold.ts';
import { placeCardReplies } from '../entry/src/main/ets/core/CardReplyPlace.ts';
import { TimelinePositionIndex } from '../entry/src/main/ets/core/ConversationTimeline.ts';
import { splitSentQuotes } from '../entry/src/main/ets/core/SentQuotes.ts';

const read = path => readFileSync(new URL('../entry/src/main/ets/' + path + '.ets', import.meta.url), 'utf8');
const host = read('components/Conversation');
const list = read('components/ConversationTranscriptList');
const row = read('components/ConversationMessageRow');
const stream = read('components/ConversationStreamOverlay');
const messages = read('models/ConversationMessages');
const reader = read('models/ConversationTranscriptReading');

test('the shell owns controls; the new V2 fragments receive parameterless, host-bound slots', () => {
  assert.ok(host.trimEnd().split('\n').length < 4300);
  for (const [file, name] of [[row, 'ConversationMessageRow'], [stream, 'ConversationStreamOverlay']]) {
    assert.ok(file.includes('@ComponentV2\nexport struct ' + name));
    assert.equal(host.split(name + '({').length, 2);
    assert.doesNotMatch(file, /from ['"][^'"]*\/(?:Conversation|Index)['"]|\bButton\(|\.onClick\(|\.bindSheet\(/);
  }
  for (const [file, slot, builder] of [[row, 'inlineEdit', 'inlineEditBubble'],
    [stream, 'navigation', 'streamNavigation'], [stream, 'latestControl', 'latestControl']]) {
    assert.ok(file.includes(`@BuilderParam ${slot}: () => void;`));
    assert.ok(file.includes(`this.${slot}()`));
    assert.ok(host.includes(`@LocalBuilder ${builder}()`));
    assert.ok(host.includes(`${slot}: this.${builder}`));
  }
  for (const id of ['chat.latest', 'chat.diagnostics.screen', 'chat.turn.prev', 'chat.turn.next',
    'chat.turn.process.', 'chat.attachmentTime.', 'chat.sentTime.', 'chat.inline_edit.retry_send']) {
    assert.equal(host.split(`.id('${id}'`).length, 2, id);
  }
  assert.match(stream, /chat\.diagnostics\.context/);
  assert.match(stream, /chat\.live\.provider\.retry[\s\S]*chat\.live\.activity/);
  assert.match(list, /\.id\('chat\.transcript'\)/);
});

test('single roots preserve row spacing, navigation alignment and host-only padding', () => {
  const root = row.slice(row.indexOf('  build()', row.indexOf('export struct ConversationMessageRow')), row.indexOf('export struct ConversationMessageBubble'));
  assert.match(root, /build\(\) \{\s*Column\(\{ space: Tokens\.gap \}\) \{[\s\S]*\.width\('100%'\)\.alignItems\(this\.line\.message!\.role === 'user' && !this\.line\.message!\.taskBrief \? HorizontalAlign\.End : HorizontalAlign\.Start\)/);
  assert.doesNotMatch(root, /\.padding\(/);
  assert.match(root, /\.visibility\(this\.hasContent \? Visibility\.Visible : Visibility\.None\)/);
  assert.match(stream, /@Builder readingContent\(\) \{\s*Column\(\) \{[\s\S]*\}\.width\('100%'\)\s*\}\s*build\(/);
  assert.match(host.slice(host.indexOf('struct TranscriptNavigation')), /readingContent\(\) \{\s*Row\(\{ space: Tokens\.spaceS \}\) \{[\s\S]*\}\.alignItems\(VerticalAlign\.Center\)\s*\}\s*build\(/);
  assert.match(stream, /struct ConversationLatestOverlay[^}]+build\(\) \{\s*this\.latestControl\(\)/);
  assert.match(row, /struct ConversationReplyAttribution[^}]+build\(\) \{\s*ReplyModelLabel\(/);
  for (const source of [host, row]) assert.match(source, /replySource && [^\n]+ownerTarget === this\.(?:messages\.)?model\.target\(\)[^{]*\{\s*ConversationReplyAttribution\(/);
  assert.match(host, /\.bindSheet\(this\.questions\.shown, this\.questionContent\(\)/);
  assert.doesNotMatch(list, /\.bindSheet\(/);
});

test('both continuation paths and ordinary rows retain the live item through the V2 boundary', () => {
  assert.equal(list.match(/this\.workBody\(entry\)/g)?.length, 2);
  assert.match(host, /workBody: this\.messageRow\b/);
  assert.match(host, /@LocalBuilder messageRow\(entry: RepeatItem<ConversationLine>\) \{\s*ConversationMessageRow\(\{\s*messages: this\.messages, line: entry\.item/);
  assert.match(host, /@Builder messageBody\(entry: RepeatItem<ConversationLine>\)[\s\S]*?this\.messageRow\(entry\)/);
  assert.match(host, /ConversationMessageBubble\(\{\s*messages: this\.messages, line: entry\.item/);
  assert.equal(row.match(/@Require @Param line: ConversationLine;/g)?.length, 3);
  assert.match(row, /if \(this\.line\.continuation\) this\.workBody\(\)/);
  assert.match(row, /Repeat<BotmuxSyntheticReply>[\s\S]*?rawText: reply\.item\.botmux\.text/);
  assert.match(row, /\(item: TranscriptItem\): string => [^\n]+\+\s*':' \+ transcriptItemSourceMachine\(item\) \+ ':' \+ transcriptItemImageVersion\(item\)/);
  assert.doesNotMatch(row.slice(0, row.indexOf('export struct ConversationMessageRow')), /this\.messages\./);
  assert.match(host, /@Monitor\('messages\.expanded', 'messages\.closedSoloGroups'\)/);
});

// Run the actual observed class, including field initializers, without mounting ArkUI.
const line = reader.match(/export class ConversationLine \{[\s\S]*?^\}/m)[0];
const source = (line + '\n' + messages.slice(messages.indexOf('const workBatchSize:')))
  .replace(/@(?:ObservedV2|Trace|Computed)\s+/g, '').replace(/\bexport /g, '');
const native = {
  hidesBotmuxSentinel, evaluateBubbleFold, placeCardReplies, TimelinePositionIndex, splitSentQuotes,
  ConversationMarkdownCache: class {}, replyTranslationStore: {}, Tokens: { touch: 44, section: 20, page: 16, readingMax: 700, hairline: 1 },
  tr: key => key, Wire: { bool: (data, key) => !!data[key] }, extractSessionContextDiagnostic: data => data.diagnostic,
  ConversationFrame: class { constructor(action) { this.action = action; } },
  Haptics: { tap() {} }, Motion: { layout() {}, run(ui, _, update) { update(); ui?.afterUpdate?.(); } },
  ScrollAlign: { START: 'start' }, LengthMetrics: { vp: n => n }
};
const { ConversationLine, ConversationMessages } = new Function(...Object.keys(native),
  stripTypeScriptTypes(source) + '\nreturn { ConversationLine, ConversationMessages };')(...Object.values(native));

function fixture() {
  const model = { messages: [], selected: { kind: 'conversation' }, target: () => 'current',
    sideRequestFor: message => message.side, assistantReplyWorking: () => true, canStop: () => false };
  const revisions = { editState: 'idle' };
  const reading = { readingPrefix: () => 2, holdWorkReading: change => change(), readingEpoch: 1, readingMotion: 1 };
  const frames = [];
  const view = new ConversationMessages({ model: () => model, revisions: () => revisions, active: () => true,
    mounted: () => true, availableWidth: () => 390, environment: () => ({ fontScale: 1 }), reading: () => reading,
    getUIContext: () => ({ postFrameCallback: frame => frames.push(frame) }) });
  view.translationEntry = message => message.translation;
  return { view, model, revisions, reading, frames };
}

const user = { role: 'user', id: 'u', itemId: 'item', text: 'draft', imagePaths: [], imageIds: [], filePaths: [] };
const answer = { role: 'assistant', id: 'a', itemId: 'answer', text: 'reply', ownerTarget: 'current' };

test('receipts, edits, activity, decoded replies and task briefs do not duplicate normal text', () => {
  const { view, revisions, model } = fixture();
  Object.assign(revisions, { editState: 'editing', editItemId: user.itemId });
  view.cardReplyPlan.receiptByMessageId.set(user.id, {});
  assert.equal(view.bodyKind(user), 'receipt');
  view.cardReplyPlan.receiptByMessageId.clear();
  assert.equal(view.bodyKind(user), 'editing');
  view.viewingHistory = true;
  assert.equal(view.bodyKind(user), 'text');
  assert.equal(view.bodyKind({ ...user, role: 'live_activity' }), 'activity');
  assert.equal(view.showsBubble({ ...user, taskBrief: {} }), false);
  model.botmuxDisplayMode = 'decode';
  assert.equal(view.bodyKind({ ...answer, botmux: {}, text: 'BOTMUX_NOTHING_TO_SEND' }), 'hidden');
  assert.equal(view.bodyKind({ ...answer, botmux: {} }), 'decoded');
  assert.equal(view.showsBubble({ ...answer, text: '  ' }), false);
  const translation = { visible: true, inPlace: true, translatedMarkdown: () => 'translated' };
  assert.equal(view.showsBubble({ ...answer, text: '', translation }), true);
  const side = { ...user, text: '', side: { isSideRequest: true } };
  assert.equal(view.bodyKind(side), 'text');
  assert.equal(view.showsBubble(side), false);
  view.cardReplyPlan.outboxBadgeMessageIds.add(user.id);
  assert.equal(view.showsBubble(side), true);
});

function rowGetter(name, dependencies = {}) {
  const getter = row.match(new RegExp(`get ${name}\\(\\): \\w+ \\{[\\s\\S]*?\\n  \\}`))[0];
  const component = new Function(...Object.keys(dependencies), 'return ' + stripTypeScriptTypes(`class Row { ${getter} }`))(...Object.values(dependencies));
  return Object.getOwnPropertyDescriptor(component.prototype, name).get;
}

test('plain bubbles leave no prefix gap; attachments, edits, quotes and work retain their row', () => {
  const { view } = fixture();
  const visible = rowGetter('hasContent');
  const shows = (message, sources = []) => visible.call({ messages: view, line: { message }, kind: view.bodyKind(message), sources });
  assert.equal(shows(user), false);
  assert.equal(shows({ ...answer, filePaths: [] }), false);
  assert.equal(shows(user, [{}]), true);
  for (const extra of [{ work: {} }, { filePaths: ['report'] }, { text: '> quote\n\nreply' },
    { side: { isSideRequest: true } }, { localImageCount: 1, ownerTarget: 'current' }]) {
    assert.equal(shows({ ...user, ...extra }), true, JSON.stringify(extra));
  }
  Object.assign(view.revisions, { editState: 'editing', editItemId: user.itemId });
  assert.equal(shows(user), true);
});

test('detachment falls back to maximum quote width and toggles each bubble exactly once', () => {
  const detached = () => { throw new Error('detached'); };
  const width = rowGetter('structuredWidth', { nativeEnvironment: { fontScale: 1 }, Tokens: { userBody: 16 },
    parseMarkdown: () => [{ kind: 'paragraph', inlines: [] }], markdownInlineText: () => 'quote' });
  for (const getUIContext of [detached, () => ({ px2vp: detached, getMeasureUtils: () => ({ measureText: () => 1 }) })]) {
    assert.equal(width.call({ getUIContext, text: '> quote', maximum: 300 }), 300);
  }
  for (const getUIContext of [detached, () => undefined, () => ({ afterUpdate: detached })]) {
    const { view } = fixture();
    view.host.getUIContext = getUIContext;
    view.toggleBubbleFold(user.id);
    assert.deepEqual(view.unfoldedBubbles, [user.id]);
    view.toggleBubbleFold(user.id);
    assert.deepEqual(view.unfoldedBubbles, []);
  }
});

test('quotes stay separate from foldable text and attachments retain their width allowance', () => {
  const { view } = fixture();
  const quoted = '> [Fix CI](task:t-9)\n> Investigate timeout';
  assert.equal(view.showsBubble({ ...user, text: quoted }), false);
  const typed = 'long line\n'.repeat(60).trim();
  const long = { ...user, text: quoted + '\n\n' + typed };
  assert.equal(view.isUserMessageFoldable(long), true);
  assert.ok(view.renderedUserMessageText(long).length < typed.length);
  view.unfoldedBubbles = [long.id];
  assert.equal(view.renderedUserMessageText(long), typed);
  assert.equal(view.messageMaximum({ ...user, filePaths: ['report'] }) - view.messageMaximum(user), 24);
});

test('only the latest assistant segment streams; the timestamp event resolves a replacement item', () => {
  const { view, model } = fixture();
  const next = { ...answer, id: 'next' };
  view.lines = [{ message: answer }, { message: next }, { id: 'status' }];
  assert.equal(view.isStreamingMessage(answer), false);
  assert.equal(view.isStreamingMessage(next), true);
  model.assistantReplyWorking = () => false;
  assert.equal(view.isStreamingMessage(next), false);
  const entry = { item: { message: { ...user, at: 1 } } };
  const callback = host.match(/MessageTimeTarget\(\{.*?onTime: (.*) \}\)/)[1];
  const tap = new Function('entry', 'return ' + stripTypeScriptTypes(callback)).call({ messages: view }, entry);
  entry.item = { message: { ...user, id: 'new', at: 2, ownerTarget: 'other' } };
  tap();
  assert.equal(view.timeMessageId, '');
  entry.item.message.ownerTarget = 'current';
  tap();
  assert.equal(view.timeMessageId, 'new');
  tap();
  assert.equal(view.timeMessageId, '');
});

test('folded work maps to the process header and long inspections batch only when expanded', () => {
  const { view } = fixture();
  const work = { id: 'tool', work: { inspectionSteps: Array.from({ length: 19 }, (_, id) => ({ kind: 'tool', id })) } };
  const rows = [new ConversationLine('tool', work), new ConversationLine('reply', { ...answer, processIds: ['tool'] })];
  assert.deepEqual(view.processLines(rows).map(line => line.id), ['process:answer', 'reply']);
  assert.equal(view.hiddenProcessAnchors.get('message:tool'), 'process:answer');
  view.openProcesses = ['answer'];
  const expanded = view.processLines(rows);
  assert.equal(view.hiddenProcessAnchors.size, 0);
  assert.equal(rows[0].soleProcessGroup, true);
  const batches = view.virtualWorkLines(expanded).filter(line => line.workBatch);
  assert.deepEqual(batches.map(line => line.workBatch.length), [6, 6, 6, 1]);
  assert.deepEqual(batches.map(line => line.continuation), [false, true, true, true]);
  assert.deepEqual(batches.map(line => line.joinsNext), [true, true, true, false]);
  view.toggleWorkGroup(rows[0]);
  assert.equal(view.virtualWorkLines([new ConversationLine('tool', work)]).length, 1);
});

test('a detached or superseded expansion cannot move the manual reading anchor', async () => {
  for (const cause of ['detached', 'scrolled', 'current']) {
    const { view, reading, frames, model } = fixture();
    const scrolls = [];
    view.lines = [new ConversationLine('process:answer')];
    view.syncTimeline = () => {};
    model.expandTurnProcess = async () => {};
    reading.scroller = { getItemRect: () => ({ y: 17, height: 20 }), scrollToIndex: (...args) => scrolls.push(args) };
    view.toggleProcess(answer);
    await Promise.resolve();
    assert.equal(frames.length, 1);
    if (cause === 'scrolled') reading.readingMotion++;
    reading.scroller.getItemRect = () => {
      if (cause === 'detached') throw new Error('detached');
      return { y: 90, height: 20 };
    };
    frames[0].action();
    assert.deepEqual(scrolls, cause === 'current' ? [[2, false, 'start', { extraOffset: -17 }]] : []);
  }
});

test('history restores context-only diagnostics and provider failures suppress only the matching echo', () => {
  const { view, model } = fixture();
  const diagnostic = { cacheHitPercent: null, cacheExpired: false };
  view.liveSelectedRow = () => ({ data: () => ({ diagnostic }) });
  assert.equal(view.sessionDiagnostics, null);
  view.viewingHistory = true;
  assert.equal(view.sessionDiagnostics, diagnostic);
  Object.defineProperty(view, 'sessionIssue', { value: { body: 'busy' } });
  const error = { id: 'error', event: { kind: 'provider_error', text: 'API Error: busy' } };
  model.messages = [error];
  assert.equal(view.issueEchoId, 'error');
  assert.equal(view.bodyKind({ ...error, text: 'busy' }), 'hidden');
  model.messages.push(user);
  assert.equal(view.issueEchoId, '');
});
