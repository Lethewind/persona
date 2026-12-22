import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  buildReadAloudBody,
  detectSpeechLocale,
  sanitizeMarkdownForSpeech,
  splitSpeechChunks
} from '../entry/src/main/ets/core/ReplySpeechText.ts';
import {
  isQuickShortcutId,
  parseShortcutWant,
  resolveShortcutRoute,
  shouldShowPendingApprovalsShortcut
} from '../entry/src/main/ets/core/NativeShortcuts.ts';
import {
  HAND_PREFERENCE_MODES,
  handAlignedEdge,
  normalizeHandPreferenceMode,
  resolveEffectiveHandSide,
  resolveOperatingHandStatus
} from '../entry/src/main/ets/core/HandPreference.ts';
import {
  buildConversationSharePayload,
  buildShareTextPayload,
  containsSensitiveShareData
} from '../entry/src/main/ets/core/HarmonySharePayload.ts';

test('ReplySpeechText strips code fences, URLs, tables, and Markdown syntax into natural chunks across zh/en/ja', () => {
  const markdown = [
    '### 发布检查总结',
    '',
    '请先查看 [发布单](https://example.com/release/42) 并确认 **核心测试** 通过。',
    '',
    '```ts',
    'const secret = "should_not_be_spoken";',
    'console.log(secret);',
    '```',
    '',
    '| 区域 | 状态 |',
    '| --- | --- |',
    '| 主机测试 | 通过 |',
    '| 代码审查 | 待确认 |',
    '',
    '- 阅读 https://internal.example.com/very/long/url/that/should/be/omitted 后确认。',
    '> 注意：不要跳过签名校验。'
  ].join('\n');

  const clean = sanitizeMarkdownForSpeech(markdown);
  assert.equal(clean.includes('should_not_be_spoken'), false);
  assert.equal(clean.includes('https://'), false);
  assert.equal(clean.includes('---'), false);
  assert.equal(clean.includes('**'), false);
  assert.ok(clean.includes('发布检查总结'));
  assert.ok(clean.includes('发布单'));
  assert.ok(clean.includes('主机测试, 通过'));
  assert.ok(clean.includes('注意：不要跳过签名校验。'));

  assert.equal(detectSpeechLocale('Please review the release notes.'), 'en-US');
  assert.equal(detectSpeechLocale('请确认发布清单是否完成。'), 'zh-CN');
  assert.equal(detectSpeechLocale('リリースノートを確認してください。'), 'ja-JP');

  const longProse = Array.from({ length: 12 }, (_, i) => `Sentence number ${i + 1} verifies chunk boundary splitting.`).join(' ');
  const chunks = splitSpeechChunks(longProse, 120);
  assert.ok(chunks.length >= 3);
  for (const chunk of chunks) {
    assert.ok(chunk.text.length > 0 && chunk.text.length <= 120);
    assert.equal(chunk.locale, 'en-US');
  }

  const bounded = buildReadAloudBody('a'.repeat(500), 100);
  assert.equal(bounded.length, 100);
});

test('NativeShortcuts parses Want parameters and routes all 4 quick shortcuts cleanly', () => {
  assert.equal(parseShortcutWant(undefined), undefined);
  assert.equal(parseShortcutWant({ personaShortcut: 'unknown_id' }), undefined);
  assert.equal(parseShortcutWant({ personaShortcut: 'ask_persona\n' }), undefined);
  assert.equal(isQuickShortcutId('pending_approvals'), true);
  assert.equal(isQuickShortcutId('bad'), false);

  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'ask_persona' })), {
    shortcutId: 'ask_persona',
    dest: 'assistant',
    autoStart: false
  });
  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'pending_approvals' })), {
    shortcutId: 'pending_approvals',
    dest: 'agents',
    autoStart: false
  });
  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'quick_search' })), {
    shortcutId: 'quick_search',
    dest: 'search',
    autoStart: false
  });
  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'voice_recording' })), {
    shortcutId: 'voice_recording',
    dest: 'recording',
    autoStart: false
  });

  assert.equal(shouldShowPendingApprovalsShortcut(2, true, false), true);
  assert.equal(shouldShowPendingApprovalsShortcut(0, true, false), false);
  assert.equal(shouldShowPendingApprovalsShortcut(2, false, false), false);
  assert.equal(shouldShowPendingApprovalsShortcut(2, true, true), false);
});

test('shortcuts_config.json matches OpenHarmony modulecheck shortcuts.json schema and all 4 string resources exist', () => {
  const config = JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/base/profile/shortcuts_config.json', import.meta.url),
    'utf8'
  ));
  const elemDir = new URL('../entry/src/main/resources/base/element/', import.meta.url);
  const stringNames = new Set();
  for (const file of readdirSync(elemDir)) {
    if (!file.endsWith('.json')) continue;
    const parsed = JSON.parse(readFileSync(new URL(file, elemDir), 'utf8'));
    if (!Array.isArray(parsed.string)) continue;
    for (const s of parsed.string) stringNames.add(s.name);
  }
  const asciiPattern = /^[\x00-\x7F]*$/;

  assert.ok(Array.isArray(config.shortcuts));
  const ids = config.shortcuts.map((s) => s.shortcutId);
  for (const requiredId of ['ask_persona', 'pending_approvals', 'quick_search', 'voice_recording']) {
    assert.equal(ids.includes(requiredId), true, `missing Wave 17 shortcut ${requiredId}`);
  }

  for (const item of config.shortcuts) {
    assert.ok(typeof item.shortcutId === 'string' && item.shortcutId.length <= 63);
    assert.equal(typeof item.label, 'string');
    assert.equal(typeof item.icon, 'string');
    assert.equal(stringNames.has(item.label.replace('$string:', '')), true, `missing string for ${item.label}`);
    assert.equal(typeof item.visible, 'boolean');
    assert.ok(Array.isArray(item.wants) && item.wants.length === 1);
    const want = item.wants[0];
    for (const [k, v] of Object.entries(want.parameters)) {
      assert.equal(asciiPattern.test(k), true);
      assert.equal(typeof v, 'string');
      assert.equal(asciiPattern.test(v), true);
    }
  }

  const schemaPath = '/Applications/DevEco-Studio.app/Contents/sdk/default/openharmony/toolchains/modulecheck/shortcuts.json';
  if (existsSync(schemaPath)) {
    const schema = JSON.parse(readFileSync(schemaPath, 'utf8'));
    const allowedShortcutProps = new Set(schema.properties.shortcuts.items.propertyNames.enum);
    const allowedWantProps = new Set(schema.properties.shortcuts.items.properties.wants.items.propertyNames.enum);
    const labelPattern = new RegExp(schema.properties.shortcuts.items.properties.label.pattern);
    const iconPattern = new RegExp(schema.properties.shortcuts.items.properties.icon.pattern);

    for (const item of config.shortcuts) {
      for (const key of Object.keys(item)) {
        assert.equal(allowedShortcutProps.has(key), true, `unexpected shortcut property: ${key}`);
      }
      assert.match(item.label, labelPattern);
      assert.match(item.icon, iconPattern);
      const want = item.wants[0];
      for (const key of Object.keys(want)) {
        assert.equal(allowedWantProps.has(key), true, `unexpected want property: ${key}`);
      }
    }
  }

  const moduleJson = JSON.parse(readFileSync(
    new URL('../entry/src/main/module.json5', import.meta.url),
    'utf8'
  ));
  const entry = moduleJson.module.abilities.find((a) => a.name === 'EntryAbility');
  assert.ok(entry.metadata.some((m) => m.name === 'ohos.ability.shortcuts' && m.resource === '$profile:shortcuts_config'));
  const perms = new Set(moduleJson.module.requestPermissions.map((p) => p.name));
  assert.equal(perms.has('ohos.permission.KEEP_BACKGROUND_RUNNING'), true);
  assert.equal(perms.has('ohos.permission.DETECT_GESTURE'), true);
});

test('HandPreference normalizes modes, maps OperatingHandStatus, and resolves edge alignments', () => {
  assert.deepEqual(HAND_PREFERENCE_MODES, ['auto', 'left', 'right']);
  assert.equal(normalizeHandPreferenceMode('left'), 'left');
  assert.equal(normalizeHandPreferenceMode('right'), 'right');
  assert.equal(normalizeHandPreferenceMode('unexpected'), 'auto');

  assert.equal(resolveOperatingHandStatus(1), 'left');
  assert.equal(resolveOperatingHandStatus(2), 'right');
  assert.equal(resolveOperatingHandStatus(0), 'unknown');

  assert.equal(resolveEffectiveHandSide('auto', 'left'), 'left');
  assert.equal(resolveEffectiveHandSide('auto', 'right'), 'right');
  assert.equal(resolveEffectiveHandSide('auto', 'unknown'), 'right');
  assert.equal(resolveEffectiveHandSide('left', 'right'), 'left');
  assert.equal(resolveEffectiveHandSide('right', 'left'), 'right');

  assert.equal(handAlignedEdge('left'), 'start');
  assert.equal(handAlignedEdge('right'), 'end');
});

test('HarmonySharePayload blocks demo conversations, sensitive tokens/credentials, and empty payloads', () => {
  assert.equal(containsSensitiveShareData('Bearer abcdefgh123456'), true);
  assert.equal(containsSensitiveShareData('sk-1234567890abcdef'), true);
  assert.equal(containsSensitiveShareData('https://user:pass@hub.internal/api'), true);
  assert.equal(containsSensitiveShareData('Release summary looks good.'), false);

  assert.equal(buildShareTextPayload('Title', 'Bearer secret_token_12345'), undefined);
  assert.deepEqual(buildShareTextPayload('Release Ops', 'Build passed 42/42', 'https://example.com/ops'), {
    title: 'Release Ops',
    text: 'Build passed 42/42',
    url: 'https://example.com/ops'
  });

  assert.equal(buildConversationSharePayload(true, 'Demo', [{ role: 'assistant', text: 'Hello' }]), undefined);
  assert.equal(buildConversationSharePayload(false, 'Chat', [{ role: 'assistant', text: 'token=super_secret_val' }]), undefined);
  assert.deepEqual(buildConversationSharePayload(false, 'Chat', [{ role: 'assistant', text: 'All tests green.' }]), {
    title: 'Chat',
    text: 'All tests green.',
    url: ''
  });
});

test('Wave 17 NativeUiSmoke selectors all exist literally in ets sources and TestAbility sets 160000 timeout', () => {
  const smoke = readFileSync(new URL('../entry/src/ohosTest/ets/test/NativeUiSmoke.test.ets', import.meta.url), 'utf8');
  const testAbility = readFileSync(new URL('../entry/src/ohosTest/ets/testability/TestAbility.ets', import.meta.url), 'utf8');
  assert.match(testAbility, /fixtureArgument\('uiSmoke'\)\s*===\s*'1'.*'160000'/);

  for (const id of [
    'export.mode.card',
    'chat.export.card.canvas',
    'export.card.theme.dark',
    'export.close',
    'spaces.item.release-ops',
    'spaces.md.edit',
    'spaces.sheet.close',
    'directions.sheet',
    'directions.row.demo-dir-release',
    'directions.filed.demo-agent-review',
    'directions.sheet.close',
    'storage.map.sheet',
    'storage.map.volume',
    'storage.map.close'
  ]) {
    assert.ok(smoke.includes(id), `NativeUiSmoke exercises ${id}`);
  }
});

test('NativeHarmonyShare preserves providers across suspend() -> resume() and clears only on unregisterAll()', async () => {
  const shareEvents = [];
  globalThis.__wave17HarmonyShareMock = {
    on(event, cap, cb) { shareEvents.push({ op: 'on', event, windowId: cap.windowId, cb }); },
    off(event, cap, cb) { shareEvents.push({ op: 'off', event, windowId: cap.windowId, cb }); },
    SharableErrorCode: { NO_CONTENT_ERROR: 1 }
  };
  const prevCanIUse = globalThis.canIUse;
  globalThis.canIUse = (cap) => cap === 'SystemCapability.Collaboration.HarmonyShare' ||
    cap === 'SystemCapability.Collaboration.SystemShare';

  registerHooks({
    resolve(specifier, context, next) {
      if (context.parentURL?.endsWith('/NativeHarmonyShare.ets')) {
        if (specifier === './ShareFileAccess') return { url: 'share-file-stub:local', shortCircuit: true };
        if (specifier === '../core/HarmonySharePayload') {
          return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        }
        return { url: 'harmony-share-test:' + specifier, shortCircuit: true };
      }
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url === 'share-file-stub:local') return { format: 'module', shortCircuit: true, source: 'export const validHandoffFiles = () => false;' };
      if (url === 'harmony-share-test:@kit.ShareKit') {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const harmonyShare = globalThis.__wave17HarmonyShareMock;
            export const systemShare = { SharedData: class SharedData { constructor(r) { this.record = r; } } };
          `
        };
      }
      if (url.startsWith('harmony-share-test:')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export const uniformTypeDescriptor = { UniformDataType: { PLAIN_TEXT: "general.plain-text" } }; export const UIContext = {}; export const window = {};'
        };
      }
      if (url.endsWith('/NativeHarmonyShare.ets')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'))
        };
      }
      return next(url, context);
    }
  });

  try {
    const { nativeHarmonyShare, buildTextSharedData } = await import('../entry/src/main/ets/platform/NativeHarmonyShare.ets');
    const providerCalls = [];
    nativeHarmonyShare.register('chat-1', 42, async () => {
      providerCalls.push('chat-1');
      return { data: buildTextSharedData('Summary', 'Hello world') };
    });
    assert.equal(nativeHarmonyShare.providerCount(), 1);
    assert.equal(nativeHarmonyShare.listenerCount(), 1);
    assert.deepEqual(
      shareEvents.map((e) => `${e.op}:${e.event}:${e.windowId}`),
      ['on:knockShare:42', 'on:gesturesShare:42']
    );

    // Backgrounding suspends OS listeners while keeping provider registrations intact
    nativeHarmonyShare.suspend();
    assert.equal(nativeHarmonyShare.providerCount(), 1);
    assert.equal(nativeHarmonyShare.listenerCount(), 0);
    assert.deepEqual(
      shareEvents.slice(-2).map((e) => `${e.op}:${e.event}:${e.windowId}`),
      ['off:knockShare:42', 'off:gesturesShare:42']
    );

    // Foregrounding re-attaches listeners and invokes the preserved provider
    nativeHarmonyShare.resume();
    assert.equal(nativeHarmonyShare.providerCount(), 1);
    assert.equal(nativeHarmonyShare.listenerCount(), 1);
    const resumedListener = shareEvents[shareEvents.length - 1].cb;
    const sharedPayloads = [];
    await resumedListener({
      async share(data) { sharedPayloads.push(data); },
      async clarifyNonShare() {},
      async reject() {}
    });
    assert.deepEqual(providerCalls, ['chat-1']);
    assert.equal(sharedPayloads.length, 1);

    // Destroy unregisters all providers and detaches OS listeners
    nativeHarmonyShare.unregisterAll();
    assert.equal(nativeHarmonyShare.providerCount(), 0);
    assert.equal(nativeHarmonyShare.listenerCount(), 0);
  } finally {
    delete globalThis.__wave17HarmonyShareMock;
    if (prevCanIUse === undefined) delete globalThis.canIUse;
    else globalThis.canIUse = prevCanIUse;
  }
});

test('MarkdownText only exposes custom selection-menu actions when their handlers are supplied', () => {
  const source = readFileSync(new URL('../entry/src/main/ets/components/MarkdownText.ets', import.meta.url), 'utf8');
  assert.match(source, /@Event onQuoteSelection: \(text: string\) => void = NOOP_SELECTION_ACTION;/);
  assert.match(source, /@Event onCreateTodoSelection: \(text: string\) => void = NOOP_SELECTION_ACTION;/);
  assert.match(source, /@Event onReadAloudSelection: \(text: string\) => void = NOOP_SELECTION_ACTION;/);
  assert.match(source, /\.editMenuOptions\(this\.hasCustomSelectionActions\(\) \? this\.selectionMenuOptions\(\) : undefined\)/);

  function extractMethod(name) {
    const match = new RegExp(`  private ${name}\\(`).exec(source);
    assert.ok(match, `missing method ${name} in MarkdownText.ets`);
    const start = match.index;
    const body = source.indexOf('{', start);
    let depth = 1;
    let quote = '';
    let escape = false;
    let i = body + 1;
    for (; i < source.length && depth > 0; i++) {
      const c = source[i];
      if (quote) {
        if (escape) escape = false;
        else if (c === '\\') escape = true;
        else if (c === quote) quote = '';
      } else if (c === '"' || c === "'" || c === '`') {
        quote = c;
      } else if (c === '{') {
        depth++;
      } else if (c === '}') {
        depth--;
      }
    }
    return source.slice(start, i);
  }

  const noopDecl = source.match(/^const NOOP_SELECTION_ACTION[\s\S]*?;\s*$/m);
  assert.ok(noopDecl, 'missing NOOP_SELECTION_ACTION sentinel in MarkdownText.ets');
  const methods = [
    'hasQuoteSelection',
    'hasCreateTodoSelection',
    'hasReadAloudSelection',
    'hasCustomSelectionActions',
    'usesSelectionContainer',
    'clearSelectionSafely',
    'selectionMenuOptions'
  ];
  const prelude = [
    'const tr = (k) => k;',
    'const TextMenuItemId = { of(id) { return { id, equals(other) { return other && other.id === id; } }; } };'
  ].join('\n');
  const compiled = stripTypeScriptTypes(
    `${noopDecl[0]}\nclass Harness {\n${methods.map(extractMethod).join('\n')}\n}`
  );
  const { Harness, NOOP_SELECTION_ACTION } = new Function(
    `${prelude}\n${compiled}\nreturn { Harness, NOOP_SELECTION_ACTION };`
  )();

  function makeHarness(overrides = {}) {
    const cleared = [];
    const selectionStates = [];
    const h = new Harness();
    Object.assign(h, {
      nativeTextSelection: true,
      chatReply: true,
      forceTheme: 'auto',
      onSelectionChange: (selected) => selectionStates.push(selected),
      onQuoteSelection: NOOP_SELECTION_ACTION,
      onCreateTodoSelection: NOOP_SELECTION_ACTION,
      onReadAloudSelection: NOOP_SELECTION_ACTION,
      selectionController: { clearTextSelection: () => cleared.push(true) },
      ...overrides
    });
    return { h, cleared, selectionStates };
  }

  const baseItems = [{ content: 'Copy', id: { id: 'system.copy', equals(other) { return other?.id === 'system.copy'; } } }];

  // Non-Conversation chatReply surfaces (KnowledgeWorkspacePage, StarredMessagesSheet, ConversationRecap, InteractionDecisionForm)
  {
    const { h, cleared } = makeHarness();
    assert.equal(h.usesSelectionContainer(), true);
    assert.equal(h.hasCustomSelectionActions(), false);
    const opts = h.selectionMenuOptions();
    const created = opts.onCreateMenu(baseItems);
    assert.deepEqual(created.map((m) => m.id.id), ['system.copy']);
    for (const id of ['persona.quote', 'persona.todo', 'persona.read_aloud']) {
      assert.equal(opts.onMenuItemClick({ content: id, id: { id, equals(o) { return o?.id === id; } } }, 'sample'), false);
    }
    assert.equal(cleared.length, 0);
  }

  // Subset wired (e.g. only onCreateTodoSelection)
  {
    const todos = [];
    const { h, cleared } = makeHarness({ onCreateTodoSelection: (text) => todos.push(text) });
    assert.equal(h.hasCustomSelectionActions(), true);
    const opts = h.selectionMenuOptions();
    const created = opts.onCreateMenu(baseItems);
    assert.deepEqual(created.map((m) => m.id.id), ['system.copy', 'persona.todo']);
    assert.equal(opts.onMenuItemClick({ content: 'Quote', id: { id: 'persona.quote', equals(o) { return o?.id === 'persona.quote'; } } }, 'hello'), false);
    assert.equal(opts.onMenuItemClick({ content: 'Todo', id: { id: 'persona.todo', equals(o) { return o?.id === 'persona.todo'; } } }, '  Ship Wave 17  '), true);
    assert.deepEqual(todos, ['Ship Wave 17']);
    assert.equal(cleared.length, 1);
  }

  // Full Conversation call sites (all 3 callbacks wired)
  {
    const calls = [];
    const { h, cleared, selectionStates } = makeHarness({
      onQuoteSelection: (text) => calls.push(['quote', text]),
      onCreateTodoSelection: (text) => calls.push(['todo', text]),
      onReadAloudSelection: (text) => calls.push(['read', text])
    });
    assert.equal(h.hasCustomSelectionActions(), true);
    const opts = h.selectionMenuOptions();
    const created = opts.onCreateMenu(baseItems);
    assert.deepEqual(created.map((m) => m.id.id), ['system.copy', 'persona.quote', 'persona.todo', 'persona.read_aloud']);
    // Re-running on already populated menu never duplicates custom items
    assert.deepEqual(opts.onCreateMenu(created).map((m) => m.id.id), ['system.copy', 'persona.quote', 'persona.todo', 'persona.read_aloud']);

    assert.equal(opts.onMenuItemClick(created[1], '  quoted line  '), true);
    assert.equal(opts.onMenuItemClick(created[2], '  todo item '), true);
    assert.equal(opts.onMenuItemClick(created[3], '  read this '), true);
    assert.deepEqual(calls, [['quote', 'quoted line'], ['todo', 'todo item'], ['read', 'read this']]);
    assert.equal(cleared.length, 3);
    assert.deepEqual(selectionStates, [false, false, false]);
  }
});
