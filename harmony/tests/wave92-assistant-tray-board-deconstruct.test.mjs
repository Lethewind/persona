import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { harness, member } from './support/assistant-tray-board.mjs';
import { DecisionEvidenceRetryTracker } from '../entry/src/main/ets/core/DecisionEvidenceState.ts';

const read = path => readFileSync(new URL(`../entry/src/main/ets/${path}.ets`, import.meta.url), 'utf8');
const cards = read('components/AssistantCards');
const panel = read('components/AssistantTrayPanel');
const board = read('components/AssistantTaskBoard');

test('Wave 92: only the host owns native actions and sheets; typed slots delegate both ways', () => {
  for (const [name, source, limit] of [['AssistantCards', cards, 3500], ['Index', read('pages/Index'), 6800],
    ['Conversation', read('components/Conversation'), 6500]]) {
    assert.ok(source.trimEnd().split('\n').length < limit, `${name} must stay below ${limit} lines`);
  }
  for (const [name, source, render, layout] of [
    ['AssistantTaskBoard', board, 'renderTaskBoard', ['taskBoard', 'boardBucketsOrder', 'boardSectionTitle']],
    ['AssistantTrayPanel', panel, 'renderTrayPanel', ['trayList', 'taskRow', 'trayTodoExpanded', 'trayTodoVerifyBody',
      'trayTodoDecisionBody', 'trayProgressStepsBody', 'trayDecisionMenu', 'decisionVisualEvidenceSection',
      'decisionInlineImagesSection', 'enlargedImageSheetBuilder']]
  ]) {
    assert.match(source, new RegExp(`@ComponentV2\\s+export struct ${name}\\s*\\{`));
    assert.match(member(cards, render), new RegExp(`${name}\\(\\{`));
    assert.doesNotMatch(source, /\b(?:Button|MenuItem)\s*\(|\.onClick\(/);
    for (const method of layout) {
      member(source, method);
      assert.doesNotMatch(cards, new RegExp(`(?:@Builder|private) ${method}\\(`));
    }
    for (const [, slot] of source.matchAll(/@BuilderParam (\w+):/g)) {
      assert.match(source, new RegExp(`this\\.${slot}\\(`));
      assert.match(cards, new RegExp(`\\b${slot}: \\(`));
    }
  }
  assert.match(cards, /if \(this\.trayOpen\) this\.renderTrayPanel\(\)/);
  assert.match(cards, /bindSheet\(\$\$this\.boardOpen,\s*this\.renderTaskBoard\(\)/);
  assert.match(cards, /bindSheet\(\$\$this\.images\.enlargedImageOpen,\s*this\.renderTrayImage\(\)/);
});

test('Wave 92: board, tray, decision, verification and dock hooks retain their owners and multiplicity', () => {
  const hooks = source => [...source.matchAll(/\.id\('((?:tasks-board|action-tray|chat\.tasks|tray[.-])[^']*)'/g)]
    .map(match => match[1]).sort();
  assert.deepEqual(hooks(board), ['tasks-board', 'tasks-board.section.']);
  assert.deepEqual(hooks(panel), [
    'action-tray.title', 'action-tray.summary-status', 'action-tray.summary-card', 'action-tray.empty',
    'action-tray.todo-expanded.', 'action-tray.rows', 'chat.tasks.time.', 'chat.tasks.group.', 'chat.tasks.tray',
    'tray.decision.image_viewer', 'tray.decision.visual_evidence.', 'tray.decision.pending.', 'tray.decision.outcome.',
    'tray.decision.outcome.', 'tray.decision.question.', 'tray.decision.detail.', 'tray.decision.follow_up.',
    'tray.decision.blocker.', 'tray.decision.blocked_banner.', 'tray.decision.reply_input.', 'tray.decision.reply_unsure.',
    'tray.verify.recheck.', 'tray.verify.summary.', 'tray.verify.return_input.'
  ].sort());
  assert.deepEqual(hooks(read('components/AssistantApprovalCard')), ['chat.tasks.question.', 'chat.tasks.summary.new']);
  assert.deepEqual(hooks(cards), [
    'tasks-board-close', 'tasks-board.', 'action-tray.board', 'action-tray.close', 'action-tray.step.',
    'action-tray.open-task.', 'action-tray.open-task.', 'tray-accept-all', 'tray.plan.start', 'tray.plan.edit',
    'chat.tasks.', 'chat.tasks.', 'chat.tasks.summary', 'chat.tasks.edge_fade',
    'tray.decision.visual.', 'tray.decision.inline_img.', 'tray.decision.image_viewer.close', 'tray.decision.restore.',
    'tray.decision.blocked_resend.', 'tray.decision.blocked_dismiss.', 'tray.decision.blocked_terminal.',
    'tray.decision.more.', 'tray.decision.option.', 'tray.decision.other.', 'tray.decision.more.',
    'tray.decision.reply_cancel.', 'tray.decision.reply_check.', 'tray.decision.reply_send.',
    'tray.verify.return_cancel.', 'tray.verify.return_submit.', 'tray.verify.details.', 'tray.verify.return.', 'tray.verify.pass.'
  ].sort());
  assert.match(cards, /\.id\(this\.markDoneArmedId === entry\.id \? 'action-tray\.mark-done\.confirm' : 'action-tray\.mark-done'\)/);
  assert.match(panel, /\.id\('chat\.tasks\.time\.' \+ entry\.kind \+ '\.' \+ entry\.id\)/);
});

test('Wave 92: Done can scroll a full gap clear of the fade without moving Needs or Progress', () => {
  const strip = member(cards, 'taskDock');
  const tokens = read('design/Tokens');
  const vp = name => Number(tokens.match(new RegExp(`readonly ${name}: number = (\\d+);`))?.[1]);
  assert.equal(vp('fine'), 4);
  assert.equal(vp('spaceXl'), 24);
  assert.ok(vp('gap') >= 8);
  assert.match(strip, /Scroll\(\) \{[^]*?Row\(\{space:6\}\)[^]*?ForEach\(\['needs','progress','verify','parked','review','done'\]/);
  assert.match(strip, /if \(bucket==='needs' \|\| bucket==='progress' \|\|/);
  assert.match(strip, /\.constraintSize\(\{minHeight:32\}\)\.flexShrink\(0\)\.padding\(\{left:9,right:7,top:5,bottom:5\}\)/);
  assert.doesNotMatch(strip.slice(strip.indexOf('Text(this.trayLabel(bucket))'), strip.indexOf('.constraintSize({minHeight:32})')), /\.(?:width|maxLines|textOverflow|clip)\(/);
  assert.match(strip, /\.responseRegion\(\{x:0,y:-6,width:'100%',height:44\}\)\.accessibilitySelected/);
  assert.match(strip, /this\.openTray\(bucket\); \}\)\.id\('chat\.tasks\.'\+bucket\)/);
  assert.match(strip, /\.padding\(\{ left: Tokens\.fine, right: Tokens\.spaceXl \+ Tokens\.gap, top: 2, bottom: 3 \}\)\s*\}\.scrollable\(ScrollDirection\.Horizontal\)\.scrollBar\(BarState\.Off\)\.width\('100%'\)\.align\(Alignment\.Start\)/);
  assert.match(strip, /Row\(\)\s*\.width\(Tokens\.spaceXl\)[^]*?\.hitTestBehavior\(HitTestMode\.None\)\s*\.accessibilityLevel\('no'\)\s*\.id\('chat\.tasks\.edge_fade'\)/);
});

function task(bucket, id, kind = 'todo') {
  return { bucket, id, kind, title: id, note: 'Note', status: 'open', data: { id }, key: () => `${kind}:${id}` };
}

test('Wave 92: the board regroups live rows, falls back from Progress and resolves retained taps against the current owner', () => {
  const { host, renderBoard, buttons, labels, rows, keys } = harness();
  renderBoard();
  assert.deepEqual(labels, ['task', 'tray_empty_tasks', 'tray_empty_tasks_detail']);
  const working = task('working', 'w'), needs = task('needs', 'n'), done = task('done', 'd');
  host.boardRows = [done, working, needs];
  host.boardBucketFilter = 'progress';
  renderBoard();
  assert.deepEqual(rows.map(item => item.row), [working]);
  assert.ok(keys.includes('0:todo:w:w:Note:open'));
  host.boardRows = [done, needs];
  renderBoard();
  assert.deepEqual(rows.map(item => item.row), [working, needs, done]);
  assert.ok(labels.includes('needs_you · 1'));
  const tap = buttons.get('tasks-board.todo.n').onClick;
  const current = { kind: 'todo', id: 'fresh' }, opened = [];
  host.boardRows = [{ ...needs, resource: current }];
  host.onOpenTodo = row => opened.push(row);
  host.trayOwner = 'b'; tap();
  assert.deepEqual(opened, []);
  host.trayOwner = 'a'; tap();
  assert.deepEqual(opened, [current]);
  assert.equal(host.boardOpen, false);
  host.boardOpen = true; buttons.get('tasks-board-close').onClick();
  assert.equal(host.boardOpen, false);
});

test('Wave 92: retained tray getters follow state, row expansion and summary replace one another, and sizing returns to the dock', () => {
  const { host, tray, renderTray, rows, buttons, areas, cardsShown } = harness();
  const calls = [];
  tray.trayTodoExpanded = row => calls.push(row.bucket);
  tray.trayProgressStepsBody = (row, steps) => calls.push([row.id, steps.opens]);
  host.renderActivity = (current, trayMessage) => {
    assert.equal(trayMessage, true);
    calls.push(current().id);
  };
  host.renderPlan = (current, summary, pinned) => calls.push([current().id, summary, pinned]);
  host.pinnedPlanActions = (row, owner) => calls.push([row.id, owner]);
  const plan = task('needs', 'p', 'plan'), needs = task('needs', 'n');
  host.trayRows = [needs, task('verify', 'v'), task('progress', 'w'), task('needs', 'm', 'message'), plan];
  host.trayBucket = 'needs'; renderTray();
  assert.deepEqual(rows.map(item => item.row.id), ['n', 'm', 'p']);
  const retained = rows[0], button = buttons.get('chat.tasks.todo.n');
  assert.equal(button.accessibilityText, 'n、Ready、Updated');
  assert.equal(retained.expanded(), false);
  button.onClick();
  host.rowState = () => 'Changed';
  assert.equal(retained.detail(), 'Changed');
  assert.equal(retained.expanded(), true);
  areas.at(-1)({}, { height: '120' });
  assert.equal(host.trayContentHeight, 120);
  for (const row of host.trayRows) {
    host.trayBucket = row.bucket; host.expandedEntry = row.key(); renderTray();
  }
  host.pinnedTrayPlan = plan; renderTray();
  assert.deepEqual(calls, ['needs', 'verify', ['w', true], 'm', ['p', false, false], ['p', false, true], ['p', 'a']]);
  rows.length = 0;
  host.pinnedTrayPlan = undefined; host.trayBucket = 'summary'; host.summaryProgressView = () => ({ id: 'current' });
  renderTray();
  assert.equal(cardsShown[0].cardKey, 'current');
  assert.equal(cardsShown[0].active, true);
  assert.equal(rows.length, 0, 'summary must not render task rows');
  const owner = tray.trayOwner;
  assert.equal(tray.trayIsCurrent(owner), true);
  host.trayOpen = false;
  assert.equal(tray.trayIsCurrent(owner), false);
  host.trayOpen = true; host.trayOwner = 'b'; host.trayScope = () => 'b';
  assert.equal(tray.trayIsCurrent(owner), false, 'a retired panel cannot act for the new owner');
});

test('Wave 92: the host folds running children but keeps independent progress rows and live step affordances', () => {
  const { host, renderTray, rows } = harness();
  const root = task('progress', 'parent'), child = task('progress', 'child'), agent = task('progress', 'session', 'agent');
  child.data.part_of = root.id;
  host.trayBucket = 'progress';
  host.trayRows = [root, child, agent];
  renderTray();
  assert.deepEqual(rows.map(item => item.row), [root, agent]);
  assert.equal(rows[0].expandable(), true);
  host.rowStepsFor = () => ({ opens: false });
  assert.equal(rows[0].expandable(), false);
});

test('Wave 92: a retained decision remounts for a new round, changed options or review state', () => {
  const { host, renderTray, buttons, keys, rows } = harness();
  const entry = task('needs', 'decision');
  host.trayBucket = entry.bucket;
  host.expandedEntry = entry.key();
  const answers = [];
  host.feed.answerTodoDecision = (id, at, label) => answers.push([id, at, label]);
  const option = () => buttons.get('tray.decision.option.0.decision');
  function show(asked_at, label, review = undefined, reason = '') {
    const ask = { asked_at, outcome: 'decide', options: [
      { id: 'a', label, execution_permission: { mode: 'default', revision: '1', reason } }, { id: 'b', label: 'Later' }
    ] };
    host.trayRows = [{ ...entry, data: { id: entry.id, ask, decision_review: review } }];
    keys.length = 0;
    renderTray();
    return keys[0];
  }
  const first = show('round-1', 'Accept');
  const retained = rows.at(-1).row;
  assert.equal(show('round-1', 'Accept'), first);
  assert.equal(rows.at(-1).row, retained, 'an unchanged key keeps the original row');
  const second = show('round-2', 'Accept');
  assert.notEqual(second, first);
  option().onClick();
  assert.equal(show('round-2', 'Accept'), second);
  assert.equal(option().label, 'confirm: Accept');
  const edited = show('round-2', 'Revise');
  assert.notEqual(edited, second);
  assert.equal(option().label, 'Revise');
  option().onClick();
  assert.deepEqual(answers, [], 'the replacement cannot inherit the first tap');
  option().onClick();
  assert.deepEqual(answers, [['decision', 'round-2', 'Revise']]);
  assert.equal(option().enabled, true);
  assert.notEqual(show('round-2', 'Revise', undefined, 'unsupported'), edited);
  assert.equal(option().enabled, false);
  assert.equal(show('round-2', 'Revise'), edited);
  assert.notEqual(show('round-2', 'Revise', { review_at: 'round-2', dismissal_id: 'dismissed' }), edited);
});

test('Wave 92: deadline-only changes refresh the retained board time and tint', () => {
  const { host, renderBoard, rows, keys } = harness();
  const entry = task('needs', 'deadline');
  function show(deadline) {
    host.boardRows = [{ ...entry, data: { id: entry.id, ask: { asked_at: '2026-12-01T09:00:00Z', deadline } } }];
    keys.length = 0;
    renderBoard();
    return keys.find(key => key.includes(entry.key()));
  }
  const first = show('2026-12-01T10:05:00Z');
  const retained = rows.at(-1);
  assert.match(retained.text, /5 min left/);
  assert.equal(retained.tint, 'working');
  assert.equal(show('2026-12-01T10:05:00Z'), first);
  assert.equal(rows.at(-1).row, retained.row);
  assert.notEqual(show('2026-12-01T09:55:00Z'), first);
  assert.match(rows.at(-1).text, /overdue by 5 min/);
  assert.equal(rows.at(-1).tint, 'danger');
});

test('Wave 92: failed-start visibility belongs to the owner that mounted the action', () => {
  const { host, renderTray, starts, keys } = harness();
  const entry = { ...task('needs', 'failed'), status: 'failed', resource: { id: 'failed' } };
  Object.assign(host, { trayRows: [entry], trayBucket: entry.bucket, expandedEntry: entry.key() });
  renderTray();
  const { visible } = starts[0];
  assert.equal(visible(), true);
  const original = keys[0];
  host.trayOwner = 'b'; host.trayScope = () => 'b';
  keys.length = 0;
  renderTray();
  assert.notEqual(keys[0], original);
  assert.equal(visible(), false);
  assert.equal(starts.at(-1).visible(), true);
  host.active = false;
  assert.equal(starts.at(-1).visible(), false);
});

test('Wave 92: a retained strip only dispatches its rendered summary snapshot', () => {
  const { host, renderTray, strips } = harness();
  const snapshot = { id: 'summary', conversation: 'main', version: 1, view: {} };
  const spec = { id: 'sort' }, calls = [];
  let current = snapshot;
  host.trayBucket = 'summary';
  host.summaryProgressView = () => current && { ...current };
  host.runProgressStripAction = (view, action) => calls.push({ view, action });
  renderTray();
  const strip = strips[0];
  strip.onTriggerAction(spec);
  assert.equal(calls[0].view, strip.view);
  assert.equal(calls[0].action, spec);
  for (current of [null, { ...snapshot, id: 'other' }, { ...snapshot, version: 2 }, { ...snapshot, conversation: 'other' }]) {
    strip.onTriggerAction(spec);
  }
  current = snapshot;
  host.trayOpen = false;
  strip.onTriggerAction(spec);
  assert.equal(calls.length, 1);
});

test('Wave 92: a summary confirmation cannot act on a replaced view', () => {
  const calls = [], dialogs = [];
  const spec = { id: 'sort', confirm: 'Sort?' };
  const { host, renderTray, strips, keys } = harness({
    allActionSlots: () => [{ key: 'tools', action: spec, page: 'main' }],
    async performPageAction(...args) { calls.push(args); }
  });
  let current = { id: 'summary', conversation: 'main', version: 1, view: {} };
  host.trayBucket = 'summary';
  host.summaryProgressView = () => ({ ...current });
  host.getUIContext = () => ({ showAlertDialog: dialog => dialogs.push(dialog) });
  renderTray();
  const initialKey = keys.at(-1);
  const initialView = strips[0].view;
  renderTray();
  assert.equal(keys.at(-1), initialKey, 'an unchanged summary snapshot keeps the same ForEach key');
  assert.equal(strips.at(-1).view, initialView, 'an unchanged summary snapshot retains its mounted item');
  strips[0].onTriggerAction(spec);
  current = { ...current, view: {} };
  renderTray();
  const replacedKey = keys.at(-1);
  assert.notEqual(replacedKey, initialKey, 'a replaced summary view remounts with a new ForEach key');
  assert.equal(strips.at(-1).view.view, current.view, 'the remounted strip receives the new summary view');
  dialogs[0].secondaryButton.action();
  assert.deepEqual(calls, []);
  strips.at(-1).onTriggerAction(spec);
  dialogs[1].secondaryButton.action();
  assert.deepEqual(calls, [['tools', 'sort', 'main', true]]);
  current = { ...current, version: 2 };
  renderTray();
  assert.notEqual(keys.at(-1), replacedKey, 'a bumped summary version remounts with a new ForEach key');
});

function imageCacheType(image) {
  const source = panel.match(/export class TrayDecisionImages \{[^]*?^\}/m)[0].replace('export ', '').replaceAll('@Trace ', '');
  return new Function('DecisionEvidenceRetryTracker', 'Haptics', 'image', `return ${stripTypeScriptTypes(source)}`)(
    DecisionEvidenceRetryTracker, { selection() {} }, image);
}

test('Wave 92: invalid image bytes that throw at source creation stop automatic retries', async () => {
  const Images = imageCacheType({ createImageSource() { throw new Error('invalid image'); } });
  const feed = { fetchDecisionVisualImageResult: async () => ({ bytes: new ArrayBuffer(1) }) };
  const images = new Images(() => feed, () => '', () => 'scope', () => true);
  const shot = { imageUrl: 'evidence' };
  images.ensureVisualShotLoaded('t', shot);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(images.visualShotFailed('t', shot), true);
  assert.equal(images.decisionEvidenceTracker.shouldFetch('scope', 'vs:t:evidence', Number.MAX_SAFE_INTEGER), false);
});

for (const retirement of ['generation', 'token']) {
  test(`Wave 92: a decoder rejection after ${retirement} retirement cannot fail the same cache key`, async () => {
    const decodes = [];
    let releases = 0;
    const Images = imageCacheType({ createImageSource() {
      const decode = Promise.withResolvers();
      decodes.push(decode);
      return { getImageInfo: () => decode.promise, release() { releases++; } };
    }});
    const feed = { fetchDecisionVisualImageResult: async () => ({ bytes: new ArrayBuffer(1) }) };
    const images = new Images(() => feed, () => '', () => 'scope', () => true);
    const shot = { imageUrl: 'evidence' };
    const flush = () => new Promise(resolve => setImmediate(resolve));
    images.ensureVisualShotLoaded('t', shot);
    await flush();
    if (retirement === 'generation') images.releaseDecisionImages();
    else images.retireDecisionImageBaseKey('scope', 'vs:t:evidence');
    images.ensureVisualShotLoaded('t', shot);
    await flush();
    assert.equal(decodes.length, 2);
    decodes[0].reject(new Error('retired'));
    await flush();
    assert.equal(images.visualShotFailed('t', shot), false);
    decodes[1].reject(new Error('current'));
    await flush();
    assert.equal(images.visualShotFailed('t', shot), true);
    assert.equal(releases, 2);
  });
}

test('Wave 92: retiring the image viewer releases pixels and a late failure cannot poison a replacement request', async () => {
  const Images = imageCacheType();
  const pending = [];
  let scope = 'first', releases = 0;
  const feed = { fetchDecisionVisualImageResult: () => new Promise(resolve => pending.push(resolve)) };
  const images = new Images(() => feed, () => '', () => scope, () => true);
  const shot = { imageUrl: 'evidence', previewUrl: '', label: 'Image', caption: '' };
  images.ensureVisualShotLoaded('t', shot);
  images.decisionImagePixels.other = { release() { releases++; } };
  images.previewVisualShot('t', { ...shot, previewUrl: 'preview' });
  assert.equal(images.enlargedImageOpen, true);
  scope = 'second'; images.releaseDecisionImages();
  assert.equal(releases, 1);
  assert.equal(images.enlargedImageOpen, false);
  images.ensureVisualShotLoaded('t', shot);
  pending[0]({ status: 404, permanent: true });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(images.visualShotFailed('t', shot), false);
  pending[1]({ status: 404, permanent: true });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(images.visualShotFailed('t', shot), true);
});
