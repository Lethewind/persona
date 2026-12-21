import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire, registerHooks, stripTypeScriptTypes } from 'node:module';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '..', '..');
const etsRoot = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets');
const resourcesRoot = path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'resources');
const ohosTestRoot = path.join(repoRoot, 'harmony', 'entry', 'src', 'ohosTest', 'ets');

registerHooks({
  resolve(specifier, context, next) {
    if (
      context.parentURL?.endsWith('.ets') &&
      [
        '../core/OutboundSenders',
        '../core/ChatDiagnostics',
        '../core/TransportPolicy',
        '../core/SurfaceStream',
        '../core/DecisionEvidenceState',
        '../core/ViewExpr',
        '../core/FeedTailProtocol',
        '../core/ExecutionPermission'
      ].includes(specifier)
    ) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = fs.readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const require = createRequire(import.meta.url);
const {
  computePlanStartReadiness,
  isOwnerConfirmablePreview,
  normalizeConfirmUnverifiedIndices,
  ownerConfirmModeForRow,
  ownerConfirmedRowIndices,
  parsePlanPermissionReview,
  parseTaskPermissionPreview,
  permissionBlockedReasonKey,
  previewToWireObject
} = require(path.join(etsRoot, 'core', 'ExecutionPermission.ts'));

const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');

function readText(filePath) {
  return fs.readFileSync(filePath, 'utf8');
}

function readStringMap(locale) {
  const data = JSON.parse(readText(path.join(resourcesRoot, locale, 'element', 'string.json')));
  const map = new Map();
  for (const entry of data.string) {
    assert.equal(map.has(entry.name), false, `duplicate string key ${entry.name} in ${locale}`);
    map.set(entry.name, entry.value);
  }
  return map;
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function unverifiedPerm(overrides = {}) {
  return {
    requested: 'bypassPermissions',
    effective: '',
    source: 'role',
    reason: 'unverified',
    owner_confirmable: true,
    revision: 'rev-a',
    allowed_modes: ['bypassPermissions'],
    machine: 'mac-studio',
    workspace: '/work/repo',
    launcher: 'claude-wrap',
    agent: 'claude',
    ...overrides
  };
}

function makePlanRecord(id, overrides = {}) {
  return {
    id,
    conversation: 'conv-1',
    manager: 'work',
    state: 'open',
    tasks: [
      { id: `${id}-t0`, title: 'Task 0', machine: 'mac-studio', cwd: '/work/repo', permission: 'bypassPermissions' }
    ],
    ...overrides
  };
}

async function openFeedWithPlans(handler, options = {}) {
  const row = new ResourceRow('conv-1', 'Conversation', 'conversation');
  row.manager = 'work';
  const plans = options.plans || [makePlanRecord('plan-a'), makePlanRecord('plan-b')];
  const state = {
    epoch: 7,
    manager: 'work',
    canApprove: true,
    selected: row,
    blocked: new Set(),
    features: options.features ?? ['permissions.task-plan-preview'],
    repository: undefined,
    handlers: []
  };
  const repository = {
    owner: state.manager,
    calls: [],
    async call(reqPath, method = 'GET', body = {}, op = '', admit) {
      const call = { path: reqPath, method, body, op, admit, repository: this };
      this.calls.push(call);
      if (reqPath.includes('/plans?') || reqPath.endsWith('/plans')) {
        return { plans };
      }
      if (method === 'GET' && /\/task-plans\/[^/?]+/.test(reqPath)) {
        const pid = reqPath.split('?')[0].split('/').pop();
        const found = plans.find((p) => p.id === pid);
        return found ? { plan: found } : {};
      }
      if (reqPath.includes('/todos')) {
        return { todos: [] };
      }
      if (reqPath.includes('/feed')) {
        return { items: [], next_cursor: '' };
      }
      if (handler) {
        return handler(call, state);
      }
      return {};
    }
  };
  state.repository = repository;
  const model = {
    profile: { manager: state.manager },
    sessions: [],
    machines: [],
    features: state.features,
    scope() { return 'hub:' + state.manager; },
    connectionGeneration() { return state.epoch; },
    owns(generation, scope) { return generation === state.epoch && scope === this.scope(); },
    target(targetRow = state.selected) {
      return JSON.stringify([this.scope(), targetRow.kind, targetRow.machine, targetRow.id]);
    },
    repo() { return state.repository; },
    canApprove() { return state.canApprove; },
    operationBlocked(reqPath) { return state.blocked.has(reqPath); },
    machineName(id) { return id; },
    observeEvents(fn) {
      state.handlers.push(fn);
      return () => { state.handlers = state.handlers.filter((v) => v !== fn); };
    }
  };
  const feed = new AssistantFeedModel();
  await feed.open(model, row, false);
  // Seed plans as fresh/open in scope so planCanStart and preview/start routes are admitted.
  const planMap = {};
  const freshIds = [];
  for (const p of plans) {
    planMap[p.id] = p;
    freshIds.push(p.id);
  }
  feed.plans = planMap;
  feed.freshPlanIds = freshIds;
  feed.hasLoaded = true;
  repository.calls.length = 0;
  return { feed, repository, model, state };
}

test('Wave 80: ExecutionPermission owner_confirmable parsing, round-trip, and edge cases', () => {
  const validRaw = unverifiedPerm({ host: 'herdr', model: 'sonnet' });
  const valid = parseTaskPermissionPreview(validRaw);
  assert.equal(valid.owner_confirmable, true);
  assert.equal(isOwnerConfirmablePreview(valid), true);
  assert.equal(permissionBlockedReasonKey('unverified'), 'perm_reason_unverified');
  assert.equal(previewToWireObject(valid).owner_confirmable, true);
  assert.equal(ownerConfirmModeForRow(valid, ''), 'bypassPermissions');
  assert.equal(ownerConfirmModeForRow(valid, 'auto'), 'auto');

  // Non-boolean truthy and explicit false canonicalize to absent on the wire
  const stringTrue = parseTaskPermissionPreview({ ...validRaw, owner_confirmable: 'true' });
  assert.equal(stringTrue.owner_confirmable, undefined);
  assert.equal(Object.hasOwn(previewToWireObject(stringTrue), 'owner_confirmable'), false);
  assert.equal(isOwnerConfirmablePreview(stringTrue), false);

  const explicitFalse = parseTaskPermissionPreview({ ...validRaw, owner_confirmable: false });
  assert.equal(explicitFalse.owner_confirmable, undefined);
  assert.equal(Object.hasOwn(previewToWireObject(explicitFalse), 'owner_confirmable'), false);
  assert.equal(isOwnerConfirmablePreview(explicitFalse), false);

  // Blocked reasons other than unverified are never owner-confirmable
  assert.equal(isOwnerConfirmablePreview({ ...valid, reason: 'readonly' }), false);
  assert.equal(isOwnerConfirmablePreview({ ...valid, reason: 'unsupported' }), false);
  assert.equal(isOwnerConfirmablePreview({ ...valid, reason: '' }), false);

  // Plan mode and missing revision are never owner-confirmable
  assert.equal(isOwnerConfirmablePreview({ ...valid, requested: 'plan' }), false);
  assert.equal(isOwnerConfirmablePreview({ ...valid, requested: '' }), false);
  assert.equal(isOwnerConfirmablePreview({ ...valid, revision: '   ' }), false);

  // normalizeConfirmUnverifiedIndices deduplicates, sorts ascending, and drops invalid indices
  assert.deepEqual(
    normalizeConfirmUnverifiedIndices([3, -1, 0, 3, 1.5, Number.NaN, Number.POSITIVE_INFINITY, 1]),
    [0, 1, 3]
  );
  assert.deepEqual(normalizeConfirmUnverifiedIndices(undefined), []);
  assert.deepEqual(normalizeConfirmUnverifiedIndices([]), []);
});

test('Wave 80: Revision-pinned owner confirmation and PlanStartReadiness transitions', () => {
  const review = parsePlanPermissionReview({
    permissions: [
      unverifiedPerm({ revision: 'rev-a' }),
      {
        requested: 'auto',
        effective: '',
        source: 'role',
        reason: 'readonly',
        owner_confirmable: false,
        revision: 'rev-b',
        allowed_modes: [],
        machine: 'm1',
        workspace: '/repo',
        launcher: 'codex',
        agent: 'codex'
      },
      {
        requested: 'default',
        effective: 'default',
        source: 'global',
        revision: 'rev-c',
        allowed_modes: ['default'],
        machine: 'm1',
        workspace: '/repo',
        launcher: 'codex',
        agent: 'codex'
      }
    ],
    ready_count: 1,
    blocked_count: 2
  });

  assert.deepEqual(computePlanStartReadiness(review, 3, {}), {
    readyCount: 1,
    blockedCount: 2,
    confirmedIndices: [],
    allBlocked: false
  });
  assert.deepEqual(ownerConfirmedRowIndices(review, { '0': 'rev-old', '1': 'rev-b' }), []);
  assert.deepEqual(computePlanStartReadiness(review, 3, { '0': 'rev-old', '1': 'rev-b' }), {
    readyCount: 1,
    blockedCount: 2,
    confirmedIndices: [],
    allBlocked: false
  });
  assert.deepEqual(ownerConfirmedRowIndices(review, { '0': 'rev-a', '1': 'rev-b' }), [0]);
  assert.deepEqual(computePlanStartReadiness(review, 3, { '0': 'rev-a', '1': 'rev-b' }), {
    readyCount: 2,
    blockedCount: 1,
    confirmedIndices: [0],
    allBlocked: false
  });
  assert.deepEqual(computePlanStartReadiness(review, 1, {}), {
    readyCount: 0,
    blockedCount: 1,
    confirmedIndices: [],
    allBlocked: true
  });
  assert.deepEqual(computePlanStartReadiness(review, 1, { '0': 'rev-a' }), {
    readyCount: 1,
    blockedCount: 0,
    confirmedIndices: [0],
    allBlocked: false
  });
});

test('Wave 80 (W80-R1-F03): AssistantFeedModel confirmation mutation isolation and close() scope reset', async () => {
  const { feed } = await openFeedWithPlans();

  feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-A');
  feed.setPlanOwnerConfirmed('plan-a', 1, 'rev-B');
  feed.setPlanOwnerConfirmed('plan-b', 0, 'rev-C');

  // Undo A/0 only; A/1 and B/0 stay intact
  feed.setPlanOwnerConfirmed('plan-a', 0, '');
  assert.deepEqual(feed.planOwnerConfirmedFor('plan-a'), { '1': 'rev-B' });
  assert.deepEqual(feed.planOwnerConfirmedFor('plan-b'), { '0': 'rev-C' });

  // Populate all permission maps and close() -> clearState()
  feed.planPermissionPreviews = { 'plan-a': { permissions: [unverifiedPerm()] } };
  feed.planPermissionLoading = { 'plan-a': true };
  feed.planPermissionErrors = { 'plan-a': 'perm_preview_failed' };
  feed.planPermissionChanged = { 'plan-a': true };
  feed.planPermissionOverrides = { 'plan-a': { '0': 'auto' } };
  feed.close();

  assert.deepEqual(feed.planPermissionPreviews, {});
  assert.deepEqual(feed.planPermissionLoading, {});
  assert.deepEqual(feed.planPermissionErrors, {});
  assert.deepEqual(feed.planPermissionChanged, {});
  assert.deepEqual(feed.planPermissionOverrides, {});
  assert.deepEqual(feed.planOwnerConfirmed, {});
});

test('Wave 80 (W80-R1-F01): previewPlanPermissions invalidates on refresh/failure and protects against stale races', async () => {
  // 1) Successful refresh clears prior confirmations
  {
    const { feed } = await openFeedWithPlans(async () => ({
      permissions: [unverifiedPerm({ revision: 'rev-new' })],
      ready_count: 0,
      blocked_count: 1
    }));
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-old');
    assert.equal(await feed.previewPlanPermissions('plan-a'), true);
    assert.deepEqual(feed.planOwnerConfirmedFor('plan-a'), {});
  }

  // 2) Failed refresh clears prior confirmations and sets error
  {
    const { feed } = await openFeedWithPlans(async () => {
      throw new Error('network down');
    });
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-old');
    assert.equal(await feed.previewPlanPermissions('plan-a'), false);
    assert.deepEqual(feed.planOwnerConfirmedFor('plan-a'), {});
    assert.equal(feed.planPermissionErrors['plan-a'], 'perm_preview_failed');
  }

  // 3) Failed override refresh clears unrelated confirmed rows on same plan
  {
    const { feed } = await openFeedWithPlans(async () => {
      throw new Error('override preview failed');
    });
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-a');
    feed.setPlanOwnerConfirmed('plan-a', 1, 'rev-b');
    feed.setPlanPermissionOverride('plan-a', 0, 'auto');
    await new Promise((r) => setTimeout(r, 10));
    assert.deepEqual(feed.planOwnerConfirmedFor('plan-a'), {});
    assert.equal(feed.planPermissionErrors['plan-a'], 'perm_preview_failed');
  }

  // 4) Deferred race: stale A resolving MUST NOT overwrite B's preview or clear B's confirmation
  {
    const dA = deferred();
    const dB = deferred();
    let count = 0;
    const { feed } = await openFeedWithPlans(async () => {
      count++;
      return count === 1 ? dA.promise : dB.promise;
    });
    const pA = feed.previewPlanPermissions('plan-a');
    const pB = feed.previewPlanPermissions('plan-a');
    dB.resolve({ permissions: [unverifiedPerm({ revision: 'rev-B' })], ready_count: 0, blocked_count: 1 });
    assert.equal(await pB, true);
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-B');
    dA.resolve({ permissions: [unverifiedPerm({ revision: 'rev-A' })], ready_count: 0, blocked_count: 1 });
    assert.equal(await pA, false);
    assert.equal(feed.planPermissionPreviews['plan-a'].permissions[0].revision, 'rev-B');
    assert.deepEqual(feed.planOwnerConfirmedFor('plan-a'), { '0': 'rev-B' });
  }

  // 5) Deferred race: stale A rejecting MUST NOT clear B's confirmation or set error
  {
    const dA = deferred();
    const dB = deferred();
    let count = 0;
    const { feed } = await openFeedWithPlans(async () => {
      count++;
      return count === 1 ? dA.promise : dB.promise;
    });
    const pA = feed.previewPlanPermissions('plan-a');
    const pB = feed.previewPlanPermissions('plan-a');
    dB.resolve({ permissions: [unverifiedPerm({ revision: 'rev-B' })], ready_count: 0, blocked_count: 1 });
    assert.equal(await pB, true);
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-B');
    dA.reject(new Error('stale failure'));
    assert.equal(await pA, false);
    assert.deepEqual(feed.planOwnerConfirmedFor('plan-a'), { '0': 'rev-B' });
    assert.equal(feed.planPermissionErrors['plan-a'], undefined);
  }

  // 6) Scope switch (close) during in-flight preview never restores state
  {
    const dA = deferred();
    const { feed } = await openFeedWithPlans(async () => dA.promise);
    const pA = feed.previewPlanPermissions('plan-a');
    feed.close();
    dA.resolve({ permissions: [unverifiedPerm({ revision: 'rev-stale' })], ready_count: 0, blocked_count: 1 });
    assert.equal(await pA, false);
    assert.deepEqual(feed.planPermissionPreviews, {});
    assert.deepEqual(feed.planOwnerConfirmed, {});
  }
});

test('Wave 80 (W80-R1-F02): startPlan validates confirm_unverified boundary and captures exact wire body', async () => {
  const validSnapshot = [unverifiedPerm({ revision: 'rev-a' })];
  const readonlySnapshot = [unverifiedPerm({ reason: 'readonly', revision: 'rev-ro' })];
  const notConfirmableSnapshot = [unverifiedPerm({ owner_confirmable: false, revision: 'rev-nc' })];
  const noRevisionSnapshot = [unverifiedPerm({ revision: '' })];
  const planModeSnapshot = [unverifiedPerm({ requested: 'plan', revision: 'rev-plan' })];

  // Valid confirmed row [0] -> emitted on permission-start
  {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/permission-start')) {
        return { plan: { ...makePlanRecord('plan-a'), state: 'started' } };
      }
      return {};
    });
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-a');
    const ok = await feed.startPlan('plan-a', false, undefined, '', validSnapshot, false, [0]);
    assert.equal(ok, true);
    const startCall = repository.calls.find((c) => c.path.endsWith('/permission-start'));
    assert.ok(startCall, 'expected permission-start POST');
    assert.equal(startCall.method, 'POST');
    assert.deepEqual(startCall.body.confirm_unverified, [0]);
  }

  // Duplicate valid index [0, 0] -> deduplicated to [0]
  {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/permission-start')) {
        return { plan: { ...makePlanRecord('plan-a'), state: 'started' } };
      }
      return {};
    });
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-a');
    assert.equal(await feed.startPlan('plan-a', false, undefined, '', validSnapshot, false, [0, 0]), true);
    const startCall = repository.calls.find((c) => c.path.endsWith('/permission-start'));
    assert.deepEqual(startCall.body.confirm_unverified, [0]);
  }

  // Empty array [] and undefined -> confirm_unverified key omitted completely
  for (const arg of [[], undefined]) {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/permission-start')) {
        return { plan: { ...makePlanRecord('plan-a'), state: 'started' } };
      }
      return {};
    });
    assert.equal(await feed.startPlan('plan-a', false, undefined, '', validSnapshot, false, arg), true);
    const startCall = repository.calls.find((c) => c.path.endsWith('/permission-start'));
    assert.equal(Object.hasOwn(startCall.body, 'confirm_unverified'), false);
  }

  // Legacy non-permission start (feature off or no snapshot) -> confirm_unverified omitted
  {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/start')) {
        return { plan: { ...makePlanRecord('plan-a'), state: 'started' } };
      }
      return {};
    }, { features: [] });
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-a');
    assert.equal(await feed.startPlan('plan-a', false, undefined, '', validSnapshot, false, [0]), true);
    const startCall = repository.calls.find((c) => c.path.endsWith('/start'));
    assert.ok(startCall, 'expected legacy /start POST');
    assert.equal(Object.hasOwn(startCall.body, 'confirm_unverified'), false);
  }

  // Fail-closed boundary rejections: zero repository calls sent
  const invalidCases = [
    ['out-of-range', validSnapshot, 'rev-a', [0, 999]],
    ['negative', validSnapshot, 'rev-a', [-1]],
    ['readonly row', readonlySnapshot, 'rev-ro', [0]],
    ['owner_confirmable false', notConfirmableSnapshot, 'rev-nc', [0]],
    ['missing revision', noRevisionSnapshot, 'rev-a', [0]],
    ['plan mode', planModeSnapshot, 'rev-plan', [0]],
    ['stale stored revision', validSnapshot, 'rev-stale', [0]],
    ['empty string', validSnapshot, 'rev-a', ''],
    ['zero-length object', validSnapshot, 'rev-a', { length: 0 }],
    ['empty typed array', validSnapshot, 'rev-a', new Uint8Array(0)],
    ['non-empty string', validSnapshot, 'rev-a', '0'],
    ['fractional index', validSnapshot, 'rev-a', [0.5]],
    ['NaN index', validSnapshot, 'rev-a', [Number.NaN]],
    ['infinite index', validSnapshot, 'rev-a', [Number.POSITIVE_INFINITY]],
    ['string index', validSnapshot, 'rev-a', ['0']]
  ];
  for (const [label, snapshot, storedRev, indices] of invalidCases) {
    const { feed, repository } = await openFeedWithPlans();
    feed.setPlanOwnerConfirmed('plan-a', 0, storedRev);
    const ok = await feed.startPlan('plan-a', false, undefined, '', snapshot, false, indices);
    assert.equal(ok, false, `${label}: startPlan must fail closed`);
    assert.equal(repository.calls.filter((c) => c.method === 'POST').length, 0, `${label}: must not send POST request`);
    assert.equal(feed.planActionErrors['plan-a'], 'request_updated', `${label}: expected request_updated error`);
  }
});

test('Wave 80: AssistantCards governed interactive confirm/undo UI wiring and 4-locale strings', () => {
  const cardsSrc = readText(path.join(etsRoot, 'components', 'AssistantCards.ets'));
  assert.match(cardsSrc, /isOwnerConfirmablePreview/);
  assert.match(cardsSrc, /ownerConfirmModeForRow/);
  assert.match(cardsSrc, /private confirm\(item: Record<string, Object>, index: number\): void/);
  assert.match(cardsSrc, /private cancel\(item: Record<string, Object>, index: number\): void/);
  assert.match(cardsSrc, /\.id\('plan\.task\.permission\.confirm'\)/);
  assert.match(cardsSrc, /\.onClick\(\(\) => this\.confirm\(item, index\)\)/);
  assert.match(cardsSrc, /\.id\('plan\.task\.permission\.confirm\.undo'\)/);
  assert.match(cardsSrc, /\.onClick\(\(\) => this\.cancel\(item, index\)\)/);
  assert.match(cardsSrc, /readiness\.confirmedIndices/);

  const keys = [
    ['perm_reason_unverified', ['{machine}']],
    ['perm_unverified_confirm_note', []],
    ['perm_unverified_confirm_action', ['{mode}']],
    ['perm_unverified_confirmed_status', ['{mode}']]
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const map = readStringMap(locale);
    for (const [key, placeholders] of keys) {
      const value = map.get(key);
      assert.equal(typeof value, 'string', `missing ${key} in ${locale}`);
      assert.ok(value.trim().length > 0, `empty ${key} in ${locale}`);
      for (const ph of placeholders) {
        assert.ok(value.includes(ph), `missing placeholder ${ph} for ${key} in ${locale}: ${value}`);
      }
    }
    assert.ok((map.get('undo') || '').trim().length > 0, `missing undo key in ${locale}`);
  }
});

test('Wave 80 (R3-F01): scrollSearchContainers uses cooperative deadline before accepting late hits', async () => {
  const w79Src = readText(path.join(ohosTestRoot, 'test', 'Wave79Acceptance.test.ets'));
  assert.match(w79Src, /async function scrollSearchContainers\([\s\S]*?deadline: number = Number\.POSITIVE_INFINITY/);
  assert.match(w79Src, /scrollSearchContainers\(driver, 'List', matcher, step, true, deadline\)/);
  assert.match(w79Src, /scrollSearchContainers\(driver, 'Scroll', matcher, step, true, deadline\)/);

  const fnBody = w79Src.slice(
    w79Src.indexOf('async function scrollSearchContainers'),
    w79Src.indexOf('async function waitOrScrollForId')
  );
  const hitPos = fnBody.indexOf('if (hit) return hit;');
  const postScrollDeadlinePos = fnBody.indexOf('if (Date.now() >= deadline) return undefined;', fnBody.indexOf('scroller.scrollSearch'));
  assert.ok(postScrollDeadlinePos > 0 && hitPos > postScrollDeadlinePos, 'deadline check must precede returning hit');
  assert.ok((fnBody.match(/Date\.now\(\) >= deadline/g) || []).length >= 5, 'expected pre/post deadline guards inside scrollSearchContainers');

  const waitBody = w79Src.slice(
    w79Src.indexOf('async function waitOrScrollForId'),
    w79Src.indexOf('async function dismissPermissionDialogs')
  );
  const directCallPos = waitBody.indexOf('const direct = await tryFindId(');
  const directDeadlinePos = waitBody.indexOf('if (Date.now() >= deadline) return undefined;', directCallPos);
  const directReturnPos = waitBody.indexOf('if (direct) return direct;', directCallPos);
  assert.ok(directDeadlinePos > directCallPos && directReturnPos > directDeadlinePos, 'direct lookup deadline check must precede return');

  const swipeFindPos = waitBody.indexOf('const hit = await driver.findComponent(matcher);');
  const swipeDeadlinePos = waitBody.indexOf('if (Date.now() >= deadline) return undefined;', swipeFindPos);
  const swipeReturnPos = waitBody.indexOf('if (hit) return hit;', swipeFindPos);
  assert.ok(swipeDeadlinePos > swipeFindPos && swipeReturnPos > swipeDeadlinePos, 'swipe fallback deadline check must precede return');

  const finalCallPos = waitBody.indexOf('const finalHit = await tryFindId(');
  const finalDeadlinePos = waitBody.indexOf('if (Date.now() >= deadline) return undefined;', finalCallPos);
  const finalReturnPos = waitBody.indexOf('return finalHit;', finalCallPos);
  assert.ok(finalDeadlinePos > finalCallPos && finalReturnPos > finalDeadlinePos, 'final lookup deadline check must precede return');
  let now = 0;
  let visited = 0;
  const searchDurations = [10000, 10000, 10000];
  const deadline = now + 20000;
  const simScrollSearchContainers = async () => {
    if (now >= deadline) return undefined;
    for (let i = 0; i < searchDurations.length; i++) {
      if (now >= deadline) return undefined;
      visited++;
      now += searchDurations[i];
      const hit = i === 1 ? { late: true } : undefined;
      if (now >= deadline) return undefined;
      if (hit) return hit;
    }
    return undefined;
  };
  now += 2000;
  const result = await simScrollSearchContainers();
  assert.equal(result, undefined, 'late hit arriving after deadline must be rejected');
  assert.equal(visited, 2, '3rd container must never start once deadline is exhausted');
  assert.equal(now, 22000);
});

test('Wave 80b: pinned task-tray Start routes through permission-start, ready-only, edits, and confirm_unverified', async () => {
  const cards = readText(path.join(etsRoot, 'components', 'AssistantCards.ets'));
  const names = [
    'pinnedTrayPlan',
    'trayPlanAction',
    'startReviewedPlan',
    'planReviewFor',
    'trayPlanAllBlocked',
    'trayPlanCanStart',
    'trayPlanStartLabel'
  ];
  const members = names.map((name) => {
    const match = cards.match(new RegExp('^  (?:private |@Computed get )' + name + '\\([^]*?^  }', 'm'));
    assert.ok(match, `missing method ${name} in AssistantCards.ets`);
    return match[0].replace('@Computed get ', 'get ');
  }).join('\n');
  const fakeTr = (key) => {
    const map = {
      perm_start_ready_only: 'Start {n} ready',
      perm_resume_button: 'Resume {n}',
      tray_plan_start_many: 'Start {count} tasks',
      tray_plan_start: 'Start task'
    };
    return map[key] || key;
  };
  const Harness = new Function(
    'Wire',
    'parsePlanPermissionReview',
    'computePlanStartReadiness',
    'previewToWireObject',
    'tr',
    'return ' + stripTypeScriptTypes('class Tray {\n' + members + '\n}')
  )(Wire, parsePlanPermissionReview, computePlanStartReadiness, previewToWireObject, fakeTr);

  // Instrument startPlan() to capture and await the exact promise deterministically (no fixed-delay sleep)
  function trackStartCalls(feed) {
    const pending = [];
    const orig = feed.startPlan.bind(feed);
    feed.startPlan = (...args) => {
      const p = orig(...args);
      pending.push(p);
      return p;
    };
    return {
      count: () => pending.length,
      async waitAll() {
        await Promise.all(pending);
      }
    };
  }
  const twoTaskPlan = makePlanRecord('plan-a', {
    tasks: [
      { id: 'plan-a-t0', title: 'Task 0', machine: 'mac-studio', cwd: '/work/repo', permission: 'bypassPermissions' },
      { id: 'plan-a-t1', title: 'Task 1', machine: 'mac-studio', cwd: '/work/repo', permission: 'default' }
    ]
  });
  const readyRow = (overrides = {}) => ({
    requested: 'default',
    effective: 'default',
    source: 'global',
    revision: 'rev-ready',
    allowed_modes: ['default'],
    machine: 'mac-studio',
    workspace: '/work/repo',
    launcher: 'codex',
    agent: 'codex',
    ...overrides
  });

  function makeTray(feed, entry) {
    const scope = 'hub:work/conv-1';
    const tray = new Harness();
    Object.assign(tray, {
      active: true,
      trayOpen: true,
      trayBucket: 'needs',
      trayOwner: scope,
      trayScope: () => scope,
      trayRows: [entry],
      expandedEntry: entry.key(),
      feed
    });
    return { tray, scope };
  }

  // 1) Multi-task plan: row 0 unverified owner_confirmable, row 1 ready (before and after confirming row 0)
  for (const confirmFirst of [false, true]) {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/permission-start')) {
        return { plan: { ...twoTaskPlan, state: 'started' } };
      }
      if (call.path.endsWith('/permission-preview')) {
        return {
          permissions: [unverifiedPerm({ revision: 'rev-a' }), readyRow()],
          ready_count: 1,
          blocked_count: 1
        };
      }
      return {};
    }, { plans: [twoTaskPlan] });
    feed.planPermissionPreviews = {
      'plan-a': {
        permissions: [unverifiedPerm({ revision: 'rev-a' }), readyRow()],
        ready_count: 1,
        blocked_count: 1
      }
    };
    const entry = {
      id: 'plan-a',
      kind: 'plan',
      bucket: 'needs',
      data: twoTaskPlan,
      key: () => 'plan:plan-a'
    };
    const { tray, scope } = makeTray(feed, entry);
    if (confirmFirst) {
      feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-a');
      feed.planPermissionOverrides = { 'plan-a': { '1': 'auto' } };
      assert.equal(tray.trayPlanAllBlocked(entry), false);
      assert.equal(tray.trayPlanCanStart(entry), true);
      assert.equal(tray.trayPlanStartLabel(entry), 'Start 2 tasks');
    } else {
      assert.equal(tray.trayPlanAllBlocked(entry), false);
      assert.equal(tray.trayPlanCanStart(entry), true);
      assert.equal(tray.trayPlanStartLabel(entry), 'Start 1 ready');
    }
    const tracker = trackStartCalls(feed);
    tray.trayPlanAction(entry, scope, 'start');
    assert.equal(tracker.count(), 1);
    await tracker.waitAll();
    const startCall = repository.calls.find((c) => c.path.endsWith('/permission-start'));
    assert.ok(startCall, `confirmFirst=${confirmFirst}: expected POST /permission-start`);
    assert.equal(startCall.method, 'POST');
    assert.equal(startCall.body.permissions.length, 2);
    if (confirmFirst) {
      assert.equal(startCall.body.start_ready_only, undefined);
      assert.deepEqual(startCall.body.confirm_unverified, [0]);
      assert.deepEqual(startCall.body.tasks, [{}, { permission: 'auto' }]);
    } else {
      assert.equal(startCall.body.start_ready_only, true);
      assert.equal(Object.hasOwn(startCall.body, 'confirm_unverified'), false);
    }
  }

  // 2) All-blocked multi-task unverified plan (before, stale revision, and after confirming row 0)
  {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/permission-start')) {
        return { plan: { ...twoTaskPlan, state: 'started' } };
      }
      return {};
    }, { plans: [twoTaskPlan] });
    feed.planPermissionPreviews = {
      'plan-a': {
        permissions: [unverifiedPerm({ revision: 'rev-a' }), unverifiedPerm({ revision: 'rev-b' })],
        ready_count: 0,
        blocked_count: 2
      }
    };
    const entry = {
      id: 'plan-a',
      kind: 'plan',
      bucket: 'needs',
      data: twoTaskPlan,
      key: () => 'plan:plan-a'
    };
    const { tray, scope } = makeTray(feed, entry);
    const tracker = trackStartCalls(feed);
    assert.equal(tray.trayPlanAllBlocked(entry), true);
    assert.equal(tray.trayPlanCanStart(entry), false);
    tray.trayPlanAction(entry, scope, 'start');
    assert.equal(tracker.count(), 0, 'all-blocked tray start must not invoke startPlan');
    assert.equal(repository.calls.filter((c) => c.method === 'POST').length, 0, 'all-blocked tray start must not POST');

    // Stale confirmation revision must stay blocked and send 0 POSTs
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-stale');
    assert.equal(tray.trayPlanAllBlocked(entry), true);
    assert.equal(tray.trayPlanCanStart(entry), false);
    tray.trayPlanAction(entry, scope, 'start');
    assert.equal(tracker.count(), 0, 'stale confirmation must not invoke startPlan');

    // Matching revision unlocks row 0 only (row 1 stays blocked -> start_ready_only: true)
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-a');
    assert.equal(tray.trayPlanAllBlocked(entry), false);
    assert.equal(tray.trayPlanCanStart(entry), true);
    assert.equal(tray.trayPlanStartLabel(entry), 'Start 1 ready');
    tray.trayPlanAction(entry, scope, 'start');
    assert.equal(tracker.count(), 1);
    await tracker.waitAll();
    const startCall = repository.calls.find((c) => c.path.endsWith('/permission-start'));
    assert.ok(startCall, 'expected POST /permission-start after confirming row 0');
    assert.equal(startCall.body.start_ready_only, true);
    assert.deepEqual(startCall.body.confirm_unverified, [0]);
  }

  // 2b) Partial-ready plan with stale confirmation omits confirm_unverified while ready task starts
  {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/permission-start')) {
        return { plan: { ...twoTaskPlan, state: 'started' } };
      }
      return {};
    }, { plans: [twoTaskPlan] });
    feed.planPermissionPreviews = {
      'plan-a': {
        permissions: [unverifiedPerm({ revision: 'rev-b' }), readyRow()],
        ready_count: 1,
        blocked_count: 1
      }
    };
    feed.setPlanOwnerConfirmed('plan-a', 0, 'rev-a');
    const entry = { id: 'plan-a', kind: 'plan', bucket: 'needs', data: twoTaskPlan, key: () => 'plan:plan-a' };
    const { tray, scope } = makeTray(feed, entry);
    const tracker = trackStartCalls(feed);
    assert.equal(tray.trayPlanAllBlocked(entry), false);
    assert.equal(tray.trayPlanCanStart(entry), true);
    assert.equal(tray.trayPlanStartLabel(entry), 'Start 1 ready');
    tray.trayPlanAction(entry, scope, 'start');
    assert.equal(tracker.count(), 1);
    await tracker.waitAll();
    const startCall = repository.calls.find((c) => c.path.endsWith('/permission-start'));
    assert.ok(startCall);
    assert.equal(startCall.body.start_ready_only, true);
    assert.equal(Object.hasOwn(startCall.body, 'confirm_unverified'), false);
  }

  // 3) Loading, error, or missing preview must fail closed with 0 POST requests
  for (const mode of ['loading', 'error', 'missing']) {
    const { feed, repository } = await openFeedWithPlans(async () => ({}), { plans: [twoTaskPlan] });
    if (mode === 'loading') {
      feed.planPermissionPreviews = { 'plan-a': { permissions: [readyRow(), readyRow()], ready_count: 2, blocked_count: 0 } };
      feed.planPermissionLoading = { 'plan-a': true };
    } else if (mode === 'error') {
      feed.planPermissionPreviews = { 'plan-a': { permissions: [readyRow(), readyRow()], ready_count: 2, blocked_count: 0 } };
      feed.planPermissionErrors = { 'plan-a': 'perm_preview_failed' };
    } else {
      feed.planPermissionPreviews = {};
    }
    const entry = {
      id: 'plan-a',
      kind: 'plan',
      bucket: 'needs',
      data: twoTaskPlan,
      key: () => 'plan:plan-a'
    };
    const { tray, scope } = makeTray(feed, entry);
    const tracker = trackStartCalls(feed);
    assert.equal(tray.trayPlanCanStart(entry), false, `mode=${mode}: tray start must be disabled`);
    tray.trayPlanAction(entry, scope, 'start');
    assert.equal(tracker.count(), 0, `mode=${mode}: must not invoke startPlan`);
    assert.equal(repository.calls.filter((c) => c.method === 'POST').length, 0, `mode=${mode}: must send 0 POSTs`);
  }

  // 4) Legacy hub (no permissions.task-plan-preview feature) uses legacy /start without permissions or confirm_unverified
  {
    const { feed, repository } = await openFeedWithPlans(async (call) => {
      if (call.path.endsWith('/start')) {
        return { plan: { ...twoTaskPlan, state: 'started' } };
      }
      return {};
    }, { plans: [twoTaskPlan], features: [] });
    const entry = {
      id: 'plan-a',
      kind: 'plan',
      bucket: 'needs',
      data: twoTaskPlan,
      key: () => 'plan:plan-a'
    };
    const { tray, scope } = makeTray(feed, entry);
    const tracker = trackStartCalls(feed);
    assert.equal(tray.trayPlanAllBlocked(entry), false);
    assert.equal(tray.trayPlanCanStart(entry), true);
    tray.trayPlanAction(entry, scope, 'start');
    assert.equal(tracker.count(), 1);
    await tracker.waitAll();
    const startCall = repository.calls.find((c) => c.path.endsWith('/start'));
    assert.ok(startCall, 'legacy hub must call POST /start');
    assert.equal(Object.hasOwn(startCall.body, 'permissions'), false);
    assert.equal(Object.hasOwn(startCall.body, 'confirm_unverified'), false);
  }

  // 5) Minimal legacy feed object lacking supportsPlanPermissionPreview never throws in tray helpers
  {
    const entry = { id: 'plan-a', kind: 'plan', bucket: 'needs', data: twoTaskPlan, key: () => 'plan:plan-a' };
    const minimalFeed = {
      planState: () => 'open',
      planCanStart: () => true,
      planHasDeferredTasks: () => false,
      planPermissionPreview: () => {
        assert.fail('Legacy tray must not access permission previews');
      },
      rememberPlan: () => false,
      startPlan: () => Promise.resolve(true)
    };
    const { tray } = makeTray(minimalFeed, entry);
    assert.equal(tray.trayPlanAllBlocked(entry), false);
    assert.equal(tray.trayPlanCanStart(entry), true);
    assert.equal(tray.trayPlanStartLabel(entry), 'Start 2 tasks');
  }
});

test('Wave 80: Capstone shell line-count invariants', () => {
  const indexLines = readText(path.join(etsRoot, 'pages', 'Index.ets')).split('\n').length;
  const convLines = readText(path.join(etsRoot, 'components', 'Conversation.ets')).split('\n').length;
  assert.ok(indexLines < 6800, `Index.ets exceeded 6800 lines: ${indexLines}`);
  assert.ok(convLines < 6500, `Conversation.ets exceeded 6500 lines: ${convLines}`);
});
