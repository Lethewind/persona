import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, ctx, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: `stub:${specifier}`, shortCircuit: true };
    }
    try {
      return next(specifier, ctx);
    } catch (err) {
      if (ctx.parentURL && specifier.startsWith('.')) {
        for (const ext of ['.ts', '.ets']) {
          try {
            return next(specifier + ext, ctx);
          } catch {
            // Try next extension.
          }
        }
      }
      throw err;
    }
  },
  load(url, ctx, next) {
    if (url.startsWith('stub:')) {
      return { source: 'export default {}; export const hilog = {}; export const i18n = {}; export const util = {}; export const cryptoFramework = {}; export const preferences = {}; export const http = {}; export const rcp = {}; export const webSocket = {}; export const pasteboard = {}; export const abilityAccessCtrl = {}; export const bundleManager = {}; export const wantAgent = {}; export const notificationManager = {}; export const display = {}; export const window = {}; export const mediaquery = {}; export const fileUri = {}; export const fileIo = {}; export const picker = {}; export const photoAccessHelper = {}; export const audio = {}; export const media = {}; export const backgroundTaskManager = {}; export const deviceInfo = {}; export const connection = {}; export const systemDateTime = {}; export const image = {}; export const common = {}; export const promptAction = {}; export const LengthMetrics = {};', format: 'module', shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, ctx);
    const text = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { source: stripTypeScriptTypes(text, { mode: 'transform' }), format: 'module', shortCircuit: true };
  }
});

const resourcesRoot = new URL('../entry/src/main/resources/', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);

function loadBgStrings(locale) {
  const raw = JSON.parse(readFileSync(new URL(`${locale}/element/background_activity.json`, resourcesRoot), 'utf8'));
  const map = new Map();
  for (const entry of raw.string || []) map.set(entry.name, entry.value);
  return map;
}

function copyFor(locale) {
  const m = loadBgStrings(locale);
  return {
    waitingStatus: m.get('activity_waiting_prerequisites') || '',
    waitingForTemplate: m.get('activity_waiting_for_prerequisites') || '',
    waitingForMoreTemplate: m.get('activity_waiting_for_prerequisites_more') || '',
    listSeparator: m.get('activity_list_separator') || ''
  };
}

test('i18n: prerequisite handoff strings exist across all four Harmony locales', () => {
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const c = copyFor(locale);
    assert.ok(c.waitingStatus.length > 0, `${locale} missing activity_waiting_prerequisites`);
    assert.ok(c.waitingForTemplate.includes('{titles}'), `${locale} missing {titles} in activity_waiting_for_prerequisites`);
    assert.ok(c.waitingForMoreTemplate.includes('{titles}') && c.waitingForMoreTemplate.includes('{count}'),
      `${locale} missing placeholders in activity_waiting_for_prerequisites_more`);
    assert.ok(c.listSeparator.length > 0, `${locale} missing activity_list_separator`);
  }
});

test('HandoffPrerequisites: server-resolved prerequisites, legacy fallbacks, completion transition, and no raw IDs', async () => {
  const {
    parsePrerequisiteTodoRaw,
    parsePrerequisitePlanTaskRaw,
    resolveHandoffPrerequisites
  } = await import('../entry/src/main/ets/core/HandoffPrerequisites.ts');
  const enCopy = copyFor('en_US');
  const zhCopy = copyFor('zh_CN');
  const jaCopy = copyFor('ja_JP');

  // 1. Server-resolved prerequisites array (#25039): unmet shows waiting status and blocking titles.
  const waitingTodo = parsePrerequisiteTodoRaw({
    id: 'todo-2',
    title: 'Deploy service',
    prerequisites: [
      { todo_id: 'todo-1', title: 'Build artifacts', done: false },
      { todo_id: 'todo-0', title: 'Provision DB', done: true }
    ]
  });
  const waitingRes = resolveHandoffPrerequisites(waitingTodo, undefined, [], [], enCopy);
  assert.equal(waitingRes.hadPrerequisites, true);
  assert.equal(waitingRes.waiting, true);
  assert.equal(waitingRes.statusText, 'Waiting on a prerequisite');
  assert.equal(waitingRes.detailLine, 'Waiting for Build artifacts');
  assert.deepEqual(waitingRes.titles, ['Build artifacts']);

  // Transition once all prerequisites complete: waiting becomes false so dispatch falls through to starting.
  const readyTodo = parsePrerequisiteTodoRaw({
    id: 'todo-2',
    title: 'Deploy service',
    prerequisites: [
      { todo_id: 'todo-1', title: 'Build artifacts', done: true },
      { todo_id: 'todo-0', title: 'Provision DB', done: true }
    ]
  });
  const readyRes = resolveHandoffPrerequisites(readyTodo, undefined, [], [], enCopy);
  assert.equal(readyRes.hadPrerequisites, true);
  assert.equal(readyRes.waiting, false);
  assert.equal(readyRes.statusText, '');
  assert.equal(readyRes.detailLine, '');

  // Normal dispatch without prerequisites stays untouched.
  const plainTodo = parsePrerequisiteTodoRaw({ id: 'todo-plain', title: 'Run tests' });
  const plainRes = resolveHandoffPrerequisites(plainTodo, undefined, [], [], enCopy);
  assert.equal(plainRes.hadPrerequisites, false);
  assert.equal(plainRes.waiting, false);

  // Never display raw IDs when title is omitted or equal to todo_id.
  const rawIdOnly = parsePrerequisiteTodoRaw({
    id: 'todo-3',
    title: 'Publish',
    prerequisites: [{ todo_id: 'todo_raw_999', title: 'todo_raw_999', done: false }]
  });
  const rawIdRes = resolveHandoffPrerequisites(rawIdOnly, undefined, [], [], enCopy);
  assert.equal(rawIdRes.waiting, true);
  assert.equal(rawIdRes.statusText, 'Waiting on a prerequisite');
  assert.equal(rawIdRes.detailLine, '');
  assert.deepEqual(rawIdRes.titles, []);

  // 2. Older hub fallback: prerequisite_blockers / active_blockers / after resolved against loaded to-dos.
  const loadedTodos = [
    parsePrerequisiteTodoRaw({ id: 'dep-a', title: 'Schema migration' }),
    parsePrerequisiteTodoRaw({ id: 'dep-b', title: 'API contract', done_at: '2026-12-16T00:00:00Z' }),
    parsePrerequisiteTodoRaw({ id: 'dep-c', title: 'Security check', done_at: '2026-12-16T00:00:00Z', cancelled_at: '2026-12-16T00:00:00Z' }),
    parsePrerequisiteTodoRaw({ id: 'dep-d', title: 'Smoke tests' }),
    parsePrerequisiteTodoRaw({ id: 'dep-e', title: 'Release notes' })
  ];
  const legacyAfter = parsePrerequisiteTodoRaw({
    id: 'todo-after',
    title: 'Ship release',
    after: ['dep-a', 'dep-b', 'dep-c']
  });
  const legacyAfterRes = resolveHandoffPrerequisites(legacyAfter, undefined, [], loadedTodos, zhCopy);
  assert.equal(legacyAfterRes.waiting, true);
  assert.equal(legacyAfterRes.statusText, '等前置任务');
  assert.deepEqual(legacyAfterRes.titles, ['Schema migration', 'Security check']);
  assert.equal(legacyAfterRes.detailLine, '等待 Schema migration、Security check 完成');

  // Empty prerequisite_blockers ([]) explicitly clears waiting even if after still lists IDs.
  const clearedBlockers = parsePrerequisiteTodoRaw({
    id: 'todo-cleared',
    title: 'Ship release',
    after: ['dep-a'],
    prerequisite_blockers: []
  });
  const clearedRes = resolveHandoffPrerequisites(clearedBlockers, undefined, [], loadedTodos, enCopy);
  assert.equal(clearedRes.waiting, false);

  // Active blockers carry target_title directly; > 3 prerequisites summarize with "+N more".
  const fourPrereqs = parsePrerequisiteTodoRaw({
    id: 'todo-many',
    title: 'Final signoff',
    active_blockers: [{ kind: 'todo_done', state: 'active', target_ref: 'dep-a', target_title: 'Schema migration' }],
    prerequisite_blockers: ['dep-a', 'dep-c', 'dep-d', 'dep-e']
  });
  const manyResEn = resolveHandoffPrerequisites(fourPrereqs, undefined, [], loadedTodos, enCopy);
  assert.equal(manyResEn.waiting, true);
  assert.equal(manyResEn.detailLine, 'Waiting for Schema migration, Security check and 2 more');
  const manyResJa = resolveHandoffPrerequisites(fourPrereqs, undefined, [], loadedTodos, jaCopy);
  assert.equal(manyResJa.statusText, '前提タスク待ち');
  assert.equal(manyResJa.detailLine, 'Schema migration、Security check ほか 2 件の完了待ち');

  // 3. PlanTask prerequisites and sibling title resolution.
  const siblingTasks = [
    parsePrerequisitePlanTaskRaw({ todo_id: 'step-1', title: 'Prepare fixtures' }),
    parsePrerequisitePlanTaskRaw({
      todo_id: 'step-2',
      title: 'Run integration',
      prerequisites: [{ todo_id: 'step-1', done: false }]
    })
  ];
  const planRes = resolveHandoffPrerequisites(undefined, siblingTasks[1], siblingTasks, [], enCopy);
  assert.equal(planRes.waiting, true);
  assert.equal(planRes.detailLine, 'Waiting for Prepare fixtures');
});

test('PhoneBackgroundActivity & AssistantCards wire prerequisite waiting state cleanly', async () => {
  const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
  const prereqMod = await import('../entry/src/main/ets/core/HandoffPrerequisites.ts');
  const { BackgroundExpansionGeneration } = await import('../entry/src/main/ets/core/UnifiedBackgroundFold.ts');
  const enMap = loadBgStrings('en_US');

  // Instantiate PhoneBackgroundActivity status/prerequisiteState directly (same harness pattern as wave44c-background-audit).
  const bgSrc = readFileSync(new URL('components/PhoneBackgroundActivity.ets', etsRoot), 'utf8');
  const plain = bgSrc.slice(bgSrc.indexOf('const VERDICT_LABELS'))
    .replace(/^  (?:@Builder (\w+)|build)\([^\n]*\) \{[\s\S]*?^  \}$/gm, '')
    .replace(/@Monitor\([^\n]*\)/g, '')
    .replace(/@(ComponentV2|Require|Param|Event|Local|Computed|Builder)\b\s*/g, '')
    .replace('export struct PhoneBackgroundActivity', 'class PhoneBackgroundActivity');
  class StubTodoItem {
    constructor(data, manager) {
      const p = prereqMod.parsePrerequisiteTodoRaw(data) || {};
      this.id = p.id || '';
      this.title = p.title || '';
      this.doneAt = p.doneAt || '';
      this.cancelledAt = p.cancelledAt || '';
      this.startError = p.startError || '';
      this.prerequisites = p.prerequisites || [];
      this.prerequisiteBlockers = p.prerequisiteBlockers || [];
      this.hasPrerequisiteBlockers = Boolean(p.hasPrerequisiteBlockers);
      this.activeBlockers = p.activeBlockers || [];
      this.after = p.after || [];
      this.manager = manager || '';
    }
  }
  const bindings = {
    Wire,
    ResourceRow,
    nativeEnvironment: { isCompactSlab: false, reduceMotion: true },
    TodoWorkspaceItem: StubTodoItem,
    parsePrerequisiteTodoRaw: prereqMod.parsePrerequisiteTodoRaw,
    resolveHandoffPrerequisites: prereqMod.resolveHandoffPrerequisites,
    todoWorkspaceStatus: () => 'working',
    BackgroundExpansionGeneration,
    tr: (k) => enMap.get(k) || k
  };
  const Page = new Function(...Object.keys(bindings), stripTypeScriptTypes(plain, { mode: 'transform' }) + '\nreturn PhoneBackgroundActivity;')(...Object.values(bindings));
  const page = new Page();
  page.row = ResourceRow.from({ id: 'main', manager: 'mgr-1', group: 'g1' }, 'conversation');
  page.model = { profile: { id: 'g1', manager: 'mgr-1' }, sessions: [], todos: [] };

  const feedItem = { id: 'ev-1', kind: 'task', ref: 't-2', body: { title: 'Deploy', wake: 'started' } };

  // 1. Waiting on unmet prerequisite: shows Waiting on a prerequisite (NOT Starting the agent) + blocking title.
  page.taskRows = [
    ResourceRow.from({ id: 't-1', title: 'Build artifacts', manager: 'mgr-1', group: 'g1' }, 'todo'),
    ResourceRow.from({
      id: 't-2', title: 'Deploy', manager: 'mgr-1', group: 'g1',
      prerequisites: [{ todo_id: 't-1', title: 'Build artifacts', done: false }]
    }, 'todo')
  ];
  assert.equal(page.status(feedItem), 'Waiting on a prerequisite');
  assert.equal(page.prerequisiteState(feedItem).waiting, true);
  assert.equal(page.prerequisiteState(feedItem).detailLine, 'Waiting for Build artifacts');

  // 2. Once all prerequisites complete: transitions cleanly to Starting the agent.
  page.taskRows = [
    ResourceRow.from({ id: 't-1', title: 'Build artifacts', done_at: '2026-12-16T01:00:00Z', manager: 'mgr-1', group: 'g1' }, 'todo'),
    ResourceRow.from({
      id: 't-2', title: 'Deploy', manager: 'mgr-1', group: 'g1',
      prerequisites: [{ todo_id: 't-1', title: 'Build artifacts', done: true }]
    }, 'todo')
  ];
  assert.equal(page.status(feedItem), 'Starting the agent');
  assert.equal(page.prerequisiteState(feedItem).waiting, false);

  // 3. Normal dispatch without prerequisites stays Starting the agent.
  page.taskRows = [
    ResourceRow.from({ id: 't-2', title: 'Deploy', manager: 'mgr-1', group: 'g1' }, 'todo')
  ];
  assert.equal(page.status(feedItem), 'Starting the agent');
  assert.equal(page.prerequisiteState(feedItem).waiting, false);

  // Verify TodoWorkspaceItem & AssistantCards wiring.
  const wsSrc = readFileSync(new URL('models/TodoWorkspace.ets', etsRoot), 'utf8');
  assert.match(wsSrc, /implements PrerequisiteTodoInput/);
  assert.match(wsSrc, /parsePrerequisiteEntries/);
  assert.match(wsSrc, /parseActiveTodoBlockers/);

  assert.match(bgSrc, /dispatch\.prerequisites\./);

  const cardsSrc = readFileSync(new URL('components/AssistantPlanCard.ets', etsRoot), 'utf8');
  assert.match(cardsSrc, /resolveHandoffPrerequisites/);
  assert.match(cardsSrc, /planTaskPrerequisiteText/);
  assert.match(cardsSrc, /assistant\.plan\.task\.prerequisites\./);
});
