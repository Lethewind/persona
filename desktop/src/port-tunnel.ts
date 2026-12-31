import { createServer as createNetServer, type Server, type Socket } from "node:net";
import type { DesktopPortTunnelError, DesktopPortTunnelRequest, DesktopPortTunnelResult } from "../../spec/desktop-bridge.js";
import type { HubPin } from "./tls-pin.js";
import { inHub, type HubAddress } from "./urls.js";

/** The loopback bind address for every tunnel listener. Never 0.0.0.0 or a public interface. */
export const PORT_TUNNEL_HOST = "127.0.0.1";
/** Reclaim an unused tunnel after this long with no active connection. */
const PORT_TUNNEL_IDLE_MS = 5 * 60_000;
/** At most this many live loopback listeners per Hub window. */
const PORT_TUNNEL_MAX_TUNNELS = 8;
/** Local TCP connections per tunnel; the hub itself caps 64 port streams per machine. */
const PORT_TUNNEL_MAX_CONNECTIONS_PER_TUNNEL = 16;
/** Local TCP connections across all tunnels of one Hub window. */
const PORT_TUNNEL_MAX_CONNECTIONS = 32;
const PORT_TUNNEL_CONNECT_TIMEOUT_MS = 15_000;
const PORT_TUNNEL_REQUEST_TIMEOUT_MS = 15_000;
const PORT_TUNNEL_HALF_CLOSE_IDLE_MS = 30_000;
const PORT_TUNNEL_FLUSH_TIMEOUT_MS = 2_000;
const MAX_WS_BUFFERED_BYTES = 256 * 1024;
const MAX_REMOTE_BUFFERED_BYTES = 256 * 1024;
const MAX_SIGNED_URL_LENGTH = 8192;
const WS_OPEN = 1;
const MAX_FORBIDDEN_MACHINE_ID = /[\u0000- \u007f/\\?#%@]/u;

function record(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

function validMachineId(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.length <= 256 && !MAX_FORBIDDEN_MACHINE_ID.test(value);
}

/** Validate one narrow tunnel request at the IPC boundary; own data keys only and malformed values fail closed. */
export function parsePortTunnelRequest(value: unknown): DesktopPortTunnelRequest | undefined {
  const request = record(value);
  if (!request) return undefined;
  const prototype = Object.getPrototypeOf(request);
  if (prototype !== Object.prototype && prototype !== null) return undefined;
  if (Object.getOwnPropertySymbols(request).length > 0) return undefined;
  const names = Object.getOwnPropertyNames(request);
  if (names.length !== 2 || !Object.hasOwn(request, "machineId") || !Object.hasOwn(request, "port")) return undefined;
  if (names.some((key) => key !== "machineId" && key !== "port")) return undefined;
  const machineDesc = Object.getOwnPropertyDescriptor(request, "machineId");
  const portDesc = Object.getOwnPropertyDescriptor(request, "port");
  if (!machineDesc || !portDesc || !("value" in machineDesc) || !("value" in portDesc)) return undefined;
  const machineId = machineDesc.value;
  const port = portDesc.value;
  if (!validMachineId(machineId)) return undefined;
  if (typeof port !== "number" || !Number.isSafeInteger(port) || port < 1 || port > 65535) return undefined;
  return { machineId, port };
}

function tunnelKey(request: DesktopPortTunnelRequest): string {
  return `${request.machineId}\u0000${String(request.port)}`;
}

function validToken(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.length <= 512 && !/[\u0000- \u007f]/u.test(value);
}

function apiURL(hub: HubAddress, path: string): string {
  return `${hub.url.origin}${hub.prefix || "/"}${path.replace(/^\/+/, "")}`;
}

interface TunnelHttpResponse {
  readonly ok: boolean;
  readonly status: number;
  json(): Promise<unknown>;
}

export type TunnelFetch = (
  url: string,
  init: { method?: string; headers: Record<string, string>; body?: string; signal?: AbortSignal },
) => Promise<TunnelHttpResponse>;

const defaultFetch: TunnelFetch = (url, init) => {
  const fetch = (globalThis as {
    fetch?: (input: string, init?: { method?: string; headers: Record<string, string>; body?: string; signal?: AbortSignal }) => Promise<TunnelHttpResponse>;
  }).fetch;
  if (!fetch) return Promise.reject(new Error("fetch is unavailable"));
  return fetch(url, init);
};

export interface TunnelMessageEvent {
  readonly data: unknown;
}

export interface TunnelWebSocket {
  binaryType: string;
  readonly readyState: number;
  readonly bufferedAmount: number;
  send(data: ArrayBufferView | ArrayBuffer | string): void;
  close(code?: number, reason?: string): void;
  addEventListener(type: "open", listener: () => void): void;
  addEventListener(type: "message", listener: (event: TunnelMessageEvent) => void): void;
  addEventListener(type: "error", listener: (event: unknown) => void): void;
  addEventListener(type: "close", listener: (event: unknown) => void): void;
}

export type TunnelWebSocketFactory = (url: string, protocols: readonly string[]) => TunnelWebSocket;

function defaultWebSocket(url: string, protocols: readonly string[]): TunnelWebSocket {
  const ctor = (globalThis as { WebSocket?: new (url: string, protocols?: string | string[]) => TunnelWebSocket }).WebSocket;
  if (!ctor) throw new Error("WebSocket is unavailable");
  return protocols.length ? new ctor(url, [...protocols]) : new ctor(url);
}

function failureReason(status: number): DesktopPortTunnelError {
  if (status === 401 || status === 403) return "denied";
  if (status === 429) return "limit";
  if (status === 400 || status === 404 || status === 409 || status === 503 || status === 504) return "unavailable";
  if (status === 0) return "unavailable";
  return "failed";
}

/** Network, timeout/abort, rate-limit and server errors are transient; all other failures invalidate identity. */
function transientStatus(status: number): boolean {
  return status === 0 || status === 429 || (status >= 500 && status <= 599);
}

type PrepareResult =
  | { readonly ok: true }
  | { readonly ok: false; readonly reason: DesktopPortTunnelError; readonly transient: boolean };

function sameIdentity(hub: HubAddress | undefined, token: string | undefined, expectedHub: HubAddress, expectedToken: string): boolean {
  return !!hub && validToken(token) && token === expectedToken &&
    hub.url.origin === expectedHub.url.origin && hub.prefix === expectedHub.prefix;
}

export interface DesktopPortTunnelOptions {
  /** Current Hub address only while the owning window is still on that Hub; else undefined. */
  readonly hub: () => HubAddress | undefined;
  /** The owner's own device token for this Hub; undefined when signed out or not on a secure channel. */
  readonly token: () => string | undefined;
  /** The window's active Hub TLS pin. The Node network stack bypasses Electron's pinned certificate verification, so
   *  a pinned Hub fails closed before any request or credential is sent and the web falls back to the in-app preview. */
  readonly pin?: () => HubPin | undefined;
  readonly idleMs?: number;
  readonly maxTunnels?: number;
  readonly maxConnectionsPerTunnel?: number;
  readonly maxConnections?: number;
  readonly connectTimeoutMs?: number;
  readonly requestTimeoutMs?: number;
  readonly halfCloseIdleMs?: number;
  readonly flushTimeoutMs?: number;
  readonly createServer?: () => Server;
  readonly fetch?: TunnelFetch;
  readonly webSocket?: TunnelWebSocketFactory;
  readonly now?: () => number;
}

interface TunnelConnection {
  readonly tunnel: ActiveTunnel;
  readonly socket: Socket;
  ws: TunnelWebSocket | undefined;
  closed: boolean;
  opened: boolean;
  localEnded: boolean;
  remoteClosed: boolean;
  localFinished: boolean;
  remoteBackpressured: boolean;
  readonly remoteQueue: Buffer[];
  remoteQueuedBytes: number;
  connectTimer: ReturnType<typeof setTimeout> | undefined;
  halfCloseTimer: ReturnType<typeof setTimeout> | undefined;
  flushTimer: ReturnType<typeof setTimeout> | undefined;
  drainTimer: ReturnType<typeof setInterval> | undefined;
  close: () => void;
}

interface PendingOpen {
  readonly promise: Promise<DesktopPortTunnelResult>;
  readonly release: () => void;
  readonly shared: { value: boolean };
}

interface ActiveTunnel {
  readonly key: string;
  readonly request: DesktopPortTunnelRequest;
  readonly hub: HubAddress;
  /** The credential this listener was authorized with; a later token change invalidates it. */
  readonly token: string;
  readonly server: Server;
  localPort: number;
  readonly connections: Set<TunnelConnection>;
  lastActivity: number;
  idleTimer: ReturnType<typeof setTimeout> | undefined;
  closed: boolean;
  shared: boolean;
  refresh: Promise<DesktopPortTunnelResult> | undefined;
}

/**
 * Desktop automatic loopback port tunnel. Each tunnel binds 127.0.0.1:0 and carries one local TCP connection per
 * Hub WebSocket (`GET .../ports/{port}/connect` with a short-lived signed URL, then `port.dial` on the node).
 * Credentials and signed URLs stay in memory only and are never logged or persisted.
 */
export class DesktopPortTunnel {
  private readonly tunnels = new Map<string, ActiveTunnel>();
  private readonly pending = new Map<string, PendingOpen>();
  private readonly keyEpochs = new Map<string, number>();
  private generation = 0;
  private reserved = 0;
  private readonly idleMs: number;
  private readonly maxTunnels: number;
  private readonly maxConnectionsPerTunnel: number;
  private readonly maxConnections: number;
  private readonly connectTimeoutMs: number;
  private readonly requestTimeoutMs: number;
  private readonly halfCloseIdleMs: number;
  private readonly flushTimeoutMs: number;
  private readonly createServer: () => Server;
  private readonly fetchImpl: TunnelFetch;
  private readonly webSocket: TunnelWebSocketFactory;
  private readonly now: () => number;

  constructor(private readonly options: DesktopPortTunnelOptions) {
    this.idleMs = options.idleMs ?? PORT_TUNNEL_IDLE_MS;
    this.maxTunnels = options.maxTunnels ?? PORT_TUNNEL_MAX_TUNNELS;
    this.maxConnectionsPerTunnel = options.maxConnectionsPerTunnel ?? PORT_TUNNEL_MAX_CONNECTIONS_PER_TUNNEL;
    this.maxConnections = options.maxConnections ?? PORT_TUNNEL_MAX_CONNECTIONS;
    this.connectTimeoutMs = options.connectTimeoutMs ?? PORT_TUNNEL_CONNECT_TIMEOUT_MS;
    this.requestTimeoutMs = options.requestTimeoutMs ?? PORT_TUNNEL_REQUEST_TIMEOUT_MS;
    this.halfCloseIdleMs = options.halfCloseIdleMs ?? PORT_TUNNEL_HALF_CLOSE_IDLE_MS;
    this.flushTimeoutMs = options.flushTimeoutMs ?? PORT_TUNNEL_FLUSH_TIMEOUT_MS;
    this.createServer = options.createServer ?? (() => createNetServer({ allowHalfOpen: true }));
    this.fetchImpl = options.fetch ?? defaultFetch;
    this.webSocket = options.webSocket ?? defaultWebSocket;
    this.now = options.now ?? (() => Date.now());
  }

  async open(value: unknown): Promise<DesktopPortTunnelResult> {
    const request = parsePortTunnelRequest(value);
    if (!request) return { ok: false, reason: "invalid" };
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    const key = tunnelKey(request);
    const existing = this.tunnels.get(key);
    if (existing && !existing.closed) return this.reuseTunnel(existing, key);
    const inflight = this.pending.get(key);
    if (inflight) {
      inflight.shared.value = true;
      return inflight.promise.then((result) => (result.ok ? { ...result, reused: true } : result));
    }
    if (this.tunnels.size + this.reserved >= this.maxTunnels) return { ok: false, reason: "limit" };
    let released = false;
    const release = () => {
      if (released) return;
      released = true;
      this.reserved = Math.max(0, this.reserved - 1);
    };
    this.reserved += 1;
    const shared = { value: false };
    let entry: PendingOpen;
    const operation = this.createTunnel(request, key, shared).finally(() => {
      release();
      if (this.pending.get(key) === entry) this.pending.delete(key);
    });
    entry = { promise: operation, release, shared };
    this.pending.set(key, entry);
    return operation;
  }

  close(value: unknown): void {
    const request = parsePortTunnelRequest(value);
    if (!request) return;
    const key = tunnelKey(request);
    this.keyEpochs.set(key, this.keyEpoch(key) + 1);
    const pending = this.pending.get(key);
    if (pending) {
      this.pending.delete(key);
      pending.release();
    }
    const tunnel = this.tunnels.get(key);
    if (tunnel) this.closeTunnel(tunnel);
  }

  /** Close the listener only when no other caller or active connection can still be using it. */
  closeIfUnused(value: unknown): void {
    const request = parsePortTunnelRequest(value);
    if (!request) return;
    const key = tunnelKey(request);
    const tunnel = this.tunnels.get(key);
    if (!tunnel || tunnel.closed) return;
    if (tunnel.shared || tunnel.refresh || tunnel.connections.size > 0) return;
    this.closeTunnel(tunnel);
  }

  /** Stop every listener and connection; called on navigation, renderer exit, window close and app quit. */
  closeAll(): void {
    this.generation += 1;
    for (const pending of this.pending.values()) pending.release();
    this.pending.clear();
    for (const tunnel of [...this.tunnels.values()]) this.closeTunnel(tunnel);
  }

  private keyEpoch(key: string): number {
    return this.keyEpochs.get(key) ?? 0;
  }

  /** The Node network stack bypasses Electron's pinned certificate verification. A pinned Hub fails closed before any
   *  request or device credential leaves the process, closing prior tunnels and pending opens. */
  private blockIfPinned(): boolean {
    if (!this.options.pin?.()) return false;
    this.closeAll();
    return true;
  }

  /** Reuse an existing listener only after re-validating its authorization; concurrent reuses share one refresh. */
  private reuseTunnel(tunnel: ActiveTunnel, key: string): Promise<DesktopPortTunnelResult> {
    tunnel.shared = true;
    tunnel.lastActivity = this.now();
    if (tunnel.refresh) return tunnel.refresh;
    let refresh: Promise<DesktopPortTunnelResult>;
    const operation = this.refreshTunnel(tunnel, key).finally(() => {
      if (tunnel.refresh === refresh) tunnel.refresh = undefined;
    });
    refresh = operation;
    tunnel.refresh = refresh;
    return refresh;
  }

  /** Re-check the pin, current token, Hub, ownership and port-open grant before handing out an existing listener. */
  private async refreshTunnel(tunnel: ActiveTunnel, key: string): Promise<DesktopPortTunnelResult> {
    const generation = this.generation;
    const epoch = this.keyEpoch(key);
    const stale = () =>
      this.generation !== generation || this.keyEpoch(key) !== epoch || tunnel.closed || this.tunnels.get(key) !== tunnel;
    const fail = (): DesktopPortTunnelResult => {
      if (this.tunnels.get(key) === tunnel) this.closeTunnel(tunnel);
      return { ok: false, reason: "unavailable" };
    };
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    if (stale()) return { ok: false, reason: "unavailable" };
    const hub = this.options.hub();
    const token = this.options.token();
    if (!hub || !validToken(token) || token !== tunnel.token ||
      hub.url.origin !== tunnel.hub.url.origin || hub.prefix !== tunnel.hub.prefix) return fail();
    const prepared = await this.prepare(hub, token, tunnel.request, AbortSignal.timeout(this.requestTimeoutMs));
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    if (stale()) return { ok: false, reason: "unavailable" };
    if (!sameIdentity(this.options.hub(), this.options.token(), tunnel.hub, tunnel.token)) return fail();
    if (!prepared.ok) {
      // A transient refresh failure cannot prove the listener's grant was revoked, so keep the live listener and
      // its connections intact while reporting the failure to this open call. Deterministic invalidations close it.
      return prepared.transient ? { ok: false, reason: prepared.reason } : fail();
    }
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    if (stale()) return { ok: false, reason: "unavailable" };
    if (!sameIdentity(this.options.hub(), this.options.token(), tunnel.hub, tunnel.token)) return fail();
    tunnel.lastActivity = this.now();
    return { ok: true, localPort: tunnel.localPort, reused: true };
  }

  private async createTunnel(
    request: DesktopPortTunnelRequest,
    key: string,
    shared: { readonly value: boolean },
  ): Promise<DesktopPortTunnelResult> {
    const generation = this.generation;
    const epoch = this.keyEpoch(key);
    const stale = () => this.generation !== generation || this.keyEpoch(key) !== epoch;
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    const hub = this.options.hub();
    const token = this.options.token();
    if (!hub || !validToken(token)) return { ok: false, reason: "denied" };
    const prepared = await this.prepare(hub, token, request, AbortSignal.timeout(this.requestTimeoutMs));
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    if (stale()) return { ok: false, reason: "unavailable" };
    if (!sameIdentity(this.options.hub(), this.options.token(), hub, token)) return { ok: false, reason: "unavailable" };
    if (!prepared.ok) return { ok: false, reason: prepared.reason };
    // Verify the Hub can sign the connect URL before binding, so an older Hub or revoked session falls back to the
    // in-app remote preview instead of opening a dead loopback URL. The signed URL is discarded and never logged.
    const signed = await this.signedConnectURL(hub, token, request, AbortSignal.timeout(this.requestTimeoutMs));
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    if (stale()) return { ok: false, reason: "unavailable" };
    if (!sameIdentity(this.options.hub(), this.options.token(), hub, token)) return { ok: false, reason: "unavailable" };
    if ("reason" in signed) return { ok: false, reason: signed.reason };
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable" };
    if (stale()) return { ok: false, reason: "unavailable" };
    if (!sameIdentity(this.options.hub(), this.options.token(), hub, token)) return { ok: false, reason: "unavailable" };
    const server = this.createServer();
    try { (server as { allowHalfOpen?: boolean }).allowHalfOpen = true; } catch {}
    const tunnel: ActiveTunnel = {
      key,
      request,
      hub,
      token,
      server,
      localPort: 0,
      connections: new Set(),
      lastActivity: this.now(),
      idleTimer: undefined,
      closed: false,
      shared: false,
      refresh: undefined,
    };
    server.on("connection", (socket: Socket) => this.accept(tunnel, socket));
    try {
      await new Promise<void>((resolve, reject) => {
        const onError = (error: Error) => {
          server.removeListener("listening", onListening);
          reject(error);
        };
        const onListening = () => {
          server.removeListener("error", onError);
          resolve();
        };
        server.once("error", onError);
        server.once("listening", onListening);
        server.listen(0, PORT_TUNNEL_HOST);
      });
    } catch {
      try { server.close(); } catch {}
      return { ok: false, reason: "failed" };
    }
    if (this.blockIfPinned()) {
      try { server.close(); } catch {}
      return { ok: false, reason: "unavailable" };
    }
    if (stale()) {
      try { server.close(); } catch {}
      return { ok: false, reason: "unavailable" };
    }
    if (!sameIdentity(this.options.hub(), this.options.token(), hub, token)) {
      try { server.close(); } catch {}
      return { ok: false, reason: "unavailable" };
    }
    const address = server.address();
    if (!address || typeof address !== "object" || address.address !== PORT_TUNNEL_HOST || !Number.isSafeInteger(address.port) || address.port < 1 || address.port > 65535) {
      try { server.close(); } catch {}
      return { ok: false, reason: "failed" };
    }
    tunnel.localPort = address.port;
    tunnel.shared = shared.value;
    server.on("error", () => this.closeTunnel(tunnel));
    this.tunnels.set(key, tunnel);
    this.armIdle(tunnel);
    return { ok: true, localPort: address.port, reused: false };
  }

  private async prepare(
    hub: HubAddress,
    token: string,
    request: DesktopPortTunnelRequest,
    signal: AbortSignal,
  ): Promise<PrepareResult> {
    const machines = await this.hubRequest(hub, token, "GET", "/api/v1/machines", undefined, signal);
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable", transient: false };
    if (!machines.ok) return { ok: false, reason: failureReason(machines.status), transient: transientStatus(machines.status) };
    const list = record(machines.data)?.machines;
    if (!Array.isArray(list) || !list.some((machine) => record(machine)?.id === request.machineId)) {
      return { ok: false, reason: "denied", transient: false };
    }
    const open = await this.hubRequest(
      hub,
      token,
      "POST",
      `/api/v1/machines/${encodeURIComponent(request.machineId)}/ports/${String(request.port)}/open`,
      undefined,
      signal,
    );
    if (this.blockIfPinned()) return { ok: false, reason: "unavailable", transient: false };
    if (!open.ok) return { ok: false, reason: failureReason(open.status), transient: transientStatus(open.status) };
    return { ok: true };
  }

  private async hubRequest(
    hub: HubAddress,
    token: string,
    method: "GET" | "POST",
    path: string,
    body: string | undefined,
    signal: AbortSignal,
  ): Promise<{ readonly ok: boolean; readonly status: number; readonly data: unknown }> {
    const headers: Record<string, string> = { Authorization: `Bearer ${token}`, Accept: "application/json" };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    try {
      const response = await this.fetchImpl(apiURL(hub, path), {
        ...(method === "POST" ? { method } : {}),
        headers,
        ...(body !== undefined ? { body } : {}),
        signal,
      });
      if (this.blockIfPinned()) return { ok: false, status: 0, data: undefined };
      let data: unknown;
      if (response.ok) {
        try {
          data = await response.json();
        } catch {
          // A body read can still abort or fail on the network after 200 headers; treat it as transient.
          return { ok: false, status: 0, data: undefined };
        }
        if (this.blockIfPinned()) return { ok: false, status: 0, data: undefined };
      }
      return { ok: response.ok, status: response.status, data };
    } catch {
      return { ok: false, status: 0, data: undefined };
    }
  }

  private async signedConnectURL(
    hub: HubAddress,
    token: string,
    request: DesktopPortTunnelRequest,
    signal: AbortSignal,
  ): Promise<{ readonly url: string } | { readonly reason: DesktopPortTunnelError }> {
    const path = `/api/v1/machines/${encodeURIComponent(request.machineId)}/ports/${String(request.port)}/connect`;
    const response = await this.hubRequest(hub, token, "POST", "/api/v1/auth/url-sign", JSON.stringify({ urls: [path] }), signal);
    if (this.blockIfPinned()) return { reason: "unavailable" };
    if (!response.ok) return { reason: failureReason(response.status) };
    const urls = record(response.data)?.urls;
    const signed = Array.isArray(urls) && urls.length === 1 ? urls[0] : undefined;
    if (typeof signed !== "string" || signed.length === 0 || signed.length > MAX_SIGNED_URL_LENGTH || /[\u0000- \u007f\\#@]/u.test(signed)) {
      return { reason: "failed" };
    }
    let parsed: URL;
    try {
      parsed = new URL(signed, `${hub.url.origin}/`);
    } catch {
      return { reason: "failed" };
    }
    if (parsed.origin !== hub.url.origin || parsed.pathname !== path || parsed.username || parsed.password || parsed.hash) {
      return { reason: "failed" };
    }
    if (!parsed.searchParams.get("sig") || parsed.searchParams.has("token")) return { reason: "failed" };
    for (const key of parsed.searchParams.keys()) if (key !== "sig") return { reason: "failed" };
    let target: URL;
    try {
      target = new URL(`${hub.url.origin}${hub.prefix.replace(/\/$/, "")}${parsed.pathname}${parsed.search}`);
    } catch {
      return { reason: "failed" };
    }
    if (target.origin !== hub.url.origin || target.username || target.password || !inHub(hub, target)) return { reason: "failed" };
    target.protocol = hub.url.protocol === "https:" ? "wss:" : "ws:";
    return { url: target.href };
  }

  private totalConnections(): number {
    let total = 0;
    for (const tunnel of this.tunnels.values()) total += tunnel.connections.size;
    return total;
  }

  private accept(tunnel: ActiveTunnel, socket: Socket): void {
    if (
      tunnel.closed ||
      this.tunnels.get(tunnel.key) !== tunnel ||
      this.totalConnections() >= this.maxConnections ||
      tunnel.connections.size >= this.maxConnectionsPerTunnel
    ) {
      socket.destroy();
      return;
    }
    const token = this.options.token();
    if (!validToken(token) || this.options.pin?.()) {
      socket.destroy();
      return;
    }
    let release = (): void => {};
    let abort = (): void => {};
    let finishRemote = (): void => {};
    const state: TunnelConnection = {
      tunnel,
      socket,
      ws: undefined,
      closed: false,
      opened: false,
      localEnded: false,
      remoteClosed: false,
      localFinished: false,
      remoteBackpressured: false,
      remoteQueue: [],
      remoteQueuedBytes: 0,
      connectTimer: undefined,
      halfCloseTimer: undefined,
      flushTimer: undefined,
      drainTimer: undefined,
      close: () => abort(),
    };
    const clearTimers = () => {
      if (state.connectTimer) {
        clearTimeout(state.connectTimer);
        state.connectTimer = undefined;
      }
      if (state.halfCloseTimer) {
        clearTimeout(state.halfCloseTimer);
        state.halfCloseTimer = undefined;
      }
      if (state.flushTimer) {
        clearTimeout(state.flushTimer);
        state.flushTimer = undefined;
      }
      if (state.drainTimer) {
        clearInterval(state.drainTimer);
        state.drainTimer = undefined;
      }
    };
    release = () => {
      if (state.closed) return;
      state.closed = true;
      clearTimers();
      const ws = state.ws;
      state.ws = undefined;
      if (ws) {
        try { ws.close(1000); } catch {}
      }
      tunnel.connections.delete(state);
      if (!tunnel.closed) {
        tunnel.lastActivity = this.now();
        if (tunnel.connections.size === 0) this.armIdle(tunnel);
      }
    };
    abort = () => {
      if (state.closed) return;
      release();
      if (!socket.destroyed) socket.destroy();
    };
    const clearHalfCloseTimer = () => {
      if (!state.halfCloseTimer) return;
      clearTimeout(state.halfCloseTimer);
      state.halfCloseTimer = undefined;
    };
    const clearFlushTimer = () => {
      if (!state.flushTimer) return;
      clearTimeout(state.flushTimer);
      state.flushTimer = undefined;
    };
    // Waiting for a remote response after a local TCP half-close is a long idle wait, reset by remote progress.
    const resetHalfCloseIdle = () => {
      clearHalfCloseTimer();
      if (state.closed || state.remoteClosed || !state.localEnded) return;
      state.halfCloseTimer = setTimeout(abort, this.halfCloseIdleMs);
      state.halfCloseTimer.unref?.();
    };
    // Once the remote stream closed, flushing queued bytes to the local socket has a shorter stall timeout, also reset
    // by local drain progress instead of imposing a fixed deadline on a slow but progressing reader.
    const resetFlushIdle = () => {
      clearFlushTimer();
      if (state.closed || !state.remoteClosed) return;
      state.flushTimer = setTimeout(abort, this.flushTimeoutMs);
      state.flushTimer.unref?.();
    };
    const noteProgress = () => {
      if (state.remoteClosed) resetFlushIdle();
      else if (state.localEnded) resetHalfCloseIdle();
    };
    const finishLocal = () => {
      if (state.closed || state.localFinished) return;
      state.localFinished = true;
      clearHalfCloseTimer();
      clearFlushTimer();
      try {
        socket.end();
      } catch {
        abort();
        return;
      }
      // The remote stream is closed and every queued byte has been handed to the local socket. Free the tunnel slot
      // and WebSocket now so the cap is not held while the socket drains; destroy the socket if its flush stalls.
      release();
      let destroyTimer: ReturnType<typeof setTimeout> | undefined;
      const armDestroy = () => {
        if (destroyTimer) clearTimeout(destroyTimer);
        destroyTimer = setTimeout(() => {
          if (!socket.destroyed) socket.destroy();
        }, this.flushTimeoutMs);
        destroyTimer.unref?.();
      };
      const onDrain = () => {
        if (!socket.destroyed) armDestroy();
      };
      armDestroy();
      socket.on("drain", onDrain);
      socket.once("close", () => {
        if (destroyTimer) clearTimeout(destroyTimer);
        socket.removeListener("drain", onDrain);
      });
    };
    const flushRemoteQueue = () => {
      if (state.closed) return;
      while (state.remoteQueue.length > 0 && !state.remoteBackpressured) {
        const next = state.remoteQueue.shift()!;
        state.remoteQueuedBytes -= next.length;
        try {
          if (!socket.write(next)) state.remoteBackpressured = true;
        } catch {
          abort();
          return;
        }
      }
      if (state.remoteClosed && !state.remoteBackpressured && state.remoteQueue.length === 0) finishLocal();
    };
    const writeRemote = (chunk: Buffer) => {
      if (state.closed || state.remoteClosed) return;
      if (state.localEnded) resetHalfCloseIdle();
      if (state.remoteBackpressured || state.remoteQueue.length > 0) {
        state.remoteQueuedBytes += chunk.length;
        if (state.remoteQueuedBytes > MAX_REMOTE_BUFFERED_BYTES) {
          abort();
          return;
        }
        state.remoteQueue.push(chunk);
        return;
      }
      let ok: boolean;
      try {
        ok = socket.write(chunk);
      } catch {
        abort();
        return;
      }
      if (!ok) state.remoteBackpressured = true;
    };
    finishRemote = () => {
      if (state.closed || state.remoteClosed) return;
      if (!state.opened) {
        abort();
        return;
      }
      state.remoteClosed = true;
      clearHalfCloseTimer();
      resetFlushIdle();
      flushRemoteQueue();
    };
    tunnel.connections.add(state);
    tunnel.lastActivity = this.now();
    this.disarmIdle(tunnel);
    try { socket.setNoDelay(true); } catch {}
    socket.pause();
    socket.on("error", abort);
    socket.on("close", release);
    socket.on("end", () => {
      // Local TCP half-close: stop reading this direction only and keep forwarding the remote response until the
      // WebSocket closes. Closing the WebSocket here would discard the response the local client is still waiting for.
      // An idle timeout (reset by remote progress) releases the connection if the remote stops responding.
      state.localEnded = true;
      resetHalfCloseIdle();
    });
    socket.on("drain", () => {
      if (state.closed) return;
      state.remoteBackpressured = false;
      noteProgress();
      flushRemoteQueue();
    });
    socket.on("data", (chunk: Buffer) => {
      if (state.closed || state.remoteClosed) return;
      tunnel.lastActivity = this.now();
      const ws = state.ws;
      if (!ws || ws.readyState !== WS_OPEN) return;
      try {
        ws.send(chunk);
      } catch {
        abort();
        return;
      }
      if (typeof ws.bufferedAmount === "number" && ws.bufferedAmount > MAX_WS_BUFFERED_BYTES) {
        socket.pause();
        if (!state.drainTimer) {
          state.drainTimer = setInterval(() => {
            if (state.closed) return;
            const current = state.ws;
            if (!current || current.readyState !== WS_OPEN) {
              abort();
              return;
            }
            if (current.bufferedAmount <= MAX_WS_BUFFERED_BYTES) {
              if (state.drainTimer) {
                clearInterval(state.drainTimer);
                state.drainTimer = undefined;
              }
              if (!socket.destroyed) socket.resume();
            }
          }, 20);
          state.drainTimer.unref?.();
        }
      }
    });
    state.connectTimer = setTimeout(abort, this.connectTimeoutMs);
    state.connectTimer.unref?.();
    void this.connectConnection(
      state,
      tunnel,
      token,
      writeRemote,
      finishRemote,
      () => {
        if (state.localEnded && !state.remoteClosed) resetHalfCloseIdle();
      },
      abort,
    ).catch(abort);
  }

  private async connectConnection(
    state: TunnelConnection,
    tunnel: ActiveTunnel,
    token: string,
    writeRemote: (chunk: Buffer) => void,
    finishRemote: () => void,
    noteRemoteProgress: () => void,
    abort: () => void,
  ): Promise<void> {
    if (state.closed) return;
    if (this.options.pin?.()) {
      abort();
      return;
    }
    const signed = await this.signedConnectURL(tunnel.hub, token, tunnel.request, AbortSignal.timeout(this.requestTimeoutMs));
    if (state.closed) return;
    if ("reason" in signed || this.options.pin?.()) {
      abort();
      return;
    }
    let ws: TunnelWebSocket;
    try {
      ws = this.webSocket(signed.url, ["binary"]);
    } catch {
      abort();
      return;
    }
    state.ws = ws;
    try { ws.binaryType = "arraybuffer"; } catch {}
    ws.addEventListener("open", () => {
      if (state.closed) {
        try { ws.close(1000); } catch {}
        return;
      }
      state.opened = true;
      if (state.connectTimer) {
        clearTimeout(state.connectTimer);
        state.connectTimer = undefined;
      }
      tunnel.lastActivity = this.now();
      if (!state.socket.destroyed) state.socket.resume();
    });
    ws.addEventListener("message", (event) => {
      if (state.closed || state.remoteClosed) return;
      tunnel.lastActivity = this.now();
      noteRemoteProgress();
      const data = event.data;
      if (typeof data === "string") {
        abort();
        return;
      }
      let chunk: Buffer | undefined;
      if (data instanceof ArrayBuffer) chunk = Buffer.from(data);
      else if (ArrayBuffer.isView(data)) chunk = Buffer.from(data.buffer, data.byteOffset, data.byteLength);
      else if (data && typeof (data as { arrayBuffer?: unknown }).arrayBuffer === "function") {
        void (data as { arrayBuffer(): Promise<ArrayBuffer> }).arrayBuffer().then(
          (buffer) => {
            if (!state.closed && !state.remoteClosed) writeRemote(Buffer.from(buffer));
          },
          () => abort(),
        );
        return;
      }
      if (!chunk) return;
      writeRemote(chunk);
    });
    ws.addEventListener("error", () => abort());
    ws.addEventListener("close", () => finishRemote());
  }

  private armIdle(tunnel: ActiveTunnel): void {
    if (tunnel.closed || tunnel.connections.size > 0 || tunnel.idleTimer) return;
    const elapsed = this.now() - tunnel.lastActivity;
    const delay = Math.max(0, this.idleMs - elapsed);
    tunnel.idleTimer = setTimeout(() => {
      tunnel.idleTimer = undefined;
      if (tunnel.closed) return;
      if (tunnel.connections.size > 0) return;
      if (this.now() - tunnel.lastActivity >= this.idleMs) this.closeTunnel(tunnel);
      else this.armIdle(tunnel);
    }, delay);
    tunnel.idleTimer.unref?.();
  }

  private disarmIdle(tunnel: ActiveTunnel): void {
    if (!tunnel.idleTimer) return;
    clearTimeout(tunnel.idleTimer);
    tunnel.idleTimer = undefined;
  }

  private closeTunnel(tunnel: ActiveTunnel): void {
    if (tunnel.closed) return;
    tunnel.closed = true;
    this.disarmIdle(tunnel);
    if (this.tunnels.get(tunnel.key) === tunnel) this.tunnels.delete(tunnel.key);
    for (const connection of [...tunnel.connections]) connection.close();
    try { tunnel.server.close(); } catch {}
  }
}
