import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import * as tasks from '../entry/src/main/ets/core/TasksKernel.ts';
import { resolvePersonalTodosSource } from '../entry/src/main/ets/core/PersonalTodos.ts';
import { parseWorkspaceInventory, parseWorkspaceRemoval } from '../entry/src/main/ets/core/AgentWorktree.ts';
import { gitReviewFilePatch, parseGitReviewResponse } from '../entry/src/main/ets/core/TurnChanges.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
const ets = path => import('data:text/javascript;base64,' + Buffer.from(stripTypeScriptTypes(read(path))).toString('base64'));
const wire = await ets('../entry/src/main/ets/models/TaskCoreWire.ets');
const { patchLines } = await ets('../entry/src/main/ets/models/WorkspaceBrowser.ets');
const manager = wire.taskManagerID('assistant');
const report = wire.taskID('todo_demo_report'), prep = wire.taskID('todo_demo_prep');
const machine = '/api/v1/machines/macbook';
const probe = '/mock/core-tasks-review';
const flags = {
  MOCK_TASKS: '1', MOCK_MANAGERS: '1', MOCK_MACHINES_KEEP: 'macbook', MOCK_CORE_TASKS: '1',
  MOCK_TASK_BLOCKERS: '1', MOCK_PERSONAL_TODOS: 'off', MOCK_TURN_CHANGES: '1', MOCK_REVIEW: '1', MOCK_FILES: '1'
};

test('TestAbility registers only the selected live suite and never adds it to the default run', async t => {
  // Run the real Hypium registration callbacks, not the device-only test bodies.
  const hooks = registerHooks({
    resolve(name, context, next) {
      if (name.startsWith('@') || name.endsWith('/NativeContext') ||
        (name.endsWith('.test') && !/\/(CoreTasksBoardReview|PlanOwnerConfirm|ChatQueueSteer)E2E\.test$/.test(name))) {
        return { url: 'wave87:platform', shortCircuit: true };
      }
      if (context.parentURL?.endsWith('.ets') && name.startsWith('.') && !name.endsWith('.ts')) {
        const ext = name.includes('/core/') ? '.ts' : '.ets';
        return { url: new URL(name + ext, context.parentURL).href, shortCircuit: true };
      }
      return next(name, context);
    },
    load(url, context, next) {
      if (url === 'wave87:platform') return { format: 'module', shortCircuit: true, source: `
        export const args = {}, suites = [], TEST_MODULE = 'entry_test', bindNativeTestContext = () => {};
        export const abilityDelegatorRegistry = { getArguments: () => ({ parameters: args }), getAbilityDelegator: () => ({}) };
        export const fixtureArgument = key => args['-s ' + key] || '';
        export class UIAbility {}
        export const Hypium = { hypiumTest: (_, options, register) => register() };
        export const describe = (name, fn) => { suites.push(name); fn(); }, cases = [], expect = {}, http = {};
        export const it = (name, level, body) => cases.push(body);
        export const ConfigurationConstant = {}, TestRunner = {}, Driver = {}, ON = {}, On = {}, Component = {}, MatchPattern = {};
        export const nativeIPv6TransportTests = {}, nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {};
        export const wave79CoreTests = {}, wave79VisualTests = {};
        export default () => suites.push('native');
      ` };
      if (!url.endsWith('.ets')) return next(url, context);
      let source = read(url);
      // Only the JSON helpers are needed, not the @ObservedV2 resource models below them.
      if (url.endsWith('/Wire.ets')) source = source.split('export class ImageLimits')[0];
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source) };
    }
  });
  t.after(() => hooks.deregister());
  const { args, suites, cases } = await import('wave87:platform');
  const { default: TestAbility } = await import('../entry/src/ohosTest/ets/testability/TestAbility.ets');
  function run(selector, classArg) {
    if (selector) args['-s mockHubSuite'] = selector;
    else delete args['-s mockHubSuite'];
    if (classArg) args['-s class'] = classArg;
    else delete args['-s class'];
    cases.length = 0;
    new TestAbility().onCreate();
    return suites.splice(0);
  }
  for (const classArg of [undefined, 'CoreTasksBoardReviewE2E', 'CoreTasksBoardReviewE2E#case']) {
    assert.deepEqual(run(classArg ? undefined : 'coreTasksBoardReview', classArg), ['CoreTasksBoardReviewE2E']);
    assert.equal(cases.length, 1);
    assert.equal(typeof cases[0], 'function');
  }
  assert.deepEqual(run('chatQueueSteer'), ['ChatQueueSteerE2E']);
  assert.deepEqual(run('planOwnerConfirm'), ['PlanOwnerConfirmE2E']);
  assert.deepEqual(run('smoke'), ['MockHubHarnessSmoke']);
  assert.throws(() => run('unknown'), /Unsupported mockHubSuite/);
  assert.deepEqual([...new Set(run(''))], ['native']);
  args['-s mockHubSmoke'] = '1';
  assert.deepEqual(run(''), ['MockHubHarnessSmoke']);
  assert.doesNotMatch(read('../entry/src/ohosTest/ets/test/List.test.ets'), /CoreTasksBoardReview/);
});

const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));

async function startHub(t, review = true) {
  const env = { PATH: process.env.PATH, PORT: '0', MOCK_DEVICE_TOKEN: 'mock', ...flags };
  if (review) env.MOCK_CORE_TASKS_REVIEW = '1';
  const child = spawn('python3', ['-IB', script], { env, stdio: ['ignore', 'pipe', 'inherit'] });
  const lines = createInterface({ input: child.stdout });
  const closed = new Promise(resolve => child.once('close', resolve));
  let childError;
  t.after(async () => {
    lines.close();
    if (child.pid && child.exitCode === null && child.signalCode === null) {
      child.kill('SIGTERM');
      const force = setTimeout(() => child.kill('SIGKILL'), 2000);
      try {
        await closed;
      } finally {
        clearTimeout(force);
      }
    }
    if (childError) throw childError;
  });
  const base = await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('mock Hub startup timeout')), 20000);
    child.on('error', error => {
      childError = error;
      clearTimeout(timer);
      reject(error);
    });
    closed.then(code => { clearTimeout(timer); reject(new Error('mock Hub closed before startup: ' + code)); });
    lines.on('line', line => {
      const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
      if (match) { clearTimeout(timer); resolve('http://' + match[1]); }
    });
  });
  return async (request, status = 200) => {
    const { path, method = 'GET', headers, body } = typeof request === 'string' ? { path: request } : request;
    const response = await fetch(base + path, { method, signal: AbortSignal.timeout(5000),
      headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json', ...headers },
      body: method === 'GET' ? undefined : body instanceof Uint8Array ? body : JSON.stringify(body ?? {}) });
    const result = await response.json();
    assert.equal(response.status, status, `${method} ${path}: ${JSON.stringify(result)}`);
    return result;
  };
}

test('Core Tasks: board, two-way dependency, execution, deliverables and authoritative gate removal', async t => {
  const call = await startHub(t);
  await call('/mock/reset');
  const roster = await call('/api/v1/managers');
  const owner = { roster: roster.managers, defaultManager: roster.default, targetManager: manager };
  assert.equal(roster.default, manager);
  assert.equal(resolvePersonalTodosSource(owner), 'core_tasks');
  assert.deepEqual(tasks.resolveTasksCapability(owner), { canRead: true, canWrite: true });
  const board = async filter => tasks.parseCoreTasksListResponse(await call(tasks.buildCoreTasksListRequest({ filter, manager })));
  const detail = async id => tasks.parseCoreTaskDetailResponse(await call(tasks.buildCoreTaskDetailRequest(id, manager)));
  const active = await board('active');
  assert.deepEqual(active.counts, { open: 3, closed: 0, needs_you: 0 });
  assert.deepEqual(active.tasks.map(row => [row.id, wire.parseCoreTaskPhase(row.phase)]),
    [[prep, 'idle'], [report, 'waiting'], ['todo_demo_release', 'waiting']]);
  assert.equal(wire.parseCoreTaskIdleReason(active.tasks[0].idle.reason), 'not_started');
  assert.deepEqual(active.tasks.map(tasks.formatCoreTaskStatusLabelKey),
    ['core_tasks_phase_idle', 'core_tasks_phase_waiting', 'core_tasks_phase_waiting']);
  assert.deepEqual(wire.parseCoreTaskPhase('future'), { unknown: 'future' });
  assert.equal(tasks.formatCoreTaskWaitSummary(active.tasks[1].wait, () => 'Blocked by {title}'), 'Blocked by Organize the test data');
  assert.equal(tasks.formatCoreTaskWaitSummary(active.tasks[2].wait, key => key), 'Waiting for the deploy');
  for (const tab of ['needs_you', 'closed']) assert.deepEqual((await board(tab)).tasks, []);
  const missing = await call(tasks.buildCoreTaskDetailRequest('missing', manager), 404);
  assert.ok(tasks.isTaskNotFound(404, missing.code));
  const task = await detail(report);
  const [gate] = tasks.activeCoreTaskGates(task.gates);
  assert.deepEqual([gate.id, gate.kind, gate.target, gate.target_title, gate.target_status],
    ['blk_demo_prep', 'todo_done', prep, 'Organize the test data', 'open']);
  assert.equal((await call(`/api/v1/tasks/${report}/gates`)).gates[0].id, gate.id);
  assert.deepEqual((await detail(gate.target)).blocks.map(row => [row.id, row.title]), [[report, 'Generate the report']]);
  assert.equal(task.roundsCount, 2);
  assert.equal(task.agents[0].title, 'Twelve hours of rain');
  assert.deepEqual(task.deliverableLinks.map(link => [link.kind, link.label, link.url]), [
    ['diff', 'Review forecast changes', `persona://session/macbook/${task.agents[0].session_id}`],
    ['report', 'Forecast report', 'https://example.org/report']
  ]);
  assert.match((await call(tasks.buildCoreTaskSatisfyGateRequest(report, gate.id, manager), 400)).error, /manual wait/);
  assert.equal((await detail(report)).task.phase, 'waiting');
  const remove = tasks.buildCoreTaskRemoveGateRequest(report, gate.id, manager);
  assert.deepEqual(await call(remove), { ok: true });
  const updated = await detail(report);
  assert.equal(updated.task.phase, 'idle');
  assert.deepEqual(tasks.activeCoreTaskGates(updated.gates), []);
  assert.deepEqual((await detail(prep)).blocks, []);
  assert.equal((await board('active')).tasks.find(row => row.id === report).phase, 'idle');
  assert.deepEqual((await call(probe)).requests.filter(r => r.method === 'DELETE'), [{
    method: 'DELETE', path: '/api/v1/tasks/todo_demo_report/gates/blk_demo_prep', manager, query: {}, body: {}, empty_object: true
  }]);
  await call('/mock/reset');
  assert.deepEqual((await call(probe)).requests, []);
  assert.equal((await detail(report)).task.phase, 'waiting');
  // The observer must not reject an optional body that the gate handler ignores.
  assert.deepEqual(await call({ ...remove, body: Buffer.from('not JSON') }), { ok: true });
  assert.equal((await detail(report)).task.phase, 'idle');
});

test('the linked checkout serves file patches and scoped reviews, not a review with a missing scope', async t => {
  const call = await startHub(t);
  const { agents: [agent] } = tasks.parseCoreTaskDetailResponse(await call(tasks.buildCoreTaskDetailRequest(report, manager)));
  const { sessions } = await call('/api/v1/sessions?manager=' + manager);
  const start = sessions.find(s => s.title === '检查 PR #42 的改动'); // i18n-ignore: mock Hub session title
  assert.equal(start?.cwd, agent.cwd);
  assert.notEqual(start.session_id, agent.session_id);
  const linked = sessions.find(s => s.machine_id === agent.machine_id && s.session_id === agent.session_id);
  assert.equal(linked?.title, 'Twelve hours of rain');
  assert.equal(linked.cwd, agent.cwd);
  const git = `/api/v1/machines/${agent.machine_id}/git/`;
  const cwd = '?cwd=' + encodeURIComponent(agent.cwd);
  const status = await call(git + 'status' + cwd);
  const file = 'Sources/App/main.swift';
  assert.ok(status.files.some(row => row.path === file && row.worktree === 'M'));
  const diff = await call(git + 'diff' + cwd + '&path=' + encodeURIComponent(file) + '&staged=0');
  assert.equal(diff.path, file);
  const lines = patchLines(diff.diff, true);
  assert.equal(lines[0].kind, 'hunk');
  assert.deepEqual(lines.filter(l => l.kind === 'removed' || l.kind === 'added').map(l => [l.kind, l.text]), [
    ['removed', '-print("Weather: sunny")'],
    ['added', '+let city = CommandLine.arguments.dropFirst().first ?? "Paris"'],
    ['added', '+print("Weather for \\(city): sunny, 21°C")']
  ]);
  const review = git + 'review' + cwd;
  assert.equal((await call(review, 409)).code, 'bad_scope');
  const scoped = review + '&scope=uncommitted&path=Sources%2FApp%2FForecast.swift&path=docs%2Fhourly.md';
  const parsed = parseGitReviewResponse(await call(scoped));
  assert.deepEqual(parsed.files.map(f => f.path), ['Sources/App/Forecast.swift', 'docs/hourly.md']);
  assert.match(gitReviewFilePatch(parsed.files[0]), /-\s*var rain: Double\n\+\s*var precipitationChance: Double/);
  assert.match(gitReviewFilePatch(parsed.files[1]), /--- \/dev\/null/);
  await call('/mock/review?mode=nogit');
  assert.equal((await call(scoped, 409)).code, 'not_git');
});

test('reclaim binds confirmation to a preview of the selected checkout and refreshes inventory', async t => {
  const call = await startHub(t);
  const inventory = machine + '/storage/git', reclaim = machine + '/storage/reclaim';
  const post = (body, status) => call({ path: reclaim, method: 'POST', body }, status);
  const item = raw => parseWorkspaceInventory(raw, 'macbook').items[0];
  const initial = item(await call(inventory));
  assert.ok(initial.eligible && !initial.previewToken);
  assert.equal(initial.id, '87'.repeat(32));
  assert.equal(initial.path, '/Users/me/code/weather/.worktrees/previous-report');
  const confirm = row => ({ confirm: true, selections: [{ resource_id: row.id, preview_token: row.previewToken }] });
  assert.equal((await post({}, 400)).code, 'invalid_storage_selection');
  assert.equal((await post(confirm(initial), 400)).code, 'invalid_storage_selection');
  const first = item(await post({ dry_run: true }));
  assert.ok(first.previewToken);
  assert.deepEqual(first, { ...initial, previewToken: first.previewToken });
  const current = item(await post({ dry_run: true }));
  assert.equal((await call(probe)).preview, current.previewToken);
  assert.equal((await post(confirm({ ...current, id: 'wrong' }), 400)).code, 'invalid_storage_selection');
  assert.equal((await post(confirm({ ...current, id: 'aa'.repeat(32) }), 409)).code, 'storage_preview_changed');
  assert.deepEqual(item(await call(inventory)), initial);
  // A second preview does not invalidate the first one for an unchanged workspace.
  const receipt = await post(confirm(first));
  const log = await call(probe);
  assert.equal(log.preview, '');
  assert.deepEqual(log.requests.at(-1), { method: 'POST', path: reclaim, query: {}, manager: '', body: confirm(first) });
  assert.equal(parseWorkspaceRemoval(receipt, 'macbook', current.id, current.kind).state, 'removed');
  assert.throws(() => parseWorkspaceRemoval(receipt, 'macbook', 'wrong', current.kind), /result_unknown/);
  await post(confirm(current), 409);
  assert.deepEqual(parseWorkspaceInventory(await call(inventory), 'macbook').items, []);
  await call('/mock/reset');
  assert.deepEqual(item(await call(inventory)), initial);
  await post({ dry_run: true });
  await post(confirm(first), 409);
});

test('help advertises review without opting ordinary blocker fixtures into its routes', async t => {
  const help = execFileSync('python3', ['-IB', script, '--help'], {
    env: { PATH: process.env.PATH }, encoding: 'utf8', timeout: 20000, killSignal: 'SIGKILL'
  });
  assert.match(help, /^\s*MOCK_CORE_TASKS_REVIEW=1\s+.+$/m);
  const call = await startHub(t, false);
  const detail = await call(tasks.buildCoreTaskDetailRequest(report, manager));
  assert.equal(detail.links, undefined);
  assert.deepEqual(detail.task.agents, []);
  await call(probe, 404);
  await call(machine + '/storage/git', 404);
  // Unhandled POSTs get the Hub's generic acknowledgement, never a workspace preview.
  const fallback = await call({ method: 'POST', path: machine + '/storage/reclaim', body: { dry_run: true } });
  assert.deepEqual(fallback, { ok: true });
});

test('CoreTasksView queues detail reopen during dismissal even before onAppear completes', async () => {
  const src = read('../entry/src/main/ets/components/CoreTasksView.ets');
  const closeFn = src.match(/private closeDetailSheet\(\): void \{[\s\S]*?\n  \}/)?.[0];
  const openFn = src.match(/private async openTaskById\([\s\S]*?\n  \}/)?.[0];
  const onDisappear = src.match(/bindSheet\(\$\$this\.detailSheetOpen[\s\S]*?onDisappear: \(\) => \{([\s\S]*?)\n          \}/)?.[1];
  assert.ok(closeFn && openFn && onDisappear, 'expected detail sheet lifecycle handlers in CoreTasksView.ets');
  const make = new Function('Haptics', 'return ' + stripTypeScriptTypes(`class Host {
    directDetailOnly = false;
    showSplitDetail = false;
    detailSheetOpen = false;
    detailSheetDismissing = false;
    pendingDetailReopen = false;
    blockerSheetOpen = false;
    selectedTaskId = '';
    selectedTaskManager = '';
    loaded = [];
    activeManagerId() { return 'assistant'; }
    async loadTaskDetail(id, mgr) { this.loaded.push([id, mgr]); }
    ${closeFn}
    ${openFn}
    disappear() { ${onDisappear} }
  }`));
  const host = new (make({ selection() {} }))();
  // First task opens; dismissal starts immediately (before onAppear ever fires); second task is selected mid-dismiss.
  await host.openTaskById('todo_demo_report', 'assistant');
  assert.equal(host.detailSheetOpen, true);
  host.closeDetailSheet();
  assert.equal(host.detailSheetOpen, false);
  assert.equal(host.detailSheetDismissing, true);
  await host.openTaskById('todo_demo_prep', 'assistant');
  assert.equal(host.pendingDetailReopen, true);
  assert.equal(host.detailSheetOpen, false);
  host.disappear();
  assert.equal(host.detailSheetDismissing, false);
  assert.equal(host.pendingDetailReopen, false);
  assert.equal(host.detailSheetOpen, true);
  assert.deepEqual(host.loaded, [['todo_demo_report', 'assistant'], ['todo_demo_prep', 'assistant']]);
});

test('Harmony shell line budgets', () => {
  for (const [path, limit] of [['pages/Index.ets', 6800], ['components/Conversation.ets', 6500]]) {
    const lines = read('../entry/src/main/ets/' + path).trimEnd().split('\n').length;
    assert.ok(lines < limit, `${path}: ${lines} >= ${limit}`);
  }
});
