import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const { planPresetApply, protectedUndoPatch, projectUIPlacements, COMPACT_FOCUS_PRESET_ID } =
  await import('../entry/src/main/ets/core/UIPlacementProjection.ts');
const { decodePlacementRead, decodePlacementProtectedUndo } =
  await import('../entry/src/main/ets/core/UIPlacementsLegacyCompat.ts');
const { UIPlacementReads } = await import('../entry/src/main/ets/core/UIPlacementReads.ts');

const OWNER = { kind: 'hub_public', hub_scope: 'example-hub', manager_id: 'shared-owner' };
const HEADER = 'core/conversation.header';
const CHROME = 'core/conversation.chrome';
const PROCESS = 'core/message.process-blocks';
const FILES = 'core/conversation.files';
const NEW_CHAT = 'core/conversation.new-chat';
const RELATION = 'core/conversation.relation-bar';
const TOPICS = 'core/conversation.topics-bar';
const BG = 'core/message.background-activity';

function entry(id, visibility, hosts = ['harmony']) {
  return { id, visibility, binding: { hosts } };
}

// The server compact_focus catalog: global template buckets, with one product switch that stays global.
const COMPACT_PRESET = {
  id: COMPACT_FOCUS_PRESET_ID,
  overrides: [
    {
      scope: 'global', region_id: HEADER, limit: 2,
      entries: [{ id: FILES, visibility: 'more' }, { id: NEW_CHAT, visibility: 'more' }],
    },
    {
      scope: 'global', region_id: CHROME,
      entries: [{ id: RELATION, visibility: 'hidden' }, { id: TOPICS, visibility: 'hidden' }],
    },
    { scope: 'global', region_id: PROCESS, entries: [{ id: BG, visibility: 'hidden' }] },
  ],
};

function recommendationBaseline() {
  return [
    { scope: 'global', region_id: HEADER, limit: 4, entries: [
      entry(FILES, 'pinned', ['web', 'android', 'ios']),
      entry(NEW_CHAT, 'pinned', ['web', 'android', 'harmony']),
    ] },
    { scope: 'global', region_id: CHROME, entries: [
      entry(RELATION, 'pinned'), entry(TOPICS, 'pinned'),
    ] },
    { scope: 'global', region_id: PROCESS, entries: [entry(BG, 'pinned')] },
  ];
}

function makeRead(options = {}) {
  const revision = options.revision ?? 'rev-1';
  const baseline = options.baseline ?? recommendationBaseline();
  const overrides = options.overrides ?? [];
  const recommendation = {
    digest: options.digest ?? 'digest-1',
    baseline: options.recBaseline ?? baseline,
  };
  if (options.withPresets !== false) recommendation.presets = options.presets ?? [COMPACT_PRESET];
  return {
    layout: { owner: OWNER, revision, baseline, overrides },
    recommendation,
  };
}

function findOp(plan, predicate) {
  return plan.operations.find(op => predicate(op));
}

test('decode retains presets and exposes protected_undo only while its revision matches', () => {
  const raw = {
    layout: { owner: OWNER, revision: 'rev-7', baseline: [], overrides: [] },
    recommendation: { digest: 'd', baseline: [], presets: [COMPACT_PRESET] },
    protected_undo: { revision: 'rev-7', preset_id: 'compact_focus', scopes: ['harmony:compact', 'global'] },
  };
  const read = decodePlacementRead(raw, OWNER);
  assert.equal(read.recommendation.presets[0].id, 'compact_focus');
  assert.deepEqual(read.protectedUndo, {
    revision: 'rev-7', preset_id: 'compact_focus', scopes: ['harmony:compact', 'global'],
  });

  const stale = decodePlacementRead({ ...raw, protected_undo: { revision: 'rev-old', preset_id: 'compact_focus' } }, OWNER);
  assert.equal(stale.protectedUndo, undefined, 'a stale marker is stripped');

  const malformed = decodePlacementProtectedUndo({ revision: '', preset_id: 'compact_focus' }, 'rev-7');
  assert.equal(malformed, undefined);
  assert.equal(decodePlacementProtectedUndo(undefined, 'rev-7'), undefined);
  assert.equal(decodePlacementProtectedUndo(null, 'rev-7'), undefined);

  const oldHub = decodePlacementRead({
    layout: { owner: OWNER, revision: 'rev-1', baseline: [], overrides: [] },
    recommendation: { digest: 'd', baseline: [] },
  }, OWNER);
  assert.equal(oldHub.protectedUndo, undefined);
  assert.equal(oldHub.recommendation.presets, undefined);
});

test('planPresetApply degrades to unavailable on an old Hub, unknown preset, or no read', () => {
  const oldHub = makeRead({ withPresets: false });
  assert.deepEqual(planPresetApply(oldHub, 'compact'), {
    available: false, noop: false, presetId: 'compact_focus', scope: 'harmony:compact',
    revision: 'rev-1', changes: [], operations: [], overrideCount: 0, globalChangeCount: 0,
  });
  const unknown = planPresetApply(makeRead(), 'compact', 'future_preset');
  assert.equal(unknown.available, false);
  assert.deepEqual(unknown.operations, []);
  const missing = planPresetApply(undefined, 'regular');
  assert.equal(missing.available, false);
  assert.equal(missing.scope, 'harmony:regular');
  assert.equal(missing.revision, '');
});

test('compact_focus plans real diffs, mixed scopes, host filtering, and override flags', () => {
  const read = makeRead({
    overrides: [
      // Exact client-scope limit override.
      { scope: 'harmony:compact', region_id: HEADER, limit: 6 },
      // Ancestor global visibility override on new-chat.
      { scope: 'global', region_id: HEADER, entries: [entry(NEW_CHAT, 'pinned')] },
      // Relation bar already matches the preset at client scope -> omitted entirely.
      { scope: 'harmony:compact', region_id: CHROME, entries: [entry(RELATION, 'hidden')] },
    ],
  });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.available, true);
  assert.equal(plan.noop, false);
  assert.equal(plan.presetId, 'compact_focus');
  assert.equal(plan.scope, 'harmony:compact');
  assert.equal(plan.globalChangeCount, 1);
  assert.equal(plan.overrideCount, 2);

  // Files is not Harmony-hosted, so it is filtered even though the preset names it.
  assert.equal(plan.changes.some(c => c.entryId === FILES), false);
  assert.equal(plan.operations.some(op => op.target?.id === FILES), false);
  // Relation already matches -> no change.
  assert.equal(plan.changes.some(c => c.entryId === RELATION), false);

  const bg = plan.changes.find(c => c.entryId === BG);
  assert.match(bg.targetScope, /^global$/);
  assert.equal(bg.isGlobalProductSwitch, true);
  assert.equal(bg.currentValue, 'pinned');
  assert.equal(bg.targetValue, 'hidden');
  assert.equal(bg.overwritesUserOverride, false);

  const newChat = plan.changes.find(c => c.entryId === NEW_CHAT);
  assert.equal(newChat.targetScope, 'harmony:compact');
  assert.equal(newChat.isGlobalProductSwitch, false);
  assert.equal(newChat.overwritesUserOverride, true, 'ancestor global override counts');
  assert.equal(newChat.requiresBindingAdoption, false);

  const limit = plan.changes.find(c => c.regionId === HEADER && c.leaf === 'limit');
  assert.equal(limit.targetScope, 'harmony:compact');
  assert.equal(limit.currentValue, '6');
  assert.equal(limit.targetValue, '2');
  assert.equal(limit.overwritesUserOverride, true);

  // Every emitted operation carries an explicit scope; only background-activity is global.
  const bgOp = findOp(plan, op => op.op === 'set_visibility' && op.target.id === BG);
  assert.deepEqual(bgOp.target, { scope: 'global', region_id: PROCESS, id: BG });
  assert.equal(bgOp.visibility, 'hidden');
  const limitOp = findOp(plan, op => op.op === 'set_limit' && op.target.region_id === HEADER);
  assert.deepEqual(limitOp.target, { scope: 'harmony:compact', region_id: HEADER });
  assert.equal(limitOp.limit, 2);
  for (const op of plan.operations) {
    if (op.op === 'set_visibility' && op.target.id !== BG) assert.equal(op.target.scope, 'harmony:compact');
  }
});

test('a fully matched layout is a no-op with no operations', () => {
  const read = makeRead({
    overrides: [
      { scope: 'harmony:compact', region_id: HEADER, limit: 2, entries: [entry(NEW_CHAT, 'more')] },
      { scope: 'harmony:compact', region_id: CHROME, entries: [entry(RELATION, 'hidden'), entry(TOPICS, 'hidden')] },
      { scope: 'global', region_id: PROCESS, entries: [entry(BG, 'hidden')] },
    ],
  });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.available, true);
  assert.equal(plan.noop, true);
  assert.deepEqual(plan.changes, []);
  assert.deepEqual(plan.operations, []);
});

test('unadopted entries prepend one adopt_recommendation with per-leaf scopes', () => {
  // Layout baseline accepts everything except new-chat (client leaf) and background-activity (global leaf).
  const acceptedBaseline = recommendationBaseline().map(bucket => {
    if (bucket.region_id === HEADER) return { ...bucket, entries: bucket.entries.filter(e => e.id !== NEW_CHAT) };
    if (bucket.region_id === PROCESS) return { ...bucket, entries: bucket.entries.filter(e => e.id !== BG) };
    return bucket;
  });
  // The recommendation keeps the full catalog; only the accepted layout baseline omits the two entries.
  const read = makeRead({ baseline: acceptedBaseline, recBaseline: recommendationBaseline() });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.operations[0].op, 'adopt_recommendation');
  const adopt = plan.operations[0];
  assert.equal(adopt.revision, 'rev-1');
  assert.equal(adopt.recommendation_digest, 'digest-1');
  assert.deepEqual(adopt.confirmed, [
    { target: { scope: 'harmony:compact', region_id: HEADER, id: NEW_CHAT }, leaf: 'binding' },
    { target: { scope: 'global', region_id: PROCESS, id: BG }, leaf: 'binding' },
  ]);
  // Leaf writes follow the adoption and keep their explicit scopes.
  assert.ok(plan.operations.some(op => op.op === 'set_visibility' &&
    op.target.id === NEW_CHAT && op.target.scope === 'harmony:compact'));
  assert.ok(plan.operations.some(op => op.op === 'set_visibility' &&
    op.target.id === BG && op.target.scope === 'global'));
});

test('entry_choices that forbid the preset visibility filter the leaf out', () => {
  const forbidden = makeRead({ recBaseline: recommendationBaseline() });
  forbidden.recommendation.entry_choices = [
    { scope: 'harmony:compact', region_id: HEADER, id: NEW_CHAT, visibilities: ['pinned', 'hidden'] },
  ];
  const blocked = planPresetApply(forbidden, 'compact');
  assert.equal(blocked.changes.some(c => c.entryId === NEW_CHAT), false);
  // Other leaves still plan.
  assert.ok(blocked.changes.some(c => c.entryId === BG));

  const allowed = makeRead();
  allowed.recommendation.entry_choices = [
    { scope: 'harmony:compact', region_id: HEADER, id: NEW_CHAT, visibilities: ['pinned', 'more', 'hidden'] },
  ];
  assert.ok(planPresetApply(allowed, 'compact').changes.some(c => c.entryId === NEW_CHAT));
});

test('protectedUndoPatch builds a revision-bound singleton without preset_id', () => {
  const read = makeRead();
  assert.equal(protectedUndoPatch(read), undefined, 'no marker means no undo');
  read.protectedUndo = { revision: 'rev-1', preset_id: 'compact_focus', scopes: ['harmony:compact'] };
  const patch = protectedUndoPatch(read);
  assert.deepEqual(patch.operations, [{ op: 'undo_grouped_adoption', revision: 'rev-1' }]);
  assert.equal(patch.revision, 'rev-1');
  assert.equal(patch.preset_id, undefined, 'undo must never carry preset_id');

  read.protectedUndo.revision = 'rev-stale';
  assert.equal(protectedUndoPatch(read), undefined);
});

// --- Global product switch: narrow override shadowing and global binding adoption ---------------------

// A background-activity-only catalog keeps these scenarios isolated from the other compact_focus leaves.
const BG_PRESET = {
  id: COMPACT_FOCUS_PRESET_ID,
  overrides: [
    { scope: 'global', region_id: PROCESS, entries: [{ id: BG, visibility: 'hidden' }] },
  ],
};
const BG_REC = [
  { scope: 'global', region_id: PROCESS, entries: [entry(BG, 'pinned', ['harmony'])] },
];

function bgRead(options = {}) {
  return {
    layout: {
      owner: OWNER,
      revision: options.revision ?? 'rev-bg',
      baseline: options.baseline ?? [],
      overrides: options.overrides ?? [],
    },
    recommendation: {
      digest: options.digest ?? 'digest-bg',
      baseline: options.recBaseline ?? BG_REC,
      presets: [BG_PRESET],
    },
  };
}

test('global switch A: global hidden but a narrow pinned override still plans global set plus narrow clear', () => {
  const read = bgRead({
    baseline: [{ scope: 'global', region_id: PROCESS, entries: [entry(BG, 'hidden')] }],
    overrides: [{ scope: 'compact', region_id: PROCESS, entries: [entry(BG, 'pinned')] }],
  });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.noop, false);
  assert.equal(plan.changes.length, 1);
  const change = plan.changes[0];
  assert.equal(change.targetScope, 'global');
  assert.equal(change.isGlobalProductSwitch, true);
  assert.equal(change.currentValue, 'pinned', 'effective value is the narrow override');
  assert.equal(change.targetValue, 'hidden');
  assert.equal(change.overwritesUserOverride, true);
  assert.equal(change.requiresBindingAdoption, false, 'the global layer already binds harmony');

  const setGlobal = findOp(plan, op => op.op === 'set_visibility' && op.target.scope === 'global' && op.target.id === BG);
  assert.ok(setGlobal);
  assert.equal(setGlobal.visibility, 'hidden');
  const clears = plan.operations.filter(op => op.op === 'clear_override');
  assert.equal(clears.length, 1);
  assert.equal(clears[0].target.scope, 'compact');
  assert.equal(clears[0].target.id, BG);
  assert.equal(clears[0].leaf, 'visibility');
  // No adoption is needed; the global write is the first leaf operation.
  assert.equal(plan.operations[0].op, 'set_visibility');
});

test('global switch B: global pinned with compact and harmony:compact overrides clears every narrow shadow', () => {
  const read = bgRead({
    baseline: [{ scope: 'global', region_id: PROCESS, entries: [entry(BG, 'pinned')] }],
    overrides: [
      { scope: 'compact', region_id: PROCESS, entries: [entry(BG, 'pinned')] },
      { scope: 'harmony:compact', region_id: PROCESS, entries: [entry(BG, 'pinned')] },
    ],
  });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.noop, false);
  assert.equal(plan.changes[0].currentValue, 'pinned');
  assert.equal(plan.changes[0].overwritesUserOverride, true);

  const sets = plan.operations.filter(op => op.op === 'set_visibility' && op.target.id === BG);
  assert.equal(sets.length, 1);
  assert.equal(sets[0].target.scope, 'global');
  assert.equal(sets[0].visibility, 'hidden');
  const clears = plan.operations.filter(op => op.op === 'clear_override');
  assert.deepEqual(clears.map(op => op.target.scope), ['compact', 'harmony:compact']);
  assert.ok(clears.every(op => op.leaf === 'visibility' && op.target.id === BG));
});

test('global switch C: global and every narrow layer already hidden is a true no-op with empty ops', () => {
  const read = bgRead({
    baseline: [{ scope: 'global', region_id: PROCESS, entries: [entry(BG, 'hidden')] }],
    overrides: [
      { scope: 'compact', region_id: PROCESS, entries: [entry(BG, 'hidden')] },
      { scope: 'harmony:compact', region_id: PROCESS, entries: [entry(BG, 'hidden')] },
    ],
  });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.noop, true);
  assert.deepEqual(plan.changes, []);
  assert.deepEqual(plan.operations, []);
});

test('global switch P1: binding only at a narrow scope adopts the global binding before the global write', () => {
  const narrowBucket = { scope: 'harmony:compact', region_id: PROCESS, entries: [entry(BG, 'pinned')] };
  const read = bgRead({ baseline: [narrowBucket], overrides: [narrowBucket] });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.noop, false);
  assert.equal(plan.operations[0].op, 'adopt_recommendation');
  const adopt = plan.operations[0];
  assert.deepEqual(adopt.confirmed, [{
    target: { scope: 'global', region_id: PROCESS, id: BG }, leaf: 'binding',
  }]);
  assert.equal(plan.changes[0].requiresBindingAdoption, true);
  assert.equal(plan.changes[0].targetScope, 'global');

  const setGlobal = findOp(plan, op => op.op === 'set_visibility' && op.target.scope === 'global' && op.target.id === BG);
  assert.ok(setGlobal);
  assert.equal(setGlobal.visibility, 'hidden');
  const clears = plan.operations.filter(op => op.op === 'clear_override');
  assert.equal(clears.length, 1);
  assert.equal(clears[0].target.scope, 'harmony:compact');
  assert.equal(clears[0].leaf, 'visibility');
});

test('global switch R2: a narrow baseline pinned leaf is superseded by the global override with no clear op', () => {
  // Mechanical closure of the ma-review P1 (#4995491027) premise: it claimed a narrower baseline
  // outranks a global set_visibility. Both resolveUIPlacementBuckets and the server view.go
  // Layout.effective concatenate every baseline layer before every override layer, so the global
  // write (an override) is applied after the narrow baseline and already wins.
  const narrowBaseline = { scope: 'harmony:compact', region_id: PROCESS, entries: [entry(BG, 'pinned')] };
  const read = bgRead({ baseline: [narrowBaseline], overrides: [] });
  const plan = planPresetApply(read, 'compact');
  assert.equal(plan.noop, false);

  const setGlobal = findOp(plan, op => op.op === 'set_visibility' && op.target.scope === 'global' && op.target.id === BG);
  assert.ok(setGlobal, 'the global fold is still planned');
  assert.equal(setGlobal.visibility, 'hidden');
  assert.equal(plan.operations.filter(op => op.op === 'clear_override').length, 0,
    'a narrow baseline is shadowed by the global override; clear_override cannot remove baseline anyway');

  const region = { id: PROCESS, entries: [BG], variants: [] };
  // The same resolver reports the live pinned state before the write, proving the fixture is real.
  const before = projectUIPlacements(read.layout, read.recommendation, region, 'compact');
  assert.equal(before.entries.find(candidate => candidate.id === BG).visibility, 'pinned');

  // Apply the visibility effect of the batch the way the server Decide path does: a global
  // set_visibility upserts a visibility-only global override entry (no binding replacement).
  const layoutAfter = structuredClone(read.layout);
  layoutAfter.overrides.push({
    scope: 'global', region_id: PROCESS, entries: [{ id: BG, visibility: 'hidden' }],
  });
  const projected = projectUIPlacements(layoutAfter, read.recommendation, region, 'compact');
  const projectedBg = projected.entries.find(candidate => candidate.id === BG);
  assert.ok(projectedBg, 'the entry survives projection on the narrow harmony binding');
  assert.equal(projectedBg.visibility, 'hidden',
    'the real resolver folds the narrow baseline once the global override is present');
});

// --- UIPlacementReads write-path behavior -----------------------------------------------------------

const FEATURE = 'ui_placements_v1';
const hello = (identity = OWNER, features = [FEATURE]) => ({
  hub_id: identity.hub_scope, ui_placements_owner: identity, features,
});
const getResponse = (options = {}) => {
  const read = makeRead(options);
  const body = { layout: read.layout, recommendation: read.recommendation };
  if (options.protectedUndo) body.protected_undo = options.protectedUndo;
  return body;
};
const receipt = (revision, protectedUndo) => {
  const body = { layout: { owner: OWNER, revision, baseline: [], overrides: [] } };
  if (protectedUndo) body.protected_undo = protectedUndo;
  return body;
};

test('applyPreset sends one preset_id-tagged batch and adopts the receipt marker', async () => {
  let current, status;
  const requests = [];
  const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  const get = async () => getResponse();
  const write = async request => {
    requests.push(request);
    return receipt('rev-2', { revision: 'rev-2', preset_id: 'compact_focus', scopes: ['harmony:compact', 'global'] });
  };
  await reads.connect(hello(), OWNER.hub_scope, get, write);
  const outcome = await reads.applyPreset('compact');
  assert.equal(outcome, 'applied');
  assert.equal(requests.length, 1);
  const sent = requests[0];
  assert.equal(sent.preset_id, 'compact_focus');
  assert.equal(sent.revision, 'rev-1');
  assert.ok(sent.operations.some(op => op.op === 'set_visibility' && op.target.id === BG && op.target.scope === 'global'));
  assert.equal(current.layout.revision, 'rev-2');
  assert.equal(current.protectedUndo.preset_id, 'compact_focus');
  assert.equal(status, 'ready');
});

test('applyPreset is a no-op and never writes when the layout already matches', async () => {
  const writes = [];
  const reads = new UIPlacementReads(() => {});
  const matched = getResponse({
    overrides: [
      { scope: 'harmony:compact', region_id: HEADER, limit: 2, entries: [entry(NEW_CHAT, 'more')] },
      { scope: 'harmony:compact', region_id: CHROME, entries: [entry(RELATION, 'hidden'), entry(TOPICS, 'hidden')] },
      { scope: 'global', region_id: PROCESS, entries: [entry(BG, 'hidden')] },
    ],
  });
  await reads.connect(hello(), OWNER.hub_scope, async () => matched, async request => { writes.push(request); return receipt('rev-2'); });
  assert.equal(await reads.applyPreset('compact'), 'noop');
  assert.equal(writes.length, 0);
});

test('applyPreset conflict fail-closes, rereads once, and does not replay', async () => {
  let current, status, gets = 0;
  const writes = [];
  const reads = new UIPlacementReads(value => { current = value; }, value => { status = value; });
  const get = async () => {
    gets++;
    return getResponse({ revision: gets === 1 ? 'rev-1' : 'rev-latest' });
  };
  const write = async request => {
    writes.push(request);
    throw Object.assign(new Error('conflict'), { status: 409 });
  };
  await reads.connect(hello(), OWNER.hub_scope, get, write);
  const outcome = await reads.applyPreset('compact');
  assert.equal(outcome, 'conflict');
  assert.equal(status, 'conflict');
  assert.equal(writes.length, 1, 'the batch is never silently replayed');
  assert.equal(gets, 2, 'one reconciliation GET after the conflict');
  assert.equal(current.layout.revision, 'rev-latest');
});

test('undoProtected sends the singleton op without preset_id and clears a consumed marker', async () => {
  let current;
  const requests = [];
  const reads = new UIPlacementReads(value => { current = value; });
  const marker = { revision: 'rev-2', preset_id: 'compact_focus' };
  const get = async () => getResponse({ revision: 'rev-2', protectedUndo: marker });
  const write = async request => { requests.push(request); return receipt('rev-3'); };
  await reads.connect(hello(), OWNER.hub_scope, get, write);
  const outcome = await reads.undoProtected();
  assert.equal(outcome, 'undone');
  assert.equal(requests.length, 1);
  assert.deepEqual(requests[0].operations, [{ op: 'undo_grouped_adoption', revision: 'rev-2' }]);
  assert.equal(requests[0].preset_id, undefined);
  assert.equal(current.layout.revision, 'rev-3');
  assert.equal(current.protectedUndo, undefined, 'a receipt without a marker clears the old one');
});

test('undoProtected is a no-op without a valid marker and rejects conflicts with a reread', async () => {
  const writes = [];
  const reads = new UIPlacementReads(() => {});
  await reads.connect(hello(), OWNER.hub_scope, async () => getResponse(), async request => { writes.push(request); return receipt('rev-2'); });
  assert.equal(await reads.undoProtected(), 'noop');
  assert.equal(writes.length, 0);

  let gets = 0;
  const conflictReads = new UIPlacementReads(() => {});
  const conflictGet = async () => {
    gets++;
    return getResponse({ revision: gets === 1 ? 'rev-2' : 'rev-3', protectedUndo: { revision: 'rev-2' } });
  };
  const conflictWrite = async () => { throw Object.assign(new Error('conflict'), { code: 'revision_conflict' }); };
  await conflictReads.connect(hello(), OWNER.hub_scope, conflictGet, conflictWrite);
  assert.equal(await conflictReads.undoProtected(), 'conflict');
  assert.equal(gets, 2);
});

test('offline, legacy and read-only connections refuse preset and undo writes', async () => {
  const writes = [];
  const offline = new UIPlacementReads(() => {});
  await offline.connect(hello(OWNER, []), OWNER.hub_scope, async () => getResponse(), async r => { writes.push(r); });
  assert.equal(await offline.applyPreset('compact'), 'unavailable');
  assert.equal(await offline.undoProtected(), 'unavailable');

  const readOnly = new UIPlacementReads(() => {});
  await readOnly.connect(hello(), OWNER.hub_scope, async () => getResponse());
  assert.equal(await readOnly.applyPreset('compact'), 'unavailable');
  assert.equal(await readOnly.undoProtected(), 'unavailable');
  assert.equal(writes.length, 0);
});

test('scenario A round trip: shadow-clearing batch is tagged and the protected undo is a singleton restore', async () => {
  let current;
  const requests = [];
  const reads = new UIPlacementReads(value => { current = value; });
  const shadowed = () => bgRead({
    baseline: [{ scope: 'global', region_id: PROCESS, entries: [entry(BG, 'hidden')] }],
    overrides: [{ scope: 'compact', region_id: PROCESS, entries: [entry(BG, 'pinned')] }],
  });
  const write = async request => {
    requests.push(request);
    if (requests.length === 1) {
      return receipt('rev-2', { revision: 'rev-2', preset_id: 'compact_focus', scopes: ['global', 'compact'] });
    }
    return receipt('rev-3');
  };
  await reads.connect(hello(), OWNER.hub_scope, async () => shadowed(), write);

  assert.equal(await reads.applyPreset('compact'), 'applied');
  assert.equal(requests.length, 1);
  assert.equal(requests[0].preset_id, 'compact_focus');
  assert.deepEqual(requests[0].operations.map(op => op.op), ['set_visibility', 'clear_override']);
  assert.equal(current.layout.revision, 'rev-2');
  assert.equal(current.protectedUndo.preset_id, 'compact_focus');

  assert.equal(await reads.undoProtected(), 'undone');
  assert.equal(requests.length, 2);
  assert.deepEqual(requests[1].operations, [{ op: 'undo_grouped_adoption', revision: 'rev-2' }]);
  assert.equal(requests[1].preset_id, undefined, 'undo never carries the preset id');
  assert.equal(current.layout.revision, 'rev-3');
  assert.equal(current.protectedUndo, undefined, 'the consumed marker is cleared');
});
