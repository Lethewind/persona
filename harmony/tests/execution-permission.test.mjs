import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  load(url, context, next) {
    if (url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const mod = await import('../entry/src/main/ets/core/ExecutionPermission.ts');

test('parses plan permission review and tracks deferred tasks', () => {
  const review = mod.parsePlanPermissionReview({
    ready_count: 1,
    blocked_count: 1,
    permissions: [
      {
        requested: 'auto',
        effective: 'bypassPermissions',
        source: 'agent',
        revision: 'r1',
        allowed_modes: ['default', 'auto', 'bypassPermissions'],
        machine: 'mac',
        role_id: 'builder',
        role: 'Builder',
        workspace: '/repo',
        launcher: 'claude',
        host: 'herdr',
        agent: 'Claude Code'
      },
      {
        effective: 'plan',
        source: 'role',
        reason: 'readonly',
        allowed_modes: ['plan']
      }
    ]
  });
  assert.equal(review.ready_count, 1);
  assert.equal(review.blocked_count, 1);
  assert.equal(review.permissions[0].role, 'Builder');
  assert.equal(review.permissions[1].reason, 'readonly');

  const deferredPlan = {
    id: 'p1',
    state: 'started',
    tasks: [
      { title: 'A', todo_id: 't1' },
      { title: 'B', permission_deferred: true }
    ]
  };
  assert.equal(mod.planHasDeferredTasks(deferredPlan), true);
  assert.equal(mod.planIsPendingStart(deferredPlan), true);
  assert.equal(mod.planPendingTaskCount(deferredPlan), 1);

  const donePlan = { id: 'p2', state: 'started', tasks: [{ title: 'A', todo_id: 't1' }] };
  assert.equal(mod.planHasDeferredTasks(donePlan), false);
  assert.equal(mod.planIsPendingStart(donePlan), false);
});

test('resolves execution permission choice, one-time override, and unsupported fallback', () => {
  const offer = mod.parseExecutionPermission({
    revision: 'rev-1',
    role_label: 'Builder',
    machine: 'mac-studio',
    host: 'herdr',
    agent: 'Claude Code',
    workspace: '/app',
    mode: 'auto',
    source: 'agent',
    allowed_modes: ['default', 'auto']
  });
  const choice = mod.resolveExecutionChoice(offer, 'Mac Studio', 'default');
  assert.equal(choice.selectedMode, 'default');
  assert.equal(choice.isAdjusted, true);
  assert.equal(choice.isBlocked, false);
  assert.equal(choice.runtimeLine, 'Mac Studio · herdr · Claude Code');

  const unsupported = mod.parseExecutionPermission({
    revision: 'rev-2',
    mode: 'auto',
    source: 'agent',
    reason: 'unsupported',
    allowed_modes: ['default']
  });
  const blocked = mod.resolveExecutionChoice(unsupported, 'Mac', '');
  assert.equal(blocked.canFallbackToDefault, true);
  assert.equal(blocked.isBlocked, true);
  const unblocked = mod.resolveExecutionChoice(unsupported, 'Mac', 'default');
  assert.equal(unblocked.isBlocked, false);
  assert.equal(unblocked.selectedMode, 'default');
});

test('detects execution offers, stricter roles, supervision scopes, and strips read-only fields', () => {
  assert.equal(mod.askHasExecutionOffer({ options: [{ label: 'Start', execution_permission: { mode: 'auto', revision: 'r1' } }] }), true);
  assert.equal(mod.askHasExecutionOffer({ options: [{ label: 'Start' }] }), false);
  assert.equal(mod.isStricterThanDefault('default', 'auto'), true);
  assert.equal(mod.isStricterThanDefault('bypassPermissions', 'auto'), false);
  assert.equal(mod.supervisionScopeOf({ agent_card_supervision: 'supervised' }), 'supervised');
  assert.equal(mod.supervisionScopeOf({ agent_cards_to_owner: true }), 'off');
  assert.equal(mod.isExecutionPermissionChangedError('execution_permission_changed', 409), true);
  assert.equal(mod.isPermissionPreviewChangedError('permission_preview_changed', 409), true);

  const stripped = mod.stripReadOnlyPlanTaskFields({
    title: 'Fix',
    permission_deferred: true,
    permission_confirmation: { mode: 'auto' },
    native_permission: 'auto'
  });
  assert.deepEqual(stripped, { title: 'Fix' });
});
