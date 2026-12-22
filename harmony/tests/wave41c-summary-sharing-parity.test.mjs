import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync, statSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.')) {
      return { url: 'wave41c-kit:///' + encodeURIComponent(specifier), shortCircuit: true };
    }
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      const parentPath = fileURLToPath(context.parentURL);
      const raw = resolve(dirname(parentPath), specifier);
      for (const cand of [raw, raw + '.ets', raw + '.ts', raw + '/index.ets', raw + '/index.ts']) {
        if (existsSync(cand) && statSync(cand).isFile()) {
          return { url: pathToFileURL(cand).href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wave41c-kit:///')) {
      return { format: 'module', source: 'export default {};', shortCircuit: true };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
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

async function loadFeedModule() {
  const wireMod = await import('../entry/src/main/ets/models/Wire.ets');
  const feedMod = await import('../entry/src/main/ets/models/AssistantFeed.ets');
  return { wireMod, feedMod };
}

const pinnedModel = await import('../entry/src/main/ets/core/PinnedProgressModel.ts');
const agentSharing = await import('../entry/src/main/ets/core/AgentSharing.ts');

// ============================================================================
// Part 1: #25615 / #25573 / #24076 Progress Summary in Capsule Row
// ============================================================================

test('Wave41C Part1: Summary entry_count, needsLook, tie-breaking, and transcript resolution', () => {
  const views = pinnedModel.mergePinnedAwareViews({}, {
    'view/old': {
      id: 'view/old',
      conversation: 'conv-1',
      version: 1,
      pin: 'top',
      needs_look: false,
      title: 'Old summary',
      entry_count: 2,
      sections: [{ id: 'done', title: 'Done', items: [{ id: '1' }] }]
    },
    'view/cur': {
      id: 'view/cur',
      conversation: 'conv-1',
      version: 2,
      created_at: 100,
      pin: 'top',
      needs_look: true,
      entry_count: 5,
      counts: [
        { label: 'Needs you', count: 2, color: 'accent' },
        { label: 'Running', count: 3, color: 'purple' },
        { label: 'Ignored', count: 0, color: 'muted' },
        { label: 'Done', count: 1, color: 'positive' },
        { label: 'Waiting', count: 4, color: 'orange' },
        { label: 'Extra', count: 9, color: 'red' }
      ],
      view: {
        title: 'Task Pulse',
        entry_count: 5,
        sections: [
          { key: 'status', items: [{ type: 'text', text: 'Updated 18:38' }] },
          { id: 'done', title: 'Done', items: [{ id: 'a' }, { id: 'b' }] },
          { id: 'needs_you', title: 'Needs you', items: [{ id: 'c' }] }
        ]
      }
    }
  }, 'conv-1');

  const top = pinnedModel.selectPinnedTopView(views, 'conv-1');
  assert.ok(top);
  assert.equal(top.id, 'view/cur');
  assert.equal(top.title, 'Task Pulse');
  assert.equal(top.status, 'Updated 18:38');
  assert.equal(top.needsLook, true);
  assert.equal(top.entryCount, 5);
  assert.equal(pinnedModel.summaryEntryCount(top), 5);
  assert.equal(pinnedModel.summaryIsNew(top), true);
  assert.equal(pinnedModel.shouldSendSummaryOpened(top), true);
  assert.equal(pinnedModel.summaryTrayHeaderText('Task Pulse', 5), 'Task Pulse · 5');
  assert.equal(pinnedModel.summaryTrayHeaderText('Task Pulse', null), 'Task Pulse');
  assert.equal(top.counts.length, 4);

  // Same-version live push clearing needs_look and updating entry_count
  const updatedViews = pinnedModel.mergePinnedAwareViews(views, {
    'view/cur': {
      id: 'view/cur',
      conversation: 'conv-1',
      version: 2,
      pin: 'top',
      needs_look: false,
      entry_count: 0,
      view: {
        title: 'Task Pulse',
        entry_count: 0,
        sections: [{ key: 'status', items: [{ type: 'text', text: 'No new progress.' }] }]
      }
    }
  }, 'conv-1');
  const olderHubTop = pinnedModel.selectPinnedTopView(updatedViews, 'conv-1');
  assert.ok(olderHubTop);
  assert.equal(olderHubTop.needsLook, false);
  // 0 / missing entry_count never falls back to counting rows client-side
  assert.equal(pinnedModel.summaryEntryCount(olderHubTop), null);
  assert.equal(pinnedModel.shouldSendSummaryOpened(olderHubTop), false);
  assert.equal(pinnedModel.SUMMARY_BORDER_MEDIUM, 1.5);

  // Transcript resolution: active pin=top card resolves to SummaryLine, older replaced card does NOT
  const curFeedItem = { id: 'feed-2', kind: 'view', ref: 'view/cur', body: { view: { id: 'view/cur' } } };
  const oldFeedItem = { id: 'feed-1', kind: 'view', ref: 'view/old', body: { view: { id: 'view/old' } } };
  assert.equal(pinnedModel.resolveTranscriptSummaryView(curFeedItem, updatedViews, 'conv-1')?.id, 'view/cur');
  assert.equal(pinnedModel.resolveTranscriptSummaryView(oldFeedItem, updatedViews, 'conv-1'), null);
});

test('Wave41C Part1: AssistantFeedModel opened action fires only while needs_look === true with UUID and no local override', async () => {
  const { wireMod, feedMod } = await loadFeedModule();
  const { AssistantFeedModel } = feedMod;
  const { ResourceRow } = wireMod;
  const calls = [];
  let failNextAction = false;

  const currentViews = {
    'view/1': {
      id: 'view/1',
      conversation: 'c1',
      version: 1,
      pin: 'top',
      needs_look: true,
      entry_count: 3,
      title: 'Today',
      sections: [{ key: 'status', items: [{ type: 'text', text: '18:38 Updated' }] }]
    }
  };

  const repo = {
    owner: 'mgr-1',
    async call(path, method, body) {
      calls.push({ path, method, body });
      if (path.includes('/actions') && failNextAction) {
        const err = new Error('Conflict');
        err.status = 409;
        throw err;
      }
      if (path.includes('/feed?')) {
        return { items: [], plans: {}, task_cards: [], views: currentViews, view_actions: {}, view_blocks: [], next_cursor: '' };
      }
      return { ok: true };
    }
  };
  const row = new ResourceRow('c1', 'Main', 'conversation');
  row.manager = 'mgr-1';
  const client = {
    profile: { id: 'acc-1', manager: 'mgr-1' },
    sessions: [],
    machines: [],
    owns: () => true,
    connectionGeneration: () => 1,
    scope: () => 'scope-1',
    target: () => 'c1',
    repo: () => repo,
    canApprove: () => true,
    operationBlocked: () => false,
    machineName: (id) => id,
    observeEvents: () => () => {},
    selected: { kind: 'conversation', id: 'c1' },
    mainId: 'c1'
  };

  const feed = new AssistantFeedModel();
  await feed.open(client, row);

  // 1st open when needs_look === true -> posts opened with UUID, does NOT overwrite needs_look locally
  await feed.markPinnedCardOpened('view/1');
  const firstActionCalls = calls.filter((c) => c.path.includes('/actions'));
  assert.equal(firstActionCalls.length, 1);
  assert.equal(firstActionCalls[0].body.action, 'opened');
  assert.match(firstActionCalls[0].body.client_msg_id, /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  assert.equal(feed.views['view/1'].needs_look, true, 'must never persist local needs_look override');

  // 2nd open while still needs_look === true -> fresh UUID, ignores 409 error cleanly
  failNextAction = true;
  await feed.markPinnedCardOpened('view/1');
  const actionCalls = calls.filter((c) => c.path.includes('/actions'));
  assert.equal(actionCalls.length, 2);
  assert.notEqual(actionCalls[0].body.client_msg_id, actionCalls[1].body.client_msg_id);

  // Hub pushes updated view without needs_look -> subsequent open sends nothing
  feed.mergeViews({
    'view/1': {
      id: 'view/1',
      conversation: 'c1',
      version: 1,
      pin: 'top',
      needs_look: false,
      entry_count: 3,
      title: 'Today',
      sections: []
    }
  });
  await feed.markPinnedCardOpened('view/1');
  assert.equal(calls.filter((c) => c.path.includes('/actions')).length, 2);

  // requestSummaryTray updates sequence & conversation
  assert.equal(feed.summaryTrayRequestSeq, 0);
  feed.requestSummaryTray('c1');
  assert.equal(feed.summaryTrayRequestSeq, 1);
  assert.equal(feed.summaryTrayRequestConversation, 'c1');
});

test('Wave41C Part1: UI sources replace sticky top card with Summary capsule entry, Summary tray, and transcript SummaryLine', () => {
  const convSrc = readEts('components/Conversation.ets');
  const convLines = convSrc.split('\n').length;
  assert.ok(convLines < 7050, `Conversation.ets line count ${convLines} must remain < 7050`);
  for (const source of [convSrc, readEts('components/ConversationTranscriptList.ets'), readEts('components/ConversationMessageRow.ets'), readEts('components/ConversationStreamOverlay.ets')]) {
    assert.doesNotMatch(source, /PinnedProgressCard/);
    assert.doesNotMatch(source, /chat\.pinned\.progress\.slot/);
  }

  const cardsSrc = readEts('components/AssistantCards.ets') + '\n' + readEts('components/AssistantTrayPanel.ets');
  assert.match(cardsSrc, /if \(this\.hasSummaryEntry\(\)\) this\.summaryEntry\(\)/);
  assert.match(cardsSrc, /\.id\('chat\.tasks\.summary'\)/);
  const chip = readEts('components/AssistantApprovalCard.ets');
  assert.match(cardsSrc, /summaryEntryContent\(this\.environment,/);
  assert.match(chip, /\.id\('chat\.tasks\.summary\.new'\)/);
  assert.match(chip, /Colors\.ai/);
  assert.match(cardsSrc, /SUMMARY_BORDER_MEDIUM/);
  assert.match(cardsSrc, /Colors\.ai/);
  assert.match(cardsSrc, /tr\('summary_entry_new'\)/);
  assert.match(cardsSrc, /if \(this\.trayBucket !== 'summary'\)/);
  assert.match(cardsSrc, /\.id\('action-tray\.summary-status'\)/);
  assert.match(cardsSrc, /stripLeadingStatus:\s*true/);
  assert.match(cardsSrc, /SummaryLine\(/);
  assert.match(cardsSrc, /this\.feed\.requestSummaryTray\(/);
  assert.match(cardsSrc, /@Monitor\('feed\.summaryTrayRequestSeq'\)/);

  const lineSrc = readEts('components/PinnedProgressCard.ets');
  assert.match(lineSrc, /export struct SummaryLine/);
  assert.match(lineSrc, /export function semanticCountInk/);
  assert.match(lineSrc, /alignContent:\s*FlexAlign\.Center/);
  assert.match(lineSrc, /this\.view\.counts\.slice\(0,\s*4\)/);
  assert.match(lineSrc, /minHeight:\s*Tokens\.touch/);
  assert.match(lineSrc, /tr\('summary_open_title'\)/);
  assert.doesNotMatch(lineSrc, /#[0-9A-Fa-f]{6}/);
});

// ============================================================================
// Part 2: #25614 Share Sheet Alignment (#25543, #25558, #25560, #25568)
// ============================================================================

test('Wave41C Part2 (#25543): One-tap create, HTTP-only transport warning ack, and simplified claim', () => {
  // No HTTPS or ackNeeded=false acknowledgement payload
  assert.equal(agentSharing.requiresShareTransportAck({
    catalogRequiresAck: false,
    detailRequiresAck: false,
    previewRequiresAck: false,
    isCreate: true
  }), false);

  assert.equal(agentSharing.requiresShareTransportAck({
    catalogRequiresAck: true,
    isCreate: true
  }), true);

  assert.equal(agentSharing.requiresShareTransportAck({
    detailRequiresAck: true,
    isCreate: false,
    isWidening: false
  }), false);

  assert.equal(agentSharing.requiresShareTransportAck({
    previewRequiresAck: true,
    isCreate: false,
    isWidening: true
  }), true);

  const noAckCreate = agentSharing.buildShareCreatePayload({
    clientRequestId: 'req-1',
    machineId: 'm1',
    sessionId: 's1',
    snapshotId: 'snap-1',
    snapshotVersion: '1',
    selection: { mode: 'all' },
    includeFuture: false,
    showTools: false,
    openAt: 'start',
    targetKind: 'assistant',
    expiresInDays: 7,
    insecureTransportAck: false
  });
  assert.equal(noAckCreate.acknowledgement, undefined);
  assert.equal(noAckCreate.open_at, 'start');

  const httpAckCreate = agentSharing.buildShareCreatePayload({
    clientRequestId: 'req-2',
    machineId: 'm1',
    sessionId: 's1',
    snapshotId: 'snap-1',
    snapshotVersion: '1',
    selection: { mode: 'all' },
    includeFuture: true,
    showTools: true,
    openAt: 'latest',
    targetKind: 'agent',
    expiresInDays: 3,
    insecureTransportAck: true
  });
  assert.deepEqual(httpAckCreate.acknowledgement, { insecure_transport: true });
  assert.equal(httpAckCreate.open_at, 'latest');

  // Simplified claim: no preview endpoint/parser, posts { confirmed: true }
  assert.equal(agentSharing.parseOwnershipClaimPreview, undefined);
  assert.equal(agentSharing.ownershipClaimPath('m1', 's/1'), '/api/v1/sessions/m1/s%2F1/ownership-claim');
  assert.deepEqual(agentSharing.buildOwnershipClaimConfirmPayload(), { confirmed: true });
});

test('Wave41C Part2 (#25560): Safe Markdown link filtering, lossless excerpt rendering, compact summary, and desc preview prepend', () => {
  assert.equal(agentSharing.isSafeShareLink('https://example.com/docs/path?q=1#s'), true);
  assert.equal(agentSharing.isSafeShareLink('http://localhost:3000/test'), true);
  assert.equal(agentSharing.isSafeShareLink('javascript:alert(1)'), false);
  assert.equal(agentSharing.isSafeShareLink('data:text/html,<script>alert(1)</script>'), false);
  assert.equal(agentSharing.isSafeShareLink('file:///etc/passwd'), false);
  assert.equal(agentSharing.isSafeShareLink('mailto:user@example.com'), false);
  assert.equal(agentSharing.isSafeShareLink('https://user:secret@example.com/path'), false);

  const dirty = [
    '# Heading ![avatar](https://evil.com/a.png)',
    '[Click](javascript:alert(1)) and [Safe](https://persona.dev/help)',
    '<script>bad()</script> and <mailto:me@example.com>',
    'Inline `[stay](javascript:ignore)`',
    '[x]: javascript:alert(2)',
    '```mermaid',
    'graph TD; A-->B;',
    '```'
  ].join('\n');
  const clean = agentSharing.sanitizeShareMarkdown(dirty);
  assert.ok(clean.includes('[avatar]'));
  assert.ok(!clean.includes('https://evil.com/a.png'));
  assert.ok(clean.includes('Click and [Safe](https://persona.dev/help)'));
  assert.ok(!clean.includes('[Click](javascript:alert(1))'));
  assert.ok(clean.includes('&lt;script&gt;'));
  assert.ok(clean.includes('`[stay](javascript:ignore)`'));
  assert.ok(!clean.includes('[x]: javascript:alert(2)'));
  assert.ok(clean.includes('```text'));
  assert.ok(!clean.includes('```mermaid'));

  assert.equal(
    agentSharing.compactShareExcerpt('# Heading Title\n> Quoted reply\n- Bullet item'),
    '# Heading Title\n> Quoted reply\n- Bullet item'
  );
  assert.equal(agentSharing.omissionLabelKey('unsupported_content'), 'share_omit_unsupported_content');

  // Preview paths use limit=25 & order=desc, omit open_at from preview body, and prepend older batches
  assert.equal(
    agentSharing.sharePreviewPath('assistant', 'm1', 'c1'),
    '/api/v1/assistant-shares/conversations/m1/c1/share-preview?limit=25&order=desc'
  );
  assert.equal(
    agentSharing.sharePreviewPath('agent', 'm1', 's1', 'pv-1', 'cur-2'),
    '/api/v1/sessions/m1/s1/share-preview/pv-1?cursor=cur-2&limit=25&order=desc'
  );

  const previewBody = agentSharing.buildSharePreviewPayload({
    operation: 'create',
    snapshotId: 'snap-1',
    snapshotVersion: '1',
    selection: { mode: 'all' },
    includeFuture: false,
    showTools: false,
    targetKind: 'assistant',
    expiresInDays: 7
  });
  assert.equal('open_at' in previewBody, false);

  const page1 = agentSharing.parseSharePreview({
    preview_id: 'pv-1',
    policy_version: 2,
    selected_count: 50,
    messages: [{ message_id: 'm3', role: 'user', text: 'newest' }],
    next_cursor: 'cur-1'
  });
  const page2 = agentSharing.parseSharePreview({
    preview_id: 'pv-1',
    policy_version: 2,
    selected_count: 50,
    messages: [{ message_id: 'm1', role: 'user', text: 'older' }, { message_id: 'm3', role: 'user', text: 'newest' }],
    next_cursor: null
  });
  const merged = agentSharing.mergePreviewPage(page1, page2);
  assert.deepEqual(merged.messages.map((m) => m.message_id), ['m1', 'm3']);
  assert.equal(merged.next_cursor, null);

  // Older hub fallback for compact summary
  const legacyCatalog = agentSharing.parseShareCatalog({
    can_share: true,
    total_messages: 4,
    messages: [
      { message_id: 'm1', role: 'user', text: '1' },
      { message_id: 'm2', role: 'assistant', text: '2' },
      { message_id: 'm3', role: 'user', text: '3' },
      { message_id: 'm4', role: 'assistant', text: '4' }
    ]
  });
  assert.deepEqual(
    agentSharing.compactSummaryRecentMessages(legacyCatalog).map((m) => m.message_id),
    ['m2', 'm3', 'm4']
  );
});

test('Wave41C Part2 (#25558 & #25568): issueLink quiet degradation, public_url retention, and open_at persistence rules', () => {
  assert.equal(agentSharing.SHARE_OPEN_AT_STORAGE, 'persona_share_open_at');
  const legacyMeta = agentSharing.parseShareMetadata({
    share_id: 'sh-legacy',
    revision: 1,
    content_version: 1,
    selection: { mode: 'all', count: 5 },
    status: 'active',
    publication_status: 'frozen'
  });
  assert.equal(legacyMeta.public_url, undefined);
  assert.equal(legacyMeta.open_at, undefined);
  assert.equal(agentSharing.effectiveShareOpenAt(legacyMeta), 'start');

  // open_at only edits without triggering widening or content_version requirement
  assert.equal(agentSharing.isWideningShareEdit({
    target: legacyMeta,
    replacingSelection: false,
    includeFuture: false,
    showTools: false,
    targetKind: 'assistant'
  }), false);

  assert.equal(agentSharing.shareIssueLinkPath('assistant', 'sh-legacy'), '/api/v1/assistant-shares/sh-legacy/link');
  assert.equal(agentSharing.shareIssueLinkPath('agent', 'sh-legacy'), '/api/v1/agent-shares/sh-legacy/link');
  assert.equal(agentSharing.isMissingShareEndpointError({ status: 404, code: 'route_not_found' }), true);
  assert.equal(agentSharing.isMissingShareEndpointError({ status: 405, code: 'method_not_allowed' }), true);
  assert.equal(agentSharing.isMissingShareEndpointError({ status: 500, code: 'internal_error' }), false);

  const issued = agentSharing.parseShareIssueLinkResponse({
    share: { share_id: 'sh-legacy', revision: 2, status: 'active' },
    public_url: 'https://hub.example/s/recovered',
    preserved_previous: true
  });
  const updatedList = agentSharing.mergeExistingShareLink([legacyMeta], 'sh-legacy', issued);
  assert.equal(updatedList[0].public_url, 'https://hub.example/s/recovered');

  const sheetSrc = readEts('components/AgentSharingSheet.ets');
  assert.match(sheetSrc, /SHARE_OPEN_AT_STORAGE/);
  assert.match(sheetSrc, /saveStoredOpenAt/);
  assert.match(sheetSrc, /if \(this\.phase === 'form'\)/);
  assert.match(sheetSrc, /share_created_recoverable_notice/);
  assert.doesNotMatch(sheetSrc, /share_created_once_notice/);
  assert.match(sheetSrc, /isMissingShareEndpointError/);
  assert.match(sheetSrc, /systemShare\.ShareController/);
  assert.match(sheetSrc, /MarkdownText\(/);
  assert.doesNotMatch(sheetSrc, /parseOwnershipClaimPreview/);
  assert.doesNotMatch(sheetSrc, /#[0-9A-Fa-f]{6}/);
  assert.match(sheetSrc, /alignContent:\s*FlexAlign\.Center/);
});

test('Wave41C Localization: 4-locale wave41_summary_sharing.json parity and required exact strings', () => {
  const byLocale = {};
  for (const loc of LOCALES) {
    byLocale[loc] = readResource(loc, 'wave41_summary_sharing.json').string;
  }
  const baseKeys = byLocale.base.map((item) => item.name);
  assert.ok(baseKeys.length >= 45);
  for (const loc of LOCALES) {
    const keys = byLocale[loc].map((item) => item.name);
    assert.deepEqual(keys, baseKeys, `Key mismatch in ${loc}/wave41_summary_sharing.json`);
  }

  const mapOf = (loc) => Object.fromEntries(byLocale[loc].map((i) => [i.name, i.value]));
  const base = mapOf('base');
  const en = mapOf('en_US');
  const zh = mapOf('zh_CN');
  const ja = mapOf('ja_JP');

  assert.equal(base.summary_entry_title, 'Summary');
  assert.equal(en.summary_entry_title, 'Summary');
  assert.equal(zh.summary_entry_title, '汇总');
  assert.equal(ja.summary_entry_title, 'まとめ');

  assert.equal(base.summary_entry_new, 'New');
  assert.equal(zh.summary_entry_new, '有新情况');
  assert.equal(ja.summary_entry_new, '新着あり');

  assert.equal(base.summary_open_title, 'Open “{title}”');
  assert.equal(zh.summary_open_title, '打开「{title}」');
  assert.equal(ja.summary_open_title, '「{title}」を開く');

  assert.equal(base.summary_empty, 'No summary yet.');
  assert.equal(zh.summary_empty, '还没有汇总。');
  assert.equal(ja.summary_empty, 'まとめはまだありません。');

  // Verify non-empty translations in all locales
  for (const loc of ['zh_CN', 'ja_JP']) {
    for (const item of byLocale[loc]) {
      assert.ok(item.value && item.value.trim().length > 0, `Empty value for ${item.name} in ${loc}`);
    }
  }
});

test('Wave41C Review Fixes: sub-page Back chrome, ConversationLine summaryViewKey, ISO created_at tie-break, older-Hub 404 retryable, and HTML attributes', async () => {
  // Blocking 1: AssistantViewCard preserves Back button when pageStack.length > 0 even with showTitle: false
  const viewCardSrc = readEts('components/AssistantViewCard.ets');
  assert.match(viewCardSrc, /\(this\.showTitle \|\| this\.presentation\.pageStack\.length > 0\)/);
  assert.match(viewCardSrc, /\(this\.showTitle \|\| p\.pageStack\.length > 0\)/);

  // Blocking 2: ConversationLine.same invalidatesRepeat rows when summaryViewKey changes
  const convSrc = readEts('components/Conversation.ets');
  const readingSrc = readEts('models/ConversationTranscriptReading.ets');
  assert.match(readingSrc, /summaryViewKey:\s*string\s*=\s*''/);
  assert.match(readingSrc, /a\.summaryViewKey === b\.summaryViewKey/);
  assert.match(readEts('models/ConversationMessages.ets'), /line\.summaryViewKey = .*lineSummaryViewKey\(/);
  assert.ok(convSrc.split('\n').length < 7050);

  const feedItem = { id: 'feed-1', kind: 'view', ref: 'view/cur' };
  const baseViews = {
    'view/cur': {
      id: 'view/cur',
      conversation: 'conv-1',
      version: 2,
      pin: 'top',
      needs_look: true,
      entry_count: 3,
      title: 'Pulse',
      counts: [{ label: 'Open', count: 2, color: 'accent' }]
    }
  };
  const clearedViews = {
    'view/cur': { ...baseViews['view/cur'], needs_look: false, entry_count: 2 }
  };
  const retiredViews = {
    'view/cur': { ...baseViews['view/cur'], pin: '' }
  };
  const k1 = pinnedModel.lineSummaryViewKey(feedItem, baseViews, 'conv-1');
  const k2 = pinnedModel.lineSummaryViewKey(feedItem, clearedViews, 'conv-1');
  const k3 = pinnedModel.lineSummaryViewKey(feedItem, retiredViews, 'conv-1');
  assert.ok(k1.length > 0);
  assert.notEqual(k1, k2);
  assert.equal(k3, '');

  // Blocking 3: ISO-8601 created_at breaks version ties in both selectPinnedTopView & AssistantFeedModel.pinnedTopView
  const tieViews = {
    'v/b': { id: 'v/b', conversation: 'c1', version: 3, pin: 'top', created_at: '2026-12-08T10:05:00Z', title: 'Newer ISO' },
    'v/a': { id: 'v/a', conversation: 'c1', version: 3, pin: 'top', created_at: '2026-12-08T09:00:00Z', title: 'Older ISO' },
    'v/c': { id: 'v/c', conversation: 'c1', version: 3, pin: 'top', created_at: '2026-12-08T08:00:00Z', title: 'Earlier Z-id' }
  };
  assert.equal(pinnedModel.selectPinnedTopView(tieViews, 'c1')?.id, 'v/b');

  const { feedMod } = await loadFeedModule();
  const feed = new feedMod.AssistantFeedModel();
  feed.conversationId = 'c1';
  feed.views = tieViews;
  assert.equal(feed.pinnedTopView()?.id, 'v/b');

  // Blocking 4: Older Hub 404 {"code":"not_found","retryable":false} degrades quietly while newer Hub 404 {"code":"not_found"} does not
  assert.equal(
    agentSharing.isMissingShareEndpointError({
      status: 404,
      code: 'not_found',
      rawBody: '{"code":"not_found","error":"Not found","retryable":false}'
    }),
    true
  );
  assert.equal(
    agentSharing.isMissingShareEndpointError({
      status: 404,
      code: 'not_found',
      rawBody: '{"code":"not_found","error":"Share not found"}'
    }),
    false
  );
  assert.equal(
    agentSharing.mapShareHttpCode({
      status: 404,
      code: 'not_found',
      rawBody: '{"code":"not_found","error":"Not found","retryable":false}'
    }, true),
    'hub_outdated'
  );
  assert.equal(
    agentSharing.mapShareHttpCode({
      status: 404,
      code: 'not_found',
      rawBody: '{"code":"not_found","error":"Share not found"}'
    }, true),
    'not_found'
  );

  // Minor 1: Attribute-bearing HTML tags are escaped cleanly without mangling math expressions
  const attrClean = agentSharing.sanitizeShareMarkdown('<a href="javascript:alert(1)">bad</a> <img src=x onerror=alert(1)> x < y > z');
  assert.ok(attrClean.includes('&lt;a href="javascript:alert(1)"&gt;bad&lt;/a&gt;'));
  assert.ok(attrClean.includes('&lt;img src=x onerror=alert(1)&gt;'));
  assert.ok(attrClean.includes('x < y > z'));

  // Minor 2 & 3: Replace selection control, editingMessages a11y, and HTTP banner >= 44vp/48vp touch height
  const sheetSrc = readEts('components/AgentSharingSheet.ets');
  assert.match(sheetSrc, /\.id\('agent_share\.edit\.replace'\)/);
  assert.match(sheetSrc, /if \(this\.editingReplacingSelection && this\.catalog\)/);
  assert.match(sheetSrc, /\.id\('agent_share\.edit\.msg\.' \+ m\.message_id\)/);
  assert.match(sheetSrc, /\.accessibilitySelected\(this\.editingRemovedIds\.includes\(m\.message_id\)\)/);
  assert.match(sheetSrc, /\.accessibilityText\(this\.roleLabel\(m\.role, this\.editingAgentLabel\) \+ ': ' \+ compactShareSnippet\(m\.text\)\)/);
  assert.match(sheetSrc, /this\.needsHttpRiskAck\(\)[^]*?\.constraintSize\(\{ minHeight: Tokens\.touch \}\)/);
});

