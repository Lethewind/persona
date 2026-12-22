import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolve, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { stripTypeScriptTypes } from 'node:module';
import { audioHarness, makeClient, native, waitFor } from './support/device-runtime.mjs';
import { testFixture } from './support/test-resources.mjs';

const flush = () => new Promise((res) => setImmediate(res));
const { DeviceFeatures } = await import('../entry/src/main/ets/models/DeviceFeatures.ets');
const createDevice = testFixture(DeviceFeatures, (device) => device.background());

const __dirname = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(__dirname, '../..');

function loadTs(relPath, extraReplacements = []) {
  let src = readFileSync(resolve(repoRoot, relPath), 'utf8');
  for (const [from, to] of extraReplacements) {
    src = src.replace(from, to);
  }
  const js = stripTypeScriptTypes(src, { mode: 'transform' });
  const encoded = Buffer.from(js, 'utf8').toString('base64');
  return import(`data:text/javascript;base64,${encoded}`);
}

const wireMod = await loadTs('harmony/entry/src/main/ets/core/HubDictationWire.ts');
const wireDataUrl = `data:text/javascript;base64,${Buffer.from(
  stripTypeScriptTypes(readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/core/HubDictationWire.ts'), 'utf8'), { mode: 'transform' }),
  'utf8'
).toString('base64')}`;
const sessionSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/core/HubDictationSession.ts'), 'utf8')
  .replace("'./HubDictationWire'", JSON.stringify(wireDataUrl));
const sessionDataUrl = `data:text/javascript;base64,${Buffer.from(
  stripTypeScriptTypes(sessionSrc, { mode: 'transform' }),
  'utf8'
).toString('base64')}`;
const sessionMod = await import(sessionDataUrl);
const bargeMod = await loadTs('harmony/entry/src/main/ets/core/VoiceBargeIn.ts');

function createFakeHubSocket({ connectBehavior = 'resolve', sendBinaryResult = true } = {}) {
  const sentTexts = [];
  const sentBinaries = [];
  let onTextCb = null;
  let onClosedCb = null;
  let closed = false;
  let closeCount = 0;
  let resolveConnect = null;
  let rejectConnect = null;
  const socket = {
    connect(onText, onClosed) {
      onTextCb = onText;
      onClosedCb = onClosed;
      if (connectBehavior === 'resolve') return Promise.resolve();
      if (connectBehavior === 'reject') return Promise.reject(new Error('offline'));
      return new Promise((res, rej) => {
        resolveConnect = res;
        rejectConnect = rej;
      });
    },
    sendText(payload) {
      if (closed) return false;
      sentTexts.push(payload);
      return true;
    },
    sendBinary(payload) {
      if (closed || !sendBinaryResult) return false;
      sentBinaries.push(new Uint8Array(payload));
      return true;
    },
    close() {
      closed = true;
      closeCount += 1;
    },
    emitText(obj) {
      onTextCb?.(typeof obj === 'string' ? obj : JSON.stringify(obj));
    },
    emitClosed() {
      onClosedCb?.();
    },
    resolveConnect() {
      resolveConnect?.();
    },
    rejectConnect(err) {
      rejectConnect?.(err);
    },
    get sentTexts() { return sentTexts; },
    get sentBinaries() { return sentBinaries; },
    get closed() { return closed; },
    get closeCount() { return closeCount; }
  };
  return socket;
}

function makePcm(amplitude, sampleCount) {
  const buf = new Uint8Array(sampleCount * 2);
  const view = new DataView(buf.buffer);
  for (let i = 0; i < sampleCount; i += 1) {
    view.setInt16(i * 2, amplitude, true);
  }
  return buf;
}

function sleep(ms) {
  return new Promise((res) => setTimeout(res, ms));
}

// ---------- Pillar A1: HubDictationWire ----------

test('Pillar A1: availability gating, start frame without lang, event parsing & transcript join', () => {
  assert.equal(wireMod.isHubDictationAvailable('auto', true), true);
  assert.equal(wireMod.isHubDictationAvailable('hub', true), true);
  assert.equal(wireMod.isHubDictationAvailable('device', true), false);
  assert.equal(wireMod.isHubDictationAvailable('auto', false), false);
  assert.equal(wireMod.isHubDictationAvailable('', true), false);
  assert.equal(wireMod.isHubDictationAvailable('', false), false);

  assert.equal(wireMod.HUB_DICTATION_START, '{"type":"start"}');
  assert.equal(JSON.parse(wireMod.HUB_DICTATION_START).lang, undefined);
  assert.equal(wireMod.HUB_DICTATION_STOP, '{"type":"stop"}');
  assert.equal(wireMod.HUB_DICTATION_CANCEL, '{"type":"cancel"}');

  assert.deepEqual(wireMod.parseHubDictationEvent('{"type":"ready"}'), { kind: 'ready', text: '', code: '' });
  assert.deepEqual(wireMod.parseHubDictationEvent('{"type":"interim","text":"hi"}'), { kind: 'interim', text: 'hi', code: '' });
  assert.deepEqual(wireMod.parseHubDictationEvent('{"type":"sentence","text":"done."}'), { kind: 'sentence', text: 'done.', code: '' });
  assert.deepEqual(wireMod.parseHubDictationEvent('{"type":"done"}'), { kind: 'done', text: '', code: '' });
  assert.deepEqual(wireMod.parseHubDictationEvent('{"type":"error","code":"upstream_busy"}'), { kind: 'error', text: '', code: 'upstream_busy' });
  assert.deepEqual(wireMod.parseHubDictationEvent('{"type":"error"}'), { kind: 'error', text: '', code: 'upstream_failed' });
  assert.deepEqual(wireMod.parseHubDictationEvent('{"type":"future_event"}'), { kind: 'other', text: '', code: '' });
  assert.deepEqual(wireMod.parseHubDictationEvent('not json'), { kind: 'other', text: '', code: '' });
  assert.deepEqual(wireMod.parseHubDictationEvent('[1,2,3]'), { kind: 'other', text: '', code: '' });

  assert.equal(wireMod.joinHubTranscript('review', 'PR'), 'review PR');
  assert.equal(wireMod.joinHubTranscript('今天', '开会'), '今天开会');
  assert.equal(wireMod.joinHubTranscript('打开', 'Xcode'), '打开Xcode');
  assert.equal(wireMod.joinHubTranscript('Xcode', '打开'), 'Xcode打开');
  assert.equal(wireMod.joinHubTranscript('', 'hi'), 'hi');
  assert.equal(wireMod.joinHubTranscript('hi', ''), 'hi');

  const tr = new wireMod.HubDictationTranscript();
  assert.equal(tr.take({ kind: 'interim', text: '  hel ', code: '' }), true);
  assert.equal(tr.text(), 'hel');
  assert.equal(tr.take({ kind: 'interim', text: 'hel', code: '' }), false);
  assert.equal(tr.take({ kind: 'sentence', text: 'hello', code: '' }), true);
  assert.equal(tr.text(), 'hello');
  assert.equal(tr.take({ kind: 'interim', text: 'world', code: '' }), true);
  assert.equal(tr.text(), 'hello world');
  assert.equal(tr.take({ kind: 'sentence', text: '  ', code: '' }), true);
  assert.equal(tr.text(), 'hello');
  assert.equal(tr.take({ kind: 'ready', text: '', code: '' }), false);

  assert.equal(wireMod.chooseShownDictation('', true, 'dev'), 'dev');
  assert.equal(wireMod.chooseShownDictation('hub', true, 'dev'), 'hub');
  assert.equal(wireMod.chooseShownDictation('hub', false, 'dev'), 'dev');
  assert.equal(wireMod.chooseKeptDictation('hub final', true, 'dev'), 'hub final');
  assert.equal(wireMod.chooseKeptDictation('   ', true, 'dev'), 'dev');
  assert.equal(wireMod.chooseKeptDictation('partial hub', false, 'dev'), 'dev');
  assert.equal(wireMod.chooseKeptDictation('partial hub', false, '  '), '');
  assert.equal(wireMod.chooseKeptDictation('committed interim', false, '  ', 'committed'), 'committed');
});

test('Pillar A1: HubDictationFrames backlog cap, 64KiB flush, even PCM16 alignment, drain & 5min cap', () => {
  const f = new wireMod.HubDictationFrames();
  // Hold > 10s backlog before ready
  const overBacklog = new Uint8Array(wireMod.HUB_DICTATION_BACKLOG_MOST + 1000).fill(7);
  assert.deepEqual(f.take(overBacklog), []);
  // Opening flushes in <= 64KiB even-aligned frames capped at 10s (320000 bytes)
  const flushed = f.open();
  assert.ok(flushed.length >= 5);
  let flushedBytes = 0;
  for (const chunk of flushed) {
    assert.ok(chunk.length <= wireMod.HUB_DICTATION_FRAME_MOST);
    assert.equal(chunk.length % 2, 0);
    flushedBytes += chunk.length;
  }
  assert.equal(flushedBytes, wireMod.HUB_DICTATION_BACKLOG_MOST);
  assert.deepEqual(f.open(), [], 'open is idempotent');

  // Odd-byte live streaming produces even-aligned 3200B frames and preserves leftover byte across calls
  const live1 = f.take(new Uint8Array(3201).fill(1));
  assert.equal(live1.length, 1);
  assert.equal(live1[0].length, 3200);
  const drained = f.drain();
  assert.equal(drained.length, 0, 'single trailing byte is not emitted');
  const live2 = f.take(new Uint8Array(3).fill(2));
  assert.equal(live2.length, 0);
  const drained2 = f.drain();
  assert.equal(drained2.length, 1);
  assert.equal(drained2[0].length, 4);
  assert.equal(drained2[0][0], 1);
  assert.equal(drained2[0][1], 2);

  // 5-minute session cap stops sending beyond HUB_DICTATION_SESSION_MOST
  const f2 = new wireMod.HubDictationFrames();
  f2.open();
  const huge = new Uint8Array(wireMod.HUB_DICTATION_SESSION_MOST + 10000);
  const frames = f2.take(huge);
  const total = frames.reduce((s, c) => s + c.length, 0);
  assert.equal(total, wireMod.HUB_DICTATION_SESSION_MOST);
  assert.equal(f2.sentBytes(), wireMod.HUB_DICTATION_SESSION_MOST);
  assert.deepEqual(f2.take(new Uint8Array(3200)), []);
});

// ---------- Pillar A2: HubDictationSession ----------

test('Pillar A2: session lifecycle, timeouts, cancel-during-connect, error & binary write failure', async () => {
  // Happy path: connecting -> ready -> live -> interim/sentence -> stop -> done
  {
    const sock = createFakeHubSocket();
    let changes = 0;
    const sess = new sessionMod.HubDictationSession(sock, () => { changes += 1; });
    sess.open(500);
    await flush();
    assert.deepEqual(sock.sentTexts, [wireMod.HUB_DICTATION_START]);
    sess.pushAudio(new Uint8Array(3200).fill(3));
    assert.equal(sock.sentBinaries.length, 0, 'held before ready');
    sock.emitText({ type: 'ready' });
    assert.equal(sess.state(), 'live');
    assert.equal(sock.sentBinaries.length, 1);
    assert.equal(sock.sentBinaries[0].length, 3200);
    sock.emitText({ type: 'interim', text: '测试' });
    sock.emitText({ type: 'sentence', text: '测试通过' });
    assert.equal(sess.text(), '测试通过');
    // Residual audio flushed on stop
    sess.pushAudio(new Uint8Array(200).fill(4));
    const stopP1 = sess.stop(500);
    const stopP2 = sess.stop(500);
    assert.equal(sess.state(), 'stopping');
    assert.equal(sock.sentBinaries.length, 2);
    assert.equal(sock.sentBinaries[1].length, 200);
    assert.equal(sock.sentTexts[1], wireMod.HUB_DICTATION_STOP);
    sock.emitText({ type: 'done' });
    assert.equal(await stopP1, true);
    assert.equal(await stopP2, true);
    assert.equal(sess.isFinished(), true);
    assert.equal(sock.closed, true);
    assert.ok(changes >= 4);
  }

  // Ready timeout fails cleanly
  {
    const sock = createFakeHubSocket();
    const sess = new sessionMod.HubDictationSession(sock);
    sess.open(25);
    await sleep(60);
    assert.equal(sess.state(), 'failed');
    assert.equal(sess.failure(), 'timeout');
    assert.equal(sock.closed, true);
  }

  // Stop final timeout resolves false cleanly
  {
    const sock = createFakeHubSocket();
    const sess = new sessionMod.HubDictationSession(sock);
    sess.open(500);
    await flush();
    sock.emitText({ type: 'ready' });
    const ok = await sess.stop(25);
    assert.equal(ok, false);
    assert.equal(sess.state(), 'failed');
    assert.equal(sess.failure(), 'timeout');
  }

  // Stop before ready sends cancel if connected and returns false immediately
  {
    const sock = createFakeHubSocket();
    const sess = new sessionMod.HubDictationSession(sock);
    sess.open(500);
    await flush();
    assert.equal(await sess.stop(500), false);
    assert.equal(sess.failure(), 'stopped_before_ready');
    assert.ok(sock.sentTexts.includes(wireMod.HUB_DICTATION_CANCEL));
  }

  // Cancel during pending connect closes socket on late resolve without sending start
  {
    const sock = createFakeHubSocket({ connectBehavior: 'manual' });
    const sess = new sessionMod.HubDictationSession(sock);
    sess.open(500);
    sess.cancel();
    assert.equal(sess.state(), 'failed');
    assert.equal(sess.failure(), 'cancelled');
    sock.resolveConnect();
    await flush();
    assert.equal(sock.sentTexts.length, 0);
    assert.ok(sock.closeCount >= 2);
  }

  // Error frame & closed socket & sendBinary returning false
  {
    const sock1 = createFakeHubSocket();
    const s1 = new sessionMod.HubDictationSession(sock1);
    s1.open(500);
    await flush();
    sock1.emitText({ type: 'error', code: 'upstream_busy' });
    assert.equal(s1.state(), 'failed');
    assert.equal(s1.failure(), 'upstream_busy');

    const sock2 = createFakeHubSocket({ sendBinaryResult: false });
    const s2 = new sessionMod.HubDictationSession(sock2);
    s2.open(500);
    await flush();
    s2.pushAudio(new Uint8Array(640).fill(5));
    sock2.emitText({ type: 'ready' });
    assert.equal(s2.state(), 'failed');
    assert.equal(s2.failure(), 'closed');

    // Premature `done` while `live` (before `stop()`) resets transcript and fails with `unexpected_done`
    const sock3 = createFakeHubSocket();
    const s3 = new sessionMod.HubDictationSession(sock3);
    s3.open(500);
    await flush();
    sock3.emitText({ type: 'ready' });
    sock3.emitText({ type: 'sentence', text: 'confirmed before done' });
    sock3.emitText({ type: 'done' });
    assert.equal(s3.state(), 'failed');
    assert.equal(s3.failure(), 'unexpected_done');
    assert.equal(s3.text(), '');
    assert.equal(s3.committedText(), '');
  }
});

// ---------- Pillar A3: NativeDictation dual-feed & ClientModel / UI wiring ----------

test('Pillar A3: ClientModel dictation fields, reset, owner-fenced openHubDictationSocket & UI wiring', () => {
  const clientSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/models/ClientModel.ets'), 'utf8');
  assert.ok(clientSrc.includes('@Trace dictationTranscriptionMode: string = \'\';'));
  assert.ok(clientSrc.includes('@Trace dictationTranscriptionExtension: string = \'\';'));
  assert.ok(clientSrc.includes('@Trace dictationTranscriptionReady: boolean = false;'));
  assert.ok(clientSrc.includes('dictation_transcription_mode'));
  assert.ok(clientSrc.includes('dictation_transcription_extension'));
  assert.ok(clientSrc.includes('dictation_transcription_ready'));
  const messagingSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/models/ClientMessagingController.ets'), 'utf8');
  assert.ok(messagingSrc.includes('isHubDictationAvailable(this.model.dictationTranscriptionMode, this.model.dictationTranscriptionReady)'));
  assert.ok(messagingSrc.includes('repo.transport.stream(HUB_DICTATION_PATH)'));
  // Reset at both sites
  const connectionSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/models/ClientConnectionController.ets'), 'utf8');
  const resetMatches = connectionSrc.match(/this\.model\.dictationTranscriptionMode = '';/g) || [];
  assert.ok(resetMatches.length >= 2, 'must clear dictation transcription fields at both disconnect/reset sites');

  const phoneCtrl = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/components/PhoneDictationControl.ets'), 'utf8');
  assert.ok(phoneCtrl.includes("import type { HubDictationSocket } from '../core/HubDictationSession';"));
  assert.ok(phoneCtrl.includes('const hubFactory = this.prepareHubDictation();'));
  assert.ok(phoneCtrl.includes('new NativeDictation(listener, owner, hubFactory)'));

  const capsule = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/components/ComposerTalkCapsule.ets'), 'utf8');
  assert.ok(capsule.includes('const hubFactory = this.prepareHubDictation();'));
  assert.ok(capsule.includes('new NativeDictation(listener, owner, hubFactory)'));
  assert.ok(capsule.includes('const hubFactory = cb.prepareHubDictation ? cb.prepareHubDictation() : undefined;'));
  assert.ok(capsule.includes('new NativeDictation(listener, owner, hubFactory)'));

  const host = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/components/ConversationVoiceHost.ets'), 'utf8');
  const wiredMatches = host.match(/prepareHubDictation: \(\) => (?:this\.)?model\.prepareHubDictationSocketFactory\(\)/g) || [];
  assert.equal(wiredMatches.length, 3, 'all 3 dictation entry points must capture ownership via prepareHubDictationSocketFactory');
});

test('Pillar A3: NativeDictation runs Hub alongside CoreSpeech with device fallback & early-stop survival', async () => {
  globalThis.__w62Seq = 0;
  let activeInput = null;
  let activeEngine = null;
  globalThis.__w62Audio = {
    AudioSamplingRate: { SAMPLE_RATE_16000: 16000 },
    AudioChannel: { CHANNEL_1: 1 },
    AudioSampleFormat: { SAMPLE_FORMAT_S16LE: 16 },
    AudioEncodingType: { ENCODING_TYPE_RAW: 0 },
    SourceType: { SOURCE_TYPE_MIC: 0 },
    createAudioCapturer: async () => {
      activeInput = {
        released: 0,
        emit: null,
        async start() {},
        async release() { this.released += 1; },
        on(_, cb) { this.emit = cb; },
        off() { this.emit = null; }
      };
      globalThis.__w62SetInput?.(activeInput);
      return activeInput;
    }
  };
  globalThis.__w62Perm = async () => {};
  globalThis.__w62Speech = async () => {
    activeEngine = {
      session: '',
      listener: null,
      shutdownCount: 0,
      cancelCount: 0,
      setListener(l) { this.listener = l; },
      startListening(a) { this.session = a.sessionId; this.listener.onStart(this.session); },
      writeAudio() {},
      finish() {},
      cancel() { this.cancelCount += 1; },
      shutdown() { this.shutdownCount += 1; }
    };
    globalThis.__w62SetEngine?.(activeEngine);
    return activeEngine;
  };

  const nativeSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/platform/NativeDictation.ets'), 'utf8')
    .replace("'@kit.AudioKit'", `data:text/javascript;base64,${Buffer.from('export const audio = globalThis.__w62Audio;', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'@kit.CoreSpeechKit'", `data:text/javascript;base64,${Buffer.from('export const speechRecognizer = { createEngine: (o) => globalThis.__w62Speech(o) };', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'@kit.ArkTS'", `data:text/javascript;base64,${Buffer.from("export const util = { generateRandomUUID: () => 'w62-' + (++globalThis.__w62Seq) };", 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'./NativeRecording'", `data:text/javascript;base64,${Buffer.from('export const requestRecordingMicrophone = (c) => globalThis.__w62Perm(c);', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'../core/HubDictationWire'", JSON.stringify(wireDataUrl))
    .replace("'../core/HubDictationSession'", JSON.stringify(sessionDataUrl));
  const nativeJs = stripTypeScriptTypes(nativeSrc, { mode: 'transform' });
  const { NativeDictation } = await import(`data:text/javascript;base64,${Buffer.from(nativeJs, 'utf8').toString('base64')}`);

  // Case 1: Hub takes over live preview & wins on done; device ending early keeps AudioCapturer alive
  {
    const events = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => events.push(['listening']),
      preview: (t) => events.push(['preview', t]),
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => events.push(['cancel'])
    }, 'owner-1', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    sock.emitText({ type: 'ready' });
    activeEngine.listener.onResult(activeEngine.session, { result: '本地', isFinal: false });
    sock.emitText({ type: 'interim', text: 'review PR' });
    // Device auto-completes early while Hub is still live -> capturer stays open!
    activeEngine.listener.onResult(activeEngine.session, { result: '本地文字', isFinal: true });
    activeEngine.listener.onComplete(activeEngine.session);
    assert.equal(activeInput.released, 0, 'capturer must remain open while Hub is still working');
    assert.equal(activeEngine.shutdownCount, 1);
    activeInput.emit(new Uint8Array(3200).fill(9).buffer);
    assert.equal(sock.sentBinaries.length, 1);
    run.finish();
    sock.emitText({ type: 'sentence', text: 'review PR 33330' });
    sock.emitText({ type: 'done' });
    await flush();
    assert.equal(activeInput.released, 1);
    assert.deepEqual(events.filter((e) => e[0] === 'preview'), [['preview', '本地'], ['preview', 'review PR'], ['preview', 'review PR 33330']]);
    assert.deepEqual(events.filter((e) => e[0] === 'complete'), [['complete', 'review PR 33330']]);
  }

  // Case 2: Hub failure falls back cleanly to device words
  {
    const events = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {},
      preview: (t) => events.push(['preview', t]),
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'owner-2', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    activeEngine.listener.onResult(activeEngine.session, { result: '设备兜底', isFinal: true });
    sock.emitText({ type: 'error', code: 'no_upstream' });
    run.finish();
    activeEngine.listener.onComplete(activeEngine.session);
    await flush();
    assert.deepEqual(events.filter((e) => e[0] === 'complete'), [['complete', '设备兜底']]);
  }

  // Case 3: Mic permission denied aborts immediately without opening Hub socket
  {
    let hubOpened = 0;
    const events = [];
    const run = new NativeDictation({
      listening: () => {},
      preview: () => {},
      completed: () => {},
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'owner-3', () => { hubOpened += 1; return createFakeHubSocket(); });
    globalThis.__w62Perm = async () => { throw new Error('knowledge_recording_microphone_denied'); };
    await run.start({});
    assert.equal(hubOpened, 0);
    assert.deepEqual(events, [['error', 'knowledge_recording_microphone_denied']]);
    globalThis.__w62Perm = async () => {};
  }

  // Case 4: cancel sends cancel frame to Hub
  {
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {},
      preview: () => {},
      completed: () => {},
      failed: () => {},
      cancelled: () => {}
    }, 'owner-4', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    run.cancel();
    assert.ok(sock.sentTexts.includes(wireMod.HUB_DICTATION_CANCEL));
    assert.equal(sock.closed, true);
  }

  // Case 5: First PCM frame emitted right at input.start() enters Hub backlog before ready
  {
    const firstChunk = new Uint8Array(3200).fill(42);
    const origCreate = globalThis.__w62Audio.createAudioCapturer;
    globalThis.__w62Audio.createAudioCapturer = async () => {
      activeInput = {
        released: 0,
        emit: null,
        async start() {
          this.emit?.(firstChunk.buffer.slice(0));
        },
        async release() { this.released += 1; },
        on(_, cb) { this.emit = cb; },
        off() { this.emit = null; }
      };
      return activeInput;
    };
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {},
      preview: () => {},
      completed: () => {},
      failed: () => {},
      cancelled: () => {}
    }, 'owner-5', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    sock.emitText({ type: 'ready' });
    assert.equal(sock.sentBinaries.length, 1, 'very first PCM chunk during start() must be buffered for Hub');
    assert.equal(sock.sentBinaries[0][0], 42);
    run.cancel();
    globalThis.__w62Audio.createAudioCapturer = origCreate;
  }

  // Case 6: Post-finish timeout preserves finished Hub transcript when CoreSpeech hangs
  {
    const origSetTimeout = globalThis.setTimeout;
    const origClearTimeout = globalThis.clearTimeout;
    let finishDeadlineCb = null;
    globalThis.setTimeout = (fn, ms, ...args) => {
      if (ms === 8000) {
        finishDeadlineCb = fn;
        return 99999;
      }
      return origSetTimeout(fn, ms, ...args);
    };
    globalThis.clearTimeout = (id) => {
      if (id === 99999) { finishDeadlineCb = null; return; }
      return origClearTimeout(id);
    };
    try {
      const events = [];
      const sock = createFakeHubSocket();
      const run = new NativeDictation({
        listening: () => {},
        preview: () => {},
        completed: (t) => events.push(['complete', t]),
        failed: (k) => events.push(['error', k]),
        cancelled: () => {}
      }, 'owner-6', () => sock);
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      await flush();
      sock.emitText({ type: 'ready' });
      run.finish();
      sock.emitText({ type: 'sentence', text: 'hub survived timeout' });
      sock.emitText({ type: 'done' });
      await flush();
      assert.equal(typeof finishDeadlineCb, 'function');
      // CoreSpeech never calls onComplete; safety deadline fires
      finishDeadlineCb();
      assert.deepEqual(events, [['complete', 'hub survived timeout']]);
    } finally {
      globalThis.setTimeout = origSetTimeout;
      globalThis.clearTimeout = origClearTimeout;
    }
  }
});

// ---------- Pillar B1: VoiceBargeIn pure logic ----------

test('Pillar B1: computePcm16RawRms & LocalVoiceBargeIn noise floor, gap tolerance & arming', () => {
  assert.equal(bargeMod.computePcm16RawRms(new Uint8Array(0)), 0);
  assert.equal(bargeMod.computePcm16RawRms(new Uint8Array(1)), 0);
  const rms16384 = bargeMod.computePcm16RawRms(makePcm(16384, 100));
  assert.ok(Math.abs(rms16384 - 0.5) < 1e-6);

  assert.deepEqual(bargeMod.buildVoiceAudioCapabilitiesFrame(true), { type: 'audio_capabilities', echo_cancellation: true });
  assert.deepEqual(bargeMod.buildVoiceAudioCapabilitiesFrame(false), { type: 'audio_capabilities', echo_cancellation: false });

  // Unarmed never fires
  const det = new bargeMod.LocalVoiceBargeIn();
  assert.equal(det.push(0.2, 500, false), false);

  // Calibrate 6s noise floor at 0.02 (~655 / 32768) while unarmed
  for (let i = 0; i < 6; i += 1) {
    assert.equal(det.push(0.02, 1000, false), false);
  }
  // 0.03 is above absolute VOICE_RMS (0.009) but below 2x floor (0.04) -> must NOT trigger
  for (let i = 0; i < 5; i += 1) {
    assert.equal(det.push(0.03, 100, true), false);
  }
  // 0.08 is > 2x floor: 100ms voice + 100ms silence (<=120ms gap) + 100ms voice = 300ms -> triggers!
  assert.equal(det.push(0.08, 100, true), false);
  assert.equal(det.push(0.0, 100, true), false);
  assert.equal(det.push(0.08, 100, true), true);

  // Gap > 120ms resets streak
  assert.equal(det.push(0.08, 150, true), false);
  assert.equal(det.push(0.0, 150, true), false);
  assert.equal(det.push(0.08, 150, true), false);
  assert.equal(det.push(0.08, 150, true), true);

  // resetAll clears noise floor so 0.03 triggers after 300ms again
  det.resetAll();
  assert.equal(det.push(0.03, 300, true), true);
});

// ---------- Pillar B2: DeviceFeatures full-duplex barge-in & PCM cut fencing ----------

test('Pillar B2: echo_cancellation signaling, local barge-in, PCM cut fencing, double-interrupt & lifecycle resets', async () => {
  native.reset();
  const fixture = makeClient();
  const device = createDevice();
  const context = {};
  device.bind(fixture.model, context, () => {});
  await device.sync();
  await device.refreshVoice();

  // Start protocol 2 voice call with conservative AEC default (false when SDK API unavailable)
  await device.startVoice();
  const streamNoProbe = fixture.state.transport.streams[0];
  assert.equal(streamNoProbe.sent.find((s) => s.type === 'start').echo_cancellation, false);
  await device.endVoice();

  // Enable verified AEC for barge-in lifecycle assertions
  device.voiceAudio.setPlannedCancelsEchoForTest(true);
  await device.startVoice();
  const stream = fixture.state.transport.streams[1];
  assert.ok(stream, 'voice stream created');
  const startMsg = stream.sent.find((s) => s.type === 'start');
  assert.ok(startMsg);
  assert.equal(startMsg.echo_cancellation, true);

  stream.emitText({
    type: 'ready',
    protocol: 2,
    input_rate: 16000,
    output_rate: 24000,
    target: startMsg.target,
    features: ['resume', 'speech_gate']
  });
  await waitFor(() => audioHarness.capturers.length === 1);
  const capturer = audioHarness.capturers[0];
  const renderer = audioHarness.renderers[0];

  // Assistant starts speaking; brief zero-amplitude playback meter tick keeps voiceSpeaking true
  stream.emitText({ type: 'reply', state: 'start' });
  const pcmChunk = makePcm(12000, 1200);
  stream.emitBinary(pcmChunk.buffer.slice(0));
  assert.equal(device.voiceAudio.hasQueuedPlayback(), true);
  renderer.drain(1200 * 2);
  renderer.drain(1200 * 2);
  await sleep(100);
  renderer.drain(1200 * 2);
  assert.equal(device.voiceSpeaking, true, 'voiceSpeaking stays true during brief TTS pause while reply is active');

  // Muted -> no barge-in
  device.setVoiceMuted(true);
  const loudFrame = makePcm(12000, 6400); // 400ms at 16kHz
  capturer.emitRead(loudFrame);
  assert.equal(stream.sent.filter((s) => s.type === 'interrupt').length, 0);

  // Unmuted while speaking with AEC -> 400ms voice triggers local barge-in!
  device.setVoiceMuted(false);
  const flushesBefore = renderer.flushCalls;
  capturer.emitRead(loudFrame);
  assert.equal(stream.sent.filter((s) => s.type === 'interrupt').length, 1);
  assert.equal(renderer.flushCalls, flushesBefore + 1);
  assert.equal(device.voiceAudio.hasQueuedPlayback(), false);
  assert.equal(device.voiceSpeaking, false);

  // Stale in-flight PCM is dropped until `clear` arrives
  stream.emitBinary(pcmChunk.buffer.slice(0));
  assert.equal(device.voiceAudio.hasQueuedPlayback(), false, 'cut reply PCM must be dropped');
  stream.emitText({ type: 'clear' });
  stream.emitBinary(pcmChunk.buffer.slice(0));
  assert.equal(device.voiceAudio.hasQueuedPlayback(), true, 'PCM resumes after clear');

  // `reply{start}` also unblocks PCM without requiring `clear`
  device.interrupt();
  stream.emitBinary(pcmChunk.buffer.slice(0));
  assert.equal(device.voiceAudio.hasQueuedPlayback(), false);
  stream.emitText({ type: 'reply', state: 'start' });
  stream.emitBinary(pcmChunk.buffer.slice(0));
  assert.equal(device.voiceAudio.hasQueuedPlayback(), true);

  // Double-interrupt keeps PCM blocked past a single cut window reset until clear/reply
  {
    const origSetTimeout = globalThis.setTimeout;
    const cutTimers = [];
    globalThis.setTimeout = (fn, ms, ...args) => {
      if (ms === 2000) {
        cutTimers.push(fn);
      }
      return origSetTimeout(fn, ms, ...args);
    };
    try {
      device.interrupt();
      const gen1 = device.voicePcmGen;
      const firstCutCb = cutTimers[cutTimers.length - 1];
      device.interrupt();
      assert.equal(device.voicePcmGen, gen1 + 1);
      // Firing the obsolete first interrupt's 2s timer must NOT reopen the newer fence
      assert.equal(typeof firstCutCb, 'function');
      firstCutCb();
      stream.emitBinary(pcmChunk.buffer.slice(0));
      assert.equal(device.voiceAudio.hasQueuedPlayback(), false);
    } finally {
      globalThis.setTimeout = origSetTimeout;
    }
  }

  // Clean stopVoice resets cut fence so next session accepts PCM immediately
  await device.endVoice();
  await device.startVoice();
  const stream2 = fixture.state.transport.streams[2];
  const start2 = stream2.sent.find((s) => s.type === 'start');
  stream2.emitText({
    type: 'ready',
    protocol: 2,
    input_rate: 16000,
    output_rate: 24000,
    target: start2.target,
    features: ['resume', 'speech_gate']
  });
  await waitFor(() => audioHarness.capturers.length === 2);
  stream2.emitBinary(pcmChunk.buffer.slice(0));
  assert.equal(device.voiceAudio.hasQueuedPlayback(), true);

  // Disable AEC -> start frame sends echo_cancellation: false and loud speech never barges in
  await device.endVoice();
  device.voiceAudio.setPlannedCancelsEchoForTest(false);
  await device.startVoice();
  const stream3 = fixture.state.transport.streams[3];
  const start3 = stream3.sent.find((s) => s.type === 'start');
  assert.equal(start3.echo_cancellation, false);
  stream3.emitText({
    type: 'ready',
    protocol: 2,
    input_rate: 16000,
    output_rate: 24000,
    target: start3.target,
    features: ['resume', 'speech_gate']
  });
  await waitFor(() => audioHarness.capturers.length === 3);
  const cap3 = audioHarness.capturers[2];
  stream3.emitText({ type: 'reply', state: 'start' });
  cap3.emitRead(loudFrame);
  assert.equal(stream3.sent.filter((s) => s.type === 'interrupt').length, 0, 'AEC off must disable local barge-in');
  await device.endVoice();

  // P1-1: production default is conservatively false; planned/active AEC mismatch emits audio_capabilities correction and disables local barge-in
  device.voiceAudio.setEchoCancelForTest(undefined);
  await device.startVoice();
  const streamDefault = fixture.state.transport.streams[4];
  const startDefault = streamDefault.sent.find((s) => s.type === 'start');
  assert.equal(startDefault.echo_cancellation, false);
  streamDefault.emitText({
    type: 'ready',
    protocol: 2,
    input_rate: 16000,
    output_rate: 24000,
    target: startDefault.target,
    features: ['resume', 'speech_gate']
  });
  await waitFor(() => audioHarness.capturers.length === 4);
  await flush();
  assert.equal(device.voiceAudio.cancelsEcho(), false);
  assert.equal(streamDefault.sent.find((s) => s.type === 'audio_capabilities'), undefined);
  await device.endVoice();

  device.voiceAudio.setEchoCancelForTest(true, false);
  await device.startVoice();
  const stream4 = fixture.state.transport.streams[5];
  const start4 = stream4.sent.find((s) => s.type === 'start');
  assert.equal(start4.echo_cancellation, true);
  stream4.emitText({
    type: 'ready',
    protocol: 2,
    input_rate: 16000,
    output_rate: 24000,
    target: start4.target,
    features: ['resume', 'speech_gate']
  });
  await waitFor(() => audioHarness.capturers.length === 5);
  await flush();
  assert.equal(device.voiceAudio.cancelsEcho(), false);
  const capMsg = stream4.sent.find((s) => s.type === 'audio_capabilities');
  assert.deepEqual(capMsg, { type: 'audio_capabilities', echo_cancellation: false });
  stream4.emitText({ type: 'reply', state: 'start' });
  audioHarness.capturers[4].emitRead(loudFrame);
  assert.equal(stream4.sent.filter((s) => s.type === 'interrupt').length, 0);
  device.voiceAudio.setEchoCancelForTest(undefined);
  await device.endVoice();
});

test('R2 regressions: unconditional 5-min cap, failed-Hub interim safety, late-device preview hold, restored deadline & ownership fence', async () => {
  globalThis.__w62Seq = 0;
  let activeInput = null;
  let activeEngine = null;
  globalThis.__w62SetInput = (v) => { activeInput = v; };
  globalThis.__w62SetEngine = (v) => { activeEngine = v; };
  globalThis.__w62Audio = {
    AudioSamplingRate: { SAMPLE_RATE_16000: 16000 },
    AudioChannel: { CHANNEL_1: 1 },
    AudioSampleFormat: { SAMPLE_FORMAT_S16LE: 16 },
    AudioEncodingType: { ENCODING_TYPE_RAW: 0 },
    SourceType: { SOURCE_TYPE_MIC: 0 },
    createAudioCapturer: async () => {
      const inp = {
        released: 0, emit: null,
        async start() {}, async release() { this.released += 1; },
        on(_, cb) { this.emit = cb; }, off() { this.emit = null; }
      };
      activeInput = inp;
      globalThis.__w62SetInput?.(inp);
      return inp;
    }
  };
  globalThis.__w62Perm = async () => {};
  globalThis.__w62Speech = async () => {
    const eng = {
      session: '', listener: null, shutdownCount: 0,
      setListener(l) { this.listener = l; },
      startListening(a) { this.session = a.sessionId; this.listener.onStart(this.session); },
      writeAudio() {}, finish() {}, cancel() {}, shutdown() { this.shutdownCount += 1; }
    };
    activeEngine = eng;
    globalThis.__w62SetEngine?.(eng);
    return eng;
  };
  const nativeSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/platform/NativeDictation.ets'), 'utf8')
    .replace("'@kit.AudioKit'", `data:text/javascript;base64,${Buffer.from('export const audio = globalThis.__w62Audio;', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'@kit.CoreSpeechKit'", `data:text/javascript;base64,${Buffer.from('export const speechRecognizer = { createEngine: (o) => globalThis.__w62Speech(o) };', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'@kit.ArkTS'", `data:text/javascript;base64,${Buffer.from("export const util = { generateRandomUUID: () => 'w62r2-' + (++globalThis.__w62Seq) };", 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'./NativeRecording'", `data:text/javascript;base64,${Buffer.from('export const requestRecordingMicrophone = (c) => globalThis.__w62Perm(c);', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'../core/HubDictationWire'", JSON.stringify(wireDataUrl))
    .replace("'../core/HubDictationSession'", JSON.stringify(sessionDataUrl));
  const { NativeDictation } = await import(`data:text/javascript;base64,${Buffer.from(stripTypeScriptTypes(nativeSrc, { mode: 'transform' }), 'utf8').toString('base64')}`);

  // P1-3: interim-only Hub failure with empty device emits failed (never completed)
  {
    const events = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {}, preview: (t) => events.push(['preview', t]),
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'r2-1', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    sock.emitText({ type: 'ready' });
    sock.emitText({ type: 'interim', text: 'partial hypothesis' });
    sock.emitText({ type: 'error', code: 'upstream_failed' });
    run.finish();
    activeEngine.listener.onComplete(activeEngine.session);
    await flush();
    assert.equal(events.filter((e) => e[0] === 'complete').length, 0);
    assert.equal(events.filter((e) => e[0] === 'error').length, 1);
  }

  // P1-3: committed sentence survives Hub disconnect when device is empty (interim dropped)
  {
    const events = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {}, preview: () => {},
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'r2-2', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    sock.emitText({ type: 'ready' });
    sock.emitText({ type: 'sentence', text: 'Confirmed.' });
    sock.emitText({ type: 'interim', text: 'unstable tail' });
    sock.emitClosed();
    run.finish();
    activeEngine.listener.onComplete(activeEngine.session);
    await flush();
    assert.deepEqual(events, [['complete', 'Confirmed.']]);
  }

  // P2-1: late CoreSpeech result after Hub done cannot overwrite Hub preview
  {
    const previews = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {}, preview: (t) => previews.push(t),
      completed: () => {}, failed: () => {}, cancelled: () => {}
    }, 'r2-3', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    sock.emitText({ type: 'ready' });
    sock.emitText({ type: 'sentence', text: 'hub winner' });
    run.finish();
    sock.emitText({ type: 'done' });
    await flush();
    activeEngine.listener.onResult(activeEngine.session, { result: 'late device', isFinal: true });
    assert.equal(previews[previews.length - 1], 'hub winner');
    activeEngine.listener.onComplete(activeEngine.session);
  }

  // P2-3 & P1-2: early Hub failure restores <= 65s device deadline; 5-min cap finishes unconditionally
  {
    const origSetTimeout = globalThis.setTimeout;
    const timeouts = [];
    globalThis.setTimeout = (fn, ms, ...args) => {
      timeouts.push({ ms, fn });
      return origSetTimeout(fn, ms, ...args);
    };
    try {
      const sock = createFakeHubSocket();
      const run = new NativeDictation({
        listening: () => {}, preview: () => {}, completed: () => {}, failed: () => {}, cancelled: () => {}
      }, 'r2-4', () => sock);
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      await flush();
      assert.ok(timeouts.some((t) => t.ms === 315000));
      timeouts.length = 0;
      sock.emitText({ type: 'error', code: 'no_upstream' });
      assert.ok(timeouts.some((t) => t.ms >= 1000 && t.ms <= 65000), 'must restore remaining device-only deadline');
      run.cancel();
    } finally {
      globalThis.setTimeout = origSetTimeout;
    }

    // 5-min Hub byte cap finishes even when deviceDone is still false
    const events = [];
    const sock2 = createFakeHubSocket();
    const run2 = new NativeDictation({
      listening: () => {}, preview: () => {},
      completed: (t) => events.push(['complete', t]),
      failed: () => {}, cancelled: () => {}
    }, 'r2-5', () => sock2);
    await run2.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    sock2.emitText({ type: 'ready' });
    activeInput.emit(new Uint8Array(wireMod.HUB_DICTATION_SESSION_MOST).buffer);
    assert.ok(sock2.sentTexts.includes(wireMod.HUB_DICTATION_STOP), 'byte cap must send stop without waiting for deviceDone');
    sock2.emitText({ type: 'sentence', text: 'five minute transcript' });
    sock2.emitText({ type: 'done' });
    activeEngine.listener.onComplete(activeEngine.session);
    await flush();
    assert.deepEqual(events, [['complete', 'five minute transcript']]);
  }
});

test('R3 regressions: startup Hub failure deadline, stale preview clearing, confirmed-text watchdog & onError preservation', async () => {
  globalThis.__w62R3Seq = 0;
  let activeInput = null;
  let activeEngine = null;
  globalThis.__w62StartGate = null;
  globalThis.__w62SetInput = (v) => { activeInput = v; };
  globalThis.__w62SetEngine = (v) => { activeEngine = v; };
  const r3AudioStubUrl = `data:text/javascript;base64,${Buffer.from('export const audio = globalThis.__w62R3Audio;', 'utf8').toString('base64')}`;
  globalThis.__w62R3Audio = {
    AudioSamplingRate: { SAMPLE_RATE_16000: 16000 },
    AudioChannel: { CHANNEL_1: 1 },
    AudioSampleFormat: { SAMPLE_FORMAT_S16LE: 16 },
    AudioEncodingType: { ENCODING_TYPE_RAW: 0 },
    SourceType: { SOURCE_TYPE_MIC: 0 },
    createAudioCapturer: async () => {
      const inp = {
        released: 0, emit: null,
        async start() { if (globalThis.__w62StartGate) await globalThis.__w62StartGate; },
        async release() { this.released += 1; },
        on(_, cb) { this.emit = cb; }, off() { this.emit = null; }
      };
      activeInput = inp;
      globalThis.__w62SetInput?.(inp);
      return inp;
    }
  };
  globalThis.__w62Perm = async () => {};
  globalThis.__w62Speech = async () => {
    const eng = {
      session: '', listener: null, shutdownCount: 0,
      setListener(l) { this.listener = l; },
      startListening(a) { this.session = a.sessionId; this.listener.onStart(this.session); },
      writeAudio() {}, finish() {}, cancel() {}, shutdown() { this.shutdownCount += 1; }
    };
    activeEngine = eng;
    globalThis.__w62SetEngine?.(eng);
    return eng;
  };
  const nativeSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/platform/NativeDictation.ets'), 'utf8')
    .replace("'@kit.AudioKit'", JSON.stringify(r3AudioStubUrl))
    .replace("'@kit.CoreSpeechKit'", `data:text/javascript;base64,${Buffer.from('export const speechRecognizer = { createEngine: (o) => globalThis.__w62Speech(o) };', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'@kit.ArkTS'", `data:text/javascript;base64,${Buffer.from("export const util = { generateRandomUUID: () => 'w62r3-' + (++globalThis.__w62R3Seq) };", 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'./NativeRecording'", `data:text/javascript;base64,${Buffer.from('export const requestRecordingMicrophone = (c) => globalThis.__w62Perm(c);', 'utf8').toString('base64')}`.replace(/^/, "'").replace(/$/, "'"))
    .replace("'../core/HubDictationWire'", JSON.stringify(wireDataUrl))
    .replace("'../core/HubDictationSession'", JSON.stringify(sessionDataUrl));
  const { NativeDictation } = await import(`data:text/javascript;base64,${Buffer.from(stripTypeScriptTypes(nativeSrc, { mode: 'transform' }), 'utf8').toString('base64')}`);

  // P2-1: Hub fails while input.start() is pending -> 65s timeout installed, never 315s
  {
    const origSetTimeout = globalThis.setTimeout;
    const timeouts = [];
    globalThis.setTimeout = (fn, ms, ...args) => {
      timeouts.push({ ms, fn });
      return origSetTimeout(fn, ms, ...args);
    };
    let releaseStart;
    globalThis.__w62StartGate = new Promise((res) => { releaseStart = res; });
    let run;
    try {
      const sock = createFakeHubSocket();
      run = new NativeDictation({
        listening: () => {}, preview: () => {}, completed: () => {}, failed: () => {}, cancelled: () => {}
      }, 'r3-p2-1', () => sock);
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      timeouts.length = 0;
      sock.emitText({ type: 'error', code: 'upstream_failed' });
      timeouts.length = 0;
      releaseStart();
      globalThis.__w62StartGate = null;
      await flush();
      assert.equal(timeouts.some((t) => t.ms === 315000), false, 'stale hubStarted must not install 315s deadline');
      assert.ok(timeouts.some((t) => t.ms === 65000), 'must install 65s device deadline after early Hub failure');
    } finally {
      run?.cancel();
      globalThis.__w62StartGate = null;
      globalThis.setTimeout = origSetTimeout;
    }
  }

  // P2-2: Hub interim followed by error or unexpected_done clears stale preview back to ''
  for (const kind of ['error', 'unexpected_done']) {
    const previews = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {}, preview: (t) => previews.push(t),
      completed: () => {}, failed: () => {}, cancelled: () => {}
    }, `r3-p2-2-${kind}`, () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    sock.emitText({ type: 'ready' });
    sock.emitText({ type: 'interim', text: 'stale hypothesis' });
    assert.deepEqual(previews, ['stale hypothesis']);
    if (kind === 'error') {
      sock.emitText({ type: 'error', code: 'upstream_failed' });
    } else {
      sock.emitText({ type: 'done' });
    }
    assert.deepEqual(previews, ['stale hypothesis', ''], `${kind} must clear invalidated Hub interim preview`);
    run.cancel();
  }

  // P2-3: confirmed Hub sentence survives listening watchdog (interim excluded)
  {
    const origSetTimeout = globalThis.setTimeout;
    const origClearTimeout = globalThis.clearTimeout;
    let deadlineCb = null;
    let fakeId = 80000;
    globalThis.setTimeout = (fn, ms, ...args) => {
      if (ms >= 1000 && ms <= 315000) {
        const id = ++fakeId;
        deadlineCb = { id, fn, ms };
        return id;
      }
      return origSetTimeout(fn, ms, ...args);
    };
    globalThis.clearTimeout = (id) => {
      if (deadlineCb && deadlineCb.id === id) { deadlineCb = null; return; }
      return origClearTimeout(id);
    };
    try {
      const events = [];
      const sock = createFakeHubSocket();
      const run = new NativeDictation({
        listening: () => {}, preview: () => {},
        completed: (t) => events.push(['complete', t]),
        failed: (k) => events.push(['error', k]),
        cancelled: () => {}
      }, 'r3-p2-3-confirmed', () => sock);
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      await flush();
      sock.emitText({ type: 'ready' });
      sock.emitText({ type: 'sentence', text: 'Confirmed sentence.' });
      sock.emitText({ type: 'interim', text: 'unstable tail' });
      sock.emitText({ type: 'error', code: 'upstream_failed' });
      assert.ok(deadlineCb && deadlineCb.ms <= 65000);
      const listeningWatchdog = deadlineCb.fn;
      deadlineCb = null;
      listeningWatchdog();
      // CoreSpeech stalls during graceful finish; safety deadline settles it
      assert.ok(deadlineCb && deadlineCb.ms === 7000);
      const finishSafety = deadlineCb.fn;
      deadlineCb = null;
      finishSafety();
      assert.deepEqual(events, [['complete', 'Confirmed sentence.']]);
    } finally {
      globalThis.setTimeout = origSetTimeout;
      globalThis.clearTimeout = origClearTimeout;
    }
  }

  // P2-3 negative: interim-only Hub failure still fails on listening watchdog (never completed)
  {
    const origSetTimeout = globalThis.setTimeout;
    const origClearTimeout = globalThis.clearTimeout;
    let deadlineCb = null;
    let fakeId = 90000;
    globalThis.setTimeout = (fn, ms, ...args) => {
      if (ms >= 1000 && ms <= 315000) {
        const id = ++fakeId;
        deadlineCb = { id, fn, ms };
        return id;
      }
      return origSetTimeout(fn, ms, ...args);
    };
    globalThis.clearTimeout = (id) => {
      if (deadlineCb && deadlineCb.id === id) { deadlineCb = null; return; }
      return origClearTimeout(id);
    };
    try {
      const events = [];
      const sock = createFakeHubSocket();
      const run = new NativeDictation({
        listening: () => {}, preview: () => {},
        completed: (t) => events.push(['complete', t]),
        failed: (k) => events.push(['error', k]),
        cancelled: () => {}
      }, 'r3-p2-3-interim', () => sock);
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      await flush();
      sock.emitText({ type: 'ready' });
      sock.emitText({ type: 'interim', text: 'unconfirmed only' });
      sock.emitText({ type: 'error', code: 'upstream_failed' });
      assert.ok(deadlineCb && deadlineCb.ms <= 65000);
      const listeningWatchdog = deadlineCb.fn;
      deadlineCb = null;
      listeningWatchdog();
      assert.deepEqual(events, [['error', 'phone_dictation_unavailable']]);
    } finally {
      globalThis.setTimeout = origSetTimeout;
      globalThis.clearTimeout = origClearTimeout;
    }
  }

  // P2-3 onError: confirmed Hub sentence survives CoreSpeech non-mic error after Hub failure
  {
    const events = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {}, preview: () => {},
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'r3-p2-3-onerror', () => sock);
    await run.start({});
    await waitFor(() => activeInput !== null && activeInput.emit !== null);
    await flush();
    sock.emitText({ type: 'ready' });
    sock.emitText({ type: 'sentence', text: 'Kept on error.' });
    sock.emitText({ type: 'error', code: 'upstream_failed' });
    activeEngine.listener.onError(activeEngine.session, 1002200001);
    assert.deepEqual(events, [['complete', 'Kept on error.']]);
  }
});

test('R4 regressions: synchronous Hub pushAudio reentrancy & writeAudio confirmed-sentence preservation', async () => {
  globalThis.__w62R4Seq = 0;
  let activeInput = null;
  let activeEngine = null;
  globalThis.__w62R4Audio = {
    AudioSamplingRate: { SAMPLE_RATE_16000: 16000 },
    AudioChannel: { CHANNEL_1: 1 },
    AudioSampleFormat: { SAMPLE_FORMAT_S16LE: 16 },
    AudioEncodingType: { ENCODING_TYPE_RAW: 0 },
    SourceType: { SOURCE_TYPE_MIC: 0 },
    createAudioCapturer: async () => {
      const inp = {
        released: 0, emit: null,
        async start() {},
        async release() { this.released += 1; },
        on(_, cb) { this.emit = cb; }, off() { this.emit = null; }
      };
      activeInput = inp;
      return inp;
    }
  };
  globalThis.__w62R4Perm = async () => {};
  globalThis.__w62R4Speech = async () => {
    const eng = {
      session: '', listener: null, shutdownCount: 0,
      setListener(l) { this.listener = l; },
      startListening(a) { this.session = a.sessionId; this.listener.onStart(this.session); },
      writeAudio() {}, finish() {}, cancel() {}, shutdown() { this.shutdownCount += 1; }
    };
    activeEngine = eng;
    return eng;
  };
  const r4AudioUrl = `data:text/javascript;base64,${Buffer.from('export const audio = globalThis.__w62R4Audio;', 'utf8').toString('base64')}`;
  const r4SpeechUrl = `data:text/javascript;base64,${Buffer.from('export const speechRecognizer = { createEngine: (o) => globalThis.__w62R4Speech(o) };', 'utf8').toString('base64')}`;
  const r4ArkTsUrl = `data:text/javascript;base64,${Buffer.from("export const util = { generateRandomUUID: () => 'w62r4-' + (++globalThis.__w62R4Seq) };", 'utf8').toString('base64')}`;
  const r4PermUrl = `data:text/javascript;base64,${Buffer.from('export const requestRecordingMicrophone = (c) => globalThis.__w62R4Perm(c);', 'utf8').toString('base64')}`;
  const nativeSrc = readFileSync(resolve(repoRoot, 'harmony/entry/src/main/ets/platform/NativeDictation.ets'), 'utf8')
    .replace("'@kit.AudioKit'", JSON.stringify(r4AudioUrl))
    .replace("'@kit.CoreSpeechKit'", JSON.stringify(r4SpeechUrl))
    .replace("'@kit.ArkTS'", JSON.stringify(r4ArkTsUrl))
    .replace("'./NativeRecording'", JSON.stringify(r4PermUrl))
    .replace("'../core/HubDictationWire'", JSON.stringify(wireDataUrl))
    .replace("'../core/HubDictationSession'", JSON.stringify(sessionDataUrl));
  const { NativeDictation } = await import(`data:text/javascript;base64,${Buffer.from(stripTypeScriptTypes(nativeSrc, { mode: 'transform' }), 'utf8').toString('base64')}`);

  // R3 P2-1: Hub binary write failure after early CoreSpeech completion must not throw on stale this.hubSession
  {
    const events = [];
    let failBinary = false;
    const baseSock = createFakeHubSocket();
    const sock = {
      connect: (t, c) => baseSock.connect(t, c),
      sendText: (p) => baseSock.sendText(p),
      sendBinary: (p) => (failBinary ? false : baseSock.sendBinary(p)),
      close: () => baseSock.close()
    };
    const run = new NativeDictation({
      listening: () => {}, preview: () => {},
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'r4-p2-1', () => sock);
    try {
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      await flush();
      baseSock.emitText({ type: 'ready' });
      activeEngine.listener.onResult(activeEngine.session, { result: 'device survived', isFinal: true });
      activeEngine.listener.onComplete(activeEngine.session);
      assert.equal(activeInput.released, 0, 'capturer must remain active while Hub is still working');
      failBinary = true;
      assert.doesNotThrow(() => activeInput.emit(new Uint8Array(3200).buffer));
      assert.deepEqual(events, [['complete', 'device survived']]);
      assert.equal(activeInput.released, 1);
    } finally {
      run.cancel();
    }
  }

  // R3 P2-2 positive: synchronous writeAudio throw preserves confirmed Hub sentence (excludes interim)
  {
    const events = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {}, preview: () => {},
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'r4-p2-2-pos', () => sock);
    try {
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      await flush();
      sock.emitText({ type: 'ready' });
      sock.emitText({ type: 'sentence', text: 'Confirmed sentence.' });
      sock.emitText({ type: 'interim', text: 'unstable tail' });
      sock.emitText({ type: 'error', code: 'upstream_failed' });
      activeEngine.writeAudio = () => { throw new Error('write failed'); };
      activeInput.emit(new Uint8Array(640).buffer);
      assert.deepEqual(events, [['complete', 'Confirmed sentence.']]);
    } finally {
      run.cancel();
    }
  }

  // R3 P2-2 negative: synchronous writeAudio throw with interim-only failed Hub emits failed (never completed)
  {
    const events = [];
    const sock = createFakeHubSocket();
    const run = new NativeDictation({
      listening: () => {}, preview: () => {},
      completed: (t) => events.push(['complete', t]),
      failed: (k) => events.push(['error', k]),
      cancelled: () => {}
    }, 'r4-p2-2-neg', () => sock);
    try {
      await run.start({});
      await waitFor(() => activeInput !== null && activeInput.emit !== null);
      await flush();
      sock.emitText({ type: 'ready' });
      sock.emitText({ type: 'interim', text: 'only interim' });
      sock.emitText({ type: 'error', code: 'upstream_failed' });
      activeEngine.writeAudio = () => { throw new Error('write failed'); };
      activeInput.emit(new Uint8Array(640).buffer);
      assert.deepEqual(events, [['error', 'phone_dictation_unavailable']]);
    } finally {
      run.cancel();
    }
  }
});
