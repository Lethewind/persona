import { createHash, randomBytes, timingSafeEqual } from "node:crypto";
import type { Socket } from "node:net";
import type {
  DesktopTerminalLocal, DesktopTerminalLocalFrame, DesktopTerminalLocalTarget,
} from "../../spec/desktop-bridge.js";
import { TerminalNodePathError } from "./terminal-node-path.js";

type Reply<Method extends keyof DesktopTerminalLocal> = Awaited<ReturnType<DesktopTerminalLocal[Method]>>;
export type TerminalLocalEnd =
  | "not_local" | "unavailable" | "unsupported" | "denied" | "timeout"
  | "mismatch" | "closed" | "protocol_error" | "overflow";
export type TerminalNodeConnect = (signal: AbortSignal) => Promise<Socket>;

export const TERMINAL_LOCAL_VIEWERS = 64;
const LEASE_MS = 15_000;
const MAX_LINE = 256 * 1024; // Includes the LF, as in Core.
const MAX_QUEUED_BYTES = 1024 * 1024;
const MAX_QUEUED_FRAMES = 64;
const MAX_BATCH_FRAMES = 16;

export function terminalConfirmFailure(reason?: TerminalLocalEnd): Extract<Reply<"confirm">, { ok: false }> {
  if (reason === undefined) return { ok: false, reason: "invalid_handle" };
  if (reason === "mismatch" || reason === "denied" || reason === "timeout") return { ok: false, reason };
  return { ok: false, reason: "closed" };
}

function record(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
}

function identifier(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.length <= 1024 && !/[\p{Cc}\p{Z}]/u.test(value);
}

export function terminalLocalTarget(value: unknown): DesktopTerminalLocalTarget | undefined {
  const target = record(value);
  if (!target || !identifier(target.machineId) || !identifier(target.sessionId)) return;
  const { machineId, sessionId, paneAddress } = target;
  if (Object.keys(target).some(key => key !== "machineId" && key !== "sessionId" && key !== "paneAddress")) return;
  if (paneAddress !== undefined && (!identifier(paneAddress) ||
      (sessionId.startsWith("pane:") && sessionId !== `pane:${paneAddress}`))) return;
  return { machineId, sessionId };
}

function terminalSecret(value: unknown): Buffer | undefined {
  if (typeof value !== "string" || value.length !== 43) return;
  const bytes = Buffer.from(value, "base64url");
  return bytes.length === 32 && bytes.toString("base64url") === value ? bytes : undefined;
}

function positiveInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function terminalFrame(value: Record<string, unknown>, sessionId: string): DesktopTerminalLocalFrame | undefined {
  const { session_id, epoch, seq, full, cols, rows, data } = value;
  if (Object.keys(value).length !== 7 || session_id !== sessionId || !identifier(epoch) ||
      !positiveInteger(seq) || typeof full !== "boolean" || !positiveInteger(cols) || !positiveInteger(rows) ||
      typeof data !== "string" || Buffer.from(data, "base64").toString("base64") !== data) return;
  return { epoch, seq, full, cols, rows, data };
}

/** Node messages are LF-delimited UTF-8 JSON. Accumulate at most one partial line. */
function receiveLines(
  socket: Socket,
  limit: number,
  receive: (value: Record<string, unknown>, bytes: number) => void,
  stop: (reason: TerminalLocalEnd) => void,
): void {
  if (socket.destroyed) {
    stop("closed");
    return;
  }
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let fragment: Buffer | undefined;
  let length = 0;
  socket.on("error", () => stop("closed"));
  socket.once("close", () => stop("closed"));
  socket.once("end", () => stop(length === 0 ? "closed" : "protocol_error"));
  socket.on("data", (chunk: Buffer) => {
    let start = 0;
    while (start < chunk.length && !socket.destroyed) {
      const newline = chunk.indexOf(10, start);
      const piece = chunk.subarray(start, newline === -1 ? chunk.length : newline);
      const buffered = length;
      length += piece.length;
      if (length >= limit) {
        stop("overflow");
        return;
      }
      if (newline === -1 || buffered !== 0) {
        fragment ??= Buffer.allocUnsafe(limit);
        piece.copy(fragment, buffered);
      }
      if (newline === -1) return;
      const line = buffered && fragment ? fragment.subarray(0, length) : piece;
      let message: Record<string, unknown> | undefined;
      try {
        message = record(JSON.parse(decoder.decode(line)));
      } catch {
        // An invalid UTF-8 or JSON line ends the stream.
      }
      if (!message) {
        stop("protocol_error");
        return;
      }
      const wireBytes = length + 1;
      length = 0;
      receive(message, wireBytes);
      start = newline + 1;
    }
  });
}

async function ping(connect: TerminalNodeConnect, signal: AbortSignal): Promise<Record<string, unknown> | undefined> {
  const socket = await connect(signal);
  if (signal.aborted) {
    socket.destroy();
    return;
  }
  return new Promise(resolve => {
    let settled = false;
    const finish = (reply?: Record<string, unknown>) => {
      if (settled) return;
      settled = true;
      signal.removeEventListener("abort", aborted);
      socket.destroy();
      resolve(reply);
    };
    const aborted = () => finish();
    signal.addEventListener("abort", aborted, { once: true });
    receiveLines(socket, 16 * 1024, reply => finish(reply), () => finish());
    if (settled) return;
    try {
      socket.write('{"kind":"ping"}\n');
    } catch {
      finish();
    }
  });
}

/** Identity from the installed service only. A standby node cannot vouch for a local file or terminal. */
export async function localNodeMachineId(connect: TerminalNodeConnect, signal: AbortSignal): Promise<string | undefined> {
  const pong = await ping(connect, signal);
  if (!signal.aborted && pong?.ok === true && pong.standby !== true && identifier(pong.machine_id)) return pong.machine_id;
  return undefined;
}

/** One renderer reservation. Node owns the renewable lease once admission is confirmed. */
export class TerminalLocalConnection {
  private readonly abort = new AbortController();
  private timer: ReturnType<typeof setTimeout> | undefined;
  private socket: Socket | undefined;
  private phase: "opening" | "proof" | "confirm" | "stream" = "opening";
  private digest: Buffer | undefined;
  private failure: TerminalLocalEnd | undefined;
  private wake: (() => void) | undefined;
  private confirming = false;
  private reading = false;
  private readonly frames: { frame: DesktopTerminalLocalFrame; bytes: number }[] = [];
  private queuedBytes = 0;

  constructor(
    private readonly target: DesktopTerminalLocalTarget,
    private readonly connect: TerminalNodeConnect,
    private readonly onClosed: (reason: TerminalLocalEnd) => void,
  ) {}

  async prepare(handle: string): Promise<Reply<"prepare">> {
    const { signal } = this.abort;
    this.armDeadline();
    try {
      const machineId = await localNodeMachineId(this.connect, signal);
      if (signal.aborted || !machineId) return this.failPrepare();
      if (machineId !== this.target.machineId) return this.failPrepare("not_local");

      const nonce = randomBytes(32).toString("base64url");
      const socket = await this.connect(signal);
      if (signal.aborted) {
        socket.destroy();
        return this.failPrepare();
      }
      this.socket = socket;
      receiveLines(socket, MAX_LINE, (message, bytes) => this.receive(message, bytes), reason => this.close(reason));
      if (!this.failure) {
        socket.write(JSON.stringify({ kind: "terminal.output.open", input: { nonce } }) + "\n");
      }
      if (!this.failure && this.phase === "opening") await this.waitForChange();
      if (this.failure) return this.failPrepare();
      return { ok: true, handle, nonce, machineId };
    } catch (error) {
      if (!this.failure && error instanceof TerminalNodePathError) {
        if (error.reason === "unsafe_socket") return this.failPrepare("denied");
        if (error.reason === "unsupported_platform") return this.failPrepare("unsupported");
      }
      return this.failPrepare();
    }
  }

  async confirm(commitment: unknown): Promise<Reply<"confirm">> {
    if (this.failure) return terminalConfirmFailure(this.failure);
    if (this.confirming || (this.phase !== "proof" && this.phase !== "confirm")) {
      return { ok: false, reason: "denied" };
    }
    const expected = terminalSecret(commitment);
    if (!expected) {
      this.close("mismatch");
      return terminalConfirmFailure("mismatch");
    }
    this.confirming = true;
    if (this.phase === "proof") await this.waitForChange();
    this.confirming = false;
    if (this.failure) return terminalConfirmFailure(this.failure);
    if (!this.digest || !timingSafeEqual(this.digest, expected)) {
      this.close("mismatch");
      return terminalConfirmFailure("mismatch");
    }
    this.digest = undefined;
    this.phase = "stream";
    clearTimeout(this.timer);
    return { ok: true };
  }

  async read(): Promise<Reply<"read">> {
    if (this.failure) return { frames: [], closed: true, reason: this.failure };
    if (this.phase !== "stream") return { frames: [], reason: "not_confirmed" };
    if (this.reading) return { frames: [], reason: "read_in_flight" };
    this.reading = true;
    try {
      await (this.frames.length === 0 ? this.waitForChange() : undefined);
      if (this.failure) return { frames: [], closed: true, reason: this.failure };
      const frames: DesktopTerminalLocalFrame[] = [];
      let bytes = 0;
      for (const entry of this.frames) {
        if (frames.length === MAX_BATCH_FRAMES || bytes + entry.bytes > MAX_LINE) break;
        frames.push(entry.frame);
        bytes += entry.bytes;
      }
      this.frames.splice(0, frames.length);
      this.queuedBytes -= bytes;
      return { frames };
    } finally {
      this.reading = false;
    }
  }

  close(reason: TerminalLocalEnd = "closed"): void {
    if (this.failure) return;
    this.failure = reason;
    clearTimeout(this.timer);
    this.abort.abort();
    this.socket?.destroy();
    this.digest = undefined;
    this.frames.length = 0;
    this.queuedBytes = 0;
    this.changed();
    this.onClosed(reason);
  }

  private failPrepare(reason = this.failure ?? "unavailable"): Reply<"prepare"> {
    this.close(reason);
    switch (reason) {
      case "denied":
      case "not_local":
      case "unsupported":
      case "timeout":
        return { ok: false, reason };
      default:
        return { ok: false, reason: "unavailable" };
    }
  }

  private armDeadline(): void {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.close("timeout"), LEASE_MS);
    this.timer.unref();
  }

  private waitForChange(): Promise<void> {
    if (this.failure) return Promise.resolve();
    return new Promise(resolve => { this.wake = resolve; });
  }

  private changed(): void {
    const wake = this.wake;
    this.wake = undefined;
    wake?.();
  }

  private receive(message: Record<string, unknown>, bytes: number): void {
    if (this.phase === "opening") {
      if (message.pending !== true || Object.keys(message).length !== 1) {
        this.close("unavailable");
        return;
      }
      this.phase = "proof";
      this.armDeadline();
      this.changed();
      return;
    }
    if (this.phase === "proof") {
      const proof = terminalSecret(message.proof);
      if (!proof || !identifier(message.machine_id) || message.lease_ms !== LEASE_MS || Object.keys(message).length !== 3) {
        this.close("protocol_error");
        return;
      }
      if (message.machine_id !== this.target.machineId) {
        this.close("mismatch");
        return;
      }
      this.digest = createHash("sha256").update(proof).digest();
      this.phase = "confirm";
      this.armDeadline();
      this.changed();
      return;
    }
    const frame = terminalFrame(message, this.target.sessionId);
    if (!frame) {
      this.close("protocol_error");
      return;
    }
    if (this.frames.length === MAX_QUEUED_FRAMES || this.queuedBytes + bytes > MAX_QUEUED_BYTES) {
      this.close("overflow");
      return;
    }
    this.frames.push({ frame, bytes });
    this.queuedBytes += bytes;
    if (this.phase === "stream") this.changed();
  }
}
