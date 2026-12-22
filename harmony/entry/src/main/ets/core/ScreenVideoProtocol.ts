/**
 * Binary wire protocol codec, Annex-B NAL helpers, close-code mapping, quality tier ladder,
 * viewer polish helpers, and abstract `ScreenVideoSurfaceDecoder` interface for HarmonyOS
 * hardware screen video (`docs/extensions/computer-use.md` "Live screen video (#3954)").
 *
 * Pure TypeScript with zero ArkUI / `@kit.*` dependencies so host `node --test` suites
 * can import and test directly.
 */

export const SCREEN_VIDEO_PROTOCOL_VERSION: number = 1;
export const SCREEN_VIDEO_MAX_MESSAGE_BYTES: number = 4 * 1024 * 1024;
export const SCREEN_VIDEO_LOADING_DELAY_MS: number = 350;

export const SCREEN_VIDEO_MSG_HELLO: number = 1;
export const SCREEN_VIDEO_MSG_FORMAT: number = 2;
export const SCREEN_VIDEO_MSG_FRAME: number = 3;
export const SCREEN_VIDEO_MSG_HEARTBEAT: number = 4;
export const SCREEN_VIDEO_MSG_PAUSED: number = 5;
export const SCREEN_VIDEO_MSG_RESUMED: number = 6;
export const SCREEN_VIDEO_MSG_TIMING: number = 7;
export const SCREEN_VIDEO_MSG_ENCODING: number = 8;

export const SCREEN_VIDEO_MSG_START: number = 16;
export const SCREEN_VIDEO_MSG_REPORT: number = 17;
export const SCREEN_VIDEO_MSG_KEYFRAME: number = 18;
export const SCREEN_VIDEO_MSG_UPDATE: number = 19;

export const SCREEN_VIDEO_FRAME_FLAG_KEYFRAME: number = 1;
export const SCREEN_VIDEO_FRAME_FLAG_REFINEMENT: number = 2;

export const SCREEN_VIDEO_REPORT_FLAG_DECODING_ERROR: number = 1;

export const SCREEN_VIDEO_DECODER_FLAG_KEYFRAME: number = 1;
export const SCREEN_VIDEO_DECODER_FLAG_REFINEMENT: number = 2;
export const SCREEN_VIDEO_DECODER_FLAG_CODEC_CONFIG: number = 4;

export const SCREEN_VIDEO_CLOSE_NOT_SIGNED_IN: number = 4403;
export const SCREEN_VIDEO_CLOSE_SESSION_GONE: number = 4410;
export const SCREEN_VIDEO_CLOSE_BUSY: number = 4429;
export const SCREEN_VIDEO_CLOSE_UNAVAILABLE: number = 4503;

export type ScreenVideoFallbackKind = 'none' | 'lost' | 'locked' | 'not_allowed' | 'busy' | 'unavailable';
export type ScreenVideoQualityBias = 'auto' | 'sharper' | 'smoother';
export type ScreenVideoNetworkKind = 'wifi' | 'cellular' | 'low_data';

export interface ScreenVideoAdvertiseInfo {
  readonly version: number;
  readonly codecs: string[];
  readonly permission: string;
  readonly asked: boolean;
  readonly x264: string;
}

export interface ScreenVideoCloseInfo {
  readonly code: number;
  readonly httpStatus: number;
  readonly reasonCode: string;
  readonly fallback: ScreenVideoFallbackKind;
  readonly retryable: boolean;
}

export interface ScreenVideoPathInfo {
  readonly kind: string;
  readonly via: string;
  readonly min_rtt_ms?: number;
}

export interface ScreenVideoStartMessage {
  readonly display?: number;
  readonly max_size: number;
  readonly fps: number;
  readonly max_kbps: number;
  readonly codecs: string[];
  readonly scale?: number;
  readonly min_kbps?: number;
  readonly target_kbps?: number;
  readonly path?: ScreenVideoPathInfo;
}

export interface ScreenVideoUpdateMessage {
  readonly display?: number;
  readonly max_size?: number;
  readonly fps?: number;
  readonly max_kbps?: number;
  readonly kbps?: number;
  readonly codecs?: string[];
  readonly paused?: boolean;
  readonly scale?: number;
  readonly min_kbps?: number;
  readonly target_kbps?: number;
  readonly path?: ScreenVideoPathInfo;
}

export interface ScreenVideoHelloMessage {
  readonly version: number;
  readonly codec: string;
  readonly display: number;
  readonly width: number;
  readonly height: number;
  readonly rect?: number[];
  readonly features?: string[];
  readonly points?: number[];
  readonly pixels?: number[];
  readonly encoder?: string;
  readonly fallback?: string;
}

export interface ScreenVideoFormatMessage {
  readonly parameterSets: Uint8Array[];
}

export interface ScreenVideoFrameMessage {
  readonly number: number;
  readonly captureMicros: number;
  readonly flags: number;
  readonly sample: Uint8Array;
}

export interface ScreenVideoReceiverReport {
  readonly lastFrame: number;
  readonly captureMicros: number;
  readonly arrivalMicros: number;
  readonly bytesSinceLast: number;
  readonly flags: number;
}

export interface ScreenVideoHeartbeatMessage {
  readonly last: number;
}

export interface ScreenVideoPausedMessage {
  readonly reason: string;
}

export interface ScreenVideoTimingMessage {
  readonly capture_ms?: number;
  readonly encode_ms?: number;
  readonly network_ms?: number;
  readonly kbps: number;
  readonly fps: number;
  readonly target_kbps?: number;
  readonly skipped?: number;
  readonly blocked_ms?: number;
  readonly pending?: number;
}

export interface ScreenVideoEncodingMessage {
  readonly width: number;
  readonly height: number;
  readonly fps: number;
  readonly scale?: number;
  readonly min_kbps: number;
  readonly max_kbps: number;
}

export interface ScreenVideoRawMessage {
  readonly type: number;
  readonly body: Uint8Array;
}

export type ScreenVideoDecodedMessage =
  | { readonly kind: 'hello'; readonly hello: ScreenVideoHelloMessage }
  | { readonly kind: 'format'; readonly format: ScreenVideoFormatMessage }
  | { readonly kind: 'frame'; readonly frame: ScreenVideoFrameMessage }
  | { readonly kind: 'heartbeat'; readonly heartbeat: ScreenVideoHeartbeatMessage }
  | { readonly kind: 'paused'; readonly paused: ScreenVideoPausedMessage }
  | { readonly kind: 'resumed' }
  | { readonly kind: 'timing'; readonly timing: ScreenVideoTimingMessage }
  | { readonly kind: 'encoding'; readonly encoding: ScreenVideoEncodingMessage }
  | { readonly kind: 'start'; readonly start: ScreenVideoStartMessage }
  | { readonly kind: 'report'; readonly report: ScreenVideoReceiverReport }
  | { readonly kind: 'keyframe' }
  | { readonly kind: 'update'; readonly update: ScreenVideoUpdateMessage }
  | { readonly kind: 'unknown'; readonly type: number; readonly body: Uint8Array };

export interface ScreenVideoBudget {
  readonly maxKbps: number;
  readonly fps: number;
  readonly maxScale?: number;
  readonly idleRefinement: boolean;
}

export interface ScreenVideoTier {
  readonly scale: number;
  readonly fps: number;
  readonly width: number;
  readonly height: number;
  readonly minKbps: number;
  readonly maxKbps: number;
  readonly pixelsPerPoint: number;
}

export interface ScreenVideoDecoderStats {
  readonly decodedFrames: number;
  readonly droppedFrames: number;
  readonly lastDecodeMs: number;
  readonly avgDecodeMs: number;
  readonly codec: string;
  readonly width: number;
  readonly height: number;
  readonly hardware: boolean;
  readonly errorCode: string;
}

/**
 * Abstract hardware surface decoder interface for Wave 32A (`NativeScreenVideo` / `OH_VideoDecoder`).
 * Wave 32A plugs into this via `registerScreenVideoDecoderFactory(...)`.
 */
export interface ScreenVideoSurfaceDecoder {
  isSupported(): boolean;
  openSurface(codec: string, w: number, h: number, surfaceId: string): boolean | Promise<boolean>;
  feedFrame(bytes: Uint8Array, ptsMs: number, flags: number): boolean;
  flush(): void;
  close(): void;
  stats(): ScreenVideoDecoderStats;
}

export type ScreenVideoDecoderFactory = () => ScreenVideoSurfaceDecoder | undefined;

let registeredDecoderFactory: ScreenVideoDecoderFactory = (): ScreenVideoSurfaceDecoder | undefined => undefined;

export function registerScreenVideoDecoderFactory(factory: ScreenVideoDecoderFactory): void {
  registeredDecoderFactory = factory;
}

export function createScreenVideoSurfaceDecoder(): ScreenVideoSurfaceDecoder | undefined {
  return registeredDecoderFactory();
}

export class ScreenVideoWireError extends Error {
  readonly code: 'message_too_long' | 'truncated' | 'bad_json';
  readonly detail: number;

  constructor(code: 'message_too_long' | 'truncated' | 'bad_json', detail: number = 0) {
    super(code);
    this.name = 'ScreenVideoWireError';
    this.code = code;
    this.detail = detail;
  }
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function strVal(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v : fallback;
}

function numVal(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

function optNumVal(rec: Record<string, Object>, key: string): number | undefined {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : undefined;
}

function boolVal(rec: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const v = rec[key];
  return typeof v === 'boolean' ? v : fallback;
}

function strArrayVal(rec: Record<string, Object>, key: string): string[] {
  const raw = rec[key];
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw as Object[]) {
    if (typeof item === 'string') out.push(item);
  }
  return out;
}

function numArrayVal(rec: Record<string, Object>, key: string): number[] | undefined {
  const raw = rec[key];
  if (!Array.isArray(raw)) return undefined;
  const out: number[] = [];
  for (const item of raw as Object[]) {
    if (typeof item === 'number' && Number.isFinite(item)) out.push(item);
  }
  return out;
}

function utf8Encode(text: string): Uint8Array {
  const bytes: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let cp = text.charCodeAt(i);
    if (cp >= 0xd800 && cp <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        cp = 0x10000 + ((cp - 0xd800) << 10) + (next - 0xdc00);
        i++;
      }
    }
    if (cp < 0x80) bytes.push(cp);
    else if (cp < 0x800) bytes.push(0xc0 | (cp >> 6), 0x80 | (cp & 0x3f));
    else if (cp < 0x10000) bytes.push(0xe0 | (cp >> 12), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
    else bytes.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
  }
  return new Uint8Array(bytes);
}

function utf8Decode(bytes: Uint8Array): string {
  let out = '';
  let i = 0;
  while (i < bytes.length) {
    const b0 = bytes[i];
    if (b0 < 0x80) {
      out += String.fromCharCode(b0);
      i += 1;
    } else if ((b0 & 0xe0) === 0xc0 && i + 1 < bytes.length) {
      const b1 = bytes[i + 1];
      if ((b1 & 0xc0) !== 0x80) throw new ScreenVideoWireError('bad_json');
      const cp = ((b0 & 0x1f) << 6) | (b1 & 0x3f);
      if (cp < 0x80) throw new ScreenVideoWireError('bad_json');
      out += String.fromCharCode(cp);
      i += 2;
    } else if ((b0 & 0xf0) === 0xe0 && i + 2 < bytes.length) {
      const b1 = bytes[i + 1];
      const b2 = bytes[i + 2];
      if ((b1 & 0xc0) !== 0x80 || (b2 & 0xc0) !== 0x80) throw new ScreenVideoWireError('bad_json');
      const cp = ((b0 & 0x0f) << 12) | ((b1 & 0x3f) << 6) | (b2 & 0x3f);
      if (cp < 0x800 || (cp >= 0xd800 && cp <= 0xdfff)) throw new ScreenVideoWireError('bad_json');
      out += String.fromCharCode(cp);
      i += 3;
    } else if ((b0 & 0xf8) === 0xf0 && i + 3 < bytes.length) {
      const b1 = bytes[i + 1];
      const b2 = bytes[i + 2];
      const b3 = bytes[i + 3];
      if ((b1 & 0xc0) !== 0x80 || (b2 & 0xc0) !== 0x80 || (b3 & 0xc0) !== 0x80) {
        throw new ScreenVideoWireError('bad_json');
      }
      const cp = ((b0 & 0x07) << 18) | ((b1 & 0x3f) << 12) | ((b2 & 0x3f) << 6) | (b3 & 0x3f);
      if (cp < 0x10000 || cp > 0x10ffff) throw new ScreenVideoWireError('bad_json');
      const adj = cp - 0x10000;
      out += String.fromCharCode(0xd800 + (adj >> 10), 0xdc00 + (adj & 0x3ff));
      i += 4;
    } else {
      throw new ScreenVideoWireError('bad_json');
    }
  }
  return out;
}

function writeU16BE(out: Uint8Array, offset: number, v: number): void {
  const n = v >>> 0;
  out[offset] = (n >>> 8) & 0xff;
  out[offset + 1] = n & 0xff;
}

function writeU32BE(out: Uint8Array, offset: number, v: number): void {
  const n = v >>> 0;
  out[offset] = (n >>> 24) & 0xff;
  out[offset + 1] = (n >>> 16) & 0xff;
  out[offset + 2] = (n >>> 8) & 0xff;
  out[offset + 3] = n & 0xff;
}

function writeU64BE(out: Uint8Array, offset: number, v: number): void {
  const safe = Number.isFinite(v) && v >= 0 ? Math.floor(v) : 0;
  const hi = Math.floor(safe / 4294967296) >>> 0;
  const lo = safe >>> 0;
  writeU32BE(out, offset, hi);
  writeU32BE(out, offset + 4, lo);
}

function readU16BE(bytes: Uint8Array, offset: number): number {
  return (bytes[offset] << 8) | bytes[offset + 1];
}

function readU32BE(bytes: Uint8Array, offset: number): number {
  return ((bytes[offset] * 16777216) + (bytes[offset + 1] << 16) + (bytes[offset + 2] << 8) + bytes[offset + 3]) >>> 0;
}

function readU64BE(bytes: Uint8Array, offset: number): number {
  const hi = readU32BE(bytes, offset);
  const lo = readU32BE(bytes, offset + 4);
  return hi * 4294967296 + lo;
}

/** Parses `Machine.computer.screen_video` (`{ version, codecs, permission, asked, x264 }`). */
export function parseScreenVideoAdvertise(raw: Object | undefined | null): ScreenVideoAdvertiseInfo {
  const rec = asRecord(raw);
  const codecs = strArrayVal(rec, 'codecs').map((c: string) => c.toLowerCase());
  return {
    version: Math.max(0, Math.floor(numVal(rec, 'version', 0))),
    codecs: codecs.length > 0 ? codecs : ['hevc', 'h264'],
    permission: strVal(rec, 'permission'),
    asked: boolVal(rec, 'asked', false),
    x264: strVal(rec, 'x264')
  };
}

export function isScreenVideoReady(info: ScreenVideoAdvertiseInfo): boolean {
  return info.version >= SCREEN_VIDEO_PROTOCOL_VERSION && info.permission === 'granted';
}

export function screenVideoConnectPath(machineId: string, pairToken: string): string {
  return '/api/v1/machines/' + encodeURIComponent((machineId || '').trim()) +
    '/screen/video/connect?pair=' + encodeURIComponent((pairToken || '').trim()) + '&refusals=close';
}

/** Maps `refusals=close` WebSocket close codes (`4000 + status`) to structured fallback states. */
export function mapScreenVideoCloseCode(code: number, reason: string = ''): ScreenVideoCloseInfo {
  const cleanReason = (reason || '').trim().toLowerCase();
  if (code === SCREEN_VIDEO_CLOSE_NOT_SIGNED_IN || code === 403 || cleanReason === 'not_signed_in') {
    return {
      code: SCREEN_VIDEO_CLOSE_NOT_SIGNED_IN,
      httpStatus: 403,
      reasonCode: 'not_signed_in',
      fallback: 'lost',
      retryable: true
    };
  }
  if (code === SCREEN_VIDEO_CLOSE_SESSION_GONE || code === 410 || cleanReason === 'session_gone') {
    return {
      code: SCREEN_VIDEO_CLOSE_SESSION_GONE,
      httpStatus: 410,
      reasonCode: 'session_gone',
      fallback: 'lost',
      retryable: false
    };
  }
  if (code === SCREEN_VIDEO_CLOSE_BUSY || code === 429 || cleanReason === 'busy') {
    return {
      code: SCREEN_VIDEO_CLOSE_BUSY,
      httpStatus: 429,
      reasonCode: 'busy',
      fallback: 'busy',
      retryable: true
    };
  }
  if (code === SCREEN_VIDEO_CLOSE_UNAVAILABLE || code === 503 || cleanReason === 'video_unavailable') {
    return {
      code: SCREEN_VIDEO_CLOSE_UNAVAILABLE,
      httpStatus: 503,
      reasonCode: 'video_unavailable',
      fallback: 'unavailable',
      retryable: false
    };
  }
  return {
    code,
    httpStatus: code >= 4000 && code < 5000 ? code - 4000 : 0,
    reasonCode: cleanReason || 'closed',
    fallback: 'lost',
    retryable: true
  };
}

export function mapScreenVideoPausedReason(reason: string): ScreenVideoFallbackKind {
  switch ((reason || '').trim()) {
    case 'locked':
    case 'login_window':
      return 'locked';
    case 'permission':
      return 'not_allowed';
    case 'busy':
      return 'busy';
    case 'display_gone':
    default:
      return 'lost';
  }
}

/** Frames one wire message: u32 BE (1 + body.length) + u8 type + body. */
export function frameScreenVideoMessage(type: number, body: Uint8Array = new Uint8Array(0)): Uint8Array {
  const payloadLength = 1 + body.length;
  if (payloadLength > SCREEN_VIDEO_MAX_MESSAGE_BYTES) {
    throw new ScreenVideoWireError('message_too_long', payloadLength);
  }
  const out = new Uint8Array(4 + payloadLength);
  writeU32BE(out, 0, payloadLength);
  out[4] = type & 0xff;
  if (body.length > 0) out.set(body, 5);
  return out;
}

/** Stateful stream parser yielding complete length-prefixed wire messages. */
export class ScreenVideoParser {
  private buffer: Uint8Array = new Uint8Array(0);

  get pendingBytes(): number {
    return this.buffer.length;
  }

  reset(): void {
    this.buffer = new Uint8Array(0);
  }

  push(chunk: Uint8Array): ScreenVideoRawMessage[] {
    if (chunk.length > 0) {
      const next = new Uint8Array(this.buffer.length + chunk.length);
      next.set(this.buffer, 0);
      next.set(chunk, this.buffer.length);
      this.buffer = next;
    }
    const out: ScreenVideoRawMessage[] = [];
    let i = 0;
    while (this.buffer.length - i >= 4) {
      const length = readU32BE(this.buffer, i);
      if (length < 1 || length > SCREEN_VIDEO_MAX_MESSAGE_BYTES) {
        this.buffer = new Uint8Array(0);
        throw new ScreenVideoWireError('message_too_long', length);
      }
      if (this.buffer.length - i - 4 < length) {
        break;
      }
      const type = this.buffer[i + 4];
      const body = this.buffer.slice(i + 5, i + 4 + length);
      out.push({ type, body });
      i += 4 + length;
    }
    if (i > 0) {
      this.buffer = this.buffer.slice(i);
    }
    return out;
  }
}

export function encodeStartMessage(msg: ScreenVideoStartMessage): Uint8Array {
  const payload: Record<string, Object> = {};
  if (msg.display !== undefined) payload['display'] = msg.display;
  payload['max_size'] = msg.max_size;
  payload['fps'] = msg.fps;
  payload['max_kbps'] = msg.max_kbps;
  payload['codecs'] = msg.codecs.slice();
  if (msg.scale !== undefined) payload['scale'] = msg.scale;
  if (msg.min_kbps !== undefined) payload['min_kbps'] = msg.min_kbps;
  if (msg.target_kbps !== undefined) payload['target_kbps'] = msg.target_kbps;
  if (msg.path !== undefined) {
    const p: Record<string, Object> = {};
    p['kind'] = msg.path.kind;
    p['via'] = msg.path.via;
    if (msg.path.min_rtt_ms !== undefined) p['min_rtt_ms'] = msg.path.min_rtt_ms;
    payload['path'] = p;
  }
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_START, utf8Encode(JSON.stringify(payload)));
}

export function encodeUpdateMessage(msg: ScreenVideoUpdateMessage): Uint8Array {
  const payload: Record<string, Object> = {};
  if (msg.display !== undefined) payload['display'] = msg.display;
  if (msg.max_size !== undefined) payload['max_size'] = msg.max_size;
  if (msg.fps !== undefined) payload['fps'] = msg.fps;
  const maxKbps = msg.max_kbps !== undefined ? msg.max_kbps : msg.kbps;
  if (maxKbps !== undefined) payload['max_kbps'] = maxKbps;
  if (msg.codecs !== undefined) payload['codecs'] = msg.codecs.slice();
  if (msg.paused !== undefined) payload['paused'] = msg.paused;
  if (msg.scale !== undefined) payload['scale'] = msg.scale;
  if (msg.min_kbps !== undefined) payload['min_kbps'] = msg.min_kbps;
  if (msg.target_kbps !== undefined) payload['target_kbps'] = msg.target_kbps;
  if (msg.path !== undefined) {
    const p: Record<string, Object> = {};
    p['kind'] = msg.path.kind;
    p['via'] = msg.path.via;
    if (msg.path.min_rtt_ms !== undefined) p['min_rtt_ms'] = msg.path.min_rtt_ms;
    payload['path'] = p;
  }
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_UPDATE, utf8Encode(JSON.stringify(payload)));
}

export function encodeKeyframeMessage(): Uint8Array {
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_KEYFRAME);
}

export function encodeReceiverReport(report: ScreenVideoReceiverReport): Uint8Array {
  const body = new Uint8Array(25);
  writeU32BE(body, 0, report.lastFrame);
  writeU64BE(body, 4, report.captureMicros);
  writeU64BE(body, 12, report.arrivalMicros);
  writeU32BE(body, 20, report.bytesSinceLast);
  body[24] = report.flags & 0xff;
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_REPORT, body);
}

export function encodeHelloMessage(msg: ScreenVideoHelloMessage): Uint8Array {
  const payload: Record<string, Object> = {};
  payload['version'] = msg.version;
  payload['codec'] = msg.codec;
  payload['display'] = msg.display;
  payload['width'] = msg.width;
  payload['height'] = msg.height;
  if (msg.rect !== undefined) payload['rect'] = msg.rect.slice();
  if (msg.features !== undefined) payload['features'] = msg.features.slice();
  if (msg.points !== undefined) payload['points'] = msg.points.slice();
  if (msg.pixels !== undefined) payload['pixels'] = msg.pixels.slice();
  if (msg.encoder !== undefined) payload['encoder'] = msg.encoder;
  if (msg.fallback !== undefined) payload['fallback'] = msg.fallback;
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_HELLO, utf8Encode(JSON.stringify(payload)));
}

export function encodeFormatMessage(msg: ScreenVideoFormatMessage): Uint8Array {
  if (msg.parameterSets.length > 0xff) {
    throw new ScreenVideoWireError('message_too_long', msg.parameterSets.length);
  }
  let size = 1;
  for (const s of msg.parameterSets) {
    if (s.length > 0xffff) {
      throw new ScreenVideoWireError('message_too_long', s.length);
    }
    size += 2 + s.length;
  }
  const body = new Uint8Array(size);
  body[0] = msg.parameterSets.length & 0xff;
  let at = 1;
  for (const s of msg.parameterSets) {
    writeU16BE(body, at, s.length);
    at += 2;
    body.set(s, at);
    at += s.length;
  }
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_FORMAT, body);
}

export function encodeFrameMessage(msg: ScreenVideoFrameMessage): Uint8Array {
  const body = new Uint8Array(13 + msg.sample.length);
  writeU32BE(body, 0, msg.number);
  writeU64BE(body, 4, msg.captureMicros);
  body[12] = msg.flags & 0xff;
  if (msg.sample.length > 0) body.set(msg.sample, 13);
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_FRAME, body);
}

export function encodeHeartbeatMessage(msg: ScreenVideoHeartbeatMessage): Uint8Array {
  const payload: Record<string, Object> = {};
  payload['last'] = msg.last;
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_HEARTBEAT, utf8Encode(JSON.stringify(payload)));
}

export function encodePausedMessage(msg: ScreenVideoPausedMessage): Uint8Array {
  const payload: Record<string, Object> = {};
  payload['reason'] = msg.reason;
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_PAUSED, utf8Encode(JSON.stringify(payload)));
}

export function encodeResumedMessage(): Uint8Array {
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_RESUMED, utf8Encode('{}'));
}

export function encodeTimingMessage(msg: ScreenVideoTimingMessage): Uint8Array {
  const payload: Record<string, Object> = {};
  if (msg.capture_ms !== undefined) payload['capture_ms'] = msg.capture_ms;
  if (msg.encode_ms !== undefined) payload['encode_ms'] = msg.encode_ms;
  if (msg.network_ms !== undefined) payload['network_ms'] = msg.network_ms;
  payload['kbps'] = msg.kbps;
  payload['fps'] = msg.fps;
  if (msg.target_kbps !== undefined) payload['target_kbps'] = msg.target_kbps;
  if (msg.skipped !== undefined) payload['skipped'] = msg.skipped;
  if (msg.blocked_ms !== undefined) payload['blocked_ms'] = msg.blocked_ms;
  if (msg.pending !== undefined) payload['pending'] = msg.pending;
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_TIMING, utf8Encode(JSON.stringify(payload)));
}

export function encodeEncodingMessage(msg: ScreenVideoEncodingMessage): Uint8Array {
  const payload: Record<string, Object> = {};
  payload['width'] = msg.width;
  payload['height'] = msg.height;
  payload['fps'] = msg.fps;
  if (msg.scale !== undefined) payload['scale'] = msg.scale;
  payload['min_kbps'] = msg.min_kbps;
  payload['max_kbps'] = msg.max_kbps;
  return frameScreenVideoMessage(SCREEN_VIDEO_MSG_ENCODING, utf8Encode(JSON.stringify(payload)));
}

function parseJsonObject(body: Uint8Array): Record<string, Object> {
  try {
    const text = utf8Decode(body);
    const parsed = JSON.parse(text) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      throw new ScreenVideoWireError('bad_json');
    }
    return parsed as Record<string, Object>;
  } catch (err) {
    if (err instanceof ScreenVideoWireError) throw err;
    throw new ScreenVideoWireError('bad_json');
  }
}

function decodeFormatBody(body: Uint8Array): ScreenVideoFormatMessage {
  if (body.length < 1) throw new ScreenVideoWireError('truncated');
  const count = body[0];
  let at = 1;
  const sets: Uint8Array[] = [];
  for (let i = 0; i < count; i++) {
    if (body.length - at < 2) throw new ScreenVideoWireError('truncated');
    const len = readU16BE(body, at);
    at += 2;
    if (body.length - at < len) throw new ScreenVideoWireError('truncated');
    sets.push(body.slice(at, at + len));
    at += len;
  }
  return { parameterSets: sets };
}

function decodeFrameBody(body: Uint8Array): ScreenVideoFrameMessage {
  if (body.length < 13) throw new ScreenVideoWireError('truncated');
  const frameNumber = readU32BE(body, 0);
  const captureMicros = readU64BE(body, 4);
  const flags = body[12];
  return {
    number: frameNumber,
    captureMicros,
    flags,
    sample: body.slice(13)
  };
}

function decodeReportBody(body: Uint8Array): ScreenVideoReceiverReport {
  if (body.length < 25) throw new ScreenVideoWireError('truncated');
  return {
    lastFrame: readU32BE(body, 0),
    captureMicros: readU64BE(body, 4),
    arrivalMicros: readU64BE(body, 12),
    bytesSinceLast: readU32BE(body, 20),
    flags: body[24]
  };
}

function parsePath(raw: Object | undefined): ScreenVideoPathInfo | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const rec = raw as Record<string, Object>;
  const kind = strVal(rec, 'kind');
  const via = strVal(rec, 'via');
  if (!kind && !via) return undefined;
  return {
    kind,
    via,
    min_rtt_ms: optNumVal(rec, 'min_rtt_ms')
  };
}

/** Decodes any framed message body; unknown types return `{ kind: 'unknown', type, body }`. */
export function decodeScreenVideoMessage(type: number, body: Uint8Array): ScreenVideoDecodedMessage {
  switch (type) {
    case SCREEN_VIDEO_MSG_HELLO: {
      const rec = parseJsonObject(body);
      return {
        kind: 'hello',
        hello: {
          version: Math.floor(numVal(rec, 'version', 1)),
          codec: strVal(rec, 'codec', 'h264'),
          display: Math.floor(numVal(rec, 'display', 0)),
          width: Math.floor(numVal(rec, 'width', 0)),
          height: Math.floor(numVal(rec, 'height', 0)),
          rect: numArrayVal(rec, 'rect'),
          features: rec['features'] !== undefined ? strArrayVal(rec, 'features') : undefined,
          points: numArrayVal(rec, 'points'),
          pixels: numArrayVal(rec, 'pixels'),
          encoder: rec['encoder'] !== undefined ? strVal(rec, 'encoder') : undefined,
          fallback: rec['fallback'] !== undefined ? strVal(rec, 'fallback') : undefined
        }
      };
    }
    case SCREEN_VIDEO_MSG_FORMAT:
      return { kind: 'format', format: decodeFormatBody(body) };
    case SCREEN_VIDEO_MSG_FRAME:
      return { kind: 'frame', frame: decodeFrameBody(body) };
    case SCREEN_VIDEO_MSG_HEARTBEAT: {
      const rec = parseJsonObject(body);
      return { kind: 'heartbeat', heartbeat: { last: Math.floor(numVal(rec, 'last', 0)) } };
    }
    case SCREEN_VIDEO_MSG_PAUSED: {
      const rec = parseJsonObject(body);
      return { kind: 'paused', paused: { reason: strVal(rec, 'reason', 'lost') } };
    }
    case SCREEN_VIDEO_MSG_RESUMED:
      return { kind: 'resumed' };
    case SCREEN_VIDEO_MSG_TIMING: {
      const rec = parseJsonObject(body);
      return {
        kind: 'timing',
        timing: {
          capture_ms: optNumVal(rec, 'capture_ms'),
          encode_ms: optNumVal(rec, 'encode_ms'),
          network_ms: optNumVal(rec, 'network_ms'),
          kbps: Math.floor(numVal(rec, 'kbps', 0)),
          fps: Math.floor(numVal(rec, 'fps', 0)),
          target_kbps: optNumVal(rec, 'target_kbps'),
          skipped: optNumVal(rec, 'skipped'),
          blocked_ms: optNumVal(rec, 'blocked_ms'),
          pending: optNumVal(rec, 'pending')
        }
      };
    }
    case SCREEN_VIDEO_MSG_ENCODING: {
      const rec = parseJsonObject(body);
      return {
        kind: 'encoding',
        encoding: {
          width: Math.floor(numVal(rec, 'width', 0)),
          height: Math.floor(numVal(rec, 'height', 0)),
          fps: Math.floor(numVal(rec, 'fps', 0)),
          scale: optNumVal(rec, 'scale'),
          min_kbps: Math.floor(numVal(rec, 'min_kbps', 0)),
          max_kbps: Math.floor(numVal(rec, 'max_kbps', 0))
        }
      };
    }
    case SCREEN_VIDEO_MSG_START: {
      const rec = parseJsonObject(body);
      return {
        kind: 'start',
        start: {
          display: optNumVal(rec, 'display'),
          max_size: Math.floor(numVal(rec, 'max_size', 1920)),
          fps: Math.floor(numVal(rec, 'fps', 60)),
          max_kbps: Math.floor(numVal(rec, 'max_kbps', 4000)),
          codecs: strArrayVal(rec, 'codecs'),
          scale: optNumVal(rec, 'scale'),
          min_kbps: optNumVal(rec, 'min_kbps'),
          target_kbps: optNumVal(rec, 'target_kbps'),
          path: parsePath(rec['path'])
        }
      };
    }
    case SCREEN_VIDEO_MSG_REPORT:
      return { kind: 'report', report: decodeReportBody(body) };
    case SCREEN_VIDEO_MSG_KEYFRAME:
      return { kind: 'keyframe' };
    case SCREEN_VIDEO_MSG_UPDATE: {
      const rec = parseJsonObject(body);
      return {
        kind: 'update',
        update: {
          display: optNumVal(rec, 'display'),
          max_size: optNumVal(rec, 'max_size'),
          fps: optNumVal(rec, 'fps'),
          max_kbps: optNumVal(rec, 'max_kbps'),
          codecs: rec['codecs'] !== undefined ? strArrayVal(rec, 'codecs') : undefined,
          paused: typeof rec['paused'] === 'boolean' ? (rec['paused'] as boolean) : undefined,
          scale: optNumVal(rec, 'scale'),
          min_kbps: optNumVal(rec, 'min_kbps'),
          target_kbps: optNumVal(rec, 'target_kbps'),
          path: parsePath(rec['path'])
        }
      };
    }
    default:
      return { kind: 'unknown', type, body };
  }
}

/** Converts raw parameter sets (`format` payload) into Annex-B (`00 00 00 01` prefixed) NAL units. */
export function parameterSetsToAnnexB(parameterSets: readonly Uint8Array[]): Uint8Array {
  let total = 0;
  for (const s of parameterSets) {
    if (s.length > 0) total += 4 + s.length;
  }
  const out = new Uint8Array(total);
  let at = 0;
  for (const s of parameterSets) {
    if (s.length === 0) continue;
    out[at] = 0;
    out[at + 1] = 0;
    out[at + 2] = 0;
    out[at + 3] = 1;
    out.set(s, at + 4);
    at += 4 + s.length;
  }
  return out;
}

/** Converts length-prefixed AVCC/HVCC NAL units into Annex-B (`00 00 00 01` start codes). */
export function avccSampleToAnnexB(
  sample: Uint8Array,
  nalLengthSize: number = 4,
  forceAvcc: boolean = false
): Uint8Array {
  if (sample.length === 0) return new Uint8Array(0);
  const lenSize = nalLengthSize === 1 ? 1 : nalLengthSize === 2 ? 2 : 4;
  // Validate strict AVCC length framing FIRST so 256..511 byte NALUs (`00 00 01 xx`)
  // and 1-byte NALUs (`00 00 00 01`) are never misclassified as Annex-B.
  const slices: Uint8Array[] = [];
  let at = 0;
  let total = 0;
  let validAvcc = true;
  while (at < sample.length) {
    if (at + lenSize > sample.length) {
      validAvcc = false;
      break;
    }
    const nalLen = lenSize === 1 ? sample[at] : lenSize === 2 ? readU16BE(sample, at) : readU32BE(sample, at);
    at += lenSize;
    if (nalLen <= 0 || at + nalLen > sample.length) {
      validAvcc = false;
      break;
    }
    const nal = sample.subarray(at, at + nalLen);
    slices.push(nal);
    total += 4 + nal.length;
    at += nalLen;
  }
  if (validAvcc && at === sample.length && slices.length > 0) {
    const out = new Uint8Array(total);
    let pos = 0;
    for (const nal of slices) {
      out[pos] = 0;
      out[pos + 1] = 0;
      out[pos + 2] = 0;
      out[pos + 3] = 1;
      out.set(nal, pos + 4);
      pos += 4 + nal.length;
    }
    return out;
  }
  if (forceAvcc) {
    return new Uint8Array(0);
  }
  return sample.slice();
}

/** Prepends Annex-B parameter sets (VPS/SPS/PPS) ahead of an Annex-B converted sample. */
export function combineFormatAndSampleToAnnexB(
  parameterSets: readonly Uint8Array[],
  sample: Uint8Array,
  nalLengthSize: number = 4
): Uint8Array {
  const prefix = parameterSetsToAnnexB(parameterSets);
  const body = avccSampleToAnnexB(sample, nalLengthSize, true);
  if (prefix.length === 0) return body;
  if (body.length === 0) return prefix;
  const out = new Uint8Array(prefix.length + body.length);
  out.set(prefix, 0);
  out.set(body, prefix.length);
  return out;
}

/** Bitrate & FPS cap policy (`ScreenVideoBudget` + idle refinement flag). */
export function computeScreenVideoBudget(
  network: ScreenVideoNetworkKind,
  lowPower: boolean = false,
  thermalHot: boolean = false,
  mobileDataSaver: boolean = true,
  tiered: boolean = true
): ScreenVideoBudget {
  const fps = lowPower || thermalHot ? 15 : 60;
  if (network === 'low_data') {
    return {
      maxKbps: 1500,
      fps,
      maxScale: tiered ? 1 : undefined,
      idleRefinement: tiered
    };
  }
  if (network === 'cellular') {
    if (tiered && mobileDataSaver) {
      return { maxKbps: 1500, fps, maxScale: 1, idleRefinement: true };
    }
    return { maxKbps: 4000, fps, maxScale: undefined, idleRefinement: tiered };
  }
  return { maxKbps: 12000, fps, maxScale: undefined, idleRefinement: tiered };
}

function evenDim(value: number): number {
  return Math.max(2, Math.floor(value) & ~1);
}

function planEncodedSize(
  pointsW: number,
  pointsH: number,
  pixelsW: number,
  pixelsH: number,
  scale: number,
  maxSize: number
): { width: number; height: number } {
  let w = pointsW > 0 ? Math.min(Math.round(pointsW * scale), Math.max(1, pixelsW)) : pixelsW;
  let h = pointsH > 0 ? Math.min(Math.round(pointsH * scale), Math.max(1, pixelsH)) : pixelsH;
  if (w <= 0 || h <= 0) return { width: 2, height: 2 };
  const longEdge = Math.max(w, h);
  if (maxSize > 0 && longEdge > maxSize) {
    const shortEdge = Math.min(w, h);
    const scaledShort = Math.round((shortEdge * maxSize) / longEdge);
    if (w >= h) {
      w = evenDim(maxSize);
      h = evenDim(scaledShort);
    } else {
      w = evenDim(scaledShort);
      h = evenDim(maxSize);
    }
    return { width: w, height: h };
  }
  return { width: evenDim(w), height: evenDim(h) };
}

/** Builds quality tier ladder (`TierLadder.make` parity) capped by device size, FPS, and bitrate. */
export function buildScreenVideoTierLadder(
  pointsW: number,
  pointsH: number,
  pixelsW: number,
  pixelsH: number,
  maxSize: number,
  bias: ScreenVideoQualityBias,
  capKbps: number,
  maxFps: number
): ScreenVideoTier[] {
  const minKbps = 200;
  const maxCap = 50000;
  const cap = !Number.isFinite(capKbps) || capKbps <= 0 ? maxCap : Math.min(Math.max(capKbps, minKbps), maxCap);
  const clampedMaxFps = Number.isFinite(maxFps) ? Math.min(Math.max(maxFps, 1), 60) : 60;
  const steps: Array<[number, number]> = bias === 'sharper'
    ? [[2, 60], [2, 30], [2, 15], [1.5, 15], [1, 15]]
    : bias === 'smoother'
      ? [[2, 60], [1.5, 60], [1, 60], [1, 30], [1, 15]]
      : [[2, 60], [1.5, 60], [1.5, 30], [1, 30], [1, 15]];

  const tiers: ScreenVideoTier[] = [];
  for (let i = 0; i < steps.length; i++) {
    const scale = steps[i][0];
    const fps = Math.min(steps[i][1], clampedMaxFps);
    const size = planEncodedSize(pointsW, pointsH, pixelsW, pixelsH, scale, maxSize);
    if (tiers.some((t: ScreenVideoTier) => t.width === size.width && t.height === size.height && t.fps === fps)) {
      continue;
    }
    const perSecond = size.width * size.height * fps;
    const floor = Math.max(minKbps, Math.round((perSecond * 0.02) / 1000));
    const ceiling = Math.min(cap, Math.max(floor, Math.round((perSecond * 0.08) / 1000)));
    const real = pointsW > 0 ? size.width / pointsW : scale;
    tiers.push({
      scale,
      fps,
      width: size.width,
      height: size.height,
      minKbps: floor,
      maxKbps: ceiling,
      pixelsPerPoint: real
    });
  }
  if (tiers.length > 0) {
    const last = tiers[tiers.length - 1];
    const filtered = tiers.slice(0, tiers.length - 1).filter((t: ScreenVideoTier) => t.minKbps <= cap);
    filtered.push({
      scale: last.scale,
      fps: last.fps,
      width: last.width,
      height: last.height,
      minKbps: minKbps,
      maxKbps: Math.max(last.maxKbps, minKbps),
      pixelsPerPoint: last.pixelsPerPoint
    });
    return filtered;
  }
  return tiers;
}

/** `#14517` delayed quieter loading overlay check (~350ms delay). */
export function shouldShowLoadingOverlay(isLoadingPhase: boolean, hasPicture: boolean, elapsedMs: number): boolean {
  return isLoadingPhase && !hasPicture && elapsedMs >= SCREEN_VIDEO_LOADING_DELAY_MS;
}

/** `#14517` quieter loading dot opacities: freezes under Reduce Motion (`P9`). */
export function loadingDotOpacities(reduceMotion: boolean, activeDot: number): [number, number, number] {
  if (reduceMotion) return [0.5, 0.5, 0.5];
  const safeDot = Number.isFinite(activeDot) ? Math.trunc(activeDot) : 0;
  const idx = ((safeDot % 3) + 3) % 3;
  return [idx === 0 ? 0.9 : 0.3, idx === 1 ? 0.9 : 0.3, idx === 2 ? 0.9 : 0.3];
}

/**
 * `#14517` stable inline viewer height across display switches: keeps the locked container
 * height steady when switching displays so there is zero layout jump.
 */
export function computeStableInlineHeight(
  lockedHeight: number,
  viewingWidth: number,
  viewingHeight: number,
  toolbarHeight: number,
  horizontalPadding: number,
  aspect: number,
  isSwitchingDisplay: boolean
): number {
  const maxHeight = Math.max(1, viewingHeight - toolbarHeight);
  if (isSwitchingDisplay && lockedHeight > 0) {
    return Math.min(lockedHeight, maxHeight);
  }
  if (lockedHeight > 0) {
    return Math.min(lockedHeight, maxHeight);
  }
  const safeAspect = aspect > 0 && Number.isFinite(aspect) ? aspect : 1.6;
  const contentWidth = Math.max(1, viewingWidth - 2 * horizontalPadding);
  return Math.max(1, Math.min(contentWidth / safeAspect, maxHeight));
}
