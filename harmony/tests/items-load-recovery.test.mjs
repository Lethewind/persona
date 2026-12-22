import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) return { url: 'items-rec-so:' + specifier, shortCircuit: true };
    if (specifier.startsWith('@kit.')) return { url: 'items-rec:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier + (specifier.endsWith('.ts') || specifier.endsWith('.ets') ? '' : '.ets'), context.parentURL);
      const url = existsSync(base) ? base : new URL(base.href.replace(/\.ets$/, '.ts'));
      return { url: url.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('items-rec-so:')) return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    if (url.startsWith('items-rec:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const common = {};
          export const bundleManager = { getBundleInfoForSelf() { return { name: 'com.example.persona' }; } };
          export const cert = {};
          export const cryptoFramework = {};
          export const deviceInfo = {};
          export const url = { URL: { parseURL: value => new URL(value) } };
          export const util = { generateRandomUUID: () => 'synth-id' };
          export const hilog = { debug(){}, info(){}, warn(){}, error(){} };
          export const rcp = {};
          export const socket = {};
          export const connection = {};
          export const relationalStore = {};
          export const i18n = { getSystemLanguage() { return 'en-US'; } };
        `
      };
    }
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  ITEMS_AUTO_RETRY_DELAYS_MS,
  NON_RETRYABLE_ITEM_CODES,
  NON_RETRYABLE_ITEM_STATUSES,
  classifyItemsLoadFailure,
  classifyItemsError,
  FALLBACK_ITEMS_FAILURE
} = await import('../entry/src/main/ets/core/ItemsLoadRecovery.ts');

const { TranscriptReducer, TranscriptSync } = await import('../entry/src/main/ets/core/Domain.ts');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');

function makeItemsModel(callHandler, options = {}) {
  const sent = [];
  const diskWrites = [];
  const published = [];
  const loadStates = [];
  const errors = [];
  const repository = {
    async call(path) { return callHandler(path); },
    transport: { send(raw) { sent.push(JSON.parse(raw)); } }
  };
  const local = {
    async get() { return options.cached || ''; },
    async put(_k, v) { diskWrites.push(JSON.parse(v)); }
  };
  const model = new TranscriptModel(
    { machine: 'm-1', session: 's-1', id: 's-1' },
    repository,
    local,
    'items-rec-test',
    (items, hasMore, ready) => published.push({ items, hasMore, ready }),
    (err) => errors.push(err),
    () => {},
    () => {},
    true,
    {
      onLoadState: (state) => loadStates.push(state),
      retryDelaysMs: options.retryDelaysMs ?? [10, 15, 20],
      autoRetry: options.autoRetry ?? true
    }
  );
  return { model, sent, diskWrites, published, loadStates, errors };
}

function makeItem(seq, text = `msg ${seq}`) {
  return { id: `${seq}#0`, seq, role: 'assistant', kind: 'text', text };
}

test('ItemsLoadRecovery classifies timeouts, 5xx, network errors, and all NON_RETRYABLE_ITEM_CODES without leaking raw Go errors', () => {
  assert.deepEqual(ITEMS_AUTO_RETRY_DELAYS_MS, [2000, 5000, 10000]);

  // Timeouts -> retryable timeout headline, zero raw detail.
  for (const input of [
    { status: 408, code: 'timeout', message: 'context deadline exceeded' },
    { status: 504, code: 'gateway_timeout', message: 'Gateway Timeout' },
    { status: 0, code: 'transport_failed_2300028', message: 'Operation timed out' }
  ]) {
    const out = classifyItemsLoadFailure(input);
    assert.equal(out.kind, 'timeout');
    assert.equal(out.retryable, true);
    assert.equal(out.headlineKey, 'items_load_timeout');
    assert.equal(out.detail, '');
  }

  // All non-retryable statuses (401/403/404/409/410) & codes (including not_loaded, assistant_offline, agent_stopped, conversation_deleted).
  for (const status of NON_RETRYABLE_ITEM_STATUSES) {
    const out = classifyItemsLoadFailure({ status, code: '' });
    assert.equal(out.retryable, false, `status ${status} must not auto-retry`);
    assert.equal(out.kind, 'unavailable');
    assert.equal(out.headlineKey, 'items_load_unavailable');
  }
  for (const code of ['not_found', 'not_loaded', 'conversation_deleted', 'assistant_offline', 'agent_stopped', 'forbidden', 'unauthorized']) {
    assert.ok(NON_RETRYABLE_ITEM_CODES.includes(code));
    const out = classifyItemsLoadFailure({ status: 500, code, userMessage: 'context deadline exceeded' });
    assert.equal(out.retryable, false, `code ${code} must take 0 automatic retries`);
    assert.equal(out.kind, 'unavailable');
    assert.equal(out.detail, '', 'raw Go error must never leak in detail');
  }

  // Raw technical Go/transport errors are stripped; safe localized user_message is preserved.
  const rawErr = classifyItemsLoadFailure({ status: 502, code: 'bad_gateway', userMessage: 'dial tcp 192.0.2.1:8080: connection refused' });
  assert.equal(rawErr.retryable, true);
  assert.equal(rawErr.detail, '');

  const localizedErr = classifyItemsLoadFailure({ status: 503, code: 'unavailable', userMessage: 'History archive is temporarily reindexing.' });
  assert.equal(localizedErr.retryable, true);
  assert.equal(localizedErr.detail, 'History archive is temporarily reindexing.');

  assert.equal(classifyItemsError(new Error('EOF')).retryable, true);
  assert.equal(classifyItemsError(new Error('EOF')).detail, '');

  // Permanent 4xx statuses (except 408/429) and superseded local requests must NEVER become retryable timeouts even if body/message mentions "timeout".
  for (const input of [
    { status: 403, code: 'session_expired', message: 'session token timeout', rawBody: '{"error":"token timed out"}' },
    { status: 404, code: 'missing_archive', rawBody: '{"message":"timed out reading deleted session"}' },
    { status: 400, code: 'bad_request', message: 'invalid timeout parameter' },
    { status: 401, code: 'expired_token', rawBody: '{"detail":"auth timeout"}' },
    { status: 410, code: 'gone', message: 'session expired after timeout' }
  ]) {
    const out = classifyItemsLoadFailure(input);
    assert.equal(out.kind, 'unavailable', `status ${input.status} must remain unavailable`);
    assert.equal(out.retryable, false, `status ${input.status} must never auto-retry`);
    assert.equal(out.headlineKey, 'items_load_unavailable');
  }

  const cancelled = classifyItemsLoadFailure({
    status: 0,
    code: 'request_updated',
    message: 'previous request timed out before update'
  });
  assert.equal(cancelled.kind, 'failed');
  assert.equal(cancelled.retryable, false);

  // 408 Request Timeout and 504 Gateway Timeout still classify as retryable timeout.
  assert.equal(classifyItemsLoadFailure({ status: 408, code: '' }).kind, 'timeout');
  assert.equal(classifyItemsLoadFailure({ status: 408, code: '' }).retryable, true);
  assert.equal(classifyItemsLoadFailure({ status: 429, code: 'rate_limited' }).retryable, true);
});

test('Invariant 1: NON_RETRYABLE_ITEM_CODES (e.g. 404, 409, not_loaded, assistant_offline) schedule 0 automatic retries', async () => {
  for (const errObj of [
    Object.assign(new Error('not_loaded'), { status: 409, code: 'not_loaded' }),
    Object.assign(new Error('not_found'), { status: 404, code: 'not_found' }),
    Object.assign(new Error('assistant_offline'), { status: 503, code: 'assistant_offline' }),
    Object.assign(new Error('agent_stopped'), { status: 410, code: 'agent_stopped' }),
    Object.assign(new Error('conversation_deleted'), { status: 404, code: 'conversation_deleted' }),
    Object.assign(new Error('unauthorized'), { status: 401, code: 'unauthorized' }),
    Object.assign(new Error('forbidden'), { status: 403, code: 'forbidden' })
  ]) {
    let calls = 0;
    const { model } = makeItemsModel(async () => { calls++; throw errObj; }, { retryDelaysMs: [5, 5, 5] });
    await model.open();
    await new Promise((r) => setTimeout(r, 35));
    assert.equal(calls, 1, `non-retryable ${errObj.code} must execute 0 auto-retries`);
    assert.equal(model.anchored, false);
    assert.equal(model.pageError?.retryable, false);
    assert.equal(model.autoRetryPending, false);
    assert.equal(model.hasPendingAutoRetryTimer, false);
    await model.close();
  }
});

test('Bounded auto-retry runs at most 3 attempts on retryable failure and cleans up timers on close/pause/manual retry', async () => {
  let calls = 0;
  const { model, diskWrites } = makeItemsModel(
    async () => {
      calls++;
      throw Object.assign(new Error('context deadline exceeded'), { status: 504, code: 'timeout' });
    },
    { retryDelaysMs: [10, 15, 20] }
  );

  await model.open();
  assert.equal(calls, 1);
  assert.equal(model.pageError?.kind, 'timeout');
  assert.equal(model.autoRetryPending, true);
  assert.equal(model.hasPendingAutoRetryTimer, true);

  // Wait for all 3 bounded automatic retries to complete.
  await new Promise((r) => setTimeout(r, 120));
  assert.equal(calls, 4, '1 initial + 3 bounded automatic retries = 4 total');
  assert.equal(model.autoRetryPending, false);
  assert.equal(model.hasPendingAutoRetryTimer, false);
  assert.equal(diskWrites.length, 0);

  // Manual retryNow resets budget and clears error on success.
  let succeed = true;
  const { model: m2 } = makeItemsModel(
    async () => {
      if (!succeed) throw Object.assign(new Error('network_down'), { status: 503, code: 'unavailable' });
      return { items: [makeItem(1)], history: 'h1', to_seq: 1, has_more: false };
    },
    { retryDelaysMs: [500, 500, 500] }
  );
  succeed = false;
  await m2.open();
  assert.equal(m2.hasPendingAutoRetryTimer, true);
  // Pause on disconnect/aboutToDisappear cancels active timer immediately.
  m2.pauseAutoRetry();
  assert.equal(m2.hasPendingAutoRetryTimer, false);
  assert.equal(m2.autoRetryPending, false);

  succeed = true;
  await m2.retryNow();
  assert.equal(m2.anchored, true);
  assert.equal(m2.pageError, null);
  assert.equal(m2.retrying, false);
  await m2.close();
  await model.close();
});

test('Invariant 2: fallback:true displays items without anchoring, without clearing pageError, without locking older(), without disk cache, and converges after 3 retries', async () => {
  let latestCalls = 0;
  let olderCalls = 0;
  let serveAuthoritative = false;

  const { model, published, diskWrites } = makeItemsModel(
    async (path) => {
      if (path.includes('before_seq=')) {
        olderCalls++;
        return { items: [makeItem(1, 'older item')], history: 'h-fb', has_more: false };
      }
      latestCalls++;
      if (!serveAuthoritative) {
        return { items: [makeItem(5, 'fallback item')], history: 'h-fb', to_seq: 5, has_more: true, fallback: true };
      }
      return { items: [makeItem(5, 'authoritative item')], history: 'h-fb', to_seq: 5, has_more: false };
    },
    { retryDelaysMs: [10, 15, 20] }
  );

  await model.open();
  // Displays returned fallback item, keeps anchored=false, partial=true, pageError set, hasMore=true, 0 disk writes.
  assert.equal(published.at(-1).items.length, 1);
  assert.equal(published.at(-1).items[0].text, 'fallback item');
  assert.equal(published.at(-1).hasMore, true);
  assert.equal(model.anchored, false);
  assert.equal(model.partial, true);
  assert.deepEqual(model.pageError, FALLBACK_ITEMS_FAILURE);
  assert.equal(diskWrites.length, 0, 'fallback:true must never persist to local disk cache');

  // loadOlder / loadEarlier is NOT locked by fallback:true!
  await model.older();
  assert.equal(olderCalls, 1, 'fallback:true must preserve hasMore so older() works');
  assert.equal(diskWrites.length, 0, 'older() while unanchored/partial must still not persist to disk');

  // Consecutive fallback:true responses strictly converge after 3 auto-retries and release timer.
  await new Promise((r) => setTimeout(r, 120));
  assert.equal(latestCalls, 4, 'consecutive fallback:true converges after 1 initial + 3 retries');
  assert.equal(model.hasPendingAutoRetryTimer, false);
  assert.equal(model.autoRetryPending, false);
  assert.equal(model.anchored, false);
  assert.equal(model.pageError !== null, true);
  assert.equal(diskWrites.length, 0);

  // Subsequent authoritative manual retry anchors, clears error/partial, and persists cleanly.
  serveAuthoritative = true;
  await model.retryNow();
  assert.equal(model.anchored, true);
  assert.equal(model.partial, false);
  assert.equal(model.pageError, null);
  assert.equal(diskWrites.length, 1);
  await model.close();
});

test('Invariant 3: unanchored incremental WS pushes display items without clearing pageError, stopping auto-retry, advancing covered/loadedOnce, or writing disk cache', async () => {
  let latestCalls = 0;
  const { model, published, diskWrites } = makeItemsModel(
    async () => {
      latestCalls++;
      throw Object.assign(new Error('timeout'), { status: 504, code: 'timeout' });
    },
    { retryDelaysMs: [30, 30, 30] }
  );

  await model.open();
  assert.equal(model.anchored, false);
  assert.equal(model.pageError?.kind, 'timeout');
  assert.equal(model.hasPendingAutoRetryTimer, true);
  assert.equal(model.reducer.covered, 0);
  assert.equal(model.reducer.loadedOnce, false);

  // Incremental live WS push arrives while unanchored.
  model.receive({
    type: 'items',
    machine_id: 'm-1',
    session_id: 's-1',
    items: [makeItem(12, 'live push while unanchored')],
    history: 'h-live',
    from_seq: 11,
    to_seq: 12
  });

  // Displays the pushed item, but preserves all unanchored invariants.
  assert.equal(published.at(-1).items.some((i) => i.text === 'live push while unanchored'), true);
  assert.equal(model.anchored, false);
  assert.equal(model.pageError?.kind, 'timeout', 'unanchored WS push must never clear pageError');
  assert.equal(model.hasPendingAutoRetryTimer, true, 'unanchored WS push must never stop auto-retry');
  assert.equal(model.reducer.covered, 0, 'unanchored WS push must never advance covered');
  assert.equal(model.reducer.loadedOnce, false, 'unanchored WS push must never set loadedOnce');
  assert.equal(diskWrites.length, 0, 'unanchored WS push must never write to local cache');

  // Auto-retry still fires on schedule!
  await new Promise((r) => setTimeout(r, 50));
  assert.ok(latestCalls >= 2, 'auto-retry continued firing after unanchored WS push');
  await model.close();
});

test('Invariant 4: unanchored WS subscribe/reconnect NEVER sends since_seq, and reconnect triggers recovery only when retryable', async () => {
  // Pure TranscriptSync check.
  const reducer = new TranscriptReducer();
  reducer.restore({ items: [makeItem(5)], covered: 5, history: 'h', hasMore: false, loadedOnce: true });
  const sync = new TranscriptSync(reducer);
  assert.deepEqual(sync.reconnect(false), [{ kind: 'subscribe', foldWork: true }]);
  assert.deepEqual(sync.reconnect(true), [{ kind: 'subscribe', sinceSeq: 5, foldWork: true }]);

  // TranscriptModel with cached disk snapshot (covered=5) starts unanchored -> subscribe must NOT include since_seq!
  let mode = 'timeout';
  let latestCalls = 0;
  const cached = JSON.stringify({ items: [makeItem(5, 'cached')], covered: 5, history: 'h', hasMore: false, loadedOnce: true });
  const { model, sent } = makeItemsModel(
    async () => {
      latestCalls++;
      if (mode === 'timeout') throw Object.assign(new Error('timeout'), { status: 504, code: 'timeout' });
      if (mode === 'not_loaded') throw Object.assign(new Error('not_loaded'), { status: 409, code: 'not_loaded' });
      return { items: [makeItem(5, 'fresh'), makeItem(6, 'newer')], history: 'h', to_seq: 6, has_more: false };
    },
    { cached, retryDelaysMs: [500, 500, 500] }
  );

  await model.open();
  assert.equal(sent.length, 1);
  assert.equal(sent[0].type, 'subscribe');
  assert.equal('since_seq' in sent[0], false, 'unanchored initial subscribe must never send since_seq');

  // WS reconnect while still unanchored & retryable -> omits since_seq AND triggers recovery latest()!
  mode = 'ok';
  await model.onSocketReconnected();
  assert.equal(sent.length, 2);
  assert.equal('since_seq' in sent[1], false, 'unanchored reconnect subscribe must never send since_seq');
  assert.equal(latestCalls, 2, 'reconnect while unanchored & retryable triggers recovery fetch');
  assert.equal(model.anchored, true);
  assert.equal(model.pageError, null);

  // Now that it IS anchored, a subsequent reconnect MAY include since_seq.
  await model.onSocketReconnected();
  assert.equal(sent[2].since_seq, 6);
  await model.close();

  // WS reconnect while unanchored with non-retryable error (not_loaded) -> omits since_seq and does NOT auto-refetch!
  let nonRetryCalls = 0;
  const { model: mNonRetry, sent: sentNonRetry } = makeItemsModel(
    async () => {
      nonRetryCalls++;
      throw Object.assign(new Error('not_loaded'), { status: 409, code: 'not_loaded' });
    },
    { retryDelaysMs: [10, 10, 10] }
  );
  await mNonRetry.open();
  assert.equal(nonRetryCalls, 1);
  await mNonRetry.onSocketReconnected();
  assert.equal(nonRetryCalls, 1, 'non-retryable error must not trigger recovery fetch on WS reconnect');
  assert.equal('since_seq' in sentNonRetry.at(-1), false);
  await mNonRetry.close();
});

test('P0-3 & P2-2: unanchored WS pushes (contiguous & gap) over CACHED history (loadedOnce===true) preserve Invariant 3 without fetch_after, pseudo-anchoring, or disk writes', async () => {
  const cachedSnapshot = JSON.stringify({
    items: [makeItem(1, 'cached 1'), makeItem(2, 'cached 2')],
    covered: 2,
    history: 'h-cached',
    hasMore: true,
    loadedOnce: true
  });
  const requestedPaths = [];
  let failMode = 'timeout';
  const { model, diskWrites, published, loadStates } = makeItemsModel(
    async (path) => {
      requestedPaths.push(path);
      if (failMode === 'fallback') {
        return { history: 'h-cached', items: [makeItem(2, 'cached 2')], fallback: true, has_more: true };
      }
      throw Object.assign(new Error('timeout'), { status: 504, code: 'gateway_timeout' });
    },
    { cached: cachedSnapshot, retryDelaysMs: [60, 60, 60] }
  );

  await model.open();
  assert.equal(model.anchored, false);
  assert.equal(model.reducer.loadedOnce, true);
  assert.equal(model.reducer.covered, 2);
  assert.equal(model.pageError?.kind, 'timeout');
  assert.equal(model.autoRetryPending, true);
  assert.equal(diskWrites.length, 0);

  // Push contiguous seq 3 AND gapped seq 7 while unanchored with loadedOnce === true.
  model.receive({
    type: 'items',
    machine_id: 'm-1',
    session_id: 's-1',
    history: 'h-cached',
    from_seq: 2,
    to_seq: 3,
    items: [makeItem(3, 'live contiguous 3')]
  });
  model.receive({
    type: 'items',
    machine_id: 'm-1',
    session_id: 's-1',
    history: 'h-cached',
    from_seq: 6,
    to_seq: 7,
    items: [makeItem(7, 'live gap 7')]
  });
  await new Promise((r) => setTimeout(r, 15));

  assert.equal(model.anchored, false, 'cached unanchored WS push must NEVER pseudo-anchor');
  assert.equal(model.reducer.covered, 2, 'cached unanchored WS push must NEVER advance covered');
  assert.equal(model.pageError?.kind, 'timeout', 'cached unanchored WS push must NEVER clear pageError');
  assert.equal(model.autoRetryPending, true, 'cached unanchored WS push must NEVER stop auto-retry');
  assert.equal(diskWrites.length, 0, 'cached unanchored WS push must NEVER persist to disk');
  assert.equal(
    requestedPaths.some((p) => p.includes('after_seq=')),
    false,
    'cached unanchored WS gap push must NEVER trigger fetch_after'
  );
  assert.ok(published.at(-1).items.some((i) => i.seq === 3));
  assert.ok(published.at(-1).items.some((i) => i.seq === 7));

  // P2-2: fallback:true while retry timer already active immediately emits partial=true without triggering continueFill().
  failMode = 'fallback';
  await model.latest();
  assert.equal(loadStates.at(-1).partial, true, 'fallback:true must immediately emit partial=true even with active timer');
  assert.equal(
    requestedPaths.some((p) => p.includes('after_seq=')),
    false,
    'unanchored latest() finally must NEVER start continueFill() -> fetch_after'
  );
  await model.close();
});

test('P1-4 & P2-6: ClientModel forwards 401/403/cloudflare_access errors to failure(), Conversation keeps independent model.error visible, and Retry uses single-line ellipsis', () => {
  const clientSrc = readFileSync(
    new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url),
    'utf8'
  );
  assert.match(clientSrc, /error\.status\s*===\s*401/);
  assert.match(clientSrc, /error\.code\s*===\s*'cloudflare_access_required'/);
  assert.match(clientSrc, /if\s*\(isAuthOrConnection\s*\|\|\s*!this\.itemsPageError\)\s*this\.failure\(error\)/);

  const tmSrc = readFileSync(
    new URL('../entry/src/main/ets/models/TranscriptModel.ets', import.meta.url),
    'utf8'
  );
  assert.match(tmSrc, /this\.rewritingAnchoredHistory\s*=\s*false;\s*owner\.finishFill\(\);/);

  const convSrc = readFileSync(
    new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url),
    'utf8'
  );
  const convHostSrc = readFileSync(
    new URL('../entry/src/main/ets/components/ConversationInteractionHost.ets', import.meta.url),
    'utf8'
  );
  assert.match(convSrc, /@Builder itemsLoadErrorBanner\(\)/);
  assert.match(convSrc, /ConversationItemsLoadErrorBanner\(/);
  assert.match(convHostSrc, /\.id\('chat\.items\.error\.banner'\)/);
  assert.match(convHostSrc, /\.id\('chat\.items\.error\.retry'\)/);
  assert.match(convHostSrc, /\.labelStyle\(\{\s*maxLines:\s*1,\s*overflow:\s*TextOverflow\.Ellipsis\s*\}\)/);
  assert.match(convSrc, /if\s*\(this\.model\.error\s*&&\s*this\.model\.error\s*!==\s*this\.model\.itemsPageError\)/);
  assert.match(readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets', import.meta.url), 'utf8'), /this\.model\.itemsAnchored\s*&&\s*!this\.model\.itemsPageError/);
  assert.match(convSrc, /this\.model\.pauseTranscriptAutoRetry\(\)/);

  // All 4 locales ship every new outbound_senders_items.json key with identical key sets.
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = locales.map((loc) => {
    const json = JSON.parse(readFileSync(
      new URL(`../entry/src/main/resources/${loc}/element/outbound_senders_items.json`, import.meta.url),
      'utf8'
    ));
    return json.string.map((e) => e.name).sort();
  });
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual(keySets[i], keySets[0], `${locales[i]} must match base keys`);
  }
  assert.ok(keySets[0].includes('items_load_timeout'));
  assert.ok(keySets[0].includes('items_load_failed'));
  assert.ok(keySets[0].includes('items_load_unavailable'));
  assert.ok(keySets[0].includes('items_auto_retrying'));
  assert.ok(keySets[0].includes('outbound_sender_load_failed'));
  assert.ok(keySets[0].includes('outbound_sender_personal_warning'));
  assert.ok(keySets[0].includes('decision_allowed_edited'));
});
