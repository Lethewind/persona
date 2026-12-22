import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  isRouteAbsenceFailure,
  mayRetryLegacyPrefix,
  legacyPathForTaskPath,
  taskPathForTodoPath,
  canonicalMutationPath,
  taskAckRow
} = await import('../entry/src/main/ets/models/TaskRouteCompat.ets');

const genericJson404 = {
  status: 404,
  code: 'not_found',
  rawBody: JSON.stringify({ error: 'Not Found', code: 'not_found' })
};

const localizedGeneric404 = {
  status: 404,
  code: 'not_found',
  rawBody: JSON.stringify({ error: 'The requested resource was not found.', code: 'not_found' })
};

const muxText404 = { status: 404, code: 'not_found', rawBody: '404 page not found\n' };

test('route absence recognizes the Hub mux/apierr generic 404 across languages', () => {
  assert.equal(isRouteAbsenceFailure(genericJson404), true);
  assert.equal(isRouteAbsenceFailure(localizedGeneric404), true);
  assert.equal(isRouteAbsenceFailure(muxText404), true);
  assert.equal(isRouteAbsenceFailure({
    status: 404,
    code: 'not_found',
    rawBody: JSON.stringify({ error: '找不到请求的内容。', code: 'not_found' })
  }), true);
  assert.equal(isRouteAbsenceFailure({
    status: 404,
    code: 'not_found',
    rawBody: JSON.stringify({ error: '要求された内容が見つかりません。', code: 'not_found' })
  }), true);
});

test('handler business 404s are never route absence, including a generic code with specific text', () => {
  for (const evidence of [
    { status: 404, code: 'todo_not_found', rawBody: JSON.stringify({ error: 'todo not found', code: 'todo_not_found' }) },
    { status: 404, code: 'task_not_found', rawBody: JSON.stringify({ error: 'task not found', code: 'task_not_found' }) },
    { status: 404, code: 'pipeline_not_found', rawBody: JSON.stringify({ error: 'pipeline not found', code: 'pipeline_not_found' }) },
    { status: 404, code: 'not_found', rawBody: JSON.stringify({ error: 'space not found', code: 'not_found' }) },
    { status: 404, code: 'not_found', rawBody: JSON.stringify({ error: 'agent not found', code: 'not_found' }) },
    { status: 404, code: 'ask_not_found', rawBody: JSON.stringify({ error: 'ask not found', code: 'ask_not_found' }) },
    // A bare 404 without the body cannot be distinguished from a handler refusal: fail closed.
    { status: 404, code: '', rawBody: '' },
    { status: 404, code: 'not_found' }
  ]) {
    assert.equal(isRouteAbsenceFailure(evidence), false, JSON.stringify(evidence));
    assert.equal(mayRetryLegacyPrefix('POST', evidence), false, 'writes must not replay on a business 404');
    assert.equal(mayRetryLegacyPrefix('PATCH', evidence), false);
    assert.equal(mayRetryLegacyPrefix('DELETE', evidence), false);
  }
});

test('explicit route codes and the pre-handler kernel gate permit the legacy retry', () => {
  for (const code of ['route_not_found', 'not_implemented', 'tasks_contracts_unavailable']) {
    const status = code === 'tasks_contracts_unavailable' ? 409 : code === 'not_implemented' ? 501 : 404;
    const evidence = { status, code };
    assert.equal(isRouteAbsenceFailure(evidence), true, code);
    assert.equal(mayRetryLegacyPrefix('POST', evidence), true, code);
  }
  // A real 409 business conflict must not be retried.
  assert.equal(mayRetryLegacyPrefix('POST', { status: 409, code: 'todo_close_active' }), false);
  assert.equal(mayRetryLegacyPrefix('POST', { status: 403, code: 'forbidden' }), false);
  assert.equal(mayRetryLegacyPrefix('POST', { status: 503, code: 'assistant_offline' }), false);
});

test('405 is retried only for the router-generated generic signature (ARK P1)', () => {
  // Bare ServeMux plain text: HubTransport.errorCode maps the non-JSON body to code http_error.
  const muxText405 = { status: 405, code: 'http_error', rawBody: 'Method Not Allowed\n' };
  assert.equal(isRouteAbsenceFailure(muxText405), true);
  assert.equal(mayRetryLegacyPrefix('POST', muxText405), true);
  assert.equal(mayRetryLegacyPrefix('GET', muxText405), true);
  // apierr/jsonRouteErrors generic localized bodies, with or without the standard code.
  for (const error of [
    'Method Not Allowed',
    'This operation is not supported.',
    '当前操作不受支持。',
    'この操作はサポートされていません。'
  ]) {
    const withCode = { status: 405, code: 'method_not_allowed', rawBody: JSON.stringify({ code: 'method_not_allowed', error }) };
    const codeless = { status: 405, code: 'http_error', rawBody: JSON.stringify({ error }) };
    assert.equal(isRouteAbsenceFailure(withCode), true, error);
    assert.equal(mayRetryLegacyPrefix('POST', withCode), true, error);
    assert.equal(isRouteAbsenceFailure(codeless), true, error);
  }
  // A bare code alone is NOT enough: a handler may emit 405 with a custom sentence.
  assert.equal(isRouteAbsenceFailure({ status: 405, code: 'method_not_allowed' }), false);
  assert.equal(mayRetryLegacyPrefix('POST', { status: 405, code: 'method_not_allowed' }), false);
  assert.equal(
    isRouteAbsenceFailure({ status: 405, code: 'method_not_allowed', rawBody: JSON.stringify({ code: 'method_not_allowed', error: 'this action is disabled for your role' }) }),
    false
  );
  assert.equal(
    mayRetryLegacyPrefix('POST', { status: 405, code: 'custom_405', rawBody: JSON.stringify({ code: 'custom_405', error: 'custom' }) }),
    false
  );
  // Empty 405 body cannot be classified: fail closed for writes.
  assert.equal(isRouteAbsenceFailure({ status: 405, code: '', rawBody: '' }), false);
});

test('reads and writes share the same strict absence predicate', () => {
  const business404 = { status: 404, code: 'not_found', rawBody: JSON.stringify({ error: 'space not found', code: 'not_found' }) };
  assert.equal(mayRetryLegacyPrefix('GET', business404), false);
  assert.equal(mayRetryLegacyPrefix('POST', business404), false);
  assert.equal(mayRetryLegacyPrefix('GET', genericJson404), true);
  assert.equal(mayRetryLegacyPrefix('POST', genericJson404), true);
  assert.equal(mayRetryLegacyPrefix('GET', muxText404), true);
  assert.equal(mayRetryLegacyPrefix('POST', muxText404), true);
});

test('legacyPathForTaskPath reverses the migrated twins with query preservation and verb-aware handoff', () => {
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/pipeline', 'GET'), '/api/v1/todos/todo-1/pipeline');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/pipeline/dispatch', 'POST'), '/api/v1/todos/todo-1/pipeline/dispatch');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/accept-verifications', 'POST'), '/api/v1/todos/accept-verifications');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/accept?manager=work', 'POST'), '/api/v1/todos/todo-1/accept?manager=work');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/asks/q1/answer', 'POST'), '/api/v1/todos/todo-1/asks/q1/answer');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/decisions?all=1&manager=w', 'GET'), '/api/v1/todos/todo-1/decisions?all=1&manager=w');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/decisions/d1', 'PATCH'), '/api/v1/todos/todo-1/decisions/d1');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/seen?manager=w', 'PUT'), '/api/v1/todos/todo-1/seen?manager=w');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/agents/m1/s1', 'PUT'), '/api/v1/todos/todo-1/agents/m1/s1');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/spaces/mac/web%2Fapp', 'DELETE'), '/api/v1/todos/todo-1/spaces/mac/web%2Fapp');
  // Handoff plural twin: GET stays plural, POST reverses to singular.
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/handoffs', 'GET'), '/api/v1/todos/todo-1/handoffs');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/handoffs', 'POST'), '/api/v1/todos/todo-1/handoff');
  // Bare item writes reverse for the Widget toggle; bare GET does not (envelope differs).
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1?manager=w', 'PATCH'), '/api/v1/todos/todo-1?manager=w');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1', 'GET'), undefined);
  // H1: the bare collection GET moved to /tasks as primary and may strict-fallback to the wide
  // /todos ledger on an N-1 Hub; collection POST create still has no legacy twin here.
  assert.equal(legacyPathForTaskPath('/api/v1/tasks', 'GET'), '/api/v1/todos');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks?manager=w', 'GET'), '/api/v1/todos?manager=w');
  assert.equal(legacyPathForTaskPath('/api/v1/tasks', 'POST'), undefined);
  // Personal module collection/item reverse to the legacy wide routes for the N-1 absence retry.
  assert.equal(legacyPathForTaskPath('/api/v1/modules/personal-todos/items', 'POST'), '/api/v1/todos');
  assert.equal(legacyPathForTaskPath('/api/v1/modules/personal-todos/items/p-1?manager=w', 'PATCH'), '/api/v1/todos/p-1?manager=w');
  // No twin for unmapped tails.
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/decisions/groups', 'GET'), undefined);
  assert.equal(legacyPathForTaskPath('/api/v1/tasks/todo-1/criteria/review', 'POST'), undefined);
});

test('taskPathForTodoPath is the forward mapping used by path builders', () => {
  assert.equal(taskPathForTodoPath('/api/v1/todos/todo-1/pipeline'), '/api/v1/tasks/todo-1/pipeline');
  assert.equal(taskPathForTodoPath('/api/v1/todos/todo-1/handoff'), '/api/v1/tasks/todo-1/handoffs');
  assert.equal(taskPathForTodoPath('/api/v1/todos/accept-verifications?manager=w'), '/api/v1/tasks/accept-verifications?manager=w');
  assert.equal(taskPathForTodoPath('/api/v1/todos'), undefined);
});

test('taskAckRow accepts both Core {task} and legacy {todo} envelopes', () => {
  assert.deepEqual(taskAckRow({ task: { id: 't1', seen_at: 'x' } }), { id: 't1', seen_at: 'x' });
  assert.deepEqual(taskAckRow({ todo: { id: 't1' } }), { id: 't1' });
  assert.equal(taskAckRow({ ok: true }), undefined);
});

test('canonicalMutationPath folds legacy journal paths to /tasks for cross-upgrade dedup', () => {
  // Migrated action/sub-resource families.
  assert.equal(canonicalMutationPath('/api/v1/todos/t1/accept', 'POST'), '/api/v1/tasks/t1/accept');
  assert.equal(canonicalMutationPath('/api/v1/todos/t1/retry', 'POST'), '/api/v1/tasks/t1/retry');
  assert.equal(canonicalMutationPath('/api/v1/todos/t1/decisions/d1', 'PATCH'), '/api/v1/tasks/t1/decisions/d1');
  assert.equal(canonicalMutationPath('/api/v1/todos/t1/asks/q/answer', 'POST'), '/api/v1/tasks/t1/asks/q/answer');
  assert.equal(canonicalMutationPath('/api/v1/todos/t1/seen?manager=w', 'PUT'), '/api/v1/tasks/t1/seen?manager=w');
  // Singular POST handoff maps to the plural canonical twin.
  assert.equal(canonicalMutationPath('/api/v1/todos/t1/handoff', 'POST'), '/api/v1/tasks/t1/handoffs');
  assert.equal(canonicalMutationPath('/api/v1/todos/t1/handoffs', 'GET'), '/api/v1/tasks/t1/handoffs');
  // Bare write item routes (Widget toggle / Tray done / ResourcePage save&remove).
  assert.equal(canonicalMutationPath('/api/v1/todos/t1?manager=w', 'PATCH'), '/api/v1/tasks/t1?manager=w');
  assert.equal(canonicalMutationPath('/api/v1/todos/t1', 'DELETE'), '/api/v1/tasks/t1');
  assert.equal(canonicalMutationPath('/api/v1/todos/t1', 'PUT'), '/api/v1/tasks/t1');
  // Method omitted: journals only contain writes, so bare /todos/{id} still normalizes.
  assert.equal(canonicalMutationPath('/api/v1/todos/t1'), '/api/v1/tasks/t1');
  // Already canonical stays canonical.
  assert.equal(canonicalMutationPath('/api/v1/tasks/t1/accept', 'POST'), '/api/v1/tasks/t1/accept');
  // Non-migrated paths and the wide collection create are untouched.
  assert.equal(canonicalMutationPath('/api/v1/todos', 'POST'), '/api/v1/todos');
  assert.equal(canonicalMutationPath('/api/v1/todos?manager=w', 'POST'), '/api/v1/todos?manager=w');
  assert.equal(canonicalMutationPath('/api/v1/sessions/m/s/messages', 'POST'), '/api/v1/sessions/m/s/messages');
  assert.equal(canonicalMutationPath('/api/v1/assistant/conversations', 'POST'), '/api/v1/assistant/conversations');
  // Explicit GET must not remap a bare item path (defensive; journals never store GETs).
  assert.equal(canonicalMutationPath('/api/v1/todos/t1', 'GET'), '/api/v1/todos/t1');
});

test('canonicalMutationPath folds a redundant scope manager query onto legacy no-query records', () => {
  // The W2 P2: old widget journal "/todos/t1" vs new "/tasks/t1?manager=work" in the same
  // [hub, work] MutationStore scope must dedupe to one key.
  assert.equal(
    canonicalMutationPath('/api/v1/todos/t1', 'PATCH', 'work'),
    '/api/v1/tasks/t1'
  );
  assert.equal(
    canonicalMutationPath('/api/v1/tasks/t1?manager=work', 'PATCH', 'work'),
    '/api/v1/tasks/t1'
  );
  assert.equal(
    canonicalMutationPath('/api/v1/todos/t1?manager=work', 'PATCH', 'work'),
    '/api/v1/tasks/t1'
  );
  // Other parameters survive the manager fold.
  assert.equal(
    canonicalMutationPath('/api/v1/tasks/t1?manager=work&x=1', 'PATCH', 'work'),
    '/api/v1/tasks/t1?x=1'
  );
  // A query naming a DIFFERENT manager is real cross-manager routing and must stay distinct.
  assert.equal(
    canonicalMutationPath('/api/v1/tasks/t1?manager=other', 'PATCH', 'work'),
    '/api/v1/tasks/t1?manager=other'
  );
  assert.equal(
    canonicalMutationPath('/api/v1/todos/t1?manager=other', 'PATCH', 'work'),
    '/api/v1/tasks/t1?manager=other'
  );
  // Without a scope manager the legacy behavior is preserved (query untouched).
  assert.equal(
    canonicalMutationPath('/api/v1/tasks/t1?manager=work', 'PATCH', ''),
    '/api/v1/tasks/t1?manager=work'
  );
  // Sub-resource twins get the same fold.
  assert.equal(
    canonicalMutationPath('/api/v1/tasks/t1/retry?manager=work', 'POST', 'work'),
    '/api/v1/tasks/t1/retry'
  );
});
