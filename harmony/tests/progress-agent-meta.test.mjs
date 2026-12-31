import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS,
  firstValidIsoTimestamp,
  formatCompactRelativeAge,
  formatProgressLastActive,
  formatProgressMetaAccessibility,
  hasKnownAgentBrandIcon,
  resolveProgressAgentMeta,
  resolveProgressAvatarStatus,
  selectPrimaryTodoAgent,
  trayRowUsesHandoffStyle
} from '../entry/src/main/ets/core/ProgressAgentMeta.ts';

const NOW = Date.parse('2026-12-31T14:30:00Z');

test('resolveProgressAgentMeta resolves live Claude Code session brand, device, offline badge, and relative active time', () => {
  const machines = new Map([
    ['mac-studio', { id: 'mac-studio', title: 'Mac Studio', online: true }],
    ['mini-box', { id: 'mini-box', title: 'Build Box', online: false }]
  ]);
  const live = resolveProgressAgentMeta({
    session: {
      agent: 'claude',
      launcher: 'claude',
      machine_id: 'mac-studio',
      state: 'working',
      activity_at: '2026-12-31T14:27:00Z'
    },
    rolesEnabled: false,
    machineLookup: id => machines.get(id),
    hasAgent: true,
    nowMs: NOW,
    compactTime: false,
    statusHint: 'working',
    timeStrings: DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS
  });
  assert.equal(live.showAvatar, true);
  assert.equal(live.hasLiveSession, true);
  assert.equal(live.brandKey, 'claude');
  assert.equal(live.hasBrandIcon, true);
  assert.equal(live.engineName, 'Claude Code');
  assert.equal(live.bindingChip, 'Claude Code');
  assert.equal(live.accessibleAgentName, '');
  assert.equal(live.deviceName, 'Mac Studio');
  assert.equal(live.deviceOffline, false);
  assert.equal(live.timeText, 'last active 3m ago');
  assert.equal(live.avatarStatus, 'working');

  const offline = resolveProgressAgentMeta({
    session: {
      source_kind: 'codex_app_server',
      host: 'mini-box',
      state: 'working',
      updated_at: '2026-12-31T14:29:40Z'
    },
    rolesEnabled: false,
    machineLookup: id => machines.get(id),
    hasAgent: true,
    nowMs: NOW,
    compactTime: false,
    statusHint: 'working',
    timeStrings: DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS
  });
  assert.equal(offline.brandKey, 'codex');
  assert.equal(offline.engineName, 'Codex');
  assert.equal(offline.bindingChip, 'Codex');
  assert.equal(offline.deviceName, 'Build Box');
  assert.equal(offline.deviceOffline, true);
  assert.equal(offline.timeText, 'last active just now');
  assert.equal(
    formatProgressMetaAccessibility(offline, 'Offline'),
    'Codex · Build Box · Offline · last active just now'
  );
});

test('resolveProgressAgentMeta shrinks known-brand role chip to @Role and preserves engine for accessibility', () => {
  const catalog = {
    revision: 1,
    roles: [
      {
        id: 'review',
        displayName: 'Reviewer',
        kind: 'worker',
        builtIn: false,
        inherited: false,
        prompt: '',
        launcher: 'codex',
        resolvedProviderId: 'codex',
        resolvedProvider: 'Codex',
        resolvedModel: '',
        resolvedEffort: ''
      }
    ]
  };
  const withBrand = resolveProgressAgentMeta({
    binding: { preset: 'review', presetDisplayName: '', agent: 'codex', launcher: 'codex' },
    plannedMachineId: 'devbox',
    rolesEnabled: true,
    catalog,
    machineLookup: id => ({ id, title: 'Dev Box', online: true }),
    hasAgent: false,
    nowMs: NOW,
    statusHint: 'starting',
    timeStrings: DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS
  });
  assert.equal(withBrand.showAvatar, true);
  assert.equal(withBrand.hasLiveSession, false);
  assert.equal(withBrand.hasBrandIcon, true);
  assert.equal(withBrand.roleChip, '@Reviewer');
  assert.equal(withBrand.bindingChip, '@Reviewer');
  assert.equal(withBrand.accessibleAgentName, 'Codex');
  assert.equal(withBrand.deviceName, 'Dev Box');
  assert.equal(withBrand.timeText, '');
  assert.equal(withBrand.avatarStatus, 'starting');
  assert.equal(formatProgressMetaAccessibility(withBrand, 'Offline'), '@Reviewer · Codex · Dev Box');

  // Unknown engine keeps both @Role and engine label visible and uses initial letter glyph.
  const custom = resolveProgressAgentMeta({
    session: { agent: 'custom-runner', agent_label: 'Fixture Bot', machine_id: 'devbox' },
    binding: { preset: 'review', presetDisplayName: 'Reviewer', agent: '', launcher: '' },
    rolesEnabled: true,
    hasAgent: true,
    nowMs: NOW,
    timeStrings: DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS
  });
  assert.equal(custom.hasBrandIcon, false);
  assert.equal(custom.brandGlyph, 'F');
  assert.equal(custom.bindingChip, '@Reviewer · Fixture Bot');
  assert.equal(custom.accessibleAgentName, '');
  assert.equal(custom.timeText, 'no activity yet');
});

test('compact phone time and Chinese/Japanese localized templates format cleanly', () => {
  const zh = {
    activeNow: '刚刚活跃',
    lastActiveTemplate: '上次活跃于 {when}',
    notActive: '暂无动态',
    justNow: '刚刚',
    minuteSuffix: '分钟前',
    hourSuffix: '小时前',
    daySuffix: '天前'
  };
  assert.equal(formatCompactRelativeAge('2026-12-31T14:29:45Z', NOW, zh), '刚刚');
  assert.equal(formatCompactRelativeAge('2026-12-31T14:25:00Z', NOW, zh), '5分钟前');
  assert.equal(formatCompactRelativeAge('2026-12-31T12:30:00Z', NOW, zh), '2小时前');
  assert.equal(formatCompactRelativeAge('2026-12-29T14:30:00Z', NOW, zh), '2天前');

  assert.equal(formatProgressLastActive({ activity_at: '2026-12-31T14:29:30Z' }, '', NOW, false, zh), '刚刚活跃');
  assert.equal(formatProgressLastActive({ activity_at: '2026-12-31T14:25:00Z' }, '', NOW, false, zh), '上次活跃于 5分钟前');
  assert.equal(formatProgressLastActive({ activity_at: '2026-12-31T14:25:00Z' }, '', NOW, true, zh), '5分钟前');
  assert.equal(formatProgressLastActive(undefined, '2026-12-31T13:30:00Z', NOW, false, zh), '上次活跃于 1小时前');
  assert.equal(formatProgressLastActive(undefined, 'invalid', NOW, false, zh), '');
});

test('trayRowUsesHandoffStyle limits 28vp avatars to active Agent-backed Progress rows only', () => {
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'working', true), true);
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'waiting', true), true);
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'not_started', true), true);
  assert.equal(trayRowUsesHandoffStyle('progress', 'agent', 'working', true), true);
  // Non-agent / non-progress / finished / failed rows must keep lightweight status marks.
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'working', false), false);
  assert.equal(trayRowUsesHandoffStyle('progress', 'message', 'working', true), false);
  assert.equal(trayRowUsesHandoffStyle('progress', 'plan', 'working', true), false);
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'done', true), false);
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'accepted', true), false);
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'cancelled', true), false);
  assert.equal(trayRowUsesHandoffStyle('progress', 'todo', 'failed', true), false);
  assert.equal(trayRowUsesHandoffStyle('needs', 'todo', 'needs_you', true), false);
  assert.equal(trayRowUsesHandoffStyle('verify', 'todo', 'needs_you', true), false);
  assert.equal(trayRowUsesHandoffStyle('done', 'todo', 'done', true), false);
  assert.equal(trayRowUsesHandoffStyle('review', 'todo', 'working', true), false);
  assert.equal(trayRowUsesHandoffStyle('parked', 'todo', 'waiting', true), false);
});

test('selectPrimaryTodoAgent, firstValidIsoTimestamp, hasKnownAgentBrandIcon, and avatar status precedence', () => {
  const todo = {
    agents: [
      { machine_id: 'm1', session_id: 's1', start_error: 'offline' },
      { machine_id: 'm2', session_id: 's2', released_at: '2026-12-31T10:00:00Z' },
      { machine_id: 'm3', session_id: 's3', agent: 'claude' }
    ]
  };
  assert.equal(selectPrimaryTodoAgent(todo)?.session_id, 's3');
  assert.equal(selectPrimaryTodoAgent({ agents: [todo.agents[0], todo.agents[1]] })?.session_id, 's2');
  assert.equal(selectPrimaryTodoAgent({ agents: [todo.agents[0]] })?.session_id, 's1');
  assert.equal(selectPrimaryTodoAgent({}), undefined);

  assert.equal(firstValidIsoTimestamp(['', 'not-a-date', '2026-12-31T12:00:00Z', '2026-12-31T13:00:00Z']), '2026-12-31T12:00:00Z');
  assert.equal(firstValidIsoTimestamp([undefined, 'bad']), '');

  assert.equal(hasKnownAgentBrandIcon('claude'), true);
  assert.equal(hasKnownAgentBrandIcon('codex'), true);
  assert.equal(hasKnownAgentBrandIcon('agy'), true);
  assert.equal(hasKnownAgentBrandIcon('traex'), true);
  assert.equal(hasKnownAgentBrandIcon('gemini'), true);
  assert.equal(hasKnownAgentBrandIcon('opencode'), true);
  assert.equal(hasKnownAgentBrandIcon('custom'), false);

  assert.equal(resolveProgressAvatarStatus('failed', 'working', true), 'error');
  assert.equal(resolveProgressAvatarStatus('needs_you', 'working', true), 'needs_you');
  assert.equal(resolveProgressAvatarStatus('done', 'working', true), 'done');
  assert.equal(resolveProgressAvatarStatus('starting', '', false), 'starting');
  assert.equal(resolveProgressAvatarStatus('working', '', true), 'working');
  assert.equal(resolveProgressAvatarStatus('', 'offline', true), 'offline');
  assert.equal(resolveProgressAvatarStatus('not_started', '', false), 'starting');
  assert.equal(resolveProgressAvatarStatus('', 'idle', true), 'idle');
});

test('HarmonyOS handoff card and Progress tray components wire 28vp avatar, metadata strip, and RowSteps indentation', () => {
  const read = path => readFileSync(new URL(`../entry/src/main/ets/${path}`, import.meta.url), 'utf8');
  const visuals = read('components/HandoffAgentVisuals.ets');
  const approval = read('components/AssistantApprovalCard.ets');
  const tray = read('components/AssistantTrayPanel.ets');
  const plan = read('components/AssistantPlanCard.ets');
  const cards = read('components/AssistantCards.ets');

  // HandoffAgentAvatar uses 28vp circular container and live corner badges without hardcoded hex.
  assert.match(visuals, /export struct HandoffAgentAvatar/);
  assert.match(visuals, /\.width\(28\)\s*\.height\(28\)/);
  assert.match(visuals, /WorkingArcSpinner\(/);
  assert.match(visuals, /SessionWorkingDot\(/);
  assert.match(visuals, /NeedsYouPulseDot\(/);
  assert.match(visuals, /export struct HandoffAgentMetaStrip/);
  assert.match(visuals, /SymbolGlyph\(Symbols\.machine\)/);
  assert.match(visuals, /tr\('offline'\)/);

  // Chat directStartCard renders HandoffAgentAvatar + HandoffAgentMetaStrip + trailing status/chevron.
  assert.match(approval, /HandoffAgentAvatar\(\{ meta: receipt\(\)!\.meta!/);
  assert.match(approval, /HandoffAgentMetaStrip\(\{ meta: receipt\(\)!\.meta!/);

  // Tray row renders HandoffAgentAvatar + HandoffAgentMetaStrip when agentMeta resolves, else preserves taskMark.
  assert.match(tray, /if \(agentMeta && agentMeta\(\)\?\.showAvatar\)/);
  assert.match(tray, /HandoffAgentAvatar\(\{/);
  assert.match(tray, /taskMark\(entry, environment, trayColor\(entry\.bucket\)\)/);
  assert.match(tray, /HandoffAgentMetaStrip\(\{ meta: agentMeta\(\)!/);
  assert.match(tray, /avatarAligned: Boolean\(resolveTrayRowAgentMeta\(/);

  // RowSteps body indents cleanly when avatarAligned is true while preserving non-avatar padding.
  assert.match(plan, /@Param avatarAligned: boolean = false;/);
  assert.match(plan, /return this\.avatarAligned \? 36 : 22;/);
  assert.match(plan, /return this\.avatarAligned \? 56 : 42;/);
  assert.match(cards, /\.id\('chat\.tasks\.'\+entry\.kind\+'\.'\+entry\.id\)/);
  assert.match(cards, /\.id\('assistant\.dispatch\.task\.' \+ Wire\.text\(item, 'id'\)\)/);
});
