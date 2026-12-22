import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w28a:arkts', shortCircuit: true };
    if (specifier === '@kit.CryptoArchitectureKit') return { url: 'w28a:crypto', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w28a:basic', shortCircuit: true };
    if (specifier === '@kit.AssetStoreKit') return { url: 'w28a:asset', shortCircuit: true };
    if (specifier === '@kit.ImageKit') return { url: 'w28a:image', shortCircuit: true };
    if (specifier === '@kit.UserAuthenticationKit') return { url: 'w28a:userauth', shortCircuit: true };
    if (specifier === '@kit.CoreFileKit') return { url: 'w28a:filekit', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w28a:ability', shortCircuit: true };
    if (context.parentURL?.endsWith('/ComputerScreen.ets')) {
      if (specifier === './ClientModel') return { url: 'w28a:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'w28a:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'w28a:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets')) {
      if (specifier === '../platform/HubTransport') return { url: 'w28a:transport', shortCircuit: true };
      if (specifier === '../platform/LocalStore') return { url: 'w28a:localstore', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'w28a:repository', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(base.href + ext);
        if (existsSync(candidate)) return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w28a:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          class Encoder { encodeInto(v) { return new globalThis.TextEncoder().encode(v); } static create() { return new Encoder(); } }
          class Decoder { constructor(o = {}) { this.d = new globalThis.TextDecoder('utf-8', o); } decodeToString(v) { return this.d.decode(v); } }
          export const taskpool = { Task: class { constructor(fn, ...args) { this.fn = fn; this.args = args; } setTransferList() {} }, execute: async t => t.fn(...t.args) };
          export const util = { TextEncoder: Encoder, TextDecoder: { create(_e, o = {}) { return new Decoder(o); } } };
        `
      };
    }
    if (url === 'w28a:crypto') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `import { createHash } from 'node:crypto';
          export const cryptoFramework = {
            createMd() { const h = createHash('sha256'); return { updateSync({ data }) { h.update(data); }, digestSync() { return { data: new Uint8Array(h.digest()) }; } }; }
          };`
      };
    }
    if (url === 'w28a:basic') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const zlib = {
            createZipSync() { return { getZStream: async () => ({}), inflateInit2: async () => 0, inflate: async () => 0, inflateEnd: async () => 0 }; },
            ReturnStatus: { OK: 0, BUF_ERROR: -5 },
            CompressFlushMode: { NO_FLUSH: 0 }
          };
          export const pasteboard = {};
        `
      };
    }
    if (url === 'w28a:asset') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const asset = {
            Tag: { ALIAS: 1, SECRET: 2, DATA_LABEL_CRITICAL_1: 3, DATA_LABEL_NORMAL_1: 4, RETURN_TYPE: 5, ACCESSIBILITY: 6, SYNC_TYPE: 7, CONFLICT_RESOLUTION: 8, RETURN_LIMIT: 9 },
            ReturnType: { ALL: 10, ATTRIBUTES: 11 }, Accessibility: { DEVICE_UNLOCKED: 12 }, SyncType: { NEVER: 13 }, ConflictResolution: { OVERWRITE: 14 },
            query: q => globalThis.w28aAssets.query(q), add: q => globalThis.w28aAssets.add(q), remove: q => globalThis.w28aAssets.remove(q)
          };
        `
      };
    }
    if (url === 'w28a:image') return { format: 'module', shortCircuit: true, source: 'export const image = {};' };
    if (url === 'w28a:userauth') return { format: 'module', shortCircuit: true, source: 'export const userAuth = {};' };
    if (url === 'w28a:filekit') return { format: 'module', shortCircuit: true, source: 'export const fileIo = {}; export const storageStatistics = {};' };
    if (url === 'w28a:ability') return { format: 'module', shortCircuit: true, source: 'export const common = {};' };
    if (url === 'w28a:client') return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    if (url === 'w28a:localstore') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'w28a:repository') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export function segment(v) { return encodeURIComponent(v); }
          export class HubRepository {
            constructor(endpoint, local, changed, manager, transport) { this.endpoint = endpoint; this.transport = transport; }
          }
        `
      };
    }
    if (url === 'w28a:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(origin, id, token, pin, manager) { this.origin = origin; this.id = id; this.manager = manager; } }
          export class HubTransport {}
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
              super(code); this.status = status; this.code = code; this.rawBody = rawBody;
            }
          }
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let src = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) {
        src = src.replace(/@(?:ObservedV2|Concurrent)\s*/g, '').replace(/@Trace\s+/g, '');
      }
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

const { RFBAuth } = await import('../entry/src/main/ets/core/RFBAuth.ts');
const { RFBClient } = await import('../entry/src/main/ets/core/RFBClient.ts');
const desktop = await import('../entry/src/main/ets/core/MachineDesktop.ts');
const trackpadMod = await import('../entry/src/main/ets/core/ScreenTrackpad.ts');
const phoneScreen = await import('../entry/src/main/ets/core/PhoneScreenModel.ts');
const machineOps = await import('../entry/src/main/ets/core/MachineOps.ts');
const storageMap = await import('../entry/src/main/ets/core/StorageUsageMap.ts');
const localBuckets = await import('../entry/src/main/ets/core/LocalStorageBuckets.ts');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { ComputerScreen } = await import('../entry/src/main/ets/models/ComputerScreen.ets');
const { ScreenCredentialStore } = await import('../entry/src/main/ets/platform/ScreenCredentialStore.ets');
const { ScreenBiometricAuth } = await import('../entry/src/main/ets/platform/ScreenBiometricAuth.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');

const hex = (bytes) => Buffer.from(bytes).toString('hex');
const unhex = (s) => Uint8Array.from(Buffer.from(s, 'hex'));
const be32 = (v) => [(v >>> 24) & 255, (v >>> 16) & 255, (v >>> 8) & 255, v & 255];

async function waitFor(predicate) {
  for (let i = 0; i < 300; i++) {
    if (predicate()) return;
    await new Promise((r) => setTimeout(r, 0));
  }
  assert.fail('timed out waiting for async condition');
}

// =========================================================================
// 1. RFB Security Type 2 (DES-ECB) & RFBClient Handshake
// =========================================================================

test('RFBAuth Type 2 DES-ECB matches FIPS 46-3 vectors and Apple/OpenSSL RFB test vectors', () => {
  // Official NIST FIPS 46-3 / SP 800-17 DES-ECB vectors
  assert.equal(hex(RFBAuth.desEncryptBlock(unhex('0123456789abcdef'), unhex('133457799bbcdff1'))), '85e813540f0ab405');
  assert.equal(hex(RFBAuth.desEncryptBlock(unhex('95f8a5e5dd31d900'), unhex('0101010101010101'))), '8000000000000000');
  assert.equal(hex(RFBAuth.desEncryptBlock(unhex('6d6573736167652e'), unhex('38627974656b6579'))), '7cf45e129445d451');

  // Bit-reversal convention
  assert.equal(RFBAuth.reversedBits(0x01), 0x80);
  assert.equal(RFBAuth.reversedBits(0x73), 0xce);
  assert.equal(RFBAuth.reversedBits(0x80), 0x01);
  assert.equal(RFBAuth.reversedBits(0x5a), 0x5a);

  // Exact Apple RFBClientTests.swift:176 OpenSSL vector
  const challenge = Uint8Array.from(Array.from({ length: 16 }, (_, i) => i));
  assert.equal(hex(RFBAuth.vncResponse(challenge, 'secret')), 'ee22539f33a5983ec12f9c2edbc995dd');

  // Only first 8 bytes of password count; shorter passwords NUL-padded
  assert.equal(
    hex(RFBAuth.vncResponse(challenge, 'secretXXlonger')),
    hex(RFBAuth.vncResponse(challenge, 'secretXX'))
  );
  assert.throws(() => RFBAuth.vncResponse(new Uint8Array([1, 2, 3]), 'secret'), /rfb_crypto/);

  // Client preference order matches Apple RFBAuth.preferred: [30, 19, 2, 1]
  assert.deepEqual(RFBAuth.preferred, [30, 19, 2, 1]);
  assert.deepEqual([...RFBAuth.preferred].sort((a, b) => a - b), [...desktop.VNC_SIGN_IN_TYPES]);
});

test('RFBClient negotiates Security Type 2 with empty account and sends exact 16-byte DES response', async () => {
  const sent = [];
  const transport = {
    sendBinary(buf) { sent.push([...new Uint8Array(buf)]); return true; },
    close() {}
  };
  const states = [];
  const client = new RFBClient(
    transport,
    async () => ({ account: '', password: 'secret' }),
    () => true,
    { async inflate() { return new Uint8Array(0); }, close() {} }
  );
  client.onState = (phase, code, detail) => states.push([phase, code, detail]);
  const work = client.start();

  const challenge = Array.from({ length: 16 }, (_, i) => i);
  const name = [...new TextEncoder().encode('Ubuntu Desktop')];
  client.receive(new Uint8Array([
    ...new TextEncoder().encode('RFB 003.008\n'),
    1, 2, // server offers Security Type 2 only
    ...challenge
  ]));
  await waitFor(() => sent.length >= 3);
  assert.deepEqual(sent[1], [2], 'selected VNC Auth type 2');
  assert.equal(hex(sent[2]), 'ee22539f33a5983ec12f9c2edbc995dd', 'sent exact 16-byte DES challenge response');

  // Server accepts auth -> ServerInit -> live
  client.receive(new Uint8Array([
    0, 0, 0, 0,
    0, 2, 0, 1,
    ...new Array(16).fill(0),
    ...be32(name.length), ...name
  ]));
  await waitFor(() => states.some(([phase]) => phase === 'live'));
  assert.equal(client.serverName, 'Ubuntu Desktop');
  client.close();
  await work;
});

// =========================================================================
// 2. Linux Desktop VNC Routing, Wire.supportsScreen, & Empty-Account Store
// =========================================================================

test('Wire.ResourceRow.supportsScreen allows Linux with VNC and routes dynamic port with empty account', async () => {
  const mac = ResourceRow.from({ id: 'mac-1', os: 'darwin', online: true, trust: 'confirmed' }, 'machine');
  const linuxReady = ResourceRow.from({
    id: 'linux-1', os: 'linux', online: true, trust: 'confirmed',
    desktop: { vnc: true, port: 5901, version: 'RFB 003.008', security_types: [2, 1] }
  }, 'machine');
  const linuxOff = ResourceRow.from({
    id: 'linux-2', os: 'linux', online: true, trust: 'confirmed',
    desktop: { vnc: false }
  }, 'machine');
  const linuxUnsupported = ResourceRow.from({
    id: 'linux-3', os: 'linux', online: true, trust: 'confirmed',
    desktop: { vnc: true, port: 5900, security_types: [99] }
  }, 'machine');

  assert.equal(mac.supportsScreen(), true);
  assert.equal(linuxReady.supportsScreen(), true);
  assert.equal(linuxReady.isLinuxDesktop(), true);
  assert.equal(linuxReady.desktopInfo().vncPort, 5901);
  assert.equal(linuxOff.supportsScreen(), false);
  assert.equal(linuxUnsupported.supportsScreen(), false);

  assert.equal(desktop.canConnectVnc('', 'secret', true), true);
  assert.equal(desktop.canConnectVnc('', 'secret', false), false);
  assert.equal(desktop.canConnectVnc('alice', 'secret', false), true);
  assert.equal(desktop.defaultScreenAccount('/Users/alice'), 'alice');
  assert.equal(desktop.defaultScreenAccount('/home/bob'), 'bob');

  // Verify ComputerScreen.open() on Linux fetches /desktop, connects /ports/5901/connect, accepts empty account
  const calls = [];
  const streams = [];
  let onBinary;
  const fakeStream = {
    sent: [],
    async connect(_m, _s, bin) { onBinary = bin; },
    sendBinary(buf) { this.sent.push([...new Uint8Array(buf)]); return true; },
    close() {}
  };
  const repo = {
    async call(path) {
      calls.push(path);
      return { vnc: true, port: 5901, version: 'RFB 003.008', security_types: [2] };
    },
    transport: {
      stream(path) { streams.push(path); return fakeStream; },
      request: async () => '{}'
    }
  };
  const owner = {
    demo: false, connected: true, profile: { id: 'hub', hubId: 'h1', manager: 'work' },
    machines: [linuxReady],
    async viewFor() { return this; },
    connectionGeneration() { return 1; },
    scope() { return 'hub:work'; },
    owns() { return true; },
    repo() { return repo; }
  };

  const screen = new ComputerScreen();
  const opening = screen.open(owner, linuxReady);
  try {
    await waitFor(() => onBinary !== undefined);
    assert.deepEqual(calls, ['/api/v1/machines/linux-1/desktop']);
    assert.deepEqual(streams, ['/api/v1/machines/linux-1/ports/5901/connect']);
    assert.equal(screen.isLinuxDesktop, true);
    assert.equal(screen.vncPort, 5901);

    const challenge = Array.from({ length: 16 }, (_, i) => i);
    onBinary(new Uint8Array([...new TextEncoder().encode('RFB 003.008\n'), 1, 2, ...challenge]).buffer);
    await waitFor(() => screen.credentialsRequested);
    assert.equal(screen.submitCredentials('', 'secret', false), true);
    await waitFor(() => fakeStream.sent.length >= 3);
    assert.equal(hex(fakeStream.sent[2]), 'ee22539f33a5983ec12f9c2edbc995dd');
  } finally {
    screen.close();
    await opening;
  }
});

test('ScreenCredentialStore supports empty-account Linux VNC credentials', async (t) => {
  const records = new Map();
  const keyOf = (q) => Buffer.from(q.get(1)).toString('hex');
  const cloneMap = (m) => {
    const out = new Map();
    for (const [k, v] of m.entries()) {
      out.set(k, v instanceof Uint8Array ? new Uint8Array(v) : v);
    }
    return out;
  };
  globalThis.w28aAssets = {
    async add(entry) { records.set(keyOf(entry), cloneMap(entry)); },
    async query(q) {
      const hit = records.get(keyOf(q));
      return hit ? [cloneMap(hit)] : [];
    },
    async remove(q) { records.delete(keyOf(q)); }
  };
  t.after(() => { delete globalThis.w28aAssets; });

  const store = new ScreenCredentialStore('p1', 'h1', 'pin', 'mgr', 'linux-1', 'uid-1');
  await store.save({ account: '', password: 'vnc-only-password' });
  const loaded = await store.load();
  assert.deepEqual([loaded.account, loaded.password], ['', 'vnc-only-password']);
});

// =========================================================================
// 3. Trackpad, Modifiers, PhoneScreenLink, One-Tap Lock/Unlock
// =========================================================================

test('ScreenTrackpad relative motion, tap-click, two-finger right-click, tap-drag, and centerPointer', () => {
  const tp = new trackpadMod.ScreenTrackpad();
  // Relative drag moves pointer from (0.5, 0.5)
  assert.deepEqual(tp.touch('down', 100, 100, 1, 200, 200, 1000), []);
  const moved = tp.touch('move', 120, 110, 1, 200, 200, 1020);
  assert.equal(moved.length, 1);
  assert.equal(moved[0].buttons, 0);
  assert.ok(moved[0].x > 0.5 && moved[0].y > 0.5);
  assert.deepEqual(tp.touch('up', 120, 110, 0, 200, 200, 1040), []);

  // Single tap -> left click (button 1 down + up)
  tp.touch('down', 50, 50, 1, 200, 200, 2000);
  const tapClick = tp.touch('up', 51, 50, 0, 200, 200, 2050);
  assert.deepEqual(tapClick.map((e) => e.buttons), [1, 0]);

  // Tap then touch down within window -> drag holds button 1 until up
  const dragDown = tp.touch('down', 50, 50, 1, 200, 200, 2150);
  assert.deepEqual(dragDown.map((e) => e.buttons), [1]);
  const dragMove = tp.touch('move', 70, 50, 1, 200, 200, 2180);
  assert.equal(dragMove[0].buttons, 1);
  const dragUp = tp.touch('up', 70, 50, 0, 200, 200, 2220);
  assert.deepEqual(dragUp.map((e) => e.buttons), [0]);

  // Two-finger quick tap -> right click (button 4 down + up)
  tp.touch('down', 80, 80, 2, 200, 200, 3000);
  const rightClick = tp.touch('up', 80, 80, 0, 200, 200, 3080);
  assert.deepEqual(rightClick.map((e) => e.buttons), [4, 0]);

  // Center Pointer snaps back to (0.5, 0.5)
  const centered = tp.centerPointer();
  assert.deepEqual(centered, { x: 0.5, y: 0.5, buttons: 0 });
  assert.deepEqual(trackpadMod.combineModifiers([0xffeb], [0xffe1, 0xffeb]), [0xffeb, 0xffe1]);
});

test('ComputerScreen One-Tap Lock, Biometric Unlock audit POST (empty body), Clipboard, and PhoneScreenLink', async () => {
  const mac = ResourceRow.from({ id: 'mac-1', os: 'darwin', online: true, trust: 'confirmed', manager: 'work' }, 'machine');
  const requests = [];
  let onBinary;
  const fakeStream = {
    sent: [],
    async connect(_m, _s, bin) { onBinary = bin; },
    sendBinary(buf) { this.sent.push([...new Uint8Array(buf)]); return true; },
    close() {}
  };
  const repo = {
    async call(path) {
      if (path.endsWith('/computer')) {
        return {
          enabled: true, screen_sharing: true, desktop: 'locked',
          displays: [{ id: 1, x: 0, y: 0, width: 1512, height: 982, main: true, scale: 2 }],
          phone_screen: { version: 1, permission: 'granted' }
        };
      }
      if (path.endsWith('/computer/clipboard')) {
        return { text: 'from mac clipboard' };
      }
      return {};
    },
    transport: {
      stream(path) { requests.push({ kind: 'stream', path }); return fakeStream; },
      async request(path, method, body) {
        requests.push({ kind: 'http', path, method, body });
        if (path.endsWith('/computer/lock')) return JSON.stringify({ enabled: true, desktop: 'locked' });
        if (path.endsWith('/computer/unlocking')) return JSON.stringify({ enabled: true, desktop: 'active' });
        if (path.endsWith('/computer/phone-screen')) {
          const parsed = JSON.parse(body);
          if (parsed.op === 'start') {
            return JSON.stringify({
              display: { id: 2, x: 1512, y: 0, width: 390, height: 844, scale: 2 },
              displays: [
                { id: 1, x: 0, y: 0, width: 1512, height: 982, main: true, scale: 2 },
                { id: 2, x: 1512, y: 0, width: 390, height: 844, scale: 2 }
              ]
            });
          }
          if (parsed.op === 'windows') {
            return JSON.stringify({
              windows: [{ pid: 410, window: 1001, app: 'VSCode', title: 'persona', minimized: false, placed: false }]
            });
          }
          if (parsed.op === 'place') {
            return JSON.stringify({
              display: { id: 2, x: 1512, y: 0, width: 390, height: 844, scale: 2 },
              placed: { pid: 410, window: 1001, app: 'VSCode', title: 'persona', placed: true }
            });
          }
          return '{}';
        }
        return '{}';
      }
    }
  };
  const owner = {
    demo: false, connected: true, profile: { id: 'hub', hubId: 'h1', manager: 'work' },
    machines: [mac],
    async viewFor() { return this; },
    connectionGeneration() { return 1; },
    scope() { return 'hub:work'; },
    owns() { return true; },
    repo() { return repo; }
  };

  ScreenBiometricAuth.setTestHandler(async (title) => ({ authenticated: title.includes('mac-1'), reason: 'ok' }));
  const authRes = await ScreenBiometricAuth.authenticate('Unlock mac-1');
  assert.equal(authRes.authenticated, true);
  ScreenBiometricAuth.setTestHandler(undefined);

  const screen = new ComputerScreen();
  const opening = screen.open(owner, mac);
  try {
    await waitFor(() => onBinary !== undefined);
    const streamReq = requests.find((r) => r.kind === 'stream');
    assert.match(streamReq.path, /^\/api\/v1\/machines\/mac-1\/ports\/5900\/connect\?pair=[0-9a-f]{32}$/);

    const name = [...new TextEncoder().encode('Mac')];
    onBinary(new Uint8Array([
      ...new TextEncoder().encode('RFB 003.008\n'),
      1, 1, 0, 0, 0, 0,
      0, 2, 0, 1, ...new Array(16).fill(0), ...be32(name.length), ...name
    ]).buffer);
    await waitFor(() => screen.phase === 'live');
    screen.keysReadyAt = 0; // avoid 3.5s settle wait in test

    // Lock
    assert.equal(await screen.lockComputer(), true);
    assert.ok(requests.some((r) => r.path === '/api/v1/machines/mac-1/computer/lock' && r.method === 'POST'));

    // One-Tap Unlock (Shift + password + Return over RFB + audit POST .../unlocking with empty body!)
    const sentBefore = fakeStream.sent.length;
    assert.equal(await screen.unlockWithKeptPassword('pass', 0), true);
    assert.ok(fakeStream.sent.length > sentBefore, 'unlock typed Shift + password + Return over RFB');
    const auditReq = requests.find((r) => r.path === '/api/v1/machines/mac-1/computer/unlocking');
    assert.equal(auditReq.method, 'POST');
    assert.equal(auditReq.body, '', 'unlocking audit call sends empty body');

    // Two-way clipboard
    assert.equal(await screen.readRemoteClipboard(), 'from mac clipboard');
    assert.equal(await screen.writeRemoteClipboard('hello mac', true), true);
    const clipPost = requests.find((r) => r.path === '/api/v1/machines/mac-1/computer/clipboard');
    assert.equal(clipPost.method, 'POST');
    assert.deepEqual(JSON.parse(clipPost.body), { text: 'hello mac' });

    // Phone Screen Link start -> display crop matches ID '2' (no 'm:' prefix!) -> windows -> place -> stop
    assert.equal(await screen.startPhoneScreen(390, 844), true);
    assert.equal(screen.phoneScreenPhase, 'on');
    assert.equal(screen.selectedDisplay, '2', 'Phone Screen must match ScreenDisplay.key ("2"), not "m:2"');
    // Simulate RFB DesktopSize resize covering main (1512x982@2x) + portrait (390x844@2x) = 3804x1964
    const extW = (1512 + 390) * 2;
    const extH = 982 * 2;
    onBinary(new Uint8Array([
      0, 0, 0, 1,
      0, 0, 0, 0,
      (extW >>> 8) & 255, extW & 255,
      (extH >>> 8) & 255, extH & 255,
      ...be32(-223)
    ]).buffer);
    await waitFor(() => screen.remoteWidth === extW && screen.remoteHeight === extH);
    assert.equal(screen.selectedDisplay, '2', 'chooseView must keep Phone Screen display "2" selected after resize');
    const selectedObj = screen.displays.find((d) => d.key === '2');
    assert.ok(selectedObj, 'display "2" must be present in screen.displays');
    assert.equal(selectedObj.width, 390 * 2);
    assert.equal(selectedObj.height, 844 * 2);

    const wins = await screen.loadPhoneScreenWindows();
    assert.equal(wins.length, 1);
    assert.equal(await screen.placePhoneScreenWindow(wins[0]), true);
    assert.equal(screen.phoneScreenPlaced.window, 1001);
    assert.equal(screen.selectedDisplay, '2');
    await screen.stopPhoneScreen();
    assert.equal(screen.phoneScreenPhase, 'off');
  } finally {
    screen.close();
    await opening;
  }

  assert.equal(phoneScreen.phoneScreenErrorKey('permission'), 'phone_screen_err_permission');
  assert.equal(phoneScreen.phoneScreenErrorKey('busy'), 'phone_screen_err_busy');
  assert.equal(phoneScreen.phoneScreenAspectWithinTolerance(390, 844, 392, 840), true);
});

// =========================================================================
// 4. Machine Detail Ops (Doctor, Computer, Clipboard, Engine, Core Bars)
// =========================================================================

test('MachineOps parses Doctor, Computer, Clipboard, Engine sets, and Per-Core CPU bars', () => {
  const report = machineOps.parseDoctorReport({
    ok: false,
    checks: [
      { name: 'node.sock', status: 'ok', state: '', detail: 'ok', hint: '', items: [] },
      { name: 'claude-settings.json', status: 'warn', state: 'stale', detail: 'out of date', hint: 'fix', items: [] },
      { name: 'herdr', status: 'warn', state: '', detail: 'stopped', hint: '', items: [] },
      { name: 'global-permission-hooks', status: 'warn', state: '', detail: 'custom hook', hint: 'check', items: [] }
    ],
    fixed: []
  });
  const features = machineOps.deriveNodeHealthFeatures(report, 'herdr');
  const approvals = features.find((f) => f.id === 'approvals');
  const terminal = features.find((f) => f.id === 'terminal');
  assert.equal(approvals.state, 'partial');
  assert.equal(approvals.noteKey, 'doctor_note_stale');
  assert.equal(terminal.state, 'broken', 'herdr engine makes optional herdr warn broken');
  assert.equal(machineOps.fixableDoctorChecks(report).length, 1);
  assert.equal(machineOps.infoDoctorChecks(report).length, 1);
  assert.equal(machineOps.summarizeNodeHealth(features).attention, 2);
  assert.equal(machineOps.classifyDoctorUnavailable(403, ''), 'forbidden');
  assert.equal(machineOps.classifyDoctorUnavailable(500, 'unknown method node.doctor'), 'old_node');

  // Engine picker payload for single, multi-set default move, and empty host set
  const multiMachine = { engine: 'herdr', engine_hosts: ['herdr', 'orca'], engine_default: 'herdr' };
  assert.equal(machineOps.isMachineEngineSet(multiMachine), true);
  assert.deepEqual(machineOps.buildEngineSaveBody('orca', multiMachine), { hosts: ['herdr', 'orca'], default: 'orca' });
  assert.deepEqual(machineOps.buildEngineSaveBody(machineOps.NO_ENGINE_ID, multiMachine), { hosts: [], default: '' });
  assert.deepEqual(machineOps.buildEngineSaveBody('paseo', { engine: 'herdr' }), { engine: 'paseo' });

  // Per-core CPU bars
  const cores = machineOps.parseCoreUsages({ cores: [12, 88.5, 45, 105] });
  assert.deepEqual(cores, [12, 88.5, 45, 100]);
  assert.equal(machineOps.busiestCorePercent(cores), 100);

  // Computer app revoke URL uses expected_manager when provided
  assert.equal(
    machineOps.machineComputerAppRemovePath('mac-1', 'com.apple.Safari', 'mgr-1'),
    '/api/v1/machines/mac-1/computer/apps/revoke/com.apple.Safari?expected_manager=mgr-1'
  );
});

// =========================================================================
// 5. StorageUsageMap Reclaim/Offload & Local 8-Category Sandbox Storage
// =========================================================================

test('StorageUsageMap parses cache_id, cache_in_use, app, reclaim routes, and 409/422 offload errors', () => {
  const report = storageMap.parseStorageUsageReport({
    machine_id: 'mac-1',
    state: 'ready',
    home: '/Users/alice',
    node: {
      id: 'root', name: 'Mac', kind: 'root', category: 'other', bytes: 1000, has_children: true,
      children: [
        {
          id: '/Users/alice/Library/Caches/cargo', name: 'cargo', path: '/Users/alice/Library/Caches/cargo',
          kind: 'dir', category: 'cache', bytes: 500, cache_id: 'cargo', cache_in_use: true
        },
        {
          id: '/Applications/Xcode.app', name: 'Xcode', path: '/Applications/Xcode.app',
          kind: 'app', category: 'apps', bytes: 400, app: { bundle_id: 'com.apple.dt.Xcode', version: '16.2' }
        }
      ]
    }
  });
  assert.equal(report.node.children[0].cache_id, 'cargo');
  assert.equal(report.node.children[0].cache_in_use, true);
  assert.deepEqual(report.node.children[1].app, { bundle_id: 'com.apple.dt.Xcode', version: '16.2' });

  // Real server routes (NO /machines/{id}/usage/{clean,trash,offload}!)
  assert.equal(storageMap.storageTrashPath('mac-1'), '/api/v1/machines/mac-1/storage/trash');
  assert.equal(storageMap.storageTrashUndoPath('mac-1'), '/api/v1/machines/mac-1/storage/trash/undo');
  assert.equal(storageMap.storageTrashPurgePath('mac-1'), '/api/v1/machines/mac-1/storage/trash/purge');
  assert.equal(storageMap.machineCleanupPath('mac-1'), '/api/v1/machines/mac-1/cleanup');
  assert.equal(storageMap.offloadProvidersPath('mac-1'), '/api/v1/extensions/-/offload?machine=mac-1');
  assert.equal(
    storageMap.offloadInventoryPath('cloud-archive', 'archive', 'mac-1', true),
    '/api/v1/extensions/cloud-archive/-/offload/archive/inventory?machine=mac-1&refresh=1'
  );
  assert.equal(
    storageMap.offloadRunPath('cloud-archive', 'archive'),
    '/api/v1/extensions/cloud-archive/-/offload/archive/run'
  );
  assert.equal(
    storageMap.offloadJobPath('cloud-archive', 'archive', 'job-9', 'mac-1'),
    '/api/v1/extensions/cloud-archive/-/offload/archive/jobs/job-9?machine=mac-1'
  );

  // 409 tool_install_required vs 409 node_outdated & 422 offload_refused & dry_run missing ok -> false
  const err409 = storageMap.parseOffloadRunError(
    409, 'tool_install_required',
    JSON.stringify({ code: 'tool_install_required', error: 'rclone missing', tool: { name: 'rclone', title: 'rclone CLI', installed: false } })
  );
  assert.equal(err409.kind, 'tool_install_required');
  assert.equal(err409.tool.shownName, 'rclone CLI');

  const err409Outdated = storageMap.parseOffloadRunError(
    409, 'node_outdated',
    JSON.stringify({ code: 'node_outdated', error: 'Update node first' })
  );
  assert.equal(err409Outdated.kind, 'other', '409 node_outdated must NOT be misclassified as tool_install_required');
  assert.equal(err409Outdated.code, 'node_outdated');

  const dryRunMissingOk = storageMap.parseOffloadRunResult({
    status: 'ok',
    items: [
      { path: '/Users/alice/ok.zip', ok: true, bytes: 100 },
      { path: '/Users/alice/blocked.zip', reason: 'Protected path', bytes: 200 }
    ]
  });
  assert.equal(dryRunMissingOk.items[0].ok, true);
  assert.equal(dryRunMissingOk.items[1].ok, false, 'omitted ok (Go omitempty) must default to false');

  const err422 = storageMap.parseOffloadRunError(
    422, 'offload_refused',
    JSON.stringify({ code: 'offload_refused', error: 'protected', items: [{ path: '/Users/alice/.ssh', refusal: 'credentials', reason: 'Protected credentials' }] })
  );
  assert.equal(err422.kind, 'offload_refused');
  assert.equal(err422.items[0].refusal, 'credentials');
});

test('StorageUsageMap skips in-use caches & nested double-counts, blocks cross-hub fallback, handles Windows breadcrumbs, and guards non-finite inputs', () => {
  // 1. In-use caches must never be recommended for clean/trash, and children of an already-selected reclaimable node must not double-count.
  const report = storageMap.parseStorageUsageReport({
    machine_id: 'mac-1',
    state: 'ready',
    home: '/Users/alice',
    node: {
      id: 'root', name: 'Mac', kind: 'root', category: 'other', bytes: 2000, has_children: true,
      children: [
        {
          id: 'cache-busy', name: 'cargo', path: '/Users/alice/Library/Caches/cargo',
          kind: 'dir', category: 'cache', bytes: 900, can_trash: true, cache_id: 'cargo', cache_in_use: true
        },
        {
          id: 'cache-idle', name: 'go-build', path: '/Users/alice/Library/Caches/go-build',
          kind: 'dir', category: 'cache', bytes: 600, cache_id: 'go-build', cache_in_use: false,
          children: [
            {
              id: 'cache-idle-sub', name: 'sub', path: '/Users/alice/Library/Caches/go-build/sub',
              kind: 'dir', category: 'cache', bytes: 500, can_trash: true
            }
          ]
        },
        {
          id: 'trash-ok', name: 'Downloads', path: '/Users/alice/Downloads/big.iso',
          kind: 'file', category: 'personal', bytes: 300, can_trash: true
        }
      ]
    }
  });
  const candidates = storageMap.extractStorageReclaimCandidates(report.node, [], 5);
  assert.deepEqual(
    candidates.map((c) => [c.id, c.action]),
    [['cache-idle', 'clean'], ['trash-ok', 'trash']]
  );
  assert.deepEqual(storageMap.extractStorageReclaimCandidates(report.node, [], Number.NaN), []);

  // 2. Scoped initialRow (group/manager specified) must not fall back to another hub's machine with the same id.
  const hubAMac = { id: 'mac-1', group: 'hub-a', manager: 'mgr-a', title: 'Hub A Mac' };
  const hubBMac = { id: 'mac-1', group: 'hub-b', manager: 'mgr-b', title: 'Hub B Mac' };
  assert.equal(storageMap.resolveStorageTargetIndex([hubAMac], hubBMac, '', 'mac-1'), -1);

  // 3. Windows paths and homePath must produce valid backslash breadcrumbs.
  const winHomeCrumbs = storageMap.buildStorageBreadcrumbs('Win PC', 'C:\\Users\\alice\\Documents\\Reports\\', 'C:\\Users\\alice\\');
  assert.deepEqual(winHomeCrumbs, [
    { label: 'Win PC', path: '' },
    { label: '~', path: 'C:\\Users\\alice' },
    { label: 'Documents', path: 'C:\\Users\\alice\\Documents' },
    { label: 'Reports', path: 'C:\\Users\\alice\\Documents\\Reports' }
  ]);
  const winDriveCrumbs = storageMap.buildStorageBreadcrumbs('Win PC', 'D:\\Games\\Demo', 'C:\\Users\\alice');
  assert.deepEqual(winDriveCrumbs, [
    { label: 'Win PC', path: '' },
    { label: 'D:', path: 'D:\\' },
    { label: 'Games', path: 'D:\\Games' },
    { label: 'Demo', path: 'D:\\Games\\Demo' }
  ]);

  // 4. Non-finite waitMs and volume.total_bytes must be guarded cleanly.
  assert.equal(
    storageMap.storageUsagePath('mac-1', '/tmp', false, Number.NaN),
    '/api/v1/machines/mac-1/storage/usage?path=%2Ftmp&wait_ms=1500'
  );
  const badVol = storageMap.parseStorageUsageReport({
    machine_id: 'mac-1',
    volume: { mount: '/', total_bytes: Number.NaN, used_bytes: 0, free_bytes: 0 },
    node: { id: 'root', name: 'Mac', kind: 'root', category: 'other', bytes: 100 }
  });
  assert.equal(badVol.volume, null);
});

test('LocalStorageBuckets classifies all 8 sandbox categories and keeps appData non-clearable', () => {
  assert.deepEqual(
    localBuckets.LOCAL_STORAGE_SPECS.map((s) => s.kind),
    ['agentChats', 'chatImages', 'feishuMedia', 'pageState', 'web', 'network', 'other', 'appData']
  );
  assert.equal(localBuckets.CLEARABLE_LOCAL_STORAGE_KINDS.includes('appData'), false);
  assert.equal(localBuckets.classifyLocalCacheEntry('chat-cache-v1'), 'agentChats');
  assert.equal(localBuckets.classifyLocalCacheEntry('chat-images'), 'chatImages');
  assert.equal(localBuckets.classifyLocalCacheEntry('message-images'), 'chatImages');
  assert.equal(localBuckets.classifyLocalCacheEntry('lark-media'), 'feishuMedia');
  assert.equal(localBuckets.classifyLocalCacheEntry('state'), 'pageState');
  assert.equal(localBuckets.classifyLocalCacheEntry('WebKit'), 'web');
  assert.equal(localBuckets.classifyLocalCacheEntry('http-cache'), 'network');
  assert.equal(localBuckets.classifyLocalCacheEntry('misc-tmp'), 'other');
  assert.equal(localBuckets.classifyLocalTempEntry('lark-video-1.mp4'), 'feishuMedia');
  assert.equal(localBuckets.classifyLocalTempEntry('scratch.bin'), 'other');

  const summary = localBuckets.buildLocalStorageSummary(
    { agentChats: 1000, chatImages: 2000, appData: 4000 },
    5000, // bundleDataBytes > scanned appData -> reconciles to 5000
    4500  // bundleCacheBytes > scanned clearable (3000) -> extra 1500 attributed to other
  );
  assert.equal(summary.clearableBytes, 4500);
  assert.equal(summary.appDataBytes, 5000);
  assert.equal(summary.totalBytes, 9500);
  const segs = localBuckets.buildLocalStorageSegments(summary);
  assert.equal(segs.length, 4); // agentChats, chatImages, other, appData
});

// =========================================================================
// 6. DemoRepository End-to-End Route Fidelity
// =========================================================================

test('DemoRepository faithfully implements desktop, computer, phone-screen, clipboard, doctor, engine, storage reclaim, and offload', async () => {
  const repo = new DemoRepository();

  // Linux desktop vs Mac 404
  const linuxDesk = await repo.call('/api/v1/machines/demo-linux/desktop');
  assert.equal(linuxDesk.vnc, true);
  assert.equal(linuxDesk.port, 5901);
  await assert.rejects(() => repo.call('/api/v1/machines/demo-mac/desktop'), (e) => e.status === 404);

  // Computer Cua / Lock / Unlocking / Apps
  const comp0 = await repo.call('/api/v1/machines/demo-mac/computer');
  assert.equal(comp0.enabled, true);
  const compLocked = await repo.call('/api/v1/machines/demo-mac/computer/lock', 'POST', {});
  assert.equal(compLocked.desktop, 'locked');
  const compUnlocked = await repo.call('/api/v1/machines/demo-mac/computer/unlocking', 'POST', {});
  assert.equal(compUnlocked.desktop, 'active');
  const compX264 = await repo.call('/api/v1/machines/demo-mac/computer', 'PUT', { no_auto_lock: true, screen_x264: true });
  assert.equal(compX264.no_auto_lock, true);
  assert.equal(compX264.screen_x264, true);

  const appsBefore = await repo.call('/api/v1/machines/demo-mac/computer/apps');
  assert.equal(appsBefore.apps.length, 2);
  const appsAfter = await repo.call('/api/v1/machines/demo-mac/computer/apps/revoke/com.apple.Safari?expected_manager=demo', 'DELETE', {});
  assert.equal(appsAfter.apps.length, 1);

  // Computer Clipboard & Machine Clipboard Share
  await repo.call('/api/v1/machines/demo-mac/computer/clipboard', 'POST', { text: 'vnc-text' });
  assert.equal((await repo.call('/api/v1/machines/demo-mac/computer/clipboard')).text, 'vnc-text');
  await repo.call('/api/v1/machines/demo-mac/clipboard/settings', 'PUT', { enabled: true });
  await repo.call('/api/v1/machines/demo-mac/clipboard', 'PUT', { text: 'shared-text' });
  assert.equal((await repo.call('/api/v1/machines/demo-mac/clipboard')).text, 'shared-text');

  // Phone Screen
  const psStart = await repo.call('/api/v1/machines/demo-mac/computer/phone-screen', 'POST', { pair: 'abc123', op: 'start', width: 390, height: 844 });
  assert.equal(psStart.display.width, 390);
  const psWins = await repo.call('/api/v1/machines/demo-mac/computer/phone-screen', 'POST', { pair: 'abc123', op: 'windows' });
  assert.ok(psWins.windows.length >= 2);
  const psPlace = await repo.call('/api/v1/machines/demo-mac/computer/phone-screen', 'POST', { pair: 'abc123', op: 'place', pid: 410, window: 1001 });
  assert.equal(psPlace.placed.placed, true);
  await repo.call('/api/v1/machines/demo-mac/computer/phone-screen', 'POST', { pair: 'abc123', op: 'stop' });

  // Node Doctor & Fix
  const docBefore = await repo.call('/api/v1/machines/demo-mac/doctor');
  assert.equal(docBefore.ok, false);
  const docAfter = await repo.call('/api/v1/machines/demo-mac/doctor/fix', 'POST', {});
  assert.equal(docAfter.ok, true);
  assert.deepEqual(docAfter.fixed, ['claude-settings.json']);

  // Engine & BotMux
  const updatedMachine = await repo.call('/api/v1/machines/demo-mac/engine', 'PUT', { engine: 'orca' });
  assert.equal(updatedMachine.engine, 'orca');
  const bm = await repo.call('/api/v1/machines/demo-mac/botmux', 'PUT', { on: false });
  assert.equal(bm.on, false);

  // Per-core CPU metrics
  const metrics = await repo.call('/api/v1/machines/demo-mac/metrics?range=1h');
  assert.ok(Array.isArray(metrics.metrics.latest.cores) && metrics.metrics.latest.cores.length === 12);

  // Storage usage enriched fields + trash/undo/purge + cleanup
  const caches = storageMap.parseStorageUsageReport(await repo.call('/api/v1/machines/demo-mac/storage/usage?path=%2Fdemo%2Fhome%2FLibrary%2FCaches'));
  assert.equal(caches.node.children[0].cache_id, 'hvigor');
  assert.equal(caches.node.children[1].cache_in_use, true);
  const appsUsage = storageMap.parseStorageUsageReport(await repo.call('/api/v1/machines/demo-mac/storage/usage?path=%2FApplications'));
  assert.equal(appsUsage.node.children[0].app.bundle_id, 'com.huawei.deveco.studio');

  await assert.rejects(() => repo.call('/api/v1/machines/demo-mac/storage/trash', 'POST', { paths: ['/demo/home/Projects/archive.tar.gz'] }),
    (e) => e.status === 400 && e.code === 'confirmation_required');
  const dry = storageMap.parseStorageTrashResult(await repo.call('/api/v1/machines/demo-mac/storage/trash', 'POST', { paths: ['/demo/home/Projects/archive.tar.gz'], dry_run: true }));
  assert.equal(dry.dry_run, true);
  assert.equal(dry.items[0].status, 'preview');
  const trashed = storageMap.parseStorageTrashResult(await repo.call('/api/v1/machines/demo-mac/storage/trash', 'POST', { paths: ['/demo/home/Projects/archive.tar.gz'], confirm: true }));
  assert.equal(trashed.trash_ids.length, 1);
  const undone = storageMap.parseStorageUntrashResult(await repo.call('/api/v1/machines/demo-mac/storage/trash/undo', 'POST', { trash_ids: trashed.trash_ids }));
  assert.equal(undone.restored.length, 1);

  const trashed2 = storageMap.parseStorageTrashResult(await repo.call('/api/v1/machines/demo-mac/storage/trash', 'POST', { paths: ['/demo/home/Projects/archive.tar.gz'], confirm: true }));
  const purged = storageMap.parseStoragePurgeResult(await repo.call('/api/v1/machines/demo-mac/storage/trash/purge', 'POST', { trash_ids: trashed2.trash_ids, confirm: true }));
  assert.ok(purged.freed_bytes > 0);

  const cleaned = storageMap.parseMachineCleanupResult(await repo.call('/api/v1/machines/demo-mac/cleanup', 'POST', { ids: ['hvigor'] }));
  assert.ok(cleaned.freed_bytes > 0);

  // disk_offload providers -> inventory -> 409 -> 422 -> run -> job GET/DELETE
  const providers = storageMap.parseOffloadProviders(await repo.call('/api/v1/extensions/-/offload?machine=demo-mac'));
  assert.equal(providers.length, 1);
  const inv = storageMap.parseOffloadInventory(await repo.call('/api/v1/extensions/cloud-archive/-/offload/archive/inventory?machine=demo-mac'));
  assert.equal(inv.items.length, 1);

  await assert.rejects(
    () => repo.call('/api/v1/extensions/cloud-archive/-/offload/archive/run', 'POST', { machine: 'demo-mac', action: 'offload', paths: ['/demo/home/.ssh'], confirm: true }),
    (e) => e.status === 422 && e.code === 'offload_refused'
  );
  await assert.rejects(
    () => repo.call('/api/v1/extensions/cloud-archive/-/offload/archive/run', 'POST', { machine: 'demo-mac', action: 'offload', paths: ['/demo/home/needs-tool.bin'], confirm: true }),
    (e) => e.status === 409 && e.code === 'tool_install_required'
  );
  const started = storageMap.parseOffloadRunResult(
    await repo.call('/api/v1/extensions/cloud-archive/-/offload/archive/run', 'POST', { machine: 'demo-mac', action: 'offload', paths: ['/demo/home/Projects/releasedesk'], confirm: true })
  );
  assert.ok(started.job);
  const job = storageMap.parseOffloadJob(await repo.call(`/api/v1/extensions/cloud-archive/-/offload/archive/jobs/${started.job}?machine=demo-mac`));
  assert.equal(job.state, 'done');
  const canceled = await repo.call(`/api/v1/extensions/cloud-archive/-/offload/archive/jobs/${started.job}?machine=demo-mac`, 'DELETE', {});
  assert.equal(canceled.canceled, true);
});

// =========================================================================
// 7. Localization Completeness & ArkUI Guardrails
// =========================================================================

test('desktop_vnc_storage.json exists across all 4 locales with identical keys and zero collisions', () => {
  const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = [];
  for (const locale of locales) {
    const dir = new URL(`${locale}/element/`, resRoot);
    const own = JSON.parse(readFileSync(new URL('desktop_vnc_storage.json', dir), 'utf8'));
    assert.ok(Array.isArray(own.string) && own.string.length > 100, `${locale} desktop_vnc_storage.json populated`);
    const ownKeys = new Set();
    for (const entry of own.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${locale} empty value for ${entry.name}`);
      assert.equal(ownKeys.has(entry.name), false, `${locale} duplicate key ${entry.name}`);
      ownKeys.add(entry.name);
    }
    for (const file of readdirSync(dir)) {
      if (!file.endsWith('.json') || file === 'desktop_vnc_storage.json') continue;
      const other = JSON.parse(readFileSync(new URL(file, dir), 'utf8'));
      for (const entry of (other.string || [])) {
        assert.equal(ownKeys.has(entry.name), false, `${locale} collision with ${file}: ${entry.name}`);
      }
    }
    keySets.push([...ownKeys].sort());
  }
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual(keySets[i], keySets[0], `${locales[i]} keys must match base`);
  }
});

test('Wave 28A ArkUI files follow guardrails: zero hex literals, no chained bindSheet, real routes only', () => {
  const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
  const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');
  const guarded = [
    'components/ComputerScreenPage.ets',
    'components/ComputerScreenPipOverlay.ets',
    'components/MachineOpsSections.ets',
    'components/StorageUsageSheet.ets',
    'components/PhoneSettingsDevicePages.ets',
    'platform/ScreenBiometricAuth.ets',
    'platform/LocalStorageScanner.ets'
  ];
  for (const file of guarded) {
    const src = readEts(file);
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${file} must not contain hardcoded hex literals`);
    assert.equal(/\.bindSheet\([\s\S]{0,600}\)\.bindSheet\(/.test(src), false, `${file} must not chain bindSheet`);
    assert.equal(/\/usage\/(?:clean|trash|offload)\b/.test(src), false, `${file} must not reference non-existent /usage/{clean,trash,offload} routes`);
  }
  // StorageView in PhoneSettingsDevicePages is strictly local (no /api/v1/ calls)
  const devPages = readEts('components/PhoneSettingsDevicePages.ets');
  assert.equal(/\/api\/v1\//.test(devPages), false, 'PhoneSettingsDevicePages storage page must be purely local');
  // UserAuthenticationKit guarded by canIUse and try/catch
  const bioSrc = readEts('platform/ScreenBiometricAuth.ets');
  assert.match(bioSrc, /canIUse\(/);
  assert.match(bioSrc, /try\s*\{/);

  // Review regression guards (#2-#6):
  // #2: Handback resolves session owner and dispatches directly to session
  const indexSrc = readEts('models/ShellRoutes.ets');
  assert.match(indexSrc, /handBackComputerSession\(session:\s*ResourceRow\)[\s\S]{0,600}repo\.send\(session,/);
  assert.match(indexSrc, /handBackComputerSession\(session:\s*ResourceRow\)[\s\S]{0,600}repo\.sendLocal\(session,/);

  // #3: StorageUsageSheet validates dry_run ok, tracks offloadJobProvider, and checks canceled === true
  const storageSrc = readEts('components/StorageUsageSheet.ets');
  assert.match(storageSrc, /preview\.items\.find\(\(item\)\s*=>\s*!item\.ok\)/);
  assert.match(storageSrc, /offloadJobProvider/);
  assert.match(storageSrc, /Wire\.bool\(res,\s*'canceled',\s*false\)/);

  // #4: PiP Overlay gates startup timer on pip.active and validates owner; ComputerScreenPage releases presenter
  const pipOverlaySrc = readEts('components/ComputerScreenPipOverlay.ets');
  assert.match(pipOverlaySrc, /aboutToAppear\(\):\s*void\s*\{\s*if\s*\(this\.pip\.active\)/);
  assert.match(pipOverlaySrc, /screen\.validateOwner\(\)/);
  const screenPageSrc = readEts('components/ComputerScreenPage.ets');
  assert.match(screenPageSrc, /minimizeToPip\(\)[\s\S]{0,400}this\.clearFrame\(\)/);
  assert.match(screenPageSrc, /aboutToDisappear\(\)[\s\S]{0,300}this\.clearFrame\(\)/);

  // #5: MachineOpsSections resets Toggle state via toggleRevision on cancel/error
  const opsSrc = readEts('components/MachineOpsSections.ets');
  assert.ok((opsSrc.match(/ForEach\(\[this\.toggleRevision\]/g) || []).length === 5, 'all 5 Toggles keyed by toggleRevision');
  assert.match(opsSrc, /cancel:\s*\(\):\s*void\s*=>\s*\{\s*this\.toggleRevision\+\+;/);
});

test('Trackpad two-finger scroll resets multiTouch on lift and never emits a spurious right-click', () => {
  const screenPageSrc = readFileSync(new URL('../entry/src/main/ets/components/ComputerScreenPage.ets', import.meta.url), 'utf8');
  const start = screenPageSrc.indexOf('private touchFrame(event: TouchEvent): void {');
  const end = screenPageSrc.indexOf('  @Builder machineHeading', start);
  const classSrc = stripTypeScriptTypes(`class Subject { ${screenPageSrc.slice(start, end)} }`);
  const TouchType = { Down: 0, Up: 1, Move: 2, Cancel: 3 };
  class ScreenPoint { constructor(x, y) { this.x = x; this.y = y; } }
  const Subject = eval(`(function(TouchType, ScreenPoint) { ${classSrc}; return Subject; })`)(TouchType, ScreenPoint);

  const pointers = [];
  const subject = new Subject();
  subject.inputMode = 'trackpad';
  subject.framePixels = {};
  subject.frameAreaWidth = 300;
  subject.frameAreaHeight = 600;
  subject.trackpad = new trackpadMod.ScreenTrackpad();
  subject.multiTouch = false;
  subject.scrolling = false;
  subject.pointerDown = false;
  subject.viewport = { cancel() {}, touch() {}, publish() {}, movingPicture() { return false; } };
  subject.setViewingGesture = () => {};
  subject.stopWheel = () => { subject.multiTouch = false; subject.scrolling = false; };
  subject.screen = {
    hasFrame: true,
    controlAllowed: () => true,
    pointerAt: (x, y, buttons) => { pointers.push({ x, y, buttons }); return true; },
    releasePointer: () => {}
  };
  let scrollCalls = 0;
  subject.scrollWithTwoFingers = (kind, fingers) => {
    scrollCalls++;
    if (fingers.length < 2) {
      if (subject.multiTouch) {
        subject.multiTouch = false;
        subject.scrolling = false;
      }
      return false;
    }
    if (!subject.multiTouch) {
      subject.multiTouch = true;
      return false;
    }
    if (kind === 'move') {
      subject.scrolling = true;
      return true;
    }
    return false;
  };

  // Case A: 2-finger down -> 2-finger scroll move -> lift 1st finger -> lift 2nd finger
  subject.touchFrame({
    type: TouchType.Down,
    changedTouches: [{ id: 2, x: 140, y: 200 }],
    touches: [{ id: 1, x: 100, y: 200, type: TouchType.Down }, { id: 2, x: 140, y: 200, type: TouchType.Down }]
  });
  assert.equal(subject.multiTouch, true);

  subject.touchFrame({
    type: TouchType.Move,
    changedTouches: [{ id: 2, x: 140, y: 260 }],
    touches: [{ id: 1, x: 100, y: 260, type: TouchType.Move }, { id: 2, x: 140, y: 260, type: TouchType.Move }]
  });
  assert.equal(subject.scrolling, true);

  // Lift first finger: multiTouch MUST be cleared AND no right-click emitted
  subject.touchFrame({
    type: TouchType.Up,
    changedTouches: [{ id: 2, x: 140, y: 260 }],
    touches: [{ id: 1, x: 100, y: 260, type: TouchType.Move }, { id: 2, x: 140, y: 260, type: TouchType.Up }]
  });
  assert.equal(subject.multiTouch, false, 'multiTouch must reset when fingers drop below 2');
  assert.equal(subject.scrolling, false);
  assert.equal(pointers.some((p) => p.buttons === 4), false, 'two-finger scroll lift must never emit spurious right-click');

  // Case B: Quick 2-finger tap (no scroll) MUST still emit right-click (buttons 4 -> 0) and reset multiTouch
  pointers.length = 0;
  subject.touchFrame({
    type: TouchType.Down,
    changedTouches: [{ id: 4, x: 140, y: 200 }],
    touches: [{ id: 3, x: 100, y: 200, type: TouchType.Down }, { id: 4, x: 140, y: 200, type: TouchType.Down }]
  });
  subject.touchFrame({
    type: TouchType.Up,
    changedTouches: [{ id: 3, x: 100, y: 200 }, { id: 4, x: 140, y: 200 }],
    touches: [{ id: 3, x: 100, y: 200, type: TouchType.Up }, { id: 4, x: 140, y: 200, type: TouchType.Up }]
  });
  assert.equal(subject.multiTouch, false);
  assert.deepEqual(pointers.map((p) => p.buttons), [4, 0], 'quick two-finger tap emits right-click');
  assert.ok(scrollCalls >= 5);
});
