import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/EngineSwitch.ts') && specifier === './WireCompatibility') {
      return { url: new URL('./WireCompatibility.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ModelFallback.ts') && specifier === './EngineSwitch') {
      return { url: new URL('./EngineSwitch.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function readResource(locale, file) {
  return JSON.parse(readFileSync(resolve(resRoot, locale, 'element', file), 'utf8'));
}

const pinnedModel = await import('../entry/src/main/ets/core/PinnedProgressModel.ts');
const diagnostics = await import('../entry/src/main/ets/core/ChatDiagnostics.ts');
const pictureLayout = await import('../entry/src/main/ets/core/MessagePictureLayout.ts');
const disclosureModel = await import('../entry/src/main/ets/core/DisclosureModel.ts');
const pastePrompt = await import('../entry/src/main/ets/core/ComposerPastePrompt.ts');
const engineSwitch = await import('../entry/src/main/ets/core/EngineSwitch.ts');
const modelFallback = await import('../entry/src/main/ets/core/ModelFallback.ts');
const markdownCore = await import('../entry/src/main/ets/core/Markdown.ts');
const htmlCardCore = await import('../entry/src/main/ets/core/AssistantHTMLCard.ts');

test('1. Pinned Progress Card & Carryover: pin uniqueness, counts, needs_look, task ordering, and handover tasks', () => {
  const counts = pinnedModel.parsePinnedViewCounts([
    { label: 'Your call', count: 2, color: 'accent' },
    { label: 'No reply', count: 1, color: 'caution' },
    { label: 'Ignored zero', count: 0, color: 'muted' },
    { label: 'Done', count: 4, color: 'positive' },
    { label: 'To sort', count: 3, color: 'accent' },
    { label: 'Overflow ignored', count: 9, color: 'muted' }
  ]);
  assert.deepEqual(counts, [
    { label: 'Your call', count: 2, color: 'accent' },
    { label: 'No reply', count: 1, color: 'caution' },
    { label: 'Done', count: 4, color: 'positive' },
    { label: 'To sort', count: 3, color: 'accent' }
  ]);

  const unorderedSections = [
    { id: 'done', title: 'Done', items: [{ id: 'd1' }] },
    { id: 'in_progress', title: 'In progress', items: [{ id: 'w1' }] },
    { id: 'needs_you', title: 'Your call', items: [{ id: 'n1' }] }
  ];
  const ordered = pinnedModel.orderTaskViewSections(unorderedSections);
  assert.deepEqual(ordered.map((s) => s.id), ['needs_you', 'in_progress', 'done']);

  const firstViews = pinnedModel.mergePinnedAwareViews({}, {
    'view_progress_1': {
      id: 'view_progress_1',
      conversation: 'conv-main',
      version: 1,
      pin: 'top',
      needs_look: true,
      title: 'While you were away',
      status: 'Updated 18:38',
      counts: [{ label: 'Your call', count: 1, color: 'accent' }],
      sections: unorderedSections
    }
  }, 'conv-main');

  const top1 = pinnedModel.selectPinnedTopView(firstViews, 'conv-main');
  assert.ok(top1);
  assert.equal(top1.id, 'view_progress_1');
  assert.equal(top1.needsLook, true);
  assert.deepEqual(top1.sections.map((s) => s.id), ['needs_you', 'in_progress', 'done']);

  // Newer view taking pin='top' clears pin from previous top card.
  const secondViews = pinnedModel.mergePinnedAwareViews(firstViews, {
    'view_progress_2': {
      id: 'view_progress_2',
      conversation: 'conv-main',
      version: 1,
      pin: 'top',
      needs_look: false,
      title: 'While you were away',
      status: 'Updated 19:00',
      counts: [{ label: 'Done', count: 2, color: 'positive' }],
      sections: []
    }
  }, 'conv-main');
  assert.equal(secondViews['view_progress_1'].pin, undefined);
  const top2 = pinnedModel.selectPinnedTopView(secondViews, 'conv-main');
  assert.equal(top2?.id, 'view_progress_2');
  assert.equal(top2?.needsLook, false);
  assert.equal(pinnedModel.selectPinnedTopView(secondViews, 'conv-main', ['view_progress_2']), null);

  // Carryover 'task' items marked reason='handover' are recognized & projected cleanly.
  const handoverItem = {
    id: 'feed-carry-1',
    kind: 'task',
    ref: 'todo-42',
    reason: 'handover',
    body: { title: 'Fix login redirect', wake: 'active', reason: 'handover' }
  };
  assert.equal(pinnedModel.isHandoverTaskFeedItem(handoverItem), true);
  assert.equal(pinnedModel.isHandoverTaskFeedItem({ id: 'feed-normal', kind: 'task', ref: 'todo-99' }), false);

  const summary = pinnedModel.projectCarryoverTask(handoverItem, [
    {
      id: 'todo-42',
      title: 'Fix login redirect flow',
      needs_you: true,
      agents: [{ machine_id: 'mac-1', session_id: 'sess-7', title: 'Auth Worker' }]
    }
  ]);
  assert.equal(summary.title, 'Fix login redirect flow');
  assert.equal(summary.status, 'needs_you');
  assert.equal(summary.machineId, 'mac-1');
  assert.equal(summary.sessionId, 'sess-7');

  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /isHandoverTaskFeedItem\(item\)/);
  assert.doesNotMatch(convSrc, /PinnedProgressCard\(/);
  const feedSrc = readEts('models/AssistantFeed.ets');
  assert.match(feedSrc, /markPinnedCardOpened\(/);
  assert.match(feedSrc, /pinnedTopView\(/);
  const cardsSrc = readEts('components/AssistantCards.ets');
  assert.match(readEts('components/AssistantApprovalCard.ets'), /taskCarryover\(/);
  assert.match(cardsSrc, /SummaryLine\(/);
});

test('2. One Reply Cost Card: multi-model shares, catalog list pricing, cache hit ring metrics, low-cache tip, Persona vs Agent', () => {
  // Existing flat format remains backwards-compatible
  const flat = diagnostics.parseReplyTokenUsage({ in: 1200, out: 350, cache_read: 4800, cache_write: 400 });
  assert.ok(flat);
  assert.equal(flat.total, 6750);
  assert.equal(flat.hitRatePercent, 75);
  assert.equal(flat.compactLabel, '6.75K tok · 350 out · 75% cache');

  // Multi-model array with duplicate subagent report IDs + catalog prices
  const multi = diagnostics.parseReplyTokenUsage({
    duration_ms: 4250,
    entries: [
      { id: 'sub-1', model: 'anthropic/claude-opus-4-5-20251101', in: 10000, out: 1500, cache_read: 50000, cache_write: 2000 },
      { id: 'sub-1', model: 'anthropic/claude-opus-4-5-20251101', in: 12000, out: 1500, cache_read: 50000, cache_write: 2000 },
      { model: 'claude-haiku-4-5', in: 8000, out: 500, cache_read: 2000, cache_write: 0 }
    ]
  });
  assert.ok(multi);
  assert.equal(multi.models.length, 2);
  assert.equal(multi.input, 20000);
  assert.equal(multi.lowCache, false);

  const prices = diagnostics.parseCatalogPricesResponse({
    models: [
      { id: 'claude-opus-4-5', price: { input: 5, output: 25, cache_read: 0.5, cache_write: 6.25 } },
      { id: 'claude-haiku-4-5', price: { input: 1, output: 5, cache_read: 0.1, cache_write: 1.25 } }
    ]
  });
  const personaVm = diagnostics.buildReplyCostViewModel(multi, {
    isPersonaReply: true,
    durationMs: 4250,
    catalogPrices: prices
  });
  assert.equal(personaVm.isEstimate, true);
  assert.equal(personaVm.modelCosts.length, 2);
  assert.ok(personaVm.totalCostLabel && personaVm.totalCostLabel.startsWith('$'));
  assert.equal(personaVm.durationLabel, '4s');
  assert.equal(personaVm.segments.length, 4);

  const agentVm = diagnostics.buildReplyCostViewModel(multi, {
    isPersonaReply: false,
    catalogPrices: prices
  });
  assert.equal(agentVm.isEstimate, false);
  assert.equal(agentVm.totalCostLabel, personaVm.totalCostLabel);

  const mockT = (k) => k === 'reply_cost_approx_footer' ? '≈ {amount}' : k === 'reply_cost_worth_footer' ? 'Worth {amount}' : k;
  assert.match(diagnostics.replyUsageFooterLabel(multi, true, mockT, prices), /^≈ \$/);
  assert.match(diagnostics.replyUsageFooterLabel(multi, false, mockT, prices), /^Worth \$/);

  // Low-cache warning triggers above 50,000 prompt tokens and < 20% cache hits (non-first round)
  const missedCache = diagnostics.parseReplyTokenUsage({
    models: [{ model: 'claude-sonnet-4-5', in: 55000, out: 1000, cache_read: 5000, cache_write: 0 }]
  });
  assert.equal(missedCache?.lowCache, true);
  const firstRoundMissed = diagnostics.parseReplyTokenUsage({
    first: true,
    models: [{ model: 'claude-sonnet-4-5', in: 55000, out: 1000, cache_read: 5000, cache_write: 0 }]
  });
  assert.equal(firstRoundMissed?.lowCache, false);

  // Unpriced model reports null totalCostLabel (shows usage only)
  const noPriceVm = diagnostics.buildReplyCostViewModel(missedCache, { isPersonaReply: true });
  assert.equal(noPriceVm.totalCostLabel, null);

  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /ReplyCostSheet\(/);
  assert.match(convSrc, /openReplyCost\(message\)/);
  assert.match(convSrc, /\.bindSheet\(\$\$this\.replyCostSheetOpen/);
});

test('3. Grouped Message Pictures Block: 1 aspect-preserving <=240vp, fuller-row grids 2..9, 3vp seams, +N past 9', () => {
  assert.deepEqual(pictureLayout.pictureGridRows(0), []);
  assert.deepEqual(pictureLayout.pictureGridRows(1), [1]);
  assert.deepEqual(pictureLayout.pictureGridRows(2), [2]);
  assert.deepEqual(pictureLayout.pictureGridRows(3), [3]);
  assert.deepEqual(pictureLayout.pictureGridRows(4), [2, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(5), [3, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(6), [3, 3]);
  assert.deepEqual(pictureLayout.pictureGridRows(7), [3, 2, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(8), [3, 3, 2]);
  assert.deepEqual(pictureLayout.pictureGridRows(9), [3, 3, 3]);
  assert.deepEqual(pictureLayout.pictureGridRows(14), [3, 3, 3]);

  assert.deepEqual(pictureLayout.lonePictureSize(undefined), { width: 200, height: 200 });
  assert.deepEqual(pictureLayout.lonePictureSize(4), { width: 240, height: 120 }); // clamped to 2:1
  assert.deepEqual(pictureLayout.lonePictureSize(0.2), { width: 120, height: 240 }); // clamped to 1:2

  const five = pictureLayout.computeMessagePictureBlock(5, 1.5, 400);
  assert.equal(five.tiles.length, 5);
  assert.equal(five.more, 0);
  assert.equal(five.tiles[1].x - (five.tiles[0].x + five.tiles[0].width), 3);

  const twelve = pictureLayout.computeMessagePictureBlock(12, 1, 400);
  assert.equal(twelve.tiles.length, 9);
  assert.equal(twelve.more, 4); // 9th tile stands for #9, #10, #11, #12 -> +4

  const blockSrc = readEts('components/MessagePictureBlock.ets');
  const rowSrc = readEts('components/ConversationMessageRow.ets');
  assert.match(blockSrc, /computeMessagePictureBlock/);
  assert.match(rowSrc, /MessagePictureBlock\(/);
});

test('4. Unified Disclosure Fold: leading chevron before label, preset wording, and component adoption', () => {
  const en = Object.fromEntries(readResource('base', 'wave38a_chat_polish.json').string.map((e) => [e.name, e.value]));
  const t = (k) => en[k] || k;

  assert.equal(disclosureModel.disclosureLabel({ kind: 'full', open: false }, t), 'Show Full Text');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'full', open: true }, t), 'Show Less');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: false, count: 6, unit: 'items' }, t), 'Show All 6 Items');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: false, count: 12, unit: 'lines' }, t), 'Show All 12 Lines');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: false, count: 5, unit: 'files' }, t), 'Show All 5 Files');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'all', open: true, count: 5, unit: 'files' }, t), 'Show Less');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'details', open: false }, t), 'Details');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'details', open: true }, t), 'Hide');
  assert.equal(disclosureModel.disclosureLabel({ kind: 'raw', open: false }, t), 'Original');
  assert.equal(disclosureModel.disclosureChevronAngle(false), 0);
  assert.equal(disclosureModel.disclosureChevronAngle(true), 90);

  const discSrc = readEts('components/Disclosure.ets');
  assert.ok(discSrc.indexOf('DisclosureChevron(') < discSrc.indexOf('Text(this.resolvedLabel())'), 'chevron must precede label');
  assert.match(discSrc, /\.constraintSize\(\{ minHeight: Tokens\.touch/);
  assert.match(discSrc, /\.accessibilityText\(/);

  assert.match(readEts('components/AgentFamilyLine.ets'), /Disclosure\(/);
  assert.match(readEts('components/WorkStepsCard.ets'), /Disclosure\(/);
  assert.match(readEts('components/PhoneBackgroundActivity.ets'), /Disclosure\(/);
  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /DisclosureChevron\(/);
  assert.match(convSrc, /Disclosure\(/);
});

test('5. Inline Composer Paste Prompt & Upstream Refusal Fallback Card + ModelChangeDivider merge', () => {
  // Inline paste prompt activates only when focused, empty draft, and unconsumed
  assert.deepEqual(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: '',
      changeCount: 7,
      consumedChangeCount: 6,
      detectedKind: 'image',
      supportsImagePaste: true
    }),
    { kind: 'image', changeCount: 7, labelKey: 'composer_paste_image' }
  );
  assert.deepEqual(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: '',
      changeCount: 7,
      consumedChangeCount: 6,
      detectedKind: 'text',
      supportsImagePaste: true
    }),
    { kind: 'text', changeCount: 7, labelKey: 'composer_paste_clipboard' }
  );
  assert.equal(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: 'hello',
      changeCount: 7,
      consumedChangeCount: 6,
      detectedKind: 'text',
      supportsImagePaste: true
    }),
    null
  );
  assert.equal(
    pastePrompt.resolveInlinePasteOffer({
      focused: true,
      draft: '',
      changeCount: 7,
      consumedChangeCount: 7,
      detectedKind: 'image',
      supportsImagePaste: true
    }),
    null
  );
  assert.equal(pastePrompt.inferInlinePasteKindFromMimeTypes(['app/pixelmap']), 'image');
  assert.equal(pastePrompt.inferInlinePasteKindFromMimeTypes(['text/plain']), 'text');

  // Refusal merging on ModelChangeDivider
  const marks = engineSwitch.markModelChanges([
    { id: 'u1', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 0 },
    { id: 'a1', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-opus-4-5', replySeq: 1 },
    { id: 'u2', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 2 },
    { id: 'a2', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-sonnet-4-5', replySeq: 3 },
    {
      id: 'n1',
      role: 'system',
      startsExchange: false,
      inFoldedRound: false,
      isSupervisionOrRecap: false,
      isUserNoticeOrImages: false,
      replyModel: '',
      replySeq: 4,
      refusalFallback: {
        originalModel: 'claude-opus-4-5',
        fallbackModel: 'claude-sonnet-4-5',
        category: 'quota_exhausted',
        subtype: 'model_refusal_fallback'
      }
    }
  ]);
  assert.equal(marks.length, 1);
  assert.equal(marks[0].hasRefusal, true);
  assert.equal(marks[0].refusalCategory, 'quota_exhausted');
  assert.equal(marks[0].mergedNoticeLineId, 'n1');

  // Standalone refusal when no matching exchange divider preceded it suppresses duplicate divider on next reply
  const standalone = engineSwitch.markModelChanges([
    {
      id: 'n-only',
      role: 'system',
      startsExchange: false,
      inFoldedRound: false,
      isSupervisionOrRecap: false,
      isUserNoticeOrImages: false,
      replyModel: '',
      replySeq: 1,
      refusalFallback: {
        originalModel: 'claude-opus-4-5',
        fallbackModel: 'claude-sonnet-4-5',
        category: 'safeguards_refusal',
        subtype: 'model_refusal_fallback'
      }
    },
    { id: 'u-next', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 2 },
    { id: 'a-next', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-sonnet-4-5', replySeq: 3 }
  ]);
  assert.equal(standalone.length, 1);
  assert.equal(standalone[0].hasRefusal, true);
  assert.equal(standalone[0].mergedNoticeLineId, 'n-only');

  const fbView = modelFallback.parseModelFallbackView({
    model_fallback: {
      subtype: 'model_refusal_fallback',
      original_model: 'claude-opus-4-5',
      fallback_model: 'claude-sonnet-4-5',
      category: 'rate_limited',
      explanation: 'Rate limit exceeded'
    },
    model_restore: { state: 'next_start', to: 'claude-opus-4-5' },
    turn_error: '429 rate limited'
  });
  assert.ok(fbView);
  assert.equal(fbView.originalLabel, 'Opus 4.5');
  assert.equal(fbView.fallbackLabel, 'Sonnet 4.5');
  assert.equal(fbView.pending, true);
  assert.equal(fbView.causeKey, 'model_fallback_cause_rate_limited');
  assert.equal(modelFallback.restoreModelPath('mac-1', 'sess/a'), '/api/v1/sessions/mac-1/sess%2Fa/restore-model');
  assert.equal(modelFallback.restoreModelErrorKey('restore_busy'), 'model_fallback_err_busy');

  const overlaySrc = readEts('components/ShellOverlayHost.ets');
  assert.match(overlaySrc, /!this\.clipboardOffer\.inlineComposerFocused/);
  const fallbackSlotSrc = readEts('components/ConversationFallbackSlot.ets');
  assert.match(fallbackSlotSrc, /ModelFallbackCard\(/);
  const pasteSlotSrc = readEts('components/ConversationComposerPasteSlot.ets');
  assert.match(pasteSlotSrc, /chat\.composer\.paste_image/);
  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /ConversationFallbackSlot\(/);
  assert.match(convSrc, /ConversationComposerPasteSlot\(/);
});

test('6. Shortened Verified Inline File Links: filename + line/range + minimal disambiguating parent folders', () => {
  const uniqueMap = markdownCore.shortenFilePathLabels(['/repo/src/utils/format.ts']);
  assert.equal(uniqueMap.get('/repo/src/utils/format.ts'), 'format.ts');

  const collidingMap = markdownCore.shortenFilePathLabels([
    '/repo/src/auth/login.ts',
    '/repo/src/pages/login.ts',
    '/repo/apps/web/auth/login.ts',
    'C:\\work\\a\\config.json',
    'C:\\work\\b\\config.json'
  ]);
  assert.equal(collidingMap.get('/repo/src/auth/login.ts'), 'src/auth/login.ts');
  assert.equal(collidingMap.get('/repo/src/pages/login.ts'), 'pages/login.ts');
  assert.equal(collidingMap.get('/repo/apps/web/auth/login.ts'), 'web/auth/login.ts');
  assert.equal(collidingMap.get('C:\\work\\a\\config.json'), 'a\\config.json');
  assert.equal(collidingMap.get('C:\\work\\b\\config.json'), 'b\\config.json');

  const mdText = 'Check [src/auth/login.ts:42](src/auth/login.ts:42), [src/pages/login.ts#L12-L20](src/pages/login.ts#L12-L20), and [authored link](src/utils/helper.ts).';
  const blocks = markdownCore.parseMarkdown(mdText);
  const shortMap = markdownCore.collectMessageShortFileLabels(blocks, '/repo', false);
  const inlines = blocks[0].inlines.filter((n) => n.kind === 'file');
  assert.equal(inlines.length, 3);
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[0], shortMap, '/repo', false), 'auth/login.ts:42');
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[1], shortMap, '/repo', false), 'pages/login.ts#L12-L20');
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[2], shortMap, '/repo', false), 'authored link');

  // Streaming replies preserve full original labels until settled
  const streamMap = markdownCore.collectMessageShortFileLabels(blocks, '/repo', true);
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[0], streamMap, '/repo', true), 'src/auth/login.ts:42');
  // Unverified links outside workspace root keep full text
  assert.equal(markdownCore.shortenedFileLinkLabel(inlines[0], shortMap, '', false), 'src/auth/login.ts:42');

  const mdSrc = readEts('components/MarkdownText.ets');
  assert.match(mdSrc, /collectMessageShortFileLabels/);
  assert.match(mdSrc, /displayFileLabel\(/);
});

test('7. Seamless Tier-1 Bare HTML Wrapper: omits outer card chrome cleanly and keeps HTML_SANDBOX_VERIFIED = false', () => {
  assert.equal(htmlCardCore.HTML_SANDBOX_VERIFIED, false);

  const singleHtmlView = {
    sections: [{ id: 's1', items: [{ type: 'html', html: '<div>chart</div>' }] }]
  };
  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: singleHtmlView,
    intelligentUIV1: true,
    density: 'auto',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false,
    valid: true,
    complete: true
  }), true);

  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: singleHtmlView,
    intelligentUIV1: false,
    density: 'auto',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false
  }), false);

  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: singleHtmlView,
    intelligentUIV1: true,
    density: 'text_only',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false
  }), false);

  assert.equal(htmlCardCore.usesBareHTMLSurface({
    view: { sections: [{ id: 's1', items: [{ type: 'html', html: '<p/>' }, { type: 'text', text: 'note' }] }] },
    intelligentUIV1: true,
    density: 'auto',
    onSubPage: false,
    hasRecord: false,
    hasAttempt: false
  }), false);

  const viewCardSrc = readEts('components/AssistantViewCard.ets');
  assert.match(viewCardSrc, /usesBareHTMLSurface/);
  assert.match(viewCardSrc, /\.backgroundColor\(Colors\.v35Card\)/);
  assert.match(viewCardSrc, /\.borderRadius\(Tokens\.radiusSheetCard\)/);
  assert.doesNotMatch(viewCardSrc, /\.border\(|\.shadow\(/);
});

test('8. 4-locale wave38a_chat_polish.json parity, zero collisions, zero hex literals, zero chained bindSheet', () => {
  const baseEntries = readResource('base', 'wave38a_chat_polish.json').string;
  const baseKeys = baseEntries.map((e) => e.name);
  assert.ok(baseKeys.length >= 60);
  const placeholders = (text) => Array.from(text.matchAll(/\{[a-zA-Z0-9_]+\}/g)).map((m) => m[0]).sort();

  for (const locale of LOCALES) {
    const entries = readResource(locale, 'wave38a_chat_polish.json').string;
    assert.deepEqual(entries.map((e) => e.name), baseKeys, `key set mismatch for ${locale}`);
    const byName = new Map(entries.map((e) => [e.name, e.value]));
    for (const baseEntry of baseEntries) {
      const val = byName.get(baseEntry.name);
      assert.ok(typeof val === 'string' && val.trim().length > 0, `${locale}.${baseEntry.name} must be non-empty`);
      assert.deepEqual(placeholders(val), placeholders(baseEntry.value), `placeholder parity for ${locale}.${baseEntry.name}`);
      if (locale === 'zh_CN') {
        assert.equal(/[\u3040-\u309f\u30a0-\u30ff]/.test(val), false, `zh_CN.${baseEntry.name} must not contain Japanese kana`);
      }
    }
  }

  // Zero key collisions with all existing element JSON files
  const otherKeys = new Set();
  for (const name of readdirSync(resolve(resRoot, 'base/element'))) {
    if (name === 'wave38a_chat_polish.json' || name === 'color.json' || name === 'float.json' || !name.endsWith('.json')) continue;
    const data = readResource('base', name);
    for (const item of data.string || []) {
      otherKeys.add(item.name);
    }
  }
  const collisions = baseKeys.filter((k) => otherKeys.has(k));
  assert.deepEqual(collisions, [], `Duplicate string keys across element JSONs: ${collisions.join(', ')}`);

  // Design-system hygiene checks across all modified/added Wave 38A UI & core files
  const checkedFiles = [
    'components/Disclosure.ets',
    'components/PinnedProgressCard.ets',
    'components/ReplyCostSheet.ets',
    'components/MessagePictureBlock.ets',
    'components/ModelFallbackCard.ets',
    'components/AgentFamilyLine.ets',
    'components/WorkStepsCard.ets',
    'components/PhoneBackgroundActivity.ets',
    'components/ModelChangeDivider.ets',
    'components/AssistantViewCard.ets',
    'core/DisclosureModel.ts',
    'core/PinnedProgressModel.ts',
    'core/MessagePictureLayout.ts',
    'core/ComposerPastePrompt.ts',
    'core/ModelFallback.ts'
  ];
  for (const rel of checkedFiles) {
    const src = readEts(rel);
    if (rel.endsWith('.ets')) {
      assert.equal(/#[0-9a-fA-F]{6,8}\b/.test(src), false, `No hardcoded hex literals in ${rel}`);
      assert.equal(/,\s*\([^)]*\)\s*=>\s*String\(index\)\s*\)/.test(src), false, `No bare String(index) ForEach key in ${rel}`);
    }
  }
});

let wave38HookReady = false;
async function loadWave38EtsModule(entryRelPath, mocks = {}, globals = {}) {
  const { registerHooks, stripTypeScriptTypes } = await import('node:module');
  const { default: fsMod } = await import('node:fs');
  const { default: pathMod } = await import('node:path');
  const { pathToFileURL, fileURLToPath } = await import('node:url');

  const g = globalThis;
  g.__wave38KitOverrides = Object.assign(g.__wave38KitOverrides || {}, mocks);
  if (!g.__wave38KitMocks) {
    g.__wave38KitMocks = {
      '@kit.AbilityKit': {},
      '@kit.LocalizationKit': {
        resourceManager: {}
      },
      '@kit.SensorServiceKit': {
        vibrator: { startVibration() {}, stopVibration() {} }
      },
      '@kit.ArkData': {
        preferences: {
          getPreferences(...args) {
            const target = g.__wave38KitOverrides?.['@kit.ArkData']?.preferences;
            return target
              ? target.getPreferences(...args)
              : Promise.resolve({ getSync: (_k, d) => d, putSync() {}, async flush() {} });
          }
        },
        unifiedDataChannel: {},
        uniformTypeDescriptor: {}
      },
      '@kit.BasicServicesKit': {
        pasteboard: {
          Pattern: { URL: 0, HTTP_URL: 1, EMAIL_ADDRESS: 2, NUMBER: 3, FLIGHT_NUMBER: 4 },
          MIMETYPE_PIXELMAP: 'app/pixelmap',
          getSystemPasteboard(...args) {
            const target = g.__wave38KitOverrides?.['@kit.BasicServicesKit']?.pasteboard;
            return target ? target.getSystemPasteboard(...args) : null;
          }
        }
      }
    };
  }
  if (typeof globals.canIUse === 'function' || typeof g.canIUse !== 'function') {
    g.canIUse = typeof globals.canIUse === 'function' ? globals.canIUse : () => true;
  }

  if (!wave38HookReady) {
    wave38HookReady = true;
    registerHooks({
      resolve(specifier, context, next) {
        if (context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) {
          if (specifier.startsWith('@kit.')) {
            return { url: 'wave38-kit:///' + encodeURIComponent(specifier), shortCircuit: true };
          }
          if (specifier.startsWith('.')) {
            const parentPath = fileURLToPath(context.parentURL);
            const raw = pathMod.resolve(pathMod.dirname(parentPath), specifier);
            for (const cand of [raw, raw + '.ets', raw + '.ts', raw + '/index.ets', raw + '/index.ts']) {
              if (fsMod.existsSync(cand) && fsMod.statSync(cand).isFile()) {
                return { url: pathToFileURL(cand).href, shortCircuit: true };
              }
            }
          }
        }
        return next(specifier, context);
      },
      load(url, context, next) {
        if (url.startsWith('wave38-kit:///')) {
          const pkg = decodeURIComponent(url.slice('wave38-kit:///'.length));
          const mod = globalThis.__wave38KitMocks?.[pkg] || {};
          const keys = Object.keys(mod);
          const exportsCode = keys
            .map((k) => `export const ${k} = globalThis.__wave38KitMocks[${JSON.stringify(pkg)}][${JSON.stringify(k)}];`)
            .join('\n');
          return {
            format: 'module',
            source: exportsCode + '\nexport default globalThis.__wave38KitMocks[' + JSON.stringify(pkg) + '] || {};\n',
            shortCircuit: true
          };
        }
        if (url.endsWith('.ets')) {
          const source = fsMod.readFileSync(new URL(url), 'utf8')
            .replace(/@ObservedV2\b\s*/g, '')
            .replace(/@Trace\b\s*/g, '')
            .replace(/@Param\b\s*/g, '')
            .replace(/@Local\b\s*/g, '')
            .replace(/@Once\b\s*/g, '')
            .replace(/@Event\b\s*/g, '')
            .replace(/@Require\b\s*/g, '')
            .replace(/@Computed\b\s*/g, '')
            .replace(/@Monitor\([^)]*\)\s*/g, '');
          return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
        }
        return next(url, context);
      }
    });
  }

  const testDir = pathMod.dirname(fileURLToPath(import.meta.url));
  const targetAbs = pathMod.resolve(testDir, '../entry/src/main/ets', entryRelPath);
  return await import(pathToFileURL(targetAbs).href);
}

function makeMockFeedHarness(options = {}) {
  const manager = options.manager || 'mgr-1';
  const conversationId = options.conversationId || 'conv/with slash';
  const calls = [];
  const state = { epoch: 1, blocked: new Set() };
  const repository = {
    owner: manager,
    calls,
    async call(path, method = 'GET', body = undefined, op = '', admit = undefined) {
      calls.push({ path, method, body, op, admit });
      return options.handler ? options.handler({ path, method, body, op, admit }) : {};
    }
  };
  const { ResourceRow } = options.wireMod;
  const row = new ResourceRow(conversationId, options.title || 'Main', 'conversation');
  row.manager = manager;
  const model = {
    profile: { manager },
    sessions: options.sessions || [],
    machines: [],
    scope() { return 'hub:' + manager; },
    connectionGeneration() { return state.epoch; },
    owns(generation, scope) { return generation === state.epoch && scope === this.scope(); },
    target() { return JSON.stringify([this.scope(), row.kind, row.machine, row.id]); },
    repo() { return repository; },
    canApprove() { return true; },
    operationBlocked(path) { return state.blocked.has(path); },
    machineName(id) { return id; },
    observeEvents() { return () => {}; }
  };
  return { model, row, repository, calls, state };
}

test('9. Bug 1-3: markPinnedCardOpened route + client_msg_id, version tick retention, status section extraction & stripLeadingStatus', async () => {
  const wireMod = await loadWave38EtsModule('models/Wire.ets');
  const feedMod = await loadWave38EtsModule('models/AssistantFeed.ets');
  const { AssistantFeedModel } = feedMod;

  // Bug 1: markPinnedCardOpened hits /views/<key>/actions?manager=<owner> with action='opened' & client_msg_id
  const pinnedView = {
    id: 'progress/1',
    key: 'progress/1',
    conversation: 'conv/with slash',
    version: 1,
    pin: 'top',
    needs_look: true,
    title: 'While you were away',
    sections: [
      { key: 'status', items: [{ type: 'text', text: 'Updated 18:45' }] },
      { id: 'done', title: 'Done', items: [{ id: 'd1' }] },
      { id: 'needs_you', title: 'Your call', items: [{ id: 'n1' }] }
    ]
  };
  const h = makeMockFeedHarness({
    wireMod,
    handler: ({ path }) => {
      if (path.includes('/feed?')) {
        return {
          items: [],
          plans: {},
          task_cards: [],
          views: { 'progress/1': pinnedView },
          view_actions: {},
          view_blocks: [],
          next_cursor: ''
        };
      }
      if (path.includes('/actions')) return { ok: true };
      return {};
    }
  });
  const feed = new AssistantFeedModel();
  await feed.open(h.model, h.row);

  // Bug 3 (AssistantFeedModel.mergeViews): leading status stays at index 0 ahead of needs_you and done
  const mergedTop = feed.views['progress/1'];
  assert.ok(mergedTop);
  assert.deepEqual(
    mergedTop.sections.map((s) => s.key || s.id),
    ['status', 'needs_you', 'done']
  );

  await feed.markPinnedCardOpened('progress/1');
  const actionCall = h.repository.calls.find((c) => c.path.includes('/actions'));
  assert.ok(actionCall, 'markPinnedCardOpened must post view action');
  assert.equal(actionCall.method, 'POST');
  assert.equal(
    actionCall.path,
    '/api/v1/assistant/conversations/conv%2Fwith%20slash/views/progress%2F1/actions?manager=mgr-1'
  );
  assert.equal(actionCall.body.action, 'opened');
  assert.equal(typeof actionCall.body.client_msg_id, 'string');
  assert.ok(actionCall.body.client_msg_id.length >= 8 && actionCall.body.client_msg_id.length <= 128);
  assert.equal(feed.views['progress/1'].needs_look, true);

  // Hub clears needs_look -> subsequent open sends no duplicate opened action
  feed.mergeViews({
    'progress/1': { ...pinnedView, needs_look: false }
  });
  await feed.markPinnedCardOpened('progress/1');
  assert.equal(h.repository.calls.filter((c) => c.path.includes('/actions')).length, 1);

  // Bug 2: Summary tray & transcript SummaryLine render without sticky top card
  assert.equal(pinnedModel.shouldResetPinnedExpanded('pin-1', 'pin-1'), false);
  assert.equal(pinnedModel.shouldResetPinnedExpanded('', 'pin-1'), true);
  assert.equal(pinnedModel.shouldResetPinnedExpanded('pin-1', 'pin-2'), true);
  const pinnedCardSrc = readEts('components/PinnedProgressCard.ets');
  assert.match(pinnedCardSrc, /export struct SummaryLine/);
  const cardsTraySrc = readEts('components/AssistantTrayPanel.ets');
  assert.match(cardsTraySrc, /summaryEnvelopeItem\(this\.summaryProgressView\(\)!\)/);
  assert.match(cardsTraySrc, /stripLeadingStatus:\s*true/);
  const modelSrc = readEts('core/PinnedProgressModel.ts');
  assert.match(modelSrc, /withoutLeadingStatusView\(view\.view\)/);

  // Bug 3: selectPinnedTopView extracts sections[0] key==='status' text before flat fallbacks,
  // orderTaskViewSections keeps leading status at index 0, and withoutLeadingStatus strips ONLY leading status.
  const orderedWithLeadingStatus = pinnedModel.orderTaskViewSections([
    { key: 'status', items: [{ type: 'text', text: 'Updated 18:45' }] },
    { id: 'done', title: 'Done', items: [{ id: 'd1' }] },
    { id: 'in_progress', title: 'In progress', items: [{ id: 'w1' }] },
    { id: 'needs_you', title: 'Your call', items: [{ id: 'n1' }] }
  ]);
  assert.deepEqual(
    orderedWithLeadingStatus.map((s) => s.key || s.id),
    ['status', 'needs_you', 'in_progress', 'done']
  );

  const selectedWithLeadingStatus = pinnedModel.selectPinnedTopView({
    'view-s': {
      id: 'view-s',
      conversation: 'conv-main',
      version: 2,
      pin: 'top',
      needs_look: false,
      title: 'While you were away',
      status: 'Stale flat subtitle',
      sections: [
        { key: 'status', items: [{ type: 'text', text: 'Updated 18:45 from leading section' }] },
        { id: 'needs_you', items: [{ id: 'n1' }] },
        { key: 'status', id: 'non-leading', items: [{ type: 'text', text: 'Kept later section' }] }
      ]
    }
  }, 'conv-main');
  assert.ok(selectedWithLeadingStatus);
  assert.equal(selectedWithLeadingStatus.status, 'Updated 18:45 from leading section');

  const strippedView = pinnedModel.withoutLeadingStatusView(selectedWithLeadingStatus.view);
  assert.equal(strippedView.sections.length, 2);
  assert.equal(strippedView.sections[0].id, 'needs_you');
  assert.equal(strippedView.sections[1].id, 'non-leading');

  const viewCardSrc = readEts('components/AssistantViewCard.ets');
  const extViewSrc = readEts('components/ExtensionView.ets');
  assert.match(viewCardSrc, /@Param\s+stripLeadingStatus:\s*boolean\s*=\s*false/);
  assert.match(extViewSrc, /@Param\s+stripLeadingStatus:\s*boolean\s*=\s*false/);
  assert.match(extViewSrc, /this\.stripLeadingStatus/);
});

test('10. Bug 4: ModelFallbackCard Persona+session scope, Agent session RefusalNotice isolation, and EngineSwitch mid-exchange fix', () => {
  // ConversationFallbackSlot enables both session & Persona conversation and passes working state
  const fallbackSlotSrc = readEts('components/ConversationFallbackSlot.ets');
  assert.match(fallbackSlotSrc, /if \(selected\.kind === 'session'\)/);
  assert.match(fallbackSlotSrc, /if \(selected\.kind === 'conversation'\)/);
  assert.match(fallbackSlotSrc, /selected\.kind !== 'session' && selected\.kind !== 'conversation'/);
  assert.match(fallbackSlotSrc, /working:\s*this\.isWorking\(\)/);

  // Conversation only folds model_refusal* onto ModelChangeDivider in Persona conversations
  const messages = readEts('models/ConversationMessages.ets');
  assert.match(messages, /this\.model\.selected\.kind === 'conversation'\s*\?\s*this\.extractRefusalFallbackMeta\(line\)\s*:\s*undefined/);

  // EngineSwitch Case A: notice arriving inside unanswered exchange [u1(Opus), u2, notice(Opus->Sonnet), a2(Sonnet)]
  // folds refusal cleanly onto u2 without creating a spurious divider at notice (before: true)
  const inExchange = engineSwitch.markModelChanges([
    { id: 'u1', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 0 },
    { id: 'a1', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-opus-4-5', replySeq: 1 },
    { id: 'u2', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 2 },
    {
      id: 'n-mid',
      role: 'system',
      startsExchange: false,
      inFoldedRound: false,
      isSupervisionOrRecap: false,
      isUserNoticeOrImages: false,
      replyModel: '',
      replySeq: 3,
      refusalFallback: {
        originalModel: 'claude-opus-4-5',
        fallbackModel: 'claude-sonnet-4-5',
        category: 'rate_limited',
        subtype: 'model_refusal_fallback'
      }
    },
    { id: 'a2', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-sonnet-4-5', replySeq: 4 }
  ]);
  assert.equal(inExchange.length, 1);
  assert.equal(inExchange[0].id, 'mc-u2');
  assert.equal(inExchange[0].lineIndex, 2);
  assert.equal(inExchange[0].before, false);
  assert.equal(inExchange[0].hasRefusal, true);
  assert.equal(inExchange[0].mergedNoticeLineId, 'n-mid');

  // EngineSwitch Case B: notice between completed turn & next user turn [u1(Opus), a1(Opus), notice, u2, a2(Sonnet)]
  // renders once before notice and suppresses duplicate on u2
  const betweenTurns = engineSwitch.markModelChanges([
    { id: 'u1', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 0 },
    { id: 'a1', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-opus-4-5', replySeq: 1 },
    {
      id: 'n-between',
      role: 'system',
      startsExchange: false,
      inFoldedRound: false,
      isSupervisionOrRecap: false,
      isUserNoticeOrImages: false,
      replyModel: '',
      replySeq: 2,
      refusalFallback: {
        originalModel: 'claude-opus-4-5',
        fallbackModel: 'claude-sonnet-4-5',
        category: 'quota_exhausted',
        subtype: 'model_refusal_fallback'
      }
    },
    { id: 'u2', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 3 },
    { id: 'a2', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-sonnet-4-5', replySeq: 4 }
  ]);
  assert.equal(betweenTurns.length, 1);
  assert.equal(betweenTurns[0].id, 'mc-n-between');
  assert.equal(betweenTurns[0].lineIndex, 2);
  assert.equal(betweenTurns[0].before, true);
  assert.equal(betweenTurns[0].hasRefusal, true);
  assert.equal(betweenTurns[0].mergedNoticeLineId, 'n-between');

  // EngineSwitch Case C: Bedrock & Vertex model normalization preserves equivalence
  assert.equal(
    engineSwitch.bareModel('us.anthropic.claude-sonnet-4-5-20250929-v1:0[1m]'),
    'claude-sonnet-4-5[1m]'
  );
  assert.equal(engineSwitch.bareModel('claude-opus-4-5@20250514'), 'claude-opus-4-5');

  // ModelFallbackCard joins all non-empty details & gates Switch back on returning/working
  const cardSrc = readEts('components/ModelFallbackCard.ets');
  assert.match(cardSrc, /@Param\s+working:\s*boolean\s*=\s*false/);
  assert.match(cardSrc, /parts\.join\('\\n'\)/);
  assert.match(cardSrc, /if\s*\([^)]*!this\.fallback\.returning/);
  assert.match(cardSrc, /\.enabled\(!this\.busy && !this\.working\)/);
});

test('11. Bug 5: Exchange-level ReplyUsage aggregation, firstRound array check, and [1m] / Bedrock ID normalization', async () => {
  const wave38Support = await loadWave38EtsModule('models/ConversationWave38Support.ets');

  // Aggregate across thinking + non-Agent tool + deduplicated subagent report + partial narration + final answer
  const items = [
    { id: 'u-1', seq: 1, role: 'user', kind: 'text', text: 'Investigate' },
    {
      id: 't-1',
      seq: 2,
      role: 'assistant',
      kind: 'thinking',
      text: 'Checking...',
      usage: { model: 'us.anthropic.claude-sonnet-4-5-20250929-v1:0[1m]', in: 1000, out: 100, cache_read: 50000, cache_write: 0 }
    },
    {
      id: 'tool-read',
      seq: 3,
      role: 'assistant',
      kind: 'tool_use',
      tool_use_id: 'call-read',
      name: 'Read',
      usage: { model: 'claude-sonnet-4-5[1m]', in: 500, out: 200, cache_read: 0, cache_write: 0 }
    },
    {
      id: 'sub-launch',
      seq: 4,
      role: 'assistant',
      kind: 'tool_use',
      tool_use_id: 'call-agent',
      name: 'Agent',
      usage: { report: true, id: 'sub-1', model: 'claude-haiku-4-5@20251001', in: 200, out: 50, cache_read: 0, cache_write: 0 }
    },
    {
      id: 'sub-result',
      seq: 5,
      role: 'user',
      kind: 'tool_result',
      tool_use_id: 'call-agent',
      usage: { report: true, id: 'sub-1', model: 'claude-haiku-4-5@20251001', in: 400, out: 80, cache_read: 1000, cache_write: 0 }
    },
    {
      id: 'narr-1',
      seq: 6,
      role: 'assistant',
      kind: 'text',
      text: 'Almost done...',
      usage: { model: 'claude-sonnet-4-5[1m]', in: 100, out: 40, cache_read: 0, cache_write: 0 }
    },
    {
      id: 'a-final',
      seq: 7,
      role: 'assistant',
      kind: 'text',
      text: 'Root cause fixed.',
      usage: { model: 'claude-sonnet-4-5[1m]', in: 300, out: 150, cache_read: 0, cache_write: 0 }
    },
    { id: 'dur-1', seq: 8, role: 'system', kind: 'turn_duration', turn_duration: { duration_ms: 2100 } },
    { id: 'u-2', seq: 9, role: 'user', kind: 'text', text: 'Next question' },
    {
      id: 'a-2',
      seq: 10,
      role: 'assistant',
      kind: 'text',
      text: 'Done.',
      usage: { model: 'claude-sonnet-4-5', in: 60000, out: 100, cache_read: 5000, cache_write: 0 }
    }
  ];

  const lookup = wave38Support.computeMessageExchangeUsages(items);
  assert.equal(lookup.byAnswerId.has('narr-1'), false, 'partial narration pill must be suppressed');
  const firstAgg = lookup.byAnswerId.get('a-final');
  assert.ok(firstAgg, 'final exchange answer must hold aggregated usage');
  assert.equal(firstAgg.input, 2300); // 1000 + 500 + 400 (max sub-1) + 100 + 300
  assert.equal(firstAgg.output, 570); // 100 + 200 + 80 + 40 + 150
  assert.equal(firstAgg.cacheRead, 51000);
  assert.equal(firstAgg.firstRound, true);
  assert.equal(firstAgg.lowCache, false);
  assert.equal(firstAgg.durationMs, 2100);
  assert.equal(firstAgg.models.length, 2);

  // resolveEffectiveReplyUsage clears stale item usage on non-answer narration while preserving aggregated answer usage
  assert.equal(
    wave38Support.resolveEffectiveReplyUsage(
      { id: 'narr-1', itemId: 'narr-1', role: 'assistant', replyUsage: { input: 100, output: 40 } },
      lookup
    ),
    null
  );
  assert.equal(
    wave38Support.resolveEffectiveReplyUsage(
      { id: 'a-final', itemId: 'a-final', role: 'assistant', replyUsage: { input: 300, output: 150 } },
      lookup
    )?.input,
    2300
  );
  assert.equal(
    wave38Support.resolveEffectiveReplyUsage(
      { id: 'legacy-msg', role: 'assistant', replyUsage: { input: 42, output: 10 } },
      lookup
    )?.input,
    42
  );

  // Round 2 has non-first uncached prompt > 50k -> lowCache: true
  const secondAgg = lookup.byAnswerId.get('a-2');
  assert.ok(secondAgg);
  assert.equal(secondAgg.firstRound, false);
  assert.equal(secondAgg.lowCache, true);

  // Array-form rawUsage respects entry.first === true
  const arrayFirst = diagnostics.parseReplyTokenUsage([
    { model: 'claude-sonnet-4-5', in: 60000, out: 100, cache_read: 5000, cache_write: 0, first: true }
  ]);
  assert.ok(arrayFirst);
  assert.equal(arrayFirst.firstRound, true);
  assert.equal(arrayFirst.lowCache, false);

  const arrayNonFirst = diagnostics.parseReplyTokenUsage([
    { model: 'claude-sonnet-4-5', in: 60000, out: 100, cache_read: 5000, cache_write: 0 }
  ]);
  assert.ok(arrayNonFirst);
  assert.equal(arrayNonFirst.firstRound, false);
  assert.equal(arrayNonFirst.lowCache, true);

  // [1m] & Bedrock/Vertex ID normalization + display preservation + base-catalog fallback
  assert.equal(
    diagnostics.bareDiagnosticModelId('us.anthropic.claude-sonnet-4-5-20250929-v1:0[1m]'),
    'claude-sonnet-4-5[1m]'
  );
  assert.equal(
    diagnostics.bareDiagnosticModelId('eu.anthropic.claude-opus-4-5-20251101@20251101'),
    'claude-opus-4-5'
  );
  assert.equal(diagnostics.replyCostModelDisplayName('claude-sonnet-4-5[1m]'), 'Sonnet 4.5');
  const {modelContextSize} = await import('../entry/src/main/ets/core/ModelDisplay.ts');
  assert.equal(modelContextSize('claude-sonnet-4-5[1m]'), '1M');

  const catalog = diagnostics.parseCatalogPricesResponse({
    models: [
      { id: 'claude-sonnet-4-5', price: { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 } },
      { id: 'claude-haiku-4-5', price: { input: 1, output: 5, cache_read: 0.1, cache_write: 1.25 } }
    ]
  });
  const multiVm = diagnostics.buildReplyCostViewModel(firstAgg, { isPersonaReply: true, catalogPrices: catalog });
  assert.ok(multiVm.totalCostLabel && multiVm.totalCostLabel.startsWith('$'));
  assert.equal(multiVm.modelCosts.length, 2);
  assert.ok(multiVm.modelCosts.some((m) => m.displayName === 'Sonnet 4.5'));
  assert.ok(multiVm.modelCosts.some((m) => m.displayName === 'Haiku 4.5'));
});

test('12. Bug 6: Carryover failed status, openTodo supervised cross-origin, onForeground inline paste refresh, markdownCodeSelection UTF-16 offset', async () => {
  // Carryover 'failed' localization across all 4 locales and its presentation mapping.
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const table = Object.fromEntries(readResource(locale, 'wave38a_chat_polish.json').string.map((e) => [e.name, e.value]));
    assert.ok(table.carryover_handover_status_failed && table.carryover_handover_status_failed.length > 0, `${locale} failed status`);
  }
  const cardsSrc = readEts('components/AssistantApprovalCard.ets');
  assert.match(cardsSrc, /status === 'failed'[\s\S]{0,80}'carryover_handover_status_failed'/);
  assert.match(cardsSrc, /status === 'failed'[\s\S]{0,40}Colors\.danger/);

  // AssistantFeedModel.openTodo allows supervised cross-origin todos while rejecting non-supervised foreign ones
  const wireMod = await loadWave38EtsModule('models/Wire.ets');
  const feedMod = await loadWave38EtsModule('models/AssistantFeed.ets');
  const { AssistantFeedModel } = feedMod;
  const h = makeMockFeedHarness({
    wireMod,
    handler: ({ path }) => {
      if (path.includes('/feed?')) {
        return { items: [], plans: {}, task_cards: [], views: {}, view_actions: {}, view_blocks: [], next_cursor: '' };
      }
      if (path.includes('/todos?')) {
        return {
          todos: [
            {
              id: 'todo-sup',
              manager: 'mgr-1',
              origin: 'conv-other',
              supervised: true,
              title: 'Cross-origin supervised',
              agents: [{ machine_id: 'mac-1', session_id: 'sess-1' }]
            },
            {
              id: 'todo-foreign',
              manager: 'mgr-1',
              origin: 'conv-other',
              supervised: false,
              title: 'Foreign private',
              agents: [{ machine_id: 'mac-1', session_id: 'sess-2' }]
            }
          ]
        };
      }
      return {};
    }
  });
  const feed = new AssistantFeedModel();
  await feed.open(h.model, h.row);
  assert.ok(feed.openTodo('todo-sup'), 'supervised cross-origin todo should open');
  assert.equal(feed.openTodo('todo-foreign'), undefined, 'unsupervised foreign todo must still be blocked');

  // NativeClipboardOffer.onForeground refreshes inline metadata when inlineComposerFocused === true
  let pasteCount = 5;
  let pasteHasImage = false;
  const clipboardMod = await loadWave38EtsModule('platform/NativeClipboardOffer.ets', {
    '@kit.AbilityKit': {},
    '@kit.ArkData': {
      preferences: {
        async getPreferences() {
          return {
            getSync(_k, d) { return d; },
            putSync() {},
            async flush() {}
          };
        }
      }
    },
    '@kit.BasicServicesKit': {
      pasteboard: {
        Pattern: { URL: 0, HTTP_URL: 1, EMAIL_ADDRESS: 2, NUMBER: 3, FLIGHT_NUMBER: 4 },
        MIMETYPE_PIXELMAP: 'app/pixelmap',
        getSystemPasteboard() {
          return {
            getChangeCount() { return pasteCount; },
            hasDataSync() { return true; },
            getMimeTypes() { return pasteHasImage ? ['app/pixelmap'] : ['text/plain']; },
            async detectPatterns() { return []; },
            async getData() {
              return {
                getPrimaryMimeType() { return pasteHasImage ? 'app/pixelmap' : 'text/plain'; },
                getPrimaryText() { return 'hello'; }
              };
            }
          };
        }
      }
    }
  });
  const clip = new clipboardMod.NativeClipboardOfferWatcher();
  clip.setInlineComposerFocus(true);
  await clip.refreshInlineMetadata();
  assert.equal(clip.inlineChangeCount, 5);
  assert.equal(clip.inlineKind, 'text');

  pasteCount = 6;
  pasteHasImage = true;
  await clip.onForeground({ machines: [], connected: true, demo: false, profile: { manager: 'mgr-1' } });
  assert.equal(clip.inlineChangeCount, 6);
  assert.equal(clip.inlineKind, 'image');

  // markdownCodeSelection appends exact rendered shortened label so copy/quote UTF-16 offsets stay aligned
  const selMd = 'Look at [src/auth/login.ts:42](src/auth/login.ts:42) and [src/pages/login.ts](src/pages/login.ts) 与`x` next.';
  const selBlocks = markdownCore.parseMarkdown(selMd);
  const shortLabels = markdownCore.collectMessageShortFileLabels(selBlocks, '/repo', false);
  const renderedStripped = 'Look at auth/login.ts:42 and pages/login.ts 与x next.';
  // +1 UTF-16 slot for the CJK gapBefore padding spacer between '与' and inline code 'x'
  const selectionText = markdownCore.markdownCodeSelection(
    selBlocks[0].inlines,
    0,
    renderedStripped.length + 1,
    false,
    '/repo',
    false,
    shortLabels,
    false
  );
  assert.equal(selectionText, renderedStripped);
  const nextStart = renderedStripped.indexOf('next.') + 1;
  assert.equal(
    markdownCore.markdownCodeSelection(
      selBlocks[0].inlines,
      nextStart,
      renderedStripped.length + 1,
      false,
      '/repo',
      false,
      shortLabels,
      false
    ),
    undefined
  );
  assert.equal(
    markdownCore.markdownCodeSelection(
      selBlocks[0].inlines,
      renderedStripped.indexOf('auth/login.ts:42'),
      renderedStripped.indexOf('x') + 2,
      false,
      '/repo',
      false,
      shortLabels,
      false
    ),
    'auth/login.ts:42 and pages/login.ts 与x'
  );
  assert.equal(markdownCore.isOptionValuePrefix, undefined, 'unused export isOptionValuePrefix should be removed');

  // Confirm Conversation.ets remains cleanly under the 7050-line budget
  const convSrc = readEts('components/Conversation.ets');
  assert.ok(convSrc.split('\n').length < 7050, `Conversation.ets line count ${convSrc.split('\n').length} >= 7050`);
});
