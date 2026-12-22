import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const testDir = new URL('.', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', testDir);

const stubs = new Map([
  ['w38d-stub:arkts', `
    class URLValue extends URL {
      static parseURL(raw, base) { return new URLValue(raw, base); }
      get params() { return this.searchParams; }
    }
    export const url = { URL: URLValue };
    export const util = {
      generateRandomUUID: () => 'uuid-w38d',
      TextEncoder: class { encodeInto(s) { return Buffer.from(s, 'utf8'); } },
      TextDecoder: { create: () => ({ decodeToString: (u8) => Buffer.from(u8).toString('utf8') }) }
    };
  `],
  ['w38d-stub:ability', 'export const bundleManager = { getBundleInfoForSelfSync: () => ({ versionName: "1.0.0", versionCode: 1 }), BundleFlag: { GET_BUNDLE_INFO_WITH_APPLICATION: 0 } };'],
  ['w38d-stub:basic', 'export const deviceInfo = { marketName: "HarmonyPhone", osFullName: "HarmonyOS", sdkApiVersion: 17 }; export const systemDateTime = { TimeType: { STARTUP: 0 }, getUptime: () => Date.now() };'],
  ['w38d-stub:i18n', 'export const i18n = { getSystemLanguage: () => "en-US", System: { getSystemLanguage: () => "en-US" } };'],
  ['w38d-stub:hilog', 'export const hilog = { info: () => {}, warn: () => {}, error: () => {} };'],
  ['w38d-stub:crypto', 'export const cryptoFramework = {};'],
  ['w38d-stub:cert', 'export const cert = { EncodingFormat: { FORMAT_PEM: 0 } };'],
  ['w38d-stub:network', 'export const connection = {}; export const socket = {};'],
  ['w38d-stub:rcp', `
    export const rcp = new Proxy({}, {
      get(_t, prop) {
        const active = globalThis.__w38dRcp || {
          Request: class { constructor(target, method, headers, body) { Object.assign(this, { target, method, headers, body }); } },
          createSession: () => ({ close() {}, cancel() {}, async fetch() { return { statusCode: 200, headers: {} }; } })
        };
        return active[prop];
      }
    });
  `],
  ['w38d-stub:native-screen', 'export const NativeScreenVideo = {};'],
  ['w38d-stub:local-store', 'export class LocalStore {}'],
  ['w38d-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } }']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w38d-stub:arkts', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w38d-stub:ability', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w38d-stub:basic', shortCircuit: true };
    if (specifier === '@kit.LocalizationKit') return { url: 'w38d-stub:i18n', shortCircuit: true };
    if (specifier === '@kit.PerformanceAnalysisKit') return { url: 'w38d-stub:hilog', shortCircuit: true };
    if (specifier === '@kit.CryptoArchitectureKit') return { url: 'w38d-stub:crypto', shortCircuit: true };
    if (specifier === '@kit.DeviceCertificateKit') return { url: 'w38d-stub:cert', shortCircuit: true };
    if (specifier === '@kit.NetworkKit') return { url: 'w38d-stub:network', shortCircuit: true };
    if (specifier === '@kit.RemoteCommunicationKit') return { url: 'w38d-stub:rcp', shortCircuit: true };
    if (specifier === './NativeScreenVideo') return { url: 'w38d-stub:native-screen', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w38d-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w38d-stub:mutation-store', shortCircuit: true };
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      const targetUrl = existsSync(tsUrl) ? tsUrl : new URL(specifier + '.ets', context.parentURL);
      return { url: targetUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const feedTail = await import('../entry/src/main/ets/core/FeedTailProtocol.ts');
const assistantFeed = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const messageImage = await import('../entry/src/main/ets/models/MessageImage.ets');
const transportPolicy = await import('../entry/src/main/ets/core/TransportPolicy.ts');
const hubTransport = await import('../entry/src/main/ets/platform/HubTransport.ets');
const meshPairing = await import('../entry/src/main/ets/core/MeshPairing.ts');
const pairingMod = await import('../entry/src/main/ets/platform/Pairing.ets');
const onboarding = await import('../entry/src/main/ets/core/OnboardingReadiness.ts');
const labsSettings = await import('../entry/src/main/ets/core/LabsSettings.ts');
const settingsCopy = await import('../entry/src/main/ets/core/SettingsCopy.ts');
const verifyDrawerMod = await import('../entry/src/main/ets/core/VerifyDrawer.ts');
const wireMod = await import('../entry/src/main/ets/models/Wire.ets');
const galleryMod = await import('../entry/src/main/ets/core/MessageImageGallery.ts');

test('FeedTailProtocol & AssistantFeed build mutually-exclusive feed_tail + plans=ref paths and preserve legacy paginate=1', () => {
  assert.equal(
    assistantFeed.conversationFeedPath('main-chat', 'work'),
    '/api/v1/assistant/conversations/main-chat/feed?paginate=1&manager=work'
  );
  assert.equal(
    assistantFeed.conversationFeedPath('main-chat', 'work', '', '2026-12-06T01:00:00Z'),
    '/api/v1/assistant/conversations/main-chat/feed?paginate=1&manager=work&since=2026-12-06T01%3A00%3A00Z'
  );

  // Tail read omits paginate/cursor/since/before_clear and clamps tail to 1..500.
  assert.equal(
    assistantFeed.conversationFeedPath('main-chat', 'work', 'legacy-c', 'legacy-s', { tail: 40, plansRef: true, beforeClear: true }),
    '/api/v1/assistant/conversations/main-chat/feed?tail=40&manager=work&plans=ref'
  );
  assert.equal(
    feedTail.buildConversationFeedPath('main-chat', '', '', '', { tail: 9999 }),
    '/api/v1/assistant/conversations/main-chat/feed?tail=500'
  );
  assert.equal(
    feedTail.buildConversationFeedPath('main-chat', 'work', '', '', { olderCursor: 'older-1', plansRef: true }),
    '/api/v1/assistant/conversations/main-chat/feed?older_cursor=older-1&manager=work&plans=ref'
  );
  assert.equal(
    feedTail.buildConversationFeedPath('main-chat', 'work', '', '', { pendingCursor: 'pend-2', olderCursor: 'older-1', tail: 40, plansRef: true }),
    '/api/v1/assistant/conversations/main-chat/feed?pending_cursor=pend-2&manager=work&plans=ref'
  );
  assert.equal(feedTail.supportsFeedTail({ id: 'm1', feed_tail: true }), true);
  assert.equal(feedTail.supportsFeedTail({ id: 'm1', capabilities: ['feed_tail'] }), true);
  assert.equal(feedTail.supportsFeedTail({ id: 'm1' }), false);
});

test('plans=ref hydrates same-conversation plans, preserves embedded fallbacks, and guards tail watermark & pending pruning', () => {
  const payload = {
    items: [
      { id: 'i1', kind: 'plan', ref: 'local-p1', conversation: 'conv-1', body: { note: 'Keep this field' } },
      { id: 'i2', kind: 'plan', ref: 'gone-p2', conversation: 'conv-1', body: { plan: { id: 'gone-p2', conversation: 'conv-1', state: 'dismissed' } } },
      { id: 'i3', kind: 'plan', ref: 'other-p3', conversation: 'conv-1', body: { plan: { id: 'other-p3', conversation: 'conv-1', state: 'started' } } },
      { id: 'i4', kind: 'notice', ref: 'local-p1', body: { plan: 'Notice data' } }
    ],
    plans: {
      'local-p1': { id: 'local-p1', conversation: 'conv-1', state: 'open', updated_at: '2026-12-06T02:00:00Z' },
      'other-p3': { id: 'other-p3', conversation: 'conv-other', state: 'dismissed', updated_at: '2026-12-06T03:00:00Z' }
    },
    older_cursor: 'older-tok-1',
    pending_cursor: 'pend-tok-1',
    watermark: 'wm-100',
    pending_plan_ids: ['local-p1', 'pending-2']
  };

  const snap1 = assistantFeed.parsePagedFeedResponse(payload, 'conv-1');
  assert.equal(snap1.hydratedItems[0].body.plan.id, 'local-p1');
  assert.equal(snap1.hydratedItems[0].body.note, 'Keep this field');
  assert.equal(snap1.hydratedItems[1].body.plan.id, 'gone-p2');
  // Cross-conversation entry keeps embedded fallback rather than clobbering with another conversation.
  assert.equal(snap1.hydratedItems[2].body.plan.conversation, 'conv-1');
  assert.equal(snap1.hydratedItems[3].body.plan, 'Notice data');

  let state = feedTail.createInitialTailReadState(true);
  state = feedTail.advanceTailReadState(state, snap1, 'initial');
  assert.equal(state.olderCursor, 'older-tok-1');
  assert.equal(state.pendingCursor, 'pend-tok-1');
  assert.equal(state.watermark, 'wm-100');
  assert.equal(feedTail.shouldPrunePendingPlans(state, snap1), false, 'must not prune pending plans before pending_cursor drains');
  assert.equal(
    feedTail.buildNextFeedSyncPath(state, 'conv-1', 'work', 'legacy-s', true),
    '/api/v1/assistant/conversations/conv-1/feed?pending_cursor=pend-tok-1&manager=work&plans=ref'
  );

  // Draining pending_cursor carries pending_items while items is empty and must not overwrite olderCursor.
  const snapPendingDone = assistantFeed.parsePagedFeedResponse({
    items: [],
    pending_items: [
      { id: 'pend-i1', kind: 'plan', ref: 'pend-p2', conversation: 'conv-1', body: {} }
    ],
    plans: {
      'pend-p2': { id: 'pend-p2', conversation: 'conv-1', state: 'open', updated_at: '2026-12-06T03:00:00Z' }
    },
    pending_cursor: '',
    pending_plan_ids: ['local-p1', 'pend-p2']
  }, 'conv-1');
  assert.equal(snapPendingDone.pendingItems.length, 1);
  assert.equal(snapPendingDone.hydratedPendingItems[0].body.plan.id, 'pend-p2');
  assert.equal(snapPendingDone.hydratedItems.length, 1);
  assert.equal(snapPendingDone.hydratedItems[0].id, 'pend-i1');
  assert.equal(snapPendingDone.hydratedItems[0].body.plan.state, 'open');
  assert.equal(snapPendingDone.usedTailLane, true);
  state = feedTail.advanceTailReadState(state, snapPendingDone, 'pending');
  assert.equal(state.olderCursor, 'older-tok-1');
  assert.equal(state.pendingCursor, '');
  assert.equal(feedTail.shouldPrunePendingPlans(state, snapPendingDone), true);
  assert.equal(
    feedTail.buildNextFeedSyncPath(state, 'conv-1', 'work', 'legacy-s', true),
    '/api/v1/assistant/conversations/conv-1/feed?paginate=1&manager=work&since=wm-100&plans=ref'
  );

  // Capped since read (next_cursor != '') keeps previous watermark until final page arrives.
  const snapSincePartial = assistantFeed.parsePagedFeedResponse({
    items: [],
    next_cursor: 'nc-1',
    watermark: 'wm-200'
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, snapSincePartial, 'since');
  assert.equal(state.watermark, 'wm-100');

  const snapSinceFinal = assistantFeed.parsePagedFeedResponse({
    items: [],
    next_cursor: '',
    watermark: 'wm-200'
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, snapSinceFinal, 'since');
  assert.equal(state.watermark, 'wm-200');
});

test('FeedTailProtocol preserves newer planIndex snapshots, compares sub-ms RFC3339Nano timestamps, and preserves pendingComplete across older/since lanes', () => {
  // 1. Stale older page must not overwrite a fresher planIndex entry
  let state = feedTail.createInitialTailReadState(true);
  const initialSnap = feedTail.parsePagedFeedSnapshot({
    items: [],
    plans: {
      'p-1': { id: 'p-1', conversation: 'conv-1', state: 'done', title: 'Latest', updated_at: '2026-12-06T05:00:00.123900Z' }
    },
    older_cursor: 'older-1',
    pending_cursor: ''
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, initialSnap, 'initial');
  assert.equal(state.planIndex['p-1'].state, 'done');

  const staleOlderSnap = feedTail.parsePagedFeedSnapshot({
    items: [],
    plans: {
      'p-1': { id: 'p-1', conversation: 'conv-1', state: 'running', title: 'Stale', updated_at: '2026-12-06T04:00:00.000000Z' }
    },
    older_cursor: 'older-2'
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, staleOlderSnap, 'older');
  assert.equal(state.planIndex['p-1'].state, 'done');
  assert.equal(state.planIndex['p-1'].title, 'Latest');

  // Sub-millisecond regression must also be rejected
  const staleSubMsSnap = feedTail.parsePagedFeedSnapshot({
    items: [],
    plans: {
      'p-1': { id: 'p-1', conversation: 'conv-1', state: 'done', title: 'SubMsStale', updated_at: '2026-12-06T05:00:00.123100Z' }
    },
    older_cursor: ''
  }, 'conv-1');
  state = feedTail.advanceTailReadState(state, staleSubMsSnap, 'older');
  assert.equal(state.planIndex['p-1'].title, 'Latest');

  // 2. resolveFeedItemPlan prefers fresher RFC3339Nano plan even within the same millisecond and same state
  const resolved = feedTail.resolveFeedItemPlan(
    {
      id: 'i-subms',
      kind: 'plan',
      ref: 'p-2',
      conversation: 'conv-1',
      body: {
        plan: { id: 'p-2', conversation: 'conv-1', state: 'running', summary: 'old step', updated_at: '2026-12-06T05:00:00.123100Z' }
      }
    },
    {
      'p-2': { id: 'p-2', conversation: 'conv-1', state: 'running', summary: 'new step', updated_at: '2026-12-06T05:00:00.123900Z' }
    },
    'conv-1'
  );
  assert.ok(resolved);
  assert.equal(resolved.summary, 'new step');

  // 3. older/since lanes before initial tail finishes must not flip pendingComplete to true
  const freshState = feedTail.createInitialTailReadState(true);
  assert.equal(freshState.pendingComplete, false);
  const sinceSnap = feedTail.parsePagedFeedSnapshot({
    items: [],
    watermark: 'wm-10',
    pending_plan_ids: []
  }, 'conv-1');
  const afterSince = feedTail.advanceTailReadState(freshState, sinceSnap, 'since');
  assert.equal(afterSince.pendingComplete, false);
  assert.equal(feedTail.shouldPrunePendingPlans(afterSince, sinceSnap), false);
});

test('AssistantFeedModel wires feed_tail (tail=40/200, pending_cursor, pending_items, older_cursor, watermark) and plans=ref live', async () => {
  const managerId = 'work';
  const calls = [];
  let pageHandlers = null;
  const repo = {
    async call(path, method = 'GET', body = {}, _op = '') {
      calls.push({ path, method, body });
      if (path.startsWith('/api/v1/todos')) {
        return { todos: [] };
      }
      return pageHandlers(path);
    }
  };
  const convRow = { kind: 'conversation', id: 'conv-main', machine: 'mach-1', manager: managerId };
  const client = {
    mainId: 'conv-main',
    mainMachineId: 'mach-1',
    selected: convRow,
    profile: { id: 'hub-1', manager: managerId },
    managers: [wireMod.ResourceRow.from({ id: managerId, name: 'Work', online: true, feed_tail: true }, 'manager')],
    todos: [],
    sessions: [],
    machines: [],
    scope() { return 'hub-1:' + managerId; },
    connectionGeneration() { return 11; },
    owns(gen, scope) { return gen === 11 && scope === this.scope(); },
    target(row = this.selected) { return JSON.stringify([this.scope(), row.kind, row.machine, row.id]); },
    repo() { return repo; },
    operationBlocked() { return false; },
    observeEvents() { return () => {}; }
  };
  pageHandlers = (path) => {
    if (path.includes('tail=40')) {
      return {
        items: [
          { id: 'tl-1', kind: 'message', conversation: 'conv-main', manager: managerId, at: '2026-12-06T02:00:00Z', body: { text: 'Recent msg' } }
        ],
        pending_items: [
          { id: 'pi-1', kind: 'plan', ref: 'plan-open-1', conversation: 'conv-main', manager: managerId, at: '2026-12-06T00:05:00Z', body: {} }
        ],
        plans: {
          'plan-open-1': { id: 'plan-open-1', conversation: 'conv-main', state: 'open', updated_at: '2026-12-06T02:10:00Z' },
          'plan-foreign': { id: 'plan-foreign', conversation: 'conv-sub', state: 'open', updated_at: '2026-12-06T02:10:00Z' }
        },
        older_cursor: 'old-cur-1',
        pending_cursor: 'pend-cur-1',
        watermark: '2026-12-06T02:15:00Z',
        pending_plan_ids: ['plan-open-1']
      };
    }
    if (path.includes('pending_cursor=pend-cur-1')) {
      return {
        items: [],
        pending_items: [
          { id: 'pi-2', kind: 'plan', ref: 'plan-open-2', conversation: 'conv-main', manager: managerId, at: '2026-12-05T23:00:00Z', body: {} }
        ],
        plans: {
          'plan-open-2': { id: 'plan-open-2', conversation: 'conv-main', state: 'open', updated_at: '2026-12-06T02:12:00Z' }
        },
        pending_cursor: '',
        pending_plan_ids: ['plan-open-2', 'plan-foreign']
      };
    }
    if (path.includes('older_cursor=old-cur-1')) {
      return {
        items: [
          { id: 'tl-0', kind: 'plan', ref: 'plan-old-0', conversation: 'conv-main', manager: managerId, at: '2026-12-05T10:00:00Z', body: {} }
        ],
        plans: {
          'plan-old-0': { id: 'plan-old-0', conversation: 'conv-main', state: 'done', updated_at: '2026-12-05T11:00:00Z' }
        },
        older_cursor: ''
      };
    }
    if (path.includes('since=')) {
      return {
        items: [
          { id: 'tl-2', kind: 'message', conversation: 'conv-main', manager: managerId, at: '2026-12-06T02:20:00Z', body: { text: 'Delta msg' } }
        ],
        plans: {},
        watermark: '2026-12-06T02:25:00Z',
        pending_plan_ids: ['plan-open-1', 'plan-open-2', 'plan-foreign'],
        next_cursor: ''
      };
    }
    return { items: [], plans: {}, next_cursor: '' };
  };

  const model = new assistantFeed.AssistantFeedModel();
  await model.open(client, convRow);

  const feedPaths = calls.filter((c) => c.path.includes('/feed?')).map((c) => c.path);
  assert.equal(feedPaths[0], '/api/v1/assistant/conversations/conv-main/feed?tail=40&manager=work&plans=ref');
  assert.equal(feedPaths[1], '/api/v1/assistant/conversations/conv-main/feed?pending_cursor=pend-cur-1&manager=work&plans=ref');

  // Both page-1 plan, pending_items plan, and cross-conversation foreign open plan remain intact after pending drain.
  assert.equal(model.plan('plan-open-1').state, 'open');
  assert.equal(model.plan('plan-open-2').state, 'open');
  assert.equal(model.plan('plan-foreign').state, 'open');
  assert.equal(model.items.find((it) => it.id === 'pi-1').body.plan.id, 'plan-open-1');
  assert.equal(model.items.find((it) => it.id === 'pi-2').body.plan.id, 'plan-open-2');
  assert.equal(model.nextCursor, 'old-cur-1');

  // Incremental refresh uses server watermark (2026-12-06T02:15:00Z) + plans=ref and keeps older_cursor for loadMore.
  await model.refresh();
  const refreshCall = calls.filter((c) => c.path.includes('/feed?')).at(-1).path;
  assert.equal(refreshCall, '/api/v1/assistant/conversations/conv-main/feed?paginate=1&manager=work&since=2026-12-06T02%3A15%3A00Z&plans=ref');
  assert.equal(model.nextCursor, 'old-cur-1');

  // loadMore uses older_cursor + plans=ref and hydrates plan-old-0.
  const loadedMore = await model.loadMore();
  assert.equal(loadedMore, true);
  assert.equal(calls.filter((c) => c.path.includes('/feed?')).at(-1).path, '/api/v1/assistant/conversations/conv-main/feed?older_cursor=old-cur-1&manager=work&plans=ref');
  assert.equal(model.items.find((it) => it.id === 'tl-0').body.plan.state, 'done');
  assert.equal(model.nextCursor, '');

  // Second locateItem walks pending_cursor and preserves older_cursor, and non-main uses tail=200.
  const subRow = { kind: 'conversation', id: 'conv-sub', machine: 'mach-1', manager: managerId };
  client.selected = subRow;
  calls.length = 0;
  pageHandlers = (path) => {
    if (path.includes('tail=200')) {
      return { items: [], pending_items: [], older_cursor: 'sub-old-1', pending_cursor: 'sub-pend-1', watermark: '2026-12-06T03:00:00Z' };
    }
    if (path.includes('pending_cursor=sub-pend-1')) {
      return {
        items: [],
        pending_items: [{ id: 'target-pi', kind: 'message', conversation: 'conv-sub', manager: managerId, at: '2026-12-06T01:00:00Z', body: { text: 'Located pending' } }],
        pending_cursor: ''
      };
    }
    return { items: [], older_cursor: '' };
  };
  await model.open(client, subRow);
  const status = await model.locateItem('target-pi', 'message');
  assert.equal(status, 'found');
  assert.equal(model.nextCursor, 'sub-old-1');
  const subFeedCalls = calls.filter((c) => c.path.includes('/feed?')).map((c) => c.path);
  assert.ok(subFeedCalls.includes('/api/v1/assistant/conversations/conv-sub/feed?tail=200&manager=work&plans=ref'));
  assert.ok(subFeedCalls.includes('/api/v1/assistant/conversations/conv-sub/feed?pending_cursor=sub-pend-1&manager=work&plans=ref'));

  // Older hub without feed_tail degrades seamlessly to legacy ?paginate=1.
  client.managers = [wireMod.ResourceRow.from({ id: managerId, name: 'Work', online: true }, 'manager')];
  calls.length = 0;
  pageHandlers = () => ({ items: [], plans: {}, next_cursor: '' });
  const legacyModel = new assistantFeed.AssistantFeedModel();
  await legacyModel.open(client, subRow);
  assert.equal(calls.filter((c) => c.path.includes('/feed?'))[0].path, '/api/v1/assistant/conversations/conv-sub/feed?paginate=1&manager=work');
});

test('MessageImage ?preview=N bounds widths, gates on session_image_preview capability, and falls back to original cleanly', async () => {
  assert.equal(messageImage.clampSessionImagePreviewWidth(10), 32);
  assert.equal(messageImage.clampSessionImagePreviewWidth(2400), 1024);
  assert.equal(messageImage.clampSessionImagePreviewWidth(512), 512);
  assert.equal(messageImage.clampSessionImagePreviewWidth(0), 384);
  assert.equal(
    messageImage.sessionItemImageRoute('m1', 's1', 'item-1', 640, 'v9'),
    '/api/v1/sessions/m1/s1/items/item-1/image?preview=640&v=v9'
  );

  const requestedRoutes = [];
  const pngHeader = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 13, 10, 26, 10, 0, 0, 0, 0]);
  const makeModel = (machineData) => {
    const repoObj = {
      transport: {
        async requestBytes(route) {
          requestedRoutes.push(route);
          if (route.includes('preview=9999')) throw new Error('preview_rejected');
          if (machineData.failPreview && route.includes('preview=')) throw new Error('bad_gateway');
          return { data: pngHeader.buffer.slice(0), contentType: 'image/png' };
        }
      }
    };
    return {
      connected: true,
      profile: { id: 'hub-1' },
      directoryMachines: [
        { id: 'mac-1', group: 'hub-1', state: machineData.online === false ? 'offline' : 'online', data: () => machineData }
      ],
      machines: [],
      selected: { id: 'row-1', machine: 'mac-1', session: 'sess-1', path: '~' },
      owns: () => true,
      connectionGeneration: () => 1,
      scope: () => 'hub-1',
      target: () => 'https://hub.example.test',
      repo: () => repoObj
    };
  };

  // Preview enabled + bounded width > ThumbMax -> ?preview=1024
  requestedRoutes.length = 0;
  const previewImg = await messageImage.loadMessageImage(makeModel({ online: true, session_image_preview: true }), 'img-1', '', true, 2000);
  assert.equal(previewImg.original, false);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-1/image?preview=1024']);

  // Original full-res view (thumbnail=false) -> no ?preview
  requestedRoutes.length = 0;
  const fullImg = await messageImage.loadMessageImage(makeModel({ online: true, session_image_preview: true }), 'img-1', '', false, 384);
  assert.equal(fullImg.original, true);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-1/image']);

  // Preview request fails -> clean fallback to original URL
  requestedRoutes.length = 0;
  const fallbackImg = await messageImage.loadMessageImage(makeModel({ online: true, session_image_preview: true, failPreview: true }), 'img-2', '', true, 384);
  assert.equal(fallbackImg.original, true);
  assert.deepEqual(requestedRoutes, [
    '/api/v1/sessions/mac-1/sess-1/items/img-2/image?preview=384',
    '/api/v1/sessions/mac-1/sess-1/items/img-2/image'
  ]);

  // Older node lacking session_image_preview -> original only
  requestedRoutes.length = 0;
  const legacyImg = await messageImage.loadMessageImage(makeModel({ online: true }), 'img-3', '', true, 384);
  assert.equal(legacyImg.original, true);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-3/image']);

  // Offline source machine -> original only (stored history route)
  requestedRoutes.length = 0;
  const offlineImg = await messageImage.loadMessageImage(makeModel({ online: false, session_image_preview: true }), 'img-4', '', true, 384);
  assert.equal(offlineImg.original, true);
  assert.deepEqual(requestedRoutes, ['/api/v1/sessions/mac-1/sess-1/items/img-4/image']);
});

test('Weak ETag & If-None-Match 304 cache caches plain GET /api/v1/assistant, isolates managers, and invalidates on mutations', async () => {
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant'), true);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant?manager=work'), true);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant?archived=1'), false);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('GET', '/api/v1/assistant?manager=work&space=s1'), false);
  assert.equal(transportPolicy.isPlainAssistantProfileGet('PUT', '/api/v1/assistant'), false);

  const wireLog = [];
  let serverVersion = 'W/"a1-1111"';
  let serverPayload = { manager: 'work', settings_v2: true };
  globalThis.__w38dRcp = {
    Request: class {
      constructor(target, method, headers, body) {
        Object.assign(this, { target, method, headers, body, destination: null, configuration: null, cacheControl: null });
      }
    },
    createSession: () => ({
      close() {},
      cancel() {},
      async fetch(req) {
        const sentInm = req.headers['If-None-Match'] || '';
        wireLog.push({ target: req.target, method: req.method, ifNoneMatch: sentInm });
        if (req.method === 'GET' && req.target.endsWith('/api/v1/assistant?archived=1')) {
          const buf = Buffer.from(JSON.stringify({ archived: true }), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        if (req.method === 'PUT') {
          serverVersion = 'W/"a1-2222"';
          serverPayload = { manager: 'work', settings_v2: false };
          const buf = Buffer.from(JSON.stringify(serverPayload), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        if (req.method === 'GET' && sentInm && sentInm === serverVersion) {
          return { statusCode: 304, headers: { etag: serverVersion } };
        }
        const buf = Buffer.from(JSON.stringify(serverPayload), 'utf8');
        req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
        return { statusCode: 200, headers: { 'content-type': 'application/json', etag: serverVersion } };
      }
    })
  };

  try {
    const transport = new hubTransport.HubTransport(
      new hubTransport.EndpointConfig('https://hub.example.test', 'hub-1', 'dev-token', '', 'work')
    );

    // 1. Initial plain GET populates weak ETag cache
    const first = JSON.parse(await transport.request('/api/v1/assistant'));
    assert.deepEqual(first, { manager: 'work', settings_v2: true });
    assert.equal(wireLog[0].ifNoneMatch, '');

    // 2. Second plain GET sends If-None-Match and receives transparent cached body on HTTP 304
    const second = JSON.parse(await transport.request('/api/v1/assistant'));
    assert.deepEqual(second, { manager: 'work', settings_v2: true });
    assert.equal(wireLog[1].ifNoneMatch, 'W/"a1-1111"');

    // 3. Explicit allowNotModified=true returns raw 304 cleanly to explicit callers
    const raw304 = await transport.requestWithResponse('/api/v1/assistant', 'GET', '', '', true, 5000, { 'If-None-Match': 'W/"a1-1111"' });
    assert.equal(raw304.status, 304);
    assert.equal(raw304.body, '');

    // 4. Filtered view bypasses cache and never sends If-None-Match
    const filtered = JSON.parse(await transport.request('/api/v1/assistant?archived=1'));
    assert.deepEqual(filtered, { archived: true });
    assert.equal(wireLog[3].ifNoneMatch, '');

    // 5. Mutation clears cache so next plain GET fetches fresh profile without stale ETag
    await transport.request('/api/v1/assistant?manager=work', 'PUT', JSON.stringify({ settings_v2: false }));
    const afterPut = JSON.parse(await transport.request('/api/v1/assistant'));
    assert.deepEqual(afterPut, { manager: 'work', settings_v2: false });
    assert.equal(wireLog[5].ifNoneMatch, '');

    transport.close();
  } finally {
    delete globalThis.__w38dRcp;
  }
});

test('LAN pairing alt candidates support .local & private IPv4/ULA HTTP fallback, strip TLS pins on HTTP, and reject untrusted HTTP', async () => {
  const lanIp = [192, 168, 1, 44].join('.');
  const linkLocalIp = [169, 254, 1, 10].join('.');
  const lanIpUrl = `http://${lanIp}:8080/`;
  const parsed = meshPairing.parsePairingLink(
    `persona://pair?url=https%3A%2F%2Fpub.example.ts.net%2F&token=jp_abc123&hub=hub-lan-1&fp=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&alt=http%3A%2F%2Fstudio.local%3A8080%2F&alt=https%3A%2F%2Fbackup.example.com%2F&alt=${encodeURIComponent(lanIpUrl)}&alt=https%3A%2F%2Fpub.example.ts.net%2F`
  );
  // Ordered HTTPS alternates first, then LAN HTTP fallbacks; deduplicated against primary url.
  assert.deepEqual(parsed.alt, [
    'https://backup.example.com/',
    'http://studio.local:8080/',
    lanIpUrl
  ]);

  // JSON pair-codes payload helper supports LAN IPv4 + ULA IPv6 and rejects untrusted/loopback/link-local HTTP.
  assert.deepEqual(
    meshPairing.parsePairCodeAltPayload({
      alt: ['http://[fd12:3456:789a::1]:8080/', 'https://edge.example.com/']
    }, ['https://edge.example.com']),
    ['http://[fd12:3456:789a::1]:8080/']
  );

  for (const badAlt of [
    'http://untrusted.invalid/',
    'http://127.0.0.1:8080/',
    'http://localhost:8080/',
    `http://${linkLocalIp}:8080/`,
    'http://[fe80::1]:8080/'
  ]) {
    assert.throws(() => meshPairing.normalizeAltCandidateUrl(badAlt), /invalid_pairing/);
  }

  // Candidate builder preserves TLS pin on HTTPS candidates and strips it on LAN HTTP & via candidates.
  const candidates = meshPairing.buildMeshRouteCandidates(
    'https://pub.example.ts.net/',
    ['http://studio.local:8080/', 'https://backup.example.com/'],
    ['https://via1.example.com/'],
    'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'
  );
  assert.equal(candidates[0].url, 'https://pub.example.ts.net/');
  assert.equal(candidates[0].pin, 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA');
  assert.equal(candidates[1].url, 'https://backup.example.com/');
  assert.equal(candidates[1].pin, 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA');
  assert.equal(candidates[2].url, 'http://studio.local:8080/');
  assert.equal(candidates[2].pin, '');
  assert.equal(candidates[3].url, 'https://via1.example.com/');
  assert.equal(candidates[3].pin, '');

  // Public HTTP with credentials/alternates stays rejected.
  assert.throws(
    () => new hubTransport.HubTransport(new hubTransport.EndpointConfig('http://untrusted.invalid/', 'hub-1', 'tok', '')),
    /credentials_require_https/
  );
  assert.throws(
    () => new hubTransport.EndpointConfig('https://pub.example.ts.net/', 'hub-1', 'tok', '', '', ['http://untrusted.invalid/']),
    /invalid_endpoint/
  );

  // End-to-end Pairing fallback over LAN HTTP alt when primary HTTPS is unavailable.
  globalThis.__w38dRcp = {
    Request: class {
      constructor(target, method, headers, body) {
        Object.assign(this, { target, method, headers, body, destination: null, configuration: null, cacheControl: null });
      }
    },
    createSession: () => ({
      close() {},
      cancel() {},
      async fetch(req) {
        if (req.target.startsWith('https://pub.example.ts.net')) {
          const err = new Error('unreachable');
          err.code = 2300007;
          throw err;
        }
        if (req.target === 'http://studio.local:8080/api/v1/health') {
          const buf = Buffer.from(JSON.stringify({ ok: true, hub_id: 'hub-lan-1', hub_name: 'Studio Hub' }), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        if (req.target === 'http://studio.local:8080/api/v1/auth/tokens' && req.method === 'POST') {
          const buf = Buffer.from(JSON.stringify({ id: 'dev-1', token: 'device-tok-lan' }), 'utf8');
          req.destination(buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength));
          return { statusCode: 200, headers: { 'content-type': 'application/json' } };
        }
        return { statusCode: 404, headers: {} };
      }
    })
  };
  try {
    const p = pairingMod.Pairing.parse(
      'persona://pair?url=https%3A%2F%2Fpub.example.ts.net%2F&token=jp_lan123&hub=hub-lan-1&fp=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&alt=http%3A%2F%2Fstudio.local%3A8080%2F'
    );
    const target = await p.inspect();
    assert.equal(target.baseUrl, 'http://studio.local:8080/');
    assert.equal(target.pin, '');
    const cfg = await p.redeem(target, 'My Phone');
    assert.equal(cfg.baseUrl, 'http://studio.local:8080/');
    assert.equal(cfg.pin, 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA');
    assert.deepEqual(cfg.alternateUrls, ['https://pub.example.ts.net/']);

    // HubTransport clears TLS pin only per plaintext LAN connection while keeping saved pin usable for HTTPS fallback.
    const lanTransport = new hubTransport.HubTransport(cfg);
    assert.equal(lanTransport.endpoint.scheme, 'http');
    const httpsFallbackTransport = new hubTransport.HubTransport(
      new hubTransport.EndpointConfig('https://pub.example.ts.net/', cfg.hubId, cfg.token, cfg.pin)
    );
    assert.equal(httpsFallbackTransport.endpoint.scheme, 'https');
    assert.throws(
      () => new hubTransport.HubTransport(
        new hubTransport.EndpointConfig('http://untrusted.invalid/', 'hub-1', '', 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA')
      ),
      /pin_requires_https/
    );
  } finally {
    delete globalThis.__w38dRcp;
  }
});

test('OnboardingReadiness skips configured hubs cleanly, settles closed against sleep dips, and resets on unpair', () => {
  const configuredSnapshot = {
    connected: true,
    demo: false,
    profileId: 'hub-configured',
    onlineMachineCount: 1,
    totalMachineCount: 1,
    firstMachineName: 'Studio-Mac',
    alertsEnabled: false,
    pushRegistered: false,
    conversationCount: 2,
    sessionCount: 3,
    hasSentMessage: true,
    hubSteps: [
      { id: 'computer', state: 'ok' },
      { id: 'first_message', state: 'ok' }
    ]
  };
  const initialReadiness = onboarding.computeOnboardingReadiness(configuredSnapshot, onboarding.defaultOnboardingPersistence());
  assert.equal(initialReadiness.steps[2].id, 'notifications');
  assert.equal(initialReadiness.steps[2].status, 'done');
  assert.equal(initialReadiness.allDone, true);
  assert.equal(initialReadiness.showHomeCard, false);

  const settled = onboarding.reconcileOnboardingChecklist(configuredSnapshot, onboarding.defaultOnboardingPersistence(), true, 123456);
  assert.equal(settled.phase, 'closed');
  assert.equal(settled.dismissed, true);

  // Later computer-sleep dip does not reopen settled checklist.
  const sleepingSnapshot = {
    ...configuredSnapshot,
    onlineMachineCount: 0,
    hubSteps: [{ id: 'computer', state: 'problem' }, { id: 'first_message', state: 'ok' }]
  };
  const stillClosed = onboarding.reconcileOnboardingChecklist(sleepingSnapshot, settled, true, 123999);
  assert.equal(stillClosed.phase, 'closed');
  const readAfterSleep = onboarding.computeOnboardingReadiness(sleepingSnapshot, stillClosed);
  assert.equal(readAfterSleep.showHomeCard, false);
  assert.equal(readAfterSleep.showSettingsRow, false);

  // Incomplete fresh hub enters engaged and keeps showing until done/dismissed.
  const freshSnapshot = {
    connected: true,
    demo: false,
    profileId: 'hub-new',
    onlineMachineCount: 0,
    totalMachineCount: 0,
    firstMachineName: '',
    alertsEnabled: false,
    pushRegistered: false,
    conversationCount: 1,
    sessionCount: 0,
    hasSentMessage: false,
    hubSteps: [{ id: 'computer', state: 'todo' }, { id: 'first_message', state: 'todo' }]
  };
  const engaged = onboarding.reconcileOnboardingChecklist(freshSnapshot, onboarding.defaultOnboardingPersistence(), true, 100);
  assert.equal(engaged.phase, 'engaged');
  assert.equal(onboarding.computeOnboardingReadiness(freshSnapshot, engaged).showHomeCard, true);

  // Unpair resets cleanly back to waiting.
  const reset = onboarding.resetOnboardingChecklistForUnpair();
  assert.equal(reset.phase, 'waiting');
  assert.equal(reset.dismissed, false);
  assert.equal(reset.completedAt, 0);
});

test('LabsSettings & SettingsCopy cover all 5 missing Labs controls, copy payloads/receipts, and 4-locale catalog parity', () => {
  // Intelligent UI v1 & Visual Answers Density optimistic payloads
  assert.deepEqual(labsSettings.buildIntelligentUIV1TogglePayload(true, false), {
    intelligent_ui_v1: true,
    expected_intelligent_ui_v1: false
  });
  assert.deepEqual(labsSettings.buildVisualAnswersDensityPayload('compact', 'auto'), {
    visual_answers_density: 'compact',
    expected_visual_answers_density: 'auto'
  });

  // owner_words_triage_enabled, verify_drawer, and preserved manager helpers
  assert.equal('isSettingsV2Supported' in labsSettings, false);
  assert.equal('buildSettingsV2TogglePayload' in labsSettings, false);
  assert.equal(labsSettings.isOwnerWordsTriageSupported({ owner_words_triage_enabled: false }), true);
  assert.equal(labsSettings.isOwnerWordsTriageSupported({}), false);
  assert.deepEqual(labsSettings.buildOwnerWordsTriageTogglePayload(true), { owner_words_triage_enabled: true });
  assert.equal(labsSettings.parseVerifyDrawerEnabled(labsSettings.serializeVerifyDrawerEnabled(true)), true);
  assert.equal(labsSettings.parseVerifyDrawerEnabled(labsSettings.serializeVerifyDrawerEnabled(false)), false);
  assert.equal(labsSettings.assistantProfilePathForManager('m work'), '/api/v1/assistant?manager=m%20work');
  assert.deepEqual(labsSettings.managerHeader('m work'), { 'X-Persona-Manager': 'm work' });

  // SettingsCopy entry gating (no settings_v2 flag), key portability & 16-target truncation
  assert.equal(settingsCopy.shouldShowSettingsCopyEntry(2), true);
  assert.equal(settingsCopy.shouldShowSettingsCopyEntry(1), false);
  assert.equal(settingsCopy.shouldShowSettingsCopyEntry(0), false);

  const manyManagers = Array.from({ length: 19 }, (_, idx) => ({
    id: idx === 0 ? 'm-src' : `m-${idx}`,
    name: `Assistant ${idx}`,
    online: idx !== 3
  }));
  const partitioned = settingsCopy.buildSettingsCopyTargets(manyManagers, 'm-src');
  assert.equal(partitioned.targets.length, 16);
  assert.equal(partitioned.truncatedCount, 2);
  assert.equal(partitioned.targets.some((m) => m.id === 'm-src'), false);

  const previewPayload = settingsCopy.buildSettingsCopyPreviewPayload(
    ['main_tasks_quiet', 'idle_auto_compact', 'not_portable'],
    ['m-1', 'm-1', 'm-2']
  );
  assert.deepEqual(previewPayload, {
    keys: ['main_tasks_quiet', 'idle_auto_compact'],
    targets: [{ manager: 'm-1' }, { manager: 'm-2' }]
  });

  const parsedResult = settingsCopy.parseSettingsCopyResult({
    source: 'm-src',
    source_revision: 'rev-src-1',
    source_values: [
      { key: 'main_tasks_quiet', value: true },
      { key: 'unknown_key', value: true }
    ],
    targets: [
      { manager: 'm-1', status: 'ok', revision: 'rev-t1', changed_keys: ['main_tasks_quiet'] },
      { manager: 'm-2', status: 'offline' },
      { manager: 'm-3', status: 'weird_status' }
    ]
  });
  assert.equal(parsedResult.source_values.length, 1);
  assert.deepEqual(settingsCopy.selectDefaultCopyTargets(parsedResult), ['m-1']);
  assert.equal(settingsCopy.countCopyDiffsByKey(parsedResult).main_tasks_quiet, 1);
  assert.equal(parsedResult.targets[2].status, 'unknown');

  const applyPayload = settingsCopy.buildSettingsCopyApplyPayload(
    ['main_tasks_quiet'],
    parsedResult.source_revision,
    [{ manager: 'm-1', revision: 'rev-t1' }]
  );
  assert.deepEqual(applyPayload, {
    keys: ['main_tasks_quiet'],
    source_revision: 'rev-src-1',
    targets: [{ manager: 'm-1', revision: 'rev-t1' }]
  });
  assert.equal(settingsCopy.settingsCopyErrorKey(409, 'configuration_conflict'), 'settings_copy_source_conflict');
  assert.equal(settingsCopy.settingsCopyErrorKey(404, ''), 'settings_copy_unavailable');
  assert.equal(settingsCopy.settingsCopyErrorKey(403, 'settings_v2_disabled'), 'settings_copy_unavailable');

  // Verify 4-locale JSON key parity & zero duplicate names in base/element/*.json
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = locales.map((loc) => {
    const fileUrl = new URL(`${loc}/element/wave38d_perf_labs_onboarding.json`, resRoot);
    const data = JSON.parse(readFileSync(fileUrl, 'utf8'));
    assert.ok(Array.isArray(data.string) && data.string.length >= 60);
    return data.string.map((entry) => {
      assert.equal(typeof entry.name, 'string');
      assert.ok(entry.value && entry.value.trim().length > 0, `empty value in ${loc}:${entry.name}`);
      return entry.name;
    }).sort();
  });
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual(keySets[i], keySets[0], `locale key mismatch for ${locales[i]}`);
  }

  const baseDir = new URL('base/element/', resRoot);
  const existingKeys = new Set();
  for (const name of readdirSync(baseDir)) {
    if (!name.endsWith('.json') || name === 'wave38d_perf_labs_onboarding.json') continue;
    const json = JSON.parse(readFileSync(new URL(name, baseDir), 'utf8'));
    for (const entry of json.string || []) {
      existingKeys.add(entry.name);
    }
  }
  for (const k of keySets[0]) {
    assert.equal(existingKeys.has(k), false, `duplicate resource key ${k}`);
  }
});

test('VerifyDrawer formatting, live subscription, offline Lab toggle error safety, and component A11y tags', () => {
  const content = verifyDrawerMod.buildVerifyDrawerContent(
    {
      id: 'todo-verify-1',
      title: 'Ship Wave 38D build',
      verdict: 'Checks look solid.',
      recommend: 'Accept',
      detail: 'Fallback note'
    },
    {
      id: 'todo-verify-1',
      title: 'Ship Wave 38D build',
      goal: 'Prepare release-candidate HAP and tests.',
      deliverables: [
        { label: 'Preview Screenshot', url: 'https://hub.example/screen.png', mime_type: 'image/png' },
        { label: 'CI Summary', url: 'https://hub.example/report' },
        '/tmp/build.log'
      ],
      supervision: {
        reviews: [
          {
            note: 'All [2958 host tests](https://example/run) passed cleanly! Second sentence explains **zero regressions** remained. Extra third sentence excluded.',
            checks: [
              { label: 'Unit tests', passed: true },
              { label: 'Release build', passed: true },
              { label: 'Screenshots', passed: false, detail: 'Optional follow-up' }
            ]
          }
        ]
      }
    }
  );
  assert.equal(content.title, 'Ship Wave 38D build');
  assert.deepEqual(content.summarySentences, [
    'All 2958 host tests passed cleanly!',
    'Second sentence explains zero regressions remained.'
  ]);
  assert.equal(content.goal, 'Prepare release-candidate HAP and tests.');
  assert.equal(content.deliverables.length, 3);
  assert.equal(content.deliverables[0].kind, 'image');
  assert.equal(content.deliverables[1].kind, 'link');
  assert.equal(content.deliverables[2].kind, 'file');
  assert.equal(content.passedCheckCount, 2);
  assert.equal(content.totalCheckCount, 3);

  const received = [];
  const off = labsSettings.subscribeVerifyDrawerChange((enabled) => received.push(enabled));
  labsSettings.notifyVerifyDrawerChange(true);
  off();
  labsSettings.notifyVerifyDrawerChange(false);
  assert.deepEqual(received, [true]);

  // Structural guardrails: offline repo() calls remain inside try/catch, cold GET is coalesced, settings_v2 switch & duplicate copy removed, and a11y tags exist.
  const labsSource = readFileSync(new URL('../entry/src/main/ets/components/LabsSettingsPage.ets', testDir), 'utf8');
  assert.doesNotMatch(labsSource, /toggleSettingsV2/);
  assert.doesNotMatch(labsSource, /SettingsCopySheet/);
  assert.match(labsSource, /toggleOwnerWordsTriage[\s\S]*?try\s*\{\s*const repo = owner\.repo\(\)/);
  assert.match(labsSource, /inFlightLoadPromise && this\.inFlightLoadKey === loadKey/);
  assert.equal(labsSource.includes('loadExtendedLabs('), false, 'LabsSettingsPage must not duplicate GET /api/v1/assistant');
  assert.match(labsSource, /accessibilityText\(tr\('labs_visual_answers_density_title'\)/);

  const copySheetSource = readFileSync(new URL('../entry/src/main/ets/components/SettingsCopySheet.ets', testDir), 'utf8');
  assert.match(copySheetSource, /accessibilityGroup\(true\)[\s\S]*?accessibilityText\(this\.keyRowAccessibilityText\(key\)\)/);
  assert.match(copySheetSource, /accessibilityGroup\(true\)[\s\S]*?accessibilityText\(this\.targetRowAccessibilityText\(target\)\)/);
  assert.match(copySheetSource, /previewUnavailable[\s\S]*?settings_copy_unavailable/);

  const appearanceSource = readFileSync(new URL('../entry/src/main/ets/components/PhoneAppearanceSettings.ets', testDir), 'utf8');
  assert.match(appearanceSource, /accessibilityGroup\(true\)[\s\S]*?accessibilityText\(tr\('settings_copy_to_others'\)/);
});

test('Step 2: Conversation & MessagePictureBlock plumb sourceMachine, imageVersion, and width bounds for ?preview=N', async () => {
  // Transcript item metadata helpers extract logical source_machine and image.version.
  assert.equal(
    galleryMod.transcriptItemSourceMachine({ id: 'img-1', source_machine: 'worker-mac-2' }),
    'worker-mac-2'
  );
  assert.equal(
    galleryMod.transcriptItemImageVersion({ id: 'img-1', image: { version: 'vhash-123' } }),
    'vhash-123'
  );
  assert.equal(
    galleryMod.transcriptItemImageVersion({ id: 'fold-1', version: 'vhash-fold' }),
    'vhash-fold'
  );

  // Grouped user image entries carry per-item sourceMachine and imageVersion through messageAttachmentImages.
  const imgMsg0 = new wireMod.ChatMessage('msg#0', 'user', '');
  imgMsg0.ownerTarget = 'conv:main';
  imgMsg0.itemId = 'msg#0';
  imgMsg0.imageId = 'img-0';
  imgMsg0.sourceMachine = 'worker-mac-2';
  imgMsg0.imageVersion = 'v-zero';
  imgMsg0.imageMeta['img-0'] = { sourceMachine: 'worker-mac-2', imageVersion: 'v-zero' };

  const imgMsg1 = new wireMod.ChatMessage('msg#1', 'user', '');
  imgMsg1.ownerTarget = 'conv:main';
  imgMsg1.itemId = 'msg#1';
  imgMsg1.imageId = 'img-1';
  imgMsg1.sourceMachine = 'worker-mac-3';
  imgMsg1.imageVersion = 'v-one';
  imgMsg1.imageMeta['img-1'] = { sourceMachine: 'worker-mac-3', imageVersion: 'v-one' };

  const anchorMsg = new wireMod.ChatMessage('msg#2', 'user', 'Check both photos');
  anchorMsg.ownerTarget = 'conv:main';
  anchorMsg.itemId = 'msg#2';

  const grouped = galleryMod.groupUserImages([imgMsg0, imgMsg1, anchorMsg]);
  assert.equal(grouped.length, 1);
  const attachments = galleryMod.messageAttachmentImages(grouped[0], 'conv:main');
  assert.equal(attachments.length, 2);
  assert.equal(attachments[0].itemId, 'img-0');
  assert.equal(attachments[0].sourceMachine, 'worker-mac-2');
  assert.equal(attachments[0].imageVersion, 'v-zero');
  assert.equal(attachments[1].itemId, 'img-1');
  assert.equal(attachments[1].sourceMachine, 'worker-mac-3');
  assert.equal(attachments[1].imageVersion, 'v-one');

  // Verify loadMessageImage uses ?preview=384&v=<version> when the logical sourceMachine supports session_image_preview.
  const requestedRoutes = [];
  const pngBytes = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 13, 10, 26, 10, 0, 0, 0, 0]).buffer;
  const mockModel = {
    connected: true,
    profile: { id: 'hub-1' },
    selected: { kind: 'session', id: 'sess-1', session: 'sess-1', machine: 'primary-mac', state: 'online', path: '/repo' },
    directoryMachines: [
      wireMod.ResourceRow.from({ id: 'primary-mac', online: true }, 'machine'),
      wireMod.ResourceRow.from({ id: 'worker-mac-2', online: true, session_image_preview: true }, 'machine')
    ],
    machines: [],
    repo() { return this._repo; },
    _repo: {
      transport: {
        async requestBytes(route) {
          requestedRoutes.push(route);
          return { data: pngBytes, contentType: 'image/png' };
        }
      }
    },
    connectionGeneration() { return 1; },
    scope() { return 'hub-1:'; },
    target() { return 'conv:main'; },
    owns() { return true; }
  };
  const loadedPreview = await messageImage.loadMessageImage(
    mockModel,
    attachments[0].itemId,
    '',
    true,
    384,
    attachments[0].sourceMachine,
    attachments[0].imageVersion
  );
  assert.equal(loadedPreview.original, false);
  assert.equal(
    requestedRoutes[0],
    '/api/v1/sessions/primary-mac/sess-1/items/img-0/image?preview=384&v=v-zero'
  );

  // Verify the host passes the live row through to the gallery and thumbnail renderers.
  const hostSource = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', testDir), 'utf8');
  assert.match(hostSource, /ConversationMessageRow\(\{[^}]*line:\s*entry\.item,/);
  const convSource = readFileSync(new URL('../entry/src/main/ets/components/ConversationMessageRow.ets', testDir), 'utf8');
  assert.match(convSource, /workImages[\s\S]*?maximumThumbnailWidth:[\s\S]*?maximumThumbnailHeight:[\s\S]*?sourceMachine:\s*transcriptItemSourceMachine\(item\)[\s\S]*?imageVersion:\s*transcriptItemImageVersion\(item\)/);
  assert.match(convSource, /@Computed get sources\(\)[^{]*\{\s*return messageAttachmentImages\(this\.line\.message!, this\.messages\.model\.target\(\)\)/);
  assert.match(convSource, /MessagePictureBlock\(\{[^}]*sources:\s*this\.sources,/);

  const blockSource = readFileSync(new URL('../entry/src/main/ets/components/MessagePictureBlock.ets', testDir), 'utf8');
  assert.match(blockSource, /TranscriptImage\(\{[\s\S]*?maximumThumbnailWidth:[\s\S]*?sourceMachine:\s*source\.sourceMachine \|\| ''[\s\S]*?imageVersion:\s*source\.imageVersion \|\| ''/);
});
