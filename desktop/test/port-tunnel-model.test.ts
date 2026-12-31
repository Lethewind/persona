import assert from "node:assert/strict";
import { AsyncLocalStorage } from "node:async_hooks";
import { EventEmitter } from "node:events";
import type { Server, Socket } from "node:net";
import test from "node:test";
import {
  DesktopPortTunnel,
  PORT_TUNNEL_HOST,
  type TunnelFetch,
  type TunnelWebSocket,
} from "../src/port-tunnel.js";
import { parseHubAddress, type HubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";

const TOKEN = "jd_MODELTOKEN0123456789abcdef";
const OTHER_TOKEN = "jd_MODELTOKEN9876543210fedcba";
const MAX_TUNNELS = 2;
const PORTS = [5173, 5174] as const;

type FetchResult = Awaited<ReturnType<TunnelFetch>>;
type OpenResult = Awaited<ReturnType<DesktopPortTunnel["open"]>>;
type RequestKind = "machines" | "open" | "sign";
type RequestOutcome =
  | "success"
  | "timeout"
  | "network"
  | "body-timeout"
  | "body-network"
  | "429"
  | "503"
  | "500"
  | "401"
  | "403"
  | "404"
  | "machine-removed";
type OutcomeCategory = "success" | "transient" | "deterministic";
type OpKind = "create" | "join-create" | "reuse" | "join-refresh";

const REQUIRED_TRANSIENT = ["timeout", "network", "body-timeout", "body-network", "429", "503"] as const;
const REQUIRED_DETERMINISTIC = ["401", "403", "404", "machine-removed"] as const;
const REQUIRED_CAUSES = ["pin-set", "hub-origin-changed", "token-changed", "machine-removed"] as const;

function outcomeCategory(outcome: RequestOutcome): OutcomeCategory {
  if (outcome === "success") return "success";
  if (
    outcome === "timeout" || outcome === "network" || outcome === "body-timeout" || outcome === "body-network" ||
    outcome === "429" || outcome === "503" || outcome === "500"
  ) {
    return "transient";
  }
  return "deterministic";
}

function expectedReason(outcome: RequestOutcome): string {
  if (outcome === "429") return "limit";
  if (outcome === "500") return "failed";
  if (outcome === "401" || outcome === "403" || outcome === "machine-removed") return "denied";
  return "unavailable";
}

class ModelSocket extends EventEmitter {
  destroyed = false;
  ended = false;
  readonly written: Buffer[] = [];

  write(chunk: Buffer | Uint8Array | string): boolean {
    this.written.push(typeof chunk === "string" ? Buffer.from(chunk) : Buffer.from(chunk));
    return true;
  }

  end(): this {
    this.ended = true;
    return this;
  }

  destroy(): this {
    if (!this.destroyed) {
      this.destroyed = true;
      this.emit("close");
    }
    return this;
  }

  pause(): this {
    return this;
  }

  resume(): this {
    return this;
  }

  setNoDelay(): this {
    return this;
  }
}

class ModelServer extends EventEmitter {
  readonly id: number;
  readonly port: number;
  listening = false;
  closed = false;
  closeCalls = 0;
  allowHalfOpen = true;

  constructor(id: number, port: number) {
    super();
    this.id = id;
    this.port = port;
  }

  listen(_port: number, _host: string, callback?: () => void): this {
    queueMicrotask(() => {
      if (this.closed) return;
      this.listening = true;
      this.emit("listening");
      callback?.();
    });
    return this;
  }

  address(): { address: string; family: string; port: number } | null {
    return this.listening ? { address: PORT_TUNNEL_HOST, family: "IPv4", port: this.port } : null;
  }

  close(callback?: (error?: Error) => void): this {
    if (!this.closed) {
      this.closed = true;
      this.listening = false;
      this.closeCalls += 1;
    }
    callback?.();
    return this;
  }
}

class ModelWebSocket {
  binaryType = "";
  readyState = 0;
  bufferedAmount = 0;
  closed = false;
  private readonly listeners = new Map<string, Array<(event: unknown) => void>>();

  constructor(readonly url: string, readonly protocols: readonly string[]) {
    queueMicrotask(() => {
      if (this.readyState !== 0 || this.closed) return;
      this.readyState = 1;
      for (const listener of this.listeners.get("open") ?? []) listener({});
    });
  }

  send(_data: ArrayBufferView | ArrayBuffer | string): void {}

  close(_code?: number, _reason?: string): void {
    this.closed = true;
    if (this.readyState === 3) return;
    this.readyState = 3;
    for (const listener of this.listeners.get("close") ?? []) listener({});
  }

  addEventListener(type: string, listener: (event: unknown) => void): void {
    const list = this.listeners.get(type) ?? [];
    list.push(listener);
    this.listeners.set(type, list);
  }
}

interface DebugConnection {
  closed: boolean;
  opened: boolean;
  socket: ModelSocket;
  ws: ModelWebSocket | undefined;
  connectTimer: ReturnType<typeof setTimeout> | undefined;
  halfCloseTimer: ReturnType<typeof setTimeout> | undefined;
  flushTimer: ReturnType<typeof setTimeout> | undefined;
  drainTimer: ReturnType<typeof setInterval> | undefined;
}

interface DebugTunnel {
  key: string;
  request: { machineId: string; port: number };
  hub: HubAddress;
  token: string;
  server: ModelServer;
  localPort: number;
  connections: Set<DebugConnection>;
  lastActivity: number;
  idleTimer: ReturnType<typeof setTimeout> | undefined;
  closed: boolean;
  shared: boolean;
  refresh: Promise<OpenResult> | undefined;
}

interface DebugInternals {
  tunnels: Map<string, DebugTunnel>;
  pending: Map<string, { promise: Promise<OpenResult>; release: () => void; shared: { value: boolean } }>;
  keyEpochs: Map<string, number>;
  generation: number;
  reserved: number;
}

interface RequestContext {
  readonly key: string;
  readonly kind: OpKind | "connection";
  op: ModelOp | undefined;
}

interface ModelOp {
  readonly id: number;
  readonly port: number;
  readonly key: string;
  readonly kind: OpKind;
  readonly context: RequestContext;
  readonly epochAtStart: number;
  readonly generationAtStart: number;
  readonly tunnelAtStart: DebugTunnel | undefined;
  readonly startSockets: ModelSocket[];
  readonly cause: string | undefined;
  readonly createdServers: ModelServer[];
  promise: Promise<OpenResult>;
  result: OpenResult | undefined;
  rejected: unknown;
  resolved: boolean;
  asserted: boolean;
  externalInvalidation: boolean;
  failure: { outcome: RequestOutcome; category: OutcomeCategory; expectedReason: string } | undefined;
  resolvedEpoch: number;
  resolvedGeneration: number;
  resolvedTunnel: DebugTunnel | undefined;
  resolvedTunnelLive: boolean;
  resolvedOldClosed: boolean;
  resolvedOldConnections: Array<{ socket: ModelSocket; destroyed: boolean }>;
  resolvedStartSocketsDestroyed: boolean;
}

interface PendingRequest {
  readonly id: number;
  readonly url: string;
  readonly method: string;
  readonly kind: RequestKind;
  readonly body: string | undefined;
  readonly signal: AbortSignal | undefined;
  readonly op: RequestContext | undefined;
  readonly resolve: (response: FetchResult) => void;
  readonly reject: (error: unknown) => void;
  settled: boolean;
  outcome: RequestOutcome | undefined;
}

class TunnelModel {
  readonly coverage: Map<string, number>;
  readonly manager: DesktopPortTunnel;
  readonly internals: DebugInternals;
  readonly servers: ModelServer[] = [];
  readonly pendingRequests: PendingRequest[] = [];
  readonly ops: ModelOp[] = [];
  readonly webSockets: ModelWebSocket[] = [];
  readonly injectedSockets: Array<{ socket: ModelSocket; tunnel: DebugTunnel; accepted: boolean }> = [];
  readonly allTunnels = new Set<DebugTunnel>();
  readonly observedConnections = new Set<DebugConnection>();
  readonly hubA = parseHubAddress("https://hub-a.example/");
  readonly hubB = parseHubAddress("https://hub-b.example/");
  currentHub: HubAddress = this.hubA;
  token: string | undefined = TOKEN;
  pin: { origin: string; fp: string } | undefined;
  machinePresent = true;
  private readonly als = new AsyncLocalStorage<RequestContext>();
  private readonly rand: (bound: number) => number;
  private nextId = 1;
  private nextServerId = 1;
  private nextPort = 45_000;

  constructor(rand: (bound: number) => number, coverage = new Map<string, number>()) {
    this.rand = rand;
    this.coverage = coverage;
    this.manager = new DesktopPortTunnel({
      hub: () => this.currentHub,
      token: () => this.token,
      pin: () => this.pin,
      idleMs: 60 * 60_000,
      maxTunnels: MAX_TUNNELS,
      maxConnectionsPerTunnel: 4,
      maxConnections: 16,
      connectTimeoutMs: 60 * 60_000,
      requestTimeoutMs: 60 * 60_000,
      halfCloseIdleMs: 60 * 60_000,
      flushTimeoutMs: 60 * 60_000,
      createServer: () => this.createServer(),
      fetch: (url, init) => this.fetchImpl(url, init),
      webSocket: (url, protocols) => this.createWebSocket(url, protocols),
      now: () => Date.now(),
    });
    this.internals = this.manager as unknown as DebugInternals;
  }

  bump(key: string): void {
    this.coverage.set(key, (this.coverage.get(key) ?? 0) + 1);
  }

  keyFor(port: number): string {
    return `m1\u0000${String(port)}`;
  }

  tunnelFor(port: number): DebugTunnel | undefined {
    return this.internals.tunnels.get(this.keyFor(port));
  }

  livePorts(): number[] {
    return PORTS.filter((port) => {
      const tunnel = this.tunnelFor(port);
      return !!tunnel && !tunnel.closed;
    });
  }

  markUnresolvedInvalid(): void {
    for (const op of this.ops) {
      if (!op.resolved) op.externalInvalidation = true;
    }
  }

  open(port: number, cause?: string): ModelOp {
    const key = this.keyFor(port);
    const existing = this.internals.tunnels.get(key);
    const inflight = this.internals.pending.get(key);
    let kind: OpKind;
    if (existing && !existing.closed) kind = existing.refresh ? "join-refresh" : "reuse";
    else if (inflight) kind = "join-create";
    else kind = "create";
    const context = { key, kind, op: undefined } as RequestContext;
    const op: ModelOp = {
      id: this.nextId++,
      port,
      key,
      kind,
      context,
      epochAtStart: this.internals.keyEpochs.get(key) ?? 0,
      generationAtStart: this.internals.generation,
      tunnelAtStart: existing && !existing.closed ? existing : undefined,
      startSockets: existing ? [...existing.connections].map((connection) => connection.socket) : [],
      cause,
      createdServers: [],
      promise: Promise.resolve({ ok: false, reason: "unavailable" }),
      result: undefined,
      rejected: undefined,
      resolved: false,
      asserted: false,
      externalInvalidation: false,
      failure: undefined,
      resolvedEpoch: 0,
      resolvedGeneration: 0,
      resolvedTunnel: undefined,
      resolvedTunnelLive: false,
      resolvedOldClosed: false,
      resolvedOldConnections: [],
      resolvedStartSocketsDestroyed: false,
    };
    context.op = op;
    this.ops.push(op);
    this.bump(`op:${kind}`);
    const promise = this.als.run(context, () => this.manager.open({ machineId: "m1", port }));
    op.promise = promise;
    promise.then(
      (result) => {
        op.result = result;
        op.resolved = true;
        const mapTunnel = this.internals.tunnels.get(key);
        op.resolvedEpoch = this.internals.keyEpochs.get(key) ?? 0;
        op.resolvedGeneration = this.internals.generation;
        op.resolvedTunnel = mapTunnel;
        op.resolvedTunnelLive = !!mapTunnel && !mapTunnel.closed && !mapTunnel.server.closed && mapTunnel.server.listening;
        op.resolvedOldClosed = op.tunnelAtStart?.closed ?? false;
        op.resolvedOldConnections = op.tunnelAtStart
          ? [...op.tunnelAtStart.connections].map((connection) => ({
              socket: connection.socket,
              destroyed: connection.socket.destroyed,
            }))
          : [];
        op.resolvedStartSocketsDestroyed = op.startSockets.every((socket) => socket.destroyed);
      },
      (error: unknown) => {
        op.rejected = error;
        op.resolved = true;
      },
    );
    return op;
  }

  close(port: number): void {
    const key = this.keyFor(port);
    for (const op of this.ops) {
      if (!op.resolved && op.key === key) op.externalInvalidation = true;
    }
    this.manager.close({ machineId: "m1", port });
    this.bump("action:close");
  }

  closeIfUnused(port: number): "closed" | "preserved" | "noop" {
    const key = this.keyFor(port);
    const before = this.internals.tunnels.get(key);
    const liveBefore = before && !before.closed ? before : undefined;
    const expectedClose = !!liveBefore && !liveBefore.shared && !liveBefore.refresh && liveBefore.connections.size === 0;
    this.manager.closeIfUnused({ machineId: "m1", port });
    const after = this.internals.tunnels.get(key);
    if (expectedClose && liveBefore) {
      assert.equal(after, undefined, `closeIfUnused must release exclusive idle listener on port ${String(port)}`);
      assert.equal(liveBefore.closed, true, "closeIfUnused closed tunnel must be marked closed");
      assert.equal(liveBefore.server.listening, false, "closeIfUnused closed tunnel must stop listening");
      assert.equal(liveBefore.server.closed, true, "closeIfUnused closed tunnel must close its server");
      this.bump("closeIfUnused:closed");
      return "closed";
    }
    if (liveBefore) {
      assert.equal(after, liveBefore, `closeIfUnused must preserve listener on port ${String(port)}`);
      assert.equal(liveBefore.closed, false, "closeIfUnused preserved tunnel must stay live");
      assert.equal(liveBefore.server.listening, true, "closeIfUnused preserved server must stay listening");
      this.bump("closeIfUnused:preserved");
      if (liveBefore.shared) this.bump("closeIfUnused:preserved-shared");
      if (liveBefore.connections.size > 0) this.bump("closeIfUnused:preserved-active");
      if (liveBefore.refresh) this.bump("closeIfUnused:preserved-refresh");
      return "preserved";
    }
    assert.equal(after, undefined, "closeIfUnused must not create a tunnel");
    this.bump("closeIfUnused:noop");
    return "noop";
  }

  connect(port: number): { socket: ModelSocket; tunnel: DebugTunnel; accepted: boolean } | undefined {
    const tunnel = this.tunnelFor(port);
    if (!tunnel || tunnel.closed) return undefined;
    const socket = new ModelSocket();
    const entry = { socket, tunnel, accepted: false };
    this.injectedSockets.push(entry);
    const context: RequestContext = { key: tunnel.key, kind: "connection", op: undefined };
    this.als.run(context, () => {
      tunnel.server.emit("connection", socket as unknown as Socket);
    });
    entry.accepted = [...tunnel.connections].some((connection) => connection.socket === socket);
    this.bump(entry.accepted ? "action:connect-accepted" : "action:connect-rejected");
    return { socket, tunnel, accepted: entry.accepted };
  }

  settle(request: PendingRequest, requestedOutcome: RequestOutcome): void {
    assert.equal(request.settled, false, "request must settle once");
    request.settled = true;
    const index = this.pendingRequests.indexOf(request);
    if (index >= 0) this.pendingRequests.splice(index, 1);
    let outcome = requestedOutcome;
    if (request.kind === "sign") outcome = "success";
    if (request.kind === "machines" && outcome === "success" && !this.machinePresent) outcome = "machine-removed";
    if (request.kind === "open" && outcome === "success" && !this.machinePresent) outcome = "404";
    request.outcome = outcome;
    if (request.kind !== "sign") this.bump(`request:${outcome}`);
    const context = request.op;
    if (context && context.kind !== "connection") {
      const op = context.op;
      const category = outcomeCategory(outcome);
      if (op && category !== "success") {
        op.failure = { outcome, category, expectedReason: expectedReason(outcome) };
      }
    }
    if (outcome === "timeout") {
      request.reject(Object.assign(new Error("The operation was aborted"), { name: "AbortError" }));
      return;
    }
    if (outcome === "network") {
      request.reject(new TypeError("fetch failed"));
      return;
    }
    if (outcome === "body-timeout" || outcome === "body-network") {
      request.resolve({
        ok: true,
        status: 200,
        json: async () => {
          throw outcome === "body-timeout"
            ? Object.assign(new Error("The operation was aborted"), { name: "AbortError" })
            : new TypeError("connection reset while reading body");
        },
      });
      return;
    }
    const status = Number(outcome);
    if (Number.isInteger(status) && status >= 100) {
      request.resolve(this.response(status, { error: `fault ${outcome}` }));
      return;
    }
    if (outcome === "machine-removed") {
      if (request.kind === "machines") request.resolve(this.response(200, { machines: [] }));
      else request.resolve(this.response(404, { error: "unknown machine" }));
      return;
    }
    if (request.kind === "machines") {
      request.resolve(this.response(200, { machines: this.machinePresent ? [{ id: "m1" }] : [] }));
      return;
    }
    if (request.kind === "open") {
      request.resolve(this.response(200, { listening: true }));
      return;
    }
    request.resolve(this.signResponse(request.body));
  }

  chooseOutcome(request: PendingRequest): RequestOutcome {
    if (request.kind === "sign") return "success";
    if (!this.machinePresent) return "success";
    const context = request.op;
    const op = context?.op;
    if (op && op.kind === "reuse") {
      const missing: RequestOutcome[] = [];
      for (const outcome of REQUIRED_TRANSIENT) {
        if ((this.coverage.get(`transient-preserved:${outcome}`) ?? 0) === 0) missing.push(outcome);
      }
      for (const outcome of REQUIRED_DETERMINISTIC) {
        if ((this.coverage.get(`deterministic-closed:${outcome}`) ?? 0) === 0) missing.push(outcome);
      }
      const applicable = missing.filter((outcome) => request.kind === "machines" || outcome !== "machine-removed");
      if (applicable.length > 0) return applicable[this.rand(applicable.length)]!;
    }
    const pool: RequestOutcome[] =
      request.kind === "machines"
        ? [
            "success", "success", "success", "success",
            "timeout", "network", "body-timeout", "body-network",
            "429", "503", "500", "401", "403", "404", "machine-removed",
          ]
        : [
            "success", "success", "success", "success",
            "timeout", "network", "body-timeout", "body-network",
            "429", "503", "500", "401", "403", "404",
          ];
    return pool[this.rand(pool.length)]!;
  }

  settleRandom(): boolean {
    if (this.pendingRequests.length === 0) return false;
    const request = this.pendingRequests[this.rand(this.pendingRequests.length)]!;
    this.settle(request, this.chooseOutcome(request));
    return true;
  }

  async drain(): Promise<void> {
    await new Promise<void>((resolve) => setImmediate(resolve));
    await new Promise<void>((resolve) => setImmediate(resolve));
  }

  async completeOp(op: ModelOp, outcomes: readonly RequestOutcome[] = ["success", "success", "success"]): Promise<OpenResult> {
    let index = 0;
    for (let guard = 0; guard < 100; guard += 1) {
      await this.drain();
      this.assertAll(`completeOp(${String(op.id)})`);
      if (op.resolved) {
        assert.ok(op.result, "resolved open must have a result");
        return op.result;
      }
      const pending = this.pendingRequests.filter((request) => request.op?.op === op);
      if (pending.length === 0) continue;
      for (const request of [...pending]) {
        if (request.settled) continue;
        if (request.kind === "sign") {
          this.settle(request, "success");
        } else {
          const outcome = outcomes[Math.min(index, outcomes.length - 1)] ?? "success";
          index += 1;
          this.settle(request, outcome);
        }
      }
    }
    assert.fail(`open operation ${String(op.id)} did not complete`);
  }

  assertAll(tag: string): void {
    const dbg = this.internals;
    for (const [key, tunnel] of dbg.tunnels) {
      assert.equal(tunnel.closed, false, `${tag}: map must not hold closed tunnel ${key}`);
      assert.equal(tunnel.key, key, `${tag}: tunnel key must match map key`);
      assert.equal(tunnel.server.closed, false, `${tag}: mapped server must not be closed`);
      assert.equal(tunnel.server.listening, true, `${tag}: mapped server must be listening`);
      assert.ok(tunnel.connections.size <= 4, `${tag}: per-tunnel connection cap`);
      if (tunnel.connections.size === 0) {
        assert.ok(tunnel.idleTimer !== undefined, `${tag}: idle tunnel must arm its idle timer`);
      } else {
        assert.equal(tunnel.idleTimer, undefined, `${tag}: active tunnel must disarm its idle timer`);
      }
      this.allTunnels.add(tunnel);
      for (const connection of tunnel.connections) {
        this.observedConnections.add(connection);
        assert.equal(connection.closed, false, `${tag}: live tunnel holds a closed connection`);
        assert.equal(connection.socket.destroyed, false, `${tag}: live connection socket must stay open`);
        assert.ok(connection.ws, `${tag}: accepted connection must establish a WebSocket`);
        assert.equal(connection.ws.closed, false, `${tag}: active WebSocket must stay open`);
        assert.equal(connection.ws.readyState, 1, `${tag}: active WebSocket must be open`);
        assert.equal(connection.connectTimer, undefined, `${tag}: opened connection must clear its connect timer`);
      }
    }
    const listening = this.servers.filter((server) => server.listening && !server.closed);
    assert.equal(listening.length, dbg.tunnels.size, `${tag}: listening servers must equal live tunnels`);
    assert.ok(dbg.tunnels.size <= MAX_TUNNELS, `${tag}: live tunnel count exceeds maxTunnels`);
    assert.ok(listening.length <= MAX_TUNNELS, `${tag}: listener count exceeds maxTunnels`);
    assert.ok(dbg.reserved >= 0, `${tag}: reserved slots must not be negative`);
    assert.ok(dbg.tunnels.size + dbg.reserved <= MAX_TUNNELS, `${tag}: tunnels plus reservations exceed maxTunnels`);
    assert.ok(dbg.pending.size <= PORTS.length, `${tag}: pending opens exceed key count`);

    for (const tunnel of this.allTunnels) {
      if (dbg.tunnels.get(tunnel.key) === tunnel) continue;
      assert.equal(tunnel.closed, true, `${tag}: unmapped tunnel must be closed`);
      assert.equal(tunnel.server.listening, false, `${tag}: closed tunnel server must stop listening`);
      assert.equal(tunnel.server.closed, true, `${tag}: closed tunnel server must be closed`);
      assert.equal(tunnel.connections.size, 0, `${tag}: closed tunnel must drop connections`);
      assert.equal(tunnel.idleTimer, undefined, `${tag}: closed tunnel must clear its idle timer`);
    }
    for (const connection of this.observedConnections) {
      if (!connection.closed) continue;
      assert.equal(connection.socket.destroyed, true, `${tag}: closed connection must destroy its socket`);
      if (connection.ws) assert.equal(connection.ws.closed, true, `${tag}: closed connection must close its WebSocket`);
      assert.equal(connection.connectTimer, undefined, `${tag}: closed connection must clear connect timer`);
      assert.equal(connection.halfCloseTimer, undefined, `${tag}: closed connection must clear half-close timer`);
      assert.equal(connection.flushTimer, undefined, `${tag}: closed connection must clear flush timer`);
      assert.equal(connection.drainTimer, undefined, `${tag}: closed connection must clear drain timer`);
    }
    for (const { socket, tunnel, accepted } of this.injectedSockets) {
      if (tunnel.closed) assert.equal(socket.destroyed, true, `${tag}: closed tunnel must destroy local socket`);
      else if (accepted) assert.equal(socket.destroyed, false, `${tag}: live accepted socket must stay open`);
    }
    this.assertOps(tag);
  }

  private assertOps(tag: string): void {
    for (const op of this.ops) {
      if (op.asserted) continue;
      assert.equal(op.rejected, undefined, `${tag}: open must not reject`);
      if (!op.resolved) continue;
      op.asserted = true;
      const result = op.result!;
      if (op.kind === "join-create" || op.kind === "join-refresh") {
        if (result.ok) {
          assert.equal(result.reused, true, `${tag}: joined open must be marked reused`);
          assert.equal(op.resolvedTunnelLive, true, `${tag}: joined open must return a live tunnel`);
        }
      }
      if (op.kind === "create" || op.kind === "join-create") {
        if (result.ok) {
          assert.equal(result.reused, op.kind === "join-create", `${tag}: create and join reused flags`);
          assert.ok(op.resolvedTunnel, `${tag}: successful open must publish a tunnel`);
          assert.equal(op.resolvedTunnelLive, true, `${tag}: successful open tunnel must be live`);
          if (op.kind === "create") {
            assert.equal(result.localPort, op.resolvedTunnel.localPort, `${tag}: create port must match tunnel`);
            assert.equal(op.createdServers.length, 1, `${tag}: create must bind exactly one server`);
            assert.equal(op.createdServers[0], op.resolvedTunnel.server, `${tag}: create server identity`);
          }
        } else {
          for (const server of op.createdServers) {
            assert.equal(server.listening, false, `${tag}: failed create must not leave a listening server`);
          }
        }
      }
      if (op.kind === "create" || op.kind === "join-create") continue;
      const old = op.tunnelAtStart;
      assert.ok(old, `${tag}: reuse and join-refresh must start from a live tunnel`);
      if (!old) continue;
      const epochChanged = op.resolvedEpoch !== op.epochAtStart || op.resolvedGeneration !== op.generationAtStart;
      const failure = op.failure;
      if (op.kind === "reuse" && failure && !op.externalInvalidation && !epochChanged) {
        if (failure.category === "transient") {
          assert.equal(old.closed, false, `${tag}: transient ${failure.outcome} refresh must preserve listener`);
          assert.equal(op.resolvedOldClosed, false, `${tag}: transient refresh snapshot must not report closure`);
          assert.equal(op.resolvedTunnel, old, `${tag}: transient refresh must keep the tunnel mapped`);
          assert.equal(op.resolvedTunnelLive, true, `${tag}: transient refresh must keep the listener live`);
          assert.equal(result.ok, false, `${tag}: transient refresh must fail the current open`);
          if (!result.ok) assert.equal(result.reason, failure.expectedReason, `${tag}: transient failure reason`);
          assert.ok(
            op.resolvedOldConnections.every((connection) => !connection.destroyed),
            `${tag}: transient refresh must preserve active connections`,
          );
          this.bump(`transient-preserved:${failure.outcome}`);
        } else {
          assert.equal(old.closed, true, `${tag}: deterministic ${failure.outcome} refresh must close listener`);
          assert.equal(op.resolvedOldClosed, true, `${tag}: deterministic refresh must close the old tunnel`);
          assert.equal(op.resolvedTunnel, undefined, `${tag}: deterministic refresh must remove the tunnel`);
          assert.deepEqual(result, { ok: false, reason: "unavailable" }, `${tag}: deterministic refresh result`);
          assert.equal(op.resolvedStartSocketsDestroyed, true, `${tag}: deterministic refresh must destroy connections`);
          this.bump(`deterministic-closed:${failure.outcome}`);
          if (op.cause) this.bump(`deterministic-cause:${op.cause}`);
        }
        continue;
      }
      if (op.kind === "join-refresh") {
        if (!result.ok) {
          if (epochChanged || op.externalInvalidation) this.bump("stale-refresh-unavailable");
          continue;
        }
        assert.equal(op.resolvedOldClosed, false, `${tag}: successful refresh must not close listener`);
        assert.equal(op.resolvedTunnel, old, `${tag}: successful refresh must return the same tunnel`);
        assert.equal(op.resolvedTunnelLive, true, `${tag}: successful refresh tunnel must be live`);
        assert.equal(result.localPort, old.localPort, `${tag}: successful refresh port`);
        continue;
      }
      if (result.ok) {
        assert.equal(op.resolvedOldClosed, false, `${tag}: ok reuse must not close listener`);
        assert.equal(op.resolvedTunnel, old, `${tag}: ok reuse must return the same tunnel`);
        assert.equal(op.resolvedTunnelLive, true, `${tag}: ok reuse tunnel must be live`);
        assert.equal(result.reused, true, `${tag}: reuse must be marked reused`);
        assert.equal(result.localPort, old.localPort, `${tag}: reuse must keep the local port`);
        continue;
      }
      assert.deepEqual(result, { ok: false, reason: "unavailable" }, `${tag}: refresh failure must return unavailable`);
      if (failure) {
        // A concurrent close, pin or identity mutation can invalidate the tunnel before this request settles.
        if (epochChanged || op.externalInvalidation) this.bump("stale-refresh-unavailable");
        if (op.resolvedTunnel && op.resolvedTunnel !== old) {
          assert.equal(op.resolvedTunnelLive, true, `${tag}: stale refresh must not close a replacement listener`);
        }
        continue;
      }
      assert.equal(old.closed, true, `${tag}: unavailable refresh must close the old tunnel`);
      assert.notEqual(op.resolvedTunnel, old, `${tag}: unavailable refresh must unmap the old tunnel`);
      if (op.resolvedTunnel) {
        assert.equal(op.resolvedTunnelLive, true, `${tag}: stale refresh must not close a replacement listener`);
      }
      if (epochChanged || op.externalInvalidation) this.bump("stale-refresh-unavailable");
      if (op.cause) this.bump(`deterministic-cause:${op.cause}`);
    }
  }

  private fetchImpl(url: string, init: Parameters<TunnelFetch>[1]): Promise<FetchResult> {
    const context = this.als.getStore();
    if (context?.kind === "connection") return Promise.resolve(this.signResponse(init.body));
    if (!context) throw new Error("tunnel request without an operation context");
    const path = new URL(url).pathname;
    let kind: RequestKind;
    if (init.method === "POST" && path.endsWith("/api/v1/auth/url-sign")) kind = "sign";
    else if ((init.method ?? "GET") === "GET" && path.endsWith("/api/v1/machines")) kind = "machines";
    else if (init.method === "POST" && /\/ports\/\d+\/open$/.test(path)) kind = "open";
    else throw new Error(`unexpected tunnel request ${init.method ?? "GET"} ${url}`);
    let resolveFn!: (response: FetchResult) => void;
    let rejectFn!: (error: unknown) => void;
    const promise = new Promise<FetchResult>((resolve, reject) => {
      resolveFn = resolve;
      rejectFn = reject;
    });
    this.pendingRequests.push({
      id: this.nextId++,
      url,
      method: init.method ?? "GET",
      kind,
      body: init.body,
      signal: init.signal,
      op: context,
      resolve: resolveFn,
      reject: rejectFn,
      settled: false,
      outcome: undefined,
    });
    return promise;
  }

  private response(status: number, data: unknown): FetchResult {
    return { ok: status >= 200 && status < 300, status, json: async () => data };
  }

  private signResponse(body: string | undefined): FetchResult {
    let urls: unknown;
    try {
      urls = (JSON.parse(body ?? "{}") as { urls?: unknown }).urls;
    } catch {
      urls = undefined;
    }
    const paths = Array.isArray(urls) ? urls.filter((value): value is string => typeof value === "string") : [];
    return this.response(200, {
      urls: paths.map((path) => `${path}?sig=v1.fake.signature`),
      expires_at: "2099-01-01T00:00:00Z",
    });
  }

  private createServer(): Server {
    const context = this.als.getStore();
    const server = new ModelServer(this.nextServerId++, this.nextPort++);
    this.servers.push(server);
    if (context?.op) context.op.createdServers.push(server);
    return server as unknown as Server;
  }

  private createWebSocket(url: string, protocols: readonly string[]): TunnelWebSocket {
    const ws = new ModelWebSocket(url, protocols);
    this.webSockets.push(ws);
    return ws as unknown as TunnelWebSocket;
  }
}

function pick<T>(rand: (bound: number) => number, values: readonly T[]): T {
  return values[rand(values.length)]!;
}

test("seeded bounded interleavings preserve tunnel reuse, cleanup and cap invariants", async () => {
  const coverage = new Map<string, number>();
  const seeds = [3, 17, 41, 89, 173, 257, 509, 1009];
  const steps = 60;
  for (const seed of seeds) {
    const next = seeded(seed);
    const model = new TunnelModel(next, coverage);
    try {
      for (let step = 0; step < steps; step += 1) {
        const tag = `seed ${String(seed)} step ${String(step)}`;
        const live = model.livePorts();
        const pending = model.pendingRequests;
        const activePorts = live.filter((port) => (model.tunnelFor(port)?.connections.size ?? 0) > 0);
        const sharedPorts = live.filter((port) => model.tunnelFor(port)?.shared === true);
        const refreshPorts = live.filter((port) => model.tunnelFor(port)?.refresh !== undefined);
        const exclusiveIdlePorts = live.filter((port) => {
          const tunnel = model.tunnelFor(port)!;
          return !tunnel.shared && !tunnel.refresh && tunnel.connections.size === 0;
        });
        const refreshRequests = pending.filter(
          (request) => request.kind !== "sign" && request.op?.kind === "reuse",
        );
        const missingObserved =
          REQUIRED_TRANSIENT.some((outcome) => (coverage.get(`transient-preserved:${outcome}`) ?? 0) === 0) ||
          REQUIRED_DETERMINISTIC.some((outcome) => (coverage.get(`deterministic-closed:${outcome}`) ?? 0) === 0);

        const missingCause = live.length > 0 && next(2) === 0
          ? REQUIRED_CAUSES.find((cause) => {
              if ((coverage.get(`deterministic-cause:${cause}`) ?? 0) > 0) return false;
              if (cause === "pin-set") return model.pin === undefined;
              if (cause === "machine-removed") return model.machinePresent;
              return true;
            })
          : undefined;
        if (live.length === 0 && pending.length > 0) {
          const request = pending[0]!;
          model.settle(request, next(8) === 0 ? model.chooseOutcome(request) : "success");
        } else if (live.length === 0 && pending.length === 0) {
          if (model.pin !== undefined) model.pin = undefined;
          else if (!model.machinePresent) model.machinePresent = true;
          else model.open(pick(next, PORTS));
        } else if (
          (coverage.get("closeIfUnused:preserved-active") ?? 0) === 0 && activePorts.length > 0 && next(2) === 0
        ) {
          model.closeIfUnused(pick(next, activePorts));
        } else if (
          (coverage.get("closeIfUnused:preserved-shared") ?? 0) === 0 && sharedPorts.length > 0 && next(2) === 0
        ) {
          model.closeIfUnused(pick(next, sharedPorts));
        } else if (
          (coverage.get("closeIfUnused:preserved-refresh") ?? 0) === 0 && refreshPorts.length > 0 && next(2) === 0
        ) {
          model.closeIfUnused(pick(next, refreshPorts));
        } else if (
          (coverage.get("closeIfUnused:closed") ?? 0) === 0 && exclusiveIdlePorts.length > 0 && next(3) === 0
        ) {
          model.closeIfUnused(pick(next, exclusiveIdlePorts));
        } else if (refreshRequests.length > 0 && missingObserved && next(2) === 0) {
          const request = pick(next, refreshRequests);
          model.settle(request, model.chooseOutcome(request));
        } else if (missingCause !== undefined) {
          const port = pick(next, live);
          if (missingCause === "pin-set") {
            model.markUnresolvedInvalid();
            model.pin = { origin: model.currentHub.url.origin, fp: "R".repeat(43) };
            model.open(port, missingCause);
          } else if (missingCause === "hub-origin-changed") {
            model.markUnresolvedInvalid();
            model.currentHub = model.currentHub.url.origin === model.hubA.url.origin ? model.hubB : model.hubA;
            model.open(port, missingCause);
          } else if (missingCause === "token-changed") {
            model.markUnresolvedInvalid();
            model.token = model.token === TOKEN ? OTHER_TOKEN : TOKEN;
            model.open(port, missingCause);
          } else {
            model.machinePresent = false;
            model.open(port, missingCause);
          }
        } else if (model.pin !== undefined && next(2) === 0) {
          model.pin = undefined;
        } else if (!model.machinePresent && pending.length === 0 && next(2) === 0) {
          model.machinePresent = true;
        } else {
          switch (next(14)) {
            case 0:
            case 1:
            case 2:
              model.open(pick(next, PORTS));
              break;
            case 3: {
              const port = pick(next, PORTS);
              model.open(port);
              model.open(port);
              break;
            }
            case 4: {
              const port = live.length > 0 && next(3) !== 0 ? pick(next, live) : pick(next, PORTS);
              model.close(port);
              break;
            }
            case 5: {
              const port = live.length > 0 ? pick(next, live) : pick(next, PORTS);
              model.closeIfUnused(port);
              break;
            }
            case 6: {
              if (live.length > 0 && model.token !== undefined && model.pin === undefined) {
                model.connect(pick(next, live));
              } else {
                model.open(pick(next, PORTS));
              }
              break;
            }
            case 7:
              if (!model.settleRandom()) model.open(pick(next, PORTS));
              break;
            case 8:
              if (!model.settleRandom()) model.open(pick(next, PORTS));
              else if (next(2) === 0) model.settleRandom();
              break;
            case 9: {
              const port = live.length > 0 ? pick(next, live) : undefined;
              if (model.pin === undefined) {
                model.markUnresolvedInvalid();
                model.pin = { origin: model.currentHub.url.origin, fp: "R".repeat(43) };
                if (port !== undefined) model.open(port, "pin-set");
              } else {
                model.pin = undefined;
              }
              break;
            }
            case 10: {
              const port = live.length > 0 ? pick(next, live) : undefined;
              model.markUnresolvedInvalid();
              model.currentHub = model.currentHub.url.origin === model.hubA.url.origin ? model.hubB : model.hubA;
              if (port !== undefined) model.open(port, "hub-origin-changed");
              break;
            }
            case 11: {
              const port = live.length > 0 ? pick(next, live) : undefined;
              model.markUnresolvedInvalid();
              model.token = model.token === TOKEN ? OTHER_TOKEN : TOKEN;
              if (port !== undefined) model.open(port, "token-changed");
              break;
            }
            case 12: {
              if (model.machinePresent) {
                const port = live.length > 0 ? pick(next, live) : undefined;
                model.machinePresent = false;
                if (port !== undefined) model.open(port, "machine-removed");
              } else if (pending.length === 0) {
                model.machinePresent = true;
              }
              break;
            }
            default:
              model.open(pick(next, PORTS));
          }
        }
        await model.drain();
        model.assertAll(tag);
      }

      for (let guard = 0; guard < 2000; guard += 1) {
        await model.drain();
        model.assertAll(`seed ${String(seed)} final drain ${String(guard)}`);
        if (model.pendingRequests.length === 0) {
          if (model.ops.every((op) => op.resolved)) break;
          await model.drain();
          if (model.ops.every((op) => op.resolved)) break;
          assert.fail(`seed ${String(seed)}: unresolved opens without pending requests`);
        }
        const request = model.pendingRequests[0]!;
        model.settle(request, model.chooseOutcome(request));
      }
      assert.ok(model.ops.every((op) => op.resolved), `seed ${String(seed)}: all opens must settle`);
      model.manager.closeAll();
      await model.drain();
      model.assertAll(`seed ${String(seed)} closeAll`);
      assert.equal(model.internals.tunnels.size, 0, `seed ${String(seed)}: tunnels map must be empty`);
      assert.equal(model.internals.pending.size, 0, `seed ${String(seed)}: pending map must be empty`);
      assert.equal(model.internals.reserved, 0, `seed ${String(seed)}: reserved slots must return to zero`);
      for (const server of model.servers) {
        assert.equal(server.listening, false, `seed ${String(seed)}: every server must stop listening`);
        assert.equal(server.closed, true, `seed ${String(seed)}: every server must close`);
      }
      for (const { socket } of model.injectedSockets) {
        assert.equal(socket.destroyed, true, `seed ${String(seed)}: every local socket must be destroyed`);
      }
      for (const ws of model.webSockets) {
        assert.equal(ws.closed, true, `seed ${String(seed)}: every WebSocket must close`);
      }
    } finally {
      model.manager.closeAll();
      await model.drain();
    }
  }

  for (const outcome of REQUIRED_TRANSIENT) {
    assert.ok(
      (coverage.get(`transient-preserved:${outcome}`) ?? 0) > 0,
      `model must exercise transient ${outcome} refresh failures preserving the live tunnel`,
    );
  }
  for (const outcome of REQUIRED_DETERMINISTIC) {
    assert.ok(
      (coverage.get(`deterministic-closed:${outcome}`) ?? 0) > 0,
      `model must exercise deterministic ${outcome} refresh invalidations closing the tunnel`,
    );
  }
  for (const cause of REQUIRED_CAUSES) {
    assert.ok(
      (coverage.get(`deterministic-cause:${cause}`) ?? 0) > 0,
      `model must exercise deterministic invalidation cause ${cause}`,
    );
  }
  for (const kind of ["create", "join-create", "reuse", "join-refresh"]) {
    assert.ok((coverage.get(`op:${kind}`) ?? 0) > 0, `model must exercise ${kind}`);
  }
  assert.ok((coverage.get("closeIfUnused:closed") ?? 0) > 0, "model must close an exclusive unused listener");
  assert.ok((coverage.get("closeIfUnused:preserved-shared") ?? 0) > 0, "model must preserve a shared listener");
  assert.ok((coverage.get("closeIfUnused:preserved-active") ?? 0) > 0, "model must preserve an active listener");
  assert.ok((coverage.get("stale-refresh-unavailable") ?? 0) > 0, "model must exercise a stale refresh");
});

test("seeded stale refresh interleavings never close replacement listeners", async () => {
  const outcomes: RequestOutcome[] = [
    "success",
    "timeout",
    "network",
    "429",
    "503",
    "500",
    "401",
    "403",
    "404",
    "machine-removed",
  ];
  let verified = 0;
  for (let seed = 1; seed <= 24; seed += 1) {
    const next = seeded(seed);
    const model = new TunnelModel(next);
    const port = PORTS[seed % PORTS.length]!;
    try {
      const created = model.open(port);
      const createdResult = await model.completeOp(created);
      assert.equal(createdResult.ok, true, `seed ${String(seed)}: initial create must succeed`);
      const oldTunnel = model.tunnelFor(port);
      assert.ok(oldTunnel, `seed ${String(seed)}: initial tunnel must be mapped`);
      const active = model.connect(port);
      assert.ok(active?.accepted, `seed ${String(seed)}: initial connection must be accepted`);
      await model.drain();
      model.assertAll(`stale seed ${String(seed)} setup`);

      const staleRefresh = model.open(port);
      assert.equal(staleRefresh.kind, "reuse", `seed ${String(seed)}: existing tunnel open must reuse`);
      await model.drain();
      assert.equal(model.tunnelFor(port), oldTunnel, `seed ${String(seed)}: refresh must not replace tunnel yet`);
      assert.ok(oldTunnel.refresh, `seed ${String(seed)}: refresh must be pending`);

      model.close(port);
      assert.equal(oldTunnel.closed, true, `seed ${String(seed)}: close must close old tunnel`);
      model.closeIfUnused(port);

      const replacementOp = model.open(port);
      assert.equal(replacementOp.kind, "create", `seed ${String(seed)}: closed tunnel must require a fresh create`);
      const replacementResult = await model.completeOp(replacementOp);
      assert.equal(replacementResult.ok, true, `seed ${String(seed)}: replacement create must succeed`);
      const replacement = model.tunnelFor(port);
      assert.ok(replacement, `seed ${String(seed)}: replacement tunnel must be mapped`);
      assert.notEqual(replacement, oldTunnel, `seed ${String(seed)}: replacement must be a distinct listener`);
      const replacementConnection = model.connect(port);
      assert.ok(replacementConnection?.accepted, `seed ${String(seed)}: replacement connection must be accepted`);
      await model.drain();
      assert.equal(replacement.closed, false, `seed ${String(seed)}: replacement must stay live before stale settlement`);

      const outcome = outcomes[seed % outcomes.length]!;
      for (let guard = 0; guard < 20 && !staleRefresh.resolved; guard += 1) {
        await model.drain();
        const pending = model.pendingRequests.filter((request) => request.op?.op === staleRefresh);
        if (pending.length === 0) {
          await model.drain();
          continue;
        }
        for (const request of [...pending]) {
          if (request.settled) continue;
          if (request.kind === "sign") model.settle(request, "success");
          else if (request.kind === "machines") model.settle(request, outcome);
          else model.settle(request, next(2) === 0 ? outcome : "success");
        }
      }
      await model.drain();
      assert.equal(staleRefresh.resolved, true, `seed ${String(seed)}: stale refresh must settle`);
      assert.deepEqual(staleRefresh.result, { ok: false, reason: "unavailable" }, `seed ${String(seed)}: stale refresh result`);
      assert.equal(model.tunnelFor(port), replacement, `seed ${String(seed)}: stale refresh must keep replacement mapped`);
      assert.equal(replacement.closed, false, `seed ${String(seed)}: stale refresh must not close replacement`);
      assert.equal(replacement.server.listening, true, `seed ${String(seed)}: replacement must keep listening`);
      assert.equal(replacement.server.closed, false, `seed ${String(seed)}: replacement server must stay open`);
      assert.equal(oldTunnel.closed, true, `seed ${String(seed)}: old tunnel must stay closed`);
      assert.equal(replacementConnection?.socket.destroyed, false, `seed ${String(seed)}: replacement connection must stay open`);
      model.assertAll(`stale seed ${String(seed)} settled`);

      // The replacement remains fully reusable after the stale refresh settles.
      const reuse = model.open(port);
      assert.equal(reuse.kind, "reuse", `seed ${String(seed)}: replacement must remain reusable`);
      const reuseResult = await model.completeOp(reuse);
      assert.equal(reuseResult.ok, true, `seed ${String(seed)}: replacement reuse must succeed`);
      if (reuseResult.ok) {
        assert.equal(reuseResult.reused, true, `seed ${String(seed)}: replacement reuse flag`);
        assert.equal(reuseResult.localPort, replacement.localPort, `seed ${String(seed)}: replacement port`);
      }
      assert.equal(model.tunnelFor(port), replacement, `seed ${String(seed)}: reuse must keep replacement listener`);
      verified += 1;
      model.manager.closeAll();
      await model.drain();
      model.assertAll(`stale seed ${String(seed)} closeAll`);
    } finally {
      model.manager.closeAll();
      await model.drain();
    }
  }
  assert.equal(verified, 24, "every stale-refresh interleaving must verify the replacement invariant");
});
