import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import {
  classifyDirectionBranchRunKind,
  classifySidebarChatStatus,
  directionBranchRunLabelKey,
  resolveAssistantBaseState,
  resolveDirectionBranchRunKind,
  sidebarChatStatusLabelKey
} from '../entry/src/main/ets/core/SidebarChatStatus.ts';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
  }
});

const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const {
  assistantChatBranchRunKind,
  assistantChatSidebarState,
  assistantChatState,
  ScheduledChatOrigins,
  sidebarConversationLabel,
  visibleSidebarRecents
} = await import('../entry/src/main/ets/models/AssistantRecentChats.ets');

const chat = (id, extra = {}, fallbackState = '') => {
  const row = ResourceRow.from({ session_id: id, machine_id: 'computer', manager: 'assistant', title: id, ...extra }, 'conversation');
  if (fallbackState) row.state = fallbackState;
  return row;
};

test('Scheme A pure status classifier distinguishes foreground reply, background_working, subordinate node.running, background_waiting, needs_you, and unread', () => {
  // 1. Foreground reply: working without background markers or view.reason.kind === 'background'.
  assert.equal(classifySidebarChatStatus({ state: 'working' }, 'working', false), 'working');
  assert.equal(classifySidebarChatStatus({ state: 'working', background_working: false, background_waiting: false }, 'working', true), 'working');
  assert.equal(classifySidebarChatStatus({ state: 'working', view: { phase: 'working', reason: { kind: 'turn' }, rank: 30 } }, 'working', false), 'working');

  // 2. Background-only working (turn ended, background command/subagent running).
  assert.equal(classifySidebarChatStatus({ state: 'working', background_working: true }, 'working', false), 'background_working');
  assert.equal(classifySidebarChatStatus({ state: 'idle', background_working: true }, 'idle', false), 'background_working');
  assert.equal(classifySidebarChatStatus({ state: 'working', view: { phase: 'working', reason: { kind: 'background', waiting: false }, rank: 31 } }, 'working', false), 'background_working');

  // 3. Subordinate task running (node.running) when conversation itself is idle/non-foreground.
  assert.equal(classifySidebarChatStatus({ state: 'idle' }, 'idle', true), 'background_working');
  assert.equal(classifySidebarChatStatus({}, '', true), 'background_working');
  // Subordinate running overrides background_waiting so active child work is still surfaced as background_working.
  assert.equal(classifySidebarChatStatus({ state: 'working', background_working: true, background_waiting: true }, 'working', true), 'background_working');

  // 4. Background-only waiting (no active subordinate task).
  assert.equal(classifySidebarChatStatus({ state: 'working', background_working: true, background_waiting: true }, 'working', false), 'background_waiting');
  assert.equal(classifySidebarChatStatus({ state: 'working', background_waiting: true }, 'working', false), 'background_waiting');
  assert.equal(classifySidebarChatStatus({ state: 'working', view: { phase: 'working', reason: { kind: 'background', waiting: true }, rank: 32 } }, 'working', false), 'background_waiting');

  // 5. needs_you and unread take priority over background/subordinate running marks.
  assert.equal(classifySidebarChatStatus({ state: 'needs_you', background_working: true }, 'needs_you', true), 'needs_you');
  assert.equal(classifySidebarChatStatus({ state: 'unread', background_working: true }, 'unread', true), 'unread');
  assert.equal(classifySidebarChatStatus({}, 'blocked', true), 'needs_you');
  assert.equal(classifySidebarChatStatus({}, 'done', true), 'unread');

  // 6. Idle / offline with no background work or subordinate task.
  assert.equal(classifySidebarChatStatus({ state: 'idle' }, 'idle', false), '');
  assert.equal(classifySidebarChatStatus({ state: 'offline' }, 'offline', false), '');
  assert.equal(resolveAssistantBaseState({ state: 'idle' }, 'idle'), 'idle');
});

test('DirectionBranchStatus runKind classification keeps foreground amber and demotes background/subordinate tasks', () => {
  assert.equal(classifyDirectionBranchRunKind({ state: 'working' }, 'working', false), 'foreground');
  assert.equal(classifyDirectionBranchRunKind({ state: 'working' }, 'working', true), 'foreground');
  assert.equal(classifyDirectionBranchRunKind({ state: 'working', background_working: true }, 'working', false), 'background_working');
  assert.equal(classifyDirectionBranchRunKind({ state: 'idle' }, 'idle', true), 'background_working');
  assert.equal(classifyDirectionBranchRunKind({ state: 'working', background_working: true, background_waiting: true }, 'working', true), 'background_working');
  assert.equal(classifyDirectionBranchRunKind({ state: 'working', background_working: true, background_waiting: true }, 'working', false), 'background_waiting');
  assert.equal(classifyDirectionBranchRunKind({ state: 'working', view: { phase: 'working', reason: { kind: 'background', waiting: true }, rank: 32 } }, 'working', false), 'background_waiting');
  assert.equal(classifyDirectionBranchRunKind({ state: 'idle' }, 'idle', false), 'none');
  assert.equal(classifyDirectionBranchRunKind(undefined, '', true), 'background_working');
  assert.equal(classifyDirectionBranchRunKind(undefined, '', false), 'none');

  // Backwards-compatible fallback when DirectionBranchStatus receives only legacy running / node.running.
  assert.equal(resolveDirectionBranchRunKind(undefined, true, false), 'foreground');
  assert.equal(resolveDirectionBranchRunKind(undefined, false, true), 'background_working');
  assert.equal(resolveDirectionBranchRunKind(undefined, false, false), 'none');
  assert.equal(resolveDirectionBranchRunKind('background_waiting', false, false), 'background_waiting');
  assert.equal(resolveDirectionBranchRunKind('background_waiting', false, true), 'background_working');
  assert.equal(resolveDirectionBranchRunKind('foreground', false, true), 'foreground');
});

test('AssistantRecentChats helpers propagate Scheme A states, localized labels, and visibleSidebarRecents retention', () => {
  const fg = chat('fg', { state: 'working', title: 'Foreground' });
  const bgWork = chat('bg-work', { state: 'working', background_working: true, title: 'Background run' });
  const bgWait = chat('bg-wait', { state: 'working', background_working: true, background_waiting: true, title: 'Background wait' });
  const idle = chat('idle', { state: 'idle', title: 'Quiet' });
  const needs = chat('needs', { state: 'needs_you', background_working: true, title: 'Needs you' });
  const unread = chat('unread', { state: 'unread', background_working: true, title: 'Unread' });

  assert.equal(assistantChatState(fg), 'working');
  assert.equal(assistantChatState(bgWork), 'background_working');
  assert.equal(assistantChatState(bgWait), 'background_waiting');
  assert.equal(assistantChatState(idle), 'idle');
  assert.equal(assistantChatState(needs), 'needs_you');
  assert.equal(assistantChatState(unread), 'unread');

  assert.equal(assistantChatSidebarState(idle, true), 'background_working');
  assert.equal(assistantChatSidebarState(bgWait, true), 'background_working');
  assert.equal(assistantChatSidebarState(needs, true), 'needs_you');
  assert.equal(assistantChatSidebarState(unread, true), 'unread');

  assert.equal(assistantChatBranchRunKind(fg, false), 'foreground');
  assert.equal(assistantChatBranchRunKind(bgWork, false), 'background_working');
  assert.equal(assistantChatBranchRunKind(bgWait, false), 'background_waiting');
  assert.equal(assistantChatBranchRunKind(idle, true), 'background_working');
  assert.equal(assistantChatBranchRunKind(undefined, true), 'background_working');

  // visibleSidebarRecents still retains background_working and background_waiting beyond the 5-row window.
  const five = ['a', 'b', 'c', 'd', 'e'].map(id => chat(id, { state: 'idle' }));
  const shown = visibleSidebarRecents([...five, bgWork, bgWait, idle], new Set());
  assert.deepEqual(shown.map(r => r.id), ['a', 'b', 'c', 'd', 'e', 'bg-work', 'bg-wait']);

  // Accessibility / screen-reader labels use trilingual existing keys for background_working & background_waiting.
  assert.equal(sidebarChatStatusLabelKey('background_working'), 'voice_run_held');
  assert.equal(sidebarChatStatusLabelKey('background_waiting'), 'agent_group_background');
  assert.equal(directionBranchRunLabelKey('foreground'), 'working');
  assert.equal(directionBranchRunLabelKey('background_working'), 'voice_run_held');
  assert.equal(directionBranchRunLabelKey('background_waiting'), 'agent_group_background');

  const history = new ScheduledChatOrigins([], []);
  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const table = new Map(
      JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/string.json`, import.meta.url), 'utf8')).string
        .map(entry => [entry.name, entry.value])
    );
    const tr = key => {
      assert.ok(table.has(key), `missing ${key} in ${locale}`);
      return table.get(key);
    };
    const bgWorkLabel = sidebarConversationLabel(bgWork, history, locale.replace('_', '-'), Date.now(), tr);
    const bgWaitLabel = sidebarConversationLabel(bgWait, history, locale.replace('_', '-'), Date.now(), tr);
    assert.ok(bgWorkLabel.includes(table.get('voice_run_held')), `${locale} background_working label`);
    assert.ok(bgWaitLabel.includes(table.get('agent_group_background')), `${locale} background_waiting label`);
  }
});

test('HarmonyOS sidebar & drawer components wire Scheme A visual marks, IDs, scaling, and accessibility text', () => {
  const readEts = rel => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');

  const symbols = readEts('design/Symbols.ets');
  assert.match(symbols, /static readonly waiting:\s*Resource\s*=\s*\$r\('sys\.symbol\.clock'\)/);
  assert.match(symbols, /static readonly backgroundWorking:\s*Resource\s*=\s*\$r\('sys\.symbol\.waveform'\)/);

  const bgPulse = readEts('design/BackgroundPulseMark.ets');
  assert.match(bgPulse, /export struct BackgroundPulseMark/);
  assert.match(bgPulse, /SymbolGlyph\(Symbols\.backgroundWorking\)/);
  assert.match(bgPulse, /Colors\.secondary/);
  assert.match(bgPulse, /shouldAnimateLoop\(this\.visible, this\.env\.foreground, this\.env\.reduceMotion\)/);

  const marks = readEts('components/AssistantChatMarks.ets');
  assert.match(marks, /if \(this\.state === 'working'\) LoadingProgress\(\)[\s\S]*?PhoneStyle\.sidebarMetric\(13,this\.env\.fontScale\)[\s\S]*?Colors\.workingMark[\s\S]*?\.id\(this\.identity\+'\.working'\)/);
  assert.match(marks, /else if \(this\.state === 'background_working'\)[\s\S]*?BackgroundPulseMark\(\{[\s\S]*?PhoneStyle\.sidebarMetric\(13, this\.env\.fontScale\)[\s\S]*?tint:\s*Colors\.secondary[\s\S]*?\.id\(this\.identity \+ '\.background_working'\)/);
  assert.match(marks, /else if \(this\.state === 'background_waiting'\) SymbolGlyph\(Symbols\.waiting\)[\s\S]*?PhoneStyle\.sidebarMetric\(13, this\.env\.fontScale\)[\s\S]*?Colors\.secondary[\s\S]*?\.id\(this\.identity \+ '\.background_waiting'\)/);
  assert.match(marks, /else if \(this\.state === 'needs_you' \|\| this\.state === 'unread'\) Circle\(\)[\s\S]*?\.id\(this\.identity\+'\.'\+this\.state\)/);

  const branch = readEts('components/DirectionBranch.ets');
  assert.match(branch, /@Param runKind\?: DirectionBranchRunKind = undefined;/);
  assert.match(branch, /if \(this\.effectiveRunKind === 'foreground'\)[\s\S]*?WorkingArcSpinner\(\{ diameter: Tokens\.inset, tint: Colors\.working/);
  assert.match(branch, /else if \(this\.effectiveRunKind === 'background_working'\)[\s\S]*?BackgroundPulseMark\(\{ markSize: Tokens\.inset, tint: Colors\.secondary \}\)/);
  assert.match(branch, /else if \(this\.effectiveRunKind === 'background_waiting'\)[\s\S]*?SymbolGlyph\(Symbols\.waiting\)/);
  assert.match(branch, /\.id\('direction\.branch\.running\.' \+ \(this\.node\?\.id \|\| 'main'\)\)/);

  const entry = readEts('components/SidebarDirectionEntry.ets');
  assert.match(entry, /@Computed get runKind\(\): DirectionBranchRunKind \{[\s\S]*?assistantChatBranchRunKind\(this\.chat, this\.node\?\.running === true\)/);
  assert.match(entry, /DirectionBranchStatus\(\{ node: this\.node, running: this\.running, runKind: this\.runKind, attentionCount: this\.attention \}\)/);

  const index = readEts('pages/Index.ets');
  assert.match(index, /private drawerChatState\(row: ResourceRow\): string \{[\s\S]*?assistantChatSidebarState\(row, node\?\.running === true\)/);
  assert.match(index, /AssistantChatStateMark\(\{state:this\.drawerChatState\(binding\.value\),identity:'drawer\.mark\.'\+binding\.value\.id\}\)/);
});
