// The browser's microphone and speaker for a call (docs/web/web.md "Voice"): getUserMedia with the browser's echo
// cancellation, noise suppression and gain control; an AudioWorklet (capture.worklet.ts) that resamples the context's
// audio to the extension's input rate in 20 ms PCM16 frames; and a second AudioContext at the voice's output rate that
// plays the PCM it sends back to back, with no gap, until `clear` drops all of it.
//
// Both contexts are made inside the click that starts the call (audio-contexts.ts): a browser lets audio start only from
// a user's gesture, and the microphone's permission prompt comes after. The constructor makes them, as it runs in the
// click; the first call of a page, whose code loads after the click, gets the ones the click made (calls.ts).
//
// The capture context's output is never exact silence. Its clock is what drives the worklet, so it is what sends the
// 50 frames a second; Chrome moves a context whose output has been all zero for 30 seconds from the audio device to a
// timer-driven fake sink (its "silent sink suspender", to save power), and that sink can run far slower than real time
// (a quarter of it in a headless Chrome on macOS): the worklet then makes a quarter of the frames and the extension hears
// a quarter of what was said. A ConstantSourceNode adds KEEP_AWAKE_LEVEL to the output instead: a constant (no sound at
// any frequency) far below what a 24-bit converter can output, so nothing is heard and the tab is not marked as playing
// audio, but not zero, so the context stays on the device. The microphone itself never reaches the output (no
// monitoring): it goes into the worklet only, and the worklet's output, which it never writes, goes through a gain of 0.
// The player context is left as it was: its clock only times the voice's chunks, and a sink Chrome moved it to in a long
// silence between replies goes back to the device once there is something to play. CapturePace logs (console.debug)
// when the frames fall behind the wall clock all the same.
import type { VoiceAudio, VoiceAudioEvent } from "./conversation";
import { VoiceAudioError } from "./conversation";
import { openContexts, type VoiceContexts } from "./audio-contexts";
import type { AvatarMediaStamp } from "./avatar-wire";
import { CapturePace } from "./capture-pace";
import { cueSamples, type VoiceCue } from "./cues";
import { meterLevel, pcmFloats } from "./resample";
import type { CaptureCommand, CaptureFrame } from "./capture.worklet";
import workletURL from "./capture.worklet.ts?worker&url";

/** How far ahead of now the first chunk after a gap is scheduled, so it does not start late and click. */
const LEAD_S = 0.05;
/** How much audio to gather before starting (or restarting after a gap) inside a protocol-2 reply. */
export const REPLY_CUSHION_S = 0.1;
/** Longest the first held chunk inside a reply waits for the cushion to fill before playing anyway. */
export const REPLY_HOLD_TIMEOUT_MS = 250;
/** How long after the last chunk ends "playing" turns off (a chunk arriving just after does not flicker it). */
const DRAIN_GRACE_MS = 120;
/** What the capture context outputs instead of silence: 2^-26 (about -156 dBFS), under half a step of a 24-bit
 *  converter (2^-24), so it rounds to nothing on the way to the speaker; above zero, so the context keeps its device. */
export const KEEP_AWAKE_LEVEL = 2 ** -26;
/** How often the microphone's pace is checked against the wall clock. */
const PACE_CHECK_MS = 5000;
/** DTX gaps shorter than 30 ms inside a reply are normal packet jitter and append back-to-back. */
const AVATAR_GAP_TOLERANCE_US = 30_000;
/** Gaps of 2 s or longer are treated as a discontinuity rather than a speech pause within a reply. */
const AVATAR_LONGEST_GAP_US = 2_000_000;

export class BrowserVoiceAudio implements VoiceAudio {
  private readonly capture: AudioContext;
  private readonly player: AudioContext;
  private stream: MediaStream | null = null;
  private node: AudioWorkletNode | null = null;
  private source: MediaStreamAudioSourceNode | null = null;
  /** Keeps the capture context's output above zero (KEEP_AWAKE_LEVEL), from the click on. */
  private readonly keepAwake: ConstantSourceNode;
  private readonly pace = new CapturePace();
  private paceTimer: ReturnType<typeof setInterval> | undefined;
  private stopped = false;
  private ownSuspend = false;
  /** Muted now: a mute tapped while the microphone's permission is being asked must reach the worklet made after it. */
  private muted = false;
  /** The input rate asked for last (`ready` may name another one while the microphone is still being opened). */
  private rate = 0;
  private inputLevel = 0;
  private onEvent: (e: VoiceAudioEvent) => void = () => {};
  /** Bumped by `clear`: a chunk scheduled before it, and its timers, belong to speech that was dropped. */
  private generation = 0;
  private next = 0;
  private sources = new Set<AudioBufferSourceNode>();
  /** The chunks' play times and levels, for the orb. */
  private spans: { start: number; end: number; level: number }[] = [];
  /** Timed avatar audio buffers on the player timeline, for the audio playout clock. */
  private marks: { start: number; end: number; stamp: AvatarMediaStamp }[] = [];
  /** End of the last scheduled stamped chunk, so DTX pauses inside a reply schedule against the reply anchor instead of accumulating delay. */
  private lastMark: { gen: number; endPtsUs: number; endTime: number } | null = null;
  private playing = false;
  private drainTimer: ReturnType<typeof setTimeout> | undefined;
  /** Inside a protocol-2 `reply` span (`reply{start}`..`reply{end}`): buffer a small cushion when idle or after a gap. */
  private inReply = false;
  private held: { samples: Float32Array<ArrayBuffer>; rate: number; stamp?: AvatarMediaStamp }[] = [];
  private heldSeconds = 0;
  private holdTimer: ReturnType<typeof setTimeout> | undefined;
  cancelsEcho: boolean | undefined;

  /** `contexts`: the ones the click made while this code was still loading (calls.ts); else made here, in the click. */
  constructor(outputRate: number, contexts: VoiceContexts = openContexts(outputRate)) {
    this.capture = contexts.capture;
    this.player = contexts.player;
    // from the start: the microphone's permission prompt may take longer than the 30 seconds of silence
    this.keepAwake = this.capture.createConstantSource();
    this.keepAwake.offset.value = KEEP_AWAKE_LEVEL;
    this.keepAwake.connect(this.capture.destination);
    this.keepAwake.start();
  }

  async start(o: { inputRate: number; muted: boolean; onFrame: (frame: Int16Array, rate: number, rms?: number) => void; onEvent: (e: VoiceAudioEvent) => void }): Promise<void> {
    this.onEvent = o.onEvent;
    this.muted = o.muted;
    this.rate = o.inputRate;
    let stream: MediaStream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 } });
    } catch (e) {
      const name = (e as { name?: string })?.name;
      throw new VoiceAudioError(name === "NotAllowedError" || name === "SecurityError" ? "permission" : name === "NotFoundError" || name === "OverconstrainedError" ? "noMicrophone" : "failed", String(e));
    }
    if (this.stopped) {
      stream.getTracks().forEach((t) => t.stop());
      return;
    }
    this.stream = stream;
    const track = stream.getAudioTracks()[0];
    if (!track) throw new VoiceAudioError("noMicrophone");
    this.cancelsEcho = typeof track.getSettings().echoCancellation === "boolean" ? track.getSettings().echoCancellation : undefined;
    try {
      await this.capture.audioWorklet.addModule(workletURL);
    } catch (e) {
      throw new VoiceAudioError("failed", String(e));
    }
    if (this.stopped) return;
    const node = new AudioWorkletNode(this.capture, "persona-voice-capture", {
      numberOfInputs: 1, numberOfOutputs: 1, outputChannelCount: [1], processorOptions: { rate: this.rate, muted: this.muted },
    });
    node.port.onmessage = (e: MessageEvent<CaptureFrame>) => {
      if (this.stopped) return;
      this.pace.frame(performance.now(), this.capture.currentTime);
      this.inputLevel = this.muted ? 0 : e.data.level;
      // the rate the worklet made it at: a frame already on its way when a new rate was asked for is still the old one
      o.onFrame(new Int16Array(e.data.pcm), e.data.rate, this.muted ? 0 : e.data.rms);
    };
    const source = this.capture.createMediaStreamSource(stream);
    // the microphone goes into the worklet and nowhere else: nothing of it is played back
    source.connect(node);
    // The worklet writes no output; connected through a gain of 0 so the graph pulls it on every browser. What keeps the
    // context's output above zero is keepAwake (the comment at the top).
    const sink = this.capture.createGain();
    sink.gain.value = 0;
    node.connect(sink).connect(this.capture.destination);
    this.node = node;
    this.source = source;
    this.paceTimer = setInterval(() => this.checkPace(), PACE_CHECK_MS);
    track.onended = () => {
      if (!this.stopped) this.onEvent({ kind: "failed" });
    };
    // A context the browser suspends (another app took the audio, the tab was put to sleep) ends the call: the
    // microphone would go on sending nothing.
    const watch = (ctx: AudioContext) => {
      ctx.onstatechange = () => {
        if (this.stopped || this.ownSuspend) return;
        if ((ctx.state as string) === "interrupted" || ctx.state === "suspended") this.onEvent({ kind: "interrupted" });
      };
    };
    watch(this.capture);
    watch(this.player);
  }

  setInputRate(rate: number): void {
    this.rate = rate;
    this.node?.port.postMessage({ type: "rate", rate } satisfies CaptureCommand);
  }

  setMuted(on: boolean): void {
    this.muted = on;
    this.node?.port.postMessage({ type: "mute", on } satisfies CaptureCommand);
    if (on) this.inputLevel = 0;
  }

  play(pcm: ArrayBuffer, rate: number): void {
    if (this.stopped) return;
    const samples = pcmFloats(pcm);
    if (!samples.length) return;
    this.playFloat(samples, rate);
  }

  /** Plays mono Float32 PCM (used directly by decoded Opus packets with their avatar timeline stamp). */
  playFloat(samples: Float32Array<ArrayBuffer>, rate: number, stamp?: AvatarMediaStamp): void {
    if (this.stopped || !samples.length) return;
    if (!this.inReply) {
      this.enqueue(samples, rate, stamp);
      this.watchDrain();
      return;
    }
    // Inside an open reply: while audio is still playing and nothing is waiting, append straight behind it (or at its
    // reply-anchored pts time across a DTX pause). After a pause whose anchored time is still ahead of the player clock,
    // schedule directly at that anchor so later words stay at the initial reply cushion instead of accumulating pause time.
    const now = this.player.currentTime;
    if (this.held.length === 0 && (this.next > now || this.anchoredStart(stamp, now) !== null)) {
      this.enqueue(samples, rate, stamp);
      this.watchDrain();
      return;
    }
    this.held.push({ samples, rate, stamp });
    this.heldSeconds += samples.length / rate;
    if (this.heldSeconds + 1e-6 >= REPLY_CUSHION_S) {
      this.flushHeld();
    } else if (this.holdTimer === undefined) {
      const generation = this.generation;
      this.holdTimer = setTimeout(() => {
        this.holdTimer = undefined;
        if (generation !== this.generation || this.stopped) return;
        this.flushHeld();
      }, REPLY_HOLD_TIMEOUT_MS);
    }
  }

  /** Where the avatar's speech currently being heard sits on the avatar's timeline, or null when none plays. */
  playhead(): AvatarMediaStamp | null {
    if (this.stopped || this.marks.length === 0) return null;
    const heard = this.player.currentTime - this.outputLatency();
    for (let i = this.marks.length - 1; i >= 0; i--) {
      const mark = this.marks[i]!;
      if (mark.start <= heard && heard < mark.end) {
        return {
          gen: mark.stamp.gen,
          ptsUs: Math.round(mark.stamp.ptsUs + (heard - mark.start) * 1_000_000),
        };
      }
    }
    return null;
  }

  /** Seconds of what `play` was given not yet heard: held for the cushion, and scheduled ahead of the speaker. */
  pending(): number {
    if (this.stopped) return 0;
    return this.heldSeconds + Math.max(0, this.next - (this.player.currentTime - this.outputLatency()));
  }

  /** Marks a protocol-2 reply boundary (`reply{start}` / `reply{end}`): opens jitter buffering, or drains held audio at once. */
  reply(open: boolean): void {
    if (this.stopped) return;
    if (open) {
      if (this.held.length > 0) this.flushHeld();
      this.inReply = true;
    } else {
      this.inReply = false;
      this.flushHeld();
    }
  }

  clear(): void {
    this.generation++;
    this.dropHeld();
    for (const s of this.sources) {
      try {
        s.stop();
      } catch {
        // not started yet, or already over
      }
    }
    this.sources.clear();
    this.spans = [];
    this.marks = [];
    this.lastMark = null;
    this.next = 0;
    clearTimeout(this.drainTimer);
    if (this.playing) {
      this.playing = false;
      this.onEvent({ kind: "playing", on: false });
    }
  }

  cue(cue: VoiceCue): void {
    if (this.stopped) return;
    const samples = cueSamples(cue, this.player.sampleRate);
    if (!samples.length) return;
    const buffer = this.player.createBuffer(1, samples.length, this.player.sampleRate);
    buffer.copyToChannel(samples, 0);
    const node = this.player.createBufferSource();
    node.buffer = buffer;
    node.connect(this.player.destination);
    node.start();
  }

  levels(): { input: number; output: number } {
    const now = this.player.currentTime;
    const span = this.spans.find((s) => s.start <= now && now < s.end);
    return { input: this.inputLevel, output: span?.level ?? 0 };
  }

  stop(): void {
    if (this.stopped) return;
    this.stopped = true;
    this.clear();
    clearInterval(this.paceTimer);
    try {
      this.keepAwake.stop();
    } catch {
      // the context is already closed
    }
    this.keepAwake.disconnect();
    this.node?.port.close();
    this.node?.disconnect();
    this.source?.disconnect();
    this.stream?.getTracks().forEach((t) => t.stop());
    this.ownSuspend = true;
    void this.capture.close().catch(() => {});
    void this.player.close().catch(() => {});
  }

  /** Logs a window in which fewer frames came than the wall clock says (the capture context's clock fell behind, or the
   *  page could not take them): debug level, for whoever looks into a call that heard only part of what was said. */
  private checkPace(): void {
    if (this.stopped) return;
    const lag = this.pace.check(performance.now(), this.capture.currentTime);
    if (!lag) return;
    console.debug(`[voice] microphone frames fell behind: ${lag.frames} in ${lag.seconds.toFixed(1)} s, ${lag.expected} expected; ` +
      `the capture context's clock moved ${lag.contextSeconds.toFixed(1)} s (${this.capture.state})`);
  }

  /** Current audio output latency in seconds (0 when unavailable or implausible). */
  outputLatency(): number {
    const lat = (this.player as AudioContext & { outputLatency?: number }).outputLatency;
    return typeof lat === "number" && Number.isFinite(lat) && lat > 0 && lat < 2 ? lat : 0;
  }

  /**
   * Returns the player time for a stamped chunk that follows a DTX pause (30 ms..2 s) in the same reply generation,
   * provided that anchored time is still safely ahead of `now + LEAD_S`. When an earlier late burst pushed the
   * anchor well ahead of the reply cushion (`REPLY_CUSHION_S + LEAD_S`), trims the excess on a pause long enough
   * to absorb it (at least the excess minus the reply cushion) so latency recovers instead of ratcheting for the
   * rest of the reply.
   */
  private anchoredStart(stamp: AvatarMediaStamp | undefined, now: number): number | null {
    if (!stamp || !this.lastMark || this.lastMark.gen !== stamp.gen) return null;
    const gapUs = stamp.ptsUs - this.lastMark.endPtsUs;
    if (gapUs <= AVATAR_GAP_TOLERANCE_US || gapUs >= AVATAR_LONGEST_GAP_US) return null;
    const target = this.lastMark.endTime + gapUs / 1_000_000;
    if (target < now + LEAD_S) return null;
    const targetLatency = REPLY_CUSHION_S + LEAD_S;
    if (target > now + targetLatency + AVATAR_GAP_TOLERANCE_US / 1_000_000) {
      if (this.next <= now) return null;
      if (this.next + LEAD_S <= now + targetLatency) return now + targetLatency;
    }
    return Math.max(target, this.next);
  }

  private enqueue(samples: Float32Array<ArrayBuffer>, rate: number, stamp?: AvatarMediaStamp): void {
    const buffer = this.player.createBuffer(1, samples.length, rate);
    buffer.copyToChannel(samples, 0);
    const node = this.player.createBufferSource();
    node.buffer = buffer;
    node.connect(this.player.destination);
    const now = this.player.currentTime;
    const anchored = this.anchoredStart(stamp, now);
    const at = anchored !== null ? anchored : Math.max(now + (this.next > now ? 0 : LEAD_S), this.next);
    node.start(at);
    this.next = at + buffer.duration;
    this.sources.add(node);
    node.onended = () => this.sources.delete(node);
    this.spans.push({ start: at, end: this.next, level: meterLevel(rmsOf(samples)) });
    if (this.spans.length > 400) this.spans.splice(0, this.spans.length - 400);
    if (stamp) {
      // Keep recently played marks for max(1 s, outputLatency + 0.5 s) so outputLatency subtraction
      // (which accepts values up to 2 s) still resolves the heard position during continuous speech.
      const keepFrom = now - Math.max(1, this.outputLatency() + 0.5);
      if (this.marks.length > 0 && this.marks[0]!.end < keepFrom) {
        this.marks = this.marks.filter((m) => m.end >= keepFrom);
      }
      this.marks.push({ start: at, end: this.next, stamp });
      if (this.marks.length > 400) this.marks.splice(0, this.marks.length - 400);
      this.lastMark = {
        gen: stamp.gen,
        endPtsUs: stamp.ptsUs + Math.round(buffer.duration * 1_000_000),
        endTime: this.next,
      };
    } else {
      this.lastMark = null;
    }
    if (!this.playing) {
      this.playing = true;
      this.onEvent({ kind: "playing", on: true });
    }
  }

  private flushHeld(): void {
    clearTimeout(this.holdTimer);
    this.holdTimer = undefined;
    if (!this.held.length) return;
    const chunks = this.held;
    this.held = [];
    this.heldSeconds = 0;
    for (const chunk of chunks) this.enqueue(chunk.samples, chunk.rate, chunk.stamp);
    this.watchDrain();
  }

  private dropHeld(): void {
    clearTimeout(this.holdTimer);
    this.holdTimer = undefined;
    this.held = [];
    this.heldSeconds = 0;
    this.inReply = false;
  }

  /** "playing" off once the queue has played out. */
  private watchDrain(): void {
    clearTimeout(this.drainTimer);
    const generation = this.generation;
    const left = Math.max(0, (this.next - this.player.currentTime) * 1000) + DRAIN_GRACE_MS;
    this.drainTimer = setTimeout(() => {
      if (generation !== this.generation || this.stopped) return;
      if (this.player.currentTime < this.next) return this.watchDrain();
      this.playing = false;
      this.onEvent({ kind: "playing", on: false });
    }, left);
  }
}

function rmsOf(samples: Float32Array): number {
  let sum = 0;
  for (let i = 0; i < samples.length; i++) sum += samples[i] * samples[i];
  return Math.sqrt(sum / samples.length);
}
