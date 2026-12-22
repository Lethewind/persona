import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { AutoEarlierFillBudget, DirectionReadingCoordinator, DirectionReadingMemory } from '../entry/src/main/ets/core/ConversationReading.ts';

const read = path => readFileSync(new URL('../entry/src/main/ets/' + path, import.meta.url), 'utf8');
const host = read('components/Conversation.ets');
const dock = read('models/ConversationDecisionDockModel.ets');
const surface = read('components/ConversationDecisionDock.ets');
const list = read('components/ConversationTranscriptList.ets');
const reader = read('models/ConversationTranscriptReading.ets');
const tokens = read('design/Tokens.ets');
const token = name => Number(tokens.match(new RegExp(`static readonly ${name}: number = ([\\d.]+);`))[1]);
const Tokens = { page: token('page'), gap: token('gap') };

test('Conversation delegates one virtual list, retaining the governed controls and their slots', () => {
  assert.ok(host.trimEnd().split('\n').length < 5500);
  assert.equal(host.match(/ConversationTranscriptList\(\{/g)?.length, 1);
  assert.doesNotMatch(host, /Repeat\(this\.lines\)|\.id\('chat\.transcript'\)/);
  assert.match(list, /@ComponentV2\s+export struct ConversationTranscriptList/);
  assert.match(list, /List\(\{ scroller: this\.reading\.scroller \}\)/);
  assert.doesNotMatch(list, /\b(?:Button|MenuItem)\s*\(|\.onClick\(|\.bindMenu\(/);
  assert.doesNotMatch(host, /(?:transcriptList|readingContent)\(part:/);
  assert.match(host, /@LocalBuilder readingContent\(\)[\s\S]*this\.readingContent\(\)\s+this\.readingPane\(\)/);
  for (const [slot, builder] of Object.entries({ notice: 'transcriptNoticeSlot', welcome: 'transcriptWelcomeSlot',
    history: 'transcriptList', latest: 'readingLatestSlot' })) {
    assert.ok(host.includes(`@LocalBuilder ${builder}()`));
    assert.ok(host.includes(`${slot}: this.${builder},`));
    assert.ok(list.includes(`@BuilderParam ${slot}: () => void;`));
    assert.ok(list.includes(`this.${slot}()`));
  }
  for (const id of ['chat.history.more', 'chat.engine.earlier_more', 'chat.latest']) assert.ok(host.includes(`.id('${id}')`));
  assert.match(host, /\.accessibilityText\(tr\('latest'\)\).*\.id\('chat\.latest'\)/);
  assert.match(list, /\.id\('chat\.transcript'\)/);
  assert.match(list, /ChatEdgeScrubOverlay\(\{/);
  assert.match(list, /Repeat\(this\.lines\)[\s\S]*\.templateId\(\(line: ConversationLine\): string => this\.lineTemplateId\(line\)\)\s*\.key\(\(line: ConversationLine\): string => line\.id\)/);
  const templates = [...list.matchAll(/\.template\('([^']+)'([\s\S]*?)\{ cachedCount: (\d+) \}/g)];
  assert.deepEqual(templates.map(([, id, , count]) => [id, Number(count)]), [
    ['message', 8], ['message_user', 6], ['message_work', 6], ['message_event', 3], ['message_engine_switch', 2],
    ['continuation', 4], ['process_reply', 4], ['plan', 2], ['next_step', 2], ['recap', 2], ['card', 4], ['decision', 2], ['model_change', 2]
  ]);
  for (const row of [list.slice(list.indexOf('Repeat(this.lines)'), templates[0].index), ...templates.map(match => match[2])]) {
    assert.match(row, /\.id\('chat\.line\.' \+ entry\.item\.id\)/);
  }
  assert.match(list, /\.cachedCount\(this\.model\.listCachedCount\('transcript', this\.environment\.activePaneCount\)\)/);
  assert.match(list, /RepeatMemOptStrategy\.ENABLE_AUTO_CACHE_OPTIMIZATION/);
  assert.match(list, /\.onScrollIndex\(.*this\.reading\.visibleRangeChanged\(start, end\)/);
  assert.match(list, /\.onReachEnd\(.*this\.reading\.reachedLatest\(\)/);
  assert.match(list, /\.onDidScroll\(.*this\.reading\.sampleDragAnchor\(\)/);
  assert.equal(dock.match(/this\.controlsHeight = height;\s*this\.reading\.dockHeightChanged\(\)/g)?.length, 1);
  assert.match(dock, /this\.measuredDecision = this\.model\.decision\.id;\s*this\.measureControls\(height\)/);
  for (const method of ['measureDecision', 'measureControls']) assert.equal(surface.split(`this.dock.${method}(Number(area.height))`).length, 2);
  assert.match(list, /\.onAreaChange\(.*this\.reading\.transcriptViewportChanged\(Number\(area.height\)\)/);
});

test('both process header paths pass the live Repeat item through to the owning builder', () => {
  assert.match(list, /@BuilderParam processHeader: \(entry: RepeatItem<ConversationLine>\) => void;/);
  assert.equal(list.match(/this\.processHeader\(entry\)/g)?.length, 2);
  assert.match(host, /processHeader: this\.processHeader\b/);
  const header = host.match(/@LocalBuilder processHeader\(entry: RepeatItem<ConversationLine>\) \{[\s\S]*?\n  \}/)[0];
  assert.match(header, /this\.messages\.processLabel\(entry\.item\.processReply!\)/);
  assert.match(header, /this\.messages\.toggleProcess\(entry\.item\.processReply!\)/);
  assert.match(header, /'chat\.turn\.process\.' \+ entry\.item\.processReply!\.itemId/);
});

// Run the full reader, including its field initializers and post-frame guards, with a fake native List.
const ScrollSource = { DRAG: 'drag', SCROLLER: 'scroller', FLING: 'fling', SCROLL_BAR_FLING: 'bar-fling' };
const Reader = new Function('FrameCallback', 'Scroller', 'ScrollSource', 'Edge', 'ScrollAlign', 'Tokens', 'AutoEarlierFillBudget',
  'DirectionReadingCoordinator', 'DirectionReadingMemory', stripTypeScriptTypes(reader.replace(/^import .*$/gm, '')
    .replace(/^export /gm, '').replace(/@ObservedV2|@Trace /g, '')) + '\nreturn ConversationTranscriptReading;')(
  class {}, class {}, ScrollSource, { Bottom: 'bottom' }, { CENTER: 'center' }, Tokens,
  AutoEarlierFillBudget, DirectionReadingCoordinator, DirectionReadingMemory);
const queueSend = read('components/ConversationControllers.ets').match(/async function runConversationQueueSendNow\([\s\S]*?^\}/m)[0];
const sendMethods = ['captureOwner', 'ownerCurrent', 'sendCurrent', 'sendAnchor', 'sendDraft', 'sendQueuedNow'].map(name =>
  (name === 'sendQueuedNow' ? host : dock).match(new RegExp(`^  (?:private )?(?:async )?${name}\\(.*?(?=\\n  [a-zA-Z@])`, 'ms'))[0]);
const Composer = new Function(stripTypeScriptTypes(`${queueSend}\nclass Composer { get dock() { return this; } get host() { return this; }\n${sendMethods.join('\n')}\n}`) + '\nreturn Composer;')();
const latestVisible = new Function('return ' + host.match(/if \((this\.reading\.jumpAvailable \|\| this\.reading\.unseenLatest .*?)\) \{/)[1]);

function fixture(kind = 'session', diameter = 54) {
  const frames = [], scrolls = [];
  let atNativeEnd = false;
  const model = {
    selected: { kind, machine: 'computer', session: 'chat' }, connected: true, draft: 'Message',
    canSend: () => true, isChat: () => false, connectionGeneration: () => 1, scope: () => 'scope', target: () => 'chat',
    owns: () => true, holdHistoryRendering: () => () => {}, refresh: async () => {}
  };
  const lines = [{ readingId: 'earlier' }, { readingId: 'task' }];
  const reading = new Reader({
    model: () => model, lines: () => lines, active: () => true, mounted: () => true, environment: () => ({ fontScale: 1 }),
    takeReturnAnchor: () => undefined, resetReadingUI() {},
    searchHitId: () => '', decisionTool: () => undefined, readingHeader: () => undefined, fieldFocused: () => false,
    photoOpen: () => false, showWelcome: () => false, latestDiameter: () => diameter, availableWidth: () => 390,
    assistantDockVisible: () => true, getUIContext: () => ({ postFrameCallback: frame => frames.push(frame) })
  });
  reading.readingRestoring = false;
  Object.assign(reading.scroller, {
    scrollEdge(edge) { scrolls.push(edge); atNativeEnd = true; }, isAtEnd: () => atNativeEnd,
    getItemRect: () => ({ y: 0, height: 90 })
  });
  const composer = Object.assign(new Composer(), {
    reading, model, active: true, mounted: true, admission: () => true, attachments: { attachments: [] },
    tryHandleSlashSubmit: () => false, queueSendNowKey: () => 'chat'
  });
  return { reading, composer, model, scrolls, visible: () => latestVisible.call({ reading, lines }),
    flush() { for (const frame of frames.splice(0)) frame.onFrame(0); },
    resize(height) {
      atNativeEnd = false;
      reading.dockHeightChanged();
      reading.transcriptViewportChanged(height);
      reading.visibleRangeChanged(reading.readingPrefix(), reading.readingPrefix());
    }
  };
}

for (const kind of ['session', 'conversation']) test(`${kind}: pinned reader follows queue growth despite lagging native offsets`, () => {
  const f = fixture(kind);
  for (const height of [590, 510, 350, 590]) {
    f.scrolls.length = 0;
    f.resize(height);
    assert.equal(f.visible(), false);
    f.flush();
    assert.equal(f.scrolls.at(-1), 'bottom');
    assert.equal(f.visible(), false);
  }
  f.reading.dockHeightChanged();
  f.scrolls.length = 0;
  f.reading.readingEpoch++;
  f.flush();
  assert.deepEqual(f.scrolls, []);
});

for (const action of ['sendDraft', 'sendQueuedNow']) test(`${action} pins before awaiting transport; a later history gesture wins`, async () => {
  const f = fixture();
  const { promise, resolve } = Promise.withResolvers();
  f.model.send = (_current, _text, staged) => { staged(); return promise; };
  f.model.repo = () => ({ call: () => promise });
  Object.assign(f.reading, { atEnd: false, jumpAvailable: true, unseenLatest: true, readingRestoring: true });
  const sending = f.composer[action]();
  assert.deepEqual(f.scrolls, ['bottom']);
  assert.equal(f.visible(), false);
  assert.equal(f.reading.readingRestoring, false);
  f.resize(440);
  f.reading.userScroll(-50, ScrollSource.DRAG);
  f.reading.finishScroll();
  f.flush();
  resolve(true);
  await sending;
  f.resize(325);
  f.flush();
  assert.deepEqual(f.scrolls, ['bottom']);
  assert.equal(f.reading.atEnd, false);
  assert.equal(f.visible(), true);
});

test('decision source search keeps the reading anchor on a failed page and can retry the same hit', async () => {
  for (const failure of ['false', 'throw']) {
    const { reading, model, scrolls, flush } = fixture();
    const anchor = { id: 'earlier', offset: -18, atEnd: false };
    Object.assign(reading, { atEnd: false, lastManualAnchor: anchor, readingAnchorReady: true, readingRestoring: true });
    reading.host.decisionTool = () => 'tool';
    reading.host.syncTimeline = () => { reading.lines[0] = { id: 'target', message: { id: 'source' } }; };
    reading.scroller.scrollToIndex = (index, animated, align) => scrolls.push([index, align]);
    let attempts = 0;
    Object.assign(model, {
      transcriptHistoryReady: true, hasMoreMessages: true, decisionSourceMessage: () => 'source',
      loadOlder: async () => {
        if (++attempts > 1) return true;
        if (failure === 'throw') throw new Error('page unavailable');
        return false;
      }
    });
    await reading.restoreReading();
    await reading.restoreReading(); // A queued layout pass must not restart a failed search.
    flush();
    assert.equal(attempts, 1);
    assert.deepEqual(scrolls, []);
    assert.equal(reading.lastManualAnchor, anchor);
    assert.equal(reading.atEnd, false);
    assert.equal(reading.readingFailed, true);
    assert.equal(reading.seekingHit, '');
    assert.equal(reading.searchedHit, '');
    reading.retryReading();
    flush();
    await Promise.resolve();
    flush();
    reading.clearSearchHighlight();
    assert.equal(attempts, 2);
    assert.equal(reading.readingFailed, false);
    assert.equal(reading.searchedHit, reading.hitScope());
    assert.deepEqual(scrolls, [[reading.readingPrefix(), 'center']]);
  }
});

test('pending sends yield before the first drag delta but ignore residual downward momentum', async () => {
  assert.match(list, /\.onScrollStart\(.*this\.reading\.startScroll\(\)/);
  for (const [gesture, follows] of [
    [reading => reading.startScroll(), false],
    [reading => reading.userScroll(-1, ScrollSource.DRAG), false],
    [reading => reading.userScroll(-1, ScrollSource.FLING), false],
    [reading => reading.userScroll(1, ScrollSource.FLING), true],
    [reading => reading.userScroll(1, ScrollSource.SCROLL_BAR_FLING), true],
    [reading => reading.userScroll(-1, ScrollSource.SCROLLER), true]
  ]) {
    const { reading, composer, model, scrolls } = fixture();
    const gate = Promise.withResolvers();
    reading.atEnd = false;
    composer.canOfflineStageTextDraft = () => true;
    Object.assign(model, { connected: false, offlineQueueOptIn: true, queueOfflineMessage: () => gate.promise });
    const sending = composer.sendDraft();
    gesture(reading);
    gate.resolve(true);
    await sending;
    assert.deepEqual(scrolls, follows ? ['bottom'] : []);
    assert.equal(reading.atEnd, follows);
  }
});

test('local staging never overrides motion or navigation during attachment preparation', async () => {
  for (const change of ['drag', 'navigation', 'failure']) {
    const f = fixture();
    const gate = Promise.withResolvers();
    f.reading.atEnd = false;
    f.composer.attachmentOwner = f.composer.captureOwner();
    f.composer.attachmentReady = true;
    f.composer.attachments = { attachments: [{ kind: 'image' }], prepareSend: () => gate.promise };
    f.model.prepareMessageText = text => text;
    f.model.sendPrepared = async (_prepared, _draft, _context, _current, staged) => { staged(); return true; };
    const sending = f.composer.sendDraft();
    if (change === 'drag') f.reading.userScroll(-55, ScrollSource.DRAG);
    if (change === 'navigation') f.reading.readingEpoch++;
    if (change === 'failure') gate.reject(new Error('preparation failed'));
    else gate.resolve({});
    await sending;
    f.flush();
    assert.equal(f.visible(), true);
    assert.deepEqual(f.scrolls, []);
  }
});

test('offline sends follow only after successful staging for the same viewport', async () => {
  for (const scenario of ['staged', 'failed', 'drag']) {
    const f = fixture();
    f.reading.atEnd = false;
    f.composer.canOfflineStageTextDraft = () => true;
    Object.assign(f.model, { connected: false, offlineQueueOptIn: true, queueOfflineMessage: async () => scenario !== 'failed' });
    const sending = f.composer.sendDraft();
    assert.deepEqual(f.scrolls, []);
    if (scenario === 'drag') f.reading.userScroll(-12, ScrollSource.DRAG);
    await sending;
    assert.equal(f.visible(), scenario !== 'staged');
    assert.equal(f.scrolls.length, scenario === 'staged' ? 1 : 0);
  }
});

test('a late saved position cannot override a new send or a deliberate drag into history', async () => {
  for (const send of [true, false]) {
    const f = fixture('conversation');
    const { promise, resolve } = Promise.withResolvers();
    f.model.selected.data = () => ({});
    Object.assign(f.model, {
      profile: {}, transcriptHistory: () => 'history', captureView: () => ({ valid: () => true, read: () => promise }),
      send: async (_current, _text, staged) => { staged(); return true; }
    });
    f.reading.syncReading();
    assert.equal(f.reading.readingRestoring, true);
    if (send) await f.composer.sendDraft();
    else f.reading.userScroll(-40, ScrollSource.DRAG);
    resolve(JSON.stringify({ id: 'earlier', offset: -12, atEnd: !send }));
    await promise;
    f.resize(400);
    f.flush();
    assert.equal(f.reading.readingRestoring, false);
    assert.equal(f.visible(), !send);
    assert.equal(f.scrolls.length > 0, send);
  }
});

test('a handled slash command, blocked draft or duplicate queue request leaves history alone', async () => {
  const f = fixture();
  f.reading.atEnd = false;
  f.composer.tryHandleSlashSubmit = () => true;
  await f.composer.sendDraft();
  f.model.canSend = () => false;
  f.composer.tryHandleSlashSubmit = () => false;
  await f.composer.sendDraft();
  f.composer.queueSendNowTarget = 'chat';
  await f.composer.sendQueuedNow();
  f.resize(330);
  f.flush();
  assert.deepEqual(f.scrolls, []);
  assert.equal(f.visible(), true);
});

test('the trailing progress row clears the scaled latest button, above the entire sibling dock exactly once', () => {
  assert.match(host, /Column\(\) \{ this\.readingSection\(\) \}\.width\('100%'\)\.layoutWeight\(1\)\.clip\(true\)[\s\S]*?else Column\(\) \{ this\.interactionPane\(\) \}/);
  assert.equal(host.match(/bottom: this\.reading\.latestBottom/g)?.length, 2);
  assert.match(list, /\.contentEndOffset\(this\.reading\.transcriptEndInset\(\)\)/);
  for (const kind of ['session', 'conversation']) for (const diameter of [54, 66.7]) {
    const f = fixture(kind, diameter);
    for (const queue of [0, 48, 160]) {
      const dockTop = 820 - 80 /* composer */ - 44 /* task */ - queue;
      f.resize(dockTop);
      const fabBottom = f.reading.transcriptHeight - f.reading.latestBottom;
      const fabTop = fabBottom - diameter;
      const progressBottom = f.reading.transcriptHeight - f.reading.transcriptEndInset();
      assert.equal(dockTop - fabBottom, Tokens.page);
      assert.ok(Math.abs(fabTop - progressBottom - Tokens.gap) < 0.001);
    }
  }
});
