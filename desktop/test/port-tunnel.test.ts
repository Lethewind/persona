import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { EventEmitter } from "node:events";
import { createServer as createHttpServer, type IncomingMessage, type ServerResponse } from "node:http";
import { createServer as createHTTPSServer } from "node:https";
import { connect as netConnect, createServer as createNetServer, type Server, type Socket } from "node:net";
import test from "node:test";
import {
  DesktopPortTunnel,
  PORT_TUNNEL_HOST,
  parsePortTunnelRequest,
  type TunnelFetch,
  type TunnelMessageEvent,
  type TunnelWebSocket,
  type TunnelWebSocketFactory,
} from "../src/port-tunnel.js";
import { parseHubAddress, type HubAddress } from "../src/urls.js";
import { makeSelfSignedCert } from "./self-signed-cert.js";

const TOKEN = "jd_TESTTOKEN0123456789abcdef";
const SIGNED = "v1.fake.signature";

interface FakeHubOptions {
  readonly machines?: readonly string[];
  readonly openStatus?: number;
  readonly signStatus?: number;
  readonly wsStatus?: number;
  readonly machinesStatus?: number;
  readonly delayMs?: number;
  readonly gate?: () => Promise<void> | void;
  readonly echoDelayMs?: number;
  readonly echoChunkIntervalMs?: number;
  readonly closeAfterFirstEcho?: boolean;
  readonly greeting?: Buffer;
  readonly closeAfterGreeting?: boolean;
  readonly requireGrant?: boolean;
}

interface FakeHub {
  readonly hub: HubAddress;
  readonly requests: Array<{ method: string; url: string; authorization?: string }>;
  readonly upgrades: string[];
  readonly frames: Buffer[];
  readonly sockets: Set<Socket>;
  clearGrants(): void;
  setOpenStatus(status: number | undefined): void;
  setMachines(ids: readonly string[]): void;
  setDelayMs(ms: number | undefined): void;
  close(): Promise<void>;
}

function frame(opcode: number, payload: Buffer): Buffer {
  const length = payload.length;
  let header: Buffer;
  if (length < 126) {
    header = Buffer.alloc(2);
    header[1] = length;
  } else if (length <= 0xffff) {
    header = Buffer.alloc(4);
    header[1] = 126;
    header.writeUInt16BE(length, 2);
  } else {
    header = Buffer.alloc(10);
    header[1] = 127;
    header.writeBigUInt64BE(BigInt(length), 2);
  }
  header[0] = 0x80 | opcode;
  return Buffer.concat([header, payload]);
}

function startFakeHub(options: FakeHubOptions = {}): Promise<FakeHub> {
  let machines = [...(options.machines ?? ["m1"])];
  let openStatus = options.openStatus;
  let machinesStatus = options.machinesStatus;
  let delayMs = options.delayMs;
  const grants = options.requireGrant ? new Set<string>() : undefined;
  const requests: FakeHub["requests"] = [];
  const upgrades: string[] = [];
  const frames: Buffer[] = [];
  const sockets = new Set<Socket>();
  const server = createHttpServer((req: IncomingMessage, res: ServerResponse) => {
    const chunks: Buffer[] = [];
    req.on("data", (chunk: Buffer) => chunks.push(chunk));
    req.on("end", () => {
      const body = Buffer.concat(chunks).toString("utf8");
      const authorization = req.headers.authorization;
      requests.push({ method: req.method ?? "", url: req.url ?? "", ...(authorization ? { authorization } : {}) });
      const reply = (status: number, payload: unknown) => {
        const text = JSON.stringify(payload);
        res.writeHead(status, { "content-type": "application/json", "content-length": Buffer.byteLength(text) });
        res.end(text);
      };
      const respond = () => {
        if (authorization !== `Bearer ${TOKEN}`) {
          reply(401, { error: "unauthorized" });
          return;
        }
        if (req.method === "GET" && req.url === "/api/v1/machines") {
          if (machinesStatus) {
            reply(machinesStatus, { error: "machines failed" });
            return;
          }
          reply(200, { machines: machines.map((id) => ({ id })) });
          return;
        }
        const open = /^\/api\/v1\/machines\/([^/]+)\/ports\/(\d+)\/open$/.exec(req.url ?? "");
        if (req.method === "POST" && open) {
          if (openStatus) {
            reply(openStatus, { error: "open failed" });
            return;
          }
          const machineId = decodeURIComponent(open[1]!);
          if (!machines.includes(machineId)) {
            reply(404, { error: "unknown machine" });
            return;
          }
          grants?.add(`${machineId}:${open[2]!}`);
          reply(200, { port: Number(open[2]), listening: true, http: true });
          return;
        }
        if (req.method === "POST" && req.url === "/api/v1/auth/url-sign") {
          if (options.signStatus) {
            reply(options.signStatus, { error: "sign failed" });
            return;
          }
          let urls: unknown;
          try { urls = (JSON.parse(body) as { urls?: unknown }).urls; } catch { urls = undefined; }
          if (!Array.isArray(urls) || urls.some((u) => typeof u !== "string" || !u.startsWith("/api/v1/"))) {
            reply(400, { error: "bad urls" });
            return;
          }
          reply(200, { urls: urls.map((u) => `${u as string}?sig=${SIGNED}`), expires_at: new Date(Date.now() + 300_000).toISOString() });
          return;
        }
        reply(404, { error: "not found" });
      };
      const dispatch = () => {
        if (delayMs) setTimeout(respond, delayMs);
        else respond();
      };
      if (options.gate) void Promise.resolve().then(() => options.gate!()).then(dispatch, () => undefined);
      else dispatch();
    });
  });
  server.on("upgrade", (req: IncomingMessage, socket: Socket) => {
    sockets.add(socket);
    socket.on("close", () => sockets.delete(socket));
    socket.on("error", () => {});
    const url = req.url ?? "";
    upgrades.push(url);
    const pathname = url.split("?")[0] ?? "";
    const connect = /^\/api\/v1\/machines\/([^/]+)\/ports\/(\d+)\/connect$/.exec(pathname);
    const granted = !grants || (connect !== null && grants.has(`${decodeURIComponent(connect[1]!)}:${connect[2]!}`));
    if (options.wsStatus || !granted || !/^\/api\/v1\/machines\/m1\/ports\/\d+\/connect\?sig=.+$/.test(url) || !url.endsWith(`sig=${SIGNED}`)) {
      const status = options.wsStatus ?? 403;
      socket.end(`HTTP/1.1 ${status} Rejected\r\nContent-Length: 0\r\nConnection: close\r\n\r\n`);
      return;
    }
    const key = req.headers["sec-websocket-key"];
    if (typeof key !== "string") {
      socket.destroy();
      return;
    }
    const accept = createHash("sha1").update(`${key}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest("base64");
    socket.write(
      "HTTP/1.1 101 Switching Protocols\r\n" +
      "Upgrade: websocket\r\n" +
      "Connection: Upgrade\r\n" +
      `Sec-WebSocket-Accept: ${accept}\r\n` +
      "Sec-WebSocket-Protocol: binary\r\n\r\n",
    );
    let buffer = Buffer.alloc(0);
    let echoed = false;
    let fragmented: Buffer[] = [];
    if (options.greeting) {
      const greeting = options.greeting;
      setTimeout(() => {
        if (socket.destroyed) return;
        socket.write(frame(0x2, greeting));
        if (options.closeAfterGreeting) {
          setTimeout(() => socket.end(frame(0x8, Buffer.alloc(0))), 5);
        }
      }, 5);
    }
    socket.on("data", (chunk: Buffer) => {
      buffer = Buffer.concat([buffer, chunk]);
      while (buffer.length >= 2) {
        const first = buffer[0]!;
        const second = buffer[1]!;
        const opcode = first & 0x0f;
        const masked = (second & 0x80) !== 0;
        let length = second & 0x7f;
        let offset = 2;
        if (length === 126) {
          if (buffer.length < 4) return;
          length = buffer.readUInt16BE(2);
          offset = 4;
        } else if (length === 127) {
          if (buffer.length < 10) return;
          length = Number(buffer.readBigUInt64BE(2));
          offset = 10;
        }
        const maskBytes = masked ? 4 : 0;
        if (buffer.length < offset + maskBytes + length) return;
        let payload = buffer.subarray(offset + maskBytes, offset + maskBytes + length);
        if (masked) {
          const mask = buffer.subarray(offset, offset + 4);
          payload = Buffer.from(payload.map((byte, index) => byte ^ mask[index % 4]!));
        }
        buffer = buffer.subarray(offset + maskBytes + length);
        if (opcode === 0x8) {
          socket.end(frame(0x8, Buffer.alloc(0)));
          return;
        }
        if (opcode === 0x9) {
          socket.write(frame(0xa, payload));
          continue;
        }
        if (opcode === 0x1) {
          frames.push(Buffer.from(payload));
          socket.write(frame(0x1, payload));
          continue;
        }
        if (opcode === 0x2 || opcode === 0x0) {
          if (opcode === 0x2) fragmented = [];
          fragmented.push(Buffer.from(payload));
          if ((first & 0x80) === 0) continue;
          const message = Buffer.concat(fragmented);
          fragmented = [];
          frames.push(message);
          const deliver = () => {
            if (socket.destroyed) return;
            const interval = options.echoChunkIntervalMs;
            if (interval) {
              const parts = [...message].map((byte) => Buffer.from([byte]));
              parts.forEach((part, index) => {
                setTimeout(() => {
                  if (socket.destroyed) return;
                  socket.write(frame(0x2, part));
                  if (index === parts.length - 1 && options.closeAfterFirstEcho && !echoed) {
                    echoed = true;
                    setTimeout(() => socket.end(frame(0x8, Buffer.alloc(0))), 5);
                  }
                }, index * interval);
              });
              return;
            }
            socket.write(frame(0x2, message));
            if (options.closeAfterFirstEcho && !echoed) {
              echoed = true;
              setTimeout(() => socket.end(frame(0x8, Buffer.alloc(0))), 5);
            }
          };
          if (options.echoDelayMs) setTimeout(deliver, options.echoDelayMs);
          else deliver();
        }
      }
    });
  });
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      assert.ok(address && typeof address === "object");
      const hub = parseHubAddress(`http://127.0.0.1:${String(address.port)}/`);
      resolve({
        hub,
        requests,
        upgrades,
        frames,
        sockets,
        clearGrants: () => { grants?.clear(); },
        setOpenStatus: (status) => { openStatus = status; },
        setMachines: (ids) => { machines = [...ids]; },
        setDelayMs: (ms) => { delayMs = ms; },
        close: () => new Promise<void>((done) => {
          for (const socket of [...sockets]) socket.destroy();
          server.close(() => done());
          server.closeAllConnections?.();
        }),
      });
    });
  });
}

function connectLocal(port: number): Promise<Socket> {
  return new Promise((resolve, reject) => {
    const socket = netConnect({ host: PORT_TUNNEL_HOST, port });
    socket.once("connect", () => resolve(socket));
    socket.once("error", reject);
  });
}

function readExactly(socket: Socket, length: number, timeoutMs = 2000): Promise<Buffer> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error("timed out reading socket")), timeoutMs);
    const chunks: Buffer[] = [];
    let total = 0;
    const onData = (chunk: Buffer) => {
      chunks.push(chunk);
      total += chunk.length;
      if (total >= length) finish(Buffer.concat(chunks).subarray(0, length));
    };
    const onClose = () => finish(Buffer.concat(chunks));
    const finish = (value: Buffer) => {
      clearTimeout(timer);
      socket.removeListener("data", onData);
      socket.removeListener("close", onClose);
      socket.removeListener("error", onError);
      resolve(value);
    };
    const onError = (error: Error) => {
      clearTimeout(timer);
      socket.removeListener("data", onData);
      socket.removeListener("close", onClose);
      socket.removeListener("error", onError);
      reject(error);
    };
    socket.on("data", onData);
    socket.once("close", onClose);
    socket.once("error", onError);
  });
}

function closed(socket: Socket, timeoutMs = 2000): Promise<void> {
  return new Promise((resolve, reject) => {
    if (socket.destroyed) {
      resolve();
      return;
    }
    const timer = setTimeout(() => reject(new Error("socket stayed open")), timeoutMs);
    socket.once("close", () => {
      clearTimeout(timer);
      resolve();
    });
  });
}

function wait(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

class FakeLocalSocket extends EventEmitter {
  destroyed = false;
  ended = false;
  readonly written: Buffer[] = [];
  write(chunk: Buffer | Uint8Array | string): boolean {
    this.written.push(typeof chunk === "string" ? Buffer.from(chunk) : Buffer.from(chunk));
    return false;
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
  pause(): this { return this; }
  resume(): this { return this; }
  setNoDelay(): this { return this; }
}

class FakeLocalServer extends EventEmitter {
  closed = false;
  listen(_port: number, _host: string, callback?: () => void): this {
    queueMicrotask(() => {
      if (this.closed) return;
      this.emit("listening");
      callback?.();
    });
    return this;
  }
  address() {
    return { address: PORT_TUNNEL_HOST, port: 45678, family: "IPv4" };
  }
  close(callback?: (error?: Error) => void): this {
    this.closed = true;
    callback?.();
    return this;
  }
}

function stubTunnelFetch(port = 5173): TunnelFetch {
  return async (url) => {
    if (url === "https://hub.example/api/v1/machines") {
      return { ok: true, status: 200, json: async () => ({ machines: [{ id: "m1" }] }) };
    }
    if (url.endsWith(`/ports/${String(port)}/open`)) return { ok: true, status: 200, json: async () => ({ listening: true }) };
    if (url === "https://hub.example/api/v1/auth/url-sign") {
      return { ok: true, status: 200, json: async () => ({ urls: [`/api/v1/machines/m1/ports/${String(port)}/connect?sig=v1.x.y`] }) };
    }
    return { ok: false, status: 404, json: async () => ({}) };
  };
}

function chunkedWebSocketFactory(chunks: readonly Buffer[]): TunnelWebSocketFactory {
  const listeners = new Map<string, Array<(event: unknown) => void>>();
  let ready = 0;
  const fakeSocket = {
    binaryType: "",
    get readyState() { return ready; },
    bufferedAmount: 0,
    send() {},
    close() {
      if (ready === 3) return;
      ready = 3;
      for (const listener of listeners.get("close") ?? []) listener({});
    },
    addEventListener(type: string, listener: (event: unknown) => void) {
      const list = listeners.get(type) ?? [];
      list.push(listener);
      listeners.set(type, list);
    },
  } as unknown as TunnelWebSocket;
  return () => {
    queueMicrotask(() => {
      if (ready !== 0) return;
      ready = 1;
      for (const listener of listeners.get("open") ?? []) listener({});
      for (const chunk of chunks) {
        for (const listener of listeners.get("message") ?? []) {
          listener({ data: chunk.buffer.slice(chunk.byteOffset, chunk.byteOffset + chunk.byteLength) } as TunnelMessageEvent);
        }
      }
      if (ready === 1) {
        ready = 3;
        for (const listener of listeners.get("close") ?? []) listener({});
      }
    });
    return fakeSocket;
  };
}

async function waitFor(predicate: () => boolean, timeoutMs = 1000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (!predicate()) {
    if (Date.now() > deadline) throw new Error("condition timed out");
    await wait(5);
  }
}

function managerFor(hub: FakeHub, overrides: Partial<ConstructorParameters<typeof DesktopPortTunnel>[0]> = {}) {
  const servers: Server[] = [];
  const manager = new DesktopPortTunnel({
    hub: () => hub.hub,
    token: () => TOKEN,
    createServer: () => {
      const server = createNetServer({ allowHalfOpen: true });
      servers.push(server);
      return server;
    },
    ...overrides,
  });
  return { manager, servers };
}

test("parsePortTunnelRequest accepts only the narrow machine/port shape", () => {
  assert.deepEqual(parsePortTunnelRequest({ machineId: "m1", port: 5173 }), { machineId: "m1", port: 5173 });
  for (const bad of [
    undefined,
    null,
    "m1",
    [],
    {},
    { machineId: "m1" },
    { machineId: "", port: 1 },
    { machineId: "m1", port: 0 },
    { machineId: "m1", port: 65536 },
    { machineId: "m1", port: 1.5 },
    { machineId: "m1", port: "5173" },
    { machineId: "m1/x", port: 1 },
    { machineId: "m1 x", port: 1 },
    { machineId: "m1", port: 1, url: "http://example.com" },
    // Inherited properties and non-plain prototypes are not accepted as request fields.
    Object.create({ machineId: "m1", port: 5173 }),
    Object.assign(Object.create({ machineId: "m1" }), { port: 5173 }),
    Object.assign(Object.create({ extra: true }), { machineId: "m1", port: 5173 }),
    Object.setPrototypeOf({ machineId: "m1", port: 5173 }, { inherited: true }),
    JSON.parse('{"machineId":"m1","port":5173,"__proto__":{"polluted":true}}'),
    JSON.parse('{"__proto__":{"machineId":"m1","port":5173}}'),
    // Accessors and symbol keys are rejected; values must be own data properties.
    {
      get machineId() { return "m1"; },
      port: 5173,
    },
    (() => {
      const value: Record<string | symbol, unknown> = { machineId: "m1", port: 5173 };
      value[Symbol("extra")] = true;
      return value;
    })(),
  ]) {
    assert.equal(parsePortTunnelRequest(bad), undefined, JSON.stringify(bad));
  }
  // A plain null-prototype record with own data properties is still valid.
  const nullProto = Object.assign(Object.create(null) as Record<string, unknown>, { machineId: "m1", port: 5173 });
  assert.deepEqual(parsePortTunnelRequest(nullProto), { machineId: "m1", port: 5173 });
});

test("fails closed on TLS-pinned hubs before any request and rejects untrusted certificates", async (t) => {
  const cert = makeSelfSignedCert();
  let requests = 0;
  const httpsServer = createHTTPSServer({ key: cert.key, cert: cert.cert }, (_req, res) => {
    requests += 1;
    res.writeHead(200, { "content-type": "application/json" });
    res.end(JSON.stringify({ machines: [{ id: "m1" }] }));
  });
  await new Promise<void>((resolve) => httpsServer.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise<void>((resolve) => httpsServer.close(() => resolve())));
  const address = httpsServer.address();
  assert.ok(address && typeof address === "object");
  const httpsHub = parseHubAddress(`https://127.0.0.1:${String(address.port)}/`);
  const fakeHub = { hub: httpsHub } as FakeHub;

  // A configured pin makes the Node fetch/WebSocket tunnel unavailable without any network attempt or listener.
  const pinned = managerFor(fakeHub, {
    hub: () => httpsHub,
    pin: () => ({ origin: httpsHub.url.origin, fp: cert.pin }),
  });
  t.after(() => pinned.manager.closeAll());
  assert.deepEqual(await pinned.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" });
  assert.equal(requests, 0, "a pinned hub must fail closed before sending credentials");
  assert.equal(pinned.servers.length, 0, "a pinned hub must not bind a local listener");

  // A pin that does not match the presented certificate is also rejected without any request or listener.
  const wrongCert = makeSelfSignedCert();
  const wrongPin = managerFor(fakeHub, {
    hub: () => httpsHub,
    pin: () => ({ origin: httpsHub.url.origin, fp: wrongCert.pin }),
  });
  t.after(() => wrongPin.manager.closeAll());
  assert.deepEqual(await wrongPin.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" });
  assert.equal(requests, 0);
  assert.equal(wrongPin.servers.length, 0);

  // Without a pin, the same self-signed certificate is not trusted, so the tunnel fails without a listener.
  const unpinned = managerFor(fakeHub, { hub: () => httpsHub });
  t.after(() => unpinned.manager.closeAll());
  assert.deepEqual(await unpinned.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" });
  assert.equal(requests, 0);
  assert.equal(unpinned.servers.length, 0);
});

test("a pin configured later closes existing tunnels and aborts in-flight opens", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  let pin: { origin: string; fp: string } | undefined;
  const { manager } = managerFor(hub, { pin: () => pin });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;
  const socket = await connectLocal(opened.localPort);
  t.after(() => socket.destroy());
  socket.write(Buffer.from("x"));
  await readExactly(socket, 1);

  // Pin appears before reuse of an existing tunnel: the existing listener closes and the open fails closed.
  pin = { origin: hub.hub.url.origin, fp: "A".repeat(43) };
  assert.deepEqual(await manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" });
  await closed(socket);
  await assert.rejects(() => connectLocal(opened.localPort));

  // Pin appears while the machines request is pending: no later Hub request or listener is made.
  const slowHub = await startFakeHub({ delayMs: 60 });
  t.after(() => slowHub.close());
  let slowPin: { origin: string; fp: string } | undefined;
  const slow = managerFor(slowHub, { pin: () => slowPin });
  t.after(() => slow.manager.closeAll());
  const pending = slow.manager.open({ machineId: "m1", port: 5174 });
  while (!slowHub.requests.some((r) => r.url === "/api/v1/machines")) await wait(5);
  slowPin = { origin: slowHub.hub.url.origin, fp: "B".repeat(43) };
  assert.deepEqual(await pending, { ok: false, reason: "unavailable" });
  assert.equal(slow.servers.length, 0);
  assert.equal(slowHub.requests.some((r) => r.url.endsWith("/open") || r.url === "/api/v1/auth/url-sign"), false);

  // Pin appears while url-sign is pending: no listener is bound and no WebSocket upgrade occurs.
  const signHub = await startFakeHub({ delayMs: 60 });
  t.after(() => signHub.close());
  let signPin: { origin: string; fp: string } | undefined;
  const signing = managerFor(signHub, { pin: () => signPin });
  t.after(() => signing.manager.closeAll());
  const signingOpen = signing.manager.open({ machineId: "m1", port: 5175 });
  while (!signHub.requests.some((r) => r.url === "/api/v1/auth/url-sign")) await wait(5);
  signPin = { origin: signHub.hub.url.origin, fp: "C".repeat(43) };
  assert.deepEqual(await signingOpen, { ok: false, reason: "unavailable" });
  assert.equal(signing.servers.length, 0);
  assert.equal(signHub.upgrades.length, 0);
});

test("opens only on 127.0.0.1 and forwards TCP bytes through the signed hub WebSocket", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub);
  t.after(() => manager.closeAll());

  const result = await manager.open({ machineId: "m1", port: 5173 });
  assert.deepEqual(result.ok, true);
  if (!result.ok) return;
  const server = servers[0]!;
  const address = server.address();
  assert.ok(address && typeof address === "object");
  assert.equal(address.address, PORT_TUNNEL_HOST);
  assert.equal(address.port, result.localPort);

  const socket = await connectLocal(result.localPort);
  t.after(() => socket.destroy());
  const request = Buffer.from("GET /hello HTTP/1.1\r\nHost: localhost\r\n\r\n");
  socket.write(request);
  assert.deepEqual(await readExactly(socket, request.length), request);

  assert.equal(hub.requests.some((r) => r.method === "GET" && r.url === "/api/v1/machines"), true);
  assert.equal(hub.requests.some((r) => r.method === "POST" && r.url === "/api/v1/machines/m1/ports/5173/open"), true);
  assert.equal(hub.requests.some((r) => r.method === "POST" && r.url === "/api/v1/auth/url-sign"), true);
  for (const requestSeen of hub.requests) assert.equal(requestSeen.authorization, `Bearer ${TOKEN}`);
  assert.equal(hub.upgrades.length, 1);
  assert.match(hub.upgrades[0]!, /^\/api\/v1\/machines\/m1\/ports\/5173\/connect\?sig=/);
  assert.equal(hub.upgrades[0]!.includes("token="), false);

  // Reopening the same machine/port reuses the listener instead of binding another port, refreshing its grant.
  const again = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(result.reused, false);
  assert.deepEqual(again, { ok: true, localPort: result.localPort, reused: true });
  assert.equal(servers.length, 1);
  assert.equal(hub.requests.filter((r) => r.method === "POST" && r.url === "/api/v1/machines/m1/ports/5173/open").length, 2);
});

test("reusing a tunnel refreshes port-open authorization after a hub restart", async (t) => {
  const hub = await startFakeHub({ requireGrant: true });
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub, { maxTunnels: 1 });
  t.after(() => manager.closeAll());
  const count = (method: string, url: string) => hub.requests.filter((r) => r.method === method && r.url === url).length;

  const first = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(first.ok, true);
  if (!first.ok) return;
  assert.equal(first.reused, false);
  const initial = await connectLocal(first.localPort);
  t.after(() => initial.destroy());
  initial.write(Buffer.from("first"));
  assert.equal((await readExactly(initial, 5)).toString(), "first");
  initial.destroy();
  await closed(initial);

  // A Hub restart clears the memory-only port-open grant; the existing listener alone no longer authorizes traffic.
  hub.clearGrants();
  const machinesBefore = count("GET", "/api/v1/machines");
  const opensBefore = count("POST", "/api/v1/machines/m1/ports/5173/open");
  const reuse = await manager.open({ machineId: "m1", port: 5173 });
  assert.deepEqual(reuse, { ok: true, localPort: first.localPort, reused: true });
  assert.equal(servers.length, 1, "reuse must not bind another listener or take another maxTunnels slot");
  assert.equal(count("GET", "/api/v1/machines"), machinesBefore + 1);
  assert.equal(count("POST", "/api/v1/machines/m1/ports/5173/open"), opensBefore + 1);

  // The refreshed ownership and port-open grant authorize a new tunneled connection on the same listener.
  const after = await connectLocal(first.localPort);
  t.after(() => after.destroy());
  after.write(Buffer.from("ok"));
  assert.equal((await readExactly(after, 2)).toString(), "ok");
});

test("concurrent reuses share one authorization refresh and keep one listener", async (t) => {
  const hub = await startFakeHub({ requireGrant: true });
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub, { maxTunnels: 1 });
  t.after(() => manager.closeAll());
  const count = (method: string, url: string) => hub.requests.filter((r) => r.method === method && r.url === url).length;

  const first = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(first.ok, true);
  if (!first.ok) return;
  hub.clearGrants();
  hub.setDelayMs(40);
  const machinesBefore = count("GET", "/api/v1/machines");
  const opensBefore = count("POST", "/api/v1/machines/m1/ports/5173/open");
  const results = await Promise.all([
    manager.open({ machineId: "m1", port: 5173 }),
    manager.open({ machineId: "m1", port: 5173 }),
    manager.open({ machineId: "m1", port: 5173 }),
  ]);
  for (const result of results) assert.deepEqual(result, { ok: true, localPort: first.localPort, reused: true });
  assert.equal(servers.length, 1);
  assert.equal(count("GET", "/api/v1/machines"), machinesBefore + 1);
  assert.equal(count("POST", "/api/v1/machines/m1/ports/5173/open"), opensBefore + 1);
  const socket = await connectLocal(first.localPort);
  t.after(() => socket.destroy());
  socket.write(Buffer.from("co"));
  assert.equal((await readExactly(socket, 2)).toString(), "co");
});

test("a refused reuse refresh closes the stale listener and returns unavailable", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub);
  t.after(() => manager.closeAll());

  const first = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(first.ok, true);
  if (!first.ok) return;
  assert.equal(first.reused, false);
  const connection = await connectLocal(first.localPort);
  t.after(() => connection.destroy());
  connection.write(Buffer.from("x"));
  assert.equal((await readExactly(connection, 1)).toString(), "x");

  hub.setOpenStatus(403);
  assert.deepEqual(await manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" });
  await closed(connection);
  await assert.rejects(() => connectLocal(first.localPort));

  // The failed refresh removed the stale entry so a later open can establish a fresh listener.
  hub.setOpenStatus(undefined);
  const reopened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(reopened.ok, true);
  if (!reopened.ok) return;
  assert.equal(reopened.reused, false);
  assert.equal(servers.length, 2);
});

test("a pin configured during a pending reuse refresh closes the tunnel and fails closed", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  let pin: { origin: string; fp: string } | undefined;
  const { manager, servers } = managerFor(hub, { pin: () => pin });
  t.after(() => manager.closeAll());
  const count = (method: string, url: string) => hub.requests.filter((r) => r.method === method && r.url === url).length;

  const first = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(first.ok, true);
  if (!first.ok) return;
  const connection = await connectLocal(first.localPort);
  t.after(() => connection.destroy());
  connection.write(Buffer.from("x"));
  await readExactly(connection, 1);

  hub.setDelayMs(60);
  const reuse = manager.open({ machineId: "m1", port: 5173 });
  await waitFor(() => count("GET", "/api/v1/machines") === 2);
  pin = { origin: hub.hub.url.origin, fp: "R".repeat(43) };
  assert.deepEqual(await reuse, { ok: false, reason: "unavailable" });
  await closed(connection);
  await assert.rejects(() => connectLocal(first.localPort));
  assert.equal(servers.length, 1);
  assert.equal(count("POST", "/api/v1/machines/m1/ports/5173/open"), 1);
});

test("close and closeAll during a pending reuse refresh discard it without closing a replacement", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub);
  t.after(() => manager.closeAll());
  const count = (method: string, url: string) => hub.requests.filter((r) => r.method === method && r.url === url).length;

  const first = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(first.ok, true);
  if (!first.ok) return;
  hub.setDelayMs(60);
  const reuse = manager.open({ machineId: "m1", port: 5173 });
  await waitFor(() => count("GET", "/api/v1/machines") === 2);
  manager.close({ machineId: "m1", port: 5173 });
  const replacement = manager.open({ machineId: "m1", port: 5173 });
  assert.deepEqual(await reuse, { ok: false, reason: "unavailable" });
  const replaced = await replacement;
  assert.equal(replaced.ok, true);
  if (!replaced.ok) return;
  assert.equal(replaced.reused, false);
  assert.equal(servers.length, 2);
  const live = await connectLocal(replaced.localPort);
  t.after(() => live.destroy());
  live.write(Buffer.from("new"));
  assert.equal((await readExactly(live, 3)).toString(), "new");

  hub.setDelayMs(0);
  const secondKey = await manager.open({ machineId: "m1", port: 5174 });
  assert.equal(secondKey.ok, true);
  if (!secondKey.ok) return;
  hub.setDelayMs(60);
  const machinesBefore = count("GET", "/api/v1/machines");
  const pendingReuse = manager.open({ machineId: "m1", port: 5174 });
  await waitFor(() => count("GET", "/api/v1/machines") === machinesBefore + 1);
  manager.closeAll();
  assert.deepEqual(await pendingReuse, { ok: false, reason: "unavailable" });
  await closed(live);
  await assert.rejects(() => connectLocal(secondKey.localPort));
});

test("a concurrent open that joins an in-flight creation is marked reused and protects the listener", async (t) => {
  const hub = await startFakeHub({ delayMs: 30 });
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub);
  t.after(() => manager.closeAll());

  const [creator, joiner] = await Promise.all([
    manager.open({ machineId: "m1", port: 5173 }),
    manager.open({ machineId: "m1", port: 5173 }),
  ]);
  assert.equal(creator.ok, true);
  assert.equal(joiner.ok, true);
  if (!creator.ok || !joiner.ok) return;
  assert.equal(creator.reused, false);
  assert.equal(joiner.reused, true);
  assert.equal(creator.localPort, joiner.localPort);
  assert.equal(servers.length, 1);

  manager.closeIfUnused({ machineId: "m1", port: 5173 });
  const live = await connectLocal(creator.localPort);
  t.after(() => live.destroy());
  live.write(Buffer.from("shared"));
  assert.equal((await readExactly(live, 6)).toString(), "shared");
});

test("closeIfUnused releases only an exclusive idle listener and preserves shared or active tunnels", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub, { halfCloseIdleMs: 20, flushTimeoutMs: 20 });
  t.after(() => manager.closeAll());

  const exclusive = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(exclusive.ok, true);
  if (!exclusive.ok) return;
  assert.equal(exclusive.reused, false);
  manager.closeIfUnused({ machineId: "m1", port: 5173 });
  await assert.rejects(() => connectLocal(exclusive.localPort));

  // A reused listener stays alive even after its current connections close.
  const shared = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(shared.ok, true);
  if (!shared.ok) return;
  assert.equal(shared.reused, false);
  const reuse = await manager.open({ machineId: "m1", port: 5173 });
  assert.deepEqual(reuse, { ok: true, localPort: shared.localPort, reused: true });
  const existing = await connectLocal(shared.localPort);
  existing.write(Buffer.from("keep"));
  assert.equal((await readExactly(existing, 4)).toString(), "keep");
  manager.closeIfUnused({ machineId: "m1", port: 5173 });
  existing.write(Buffer.from("alive"));
  assert.equal((await readExactly(existing, 5)).toString(), "alive");
  existing.destroy();
  await closed(existing);
  await wait(80);
  manager.closeIfUnused({ machineId: "m1", port: 5173 });
  const stillShared = await connectLocal(shared.localPort);
  t.after(() => stillShared.destroy());
  stillShared.write(Buffer.from("still"));
  assert.equal((await readExactly(stillShared, 5)).toString(), "still");

  // An active connection protects a listener that no other caller has reused.
  const activeFirst = await manager.open({ machineId: "m1", port: 5174 });
  assert.equal(activeFirst.ok, true);
  if (!activeFirst.ok) return;
  assert.equal(activeFirst.reused, false);
  const active = await connectLocal(activeFirst.localPort);
  active.write(Buffer.from("up"));
  assert.equal((await readExactly(active, 2)).toString(), "up");
  manager.closeIfUnused({ machineId: "m1", port: 5174 });
  active.write(Buffer.from("gone"));
  assert.equal((await readExactly(active, 4)).toString(), "gone");
  active.destroy();
  await closed(active);
  const activeServer = servers[servers.length - 1]!;
  for (let i = 0; i < 50 && activeServer.listening; i += 1) {
    manager.closeIfUnused({ machineId: "m1", port: 5174 });
    await wait(10);
  }
  await assert.rejects(() => connectLocal(activeFirst.localPort));
});

test("transient refresh failures preserve the live listener and active connections", async () => {
  type FaultKind = "timeout" | "network" | "body-abort" | "body-network" | "429" | "503" | "500";
  interface Fault {
    readonly at: "machines" | "open";
    readonly kind: FaultKind;
  }
  const abortError = () => Object.assign(new Error("The operation was aborted"), { name: "AbortError" });
  const makeFetch = (currentFault: () => Fault | undefined): TunnelFetch => {
    const realFetch: TunnelFetch = (url, init) => (globalThis.fetch as unknown as TunnelFetch)(url, init);
    return (url, init) => {
      const fault = currentFault();
      const atMachines = url.endsWith("/api/v1/machines");
      const atOpen = url.endsWith("/open");
      if (fault && ((fault.at === "machines" && atMachines) || (fault.at === "open" && atOpen))) {
        if (fault.kind === "timeout") {
          return new Promise((_resolve, reject) => {
            const onAbort = () => reject(abortError());
            if (init.signal?.aborted) onAbort();
            else init.signal?.addEventListener("abort", onAbort, { once: true });
          });
        }
        if (fault.kind === "network") return Promise.reject(new TypeError("fetch failed"));
        if (fault.kind === "body-abort" || fault.kind === "body-network") {
          return Promise.resolve({
            ok: true,
            status: 200,
            json: async () => {
              throw fault.kind === "body-abort" ? abortError() : new TypeError("connection reset while reading body");
            },
          });
        }
        return Promise.resolve({ ok: false, status: Number(fault.kind), json: async () => ({ error: "fault" }) });
      }
      return realFetch(url, init);
    };
  };
  const cases: ReadonlyArray<{ readonly name: string; readonly fault: Fault; readonly expectedReason: "unavailable" | "limit" | "failed" }> = [
    { name: "timeout/abort during machines refresh", fault: { at: "machines", kind: "timeout" }, expectedReason: "unavailable" },
    { name: "network error during open grant refresh", fault: { at: "open", kind: "network" }, expectedReason: "unavailable" },
    { name: "body read abort during machines refresh", fault: { at: "machines", kind: "body-abort" }, expectedReason: "unavailable" },
    { name: "body read network error during open grant refresh", fault: { at: "open", kind: "body-network" }, expectedReason: "unavailable" },
    { name: "HTTP 429 during open grant refresh", fault: { at: "open", kind: "429" }, expectedReason: "limit" },
    { name: "HTTP 503 during machines refresh", fault: { at: "machines", kind: "503" }, expectedReason: "unavailable" },
    { name: "HTTP 500 during open grant refresh", fault: { at: "open", kind: "500" }, expectedReason: "failed" },
  ];
  for (const entry of cases) {
    const hub = await startFakeHub();
    let fault: Fault | undefined;
    const { manager, servers } = managerFor(hub, { fetch: makeFetch(() => fault), requestTimeoutMs: 40 });
    try {
      const first = await manager.open({ machineId: "m1", port: 5173 });
      assert.equal(first.ok, true, entry.name);
      if (!first.ok) continue;
      assert.equal(first.reused, false, entry.name);
      const connection = await connectLocal(first.localPort);
      connection.write(Buffer.from("before"));
      assert.equal((await readExactly(connection, 6)).toString(), "before", entry.name);

      fault = entry.fault;
      assert.deepEqual(await manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: entry.expectedReason }, entry.name);
      assert.equal(servers.length, 1, `${entry.name}: transient failure must keep the existing listener`);
      assert.equal(servers[0]?.listening, true, `${entry.name}: listener must stay bound`);
      assert.equal(connection.destroyed, false, `${entry.name}: active connection must stay open`);
      connection.write(Buffer.from("after"));
      assert.equal((await readExactly(connection, 5)).toString(), "after", entry.name);

      // A failed transient refresh still marks the listener shared, so closeIfUnused keeps it and its connections.
      manager.closeIfUnused({ machineId: "m1", port: 5173 });
      assert.equal(servers[0]?.listening, true, `${entry.name}: closeIfUnused must keep shared listener`);
      connection.write(Buffer.from("kept"));
      assert.equal((await readExactly(connection, 4)).toString(), "kept", entry.name);

      fault = undefined;
      const reused = await manager.open({ machineId: "m1", port: 5173 });
      assert.deepEqual(reused, { ok: true, localPort: first.localPort, reused: true }, entry.name);
      assert.equal(servers.length, 1, `${entry.name}: later reuse must reuse the preserved listener`);
      connection.destroy();
      await closed(connection);
    } finally {
      manager.closeAll();
      await hub.close();
    }
  }
});

test("deterministic refresh invalidations close the live listener and return unavailable", async () => {
  type FaultKind = "401" | "403" | "404";
  interface Fault {
    readonly at: "machines" | "open";
    readonly kind: FaultKind;
  }
  interface Controls {
    readonly hub: FakeHub;
    readonly setFault: (fault: Fault | undefined) => void;
    readonly setHub: (hub: HubAddress) => void;
    readonly setToken: (token: string | undefined) => void;
    readonly setPin: (pin: { origin: string; fp: string } | undefined) => void;
  }
  const makeFetch = (currentFault: () => Fault | undefined): TunnelFetch => {
    const realFetch: TunnelFetch = (url, init) => (globalThis.fetch as unknown as TunnelFetch)(url, init);
    return (url, init) => {
      const fault = currentFault();
      const atMachines = url.endsWith("/api/v1/machines");
      const atOpen = url.endsWith("/open");
      if (fault && ((fault.at === "machines" && atMachines) || (fault.at === "open" && atOpen))) {
        return Promise.resolve({ ok: false, status: Number(fault.kind), json: async () => ({ error: "fault" }) });
      }
      return realFetch(url, init);
    };
  };
  const cases: ReadonlyArray<{
    readonly name: string;
    readonly arm: (controls: Controls) => void;
    readonly expectNoRequest?: boolean;
  }> = [
    { name: "HTTP 401 during machines refresh", arm: (c) => c.setFault({ at: "machines", kind: "401" }) },
    { name: "HTTP 403 during open grant refresh", arm: (c) => c.setFault({ at: "open", kind: "403" }) },
    { name: "HTTP 404 during open grant refresh", arm: (c) => c.setFault({ at: "open", kind: "404" }) },
    { name: "machine ownership removed", arm: (c) => c.hub.setMachines([]) },
    { name: "Hub origin changed", arm: (c) => c.setHub(parseHubAddress("https://hub-b.example/")), expectNoRequest: true },
    { name: "TLS pin configured", arm: (c) => c.setPin({ origin: c.hub.hub.url.origin, fp: "R".repeat(43) }), expectNoRequest: true },
    { name: "token missing", arm: (c) => c.setToken(undefined), expectNoRequest: true },
    { name: "token changed", arm: (c) => c.setToken(`${TOKEN}-rotated`), expectNoRequest: true },
  ];
  for (const entry of cases) {
    const hub = await startFakeHub();
    let fault: Fault | undefined;
    let currentHub: HubAddress | undefined = hub.hub;
    let token: string | undefined = TOKEN;
    let pin: { origin: string; fp: string } | undefined;
    const { manager, servers } = managerFor(hub, {
      hub: () => currentHub,
      token: () => token,
      pin: () => pin,
      fetch: makeFetch(() => fault),
    });
    try {
      const first = await manager.open({ machineId: "m1", port: 5173 });
      assert.equal(first.ok, true, entry.name);
      if (!first.ok) continue;
      const connection = await connectLocal(first.localPort);
      connection.write(Buffer.from("before"));
      assert.equal((await readExactly(connection, 6)).toString(), "before", entry.name);
      const requestsBefore = hub.requests.length;

      entry.arm({
        hub,
        setFault: (next) => { fault = next; },
        setHub: (next) => { currentHub = next; },
        setToken: (next) => { token = next; },
        setPin: (next) => { pin = next; },
      });
      assert.deepEqual(await manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" }, entry.name);
      if (entry.expectNoRequest) assert.equal(hub.requests.length, requestsBefore, `${entry.name}: fails before Hub request`);
      await closed(connection);
      await assert.rejects(() => connectLocal(first.localPort), entry.name);
      assert.equal(servers.length, 1, `${entry.name}: invalidation must not bind an extra listener`);
      assert.equal(servers[0]?.listening, false, `${entry.name}: invalidated listener must close`);

      fault = undefined;
      currentHub = hub.hub;
      token = TOKEN;
      pin = undefined;
      hub.setMachines(["m1"]);
      const reopened = await manager.open({ machineId: "m1", port: 5173 });
      assert.equal(reopened.ok, true, `${entry.name}: replacement open must succeed`);
      if (!reopened.ok) continue;
      assert.equal(reopened.reused, false, entry.name);
      assert.equal(servers.length, 2, `${entry.name}: replacement must bind a fresh listener`);
      const replacement = await connectLocal(reopened.localPort);
      replacement.write(Buffer.from("fresh"));
      assert.equal((await readExactly(replacement, 5)).toString(), "fresh", entry.name);
      replacement.destroy();
      await closed(replacement);
    } finally {
      manager.closeAll();
      await hub.close();
    }
  }
});

test("identity changes during a pending refresh close the tunnel and discard the response", async () => {
  for (const entry of ["token", "hub"] as const) {
    const hub = await startFakeHub();
    let currentHub: HubAddress = hub.hub;
    let token: string | undefined = TOKEN;
    const { manager, servers } = managerFor(hub, { hub: () => currentHub, token: () => token });
    try {
      const first = await manager.open({ machineId: "m1", port: 5173 });
      assert.equal(first.ok, true, entry);
      if (!first.ok) continue;
      const connection = await connectLocal(first.localPort);
      connection.write(Buffer.from("live"));
      assert.equal((await readExactly(connection, 4)).toString(), "live", entry);
      hub.setDelayMs(60);
      const reuse = manager.open({ machineId: "m1", port: 5173 });
      await waitFor(() => hub.requests.filter((r) => r.method === "GET" && r.url === "/api/v1/machines").length === 2);
      if (entry === "token") token = `${TOKEN}-rotated`;
      else currentHub = parseHubAddress("https://hub-b.example/");
      assert.deepEqual(await reuse, { ok: false, reason: "unavailable" }, entry);
      await closed(connection);
      assert.equal(servers[0]?.listening, false, `${entry}: pending refresh must close the stale listener`);
      hub.setDelayMs(0);
      token = TOKEN;
      currentHub = hub.hub;
      const reopened = await manager.open({ machineId: "m1", port: 5173 });
      assert.equal(reopened.ok, true, `${entry}: replacement must open after restoring identity`);
      if (!reopened.ok) continue;
      assert.equal(reopened.reused, false, entry);
      assert.equal(servers.length, 2, entry);
      const replacement = await connectLocal(reopened.localPort);
      replacement.write(Buffer.from("new"));
      assert.equal((await readExactly(replacement, 3)).toString(), "new", entry);
      replacement.destroy();
      await closed(replacement);
    } finally {
      manager.closeAll();
      await hub.close();
    }
  }
});

test("rejects missing credentials, non-owned machines, refusals and limits", async (t) => {
  const hub = await startFakeHub({ machines: ["m1"], openStatus: 403 });
  t.after(() => hub.close());
  const noToken = managerFor(hub, { token: () => undefined });
  t.after(() => noToken.manager.closeAll());
  assert.deepEqual(await noToken.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "denied" });
  assert.equal(hub.requests.length, 0, "missing token must fail before any hub request");

  const noHub = managerFor(hub, { hub: () => undefined });
  t.after(() => noHub.manager.closeAll());
  assert.deepEqual(await noHub.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "denied" });

  assert.deepEqual(await noToken.manager.open({ machineId: "m1", port: 0 }), { ok: false, reason: "invalid" });

  const deniedByList = managerFor(hub);
  t.after(() => deniedByList.manager.closeAll());
  assert.deepEqual(await deniedByList.manager.open({ machineId: "ghost", port: 5173 }), { ok: false, reason: "denied" });

  const refused = managerFor(hub);
  t.after(() => refused.manager.closeAll());
  assert.deepEqual(await refused.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "denied" });

  const busy = await startFakeHub({ openStatus: 429 });
  t.after(() => busy.close());
  const limited = managerFor(busy);
  t.after(() => limited.manager.closeAll());
  assert.deepEqual(await limited.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "limit" });

  const missing = await startFakeHub({ openStatus: 404 });
  t.after(() => missing.close());
  const unavailable = managerFor(missing);
  t.after(() => unavailable.manager.closeAll());
  assert.deepEqual(await unavailable.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" });

  // Cap on simultaneous listeners.
  const capHub = await startFakeHub();
  t.after(() => capHub.close());
  const capped = managerFor(capHub, { maxTunnels: 1 });
  t.after(() => capped.manager.closeAll());
  const first = await capped.manager.open({ machineId: "m1", port: 5173 });
  assert.equal(first.ok, true);
  assert.deepEqual(await capped.manager.open({ machineId: "m1", port: 5174 }), { ok: false, reason: "limit" });
});

test("a refused WebSocket closes only the local connection; sign refusal fails open without a listener", async (t) => {
  const hub = await startFakeHub({ wsStatus: 403 });
  t.after(() => hub.close());
  const { manager } = managerFor(hub);
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;
  const socket = await connectLocal(opened.localPort);
  t.after(() => socket.destroy());
  await closed(socket);
  assert.equal(hub.upgrades.length, 1);

  for (const [status, reason] of [[401, "denied"], [404, "unavailable"]] as const) {
    const signHub = await startFakeHub({ signStatus: status });
    t.after(() => signHub.close());
    const signing = managerFor(signHub);
    t.after(() => signing.manager.closeAll());
    assert.deepEqual(await signing.manager.open({ machineId: "m1", port: 5173 }), { ok: false, reason });
    assert.equal(signing.servers.length, 0, "an un-signable tunnel must not bind a listener");
    assert.equal(signHub.upgrades.length, 0);
  }
});

test("reclaims idle tunnels and keeps active connections alive", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  const { manager, servers } = managerFor(hub, { idleMs: 80, halfCloseIdleMs: 40, flushTimeoutMs: 40 });
  t.after(() => manager.closeAll());

  const first = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(first.ok, true);
  if (!first.ok) return;
  await wait(220);
  await assert.rejects(() => connectLocal(first.localPort));

  const second = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(second.ok, true);
  if (!second.ok) return;
  assert.equal(servers.length, 2);

  const socket = await connectLocal(second.localPort);
  t.after(() => socket.destroy());
  socket.write(Buffer.from("ping"));
  assert.equal((await readExactly(socket, 4)).toString(), "ping");
  await wait(200);
  socket.write(Buffer.from("pong"));
  assert.equal((await readExactly(socket, 4)).toString(), "pong");
  socket.destroy();
  await wait(200);
  await assert.rejects(() => connectLocal(second.localPort));
});

test("close, closeAll and session changes release every listener and active connection", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  const { manager } = managerFor(hub);
  t.after(() => manager.closeAll());

  const first = await manager.open({ machineId: "m1", port: 5173 });
  const second = await manager.open({ machineId: "m1", port: 5174 });
  assert.equal(first.ok && second.ok, true);
  if (!first.ok || !second.ok) return;
  const connection = await connectLocal(first.localPort);
  t.after(() => connection.destroy());
  connection.write(Buffer.from("x"));
  await readExactly(connection, 1);

  manager.close({ machineId: "m1", port: 5173 });
  await closed(connection);
  await assert.rejects(() => connectLocal(first.localPort));
  const stillOpen = await connectLocal(second.localPort);
  t.after(() => stillOpen.destroy());
  stillOpen.write(Buffer.from("y"));
  assert.equal((await readExactly(stillOpen, 1)).toString(), "y");

  manager.closeAll();
  await closed(stillOpen);
  await assert.rejects(() => connectLocal(second.localPort));

  // In-flight validation must not create a listener after cleanup.
  const slowHub = await startFakeHub({ delayMs: 80 });
  t.after(() => slowHub.close());
  const slow = managerFor(slowHub);
  t.after(() => slow.manager.closeAll());
  const pending = slow.manager.open({ machineId: "m1", port: 5173 });
  slow.manager.closeAll();
  assert.deepEqual(await pending, { ok: false, reason: "unavailable" });
  assert.equal(slow.servers.length, 0);

  // A per-key close cancels only its own in-flight open and leaves other keys untouched.
  const perKey = managerFor(slowHub);
  t.after(() => perKey.manager.closeAll());
  const inFlight = perKey.manager.open({ machineId: "m1", port: 5173 });
  perKey.manager.close({ machineId: "m1", port: 5173 });
  assert.deepEqual(await inFlight, { ok: false, reason: "unavailable" });
  assert.equal(perKey.servers.length, 0);
  const otherKey = await perKey.manager.open({ machineId: "m1", port: 5174 });
  assert.equal(otherKey.ok, true);
});

test("reserves maxTunnels synchronously for concurrent opens and releases on failure, close and closeAll", async (t) => {
  let releaseFirst!: () => void;
  const latch = new Promise<void>((resolve) => { releaseFirst = resolve; });
  t.after(() => releaseFirst());
  const slowHub = await startFakeHub({ delayMs: 30, gate: () => latch });
  t.after(() => slowHub.close());
  const { manager, servers } = managerFor(slowHub, { maxTunnels: 1 });
  t.after(() => manager.closeAll());

  const first = manager.open({ machineId: "m1", port: 5173 });
  await waitFor(() => slowHub.requests.length > 0);
  const requestsBeforeSecond = slowHub.requests.length;
  // The first open is blocked on the Hub latch. A concurrent open for a different key must return limit immediately
  // without sending another Hub request or creating a listener.
  const second = manager.open({ machineId: "m1", port: 5174 });
  let timeoutTimer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<"timeout">((resolve) => {
    timeoutTimer = setTimeout(() => resolve("timeout"), 100);
  });
  const secondResult = await Promise.race([second, timeout]);
  if (timeoutTimer) clearTimeout(timeoutTimer);
  assert.deepEqual(secondResult, { ok: false, reason: "limit" });
  assert.equal(slowHub.requests.length, requestsBeforeSecond);
  assert.equal(servers.length, 0);

  releaseFirst();
  const firstResult = await first;
  assert.equal(firstResult.ok, true);
  if (!firstResult.ok) return;
  assert.equal(servers.length, 1);

  // A failed open releases its reservation.
  manager.close({ machineId: "m1", port: 5173 });
  assert.deepEqual(await manager.open({ machineId: "ghost", port: 5173 }), { ok: false, reason: "denied" });

  // close cancels an in-flight open and immediately frees its slot for another key.
  const canceled = manager.open({ machineId: "m1", port: 5174 });
  manager.close({ machineId: "m1", port: 5174 });
  const replacement = manager.open({ machineId: "m1", port: 5175 });
  assert.deepEqual(await canceled, { ok: false, reason: "unavailable" });
  const replacementResult = await replacement;
  assert.equal(replacementResult.ok, true);
  if (!replacementResult.ok) return;
  assert.equal(servers.length, 2);
  await assert.rejects(() => connectLocal(firstResult.localPort));

  // closeAll cancels an in-flight open and frees its slot for a new open.
  manager.close({ machineId: "m1", port: 5175 });
  const canceledByAll = manager.open({ machineId: "m1", port: 5176 });
  manager.closeAll();
  const afterAll = manager.open({ machineId: "m1", port: 5177 });
  assert.deepEqual(await canceledByAll, { ok: false, reason: "unavailable" });
  const afterAllResult = await afterAll;
  assert.equal(afterAllResult.ok, true);
  assert.equal(servers.length, 3);
  await assert.rejects(() => connectLocal(replacementResult.localPort));
  if (afterAllResult.ok) {
    const connection = await connectLocal(afterAllResult.localPort);
    t.after(() => connection.destroy());
    connection.write(Buffer.from("ok"));
    assert.equal((await readExactly(connection, 2)).toString(), "ok");
  }
});

test("half-closed local requests receive slow remote responses past the flush timeout", async (t) => {
  const hub = await startFakeHub({ echoDelayMs: 140, closeAfterFirstEcho: true });
  t.after(() => hub.close());
  const { manager } = managerFor(hub, { halfCloseIdleMs: 400, flushTimeoutMs: 40 });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;
  const socket = await connectLocal(opened.localPort);
  t.after(() => socket.destroy());
  socket.write(Buffer.from("slow"));
  socket.end();
  assert.equal((await readExactly(socket, 4, 1000)).toString(), "slow");
  await closed(socket);
});

test("half-close idle timeout resets as remote response chunks arrive", async (t) => {
  const hub = await startFakeHub({ echoDelayMs: 20, echoChunkIntervalMs: 60, closeAfterFirstEcho: true });
  t.after(() => hub.close());
  const { manager } = managerFor(hub, { halfCloseIdleMs: 300, flushTimeoutMs: 40 });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;
  const socket = await connectLocal(opened.localPort);
  t.after(() => socket.destroy());
  socket.write(Buffer.from("abcdefgh"));
  socket.end();
  // 8 frames arrive 60ms apart (total ~440ms), far exceeding the 300ms idle timeout if progress did not reset it.
  assert.equal((await readExactly(socket, 8, 2000)).toString(), "abcdefgh");
  await closed(socket);
});

test("stalled half-closed connections are closed after the half-close idle timeout", async (t) => {
  const hub = await startFakeHub({ echoDelayMs: 500 });
  t.after(() => hub.close());
  const { manager } = managerFor(hub, { halfCloseIdleMs: 50, flushTimeoutMs: 30 });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;
  const socket = await connectLocal(opened.localPort);
  t.after(() => socket.destroy());
  socket.write(Buffer.from("stall"));
  socket.end();
  const started = Date.now();
  await closed(socket);
  assert.ok(Date.now() - started < 400);
});

test("streams large remote responses with backpressure and flushes before closing", async (t) => {
  const greeting = Buffer.alloc(600_000);
  for (let i = 0; i < greeting.length; i += 1) greeting[i] = i % 251;
  const hub = await startFakeHub({ greeting, closeAfterGreeting: true });
  t.after(() => hub.close());
  const { manager } = managerFor(hub);
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;
  const socket = await connectLocal(opened.localPort);
  t.after(() => socket.destroy());
  const received = await readExactly(socket, greeting.length, 5000);
  assert.equal(received.length, greeting.length);
  assert.equal(received.equals(greeting), true);
  await closed(socket);
});

test("a slow local reader with continuous drain completes a flush past the flush timeout", async (t) => {
  const chunks = [0, 1, 2].map((index) => Buffer.alloc(32_768, index + 1));
  const server = new FakeLocalServer();
  const hub = { url: new URL("https://hub.example/"), prefix: "" } as HubAddress;
  const manager = new DesktopPortTunnel({
    hub: () => hub,
    token: () => TOKEN,
    flushTimeoutMs: 150,
    createServer: () => server as unknown as Server,
    fetch: stubTunnelFetch(),
    webSocket: chunkedWebSocketFactory(chunks),
  });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;

  const socket = new FakeLocalSocket();
  t.after(() => socket.destroy());
  server.emit("connection", socket);
  await waitFor(() => socket.written.length === 1);
  await wait(20);
  assert.equal(socket.destroyed, false);
  // Each drain arrives 65ms apart, so the total flush (~215ms) exceeds flushTimeoutMs (150ms); every drain progress must
  // reset the stall timeout and flush the next queued chunk instead of aborting the connection.
  for (let index = 0; index < 3; index += 1) {
    await wait(65);
    socket.emit("drain");
  }
  await waitFor(() => socket.ended);
  assert.equal(socket.destroyed, false);
  assert.deepEqual(socket.written, chunks);
});

test("a completely stalled local flush is destroyed after the flush timeout", async (t) => {
  const chunks = [0, 1, 2].map((index) => Buffer.alloc(32_768, index + 1));
  const server = new FakeLocalServer();
  const hub = { url: new URL("https://hub.example/"), prefix: "" } as HubAddress;
  const manager = new DesktopPortTunnel({
    hub: () => hub,
    token: () => TOKEN,
    flushTimeoutMs: 60,
    createServer: () => server as unknown as Server,
    fetch: stubTunnelFetch(),
    webSocket: chunkedWebSocketFactory(chunks),
  });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;

  const socket = new FakeLocalSocket();
  t.after(() => socket.destroy());
  server.emit("connection", socket);
  await waitFor(() => socket.written.length === 1);
  const started = Date.now();
  await waitFor(() => socket.destroyed, 1000);
  assert.equal(socket.ended, false, "a stalled flush must be aborted rather than ended");
  assert.equal(socket.written.length, 1, "queued chunks must not be written after the stall timeout");
  assert.ok(Date.now() - started >= 40, "the stalled flush must wait near the flush timeout before destroying the socket");
});

test("aborts a connection whose remote-to-local queue exceeds the bound", async (t) => {
  const hub = { url: new URL("https://hub.example/"), prefix: "" } as HubAddress;
  const fetch: TunnelFetch = async (url) => {
    if (url === "https://hub.example/api/v1/machines") {
      return { ok: true, status: 200, json: async () => ({ machines: [{ id: "m1" }] }) };
    }
    if (url.endsWith("/ports/5173/open")) return { ok: true, status: 200, json: async () => ({ listening: true }) };
    if (url === "https://hub.example/api/v1/auth/url-sign") {
      return { ok: true, status: 200, json: async () => ({ urls: ["/api/v1/machines/m1/ports/5173/connect?sig=v1.x.y"] }) };
    }
    return { ok: false, status: 404, json: async () => ({}) };
  };
  const listeners = new Map<string, Array<(event: unknown) => void>>();
  let ready = 0;
  const fakeSocket = {
    binaryType: "",
    get readyState() { return ready; },
    bufferedAmount: 0,
    send() {},
    close() {
      ready = 3;
      for (const listener of listeners.get("close") ?? []) listener({});
    },
    addEventListener(type: string, listener: (event: unknown) => void) {
      const list = listeners.get(type) ?? [];
      list.push(listener);
      listeners.set(type, list);
    },
  } as unknown as TunnelWebSocket;
  const webSocket: TunnelWebSocketFactory = () => {
    queueMicrotask(() => {
      ready = 1;
      for (const listener of listeners.get("open") ?? []) listener({});
      for (let i = 0; i < 400; i += 1) {
        const chunk = Buffer.alloc(65_536, i);
        for (const listener of listeners.get("message") ?? []) {
          listener({ data: chunk.buffer.slice(chunk.byteOffset, chunk.byteOffset + chunk.byteLength) } as TunnelMessageEvent);
        }
      }
    });
    return fakeSocket;
  };
  const { manager } = managerFor({} as FakeHub, { hub: () => hub, fetch, webSocket });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;
  const socket = await connectLocal(opened.localPort);
  t.after(() => socket.destroy());
  // Drain without backpressure; the server must close the connection once its bounded remote queue overflows.
  socket.on("data", () => {});
  await closed(socket);
});

test("caps concurrent connections and survives an abnormal remote disconnect", async (t) => {
  const hub = await startFakeHub({ closeAfterFirstEcho: true });
  t.after(() => hub.close());
  const { manager } = managerFor(hub, { maxConnectionsPerTunnel: 1 });
  t.after(() => manager.closeAll());
  const opened = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(opened.ok, true);
  if (!opened.ok) return;

  const first = await connectLocal(opened.localPort);
  t.after(() => first.destroy());
  first.write(Buffer.from("one"));
  assert.equal((await readExactly(first, 3)).toString(), "one");
  await closed(first);

  // The tunnel stays usable after the remote end closes that stream.
  const second = await connectLocal(opened.localPort);
  t.after(() => second.destroy());
  second.write(Buffer.from("two"));
  assert.equal((await readExactly(second, 3)).toString(), "two");

  // A second simultaneous connection over the per-tunnel cap is refused.
  const third = await connectLocal(opened.localPort);
  t.after(() => third.destroy());
  await closed(third);

  second.destroy();
  await closed(second);
  await wait(30);
  const fourth = await connectLocal(opened.localPort);
  t.after(() => fourth.destroy());
  fourth.write(Buffer.from("four"));
  assert.equal((await readExactly(fourth, 4)).toString(), "four");
});

test("never logs or returns credentials, signed tokens or full URLs", async (t) => {
  const hub = await startFakeHub();
  t.after(() => hub.close());
  const original = {
    log: console.log,
    info: console.info,
    warn: console.warn,
    error: console.error,
    debug: console.debug,
  };
  const logged: string[] = [];
  for (const level of Object.keys(original) as Array<keyof typeof original>) {
    console[level] = (...args: unknown[]) => { logged.push(args.map((arg) => String(arg)).join(" ")); };
  }
  t.after(() => {
    console.log = original.log;
    console.info = original.info;
    console.warn = original.warn;
    console.error = original.error;
    console.debug = original.debug;
  });
  const { manager } = managerFor(hub);
  t.after(() => manager.closeAll());
  const result = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(result.ok, true);
  const serialized = JSON.stringify(result);
  assert.equal(serialized.includes(TOKEN), false);
  assert.equal(serialized.includes(SIGNED), false);
  if (result.ok) {
    const socket = await connectLocal(result.localPort);
    t.after(() => socket.destroy());
    socket.write(Buffer.from("secret-path?q=1#frag"));
    await readExactly(socket, 20);
  }
  const all = [...logged, serialized].join("\n");
  assert.equal(all.includes(TOKEN), false);
  assert.equal(all.includes("sig="), false);
  assert.equal(all.includes(SIGNED), false);
  // The fake hub's own request log proves the token stayed in the Authorization header, never in a URL.
  assert.equal(hub.upgrades.every((url) => !url.includes(TOKEN) && !url.includes("token=")), true);
});

test("works with an injected WebSocket factory that reports socket errors and binary frames", async (t) => {
  const hub = { url: new URL("https://hub.example/"), prefix: "" } as HubAddress;
  const fetch: TunnelFetch = async (url, init) => {
    if (url === "https://hub.example/api/v1/machines") {
      return { ok: true, status: 200, json: async () => ({ machines: [{ id: "m1" }] }) };
    }
    if (url.endsWith("/ports/5173/open")) return { ok: true, status: 200, json: async () => ({ listening: true }) };
    if (url === "https://hub.example/api/v1/auth/url-sign") {
      assert.equal(init.headers.Authorization, `Bearer ${TOKEN}`);
      return { ok: true, status: 200, json: async () => ({ urls: ["/api/v1/machines/m1/ports/5173/connect?sig=v1.x.y"] }) };
    }
    return { ok: false, status: 404, json: async () => ({}) };
  };
  let createdURL = "";
  let ready = 0;
  const listeners = new Map<string, Array<(event: unknown) => void>>();
  const fakeSocket = {
    binaryType: "",
    get readyState() { return ready; },
    bufferedAmount: 0,
    send() {},
    close() {
      ready = 3;
      for (const listener of listeners.get("close") ?? []) listener({});
    },
    addEventListener(type: string, listener: (event: unknown) => void) {
      const list = listeners.get(type) ?? [];
      list.push(listener);
      listeners.set(type, list);
    },
  } as unknown as TunnelWebSocket;
  const webSocket: TunnelWebSocketFactory = (url, protocols) => {
    createdURL = url;
    assert.deepEqual(protocols, ["binary"]);
    queueMicrotask(() => {
      ready = 1;
      for (const listener of listeners.get("open") ?? []) listener({});
      for (const listener of listeners.get("message") ?? []) listener({ data: new Uint8Array([65, 66]).buffer } as TunnelMessageEvent);
    });
    return fakeSocket;
  };
  const { manager } = managerFor({} as FakeHub, {
    hub: () => hub,
    fetch,
    webSocket,
  });
  t.after(() => manager.closeAll());
  const result = await manager.open({ machineId: "m1", port: 5173 });
  assert.equal(result.ok, true);
  if (!result.ok) return;
  const socket = await connectLocal(result.localPort);
  t.after(() => socket.destroy());
  assert.equal((await readExactly(socket, 2)).toString(), "AB");
  assert.equal(createdURL, "wss://hub.example/api/v1/machines/m1/ports/5173/connect?sig=v1.x.y");
});
