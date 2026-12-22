// The voice extension's socket frames, read and written (docs/assistant/voice.md 3: protocol 2; their types are in
// wire.ts). As iOS's VoiceWire.swift: an unknown frame comes back as `other`, a missing or odd field falls back to its
// default, so a newer extension never breaks an older page. Only a call uses them, so they load with its code
// (call-stack.ts, #3461), not with the first screen.
import { otherManager } from "../../lib/manager-choice";
import { AVATAR_VIDEO_CALL_PARAM, type AvatarVideoSize } from "./avatar-wire";
import {
  DEFAULT_INPUT_RATE, DEFAULT_OUTPUT_RATE,
  type VoiceAvatarReady, type VoiceFrame, type VoiceStart, type VoiceTargetInfo,
} from "./wire";

const str = (v: unknown): string | undefined => (typeof v === "string" ? v : undefined);
const nonEmpty = (v: unknown): string | undefined => {
  const s = str(v);
  return s ? s : undefined;
};
const nonBlank = (v: unknown): string | undefined => {
  const s = str(v)?.trim();
  return s ? s : undefined;
};
/** A whole number; anything else (a fraction, a string, too large) takes the default. */
const whole = (v: unknown): number | undefined => (typeof v === "number" && Number.isSafeInteger(v) ? v : undefined);
/** A rate must yield at least one sample per 20 ms frame (50 Hz) and stay below a million. */
const rate = (v: unknown): number | undefined => (typeof v === "number" && Number.isFinite(v) && v >= 50 && v < 1_000_000 ? Math.floor(v) : undefined);

/** An unsigned 32-bit whole number (generation counter). */
const uint32 = (v: unknown): number | undefined =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= 0 && v <= 0xffff_ffff ? v : undefined;

function readyAvatar(v: unknown): VoiceAvatarReady | undefined {
  if (!v || typeof v !== "object" || Array.isArray(v)) return undefined;
  const a = v as Record<string, unknown>;
  const token = nonBlank(a.token);
  const state = nonBlank(a.state);
  if (!token || !state) return undefined;
  return { state, token, reason: nonBlank(a.reason), poster: posterVersion(a.poster), video: videoSize(a.video) };
}

/** The video's size to expect (`video: {width, height}`, docs/assistant/voice.md 5.13): whole pixels from 1 to 8192;
 *  anything else is no size said. */
function videoSize(v: unknown): AvatarVideoSize | undefined {
  if (!v || typeof v !== "object" || Array.isArray(v)) return undefined;
  const { width, height } = v as Record<string, unknown>;
  const ok = (n: unknown): n is number => typeof n === "number" && Number.isInteger(n) && n > 0 && n <= 8192;
  return ok(width) && ok(height) ? { width, height } : undefined;
}

/** The avatar's poster version (docs/assistant/voice.md 5.13 "Poster"); anything else is no poster. */
function posterVersion(v: unknown): string | undefined {
  return typeof v === "string" && /^[0-9A-Za-z_-]{1,64}$/.test(v) ? v : undefined;
}

function target(v: unknown): VoiceTargetInfo | undefined {
  if (!v || typeof v !== "object" || Array.isArray(v)) return undefined;
  const t = v as Record<string, unknown>;
  const machineID = nonBlank(t.machine_id), sessionID = nonBlank(t.session_id);
  if (machineID === undefined || sessionID === undefined) return undefined;
  return { machineID, sessionID, kind: str(t.kind), title: str(t.title), agentLabel: str(t.agent_label), machineName: str(t.machine_name) };
}

/** One text frame from the extension; null when it is not a JSON object with a string "type". */
export function parseFrame(text: string): VoiceFrame | null {
  let o: Record<string, unknown>;
  try {
    const v: unknown = JSON.parse(text);
    if (!v || typeof v !== "object" || Array.isArray(v)) return null;
    o = v as Record<string, unknown>;
  } catch {
    return null;
  }
  const type = str(o.type);
  if (type === undefined) return null;
  switch (type) {
    case "ready": {
      const protocol = whole(o.protocol);
      return {
        type,
        ready: {
          protocol: protocol !== undefined && protocol > 0 ? protocol : 1,
          features: Array.isArray(o.features) ? o.features.filter((f): f is string => typeof f === "string") : [],
          inputRate: rate(o.input_rate) ?? DEFAULT_INPUT_RATE,
          outputRate: rate(o.output_rate) ?? DEFAULT_OUTPUT_RATE,
          model: str(o.model),
          voice: str(o.voice),
          target: target(o.target),
          streamingTTS: typeof o.streaming_tts === "boolean" ? o.streaming_tts : undefined,
          avatar: readyAvatar(o.avatar),
        },
      };
    }
    case "clear": {
      const gen = uint32(o.gen);
      return gen !== undefined ? { type, gen } : { type };
    }
    case "transcript":
      return { type, transcript: { id: str(o.id) ?? "", role: str(o.role) ?? "", text: str(o.text) ?? "", final: o.final === true, before: nonBlank(o.before) } };
    case "tool":
      return { type, id: str(o.id) ?? "", label: str(o.label) ?? "", done: o.done === true };
    case "run": {
      const id = nonBlank(o.id);
      if (!id) return { type: "other", name: type };
      const started = o.started_at;
      const seq = whole(o.base_seq);
      return {
        type,
        run: {
          id,
          task: str(o.task) ?? "",
          state: str(o.state) ?? "",
          msgIDs: Array.isArray(o.msg_ids) ? o.msg_ids.filter((m): m is string => typeof m === "string") : [],
          baseSeq: seq !== undefined && seq >= 0 ? seq : 0,
          startedAt: (typeof started === "string" && started) || (typeof started === "number" && Number.isFinite(started)) ? started : undefined,
          code: str(o.code),
          message: str(o.message),
          draft: str(o.draft),
          clearable: nonEmpty(o.clearable),
          resendable: o.resendable === true ? true : undefined,
        },
      };
    }
    case "ask": {
      const id = nonBlank(o.interaction_id);
      if (!id) return { type: "other", name: type };
      return { type, ask: { interactionID: id, state: str(o.state) ?? "", by: str(o.by) } };
    }
    case "link":
      return { type, state: str(o.state) ?? "" };
    case "reply": {
      const state = str(o.state);
      if (state !== "start" && state !== "end") return { type: "other", name: type };
      return Number.isSafeInteger(o.id) && (o.id as number) > 0 ? { type, state, id: o.id as number } : { type, state };
    }
    case "avatar": {
      const state = nonBlank(o.state);
      return state ? { type, avatar: { state, reason: nonBlank(o.reason), poster: posterVersion(o.poster), video: videoSize(o.video) } } : { type: "other", name: type };
    }
    case "error":
      return { type, failure: { code: nonBlank(o.code), message: str(o.message) ?? "", fatal: o.fatal === true } };
    default:
      return { type: "other", name: type };
  }
}

/** Text frames the page sends. Keys in a fixed order, absent fields left out. */
export function startFrame(s: VoiceStart): string {
  const frame: Record<string, unknown> = { type: "start", protocol: 2 };
  if (s.model) frame.model = s.model;
  if (s.voice) frame.voice = s.voice;
  frame.target = { machine_id: s.target.machine_id, session_id: s.target.session_id };
  if (s.recent?.length) frame.recent = s.recent;
  if (s.history?.length) frame.history = s.history;
  if (s.resume?.length) {
    frame.resume = {
      runs: s.resume.map((r) => ({
        id: r.id, msg_ids: r.msgIDs, task: r.task, base_seq: r.baseSeq,
        // returned unchanged: a string stays a string, a number a number
        ...(r.startedAt !== undefined ? { started_at: r.startedAt } : {}),
        state: r.state,
      })),
    };
  }
  if (s.echoCancellation !== undefined) frame.echo_cancellation = s.echoCancellation;
  if (s.speechGate !== undefined) frame.speech_gate = s.speechGate;
  if (s.avatar) frame.avatar = { video: [...s.avatar.video], audio: [...s.avatar.audio] };
  if (s.mode) frame.mode = s.mode;
  if (s.callID) frame.call_id = s.callID;
  if (s.contextPacket) frame.context_packet = s.contextPacket;
  return JSON.stringify(frame);
}

/** Tells the extension whether the call video UI is currently visible (`avatar_view`, docs/assistant/voice.md 5.13). */
export function avatarViewFrame(on: boolean): string {
  return JSON.stringify({ type: "avatar_view", on });
}

/** Stops what the voice is saying (never the agent). */
export const INTERRUPT_FRAME = JSON.stringify({ type: "interrupt" });

/** What the speaker played of reply `replyID`, in milliseconds (`playout`, docs/assistant/voice.md 3.2). */
export function playoutFrame(replyID: number, playedMs: number): string {
  return JSON.stringify({ type: "playout", reply_id: replyID, played_ms: playedMs });
}

/** Says a sentence by typing it: the same as speaking it. */
export function textFrame(text: string): string {
  return JSON.stringify({ type: "text", text });
}

/** Sends again a run a 409 refused, under the same id. `clearDraft`: the line in the agent's input box the node is to
 *  clear first (`run.clearable`, checked against what is there). */
export function resendFrame(id: string, clearDraft?: string): string {
  return JSON.stringify(clearDraft ? { type: "resend", id, clear_draft: clearDraft } : { type: "resend", id });
}

function cleanPrefix(raw: string): string {
  const trimmed = raw.trim().replace(/^\/+|\/+$/g, "");
  return trimmed ? `/${trimmed}` : "";
}

/** The call's socket: the extension's `/ws` under the hub's extension routes, on this page's own origin and sub-path
 *  (tokenless; callers sign via `openSignedSocket` before upgrading). When the extension runs on a non-default manager,
 *  `?manager=` routes the WebSocket to that manager (docs/protocol/protocol.md "Per-manager routing"). */
export function voiceSocketURL(loc: { protocol: string; host: string }, base: string, root: string, extensionID: string, manager?: string): string {
  const scheme = loc.protocol === "https:" ? "wss:" : "ws:";
  const other = otherManager(manager);
  const query = other ? `?manager=${encodeURIComponent(other)}` : "";
  return `${scheme}//${loc.host}${cleanPrefix(base)}/api/v1${cleanPrefix(root)}/${encodeURIComponent(extensionID)}/ws${query}`;
}

/** The call's avatar video socket (`/avatar/ws?call=<ready.avatar.token>`, plus `&manager=` on non-default managers). */
export function avatarVideoSocketURL(
  loc: { protocol: string; host: string },
  base: string,
  root: string,
  extensionID: string,
  callToken: string,
  manager?: string,
): string {
  const scheme = loc.protocol === "https:" ? "wss:" : "ws:";
  const params = new URLSearchParams();
  params.set(AVATAR_VIDEO_CALL_PARAM, callToken);
  const other = otherManager(manager);
  if (other) params.set("manager", other);
  return `${scheme}//${loc.host}${cleanPrefix(base)}/api/v1${cleanPrefix(root)}/${encodeURIComponent(extensionID)}/avatar/ws?${params.toString()}`;
}
