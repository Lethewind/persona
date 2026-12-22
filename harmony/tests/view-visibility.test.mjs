import assert from 'node:assert/strict';
import test from 'node:test';
import { resolveViewVisibility, ViewDataModelStore } from '../entry/src/main/ets/core/ViewExpr.ts';
import { HARMONY_VIEW_UI_VERSION, SurfaceStreamReducer } from '../entry/src/main/ets/core/SurfaceStream.ts';

test('section and component visibility follow local tab, step, and filter changes', () => {
  const store = new ViewDataModelStore({ tab: 'summary', step: 1, filter: 'all' });
  const section = { visible: { $expr: ['eq', { $expr: ['get', 'tab'] }, 'details'] } };
  const component = { visible: { $expr: ['and',
    { $expr: ['gte', { $expr: ['get', 'step'] }, 2] },
    { $expr: ['ne', { $expr: ['get', 'filter'] }, 'hidden'] }
  ] } };
  const visible = node => resolveViewVisibility(node.visible, store.snapshot());

  assert.equal(visible(section), false);
  assert.equal(visible(component), false);
  assert.equal(store.setKey('tab', 'details'), true);
  assert.equal(store.setKey('step', 2), true);
  assert.equal(visible(section), true);
  assert.equal(visible(component), true);
  assert.equal(store.setKey('filter', 'hidden'), true);
  assert.equal(visible(component), false);
  assert.equal(visible(section), true);
});

test('legacy and malformed visibility default to shown, while false is honored', () => {
  assert.equal(resolveViewVisibility(undefined, {}), true);
  assert.equal(resolveViewVisibility(false, {}), false);
  assert.equal(resolveViewVisibility({ $expr: ['get', 'absent'] }, {}), true);
  assert.equal(resolveViewVisibility({ $expr: ['invalid'] }, {}), true);
});

test('the v17 client still consumes the v14 begin frame defined by Surface Patch protocol 2', () => {
  const reducer = new SurfaceStreamReducer();
  const begin = { protocol: 2, surface_id: 'surface', seq: 1, op: 'surface_begin', fallback: 'Summary' };
  assert.equal(HARMONY_VIEW_UI_VERSION, 17);
  assert.equal(reducer.applyFrame({ ...begin, ui_version: 14 }).ok, true);
  assert.equal(reducer.isReadOnly(), true);
  assert.equal(reducer.fallbackText(), 'Summary');
});

test('SurfaceStreamReducer enforces single-kind actions in canExecuteAction and does not leave phantom sections on rejected patch_item', () => {
  const reducer = new SurfaceStreamReducer('surf-guard');
  assert.equal(
    reducer.applyFrame({
      protocol: 2,
      surface_id: 'surf-guard',
      seq: 1,
      op: 'surface_begin',
      ui_version: 14,
      fallback: 'Guard summary'
    }).ok,
    true
  );

  // While streaming (read-only), pure Action.set is allowed, but compound or submit/confirm set actions are rejected
  assert.equal(reducer.canExecuteAction({ set: { tab: 'details' } }), true);
  assert.equal(reducer.canExecuteAction({ set: { tab: 'details' }, reply: 'Approve' }), false);
  assert.equal(reducer.canExecuteAction({ set: { tab: 'details' }, open: 'https://example.com' }), false);
  assert.equal(reducer.canExecuteAction({ set: { tab: 'details' }, submit: true }), false);
  assert.equal(reducer.canExecuteAction({ set: { tab: 'details' }, confirm: 'Proceed?' }), false);
  assert.equal(reducer.canExecuteAction({ reply: 'Approve' }), false);
  assert.equal(reducer.canExecuteAction({}), false);

  // Rejected patch_item targeting a new section must NOT create a phantom empty section
  const badMissingItem = reducer.applyFrame({
    protocol: 2,
    surface_id: 'surf-guard',
    seq: 2,
    op: 'patch_item',
    section_key: 'phantom-missing',
    item_key: 'i1'
  });
  assert.equal(badMissingItem.ok, false);

  const badMismatchKey = reducer.applyFrame({
    protocol: 2,
    surface_id: 'surf-guard',
    seq: 2,
    op: 'patch_item',
    section_key: 'phantom-mismatch',
    item_key: 'i1',
    item: { type: 'text', key: 'other', text: 'hello' }
  });
  assert.equal(badMismatchKey.ok, false);

  const badNestedSecret = reducer.applyFrame({
    protocol: 2,
    surface_id: 'surf-guard',
    seq: 2,
    op: 'patch_item',
    section_key: 'phantom-secret',
    item_key: 'form-1',
    item: {
      type: 'form',
      key: 'form-1',
      items: [{ type: 'field', key: 'pw', kind: 'secret', label: 'Password' }]
    }
  });
  assert.equal(badNestedSecret.ok, false);
  assert.deepEqual(reducer.buildView().sections, []);

  // Commit without Hub registration: push/pop allowed, empty/compound/non-reply-submit rejected, reply/open still locked
  assert.equal(
    reducer.applyFrame({
      protocol: 2,
      surface_id: 'surf-guard',
      seq: 2,
      op: 'surface_commit'
    }, true).ok,
    true
  );
  assert.equal(reducer.canExecuteAction({ push: { page: 'detail' } }), true);
  assert.equal(reducer.canExecuteAction({ pop: true }), true);
  assert.equal(reducer.canExecuteAction({}), false);
  assert.equal(reducer.canExecuteAction({ pop: true, submit: true }), false);
  assert.equal(reducer.canExecuteAction({ reply: 'Approve' }), false);

  // Committed + Hub-registered surface unlocks single-kind reply/open while still rejecting compound and non-reply submit
  const regReducer = new SurfaceStreamReducer('surf-reg');
  assert.equal(regReducer.applyFrame({ protocol: 2, surface_id: 'surf-reg', seq: 1, op: 'surface_begin', ui_version: 14, fallback: 'Ok' }).ok, true);
  assert.equal(regReducer.applyFrame({ protocol: 2, surface_id: 'surf-reg', seq: 2, op: 'surface_commit', registered: true, view_key: 'vk-1', version: 1 }, false).ok, true);
  assert.equal(regReducer.canExecuteAction({ reply: 'Send', submit: true }), true);
  assert.equal(regReducer.canExecuteAction({ open: 'https://example.com' }), true);
  assert.equal(regReducer.canExecuteAction({ open: 'https://example.com', submit: true }), false);
  assert.equal(regReducer.canExecuteAction({ reply: 'Send', open: 'https://example.com' }), false);
});
