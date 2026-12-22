import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import * as replay from '../entry/src/main/ets/core/XiaoYiA2AReplay.ts';
import * as actions from '../entry/src/main/ets/core/XiaoYiActions.ts';
import * as catalog from '../entry/src/main/ets/core/XiaoYiIntentCatalog.ts';
import * as routes from '../entry/src/main/ets/core/XiaoYiRoutes.ts';
import * as meetings from '../entry/src/main/ets/core/MeetingsBooking.ts';
import * as watches from '../entry/src/main/ets/core/AssistantWatches.ts';
import { evaluateInteractiveApprovalSafety } from '../entry/src/main/ets/core/XiaoYiInteractiveCardState.ts';
import { scopeKey } from '../entry/src/main/ets/core/Domain.ts';

const main = new URL('../entry/src/main/', import.meta.url);
const read = path => readFileSync(new URL(path, main), 'utf8');
registerHooks({
  resolve(specifier, ctx, next) {
    if (ctx.parentURL?.includes('/ets/core/') && /^\.\/\w+$/.test(specifier)) {
      return next(specifier + '.ts', ctx);
    }
    return next(specifier, ctx);
  }
});
const { approvalImpact } = await import('../entry/src/main/ets/core/ApprovalExplanation.ts');
const a2a = await import('../entry/src/main/ets/core/XiaoYiA2AEngine.ts');
const { XiaoYiA2AEngine, A2ATaskState: State } = a2a;

// Execute the actual ArkTS methods, not a second implementation of the dispatch policy.
// Only the SDK decorators, storage, network and ability launch are replaced by local doubles.
function ark(path, exports, dependencies = {}) {
  const source = read('ets/' + path + '.ets')
    .replace(/^import [^;]+;\n/gm, '').replace(/^export (default )?/gm, '')
    .replace(/^@InsightIntent(?:Entity|Entry)\(\{[\s\S]*?^\}\)\n/gm, '')
    .replace(/@ObservedV2\s*|@Trace\s+/g, '');
  const js = stripTypeScriptTypes(source, { mode: 'transform' });
  return new Function(...Object.keys(dependencies), `${js}\nreturn { ${exports} };`)(...Object.values(dependencies));
}
const { Wire, HubProfile } = ark('models/Wire', 'Wire, HubProfile');
const { intakeRoute, intakeAmount } = ark('models/HealthIntake', 'intakeRoute, intakeAmount', { Wire });
const compat = ark('models/TaskRouteCompat', 'taskAckRow, domainDetailRow, isRouteAbsenceFailure');
const screenLock = {};
class HttpFailure extends Error {
  constructor(status) { super('http_error'); this.status = status; }
}
class HubTransport {
  constructor(config) { this.config = config; }
  async request(path) {
    assert.equal(path, '/api/v1/managers');
    return JSON.stringify(HubTransport.roster);
  }
  close() {}
}
const service = ark('xiaoyi/HeadlessHubService', 'HeadlessHubService, HeadlessHubFailure', {
  ...replay, ...actions, ...catalog, ...meetings, ...watches, ...routes, ...compat, Wire, HubProfile,
  intakeAmount, intakeRoute, screenLock, HttpFailure, HubTransport, EndpointConfig: class {}, scopeKey, approvalImpact, evaluateInteractiveApprovalSafety,
  util: { generateRandomUUID: () => 'op-1' }, LocalStore: class {}, CredentialVault: class {},
  loadAgentSetups: JSON.parse, setTimeout: (fn) => setTimeout(fn, 0)
});
const { HeadlessHubService, HeadlessHubFailure } = service;
const tr = key => key;
const { XiaoYiRuntimeContext } = ark('xiaoyi/XiaoYiRuntimeContext', 'XiaoYiRuntimeContext', { ...service, ...actions, tr });
const runtime = { ...service, ...actions, ...catalog, ...routes, tr, XiaoYiRuntimeContext,
  Strings: { bind() {} }, insightIntent: { AppIntentEntity: class {}, QueryType: { BY_PROPERTY: 1 } },
  InsightIntentEntryExecutor: class {} };
const entities = ark('xiaoyi/intents/PersonaIntentEntities',
  'okIntentResult, errorIntentResult, runPersonaIntent, PersonaMachineEntity, PersonaSessionEntity', runtime);
const profile = { id: 'home', manager: 'personal', baseUrl: 'https://example.com' };
const storageKey = 'xiaoyi:["home","personal"]:a2a-contexts';
const lockedReads = new Set(['CheckPersonaStatus', 'CheckNextMeeting', 'CheckSwarmStatus', 'QueryPersonaWatches']);
const samples = {
  AskPersona: { question: 'Hello' }, CheckPersonaStatus: {}, SendAgentTask: { prompt: 'Review' },
  ApproveFirstPending: {}, AddPersonaTodo: { title: 'Walk' }, LogPersonaWater: { amountMl: 250 },
  PushPersonaItem: { body: 'News', link: 'https://example.com/' }, StartPersonaRecording: {},
  OpenPersonaDestination: { destination: 'session', machine: 'm1', session: 's1' },
  SearchPersonaKnowledge: { query: 'Plan' }, QueryPersonaWatches: { status: 'active' },
  TogglePersonaWatch: { watchId: 'w1', action: 'pause' }, CheckNextMeeting: {},
  ManageMeetingJoin: { meetingId: 'e1', action: 'join' }, CheckSwarmStatus: {},
  QuickVoiceCapture: { content: 'Walk', target: 'todo' }
};
const executors = new Map();
for (const name of Object.keys(samples)) {
  const id = name + 'Intent';
  executors.set(name, ark('xiaoyi/intents/' + id, id, { ...runtime, ...entities })[id]);
}
function fixture() {
  const hub = new HeadlessHubService({});
  const store = new Map([['profiles', JSON.stringify({ active: 'home', profiles: [profile] })]]);
  const rows = {
    machines: [{ id: 'm1', name: 'Computer', online: true, manager: 'personal' }],
    sessions: [{ id: 's1', machine_id: 'm1', title: 'Private session', state: 'working', swarm: { present: true, active: true } }],
    interactions: [{ id: 'd1', kind: 'permission', tool_name: 'Read', tool_input: { file_path: '/workspace/notes.txt' }, summary: 'Private approval', status: 'open', machine_id: 'm1', session_id: 's1' }],
    watches: [{ id: 'w1', title: 'Private watch', status: 'active' }],
    events: [{ provider: 'zoom', event_id: 'e1', title: 'Private schedule', private: false,
      start: new Date(Date.now() + 300000).toISOString(), end: new Date(Date.now() + 3600000).toISOString() }]
  };
  const f = { hub, store, rows, locked: false, calls: [], launches: [], closed: 0 };
  screenLock.isScreenLocked = async () => f.locked;
  hub.local = { keys: (prefix, part) => [...store.keys()].filter(key => key.startsWith(prefix) && store.get(key).includes(part)),
    open() {}, close() { f.closed++; }, remove: key => store.delete(key), get: key => store.get(key) ?? '',
    put: (key, val) => store.set(key, val), revision: () => 0,
    async updateRecords(key, epoch, values, deletions, current, expected) {
      for (const [k, v] of expected) if ((store.get(k) ?? '') !== v) throw new Error('request_updated');
      for (const [k, v] of values) store.set(k, v);
    } };
  hub.effectiveLocale = () => 'en';
  hub.isRecordingModuleAllowed = async () => true;
  // Keep the real requestJson, including its last lock and cancellation check before transport.
  hub.openConnection = async (id, manager) => {
    const owner = await hub.loadActiveProfile(id);
    const selectedManager = owner.manager;
    if (manager !== undefined) owner.manager = manager;
    return { profile: owner, selectedManager, scope: scopeKey({ groupId: owner.id, managerId: owner.manager }), host: 'example.com',
      transport: { close() {}, async request(path, method, body, opId) {
        f.calls.push({ path, method, body, owner, opId });
        if (f.respond) {
          const response = f.respond(path, method);
          if (response !== undefined) return JSON.stringify(response);
        }
        if (path.endsWith('/assistant')) return JSON.stringify({ main: 'main', main_machine_id: 'm1' });
        if (path.includes('/items?')) return JSON.stringify({ items: path.includes('after_seq')
          ? [{ seq: 1, role: 'assistant', kind: 'text', text: 'Private answer' }] : [] });
        if (path.includes('/meetings/upcoming')) return JSON.stringify({ events: rows.events });
        if (path.includes('/kb-search')) return JSON.stringify({ hits: [{ path: 'Private note' }] });
        if (path.endsWith('/tasks')) return JSON.stringify({ task: { id: 't1', title: 'Walk' } });
        if (path.endsWith('/pause')) return JSON.stringify({ watch: { ...rows.watches[0], status: 'paused' } });
        const key = path.split('?')[0].split('/').at(-1);
        return JSON.stringify({ [key]: rows[key] });
      } } };
  };
  XiaoYiRuntimeContext.get = () => ({ applicationInfo: { name: 'app' } });
  XiaoYiRuntimeContext.openHub = () => hub;
  f.run = name => f.execute(name, samples[name]);
  f.execute = (name, args) => {
    const intent = new (executors.get(name))();
    intent.context = { async startAbility(want) { f.launches.push(want); } };
    return Object.assign(intent, args).onExecute();
  };
  f.writes = () => f.calls.filter(c => c.method !== 'GET');
  return f;
}

function sink() {
  return { states: [], parts: [], updateStatus(id, state) { this.states.push([id, state]); },
    addArtifact(id, artifact) { this.parts.push({ id, artifact }); } };
}
const request = (taskId, userInput, contextId = 'ctx') => ({ taskId, userInput, contextId, parts: [], locale: 'en' });

export {
  fixture, ark, sink, request, a2a, XiaoYiA2AEngine, State, service, runtime, entities, profile,
  storageKey, screenLock, samples, read, HttpFailure, HubTransport, Wire, scopeKey, actions, catalog,
  HeadlessHubService, HeadlessHubFailure, XiaoYiRuntimeContext, main, lockedReads, routes
};
