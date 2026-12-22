import { audio } from '@kit.AudioKit';
import { computePcm16RawRms } from '../../core/VoiceBargeIn';
import { AudioInterruptionGuard, AudioRouteCoordinator, VoiceBargeInController } from '../../core/VoiceAudioResilience';
import type { AudioFocusSource, AudioInterruptHint, AudioRouteKind, AudioRoutePlan } from '../../core/VoiceAudioResilience';

function routeKind(devices: audio.AudioDeviceDescriptors): AudioRouteKind {
  switch (devices[0]?.deviceType) {
    case audio.DeviceType.SPEAKER: return 'speaker';
    case audio.DeviceType.EARPIECE: return 'earpiece';
    case audio.DeviceType.WIRED_HEADPHONES:
    case audio.DeviceType.WIRED_HEADSET: return 'wired_headset';
    case audio.DeviceType.USB_HEADSET: return 'usb_headset';
    case audio.DeviceType.BLUETOOTH_SCO: return 'bluetooth_sco';
    case audio.DeviceType.BLUETOOTH_A2DP: return 'bluetooth_a2dp';
    default: return 'unknown';
  }
}

function interruptHint(hint: audio.InterruptHint): AudioInterruptHint | undefined {
  switch (hint) {
    case audio.InterruptHint.INTERRUPT_HINT_PAUSE: return 'pause';
    case audio.InterruptHint.INTERRUPT_HINT_RESUME: return 'resume';
    case audio.InterruptHint.INTERRUPT_HINT_DUCK: return 'duck';
    case audio.InterruptHint.INTERRUPT_HINT_UNDUCK: return 'unduck';
    case audio.InterruptHint.INTERRUPT_HINT_STOP: return 'stop';
    default: return undefined;
  }
}

const PLAYBACK_BUFFER_SECONDS: number = 3;
const DEFAULT_OUTPUT_RATE: number = 24000;

/** PCM16 mono capture and playback for the voice extension with live input/output level metering. */
export class VoiceAudioBridge {
  private capturer: audio.AudioCapturer | undefined;
  private renderer: audio.AudioRenderer | undefined;
  private readListener: ((data: ArrayBuffer) => void) | undefined;
  private writeListener: audio.AudioRendererWriteDataCallback | undefined;
  private sender: ((payload: ArrayBuffer) => void) | undefined;
  private levelListener: ((inputLevel: number, outputLevel: number) => void) | undefined;
  private captureMeterListener: ((rawRms: number, durationMs: number) => void) | undefined;
  private inputLevel: number = 0;
  private outputLevel: number = 0;
  private lastLevelAt: number = 0;
  private inputSampleRate: number = 16000;
  private plannedEchoCancelOverrideForTest: boolean | undefined = undefined;
  private activeEchoCancelOverrideForTest: boolean | undefined = undefined;
  private echoCancelled: boolean = false;
  private muted: boolean = false;
  private generation: number = 0;
  private readonly barge: VoiceBargeInController = new VoiceBargeInController();
  private readonly routes: AudioRouteCoordinator = new AudioRouteCoordinator();
  private readonly focus: AudioInterruptionGuard = new AudioInterruptionGuard();
  private holdListener: ((held: boolean, stopped: boolean) => void) | undefined;
  private unlisten: (() => void) | undefined;
  private hostGeneration: number = 0;
  private routeTimer: number = -1;
  private observedInput: AudioRouteKind = 'unknown';
  private observedOutput: AudioRouteKind = 'unknown';
  private operations: Promise<void> = Promise.resolve();
  private outputRate: number = DEFAULT_OUTPUT_RATE;
  private gain: number = 1;
  private renderRms: number = 0;
  private playback: Uint8Array[] = [];
  private playbackOffset: number = 0;
  private playbackBytes: number = 0;
  private maxPlaybackBytes: number = DEFAULT_OUTPUT_RATE * 2 * PLAYBACK_BUFFER_SECONDS;

  setHoldListener(listener: ((held: boolean, stopped: boolean) => void) | undefined): void {
    this.holdListener = listener;
  }

  // aboutToDisappear() keeps stream-only monitoring active for background calls.
  // releaseAudio() removes the listeners when the streams themselves are retired.
  attachHost(): () => void {
    const owner = ++this.hostGeneration;
    this.listen();
    // A route change while the app was suspended may not be replayed to a new listener.
    if (this.renderer && this.capturer) {
      try {
        this.observeRoute(routeKind(this.renderer.getCurrentOutputDevicesSync()),
          routeKind(this.capturer.getCurrentInputDevices()));
      } catch (_) { }
    }
    return (): void => {
      if (owner !== this.hostGeneration) return;
      this.hostGeneration++;
      this.listen();
    };
  }

  private listen(): void {
    this.unlisten?.();
    this.unlisten = undefined;
    const input = this.capturer, output = this.renderer;
    if (!input || !output) return;
    let live = true;
    const serial = this.focus.generation;
    const interrupt = (event: audio.InterruptEvent, source: AudioFocusSource): void => {
      if (!live) return;
      const hint = interruptHint(event.hintType);
      const forced = event.forceType === audio.InterruptForceType.INTERRUPT_FORCE;
      if (!hint || !this.focus.handle(hint, forced ? 'force' : 'share', serial, source)) return;
      if (hint === 'duck' || hint === 'unduck') return;
      if (!this.focus.playing) {
        this.barge.setPlayback(false);
        this.inputLevel = 0;
        this.outputLevel = 0;
        if (this.focus.stopped) this.clear();
      }
      this.holdListener?.(!this.focus.playing, this.focus.stopped);
      this.reconcile();
    };
    const outputInterrupt = (event: audio.InterruptEvent): void => interrupt(event, 'output');
    const inputInterrupt = (event: audio.InterruptEvent): void => interrupt(event, 'input');
    const outputChanged = (info: audio.AudioStreamDeviceChangeInfo): void => {
      if (live) this.observeRoute(routeKind(info.devices), this.observedInput);
    };
    const inputChanged = (devices: audio.AudioDeviceDescriptors): void => {
      if (live) this.observeRoute(this.observedOutput, routeKind(devices));
    };
    try { output.on('audioInterrupt', outputInterrupt); } catch (_) { }
    try { input.on('audioInterrupt', inputInterrupt); } catch (_) { }
    try { output.on('outputDeviceChangeWithInfo', outputChanged); } catch (_) { }
    try { input.on('inputDeviceChange', inputChanged); } catch (_) { }
    this.unlisten = (): void => {
      live = false;
      try { output.off('audioInterrupt', outputInterrupt); } catch (_) { }
      try { input.off('audioInterrupt'); } catch (_) { }
      try { output.off('outputDeviceChangeWithInfo', outputChanged); } catch (_) { }
      try { input.off('inputDeviceChange', inputChanged); } catch (_) { }
    };
  }

  private observeRoute(output: AudioRouteKind, input: AudioRouteKind): void {
    this.observedOutput = output;
    this.observedInput = input;
    const now = Date.now();
    if (!this.routes.observe(output, input, now)) return;
    // Do not assume isolation until the new headset has actually settled.
    this.barge.setRoute('unknown', this.echoCancelled);
    clearTimeout(this.routeTimer);
    const serial = this.routes.generation;
    const timer = setTimeout((): void => {
      if (this.routeTimer !== timer) return;
      this.routeTimer = -1;
      if (serial !== this.routes.generation) return;
      const plan = this.routes.takeDue(now + this.routes.debounceMs);
      if (plan) this.reconcile(plan);
      else this.barge.setRoute(this.routes.output, this.echoCancelled);
    }, this.routes.debounceMs);
    this.routeTimer = timer;
  }

  // AudioKit owns device-rate conversion. Rebind the affected streams with stop/start rather
  // than changing the negotiated PCM rate or the voice-communication source on the wire.
  private reconcile(plan?: AudioRoutePlan): void {
    const input = this.capturer, output = this.renderer, generation = this.generation;
    if (!input || !output) return;
    const current = (): boolean => generation === this.generation && (!plan || plan.generation === this.routes.generation);
    this.operations = this.operations.then(async (): Promise<void> => {
      if (!current()) return;
      if ((!this.focus.capturing || plan?.rebuildCapture) && input.state === audio.AudioState.STATE_RUNNING) {
        await input.stop();
      }
      if (!current()) return;
      if ((!this.focus.playing || plan?.rebuildRender) && output.state === audio.AudioState.STATE_RUNNING) {
        if (this.focus.interrupted) await output.pause();
        else await output.stop();
      }
      if (!current()) return;
      if ((this.focus.playing || this.focus.canReacquire) && output.state !== audio.AudioState.STATE_RUNNING) {
        await output.start();
      }
      if (!current()) return;
      if (this.focus.canStartCapture && input.state !== audio.AudioState.STATE_RUNNING) {
        await input.start();
      }
      if (current() && this.focus.streamsStarted()) this.holdListener?.(false, false);
      if (current() && plan && this.routes.complete(plan.generation)) {
        this.barge.setRoute(this.routes.output, this.echoCancelled);
      }
    }).catch(async (): Promise<void> => {
      if (!current()) return;
      this.focus.handle('stop', 'share');
      this.clear();
      this.holdListener?.(true, true);
      if (current()) {
        try { await input.stop(); } catch (_) { }
        try { await output.stop(); } catch (_) { }
      }
    });
  }

  beginTurn(): void { this.barge.beginTurn(); }

  evaluateCapture(active: boolean, rms: number, ms: number, speech: boolean): boolean {
    this.barge.setPlayback(active && this.focus.playing);
    return this.barge.evaluate({ rmsLevel: rms, playbackRmsLevel: this.renderRms, frameMs: ms,
      speechDetected: speech }) === 'interrupt_playback';
  }

  setLevelListener(listener: ((inputLevel: number, outputLevel: number) => void) | undefined): void {
    this.levelListener = listener;
  }

  setCaptureMeterListener(listener: ((rawRms: number, durationMs: number) => void) | undefined): void {
    this.captureMeterListener = listener;
  }

  /**
   * HarmonyOS 7 API 26 exposes only the device capability query
   * `isAcousticEchoCancelerSupported(...)` and no runtime active-AEC getter on
   * `AudioCapturer`. Never advertise unverified AEC. Use the route-specific echo gate instead.
   */
  plannedCancelsEcho(): boolean {
    return this.plannedEchoCancelOverrideForTest === true;
  }

  setEchoCancelForTest(planned: boolean | undefined, active: boolean | undefined = planned): void {
    this.plannedEchoCancelOverrideForTest = planned;
    this.activeEchoCancelOverrideForTest = active;
  }

  setPlannedCancelsEchoForTest(enabled: boolean | undefined): void {
    this.setEchoCancelForTest(enabled, enabled);
  }

  cancelsEcho(): boolean {
    return this.echoCancelled;
  }

  hasQueuedPlayback(): boolean {
    return this.playbackBytes > 0;
  }

  private emitLevels(): void {
    const listener = this.levelListener;
    if (!listener) return;
    const now = Date.now();
    if (now - this.lastLevelAt < 90) return;
    this.lastLevelAt = now;
    listener(this.muted ? 0 : this.inputLevel, this.outputLevel);
  }

  /** Bounds the short window in which the extension may speak before the renderer has finished starting. */
  setPlaybackRate(outputRate: number): void {
    if (!Number.isInteger(outputRate) || outputRate < 8000 || outputRate > 96000) return;
    this.outputRate = outputRate;
    this.maxPlaybackBytes = outputRate * 2 * PLAYBACK_BUFFER_SECONDS;
    this.trimPlayback();
  }

  async start(inputRate: number, outputRate: number, send: (payload: ArrayBuffer) => void,
    newCall: boolean = false): Promise<void> {
    const generation = ++this.generation;
    this.inputSampleRate = inputRate;
    this.setPlaybackRate(outputRate);
    const released = this.releaseAudio(true);
    if (newCall || this.focus.generation === 0) this.focus.start(true, true, this.muted);
    else this.focus.replaceStreams();
    await released;
    if (generation !== this.generation) return;
    if (this.focus.stopped) throw new Error('voice_audio_unavailable');
    this.sender = send;
    this.holdListener?.(this.focus.interrupted, false);
    try {
      const output = await audio.createAudioRenderer({
        streamInfo: {
          samplingRate: outputRate,
          channels: audio.AudioChannel.CHANNEL_1,
          sampleFormat: audio.AudioSampleFormat.SAMPLE_FORMAT_S16LE,
          encodingType: audio.AudioEncodingType.ENCODING_TYPE_RAW
        },
        rendererInfo: {
          usage: audio.StreamUsage.STREAM_USAGE_VOICE_COMMUNICATION,
          rendererFlags: 0
        }
      });
      if (generation !== this.generation) { await output.release(); return; }
      this.renderer = output;
      const write = (buffer: ArrayBuffer): audio.AudioDataCallbackResult => {
        if (generation === this.generation && this.focus.playing) return this.writePlayback(buffer);
        new Uint8Array(buffer).fill(0);
        return audio.AudioDataCallbackResult.VALID;
      };
      this.writeListener = write;
      output.on('writeData', write);
      const input = await audio.createAudioCapturer({
        streamInfo: {
          samplingRate: inputRate,
          channels: audio.AudioChannel.CHANNEL_1,
          sampleFormat: audio.AudioSampleFormat.SAMPLE_FORMAT_S16LE,
          encodingType: audio.AudioEncodingType.ENCODING_TYPE_RAW
        },
        capturerInfo: {
          source: audio.SourceType.SOURCE_TYPE_VOICE_COMMUNICATION,
          capturerFlags: 0
        }
      });
      if (generation !== this.generation) { await input.release(); return; }
      this.capturer = input;
      const read = (buffer: ArrayBuffer): void => {
        if (generation !== this.generation || !this.sender || !this.focus.capturing) return;
        const source = new Uint8Array(buffer);
        const audioData = new ArrayBuffer(source.length);
        const captured = new Uint8Array(audioData);
        captured.set(source);
        if (captured.length % 2 !== 0) return;
        if (this.muted) {
          captured.fill(0);
          this.inputLevel = 0;
          this.emitLevels();
          this.captureMeterListener?.(0, this.inputSampleRate > 0 ? (captured.length / 2 / this.inputSampleRate) * 1000 : 0);
        } else {
          const rawRms = computePcm16RawRms(captured);
          this.inputLevel = Math.max(0, Math.min(1, rawRms * 3.2));
          this.emitLevels();
          this.captureMeterListener?.(rawRms, this.inputSampleRate > 0 ? (captured.length / 2 / this.inputSampleRate) * 1000 : 0);
        }
        this.sender(audioData);
      };
      this.readListener = read;
      input.on('readData', read);
      this.listen();
      this.reconcile();
      await this.operations;
      if (generation !== this.generation) return;
      if (this.focus.stopped) throw new Error('voice_audio_unavailable');
      this.echoCancelled = this.activeEchoCancelOverrideForTest === true;
      try { this.observedOutput = routeKind(output.getCurrentOutputDevicesSync()); } catch (_) { }
      try { this.observedInput = routeKind(input.getCurrentInputDevices()); } catch (_) { }
      if (this.routeTimer !== -1) {
        clearTimeout(this.routeTimer);
        this.routeTimer = -1;
      }
      this.routes.reset(this.observedOutput, this.observedInput);
      this.barge.setRoute(this.observedOutput, this.echoCancelled);
    } catch (_) {
      if (generation === this.generation) await this.stop();
      throw new Error('voice_audio_unavailable');
    }
  }

  setMuted(muted: boolean): void {
    const unmuting = this.muted && !muted;
    this.muted = muted;
    this.barge.setMuted(muted);
    const held = this.focus.interrupted;
    this.focus.setMuted(muted);
    if (held && !this.focus.interrupted) this.holdListener?.(false, false);
    if (held || unmuting) this.reconcile();
  }

  enqueue(payload: ArrayBuffer): void {
    if (this.focus.stopped || payload.byteLength === 0 || payload.byteLength % 2 !== 0) return;
    let frame = new Uint8Array(payload).slice();
    if (frame.length > this.maxPlaybackBytes) frame = frame.slice(frame.length - this.maxPlaybackBytes);
    const overflow = this.playbackBytes + frame.length - this.maxPlaybackBytes;
    if (overflow > 0) this.discardPlaybackBytes(overflow);
    this.playback.push(frame);
    this.playbackBytes += frame.length;
  }

  clear(): void {
    this.barge.setPlayback(false);
    this.renderRms = 0;
    this.gain = 1;
    this.playback = [];
    this.playbackOffset = 0;
    this.playbackBytes = 0;
    this.outputLevel = 0;
    this.emitLevels();
    this.renderer?.flush().catch(() => undefined);
  }

  async stop(reconnecting: boolean = false): Promise<void> {
    this.generation++;
    await this.releaseAudio(reconnecting);
  }

  private async releaseAudio(reconnecting: boolean): Promise<void> {
    this.unlisten?.();
    this.unlisten = undefined;
    clearTimeout(this.routeTimer);
    this.routeTimer = -1;
    this.routes.reset();
    this.observedInput = 'unknown';
    this.observedOutput = 'unknown';
    if (!reconnecting) this.focus.end();
    this.barge.setPlayback(false);
    this.barge.resetPlaybackReference();
    this.renderRms = 0;
    this.gain = 1;
    this.sender = undefined;
    this.echoCancelled = false;
    this.inputLevel = 0;
    this.outputLevel = 0;
    this.playback = [];
    this.playbackOffset = 0;
    this.playbackBytes = 0;
    const input = this.capturer;
    const output = this.renderer;
    const read = this.readListener, write = this.writeListener;
    this.capturer = undefined;
    this.renderer = undefined;
    this.readListener = undefined; this.writeListener = undefined;
    try { if (input && read) input.off('readData', read); } catch (_) { }
    try { if (output && write) output.off('writeData', write); } catch (_) { }
    // Detach synchronously, but never release a handle while its native transition is pending.
    this.operations = this.operations.catch((): void => {}).then(async (): Promise<void> => {
      if (input) {
        try { if (input.state === audio.AudioState.STATE_RUNNING) await input.stop(); } catch (_) { }
        try { await input.release(); } catch (_) { }
      }
      if (output) {
        try { if (output.state === audio.AudioState.STATE_RUNNING) await output.stop(); } catch (_) { }
        try { await output.release(); } catch (_) { }
      }
    });
    await this.operations;
  }

  private trimPlayback(): void {
    const overflow = this.playbackBytes - this.maxPlaybackBytes;
    if (overflow > 0) this.discardPlaybackBytes(overflow);
  }

  private discardPlaybackBytes(count: number): void {
    let remaining = count;
    while (remaining > 0 && this.playback.length > 0) {
      const head = this.playback[0];
      const available = head.length - this.playbackOffset;
      const drop = Math.min(available, remaining) & ~1;
      if (drop <= 0) break;
      this.playbackBytes -= drop;
      remaining -= drop;
      this.playbackOffset += drop;
      if (this.playbackOffset >= head.length) {
        this.playback.shift();
        this.playbackOffset = 0;
      }
    }
  }

  private writePlayback(buffer: ArrayBuffer): audio.AudioDataCallbackResult {
    const output = new Uint8Array(buffer);
    output.fill(0);
    let written = 0;
    while (written + 1 < output.length && this.playback.length > 0) {
      const head = this.playback[0];
      const available = head.length - this.playbackOffset;
      const count = Math.min(output.length - written, available) & ~1;
      if (count <= 0) break;
      output.set(head.subarray(this.playbackOffset, this.playbackOffset + count), written);
      written += count;
      this.playbackOffset += count;
      this.playbackBytes -= count;
      if (this.playbackOffset >= head.length) {
        this.playback.shift();
        this.playbackOffset = 0;
      }
    }
    this.renderRms = written > 0 ? computePcm16RawRms(output.subarray(0, written)) : 0;
    this.barge.recordPlayback(this.renderRms, buffer.byteLength * 500 / this.outputRate);
    const target = Math.min(this.focus.gain, this.barge.targetGain);
    // A short PCM ramp also works on devices without renderer volume-ramp support.
    if (this.gain !== 1 || target !== 1) {
      const samples = new DataView(buffer);
      const step = 1 / (this.outputRate * (target < this.gain ? 0.01 : 0.04));
      for (let i = 0; i < written; i += 2) {
        this.gain = this.gain < target ? Math.min(target, this.gain + step) : Math.max(target, this.gain - step);
        samples.setInt16(i, Math.round(samples.getInt16(i, true) * this.gain), true);
      }
    }
    this.outputLevel = Math.min(1, this.renderRms * this.gain * 3.2);
    this.emitLevels();
    return audio.AudioDataCallbackResult.VALID;
  }
}
