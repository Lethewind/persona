import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const toasts = [];
const mockStrings = {
  assistant_watches_title: 'Watching for you',
  assistant_watches_settings_hint: 'See what Persona is watching for you, pause, or turn it off',
  assistant_watches_footer: 'Persona watches incoming mail, chats, and updates automatically and notifies you or follows up when something matches.',
  assistant_watches_empty_title: 'Nothing being watched',
  assistant_watches_empty_body: 'Ask Persona in chat — for example, "tell me when Alice emails me" or "let me know if someone mentions billing in this group" — and it will show up here.',
  assistant_watches_load_failed: "Couldn't load watches: {error}",
  assistant_watches_refresh_failed: "Didn't refresh: {error}",
  assistant_watches_retry: 'Retry',
  assistant_watches_active_count: '{count} active',
  assistant_watches_paused_count: '{count} paused',
  assistant_watches_status_active: 'Watching',
  assistant_watches_status_paused: 'Paused',
  assistant_watches_status_completed: 'Triggered',
  assistant_watches_action_notify: 'Notify me directly',
  assistant_watches_action_wake: 'Ask Persona to read and follow up',
  assistant_watches_lifecycle_standing: 'Always on until turned off',
  assistant_watches_lifecycle_once: 'Once',
  assistant_watches_last_matched: 'Last matched {when}',
  assistant_watches_never_matched: 'Not matched yet',
  assistant_watches_match_count: '{count} matches',
  assistant_watches_pause: 'Pause',
  assistant_watches_resume: 'Resume',
  assistant_watches_watch_again: 'Watch again',
  assistant_watches_pause_label: 'Pause “{title}”',
  assistant_watches_resume_label: 'Resume “{title}”',
  assistant_watches_delete_label: 'Delete “{title}”',
  assistant_watches_delete_title: 'Stop watching?',
  assistant_watches_delete_body: 'Persona will stop watching “{title}” right away. You can ask Persona in chat to watch it again anytime.',
  assistant_watches_delete_confirm: 'Delete',
  assistant_watches_deleted: 'Removed “{title}”',
  assistant_watches_delete_failed: "Couldn't delete “{title}”. Persona is still watching it.",
  assistant_watches_paused_toast: 'Paused “{title}”',
  assistant_watches_resumed_toast: 'Resumed “{title}”',
  assistant_watches_already_completed: 'This one-time watch has already triggered.',
  assistant_watches_forbidden_title: 'Needs full access',
  assistant_watches_forbidden_body: 'Only a device with full access can see and change what Persona is watching for you.',
  assistant_watches_unsupported_title: 'Not on this hub yet',
  assistant_watches_unsupported_body: "Update Persona on the hub machine to see and manage what it's watching for you here.",
  assistant_watches_match_from: 'From {value}',
  assistant_watches_match_keywords: 'Keywords: {value}',
  assistant_watches_match_mentions: 'Mentions {value}',
  assistant_watches_match_any: 'Any new update',
  assistant_watches_source_mail: 'Mail',
  assistant_watches_source_lark: 'Lark',
  assistant_watches_source_github: 'GitHub',
  assistant_watches_source_subscription: 'Subscription',
  agent_time_just_now: 'Just now',
  kb_minutes_ago: '{n}m ago',
  kb_yesterday: 'Yesterday',
  offline: 'Offline',
  failed: 'Failed'
};

globalThis.__w31aToasts = toasts;
globalThis.__w31aStrings = mockStrings;

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier.startsWith('@kit.') ||
      specifier.startsWith('@ohos.') ||
      specifier.endsWith('/design/Strings') ||
      specifier.endsWith('/ToastCenter') ||
      specifier.endsWith('/platform/HubTransport') ||
      specifier.endsWith('/platform/LocalStore') ||
      specifier.endsWith('/MutationStore')
    ) {
      return { url: 'w31a-mock://' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (/\.(?:ts|ets)$/.test(specifier)) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      const target = existsSync(new URL(base.href + '.ts')) ? base.href + '.ts' : base.href + '.ets';
      return { url: target, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w31a-mock://')) {
      const spec = url.slice('w31a-mock://'.length);
      if (spec.endsWith('/design/Strings')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const tr = (k) => (globalThis.__w31aStrings && globalThis.__w31aStrings[k]) || k;
            export const trError = (k) => (globalThis.__w31aStrings && globalThis.__w31aStrings[k]) || k;
          `
        };
      }
      if (spec.endsWith('/ToastCenter')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const toastCenter = {
              info(msg) { globalThis.__w31aToasts.push({ kind: 'info', msg }); },
              success(msg) { globalThis.__w31aToasts.push({ kind: 'success', msg }); },
              error(msg) { globalThis.__w31aToasts.push({ kind: 'error', msg }); }
            };
          `
        };
      }
      if (spec.endsWith('/platform/HubTransport')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export class HubTransport {}
            export class EndpointConfig {}
            export class HttpFailure extends Error {
              constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '') {
                super(code || 'request_failed');
                this.status = status;
                this.code = code || 'request_failed';
                this.userMessage = userMessage;
              }
            }
          `
        };
      }
      if (spec.endsWith('/platform/LocalStore')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export class LocalStore {}'
        };
      }
      if (spec.endsWith('/MutationStore')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } static forgetHub() {} }'
        };
      }
      if (spec === '@kit.ArkTS') {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const url = { URL: { parseURL: value => new URL(value) } };
            export const util = {
              TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
              TextDecoder: { create: () => ({ decodeToString: () => '' }) },
              generateRandomUUID: () => crypto.randomUUID()
            };
          `
        };
      }
      if (spec === '@kit.LocalizationKit') {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const i18n = {
              getSystemLanguage: () => globalThis.__w31aSysLang || 'en-US',
              System: { setAppPreferredLanguage() {} }
            };
          `
        };
      }
      return { format: 'module', shortCircuit: true, source: 'export default {};' };
    }
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned) };
    }
    return next(url, context);
  }
});

const watchesCore = await import('../entry/src/main/ets/core/AssistantWatches.ts');
const { setClientLanguage } = await import('../entry/src/main/ets/core/ClientLocale.ts');
const { AssistantWatchesModel } = await import('../entry/src/main/ets/models/AssistantWatchesModel.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { phoneSettingsRows, phoneSettingsSearchCatalog, phoneSettingsLink } = await import('../entry/src/main/ets/core/PhoneSettingsNavigation.ts');

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');
const tr = (k) => mockStrings[k] || k;

function makeFakeModel({ hubId = 'hub-1', manager = 'personal', rosterDefaultId = 'personal', connected = true, demo = false, callHandler } = {}) {
  const listeners = new Set();
  const repoCalls = [];
  const repo = {
    async call(path, method = 'GET', body = {}, op = '', admit, completedAsAck, acknowledged, emptyRequest, messageRequestBytes, extraHeaders) {
      repoCalls.push({ path, method, body, headers: extraHeaders ? { ...extraHeaders } : undefined });
      return callHandler(path, method, body, extraHeaders);
    }
  };
  let generation = 1;
  return {
    profile: { id: hubId, manager },
    rosterDefaultId,
    connected,
    demo,
    language: 'en-US',
    repo: () => repo,
    repoCalls,
    connectionGeneration: () => generation,
    bumpGeneration: () => { generation++; },
    scope: () => JSON.stringify([hubId, manager]),
    observeEvents(cb) {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    emit(type, payloadObj = {}) {
      const payload = JSON.stringify({ type, ...payloadObj });
      for (const cb of [...listeners]) cb(payload, type);
    }
  };
}

test('1. Pure-TS decoder: list + {"watch":...} + tolerant missing fields + zero-time + path builders', () => {
  assert.equal(watchesCore.assistantWatchesPath(), '/api/v1/assistant/watches');
  assert.equal(watchesCore.assistantWatchesPath({ status: 'active' }), '/api/v1/assistant/watches?status=active');
  assert.equal(watchesCore.assistantWatchesPath({ space: '' }), '/api/v1/assistant/watches?space=');
  assert.equal(
    watchesCore.assistantWatchesPath({ status: 'paused', space: 'travel' }),
    '/api/v1/assistant/watches?status=paused&space=travel'
  );
  assert.equal(watchesCore.assistantWatchPausePath('w/1?a#b'), '/api/v1/assistant/watches/w%2F1%3Fa%23b/pause');
  assert.equal(watchesCore.assistantWatchResumePath('w 2'), '/api/v1/assistant/watches/w%202/resume');
  assert.equal(watchesCore.assistantWatchDeletePath('w_3'), '/api/v1/assistant/watches/w_3');
  assert.deepEqual(watchesCore.assistantWatchesManagerHeaders('work'), { 'X-Persona-Manager': 'work' });
  assert.equal(watchesCore.assistantWatchesManagerHeaders('   '), undefined);

  const decoded = watchesCore.parseAssistantWatchesListResponse({
    watches: [
      {
        id: 'w-mail',
        title: 'Mail from Alice',
        source: 'mail',
        source_label: 'Mail · Inbox',
        senders: [' Alice ', ''],
        keywords: ['invoice'],
        match_summary: 'Mail · Inbox · From Alice · Keywords: invoice',
        on_match: 'notify',
        on_match_label: 'Notify me directly',
        one_shot: false,
        lifecycle_label: 'Always on until turned off',
        status: 'active',
        status_label: 'Watching',
        trigger_count: 3,
        last_triggered_at: '2026-12-04T17:00:00Z',
        external_ref: 'secret-ref-never-stored',
        bindings: [{ id: 'b-1' }],
        pre_filter: { raw: 'x' }
      },
      {
        id: 'w-minimal',
        title: 'Sparse watch',
        last_triggered_at: '0001-01-01T00:00:00Z'
      },
      {
        title: 'Missing id should be skipped'
      }
    ],
    counts: { active: 1, paused: 1, completed: 0, total: 2 }
  });

  assert.equal(decoded.watches.length, 2);
  assert.deepEqual(decoded.counts, { active: 1, paused: 1, completed: 0, total: 2 });
  const mail = decoded.watches[0];
  assert.equal(mail.id, 'w-mail');
  assert.deepEqual(mail.senders, ['Alice']);
  assert.equal('external_ref' in mail, false);
  assert.equal('bindings' in mail, false);
  assert.equal('pre_filter' in mail, false);

  const minimal = decoded.watches[1];
  assert.equal(minimal.id, 'w-minimal');
  assert.equal(minimal.status, 'active');
  assert.equal(minimal.on_match, 'notify');
  assert.equal(minimal.one_shot, false);
  assert.equal(minimal.trigger_count, 0);
  assert.equal(minimal.last_triggered_at, '');

  // Mutation response {"watch": ...}
  const mutated = watchesCore.parseAssistantWatchMutationResponse({
    watch: { id: 'w-mail', title: 'Mail from Alice', status: 'paused', status_label: 'Paused' }
  });
  assert.equal(mutated?.id, 'w-mail');
  assert.equal(mutated?.status, 'paused');
  assert.equal(watchesCore.parseAssistantWatchMutationResponse({}), null);

  // Recompute counts when server omits counts
  const fallbackCounts = watchesCore.parseAssistantWatchesListResponse({
    watches: [
      { id: 'a', status: 'active' },
      { id: 'b', status: 'active' },
      { id: 'c', status: 'paused' },
      { id: 'd', status: 'completed' }
    ]
  });
  assert.deepEqual(fallbackCounts.counts, { active: 2, paused: 1, completed: 1, total: 4 });
  assert.equal(watchesCore.formatWatchCountsLabel(fallbackCounts.counts, tr), '2 active · 1 paused');
});

test('2. Plain-language formatting never exposes internal IDs and formats fallback labels + timestamps', () => {
  const now = Date.parse('2026-12-04T19:30:00Z');
  const w1 = watchesCore.parseAssistantWatch({
    id: 'watch_internal_9988',
    title: 'Billing in team chat',
    source: 'lark',
    keywords: ['billing'],
    mentions: ['tony'],
    on_match: 'wake',
    instruction: 'Summarize who asked',
    one_shot: false,
    status: 'active',
    trigger_count: 4,
    last_triggered_at: '2026-12-04T19:20:00Z',
    space: 'finance',
    space_label: 'Finance'
  });
  const matchLine = watchesCore.formatWatchMatchLine(w1, tr);
  assert.equal(matchLine, 'Lark · Keywords: billing · Mentions @tony');
  assert.equal(watchesCore.formatWatchActionLabel(w1, tr), 'Ask Persona to read and follow up');
  assert.equal(watchesCore.formatWatchLifecycleLabel(w1, tr), 'Always on until turned off');
  assert.equal(watchesCore.formatWatchStatusLabel(w1, tr), 'Watching');
  assert.equal(watchesCore.formatWatchLastMatchedLine(w1, tr, now, 'en'), 'Last matched 10 minutes ago · 4 matches');
  assert.equal(matchLine.includes('watch_internal_9988'), false);
  assert.equal(matchLine.includes('finance'), false);

  const wNever = watchesCore.parseAssistantWatch({
    id: 'watch_sub_01',
    title: 'Travel feed',
    source: 'subscription',
    one_shot: true,
    status: 'completed',
    trigger_count: 1
  });
  assert.equal(watchesCore.formatWatchLastMatchedLine(wNever, tr, now, 'en'), 'Not matched yet');
  assert.equal(watchesCore.formatWatchLifecycleLabel(wNever, tr), 'Once');
  assert.equal(watchesCore.formatWatchStatusLabel(wNever, tr), 'Triggered');
  assert.equal(watchesCore.watchSwitchActionText(wNever, tr), 'Watch again');
});

test('3. Sticky X-Persona-Manager routing, optimistic pause/resume/re-arm/delete, and restart()', async () => {
  toasts.length = 0;
  let state = [
    { id: 'w1', title: 'Mail from Alice', source: 'mail', status: 'active', one_shot: false, trigger_count: 2 },
    { id: 'w2', title: 'Release PR', source: 'github', status: 'completed', one_shot: true, trigger_count: 1 },
    { id: 'w3', title: 'Travel feed', source: 'subscription', status: 'paused', one_shot: false, trigger_count: 0 }
  ];

  const model = makeFakeModel({
    manager: 'work',
    rosterDefaultId: 'personal',
    callHandler: async (path, method, _body, headers) => {
      if (path === '/api/v1/assistant/watches' && method === 'GET') {
        const mgr = headers?.['X-Persona-Manager'];
        if (mgr === 'personal') {
          return {
            watches: [{ id: 'p1', title: 'Personal mail', source: 'mail', status: 'active' }],
            counts: { active: 1, paused: 0, completed: 0, total: 1 }
          };
        }
        return {
          watches: state,
          counts: {
            active: state.filter((w) => w.status === 'active').length,
            paused: state.filter((w) => w.status === 'paused').length,
            completed: state.filter((w) => w.status === 'completed').length,
            total: state.length
          }
        };
      }
      if (path === '/api/v1/assistant/watches/w1/pause' && method === 'POST') {
        state = state.map((w) => (w.id === 'w1' ? { ...w, status: 'paused', status_label: 'Paused' } : w));
        return { watch: state.find((w) => w.id === 'w1') };
      }
      if (path === '/api/v1/assistant/watches/w2/resume' && method === 'POST') {
        state = state.map((w) => (w.id === 'w2' ? { ...w, status: 'active', status_label: 'Watching' } : w));
        return { watch: state.find((w) => w.id === 'w2') };
      }
      if (path === '/api/v1/assistant/watches/w3' && method === 'DELETE') {
        state = state.filter((w) => w.id !== 'w3');
        return {};
      }
      throw new Error('unexpected call: ' + method + ' ' + path);
    }
  });

  const vm = new AssistantWatchesModel();
  await vm.load(model);
  assert.equal(vm.stickyManager(), 'work');
  assert.deepEqual(model.repoCalls[0].headers, { 'X-Persona-Manager': 'work' });
  assert.equal(vm.watches.length, 3);
  assert.deepEqual(vm.counts, { active: 1, paused: 1, completed: 1, total: 3 });

  // Switch active assistant on model WITHOUT calling restart() yet: writes must STILL go to 'work'!
  model.profile.manager = 'personal';
  const okPause = await vm.setWatching(vm.watches[0], false);
  assert.equal(okPause, true);
  assert.equal(model.repoCalls[1].path, '/api/v1/assistant/watches/w1/pause');
  assert.equal(model.repoCalls[1].method, 'POST');
  assert.deepEqual(model.repoCalls[1].headers, { 'X-Persona-Manager': 'work' });
  assert.equal(vm.watches[0].status, 'paused');
  assert.deepEqual(vm.counts, { active: 0, paused: 2, completed: 1, total: 3 });

  // Re-arm completed one-shot watch via resume, still sticky to 'work'
  const okRearm = await vm.setWatching(vm.watches[1], true);
  assert.equal(okRearm, true);
  assert.equal(model.repoCalls[2].path, '/api/v1/assistant/watches/w2/resume');
  assert.deepEqual(model.repoCalls[2].headers, { 'X-Persona-Manager': 'work' });
  assert.equal(vm.watches[1].status, 'active');

  // Delete watch, still sticky to 'work'
  const okDel = await vm.deleteWatch(vm.watches[2]);
  assert.equal(okDel, true);
  assert.equal(model.repoCalls[3].path, '/api/v1/assistant/watches/w3');
  assert.equal(model.repoCalls[3].method, 'DELETE');
  assert.deepEqual(model.repoCalls[3].headers, { 'X-Persona-Manager': 'work' });
  assert.equal(vm.watches.length, 2);

  // Now restart() resets and loads the new assistant ('personal') from scratch
  await vm.restart(model);
  assert.equal(vm.stickyManager(), 'personal');
  assert.deepEqual(model.repoCalls[4].headers, { 'X-Persona-Manager': 'personal' });
  assert.equal(vm.watches.length, 1);
  assert.equal(vm.watches[0].id, 'p1');
  vm.dispose();
});

test('4. Rollback + reload on 409 watch_already_completed, rollback on failed DELETE, 403 forbidden, and 404 unsupported', async () => {
  toasts.length = 0;
  let serverStatus = 'active';
  const model = makeFakeModel({
    callHandler: async (path, method) => {
      if (path === '/api/v1/assistant/watches' && method === 'GET') {
        return {
          watches: [
            { id: 'w1', title: 'PR check', source: 'github', one_shot: true, status: serverStatus },
            { id: 'w2', title: 'Mail watch', source: 'mail', one_shot: false, status: 'paused' }
          ],
          counts: { active: serverStatus === 'active' ? 1 : 0, paused: 1, completed: serverStatus === 'completed' ? 1 : 0, total: 2 }
        };
      }
      if (path === '/api/v1/assistant/watches/w1/pause' && method === 'POST') {
        serverStatus = 'completed';
        const err = new Error('watch_already_completed');
        err.status = 409;
        err.code = 'watch_already_completed';
        throw err;
      }
      if (path === '/api/v1/assistant/watches/w2' && method === 'DELETE') {
        const err = new Error('unavailable');
        err.status = 503;
        err.code = 'unavailable';
        throw err;
      }
      throw new Error('unexpected');
    }
  });

  const vm = new AssistantWatchesModel();
  await vm.load(model);
  const revBefore = vm.toggleRevision;
  const paused = await vm.setWatching(vm.watches[0], false);
  assert.equal(paused, false);
  // Wait microtask for the triggered background reload() after 409
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(vm.toggleRevision > revBefore);
  assert.equal(vm.watches[0].status, 'completed');
  assert.ok(toasts.some((t) => t.kind === 'error' && t.msg === 'This one-time watch has already triggered.'));

  // Failed DELETE restores row at exact index
  const revBeforeDel = vm.toggleRevision;
  const deleted = await vm.deleteWatch(vm.watches[1]);
  assert.equal(deleted, false);
  assert.equal(vm.watches.length, 2);
  assert.equal(vm.watches[1].id, 'w2');
  assert.ok(vm.toggleRevision > revBeforeDel);
  assert.ok(toasts.some((t) => t.kind === 'error' && t.msg.includes('Mail watch')));

  // 403 forbidden
  const forbiddenModel = makeFakeModel({
    callHandler: async () => {
      const err = new Error('forbidden');
      err.status = 403;
      throw err;
    }
  });
  await vm.restart(forbiddenModel);
  assert.equal(vm.failureKind, 'forbidden');
  assert.equal(vm.watches, undefined);

  // 404 unsupported (older hub)
  const unsupportedModel = makeFakeModel({
    callHandler: async () => {
      const err = new Error('not_found');
      err.status = 404;
      throw err;
    }
  });
  await vm.restart(unsupportedModel);
  assert.equal(vm.failureKind, 'unsupported');
  assert.equal(vm.watches, undefined);
  vm.dispose();
});

test('5. WS assistant_watches filtering by manager and reload on hello reconnect', async () => {
  assert.equal(watchesCore.assistantWatchesEventMatchesManager('', 'work'), true);
  assert.equal(watchesCore.assistantWatchesEventMatchesManager('work', 'work'), true);
  assert.equal(watchesCore.assistantWatchesEventMatchesManager('personal', 'work'), false);
  assert.equal(watchesCore.assistantWatchesEventMatchesManager('', 'work', 'personal'), false);
  assert.equal(watchesCore.assistantWatchesEventMatchesManager('', 'personal', 'personal'), true);

  let loads = 0;
  const model = makeFakeModel({
    manager: 'work',
    rosterDefaultId: 'personal',
    callHandler: async (path, method) => {
      assert.equal(path, '/api/v1/assistant/watches');
      assert.equal(method, 'GET');
      loads++;
      return { watches: [], counts: { active: 0, paused: 0, completed: 0, total: 0 } };
    }
  });

  const vm = new AssistantWatchesModel();
  await vm.load(model);
  assert.equal(loads, 1);

  // Unrelated manager -> ignored
  model.emit('assistant_watches', { manager: 'personal' });
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(loads, 1);

  // Absent manager when default is 'personal' and bound is 'work' -> ignored
  model.emit('assistant_watches', {});
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(loads, 1);

  // Matching manager -> reloads
  model.emit('assistant_watches', { manager: 'work' });
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(loads, 2);

  // Reconnect hello -> reloads
  model.emit('hello', { hub_id: 'hub-1' });
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(loads, 3);
  vm.dispose();
});

test('6. DemoRepository /api/v1/assistant/watches* parity with watches_mock.py', async () => {
  const repo = new DemoRepository();

  const enList = await repo.call('/api/v1/assistant/watches', 'GET', {}, '', undefined, false, undefined, false, undefined, { 'Accept-Language': 'en' });
  assert.equal(enList.watches.length, 4);
  assert.deepEqual(enList.counts, { active: 2, paused: 1, completed: 1, total: 4 });
  assert.equal(enList.watches[0].status, 'active');
  assert.equal(enList.watches[2].status, 'paused');
  assert.equal(enList.watches[3].status, 'completed');

  const zhList = await repo.call('/api/v1/assistant/watches', 'GET', {}, '', undefined, false, undefined, false, undefined, { 'Accept-Language': 'zh-Hans' });
  assert.equal(zhList.watches[0].status_label, '正在盯');

  const jaList = await repo.call('/api/v1/assistant/watches', 'GET', {}, '', undefined, false, undefined, false, undefined, { 'Accept-Language': 'ja' });
  assert.equal(jaList.watches[0].status_label, '見守り中');

  // Filters
  const pausedOnly = await repo.call('/api/v1/assistant/watches?status=paused', 'GET');
  assert.equal(pausedOnly.watches.length, 1);
  assert.equal(pausedOnly.watches[0].id, 'watch_mock_feed');

  const spaceTravel = await repo.call('/api/v1/assistant/watches?space=travel', 'GET');
  assert.equal(spaceTravel.watches.length, 1);
  assert.equal(spaceTravel.watches[0].space, 'travel');

  const noSpace = await repo.call('/api/v1/assistant/watches?space=', 'GET');
  assert.equal(noSpace.watches.length, 3);

  // Pause mail watch
  const pausedMail = await repo.call('/api/v1/assistant/watches/watch_mock_mail/pause', 'POST', {});
  assert.equal(pausedMail.watch.status, 'paused');

  // Pausing completed one-shot watch -> 409 watch_already_completed
  await assert.rejects(
    () => repo.call('/api/v1/assistant/watches/watch_mock_pr/pause', 'POST', {}),
    (err) => err.status === 409 && err.code === 'watch_already_completed'
  );

  // Re-arm completed one-shot watch via resume
  const rearmed = await repo.call('/api/v1/assistant/watches/watch_mock_pr/resume', 'POST', {});
  assert.equal(rearmed.watch.status, 'active');

  // Delete feed watch + 404 after deletion
  await repo.call('/api/v1/assistant/watches/watch_mock_feed', 'DELETE');
  await assert.rejects(
    () => repo.call('/api/v1/assistant/watches/watch_mock_feed', 'DELETE'),
    (err) => err.status === 404 && err.code === 'watch_not_found'
  );

  // Wrong X-Persona-Manager -> 403
  await assert.rejects(
    () => repo.call('/api/v1/assistant/watches', 'GET', {}, '', undefined, false, undefined, false, undefined, { 'X-Persona-Manager': 'other' }),
    (err) => err.status === 403 && err.code === 'manager_mismatch'
  );
});

test('7. Placements, ClientModel WS hook, and 4-locale assistant_watches.json parity', () => {
  // PhoneSettingsNavigation placements
  const advancedAssistant = phoneSettingsRows(true, 'assistant', true);
  assert.ok(advancedAssistant.includes('assistant_watches'));
  assert.equal(
    advancedAssistant.indexOf('assistant_watches'),
    advancedAssistant.indexOf('standing_authorizations') + 1
  );
  assert.ok(phoneSettingsSearchCatalog.includes('assistant_watches'));
  assert.equal(phoneSettingsLink('assistant_watches'), 'assistant_watches');

  // Component placements
  const dirSrc = readEts('components/SettingsDirectory.ets');
  assert.match(dirSrc, /case 'assistant_watches':/);
  assert.match(dirSrc, /id === 'assistant_watches'/);

  const settingsPageSrc = readEts('components/SettingsPage.ets');
  assert.match(settingsPageSrc, /AssistantWatchesPage/);
  assert.match(settingsPageSrc, /schedules\.watches/);
  assert.match(settingsPageSrc, /this\.onOpen\('assistant_watches'\)/);
  assert.match(settingsPageSrc, /this\.page === 'assistant_watches'/);

  const indexSrc = readEts('pages/Index.ets');
  const routeStateSrc = readEts('core/ShellRouteState.ts');
  assert.match(indexSrc, /AssistantWatchesPage/);
  assert.match(indexSrc, /this\.phoneSettingsPage==='assistant_watches'/);
  assert.match(readEts('models/ShellRoutes.ets'), /resolveSettingsLabelKey\(/);
  assert.match(routeStateSrc, /page === 'assistant_watches'/);

  const clientModelSrc = readEts('models/ClientModel.ets');
  assert.match(clientModelSrc, /assistantWatchesRevision/);
  assert.match(readEts('models/ClientConnectionController.ets'), /type === 'assistant_watches'/);

  // 4-locale assistant_watches.json verification
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const stringJsonKeys = new Set(
    JSON.parse(readFileSync(new URL('base/element/string.json', resRoot), 'utf8')).string.map((e) => e.name)
  );
  const byLocale = {};
  for (const loc of locales) {
    const data = JSON.parse(readFileSync(new URL(`${loc}/element/assistant_watches.json`, resRoot), 'utf8'));
    assert.ok(Array.isArray(data.string));
    const names = data.string.map((e) => e.name);
    assert.equal(new Set(names).size, names.length, `${loc} has duplicate keys`);
    for (const entry of data.string) {
      assert.ok(entry.value.trim().length > 0, `${loc}:${entry.name} empty`);
      assert.equal(stringJsonKeys.has(entry.name), false, `${entry.name} collides with string.json`);
    }
    byLocale[loc] = new Map(data.string.map((e) => [e.name, e.value]));
  }
  const baseKeys = [...byLocale.base.keys()].sort();
  for (const loc of ['en_US', 'zh_CN', 'ja_JP']) {
    assert.deepEqual([...byLocale[loc].keys()].sort(), baseKeys, `${loc} keys differ from base`);
  }
  assert.equal(byLocale.base.get('assistant_watches_title'), 'Watching for you');
  assert.equal(byLocale.zh_CN.get('assistant_watches_title'), '正在帮你盯的事');
  assert.equal(byLocale.ja_JP.get('assistant_watches_title'), '見守っていること');
  assert.equal(byLocale.base.get('assistant_watches_already_completed'), 'This one-time watch has already triggered.');
  assert.equal(byLocale.base.get('assistant_watches_watch_again_label'), 'Watch “{title}” again');
  assert.equal(byLocale.zh_CN.get('assistant_watches_watch_again_label'), '再次盯住「{title}」');
  assert.equal(byLocale.ja_JP.get('assistant_watches_watch_again_label'), '「{title}」をもう一度見守る');
});

test('8. Regressions: stale in-flight GET discarded across setWatching/deleteWatch, Demo locale fallback, ClientModel filter, and Page invariants', async () => {
  // 8a. Stale in-flight GET started before setWatching() / deleteWatch() must be discarded upon arrival
  let resolveStaleGet;
  let getCallCount = 0;
  const raceModel = makeFakeModel({
    callHandler: async (path, method) => {
      if (path === '/api/v1/assistant/watches' && method === 'GET') {
        getCallCount++;
        if (getCallCount === 1) {
          return {
            watches: [
              { id: 'w1', title: 'Mail', source: 'mail', status: 'active' },
              { id: 'w2', title: 'Feed', source: 'subscription', status: 'paused' }
            ],
            counts: { active: 1, paused: 1, completed: 0, total: 2 }
          };
        }
        return new Promise((resolve) => { resolveStaleGet = resolve; });
      }
      if (path === '/api/v1/assistant/watches/w1/pause' && method === 'POST') {
        return { watch: { id: 'w1', title: 'Mail', source: 'mail', status: 'paused', status_label: 'Paused' } };
      }
      if (path === '/api/v1/assistant/watches/w2' && method === 'DELETE') {
        return {};
      }
      throw new Error('unexpected ' + method + ' ' + path);
    }
  });

  const vm = new AssistantWatchesModel();
  await vm.load(raceModel);
  assert.equal(vm.watches.length, 2);

  // Start an overlapping background GET before mutating
  const staleGetPromise = vm.load(raceModel, undefined, true);
  assert.equal(typeof resolveStaleGet, 'function');

  // Mutate via setWatching -> increments readSeq so stale GET is invalidated
  const toggled = await vm.setWatching(vm.watches[0], false);
  assert.equal(toggled, true);
  assert.equal(vm.watches[0].status, 'paused');

  // Stale GET resolves with old active w1 -> must NOT overwrite paused w1
  resolveStaleGet({
    watches: [
      { id: 'w1', title: 'Mail', source: 'mail', status: 'active', status_label: 'Watching' },
      { id: 'w2', title: 'Feed', source: 'subscription', status: 'paused' }
    ],
    counts: { active: 1, paused: 1, completed: 0, total: 2 }
  });
  await staleGetPromise;
  assert.equal(vm.watches[0].status, 'paused');

  // Start another stale GET before deleteWatch
  const staleGet2 = vm.load(raceModel, undefined, true);
  const removed = await vm.deleteWatch(vm.watches[1]);
  assert.equal(removed, true);
  assert.equal(vm.watches.length, 1);

  // Stale GET resolves with deleted w2 -> must NOT resurrect w2
  resolveStaleGet({
    watches: [
      { id: 'w1', title: 'Mail', source: 'mail', status: 'paused' },
      { id: 'w2', title: 'Feed', source: 'subscription', status: 'paused' }
    ],
    counts: { active: 0, paused: 2, completed: 0, total: 2 }
  });
  await staleGet2;
  assert.equal(vm.watches.length, 1);
  assert.equal(vm.watches[0].id, 'w1');
  vm.dispose();

  // 8b. Demo mode Accept-Language forwarding & DemoRepository clientLocale fallback
  const demoRepo = new DemoRepository();
  setClientLanguage('zh-CN');
  try {
    const zhFallback = await demoRepo.call('/api/v1/assistant/watches', 'GET');
    assert.equal(zhFallback.watches[0].status_label, '正在盯');
    setClientLanguage('ja-JP');
    const jaFallback = await demoRepo.call('/api/v1/assistant/watches', 'GET');
    assert.equal(jaFallback.watches[0].status_label, '見守り中');
  } finally {
    setClientLanguage('default');
  }

  const demoModel = makeFakeModel({
    hubId: 'demo',
    manager: 'demo',
    rosterDefaultId: 'demo',
    demo: true,
    callHandler: async (path, method, body, headers) => demoRepo.call(path, method, body, '', undefined, false, undefined, false, undefined, headers)
  });
  demoModel.language = 'ja-JP';
  const demoVm = new AssistantWatchesModel();
  await demoVm.load(demoModel);
  assert.equal(demoModel.repoCalls[0].headers?.['Accept-Language'], 'ja');
  assert.equal(demoVm.watches[0].status_label, '見守り中');
  demoVm.dispose();

  // 8c. ClientModel WS assistant_watches filter uses assistantWatchesEventMatchesManager(eventManager, profile.manager, rosterDefaultId)
  const connectionSrc = readEts('models/ClientConnectionController.ets');
  assert.match(connectionSrc, /assistantWatchesEventMatchesManager\(eventManager,\s*this\.model\.profile\.manager,\s*this\.model\.rosterDefaultId\)/);

  // 8d. AssistantWatchesPage invariants (watchRowKey completeness, || confirmDelete guard, watch_again_label, title fallback, last-matched lineHeight)
  const pageSrc = readEts('components/AssistantWatchesPage.ets');
  assert.match(pageSrc, /private watchRowKey\(watch: HarmonyAssistantWatch\): string/);
  assert.match(pageSrc, /this\.watchesModel\.isBusy\(watch\.id\)/);
  assert.match(pageSrc, /watch\.senders\.join\(/);
  assert.match(pageSrc, /watch\.keywords\.join\(/);
  assert.match(pageSrc, /watch\.mentions\.join\(/);
  assert.match(pageSrc, /\(watch: HarmonyAssistantWatch\) => this\.watchRowKey\(watch\)/);
  assert.match(pageSrc, /this\.watchesModel\.stickyManager\(\)\s*!==\s*stickyManager\s*\|\|\s*this\.scopeKeyOf\(this\.model\)\s*!==\s*scopeKey/);
  assert.match(pageSrc, /assistant_watches_watch_again_label/);
  assert.match(pageSrc, /private watchDisplayTitle\(watch: HarmonyAssistantWatch\): string/);
  assert.match(pageSrc, /formatWatchLastMatchedLine[\s\S]*?\.lineHeight\(Tokens\.typeLineHeightVp\('caption'/);
});
