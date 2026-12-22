import { ARDExchangeState, RFBARDReply, RFBAuth, RFBCredentials } from './RFBAuth';
import { RFBFramebuffer, RFBRegion } from './RFBFramebuffer';
import { RFBZRLE } from './RFBZRLE';
import { util } from '@kit.ArkTS';

const MAX_READ_BYTES: number = 72 * 1024 * 1024;
const INITIAL_QUEUE_LIMIT: number = 8 * 1024 * 1024;
const MAX_INFLATED_BYTES: number = 72 * 1024 * 1024;
const MAX_RECTS: number = 4096;
const MAX_TEXT_BYTES: number = 1024 * 1024;
const MAX_REASON_BYTES: number = 4096;
const MAX_SCREENS: number = 64;

export interface RFBTransport {
  sendBinary(bytes: ArrayBuffer, replaceQueuedMotion?: boolean): boolean;
  close(): void;
}

export interface RFBInflater {
  inflate(compressed: Uint8Array, outputLimit: number): Promise<Uint8Array>;
  close(): void;
}

export class RFBScreenInfo {
  id: number = 0;
  x: number = 0;
  y: number = 0;
  width: number = 0;
  height: number = 0;
  constructor(id: number, x: number, y: number, width: number, height: number) {
    this.id = id; this.x = x; this.y = y; this.width = width; this.height = height;
  }
}

export class RFBCursor {
  width: number = 0;
  height: number = 0;
  hotX: number = 0;
  hotY: number = 0;
  pixels: Uint8Array = new Uint8Array(0);
  constructor(width: number, height: number, hotX: number, hotY: number, pixels: Uint8Array) {
    this.width = width; this.height = height; this.hotX = hotX; this.hotY = hotY; this.pixels = pixels;
  }
}

class RFBIssue extends Error {
  code: string = '';
  detail: string = '';
  constructor(code: string, detail: string = '') { super(code); this.code = code; this.detail = detail; }
}

/** Buffers WebSocket messages as one ordered TCP byte stream, consuming large RFB payloads incrementally. */
class RFBReader {
  private buffer = new Uint8Array(4096);
  private first: number = 0;
  private queued: number = 0;
  private limit: number = INITIAL_QUEUE_LIMIT;
  private waiter: (() => void) | undefined;
  private closed: boolean = false;

  desktopSize(w: number, h: number): void {
    // A relay can deliver one whole update while the previous rectangle is decoding.
    this.limit = Math.min(MAX_READ_BYTES, Math.max(INITIAL_QUEUE_LIMIT, w * h * 4 + 65536));
  }

  push(input: ArrayBuffer): void {
    if (this.closed || !input.byteLength) return;
    const size = this.queued + input.byteLength;
    if (input.byteLength > 1024 * 1024 || size > this.limit) throw new RFBIssue('unsupported', 'rfb_input_limit');
    if (size > this.buffer.length) {
      const next = new Uint8Array(Math.min(this.limit, Math.max(size, this.buffer.length * 2)));
      this.copyTo(next, 0, this.queued);
      this.first = 0;
      this.buffer = next;
    }
    const bytes = new Uint8Array(input);
    const end = (this.first + this.queued) % this.buffer.length;
    const take = Math.min(bytes.length, this.buffer.length - end);
    this.buffer.set(bytes.subarray(0, take), end);
    if (take < bytes.length) this.buffer.set(bytes.subarray(take));
    this.queued = size;
    const wake = this.waiter;
    this.waiter = undefined;
    wake?.();
  }

  private copyTo(dst: Uint8Array, offset: number, length: number): void {
    const take = Math.min(length, this.buffer.length - this.first);
    dst.set(this.buffer.subarray(this.first, this.first + take), offset);
    if (take < length) dst.set(this.buffer.subarray(0, length - take), offset + take);
  }

  close(): void {
    this.closed = true;
    this.queued = 0;
    this.buffer = new Uint8Array(0);
    const wake = this.waiter;
    this.waiter = undefined;
    wake?.();
  }

  async bytes(length: number): Promise<Uint8Array> {
    if (!Number.isInteger(length) || length < 0 || length > MAX_READ_BYTES) throw new RFBIssue('unsupported', 'rfb_input_limit');
    const output = new Uint8Array(length);
    let written = 0;
    while (written < length) {
      if (this.closed) throw new RFBIssue('connection_lost');
      if (!this.queued) {
        await new Promise<void>((resolve) => { this.waiter = resolve; });
        continue;
      }
      const take = Math.min(this.queued, length - written);
      this.copyTo(output, written, take);
      this.first = (this.first + take) % this.buffer.length;
      this.queued -= take;
      written += take;
    }
    return output;
  }

  async u8(): Promise<number> { return (await this.bytes(1))[0]; }
  async u16(): Promise<number> { const bytes: Uint8Array = await this.bytes(2); return bytes[0] * 256 + bytes[1]; }
  async u32(): Promise<number> {
    const bytes: Uint8Array = await this.bytes(4);
    return bytes[0] * 16777216 + bytes[1] * 65536 + bytes[2] * 256 + bytes[3];
  }
  async s32(): Promise<number> { const value: number = await this.u32(); return value >= 2147483648 ? value - 4294967296 : value; }
}

function arrayBuffer(bytes: Uint8Array): ArrayBuffer {
  const copy = new Uint8Array(bytes.length);
  copy.set(bytes);
  return copy.buffer;
}

function append(target: Uint8Array, extra: Uint8Array): Uint8Array {
  const result = new Uint8Array(target.length + extra.length);
  result.set(target, 0); result.set(extra, target.length);
  return result;
}

function numberBytes(value: number, count: number): Uint8Array {
  const result = new Uint8Array(count);
  let remainder: number = value;
  for (let index: number = count - 1; index >= 0; index--) {
    result[index] = remainder & 255;
    remainder = Math.floor(remainder / 256);
  }
  return result;
}

function latin1(bytes: Uint8Array): string {
  let result: string = '';
  for (let at: number = 0; at < bytes.length; at += 1024) {
    const end: number = Math.min(bytes.length, at + 1024);
    let part: string = '';
    for (let index: number = at; index < end; index++) part += String.fromCharCode(bytes[index]);
    result += part;
  }
  return result;
}

/** RFB 3.8 client: Apple Remote Desktop auth, raw/CopyRect/ZRLE and native pointer/key input. */
export class RFBClient {
  readonly framebuffer: RFBFramebuffer = new RFBFramebuffer(1, 1);
  readonly transport: RFBTransport;
  private readonly reader: RFBReader = new RFBReader();
  private readonly credentials: () => Promise<RFBCredentials | undefined>;
  private readonly canControl: () => boolean;
  private readonly zrle: RFBInflater;
  private active: boolean = false;
  private started: boolean = false;
  private closed: boolean = false;
  private live: boolean = false;
  private work: Promise<void> | undefined;
  private pointerX: number = 0;
  private pointerY: number = 0;
  private pointerButtons: number = 0;

  onState: (phase: string, code: string, detail: string) => void = (_phase: string, _code: string, _detail: string) => {};
  onFrame: (framebuffer: RFBFramebuffer) => void = (_framebuffer: RFBFramebuffer) => {};
  onClipboard: (text: string) => void = (_text: string) => {};
  onResize: (width: number, height: number) => void = (_width: number, _height: number) => {};
  onScreens: (screens: RFBScreenInfo[]) => void = (_screens: RFBScreenInfo[]) => {};
  chooseView: (width: number, height: number, screens: RFBScreenInfo[]) => RFBRegion | undefined = () => undefined;
  decodePatch: ((bytes: Uint8Array, rect: RFBRegion, crop: RFBRegion, width: number, height: number) => Promise<ArrayBuffer>) | undefined;
  private viewRevision: number = 0;
  private readingUpdate: boolean = false;
  private copyEncoding: boolean | undefined;
  private needsFullUpdate: boolean = false;
  private holdingUpdates: boolean = false;
  private pendingIncremental: boolean | undefined;
  onCursor: (cursor: RFBCursor) => void = (_cursor: RFBCursor) => {};
  serverName: string = '';

  constructor(transport: RFBTransport, credentials: () => Promise<RFBCredentials | undefined>, canControl: () => boolean,
    inflater: RFBInflater = new RFBZRLE()) {
    this.transport = transport;
    this.credentials = credentials;
    this.canControl = canControl;
    this.zrle = inflater;
  }

  start(): Promise<void> {
    if (this.started || this.closed) return this.work || Promise.resolve();
    this.started = true;
    this.active = true;
    this.work = this.run();
    return this.work;
  }

  receive(bytes: ArrayBuffer): void {
    if (!this.active) return;
    try { this.reader.push(bytes); }
    catch (error) { this.fail(error as Error); }
  }

  close(): void {
    if (this.closed || (!this.active && this.started)) return;
    this.closed = true;
    this.started = true;
    this.active = false;
    this.live = false;
    this.reader.close();
    this.zrle.close();
    this.transport.close();
    this.onState('closed', '', '');
  }

  refresh(): boolean {
    if (!this.active || !this.live) return false;
    return this.sendRequest(false);
  }

  selectView(view: RFBRegion): boolean {
    if (!this.active || !this.live) return false;
    if (!this.framebuffer.resize(this.framebuffer.width, this.framebuffer.height, view)) return true;
    this.viewRevision++;
    if (!this.setEncodings()) return false;
    if (this.readingUpdate) {
      this.needsFullUpdate = true;
      return true;
    }
    return this.sendRequest(false);
  }

  pointer(x: number, y: number, buttons: number): boolean {
    if (!this.inputAllowed() || !Number.isInteger(x) || !Number.isInteger(y)) return false;
    const safeX: number = Math.min(this.framebuffer.width - 1, Math.max(0, x));
    const safeY: number = Math.min(this.framebuffer.height - 1, Math.max(0, y));
    const motion = this.pointerButtons === (buttons & 31);
    this.pointerX = safeX; this.pointerY = safeY;
    this.pointerButtons = buttons & 31;
    const packet = new Uint8Array([5, this.pointerButtons, (safeX >>> 8) & 255, safeX & 255, (safeY >>> 8) & 255, safeY & 255]);
    return this.send(packet, motion);
  }

  wheel(x:number,y:number,notches:number):boolean {
    if (!this.inputAllowed() || !Number.isInteger(x) || !Number.isInteger(y) || !Number.isInteger(notches) || !notches || Math.abs(notches)>200) return false;
    const px=Math.min(this.framebuffer.width-1,Math.max(0,x)),py=Math.min(this.framebuffer.height-1,Math.max(0,y));
    const count=Math.abs(notches),mask=notches>0 ? 8 : 16;
    const bytes=new Uint8Array(count*12);
    const pair=new Uint8Array([5,mask,(px>>>8)&255,px&255,(py>>>8)&255,py&255, 5,0,(px>>>8)&255,px&255,(py>>>8)&255,py&255]);
    for (let i=0;i<count;i++) bytes.set(pair,i*12);
    this.pointerX=px;this.pointerY=py;this.pointerButtons=0;
    return this.send(bytes);
  }

  releasePointer(): boolean {
    if (!this.inputAllowed() || this.pointerButtons === 0) return false;
    this.pointerButtons = 0;
    return this.send(new Uint8Array([5, 0, (this.pointerX >>> 8) & 255, this.pointerX & 255,
      (this.pointerY >>> 8) & 255, this.pointerY & 255]));
  }

  key(keysym: number, down: boolean): boolean {
    if (!this.inputAllowed() || !Number.isInteger(keysym) || keysym < 0 || keysym > 4294967295) return false;
    return this.send(new Uint8Array([4, down ? 1 : 0, 0, 0, ...RFBAuth.be32(keysym)]));
  }

  pressKey(keysym: number): boolean {
    if (!this.inputAllowed() || !Number.isInteger(keysym) || keysym < 0 || keysym > 4294967295) return false;
    const down = new Uint8Array([4, 1, 0, 0, ...RFBAuth.be32(keysym)]);
    const up = new Uint8Array([4, 0, 0, 0, ...RFBAuth.be32(keysym)]);
    return this.send(append(down, up));
  }

  pressWithModifiers(keysym: number, modifiers: number[]): boolean {
    if (!this.inputAllowed() || !Number.isInteger(keysym) || keysym < 0 || keysym > 4294967295 || modifiers.length > 8) return false;
    for (const modifier of modifiers) if (!Number.isInteger(modifier) || modifier < 0 || modifier > 4294967295) return false;
    const packets: number[] = [];
    for (const modifier of modifiers) packets.push(4, 1, 0, 0, ...RFBAuth.be32(modifier));
    packets.push(4, 1, 0, 0, ...RFBAuth.be32(keysym), 4, 0, 0, 0, ...RFBAuth.be32(keysym));
    for (let index: number = modifiers.length - 1; index >= 0; index--) packets.push(4, 0, 0, 0, ...RFBAuth.be32(modifiers[index]));
    return this.send(new Uint8Array(packets));
  }

  typeText(text: string): boolean {
    if (!this.inputAllowed() || text.length === 0 || text.length > 256) return false;
    const packets: number[] = [];
    let at: number = 0;
    let characters: number = 0;
    while (at < text.length) {
      let codepoint: number = text.charCodeAt(at);
      at++;
      if (codepoint >= 55296 && codepoint <= 56319 && at < text.length) {
        const low: number = text.charCodeAt(at);
        if (low >= 56320 && low <= 57343) { codepoint = 65536 + ((codepoint - 55296) * 1024) + low - 56320; at++; }
      }
      let keysym: number = codepoint;
      if (codepoint === 13) {
        if (at < text.length && text.charCodeAt(at) === 10) at++;
        keysym = 65293;
      } else if (codepoint === 10) keysym = 65293;
      else if (codepoint === 9) keysym = 65289;
      else if (codepoint < 32 || codepoint === 127) continue;
      else if (codepoint > 255) return false;
      packets.push(4, 1, 0, 0, ...RFBAuth.be32(keysym), 4, 0, 0, 0, ...RFBAuth.be32(keysym));
      characters++;
      if (characters > 256) return false;
    }
    return packets.length === 0 || this.send(new Uint8Array(packets));
  }

  getPointerX(): number { return this.pointerX; }
  getPointerY(): number { return this.pointerY; }

  sendClientCutText(text: string): boolean {
    if (!this.inputAllowed()) return false;
    const bytes = new Uint8Array(Math.min(text.length, MAX_TEXT_BYTES));
    for (let i = 0; i < bytes.length; i++) {
      const code = text.charCodeAt(i);
      bytes[i] = code <= 255 ? code : 63;
    }
    const header = new Uint8Array([6, 0, 0, 0, ...RFBAuth.be32(bytes.length)]);
    return this.send(append(header, bytes));
  }

  private async run(): Promise<void> {
    this.onState('connecting', '', '');
    try {
      await this.handshake();
      while (this.active) {
        const message: number = await this.reader.u8();
        if (message === 0) {
          this.readingUpdate = true;
          try { await this.update(); } finally { this.readingUpdate = false; }
        }
        else if (message === 1) await this.colorMap();
        else if (message === 2) { /* bell */ }
        else if (message === 3) await this.serverClipboard();
        else throw new RFBIssue('unsupported', 'rfb_unknown_message');
      }
    } catch (error) {
      if (this.active) this.fail(error as Error);
    } finally {
      this.active = false;
      this.live = false;
      this.reader.close();
      this.zrle.close();
      this.transport.close();
    }
  }

  private async handshake(): Promise<void> {
    const versionBytes: Uint8Array = await this.reader.bytes(12);
    let version: string = '';
    for (let index: number = 0; index < versionBytes.length; index++) version += String.fromCharCode(versionBytes[index]);
    if (!/^RFB 003\.(008|889)\n$/.test(version)) throw new RFBIssue('unsupported', 'rfb_version');
    if (!this.send(new Uint8Array([82, 70, 66, 32, 48, 48, 51, 46, 48, 48, 56, 10]))) throw new RFBIssue('connection_lost');
    const count: number = await this.reader.u8();
    if (count === 0) throw new RFBIssue('auth_failed', await this.reason());
    if (count > 32) throw new RFBIssue('unsupported', 'rfb_security_limit');
    const offered: Uint8Array = await this.reader.bytes(count);
    let selected: number = 0;
    for (const candidate of RFBAuth.preferred) if (offered.includes(candidate)) { selected = candidate; break; }
    if (selected === 0) throw new RFBIssue('unsupported', 'rfb_security');
    if (!this.send(new Uint8Array([selected]))) throw new RFBIssue('connection_lost');
    if (selected === RFBAuth.securityARD) await this.ard();
    else if (selected === RFBAuth.veNCrypt) await this.veNCrypt();
    else if (selected === RFBAuth.vncAuth) await this.vncAuth();
    const result: number = await this.reader.u32();
    if (result !== 0) throw new RFBIssue('auth_failed', await this.reason());
    if (!this.send(new Uint8Array([1]))) throw new RFBIssue('connection_lost');
    const width: number = await this.reader.u16();
    const height: number = await this.reader.u16();
    if (!RFBFramebuffer.validSize(width, height)) throw new RFBIssue('unsupported', 'rfb_size_limit');
    await this.reader.bytes(16);
    const nameLength: number = await this.reader.u32();
    if (nameLength > MAX_REASON_BYTES) throw new RFBIssue('unsupported', 'rfb_name_limit');
    this.serverName = util.TextDecoder.create('utf-8').decodeToString(await this.reader.bytes(nameLength));
    this.reader.desktopSize(width, height);
    this.framebuffer.resize(width, height, this.chooseView(width, height, []));
    const pixelFormat = new Uint8Array([0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0]);
    if (!this.send(pixelFormat)) throw new RFBIssue('connection_lost');
    if (!this.setEncodings()) throw new RFBIssue('connection_lost');
    this.live = true;
    this.onState('live', '', '');
    if (!this.sendRequest(false)) throw new RFBIssue('connection_lost');
  }

  private setEncodings(): boolean {
    // CopyRect may refer to pixels on another display, outside a cropped or sampled backing store.
    const copy = this.framebuffer.canCopy();
    if (this.copyEncoding === copy) return true;
    this.copyEncoding = copy;
    const encodings: number[] = copy ? [16, 1, 0, -223, -308, -224] : [16, 0, -223, -308, -224];
    const setEncodings: Uint8Array = new Uint8Array(4 + encodings.length * 4);
    setEncodings[0] = 2; setEncodings[1] = 0;
    setEncodings[2] = 0; setEncodings[3] = encodings.length;
    for (let index: number = 0; index < encodings.length; index++) setEncodings.set(numberBytes(encodings[index] >>> 0, 4), 4 + index * 4);
    return this.send(setEncodings);
  }

  private async ard(): Promise<void> {
    const generator: Uint8Array = await this.reader.bytes(2);
    const length: number = await this.reader.u16();
    if (length < 1 || length > RFBAuth.maxPrimeBytes) throw new RFBIssue('unsupported', 'rfb_prime_limit');
    const prime: Uint8Array = await this.reader.bytes(length);
    const serverKey: Uint8Array = await this.reader.bytes(length);
    // Start native async DH key exchange immediately while waiting for user credentials (#7858).
    const exchangePromise: Promise<ARDExchangeState> = RFBAuth.beginARDExchange(generator, prime, serverKey);
    exchangePromise.catch((): void => {});
    let credentials: RFBCredentials;
    try {
      credentials = await this.askForCredentials();
    } catch (error) {
      exchangePromise.then((state: ARDExchangeState): void => { state.clear(); }, (): void => {});
      throw error as Error;
    }
    let exchange: ARDExchangeState | undefined;
    try {
      exchange = await exchangePromise;
      const reply: RFBARDReply = await RFBAuth.sealARDWithExchange(exchange, credentials.account, credentials.password);
      if (!this.send(append(reply.sealed, reply.publicKey))) throw new RFBIssue('connection_lost');
    }
    finally {
      exchange?.clear();
      credentials.account = '';
      credentials.password = '';
    }
  }

  private async veNCrypt(): Promise<void> {
    const version: Uint8Array = await this.reader.bytes(2);
    if (version[0] !== 0 || version[1] !== 2) throw new RFBIssue('unsupported', 'rfb_vencrypt_version');
    if (!this.send(new Uint8Array([0, 2]))) throw new RFBIssue('connection_lost');
    if (await this.reader.u8() !== 0) throw new RFBIssue('auth_failed', 'rfb_vencrypt_refused');
    const count: number = await this.reader.u8();
    if (count < 1 || count > 64) throw new RFBIssue('unsupported', 'rfb_vencrypt_limit');
    let plainAvailable: boolean = false;
    for (let index: number = 0; index < count; index++) if (await this.reader.u32() === RFBAuth.plain) plainAvailable = true;
    if (!plainAvailable) throw new RFBIssue('unsupported', 'rfb_vencrypt_plain');
    if (!this.send(RFBAuth.be32(RFBAuth.plain))) throw new RFBIssue('connection_lost');
    const credentials: RFBCredentials = await this.askForCredentials();
    let accountBytes: Uint8Array | undefined;
    let passwordBytes: Uint8Array | undefined;
    let payload: Uint8Array | undefined;
    try {
      const encoder = util.TextEncoder.create('utf-8');
      accountBytes = encoder.encodeInto(credentials.account);
      passwordBytes = encoder.encodeInto(credentials.password);
      if (accountBytes.length > 4096 || passwordBytes.length > 4096) {
        throw new RFBIssue('unsupported', 'rfb_credential_limit');
      }
      payload = RFBAuth.plainCredentials(credentials.account, credentials.password);
      if (!this.send(payload)) throw new RFBIssue('connection_lost');
    } finally {
      accountBytes?.fill(0);
      passwordBytes?.fill(0);
      payload?.fill(0);
      credentials.account = '';
      credentials.password = '';
    }
  }

  private async vncAuth(): Promise<void> {
    const challenge: Uint8Array = await this.reader.bytes(16);
    const credentials: RFBCredentials = await this.askForCredentials();
    let response: Uint8Array | undefined;
    try {
      response = RFBAuth.vncResponse(challenge, credentials.password);
      if (!this.send(response)) throw new RFBIssue('connection_lost');
    } finally {
      credentials.account = '';
      credentials.password = '';
      challenge.fill(0);
      response?.fill(0);
    }
  }

  private async askForCredentials(): Promise<RFBCredentials> {
    this.onState('credentials', '', '');
    const value: RFBCredentials | undefined = await this.credentials();
    if (!this.active || !value) throw new RFBIssue('auth_failed', 'rfb_credentials_cancelled');
    return value;
  }

  private async reason(): Promise<string> {
    const length: number = await this.reader.u32();
    if (length > MAX_REASON_BYTES) throw new RFBIssue('unsupported', 'rfb_reason_limit');
    return util.TextDecoder.create('utf-8').decodeToString(await this.reader.bytes(length));
  }

  private request(incremental: boolean): boolean {
    if (this.framebuffer.width < 1 || this.framebuffer.height < 1) return false;
    // macOS can leave partial update requests pending indefinitely. Crop in the local backing store.
    const w = this.framebuffer.width, h = this.framebuffer.height;
    return this.send(new Uint8Array([3, incremental ? 1 : 0, 0, 0, 0, 0, w >>> 8, w & 255, h >>> 8, h & 255]));
  }

  holdUpdates(held: boolean): void {
    if (!this.live || this.holdingUpdates === held) return;
    this.holdingUpdates = held;
    if (!held && this.pendingIncremental !== undefined) {
      const incremental = this.pendingIncremental;
      this.pendingIncremental = undefined;
      if (!this.request(incremental)) this.fail(new RFBIssue('connection_lost'));
    }
  }

  private sendRequest(incremental: boolean): boolean {
    if (!this.holdingUpdates) return this.request(incremental);
    if (this.pendingIncremental !== false) this.pendingIncremental = incremental;
    return true;
  }

  private async update(): Promise<void> {
    await this.reader.bytes(1);
    const count: number = await this.reader.u16();
    if (count !== 65535 && count > MAX_RECTS) throw new RFBIssue('unsupported', 'rfb_rect_limit');
    let changed: boolean = false;
    let revision: number = this.viewRevision;
    for (let index: number = 0; index < count; index++) {
      const x: number = await this.reader.u16();
      const y: number = await this.reader.u16();
      const width: number = await this.reader.u16();
      const height: number = await this.reader.u16();
      const encoding: number = await this.reader.s32();
      if (encoding === -224) break;
      if (index >= MAX_RECTS) throw new RFBIssue('unsupported', 'rfb_rect_limit');
      if (encoding === -223) {
        this.layoutChanged(width, height, []);
        changed = false;
        revision = this.viewRevision;
        continue;
      }
      if (encoding === -308) {
        const screens: RFBScreenInfo[] = await this.extendedScreens(x, y);
        if (y === 0) {
          this.layoutChanged(width, height, screens);
          if (revision !== this.viewRevision) { changed = false; revision = this.viewRevision; }
          this.onScreens(screens);
        }
        continue;
      }
      if (encoding === -239) {
        await this.readCursor(x, y, width, height);
        continue;
      }
      this.framebuffer.requireRect(x, y, width, height);
      if (encoding === 0) {
        const rowsPerRead: number = Math.max(1, Math.floor((1024 * 1024) / (width * 4)));
        for (let row: number = 0; row < height; row += rowsPerRead) {
          const rows: number = Math.min(height - row, rowsPerRead);
          this.framebuffer.raw(x, y + row, width, rows, await this.reader.bytes(width * rows * 4));
        }
      } else if (encoding === 1) {
        const sourceX: number = await this.reader.u16();
        const sourceY: number = await this.reader.u16();
        if (!this.framebuffer.canCopy()) { this.needsFullUpdate = true; continue; }
        this.framebuffer.copy(x, y, width, height, sourceX, sourceY);
      } else if (encoding === 16) {
        const compressedLength: number = await this.reader.u32();
        if (compressedLength < 1 || compressedLength > RFBZRLE.maxCompressedBytes) throw new RFBIssue('unsupported', 'rfb_zrle_limit');
        const pixels: number = width * height;
        const tiles: number = Math.ceil(width / 64) * Math.ceil(height / 64);
        const outputLimit: number = Math.min(MAX_INFLATED_BYTES, pixels * 4 + tiles * 384 + 1024);
        const inflated: Uint8Array = await this.zrle.inflate(await this.reader.bytes(compressedLength), outputLimit);
        if (!this.framebuffer.intersects(x, y, width, height)) continue;
        if (this.decodePatch && this.framebuffer.step === 1 && pixels >= 256 * 1024 && inflated.length >= 24 * 1024) {
          const fb = this.framebuffer, generation = fb.revision, view = fb.view;
          const left = Math.max(x, view.x), top = Math.max(y, view.y);
          const crop = new RFBRegion(left, top, Math.min(x + width, view.x + view.width) - left,
            Math.min(y + height, view.y + view.height) - top);
          const patch = await this.decodePatch(inflated, new RFBRegion(x, y, width, height), crop, fb.width, fb.height);
          if (!this.active) return;
          if (generation !== fb.revision) { this.needsFullUpdate = true; continue; }
          fb.applyDecoded(crop, new Uint8Array(patch));
        } else this.framebuffer.drawZRLE(inflated, x, y, width, height);
      } else throw new RFBIssue('unsupported', 'rfb_encoding');
      if (this.framebuffer.intersects(x, y, width, height)) {
        this.framebuffer.changed(x, y, width, height);
        changed = true;
      }
    }
    if (changed && revision === this.viewRevision) this.onFrame(this.framebuffer);
    const incremental: boolean = !this.needsFullUpdate;
    this.needsFullUpdate = false;
    if (this.active && !this.sendRequest(incremental)) throw new RFBIssue('connection_lost');
  }

  private layoutChanged(width: number, height: number, screens: RFBScreenInfo[]): void {
    if (!RFBFramebuffer.validSize(width, height)) throw new RFBIssue('unsupported', 'rfb_size_limit');
    this.reader.desktopSize(width, height);
    if (!this.framebuffer.resize(width, height, this.chooseView(width, height, screens))) return;
    this.viewRevision++;
    this.needsFullUpdate = true;
    this.onResize(width, height);
    if (!this.setEncodings()) throw new RFBIssue('connection_lost');
  }

  private async extendedScreens(_reason: number, _status: number): Promise<RFBScreenInfo[]> {
    const count: number = await this.reader.u8();
    await this.reader.bytes(3);
    if (count > MAX_SCREENS) throw new RFBIssue('unsupported', 'rfb_screen_limit');
    const screens: RFBScreenInfo[] = [];
    for (let index: number = 0; index < count; index++) {
      const id: number = await this.reader.u32();
      const x: number = await this.reader.u16();
      const y: number = await this.reader.u16();
      const width: number = await this.reader.u16();
      const height: number = await this.reader.u16();
      await this.reader.u32();
      if (!RFBFramebuffer.validSize(width, height)) continue;
      screens.push(new RFBScreenInfo(id, x, y, width, height));
    }
    return screens;
  }

  private async readCursor(hotX: number, hotY: number, width: number, height: number): Promise<void> {
    const count: number = width * height;
    if (count > 262144) throw new RFBIssue('unsupported', 'rfb_cursor_limit');
    const pixels: Uint8Array = await this.reader.bytes(count * 4);
    const mask: Uint8Array = await this.reader.bytes(Math.ceil(width / 8) * height);
    const maskStride: number = Math.ceil(width / 8);
    for (let y: number = 0; y < height; y++) {
      for (let x: number = 0; x < width; x++) {
        const at: number = (y * width + x) * 4 + 3;
        pixels[at] = (mask[y * maskStride + Math.floor(x / 8)] & (128 >>> (x % 8))) !== 0 ? 255 : 0;
      }
    }
    this.onCursor(new RFBCursor(width, height, hotX, hotY, pixels));
  }

  private async colorMap(): Promise<void> {
    await this.reader.bytes(1);
    await this.reader.u16();
    const count: number = await this.reader.u16();
    if (count > 4096) throw new RFBIssue('unsupported', 'rfb_colormap_limit');
    await this.reader.bytes(count * 6);
  }

  private async serverClipboard(): Promise<void> {
    await this.reader.bytes(3);
    const length: number = await this.reader.u32();
    if (length > MAX_TEXT_BYTES) throw new RFBIssue('unsupported', 'rfb_clipboard_limit');
    this.onClipboard(latin1(await this.reader.bytes(length)));
  }

  private inputAllowed(): boolean { return this.active && this.live && this.canControl(); }

  private send(bytes: Uint8Array, replaceQueuedMotion: boolean = false): boolean {
    if (!this.active) return false;
    return this.transport.sendBinary(arrayBuffer(bytes), replaceQueuedMotion);
  }

  private fail(error: Error): void {
    if (!this.active) return;
    const issue: RFBIssue | undefined = error instanceof RFBIssue ? error : undefined;
    const code: string = issue ? issue.code : error.message === 'rfb_connection_lost' ? 'connection_lost' :
      error.message.startsWith('rfb_') ? 'unsupported' : 'connection_failed';
    const detail: string = issue ? issue.detail : error.message;
    this.closed = true;
    this.active = false;
    this.live = false;
    this.reader.close();
    this.onState(code === 'connection_lost' ? 'closed' : 'failed', code, detail);
    this.transport.close();
  }
}
