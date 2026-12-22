/** Device-local audio decisions. Durations are captured audio time, not callback arrival time. */
export type AudioRouteKind = 'earpiece' | 'speaker' | 'wired_headset' | 'bluetooth_sco' |
  'bluetooth_a2dp' | 'usb_headset' | 'unknown';

export interface VoiceEnergyFrame {
  rmsLevel: number;
  playbackRmsLevel: number;
  frameMs: number;
  speechDetected: boolean;
}

export type VoiceGainPhase = 'full' | 'ducking' | 'barged_in';
export type VoicePlaybackAction = 'none' | 'interrupt_playback';

export function needsVoiceAec(route: AudioRouteKind): boolean {
  // A2DP may be a loudspeaker paired with the phone microphone.
  return route === 'speaker' || route === 'earpiece' || route === 'bluetooth_a2dp' || route === 'unknown';
}

interface RenderPeak {
  rms: number;
  renderMs: number;
  captureMs: number;
}

export class VoiceBargeInController {
  readonly confirmMs: number = 120;
  readonly hangoverMs: number = 60;
  generation: number = 0;
  playbackActive: boolean = false;
  aecEnabled: boolean = false;
  route: AudioRouteKind = 'unknown';
  muted: boolean = false;
  phase: VoiceGainPhase = 'full';
  private speechMs: number = 0;
  private gapMs: number = 0;
  private readonly peaks: RenderPeak[] = [];
  private renderMs: number = 0;
  private captureMs: number = 0;

  // Render and capture run concurrently. Age each write by whichever clock has
  // advanced further, holding its level for 150 ms and fading it out by 300 ms.
  private age(peak: RenderPeak): number {
    return Math.max(this.renderMs - peak.renderMs, this.captureMs - peak.captureMs);
  }

  private get echoTailRms(): number {
    let level = 0;
    for (const peak of this.peaks) {
      const age = this.age(peak);
      if (age < 300) level = Math.max(level, peak.rms * Math.min(1, (300 - age) / 150));
    }
    return level;
  }

  recordPlayback(rms: number, frameMs: number): void {
    this.renderMs += frameMs;
    while (this.peaks.length && this.age(this.peaks[0]) >= 300) this.peaks.shift();
    if (rms <= 0) return;
    // Only a newer, louder write can safely replace an earlier peak.
    while (this.peaks.length && this.peaks[this.peaks.length - 1].rms <= rms) this.peaks.pop();
    this.peaks.push({ rms: rms, renderMs: this.renderMs, captureMs: this.captureMs });
  }

  resetPlaybackReference(): void {
    this.peaks.length = 0;
    this.renderMs = 0;
    this.captureMs = 0;
  }

  get targetGain(): number {
    return this.phase === 'full' ? 1 : this.phase === 'ducking' ? 0.15 : 0;
  }

  beginTurn(): void {
    this.generation++;
    this.playbackActive = true;
    this.release();
  }

  setPlayback(active: boolean): void {
    if (active === this.playbackActive) return;
    if (active) this.beginTurn();
    else {
      this.playbackActive = false;
      this.release();
    }
  }

  setMuted(muted: boolean): void {
    this.muted = muted;
    if (muted && this.phase === 'ducking') this.release();
  }

  setRoute(route: AudioRouteKind, aecEnabled: boolean): void {
    if (this.phase === 'ducking' && (this.route !== route || this.aecEnabled !== aecEnabled)) this.release();
    this.route = route;
    this.aecEnabled = aecEnabled;
  }

  private release(): void {
    this.phase = 'full';
    this.speechMs = 0;
    this.gapMs = 0;
  }

  evaluate(frame: VoiceEnergyFrame, generation: number = this.generation): VoicePlaybackAction {
    if (generation !== this.generation || !Number.isFinite(frame.frameMs) || frame.frameMs <= 0) return 'none';
    const effectivePlaybackRms = Math.max(frame.playbackRmsLevel, this.echoTailRms);
    this.captureMs += frame.frameMs;
    if (!this.playbackActive || this.muted || this.phase === 'barged_in') return 'none';
    // Compare against the pre-duck render reference. An unclassified output without verified AEC
    // is not safe to interrupt (including devices with no route API).
    const isolated = this.aecEnabled || !needsVoiceAec(this.route);
    const margin = isolated ? 0 : effectivePlaybackRms * 1.4 + 0.02;
    const speech = frame.speechDetected && frame.rmsLevel > margin && frame.rmsLevel <= 1 &&
      frame.playbackRmsLevel >= 0 && frame.playbackRmsLevel <= 1 && (isolated || this.route !== 'unknown');
    if (!speech) {
      if (this.phase === 'ducking') {
        this.gapMs += frame.frameMs;
        if (this.gapMs > this.hangoverMs) this.release();
      }
      return 'none';
    }
    this.phase = 'ducking';
    this.gapMs = 0;
    this.speechMs += frame.frameMs;
    if (this.speechMs < this.confirmMs - 1e-6) return 'none';
    this.phase = 'barged_in';
    return 'interrupt_playback';
  }
}

export interface AudioRoutePlan {
  generation: number;
  output: AudioRouteKind;
  input: AudioRouteKind;
  rebuildCapture: boolean;
  rebuildRender: boolean;
  enforceAec: boolean;
  deviceRate: number;
}

/** Keep the applied route distinct from the latest observation, including during a rebuild. */
export class AudioRouteCoordinator {
  readonly debounceMs: number = 150;
  generation: number = 0;
  output: AudioRouteKind = 'unknown';
  input: AudioRouteKind = 'unknown';
  private pending: AudioRoutePlan | undefined;
  private due: number = 0;
  private rebuilding: boolean = false;
  private unsettled: boolean = false;

  reset(output: AudioRouteKind = 'unknown', input: AudioRouteKind = 'unknown'): void {
    this.generation++;
    this.output = output;
    this.input = input;
    this.pending = undefined;
    this.unsettled = false;
    this.rebuilding = false;
  }

  observe(output: AudioRouteKind, input: AudioRouteKind, now: number): boolean {
    const previous = this.pending;
    if (output === (previous?.output ?? this.output) && input === (previous?.input ?? this.input)) return false;
    this.generation++;
    const scoChanged = (output === 'bluetooth_sco') !== (this.output === 'bluetooth_sco');
    const aec = needsVoiceAec(output);
    // Returning to the applied route cancels a bounce, unless the old operation already began.
    const capture = this.unsettled || input !== this.input || scoChanged || aec !== needsVoiceAec(this.output);
    const render = this.unsettled || output !== this.output;
    this.pending = capture || render ? {
      generation: this.generation, output: output, input: input, rebuildCapture: capture,
      rebuildRender: render, enforceAec: aec, deviceRate: output === 'bluetooth_sco' ? 16000 : 48000
    } : undefined;
    this.due = now + this.debounceMs;
    this.rebuilding = false;
    return true;
  }

  takeDue(now: number): AudioRoutePlan | undefined {
    if (this.rebuilding || !this.pending || now < this.due) return undefined;
    this.rebuilding = true;
    this.unsettled = true;
    return this.pending;
  }

  complete(generation: number): boolean {
    if (!this.rebuilding || !this.pending || generation !== this.generation) return false;
    this.reset(this.pending.output, this.pending.input);
    return true;
  }
}

export type AudioInterruptHint = 'pause' | 'stop' | 'duck' | 'unduck' | 'resume';
export type AudioForceType = 'force' | 'share';
export type AudioFocusSource = 'input' | 'output';

/** A focus grant never overrides a newer user decision. Only start opens a stopped session. */
export class AudioInterruptionGuard {
  generation: number = 0;
  interrupted: boolean = false;
  stopped: boolean = true;
  private readonly duckedSources: Set<AudioFocusSource> = new Set<AudioFocusSource>();
  private replacing: boolean = false;
  private captureRequested: boolean = false;

  get ducked(): boolean { return this.duckedSources.size > 0; }
  capturing: boolean = false;
  playing: boolean = false;
  muted: boolean = false;
  wasCapturing: boolean = false;
  wasPlaying: boolean = false;
  userMutedBeforeInterrupt: boolean = false;
  userMutedDuringInterrupt: boolean = false;
  userEndedDuringInterrupt: boolean = false;
  forceType: AudioForceType = 'share';
  private readonly paused: Set<AudioFocusSource> = new Set<AudioFocusSource>();

  get gain(): number { return !this.playing ? 0 : this.ducked ? 0.2 : 1; }

  // Grants belong to native handles. A resume may have gone to neither pair during
  // reconnect; keep PCM gated until the replacement pair has actually started.
  replaceStreams(): void {
    this.generation++;
    this.paused.clear();
    this.duckedSources.clear();
    this.replacing = this.interrupted;
    if (this.muted) this.capturing = false;
  }

  // A new mute during the hold vetoes automatic recovery. An already muted mic
  // only keeps the replacement capturer off; the listener still needs playback.
  get canReacquire(): boolean {
    return this.replacing && !this.stopped && !this.userMutedDuringInterrupt && this.paused.size === 0;
  }

  get canStartCapture(): boolean {
    // A running muted stream can send silence, but never start a new one while muted.
    return !this.muted && (this.capturing || (this.canReacquire && this.captureRequested));
  }

  streamsStarted(): boolean {
    if (!this.canReacquire) return false;
    this.restore();
    return true;
  }

  start(capturing: boolean, playing: boolean, muted: boolean): void {
    this.interrupted = false;
    this.replaceStreams();
    this.stopped = false;
    this.captureRequested = capturing;
    this.capturing = capturing && !muted;
    this.playing = playing;
    this.muted = muted;
    this.wasCapturing = false;
    this.wasPlaying = false;
    this.userMutedBeforeInterrupt = false;
    this.userMutedDuringInterrupt = false;
    this.userEndedDuringInterrupt = false;
  }

  setMuted(muted: boolean): void {
    if (muted === this.muted) return;
    this.muted = muted;
    if (!this.interrupted) {
      if (!muted && !this.stopped) this.capturing = this.captureRequested;
      return;
    }
    this.userMutedDuringInterrupt = muted;
    // Explicit unmute after the last focus grant is a user restart, not an automatic resume.
    if (!muted && !this.paused.size && !this.replacing) this.restore();
  }

  private restore(): void {
    this.replacing = false;
    this.interrupted = false;
    this.capturing = this.captureRequested && !this.muted;
    this.playing = this.wasPlaying;
  }

  end(): void {
    this.userEndedDuringInterrupt = this.interrupted;
    this.handle('stop', 'share');
    this.generation++;
  }

  handle(hint: AudioInterruptHint, forceType: AudioForceType, generation: number = this.generation,
    source: AudioFocusSource = 'output'): boolean {
    if (generation !== this.generation || this.stopped) return false;
    this.forceType = forceType;
    if (hint === 'duck' || hint === 'unduck') {
      if (hint === 'duck') this.duckedSources.add(source);
      else this.duckedSources.delete(source);
    } else if (hint === 'resume') {
      if (!this.interrupted || !this.paused.delete(source) || this.paused.size > 0 ||
        this.userMutedDuringInterrupt || this.userEndedDuringInterrupt) return false;
      if (!this.replacing) this.restore();
    } else {
      if (hint === 'pause') {
        this.paused.add(source);
        if (this.interrupted) return this.replacing;
        this.wasCapturing = this.capturing;
        this.wasPlaying = this.playing;
        this.userMutedBeforeInterrupt = this.muted;
        this.interrupted = true;
      } else {
        this.stopped = true;
        this.interrupted = false;
        this.replacing = false;
        this.duckedSources.clear();
      }
      this.capturing = false;
      this.playing = false;
    }
    return true;
  }
}

export interface MeetingFeedChange {
  shouldEmitRoomCleared: boolean;
}

export class MeetingFeedSpeakState {
  activeFeedId: number = 0;
  canSpeak: boolean = false;
  speakRefusalReason: string = '';
  caption: string = '';
  latestLine: string = '';
  fallbackActive: boolean = false;

  attachFeed(feedId: number): MeetingFeedChange {
    if (feedId === this.activeFeedId) return { shouldEmitRoomCleared: false };
    const hadSpeakState = this.canSpeak || this.speakRefusalReason !== '';
    this.activeFeedId = feedId;
    this.canSpeak = false;
    this.speakRefusalReason = '';
    this.caption = '';
    this.latestLine = '';
    this.fallbackActive = false;
    return { shouldEmitRoomCleared: hadSpeakState };
  }

  detachFeed(feedId: number): MeetingFeedChange {
    if (feedId !== this.activeFeedId) return { shouldEmitRoomCleared: false };
    return this.attachFeed(0);
  }

  setSpeakState(feedId: number, canSpeak: boolean, refusal: string): boolean {
    if (!feedId || feedId !== this.activeFeedId) return false;
    const reason = canSpeak ? '' : refusal;
    if (this.canSpeak === canSpeak && this.speakRefusalReason === reason) return false;
    this.canSpeak = canSpeak;
    this.speakRefusalReason = reason;
    this.fallbackActive = reason === 'realtime_refused';
    if (this.fallbackActive) this.caption = '';
    return true;
  }

  setCaption(feedId: number, caption: string): void {
    if (feedId && feedId === this.activeFeedId && !this.fallbackActive) this.caption = caption;
  }

  setLatestLine(feedId: number, line: string): boolean {
    if (!feedId || feedId !== this.activeFeedId || !line) return false;
    this.latestLine = line;
    return true;
  }
}
