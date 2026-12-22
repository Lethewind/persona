import type { HubAccess } from '../core/HubAccess';
import type { HubCompatState } from '../core/HubCompat';
import {
  CLIENT_PROTOCOL,
  MIN_HUB_PROTOCOL,
  evaluateHubCompat,
  hubCompatFromErrorCode,
  hubCompatHeaders
} from '../core/HubCompat';
import { MAX_VIA_CANDIDATES, canonicalUrlKey, isAllowedAltAddress, isLanAltUrl, normalizeViaHttpsUrl } from '../core/MeshPairing';
import { SocketReceiveBuffer } from '../core/SocketReceiveBuffer';
import { ReconnectEpochFence } from '../core/ReconnectEpochFence';
import { isMeasuredRequest, isSocketCloseCode, urlTemplate } from '../core/NetworkTelemetry';
import type { HttpRequestTelemetryInput, LinkSwitchReason, SocketEnd, SocketLifecycle } from '../core/NetworkTelemetry';
import { TransportBackpressureQueue } from '../core/TransportBackpressure';
import type { OutboundFrameReplaceCategory } from '../core/TransportBackpressure';
import { NativeScreenVideo } from './NativeScreenVideo';
import { defaultHealthIntakeRoute, legacyClientHeader, legacyOperationHeader } from '../core/WireCompatibility';
import { extensionStreamManagerOverride } from '../core/VoiceManagerRouting';
import { clientLocale } from '../core/ClientLocale';
import { bundleManager } from '@kit.AbilityKit';
import { deviceInfo } from '@kit.BasicServicesKit';
import { i18n } from '@kit.LocalizationKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import {
  AGENT_MESSAGE_HOLD,
  AssistantProfileEtagCache,
  assistantProfileCacheKey,
  CLOSEOUT_MARKDOWN_FEATURE,
  extractHeaderCaseInsensitive,
  heldReceipt202,
  hubUserMessage,
  isAgentMessagePost,
  isAssistantMutationRequest,
  isOutboundMessagesApprovalPost,
  isPlainAssistantProfileGet,
  normalizeHttpEtag,
  planOverlapRef,
  publicMutationError,
  recordedDecision202,
  resolveHttpFeaturesHeader,
  writeResultUnknown
} from '../core/TransportPolicy';
import { extractFlatConflictFields } from '../core/OccupiedTerminalClose';
import { cryptoFramework } from '@kit.CryptoArchitectureKit';
import { cert } from '@kit.DeviceCertificateKit';
import { connection, socket } from '@kit.NetworkKit';
import { rcp } from '@kit.RemoteCommunicationKit';
import { url, util } from '@kit.ArkTS';

export { CLIENT_PROTOCOL, MIN_HUB_PROTOCOL };

const MAX_HTTP_BYTES: number = 4 * 1024 * 1024;
const MAX_SKILL_IMPORT_HTTP_BYTES: number = 6 * 1024 * 1024;
const MAX_BINARY_BYTES: number = 32 * 1024 * 1024;

export function maxRequestBytesFor(
  verb: string,
  path: string,
  messageRequestBytes: number = MAX_HTTP_BYTES
): number {
  const upper = verb.toUpperCase();
  if (isAgentMessagePost(upper, path)) return messageRequestBytes;
  const pathOnly = path.split('?')[0];
  if (upper === 'POST' && pathOnly === '/api/v1/skills/import') return MAX_SKILL_IMPORT_HTTP_BYTES;
  return MAX_HTTP_BYTES;
}
// Port relays and outgoing messages stay bounded separately from the Hub's fleet snapshots.
const MAX_FRAME_BYTES: number = 1024 * 1024;
const MAX_HUB_EVENT_BYTES: number = 64 * 1024 * 1024;
const MAX_HEADER_BYTES: number = 16 * 1024;
const REQUEST_TIMEOUT_MS: number = 15000;
const NEXT_ADDRESS_TIMEOUT_MS: number = 2500;
const WS_GUID: string = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11';

export interface StreamNetworkRule {
  readonly directOnly:boolean;
  current():boolean;
  bind(tcp:socket.TCPSocket):Promise<void>;
}

export interface TransportProxy {
  readonly host: string;
  readonly port: number;
  readonly username: string;
  readonly password: string;
  isCurrent(): boolean;
}

export function isDebugAppBuild(): boolean {
  try {
    return bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_WITH_APPLICATION).appInfo?.debug === true;
  } catch (_) {
    return false;
  }
}

export function isDebugLoopbackMockUrl(rawUrl: string, debugBuild: boolean = isDebugAppBuild()): boolean {
  if (debugBuild !== true || typeof rawUrl !== 'string' || rawUrl.length > 2048 || /[?#\\\s\x00-\x1f\x7f]/.test(rawUrl)) return false;
  const match = /^http:\/\/127\.0\.0\.1:([1-9]\d{0,4})(?:\/.*)?$/.exec(rawUrl);
  return !!match && Number(match[1]) <= 65535;
}

export class EndpointConfig {
  debugLoopbackMock: boolean = false;
  readonly literalLoopback: boolean;
  readonly baseUrl: string;
  readonly hubId: string;
  readonly token: string;
  readonly pin: string;
  readonly managerId: string;
  readonly alternateUrls: string[];
  readonly viaUrls: string[];
  readonly activeUrl: string;
  readonly activeIsVia: boolean;
  readonly hubName: string;
  readonly proxy: TransportProxy | undefined;
  readonly access: HubAccess | undefined;
  constructor(
    baseUrl: string,
    hubId: string,
    token: string,
    pin: string,
    managerId: string = '',
    alternateUrls: string[] = [],
    proxy?: TransportProxy,
    access?: HubAccess,
    viaUrls: string[] = [],
    activeUrl: string = '',
    activeIsVia: boolean = false,
    hubName: string = ''
  ) {
    // URL parsers can canonicalize aliases such as 127.1 to 127.0.0.1. Check the input too.
    this.literalLoopback = isDebugLoopbackMockUrl(baseUrl, true);
    this.baseUrl = normalizeBaseUrl(baseUrl);
    this.hubId = hubId;
    this.token = token;
    this.pin = normalizePin(pin);
    this.managerId = managerId;
    this.proxy = proxy; this.access = access;
    if (alternateUrls.length > 8) throw new Error('invalid_endpoint');
    this.alternateUrls = Array.from(new Set<string>(alternateUrls.map((value: string) => {
      const normalized = normalizeBaseUrl(value);
      if (!isAllowedAltAddress(normalized)) throw new Error('invalid_endpoint');
      return normalized;
    }))).filter((value: string) => value !== this.baseUrl);
    if (viaUrls.length > MAX_VIA_CANDIDATES) throw new Error('invalid_endpoint');
    const seenVia = new Set<string>([canonicalUrlKey(this.baseUrl)]);
    for (const alt of this.alternateUrls) seenVia.add(canonicalUrlKey(alt));
    const normalizedVias: string[] = [];
    for (const rawVia of viaUrls) {
      let normalized: string;
      try { normalized = normalizeViaHttpsUrl(rawVia); } catch (_) { throw new Error('invalid_endpoint'); }
      const key = canonicalUrlKey(normalized);
      if (seenVia.has(key)) continue;
      seenVia.add(key);
      normalizedVias.push(normalized);
    }
    this.viaUrls = normalizedVias;
    this.activeUrl = activeUrl ? normalizeBaseUrl(activeUrl) : this.baseUrl;
    this.activeIsVia = activeIsVia;
    this.hubName = (hubName || '').trim();
  }
}

export class HttpFailure extends Error {
  readonly status: number;
  readonly code: string;
  readonly resultUnknown: boolean;
  readonly resultPending: boolean;
  readonly userMessage: string;
  readonly requestId: string;
  readonly todoId: string;
  readonly todoTitle: string;
  readonly todoUrl: string;
  readonly rawBody: string;
  readonly fields: Record<string, Object>;
  readonly occupant: string;
  readonly program: string;
  readonly title: string;
  readonly occupant_session_id: string;
  readonly working: boolean;
  readonly close_token: string;
  constructor(status: number, code: string, resultUnknown: boolean = false, resultPending: boolean = false, userMessage: string = '', requestId: string = '',
    todoId: string = '', todoTitle: string = '', todoUrl: string = '', rawBody: string = '') {
    super(code || 'request_failed');
    this.name = 'HttpFailure';
    this.status = status;
    this.code = code || 'request_failed';
    this.resultUnknown = resultUnknown;
    this.resultPending = resultPending;
    this.requestId = requestId;
    this.todoId = todoId;
    this.todoTitle = todoTitle;
    this.todoUrl = todoUrl;
    this.rawBody = rawBody;
    const parsed: Record<string, Object> = extractFlatConflictFields(rawBody);
    this.fields = parsed;
    const parsedMsg = typeof parsed['message'] === 'string' ? (parsed['message'] as string) : '';
    this.userMessage = userMessage || (status === 409 ? parsedMsg : '');
    this.occupant = typeof parsed['occupant'] === 'string' ? (parsed['occupant'] as string) : '';
    this.program = typeof parsed['program'] === 'string' ? (parsed['program'] as string) : '';
    this.title = typeof parsed['title'] === 'string' ? (parsed['title'] as string) : '';
    this.occupant_session_id = typeof parsed['occupant_session_id'] === 'string' ? (parsed['occupant_session_id'] as string) : '';
    this.working = parsed['working'] === true;
    this.close_token = typeof parsed['close_token'] === 'string' ? (parsed['close_token'] as string) : '';
  }

  static requestFailed(rawBody: string = ''): HttpFailure {
    return new HttpFailure(0, 'request_failed', false, false, '', '', '', '', '', rawBody);
  }
}

interface ClientOSMetadata { name: string; version: string; sdk: number; }
interface ClientMetadata { platform: string; version: string; build: string; os: ClientOSMetadata; }

interface ParsedEndpoint {
  origin: string;
  basePath: string;
  hostname: string;
  port: number;
  scheme: string;
  hostHeader: string;
}

interface QueuedSendEntry {
  readonly id: number;
  bytes: Uint8Array;
  cancelled: boolean;
}

interface DirectSocket {
  tcp: socket.TCPSocket;
  family: number;
}

function numericFamily(address: string): number {
  if (address.includes(':')) return 2;
  return /^\d{1,3}(\.\d{1,3}){3}$/.test(address) ? 1 : 0;
}

export interface BytesResponse {
  data: ArrayBuffer;
  contentType: string;
  status?: number;
  headers?: Record<string, string>;
}

/** Per-read bounds and lifecycle hook for large, replaceable binary reads. */
export interface BinaryReadOptions {
  readonly transferMs: number;
  readonly bindCancel: (cancel: () => void) => void;
}

export interface HttpTextResponse {
  status: number;
  body: string;
  headers: Record<string, string>;
}

function normalizePin(pin: string): string {
  if (!pin) return '';
  const normalized = pin.trim();
  if (!/^[A-Za-z0-9_-]{43}$/.test(normalized)) throw new Error('invalid_pin');
  return normalized;
}

export function normalizeBaseUrl(input: string): string {
  if (!input || input.length > 2048 || /[\r\n\\]/.test(input)) throw new Error('invalid_endpoint');
  let parsed: url.URL;
  try { parsed = url.URL.parseURL(input.trim()); } catch (_) { throw new Error('invalid_endpoint'); }
  const scheme = parsed.protocol.toLowerCase();
  if (scheme !== 'http:' && scheme !== 'https:') throw new Error('invalid_endpoint');
  if (!parsed.hostname || parsed.username || parsed.password || parsed.search || parsed.hash) throw new Error('invalid_endpoint');
  for (const part of parsed.pathname.split('/')) {
    let decoded: string;
    try { decoded = decodeURIComponent(part); } catch (_) { throw new Error('invalid_endpoint'); }
    if (decoded === '.' || decoded === '..' || decoded.includes('/') || decoded.includes('\\')) throw new Error('invalid_endpoint');
  }
  const path = parsed.pathname.replace(/\/+$/, '');
  const normalizedPath = path === '' || path === '/' ? '' : path;
  return parsed.origin + normalizedPath + '/';
}

function endpointParts(baseUrl: string): ParsedEndpoint {
  const parsed = url.URL.parseURL(baseUrl);
  const scheme = parsed.protocol.slice(0, -1).toLowerCase();
  const explicitPort = parsed.port ? Number(parsed.port) : (scheme === 'https' ? 443 : 80);
  if (!Number.isInteger(explicitPort) || explicitPort < 1 || explicitPort > 65535) throw new Error('invalid_endpoint');
  return {
    origin: parsed.origin,
    basePath: parsed.pathname.endsWith('/') ? parsed.pathname : parsed.pathname + '/',
    hostname: parsed.hostname.replace(/^\[|\]$/g, ''),
    port: explicitPort,
    scheme: scheme,
    hostHeader: parsed.host
  };
}

export function hubCredentialOrigin(baseUrl: string): string {
  const endpoint = endpointParts(normalizeBaseUrl(baseUrl));
  const host = endpoint.hostname.toLowerCase();
  return endpoint.scheme + '://' + (host.includes(':') ? '[' + host + ']' : host) + ':' + endpoint.port;
}

function routePath(base: ParsedEndpoint, path: string): string {
  if (!path || path.length > 8192 || !path.startsWith('/') || path.startsWith('//') || /[\\\r\n#\u0000-\u001f]/.test(path))
    throw new Error('invalid_path');
  const queryAt = path.indexOf('?');
  const pathname = queryAt >= 0 ? path.slice(0, queryAt) : path;
  const query = queryAt >= 0 ? path.slice(queryAt) : '';
  if (!pathname.startsWith('/api/v1/') && pathname !== '/api/v1/ws') throw new Error('invalid_path');
  const segments = pathname.split('/');
  // These IDs stay escaped within their individual route segments on the wire.
  const agentMessageRoute = /^\/api\/v1\/sessions\/[^/]+\/[^/]+\/(?:messages|held\/[^/]+(?:\/retry)?)$/.test(pathname);
  for (let i = 0; i < segments.length; i++) {
    let decoded: string;
    try { decoded = decodeURIComponent(segments[i]); } catch (_) { throw new Error('invalid_path'); }
    const opaqueId = agentMessageRoute && (i === 4 || i === 5 || i === 7);
    if (decoded.includes('\\') || decoded.split('/').some((part: string) => part === '.' || part === '..') ||
      (decoded.includes('/') && (!opaqueId || decoded.split('/').includes('')))) throw new Error('invalid_path');
  }
  const joined = base.basePath + pathname.slice(1);
  let target: url.URL;
  try { target = url.URL.parseURL(base.origin + joined + query); } catch (_) { throw new Error('invalid_path'); }
  if (target.origin !== base.origin || !target.pathname.startsWith(base.basePath)) throw new Error('invalid_path');
  return target.pathname + target.search;
}

function utf8(value: string): Uint8Array {
  if (!value) return new Uint8Array(0);
  return new util.TextEncoder().encodeInto(value);
}

function utf8String(value: Uint8Array, fatal: boolean = true): string {
  if (value.length === 0) return '';
  return util.TextDecoder.create('utf-8', { fatal: fatal }).decodeToString(value);
}

function arrayBufferBytes(value: ArrayBuffer): Uint8Array { return new Uint8Array(value); }

function toArrayBuffer(value: Uint8Array): ArrayBuffer {
  const copy = new Uint8Array(value.length);
  copy.set(value);
  return copy.buffer;
}

function readU16(bytes: Uint8Array, offset: number): number { return (bytes[offset] << 8) | bytes[offset + 1]; }

function concatArrays(parts: Uint8Array[]): Uint8Array {
  let size = 0;
  for (const part of parts) size += part.length;
  const result = new Uint8Array(size);
  let offset = 0;
  for (const part of parts) { result.set(part, offset); offset += part.length; }
  return result;
}

function sha256SPKI(publicKey: cryptoFramework.PubKey): string {
  // X509Cert.getPublicKey().getEncoded() supplies SubjectPublicKeyInfo; its format label is not present on every runtime.
  const spki = publicKey.getEncoded().data;
  if (!spki || spki.length < 32 || spki[0] !== 0x30) throw new Error('pin_spki_encoding');
  const md = cryptoFramework.createMd('SHA256');
  md.updateSync({ data: spki });
  const digest = md.digestSync();
  return new util.Base64Helper().encodeToStringSync(digest.data, util.Type.BASIC_URL_SAFE).replace(/=+$/, '');
}

async function certificateMatchesPin(encoded: cert.EncodingBlob, pin: string): Promise<boolean> {
  if ((encoded.encodingFormat !== cert.EncodingFormat.FORMAT_DER && encoded.encodingFormat !== cert.EncodingFormat.FORMAT_PEM) ||
    encoded.data.length > 128 * 1024) return false;
  const x509 = await cert.createX509Cert(encoded);
  const actual = await sha256SPKI(x509.getPublicKey());
  return constantTimeEqual(actual, pin);
}

function constantTimeEqual(left: string, right: string): boolean {
  let difference = left.length ^ right.length;
  const max = Math.max(left.length, right.length);
  for (let i = 0; i < max; i++) difference |= (left.charCodeAt(i) || 0) ^ (right.charCodeAt(i) || 0);
  return difference === 0;
}

function errorCode(body: string, path: string, method: string, status: number): string {
  if (!body || body.length > 64 * 1024) return 'http_error';
  try {
    const parsed = JSON.parse(body) as Record<string, Object>;
    const code = parsed['code'];
    // Older hubs reject dest=attachment before reading any file bytes. Preserve that exact refusal for a temp upload.
    if ((code === undefined || code === 'bad_request') && status === 400 && method === 'POST' && /^\/api\/v1\/machines\/[^/]+\/files\?/.test(path) &&
      /[?&]dest=attachment(?:&|$)/.test(path) && (parsed['error'] === 'unknown dest' || parsed['detail'] === 'unknown dest'))
      return 'unknown_upload_destination';
    // The Hub exposes both a general HTTP code and a precise receipt error. A missing
    // operation can be checked safely only on its authenticated operation-status route.
    if (method === 'GET' && status === 404 && code === 'not_found' && parsed['error'] === 'no such operation' &&
      /^\/api\/v1\/ops\/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(path)) return 'no_such_operation';
    if (typeof code === 'string' && code.length <= 128) return code;
    const error = parsed['error'];
    if (typeof error === 'string' && error.length <= 128) return error;
  } catch (_) { }
  return 'http_error';
}

export interface HubRequestMetrics extends HttpRequestTelemetryInput {
  fetchMs: number;
  timeInfo?: Record<string, number>;
}
export type HubRequestTelemetryObserver = (metrics: HubRequestMetrics) => void;
export type HubSocketLifecycleObserver = (event: SocketLifecycle, restart: boolean, connectionKey: number, end?: SocketEnd) => void;

// Keep the response, request, headers and error text on this side of the observer boundary.
function readResponseMetrics(metrics: HubRequestMetrics, response: rcp.Response): void {
  metrics.status = response.statusCode;
  try {
    const version = response.httpVersion;
    if (version === '1.0' || version === '1.1' || version === '2' || version === '3') metrics.alpn = 'http/' + version;
    const source = response.timeInfo as Object as Record<string, number>;
    if (source) {
      const times: Record<string, number> = {};
      for (const key of ['nameLookupTimeMs', 'connectTimeMs', 'tlsHandshakeTimeMs', 'preTransferTimeMs',
        'startTransferTimeMs', 'totalTimeMs', 'dnsTime', 'tcpTime', 'tlsTime', 'firstSendTime', 'firstRecvTime', 'totalTime']) {
        const value = source[key];
        if (Number.isFinite(value) && value >= 0) times[key] = value;
      }
      metrics.timeInfo = times;
    }
  } catch (_) {}
}

export class HubTransport {
  private static requestObserver?: HubRequestTelemetryObserver;
  private static socketObserver?: HubSocketLifecycleObserver;
  private static includeSocketEnd: boolean = false;
  private static demoMode: () => boolean = (): boolean => false;
  static setDemoModeSource(source: () => boolean): void { HubTransport.demoMode = source; }
  static telemetryEnabled(): boolean { return !HubTransport.demoMode(); }

  // The event owner shares this fence with its verified replacement, never with a probe.
  reconnectFence: ReconnectEpochFence = new ReconnectEpochFence();

  static setRequestTelemetryObserver(observer?: HubRequestTelemetryObserver): void {
    HubTransport.requestObserver = observer;
  }

  static setSocketLifecycleObserver(observer?: HubSocketLifecycleObserver, includeEnd: boolean = false): void {
    HubTransport.includeSocketEnd = includeEnd;
    HubTransport.socketObserver = observer;
  }

  static detachTelemetryObservers(request: HubRequestTelemetryObserver, socketObserver: HubSocketLifecycleObserver): void {
    if (HubTransport.requestObserver === request) HubTransport.requestObserver = undefined;
    if (HubTransport.socketObserver === socketObserver) HubTransport.socketObserver = undefined;
  }

  static cancelSocketRecovery(key: number): void {
    try { HubTransport.socketObserver?.('closed', false, key); } catch (_) {}
  }

  private socketEvent(event: SocketLifecycle, restart: boolean = false, end?: SocketEnd): void {
    if (!HubTransport.socketObserver || this.connectionKey === undefined || this.streamPath !== '/api/v1/ws') return;
    try {
      if (!HubTransport.telemetryEnabled()) return;
      if (end && HubTransport.includeSocketEnd) HubTransport.socketObserver(event, restart, this.connectionKey, end);
      else HubTransport.socketObserver(event, restart, this.connectionKey);
    } catch (_) {}
  }

  // A replacement can already be live by the time the close handshake settles.
  // Retire the old socket once, at the start of the handshake, not after the write.
  beginReplacement(reason: LinkSwitchReason): void {
    if (!this.helloSent || this.closed || this.closing) return;
    this.helloSent = false;
    this.socketEvent('switch', false, { reason: reason });
  }

  private finishSocketTelemetry(event: 'closed' | 'drop', end?: SocketEnd): void {
    if (!this.helloSent) return;
    this.helloSent = false;
    this.socketEvent(event, event === 'drop' && (this.restartAnnounced || this.closeCode === 1012), end);
  }

  private static sessionPathPreference: rcp.SessionPathPreference = 'auto';
  static setSessionPathPreference(preference: rcp.SessionPathPreference): void {
    if (preference === 'auto' || preference === 'mptcp' || preference === 'cellular-if-could') {
      HubTransport.sessionPathPreference = preference;
    }
  }
  static getSessionPathPreference(): rcp.SessionPathPreference {
    return HubTransport.sessionPathPreference;
  }
  private createRcpSession(): rcp.Session {
    const preference = HubTransport.sessionPathPreference;
    if (!this.proxy && preference !== 'auto') {
      try {
        const config: rcp.SessionConfiguration = { sessionPathPreference: preference };
        return rcp.createSession(config);
      } catch (_) {}
    }
    return rcp.createSession();
  }
  private readonly endpoint: ParsedEndpoint;
  private readonly hubId: string;
  private readonly token: string;
  private readonly pin: string;
  private readonly managerId: string;
  private readonly streamPath: string;
  private readonly proxy: TransportProxy | undefined;
  private children: HubTransport[] = [];
  private generation: number = 1;
  private closed: boolean = false;
  private pinValidation: string = 'not_called';
  private connectionStage: string = 'idle';
  private closing: boolean = false;
  private backpressure: TransportBackpressureQueue = new TransportBackpressureQueue();
  private queuedEntries: Map<number, QueuedSendEntry> = new Map();
  private requests: Set<rcp.Session> = new Set();
  private tlsSocket: socket.TLSSocket | undefined;
  private tcpSocket: socket.TCPSocket | undefined;
  private messageCallback: ((payload: string) => void) | undefined;
  private binaryCallback: ((payload: ArrayBuffer) => void) | undefined;
  private stateCallback: ((state: string, cause?: Error) => void) | undefined;
  private socketMessageListener: ((info: socket.SocketMessageInfo) => void) | undefined;
  private socketErrorListener: ((error: Error) => void) | undefined;
  private socketCloseListener: (() => void) | undefined;
  private rx = new SocketReceiveBuffer();
  private readonly inboundLimit: number;
  private upgraded: boolean = false;
  private socketTrusted: boolean = false;
  private upgradeRequested: boolean = false;
  private openResolve: (() => void) | undefined;
  private openReject: ((error: Error) => void) | undefined;
  private fragmentOpcode: number = 0;
  private fragmentParts: Uint8Array[] = [];
  private fragmentSize: number = 0;
  private sendQueue: Promise<void> = Promise.resolve();
  private connectionKey?: number;
  private helloSent: boolean = false;
  private restartAnnounced: boolean = false;
  private closeCode: number = 0;
  private closeReason: string = '';
  private awaitingAdmissionRejection: boolean = false;
  private admissionErrorDelivered: boolean = false;

  private readonly access: HubAccess | undefined;
  private readonly credentialOrigin: string;
  private readonly debugLoopbackMock: boolean;
  private readonly assistantEtagCache: AssistantProfileEtagCache = new AssistantProfileEtagCache();

  constructor(config: EndpointConfig, streamPath: string = '/api/v1/ws') {
    this.endpoint = endpointParts(config.baseUrl);
    this.access = config.access; this.credentialOrigin = hubCredentialOrigin(config.baseUrl);
    this.hubId = config.hubId;
    this.token = config.token;
    // Preserve hub SHA-256 `fp` pins on saved EndpointConfig/HubProfile, stripping only per-connection when dialing LAN HTTP alternates.
    this.pin = (this.endpoint.scheme !== 'https' && isLanAltUrl(config.baseUrl)) ? '' : config.pin;
    const isVideoStream = /^\/api\/v1\/machines\/[^/]+\/screen\/video\/connect(?:\?|$)/.test(streamPath);
    this.inboundLimit = streamPath === '/api/v1/ws' ? MAX_HUB_EVENT_BYTES : isVideoStream ? 8 * 1024 * 1024 : MAX_FRAME_BYTES;
    this.managerId = config.managerId; this.streamPath = streamPath; routePath(this.endpoint, streamPath);
    this.proxy = config.proxy;
    if (this.proxy && (this.endpoint.scheme !== 'https' || this.proxy.host !== '127.0.0.1' || !this.pin)) throw new Error('ssh_invalid_config');
    this.debugLoopbackMock = config.debugLoopbackMock === true && config.literalLoopback && isDebugLoopbackMockUrl(config.baseUrl);
    if (config.debugLoopbackMock && !this.debugLoopbackMock) throw new Error('credentials_require_https');
    if (this.token && this.endpoint.scheme !== 'https' && !isLanAltUrl(config.baseUrl) && !this.debugLoopbackMock) throw new Error('credentials_require_https');
    if (this.pin && this.endpoint.scheme !== 'https') throw new Error('pin_requires_https');
  }

  getCloseCode(): number { return this.closeCode; }
  getCloseReason(): string { return this.closeReason; }

  private streamNetwork:StreamNetworkRule|undefined;
  private outgoingLimit(opcode:number):number {
    if(opcode===1 && this.streamNetwork && /^\/api\/v1\/recordings\/[a-f0-9-]{36}\/audio$/.test(this.streamPath))return 8704*1024;
    return MAX_FRAME_BYTES;
  }
  /** Local equality witness for a recording consent across app restarts. No device credential enters its manifest. */
  meetingCredentialKey():string {
    this.assertLive(this.generation);
    if(!this.token)throw new Error('missing_credential');
    const md=cryptoFramework.createMd('SHA256');
    md.updateSync({data:utf8('persona.meeting.consent.v1\u0000'+this.token)});
    return new util.Base64Helper().encodeToStringSync(md.digestSync().data,util.Type.BASIC_URL_SAFE).replace(/=+$/,'');
  }
  stream(path: string, network?:StreamNetworkRule): HubTransport {
    this.assertLive(this.generation); this.children = this.children.filter((child: HubTransport) => !child.closed);
    if (this.children.length >= 4) throw new Error('stream_limit');
    const streamManager = extensionStreamManagerOverride(path, this.managerId);
    const config = new EndpointConfig(this.endpoint.origin + this.endpoint.basePath, this.hubId, this.token, this.pin, streamManager, [], this.proxy, this.access);
    config.debugLoopbackMock = this.debugLoopbackMock;
    if (network && (!network.current() || this.proxy && network.directOnly)) throw new Error('audio_network_unverified');
    const child = new HubTransport(config, path); child.streamNetwork=network; this.children.push(child); return child;
  }
  private assertLive(generation: number): void {
    if (this.closed || this.closing || generation !== this.generation || this.proxy && !this.proxy.isCurrent()) throw new HttpFailure(0, 'connection_closed');
  }

  private clientMetadata(): ClientMetadata {
    const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
    const os: ClientOSMetadata = { name: 'HarmonyOS', version: deviceInfo.osFullName, sdk: deviceInfo.sdkApiVersion };
    const version = /^[A-Za-z0-9._+-]{1,64}$/.test(info.versionName) ? info.versionName : String(info.versionCode);
    return { platform: 'harmony', version: version, build: String(info.versionCode), os: os };
  }
  private appBuildNumber(): number {
    try {
      const parsed = Number(this.clientMetadata().build);
      return Number.isFinite(parsed) && parsed > 0 ? Math.trunc(parsed) : 0;
    } catch (_) {
      return 0;
    }
  }
  private clientHeaders(): Record<string, string> {
    const metadata = this.clientMetadata(), identity = metadata.platform + '/' + metadata.version;
    const headers: Record<string, string> = {
      'X-Persona-Client': identity,
      'X-Persona-Source': 'app',
      'Accept-Language': clientLocale(i18n.getSystemLanguage()),
      'X-Persona-Elicitation': '1'
    };
    const compatHeaders = hubCompatHeaders(metadata.build, CLIENT_PROTOCOL, MIN_HUB_PROTOCOL);
    for (const key of Object.keys(compatHeaders)) {
      headers[key] = compatHeaders[key];
    }
    headers[legacyClientHeader] = identity; return headers;
  }

  hello(features: string[]): boolean {
    const identity = JSON.parse(JSON.stringify(this.clientMetadata())) as Record<string, Object>;
    identity['type'] = 'client_hello';
    const advertised: string[] = features.slice();
    for (const flag of [AGENT_MESSAGE_HOLD, 'session_live', 'session_live_tools', CLOSEOUT_MARKDOWN_FEATURE]) {
      if (!advertised.includes(flag)) advertised.push(flag);
    }
    identity['features'] = advertised;
    identity['locale'] = clientLocale(i18n.getSystemLanguage());
    identity['client_protocol'] = CLIENT_PROTOCOL;
    identity['min_hub_protocol'] = MIN_HUB_PROTOCOL;
    const sent = this.send(JSON.stringify(identity));
    // Only the admitted event connection answers the Hub hello. Pairing probes
    // read the same frame and immediately close, without sending client_hello.
    if (sent && !this.helloSent && this.streamPath === '/api/v1/ws') {
      this.helloSent = true;
      this.socketEvent('hello');
    }
    return sent;
  }
  private authHeaders(includeManager:boolean = true): Record<string, string> {
    const headers = this.clientHeaders();
    this.access?.apply(this.credentialOrigin, headers);
    if (this.token) headers['Authorization'] = 'Bearer ' + this.token;
    if (includeManager && this.managerId) headers['X-Persona-Manager'] = this.managerId;
    return headers;
  }

  private accessDenial(status: number, header: (name: string) => string, body?: Uint8Array): HttpFailure | undefined {
    let blocked = false;
    const location = header('location');
    if (status >= 300 && status < 400 && location) {
      try {
        const host = url.URL.parseURL(location, this.endpoint.origin).hostname.toLowerCase();
        blocked = host === 'cloudflareaccess.com' || host.endsWith('.cloudflareaccess.com');
      } catch (_) {}
    }
    if (!blocked && header('content-type').toLowerCase().includes('html')) {
      if (body && body.length) {
        const text = utf8String(body.subarray(0, 64 * 1024), false).toLowerCase();
        blocked = text.includes('cloudflareaccess.com') || text.includes('/cdn-cgi/access/');
      } else {
        blocked = (status === 401 || status === 403) && (!!header('cf-ray') || header('server').toLowerCase().includes('cloudflare'));
      }
    }
    if (!blocked) return undefined;
    return new HttpFailure(status, this.access?.origin === this.credentialOrigin ? 'cloudflare_access_rejected' : 'cloudflare_access_required');
  }

  private async validateContextPin(context: rcp.ValidationContext): Promise<boolean> {
    this.pinValidation = 'missing_certificate';
    if (!this.pin) return false;
    try {
      let encoded: cert.EncodingBlob;
      if (context.x509Certs && context.x509Certs.length) encoded = await context.x509Certs[0].getEncoded();
      else if (context.pemCerts && context.pemCerts.length) encoded = { data: utf8(context.pemCerts[0]), encodingFormat: cert.EncodingFormat.FORMAT_PEM };
      else return false;
      const valid = await certificateMatchesPin(encoded, this.pin); this.pinValidation = valid ? 'matched' : 'pin_mismatch'; return valid;
    } catch (error) {
      const fields = error as Object as Record<string, Object>, code = fields ? fields['code'] : undefined;
      this.pinValidation = error instanceof Error && /^[a-z_0-9]{1,64}$/.test(error.message) ? error.message : typeof code === 'number' ? String(code) : 'validation_unavailable';
      return false;
    }
  }

  private async requestData(path: string, method: string, body: rcp.RequestContent | undefined, contentType: string, limit: number, opId: string, acceptTransfer: boolean = false, transferTimeout: number = REQUEST_TIMEOUT_MS, extraHeaders?: Record<string, string>, allowNotModified: boolean = false, binaryOptions?: BinaryReadOptions,
    textBytes?: number, previousTry?: HubRequestMetrics): Promise<BytesResponse> {
    const generation = this.generation; this.assertLive(generation);
    const verb = method.toUpperCase();
    if (!['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD'].includes(verb)) throw new Error('invalid_method');
    if (isAssistantMutationRequest(verb, path)) this.assistantEtagCache.clear();
    const suppressManager = !!extraHeaders &&
      Object.keys(extraHeaders).some((k: string) => k.toLowerCase() === 'x-persona-manager' && extraHeaders[k] === '');
    const target = this.endpoint.origin + routePath(this.endpoint, path),
      headers = this.authHeaders(!defaultHealthIntakeRoute(path, verb) && !suppressManager);
    let callerFeatures = '';
    if (extraHeaders) {
      for (const headerName of Object.keys(extraHeaders)) {
        const headerVal = extraHeaders[headerName];
        if (!/^[A-Za-z0-9-]+$/.test(headerName) || typeof headerVal !== 'string' || /[\r\n\u0000]/.test(headerVal)) continue;
        if (headerName.toLowerCase() === 'x-persona-manager' && headerVal === '') continue;
        if (headerName.toLowerCase() === 'x-persona-features') {
          callerFeatures = callerFeatures ? callerFeatures + ', ' + headerVal : headerVal;
          continue;
        }
        headers[headerName] = headerVal;
      }
    }
    const plainAssistantGet = isPlainAssistantProfileGet(verb, path);
    const callerIfNoneMatch = extractHeaderCaseInsensitive(extraHeaders, 'if-none-match');
    const useAssistantCache = plainAssistantGet && !allowNotModified && !callerIfNoneMatch;
    const assistantCacheKey = plainAssistantGet ? assistantProfileCacheKey(path, extraHeaders, this.managerId, suppressManager) : '';
    const cachedAssistantEntry = useAssistantCache ? this.assistantEtagCache.get(assistantCacheKey) : undefined;
    if (cachedAssistantEntry) headers['If-None-Match'] = cachedAssistantEntry.etag;
    const messagePost = isAgentMessagePost(verb, path);
    const outboundApprovalPost = isOutboundMessagesApprovalPost(verb, path);
    const resolvedFeatures = resolveHttpFeaturesHeader(verb, path, callerFeatures);
    if (resolvedFeatures) headers['X-Persona-Features'] = resolvedFeatures;
    if (body !== undefined) headers['Content-Type'] = contentType;
    if (opId) {
      if (!/^[A-Za-z0-9._:-]{1,128}$/.test(opId)) throw new Error('invalid_operation_id');
      headers['X-Persona-Op-Id'] = opId; headers[legacyOperationHeader] = opId;
    }
    const session = this.createRcpSession(); this.requests.add(session);
    const request = new rcp.Request(target, verb as rcp.HttpMethod, headers, body);
    // Long-running machine endpoints: zip/copy (10m), worktree add/create/remove/delete (165s),
    // file write/mkdir/content (2m), git pull (100s), and close_finished (60s).
    const pathOnly = path.split('?')[0];
    const fileLongRequest = verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/files\/(zip|copy)$/.test(pathOnly);
    const worktreeRequest = verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/worktree\/(create|delete|add|remove)$/.test(pathOnly);
    const fileEditRequest = (verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/files\/(write|mkdir)$/.test(pathOnly)) ||
      (verb === 'PUT' && /^\/api\/v1\/machines\/[^/]+\/files\/content$/.test(pathOnly));
    const pullRequest = verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/git\/pull$/.test(pathOnly);
    const closeFinishedRequest = verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/panes\/close_finished$/.test(pathOnly);
    const storageLongRequest = verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/(storage\/trash\/purge|cleanup)$/.test(pathOnly);
    const doctorFixRequest = verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/doctor\/fix$/.test(pathOnly);
    const storageTrashRequest = verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/storage\/trash$/.test(pathOnly);
    const extensionUploadChunkRequest = verb === 'PUT' && /^\/api\/v1\/extensions\/[^/]+\/-\/uploads\/[^/]+$/.test(pathOnly);
    const offloadRunRequest = verb === 'POST' && /^\/api\/v1\/extensions\/[^/]+\/-\/offload\/[^/]+\/run$/.test(pathOnly);
    const doctorOrPhoneScreenRequest = (verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/computer\/phone-screen$/.test(pathOnly)) ||
      (verb === 'GET' && /^\/api\/v1\/machines\/[^/]+\/doctor$/.test(pathOnly));
    const machineOpsMidRequest = (verb === 'GET' && /^\/api\/v1\/machines\/[^/]+\/(desktop|computer)$/.test(pathOnly)) ||
      (verb === 'PUT' && /^\/api\/v1\/machines\/[^/]+\/(computer|engine)$/.test(pathOnly)) ||
      (verb === 'POST' && /^\/api\/v1\/machines\/[^/]+\/(computer\/(install|grant|cancel|lock|unlocking)|storage\/trash\/undo)$/.test(pathOnly));
    const clipboardOrInventoryRequest = ((verb === 'GET' || verb === 'PUT' || verb === 'POST') &&
      /^\/api\/v1\/machines\/[^/]+\/(?:computer\/)?clipboard$/.test(pathOnly)) ||
      (verb === 'GET' && /^\/api\/v1\/extensions\/[^/]+\/-\/offload\/[^/]+\/inventory$/.test(pathOnly));
    const responseTimeout = fileLongRequest ? 600000
      : worktreeRequest ? 165000
      : (fileEditRequest || storageLongRequest || extensionUploadChunkRequest) ? 120000
      : pullRequest ? 100000
      : doctorFixRequest ? 65000
      : (closeFinishedRequest || storageTrashRequest) ? 60000
      : (offloadRunRequest || doctorOrPhoneScreenRequest) ? 50000
      : machineOpsMidRequest ? 35000
      : clipboardOrInventoryRequest ? 25000
      : transferTimeout;
    const inactivityTimeout = binaryOptions ? Math.min(responseTimeout, REQUEST_TIMEOUT_MS) : responseTimeout;
    request.configuration = { transfer: { autoRedirect: false, timeout: { connectMs: REQUEST_TIMEOUT_MS, transferMs: responseTimeout, inactivityMs: inactivityTimeout } },
      security: { remoteValidation: this.pin ? (context: rcp.ValidationContext) => this.validateContextPin(context) : 'system' } };
    if (this.debugLoopbackMock) request.configuration.proxy = 'no-proxy';
    if (this.proxy) request.configuration.proxy = { url: 'http://' + this.proxy.host + ':' + this.proxy.port,
      createTunnel: 'always', security: { serverAuthentication: { authenticationType: 'basic', credential: {
        username: this.proxy.username, password: this.proxy.password } } } };
    request.cacheControl = { noCache: true, noStore: true };
    const observer = HubTransport.telemetryEnabled() ? HubTransport.requestObserver : undefined;
    let metrics: HubRequestMetrics | undefined;
    if (observer && isMeasuredRequest(pathOnly)) {
      const now = Date.now();
      metrics = { method: verb, path: urlTemplate(pathOnly), startMs: previousTry?.startMs ?? now, fetchMs: now,
        endMs: now, status: 0, tries: (previousTry?.tries ?? 0) + 1, redirects: 0,
        requestBytes: textBytes ?? (body instanceof ArrayBuffer ? body.byteLength : 0) };
      try { request.configuration.tracing = { collectTimeInfo: true }; } catch (_) {}
    }
    const chunks: Uint8Array[] = []; let received = 0, overLimit = false, dispatched = false;
    let retryUncachedAssistantGet = false, cancelledByCaller = false, requestActive = true;
    const cancel = (): void => {
      if (!requestActive || cancelledByCaller || overLimit) return;
      cancelledByCaller = true;
      chunks.length = 0;
      if (dispatched) { try { session.cancel(request); } catch (_) {} }
    };
    request.destination = (chunk: ArrayBuffer): void => {
      if (!requestActive || overLimit || cancelledByCaller) return;
      if (received + chunk.byteLength > limit) {
        overLimit = true;
        chunks.length = 0;
        session.cancel(request);
        return;
      }
      received += chunk.byteLength; chunks.push(new Uint8Array(chunk).slice());
    };
    try {
      binaryOptions?.bindCancel(cancel);
      if (cancelledByCaller) throw new HttpFailure(0, 'request_updated');
      if(this.streamNetwork && (!this.streamNetwork.current() || this.streamNetwork.directOnly))throw new HttpFailure(0,'audio_network_unverified');
      this.assertLive(generation); dispatched = true; const response = await session.fetch(request);
      if (metrics) readResponseMetrics(metrics, response);
      if (cancelledByCaller) throw new HttpFailure(0, 'request_updated');
      this.assertLive(generation);
      if (overLimit) throw new HttpFailure(0, 'response_too_large');
      const bytes = concatArrays(chunks);
      const header = (name: string): string => {
        const key = Object.keys(response.headers).find((k: string) => k.toLowerCase() === name);
        const value = key ? response.headers[key] : undefined;
        return typeof value === 'string' ? value : Array.isArray(value) ? value.join(', ') : '';
      };
      if (metrics) {
        try {
          metrics.decodedBytes = received;
          const length = header('content-length');
          // HEAD and 304 can advertise bytes that were not sent. RCP does not report
          // encoded header size, so leave total response size absent rather than guessing.
          if (verb === 'HEAD' || metrics.status === 304 || metrics.status === 204) metrics.bodyBytes = 0;
          else if (/^\d+$/.test(length)) metrics.bodyBytes = Number(length);
          else if (!header('content-encoding')) metrics.bodyBytes = received;
        } catch (_) {}
      }
      const denied = this.accessDenial(response.statusCode, header, bytes);
      if (denied) throw new HttpFailure(denied.status, denied.code, !['GET','HEAD'].includes(verb) && denied.status >= 200 && denied.status < 300);
      const collectedHeaders: Record<string, string> = {};
      for (const hKey of Object.keys(response.headers)) {
        const rawVal = response.headers[hKey];
        const strVal = typeof rawVal === 'string' ? rawVal : Array.isArray(rawVal) ? rawVal.join(', ') : '';
        if (strVal) collectedHeaders[hKey.toLowerCase()] = strVal;
      }
      if (response.statusCode === 304 && (verb === 'GET' || verb === 'HEAD')) {
        if (allowNotModified) {
          return { data: new ArrayBuffer(0), contentType: '', status: 304, headers: collectedHeaders };
        }
        if (useAssistantCache && cachedAssistantEntry) {
          if (this.assistantEtagCache.get(assistantCacheKey)) {
            const refreshedTag = extractHeaderCaseInsensitive(collectedHeaders, 'etag');
            if (refreshedTag) this.assistantEtagCache.touchEtag(assistantCacheKey, refreshedTag);
            const mergedHeaders: Record<string, string> = {};
            for (const cKey of Object.keys(cachedAssistantEntry.headers)) mergedHeaders[cKey] = cachedAssistantEntry.headers[cKey];
            for (const nKey of Object.keys(collectedHeaders)) mergedHeaders[nKey] = collectedHeaders[nKey];
            return {
              data: cachedAssistantEntry.bytes.slice().buffer as ArrayBuffer,
              contentType: cachedAssistantEntry.contentType,
              status: 200,
              headers: mergedHeaders
            };
          }
          retryUncachedAssistantGet = true;
        }
      }
      if (!retryUncachedAssistantGet) {
        if (response.statusCode >= 300 && response.statusCode < 400) throw new HttpFailure(response.statusCode, 'redirect_refused');
        const text = response.statusCode < 200 || response.statusCode >= 300 ? utf8String(bytes, false) : '';
        if (response.statusCode === 202 && !['GET', 'HEAD'].includes(verb) && !acceptTransfer && !offloadRunRequest && !outboundApprovalPost) {
          const receipt = utf8String(bytes, false);
          if (!recordedDecision202(verb, path, receipt)) {
            const state = messagePost ? heldReceipt202(receipt, opId) : 'pending';
            if (state !== 'held') throw new HttpFailure(202, state === 'unknown' ? 'result_unknown' : 'pending', true, state === 'pending');
          }
        }
        if (response.statusCode < 200 || response.statusCode >= 300) {
          const requestId = header('x-request-id');
          const userMessage = hubUserMessage(response.statusCode, text, requestId) || publicMutationError(verb, path, response.statusCode, text);
          const overlap = planOverlapRef(verb, path, response.statusCode, text);
          throw new HttpFailure(response.statusCode, errorCode(text, path, verb, response.statusCode),
            !['GET', 'HEAD'].includes(verb) && writeResultUnknown(response.statusCode, text, pullRequest), false, userMessage, requestId,
            overlap?.todoId || '', overlap?.todoTitle || '', overlap?.todoUrl || '', text);
        }
        const responseType = response.headers['content-type'] || response.headers['Content-Type'];
        const responseContentType = typeof responseType === 'string' ? responseType : '';
        if (response.statusCode === 200 && plainAssistantGet) {
          const responseEtag = normalizeHttpEtag(extractHeaderCaseInsensitive(collectedHeaders, 'etag'));
          if (responseEtag && bytes.byteLength > 0) {
            this.assistantEtagCache.set(assistantCacheKey, responseEtag, bytes, responseContentType, collectedHeaders);
          }
        }
        return {
          data: toArrayBuffer(bytes),
          contentType: responseContentType,
          status: response.statusCode,
          headers: collectedHeaders
        };
      }
    } catch (error) {
      // A completed HTTP response can reject the application request without a transport error.
      if (metrics && (cancelledByCaller || !metrics.status)) {
        metrics.errorKind = cancelledByCaller ? 'cancelled' : 'transport';
        try {
          const code = (error as Object as Record<string, Object>)?.['code'];
          if (typeof code === 'number') metrics.errorCode = code;
        } catch (_) {}
      }
      if (cancelledByCaller) throw new HttpFailure(0, 'request_updated');
      if (error instanceof HttpFailure) throw new HttpFailure(error.status, error.code, error.resultUnknown || (dispatched && !['GET', 'HEAD'].includes(verb) && (error.status === 0 || error.status >= 300 && error.status < 400)), error.resultPending, error.userMessage, error.requestId, error.todoId, error.todoTitle, error.todoUrl, error.rawBody);
      const fields = error as Object as Record<string, Object>, code = fields ? fields['code'] : undefined;
      const diagnostic = overLimit ? 'response_too_large' : (code === 2300060 || code === 1007900060) && this.pin ? 'tls_' + this.pinValidation : typeof code === 'number' ? 'transport_failed_' + code : 'transport_failed';
      throw new HttpFailure(0, diagnostic, dispatched && !['GET', 'HEAD'].includes(verb));
    } finally {
      requestActive = false; this.requests.delete(session); try { session.close(); } catch (_) {}
      if (observer && metrics && observer === HubTransport.requestObserver && !retryUncachedAssistantGet) {
        try {
          metrics.endMs = Math.max(metrics.startMs, Date.now());
          observer(metrics);
        } catch (_) {}
      }
    }
    return this.requestData(path, method, body, contentType, limit, opId, acceptTransfer, transferTimeout, extraHeaders,
      allowNotModified, binaryOptions, textBytes, metrics);
  }

  async requestWithResponse(
    path: string,
    method: string = 'GET',
    body: string = '',
    opId: string = '',
    allowNotModified: boolean = false,
    transferTimeout: number = REQUEST_TIMEOUT_MS,
    extraHeaders?: Record<string, string>
  ): Promise<HttpTextResponse> {
    const verb = method.toUpperCase();
    const requestLimit = maxRequestBytesFor(verb, path, MAX_HTTP_BYTES);
    const textBytes = utf8(body).length;
    if (textBytes > requestLimit) throw new HttpFailure(0, 'request_too_large');
    const responseLimit = verb === 'GET' && path.split('?')[0] === '/api/v1/sessions' ? MAX_HUB_EVENT_BYTES : MAX_HTTP_BYTES;
    const response = await this.requestData(path, method, body || undefined, 'application/json', responseLimit, opId, false, transferTimeout, extraHeaders, allowNotModified, undefined, textBytes);
    let text = '';
    try { text = response.status === 304 ? '' : utf8String(new Uint8Array(response.data), true); }
    catch (_) { throw new HttpFailure(0, 'response_invalid', !['GET', 'HEAD'].includes(verb)); }
    return {
      status: response.status || 200,
      body: text,
      headers: response.headers || {}
    };
  }
  async request(path: string, method: string = 'GET', body: string = '', opId: string = '', messageRequestBytes: number = MAX_HTTP_BYTES, transferTimeout: number = REQUEST_TIMEOUT_MS, extraHeaders?: Record<string, string>): Promise<string> {
    const verb = method.toUpperCase();
    const requestLimit = maxRequestBytesFor(verb, path, messageRequestBytes);
    const textBytes = utf8(body).length;
    if (textBytes > requestLimit) throw new HttpFailure(0, 'request_too_large');
    const responseLimit = verb === 'GET' && path.split('?')[0] === '/api/v1/sessions' ? MAX_HUB_EVENT_BYTES : MAX_HTTP_BYTES;
    // Reject stale pages before HubRepository hands them to a reducer, including
    // prefetched reads which were not started by the currently visible List.
    const paged = verb === 'GET' && /^\/api\/v1\/(sessions\/[^/]+\/[^/]+\/items|assistant\/conversations\/[^/]+\/feed)(?:\?|$)/.test(path);
    const fence = this.reconnectFence;
    const ticket = fence.capture();
    const earlier = paged && /[?&]before_seq=/.test(path);
    // Newest-page failures use the transcript's bounded retry policy. An
    // obsolete earlier cursor must instead wait for a fresh reader request.
    const retired = (): HttpFailure => new HttpFailure(0,
      !earlier && /\/items(?:\?|$)/.test(path) ? 'transport_failed' : 'request_updated');
    let response: BytesResponse;
    try {
      response = await this.requestData(path, method, body || undefined, 'application/json', responseLimit, opId, false, transferTimeout, extraHeaders, false, undefined, textBytes);
    } catch (error) {
      if (paged && !fence.current(ticket)) throw retired();
      throw error as Error;
    }
    let text: string;
    try { text = utf8String(new Uint8Array(response.data), true); }
    catch (_) { throw new HttpFailure(0, 'response_invalid', !['GET', 'HEAD'].includes(verb)); }
    if (paged) {
      let writer: Object | undefined;
      try { writer = (JSON.parse(text) as Record<string, Object>)['writer_epoch']; }
      catch (_) { throw new HttpFailure(0, 'response_invalid'); }
      if (this.closed || this.closing || this.reconnectFence !== fence || !fence.admit(ticket, writer)) {
        throw retired();
      }
      if (earlier) fence.noteEarlierPage();
    }
    return text;
  }
  /** Only the transfer protocol defines 202 as a task snapshot; it is still not completion. */
  async requestAccepted(path: string, method: string, body: string): Promise<string> {
    if (path.split('?')[0] !== '/api/v1/files/transfer' || method !== 'POST') throw new Error('invalid_path');
    const textBytes = utf8(body).length;
    if (textBytes > MAX_HTTP_BYTES) throw new HttpFailure(0, 'request_too_large');
    const response = await this.requestData(path, method, body || undefined, 'application/json', MAX_HTTP_BYTES, '', true, REQUEST_TIMEOUT_MS, undefined, false, undefined, textBytes);
    try { return utf8String(new Uint8Array(response.data), true); }
    catch (_) { throw new HttpFailure(0, 'response_invalid', true); }
  }
  async requestBytes(path: string, method: string = 'GET', body?: ArrayBuffer, contentType: string = 'application/octet-stream',
    opId: string = '', requestLimit: number = MAX_BINARY_BYTES, responseLimit: number = MAX_BINARY_BYTES,
    binaryOptions?: BinaryReadOptions, extraHeaders?: Record<string, string>): Promise<BytesResponse> {
    if (body && body.byteLength > requestLimit) throw new HttpFailure(0, 'request_too_large');
    if (!Number.isSafeInteger(responseLimit) || responseLimit < 0) throw new HttpFailure(0, 'invalid_response_limit');
    if (binaryOptions && (method.toUpperCase() !== 'GET' || !Number.isSafeInteger(binaryOptions.transferMs) ||
      binaryOptions.transferMs <= 0 || binaryOptions.transferMs > 600000)) throw new HttpFailure(0, 'invalid_read_options');
    return this.requestData(path, method, body, contentType, Math.min(responseLimit, MAX_BINARY_BYTES), opId, false,
      binaryOptions?.transferMs ?? REQUEST_TIMEOUT_MS, extraHeaders, false, binaryOptions);
  }
  async putMeetingGap(path:string,data:ArrayBuffer):Promise<string>{
    if(!this.streamNetwork || !/^\/api\/v1\/recordings\/[0-9a-f-]{36}\/audio\?at=\d+(?:\.\d+)?$/.test(path) || !data.byteLength || data.byteLength%2 || data.byteLength>64000)
      throw new Error('invalid_audio_gap');
    const result=await this.requestData(path,'PUT',data,'application/octet-stream',MAX_HTTP_BYTES,'');
    return utf8String(new Uint8Array(result.data),true);
  }

  private async withTimeout<T>(promise: Promise<T>, timeout: number, code: string): Promise<T> {
    let timer: number = -1;
    try {
      return await Promise.race([promise, new Promise<T>((_, reject) => {
        timer = setTimeout(() => reject(new Error(code)), timeout);
      })]);
    } finally { if (timer !== -1) clearTimeout(timer); }
  }

  async connect(onMessage: (payload: string) => void, onState?: (state: string, cause?: Error) => void,
    onBinary?: (payload: ArrayBuffer) => void, connectionKey?: number): Promise<void> {
    this.assertLive(this.generation);
    if (this.connectionStage !== 'idle') throw new Error('already_connecting');
    if (!this.token) throw new Error('missing_credential');
    this.messageCallback = onMessage;
    this.binaryCallback = onBinary;
    this.stateCallback = onState;
    const generation = this.generation;
    // Only the event owner supplies a key. Pairing also upgrades /ws, but has no event lifecycle.
    this.connectionKey = connectionKey;
    this.connectionStage = 'open_socket';
    this.socketEvent('attempt');
    try {
      const path = this.streamPath === '/api/v1/ws' ? this.streamPath + '?features=sessions_list,counts_view' : this.streamPath;
      const requestPath = routePath(this.endpoint, path);
      const cancelled = new Promise<void>((_, reject) => { this.openReject = reject; });
      const open = this.endpoint.scheme === 'https' ? this.connectSecure(requestPath, generation) : this.connectPlain(requestPath, generation);
      await Promise.race([open, cancelled]);
      this.assertLive(generation);
      this.connectionStage = 'connected';
      this.socketEvent('ready');
      this.stateCallback?.('ready');
    } catch (error) {
      const fields = error as Object as Record<string, Object>; const code = fields ? fields['code'] : undefined;
      this.failSocket(error instanceof Error ? error : new Error(typeof code === 'number' ? 'native_' + code : 'connect_failed'));
      throw error instanceof Error ? error : new Error('connect_failed');
    } finally { this.openReject = undefined; }
  }

  private attachSocketHandlers(
    onMessage: (info: socket.SocketMessageInfo) => void,
    onError: (error: Error) => void,
    onClose: () => void
  ): void {
    this.socketMessageListener = onMessage;
    this.socketErrorListener = onError;
    this.socketCloseListener = onClose;
    if (this.tlsSocket) {
      this.tlsSocket.on('message', onMessage);
      this.tlsSocket.on('error', onError);
      this.tlsSocket.on('close', onClose);
    } else if (this.tcpSocket) {
      this.tcpSocket.on('message', onMessage);
      this.tcpSocket.on('error', onError);
      this.tcpSocket.on('close', onClose);
    }
  }

  private async directPeers(): Promise<socket.NetAddress[]> {
    const host = this.endpoint.hostname, port = this.endpoint.port, family = numericFamily(host);
    if (family) return [{ address: host, port: port, family: family }];
    this.connectionStage = 'resolve_address';
    const answers = await this.withTimeout(connection.getAddressesByName(host), REQUEST_TIMEOUT_MS, 'dns_timeout');
    const ipv4: socket.NetAddress[] = [], ipv6: socket.NetAddress[] = [], seen = new Set<string>();
    for (const answer of answers) {
      const kind = numericFamily(answer.address);
      if (!kind || seen.has(answer.address)) continue;
      seen.add(answer.address);
      (kind === 2 ? ipv6 : ipv4).push({ address: answer.address, port: port, family: kind });
    }
    const peers: socket.NetAddress[] = [];
    for (let index = 0; index < Math.max(ipv4.length, ipv6.length); index++) {
      if (index < ipv6.length) peers.push(ipv6[index]);
      if (index < ipv4.length) peers.push(ipv4[index]);
    }
    if (!peers.length) throw new Error('dns_no_addresses');
    return peers;
  }

  private async openDirectSocket(generation: number, deadline: number): Promise<DirectSocket> {
    const peers = await this.directPeers();
    this.assertLive(generation);
    this.connectionStage = 'connect_tcp';
    for (let index = 0; index < peers.length; index++) {
      const remaining = deadline - Date.now();
      if (remaining <= 0) throw new Error('connect_timeout');
      const count = peers.length - index;
      const timeout = count === 1 ? remaining : Math.min(NEXT_ADDRESS_TIMEOUT_MS, Math.ceil(remaining / count));
      const peer = peers[index], tcp = socket.constructTCPSocketInstance();
      this.tcpSocket = tcp;
      try {
        if(this.streamNetwork?.directOnly)await tcp.bind({address:peer.family===2 ? '::':'0.0.0.0',port:0,family:peer.family});
        if (this.streamNetwork) await this.streamNetwork.bind(tcp);
        await this.withTimeout(tcp.connect({ address: peer, timeout: timeout }), timeout, 'connect_timeout');
        this.assertLive(generation);
        return { tcp: tcp, family: peer.family || 1 };
      } catch (error) {
        if (this.tcpSocket === tcp) {
          this.tcpSocket = undefined;
          tcp.close().catch((): void => {});
        }
        this.assertLive(generation);
        if (index === peers.length - 1) throw error as Error;
      }
    }
    throw new Error('connect_timeout');
  }

  private async connectSecure(requestPath: string, generation: number): Promise<void> {
    const deadline = Date.now() + REQUEST_TIMEOUT_MS;
    let ws: socket.TLSSocket, family: number;
    if (this.proxy) {
      family = numericFamily(this.endpoint.hostname) === 2 ? 2 : 1;
      ws = socket.constructTLSSocketInstance();
      this.tlsSocket = ws;
      this.connectionStage = 'bind_tls';
      await ws.bind({ address: family === 2 ? '::' : '0.0.0.0', port: 0, family: family });
    } else {
      const direct = await this.openDirectSocket(generation, deadline);
      this.assertLive(generation);
      // NetworkKit transfers the connected descriptor to TLS. Only TCP failures try another address.
      ws = socket.constructTLSSocketInstance(direct.tcp);
      this.tlsSocket = ws;
      this.tcpSocket = undefined;
      family = direct.family;
    }
    this.assertLive(generation);
    this.attachSocketHandlers((info: socket.SocketMessageInfo) => this.receive(info.message),
      (error: Error) => this.failSocket(error), () => this.failSocket(new Error('socket_closed')));
    this.connectionStage = 'connect_tls';
    const timeout = this.proxy ? REQUEST_TIMEOUT_MS : deadline - Date.now();
    if (timeout <= 0) throw new Error('connect_timeout');
    const options: socket.TLSConnectOptions = {
      address: { address: this.endpoint.hostname, port: this.endpoint.port, family: family },
      secureOptions: { protocols: [socket.Protocol.TLSv13, socket.Protocol.TLSv12] },
      ALPNProtocols: ['http/1.1'],
      skipRemoteValidation: !!this.pin,
      timeout: timeout
    };
    if (this.proxy) options.proxy = { type: socket.ProxyTypes.SOCKS5, address: { address: this.proxy.host, port: this.proxy.port, family: 1 },
      username: this.proxy.username, password: this.proxy.password };
    this.assertLive(generation);
    await this.withTimeout(ws.connect(options), timeout, 'connect_timeout');
    this.assertLive(generation);
    if (this.pin) {
      this.connectionStage = 'cert_pin';
      const remote = await this.withTimeout(ws.getRemoteCertificate(), REQUEST_TIMEOUT_MS, 'certificate_timeout');
      if (!await certificateMatchesPin(remote, this.pin)) throw new Error('hub_pin_mismatch');
    }
    this.assertLive(generation); this.socketTrusted = true;
    this.connectionStage = 'upgrade_key';
    await this.sendUpgrade(requestPath);
    this.connectionStage = 'upgrade_response';
    await this.waitForUpgrade(generation);
  }

  private async connectPlain(requestPath: string, generation: number): Promise<void> {
    await this.openDirectSocket(generation, Date.now() + REQUEST_TIMEOUT_MS);
    this.assertLive(generation);
    this.attachSocketHandlers((info: socket.SocketMessageInfo) => this.receive(info.message),
      (error: Error) => this.failSocket(error), () => this.failSocket(new Error('socket_closed')));
    this.assertLive(generation); this.socketTrusted = true;
    this.connectionStage = 'upgrade_key';
    await this.sendUpgrade(requestPath);
    this.connectionStage = 'upgrade_response';
    await this.waitForUpgrade(generation);
  }

  private async sendUpgrade(requestPath: string): Promise<void> {
    const random = await cryptoFramework.createRandom().generateRandom(16);
    const key = new util.Base64Helper().encodeToStringSync(random.data);
    const headers = this.authHeaders();
    const lines: string[] = [
      'GET ' + requestPath + ' HTTP/1.1',
      'Host: ' + this.endpoint.hostHeader,
      'Upgrade: websocket',
      'Connection: Upgrade',
      'Sec-WebSocket-Key: ' + key,
      'Sec-WebSocket-Version: 13'
    ];
    for (const name of Object.keys(headers)) lines.push(name + ': ' + headers[name]);
    const request = lines.join('\r\n') + '\r\n\r\n';
    this.expectedAccept = await this.websocketAccept(key);
    if (!this.socketTrusted || this.closed || this.closing) throw new Error('untrusted_socket');
    this.upgradeRequested = true;
    this.connectionStage = 'upgrade_write';
    await this.withTimeout(this.socketSend(request), REQUEST_TIMEOUT_MS, 'upgrade_write_timeout');
  }

  private expectedAccept: string = '';
  private async websocketAccept(key: string): Promise<string> {
    const md = cryptoFramework.createMd('SHA1');
    await md.update({ data: utf8(key + WS_GUID) });
    const digest = await md.digest();
    return new util.Base64Helper().encodeToStringSync(digest.data);
  }

  private waitForUpgrade(generation: number): Promise<void> {
    return this.withTimeout(new Promise<void>((resolve, reject) => {
      this.openResolve = resolve;
      this.openReject = reject;
      if (this.upgraded) resolve();
      if (this.closed || this.closing || generation !== this.generation) reject(new Error('connection_closed'));
    }), REQUEST_TIMEOUT_MS, 'upgrade_timeout').finally(() => {
      this.openResolve = undefined;
      this.openReject = undefined;
    });
  }

  private receive(buffer: ArrayBuffer): void {
    if (this.closed || this.closing) return;
    if (!this.socketTrusted || !this.upgradeRequested || this.expectedAccept.length !== 28) { this.failSocket(new Error('unsolicited_data')); return; }
    const bytes = arrayBufferBytes(buffer);
    let pos = 0;
    while (pos < bytes.length && !this.closed && !this.closing) {
      const limit = this.upgraded ? this.inboundLimit + 10 : MAX_HEADER_BYTES + 4;
      const take = Math.min(bytes.length - pos, limit - this.rx.length);
      if (take <= 0) { this.failSocket(new Error(this.upgraded ? 'frame_too_large' : 'invalid_upgrade')); return; }
      this.rx.append(bytes.subarray(pos, pos + take), limit);
      pos += take;
      if (!this.upgraded) this.processUpgradeResponse();
      if (this.upgraded) this.processFrames();
    }
  }

  private processUpgradeResponse(): void {
    const received = this.rx.view();
    const end = this.headerEnd(received);
    if (end < 0) {
      if (received.length === MAX_HEADER_BYTES + 4) this.failSocket(new Error('invalid_upgrade'));
      return;
    }
    if (end > MAX_HEADER_BYTES) { this.failSocket(new Error('invalid_upgrade')); return; }
    let header: string;
    try { header = utf8String(received.subarray(0, end), true); } catch (_) { this.failSocket(new Error('invalid_upgrade')); return; }
    const lines = header.split('\r\n');
    const parsed: Map<string, string> = new Map();
    for (const line of lines.slice(1)) {
      const colon = line.indexOf(':');
      if (colon <= 0) continue;
      const name = line.slice(0, colon).trim().toLowerCase();
      const value = line.slice(colon + 1).trim();
      parsed.set(name, (parsed.get(name) || '') + (parsed.has(name) ? ', ' : '') + value);
    }
    if (!/^HTTP\/1\.[01] 101(?: |$)/.test(lines[0])) {
      const status = Number(lines[0].split(' ')[1] || '0');
      const denied = this.accessDenial(status, (name: string): string => parsed.get(name) || '');
      this.failSocket((denied || new HttpFailure(status, 'upgrade_rejected')) as Error); return;
    }
    const upgrade = (parsed.get('upgrade') || '').toLowerCase().split(',').map((v: string) => v.trim());
    const connection = (parsed.get('connection') || '').toLowerCase().split(',').map((v: string) => v.trim());
    const accept = parsed.get('sec-websocket-accept') || '';
    if (!accept || !this.socketTrusted || !this.upgradeRequested || !upgrade.includes('websocket') || !connection.includes('upgrade') || !constantTimeEqual(accept, this.expectedAccept)) {
      this.failSocket(new Error('invalid_upgrade')); return;
    }
    this.rx.consume(end + 4);
    this.upgraded = true;
    this.openResolve?.();
  }

  private headerEnd(bytes: Uint8Array): number {
    for (let i = 0; i + 3 < bytes.length; i++)
      if (bytes[i] === 13 && bytes[i + 1] === 10 && bytes[i + 2] === 13 && bytes[i + 3] === 10) return i;
    return -1;
  }

  private processFrames(): void {
    while (!this.closed && !this.closing && this.rx.length >= 2) {
      const received = this.rx.view();
      const first = received[0], second = received[1];
      const fin = (first & 0x80) !== 0, rsv = first & 0x70, opcode = first & 0x0f;
      const masked = (second & 0x80) !== 0;
      let length = second & 0x7f, offset = 2;
      if (rsv !== 0 || masked) { this.failSocket(new Error('invalid_frame')); return; }
      if (length === 126) {
        if (received.length < 4) return;
        length = readU16(received, 2); offset = 4;
      } else if (length === 127) {
        if (received.length < 10) return;
        if ((received[2] & 0x80) !== 0) { this.failSocket(new Error('invalid_frame')); return; }
        const high = readU16(received, 2) * 65536 + readU16(received, 4);
        const low = readU16(received, 6) * 65536 + readU16(received, 8);
        if (high !== 0 || low > this.inboundLimit) { this.failSocket(new Error('frame_too_large')); return; }
        length = low; offset = 10;
      }
      if (length > this.inboundLimit) { this.failSocket(new Error('frame_too_large')); return; }
      const control = opcode >= 8;
      if (control && (!fin || length > 125 || (opcode !== 8 && opcode !== 9 && opcode !== 10))) {
        this.failSocket(new Error('invalid_control_frame')); return;
      }
      if (opcode !== 0 && opcode !== 1 && opcode !== 2 && !control) { this.failSocket(new Error('invalid_frame')); return; }
      if (opcode === 0 && this.fragmentSize + length > this.inboundLimit) { this.failSocket(new Error('message_too_large')); return; }
      if (received.length < offset + length) return;
      const payload = received.slice(offset, offset + length);
      this.rx.consume(offset + length);
      if (control) { this.processControl(opcode, payload); continue; }
      if (opcode === 0) {
        if (!this.fragmentOpcode) { this.failSocket(new Error('unexpected_continuation')); return; }
        this.fragmentParts.push(payload); this.fragmentSize += payload.length;
      } else {
        if (this.fragmentOpcode !== 0) { this.failSocket(new Error('interleaved_message')); return; }
        this.fragmentOpcode = opcode;
        this.fragmentParts = [payload]; this.fragmentSize = payload.length;
      }
      if (this.fragmentSize > this.inboundLimit || this.fragmentParts.length > 1024) { this.failSocket(new Error('message_too_large')); return; }
      if (fin) {
        const message = this.fragmentParts.length === 1 ? this.fragmentParts[0] : concatArrays(this.fragmentParts);
        const messageOpcode = this.fragmentOpcode;
        this.fragmentOpcode = 0; this.fragmentParts = []; this.fragmentSize = 0;
        if (messageOpcode === 1) {
          try {
            const text = utf8String(message, true);
            const event = JSON.parse(text) as Record<string, Object>;
            if (this.awaitingAdmissionRejection) {
              const code = event && typeof event === 'object' && typeof event['code'] === 'string' ? (event['code'] as string) : '';
              if (!this.admissionErrorDelivered && event && typeof event === 'object' &&
                event['type'] === 'error' && hubCompatFromErrorCode(code) !== undefined) {
                this.admissionErrorDelivered = true;
                this.messageCallback?.(text);
                continue;
              }
              this.failSocket(new Error('hub_identity_mismatch')); return;
            }
            if (this.streamPath === '/api/v1/ws' && event && typeof event === 'object' &&
              event['type'] === 'hello' && this.hubId && event['hub_id'] !== this.hubId) {
              const missingHubId = !event['hub_id'];
              const minAppBuild = typeof event['min_app_build'] === 'number' ? (event['min_app_build'] as number) : 0;
              // A zero build fails normal admission. On an unidentified hello, wait for the Hub's
              // error and close unless a known build or protocol mismatch is already conclusive.
              const appBuild: number = missingHubId ? this.appBuildNumber() : 0;
              const diagnosticCompat: HubCompatState = missingHubId && typeof event['protocol'] === 'number' ? evaluateHubCompat({
                protocol: event['protocol'] as number,
                min_client_protocol: typeof event['min_client_protocol'] === 'number' ? (event['min_client_protocol'] as number) : undefined,
                min_app_build: appBuild > 0 ? minAppBuild : 0
              }, appBuild) : 'ok';
              const diagnosticHello = missingHubId && event['features'] === undefined &&
                (minAppBuild > 0 || diagnosticCompat !== 'ok');
              if (!diagnosticHello) {
                this.failSocket(new Error('hub_identity_mismatch')); return;
              }
              this.awaitingAdmissionRejection = true;
              if (diagnosticCompat === 'ok') continue;
            }
            if (HubTransport.socketObserver && this.streamPath === '/api/v1/ws' && event && event['type'] === 'hub_restarting') {
              this.restartAnnounced = true;
            }
            this.messageCallback?.(text);
          }
          catch (_) { this.failSocket(new Error('invalid_utf8')); return; }
        } else if (messageOpcode === 2) {
          if (this.awaitingAdmissionRejection) {
            this.failSocket(new Error('hub_identity_mismatch')); return;
          }
          this.binaryCallback?.(toArrayBuffer(message));
        }
      }
    }
  }

  private processControl(opcode: number, payload: Uint8Array): void {
    if (opcode === 9) { this.enqueueFrame(10, payload).catch((error: Error) => { if (!this.closing) this.failSocket(error); }); return; }
    if (opcode === 10) return;
    if (opcode === 8) {
      if (payload.length === 1) { this.failSocket(new Error('invalid_close_frame')); return; }
      if (payload.length >= 2) {
        const code = readU16(payload, 0);
        if (!isSocketCloseCode(code)) {
          this.failSocket(new Error('invalid_close_frame')); return;
        }
        let reason = '';
        try { reason = utf8String(payload.slice(2), true); } catch (_) { this.failSocket(new Error('invalid_close_frame')); return; }
        this.closeCode = code;
        this.closeReason = reason;
      }
      const closeError = this.closeCode === 1008 && hubCompatFromErrorCode(this.closeReason)
        ? new Error(this.closeReason)
        : new Error('server_closed');
      this.closing = true;
      this.finishSocketTelemetry('drop', { closeCode: this.closeCode || undefined, peerClosed: true });
      this.withTimeout(this.enqueueFrame(8, payload), 500, 'close_timeout').catch(() => undefined)
        .finally(() => this.failSocket(closeError));
    }
  }

  private async socketSend(data: string | ArrayBuffer): Promise<void> {
    this.assertLive(this.generation);
    if (this.tlsSocket) return this.tlsSocket.send(data);
    if (this.tcpSocket) return this.tcpSocket.send({ data: data });
    throw new Error('connection_closed');
  }

  private enqueueFrame(
    opcode: number,
    payload: Uint8Array,
    replaceQueuedMotion: boolean = false,
    replaceCategory?: OutboundFrameReplaceCategory
  ): Promise<void> {
    const limit = this.outgoingLimit(opcode);
    if (payload.length > limit || this.closed || this.closing && opcode !== 8) return Promise.reject(new Error('connection_closed'));
    const isPing = opcode === 9;
    const replaceable = replaceQueuedMotion || isPing || replaceCategory !== undefined;
    const category: OutboundFrameReplaceCategory = replaceCategory ?? (replaceQueuedMotion ? 'motion' : isPing ? 'ping' : 'generic');
    const admission = this.backpressure.admit(
      { opcode, byteLength: payload.length, replaceable, category },
      Math.max(MAX_FRAME_BYTES * 2, limit)
    );
    for (let i = 0; i < admission.evictedFrameIds.length; i++) {
      const evictedId = admission.evictedFrameIds[i];
      const old = this.queuedEntries.get(evictedId);
      if (old) {
        old.cancelled = true;
        this.queuedEntries.delete(evictedId);
      }
    }
    if (admission.action === 'coalesce') {
      const existing = this.queuedEntries.get(admission.coalescedFrameId);
      if (existing && !existing.cancelled) {
        existing.bytes = payload.slice();
      }
      return Promise.resolve();
    }
    if (admission.action === 'drop_incoming') {
      return Promise.resolve();
    }
    if (admission.action === 'reject_full') {
      this.failSocket(new Error('send_queue_full'));
      return Promise.reject(new Error('send_queue_full'));
    }
    const tls = this.tlsSocket, tcp = this.tcpSocket, generation = this.generation;
    const entry: QueuedSendEntry = { id: admission.frameId, bytes: payload.slice(), cancelled: false };
    this.queuedEntries.set(entry.id, entry);
    const send = async (): Promise<void> => {
      if (this.closed || this.streamNetwork && !this.streamNetwork.current() && opcode !== 8 || this.closing && opcode !== 8 || generation !== this.generation || tls !== this.tlsSocket || tcp !== this.tcpSocket || this.proxy && !this.proxy.isCurrent()) {
        throw new Error('connection_closed');
      }
      if (entry.cancelled || !this.backpressure.beginDispatch(entry.id)) return;
      const copied = entry.bytes;
      const random = await cryptoFramework.createRandom().generateRandom(4);
      if (this.closed || this.streamNetwork && !this.streamNetwork.current() && opcode!==8 || this.closing && opcode !== 8 || generation !== this.generation || tls !== this.tlsSocket || tcp !== this.tcpSocket || this.proxy && !this.proxy.isCurrent()) throw new Error('connection_closed');
      const mask = random.data;
      const maskBit = 0x80;
      const payloadLen = copied.length;
      let header: Uint8Array;
      if (payloadLen < 126) header = new Uint8Array([0x80 | opcode, maskBit | payloadLen]);
      else if (payloadLen <= 65535) header = new Uint8Array([0x80 | opcode, maskBit | 126, (payloadLen >> 8) & 0xff, payloadLen & 0xff]);
      else {
        header = new Uint8Array(10); header[0] = 0x80 | opcode; header[1] = maskBit | 127;
        const high = Math.floor(payloadLen / 4294967296), low = payloadLen >>> 0;
        header[2] = (high >>> 24) & 0xff; header[3] = (high >>> 16) & 0xff; header[4] = (high >>> 8) & 0xff; header[5] = high & 0xff;
        header[6] = (low >>> 24) & 0xff; header[7] = (low >>> 16) & 0xff; header[8] = (low >>> 8) & 0xff; header[9] = low & 0xff;
      }
      NativeScreenVideo.fastXorMask(copied.buffer as ArrayBuffer, mask);
      const frame = new Uint8Array(header.length + mask.length + payloadLen);
      frame.set(header, 0);
      frame.set(mask, header.length);
      frame.set(copied, header.length + mask.length);
      const data = frame.buffer as ArrayBuffer;
      if (this.closed || this.streamNetwork && !this.streamNetwork.current() && opcode!==8 || this.closing && opcode !== 8 || generation !== this.generation || tls !== this.tlsSocket || tcp !== this.tcpSocket || this.proxy && !this.proxy.isCurrent()) throw new Error('connection_closed');
      if (tls) await this.withTimeout(tls.send(data), 5000, 'socket_write_timeout');
      else if (tcp) await this.withTimeout(tcp.send({ data: data }), 5000, 'socket_write_timeout');
      else throw new Error('connection_closed');
    };
    const sent = this.sendQueue.then(send).finally(() => {
      this.queuedEntries.delete(entry.id);
      this.backpressure.complete(entry.id);
    });
    this.sendQueue = sent.catch(() => {});
    return sent;
  }

  send(payload: string): boolean {
    const bytes = utf8(payload); if (!this.upgraded || this.closed || this.closing || bytes.length > this.outgoingLimit(1) || this.proxy && !this.proxy.isCurrent()) return false;
    this.enqueueFrame(1, bytes).catch((error: Error) => { if (!this.closing) this.failSocket(error); });
    return !this.closed;
  }

  async sendBinaryAsync(payload:ArrayBuffer):Promise<void> {
    if (!this.upgraded || this.closed || this.closing || payload.byteLength>MAX_FRAME_BYTES ||
      this.streamNetwork && !this.streamNetwork.current() || this.proxy && !this.proxy.isCurrent()) throw new Error('connection_closed');
    await this.enqueueFrame(2,new Uint8Array(payload));
  }

  sendBinary(payload: ArrayBuffer, replaceQueuedMotion: boolean = false, category?: OutboundFrameReplaceCategory): boolean {
    if (!this.upgraded || this.closed || this.closing || payload.byteLength > MAX_FRAME_BYTES || this.proxy && !this.proxy.isCurrent()) return false;
    this.enqueueFrame(2, new Uint8Array(payload), replaceQueuedMotion, category).catch((error: Error) => { if (!this.closing) this.failSocket(error); });
    return !this.closed;
  }

  private detachSocketHandlers(): void {
    if (this.tlsSocket) {
      if (this.socketMessageListener) this.tlsSocket.off('message', this.socketMessageListener);
      if (this.socketErrorListener) this.tlsSocket.off('error', this.socketErrorListener);
      if (this.socketCloseListener) this.tlsSocket.off('close', this.socketCloseListener);
    }
    if (this.tcpSocket) {
      if (this.socketMessageListener) this.tcpSocket.off('message', this.socketMessageListener);
      if (this.socketErrorListener) this.tcpSocket.off('error', this.socketErrorListener);
      if (this.socketCloseListener) this.tcpSocket.off('close', this.socketCloseListener);
    }
    this.socketMessageListener = undefined; this.socketErrorListener = undefined; this.socketCloseListener = undefined;
  }

  private failSocket(_error: Error, state: string = 'offline'): void {
    if (this.closed) return;
    for (const queued of this.queuedEntries.values()) {
      queued.cancelled = true;
    }
    this.queuedEntries.clear();
    this.backpressure.reset();
    this.assistantEtagCache.clear();
    const fields = _error as Object as Record<string, Object>, code = fields ? fields['code'] : undefined;
    const diagnostic = /^[a-z_0-9]{1,64}$/.test(_error.message || '') ? _error.message : typeof code === 'number' ? 'native_' + code : 'socket_failed';
    if (state !== 'closed') hilog.error(0x0000, 'PersonaNet', '%{public}s:%{public}s', this.connectionStage, diagnostic);
    this.openReject?.(_error);
    this.generation++; this.closed = true; this.upgraded = false;
    this.children.forEach((child: HubTransport) => child.close()); this.children = [];
    this.detachSocketHandlers();
    for (const task of this.requests) { try { task.cancel(); task.close(); } catch (_) { } }
    this.requests.clear();
    try { this.tlsSocket?.close().catch(() => undefined); } catch (_) { }
    try { this.tcpSocket?.close().catch(() => undefined); } catch (_) { }
    this.tlsSocket = undefined; this.tcpSocket = undefined;
    this.rx = new SocketReceiveBuffer(); this.fragmentParts = []; this.fragmentSize = 0;
    const end: SocketEnd | undefined = typeof code === 'number' ? { errorCode: code as number } : undefined;
    this.finishSocketTelemetry(state === 'closed' ? 'closed' : 'drop', end);
    this.stateCallback?.(state, _error);
  }

  close(): void {
    if (this.closed || this.closing) return;
    this.closing = true;
    this.finishSocketTelemetry('closed');
    this.assistantEtagCache.clear(); this.children.forEach((child: HubTransport) => child.close()); this.children = [];
    for (const task of this.requests) { try { task.cancel(); task.close(); } catch (_) {} }
    this.requests.clear(); this.openReject?.(new Error('connection_closed')); this.detachSocketHandlers();
    const finish = (): void => this.failSocket(new Error('client_closed'), 'closed');
    if (this.upgraded) this.withTimeout(this.enqueueFrame(8, new Uint8Array([0x03, 0xe8])), 500, 'close_timeout').catch(() => undefined).finally(finish);
    else finish();
  }
}
