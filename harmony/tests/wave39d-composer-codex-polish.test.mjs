import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/core/') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ts') ? specifier : specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
  }
});

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function readJsonMap(locale, file) {
  const parsed = JSON.parse(readFileSync(resolve(resRoot, locale, 'element', file), 'utf8'));
  return new Map(parsed.string.map((entry) => [entry.name, entry.value]));
}

const codexWaiting = await import('../entry/src/main/ets/core/CodexWaiting.ts');
const compaction = await import('../entry/src/main/ets/core/ComposerCompaction.ts');
const agentPreview = await import('../entry/src/main/ets/core/AgentRowPreview.ts');
const pastePrompt = await import('../entry/src/main/ets/core/ComposerPastePrompt.ts');
const { ProjectAgent } = await import('../entry/src/main/ets/models/ProjectCatalog.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

const controlsSrc = readEts('design/Controls.ets');
const buttonStylesMatch = controlsSrc.match(/static touchRegion\(side: number\): Rectangle \{[\s\S]*?barTouchRegion\(height: number\): Rectangle \{[\s\S]*?\n  \}/);
assert.ok(buttonStylesMatch, 'Controls.ets defines touchRegion and barTouchRegion');
const ButtonStyleFns = new Function(
  stripTypeScriptTypes('class Helper {\n' + buttonStylesMatch[0] + '\n}') + '\nreturn Helper;'
)();

test('1. CodexWaiting predicate matches only genuine non-assistant waiting Codex sessions', () => {
  assert.equal(codexWaiting.isCodexEngineName('codex'), true);
  assert.equal(codexWaiting.isCodexEngineName('Codex-App'), true);
  assert.equal(codexWaiting.isCodexEngineName('codex_app_server'), true);
  assert.equal(codexWaiting.isCodexEngineName('codex_history'), true);
  assert.equal(codexWaiting.isCodexEngineName('openai-codex'), true);
  assert.equal(codexWaiting.isCodexEngineName('claude'), false);
  assert.equal(codexWaiting.isCodexEngineName('claude-code'), false);
  assert.equal(codexWaiting.isCodexEngineName(''), false);

  assert.equal(codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, agent: 'codex', status: 'idle' }), true);
  assert.equal(codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, launcher: 'codex', status: 'waiting' }), true);
  assert.equal(codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, launcher: 'codex-app' }), true);
  assert.equal(codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, engine: 'codex' }, 'idle'), true);

  assert.equal(
    codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, agent: 'codex', assistant: true, status: 'idle' }),
    false,
    'prepared assistant threads keep assistant copy even when awaiting first message'
  );
  assert.equal(
    codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, agent: 'claude', status: 'idle' }),
    false,
    'Claude rows must never match Codex waiting wording'
  );
  assert.equal(
    codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, status: 'idle' }),
    false,
    'sessions without explicit Codex engine/launcher must not match'
  );
  assert.equal(
    codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, agent: 'codex', status: 'working' }),
    false,
    'working Codex sessions are no longer waiting'
  );
  assert.equal(
    codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, agent: 'codex', status: 'idle' }, 'needs_you'),
    false,
    'needs_you rows override Codex waiting status'
  );
  assert.equal(
    codexWaiting.isCodexWaitingSession({ awaiting_first_message: true, agent: 'codex', archived: true, status: 'idle' }),
    false
  );
  assert.equal(codexWaiting.isCodexWaitingSession({ awaiting_first_message: false, agent: 'codex', status: 'idle' }), false);
  assert.equal(codexWaiting.isCodexWaitingSession(undefined), false);

  assert.equal(codexWaiting.codexWaitingComputerName('  Mac Studio  ', 'this computer'), 'Mac Studio');
  assert.equal(codexWaiting.codexWaitingComputerName('   ', 'this computer'), 'this computer');
});

test('2. Row preview, ProjectAgent, AgentDirectoryRowContent, and Conversation restrict waiting wording to Codex only', () => {
  const baseCatalog = readJsonMap('base', 'string.json');
  const tr = (k) => baseCatalog.get(k) || k;
  const now = Date.parse('2026-12-06T12:00:00Z');

  assert.equal(
    agentPreview.agentRowPreview({ awaiting_first_message: true, agent: 'codex', status: 'idle', last_text: 'ignored' }, 'idle', false, now, tr),
    'Waiting for its first message'
  );
  assert.equal(
    agentPreview.agentRowPreview({ awaiting_first_message: true, agent: 'claude', status: 'idle', last_text: 'Claude answer' }, 'idle', false, now, tr),
    'Claude answer'
  );
  assert.equal(
    agentPreview.agentRowPreview({ awaiting_first_message: true, agent: 'codex', assistant: true, last_text: 'Prepared assistant' }, 'idle', false, now, tr),
    'Prepared assistant'
  );

  const codexRow = ResourceRow.from({ id: 'c1', agent: 'codex', awaiting_first_message: true, status: 'idle' }, 'session');
  const codexAgent = new ProjectAgent(codexRow, codexRow.data());
  assert.equal(codexAgent.isCodexWaiting, true);

  const claudeRow = ResourceRow.from({ id: 'c2', agent: 'claude', awaiting_first_message: true, status: 'idle' }, 'session');
  const claudeAgent = new ProjectAgent(claudeRow, claudeRow.data());
  assert.equal(claudeAgent.isCodexWaiting, false);

  const dirContentSrc = readEts('components/AgentDirectoryRowContent.ets');
  assert.match(dirContentSrc, /resolvedPreview\s*\(/);
  assert.match(dirContentSrc, /this\.agent\.isCodexWaiting\s*\?\s*tr\('agent_preview_first_message'\)\s*:\s*this\.agent\.preview/);
  assert.doesNotMatch(dirContentSrc, /\.data\(\)/, 'AgentDirectoryRowContent must never parse JSON via .data() during render');

  const projectsSrc = readEts('components/ProjectsPage.ets');
  assert.match(projectsSrc, /accessibilityText\(\[.*agent\.isCodexWaiting\s*\?\s*tr\('agent_preview_first_message'\)\s*:\s*agent\.preview/);

  const convSrc = readEts('components/Conversation.ets');
  assert.ok(convSrc.split('\n').length < 7050, `Conversation.ets line count ${convSrc.split('\n').length} >= 7050`);
  assert.match(readEts('models/ConversationMessages.ets'), /isCodexWaitingSession\(row\.data\(\), row\.state\)/);
  const dockSrc = readEts('models/ConversationDecisionDockModel.ets');
  assert.match(dockSrc, /codex_first_message_placeholder/);
  assert.match(dockSrc, /composerPlaceholder\(\):string\s*\{[^}]*this\.model\.selected\.kind\s*===\s*'conversation'\) return tr\('chat_ask_persona'\)[\s\S]*if \(this\.messages\.isCodexWaiting\(\)\)/);
  assert.match(dockSrc, /supportsImagePaste:\s*!this\.model\.agentInputNotice\(\)\s*&&\s*!this\.messages\.isCodexWaiting\(\)\s*&&\s*this\.composerAvailable\(\)/);
  assert.match(convSrc, /isCodexWaiting:\s*\(\): boolean => this\.messages\.isCodexWaiting\(\)/);
  const transcriptSrc = readEts('components/ConversationTranscriptList.ets');
  const transcriptStart = transcriptSrc.indexOf('@Builder transcriptList()');
  const repeatStart = transcriptSrc.indexOf('Repeat(this.lines)', transcriptStart);
  assert.ok(transcriptStart >= 0 && repeatStart > transcriptStart);
  const transcriptSlice = transcriptSrc.slice(transcriptStart, repeatStart);
  assert.match(transcriptSlice, /this\.isCodexWaiting\(\)[\s\S]*identity:\s*'chat\.codex_waiting'/);
});

test('3. Inline Paste trailing capsule keeps placeholder at leading edge, clears expand button, and preserves >=44vp hit target & gating', () => {
  assert.equal(pastePrompt.resolveInlinePasteOffer({
    focused: false, draft: '', changeCount: 3, consumedChangeCount: 0, detectedKind: 'text', supportsImagePaste: true
  }), null);
  assert.equal(pastePrompt.resolveInlinePasteOffer({
    focused: true, draft: 'hello', changeCount: 3, consumedChangeCount: 0, detectedKind: 'text', supportsImagePaste: true
  }), null);
  assert.equal(pastePrompt.resolveInlinePasteOffer({
    focused: true, draft: '', changeCount: 3, consumedChangeCount: 3, detectedKind: 'text', supportsImagePaste: true
  }), null);
  assert.equal(pastePrompt.resolveInlinePasteOffer({
    focused: true, draft: '', changeCount: 4, consumedChangeCount: 3, detectedKind: 'image', supportsImagePaste: false
  }), null);
  const textOffer = pastePrompt.resolveInlinePasteOffer({
    focused: true, draft: '', changeCount: 5, consumedChangeCount: 2, detectedKind: 'text', supportsImagePaste: true
  });
  assert.deepEqual(textOffer, { kind: 'text', changeCount: 5, labelKey: 'composer_paste_clipboard' });

  const capsuleRegion = ButtonStyleFns.barTouchRegion(28);
  assert.ok(capsuleRegion.height >= 44, 'capsule responseRegion height must be >= 44vp');

  const slotSrc = readEts('components/ConversationComposerPasteSlot.ets');
  assert.match(slotSrc, /Row\(\{\s*space:\s*Tokens\.spaceS\s*\}\)/);
  assert.match(slotSrc, /Text\(this\.placeholder\)[\s\S]*\.layoutWeight\(1\)[\s\S]*\.hitTestBehavior\(HitTestMode\.None\)/);
  assert.match(slotSrc, /Button\(\{\s*type:\s*ButtonType\.Capsule/);
  assert.match(slotSrc, /Text\(tr\('composer_paste_action'\)\)/);
  assert.match(slotSrc, /\.fontSize\(Tokens\.typeSize\('caption', this\.env\.isCompactSlab\)\)/);
  assert.match(slotSrc, /\.minFontScale\(Tokens\.typeMinScale\('caption'\)\)/);
  assert.match(slotSrc, /\.maxFontScale\(Tokens\.typeMaxScale\('caption'\)\)/);
  assert.match(slotSrc, /\.borderRadius\(Tokens\.radiusCapsule\)/);
  assert.match(slotSrc, /\.constraintSize\(\{\s*minHeight:\s*28\s*\}\)/);
  assert.match(slotSrc, /\.responseRegion\(ButtonStyles\.barTouchRegion\(28\)\)/);
  assert.match(slotSrc, /\.accessibilityText\(tr\(this\.offer\.labelKey\)\)/);
  assert.match(slotSrc, /Motion\.fadeScale\(this\.reduceMotion\)/);
  assert.match(slotSrc, /\.hitTestBehavior\(HitTestMode\.Block\)/);
  assert.match(slotSrc, /\.hitTestBehavior\(HitTestMode\.Transparent\)/);

  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /ConversationComposerPasteSlot\(\{[\s\S]*placeholder:\s*this\.dock\.composerPlaceholder\(\)[\s\S]*reduceMotion:\s*this\.environment\.reduceMotion/);
  assert.match(convSrc, /right:\s*Tokens\.inset\s*\+\s*\(this\.dock\.hasInlineDraftExpand\(\)\s*\?\s*this\.dock\.restingSize\.target\s*:\s*0\)/);
  assert.match(readEts('models/ConversationDecisionDockModel.ets'), /composerPinned\('core\/composer\.expand'\) && this\.offersDraftEditor\(\)/);
});

test('4. Composer compaction status pill resolves running, recent done, dismissible failed, ReduceMotion, and 44vp close hit target', () => {
  const now = Date.parse('2026-12-06T12:00:00Z');
  const recentFinished = new Date(now - 20_000).toISOString();
  const staleFinished = new Date(now - 90_000).toISOString();
  const recentFailed = new Date(now - 120_000).toISOString();
  const staleFailed = new Date(now - 15 * 60_000).toISOString();

  const runningRun = compaction.parseCompactionRun({ compaction: { state: 'running', started_at: 't1' } });
  assert.deepEqual(
    compaction.resolveComposerCompactionNotice({
      run: runningRun,
      previousState: undefined,
      nowMs: now,
      unknownErrorLabel: 'Unknown error'
    }),
    { kind: 'running', key: 't1|running', error: '' }
  );

  assert.deepEqual(
    compaction.resolveComposerCompactionNotice({
      run: null,
      previousState: undefined,
      nowMs: now,
      inFlight: true,
      unknownErrorLabel: 'Unknown error'
    }),
    { kind: 'running', key: 'in_flight', error: '' }
  );

  const doneStale = compaction.parseCompactionRun({ compaction: { state: 'done', started_at: 't1', finished_at: staleFinished } });
  assert.equal(
    compaction.resolveComposerCompactionNotice({
      run: doneStale,
      previousState: undefined,
      nowMs: now,
      unknownErrorLabel: 'Unknown error'
    }),
    null,
    'stale done compaction on cold open stays hidden'
  );
  assert.deepEqual(
    compaction.resolveComposerCompactionNotice({
      run: doneStale,
      previousState: 'running',
      nowMs: now,
      unknownErrorLabel: 'Unknown error'
    }),
    { kind: 'done', key: 't1|done', error: '' },
    'done compaction observed transitioning from running still shows briefly'
  );
  const doneRecent = compaction.parseCompactionRun({ compaction: { state: 'done', started_at: 't2', finished_at: recentFinished } });
  assert.deepEqual(
    compaction.resolveComposerCompactionNotice({
      run: doneRecent,
      previousState: undefined,
      nowMs: now,
      unknownErrorLabel: 'Unknown error'
    }),
    { kind: 'done', key: 't2|done', error: '' }
  );

  const failedRecent = compaction.parseCompactionRun({
    compaction: { state: 'failed', started_at: 't3', finished_at: recentFailed, error: '   ' }
  });
  assert.deepEqual(
    compaction.resolveComposerCompactionNotice({
      run: failedRecent,
      previousState: undefined,
      nowMs: now,
      unknownErrorLabel: 'Unknown error'
    }),
    { kind: 'failed', key: 't3|failed', error: 'Unknown error' }
  );
  assert.equal(
    compaction.resolveComposerCompactionNotice({
      run: failedRecent,
      previousState: undefined,
      nowMs: now,
      dismissedFailedKey: 't3|failed',
      unknownErrorLabel: 'Unknown error'
    }),
    null
  );
  const failedStale = compaction.parseCompactionRun({
    compaction: { state: 'failed', started_at: 't4', finished_at: staleFailed, error: 'Timeout' }
  });
  assert.equal(
    compaction.resolveComposerCompactionNotice({
      run: failedStale,
      previousState: undefined,
      nowMs: now,
      unknownErrorLabel: 'Unknown error'
    }),
    null
  );

  // Second WS inFlight compaction starting while prior run still reads done/failed
  assert.deepEqual(
    compaction.resolveComposerCompactionNotice({
      run: doneRecent,
      previousState: 'done',
      nowMs: now,
      inFlight: true,
      unknownErrorLabel: 'Unknown error'
    }),
    { kind: 'running', key: 'in_flight', error: '' },
    'inFlight over prior done run must use in_flight key rather than stale t2|done'
  );
  assert.deepEqual(
    compaction.resolveComposerCompactionNotice({
      run: failedRecent,
      previousState: 'failed',
      nowMs: now,
      dismissedFailedKey: 't3|failed',
      inFlight: true,
      unknownErrorLabel: 'Unknown error'
    }),
    { kind: 'running', key: 'in_flight', error: '' },
    'inFlight over prior dismissed failed run must show running with in_flight key'
  );

  const closeRegion = ButtonStyleFns.touchRegion(24);
  assert.equal(closeRegion.width, 44);
  assert.equal(closeRegion.height, 44);

  const colorsSrc = readEts('design/Colors.ets');
  assert.match(colorsSrc, /readonly\s+chip:\s*ResourceColor/);
  assert.match(colorsSrc, /readonly\s+positiveWash:\s*ResourceColor/);

  const motionSrc = readEts('design/Motion.ets');
  assert.match(motionSrc, /static\s+slideFade\(/);

  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /if\s*\(!this\.model\.demo\)\s*ConversationCompactionPill\(\{\s*model:\s*this\.model/);
  assert.match(convSrc, /ConversationCompactionPill\([\s\S]*this\.composer\(\)/);

  const pillSrc = readEts('components/ConversationCompactionPill.ets');
  assert.match(pillSrc, /this\.seenState = inFlight \? 'running' : run\?\.state;/);
  assert.doesNotMatch(pillSrc, /this\.notice!/, 'must never non-null assert this.notice! inside exit-transition closures');
  assert.match(pillSrc, /failedNotice\(failedError:\s*string,\s*failedKey:\s*string\)/);
  assert.match(pillSrc, /\.layoutWeight\(1\)[\s\S]*maxLines\(3\)/);
  assert.match(pillSrc, /\.width\('100%'\)\s*\n\s*\.constraintSize\(\{\s*maxWidth:\s*360\s*\}\)/);
  assert.match(pillSrc, /\.borderRadius\(Tokens\.radiusCard\)/);
  assert.match(pillSrc, /radius:\s*Tokens\.radiusCard/);
  assert.match(pillSrc, /justifyContent\(FlexAlign\.Center\)/);
  assert.match(pillSrc, /backgroundColor\(Colors\.chip\)/);
  assert.match(pillSrc, /backgroundColor\(Colors\.positiveWash\)/);
  assert.match(pillSrc, /backgroundColor\(Colors\.dangerWash\)/);
  assert.match(pillSrc, /Motion\.slideFade\(this\.env\.reduceMotion/);
  assert.match(pillSrc, /\.animation\(Motion\.state\(this\.env\.reduceMotion\)\)/);
  assert.match(pillSrc, /clearDoneTimer\(\)/);
  assert.match(pillSrc, /id\('chat\.compaction'\)/);
  assert.match(pillSrc, /id\('chat\.compaction\.close'\)/);
  assert.match(pillSrc, /responseRegion\(ButtonStyles\.touchRegion\(24\)\)/);
});

test('5. Wave 39D 4-locale string parity across base, en_US, zh_CN, ja_JP', () => {
  const expectedKeys = [
    'composer_paste_action',
    'composer_compaction_running',
    'composer_compaction_done',
    'composer_compaction_failed',
    'compaction_unknown_error',
    'codex_first_message_placeholder',
    'codex_waiting_empty_title',
    'codex_waiting_empty_hint',
    'codex_waiting_computer_fallback'
  ];
  for (const locale of LOCALES) {
    const map = readJsonMap(locale, 'wave39_composer_codex.json');
    assert.deepEqual([...map.keys()], expectedKeys, locale + ' wave39_composer_codex.json exact keys');
    for (const key of expectedKeys) {
      const value = map.get(key);
      assert.equal(typeof value, 'string');
      assert.ok(value.trim().length > 0, locale + ' non-empty ' + key);
    }
    assert.ok(!/clipboard/i.test(map.get('composer_paste_action')), locale + ' visible Paste label omits clipboard');
    assert.ok(map.get('composer_compaction_failed').includes('{error}'), locale + ' error placeholder');
    assert.ok(map.get('codex_first_message_placeholder').includes('{computer}'), locale + ' computer placeholder');
    assert.ok(map.get('codex_waiting_empty_title').includes('{computer}'), locale + ' computer title placeholder');
  }
});
