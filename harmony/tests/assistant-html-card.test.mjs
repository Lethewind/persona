import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'html-card-test:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'html-card-test:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'html-card-test:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'html-card-test:mutation-store', shortCircuit: true };
    const parentPath = context.parentURL?.split('?')[0] || '';
    if ((parentPath.endsWith('.ets') || parentPath.endsWith('.ts')) && specifier.startsWith('.')) {
      const [cleanSpec, query] = specifier.split('?');
      const suffix = query ? '?' + query : '';
      const base = new URL(cleanSpec, parentPath);
      if (base.href.endsWith('.ts') || base.href.endsWith('.ets')) {
        return { url: base.href + suffix, shortCircuit: true };
      }
      const ts = new URL(base.href + '.ts');
      return { url: (existsSync(ts) ? ts.href : base.href + '.ets') + suffix, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'html-card-test:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: value => new URL(value) } };
          export const util = {
            TextEncoder: class { encodeInto(value) { return new TextEncoder().encode(value); } },
            generateRandomUUID: (() => { let i = 0; return () => '00000000-0000-4000-8000-00000000000' + (++i); })()
          };
        `
      };
    }
    if (url === 'html-card-test:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(b, h, t, p, m = '') { Object.assign(this, { baseUrl: b, hubId: h, token: t, pin: p, managerId: m }); } }
          export class HttpFailure extends Error { constructor(status, code) { super(code || 'failed'); this.status = status; this.code = code; } }
          export class HubTransport { constructor(c) { this.config = c; } }
        `
      };
    }
    if (url === 'html-card-test:local-store') {
      return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    }
    if (url === 'html-card-test:mutation-store') {
      return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore {}' };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    if (url.includes('?test_verified=1')) {
      const fileUrl = new URL(url.split('?')[0]);
      if (fileUrl.pathname.endsWith('/AssistantHTMLCard.ts')) {
        const source = readFileSync(fileUrl, 'utf8')
          .replace('export const HTML_SANDBOX_VERIFIED: boolean = false;', 'export const HTML_SANDBOX_VERIFIED: boolean = true;');
        return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
      }
      if (fileUrl.pathname.endsWith('/AssistantView.ets')) {
        const source = readFileSync(fileUrl, 'utf8')
          .replace(/@ObservedV2\s*/g, '')
          .replace(/@Trace\s+/g, '')
          .replace("'../core/AssistantHTMLCard'", "'../core/AssistantHTMLCard.ts?test_verified=1'");
        return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
      }
    }
    return next(url, context);
  }
});

const {
  HTML_CARD_ADAPTIVE_MIN_HEIGHT,
  HTML_CARD_CONTENT_MOST,
  HTML_CARD_DEFAULT_HEIGHT,
  HTML_CARD_MAX_BUDGET,
  HTML_CARD_MAX_HEIGHT,
  HTML_CARD_MAX_REPLY,
  HTML_CARD_MAX_URL,
  HTML_CARD_MIN_HEIGHT,
  HTML_SANDBOX_VERIFIED,
  HTMLCardActionState,
  HTMLExecutionBudget,
  buildSandboxedHTMLDocument,
  clampAdaptiveHTMLCardHeight,
  clampHTMLCardHeight,
  encodeHtmlUtf8Base64,
  isAllowedSandboxSubresourceUrl,
  isSandboxInitialLoadUrl,
  parseHTMLCardBridgeMessage,
  resolveHTMLCardThemeTokens
} = await import('../entry/src/main/ets/core/AssistantHTMLCard.ts');

const { AssistantViewModel, assistantViewOpenTarget } = await import('../entry/src/main/ets/models/AssistantView.ets');
const { AssistantViewModel: VerifiedAssistantViewModel } = await import('../entry/src/main/ets/models/AssistantView.ets?test_verified=1');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');

test('AssistantHTMLCard pure-TS utilities enforce bounds, subresource URLs, CSP, and bridge nonce', () => {
  assert.equal(HTML_CARD_MIN_HEIGHT, 160);
  assert.equal(HTML_CARD_MAX_HEIGHT, 640);
  assert.equal(HTML_CARD_DEFAULT_HEIGHT, 320);
  assert.equal(HTML_CARD_MAX_REPLY, 2000);
  assert.equal(HTML_CARD_MAX_URL, 4096);
  assert.equal(HTML_CARD_MAX_BUDGET, 2);

  assert.equal(clampHTMLCardHeight(undefined), 320);
  assert.equal(clampHTMLCardHeight(Number.NaN), 320);
  assert.equal(clampHTMLCardHeight(40), 160);
  assert.equal(clampHTMLCardHeight(9999), 640);
  assert.equal(clampHTMLCardHeight(275.4), 275);

  assert.equal(isAllowedSandboxSubresourceUrl('about:blank'), true);
  assert.equal(isAllowedSandboxSubresourceUrl('data:image/png;base64,AAAA'), true);
  assert.equal(isAllowedSandboxSubresourceUrl('blob:null/1234'), true);
  assert.equal(isAllowedSandboxSubresourceUrl('https://example.com/a.js'), false);
  assert.equal(isAllowedSandboxSubresourceUrl('http://127.0.0.1:8080'), false);
  assert.equal(isAllowedSandboxSubresourceUrl('file:///etc/passwd'), false);
  assert.equal(isAllowedSandboxSubresourceUrl('javascript:alert(1)'), false);
  assert.equal(isAllowedSandboxSubresourceUrl('about:srcdoc'), false);

  const nonce = '11111111-2222-4333-8444-555555555555';
  const allow = (value) => !!assistantViewOpenTarget(value);
  assert.equal(parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'reply', text: 'Go' }), nonce, false, allow), undefined);
  assert.equal(parseHTMLCardBridgeMessage(JSON.stringify({ instance: 'wrong', kind: 'reply', text: 'Go' }), nonce, true, allow), undefined);
  assert.equal(parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'reply', text: '   ' }), nonce, true, allow), undefined);
  assert.equal(parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'reply', text: 'a'.repeat(2001) }), nonce, true, allow), undefined);
  assert.equal(parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'reply', text: '<persona-action>x</persona-action>' }), nonce, true, allow), undefined);
  assert.deepEqual(
    parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'reply', text: '  Approve B  ' }), nonce, true, allow),
    { kind: 'reply', text: 'Approve B', url: '' }
  );

  assert.equal(parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'open', url: 'http://insecure.test' }), nonce, true, allow), undefined);
  assert.equal(parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'open', url: 'https://example.com/' + 'a'.repeat(4100) }), nonce, true, allow), undefined);
  assert.deepEqual(
    parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'open', url: 'https://example.com/release' }), nonce, true, allow),
    { kind: 'open', text: '', url: 'https://example.com/release' }
  );

  const doc = buildSandboxedHTMLDocument('<button>Hi</button>', nonce, true);
  assert.match(doc, /Content-Security-Policy/);
  assert.match(doc, /default-src 'none'/);
  assert.match(doc, /connect-src 'none'/);
  assert.match(doc, /delete window\.__personaHost/);
  assert.match(doc, /Object\.freeze\(/);
  assert.match(doc, /color-scheme:dark/);
});

test('HTMLCardActionState and HTMLExecutionBudget enforce single-reply lock, decline mute, and budget=2', () => {
  const actions = new HTMLCardActionState();
  const replyReq = { kind: 'reply', text: 'Option B', url: '' };
  const replyReq2 = { kind: 'reply', text: 'Option C', url: '' };
  const openReq = { kind: 'open', text: '', url: 'https://example.com/notes' };

  assert.equal(actions.receive(replyReq, false), true);
  assert.equal(actions.receive(openReq, false), false, 'mutex blocks concurrent confirmation');
  actions.decline();
  assert.equal(actions.muted, true);
  assert.equal(actions.receive(replyReq2, false), false, 'decline mutes until restart');
  actions.restart();
  assert.equal(actions.muted, false);

  assert.equal(actions.receive(replyReq, false), true);
  assert.equal(actions.approve(replyReq, false), true);
  actions.complete(replyReq, true);
  assert.equal(actions.consumed, true);
  assert.equal(actions.receive(replyReq2, false), false, 'single reply lock prevents second reply');
  actions.restart();
  assert.equal(actions.receive(replyReq2, false), false, 'restart does not clear completed reply');
  assert.equal(actions.receive(openReq, false), true, 'open remains usable after reply');
  assert.equal(actions.approve(openReq, true), true);
  actions.complete(openReq, true);

  const budget = new HTMLExecutionBudget(2);
  let notifications = 0;
  const unsub = budget.subscribe(() => { notifications++; });
  assert.equal(budget.acquire('a'), true);
  assert.equal(budget.acquire('b'), true);
  assert.equal(budget.acquire('c'), false);
  assert.equal(budget.acquire('a'), true);
  assert.equal(budget.release('a'), true);
  assert.equal(budget.acquire('c'), true);
  assert.ok(notifications >= 4);
  unsub();
});

test('AssistantViewModel.htmlExecutionEnabled fails closed by default when HTML_SANDBOX_VERIFIED is false', async () => {
  assert.equal(HTML_SANDBOX_VERIFIED, false, 'HTML_SANDBOX_VERIFIED must stay false until physical API 26 verification completes');
  assert.equal(HTML_CARD_ADAPTIVE_MIN_HEIGHT, 44);
  assert.equal(HTML_CARD_CONTENT_MOST, 100_000);
  assert.equal(clampAdaptiveHTMLCardHeight(20), 44);
  assert.equal(clampAdaptiveHTMLCardHeight(150_000), 640);

  const key = 'view_html_fail_closed';
  const calls = [];
  const repo = {
    mutations: { blocked: () => [] },
    async call(path, method, body) { calls.push({ path, method, body }); return {}; }
  };
  const client = {
    profile: { id: 'p-fc', manager: 'owner-fc' },
    features: ['assistant_views', 'assistant_html_bridge'],
    unresolvedWrites: [],
    connected: true,
    scope: () => 'hub:p-fc:owner-fc',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:p-fc:owner-fc',
    target: () => 'conv-fc',
    operationBlocked: () => false,
    repo: () => repo
  };
  const feed = {
    owner: 'owner-fc',
    conversationId: 'conv-fc',
    views: {
      [key]: {
        id: key,
        conversation: 'conv-fc',
        version: 1,
        view: {
          title: 'HTML Card',
          fallback: 'Fail-closed fallback',
          sections: [{ items: [{ type: 'html', key: 'chart', html: '<p>Hi</p>', height: 240 }] }]
        }
      }
    },
    viewActions: {},
    viewBlocks: [],
    async refresh() {}
  };
  const model = AssistantViewModel.acquire(client, feed, { id: 'item-fc', view: {} }, key, true);
  assert.equal(model.htmlExecutionEnabled, false, 'must stay false even with server assistant_html_bridge');
  assert.equal(model.htmlBridgeEnabled, false);
  const blocked = await model.performHTMLAction('chart', { kind: 'reply', text: 'Blocked', url: '' }, 1);
  assert.equal(blocked, false);
  assert.equal(calls.length, 0);
});

test('AssistantViewModel.performHTMLAction posts to /html-actions, handles open/reply, and recovers from 409 conflicts', async () => {
  let seq = 0;
  function makeModel(handler) {
    const n = ++seq;
    const key = 'view_html_' + n;
    const calls = [];
    const repo = {
      mutations: { blocked: () => [] },
      async call(path, method, body) {
        calls.push({ path, method, body });
        return handler({ path, method, body });
      }
    };
    const client = {
      profile: { id: 'p-' + n, manager: 'owner-' + n },
      features: ['assistant_views', 'assistant_html_bridge'],
      unresolvedWrites: [],
      connected: true,
      scope: () => 'hub:p-' + n + ':owner-' + n,
      connectionGeneration: () => 1,
      owns: (g, s) => g === 1 && s === 'hub:p-' + n + ':owner-' + n,
      target: () => 'conv-' + n,
      operationBlocked: () => false,
      repo: () => repo
    };
    const feed = {
      owner: 'owner-' + n,
      conversationId: 'conv-' + n,
      views: {
        [key]: {
          id: key,
          conversation: 'conv-' + n,
          version: 1,
          view: {
            title: 'HTML Card',
            fallback: 'Summary text',
            sections: [{ items: [{ type: 'html', key: 'chart', html: '<p>Hi</p>', height: 240 }] }]
          }
        }
      },
      viewActions: {},
      viewBlocks: [],
      async refresh() {}
    };
    const model = VerifiedAssistantViewModel.acquire(client, feed, { id: 'item-' + n, view: {} }, key, true);
    return { model, feed, calls, key };
  }

  const okCase = makeModel(async ({ body }) => {
    if (body.kind === 'open') return { open: body.url, version: 1 };
    return {
      action: {
        key: okCase.key,
        action: body.component_key,
        client_msg_id: body.client_msg_id,
        values: {},
        revision: 1,
        status: 'sent',
        version: 1,
        kind: 'html',
        text: body.text
      }
    };
  });

  assert.equal(okCase.model.htmlExecutionEnabled, true);
  assert.equal(okCase.model.htmlBridgeEnabled, true);
  assert.equal(okCase.model.htmlAnswered, false);
  assert.equal(okCase.model.htmlFallbackText, 'Summary text');

  const opened = await okCase.model.performHTMLAction('chart', { kind: 'open', text: '', url: 'https://example.com/doc' }, 1);
  assert.equal(opened, true);
  assert.equal(okCase.model.effect.address, 'https://example.com/doc');
  assert.equal(okCase.model.htmlAnswered, false);

  const replied = await okCase.model.performHTMLAction('chart', { kind: 'reply', text: 'Ship it', url: '' }, 1);
  assert.equal(replied, true);
  assert.equal(okCase.model.htmlAnswered, true);
  assert.equal(okCase.model.actionRecordText, 'Ship it');
  assert.match(okCase.calls[1].path, /\/views\/view_html_\d+\/html-actions\?manager=owner-/);
  assert.equal(okCase.calls[1].body.confirmed, true);

  const conflictCase = makeModel(async () => {
    const err = new Error('view_changed');
    err.status = 409;
    err.code = 'view_changed';
    throw err;
  });
  const changedOk = await conflictCase.model.performHTMLAction('chart', { kind: 'reply', text: 'Go', url: '' }, 1);
  assert.equal(changedOk, false);
  assert.equal(conflictCase.model.changedNeedsConfirmation, true);
  assert.equal(conflictCase.model.error, 'assistant_view_changed');

  const answeredCase = makeModel(async () => {
    const err = new Error('already_answered');
    err.status = 409;
    err.code = 'already_answered';
    throw err;
  });
  const answeredOk = await answeredCase.model.performHTMLAction('chart', { kind: 'reply', text: 'Go', url: '' }, 1);
  assert.equal(answeredOk, false);
  assert.equal(answeredCase.model.locked, true);
});

test('DemoRepository wires HTML view blocks, /html-actions, and security boundaries stay intact across UI files', async () => {
  const repo = new DemoRepository();
  assert.ok(repo.features.includes('assistant_views'));
  assert.ok(repo.features.includes('assistant_html_bridge'));
  assert.ok(repo.features.includes('file_download'));

  const mainRow = repo.roster().conversations.find((row) => row.id === repo.mainId);
  const history = repo.history(mainRow);
  assert.ok(history.length >= 3);
  assert.match(history[2].text, /```persona-view/);

  const feed = await repo.call('/api/v1/assistant/conversations/demo-main/feed');
  assert.equal(feed.view_blocks.length, 1);
  const viewKey = feed.view_blocks[0];

  const openRes = await repo.call(
    `/api/v1/assistant/conversations/demo-main/views/${encodeURIComponent(viewKey)}/html-actions?manager=demo`,
    'POST',
    { kind: 'open', component_key: 'release_scorecard', expected_version: 1, url: 'https://example.com/release-notes', client_msg_id: 'o1', confirmed: true }
  );
  assert.equal(openRes.open, 'https://example.com/release-notes');

  const replyRes = await repo.call(
    `/api/v1/assistant/conversations/demo-main/views/${encodeURIComponent(viewKey)}/html-actions?manager=demo`,
    'POST',
    { kind: 'reply', component_key: 'release_scorecard', expected_version: 1, text: 'Approve Option B', client_msg_id: 'r1', confirmed: true }
  );
  assert.equal(replyRes.action.text, 'Approve Option B');
  assert.equal(replyRes.action.kind, 'html');

  await assert.rejects(
    repo.call(
      `/api/v1/assistant/conversations/demo-main/views/${encodeURIComponent(viewKey)}/html-actions?manager=demo`,
      'POST',
      { kind: 'reply', component_key: 'release_scorecard', expected_version: 1, text: 'Different', client_msg_id: 'r2', confirmed: true }
    ),
    { status: 409, code: 'already_answered' }
  );

  const htmlCardSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantHTMLCard.ets', import.meta.url), 'utf8');
  const extViewSrc = readFileSync(new URL('../entry/src/main/ets/components/ExtensionView.ets', import.meta.url), 'utf8');
  const extUiSrc = readFileSync(new URL('../entry/src/main/ets/models/ExtensionUI.ets', import.meta.url), 'utf8');

  assert.doesNotMatch(extUiSrc, /performHTMLAction|htmlExecutionEnabled|htmlBridgeEnabled/);
  assert.match(extViewSrc, /\.id\('extension\.view'\)/);
  assert.match(extViewSrc, /AssistantHTMLCard/);
  assert.match(extViewSrc, /this\.htmlFallback\(item\)/);
  for (const marker of [
    'incognitoMode: true',
    '.fileAccess(false)',
    '.domStorageAccess(false)',
    '.databaseAccess(false)',
    '.geolocationAccess(false)',
    '.onlineImageAccess(false)',
    '.blockNetwork(true)',
    '.multiWindowAccess(false)',
    '.allowWindowOpenMethod(false)',
    'assistant.html.card',
    'assistant.html.web',
    'assistant.html.stop',
    'assistant.html.run',
    'assistant.html.fallback',
    'assistant.html.badge',
    'assistant.html.expand'
  ]) {
    assert.ok(htmlCardSrc.includes(marker), `missing ${marker} in AssistantHTMLCard.ets`);
  }

  assert.ok(htmlCardSrc.includes("loadData(encodeHtmlUtf8Base64(doc), 'text/html', 'base64')"));
  assert.ok(htmlCardSrc.includes("Web({ src: '', controller: controller, incognitoMode: true })"));
  assert.ok(htmlCardSrc.includes("normalized === 'about:blank'"));
  assert.ok(htmlCardSrc.includes('isSandboxInitialLoadUrl'));
  assert.ok(htmlCardSrc.includes('.onPageEnd('));

  const sampleDoc = buildSandboxedHTMLDocument('<div style="color:#FFFFFF">测试🎉 100%</div>', 'nonce-1', false);
  assert.match(sampleDoc, /overflow-x:hidden/);
  const b64 = encodeHtmlUtf8Base64(sampleDoc);
  assert.equal(Buffer.from(b64, 'base64').toString('utf8'), sampleDoc);
  assert.equal(isSandboxInitialLoadUrl('about:blank'), true);
  assert.equal(isSandboxInitialLoadUrl('data:text/html;charset=utf-8;base64,PGI+'), true);
  assert.equal(isSandboxInitialLoadUrl('https://example.com'), false);
  assert.equal(isSandboxInitialLoadUrl('javascript:alert(1)'), false);
});

test('AssistantHTMLCard handles restart during in-flight send, unpaired surrogates, CSS url() overrides, and open URL control chars', () => {
  // 1. restart() must clear in-flight sending lock and prevent stale complete() from unlocking a newer action
  const state = new HTMLCardActionState();
  const req1 = { kind: 'open', text: '', url: 'https://example.com/1' };
  const req2 = { kind: 'open', text: '', url: 'https://example.com/2' };
  const reply1 = { kind: 'reply', text: 'Ship', url: '' };
  assert.equal(state.receive(req1, false), true);
  assert.equal(state.approve(req1, false), true);
  assert.equal(state.sending, true);

  // User taps Stop -> Run while req1 is still pending on network
  state.restart();
  assert.equal(state.sending, false, 'restart() must clear stale in-flight sending lock');
  assert.equal(state.receive(req2, false), true, 'restarted card must accept new requests');
  assert.equal(state.approve(req2, false), true);
  assert.equal(state.sending, true);

  // Late failure of pre-restart req1 must NOT unlock req2's active sending guard
  state.complete(req1, false);
  assert.equal(state.sending, true, 'stale complete(req1) must not clear sending for newer req2');
  state.complete(req2, true);
  assert.equal(state.sending, false);

  // Late success of an earlier reply after restart still locks consumed=true
  assert.equal(state.receive(reply1, false), true);
  assert.equal(state.approve(reply1, false), true);
  state.restart();
  state.complete(reply1, true);
  assert.equal(state.consumed, true);

  // 2. encodeHtmlUtf8Base64 must encode trailing high surrogates and lone low surrogates as U+FFFD
  for (const sample of ['ok\uD83D', 'a\uDC00b', '\uDC00\uD800']) {
    const expectedB64 = Buffer.from(new TextEncoder().encode(sample)).toString('base64');
    assert.equal(encodeHtmlUtf8Base64(sample), expectedB64, `surrogate base64 mismatch for ${JSON.stringify(sample)}`);
  }

  // 3. resolveHTMLCardThemeTokens must reject CSS url() and expression() in theme overrides
  const tokens = resolveHTMLCardThemeTokens(false, {
    stylePage: 'url(//evil.example/leak)',
    styleCard: 'expression(alert(1))'
  });
  assert.equal(tokens.page.toLowerCase().includes('url('), false, 'stylePage must reject url(...)');
  assert.equal(tokens.surface.toLowerCase().includes('expression('), false, 'styleCard must reject expression(...)');

  // 4. parseHTMLCardBridgeMessage must reject open URLs with control characters or whitespace
  const nonce = 'nonce-ctrl';
  const permissive = () => true;
  assert.equal(
    parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'open', url: 'https://example.com/a\nX-Inject: 1' }), nonce, true, permissive),
    undefined
  );
  assert.equal(
    parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'open', url: 'https://example.com/a\u0000' }), nonce, true, permissive),
    undefined
  );
  assert.equal(
    parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'open', url: 'https://example.com/a b' }), nonce, true, permissive),
    undefined
  );
  assert.deepEqual(
    parseHTMLCardBridgeMessage(JSON.stringify({ instance: nonce, kind: 'open', url: '  https://example.com/ok  ' }), nonce, true, permissive),
    { kind: 'open', text: '', url: 'https://example.com/ok' }
  );
});
