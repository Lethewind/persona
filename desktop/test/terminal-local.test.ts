import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { EventEmitter } from "node:events";
import { readFile } from "node:fs/promises";
import type { Socket } from "node:net";
import test from "node:test";
import { runInNewContext } from "node:vm";
import type { BrowserWindow } from "electron";
import ts from "typescript";
import type { DesktopBridge, DesktopTerminalLocal } from "../../spec/desktop-bridge.js";
import { installTerminalLocalIPC } from "../src/terminal-local-ipc.js";
import { TerminalLocalConnection, localNodeMachineId } from "../src/terminal-local.js";
import { parseHubAddress } from "../src/urls.js";

const hub = parseHubAddress("https://example.com/hub/");
const target = { machineId: "fixture-machine", sessionId: "pane:fixture-pane", paneAddress: "fixture-pane" };
const outputFrame = { epoch: "fixture", seq: 9, full: false, cols: 100, rows: 40, data: "YQ==" };
const frame = { session_id: target.sessionId, ...outputFrame };
const proofBytes = Buffer.alloc(32, 17);
const proof = { proof: proofBytes.toString("base64url"), machine_id: target.machineId, lease_ms: 15_000 };
const commitment = createHash("sha256").update(proofBytes).digest("base64url");
const line = (value: unknown) => JSON.stringify(value) + "\n";

class FixtureSocket extends EventEmitter {
  destroyed = false;
  requests: unknown[] = [];
  constructor(private readonly reply: unknown) { super(); }
  write(data: string): void {
    assert.ok(data.endsWith("\n"));
    this.requests.push(JSON.parse(data));
    if (this.reply !== undefined) queueMicrotask(() => this.send(line(this.reply)));
  }
  send(data: string | Buffer): void {
    if (!this.destroyed) this.emit("data", Buffer.from(data));
  }
  destroy(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    queueMicrotask(() => this.emit("close"));
  }
}

function windowFixture(t: test.TestContext, options: { ping?: unknown; pending?: boolean } = {}) {
  const sockets: FixtureSocket[] = [];
  const handlers = new Map<string, (event: unknown, ...args: unknown[]) => Promise<unknown>>();
  const frame = { url: hub.url.href, origin: hub.url.origin, parent: null, detached: false };
  const contents = Object.assign(new EventEmitter(), {
    mainFrame: frame,
    getURL: () => frame.url,
    isDestroyed: () => false,
    isLoadingMainFrame: () => false,
    ipc: {
      handle: (channel: string, handler: (event: unknown, ...args: unknown[]) => Promise<unknown>) => handlers.set(channel, handler),
      removeHandler: (channel: string) => handlers.delete(channel),
    },
  });
  const window = Object.assign(new EventEmitter(), { webContents: contents, isDestroyed: () => false });
  const dispose = installTerminalLocalIPC(window as unknown as BrowserWindow, hub, async () => {
    const reply = sockets.length === 0
      ? options.ping ?? { ok: true, machine_id: target.machineId }
      : options.pending === false ? undefined : { pending: true };
    const socket = new FixtureSocket(reply);
    sockets.push(socket);
    return socket as unknown as Socket;
  });
  t.after(dispose);
  contents.emit("did-navigate");

  const event = { sender: contents, senderFrame: frame };
  const invoke = (method: keyof DesktopTerminalLocal, args: unknown[], sender: unknown = event) => {
    const handler = handlers.get(`desktop:terminal-local-${method}`);
    assert.ok(handler);
    return handler(sender, ...args);
  };
  const bridge: DesktopTerminalLocal = {
    prepare: value => invoke("prepare", [value]) as ReturnType<DesktopTerminalLocal["prepare"]>,
    confirm: (handle, value) => invoke("confirm", [handle, value]) as ReturnType<DesktopTerminalLocal["confirm"]>,
    read: handle => invoke("read", [handle]) as ReturnType<DesktopTerminalLocal["read"]>,
    close: handle => invoke("close", [handle]) as ReturnType<DesktopTerminalLocal["close"]>,
  };
  return { window, contents, event, invoke, bridge, sockets, frame, handlers };
}

async function prepare(fixture: ReturnType<typeof windowFixture>) {
  const result = await fixture.bridge.prepare(target);
  assert.ok(result.ok, JSON.stringify(result));
  const [ping, stream] = fixture.sockets;
  assert.ok(ping && stream);
  assert.deepEqual(ping.requests, [{ kind: "ping" }]);
  assert.equal(ping.destroyed, true);
  assert.deepEqual(stream.requests, [{ kind: "terminal.output.open", input: { nonce: result.nonce } }]);
  assert.equal(Buffer.from(result.nonce, "base64url").length, 32);
  assert.equal(result.machineId, target.machineId);
  return { handle: result.handle, stream };
}

test("sandboxed CommonJS preload calls only the four fixed terminal channels", async () => {
  const source = await readFile(new URL("../../src/preload.cts", import.meta.url), "utf8");
  const { outputText } = ts.transpileModule(source, {
    fileName: "preload.cts",
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2023 },
  });
  assert.match(source, /satisfies DesktopBridge/);
  for (const [platform, isMainFrame] of [["darwin", true], ["darwin", false], ["win32", true]]) {
    const calls: unknown[][] = [];
    let bridge: DesktopBridge | undefined;
    runInNewContext(outputText, {
      exports: {},
      process: { platform, isMainFrame },
      require(name: string) {
        assert.equal(name, "electron");
        return {
          contextBridge: { exposeInMainWorld(key: string, value: DesktopBridge) {
            assert.equal(key, "personaDesktop");
            bridge = value;
          } },
          ipcRenderer: {
            send() {},
            sendSync: () => undefined,
            invoke: async (...args: unknown[]) => { calls.push(args); },
          },
        };
      },
    });
    assert.ok(bridge);
    assert.equal(bridge.version, 1);
    assert.equal("machineId" in bridge, false);
    const terminal = bridge.terminalLocal;
    if (platform !== "darwin" || !isMainFrame) {
      assert.equal(terminal, undefined);
      continue;
    }
    assert.ok(terminal);
    assert.deepEqual(Object.keys(terminal).sort(), ["close", "confirm", "prepare", "read"]);
    await terminal.prepare(target);
    await terminal.confirm("handle", commitment);
    await terminal.read("handle");
    await terminal.close("handle");
    assert.deepEqual(calls, [
      ["desktop:terminal-local-prepare", target], ["desktop:terminal-local-confirm", "handle", commitment],
      ["desktop:terminal-local-read", "handle"], ["desktop:terminal-local-close", "handle"],
    ]);
  }
});

test("every entry rejects a different window, iframe, opaque origin, or sibling prefix", async t => {
  const { frame, event, invoke, sockets } = windowFixture(t);
  const denied = async (sender: unknown) => {
    assert.deepEqual(await invoke("prepare", [target], sender), { ok: false, reason: "denied" });
    assert.deepEqual(await invoke("confirm", ["handle", commitment], sender), { ok: false, reason: "denied" });
    assert.deepEqual(await invoke("read", ["handle"], sender), { frames: [], closed: true, reason: "denied" });
    assert.equal(await invoke("close", ["handle"], sender), undefined);
  };
  await denied({ ...event, sender: {} });
  await denied({ ...event, senderFrame: { ...frame, parent: frame } });
  await denied({ ...event, senderFrame: null });
  frame.origin = "null";
  await denied(event);
  frame.origin = hub.url.origin;
  for (const url of ["https://other.example/hub/", "https://example.com/hub-other/", "https://example.com/hub/%252foutside"]) {
    frame.url = url;
    await denied(event);
  }
  assert.equal(sockets.length, 0);
});

test("an old document cannot receive an async reply even when Electron reuses the same frame and URL", async t => {
  const fixture = windowFixture(t, { pending: false });
  const pending = fixture.bridge.prepare(target);
  await new Promise<void>(resolve => setImmediate(resolve));
  const opening = fixture.sockets[1];
  assert.ok(opening);
  opening.send(line({ pending: true }));
  fixture.contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
  fixture.contents.emit("did-navigate");
  assert.deepEqual(await pending, { ok: false, reason: "denied" });
  assert.ok(opening.destroyed);
});

test("an unavailable local machine ID or a remote target never opens an output socket", async t => {
  for (const ping of [{ ok: true, standby: true }, { ok: true }, { ok: false }]) {
    const fixture = windowFixture(t, { ping });
    assert.deepEqual(await fixture.bridge.prepare(target), { ok: false, reason: "unavailable" });
    assert.equal(fixture.sockets.length, 1);
  }
  const wrongTarget = windowFixture(t);
  assert.deepEqual(await wrongTarget.bridge.prepare({ ...target, machineId: "different" }), { ok: false, reason: "not_local" });
  assert.equal(wrongTarget.sockets.length, 1);
  assert.deepEqual(wrongTarget.sockets[0]?.requests, [{ kind: "ping" }]);
});

test("a different proof machine produces a mismatch and closes the socket", async t => {
  const fixture = windowFixture(t);
  const { handle, stream } = await prepare(fixture);
  stream.send(line({ ...proof, machine_id: "different" }));
  assert.deepEqual(await fixture.bridge.confirm(handle, commitment), { ok: false, reason: "mismatch" });
  assert.equal(stream.destroyed, true);
});

test("a pending prepare or confirm reports timeout and releases its output socket", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const opening = windowFixture(t, { pending: false });
  const pending = opening.bridge.prepare(target);
  await new Promise<void>(resolve => setImmediate(resolve));
  const reserved = windowFixture(t);
  const { handle, stream } = await prepare(reserved);
  const confirming = reserved.bridge.confirm(handle, commitment);
  t.mock.timers.tick(15_000);
  assert.deepEqual(await pending, { ok: false, reason: "timeout" });
  assert.deepEqual(await confirming, { ok: false, reason: "timeout" });
  assert.equal(opening.sockets[1]?.destroyed, true);
  assert.equal(stream.destroyed, true);
});

test("proof stays in main, and mismatched or malformed commitments close the socket", async t => {
  for (const invalid of [Buffer.alloc(32, 9).toString("base64url"), commitment + "="]) {
    const fixture = windowFixture(t);
    const { handle, stream } = await prepare(fixture);
    stream.send(line(proof) + line(frame));
    assert.deepEqual(await fixture.bridge.read(handle), { frames: [], reason: "not_confirmed" });
    assert.deepEqual(await fixture.bridge.confirm(handle, invalid), { ok: false, reason: "mismatch" });
    assert.equal(stream.destroyed, true);
  }
});

test("reads are single-flight and preserve exact batched frames across line splits and epochs", async t => {
  const fixture = windowFixture(t);
  const { handle, stream } = await prepare(fixture);
  const confirmed = fixture.bridge.confirm(handle, commitment);
  const encoded = line(proof);
  stream.send(encoded.slice(0, 7));
  stream.send(encoded.slice(7));
  assert.deepEqual(await confirmed, { ok: true });
  const first = fixture.bridge.read(handle);
  assert.deepEqual(await fixture.bridge.read(handle), { frames: [], reason: "read_in_flight" });
  const rebuilt = { ...outputFrame, epoch: "new-epoch", seq: 1, full: true, data: "" };
  const frames = [outputFrame, rebuilt, ...Array.from({ length: 16 }, (_, index) => ({ ...rebuilt, seq: index + 2, full: false }))];
  stream.send(frames.map(value => line({ session_id: target.sessionId, ...value })).join(""));
  assert.deepEqual(await first, { frames: frames.slice(0, 16) });
  assert.deepEqual(await fixture.bridge.read(handle), { frames: frames.slice(16) });
  const waiting = fixture.bridge.read(handle);
  await fixture.bridge.close(handle);
  await fixture.bridge.close(handle);
  assert.equal(stream.destroyed, true);
  const closed = { frames: [], closed: true, reason: "closed" };
  assert.deepEqual(await waiting, closed);
  assert.deepEqual(await fixture.bridge.read(handle), closed);
  assert.deepEqual(await fixture.bridge.confirm(handle, commitment), { ok: false, reason: "closed" });
});

test("the read batch also stops at its byte limit", async t => {
  const fixture = windowFixture(t);
  const { handle, stream } = await prepare(fixture);
  const large = { ...outputFrame, data: Buffer.alloc(150_000).toString("base64") };
  const next = { ...large, seq: large.seq + 1 };
  stream.send(line(proof) + line({ session_id: target.sessionId, ...large }) + line({ session_id: target.sessionId, ...next }));
  assert.deepEqual(await fixture.bridge.confirm(handle, commitment), { ok: true });
  assert.deepEqual(await fixture.bridge.read(handle), { frames: [large] });
  assert.deepEqual(await fixture.bridge.read(handle), { frames: [next] });
});

test("oversized or malformed frames and queue overflow discard pending output", async t => {
  const invalidStreams = [
    { bytes: "x".repeat(256 * 1024), reason: "overflow" },
    { bytes: line(frame).repeat(65), reason: "overflow" },
    { bytes: line({ ...frame, data: Buffer.alloc(150_000).toString("base64") }).repeat(6), reason: "overflow" },
    { bytes: line({ ...frame, session_id: "other" }), reason: "protocol_error" },
    { bytes: line({ ...frame, data: "YR==" }), reason: "protocol_error" },
    { bytes: line({ ...frame, seq: 0 }), reason: "protocol_error" },
    { bytes: line({ ...frame, cols: -1 }), reason: "protocol_error" },
    { bytes: line({ ...frame, unexpected: true }), reason: "protocol_error" },
    { bytes: Buffer.from([0xc0, 0x0a]), reason: "protocol_error" },
  ];
  for (const { bytes, reason } of invalidStreams) {
    const fixture = windowFixture(t);
    const { handle, stream } = await prepare(fixture);
    stream.send(line(proof));
    assert.deepEqual(await fixture.bridge.confirm(handle, commitment), { ok: true });
    stream.send(line(frame));
    stream.send(bytes);
    assert.deepEqual(await fixture.bridge.read(handle), { frames: [], closed: true, reason });
    assert.ok(stream.destroyed);
  }
});

test("navigation, crash, and window close cancel outstanding reads and release sockets", async t => {
  for (const retire of ["navigate", "leave_prefix", "crash", "close", "closed"]) {
    const fixture = windowFixture(t);
    const { handle, stream } = await prepare(fixture);
    stream.send(line(proof));
    assert.deepEqual(await fixture.bridge.confirm(handle, commitment), { ok: true });
    const reading = fixture.bridge.read(handle);
    fixture.contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: true });
    assert.equal(stream.destroyed, false);
    if (retire === "navigate") {
      fixture.contents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
    } else if (retire === "leave_prefix") {
      fixture.frame.url = new URL("/outside", hub.url).href;
      fixture.contents.emit("did-navigate-in-page", {}, fixture.frame.url, true);
    } else if (retire === "crash") {
      fixture.contents.emit("render-process-gone");
    } else {
      fixture.window.emit(retire);
    }
    assert.ok(stream.destroyed);
    assert.deepEqual(await reading, { frames: [], closed: true, reason: "denied" });
    if (retire === "closed") assert.equal(fixture.handlers.size, 0);
  }
});

test("prepare settles promptly when socket closes or replies synchronously during write", async () => {
  const raceTimeout = async <T>(promise: Promise<T>): Promise<{ settled: true; value: T } | { settled: false }> => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    try {
      return await Promise.race([
        promise.then(value => ({ settled: true as const, value })),
        new Promise<{ settled: false }>(resolve => {
          timer = setTimeout(() => resolve({ settled: false }), 200);
          timer.unref?.();
        }),
      ]);
    } finally {
      clearTimeout(timer);
    }
  };

  // Case 1: socket.write synchronously triggers an error/close before waitForChange() runs.
  let callIndex = 0;
  const closedConn = new TerminalLocalConnection(
    target,
    async () => {
      if (callIndex++ === 0) return new FixtureSocket({ ok: true, machine_id: target.machineId }) as unknown as Socket;
      const sock = new EventEmitter() as EventEmitter & { destroyed: boolean; write: () => void; destroy: () => void };
      sock.destroyed = false;
      sock.destroy = () => { sock.destroyed = true; };
      sock.write = () => { sock.emit("error", new Error("EPIPE")); };
      return sock as unknown as Socket;
    },
    () => {},
  );
  const syncErrorOutcome = await raceTimeout(closedConn.prepare("h-sync-error"));
  closedConn.close();
  assert.equal(syncErrorOutcome.settled, true, "prepare() must not hang when socket.write synchronously emits error/close");
  assert.deepEqual(syncErrorOutcome.value, { ok: false, reason: "unavailable" });

  // Case 2: socket.write synchronously delivers {"pending":true} before waitForChange() runs.
  callIndex = 0;
  const syncReplyConn = new TerminalLocalConnection(
    target,
    async () => {
      if (callIndex++ === 0) return new FixtureSocket({ ok: true, machine_id: target.machineId }) as unknown as Socket;
      const sock = new EventEmitter() as EventEmitter & { destroyed: boolean; write: () => void; destroy: () => void };
      sock.destroyed = false;
      sock.destroy = () => { sock.destroyed = true; };
      sock.write = () => { sock.emit("data", Buffer.from(line({ pending: true }))); };
      return sock as unknown as Socket;
    },
    () => {},
  );
  const syncReplyOutcome = await raceTimeout(syncReplyConn.prepare("h-sync-reply"));
  syncReplyConn.close();
  assert.equal(syncReplyOutcome.settled, true, "prepare() must not hang when socket.write synchronously delivers pending");
  assert.equal(syncReplyOutcome.value.ok, true);
});

test("localNodeMachineId cleans up socket and settles when ping write throws or socket is already destroyed", async () => {
  const controller = new AbortController();
  const throwingSocket = new EventEmitter() as EventEmitter & { destroyed: boolean; write: () => void; destroy: () => void };
  throwingSocket.destroyed = false;
  throwingSocket.destroy = () => { throwingSocket.destroyed = true; };
  throwingSocket.write = () => { throw new Error("write failed"); };

  const threwResult = await localNodeMachineId(async () => throwingSocket as unknown as Socket, controller.signal);
  assert.equal(threwResult, undefined);
  assert.equal(throwingSocket.destroyed, true, "ping must destroy socket when write throws synchronously");

  const alreadyDestroyed = new EventEmitter() as EventEmitter & { destroyed: boolean; write: () => void; destroy: () => void };
  alreadyDestroyed.destroyed = true;
  alreadyDestroyed.destroy = () => {};
  alreadyDestroyed.write = () => {};

  let timer: ReturnType<typeof setTimeout> | undefined;
  const destroyedOutcome = await Promise.race([
    localNodeMachineId(async () => alreadyDestroyed as unknown as Socket, controller.signal).then(value => ({ settled: true as const, value })),
    new Promise<{ settled: false }>(resolve => {
      timer = setTimeout(() => resolve({ settled: false }), 200);
      timer.unref?.();
    }),
  ]);
  clearTimeout(timer);
  assert.equal(destroyedOutcome.settled, true, "ping must not hang on an already-destroyed socket");
  assert.equal(destroyedOutcome.value, undefined);
});
