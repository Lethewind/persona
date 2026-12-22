import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_screen_video.so') return { url: 'hub-socket-test:empty-so', shortCircuit: true };
    if (specifier.startsWith('@kit.')) return { url: 'hub-socket-test:platform', shortCircuit: true };
    if (context.parentURL?.endsWith('/HubTransport.ets') && specifier.startsWith('../core/'))
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/HubTransport.ets') && specifier === './NativeScreenVideo')
      return { url: new URL('./NativeScreenVideo.ets', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/NativeScreenVideo.ets') && specifier === '../core/ScreenVideoNativeContract')
      return { url: new URL('../core/ScreenVideoNativeContract.ts', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'hub-socket-test:empty-so') return { format:'module', shortCircuit:true, source:'export default undefined;' };
    if (url === 'hub-socket-test:platform') return { format:'module', shortCircuit:true, source:`
      export const bundleManager={}, deviceInfo={}, i18n={}, hilog={error(){}}, cryptoFramework={}, cert={}, connection={}, socket={}, rcp={};
      export const url={URL:{parseURL:s=>new URL(s)}};
      export const util={TextDecoder:{create:(_name,options)=>{const d=new TextDecoder('utf-8',options);return {decodeToString:b=>d.decode(b)}}}};
    ` };
    if (url.endsWith('.ets')) return { format:'module', shortCircuit:true,
      source:stripTypeScriptTypes(readFileSync(new URL(url),'utf8')) };
    return next(url, context);
  }
});
const { HubTransport, EndpointConfig } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { hubCompatFromErrorCode, hubCompatFromWsClose } = await import('../entry/src/main/ets/core/HubCompat.ts');
const accept = 's3pPLMBiTxaQ9kYGzzhZRbK+xOo=';
const upgrade = Buffer.from('HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: '+accept+'\r\n\r\n');
function endpoint(path, hubId = '') {
  const t = new HubTransport(new EndpointConfig('https://example.invalid/',hubId,''), path);
  t.socketTrusted = true; t.upgradeRequested = true; t.expectedAccept = accept;
  return t;
}
function frame(payload, opcode=1, fin=true) {
  const h = Buffer.alloc(payload.length < 126 ? 2 : payload.length < 65536 ? 4 : 10);
  h[0]=(fin?128:0)|opcode;
  if(h.length===2) h[1]=payload.length;
  else if(h.length===4) { h[1]=126; h.writeUInt16BE(payload.length,2); }
  else { h[1]=127; h.writeBigUInt64BE(BigInt(payload.length),2); }
  return Buffer.concat([h,payload]);
}
function receive(t,b) { t.receive(b.buffer.slice(b.byteOffset,b.byteOffset+b.byteLength)); }

const rejectionHello = {
  type: 'hello', server_version: '1.0', build: 12, protocol: 1, min_client_protocol: 0, min_app_build: 10
};

test('a zero build waits for the admission error and close instead of accepting an unidentified hello', async () => {
  const stream = endpoint('/api/v1/ws', 'expected');
  stream.clientMetadata = () => ({ build: '0' });
  stream.enqueueFrame = async () => {};
  const messages = [], offline = Promise.withResolvers();
  stream.messageCallback = text => messages.push(JSON.parse(text));
  stream.stateCallback = (state, cause) => offline.resolve([state, cause.message]);
  const error = { type: 'error', code: 'app_too_old', error: 'Update the app.' };
  const close = Buffer.alloc(2);
  close.writeUInt16BE(1008);
  receive(stream, Buffer.concat([
    upgrade, frame(Buffer.from(JSON.stringify(rejectionHello))), frame(Buffer.from(JSON.stringify(error))),
    frame(Buffer.concat([close, Buffer.from(error.code)]), 8)
  ]));
  assert.deepEqual(await offline.promise, ['offline', 'app_too_old']);
  assert.deepEqual(messages, [error]);
  assert.equal(hubCompatFromErrorCode(messages[0].code), 'appTooOld');
  assert.equal(hubCompatFromWsClose(stream.getCloseCode(), stream.getCloseReason()), 'appTooOld');
});

test('an incompatible protocol still delivers the diagnostic hello', () => {
  const stream = endpoint('/api/v1/ws', 'expected');
  const hello = { ...rejectionHello, min_app_build: 0, min_client_protocol: 3 };
  const messages = [];
  stream.messageCallback = text => messages.push(JSON.parse(text));
  receive(stream, Buffer.concat([upgrade, frame(Buffer.from(JSON.stringify(hello)))]));
  assert.deepEqual(messages, [hello]);
});

test('a known old build or a definite protocol mismatch still delivers a build-floor diagnostic', () => {
  for (const [build, hello] of [['9', rejectionHello], ['0', { ...rejectionHello, min_client_protocol: 3 }]]) {
    const stream = endpoint('/api/v1/ws', 'expected');
    stream.clientMetadata = () => ({ build });
    const messages = [];
    stream.messageCallback = text => messages.push(JSON.parse(text));
    receive(stream, Buffer.concat([upgrade, frame(Buffer.from(JSON.stringify(hello)))]));
    assert.deepEqual(messages, [hello]);
  }
});

test('an unidentified diagnostic hello latches rejection-only mode and never delivers application events', () => {
  const ordinaryEvent = { type: 'sessions', sessions: [{ session_id: 's1' }] };
  const compatError = { type: 'error', code: 'app_too_old', error: 'Update the app.' };
  const nonCompatError = { type: 'error', code: 'internal_error', error: 'Unexpected.' };

  // Zero-build diagnostic hello followed in the same receive buffer by an ordinary event.
  {
    const stream = endpoint('/api/v1/ws', 'expected');
    stream.clientMetadata = () => ({ build: '0' });
    const messages = [], failures = [];
    stream.messageCallback = text => messages.push(JSON.parse(text));
    stream.stateCallback = (state, cause) => failures.push([state, cause.message]);
    receive(stream, Buffer.concat([
      upgrade,
      frame(Buffer.from(JSON.stringify(rejectionHello))),
      frame(Buffer.from(JSON.stringify(ordinaryEvent)))
    ]));
    assert.deepEqual(failures, [['offline', 'hub_identity_mismatch']]);
    assert.deepEqual(messages, []);
  }

  // Zero-build diagnostic hello followed by a non-compatibility error frame.
  {
    const stream = endpoint('/api/v1/ws', 'expected');
    stream.clientMetadata = () => ({ build: '0' });
    const messages = [], failures = [];
    stream.messageCallback = text => messages.push(JSON.parse(text));
    stream.stateCallback = (state, cause) => failures.push([state, cause.message]);
    receive(stream, Buffer.concat([
      upgrade,
      frame(Buffer.from(JSON.stringify(rejectionHello))),
      frame(Buffer.from(JSON.stringify(nonCompatError)))
    ]));
    assert.deepEqual(failures, [['offline', 'hub_identity_mismatch']]);
    assert.deepEqual(messages, []);
  }

  // Zero-build diagnostic hello followed by a valid compat error and then a smuggled ordinary event.
  {
    const stream = endpoint('/api/v1/ws', 'expected');
    stream.clientMetadata = () => ({ build: '0' });
    const messages = [], failures = [];
    stream.messageCallback = text => messages.push(JSON.parse(text));
    stream.stateCallback = (state, cause) => failures.push([state, cause.message]);
    receive(stream, Buffer.concat([
      upgrade,
      frame(Buffer.from(JSON.stringify(rejectionHello))),
      frame(Buffer.from(JSON.stringify(compatError))),
      frame(Buffer.from(JSON.stringify(ordinaryEvent)))
    ]));
    assert.deepEqual(failures, [['offline', 'hub_identity_mismatch']]);
    assert.deepEqual(messages, [compatError]);
  }

  // Zero-build diagnostic hello followed by a binary frame.
  {
    const stream = endpoint('/api/v1/ws', 'expected');
    stream.clientMetadata = () => ({ build: '0' });
    const binary = [], failures = [];
    stream.binaryCallback = bytes => binary.push(bytes.byteLength);
    stream.stateCallback = (state, cause) => failures.push([state, cause.message]);
    receive(stream, Buffer.concat([
      upgrade,
      frame(Buffer.from(JSON.stringify(rejectionHello))),
      frame(Buffer.from([1, 2, 3, 4]), 2)
    ]));
    assert.deepEqual(failures, [['offline', 'hub_identity_mismatch']]);
    assert.deepEqual(binary, []);
  }

  // Definite protocol mismatch diagnostic hello followed by an ordinary event still blocks the event.
  {
    const stream = endpoint('/api/v1/ws', 'expected');
    const hello = { ...rejectionHello, min_app_build: 0, min_client_protocol: 3 };
    const messages = [], failures = [];
    stream.messageCallback = text => messages.push(JSON.parse(text));
    stream.stateCallback = (state, cause) => failures.push([state, cause.message]);
    receive(stream, Buffer.concat([
      upgrade,
      frame(Buffer.from(JSON.stringify(hello))),
      frame(Buffer.from(JSON.stringify(ordinaryEvent)))
    ]));
    assert.deepEqual(failures, [['offline', 'hub_identity_mismatch']]);
    assert.deepEqual(messages, [hello]);
  }
});

test('only a diagnostic rejection may omit the expected Hub identity', () => {
  for (const hello of [
    { ...rejectionHello, features: [], min_client_protocol: 3 },
    { ...rejectionHello, features: ['client_hello'] },
    { ...rejectionHello, min_app_build: 0 },
    { ...rejectionHello, hub_id: 'other' },
    { type: 'hello' }
  ]) {
    const stream = endpoint('/api/v1/ws', 'expected');
    const messages = [], failures = [];
    stream.messageCallback = text => messages.push(text);
    stream.stateCallback = (state, cause) => failures.push([state, cause.message]);
    receive(stream, Buffer.concat([upgrade, frame(Buffer.from(JSON.stringify(hello)))]));
    assert.deepEqual(failures, [['offline', 'hub_identity_mismatch']], JSON.stringify(hello));
    assert.deepEqual(messages, []);
  }
});

test('a complete legacy fleet snapshot larger than 5 MiB survives TLS chunk boundaries', () => {
  const t=endpoint('/api/v1/ws');
  const row={session_id:'example',machine_id:'machine',last_text:'x'.repeat(1024)};
  const payload=Buffer.from(JSON.stringify({type:'sessions',sessions:Array(5200).fill(row)}));
  assert.ok(payload.length>5*1024*1024);
  const counts=[];
  t.messageCallback=text=>counts.push(JSON.parse(text).sessions.length);
  const data=Buffer.concat([upgrade,frame(payload)]);
  for(let i=0;i<data.length;i+=16384) receive(t,data.subarray(i,i+16384));
  assert.deepEqual(counts,[5200]);assert.equal(t.closed,false);
});

test('several valid binary frames in one read are bounded individually and stay in order', () => {
  const t=endpoint('/api/v1/machines/example/ports/5900/connect'), got=[];
  t.binaryCallback=bytes=>got.push([bytes.byteLength,new Uint8Array(bytes)[0]]);
  const part=640*1024;
  receive(t,Buffer.concat([upgrade,frame(Buffer.alloc(part,3),2),frame(Buffer.alloc(part,5),2)]));
  assert.deepEqual(got,[[part,3],[part,5]]);assert.equal(t.closed,false);
});

test('a fragmented Hub event is delivered once, while stream-specific size limits retain their failure reason', () => {
  const t=endpoint('/api/v1/ws'), messages=[];
  t.messageCallback=text=>messages.push(JSON.parse(text).type);
  receive(t,Buffer.concat([upgrade,frame(Buffer.from('{"type":"ses'),1,false),frame(Buffer.from('sions_list"}'),0)]));
  assert.deepEqual(messages,['sessions_list']);
  const relay=endpoint('/api/v1/machines/example/ports/5900/connect');let fault;
  relay.stateCallback=(state,cause)=>{fault=[state,cause.message]};
  receive(relay,Buffer.concat([upgrade,frame(Buffer.alloc(1024*1024+1),2).subarray(0,10)]));
  assert.deepEqual(fault,['offline','frame_too_large']);
});
