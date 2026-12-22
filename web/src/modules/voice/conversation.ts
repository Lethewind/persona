// One voice call bound to one conversation (docs/assistant/voice.md 6.3; the web's take in docs/web/web.md "Voice"): the socket
// to the hub's voice extension, the frames, the captions, the runs it handed over, and the audio. As iOS's
// VoiceConversation.swift, with everything the browser does behind `VoiceDeps`, so the tests drive it with a fake socket,
// fake audio and a clock they move by hand.
import { mergeCaption, historyOf, type VoiceCaption } from "./captions";
import { AvatarOpusDecoder, type AvatarOpusDecoding } from "./avatar-opus";
import type { AvatarPosterFetch, AvatarPosterState } from "./avatar-poster";
import type { AvatarPicture, AvatarVideoDecoding } from "./avatar-video";
import {
  AVATAR_FEATURE, AVATAR_IDLE_GENERATION, AVATAR_OFFER, parseAvatarAudioFrame,
  type AvatarMediaStamp, type VoiceAvatarState,
} from "./avatar-wire";
import { VoiceAvatarController, type AvatarSocketLike, type AvatarSurfaceKind } from "./avatar";
import type { AvatarDisplayMode, AvatarVideoSize } from "./avatar-layout";
import { Uplink } from "./uplink";
import { LocalBargeIn } from "./barge-in";
import { INTERRUPT_FRAME, parseFrame, playoutFrame, resendFrame, startFrame, textFrame } from "./frames";
import { PLAYOUT_REPORT_MS, PlayoutTracker } from "./playout";
import {
  DEFAULT_INPUT_RATE, DEFAULT_OUTPUT_RATE, PLAYOUT_FEATURE, runOpen, SPEECH_GATE_FEATURE,
  type VoiceFailure, type VoiceFrame, type VoiceLine, type VoiceLink, type VoiceReady, type VoiceRun, type VoiceStart, type VoiceTargetInfo,
} from "./wire";
import { ownedSub } from "../../lib/manager-choice";
import type { Session } from "../../lib/types";
import type { OutboundCallContextPacket } from "../../lib/voice-request";
import type { VoiceCue } from "./cues";

export type VoiceLiveState = "listening" | "hearing" | "speaking";

export type VoicePhase =
  | { kind: "connecting" }
  | { kind: "live"; state: VoiceLiveState }
  /** The socket to the hub went away: the n-th of three tries (1, 4 and 10 seconds apart). */
  | { kind: "reconnecting"; attempt: number }
  | { kind: "ended"; end: VoiceEnd };

/** Why a call ended. The words for each are VoiceEndNote's; `failed` keeps the extension's own message for Details. */
export type VoiceEnd =
  /** End tapped. */
  | { kind: "user" }
  /** The page left the conversation, or the tab closed. */
  | { kind: "left" }
  /** Another call started: one at a time in the page. */
  | { kind: "replaced" }
  /** The browser suspended the call's audio (another app or tab took it, the tab was put to sleep). */
  | { kind: "interrupted" }
  | { kind: "permissionDenied" }
  /** No microphone to record from. */
  | { kind: "noMicrophone" }
  /** The microphone or the speaker failed (it was unplugged, the audio worklet would not load). */
  | { kind: "audioFailed" }
  /** Ten minutes nobody spoke, nothing handed over is open and the conversation is not working. */
  | { kind: "idle" }
  /** Three reconnects failed. */
  | { kind: "lost" }
  /** The hub refused the socket: 401 (the credential), 403 (one that may only answer), 404 (no such extension, on the first
   *  connection only: a reconnect's 404 is the extension being applied again). */
  | { kind: "rejected"; status: number }
  /** The extension does not speak protocol 2, or bound another conversation than asked. */
  | { kind: "incompatible" }
  /** The model chosen for the extension cannot be used. */
  | { kind: "modelUnavailable"; why: string }
  /** The page has no credential any more. */
  | { kind: "signedOut" }
  /** A fatal `error` frame. */
  | { kind: "failed"; code?: string; message: string };

/** Ended by the user's own doing: nothing stays on the page. After any other ending "Voice ended · Continue" stays
 *  until the page leaves the conversation (docs/assistant/voice.md 1.2 L). */
export function endedByUser(end: VoiceEnd): boolean {
  return end.kind === "user" || end.kind === "left" || end.kind === "replaced";
}

/** A read-only function tool at work. */
export interface VoiceTool {
  id: string;
  label: string;
}

/** What the page draws: replaced whole on every change, so a view can compare it by reference. */
export interface VoiceSnapshot {
  phase: VoicePhase;
  /** The upstream model's connection (paused while the agent works). */
  link: VoiceLink;
  /** At most 40, in the order they were said. */
  captions: readonly VoiceCaption[];
  /** The instructions handed over, in the order they came. */
  runs: readonly VoiceRun[];
  /** The card being asked about by voice (`ask` frame). */
  askingID: string | null;
  target?: VoiceTargetInfo;
  features: readonly string[];
  /** The latest error that did not end the call (machine_offline, model_unavailable…). */
  notice: VoiceFailure | null;
  tools: readonly VoiceTool[];
  muted: boolean;
  /** Refusals put away with Never Mind. */
  dismissed: readonly string[];
  /** Refused runs the connection up now still knows: Resend / Clear and Send go only for these. */
  resendable: readonly string[];
  model?: string;
  voice?: string;
  mustTapToInterrupt: boolean;
  /** Whether the active connection negotiated the live talking-head avatar (`ready.features` includes `"avatar"`). */
  avatarNegotiated: boolean;
  /** Latest avatar session state from `ready.avatar` / `avatar` frames. */
  avatarState: VoiceAvatarState;
  /** True only while live decoded video frames are showing; false falls back to the orb. */
  avatarShowing: boolean;
  /** Whether the video may show: any display mode but Voice only. */
  avatarEnabled: boolean;
  /** The display mode chosen on this device; null: the window's default (avatar-layout.ts). */
  avatarMode: AvatarDisplayMode | null;
  /** The picture's size said ahead (`ready.avatar.video` / `avatar.video`), and the decoded frame's. */
  avatarVideoSize: AvatarVideoSize | null;
  avatarFrameSize: AvatarVideoSize | null;
  /** The avatar's poster (docs/assistant/voice.md 5.13 "Poster"): where it is and its decoded URL while ready. */
  avatarPosterState: AvatarPosterState;
  avatarPoster: string | null;
  avatarPosterBackdrop: string | null;
  /** The avatar's flat backdrop colour (the video's edge, else the poster's), behind the picture in its tile. */
  avatarBackdrop: string | null;
}

/** The microphone and the speaker of a call (audio.ts in a browser, a fake in the tests). */
export interface VoiceAudio {
  /** Opens the microphone (the browser asks for permission) and starts sending frames at `inputRate`. Rejects with
   *  VoiceAudioError. */
  start(o: { inputRate: number; muted: boolean; onFrame: (frame: Int16Array, rate: number, rms?: number) => void; onEvent: (e: VoiceAudioEvent) => void }): Promise<void>;
  setInputRate(rate: number): void;
  setMuted(on: boolean): void;
  /** PCM16 little-endian at `rate`, after what is already queued, with no gap. */
  play(pcm: ArrayBuffer, rate: number): void;
  /** Optional: mono Float32 PCM (used by decoded Opus packets with their avatar timeline stamp). */
  playFloat?(samples: Float32Array<ArrayBuffer>, rate: number, stamp?: AvatarMediaStamp): void;
  /** Optional: current heard position on the avatar's timeline, or null when no avatar audio plays. */
  playhead?(): AvatarMediaStamp | null;
  /** Optional: current audio output latency in seconds (0 when unavailable). */
  outputLatency?(): number;
  /** Optional: seconds of what `play` was given not yet heard (held or queued), for `playout` reports. */
  pending?(): number;
  /** Optional: marks a protocol-2 reply's start or end so playback buffers a small cushion and drains on end. */
  reply?(open: boolean): void;
  /** Drops everything queued and playing. */
  clear(): void;
  cue(cue: VoiceCue): void;
  /** 0…1 for the orb: the microphone's level, and the voice's as it plays. */
  levels(): { input: number; output: number };
  /** Whether the microphone records with echo cancellation, once known. */
  readonly cancelsEcho: boolean | undefined;
  /** Releases the microphone and closes the audio; safe before `start` settled. */
  stop(): void;
}

export type VoiceAudioEvent = { kind: "playing"; on: boolean } | { kind: "interrupted" } | { kind: "failed" };

export class VoiceAudioError extends Error {
  readonly reason: "permission" | "noMicrophone" | "failed";
  constructor(reason: "permission" | "noMicrophone" | "failed", message: string = reason) {
    super(message);
    this.reason = reason;
  }
}

/** The part of a WebSocket a call uses. */
export interface VoiceSocket {
  binaryType: string;
  readonly readyState: number;
  onopen: ((ev: unknown) => void) | null;
  onmessage: ((ev: { data: unknown }) => void) | null;
  onclose: ((ev: { code: number }) => void) | null;
  send(data: string | ArrayBuffer): void;
  close(code?: number): void;
}

export type ModelPick = { ok: true; model?: string } | { ok: false; why: string };

/** What a call needs from the page; the tests hand in fakes. */
export interface VoiceDeps {
  /** The socket's address with this page's credential; null when signed out. */
  socketURL(): string | null;
  openSocket(url: string): VoiceSocket;
  /** Made at once, inside the click that starts the call: a browser lets audio start only from a user's gesture. */
  audio(outputRate: number): VoiceAudio;
  /** The status the hub answers the extension's /info with: a browser hides a refused handshake's, so a socket that
   *  never opened asks this way. null: no answer. */
  probe(): Promise<number | null>;
  /** The model the call asks for (the use `plugin.<id>`). */
  resolveModel(): Promise<ModelPick>;
  /** The voice picked in this browser for the extension. */
  voice(): string | undefined;
  /** The bound conversation as the page has it now (whether it works, for the idle rule). */
  session(): Session | undefined;
  now(): number;
  setTimer(fn: () => void, ms: number): unknown;
  clearTimer(id: unknown): void;
  /** Optional: checks whether this browser can decode both H.264 Annex-B and Opus via WebCodecs. */
  probeAvatar?(): Promise<boolean>;
  /** Optional: builds the `/avatar/ws?call=<token>` socket URL. */
  avatarSocketURL?(token: string): string | null;
  /** Optional: opens the avatar video socket (signed in the browser, fake in tests). */
  openAvatarSocket?(url: string): AvatarSocketLike;
  /** Optional: custom Opus decoder factory (tests). */
  makeOpusDecoder?(onAudio: (samples: Float32Array<ArrayBuffer>, rate: number, stamp: AvatarMediaStamp) => void): AvatarOpusDecoding;
  /** Optional: custom H.264 video decoder factory (tests). */
  makeVideoDecoder?(onFrame: (stamp: AvatarMediaStamp, picture: AvatarPicture) => void): AvatarVideoDecoding;
  /** Optional: monotonic clock for avatar frame scheduling and clear/stall timers (defaults to `deps.now`). */
  avatarNow?(): number;
  /** Optional: reduced-motion check override (tests). */
  reducedMotion?(): boolean;
  /** Optional: the avatar's display mode kept on the device, overridden (tests). */
  readAvatarMode?(): AvatarDisplayMode | null;
  writeAvatarMode?(mode: AvatarDisplayMode): void;
  /** Optional: numeric-only avatar log sink (tests). */
  avatarLog?(line: string): void;
  /** Optional: fetches the avatar's poster through the hub (docs/assistant/voice.md 5.13 "Poster"); without it, none. */
  fetchAvatarPoster?(): Promise<AvatarPosterFetch | null>;
  /** Optional: decodes a poster into a displayable URL and its edge colour (tests stub it). */
  decodeAvatarPoster?(blob: Blob): Promise<{ url: string; backdrop: string | null; release(): void }>;
}

/** 1, 4 and 10 seconds before each of the three reconnects (docs/assistant/voice.md 1.2 M). */
export const RETRY_DELAYS = [1000, 4000, 10_000];
/** A connection that has not said `ready` by then is given up like a dropped one. */
export const READY_TIMEOUT = 15_000;
/** The user's caption stops counting as "hearing you" this long after it last changed. */
export const HEARING_QUIET = 2000;
export const IDLE_LIMIT = 600_000;
export const IDLE_CHECK = 30_000;
/** Longest the PCM of a reply cut here is dropped while the extension's `clear` has not come (#33179). */
export const PCM_CUT_MAX_MS = 2000;
const RUN_LIMIT = 20;

/** When a call that nothing happens in ends by itself (docs/assistant/voice.md 6.5). */
export function idleExpired(o: { now: number; lastActivity: number; openRuns: boolean; targetWorking: boolean; playing: boolean }): boolean {
  return !o.playing && !o.openRuns && !o.targetWorking && o.now - o.lastActivity >= IDLE_LIMIT;
}

/** The rates each extension said last: the next call records at them before `ready`. */
const formats = new Map<string, { inputRate: number; outputRate: number }>();

export class VoiceConversation {
  readonly mid: string;
  readonly sid: string;
  readonly extensionID: string;
  readonly manager?: string;
  private snap: VoiceSnapshot = {
    phase: { kind: "connecting" }, link: "live", captions: [], runs: [], askingID: null, features: [], notice: null, tools: [],
    muted: false, dismissed: [], resendable: [], mustTapToInterrupt: false,
    avatarNegotiated: false, avatarState: "starting", avatarShowing: false, avatarEnabled: true, avatarMode: null, avatarVideoSize: null, avatarFrameSize: null,
    avatarPosterState: "none", avatarPoster: null, avatarPosterBackdrop: null, avatarBackdrop: null,
  };
  private listeners = new Set<() => void>();
  private readonly deps: VoiceDeps;
  private readonly recent: VoiceLine[];
  private readonly callID?: string;
  private readonly contextPacket?: OutboundCallContextPacket;
  private uplink = new Uplink();
  private audio: VoiceAudio | null = null;
  private socket: VoiceSocket | null = null;
  /** Bumped by every socket: captions and late events of an older one stay apart. */
  private generation = 0;
  private attempt = 0;
  private ready = false;
  /** Whether the browser supports both H.264 Annex-B and Opus via WebCodecs, so `start.avatar` is sent. */
  private avatarOffered = false;
  /** Whether the active connection's `ready.features` includes `"avatar"` (typed binary frames on `/ws`). */
  private avatarNegotiated = false;
  private opus: AvatarOpusDecoding | null = null;
  private readonly avatar: VoiceAvatarController;
  /** Some connection of this start said `ready`: the extension is there, so a 404 after that is passing. */
  private everReady = false;
  /** The connection that last reported each run: only that one knows it (see `canResend`). */
  private runSeen = new Map<string, number>();
  private playing = false;
  /** Local barge-in (barge-in.ts): the user talking over the voice cuts it off here at once. */
  private readonly barge = new LocalBargeIn();
  /** The voice's PCM generation (#33179): bumped by a cut made here (Interrupt, local barge-in), so the PCM of the cut
   *  reply still on its way is dropped; `pcmAccepted` catches up with it once the extension's `clear` (its answer to the
   *  interrupt, after the last of that reply) or a new reply comes, or after PCM_CUT_MAX_MS whatever happens. */
  private pcmGen = 0;
  private pcmAccepted = 0;
  private hearing = false;
  private hearingTick = 0;
  private resolved = false;
  private started = false;
  private voiceChosen = false;
  private format: { inputRate: number; outputRate: number };
  private lastActivity: number;
  /** Bumped by every start and end: an await that comes back after it does nothing. */
  private epoch = 0;
  private timers = new Map<string, unknown>();
  /** What the speaker played of the reply arriving now, reported to the extension (`playout`, #33179). */
  private readonly playout = new PlayoutTracker();

  constructor(o: { mid: string; sid: string; extensionID: string; manager?: string; recent?: VoiceLine[]; callID?: string; contextPacket?: OutboundCallContextPacket; deps: VoiceDeps }) {
    this.mid = o.mid;
    this.callID = o.callID;
    this.contextPacket = o.contextPacket;
    this.sid = o.sid;
    this.extensionID = o.extensionID;
    this.manager = o.manager;
    this.recent = o.recent ?? [];
    this.deps = o.deps;
    this.format = formats.get(ownedSub(o.extensionID, o.manager)) ?? { inputRate: DEFAULT_INPUT_RATE, outputRate: DEFAULT_OUTPUT_RATE };
    this.lastActivity = o.deps.now();
    this.avatar = new VoiceAvatarController({
      avatarSocketURL: (token) => this.deps.avatarSocketURL?.(token) ?? null,
      openAvatarSocket: (url) => (this.deps.openAvatarSocket ? this.deps.openAvatarSocket(url) : (this.deps.openSocket(url) as unknown as AvatarSocketLike)),
      sendControl: (text) => {
        if (this.ready && this.socket && this.socket.readyState === 1) this.socket.send(text);
      },
      playhead: () => this.audio?.playhead?.() ?? null,
      outputLatency: () => this.audio?.outputLatency?.() ?? 0,
      makeVideoDecoder: this.deps.makeVideoDecoder,
      now: () => (this.deps.avatarNow ? this.deps.avatarNow() : this.deps.now()),
      setTimer: (fn, ms) => this.deps.setTimer(fn, ms),
      clearTimer: (id) => this.deps.clearTimer(id),
      reducedMotion: this.deps.reducedMotion,
      readMode: this.deps.readAvatarMode,
      writeMode: this.deps.writeAvatarMode,
      log: this.deps.avatarLog,
      onChange: () => this.syncAvatarSnapshot(),
      fetchPoster: this.deps.fetchAvatarPoster,
      posterCacheKey: ownedSub(o.extensionID, o.manager),
      decodePoster: this.deps.decodeAvatarPoster,
    });
    this.snap = { ...this.snap, ...this.avatar.getSnapshot() };
  }

  // ── what the page reads ──

  getSnapshot = (): VoiceSnapshot => this.snap;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  get over(): boolean {
    return this.snap.phase.kind === "ended";
  }

  /** The orb's levels now (read about 20 times a second, never stored in the snapshot). */
  levels(): { input: number; output: number } {
    return this.audio?.levels() ?? { input: 0, output: 0 };
  }

  /** Frames sent since the call began, and their bytes. */
  get sent(): { frames: number; bytes: number } {
    return { frames: this.uplink.sent, bytes: this.uplink.bytes };
  }

  // ── start and end ──

  /** Starts the call: the audio (made at once, inside the user's click), the microphone, the model, then the socket.
   *  Settles once the socket is being opened, or the call ended. */
  async begin(): Promise<void> {
    const epoch = ++this.epoch;
    this.generation++;
    this.started = false;
    this.attempt = 0;
    this.ready = false;
    this.everReady = false;
    this.set({ phase: { kind: "connecting" }, link: "live", notice: null });
    const uplink = (this.uplink = new Uplink());
    const audio = this.deps.audio(this.format.outputRate);
    this.audio = audio;
    try {
      await audio.start({
        inputRate: this.format.inputRate,
        muted: this.snap.muted,
        onFrame: (frame, rate, rms) => {
          if (epoch !== this.epoch) return;
          uplink.push(frame, rate);
          if (rms !== undefined && rate > 0) this.listenForBargeIn(rms, (frame.length / rate) * 1000);
        },
        onEvent: (e) => this.audioEvent(e, epoch),
      });
    } catch (e) {
      if (!this.current(epoch)) return;
      const reason = e instanceof VoiceAudioError ? e.reason : "failed";
      return this.end(reason === "permission" ? { kind: "permissionDenied" } : reason === "noMicrophone" ? { kind: "noMicrophone" } : { kind: "audioFailed" });
    }
    if (!this.current(epoch)) return;
    this.lastActivity = this.deps.now();
    if (!this.resolved) {
      const pick = await this.deps.resolveModel();
      if (!this.current(epoch)) return;
      if (!pick.ok) return this.end({ kind: "modelUnavailable", why: pick.why });
      this.set({ model: pick.model, ...(this.voiceChosen ? {} : { voice: this.deps.voice() }) });
      this.resolved = true;
    }
    // Run the bounded codec probe after mic permission and model resolution so the timeout never races a prompt.
    this.avatarOffered = this.deps.probeAvatar ? await this.deps.probeAvatar().catch(() => false) : false;
    if (!this.current(epoch)) return;
    this.started = true;
    this.watchIdle(epoch);
    this.connect();
  }

  /** Continue: picks an ended call up again, with its captions and its open runs (`history`, `resume`). */
  restart(): Promise<void> {
    if (!this.over) return Promise.resolve();
    return this.begin();
  }

  /** Ends the call: the socket, the microphone and the speaker go. */
  end(reason: VoiceEnd): void {
    if (this.over) return;
    this.epoch++;
    this.generation++;
    this.started = false;
    for (const id of this.timers.values()) this.deps.clearTimer(id);
    this.timers.clear();
    this.closeSocket();
    this.uplink.hold();
    this.closeOpusDecoder();
    this.avatar.onEnded();
    this.avatarNegotiated = false;
    this.audio?.stop();
    this.audio = null;
    this.ready = false;
    this.playing = false;
    this.hearing = false;
    this.set({ phase: { kind: "ended", end: reason }, tools: [], askingID: null, link: "live", mustTapToInterrupt: false, ...this.avatar.getSnapshot() });
  }

  // ── what the page does ──

  /** Type a line: the same as saying it. */
  say(text: string): void {
    const words = text.trim();
    if (!words || !this.ready || !this.socket) return;
    if (this.snap.notice?.code === "text_not_sent") this.set({ notice: null });
    this.socket.send(textFrame(words));
    this.lastActivity = this.deps.now();
  }

  /** Interrupt the voice: stops what it says (never the agent); what was queued is dropped here at once. */
  interruptSpeech(): void {
    if (!this.ready || !this.socket) return;
    this.reportPlayout(true); // what was heard of the reply cut off, before it is
    this.stopPlayout();
    this.socket.send(INTERRUPT_FRAME);
    this.opus?.reset();
    this.audio?.clear();
    this.avatar.onClear(undefined);
    this.barge.reset();
    // what of the cut reply is still on its way is not played (pcmGen)
    this.pcmGen++;
    this.after(PCM_CUT_MAX_MS, "pcm-cut", () => this.acceptPCM());
    this.lastActivity = this.deps.now();
  }

  /** A frame of the microphone at level `rms`, `ms` long: the user talking over the voice for long enough, while it
   *  plays and the microphone cancels echo, interrupts it here at once (barge-in.ts), as the Interrupt button does. */
  private listenForBargeIn(rms: number, ms: number): void {
    const armed = this.ready && this.playing && !this.snap.muted && this.audio?.cancelsEcho === true;
    if (this.barge.push(rms, ms, armed)) this.interruptSpeech();
  }

  /** Sends what the speaker played of the current reply when it moved (forced: before an interrupt or a clear). */
  private reportPlayout(force: boolean): void {
    const report = this.playout.report(this.audio?.pending?.() ?? 0, force);
    if (report && this.ready && this.socket) this.socket.send(playoutFrame(report.replyID, report.playedMs));
  }

  /** Reports the current reply's playout every PLAYOUT_REPORT_MS while it still has audio to play, and once played out. */
  private watchPlayout(): void {
    if (!this.playout.active || this.timers.has("playout")) return;
    const tick = () => {
      this.reportPlayout(false);
      if ((this.audio?.pending?.() ?? 0) > 0) this.after(PLAYOUT_REPORT_MS, "playout", tick);
    };
    this.after(PLAYOUT_REPORT_MS, "playout", tick);
  }

  /** Nothing more is reported of the current reply (cleared, interrupted, or the connection went). */
  private stopPlayout(): void {
    this.cancel("playout");
    this.playout.reset();
  }

  /** The cut reply's PCM is over: what comes now is played. */
  private acceptPCM(): void {
    this.cancel("pcm-cut");
    this.pcmAccepted = this.pcmGen;
  }

  /** The page could not show the avatar's poster at `url`: the call's own avatar instead. */
  avatarPosterBroken(url: string): void {
    this.avatar.posterBroken(url);
  }

  /** The avatar's display mode, kept on the device: Full screen, Side by side, or Voice only (no video). */
  setAvatarMode(mode: AvatarDisplayMode): void {
    this.avatar.setMode(mode);
  }

  /** Reports whether the main avatar panel or PiP window is visible and attaches its canvas. */
  setAvatarSurface(kind: AvatarSurfaceKind, visible: boolean, canvas: HTMLCanvasElement | null, win: Window | null = null): void {
    this.avatar.setSurface(kind, visible, canvas, win);
  }

  /** Re-evaluates reduced-motion preference on the avatar view. */
  refreshAvatarVisibility(): void {
    this.avatar.refreshVisibility();
  }

  /** Advances the avatar frame scheduler by one tick (primarily for deterministic tests). */
  tickAvatar(): void {
    this.avatar.tick();
  }

  /** Number of decoded video frames currently buffered (tests). */
  get avatarPendingFrames(): number {
    return this.avatar.pendingFrames;
  }

  /** Whether `/avatar/ws` is currently open (tests). */
  get avatarSocketOpen(): boolean {
    return this.avatar.socketOpen;
  }

  setMuted(on: boolean): void {
    if (on === this.snap.muted) return;
    this.audio?.setMuted(on);
    this.set({ muted: on });
  }

  /** Whether Resend / Clear and Send / Send Anyway can go for a run: refused, and reported by the connection that is up
   *  now. A reconnect rebuilds only the open runs, so after one the extension no longer knows a refused run. */
  canResend(runID: string): boolean {
    const run = this.snap.runs.find((r) => r.id === runID);
    return run !== undefined && this.knows(run, this.snap.features);
  }

  /** `run` can go again on this connection. One the user-speech gate held back (`unprompted`) only with an extension
   *  that keeps it (`speech_gate`, #5904), and only with a task: the extension keeps none without one, and an older
   *  extension none at all, so a resend would do nothing. */
  private knows(run: VoiceRun, features: readonly string[]): boolean {
    if (!this.ready || !this.socket || run.state !== "refused" || this.runSeen.get(run.id) !== this.generation) return false;
    return run.code !== "unprompted" || (run.resendable === true && run.task.trim() !== "" && features.includes(SPEECH_GATE_FEATURE));
  }

  /** Resend / Clear and Send / Send Anyway a refused run, under its id; `clearingDraft` hands the hub's `clearable` back. */
  resend(runID: string, clearingDraft = false): boolean {
    const run = this.snap.runs.find((r) => r.id === runID);
    if (!run || !this.canResend(runID) || !this.socket) return false;
    if (clearingDraft && !run.clearable) return false;
    this.socket.send(resendFrame(runID, clearingDraft ? run.clearable : undefined));
    this.lastActivity = this.deps.now();
    return true;
  }

  /** Never Mind on what did not go: its line goes away. */
  dismiss(runID: string): void {
    if (!this.snap.dismissed.includes(runID)) this.set({ dismissed: [...this.snap.dismissed, runID] });
  }

  /** Another voice: a new connection that picks the call up where it was. */
  changeVoice(voice: string | undefined): void {
    this.voiceChosen = true;
    if (voice === this.snap.voice) return;
    this.set({ voice });
    this.reopen();
  }

  cue(cue: VoiceCue): void {
    this.audio?.cue(cue);
  }

  /** What `start` says now: the target, the conversation's last turns, whether the microphone cancels echo, the
   *  user-speech gate (always on: the web has no switch; said, it tells the extension this page has Send anyway, #5904),
   *  and when it picks up again the captions so far and the runs not over yet, each as last reported. */
  startFrame(): VoiceStart {
    return {
      model: this.snap.model, voice: this.snap.voice, target: { machine_id: this.mid, session_id: this.sid }, recent: this.recent,
      history: historyOf(this.snap.captions), resume: this.snap.runs.filter((r) => runOpen(r.state)), echoCancellation: this.audio?.cancelsEcho,
      speechGate: true,
      ...(this.avatarOffered ? { avatar: AVATAR_OFFER } : {}),
      ...(this.callID ? { mode: "call" as const, callID: this.callID, ...(this.contextPacket ? { contextPacket: this.contextPacket } : {}) } : {}),
    };
  }

  // ── the socket ──

  private connect(): void {
    const url = this.deps.socketURL();
    if (!url) return this.end({ kind: "signedOut" });
    this.closeSocket();
    const generation = ++this.generation;
    this.ready = false;
    // A new connection is a new conversation with the extension, which reports again what still holds.
    this.set({ link: "live", askingID: null, notice: null, mustTapToInterrupt: false });
    let opened = false;
    const sock = this.deps.openSocket(url);
    sock.binaryType = "arraybuffer";
    this.socket = sock;
    sock.onopen = () => {
      if (generation !== this.generation || this.over) return;
      opened = true;
      sock.send(startFrame(this.startFrame()));
    };
    sock.onmessage = (ev) => this.received(ev.data, generation);
    sock.onclose = () => {
      if (generation !== this.generation || this.over) return;
      this.socket = null;
      void this.dropped(generation, opened);
    };
    this.after(READY_TIMEOUT, "ready", () => {
      if (this.generation !== generation || this.ready || this.over) return;
      this.closeSocket();
      void this.dropped(generation, true);
    });
  }

  /** A new connection now, not counted as a reconnect (another voice). */
  private reopen(): void {
    if (this.over || !this.started) return;
    this.cancel("ready");
    this.cancel("retry");
    this.closeSocket();
    this.ready = false;
    this.avatarNegotiated = false;
    this.opus?.reset();
    this.avatar.onDisconnected();
    this.uplink.hold();
    this.dropSpeech();
    this.attempt = 0;
    this.set({ phase: { kind: "connecting" } });
    this.connect();
  }

  private closeSocket(): void {
    const s = this.socket;
    this.socket = null;
    if (!s) return;
    s.onopen = s.onmessage = s.onclose = null;
    try {
      s.close(1000);
    } catch {
      // already closing
    }
  }

  private received(data: unknown, generation: number): void {
    if (generation !== this.generation || this.over) return;
    if (typeof data === "string") {
      const frame = parseFrame(data);
      if (frame) this.handle(frame);
    } else if (data instanceof ArrayBuffer && this.ready) {
      // PCM of a reply cut here (interruptSpeech) still on its way is dropped; the avatar's Opus has its own gen
      const cut = this.pcmAccepted !== this.pcmGen;
      if (!this.avatarNegotiated) {
        if (cut) return;
        this.audio?.play(data, this.format.outputRate);
        this.playout.add(data.byteLength / 2 / this.format.outputRate);
        this.watchPlayout();
        return;
      }
      const parsed = parseAvatarAudioFrame(data);
      if (parsed.kind === "pcm") {
        if (cut) return;
        this.avatar.onVoiceAsPCM();
        this.audio?.play(parsed.pcm, this.format.outputRate);
      } else if (parsed.kind === "opus") {
        const { stamp } = parsed.packet;
        if (stamp.gen !== AVATAR_IDLE_GENERATION && stamp.gen <= this.avatar.cut) return;
        this.avatar.onVoiceArrived(stamp);
        this.ensureOpusDecoder().decode(parsed.packet);
      }
    }
  }

  /** The socket went away: three tries, 1, 4 and 10 seconds apart, each with `history` and `resume`; then Continue. A
   *  handshake the hub refused for good is not tried again. */
  private async dropped(generation: number, opened: boolean): Promise<void> {
    if (generation !== this.generation || this.over) return;
    this.cancel("ready");
    this.ready = false;
    this.avatarNegotiated = false;
    this.opus?.reset();
    this.avatar.onDisconnected();
    this.uplink.hold();
    this.dropSpeech();
    this.set({ tools: [], mustTapToInterrupt: false });
    if (!opened) {
      const status = await this.deps.probe();
      if (generation !== this.generation || this.over) return;
      if (status !== null && this.refusedForGood(status)) return this.end({ kind: "rejected", status });
    }
    this.attempt++;
    if (this.attempt > RETRY_DELAYS.length) return this.end({ kind: "lost" });
    this.set({ phase: { kind: "reconnecting", attempt: this.attempt } });
    this.audio?.cue("reconnecting");
    this.after(RETRY_DELAYS[this.attempt - 1], "retry", () => {
      if (this.generation === generation && !this.over) this.connect();
    });
  }

  /** 401 and 403 always end it; 404 only while no connection of this start was ready (after that the hub answers 404
   *  while it applies the extension again: a setting changed, switched off and on, an upgrade). */
  private refusedForGood(status: number): boolean {
    return status === 401 || status === 403 || (status === 404 && !this.everReady);
  }

  /** What the voice of a connection that went away still had to say is stale. */
  private dropSpeech(): void {
    this.stopPlayout();
    this.audio?.clear();
    this.barge.reset();
    this.acceptPCM();
    this.playing = false;
    this.hearing = false;
  }

  private handle(frame: VoiceFrame): void {
    switch (frame.type) {
      case "ready":
        return this.becomeReady(frame.ready);
      case "clear":
        this.reportPlayout(true); // what was heard of the reply the extension cut off
        this.stopPlayout();
        this.opus?.reset();
        this.audio?.clear();
        this.avatar.onClear(frame.gen);
        this.barge.reset();
        this.acceptPCM(); // what comes after the extension's clear is not the reply that was cut
        return;
      case "transcript":
        return this.caption(frame.transcript);
      case "tool": {
        const tools = this.snap.tools;
        if (frame.done) this.set({ tools: tools.filter((x) => x.id !== frame.id) });
        else if (tools.some((x) => x.id === frame.id)) this.set({ tools: tools.map((x) => (x.id === frame.id ? { ...x, label: frame.label } : x)) });
        else this.set({ tools: [...tools, { id: frame.id, label: frame.label }] });
        return;
      }
      case "run":
        return this.update(frame.run);
      case "ask": {
        const { ask } = frame;
        if (ask.state === "asking") this.set({ askingID: ask.interactionID });
        else if ((ask.state === "answered" || ask.state === "released") && this.snap.askingID === ask.interactionID) this.set({ askingID: null });
        return;
      }
      case "link":
        if (frame.state === "reconnecting" && this.snap.link !== "reconnecting") this.audio?.cue("reconnecting");
        this.set({ link: frame.state });
        return;
      case "reply":
        if (frame.state === "start") {
          this.acceptPCM(); // a new reply: not the one cut here
          this.stopPlayout();
          this.playout.begin(this.snap.features.includes(PLAYOUT_FEATURE) && !this.avatarNegotiated ? frame.id : undefined);
        }
        if (this.ready) {
          this.audio?.reply?.(frame.state === "start");
          if (frame.state === "end") this.avatar.onReplyEnded(this.playing);
        }
        return;
      case "avatar":
        this.avatar.onStatus(frame.avatar);
        return;
      case "error":
        if (frame.failure.fatal) this.end({ kind: "failed", code: frame.failure.code, message: frame.failure.message });
        else this.set({ notice: frame.failure });
        return;
    }
  }

  /** The extension is connected upstream: the microphone's held audio goes out, at the rate it asked for. */
  private becomeReady(r: VoiceReady): void {
    const sock = this.socket;
    if (this.ready || !sock) return;
    // The web has no protocol 1 client: an older extension would hand everything to the main conversation instead of
    // the one the call was opened from.
    if (r.protocol < 2 || (r.target && (r.target.machineID !== this.mid || r.target.sessionID !== this.sid))) return this.end({ kind: "incompatible" });
    this.cancel("ready");
    if (r.inputRate !== this.format.inputRate) this.audio?.setInputRate(r.inputRate);
    this.format = { inputRate: r.inputRate, outputRate: r.outputRate };
    formats.set(ownedSub(this.extensionID, this.manager), this.format);
    this.ready = true;
    this.everReady = true;
    this.attempt = 0;
    this.avatarNegotiated = r.features.includes(AVATAR_FEATURE);
    this.opus?.reset();
    this.uplink.open(r.inputRate, (bytes) => {
      if (sock.readyState === 1) sock.send(bytes);
    });
    this.lastActivity = this.deps.now();
    this.avatar.onReady(r);
    this.set({ features: r.features, target: r.target ?? this.snap.target,
      mustTapToInterrupt: r.streamingTTS === true && this.audio?.cancelsEcho === false,
      ...this.avatar.getSnapshot() });
    this.refreshPhase();
  }

  private caption(t: { id: string; role: string; text: string; final: boolean; before?: string }): void {
    const captions = mergeCaption(this.snap.captions, t, this.generation);
    this.lastActivity = this.deps.now();
    if (t.role === "user") {
      this.hearing = !t.final;
      const tick = ++this.hearingTick;
      if (this.hearing) {
        this.after(HEARING_QUIET, "hearing", () => {
          if (this.hearingTick !== tick) return;
          this.hearing = false;
          this.refreshPhase();
        });
      } else {
        this.cancel("hearing");
      }
    }
    if (captions !== this.snap.captions) this.set({ captions });
    this.refreshPhase();
  }

  private update(run: VoiceRun): void {
    this.runSeen.set(run.id, this.generation);
    const runs = this.snap.runs;
    const at = runs.findIndex((r) => r.id === run.id);
    if (at >= 0) {
      const next = runs.slice();
      next[at] = run;
      return this.set({ runs: next });
    }
    const next = [...runs, run];
    while (next.length > RUN_LIMIT) {
      const i = Math.max(0, next.findIndex((r) => !runOpen(r.state)));
      this.runSeen.delete(next[i].id);
      next.splice(i, 1);
    }
    this.set({ runs: next });
  }

  private refreshPhase(): void {
    if (!this.ready || this.over) return;
    const state: VoiceLiveState = this.playing ? "speaking" : this.hearing ? "hearing" : "listening";
    const was = this.snap.phase;
    if (was.kind === "live" && was.state === state) return;
    // connected (again): a cue up, as the phone plays
    if (was.kind !== "live") this.audio?.cue("ready");
    this.set({ phase: { kind: "live", state } });
  }

  // ── audio and timers ──

  private audioEvent(e: VoiceAudioEvent, epoch: number): void {
    if (!this.current(epoch)) return;
    switch (e.kind) {
      case "playing":
        this.playing = e.on;
        this.avatar.onAudioPlaying(e.on);
        if (e.on) this.lastActivity = this.deps.now();
        this.refreshPhase();
        return;
      case "interrupted":
        return this.end({ kind: "interrupted" });
      case "failed":
        return this.end({ kind: "audioFailed" });
    }
  }

  /** Whether the bound conversation works or waits on the user: a call is not idle then. */
  private targetBusy(): boolean {
    const s = this.deps.session();
    return s?.state === "working" || s?.state === "needs_you" || s?.status === "working";
  }

  private watchIdle(epoch: number): void {
    const tick = () => {
      if (!this.current(epoch)) return;
      if (idleExpired({ now: this.deps.now(), lastActivity: this.lastActivity, openRuns: this.snap.runs.some((r) => runOpen(r.state)), targetWorking: this.targetBusy(), playing: this.playing })) {
        return this.end({ kind: "idle" });
      }
      this.after(IDLE_CHECK, "idle", tick);
    };
    this.after(IDLE_CHECK, "idle", tick);
  }

  /** Runs `fn` after `ms` on the call's clock, replacing the timer of the same name. */
  private after(ms: number, name: string, fn: () => void): void {
    this.cancel(name);
    this.timers.set(name, this.deps.setTimer(() => {
      this.timers.delete(name);
      fn();
    }, ms));
  }

  private cancel(name: string): void {
    const id = this.timers.get(name);
    if (id === undefined) return;
    this.deps.clearTimer(id);
    this.timers.delete(name);
  }

  private current(epoch: number): boolean {
    return epoch === this.epoch && !this.over;
  }

  private ensureOpusDecoder(): AvatarOpusDecoding {
    if (this.opus) return this.opus;
    const onAudio = (samples: Float32Array<ArrayBuffer>, rate: number, stamp: AvatarMediaStamp) => {
      if (this.over || !this.ready || !this.avatarNegotiated) return;
      if (stamp.gen !== AVATAR_IDLE_GENERATION && stamp.gen <= this.avatar.cut) return;
      this.audio?.playFloat?.(samples, rate, stamp);
    };
    this.opus = this.deps.makeOpusDecoder
      ? this.deps.makeOpusDecoder(onAudio)
      : new AvatarOpusDecoder(onAudio, undefined, this.deps.avatarLog);
    return this.opus;
  }

  private closeOpusDecoder(): void {
    const dec = this.opus;
    this.opus = null;
    if (!dec) return;
    try {
      dec.close();
    } catch {
      // already closed
    }
  }

  private syncAvatarSnapshot(): void {
    this.set(this.avatar.getSnapshot());
  }

  private set(patch: Partial<VoiceSnapshot>): void {
    const next = { ...this.snap, ...patch };
    const resendable = next.runs.filter((r) => this.knows(r, next.features)).map((r) => r.id);
    next.resendable = sameList(resendable, this.snap.resendable) ? this.snap.resendable : resendable;
    if (shallowSame(next, this.snap)) return;
    this.snap = next;
    this.listeners.forEach((l) => l());
  }
}

function sameList(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((x, i) => x === b[i]);
}

function shallowSame(a: VoiceSnapshot, b: VoiceSnapshot): boolean {
  return (Object.keys(a) as (keyof VoiceSnapshot)[]).every((k) => Object.is(a[k], b[k])) && Object.keys(b).length === Object.keys(a).length;
}
