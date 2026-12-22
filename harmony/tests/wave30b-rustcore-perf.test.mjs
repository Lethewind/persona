import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { startCore } from './core-host/host.mjs';

const state = {
  coreSort: (raw) => {
    const req = JSON.parse(raw);
    const ids = req.sessions.map((s) => s.session_id);
    const working = req.sessions.filter((s) => s.state === 'working').length;
    const needs = req.sessions.filter((s) => s.state === 'needs_you').length;
    const filtered = req.settings.quick === 'needsYou'
      ? req.sessions.filter((s) => s.state === 'needs_you').map((s) => s.session_id)
      : req.settings.quick === 'working'
        ? req.sessions.filter((s) => s.state === 'working').map((s) => s.session_id)
        : ids;
    return JSON.stringify({
      counts: { needsYou: needs, working, unread: 0, agentIntroducedUnread: 0 },
      filter_counts: { needsYou: needs, working, unread: 0, backgroundWaiting: 0 },
      groups: filtered.length ? [{ id: 'state/working', title: 'Working', rows: filtered, visible_rows: filtered, folded: false }] : [],
      rows: filtered.map((id) => ({ id })),
      quiet_title: filtered.length ? 'Quiet' : null,
      unread_shown: [],
      filtered
    });
  },
  evictedFiles: [],
  evictedModules: [],
  evictFail: false
};
globalThis.__wave30bState = state;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_core_ohos.so') {
      return { url: 'wave30b-mock:libpersona_core_ohos', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.')) {
      return { url: 'wave30b-mock:' + specifier, shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(base)) return { url: base.href, shortCircuit: true };
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      const etsUrl = new URL(specifier + '.ets', context.parentURL);
      if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave30b-mock:libpersona_core_ohos') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export default {
          coreProjectSort: (raw) => globalThis.__wave30bState.coreSort(raw),
          coreProjectAgentViews: (raw) => raw
        };`
      };
    }
    if (url === 'wave30b-mock:@kit.AbilityKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const AbilityConstant = { MemoryLevel: { MEMORY_LEVEL_MODERATE: 0, MEMORY_LEVEL_LOW: 1, MEMORY_LEVEL_CRITICAL: 2 } };
        export const appMemoryOptimizer = {
          async evictFilePages(files) {
            if (globalThis.__wave30bState.evictFail) throw new Error('evict_file_failed');
            globalThis.__wave30bState.evictedFiles.push(...files);
          },
          async evictModuleFilePages(modules) {
            if (globalThis.__wave30bState.evictFail) throw new Error('evict_module_failed');
            globalThis.__wave30bState.evictedModules.push(...modules);
          }
        };`
      };
    }
    if (url.startsWith('wave30b-mock:')) {
      return { format: 'module', shortCircuit: true, source: 'export {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/^@ObservedV2\s*$/gm, '')
        .replace(/^(\s*)@Trace\s+/gm, '$1')
        .replace(/^@Concurrent\s*$/gm, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const {
  attachCoreProjectionTarget,
  clearCoreProjectionCaches,
  getCoreProjections,
  hasCoreProjection,
  registerCoreProjections,
  resetCoreProjections,
  unwrapCoreRecentsPayload
} = await import('../entry/src/main/ets/core/CoreProjections.ts');

const {
  IncrementalMarkdownCache,
  bindStreamMarkdownCoreHooks,
  plainOpenFenceMarkdown,
  repairStreamingMarkdown,
  splitStreamChunks,
  splitStreamChunksRaw
} = await import('../entry/src/main/ets/core/StreamMarkdown.ts');

const {
  bindInteractionAnswerCoreHooks,
  clearInteractionDecisionCaches,
  decodeInteractionDecision,
  displayAnswerOption,
  interactionResolution,
  projectQuestionAnswer,
  recommendedOptionTitle
} = await import('../entry/src/main/ets/models/InteractionDecision.ets');

const {
  ScheduledChatOrigins,
  assistantSidebarChats,
  bindRecentsCoreHooks,
  lookupRecentSetupModelCore,
  recordRecentConversation,
  recordRecentSetupCore,
  selectRecentSetupCardsCore,
  selectShownRecentConversations
} = await import('../entry/src/main/ets/models/AssistantRecentChats.ets');

const {
  RecentAgentSetup,
  bindAgentSetupCoreHooks,
  rememberAgentSetup
} = await import('../entry/src/main/ets/models/AgentLaunchChoices.ets');

const {
  bindViewedImagesCoreHooks,
  projectViewedImagesLine
} = await import('../entry/src/main/ets/core/MessageImageGallery.ts');

const {
  TranscriptReducer,
  bindDomainCoreHooks,
  projectCoreTaskIndex,
  projectCoreTurns
} = await import('../entry/src/main/ets/core/Domain.ts');

const {
  CoreAgentListAdapter,
  activeAgentListAdapterCount,
  clearAgentListSortCaches,
  sortPayloadDigest
} = await import('../entry/src/main/ets/core/AgentListAdapter.ts');

const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const {
  NativeMemoryOptimizer,
  filterValidEvictableFiles,
  isValidEvictableFileName
} = await import('../entry/src/main/ets/platform/NativeMemoryOptimizer.ets');

// Attach every production module consumer to the central CoreProjections registry (mirroring NativeCore.ets).
attachCoreProjectionTarget((hooks) => {
  bindStreamMarkdownCoreHooks({
    projectStreamChunks: hooks.coreProjectStreamChunks,
    projectStreamRepair: hooks.coreProjectStreamRepair,
    projectPlainOpenFence: hooks.coreProjectPlainOpenFence
  });
  bindInteractionAnswerCoreHooks({
    projectAnswer: hooks.coreProjectAnswer,
    displayAnswer: hooks.coreDisplayAnswer
  });
  bindRecentsCoreHooks({ projectRecents: hooks.coreProjectRecents });
  bindAgentSetupCoreHooks({ projectRecents: hooks.coreProjectRecents });
  bindViewedImagesCoreHooks({ projectViewedImages: hooks.coreProjectViewedImages });
  bindDomainCoreHooks({
    projectTurns: hooks.coreProjectTurns,
    projectTaskIndex: hooks.coreProjectTaskIndex
  });
});

const fixtureBase = new URL('../../spec/fixtures/', import.meta.url);
const readFixture = (rel) => JSON.parse(readFileSync(new URL(rel, fixtureBase), 'utf8'));

async function withHost(context, fn) {
  const host = startCore();
  context.after(() => host.kill(), { timeout: 1_000 });
  try {
    await fn(host);
  } finally {
    try {
      await host.end();
    } finally {
      host.kill();
    }
  }
}

// ---------------------------------------------------------------------------
// 1. StreamChunks, StreamRepair & PlainOpenFence: Rust core vs TS fallback parity
// ---------------------------------------------------------------------------
test('StreamMarkdown projections achieve 100% parity between Rust host_replay and TS fallback across all 21 chunk fixtures and repair/fence cases', { timeout: 20_000 }, async (context) => {
  await withHost(context, async (host) => {
    const streamDoc = readFixture('stream-chunks/split.json');
    assert.equal(streamDoc.cases.length, 21);

    const chunkTable = new Map();
    for (const c of streamDoc.cases) {
      const rustOut = await host.projection('stream_chunks', c.input);
      assert.deepEqual(rustOut, c.expected, `host_replay baseline: ${c.name}`);
      chunkTable.set(JSON.stringify(c.input), JSON.stringify(rustOut));
    }

    const repairSamples = [
      'text\n```ts\nconst a',
      '~~~~\nx\n',
      '```\na\n```\ndone',
      '看这段：\n```swi',
      '```mermaid',
      '```\nlet a = 1\n``',
      '1. 安装依赖：\n\n   ```bash\n   npm install',
      '- 第一项\n-',
      '正文\n##',
      '这是 **重要',
      '| a | b |\n',
      '| a | b |\n| --',
      '| a | b |\n| --- | --- |\n| 1',
      '| a | b |\n| --- | --- |\n| 1 | 2 |\n'
    ];
    const repairTable = new Map();
    for (const text of repairSamples) {
      const rustOut = await host.projection('stream_repair', { text });
      repairTable.set(JSON.stringify({ text }), JSON.stringify(rustOut));
    }

    const plainSamples = [
      { text: '看图：\n```mermaid\ngraph TD', drawn: ['mermaid', 'math'] },
      { text: '  ~~~ math \nx^2\n', drawn: ['mermaid', 'math'] },
      { text: '```mermaid\ngraph TD\n```\n', drawn: ['mermaid', 'math'] },
      { text: '```swift\nlet', drawn: ['mermaid', 'math'] },
      { text: '$$\n```mermaid\nx', drawn: ['mermaid', 'math'] }
    ];
    const plainTable = new Map();
    for (const input of plainSamples) {
      const rustOut = await host.projection('plain_open_fence', input);
      plainTable.set(JSON.stringify(input), JSON.stringify(rustOut));
    }

    let nativeChunkHits = 0;
    let nativeRepairHits = 0;
    let nativePlainHits = 0;

    registerCoreProjections({
      coreProjectStreamChunks: (raw) => { nativeChunkHits++; return chunkTable.get(raw); },
      coreProjectStreamRepair: (raw) => { nativeRepairHits++; return repairTable.get(raw); },
      coreProjectPlainOpenFence: (raw) => { nativePlainHits++; return plainTable.get(raw); }
    });
    assert.equal(hasCoreProjection('coreProjectStreamChunks'), true);

    try {
      // Native path
      const nativeChunkOutputs = streamDoc.cases.map((c) => splitStreamChunksRaw(c.input.text));
      const nativeRepairOutputs = repairSamples.map((text) => repairStreamingMarkdown(text));
      const nativePlainOutputs = plainSamples.map((s) => plainOpenFenceMarkdown(s.text, s.drawn));
      assert.equal(nativeChunkHits, 20, 'non-empty 20 fixtures invoke native coreProjectStreamChunks');
      assert.equal(nativeRepairHits, repairSamples.length);
      assert.equal(nativePlainHits, plainSamples.length);

      // IncrementalMarkdownCache repairs open streaming code fence into a formatted code block
      const cache = new IncrementalMarkdownCache();
      const blocks = cache.update('Intro\n\n```ts\nconst a = 1', true);
      assert.equal(blocks.length, 2);
      assert.equal(blocks[0].block.kind, 'paragraph');
      assert.equal(blocks[1].block.kind, 'code');
      assert.equal(blocks[1].block.language, 'ts');

      // Pure-TS fallback parity
      resetCoreProjections();
      assert.equal(hasCoreProjection('coreProjectStreamChunks'), false);

      streamDoc.cases.forEach((c, idx) => {
        const tsOut = splitStreamChunksRaw(c.input.text);
        assert.deepEqual(tsOut, nativeChunkOutputs[idx], `stream_chunks parity: ${c.name}`);
        assert.deepEqual(tsOut, c.expected, `stream_chunks fixture: ${c.name}`);
      });
      repairSamples.forEach((text, idx) => {
        const tsOut = repairStreamingMarkdown(text);
        assert.deepEqual(tsOut, nativeRepairOutputs[idx], `stream_repair parity: ${JSON.stringify(text)}`);
      });
      plainSamples.forEach((s, idx) => {
        const tsOut = plainOpenFenceMarkdown(s.text, s.drawn);
        assert.equal(tsOut, nativePlainOutputs[idx], `plain_open_fence parity: ${JSON.stringify(s.text)}`);
      });
    } finally {
      resetCoreProjections();
    }
  });
});

// ---------------------------------------------------------------------------
// 2. coreProjectAnswer & coreDisplayAnswer: 24/24 fixture parity + interactionResolution
// ---------------------------------------------------------------------------
test('InteractionDecision answer & display projections match Rust host_replay across all 24 answer fixtures', { timeout: 20_000 }, async (context) => {
  await withHost(context, async (host) => {
    const questionDoc = readFixture('answer/questions.json');
    const recommendedDoc = readFixture('answer/recommended.json');
    const allCases = [...questionDoc.cases, ...recommendedDoc.cases];
    assert.equal(allCases.length, 24);

    const answerTable = new Map();
    const displayTable = new Map();

    for (const c of allCases) {
      const stripped = { interaction: c.input.interaction, operation: c.input.operation };
      const rustTransition = await host.projection('answer', c.input);
      answerTable.set(JSON.stringify(stripped), JSON.stringify(rustTransition));
    }
    for (const c of recommendedDoc.cases) {
      const label = c.input.interaction.questions[c.input.operation.page].options[c.input.operation.option_index].label;
      const rustDisplay = await host.projection('display_answer', label);
      assert.deepEqual(rustDisplay, c.expected.display);
      displayTable.set(label, JSON.stringify(rustDisplay));
    }

    let answerCalls = 0;
    let displayCalls = 0;
    registerCoreProjections({
      coreProjectAnswer: (raw) => {
        answerCalls++;
        if (answerTable.has(raw)) return answerTable.get(raw);
        throw new Error('unmapped:' + raw);
      },
      coreDisplayAnswer: (label) => {
        displayCalls++;
        return displayTable.get(label) ?? JSON.stringify({ text: label, recommended: false });
      }
    });

    try {
      const nativeTransitions = allCases.map((c) => projectQuestionAnswer({
        interaction: c.input.interaction,
        operation: c.input.operation
      }));
      const nativeDisplays = recommendedDoc.cases.map((c) => {
        const label = c.input.interaction.questions[c.input.operation.page].options[c.input.operation.option_index].label;
        return displayAnswerOption(label);
      });
      assert.equal(answerCalls, 24);
      assert.equal(displayCalls, 9);

      // Display memoization avoids repeat NAPI calls on identical option labels
      const callsBeforeRepeat = displayCalls;
      assert.equal(recommendedOptionTitle('简洁 (Recommended)'), '简洁');
      assert.equal(displayCalls, callsBeforeRepeat, 'displayAnswerOption should hit bounded memo cache');
      clearInteractionDecisionCaches();
      assert.equal(recommendedOptionTitle('简洁 (Recommended)'), '简洁');
      assert.equal(displayCalls, callsBeforeRepeat + 1, 'clearInteractionDecisionCaches evicts display cache');

      // Pure-TS fallback parity
      resetCoreProjections();
      allCases.forEach((c, idx) => {
        const tsTransition = projectQuestionAnswer({
          interaction: c.input.interaction,
          operation: c.input.operation
        });
        assert.deepEqual(tsTransition, nativeTransitions[idx], `answer parity: ${c.name}`);
      });
      recommendedDoc.cases.forEach((c, idx) => {
        const label = c.input.interaction.questions[c.input.operation.page].options[c.input.operation.option_index].label;
        const tsDisplay = displayAnswerOption(label);
        assert.deepEqual(tsDisplay, nativeDisplays[idx], `display_answer parity: ${c.name}`);
        assert.equal(recommendedOptionTitle(label), c.expected.display.recommended ? c.expected.display.text : undefined);
      });

      // Production interactionResolution routes question resolution through projectQuestionAnswer
      const req = decodeInteractionDecision({
        interaction: {
          id: 'q-30b',
          kind: 'question',
          questions: [{ question: 'Deploy mode?', options: [{ label: 'Safe (Recommended)' }, { label: 'Fast' }] }]
        }
      });
      const resolved = interactionResolution(req, 'answer', { 'Deploy mode?': '  Safe (Recommended)  ' });
      assert.deepEqual(resolved, { answers: { 'Deploy mode?': 'Safe (Recommended)' } });
      assert.throws(() => interactionResolution(req, 'answer', { 'Deploy mode?': '   ' }), /required/);

      // B1 regressions: throwing/malformed coreProjectAnswer falls back cleanly to TS,
      // while Rust's semantic "no transition" sentinel returns undefined.
      const sampleInput = {
        interaction: questionDoc.cases[0].input.interaction,
        operation: questionDoc.cases[0].input.operation
      };
      const expectedFirst = nativeTransitions[0];

      registerCoreProjections({
        coreProjectAnswer: () => { throw new Error('napi_transient_failure'); }
      });
      assert.deepEqual(projectQuestionAnswer(sampleInput), expectedFirst, 'non-semantic NAPI exception must fall back to TS');

      registerCoreProjections({
        coreProjectAnswer: () => JSON.stringify({ allowed: true, page: 0, picks: null, other: [] })
      });
      assert.deepEqual(projectQuestionAnswer(sampleInput), expectedFirst, 'malformed picks/other payload must fall back to TS');

      registerCoreProjections({
        coreProjectAnswer: () => { throw new Error('answer: operation has no transition'); }
      });
      assert.equal(projectQuestionAnswer(sampleInput), undefined, 'semantic no-transition error must return undefined');
    } finally {
      resetCoreProjections();
    }
  });
});

// ---------------------------------------------------------------------------
// 3. coreProjectRecents: 21/21 fixture parity + NAPI Result `{"Ok":...}` envelope + sidebar/setups
// ---------------------------------------------------------------------------
test('Recents projections match Rust host_replay across all 21 fixtures and unwrap NAPI Result envelopes', { timeout: 20_000 }, async (context) => {
  await withHost(context, async (host) => {
    const convDoc = readFixture('recents/recent_conversations.json');
    const setupDoc = readFixture('recents/recent_setups.json');
    const recentsTable = new Map();
    const recentsWrappedTable = new Map();

    for (const [domain, doc] of [['recent_conversations', convDoc], ['recent_setups', setupDoc]]) {
      for (const c of doc.cases) {
        const req = { domain, operation: c.operation, input: c.input };
        const rustOut = await host.projection('recents', req);
        assert.deepEqual(rustOut, c.expected, `host_replay baseline: ${domain}/${c.name}`);
        const key = JSON.stringify(req);
        recentsTable.set(key, JSON.stringify(rustOut));
        // Mirror libpersona_core_ohos.so `Result<Projection, String>` serde envelope `{"Ok": ...}`
        recentsWrappedTable.set(key, JSON.stringify({ Ok: rustOut }));
      }
    }

    // Verify unwrapCoreRecentsPayload handles direct, Ok-wrapped, and Err envelopes cleanly
    assert.deepEqual(unwrapCoreRecentsPayload('{"Ok":{"after":["a"]}}'), { after: ['a'] });
    assert.deepEqual(unwrapCoreRecentsPayload('{"after":["a"]}'), { after: ['a'] });
    assert.equal(unwrapCoreRecentsPayload('{"Err":"unknown recents operation"}'), undefined);

    const runCase = (domain, c) => {
      if (domain === 'recent_conversations' && c.operation === 'open') {
        return { after: recordRecentConversation(c.input.before, c.input.opened) };
      }
      if (domain === 'recent_conversations' && c.operation === 'shown') {
        return { shown: selectShownRecentConversations(c.input.entries, c.input.current, c.input.existing, c.input.limit) };
      }
      if (domain === 'recent_setups' && c.operation === 'record') {
        return { after: recordRecentSetupCore(c.input.before, c.input.setup) };
      }
      if (domain === 'recent_setups' && c.operation === 'cards') {
        return { cards: selectRecentSetupCardsCore(c.input.entries, c.input.machines) };
      }
      return { model: lookupRecentSetupModelCore(c.input.entries, c.input.machine, c.input.launcher) };
    };

    try {
      // 1) Test NAPI `{"Ok": ...}` wrapped envelope (real libpersona_core_ohos.so wire shape!)
      let wrappedHits = 0;
      registerCoreProjections({
        coreProjectRecents: (raw) => { wrappedHits++; return recentsWrappedTable.get(raw); }
      });
      for (const [domain, doc] of [['recent_conversations', convDoc], ['recent_setups', setupDoc]]) {
        for (const c of doc.cases) {
          assert.deepEqual(runCase(domain, c), c.expected, `wrapped NAPI: ${domain}/${c.name}`);
        }
      }
      assert.equal(wrappedHits, 21);

      // 2) Test direct unwrapped host_replay shape + assistantSidebarChats & rememberAgentSetup
      let directHits = 0;
      registerCoreProjections({
        coreProjectRecents: (raw) => {
          directHits++;
          if (recentsTable.has(raw)) return recentsTable.get(raw);
          const req = JSON.parse(raw);
          if (req.domain === 'recent_conversations' && req.operation === 'shown') {
            return JSON.stringify({ Ok: { shown: req.input.entries.slice(0, req.input.limit) } });
          }
          if (req.domain === 'recent_setups' && req.operation === 'record') {
            const s = req.input.setup;
            const after = [s, ...req.input.before.filter((b) =>
              !(b.machine === s.machine && b.cwd === s.cwd && b.launcher === s.launcher && b.model === s.model && b.mode === s.mode && b.effort === s.effort)
            )].slice(0, 20);
            return JSON.stringify({ Ok: { after } });
          }
          return JSON.stringify({ Err: 'unsupported' });
        }
      });
      const convRows = Array.from({ length: 7 }, (_, i) => ResourceRow.from({
        id: 'c' + i,
        session_id: 'c' + i,
        title: 'Chat ' + i,
        updated_at: `2026-06-01T00:0${i}:00Z`
      }, 'conversation'));
      const sidebar = assistantSidebarChats(convRows, 'c6', '', {}, new ScheduledChatOrigins([], []), '', '');
      assert.deepEqual(sidebar.recent.map((r) => r.id), ['c5', 'c4', 'c3', 'c2', 'c1']);
      assert.equal(directHits, 0, 'P5: assistantSidebarChats avoids double-serializing already-filtered rows across NAPI');

      const s1 = Object.assign(new RecentAgentSetup(), { machine: 'm1', cwd: '/a', tree: 't1', launcher: 'claude', model: 'opus', effort: 'high', preset: 'p1' });
      const s2 = Object.assign(new RecentAgentSetup(), { machine: 'm1', cwd: '/b', tree: 't2', launcher: 'codex', model: '', effort: '', preset: 'p2' });
      const updatedSetups = rememberAgentSetup([s2, s1], s1);
      assert.deepEqual(updatedSetups, [s1, s2]);
      assert.strictEqual(updatedSetups[0], s1);
      assert.strictEqual(updatedSetups[1], s2);
      assert.equal(directHits, 1);

      // 3) Pure-TS fallback parity across all 21 fixtures
      resetCoreProjections();
      for (const [domain, doc] of [['recent_conversations', convDoc], ['recent_setups', setupDoc]]) {
        for (const c of doc.cases) {
          assert.deepEqual(runCase(domain, c), c.expected, `TS fallback: ${domain}/${c.name}`);
        }
      }
    } finally {
      resetCoreProjections();
    }
  });
});

// ---------------------------------------------------------------------------
// 4. coreProjectViewedImages, coreProjectTurns & coreProjectTaskIndex parity
// ---------------------------------------------------------------------------
test('ViewedImages, Turns and TaskIndex projections match Rust host_replay and TS fallback cleanly', { timeout: 20_000 }, async (context) => {
  await withHost(context, async (host) => {
    const linesDir = new URL('lines/', fixtureBase);
    const lineCases = readdirSync(linesDir)
      .filter((f) => f.endsWith('.json'))
      .sort()
      .flatMap((f) => JSON.parse(readFileSync(new URL(f, linesDir), 'utf8')).cases);

    const ordinaryImg = lineCases.find((c) => c.name === 'tool_images_belong_to_call');
    const foldedBase = lineCases.find((c) => c.name === 'fold_counts_tools_and_thoughts');
    const foldedInput = structuredClone(foldedBase.input);
    foldedInput.items.find((it) => it.kind === 'fold').fold.images = [
      { item_id: '5#0', tool_use_id: 'a', tool: 'Read', source: 'read', mime: 'image/png', path: '/w/shot.png', size: 100, width: 4, height: 3 },
      { item_id: '8#0', tool_use_id: 'b', tool: 'mcp__persona__computer_state', source: 'screenshot', mime: 'image/png', size: 900, width: 16, height: 10 }
    ];

    const rustOrdinaryImg = await host.projection('viewed_images', ordinaryImg.input);
    const rustFoldedImg = await host.projection('viewed_images', foldedInput);

    const turnCaseNames = ['plain_exchange', 'recap_separates_turns', 'ordinary_user_starts_next_turn', 'fold_counts_tools_and_thoughts', 'empty_session'];
    const turnSamples = turnCaseNames.map((name) => lineCases.find((c) => c.name === name));
    const rustTurnsMap = new Map();
    for (const c of turnSamples) {
      const rustOut = await host.projection('turns', c.input);
      rustTurnsMap.set(JSON.stringify({ items: c.input.items }), JSON.stringify(rustOut));
    }

    const taskCaseNames = ['task_notices_find_calls', 'task_status_outcomes', 'background_running_badge'];
    const taskSamples = taskCaseNames.map((name) => lineCases.find((c) => c.name === name));
    const rustTaskMap = new Map();
    for (const c of taskSamples) {
      const rustOut = await host.projection('task_index', c.input);
      rustTaskMap.set(JSON.stringify({ items: c.input.items }), JSON.stringify(rustOut));
    }

    try {
      registerCoreProjections({
        coreProjectViewedImages: (raw) => {
          const parsed = JSON.parse(raw);
          if (!parsed.items || parsed.items.length === 0) return 'null';
          if (parsed.items.some((i) => i.kind === 'fold' && i.fold?.images)) return JSON.stringify(rustFoldedImg);
          return JSON.stringify(rustOrdinaryImg);
        },
        coreProjectTurns: (raw) => rustTurnsMap.get(raw),
        coreProjectTaskIndex: (raw) => rustTaskMap.get(raw)
      });

      const nativeOrd = projectViewedImagesLine(ordinaryImg.input.items);
      const nativeFold = projectViewedImagesLine(foldedInput.items);
      const nativeEmpty = projectViewedImagesLine([]);
      assert.deepEqual(nativeOrd, rustOrdinaryImg);
      assert.deepEqual(nativeFold, rustFoldedImg);
      assert.equal(nativeEmpty, undefined);

      const nativeTurnOutputs = turnSamples.map((c) => projectCoreTurns(c.input.items));
      const nativeTaskOutputs = taskSamples.map((c) => projectCoreTaskIndex(c.input.items));

      // Verify pure-TS fallback parity
      resetCoreProjections();
      assert.deepEqual(projectViewedImagesLine(ordinaryImg.input.items), nativeOrd);
      assert.deepEqual(projectViewedImagesLine(foldedInput.items), nativeFold);
      assert.equal(projectViewedImagesLine([]), undefined);

      turnSamples.forEach((c, idx) => {
        assert.deepEqual(projectCoreTurns(c.input.items), nativeTurnOutputs[idx], `turns parity: ${c.name}`);
      });
      taskSamples.forEach((c, idx) => {
        assert.deepEqual(projectCoreTaskIndex(c.input.items), nativeTaskOutputs[idx], `task_index parity: ${c.name}`);
      });

      // P1 regression: empty string from coreProjectViewedImages falls back to TS while 'null' returns undefined.
      registerCoreProjections({
        coreProjectViewedImages: () => ''
      });
      assert.deepEqual(projectViewedImagesLine(ordinaryImg.input.items), rustOrdinaryImg, 'empty viewed_images result must fall back to TS');
      registerCoreProjections({
        coreProjectViewedImages: () => 'null'
      });
      assert.equal(projectViewedImagesLine(ordinaryImg.input.items), undefined, 'explicit JSON null must return undefined');

      // P2 regression: malformed coreProjectTaskIndex fields fall back cleanly to TS.
      registerCoreProjections({
        coreProjectTaskIndex: () => JSON.stringify({ started: [], calls: null, descriptions: [], started_at: {}, statuses: {} })
      });
      assert.deepEqual(projectCoreTaskIndex(taskSamples[0].input.items), nativeTaskOutputs[0], 'malformed task_index must fall back to TS');

      // P3 regression: null task/detail fields in TS fallbacks match undefined handling.
      const nullTaskTurn = projectCoreTurns([
        { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Run check' },
        { id: '2#0', seq: 2, role: 'system', kind: 'notice', text: '已中断', task: null }
      ]);
      assert.deepEqual(nullTaskTurn[0].trailing_ids, ['2#0'], 'null task field must still classify interrupt notice into trailing_ids');
      const nullDetailTaskIdx = projectCoreTaskIndex([
        { id: '1#0', seq: 1, role: 'assistant', kind: 'tool_use', tool_use_id: 'call-null-det', tool_name: 'Agent', tool_input: { description: 'bg' } },
        { id: '2#0', seq: 2, role: 'user', kind: 'tool_result', tool_use_id: 'call-null-det', text: 'Async agent launched successfully agentId: t99', task: { kind: 'agent', status: 'running', detail: null } }
      ]);
      assert.deepEqual(nullDetailTaskIdx.started, ['call-null-det'], 'null task.detail must be accepted as background receipt');
    } finally {
      resetCoreProjections();
    }
  });
});

// ---------------------------------------------------------------------------
// 5. CoreAgentListAdapter: per-pass single-serialization, digest cache, mutation safety & dispose()
// ---------------------------------------------------------------------------
test('CoreAgentListAdapter reuses serialized fragments across internal passes, caches by content digest, never returns stale data on in-place mutations, and disposes cleanly', () => {
  const baselineAdapters = activeAgentListAdapterCount();
  let coreCalls = 0;
  let lastCoreRequest = null;
  state.coreSort = (raw) => {
    coreCalls++;
    const req = JSON.parse(raw);
    lastCoreRequest = req;
    const active = req.sessions.filter((s) => s.archived !== true);
    const ids = active.map((s) => s.session_id);
    const working = active.filter((s) => s.state === 'working').length;
    const needs = active.filter((s) => s.state === 'needs_you').length;
    const unread = active.filter((s) => s.unread === true).length;
    const filtered = req.settings.quick === 'needsYou'
      ? active.filter((s) => s.state === 'needs_you').map((s) => s.session_id)
      : req.settings.quick === 'working'
        ? active.filter((s) => s.state === 'working').map((s) => s.session_id)
        : ids;
    return JSON.stringify({
      counts: {
        needsYou: needs,
        working,
        unread,
        agentIntroducedUnread: 0,
        machineCount: req.machines.length,
        interactionCount: (req.interactions || []).length
      },
      filter_counts: { needsYou: needs, working, unread, backgroundWaiting: 0 },
      groups: filtered.length ? [{ id: 'state/working', title: 'Working', rows: filtered, visible_rows: filtered, folded: false }] : [],
      rows: filtered.map((id) => ({ id })),
      quiet_title: filtered.length ? 'Quiet' : null,
      unread_shown: [],
      filtered
    });
  };

  const rows = Array.from({ length: 100 }, (_, i) => {
    const raw = {
      session_id: 's' + i,
      machine_id: 'm1',
      state: i % 5 === 0 ? 'needs_you' : 'working',
      archived: false,
      unread: false,
      view: { phase: 'working', rank: 20 },
      pane_id: i % 2 === 0 ? 'herdr:p' + i : 'botmux:p' + i,
      title: 'Session ' + i,
      updated_at: '2026-06-01T00:00:00Z'
    };
    return { id: 's' + i, raw, source: ResourceRow.from(raw, 'session') };
  });
  const machines = [{ id: 'm1', name: 'Studio' }];
  const interactions = [];
  const makeInput = (quick, grouping = 'state') => ({
    includeSourceFilters: true,
    rows,
    history: false,
    grouping,
    quick,
    machineFilter: '',
    query: '',
    reading: false,
    kept: [],
    machines,
    interactions,
    coreSettings: { include_filter_counts: true },
    preferencesFor: () => ({ pinsSpaces: [], pinsSessions: [], mutesSpaces: [], mutesSessions: [], mutesAllowed: [] }),
    machineIdentity: () => 'm1',
    machineName: () => 'Studio'
  });

  const adapter = new CoreAgentListAdapter();
  assert.equal(activeAgentListAdapterCount(), baselineAdapters + 1);

  try {
    // 1) Initial project('terminal') performs 2 core passes (base + terminal) while serializing each row ONCE (100 total, not 150)
    const pTerm1 = adapter.project(makeInput('terminal'));
    assert.equal(pTerm1.filtered.length, 50);
    assert.equal(coreCalls, 2);
    assert.equal(adapter.cacheStats().rowSerializations, 100, 'multi-pass project() must serialize each row only once');
    assert.equal(adapter.cacheStats().internalPassReuses, 1);

    // 2) Repeat identical call hits compact content-digest LRU cache with mutation isolation and zero new core calls
    pTerm1.groups.push({ id: 'mutated', title: '', rows: [], visible_rows: [], folded: false });
    const pTerm2 = adapter.project(makeInput('terminal'));
    assert.equal(coreCalls, 2, 'digest LRU hit must not cross NAPI');
    assert.equal(pTerm2.groups.length, 1, 'cached projection must isolate caller mutations');

    // 3) Secondary filter switch ('feishu') hits cached base pass -> only 1 new core call
    const pFeishu = adapter.project(makeInput('feishu'));
    assert.equal(pFeishu.filtered.length, 50);
    assert.equal(coreCalls, 3);

    // 4) B3 NEGATIVE REGRESSION: same-tick in-place mutations to row.raw (archived, unread, view),
    // machines, and interactions MUST immediately produce fresh results (never stale cached payloads)!
    rows[0].raw.archived = true;
    const pArchived = adapter.project(makeInput('all'));
    assert.equal(pArchived.filtered.length, 99, 'in-place row.raw.archived mutation must invalidate immediately');

    rows[1].raw.unread = true;
    const pUnread = adapter.project(makeInput('all'));
    assert.equal(pUnread.counts.unread, 1, 'in-place row.raw.unread mutation must invalidate immediately');

    rows[2].raw.view = { phase: 'needs_you', rank: 1 };
    const beforeViewCalls = coreCalls;
    adapter.project(makeInput('all'));
    assert.equal(coreCalls, beforeViewCalls + 1, 'in-place row.raw.view mutation must miss LRU cache');
    assert.deepEqual(lastCoreRequest.sessions[2].view, { phase: 'needs_you', rank: 1 });

    machines.push({ id: 'm2', name: 'Laptop' });
    const pMachines = adapter.project(makeInput('all'));
    assert.equal(pMachines.counts.machineCount, 2, 'in-place machines array mutation must reflect immediately');

    interactions.push({ id: 'ix-1', machine_id: 'm1', session_id: 's1', kind: 'permission' });
    const pInteractions = adapter.project(makeInput('all'));
    assert.equal(pInteractions.counts.interactionCount, 1, 'in-place interactions array mutation must reflect immediately');

    // Digest differentiates single-character changes cleanly
    assert.notEqual(sortPayloadDigest('{"sessions":[{"id":"a"}]}'), sortPayloadDigest('{"sessions":[{"id":"b"}]}'));

    // 5) clearAgentListSortCaches() invalidates LRU cache
    const callsBeforeClear = coreCalls;
    clearAgentListSortCaches();
    assert.equal(adapter.cacheStats().size, 0);
    adapter.project(makeInput('all'));
    assert.equal(coreCalls, callsBeforeClear + 1);
  } finally {
    adapter.dispose();
  }
  assert.equal(activeAgentListAdapterCount(), baselineAdapters, 'dispose() must leave zero retained adapters');
});

// ---------------------------------------------------------------------------
// 6. NativeMemoryOptimizer API 26 guards & lifecycle
// ---------------------------------------------------------------------------
test('NativeMemoryOptimizer enforces API 26 capability/file-suffix guards, pressure tiers, and clean dispose', async () => {
  assert.equal(isValidEvictableFileName('libpersona_core_ohos.so'), true);
  assert.equal(isValidEvictableFileName('entry.hap'), true);
  assert.equal(isValidEvictableFileName('shared.hsp'), true);
  assert.equal(isValidEvictableFileName('../evil.so'), false);
  assert.equal(isValidEvictableFileName('notes.txt'), false);
  assert.deepEqual(
    filterValidEvictableFiles(['liba.so', 'bad.txt', 'liba.so', 'dir/b.so', 'app.hap']),
    ['liba.so', 'app.hap']
  );

  const calls = { trimmed: [], files: [], modules: [] };
  const optimizer = new NativeMemoryOptimizer({
    canUseCapability: () => true,
    evictFilePages: async (files) => { calls.files.push(files); },
    evictModuleFilePages: async (modules) => { calls.modules.push(modules); }
  });
  const unsub = optimizer.addTrimListener((level) => calls.trimmed.push(level));
  assert.equal(optimizer.listenerCount, 1);

  // Moderate (0): trim listeners only, no .so or module eviction
  const r0 = optimizer.handleMemoryLevel(0);
  assert.equal(r0.trimListenersInvoked, 1);
  assert.deepEqual(r0.evictedFiles, []);
  assert.deepEqual(r0.evictedModules, []);

  // Low (1): trim listeners + evictFilePages
  const r1 = optimizer.handleMemoryLevel(1);
  assert.deepEqual(r1.evictedFiles, ['libpersona_core_ohos.so', 'libpersona_ssh.so', 'libpersona_ssh_core.so']);
  assert.deepEqual(r1.evictedModules, []);

  // Critical (2): trim listeners + evictFilePages + evictModuleFilePages
  const r2 = optimizer.handleMemoryLevel(2);
  assert.deepEqual(r2.evictedFiles, ['libpersona_core_ohos.so', 'libpersona_ssh.so', 'libpersona_ssh_core.so']);
  assert.deepEqual(r2.evictedModules, ['entry']);
  assert.deepEqual(calls.trimmed, [0, 1, 2]);
  assert.equal(calls.files.length, 2);
  assert.equal(calls.modules.length, 1);

  // Unsubscribe + dispose leaves zero listeners
  unsub();
  assert.equal(optimizer.listenerCount, 0);
  optimizer.dispose();
  const rAfter = optimizer.handleMemoryLevel(2);
  assert.equal(rAfter.trimListenersInvoked, 0);
  assert.deepEqual(rAfter.evictedFiles, []);

  // Unsupported capability skips eviction safely without throwing
  const unsupported = new NativeMemoryOptimizer({
    canUseCapability: () => false,
    evictFilePages: async () => { throw new Error('must_not_be_called'); },
    evictModuleFilePages: async () => { throw new Error('must_not_be_called'); }
  });
  let unsupportedTrims = 0;
  unsupported.addTrimListener(() => { unsupportedTrims++; });
  const rUnsup = unsupported.handleMemoryLevel(2);
  assert.equal(rUnsup.capabilitySupported, false);
  assert.equal(unsupportedTrims, 1);
  assert.deepEqual(rUnsup.evictedFiles, []);
  assert.deepEqual(rUnsup.evictedModules, []);
  unsupported.dispose();

  // Failing SDK rejections are swallowed cleanly
  const failing = new NativeMemoryOptimizer({
    canUseCapability: () => true,
    evictFilePages: async () => { throw new Error('16000163'); },
    evictModuleFilePages: async () => { throw new Error('16000164'); }
  });
  assert.doesNotThrow(() => failing.handleMemoryLevel(2));
  await new Promise((resolve) => setTimeout(resolve, 10));
  failing.dispose();
});

// ---------------------------------------------------------------------------
// 7. 500-message rich Markdown reducer + stream chunking + ResourceRow throughput
// ---------------------------------------------------------------------------
test('500-message rich Markdown transcript reducer, stream chunking, and ResourceRow cache meet strict throughput budgets', () => {
  const items = Array.from({ length: 500 }, (_, i) => ({
    id: `${i + 1}#0`,
    seq: i + 1,
    role: i % 2 === 0 ? 'user' : 'assistant',
    kind: 'text',
    text: i % 2 === 0
      ? `Prompt #${i}`
      : `## Heading ${i}\n\nParagraph with **bold** and \`code_${i}\`.\n\n\`\`\`ts\nexport const v${i} = ${i};\n\`\`\`\n\nTail ${i}`
  }));

  const reducer = new TranscriptReducer();
  const t0 = performance.now();
  reducer.apply({ items, history: 'bench-500', toSeq: 500, backlog: true, hasMore: false });
  const cachedA = reducer.items;
  const cachedB = reducer.items;
  const reduceMs = performance.now() - t0;

  assert.equal(cachedA.length, 500);
  assert.strictEqual(cachedA, cachedB);
  assert.ok(reduceMs < 500, `500-message reducer took ${reduceMs.toFixed(1)}ms`);

  const t1 = performance.now();
  const mdCache = new IncrementalMarkdownCache();
  let chunkCount = 0;
  for (let i = 0; i < cachedA.length; i++) {
    const split = splitStreamChunks(cachedA[i].text || '');
    chunkCount += split.done.length + (split.tail ? 1 : 0);
  }
  const finalBlocks = mdCache.update(cachedA[499].text || '', true);
  const chunkMs = performance.now() - t1;
  assert.ok(chunkCount >= 1000);
  assert.ok(finalBlocks.length >= 4);
  assert.ok(chunkMs < 500, `500-message chunking took ${chunkMs.toFixed(1)}ms`);

  const rows = Array.from({ length: 500 }, (_, i) => ResourceRow.from({
    id: 'r' + i,
    state: i % 2 === 0 ? 'working' : 'idle',
    updated_at: '2026-06-01T00:00:00Z'
  }, 'session'));
  const t2 = performance.now();
  let working = 0;
  for (let pass = 0; pass < 20; pass++) {
    for (let i = 0; i < rows.length; i++) {
      if (rows[i].readData()['state'] === 'working') working++;
    }
  }
  const rowReadMs = performance.now() - t2;
  assert.equal(working, 5000);
  assert.ok(rowReadMs < 200, `10,000 ResourceRow.readData() calls took ${rowReadMs.toFixed(1)}ms`);
});

// ---------------------------------------------------------------------------
// 8. Source & wiring guards for EntryAbility, Conversation, AgentListPage, ohosTest
// ---------------------------------------------------------------------------
test('Production wiring and ohosTest benchmark registration maintain all architectural and API 26 invariants', () => {
  const readEts = (rel) => readFileSync(new URL('../entry/src/' + rel, import.meta.url), 'utf8');

  const entrySrc = readEts('main/ets/entryability/EntryAbility.ets');
  assert.ok(entrySrc.includes('registerNativeCoreProjections()'));
  assert.ok(entrySrc.includes('clearNativeCoreCaches()'));
  assert.ok(entrySrc.includes('nativeMemoryOptimizer.handleMemoryLevel('));
  assert.ok(entrySrc.includes('appMemoryOptimizer.evictFilePages('));
  assert.ok(entrySrc.includes('appMemoryOptimizer.evictModuleFilePages('));
  // P4: onMemoryLevel delegates cache trimming to client.trimMemory(level) without duplicate calls
  const memLevelIdx = entrySrc.indexOf('onMemoryLevel(');
  const memLevelBody = entrySrc.slice(memLevelIdx, entrySrc.indexOf('\n  }', memLevelIdx) + 4);
  assert.equal(memLevelBody.includes('clearAgentListSortCaches()'), false, 'onMemoryLevel must not duplicate trim-hook cache clears');
  assert.equal(memLevelBody.includes('clearNativeCoreCaches()'), false, 'onMemoryLevel must not duplicate trim-hook cache clears');

  // B4: memory_optimizer.json rawfile config present with valid .so entries
  const memOptJson = JSON.parse(readFileSync(new URL('../entry/src/main/resources/rawfile/memory_optimizer.json', import.meta.url), 'utf8'));
  assert.ok(Array.isArray(memOptJson.evictFilePages) && memOptJson.evictFilePages.length >= 3);
  for (const name of memOptJson.evictFilePages) {
    assert.equal(isValidEvictableFileName(name), true, `invalid memory_optimizer.json entry: ${name}`);
  }

  // P7: NativeMemoryOptimizer checks typeof appMemoryOptimizer?.evictFilePages / evictModuleFilePages
  const memOptSrc = readEts('main/ets/platform/NativeMemoryOptimizer.ets');
  assert.ok(memOptSrc.includes("typeof appMemoryOptimizer?.evictFilePages === 'function'"));
  assert.ok(memOptSrc.includes("typeof appMemoryOptimizer?.evictModuleFilePages === 'function'"));

  const transcriptSrc = readEts('main/ets/components/ConversationTranscriptList.ets');
  for (const tpl of ["'message'", "'message_user'", "'message_work'", "'message_event'", "'message_engine_switch'"]) {
    assert.ok(transcriptSrc.includes(`.template(${tpl}`), `ConversationTranscriptList.ets missing homogeneous template ${tpl}`);
  }
  assert.ok(transcriptSrc.includes('RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION'));

  // B2: Outer Repeat<AgentTaskSection> stays non-virtual with Wave 29B taskSectionKey + hasSessionRow;
  // inner AgentTaskGroupRows filters visibleTaskLines via hasSessionRow and virtualizes ListItems 1:1.
  const agentListSrc = readEts('main/ets/components/AgentListPage.ets');
  assert.ok(agentListSrc.includes('this.taskSectionKey(section)'), 'Wave 29B taskSectionKey must be preserved');
  assert.ok(agentListSrc.includes('hasSessionRow:(key:string):boolean=>this.taskRowsByKey.has(key)'), 'AgentListPage must pass hasSessionRow');
  assert.equal(agentListSrc.includes('totalCount: this.taskSections.length'), false, 'outer Repeat<AgentTaskSection> must not use virtualScroll');
  assert.ok(agentListSrc.includes('RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION'));

  const taskGroupSrc = readEts('main/ets/components/AgentTaskGroupRows.ets');
  assert.ok(taskGroupSrc.includes('visibleTaskLines'));
  assert.ok(taskGroupSrc.includes('hasSessionRow'));
  assert.ok(taskGroupSrc.includes('totalCount: this.visibleTaskLines.length'));
  assert.ok(taskGroupSrc.includes('RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION'));

  const perfTestSrc = readEts('ohosTest/ets/test/PerformanceAndLeaks.test.ets');
  assert.ok(perfTestSrc.includes('jsLeakWatcher'));
  assert.ok(perfTestSrc.includes('hidebug'));
  assert.ok(perfTestSrc.includes('libpersona_core_ohos.so'));
  assert.ok(perfTestSrc.includes('sort_500_warm_hit'));
  assert.ok(perfTestSrc.includes('sort_500_secondary_filter'));
  assert.ok(perfTestSrc.includes('console.info('));

  const listTestSrc = readEts('ohosTest/ets/test/List.test.ets');
  assert.ok(listTestSrc.includes('performanceAndLeaksTests'));

  const testAbilitySrc = readEts('ohosTest/ets/testability/TestAbility.ets');
  assert.ok(testAbilitySrc.includes("fixtureArgument('perfBench')"));
  assert.ok(testAbilitySrc.includes('performanceAndLeaksTests()'));

  // P6: CoreProjections has no unused invokeCore* wrappers or duplicate displayAnswerCache
  const projSrc = readEts('main/ets/core/CoreProjections.ts');
  assert.equal(projSrc.includes('invokeCore'), false, 'unused invokeCore* wrappers must be pruned');
  assert.equal(projSrc.includes('displayAnswerCache'), false, 'duplicate displayAnswerCache must be pruned');

  // CoreProjections clean reset sanity
  clearCoreProjectionCaches();
  assert.deepEqual(getCoreProjections(), {});
});
