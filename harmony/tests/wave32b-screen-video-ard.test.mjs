import test from 'node:test';
import assert from 'node:assert/strict';
import { createCipheriv, createDecipheriv, createHash, randomBytes } from 'node:crypto';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

function bigIntFromBytes(bytes) {
  return BigInt('0x' + Buffer.from(bytes).toString('hex'));
}

function bytesFromBigInt(value, width) {
  const hex = value.toString(16).padStart(width * 2, '0');
  return Uint8Array.from(Buffer.from(hex, 'hex'));
}

function modPow(base, exp, mod) {
  let result = 1n;
  let b = base % mod;
  let e = exp;
  while (e > 0n) {
    if ((e & 1n) === 1n) result = (result * b) % mod;
    e >>= 1n;
    if (e > 0n) b = (b * b) % mod;
  }
  return result;
}

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_screen_video.so') return { url: 'w32b:native_video', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w32b:arkts', shortCircuit: true };
    if (specifier === '@kit.CryptoArchitectureKit') return { url: 'w32b:crypto', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w32b:basic', shortCircuit: true };
    if (specifier === '@kit.AssetStoreKit') return { url: 'w32b:asset', shortCircuit: true };
    if (specifier === '@kit.ImageKit') return { url: 'w32b:image', shortCircuit: true };
    if (specifier === '@kit.UserAuthenticationKit') return { url: 'w32b:userauth', shortCircuit: true };
    if (specifier === '@kit.CoreFileKit') return { url: 'w32b:filekit', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w32b:ability', shortCircuit: true };
    if (context.parentURL?.endsWith('/ComputerScreen.ets')) {
      if (specifier === './ClientModel') return { url: 'w32b:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'w32b:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'w32b:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets')) {
      if (specifier === '../platform/HubTransport') return { url: 'w32b:transport', shortCircuit: true };
      if (specifier === '../platform/LocalStore') return { url: 'w32b:localstore', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'w32b:repository', shortCircuit: true };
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
    if (url === 'w32b:native_video') {
      return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    }
    if (url === 'w32b:arkts') {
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
    if (url === 'w32b:crypto') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          import { createCipheriv, createHash, randomBytes } from 'node:crypto';
          function modPowBig(base, exp, mod) {
            let result = 1n, b = base % mod, e = exp;
            while (e > 0n) {
              if ((e & 1n) === 1n) result = (result * b) % mod;
              e >>= 1n;
              if (e > 0n) b = (b * b) % mod;
            }
            return result;
          }
          function randBig(bytes) {
            return BigInt('0x' + Buffer.from(randomBytes(bytes)).toString('hex'));
          }
          export const cryptoFramework = {
            AsyKeySpecType: { COMMON_PARAMS_SPEC: 1, PUBLIC_KEY_SPEC: 2, KEY_PAIR_SPEC: 3 },
            AsyKeySpecItem: { DH_PK_BN: 101 },
            CryptoMode: { ENCRYPT_MODE: 0, DECRYPT_MODE: 1 },
            createMd(alg) {
              const name = alg.toLowerCase() === 'md5' ? 'md5' : 'sha256';
              const h = createHash(name);
              return {
                async update({ data }) { h.update(data); },
                async digest() { return { data: new Uint8Array(h.digest()) }; },
                updateSync({ data }) { h.update(data); },
                digestSync() { return { data: new Uint8Array(h.digest()) }; }
              };
            },
            createRandom() {
              return {
                async generateRandom(len) { return { data: new Uint8Array(randomBytes(len)) }; },
                generateRandomSync(len) { return { data: new Uint8Array(randomBytes(len)) }; }
              };
            },
            createAsyKeyGeneratorBySpec(spec) {
              return {
                async generatePubKey() {
                  return { params: spec.params, pk: spec.pk, getAsyKeySpec() { return spec.pk; } };
                },
                async generateKeyPair() {
                  const cfg = spec.params || spec;
                  const p = cfg.p;
                  const g = cfg.g;
                  const sk = spec.sk !== undefined ? spec.sk : randBig(32);
                  const pk = spec.pk !== undefined ? spec.pk : modPowBig(g, sk, p);
                  return {
                    priKey: { sk, params: cfg, clearMem() { this.sk = 0n; } },
                    pubKey: { pk, params: cfg, getAsyKeySpec() { return pk; } }
                  };
                }
              };
            },
            createKeyAgreement() {
              return {
                async generateSecret(priKey, peerPub) {
                  const p = priKey.params.p;
                  const s = modPowBig(peerPub.pk, priKey.sk, p);
                  const width = Math.ceil(p.toString(16).length / 2);
                  const hex = s.toString(16).padStart(width * 2, '0');
                  return { data: Uint8Array.from(Buffer.from(hex, 'hex')) };
                }
              };
            },
            createSymKeyGenerator() {
              return {
                async convertKey({ data }) {
                  const raw = new Uint8Array(data);
                  return { raw, clearMem() { raw.fill(0); } };
                }
              };
            },
            createCipher() {
              let key = null;
              return {
                async init(_mode, symKey) { key = symKey.raw; },
                async doFinal({ data }) {
                  const cipher = createCipheriv('aes-128-ecb', key, null);
                  cipher.setAutoPadding(false);
                  return { data: new Uint8Array(Buffer.concat([cipher.update(data), cipher.final()])) };
                }
              };
            }
          };
        `
      };
    }
    if (url === 'w32b:basic') {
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
    if (url === 'w32b:asset') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const asset = {
            Tag: { ALIAS: 1, SECRET: 2, DATA_LABEL_CRITICAL_1: 3, DATA_LABEL_NORMAL_1: 4, RETURN_TYPE: 5, ACCESSIBILITY: 6, SYNC_TYPE: 7, CONFLICT_RESOLUTION: 8, RETURN_LIMIT: 9 },
            ReturnType: { ALL: 10, ATTRIBUTES: 11 }, Accessibility: { DEVICE_UNLOCKED: 12 }, SyncType: { NEVER: 13 }, ConflictResolution: { OVERWRITE: 14 },
            query: async () => [], add: async () => {}, remove: async () => {}
          };
        `
      };
    }
    if (url === 'w32b:image') return { format: 'module', shortCircuit: true, source: 'export const image = {};' };
    if (url === 'w32b:userauth') return { format: 'module', shortCircuit: true, source: 'export const userAuth = {};' };
    if (url === 'w32b:filekit') return { format: 'module', shortCircuit: true, source: 'export const fileIo = {}; export const storageStatistics = {};' };
    if (url === 'w32b:ability') return { format: 'module', shortCircuit: true, source: 'export const common = {};' };
    if (url === 'w32b:client') return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    if (url === 'w32b:localstore') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'w32b:repository') {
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
    if (url === 'w32b:transport') {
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

const proto = await import('../entry/src/main/ets/core/ScreenVideoProtocol.ts');
const desktop = await import('../entry/src/main/ets/core/MachineDesktop.ts');
const machineOps = await import('../entry/src/main/ets/core/MachineOps.ts');
const { RFBAuth } = await import('../entry/src/main/ets/core/RFBAuth.ts');
const { RFBClient } = await import('../entry/src/main/ets/core/RFBClient.ts');
const { ScreenVideoLink } = await import('../entry/src/main/ets/models/ScreenVideoLink.ets');
const { ComputerScreen } = await import('../entry/src/main/ets/models/ComputerScreen.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { setNativeScreenVideoBackendForTest } = await import('../entry/src/main/ets/platform/NativeScreenVideo.ets');
const { NativeScreenVideoSurfaceDecoder, registerNativeScreenVideoDecoder } = await import('../entry/src/main/ets/platform/NativeScreenVideoAdapter.ets');
const nativeContract = await import('../entry/src/main/ets/core/ScreenVideoNativeContract.ts');

const unhex = (s) => Uint8Array.from(Buffer.from(s, 'hex'));
const hex = (bytes) => Buffer.from(bytes).toString('hex');
const be32 = (v) => [(v >>> 24) & 255, (v >>> 16) & 255, (v >>> 8) & 255, v & 255];

async function waitFor(predicate, timeoutMs = 2000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (predicate()) return;
    await new Promise((r) => setTimeout(r, 2));
  }
  assert.fail('timed out waiting for async condition');
}

// =========================================================================
// 1. Binary ScreenVideo Wire Protocol Codec & Annex-B & Close Codes
// =========================================================================

test('ScreenVideoProtocol binary framing, round-trips, chunking, unknown skip, and Annex-B conversion', () => {
  const parser = new proto.ScreenVideoParser();

  const startWire = proto.encodeStartMessage({
    display: 1,
    max_size: 2560,
    fps: 60,
    max_kbps: 12000,
    codecs: ['hevc', 'h264'],
    scale: 2,
    min_kbps: 1000,
    target_kbps: 4000,
    path: { kind: 'lan', via: 'wifi', min_rtt_ms: 4.5 }
  });
  const updateWire = proto.encodeUpdateMessage({
    fps: 30,
    max_size: 1920,
    kbps: 3000,
    path: { kind: 'relay', via: 'cellular', min_rtt_ms: 42 }
  });
  const reportWire = proto.encodeReceiverReport({
    lastFrame: 42,
    captureMicros: 1_700_000_123_456,
    arrivalMicros: 1_700_000_140_000,
    bytesSinceLast: 18432,
    flags: proto.SCREEN_VIDEO_REPORT_FLAG_DECODING_ERROR
  });
  const keyframeWire = proto.encodeKeyframeMessage();
  const helloWire = proto.encodeHelloMessage({
    version: 1,
    codec: 'hevc',
    display: 1,
    width: 1920,
    height: 1200,
    rect: [0, 0, 3024, 1964],
    features: ['tiers'],
    points: [1512, 982],
    pixels: [3024, 1964],
    encoder: 'hardware'
  });
  const vps = unhex('40010c01ffff');
  const sps = unhex('420101016000');
  const pps = unhex('4401c0f2');
  const formatWire = proto.encodeFormatMessage({ parameterSets: [vps, sps, pps] });
  const avccSample = Uint8Array.from([0, 0, 0, 4, 0x26, 0x01, 0xaf, 0x08]);
  const frameWire = proto.encodeFrameMessage({
    number: 7,
    captureMicros: 9_000_000_001,
    flags: proto.SCREEN_VIDEO_FRAME_FLAG_KEYFRAME | proto.SCREEN_VIDEO_FRAME_FLAG_REFINEMENT,
    sample: avccSample
  });
  const heartbeatWire = proto.encodeHeartbeatMessage({ last: 7 });
  const pausedWire = proto.encodePausedMessage({ reason: 'locked' });
  const resumedWire = proto.encodeResumedMessage();
  const timingWire = proto.encodeTimingMessage({
    capture_ms: 0.5,
    encode_ms: 7.2,
    network_ms: 9.1,
    kbps: 850,
    fps: 60,
    target_kbps: 2400,
    skipped: 0
  });
  const encodingWire = proto.encodeEncodingMessage({
    width: 1920,
    height: 1200,
    fps: 60,
    scale: 1.5,
    min_kbps: 1000,
    max_kbps: 8000
  });
  const unknownWire = proto.frameScreenVideoMessage(99, new Uint8Array([1, 2, 3, 4]));

  const stream = Buffer.concat([
    startWire, updateWire, reportWire, keyframeWire,
    helloWire, formatWire, frameWire, heartbeatWire,
    pausedWire, resumedWire, timingWire, encodingWire, unknownWire
  ]);

  // Feed in split chunks to test partial buffering
  const mid = Math.floor(stream.length / 2);
  const part1 = parser.push(new Uint8Array(stream.subarray(0, mid)));
  assert.ok(parser.pendingBytes >= 0);
  const part2 = parser.push(new Uint8Array(stream.subarray(mid)));
  assert.equal(parser.pendingBytes, 0);

  const all = [...part1, ...part2].map((r) => proto.decodeScreenVideoMessage(r.type, r.body));
  assert.equal(all.length, 13);
  assert.equal(all[0].kind, 'start');
  assert.equal(all[0].start.max_size, 2560);
  assert.equal(all[0].start.path?.kind, 'lan');
  assert.equal(all[1].kind, 'update');
  assert.equal(all[1].update.max_kbps, 3000);
  assert.equal(all[1].update.path?.via, 'cellular');
  assert.equal(all[2].kind, 'report');
  assert.equal(all[2].report.lastFrame, 42);
  assert.equal(all[2].report.captureMicros, 1_700_000_123_456);
  assert.equal(all[2].report.arrivalMicros, 1_700_000_140_000);
  assert.equal(all[2].report.bytesSinceLast, 18432);
  assert.equal(all[2].report.flags, 1);
  assert.equal(all[3].kind, 'keyframe');
  assert.equal(all[4].kind, 'hello');
  assert.equal(all[4].hello.codec, 'hevc');
  assert.deepEqual(all[4].hello.features, ['tiers']);
  assert.equal(all[5].kind, 'format');
  assert.equal(all[5].format.parameterSets.length, 3);
  assert.equal(hex(all[5].format.parameterSets[0]), hex(vps));
  assert.equal(all[6].kind, 'frame');
  assert.equal(all[6].frame.number, 7);
  assert.equal(all[6].frame.captureMicros, 9_000_000_001);
  assert.equal(all[6].frame.flags, 3); // keyframe (1) + idle refinement (2)
  assert.equal(all[7].kind, 'heartbeat');
  assert.equal(all[7].heartbeat.last, 7);
  assert.equal(all[8].kind, 'paused');
  assert.equal(all[8].paused.reason, 'locked');
  assert.equal(all[9].kind, 'resumed');
  assert.equal(all[10].kind, 'timing');
  assert.equal(all[10].timing.target_kbps, 2400);
  assert.equal(all[11].kind, 'encoding');
  assert.equal(all[11].encoding.scale, 1.5);
  assert.equal(all[12].kind, 'unknown');
  assert.equal(all[12].type, 99);
  assert.deepEqual([...all[12].body], [1, 2, 3, 4]);

  // Annex-B conversion (parameter sets + AVCC frame sample)
  const annexB = proto.combineFormatAndSampleToAnnexB([vps, sps, pps], avccSample);
  assert.equal(
    hex(annexB),
    '0000000140010c01ffff00000001420101016000000000014401c0f2000000012601af08'
  );

  // Oversized message length rejected
  const badLen = new Uint8Array([0x01, 0x00, 0x00, 0x00, 0x01]);
  assert.throws(() => new proto.ScreenVideoParser().push(badLen), /message_too_long/);
});

test('ScreenVideoProtocol close codes 4403/4410/4429/4503 and quality tier ladder', () => {
  assert.deepEqual(proto.mapScreenVideoCloseCode(4403, 'not_signed_in'), {
    code: 4403, httpStatus: 403, reasonCode: 'not_signed_in', fallback: 'lost', retryable: true
  });
  assert.deepEqual(proto.mapScreenVideoCloseCode(4410, 'session_gone'), {
    code: 4410, httpStatus: 410, reasonCode: 'session_gone', fallback: 'lost', retryable: false
  });
  assert.deepEqual(proto.mapScreenVideoCloseCode(4429, 'busy'), {
    code: 4429, httpStatus: 429, reasonCode: 'busy', fallback: 'busy', retryable: true
  });
  assert.deepEqual(proto.mapScreenVideoCloseCode(4503, 'video_unavailable'), {
    code: 4503, httpStatus: 503, reasonCode: 'video_unavailable', fallback: 'unavailable', retryable: false
  });

  // Budgets (Wi-Fi vs cellular vs low_data vs thermal/lowPower)
  assert.deepEqual(proto.computeScreenVideoBudget('wifi', false, false), {
    maxKbps: 12000, fps: 60, maxScale: undefined, idleRefinement: true
  });
  assert.deepEqual(proto.computeScreenVideoBudget('cellular', false, false, false), {
    maxKbps: 4000, fps: 60, maxScale: undefined, idleRefinement: true
  });
  assert.deepEqual(proto.computeScreenVideoBudget('cellular', true, false, true), {
    maxKbps: 1500, fps: 15, maxScale: 1, idleRefinement: true
  });
  assert.deepEqual(proto.computeScreenVideoBudget('low_data', false, true), {
    maxKbps: 1500, fps: 15, maxScale: 1, idleRefinement: true
  });

  // Tier ladder
  const autoTiers = proto.buildScreenVideoTierLadder(1512, 982, 3024, 1964, 2560, 'auto', 12000, 60);
  assert.ok(autoTiers.length >= 3);
  assert.equal(autoTiers[0].fps, 60);
  assert.ok(autoTiers[0].width <= 2560);
  assert.ok(autoTiers[0].maxKbps <= 12000);
});

test('ScreenVideoProtocol rejects invalid UTF-8, enforces format encoding bounds, resets poisoned parser, and handles 1-byte AVCC / non-finite ladder params', () => {
  const wrapPausedJson = (innerBytes) => {
    const prefix = Buffer.from('{"reason":"', 'ascii');
    const suffix = Buffer.from('"}', 'ascii');
    return Uint8Array.from([...prefix, ...innerBytes, ...suffix]);
  };

  // 1. Invalid UTF-8 sequences must throw ScreenVideoWireError('bad_json') instead of corrupting strings.
  const badUtf8Payloads = [
    [0xc3, 0x28],             // invalid continuation byte
    [0xc0, 0xaf],             // overlong 2-byte '/'
    [0xe0, 0x80, 0xaf],       // overlong 3-byte
    [0xed, 0xa0, 0x80],       // UTF-16 surrogate U+D800
    [0xf0, 0x80, 0x80, 0x80], // overlong 4-byte (negative adj)
    [0xf4, 0x90, 0x80, 0x80]  // > U+10FFFF
  ];
  for (const seq of badUtf8Payloads) {
    assert.throws(
      () => proto.decodeScreenVideoMessage(proto.SCREEN_VIDEO_MSG_PAUSED, wrapPausedJson(seq)),
      /bad_json/
    );
  }
  const validEmoji = proto.decodeScreenVideoMessage(
    proto.SCREEN_VIDEO_MSG_PAUSED,
    new Uint8Array(Buffer.from('{"reason":"🔒"}', 'utf8'))
  );
  assert.equal(validEmoji.kind, 'paused');
  assert.equal(validEmoji.paused.reason, '🔒');

  // 2. encodeFormatMessage must reject >255 parameter sets or >65535-byte sets instead of truncating headers.
  const tooManySets = Array.from({ length: 256 }, () => new Uint8Array([1]));
  assert.throws(() => proto.encodeFormatMessage({ parameterSets: tooManySets }), /message_too_long/);
  assert.throws(() => proto.encodeFormatMessage({ parameterSets: [new Uint8Array(65536)] }), /message_too_long/);

  // 3. ScreenVideoParser.push must clear its buffer on message_too_long so subsequent valid frames are not poisoned.
  const parser = new proto.ScreenVideoParser();
  assert.throws(() => parser.push(new Uint8Array([0x01, 0x00, 0x00, 0x00, 0x01])), /message_too_long/);
  assert.equal(parser.pendingBytes, 0);
  const okAfter = parser.push(proto.encodeKeyframeMessage());
  assert.equal(okAfter.length, 1);
  assert.equal(okAfter[0].type, proto.SCREEN_VIDEO_MSG_KEYFRAME);

  // 4. 1-byte AVCC NAL length, non-finite tier ladder caps/fps, and fractional/NaN loading dots.
  const avcc1 = proto.avccSampleToAnnexB(Uint8Array.from([3, 0x65, 0x88, 0x84]), 1, true);
  assert.equal(hex(avcc1), '00000001658884');

  const nanTiers = proto.buildScreenVideoTierLadder(1512, 982, 3024, 1964, 2560, 'auto', Number.NaN, Number.NaN);
  assert.ok(nanTiers.length >= 1);
  assert.ok(nanTiers.every((t) => Number.isFinite(t.fps) && Number.isFinite(t.minKbps) && Number.isFinite(t.maxKbps)));

  assert.deepEqual(proto.loadingDotOpacities(false, 1.5), [0.3, 0.9, 0.3]);
  assert.deepEqual(proto.loadingDotOpacities(false, Number.NaN), [0.9, 0.3, 0.3]);
});

// =========================================================================
// 2. Machine.computer.screen_video Decoding & DemoRepository
// =========================================================================

test('Machine.computer.screen_video decodes cleanly in Wire, MachineOps, and DemoRepository', async () => {
  const row = ResourceRow.from({
    id: 'mac-1',
    os: 'mac',
    online: true,
    computer: {
      screen_video: { version: 1, codecs: ['hevc', 'h264'], permission: 'granted', asked: true, x264: 'ffmpeg 7.1' }
    }
  }, 'machine');
  const info = row.screenVideoInfo();
  assert.equal(info.version, 1);
  assert.deepEqual(info.codecs, ['hevc', 'h264']);
  assert.equal(info.permission, 'granted');
  assert.equal(info.asked, true);
  assert.equal(proto.isScreenVideoReady(info), true);

  const comp = machineOps.parseMachineComputer({
    enabled: true,
    screen_sharing: true,
    screen_video: { version: 1, codecs: ['H264'], permission: 'missing', asked: false }
  });
  assert.equal(comp.screen_video.version, 1);
  assert.deepEqual(comp.screen_video.codecs, ['h264']);
  assert.equal(comp.screen_video.permission, 'missing');
  assert.equal(comp.screen_video.asked, false);
  assert.equal(proto.isScreenVideoReady(comp.screen_video), false);

  const demo = new DemoRepository();
  const demoComp = await demo.call('/api/v1/machines/demo-mac/computer');
  const demoParsed = machineOps.parseMachineComputer(demoComp);
  assert.equal(demoParsed.screen_video.version, 1);
  assert.deepEqual(demoParsed.screen_video.codecs, ['hevc', 'h264']);
  assert.equal(demoParsed.screen_video.permission, 'granted');
  assert.equal(demoParsed.screen_video.asked, true);
});

// =========================================================================
// 3. Hardware Video Client, RFB Update Hold, Fallback, & Per-Computer Pref
// =========================================================================

class MockTransport {
  sent = [];
  closed = false;
  closeCode = 0;
  closeReason = '';
  onMessage;
  onState;
  onBinary;
  async connect(onMessage, onState, onBinary) {
    this.onMessage = onMessage;
    this.onState = onState;
    this.onBinary = onBinary;
  }
  sendBinary(buf) {
    if (this.closed) return false;
    this.sent.push(new Uint8Array(buf));
    return true;
  }
  receive(bytes) {
    const copy = new Uint8Array(bytes);
    this.onBinary?.(copy.buffer);
  }
  closeWithCode(code, reason) {
    this.closeCode = code;
    this.closeReason = reason;
    this.closed = true;
    this.onState?.('closed', new Error('server_closed'));
  }
  close() {
    this.closed = true;
  }
  getCloseCode() { return this.closeCode; }
  getCloseReason() { return this.closeReason; }
}

function serverRfbHandshake(width = 1600, height = 1000) {
  const name = [...new TextEncoder().encode('Mac')];
  return new Uint8Array([
    ...new TextEncoder().encode('RFB 003.008\n'),
    1, 1, 0, 0, 0, 0,
    (width >>> 8) & 255, width & 255, (height >>> 8) & 255, height & 255,
    ...new Array(16).fill(0), ...be32(name.length), ...name
  ]);
}

function rawRfbUpdate() {
  return new Uint8Array([0, 0, 0, 1, 0, 0, 0, 0, 0, 2, 0, 1, 0, 0, 0, 0, 1, 2, 3, 0, 4, 5, 6, 0]);
}

function makeFakeDecoder(opts = {}) {
  const calls = [];
  return {
    calls,
    isSupported() { return opts.supported !== false; },
    openSurface(codec, w, h, surfaceId) {
      calls.push({ op: 'openSurface', codec, w, h, surfaceId });
      return opts.openOk !== false;
    },
    feedFrame(bytes, ptsMs, flags) {
      calls.push({ op: 'feedFrame', bytes: new Uint8Array(bytes), ptsMs, flags });
      return opts.feedOk !== false;
    },
    flush() { calls.push({ op: 'flush' }); },
    close() { calls.push({ op: 'close' }); },
    stats() {
      return {
        decodedFrames: 1, droppedFrames: 0, lastDecodeMs: 1.5, avgDecodeMs: 1.5,
        codec: 'hevc', width: 1600, height: 1000, hardware: true, errorCode: ''
      };
    }
  };
}

test('ComputerScreen connects video with 16-byte hex pair, holds RFB updates while video renders, keeps input alive, and falls back cleanly', async () => {
  const streams = new Map();
  const requests = [];
  const prefStoreMap = new Map();
  const prefStore = {
    async load(key) { return prefStoreMap.get(key) || ''; },
    async save(key, val) { prefStoreMap.set(key, val); }
  };

  const machine = ResourceRow.from({
    id: 'mac-1', manager: 'work', name: 'MacBook', online: true, trust: 'confirmed', os: 'mac', machine_uid: 'uid-1',
    computer: { screen_video: { version: 1, codecs: ['hevc', 'h264'], permission: 'granted', asked: true } }
  }, 'machine');

  let statusCallCount = 0;
  const repo = {
    transport: {
      stream(path) {
        const t = new MockTransport();
        streams.set(path, t);
        requests.push(path);
        return t;
      },
      async request() { return '{}'; }
    },
    async call(path) {
      statusCallCount++;
      if (path === '/api/v1/machines/mac-1/computer') {
        return {
          screen_sharing: true,
          screen_video: { version: 1, codecs: ['hevc', 'h264'], permission: 'granted', asked: true },
          displays: [{ id: 1, x: 0, y: 0, width: 1600, height: 1000, main: true, scale: 2 }]
        };
      }
      return {};
    }
  };

  const parent = {
    demo: false, connected: true,
    profile: { id: 'hub-1', hubId: 'hub-1', manager: 'work', baseUrl: 'https://hub.example' },
    machines: [machine],
    async viewFor() { return this; },
    connectionGeneration() { return 1; },
    scope() { return 'hub:work'; },
    owns() { return true; },
    repo() { return repo; }
  };

  const decoder = makeFakeDecoder();
  const screen = new ComputerScreen();
  screen.setVideoDecoderFactory(() => decoder);
  screen.setVideoPreferenceStore(prefStore);
  screen.setVideoSurfaceId('surface-123');

  const opening = screen.open(parent, machine);
  try {
    await waitFor(() => requests.some((p) => p.includes('/ports/5900/connect')));
    const rfbPath = requests.find((p) => p.includes('/ports/5900/connect'));
    assert.match(rfbPath, /^\/api\/v1\/machines\/mac-1\/ports\/5900\/connect\?pair=[0-9a-f]{32}$/);
    const pairHex = rfbPath.split('pair=')[1];
    const rfbStream = streams.get(rfbPath);

    rfbStream.receive(serverRfbHandshake(1600, 1000));
    await waitFor(() => screen.isLive());

    // Video stream must connect with matching pair & refusals=close
    await waitFor(() => requests.some((p) => p.includes('/screen/video/connect')));
    const videoPath = requests.find((p) => p.includes('/screen/video/connect'));
    assert.equal(videoPath, `/api/v1/machines/mac-1/screen/video/connect?pair=${pairHex}&refusals=close`);
    const videoStream = streams.get(videoPath);
    await waitFor(() => videoStream.sent.length >= 1);
    const p2 = new proto.ScreenVideoParser();
    const rawStart = p2.push(videoStream.sent[0]);
    assert.equal(proto.decodeScreenVideoMessage(rawStart[0].type, rawStart[0].body).kind, 'start');

    // Feed hello + format + keyframe
    const vps = unhex('40010c01');
    const sample = Uint8Array.from([0, 0, 0, 3, 0x26, 0x01, 0xaa]);
    videoStream.receive(proto.encodeHelloMessage({ version: 1, codec: 'hevc', display: 1, width: 1600, height: 1000 }));
    videoStream.receive(proto.encodeFormatMessage({ parameterSets: [vps] }));
    videoStream.receive(proto.encodeFrameMessage({ number: 1, captureMicros: 5000, flags: 1, sample }));

    await waitFor(() => screen.videoShowing === true);
    assert.equal(decoder.calls.some((c) => c.op === 'openSurface' && c.surfaceId === 'surface-123'), true);
    const fed = decoder.calls.find((c) => c.op === 'feedFrame');
    assert.ok(fed);
    assert.equal(hex(fed.bytes), '0000000140010c01000000012601aa');

    // RFB updates must be held while video renders, while input stays alive!
    const rfbSentBefore = rfbStream.sent.length;
    const revBefore = screen.frameRevision;
    rfbStream.receive(rawRfbUpdate());
    await waitFor(() => screen.frameRevision > revBefore);
    // An incremental RFB FramebufferUpdateRequest (type 3) must NOT be sent while video is showing!
    const updateRequestsWhileVideo = rfbStream.sent.slice(rfbSentBefore).filter((b) => b[0] === 3);
    assert.equal(updateRequestsWhileVideo.length, 0);

    // Pointer / keyboard input still flows over RFB!
    assert.equal(screen.grantControl(), true);
    assert.equal(screen.pointerAt(0.25, 0.5, 1), true);
    assert.equal(screen.pointerNormX, 0.25);
    assert.equal(screen.pointerNormY, 0.5);
    assert.equal(screen.pointerActive, true);
    assert.ok(rfbStream.sent.slice(rfbSentBefore).some((b) => b[0] === 5));

    // Paused (locked) -> falls back to RFB immediately & releases held RFB update
    videoStream.receive(proto.encodePausedMessage({ reason: 'locked' }));
    await waitFor(() => screen.videoShowing === false);
    assert.equal(screen.videoFallback, 'locked');
    assert.equal(screen.videoFallbackMessageKey, 'screen_video_fallback_locked');
    const updateRequestsAfterPause = rfbStream.sent.slice(rfbSentBefore).filter((b) => b[0] === 3);
    assert.ok(updateRequestsAfterPause.length >= 1, 'RFB FramebufferUpdateRequest resumed on fallback');

    // Resumed + frame -> back to video
    videoStream.receive(proto.encodeResumedMessage());
    videoStream.receive(proto.encodeFrameMessage({ number: 2, captureMicros: 21000, flags: 1, sample }));
    await waitFor(() => screen.videoShowing === true);
    assert.equal(screen.videoFallback, 'none');

    // WS close 4429 (busy) -> falls back to RFB with busy notice
    videoStream.closeWithCode(4429, 'busy');
    await waitFor(() => screen.videoShowing === false && screen.videoFallback === 'busy');
    assert.equal(screen.videoFallbackMessageKey, 'screen_video_fallback_busy');

    // User taps Stop -> persists 'vnc' preference per computer in LocalStore & clears fallback
    screen.stopVideoMode();
    assert.equal(screen.screenVideoPreferred, false);
    assert.equal(screen.videoFallback, 'none');
    await waitFor(() => prefStoreMap.get('screen-video:uid-1') === 'vnc');

    // User taps Video -> persists 'video' preference & reconnects
    screen.startVideoMode();
    assert.equal(screen.screenVideoPreferred, true);
    await waitFor(() => prefStoreMap.get('screen-video:uid-1') === 'video');
    assert.ok(requests.filter((p) => p.includes('/screen/video/connect')).length >= 2);
  } finally {
    screen.close();
    await opening;
  }

  // Re-open with saved 'vnc' preference -> respects persisted preference and does NOT open video stream
  prefStoreMap.set('screen-video:uid-1', 'vnc');
  requests.length = 0;
  const screen2 = new ComputerScreen();
  screen2.setVideoDecoderFactory(() => makeFakeDecoder());
  screen2.setVideoPreferenceStore(prefStore);
  screen2.setVideoSurfaceId('surface-456');
  const opening2 = screen2.open(parent, machine);
  try {
    await waitFor(() => requests.some((p) => p.includes('/ports/5900/connect')));
    streams.get(requests[0]).receive(serverRfbHandshake(1600, 1000));
    await waitFor(() => screen2.isLive());
    await new Promise((r) => setTimeout(r, 20));
    assert.equal(screen2.screenVideoPreferred, false);
    assert.equal(requests.some((p) => p.includes('/screen/video/connect')), false);
  } finally {
    screen2.close();
    await opening2;
  }
});

test('ScreenVideoLink falls back cleanly on decoder error and silence timeout', async () => {
  const streams = [];
  const badDecoder = makeFakeDecoder({ feedOk: false });
  const link = new ScreenVideoLink(() => badDecoder, 500, 80, 1000, 4000, 60000);
  const heldEvents = [];
  link.onShowing = (on) => heldEvents.push(on);
  link.setSurfaceId('surf-err');
  link.rfb({
    machineId: 'mac-1',
    pairToken: '00112233445566778899aabbccddeeff',
    createTransport: () => {
      const t = new MockTransport();
      streams.push(t);
      return t;
    }
  });
  link.want({ displayId: 1, codecs: ['hevc', 'h264'] });

  await waitFor(() => streams.length === 1);
  streams[0].receive(proto.encodeHelloMessage({ version: 1, codec: 'hevc', display: 1, width: 1280, height: 720 }));
  streams[0].receive(proto.encodeFrameMessage({ number: 1, captureMicros: 1000, flags: 1, sample: new Uint8Array([0, 0, 0, 2, 1, 2]) }));

  await waitFor(() => link.fallback === 'lost');
  assert.equal(link.fallbackMessageKey, 'screen_video_fallback_decoder');
  assert.equal(link.showing, false);
  // Sent decodingError report before closing
  assert.ok(streams[0].sent.length >= 2);
  const parser = new proto.ScreenVideoParser();
  const reports = streams[0].sent.flatMap((b) => parser.push(b)).map((m) => proto.decodeScreenVideoMessage(m.type, m.body));
  assert.ok(reports.some((m) => m.kind === 'report' && (m.report.flags & proto.SCREEN_VIDEO_REPORT_FLAG_DECODING_ERROR) !== 0));
  link.close();

  // Silence timeout fallback
  const goodDecoder = makeFakeDecoder();
  const silentStreams = [];
  const silentLink = new ScreenVideoLink(() => goodDecoder, 500, 60, 1000, 4000, 60000);
  silentLink.setSurfaceId('surf-silent');
  silentLink.rfb({
    machineId: 'mac-1',
    pairToken: '00112233445566778899aabbccddeeff',
    createTransport: () => {
      const t = new MockTransport();
      silentStreams.push(t);
      return t;
    }
  });
  silentLink.want({ displayId: 1, codecs: ['hevc'] });
  await waitFor(() => silentStreams.length === 1);
  silentStreams[0].receive(proto.encodeHelloMessage({ version: 1, codec: 'hevc', display: 1, width: 1280, height: 720 }));
  await waitFor(() => silentLink.fallback === 'lost', 1500);
  assert.equal(silentLink.fallbackMessageKey, 'screen_video_fallback_silent');
  silentLink.close();
});

// =========================================================================
// 4. #14517 Viewer Polish & Computer Status Prefetch
// =========================================================================

test('#14517 viewer polish: delayed loading, Reduce Motion dots, dimmed display switch, stable inline height, and status prefetch', async () => {
  // Delayed loading (~350ms) and Reduce Motion dots
  assert.equal(proto.shouldShowLoadingOverlay(true, false, 0), false);
  assert.equal(proto.shouldShowLoadingOverlay(true, false, 349), false);
  assert.equal(proto.shouldShowLoadingOverlay(true, false, 350), true);
  assert.equal(proto.shouldShowLoadingOverlay(true, true, 500), false);
  assert.deepEqual(proto.loadingDotOpacities(true, 0), [0.5, 0.5, 0.5]);
  assert.deepEqual(proto.loadingDotOpacities(true, 1), [0.5, 0.5, 0.5]);
  assert.deepEqual(proto.loadingDotOpacities(false, 1), [0.3, 0.9, 0.3]);

  // Stable inline viewer height across display switches (zero layout jump)
  const initialH = proto.computeStableInlineHeight(0, 390, 680, 96, 16, 1.6, false);
  assert.equal(initialH, (390 - 32) / 1.6);
  // Switching to a portrait 9:16 display or different aspect keeps the exact locked height
  const duringSwitchH = proto.computeStableInlineHeight(initialH, 390, 680, 96, 16, 0.5625, true);
  const afterSwitchH = proto.computeStableInlineHeight(initialH, 390, 680, 96, 16, 0.5625, false);
  assert.equal(duringSwitchH, initialH);
  assert.equal(afterSwitchH, initialH);

  // ComputerScreen display switch retains dimmed state until next frame lands
  const stream = new MockTransport();
  const machine = ResourceRow.from({
    id: 'mac-2', manager: 'work', name: 'Studio', online: true, trust: 'confirmed', os: 'mac', machine_uid: 'uid-2'
  }, 'machine');
  let computerFetchCount = 0;
  const cachedStatus = {
    screen_sharing: true,
    displays: [
      { id: 1, x: 0, y: 0, width: 1600, height: 1000, main: true, scale: 1 },
      { id: 2, x: 1600, y: 0, width: 1000, height: 1600, main: false, scale: 1 }
    ]
  };
  const repo = {
    transport: { stream: () => stream, request: async () => '{}' },
    async call() { computerFetchCount++; return cachedStatus; }
  };
  // Simulate ClientModel prefetchComputerStatus contract
  let prefetchedPromise;
  const owner = {
    demo: false, connected: true,
    profile: { id: 'hub-1', hubId: 'hub-1', manager: 'work', baseUrl: 'https://hub.example' },
    machines: [machine],
    async viewFor() { return this; },
    connectionGeneration() { return 1; },
    scope() { return 'hub:work'; },
    owns() { return true; },
    repo() { return repo; },
    async prefetchComputerStatus(r) {
      if (!prefetchedPromise) prefetchedPromise = repo.call(`/api/v1/machines/${r.id}/computer`);
      return prefetchedPromise;
    }
  };
  // Prefetch triggered when MachineDirectory opens machine detail
  await owner.prefetchComputerStatus(machine);
  assert.equal(computerFetchCount, 1);

  const screen = new ComputerScreen();
  const opening = screen.open(owner, machine);
  try {
    await waitFor(() => stream.onBinary !== undefined);
    // Connect used prefetched status without a second network call!
    assert.equal(computerFetchCount, 1);

    stream.receive(serverRfbHandshake(2600, 1600));
    await waitFor(() => screen.isLive());
    stream.receive(rawRfbUpdate());
    await waitFor(() => screen.hasFrame);

    // Switch to display 2 -> switchingDisplay becomes true until new frame lands
    assert.equal(screen.displays.length, 2);
    screen.selectDisplay(1);
    assert.equal(screen.switchingDisplay, true);
    assert.equal(screen.selectedDisplay, '2');
  } finally {
    screen.close();
    await opening;
  }

  // Verify ArkUI ComputerScreenPage & MachineDirectory wiring for #14517 & Wave 32B
  const pageSrc = readFileSync(new URL('../entry/src/main/ets/components/ComputerScreenPage.ets', import.meta.url), 'utf8');
  assert.match(pageSrc, /XComponentType\.SURFACE/);
  assert.match(pageSrc, /screen\.video\.toggle/);
  assert.match(pageSrc, /screen\.video\.retry/);
  assert.match(pageSrc, /screen\.video\.stop/);
  assert.match(pageSrc, /screen\.loading\.dots/);
  assert.match(pageSrc, /screen\.pointer\.cursor/);
  assert.match(pageSrc, /opacity\(this\.screen\.switchingDisplay \? 0\.45 : 1\)/);
  assert.deepEqual(pageSrc.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], []);

  const dirSrc = readFileSync(new URL('../entry/src/main/ets/components/MachineDirectory.ets', import.meta.url), 'utf8');
  assert.match(dirSrc, /prefetchComputerStatus\(this\.selected\)/);
});

// =========================================================================
// 5. #7858 Async ARD 4096-bit DH Pre-Exchange (`ardWithAFourKiloBitPrime`)
// =========================================================================

// Exact 4096-bit prime, private keys, and public keys from apple/PersonaTests/RFBClientTests.swift (`ardWithAFourKiloBitPrime`)
const PRIME_4096 = 'a5ced960618438a1ae09e10c09a5c28c67cee1b50a05378902506c29358322f8cd18848b9698e428fd7369d724f44efd81885c450e0bcd476911e203adc76e480781b25f1dbdca9c53bfbd52d5e67d0de0e76110f0ea61f05029b63036e6522f2354e9df6c20335cdabc9040fa85b820563663d90a211bb3031c62cb18c1e9038bb053fcb0e51e1c39e48a34087b01c91c9684e9e0b5209bc58bf40400e6893691043e3a635ad701655380f5633c6c0b9fba540f94088eb2120de946460cf782ca4466fd0e339e475761822140ff88e4d8d06629ada65e1886488cb4543f3e598b61d745f3a696dc17703c3f82765b7ceb216ca2262819c4c9f535407b34f9a164282ab61a9951949f0336e1896a7e35a9214bc642953d6cb6de50f9b0b9e32be9e6ec55250e25bcd9c09fce0805861d4e6df10ed8e1e32ec39c7269093ea7420ce1f9603c871f7fd86c3514d76fda762fe253e357f24886aa8bee7466e18abcc13f4d5b3ff7438d879274a44745fd5dddb658883fa198faef14e2c3583d338891a76e70115b591424129d869fdce0bcb242f6436e0ac654241ef0ddd4cd22f6044742d54ef1bd5b42414c155b964b6405ad02bb585add7113738c06df82385c68017c93b2744ec65d95803a2f4cf939bd110650e6c83b26992387c18d63b48b72830e7983b938a183209a4d71d6529cfd5d21b969e401ce549d8a2b03fd3027';
const MINE_4096 = '1adcfeebe82c33cab10a72bf32152fe63f04a3ad4eefb40eaac6c20bbbfbb0987e55d6dda0e5081f90cbe8e006dbc080b7c478c3c0bf247664eb9b3c3e4e6462f3490e29be113172da4d8f2eb46f9f8a3148b2abe79e82dc67beeec6ff4a6a7a58337e2c84abb4d7237226a81375a1c7235972b04e4cc7b0fd908476608afd5b4c846a1389831ad55bcc8a4ce9b631bbd7735bb5332a3d26a04b63cbab83767a47c980693370ebeb1d42bb2ee9d3fcabacc6aeb9c7e340f55be4c877fa9137b3fad5b8a1cd2cb18646a1ed6a6e8d9fec23ad473ca0b727a9bdbe2412e99051b0ce9bb166bfb9afebfa49fc52128cf7dbd2b0e12df551c204820c4c2aefa5fea49e0c6a1ba5f470c3ef0d23cd146df51d40021878439a6851b9256951611c2c0132ec0edc363979b18a4d0582ae0dfb883b3932c06e920a778db0ae4219ef6833b74c5c27e5a44d76cc68c2ec53fd5903914e23f08a44773b2c446ba5eba7ec2ca3d0cb6181b1b5f02575055a0f36d1306c06c01a879f53600acffd875a781edfb72a13efa1650d2965a9e64760a43afeaea166ece3eef6627e66206d920f0babdc4f83ee7268ffe57679e6dc71b9ef0dde1434647fd2b26ff6bef26e87307792390d28a165a9a9c8ed85960b8e7735c1b34c38f95d9fb7c6facadb12da44cde4138f99e2b24e75140a59f5572bc9f654825be3699bc272751a45497316c68add';
const THEIRS_4096 = '2e4c808bd701af6d64cbddc8c31d2f335ccc8816a7aea4e4eb2d9b74c7bc37bcf556fa2c240fdbb70720b221e2400c3f976149ba8e059d02d71b21d4f245873365b6303b77d8ce03792637ee30bf6f46e3a5f9d93eec056d46cd043639e61147961e80dce8793bbf6e531ba4922038873b3edfa4047ae5e9c4d07593e31148d9c7c9684432d6b7fab2f6dcc1980bdbcbad05d695d1d3704d56d4a34c81ed8ce99cba9c8f4e88247bb2ab2fa8f07485628766d2d1b6a323bd6b65238985407f47d2883dc33f623717dc1ceeaa8612cf3c6414abd965e6575259a9ad34b47f56ea19ffb73ead7b66184a50933d543bb5843f05174e15ea6f352248d24d3b12a13f68ecfb88b940c142d40a362ccca3ba97f06358af3fd3be80e4ae2c3d7cc827cab24d0d7f1176c7513ba90bbc3f4acfb5acc431e42d0d49c5ac8761f1e08e6d8c821a0d0ee134b3c5445081a06d3a8b8540c0700aa60fe1a3442879a9e8df235d9d18e978ed7215559b8a1b47464270aa6b4845de8df7824607be6d4ca592dfc11b7ae60b40edb8270fc8932301121f5efc7cb88a01ba4c060cdfbbcd8ea7f324fab250806bc1c217c6dea13fe8b665a909841568e9edcb26e52dedfae0ff150b1b85698923f4fd3c1706a01c6b66459e1481c5d0c23f71906e912bbd6c7992778dc9f0721c492a2c8cefb1fab944d55a14854d6164ef0add4fc386fec7ec8123';
const MY_PUBLIC_4096 = '3db496fa0b5afba34538733a65e8f6290fddbd171d61a99d9756afac5b29a066090a10364db9ce2abc053e3fb2998609fae8dd9f5db6f6cd76cd66aa260e9ba3fee660ac985db43f6565b51a44bc728bf6d85bf7bc590f10bcaff5b414a0a7d35868d0502568b32492f292724aad3de8bfa327146c6579e0ea850a1e63eed6efc82ca32f5b6d0f2b8b5a2fc5e3f7d600370c00d2242009d89d62d55dc18b5c7a103f2cdf082536742d2fc4efd84ab6df4c9a36856dee72dda3a24c9c95bd88fc9affddf2a725754381085fa08ff96dc8c0a4bd266ca72402a558d65f46468952450a9c4b138f272e749a15017efc896135d93b97552824d8e42e245ff7c8a9143fe1fe14f45feafaa4c3e5714c19ca2947e28aae97681ab7af24ea7cb675973e3d1b5fe03af915f3a451f5e6605269c0d381cd3283a49b3b6dd4e4e9d73205a3cfceab82680ac410d90569c28160f4a266ae715cc79c7ef987ae9859f431fbf0c08032b9402719ac707b3b46f045cbcbc9ab408ff60725204c7fd7b0532ca877a841ee9bbb4b05ee7aba142cbe1a88537f7aeb9f81bf0d36e53094ce251cdbc7a5c9b74d637f57cbe060c9f28fa5706babde0e2eaef52f5dbcf6074d032d62aa5ff9ac209f63bf4795166412969890407c474c46459f66695b7b27a0b36d6f0d8b22616b0c018ed9565d137b76cd9b6f5f788bcec5021f7dcedc3fa9102bc827';
const THEIR_PUBLIC_4096 = '483cc0303a2b4441f4ebb08dafbdd621f2fe56941a2684fc724716c4511c56ee8ee662f59086c546dd3c9786585a4df8754e112a6e2f421c05cce996183cfc2eb531e6c9072937984a3de5059c4f1aa9a83cccb45d641285451c4f8054c419f1a353a66525491811e0273956862e9a1f0c54b222f7d0aef8205496034e9cf28f8fdf12d801aede36b47f03b470b395882e9a75ce914bcf4f333ff2c47a866994b925c8a41d51c1ec2ea3f93aa627127d391c5ba81d59da7db0c70d46e45253d47c20f586785357be762904aa872316961f36a98ef971ed6c387217d0822aa7dfb473fe890b45e7530f4079e1317acd247824a4f3eab8d8fffbb16550f1f87246742e2f15130c2230ea2ddc898954e80159db27598cecd315e1c9610616059248cadf2e74d7238fcbfd24f0ddfb8fe1bf4ec26480f19bd2727dbc511f4f2cee1f8154d3d80aeccc817f51f46cba828ed34782ac6a0aeb28b8186242945db46a4b0162b42376b0bea3325bc82e949bf39899fa7b881251ccb3bf4500519d567486a537e6c9ffae07019dee9981091746b4c45a7ddb4481f3a2e11c59baf7caa40aca4b233db0e12079d7282e600aca9ad735fff9ce5a73b0e49779db8ba114cc51a5c6e3517cd1ddb950ba2e85ed30c43a797274ccd61a19abf9d2226193107d27885ee21a8b77e32e1af0bb06a2338696646864414c06006fc8ced76e3e9b21ac';

test('RFBAuth 4096-bit ARD DH pre-exchange matches Apple ardWithAFourKiloBitPrime vector and seals in sub-ms', async () => {
  const prime = unhex(PRIME_4096);
  const five = unhex('0005');
  const mine = await RFBAuth.beginARDExchange(five, prime, unhex(THEIR_PUBLIC_4096), unhex(MINE_4096));
  assert.equal(hex(mine.publicKey), MY_PUBLIC_4096, 'client 4096-bit DH public key matches Python pow(5, x, p)');

  const theirs = await RFBAuth.beginARDExchange(five, prime, mine.publicKey, unhex(THEIRS_4096));
  assert.equal(hex(theirs.publicKey), THEIR_PUBLIC_4096);
  assert.equal(hex(mine.shared), hex(theirs.shared), 'both sides derive identical 4096-bit DH shared secret');

  // Fermat check: 5^(p-1) = 1 mod p
  const pBig = bigIntFromBytes(prime);
  assert.equal(modPow(5n, pBig - 1n, pBig), 1n);

  // Seal credentials using pre-warmed exchange (sub-millisecond AES128 + MD5) and verify decryption
  const expectedAesKey = createHash('md5').update(mine.shared).digest();
  const sealStarted = performance.now();
  const reply = await RFBAuth.sealARDWithExchange(mine, 'alice', 's3cr3t!');
  const sealMs = performance.now() - sealStarted;
  assert.ok(sealMs < 50, `sealARDWithExchange took ${sealMs.toFixed(2)}ms`);
  assert.equal(hex(reply.publicKey), MY_PUBLIC_4096);
  assert.equal(reply.sealed.length, 128);
  // Sensitive shared secret cleared in finally
  assert.equal(mine.isCleared, true);
  assert.equal(mine.shared.every((b) => b === 0), true);
  theirs.clear();

  // Decrypt with server key and verify NUL-terminated account + password
  const decipher = createDecipheriv('aes-128-ecb', expectedAesKey, null);
  decipher.setAutoPadding(false);
  const plain = Buffer.concat([decipher.update(reply.sealed), decipher.final()]);
  assert.equal(plain.subarray(0, 6).toString('utf8'), 'alice\0');
  assert.equal(plain.subarray(64, 72).toString('utf8'), 's3cr3t!\0');

  // Compatibility helper RFBAuth.ard still works end-to-end on 4096-bit prime
  const compat = await RFBAuth.ard(five, prime, unhex(THEIR_PUBLIC_4096), 'bob', 'pw', unhex(MINE_4096));
  assert.equal(hex(compat.publicKey), MY_PUBLIC_4096);
  assert.equal(compat.sealed.length, 128);
});

test('RFBClient starts 4096-bit ARD DH pre-exchange before credentials prompt resolves and clears on cancel', async () => {
  const prime = unhex(PRIME_4096);
  const five = unhex('0005');
  const theirPub = unhex(THEIR_PUBLIC_4096);

  const sent = [];
  const transport = {
    sendBinary(buf) { sent.push(new Uint8Array(buf)); return true; },
    close() {}
  };
  let credsCalled = false;
  let releaseCreds;
  const credsGate = new Promise((r) => { releaseCreds = r; });
  const states = [];
  const client = new RFBClient(
    transport,
    async () => {
      credsCalled = true;
      await credsGate;
      return { account: 'tony', password: 'pw' };
    },
    () => true
  );
  client.onState = (phase) => states.push(phase);
  const runPromise = client.start();

  // Send server version + SecurityType ARD (30) + generator(2) + length(2=512) + prime(512) + serverKey(512)
  const ardParams = new Uint8Array(2 + 2 + 512 + 512);
  ardParams.set(five, 0);
  ardParams[2] = 2; ardParams[3] = 0; // 512
  ardParams.set(prime, 4);
  ardParams.set(theirPub, 516);
  client.receive(new Uint8Array([...new TextEncoder().encode('RFB 003.008\n'), 1, 30, ...ardParams]).buffer);

  await waitFor(() => credsCalled && states.includes('credentials'));
  // Give DH exchange a moment to complete while user is "typing" in the sign-in sheet
  await new Promise((r) => setTimeout(r, 40));

  const submitTime = performance.now();
  releaseCreds();
  await waitFor(() => sent.some((b) => b.length === 128 + 512));
  const sendLatencyMs = performance.now() - submitTime;
  assert.ok(sendLatencyMs < 100, `ARD reply sent in ${sendLatencyMs.toFixed(2)}ms after Connect`);

  // Finish handshake cleanly
  const name = [...new TextEncoder().encode('Mac')];
  client.receive(new Uint8Array([
    0, 0, 0, 0,
    0, 2, 0, 1, ...new Array(16).fill(0), ...be32(name.length), ...name
  ]).buffer);
  await waitFor(() => states.includes('live'));
  client.close();
  await runPromise;

  // Cancel credentials -> rejects cleanly without leaking
  const cancelTransport = { sendBinary() { return true; }, close() {} };
  const cancelClient = new RFBClient(cancelTransport, async () => undefined, () => true);
  const cancelStates = [];
  cancelClient.onState = (phase, code) => cancelStates.push({ phase, code });
  const cancelRun = cancelClient.start();
  cancelClient.receive(new Uint8Array([...new TextEncoder().encode('RFB 003.008\n'), 1, 30, ...ardParams]).buffer);
  await waitFor(() => cancelStates.some((s) => s.phase === 'failed'));
  await cancelRun;
});

// =========================================================================
// 6. 4-Locale Parity & Zero Collisions for screen_video_desktop.json
// =========================================================================

test('screen_video_desktop.json exists across all 4 locales with identical keys and zero collisions', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
  const keySets = [];
  for (const locale of locales) {
    const dir = new URL(`${locale}/element/`, resRoot);
    const targetPath = new URL('screen_video_desktop.json', dir);
    assert.equal(existsSync(targetPath), true, `missing ${locale}/element/screen_video_desktop.json`);
    const targetData = JSON.parse(readFileSync(targetPath, 'utf8'));
    const ownKeys = new Set((targetData.string || []).map((e) => e.name));
    assert.ok(ownKeys.size >= 12);
    for (const file of readdirSync(dir)) {
      if (!file.endsWith('.json') || file === 'screen_video_desktop.json') continue;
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

// =========================================================================
// 7. Wave 32A NativeScreenVideo <-> ScreenVideoSurfaceDecoder Adapter
// =========================================================================

test('NativeScreenVideoAdapter bridges Wave 32A OH_VideoDecoder cleanly with host Node fallback', () => {
  const entryAbilitySrc = readFileSync(new URL('../entry/src/main/ets/entryability/EntryAbility.ets', import.meta.url), 'utf8');
  assert.match(entryAbilitySrc, /registerNativeScreenVideoDecoder\(\)/);

  // Without native .so present in host Node, factory cleanly returns undefined
  setNativeScreenVideoBackendForTest(undefined);
  registerNativeScreenVideoDecoder();
  assert.equal(proto.createScreenVideoSurfaceDecoder(), undefined);
  const coldAdapter = new NativeScreenVideoSurfaceDecoder();
  assert.equal(coldAdapter.isSupported(), false);
  assert.equal(coldAdapter.openSurface('hevc', 1920, 1080, '12345'), false);

  // With native backend registered, full lifecycle: codec normalization, Annex-B format+frame feed, flush, stats, close
  const bridgeCalls = [];
  setNativeScreenVideoBackendForTest({
    probeHardwareCodecs() {
      return { hevc: true, avc: true, hevcName: 'OMX.hisi.hevc.decoder', avcName: 'OMX.hisi.avc.decoder' };
    },
    createDecoder(codec, width, height, surfaceId) {
      bridgeCalls.push({ op: 'createDecoder', codec, width, height, surfaceId });
      return 77;
    },
    feedAccessUnit(handle, data, ptsUs, flags) {
      bridgeCalls.push({ op: 'feedAccessUnit', handle, bytes: new Uint8Array(data), ptsUs, flags });
      return true;
    },
    flushDecoder(handle) {
      bridgeCalls.push({ op: 'flushDecoder', handle });
      return true;
    },
    destroyDecoder(handle) {
      bridgeCalls.push({ op: 'destroyDecoder', handle });
      return true;
    },
    getDecoderStats(handle) {
      return {
        active: true, codecName: 'OMX.hisi.avc.decoder', mime: 'video/avc',
        width: 1920, height: 1200, queuedInputBuffers: 0,
        framesSubmitted: 2, framesRendered: 2, bytesSubmitted: 256,
        droppedFrames: 0, decodeErrors: 0, eosCount: 0, streamChanges: 0, lastError: 0
      };
    },
    xorMaskInPlace() {}
  });

  try {
    registerNativeScreenVideoDecoder();
    const decoder = proto.createScreenVideoSurfaceDecoder();
    assert.ok(decoder);
    assert.equal(decoder.isSupported(), true);

    // Unsupported codec rejected safely
    assert.equal(decoder.openSurface('vp9', 1920, 1200, '987654321'), false);

    // 'h264' normalized to 'avc' for NativeScreenVideo.createSession
    assert.equal(decoder.openSurface('h264', 1920, 1200, '987654321'), true);
    assert.deepEqual(bridgeCalls[0], {
      op: 'createDecoder', codec: 'avc', width: 1920, height: 1200, surfaceId: '987654321'
    });

    // Feed AVCC SPS+PPS+IDR -> converted to Annex-B, ptsMs -> ptsUs, SYNC_FRAME (2) flag (NOT EOS=1!)
    const sps = unhex('6742001e');
    const pps = unhex('68ce3c80');
    const avccIdr = Uint8Array.from([0, 0, 0, 4, 0x65, 0x88, 0x84, 0x21]);
    const combinedAnnexB = proto.combineFormatAndSampleToAnnexB([sps, pps], avccIdr);
    assert.equal(decoder.feedFrame(combinedAnnexB, 123, proto.SCREEN_VIDEO_DECODER_FLAG_KEYFRAME), true);
    assert.equal(bridgeCalls[1].op, 'feedAccessUnit');
    assert.equal(bridgeCalls[1].handle, 77);
    assert.equal(bridgeCalls[1].ptsUs, 123000);
    assert.equal(bridgeCalls[1].flags, 2); // SCREEN_VIDEO_BUFFER_FLAG_SYNC_FRAME (bit 1), never EOS (bit 0)
    assert.equal(hex(bridgeCalls[1].bytes), '000000016742001e0000000168ce3c800000000165888421');

    // Feed raw AVCC P-frame directly -> adapter converts AVCC to Annex-B cleanly
    const avccP = Uint8Array.from([0, 0, 0, 3, 0x41, 0x9a, 0x01]);
    assert.equal(decoder.feedFrame(avccP, 140, 0), true);
    assert.equal(hex(bridgeCalls[2].bytes), '00000001419a01');
    assert.equal(bridgeCalls[2].ptsUs, 140000);
    assert.equal(bridgeCalls[2].flags, 0);

    const stats = decoder.stats();
    assert.equal(stats.decodedFrames, 2);
    assert.equal(stats.codec, 'OMX.hisi.avc.decoder');
    assert.equal(stats.width, 1920);
    assert.equal(stats.height, 1200);
    assert.equal(stats.hardware, true);

    decoder.flush();
    assert.equal(bridgeCalls[3].op, 'flushDecoder');
    decoder.close();
    assert.equal(bridgeCalls[4].op, 'destroyDecoder');
  } finally {
    setNativeScreenVideoBackendForTest(undefined);
    proto.registerScreenVideoDecoderFactory(() => undefined);
  }
});

test('Regression: AVCC 256-511 byte and 1-byte NALUs convert cleanly without Annex-B misdetection', () => {
  // 256-511 byte AVCC P-frame (`00 00 01 40` = 320 bytes length prefix)
  const payload320 = new Uint8Array(320).fill(0xab);
  payload320[0] = 0x41; // AVC non-IDR slice
  const avcc320 = new Uint8Array(4 + 320);
  avcc320[0] = 0x00; avcc320[1] = 0x00; avcc320[2] = 0x01; avcc320[3] = 0x40; // 320 BE
  avcc320.set(payload320, 4);

  const annexB320 = proto.avccSampleToAnnexB(avcc320, 4, true);
  assert.equal(annexB320.length, 4 + 320);
  assert.deepEqual([...annexB320.subarray(0, 5)], [0, 0, 0, 1, 0x41]);
  assert.equal(annexB320[annexB320.length - 1], 0xab);

  // 1-byte AVCC NALU (`00 00 00 01`) followed by 2-byte NALU (`00 00 00 02`)
  const twoNalus = Uint8Array.from([0, 0, 0, 1, 0x09, 0, 0, 0, 2, 0x41, 0x9a]);
  const annexBTwo = proto.avccSampleToAnnexB(twoNalus, 4, true);
  assert.equal(hex(annexBTwo), '000000010900000001419a');

  // NativeScreenVideoAdapter also converts 256-511 byte AVCC frame cleanly
  const fed = [];
  setNativeScreenVideoBackendForTest({
    probeHardwareCodecs: () => ({ hevc: true, avc: true, hevcName: 'hevc', avcName: 'avc' }),
    createDecoder: () => 88,
    feedAccessUnit: (_h, data, ptsUs, flags) => { fed.push({ bytes: new Uint8Array(data), ptsUs, flags }); return true; },
    flushDecoder: () => true,
    destroyDecoder: () => true,
    getDecoderStats: () => ({ active: true, codecName: 'avc', mime: 'video/avc', width: 1280, height: 720, queuedInputBuffers: 0, framesSubmitted: 1, framesRendered: 1, bytesSubmitted: 324, droppedFrames: 0, decodeErrors: 0, eosCount: 0, streamChanges: 0, lastError: 0 }),
    xorMaskInPlace: () => {}
  });
  try {
    const adapter = new NativeScreenVideoSurfaceDecoder();
    assert.equal(adapter.openSurface('avc', 1280, 720, '12345'), true);
    assert.equal(adapter.feedFrame(avcc320, 50, 0), true);
    assert.deepEqual([...fed[0].bytes.subarray(0, 5)], [0, 0, 0, 1, 0x41]);
    assert.equal(fed[0].bytes.length, 324);
    adapter.close();
  } finally {
    setNativeScreenVideoBackendForTest(undefined);
  }

  // HEVC BLA (NAL type 16..18) classified as SYNC_FRAME
  const hevcBla = Uint8Array.from([0, 0, 0, 1, (16 << 1), 0x01, 0xaf]);
  assert.equal(nativeContract.classifyAnnexBFlags(hevcBla, 'hevc'), nativeContract.SCREEN_VIDEO_BUFFER_FLAG_SYNC_FRAME);
});

test('Regression: ScreenVideoLink close codes, HTTP upgrade rejections, second hello reset, and surface destroy/restore', async () => {
  // 1) HTTP 429 onState cause and HTTP 503 connect rejection (with getCloseCode() === 0)
  const link1 = new ScreenVideoLink(() => makeFakeDecoder(), 500, 300, 1000, 4000, 60000);
  link1.setSurfaceId('1001');
  let mode = 'http429';
  link1.rfb({
    machineId: 'mac-1',
    pairToken: '00112233445566778899aabbccddeeff',
    createTransport: () => ({
      async connect(_m, onState) {
        if (mode === 'http429') {
          const err = new Error('upgrade_rejected');
          err.status = 429;
          onState('offline', err);
          return;
        }
        const err = new Error('video_unavailable');
        err.status = 503;
        throw err;
      },
      sendBinary: () => true,
      close: () => {},
      getCloseCode: () => 0,
      getCloseReason: () => ''
    })
  });
  link1.want({ displayId: 1, codecs: ['hevc'] });
  await waitFor(() => link1.fallback === 'busy');
  mode = 'http503';
  link1.retryNow();
  await waitFor(() => link1.fallback === 'unavailable');
  link1.close();

  // 2) Second hello resets open decoder cleanly + setSurfaceId('') stops stream & releases RFB updates + new surfaceId restarts
  const decoders = [];
  const streams = [];
  const link2 = new ScreenVideoLink(() => {
    const d = makeFakeDecoder();
    decoders.push(d);
    return d;
  }, 500, 300, 1000, 4000, 60000);
  const showingEvents = [];
  link2.onShowing = (on) => showingEvents.push(on);
  link2.setSurfaceId('2001');
  link2.rfb({
    machineId: 'mac-1',
    pairToken: '00112233445566778899aabbccddeeff',
    createTransport: () => {
      const t = new MockTransport();
      streams.push(t);
      return t;
    }
  });
  link2.want({ displayId: 1, codecs: ['hevc', 'h264'] });

  await waitFor(() => streams.length === 1);
  streams[0].receive(proto.encodeHelloMessage({ version: 1, codec: 'hevc', display: 1, width: 1280, height: 720 }));
  streams[0].receive(proto.encodeFrameMessage({ number: 1, captureMicros: 1000, flags: 1, sample: Uint8Array.from([0, 0, 0, 2, 0x26, 0x01]) }));
  await waitFor(() => link2.showing === true);

  // Second hello with new codec & size closes first decoder and opens a fresh one
  streams[0].receive(proto.encodeHelloMessage({ version: 1, codec: 'h264', display: 2, width: 1920, height: 1080 }));
  await waitFor(() => decoders.length >= 2 && decoders[1].calls.some((c) => c.op === 'openSurface' && c.codec === 'h264'));
  assert.ok(decoders[0].calls.some((c) => c.op === 'close'));

  // Surface destroyed -> stopStream + show(false) unfreezes RFB while keeping want/ready
  link2.setSurfaceId('');
  assert.equal(link2.showing, false);
  assert.equal(showingEvents.at(-1), false);
  assert.ok(streams[0].closed);

  // New surfaceId -> restarts stream cleanly
  link2.setSurfaceId('2002');
  await waitFor(() => streams.length === 2);
  link2.close();
});

test('Regression: retryVideoMode refreshes /computer status when permission flips to granted, and ComputerScreenPage polish guards hold', async () => {
  let perm = 'missing';
  const streams = new Map();
  const requests = [];
  const machine = ResourceRow.from({
    id: 'mac-perm', manager: 'work', name: 'Mac', online: true, trust: 'confirmed', os: 'mac', machine_uid: 'uid-perm',
    computer: { screen_video: { version: 1, codecs: ['hevc'], permission: 'missing', asked: false } }
  }, 'machine');
  const repo = {
    transport: {
      stream(path) { const t = new MockTransport(); streams.set(path, t); requests.push(path); return t; },
      async request() { return '{}'; }
    },
    async call() {
      return {
        screen_sharing: true,
        screen_video: { version: 1, codecs: ['hevc'], permission: perm, asked: true }
      };
    }
  };
  const owner = {
    demo: false, connected: true,
    profile: { id: 'hub-1', hubId: 'hub-1', manager: 'work', baseUrl: 'https://hub.example' },
    machines: [machine],
    async viewFor() { return this; },
    connectionGeneration() { return 1; },
    scope() { return 'hub:work'; },
    owns() { return true; },
    repo() { return repo; }
  };

  const screen = new ComputerScreen();
  screen.setVideoDecoderFactory(() => makeFakeDecoder());
  screen.setVideoSurfaceId('3001');
  const opening = screen.open(owner, machine);
  try {
    await waitFor(() => requests.some((p) => p.includes('/ports/5900/connect')));
    streams.get(requests[0]).receive(serverRfbHandshake(1280, 800));
    await waitFor(() => screen.isLive());
    assert.equal(screen.screenVideoReady, false);

    // Mac grants Screen Recording permission; user taps Video / Retry -> refreshes /computer and connects video!
    perm = 'granted';
    await screen.retryVideoMode();
    assert.equal(screen.screenVideoReady, true);
    await waitFor(() => requests.some((p) => p.includes('/screen/video/connect')));
  } finally {
    screen.close();
    await opening;
  }

  const pageSrc = readFileSync(new URL('../entry/src/main/ets/components/ComputerScreenPage.ets', import.meta.url), 'utf8');
  assert.match(pageSrc, /this\.loadedSurfaceId = id/);
  assert.match(pageSrc, /@Monitor\('screen\.phase', 'screen\.hasFrame', 'framePixels'/);
  assert.match(pageSrc, /holdVideo\('background', !this\.env\.foreground\)/);
  assert.match(pageSrc, /this\.inputMode === 'trackpad' \|\| this\.screen\.pointerActive/);
  assert.match(pageSrc, /!\(this\.screen\.switchingDisplay && this\.framePixels\)/);
});
