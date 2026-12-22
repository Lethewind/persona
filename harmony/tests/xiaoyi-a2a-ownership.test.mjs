import test from 'node:test';
import assert from 'node:assert/strict';
import {
  fixture, ark, sink, request, a2a, XiaoYiA2AEngine, State, runtime, profile, scopeKey, storageKey
} from './xiaoyi-runtime-fixture.mjs';

const adapter = 'xiaoyi/agent/PersonaAgentExtensionAbility';
const sdk = { ...runtime, ...a2a, AgentExtensionAbility: class {} };
const { HeadlessA2ABridge } = ark(adapter, 'HeadlessA2ABridge', sdk);
const engineFor = f => new XiaoYiA2AEngine(new HeadlessA2ABridge(f.hub));
const turn = (task, text, message = task, context = 'ctx') => ({ ...request(task, text, context), messageId: message });
async function run(engine, req, method = 'Execute') {
  const out = sink();
  await engine.handleMethod(method, req, out);
  return { ...out, state: out.states.at(-1)?.[1] };
}
function select(f, changes) {
  const next = { ...profile, ...changes };
  f.store.set('profiles', JSON.stringify({ active: next.id, profiles: [next] }));
}

test('distinct upcoming times still require a choice; a stale scope cannot fetch meetings', async () => {
  const f = fixture();
  f.rows.events.push({ ...f.rows.events[0], event_id: 'later', start: new Date(Date.now() + 900000).toISOString() });
  const engine = engineFor(f);
  const out = await run(engine, turn('meeting', 'Join next meeting'));
  assert.equal(out.state, State.INPUT_REQUIRED);
  assert.deepEqual(out.parts[0].artifact.metadata.choices, ['e1', 'later']);
  assert.deepEqual(f.writes(), []);
  f.calls.length = 0;
  await assert.rejects(f.hub.manageMeetingJoin('join', { meetingId: 'later' }, false, '', undefined, undefined, 'other'), /needs_screen/);
  assert.deepEqual(f.calls, []);
  assert.equal((await run(engine, turn('meeting', 'later', 'answer'))).state, State.COMPLETED);
  assert.equal(JSON.parse(f.writes()[0].body).event_id, 'later');
});

test('restarted extensions reject either replay identity and expire reservations after 24 hours', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 10000 });
  const f = fixture();
  const req = turn('original-task', 'Add todo: private note', 'original-message');
  assert.equal((await run(engineFor(f), req)).state, State.COMPLETED);
  const ledger = await f.hub.readReplay();
  assert.doesNotMatch(ledger, /original-task|original-message|private note/);
  await f.hub.close();
  const restarted = fixture();
  for (const [key, value] of f.store) restarted.store.set(key, value);
  t.mock.timers.tick(86400000 - 1);
  for (const resend of [req, { ...req, taskId: 'different' }, { ...req, messageId: 'different' }]) {
    assert.equal((await run(engineFor(restarted), resend)).state, State.REJECTED);
  }
  assert.deepEqual(restarted.writes(), []);
  t.mock.timers.tick(1);
  assert.equal((await run(engineFor(restarted), req)).state, State.COMPLETED);
  assert.equal(restarted.writes()[0].opId, f.writes()[0].opId);
});

test('replay claims are atomic across engines and fail closed on store failure', async () => {
  const f = fixture();
  const results = await Promise.all(['a', 'b', 'c'].map(task => run(engineFor(f), turn(task, 'Log water 250', 'same-message'))));
  assert.deepEqual(results.map(r => r.state).sort(), [State.COMPLETED, State.REJECTED, State.REJECTED]);
  assert.equal(f.writes().length, 1);
  f.hub.local.updateRecords = async () => { throw new Error('unavailable'); };
  assert.notEqual((await run(engineFor(f), turn('new', 'Log water 200'))).state, State.COMPLETED);
  assert.equal(f.writes().length, 1);
});

test('every mutation reuses a transport-safe Hub key for the same message, even under a new task ID', async () => {
  const keys = new Set();
  for (const text of ['Hello', 'Send to agent: Review', 'Join meeting', 'Add todo: walk', 'Log water 200', 'Voice note: walk']) {
    const message = `msg-${keys.size}`;
    const send = async task => {
      const f = fixture();
      const out = await run(engineFor(f), turn(task, text, message));
      assert.equal(out.state, State.COMPLETED, text);
      assert.equal(f.writes().length, 1);
      const { path, body, opId } = f.writes()[0];
      assert.match(opId, /^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$/);
      if (path.endsWith('/messages')) assert.equal(JSON.parse(body).client_msg_id, opId);
      if (path.includes('/intake')) assert.equal(JSON.parse(body).id, opId);
      return opId;
    };
    const key = await send('first');
    assert.equal(await send('retry'), key);
    assert.ok(!keys.has(key));
    keys.add(key);
  }
});

test('live and persisted dialogue owners fence all fresh commands, including read-only commands', async () => {
  const f = fixture();
  const engine = engineFor(f);
  assert.equal((await run(engine, turn('bind', 'Hello'))).state, State.COMPLETED);
  select(f, { id: 'office' });
  f.calls.length = 0;
  for (const text of ['Send to agent: review', 'Add todo: walk', 'Log water', 'Join meeting', 'Check status', 'Search knowledge: note']) {
    const id = `fresh-${text.length}-${text.charAt(0)}`;
    assert.equal((await run(engine, turn(id, text))).state, State.REJECTED, text);
  }
  assert.deepEqual(f.calls, []);
  const restarted = fixture();
  for (const [key, value] of f.store) restarted.store.set(key, value);
  assert.equal((await run(engineFor(restarted), turn('after-restart', 'Add todo: walk'))).state, State.REJECTED);
  assert.deepEqual(restarted.calls, []);
});

test('a switch between context validation and opening the connection cannot redirect reads or writes', async () => {
  const f = fixture();
  const bridge = new HeadlessA2ABridge(f.hub);
  const validate = bridge.commandSelection.bind(bridge);
  bridge.commandSelection = async ctx => {
    const selected = await validate(ctx);
    select(f, { id: 'office' });
    return selected;
  };
  for (const text of ['Add todo: walk', 'Search knowledge: notes', 'Check status', 'Next meeting', 'Swarm status', 'Start recording']) {
    select(f, profile);
    const out = await run(new XiaoYiA2AEngine(bridge), turn('t', text));
    assert.equal(out.state, State.REJECTED, text);
    assert.deepEqual(out.parts, []);
  }
  assert.deepEqual(f.calls, []);
});

test('clearing manager during selection stops both scoped and root writes', async () => {
  for (const action of [hub => hub.sendAgentTask('test'), hub => hub.logWater(200)]) {
    const f = fixture();
    f.respond = () => { select(f, { manager: '' }); };
    await assert.rejects(action(f.hub), /needs_screen/);
    assert.deepEqual(f.writes(), []);
  }
});

test('pending main questions exclude other contexts and direct session sends until reply, cancel or expiry', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 1000 });
  for (const mode of ['reply', 'cancel', 'expire']) {
    const f = fixture();
    f.rows.interactions = [{ ...f.rows.interactions[0], kind: 'question', session_id: 'main' }];
    f.rows.sessions[0].id = 'main';
    f.rows.sessions[0].state = 'idle';
    const engine = engineFor(f);
    const initial = turn('question', 'Hello');
    assert.equal((await run(engine, initial)).state, State.INPUT_REQUIRED);
    assert.equal((await run(engine, turn('other', 'Hello', 'second', 'unbound'))).state, State.REJECTED);
    assert.equal((await run(engine, turn('direct', 'Send to agent: Hello', 'third', 'unbound'))).state, State.REJECTED);
    assert.equal(f.writes().length, 1);
    f.rows.interactions = [];
    if (mode === 'reply') {
      assert.equal((await run(engine, turn('question', 'log water', 'reply'))).state, State.COMPLETED);
      assert.equal(JSON.parse(f.writes()[1].body).text, 'log water');
    } else {
      if (mode === 'expire') t.mock.timers.tick(600000);
      const cancel = await run(engine, initial, 'Cancel');
      assert.equal(cancel.state, mode === 'expire' ? State.REJECTED : State.CANCELED);
    }
    assert.equal((await run(engine, turn('released', 'Hello', 'released', 'unbound'))).state, State.COMPLETED);
  }
});

test('a new extension cannot answer a reserved question by starting a fresh task', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 10000 });
  const f = fixture();
  f.rows.interactions[0].session_id = 'main';
  const engine = engineFor(f);
  assert.equal((await run(engine, turn('first', 'Hello'))).state, State.INPUT_REQUIRED);
  engine.cancelAll();
  const restarted = fixture();
  for (const [key, value] of f.store) restarted.store.set(key, value);
  const next = engineFor(restarted);
  assert.equal((await run(next, turn('fresh', 'Hello', 'new', 'another'))).state, State.REJECTED);
  assert.deepEqual(restarted.writes(), []);
  t.mock.timers.tick(600000);
  assert.equal((await run(next, turn('later', 'Hello', 'later', 'another'))).state, State.COMPLETED);
});

test('Cancel during an answer revokes its reply capability and releases its conversation', async () => {
  const f = fixture();
  f.rows.interactions[0].session_id = 'main';
  const engine = engineFor(f);
  const initial = turn('first', 'Hello');
  assert.equal((await run(engine, initial)).state, State.INPUT_REQUIRED);
  const answering = run(engine, turn('first', 'reply', 'answer'));
  assert.equal((await run(engine, initial, 'Cancel')).state, State.CANCELED);
  await answering;
  assert.equal((await run(engine, turn('first', 'reply', 'retry'))).state, State.REJECTED);
  assert.equal(f.writes().length, 1);
  f.rows.interactions = [];
  assert.equal((await run(engine, turn('fresh', 'Hello', 'fresh', 'another'))).state, State.COMPLETED);
});

const questions = async f => Object.keys(JSON.parse(await f.hub.readReplay(true) || '{}'));
function askOnMain(f) {
  f.rows.interactions[0].session_id = 'main';
  Object.assign(f.rows.sessions[0], { id: 'main', state: 'idle' });
}

test('the conversation is already fenced at POST, across engines, direct sends and restart', async () => {
  const f = fixture();
  askOnMain(f);
  const entered = Promise.withResolvers(), resume = Promise.withResolvers();
  const requestJson = f.hub.requestJson.bind(f.hub);
  f.hub.requestJson = async (conn, path, ...args) => {
    if (path.endsWith('/messages') && !f.writes().length) {
      entered.resolve();
      await resume.promise;
    }
    return requestJson(conn, path, ...args);
  };
  const engine = engineFor(f);
  const initial = turn('owner', 'Hello');
  const running = run(engine, initial);
  await entered.promise;
  const keys = await questions(f);
  assert.equal(keys.length, 1);
  assert.match(keys[0], /^[a-f0-9]{64}$/);
  assert.equal((await run(engineFor(f), turn('second', 'Hello', 'other', 'other'))).state, State.REJECTED);
  await assert.rejects(f.hub.sendAgentTask('Hello'), /needs_screen/);
  await assert.rejects(f.hub.sendShareMessage('Hello'), /needs_screen/);
  await assert.rejects(f.hub.askPersona('Hello'), /needs_screen/);
  assert.deepEqual(f.writes(), []);
  resume.resolve();
  assert.equal((await running).state, State.INPUT_REQUIRED);
  assert.deepEqual(await questions(f), keys);
  const restarted = fixture();
  for (const [key, value] of f.store) restarted.store.set(key, value);
  await assert.rejects(restarted.hub.askPersona('Hello'), /needs_screen/);
  assert.equal((await run(engine, initial, 'Cancel')).state, State.CANCELED);
  assert.deepEqual(await questions(f), []);
});

test('two unbound dialogues racing the same target have exactly one writer', async () => {
  const f = fixture();
  askOnMain(f);
  const results = await Promise.all(['left', 'right'].map(id => run(engineFor(f), turn(id, 'Hello', id, id))));
  assert.deepEqual(results.map(r => r.state).sort(), [State.INPUT_REQUIRED, State.REJECTED]);
  assert.equal(f.writes().length, 1);
  assert.equal((await questions(f)).length, 1);
});

test('Cancel while final delivery awaits the lock check immediately releases the target', async () => {
  const f = fixture();
  askOnMain(f);
  const bridge = new HeadlessA2ABridge(f.hub);
  const engine = new XiaoYiA2AEngine(bridge);
  const req = turn('owner', 'Hello');
  const checking = Promise.withResolvers(), resume = Promise.withResolvers();
  const ask = bridge.askPersona.bind(bridge);
  bridge.askPersona = async (...args) => {
    const result = await ask(...args);
    bridge.isDeviceLocked = () => { checking.resolve(); return resume.promise; };
    return result;
  };
  const running = run(engine, req);
  await checking.promise;
  assert.equal((await run(engine, req, 'Cancel')).state, State.CANCELED);
  assert.deepEqual(await questions(f), []);
  resume.resolve(false);
  assert.ok(!(await running).parts.some(p => p.artifact.name === 'persona_input_required'));
});

test('Cancel on INPUT_REQUIRED revokes the newly transferred reply before Execute unwinds', async () => {
  const f = fixture();
  askOnMain(f);
  const engine = engineFor(f);
  const req = turn('owner', 'Hello');
  const out = sink();
  let cancel;
  out.updateStatus = (_, state) => {
    if (state === State.INPUT_REQUIRED) cancel = run(engine, req, 'Cancel');
  };
  await engine.handleMethod('Execute', req, out);
  assert.equal((await cancel).state, State.CANCELED);
  assert.deepEqual(await questions(f), []);
  assert.equal((await run(engine, turn('owner', 'Reply', 'again'))).state, State.REJECTED);
  assert.equal(f.writes().length, 1);
});

test('release conflicts and storage errors retry only cleanup, never the committed delivery', async () => {
  for (const mode of ['dialogue', 'direct', 'share', 'one-shot']) {
    const f = fixture();
    const replace = f.hub.replaceReplay.bind(f.hub);
    let releases = 0;
    f.hub.replaceReplay = async (old, next, ledger) => {
      if (ledger && next === '{}') {
        if (++releases === 1) throw new Error('unavailable');
        if (releases <= 10) return false;
      }
      return replace(old, next, ledger);
    };
    if (mode === 'dialogue') assert.equal((await run(engineFor(f), turn('owner', 'Hello'))).state, State.COMPLETED);
    if (mode === 'direct') await f.hub.sendAgentTask('Hello');
    if (mode === 'share') await f.hub.sendShareMessage('Hello');
    if (mode === 'one-shot') await f.hub.askPersona('Hello');
    assert.equal(f.writes().length, 1);
    assert.deepEqual(await questions(f), []);
  }
});

test('a repeated question renews the same claim without a release gap, even at capacity', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 1000 });
  const f = fixture();
  askOnMain(f);
  const engine = engineFor(f);
  assert.equal((await run(engine, turn('owner', 'Hello'))).state, State.INPUT_REQUIRED);
  const [key] = await questions(f);
  const raw = await f.hub.readReplay(true);
  const full = JSON.parse(raw);
  for (let i = 0; i < 63; i++) full[i.toString(16).padStart(64, '0')] = Date.now();
  await f.hub.replaceReplay(raw, JSON.stringify(full), true);
  t.mock.timers.tick(599999);
  const writes = [];
  const replace = f.hub.replaceReplay.bind(f.hub);
  f.hub.replaceReplay = async (old, next, ledger) => {
    if (ledger) writes.push(JSON.parse(next)[key]);
    return replace(old, next, ledger);
  };
  assert.equal((await run(engine, turn('owner', 'Again', 'reply'))).state, State.INPUT_REQUIRED);
  assert.ok(writes.length && writes.every(at => at === Date.now()));
  t.mock.timers.tick(1);
  await assert.rejects(f.hub.sendAgentTask('Other'), /needs_screen/);
  f.rows.interactions = [];
  assert.equal((await run(engine, turn('owner', 'Done', 'last'))).state, State.COMPLETED);
  assert.deepEqual(await questions(f), []);
});

test('both reply budgets reject before askPersona and reclaim expired entries', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 1000 });
  for (const mode of ['ledger', 'memory']) {
    const f = fixture();
    const bridge = new HeadlessA2ABridge(f.hub);
    const engine = new XiaoYiA2AEngine(bridge);
    if (mode === 'ledger') {
      const full = {};
      for (let i = 0; i < 64; i++) full[i.toString(16).padStart(64, '0')] = Date.now();
      await f.hub.replaceReplay('', JSON.stringify(full), true);
    } else {
      for (let i = 0; i < 64; i++) {
        assert.equal((await run(engine, turn(`correction-${i}`, 'Add todo:'))).state, State.INPUT_REQUIRED);
      }
    }
    const ask = t.mock.method(bridge, 'askPersona');
    assert.equal((await run(engine, turn('overflow', 'Hello'))).state, State.REJECTED, mode);
    assert.equal(ask.mock.callCount(), 0);
    assert.deepEqual(f.writes(), []);
    t.mock.timers.tick(600000);
    assert.equal((await run(engine, turn('fresh', 'Hello'))).state, State.COMPLETED);
    assert.equal(ask.mock.callCount(), 1);
    assert.deepEqual(await questions(f), []);
  }
});

test('legacy manager pin rejects roster drift and snapshot changes; explicit selection keeps the fence', async () => {
  for (const mode of ['drift', 'contextless', 'root', 'snapshot', 'explicit', 'unresolved']) {
    const f = fixture();
    askOnMain(f);
    select(f, { manager: '' });
    let resolved = mode === 'unresolved' ? '' : 'personal';
    const open = f.hub.openConnection;
    f.hub.openConnection = async (...args) => {
      const conn = await open(...args);
      if (!conn.profile.manager && !args[2]) conn.profile.manager = resolved;
      conn.scope = scopeKey({ groupId: conn.profile.id, managerId: conn.profile.manager });
      return conn;
    };
    const bridge = new HeadlessA2ABridge(f.hub);
    const validate = bridge.commandSelection.bind(bridge);
    bridge.commandSelection = async ctx => {
      const selection = await validate(ctx);
      if (['drift', 'contextless', 'root'].includes(mode)) resolved = 'other';
      if (mode === 'snapshot') select(f, profile);
      return selection;
    };
    const engine = new XiaoYiA2AEngine(bridge);
    const first = await run(engine, turn('first', mode === 'root' ? 'Log water 250' : 'Hello', 'initial', mode === 'contextless' ? '' : 'ctx'));
    if (mode !== 'explicit') {
      assert.equal(first.state, State.REJECTED, mode);
      assert.deepEqual(f.calls, []);
      continue;
    }
    assert.equal(first.state, State.INPUT_REQUIRED);
    select(f, profile);
    assert.equal((await run(engineFor(f), turn('other', 'Hello', 'second', 'another'))).state, State.REJECTED);
    f.rows.interactions = [];
    assert.equal((await run(engine, turn('first', 'Reply', 'reply'))).state, State.COMPLETED);
    assert.equal(f.writes().length, 2);
  }
});

test('identical session IDs in other resolved workspaces and different main sessions remain usable', async () => {
  const f = fixture();
  askOnMain(f);
  const engine = engineFor(f);
  assert.equal((await run(engine, turn('home', 'Hello'))).state, State.INPUT_REQUIRED);
  f.rows.interactions = [];
  for (const [id, changes] of [['office', { id: 'office' }], ['hub', { hubId: 'another' }], ['manager', { manager: 'team' }]]) {
    select(f, changes);
    assert.equal((await run(engine, turn(id, 'Hello', id, id))).state, State.COMPLETED, id);
    assert.equal((await run(engine, turn(id + '-bound', 'Again', id + '-reply', id))).state, State.COMPLETED, id);
  }
  select(f, profile);
  f.respond = path => path.endsWith('/assistant') ? { main: 'new-main', main_machine_id: 'm1' } : undefined;
  assert.equal((await run(engine, turn('new', 'Hello', 'fresh', 'new'))).state, State.COMPLETED);
  await assert.rejects(f.hub.sendAgentTask('Other'), /needs_screen/);
  assert.equal((await questions(f)).length, 1);
});

test('a reply cannot move to a different persisted target', async () => {
  const f = fixture();
  askOnMain(f);
  const engine = engineFor(f);
  assert.equal((await run(engine, turn('first', 'Hello'))).state, State.INPUT_REQUIRED);
  const bindings = JSON.parse(f.store.get(storageKey));
  bindings.ctx.sessionId = 'other';
  f.store.set(storageKey, JSON.stringify(bindings));
  assert.equal((await run(engine, turn('first', 'Reply', 'next'))).state, State.REJECTED);
  assert.equal(f.writes().length, 1);
  assert.deepEqual(await questions(f), []);
});

test('unanswerable, withheld, failed and cancelled questions leave no capability or ledger entry', async () => {
  for (const mode of ['contextless', 'messageless', 'progress', 'final', 'error', 'cancel-reserve', 'cancel-promote']) {
    const f = fixture();
    askOnMain(f);
    const bridge = new HeadlessA2ABridge(f.hub);
    const engine = new XiaoYiA2AEngine(bridge);
    const req = turn('first', 'Hello');
    if (mode === 'contextless') req.contextId = '';
    if (mode === 'messageless') req.messageId = undefined;
    if (mode === 'progress') {
      // The service stays unlocked. Only the first queued progress check sees a
      // lock; the engine must remember it even after the device unlocks again.
      let checks = 0;
      bridge.isDeviceLocked = async () => ++checks === 2;
    }
    if (mode === 'final') {
      const ask = bridge.askPersona.bind(bridge);
      bridge.askPersona = async (...args) => {
        const result = await ask(...args);
        f.locked = true;
        return result;
      };
    }
    if (mode === 'error') f.respond = path => { if (path.includes('after_seq')) throw new Error('offline'); };
    if (mode.startsWith('cancel-')) {
      const replace = f.hub.replaceReplay.bind(f.hub);
      let count = 0;
      f.hub.replaceReplay = async (old, next, ledger) => {
        const ok = await replace(old, next, ledger);
        if (ledger && ++count === (mode === 'cancel-reserve' ? 1 : 2)) await run(engine, req, 'Cancel');
        return ok;
      };
    }
    const out = await run(engine, req);
    assert.notEqual(out.state, State.INPUT_REQUIRED, mode);
    if (['contextless', 'messageless', 'progress', 'final'].includes(mode)) assert.equal(out.state, State.COMPLETED, mode);
    if (mode === 'progress') assert.deepEqual(out.parts, []);
    assert.ok(!out.parts.some(p => p.artifact.name === 'persona_input_required'), mode);
    assert.deepEqual(await questions(f), [], mode);
    assert.equal((await run(engine, req, 'Cancel')).state, State.REJECTED, mode);
    assert.equal(f.writes().length, mode === 'cancel-reserve' ? 0 : 1, mode);
    f.locked = false;
    f.respond = undefined;
    f.rows.interactions = [];
    assert.equal((await run(engineFor(f), turn('fresh', 'Hello', 'fresh', 'other'))).state, State.COMPLETED, mode);
  }
});

test('invalid amounts and empty prompts accept typed corrections, never new command dispatch', async () => {
  for (const [initial, correction, field, expected] of [
    ['Add todo:', 'log water', 'title', 'log water'], ['Send to agent: on Computer:', 'add todo: walk', 'text', 'add todo: walk'],
    ['Log water -1', '275 ml', 'amount', 275]
  ]) {
    const f = fixture();
    const engine = engineFor(f);
    const first = turn('correction', initial);
    assert.equal((await run(engine, first)).state, State.INPUT_REQUIRED);
    const answer = { ...turn('correction', correction, 'response'), continuation: true };
    assert.equal((await run(engine, { ...answer, contextId: 'foreign' })).state, State.REJECTED);
    if (field === 'amount') {
      assert.equal((await run(engine, { ...answer, messageId: 'invalid', userInput: 'add todo: walk' })).state, State.INPUT_REQUIRED);
    }
    assert.deepEqual(f.writes(), []);
    assert.equal((await run(engine, answer)).state, State.COMPLETED, initial);
    assert.equal(JSON.parse(f.writes()[0].body)[field], expected);
    assert.equal((await run(engineFor(f), first)).state, State.REJECTED);
    assert.equal(f.writes().length, 1);
  }
});

test('locked service summaries and A2A cards omit destination and workspace, including empty summaries', async () => {
  for (const empty of [false, true]) {
    const f = fixture();
    if (empty) for (const key of Object.keys(f.rows)) f.rows[key] = [];
    f.locked = true;
    for (const method of ['checkStatus', 'checkNextMeeting', 'queryWatches', 'checkSwarmStatus']) {
      const result = await f.hub[method]();
      for (const key of ['profileId', 'managerId']) assert.ok(!(key in result));
      if (result.summary) assert.equal(result.deepLinkUri, '');
      assert.doesNotMatch(JSON.stringify(result), /home|personal|Private |persona:\/\//);
    }
    const engine = engineFor(f);
    for (const [id, text] of ['Next meeting', 'Swarm status', 'Check status'].entries()) {
      const out = await run(engine, turn(`read-${id}`, text));
      assert.equal(out.parts[0].artifact.metadata.deepLinkUri, '');
      assert.doesNotMatch(JSON.stringify(out), /home|personal|Private |profileId|managerId|persona:\/\//);
    }
  }
});

test('a lock after posting an Assistant message completes without a retry or private progress', async () => {
  for (const stage of ['post', 'final', 'progress']) {
    const f = fixture();
    f.respond = path => {
      if ((stage === 'post' && path.endsWith('/messages')) || (stage === 'final' && path.endsWith('/interactions'))) f.locked = true;
      if (stage === 'final' && path.includes('after_seq')) return { items: [] };
      if (stage === 'final' && path.endsWith('/interactions')) return { interactions: [{ ...f.rows.interactions[0], session_id: 'main' }] };
    };
    const bridge = new HeadlessA2ABridge(f.hub);
    if (stage === 'progress') bridge.askPersona = async (_q, _s, _m, progress, _cancel, _target, _ctx, operation) => {
      operation.onCommitted();
      f.locked = true;
      progress('Private progress', true);
      return { answer: 'Private answer' };
    };
    const out = await run(new XiaoYiA2AEngine(bridge), turn('ask', 'Hello'));
    assert.equal(out.state, State.COMPLETED, stage);
    assert.deepEqual(out.parts, []);
    if (stage !== 'progress') assert.equal(f.writes().length, 1);
  }
});

test('PerceptionSuggest avoids locked Hub I/O and never exposes pairing state after a late lock', async () => {
  for (const initial of [true, false]) {
    let locked = initial;
    let calls = 0;
    const engine = new XiaoYiA2AEngine({
      isDeviceLocked: async () => locked,
      async checkStatus() { calls++; locked = true; throw new Error('xiaoyi_not_paired'); },
      async isRecordingAllowed() { calls++; return true; }
    });
    const out = await run(engine, request('suggest', ''), 'PerceptionSuggest');
    assert.equal(calls, initial ? 0 : 2);
    assert.equal(out.state, State.COMPLETED);
    assert.deepEqual(out.parts, []);
  }
});

test('outer security fields veto nested inline approvals; either terminal status closes the interaction', async () => {
  for (const [key, value] of Object.entries({ outward_write: true, message_preview: 'outbound', decision_class: 'money',
    tool_name: 'Write', tool_input: { command: 'change' }, plan_then: 'bypassPermissions', fields: [{ optional: false }],
    sender_options: [{ id: 'a' }], editable_text: '', lint_report: { hard_blocks: ['blocked'] } })) {
    const f = fixture();
    const interaction = { ...f.rows.interactions[0] };
    if (key === 'plan_then') interaction.kind = 'plan';
    f.rows.interactions = [{ interaction, [key]: value }];
    assert.equal((await f.hub.approveFirstPending()).needsScreen, true, key);
    assert.deepEqual(f.writes(), []);
  }
  for (const [inner, outer] of [['closed', 'open'], ['open', 'closed'], ['pending', 'resolved'], ['dismissed', 'pending'], [undefined, 'closed']]) {
    const f = fixture();
    f.rows.interactions = [{ status: outer, interaction: { ...f.rows.interactions[0], status: inner } }];
    await assert.rejects(f.hub.approveFirstPending(), /nothing_pending/);
    assert.deepEqual(f.writes(), []);
    f.rows.interactions[0].interaction.session_id = 'main';
    assert.equal((await f.hub.askPersona('Hello')).askUserPrompt, '');
  }
});

test('replaced connection cannot feed, authorize, disconnect or receive the new server response', () => {
  const events = [];
  let respond;
  let id = 0;
  const { PersonaAgentExtensionAbility } = ark(adapter, 'PersonaAgentExtensionAbility', {
    ...sdk, createA2AServer() {
      const server = ++id;
      return { start() {}, stop() { events.push(['stop', server]); }, onAuth: data => data,
        onMessage(data, reply) { events.push([server, data]); respond = reply; } };
    }
  });
  const ability = new PersonaAgentExtensionAbility();
  ability.hub = fixture().hub;
  ability.context = {};
  ability.engine = { cancelAll() {} };
  const proxy = name => ({ sendData: data => events.push([name, data]), authorize: data => events.push([name, data]) });
  const first = proxy('first'), second = proxy('second');
  ability.onConnect({}, first);
  ability.onData(first, 'one');
  ability.onConnect({}, second);
  respond('late');
  ability.onData(first, 'stale');
  ability.onAuth(first, 'stale');
  ability.onDisconnect({}, first);
  ability.onData(second, 'two');
  respond('ok');
  assert.deepEqual(events, [[1, 'one'], ['stop', 1], [2, 'two'], ['second', 'ok']]);
});
