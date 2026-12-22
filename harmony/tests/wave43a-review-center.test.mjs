import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

const arktsStubSource = [
  "export const util = {",
  "  generateRandomUUID: () => 'uuid-w43a',",
  "  TextDecoder: { create: (_enc, opts) => ({ decodeToString: (bytes) => new TextDecoder('utf-8', opts).decode(bytes) }) }",
  "};"
].join('\n');

const transportStubSource = [
  "export class HttpFailure extends Error {",
  "  constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {",
  "    super(code);",
  "    this.status = status;",
  "    this.code = code;",
  "    this.resultUnknown = resultUnknown;",
  "    this.resultPending = resultPending;",
  "    this.userMessage = userMessage;",
  "    this.requestId = requestId;",
  "    this.todoId = todoId;",
  "    this.todoTitle = todoTitle;",
  "    this.todoUrl = todoUrl;",
  "    this.rawBody = rawBody;",
  "  }",
  "}",
  "export class EndpointConfig { constructor(baseUrl = '', hubId = 'hub-1', token = '', pin = '', managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }",
  "export class HubTransport { constructor(config) { this.config = config; } }"
].join('\n');

const hubRepoStubSource = [
  "export const segment = (v) => encodeURIComponent(String(v ?? ''));",
  "export class HubRepository {}"
].join('\n');

const clientStubSource = "export class ClientModel {} export const client = new ClientModel();";

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w43a:arkts', shortCircuit: true };
    if (specifier.startsWith('@kit.')) return { url: 'w43a:empty:' + encodeURIComponent(specifier), shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport')) {
      return { url: 'w43a:transport', shortCircuit: true };
    }
    if (specifier === './HubRepository' && context.parentURL?.endsWith('/models/ReviewCenterStore.ets')) {
      return { url: 'w43a:repo', shortCircuit: true };
    }
    if (specifier === './HubRepository' && context.parentURL?.endsWith('/models/RemoteDocument.ets')) {
      return { url: 'w43a:repo', shortCircuit: true };
    }
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/models/ReviewCenterStore.ets')) {
      return { url: 'w43a:client', shortCircuit: true };
    }
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      const parentPath = fileURLToPath(context.parentURL);
      const raw = resolve(dirname(parentPath), specifier);
      for (const cand of [raw, raw + '.ts', raw + '.ets']) {
        if (existsSync(cand) && statSync(cand).isFile()) {
          return { url: pathToFileURL(cand).href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w43a:arkts') return { format: 'module', source: arktsStubSource, shortCircuit: true };
    if (url === 'w43a:transport') return { format: 'module', source: transportStubSource, shortCircuit: true };
    if (url === 'w43a:repo') return { format: 'module', source: hubRepoStubSource, shortCircuit: true };
    if (url === 'w43a:client') return { format: 'module', source: clientStubSource, shortCircuit: true };
    if (url.startsWith('w43a:empty:')) return { format: 'module', source: 'export default {};', shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let src = readFileSync(new URL(url), 'utf8');
      src = src
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/@Computed\s+/g, '')
        .replace(/@Monitor\([^)]*\)\s*/g, '');
      return {
        format: 'module',
        source: stripTypeScriptTypes(src, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const reviewShares = await import(pathToFileURL(resolve(etsRoot, 'core/ReviewShares.ts')).href);
const storeMod = await import(pathToFileURL(resolve(etsRoot, 'models/ReviewCenterStore.ets')).href);
const remoteDocMod = await import(pathToFileURL(resolve(etsRoot, 'models/RemoteDocument.ets')).href);
const { Wire, ResourceRow } = await import(pathToFileURL(resolve(etsRoot, 'models/Wire.ets')).href);
const { HttpFailure } = await import('w43a:transport');

function makeMockClient({
  hubId = 'hub-1',
  baseUrl = 'https://hub.example',
  activeUrl = '',
  manager = 'owner-1',
  demo = false,
  connected = true,
  handler = async () => ({}),
  bytesHandler = async () => ({ data: new ArrayBuffer(0), contentType: 'application/octet-stream' })
} = {}) {
  let generation = 1;
  const listeners = new Set();
  const calls = [];
  const byteCalls = [];
  const repo = {
    transport: {
      async requestBytes(path, method = 'GET', body = undefined, contentType = '', opId = '', requestLimit = 0) {
        byteCalls.push({ path, method, body, contentType, opId, requestLimit });
        return await bytesHandler(path, method, body, contentType, opId, requestLimit);
      }
    },
    async call(path, method = 'GET', body = {}, _op = '', admit = undefined) {
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated', false);
      calls.push({ kind: 'call', path, method, body });
      return await handler(path, method, body);
    },
    async requestDirect(path, method = 'POST', body = {}) {
      calls.push({ kind: 'direct', path, method, body });
      return await handler(path, method, body);
    }
  };
  const model = {
    profile: { id: hubId, hubId, name: 'Test Hub', baseUrl, manager },
    demo,
    connected,
    language: 'en-US',
    scope: () => `${hubId}/${manager}`,
    connectionGeneration: () => generation,
    pairingRevision: () => 0,
    owns: (g, s) => g === generation && s === `${hubId}/${manager}`,
    activeRouteUrl: () => activeUrl || baseUrl,
    repo: () => repo,
    observeEvents(fn) {
      listeners.add(fn);
      return () => listeners.delete(fn);
    }
  };
  return {
    model,
    calls,
    byteCalls,
    bumpGeneration() {
      generation++;
    },
    emitEvent(type, payloadObj) {
      const payload = typeof payloadObj === 'string' ? payloadObj : JSON.stringify(payloadObj);
      for (const listener of listeners) listener(payload, type);
    }
  };
}

function makeSummary(overrides = {}) {
  return {
    id: 'rev-1',
    token_preview: 'tok1…',
    title: 'Design Spec',
    source_machine: 'mac-1',
    source_session: 'sess-1',
    source_item_id: '/repo/docs/spec.md',
    supersedes_snapshot_id: '',
    has_passcode: false,
    locked: false,
    status: 'active',
    expires_at: '2026-12-20T10:00:00Z',
    revoked_at: '',
    owner_seen_at: '2026-12-08T08:00:00Z',
    created_at: '2026-12-08T07:00:00Z',
    updated_at: '2026-12-08T09:00:00Z',
    comment_count: 2,
    unread_comment_count: 1,
    open_comment_count: 1,
    resolved_comment_count: 1,
    asset_count: 1,
    ...overrides
  };
}

test('ReviewShares API path builders, passcode validation, and URL/invite helpers match hub contract', () => {
  assert.equal(reviewShares.reviewSharesListPath(), '/api/v1/review-shares');
  assert.equal(
    reviewShares.reviewSharesListPath('box/1', 'sess/a'),
    '/api/v1/review-shares?source_machine=box%2F1&source_session=sess%2Fa'
  );
  assert.equal(reviewShares.reviewSharePath('rev/1'), '/api/v1/review-shares/rev%2F1');
  assert.equal(reviewShares.reviewShareSeenPath('rev-1'), '/api/v1/review-shares/rev-1/seen');
  assert.equal(reviewShares.reviewShareCommentsPath('rev-1'), '/api/v1/review-shares/rev-1/comments');
  assert.equal(reviewShares.reviewShareResolutionPath('rev-1', 'c-9'), '/api/v1/review-shares/rev-1/comments/c-9/resolution');
  assert.equal(reviewShares.reviewShareInvitesPath('rev-1'), '/api/v1/review-shares/rev-1/invites');
  assert.equal(reviewShares.reviewShareInvitePath('rev-1', 'inv-2'), '/api/v1/review-shares/rev-1/invites/inv-2');
  assert.equal(reviewShares.reviewShareDigestPath('rev-1'), '/api/v1/review-shares/rev-1/digest');

  assert.equal(reviewShares.validateReviewPasscode(''), true);
  assert.equal(reviewShares.validateReviewPasscode('   '), false);
  assert.equal(reviewShares.validateReviewPasscode('123'), false);
  assert.equal(reviewShares.validateReviewPasscode('1234'), true);
  assert.equal(reviewShares.validateReviewPasscode('口令'), true); // 6 UTF-8 bytes >= 4
  assert.equal(reviewShares.validateReviewPasscode('a'.repeat(129)), false);

  assert.equal(reviewShares.extractReviewTokenPath('/r/abc_123?foo=1'), '/r/abc_123');
  assert.equal(reviewShares.extractReviewTokenPath('https://hub.example/r/XYZ-99#sec-1'), '/r/XYZ-99');
  assert.equal(reviewShares.resolveReviewPublicUrl('https://hub.example/', '/r/abc_123'), 'https://hub.example/r/abc_123');
  assert.equal(reviewShares.resolveReviewPublicUrl('', '/r/abc_123'), '/r/abc_123');
  assert.equal(reviewShares.isSafeExternalReviewUrl('javascript:alert(1)'), false);
  assert.equal(reviewShares.isSafeExternalReviewUrl('https://hub.example/r/abc_123'), true);

  assert.equal(
    reviewShares.buildReviewInviteUrl('https://hub.example/r/tok?foo=1#h1', 'signed.abc'),
    'https://hub.example/r/tok?foo=1&inv=signed.abc'
  );
  assert.equal(
    reviewShares.buildReviewInviteUrl('https://hub.example/r/tok?inv=old', 'signed.new'),
    'https://hub.example/r/tok?inv=signed.new'
  );
  assert.equal(reviewShares.buildReviewInviteUrl('', 'signed.abc'), '?inv=signed.abc');
});

test('ReviewShares local asset extraction, unread counting, filtering, thread grouping, and Design System 5.8 time rule', () => {
  const md = [
    '# Architecture',
    '```markdown',
    '![ignored-in-fence](./img/fence.png)',
    '```',
    'Inline `![ignored-inline](./img/inline.png)` and [link](./img/diagram.svg)',
    '![diagram](./img/arch.png "Diagram")',
    '![remote](https://cdn.example/pic.png)',
    '![dup](./img/arch.png)',
    '<img src="../assets/flow.webp" alt="flow">'
  ].join('\n');
  assert.deepEqual(reviewShares.extractLocalReviewAssetRefs(md), ['./img/diagram.svg', './img/arch.png', '../assets/flow.webp']);
  assert.equal(
    reviewShares.resolveLocalReviewAssetPath('/repo/docs/spec.md', './img/arch.png'),
    '/repo/docs/img/arch.png'
  );
  assert.equal(
    reviewShares.resolveLocalReviewAssetPath('/repo/docs/spec.md', '../assets/flow.webp'),
    '/repo/assets/flow.webp'
  );
  const rewritten = reviewShares.rewriteReviewMarkdownAssets(md, [
    { id: 'a1', snapshot_id: 's1', original_ref: './img/arch.png', filename: 'arch-$1-$$.png', mime_type: 'image/png', size_bytes: 10, created_at: '' }
  ]);
  assert.equal(rewritten.includes('](arch-$1-$$.png "Diagram")'), true, 'should preserve literal $ signs in asset names');
  assert.equal(rewritten.includes('`![ignored-inline](./img/inline.png)`'), true, 'should skip inline code');
  assert.equal(rewritten.includes('![ignored-in-fence](./img/fence.png)'), true, 'should skip fenced code blocks');

  assert.equal(reviewShares.resolveAllowedReviewAssetMime('application/pdf', 'file.pdf'), '');
  assert.equal(reviewShares.resolveAllowedReviewAssetMime('image/png; charset=utf-8', 'x.bin'), 'image/png');
  assert.equal(reviewShares.resolveAllowedReviewAssetMime('application/octet-stream', 'photo.webp'), 'image/webp');

  assert.equal(reviewShares.classifyReviewError({ code: 'revoked' }), 'review_share_error_unavailable');
  assert.equal(reviewShares.classifyReviewError({ code: 'expired' }), 'review_share_error_unavailable');
  assert.equal(reviewShares.classifyReviewError({ code: 'locked' }), 'review_share_error_locked');
  assert.equal(reviewShares.classifyReviewError({ code: 'asset_limit' }), 'review_share_error_too_large');

  const list = [
    makeSummary({ id: 'a', status: 'active', unread_comment_count: 3, open_comment_count: 1 }),
    makeSummary({ id: 'b', status: 'locked', unread_comment_count: 2, open_comment_count: 0 }),
    makeSummary({ id: 'c', status: 'revoked', unread_comment_count: 9, open_comment_count: 4 }),
    makeSummary({ id: 'd', status: 'expired', unread_comment_count: 7, open_comment_count: 2 })
  ];
  assert.equal(reviewShares.sumUnreadReviewComments(list), 5);
  assert.deepEqual(reviewShares.filterReviewSnapshots(list, 'all', '').map((x) => x.id), ['a', 'b']);
  assert.deepEqual(reviewShares.filterReviewSnapshots(list, 'open', '').map((x) => x.id), ['a']);
  assert.deepEqual(reviewShares.filterReviewSnapshots(list, 'unread', '').map((x) => x.id), ['a', 'b']);
  assert.deepEqual(reviewShares.filterReviewSnapshots(list, 'archived', '').map((x) => x.id), ['c', 'd']);

  const matched = reviewShares.matchReviewSnapshotForFile(list, '/repo/docs/spec.md', 'mac-1', 'sess-1');
  assert.equal(matched?.id, 'a');

  const comments = [
    { id: 'c1', parent_id: '', section_key: 'sec-1', section_label: 'Intro', author_name: 'Alex', author_role: 'reviewer', visibility: 'public', body: 'Need detail', quote_text: '', quote_prefix: '', quote_suffix: '', quote_start: 0, quote_end: 0, invite_id: '', invite_label: '', resolution_status: 'open', resolution_note: '', resolved_by: '', resolved_at: '', resolved_in_snapshot_id: '', created_at: '2026-12-08T08:00:00Z', updated_at: '' },
    { id: 'c2', parent_id: 'c1', section_key: 'sec-1', section_label: 'Intro', author_name: 'Owner', author_role: 'owner', visibility: 'public', body: 'Added', quote_text: '', quote_prefix: '', quote_suffix: '', quote_start: 0, quote_end: 0, invite_id: '', invite_label: '', resolution_status: 'open', resolution_note: '', resolved_by: '', resolved_at: '', resolved_in_snapshot_id: '', created_at: '2026-12-08T08:05:00Z', updated_at: '' },
    { id: 'c3', parent_id: '', section_key: 'sec-2', section_label: 'API', author_name: 'Blake', author_role: 'reviewer', visibility: 'public', body: 'Fixed', quote_text: '', quote_prefix: '', quote_suffix: '', quote_start: 0, quote_end: 0, invite_id: '', invite_label: '', resolution_status: 'resolved', resolution_note: 'Done', resolved_by: 'owner', resolved_at: '2026-12-08T09:00:00Z', resolved_in_snapshot_id: '', created_at: '2026-12-08T09:00:00Z', updated_at: '' }
  ];
  const groups = reviewShares.buildReviewThreadGroups(comments);
  assert.equal(groups.length, 2);
  assert.equal(groups[0].root.id, 'c3');
  assert.equal(groups[1].root.id, 'c1');
  assert.equal(groups[1].replies.length, 1);
  assert.equal(reviewShares.filterReviewThreadGroups(groups, 'open', '').length, 1);
  assert.equal(reviewShares.filterReviewThreadGroups(groups, 'resolved', 'sec-2').length, 1);
  assert.equal(reviewShares.filterReviewThreadGroups(groups, 'all', 'sec-1')[0].root.id, 'c1');

  // Design System 5.8 Time Rule: reject zero/pre-2020 dates
  const nowMs = Date.parse('2026-12-08T10:00:00Z');
  assert.equal(reviewShares.formatReviewTime('0001-01-01T00:00:00Z', nowMs, 'en'), '');
  assert.equal(reviewShares.formatReviewTime('1970-01-01T00:00:00Z', nowMs, 'en'), '');
  assert.equal(reviewShares.formatReviewTime('2001-01-01T00:00:00Z', nowMs, 'en'), '');
  assert.equal(reviewShares.formatReviewTime('2019-12-31T23:59:59Z', nowMs, 'en'), '');
  assert.equal(reviewShares.formatReviewTime('2026-12-08T09:50:00Z', nowMs, 'en'), '10 minutes ago');
  assert.notEqual(reviewShares.formatReviewTime('2026-12-10T10:00:00Z', nowMs, 'en', true), '');
});

test('ReviewCenterStore handles create, open/seen, invites, reply, optimistic resolution & rollback, SSE digest, and scope guards', async () => {
  let resolutionFail = false;
  let lockFail = false;
  let createdPostBody = null;

  const summaryInitial = makeSummary({ id: 'rev-1', unread_comment_count: 2, open_comment_count: 1, resolved_comment_count: 0 });
  const commentOpen = {
    id: 'c-1', parent_id: '', section_key: 'sec-1', section_label: 'Intro', author_name: 'Alex',
    author_role: 'reviewer', visibility: 'public', body: 'Check limits', quote_text: 'max 10',
    resolution_status: 'open', resolution_note: '', created_at: '2026-12-08T08:00:00Z'
  };

  const mock = makeMockClient({
    async bytesHandler(path) {
      if (path.includes('arch.png')) {
        return { data: new Uint8Array([137, 80, 78, 71]).buffer, contentType: 'image/png' };
      }
      if (path === '/api/v1/review-shares/rev-1') {
        const detail = {
          review: { ...summaryInitial, markdown: '# Intro\nHello world' },
          assets: [], comments: [commentOpen], events: [],
          invites: [{ id: 'inv-1', snapshot_id: 'rev-1', reviewer_label: 'QA', bypass_passcode: true, signed_token: 'tok-qa', status: 'active', expires_at: '', revoked_at: '', last_used_at: '', created_at: '2026-12-08T08:00:00Z' }],
          section_titles: { 'sec-1': 'Introduction' }
        };
        return { data: new TextEncoder().encode(JSON.stringify(detail)).buffer, contentType: 'application/json' };
      }
      throw new Error('not_found');
    },
    async handler(path, method, body) {
      if (path === '/api/v1/review-shares' && method === 'GET') {
        return { reviews: [summaryInitial] };
      }
      if (path === '/api/v1/review-shares' && method === 'POST') {
        createdPostBody = body;
        return {
          review: makeSummary({ id: 'rev-2', title: body.title, unread_comment_count: 0, open_comment_count: 0, resolved_comment_count: 0, has_passcode: !!body.passcode }),
          public_url: '/r/newtok99'
        };
      }
      if (path === '/api/v1/review-shares/rev-1/seen' && method === 'POST') {
        return { review: { ...summaryInitial, unread_comment_count: 0 } };
      }
      if (path === '/api/v1/review-shares/rev-1/comments/c-1/resolution' && method === 'PATCH') {
        if (resolutionFail) throw new HttpFailure(500, 'server_error');
        return {
          comment: { ...commentOpen, resolution_status: body.resolution_status, resolution_note: body.resolution_note || '' },
          event: { id: 'ev-1', snapshot_id: 'rev-1', comment_id: 'c-1', actor_role: 'owner', actor_name: 'Owner', event_kind: 'status_change', from_status: 'open', to_status: body.resolution_status, note: body.resolution_note || '', created_at: '2026-12-08T09:10:00Z' }
        };
      }
      if (path === '/api/v1/review-shares/rev-1' && method === 'PATCH') {
        if (lockFail) throw new HttpFailure(403, 'permission_denied');
        return { review: { ...summaryInitial, locked: !!body.locked, status: body.locked ? 'locked' : 'active', unread_comment_count: 0 } };
      }
      if (path === '/api/v1/review-shares/rev-1/comments' && method === 'POST') {
        return { comment: { id: 'c-reply', parent_id: body.parent_id, section_key: body.section_key, author_name: 'Owner', author_role: 'owner', visibility: body.visibility, body: body.body, resolution_status: 'open', created_at: '2026-12-08T09:12:00Z' } };
      }
      if (path === '/api/v1/review-shares/rev-1/invites' && method === 'POST') {
        return { invite: { id: 'inv-2', snapshot_id: 'rev-1', reviewer_label: body.reviewer_label, bypass_passcode: body.bypass_passcode, signed_token: 'tok-pm', status: 'active', created_at: '2026-12-08T09:14:00Z' } };
      }
      if (path === '/api/v1/review-shares/rev-1/invites/inv-2' && method === 'DELETE') {
        return { invite: { id: 'inv-2', snapshot_id: 'rev-1', reviewer_label: 'PM', bypass_passcode: true, signed_token: '', status: 'revoked', created_at: '2026-12-08T09:14:00Z' } };
      }
      if (path === '/api/v1/review-shares/rev-1/digest' && method === 'POST') {
        return { digested_count: 1, total_comments: 2, summary: '1 unresolved item', notified: true };
      }
      if (path === '/api/v1/review-shares/rev-1' && method === 'DELETE') {
        return { review: { ...summaryInitial, status: 'revoked', revoked_at: '2026-12-08T09:20:00Z', unread_comment_count: 0 } };
      }
      return {};
    }
  });

  const store = new storeMod.ReviewCenterStore();
  store.configure(mock.model);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(store.reviews.length, 1);
  assert.equal(store.unreadTotal, 2);

  // Create share freezes local assets & resolves /r/<token> URL
  const created = await store.createShare(
    'Spec v2',
    { title: 'Spec v2', markdown: '![d](./arch.png)\nText', source_machine: 'mac-1', source_item_id: '/docs/spec.md' },
    'pass99',
    72,
    true,
    mock.model
  );
  assert.equal(created?.public_url, 'https://hub.example/r/newtok99');
  assert.equal(store.lastCreatedPasscode, 'pass99');
  assert.equal(createdPostBody.confirmed, true);
  assert.equal(createdPostBody.assets.length, 1);
  assert.equal(createdPostBody.assets[0].filename, 'arch.png');

  // Opening is read-only; the explicit whole-share action receives the Hub's watermark.
  await store.openShare('rev-1', mock.model);
  assert.equal(store.unreadTotal, 2);
  assert.equal(await store.markAllCommentsRead('rev-1', mock.model), true);
  assert.equal(store.detail?.review.id, 'rev-1');
  assert.equal(store.unreadTotal, 0);

  // Optimistic resolution fails -> rollback!
  resolutionFail = true;
  const resolvePromise = store.updateCommentResolution('rev-1', 'c-1', 'resolved', 'Addressed in PR', mock.model);
  assert.equal(store.detail?.comments[0].resolution_status, 'resolved', 'optimistic update should apply immediately');
  assert.equal(store.detail?.review.open_comment_count, 0);
  const failedOk = await resolvePromise;
  assert.equal(failedOk, false);
  assert.equal(store.detail?.comments[0].resolution_status, 'open', 'failed PATCH must roll back resolution status');
  assert.equal(store.detail?.review.open_comment_count, 1);
  assert.equal(store.mutationError, 'review_share_error_generic');

  // Resolution succeeds -> reconciles authoritative comment + event and forwards actor_name
  resolutionFail = false;
  const succeeded = await store.updateCommentResolution('rev-1', 'c-1', 'resolved', 'Fixed now', mock.model);
  assert.equal(succeeded, true);
  assert.equal(store.detail?.comments[0].resolution_status, 'resolved');
  assert.equal(store.detail?.events[0].id, 'ev-1');
  const resCall = mock.calls.findLast((c) => c.path.endsWith('/resolution'));
  assert.equal(resCall.body.actor_name, 'Test Hub');

  // Reply & Invite & Digest & Revoke (forwards sanitized author_name)
  const reply = await store.replyToComment('rev-1', commentOpen, 'Updated limits', 'internal', mock.model);
  assert.equal(reply?.visibility, 'internal');
  assert.equal(store.detail?.comments.length, 2);
  const replyCall = mock.calls.findLast((c) => c.path.endsWith('/comments'));
  assert.equal(replyCall.body.author_name, 'Test Hub');

  const inv = await store.createInvite('rev-1', 'PM', false, 24, mock.model);
  assert.equal(inv?.id, 'inv-2');
  assert.equal(await store.revokeInvite('rev-1', 'inv-2', mock.model), true);
  assert.equal(store.detail?.invites.find((i) => i.id === 'inv-2')?.status, 'revoked');

  const digest = await store.sendDigest('rev-1', mock.model);
  assert.equal(digest?.digested_count, 1);

  lockFail = true;
  assert.equal(await store.setShareLocked('rev-1', true, mock.model), false);
  assert.equal(store.detail?.review.locked, false, 'lock failure must roll back');
  lockFail = false;
  assert.equal(await store.setShareLocked('rev-1', true, mock.model), true);
  assert.equal(store.detail?.review.locked, true);

  assert.equal(await store.revokeShare('rev-1', mock.model), true);
  assert.equal(store.detail?.review.status, 'revoked');

  // SSE / push digest triggers refresh
  const callsBeforeEvent = mock.calls.length;
  mock.emitEvent('notify', { id: 'review-digest-42', link: '/review-center/rev-1' });
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(mock.calls.slice(callsBeforeEvent).some((c) => c.path === '/api/v1/review-shares' && c.method === 'GET'));

  // Stale generation guard blocks late responses
  const slowMock = makeMockClient({
    handler: async () => {
      slowMock.bumpGeneration();
      return { reviews: [makeSummary({ id: 'stale-rev' })] };
    }
  });
  const guardedStore = new storeMod.ReviewCenterStore();
  guardedStore.configure(slowMock.model);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(guardedStore.reviews.length, 0, 'stale generation response must be dropped');
});

test('RemoteDocument shareability helpers and 4-locale wave43a_review_center.json parity, uniqueness, and zero-unused checks pass', () => {
  const mdDoc = new remoteDocMod.RemoteDocument();
  mdDoc.name = 'notes.md';
  mdDoc.mime = 'text/markdown';
  mdDoc.text = '# Hello\nReview me';
  const row = new ResourceRow('doc1', 'Notes', 'file');
  row.path = '/work/notes.md';
  assert.equal(remoteDocMod.isShareableReviewDocument(mdDoc), true);
  assert.equal(remoteDocMod.remoteDocumentShareTitle(mdDoc, row), 'notes');

  const binDoc = new remoteDocMod.RemoteDocument();
  binDoc.name = 'archive.zip';
  binDoc.mime = 'application/zip';
  assert.equal(remoteDocMod.isShareableReviewDocument(binDoc), false);

  // 4-locale parity & collision check
  const elementDirBase = resolve(resRoot, 'base/element');
  const otherKeys = new Set();
  for (const file of readdirSync(elementDirBase)) {
    if (!file.endsWith('.json') || file === 'wave43a_review_center.json') continue;
    const parsed = JSON.parse(readFileSync(resolve(elementDirBase, file), 'utf8'));
    for (const entry of parsed.string || []) otherKeys.add(entry.name);
  }

  const localeMaps = new Map();
  let baseKeys = [];
  for (const loc of LOCALES) {
    const filePath = resolve(resRoot, loc, 'element/wave43a_review_center.json');
    assert.equal(existsSync(filePath), true, `Missing ${loc}/element/wave43a_review_center.json`);
    const parsed = JSON.parse(readFileSync(filePath, 'utf8'));
    const keys = (parsed.string || []).map((e) => e.name);
    assert.equal(new Set(keys).size, keys.length, `Duplicate key in ${loc}`);
    for (const entry of parsed.string) {
      assert.equal(typeof entry.value === 'string' && entry.value.trim().length > 0, true, `Empty translation for ${entry.name} in ${loc}`);
    }
    if (loc === 'base') baseKeys = keys;
    else assert.deepEqual(keys, baseKeys, `Key mismatch in ${loc}`);
    localeMaps.set(loc, new Map(parsed.string.map((e) => [e.name, e.value])));
  }

  for (const key of baseKeys) {
    assert.equal(otherKeys.has(key), false, `Key collision with existing element resource: ${key}`);
    const placeholders = (val) => (val.match(/\{[a-zA-Z0-9_]+\}/g) || []).sort();
    const basePh = placeholders(localeMaps.get('base').get(key));
    for (const loc of LOCALES) {
      assert.deepEqual(placeholders(localeMaps.get(loc).get(key)), basePh, `Placeholder mismatch for ${key} in ${loc}`);
    }
  }

  // Zero unused keys & static integration checks
  const ownedFiles = [
    'core/ReviewShares.ts',
    'models/ReviewCenterStore.ets',
    'models/RemoteDocument.ets',
    'components/ReviewCenterPage.ets',
    'components/ReviewShareSheet.ets',
    'components/PhoneMoreOverlay.ets',
    'components/RemoteDocumentPage.ets',
    'components/KnowledgeWorkspacePage.ets'
  ];
  const combinedSource = ownedFiles.map((rel) => readFileSync(resolve(etsRoot, rel), 'utf8')).join('\n');
  const unused = baseKeys.filter((k) => !combinedSource.includes(`'${k}'`));
  assert.deepEqual(unused, [], `Unused string keys in wave43a_review_center.json: ${unused.join(', ')}`);

  const phoneMoreSrc = readFileSync(resolve(etsRoot, 'components/PhoneMoreOverlay.ets'), 'utf8');
  assert.match(phoneMoreSrc, /review_center/);
  assert.match(phoneMoreSrc, /ReviewCenterPage/);
  assert.match(phoneMoreSrc, /sidebarMetric\(48/);
  assert.match(phoneMoreSrc, /\.accessibilityText\(/);

  const remoteDocPageSrc = readFileSync(resolve(etsRoot, 'components/RemoteDocumentPage.ets'), 'utf8');
  assert.match(remoteDocPageSrc, /ReviewShareSheet/);
  assert.match(remoteDocPageSrc, /document\.share_review/);

  const kbPageSrc = readFileSync(resolve(etsRoot, 'components/KnowledgeWorkspacePage.ets'), 'utf8');
  assert.match(kbPageSrc, /ReviewShareSheet/);
  assert.match(kbPageSrc, /knowledge\.share_review/);
  assert.match(kbPageSrc, /knowledge\.recording\.share_review/);
  assert.match(kbPageSrc, /ButtonStyles\.barTouchRegion\(Tokens\.controlCompact\)/);

  const reviewCenterSrc = readFileSync(resolve(etsRoot, 'components/ReviewCenterPage.ets'), 'utf8');
  assert.match(reviewCenterSrc, /formatReviewTime/);
  assert.match(reviewCenterSrc, /editingBaseLink/);
  assert.match(reviewCenterSrc, /closeShare\(\)/);

  const reviewShareSheetSrc = readFileSync(resolve(etsRoot, 'components/ReviewShareSheet.ets'), 'utf8');
  assert.match(reviewShareSheetSrc, /this\.alive/);
  assert.match(reviewShareSheetSrc, /extractReviewTokenPath/);
});

test('ReviewCenterStore enforces Hub asset/MIME/byte caps, deferred hello refresh, ref-counted attach/dispose, targeted rollbacks, and countThreadStatuses root-reviewer parity', async () => {
  // 1. countThreadStatuses matches Go SQL (`parent_id === '' && author_role === 'reviewer'`)
  const mixedComments = [
    { id: 'r1', parent_id: '', section_key: 's1', section_label: '', author_name: 'Ext1', author_role: 'reviewer', visibility: 'public', body: 'q1', quote_text: '', quote_prefix: '', quote_suffix: '', quote_start: 0, quote_end: 0, invite_id: '', invite_label: '', resolution_status: 'open', resolution_note: '', resolved_by: '', resolved_at: '', resolved_in_snapshot_id: '', created_at: '2026-12-08T08:00:00Z', updated_at: '' },
    { id: 'o1', parent_id: '', section_key: 's1', section_label: '', author_name: 'Owner', author_role: 'owner', visibility: 'internal', body: 'note', quote_text: '', quote_prefix: '', quote_suffix: '', quote_start: 0, quote_end: 0, invite_id: '', invite_label: '', resolution_status: 'open', resolution_note: '', resolved_by: '', resolved_at: '', resolved_in_snapshot_id: '', created_at: '2026-12-08T08:01:00Z', updated_at: '' },
    { id: 'r2', parent_id: 'r1', section_key: 's1', section_label: '', author_name: 'Ext2', author_role: 'reviewer', visibility: 'public', body: 'follow', quote_text: '', quote_prefix: '', quote_suffix: '', quote_start: 0, quote_end: 0, invite_id: '', invite_label: '', resolution_status: 'resolved', resolution_note: '', resolved_by: '', resolved_at: '', resolved_in_snapshot_id: '', created_at: '2026-12-08T08:02:00Z', updated_at: '' }
  ];
  assert.deepEqual(reviewShares.countThreadStatuses(mixedComments), { open: 1, resolved: 0 });

  // 2. Ref-counted attach/release keeps observer until last retainer unmounts, and deferred hello checks model.connected
  const mock = makeMockClient({
    connected: false,
    handler: async (path, method, body) => {
      if (path === '/api/v1/review-shares' && method === 'GET') {
        return { reviews: [makeSummary({ id: 'rev-hello', unread_comment_count: 1 })] };
      }
      if (path === '/api/v1/review-shares' && method === 'POST') {
        return {
          review: makeSummary({ id: 'rev-cap', asset_count: body.assets.length }),
          public_url: '/r/tokcap'
        };
      }
      return {};
    },
    async bytesHandler(path, method) {
      if (method === 'POST') {
        return { data: new TextEncoder().encode(JSON.stringify({ review: makeSummary({ id: 'rev-large' }), public_url: '/r/bigtok' })).buffer, contentType: 'application/json' };
      }
      if (path.includes('doc.pdf')) {
        return { data: new Uint8Array([37, 80, 68, 70]).buffer, contentType: 'application/pdf' };
      }
      if (path.includes('img-')) {
        return { data: new Uint8Array([137, 80, 78, 71]).buffer, contentType: 'image/png' };
      }
      return { data: new ArrayBuffer(0), contentType: 'application/octet-stream' };
    }
  });
  const store = new storeMod.ReviewCenterStore();
  const rel1 = store.attach(mock.model);
  const rel2 = store.attach(mock.model);
  // Simulate hello arriving slightly before model.connected flips to true in same turn
  mock.emitEvent('hello', {});
  mock.model.connected = true;
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(store.reviews.length, 1);
  assert.equal(store.reviews[0].id, 'rev-hello');

  rel1();
  // One retainer still alive -> hello still refreshes
  mock.emitEvent('notify', { id: 'review-digest-99' });
  await new Promise((r) => setTimeout(r, 20));
  assert.ok(mock.calls.filter((c) => c.path === '/api/v1/review-shares').length >= 2);

  // Asset MIME filtering & max-32 cap
  const manyImgs = Array.from({ length: 35 }, (_, i) => `![i](./img-${i}.png)`).concat(['![bad](./doc.pdf)']).join('\n');
  const capped = await store.createShare(
    'Many Assets',
    { title: 'Many Assets', markdown: manyImgs, source_machine: 'mac-1', source_item_id: '/docs/many.md' },
    '',
    24,
    true,
    mock.model
  );
  assert.equal(capped?.review.asset_count, 32, 'should enforce Hub 32-asset limit and drop unsupported PDF');

  // >3.8 MiB body routes via requestBytes POST; >24 MiB fails cleanly with review_share_error_too_large
  const largeMd = '# Large\n' + 'x'.repeat(3_900_000);
  const bigCreated = await store.createShare(
    'Large Doc',
    { title: 'Large Doc', markdown: largeMd },
    '',
    24,
    true,
    mock.model
  );
  assert.equal(bigCreated?.public_url, 'https://hub.example/r/bigtok');
  assert.ok(mock.byteCalls.some((c) => c.path === '/api/v1/review-shares' && c.method === 'POST'));

  const hugeMd = 'y'.repeat(24 * 1024 * 1024 + 100);
  const hugeResult = await store.createShare('Too Big', { title: 'Too Big', markdown: hugeMd }, '', 24, true, mock.model);
  assert.equal(hugeResult, undefined);
  assert.equal(store.mutationError, 'review_share_error_too_large');

  rel2();
  const callsAfterRelease = mock.calls.length;
  mock.emitEvent('notify', { id: 'review-digest-after-dispose' });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(mock.calls.length, callsAfterRelease, 'observer must detach when final retainer releases');
});

test('ReviewShares rewrites inline img src assets, keeps nested/cyclic thread replies, validates external URLs, and replaces unpaired surrogates', () => {
  // 1. rewriteReviewMarkdownAssets must rewrite local <img src="..."> matching extractLocalReviewAssetRefs
  const md = [
    '```html',
    '<img src="../assets/flow.webp" alt="fenced">',
    '```',
    'Inline `<img src="../assets/flow.webp">` stays literal.',
    '<img src="../assets/flow.webp" alt="flow">',
    "<img alt='single' src='../assets/flow.webp'>",
    '<img src="https://cdn.example/remote.png" alt="remote">'
  ].join('\n');
  const rewritten = reviewShares.rewriteReviewMarkdownAssets(md, [
    { id: 'a1', snapshot_id: 's1', original_ref: '../assets/flow.webp', filename: 'flow-$1.webp', mime_type: 'image/webp', size_bytes: 12, created_at: '' }
  ]);
  assert.equal(rewritten.includes('<img src="flow-$1.webp" alt="flow">'), true, 'double-quoted img src must be rewritten');
  assert.equal(rewritten.includes("<img alt='single' src='flow-$1.webp'>"), true, 'single-quoted img src must be rewritten');
  assert.equal(rewritten.includes('<img src="../assets/flow.webp" alt="fenced">'), true, 'fenced code block must stay untouched');
  assert.equal(rewritten.includes('`<img src="../assets/flow.webp">`'), true, 'inline code span must stay untouched');
  assert.equal(rewritten.includes('<img src="https://cdn.example/remote.png" alt="remote">'), true, 'remote img src must stay untouched');

  // 2. buildReviewThreadGroups must retain nested replies (reply-to-reply), self-parenting, and cycles
  const mkComment = (id, parentId, createdAt) => ({
    id, parent_id: parentId, section_key: 'sec-1', section_label: 'Intro', author_name: 'Alex',
    author_role: 'reviewer', visibility: 'public', body: 'msg ' + id, quote_text: '', quote_prefix: '',
    quote_suffix: '', quote_start: 0, quote_end: 0, invite_id: '', invite_label: '',
    resolution_status: 'open', resolution_note: '', resolved_by: '', resolved_at: '',
    resolved_in_snapshot_id: '', created_at: createdAt, updated_at: ''
  });
  const nestedGroups = reviewShares.buildReviewThreadGroups([
    mkComment('c1', '', '2026-12-08T08:00:00Z'),
    mkComment('c2', 'c1', '2026-12-08T08:05:00Z'),
    mkComment('c3', 'c2', '2026-12-08T08:10:00Z'),
    mkComment('cSelf', 'cSelf', '2026-12-08T08:15:00Z'),
    mkComment('cycA', 'cycB', '2026-12-08T08:20:00Z'),
    mkComment('cycB', 'cycA', '2026-12-08T08:25:00Z')
  ]);
  const rootC1 = nestedGroups.find((g) => g.root.id === 'c1');
  assert.ok(rootC1, 'c1 root must exist');
  assert.deepEqual(rootC1.replies.map((r) => r.id), ['c2', 'c3'], 'nested reply c3 must remain in c1 thread');
  const totalRendered = nestedGroups.reduce((sum, g) => sum + 1 + g.replies.length, 0);
  assert.equal(totalRendered, 6, 'all comments including self-parent and cycle must be preserved without loss or duplication');

  // 3. isSafeExternalReviewUrl must reject empty hosts, credentials, backslashes, bad ports, and control chars
  assert.equal(reviewShares.isSafeExternalReviewUrl('https://hub.example/r/tok_1'), true);
  assert.equal(reviewShares.isSafeExternalReviewUrl('http://localhost:8080/r/tok_1'), true);
  assert.equal(reviewShares.isSafeExternalReviewUrl('https://[::1]:8443/r/tok_1'), true);
  for (const badUrl of [
    'https://',
    'https:///r/tok',
    'https://:443/r/tok',
    'https://user:pass@hub.example/r/tok',
    'https://hub.example\\@evil.example/r/tok',
    'https://hub.example:99999/r/tok',
    'https://hub.example:0/r/tok',
    'https://hub.example/r/tok\u0000'
  ]) {
    assert.equal(reviewShares.isSafeExternalReviewUrl(badUrl), false, `expected rejected review URL: ${badUrl}`);
  }

  // 4. encodeUtf8ToBytes must encode unpaired surrogates as U+FFFD (EF BF BD), matching TextEncoder
  const raw = 'A\uD800B\uDC00C🚀';
  assert.deepEqual(
    Array.from(reviewShares.encodeUtf8ToBytes(raw)),
    Array.from(new TextEncoder().encode(raw))
  );
});
