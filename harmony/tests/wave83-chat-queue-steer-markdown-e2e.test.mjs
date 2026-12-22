import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { on, once } from 'node:events';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { forwardPrefix } from '../entry/src/main/ets/core/ChatForwardWire.ts';
import { canSendQueueNow, extractComposerQueue, queueKeepSwapped } from '../entry/src/main/ets/core/ComposerQueue.ts';
import { mainConversationData } from '../entry/src/main/ets/core/DefaultConversation.ts';
import { followUpSendPlan } from '../entry/src/main/ets/core/FollowUpDelivery.ts';
import { markdownInlineText, parseMarkdown } from '../entry/src/main/ets/core/Markdown.ts';
import { buildDirectionMentionContext, buildMentionRows, detectMentionToken } from '../entry/src/main/ets/core/MentionMenu.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');

// Keep TestAbility, the runner, the selected suite and the actual chat wire codecs. No simulated UI clicks.
const hooks = registerHooks({
  resolve(name, context, next) {
    if (name.startsWith('@') || name.endsWith('/NativeContext') ||
        (name.endsWith('.test') && !name.endsWith('/ChatQueueSteerE2E.test'))) {
      return { url: 'wave83:platform', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && name.startsWith('.') && !name.endsWith('.ts')) {
      const ext = name.includes('/core/') ? '.ts' : '.ets';
      return { url: new URL(name + ext, context.parentURL).href, shortCircuit: true };
    }
    return next(name, context);
  },
  load(url, context, next) {
    if (url === 'wave83:platform') return { format: 'module', shortCircuit: true, source: `
      export const args = {}, suites = [], tests = [], TEST_MODULE = 'entry_test';
      export const bindNativeTestContext = () => {}, fixtureArgument = key => args['-s ' + key] || '';
      export class UIAbility {}
      export const abilityDelegatorRegistry = {
        getArguments: () => ({ parameters: args }), getAbilityDelegator: () => ({})
      };
      export const Hypium = { hypiumTest: (delegator, options, register) => register() };
      export function describe(name, register) { suites.push(name); register(); }
      export function it(name, flags, run) { tests.push(run); }
      export const ConfigurationConstant = {}, TestRunner = {}, Driver = {}, Component = {}, MatchPattern = {};
      export const ON = {}, On = {}, expect = {}, http = {}, nativeIPv6TransportTests = {};
      export const nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {}, wave79CoreTests = {}, wave79VisualTests = {};
      export default undefined;
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(read(url).replace(/@(ObservedV2|Trace)\s+/g, '')) };
    return next(url, context);
  }
});
const { args, suites, tests } = await import('wave83:platform');
const { default: TestAbility } = await import('../entry/src/ohosTest/ets/testability/TestAbility.ets');
const { withSourceContext, messageDisplay } = await import('../entry/src/main/ets/models/Compatibility.ets');
hooks.deregister();

test('aa -s mockHubSuite chatQueueSteer registers only the live suite through TestAbility', () => {
  args['-s mockHubSuite'] = 'chatQueueSteer';
  new TestAbility().onCreate();
  assert.deepEqual(suites, ['ChatQueueSteerE2E']);
  assert.equal(tests.length, 1);
  assert.equal(typeof tests[0], 'function');
  assert.doesNotMatch(read('../entry/src/ohosTest/ets/test/List.test.ets'), /ChatQueueSteer|mockHubSuite/);
});

async function startHub(t) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const child = spawn('python3', ['-IB', script], {
    env: { PATH: process.env.PATH, PORT: '0', MOCK_DEVICE_TOKEN: 'mock', MOCK_TASKS: '1', MOCK_LEADERS: '1',
      MOCK_PERSONA_QUEUE: '1', MOCK_ECHO_SENT: '1', MOCK_ECHO_SECONDS: '0.2', MOCK_SYNC_REVS: '1' },
    stdio: ['ignore', 'pipe', 'inherit']
  });
  let spawnError = null;
  let closed = false;
  const closePromise = new Promise(resolve => child.once('close', () => { closed = true; resolve(); }));
  const errorPromise = new Promise((_, reject) => child.once('error', err => { spawnError = err; reject(err); }));
  errorPromise.catch(() => {});
  const lines = createInterface({ input: child.stdout });
  t.after(async () => {
    lines.close();
    if (!closed && !spawnError && child.exitCode === null && child.signalCode === null) {
      child.kill();
      await closePromise;
    }
  });
  const timeout = setTimeout(() => lines.close(), 20000);
  const readUrl = (async () => {
    for await (const line of lines) {
      const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
      if (match) return 'http://' + match[1];
    }
    if (spawnError) throw spawnError;
    assert.fail('Mock Hub did not announce a loopback port');
  })();
  try {
    return await Promise.race([readUrl, errorPromise]);
  } finally { clearTimeout(timeout); }
}

test('live Hub queues a follow-up, steers only owner messages and streams a Direction reply', async t => {
  const base = await startHub(t);
  const signal = AbortSignal.timeout(15000);
  async function call(path, body) {
    const response = await fetch(base + path, { signal, method: body ? 'POST' : 'GET',
      headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    assert.equal(response.status, 200, path);
    return response.json();
  }
  await call('/mock/reset');
  const assistant = await call('/api/v1/assistant');
  const main = mainConversationData(assistant);
  const { machine_id, session_id } = main;
  const target = machine_id + '/' + session_id, session = '/api/v1/sessions/' + target;
  const changeState = state => call(`/mock/session_state?mid=${machine_id}&sid=${session_id}&state=${state}`);
  const socket = new WebSocket(base.replace('http:', 'ws:') + '/api/v1/ws',
    ['persona', 'persona-auth.' + Buffer.from('mock').toString('base64url')]);
  const messages = on(socket, 'message', { signal, close: ['close'] });
  t.after(() => { socket.close(); return messages.return(); });
  let followUpCommitted = false;
  const followUpId = 'queue-follow-up';
  async function frame(type, matches = () => true) {
    for (;;) {
      const event = await messages.next();
      assert.ok(!event.done, 'WebSocket closed waiting for ' + type);
      const data = JSON.parse(event.value[0].data);
      if (data.type === 'items' && here(data) && data.items?.some(item => item.client_msg_id === followUpId)) {
        followUpCommitted = true;
      }
      if (data.type === type && matches(data)) return data;
    }
  }
  const hello = await frame('hello');
  assert.equal(socket.protocol, 'persona');
  socket.send(JSON.stringify({ type: 'subscribe', machine_id, session_id }));
  const here = data => data.machine_id === machine_id && data.session_id === session_id;
  assert.ok((await frame('items', here)).backlog);
  async function queuePush(expected) {
    // An echo can advance the revision before a same-length reorder arrives.
    const push = await frame('sessions', data => data.machine_id === machine_id &&
      data.sessions.some(row => row.session_id === session_id && row.queued?.length === expected.length &&
        expected.every((text, index) => row.queued[index] === text)));
    const row = push.sessions.find(row => row.session_id === session_id);
    assert.deepEqual(row.queued, expected);
    assert.deepEqual(mainConversationData(await call('/api/v1/assistant')).queued, expected);
    return extractComposerQueue(row);
  }

  assert.equal(main.state, 'working');
  assert.equal(main.queued_relayed, 1);
  const [first, second, relay] = main.queued;
  const plan = followUpSendPlan(main, { assistant: true, interject: assistant.interject_background });
  assert.equal(plan.queueing, true);
  const followUp = { text: 'Check the release date', client_msg_id: 'queue-follow-up' };
  if (plan.steer !== undefined) followUp.steer = plan.steer;
  assert.deepEqual(await call(session + '/messages', followUp), { ok: true });
  const queue = await queuePush([first, second, followUp.text, relay]);
  assert.equal(queue.ownCount, 3);
  assert.equal(canSendQueueNow(queue), true);
  const edit = { keep: queueKeepSwapped(queue.ownCount, 2, -1) };
  assert.deepEqual((await call(session + '/queue', edit)).queue, [first, second, followUp.text]);
  await queuePush([first, followUp.text, second, relay]);
  assert.deepEqual((await call('/mock/queue_edits')).edits, [edit]);
  assert.deepEqual(await call(session + '/queue/send-now', {}), { sent: true });
  assert.equal(canSendQueueNow(await queuePush([relay])), false);
  assert.deepEqual((await call('/mock/send_nows')).send_nows, [target]);

  await changeState('idle');
  // Drain followUp's MOCK_ECHO_SENT items frame before posting the Direction question so timers cannot race.
  if (!followUpCommitted) {
    await frame('items', data => here(data) && data.items.some(item => item.client_msg_id === followUp.client_msg_id));
  }
  const { leaders } = await call('/api/v1/assistant/leaders');
  const directions = leaders.map(leader => {
    assert.ok(assistant.leaders.includes(leader.id));
    const chat = assistant.conversations.find(row => row.session_id === leader.id);
    return { ...leader, machineId: chat.machine_id, sessionId: chat.session_id, lastText: chat.last_text,
      manager: assistant.manager, external: false };
  });
  const { query } = detectMentionToken('@增长'); // i18n-ignore: MOCK_LEADERS fixture
  const [choice] = buildMentionRows({ query, isAssistant: true, selfKey: target, directions,
    usedPaths: [], dirEntries: [], workspaces: [], sessions: [], labels: { asContextPill: 'Context' } });
  assert.equal(choice.kind, 'direction');
  assert.equal(choice.title, query);
  const context = buildDirectionMentionContext(choice.direction, { quoteDirection: 'Direction: {title}', quoteLast: '{text}' });
  const question = 'How is the launch going?';
  const post = { client_msg_id: 'direction-question', text: withSourceContext(question, JSON.stringify(context), hello.features) };
  assert.deepEqual(await call(session + '/messages', post), { ok: true });
  assert.deepEqual((await call('/mock/sent')).sent, [followUp, post]);
  const routes = (await call('/mock/sent_to')).sent;
  assert.deepEqual(routes, [followUp, post].map(({ text, client_msg_id }) => ({ machine_id, session_id, text, client_msg_id })));
  const echo = await frame('items', data => here(data) && data.items.some(item => item.client_msg_id === post.client_msg_id));
  const user = echo.items.find(item => item.client_msg_id === post.client_msg_id);
  assert.equal(user.role, 'user');
  assert.equal(user.text, post.text);
  const { entries, rest } = forwardPrefix(user.text);
  assert.equal(rest, question);
  assert.equal(messageDisplay(user.text).text, question);
  assert.equal(entries.length, 1);
  assert.equal(entries[0].direction_id, choice.direction.id);
  assert.equal(entries[0].conversation_id, choice.direction.id);
  assert.equal(entries[0].url, 'persona://session/' + machine_id + '/' + choice.direction.id);

  await changeState('working');
  const heading = '## Launch update', markdown = heading + '\n\n**Ready for review**';
  const stream = '/mock/say?stream=1&steps=2&ms=30&text=' + encodeURIComponent(markdown);
  await call(stream + '&upto=' + heading.length);
  assert.equal((await frame('delta', here)).text, heading.slice(0, Math.floor(heading.length / 2)));
  assert.equal((await frame('delta', here)).text, heading);
  assert.deepEqual((await call(session + '/items?after_seq=' + user.seq)).items, []);
  await call(stream);
  assert.equal((await frame('delta', here)).text, markdown.slice(0, Math.floor(markdown.length / 2)));
  assert.equal((await frame('delta', here)).text, markdown);
  const [reply] = (await frame('items', here)).items;
  assert.equal(reply.role, 'assistant');
  assert.equal(reply.text, markdown);
  assert.ok(reply.seq > user.seq);
  await changeState('idle');
  assert.deepEqual((await call(session + '/items?after_seq=' + user.seq)).items, [reply]);
  const blocks = parseMarkdown(reply.text);
  assert.equal(blocks[0].kind, 'heading');
  assert.equal(blocks[1].inlines[0].kind, 'bold');
  assert.deepEqual(blocks.map(block => markdownInlineText(block.inlines)), ['Launch update', 'Ready for review']);
  const renderer = read('../entry/src/main/ets/components/MarkdownText.ets');
  assert.match(
    renderer,
    /block\.kind\s*===\s*'heading'\)\s*\{\s*Column\(\{[^}]*\}\)\s*\{\s*this\.systemInlineText\(block\.inlines,[^;]*?this\.headingSize\(block\.level\),[^;]*?block\.level\s*<=\s*2\s*\?\s*FontWeight\.Bold\s*:\s*600\)\s*:\s*FontWeight\.Bold/
  );
  assert.match(
    renderer,
    /node\.kind\s*===\s*'bold'\s*\?\s*\(this\.chatReply\s*\|\|\s*this\.compactHeadings\s*\?\s*600\s*:\s*FontWeight\.Bold\)\s*:\s*weight/
  );
});

test('Index and Conversation remain below the shell line limits', () => {
  for (const [file, limit] of [['pages/Index', 6800], ['components/Conversation', 6500]]) {
    const lines = read('../entry/src/main/ets/' + file + '.ets').split('\n').length;
    assert.ok(lines < limit, `${file}: ${lines} lines (limit < ${limit})`);
  }
});
