import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const read = path => readFileSync(new URL(`../entry/src/main/ets/${path}.ets`, import.meta.url), 'utf8');
const cards = read('components/AssistantCards');
const tray = read('components/AssistantTrayPanel');
const approval = read('components/AssistantApprovalCard');
const plan = read('components/AssistantPlanCard');

function section(source, start, end) {
  const from = source.indexOf(start);
  const to = source.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to > from, `expected ${start} before ${end}`);
  return source.slice(from, to);
}

test('Wave 91: the feed and tray delegate Plan rendering without growing the shells', () => {
  for (const [name, source, limit] of [
    ['AssistantCards', cards, 4800],
    ['Index', read('pages/Index'), 6800],
    ['Conversation', read('components/Conversation'), 6500]
  ]) {
    const lines = source.trimEnd().split('\n').length;
    assert.ok(lines < limit, `${name}: ${lines} lines, expected fewer than ${limit}`);
  }
  assert.match(plan, /@ComponentV2\s+export struct AssistantPlanCard\s*\{/);
  assert.match(cards, /@Builder renderPlan\(item: \(\) => Record<string, Object>, summary: boolean, actionsPinned: boolean\)\s*\{\s*AssistantPlanCard\(\{/);
  assert.match(cards, /'kind'\) === 'plan'\) \{\s*if \(this\.detailOnly\) this\.renderPlan\(\(\): Record<string, Object> => this\.item!, false, false\)\s*else this\.renderPlan\(\(\): Record<string, Object> => this\.item!, true, false\)/);
  assert.match(cards, /summary: summary, actionsPinned: actionsPinned/);
  assert.match(tray, /entry\.kind === 'plan'\) this\.renderPlan\(entry\.data, false, this\.pinnedTrayPlan\?\.id === entry\.id\)/);
  for (const source of [cards, approval]) assert.doesNotMatch(source, /@Builder (?:planCard|planSummary|plannedTask|editTask)\(|this\.feed\.startPlan\(/);
});

test('Wave 91: each Plan hook has one owner, including Wave 82 confirmation, undo and pinned Start', () => {
  const cardHooks = [
    'assistant.plan.perm.load', 'assistant.plan.perm.changed', 'assistant.plan.perm.error', 'assistant.plan.more',
    'assistant.plan.task.prerequisites.', 'assistant.plan.task.pipeline.', 'assistant.plan.task.settled.',
    'assistant.plan.task.failure.', 'assistant.plan.settled.summary.', 'plan.task.permission.confirm',
    'plan.task.permission.confirm.undo', 'plan.task.permission.blocked', 'plan.task.permission.blocked.detail',
    'action-tray.plan-actions', 'action-tray.plan-step.', 'action-tray.original.', 'action-tray.row-steps.'
  ];
  const hostHooks = [
    'assistant.detail.plan.', 'assistant.plan.edit', 'assistant.plan.start', 'assistant.plan.overlap.open',
    'assistant.plan.task.view_covering.', 'assistant.plan.settled.view.', 'assistant.plan.editor.start',
    'tray.plan.start', 'tray.plan.edit', 'assistant.plan.dismiss', 'action-tray.step.'
  ];
  for (const hook of [...cardHooks, ...hostHooks, 'action-tray.open-task.']) {
    const count = source => source.split(`.id('${hook}'`).length - 1;
    assert.equal(count(approval), 0, `${hook} must not be duplicated by the approval or activity cards`);
    assert.equal(count(tray), 0, `${hook} must not be duplicated by the panel`);
    assert.equal(count(plan), cardHooks.includes(hook) ? 1 : 0, `${hook} in AssistantPlanCard`);
    assert.equal(count(cards), hook === 'action-tray.open-task.' ? 2 : Number(hostHooks.includes(hook)), `${hook} in AssistantCards`);
  }
  for (const builder of ['trayOpenTaskButton', 'expandedTaskButtons']) {
    assert.match(section(cards, `@Builder ${builder}(`, '\n  }'), /\.id\('action-tray\.open-task\.' \+ entry\.id\)/);
  }
  for (const slot of ['detailButton', 'editButton', 'startButton', 'overlapAction', 'permissionModes', 'coveredTaskButton',
    'settledTaskButton', 'trayButtons', 'subtaskButton', 'openTaskButton', 'startEditedPlanButton']) {
    assert.match(plan, new RegExp(`@BuilderParam ${slot}\\??:`));
    assert.match(plan, new RegExp(`this\\.${slot}\\(`));
    const owner = ['subtaskButton', 'openTaskButton'].includes(slot) ? tray : cards;
    assert.match(owner, new RegExp(`\\b${slot}: `));
  }
  assert.match(cards, /\.onClick\(\(\) => this\.feed\.editPlan\(this\.planId\(item\)\)\)/);
  assert.match(cards, /\.onClick\(\(\) => trayPlanAction\('edit'\)\)/);
  assert.equal(cards.match(/this\.feed\.setPlanPermissionOverride\(/g)?.length, 2);
  assert.doesNotMatch(approval, /this\.feed\.setPlanPermissionOverride\(/);
  assert.doesNotMatch(plan, /this\.feed\.setPlanPermissionOverride\(|private (?:handleExpand|handleConfirm|expand|restore)\(/);
  assert.match(plan, /\.id\('action-tray\.plan-step\.' \+ entry\.id \+ '\.' \+ String\(idx\)\)/);
  for (const hook of ['.id(this.editorNodeId)', "idPrefix: 'assistant.plan.second_opinion.'",
    "idPrefix: 'assistant.plan_editor.second_opinion.'"]) {
    assert.equal(plan.split(hook).length - 1, 1, hook);
    assert.ok(!cards.includes(hook) && !approval.includes(hook), `${hook} must stay in the plan component`);
  }
});

test('Wave 91: blocked and preview labels wrap inside the width left by their controls', () => {
  const actions = section(plan, 'if (!actionsPinned) Row', "Object.keys(Wire.object(this.plan(item), 'suggestion'))");
  assert.doesNotMatch(actions, /Blank\s*\(/);
  const status = section(actions, ".id('assistant.plan.more')", 'if (this.startButton)');
  assert.match(status, /Text\(this\.planAllBlocked\(item\) \? tr\('perm_all_blocked'\)/);
  for (const key of ['perm_all_blocked', 'perm_preview_checking', 'perm_changed_notice',
    'perm_preview_failed', 'perm_unverified_confirmed_status']) {
    const label = plan.match(new RegExp(`Text\\([^\\n]*tr\\('${key}'\\)[^\\n]*(?:\\n\\s*\\.[^\\n]+)*`))?.[0];
    assert.ok(label, `missing ${key} label`);
    assert.match(label, /\.layoutWeight\(1\)/, key);
    assert.match(label, /\.wordBreak\(WordBreak\.BREAK_WORD\)/, key);
    assert.doesNotMatch(label, /\.maxLines\(|\.textOverflow\(/, key);
  }
  const pinned = section(plan, '@Builder pinnedPlanActions', 'if (this.trayButtons)');
  assert.match(pinned, /Text\(tr\('perm_all_blocked'\)\)[\s\S]*?\.width\('100%'\)/);
  assert.doesNotMatch(pinned, /Blank\s*\(|\.maxLines\(/);
  assert.match(cards, /Flex\(\{ wrap: FlexWrap\.Wrap[^\n]+\n\s*ForEach\(this\.planTaskExecChoice\(item, index\)!\.allowedModes/);
});
