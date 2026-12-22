import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

import {
  SETTINGS_V2_CATEGORY_PREFIX,
  assistantSnapshotFromRecord,
  formatSettingsV2CategoryPage,
  hubUpdatePayloadFromRecord,
  isSettingsV2CategoryPage,
  modifiedSettingsV2Categories,
  parseSettingsV2CategoryPage,
  resolveSettingsV2AccessMode,
  resolveSettingsV2CategoryDestination,
  resolveSettingsV2HubBadge,
  searchSettingsV2,
  settingsV2CategoriesInGroup,
  settingsV2CategoryMeta,
  settingsV2EntriesInCategory,
  settingsV2Groups,
  settingsV2Sections
} from '../entry/src/main/ets/core/SettingsV2Registry.ts';
import {
  phoneSettingsLink,
  pushPhoneSetting
} from '../entry/src/main/ets/core/PhoneSettingsNavigation.ts';
import { resolveSettingsLabelKey } from '../entry/src/main/ets/core/ShellRouteState.ts';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const HARMONY_ROOT = path.resolve(HERE, '..');
const RESOURCES_ROOT = path.join(HARMONY_ROOT, 'entry', 'src', 'main', 'resources');

function loadMergedLocaleCatalog(localeDir) {
  const elementDir = path.join(RESOURCES_ROOT, localeDir, 'element');
  const map = new Map();
  for (const name of readdirSync(elementDir)) {
    if (!name.endsWith('.json') || name === 'color.json' || name === 'float.json') continue;
    const raw = JSON.parse(readFileSync(path.join(elementDir, name), 'utf8'));
    for (const item of raw.string || []) {
      map.set(item.name, item.value);
    }
  }
  return map;
}

function defaultPairedContext(overrides = {}) {
  // Real server `hello.features` published by `server/internal/proto/proto.go`.
  return {
    pairedHub: true,
    features: [
      'model_configuration',
      'typed_models',
      'machine_trust',
      'machines_add',
      'connectors',
      'channels',
      'inbox_sources',
      'extension_manager',
      'modules',
      'module.recording'
    ],
    hasScreenSharing: true,
    hasAlarms: true,
    ...overrides
  };
}

test('Settings v2 classifies all four connection states and parses assistant snapshots without settings_v2 gating', () => {
  assert.equal(resolveSettingsV2AccessMode(false, false, false), 'unpaired');
  assert.equal(resolveSettingsV2AccessMode(false, false, true), 'unpaired');
  assert.equal(resolveSettingsV2AccessMode(true, true, true), 'demo');
  assert.equal(resolveSettingsV2AccessMode(false, true, false), 'demo');
  assert.equal(resolveSettingsV2AccessMode(true, false, false), 'offline');
  assert.equal(resolveSettingsV2AccessMode(true, false, true), 'paired');

  const snap = assistantSnapshotFromRecord({
    settings_v2: false,
    todos_v2: true,
    next_suggestions: false,
    default_permission_mode: 'acceptEdits'
  });
  assert.equal(snap.next_suggestions, false);
  assert.equal(snap.default_permission_mode, 'acceptEdits');
  assert.equal(modifiedSettingsV2Categories(snap, {}).has('labs'), false);
});

test('Settings v2 defines 4 flat groups with assistant scoping and all 17 categories', () => {
  const groups = settingsV2Groups();
  assert.deepEqual(
    groups.map((g) => g.id),
    ['preferences', 'intelligence', 'capabilities', 'system']
  );
  assert.deepEqual(
    groups.map((g) => g.assistantScoped),
    [false, true, true, false]
  );

  const sections = settingsV2Sections(defaultPairedContext());
  assert.equal(sections.length, 4);
  assert.deepEqual(
    sections.find((s) => s.group.id === 'preferences')?.categories.map((c) => c.id),
    ['general', 'appearance', 'notifications']
  );
  assert.deepEqual(
    sections.find((s) => s.group.id === 'intelligence')?.categories.map((c) => c.id),
    ['assistant', 'memory', 'knowledge', 'automation', 'safety']
  );
  assert.deepEqual(
    sections.find((s) => s.group.id === 'capabilities')?.categories.map((c) => c.id),
    ['models', 'agents', 'repositories', 'skills', 'integrations']
  );
  assert.deepEqual(
    sections.find((s) => s.group.id === 'system')?.categories.map((c) => c.id),
    ['modules', 'devices', 'hub', 'labs']
  );
});

test('single-entry categories route directly while multi-entry categories open v2_category subpages', () => {
  const ctx = defaultPairedContext();

  const notifTarget = resolveSettingsV2CategoryDestination('notifications', ctx);
  assert.deepEqual(notifTarget, {
    kind: 'direct',
    category: 'notifications',
    page: 'notifications'
  });

  const knowledgeTarget = resolveSettingsV2CategoryDestination('knowledge', ctx);
  assert.deepEqual(knowledgeTarget, {
    kind: 'direct',
    category: 'knowledge',
    page: 'phone_knowledge_selection'
  });

  const labsTarget = resolveSettingsV2CategoryDestination('labs', ctx);
  assert.deepEqual(labsTarget, {
    kind: 'direct',
    category: 'labs',
    page: 'labs'
  });

  const integrationsTarget = resolveSettingsV2CategoryDestination('integrations', ctx);
  assert.deepEqual(integrationsTarget, {
    kind: 'direct',
    category: 'integrations',
    page: 'integrations'
  });
  assert.deepEqual(settingsV2EntriesInCategory('integrations', ctx).map((e) => e.id), ['integrations']);

  for (const multiCat of ['general', 'appearance', 'assistant', 'memory', 'automation', 'safety', 'models', 'agents', 'modules', 'devices', 'hub']) {
    const target = resolveSettingsV2CategoryDestination(multiCat, ctx);
    assert.equal(target.kind, 'category', multiCat);
    assert.equal(target.page, SETTINGS_V2_CATEGORY_PREFIX + multiCat);
    assert.equal(isSettingsV2CategoryPage(target.page), true);
    assert.equal(parseSettingsV2CategoryPage(target.page), multiCat);
    assert.equal(phoneSettingsLink(target.page), target.page);
    assert.equal(resolveSettingsLabelKey(target.page), 'settings_v2_cat_' + multiCat);
  }

  // Legacy navigation invariants remain intact.
  assert.equal(phoneSettingsLink('models'), '');
  assert.equal(isSettingsV2CategoryPage('v2_category:nonexistent'), false);
  assert.equal(phoneSettingsLink('v2_category:nonexistent'), '');
  assert.deepEqual(pushPhoneSetting([], formatSettingsV2CategoryPage('general')), ['v2_category:general']);
});

test('unpaired and demo visibility gating hides Hub-only groups cleanly', () => {
  const demoCtx = defaultPairedContext({
    pairedHub: false,
    features: [],
    hasScreenSharing: false,
    hasAlarms: false
  });
  const sections = settingsV2Sections(demoCtx);
  assert.deepEqual(sections.map((s) => s.group.id), ['preferences', 'system']);
  assert.deepEqual(
    settingsV2CategoriesInGroup('system', demoCtx).map((c) => c.id),
    ['modules', 'devices']
  );
  assert.equal(settingsV2EntriesInCategory('hub', demoCtx).length, 0);
  assert.equal(settingsV2EntriesInCategory('labs', demoCtx).length, 0);

  // Local preferences, pairing, about, and diagnostics stay reachable and searchable when unpaired or in Demo mode.
  const generalIds = settingsV2EntriesInCategory('general', demoCtx).map((e) => e.id);
  assert.deepEqual(generalIds, ['phone_language_options', 'translation', 'navigation_order', 'storage', 'about']);
  const appearanceIds = settingsV2EntriesInCategory('appearance', demoCtx).map((e) => e.id);
  assert.deepEqual(appearanceIds, ['appearance', 'phone_look_color', 'phone_look_style', 'phone_look_scheme', 'phone_agent_layout']);
  assert.deepEqual(settingsV2EntriesInCategory('notifications', demoCtx).map((e) => e.id), ['notifications']);
  assert.deepEqual(settingsV2EntriesInCategory('devices', demoCtx).map((e) => e.id), ['phone_pairing', 'diagnostics']);
  assert.ok(searchSettingsV2('hub', demoCtx, (k) => k).entries.some((m) => m.routePage === 'phone_pairing'));
  assert.ok(searchSettingsV2('pair', demoCtx, (k) => k).entries.some((m) => m.routePage === 'phone_pairing'));
  assert.ok(searchSettingsV2('连接', demoCtx, (k) => k).entries.some((m) => m.routePage === 'phone_pairing'));
  assert.ok(searchSettingsV2('diagnostics', demoCtx, (k) => k).entries.some((m) => m.routePage === 'diagnostics'));
  assert.ok(searchSettingsV2('about', demoCtx, (k) => k).entries.some((m) => m.routePage === 'about'));

  // Without optional features, gated capability items omit cleanly without breaking core entries.
  const minimalPaired = defaultPairedContext({
    features: ['model_configuration', 'modules'],
    hasScreenSharing: false,
    hasAlarms: false
  });
  // Core paired entries NEVER rely on synthetic feature flags and stay visible on minimal real hubs.
  assert.ok(settingsV2EntriesInCategory('assistant', minimalPaired).some((e) => e.id === 'assistant'));
  assert.ok(settingsV2EntriesInCategory('assistant', minimalPaired).some((e) => e.id === 'managers'));
  assert.ok(settingsV2EntriesInCategory('memory', minimalPaired).some((e) => e.id === 'memory'));
  assert.ok(settingsV2EntriesInCategory('automation', minimalPaired).some((e) => e.id === 'schedules'));
  assert.ok(settingsV2EntriesInCategory('models', minimalPaired).some((e) => e.id === 'models'));
  assert.ok(settingsV2EntriesInCategory('models', minimalPaired).some((e) => e.id === 'launchers'));
  assert.ok(settingsV2EntriesInCategory('devices', minimalPaired).some((e) => e.id === 'machines'));
  assert.ok(settingsV2CategoriesInGroup('capabilities', minimalPaired).some((c) => c.id === 'models'));

  const modIds = settingsV2EntriesInCategory('modules', minimalPaired).map((e) => e.id);
  assert.ok(!modIds.includes('phone_meeting_options'));
  assert.ok(!modIds.includes('phone_live_screen'));
  assert.ok(!modIds.includes('phone_native_alarms'));
  assert.ok(modIds.includes('phone_health_reports'));

  // Older hubs without `modules` marker fail open for Meetings.
  const olderHubMods = settingsV2EntriesInCategory('modules', defaultPairedContext({ features: ['model_configuration'] })).map((e) => e.id);
  assert.ok(olderHubMods.includes('phone_meeting_options'));

  assert.deepEqual(settingsV2EntriesInCategory('integrations', minimalPaired).map((e) => e.id), ['integrations']);
  assert.equal(resolveSettingsV2CategoryDestination('integrations', minimalPaired).page, 'integrations');
});

test('cross-category search matches category titles and entry aliases across all 4 locales', () => {
  const ctx = defaultPairedContext();
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const strings = loadMergedLocaleCatalog(locale);
    const tr = (key) => strings.get(key) || key;

    // Cross-locale category title searches work in every locale.
    const notifTitle = tr('settings_v2_cat_notifications');
    const notifRes = searchSettingsV2(notifTitle, ctx, tr);
    assert.ok(notifRes.categories.some((c) => c.id === 'notifications'), `${locale} category notifications`);
    assert.ok(notifRes.entries.some((m) => m.routePage === 'notifications'), `${locale} entry notifications`);

    // English alias matches even when UI dictionary is zh_CN or ja_JP.
    const urgentRes = searchSettingsV2('urgent', ctx, tr);
    assert.ok(urgentRes.entries.some((m) => m.routePage === 'urgent_calls'), `${locale} urgent_calls`);

    // Multi-word localized search for Saved Prompts / Claude Code / Hub Update.
    const promptsTitle = tr('saved_prompts_title');
    const promptsRes = searchSettingsV2(promptsTitle, ctx, tr);
    assert.ok(promptsRes.entries.some((m) => m.routePage === 'saved_prompts'), `${locale} saved_prompts`);

    const claudeRes = searchSettingsV2('claude', ctx, tr);
    assert.ok(claudeRes.entries.some((m) => m.routePage === 'phone_claude_config'), `${locale} claude`);

    assert.equal(tr(settingsV2CategoryMeta('integrations').titleKey), tr('integrations_v2_title'));
    for (const titleKey of ['channels', 'connectors', 'phone_inbox_sources', 'extensions']) {
      const results = searchSettingsV2(tr(titleKey), ctx, tr).entries.filter((m) => m.entry.category === 'integrations');
      assert.deepEqual(results.map((m) => m.routePage), ['integrations'], `${locale} ${titleKey}`);
    }

    // Empty/whitespace returns no matches.
    assert.deepEqual(searchSettingsV2('   ', ctx, tr), { categories: [], entries: [] });
  }

  // Chinese / Japanese queries match even under base English dictionary.
  const enStrings = loadMergedLocaleCatalog('base');
  const enTr = (key) => enStrings.get(key) || key;
  assert.ok(searchSettingsV2('加急来电', ctx, enTr).entries.some((m) => m.routePage === 'urgent_calls'));
  assert.ok(searchSettingsV2('外観', ctx, enTr).categories.some((c) => c.id === 'appearance'));
});

test('modified only detects customized assistant and device settings with zero default false positives', () => {
  const ctx = defaultPairedContext();
  // Untouched default server assistant response (`profile.go` view defaults).
  const defaultAssistantRecord = assistantSnapshotFromRecord({
    settings_v2: true,
    memory_dreaming: false,
    agents_highlights: false,
    timeline_highlights: false,
    tasks_kernel: true,
    intelligent_ui_v1: false,
    owner_words_triage_enabled: false,
    owner_reply_approval: false,
    next_suggestions: false,
    notes_effective: '',
    main_tasks_quiet: true,
    kb_topics: true,
    start_requested_tasks: true,
    main_supervises_own_tasks: false,
    agent_tasks: false,
    orchestration_policy: 'guided',
    default_permission_mode: 'default',
    meeting_attendance_default: 'off',
    visual_answers_density: 'auto'
  });
  const cleanModified = modifiedSettingsV2Categories(
    defaultAssistantRecord,
    {
      language: 'default',
      translationEnabled: false,
      dictationChoice: 'auto',
      startPageKey: '',
      appearance: 0,
      style: 'system',
      accentId: 'style',
      density: 'standard',
      textSizeChoice: 'standard',
      avatarId: 'persona',
      composerGlow: false,
      alerts: true,
      sshEnabled: false
    }
  );
  assert.equal(cleanModified.size, 0);
  assert.deepEqual(settingsV2Sections(ctx, true, cleanModified), []);

  // Fabricated or misnamed legacy keys must not trigger false positives.
  assert.equal(modifiedSettingsV2Categories(assistantSnapshotFromRecord({ owner_words_triage: true, default_model: 'opus', default_effort: 'high' }), {}).size, 0);

  // Real modified server and device preferences mark exact matching categories.
  const modified = modifiedSettingsV2Categories(
    assistantSnapshotFromRecord({
      main_tasks_quiet: false,
      owner_words_triage_enabled: true,
      memory_dreaming: true,
      kb_topics: false,
      notes_effective: 'Use concise bullet points',
      next_suggestions: true,
      owner_reply_approval: true,
      meeting_attendance_default: 'participant',
      visual_answers_density: 'compact'
    }),
    {
      language: 'zh-CN',
      appearance: 2,
      alerts: false,
      sshEnabled: true
    }
  );
  for (const expected of ['general', 'appearance', 'notifications', 'assistant', 'memory', 'knowledge', 'automation', 'safety', 'modules', 'hub', 'labs']) {
    assert.ok(modified.has(expected), `expected modified category ${expected}`);
  }
  assert.ok(!modified.has('models'));
  assert.ok(!modified.has('integrations'));

  // Additional iOS parity server fields map accurately.
  assert.ok(modifiedSettingsV2Categories({ main_tasks_quiet: false }, {}).has('assistant'));
  assert.ok(modifiedSettingsV2Categories({ start_requested_tasks: false }, {}).has('automation'));
  assert.ok(modifiedSettingsV2Categories({ main_supervises_own_tasks: true }, {}).has('automation'));
  assert.ok(modifiedSettingsV2Categories({ agent_tasks: true }, {}).has('automation'));
  assert.ok(modifiedSettingsV2Categories({ orchestration_policy: 'autonomous' }, {}).has('automation'));
  // Two tiers (#29028): only Autonomous counts as modified; the default and a retired model_led do not.
  assert.ok(!modifiedSettingsV2Categories({ orchestration_policy: 'guided' }, {}).has('automation'));
  assert.ok(!modifiedSettingsV2Categories({ orchestration_policy: 'model_led' }, {}).has('automation'));
  assert.ok(modifiedSettingsV2Categories({ agents_highlights: true }, {}).has('labs'));
  assert.ok(!modifiedSettingsV2Categories(assistantSnapshotFromRecord({ todos_v2: false }), {}).has('labs'));

  const filtered = settingsV2Sections(ctx, true, modified);
  assert.deepEqual(filtered.map((s) => s.group.id), ['preferences', 'intelligence', 'system']);

  // Selective lab only -> only System group appears when Modified only is active; older-Hub settings_v2: false is ignored.
  assert.equal(modifiedSettingsV2Categories(assistantSnapshotFromRecord({ settings_v2: false }), {}).size, 0);
  const labsOnly = modifiedSettingsV2Categories({ timeline_highlights: true }, {});
  assert.deepEqual([...labsOnly], ['labs']);
  const labsOnlySections = settingsV2Sections(ctx, true, labsOnly);
  assert.equal(labsOnlySections.length, 1);
  assert.equal(labsOnlySections[0].group.id, 'system');
  assert.deepEqual(labsOnlySections[0].categories.map((c) => c.id), ['labs']);
});

test('Hub badge prioritizes update status over offline and connected version', () => {
  const strings = loadMergedLocaleCatalog('base');
  const tr = (key) => strings.get(key) || key;

  const updatePayload = hubUpdatePayloadFromRecord({
    state: 'available',
    version: '1.2.3',
    latest: { newer: true, version: '1.3.0' }
  });
  const updateBadge = resolveSettingsV2HubBadge(updatePayload, true, 'hub_update_available', tr);
  assert.equal(updateBadge.tone, 'working');
  assert.equal(updateBadge.hasDot, true);
  assert.equal(updateBadge.label, tr('hub_update_available'));

  const offlineBadge = resolveSettingsV2HubBadge(undefined, false, '', tr);
  assert.equal(offlineBadge.tone, 'neutral');
  assert.equal(offlineBadge.hasDot, false);
  assert.equal(offlineBadge.label, tr('offline'));

  const connectedVersion = resolveSettingsV2HubBadge({ version: '2026.12.0' }, true, '', tr);
  assert.equal(connectedVersion.tone, 'positive');
  assert.equal(connectedVersion.hasDot, true);
  assert.equal(connectedVersion.label, '2026.12.0');

  const connectedDefault = resolveSettingsV2HubBadge({}, true, '', tr);
  assert.equal(connectedDefault.tone, 'positive');
  assert.equal(connectedDefault.label, tr('settings_v2_connected'));
});

test('wave39_settings_v2.json has 4-locale parity, non-empty strings, and zero duplicate keys', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = [];
  for (const locale of locales) {
    const elementDir = path.join(RESOURCES_ROOT, locale, 'element');
    const waveFile = path.join(elementDir, 'wave39_settings_v2.json');
    const parsed = JSON.parse(readFileSync(waveFile, 'utf8'));
    const seenInFile = new Set();
    const otherKeys = new Set();
    for (const fileName of readdirSync(elementDir)) {
      if (!fileName.endsWith('.json') || fileName === 'wave39_settings_v2.json' || fileName === 'color.json' || fileName === 'float.json') continue;
      const other = JSON.parse(readFileSync(path.join(elementDir, fileName), 'utf8'));
      for (const item of other.string || []) {
        otherKeys.add(item.name);
      }
    }
    for (const item of parsed.string || []) {
      assert.ok(typeof item.name === 'string' && item.name.length > 0);
      assert.ok(typeof item.value === 'string' && item.value.trim().length > 0, `${locale}:${item.name} empty`);
      assert.ok(!seenInFile.has(item.name), `duplicate key inside ${locale}/wave39_settings_v2.json: ${item.name}`);
      assert.ok(!otherKeys.has(item.name), `collision with existing element json in ${locale}: ${item.name}`);
      seenInFile.add(item.name);
    }
    keySets.push(seenInFile);
  }
  const baseKeys = [...keySets[0]];
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual([...keySets[i]].sort(), baseKeys.slice().sort(), `locale ${locales[i]} keys mismatch base`);
  }

  // Every key in SettingsV2Registry exists in all 4 merged catalogs.
  const ctx = defaultPairedContext();
  for (const locale of locales) {
    const merged = loadMergedLocaleCatalog(locale);
    for (const g of settingsV2Groups()) {
      assert.ok(merged.has(g.titleKey), `${locale} missing group title ${g.titleKey}`);
    }
    for (const cat of ['general', 'appearance', 'notifications', 'assistant', 'memory', 'knowledge', 'automation', 'safety', 'models', 'agents', 'integrations', 'modules', 'devices', 'hub', 'labs']) {
      const meta = settingsV2CategoryMeta(cat);
      assert.ok(meta && merged.has(meta.titleKey), `${locale} missing category title ${cat}`);
      assert.ok(merged.has(meta.hintKey), `${locale} missing category hint ${cat}`);
      for (const entry of settingsV2EntriesInCategory(cat, ctx)) {
        assert.ok(merged.has(entry.titleKey), `${locale} missing entry titleKey ${entry.titleKey}`);
      }
    }
  }
});

test('SettingsV2View, SettingsPage, Index, and LabsSettingsPage obey design system and lifecycle invariants', () => {
  const v2View = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/components/SettingsV2View.ets'), 'utf8');
  const settingsPage = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/components/SettingsPage.ets'), 'utf8');
  const indexSrc = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/pages/Index.ets'), 'utf8');
  const labsSrc = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/components/LabsSettingsPage.ets'), 'utf8');

  // Zero hex literals and zero JSON.stringify ForEach keys.
  assert.equal((v2View.match(/#[0-9A-Fa-f]{6,8}\b/g) || []).length, 0);
  assert.doesNotMatch(v2View, /ForEach\([\s\S]*JSON\.stringify/);

  // Required controls & lifecycle hooks in SettingsV2View.
  assert.match(v2View, /enterTextInput\(\)/);
  assert.match(v2View, /leaveTextInput\(\)/);
  assert.match(v2View, /accessibilityText\(tr\('settings_v2_search_a11y'\)\)/);
  assert.match(v2View, /accessibilitySelected\(this\.modifiedOnly\)/);
  assert.match(v2View, /id\('settings_v2\.modified_toggle'\)/);
  assert.match(v2View, /identity:\s*'settings_v2\.hub_badge'/);
  assert.match(v2View, /id\('settings_v2\.scope_banner'\)/);
  assert.match(v2View, /'settings_v2\.modified_dot\.'/);
  assert.match(v2View, /Tokens\.controlBar/);
  assert.match(v2View, /else if \(action === 'first_chat'\) this\.onStartFirstChat\(\);/);

  // Unpaired and Demo cards render in SettingsV2View with clear pairing and demo exit actions.
  assert.match(v2View, /resolveSettingsV2AccessMode\(/);
  assert.match(v2View, /id\('settings_v2\.unpaired_card'\)/);
  assert.match(v2View, /id\('settings_v2\.unpaired\.pair'\)/);
  assert.match(v2View, /id\('settings_v2\.unpaired\.demo'\)/);
  assert.match(v2View, /id\('settings_v2\.demo_card'\)/);
  assert.match(v2View, /id\('settings_v2\.demo\.pair'\)/);
  assert.match(v2View, /id\('settings_v2\.demo\.exit'\)/);

  // SettingsPage and Index cut over to the single SettingsV2Home/SettingsV2View home without settings_v2 toggle gating.
  assert.doesNotMatch(settingsPage, /settingsV2Store\.isEnabled/);
  assert.match(settingsPage, /this\.page === '' \|\| this\.page === 'settings_v2' \|\| isSettingsV2CategoryPage\(this\.page\)/);
  assert.match(settingsPage, /else this\.delegatedPage\(\)/);

  const settingsRootBlock = indexSrc.slice(
    indexSrc.indexOf('@Builder private settingsRoot('),
    indexSrc.indexOf('@Builder settingsList()')
  );
  assert.doesNotMatch(indexSrc, /settingsV2Store\.isEnabled/);
  assert.match(settingsRootBlock, /SettingsV2Home\(/);
  assert.doesNotMatch(settingsRootBlock, /SettingsDirectory\(/);
  assert.match(settingsRootBlock, /onPair:\s*\(\)\s*=>\s*this\.pairFromSettings\(\)/);
  assert.match(settingsRootBlock, /onDemo:\s*\(\)\s*=>/);
  assert.match(settingsRootBlock, /onExitDemo:\s*\(\)\s*=>/);
  assert.match(indexSrc, /isSettingsV2CategoryPage\(this\.phoneSettingsPage\)/);
  const routes = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/models/ShellRoutes.ets'), 'utf8');
  assert.match(routes, /!this\.model\.profile\.id && \['notifications', 'translation', 'diagnostics'\]\.includes\(page\)/);
  assert.match(routes, /if \(page === 'weekly_review'\) \{ this\.phoneSettingsShown = false; this\.spacesShown = false; this\.host\.openWeeklyReview\(\); return; \}/);
  assert.match(indexSrc, /openWeeklyReview: \(\): void => this\.sheets\.openWeeklyReviewSheet\(\)/);

  // Legacy page keys (phone_settings_advanced, settings_v2, weekly_review) remain routable.
  assert.match(indexSrc, /this\.phoneSettingsPage==='phone_settings_advanced'/);
  assert.match(indexSrc, /this\.settingsKind\(param\)==='phone_settings_advanced'/);

  // PhoneSettingsDevicePages keeps pairing connect action always reachable while gating Hub-only rows when unpaired/demo.
  const devicePages = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/components/PhoneSettingsDevicePages.ets'), 'utf8');
  assert.match(devicePages, /this\.page==='phone_pairing'[\s\S]*?if \(this\.model\.profile\.id && !this\.model\.demo\)[\s\S]*?settings\.pairing\.connect/);

  // SettingsV2State queues forced/revision-bumped refreshes behind in-flight fetches without an isEnabled gate.
  const stateSrc = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/models/SettingsV2State.ets'), 'utf8');
  assert.match(stateSrc, /pendingAssistantSync/);
  assert.match(stateSrc, /inFlightAssistantRevision/);
  assert.doesNotMatch(stateSrc, /isEnabled\(/);

  // Labs retires settings_v2 switch and duplicate SettingsCopySheet while keeping assistant snapshot sync.
  assert.doesNotMatch(labsSrc, /settings\.labs\.settings_v2/);
  assert.doesNotMatch(labsSrc, /toggleSettingsV2/);
  assert.doesNotMatch(labsSrc, /settings\.labs\.todos_v2|\.todosV2(?:Supported|\b)/);
  assert.match(labsSrc, /labs_todos_v2_prefs_title/);
  assert.doesNotMatch(labsSrc, /SettingsCopySheet/);
  assert.match(labsSrc, /settingsV2StateStore\.ingestAssistantRecord\(/);

  // PhoneAppearanceSettings owns the single SettingsCopySheet entry without settings_v2 gating.
  const appearanceSrc = readFileSync(path.join(HARMONY_ROOT, 'entry/src/main/ets/components/PhoneAppearanceSettings.ets'), 'utf8');
  assert.match(appearanceSrc, /SettingsCopySheet\(/);
  assert.doesNotMatch(appearanceSrc, /resolveSettingsV2Enabled/);
  assert.doesNotMatch(appearanceSrc, /loadSettingsV2State/);
});

test('pairing help follows the connected device settings rows in each locale', () => {
  const context = defaultPairedContext();
  const target = resolveSettingsV2CategoryDestination('devices', context);
  assert.equal(target.kind, 'category');
  const rows = settingsV2EntriesInCategory(target.category, context);
  const pairing = rows.find(row => row.id === 'phone_pairing');
  assert.ok(pairing, 'the pairing page must be reachable without using search');
  assert.ok(rows.some(row => row.id === 'devices'), 'browser approval has a separate signed-in devices row');
  const steps = ['settings', resolveSettingsLabelKey(target.page),
    resolveSettingsLabelKey(pairing.routePage || pairing.id), 'net_pair_qr_header'];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const catalog = loadMergedLocaleCatalog(locale);
    const labels = steps.map(key => catalog.get(key));
    assert.ok(labels.every(Boolean), locale);
    const path = labels.join(' › ');
    for (const key of ['welcome_action_hint', 'phone_pair_scan_info']) {
      assert.ok(catalog.get(key)?.includes(path), `${locale} ${key} should point to ${path}`);
    }
  }
});
