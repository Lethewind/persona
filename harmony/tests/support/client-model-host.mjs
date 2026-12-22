import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';
import { registerSnapshotTaskpool } from './session-snapshot-taskpool.mjs';
import { resolveArkTSImport } from './arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/ClientModel.ets') && specifier === '../core/PhoneInterfaceStyle')
      return {url:new URL('../core/PhoneInterfaceStyle.ts',context.parentURL).href,shortCircuit:true};
    if ((context.parentURL?.endsWith('/Compatibility.ets') || context.parentURL?.endsWith('/ClientModel.ets')) && specifier === '../core/ChatForwardWire')
      return {url:new URL('../core/ChatForwardWire.ts',context.parentURL).href,shortCircuit:true};
    if (context.parentURL?.endsWith('/ClientModel.ets') && specifier === '../core/Markdown')
      return {url:new URL('../core/Markdown.ts',context.parentURL).href,shortCircuit:true};
    if (specifier === '@kit.ArkTS') return {url:'client-boundary:'+specifier,shortCircuit:true};
    if (specifier === '../core/SessionSnapshot' || context.parentURL?.endsWith('/SessionSnapshot.ts') && specifier === './TranscriptCache' || context.parentURL?.endsWith('/BotmuxSettings.ts') && (specifier === './BotmuxPresentation' || specifier === './UnreadQuietRules') || context.parentURL?.endsWith('/WithdrawnMessages.ts') && specifier === './WireCompatibility') return {url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true};
    if (specifier === '@kit.ArkTS') return {url:'client-boundary:'+specifier,shortCircuit:true};
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore', './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision', '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan', '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent', '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity', '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention', './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubModules', '../core/HubCompat', '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit', '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/CountsView', '../core/NotificationSettings', '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation', '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover', '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet', '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return {url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true};
      }
      return {url: 'client-boundary:' + specifier, shortCircuit: true};
    }
    if (context.parentURL?.endsWith('/AssistantView.ets')) {
      if (specifier === '@kit.ArkTS') return {url:'client-boundary:'+specifier,shortCircuit:true};
      if (specifier.startsWith('.')) { const base=new URL(specifier,context.parentURL); return {url:base.href+(existsSync(new URL(base.href+'.ts'))?'.ts':'.ets'),shortCircuit:true}; }
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets') || context.parentURL?.endsWith('/HubRepository.ets') || context.parentURL?.endsWith('/MutationStore.ets')) {
      if (['./Wire','./TodoViewWire','./IDsWire','./HubRepository','./InteractionDecision','./MutationStore','./DemoTransport','./TaskRouteCompat'].includes(specifier)) return {url:new URL(specifier+'.ets',context.parentURL).href,shortCircuit:true};
      if (specifier==='../core/StorageOwnership' || specifier==='../core/DemoRichMediaFixtures' || specifier==='../core/ClientLocale' || specifier==='../core/SupervisionFleet') return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
      return {url:'client-boundary:'+specifier,shortCircuit:true};
    }
    if (context.parentURL?.endsWith('/InboxWorkspace.ets') || context.parentURL?.endsWith('/TodoWorkspace.ets') || context.parentURL?.endsWith('/TodoHubView.ets') || context.parentURL?.endsWith('/TodoViewWire.ets') || context.parentURL?.endsWith('/TodoPhoneSections.ets') || context.parentURL?.endsWith('/PhoneTodoDetailEditor.ets') ||
      context.parentURL?.endsWith('/MessageImage.ets') || context.parentURL?.endsWith('/RemoteDocument.ets')) {
      if (specifier === '@kit.ArkTS' || specifier === '../platform/HubTransport') return {url:'client-boundary:'+specifier,shortCircuit:true};
      if (specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    }
    if((context.parentURL?.endsWith('/SessionArchive.ets') || context.parentURL?.endsWith('/SessionRelations.ets')||context.parentURL?.endsWith('/NavigationContext.ets')||context.parentURL?.endsWith('/ChatDraftStore.ets')||context.parentURL?.endsWith('/Compatibility.ets'))&&specifier==='./Wire')return {url:new URL('./Wire.ets',context.parentURL).href,shortCircuit:true};
    if(context.parentURL?.endsWith('/QuestionWorkspace.ets') && specifier==='./Wire')return {url:new URL('./Wire.ets',context.parentURL).href,shortCircuit:true};
    if (context.parentURL?.endsWith('.ets') && (specifier === '../core/OutboundSenders' || specifier === '../core/ItemsLoadRecovery' || specifier === '../core/SupervisionFleet' || specifier === '../core/DriverDescriptor')) return {url:new URL(specifier+'.ts',context.parentURL).href,shortCircuit:true};
    if(context.parentURL?.endsWith('/AgentAttention.ets') || context.parentURL?.endsWith('/AgentViews.ets') || context.parentURL?.endsWith('/InteractionDecision.ets')&&specifier.startsWith('.'))return {url:new URL(specifier+'.ets',context.parentURL).href,shortCircuit:true};
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('client-boundary:')) return {format: 'module', shortCircuit: true, source: `
      export const hilog={info(){}};
      export class HttpFailure extends Error { constructor(status=0,codeOrUnknown=false,unknownOrPending=false,pending=false,userMessage='') { super(typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'synthetic failure'); this.status=status; this.code=typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'request_failed'; this.userMessage=userMessage; this.resultUnknown=typeof codeOrUnknown==='string'?unknownOrPending:codeOrUnknown; this.resultPending=typeof codeOrUnknown==='string'?pending:unknownOrPending; } }
      export class HubTransport {constructor(config){globalThis.clientTestTransports?.push(config);} async request(...args){return globalThis.clientTestRequest(...args);} close(){} } export class EndpointConfig {constructor(baseUrl='',hubId='',token='',pin='',managerId='',alternateUrls=[]){Object.assign(this,{baseUrl,hubId,token,pin,managerId,alternateUrls});}} export class CredentialVault {}
      export class LocalStore { data=new Map(); revision(){return 0;} accepts(){return true;} async put(k,v) {this.data.set(k,v);} async get(k) { return this.data.get(k)||''; } async remove(k){this.data.delete(k);} async updateRecords(mainKey,epoch,values,deletions,current,expected){ if(!current()||!this.accepts(mainKey,epoch))throw new Error('scope_retired'); if(expected){for(const [k,prev] of expected){if((this.data.get(k)||'')!==prev)throw new Error('request_updated');}} const backup=new Map(this.data); try{ if(values.has(mainKey))await this.put(mainKey,values.get(mainKey),epoch); for(const [k,v] of values){if(k!==mainKey)await this.put(k,v,epoch);} for(const k of deletions)await this.remove(k,epoch); if(!current()||!this.accepts(mainKey,epoch))throw new Error('scope_retired'); }catch(e){this.data=backup;throw e;} } allowHub() {} async purgeHub(hub) {for(const key of this.data.keys())if(globalThis.clientIsHubStateKey(key,hub))this.data.delete(key);} }
      export class HubRepository {} export class TranscriptModel {
        constructor(row, repository, local, key, publish, failure, preview) { Object.assign(this, { repository, publish, failure, preview }); }
        async open() {}
        async latest() { this.reads = (this.reads || 0) + 1; }
        close() { this.closed = true; }
      } export class SessionWorkspace {}
      export class SshTunnel { initialize(){} stop(){} async bind(client){this.client=client;} async acquire(){if(globalThis.clientSshAcquire)return globalThis.clientSshAcquire(this.client);return undefined;} async forget(){} }
      export class KnowledgeRecording { static async forgetProfile(){} }
      export const dictationPreference = {choice:"auto",last:"",load(){},remember(){}};
      export const deviceLook = {async forgetHub(){}};
      export class Pairing {
        static async selectRoutes(candidates, _hubId, _manual, admit) {
          const primary = candidates[0].url;
          const url = globalThis.clientPairingAddress ? await globalThis.clientPairingAddress(primary) : primary;
          if (!admit()) throw new Error('request_updated');
          return { winner: candidates.find(candidate => candidate.url === url), attempts: [] };
        }
      } export class PairingTarget {} export class MutationRecord {} export class MutationStore { static forgetHub() {} }
      export class ChatAttachments { static allowHub() {} static async forgetHub() {} static suppressStoredSnapshot(...args) {globalThis.clientAttachmentSuppressed?.push(args);} static async commitStoredSnapshot(...args) {globalThis.clientAttachmentCommits?.push(args);if(globalThis.clientAttachmentCommitGate)await globalThis.clientAttachmentCommitGate();} }
      export function clearImagePreviews() {}
      export const common = {};
      export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionCode: 1000000 }) };
      export const preferences = { async getPreferences(){ return { getSync:()=>'', putSync(){}, async flush(){} }; } };
      export const replyTranslationStore = { pauseAll(){}, resumeAll(){}, resetAll(){}, async loadLocalPrefs(){}, toggle(){}, retry(){}, async setDefaultReplyMode(){}, async fetchRemotePrefs(){ return { enabled:false, target:'zh-Hans', mail:true }; }, async saveRemotePrefs(){ return true; } };
      export class ReplyTranslationOwner { constructor(scopeKey='', callDirect=async()=>({}), deviceId=async()=>'') { this.scopeKey=scopeKey; this.callDirect=callDirect; this.deviceId=deviceId; } }
      export const url = {URL:{parseURL:value=>new URL(value)}};
      export const util = {TextEncoder:class {static create(){return new this();}encodeInto(value){return new TextEncoder().encode(value);}},generateRandomUUID:()=> 'synthetic-operation-'+(++globalThis.clientTestUUID)};
      export const tr = key => key; export const Strings = {refresh(){}}; export const i18n = {getSystemLanguage(){return 'zh-CN';},System:{setAppPreferredLanguage(value){globalThis.clientLanguageChanges?.push(value);}}};
      export const segment = encodeURIComponent;
      export const withSourceContext = text => text;
      export const messageDisplay = text => text;
      export const nativeNotifications = {async clear(){},features(){return ['elicitation'];}};
      export const nativeLiveView = {async initialize(){},async receiveFleetEvent(){},async syncFromModel(){},async stopNow(){},setForeground(){}};
      export function decodeContinuationState(){return undefined;}
      export async function clearWidgetSnapshot(){}
      export function scheduleWidgetSnapshotSync(){}
      export const conversationTopicsStore = { forgetHub(){}, invalidate(){}, reconnect(){} };
      export function parseReplyTokenUsage(){ return undefined; }
      export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
      export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
      export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
      export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
    `};
    if (url.endsWith('.ets')) return {format:'module', shortCircuit:true, source:stripTypeScriptTypes(readFileSync(new URL(url),'utf8').replace(/@ObservedV2\s*/g,'').replace(/@Trace\s+/g,''))};
    return next(url, context);
  }
});
registerSnapshotTaskpool();
const {isHubStateKey}=await import('../../entry/src/main/ets/core/StorageOwnership.ts');globalThis.clientIsHubStateKey=isHubStateKey;
globalThis.clientTestUUID=0;
