import test from 'node:test';
import { widgetRouteParams } from '../entry/src/main/ets/core/CardRoutes.ts';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
const state={ready:true,foregrounded:0,background:0,activated:0,recordingStops:0,dictationStops:0,lookUnbinds:0,localeAnnouncements:0,language:'default',notifications:[],xiaoYiRoutes:[],query:Promise.resolve(),init:Promise.resolve()};
globalThis.__personaAbilityTest=state;
registerHooks({
 resolve(specifier,context,next){
  if(context.parentURL?.endsWith('/EntryAbility.ets')){
   if(specifier==='../core/WireCompatibility')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/ContinuationState')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/XiaoYiRoutes')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/NativeShortcuts')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/HomeShortcuts')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/ShareExtensionFlow')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/MeetingGuard')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/FleetLiveState')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../core/PushNotificationPolicy')return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
   if(specifier==='../models/Wire')return {url:new URL(specifier+'.ets',context.parentURL).href,shortCircuit:true};
   return {url:'ability-test:'+specifier,shortCircuit:true};
  }
  return next(specifier,context);
 },
 load(url,context,next){
  if(url.startsWith('ability-test:'))return {format:'module',shortCircuit:true,source:`const s=globalThis.__personaAbilityTest;
   export const phoneTextSize={attach(){},refresh(scale){s.fontScale=scale;},detach(){}};
   export const parseDebugMockHubLaunch=params=>params.mockHubUrl ? {appearance:params.mode,language:params.locale} : undefined;
   export const phonePasswordLogin={receive(uri){if(!s.expectPasswordReturn || uri!==s.expectPasswordReturn)return false;s.receivedPasswordReturn=uri;return true;}};
   export const AbilityConstant={OnContinueResult:{AGREE:0,REJECT:1},MemoryLevel:{MEMORY_LEVEL_MODERATE:0,MEMORY_LEVEL_LOW:1,MEMORY_LEVEL_CRITICAL:2}},ConfigurationConstant={ColorMode:{COLOR_MODE_LIGHT:1,COLOR_MODE_DARK:2,COLOR_MODE_NOT_SET:0}},Want={},common={};
   export const appMemoryOptimizer={async evictFilePages(files){s.evictedPages=(s.evictedPages||[]).concat(files);},async evictModuleFilePages(modules){s.evictedModules=(s.evictedModules||[]).concat(modules);}};
   export const nativeMemoryOptimizer={handleMemoryLevel(level,evictFiles,evictModules){if(level>=1 && evictFiles)evictFiles(['libpersona_core_ohos.so','libpersona_ssh.so','libpersona_ssh_core.so']).catch(()=>{});if(level>=2 && evictModules)evictModules(['entry']).catch(()=>{});}};
   export function registerNativeCoreProjections(){s.nativeCoreRegistered=(s.nativeCoreRegistered||0)+1;return [];}
   export function registerNativeCoreContinuity(){s.nativeCoreContinuityRegistered=(s.nativeCoreContinuityRegistered||0)+1;return true;}
   export function registerNativeScreenVideoDecoder(){s.nativeScreenVideoRegistered=(s.nativeScreenVideoRegistered||0)+1;}
   export function clearNativeCoreCaches(){s.nativeCoreCachesCleared=(s.nativeCoreCachesCleared||0)+1;}
   export const rpc={};
   export class UIAbility {context={config:{fontSizeScale:1},resourceManager:{getOverrideConfiguration:()=>({}),getOverrideResourceManager(){return this;}},getApplicationContext:()=>({setColorMode(){}})};callee={on(m,cb){s.callees=s.callees||{};s.callees[m]=cb;},off(m){if(s.callees)delete s.callees[m];}};}
   export const window={};export const Strings={bind(){},refresh(){}};export const tr=(k)=>k;
   export const XiaoYiRuntimeContext={bind(){s.contextBound=(s.contextBound||0)+1;}};
   export const IntentSuggestionsService={async clearAll(){s.suggestionsCleared=(s.suggestionsCleared||0)+1;},scheduleStatusShare(ctx,p,w){s.scheduledSuggestions=s.scheduledSuggestions||[];s.scheduledSuggestions.push({ctx,p,w});},resetSchedule(){s.suggestionsScheduleReset=(s.suggestionsScheduleReset||0)+1;}};
   export const clearHomeShortcutsOnForget=async()=>{};export const readCachedRecentChatShortcutsSync=()=>[];export const syncHomeShortcutsFromModel=()=>{s.shortcutSyncs++;};export const nativeHomeShortcuts={async loadRecentChats(){return [];},
     verifiedQuickRecordLaunch(_ctx,uri,params){return !uri && params.testVerified === true;}};
   export const cancelWorkSchedulerOnForget=async()=>{};export const nativeWorkScheduler={schedulePeriodicRefresh(){return true;},cancelPeriodicRefresh(){return true;},async peekReconcileNeededOnResume(){return undefined;},async clearReconcileNeededOnResume(){},async consumeReconcileNeededOnResume(){return undefined;}};
   export const nativeHandPreference={async attach(){},detach(){},onBackground(){s.handStops++;},onForeground(){s.handStarts++;}};
   export const nativeReadAloud={async shutdown(){s.readAloudShutdowns=(s.readAloudShutdowns||0)+1;}};
   export const nativeHarmonyShare={suspend(){s.harmonyShareSuspended=(s.harmonyShareSuspended||0)+1;},resume(){s.harmonyShareResumed=(s.harmonyShareResumed||0)+1;},unregisterAll(){s.harmonyShareUnregistered=(s.harmonyShareUnregistered||0)+1;}};
   export const refreshWidgetFromModelNow=async()=>{s.widgetRefreshes=(s.widgetRefreshes||0)+1;};export const drainPendingWidgetTodoToggles=async()=>0;export const prunePendingWidgetTogglesForHub=async()=>{};
   export const claimPendingShareHandoff=async(...args)=>s.claimHandoff?.(...args);
   export const purgeShareHandoffsForHub=async()=>{};
   export const clipboardOfferWatcher={onBackground(){s.clipboardStops++;},async onForeground(){s.clipboardStarts++;}};
   export const documentScanBridge={cancelActive(){s.scanStops++;}};
   export const ShareReceiver={isShareWant(w){return w?.action==='ohos.want.action.sendData';},async parseWant(w){const t=w?.parameters?.text||'';return t?{hasContent:true,title:'',text:t,url:'',draftText:t,route:{dest:'share',profile:'',manager:'',machine:'',session:'',autoStart:false,text:t,title:'',url:''}}:{hasContent:false,title:'',text:'',url:'',draftText:''};}};
   export const nativeMeetingServices={async initialize(){s.meetingRefreshes=(s.meetingRefreshes||0)+1},setRecordingEvent(){},
     receive(parameters){if(parameters.personaMeetingType==='persona.meeting.reminder' && parameters.occurrence)s.meetingOpens=(s.meetingOpens||0)+1}};
   export const NOTIFICATION_ACTION='persona.notification.OPEN';export const nativeNotifications={refresh:()=>s.query};
   export const LIVE_VIEW_ACTION='persona.liveview.OPEN';export const LIVE_VIEW_BACKGROUND_GRACE_MS=15000;
   export const nativeLiveView={setBackgroundGraceMs(){},async startOrUpdateRecording(){},async stopRecording(){},async startOrUpdateMeeting(){},async stopMeeting(){},async startOrUpdateSwarm(){},async stopSwarm(){},async receiveFleetEvent(){},async stopNow(){}};
   export const DeviceFeatures={onVoiceLifecycle:undefined};
   export const shouldSuspendBackgroundTransportAfterVoicePermission=(visible,pending,voice,urgent)=>!visible&&!pending&&!voice&&!urgent;
   export const deviceFeatures={voiceActive:false,notifyConnectionReady(){},isRequestingVoicePermission:()=>s.requestingPermission,async background(keep){s.deviceBackgrounds.push(keep);},async foreground(){s.deviceForegrounds++;},async stopBackgroundVoiceIfCancelled(){}};
   export const UrgentCallCenter={onUrgentCallLifecycle:undefined};
   export const urgentCallCenter={hasActiveCall(){return false;},async hangUp(){s.urgentCallHangups=(s.urgentCallHangups||0)+1;}};
   export const nativeVoipCall={async cleanup(){s.voipCleanups=(s.voipCleanups||0)+1;}};
   export const NativeDictation={cancelActive(){s.dictationStops++;}};
   export const KnowledgeRecording={onRecordingLiveEvent:undefined,onUploadLifecycle:undefined,onEndedElsewhereNotice:undefined,hasActiveCapture(){return false;},async backgroundAll(){s.recordingStops++;},async stopActiveCaptureById(){return false;}};
   export const toastCenter={error(msg){s.toastErrors=(s.toastErrors||[]);s.toastErrors.push(msg);},info(){}};
   export const activeRecordingsStore={
     lastError:'',lastFailureStatus:0,lastFailureCode:'',
     findById(){return undefined;},
     configure(){},
     async stopRecording(_model,id,manager=''){
       s.stopCalls=(s.stopCalls||[]);
       s.stopCalls.push({id,manager});
       if(s.stopFailure){
         this.lastFailureStatus=s.stopFailure.status||0;
         this.lastFailureCode=s.stopFailure.code||'';
         this.lastError=s.stopFailure.error||'supervision_meeting_stop_failed';
         return '';
       }
       return 'stopping';
     }
   };
   export const NativeRecording={onCaptureLifecycle:undefined,onPlaybackLifecycle:undefined};
   export const TranscriptModel={snapshotPacker:undefined};
   export const packTranscriptSnapshot=async()=>'{}';
   export class HttpFailure extends Error { constructor(status = 0, code = '') { super(code || 'failed'); this.status = status; this.code = code; } }
   export const HubTransport={setSessionPathPreference(){}};
   export const nativeNetResilience={subscribe(){return()=>{};},start(){},stop(){}};
   export const harmonyNetworkTelemetry={onBackground(){s.telemetry.push('background');},onForeground(){s.telemetry.push('foreground');}};
   export const nativeBackgroundContinuity={initialize(){},onTaskCancelled(){return()=>{};},hasActiveMode(){return false;},async acquireContinuousTask(){return false;},async releaseContinuousTask(){},async runWithSuspendDelay(_r,fn){s.suspendDelays=(s.suspendDelays||0)+1;await fn();},async stopAll(){}};
   export const nativePushKit={async initialize(){return false;},shutdown(){}};
   export const deviceLook={async initialize(){},async bind(owner){if(owner===undefined)s.lookUnbinds++;}};
   export const nativeEnvironment={get foreground(){return s.foreground;},set foreground(value){s.foreground=value;},update(){},bindWindow(){},unbindWindow(){}};
   export const nativeDesktopStatusBar={async initialize(){return false;},setActionHandler(){},async syncFromModel(){},async refreshForLocaleOrLock(){},async forgetProfile(){},async shutdown(){s.desktopStatusBarShutdowns=(s.desktopStatusBarShutdowns||0)+1;}};
   export const nativeFloatWindow={bindAbilityContext(){},bindWindowStage(){},unbindWindowStage(){},setRestoreActionHandler(){},updatePulseSummary(){},syncFromModel(){s.floatSyncs++;},async focusMainWindow(){},async closeAllSubWindows(){},async forgetProfile(){},async shutdown(){s.floatWindowShutdowns=(s.floatWindowShutdowns||0)+1;}};
   export const AgentViewCore={fallback:null};export function nativeAgentViews(input){return input;}export function clearAgentListSortCaches(){}
   export const ClientModel={registerForgetHook(fn){s.forgetHooks=s.forgetHooks||[];s.forgetHooks.push(fn);s.forgetHook=async(id,ctx)=>{for(const h of s.forgetHooks)await h(id,ctx);};},registerStatusHook(fn){s.statusHooks=s.statusHooks||[];s.statusHooks.push(fn);s.statusHook=(p,w,ctx)=>{for(const h of s.statusHooks)h(p,w,ctx);};},registerMemoryTrimHook(fn){s.memoryTrimHooks=s.memoryTrimHooks||[];s.memoryTrimHooks.push(fn);},registerModelSyncHook(fn){s.modelSyncHooks=s.modelSyncHooks||[];s.modelSyncHooks.push(fn);s.notifyModelSyncHooks=()=>{for(const h of s.modelSyncHooks)h(client,{});};}};
   export const client={section:12,workspaceStatus(){return s.workspaceStatus || 'offline';},connectDebugMockHub:(_context,spec)=>({appearance:spec.appearance,language:spec.language||'default',announceLanguage(){s.mockAnnouncements++;}}),closeDebugMockHub(){s.mockClosed=true;},
    get ready(){return s.ready;},set ready(value){s.ready=value;},get connected(){return !!s.connected;},set connected(value){s.connected=value;},appearance:0,get language(){return s.language;},announceLanguage(){s.localeAnnouncements++;},error:'',demo:false,get profile(){return s.profile||{id:'',manager:''};},get profiles(){return s.profiles||[];},initialize:()=>{s.initializations++;return s.init;},activateForeground(){s.activated++;},async foregrounded(){s.foregrounded++;},async background(keep){s.background++;s.keepTransport=keep;},suspendBackgroundTransport(){},async shutdown(){s.background++;},async openNotification(target){s.notifications.push(target);},openXiaoYiRoute(route){s.xiaoYiRoutes.push(route);},receiveShareHandoff(env){s.shareHandoffs=(s.shareHandoffs||[]);s.shareHandoffs.push(env);return true;},async reconcileWrites(){},queueContinuation(){},setPushRouteRegistered(){},handleNetworkResilienceEvent(){},trimMemory(level){s.trimmedMemory=(s.trimmedMemory||[]);s.trimmedMemory.push(level);}};
  `};
  if(url.endsWith('.ets')||url.endsWith('.ts'))return {format:'module',shortCircuit:true,source:stripTypeScriptTypes(readFileSync(new URL(url),'utf8').replace(/@ObservedV2\s*/g,'').replace(/@Trace\s+/g,''))};
  return next(url,context);
 }
});
const {default:EntryAbility}=await import('../entry/src/main/ets/entryability/EntryAbility.ets');
const turn=()=>new Promise(resolve=>setTimeout(resolve,0));
function reset(){Object.assign(state,{
 foreground:true,telemetry:[],initializations:0,shortcutSyncs:0,floatSyncs:0,mockAnnouncements:0,keepTransport:undefined,requestingPermission:false,
 deviceBackgrounds:[],deviceForegrounds:0,clipboardStops:0,clipboardStarts:0,scanStops:0,handStops:0,handStarts:0,
 ready:true,connected:false,profile:{id:'',manager:''},profiles:[],stopCalls:[],toastErrors:[],stopFailure:null,foregrounded:0,background:0,activated:0,recordingStops:0,dictationStops:0,lookUnbinds:0,localeAnnouncements:0,language:'default',notifications:[],xiaoYiRoutes:[],scheduledSuggestions:[],suggestionsScheduleReset:0,harmonyShareSuspended:0,harmonyShareResumed:0,harmonyShareUnregistered:0,forgetHooks:[],statusHooks:[],modelSyncHooks:[],query:Promise.resolve(),init:Promise.resolve()});}
test('fresh mock Wants replace the window without stale callbacks or paired startup taking it back', async () => {
 for (const coldMock of [false, true]) {
  reset(); state.mockClosed = false;
  let release; state.init = new Promise(resolve => release = resolve);
  const ability = new EntryAbility(), loads = [], colors = [], locales = [];
  ability.context.getApplicationContext = () => ({ setColorMode: mode => colors.push(mode) });
  ability.context.resourceManager = { getOverrideConfiguration: () => ({}),
   getOverrideResourceManager(config) { locales.push(config.locale); return this; } };
  const want = (mode, locale) => ({ parameters: { mockHubUrl: 'http://127.0.0.1:18088', mode, locale } });
  const light = want(1, 'en-US');
  ability.onCreate(coldMock ? light : {}, {});
  ability.onWindowStageCreate({ getMainWindowSync() {}, loadContent(page, done) { loads.push(done); } });
  if (!coldMock) ability.onNewWant(light, {});
  ability.onNewWant(want(2, 'zh-CN'), {});
  assert.deepEqual(locales, ['en-US', 'zh-CN']);
  for (const done of loads.reverse()) done({ code: 0 });
  release(); await turn();
  assert.deepEqual(colors, [2]);
  const count = loads.length;
  ability.onNewWant({ action: 'persona.notification.OPEN', parameters: { session: 'normal' } }, {});
  await turn();
  assert.equal(state.mockClosed, true);
  assert.equal(loads.length, count + 1);
  assert.equal(colors.at(-1), 0);
  assert.deepEqual(state.notifications, [{ session: 'normal' }]);
  ability.onDestroy();
 }
});

const mockWant = { parameters: { mockHubUrl: 'http://127.0.0.1:18088' } };

test('a late load error cannot fail restored content on the same model or a destroyed stage', t => {
  reset();
  const ability = new EntryAbility(), loads = [];
  const stage = { getMainWindowSync() {}, loadContent(_page, done) { loads.push(done); } };
  ability.onCreate(mockWant, {});
  t.after(() => ability.onDestroy());
  const model = ability.mockWindow;
  model.error = '';
  ability.onWindowStageCreate(stage);
  ability.onWindowStageRestore(stage);
  loads[1]({ code: 0 });
  loads[0]({ code: 1 });
  assert.equal(model.error, '');

  ability.onWindowStageRestore(stage);
  ability.onWindowStageDestroy();
  loads[2]({ code: 1 });
  assert.equal(model.error, '');

  ability.onWindowStageCreate(stage);
  loads[3]({ code: 1 });
  assert.equal(model.error, 'failed');
});

test('normal initialization finishing under a mock replays sync and pending routes exactly once', async () => {
 reset(); state.ready = false;
 let release; state.init = new Promise(resolve => release = resolve);
 const ability = new EntryAbility();
 const target = { session: 'pending' };
 ability.onCreate({ action: 'persona.notification.OPEN', parameters: target }, {});
 ability.onNewWant(mockWant, {});
 state.ready = true; release(); await turn();
 state.notifyModelSyncHooks();
 assert.deepEqual([state.shortcutSyncs, state.floatSyncs], [0, 0]);
 assert.deepEqual(state.notifications, []);
 const next = { session: 'exit' };
 ability.onNewWant({ action: 'persona.notification.OPEN', parameters: next }, {});
 assert.deepEqual([state.shortcutSyncs, state.floatSyncs], [1, 1]);
 assert.deepEqual(state.notifications, [target, next]);
 ability.onNewWant(mockWant, {});
 ability.onNewWant({}, {});
 await turn();
 assert.deepEqual([state.initializations, state.shortcutSyncs, state.floatSyncs], [1, 1, 1]);
 assert.deepEqual(state.notifications, [target, next]);
 ability.onDestroy();
});

test('only normal windows forward visibility changes to network telemetry', () => {
 reset();
 const ability = new EntryAbility();
 ability.mockWindow = {};
 ability.onBackground();
 ability.onForeground();
 assert.deepEqual(state.telemetry, []);
 ability.mockWindow = undefined;
 state.ready = false;
 ability.onBackground();
 ability.onForeground();
 assert.deepEqual(state.telemetry, ['background', 'foreground']);
});

test('background mock exit preserves both the deferred startup notification and the exit notification in order', async () => {
 reset(); state.ready = false;
 let release; state.init = new Promise(resolve => release = resolve);
 const ability = new EntryAbility();
 const startup = { session: 'startup-bg' };
 const exitTarget = { session: 'exit-bg' };
 ability.onCreate({ action: 'persona.notification.OPEN', parameters: startup }, {});
 ability.onNewWant(mockWant, {});
 ability.onBackground();
 state.ready = true; release(); await turn();
 assert.deepEqual(state.notifications, []);
 ability.onNewWant({ action: 'persona.notification.OPEN', parameters: exitTarget }, {});
 await turn();
 assert.deepEqual(state.notifications, []);
 ability.onForeground();
 await turn();
 assert.deepEqual(state.notifications, [startup, exitTarget]);
 ability.onForeground();
 await turn();
 assert.deepEqual(state.notifications, [startup, exitTarget]);
 ability.onDestroy();
});

test('mock configuration changes announce only the active locale and cannot continue a paired session', async () => {
 reset(); state.profile = { id: 'hub', manager: 'personal' };
 const ability = new EntryAbility();
 ability.onCreate({}, {}); await turn();
 assert.equal(ability.onContinue({}), 0);
 ability.onNewWant(mockWant, {});
 const out = {};
 assert.equal(ability.onContinue(out), 1);
 assert.deepEqual(out, {});
 ability.onConfigurationUpdate({});
 ability.onNewWant({ parameters: { ...mockWant.parameters, locale: 'ja-JP' } }, {});
 ability.onConfigurationUpdate({});
 assert.deepEqual([state.mockAnnouncements, state.localeAnnouncements], [1, 0]);
 ability.onNewWant({}, {});
 ability.onConfigurationUpdate({});
 assert.equal(state.localeAnnouncements, 1);
 assert.equal(ability.onContinue({}), 0);
 ability.onDestroy();
});

test('warm mock replacement suspends normal inputs once and resumes only in the foreground', async () => {
 for (const background of [false, true]) {
  reset();
  const ability = new EntryAbility();
  ability.onCreate({}, {}); await turn();
  ability.onNewWant(mockWant, {});
  ability.onNewWant(mockWant, {});
  if (background) ability.onBackground();
  assert.deepEqual([state.clipboardStops, state.scanStops, state.handStops, state.harmonyShareSuspended,
   state.dictationStops, state.lookUnbinds, state.background], [1, 1, 1, 1, 1, 1, 1]);
  assert.deepEqual(state.deviceBackgrounds, [false]);
  assert.equal(state.keepTransport, false);
  ability.onNewWant({}, {});
  if (background) {
   assert.deepEqual([state.activated, state.foregrounded, state.deviceForegrounds], [0, 0, 0]);
   ability.onForeground();
  }
  await turn();
  assert.deepEqual([state.activated, state.foregrounded, state.deviceForegrounds,
   state.clipboardStarts, state.handStarts, state.harmonyShareResumed], [1, 1, 1, 1, 1, 1]);
  ability.onDestroy();
 }
});

test('backgrounding during a voice permission request keeps only the transport alive',async()=>{
 for(const pending of [true,false]){
  reset();
  const ability = new EntryAbility();
  ability.onCreate({}, {}); await turn();
  state.requestingPermission = pending;
  ability.onBackground(); await turn();
  assert.equal(state.keepTransport,pending);
  assert.deepEqual(state.deviceBackgrounds,[false]);
  ability.onDestroy(); await turn();
 }
});

test('a foreground permission query cannot reopen a connection after background or destroy',async()=>{
 for(const stop of ['onBackground','onDestroy']){
  reset();let release;state.query=new Promise(resolve=>release=resolve);const ability=new EntryAbility();ability.onForeground();ability[stop]();release();await turn();
  assert.equal(state.foregrounded,0);assert.equal(state.background,1);
  assert.equal(state.recordingStops,1);assert.equal(state.dictationStops,1);assert.equal(state.lookUnbinds,1);
 }
});
test('a notification arriving during cold initialization is retained and dispatched once ready',async()=>{
 reset();state.ready=false;let release;state.init=new Promise(resolve=>release=resolve);const ability=new EntryAbility();ability.onCreate({},{});
 const target={profile:'hub',manager:'personal',machine:'machine',session:'session'};ability.onNewWant({action:'persona.notification.OPEN',parameters:target},{});assert.equal(state.notifications.length,0);
 state.ready=true;release();await turn();assert.deepEqual(state.notifications,[target]);
});

test('matching system language reannounces live Hub locale after a configuration change',()=>{reset();const ability=new EntryAbility();ability.onConfigurationUpdate({});assert.equal(state.localeAnnouncements,1);state.language='ja-JP';ability.onConfigurationUpdate({});assert.equal(state.localeAnnouncements,1);});

test('a meeting reminder opens the recording page intent without starting a microphone or publishing a transcript',()=>{
 const a=new EntryAbility();state.meetingOpens=0;
 a.onNewWant({parameters:{personaMeetingType:'persona.meeting.reminder',occurrence:'synthetic-1'}},{});
 assert.equal(state.meetingOpens,1);
 a.onNewWant({parameters:{personaMeetingType:'not-a-reminder',occurrence:'synthetic-2'}},{});
 assert.equal(state.meetingOpens,1);
});

test('a matching system-browser return reaches the running password flow before pairing or navigation', () => {
 reset();
 const ability = new EntryAbility();
 const callback = 'persona://password-login?state=fixture';
 state.expectPasswordReturn = callback;
 try {
  ability.onNewWant({uri: callback}, {});
  assert.equal(state.receivedPasswordReturn, callback);
  assert.notEqual(state.pairingLink, callback);
 } finally {
  delete state.expectPasswordReturn;
  delete state.receivedPasswordReturn;
 }
});

test('a native text-size configuration is forwarded to the local display preference',()=>{reset();const ability=new EntryAbility();ability.onConfigurationUpdate({fontSizeScale:1.45});assert.equal(state.fontScale,1.45);});

test('a XiaoYi deep link arriving during cold initialization is retained and dispatched once ready', async () => {
 reset(); state.ready = false; let release; state.init = new Promise(resolve => release = resolve);
 const ability = new EntryAbility();
 ability.onCreate({ uri: 'persona://open?dest=session&profile=hub-1&manager=personal&machine=m1&session=s1' }, {});
 assert.equal(state.xiaoYiRoutes.length, 0);
 state.ready = true; release(); await turn();
 assert.equal(state.xiaoYiRoutes.length, 1);
 const parsed = JSON.parse(state.xiaoYiRoutes[0]);
 assert.equal(parsed.dest, 'session');
 assert.equal(parsed.machine, 'm1');
 assert.equal(parsed.session, 's1');
});

test('a legacy shortcut cannot bypass conflicting card aliases on cold or warm launch', async () => {
 reset();
 const parameters = { personaShortcut: 'quick_search', personaCardUri: 'persona://open/liveview?dest=agents',
   personaXiaoYiUri: 'persona://open/widget/PersonaWidgetCard?dest=meetings' };
 const ability = new EntryAbility();
 ability.onCreate({ parameters }, {});
 await turn();
 ability.onNewWant({ parameters }, {});
 assert.deepEqual(state.xiaoYiRoutes, []);
 ability.onNewWant({ parameters: { personaShortcut: 'quick_search' } }, {});
 assert.equal(JSON.parse(state.xiaoYiRoutes[0]).dest, 'search');
});

test('Quick Record checks native launch provenance before dispatch on cold and warm starts', async () => {
 reset();
 const params = widgetRouteParams('QuickRecordWidget', 'recording', 'hub', '', '', '', '', true);
 const ability = new EntryAbility();
 ability.onCreate({ parameters: params }, {});
 await turn();
 ability.onNewWant({ uri: params.personaCardUri, parameters: { ...params, testVerified: true } }, {});
 ability.onNewWant({ parameters: { ...params, testVerified: true } }, {});
 assert.deepEqual(state.xiaoYiRoutes.map(raw => {
   const route = JSON.parse(raw);
   return [route.dest, Boolean(route.autoStart)];
 }), [['recording', false], ['recording', false], ['recording', true]]);
});

test('a pairing link still routes to pairing and never enters the XiaoYi deep-link queue', () => {
 reset();
 const ability = new EntryAbility();
 ability.onNewWant({ uri: 'persona://pair?host=example.com&code=123456' }, {});
 assert.equal(state.xiaoYiRoutes.length, 0);
});

test('default share binding needs a paired profile, not a live network connection', async t => {
 reset();
 t.after(() => { delete state.claimHandoff; delete state.workspaceStatus; });
 const ability = new EntryAbility(), owners = [];
 state.claimHandoff = (_context, _token, reader) => { owners.push(reader.profileId); };
 state.profile = { id: 'hub', manager: 'personal' };
 const check = async () => {
  ability.consumeShareHandoffOnResume();
  await new Promise(setImmediate);
 };
 await check();
 state.profiles = [state.profile];
 state.workspaceStatus = 'workspace_pair_again';
 await check();
 state.workspaceStatus = 'offline';
 await check();
 assert.deepEqual(owners, ['', '', 'hub']);
});

test('a foreground reader waits for a crashed handoff lease, and backgrounding cancels the recheck', async t => {
 reset();
 t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.now() });
 t.after(() => { delete state.claimHandoff; });
 const ability = new EntryAbility();
 let attempts = 0;
 state.claimHandoff = (_context, _token, reader) => {
  attempts++;
  reader.retryAt(Date.now() + 500);
 };
 ability.consumeShareHandoffOnResume();
 await new Promise(setImmediate);
 t.mock.timers.tick(499);
 assert.equal(attempts, 1);
 t.mock.timers.tick(1);
 await new Promise(setImmediate);
 assert.equal(attempts, 2);
 ability.onBackground();
 t.mock.timers.tick(1000);
 assert.equal(attempts, 2);
 assert.equal(ability.shareLeaseTimer, -1);
});

test('an incoming system share Want survives cold onCreate -> onForeground transition without being dropped', async () => {
 reset();
 state.ready = false;
 let releaseInit;
 state.init = new Promise(resolve => releaseInit = resolve);
 const ability = new EntryAbility();
 ability.onCreate({ action: 'ohos.want.action.sendData', parameters: { text: 'Cold shared note' } }, {});
 ability.onForeground();
 await turn();
 assert.equal(state.xiaoYiRoutes.length, 0);
 state.ready = true;
 releaseInit();
 await turn();
 assert.equal(state.xiaoYiRoutes.length, 1);
 const parsed = JSON.parse(state.xiaoYiRoutes[0]);
 assert.equal(parsed.dest, 'share');
 assert.equal(parsed.text, 'Cold shared note');
});

test('an incoming system share Want stages a share draft route without auto-sending', async () => {
 reset();
 const ability = new EntryAbility();
 ability.onNewWant({ action: 'ohos.want.action.sendData', parameters: { text: 'Shared article excerpt' } }, {});
 await turn();
 assert.equal(state.xiaoYiRoutes.length, 1);
 const parsed = JSON.parse(state.xiaoYiRoutes[0]);
 assert.equal(parsed.dest, 'share');
 assert.equal(parsed.text, 'Shared article excerpt');
});

test('EntryAbility registers XiaoYi forget/status hooks onCreate and resets suggestion timers onDestroy', () => {
 reset();
 const ability = new EntryAbility();
 ability.onCreate({}, {});
 assert.equal(typeof state.forgetHook, 'function');
 assert.equal(typeof state.statusHook, 'function');
 const ctx = { tag: 'ctx' };
 state.statusHook(2, 1, ctx);
 assert.deepEqual(state.scheduledSuggestions, [{ ctx, p: 2, w: 1 }]);
 ability.onDestroy();
 assert.equal(state.suggestionsScheduleReset, 1);
 assert.equal(state.harmonyShareUnregistered, 1);
 assert.equal(state.desktopStatusBarShutdowns >= 1, true);
 assert.equal(state.floatWindowShutdowns >= 1, true);
});

test('EntryAbility suspends HarmonyShare onBackground, resumes onForeground, and unregisters onDestroy', () => {
 reset();
 const ability = new EntryAbility();
 ability.onCreate({}, {});
 ability.onBackground();
 assert.equal(state.harmonyShareSuspended, 1);
 assert.equal(state.harmonyShareUnregistered, 0);
 assert.equal(state.suspendDelays >= 1, true);
 ability.onForeground();
 assert.equal(state.harmonyShareResumed, 1);
 ability.onDestroy();
 assert.equal(state.harmonyShareUnregistered, 1);
});

test('EntryAbility.onMemoryLevel trims ClientModel caches and evicts native file pages under low/critical pressure', () => {
 reset();
 state.trimmedMemory = [];
 state.evictedPages = [];
 const ability = new EntryAbility();
 ability.onMemoryLevel(0);
 assert.deepEqual(state.trimmedMemory, [0]);
 assert.deepEqual(state.evictedPages, []);
 ability.onMemoryLevel(1);
 assert.deepEqual(state.trimmedMemory, [0, 1]);
 assert.deepEqual(state.evictedPages, ['libpersona_core_ohos.so', 'libpersona_ssh.so', 'libpersona_ssh_core.so']);
});

test('MEETING_GUARD_END queues across cold start until connected, forwards manager, maps 404 recording_not_found, and routes MEETING_GUARD body tap to meetings', async () => {
 reset();
 state.ready = false;
 state.connected = false;
 state.profile = { id: 'hub-1', manager: 'assistant' };
 state.profiles = [{ id: 'hub-1', manager: 'assistant' }];
 const rid = '11111111-2222-4333-8444-555555555555';
 let releaseInit;
 state.init = new Promise((resolve) => { releaseInit = resolve; });
 state.stopFailure = { status: 404, code: 'recording_not_found', error: 'supervision_meeting_stop_failed' };

 const ability = new EntryAbility();
 ability.onCreate({
  action: 'persona.notification.OPEN',
  parameters: {
   profile: 'hub-1',
   manager: 'work-mgr',
   notificationCategory: 'MEETING_GUARD',
   notificationAction: 'MEETING_GUARD_END',
   recording_id: rid
  }
 }, {});

 state.ready = true;
 releaseInit();
 await turn();
 assert.equal(state.stopCalls.length, 0, 'MEETING_GUARD_END must not discard before client.connected');

 state.connected = true;
 state.notifyModelSyncHooks();
 await turn();
 assert.deepEqual(state.stopCalls, [{ id: rid, manager: 'work-mgr' }]);
 assert.deepEqual(state.toastErrors, ['meeting_guard_end_already_ended']);

 reset();
 state.ready = true;
 state.connected = true;
 ability.onNewWant({
  action: 'persona.notification.OPEN',
  parameters: {
   profile: 'hub-1',
   manager: 'work-mgr',
   notificationCategory: 'MEETING_GUARD',
   link: '/meetings',
   recording_id: rid
  }
 }, {});
 assert.equal(state.notifications.length, 0, 'MEETING_GUARD body tap must not trigger session lookup');
 assert.equal(state.xiaoYiRoutes.length, 1);
 assert.equal(JSON.parse(state.xiaoYiRoutes[0]).dest, 'recording');
});
