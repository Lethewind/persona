import test from 'node:test';
import assert from 'node:assert/strict';
import { setImmediate as flush } from 'node:timers/promises';
import {
  AudioInterruptionGuard, AudioRouteCoordinator, MeetingFeedSpeakState, VoiceBargeInController
} from '../entry/src/main/ets/core/VoiceAudioResilience.ts';
import { audioHarness, native, waitFor, makeClient } from './support/device-runtime.mjs';

const { MeetingHubAudio } = await import('../entry/src/main/ets/models/MeetingHubAudio.ets');
const { VoiceAudioBridge } = await import('../entry/src/main/ets/platform/device/VoiceAudioBridge.ets');
const { DeviceFeatures } = await import('../entry/src/main/ets/models/DeviceFeatures.ets');
const { audio } = await import('@kit.AudioKit');

function frame(frameMs = 20, rmsLevel = 0.2, playbackRmsLevel = 0.4) {
  return { rmsLevel, playbackRmsLevel, frameMs, speechDetected: rmsLevel > 0 };
}

function playing(route = 'wired_headset', aec = false) {
  const voice = new VoiceBargeInController();
  voice.setRoute(route, aec);
  voice.beginTurn();
  return voice;
}

test('duck immediately, count only voiced time, cut once and fence the previous turn', () => {
  const voice = playing();
  const first = voice.generation;
  assert.equal(voice.evaluate(frame(60)), 'none');
  assert.equal(voice.phase, 'ducking');
  assert.equal(voice.targetGain, 0.15);
  assert.equal(voice.evaluate(frame(60, 0)), 'none');
  assert.equal(voice.evaluate(frame(59)), 'none');
  assert.equal(voice.evaluate(frame(1)), 'interrupt_playback');
  assert.equal(voice.phase, 'barged_in');
  assert.equal(voice.targetGain, 0);
  assert.equal(voice.evaluate(frame(200)), 'none');
  voice.setMuted(true);
  voice.setMuted(false);
  assert.equal(voice.evaluate(frame(200)), 'none');
  voice.beginTurn();
  assert.equal(voice.targetGain, 1);
  assert.equal(voice.evaluate(frame(120), first), 'none');
  assert.equal(voice.evaluate(frame(120)), 'interrupt_playback');
  voice.setPlayback(false);
  assert.equal(voice.evaluate(frame(120)), 'none');
  assert.equal(voice.targetGain, 1);
});

test('short cough releases; mute, route change and silence invalidate partial confirmation', () => {
  const voice = playing();
  voice.evaluate(frame(100));
  voice.evaluate({ ...frame(61), speechDetected: false });
  assert.equal(voice.phase, 'full');
  assert.equal(voice.targetGain, 1);
  assert.equal(voice.evaluate(frame(80)), 'none');
  voice.setMuted(true);
  assert.equal(voice.targetGain, 1);
  assert.equal(voice.evaluate(frame(500)), 'none');
  voice.setMuted(false);
  assert.equal(voice.evaluate(frame(80)), 'none');
  voice.setRoute('bluetooth_sco', false);
  assert.equal(voice.evaluate(frame(80)), 'none');
  assert.equal(voice.evaluate(frame(Infinity)), 'none');
  assert.equal(voice.evaluate(frame(40)), 'interrupt_playback');
});

test('speaker echo cannot trigger a cut; verified AEC or an isolated output relaxes the margin', () => {
  for (const route of ['speaker', 'earpiece', 'bluetooth_a2dp']) {
    const voice = playing(route);
    assert.equal(voice.evaluate(frame(240, 0.45, 0.4)), 'none');
    assert.equal(voice.phase, 'full');
    assert.equal(voice.evaluate(frame(120, 0.8, 0.4)), 'interrupt_playback');
    assert.equal(playing(route, true).evaluate(frame(120)), 'interrupt_playback');
  }
  for (const route of ['bluetooth_sco', 'wired_headset', 'usb_headset']) {
    assert.equal(playing(route).evaluate(frame(120)), 'interrupt_playback');
  }
  assert.equal(playing('unknown').evaluate(frame(200, 1, 0)), 'none');
});

test('coalesce route bounce and reject superseded or already completed operations', () => {
  const routes = new AudioRouteCoordinator();
  routes.reset('speaker', 'unknown');
  routes.observe('bluetooth_sco', 'bluetooth_sco', 0);
  assert.equal(routes.takeDue(149), undefined);
  routes.observe('speaker', 'unknown', 149);
  assert.equal(routes.takeDue(300), undefined);
  routes.observe('bluetooth_a2dp', 'unknown', 305);
  routes.observe('bluetooth_sco', 'bluetooth_sco', 340);
  assert.equal(routes.takeDue(489), undefined);
  const sco = routes.takeDue(490);
  assert.equal(sco.deviceRate, 16000);
  assert.ok(sco.rebuildCapture && sco.rebuildRender && !sco.enforceAec);
  assert.equal(routes.takeDue(500), undefined);
  routes.observe('earpiece', 'unknown', 501);
  assert.equal(routes.complete(sco.generation), false);
  assert.equal(routes.output, 'speaker');
  const ear = routes.takeDue(651);
  assert.ok(ear.enforceAec && ear.rebuildCapture && ear.rebuildRender);
  assert.equal(ear.deviceRate, 48000);
  assert.equal(routes.complete(ear.generation), true);
  assert.equal(routes.complete(ear.generation), false);
  assert.equal(routes.output, 'earpiece');
});

test('returning to the original route still repairs a superseded in-flight rebuild', () => {
  const routes = new AudioRouteCoordinator();
  routes.reset('speaker', 'unknown');
  routes.observe('bluetooth_sco', 'bluetooth_sco', 0);
  const old = routes.takeDue(150);
  routes.observe('wired_headset', 'wired_headset', 160);
  routes.observe('speaker', 'unknown', 170);
  assert.equal(routes.complete(old.generation), false);
  const repair = routes.takeDue(320);
  assert.ok(repair.rebuildCapture && repair.rebuildRender);
  assert.ok(routes.complete(repair.generation));
});

test('headsets relax AEC, built-in outputs restore it; input-only changes leave rendering alone', () => {
  const routes = new AudioRouteCoordinator();
  for (const route of ['wired_headset', 'usb_headset', 'bluetooth_sco', 'bluetooth_a2dp', 'speaker', 'earpiece']) {
    routes.observe(route, route, 0);
    const plan = routes.takeDue(150);
    assert.equal(plan.enforceAec, ['speaker', 'earpiece', 'bluetooth_a2dp'].includes(route));
    assert.ok(plan.rebuildCapture && plan.rebuildRender);
    assert.ok(routes.complete(plan.generation));
  }
  routes.observe('earpiece', 'usb_headset', 5);
  const mic = routes.takeDue(155);
  assert.ok(mic.rebuildCapture && !mic.rebuildRender);
  routes.reset();
  assert.equal(routes.complete(mic.generation), false);
});

test('shared duck keeps capture live; repeated cellular pauses preserve the original snapshot', () => {
  const guard = new AudioInterruptionGuard();
  guard.start(true, true, false);
  guard.handle('duck', 'share');
  assert.ok(guard.capturing && guard.ducked);
  assert.equal(guard.gain, 0.2);
  guard.handle('unduck', 'force');
  assert.equal(guard.gain, 1);
  guard.handle('pause', 'force');
  guard.handle('pause', 'share');
  assert.ok(guard.interrupted && guard.wasCapturing && guard.wasPlaying);
  assert.ok(!guard.capturing && !guard.playing && !guard.stopped);
  assert.ok(guard.handle('resume', 'share'));
  assert.ok(guard.capturing && guard.playing);
  assert.equal(guard.handle('resume', 'share'), false);
  guard.start(false, true, true);
  guard.handle('pause', 'force');
  assert.equal(guard.userMutedBeforeInterrupt, true);
  guard.handle('resume', 'share');
  assert.ok(guard.muted && !guard.capturing && guard.playing);
});

test('duck requests are released only by their owning stream', () => {
  const guard = new AudioInterruptionGuard();
  guard.start(true, true, false);
  const hint = (kind, source) => guard.handle(kind, 'share', guard.generation, source);
  hint('duck', 'input');
  hint('duck', 'output');
  hint('unduck', 'input');
  assert.equal(guard.gain, 0.2);
  hint('unduck', 'output');
  assert.equal(guard.gain, 1);
});

test('both streams must regain focus, and unmuting cannot override a pending interruption', () => {
  const guard = new AudioInterruptionGuard();
  guard.start(true, true, false);
  const interrupt = (hint, source) => guard.handle(hint, 'share', guard.generation, source);
  interrupt('pause', 'input');
  interrupt('pause', 'output');
  interrupt('resume', 'output');
  assert.ok(guard.interrupted && !guard.capturing);
  guard.setMuted(true);
  guard.setMuted(false);
  assert.equal(guard.capturing, false);
  guard.setMuted(true);
  interrupt('resume', 'input');
  assert.ok(!guard.capturing && !guard.playing);
  guard.setMuted(false);
  assert.ok(guard.capturing && guard.playing);
});

test('mute during pause, user hangup, system stop and a stale grant all veto automatic resume', () => {
  for (const veto of ['mute', 'hangup', 'stop']) {
    const guard = new AudioInterruptionGuard();
    guard.start(true, true, false);
    const old = guard.generation;
    guard.handle('pause', 'force');
    if (veto === 'mute') guard.setMuted(true);
    if (veto === 'hangup') guard.end();
    if (veto === 'stop') guard.handle('stop', 'force');
    assert.equal(guard.handle('resume', 'share', old), false);
    assert.equal(guard.handle('resume', 'share'), false);
    assert.ok(!guard.capturing && !guard.playing);
    assert.ok(veto === 'mute' ? guard.muted : guard.stopped);
    guard.start(true, true, false);
    guard.handle('pause', 'force');
    assert.equal(guard.handle('resume', 'share', old), false);
    assert.ok(guard.interrupted);
  }
});

test('#38365: replaced speaking, refused and silent feeds; same-feed attach; late events', () => {
  for (const state of ['speaking', 'refused', 'silent']) {
    const feed = new MeetingFeedSpeakState();
    feed.attachFeed(1);
    feed.setSpeakState(1, state === 'speaking', state === 'refused' ? 'realtime_refused' : '');
    feed.setCaption(1, 'old caption');
    feed.setLatestLine(1, 'old line');
    assert.equal(feed.attachFeed(1).shouldEmitRoomCleared, false);
    assert.equal(feed.caption, state === 'refused' ? '' : 'old caption');
    assert.equal(feed.latestLine, 'old line');
    assert.equal(feed.fallbackActive, state === 'refused');
    assert.equal(feed.attachFeed(2).shouldEmitRoomCleared, state !== 'silent');
    assert.ok(!feed.fallbackActive && !feed.canSpeak);
    assert.deepEqual([feed.caption, feed.latestLine, feed.speakRefusalReason], ['', '', '']);
    feed.setCaption(2, 'new');
    feed.setLatestLine(2, 'new line');
    feed.setSpeakState(2, true, '');
    feed.setSpeakState(1, false, 'realtime_refused');
    feed.setCaption(1, 'late');
    feed.setLatestLine(1, 'late');
    assert.equal(feed.detachFeed(1).shouldEmitRoomCleared, false);
    assert.deepEqual([feed.activeFeedId, feed.caption, feed.latestLine, feed.canSpeak], [2, 'new', 'new line', true]);
    assert.equal(feed.detachFeed(2).shouldEmitRoomCleared, true);
    assert.equal(feed.detachFeed(2).shouldEmitRoomCleared, false);
    feed.setSpeakState(2, true, '');
    assert.equal(feed.canSpeak, false);
  }
});

async function meeting(t, live) {
  const hub = new MeetingHubAudio();
  t.after(() => hub.clear());
  const pipes = [];
  hub.begin({
    current: () => true, network: () => 'wifi:test', authorize: async () => true,
    timeline: () => ({}), live,
    pipe: () => ({
      async connect(message, state) {
        pipes.push({ emit: data => message(JSON.stringify(data)), close: () => state('closed') });
        state('ready');
      }, send: () => true, close() {}
    })
  }, 'participant');
  hub.effective({ transcription: 'hub' });
  await flush();
  return { hub, pipes };
}

test('a poll entirely between feeds leaves unretained lines for the replacement', async t => {
  const cursors = [];
  const { hub, pipes } = await meeting(t, async from => {
    cursors.push(from);
    return { lines: [{ n: 1, text: 'backfilled' }] };
  });
  pipes[0].emit({ type: 'ready', from: 0, next: 0 });
  pipes[0].emit({ type: 'line', n: 0, text: 'first' });
  hub.dropSocket();
  await hub.readLive();
  assert.deepEqual([hub.liveNext, hub.latestLine, pipes.length], [1, '', 1]);
  hub.recheck();
  await flush();
  pipes[1].emit({ type: 'ready', from: 0, next: 2 });
  await flush();
  assert.deepEqual(cursors, [1, 1]);
  assert.deepEqual([hub.liveNext, hub.latestLine], [2, 'backfilled']);
});

test('metadata-only ready, room and live responses preserve explicit speak state', async t => {
  const responses = [{ room: { count: 2 } }, {}, { room: { can_speak: true } }];
  const { hub, pipes } = await meeting(t, async () => responses.shift());
  const emit = pipes[0].emit;
  emit({ type: 'room', room: { speak_unavailable: 'realtime_refused' } });
  const revision = hub.roomRevision;
  emit({ type: 'ready', from: 0, next: 0 });
  emit({ type: 'room', room: { count: 1 } });
  await hub.readLive();
  await hub.readLive();
  assert.ok(hub.fallbackActive && !hub.canSpeak);
  assert.equal(hub.speakRefusalReason, 'realtime_refused');
  assert.equal(hub.roomRevision, revision);
  await hub.readLive();
  emit({ type: 'room' });
  assert.ok(hub.canSpeak && !hub.fallbackActive);
  assert.equal(hub.roomRevision, revision + 1);
  emit({ type: 'room', room: { count: 3 }, speak_unavailable: 'realtime_refused' });
  assert.ok(hub.fallbackActive && !hub.canSpeak);
});

test('a repeated socket refusal supersedes an older live poll without dropping its lines', async t => {
  const live = Promise.withResolvers();
  const { hub, pipes } = await meeting(t, () => live.promise);
  const emit = pipes[0].emit;
  emit({ type: 'ready', from: 0, next: 0, can_speak: false, speak_unavailable: 'realtime_refused' });
  assert.ok(hub.fallbackActive);
  const poll = hub.readLive();
  emit({ type: 'room', room: { count: 2 }, speak_unavailable: 'realtime_refused' });
  live.resolve({ can_speak: true, lines: [{ n: 0, text: 'backfilled' }] });
  await poll;
  assert.equal(hub.latestLine, 'backfilled');
  assert.deepEqual([hub.canSpeak, hub.speakRefusalReason, hub.fallbackActive], [false, 'realtime_refused', true]);
});

test('room speak fields independently prefer nested values and fall back to the envelope', async t => {
  const { hub, pipes } = await meeting(t, async () => ({}));
  const emit = pipes[0].emit;
  emit({ type: 'room', room: { can_speak: false }, speak_unavailable: 'realtime_refused' });
  assert.deepEqual([hub.canSpeak, hub.speakRefusalReason, hub.fallbackActive], [false, 'realtime_refused', true]);
  emit({ type: 'room', can_speak: true, room: { speak_unavailable: '' } });
  assert.deepEqual([hub.canSpeak, hub.speakRefusalReason, hub.fallbackActive], [true, '', false]);
  emit({ type: 'room', can_speak: true, speak_unavailable: 'realtime_refused',
    room: { can_speak: false, speak_unavailable: '' } });
  assert.deepEqual([hub.canSpeak, hub.speakRefusalReason, hub.fallbackActive], [false, '', false]);
});

test('socket replacement retires stale close, caption, refusal and pending HTTP finalization', async t => {
  const old = Promise.withResolvers();
  const backfill = Promise.withResolvers();
  const requests = [old, backfill];
  const { hub, pipes } = await meeting(t, () => requests.shift().promise);
  let clears = 0;
  hub.onRoomCleared = () => clears++;
  pipes[0].emit({ type: 'ready', from: 0, next: 1, can_speak: true });
  pipes[0].emit({ type: 'interim', text: 'first' });
  assert.ok(hub.canSpeak && hub.caption === 'first');
  hub.recheck();
  assert.deepEqual([hub.caption, hub.latestLine, hub.canSpeak, clears], ['', '', false, 1]);
  await flush();
  pipes[1].emit({ type: 'ready', from: 0, next: 0 });
  pipes[1].emit({ type: 'line', text: 'current', n: 0 });
  pipes[1].emit({ type: 'interim', text: 'second' });
  pipes[0].emit({ type: 'room', can_speak: true });
  pipes[0].emit({ type: 'interim', text: 'obsolete' });
  pipes[0].close();
  old.resolve({ can_speak: true, transcription: { state: 'final' }, lines: [{ n: 1, text: 'stale' }] });
  await flush();
  assert.deepEqual([hub.phase, hub.caption, hub.latestLine, hub.liveNext], ['live', 'second', 'current', 1]);
  pipes[1].emit({ type: 'line', text: 'missing predecessor', n: 2 });
  pipes[1].emit({ type: 'room', speak_unavailable: 'realtime_refused' });
  backfill.resolve({ can_speak: true, lines: [{ n: 1, text: 'filled' }] });
  await flush();
  assert.equal(hub.latestLine, 'filled');
  assert.equal(hub.caption, '');
  assert.ok(hub.usePhoneLines('participant') && !hub.showCaption());
  assert.equal(hub.speakRefusalReason, 'realtime_refused');
  assert.equal(hub.canSpeak, false);
  pipes[1].close();
  assert.deepEqual([hub.caption, hub.latestLine, hub.speakRefusalReason, clears], ['', '', '', 2]);
});

// Exercise the actual bridge against the same native ports as Wave 62, without microphone permission.
function installAudioEvents(t, configure) {
  audio.DeviceType = { SPEAKER: 2, WIRED_HEADSET: 3, BLUETOOTH_SCO: 7 };
  audio.InterruptHint = { INTERRUPT_HINT_RESUME: 1, INTERRUPT_HINT_PAUSE: 2, INTERRUPT_HINT_STOP: 3,
    INTERRUPT_HINT_DUCK: 4, INTERRUPT_HINT_UNDUCK: 5 };
  audio.InterruptForceType = { INTERRUPT_FORCE: 0, INTERRUPT_SHARE: 1 };
  for (const method of ['createAudioRenderer', 'createAudioCapturer']) {
    const create = audio[method].bind(audio);
    t.mock.method(audio, method, async options => {
      const port = await create(options);
      const { on, off } = port;
      port.events = new Map();
      port.on = (name, fn) => { port.events.set(name, fn); on(name, fn); };
      port.off = (name, fn) => { off(name, fn ?? port.events.get(name)); port.events.delete(name); };
      port.pause = async () => { port.state = 'paused'; };
      port.getCurrentOutputDevicesSync = () => [{ deviceType: 2 }];
      configure?.(port, method);
      return port;
    });
  }
}

function pcm(samples, amplitude) { return new Int16Array(samples).fill(amplitude).buffer; }

test('a quieter playback passage retains its own echo tail after an older peak fades', () => {
  const voice = playing('speaker');
  voice.recordPlayback(0.4, 20);
  for (let ms = 0; ms < 200; ms += 20) voice.recordPlayback(0.25, 20);
  for (let ms = 0; ms < 140; ms += 20) {
    voice.recordPlayback(0, 20);
    assert.equal(voice.evaluate(frame(20, 0.25, 0)), 'none');
    assert.equal(voice.phase, 'full');
  }
});

test('silent writes retain delayed speaker echo without blocking louder speech', async t => {
  native.reset();
  installAudioEvents(t);
  const bridge = new VoiceAudioBridge();
  t.after(() => bridge.stop());
  await bridge.start(16000, 24000, () => {});
  const output = audioHarness.renderers[0];
  bridge.beginTurn();
  bridge.enqueue(pcm(480, 12000));
  output.drain(960);
  for (let ms = 0; ms < 140; ms += 20) {
    assert.ok(output.drain(960).data.every(byte => !byte));
    assert.equal(bridge.evaluateCapture(true, 0.36, 20, true), false);
    assert.equal(bridge.barge.phase, 'full');
  }
  assert.equal(bridge.evaluateCapture(true, 0.8, 20, true), false);
  assert.equal(bridge.barge.phase, 'ducking');
  assert.equal(bridge.evaluateCapture(true, 0.8, 100, true), true);
  bridge.beginTurn();
  output.drain(14400);
  assert.equal(bridge.evaluateCapture(true, 0.1, 120, true), true, 'the tail expires');
});

test('hangup detaches immediately but waits for native start before releasing either stream', async t => {
  native.reset();
  const gate = Promise.withResolvers();
  const calls = [];
  installAudioEvents(t, (port, method) => {
    port.release = async () => calls.push(method);
    if (method === 'createAudioCapturer') port.start = async () => {
      calls.push('starting');
      await gate.promise;
      port.state = 'running';
      calls.push('started');
    };
  });
  const bridge = new VoiceAudioBridge();
  const starting = bridge.start(16000, 24000, () => assert.fail('late capture'));
  await waitFor(() => calls.length);
  const input = audioHarness.capturers[0], output = audioHarness.renderers[0];
  const read = input.readSnapshot();
  const stopping = bridge.stop(false);
  assert.equal(input.events.size + output.events.size, 0);
  read(pcm(320, 1000));
  await flush();
  assert.deepEqual(calls, ['starting']);
  gate.resolve();
  await Promise.all([starting, stopping]);
  assert.deepEqual(calls, ['starting', 'started', 'createAudioCapturer', 'createAudioRenderer']);
  assert.equal(input.state, 'stopped');
});

test('route events during native startup do not leave a superseded timer', async t => {
  native.reset();
  installAudioEvents(t, (port, method) => {
    if (method === 'createAudioRenderer') port.start = async () => {
      port.events.get('outputDeviceChangeWithInfo')({ devices: [{ deviceType: 7 }] });
      port.state = 'running';
    };
  });
  const bridge = new VoiceAudioBridge();
  t.after(() => bridge.stop());
  await bridge.start(16000, 24000, () => {});
  assert.equal(bridge.routes.output, 'speaker');
  assert.equal(bridge.routeTimer, -1);
});

test('replacement starts recover a grant lost in the gap, but not mute, stop or hangup', async t => {
  native.reset();
  installAudioEvents(t);
  for (const veto of ['none', 'mute', 'stop', 'end']) {
    const bridge = new VoiceAudioBridge();
    t.after(() => bridge.stop());
    let held, sent = 0;
    bridge.setHoldListener(value => { held = value; });
    const start = () => bridge.start(16000, 24000, () => sent++);
    await start();
    const old = audioHarness.renderers.at(-1).events.get('audioInterrupt');
    old({ hintType: 2, forceType: 0 });
    if (veto === 'stop') old({ hintType: 3, forceType: 0 });
    await bridge.stop(true);
    if (veto === 'mute') bridge.setMuted(true);
    if (veto === 'end') await bridge.stop(false);
    old({ hintType: 1, forceType: 1 }); // No grant will be replayed to the new handles.
    if (veto === 'end' || veto === 'stop') {
      const before = audioHarness.rendererCalls;
      await assert.rejects(start(), /voice_audio_unavailable/);
      assert.equal(audioHarness.rendererCalls, before);
      continue;
    }
    await start();
    const input = audioHarness.capturers.at(-1), output = audioHarness.renderers.at(-1);
    if (veto === 'mute') {
      input.emitRead(pcm(320, 1000));
      assert.deepEqual([held, input.state, output.state, sent], [true, 'stopped', 'stopped', 0]);
      bridge.setMuted(false);
      await flush();
    }
    input.emitRead(pcm(320, 1000));
    assert.deepEqual([held, input.state, output.state, sent], [false, 'running', 'running', 1]);
    await bridge.stop();
  }
});

test('a listener muted before focus loss hears replacement playback without restarting capture', async t => {
  native.reset();
  installAudioEvents(t);
  const bridge = new VoiceAudioBridge();
  t.after(() => bridge.stop());
  let held, sent = 0;
  bridge.setHoldListener(value => { held = value; });
  const start = () => bridge.start(16000, 24000, () => sent++);
  await start();
  bridge.setMuted(true);
  audioHarness.renderers[0].events.get('audioInterrupt')({ hintType: 2, forceType: 0 });
  assert.equal(held, true);
  await bridge.stop(true);
  await start();
  const input = audioHarness.capturers[1], output = audioHarness.renderers[1];
  assert.deepEqual([held, output.state, input.state], [false, 'running', 'stopped']);
  bridge.enqueue(pcm(480, 5000));
  assert.equal(new Int16Array(output.drain(960).data.buffer)[0], 5000);
  input.emitRead(pcm(320, 1000));
  assert.equal(sent, 0);
  bridge.setMuted(false);
  await flush();
  assert.equal(input.state, 'running');
  input.emitRead(pcm(320, 1000));
  assert.equal(sent, 1);
});

test('a fresh pause during reconnect needs a fresh grant; stop cancels route recovery', async t => {
  native.reset();
  installAudioEvents(t, (port, method) => {
    if (method !== 'createAudioRenderer' || audioHarness.rendererCalls !== 2) return;
    const start = port.start;
    port.start = async () => {
      port.start = start;
      await port.start();
      port.events.get('audioInterrupt')({ hintType: 2, forceType: 0 });
    };
  });
  const bridge = new VoiceAudioBridge();
  t.after(() => bridge.stop());
  let sent = 0;
  const start = () => bridge.start(16000, 24000, () => sent++);
  await start();
  const old = audioHarness.renderers[0].events.get('audioInterrupt');
  old({ hintType: 2, forceType: 0 });
  await flush();
  await bridge.stop(true);
  await start();
  const input = audioHarness.capturers[1], output = audioHarness.renderers[1];
  old({ hintType: 1, forceType: 1 });
  input.emitRead(pcm(320, 1000));
  assert.equal(sent, 0);
  assert.equal(input.state, 'stopped');
  const focus = output.events.get('audioInterrupt');
  focus({ hintType: 1, forceType: 1 });
  await flush();
  input.emitRead(pcm(320, 1000));
  assert.equal(sent, 1);
  bridge.enqueue(pcm(12000, 5000));
  focus({ hintType: 4, forceType: 1 });
  assert.equal(new Int16Array(output.drain(2400).data.buffer).at(-1), 1000);
  input.emitRead(pcm(320, 1000));
  assert.equal(sent, 2);
  focus({ hintType: 5, forceType: 1 });
  assert.equal(new Int16Array(output.drain(2400).data.buffer).at(-1), 5000);
  output.events.get('outputDeviceChangeWithInfo')({ devices: [{ deviceType: 7 }] });
  focus({ hintType: 3, forceType: 0 });
  focus({ hintType: 1, forceType: 1 });
  await waitFor(() => bridge.routeTimer === -1);
  await flush();
  input.emitRead(pcm(320, 1000));
  assert.equal(sent, 2);
  assert.equal(input.state, 'stopped');
  assert.equal(output.state, 'stopped');
});

test('live PCM ramps down/up, cuts through the existing protocol, and cleans up native events', async t => {
  native.reset();
  installAudioEvents(t);
  const { model, state } = makeClient();
  const device = new DeviceFeatures();
  t.after(() => device.background());
  device.bind(model, {}, () => {});
  await device.sync();
  await device.refreshVoice();
  const disappear = device.attachVoiceAudioHost();
  await device.startVoice();
  const stream = state.transport.streams.at(-1);
  const start = stream.sent.find(s => s.type === 'start');
  stream.emitText({ type: 'ready', target: start.target, protocol: 2, input_rate: 16000, output_rate: 24000, features: [] });
  await waitFor(() => audioHarness.renderers[0]?.events.has('audioInterrupt'));
  const input = audioHarness.capturers[0], output = audioHarness.renderers[0];
  const play = () => new Int16Array(output.drain(2400).data.buffer).at(-1);
  stream.emitText({ type: 'reply', state: 'start' });
  stream.emitBinary(pcm(24000, 10000));
  assert.equal(play(), 10000);
  input.emitRead(pcm(1920, 10200)); // Speaker leakage, not a user interruption.
  assert.equal(play(), 10000);
  output.events.get('outputDeviceChangeWithInfo')({ devices: [{ deviceType: 3 }] });
  await waitFor(() => device.voiceAudio.routes.output === 'wired_headset');
  input.emitRead(pcm(320, 5000));
  assert.equal(play(), 1500);
  input.emitRead(pcm(1280, 0));
  assert.equal(play(), 10000);
  input.emitRead(pcm(1920, 5000));
  input.emitRead(pcm(1920, 5000));
  assert.equal(stream.sent.filter(s => s.type === 'interrupt').length, 1);
  assert.equal(play(), 0);
  const interrupt = output.events.get('audioInterrupt');
  interrupt({ hintType: 2, forceType: 0 });
  await flush();
  assert.ok(device.voiceActive && device.voiceHeld);
  const captureFocus = input.events.get('audioInterrupt');
  captureFocus({ hintType: 2, forceType: 0 });
  const sent = stream.binarySent.length;
  input.emitRead(pcm(320, 5000));
  assert.equal(stream.binarySent.length, sent);
  interrupt({ hintType: 1, forceType: 1 });
  await flush();
  assert.ok(device.voiceHeld && input.state === 'stopped');
  captureFocus({ hintType: 1, forceType: 1 });
  await flush();
  assert.ok(!device.voiceHeld && input.state === 'running');
  interrupt({ hintType: 2, forceType: 0 });
  device.setVoiceMuted(true);
  await flush();
  interrupt({ hintType: 1, forceType: 1 });
  await flush();
  assert.ok(device.voiceHeld && device.voiceMuted && input.state === 'stopped');
  device.setVoiceMuted(false);
  await flush();
  assert.ok(!device.voiceHeld && input.state === 'running');
  disappear();
  interrupt({ hintType: 3, forceType: 0 });
  assert.equal(device.voiceHeld, false);
  const late = input.events.get('audioInterrupt');
  await device.endVoice();
  late({ hintType: 1, forceType: 1 });
  assert.equal(input.events.size + output.events.size, 0);
  assert.ok(input.released && output.released && !device.voiceActive);
});
