import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';

// Load the pure route/domain modules under Node with .ets -> .ts stripping. The modules import
// only ./Wire (an .ets file) and stay free of ArkUI dependencies.
registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('.') && context.parentURL) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['', '.ts', '.ets']) {
        const candidate = new URL(base.pathname + ext, base);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    if (url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const compat = await import('../entry/src/main/ets/models/TaskRouteCompat.ets');
const domain = await import('../entry/src/main/ets/models/TodoDomainRead.ets');
const permission = await import('../entry/src/main/ets/core/PermissionTitle.ts');

test('H1: bare /tasks collection GET strictly maps back to /todos for N-1 fallback, POST does not', () => {
  assert.equal(compat.legacyPathForTaskPath('/api/v1/tasks', 'GET'), '/api/v1/todos');
  assert.equal(compat.legacyPathForTaskPath('/api/v1/tasks?manager=work', 'GET'), '/api/v1/todos?manager=work');
  assert.equal(compat.legacyPathForTaskPath('/api/v1/tasks', 'POST'), undefined);
});

test('H1: personal module paths map to legacy /todos twins for the single absence retry', () => {
  assert.equal(
    compat.legacyPathForTaskPath('/api/v1/modules/personal-todos/items', 'POST'),
    '/api/v1/todos'
  );
  assert.equal(
    compat.legacyPathForTaskPath('/api/v1/modules/personal-todos/items/p-1?manager=w', 'PATCH'),
    '/api/v1/todos/p-1?manager=w'
  );
  assert.equal(
    compat.legacyPathForTaskPath('/api/v1/modules/personal-todos/items/p-1', 'DELETE'),
    '/api/v1/todos/p-1'
  );
});

test('H1: mutation intent dedups the same item write across /todos, /tasks and personal module prefixes', () => {
  const key = (path, method = 'PATCH', scope = 'work') => compat.mutationIntentKey(path, method, scope);
  assert.equal(key('/api/v1/todos/t1'), key('/api/v1/tasks/t1'));
  assert.equal(key('/api/v1/tasks/t1?manager=work'), key('/api/v1/todos/t1'));
  assert.equal(key('/api/v1/modules/personal-todos/items/t1'), key('/api/v1/tasks/t1'));
  // Verbs stay distinct.
  assert.notEqual(key('/api/v1/tasks/t1', 'PATCH'), key('/api/v1/tasks/t1', 'DELETE'));
  // Sub-resource intents keep their tail.
  assert.equal(
    key('/api/v1/todos/t1/accept', 'POST'),
    key('/api/v1/tasks/t1/accept', 'POST')
  );
  assert.equal(
    key('/api/v1/tasks/t1/handoffs', 'POST'),
    key('/api/v1/todos/t1/handoff', 'POST')
  );
  // A different explicit manager query is a different cross-manager intent.
  assert.notEqual(
    compat.mutationItemKey('/api/v1/tasks/t1?manager=work', 'work'),
    compat.mutationItemKey('/api/v1/tasks/t1?manager=other', 'work')
  );
});

test('H1: domain list/detail decoders accept tasks/items/todos and task/item/todo envelopes', () => {
  assert.deepEqual(compat.domainListRows({ tasks: [{ id: 'a' }] }), [{ id: 'a' }]);
  assert.deepEqual(compat.domainListRows({ items: [{ id: 'b' }] }), [{ id: 'b' }]);
  assert.deepEqual(compat.domainListRows({ todos: [{ id: 'c' }] }), [{ id: 'c' }]);
  assert.deepEqual(compat.domainListRows({}), []);
  assert.equal(compat.domainDetailRow({ task: { id: 'a' } }).id, 'a');
  assert.equal(compat.domainDetailRow({ item: { id: 'b' } }).id, 'b');
  assert.equal(compat.domainDetailRow({ todo: { id: 'c' } }).id, 'c');
  // Missing keys must not return a truthy empty record via Wire.object semantics.
  assert.equal(compat.domainDetailRow({ other: 1 }), undefined);
});

test('H1: task summary folds phase onto the wide status vocabulary', () => {
  const folded = compat.taskRowToWide({ id: 't1', phase: 'needs_you', title: 'X' });
  assert.equal(folded.status, 'needs_you');
  assert.equal(folded.item_type, 'task');
  const done = compat.taskRowToWide({ id: 't2', phase: 'done', status: 'custom' });
  assert.equal(done.status, 'custom'); // explicit wide status wins
});

test('H1: capability resolution uses authoritative roster module_features then hub features', () => {
  assert.deepEqual(
    domain.resolveTodoDomainCapabilities({
      features: ['tasks_contracts_v1'],
      roster: [{ id: 'work', online: true, tasks_contracts_v1: true, module_features: ['module.personal-todos'] }],
      targetManager: 'work'
    }),
    { coreTasks: true, personalTodos: true }
  );
  // An explicit "modules" marker without personal-todos means the module is off even if hub
  // features happen to carry the flag.
  assert.equal(
    domain.resolveTodoDomainCapabilities({
      features: ['module.personal-todos'],
      roster: [{ id: 'work', online: true, tasks_contracts_v1: true, module_features: ['modules'] }],
      targetManager: 'work'
    }).personalTodos,
    false
  );
  // No roster: hub features govern the default manager.
  assert.deepEqual(
    domain.resolveTodoDomainCapabilities({ features: ['tasks_contracts_v1', 'module.personal-todos'] }),
    { coreTasks: true, personalTodos: true }
  );
  assert.deepEqual(domain.directoryDomains({ coreTasks: false, personalTodos: true }), ['legacy']);
  assert.deepEqual(domain.directoryDomains({ coreTasks: true, personalTodos: false }), ['tasks']);
  assert.deepEqual(domain.directoryDomains({ coreTasks: true, personalTodos: true }), ['tasks', 'personal']);
});

test('H1: merged directory pages dedupe by manager+id with richer rows winning', () => {
  const merged = domain.mergeDomainDirectoryPages([
    { domain: 'tasks', raw: { tasks: [{ id: 't1', manager: 'work', title: 'Task', phase: 'open' }] } },
    { domain: 'personal', raw: { items: [{ id: 't1', manager: 'work', title: 'Task', notes: 'rich note' }] } },
    { domain: 'personal', raw: { items: [{ id: 'p1', title: 'Personal' }] } }
  ], 'work');
  assert.equal(merged.length, 2);
  const t1 = merged.find((r) => r.id === 't1');
  assert.equal(t1.notes, 'rich note');
  assert.equal(t1.item_type, 'task');
  assert.ok(merged.find((r) => r.id === 'p1').item_type === 'personal');
});

test('H1: permission titles recognize the new task and personal write paths', () => {
  const spec = (method, path) => permission.permissionTitleSpec('Bash', `ol ${method} ${path}`);
  assert.equal(spec('PATCH', '/tasks/t1').key, 'permission_todo_update');
  assert.equal(spec('DELETE', '/tasks/t1').key, 'permission_todo_update');
  assert.equal(spec('POST', '/tasks').key, 'permission_todo_create');
  assert.equal(spec('POST', '/modules/personal-todos/items').key, 'permission_todo_create');
  assert.equal(spec('PATCH', '/modules/personal-todos/items/p1').key, 'permission_todo_update');
  assert.equal(spec('DELETE', '/modules/personal-todos/items/p1').key, 'permission_todo_update');
  // Legacy paths keep their titles.
  assert.equal(spec('PATCH', '/todos/t1').key, 'permission_todo_update');
  assert.equal(spec('POST', '/todos').key, 'permission_todo_create');
});

test('H1: module-absent classifier accepts only verifiable pre-handler 404 signatures', () => {
  assert.equal(domain.isModuleAbsentStatus(404, '', '404 page not found'), true);
  assert.equal(domain.isModuleAbsentStatus(404, 'route_not_found', ''), true);
  assert.equal(domain.isModuleAbsentStatus(404, 'not_found', JSON.stringify({ code: 'not_found', error: 'Not Found' })), true);
  // Domain business 404 with a specific sentence is not module absence.
  assert.equal(
    domain.isModuleAbsentStatus(404, 'not_found', JSON.stringify({ code: 'not_found', error: 'todo not found' })),
    false
  );
  assert.equal(domain.isModuleAbsentStatus(403, 'forbidden', ''), false);
});
