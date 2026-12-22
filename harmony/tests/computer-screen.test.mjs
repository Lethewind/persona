import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'persona-screen:arkts', shortCircuit: true };
    if (specifier === '@kit.CryptoArchitectureKit') return { url: 'persona-screen:crypto', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'persona-screen:zlib', shortCircuit: true };
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts'))
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-screen:arkts') return { format: 'module', shortCircuit: true, source: `
      class Encoder { encodeInto(value) { return new globalThis.TextEncoder().encode(value); } }
      class Decoder { constructor(options = {}) { this.decoder = new globalThis.TextDecoder('utf-8', options); }
        decodeToString(value) { return this.decoder.decode(value); } }
      export const util = { TextEncoder: Encoder, TextDecoder: { create(_encoding, options = {}) { return new Decoder(options); } } };
    ` };
    if (url === 'persona-screen:crypto') return { format: 'module', shortCircuit: true, source: 'export const cryptoFramework = {};' };
    if (url === 'persona-screen:zlib') return { format: 'module', shortCircuit: true, source: 'export const zlib = {};' };
    if (url.endsWith('.ts')) return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')) };
    return next(url, context);
  }
});

const { RFBClient } = await import('../entry/src/main/ets/core/RFBClient.ts');
const { RFBFramebuffer, RFBRegion } = await import('../entry/src/main/ets/core/RFBFramebuffer.ts');
const { RFBOwnerLease } = await import('../entry/src/main/ets/core/RFBOwnerLease.ts');

class ScriptedTransport {
  sent = [];
  closed = false;
  sendBinary(bytes) { if (this.closed) return false; this.sent.push([...new Uint8Array(bytes)]); return true; }
  close() { this.closed = true; }
}

class NoopInflater {
  async inflate() { return new Uint8Array(0); }
  close() {}
}

function be32(value) { return [(value >>> 24) & 255, (value >>> 16) & 255, (value >>> 8) & 255, value & 255]; }

function serverHandshake(width = 2, height = 1, name = 'Mock Mac') {
  const nameBytes = [...new TextEncoder().encode(name)];
  return new Uint8Array([
    ...new TextEncoder().encode('RFB 003.008\n'),
    1, 1,
    0, 0, 0, 0,
    (width >>> 8) & 255, width & 255, (height >>> 8) & 255, height & 255,
    ...new Array(16).fill(0),
    ...be32(nameBytes.length), ...nameBytes
  ]);
}

function rawUpdate(x, y, width, height, pixels) {
  return new Uint8Array([
    0, 0, 0, 1,
    (x >>> 8) & 255, x & 255, (y >>> 8) & 255, y & 255,
    (width >>> 8) & 255, width & 255, (height >>> 8) & 255, height & 255,
    0, 0, 0, 0,
    ...pixels
  ]);
}

async function waitFor(predicate) {
  for (let index = 0; index < 100; index++) {
    if (predicate()) return;
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
  assert.fail('timed out waiting for the RFB event');
}

function clientHarness(control = false) {
  const transport = new ScriptedTransport();
  const state = [];
  let allowControl = control;
  const client = new RFBClient(transport, async () => undefined, () => allowControl, new NoopInflater());
  client.onState = (phase, code) => state.push([phase, code]);
  const work = client.start();
  return { client, transport, state, work, setControl(value) { allowControl = value; } };
}

test('RFB 3.8 handshake, raw BGRA frame, refresh request, and gated native input', async () => {
  const harness = clientHarness(false);
  harness.client.receive(serverHandshake());
  await waitFor(() => harness.state.some(([phase]) => phase === 'live'));
  assert.equal(harness.client.serverName, 'Mock Mac');
  assert.deepEqual(harness.transport.sent[0], [...new TextEncoder().encode('RFB 003.008\n')]);
  assert.deepEqual(harness.transport.sent[1], [1]);
  assert.equal(harness.transport.sent[2][0], 1);
  assert.deepEqual(harness.transport.sent[3].slice(0, 5), [0, 0, 0, 0, 32]);
  assert.deepEqual(harness.transport.sent[4].slice(0, 4), [2, 0, 0, 6]);
  assert.deepEqual(harness.transport.sent[5], [3, 0, 0, 0, 0, 0, 0, 2, 0, 1]);

  let frame;
  harness.client.onFrame = (next) => { frame = next; };
  harness.client.receive(rawUpdate(0, 0, 2, 1, [1, 2, 3, 0, 4, 5, 6, 0]));
  await waitFor(() => frame !== undefined);
  assert.deepEqual(frame.pixel(0, 0), [1, 2, 3, 255]);
  assert.deepEqual(frame.pixel(1, 0), [4, 5, 6, 255]);
  assert.deepEqual(harness.transport.sent.at(-1).slice(0, 2), [3, 1], 'a completed frame schedules the next incremental request');

  const beforeDeniedInput = harness.transport.sent.length;
  assert.equal(harness.client.pointer(1, 0, 1), false);
  assert.equal(harness.client.pressKey(0x41), false);
  assert.equal(harness.transport.sent.length, beforeDeniedInput);

  harness.setControl(true);
  assert.equal(harness.client.pointer(1, 0, 1), true);
  assert.deepEqual(harness.transport.sent.at(-1), [5, 1, 0, 1, 0, 0]);
  assert.equal(harness.client.pressKey(0x41), true);
  assert.deepEqual(harness.transport.sent.at(-1), [4, 1, 0, 0, 0, 0, 0, 65, 4, 0, 0, 0, 0, 0, 0, 65]);
  assert.equal(harness.client.typeText('A'), true);
  assert.equal(harness.transport.sent.at(-1).length, 16);

  harness.client.close();
  await harness.work;
});

test('invalid RFB dimensions and rectangles end in a bounded unsupported state', async () => {
  const dimensions = clientHarness();
  dimensions.client.receive(serverHandshake(0, 1));
  await waitFor(() => dimensions.state.some(([phase, code]) => phase === 'failed' && code === 'unsupported'));
  await dimensions.work;

  const rectangle = clientHarness();
  rectangle.client.receive(serverHandshake(2, 1));
  await waitFor(() => rectangle.state.some(([phase]) => phase === 'live'));
  rectangle.client.receive(rawUpdate(1, 0, 2, 1, [0, 0, 0, 0, 0, 0, 0, 0]));
  await waitFor(() => rectangle.state.some(([phase, code]) => phase === 'failed' && code === 'unsupported'));
  await rectangle.work;

  assert.equal(RFBFramebuffer.validSize(0, 1), false);
  assert.equal(RFBFramebuffer.validSize(65536, 1), false);
  assert.throws(() => new RFBFramebuffer(65536, 1), /rfb_size_limit/);
});

test('control lease is off by default and permanently revoked when its owner generation changes', () => {
  let ownerGeneration = 8;
  const capturedGeneration = ownerGeneration;
  const lease = new RFBOwnerLease(() => ownerGeneration === capturedGeneration);
  assert.equal(lease.allowsInput(), false);
  assert.equal(lease.grant(), true);
  assert.equal(lease.allowsInput(), true);
  ownerGeneration++;
  assert.equal(lease.allowsInput(), false);
  assert.equal(lease.grant(), false);
  lease.revoke();
  ownerGeneration = capturedGeneration;
  assert.equal(lease.allowsInput(), false);
});

test('packed palettes and RLE paint identical pixels across scan lines and cropped monitor edges', () => {
  const a = [12, 34, 56], b = [70, 80, 90], cols = 5, rows = 3;
  const expected = Array.from({ length: 15 }, (_, i) => [...(i < 8 ? a : b), 255]);
  const encoded = [
    [128, ...a, 7, ...b, 6],
    [130, ...a, ...b, 128, 7, 129, 6],
    [2, ...a, ...b, 0, 0b00011000, 0b11111000]
  ];
  for (const cropped of [false, true]) for (const bytes of encoded) {
    const fb = new RFBFramebuffer(cols, rows);
    if (cropped) fb.resize(cols, rows, new RFBRegion(1, 0, 3, rows));
    fb.drawZRLE(Uint8Array.from(bytes), 0, 0, cols, rows);
    for (let y = 0; y < rows; y++) for (let x = fb.view.x; x < fb.view.x + fb.view.width; x++)
      assert.deepEqual(fb.pixel(x, y), expected[y * cols + x]);
  }
});

test('LastRect terminates an unknown-count framebuffer update within the rectangle budget', async () => {
  const h = clientHarness(); h.client.receive(serverHandshake());
  await waitFor(() => h.state.some(([phase]) => phase === 'live'));
  let frame; h.client.onFrame = value => frame = value;
  const raw = rawUpdate(0,0,2,1,[1,2,3,0,4,5,6,0]);
  h.client.receive(new Uint8Array([0,0,255,255,...raw.slice(4),0,0,0,0,0,0,0,0,...be32(-224)]));
  await waitFor(() => frame !== undefined); assert.deepEqual(frame.pixel(1,0),[4,5,6,255]);
  h.client.close(); await h.work;
});
test('unknown-count framebuffer updates cannot exceed the actual rectangle budget', async () => {
  const h = clientHarness(); h.client.receive(serverHandshake());
  await waitFor(() => h.state.some(([phase]) => phase === 'live'));
  const size = [0,0,0,0,0,2,0,1,...be32(-223)], bytes=[0,0,255,255];
  for(let index=0;index<4097;index++) bytes.push(...size);
  h.client.receive(new Uint8Array(bytes));
  await waitFor(()=>h.state.some(([phase,code])=>phase==='failed'&&code==='unsupported')); await h.work;
});

test('two-finger wheel events use the existing owner lease and always release each notch',async()=>{
  const h=clientHarness(false);h.client.receive(serverHandshake(640,480));
  await waitFor(()=>h.state.some(([phase])=>phase==='live'));
  const before=h.transport.sent.length;
  assert.equal(h.client.wheel(28,30,2),false);assert.equal(h.transport.sent.length,before);
  h.setControl(true);assert.equal(h.client.wheel(28,30,2),true);
  assert.deepEqual(h.transport.sent.at(-1),[5,8,0,28,0,30,5,0,0,28,0,30,5,8,0,28,0,30,5,0,0,28,0,30]);
  assert.equal(h.client.wheel(640,480,-1),true);
  assert.deepEqual(h.transport.sent.at(-1),[5,16,2,127,1,223,5,0,2,127,1,223]);
  assert.equal(h.client.wheel(0,0,201),false);h.setControl(false);assert.equal(h.client.wheel(0,0,1),false);
  h.client.close();await h.work;
});

test('scroll speed scales an unaccelerated two-finger drag, a pinch is ignored, a new touch ends coasting',async()=>{
 const {ScreenWheel,ScreenTwoFingers,screenScrollFactor}=await import('../entry/src/main/ets/core/ScreenWheel.ts');
 const gesture=new ScreenTwoFingers();gesture.begin(100,100,40);assert.equal(gesture.moved(100,102,56),'pinch');
 gesture.begin(100,100,40);assert.equal(gesture.moved(100,106,42),'scroll');
 const wheel=new ScreenWheel();
 function count(choice){
   wheel.begin();wheel.move(20,100,screenScrollFactor(choice));
   let total=0;for(let i=0;i<60 && wheel.busy;i++)total+=wheel.frame(1/60);return total;
 }
 assert.deepEqual(['slower','default','faster'].map(count),[12,20,32]);
 wheel.begin();wheel.move(-20,-1800,1.6);wheel.release(-1800,1.6);
 assert.ok(wheel.frame(1/60)<0);assert.ok(wheel.busy);wheel.stop();assert.equal(wheel.busy,false);
});

test('RFBClient gates input until live, makes pre-start close idempotent, and collapses CRLF in typeText', async () => {
  // 1. Pre-live handshake must reject pointer, wheel, key, typeText, and clipboard input
  const preLive = clientHarness(true);
  assert.equal(preLive.client.pointer(1, 0, 1), false, 'pointer must be rejected before live');
  assert.equal(preLive.client.wheel(1, 0, 1), false, 'wheel must be rejected before live');
  assert.equal(preLive.client.key(0x41, true), false, 'key must be rejected before live');
  assert.equal(preLive.client.pressKey(0x41), false, 'pressKey must be rejected before live');
  assert.equal(preLive.client.typeText('A'), false, 'typeText must be rejected before live');
  assert.equal(preLive.client.sendClientCutText('hi'), false, 'sendClientCutText must be rejected before live');
  assert.equal(preLive.transport.sent.length, 0, 'no RFB input packets may be written mid-handshake');

  // Once handshake completes, typeText collapses CRLF into a single Return keystroke
  preLive.client.receive(serverHandshake(640, 480));
  await waitFor(() => preLive.state.some(([phase]) => phase === 'live'));
  assert.equal(preLive.client.typeText('a\r\nb'), true);
  // 3 logical keys ('a', Return, 'b') * 2 events (down+up) * 8 bytes = 48 bytes (not 64 bytes)
  assert.equal(preLive.transport.sent.at(-1).length, 48, 'CRLF must emit a single Return keystroke');
  preLive.client.close();
  await preLive.work;

  // 2. close() before start() closes zrle, is idempotent, and prevents a later start() from reviving the client
  const preCloseTransport = new ScriptedTransport();
  let zrleClosed = 0;
  const states = [];
  const preCloseClient = new RFBClient(
    preCloseTransport,
    async () => undefined,
    () => true,
    { async inflate() { return new Uint8Array(0); }, close() { zrleClosed++; } }
  );
  preCloseClient.onState = (phase, code) => states.push([phase, code]);
  preCloseClient.close();
  preCloseClient.close();
  await preCloseClient.start();
  assert.equal(zrleClosed, 1, 'pre-start close() must close inflater once');
  assert.deepEqual(states, [['closed', '']], 'pre-start close() must be idempotent and block later start()');
});
