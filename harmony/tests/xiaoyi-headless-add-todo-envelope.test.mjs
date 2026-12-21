import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';

// Load the real HeadlessHubService.addTodo under Node. The class pulls in many Ark kit and
// presentation modules unrelated to todo creation; stub those, but keep the real Wire +
// TaskRouteCompat envelope logic on the path under test.
registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.')) return { url: 'headless-todo-test:kit', shortCircuit: true };
    const parent = context.parentURL || '';
    if (parent.endsWith('/xiaoyi/HeadlessHubService.ets')) {
      if (specifier === '../core/XiaoYiActions') return { url: 'headless-todo-test:xiaoyi-actions', shortCircuit: true };
      if (specifier === '../core/XiaoYiRoutes') return { url: 'headless-todo-test:xiaoyi-routes', shortCircuit: true };
      if (specifier === '../core/Domain') return { url: 'headless-todo-test:domain', shortCircuit: true };
      if (specifier === '../core/ClientLocale') return { url: 'headless-todo-test:client-locale', shortCircuit: true };
      if (specifier === '../core/AssistantWatches') return { url: 'headless-todo-test:watches', shortCircuit: true };
      if (specifier === '../models/AgentLaunchChoices') return { url: 'headless-todo-test:launches', shortCircuit: true };
      if (specifier === '../models/HealthIntake') return { url: 'headless-todo-test:intake', shortCircuit: true };
      if (specifier === '../platform/CredentialVault') return { url: 'headless-todo-test:vault', shortCircuit: true };
      if (specifier === '../platform/Pairing') return { url: 'headless-todo-test:pairing', shortCircuit: true };
      if (specifier === '../platform/LocalStore') return { url: 'headless-todo-test:local', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'headless-todo-test:transport', shortCircuit: true };
    }
    if (specifier === '../models/TaskRouteCompat' && parent.endsWith('/xiaoyi/HeadlessHubService.ets')) {
      return { url: new URL('../models/TaskRouteCompat.ets', parent).href, shortCircuit: true };
    }
    if (parent.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, parent);
      if (existsSync(base.pathname + '.ts') && !existsSync(base.pathname + '.ets')) {
        return { url: new URL(base.pathname + '.ts', base).href, shortCircuit: true };
      }
      return { url: new URL(base.pathname + '.ets', base).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'headless-todo-test:kit') {
      return { format: 'module', shortCircuit: true, source: `
        export const common = {};
        export const screenLock = {};
        export const i18n = {};
        export const util = { generateRandomUUID: () => 'op-uuid-1' };
      ` };
    }
    if (url === 'headless-todo-test:transport') {
      return {
        format: 'module', shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
              super(code || 'request_failed');
              this.status = status; this.code = code; this.rawBody = rawBody;
            }
          }
          export class EndpointConfig { constructor() {} }
          export class HubTransport { close() {} }
        `
      };
    }
    if (url === 'headless-todo-test:local') {
      return { format: 'module', shortCircuit: true, source: 'export class LocalStore { async open() {} async close() {} }' };
    }
    if (url === 'headless-todo-test:vault') {
      return { format: 'module', shortCircuit: true, source: 'export class CredentialVault {}' };
    }
    if (url === 'headless-todo-test:pairing') {
      return { format: 'module', shortCircuit: true, source: 'export class Pairing {}' };
    }
    if (url === 'headless-todo-test:xiaoyi-routes') {
      return {
        format: 'module', shortCircuit: true,
        source: 'export const XiaoYiRoute = {}; export const buildXiaoYiRouteUri = () => "persona://open?dest=todos"; export const createXiaoYiRoute = () => "todos";'
      };
    }
    if (url === 'headless-todo-test:domain') {
      return { format: 'module', shortCircuit: true, source: 'export const scopeKey = (x) => String(x);' };
    }
    if (url === 'headless-todo-test:client-locale') {
      return { format: 'module', shortCircuit: true, source: 'export const clientLocale = () => "en";' };
    }
    if (url === 'headless-todo-test:intake') {
      return { format: 'module', shortCircuit: true, source: 'export const intakeAmount = () => undefined; export const intakeRoute = "/intake";' };
    }
    if (url === 'headless-todo-test:launches') {
      return { format: 'module', shortCircuit: true, source: 'export const loadAgentSetups = async () => []; export class RecentAgentSetup {}' };
    }
    if (url === 'headless-todo-test:watches') {
      return { format: 'module', shortCircuit: true, source: 'export const assistantWatchPausePath = () => ""; export const assistantWatchResumePath = () => ""; export const assistantWatchesPath = () => ""; export const parseAssistantWatchMutationResponse = () => ({}); export const parseAssistantWatchesListResponse = () => [];' };
    }
    if (url === 'headless-todo-test:xiaoyi-actions') {
      // The class only calls XiaoYi route/transport/Wire helpers in addTodo; provide every named
      // import so ESM instantiation succeeds even though the type-only names are stripped.
      const names = ['XiaoYiInteraction','XiaoYiMachine','XiaoYiMeetingOccurrence','XiaoYiMeetingSummary','XiaoYiMeetingTargetQuery','XiaoYiMuteRules','XiaoYiPushItem','XiaoYiSession','XiaoYiStatusSummary','XiaoYiSwarmItem','XiaoYiSwarmSummary','XiaoYiTranscriptEntry','XiaoYiWatchRule','XiaoYiWatchesSummary','buildApprovalPayload','buildPushItem','buildXiaoYiScopedDeepLink','enqueueOutboxItem','extractLatestAssistantAnswer','extractPublishedModules','formatStatusSummary','formatWatchesSummary','hasSensitiveXiaoYiText','isRecordingModuleAllowed','normalizeXiaoYiCaptureTarget','parseStoredHubModules','planXiaoYiVoiceCapture','pruneOutboxItems','sanitizeXiaoYiId','selectLiveSession','selectMachine','selectPendingApprovals','selectWatchRule','selectXiaoYiMeetingTarget','serializeStoredHubModules','summarizeXiaoYiNextMeetings','summarizeXiaoYiSwarmStatus','takeOutboxBatch'];
      return { format: 'module', shortCircuit: true, source: names.map(n => `export const ${n} = undefined;`).join('\n') };
    }
    if (url.endsWith('.ts')) {
      return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }), shortCircuit: true };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { HeadlessHubService } = await import('../entry/src/main/ets/xiaoyi/HeadlessHubService.ets');

function makeService(responses) {
  const service = Object.create(HeadlessHubService.prototype);
  service.openConnection = async () => ({ host: 'hub.test', transport: { close() {} } });
  const calls = [];
  service.requestJson = async (conn, path, method, body, opId) => {
    calls.push({ path, method, body, opId });
    const handler = responses[path];
    if (typeof handler === 'function') return handler();
    if (handler instanceof Error) throw handler;
    return handler;
  };
  return { service, calls };
}

test('addTodo unwraps the Core {"task":…} envelope without losing id/title (P1)', async () => {
  const { service } = makeService({
    '/api/v1/tasks': { task: { id: 't-1', title: 'Server Title' } }
  });
  const result = await service.addTodo('Server Title');
  assert.equal(result.id, 't-1');
  assert.equal(result.title, 'Server Title');
});

test('addTodo unwraps the legacy {"todo":…} envelope', async () => {
  const { service } = makeService({
    '/api/v1/tasks': { todo: { id: 't-2', title: 'Legacy Title' } }
  });
  const result = await service.addTodo('Legacy Title');
  assert.equal(result.id, 't-2');
  assert.equal(result.title, 'Legacy Title');
});

test('addTodo falls back to /todos on a generic 405 router signature and keeps the legacy envelope', async () => {
  const httpError = new Error('Hub HTTP 405');
  httpError.status = 405;
  httpError.code = 'http_error';
  httpError.rawBody = 'Method Not Allowed\n';
  const { service, calls } = makeService({
    '/api/v1/tasks': httpError,
    '/api/v1/todos': { todo: { id: 't-3', title: 'Fallback Title' } }
  });
  const result = await service.addTodo('Fallback Title');
  assert.equal(result.id, 't-3');
  assert.equal(result.title, 'Fallback Title');
  assert.deepEqual(calls.map(c => c.path), ['/api/v1/tasks', '/api/v1/todos']);
});

test('addTodo does not retry on a handler-level custom 405', async () => {
  const custom405 = new Error('nope');
  custom405.status = 405;
  custom405.code = 'method_not_allowed';
  custom405.rawBody = JSON.stringify({ code: 'method_not_allowed', error: 'custom handler refusal' });
  const { service, calls } = makeService({ '/api/v1/tasks': custom405 });
  await assert.rejects(() => service.addTodo('X'), /nope/);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].path, '/api/v1/tasks');
});
