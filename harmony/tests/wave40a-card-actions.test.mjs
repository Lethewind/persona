import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

import {
  classifyRecordedDelivery,
  declaredCardActions,
  foldCardText,
  isRecordedRefusalError,
  outwardPlainText,
  outwardPlace,
  outwardSafeMarkdown,
  projectFixtureCase,
  resolveAgentCardActions,
  resolveBlockedDecisionRound,
  resolveDecisionCardActions,
  resolveQuestionHeading,
  resolveReplyDraftCardActions,
  resolveWriteBackCardActions,
  sessionReviewReportDisplayText
} from '../entry/src/main/ets/core/CardActions.ts';

const testDir = new URL('.', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const resRoot = new URL('../entry/src/main/resources/', testDir);
const repoRoot = new URL('../../', testDir);

registerHooks({
  resolve(specifier, context, next) {
    if (
      context.parentURL?.endsWith('.ets') &&
      [
        '../core/ChatDiagnostics',
        '../core/OutboundSenders',
        '../core/DriverDescriptor',
        '../core/TransportPolicy',
        '../core/SurfaceStream', '../core/DecisionEvidenceState',
        '../core/ViewExpr',
        '../core/FeedTailProtocol', '../core/ExecutionPermission'
      ].includes(specifier)
    ) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function readEts(relPath) {
  return readFileSync(new URL(relPath, etsRoot), 'utf8');
}

function readJson(url) {
  return JSON.parse(readFileSync(url, 'utf8'));
}

function toWireCard(projected) {
  const actions = projected.actions.map((a) => (a.disabled ? { key: a.key, disabled: true } : { key: a.key }));
  return {
    ...(projected.cardClass ? { card_class: projected.cardClass } : {}),
    actions
  };
}

test('spec/fixtures/card-actions/cases.json: all 32 cases match hub-declared card projection', () => {
  const fixture = readJson(new URL('spec/fixtures/card-actions/cases.json', repoRoot));
  assert.equal(fixture.cases.length, 32, 'expected 32 card-actions cases');

  for (const c of fixture.cases) {
    const projected = projectFixtureCase({
      shape: c.input.shape,
      facts: c.input.facts,
      expired: c.input.expired === true,
      interaction: c.input.interaction,
      inTray: true,
      canApprove: true,
      localOnly: false
    });

    const expected = c.expected || {};
    if (!expected.card_class && (!expected.actions || expected.actions.length === 0)) {
      assert.equal(projected.cardClass, undefined, `${c.name}: expected no card_class`);
      assert.deepEqual(projected.actions, [], `${c.name}: expected empty actions`);
    } else {
      assert.equal(projected.cardClass, expected.card_class, `${c.name}: card_class mismatch`);
      assert.deepEqual(
        toWireCard(projected).actions,
        expected.actions || [],
        `${c.name}: actions mismatch`
      );
    }
  }
});

test('spec/fixtures/inbox-offers/suggestions.json: all 8 cases resolve offers.actions & write-back contract', () => {
  const fixture = readJson(new URL('spec/fixtures/inbox-offers/suggestions.json', repoRoot));
  assert.equal(fixture.cases.length, 8, 'expected 8 inbox-offers cases');

  for (const c of fixture.cases) {
    const input = c.input || {};
    const expectedActions = c.expected?.offers?.actions || [];

    const legacyInferred = resolveWriteBackCardActions({
      kind: input.kind,
      handback: input.handback
    });
    assert.equal(legacyInferred.canConfirm, expectedActions.includes('confirm'), `${c.name}: confirm mismatch`);
    assert.equal(legacyInferred.canEdit, expectedActions.includes('edit'), `${c.name}: edit mismatch`);
    assert.equal(legacyInferred.canReject, expectedActions.includes('reject'), `${c.name}: reject mismatch`);
    assert.equal(legacyInferred.canInstruct, expectedActions.includes('instruct'), `${c.name}: instruct mismatch`);
    assert.equal(!!legacyInferred.later, expectedActions.includes('later'), `${c.name}: later mismatch`);

    const hubDeclaredOffers = resolveWriteBackCardActions({
      card: { card_class: 'confirm_send', actions: [] },
      offers: c.expected?.offers,
      kind: input.kind,
      handback: input.handback
    });
    assert.equal(hubDeclaredOffers.canEdit, expectedActions.includes('edit'), `${c.name}: declared offers edit mismatch`);
    assert.equal(hubDeclaredOffers.later, undefined, `${c.name}: explicit empty card.actions hides Put It Aside later`);

    const declaredPutAside = resolveWriteBackCardActions({
      card: { card_class: 'confirm_send', actions: [{ key: 'later' }, { key: 'dismiss' }] },
      offers: c.expected?.offers,
      kind: input.kind,
      handback: input.handback
    });
    assert.equal(declaredPutAside.later?.disabled, false);
    assert.equal(declaredPutAside.dismiss?.disabled, false);
  }
});

test('CardActions enforces context, device, blocked round, and legacy fallback rules', () => {
  // 1. Task decision later & dismiss appear ONLY inside Needs You tray
  const declaredDecision = {
    card_class: 'answer',
    actions: [{ key: 'later' }, { key: 'dismiss', disabled: true }, { key: 'ask_in_main' }, { key: 'write_other' }]
  };
  const outsideTray = resolveDecisionCardActions({
    card: declaredDecision,
    inTray: false,
    hasOptions: true,
    hasDecisionReview: false,
    canApprove: true
  });
  assert.equal(outsideTray.later, undefined, 'later must be omitted outside Needs You tray');
  assert.equal(outsideTray.dismiss, undefined, 'dismiss must be omitted outside Needs You tray');
  assert.equal(outsideTray.askInMain?.disabled, false);
  assert.equal(outsideTray.writeOther?.disabled, false);

  const insideTray = resolveDecisionCardActions({
    card: declaredDecision,
    inTray: true,
    hasOptions: true,
    hasDecisionReview: false,
    canApprove: true
  });
  assert.equal(insideTray.later?.disabled, false);
  assert.equal(insideTray.dismiss?.disabled, true, 'dismiss.disabled must stay disabled cleanly');

  // 2. Recorded blocked decision round shows chosen resend + dismiss handoff only
  const blockedInfo = resolveBlockedDecisionRound('blocked', 'Proceed with staging');
  assert.equal(blockedInfo.blocked, true);
  assert.equal(blockedInfo.chosen, 'Proceed with staging');
  const blockedActions = resolveDecisionCardActions({
    card: declaredDecision,
    inTray: true,
    hasOptions: true,
    hasDecisionReview: true,
    canApprove: true,
    delivery: 'blocked',
    chosen: 'Proceed with staging'
  });
  assert.equal(blockedActions.isBlockedRound, true);
  assert.equal(blockedActions.dismiss?.disabled, false);
  assert.equal(blockedActions.askInMain, undefined);
  assert.equal(blockedActions.writeOther, undefined);

  // 3. Agent interactions: persona_triage omits write_other when !canApprove; ask_user never offers hand_back
  const triageReadOnly = resolveAgentCardActions({
    card: { card_class: 'answer', actions: [{ key: 'skip' }, { key: 'write_other' }, { key: 'hand_back' }] },
    kind: 'question',
    toolName: 'mcp__persona__triage',
    canCancel: true,
    canApprove: false
  });
  assert.equal(triageReadOnly.writeOther, undefined);
  assert.equal(triageReadOnly.skip?.disabled, false);
  assert.equal(triageReadOnly.handBack?.disabled, false);

  const askUserLegacy = resolveAgentCardActions({
    kind: 'question',
    toolName: 'mcp__persona__ask_user',
    canCancel: true,
    canHandBackLegacy: true,
    canApprove: true
  });
  assert.equal(askUserLegacy.handBack, undefined, 'ask_user must never offer hand_back');

  const toolLoopLegacy = resolveAgentCardActions({
    kind: 'question',
    toolName: 'persona_tool_loop',
    canCancel: true,
    canApprove: true
  });
  assert.equal(toolLoopLegacy.skip?.disabled, false);
  assert.equal(toolLoopLegacy.writeOther, undefined);

  const cmdWithHandBack = resolveAgentCardActions({
    kind: 'permission',
    toolName: 'command_input',
    canApprove: true
  });
  assert.equal(cmdWithHandBack.handBack?.disabled, false);

  const cmdNoHandBack = resolveAgentCardActions({
    kind: 'permission',
    toolName: 'command_input',
    noHandBack: true,
    canApprove: true
  });
  assert.equal(cmdNoHandBack.handBack, undefined);

  // 4. Reply draft Put It Aside actions & forward-tolerance for unknown keys/classes
  const replyActions = resolveReplyDraftCardActions({
    card: { card_class: 'future_class', actions: [{ key: 'later' }, { key: 'unknown_future' }, { key: 'dismiss' }] }
  });
  assert.equal(replyActions.later?.disabled, false);
  assert.equal(replyActions.dismiss?.disabled, false);
  assert.equal(declaredCardActions({ card_class: 'future_class', actions: [{ key: 'unknown' }] })?.cardClass, undefined);

  // 5. Recorded delivery classification & 423 refusal detection
  assert.equal(classifyRecordedDelivery('pending'), 'pending');
  assert.equal(classifyRecordedDelivery('none'), 'recorded');
  assert.equal(classifyRecordedDelivery(''), 'accepted');
  assert.equal(isRecordedRefusalError(423, 'delivery_refused', true, 'none'), true);
  assert.equal(isRecordedRefusalError(409, 'decision_changed', true, 'none'), true);
  assert.equal(isRecordedRefusalError(409, 'answer_recorded', true, 'none'), false);
  assert.equal(isRecordedRefusalError(423, 'delivery_refused', false, 'none'), false);
});

test('Claude Has a Question heading, Outward-Safe Markdown, and D4 Card Folding match specs', () => {
  assert.deepEqual(
    resolveQuestionHeading({ kind: 'question', toolName: 'AskUserQuestion', agent: 'claude' }),
    { isClaude: true, isPersona: false, agentDisplay: 'Claude' }
  );
  assert.deepEqual(
    resolveQuestionHeading({ kind: 'question', toolName: 'AskUserQuestion', agent: '' }),
    { isClaude: true, isPersona: false, agentDisplay: 'Claude' }
  );
  assert.deepEqual(
    resolveQuestionHeading({ kind: 'question', toolName: 'mcp__persona__ask_user', agent: 'claude' }),
    { isClaude: false, isPersona: true, agentDisplay: 'Persona' }
  );
  assert.deepEqual(
    resolveQuestionHeading({ kind: 'question', toolName: 'persona_triage', agent: 'codex' }),
    { isClaude: false, isPersona: true, agentDisplay: 'Persona' }
  );
  assert.deepEqual(
    resolveQuestionHeading({ kind: 'question', toolName: 'AskUserQuestion', agent: 'codex' }),
    { isClaude: false, isPersona: false, agentDisplay: 'Codex' }
  );

  // Outward place & Markdown
  assert.equal(outwardPlace('https://docs.example.com:8443/path?x=1'), 'docs.example.com:8443');
  const rendered = outwardSafeMarkdown(
    [
      'See [spec](https://spec.example.com/a) or https://plain.example.com',
      '![Diagram](https://img.example.com/chart.png)',
      '[ref]: https://hidden.example.com/pic.jpg',
      'Raw <script>alert(1)</script> vs inline `<tag>`',
      '```html',
      '<div>preserved</div>',
      '```'
    ].join('\n')
  );
  assert.match(rendered, /\[spec\]\(https:\/\/spec\.example\.com\/a\) \(spec\.example\.com\)/);
  assert.match(rendered, /\[Picture: img\.example\.com · Diagram\]\(https:\/\/img\.example\.com\/chart\.png\)/);
  assert.equal(/!\[Diagram\]/.test(rendered), false, 'external images must never auto-load');
  assert.match(rendered, /^\\\[ref\]: https:\/\/hidden\.example\.com/m);
  assert.match(rendered, /Raw \\<script>alert\(1\)\\<\/script> vs inline `<tag>`/);
  assert.match(rendered, /<div>preserved<\/div>/, 'fenced code block stays untouched');

  // D4 folding
  const sixLines = ['L1', 'L2', 'L3', 'L4', 'L5', 'L6'].join('\n');
  const topFold = foldCardText(sixLines, { maxLines: 4 });
  assert.equal(topFold.truncated, true);
  assert.equal(topFold.text, 'L1\nL2\nL3\nL4');
  const tailFold = foldCardText(sixLines, { maxLines: 3, fromTail: true });
  assert.equal(tailFold.truncated, true);
  assert.equal(tailFold.text, 'L4\nL5\nL6');
});

test('AssistantFeedModel handles put-aside, recorded pending/refused decision rounds, inline return, and Mark Done', async () => {
  const requests = [];
  const repository = {
    call: async (path, method, body) => {
      requests.push({ method, path, body });
      if (path.includes('/accept')) {
        return { recorded: true, delivered: 'pending' };
      }
      if (path.includes('/answer')) {
        if (body.text === 'trigger_423') {
          const err = new Error('Delivery refused');
          err.status = 423;
          err.code = 'delivery_refused';
          err.rawBody = JSON.stringify({ code: 'delivery_refused', recorded: true, delivered: 'none' });
          throw err;
        }
        if (body.text === 'trigger_502') {
          const err = new Error('Uncertain delivery');
          err.status = 502;
          err.code = 'send_in_doubt';
          err.rawBody = JSON.stringify({ code: 'send_in_doubt' });
          throw err;
        }
        return { recorded: true, delivered: 'pending' };
      }
      if (path.includes('/api/v1/assistant/conversations/') && path.split('?')[0].endsWith('/route')) {
        if (body.text === 'trigger_stale') {
          const err = new Error('Stale');
          err.status = 409;
          err.code = 'revision_stale';
          err.rawBody = JSON.stringify({ code: 'revision_stale' });
          throw err;
        }
        return { delivery: 'pending' };
      }
      if (path.includes('/criteria/review')) {
        // The retired per-criterion route must never be called by the client anymore.
        throw new Error('criteria/review must not be called');
      }
      if (path.includes('/api/v1/assistant/feed') || path.includes('/api/v1/todos')) {
        return { items: [], todos: [], task_cards: [], plans: {} };
      }
      return { ok: true };
    }
  };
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

  // 1. Put aside Later & restore
  feed.putDecisionAsideLater('todo-1', 'ask-1');
  assert.equal(feed.isDecisionPutAside('todo-1', 'ask-1'), true);
  feed.restoreDecisionAsideLater('todo-1', 'ask-1');
  assert.equal(feed.isDecisionPutAside('todo-1', 'ask-1'), false);

  feed.putWriteBackAsideLater('msg-1');
  assert.equal(feed.isWriteBackAside('msg-1'), true);
  feed.restoreWriteBackAsideLater('msg-1');
  assert.equal(feed.isWriteBackAside('msg-1'), false);

  // 2. Recorded pending on decision option answer
  const roundKey = feed.decisionRoundKey('todo-1', 'ask-1');
  assert.equal(feed.armDecisionOption(roundKey, 0), false);
  assert.equal(feed.armDecisionOption(roundKey, 0), true);
  const answered = await feed.answerTodoDecision('todo-1', 'ask-1', 'Approve');
  assert.equal(answered, true);
  assert.equal(feed.decisionOutcome(roundKey), 'pending');

  // 3. Inline reply 423 refusal keeps draft open with error key
  feed.openDecisionReply(roundKey);
  feed.setDecisionReplyDraft(roundKey, 'trigger_423');
  const refusedOutcome = await feed.sendTodoDecisionWords('todo-1', 'ask-1', 'decide_yourself', 'conv-1', 'trigger_423');
  assert.equal(refusedOutcome, false);
  assert.equal(feed.decisionReplyError(roundKey), 'card_action_recorded_refused');
  assert.equal(feed.decisionReplyDraft(roundKey), 'trigger_423');

  // 4. Inline Verify Return: whole-task round return only; a 409 settles as already, success records pending.
  const retKey = feed.verifyReturnKey('todo-2', 'ask-2');
  feed.openVerifyReturn(retKey);
  feed.setVerifyReturnDraft(retKey, 'trigger_stale');
  const staleRes = await feed.submitVerifyReturn('todo-2', 'ask-2', 'conv-1', 'trigger_stale');
  assert.equal(staleRes, false);
  assert.equal(feed.verifyReturnState(retKey), 'already');
  assert.equal(feed.verifyReturnDraft(retKey), '');

  feed.setVerifyReturnDraft(retKey, 'Needs unit tests');
  const retRes = await feed.submitVerifyReturn('todo-2', 'ask-2', 'conv-1', 'Needs unit tests');
  assert.equal(retRes, true);
  assert.equal(feed.verifyReturnState(retKey), 'pending');
  // The return always targets the conversation route with the round; the retired criterion route is absent.
  const returnRequests = requests.filter((r) => r.method === 'POST' && r.path.split('?')[0].endsWith('/conversations/conv-1/route'));
  assert.equal(returnRequests.length, 2, 'the stale attempt and the successful return both use the round route');
  assert.deepEqual(returnRequests.at(-1).body, { todo_id: 'todo-2', text: 'Needs unit tests', asked_at: 'ask-2', verification: true });
  assert.equal(requests.some((r) => r.path.includes('/criteria/review')), false);

  // 5. Mark Done & undo from tray
  const okDone = await feed.setTodoDoneFromTray('todo-3', true);
  assert.equal(okDone, true);
  const patchReq = requests.find((r) => r.method === 'PATCH' && (r.path.includes('/api/v1/tasks/todo-3') || r.path.includes('/api/v1/todos/todo-3')));
  assert.ok(patchReq, 'expected PATCH /api/v1/tasks/todo-3');
  assert.deepEqual(patchReq.body, { done: true });

  // 6. Tray VerifyDrawerSheet Pass fallback & 502 unsure + refreshDecisionReplyStatus
  const passOk = await feed.answerTodoDecision('todo-verify-1', 'ask-v1', '');
  assert.equal(passOk, true);
  const acceptPassReq = requests.find((r) => r.method === 'POST' && (r.path.includes('/api/v1/tasks/todo-verify-1/accept') || r.path.includes('/api/v1/todos/todo-verify-1/accept')));
  assert.ok(acceptPassReq, 'expected POST /api/v1/todos/todo-verify-1/accept');
  assert.deepEqual(acceptPassReq.body, { asked_at: 'ask-v1', option: '' });
  assert.equal(feed.decisionOutcome(feed.decisionRoundKey('todo-verify-1', 'ask-v1')), 'pending');

  const unsureKey = feed.decisionRoundKey('todo-4', 'ask-4');
  feed.openDecisionReply(unsureKey);
  feed.setDecisionReplyDraft(unsureKey, 'trigger_502');
  const unsureOk = await feed.sendTodoDecisionWords('todo-4', 'ask-4', 'ask-id-4', 'conv-1', 'trigger_502');
  assert.equal(unsureOk, false);
  assert.equal(feed.decisionReplyState(unsureKey), 'unsure');
  assert.equal(feed.decisionReplyDraft(unsureKey), 'trigger_502');
  const askEndpointReq = requests.find((r) => r.method === 'POST' && (r.path.includes('/api/v1/tasks/todo-4/asks/ask-id-4/answer') || r.path.includes('/api/v1/todos/todo-4/asks/ask-id-4/answer')));
  assert.ok(askEndpointReq, 'expected real askId routed through /asks/{askId}/answer');
  await feed.refreshDecisionReplyStatus(unsureKey);
  assert.equal(feed.decisionReplyState(unsureKey), 'unsure', 'an empty directory cannot settle this round');
});

test('wave40_card_actions.json has 4-locale parity and zero duplicate or colliding keys', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = [];
  for (const locale of locales) {
    const data = readJson(new URL(`${locale}/element/wave40_card_actions.json`, resRoot));
    const names = data.string.map((entry) => entry.name);
    assert.equal(new Set(names).size, names.length, `${locale}: duplicate key in wave40_card_actions.json`);
    for (const entry of data.string) {
      assert.ok(entry.value && entry.value.trim().length > 0, `${locale}:${entry.name} empty value`);
    }
    keySets.push({ locale, set: new Set(names) });
  }
  const baseKeys = [...keySets[0].set].sort();
  for (const { locale, set } of keySets.slice(1)) {
    assert.deepEqual([...set].sort(), baseKeys, `${locale} keys diverge from base`);
  }

  // Zero cross-file key collisions in base/element/
  const baseDir = new URL('base/element/', resRoot);
  const seen = new Map();
  for (const name of readdirSync(baseDir)) {
    if (!name.endsWith('.json')) continue;
    const obj = readJson(new URL(name, baseDir));
    for (const entry of obj.string || []) {
      const prev = seen.get(entry.name);
      assert.equal(prev, undefined, `String key collision on ${entry.name}: ${prev} vs ${name}`);
      seen.set(entry.name, name);
    }
  }
});

test('UI source guards: zero hex literals, zero JSON.stringify ForEach keys, D4 fold & non-tray contracts', async () => {
  const ownedCode = [
    'core/CardActions.ts',
    'components/CardDetailsSheet.ets',
    'models/InteractionDecision.ets',
    'components/InteractionDecisionForm.ets',
    'components/AgentPendingCards.ets',
    'components/AssistantCards.ets',
    'components/AssistantApprovalCard.ets',
    'components/AssistantPlanCard.ets',
    'components/AssistantTrayPanel.ets',
    'components/AssistantTaskBoard.ets',
    'components/AssistantBriefCard.ets',
    'models/AssistantFeed.ets',
    'models/AssistantFeedActions.ets',
    'models/AssistantPlanController.ets',
    'models/AssistantTodoController.ets',
    'components/ShellNeedsYou.ets',
    'components/VerifyDrawerSheet.ets'
  ];

  for (const rel of ownedCode) {
    const raw = readEts(rel);
    const stripped = raw.replace(/\/\/[^\n]*/g, '').replace(/\/\*[\s\S]*?\*\//g, '');
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(stripped), false, `${rel} contains hardcoded hex literal`);
  }

  const uiComponents = ownedCode.filter((p) => p.endsWith('.ets') && p.startsWith('components/'));
  for (const rel of uiComponents) {
    const src = readEts(rel);
    for (const m of src.matchAll(/\bForEach\s*\(/g)) {
      let depth = 1;
      let i = m.index + m[0].length;
      while (i < src.length && depth > 0) {
        if (src[i] === '(') depth++;
        else if (src[i] === ')') depth--;
        i++;
      }
      const forEachCall = src.slice(m.index, i);
      assert.equal(/JSON\.stringify/.test(forEachCall), false, `${rel} uses JSON.stringify in ForEach`);
    }
  }

  const { InteractionDecisionForm } = (() => ({ InteractionDecisionForm: undefined }))();
  void InteractionDecisionForm;
  const { interactionAgentCardActions, interactionHasDeclaredAction, interactionResolution } = await import(
    '../entry/src/main/ets/models/InteractionDecision.ets'
  );
  const { Decision } = await import('../entry/src/main/ets/models/Wire.ets');

  const makeDecision = (id, kind, prompt, payload) => {
    const d = new Decision();
    d.id = id;
    d.kind = kind;
    d.prompt = prompt;
    d.status = 'open';
    d.raw = JSON.stringify(payload);
    return d;
  };

  // Verify interactionAgentCardActions MCP tool suffixes + declared skip execution
  const loopDec = makeDecision('loop-1', 'question', 'Loop', {
    kind: 'question',
    tool_name: 'mcp__persona__tool_loop',
    can_cancel: false,
    card: { card_class: 'answer', actions: [{ key: 'skip' }] },
    questions: [{ question: 'Continue?', options: [{ label: 'Yes' }, { label: 'No' }] }]
  });
  const loopActs = interactionAgentCardActions(loopDec, false, true);
  assert.equal(loopActs.skip?.disabled, false);
  assert.equal(loopActs.writeOther, undefined, 'mcp__persona__tool_loop omits write_other');
  assert.equal(interactionHasDeclaredAction(loopDec, 'skip'), true);
  assert.deepEqual(interactionResolution(loopDec, 'cancel', {}), { cancel: true });

  const triageDec = makeDecision('triage-1', 'question', 'Triage', {
    kind: 'question',
    tool_name: 'mcp__persona__triage',
    card: { card_class: 'answer', actions: [{ key: 'write_other' }] },
    questions: [{ question: 'Pick?', options: [{ label: 'A' }, { label: 'B' }] }]
  });
  assert.equal(interactionAgentCardActions(triageDec, false, false).writeOther, undefined, 'mcp__persona__triage omits write_other when !canApprove');

  // outwardPlainText renders readable hosts/pictures without Markdown escapes or raw [label](url)
  const plainOutward = outwardPlainText(
    'Check [docs](https://docs.example.com/guide) ![shot](https://img.example.com/a.png) and <code>'
  );
  assert.equal(
    plainOutward,
    'Check docs (docs.example.com) Picture: img.example.com · shot and <code>'
  );
  assert.equal(/\\</.test(plainOutward), false, 'plain text must not add Markdown backslash escapes');
  assert.equal(/\[docs\]\(/.test(plainOutward), false, 'plain text must not show Markdown link syntax');

  // session_review fold regression: collapsed -> 6 lines max; expanded -> full text
  const nineLineReport = ['R1', 'R2', 'R3', 'R4', 'R5', 'R6', 'R7', 'R8', 'R9'].join('\n');
  assert.equal(sessionReviewReportDisplayText(nineLineReport, false), 'R1\nR2\nR3\nR4\nR5\nR6');
  assert.equal(sessionReviewReportDisplayText(nineLineReport, true), nineLineReport);

  // Verify CardActions.ts avoids both importing .ets from .ts (ArkTS rule) and redeclaring CardActionsWire types
  const cardActionsSrc = readEts('core/CardActions.ts');
  assert.doesNotMatch(cardActionsSrc, /from '\.\.\/models\/CardActionsWire'/);
  assert.doesNotMatch(
    cardActionsSrc,
    /\b(?:export\s+)?(?:type|interface|class|enum)\s+(?:PendingCard|PendingCardAction|PendingCardActionKey|PendingCardClass)\b/
  );
  const { PENDING_CARD_CLASSES, PENDING_CARD_ACTION_KEYS } = await import('../entry/src/main/ets/models/CardActionsWire.ets');
  const roundTripDeclared = declaredCardActions({
    card_class: PENDING_CARD_CLASSES[0],
    actions: PENDING_CARD_ACTION_KEYS.map((key) => ({ key }))
  });
  assert.equal(roundTripDeclared?.cardClass, PENDING_CARD_CLASSES[0]);
  assert.equal(roundTripDeclared?.actions.length, PENDING_CARD_ACTION_KEYS.length);

  const formSrc = readEts('components/InteractionDecisionForm.ets');
  assert.match(formSrc, /card_action_claude_question/);
  assert.match(formSrc, /interactionAgentCardActions\(/);
  assert.match(formSrc, /CardDetailsSheet\(/);
  assert.match(formSrc, /foldCardText\(/);
  assert.match(formSrc, /outwardSafeMarkdown\(/);
  assert.match(formSrc, /renderOutwardPlain\(/);
  assert.match(formSrc, /sessionReviewReportDisplayText\(interactionReviewReport\(this\.request\), this\.isReviewReportExpanded\(\), 6\)/);
  assert.match(formSrc, /const shown = this\.displayText\(this\.body\);/);
  assert.match(formSrc, /id\('interaction\.task\.skip'\)/);
  assert.match(formSrc, /responseRegion\(ButtonStyles\.barTouchRegion\(this\.headerControlSide\(\)\)\)/);
  assert.match(formSrc, /enterTextInput\(\)/);
  assert.match(formSrc, /viewId:\s*'interaction\.session_review\.details'/);
  assert.doesNotMatch(
    formSrc.slice(formSrc.indexOf('@Builder dockPanel()'), formSrc.indexOf('private inlineSpace()')),
    /\bScroll\(/
  );

  const pendingCardsSrc = readEts('components/AgentPendingCards.ets');
  assert.match(pendingCardsSrc, /agentCard:\s*true/);
  assert.doesNotMatch(pendingCardsSrc, /@Param\s+inTray/);
  assert.doesNotMatch(pendingCardsSrc, /putDecisionAsideLater|dismissTodoDecision/);

  const cardsSrc = readEts('components/AssistantCards.ets') + '\n' + readEts('components/AssistantTrayPanel.ets');
  assert.match(cardsSrc, /card_action_all_tasks/);
  assert.match(cardsSrc, /card_action_put_it_aside/);
  assert.match(cardsSrc, /card_action_answer_another_way/);
  assert.match(cardsSrc, /card_action_reply_unsure/);
  assert.match(cardsSrc, /action-tray\.mark-done/);
  assert.match(cardsSrc, /todoIsDecisionInteractive\(/);
  assert.match(cardsSrc, /DisclosureChevron\(/);
  assert.match(cardsSrc, /entry\.status !== 'failed'/);
  assert.match(cardsSrc, /openTrayVerifySheet\(todo:/);
  assert.match(cardsSrc, /Wire\.text\(item, 'kind'\) !== 'brief'/);
  assert.match(cardsSrc, /this\.boardOpen = true/);
  assert.match(cardsSrc, /this\.model\.updateDraft\(/);
  assert.match(cardsSrc, /trayVerifyDrawerOpen = false/);
  assert.match(cardsSrc, /setWaveTrayInputFocus/);
  assert.match(cardsSrc, /Wire\.text\(this\.item!,'kind'\)==='today'/);
  assert.doesNotMatch(cardsSrc, /persona:\/\/compose\?text=/);
  const approval = readEts('components/AssistantApprovalCard.ets');
  assert.doesNotMatch(approval, /persona:\/\/compose\?text=/);
  const navigation = approval.match(/^  @Builder decisionNavigation\(\) \{[^]*?^  }/m)?.[0];
  assert.ok(navigation, 'missing decision navigation builder');
  assert.doesNotMatch(navigation, /Circle\(/);

  const briefSrc = readEts('components/AssistantBriefCard.ets');
  assert.match(briefSrc, /card_action_today_title/);
  assert.match(briefSrc, /card_action_today_prepare/);
  assert.match(briefSrc, /card_action_today_go_through/);
  assert.doesNotMatch(briefSrc, /persona:\/\/routines/);
  assert.doesNotMatch(briefSrc, /session_brief_empty/);

  const verifySrc = readEts('components/VerifyDrawerSheet.ets');
  assert.match(verifySrc, /verify\.drawer\.return\.submit/);
  assert.match(verifySrc, /verify\.drawer\.pass/);
  assert.match(verifySrc, /hasLiveBriefRoute\(\)/);
  assert.match(verifySrc, /card_action_verify_stale/);
  assert.match(verifySrc, /enterTextInput\(\)/);
});

test('outwardPlace strips userinfo, outwardSafeMarkdown rewrites balanced-paren URLs and quoted ref defs, and outwardPlainText preserves inline code spans', () => {
  // 1. outwardPlace must expose the real host and strip userinfo credentials
  assert.equal(outwardPlace('https://trusted.example@evil.example/login'), 'evil.example');
  assert.equal(outwardPlace('https://user:secret@docs.example.com:8443/path'), 'docs.example.com:8443');
  assert.equal(outwardPlace('https://docs.example.com:443/path'), 'docs.example.com');
  assert.equal(outwardPlace('http://docs.example.com:80/path'), 'docs.example.com');

  // 2. Balanced-parentheses URLs in Markdown images & links must be rewritten (no live auto-loading image bypass)
  const md = outwardSafeMarkdown(
    [
      '![Diagram](https://img.example.com/chart_(1).png)',
      'See [Wiki](https://en.wikipedia.org/wiki/Markdown_(markup)) and [Angle](<https://docs.example.com/a_(b)>)',
      '> [ref]: https://hidden.example.com/pic.jpg'
    ].join('\n')
  );
  assert.equal(/!\[Diagram\]/.test(md), false, 'image URL with balanced parens must not stay as auto-loading Markdown image');
  assert.match(md, /\[Picture: img\.example\.com · Diagram\]\(https:\/\/img\.example\.com\/chart_\(1\)\.png\)/);
  assert.match(md, /\[Wiki\]\(https:\/\/en\.wikipedia\.org\/wiki\/Markdown_\(markup\)\) \(en\.wikipedia\.org\)/);
  assert.match(md, /\[Angle\]\(https:\/\/docs\.example\.com\/a_\(b\)\) \(docs\.example\.com\)/);
  assert.match(md, /^> \\\[ref\]: https:\/\/hidden\.example\.com\/pic\.jpg$/m);

  // 3. outwardPlainText handles balanced-paren URLs and preserves inline backtick code spans
  const plain = outwardPlainText(
    'See [Wiki](https://en.wikipedia.org/wiki/Markdown_(markup)), ![Chart](https://img.example.com/chart_(1).png), and run `echo [docs](https://docs.example.com/a)`'
  );
  assert.equal(
    plain,
    'See Wiki (en.wikipedia.org), Picture: img.example.com · Chart, and run `echo [docs](https://docs.example.com/a)`'
  );
});
