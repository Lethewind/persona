import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Run the production extension classes. Only the system services and storage boundaries are fakes.
const sdk = globalThis.wave107 = {
  files: new Map(), prefs: new Map(), version: 20, writes: 0, failFlush: false,
  push: { receiveMessage() {}, on(_, __, listener) { this.rotate = listener; }, off() {} },
  work: {
    NetworkType: { NETWORK_TYPE_ANY: 1, NETWORK_TYPE_WIFI: 2 }, ChargingType: { CHARGING_PLUGGED_ANY: 0 },
    BatteryStatus: { BATTERY_STATUS_OKAY: 1 }, StorageRequest: { STORAGE_LEVEL_OKAY: 1 },
    async obtainAllWorks() { return this.jobs; },
    startWork(job) { this.starts++; this.jobs.push(job); },
    stopWork(job) { this.stops++; this.jobs = this.jobs.filter(j => j.workId !== job.workId); }
  },
  widgets: { async get() { return ''; } },
  health: {
    samplePointHelper: { dailyActivities: { DATA_TYPE: { id: 1 } } }, exerciseSequenceHelper: { DATA_TYPE: { id: 2 } },
    async init() {}, async getAuthorizations() { this.checks++; return { readDataTypes: this.granted }; },
    async requestAuthorizations() { this.prompts++; return {}; },
    async readData(req) { this.reads++; return this.read(req); }
  }
};
globalThis.canIUse = () => true;
const mocks = new Map([
  ['@kit.PushKit', 'export const pushService = s.push; export class RemoteNotificationExtensionAbility {}'],
  ['@kit.AbilityKit', `export const common = {}, bundleManager = {
    BundleFlag: {}, getBundleInfoForSelfSync: () => ({versionCode: s.version})
  };`],
  ['@kit.BackgroundTasksKit', 'export const workScheduler = s.work; export class WorkSchedulerExtensionAbility {}'],
  ['@kit.FormKit', 'export const formBindingData = {}, formProvider = {};'],
  ['@kit.HealthServiceKit', 'export const healthStore = s.health;'],
  ['@kit.PerformanceAnalysisKit', 'export const hilog = { info() {} };'],
  ['@kit.ArkTS', 'export const util = { TextEncoder: class { encodeInto(text) { return Buffer.from(text); } } };'],
  ['@kit.CoreFileKit', `export class BackupExtensionAbility {}
    export const fileIo = {
      OpenMode: {}, accessSync: path => s.files.has(path), unlinkSync: path => s.files.delete(path),
      openSync(path) { s.files.set(path, ''); return {fd:path}; },
      writeSync(path, data) { s.files.set(path, Buffer.from(data).toString()); return data.byteLength; },
      fsyncSync() {}, closeSync() {}, renameSync(src, dst) { s.files.set(dst, s.files.get(src)); s.files.delete(src); },
      statSync: path => ({size: Buffer.byteLength(s.files.get(path)) + (s.shortRead ? 1 : 0)}),
      readTextSync: path => s.files.get(path)
    };`],
  ['@kit.ArkData', `export const preferences = { async getPreferences(_, name) {
    if (!s.prefs.has(name)) s.prefs.set(name, new Map());
    const values = s.prefs.get(name);
    return {
      getAllSync() { if (s.failRead === name) throw Error('read failed'); return Object.fromEntries(values); },
      async getAll() { if (s.failRead === name) throw Error('read failed'); return Object.fromEntries(values); },
      async get(key, fallback) { return values.get(key) ?? fallback; },
      putSync(key, value) { s.writes++; values.set(key, value); s.onPut?.(name, key, value); },
      async put(key, value) { s.writes++; values.set(key, value); s.onPut?.(name, key, value); },
      async delete(key) { if (s.ignoreDelete !== name) values.delete(key); },
      async flush() {
        if (s.failFlush) throw Error('storage unavailable');
        s.flushStore?.(name, Object.fromEntries(values));
      }
    };
  }};`],
  ['WidgetSharedStore', 'export const widgetSharedStore = s.widgets;'],
  ['LocalStore', 'export class LocalStore { async open() { s.opens++; } async keys() { return []; } async close() {} }']
]);
registerHooks({
  resolve(specifier, ctx, next) {
    const key = specifier.split('/').at(-1);
    if (mocks.has(key)) return { url: 'w107:' + key, shortCircuit: true };
    if (specifier.startsWith('.')) return resolveArkTSImport(specifier, ctx.parentURL);
    return next(specifier, ctx);
  },
  load(url, ctx, next) {
    if (url.startsWith('w107:')) return { format: 'module', shortCircuit: true,
      source: 'const s = globalThis.wave107;\n' + mocks.get(url.slice(5)) };
    if (url.endsWith('.ets')) {
      const raw = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, ctx);
  }
});
const backup = await import('../entry/src/main/ets/core/BackupMigrationPolicy.ts');
const { default: Backup } = await import('../entry/src/main/ets/entrybackupability/EntryBackupAbility.ets');
const push = await import('../entry/src/main/ets/core/PushNotificationPolicy.ts');
const { buildPushKitDiagnosticsSnapshot, maskPushKitToken } = await import('../entry/src/main/ets/core/PushKitDiagnostics.ts');
const { NativePushKit } = await import('../entry/src/main/ets/platform/NativePushKit.ets');
const { default: Remote } = await import('../entry/src/main/ets/push/PersonaRemoteNotificationAbility.ets');
const work = await import('../entry/src/main/ets/core/WorkSchedulerPolicy.ts');
const { NativeWorkSchedulerController } = await import('../entry/src/main/ets/platform/NativeWorkScheduler.ets');
const { default: Scheduler } = await import('../entry/src/main/ets/workscheduler/PersonaWorkSchedulerAbility.ets');
const health = await import('../entry/src/main/ets/core/HealthKitBridge.ts');
const { nativeHealthSync: sync } = await import('../entry/src/main/ets/platform/NativeHealthSync.ets');
const turn = () => new Promise(resolve => setImmediate(resolve));

const filesDir = '/data/storage/el2/base/files';
const manifest = filesDir + '/' + backup.BACKUP_MANIFEST_FILENAME;
const staging = '/sandbox/staging/restore' + manifest;
function backupFixture() {
  sdk.files.clear(); sdk.prefs.clear(); sdk.writes = 0; sdk.version = 20;
  const ability = new Backup();
  ability.context = { backupDir: '/sandbox/staging/', getApplicationContext: () => ({ filesDir }) };
  return ability;
}
const encoded = stores => JSON.stringify({ version: 1, createdAtMs: 100, appVersionCode: 10, stores });

test('OS backup selects only the sanitized manifest; both callbacks round-trip settings once across an upgrade', async () => {
  const profile = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/profile/backup_config.json', import.meta.url)));
  assert.deepEqual(profile.includes, [manifest]);
  assert.equal(profile.fullBackupOnly, true);
  const ability = backupFixture();
  const safe = {
    persona_phone_text_size: { choice: 'small' }, persona_inbox: { grouping: 'time' },
    persona_live_screen: { 'screen.scroll.speed': 'faster' }, persona_hand_preference: { hand_mode: 'left' },
    persona_dictation: { choice: 'auto', lastLocale: 'ja-JP' }, persona_meeting_audio: { echo_with_speaker: false },
    persona_phone_alarms: { asked: true }, persona_orchestration_notice: { 'model_led_retired.seen': true }
  };
  for (const [key, values] of Object.entries(safe)) sdk.prefs.set(key, new Map(Object.entries(values)));
  sdk.prefs.set('hub_credentials', new Map([['auth', 'opaque-value']]));
  sdk.prefs.get('persona_dictation').set('transcript', 'private text');
  await ability.onBackup();
  const text = sdk.files.get(manifest);
  assert.deepEqual(JSON.parse(text).stores, safe);
  assert.equal(sdk.files.size, 1);
  sdk.files.set(staging, text); sdk.prefs.clear(); sdk.version++;
  sdk.prefs.set('persona_dictation', new Map([['local_only', true]]));
  await Promise.all([ability.onRestore({ code: 20 }), ability.onRestoreEx({ code: 20 }, '')]);
  assert.equal(sdk.writes, 9);
  assert.equal(JSON.parse(await ability.onRestoreEx({ code: 20 }, ''))[0].errorCode, '0');
  assert.equal(sdk.writes, 9);
  assert.equal(sdk.prefs.get('persona_dictation').get('local_only'), true);
  for (const [store, values] of Object.entries(safe)) {
    for (const [key, value] of Object.entries(values)) assert.equal(sdk.prefs.get(store).get(key), value);
  }
});

test('export and legacy restore accept finite setting domains, not opaque credentials or media in safe keys', () => {
  const input = {
    persona_dictation: { choice: 'opaquevalue', lastLocale: 'private text', audioCache: 'audio', sshKey: 'private' },
    persona_inbox: { grouping: 'source', authToken: 'private', transcript: 'private' },
    persona_meeting_audio: { echo_with_speaker: 'false' }, persona_live_screen: { 'screen.scroll.speed': 8 },
    persona_hand_preference: { hand_mode: '-----BEGIN OPENSSH PRIVATE KEY-----' },
    persona_phone_text_size: { choice: 'Bearer example-not-a-credential' },
    persona_health_kit_sync: { choice: 'large' }, credentials: { password: 'private' }
  };
  const expected = { persona_inbox: { grouping: 'source' } };
  const result = backup.sanitizeBackupManifestForExport(input, 100, 10);
  assert.deepEqual(JSON.parse(result.json).stores, expected);
  assert.deepEqual(backup.parseAndValidateBackupManifestForRestore(encoded(input), 20).entries, expected);
});

test('bad metadata, short reads and downgrades never touch live preferences; a failed flush can be retried', async () => {
  const ability = backupFixture();
  const existing = new Map([['choice', 'keyboard']]);
  sdk.prefs.set('persona_dictation', existing);
  const good = encoded({ persona_dictation: { choice: 'auto', lastLocale: 'en-US' } });
  const restore = async (raw, code = 10) => {
    sdk.files.set(staging, raw);
    return JSON.parse(await ability.onRestoreEx({ code }, ''))[0].errorCode;
  };
  for (const raw of ['', 'null', good.slice(0, -1), 'x'.repeat(65537), ...[
    { version: 2 }, { version: 0 }, { appVersionCode: 0 }, { appVersionCode: 21 }, { createdAtMs: -1 },
    { createdAtMs: Date.now() + 10 * 86400000 }, { stores: [] }
  ].map(fields => JSON.stringify({ ...JSON.parse(good), ...fields }))]) assert.equal(await restore(raw), '-1');
  for (const code of [0, 9, 21, NaN, '10']) assert.equal(await restore(good, code), '-1');
  sdk.shortRead = true;
  assert.equal(await restore(good), '-1');
  sdk.shortRead = false;
  assert.equal(sdk.writes, 0);
  sdk.failFlush = true;
  assert.equal(await restore(good), '-1');
  assert.deepEqual(Object.fromEntries(existing), { choice: 'keyboard' });
  sdk.failFlush = false;
  assert.equal(await restore(good), '0');
  assert.deepEqual(Object.fromEntries(existing), { choice: 'auto', lastLocale: 'en-US' });
});

test('backup snapshots every target first and durably undoes an earlier flush when a later store fails', async t => {
  const ability = backupFixture();
  t.after(() => { sdk.failRead = sdk.flushStore = undefined; });
  const first = 'persona_dictation', last = 'persona_inbox';
  const prior = { choice: 'keyboard', local_only: true };
  sdk.prefs.set(first, new Map(Object.entries(prior)));
  sdk.files.set(staging, encoded({ [first]: { choice: 'auto', lastLocale: 'en-US' }, [last]: { grouping: 'time' } }));
  const restore = async () => JSON.parse(await ability.onRestoreEx({ code: 10 }, ''))[0];
  sdk.failRead = last;
  assert.equal((await restore()).errorCode, '-1');
  assert.equal(sdk.writes, 0);
  sdk.failRead = undefined;
  const disk = {}, flushes = [];
  sdk.flushStore = (name, values) => {
    flushes.push(name);
    disk[name] = values;
    if (flushes.length === 2) throw Error('second flush failed after writing');
  };
  assert.equal((await restore()).errorInfo, 'restore_failed');
  assert.deepEqual(flushes, [first, last, last, first]);
  assert.deepEqual(disk, { [first]: prior, [last]: {} });
  assert.equal((await restore()).errorCode, '0');
  assert.equal(disk[first].choice, 'auto');
  assert.equal(disk[last].grouping, 'time');
});

test('restore rolls back only its own writes when an earlier flush races a later preference edit', async t => {
  const ability = backupFixture();
  t.after(() => { sdk.flushStore = undefined; });
  const first = 'persona_inbox', last = 'persona_dictation';
  sdk.prefs.set(first, new Map([['grouping', 'source']]));
  sdk.prefs.set(last, new Map([['lastLocale', 'en-US']]));
  sdk.files.set(staging, encoded({ [first]: { grouping: 'time' }, [last]: { choice: 'auto', lastLocale: 'ja-JP' } }));
  const flushes = [];
  sdk.flushStore = (name, values) => {
    flushes.push([name, values]);
    if (flushes.length === 1) sdk.prefs.get(last).set('lastLocale', 'zh-CN');
  };
  const result = JSON.parse(await ability.onRestoreEx({ code: 10 }, ''))[0];
  assert.equal(result.errorCode, '-1');
  assert.equal(result.errorInfo, 'restore_conflict');
  assert.deepEqual(flushes, [[first, { grouping: 'time' }], [first, { grouping: 'source' }]]);
  assert.equal(sdk.writes, 2);
  assert.deepEqual(Object.fromEntries(sdk.prefs.get(last)), { lastLocale: 'zh-CN' });
});

test('restore compares and applies every key in a store atomically without yielding to an intervening edit', async t => {
  const ability = backupFixture();
  t.after(() => { sdk.onPut = undefined; });
  const storeName = 'persona_dictation';
  sdk.prefs.set(storeName, new Map([['choice', 'manual'], ['lastLocale', 'en-US']]));
  sdk.files.set(staging, encoded({ [storeName]: { choice: 'auto', lastLocale: 'ja-JP' } }));
  let scheduledRan = false;
  sdk.onPut = (name, key) => {
    if (name === storeName && key === 'choice') {
      // Any queued microtask writer cannot interleave between putSync calls in the same store.
      queueMicrotask(() => { scheduledRan = true; sdk.prefs.get(storeName).set('lastLocale', 'zh-CN'); });
    }
  };
  const result = JSON.parse(await ability.onRestoreEx({ code: 10 }, ''))[0];
  assert.equal(result.errorCode, '0');
  assert.equal(scheduledRan, true);
  // The queued edit ran strictly AFTER restore's synchronous putSync batch completed (never overwritten by restore!).
  assert.deepEqual(Object.fromEntries(sdk.prefs.get(storeName)), { choice: 'auto', lastLocale: 'zh-CN' });
});

test('backup reports unverified or unflushed undo, continues rollback and flushes a cached retry', async t => {
  t.after(() => { sdk.ignoreDelete = sdk.flushStore = undefined; });
  const first = 'persona_phone_text_size', last = 'persona_inbox';
  for (const lostDelete of [false, true]) {
    const ability = backupFixture();
    sdk.files.set(staging, encoded({ [first]: { choice: 'large' }, [last]: { grouping: 'time' } }));
    sdk.ignoreDelete = lostDelete ? last : undefined;
    const flushes = [];
    sdk.flushStore = name => {
      flushes.push(name);
      if (flushes.length === 2 || (!lostDelete && flushes.length === 3)) throw Error('flush failed');
    };
    const restore = async () => JSON.parse(await ability.onRestoreEx({ code: 10 }, ''))[0];
    assert.equal((await restore()).errorInfo, 'restore_rollback_failed');
    assert.deepEqual(flushes, [first, last, last, first]);
    assert.equal(sdk.prefs.get(first).size, 0);
    assert.equal((await restore()).errorCode, '0');
    assert.deepEqual(flushes.slice(4), [first, last]);
  }
});

test('PushKit shares refresh storms and bounds exponential retries even across repeated refreshes', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const pk = new NativePushKit();
  t.after(() => pk.shutdown());
  let reads = 0, attempts = 0;
  sdk.push.getToken = async () => { reads++; return 'device-1'; };
  const register = async () => { if (++attempts % 2) throw Error('offline'); return false; };
  await Promise.all([pk.initialize({}, { registerToken: register }), ...Array.from({ length: 50 }, () => pk.refreshToken())]);
  assert.equal(reads, 1);
  assert.equal(attempts, 1);
  for (let i = 0; i < push.PUSH_TOKEN_MAX_RETRIES; i++) {
    const min = 500 * 2 ** i;
    assert.equal(push.pushTokenRetryDelayMs(i, 0), min);
    assert.equal(push.pushTokenRetryDelayMs(i, 1), min * 2);
    t.mock.timers.tick(min - 1); await turn();
    await pk.refreshToken();
    assert.equal(attempts, i + 1);
    t.mock.timers.tick(min + 1); await turn();
    assert.equal(attempts, i + 2);
  }
  assert.equal(push.pushTokenRetryDelayMs(push.PUSH_TOKEN_MAX_RETRIES), 0);
  const getToken = sdk.push.getToken;
  sdk.push.getToken = async () => { throw Object.assign(Error('offline'), { code: 1000900011 }); };
  assert.equal(await pk.refreshToken(), false);
  sdk.push.getToken = getToken;
  await pk.refreshToken(); t.mock.timers.tick(60000); await turn();
  assert.equal(attempts, push.PUSH_TOKEN_MAX_RETRIES + 1);
});

test('token rotation rebinds each Hub once and forget fences late acknowledgements and retries', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const pk = new NativePushKit();
  t.after(() => pk.shutdown());
  sdk.push.getToken = async () => 'old';
  await pk.initialize({});
  const a = [], b = [], gate = Promise.withResolvers();
  const first = pk.registerWithHub(async token => { a.push(token); return token === 'old' ? gate.promise : true; }, 'one');
  await pk.registerWithHub(async token => { b.push(token); return false; }, 'two');
  sdk.push.rotate('new'); sdk.push.rotate('new'); await turn();
  pk.forgetHub('two'); gate.resolve(false); await first;
  t.mock.timers.tick(60000); await turn();
  assert.equal(pk.isRegisteredForHub('one'), true);
  assert.equal(pk.isRegisteredForHub('two'), false);
  assert.deepEqual(a, ['old', 'new']); assert.deepEqual(b, ['old', 'new']);
});

test('Hub writes settle in order across rotation, rebinding and forget while another Hub stays independent', async t => {
  for (const rebind of ['rotate', 'replace', 'forget']) {
    const pk = new NativePushKit();
    t.after(() => pk.shutdown());
    const gate = Promise.withResolvers(), started = Promise.withResolvers();
    const sent = [], committed = [], other = [];
    sdk.push.getToken = async () => 'first';
    await pk.initialize({});
    const write = async token => {
      sent.push(token);
      if (token === 'first') { started.resolve(); await gate.promise; }
      committed.push(token);
      return true;
    };
    const old = pk.registerWithHub(write, 'slow');
    await started.promise;
    await pk.registerWithHub(async token => { other.push(token); return true; }, 'fast');
    sdk.push.rotate('second');
    await turn();
    sdk.push.rotate('last');
    if (rebind === 'forget') pk.forgetHub('slow');
    const latest = pk.registerWithHub(rebind === 'rotate' ? write : token => write(token), 'slow');
    await turn();
    assert.deepEqual(sent, ['first']);
    assert.deepEqual(other, ['first', 'second', 'last']);
    assert.equal(pk.isRegisteredForHub('slow'), false);
    gate.resolve();
    assert.equal(await old, false);
    assert.equal(await latest, true);
    assert.deepEqual(committed, ['first', 'last']);
    assert.equal(pk.isRegisteredForHub('slow'), true);
  }
});

test('inspection during a pending SDK refresh cannot invalidate its read or reset Hub bindings', async t => {
  const pk = new NativePushKit(), gate = Promise.withResolvers(), writes = [];
  t.after(() => pk.shutdown());
  sdk.push.getToken = async () => 'before';
  await pk.initialize({}, { registerToken: async token => { writes.push(token); return true; } });
  sdk.push.getToken = () => gate.promise;
  const pending = pk.refreshToken();
  const slow = Promise.withResolvers();
  sdk.push.getToken = () => slow.promise;
  const older = pk.inspectToken();
  sdk.push.getToken = async () => 'observed';
  const newer = await pk.inspectToken();
  assert.equal(newer.registered, false);
  slow.resolve('stale');
  assert.deepEqual(await older, newer);
  assert.equal(pk.getTokenForCopy(), 'observed');
  assert.equal(pk.refreshToken(), pending);
  assert.equal(pk.isRegisteredForHub(''), true);
  assert.equal(pk.token, 'before');
  gate.resolve('after');
  assert.equal(await pending, true);
  assert.deepEqual(writes, ['before', 'after']);
  assert.equal(pk.getTokenForCopy(), 'after');
  assert.equal(pk.diagnosticsSnapshot().registered, true);
});

test('diagnostics expose no identifying data for token-shaped names or device tokens', () => {
  for (const token of ['1234567890', 'Alice_Smith1984', 'Alice-Smith-1984', 'abc123', 'A1B2C3MNO9W9X0', '1234567890123456']) {
    assert.equal(maskPushKitToken(token), '[redacted]');
    assert.deepEqual(buildPushKitDiagnosticsSnapshot({ token, registered: true }), {
      status: 'registered', registered: true, hasToken: true, maskedToken: '[redacted]',
      tokenLength: token.length, lastCheckedAtMs: 0, messageCount: 0
    });
  }
});

test('push payload and remote route records use explicitly typed ArkTS literals', () => {
  for (const [file, name] of [['platform/NativePushKit', 'parsed'], ['push/PersonaRemoteNotificationAbility', 'params']]) {
    const source = readFileSync(new URL(`../entry/src/main/ets/${file}.ets`, import.meta.url), 'utf8');
    assert.ok(source.includes(`${name}: Record<string, Object> = {};`));
  }
});

test('diagnostics do not echo tokens, contact details, status text or unexpected properties; remote replay is silent', async () => {
  for (const token of ['A1B2C3MNO9W9X0', 'me@example.com', '+15550100123', '1234567890', 'Ada Example', 'ab...34']) {
    const snap = buildPushKitDiagnosticsSnapshot({ token, registered: false, status: 'me@example.com', extra: token });
    assert.ok(!JSON.stringify(snap).includes(token));
    assert.ok(!JSON.stringify(snap).includes('me@example.com'));
    assert.equal(snap.maskedToken, '[redacted]');
  }
  const remote = new Remote();
  const msg = { data: JSON.stringify({ message_id: 'notice-1', title: 'Update', body: 'Done' }) };
  assert.ok((await remote.onReceiveMessage(msg)).title);
  assert.deepEqual(await remote.onReceiveMessage(msg), {});
});

const job = { workId: work.WIDGET_REFRESH_WORK_ID, abilityName: work.WORK_SCHEDULER_ABILITY_NAME, bundleName: 'example.app' };
test('scheduler refuses foreign persisted IDs, coalesces duplicate jobs and applies native constraints', async () => {
  const controller = new NativeWorkSchedulerController();
  const ctx = { applicationInfo: { name: job.bundleName } };
  Object.assign(sdk.work, { starts: 0, stops: 0, jobs: [{ ...job, abilityName: 'Other' }] });
  assert.equal(await controller.scheduleAdaptiveRefresh(ctx), false);
  assert.equal(await controller.schedulePeriodicRefresh(ctx), false);
  assert.equal(await controller.cancelPeriodicRefresh(ctx), false);
  assert.equal(sdk.work.stops + sdk.work.starts, 0);
  sdk.work.jobs = [];
  const schedule = () => controller.scheduleAdaptiveRefresh(ctx);
  await Promise.all([schedule(), schedule()]);
  assert.equal(await schedule(), true);
  assert.equal(sdk.work.starts, 1); assert.equal(sdk.work.stops, 0);
  const [info] = sdk.work.jobs;
  assert.equal(info.networkType, sdk.work.NetworkType.NETWORK_TYPE_WIFI);
  assert.equal(info.isCharging, true); assert.equal(info.chargerType, 0);
  assert.equal(info.isDeepIdle, true); assert.equal(info.batteryStatus, 1);
  assert.equal(await controller.scheduleAdaptiveRefresh(ctx, { hasPendingWork: true }), true);
  assert.notEqual(sdk.work.jobs[0].isDeepIdle, true);
  assert.equal(sdk.work.jobs.length, 1);
});

test('scheduler refuses unavailable required enums without disturbing the previous job', async t => {
  const controller = new NativeWorkSchedulerController();
  const ctx = { applicationInfo: { name: job.bundleName } };
  const { NetworkType, ChargingType } = sdk.work;
  t.after(() => Object.assign(sdk.work, { NetworkType, ChargingType }));
  Object.assign(sdk.work, { starts: 0, stops: 0, jobs: [job] });
  for (const [key, incomplete] of [['NetworkType', { NETWORK_TYPE_ANY: 1 }], ['ChargingType', {}]]) {
    for (const value of [undefined, incomplete]) {
      sdk.work[key] = value;
      assert.equal(await controller.scheduleAdaptiveRefresh(ctx), false);
    }
    Object.defineProperty(sdk.work, key, { configurable: true, get() { throw Error('unsupported'); } });
    try {
      assert.equal(await controller.schedulePeriodicRefresh(ctx), false);
    } finally {
      delete sdk.work[key];
      Object.assign(sdk.work, { NetworkType, ChargingType });
    }
  }
  assert.equal(sdk.work.starts + sdk.work.stops, 0);
  assert.deepEqual(sdk.work.jobs, [job]);
});

test('without inventory every schedule and cancel must verify current ownership, even with a warm cache', async t => {
  const ctx = { applicationInfo: { name: job.bundleName } };
  const { obtainAllWorks } = sdk.work;
  t.after(() => { sdk.work.obtainAllWorks = obtainAllWorks; delete sdk.work.getWorkStatus; });
  Object.assign(sdk.work, { obtainAllWorks: undefined, starts: 0, stops: 0, jobs: [job] });
  const lookup = async id => sdk.work.jobs.find(j => j.workId === id);
  for (const method of ['cancelPeriodicRefresh', 'schedulePeriodicRefresh', 'scheduleAdaptiveRefresh']) {
    const controller = new NativeWorkSchedulerController();
    for (const unavailable of [undefined, async () => { throw Error('unavailable'); }, async () => undefined,
      async () => ({ ...job, bundleName: 'other' }), async () => ({ ...job, workId: job.workId + 1 }),
      async () => ({ ...job, abilityName: 'Other' })]) {
      sdk.work.getWorkStatus = lookup;
      assert.equal(await controller.schedulePeriodicRefresh(ctx), true);
      const { starts, stops } = sdk.work;
      sdk.work.getWorkStatus = unavailable;
      assert.equal(await controller[method](ctx), false, method);
      assert.equal(sdk.work.starts, starts);
      assert.equal(sdk.work.stops, stops);
    }
  }
  assert.equal(sdk.work.starts, 1);
  assert.equal(sdk.work.stops, 1);
  sdk.work.getWorkStatus = lookup;
  const controller = new NativeWorkSchedulerController();
  assert.equal(await controller.scheduleAdaptiveRefresh(ctx), true);
  assert.equal(await controller.cancelPeriodicRefresh(ctx), true);
  assert.equal(sdk.work.stops, 2);
  assert.deepEqual(sdk.work.jobs, []);
  const notFound = async () => { const err = Error('work not found'); err.code = 9700004; throw err; };
  sdk.work.getWorkStatus = notFound;
  const fresh = new NativeWorkSchedulerController();
  assert.equal(await fresh.cancelPeriodicRefresh(ctx), true);
  assert.equal(sdk.work.stops, 2);
  assert.equal(await fresh.schedulePeriodicRefresh(ctx), true);
  assert.equal(sdk.work.starts, 2);
  assert.equal(sdk.work.jobs.length, 1);
});

test('scheduler ignores null starts and releases a stalled run on a metadata-free stop', async t => {
  const ability = new Scheduler();
  const gate = Promise.withResolvers();
  const get = t.mock.method(sdk.widgets, 'get', () => gate.promise);
  for (const missing of [null, undefined]) {
    ability.onWorkStart(missing);
    assert.equal(get.mock.callCount(), 0);
  }
  const run = ability.runBackgroundMaintenance();
  ability.onWorkStop(null);
  assert.equal(await run, 0);
  assert.equal(get.mock.callCount(), 1);
  gate.resolve('');
  await turn();
});

test('forget cannot clear a later Hub generation while waiting for ownership or the storage queue', async t => {
  const controller = new NativeWorkSchedulerController();
  const ctx = { applicationInfo: { name: job.bundleName } };
  const old = sdk.work.obtainAllWorks;
  const ownership = Promise.withResolvers();
  let writes = [];
  const storageGate = Promise.withResolvers(), entered = Promise.withResolvers();
  sdk.widgets.update = async (_, keys, mutate) => {
    entered.resolve();
    await storageGate.promise;
    writes.push(...Object.keys(mutate({}).writes));
  };
  t.after(() => { sdk.work.obtainAllWorks = old; sdk.widgets.update = undefined; });
  sdk.work.obtainAllWorks = () => ownership.promise;
  const first = controller.clearOnForget('one', ctx);
  sdk.work.obtainAllWorks = old;
  await controller.scheduleAdaptiveRefresh(ctx);
  ownership.resolve([]); await first;
  const next = controller.clearOnForget('two', ctx);
  await entered.promise;
  await controller.scheduleAdaptiveRefresh(ctx);
  storageGate.resolve(); await next;
  assert.deepEqual(writes, []);
});

test('stop and deadline release a stalled execution and fence its late continuation', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const ability = new Scheduler();
  sdk.opens = 0;
  let reads = 0;
  for (const stop of [true, false]) {
    const gate = Promise.withResolvers();
    sdk.widgets.get = () => { reads++; return gate.promise; };
    ability.onWorkStart({ ...job, workId: job.workId + 1 });
    const run = ability.runBackgroundMaintenance();
    ability.onWorkStart(job);
    ability.onWorkStop({ ...job, abilityName: 'Other' });
    if (stop) ability.onWorkStop(job);
    else t.mock.timers.tick(work.WORK_SCHEDULER_DEADLINE_MS);
    assert.equal(await run, 0);
    gate.resolve(''); await turn();
    assert.equal(sdk.opens, 0);
  }
  assert.equal(reads, 2);
});

test('transient failure delays scheduler dispatch; a success resets the delay', async () => {
  const now = Date.now();
  const failure = work.recordWorkSchedulerOutcome(work.defaultWorkSchedulerHealth(), { nowMs: now, ok: false });
  const delay = work.computeAdaptiveWorkCycleMs({ consecutiveFailures: 1 });
  assert.ok(delay > work.WORK_SCHEDULER_DEFAULT_CYCLE_MS);
  assert.ok(work.shouldBackOffWork(failure, now + delay - 1));
  assert.ok(!work.shouldBackOffWork(failure, now + delay));
  assert.ok(!work.shouldBackOffWork(work.recordWorkSchedulerOutcome(failure, { nowMs: now, ok: true }), now));
  sdk.opens = 0; sdk.widgets.get = async () => JSON.stringify(failure);
  assert.equal(await new Scheduler().runBackgroundMaintenance(), 0);
  assert.equal(sdk.opens, 0);
});

function storage() {
  const data = new Map();
  return { data, async get(key) { return data.get(key) || ''; }, async remove(key) { data.delete(key); },
    async put(key, value) { if (this.fail) throw Error('disk full'); data.set(key, value); } };
}
const sample = (id, endMs) => ({ id, endMs, json: { value: 1 } });
test('incremental pages use a stable timestamp tie-break, discard duplicates and cap the oldest unseen batch', () => {
  const rows = [sample('z', 10), sample('a', 9), sample('b', 10), sample('z', 10), sample('x', 11), sample('a', NaN)];
  assert.deepEqual(health.nextHealthSyncBatch(rows, { id: 'b', endMs: 10 }, 10), [sample('z', 10)]);
  const many = Array.from({ length: 700 }, (_, i) => sample(String(i), i + 1)).reverse();
  const batch = health.nextHealthSyncBatch(many, { id: '', endMs: 0 }, 700, 5000);
  assert.equal(batch.length, health.MAX_WATCHED_SAMPLES_PER_TYPE);
  assert.equal(batch[0].endMs, 1);
  assert.equal(health.nextHealthSyncBatch(many, batch.at(-1), 700)[0].endMs, batch.length + 1);
});

test('watched sample cursor and rows commit together, including retry after a rejected delivery', async () => {
  const backing = storage();
  const save = (...samples) => sync.saveWatchedSampleSnapshot(backing, 'hr', { type: 'hr', asOfMs: 100, samples }, 'watch');
  const load = () => sync.loadWatchedSampleSnapshot(backing, 'hr', 'watch');
  assert.equal(await save(sample('a', 10)), true);
  backing.fail = true;
  assert.equal(await save(sample('b', 20)), false);
  assert.deepEqual((await load()).cursor, { id: 'a', endMs: 10 });
  backing.fail = false;
  assert.equal(await save(sample('b', 20), sample('b', 20), sample('old', 8)), true);
  assert.equal(await save(sample('b', 20)), false);
  const snapshot = await load();
  assert.deepEqual(snapshot.cursor, { id: 'b', endMs: 20 });
  assert.deepEqual(snapshot.samples.map(s => s.id), ['old', 'a', 'b']);
});

test('malformed persisted cursors recover from retained samples without losing late IDs or rewinding', async () => {
  const backing = storage(), now = 10 * 86400000;
  const save = (...samples) => sync.saveWatchedSampleSnapshot(backing, 'hr', { type: 'hr', asOfMs: now, samples }, 'late');
  const load = () => sync.loadWatchedSampleSnapshot(backing, 'hr', 'late');
  const high = sample('z', now - 10);
  await save(high);
  const [[key, raw]] = backing.data;
  for (const cursor of [null, {}, { id: '', endMs: now }, { id: 42, endMs: now }, { id: 'bad', endMs: -1 },
    { id: 'bad', endMs: 1.5 }, { id: 'bad', endMs: '0' }, { id: 'bad', endMs: now + 1 },
    { id: 'bad', endMs: Number.MAX_SAFE_INTEGER }, { id: 'bad', endMs: Number.MAX_SAFE_INTEGER + 1 }]) {
    backing.data.set(key, JSON.stringify({ ...JSON.parse(raw), cursor }));
    assert.equal((await load()).cursor, undefined);
    const late = sample('late', now - 86400000), tie = sample('a', high.endMs);
    assert.equal(await save(late, high, tie, sample('expired', 1)), true);
    assert.equal(await save(late, tie), false);
    assert.deepEqual((await load()).samples, [late, tie, high]);
    assert.deepEqual((await load()).cursor, { id: high.id, endMs: high.endMs });
    assert.equal(await save(sample('later', now - 100)), true);
    assert.deepEqual((await load()).cursor, { id: high.id, endMs: high.endMs });
    assert.equal(await save(sample('new', now)), true);
    assert.deepEqual((await load()).cursor, { id: 'new', endMs: now });
  }
});

test('a replay larger than watch capacity cannot evict newer rows or starve the next page', async () => {
  const backing = storage(), count = health.MAX_WATCHED_SAMPLES_PER_TYPE;
  const samples = Array.from({ length: count * 2 + 1 }, (_, i) => sample(`id-${i}`, i + 1));
  const replay = () => sync.saveWatchedSampleSnapshot(backing, 'hr', { type: 'hr', asOfMs: samples.length, samples }, 'full');
  for (let i = 0; i < 3; i++) assert.equal(await replay(), true);
  assert.equal(await replay(), false);
  const snapshot = await sync.loadWatchedSampleSnapshot(backing, 'hr', 'full');
  assert.deepEqual(snapshot.samples, samples.slice(-count));
  assert.equal(snapshot.cursor.endMs, samples.length);
});

test('denied and revoked health reads do not prompt, spin, or advance the durable watermark', async () => {
  const backing = storage(), now = Date.now(), context = {};
  const refresh = scope => sync.refreshLockedSnapshotIfStale(context, backing, now, scope);
  const kit = sdk.health;
  Object.assign(kit, { granted: [], checks: 0, prompts: 0, reads: 0 });
  assert.equal(await refresh('denied'), false);
  assert.equal(await refresh('denied'), false);
  assert.equal(kit.checks, 1); assert.equal(kit.reads, 0);
  assert.equal((await sync.syncDailySummary(context)).state, 'unauthorized');
  assert.equal(kit.prompts, 0);
  const point = { startTime: now - 1000, endTime: now, fields: { step: 5 } };
  const rows = [point, point];
  kit.granted = [{ id: 1 }]; kit.read = () => { kit.granted = []; return rows; };
  assert.equal(await refresh('revoked'), false);
  assert.equal(backing.data.size, 0);
  kit.granted = [{ id: 1 }]; kit.read = () => rows;
  backing.fail = true;
  assert.equal(await refresh('retry'), false);
  assert.equal(backing.data.size, 0);
  backing.fail = false;
  assert.equal(await refresh('retry'), true);
  const summary = await sync.loadSummarySnapshot(backing, 'retry');
  assert.equal(summary.dailyThroughMs, now);
  assert.equal(Object.values(summary.rows)[0].steps, 5);
  assert.equal(await refresh('retry'), false);
});


test('an empty watched refresh prunes expired samples without acknowledging newer input', async () => {
  const backing = storage();
  const save = (asOfMs, samples) => sync.saveWatchedSampleSnapshot(backing, 'hr', { type: 'hr', asOfMs, samples }, 'aged');
  assert.equal(await save(20, [sample('old', 10)]), true);
  await save(8 * 86400000, []);
  const snapshot = await sync.loadWatchedSampleSnapshot(backing, 'hr', 'aged');
  assert.deepEqual(snapshot.samples, []);
  assert.deepEqual(snapshot.cursor, { id: 'old', endMs: 10 });
});

test('a revocation while the daily put is awaiting storage rolls back the durable row', async () => {
  const backing = storage(), context = {}, now = Date.now();
  const kit = sdk.health;
  kit.granted = [{ id: 1 }];
  kit.read = () => [{ startTime: now, endTime: now, fields: { step: 10 } }];
  const prior = { asOfMs: now - 86400000, metrics: ['steps'], rows: {}, windowDays: 1 };
  assert.equal(await sync.saveSummarySnapshot(backing, prior, 'pending'), true);
  const before = [...backing.data.entries()];
  const started = Promise.withResolvers(), gate = Promise.withResolvers();
  backing.put = async (key, value) => { started.resolve(); await gate.promise; backing.data.set(key, value); };
  const pending = sync.refreshLockedSnapshotIfStale(context, backing, now, 'pending');
  await started.promise;
  assert.equal(await sync.setOptIn(context, 'pending', false), true);
  gate.resolve();
  assert.equal(await pending, false);
  assert.deepEqual([...backing.data.entries()], before);
});

test('OS read grant revoked during put restores the previous daily cursor or deletes a first write', async () => {
  const now = Date.now(), kit = sdk.health;
  for (const prior of [false, true]) {
    const backing = storage(), scope = `os-revoke-${prior}`;
    kit.granted = [{ id: 1 }];
    kit.read = req => [{ startTime: req.endTime, fields: { step: 12 } }];
    const refresh = at => sync.refreshLockedSnapshotIfStale({}, backing, at, scope);
    if (prior) assert.equal(await refresh(now - 86400000), true);
    const before = [...backing.data];
    const started = Promise.withResolvers(), gate = Promise.withResolvers();
    backing.put = async (key, value) => { started.resolve(); await gate.promise; backing.data.set(key, value); };
    const pending = refresh(now);
    await started.promise;
    const checks = kit.checks;
    kit.granted = [];
    gate.resolve();
    assert.equal(await pending, false);
    assert.equal(kit.checks, checks + 1);
    assert.deepEqual([...backing.data], before);
    assert.equal(await refresh(now), false);
    assert.equal(kit.checks, checks + 1);
  }
});

test('a partial local midnight advances daily progress without treating newer metrics as future skew', async () => {
  const now = new Date(2026, 10, 2, 12).getTime(), backing = storage();
  const midnight = new Date(2026, 10, 2).getTime(), start = new Date(2026, 10, 1, 12).getTime();
  const rows = Array.from({ length: 4096 }, (_, i) => ({ startTime: start + i, fields: { step: 1 } }));
  rows.push({ startTime: now, fields: { step: 3 } });
  sdk.health.granted = [{ id: 1 }];
  sdk.health.read = req => rows.filter(r => r.startTime >= req.startTime).slice(req.offset, req.offset + req.count);
  const refresh = () => sync.refreshLockedSnapshotIfStale({}, backing, now, 'partial');
  const load = () => sync.loadSummarySnapshot(backing, 'partial');
  const newer = { asOfMs: now - 1000, windowDays: 7, metrics: ['steps'], rows: { '2026-11-01': { steps: 9000 } } };
  await sync.saveSummarySnapshot(backing, newer, 'partial');
  assert.equal(await refresh(), true);
  const partial = await load();
  assert.equal(partial.dailyThroughMs, midnight);
  assert.equal(partial.asOfMs, newer.asOfMs);
  assert.equal(partial.rows['2026-11-01'].steps, 9000);
  sync.resetMemoryCache();
  assert.equal(await refresh(), true);
  const complete = await load();
  assert.equal(complete.dailyThroughMs, now);
  assert.equal(complete.asOfMs, now);
  assert.equal(complete.rows['2026-11-01'].steps, 9000);
  assert.equal(complete.rows['2026-11-02'].steps, 3);
});

test('daily refresh replays yesterday across DST and replaces totals without double counting', async () => {
  const backing = storage(), now = new Date(2026, 10, 2, 12).getTime();
  const yesterday = new Date(2026, 10, 1).getTime(), starts = [];
  const rows = [{ startTime: yesterday + 1, fields: { step: 10 } }, { startTime: now, fields: { step: 3 } }];
  sdk.health.granted = [{ id: 1 }];
  sdk.health.read = req => { starts.push(req.startTime); return rows.filter(r => r.startTime >= req.startTime); };
  const refresh = at => sync.refreshLockedSnapshotIfStale({}, backing, at, 'wearable');
  assert.equal(await refresh(now), true);
  rows.splice(1, 0, { startTime: yesterday + 2, fields: { step: 7 } });
  assert.equal(await refresh(now + 3600000), true);
  assert.equal(await refresh(now + 7200000), true);
  assert.deepEqual(starts.slice(1), [yesterday, yesterday]);
  const saved = await sync.loadSummarySnapshot(backing, 'wearable');
  assert.equal(saved.rows['2026-11-01'].steps, 17);
  assert.equal(saved.rows['2026-11-02'].steps, 3);
});

test('dense historical overlap cannot use up the page budget for today', async () => {
  const backing = storage(), now = new Date(2026, 10, 2, 12).getTime();
  const start = new Date(2026, 10, 1, 12).getTime(), today = new Date(2026, 10, 2).getTime();
  const refresh = at => sync.refreshLockedSnapshotIfStale({}, backing, at, 'overlap');
  sdk.health.granted = [{ id: 1 }];
  sdk.health.read = () => [{ startTime: start, fields: { step: 7 } }];
  assert.equal(await refresh(now - 3600000), true);
  const requests = [];
  sdk.health.read = req => {
    requests.push(req);
    if (req.startTime >= today || req.offset >= 16384) return [{ startTime: now, fields: { step: 8 } }];
    return Array.from({ length: req.count }, (_, i) => ({ startTime: start + req.offset + i, fields: { step: 1 } }));
  };
  assert.equal(await refresh(now), true);
  assert.equal(requests.at(-1).startTime, today);
  assert.equal(requests.at(-1).offset, 0);
  const saved = await sync.loadSummarySnapshot(backing, 'overlap');
  assert.equal(saved.dailyThroughMs, now);
  assert.equal(saved.rows['2026-11-01'].steps, 7);
  assert.equal(saved.rows['2026-11-02'].steps, 8);
});

test('daily pagination probes exact EOF and resumes dense histories at a local day boundary', async () => {
  const sdkHealth = sdk.health;
  const now = new Date(2026, 10, 2, 12).getTime();
  const firstDay = new Date(2026, 9, 31, 12).getTime();
  const boundary = new Date(2026, 10, 2).getTime();
  const rows = Array.from({ length: 4096 }, (_, i) => ({ startTime: firstDay + i, fields: { step: 1 } }));
  const requests = [];
  sdkHealth.granted = [{ id: 1 }];
  sdkHealth.read = req => {
    requests.push(req);
    return rows.filter(r => r.startTime >= req.startTime).slice(req.offset, req.offset + req.count);
  };
  const backing = storage();
  const refresh = scope => sync.refreshLockedSnapshotIfStale({}, backing, now, scope);
  assert.equal(await refresh('exact'), true);
  assert.equal(requests.at(-1).offset, 4096);
  assert.equal((await sync.loadSummarySnapshot(backing, 'exact')).dailyThroughMs, now);
  rows.push({ startTime: now, fields: { step: 3 } });
  assert.equal(await refresh('dense'), true);
  assert.equal((await sync.loadSummarySnapshot(backing, 'dense')).dailyThroughMs, boundary);
  assert.equal(await refresh('dense'), true);
  assert.equal(requests.at(-1).startTime, boundary);
  assert.ok(requests.every(req => req.count <= 512));
  const saved = await sync.loadSummarySnapshot(backing, 'dense');
  assert.equal(saved.dailyThroughMs, now);
  assert.deepEqual(Object.values(saved.rows).map(row => row.steps), [4096, 3]);
});
