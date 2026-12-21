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

const {
  BACKGROUND_ACTIVITY_PLACEMENT_ID,
  messageProcessBlocks,
  messageProcessBlocksRegion,
  backgroundActivityPlacementVisibility,
  backgroundActivityFolded,
  backgroundActivityFoldPatch,
} = await import('../entry/src/main/ets/core/ConversationPlacements.ts');

const REGION = 'core/message.process-blocks';
const LEAF = 'core/message.background-activity';

function leafBucket(visibility, options = {}) {
  return [{
    scope: options.scope ?? 'global',
    region_id: REGION,
    entries: [{
      id: LEAF,
      visibility,
      ...(options.withBinding === false ? {} : { binding: { hosts: ['harmony'] } }),
    }],
  }];
}

function read(visibility, options = {}) {
  // The accepted layout baseline and the catalog recommendation carry the same bound entry for a
  // current Hub; projectUIPlacements treats layout as the accepted state and recommendation as
  // the availability gate. An old Hub omits the leaf from both (options.baseline overrides both).
  const baseline = options.baseline === undefined ? leafBucket(visibility, options) : options.baseline;
  return {
    layout: {
      owner: { kind: 'hub_public', hub_scope: 'example-hub', manager_id: 'carrier' },
      revision: options.revision ?? 'rev-1',
      baseline,
      overrides: options.overrides ?? [],
    },
    recommendation: {
      digest: 'digest' in options ? options.digest : 'catalog-1',
      baseline,
    },
  };
}

test('the governed leaf is registered once under the process-blocks region with hidden default', () => {
  assert.equal(BACKGROUND_ACTIVITY_PLACEMENT_ID, LEAF);
  assert.equal(messageProcessBlocksRegion, REGION);
  assert.deepEqual(messageProcessBlocks, [
    { id: LEAF, label: 'background_activity', defaultVisibility: 'hidden' },
  ]);
});

test('no placements read (old hub or not loaded) falls back to the legacy profile value then folded default', () => {
  assert.equal(backgroundActivityPlacementVisibility(undefined, 'compact'), undefined);
  assert.equal(backgroundActivityFolded(undefined, 'compact', false), false);
  assert.equal(backgroundActivityFolded(undefined, 'compact', true), true);
  assert.equal(backgroundActivityFolded(undefined, 'compact', undefined), true);
});

test('a managed hidden leaf folds even when the legacy value says expanded', () => {
  const current = read('hidden');
  assert.equal(backgroundActivityPlacementVisibility(current, 'compact'), 'hidden');
  assert.equal(backgroundActivityFolded(current, 'compact', false), true);
  assert.equal(backgroundActivityFolded(current, 'compact', true), true);
});

test('a managed pinned leaf expands even when the legacy value says folded', () => {
  const current = read('pinned');
  assert.equal(backgroundActivityPlacementVisibility(current, 'compact'), 'pinned');
  assert.equal(backgroundActivityFolded(current, 'compact', true), false);
  assert.equal(backgroundActivityFolded(current, 'compact', false), false);
  assert.equal(backgroundActivityFolded(current, 'compact', undefined), false);
});

test('an old Hub snapshot that omits the leaf falls back to assistant.main_background_folded', () => {
  // Recommendation exists but carries no process-blocks bucket at all.
  const absent = read(undefined, { baseline: [] });
  assert.equal(backgroundActivityPlacementVisibility(absent, 'compact'), undefined);
  assert.equal(backgroundActivityFolded(absent, 'compact', false), false);
  assert.equal(backgroundActivityFolded(absent, 'compact', true), true);
  assert.equal(backgroundActivityFolded(absent, 'compact', undefined), true);

  // The region is projected but the harmony leaf is missing.
  const regionOnly = read(undefined, {
    baseline: [{ scope: 'global', region_id: REGION, entries: [{ id: 'core/message.other-block', visibility: 'pinned' }] }],
  });
  assert.equal(backgroundActivityFolded(regionOnly, 'compact', false), false);
  assert.equal(backgroundActivityFolded(regionOnly, 'compact', undefined), true);
});

test('an unsupported visibility value falls back to the legacy boolean', () => {
  const more = read('more');
  assert.equal(backgroundActivityPlacementVisibility(more, 'compact'), 'more');
  assert.equal(backgroundActivityFolded(more, 'compact', false), false);
  assert.equal(backgroundActivityFolded(more, 'compact', true), true);
});

test('form-factor scoped visibility layers resolve independently', () => {
  const scoped = read('hidden', {
    baseline: [
      { scope: 'global', region_id: REGION, entries: [{ id: LEAF, visibility: 'hidden', binding: { hosts: ['harmony'] } }] },
      { scope: 'harmony:regular', region_id: REGION, entries: [{ id: LEAF, visibility: 'pinned', binding: { hosts: ['harmony'] } }] },
    ],
  });
  assert.equal(backgroundActivityFolded(scoped, 'compact', undefined), true);
  assert.equal(backgroundActivityFolded(scoped, 'regular', undefined), false);
});

test('the fold patch maps folded=true to hidden and folded=false to pinned with the closed target', () => {
  const current = read('hidden');
  const foldPatch = backgroundActivityFoldPatch(current, 'compact', true);
  assert.ok(foldPatch, 'patch exists for a harmony-bound managed leaf');
  assert.equal(foldPatch.owner.kind, 'hub_public');
  assert.equal(foldPatch.revision, 'rev-1');
  const setHidden = foldPatch.operations.find(op => op.op === 'set_visibility');
  assert.ok(setHidden, 'a set_visibility op is emitted');
  assert.equal(setHidden.target.region_id, REGION);
  assert.equal(setHidden.target.id, LEAF);
  assert.equal(setHidden.target.scope, 'harmony:compact');
  assert.equal(setHidden.visibility, 'hidden');

  const expandPatch = backgroundActivityFoldPatch(current, 'regular', false);
  const setPinned = expandPatch.operations.find(op => op.op === 'set_visibility');
  assert.equal(setPinned.target.scope, 'harmony:regular');
  assert.equal(setPinned.visibility, 'pinned');
});

test('the fold patch is unavailable on old hubs without a digest or a harmony binding', () => {
  const noDigest = read('hidden', { digest: undefined });
  assert.equal(backgroundActivityFoldPatch(noDigest, 'compact', true), undefined);

  const noHarmony = read('hidden', { withBinding: false });
  assert.equal(backgroundActivityFoldPatch(noHarmony, 'compact', true), undefined);

  const absentLeaf = read(undefined, { baseline: [] });
  assert.equal(backgroundActivityFoldPatch(absentLeaf, 'compact', true), undefined);
});
