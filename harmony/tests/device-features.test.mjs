import test from 'node:test';
import assert from 'node:assert/strict';
import {
  audioHarness, makeClient, native, pcm, permission, TestTransport, waitFor
} from './support/device-runtime.mjs';
import { testFixture } from './support/test-resources.mjs';

const {DeviceFeatures, shouldSuspendBackgroundTransportAfterVoicePermission} = await import('../entry/src/main/ets/models/DeviceFeatures.ets');
const createDevice = testFixture(DeviceFeatures, device => device.background());

const {VoiceAudioBridge} = await import('../entry/src/main/ets/platform/device/VoiceAudioBridge.ets');

const context = {};

async function bindDevice() {
  const fixture = makeClient();
  const confirmations = [];
  const device = createDevice();
  device.bind(fixture.model, context, (title, message, approve, deny) => {
    confirmations.push({title, message, approve, deny});
  });
  await device.sync();
  await device.refreshVoice();
  return {device, fixture, confirmations};
}

function registerFrame(transport) {
  return transport.sent.find((frame) => frame.type === 'register_phone');
}

function toolResults(transport, callId) {
  return transport.sent.filter((frame) => frame.type === 'tool_result' && frame.call_id === callId);
}

function readyFrame(target, features = ['resume']) {
  return {type: 'ready', protocol: 2, target, input_rate: 8000, output_rate: 8000, features};
}

async function startVoice(device, transport) {
  await device.startVoice();
  const stream = transport.streams[0];
  assert.ok(stream, 'voice opens its own authenticated extension stream');
  return stream;
}

test('rebinding phone tools retires the previous subscription and never retargets its late event',async()=>{
 native.reset();const {device,fixture:first}=await bindDevice(),old=first.state.deviceEvent,second=makeClient({manager:'work'});
 device.bind(second.model,context,()=>{});await device.sync();assert.equal(first.state.deviceEvent,undefined);assert.deepEqual(first.state.transport.sent.at(-1).tools,[]);
 old(JSON.stringify({type:'tool_call',call_id:'foreign',name:'phone_device_info',args:{}}));await new Promise(resolve=>setImmediate(resolve));assert.equal(toolResults(second.state.transport,'foreign').length,0);assert.equal(toolResults(first.state.transport,'foreign').length,0);
 second.state.deviceEvent(JSON.stringify({type:'tool_call',call_id:'current',name:'phone_device_info',args:{}}));await waitFor(()=>toolResults(second.state.transport,'current').length===1);assert.equal(toolResults(first.state.transport,'current').length,0);
 device.bind(first.model,context,()=>{});await device.sync();assert.equal(second.state.deviceEvent,undefined);assert.deepEqual(second.state.transport.sent.at(-1).tools,[]);assert.equal(typeof first.state.deviceEvent,'function');
});

test('a new call waits for slow teardown and stale callbacks cannot consume its playback', async () => {
  native.reset();
  const bridge = new VoiceAudioBridge();
  await bridge.start(16000, 24000, () => {});
  const oldInput = audioHarness.capturers[0], oldOutput = audioHarness.renderers[0];
  const write = bridge.writeListener;
  const gate = Promise.withResolvers();
  oldInput.stop = () => gate.promise;
  const stopping = bridge.stop();
  const starting = bridge.start(16000, 24000, () => {}, true);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(audioHarness.rendererCalls, 1);
  assert.equal(oldOutput.released, false);
  gate.resolve();
  await Promise.all([stopping, starting]);
  assert.ok(oldInput.released && oldOutput.released);
  bridge.enqueue(pcm(8, 0x55));
  const stale = pcm(8, 0x11);
  write(stale);
  assert.ok(new Uint8Array(stale).every(value => value === 0));
  assert.ok(oldOutput.drain(8).data.every(value => value === 0));
  assert.ok(audioHarness.renderers[1].drain(8).data.every(value => value === 0x55));
  await bridge.stop();
});

test("old background cleanup cannot cancel a foreground owner's new phone approval",async()=>{
 native.reset();const {device,fixture}=await bindDevice();let release,stops=0;device.voiceAudio.stop=async()=>{if(++stops===1)await new Promise(resolve=>release=resolve);};const background=device.background();await waitFor(()=>!!release);
 const second=makeClient({manager:'work'}),confirmations=[];device.bind(second.model,context,(_title,_message,approve)=>confirmations.push(approve));await device.sync();second.state.deviceEvent(JSON.stringify({type:'tool_call',call_id:'new-call',name:'phone_clipboard_set',args:{text:'new owner'}}));await waitFor(()=>confirmations.length===1);
 device.voiceCaptions=[{role:'assistant',text:'new caption'}];release();await background;assert.equal(device.voiceCaptions[0].text,'new caption');confirmations[0]();await waitFor(()=>native.clipboard.writes.length===1);assert.deepEqual(native.clipboard.writes,['new owner']);
});

test('denied phone permissions keep sensitive tools unregistered and block direct calls', async () => {
  native.reset();
  for (const id of [permission.contacts, permission.contactsWrite, permission.calendarRead, permission.calendarWrite,
    permission.location, permission.clipboardRead]) native.setPermission(id, 'denied');

  const {device, fixture} = await bindDevice();
  const registration = registerFrame(fixture.state.transport);
  assert.ok(registration);
  const names = registration.tools.map((tool) => tool.name).sort();
  assert.deepEqual(names, ['phone_clipboard_set', 'phone_device_info', 'phone_location_search']);
  assert.equal(device.toolCount, 3);

  device.receive(JSON.stringify({type: 'tool_call', call_id: 'denied-contacts',
    name: 'phone_contacts_search', args: {query: 'Ada'}}));
  await waitFor(() => toolResults(fixture.state.transport, 'denied-contacts').length === 1);
  assert.match(toolResults(fixture.state.transport, 'denied-contacts')[0].content[0].text, /denied/i);
  assert.equal(native.contacts.queryCount, 0);
  assert.deepEqual(native.permissionRequests, []);
  await device.endVoice();
});

test('phone registration marks simulator hardware from productModel and leaves ordinary models false', async () => {
  native.reset();
  native.deviceInfo.productModel = 'HarmonyOS Emulator X';
  const simulator = await bindDevice();
  assert.equal(registerFrame(simulator.fixture.state.transport).simulator, true);
  await simulator.device.endVoice();

  native.reset();
  native.deviceInfo.productModel = 'HUAWEI-Pura-80';
  native.deviceInfo.productSeries = 'Pura';
  const phone = await bindDevice();
  assert.equal(registerFrame(phone.fixture.state.transport).simulator, false);
  await phone.device.endVoice();
});

test('a delayed phone write stays scoped to its original manager while target changes', async () => {
  native.reset();
  const {device, fixture, confirmations} = await bindDevice();
  const originalTransport = fixture.state.transport;
  const call = JSON.stringify({type: 'tool_call', call_id: 'clipboard-once', name: 'phone_clipboard_set',
    args: {text: 'approved text'}});

  device.receive(call);
  await waitFor(() => confirmations.length === 1);
  assert.deepEqual(native.clipboard.writes, []);

  fixture.state.setTarget('machine-2', 'session-2');
  device.contextChanged();
  await device.sync();
  confirmations[0].approve();
  confirmations[0].approve();
  await waitFor(() => native.clipboard.writes.length === 1 && toolResults(originalTransport, 'clipboard-once').length === 1);

  assert.deepEqual(native.clipboard.writes, ['approved text']);
  assert.equal(fixture.model.target(), 'session:session-2');
  assert.equal(toolResults(originalTransport, 'clipboard-once').length, 1);
  assert.equal(fixture.state.transport, originalTransport);
  await device.endVoice();
});

test('a manager switch cancels a pending phone confirmation before the local write', async () => {
  native.reset();
  const {device, fixture, confirmations} = await bindDevice();
  const originalTransport = fixture.state.transport;
  device.receive(JSON.stringify({type: 'tool_call', call_id: 'cancel-on-scope-change', name: 'phone_clipboard_set',
    args: {text: 'must not be copied'}}));
  await waitFor(() => confirmations.length === 1);

  fixture.state.manager = 'work';
  fixture.model.profile.manager = 'work';
  const replacement = new TestTransport('app-work');
  fixture.state.transport = replacement;
  device.contextChanged();
  await device.sync();
  confirmations[0].approve();
  await waitFor(() => device.callState.size === 0);

  assert.deepEqual(native.clipboard.writes, []);
  assert.equal(toolResults(originalTransport, 'cancel-on-scope-change').length, 0);
  assert.equal(toolResults(replacement, 'cancel-on-scope-change').length, 0);
  await device.endVoice();
});

test('a delayed approved write never returns its result over a replacement app transport', async () => {
  native.reset();
  const {device, fixture, confirmations} = await bindDevice();
  const originalTransport = fixture.state.transport;
  device.receive(JSON.stringify({type: 'tool_call', call_id: 'transport-change', name: 'phone_clipboard_set',
    args: {text: 'approved while the old call was visible'}}));
  await waitFor(() => confirmations.length === 1);

  let releaseWrite;
  native.clipboard.writeGate = new Promise((resolve) => { releaseWrite = resolve; });
  confirmations[0].approve();
  await waitFor(() => native.clipboard.writes.length === 1);
  const replacement = new TestTransport('reconnected-app');
  fixture.state.transport = replacement;
  releaseWrite();
  await waitFor(() => device.callState.size === 0);

  assert.equal(toolResults(originalTransport, 'transport-change').length, 0);
  assert.equal(toolResults(replacement, 'transport-change').length, 0);
  await device.endVoice();
});

test('voice sends the exact selected target and rejects a ready frame for another target', async () => {
  native.reset();
  const {device, fixture} = await bindDevice();
  const stream = await startVoice(device, fixture.state.transport);
  const start = stream.sent.find((frame) => frame.type === 'start');
  assert.ok(start);
  assert.equal(start.protocol, 2);
  assert.deepEqual(start.target, {machine_id: 'machine-1', session_id: 'session-1'});
  assert.equal(audioHarness.rendererCalls, 0);
  assert.equal(audioHarness.capturerCalls, 0);

  stream.emitBinary(pcm(4, 0x11));
  assert.equal(device.voiceAudio.playbackBytes, 0);
  stream.emitText(readyFrame({machine_id: 'machine-1', session_id: 'different-session'}));
  await waitFor(() => device.voiceActive === false);

  assert.equal(device.voiceStatus, 'voice_protocol_unsupported');
  assert.equal(audioHarness.rendererCalls, 0);
  assert.equal(audioHarness.capturerCalls, 0);
  await device.endVoice();
});

test('a target change invalidates an old voice stream before it can start audio', async () => {
  native.reset();
  const {device, fixture} = await bindDevice();
  const stream = await startVoice(device, fixture.state.transport);
  const oldTarget = stream.sent.find((frame) => frame.type === 'start').target;

  fixture.state.setTarget('machine-2', 'session-2');
  device.contextChanged();
  await waitFor(() => device.voiceActive === false);
  stream.emitText(readyFrame(oldTarget));
  await new Promise((resolve) => setTimeout(resolve, 0));

  assert.equal(audioHarness.rendererCalls, 0);
  assert.equal(audioHarness.capturerCalls, 0);
  assert.equal(device.voiceStatus, 'voice_ready');
  await device.endVoice();
});

test('voice cannot capture or send PCM before a valid ready frame', async () => {
  native.reset();
  const {device, fixture} = await bindDevice();
  const stream = await startVoice(device, fixture.state.transport);

  stream.emitBinary(pcm(8, 0x22));
  assert.equal(device.voiceReady, false);
  assert.equal(audioHarness.rendererCalls, 0);
  assert.equal(audioHarness.capturerCalls, 0);
  assert.equal(stream.binarySent.length, 0);

  const start = stream.sent.find((frame) => frame.type === 'start');
  stream.emitText(readyFrame(start.target, []));
  await waitFor(() => audioHarness.capturers.length === 1);
  assert.equal(stream.binarySent.length, 0);
  audioHarness.capturers[0].emitRead(pcm(8, 0x33));
  assert.equal(stream.binarySent.length, 1);
  await device.endVoice();
});

test('the actual voice audio bridge bounds early playback and clear drops queued PCM', async () => {
  native.reset();
  audioHarness.delayNextRenderer = true;
  const bridge = new VoiceAudioBridge();
  const starting = bridge.start(8000, 8000, () => {});
  await waitFor(() => audioHarness.rendererCalls === 1);

  bridge.enqueue(pcm(32000, 0x11));
  bridge.enqueue(pcm(32000, 0x22));
  assert.equal(bridge.playbackBytes, 48000);
  audioHarness.resolveRenderer();
  await starting;

  const rendered = audioHarness.renderers[0].drain(48000).data;
  assert.ok(rendered.subarray(0, 16000).every((byte) => byte === 0x11));
  assert.ok(rendered.subarray(16000).every((byte) => byte === 0x22));
  assert.equal(bridge.playbackBytes, 0);

  bridge.enqueue(pcm(64, 0x44));
  bridge.clear();
  assert.equal(audioHarness.renderers[0].flushCalls, 1);
  assert.ok(audioHarness.renderers[0].drain(64).data.every((byte) => byte === 0));
  await bridge.stop();
});

test('voice interrupt flushes queued PCM and end releases audio and clears later frames', async () => {
  native.reset();
  const {device, fixture} = await bindDevice();
  const stream = await startVoice(device, fixture.state.transport);
  const start = stream.sent.find((frame) => frame.type === 'start');
  stream.emitText(readyFrame(start.target, []));
  await waitFor(() => audioHarness.capturers.length === 1);

  stream.emitBinary(pcm(32, 0x55));
  assert.equal(device.voiceAudio.playbackBytes, 32);
  device.interrupt();
  assert.equal(device.voiceAudio.playbackBytes, 0);
  assert.equal(stream.sent.some((frame) => frame.type === 'interrupt'), true);
  assert.equal(audioHarness.renderers[0].flushCalls, 1);

  // In-flight PCM from the cut reply is dropped until `clear` (or `reply{start}` / timeout) (#33206).
  stream.emitBinary(pcm(32, 0x66));
  assert.equal(device.voiceAudio.playbackBytes, 0);
  stream.emitText({type: 'clear'});
  stream.emitBinary(pcm(32, 0x77));
  assert.equal(device.voiceAudio.playbackBytes, 32);
  await device.endVoice();
  assert.equal(device.voiceAudio.playbackBytes, 0);
  assert.equal(audioHarness.renderers[0].released, true);
});

test('late audio initialization is released after end, background, and scope change', async () => {
  for (const stopKind of ['end', 'background', 'scope']) {
    native.reset();
    audioHarness.delayNextRenderer = true;
    const {device, fixture} = await bindDevice();
    const stream = await startVoice(device, fixture.state.transport);
    const start = stream.sent.find((frame) => frame.type === 'start');
    stream.emitText(readyFrame(start.target, []));
    await waitFor(() => audioHarness.rendererCalls === 1);

    if (stopKind === 'end') await device.endVoice();
    else if (stopKind === 'background') await device.background();
    else {
      fixture.state.manager = 'work';
      fixture.model.profile.manager = 'work';
      device.contextChanged();
      await waitFor(() => device.voiceActive === false);
    }

    audioHarness.resolveRenderer();
    await waitFor(() => audioHarness.renderers.length === 1 && audioHarness.renderers[0].released);
    await new Promise((resolve) => setTimeout(resolve, 0));
    assert.equal(audioHarness.capturerCalls, 0, stopKind + ' must stop stale initialization before capture');
    await device.endVoice();
  }
});

test('same-target reconnect resumes only server runs and transcript history; old mic PCM is not replayed', async () => {
  native.reset();
  const {device, fixture} = await bindDevice();
  const transport = fixture.state.transport;
  const first = await startVoice(device, transport);
  const firstTarget = first.sent.find((frame) => frame.type === 'start').target;
  first.emitText(readyFrame(firstTarget, ['resume']));
  await waitFor(() => audioHarness.capturers.length === 1);

  const oldCapture = audioHarness.capturers[0];
  const staleMicrophoneCallback = oldCapture.readSnapshot();
  oldCapture.emitRead(pcm(8, 0x12));
  assert.equal(first.binarySent.length, 1);

  first.emitText({type: 'transcript', id: 'line-1', role: 'assistant', text: 'partial', final: false});
  first.emitText({type: 'transcript', id: 'line-1', role: 'assistant', text: 'completed line', final: true});
  first.emitText({type: 'run', id: 'run-working', task: 'Continue task', state: 'working', msg_ids: ['message-1'], base_seq: 4});
  first.emitText({type: 'run', id: 'run-new-state', task: 'Future state', state: 'future_server_state'});
  first.emitText({type: 'ask', interaction_id: 'touch-decision', state: 'asking'});

  assert.equal(device.voiceCaptions.length, 1);
  assert.equal(device.voiceCaptions[0].text, 'completed line');
  assert.equal(device.voiceRuns.find((run) => run.id === 'run-new-state').state, 'unknown');
  assert.equal(native.decisionRefreshes, 1);
  assert.equal(native.decisionMutations, 0);

  first.emitState('closed');
  await waitFor(() => transport.streams.length === 2 && transport.streams[1].sent.some((frame) => frame.type === 'start'), 3000);
  const second = transport.streams[1];
  const resumed = second.sent.find((frame) => frame.type === 'start');
  assert.deepEqual(resumed.target, firstTarget);
  assert.deepEqual(resumed.history, [{role: 'assistant', text: 'completed line'}]);
  assert.deepEqual(resumed.resume.runs.map((run) => run.id), ['run-working']);
  assert.equal(resumed.resume.runs.some((run) => run.id === 'run-new-state'), false);

  staleMicrophoneCallback(pcm(8, 0x77));
  assert.equal(second.binarySent.length, 0);
  second.emitText(readyFrame(firstTarget, ['resume']));
  await waitFor(() => audioHarness.capturers.length === 2);
  assert.equal(second.binarySent.length, 0);
  audioHarness.capturers[1].emitRead(pcm(8, 0x88));
  assert.equal(second.binarySent.length, 1);
  await device.endVoice();
});

async function bindLegacyVoice(info = {protocol: 1}) {
  const fixture = makeClient(); fixture.model.selected.kind = 'conversation'; fixture.model.mainId = fixture.model.selected.id;
  native.extensionInfo = info;
  const device = createDevice(); device.bind(fixture.model, context, () => {});
  await device.sync(); await device.refreshVoice();
  return {device, fixture};
}

test('legacy voice uses only the main chat and waits for its V1 ready before PCM', async () => {
  native.reset(); const {device, fixture} = await bindLegacyVoice();
  assert.equal(device.voiceProtocol, 1); assert.equal(device.canStartVoice(), true);
  const stream = await startVoice(device, fixture.state.transport);
  assert.deepEqual(stream.sent[0], {type:'start'});
  assert.equal(audioHarness.capturers.length,0);stream.emitBinary(pcm(8));assert.equal(device.voiceAudio.playbackBytes,0);
  stream.emitText({type:'ready',input_rate:8000,output_rate:8000});
  await waitFor(()=>audioHarness.capturers.length===1);
  audioHarness.capturers[0].emitRead(pcm(8));assert.equal(stream.binarySent.length,1);
  stream.emitText({type:'transcript',id:'v1',role:'assistant',text:'partial',final:false});
  stream.emitText({type:'transcript',id:'v1',role:'assistant',text:'complete',final:true});
  stream.emitText({type:'transcript',id:'v1',role:'assistant',text:'late overwrite',final:false});
  assert.equal(device.voiceCaptions[0].text,'complete');
  stream.emitText({type:'tool',id:'first',label:'Search'});stream.emitText({type:'tool',id:'second',label:'Read'});
  stream.emitText({type:'tool',id:'first',done:true});assert.equal(device.voiceToolLabel,'Read');
  stream.emitText({type:'tool',id:'second',done:true});assert.equal(device.voiceToolLabel,'');
  stream.emitText({type:'run',id:'unsupported',state:'working'});stream.emitText({type:'ask',interaction_id:'unsupported'});
  assert.equal(device.voiceRuns.length,0);assert.equal(native.decisionRefreshes,0);
  await device.endVoice();assert.equal(audioHarness.capturers[0].released,true);
});

test('legacy voice cannot accidentally route an Agent or secondary chat to the main chat', async () => {
  native.reset(); const {device, fixture} = await bindLegacyVoice();
  fixture.model.selected.kind='session'; await device.refreshVoice();
  assert.equal(device.voiceStatus,'voice_main_only');assert.equal(device.canStartVoice(),false);
  await device.startVoice();assert.equal(fixture.state.transport.streams.length,0);
  fixture.model.selected.kind='conversation';fixture.model.mainId='another-main';await device.refreshVoice();
  assert.equal(device.canStartVoice(),false);await device.endVoice();
});

test('voice negotiates known versions and never starts audio for an unnegotiated ready', async () => {
  for (const highest of [1,2,3]) {
    native.reset(); const {device,fixture}=await bindLegacyVoice({protocol:highest,features:['resume']});
    assert.equal(device.voiceProtocol,Math.min(2,highest));
    const stream=await startVoice(device,fixture.state.transport);
    const start=stream.sent[0];assert.equal(start.protocol,highest===1?undefined:2);
    stream.emitText({type:'ready',protocol:3,target:start.target,input_rate:8000,output_rate:8000});
    await waitFor(()=>!device.voiceActive);assert.equal(audioHarness.capturers.length,0);assert.equal(device.voiceStatus,'voice_protocol_unsupported');
  }
  for(const protocol of [0,-1,2.5,'2']) {
    native.reset();const {device,fixture}=await bindLegacyVoice({protocol});assert.equal(device.canStartVoice(),false);
    await device.startVoice();assert.equal(fixture.state.transport.streams.length,0);await device.endVoice();
  }
});

test('only an authenticated missing legacy info route selects V1 fallback', async () => {
  const {HttpFailure} = await import('persona-device:hub-transport');
  for(const status of [404,401,403,503]) {
    native.reset();const fixture=makeClient();fixture.model.selected.kind='conversation';fixture.model.mainId=fixture.model.selected.id;
    const originalRepo=fixture.model.repo.bind(fixture.model);
    fixture.model.repo=()=>{const repo=originalRepo();const original=repo.call;repo.call=async path=>{if(path.endsWith('/info'))throw new HttpFailure(status,'test');return original(path)};return repo};
    const device=createDevice();device.bind(fixture.model,context,()=>{});await device.sync();await device.refreshVoice();
    assert.equal(device.canStartVoice(),status===404);if(status===404)assert.equal(device.voiceProtocol,1);
    await device.endVoice();
  }
});

test('a delayed legacy discovery cannot replace a captured Agent call protocol while connecting', async () => {
  native.reset();const {device,fixture}=await bindDevice();
  const originalRepo=fixture.model.repo.bind(fixture.model);let resolveInfo,resolveConnect,infoStarted=false;
  fixture.model.repo=()=>{const repo=originalRepo();const call=repo.call;repo.call=async path=>{
    if(path.endsWith('/info')){infoStarted=true;return new Promise(resolve=>resolveInfo=resolve)}return call(path)
  };return repo};
  const discovery=device.refreshVoice();await waitFor(()=>infoStarted);
  const originalStream=fixture.state.transport.stream.bind(fixture.state.transport);
  fixture.state.transport.stream=path=>{const stream=originalStream(path);const connect=stream.connect.bind(stream);stream.connect=async(...args)=>{await connect(...args);await new Promise(resolve=>resolveConnect=resolve)};return stream};
  const opening=device.startVoice();await waitFor(()=>!!resolveConnect);
  resolveInfo({protocol:1});await discovery;assert.equal(device.voiceProtocol,2);
  resolveConnect();await opening;
  const stream=fixture.state.transport.streams[0],start=stream.sent[0];assert.equal(start.protocol,2);assert.equal(start.target.session_id,fixture.model.selected.id);
  stream.emitText(readyFrame(start.target));await waitFor(()=>audioHarness.capturers.length===1);
  await device.endVoice();
});

test('native alarms separate Persona clock items from meetings and require the confirmed phone owner for writes',async()=>{
 native.reset();native.alarmAllowed=true;
 native.alarmRows.push({reminderId:99,reminderReq:{reminderType:1,title:'Private synthetic meeting',groupId:'persona.meeting.99'}});
 const {device,fixture,confirmations}=await bindDevice();
 device.abilityContext={abilityInfo:{bundleName:'synthetic.test',name:'EntryAbility'}};
 const registered=registerFrame(fixture.state.transport).tools.map(t=>t.name);
 for(const name of ['phone_alarm_create','phone_timer_start','phone_alarms_list','phone_alarm_cancel','phone_alarm_pause','phone_alarm_resume'])assert.ok(registered.includes(name));
 const call=(id,name,args)=>fixture.state.deviceEvent(JSON.stringify({type:'tool_call',call_id:id,name,args}));
 const result=async(id)=>{await waitFor(()=>toolResults(fixture.state.transport,id).length);return toolResults(fixture.state.transport,id).at(-1);};
 const decode=async(id)=>JSON.parse((await result(id)).content[0].text);
 call('list-one','phone_alarms_list',{});assert.deepEqual(await decode('list-one'),{count:0,alarms:[]});
 call('bad-time','phone_alarm_create',{time:'25:99'});assert.equal((await result('bad-time')).is_error,true);assert.equal(confirmations.length,0);
 call('deny','phone_timer_start',{seconds:91,label:'Refused timer'});await waitFor(()=>confirmations.length===1);confirmations[0].deny();
 assert.equal((await result('deny')).is_error,true);assert.equal(native.alarmRows.length,1);
 call('timer','phone_timer_start',{seconds:91,label:'Synthetic timer'});
 await waitFor(()=>confirmations.length===2);assert.ok(confirmations[1].message.includes('Synthetic timer'));confirmations[1].approve();
 const receipt=await decode('timer');assert.equal(receipt.seconds,91);assert.equal(receipt.state,'countdown');
 call('timer','phone_timer_start',{seconds:91,label:'Synthetic timer'});await waitFor(()=>toolResults(fixture.state.transport,'timer').length===2);
 assert.equal(native.alarmRows.length,2);
 call('list-two','phone_alarms_list',{});const timers=await decode('list-two');assert.equal(timers.count,1);assert.equal(timers.alarms[0].id,receipt.id);
 call('cancel','phone_alarm_cancel',{id:receipt.id});await waitFor(()=>confirmations.length===3);
 native.alarmRows[1].reminderReq.title='Updated while dialog was open';confirmations[2].approve();
 assert.equal((await result('cancel')).is_error,true);assert.equal(native.alarmRows.length,2);
 call('cancel-now','phone_alarm_cancel',{id:receipt.id});await waitFor(()=>confirmations.length===4);confirmations[3].approve();
 assert.deepEqual(await decode('cancel-now'),{id:receipt.id,cancelled:true});assert.equal(native.alarmRows[0].reminderId,99);
 call('created','phone_alarm_create',{time:'08:35',repeat:['fri','mon'],label:'Synthetic alarm'});
 await waitFor(()=>confirmations.length===5);confirmations[4].approve();
 assert.deepEqual((await decode('created')).schedule,{time:'08:35',repeat:['mon','fri']});
 call('scoped','phone_timer_start',{seconds:21,label:'Stale owner'});
 await waitFor(()=>confirmations.length===6);
 const next=makeClient({manager:'next'});device.bind(next.model,context,()=>{});confirmations[5].approve();
 await device.sync();assert.equal(native.alarmRows.length,2);
 native.alarmAllowed=false;await device.sync();
 assert.ok(!next.state.transport.sent.filter(m=>m.type==='register_phone').at(-1).tools.some(t=>t.name==='phone_alarms_list'));
});

test('Wave 28B: established voice call persists across chat navigation and supports sayVoiceText + resendVoiceRun', async () => {
  native.reset();
  const { device, fixture } = await bindDevice();
  const stream = await startVoice(device, fixture.state.transport);
  const start = stream.sent.find((frame) => frame.type === 'start');
  assert.equal(start.speech_gate, true, 'protocol-2 voice start must opt into speech_gate for Send Anyway');
  stream.emitText(readyFrame(start.target, ['resume', 'speech_gate']));
  await waitFor(() => audioHarness.capturers.length === 1);

  assert.equal(device.voiceActive, true);
  assert.equal(device.isVoiceBoundTo('machine-1', 'session-1'), true);

  // Non-fatal error frame records voiceNoticeCode separately without overwriting live voiceStatus
  stream.emitText({ type: 'error', code: 'machine_offline', message: 'Mac is offline', fatal: false });
  assert.equal(device.voiceNoticeCode, 'machine_offline');
  assert.equal(device.voiceNotice, 'Mac is offline');
  assert.equal(device.voiceStatus, 'voice_listening');

  // Navigate to another chat -> established voice call stays active for CallReturnPill!
  fixture.state.setTarget('machine-2', 'session-2');
  device.contextChanged();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(device.voiceActive, true);
  assert.equal(device.isVoiceBoundTo('machine-1', 'session-1'), true);
  assert.equal(device.isVoiceBoundTo('machine-2', 'session-2'), false);

  // Type a line (`say()`) sends `{ type: 'text', text }`
  assert.equal(device.sayVoiceText('Check staging logs'), true);
  assert.deepEqual(stream.sent.at(-1), { type: 'text', text: 'Check staging logs' });

  // Refused runs support Resend, Clear and Send (`clear_draft`), and Send Anyway (`unprompted` + `resendable`)
  stream.emitText({ type: 'run', id: 'run-draft', task: 'Run build', state: 'refused', code: 'input_draft', clearable: 'old draft', resendable: true });
  assert.equal(device.canResendVoiceRun('run-draft'), true);
  assert.equal(device.resendVoiceRun('run-draft', true), true);
  assert.deepEqual(stream.sent.at(-1), { type: 'resend', id: 'run-draft', clear_draft: 'old draft' });

  stream.emitText({ type: 'run', id: 'run-gate', task: 'Deploy now', state: 'refused', code: 'unprompted', resendable: true });
  assert.equal(device.canResendVoiceRun('run-gate'), true);
  assert.equal(device.resendVoiceRun('run-gate', false), true);
  assert.deepEqual(stream.sent.at(-1), { type: 'resend', id: 'run-gate' });

  await device.endVoice();
  assert.equal(device.voiceActive, false);
});

test('Wave 88: refreshVoice survives mid-flight target selection and canStartVoice recovers after voice_target_unavailable', async () => {
  native.reset();
  const { device, fixture } = await bindDevice();
  fixture.model.selected = undefined;
  let releaseInfo;
  let infoStarted = false;
  const originalRepo = fixture.model.repo.bind(fixture.model);
  fixture.model.repo = () => {
    const repo = originalRepo();
    const call = repo.call;
    repo.call = async (path, ...rest) => {
      if (path.endsWith('/info')) {
        infoStarted = true;
        return new Promise((resolve) => { releaseInfo = resolve; });
      }
      return call(path, ...rest);
    };
    return repo;
  };
  const discovery = device.refreshVoice();
  await waitFor(() => infoStarted);
  // Target becomes selected while /info is still in flight (cold-start assistant load race).
  fixture.state.setTarget('machine-1', 'session-1');
  releaseInfo({ protocol: 2, features: ['resume'] });
  await discovery;
  assert.equal(device.voiceExtensionId, 'voice.extension');
  assert.equal(device.voiceStatus, 'voice_ready');
  assert.equal(device.canStartVoice(), true);

  // Even if discovery settled while no target was selected, choosing a target later enables voice start.
  device.voiceStatus = 'voice_target_unavailable';
  assert.equal(device.canStartVoice(), true);
  device.voiceStatus = 'voice_main_only';
  assert.equal(device.canStartVoice(), true);
});

test('Wave 88: first-time mic permission modal backgrounding preserves voice start, syncs targetKey, and aborts on target switch', async () => {
  native.reset();
  const { device, fixture } = await bindDevice();
  // Simulate chat navigation to a fresh side conversation where deviceFeatures.targetKey was not refreshed yet.
  fixture.state.setTarget('machine-2', 'session-side');
  native.setPermission(permission.microphone, 'not_determined');
  native.onPermissionRequest = async () => {
    await device.background();
    native.setPermission(permission.microphone, 'granted');
    setTimeout(() => { device.foreground(); }, 10);
  };
  await device.startVoice();
  assert.equal(fixture.state.transport.streams.length, 1);
  const start = fixture.state.transport.streams[0].sent.find((frame) => frame.type === 'start');
  assert.equal(start?.protocol, 2);
  assert.deepEqual(start?.target, { machine_id: 'machine-2', session_id: 'session-side' });
  await device.endVoice();

  // If the user switches target while the permission modal is open, voice start must still abort.
  native.setPermission(permission.microphone, 'not_determined');
  native.onPermissionRequest = async () => {
    await device.background();
    fixture.state.setTarget('machine-3', 'session-other');
    native.setPermission(permission.microphone, 'granted');
    setTimeout(() => { device.foreground(); }, 10);
  };
  await device.startVoice();
  assert.equal(fixture.state.transport.streams.length, 1);
});

test('Wave 88: protocol-1 voice rejects non-main targets across cold start and explicit target lock', async () => {
  native.reset();
  native.extensionInfo = { protocol: 1, features: [] };
  const fixture = makeClient();
  fixture.model.mainId = 'main-conv';
  fixture.state.setTarget('machine-1', 'session-agent');
  const device = createDevice();
  device.bind(fixture.model, context, () => {});
  await device.sync();
  // Simulate cold start before discovery has populated voiceExtensionId/voiceProtocol.
  device.voiceExtensionId = '';
  device.voiceProtocol = 0;
  await device.startVoice();
  assert.equal(fixture.state.transport.streams.length, 0);
  assert.equal(device.voiceStatus, 'voice_main_only');

  // Explicit target lock on a side conversation must also reject protocol-1 voice.
  const started = await device.startVoiceForTarget(fixture.model, 'machine-1', 'side-conv', 'Side', 'conversation');
  assert.equal(started, false);
  assert.equal(fixture.state.transport.streams.length, 0);
});

test('Wave 88: permission return waits for Hub reconnect and background denial flushes deferred cleanup without clobbering newer starts', async () => {
  native.reset();
  const { device, fixture } = await bindDevice();
  let cleanupHookCount = 0;
  DeviceFeatures.onPermissionBackgroundCleanup = () => { cleanupHookCount++; };
  try {
    // Returning from Settings while Hub is still reconnecting wakes promptly on notifyConnectionReady() (< 500ms, not 1500ms timeout).
    native.setPermission(permission.microphone, 'denied');
    native.onPermissionRequest = async () => {
      await device.background();
      fixture.model.connected = false;
      native.setPermission(permission.microphone, 'granted');
      setTimeout(() => { device.foreground(); }, 10);
      setTimeout(() => {
        fixture.model.connected = true;
        device.notifyConnectionReady();
      }, 30);
    };
    const startedAt = Date.now();
    await device.startVoice();
    assert.ok(Date.now() - startedAt < 500, 'notifyConnectionReady() must wake waiter well before the 1500ms fallback timeout');
    assert.equal(fixture.state.transport.streams.length, 1);
    assert.equal(cleanupHookCount, 0);
    await device.endVoice();

    // Denying permission while staying backgrounded runs deferred cleanup hook once.
    native.setPermission(permission.microphone, 'denied');
    native.onPermissionRequest = async () => {
      await device.background();
    };
    await device.startVoice();
    assert.equal(device.voiceStatus, 'voice_microphone_denied');
    assert.equal(cleanupHookCount, 1);

    // Stale permission callback settling while a newer start awaits foreground must not trigger cleanup or clear newer start's state.
    await device.foreground();
    let releaseOldPerm;
    let releaseNewPerm;
    let callIndex = 0;
    native.setPermission(permission.microphone, 'not_determined');
    native.onPermissionRequest = async () => {
      callIndex++;
      if (callIndex === 1) {
        await new Promise((resolve) => { releaseOldPerm = resolve; });
        throw new Error('stale_cancelled');
      }
      await device.background();
      await new Promise((resolve) => { releaseNewPerm = resolve; });
      native.setPermission(permission.microphone, 'granted');
    };
    const oldStart = device.startVoice();
    await waitFor(() => !!releaseOldPerm);
    await device.background();
    await device.endVoice();
    await device.foreground();
    const newStart = device.startVoice();
    await waitFor(() => !!releaseNewPerm);
    assert.equal(device.isRequestingVoicePermission(), true);
    // Grant newStart first so it enters waitForForegroundAfterPermission() with isRequestingVoicePermission() === false,
    // then settle stale oldStart while still backgrounded — stale finally must NOT fire cleanupHook!
    releaseNewPerm();
    await new Promise((resolve) => setTimeout(resolve, 10));
    releaseOldPerm();
    await oldStart;
    assert.equal(cleanupHookCount, 1);
    assert.notEqual(device.voiceStatus, 'voice_microphone_denied');
    await device.foreground();
    await newStart;
    assert.equal(fixture.state.transport.streams.length, 2);
    await device.endVoice();
  } finally {
    DeviceFeatures.onPermissionBackgroundCleanup = undefined;
  }
  assert.equal(shouldSuspendBackgroundTransportAfterVoicePermission(false, false, false, false), true);
  assert.equal(shouldSuspendBackgroundTransportAfterVoicePermission(false, false, false, true), false);
  assert.equal(shouldSuspendBackgroundTransportAfterVoicePermission(false, false, true, false), false);
  assert.equal(shouldSuspendBackgroundTransportAfterVoicePermission(false, true, false, false), false);
  assert.equal(shouldSuspendBackgroundTransportAfterVoicePermission(true, false, false, false), false);
});
