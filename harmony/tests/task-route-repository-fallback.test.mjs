import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { randomUUID } from 'node:crypto';

globalThis.__personaMutationTestUUID = randomUUID;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_screen_video.so') return { url: 'task-compat-test:so', shortCircuit: true };
    if (specifier === '@kit.ArkData' || specifier === '@kit.AbilityKit') return { url: 'task-compat-test:kit', shortCircuit: true };
    if (specifier.endsWith('/core/StorageOwnership') || ['../core/ChatDiagnostics', '../core/OutboundSenders', '../core/DriverDescriptor', '../core/SurfaceStream', '../core/DecisionEvidenceState', '../core/ViewExpr', '../core/FeedTailProtocol', '../core/ExecutionPermission', '../core/HubCompat', '../core/MeshPairing'].includes(specifier)) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier.endsWith('/core/ScheduleTemplates') || specifier.endsWith('/core/ScheduleTags') || specifier.endsWith('/core/ScheduledRunOutcomes')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier.endsWith('/core/PhoneSettingsPermissions') || specifier.endsWith('/core/IdleCloseSettings')) return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (specifier.endsWith('/core/ModelSpeed')) return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (specifier.endsWith('/core/IntegrationsV2') || specifier.endsWith('/core/ClientLocale')) return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'task-compat-test:arkts', shortCircuit: true };
    if (specifier.endsWith('/platform/LocalStore')) return { url: 'task-compat-test:local', shortCircuit: true };
    if (specifier.endsWith('/platform/HubTransport')) return { url: 'task-compat-test:transport', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'task-compat-test:so') return { format: 'module', source: 'export default {};', shortCircuit: true };
    if (url === 'task-compat-test:arkts') return { format: 'module', source: 'export const util={generateRandomUUID:globalThis.__personaMutationTestUUID};', shortCircuit: true };
    if (url === 'task-compat-test:kit') return { format: 'module', source: 'export const relationalStore={SecurityLevel:{S3:3},ConflictResolution:{ON_CONFLICT_REPLACE:1},getRdbStore:async()=>{throw new Error("no rdb");}};export const common={};', shortCircuit: true };
    if (url === 'task-compat-test:local') return { format: 'module', source: 'export class LocalStore {}', shortCircuit: true };
    if (url === 'task-compat-test:transport') {
      return {
        format: 'module',
        source: `export class EndpointConfig {}
export class HubTransport { async request(...args){return globalThis.__compatRequest(...args);} async requestBytes(){return new ArrayBuffer(0);} }
export class HttpFailure extends Error { constructor(status,code,resultUnknown=false,resultPending=false,userMessage='',requestId='',todoId='',todoTitle='',todoUrl='',rawBody=''){super(code);this.name='HttpFailure';this.status=status;this.code=code;this.resultUnknown=resultUnknown;this.resultPending=resultPending;this.userMessage=userMessage;this.requestId=requestId;this.todoId=todoId;this.todoTitle=todoTitle;this.todoUrl=todoUrl;this.rawBody=rawBody;} }`,
        shortCircuit: true
      };
    }
    if (url.endsWith('.ts')) return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
// Extensionless specifier is intercepted by the hook above and resolves to the stub transport,
// whose HttpFailure is the same class HubRepository uses in its instanceof checks.
const { HttpFailure } = await import('../entry/src/main/ets/platform/HubTransport');

function makeRepo(handler) {
  const requests = [];
  globalThis.__compatRequest = async (path, method, body, op, bytes, timeout, headers) => {
    requests.push({ path, method, body, headers });
    const result = await handler({ path, method, body, headers });
    if (result instanceof Error) throw result;
    return JSON.stringify(result);
  };
  const repo = new HubRepository({ managerId: 'work', hubId: 'h1' }, undefined, () => {}, 'work');
  return { repo, requests };
}

function route404(code, error) {
  return new HttpFailure(404, code, false, false, '', '', '', '', '', JSON.stringify({ code, error }));
}

test('the repository tries /tasks first and retries /todos once on a generic mux 404', async () => {
  const { repo, requests } = makeRepo(async ({ path }) => {
    if (path.startsWith('/api/v1/tasks/')) throw route404('not_found', 'Not Found');
    return { ok: true };
  });
  const out = await repo.call('/api/v1/tasks/t1/accept', 'POST', { asked_at: 'round' });
  assert.equal(out.ok, true);
  assert.deepEqual(requests.map(r => r.path), [
    '/api/v1/tasks/t1/accept',
    '/api/v1/todos/t1/accept'
  ]);
  assert.equal(requests[0].method, 'POST');
});

test('a handler business 404 on /tasks never replays a write at /todos (ARK P2)', async () => {
  const { repo, requests } = makeRepo(async ({ path }) => {
    if (path.startsWith('/api/v1/tasks/')) throw route404('task_not_found', 'task not found');
    return { ok: true };
  });
  await assert.rejects(
    repo.call('/api/v1/tasks/t1/spaces/mac/room', 'PUT', {}),
    e => e.status === 404 && e.code === 'task_not_found'
  );
  assert.equal(requests.length, 1);
  assert.match(requests[0].path, /^\/api\/v1\/tasks\//);
});

test('a generic-code but specific-text business 404 does not replay writes', async () => {
  const { repo, requests } = makeRepo(async () => {
    throw route404('not_found', 'space not found');
  });
  await assert.rejects(repo.call('/api/v1/tasks/t1/spaces/mac/room', 'DELETE', {}));
  assert.equal(requests.length, 1);
});

test('the pre-handler tasks_contracts_unavailable 409 permits one legacy retry', async () => {
  const { repo, requests } = makeRepo(async ({ path }) => {
    if (path.startsWith('/api/v1/tasks/')) throw new HttpFailure(409, 'tasks_contracts_unavailable');
    return { ok: true };
  });
  const out = await repo.call('/api/v1/tasks/t1/retry', 'POST', {});
  assert.equal(out.ok, true);
  assert.deepEqual(requests.map(r => r.path), ['/api/v1/tasks/t1/retry', '/api/v1/todos/t1/retry']);
});

test('a real 409 conflict is not replayed', async () => {
  const { repo, requests } = makeRepo(async () => {
    throw new HttpFailure(409, 'todo_close_active');
  });
  await assert.rejects(repo.call('/api/v1/tasks/t1/accept', 'POST', {}), e => e.code === 'todo_close_active');
  assert.equal(requests.length, 1);
});

test('reads retry on the strict generic absence too', async () => {
  const { repo, requests } = makeRepo(async ({ path }) => {
    if (path.startsWith('/api/v1/tasks/')) throw route404('not_found', 'Not Found');
    return { pipeline: { state: 'ready' } };
  });
  const out = await repo.call('/api/v1/tasks/t1/pipeline', 'GET');
  assert.equal(out.pipeline.state, 'ready');
  assert.deepEqual(requests.map(r => r.path), ['/api/v1/tasks/t1/pipeline', '/api/v1/todos/t1/pipeline']);
});

test('manager query is preserved on the legacy retry', async () => {
  const { repo, requests } = makeRepo(async ({ path }) => {
    if (path.startsWith('/api/v1/tasks/')) throw route404('not_found', 'Not Found');
    return { ok: true };
  });
  await repo.call('/api/v1/tasks/t1/seen?manager=other', 'PUT', {});
  assert.equal(requests[1].path, '/api/v1/todos/t1/seen?manager=other');
});
