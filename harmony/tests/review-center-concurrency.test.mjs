import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.ArkTS', `export const util = { TextDecoder: { create: (enc, opts) => ({
    decodeToString: (bytes) => new TextDecoder(enc, opts).decode(bytes)
  }) } };`],
  ['../platform/HubTransport', `export class HttpFailure extends Error {
    constructor(status, code = 'request_failed') { super(code); this.status = status; this.code = code; }
  }`],
  ['./HubRepository', 'export const segment = encodeURIComponent;']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'rc-conc-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('rc-conc-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('rc-conc-stub:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+|@Computed\s+/g, '');
    return { source: stripTypeScriptTypes(source, { mode: 'transform' }), format: 'module', shortCircuit: true };
  }
});

const { ReviewCenterStore } = await import('../entry/src/main/ets/models/ReviewCenterStore.ets');
const { HttpFailure } = await import('rc-conc-stub:../platform/HubTransport');

const encodeJsonBytes = (body) => ({
  data: new TextEncoder().encode(JSON.stringify(body)).buffer,
  contentType: 'application/json'
});

function makeModel({ requestDirect, call, requestBytes }) {
  return {
    profile: { id: 'hub-1', manager: 'owner', name: 'Owner', baseUrl: 'https://hub.example' },
    demo: false,
    connected: true,
    scope: () => 'hub-1/owner',
    connectionGeneration: () => 1,
    pairingRevision: () => 0,
    activeRouteUrl: () => 'https://hub.example',
    owns: (g, s) => g === 1 && s === 'hub-1/owner',
    observeEvents: () => () => {},
    repo: () => ({
      call: call || (async () => ({ reviews: [] })),
      requestDirect: requestDirect || (async () => ({})),
      transport: {
        requestBytes: requestBytes || (async () => encodeJsonBytes({}))
      }
    })
  };
}

test('ReviewCenterStore.createShare blocks overlapping double-tap submissions while mutating', async () => {
  const store = new ReviewCenterStore();
  let postCount = 0;
  let postStarted;
  let releasePost;
  const postInFlight = new Promise((resolve) => { postStarted = resolve; });
  const postGate = new Promise((resolve) => { releasePost = resolve; });

  const model = makeModel({
    requestDirect: async (path, method) => {
      if (method === 'POST' && path === '/api/v1/review-shares') {
        postCount++;
        if (postCount === 1) {
          postStarted();
          await postGate;
        }
        return {
          review: { id: 'snap-1', title: 'Design doc', status: 'active', comment_count: 0, unread_comment_count: 0 },
          public_url: 'https://hub.example/r/snap-1'
        };
      }
      return {};
    }
  });

  const draft = { markdown: '# Hello\n\nReview content.' };
  const first = store.createShare('Design doc', draft, '', 24, true, model);
  await postInFlight;
  assert.equal(store.mutating, true);

  const duplicate = await store.createShare('Design doc', draft, '', 24, true, model);
  assert.equal(duplicate, undefined, 'overlapping createShare() must be rejected while mutating');
  assert.equal(postCount, 1, 'overlapping createShare() must not issue a duplicate POST /api/v1/review-shares');
  assert.equal(store.mutating, true, 'rejected duplicate createShare() must not clear mutating flag');

  releasePost();
  const created = await first;
  assert.equal(created?.review.id, 'snap-1');
  assert.equal(store.mutating, false);
  store.dispose();
});

test('ReviewCenterStore.sendDigest blocks overlapping double-tap digest sends while digestBusy', async () => {
  const store = new ReviewCenterStore();
  let digestCount = 0;
  let digestStarted;
  let releaseDigest;
  const digestInFlight = new Promise((resolve) => { digestStarted = resolve; });
  const digestGate = new Promise((resolve) => { releaseDigest = resolve; });

  const model = makeModel({
    requestDirect: async (path, method) => {
      if (method === 'POST' && path.endsWith('/digest')) {
        digestCount++;
        if (digestCount === 1) {
          digestStarted();
          await digestGate;
        }
        return { snapshot_id: 'snap-1', sent: true, comment_count: 2 };
      }
      return {};
    }
  });

  const first = store.sendDigest('snap-1', model);
  await digestInFlight;
  assert.equal(store.digestBusy, true);

  const duplicate = await store.sendDigest('snap-1', model);
  assert.equal(duplicate, undefined, 'overlapping sendDigest() must be rejected while digestBusy');
  assert.equal(digestCount, 1, 'overlapping sendDigest() must not send duplicate digest POST');
  assert.equal(store.digestBusy, true, 'rejected duplicate sendDigest() must not clear digestBusy');

  releaseDigest();
  await first;
  assert.equal(store.digestBusy, false);
  store.dispose();
});

test('ReviewCenterStore.revokeInvite fences concurrent refreshInvites and does not leak errors across shares', async () => {
  const store = new ReviewCenterStore();
  let delete1Started;
  let releaseDelete1;
  let invitesGetStarted;
  let releaseInvitesGet;
  let delete2Started;
  let rejectDelete2;
  const delete1InFlight = new Promise((resolve) => { delete1Started = resolve; });
  const delete1Gate = new Promise((resolve) => { releaseDelete1 = resolve; });
  const invitesGetInFlight = new Promise((resolve) => { invitesGetStarted = resolve; });
  const invitesGetGate = new Promise((resolve) => { releaseInvitesGet = resolve; });
  const delete2InFlight = new Promise((resolve) => { delete2Started = resolve; });
  const delete2Gate = new Promise((_resolve, reject) => { rejectDelete2 = reject; });

  const activeInvite1 = { id: 'inv-1', snapshot_id: 'snap-1', reviewer_label: 'Alice', bypass_passcode: false, status: 'active' };
  const revokedInvite1 = { ...activeInvite1, status: 'revoked' };
  const activeInvite2 = { id: 'inv-2', snapshot_id: 'snap-1', reviewer_label: 'Bob', bypass_passcode: false, status: 'active' };

  const model = makeModel({
    requestBytes: async (path) => {
      if (path.endsWith('/snap-1')) {
        return encodeJsonBytes({
          review: { id: 'snap-1', title: 'Snap 1', markdown: '# Snap 1', status: 'active', comment_count: 0, unread_comment_count: 0 },
          comments: [],
          invites: [activeInvite1, activeInvite2]
        });
      }
      return encodeJsonBytes({
        review: { id: 'snap-2', title: 'Snap 2', markdown: '# Snap 2', status: 'active', comment_count: 0, unread_comment_count: 0 },
        comments: [],
        invites: []
      });
    },
    call: async (path) => {
      if (path.endsWith('/invites')) {
        invitesGetStarted();
        await invitesGetGate;
        return { invites: [activeInvite1, activeInvite2] };
      }
      return { reviews: [] };
    },
    requestDirect: async (path, method) => {
      if (method === 'DELETE' && path.endsWith('/invites/inv-1')) {
        delete1Started();
        await delete1Gate;
        return { invite: revokedInvite1 };
      }
      if (method === 'DELETE' && path.endsWith('/invites/inv-2')) {
        delete2Started();
        await delete2Gate;
        return { invite: { ...activeInvite2, status: 'revoked' } };
      }
      return {};
    }
  });

  await store.openShare('snap-1', model);
  assert.equal(store.detail?.invites[0].status, 'active');

  // Start DELETE inv-1, then start refreshInvites while DELETE is in flight.
  const revoke1 = store.revokeInvite('snap-1', 'inv-1', model);
  await delete1InFlight;

  const staleRefresh = store.refreshInvites('snap-1', model);
  await invitesGetInFlight;

  releaseDelete1();
  assert.equal(await revoke1, true);
  assert.equal(store.detail?.invites[0].status, 'revoked');

  releaseInvitesGet();
  await staleRefresh;
  assert.equal(
    store.detail?.invites[0].status,
    'revoked',
    'stale refreshInvites started during revokeInvite must not revert invite back to active'
  );

  // Start DELETE inv-2, navigate away to snap-2, then fail DELETE inv-2.
  const revoke2 = store.revokeInvite('snap-1', 'inv-2', model);
  await delete2InFlight;

  await store.openShare('snap-2', model);
  assert.equal(store.selectedId, 'snap-2');
  assert.equal(store.mutationError, '');

  rejectDelete2(new HttpFailure(500, 'server_error'));
  assert.equal(await revoke2, false);
  assert.equal(
    store.mutationError,
    '',
    'failed revokeInvite from previous share must not leak mutationError onto the newly opened share'
  );
  store.dispose();
});
