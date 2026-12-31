import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { decodeDirectStartReceipt, dispatchBindingLabel, receiptDispatchLink } from '../entry/src/main/ets/core/AssistantDispatch.ts';
import { DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS, firstValidIsoTimestamp, resolveProgressAgentMeta } from '../entry/src/main/ets/core/ProgressAgentMeta.ts';
import { projectCarryoverTask } from '../entry/src/main/ets/core/PinnedProgressModel.ts';
import { harness, member } from './support/assistant-tray-board.mjs';

const read = file => readFileSync(new URL(`../entry/src/main/ets/${file}`, import.meta.url), 'utf8');
const host = read('components/AssistantCards.ets');
const cards = read('components/AssistantApprovalCard.ets');
const [dock, activity] = cards.split('export struct AssistantActivityCards');

test('Wave 93: the dock and feed delegate layout, not native actions', () => {
  assert.ok(host.trimEnd().split('\n').length < 2500);
  assert.match(cards, /@ComponentV2\s+export struct AssistantApprovalCard/);
  assert.match(cards, /@ComponentV2\s+export struct AssistantActivityCards/);
  assert.match(member(host, 'taskDock'), /AssistantApprovalCard\(\{/);
  assert.match(member(host, 'renderActivity'), /AssistantActivityCards\(\{[^]*?item: current\(\)/);
  assert.match(member(host, 'activity'), /this\.renderActivity\(\(\): Record<string, Object> => this\.item!, false\)/);
  for (const name of ['decisionNavigation', 'questionCard', 'measuredMainPlanRoom', 'resizeCard', 'receipt',
    'receiptSummary', 'answered', 'review', 'routed', 'report', 'message', 'unsupported', 'directStartCard', 'taskCarryover']) {
    assert.match(cards, new RegExp(`(?:@Builder|private|export function) ${name}\\(`));
    assert.doesNotMatch(host, new RegExp(`(?:@Builder|private) ${name}\\(`));
  }
  const slots = ['arrowButton', 'receiptButton', 'receiptActions', 'asideButton', 'messageTask', 'messageActions',
    'inboxButton', 'directButton', 'carryoverButton'];
  assert.deepEqual([...cards.matchAll(/@BuilderParam (\w+):/g)].map(m => m[1]), slots);
  for (const slot of slots) {
    const method = slot === 'arrowButton' ? 'decisionArrowButton' : slot;
    assert.match(cards, new RegExp(`this\\.${slot}\\(`));
    assert.match(host, new RegExp(`${slot}: \\([^]*?\\): void =>\\s*this\\.${method}\\(`));
    assert.match(member(host, method), /\bButton\(|\.onClick\(/);
  }
  for (const [action, count] of Object.entries({ Button: 58, onClick: 64, MenuItem: 6, bindMenu: 3, bindSheet: 7, accessibilityText: 42 })) {
    const pattern = new RegExp(`\\b${action}\\s*\\(`, 'g');
    assert.equal(host.match(pattern)?.length, count, action);
    assert.doesNotMatch(cards, pattern);
  }
});

test('Wave 93: every ID expression retains its suffix, multiplicity and owner', () => {
  // Include nested getter calls such as Wire.text(item(), 'id') in the inventory.
  const ids = source => [...source.matchAll(/\.id\(((?:[^()\n]|\((?:[^()\n]|\([^()\n]*\))*\))*)\)/g)]
    .map(m => m[1].replaceAll(' ', '')).sort();
  const expected = expressions => expressions.trim().split('\n').map(line => line.replaceAll(' ', '')).sort();
  assert.deepEqual(ids(cards), expected(`
    'chat.tasks.summary.new'
    'chat.decisions.position'
    'chat.tasks.question.' + request.id
    'assistant-feed.draft.' + this.messageId(item)
    'feed.notice'`));
  assert.deepEqual(ids(host), expected(`
    'assistant.detail.plan.' + Wire.text(item(), 'id')
    'assistant.plan.edit'
    'assistant.plan.start'
    'assistant.plan.overlap.open'
    'assistant.plan.task.view_covering.' + String(index)
    'assistant.plan.settled.view.' + this.planId(item) + '.' + String(idx)
    'tray.decision.visual.' + todoId + '.' + shot.id
    'tray.decision.inline_img.' + todoId + '.' + String(idx)
    'tray.decision.image_viewer.close'
    'action-tray.step.' + sub.id
    'action-tray.open-task.' + entry.id
    'tray.decision.restore.' + entry.id
    'tray.decision.blocked_resend.' + entry.id
    'tray.decision.blocked_dismiss.' + entry.id
    'tray.decision.blocked_terminal.' + entry.id
    'tray.decision.more.' + entry.id
    'tray.decision.option.' + String(idx) + '.' + entry.id
    'tray.decision.other.' + entry.id
    'tray.decision.more.' + entry.id
    'tray.decision.reply_cancel.' + entry.id
    'tray.decision.reply_check.' + entry.id
    'tray.decision.reply_send.' + entry.id
    'tray.verify.return_cancel.' + entry.id
    'tray.verify.return_submit.' + entry.id
    'tray.verify.details.' + entry.id
    'tray.verify.return.' + entry.id
    'tray.verify.pass.' + entry.id
    this.markDoneArmedId === entry.id ? 'action-tray.mark-done.confirm' : 'action-tray.mark-done'
    'action-tray.open-task.' + entry.id
    'tray-accept-all'
    'action-tray.board'
    'action-tray.close'
    'chat.tasks.' + entry.kind + '.' + entry.id
    'tasks-board-close'
    'tasks-board.' + row.kind + '.' + row.id
    'tray.plan.start'
    'tray.plan.edit'
    'assistant.plan.dismiss'
    next ? 'chat.decisions.next' : 'chat.decisions.previous'
    'chat.decisions.toggle'
    'chat.tasks.summary'
    'chat.tasks.' + bucket
    'chat.tasks.edge_fade'
    'assistant.detail.receipt.' + Wire.text(item, 'id')
    'assistant.detail.recovery.' + Wire.text(item, 'id')
    'assistant.message.aside_pill.' + this.messageId(item)
    'assistant-feed.more.' + this.messageId(item)
    'assistant.dispatch.task.' + Wire.text(item, 'id')
    'assistant.carryover.task.' + Wire.text(item, 'id')
    'assistant.plan.editor.start'`));
});

// Run the production methods and key functions. A retained ForEach row does not rerun its generator.
function evaluate(source, result, bindings = {}) {
  return new Function(...Object.keys(bindings), `${stripTypeScriptTypes(source)}\nreturn ${result}`)(...Object.values(bindings));
}
const Wire = evaluate(read('models/Wire.ets').match(/class Wire \{[^]*?^}/m)[0], 'Wire');
const fastTextHash = evaluate(read('core/StreamMarkdown.ts').match(/function fastTextHash\([^]*?^}/m)[0], 'fastTextHash');
const model = name => read(`models/${name}.ets`).replace(/^import .*$/gm, '').replace(/export |@ObservedV2|@Trace /g, '');
const { DecisionPager, orderedDecisions } = evaluate(model('QuestionWorkspace') + model('DecisionPager'), '({ DecisionPager, orderedDecisions })');
const projectAssistantReceipt = evaluate(model('AssistantReceipt'), 'projectAssistantReceipt', { Wire });
function retainedRows() {
  let keys = new Set();
  return (rows, generate, key) => {
    const next = new Set();
    for (const row of rows) {
      const id = key(row);
      if (!keys.has(id)) generate(row);
      next.add(id);
    }
    keys = next;
  };
}

const methods = (source, names) => names.map(name => member(source, name)).join('\n');
test('Wave 93: page selection, supervised replacements, admission, folding and drafts follow the keyed request', () => {
  const getters = ['decisionPages', 'decisionIds', 'shownDecisions'].map(name =>
    host.match(new RegExp(`@Computed (get ${name}\\(.*?\\{(?:.*}|[^]*?^  }))`, 'm'))[1]);
  const Host = evaluate(`class Host { ${getters.join('\n')}
    ${methods(host, ['supervised', 'decisionVisible', 'moveDecision', 'canMoveDecision', 'toggleDecisions'])}
  }`, 'Host', { orderedDecisions });
  const approval = { id: 'a', kind: 'approval', raw: 'approve', status: 'open', revision: 1 };
  const question = { id: 'q', kind: 'question', raw: 'choose', status: 'pending', revision: 1, machine: 'm', session: 's' };
  const pager = new DecisionPager();
  pager.bind('first');
  const panel = Object.assign(new Host(), { model: { pendingDecisions: [approval], connected: true }, dockOnly: true,
    active: true, subscribedOwner: 'first', trayScope: () => 'first', decisionPager: pager,
    taskQuestions: [{ title: 'Task', card: { request: question } }] });
  const mounts = [], opened = [];
  let form;
  const build = member(dock, 'build').replace(/Column\(.*\) \{/, '{').replace(/}\.width\(.*$/m, '}');
  const formBody = member(dock, 'questionCard').match(/InteractionDecisionForm\(\{[^]*?\n      }\)/)[0];
  const Dock = evaluate(`class Dock { ${build}
    questionCard(request, scope) { mounts.push(() => ${formBody}); }
  }`, 'Dock', { ForEach: retainedRows(), fastTextHash, mounts, InteractionDecisionForm: props => { form = props; } });
  const view = Object.assign(new Dock(), { decisionPager: pager, decisionNavigation() {}, environment: {},
    decisionVisible: panel.decisionVisible.bind(panel), openQuestionSource: row => opened.push(row.title) });
  function render() {
    const shownDecisions = panel.shownDecisions;
    Object.assign(view, { shownDecisions, decisionIds: panel.decisionIds, scope: panel.trayScope(),
      supervised: shownDecisions.length ? panel.supervised(shownDecisions[0]) : undefined });
    view.build();
    if (shownDecisions.length) mounts.at(-1)();
  }
  render();
  assert.equal(form.request, approval);
  assert.equal(form.draft, undefined);
  assert.equal(panel.canMoveDecision(false), false);
  panel.moveDecision(1); render();
  assert.equal(panel.canMoveDecision(true), false);
  assert.equal(form.request, question);
  const retained = form;
  form.draft.save({ answer: 'green' }, {}, 'first');
  panel.taskQuestions = [{ title: 'Renamed', card: { request: { ...question } } }];
  render();
  assert.equal(mounts.length, 2);
  assert.equal(form.dockSource, 'Renamed');
  assert.equal(form.taskCard, panel.taskQuestions[0].card);
  retained.onViewTask();
  panel.moveDecision(-1); render();
  assert.equal(retained.admission(), false);
  retained.onViewTask();
  retained.onDockFold();
  assert.equal(panel.shownDecisions[0], approval);
  assert.deepEqual(opened, ['Renamed']);
  panel.moveDecision(1); render();
  assert.deepEqual(form.draft.text, { answer: 'green' });
  panel.taskQuestions[0].card.request = { ...question, revision: 2 };
  render();
  assert.equal(mounts.length, 5);
  panel.taskQuestions[0].card.request = { ...question, revision: 2, raw: 'change' };
  render();
  assert.equal(mounts.length, 6);
  assert.equal(retained.admission(), false);
  assert.deepEqual(form.draft.text, {});
  form.onLater(); render();
  assert.deepEqual(panel.shownDecisions, []);
  panel.model.pendingDecisions.push({ ...approval, id: 'new' });
  assert.equal(pager.arrived(panel.decisionIds), 1);
  panel.toggleDecisions(); render();
  assert.equal(form.admission(), true);
  panel.trayScope = () => 'second';
  assert.equal(form.admission(), false);
});

const directStartPresentation = evaluate(cards.match(/function directStartPresentation\([^]*?^}/m)[0],
  'directStartPresentation', { Wire, decodeDirectStartReceipt, dispatchBindingLabel, receiptDispatchLink,
    firstValidIsoTimestamp, resolveProgressAgentMeta,
    lookupProgressMachine: () => undefined,
    progressActivityTimeStrings: () => DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS,
    nativeEnvironment: { isCompactSlab: false },
    dispatchTodo: () => ({}), dispatchSession: () => undefined, tr: key => key });

function activityHarness() {
  const Activity = evaluate(`class Activity {
    ${methods(activity, ['build', 'activityKey', 'activity', 'receipt', 'receiptSummary', 'receiptProjection', 'updateReceiptView',
      'carryoverTodos', 'carryoverSupersededInfo', 'carryoverStatusLabel', 'carryoverStatusColor'])}
    ${['body', 'answerRows', 'reviewChecks'].map(name => member(activity, '@Computed get ' + name).replace('@Computed ', '')).join('\n')}
    messageActionRevision = 0;
    ${member(activity, "@Monitor\\('item'\\) itemChanged").replace("@Monitor('item') ", '')}
    ${activity.match(/private receiptTodo\(.*}/)[0]}
    ${member(host, 'openDirectStart')}
  }`, 'Activity', { Wire, fastTextHash, directStartPresentation, projectAssistantReceipt, projectCarryoverTask, ForEach: retainedRows(), tr: key => key,
    Colors: { danger: 'danger', secondary: 'secondary' } });
  return new Activity();
}

test('Wave 93: resizing respects the visible request, keyboard and the shared height preference', () => {
  const Dock = evaluate(`class Dock { ${methods(dock, ['resizeCard', 'tallestDock'])}
    ${member(host, 'adjustDockHeight')}
  }`, 'Dock', { Tokens: { gap: 8 } });
  const request = { id: 'current' }, saved = [];
  const view = Object.assign(new Dock(), { shownDecisions: [request], environment: { keyboardHeightPx: 0 },
    dockRoom: 800, composerHeight: 50, actionBarHeight: 28, measuredDockHeight: 320,
    model: { questionCardHeightShare: -1, async setQuestionCardHeight(value) { saved.push(value); } } });
  view.adjustHeight = view.adjustDockHeight.bind(view);
  view.resizeCard({ id: 'past' }, 'toggle', 0);
  view.environment.keyboardHeightPx = 240;
  view.resizeCard(request, 'toggle', 0);
  assert.deepEqual(saved, []);
  view.environment.keyboardHeightPx = 0;
  view.resizeCard(request, 'begin', 0);
  view.resizeCard(request, 'end', -900);
  assert.equal(view.dragHeight, -1);
  view.resizeCard(request, 'up', 0);
  view.model.questionCardHeightShare = 0.1;
  view.resizeCard(request, 'down', 0);
  assert.deepEqual(saved, [1, (320 - 150) / (view.tallestDock() - 150) + 0.25, 0]);
});

test('Wave 93: new wire snapshots refresh nested answers, checks and messages without remounting for edits', () => {
  const view = activityHarness(), rendered = [];
  for (const name of ['answered', 'review', 'routed', 'report', 'message', 'unsupported']) {
    view[name] = () => rendered.push(name);
  }
  const render = (kind, body) => { view.item = { id: 'same', kind, body }; view.itemChanged(); view.build(); };
  render('answered', { items: [{ answer: 'one' }] });
  const answer = () => view.answerRows[0].answer;
  assert.equal(answer(), 'one');
  render('answered', { items: [{ answer: 'two' }] });
  assert.equal(answer(), 'two');
  assert.match(member(activity, 'answered'), /Wire\.text\(this\.answerRows\[index\] \|\| \{\}, 'answer'\)/);
  render('review', { checks: [{ met: false }] });
  const check = () => view.reviewChecks[0].met;
  assert.equal(check(), false);
  render('review', { note: 'updated', checks: [{ met: true }] });
  assert.equal(check(), true);
  assert.match(member(activity, 'review'), /Wire\.bool\(this\.reviewChecks\[index\] \|\| \{\}, 'met'\)/);
  render('routed', {}); render('report', {});
  render('message', { text: 'first' });
  const initial = view.messageActionRevision;
  view.feed = { draft: 'editing', sender: 'new' };
  view.build();
  assert.equal(view.messageActionRevision, initial);
  render('message', { text: 'second' });
  assert.equal(view.messageActionRevision, initial + 1);
  const slots = [...member(activity, 'message').matchAll(
    /ForEach\(\[this\.messageActionRevision\], [^\n]+\{\s*this\.(\w+)\(this\.item\)/g)];
  assert.deepEqual(slots.map(match => match[1]), ['asideButton', 'messageTask', 'messageActions']);
  render('write_back', {}); render('other', {});
  assert.deepEqual(rendered, ['answered', 'review', 'routed', 'report', 'message', 'message', 'unsupported']);
  assert.match(member(activity, 'message'), /messageDraft\(this\.item\)[^]*?messageSenderState\(this\.item\)/);
  assert.match(member(activity, 'message'), /setMessageDraft\(this\.messageId\(item\), value\)[^]*?selectMessageSender\(this\.messageId\(item\), key\)/);
});

test('Wave 93: receipt rows refresh for recovery, busy and session changes, not identical projections', () => {
  const view = activityHarness(), projections = [];
  const task = { id: 'task', title: 'First', agents: [{ machine_id: 'm', session_id: 's' }] };
  view.item = { id: 'receipt', ref: 'task', kind: 'receipt', body: { state: 'failed' } };
  view.feed = { todo: () => task, todosReady: true, receiptLeadAgent: () => ({}), busyKeys: [],
    canRetryReceipt: () => true, canContinueReceipt: () => false };
  view.model = { sessions: [], machineName: () => 'Machine', canApprove: () => false };
  view.detailOnly = true;
  view.receiptContent = (item, projection, id, todo) => {
    assert.equal(item, view.item); assert.equal(id, task.id); assert.equal(todo, task);
    projections.push([projection.title, projection.recovery]);
  };
  const render = () => { view.updateReceiptView(); view.build(); };
  render(); render();
  view.model.canApprove = () => true; render();
  task.title = 'Second'; render();
  view.feed.busyKeys = ['todo:task']; render();
  view.model.sessions = [{ machine: 'm', session: 's', key: () => 's', title: 'Session', path: '/a', detail: 'Idle', data: () => ({ plan: { done: 1, total: 3 } }) }]; render();
  view.model.sessions = [{ machine: 'm', session: 's', key: () => 's', title: 'Session', path: '/b', detail: 'Running', data: () => ({ plan: { done: 2, total: 3 } }) }]; render();
  assert.deepEqual(projections, [['First', ''], ['First', 'retry'], ['Second', 'retry'], ['Second', 'retry'], ['Second', 'retry'], ['Second', 'retry']]);
  view.detailOnly = false;
  view.receiptButton = (item, projection) => projections.push([item.id, projection.title]);
  task.title = 'Summary'; render();
  assert.deepEqual(projections.at(-1), ['receipt', 'Summary']);
});

test('Wave 93: retained task buttons resolve current titles, status, supersession and direct destinations', () => {
  const view = activityHarness();
  view.item = { kind: 'task', id: 'carry', ref: 'task' };
  view.feed = { directoryTodos: [], todos: [{ id: 'task', title: 'Before' }] };
  view.supersededInfoForTodo = () => undefined;
  let current, superseded, label, color, receipt, opened;
  view.carryoverButton = (_, ...getters) => { [current, superseded, label, color] = getters; };
  view.build();
  assert.equal(current().title, 'Before');
  view.feed.directoryTodos = [{ id: 'task', title: 'After', state: 'failed' }];
  assert.equal(current().title, 'After');
  assert.equal(label(), 'carryover_handover_status_failed');
  assert.equal(color(), 'danger');
  view.supersededInfoForTodo = () => ({ text: 'Covered', todoId: 'cover' });
  assert.equal(superseded().todoId, 'cover');
  assert.equal(label(), 'Covered');
  view.active = true;
  view.item = { kind: 'task', id: 'direct', ref: 'task', body: { agent: 'editor' } };
  view.model = {};
  view.feed.taskCards = [];
  view.directStartReceipt = { destination: { kind: 'todo' } };
  view.directButton = (_, get) => { receipt = get; };
  view.onOpenTodo = row => { opened = row; };
  view.build();
  view.directStartReceipt = { destination: { kind: 'session', id: 'now' } };
  assert.equal(receipt().destination.id, 'now');
  view.feed.openTodo = () => undefined;
  view.openDirectStart();
  assert.equal(opened, undefined, 'a retired owner must not navigate to the cached destination');
  view.feed.openTodo = id => ({ kind: 'todo', id });
  view.openDirectStart();
  assert.deepEqual(opened, { kind: 'todo', id: 'task' });
});

test('Wave 93: the expanded tray slot reads a replacement message even with a retained row key', () => {
  const { host, renderTray } = harness();
  const row = { id: 'm', kind: 'message', title: 'Message', status: 'open', bucket: 'needs', note: '',
    key: () => 'message:m', data: { id: 'm', body: { text: 'before' } } };
  let current;
  host.renderActivity = (get, trayMessage) => { assert.equal(trayMessage, true); current = get; };
  host.trayRows = [row]; host.trayBucket = row.bucket; host.expandedEntry = row.key();
  renderTray();
  assert.equal(current(), row.data);
  host.trayRows = [{ ...row, data: { id: 'm', body: { text: 'after' } } }];
  assert.equal(current().body.text, 'after');
  assert.match(cards, /request\.machine \+ ':' \+ request\.session \+ ':' \+ request\.id/);
  assert.match(cards, /onLater:\s*\(\):\s*void\s*=>\s*\{\s*if \(this\.decisionVisible\(request, scope\)\) this\.decisionPager\.fold\(this\.decisionIds\);\s*\}/);
});
