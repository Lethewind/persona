import test from 'node:test';
import assert from 'node:assert/strict';
import {
  parseFoldCategories,
  parseFoldCategoryCount,
  foldScope,
  foldRounds,
  isServerBackgroundFold,
  isWorkFold,
  serverFoldRoundCount,
  normalizeCategoryKind,
  buildUnifiedBackgroundGroup,
  projectUnifiedBackgroundGroups,
  roundSignal,
  buildResultMap,
  isTerminalFailVisibleNotice,
  backgroundFoldRangeQuery,
  insideFoldRange,
  reduceBackgroundFoldPage,
  mergeFoldItems,
  BackgroundFoldSessionCache,
  BackgroundExpansionGeneration,
  selectStandaloneServerFolds,
  mergeContiguousTailWindow,
  summarizeUnifiedBackground,
  unifiedCategoryLabelKey,
  summarizeServerBackgroundFold,
  taskPlanReceiptId,
  taskReviewEscalatedToOwner,
  isInternalAskEscalateResult,
  resolveToolCall,
  carriesOwnerQuote,
  backgroundNewsNotice,
  hasOwnerRequestContext,
  isAutomatedDeliveryClientId,
  isTerminalAssistantText,
  isRealUserBoundary,
} from '../entry/src/main/ets/core/UnifiedBackgroundFold.ts';
import {
  nextAutoEarlierFill,
  MAX_AUTO_EARLIER_FILLS,
  AutoEarlierFillBudget,
} from '../entry/src/main/ets/core/ConversationReading.ts';

const at = (seq) => new Date(Date.UTC(2026, 11, 19, 12, 0, seq % 60)).toISOString();
const item = (seq, kind, role = 'assistant', fields = {}) => ({ id: 'i' + seq, seq, ts: at(seq), kind, role, ...fields });
const userText = (seq, fields = {}) => item(seq, 'text', 'user', fields);
const call = (seq, name, id, fields = {}) => item(seq, 'tool_use', 'assistant', { tool_name: name, tool_use_id: id, ...fields });
const result = (seq, id, text, fields = {}) => item(seq, 'tool_result', 'user', { tool_use_id: id, text: typeof text === 'string' ? text : JSON.stringify(text), ...fields });
const serverFold = (seq, fold) => item(seq, 'fold', 'assistant', { fold: { through_seq: seq + 9, through_id: 't' + seq, ...fold } });

// ---------------------------------------------------------------- wire decoding

test('fold scope defaults to work and tolerates missing/unknown fields from old hubs', () => {
  assert.equal(foldScope(undefined), 'work');
  assert.equal(foldScope({ through_seq: 9, through_id: 'x' }), 'work');
  assert.equal(foldScope({ through_seq: 9, through_id: 'x', scope: 'background' }), 'background');
  assert.equal(foldScope({ through_seq: 9, through_id: 'x', scope: 'custom_scope' }), 'custom_scope');
  assert.equal(foldRounds({ through_seq: 1, through_id: 'x', rounds: 4 }), 4);
  assert.equal(foldRounds({ through_seq: 1, through_id: 'x', rounds: 0 }), undefined);
  assert.equal(foldRounds({ through_seq: 1, through_id: 'x', rounds: '3' }), undefined);
});

test('category decoding keeps valid entries in order and drops malformed ones', () => {
  assert.deepEqual(parseFoldCategoryCount({ kind: 'patrol', count: 2 }), { kind: 'patrol', count: 2 });
  assert.equal(parseFoldCategoryCount({ kind: '', count: 2 }), null);
  assert.equal(parseFoldCategoryCount({ kind: 'patrol', count: 0 }), null);
  assert.equal(parseFoldCategoryCount({ kind: 'patrol', count: -1 }), null);
  assert.equal(parseFoldCategoryCount('nope'), null);
  assert.deepEqual(
    parseFoldCategories([
      { kind: 'supervision', count: 2 },
      { kind: 'bad', count: 0 },
      { count: 3 },
      { kind: 'patrol', count: 1 },
      'x',
    ]),
    [{ kind: 'supervision', count: 2 }, { kind: 'patrol', count: 1 }],
  );
  assert.deepEqual(parseFoldCategories(undefined), []);
});

test('unknown category kinds normalize to notice while known kinds survive', () => {
  assert.equal(normalizeCategoryKind('patrol'), 'patrol');
  assert.equal(normalizeCategoryKind('future_kind_xyz'), 'notice');
  assert.equal(normalizeCategoryKind(undefined), 'notice');
});

test('server background folds are distinguished from legacy work folds', () => {
  const bg = serverFold(10, { scope: 'background' });
  const work = serverFold(10, {});
  assert.equal(isServerBackgroundFold(bg), true);
  assert.equal(isServerBackgroundFold(work), false);
  assert.equal(isWorkFold(work), true);
  assert.equal(isServerBackgroundFold(userText(1)), false);
});

test('server fold round count prefers rounds then category sum then one', () => {
  assert.equal(serverFoldRoundCount({ scope: 'background', rounds: 5 }), 5);
  assert.equal(serverFoldRoundCount({ scope: 'background', categories: [{ kind: 'a', count: 2 }, { kind: 'b', count: 3 }] }), 5);
  assert.equal(serverFoldRoundCount({ scope: 'background' }), 1);
  assert.equal(serverFoldRoundCount(undefined), 1);
});

// ------------------------------------------------------- unified heterogeneous folding

test('heterogeneous background activity coalesces into one group with total and breakdown', () => {
  const run = [
    userText(1, { source: { kind: 'supervision' } }),
    call(2, 'mcp__persona__supervision_finish', 'f1', { tool_input: { visibility: 'silent' } }),
    result(3, 'f1', { visibility: 'silent' }),
    userText(4, { source: { kind: 'patrol' } }),
    call(5, 'mcp__persona__todo_get', 't1'),
    result(6, 't1', '{}'),
    serverFold(7, { scope: 'background', rounds: 2, categories: [{ kind: 'conversation', count: 2 }] }),
  ];
  const group = buildUnifiedBackgroundGroup(run);
  assert.equal(group.collapsed, true);
  // supervision(1) + patrol(1) + server conversation(2) = 4
  assert.equal(group.count, 4);
  const map = Object.fromEntries(group.categories.map(c => [c.kind, c.count]));
  assert.equal(map.supervision, 1);
  assert.equal(map.patrol, 1);
  assert.equal(map.conversation, 2);
  assert.deepEqual(group.serverFoldIds, ['i7']);
});

test('multiple server background folds aggregate their category counts', () => {
  const run = [
    serverFold(2, { scope: 'background', categories: [{ kind: 'patrol', count: 2 }] }),
    serverFold(5, { scope: 'background', categories: [{ kind: 'patrol', count: 1 }, { kind: 'notice', count: 3 }] }),
  ];
  const group = buildUnifiedBackgroundGroup(run);
  assert.equal(group.collapsed, true);
  assert.equal(group.count, 6);
  const map = Object.fromEntries(group.categories.map(c => [c.kind, c.count]));
  assert.equal(map.patrol, 3);
  assert.equal(map.notice, 3);
});

test('projectUnifiedBackgroundGroups drops the foreground reply run and keeps the provenanced tail run', () => {
  const items = [
    userText(1, { client_msg_id: 'u1', text: 'first ask' }),
    call(2, 'mcp__persona__todo_get', 't1'),
    result(3, 't1', '{}'),
    userText(4, { client_msg_id: 'u2', text: 'second ask' }),
    userText(5, { source: { kind: 'patrol' } }),
    call(6, 'mcp__persona__todo_get', 't2'),
    result(7, 't2', '{}'),
  ];
  const groups = projectUnifiedBackgroundGroups(items);
  // The run between u1 and u2 is the owner's foreground assistant reply (ordinary tool call, no
  // automated-background provenance): it must not become a background group. Only the patrol tail
  // run after u2 is projected.
  assert.equal(groups.length, 1);
  assert.equal(groups[0].startSeq, 5);
  assert.equal(groups[0].count, 1);
  assert.deepEqual(groups[0].categories.map(c => c.kind), ['patrol']);
  assert.ok(groups.every(g => g.collapsed));
});

test('foreground user turns with ordinary tools or a completed task_plan are never counted as background', () => {
  // A real owner message followed by its visible assistant reply: ordinary tool call.
  const ordinaryTools = [
    userText(1, { client_msg_id: 'u1', text: 'summarize this' }),
    call(2, 'mcp__persona__todo_get', 't1'),
    result(3, 't1', '{"ok":true}'),
    item(4, 'text', 'assistant', { text: 'Here is the summary.' }),
  ];
  const ordinaryGroups = projectUnifiedBackgroundGroups(ordinaryTools);
  assert.deepEqual(ordinaryGroups, [], 'ordinary foreground tool work produces no background group');
  assert.equal(summarizeUnifiedBackground(ordinaryGroups).total, 0);
  assert.deepEqual(summarizeUnifiedBackground(ordinaryGroups).categories, []);

  // A completed task_plan in the same foreground reply must not become settled_approval.
  const completedPlan = [
    userText(10, { client_msg_id: 'u2', text: 'plan this' }),
    call(11, 'task_plan', 'plan1', { tool_input: { tasks: [] } }),
    result(12, 'plan1', { plan_id: 'plan-done' }),
    item(13, 'text', 'assistant', { text: 'Plan ready.' }),
  ];
  const planGroups = projectUnifiedBackgroundGroups(completedPlan);
  assert.deepEqual(planGroups, [], 'a foreground completed task_plan is not a background approval');
  assert.equal(summarizeUnifiedBackground(planGroups).total, 0);
  assert.ok(!summarizeUnifiedBackground(planGroups).categories.some(c => c.kind === 'settled_approval'));

  // A settled ask_user receipt in a foreground turn is likewise not background activity.
  const foregroundAsk = [
    userText(20, { client_msg_id: 'u3', text: 'do it' }),
    call(21, 'mcp__persona__ask_user', 'ask1', { tool_input: { question: 'OK?' } }),
    result(22, 'ask1', { interaction_id: 'ix-1' }),
  ];
  const askGroups = projectUnifiedBackgroundGroups(foregroundAsk);
  assert.deepEqual(askGroups, []);
});

test('provenanced background sub-rounds still classify even when the same run has a foreground reply', () => {
  // The run after a real boundary mixes the foreground reply with a later injected patrol round.
  const mixed = [
    userText(1, { client_msg_id: 'u1', text: 'go' }),
    call(2, 'mcp__persona__todo_get', 't0'),
    result(3, 't0', '{}'),
    userText(4, { source: { kind: 'patrol' } }),
    call(5, 'mcp__persona__todo_get', 't1'),
    result(6, 't1', '{}'),
  ];
  const groups = projectUnifiedBackgroundGroups(mixed);
  assert.equal(groups.length, 1);
  assert.equal(groups[0].count, 1);
  assert.deepEqual(groups[0].categories.map(c => c.kind), ['patrol']);
});

// ------------------------------------------------------- settled approval auto-collapse

test('settled ask_user collapses as settled_approval; pending/active stays fail-visible', () => {
  const ask = call(2, 'mcp__persona__ask_user', 'ask1', { tool_input: { question: 'Approve?' } });
  const receipt = result(3, 'ask1', { interaction_id: 'ix-1' });

  // No receipt yet: still waiting -> owner visible.
  const pending = buildUnifiedBackgroundGroup([userText(1, { source: { kind: 'conversation' } }), ask]);
  assert.equal(pending.collapsed, false);
  assert.equal(pending.reason, 'owner');

  // Receipt present but interaction still active -> stays open.
  const activeIx = buildUnifiedBackgroundGroup(
    [userText(1, { source: { kind: 'conversation' } }), ask, receipt],
    { active: { activeInteractionIds: new Set(['ix-1']) } },
  );
  assert.equal(activeIx.collapsed, false);

  const activeTool = buildUnifiedBackgroundGroup(
    [userText(1, { source: { kind: 'conversation' } }), ask, receipt],
    { active: { activeToolUseIds: new Set(['ask1']) } },
  );
  assert.equal(activeTool.collapsed, false);

  // Settled (receipt + not in active sets) -> auto-collapses as settled_approval.
  const settled = buildUnifiedBackgroundGroup([userText(1, { source: { kind: 'conversation' } }), ask, receipt]);
  assert.equal(settled.collapsed, true);
  assert.deepEqual(settled.categories, [{ kind: 'settled_approval', count: 1 }]);
});

test('settled task_plan collapses; open plan stays visible', () => {
  const plan = call(2, 'task_plan', 'plan1', { tool_input: { tasks: [] } });
  const receipt = result(3, 'plan1', { plan_id: 'plan-open' });
  const open = buildUnifiedBackgroundGroup([plan, receipt], { active: { activePlanIds: new Set(['plan-open']) } });
  assert.equal(open.collapsed, false);
  const done = buildUnifiedBackgroundGroup([plan, receipt]);
  assert.equal(done.collapsed, true);
  assert.equal(done.categories[0].kind, 'settled_approval');
});

// ------------------------------------------------------- fail-visible boundaries

test('urgent_call, needs_user review, refusal, interrupt and terminal error stay expanded', () => {
  const ownerish = [
    ['urgent call', [userText(1, { source: { kind: 'conversation' } }), call(2, 'urgent_call', 'u1')]],
    ['needs_user review', [userText(1), call(2, 'task_review', 'r1', { tool_input: { verdict: 'needs_user' } }), result(3, 'r1', { background: true })]],
    ['refusal', [item(2, 'notice', 'assistant', { model_refusal: { subtype: 'refusal' }, text: 'I cannot.' })]],
    ['interrupt', [item(2, 'notice', 'assistant', { text: '已中断' })]],
    ['terminal api error', [item(2, 'notice', 'assistant', { text: JSON.stringify({ code: 'app_too_old', error: 'Update.' }) })]],
  ];
  for (const [label, rows] of ownerish) {
    const group = buildUnifiedBackgroundGroup(rows);
    assert.equal(group.collapsed, false, label + ' must stay visible');
    assert.equal(group.reason, 'owner', label);
  }
});

test('owner_quote / owner_subscribed source keeps the round visible', () => {
  const quoted = userText(1, { source: { kind: 'patrol', owner_quoted: true } });
  const group = buildUnifiedBackgroundGroup([quoted, call(2, 'todo_get', 't')]);
  assert.equal(group.collapsed, false);
});

test('the running live tail round always stays expanded', () => {
  const run = [userText(5, { source: { kind: 'patrol' } }), call(6, 'todo_get', 't'), result(7, 't', '{}')];
  const group = buildUnifiedBackgroundGroup(run, { running: true });
  assert.equal(group.collapsed, false);
  assert.equal(group.reason, 'live');
});

test('retrying (non-terminal) notice is not treated as a terminal error', () => {
  assert.equal(isTerminalFailVisibleNotice(item(1, 'notice', 'assistant', { text: 'Request failed（正在重试）' })), false);
  assert.equal(isTerminalFailVisibleNotice(item(1, 'notice', 'assistant', { text: '已中断' })), true);
});

test('roundSignal pairs tool calls with results by id', () => {
  const ask = call(2, 'ask_user', 'a');
  const receipt = result(3, 'a', '{}');
  const items = [ask, receipt];
  assert.equal(roundSignal(items, buildResultMap(items)), 'settled');
  assert.equal(roundSignal([ask], new Map()), 'owner');
});

// ------------------------------------------------------- on-demand lazy expansion

test('background fold range query uses fold seq to through_seq with fold_work=1', () => {
  const fold = serverFold(12, { scope: 'background', through_seq: 40 });
  assert.equal(backgroundFoldRangeQuery(fold), 'from_seq=12&through_seq=40&fold_work=1&lazy_images=1');
  assert.equal(backgroundFoldRangeQuery(fold, 25), 'from_seq=25&through_seq=40&fold_work=1&lazy_images=1');
});

test('reduce page keeps in-range items, drops nested background placeholders and paginates more', () => {
  const fold = serverFold(10, { scope: 'background', through_seq: 20 });
  const page = [
    item(11, 'text', 'assistant', { text: 'a' }),
    serverFold(12, { scope: 'background', through_seq: 15 }), // nested background placeholder dropped
    item(21, 'text', 'assistant', { text: 'out of range' }),
    item(13, 'tool_result', 'user', { tool_use_id: 'x' }),
  ];
  const reduced = reduceBackgroundFoldPage(fold, page, true);
  assert.deepEqual(reduced.items.map(i => i.seq), [11, 13]);
  assert.equal(reduced.more, true);
  assert.equal(reduced.nextFrom, 14);
  assert.equal(insideFoldRange(item(15, 'text'), fold), true);
  assert.equal(insideFoldRange(item(21, 'text'), fold), false);
});

test('last range page reports more=false and no nextFrom', () => {
  const fold = serverFold(10, { through_seq: 12 });
  const reduced = reduceBackgroundFoldPage(fold, [item(11, 'text'), item(12, 'text')], false);
  assert.equal(reduced.more, false);
  assert.equal(reduced.nextFrom, undefined);
});

test('session cache merges pages by fold id and stays in memory only', () => {
  const cache = new BackgroundFoldSessionCache();
  const fold = serverFold(10, { through_seq: 20 });
  cache.mergePage('f', fold, [item(11, 'text', 'assistant', { text: 'one' })], true);
  cache.mergePage('f', fold, [item(12, 'text', 'assistant', { text: 'two' })], false);
  const value = cache.get('f');
  assert.ok(value);
  assert.deepEqual(value.items.map(i => i.seq), [11, 12]);
  assert.equal(value.more, false);
  assert.equal(cache.size, 1);
  cache.clear();
  assert.equal(cache.size, 0);
});

test('mergeFoldItems dedupes by id and keeps chronological order', () => {
  const merged = mergeFoldItems(
    [item(3, 'text', 'assistant', { id: 'a3' }), item(1, 'text', 'assistant', { id: 'a1' })],
    [item(2, 'text', 'assistant', { id: 'a2' }), item(1, 'text', 'assistant', { id: 'a1' })],
  );
  assert.deepEqual(merged.map(i => i.id), ['a1', 'a2', 'a3']);
});

// ------------------------------------------------------- contiguous tail window cache

test('older pages forward-merge into a bounded contiguous tail window trimming oldest only', () => {
  const current = [2, 3, 4].map(seq => item(seq, 'text'));
  const older = [0, 1].map(seq => item(seq, 'text'));
  const merged = mergeContiguousTailWindow(current, older, true, 4);
  assert.deepEqual(merged.items.map(i => i.seq), [1, 2, 3, 4]);
  assert.equal(merged.hasMore, true); // server said more
});

test('trimmed window forces hasMore true even when the server page says no more', () => {
  const current = Array.from({ length: 6 }, (_, i) => item(i + 6, 'text'));
  const older = Array.from({ length: 6 }, (_, i) => item(i, 'text'));
  const merged = mergeContiguousTailWindow(current, older, false, 5);
  assert.equal(merged.items.length, 5);
  assert.deepEqual(merged.items.map(i => i.seq), [7, 8, 9, 10, 11]);
  assert.equal(merged.hasMore, true); // oldest dropped -> more remains
});

test('duplicate seq/id across pages does not duplicate rows', () => {
  const current = [item(2, 'text', 'assistant', { id: 'x2' })];
  const older = [item(1, 'text', 'assistant', { id: 'x1' }), item(2, 'text', 'assistant', { id: 'x2' })];
  const merged = mergeContiguousTailWindow(current, older, false, 100);
  assert.equal(merged.items.length, 2);
  assert.equal(merged.hasMore, false);
});

test('auto earlier fill is bounded to MAX_AUTO_EARLIER_FILLS', () => {
  assert.equal(MAX_AUTO_EARLIER_FILLS, 4);
  let used = 0;
  const sequence = [];
  for (;;) {
    const next = nextAutoEarlierFill(used);
    if (next === null) break;
    used = next;
    sequence.push(used);
  }
  assert.deepEqual(sequence, [1, 2, 3, 4]);
  assert.equal(nextAutoEarlierFill(4), null);
});

test('AutoEarlierFillBudget allows a burst then blocks until reset', () => {
  const budget = new AutoEarlierFillBudget();
  const allowed = [];
  for (let i = 0; i < 7; i++) allowed.push(budget.allowAutoFill());
  assert.deepEqual(allowed, [true, true, true, true, false, false, false]);
  assert.equal(budget.usedFills, 4);
  budget.reset();
  assert.equal(budget.usedFills, 0);
  assert.equal(budget.allowAutoFill(), true);
});

test('category label keys are stable and every known kind maps', () => {
  for (const kind of ['supervision','conversation','patrol','scheduled_task','internal_review','settled_approval','extension','notice','auto_forward','auto_routed','auto_section','totally_unknown']) {
    const key = unifiedCategoryLabelKey(kind);
    assert.match(key, /^bg_cat_/);
    assert.equal(unifiedCategoryLabelKey(kind), unifiedCategoryLabelKey(kind));
  }
  assert.equal(unifiedCategoryLabelKey('auto_forward'), 'bg_cat_auto_forward');
  assert.equal(unifiedCategoryLabelKey('whatever'), 'bg_cat_notice');
});

test('summarizeUnifiedBackground totals and orders the category breakdown', () => {
  const groups = [
    { id: 'a', startSeq: 1, endSeq: 4, count: 3, collapsed: true, categories: [
      { kind: 'patrol', count: 2 }, { kind: 'supervision', count: 1 } ], itemIds: [], serverFoldIds: [] },
    { id: 'b', startSeq: 5, endSeq: 8, count: 2, collapsed: true, categories: [
      { kind: 'patrol', count: 1 }, { kind: 'notice', count: 1 } ], itemIds: [], serverFoldIds: [] },
  ];
  const summary = summarizeUnifiedBackground(groups);
  assert.equal(summary.total, 5);
  assert.equal(summary.groupCount, 2);
  assert.equal(summary.allCollapsed, true);
  assert.equal(summary.hasFailVisible, false);
  assert.deepEqual(summary.categories.map(c => [c.kind, c.count]), [
    ['supervision', 1], ['patrol', 3], ['notice', 1],
  ]);
  assert.equal(summary.categories.find(c => c.kind === 'patrol').labelKey, 'bg_cat_patrol');
});

test('a single fail-visible group marks the summary as not safely collapsible', () => {
  const summary = summarizeUnifiedBackground([
    { id: 'a', startSeq: 1, endSeq: 2, count: 1, collapsed: true, categories: [{ kind: 'notice', count: 1 }], itemIds: [], serverFoldIds: [] },
    { id: 'b', startSeq: 3, endSeq: 4, count: 1, collapsed: false, reason: 'terminal', categories: [{ kind: 'notice', count: 1 }], itemIds: [], serverFoldIds: [] },
  ]);
  assert.equal(summary.hasFailVisible, true);
  assert.equal(summary.allCollapsed, false);
});

test('summarizeServerBackgroundFold reads rounds and categories and rejects work folds', () => {
  const fold = item(10, 'fold', 'assistant', {
    fold: { id: 'f10', kind: 'fold', scope: 'background', rounds: 3, categories: [
      { kind: 'patrol', count: 2 }, { kind: 'conversation', count: 1 } ] },
  });
  const view = summarizeServerBackgroundFold(fold);
  assert.ok(view);
  assert.equal(view.foldId, 'i10');
  assert.equal(view.total, 3);
  assert.deepEqual(view.categories.map(c => c.kind), ['conversation', 'patrol']);
  const work = item(11, 'fold', 'assistant', { fold: { id: 'f11', kind: 'fold' } });
  assert.equal(summarizeServerBackgroundFold(work), undefined);
});

// ----------------------------------------- #5 part-aware fold range boundaries

test('insideFoldRange respects #part at both fold.seq/fold.id and through_seq/through_id', () => {
  // Fold opens at seq 10 part 5 and closes at seq 20 part 3.
  const fold = {
    id: 'fold#5', seq: 10, kind: 'fold', role: 'assistant',
    fold: { through_seq: 20, through_id: 'end#3', scope: 'background' },
  };
  const inOut = [
    ['seq9 before start', { id: 'a#0', seq: 9 }, false],
    ['seq10 part2 before fold.id part5', { id: 'early#2', seq: 10 }, false],
    ['seq10 part5 equals fold part', { id: 'start#5', seq: 10 }, true],
    ['seq10 part9 after fold part', { id: 'late#9', seq: 10 }, true],
    ['seq15 inside', { id: 'mid#0', seq: 15 }, true],
    ['seq20 part1 before through_id part3', { id: 'end#1', seq: 20 }, true],
    ['seq20 part3 equals through_id', { id: 'end#3', seq: 20 }, true],
    ['seq20 part9 after through_id part3', { id: 'beyond#9', seq: 20 }, false],
    ['seq21 after through_seq', { id: 'z#0', seq: 21 }, false],
  ];
  for (const [label, candidate, expected] of inOut) {
    assert.equal(insideFoldRange(candidate, fold), expected, label);
  }
});

test('reduceBackgroundFoldPage drops same-seq sibling parts outside the #part span', () => {
  const fold = {
    id: 'fold#5', seq: 10, kind: 'fold', role: 'assistant',
    fold: { through_seq: 12, through_id: 'end#2', scope: 'background' },
  };
  const page = [
    { id: 'early#2', seq: 10, kind: 'text', role: 'assistant', text: 'before start part' },
    { id: 'start#5', seq: 10, kind: 'text', role: 'assistant', text: 'in' },
    { id: 'mid#0', seq: 11, kind: 'text', role: 'assistant', text: 'in' },
    { id: 'end#2', seq: 12, kind: 'text', role: 'assistant', text: 'in' },
    { id: 'late#9', seq: 12, kind: 'text', role: 'assistant', text: 'after end part' },
  ];
  const reduced = reduceBackgroundFoldPage(fold, page, false);
  assert.deepEqual(reduced.items.map(i => i.id), ['start#5', 'mid#0', 'end#2']);
});

// ----------------------------------------- #6 numeric same-seq part ordering

test('mergeFoldItems orders same-seq parts numerically (#2 before #10)', () => {
  const merged = mergeFoldItems([
    { id: 'm#10', seq: 5 },
    { id: 'm#2', seq: 5 },
    { id: 'm#1', seq: 5 },
    { id: 'm#100', seq: 5 },
  ], []);
  assert.deepEqual(merged.map(i => i.id), ['m#1', 'm#2', 'm#10', 'm#100']);
});

test('mergeFoldItems keeps seq primary and de-duplicates by id first-wins', () => {
  const merged = mergeFoldItems(
    [{ id: 'b#1', seq: 2, text: 'old' }, { id: 'a#1', seq: 1 }],
    [{ id: 'b#1', seq: 2, text: 'new' }, { id: 'c#1', seq: 3 }],
  );
  assert.deepEqual(merged.map(i => i.id), ['a#1', 'b#1', 'c#1']);
  assert.equal(merged.find(i => i.id === 'b#1').text, 'old');
});

// ----------------------------------------- #3 history-generation invalidation

test('BackgroundExpansionGeneration arms once then reports every history replacement', () => {
  const gen = new BackgroundExpansionGeneration();
  assert.equal(gen.observe(0), false, 'first generation is the baseline');
  assert.equal(gen.observe(0), false, 'same generation publishes again without invalidating');
  assert.equal(gen.observe(1), true, 'history replacement clears expansions');
  assert.equal(gen.observe(1), false);
  assert.equal(gen.observe(2), true);
  gen.reset();
  assert.equal(gen.observe(9), false, 'reset re-arms the baseline');
  assert.equal(gen.observe(9), false);
  assert.equal(gen.observe(10), true);
});

test('BackgroundExpansionGeneration tolerates a transcript without an epoch', () => {
  const gen = new BackgroundExpansionGeneration();
  assert.equal(gen.observe(undefined), false);
  assert.equal(gen.observe(null), false);
  assert.equal(gen.observe('nope'), false);
  assert.equal(gen.observe(0), false);
  assert.equal(gen.observe(1), true);
});

// ----------------------------------------- #2 standalone server fold reachability

test('a server fold replacing every background round is selected as a standalone expand entry', () => {
  const items = [
    userText(1, { client_msg_id: 'u1', text: 'first' }),
    serverFold(2, { id: 'bf-standalone', scope: 'background', rounds: 3, categories: [{ kind: 'patrol', count: 3 }] }),
    userText(3, { client_msg_id: 'u2', text: 'second' }),
  ];
  const groups = projectUnifiedBackgroundGroups(items);
  assert.equal(groups.length, 1);
  assert.deepEqual(groups[0].serverFoldIds, ['i2']);
  // No managed round owns the fold: it is stranded in splitBackgroundRounds' timeline.
  const standalone = selectStandaloneServerFolds(items, groups, new Set());
  assert.deepEqual(standalone.map(f => f.id), ['i2']);
});

test('selectStandaloneServerFolds excludes folds already rendered inside a managed round', () => {
  const items = [
    userText(1, { source: { kind: 'patrol' } }),
    call(2, 'mcp__persona__todo_get', 't1'),
    result(3, 't1', '{}'),
    serverFold(4, { scope: 'background', rounds: 1 }),
    serverFold(5, { scope: 'background', rounds: 2 }),
  ];
  const groups = projectUnifiedBackgroundGroups(items);
  const rendered = new Set(['i4']); // i4 is inside a background round row; i5 is standalone
  const standalone = selectStandaloneServerFolds(items, groups, rendered);
  assert.deepEqual(standalone.map(f => f.id), ['i5']);
});


// ------------------------------------------------------- Plan A boundary alignment (#36137)

test('Plan A: an accepted task_review folds without a background receipt marker', () => {
  // Ordinary acceptance closeout: the server Plan A rule accepts `accepted` unless user_check is true,
  // and does not require the receipt to carry background:true.
  const review = call(2, 'task_review', 'r1', { tool_input: { verdict: 'accepted', summary: 'done' } });
  const receipt = result(3, 'r1', { verdict: 'accepted', ok: true });
  assert.equal(roundSignal([review, receipt], buildResultMap([review, receipt])), 'settled');
  const group = buildUnifiedBackgroundGroup(
    [userText(1, { source: { kind: 'patrol' } }), review, receipt],
  );
  assert.equal(group.collapsed, true);
  assert.deepEqual(group.categories, [{ kind: 'settled_approval', count: 1 }]);
});

test('Plan A: accepted task_review with user_check stays fail-visible', () => {
  const review = call(2, 'task_review', 'r1', { tool_input: { verdict: 'accepted', user_check: true } });
  const receipt = result(3, 'r1', { verdict: 'accepted' });
  assert.equal(roundSignal([review, receipt], buildResultMap([review, receipt])), 'owner');
  const group = buildUnifiedBackgroundGroup([userText(1, { source: { kind: 'patrol' } }), review, receipt]);
  assert.equal(group.collapsed, false);
  assert.equal(group.reason, 'owner');
});

test('Plan A: needs_user task_review stays visible even with a background marker', () => {
  const review = call(2, 'task_review', 'r1', { tool_input: { verdict: 'needs_user' } });
  const receipt = result(3, 'r1', { background: true, verdict: 'needs_user' });
  assert.equal(roundSignal([review, receipt], buildResultMap([review, receipt])), 'owner');
});

test('Plan A: parked/rework review folds unless the receipt escalated to the owner', () => {
  for (const verdict of ['parked', 'rework']) {
    const review = call(2, 'task_review', 'r-' + verdict, { tool_input: { verdict } });
    const settledReceipt = result(3, 'r-' + verdict, { verdict, note: 'queued for the next candidate' });
    assert.equal(
      roundSignal([review, settledReceipt], buildResultMap([review, settledReceipt])),
      'settled',
      verdict + ' without escalation folds',
    );

    const escalatedText = 'The owner was asked whether to postpone it. Waiting.';
    const escalatedReceipt = result(4, 'r-' + verdict, escalatedText);
    assert.equal(taskReviewEscalatedToOwner(escalatedText), true);
    assert.equal(
      roundSignal([review, escalatedReceipt], buildResultMap([review, escalatedReceipt])),
      'owner',
      verdict + ' escalation stays visible',
    );

    const ownerJson = result(5, 'r-' + verdict, { verdict, owner_action: true });
    assert.equal(taskReviewEscalatedToOwner(JSON.stringify({ verdict, owner_action: true })), true);
    assert.equal(
      roundSignal([review, ownerJson], buildResultMap([review, ownerJson])),
      'owner',
      verdict + ' owner_action JSON stays visible',
    );
  }
});

test('Plan A: clipped or unparseable task_review arguments fail closed', () => {
  const clipped = call(2, 'task_review', 'r-clip', {
    tool_input: { verdict: 'accepted' },
    full_size: '{"verdict":"accepted","diff":"..."}',
  });
  const receipt = result(3, 'r-clip', { verdict: 'accepted' });
  assert.equal(roundSignal([clipped, receipt], buildResultMap([clipped, receipt])), 'owner');

  const storedIncomplete = call(2, 'task_review', 'r-stored', {
    tool_input: { verdict: 'accepted' },
    stored: { complete: false },
  });
  const receipt2 = result(3, 'r-stored', { verdict: 'accepted' });
  assert.equal(roundSignal([storedIncomplete, receipt2], buildResultMap([storedIncomplete, receipt2])), 'owner');

  const missingInput = call(2, 'task_review', 'r-noinput');
  const receipt3 = result(3, 'r-noinput', { verdict: 'accepted' });
  assert.equal(roundSignal([missingInput, receipt3], buildResultMap([missingInput, receipt3])), 'owner');
});

test('Plan A: ask_escalate recognizes only the strict internal background receipt', () => {
  assert.equal(isInternalAskEscalateResult('{"background":true}'), true);
  assert.equal(isInternalAskEscalateResult('{"background":true,"message":"queued"}'), true);
  assert.equal(isInternalAskEscalateResult('Created At: 2026-12-19T12:00:00Z\nCompleted At: 2026-12-19T12:00:01Z\n{"background":true}'), true);
  assert.equal(isInternalAskEscalateResult('{"background":false}'), false);
  assert.equal(isInternalAskEscalateResult('{"background":true,"extra":1}'), false);
  assert.equal(isInternalAskEscalateResult('{"background":"true"}'), false);
  assert.equal(isInternalAskEscalateResult('The card went one level up its custody chain, to reviewer-2.'), true);
  assert.equal(
    isInternalAskEscalateResult('3 card(s) of task t-1 went one level up, to reviewer-2, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.'),
    true,
  );
  assert.equal(isInternalAskEscalateResult('The card went one level up its custody chain, to reviewer-2 because of a bug.'), false);

  const internal = call(2, 'ask_escalate', 'e1');
  const internalReceipt = result(3, 'e1', '{"background":true}');
  assert.equal(roundSignal([internal, internalReceipt], buildResultMap([internal, internalReceipt])), 'settled');

  const ownerFacing = result(3, 'e2', 'The owner was asked whether to postpone it');
  const ownerCall = call(2, 'ask_escalate', 'e2');
  assert.equal(roundSignal([ownerCall, ownerFacing], buildResultMap([ownerCall, ownerFacing])), 'owner');
});

test('Plan A: plain-text "Plan <id> needs the user\'s Start" receipt arms the active plan boundary', () => {
  const text = "Plan plan-42 needs the user's Start before the tools run.";
  assert.equal(taskPlanReceiptId(text), 'plan-42');
  assert.equal(taskPlanReceiptId('Created At: 2026-12-19T12:00:00Z\nCompleted At: 2026-12-19T12:00:01Z\nOutput:\n' + text), 'plan-42');
  assert.equal(taskPlanReceiptId(JSON.stringify({ plan_id: 'json-plan' })), 'json-plan');
  assert.equal(taskPlanReceiptId(JSON.stringify({ id: 'id-plan' })), 'id-plan');
  assert.equal(taskPlanReceiptId('some unrelated output'), undefined);

  const plan = call(2, 'task_plan', 'p1', { tool_input: { tasks: [] } });
  const startReceipt = result(3, 'p1', text);
  const active = buildUnifiedBackgroundGroup(
    [userText(1, { source: { kind: 'conversation' } }), plan, startReceipt],
    { active: { activePlanIds: new Set(['plan-42']) } },
  );
  assert.equal(active.collapsed, false);
  assert.equal(active.reason, 'owner');
  const settled = buildUnifiedBackgroundGroup(
    [userText(1, { source: { kind: 'conversation' } }), plan, startReceipt],
  );
  assert.equal(settled.collapsed, true);
});

test('Plan A: every unpaired tool call is a hard boundary even for an ordinary tool', () => {
  const orphan = call(5, 'mcp__persona__todo_get', 'orphan-1');
  assert.equal(roundSignal([orphan], new Map()), 'owner');
  const paired = result(6, 'orphan-1', '{}');
  assert.equal(roundSignal([orphan, paired], buildResultMap([orphan, paired])), false);
});

test('Plan A: dispatch envelopes unwrap for owner quote and real tool name checks', () => {
  const envelope = item(2, 'tool_use', 'assistant', {
    tool_name: 'persona_call',
    tool_use_id: 'env1',
    tool_input: JSON.stringify({ name: 'task_review', arguments: { verdict: 'accepted', owner_quote: 'please do this' } }),
  });
  const resolved = resolveToolCall(envelope);
  assert.equal(resolved.name, 'task_review');
  assert.equal(carriesOwnerQuote(resolved.input), true);
  assert.equal(roundSignal([envelope], new Map()), 'owner');

  const innerAccepted = item(7, 'tool_use', 'assistant', {
    tool_name: 'persona_tool_call',
    tool_use_id: 'env2',
    tool_input: { name: 'task_review', arguments: { verdict: 'accepted' } },
  });
  const innerReceipt = result(8, 'env2', { verdict: 'accepted' });
  const resolved2 = resolveToolCall(innerAccepted);
  assert.equal(resolved2.name, 'task_review');
  assert.equal(roundSignal([innerAccepted, innerReceipt], buildResultMap([innerAccepted, innerReceipt])), 'settled');
});

test('Plan A: notify_user P1 without owner words is background news; quoted or other levels stay owner', () => {
  assert.equal(backgroundNewsNotice({ push_level: 'P1', owner_quote: '' }), true);
  assert.equal(backgroundNewsNotice({ push_level: 'P1' }), true);
  assert.equal(backgroundNewsNotice({ push_level: 'P1', owner_quote: 'ping me' }), false);
  assert.equal(backgroundNewsNotice({ push_level: 'P2' }), false);

  const news = call(2, 'notify_user', 'n1', { tool_input: { push_level: 'P1', title: 'done' } });
  const newsReceipt = result(3, 'n1', { delivered: true });
  assert.equal(roundSignal([news, newsReceipt], buildResultMap([news, newsReceipt])), false);

  const quoted = call(4, 'notify_user', 'n2', { tool_input: { push_level: 'P1', owner_quote: 'tell me when ready' } });
  const quotedReceipt = result(5, 'n2', { delivered: true });
  assert.equal(roundSignal([quoted, quotedReceipt], buildResultMap([quoted, quotedReceipt])), 'owner');
});

test('Plan A: terminal non-narration assistant text errors stay visible; narration does not', () => {
  const apiError = item(2, 'text', 'assistant', { text: 'request failed: 502', is_error: true });
  assert.equal(isTerminalAssistantText(apiError), true);
  assert.equal(roundSignal([apiError], new Map()), 'owner');

  const narrationError = item(2, 'text', 'assistant', { text: 'request failed: 502', is_error: true, narration: true });
  assert.equal(isTerminalAssistantText(narrationError), false);

  const codeError = item(2, 'text', 'assistant', { text: JSON.stringify({ code: 'app_too_old', error: 'Upgrade' }) });
  assert.equal(isTerminalAssistantText(codeError), true);

  const retry = item(2, 'text', 'assistant', { text: 'Request failed（正在重试）' });
  assert.equal(isTerminalAssistantText(retry), false);
});

test('Plan A review fix: terminal detection is anchored and never scans prose or example JSON blocks', () => {
  // Ordinary background conclusions that merely contain the old broad-regex words must fold.
  const proseCases = [
    'The retry logic handles an unauthorized response and retries once.',
    'When the API error rate rises, request failed counts are logged.',
    'A bad request returns 400 and forbidden routes return 403.',
    'Here is the shape of an error receipt:\n```json\n{"code":"unauthorized","error":"token expired"}\n```\nThe run then continued.',
    'Example output: { "code": "app_too_old", "error": "Update the app" } explains the payload.',
    'We discussed the phrase "API Error:" in the design doc and then finished the report.',
  ];
  for (const text of proseCases) {
    assert.equal(isTerminalFailVisibleNotice(item(2, 'notice', 'assistant', { text })), false, `notice prose must fold: ${text.slice(0, 48)}`);
    assert.equal(isTerminalAssistantText(item(2, 'text', 'assistant', { text })), false, `assistant prose must fold: ${text.slice(0, 48)}`);
  }

  // A fenced example block inside a real background round must not keep the whole run expanded.
  const exampleRound = [
    userText(1),
    call(2, 'todo_list', 't1'),
    result(3, 't1', '{}'),
    item(4, 'text', 'assistant', {
      text: 'Summary of the patrol. Reference receipt:\n```json\n{"code":"forbidden","error":"x"}\n```\nAll done.',
    }),
  ];
  const group = buildUnifiedBackgroundGroup(exampleRound);
  assert.equal(group.collapsed, true, 'a background conclusion containing an example error block folds');

  // Genuine whole-text error receipts and anchored markers stay visible.
  const rootReceipts = [
    JSON.stringify({ code: 'app_too_old', error: 'Update the app.' }),
    JSON.stringify({ error: { message: 'boom' } }),
    JSON.stringify({ is_error: true, message: 'failed' }),
    'API 错误：模型请求失败',
    'API Error: 500 internal server error',
    'API error: connection reset by peer',
    "There's an issue with the selected model",
    'Failed to authenticate: invalid token',
    'Please run /login to sign in again',
  ];
  for (const text of rootReceipts) {
    assert.equal(isTerminalFailVisibleNotice(item(2, 'notice', 'assistant', { text })), true, `notice must stay visible: ${text.slice(0, 48)}`);
    assert.equal(isTerminalAssistantText(item(2, 'text', 'assistant', { text })), true, `assistant must stay visible: ${text.slice(0, 48)}`);
  }

  // The anchored marker must be at the start; the same words later in a sentence are prose.
  assert.equal(isTerminalFailVisibleNotice(item(2, 'notice', 'assistant', { text: 'Note: API Error: is a prefix marker.' })), false);
  assert.equal(isTerminalAssistantText(item(2, 'text', 'assistant', { text: 'The log said Failed to authenticate after the fact.' })), false);

  // is_error===true remains a hard boundary even without marker text.
  assert.equal(isTerminalAssistantText(item(2, 'text', 'assistant', { text: 'something broke', is_error: true })), true);
});

test('Plan A: supervision_user markers stay fail-visible', () => {
  const flagged = userText(1, { supervision_user: true });
  assert.equal(roundSignal([flagged], new Map()), 'owner');
  const foldFlagged = userText(1, { fold: { supervision_user: true } });
  assert.equal(roundSignal([foldFlagged], new Map()), 'owner');
});

test('Plan A: routine automated relays are not typed owner boundaries but owner-request quotes are', () => {
  const relayIds = [
    'segment-once:relay-' + 'a'.repeat(24),
    'segment-once:relay-' + 'b'.repeat(24) + '-retry',
    'persona-a2a-task-123',
  ];
  for (const id of relayIds) {
    assert.equal(isAutomatedDeliveryClientId(id), true, id);
    assert.equal(isRealUserBoundary(userText(1, { client_msg_id: id, text: 'routine relay payload' })), false, id);
  }
  assert.equal(isAutomatedDeliveryClientId('u-owner-1'), false);
  assert.equal(isRealUserBoundary(userText(1, { client_msg_id: 'u-owner-1', text: 'my actual words' })), true);

  const ownerRequest = '<persona-context kind="owner-request" message_id="om-1">please approve the deploy</persona-context>';
  assert.equal(hasOwnerRequestContext(ownerRequest), true);
  assert.equal(
    hasOwnerRequestContext('<persona-context message_id="om-2" kind="owner-request">x</persona-context>'),
    true,
  );
  assert.equal(hasOwnerRequestContext('<persona-context kind="relay" message_id="r-1">x</persona-context>'), false);

  const relayRun = [
    userText(1, { client_msg_id: relayIds[0], source: { kind: 'scheduled_task' }, text: 'scheduled report' }),
    call(2, 'mcp__persona__todo_get', 't1'),
    result(3, 't1', '{}'),
  ];
  const relayGroups = projectUnifiedBackgroundGroups(relayRun);
  assert.equal(relayGroups.length, 1);
  assert.equal(relayGroups[0].collapsed, true);

  const directedRun = [
    userText(10, { client_msg_id: relayIds[0], text: ownerRequest }),
    call(11, 'mcp__persona__todo_get', 't2'),
    result(12, 't2', '{}'),
  ];
  const directedGroups = projectUnifiedBackgroundGroups(directedRun);
  assert.equal(directedGroups.length, 1);
  assert.equal(directedGroups[0].collapsed, false);
  assert.equal(directedGroups[0].reason, 'owner');
});

test('Plan A: settled dispatch summary, acceptance closeout and patrols coalesce continuously', () => {
  // Three contiguous non-user rounds opened by automated background inputs, all settled:
  // a settled task_review acceptance, an internal ask_escalate, and an ordinary patrol tool round.
  const run = [
    userText(1, { source: { kind: 'scheduled_task' }, text: 'dispatch summary' }),
    call(2, 'task_review', 'r1', { tool_input: { verdict: 'accepted' } }),
    result(3, 'r1', { verdict: 'accepted' }),
    userText(4, { source: { kind: 'patrol' }, text: 'supervision patrol' }),
    call(5, 'ask_escalate', 'e1'),
    result(6, 'e1', '{"background":true}'),
    userText(7, { source: { kind: 'patrol' }, text: 'routine relay' }),
    call(8, 'mcp__persona__todo_list', 't1'),
    result(9, 't1', '{"tasks":[]}'),
  ];
  const groups = projectUnifiedBackgroundGroups(run);
  assert.equal(groups.length, 1);
  assert.equal(groups[0].collapsed, true);
  assert.equal(groups[0].count, 3);
  const map = Object.fromEntries(groups[0].categories.map(c => [c.kind, c.count]));
  assert.equal(map.settled_approval, 2);
  assert.equal(map.patrol, 1);
});

test('Plan A: one active card inside a continuous background run keeps the whole run fail-visible', () => {
  const run = [
    userText(1, { source: { kind: 'patrol' } }),
    call(2, 'mcp__persona__todo_get', 't1'),
    result(3, 't1', '{}'),
    userText(4, { source: { kind: 'conversation' } }),
    call(5, 'mcp__persona__ask_user', 'ask1', { tool_input: { question: 'Continue?' } }),
    result(6, 'ask1', { interaction_id: 'ix-live' }),
  ];
  const group = buildUnifiedBackgroundGroup(run, { active: { activeInteractionIds: new Set(['ix-live']) } });
  assert.equal(group.collapsed, false);
  assert.equal(group.reason, 'owner');
});

test('mergeContiguousTailWindow aligns #part boundaries, summarizeServerBackgroundFold merges duplicate categories, ask_escalate fails closed on non-root JSON, and fold paging stays monotonic', () => {
  // 1. mergeContiguousTailWindow must never split a same-seq #part group across the oldest trim cut.
  const current = [
    { id: 'm11#0', seq: 11, kind: 'text', role: 'assistant' },
    { id: 'm12#0', seq: 12, kind: 'text', role: 'assistant' },
  ];
  const older = [
    { id: 'm10#0', seq: 10, kind: 'text', role: 'assistant' },
    { id: 'm10#1', seq: 10, kind: 'text', role: 'assistant' },
    { id: 'm10#2', seq: 10, kind: 'text', role: 'assistant' },
  ];
  const trimmed = mergeContiguousTailWindow(current, older, false, 4);
  assert.deepEqual(trimmed.items.map(i => i.id), ['m11#0', 'm12#0']);
  assert.equal(trimmed.hasMore, true);

  // 2. summarizeServerBackgroundFold must aggregate duplicate normalized category kinds (e.g. multiple unknown -> notice).
  const dupFold = item(20, 'fold', 'assistant', {
    fold: {
      id: 'f20',
      kind: 'fold',
      scope: 'background',
      rounds: 8,
      categories: [
        { kind: 'notice', count: 1 },
        { kind: 'future_kind_a', count: 2 },
        { kind: 'future_kind_b', count: 3 },
        { kind: 'patrol', count: 2 },
      ],
    },
  });
  const view = summarizeServerBackgroundFold(dupFold);
  assert.ok(view);
  assert.deepEqual(view.categories, [
    { kind: 'patrol', labelKey: 'bg_cat_patrol', count: 2 },
    { kind: 'notice', labelKey: 'bg_cat_notice', count: 6 },
  ]);

  // 3. isInternalAskEscalateResult must fail closed on JSON arrays / trailing prose and tolerate trailing newline on legacy text.
  assert.equal(isInternalAskEscalateResult('[{"background":true}]'), false);
  assert.equal(isInternalAskEscalateResult('{"background":true} — waiting for owner decision'), false);
  assert.equal(
    isInternalAskEscalateResult('The card went one level up its custody chain, to reviewer-2.\n'),
    true,
  );

  // 4. reduceBackgroundFoldPage must not emit backward or below-fold nextFrom cursors.
  const fold = serverFold(10, { scope: 'background', through_seq: 20 });
  const staleBeforeFold = reduceBackgroundFoldPage(fold, [item(5, 'text', 'assistant')], true);
  assert.equal(staleBeforeFold.more, false);
  assert.equal(staleBeforeFold.nextFrom, undefined);

  const cachedPage = { items: [item(14, 'text', 'assistant')], more: true, nextFrom: 15 };
  const nonMonotonic = reduceBackgroundFoldPage(fold, [item(12, 'text', 'assistant')], true, cachedPage);
  assert.equal(nonMonotonic.more, false);
  assert.equal(nonMonotonic.nextFrom, undefined);
});
