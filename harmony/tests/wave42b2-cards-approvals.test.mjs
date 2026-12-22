import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const testDir = new URL('.', import.meta.url);
const repoRoot = new URL('../..', testDir);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const resRoot = new URL('../entry/src/main/resources/', testDir);

const stubs = new Map([
  ['w42b2:arkts', `
    export const url = { URL: { parseURL: (raw, base) => new globalThis.URL(raw, base) } };
    export const util = {
      generateRandomUUID: () => 'uuid-w42b2-1',
      TextEncoder: { create: () => ({ encodeInto: (s) => Buffer.from(s, 'utf8') }) },
      TextDecoder: { create: () => ({ decodeToString: (u8) => Buffer.from(u8).toString('utf8') }) }
    };
  `],
  ['w42b2:kit-arkui', 'export const LengthMetrics = { vp: (v) => v };'],
  ['w42b2:transport', `
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', rawBody = '') {
        super(code || 'request_failed');
        this.status = status;
        this.code = code || 'request_failed';
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
        this.userMessage = userMessage;
        this.rawBody = rawBody;
      }
    }
    export class HubTransport {}
  `],
  ['w42b2:strings', 'export const tr = (k) => k; export const trError = (k) => k;']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w42b2:arkts', shortCircuit: true };
    if (specifier === '@kit.ArkUI') return { url: 'w42b2:kit-arkui', shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/HubTransport')) {
      return { url: 'w42b2:transport', shortCircuit: true };
    }
    if (specifier.endsWith('/design/Strings') || specifier === '../design/Strings') {
      return { url: 'w42b2:strings', shortCircuit: true };
    }
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      if (specifier.endsWith('.ts') || specifier.endsWith('.ets')) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      const etsUrl = new URL(specifier + '.ets', context.parentURL);
      if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

function readJson(fileUrl) {
  return JSON.parse(readFileSync(fileUrl, 'utf8'));
}

function readEts(relPath) {
  return readFileSync(new URL(relPath, etsRoot), 'utf8');
}

const cardText = await import('../entry/src/main/ets/core/AssistantCardText.ts');
const cardActions = await import('../entry/src/main/ets/core/CardActions.ts');
const approvalExplain = await import('../entry/src/main/ets/core/ApprovalExplanation.ts');
const needsTime = await import('../entry/src/main/ets/core/NeedsYouTime.ts');
const clientLocale = await import('../entry/src/main/ets/core/ClientLocale.ts');
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');

async function openTestFeed(repository) {
  const fakeModel = {
    connected: true,
    mainId: 'conv-1',
    profile: { id: 'prof-1', manager: 'work' },
    selected: { kind: 'conversation', id: 'conv-1', manager: 'work', group: 'prof-1', machine: '' },
    conversations: [],
    sessions: [],
    canApprove: () => true,
    operationBlocked: () => false,
    machineName: (id) => id,
    scope: () => 'scope-1',
    connectionGeneration: () => 1,
    owns: () => true,
    target: (row) => 'local:' + (row?.id || 'conv-1'),
    repo: () => repository,
    observeEvents: () => () => {}
  };
  const feed = new AssistantFeedModel();
  const conv = new ResourceRow('conv-1', 'Main', 'conversation');
  conv.manager = 'work';
  conv.group = 'prof-1';
  await feed.open(fakeModel, conv, false);
  return feed;
}

test('#25855: foldRunningTaskIds folds nested subtasks through non-running ancestors and preserves cycles', () => {
  const parents = new Map([
    ['child-direct', 'root-a'],
    ['grandchild', 'mid-not-running'],
    ['mid-not-running', 'root-a'],
    ['cyc-1', 'cyc-2'],
    ['cyc-2', 'cyc-1'],
    ['tail-to-cyc', 'cyc-1']
  ]);
  const res = cardText.foldRunningTaskIds(
    ['root-a', 'child-direct', 'grandchild', 'cyc-1', 'cyc-2', 'tail-to-cyc'],
    (id) => parents.get(id)
  );
  assert.equal(res.roots.get('root-a'), 'root-a');
  assert.equal(res.roots.get('child-direct'), 'root-a');
  assert.equal(res.roots.get('grandchild'), 'root-a');
  assert.equal(res.roots.get('cyc-1'), 'cyc-1');
  assert.equal(res.roots.get('cyc-2'), 'cyc-2');
  assert.equal(res.roots.get('tail-to-cyc'), 'cyc-1');
  assert.equal(res.foldedCount, 3);
  assert.deepEqual([...res.visibleRootIds].sort(), ['cyc-1', 'cyc-2', 'root-a']);
});

test('#25855: buildTodoRowSteps handles subtasks, checklist fallback, original suppression, and fresh Finished', () => {
  // 1. Subtask tree overrides checklist and orders done -> working -> waiting -> pending -> failed
  const root = { id: 't-root', title: 'Ship release', supervision: { progress: { step: 2, steps: 5 } } };
  const todos = [
    root,
    { id: 'sub-fail', part_of: 't-root', title: 'Deploy', created_at: '2026-12-08T01:00:00Z' },
    { id: 'sub-work', part_of: 't-root', title: 'Run tests', created_at: '2026-12-08T02:00:00Z' },
    { id: 'sub-done', part_of: 't-root', title: 'Build app', created_at: '2026-12-08T03:00:00Z' },
    { id: 'sub-cancel', part_of: 't-root', title: 'Old step', cancelled_at: '2026-12-08T00:30:00Z' }
  ];
  const stateMap = new Map([
    ['sub-fail', 'failed'],
    ['sub-work', 'working'],
    ['sub-done', 'done']
  ]);
  const steps = cardText.buildTodoRowSteps({
    todo: root,
    todos,
    leadSession: {
      activity_summary: 'Running tests\non device',
      activity_original: 'executing suite',
      plan: { items: [{ title: 'Ignored checklist item', status: 'in_progress' }], done: 1, total: 2 }
    },
    statusOf: (td) => stateMap.get(td.id) || 'not_started'
  });
  assert.deepEqual(steps.count, { value: 1, total: 3, source: 'subtasks' });
  assert.equal(steps.countLabel, 'Subtasks 1/3');
  assert.deepEqual(steps.subtasks.map((s) => s.id), ['sub-done', 'sub-work', 'sub-fail']);
  assert.equal(steps.checklist.length, 0);
  assert.equal(steps.summary, 'Running tests on device');
  assert.equal(steps.original, 'executing suite');
  assert.equal(steps.opens, true);
  assert.equal(cardText.formatRowStepsLine(steps, 'Fallback'), 'Subtasks 1/3 · Running tests on device');

  // 2. Checklist fallback suppresses original when identical to active item, and usageLimit blocks open-in-place without subtasks
  const solo = { id: 't-solo', title: 'Lint' };
  const soloSteps = cardText.buildTodoRowSteps({
    todo: solo,
    todos: [solo],
    leadSession: {
      activity_summary: 'Checking styles',
      activity_original: 'Inspect files',
      plan: {
        items: [
          { title: 'Read config', status: 'done' },
          { title: 'Inspect files', status: 'in_progress' },
          { title: 'Fix lint', status: 'pending' }
        ]
      }
    },
    statusOf: () => 'working',
    usageLimit: false
  });
  assert.deepEqual(soloSteps.count, { value: 1, total: 3, source: 'steps' });
  assert.equal(soloSteps.countLabel, 'Step 1/3');
  assert.equal(soloSteps.original, '');
  assert.equal(soloSteps.opens, true);

  const limitedSteps = cardText.buildTodoRowSteps({
    todo: solo,
    todos: [solo],
    leadSession: { activity_original: 'Paused', plan: { items: [{ title: 'A', status: 'in_progress' }] } },
    statusOf: () => 'usage_limit',
    usageLimit: true
  });
  assert.equal(limitedSteps.opens, false);

  // 3. Finished freshness via seen_at
  assert.equal(cardText.isFreshFinishedTodo({ id: 'd1', done_at: '2026-12-08T10:00:00Z' }), true);
  assert.equal(cardText.isFreshFinishedTodo({ id: 'd2', done_at: '2026-12-08T10:00:00Z', seen_at: '2026-12-08T09:59:00Z' }), true);
  assert.equal(cardText.isFreshFinishedTodo({ id: 'd3', done_at: '2026-12-08T10:00:00Z', seen_at: '2026-12-08T10:01:00Z' }), false);
});

test('#25898 & #25931: superseded failed starts omit plan_id, never leak raw IDs, and use plain failure words', () => {
  // Multi-task plan: active sibling in same plan_id must NOT supersede unrelated failed sibling
  const unrelatedFailed = {
    id: 'todo-fail-unrelated',
    title: 'Fix cache timeout #9910',
    plan_id: 'plan-shared',
    start_error: 'Unavailable',
    updated_at: '2026-12-08T08:00:00Z'
  };
  const unrelatedActive = {
    id: 'todo-active-sibling',
    title: 'Write onboarding doc #9911',
    plan_id: 'plan-shared',
    updated_at: '2026-12-08T09:00:00Z'
  };
  const coveredFailed = {
    id: 'todo-fail-covered',
    title: 'Export CSV report',
    plan_id: 'plan-1',
    start_error: 'connection refused',
    updated_at: '2026-12-08T07:00:00Z'
  };
  const coveringActive = {
    id: 'todo-cover',
    title: 'Export CSV report!',
    plan_id: 'plan-2',
    updated_at: '2026-12-08T09:30:00Z'
  };
  const targets = cardText.findSupersededFailedStartTargets([
    unrelatedFailed,
    unrelatedActive,
    coveredFailed,
    coveringActive
  ]);
  assert.equal(targets.has('todo-fail-unrelated'), false);
  assert.deepEqual(targets.get('todo-fail-covered'), { id: 'todo-cover', title: 'Export CSV report!' });

  // Superseded summary never leaks raw IDs
  const withViewMissingTitle = cardText.resolveSupersededSummary({
    view: { reason: 'superseded', line: { key: 'superseded', args: { todo_id: 'todo_secret_raw_123' } } }
  });
  assert.equal(withViewMissingTitle?.text, 'Covered by another task');
  assert.equal(withViewMissingTitle?.text.includes('todo_secret_raw_123'), false);
  assert.equal(withViewMissingTitle?.todoId, 'todo_secret_raw_123');

  const withTitle = cardText.resolveSupersededSummary({
    target: { id: 'todo-cover', title: 'Export CSV report!' }
  });
  assert.equal(withTitle?.text, 'Covered by “Export CSV report!”');

  // Settled plan classifies covered_by, skipped, superseded, and genuine uncovered failure without raw error leakage
  const planSummary = cardText.summarizeSettledPlan({
    plan: {
      id: 'p1',
      tasks: [
        { title: 'Slot covered', covered_by: { todo_url: 'persona://task/todo-cover', todo_title: 'Export CSV report!' } },
        { title: 'Slot skipped', skipped: true },
        { title: 'Slot failed covered', todo_id: 'todo-fail-covered', error: 'connection refused' }
      ]
    },
    todos: [coveredFailed, coveringActive]
  });
  assert.equal(planSummary.dispatchedCount, 1);
  assert.equal(planSummary.failedTasks.length, 0);
  assert.equal(planSummary.coveredTasks.length, 3);
  assert.equal(planSummary.coveredTasks[0].todoId, 'todo-cover');
  assert.equal(planSummary.coveredTasks[1].text, 'Skipped');
  assert.equal(planSummary.coveredTasks[2].text, 'Covered by “Export CSV report!”');

  // When 0 dispatched and multiple covered, headerText says "{count} covered"
  const zeroDispatched = cardText.summarizeSettledPlan({
    plan: {
      id: 'p2',
      tasks: [
        { title: 'A', covered_by: { todo_id: 'todo-cover' } },
        { title: 'B', skipped: true }
      ]
    },
    todos: [coveringActive]
  });
  assert.equal(zeroDispatched.dispatchedCount, 0);
  assert.equal(zeroDispatched.headerText, '2 covered');

  // #25931: raw error ("Unavailable") stays off the unstarted plan slot card when no detail can open or when details exist
  const slotNoDetail = cardText.resolvePlanUnstartedMeta({
    task: { title: 'Unstarted plan slot', error: 'Unavailable' },
    hasLoadedTodos: true
  });
  assert.equal(slotNoDetail.kind, 'failed');
  assert.equal(slotNoDetail.text, "Didn't start.");
  assert.equal(slotNoDetail.text.includes('Unavailable'), false);

  const slotWithTodo = cardText.resolvePlanUnstartedMeta({
    task: { title: 'Unstarted plan slot', todo_id: 'td-missing', error: 'Unavailable' },
    hasLoadedTodos: true
  });
  assert.equal(slotWithTodo.text, "Didn't start. Open it for details.");
  assert.equal(slotWithTodo.text.includes('Unavailable'), false);

  // Known causes + continuation prefix stripping
  assert.equal(
    cardText.startFailureCardLine('continues: cannot stop agent m1/s1 on to-do td1: context deadline exceeded', true),
    "Didn't start: It took too long to start"
  );
});

test('#25714, #25942, #25603: blocked round keeps choice, allows decline only, suppresses default deadline, and persists 423 refusal choice', async () => {
  // 1. Contract fixture parity (case #32 task-decision-blocked)
  const fixture = readJson(new URL('spec/fixtures/card-actions/cases.json', repoRoot));
  const blockedCase = fixture.cases.find((c) => c.name === 'task-decision-blocked');
  assert.ok(blockedCase, 'spec fixture must include task-decision-blocked');
  const projected = cardActions.projectFixtureCase({
    shape: blockedCase.input.shape,
    facts: blockedCase.input.facts,
    expired: blockedCase.input.expired === true,
    inTray: true,
    canApprove: true,
    localOnly: false
  });
  assert.equal(projected.cardClass, 'answer');
  assert.deepEqual(projected.actions.map((a) => a.key), ['later', 'dismiss']);

  // 2. #25942: NeedsYouTime drops deadline and sets holds=true on blocked round
  const askTime = needsTime.todoAskNeedsYouTime({
    id: 'td-blocked',
    ask: {
      outcome: 'decide',
      asked_at: '2026-12-08T08:00:00Z',
      deadline: '2026-12-08T09:00:00Z',
      default: 'taken',
      delivery: 'blocked',
      chosen: 'Merge now'
    }
  });
  assert.equal(askTime?.deadline, undefined);
  assert.equal(askTime?.holds, true);

  // 3. Immediate 423 refusal keeps choice scoped to matching round
  const actionsAfterRefusal = cardActions.resolveDecisionCardActions({
    inTray: true,
    hasOptions: true,
    hasDecisionReview: false,
    canApprove: true,
    blockerRecorded: true,
    blockerChoice: 'Merge now'
  });
  assert.equal(actionsAfterRefusal.isBlockedRound, true);
  assert.equal(actionsAfterRefusal.dismiss?.disabled, false);
  assert.equal(actionsAfterRefusal.writeOther, undefined);
  assert.equal(actionsAfterRefusal.askInMain, undefined);

  assert.equal(
    cardActions.blockedDecisionChoice(
      { asked_at: 'r2', delivery: '', chosen: '' },
      { recorded: true, choice: 'Merge now', round: 'r1' },
      'r2'
    ),
    ''
  );
  assert.equal(
    cardActions.blockedDecisionChoice(
      { asked_at: 'r1', delivery: '', chosen: '' },
      { recorded: true, choice: 'Merge now', round: 'r1' },
      'r1'
    ),
    'Merge now'
  );

  // 4. Live AssistantFeedModel: 423 refusal persists choice+round, resend clears blocker, decline sends outcome='decline'
  const calls = [];
  const repo = {
    async call(path, method, body) {
      calls.push({ path, method, body });
      if (path.includes('/accept') && !this.allowNext) {
        const err = new Error('locked');
        err.status = 423;
        err.code = 'dialog_open';
        err.recorded = true;
        err.delivered = 'none';
        err.rawBody = JSON.stringify({
          status: 423,
          code: 'dialog_open',
          recorded: true,
          delivered: 'none',
          dialog: 'Modal confirm',
          machine_id: 'm1',
          session_id: 's1'
        });
        throw err;
      }
      if (path.includes('/api/v1/todos?') || path.includes('/api/v1/assistant/feed')) return { items: [], todos: [], task_cards: [], plans: {} };
      return { delivered: 'accepted' };
    },
    allowNext: false
  };
  const feed = await openTestFeed(repo);

  const key = feed.decisionRoundKey('td-1', 'round-1');
  const firstOk = await feed.answerTodoDecision('td-1', 'round-1', 'Option A');
  assert.equal(firstOk, false);
  assert.equal(feed.decisionBlocker(key)?.recorded, true);
  assert.equal(feed.decisionBlocker(key)?.choice, 'Option A');
  assert.equal(feed.decisionBlocker(key)?.round, 'round-1');

  repo.allowNext = true;
  const resendOk = await feed.answerTodoDecision('td-1', 'round-1', 'Option A');
  assert.equal(resendOk, true);
  assert.equal(feed.decisionBlocker(key), undefined);

  // 4b. Fixed-response 423 refusal stores non-empty choice + fixedResponse code; resend clears
  repo.allowNext = false;
  const fixedFail = await feed.answerTodoDecision('td-fixed', 'round-f', '', 'decide_yourself', 'Decide yourself');
  assert.equal(fixedFail, false);
  const fixedKey = feed.decisionRoundKey('td-fixed', 'round-f');
  assert.equal(feed.decisionBlocker(fixedKey)?.recorded, true);
  assert.equal(feed.decisionBlocker(fixedKey)?.choice, 'Decide yourself');
  assert.equal(feed.decisionBlocker(fixedKey)?.fixedResponse, 'decide_yourself');

  // 4c. Custom reply (sendTodoDecisionWords) 423 refusal stores blocker state + choice while keeping card_action_recorded_refused; resend clears
  const origCall = repo.call.bind(repo);
  repo.call = async (path, method, body) => {
    if (path.includes('/asks/') && path.includes('/answer') && !repo.allowNextWords) {
      const err = new Error('locked');
      err.status = 423;
      err.code = 'dialog_open';
      err.recorded = true;
      err.delivered = 'none';
      err.rawBody = JSON.stringify({
        status: 423,
        code: 'dialog_open',
        recorded: true,
        delivered: 'none',
        dialog: 'Busy prompt',
        machine_id: 'm2',
        session_id: 's2'
      });
      throw err;
    }
    return origCall(path, method, body);
  };
  repo.allowNextWords = false;
  const wordsKey = feed.decisionRoundKey('td-words', 'round-w');
  feed.setDecisionReplyDraft(wordsKey, 'Custom kept answer');
  const wordsFail = await feed.sendTodoDecisionWords('td-words', 'round-w', 'ask-w', 'conv-1', 'Custom kept answer');
  assert.equal(wordsFail, false);
  assert.equal(feed.decisionReplyError(wordsKey), 'card_action_recorded_refused');
  assert.equal(feed.decisionReplyDraft(wordsKey), 'Custom kept answer');
  assert.equal(feed.decisionBlocker(wordsKey)?.recorded, true);
  assert.equal(feed.decisionBlocker(wordsKey)?.choice, 'Custom kept answer');
  assert.equal(feed.decisionBlocker(wordsKey)?.customReply, true);
  assert.equal(feed.decisionBlocker(wordsKey)?.askId, 'ask-w');

  repo.allowNextWords = true;
  const wordsResend = await feed.sendTodoDecisionWords('td-words', 'round-w', 'ask-w', 'conv-1', 'Custom kept answer');
  assert.equal(wordsResend, true);
  assert.equal(feed.decisionBlocker(wordsKey), undefined);
  repo.call = origCall;

  const declined = await feed.dismissTodoDecision('td-1', 'round-1', 'ask-1', true);
  assert.equal(declined, true);
  const declineCall = calls.find((c) => c.path.includes('/asks/ask-1/answer'));
  assert.deepEqual(declineCall?.body, { outcome: 'decline' });

  // 4d. AssistantCards.blockedTerminalTarget falls back to ask.from or todo.agents when blocker mid/sid absent
  const cardsSrc = readEts('components/AssistantCards.ets');
  const termMatch = cardsSrc.match(/^  private blockedTerminalTarget\([^]*?^  \}/m);
  assert.ok(termMatch, 'blockedTerminalTarget method present');
  const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');
  const TermHarness = new Function('Wire', 'return ' + stripTypeScriptTypes('class Term { ' + termMatch[0] + ' }'))(Wire);
  const termObj = new TermHarness();
  Object.assign(termObj, { feed });
  assert.deepEqual(
    termObj.blockedTerminalTarget({
      id: 'td-fb',
      ask: { asked_at: 'r1' },
      agents: [
        { machine_id: 'm-old', session_id: 's-old', released_at: '2026-12-01T00:00:00Z' },
        { machine_id: 'm-live', session_id: 's-live' }
      ]
    }),
    ['m-live', 's-live']
  );
  assert.deepEqual(
    termObj.blockedTerminalTarget({
      id: 'td-from',
      ask: { asked_at: 'r1', from: { machine_id: 'm-from', session_id: 's-from' } }
    }),
    ['m-from', 's-from']
  );
});

test('#24067, #24032, #22425: visual evidence, comment/image envelopes, readability, and tray room', async () => {
  // 1. Visual evidence extraction limits to 4, validates API prefix & preview URLs
  const askWithVisuals = {
    visual_evidence: {
      screenshots: [
        { image_url: '/api/v1/todos/td%2F1/images/decision-2026-12-08T10:00:00Z', label: 'Current chart', caption: 'Peak at 14:00' },
        { image_url: '/api/v1/todos/other/images/decision-1', preview_url: 'javascript:alert(1)', label: 'Bad URL' },
        { preview_url: 'https://cdn.example.com/shot3.png' },
        { preview_url: 'https://cdn.example.com/shot4.png', label: 'Fourth' },
        { preview_url: 'https://cdn.example.com/shot5.png', label: 'Over cap' }
      ]
    }
  };
  const shots = cardText.extractVisualEvidenceScreenshots(askWithVisuals, 'td/1', 'Image {n}');
  assert.equal(shots.length, 4);
  assert.equal(shots[0].imageUrl, '/api/v1/todos/td%2F1/images/decision-2026-12-08T10:00:00Z');
  assert.equal(shots[0].hasFetchableImage, true);
  assert.equal(shots[1].imageUrl, '');
  assert.equal(shots[1].previewUrl, '');
  assert.equal(shots[1].hasFetchableImage, false);
  assert.equal(shots[2].label, 'Image 3');
  assert.equal(shots[2].previewUrl, 'https://cdn.example.com/shot3.png');

  // 2. Comment & image envelope cleanup (#22425)
  const parsed = cardText.parseDecisionProse(
    'Comment 1 > Selected text: > Ship ~/Desktop/mockup.png?\n[Image attached: /tmp/uploads/trace.webp]',
    ''
  );
  assert.equal(parsed.text, 'Ship mockup.png?');
  assert.deepEqual(parsed.imagePaths, ['/tmp/uploads/trace.webp', '~/Desktop/mockup.png']);
  assert.deepEqual(parsed.detachedPaths, ['/tmp/uploads/trace.webp']);

  // 3. Direct readability threshold (>2000 chars only) & responsive trayHeight (~70% when expanded)
  assert.equal(cardText.shouldClampDecisionText('Short direct question', false), false);
  assert.equal(cardText.shouldClampDecisionText('x'.repeat(2001), false), true);
  const cardsSrcForHeight = readEts('components/AssistantCards.ets');
  const trayHeightMatch = cardsSrcForHeight.match(/^  (?:private )trayHeight\([^]*?^  \}/m);
  assert.ok(trayHeightMatch, 'trayHeight method present');
  const TrayHarness = new Function('return ' + stripTypeScriptTypes('class Tray { ' + trayHeightMatch[0] + ' }'))();
  const trayObj = new TrayHarness();
  Object.assign(trayObj, {
    dockRoom: 760,
    composerHeight: 56,
    actionBarHeight: 40,
    planActionsHeight: 0,
    pinnedTrayPlan: undefined,
    trayContentHeight: 700,
    expandedEntry: 'todo:td-1',
    trayBucket: 'needs'
  });
  assert.equal(trayObj.trayHeight(), 532);
  trayObj.expandedEntry = '';
  assert.equal(trayObj.trayHeight(), 418);

  // 4. AssistantFeedModel authenticated visual image fetch rejects unsafe/traversal routes
  const requestedRoutes = [];
  const feed = await openTestFeed({
    async call() { return { items: [], todos: [], task_cards: [], plans: {} }; },
    transport: {
      async requestBytes(route) {
        requestedRoutes.push(route);
        return { data: new ArrayBuffer(8), contentType: 'image/png' };
      }
    }
  });

  assert.equal(await feed.fetchDecisionVisualImageBytes('td-1', '/api/v1/todos/td-1/images/../secret'), undefined);
  assert.equal(requestedRoutes.length, 0);
  const bytes = await feed.fetchDecisionVisualImageBytes('td-1', '/api/v1/todos/td-1/images/decision-2026-12-08T10:00:00Z');
  assert.equal(bytes?.byteLength, 8);
  assert.equal(requestedRoutes[0], '/api/v1/todos/td-1/images/decision-2026-12-08T10:00:00Z?manager=work');
});

test('#25863 & #25724: ApprovalExplanation command/explanation previews & CardTime interface locale', () => {
  // 1. Array commands serialize with JSON.stringify; string commands keep trailing newlines
  const arrayCmd = approvalExplain.approvalCommandPreview({
    kind: 'permission',
    tool_name: 'Bash',
    summary: 'Commit fix',
    tool_input: { cmd: ['git', 'commit', '-m', 'hello world'], timeout: 60 }
  });
  assert.equal(arrayCmd?.isArray, true);
  assert.equal(arrayCmd?.commandText, '["git","commit","-m","hello world"]');
  assert.equal(arrayCmd?.previewText, '["git","commit","-m","hello world"]');
  assert.equal(arrayCmd?.distinctFromSubject, true);

  const multilineCmd = approvalExplain.approvalCommandPreview({
    kind: 'permission',
    tool_name: 'Bash',
    tool_input: { command: 'l1\nl2\nl3\nl4\nl5\n' }
  }, 4, 'l1\nl2\nl3\nl4\nl5\n');
  assert.equal(multilineCmd?.previewText, 'l1\nl2\nl3\nl4');
  assert.equal(multilineCmd?.truncated, true);
  assert.equal(multilineCmd?.commandText, 'l1\nl2\nl3\nl4\nl5\n');
  assert.equal(multilineCmd?.distinctFromSubject, false, 'exact subject match must not duplicate preview');

  const gatedSameCmd = approvalExplain.approvalCommandPreview({
    kind: 'permission',
    tool_name: 'Bash',
    tool_input: { command: 'rm -rf build' },
    gated_command: { risk: 'high', references: [] }
  }, 4, 'rm -rf build');
  assert.equal(gatedSameCmd?.distinctFromSubject, false, 'gated same command must not mark distinctFromSubject');

  const gatedNoCmd = approvalExplain.approvalCommandPreview({
    kind: 'permission',
    tool_input: {},
    gated_command: { risk: 'unknown', references: ['/etc/hosts', '/tmp/run.sh'], script: true }
  });
  assert.equal(gatedNoCmd?.isGated, true);
  assert.equal(gatedNoCmd?.showGatedReferences, true);
  assert.equal(approvalExplain.shouldShowApprovalGatedReferences({
    kind: 'permission',
    tool_input: {},
    gated_command: { risk: 'unknown', references: ['/etc/hosts'], script: true }
  }), true);

  const explanationFold = approvalExplain.approvalExplanationPreview('Line 1\nLine 2\nLine 3', 2);
  assert.equal(explanationFold.text, 'Line 1\nLine 2');
  assert.equal(explanationFold.truncated, true);

  // 2. #25724 CardTime formats calendar events, alarms, and reminders in resolved interface locale
  const prevPref = clientLocale.interfaceLanguagePreference();
  try {
    clientLocale.setClientLanguage('zh-CN');
    assert.equal(
      needsTime.formatCardTime('2027-01-15T18:00:00+08:00', { timeZone: '+08:00', systemLanguage: 'fr-FR' }),
      '2027年1月15日 18:00'
    );
    assert.equal(
      needsTime.formatCardTime('2027-01-15T18:00:00+08:00', { allDay: true, timeZone: '+08:00', systemLanguage: 'fr-FR' }),
      '2027年1月15日'
    );
    assert.match(
      needsTime.formatCardClockTime('2027-01-15T18:05:00+08:00', { timeZone: '+08:00', systemLanguage: 'en-US' }),
      /18:05/
    );

    clientLocale.setClientLanguage('default');
    const enCal = needsTime.formatCardTime('2027-01-15T18:00:00+08:00', { timeZone: '+08:00', systemLanguage: 'fr-FR' });
    assert.match(enCal, /2027/);
    assert.match(enCal, /Jan/);
    const jaAlarm = needsTime.formatCardTime('2027-01-15T18:00:00+08:00', { timeZone: '+08:00', systemLanguage: 'ja-JP' });
    assert.equal(jaAlarm, '2027/01/15 18:00');
  } finally {
    clientLocale.setClientLanguage(prevPref);
  }
});

test('wave42b2_cards_approvals.json has 4-locale parity, zero collisions, and UI files satisfy architecture guards', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = locales.map((loc) => {
    const doc = readJson(new URL(`${loc}/element/wave42b2_cards_approvals.json`, resRoot));
    assert.ok(Array.isArray(doc.string) && doc.string.length >= 28, `${loc} must include Wave 42B2 strings`);
    const names = doc.string.map((entry) => entry.name);
    assert.equal(new Set(names).size, names.length, `${loc} duplicate key`);
    for (const entry of doc.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `${loc}:${entry.name} empty`);
    }
    return [...new Set(names)].sort();
  });
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual(keySets[i], keySets[0], `locale ${locales[i]} keys diverge from base`);
  }

  // Zero collisions across all base/element/*.json
  const baseDir = new URL('base/element/', resRoot);
  const seen = new Map();
  for (const fileName of readdirSync(baseDir)) {
    if (!fileName.endsWith('.json')) continue;
    const obj = readJson(new URL(fileName, baseDir));
    for (const entry of obj.string || []) {
      const prev = seen.get(entry.name);
      assert.equal(prev, undefined, `String collision on ${entry.name}: ${prev} vs ${fileName}`);
      seen.set(entry.name, fileName);
    }
  }

  // UI wiring & ArkTS guards across owned files
  const cardsSrc = readEts('components/AssistantCards.ets') + '\n' + readEts('components/AssistantPlanCard.ets') +
    '\n' + readEts('components/AssistantTrayPanel.ets') + '\n' + readEts('components/AssistantTaskBoard.ets');
  assert.match(cardsSrc, /foldRunningTaskIds\(/);
  assert.match(cardsSrc, /isFreshFinishedTodo\(/);
  assert.match(cardsSrc, /trayProgressStepsBody\(/);
  assert.match(cardsSrc, /blockedChoiceFor\(/);
  assert.match(cardsSrc, /decisionVisualEvidenceSection\(/);
  assert.match(cardsSrc, /decisionInlineImagesSection\(/);
  assert.match(cardsSrc, /w42b2_ask_blocked_kept/);
  assert.match(cardsSrc, /w42b2_ask_blocked_resend/);
  assert.match(cardsSrc, /w42b2_plan_view_task/);
  const approvalSrc = readEts('components/AssistantApprovalCard.ets');
  const allCards = cardsSrc + '\n' + approvalSrc;
  assert.doesNotMatch(allCards, /(?:this\.)?todoDecisionOptions\(todo\)\.slice\(0,\s*2\)/);
  assert.doesNotMatch(allCards, /ImageFit\.Cover/);
  assert.doesNotMatch(allCards, /enlargedImagePixelMap/);
  assert.match(cardsSrc, /enlargedImageKey/);
  assert.match(cardsSrc, /decisionImagesUnmounted/);
  assert.match(cardsSrc, /nextOrder\.length\s*>\s*24/);
  assert.match(cardsSrc, /blockedTerminalTarget\(/);
  assert.match(cardsSrc, /activity_closed/);
  assert.match(cardsSrc, /activity_task_gone/);
  assert.match(approvalSrc, /status === 'failed'[\s\S]{0,80}'carryover_handover_status_failed'/);

  const formSrc = readEts('components/InteractionDecisionForm.ets');
  assert.match(formSrc, /approvalCommandPreview\(/);
  assert.match(formSrc, /approvalExplanationPreview\(this\.currentAiExplanationText\(\),\s*2\)/);
  assert.match(formSrc, /shouldShowApprovalGatedReferences\(/);
  assert.match(formSrc, /referencesText:\s*this\.detailsReferences/);
  assert.ok(
    formSrc.indexOf('interaction.permission.command_preview') < formSrc.indexOf('@Builder agentPermissionActions()'),
    'command preview must render above Allow/Deny actions'
  );

  const pendingSrc = readEts('components/AgentPendingCards.ets');
  assert.match(pendingSrc, /agentCard:\s*true/);
  assert.doesNotMatch(pendingSrc, /commandPreviewCard\(/);

  const alarmsSrc = readEts('components/PhoneAlarmsSettings.ets');
  assert.match(alarmsSrc, /formatCardTime\(/);
  assert.match(alarmsSrc, /formatCardClockTime\(/);
  assert.doesNotMatch(alarmsSrc, /toLocaleString|toLocaleTimeString/);

  const detailsSrc = readEts('components/CardDetailsSheet.ets');
  assert.match(detailsSrc, /referencesText:\s*string\s*=\s*''/);

  const briefSrc = readEts('components/AssistantBriefCard.ets');
  assert.match(briefSrc, /clientLocale\(/);

  for (const rel of [
    'components/AssistantCards.ets',
    'components/AssistantApprovalCard.ets',
    'components/AssistantPlanCard.ets',
    'components/AssistantTrayPanel.ets',
    'components/AssistantTaskBoard.ets',
    'components/AgentPendingCards.ets',
    'components/InteractionDecisionForm.ets',
    'components/PhoneAlarmsSettings.ets',
    'components/CardDetailsSheet.ets',
    'components/AssistantBriefCard.ets',
    'models/AssistantFeed.ets',
    'models/AssistantFeedActions.ets',
    'models/AssistantPlanController.ets',
    'models/AssistantTodoController.ets'
  ]) {
    const src = readEts(rel).replace(/\/\/[^\n]*/g, '').replace(/\/\*[\s\S]*?\*\//g, '');
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(src), false, `${rel} must not contain raw #hex color literals`);
  }
});

test('#34278: decision visual images accept both /todos and /tasks prefixes', async () => {
  const ask = { visual_evidence: { screenshots: [
    { image_url: '/api/v1/tasks/td%2F1/images/decision-2026-12-18T01:00:00Z' },
    { image_url: '/api/v1/todos/td%2F1/images/decision-2026-12-18T02:00:00Z' },
    { image_url: '/api/v1/tasks/other/images/decision-1' }
  ] } };
  const shots = cardText.extractVisualEvidenceScreenshots(ask, 'td/1');
  const valid = shots.filter((shot) => shot.hasFetchableImage);
  assert.equal(valid.length, 2);
  assert.equal(valid[0].imageUrl, '/api/v1/tasks/td%2F1/images/decision-2026-12-18T01:00:00Z');
  assert.equal(valid[1].imageUrl, '/api/v1/todos/td%2F1/images/decision-2026-12-18T02:00:00Z');
  assert.equal(shots.find((shot) => shot.imageUrl === '/api/v1/tasks/other/images/decision-1'), undefined);

  const requestedRoutes = [];
  const feed = await openTestFeed({
    async call() { return { items: [], todos: [], task_cards: [], plans: {} }; },
    transport: { async requestBytes(route) { requestedRoutes.push(route); return { data: new ArrayBuffer(4) }; } }
  });
  const url = '/api/v1/tasks/td-1/images/decision-2026-12-18T03:00:00Z';
  const bytes = await feed.fetchDecisionVisualImageBytes('td-1', url);
  assert.equal(bytes?.byteLength, 4);
  assert.equal(requestedRoutes[0], url + '?manager=work');
  // Traversal / foreign id still rejected on the tasks prefix.
  assert.equal(await feed.fetchDecisionVisualImageBytes('td-1', '/api/v1/tasks/td-1/images/../secret'), undefined);
  assert.equal(await feed.fetchDecisionVisualImageBytes('td-1', '/api/v1/tasks/other/images/decision-1'), undefined);
});
