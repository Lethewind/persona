import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/core/') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ts') ? specifier : specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
  }
});

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function readJsonList(locale, file) {
  return JSON.parse(readFileSync(resolve(resRoot, locale, 'element', file), 'utf8')).string;
}

const withdrawnMod = await import('../entry/src/main/ets/core/WithdrawnMessages.ts');
const cardReplyMod = await import('../entry/src/main/ets/core/CardReplyPlace.ts');
const sentQuotesMod = await import('../entry/src/main/ets/core/SentQuotes.ts');
const sideReqMod = await import('../entry/src/main/ets/core/SideRequest.ts');
const rewindMod = await import('../entry/src/main/ets/core/RewindEdit.ts');
const fallbackMod = await import('../entry/src/main/ets/core/ModelFallback.ts');
const timeRuleMod = await import('../entry/src/main/ets/core/TimeRule.ts');
const markdownMod = await import('../entry/src/main/ets/core/Markdown.ts');
const agentPreviewMod = await import('../entry/src/main/ets/core/AgentRowPreview.ts');
const bubbleFoldMod = await import('../entry/src/main/ets/core/BubbleFold.ts');
const compatMod = await import('../entry/src/main/ets/models/Compatibility.ets');

test('1. WithdrawnMessages filters withdrawn items, settles IDs, restores newest own send once, and excludes edit-last', () => {
  const items = [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Earlier' },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Done' },
    { id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'Interrupted prompt', client_msg_id: 'MSG-2', withdrawn: true },
    { id: 'u2#1', seq: 4, role: 'user', kind: 'image', text: '', client_msg_id: 'MSG-2', withdrawn: true }
  ];
  assert.equal(withdrawnMod.isWithdrawnItem(items[2]), true);
  assert.equal(withdrawnMod.isWithdrawnItem(items[0]), false);
  const visible = withdrawnMod.filterWithdrawnItems(items);
  assert.deepEqual(visible.map((i) => i.id), ['u1#0', 'a1#0']);
  assert.deepEqual(withdrawnMod.withdrawnClientMsgIds(items), ['MSG-2']);
  assert.equal(withdrawnMod.withdrawnClientMsgIdSet(items).has('msg-2'), true);

  // Edit-last & rewind eligibility exclude withdrawn messages and injected messages
  const editable = withdrawnMod.filterEditableLastMessages([
    items[0],
    items[2],
    { id: 'u3#0', seq: 5, role: 'user', kind: 'text', text: 'Injected', injected: true },
    { id: 'u4#0', seq: 6, role: 'user', kind: 'text', text: 'From peer', from: 'agent-b' }
  ]);
  assert.deepEqual(editable.map((i) => i.id), ['u1#0']);

  const eligibleBase = {
    archived: false, assistant: false, agent: 'claude', sourceKind: '', sessionId: 's1', isSubagent: false,
    readOnly: false, guest: false, state: 'idle', starting: false, pendingInteractions: 0,
    hasQueuedMessages: false, hasPendingInput: false, switching: false, localSending: false, capabilities: null
  };
  const withdrawnElig = rewindMod.evaluateRewindEligibility('full', eligibleBase, {
    id: 'u2#0', role: 'user', kind: 'text', text: 'Interrupted prompt', hasImages: false, imageOnly: false,
    queued: false, wake: false, from: '', injected: false, sourceKind: '', beforeCompact: false, retiredSegment: false, withdrawn: true
  });
  assert.equal(withdrawnElig.showEditAction, false);
  assert.equal(withdrawnElig.canEditInPlace, false);

  // Newest check & single restore per client_msg_id
  assert.equal(withdrawnMod.isNewestWithdrawnMessage(items, 'msg-2', [], 1000), true);
  assert.equal(
    withdrawnMod.isNewestWithdrawnMessage(items.concat([{ id: 'u5#0', seq: 5, role: 'user', kind: 'text', text: 'Later' }]), 'msg-2', [], 1000),
    false
  );
  assert.equal(
    withdrawnMod.isNewestWithdrawnMessage(items, 'msg-2', [{ id: 'other-pending', createdAt: 2000 }], 1000),
    false
  );

  const book = new withdrawnMod.OwnSendsBook();
  book.noteSend('session:1', 'MSG-2', 'Interrupted prompt', 1, ['base64img'], '{"contexts":[]}', 1000);
  // Foreign withdrawn ID does not restore on this device
  assert.equal(book.claimNewestRestore('session:1', items, ['FOREIGN-ID']), undefined);
  const restored = book.claimNewestRestore('session:1', items, ['MSG-2']);
  assert.equal(restored?.text, 'Interrupted prompt');
  assert.equal(restored?.imageCount, 1);
  assert.deepEqual(restored?.images, ['base64img']);
  // Second claim (or after persist/reload) does NOT restore again
  assert.equal(book.claimNewestRestore('session:1', items, ['MSG-2']), undefined);
  const reloaded = new withdrawnMod.OwnSendsBook();
  reloaded.adoptJson(book.exportJson());
  assert.equal(reloaded.hasHandled('session:1', 'MSG-2'), true);
  assert.equal(reloaded.claimNewestRestore('session:1', items, ['MSG-2']), undefined);

  // Subsequent image-only user message blocks restoring an older withdrawn prompt
  const book2 = new withdrawnMod.OwnSendsBook();
  book2.noteSend('session:1', 'MSG-3', 'Earlier withdrawn prompt', 0, [], '', 1000);
  const withLaterImage = [
    { id: 'u3#0', seq: 10, role: 'user', kind: 'text', text: 'Earlier withdrawn prompt', client_msg_id: 'MSG-3', withdrawn: true },
    { id: 'u4#0', seq: 11, role: 'user', kind: 'image', text: '', client_msg_id: 'MSG-4' }
  ];
  assert.equal(withdrawnMod.isNewestWithdrawnMessage(withLaterImage, 'MSG-3', [], 1000), false);
  const peekedBlocked = book2.peekNewestRestore('session:1', withLaterImage, ['MSG-3']);
  assert.equal(peekedBlocked.candidate, undefined);

  // Reloaded photo-only send with empty text/context and no in-memory bytes must NOT fire an empty restore
  const photoBook = new withdrawnMod.OwnSendsBook();
  photoBook.noteSend('session:1', 'MSG-PHOTO', '', 2, ['img-b64-1', 'img-b64-2'], '', 2000);
  const reloadedPhoto = new withdrawnMod.OwnSendsBook();
  reloadedPhoto.adoptJson(photoBook.exportJson());
  const photoWithdrawn = [{ id: 'up#0', seq: 20, role: 'user', kind: 'image', text: '', client_msg_id: 'MSG-PHOTO', withdrawn: true }];
  const photoPeek = reloadedPhoto.peekNewestRestore('session:1', photoWithdrawn, ['MSG-PHOTO']);
  assert.equal(photoPeek.candidate, undefined);

  // Context/quote/forward/files prepared via withSourceContext must NOT leak <persona-context> XML or stand-ins into draft
  const standIns = [
    'See the context above.',
    'Forwarded messages:',
    'Please look at the image',
    'Please look at the attached files'
  ];
  const quoteContext = JSON.stringify({
    contexts: [{ kind: 'quote', title: 'Assistant', msg: 'm-q1', text: 'line 1\n<persona-context>nested</persona-context>' }]
  });
  const contextTypedPrepared = compatMod.withSourceContext('Explain why', quoteContext, ['persona_contracts_v1']);
  assert.equal(contextTypedPrepared.includes('<persona-context'), true);
  assert.equal(
    withdrawnMod.restorableTextForOwnSend(contextTypedPrepared, 'Explain why', quoteContext, '', 0, standIns),
    'Explain why'
  );

  // Context-only message (empty typed draft synthesized into stand-in note by prepareMessageText)
  const contextOnlyPrepared = compatMod.withSourceContext('See the context above.', quoteContext, ['persona_contracts_v1']);
  const contextOnlyOwnText = withdrawnMod.restorableTextForOwnSend(contextOnlyPrepared, '', quoteContext, '', 0, standIns);
  assert.equal(contextOnlyOwnText, '');
  const contextBook = new withdrawnMod.OwnSendsBook();
  contextBook.noteSend('session:1', 'MSG-CTX', contextOnlyOwnText, 0, [], quoteContext, 3000);
  const ctxWithdrawn = [{ id: 'uc#0', seq: 30, role: 'user', kind: 'text', text: contextOnlyPrepared, client_msg_id: 'MSG-CTX', withdrawn: true }];
  const ctxRestored = contextBook.claimNewestRestore('session:1', ctxWithdrawn, ['MSG-CTX'], [], undefined, standIns);
  assert.ok(ctxRestored);
  assert.equal(ctxRestored.text, '');
  assert.equal(ctxRestored.text.includes('<persona-context'), false);
  assert.equal(ctxRestored.context, quoteContext);

  // sendPrepared: inline image + empty draft + context -> empty draft, preserves image + context
  const imgCtxPrepared = compatMod.withSourceContext('Please look at the image', quoteContext, ['persona_contracts_v1']);
  assert.equal(
    withdrawnMod.restorableTextForOwnSend(imgCtxPrepared, '', quoteContext, '{"attachments":[{"id":"a1"}]}', 1, standIns),
    ''
  );
  // sendPrepared: uploaded file path + empty draft + context -> preserves file path while stripping XML & stand-in
  const fileCtxPrepared = compatMod.withSourceContext('Please look at the attached files', quoteContext, ['persona_contracts_v1']) + ' /host/report.pdf';
  assert.equal(
    withdrawnMod.restorableTextForOwnSend(fileCtxPrepared, '', quoteContext, '{"attachments":[{"id":"f1"}]}', 0, standIns),
    '/host/report.pdf'
  );
  // Literal stand-in words typed directly WITHOUT context/envelope are kept verbatim
  assert.equal(
    withdrawnMod.restorableTextForOwnSend('See the context above.', 'See the context above.', '', '', 0, standIns),
    'See the context above.'
  );
  // Defensive sanitizer strips raw <persona-context> + stand-in even if previously saved inside OwnSendsBook
  const legacyBook = new withdrawnMod.OwnSendsBook();
  legacyBook.noteSend('session:1', 'MSG-LEGACY', contextOnlyPrepared, 0, [], '', 3500);
  const legacyWithdrawn = [{ id: 'ul#0', seq: 35, role: 'user', kind: 'text', text: contextOnlyPrepared, client_msg_id: 'MSG-LEGACY', withdrawn: true }];
  const legacyPeek = legacyBook.peekNewestRestore('session:1', legacyWithdrawn, ['MSG-LEGACY'], [], undefined, standIns);
  assert.equal(legacyPeek.candidate, undefined);
});

test('2. CardReplyPlace parses strict trailing <persona-action> tags and computes attached vs receipt vs outbox bubble', () => {
  const raw = 'Picked morning\n\n<persona-action view="v_pref" action="submit&amp;save">{"values":{"slot":"09:00","note":"Quiet"}}</persona-action>\n';
  const parsed = cardReplyMod.parseAssistantActionSource(raw);
  assert.ok(parsed);
  assert.equal(parsed.text, 'Picked morning');
  assert.equal(parsed.viewId, 'v_pref');
  assert.equal(parsed.action, 'submit&save');
  assert.deepEqual(parsed.sortedValues, [
    { key: 'note', value: 'Quiet' },
    { key: 'slot', value: '09:00' }
  ]);
  assert.equal(parsed.summary, 'Quiet · 09:00');

  // Fenced code block examples and invalid payloads are rejected
  const fenced = '```xml\n<persona-action view="v1" action="go">{"values":{"k":"v"}}</persona-action>\n```';
  assert.equal(cardReplyMod.parseAssistantActionSource(fenced), null);
  assert.equal(cardReplyMod.parseAssistantActionSource('<persona-action view="v1">{"values":{}}</persona-action>'), null);
  assert.equal(cardReplyMod.parseAssistantActionSource('<persona-action view="v1" action="go">{invalid</persona-action>'), null);
  assert.equal(cardReplyMod.parseAssistantActionSource('<persona-action view="v1" action="go">{"values":{"n":123}}</persona-action>'), null);

  // Timeline placement: strict adjacency for feed cards & inline <persona-view> itemId/<n>, intervening lines force receipt
  const interveningPlan = cardReplyMod.placeCardReplies([
    { lineId: 'card-line-1', role: 'card', cardViewId: 'v_pref' },
    { lineId: 'assistant-intervene', role: 'assistant', messageId: 'a-gap', cardItemId: 'a-gap' },
    { lineId: 'msg-non-adj', role: 'user', messageId: 'm-gap', cardReply: parsed, inOutbox: false }
  ]);
  assert.equal(interveningPlan.hiddenUserIds.has('m-gap'), false);
  assert.equal(interveningPlan.receiptByMessageId.get('m-gap')?.targetLineId, 'card-line-1');

  const inlineParsed = cardReplyMod.parseAssistantActionSource(
    'Confirmed\n<persona-action view="item-inline/1" action="confirm">{"values":{"mode":"fast"}}</persona-action>'
  );
  assert.ok(inlineParsed);
  assert.equal(cardReplyMod.cardItemOf('item-inline/1'), 'item-inline');

  const plan = cardReplyMod.placeCardReplies([
    { lineId: 'card-line-1', role: 'card', cardViewId: 'v_pref' },
    { lineId: 'day-1', role: 'divider', isDayDivider: true },
    { lineId: 'msg-attached', role: 'user', messageId: 'm1', cardReply: parsed, inOutbox: false },
    { lineId: 'assistant-inline-line', role: 'assistant', messageId: 'a-inline', cardItemId: 'item-inline' },
    { lineId: 'msg-inline-attached', role: 'user', messageId: 'm-inline', cardReply: inlineParsed, inOutbox: false },
    {
      lineId: 'msg-receipt',
      role: 'user',
      messageId: 'm2',
      cardReply: cardReplyMod.parseAssistantActionSource('<persona-action view="v_missing" action="go">{"values":{"a":"Yes"}}</persona-action>'),
      inOutbox: false
    },
    { lineId: 'msg-outbox', role: 'user', messageId: 'm3', cardReply: parsed, inOutbox: true }
  ]);
  assert.equal(plan.hiddenUserIds.has('m1'), true);
  assert.equal(plan.attachedByCardLineId.get('card-line-1')?.length, 1);
  assert.equal(plan.hiddenUserIds.has('m-inline'), true);
  assert.equal(plan.attachedByCardLineId.get('assistant-inline-line')?.[0]?.viewId, 'item-inline/1');
  assert.equal(plan.receiptByMessageId.get('m2')?.parsed.summary, 'Yes');
  assert.equal(plan.outboxBadgeMessageIds.has('m3'), true);
  assert.equal(plan.hiddenUserIds.has('m3'), false);

  assert.equal(cardReplyMod.extractFeedViewId({ kind: 'view', body: { view: { id: 'v_42' } } }), 'v_42');
});

test('3. SentQuotes splits leading > quote blocks, supports quote-only, and counts only typed words for BubbleFold', () => {
  const quoted = '> Line one from reply\n> Line two\n\nMy concise typed answer.';
  const split = sentQuotesMod.splitSentQuotes(quoted);
  assert.equal(split.hasQuotes, true);
  assert.equal(split.onlyQuotes, false);
  assert.equal(split.quotes.length, 1);
  assert.equal(split.quotes[0].quoted, 'Line one from reply\nLine two');
  assert.equal(split.rest, 'My concise typed answer.');

  // Task header inside quote
  const taskQuoted = sentQuotesMod.splitSentQuotes('> [Fix flaky CI](task:t-9)\n> Investigate timeout\n\nOn it.');
  assert.equal(taskQuoted.quotes[0].task?.title, 'Fix flaky CI');
  assert.equal(taskQuoted.quotes[0].task?.id, 't-9');
  assert.equal(taskQuoted.quotes[0].quoted, 'Investigate timeout');

  // Quotes-only message renders bar alone and counts 0 typed words for fold
  const onlyQ = sentQuotesMod.splitSentQuotes('> ' + Array.from({ length: 40 }, (_, i) => `Quoted line ${i + 1}`).join('\n> '));
  assert.equal(onlyQ.hasQuotes, true);
  assert.equal(onlyQ.onlyQuotes, true);
  assert.equal(onlyQ.rest, '');
  const typedForFold = sentQuotesMod.sentQuoteTypedText('> ' + Array.from({ length: 30 }, () => 'long quote').join('\n> ') + '\n\nOk.');
  assert.equal(typedForFold, 'Ok.');
  assert.equal(bubbleFoldMod.evaluateBubbleFold(typedForFold, 260, 1).foldable, false);

  // Mid-body `> ` after prose stays in rest verbatim
  const midQuote = sentQuotesMod.splitSentQuotes('Hello\n\n> not leading quote');
  assert.equal(midQuote.hasQuotes, false);
  assert.equal(midQuote.rest, 'Hello\n\n> not leading quote');
});

test('4. SideRequest strips <persona-context kind="side-conversation"> & <persona-side-conversation /> cleanly', () => {
  const note = 'Answer separately without replacing main task.';
  const msg = `<persona-context kind="side-conversation">\n${note}\n</persona-context>\n<persona-side-conversation />\nCheck logs.`;
  const res = sideReqMod.extractSideRequest(msg);
  assert.equal(res.isSideRequest, true);
  assert.equal(res.note, note);
  assert.equal(res.cleanText, 'Check logs.');

  // Standalone marker without note still marks side request
  const bare = sideReqMod.extractSideRequest('before\n<persona-side-conversation/>\nafter');
  assert.equal(bare.isSideRequest, true);
  assert.equal(bare.note, '');
  assert.equal(bare.cleanText, 'before\nafter');

  // Unrelated context blocks stay untouched; non-self-closing tag is ignored
  const other = sideReqMod.extractSideRequest('<persona-context kind="doc" title="Spec">Body</persona-context>\nRead this.');
  assert.equal(other.isSideRequest, false);
  assert.equal(other.cleanText.includes('<persona-context kind="doc"'), true);
  assert.equal(sideReqMod.extractSideRequest('a <persona-side-conversation> b').isSideRequest, false);
});

test('5. RewindEdit ungrouped branch reads Hub total directly or returns null banner without guessing', () => {
  const active = [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'First' },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Reply' }
  ];
  const uncountedPayload = rewindMod.parseBranchPayload({
    branch_id: 'br_no_total',
    group_id: 'g_uncounted',
    anchor_item_id: 'a1#0',
    replaced_item_id: 'u2#0',
    version_index: 1,
    read_only: true,
    items: [{ id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'Old branch' }],
    feed: []
  });
  assert.ok(uncountedPayload);
  const uncountedView = rewindMod.projectBranchView({
    active_items: active,
    active_feed: [],
    tail_branches: [{ branch_id: 'br_no_total', group_id: 'g_uncounted', anchor_item_id: 'a1#0', created_at: '2026-12-07T00:00:00Z' }],
    branch_payloads: { br_no_total: uncountedPayload },
    selected_branch: { group_id: 'g_uncounted', branch_id: 'br_no_total' }
  });
  assert.equal(uncountedView.viewing_history, true);
  assert.equal(uncountedView.banner, null);

  const countedPayload = rewindMod.parseBranchPayload({
    branch_id: 'br_with_total',
    group_id: 'g_counted',
    anchor_item_id: 'a1#0',
    replaced_item_id: 'u2#0',
    version_index: 2,
    total: 4,
    return_version_index: 4,
    read_only: true,
    items: [{ id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'V2' }],
    feed: []
  });
  const countedView = rewindMod.projectBranchView({
    active_items: active,
    active_feed: [],
    tail_branches: [],
    branch_payloads: { br_with_total: countedPayload },
    selected_branch: { group_id: 'g_counted', branch_id: 'br_with_total' }
  });
  assert.deepEqual(countedView.banner, { version_index: 2, total: 4, return_version_index: 4 });
});

test('6. ModelFallback hides switch-back and renders manual /model step in terminal sessions only', () => {
  const view = fallbackMod.parseModelFallbackView({
    model_fallback: {
      subtype: 'model_refusal_fallback',
      original_model: 'claude-opus-4-6',
      fallback_model: 'claude-sonnet-4-6',
      category: 'safeguards_refusal'
    }
  });
  assert.ok(view);
  const terminalPolicy = fallbackMod.resolveModelFallbackPresentation(view, true, false, true);
  assert.equal(terminalPolicy.showSwitchBack, false);
  assert.equal(terminalPolicy.showTerminalManualStep, true);

  const convPolicy = fallbackMod.resolveModelFallbackPresentation(view, true, false, false);
  assert.equal(convPolicy.showSwitchBack, true);
  assert.equal(convPolicy.showTerminalManualStep, false);

  const returningView = fallbackMod.parseModelFallbackView({
    model_fallback: {
      subtype: 'model_refusal_fallback',
      original_model: 'claude-opus-4-6',
      fallback_model: 'claude-sonnet-4-6',
      recovery_returning: true
    }
  });
  const returningTerminal = fallbackMod.resolveModelFallbackPresentation(returningView, true, false, true);
  assert.equal(returningTerminal.showSwitchBack, false);
  assert.equal(returningTerminal.showTerminalManualStep, false);
});

test('7. TimeRule future countdown, PromptCache expiry & cost, Markdown outward, and Agents priority/error rows', () => {
  const nowMs = Date.parse('2026-12-08T00:00:00Z');
  assert.equal(timeRuleMod.formatWhenAhead(undefined, 'en', nowMs), '');
  assert.equal(timeRuleMod.formatWhenAhead(nowMs - 60000, 'en', nowMs), '');
  assert.equal(timeRuleMod.formatWhenAhead(nowMs + 3 * 3600 * 1000, 'en', nowMs), 'in 3 hr.');
  assert.equal(timeRuleMod.formatWhenAhead(nowMs + 15 * 60 * 1000, 'zh-Hans', nowMs), '15 分钟后');
  assert.equal(timeRuleMod.formatWhenAhead(nowMs + 2 * 86400 * 1000, 'ja', nowMs), '2日後');

  const cache = timeRuleMod.parsePromptCache({
    prompt_cache: { expires_at: '2026-12-08T00:05:00Z', rewrite_tokens: 100_000, ttl: 'one_hour' }
  });
  assert.ok(cache);
  assert.equal(timeRuleMod.isPromptCacheExpired(cache, Date.parse('2026-12-08T00:04:59Z')), false);
  assert.equal(timeRuleMod.isPromptCacheExpired(cache, Date.parse('2026-12-08T00:05:00Z')), true);
  const extra = timeRuleMod.promptCacheExtraUsd(cache, { cacheReadPerMillion: 0.5, cacheWritePerMillion: 6.25, cacheWrite1hPerMillion: 10 });
  assert.ok(Math.abs(extra - 0.95) < 1e-6);

  assert.equal(markdownMod.outwardPlace('https://docs.example.com/path?q=1'), 'docs.example.com');
  assert.equal(markdownMod.outwardLinkHostSuffix('Click here', 'https://evil.example/phish'), ' (evil.example)');
  assert.equal(markdownMod.outwardLinkHostSuffix('https://docs.example.com/a', 'https://docs.example.com/a'), '');
  assert.equal(markdownMod.outwardImageLabel('Image at {host}', 'Chart', 'https://cdn.example/img.png'), 'Image at cdn.example · Chart');
  const outwardInlines = markdownMod.parseInlines('See ![Chart](https://cdn.example/img.png) and [Site](https://evil.example/a)');
  assert.equal(outwardInlines.some((n) => n.kind === 'image' && n.url === 'https://cdn.example/img.png'), true);
  assert.deepEqual(
    markdownMod.extractAssistantReplyFiles('Done.\n<persona-file path="/tmp/report.pdf" />\nAlso inspect ~/docs/summary.csv and /tmp/report.pdf'),
    ['/tmp/report.pdf', '~/docs/summary.csv']
  );

  assert.equal(agentPreviewMod.agentSortLabelKey('priority'), 'agent_sort_priority');
  assert.equal(agentPreviewMod.agentSortLabelKey('updated'), 'agent_sort_updated');
  const errRow = { profileId: 'work', hubName: 'Work', reasonKey: 'directory_partly_unavailable' };
  assert.equal(agentPreviewMod.formatDirectoryHubErrorRow(errRow, 2, (k) => k === 'directory_partly_unavailable' ? 'Timed out' : k), 'Work: Timed out');
  assert.equal(agentPreviewMod.formatDirectoryHubErrorRow(errRow, 1, (k) => k === 'directory_partly_unavailable' ? 'Timed out' : k), 'Timed out');
});

test('8. Harmony UI wiring, Conversation.ets line budget <7050, Design System & 4-locale parity guards', () => {
  const convSrc = readEts('components/Conversation.ets');
  const convLines = convSrc.split('\n').length - (convSrc.endsWith('\n') ? 1 : 0);
  assert.ok(convLines < 7050, `Expected Conversation.ets strictly < 7050 lines, got ${convLines}`);
  assert.ok(convLines <= 7045, `Expected Conversation.ets <= 7045 lines, got ${convLines}`);

  const rowSrc = readEts('components/ConversationMessageRow.ets');
  const messages = readEts('models/ConversationMessages.ets');
  assert.match(convSrc, /CardReplyAttachedList/);
  assert.match(rowSrc, /CardReplyReceiptRow/);
  assert.match(rowSrc, /CardReplyOutboxLabel/);
  assert.match(rowSrc, /QuoteBarView/);
  assert.match(messages, /splitSentQuotes/);
  assert.match(rowSrc, /SideRequestLabel/);
  assert.match(convSrc, /BackgroundTasksBlockerBanner/);
  assert.match(convSrc, /PromptCacheExpiryBanner/);
  assert.match(rowSrc, /chat_reply_files_count/);
  const footerSrc = readEts('components/ConversationMessageFooter.ets');
  assert.match(footerSrc, /padding\(\{\s*top:\s*Tokens\.spaceM\s*\}\)/);
  assert.match(footerSrc, /responseRegion\(ButtonStyles\.barTouchRegion\(Tokens\.controlBar\)\)/);
  assert.match(messages, /cardReplyAttachedKey/);
  assert.match(messages, /cardReplyReceiptKey/);
  assert.match(convSrc, /private jumpToCardLine\([^}]*this\.reading\.atEnd\s*=\s*false;\s*try\s*\{\s*this\.reading\.scroller\.scrollToIndex\(/);
  assert.match(messages, /if\s*\(this\.model\.selected\.kind === 'session'\)[\s\S]*?candidates\[i\]\.refusalFallback = meta/);
  // Check each render path separately: duplicate calls in one cannot cover another.
  const transcriptSrc = readEts('components/ConversationTranscriptList.ets');
  for (const [start, end] of [['.each(', ".template('message'"], [".template('card'", ".template('decision'"]]) {
    const from = transcriptSrc.indexOf(start);
    const until = transcriptSrc.indexOf(end, from);
    assert.ok(from >= 0 && until > from, `missing transcript branch ${start}`);
    assert.match(transcriptSrc.slice(from, until), /if \(this\.cardReplyAttached\(entry\.item\.id\)\.length > 0\) CardReplyAttachedList\(\{ items: this\.cardReplyAttached\(entry\.item\.id\), cardId: entry\.item\.id/);
  }
  assert.match(convSrc, /if \(entry\.item\.message!\.role === 'assistant' && this\.messages\.cardReplyAttached\(entry\.item\.id\)\.length > 0\) CardReplyAttachedList\(/);

  const branchViewsSrc = readEts('components/BranchHistoryViews.ets');
  assert.match(branchViewsSrc, /branch_viewing_readonly_uncounted/);
  assert.match(branchViewsSrc, /branch_return_current_short/);

  const fallbackCardSrc = readEts('components/ModelFallbackCard.ets');
  const fallbackSlotSrc = readEts('components/ConversationFallbackSlot.ets');
  assert.match(fallbackCardSrc, /model_fallback_terminal_step/);
  assert.match(fallbackSlotSrc, /terminalSession:\s*this\.isTerminalSession\(\)/);
  assert.match(fallbackSlotSrc, /@Monitor\('active',\s*'model',\s*'model\.selected',\s*'sessionData'\)/);
  assert.match(fallbackSlotSrc, /const sourceTarget = this\.model\.target\(\)/);

  const markdownSrc = readEts('components/MarkdownText.ets');
  assert.match(markdownSrc, /@Param\s+outward:\s*boolean\s*=\s*false/);
  assert.match(markdownSrc, /!this\.outward\s*&&\s*this\.hasMediaOwner/);
  assert.match(markdownSrc, /systemInlineNode[\s\S]*?outwardLinkHostSuffix/);
  assert.match(markdownSrc, /systemInlineNode[\s\S]*?outwardImageLabel/);

  const quoteBarSrc = readEts('components/QuoteBarView.ets');
  assert.match(quoteBarSrc, /@Monitor\('messageId'\)/);

  const clientModelSrc = readEts('models/ClientModel.ets');
  const messagingSrc = readEts('models/ClientMessagingController.ets');
  assert.match(messagingSrc, /OwnSendsBook/);
  assert.match(messagingSrc, /restorableTextForOwnSend/);
  assert.match(clientModelSrc, /filterWithdrawnItems/);
  assert.match(clientModelSrc, /parseAssistantActionSource/);
  assert.match(clientModelSrc, /extractSideRequest/);
  assert.match(clientModelSrc, /extractAssistantReplyFiles/);
  assert.match(clientModelSrc, /Wire\.bool\([^,]+,\s*'deleted'\)/);
  assert.match(clientModelSrc, /stop-background-and-send/);
  assert.equal(/\/held\/[^\n]*stop-background-and-send/.test(clientModelSrc), false, 'ClientModel must not construct nonexistent session held stop-background routes');
  assert.match(clientModelSrc, /continue-in-new-chat/);

  const agentListSrc = readEts('components/AgentListPage.ets');
  assert.match(agentListSrc, /formatDirectoryHubErrorRow/);
  assert.match(agentListSrc, /agentSortLabelKey/);

  const uiFiles = [
    'components/CardReplyNote.ets',
    'components/QuoteBarView.ets',
    'components/SideRequestLabel.ets',
    'components/BranchHistoryViews.ets',
    'components/ModelFallbackCard.ets',
    'components/ConversationFallbackSlot.ets',
    'components/MarkdownText.ets',
    'components/AgentListPage.ets',
    'components/Conversation.ets',
    'components/ConversationMessageRow.ets',
    'components/ConversationStreamOverlay.ets',
    'models/ConversationMessages.ets',
    'components/ConversationTranscriptList.ets'
  ];
  function extractCallArgs(src, startIdx) {
    let depth = 0, quote = '', escape = false;
    for (let i = startIdx; i < src.length; i++) {
      const ch = src[i];
      if (quote) {
        if (escape) { escape = false; continue; }
        if (ch === '\\') { escape = true; continue; }
        if (ch === quote) quote = '';
        continue;
      }
      if (ch === '\'' || ch === '"' || ch === '`') { quote = ch; continue; }
      if (ch === '(') depth++;
      else if (ch === ')') {
        depth--;
        if (depth === 0) return src.slice(startIdx, i + 1);
      }
    }
    return src.slice(startIdx, startIdx + 240);
  }
  for (const rel of uiFiles) {
    const src = readEts(rel);
    const hexMatch = src.match(/#[0-9a-fA-F]{3,8}\b/g);
    assert.equal(hexMatch, null, `${rel} must not contain hex color literals: ${hexMatch}`);
    const keyMatches = [...src.matchAll(/\.key\s*\(/g)];
    for (const m of keyMatches) {
      const call = extractCallArgs(src, m.index + m[0].length - 1);
      assert.equal(call.includes('JSON.stringify'), false, `${rel} .key() must not use JSON.stringify`);
    }
    const forEachMatches = [...src.matchAll(/ForEach\s*\(/g)];
    for (const m of forEachMatches) {
      const call = extractCallArgs(src, m.index + m[0].length - 1);
      assert.equal(call.includes('JSON.stringify'), false, `${rel} ForEach must not use JSON.stringify in keys: ${call.slice(0, 120)}`);
    }
  }

  for (const newUi of ['components/CardReplyNote.ets', 'components/QuoteBarView.ets', 'components/SideRequestLabel.ets']) {
    const src = readEts(newUi);
    assert.match(src, /Tokens\.(controlBar|touch)/, `${newUi} must enforce >=44vp touch targets`);
    assert.match(src, /\.accessibilityText\(/, `${newUi} must set .accessibilityText`);
  }

  // 4-locale parity for wave40_chat_parity.json
  const baseItems = readJsonList('base', 'wave40_chat_parity.json');
  const baseKeys = baseItems.map((e) => e.name);
  assert.equal(new Set(baseKeys).size, baseKeys.length, 'Duplicate keys in base/wave40_chat_parity.json');
  const placeholderSet = (val) => [...String(val).matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort();
  const baseMap = new Map(baseItems.map((e) => [e.name, e.value]));
  for (const loc of LOCALES) {
    const items = readJsonList(loc, 'wave40_chat_parity.json');
    const keys = items.map((e) => e.name);
    assert.deepEqual(keys.slice().sort(), baseKeys.slice().sort(), `${loc} keys must match base exactly`);
    for (const item of items) {
      assert.ok(typeof item.value === 'string' && item.value.trim().length > 0, `${loc}.${item.name} must be non-empty`);
      assert.deepEqual(placeholderSet(item.value), placeholderSet(baseMap.get(item.name)), `Placeholder mismatch for ${loc}.${item.name}`);
    }
  }
});
