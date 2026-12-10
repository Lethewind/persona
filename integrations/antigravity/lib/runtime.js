import { coldTailPage, coldTipPage, createColdHistoryCache } from "./cold-history.js";
import {
  boundedOption,
  createColdStartGate,
  DEFAULT_COLD_START_GATE_MS,
  DEFAULT_SHARED_ADMISSION_WAIT_MS,
  MAX_COLD_START_GATE_MS,
  MAX_SHARED_ADMISSION_WAIT_MS,
  resolveSharedAcpMax,
} from "./start-gate.js";
import{createTurnLiveTracker,turnOutputTokensFromSteps}from"./live-tps.js";import{createSessionStateStore}from"./session-state.js";import{createSummaryStateStore,isAgentIntroducedHead,isOrcaWorkerHead}from"./summary-db.js";import{createFileVersions}from"./file-versions.js";import{fileMtimeMs,historyMs,scanBrainIds}from"./history.js";import{backgroundRow,backgroundStart,extractBackground,isBackgroundReport}from"./background.js";import{daemonBinary,mcpServers,contextOpening,fileTagPattern}from"./compat.js";import{contextWrapped,MCP_SERVER_NAMES,wirePackageName}from"../../runtime-sdk/lib/compat.js";import{createHash,randomBytes}from"node:crypto";import{constants,existsSync,lstatSync,mkdirSync,readdirSync,readFileSync,statSync,writeFileSync}from"node:fs";import{homedir}from"node:os";import{basename,join,resolve}from"node:path";import"node:sqlite";import{setTimeout as delay}from"node:timers/promises";import{pathToFileURL}from"node:url";import{createRuntime,installCurrent,interactionId,isPagePrompt,page,RpcError,snippet,summaryOf,verifyPackage}from"../../runtime-sdk/index.js";import{isAssistantDir}from"../../runtime-sdk/lib/identity.js";import{AgyAcpClient,sweepOrphanLaunchDirs}from"./acp.js";import{createCompatProbe,incompatibleError}from"./probe.js";import{inspectImage}from"./media-guard.js";import{readMediaImage}from"./media.js";import{discoverModels,EFFORT_SUFFIX,isOrchestratorModel,mapModels}from"./models.js";import{isAuthenticationRequired,isInterruptedErrorText,nativeErrorStep,streamedErrorInfo}from"./errors.js";import{credentialStampReader}from"./sign-in.js";import{quotaFromUsageCli,usageAccountFromQuota}from"./usage.js";import{API_KEY_METHOD,discoverProviderModels,geminiKeyMode,redactLog}from"./provider.js";import{AgyAcpPool,isNativeOAuthChannel,NativeOAuthRecovery,NATIVE_UNSET,normalizeChannel}from"./pool.js";import{isPolicyDir,parsePolicyVersion,POLICY_DIR_NAME,policyDigest,policyDirOf,policyTemplateKey,readPolicy,readPolicyMeta,removePolicy,splitPolicy,splitPolicyNotes,SUPERVISION_ERROR_CODE,sweepOrphanPolicies,syncPolicy}from"./policy.js";import{buildInboxAgyArgs,GUEST_POLICY_ERROR_CODE,INBOX_ORIGIN,INBOX_PERMISSION_MODES,INBOX_POLICY_ERROR_CODE,isGuestToolAllowed,isInboxKnowledgeReadAllowed,isInboxOwnStepsReadAllowed,isInboxPersonaMcpAllowed,isInboxToolPermissionDenied,isIsolatedPersonaMcpSchemaReadAllowed,normalizeGuestPolicy,normalizeInboxPolicy,removeInboxSettings,SAFE_TOKEN_RE,writeGuestSettings,writeInboxSettings}from"./inbox-policy.js";import{HUGE_TRANSCRIPT_READ_BYTES,agyModeToPersona,captureTranscriptCursor,cleanAssistantText,cleanUserText,clearCheckpointIndexes,clearExtOutputSizeCache,completedReply,externalOutputMetaOf,finishTurnDuration,forkReplyPosition,forkStepIndex,getCachedTranscriptSteps,getCheckpointIndex,getTranscriptRawCheckpoints,hasCachedItems,hasCachedTranscript,hydrateExternalSizesAsync,hydrateExternalSizesSync,insertTurnDuration,isCompactCommand,isObservedWake,isUpdateStepsTool,itemWeight,LABEL,LIVE_TOOL_USE_ID,MAX_TRANSCRIPT_CACHE_BYTES,abortErr,beginHighWork,clearPagingBrain,makeWorkCtrl,mapElicitationAnswer,mapElicitationRequest,mapPermissionToolCall,hasExternalOutput,modelWork,nativeWorking,normalizePriority,personaModeToAgy,pinPagingBrain,promoteWorkCtrl,lookupCachedItem,PREFIX,protectActiveTranscript,protectBrainDir,readCheckpointSliceAsync,readTranscript,readTranscriptAsync,readTranscriptDeltaAsync,readTranscriptDeltaSync,releaseColdTranscriptCaches,rememberObservedWake,RUNTIME,saveCheckpointIndex,captureStepIds,stepWeight,stepsMaxSeq,stepsPrefixMatchesIds,stepsToItems,stepsToItemsAsync,stepsWeightRange,transcriptState,transcriptStateEvidence,transcriptStateFromEvidence,transcriptVersion,touchTranscriptRevision,verifiedTranscriptVersion,workspacePathOf}from"./map.js";const UNKNOWN_MODEL=/\bunknown model\b|\bmodel_not_found\b/i,ACCOUNT_TROUBLE=/\b(?:quota|RESOURCE_EXHAUSTED)\b/i,SIGNED_IN_AGAIN="the Antigravity CLI signed in again",ACCOUNT_TROUBLE_REASON="agy reported a quota or sign-in error",SIGNED_OUT=/\b(?:signed out|logged out|not signed in|not logged in|(?:log|sign)[ -]?in required|please (?:sign|log)[ -]?in|invalid_grant|re-?authenticat\w*|refresh[ _-]?token\b.*\b(?:expired|revoked|invalid)|(?:expired|revoked|invalid) refresh[ _-]?token|revoked\b.*\b(?:log[ -]?in|credentials?))\b/i,AUTO_REFUSAL_NOTICE="agy \u62D2\u7EDD\u4E86 Auto \u6A21\u5F0F\uFF0C\u5DF2\u6539\u7531 Persona \u81EA\u52A8\u6279\u51C6\u6743\u9650\u8BF7\u6C42",AUTO_MODE_REFUSAL=/\bauto(?:\s+mode)?\b.*\b(?:not available|unavailable|unsupported|disabled|not rolled out|sandbox)\b|\b(?:invalid|unknown|unsupported)\s+mode(?:\s*id)?\b/i,AGY_NO_AUTO_MODES=["default","acceptEdits","plan","bypassPermissions"],MODE_NOTICE_STEP="PERSONA_MODE_NOTICE",CONVERSATION_ID=/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i,HISTORY_EPOCH=".persona-history-epoch",TURN_COMPLETION=".persona-turn-completion",STEERED_INPUTS=".persona-steered-inputs",SESSION_MODE=".persona-permission-mode",SESSION_MODEL=".persona-model",PERSONA_DRIVEN=".persona-driven",VALID_MODES=new Set(["default","acceptEdits","plan","auto","bypassPermissions"]),RUNTIME_ID_RE=/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/,LAUNCHER_RE=/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/,PREFIX_RE=/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/,ASSISTANT_FOR_RE=/^[A-Za-z_][A-Za-z0-9_-]*$/,newToken=()=>randomBytes(4).toString("hex");function previewTitle(preview){const line=cleanUserText(preview).split(/\s*\n/)[0];if(/^Content of \S+:$/.test(line)||contextOpening(line))return"";const chars=[...line];return chars.length>60?chars.slice(0,60).join("").trimEnd()+"\u2026":chars.join("")}const BG_WAIT_GRACE_MS=5e3;function lastRelevantStep(steps){return steps.findLast(step=>["USER_INPUT","PLANNER_RESPONSE","GENERIC","ERROR_MESSAGE"].includes(step?.type))}function replyMatchesStep(step,reply){const content=String(step?.content??"").trim();if(content===reply)return!0;if(!step?.truncated_fields?.includes?.("content"))return!1;const parts=content.split(/<truncated \d+ bytes>/);if(parts.length!==2)return!1;const[head,tail]=parts,omitted=/<truncated (\d+) bytes>/.exec(content)?.[1];return!omitted||head.trimEnd().length<8||tail.trimStart().length<8?!1:Buffer.byteLength(head)+Number(omitted)+Buffer.byteLength(tail)===Buffer.byteLength(reply)&&reply.startsWith(head.trimEnd().slice(0,8))&&reply.endsWith(tail.trimStart().slice(-8))}function backgroundWaitTurnIdle(turn,options={}){if(!turn)return!1;const now=Number.isFinite(options.now)?options.now:Date.now(),grace=Number.isFinite(options.graceMs)?options.graceMs:BG_WAIT_GRACE_MS;if(!(typeof turn.streamingText=="string"?turn.streamingText.trim():""))return!1;const lastUpdate=Number.isFinite(turn.lastSessionUpdateAt)?turn.lastSessionUpdateAt:Number.isFinite(turn.startedAt)?turn.startedAt:NaN;return!(!Number.isFinite(lastUpdate)||now-lastUpdate<grace||turn.activeThoughtStep!=null||typeof turn.pendingThought=="string"&&turn.pendingThought.trim()||Array.isArray(turn.liveSteps)&&turn.liveSteps.some(s=>s&&s.status==="RUNNING"&&Array.isArray(s.tool_calls)&&s.tool_calls.length>0))}
function isWaitingOnlyOnBackground(rawId, turn, exported, options = {}) {
  if (!rawId || !Array.isArray(exported?.steps) || !Number.isInteger(turn?.exportedBaseMax) ||
      !backgroundWaitTurnIdle(turn, options) || options.blocked === true) return false;
  const last = lastRelevantStep(exported.steps), floor = Math.max(turn.exportedBaseMax, turn.lastBgReplyIndex ?? -1, turn.backgroundReportIndex ?? -1);
  if (!last || !completedReply(last) || !Number.isInteger(last.step_index) || !(last.step_index > floor) ||
      !replyMatchesStep(last, turn.streamingText.trim())) return false;
  const tasks = options.tasks || extractBackground(exported.steps, rawId);
  const running = tasks?.runningAll ?? tasks?.running;
  const since = Number.isFinite(options.since) ? options.since : Number.isFinite(turn.startedAt) ? turn.startedAt : 0;
  return Array.isArray(running) && running.some(task => Date.parse(task?.started_at) >= since);
}
function settleBackgroundWaitOnce(turn,index,effects={}){return!turn||turn.bgSettledIndex===index?!1:(turn.bgSettledIndex=index,effects.endStream?.(),effects.remember?.(index),effects.flush?.(),effects.notify?.(),!0)}function createAgyRuntime(options={}){const fileVersions=createFileVersions(),runtimeId=typeof options.runtime=="string"&&options.runtime.trim()?options.runtime.trim():RUNTIME;if(!RUNTIME_ID_RE.test(runtimeId))throw new Error("Unsupported Antigravity runtime id");if(options.remoteAgent===!0&&runtimeId===RUNTIME)throw new Error("An Antigravity remote agent needs its own runtime id, never the shared agy one");const launcherName=typeof options.launcher=="string"&&options.launcher.trim()?options.launcher.trim():runtimeId;if(!LAUNCHER_RE.test(launcherName))throw new Error("Unsupported Antigravity launcher name");const displayName=typeof options.displayName=="string"&&options.displayName.trim()?options.displayName.trim():LABEL,prefix=typeof options.prefix=="string"&&options.prefix.trim()?options.prefix.trim():runtimeId===RUNTIME?PREFIX:`${runtimeId}-`;if(!PREFIX_RE.test(prefix))throw new Error("Unsupported Antigravity session prefix");if(options.remoteAgent===!0&&(launcherName===RUNTIME||prefix.startsWith(PREFIX)||PREFIX.startsWith(prefix)))throw new Error("An Antigravity remote agent needs its own launcher and session prefix, never the shared agy ones");const assistantFor=typeof options.assistantFor=="string"?options.assistantFor.trim():"";if(assistantFor&&(!ASSISTANT_FOR_RE.test(assistantFor)||assistantFor===launcherName))throw new Error("Unsupported Antigravity assistant-for launcher");const toPersonaId=rawId=>{const s=String(rawId??"").trim();return s?s.startsWith(prefix)?s:`${prefix}${s}`:""},toAgyId=personaId=>{const s=String(personaId??"").trim();return s.startsWith(prefix)?s.slice(prefix.length):s},home=options.home||homedir(),baseEnv=options.env||process.env,agyDir=options.agyDir||baseEnv.ANTIGRAVITY_CLI_CONFIG_DIR||join(home,".gemini","antigravity-cli"),providerEnv=options.agyDir?{...baseEnv,ANTIGRAVITY_CLI_CONFIG_DIR:agyDir}:baseEnv,acpBaseEnv=options.agyDir?{ANTIGRAVITY_CLI_CONFIG_DIR:agyDir}:void 0,mergeAcpEnv=env=>acpBaseEnv?{...acpBaseEnv,...env||{}}:env,policyRoot=options.policyRoot||join(agyDir,POLICY_DIR_NAME),skipPolicyDir=p=>isPolicyDir(policyRoot,p),personadBin=daemonBinary(home,options);let agyBin=options.agyBin||join(home,".local","bin","agy");const log=redactLog(options.log||(m=>console.error(m)),providerEnv),keyMode=()=>geminiKeyMode({env:providerEnv,agyDir}),listDays=options.listDays??14,maxSessions=options.maxSessions??80,exportPollMs=options.exportPollMs??400,bgWaitGraceMs=Number.isFinite(options.bgWaitGraceMs)?options.bgWaitGraceMs:BG_WAIT_GRACE_MS,quietSettleMs=options.quietSettleMs??6e5,watchPollMs=options.watchPollMs??400,watchIdleMaxMs=Math.max(watchPollMs,options.watchIdleMaxMs??2e3),maxListSummaryBytes=options.maxListSummaryBytes??16*1024*1024,maxListSummaryEntries=options.maxListSummaryEntries??32,scheduleWatch=options.watchTimer?.set??((fn,ms)=>{const t=setTimeout(fn,ms);return t.unref?.(),t}),clearWatch=options.watchTimer?.clear??clearTimeout,exportSettleTimeoutMs=options.exportSettleTimeoutMs??15e3,nativeErrorRetryMs=options.nativeErrorRetryMs??3e4,autonomousIdleMs=options.autonomousIdleMs??3e4,promptRetryDelayMs=options.transient401RetryDelayMs??1500,activeTurns=new Map,selfCancels=new Map,promptTurns=new Map,queuedTurns=new Map,autonomousTurns=new Map,missedWakes=new Map,unexportedTurns=new Map,exportPolls=new Map,sentMsgIds=new Map,sentMsgVersions=new Map,steeredInputs=new Map;let nextTurnSeq=1,listSummaryBytes=0;function sentMsgVersionOf(rawId){return sentMsgVersions.get(rawId)||0}function bumpSentMsgVersion(rawId){const next=sentMsgVersionOf(rawId)+1;for(sentMsgVersions.delete(rawId),sentMsgVersions.set(rawId,next);sentMsgVersions.size>512;)sentMsgVersions.delete(sentMsgVersions.keys().next().value);deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId)}const itemsFlights=new Map,cursorFlights=new Map,prepareFlights=new Map,watchedRawIds=new Set,modeNoticeCache=new WeakMap,listSummaryCache=new WeakMap,listSummaryBySession=new Map,backgroundCache=new WeakMap,createdAt=new Map,deferredStarts=new Map,forkSeeds=new Map,forkOptions=new Map,completedTurns=new Set,sessionTitles=new Map,sessionCwds=new Map,sessionModels=new Map,explicitModels=new Map,sessionConfigOptions=new Map,sessionWindows=new Map,sessionModes=new Map,sessionAvailableModes=new Map,autoFallbacks=new Map,modeNotices=new Map,archived=new Set,unreadableSessions=new Map,lastPushedSeq=new Map,lastPushedHistory=new Map,lastPushedRevision=new Map,lastPushedTurnEnd=new Map,settledTurns=new Map,projections=new Map,projectionHandoffs=new Map,dirtyLiveSeqs=new Map,appendRetries=new Set,watchedPolls=new Map,rewinding=new Set,forking=new Set,nativeCuts=new Map,cutChecks=new Map,noCutChecks=new Map,cutRetryMs=options.cutRetryMs??3e4,cutRetryMaxMs=Math.max(cutRetryMs,options.cutRetryMaxMs??6e5),cutWaitMs=Number.isFinite(options.cutWaitMs)?Math.max(0,options.cutWaitMs):500,nativeTails=new Map,promptFailures=new Map,promptRetries=new Map,promptNotices=new Map,assistants=new Set,inboxSessions=new Map,guestSessions=new Map,activeInboxSettings=new Set,checkTurns=new Map,permissionAsks=new Map,cancelling=new Set,staleWorkingAt=new Map,interruptSettleMs=options.interruptSettleMs??1e4,missingDbGraceMs=Number.isFinite(options.missingDbGraceMs)?Math.max(0,options.missingDbGraceMs):6e4,assistantAcpIdleMs=boundedOption(options.assistantAcpIdleMs??process.env.PERSONA_AGY_ASSISTANT_IDLE_MS,25*60e3,24*60*60e3),assistantAcpMaxIdle=boundedOption(options.assistantAcpMaxIdle??process.env.PERSONA_AGY_ASSISTANT_MAX_IDLE,4,64),assistantCommandGate=options.assistantCommandGate??!/^(?:0|false|off|no)$/i.test(String(baseEnv.PERSONA_AGY_ASSISTANT_COMMAND_GATE??"").trim()),coldStartGateMs=boundedOption(options.coldStartGateMs??baseEnv.PERSONA_AGY_COLD_START_GATE_MS??process.env.PERSONA_AGY_COLD_START_GATE_MS,DEFAULT_COLD_START_GATE_MS,MAX_COLD_START_GATE_MS),sharedAcpIdleMs=boundedOption(options.sharedAcpIdleMs??process.env.PERSONA_AGY_SHARED_IDLE_MS,3e5,24*60*60e3),sharedAcpConfig=resolveSharedAcpMax({option:options.sharedAcpMax,env:baseEnv.PERSONA_AGY_SHARED_MAX??process.env.PERSONA_AGY_SHARED_MAX,availableBytes:options.availableMemoryBytes,cores:options.cpuCores}),sharedAcpMax=sharedAcpConfig.limit,sharedAdmissionWaitMs=boundedOption(options.sharedAdmissionWaitMs??baseEnv.PERSONA_AGY_SHARED_ADMISSION_WAIT_MS??process.env.PERSONA_AGY_SHARED_ADMISSION_WAIT_MS,DEFAULT_SHARED_ADMISSION_WAIT_MS,MAX_SHARED_ADMISSION_WAIT_MS),updateDrainMaxMs=boundedOption(options.updateDrainMaxMs??baseEnv.PERSONA_AGY_UPDATE_DRAIN_MAX_MS??process.env.PERSONA_AGY_UPDATE_DRAIN_MAX_MS,10*60e3,24*60*60e3),signInGraceMs=boundedOption(options.signInGraceMs??baseEnv.PERSONA_AGY_SIGNIN_GRACE_MS??process.env.PERSONA_AGY_SIGNIN_GRACE_MS,5e3,6e4),reversionGuardMs=boundedOption(options.reversionGuardMs??baseEnv.PERSONA_AGY_SIGNIN_REVERSION_GUARD_MS??process.env.PERSONA_AGY_SIGNIN_REVERSION_GUARD_MS,6e4,15*6e4),coldStartGate=createColdStartGate({cooldownMs:options.coldStartCooldownMs}),assistantAcps=new Map,retiringAssistants=new Map,clients=new Set,pendingSharedStarts=new Set,compat=options.compatProbe?createCompatProbe({agyDir,log,portWaitMs:options.compatPortWaitMs,pollMs:options.compatPollMs}):void 0;let processSequence=0,currentBinaryGen=0,currentAuthGen=0,stopped=!1,stopping,assistantReaper,assistantReaperMs=0;const proxyFor = spec => spec.id === "native" && !spec.keyMode ? options.nativeProxy : undefined;const authRecoveryByPool=new Map,defaultChannel=normalizeChannel(void 0,providerEnv,agyDir),resolveChannel=raw=>{const spec=normalizeChannel(raw,providerEnv,agyDir);return spec.env?.GEMINI_API_KEY&&log.addSecret?.(spec.env.GEMINI_API_KEY),spec},acpPool=new AgyAcpPool({defaultSpec:defaultChannel,defaultCwd:home,make:(spec,key,gen=currentBinaryGen,authGen=currentAuthGen)=>makeAcp(!1,void 0,spec,key,{binaryGen:gen,authGen})}),defaultSharedAcp=()=>acpPool.defaultAcp,acpOf=rawId=>isAssistant(rawId)?assistantAcps.get(rawId):acpPool.forSession(rawId);
function sharedResidentCount() {
  let count = 0
  for (const acp of clients) {
    if (acp.isAsst) continue
    if (acp.proc || acp.sharedSlot) count++
    if (acp.recycling && !acp.dying?.size) count++
    count += acp.dying?.size || 0
  }
  return count
}
function sharedPoolFullError() {
  const resident = sharedResidentCount()
  return new RpcError(
    `Antigravity shared worker pool is full (${resident}/${sharedAcpMax} busy); wait for an active task to finish or raise PERSONA_AGY_SHARED_MAX`,
    'agy_pool_full',
    { delivered: 'none', retryable: true, limit: sharedAcpMax, resident },
  )
}
// The shared pool's limit and occupancy go to the node (runtime.pools, #23413) whenever they change, so the hub's
// admission gate holds a start back while the pool is full instead of sending one this companion must refuse.
// busy leaves out idle resident workers: at capacity the companion retires the least recently used idle one for a new
// start, so only workers that hold work (a turn, a start, an export, a rewind, a retirement) keep a start out.
let lastPoolReport = ''
function sharedIdleCount() {
  let idle = 0
  for (const [key, acp] of acpPool.entries()) {
    if (acp.isAsst || !acp.proc || acp.recycling || acp.dying?.size || acp.startFlight || acp.startFlights?.size > 0) continue
    if (!sharedBusy(key)) idle++
  }
  return idle
}
function reportSharedPool() {
  const busy = Math.max(0, sharedResidentCount() - sharedIdleCount())
  const pools = [{ name: 'shared', limit: sharedAcpMax, busy, waiting: pendingSharedStarts.size }]
  const key = JSON.stringify(pools)
  if (key === lastPoolReport) return
  try {
    rt.poolsChanged?.(pools)
    lastPoolReport = key
  } catch {} // before the runtime exists: the start reports it
}
function pumpSharedStarts() {
  for (const waiter of [...pendingSharedStarts]) {
    if (waiter.signal.aborted) {
      waiter.abort()
      continue
    }
    if (sharedResidentCount() >= sharedAcpMax) break
    pendingSharedStarts.delete(waiter)
    clearTimeout(waiter.timer)
    waiter.signal.removeEventListener('abort', waiter.abort)
    waiter.acp.sharedSlot = true
    waiter.resolve()
  }
  syncReaper()
}
function releaseSharedSlot(acp) {
  if (!acp.sharedSlot) return
  acp.sharedSlot = false
  pumpSharedStarts()
}
function poolWorking(key) {
  for (const pid of [...activeTurns.keys(), ...autonomousTurns.keys(), ...forking]) {
    const id = toAgyId(pid)
    if (!isAssistant(id) && acpPool.poolKeyOf(id) === key) return true
  }
  return false
}
function sharedBusy(key) {
  if (poolWorking(key)) return true
  for (const pid of rewinding) { const id = toAgyId(pid); if (!isAssistant(id) && acpPool.poolKeyOf(id) === key) return true }
  for (const id of checkTurns.keys()) if (acpPool.poolKeyOf(id) === key) return true
  for (const id of cutChecks.keys()) if (!isAssistant(id) && acpPool.poolKeyOf(id) === key) return true
  for (const id of autoFallbacks.keys()) if (!isAssistant(id) && acpPool.poolKeyOf(id) === key) return true
  return false
}
function retireShared(key, acp, stale, reason = 'idle', stopErr) {
  const killReason = stale ? `stale:${stale}` : reason
  if (key === acpPool.defaultKey) {
    acp.recycling = (stopErr ? acp.recycle(stopErr, true, killReason) : stale ? acp.recycle(stale, false, killReason) : acp.recycle(reason, true, killReason)).finally(() => {
      acp.recycling = void 0
      pumpSharedStarts()
      syncReaper()
      want && maybeExit()
    })
    return
  }
  if (stale) log(`agy acp: replacing the process (${stale})`)
  acpPool.delete(key, acp)
  acp.recycling = acp.stop(stopErr, killReason).finally(() => {
    clients.delete(acp)
    acp.recycling = void 0
    pumpSharedStarts()
    syncReaper()
    want && maybeExit()
  })
}
async function admitSharedStart(acp, signal) {
  signal.throwIfAborted()
  if (acp.proc || acp.sharedSlot) return
  if (sharedResidentCount() < sharedAcpMax) {
    acp.sharedSlot = true
    return
  }
  await new Promise((resolve, reject) => {
    const waiter = { acp, signal, resolve, reject, abort: undefined, timer: undefined }
    const finish = (err, outcome) => {
      if (!pendingSharedStarts.delete(waiter)) return
      clearTimeout(waiter.timer)
      signal.removeEventListener('abort', waiter.abort)
      log(JSON.stringify({ event: 'agy_shared_acp_admission', outcome, limit: sharedAcpMax, resident: sharedResidentCount(), waiting: pendingSharedStarts.size }))
      reject(err)
      syncReaper()
    }
    waiter.abort = () => {
      const reason = signal.reason instanceof Error ? signal.reason : new RpcError('Antigravity ACP start admission aborted', 'cancelled', { delivered: 'none' })
      finish(reason, 'aborted')
    }
    pendingSharedStarts.add(waiter)
    signal.addEventListener('abort', waiter.abort, { once: true })
    log(JSON.stringify({ event: 'agy_shared_acp_admission', outcome: 'waiting', limit: sharedAcpMax, resident: sharedResidentCount(), waiting: pendingSharedStarts.size }))
    reapAssistants()
    if (!pendingSharedStarts.has(waiter)) return
    const hasRetiring = [...clients].some(client => !client.isAsst && (client.recycling || client.dying?.size))
    if (sharedAdmissionWaitMs === 0 && !hasRetiring) {
      finish(sharedPoolFullError(), 'full')
      return
    }
    const waitMs = sharedAdmissionWaitMs > 0 ? sharedAdmissionWaitMs : 4_000
    waiter.timer = setTimeout(() => finish(sharedPoolFullError(), 'full'), waitMs)
    waiter.timer.unref?.()
    syncReaper()
  })
}
function syncReaper(){reportSharedPool();const def=defaultSharedAcp(),hasWatched=[...clients].some(a=>a.proc&&a.credential),need=!stopped&&(pendingSharedStarts.size||sharedAcpIdleMs>0&&(def.proc||def.recycling)||acpPool.hasActiveExtra()||assistantAcps.size||credentialCheckMs>0&&hasWatched);if(!need){assistantReaper&&(clearInterval(assistantReaper),assistantReaper=void 0,assistantReaperMs=0);return}const desired=Math.max(1,Math.min(...[sharedAcpIdleMs,assistantAcpIdleMs,...credentialCheckMs>0&&hasWatched?[credentialCheckMs]:[]].filter(n=>n>0),pendingSharedStarts.size?25:5e3));if(assistantReaper&&assistantReaperMs===desired)return;assistantReaper&&clearInterval(assistantReaper),assistantReaperMs=desired,assistantReaper=setInterval(reapAssistants,desired),assistantReaper.unref?.()}function retireProcessState(acp){for(const rawId of[...permissionAsks.keys()])withdrawPermissionAsks(rawId,"the Antigravity process ended",acp);let states;for(const[pid,turn]of[...autonomousTurns.entries()]){if(turn.acp!==acp)continue;const rawId=toAgyId(pid);retireAutonomousTurn(rawId,stopped?void 0:(states??=readConversationStates()).get(rawId))}}function stripNativeEnv(env){const out={...env||{}};for(const k of NATIVE_UNSET)delete out[k];return out}function makeAcp(isAsst,env,channelSpec=defaultChannel,workerKey=channelSpec.key,acpOpts={}){if(stopped)throw new Error("Antigravity runtime stopped");const isInbox=acpOpts.inbox===!0,isGuest=acpOpts.guest===!0,isIso=isInbox||isGuest,inboxPolicyDir=isIso&&typeof acpOpts.inboxPolicyDir=="string"?acpOpts.inboxPolicyDir:"",inboxSettingsPath=isIso&&typeof acpOpts.inboxSettingsPath=="string"?acpOpts.inboxSettingsPath:"",inboxGeminiDir=isIso&&typeof acpOpts.inboxGeminiDir=="string"?acpOpts.inboxGeminiDir:"",inboxAgyConfigDir=isIso&&typeof acpOpts.inboxAgyConfigDir=="string"?acpOpts.inboxAgyConfigDir:"",inboxPolicyKey=isInbox&&typeof acpOpts.inboxPolicyKey=="string"?acpOpts.inboxPolicyKey:"",guestPolicyKey=isGuest&&typeof acpOpts.guestPolicyKey=="string"?acpOpts.guestPolicyKey:"",acpArgs=isIso?buildInboxAgyArgs(options.agyArgs,inboxSettingsPath,inboxGeminiDir):Array.isArray(options.agyArgs)?options.agyArgs:void 0;const spec=channelSpec||defaultChannel;let authRecovery=authRecoveryByPool.get(spec.key);authRecovery||(authRecovery=new NativeOAuthRecovery,authRecoveryByPool.set(spec.key,authRecovery)),spec.env?.GEMINI_API_KEY&&log.addSecret?.(spec.env.GEMINI_API_KEY);const safeEnv=env?stripNativeEnv(env):void 0,inboxEnv=isIso&&inboxAgyConfigDir?{ANTIGRAVITY_CLI_CONFIG_DIR:inboxAgyConfigDir}:null,merged=mergeAcpEnv({...safeEnv||{},...spec.env||{},...inboxEnv||{}}),baseUnset=!spec.keyMode||spec.env||spec.key!==defaultChannel.key?NATIVE_UNSET:[],acpUnset=isIso?[...baseUnset,"ANTIGRAVITY_GEMINI_DIR","ANTIGRAVITY_PERM_GRANTS"]:baseUnset,acp=new AgyAcpClient({verifyPersonaMcp:options.verifyPersonaMcp,beforeStart:async signal=>{acp.startWaiting=true;try{if(!isAsst){acp.startStage="pool_admission";await admitSharedStart(acp,signal)}acp.startStage="cold_start";await coldStartGate.wait({signal,maxMs:coldStartGateMs,busy:gateStartedAt=>coldStartBusy(acp,gateStartedAt),log})}finally{acp.startStage="";acp.startWaiting=false}},onStartError:()=>releaseSharedSlot(acp),proxy:proxyFor(spec),channelSpec:spec,authRecovery,inbox:isInbox,guest:isGuest,bin:existsSync(agyBin)?agyBin:"agy",...spec.keyMode?{authMethod:API_KEY_METHOD}:{},...acpUnset.length?{unsetEnv:acpUnset}:{},...acpArgs?{args:acpArgs}:{},env:merged,log,promptInactivityMs:options.promptInactivityMs,hasLiveBackground:sessionId=>{
      const {steps} = exportedTranscriptOf(sessionId);
      // A report may land after the last poll and just before the watchdog fires.
      if (observePromptReport(sessionId, steps)) return true;
      const states = readConversationStates();
      return acp.isSessionLoaded(sessionId) && acpHasBackground(acp, sessionId, states, steps);
    },onPermissionRequest:params=>acceptsUpdate(acp,params?.sessionId)?handlePermissionRequest(acp,params):{outcome:{outcome:"cancelled"}},onElicitationRequest:isIso?null:params=>acceptsUpdate(acp,params?.sessionId)?handleElicitationRequest(acp,params):{action:"cancel"}});return Object.assign(acp,{isAsst,inbox:isInbox,guest:isGuest,inboxPolicyDir,inboxSettingsPath,inboxPolicyKey,guestPolicyKey,guestTools:isGuest&&Array.isArray(acpOpts.guestTools)?acpOpts.guestTools:null,inboxDenyPatterns:isInbox&&Array.isArray(acpOpts.inboxDenyPatterns)?acpOpts.inboxDenyPatterns:null,attestedProc:null,attestedPid:0,poolKey:workerKey,binaryGen:acpOpts.binaryGen??currentBinaryGen,authGen:acpOpts.authGen??currentAuthGen,channelSpec:spec,assistantEnv:safeEnv,leases:0,idleLeases:0,waitingLeases:0,lastUsed:Date.now(),sequence:0}),clients.add(acp),acp.on("dyingSettled",()=>{pruneRetiredStamps(),syncReaper(),queueMicrotask(pumpSharedStarts)}),acp.on("contextWindowChanged",(id,size)=>{size?sessionWindows.set(id,size):sessionWindows.delete(id),rt.sessionsChanged()}),acp.on("update",params=>{acceptsUpdate(acp,params?.sessionId)&&onUpdate(acp,params)}),acp.on("process",worker=>{acp.sharedSlot=!1,worker?(acp.sequence=++processSequence,acp.lastUsed=Date.now(),acp.startedAt||(acp.startedAt=acp.lastUsed),noteProcessCredential(acp),syncReaper(),compat&&queueMicrotask(()=>void compat.observe(acp))):(acp.attestedProc=null,acp.attestedPid=0),acp.bound&&(!acp.inbox&&!acp.guest||!worker||acp.attestedProc===acp.proc&&worker===acp.attestedPid)&&rt.assistantPid(toPersonaId(acp.assistantId),worker),worker||(retireProcessState(acp),queueMicrotask(()=>{pruneRetiredStamps(),syncSignInGraceTimer()}),syncReaper(),stopped||rt.sessionsChanged()),queueMicrotask(pumpSharedStarts)}),acp}function isAttestedInboxAcp(acp){return!!(acp&&acp.inbox&&acp.proc&&acp.proc===acp.attestedProc&&acp.proc.pid>0&&acp.proc.pid===acp.attestedPid)}function isAttestedGuestAcp(acp){return!!(acp&&acp.guest&&acp.proc&&acp.proc===acp.attestedProc&&acp.proc.pid>0&&acp.proc.pid===acp.attestedPid)}function isGuestSession(rawId){return!!(guestSessions.has(rawId)||assistantAcps.get(rawId)?.guest||personaSessions.get(rawId)?.guest_policy)}function wantGuestOf(rawId,gp,origin){if(gp!==void 0)normalizeGuestPolicy(gp);const g=gp!==void 0||!!(rawId&&isGuestSession(rawId));if(g&&origin===INBOX_ORIGIN)throw new RpcError("Guest session cannot combine inbox origin",GUEST_POLICY_ERROR_CODE);return g}function guestPolicyFor(rawId,override){const raw=override??guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy;return raw?normalizeGuestPolicy(raw):null}function assertInboxAttested(acp){if(acp?.inbox&&!isAttestedInboxAcp(acp))throw new RpcError("Inbox worker is not attested",INBOX_POLICY_ERROR_CODE)}function isInboxSession(rawId){return!!(inboxSessions.has(rawId)||assistantAcps.get(rawId)?.inbox||personaSessions.get(rawId)?.origin===INBOX_ORIGIN)}function inboxDenyPatternsFor(acp,rawId){return acp?.inboxDenyPatterns||inboxSessions.get(rawId)?.policy?.denyPaths||normalizeInboxPolicy(personaSessions.get(rawId)?.inbox_policy,agyDir,home).denyPaths}function cleanupAcpInboxSettings(acp){const p=acp?.inboxPolicyDir||acp?.inboxSettingsPath;if(!p)return;acp.inboxPolicyDir="",acp.inboxSettingsPath="",activeInboxSettings.delete(p),removeInboxSettings(agyDir,p)}const onProcessExit=()=>{for(const f of activeInboxSettings)removeInboxSettings(agyDir,f);activeInboxSettings.clear()};process.on("exit",onProcessExit);function nativeParentId(rawId,native){const p=typeof native?.parent_conversation_id=="string"?native.parent_conversation_id.trim():"";return p&&p!==rawId&&CONVERSATION_ID.test(p)?p:""}function isAgentIntro(native,meta,subHead){return!!(native?.parent_conversation_id||Number(native?.nesting_depth)>0||meta?.is_internal||subHead)}function isNativeSubagent(rawId,native,meta,subHead){return!personaSessions.has(rawId)&&isAgentIntro(native,meta,subHead)}function isAssistant(rawId,explicit,cwd=sessionCwds.get(rawId)){return explicit===!0||assistants.has(toPersonaId(rawId))||explicit!==!1&&isAssistantDir(cwd||"",home,baseEnv)&&!isNativeSubagent(rawId,nativeStateOf(rawId))}function acceptsUpdate(acp,rawId){return rawId&&(acp.isAsst?acp.assistantId===rawId:!isAssistant(rawId)&&(!acpPool.sessionPools.has(rawId)||acpPool.sessionPools.get(rawId)===acp.poolKey))}function bindAssistant(acp, rawId) {
  if (stopped) throw new Error("Antigravity runtime stopped");
  if (!acp.inbox && !acp.guest && process.geteuid) {
    const key = JSON.stringify([process.geteuid(), runtimeId, launcherName, resolve(agyDir), rawId]);
    acp.assistantCwd = `persona-acp-${createHash("sha256").update(key).digest("hex")}`;
  }
  acp.assistantId=rawId,acp.bound=!0,assistants.add(toPersonaId(rawId)),assistantAcps.set(rawId,acp),syncReaper(),acp.proc?.pid&&(!acp.inbox||isAttestedInboxAcp(acp))&&(!acp.guest||isAttestedGuestAcp(acp))&&rt.assistantPid(toPersonaId(rawId),acp.proc.pid)}function acpFor(rawId,isAsst=isAssistant(rawId),env,channel,cwd=sessionCwds.get(rawId)||home,opts={}){const wantGuest=wantGuestOf(rawId,opts.guestPolicy,opts.origin);if(!isAsst&&wantGuest)throw new RpcError("Guest session requires assistant mode",GUEST_POLICY_ERROR_CODE);if(!isAsst&&(opts.origin===INBOX_ORIGIN||isInboxSession(rawId)))throw new RpcError("Inbox session requires assistant mode",INBOX_POLICY_ERROR_CODE);const saved=personaSessions.get(rawId)?.channel;if(saved&&!channel&&!assistantAcps.has(rawId)&&!acpPool.sessionPools.has(rawId)&&(saved.id!==defaultChannel.id||saved.auth_mode!==defaultChannel.authMode||saved.rev!==defaultChannel.rev))throw new RpcError("The node must supply the session channel to resume this conversation","channel_required");const spec=channel?resolveChannel(channel):null;if(!isAsst){if(!spec&&acpPool.sessionPools.has(rawId)){const existing=acpPool.forSession(rawId),pid=toPersonaId(rawId),signInStale=isSignInStale(existing)||acpPool.isAuthSuperseded(existing),liveOnExisting=activeTurns.get(pid)?.acp===existing||autonomousTurns.get(pid)?.acp===existing;if(signInStale?liveOnExisting:!acpPool.isSuperseded(existing.poolKey,existing)||acpBusy(existing,0))return existing}const target=spec||defaultChannel,pooled=acpPool.get(target,cwd,opts.markLatest===!1?{markLatest:!1}:void 0);return acpPool.bindSession(rawId,target,cwd),syncReaper(),pooled}const wantInbox=!wantGuest&&(opts.origin!==void 0?opts.origin===INBOX_ORIGIN:isInboxSession(rawId)),rawPolicy=opts.inboxPolicy??inboxSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.inbox_policy,nextInboxPolicy=wantInbox?normalizeInboxPolicy(rawPolicy,agyDir,home):null,nextPolicyKey=nextInboxPolicy?JSON.stringify(nextInboxPolicy):"",rawGuestPolicy=opts.guestPolicy??guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy,nextGuestPolicy=wantGuest?normalizeGuestPolicy(rawGuestPolicy):null,nextGuestKey=nextGuestPolicy?JSON.stringify(nextGuestPolicy):"";let acp=assistantAcps.get(rawId),target=spec||defaultChannel;if(acp){const policyChanged=wantInbox&&opts.inboxPolicy!==void 0&&acp.inboxPolicyKey!==nextPolicyKey,guestChanged=wantGuest&&opts.guestPolicy!==void 0&&acp.guestPolicyKey!==nextGuestKey,originMismatch=!!acp.inbox!==wantInbox||!!acp.guest!==wantGuest||opts.restartWorker===!0||policyChanged||guestChanged;if(originMismatch){if(acp.proc&&(acpBusy(acp,0)||promptTurns.has(toPersonaId(rawId))))throw new RpcError("Antigravity session is busy","busy");const nextEnv=env?stripNativeEnv(env):acp.assistantEnv;retireAssistantAcp(acp,void 0,"origin_changed"),acp=void 0,env=nextEnv}else if((spec&&acp.poolKey!==target.key||isSignInStale(acp)||acp.binaryGen!==currentBinaryGen&&(!acp.proc||!acp.inbox&&!acp.guest))&&(!acp.proc||!acpBusy(acp,0)&&!promptTurns.has(toPersonaId(rawId))&&!acpFiniteBackground(acp))){const nextEnv=env?stripNativeEnv(env):acp.assistantEnv;!spec&&acp.channelSpec&&(target=acp.channelSpec),retireAssistantAcp(acp,void 0,isSignInStale(acp)?"stale:sign_in":acp.binaryGen!==currentBinaryGen?"stale:binary_update":"channel_changed"),acp=void 0,env=nextEnv}else{if(!acp.proc&&(env||spec)){spec&&(acp.channelSpec=spec,acp.unsetEnv=[...!spec.keyMode||spec.env||spec.key!==defaultChannel.key?NATIVE_UNSET:[],...acp.inbox||acp.guest?["ANTIGRAVITY_GEMINI_DIR","ANTIGRAVITY_PERM_GRANTS"]:[]]),env&&(acp.assistantEnv=stripNativeEnv(env));const ch=acp.channelSpec||defaultChannel,inboxEnv=(acp.inbox||acp.guest)&&acp.inboxPolicyDir?{ANTIGRAVITY_CLI_CONFIG_DIR:join(acp.inboxPolicyDir,"gemini","antigravity-cli")}:null;acp.env=mergeAcpEnv({...acp.assistantEnv||{},...ch.env||{},...inboxEnv||{}})}return acp}}if(wantGuest){const written=writeGuestSettings(agyDir,`guest-${rawId}-${newToken()}`,{channelSpec:target,guestPolicy:rawGuestPolicy,home});activeInboxSettings.add(written.policyDir),guestSessions.set(rawId,{policy:written.policy,rawPolicy:rawGuestPolicy,settingsPath:written.filePath});try{acp=makeAcp(!0,env,target,target.key,{guest:!0,inboxPolicyDir:written.policyDir,inboxSettingsPath:written.filePath,inboxGeminiDir:written.geminiDir,inboxAgyConfigDir:written.agyConfigDir,guestPolicyKey:JSON.stringify(written.policy),guestTools:written.policy.tools})}catch(err){activeInboxSettings.delete(written.policyDir),removeInboxSettings(agyDir,written.policyDir);throw err}return bindAssistant(acp,rawId),acp}if(wantInbox){const written=writeInboxSettings(agyDir,`inbox-${rawId}-${newToken()}`,{channelSpec:target,inboxPolicy:rawPolicy,home});activeInboxSettings.add(written.policyDir),inboxSessions.set(rawId,{policy:written.policy,rawPolicy,settingsPath:written.filePath});try{acp=makeAcp(!0,env,target,target.key,{inbox:!0,inboxPolicyDir:written.policyDir,inboxSettingsPath:written.filePath,inboxGeminiDir:written.geminiDir,inboxAgyConfigDir:written.agyConfigDir,inboxPolicyKey:JSON.stringify(written.policy),inboxDenyPatterns:written.policy.denyPaths})}catch(err){activeInboxSettings.delete(written.policyDir),removeInboxSettings(agyDir,written.policyDir);throw err}return bindAssistant(acp,rawId),acp}return inboxSessions.delete(rawId),guestSessions.delete(rawId),a2aTokens.delete(toPersonaId(rawId)),acp=makeAcp(!0,env,target),bindAssistant(acp,rawId),acp}function retireAssistantAcp(acp,stopErr,reason="idle"){const rawId=acp.assistantId,bound=assistantAcps.get(rawId)===acp;bound&&assistantAcps.delete(rawId),syncReaper();const retiring=Promise.all([acp.stop(stopErr,reason),retiringAssistants.get(rawId)]).then(()=>{cleanupAcpInboxSettings(acp),clients.delete(acp),retiringAssistants.get(rawId)===retiring&&retiringAssistants.delete(rawId)});return bound&&retiringAssistants.set(rawId,retiring),retiring}function reapAssistants(){maybeSweepOrphans(!1),checkCredentials();const now=Date.now(),hold=(a,work)=>work?(a.lastUsed=now,!0):a.recycling||acpBusy(a,0)?(a.idleLeases>0&&a.leases===a.idleLeases&&!(a.waitingLeases>0)&&!a.permissionRequests&&!autoFallbacks.size||(a.lastUsed=now),!0):!1;let states;function working(id,acp){const native=withoutStaleWorking(id,(states??=readConversationStates()).get(id));if(nativeWorking(native))return!0;if(native?.killed||!acp?.proc||!acp.isSessionLoaded(id))return!1;const ver=transcriptVersion(brainDirOf(id),!0),listed=listedTranscriptCache.get(id);if(ver?.settled&&listed?.version===ver.key&&listed.bg&&(!Number.isFinite(listed.bg.nextExpiry)||now<listed.bg.nextExpiry)&&sameListProjection(listed.projection,listProjection(id,toPersonaId(id))))return acpRunningBackground(id,listed.bg,acp).length>0;return acpRunningBackground(id,backgroundTasks(id,exportedTranscriptOf(id).steps),acp).length>0}let idleCount=0;
for(const [rawId,acp] of [...assistantAcps].sort((a,b)=>b[1].lastUsed-a[1].lastUsed)){
  const pid=toPersonaId(rawId),stale=staleReason(acp);
  if(hold(acp,hasLiveWork(pid)||forking.has(pid)||rewinding.has(pid)))continue;
  if(acp.proc&&working(rawId,acp)){acp.lastUsed=now;continue}
  if(acp.proc)idleCount++;
  if(stale||assistantAcpIdleMs>0&&now-acp.lastUsed>=assistantAcpIdleMs||idleCount>assistantAcpMaxIdle){
    stale&&log(`agy acp: replacing the process (${stale})`);
    retireAssistantAcp(acp,void 0,stale?`stale:${stale}`:idleCount>assistantAcpMaxIdle?"capacity":"idle");
  }
}
for (const [key, acp] of [...acpPool.entries()]) {
  const isDefault = key === acpPool.defaultKey
  const superseded = !isDefault && acpPool.isSuperseded(key, acp)
  if (!acp.proc && !superseded || hold(acp, sharedBusy(key))) continue
  const stale = staleReason(acp)
  if (superseded || stale || sharedAcpIdleMs > 0 && now - acp.lastUsed >= sharedAcpIdleMs) {
    if ([...acp.loadedSessions.keys()].some(id => acp.isSessionLoaded(id) && acpPool.poolKeyOf(id) === key && working(id, acp))) {
      acp.lastUsed = now
      continue
    }
    retireShared(key, acp, stale, superseded ? 'superseded' : 'idle')
  }
}
for (const acp of [...clients]) {
  if (signInGraceExpired(acp, now)) forceReplaceSignInAcp(acp)
}
pumpSharedStarts()
if (pendingSharedStarts.size) {
  const retiring = [...clients].filter(acp => !acp.isAsst && acp.recycling).length
  const needed = Math.max(0, pendingSharedStarts.size - retiring)
  const candidates = []
  for (const [key, acp] of acpPool.entries()) {
    if (!acp.proc || acp.recycling || hold(acp, sharedBusy(key))) continue
    if ([...acp.loadedSessions.keys()].some(id => acp.isSessionLoaded(id) && acpPool.poolKeyOf(id) === key && working(id, acp))) {
      acp.lastUsed = now
      continue
    }
    candidates.push({ key, acp })
  }
  candidates.sort((a, b) => a.acp.lastUsed - b.acp.lastUsed || a.acp.sequence - b.acp.sequence)
  for (const { key, acp } of candidates.slice(0, needed)) retireShared(key, acp, '', 'capacity')
}
syncReaper()
syncSignInGraceTimer(now)}let catalog=[],catalogTimer;const defaultCatalog={};const catalogEveryMs=options.catalogEveryMs??0,catalogTtlMs=options.catalogTtlMs??3e5,catalogMaxMs=options.catalogMaxMs??36e5;let discoveredGeneration=-1,signedOut=!1,staleThrough=0,staleCause=SIGNED_IN_AGAIN,accountTroubleAt=-1/0,credentialFlight,credentialCheckedAt=0,signInGraceTimer,signInGraceAt=0;const retiredStamps=new Map,stampTag=stamp=>createHash("sha256").update(String(stamp??"")).digest("hex").slice(0,8);const readCredentialStamp=options.readCredentialStamp??credentialStampReader({agyDir,keychain:options.credentialKeychain===!0,env:providerEnv}),credentialCheckMs=options.credentialCheckMs??15e3,accountRecycleMs=options.accountRecycleMs??3e5,catalogAbort=new AbortController,update=options.update?.store&&typeof options.update.name=="string"&&typeof options.update.hash=="string"?{...options.update,name:wirePackageName(options.update.name)}:void 0,idleCheckMs=options.idleCheckMs??5e3;let want="",wantAt=0;const bad=new Set;let installing=!1,exiting=!1,idleTimer,updateRetry,updateRetryHash="",updateOfferHash="",autoAvailable;const launcherEntry=(model,list)=>({name:launcherName,agent:RUNTIME,...displayName!==LABEL?{display_name:displayName}:{},...assistantFor?{assistant_for:assistantFor}:{},...autoAvailable===!1?{permission_modes:AGY_NO_AUTO_MODES}:{},...model!==void 0?{model}:{},models:list}),launchers=[launcherEntry(void 0,[])];const modelId=v=>{const s=typeof v=="string"?v.trim():"";return s.length<257&&/^~?[A-Za-z0-9][A-Za-z0-9._/:@[\]-]*$/.test(s)?s:""};function publishLaunchers(){const s=catalog.find(m=>m.default);rt.launchersChanged([launcherEntry(modelId(s?.id)||modelId(readAgySettings().model),catalog)])}function noteAutoAvailability(available){typeof available!="boolean"||autoAvailable===available||(autoAvailable=available,publishLaunchers(),rt.sessionsChanged())}function extractAvailableModes(res){const ids=new Set;if(Array.isArray(res?.modes?.availableModes))for(const m of res.modes.availableModes)typeof m?.id=="string"&&m.id&&ids.add(m.id);if(!ids.size&&Array.isArray(res?.configOptions)){const opt=res.configOptions.find(o=>o?.id==="mode");if(Array.isArray(opt?.options))for(const o of opt.options){const id=o?.value||o?.id;typeof id=="string"&&id&&ids.add(id)}}return ids.size?ids:null}function observeAvailableModes(rawId,res){const avail=extractAvailableModes(res);avail&&(rawId&&sessionAvailableModes.set(rawId,avail),noteAutoAvailability(avail.has("auto")))}function isAutoModeRefusal(err){return!!(err&&!err.invalidSession&&!err.modeUnsupported&&typeof err.code=="number"&&AUTO_MODE_REFUSAL.test(`${err.message||""} ${JSON.stringify(err.data??"")}`))}function sessionCapabilitiesOf(rawId,isAsst){if(isGuestSession(rawId))return{rewind:!1,fork:!1,permission_modes:["default"]};if(isInboxSession(rawId))return{rewind:!1,fork:!1,permission_modes:INBOX_PERMISSION_MODES};const restricted=autoAvailable===!1||sessionModes.get(rawId)?.autoRefused;return restricted?{permission_modes:AGY_NO_AUTO_MODES}:void 0}function publishModels(entries=catalog){catalog=mapModels(entries,readAgySettings().model),publishLaunchers()}const channelCatalogs = new Map();
const catalogDeferred = new Map();
const catalogIdleMs = options.catalogIdleMs ?? 1e4;
let catalogIdleTimer;

async function gatedDiscoverModels(...args){
  await coldStartGate.wait({signal:catalogAbort.signal,maxMs:coldStartGateMs,busy:gateStartedAt=>coldStartBusy(null,gateStartedAt),log});
  return discoverModels(...args);
}
function coldStartBusy(candidate,gateStartedAt=Date.now()){
  const longMs=coldStartGateMs>0?coldStartGateMs:0;
  const tracked=new Set();
  for(const [pid,runner] of activeTurns){
    tracked.add(toAgyId(pid));
    if(runner.acp===candidate||runner.acp?.startWaiting)continue;
    const startedAt=runner.turn?.startedAt;
    if(longMs>0&&Number.isFinite(startedAt)&&gateStartedAt-startedAt>=longMs)continue;
    return "tracked";
  }
  for(const [pid,turn] of promptTurns){
    tracked.add(toAgyId(pid));
    if(turn.acp===candidate||turn.acp?.startWaiting)continue;
    if(longMs>0&&Number.isFinite(turn.startedAt)&&gateStartedAt-turn.startedAt>=longMs)continue;
    return "tracked";
  }
  for(const [pid,turn] of autonomousTurns){
    tracked.add(toAgyId(pid));
    if(turn.acp===candidate||turn.acp?.startWaiting)continue;
    const startedAt=Date.parse(turn.startedIso||"");
    if(longMs>0&&Number.isFinite(startedAt)&&gateStartedAt-startedAt>=longMs)continue;
    return "tracked";
  }
  return [...readConversationStates()].some(([id,state])=>!tracked.has(id)&&nativeWorking(withoutStaleWorking(id,state)))?"external_native_working":false;
}
function turnsBusy(){return promptTurns.size>0||activeTurns.size>0||autonomousTurns.size>0||[...clients].some(acp=>acp.permissionRequests>0)}

function deferCatalog(key, params, automatic) {
  const previous = catalogDeferred.get(key);
  if (!previous || previous.automatic || !automatic) catalogDeferred.set(key, { params, automatic });
  if (catalogIdleTimer || stopped) return;
  catalogIdleTimer = setInterval(() => {
    if (stopped || turnsBusy()) return;
    clearInterval(catalogIdleTimer);
    catalogIdleTimer = undefined;
    const due = [...catalogDeferred.values()];
    catalogDeferred.clear();
    for (const { params, automatic } of due) models({ ...params, refresh: true }, automatic).catch(() => {});
  }, catalogIdleMs);
  catalogIdleTimer.unref?.();
}

async function models(params = {}, automatic = false) {
  catalogAbort.signal.throwIfAborted();
  const spec = params.channel ? resolveChannel(params.channel) : defaultChannel;
  const isDefault = spec.key === defaultChannel.key;
  const provider = isDefault ? keyMode() : spec.keyMode;
  const proxy = provider ? undefined : isDefault ? options.nativeProxy : proxyFor(spec);
  let state = isDefault ? defaultCatalog : channelCatalogs.get(spec.key);
  if (!state) {
    state = {};
    channelCatalogs.set(spec.key, state);
  }
  const lastGood = () => isDefault ? catalog : state.models;
  const result = () => ({ agent: RUNTIME, models: lastGood() });
  const cached = async () => {
    if (proxy) await proxy.check();
    catalogAbort.signal.throwIfAborted();
    if (isDefault) publishModels();
    return result();
  };
  const now = Date.now();
  if (!params.refresh && lastGood()?.length && now - (state.at ?? 0) < catalogTtlMs) {
    return cached();
  }
  if ((!params.refresh || automatic) && now < (state.retryAt ?? 0)) {
    if (!params.refresh && lastGood()?.length) return cached();
    throw state.error;
  }

  if (!state.flight && lastGood()?.length && turnsBusy()) {
    deferCatalog(spec.key, params, automatic || !params.refresh);
    return cached();
  }

  if (!state.flight) {
    catalogDeferred.delete(spec.key);
    const generation = processSequence;
    const binGen = currentBinaryGen;
    const base = isDefault && provider ? providerEnv : stripNativeEnv(providerEnv);
    const env = !isDefault && spec.env ? { ...base, ...spec.env } : base;
    const discover = provider ? discoverProviderModels : gatedDiscoverModels;
    const flight = discover(defaultSharedAcp().bin, {
      env, proxy, fetchImpl: options.fetchImpl, signal: catalogAbort.signal, timeout: options.modelsTimeoutMs,
    }).then(entries => {
      catalogAbort.signal.throwIfAborted();
      if (binGen !== currentBinaryGen) return result();
      if (isDefault) {
        discoveredGeneration = generation;
        if (signedOut) {
          signedOut = false;
          staleThrough = Math.max(staleThrough, generation);
          staleCause = SIGNED_IN_AGAIN;
          recycleStale(defaultSharedAcp(), 0);
        }
        publishModels(entries);
      } else {
        state.models = entries;
      }
      state.at = Date.now();
      state.failures = state.retryAt = 0;
      state.error = undefined;
      return result();
    }, error => {
      if (stopped || binGen !== currentBinaryGen) throw error;
      state.failures = Math.min((state.failures ?? 0) + 1, 16);
      const interval = (isDefault && catalogEveryMs) || catalogTtlMs;
      state.retryAt = Date.now() + Math.min(catalogMaxMs, interval * 2 ** state.failures);
      if (isDefault) signedOut ||= SIGNED_OUT.test(error.message);
      if (state.error?.message !== error.message) log(`agy model discovery error: ${error.message}`);
      state.error = error;
      throw error;
    }).finally(() => {
      if (state.flight === flight) state.flight = undefined;
      if (isDefault) scheduleCatalog();
    });
    state.flight = flight;
  }
  try {
    return await state.flight;
  } catch (error) {
    if (!params.refresh && !stopped && lastGood()?.length) return cached();
    throw error;
  }
}

function publishSessionModels(acp,entries){!keyMode()&&acp.channelSpec.key===defaultChannel.key&&!acp.channelSpec?.keyMode&&acp.sequence>discoveredGeneration&&publishModels(entries)}async function awaitWithAbort(promise,signal){if(!signal)return promise;if(signal.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});let onAbort;const aborted=new Promise((_,reject)=>{onAbort=()=>reject(signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"}));signal.addEventListener("abort",onAbort,{once:!0})});try{return await Promise.race([promise,aborted])}finally{signal.removeEventListener("abort",onAbort)}}async function withAcp(acp,fn,keepIdle=!1,signal){if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});acp.waitingLeases=(acp.waitingLeases||0)+1;let leased=!1;try{for(;acp.recycling;)await awaitWithAbort(acp.recycling,signal);if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});if(!acp.isAsst&&acp.poolKey!==acpPool.defaultKey&&(acp.closed||!clients.has(acp)))throw new Error("Antigravity worker retired");acp.leases++,keepIdle&&acp.idleLeases++,leased=!0,acp.waitingLeases--;for(;retiringAssistants.has(acp.assistantId);)await awaitWithAbort(retiringAssistants.get(acp.assistantId),signal);if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});return await fn()}finally{leased?(keepIdle&&acp.idleLeases--,acp.leases--,keepIdle||(acp.lastUsed=Date.now())):acp.waitingLeases--,pendingSharedStarts.size&&queueMicrotask(reapAssistants),want&&maybeExit()}}function acpBusy(acp,own){return acp.leases>own||(acp.waitingLeases||0)>0||acp.pending.size>0||acp.permissionRequests>0?!0:acp.isAsst?acp.assistantId&&autonomousTurns.has(toPersonaId(acp.assistantId)):[...autonomousTurns.keys()].some(pid=>{const id=toAgyId(pid);return!isAssistant(id)&&acpPool.poolKeyOf(id)===acp.poolKey})}async function replaceAcp(acp,own,reason,killReason){return acp.recycling||acpBusy(acp,own)||acpFiniteBackground(acp)?!1:(acp.proc&&(acp.recycling=acp.recycle(reason,!1,killReason).finally(()=>{acp.recycling=void 0}),await acp.recycling),!0)}
  async function replaceStalledAcp(acp, own) {
    if (stopped || !acp.proc || acp.sequence !== acp.stalledSequence || acp.recycling || acpBusy(acp, own)) return;
    // The worker can still own background or native work without a pending ACP request.
    const states = readConversationStates();
    if (summaryReadFailure.count) return;
    for (const id of acp.loadedSessions.keys()) {
      if (!acp.isSessionLoaded(id)) continue;
      const native = withoutStaleWorking(id, states.get(id));
      if (nativeWorking(native) || acpHasBackground(acp, id, states)) return;
    }
    await replaceAcp(acp, own, "an Antigravity prompt stalled");
  }
  async function recycleStale(acp, own) {
    if (acp.sequence === acp.stalledSequence) await replaceStalledAcp(acp, own);
    else if (acp.binaryGen === currentBinaryGen) {
      const reason = staleReason(acp);
      if (reason) await replaceAcp(acp, own, reason, `stale:${reason}`);
    }
  }
  function watchesAccount(acp){return!keyMode()&&isNativeOAuthChannel(acp.channelSpec||defaultChannel)}async function readStamp(){try{return await readCredentialStamp()}catch{return null}}function isSignInStale(acp){return!!(acp?.proc&&acp.credential?.sequence===acp.sequence&&acp.credential.stale)}function signInGraceExpired(acp,now=Date.now()){return isSignInStale(acp)&&Number.isFinite(acp.credential.deadlineAt)&&now>=acp.credential.deadlineAt}function isRetiredClientAlive(ref){return ref.acp.sequence===ref.sequence&&(!!ref.acp.proc||(ref.acp.dying?.size||0)>0)}function hasLiveClientOnOtherStamp(oldStamp){for(const acp of clients){const c=acp.credential;if(acp.proc&&c&&c.sequence===acp.sequence&&!c.stale&&c.stamp&&c.stamp!==oldStamp)return!0}return!1}function pruneRetiredStamps(now=Date.now()){for(const[oldStamp,entry]of retiredStamps){for(const ref of entry.procs)isRetiredClientAlive(ref)||entry.procs.delete(ref);entry.procs.size===0&&!entry.drainedAt&&(entry.drainedAt=now),entry.procs.size===0&&entry.drainedAt>0&&now-entry.drainedAt>=reversionGuardMs&&(!entry.reverted||!hasLiveClientOnOtherStamp(oldStamp))&&retiredStamps.delete(oldStamp)}}function evictRetiredStamp(){for(const[k,v]of retiredStamps)if(v.procs.size===0&&!v.reverted){retiredStamps.delete(k);return}const oldest=retiredStamps.keys().next().value;oldest!==void 0&&retiredStamps.delete(oldest)}function recordRetiredClient(oldStamp,supersededBy,acp,now){let entry=retiredStamps.get(oldStamp);if(entry){retiredStamps.delete(oldStamp),retiredStamps.set(oldStamp,entry),entry.supersededBy=supersededBy;for(const existing of entry.procs)if(existing.acp===acp&&existing.sequence===acp.sequence)return;entry.retiredAt=now,entry.drainedAt=0,entry.reverted=!1,entry.warned=!1}else{for(;retiredStamps.size>=16;)evictRetiredStamp();entry={retiredAt:now,supersededBy,procs:new Set,drainedAt:0,reverted:!1,warned:!1},retiredStamps.set(oldStamp,entry)}entry.procs.add({acp,sequence:acp.sequence})}function syncSignInGraceTimer(now=Date.now()){if(stopped){clearTimeout(signInGraceTimer),signInGraceTimer=void 0,signInGraceAt=0;return}let earliest=1/0;for(const acp of clients)!acp.recycling&&isSignInStale(acp)&&Number.isFinite(acp.credential.deadlineAt)&&acp.credential.deadlineAt<earliest&&(earliest=acp.credential.deadlineAt);if(!Number.isFinite(earliest)){clearTimeout(signInGraceTimer),signInGraceTimer=void 0,signInGraceAt=0;return}if(signInGraceTimer&&signInGraceAt<=earliest)return;clearTimeout(signInGraceTimer),signInGraceAt=earliest,signInGraceTimer=setTimeout(()=>{signInGraceTimer=void 0,signInGraceAt=0,stopped||reapAssistants()},Math.max(0,Math.min(earliest-now,2147483647))),signInGraceTimer.unref?.()}function forceReplaceSignInAcp(acp){if(!acp?.proc||acp.recycling)return;const err=Object.assign(new Error(SIGNED_IN_AGAIN),{signInReplaced:!0});log(`agy acp: replacing the process (${SIGNED_IN_AGAIN}; grace period elapsed while busy)`);const cancelledSessions=new Set;for(const[pid,runner]of activeTurns)runner.acp===acp&&(runner.turn?.retry?.abort(err),cancelledSessions.add(toAgyId(pid)));for(const[pid,turn]of autonomousTurns)turn.acp===acp&&cancelledSessions.add(toAgyId(pid));for(const rawId of cancelledSessions)withdrawPermissionAsks(rawId,SIGNED_IN_AGAIN,acp),acp.cancel(rawId,"sign_in_changed").catch(()=>{});if(acp.isAsst){if(acp.assistantId&&assistantAcps.get(acp.assistantId)===acp)retireAssistantAcp(acp,err,"sign_in");else acp.recycling=acp.stop(err,"sign_in").finally(()=>{cleanupAcpInboxSettings(acp),clients.delete(acp),acp.recycling=void 0,syncReaper(),want&&maybeExit()});return}const key=acp.poolKey;if(acpPool.pools.get(key)===acp)retireShared(key,acp,"","sign_in",err);else acp.recycling=acp.stop(err,"sign_in").finally(()=>{clients.delete(acp),acp.recycling=void 0,pumpSharedStarts(),syncReaper(),want&&maybeExit()})}function noteProcessCredential(acp){if(acp.credential=void 0,!watchesAccount(acp))return;const credential=acp.credential={sequence:acp.sequence,stamp:void 0};readStamp().then(stamp=>{stamp==null||stopped||!acp.proc||acp.credential!==credential||acp.sequence!==credential.sequence||credential.stamp!==void 0||(credential.stamp=stamp)})}function checkCredentials(force=!1){if(credentialFlight)return credentialFlight;if(!(stopped||!force&&(credentialCheckMs<=0||Date.now()-credentialCheckedAt<credentialCheckMs))&&([...clients].some(acp=>acp.proc&&acp.credential)||usageStatus?.stamp)){const readStartedAt=Date.now();return credentialCheckedAt=readStartedAt,credentialFlight=readStamp().then(stamp=>{if(stamp==null||stopped)return;const now=Date.now();pruneRetiredStamps(now);const retired=retiredStamps.get(stamp);if(retired&&(retired.procs.size>0||retired.reverted||retired.drainedAt>0&&now-retired.drainedAt<reversionGuardMs)){(!retired.reverted||usageStatus?.stamp&&usageStatus.stamp!==stamp&&!hasLiveClientOnOtherStamp(stamp))&&resetUsageCache(),retired.reverted=!0,retired.warned||(retired.warned=!0,log(`agy sign-in reverted to retired stamp ${stampTag(stamp)} (preserving ${stampTag(retired.supersededBy)}); ignoring likely stale-process token refresh`));let killed=!1;for(const ref of[...retired.procs])ref.acp.proc&&ref.acp.sequence===ref.sequence&&!ref.acp.recycling&&(forceReplaceSignInAcp(ref.acp),killed=!0);killed&&syncSignInGraceTimer(now);return}for(const[oldStamp,entry]of[...retiredStamps])oldStamp!==stamp&&(entry.reverted&&(entry.reverted=!1,entry.warned=!1),entry.procs.size===0&&entry.drainedAt>0&&readStartedAt>entry.drainedAt&&retiredStamps.delete(oldStamp));pruneRetiredStamps(now);let changed=0,sharedChanged=0;for(const acp of clients){const c=acp.credential;if(!c||c.sequence!==acp.sequence)continue;acp.proc?c.stamp===void 0?c.stamp=stamp:c.stamp!==stamp&&(recordRetiredClient(c.stamp,stamp,acp,now),c.stale||(c.stale=!0,c.staleAt=now,c.deadlineAt=now+signInGraceMs,changed++,acp.isAsst||sharedChanged++)):(acp.dying?.size||0)>0&&c.stamp!==void 0&&c.stamp!==stamp&&recordRetiredClient(c.stamp,stamp,acp,now)}(changed||usageStatus?.stamp&&usageStatus.stamp!==stamp)&&resetUsageCache(),changed&&(sharedChanged&&(currentAuthGen=acpPool.bumpAuthGeneration(worker=>!!(worker.proc&&!worker.recycling&&!worker.closed&&worker.binaryGen===currentBinaryGen&&worker.credential?.sequence===worker.sequence&&!worker.credential.stale&&worker.credential.stamp===stamp))),defaultCatalog.at=0,defaultCatalog.retryAt=0,defaultCatalog.failures=0,log(`agy sign-in changed under ${changed} running agy acp process${changed>1?"es":""}; replacing ${changed>1?"them":"it"} (grace ${signInGraceMs}ms)`),reapAssistants(),syncSignInGraceTimer(now),[...authRecoveryByPool.values()].forEach(r=>r?.resume?.("sign-in-stamp")))}).finally(()=>{credentialFlight=void 0})}}function staleReason(acp){return acp.binaryGen!==currentBinaryGen?"the Antigravity CLI binary was updated":acp.proc?acp.credential?.sequence===acp.sequence&&acp.credential.stale?SIGNED_IN_AGAIN:acp.sequence<=staleThrough?staleCause:acp.troubled===acp.sequence?ACCOUNT_TROUBLE_REASON:"":""}function accountTrouble(info){if(!info||typeof info!="object")return!1;if(info.turn_error_kind==="usage_limit"||isAuthenticationRequired(info)||["failed","retry_exhausted"].includes(info.authRecovery))return!0;const text=`${info.turn_error??""} ${info.message??""}`;return ACCOUNT_TROUBLE.test(text)||SIGNED_OUT.test(text)||/\bverification required\b/i.test(text)}function noteAccountTrouble(acp,info){if(stopped||!acp?.proc||!accountTrouble(info)||!watchesAccount(acp))return;checkCredentials(!0);const now=Date.now();if(acp.sequence<=staleThrough||acp.troubled===acp.sequence||now-accountTroubleAt<accountRecycleMs)return;accountTroubleAt=now;/\bverification required\b/i.test(`${info.turn_error??""} ${info.message??""}`)?acp.troubled=acp.sequence:(staleThrough=processSequence,staleCause=ACCOUNT_TROUBLE_REASON,log(`${ACCOUNT_TROUBLE_REASON}; replacing the running agy acp processes once idle so they read the current sign-in`)),reapAssistants()}function noteNativeTrouble(acp,steps){const now=Date.now();for(const step of steps){const at=Date.parse(step?.created_at||"");step?.turn_error&&Number.isFinite(at)&&now-at<accountRecycleMs&&noteAccountTrouble(acp,step.turn_error)}}async function setNativeModel(acp,rawId,model,timeoutMs,opts){try{return await acp.setModel(rawId,model,timeoutMs,opts)}catch(err){throw UNKNOWN_MODEL.test(`${err?.message||""} ${JSON.stringify(err?.data??"")}`)&&(err.unknownModel=model),err}}async function recycleForModel(acp,model){if(acp.inbox||acp.guest||acpBusy(acp,1))return;let discovered;try{discovered=(await models(acp.channelSpec.key!==defaultChannel.key&&acp.channelSpec?{refresh:!0,channel:acp.channelSpec}:{refresh:!0})).models}catch(err){log(`agy model discovery error: ${err.message}`);return}const entry=discovered.find(candidate=>candidate.id===model||candidate.name===model),listed=discovered.map(candidate=>candidate.id).join(`
`),last=acp.freshRejection;if(!(!entry||last?.sequence===acp.sequence&&last.model===entry.id&&last.listed===listed)&&await replaceAcp(acp,1,`it does not know ${entry.id}, which agy models lists`))return{model:entry.id,listed}}async function retryStaleModels(acp,attempt,signal){try{return await attempt()}catch(err){if(signal?.aborted)throw err;const recycled=err?.unknownModel?await recycleForModel(acp,err.unknownModel):void 0;if(!recycled||signal?.aborted)throw err;try{return await attempt()}catch(again){throw again?.unknownModel&&(acp.freshRejection={sequence:acp.sequence,...recycled}),again}}}function recordNativeMode(acp,rawId,nativeMode,modeRequest=!1){if(typeof nativeMode!="string"||!nativeMode)return;const inbox=!!(acp?.inbox||isInboxSession(rawId)),guest=!!(acp?.guest||isGuestSession(rawId)),cur=readStoredMode(rawId)||{},rawMapped=agyModeToPersona(nativeMode),mapped=guest?"default":inbox&&(rawMapped==="auto"||rawMapped==="plan")?"default":rawMapped;if(cur.autoRequested&&!modeRequest)return;if(cur.autoRequested&&mapped==="default"){if(inbox||guest){sessionModes.set(rawId,{...cur,nativeMode,mode:"default",requestedMode:"default",autoRequested:!1,autoRefused:!0,applyingAuto:!1});return}noteAutoAvailability(!1),sessionModes.set(rawId,{...cur,nativeMode,mode:"default",autoRefused:!0}),cur.applyingAuto||fallbackRefusedAuto(acp,rawId).catch(error=>log(`agy auto fallback: ${error.message}`));return}cur.autoRequested&&mapped==="auto"&&noteAutoAvailability(!0);const initialBypass=!inbox&&!cur.mode&&!cur.autoRequested&&configuredMode()==="bypassPermissions",keepBypass=cur.mode==="bypassPermissions"&&["acceptEdits","default"].includes(mapped);sessionModes.set(rawId,{...cur,nativeMode,mode:initialBypass||keepBypass?"bypassPermissions":mapped,autoRequested:mapped==="auto"?cur.autoRequested:!1,autoRefused:mapped==="auto"?!1:cur.autoRefused})}function sessionConfiguration(acp,rawId,result,modeRequest=!1){if(!result)return;observeAvailableModes(rawId,result),result.models?.availableModels&&publishSessionModels(acp,result.models.availableModels),result.models?.currentModelId&&sessionModels.set(rawId,result.models.currentModelId),recordNativeMode(acp,rawId,result.currentModeId,modeRequest),recordNativeMode(acp,rawId,result.modes?.currentModeId,modeRequest);const config=result.configOptions;if(Array.isArray(config)){sessionConfigOptions.set(rawId,config);const model=config.find(option=>option.category==="model"||option.id==="model")?.currentValue,effort=config.find(option=>option.id==="thought_level")?.currentValue,mode=config.find(option=>option.id==="mode")?.currentValue,activeModel=model||result.models?.currentModelId||sessionModels.get(rawId);if(isOrchestratorModel(activeModel)?dropStoredEffort(rawId):effort&&sessionModes.set(rawId,{...readStoredMode(rawId),effort}),recordNativeMode(acp,rawId,mode,modeRequest),model){const cur=sessionModels.get(rawId)||"",variant=isOrchestratorModel(model)?catalog.find(entry=>entry.id===model):catalog.find(entry=>entry.id===`${model}-${effort}`)||catalog.find(entry=>entry.id===model),inferred=!variant&&effort&&!isOrchestratorModel(model)&&EFFORT_SUFFIX.test(cur)&&cur.replace(EFFORT_SUFFIX,"").toLowerCase()===model.replace(EFFORT_SUFFIX,"").toLowerCase()?`${model.replace(EFFORT_SUFFIX,"")}-${effort}`:void 0;(variant?.id||inferred)&&sessionModels.set(rawId,variant?.id||inferred)}}rt.sessionsChanged()}const rt=createRuntime({listSessions,listHistory,items,cursor,item,image,send,editQueue,sendNow,interrupt,start,rename,close,modes,models,check,rewind,fork,watchChanged,updateBinary},{runtime:runtimeId,name:displayName,agent:RUNTIME,version:"0.1.0",launcher:launcherName,modelSwitch:!0,launchers,assistant:!0,keepAlways:!0,readonly:!0,supervisionPolicy:!0,...options.remoteAgent===!0?{remoteAgent:!0,requires:["remote_agent"]}:{assistantEnvironment:!0,inboxPolicy:!0,guestIsolation:!0},socketPath:options.socketPath,connect:options.connect,instance:options.instance,companionSource:options.companionSource??"external",companionHash:options.companionHash,companionVersion:options.companionVersion??"0.1.0",dataDir:options.remoteAgent===!0?void 0:agyDir,log,onHub,...update?{package:{name:update.name,hash:update.hash},onHello:helloUpdate,onUpdate:offer=>{takeUpdate(offer)}}:{},retryMs:options.retryMs});function onUpdate(acp,params){const rawId=params?.sessionId,upd=params?.update;if(!rawId||!upd)return;acp.lastUsed=Date.now();const pid=toPersonaId(rawId),activePromptTurn=promptTurns.get(pid);switch(activePromptTurn&&(activePromptTurn.lastSessionUpdateAt=Date.now()),upd.sessionUpdate){case"config_option_update":{const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedModel=ld.appliedMode=ld.appliedEffort=ld.appliedOrch=void 0);sessionConfiguration(acp,rawId,upd);break}case"session_info_update":typeof upd.title=="string"&&upd.title.trim()&&(sessionTitles.set(rawId,upd.title.trim()),rt.sessionsChanged());break;case"current_mode_update":{const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedMode=void 0);typeof upd.currentModeId=="string"&&(recordNativeMode(acp,rawId,upd.currentModeId,!0),rt.sessionsChanged());break}case"agent_thought_chunk":{const chunk=upd.content?.text,turn=typeof chunk=="string"&&chunk&&liveTurnForUpdate(acp,rawId,pid,!!chunk.trim());if(turn){turn.live?.onChunk("thought",chunk),chunk.trim()&&syncLiveWake(rawId,pid,turn,!0);let changed=!1;if(turn.activeThoughtStep){const before=turn.activeThoughtStep.thinking.trim();turn.activeThoughtStep.thinking+=chunk,turn.activeThoughtStep.thinking.trim()!==before&&(markDirtySeq(pid,turn.activeThoughtStep.step_index+1),changed=!0)}else if(turn.pendingThought+=chunk,turn.pendingThought.trim()){commitLiveText(pid,turn);const step={step_index:turn.nextStepIndex++,type:"PLANNER_RESPONSE",source:"MODEL",status:"RUNNING",created_at:new Date().toISOString(),thinking:turn.pendingThought};turn.liveSteps.push(step),turn.activeThoughtStep=step,turn.pendingThought="",changed=!0}changed&&!turn.thoughtTimer&&(turn.thoughtTimer=setTimeout(()=>{turn.thoughtTimer=void 0,liveTurnOf(pid)===turn&&syncTranscriptAppend(rawId)},150),turn.thoughtTimer.unref?.())}break}case"agent_message_chunk":{const chunk=upd.content?.text;if(typeof chunk=="string"&&chunk){const probe=checkTurns.get(rawId);if(probe){probe.text+=chunk;break}const turn=liveTurnForUpdate(acp,rawId,pid,!!chunk.trim());turn&&(turn.live?.onChunk("message",chunk),chunk.trim()&&(turn.gateRuleDenials?.length&&(turn.repliedAfterGateRule=!0),syncLiveWake(rawId,pid,turn,!0)),turn.newMessage&&(turn.streamingText="",turn.liveTextCommitted=!1),turn.newMessage=!1,turn.streamingText+=chunk,turn.streamingText.trim()&&(turn.activeThoughtStep=null,turn.pendingThought=""),rt.stream(pid,cleanAssistantText(turn.streamingText)))}break}case"tool_call":{const turn=liveTurnForUpdate(acp,rawId,pid);if(!turn)break;syncLiveWake(rawId,pid,turn,!0);const tool=recordLiveTool(pid,turn,upd);turn.live?.onToolStart(upd.toolCallId),["completed","failed"].includes(upd.status)&&(finishLiveTool(pid,turn,tool,upd),turn.live?.onToolEnd(upd.toolCallId)),calibrateTurnLive(rawId,turn),syncTranscriptAppend(rawId);break}case"tool_call_update":{const turn=upd.toolCallId&&liveTurnForUpdate(acp,rawId,pid,!0,upd.toolCallId);if(turn){syncLiveWake(rawId,pid,turn,!0),turn.toolActivity=!0;const existing=turn.liveToolsById.get(upd.toolCallId)||autonomousTurns.get(pid)===turn&&recordLiveTool(pid,turn,upd);if(existing&&(upd.rawInput||upd.input)){const nextArgs=upd.rawInput||upd.input,cur=existing.step.tool_calls?.[0],nextName=upd._meta?.toolName||upd.name||cur?.name||"tool";(cur?.name!==nextName||JSON.stringify(cur?.args)!==JSON.stringify(nextArgs))&&(existing.step.tool_calls=[{[LIVE_TOOL_USE_ID]:existing.callId,name:nextName,args:nextArgs}],markDirtySeq(pid,existing.step.step_index+1))}existing&&["completed","failed"].includes(upd.status)?(finishLiveTool(pid,turn,existing,upd),turn.live?.onToolEnd(upd.toolCallId),calibrateTurnLive(rawId,turn)):turn.live?.onToolStart(upd.toolCallId);syncTranscriptAppend(rawId)}break}default:break}}
function appendLiveText(turn) {
  if (!turn.streamingText.trim() || turn.liveTextCommitted) return false;
  turn.liveSteps.push({
    step_index: turn.nextStepIndex++,
    type: "PLANNER_RESPONSE",
    source: "MODEL",
    status: "DONE",
    created_at: new Date().toISOString(),
    content: turn.streamingText,
  });
  turn.liveTextCommitted = true;
  turn.newMessage = true;
  return true;
}
function commitLiveText(pid, turn) {
  if (appendLiveText(turn)) rt.streamEnd(pid);
}
function finishLiveTool(pid,turn,existing,upd){const isError=upd.status==="failed",output=Array.isArray(upd.content)?upd.content.map(b=>b?.type==="content"?b.content?.text||"":b?.text||"").filter(Boolean).join(`
`):typeof upd.rawOutput=="string"?upd.rawOutput:upd.rawOutput&&typeof upd.rawOutput=="object"?JSON.stringify(upd.rawOutput):"";if(existing.step.status="DONE",existing.resultStep)existing.resultStep.status=isError?"ERROR":"DONE",existing.resultStep.content=output,isError?existing.resultStep.error=output||"Tool failed":delete existing.resultStep.error,markDirtySeq(pid,existing.resultStep.step_index+1);else{const resultStep={[LIVE_TOOL_USE_ID]:existing.callId,step_index:turn.nextStepIndex++,type:"GENERIC",source:"MODEL",status:isError?"ERROR":"DONE",created_at:new Date().toISOString(),content:output,...isError?{error:output||"Tool failed"}:{}};turn.liveSteps.push(resultStep),existing.resultStep=resultStep}!isError&&isUpdateStepsTool(existing.step.tool_calls?.[0]?.name)&&rt.sessionsChanged()}function recordLiveTool(pid,turn,upd){turn.toolActivity=!0,commitLiveText(pid,turn),turn.streamingText="",turn.liveTextCommitted=!1,turn.newMessage=!0,turn.activeThoughtStep=null,turn.pendingThought="";const id=upd.toolCallId||`live-${turn.nextToolNum}`,existing=turn.liveToolsById.get(id),name=upd._meta?.toolName||upd.name||upd.title||existing?.step.tool_calls[0].name||"tool",args=upd.rawInput||upd.input||existing?.step.tool_calls[0].args||{};if(existing)return existing.step.tool_calls=[{[LIVE_TOOL_USE_ID]:existing.callId,name,args}],markDirtySeq(pid,existing.step.step_index+1),existing;const callId=`live_call_${turn.seq}_${turn.nextToolNum++}`,step={step_index:turn.nextStepIndex++,type:"PLANNER_RESPONSE",source:"MODEL",status:"RUNNING",created_at:new Date().toISOString(),tool_calls:[{[LIVE_TOOL_USE_ID]:callId,name,args}]},tool={callId,step,resultStep:null};return turn.liveSteps.push(step),turn.liveToolsById.set(id,tool),tool}function readAgySettings(){return fileVersions.text(join(agyDir,"settings.json"),text=>{try{return JSON.parse(text)||{}}catch{return{}}})}function readStoredModel(rawId){const cur=explicitModels.get(rawId);if(cur)return cur;try{const saved=readFileSync(join(brainDirOf(rawId),SESSION_MODEL),"utf8").trim();if(saved)return explicitModels.set(rawId,saved),saved}catch{}}function persistSessionModel(rawId){const cur=explicitModels.get(rawId);cur&&writePrivate(brainDirOf(rawId),SESSION_MODEL,cur)}function readStoredMode(rawId){const cur=sessionModes.get(rawId);if(cur?.mode||cur?.modeSource)return cur;let saved;try{saved=fileVersions.text(join(brainDirOf(rawId),SESSION_MODE),text=>text?.trim())}catch{}if(VALID_MODES.has(saved)){const entry={...cur,mode:saved,requestedMode:saved,modeSource:"explicit"};return sessionModes.set(rawId,entry),entry}return cur}function persistSessionMode(rawId){const cur=sessionModes.get(rawId);cur?.modeSource==="explicit"&&VALID_MODES.has(cur.requestedMode)&&writePrivate(brainDirOf(rawId),SESSION_MODE,cur.requestedMode)}function effectiveModeOf(rawId){const cur=readStoredMode(rawId);if(isGuestSession(rawId))return"default";if(isInboxSession(rawId)){const mode=cur?.requestedMode||cur?.mode||"default";return mode==="auto"||mode==="plan"?"default":mode}if(cur?.modeSource==="settings"){const configured=configuredMode();return configured==="auto"&&cur.autoRefused?cur.mode||"default":configured}return cur?.requestedMode||cur?.mode||configuredMode()}function configuredModel(value=readAgySettings().model){if(typeof value!="string"||!value.trim())return;const model=value.trim();return catalog.find(entry=>entry.id===model||entry.name===model)?.id||model}function configuredMode(){const cfg=readAgySettings();return cfg.toolPermission==="always-proceed"||cfg.agentMode==="bypassPermissions"?"bypassPermissions":cfg.agentMode==="auto"?"auto":cfg.agentMode==="accept-edits"?"acceptEdits":cfg.agentMode==="plan"?"plan":"default"}function shouldBypassPermission(rawId){return effectiveModeOf(rawId)==="bypassPermissions"}function permissionCommandCwd(tc,baseCwd){for(const raw of[tc?.rawInput?.Cwd,tc?.rawInput?.cwd,tc?.input?.Cwd,tc?.input?.cwd]){if(typeof raw!="string")continue;const s=raw.trim();if(s)return s.startsWith("~")?s==="~"?home:s.startsWith("~/")||s.startsWith("~\\")?resolve(home,s.slice(2)):"":resolve(baseCwd,s)}return""}function rawPermissionCommand(tc,fallback){for(const raw of[tc?.rawInput?.CommandLine,tc?.rawInput?.command,tc?.input?.CommandLine,tc?.input?.command,fallback])if(typeof raw=="string"&&raw)return raw;return""}
async function askPermissionAnswer(acp, rawId, live, interaction, signal) {
  let paused = false;
  let approvalId;
  let releaseWaiting = null;
  try {
    for (;;) {
      const res = await rt.ask(interaction, { signal });
      if (!res?.pending) {
        if (!approvalId || !res?.dismiss || res.approval_id !== approvalId || res.reason !== "detached_approved") return res;
        // The original dismissal confirms approval. A fresh ask spends its exact one-time grant.
        const grant = await rt.ask({ ...interaction, id: `${interaction.id}-${newToken()}`, continue_approval_id: approvalId }, { signal });
        return grant?.allow === true && grant.approval_id === approvalId && !grant.pending ? grant : { dismiss: true };
      }
      approvalId = res.approval_id;
      if (live) { live.pendingDetachCount = (live.pendingDetachCount || 0) + (paused ? 0 : 1); live.pendingDetach = true; }
      if (!paused) {
        paused = true;
        releaseWaiting = rt.waitingOnUser?.(toPersonaId(rawId));
      }
      acp.setPromptPaused(rawId, true);
      await delay(1000, undefined, { signal });
    }
  } finally {
    if (releaseWaiting) releaseWaiting();
    if (paused) {
      if (live) { live.pendingDetachCount--; live.pendingDetach = live.pendingDetachCount > 0; }
      acp.setPromptPaused(rawId, !!live?.pendingDetach);
    }
  }
}
async function handlePermissionRequest(acp,params){const proc=acp.proc,rawId=params?.sessionId,pid=toPersonaId(rawId),turn=promptTurns.get(pid);turn&&(turn.toolActivity=!0);const isAsst=acp.isAsst||isAssistant(rawId),isInbox=!!(acp.inbox||isInboxSession(rawId)),isGuest=!!(acp.guest||isGuestSession(rawId)),isRestricted=isAsst||isInbox||isGuest,tc=params?.toolCall||{},{toolName,toolInput,isPlan,plan}=mapPermissionToolCall(tc),isBash=/^bash$/i.test(toolName),rawToolName=String(tc?._meta?.toolName||tc?.name||"").trim(),rawCmd=rawPermissionCommand(tc,toolInput?.command),isCommandTool=isInbox||isGuest?isBash||/^(?:bash|run_command|execute_command|shell|send_command_input|terminal)$/i.test(rawToolName)||tc?.kind==="execute"||!!rawCmd:isBash,opts=Array.isArray(params?.options)?params.options.filter(o=>o&&typeof o.optionId=="string"&&o.optionId.trim()):[],nativeAllowAlways=opts.find(o=>o.kind==="allow_always"),allowOnceOpt=opts.find(o=>o.kind==="allow_once"),bypassOpt=isRestricted?allowOnceOpt:nativeAllowAlways||allowOnceOpt,rejectOpt=opts.find(o=>o.kind==="reject_once")||opts.find(o=>o.kind==="reject_always"),allowAlways=isRestricted?void 0:nativeAllowAlways,alwaysLabel=allowAlways?typeof allowAlways.name=="string"&&snippet(allowAlways.name)||"Always allow":"",detached=()=>!!(turn?.pendingDetach||autonomousTurns.get(pid)?.pendingDetach);if(stopped||!proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{outcome:{outcome:"cancelled"}};const fallback=autoFallbacks.get(rawId);if(fallback)try{await fallback}catch{}if(stopped||acp.proc!==proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{outcome:{outcome:"cancelled"}};const launchCwd=acp.nativeLogs?.get(proc)?.workspace?.path||acp.nativeLogs?.get(proc)?.directory||"";if(isGuest){if(!isAttestedGuestAcp(acp))return{outcome:{outcome:"cancelled"}};const allowed=acp.guestTools||guestSessions.get(rawId)?.policy?.tools,baseCwd=sessionCwds.get(rawId)||home;return(isGuestToolAllowed({toolName,rawToolCall:tc,allowedTools:allowed})||!isCommandTool&&isIsolatedPersonaMcpSchemaReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,scope:{policyDir:acp.inboxPolicyDir,mode:"guest",allowedTools:allowed}}))&&allowOnceOpt?{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}}:rejectOpt?{outcome:{outcome:"selected",optionId:rejectOpt.optionId}}:{outcome:{outcome:"cancelled"}}}if(isInbox){if(!isAttestedInboxAcp(acp))return{outcome:{outcome:"cancelled"}};const denyPatterns=inboxDenyPatternsFor(acp,rawId),baseCwd=sessionCwds.get(rawId)||home,ownSteps={policyDir:acp.inboxPolicyDir,conversation:rawId},mcpSchema={policyDir:acp.inboxPolicyDir,mode:"inbox"};if(isInboxToolPermissionDenied({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,denyPatterns,ownSteps,mcpSchema}))return rejectOpt?{outcome:{outcome:"selected",optionId:rejectOpt.optionId}}:{outcome:{outcome:"cancelled"}};if(isInboxPersonaMcpAllowed({toolName,rawToolCall:tc})||!isCommandTool&&(isInboxKnowledgeReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,knowledge:{personaDir:join(home,".persona"),home}})||isInboxOwnStepsReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,ownSteps})||isIsolatedPersonaMcpSchemaReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,scope:mcpSchema})))return allowOnceOpt?{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}}:{outcome:{outcome:"cancelled"}}}const gateBash=isInbox?isCommandTool:isAsst&&isBash&&!(rt.ready&&!rt.nodeHas("assistant_command_gate"));if(isInbox&&isCommandTool&&!rt.ready)return{outcome:{outcome:"cancelled"}};if(!isPlan&&shouldBypassPermission(rawId)&&!(gateBash&&(isInbox||assistantCommandGate)))return bypassOpt?{outcome:{outcome:"selected",optionId:bypassOpt.optionId}}:{outcome:{outcome:"cancelled"}};if(isRestricted&&!allowOnceOpt)return{outcome:{outcome:"cancelled"}};const gateCmd=isAsst&&isBash||isInbox&&isCommandTool;let askInput=toolInput;if(gateCmd)askInput={...toolInput,command:Buffer.byteLength(rawCmd,"utf8")<=4*1024*1024?rawCmd:""};const askToolName=isInbox&&isCommandTool&&rawCmd?"Bash":toolName,cmdCwd=gateCmd?permissionCommandCwd(tc,sessionCwds.get(rawId)||home):"",ac=new AbortController;let asks=permissionAsks.get(rawId);asks||permissionAsks.set(rawId,asks=new Map),asks.set(ac,acp);let res;try{res=await askPermissionAnswer(acp,rawId,turn||autonomousTurns.get(pid),{id:interactionId(runtimeId,pid,isPlan?"plan":"permission",tc.toolCallId||String(Date.now())),kind:isPlan?"plan":"permission",session_id:pid,...cmdCwd?{cwd:cmdCwd}:{},tool_name:askToolName,tool_input:askInput,...isPlan?{plan}:{},summary:summaryOf(askToolName,toolInput),...!isPlan&&alwaysLabel?{always_label:alwaysLabel}:{},...gateBash&&!isInbox?{permission_mode:effectiveModeOf(rawId)}:{}},ac.signal)}catch(err){if(ac.signal.aborted)return{outcome:{outcome:"cancelled"}};throw err}finally{asks.delete(ac),asks.size===0&&permissionAsks.get(rawId)===asks&&permissionAsks.delete(rawId);const wake=autonomousTurns.get(pid);wake&&(wake.lastUpdate=Date.now()),want&&setImmediate(()=>{maybeExit()})}if(isPlan&&res&&!res.dismiss)res={...res,allow:res.approve===!0||res.allow===!0};if(res?.unavailable)throw new Error(res.error_code==="runtime_conflict"?"Persona is updating the Antigravity runtime and could not complete the approval request. Try the command again shortly.":"Persona's node or hub connection was interrupted before the approval request completed. Try the command again after it reconnects.");if(!res||res.dismiss||typeof res.allow!="boolean")return{outcome:{outcome:"cancelled"}};if(stopped||acp.proc!==proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{outcome:{outcome:"cancelled"}};
  if (isPlan && res.allow && allowOnceOpt && res.mode !== "plan" && VALID_MODES.has(res.mode)) {
    const prevMode = effectiveModeOf(rawId) || "default";
    await applySessionOptions(acp, rawId, { permission_mode: res.mode });
    const nextMode = effectiveModeOf(rawId) || res.mode;
    const runner = activeTurns.get(pid);
    if (runner && runner.turn === turn) runner.activeMode = nextMode;
    rt.modeSet?.(pid, prevMode, nextMode, res.mode_actor);
    if (stopped || acp.proc !== proc || turn?.cancelled || detached() || cancelling.has(rawId) || archived.has(rawId)) return { outcome: { outcome: "cancelled" } };
  }
  if(!res.allow&&!isPlan&&isAsst&&!isInbox&&!isGuest&&isBash&&res.reason==="gate_rule"){recordGateRuleDenial(turn||autonomousTurns.get(pid),res.message);return{outcome:{outcome:"cancelled"}}}
  const chosen=res.allow?!isPlan&&res.always&&allowAlways?allowAlways:allowOnceOpt:rejectOpt,note=!res.allow&&(isPlan||!res.reason)&&typeof (isPlan?res.feedback||res.message:res.message)=="string"?(isPlan?res.feedback||res.message:res.message).trim():"";if(note&&(chosen||isPlan)){const live=turn||autonomousTurns.get(pid);live&&(live.refusals??=[]).push(`\uFF08\u6CA1\u6709\u6267\u884C\uFF09${note}`)}return chosen?{outcome:{outcome:"selected",optionId:chosen.optionId}}:{outcome:{outcome:"cancelled"}}}async function handleElicitationRequest(acp,params){const proc=acp.proc,rawId=params?.sessionId,pid=toPersonaId(rawId),turn=promptTurns.get(pid);turn&&(turn.toolActivity=!0);if(acp?.inbox||isInboxSession(rawId)||acp?.guest||isGuestSession(rawId))return{action:"cancel"};const detached=()=>!!(turn?.pendingDetach||autonomousTurns.get(pid)?.pendingDetach);if(stopped||!proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{action:"cancel"};const mapped=mapElicitationRequest(params);if(!mapped)return{action:"cancel"};const toolCallId=typeof params?.toolCallId=="string"?params.toolCallId.trim():"",ac=new AbortController;let asks=permissionAsks.get(rawId);asks||permissionAsks.set(rawId,asks=new Map),asks.set(ac,acp);let res;try{res=await rt.ask({id:interactionId(runtimeId,pid,mapped.mode==="url"?"elicitation":"question",mapped.elicitationId||toolCallId||newToken()),kind:mapped.mode==="url"?"elicitation":"question",session_id:pid,tool_name:"AskUserQuestion",...toolCallId?{tool_use_id:toolCallId}:{},...mapped.mode==="url"?{elicitation:{mode:"url",url:mapped.url,message:mapped.message,elicitation_id:mapped.elicitationId}}:{questions:mapped.questions},can_cancel:!0},{signal:ac.signal})}catch(err){if(ac.signal.aborted)return{action:"cancel"};throw err}finally{asks.delete(ac),asks.size===0&&permissionAsks.get(rawId)===asks&&permissionAsks.delete(rawId);const wake=autonomousTurns.get(pid);wake&&(wake.lastUpdate=Date.now()),want&&setImmediate(()=>{maybeExit()})}return stopped||acp.proc!==proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId)?{action:"cancel"}:mapElicitationAnswer(mapped,res)}function withdrawPermissionAsks(rawId,why,onlyAcp){const asks=permissionAsks.get(rawId);if(!asks)return;const matching=onlyAcp?[...asks].filter(([,owner])=>owner===onlyAcp).map(([ac])=>ac):[...asks.keys()];if(matching.length){for(const ac of matching)asks.delete(ac);asks.size===0&&permissionAsks.get(rawId)===asks&&permissionAsks.delete(rawId);for(const ac of matching)ac.abort(new Error(why))}}function readCacheMetadata(){const convs=fileVersions.text(join(agyDir,"cache","conversation_metadata.json"),text=>{try{return JSON.parse(text)?.conversations||{}}catch{return{}}}),cwdByConv=fileVersions.text(join(agyDir,"cache","last_conversations.json"),text=>{const out={};try{for(const[dir,cid]of Object.entries(JSON.parse(text)||{}))typeof cid=="string"&&!out[cid]&&(out[cid]=dir)}catch{}return out});return{convs,cwdByConv}}const personaSessionStore=createSessionStateStore(agyDir,{runtime:runtimeId,launcher:launcherName,prefix}),personaSessions=new Map,checkedPersonaSessions=new Set,drivenSessions=new Map;function restorePersonaSession(rawId){if(checkedPersonaSessions.has(rawId))return personaSessions.get(rawId);checkedPersonaSessions.add(rawId);restorePersonaDriven(rawId);const saved=personaSessionStore.read(rawId);if(saved)return personaSessions.set(rawId,saved),createdAt.set(rawId,saved.created_at),sessionCwds.set(rawId,saved.cwd),saved.assistant&&assistants.add(toPersonaId(rawId)),saved.origin===INBOX_ORIGIN&&inboxSessions.set(rawId,{policy:normalizeInboxPolicy(saved.inbox_policy,agyDir,home),rawPolicy:saved.inbox_policy,settingsPath:""}),saved.guest_policy&&(()=>{try{guestSessions.set(rawId,{policy:normalizeGuestPolicy(saved.guest_policy),rawPolicy:saved.guest_policy,settingsPath:""})}catch{}})(),saved.closed&&archived.add(rawId),saved.deferred&&saved.awaiting_first_message&&deferredStarts.set(rawId,!0),saved.title&&sessionTitles.set(rawId,saved.title),saved.model&&sessionModels.set(rawId,saved.model),saved.explicit_model&&explicitModels.set(rawId,saved.explicit_model),saved.mode_info&&sessionModes.set(rawId,{...saved.mode_info,nativeMode:void 0,applyingAuto:!1}),saved}function persistPersonaSession(rawId,changes={}){const prior=personaSessions.get(rawId);if(!prior)return;const state={...prior,assistant:prior.assistant||isAssistant(rawId),model:sessionModels.get(rawId),explicit_model:explicitModels.get(rawId),mode_info:sessionModes.get(rawId),title:sessionTitles.get(rawId),deferred:deferredStarts.has(rawId),...changes};personaSessionStore.write(rawId,state),personaSessions.set(rawId,state)}function policyHash(policy){return createHash("sha256").update(policy).digest("hex")}function rememberPersonaSession(rawId,cwd,acp,overrides={}){const spec=acp.channelSpec,inbox=!!(acp.inbox||isInboxSession(rawId)),inboxRaw=inboxSessions.get(rawId)?.rawPolicy,guest=!!(acp.guest||isGuestSession(rawId)),guestRaw=guestSessions.get(rawId)?.rawPolicy,base={created_at:createdAt.get(rawId),cwd,assistant:acp.isAsst,awaiting_first_message:!0,supervision_policy:policyHash(readPolicy(policyRoot,rawId)),channel:{id:spec.id,auth_mode:spec.authMode,rev:spec.rev},...inbox?{origin:INBOX_ORIGIN,...inboxRaw?{inbox_policy:inboxRaw}:{}}:{},...guest&&guestRaw?{guest_policy:guestRaw}:{},...overrides},state={...base,assistant:base.assistant||isAssistant(rawId),model:sessionModels.get(rawId),explicit_model:explicitModels.get(rawId),mode_info:sessionModes.get(rawId),title:sessionTitles.get(rawId),deferred:deferredStarts.has(rawId)};personaSessionStore.write(rawId,state),personaSessions.set(rawId,state),checkedPersonaSessions.add(rawId)}
function restorePersonaDriven(rawId) {
  try { if (lstatSync(join(brainDirOf(rawId), PERSONA_DRIVEN)).isFile()) drivenSessions.set(rawId, true) } catch {}
}
function markPersonaDriven(rawId) {
  if (personaSessions.has(rawId) || drivenSessions.get(rawId)) return
  drivenSessions.set(rawId, writePrivate(brainDirOf(rawId), PERSONA_DRIVEN, '1'))
}
function nativeConversation(rawId, cwd) {
  return !personaSessions.has(rawId) && !drivenSessions.has(rawId) && !createdAt.has(rawId) && !isAssistant(rawId, void 0, cwd)
}
function brainDirOf(rawId){return join(agyDir,"brain",rawId)}function historyOf(rawId){return`${runtimeId}:${rawId}:full:api-errors:content-v3:step-ids-v2:mcp-tools:lazy-media:checkpoints:wakes:file-links:interrupts:system-messages:tool-headers:turn-end`}function projectedHandoff(rawId,p,steps,history){const before=mapTranscriptItems(rawId,{steps:p.fullSteps,history:p.baseHistory,immutablePrefix:p.immutablePrefix,turnEnded:false},{full:!1,includeMedia:!0}).items,after=mapTranscriptItems(rawId,{steps,history,immutablePrefix:steps.length,turnEnded:false},{full:!1,includeMedia:!0}).items,byId=new Map(after.map(item=>[item.id,item])),updates=[];for(const item of before){const next=byId.get(item.id);if(!next||!!externalOutputMetaOf(item)!==!!externalOutputMetaOf(next)||next!==item&&JSON.stringify(next)!==JSON.stringify(item))return null;updates.push(item.seq)}return updates}function projectedHistory(rawId,history,steps,synthetic,fullSteps=steps,immutablePrefix=0){let p=projections.get(rawId);if(!p){let file="",unreadable=!1;try{file=readFileSync(join(brainDirOf(rawId),HISTORY_EPOCH),"utf8").trim()}catch(err){unreadable=err?.code!=="ENOENT"}const valid=/^[\da-f]{8}$/.test(file);projections.set(rawId,p={token:valid||!file&&!unreadable?file:newToken(),file:valid?file:"",shown:new Set,fullSteps:[],immutablePrefix:0,synthetic:!1})}const rotate=()=>{p.token=p.next??newToken(),p.next=void 0,projectionHandoffs.delete(rawId)};if(synthetic){const shown=new Set(steps);p.synthetic&&[...p.shown].some(step=>!shown.has(step))&&rotate(),p.shown=shown,p.fullSteps=fullSteps,p.immutablePrefix=immutablePrefix,p.baseHistory=history;if(shown.size&&p.next===void 0&&p.token===p.file){const next=newToken();writePrivate(brainDirOf(rawId),HISTORY_EPOCH,next)?p.file=p.next=next:p.token=next}}else{if(p.synthetic&&p.shown.size){const updates=projectedHandoff(rawId,p,steps,history);if(updates&&writePrivate(brainDirOf(rawId),HISTORY_EPOCH,p.token)){p.file=p.token,p.next=void 0;const pending=projectionHandoffs.get(rawId)||new Set;for(const seq of updates)pending.add(seq);projectionHandoffs.set(rawId,pending)}else rotate()}p.shown=new Set,p.fullSteps=[]}return p.synthetic=synthetic,p.token?`${history}:projected:${p.token}`:history}function writePrivate(dir,name,value){try{if(!lstatSync(dir).isDirectory())return!1;const flag=constants.O_WRONLY|constants.O_CREAT|constants.O_TRUNC|constants.O_NOFOLLOW;return writeFileSync(join(dir,name),`${value}
`,{flag,mode:384}),!0}catch{return!1}}function cutMatches(cut,transcript){return cut?.branch===transcript.branch&&cut.next===JSON.stringify(transcript.steps.find(step=>step.step_index>=cut.skip[0]))}function nativeCutState(native){return Number.isInteger(native?.step_count)&&native.step_count>=0?`${native.step_count}|${native.last_modified_time||""}`:""}function cutNeedsCheck(cut,native){const state=nativeCutState(native);return!!(cut&&state&&cut.state!==state)}function keptSteps(steps,skip){return steps.filter((step,index)=>skip.findLastIndex(bound=>bound<=(step.step_index??index))%2)}function cutFrom(skip,from){return skip=skip.filter(bound=>bound<from),skip.length%2?skip:[...skip,from]}function sparseToDense(stepIndex,skip){if(!skip?.length)return stepIndex;let offset=0;for(let k=0;k<skip.length;k+=2){const a=skip[k],b=k+1<skip.length?skip[k+1]:Infinity;if(stepIndex<a)break;if(stepIndex<b)return-1;offset+=b-a}return stepIndex-offset}function denseToSparse(denseIndex,skip){if(!skip?.length)return denseIndex;let s=denseIndex;for(let k=0;k<skip.length;k+=2){const a=skip[k],b=k+1<skip.length?skip[k+1]:Infinity;if(s<a)break;if(b===Infinity)return a-1;s+=b-a}return s}function maxNumericStepIndex(steps){let max=-1;for(let i=0;i<steps.length;i++){const idx=steps[i]?.step_index;typeof idx=="number"&&idx>max&&(max=idx)}return max}function putLru(map,key,val,max){for(map.delete(key),map.set(key,val);map.size>max;)map.delete(map.keys().next().value)}function rememberCut(rawId,transcript,limit,native,skip=[limit]){noCutChecks.delete(rawId),nativeCuts.set(rawId,{branch:transcript.branch,limit,skip,state:nativeCutState(native),next:JSON.stringify(transcript.steps.find(step=>step.step_index>=skip[0]))})}function nativeStepMatchesExport(native,exported){if(!exported||native?.type!==`CORTEX_STEP_TYPE_${exported.type}`)return!1;const nativeTime=native.metadata?.createdAt,exportedTime=exported.created_at;if(nativeTime||exportedTime){const a=Date.parse(nativeTime||""),b=Date.parse(exportedTime||"");if(!Number.isFinite(a)||!Number.isFinite(b)||Math.floor(a/1e3)!==Math.floor(b/1e3))return!1}if(exported.type==="USER_INPUT"){const text=(native.userInput?.items||[]).map(item2=>item2.text||"").join(`
`);return comparableInput(text)===comparableInput(exported.content||"")}if(exported.type==="PLANNER_RESPONSE"){const response=native.plannerResponse?.response;return typeof response=="string"&&response===(exported.content||"")}return!0}function nativeExportMatches(transcript,nativeSteps){const exported=new Map(transcript.steps.map((step,index)=>[step.step_index??index,step]));return nativeSteps.every((step,index)=>nativeStepMatchesExport(step,exported.get(index)))}
  const exportedProjections = new WeakMap();

  function exportedTranscriptOf(rawId, transcript = readTranscript(brainDirOf(rawId), true)) {
    const seed = forkSeeds.get(rawId);
    if (seed) {
      if (!transcript.steps.length) return { steps: seed, history: historyOf(rawId) + ":fork", branch: "" };
      forkSeeds.delete(rawId);
    }
    const cut = nativeCuts.get(rawId);
    const retries = promptRetries.get(rawId);
    const notices = promptNotices.get(rawId);
    const projected = cut || retries || notices;
    if (projected) {
      const cached = exportedProjections.get(transcript);
      if (cached && cached.cut === cut && cached.retries === retries && cached.notices === notices) return cached.exported;
    }
    const kept = cutMatches(cut, transcript) ? keptSteps(transcript.steps, cut.skip) : transcript.steps;
    const compact = transcript.compact ? ":compact" : "";
    const branch = transcript.branch ? ":branch:" + transcript.branch : "";
    const revision = transcript.generation ? ":revision:" + transcript.generation : "";
    const cutRevision = kept.length < transcript.steps.length ? ":cut:" + cut.skip.join("-") : "";
    const exported = {
      steps: withPromptNotices(rawId, withoutRetriedInputs(rawId, kept)),
      history: historyOf(rawId) + compact + branch + revision + cutRevision,
      branch: transcript.branch,
      revision: transcript.revision || "",
      updates: transcript.updates || {},
      updateVersion: transcript.updateVersion || 0,
    };
    if (projected) exportedProjections.set(transcript, { cut, retries, notices, exported });
    return exported;
  }
function tailKey(transcript,native){const last=transcript.steps.at(-1);return[transcript.history,last?.step_index,last?.created_at,native?.step_count,native?.last_modified_time].join("|")}function maxStepIndex(steps){return steps.reduce((max,step,index)=>Math.max(max,typeof step?.step_index=="number"?step.step_index:index),-1)}function explicitInput(step){return step.type==="USER_INPUT"&&(!step.source||step.source==="USER_EXPLICIT")}function explicitInputs(steps){return steps.filter(explicitInput).length}function exportedHasReply(steps,baseMaxIndex,replyText,inputCount=0,allowTruncated=!1){let inputs=0,last;for(const[index,step]of steps.entries()){if(explicitInput(step)&&inputs++,inputCount>0&&inputs>inputCount)break;inputCount>0&&inputs!==inputCount||(step.step_index??index)>baseMaxIndex&&["USER_INPUT","PLANNER_RESPONSE","GENERIC","ERROR_MESSAGE"].includes(step.type)&&(last=step)}const fragments=allowTruncated&&last?.truncated_fields?.includes("content")&&typeof last.content=="string"?last.content.split(/<truncated \d+ bytes>/):[],truncatedMatch=fragments.length===2&&replyText?.trim().startsWith(fragments[0].trimEnd())&&replyText.trim().endsWith(fragments[1].trimStart());return last?.type==="ERROR_MESSAGE"||last?.type==="PLANNER_RESPONSE"&&!last.tool_calls?.length&&last.status!=="RUNNING"&&typeof last.content=="string"&&!!last.content.trim()&&(!replyText||last.content.trim()===replyText.trim()||truncatedMatch)}function pendingReplaced(pending,steps,curMax=maxStepIndex(steps)){if(pending.inputCount>0){const inputs=explicitInputs(steps);if(inputs>pending.inputCount)return!0;if(pending.waitForInput&&inputs<pending.inputCount)return!1}return curMax>pending.baseMaxIndex&&(!pending.hasReply||exportedHasReply(steps,pending.baseMaxIndex,pending.replyText,pending.inputCount,Date.now()>=pending.expiresAt))}function clearExportPoll(rawId){clearInterval(exportPolls.get(rawId)),exportPolls.delete(rawId)}function scheduleExportPoll(rawId,baseMaxIndex,expectReply){clearExportPoll(rawId);const pid=toPersonaId(rawId),deadline=Date.now()+exportSettleTimeoutMs;let busy=!1;const timer=setInterval(async()=>{if(stopped||archived.has(rawId)||activeTurns.has(pid)){clearExportPoll(rawId);return}if(busy||rewinding.has(pid))return;busy=!0;try{await syncTranscriptAppendAsync(rawId);if(stopped||archived.has(rawId)||activeTurns.has(pid)){clearExportPoll(rawId);return}if(rewinding.has(pid))return;const raw=await readTranscriptAsync(brainDirOf(rawId),!0),exported=exportedTranscriptOf(rawId,raw);(!unexportedTurns.has(rawId)&&(!expectReply||exportedHasReply(exported.steps,baseMaxIndex))||Date.now()>=deadline)&&clearExportPoll(rawId)}finally{busy=!1}},exportPollMs);timer.unref?.(),exportPolls.set(rawId,timer)}function readSteeredInputs(rawId){if(steeredInputs.has(rawId))return steeredInputs.get(rawId);let list=[];try{const parsed=fileVersions.text(join(brainDirOf(rawId),STEERED_INPUTS),raw=>{try{return JSON.parse(raw)}catch{return[]}});Array.isArray(parsed)&&(list=parsed.filter(e=>e&&Number.isInteger(e.ordinal)&&e.ordinal>0&&typeof e.text=="string").map(e=>({ordinal:e.ordinal,text:e.text,...typeof e.clientMsgId=="string"&&e.clientMsgId?{clientMsgId:e.clientMsgId}:{}})))}catch{}return steeredInputs.set(rawId,list),list}function persistSteeredInputs(rawId,list){steeredInputs.set(rawId,list);try{ensureBrainDir(rawId)}catch{}writePrivate(brainDirOf(rawId),STEERED_INPUTS,JSON.stringify(list)),deleteListSummary(rawId),bumpSentMsgVersion(rawId)}function recordSteeredInput(rawId,ordinal,text,clientMsgId){const cmp=comparableInput(text),next=readSteeredInputs(rawId).filter(e=>e.ordinal!==ordinal);next.push({ordinal,text:cmp,...clientMsgId?{clientMsgId}:{}}),next.length>512&&next.splice(0,next.length-512),persistSteeredInputs(rawId,next)}function pruneSteeredInputs(rawId,maxOrdinal){const prev=readSteeredInputs(rawId),next=prev.filter(e=>e.ordinal<=maxOrdinal);return next.length!==prev.length?(persistSteeredInputs(rawId,next),!0):!1}function steeredInputFor(rawId){const list=readSteeredInputs(rawId);if(!list.length)return;return(_index,text,ordinal,msgId)=>{const cmp=comparableInput(text);return list.some(e=>msgId&&e.clientMsgId&&e.clientMsgId===msgId||e.ordinal===ordinal&&e.text===cmp)}}function ensureBrainDir(rawId){const brainRoot=join(agyDir,"brain");let bs;try{bs=lstatSync(brainRoot)}catch(e){e?.code==="ENOENT"&&lstatSync(agyDir).isDirectory()&&(mkdirSync(brainRoot,{mode:448}),bs=lstatSync(brainRoot))}if(bs?.isDirectory())try{mkdirSync(brainDirOf(rawId),{mode:448})}catch(e){if(e?.code!=="EEXIST")throw e}}function syncActiveTurnOptions(rawId,acp,{permission_mode,effort,orchestrator}={}){const runner=activeTurns.get(toPersonaId(rawId));if(!runner||runner.acp!==acp)return;if(permission_mode)runner.activeMode=effectiveModeOf(rawId);if(effort){const nextModel=sessionModels.get(rawId);nextModel&&(runner.activeModel=nextModel),runner.activeEffort=isOrchestratorModel(runner.activeModel)?"":readStoredMode(rawId)?.effort||effort}if(orchestrator)try{const next=validateOrchestratorParam(orchestrator),prev=runner.activeOrchestrator||{planner:"",executor:""};runner.activeOrchestrator={planner:next.planner||prev.planner,executor:next.executor||prev.executor}}catch{}}function optionsMatchActiveTurn(rawId,runner,entry){const p=entry.params;if(p.restart_worker===!0||runner.activeIsAsst!==void 0&&entry.isAsst!==runner.activeIsAsst||p.origin!==void 0&&(p.origin===INBOX_ORIGIN)!==!!runner.activeInbox)return!1;const curModel=runner.activeModel||sessionModels.get(rawId)||readStoredModel(rawId)||configuredModel()||"",sameModel=!p.model||p.model===curModel||curModel!==""&&configuredModel(p.model)===configuredModel(curModel),sameMode=!p.mode||p.mode===(runner.activeMode||effectiveModeOf(rawId)),sameEffort=!p.effort||p.effort===(runner.activeEffort||readStoredMode(rawId)?.effort||""),sameOrchestrator=!p.orchestrator||(()=>{try{const o=validateOrchestratorParam(p.orchestrator),a=runner.activeOrchestrator||{planner:"",executor:""};return o.planner===a.planner&&o.executor===a.executor}catch{return!1}})(),sameChannel=!p.channel||normalizeChannel(p.channel,providerEnv,agyDir).key===(runner.acp?.channelSpec?.key||runner.activeChannelKey),sameInboxPolicy=p.inbox_policy===void 0||(()=>{try{return!!runner.activeInbox&&JSON.stringify(normalizeInboxPolicy(p.inbox_policy,agyDir,home))===runner.activeInboxPolicyKey}catch{return!1}})(),sameGuestPolicy=p.guest_policy===void 0||(()=>{try{return!!runner.activeGuest&&JSON.stringify(normalizeGuestPolicy(p.guest_policy))===runner.activeGuestPolicyKey}catch{return!1}})(),samePolicy=entry.nextPolicy===entry.prevPolicy&&(runner.activePolicy===void 0||entry.nextPolicy===runner.activePolicy);return sameModel&&sameMode&&sameEffort&&sameOrchestrator&&sameChannel&&sameInboxPolicy&&sameGuestPolicy&&samePolicy}function clientMsgIdFor(rawId){return(_index,text,ordinal)=>{const sent=sentMsgIds.get(`${rawId}:${ordinal}`);return sent&&sent.text===comparableInput(text)?sent.clientMsgId:void 0}}function comparableInput(text){return text.replace(/^\/plan(?:\s+|$)/,"").replace(/<attached_images>[\s\S]*?<\/attached_images>/g,"").trim()}function markDirtySeq(pid,seq){let set=dirtyLiveSeqs.get(pid);set||dirtyLiveSeqs.set(pid,set=new Set),set.add(seq)}function transcriptOf(rawId,native,transcript,rawTranscript){const pid=toPersonaId(rawId),turn=liveTurnOf(pid);if(turn?.liveSteps.length){const projected=[...turn.priorPending,...turn.liveSteps];return{steps:[...turn.base.steps,...projected],history:projectedHistory(rawId,turn.base.history,projected,!0,[...turn.base.steps,...projected],turn.base.steps.length),synthetic:!0,active:!0,immutablePrefix:turn.base.steps.length,baseSteps:turn.base.steps}}rawTranscript??=transcript?void 0:readTranscript(brainDirOf(rawId),!0),transcript??=exportedTranscriptOf(rawId,rawTranscript);const curMax=maxStepIndex(transcript.steps),pending=unexportedTurns.get(rawId);if(pending)if(pendingReplaced(pending,transcript.steps,curMax))unexportedTurns.delete(rawId);else return{...transcript,steps:[...pending.base.steps,...pending.steps],history:projectedHistory(rawId,pending.base.history,pending.steps,!0,[...pending.base.steps,...pending.steps],pending.base.steps.length),synthetic:!0,active:!0,immutablePrefix:pending.base.steps.length,baseSteps:pending.base.steps};const history=projectedHistory(rawId,transcript.history,transcript.steps,!1),effNative=withoutStaleWorking(rawId,native===void 0?readConversationStates().get(rawId):native),running=hasLiveWork(pid)||nativeWorking(effNative),tail=nativeTails.get(rawId);if(tail?.history===transcript.history){const exported=new Set(transcript.steps.map((step,index)=>step.step_index??index)),count=effNative?.step_count,failed=tail.key===tailKey(transcript,effNative)&&tail.failed,extra=[...tail.found.values(),failed].filter(step=>step&&!exported.has(step.step_index)&&!(step.step_index>=count)).sort((a,b)=>a.step_index-b.step_index);if(extra.length){const steps=[...transcript.steps];for(const step of extra){const at=steps.findIndex(other=>other.step_index>step.step_index);steps.splice(at<0?steps.length:at,0,step)}const gaps=extra.filter(step=>step.step_index<curMax).map(step=>step.step_index),turnEnded2=sessionTurnState(rawId,effNative,transcript,{steps},running,summaryReadFailure.count>0,rawTranscript).status==="done";return{...transcript,history:history+(gaps.length?`:native-errors:${gaps}`:"")+(extra.includes(failed)?":native-read-failed":""),steps,immutablePrefix:steps.length,turnEnded:turnEnded2,active:running}}}const turnEnded=sessionTurnState(rawId,effNative,transcript,transcript,running,summaryReadFailure.count>0,rawTranscript).status==="done";return{...transcript,history,immutablePrefix:transcript.steps.length,turnEnded,active:running}}function withModeNotice(rawId,transcript){const notice=modeNotices.get(rawId);if(!notice)return transcript;const cached=modeNoticeCache.get(transcript.steps);if(cached&&cached.notice===notice)return{...transcript,steps:cached.steps,history:`${transcript.history}:auto-refusal:${notice.at}`,immutablePrefix:cached.immutablePrefix,baseSteps:void 0};const steps=[];let inserted=!1,insertedAt=-1;for(let i=0;i<transcript.steps.length;i++){const step=transcript.steps[i],index=typeof step?.step_index=="number"?step.step_index:i;!inserted&&index>=notice.at&&(steps.push({step_index:notice.at,type:MODE_NOTICE_STEP,status:"DONE",created_at:notice.created_at,content:AUTO_REFUSAL_NOTICE}),inserted=!0,insertedAt=i),steps.push(index>=notice.at?{...step,step_index:index+1,native_step_index:step.native_step_index??index}:step)}inserted||(insertedAt=transcript.steps.length,steps.push({step_index:notice.at,type:MODE_NOTICE_STEP,status:"DONE",created_at:notice.created_at,content:AUTO_REFUSAL_NOTICE}));const basePrefix=Number.isInteger(transcript.immutablePrefix)?transcript.immutablePrefix:transcript.steps.length,immutablePrefix=insertedAt<=basePrefix?basePrefix+1:basePrefix;return modeNoticeCache.set(transcript.steps,{notice,steps,immutablePrefix}),{...transcript,steps,history:`${transcript.history}:auto-refusal:${notice.at}`,immutablePrefix,baseSteps:void 0}}function rememberAutoRefusalNotice(rawId){modeNotices.has(rawId)||(modeNotices.set(rawId,{at:maxStepIndex(transcriptOf(rawId).steps)+1,created_at:new Date().toISOString()}),clearSessionReadFlights(rawId),syncTranscriptAppend(rawId))}function withoutStaleWorking(rawId,native){const mark=staleWorkingAt.get(rawId);return mark===void 0||!native?native:Number.isInteger(native.step_count)&&native.step_count>mark?(staleWorkingAt.delete(rawId),native):nativeWorking(native)?{...native,status:"CASCADE_RUN_STATUS_IDLE",not_fully_idle:!1}:native}function nativeStateOf(rawId){let native;try{native=summaryDb().get(rawId),noteSummaryRead()}catch(error){noteSummaryRead(error)}return withoutStaleWorking(rawId,native)}function nativeHistoryWorker(rawId) {
  const acp = acpOf(rawId);
  if (!acp || acp.isAsst && !acp.proc || acp.inbox && !isAttestedInboxAcp(acp) ||
      acp.guest && !isAttestedGuestAcp(acp)) return;
  return acp;
}

function missingNativeTail(steps, count, found) {
  const first = Math.max(0, count - 8);
  const missing = new Set();
  for (let index = first; index < count; index++) {
    if (!found?.has(index)) missing.add(index);
  }
  for (let i = steps.length - 1; i >= 0 && missing.size; i--) {
    missing.delete(steps[i]?.step_index ?? i);
  }
  return [...missing];
}

function readNativeError(rawId,native=nativeStateOf(rawId),transcript=exportedTranscriptOf(rawId)){native=withoutStaleWorking(rawId,native);const count=native?.step_count;if(!Number.isInteger(count)||hasLiveWork(toPersonaId(rawId))||nativeWorking(native)||externalNativeReadUnsafe(rawId,native))return;const key=tailKey(transcript,native),previous=nativeTails.get(rawId),found=previous?.history===transcript.history?previous.found:new Map,missing=missingNativeTail(transcript.steps,count,found);if(!missing.length)return;if(previous?.key===key&&(!previous.retryAt||Date.now()<previous.retryAt))return previous.pending;const acp=nativeHistoryWorker(rawId);if(!acp)return;const entry={key,history:transcript.history,found,tries:previous?.key===key?previous.tries:0,failed:previous?.key===key?previous.failed:void 0};return nativeTails.set(rawId,entry),entry.pending=withAcp(acp,async()=>{const notFound=err=>err?.code==="not_found"||/\bnot_found\b|\btrajectory not found\b|\bcascade is not loaded\b/i.test(err?.message||""),timedOut=err=>/\btimed out\b/i.test(err?.message||"");let reloaded=!1;try{const offset=missing[0],read=async()=>(await acp.nativeRequest("GetCascadeTrajectorySteps",{cascadeId:rawId,stepOffset:offset,disableRehydration:!0})).steps||[];let steps;try{steps=await read()}catch(err){if(!notFound(err))throw err;acp.evictSession(rawId),steps=[]}if(missing.some(index=>!steps[index-offset])&&(reloaded=!0,await acp.ensureSessionLoaded(rawId,sessionCwds.get(rawId)||home,acp.isAsst?await mcpServersFor(toPersonaId(rawId),!0,!!acp.guest):[],acp.guest?[]:extraDirsFor(rawId)),steps=await read()),nativeTails.get(rawId)!==entry||stopped)return;for(const index of missing)steps[index-offset]&&found.set(index,nativeErrorStep(steps[index-offset],index,desyncContext(rawId,transcript.steps,steps,offset,index)));noteNativeTrouble(acp,missing.map(index=>found.get(index))),entry.failed=void 0,(previous?.failed||missing.some(index=>found.get(index)))&&(syncTranscriptAppend(rawId),rt.sessionsChanged())}catch(error){if(nativeTails.get(rawId)!==entry||stopped)return;const permanent=error?.invalidSession===!0||reloaded&&notFound(error),timeout=!permanent&&timedOut(error);permanent?(entry.tries=3,entry.retryAt=void 0):++entry.tries<3&&(entry.retryAt=Date.now()+nativeErrorRetryMs);const text=permanent?"Antigravity no longer has this turn's history. Start a new conversation if you cannot continue.":timeout?"Timed out reading this turn's result from Antigravity.":"Persona could not read this turn's result from Antigravity.";entry.failed={step_index:missing.findLast(index=>!found.has(index)),type:"ERROR_MESSAGE",status:"DONE",created_at:new Date().toISOString(),content:text,...permanent||timeout?{local_notice:!0}:{},turn_error:{turn_error:text,...permanent?{turn_error_kind:"user"}:{}}},log(`agy native turn error (${toPersonaId(rawId)}): ${error.message}`),syncTranscriptAppend(rawId),rt.sessionsChanged()}finally{entry.pending=void 0}}),entry.pending}function desyncContext(rawId,exported,steps,offset,index){const pid=toPersonaId(rawId),turn=promptTurns.get(pid)||activeTurns.get(pid)?.turn;if(cancelling.has(rawId)||turn?.cancelled||turn?.pendingDetach||autonomousTurns.get(pid)?.pendingDetach)return;let input=-1,inputAt=0;const note=(at,type,created)=>{type==="USER_INPUT"&&(at>index?input=1/0:at>input&&(input=at,inputAt=Date.parse(created||"")||0))};exported.forEach((step,i)=>note(step.step_index??i,step.type,step.created_at)),steps.forEach((step,j)=>note(offset+j,String(step?.type||"").replace(/^CORTEX_STEP_TYPE_/,""),step?.metadata?.createdAt));if(input>index||(selfCancels.get(rawId)??-1)>=inputAt)return;const tools=new Set;steps.forEach((step,j)=>{const name=step?.metadata?.toolCall?.name||String(step?.type||"").replace(/^CORTEX_STEP_TYPE_/,"").toLowerCase();offset+j>input&&offset+j<index&&/CANCELL?ED$/.test(step?.status||"")&&/^[\w.:-]{1,80}$/.test(name)&&tools.size<8&&tools.add(name)});return{recover:!0,tools:[...tools]}}function textHash(text){return createHash("sha256").update(text).digest("hex")}function edgeHash(history,index,bytes,prefix2,suffix){return textHash([history,index,"edges",bytes,prefix2,suffix].join("|"))}function writeSettledMarker(rawId,history,index,reply){return!(!reply||!Number.isInteger(index))&&writePrivate(brainDirOf(rawId),TURN_COMPLETION,`${textHash([history,index,reply].join("|"))}:${edgeHash(history,index,Buffer.byteLength(reply),reply.slice(0,8),reply.slice(-8))}`)}function isUnspecifiedSummaryStatus(status){return status==null||status===""||status==="CASCADE_RUN_STATUS_UNSPECIFIED"}function externalNativeReadUnsafe(rawId,native){if(personaSessions.has(rawId)||createdAt.has(rawId)||settledTurns.has(rawId))return false;if(isUnspecifiedSummaryStatus(native?.status))return true;const store=join(agyDir,"conversations",`${rawId}.db`);try{if(!statSync(store).isFile())return false}catch(error){return error?.code!=="ENOENT"&&error?.code!=="ENOTDIR"}const logs=join(brainDirOf(rawId),".system_generated","logs"),recent=Date.now()-6e4;for(const file of[store,`${store}-wal`,join(logs,"transcript.jsonl"),join(logs,"transcript_full.jsonl")])try{if(statSync(file).mtimeMs>=recent)return true}catch{}return false}function countGenericAfter(steps,baseMax){let n=0;for(let i=0;i<steps.length;i++){const s=steps[i];s?.type==="GENERIC"&&(s.step_index??i)>baseMax&&n++}return n}function writeSettledIdleMarker(rawId,history,step){return Number.isInteger(step?.step_index)&&writePrivate(brainDirOf(rawId),TURN_COMPLETION,`idle:${textHash([history,step.step_index,"GENERIC",step.created_at||"",(step.content||"").trim()].join("|"))}`)}function rememberSettledTurn(rawId,turn,exported,index){const reply=turn.streamingText.trim()||turn.quietReply;if(reply){const history=exported?exported.history:turn.base.history,persistedKey2=exported&&Number.isInteger(index)?`${history}|${index}`:"";Number.isInteger(index)&&writeSettledMarker(rawId,history,index,reply),settledTurns.set(rawId,{baseMaxIndex:turn.exportedBaseMax,inputCount:turn.inputCount,branch:exported?.branch??turn.base.branch??"",replyText:reply,persistedKey:persistedKey2});return}if(!turn.toolActivity)return;const toolResults=turn.liveSteps.filter(s=>s?.type==="GENERIC"&&s.status==="DONE").length;if(!(toolResults>0&&toolResults>=turn.liveToolsById.size))return;const last=exported&&lastRelevantStep(exported.steps);let persistedKey="";exported&&last?.type==="GENERIC"&&last.status==="DONE"&&Number.isInteger(last.step_index)&&last.step_index>turn.exportedBaseMax&&explicitInputs(exported.steps)===turn.inputCount&&countGenericAfter(exported.steps,turn.exportedBaseMax)===toolResults&&(writeSettledIdleMarker(rawId,exported.history,last),persistedKey=`${exported.history}|${last.step_index}`),settledTurns.set(rawId,{kind:"idle",baseMaxIndex:turn.exportedBaseMax,inputCount:turn.inputCount,branch:exported?.branch??turn.base.branch??"",toolResults,persistedKey})}function matchesSettledTurn(rawId,transcript){const settled=settledTurns.get(rawId);if(settled){const last=lastRelevantStep(transcript.steps);if(settled.kind==="idle"){if(last?.type==="GENERIC"&&last.status==="DONE"&&transcript.branch===settled.branch&&Number.isInteger(last.step_index)&&last.step_index>settled.baseMaxIndex&&explicitInputs(transcript.steps)===settled.inputCount&&countGenericAfter(transcript.steps,settled.baseMaxIndex)===settled.toolResults){const key=`${transcript.history}|${last.step_index}`;return settled.persistedKey&&settled.persistedKey!==key?hasSettledTurn(rawId,transcript):(settled.persistedKey!==key&&(writeSettledIdleMarker(rawId,transcript.history,last),settled.persistedKey=key),"idle")}}else if(last&&completedReply(last)&&transcript.branch===settled.branch&&Number.isInteger(last.step_index)&&last.step_index>settled.baseMaxIndex&&explicitInputs(transcript.steps)===settled.inputCount&&replyMatchesStep(last,settled.replyText)){const key=`${transcript.history}|${last.step_index}`;return settled.persistedKey!==key&&(writeSettledMarker(rawId,transcript.history,last.step_index,settled.replyText),settled.persistedKey=key),"done"}}return hasSettledTurn(rawId,transcript)}function verifiedNoCutSteps(rawId, transcriptKey, native) {
  if (!transcriptKey || native?.status !== "CASCADE_RUN_STATUS_IDLE") return -1;
  const entry = noCutChecks.get(rawId);
  return entry?.retryAt === 0 && entry.cut === undefined && Number.isInteger(entry.verifiedSteps) &&
    entry.key === nativeCutKeyWithState(transcriptKey, native) ? entry.verifiedSteps : -1;
}

function isSessionFilesQuiet(rawId, quietMs = 6e4) {
  const store = join(agyDir, "conversations", `${rawId}.db`);
  const logs = join(brainDirOf(rawId), ".system_generated", "logs");
  const cutoff = Date.now() - quietMs;
  let sawFile = false;
  for (const file of [store, `${store}-wal`, join(logs, "transcript.jsonl"), join(logs, "transcript_full.jsonl")]) {
    try {
      const st = statSync(file);
      sawFile = true;
      if (st.mtimeMs >= cutoff) return false;
    } catch (error) {
      if (error?.code !== "ENOENT" && error?.code !== "ENOTDIR") return false;
    }
  }
  return sawFile;
}

function quietUnspecified(rawId, native, running, statesFailed) {
  const pid = toPersonaId(rawId);
  return !running && !statesFailed && !!native && isUnspecifiedSummaryStatus(native.status) &&
    !nativeWorking(native) && !native.killed && !hasLiveWork(pid) && !promptTurns.has(pid) &&
    !rewinding.has(pid) && !nativeCuts.has(rawId) && !cutChecks.has(rawId) &&
    isSessionFilesQuiet(rawId);
}

function resolvedSessionStatus(rawId, native, state, statesFailed, evidence) {
  // A pending ACP request can own background tasks even after its foreground reply has finished.
  const turn = promptTurns.get(toPersonaId(rawId));
  if (state.status === "working" && !native?.killed && !turn?.cancelled && !permissionAsks.get(rawId)?.size &&
      turn?.bgSettledIndex !== undefined && evidence.settled() === "done") return "done";
  if (state.status !== "unknown" || statesFailed || rewinding.has(toPersonaId(rawId)) ||
      nativeCuts.has(rawId)) return state.status;
  if (state.reason === "summary_behind" || state.reason === "no_summary" ||
      state.reason === "summary_not_idle" && isUnspecifiedSummaryStatus(native?.status)) {
    const settled = evidence.settled();
    // Preserve confirmed done status while a cut check is in flight to avoid done/unknown oscillation.
    if (settled === "done" || (!cutChecks.has(rawId) && settled)) return settled;
  }
  if (cutChecks.has(rawId)) return state.status;
  if (state.reason === "summary_behind" && !evidence.synthetic) {
    const verified = verifiedNoCutSteps(rawId, evidence.cutKey(), native);
    if (verified > 0) {
      const last = evidence.last();
      if (Number.isInteger(last?.index) && verified > last.index) return last.completed ? "done" : "idle";
    }
  }
  return state.status;
}

function sessionTurnState(rawId, native, exported, nativeTranscript, running, statesFailed, rawTranscript, settledFn) {
  const state = running ? { status: "working" } : transcriptState(nativeTranscript.steps, native, {
    quietUnspecified: quietUnspecified(rawId, native, running, statesFailed),
  });
  const status = resolvedSessionStatus(rawId, native, state, statesFailed, {
    maxStep: () => maxStepIndex(exported.steps),
    settled: settledFn || (() => matchesSettledTurn(rawId, exported)),
    synthetic: nativeTranscript.synthetic,
    cutKey: () => rawTranscript && nativeCutTranscriptKey(rawTranscript),
    last: () => relevantStepEvidence(lastRelevantStep(nativeTranscript.steps)),
  });
  return { state, status };
}

function relevantStepEvidence(step) {
  return step && { index: step.step_index, completed: completedReply(step) };
}

function turnCompletionEvidence(history, last) {
  if (!last) return null;
  const { step_index: index, type, status, created_at } = last;
  if (type === "GENERIC" && status === "DONE" && Number.isInteger(index)) {
    return { idle: textHash([history, index, type, created_at || "", (typeof last.content === "string" ? last.content.trim() : "")].join("|")) };
  }
  if (!completedReply(last)) return null;
  const content = last.content.trim();
  const full = textHash([history, index, content].join("|"));
  if (!last.truncated_fields?.includes("content")) return { full };
  const parts = content.split(/<truncated \d+ bytes>/);
  const omitted = /<truncated (\d+) bytes>/.exec(content)?.[1];
  if (parts.length !== 2 || !omitted) return { full };
  const [head, tail] = parts;
  if (head.trimEnd().length < 8 || tail.trimStart().length < 8) return { full };
  const bytes = Buffer.byteLength(head) + Number(omitted) + Buffer.byteLength(tail);
  return { full, edges: edgeHash(history, index, bytes, head.trimEnd().slice(0, 8), tail.trimStart().slice(-8)) };
}

function readTurnCompletion(rawId, evidence) {
  const value = fileVersions.text(join(brainDirOf(rawId), TURN_COMPLETION), (text) => text?.trim());
  if (!value) return "";
  const match = evidence();
  if (!match) return "";
  if (value.startsWith("idle:")) return match.idle === value.slice(5) ? "idle" : "";
  const [full, edges] = value.split(":");
  return match.full === full || edges && match.edges === edges ? "done" : "";
}

function hasSettledTurn(rawId, transcript) {
  return readTurnCompletion(rawId, () => turnCompletionEvidence(transcript.history, lastRelevantStep(transcript.steps)));
}

function inputKey(rawId,transcript=exportedTranscriptOf(rawId)){const input=transcript.steps.findLast(step=>step?.type==="USER_INPUT"&&(!step.source||step.source==="USER_EXPLICIT"));return[transcript.history,input?.step_index,input?.created_at].join("|")}function maybeReconcileNativeCut(rawId,native=readConversationStates().get(rawId),transcript=readTranscript(brainDirOf(rawId),!0)){const pid=toPersonaId(rawId);if(hasLiveWork(pid)||rewinding.has(pid)||nativeWorking(withoutStaleWorking(rawId,native))||externalNativeReadUnsafe(rawId,native))return;const count=native?.step_count,validCount=Number.isInteger(count)&&count>=0,existing=nativeCuts.get(rawId),maxStep=maxNumericStepIndex(transcript.steps);if(!(validCount&&maxStep>=count&&!cutMatches(existing,transcript))&&!cutNeedsCheck(existing,native))return;if(cutChecks.has(rawId))return cutChecks.get(rawId);const key=nativeCutCacheKey(transcript,native),cached=noCutChecks.get(rawId);if(cached?.key===key&&cached.cut===existing&&(!cached.retryAt||Date.now()<cached.retryAt))return;const acp=nativeHistoryWorker(rawId);if(!acp)return;const prevFails=cached?.key===key&&cached.cut===existing?cached.fails||0:0,markNoCut=(cut,retryAt,verifiedSteps,fails=0)=>putLru(noCutChecks,rawId,{key,cut,retryAt,...fails>0?{fails}:{},...verifiedSteps>0?{verifiedSteps}:{}},512),markRetry=()=>markNoCut(existing,Date.now()+Math.min(cutRetryMaxMs,cutRetryMs*4**prevFails),0,prevFails+1),check2=(async()=>{try{const mcps=acp.isAsst?await mcpServersFor(pid,!0,!!acp.guest):[];await withAcp(acp,()=>acp.ensureSessionLoaded(rawId,sessionCwds.get(rawId)||home,mcps,acp.guest?[]:extraDirsFor(rawId)),!0);if(stopped||archived.has(rawId))return;const snapshot=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,disableRehydration:!0});if(stopped||archived.has(rawId))return;if(snapshot.trajectory?.cascadeId!==rawId){nativeCuts.get(rawId)===existing&&!rewinding.has(pid)&&markRetry();return}const current=nativeCuts.get(rawId);if(stopped||archived.has(rawId)||current!==existing||rewinding.has(pid))return;const nativeSteps=snapshot.trajectory.steps||[],actual=nativeSteps.length;if(actual===0&&validCount&&count>0){nativeCuts.get(rawId)===existing&&!rewinding.has(pid)&&markRetry();return}const matched=cutMatches(current,transcript),exportMatches=nativeExportMatches(transcript,nativeSteps),skip=matched&&current.skip,end=skip.length%2&&actual>current.limit&&transcript.steps.at(current.limit-actual)?.step_index,bounds=end?end>skip.at(-1)&&[...skip,end]:skip,kept=bounds&&keptSteps(transcript.steps,bounds);const maxBefore=maxStepIndex(exportedTranscriptOf(rawId,transcript).steps);let changed=!1,installedCut=!1;current&&(!matched||current.limit!==actual&&exportMatches)&&(nativeCuts.delete(rawId),changed=!0),exportMatches&&maxStep>=actual&&(matched||actual===count)&&((!current||!matched)&&(changed=!0),rememberCut(rawId,transcript,actual,native),installedCut=!0),kept&&nativeSteps.every((step,index)=>nativeStepMatchesExport(step,kept[index]))&&(changed||=bounds!==skip||kept[actual],rememberCut(rawId,transcript,actual,native,kept[actual]?cutFrom(bounds,kept[actual].step_index):bounds),installedCut=!0);const verifiedIdle=!installedCut&&!nativeCuts.has(rawId)&&snapshot.status==="CASCADE_RUN_STATUS_IDLE"&&exportMatches&&actual>maxStep?actual:0;if(installedCut||changed){clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId));const exportedAfter=exportedTranscriptOf(rawId).steps,maxAfter=maxStepIndex(exportedAfter),notice=modeNotices.get(rawId);notice&&maxAfter<maxBefore&&maxAfter<notice.at&&(modeNotices.delete(rawId),changed=!0),readSteeredInputs(rawId).length&&pruneSteeredInputs(rawId,explicitInputs(exportedAfter))&&(changed=!0)}installedCut||markNoCut(nativeCuts.get(rawId),0,verifiedIdle),verifiedIdle>0&&cached?.verifiedSteps!==verifiedIdle&&(changed=!0),changed&&clearSessionReadFlights(rawId),cutChecks.get(rawId)===check2&&cutChecks.delete(rawId),changed&&(syncTranscriptAppendAsync(rawId).catch(()=>{}),rt.sessionsChanged())}catch(error){!stopped&&!archived.has(rawId)&&nativeCuts.get(rawId)===existing&&!rewinding.has(pid)&&markRetry(),log(`agy rewind history: ${error.message}`)}finally{cutChecks.get(rawId)===check2&&cutChecks.delete(rawId)}})();return check2._at=Date.now(),cutChecks.set(rawId,check2),check2}async function reconcileNativeCut(rawId,native=readConversationStates().get(rawId),transcript=readTranscript(brainDirOf(rawId),!0)){return maybeReconcileNativeCut(rawId,native,transcript)}let summaryReadFailure={reason:"",count:0};function noteSummaryRead(error){const previous=summaryReadFailure;if(!error){previous.count&&log(`agy native summary reads recovered after ${previous.count} failure(s)`),summaryReadFailure={reason:"",count:0};return}const reason=String(error.errstr||error.code||"read error");reason!==previous.reason&&log(`agy native summaries unreadable: ${reason}`),summaryReadFailure={reason,count:previous.count+1}}let summaryStateStore;function summaryDb(){return summaryStateStore??=createSummaryStateStore(join(agyDir,"conversation_summaries.db"))}function readConversationStates(){try{const states=summaryDb().states();return noteSummaryRead(),states}catch(error){return noteSummaryRead(error),new Map}}function readConversationStatesChecked(){try{const states=summaryDb().checkedStates();return noteSummaryRead(),states}catch(error){return noteSummaryRead(error),new Map}}function mapTranscriptItemsOpts(rawId,transcript,{full=!1,includeMedia=!0,captureStateAt,captureEndState,checkpointSteps,checkpointEndByteOffset}={}){const bDir=brainDirOf(rawId),cacheSlot=`${bDir}|${full?1:0}|${includeMedia?1:0}`,cacheKey=`${cacheSlot}|${transcript.history}|m${sentMsgVersionOf(rawId)}`;const isSteeredInput=steeredInputFor(rawId);return{brainDir:bDir,full,includeMedia,deferExternalSize:!full,clientMsgIdFor:clientMsgIdFor(rawId),...isSteeredInput?{isSteeredInput}:{},cacheSlot,cacheKey,immutablePrefix:transcript.immutablePrefix,turnEnded:!!transcript.turnEnded,...Number.isInteger(captureStateAt)?{captureStateAt}:{},...captureEndState?{captureEndState:!0}:{},...Array.isArray(checkpointSteps)?{checkpointSteps,checkpointEndByteOffset}:{}}}function mapTranscriptItems(rawId,transcript,o){return stepsToItems(transcript.steps,mapTranscriptItemsOpts(rawId,transcript,o))}function mapTranscriptItemsAsync(rawId,transcript,o){return stepsToItemsAsync(transcript.steps,{...mapTranscriptItemsOpts(rawId,transcript,o),...o?.signal?{signal:o.signal}:{},...o?.priority?{priority:o.priority}:{},...o?._ctrl?{_ctrl:o._ctrl}:{}})}function backgroundTasks(rawId,steps,now=Date.now()){let tasks=backgroundCache.get(steps);return(!tasks||Number.isFinite(tasks.nextExpiry)&&now>=tasks.nextExpiry)&&(tasks=extractBackground(steps,rawId,now),backgroundCache.set(steps,tasks)),tasks}let bgExpiryTimer,bgExpiryAt=0;function scheduleBackgroundExpiry(at){!Number.isFinite(at)||stopped||bgExpiryTimer&&bgExpiryAt<=at||(clearTimeout(bgExpiryTimer),bgExpiryAt=at,bgExpiryTimer=setTimeout(()=>{bgExpiryTimer=void 0,bgExpiryAt=0,stopped||rt.sessionsChanged()},Math.max(0,Math.min(at-Date.now()+25,2147483647))),bgExpiryTimer.unref?.())}
  function acpBackgroundFloor(acp,rawId){return Math.max(acp.startedAt||0,rawId?acp.loadedSessions.get(rawId)?.loadedAt||0:0)-2e3}
  function acpHasBackground(acp,rawId,states,steps=exportedTranscriptOf(rawId).steps,finite=!1){if(!acp?.proc||states.get(rawId)?.killed||!acp.isSessionLoaded(rawId))return!1;const tasks=backgroundTasks(rawId,steps);if(acpRunningBackground(rawId,tasks,acp).some(t=>!finite||t.command||t.kind==="workflow"||t.kind==="agent"))return!0;const floor=acpBackgroundFloor(acp,rawId);for(const[child,at]of tasks.invokedSubagents)if(Date.parse(at)>=floor&&nativeWorking(states.get(child)))return!0;return!1}
  function acpFiniteBackground(acp){if(!acp?.proc||!acp.hasLoadedSessions())return!1;const states=readConversationStates();if(summaryReadFailure.count)return!0;for(const id of acp.loadedSessions.keys())if(acpHasBackground(acp,id,states,void 0,!0))return!0;return!1}
  function observePromptReport(rawId, steps) {
    const pid = toPersonaId(rawId), turn = promptTurns.get(pid);
    if (!Number.isInteger(turn?.exportedBaseMax)) return false;
    const seen = turn.backgroundReportIndex ?? turn.exportedBaseMax;
    if (turn.reportScanSteps?.deref() === steps) return false;
    turn.reportScanSteps = new WeakRef(steps);
    for (let i = steps.length - 1; i >= 0; i--) {
      const step = steps[i], index = step.step_index ?? i;
      if (index <= seen) break;
      if (!isBackgroundReport(step, rawId)) continue;
      turn.backgroundReportIndex = index;
      turn.lastSessionUpdateAt = Date.now();
      if (index > turn.bgSettledIndex) resumeBackgroundTurn(rawId, pid, turn);
      return true;
    }
    return false;
  }
  // #28400: settle /compact at its exported checkpoint; once agy works on after it, steer the queue in (docs/integrations/runtimes.md).
  function settleCompactionTurn(rawId,pid,turn,steps){if(turn.compaction&&Number.isInteger(turn.exportedBaseMax)){const cp=steps.find(s=>s.type==="CHECKPOINT"&&s.step_index>turn.exportedBaseMax);if(!cp)return;turn.compaction=void 0,turn.compactionCheckpoint=cp.step_index,rt.compactionSettled(pid),rt.sessionsChanged(0)}const at=turn.compactionCheckpoint;Number.isInteger(at)&&(turn.compactionContinued||=steps.some(s=>s.step_index>at&&s.type!=="CHECKPOINT"&&exportedWork(s)))&&steerQueuedIntoTurn(rawId,pid,turn)}
  function steerQueuedIntoTurn(rawId, pid, turn, firstOnly = false) {
    const runner = activeTurns.get(pid), queue = queuedTurns.get(pid);
    if (!queue?.length || runner?.turn !== turn || typeof runner.steer !== "function" ||
        turn.cancelled || cancelling.has(rawId) || permissionAsks.get(rawId)?.size) return;
    const length = queue.length;
    while (queue.length && !isCompactCommand(cleanUserText(queue[0].params?.text || "")) &&
        optionsMatchActiveTurn(rawId, runner, queue[0])) {
      runner.steer(queue.shift());
      if (firstOnly) break;
    }
    if (queue.length === 0) queuedTurns.delete(pid);
    if (queue.length < length) rt.sessionsChanged(0);
  }
  function maybePollBackgroundWait(rawId, turn, acp, snapshot) {
    try {
      syncTranscriptAppend(rawId, undefined, snapshot);
      if (turn.failed || turn.cancelled || turn.inactive || !Number.isInteger(turn.exportedBaseMax)) return;
      const { exported } = snapshot;
      if (observePromptReport(rawId, exported.steps) && !turn.pendingDetach) acp.setPromptPaused(rawId, false);
      if (!backgroundWaitTurnIdle(turn, {graceMs: bgWaitGraceMs})) return settleQuietTurn(rawId, turn, snapshot);
      const pid = toPersonaId(rawId);
      const blocked = permissionAsks.get(rawId)?.size > 0 || rewinding.has(pid) || cancelling.has(rawId);
      if (!isWaitingOnlyOnBackground(rawId, turn, exported, {
        graceMs: bgWaitGraceMs, tasks: backgroundTasks(rawId, exported.steps), blocked,
        since: acpBackgroundFloor(acp, rawId),
      })) return settleQuietTurn(rawId, turn, snapshot);
      // Settle the visible reply while the watchdog continues checking native liveness.
      const last = lastRelevantStep(exported.steps);
      if (explicitInputs(exported.steps) !== turn.inputCount) return;
      const settled = settleBackgroundWaitOnce(turn, last.step_index, {
        endStream: () => { turn.live?.end(); commitLiveText(pid, turn); },
        remember: (index) => rememberSettledTurn(rawId, turn, exported, index),
        flush: () => syncTranscriptAppend(rawId, undefined, snapshot),
        notify: () => rt.sessionsChanged(0),
      });
      if (settled) steerQueuedIntoTurn(rawId, pid, turn, true);
    } catch (error) {
      log?.(`agy background-wait poll error: ${error?.message || error}`);
    }
  }
  // #28809: settle a quiet turn too.
  function quietSettleDue(turn){return quietSettleMs>0&&turn.bgSettledIndex===void 0&&!turn.failed&&!turn.cancelled&&!turn.inactive&&Date.now()-turn.lastSessionUpdateAt>=quietSettleMs}
  function settleQuietTurn(rawId,turn,snapshot){if(!quietSettleDue(turn))return;const pid=toPersonaId(rawId);if(permissionAsks.get(rawId)?.size>0||rewinding.has(pid)||cancelling.has(rawId)||turn.pendingDetach||turn.activeThoughtStep!=null||turn.liveSteps?.some(s=>s?.status==="RUNNING"&&s.tool_calls?.length))return;const{exported}=snapshot,last=lastRelevantStep(exported.steps);if(!last||!completedReply(last)||!(last.step_index>turn.exportedBaseMax)||explicitInputs(exported.steps)!==turn.inputCount)return;turn.streamingText.trim()||(turn.quietReply=last.content.trim());settleBackgroundWaitOnce(turn,last.step_index,{endStream:()=>{turn.live?.end(),commitLiveText(pid,turn)},remember:index=>rememberSettledTurn(rawId,turn,exported,index),flush:()=>syncTranscriptAppend(rawId,void 0,snapshot),notify:()=>rt.sessionsChanged(0)})&&(steerQueuedIntoTurn(rawId,pid,turn,!0),log(`agy ${pid}: settled a turn ${quietSettleMs}ms after its final reply with nothing new`))}
  function acpRunningBackground(rawId,tasks,acp){const list=tasks?.runningAll??tasks?.running;if(!list?.length||!acp?.proc||!acp.isSessionLoaded(rawId))return[];const floor=acpBackgroundFloor(acp,rawId);return list.filter(t=>{const s=Date.parse(t.started_at);return!Number.isFinite(s)||s>=floor})}
  function compactBg(bg){return{running:bg.running,...bg.runningAll?.length>bg.running.length?{runningAll:bg.runningAll}:{},ended:bg.ended,nextExpiry:bg.nextExpiry}}
  function sessionBackground(rawId,steps,native,status){const tasks=Array.isArray(steps)?backgroundTasks(rawId,steps):steps,acp=acpOf(rawId),acpLoaded=!!(acp?.proc&&acp.isSessionLoaded(rawId)),running=status!=="offline"&&!native?.killed?acpRunningBackground(rawId,tasks,acp):[],live=running.length>0;return tasks.running.length&&scheduleBackgroundExpiry(tasks.nextExpiry),{...backgroundRow(live?{...tasks,running}:tasks,live),...live&&(status==="done"||status==="idle")?{agy_acp_pid:acp.proc.pid}:{},...status!=="offline"&&!acpLoaded&&!native?.killed&&tasks.running.length?{agy_pane_background:tasks.running}:{}}}function deleteListSummary(rawId){const existing=listSummaryBySession.get(rawId);existing&&(listSummaryBySession.delete(rawId),listSummaryBytes-=existing.bytes)}function saveListSummary(rawId,steps,count,summary){deleteListSummary(rawId);const bytes=512+count*8+2*((summary?.lastText?.length||0)+(summary?.turnError?.turn_error?.length||0)+(summary?.usage?.model?.length||0)+(summary?.plan?.current?.length||0)+(summary?.plan?.items?.reduce((n,x)=>n+(x.text?.length||0)+16,0)||0));if(maxListSummaryEntries<=0||bytes>maxListSummaryBytes)return;for(;listSummaryBySession.size>=maxListSummaryEntries||listSummaryBytes+bytes>maxListSummaryBytes;){const oldest=listSummaryBySession.keys().next().value;if(oldest===void 0)break;deleteListSummary(oldest)}listSummaryBySession.set(rawId,{stepIds:captureStepIds(steps,count),stepsRef:new WeakRef(steps),count,summary,bytes}),listSummaryBytes+=bytes}function listSummaryPrefix(rawId,steps,prefixLimit){const prev=prefixLimit>0?listSummaryBySession.get(rawId):void 0;return prev&&prev.count>0&&prev.count<=prefixLimit&&stepsPrefixMatchesIds(steps,prev.stepIds,prev.count,prev.stepsRef)?(listSummaryBySession.delete(rawId),listSummaryBySession.set(rawId,prev),prev):void 0}function summarizeTranscript(rawId,transcript){const{steps}=transcript,ver=sentMsgVersionOf(rawId),cached=listSummaryCache.get(steps);if(cached&&cached.ver===ver)return cached.summary;const isSteeredInput=steeredInputFor(rawId),run=(arr,s=0,st)=>stepsToItems(arr,{full:!1,summaryOnly:!0,startIndex:s,summaryState:st,...isSteeredInput?{isSteeredInput}:{},clientMsgIdFor:clientMsgIdFor(rawId)}),prefixLimit=Number.isInteger(transcript.immutablePrefix)?Math.max(0,Math.min(transcript.immutablePrefix,steps.length)):steps.length,prev=listSummaryPrefix(rawId,transcript.baseSteps??steps,prefixLimit);let startIndex=0,summaryState;if(prev){if(prev.count===prefixLimit&&prefixLimit===steps.length)return listSummaryCache.set(steps,{ver,summary:prev.summary}),prev.summary;startIndex=prev.count,summaryState=prev.summary.summaryState}if(prefixLimit>startIndex&&prefixLimit<steps.length){const prefixSteps=transcript.baseSteps??steps.slice(0,prefixLimit),prefixSummary=run(prefixSteps,startIndex,summaryState);saveListSummary(rawId,prefixSteps,prefixLimit,prefixSummary),startIndex=prefixLimit,summaryState=prefixSummary.summaryState}const summary=run(steps,startIndex,summaryState);return prefixLimit===steps.length&&(listSummaryCache.set(steps,{ver,summary}),saveListSummary(rawId,steps,steps.length,summary)),summary}async function summarizeTranscriptAsync(rawId,transcript,o){const{steps}=transcript,ver=sentMsgVersionOf(rawId),captureAt=Number.isInteger(o?.captureStateAt)?o.captureStateAt:-1,cached=listSummaryCache.get(steps);if(cached&&cached.ver===ver)return cached.summary;const isSteeredInput=steeredInputFor(rawId),run=(arr,s=0,st,cap=-1)=>stepsToItemsAsync(arr,{full:!1,summaryOnly:!0,startIndex:s,summaryState:st,...isSteeredInput?{isSteeredInput}:{},clientMsgIdFor:clientMsgIdFor(rawId),...o?.priority?{priority:o.priority}:{},...cap>=0?{captureStateAt:cap}:{}}),prefixLimit=Number.isInteger(transcript.immutablePrefix)?Math.max(0,Math.min(transcript.immutablePrefix,steps.length)):steps.length,prev=listSummaryPrefix(rawId,transcript.baseSteps??steps,prefixLimit);let startIndex=0,summaryState;if(prev){if(prev.count===prefixLimit&&prefixLimit===steps.length)return listSummaryCache.set(steps,{ver,summary:prev.summary}),prev.summary;startIndex=prev.count,summaryState=prev.summary.summaryState}if(prefixLimit>startIndex&&prefixLimit<steps.length){const prefixSteps=transcript.baseSteps??steps.slice(0,prefixLimit),prefixSummary=await run(prefixSteps,startIndex,summaryState);saveListSummary(rawId,prefixSteps,prefixLimit,prefixSummary),startIndex=prefixLimit,summaryState=prefixSummary.summaryState}const summary=await run(steps,startIndex,summaryState,captureAt>=startIndex?captureAt:-1);return prefixLimit===steps.length&&(listSummaryCache.set(steps,{ver,summary}),saveListSummary(rawId,steps,steps.length,summary)),summary}function turnCompletionKey(rawId) {
  try {
    const st = statSync(join(brainDirOf(rawId), TURN_COMPLETION), { bigint: true });
    return [st.dev, st.ino, st.size, st.mtimeNs, st.ctimeNs].join(":");
  } catch { return ""; }
}

function nativeCutTranscriptKey(transcript, maxStep = maxNumericStepIndex(transcript.steps)) {
  return [transcript.branch, transcript.revision, transcript.compact ? 1 : 0,
    transcript.steps.length, maxStep].join("\0");
}

function nativeCutCacheKey(transcript, native) {
  return nativeCutKeyWithState(nativeCutTranscriptKey(transcript), native);
}

function nativeCutKeyWithState(transcriptKey, native) {
  return transcriptKey + "\0" + nativeCutState(native);
}

const listedTranscriptCache = new Map();
const MAX_LISTED_TRANSCRIPTS = 256;
const MAX_LISTED_TRANSCRIPT_BYTES = 16 * 1024 * 1024;
let listedTranscriptBytes = 0;

function deleteListedTranscript(rawId) {
  const old = listedTranscriptCache.get(rawId);
  if (old) listedTranscriptBytes -= old.bytes;
  listedTranscriptCache.delete(rawId);
}

function saveListedTranscript(rawId, entry, limit) {
  // The entry retains summaries and small generation metadata, with a separate byte budget.
  const bytes = 512 + 3 * JSON.stringify(entry).length;
  deleteListedTranscript(rawId);
  if (bytes > MAX_LISTED_TRANSCRIPT_BYTES) return;
  while (listedTranscriptCache.size >= limit || listedTranscriptBytes + bytes > MAX_LISTED_TRANSCRIPT_BYTES) {
    deleteListedTranscript(listedTranscriptCache.keys().next().value);
  }
  listedTranscriptCache.set(rawId, { ...entry, bytes });
  listedTranscriptBytes += bytes;
}

function listedNativeTailStatic(rawId) {
  const tail = nativeTails.get(rawId);
  return !tail || !tail.pending && !tail.failed && [...tail.found.values()].every((step) => !step);
}

function listProjection(rawId, pid) {
  if (rewinding.has(pid) || forkSeeds.has(rawId) || unexportedTurns.has(rawId) ||
      liveTurnOf(pid) || projections.get(rawId)?.synthetic || !listedNativeTailStatic(rawId)) return null;
  return {
    cut: nativeCuts.get(rawId),
    retries: promptRetries.get(rawId),
    notices: promptNotices.get(rawId),
    mode: modeNotices.get(rawId),
  };
}

function sameListProjection(saved, current) {
  if (!saved || !current) return false;
  for (const name of ["cut", "retries", "notices", "mode"]) {
    if (current[name] ? saved[name]?.deref() !== current[name] : !!saved[name]) return false;
  }
  return true;
}

function rememberListProjection(projection) {
  if (!projection) return null;
  return Object.fromEntries(Object.entries(projection).filter(([, value]) => value)
    .map(([name, value]) => [name, new WeakRef(value)]));
}

function nativeHistoryKey(native) {
  return [native?.status, native?.not_fully_idle, native?.killed, native?.step_count, native?.last_modified_time].join("|");
}

const rollingTails = new Map();
const rollingAdvanceFlights = new Map();
const MAX_ROLLING_TAILS = 32;
const MAX_ROLLING_TAIL_ITEMS = 4000;
const SOFT_ROLLING_TAIL_ENTRY_BYTES = 4 * 1024 * 1024;
const MAX_ROLLING_TAIL_ENTRY_BYTES = 16 * 1024 * 1024;
const MAX_ROLLING_TAIL_TOTAL_BYTES = 96 * 1024 * 1024;
const ROLLING_TAIL_TARGET_TURNS = 10;
const ROLLING_TAIL_TARGET_TURN_ITEMS = 2000;
const ROLLING_SLIDE_STEPS = 64;
const ROLLING_SLIDE_BYTES = 512 * 1024;
const MAX_ROLLING_WINDOW_BYTES = 2 * 1024 * 1024;
let rollingTailBytes = 0;

const navHighlightIndexes = new Map();
const navAdvanceFlights = new Map();
const MAX_NAV_HIGHLIGHT_ENTRIES = 64;
const MAX_NAV_HIGHLIGHT_BYTES = 16 * 1024 * 1024;
let navHighlightBytes = 0;

const listedIncStates = new Map();
const listedAdvanceFlights = new Map();
const MAX_LISTED_INC_STATES = 256;
const MAX_LISTED_INC_BYTES = 16 * 1024 * 1024;
let listedIncBytes = 0;

const BG_TOOL_NAMES = new Set(["manage_task", "manage_subagents", "schedule", "run_workflow", "invoke_subagent", "send_message"]);
const BG_PENDING_TOOL_NAMES = new Set(["manage_task", "manage_subagents", "invoke_subagent", "send_message"]);

function incTierOf(rawId) {
  return watchedRawIds.has(rawId) || hasLiveWork(toPersonaId(rawId)) ? 2 : 0;
}

function deleteRollingTail(rawId) {
  const old = rollingTails.get(rawId);
  if (old) rollingTailBytes -= old.bytes;
  rollingTails.delete(rawId);
  rollingAdvanceFlights.delete(rawId);
}

function saveRollingTail(rawId, entry) {
  deleteRollingTail(rawId);
  if (stopped || archived.has(rawId) || !entry) return;
  // Never-drop invariant: if an entry still exceeds MAX_ROLLING_TAIL_ENTRY_BYTES, trim oldest items/base prefix to fit
  // rather than dropping the active session; only refuse to store if the minimal cursor window itself exceeds the cap.
  if (entry.bytes > MAX_ROLLING_TAIL_ENTRY_BYTES) {
    const winBytes = stepsWeightRange(entry.cursor?.windowSteps || []) + stepsWeightRange(entry.cursor?.trailingSteps || []);
    const fitted = fitRollingTailEntry(entry.windowBaseItems || [], entry.items || [], winBytes, {
      prefixMaxSeq: entry.windowBasePrefixMaxSeq || 0,
      minSeq: entry.windowBaseMinSeq ?? Infinity,
      complete: !!entry.windowBaseComplete,
      prefixPagePrompts: entry.windowBasePrefixPagePrompts || 0,
      prefixPromptDistance: entry.windowBasePrefixPromptDistance || 0,
    }, {
      prefixMaxSeq: entry.prefixMaxSeq || 0,
      minSeq: entry.minSeq ?? Infinity,
      complete: !!entry.complete,
      prefixPagePrompts: entry.prefixPagePrompts || 0,
      prefixPromptDistance: entry.prefixPromptDistance || 0,
    });
    if (!fitted || fitted.bytes > MAX_ROLLING_TAIL_ENTRY_BYTES) return;
    entry = {
      ...entry,
      windowBaseItems: fitted.base.items,
      windowBasePrefixMaxSeq: fitted.base.prefixMaxSeq,
      windowBaseMinSeq: fitted.base.minSeq,
      windowBaseComplete: fitted.base.complete,
      windowBasePrefixPagePrompts: fitted.base.prefixPagePrompts,
      windowBasePrefixPromptDistance: fitted.base.prefixPromptDistance,
      items: fitted.full.items,
      prefixMaxSeq: fitted.full.prefixMaxSeq,
      minSeq: fitted.full.minSeq,
      complete: fitted.full.complete,
      prefixPagePrompts: fitted.full.prefixPagePrompts,
      prefixPromptDistance: fitted.full.prefixPromptDistance,
      bytes: fitted.bytes,
    };
  }
  const tier = incTierOf(rawId);
  for (let pass = 0; pass <= tier && (rollingTails.size >= MAX_ROLLING_TAILS || rollingTailBytes + entry.bytes > MAX_ROLLING_TAIL_TOTAL_BYTES); pass++) {
    for (const [k] of rollingTails) {
      if (rollingTails.size < MAX_ROLLING_TAILS && rollingTailBytes + entry.bytes <= MAX_ROLLING_TAIL_TOTAL_BYTES) break;
      if (incTierOf(k) <= pass) deleteRollingTail(k);
    }
  }
  if (rollingTails.size < MAX_ROLLING_TAILS && rollingTailBytes + entry.bytes <= MAX_ROLLING_TAIL_TOTAL_BYTES) {
    rollingTails.set(rawId, entry);
    rollingTailBytes += entry.bytes;
  }
}

function deleteNavHighlightIndex(rawId) {
  const old = navHighlightIndexes.get(rawId);
  if (old) navHighlightBytes -= old.bytes;
  navHighlightIndexes.delete(rawId);
  navAdvanceFlights.delete(rawId);
}

function saveNavHighlightIndex(rawId, entry) {
  deleteNavHighlightIndex(rawId);
  if (stopped || archived.has(rawId) || !entry || entry.bytes > MAX_NAV_HIGHLIGHT_BYTES) return;
  const tier = incTierOf(rawId);
  for (let pass = 0; pass <= tier && (navHighlightIndexes.size >= MAX_NAV_HIGHLIGHT_ENTRIES || navHighlightBytes + entry.bytes > MAX_NAV_HIGHLIGHT_BYTES); pass++) {
    for (const [k] of navHighlightIndexes) {
      if (navHighlightIndexes.size < MAX_NAV_HIGHLIGHT_ENTRIES && navHighlightBytes + entry.bytes <= MAX_NAV_HIGHLIGHT_BYTES) break;
      if (incTierOf(k) <= pass) deleteNavHighlightIndex(k);
    }
  }
  if (navHighlightIndexes.size < MAX_NAV_HIGHLIGHT_ENTRIES && navHighlightBytes + entry.bytes <= MAX_NAV_HIGHLIGHT_BYTES) {
    navHighlightIndexes.set(rawId, entry);
    navHighlightBytes += entry.bytes;
  }
}

function deleteListedIncState(rawId) {
  const old = listedIncStates.get(rawId);
  if (old) listedIncBytes -= old.bytes;
  listedIncStates.delete(rawId);
  listedAdvanceFlights.delete(rawId);
}

function saveListedIncState(rawId, entry) {
  deleteListedIncState(rawId);
  if (stopped || archived.has(rawId) || !entry || entry.bytes > MAX_LISTED_INC_BYTES) return;
  const tier = incTierOf(rawId);
  for (let pass = 0; pass <= tier && (listedIncStates.size >= MAX_LISTED_INC_STATES || listedIncBytes + entry.bytes > MAX_LISTED_INC_BYTES); pass++) {
    for (const [k] of listedIncStates) {
      if (listedIncStates.size < MAX_LISTED_INC_STATES && listedIncBytes + entry.bytes <= MAX_LISTED_INC_BYTES) break;
      if (incTierOf(k) <= pass) deleteListedIncState(k);
    }
  }
  if (listedIncStates.size < MAX_LISTED_INC_STATES && listedIncBytes + entry.bytes <= MAX_LISTED_INC_BYTES) {
    listedIncStates.set(rawId, entry);
    listedIncBytes += entry.bytes;
  }
}

function stepMayAffectBackground(step, isBgSlot) {
  if (!step || typeof step !== "object") return false;
  if (step.type === "SYSTEM_MESSAGE") return true;
  if (step.type === "PLANNER_RESPONSE" && Array.isArray(step.tool_calls)) {
    for (const tc of step.tool_calls) if (BG_TOOL_NAMES.has(tc?.name)) return true;
    return false;
  }
  if (step.type === "GENERIC") {
    if (isBgSlot || step[backgroundStart]) return true;
    const c = step.content;
    return typeof c === "string" && (
      c.includes("Tool is running as a background task with task id:") ||
      c.includes("Created the following subagent:") ||
      c.includes("No background tasks are currently running.") ||
      c.includes("background task(s)") ||
      c.includes("active subagent(s)") ||
      c.includes("Task:")
    );
  }
  return false;
}

function computeStepMeta(prev, steps, start, end, stepOffset = 0) {
  let count = prev?.count ?? 0;
  let maxStep = prev?.maxStep ?? -1;
  let maxNumericStep = prev?.maxNumericStep ?? -1;
  let lastStep = prev?.lastStep ?? null;
  let lastRelevant = prev?.lastRelevant ?? null;
  let lastExplicitInput = prev?.lastExplicitInput ?? null;
  let curTurnFailed = prev?.curTurnFailed ?? false;
  let lastTurnFailed = prev?.lastTurnFailed ?? false;
  let lastStateStep = prev?.lastStateStep ?? null;
  let headDecided = prev?.headDecided ?? false;
  let subHead = prev?.subHead ?? false;
  let orcaDecided = prev?.orcaDecided ?? false;
  let orcaWorker = prev?.orcaWorker ?? false;
  let bgIndex = prev?.bgIndex ?? -1;
  const pendingBgSlots = new Set(prev?.pendingBgSlots || []);
  const recentIndices = prev?.recentIndices ? prev.recentIndices.slice() : [];
  for (let i = start; i < end; i++) {
    const step = steps[i];
    const absIdx = stepOffset + i;
    const idx = typeof step?.step_index === "number" ? step.step_index : absIdx;
    bgIndex = Number.isInteger(step?.step_index) && step.step_index >= 0 ? step.step_index : bgIndex + 1;
    pendingBgSlots.delete(bgIndex);
    count++;
    if (idx > maxStep) maxStep = idx;
    if (typeof step?.step_index === "number" && step.step_index > maxNumericStep) maxNumericStep = step.step_index;
    recentIndices.push(idx);
    if (recentIndices.length > 32) recentIndices.shift();
    lastStep = step ? { step_index: step.step_index, created_at: step.created_at } : null;
    if (!step || typeof step !== "object") continue;
    if (!headDecided) {
      const t = String(step.type || "").trim().toUpperCase();
      const s = String(step.source || "").trim().toUpperCase();
      if (t || s) {
        headDecided = true;
        subHead = t === "SYSTEM_MESSAGE" || t === "CORTEX_STEP_TYPE_SYSTEM_MESSAGE" ||
          (t === "USER_INPUT" && !!s && s !== "USER_EXPLICIT" && s !== "SYSTEM");
      }
    }
    if (!orcaDecided && String(step.type || "").trim().toUpperCase() === "USER_INPUT") {
      orcaDecided = true;
      orcaWorker = isOrcaWorkerHead([step]);
    }
    if (step.type === "USER_INPUT" || step.type === "PLANNER_RESPONSE" || step.type === "GENERIC" || step.type === "ERROR_MESSAGE") {
      lastRelevant = step;
    }
    if (explicitInput(step)) {
      lastExplicitInput = { step_index: step.step_index, created_at: step.created_at };
    }
    const observedWake = isObservedWake(step);
    if (observedWake) curTurnFailed = false;
    if (step.type === "PLANNER_RESPONSE") {
      if (Array.isArray(step.tool_calls)) {
        for (let off = 0; off < step.tool_calls.length; off++) {
          if (BG_PENDING_TOOL_NAMES.has(step.tool_calls[off]?.name)) pendingBgSlots.add(bgIndex + 1 + off);
        }
        if (pendingBgSlots.size > 64) {
          for (const slot of pendingBgSlots) if (slot <= bgIndex) pendingBgSlots.delete(slot);
        }
      }
      lastStateStep = {
        index: step.step_index,
        type: step.type,
        statusFailed: ["ERROR", "CANCELLED", "CANCELED"].includes(step.status),
        completed: completedReply(step),
      };
      lastTurnFailed = curTurnFailed;
    } else if (step.type === "GENERIC") {
      lastStateStep = {
        index: step.step_index,
        type: step.type,
        statusFailed: ["ERROR", "CANCELLED", "CANCELED"].includes(step.status),
        completed: false,
      };
      lastTurnFailed = curTurnFailed;
    } else if (step.type === "USER_INPUT") {
      if (!isCompactCommand(cleanUserText(step.content))) {
        if (!observedWake) {
          const turnStart = !step.steered && (!step.source || step.source === "USER_EXPLICIT");
          if (turnStart) curTurnFailed = !!step.prompt_notice?.error;
          else if (step.prompt_notice?.error) curTurnFailed = true;
        }
        lastStateStep = {
          index: step.step_index,
          type: step.type,
          statusFailed: ["ERROR", "CANCELLED", "CANCELED"].includes(step.status),
          completed: false,
        };
        lastTurnFailed = curTurnFailed;
      }
    } else if (step.type === "ERROR_MESSAGE") {
      if (!observedWake) curTurnFailed = true;
      lastStateStep = {
        index: step.step_index,
        type: step.type,
        statusFailed: ["ERROR", "CANCELLED", "CANCELED"].includes(step.status),
        completed: false,
      };
      lastTurnFailed = curTurnFailed;
    } else if (step.type === "PERSONA_AUTONOMOUS_WAKE") {
      curTurnFailed = false;
    }
  }
  return {
    count, maxStep, maxNumericStep, lastStep, lastRelevant, lastExplicitInput,
    curTurnFailed, lastTurnFailed, lastStateStep, headDecided, subHead, orcaDecided, orcaWorker,
    bgIndex, pendingBgSlots: [...pendingBgSlots], recentIndices,
  };
}

function stepEvidenceToTranscriptEvidence(meta) {
  return {
    empty: meta.count === 0,
    last: meta.lastStateStep && {
      index: meta.lastStateStep.index,
      type: meta.lastStateStep.type,
      failed: meta.lastTurnFailed || meta.lastStateStep.statusFailed,
      completed: meta.lastStateStep.completed,
    },
  };
}

function missingNativeTailFromMeta(meta, count) {
  if (!Number.isInteger(count) || count <= 0) return [];
  const first = Math.max(0, count - 8);
  if (meta.count > meta.recentIndices.length && meta.recentIndices[0] > first) return [first];
  const have = new Set(meta.recentIndices);
  const out = [];
  for (let idx = first; idx < count; idx++) if (!have.has(idx)) out.push(idx);
  return out;
}

function isTailUserBoundary(items, i) {
  const it = items[i];
  if (!it || it.role !== "user" || (it.kind !== "text" && it.kind !== "image")) return false;
  const prev = items[i - 1];
  return !(prev?.role === "user" && (prev?.kind === "text" || prev?.kind === "image") && prev?.seq === it.seq);
}

function trimTailItems(
  items,
  maxItems,
  maxBytes,
  prevPrefixMaxSeq = 0,
  prevMinSeq = Infinity,
  prevComplete = true,
  prevPrefixPagePrompts = 0,
  prevPrefixPromptDistance = 0,
  softBytes = maxBytes,
) {
  let first = items.length;
  let count = 0;
  let totalBytes = 0;
  let tailPrompts = 0;
  while (first > 0 && count < maxItems) {
    const seq = items[first - 1]?.seq;
    let start = first;
    let groupBytes = 0;
    while (start > 0 && items[start - 1]?.seq === seq) {
      start--;
      groupBytes += itemWeight(items[start]);
    }
    const groupLen = first - start;
    if (count > 0 && (count + groupLen > maxItems || totalBytes + groupBytes > maxBytes)) break;
    if (count === 0 && totalBytes + groupBytes > maxBytes) break;
    if (count > 0 && totalBytes + groupBytes > softBytes &&
        (tailPrompts >= ROLLING_TAIL_TARGET_TURNS || count >= ROLLING_TAIL_TARGET_TURN_ITEMS)) {
      break;
    }
    for (let k = start; k < first; k++) {
      if (isTailUserBoundary(items, k) && isPagePrompt(items[k])) tailPrompts++;
    }
    first = start;
    count += groupLen;
    totalBytes += groupBytes;
  }
  const tail = first === 0 ? items : items.slice(first);
  const complete = prevComplete && first === 0;
  let prefixMaxSeq = prevPrefixMaxSeq;
  let minSeq = prevMinSeq;
  let prefixPagePrompts = prevPrefixPagePrompts;
  let lastDroppedPrompt = -1;
  for (let i = 0; i < first; i++) {
    const it = items[i];
    const s = it?.seq;
    if (typeof s === "number") {
      if (s > prefixMaxSeq) prefixMaxSeq = s;
      if (s < minSeq) minSeq = s;
    }
    if (isTailUserBoundary(items, i) && isPagePrompt(it)) {
      prefixPagePrompts++;
      lastDroppedPrompt = i;
    }
  }
  const prefixPromptDistance = lastDroppedPrompt >= 0
    ? first - lastDroppedPrompt
    : (prevPrefixPromptDistance > 0 ? prevPrefixPromptDistance + first : 0);
  for (let i = 0; i < tail.length; i++) {
    const s = tail[i]?.seq;
    if (typeof s === "number" && s < minSeq) minSeq = s;
  }
  return { items: tail, complete, prefixMaxSeq, minSeq, prefixPagePrompts, prefixPromptDistance, bytes: totalBytes };
}

function extraBaseItemBytes(baseItems, fullItems) {
  if (!Array.isArray(baseItems) || !baseItems.length || baseItems === fullItems) return 0;
  let extra = baseItems.length * 8;
  if (!Array.isArray(fullItems) || !fullItems.length) {
    for (let i = 0; i < baseItems.length; i++) extra += itemWeight(baseItems[i]);
    return extra;
  }
  const shared = new Set(fullItems);
  for (let i = 0; i < baseItems.length; i++) {
    if (!shared.has(baseItems[i])) extra += itemWeight(baseItems[i]);
  }
  return extra;
}

function collectTailExtFiles(allItems, tailItems) {
  if (!Array.isArray(allItems) || !Array.isArray(tailItems) || !tailItems.length) return null;
  let map = null;
  const offset = allItems.length - tailItems.length;
  if (offset >= 0 && allItems[offset]?.id === tailItems[0]?.id &&
      allItems[allItems.length - 1]?.id === tailItems[tailItems.length - 1]?.id) {
    for (let i = offset; i < allItems.length; i++) {
      const it = allItems[i];
      const meta = externalOutputMetaOf(it);
      if (meta) (map ??= {})[it.id] = meta;
    }
    return map;
  }
  const ids = new Set();
  for (let i = 0; i < tailItems.length; i++) if (tailItems[i]?.id) ids.add(tailItems[i].id);
  for (let i = 0; i < allItems.length; i++) {
    const it = allItems[i];
    if (!ids.has(it?.id)) continue;
    const meta = externalOutputMetaOf(it);
    if (meta) (map ??= {})[it.id] = meta;
  }
  return map;
}

function trimUnsharedBasePrefix(baseItems, fullItems, maxExtraBytes, prev) {
  const shared = new Set(fullItems);
  let extra = baseItems === fullItems || !baseItems.length ? 0 : baseItems.length * 8;
  const unsharedMask = new Uint8Array(baseItems.length);
  if (extra > 0) {
    for (let i = 0; i < baseItems.length; i++) {
      if (!shared.has(baseItems[i])) {
        unsharedMask[i] = 1;
        extra += itemWeight(baseItems[i]);
      }
    }
  }
  if (extra <= maxExtraBytes) {
    return {
      items: baseItems,
      complete: prev.complete,
      prefixMaxSeq: prev.prefixMaxSeq,
      minSeq: prev.minSeq,
      prefixPagePrompts: prev.prefixPagePrompts,
      prefixPromptDistance: prev.prefixPromptDistance,
      extraBytes: extra,
    };
  }
  let drop = 0;
  while (drop < baseItems.length && extra > maxExtraBytes) {
    const seq = baseItems[drop]?.seq;
    while (drop < baseItems.length && baseItems[drop]?.seq === seq) {
      extra -= 8;
      if (unsharedMask[drop]) extra -= itemWeight(baseItems[drop]);
      drop++;
    }
  }
  let prefixMaxSeq = prev.prefixMaxSeq;
  let minSeq = prev.minSeq;
  let prefixPagePrompts = prev.prefixPagePrompts;
  let lastDroppedPrompt = -1;
  for (let i = 0; i < drop; i++) {
    const it = baseItems[i];
    const s = it?.seq;
    if (typeof s === "number") {
      if (s > prefixMaxSeq) prefixMaxSeq = s;
      if (s < minSeq) minSeq = s;
    }
    if (isTailUserBoundary(baseItems, i) && isPagePrompt(it)) {
      prefixPagePrompts++;
      lastDroppedPrompt = i;
    }
  }
  const prefixPromptDistance = lastDroppedPrompt >= 0
    ? drop - lastDroppedPrompt
    : (prev.prefixPromptDistance > 0 ? prev.prefixPromptDistance + drop : 0);
  const kept = drop === 0 ? baseItems : baseItems.slice(drop);
  for (let i = 0; i < kept.length; i++) {
    const s = kept[i]?.seq;
    if (typeof s === "number" && s < minSeq) minSeq = s;
  }
  return {
    items: kept,
    complete: prev.complete && drop === 0,
    prefixMaxSeq,
    minSeq,
    prefixPagePrompts,
    prefixPromptDistance,
    extraBytes: extraBaseItemBytes(kept, fullItems),
  };
}

function fitRollingTailEntry(slidRawItems, mappedRawItems, winBytes, basePrev, fullPrev = basePrev) {
  const avail = MAX_ROLLING_TAIL_ENTRY_BYTES - 4096 - winBytes;
  if (avail < 0) return null;
  const softAvail = Math.max(0, Math.min(avail, SOFT_ROLLING_TAIL_ENTRY_BYTES - 4096 - winBytes));
  const ptrReserve = slidRawItems === mappedRawItems && basePrev === fullPrev
    ? 0 : Math.min(Math.floor(avail / 16), Math.min(MAX_ROLLING_TAIL_ITEMS, slidRawItems.length) * 8);
  let full = trimTailItems(mappedRawItems, MAX_ROLLING_TAIL_ITEMS, Math.max(0, avail - ptrReserve),
    fullPrev.prefixMaxSeq, fullPrev.minSeq, fullPrev.complete,
    fullPrev.prefixPagePrompts, fullPrev.prefixPromptDistance, Math.max(0, softAvail - ptrReserve));
  if (slidRawItems === mappedRawItems && basePrev === fullPrev) {
    return { base: full, full, baseExtra: 0, bytes: 4096 + full.bytes + winBytes };
  }
  const baseTrim = trimTailItems(slidRawItems, MAX_ROLLING_TAIL_ITEMS, avail,
    basePrev.prefixMaxSeq, basePrev.minSeq, basePrev.complete,
    basePrev.prefixPagePrompts, basePrev.prefixPromptDistance, softAvail);
  let base = trimUnsharedBasePrefix(baseTrim.items, full.items, Math.max(0, avail - full.bytes), baseTrim);
  let baseExtra = base.extraBytes;
  if (full.bytes + baseExtra > avail) {
    full = trimTailItems(mappedRawItems, MAX_ROLLING_TAIL_ITEMS, Math.max(0, avail - base.items.length * 8),
      fullPrev.prefixMaxSeq, fullPrev.minSeq, fullPrev.complete,
      fullPrev.prefixPagePrompts, fullPrev.prefixPromptDistance, Math.max(0, softAvail - base.items.length * 8));
    base = trimUnsharedBasePrefix(baseTrim.items, full.items, Math.max(0, avail - full.bytes), baseTrim);
    baseExtra = base.extraBytes;
  }
  return { base, full, baseExtra, bytes: 4096 + full.bytes + baseExtra + winBytes };
}

function tailWindowSlideOffset(committed, maxSteps = 32, maxBytes = 256 * 1024) {
  const totalBytes = stepsWeightRange(committed);
  if (committed.length <= ROLLING_SLIDE_STEPS && totalBytes <= ROLLING_SLIDE_BYTES) return 0;
  let keepStart = committed.length;
  let keepBytes = 0;
  while (keepStart > 0 && committed.length - keepStart < maxSteps) {
    const step = committed[keepStart - 1];
    if (!step || typeof step !== "object" || !Number.isInteger(step.step_index)) break;
    const w = stepWeight(step);
    if (keepBytes + w > maxBytes && committed.length - keepStart > 0) break;
    keepBytes += w;
    keepStart--;
  }
  while (keepStart > 0 && !Number.isInteger(committed[keepStart - 1]?.step_index)) keepStart--;
  // Cap kept window weight at MAX_ROLLING_WINDOW_BYTES (2 MiB) by sliding forward to the newest committed boundary.
  if (totalBytes > MAX_ROLLING_WINDOW_BYTES) {
    while (keepStart < committed.length && stepsWeightRange(committed, keepStart) > MAX_ROLLING_WINDOW_BYTES) {
      keepStart++;
    }
    while (keepStart > 0 && !Number.isInteger(committed[keepStart - 1]?.step_index)) keepStart--;
  }
  if (keepStart <= 0) return 0;
  const baseIdx = committed[keepStart - 1]?.step_index;
  if (!Number.isInteger(baseIdx)) return 0;
  for (let i = keepStart; i < committed.length; i++) {
    if (Number.isInteger(committed[i]?.step_index) && !(baseIdx < committed[i].step_index)) return 0;
  }
  return keepStart;
}

function incExportedHistory(rawId, compact, branch, generation) {
  return historyOf(rawId) + (compact ? ":compact" : "") +
    (branch ? ":branch:" + branch : "") + (generation ? ":revision:" + generation : "");
}

function incCutKey(entry) {
  return [entry.branch, entry.revision, entry.compact ? 1 : 0, entry.meta.count, entry.meta.maxNumericStep].join("\0");
}

function incTailKey(entry, native) {
  const last = entry.meta.lastStep;
  return [entry.exportedHistory, last?.step_index, last?.created_at, native?.step_count, native?.last_modified_time].join("|");
}

function rollingEligible(rawId, pid = toPersonaId(rawId)) {
  if (stopped || archived.has(rawId) || rewinding.has(pid) || forking.has(pid) ||
      hasLiveWork(pid) || forkSeeds.has(rawId) || unexportedTurns.has(rawId) ||
      cutChecks.has(rawId) || projections.get(rawId)?.synthetic || !listedNativeTailStatic(rawId)) return false;
  return !nativeCuts.has(rawId) && !promptRetries.has(rawId) && !promptNotices.has(rawId) && !modeNotices.has(rawId);
}

function rollingTailCanSkipNative(rawId, native, entry) {
  if (nativeWorking(native)) return true;
  const count = native?.step_count;
  if (!Number.isInteger(count)) return true;
  const missingTail = missingNativeTailFromMeta(entry.meta, count);
  return coldHistoryCanSkipNative(rawId, native, {
    maxNumericStep: entry.meta.maxNumericStep,
    cutKey: incCutKey(entry),
    missingTail,
    tailKey: missingTail.length ? incTailKey(entry, native) : "",
  });
}

function rollingTailTurnEnded(rawId, native, entry) {
  const pid = toPersonaId(rawId);
  const running = hasLiveWork(pid) || nativeWorking(native);
  const statesFailed = summaryReadFailure.count > 0;
  const state = running ? { status: "working" } : transcriptStateFromEvidence(stepEvidenceToTranscriptEvidence(entry.meta), native, {
    quietUnspecified: quietUnspecified(rawId, native, running, statesFailed),
  });
  if (state.status === "unknown" && !statesFailed && settledTurns.has(rawId)) return null;
  const status = resolvedSessionStatus(rawId, native, state, statesFailed, {
    maxStep: () => entry.meta.maxStep,
    settled: () => readTurnCompletion(rawId, () => turnCompletionEvidence(entry.exportedHistory, entry.meta.lastRelevant)),
    cutKey: () => incCutKey(entry),
    last: () => relevantStepEvidence(entry.meta.lastRelevant),
  });
  return { running, turnEnded: status === "done" };
}

function seedRollingTail(rawId, raw, fullCursor, mapped, exported, revisionRecord) {
  if (stopped || archived.has(rawId) || !mapped || !Array.isArray(mapped.rawItems)) return;
  let cursor = fullCursor;
  let windowBaseState = mapped.capturedState;
  let windowBaseRawItems;
  if (cursor && windowBaseState) {
    windowBaseRawItems = mapped.capturedItems ?? mapped.rawItems.slice(0, mapped.capturedItemCount);
  } else if (mapped.endState) {
    cursor = captureTranscriptCursor(raw, 0, 0);
    if (!cursor || cursor.trailingSteps.length > 0) return;
    windowBaseState = mapped.endState;
    windowBaseRawItems = mapped.rawItems;
  } else {
    return;
  }
  const winBytes = stepsWeightRange(cursor.windowSteps) + stepsWeightRange(cursor.trailingSteps);
  const fitted = fitRollingTailEntry(windowBaseRawItems, mapped.rawItems, winBytes, {
    prefixMaxSeq: 0,
    minSeq: Infinity,
    complete: true,
    prefixPagePrompts: 0,
    prefixPromptDistance: 0,
  });
  if (!fitted) return;
  const windowBaseMeta = computeStepMeta(null, raw.steps, 0, cursor.windowStartIndex, 0);
  const meta = cursor.windowStartIndex < raw.steps.length
    ? computeStepMeta(windowBaseMeta, raw.steps, cursor.windowStartIndex, raw.steps.length, 0) : windowBaseMeta;
  saveRollingTail(rawId, {
    cursor,
    verified: cursor.unverifiedAppends === 0,
    revisionRecord: revisionRecord || touchTranscriptRevision(cursor.target),
    sentMsgVersion: sentMsgVersionOf(rawId),
    windowBaseState,
    windowBaseItems: fitted.base.items,
    windowBasePrefixMaxSeq: fitted.base.prefixMaxSeq,
    windowBaseMinSeq: fitted.base.minSeq,
    windowBaseComplete: fitted.base.complete,
    windowBasePrefixPagePrompts: fitted.base.prefixPagePrompts,
    windowBasePrefixPromptDistance: fitted.base.prefixPromptDistance,
    windowBaseMeta,
    items: fitted.full.items,
    pendingReply: mapped.pendingReply ?? null,
    toSeq: mapped.toSeq,
    prefixMaxSeq: fitted.full.prefixMaxSeq,
    minSeq: fitted.full.minSeq,
    complete: fitted.full.complete,
    prefixPagePrompts: fitted.full.prefixPagePrompts,
    prefixPromptDistance: fitted.full.prefixPromptDistance,
    meta,
    branch: raw.branch || "",
    revision: raw.revision || "",
    compact: !!raw.compact,
    exportedHistory: exported.history,
    updates: raw.updates || {},
    sourceRevision: raw.updateVersion || 0,
    bytes: fitted.bytes,
  });
}

async function advanceRollingTailAsync(rawId, opts = {}) {
  const initial = rollingTails.get(rawId);
  if (stopped || archived.has(rawId) || !initial || initial.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
  return joinCoalescedFlight(rollingAdvanceFlights, rawId, opts.priority || "normal", opts.signal, async (ctrl) => {
    const entry = rollingTails.get(rawId);
    if (stopped || archived.has(rawId) || !entry || entry.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
    const stillValid = () => !stopped && !archived.has(rawId) &&
      rollingTails.get(rawId) === entry && entry.sentMsgVersion === sentMsgVersionOf(rawId) && rollingEligible(rawId);
    if (entry.revisionRecord) touchTranscriptRevision(entry.cursor.target, entry.revisionRecord);
    const bDir = brainDirOf(rawId);
    const res = await readTranscriptDeltaAsync(bDir, true, entry.cursor, {
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
    });
    if (res.kind === "fallback") {
      if (rollingTails.get(rawId) === entry) deleteRollingTail(rawId);
      return null;
    }
    if (!stillValid()) return null;
    if (res.kind === "unchanged") {
      entry.cursor = res.cursor;
      entry.verified = res.verified;
      entry.revisionRecord = touchTranscriptRevision(res.cursor.target) || entry.revisionRecord;
      rollingTails.delete(rawId);
      rollingTails.set(rawId, entry);
      return entry;
    }
    const isSteeredInput = steeredInputFor(rawId);
    const msgIdFor = clientMsgIdFor(rawId);
    const slideBy = tailWindowSlideOffset(res.cursor.windowSteps);
    const mapped = await stepsToItemsAsync(res.allWindowSteps, {
      brainDir: bDir,
      full: false,
      includeMedia: true,
      deferExternalSize: true,
      clientMsgIdFor: msgIdFor,
      ...(isSteeredInput ? { isSteeredInput } : {}),
      stepOffset: entry.cursor.windowStartIndex,
      resumeState: entry.windowBaseState,
      resumeItems: entry.windowBaseItems,
      turnEnded: false,
      ...(slideBy > 0 ? { captureStateAt: slideBy } : {}),
      captureEndState: true,
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _ctrl: ctrl,
    });
    if (!stillValid()) return null;
    const meta = computeStepMeta(entry.windowBaseMeta, res.allWindowSteps, 0, res.allWindowSteps.length, entry.cursor.windowStartIndex);
    let nextCursor = res.cursor;
    let nextBaseState = entry.windowBaseState;
    let slidRawItems = entry.windowBaseItems;
    let nextBaseMeta = entry.windowBaseMeta;
    if (slideBy > 0 && mapped.capturedState) {
      const evicted = nextCursor.windowSteps.slice(0, slideBy);
      nextBaseState = mapped.capturedState;
      slidRawItems = mapped.capturedItems ?? mapped.rawItems.slice(0, mapped.capturedItemCount);
      nextBaseMeta = computeStepMeta(nextBaseMeta, evicted, 0, evicted.length, nextCursor.windowStartIndex);
      nextCursor = {
        ...nextCursor,
        windowStartIndex: nextCursor.windowStartIndex + slideBy,
        windowBaseStepIndex: evicted[evicted.length - 1].step_index,
        windowSteps: nextCursor.windowSteps.slice(slideBy),
      };
    }
    const winBytes = stepsWeightRange(nextCursor.windowSteps) + stepsWeightRange(nextCursor.trailingSteps);
    const prevBasePrefix = {
      prefixMaxSeq: entry.windowBasePrefixMaxSeq,
      minSeq: entry.windowBaseMinSeq,
      complete: entry.windowBaseComplete,
      prefixPagePrompts: entry.windowBasePrefixPagePrompts || 0,
      prefixPromptDistance: entry.windowBasePrefixPromptDistance || 0,
    };
    const fitted = fitRollingTailEntry(slidRawItems, mapped.rawItems, winBytes, prevBasePrefix, prevBasePrefix);
    if (!fitted) {
      if (rollingTails.get(rawId) === entry) deleteRollingTail(rawId);
      return null;
    }
    const updated = {
      cursor: nextCursor,
      verified: res.verified,
      revisionRecord: touchTranscriptRevision(nextCursor.target) || entry.revisionRecord,
      sentMsgVersion: entry.sentMsgVersion,
      windowBaseState: nextBaseState,
      windowBaseItems: fitted.base.items,
      windowBasePrefixMaxSeq: fitted.base.prefixMaxSeq,
      windowBaseMinSeq: fitted.base.minSeq,
      windowBaseComplete: fitted.base.complete,
      windowBasePrefixPagePrompts: fitted.base.prefixPagePrompts,
      windowBasePrefixPromptDistance: fitted.base.prefixPromptDistance,
      windowBaseMeta: nextBaseMeta,
      items: fitted.full.items,
      pendingReply: mapped.pendingReply ?? null,
      toSeq: mapped.toSeq,
      prefixMaxSeq: fitted.full.prefixMaxSeq,
      minSeq: fitted.full.minSeq,
      complete: fitted.full.complete,
      prefixPagePrompts: fitted.full.prefixPagePrompts,
      prefixPromptDistance: fitted.full.prefixPromptDistance,
      meta,
      branch: res.branch || "",
      revision: res.revision || "",
      compact: !!res.compact,
      exportedHistory: incExportedHistory(rawId, res.compact, res.branch, res.generation),
      updates: res.updates || {},
      sourceRevision: res.updateVersion || 0,
      bytes: fitted.bytes,
    };
    saveRollingTail(rawId, updated);
    return updated;
  });
}

function seedListedIncState(rawId, raw, fullCursor, parsed, bg, exported, revisionRecord) {
  if (stopped || archived.has(rawId) || !parsed) return;
  let cursor = fullCursor;
  let windowBaseState = parsed.capturedState;
  if (!cursor || !windowBaseState) {
    if (!parsed.summaryState) return;
    cursor = captureTranscriptCursor(raw, 0, 0);
    if (!cursor || cursor.trailingSteps.length > 0) return;
    windowBaseState = parsed.summaryState;
  }
  const windowBaseMeta = computeStepMeta(null, raw.steps, 0, cursor.windowStartIndex, 0);
  const meta = cursor.windowStartIndex < raw.steps.length
    ? computeStepMeta(windowBaseMeta, raw.steps, cursor.windowStartIndex, raw.steps.length, 0) : windowBaseMeta;
  const allWindowSteps = cursor.trailingSteps.length ? [...cursor.windowSteps, ...cursor.trailingSteps] : cursor.windowSteps;
  const bytes = 4096 + stepsWeightRange(allWindowSteps) + 2 * ((parsed.lastText?.length || 0) + (parsed.turnError?.turn_error?.length || 0));
  saveListedIncState(rawId, {
    cursor,
    verified: cursor.unverifiedAppends === 0,
    revisionRecord: revisionRecord || touchTranscriptRevision(cursor.target),
    sentMsgVersion: sentMsgVersionOf(rawId),
    windowBaseState,
    windowBaseMeta,
    allWindowSteps,
    meta,
    bg: compactBg(bg),
    parsed: { toSeq: parsed.toSeq, lastText: parsed.lastText, usage: parsed.usage, compacted: parsed.compacted, plan: parsed.plan, turnError: parsed.turnError },
    branch: raw.branch || "",
    revision: raw.revision || "",
    compact: !!raw.compact,
    exportedHistory: exported.history,
    sourceRevision: raw.updateVersion || 0,
    bytes,
  });
}

async function advanceListedIncAsync(rawId, priority) {
  const initial = listedIncStates.get(rawId);
  if (stopped || archived.has(rawId) || !initial || initial.sentMsgVersion !== sentMsgVersionOf(rawId)) return null;
  if (Number.isFinite(initial.bg.nextExpiry) && Date.now() >= initial.bg.nextExpiry) {
    deleteListedIncState(rawId);
    return null;
  }
  return joinCoalescedFlight(listedAdvanceFlights, rawId, priority, undefined, async (ctrl) => {
    const entry = listedIncStates.get(rawId);
    if (stopped || archived.has(rawId) || !entry || entry.sentMsgVersion !== sentMsgVersionOf(rawId)) return null;
    const stillValid = () => !stopped && !archived.has(rawId) &&
      listedIncStates.get(rawId) === entry && entry.sentMsgVersion === sentMsgVersionOf(rawId);
    if (Number.isFinite(entry.bg.nextExpiry) && Date.now() >= entry.bg.nextExpiry) {
      deleteListedIncState(rawId);
      return null;
    }
    if (entry.revisionRecord) touchTranscriptRevision(entry.cursor.target, entry.revisionRecord);
    const res = await readTranscriptDeltaAsync(brainDirOf(rawId), true, entry.cursor, {
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
    });
    if (res.kind === "fallback") {
      if (listedIncStates.get(rawId) === entry) deleteListedIncState(rawId);
      return null;
    }
    if (!stillValid()) return null;
    if (res.kind === "unchanged") {
      entry.cursor = res.cursor;
      entry.verified = res.verified;
      entry.revisionRecord = touchTranscriptRevision(res.cursor.target) || entry.revisionRecord;
      listedIncStates.delete(rawId);
      listedIncStates.set(rawId, entry);
      return entry;
    }
    const prevWin = entry.allWindowSteps || [];
    let bgIdx = entry.windowBaseMeta?.bgIndex ?? -1;
    const bgSlots = new Set(entry.windowBaseMeta?.pendingBgSlots || []);
    for (let i = 0; i < res.allWindowSteps.length; i++) {
      const step = res.allWindowSteps[i];
      bgIdx = Number.isInteger(step?.step_index) && step.step_index >= 0 ? step.step_index : bgIdx + 1;
      const isBgSlot = bgSlots.delete(bgIdx);
      if (step !== prevWin[i] && stepMayAffectBackground(step, isBgSlot)) {
        if (listedIncStates.get(rawId) === entry) deleteListedIncState(rawId);
        return null;
      }
      if (step?.type === "PLANNER_RESPONSE" && Array.isArray(step.tool_calls)) {
        for (let off = 0; off < step.tool_calls.length; off++) {
          if (BG_PENDING_TOOL_NAMES.has(step.tool_calls[off]?.name)) bgSlots.add(bgIdx + 1 + off);
        }
      }
    }
    const isSteeredInput = steeredInputFor(rawId);
    const msgIdFor = clientMsgIdFor(rawId);
    const slideBy = tailWindowSlideOffset(res.cursor.windowSteps);
    const parsed = await stepsToItemsAsync(res.allWindowSteps, {
      full: false,
      summaryOnly: true,
      stepOffset: entry.cursor.windowStartIndex,
      summaryState: entry.windowBaseState,
      clientMsgIdFor: msgIdFor,
      ...(isSteeredInput ? { isSteeredInput } : {}),
      ...(slideBy > 0 ? { captureStateAt: slideBy } : {}),
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _ctrl: ctrl,
    });
    if (!stillValid()) return null;
    const meta = computeStepMeta(entry.windowBaseMeta, res.allWindowSteps, 0, res.allWindowSteps.length, entry.cursor.windowStartIndex);
    let nextCursor = res.cursor;
    let nextBaseState = entry.windowBaseState;
    let nextBaseMeta = entry.windowBaseMeta;
    let nextAllWindow = res.allWindowSteps;
    if (slideBy > 0 && parsed.capturedState) {
      const evicted = nextCursor.windowSteps.slice(0, slideBy);
      nextBaseState = parsed.capturedState;
      nextBaseMeta = computeStepMeta(nextBaseMeta, evicted, 0, evicted.length, nextCursor.windowStartIndex);
      nextCursor = {
        ...nextCursor,
        windowStartIndex: nextCursor.windowStartIndex + slideBy,
        windowBaseStepIndex: evicted[evicted.length - 1].step_index,
        windowSteps: nextCursor.windowSteps.slice(slideBy),
      };
      nextAllWindow = nextCursor.trailingSteps.length ? [...nextCursor.windowSteps, ...nextCursor.trailingSteps] : nextCursor.windowSteps;
    }
    const bytes = 4096 + stepsWeightRange(nextAllWindow) + 2 * ((parsed.lastText?.length || 0) + (parsed.turnError?.turn_error?.length || 0));
    const updated = {
      cursor: nextCursor,
      verified: res.verified,
      revisionRecord: touchTranscriptRevision(nextCursor.target) || entry.revisionRecord,
      sentMsgVersion: entry.sentMsgVersion,
      windowBaseState: nextBaseState,
      windowBaseMeta: nextBaseMeta,
      allWindowSteps: nextAllWindow,
      meta,
      bg: entry.bg,
      parsed: { toSeq: parsed.toSeq, lastText: parsed.lastText, usage: parsed.usage, compacted: parsed.compacted, plan: parsed.plan, turnError: parsed.turnError },
      branch: res.branch || "",
      revision: res.revision || "",
      compact: !!res.compact,
      exportedHistory: incExportedHistory(rawId, res.compact, res.branch, res.generation),
      sourceRevision: res.updateVersion || 0,
      bytes,
    };
    saveListedIncState(rawId, updated);
    return updated;
  });
}

async function readListedTranscript(rawId, pid, native, running, cacheLimit, statesFailed) {
  const bDir = brainDirOf(rawId);
  const version = transcriptVersion(bDir, true);
  const cached = listedTranscriptCache.get(rawId);
  const incExisting = listedIncStates.get(rawId);
  const revision = touchTranscriptRevision(version?.target, cached?.revision ?? incExisting?.revisionRecord);
  const settledTurn = settledTurns.get(rawId);
  const projection = listProjection(rawId, pid);
  if (version?.settled && cached?.version === version.key && sameListProjection(cached.projection, projection) &&
      !cutNeedsCheck(projection.cut, native) &&
      (settledTurn ? cached.settledTurn?.deref() === settledTurn : !cached.settledTurn) && (!settledTurn || cached.completionKey === turnCompletionKey(rawId)) &&
      (!Number.isFinite(cached.bg.nextExpiry) || Date.now() < cached.bg.nextExpiry)) {
    cached.revision = revision;
    listedTranscriptCache.delete(rawId);
    listedTranscriptCache.set(rawId, cached);
    const state = running ? { status: "working" } : transcriptStateFromEvidence(cached.stateEvidence, native, {
      quietUnspecified: quietUnspecified(rawId, native, running, statesFailed),
    });
    const status = resolvedSessionStatus(rawId, native, state, statesFailed, {
      maxStep: () => cached.maxStep,
      settled: () => cached.settledStatus || readTurnCompletion(rawId, () => cached.completion),
      cutKey: () => cached.cutKey,
      last: () => cached.last,
    });
    return {
      ...cached, state, status,
      versionMtimeMs: version.mtimeMs || 0,
      history: projectedHistory(rawId, cached.exportedHistory, [], !1) + cached.historySuffix,
    };
  }
  const coldRead = !watchedRawIds.has(rawId) && !running;
  const readPriority = coldRead ? "low" : "normal";
  const incEligible = !!(version && incExisting && projection && !projection.cut && !projection.retries &&
    !projection.notices && !projection.mode && !settledTurn &&
    (!hasCachedTranscript(version.target) || (incExisting.cursor.fileMeta === version.fileMeta &&
      incExisting.cursor.receiptVersion === version.receiptVersion && incExisting.cursor.metaStable)));
  if (incEligible) {
    const inc = await advanceListedIncAsync(rawId, readPriority);
    if (inc) {
      const stateEvidence = stepEvidenceToTranscriptEvidence(inc.meta);
      const state = running ? { status: "working" } : transcriptStateFromEvidence(stateEvidence, native, {
        quietUnspecified: quietUnspecified(rawId, native, running, statesFailed),
      });
      const cutKey = incCutKey(inc);
      const lastRel = inc.meta.lastRelevant;
      const completion = turnCompletionEvidence(inc.exportedHistory, lastRel);
      const lastEv = relevantStepEvidence(lastRel);
      const status = resolvedSessionStatus(rawId, native, state, statesFailed, {
        maxStep: () => inc.meta.maxStep,
        settled: () => readTurnCompletion(rawId, () => completion),
        cutKey: () => cutKey,
        last: () => lastEv,
      });
      const history = projectedHistory(rawId, inc.exportedHistory, [], !1);
      const lastInput = inc.meta.lastExplicitInput;
      const res = {
        bg: inc.bg,
        history,
        sourceRevision: inc.sourceRevision,
        inputKey: [inc.exportedHistory, lastInput?.step_index, lastInput?.created_at].join("|"),
        hasSteps: inc.meta.count > 0,
        subHead: inc.meta.subHead,
        orcaWorker: inc.meta.orcaWorker,
        parsed: inc.parsed,
        stateEvidence,
        state,
        status,
        synthetic: false,
        versionMtimeMs: version.mtimeMs || 0,
      };
      if (!stopped && !archived.has(rawId) && inc.verified && version.settled &&
          inc.cursor.target === version.target && inc.cursor.fileMeta === version.fileMeta &&
          inc.cursor.receiptVersion === version.receiptVersion && inc.compact !== version.sourceFull &&
          sameListProjection(rememberListProjection(projection), listProjection(rawId, pid)) && !settledTurns.get(rawId)) {
        const count = native?.step_count;
        const missingTail = Number.isInteger(count) ? missingNativeTailFromMeta(inc.meta, count) : [];
        saveListedTranscript(rawId, {
          version: version.key,
          revision: inc.revisionRecord,
          projection: rememberListProjection(projection),
          historySuffix: "",
          exportedHistory: inc.exportedHistory,
          sourceRevision: res.sourceRevision,
          bg: inc.bg,
          inputKey: res.inputKey,
          hasSteps: res.hasSteps,
          subHead: res.subHead,
          orcaWorker: res.orcaWorker,
          parsed: inc.parsed,
          stateEvidence,
          maxStep: inc.meta.maxStep,
          maxNumericStep: inc.meta.maxNumericStep,
          missingTail,
          tailKey: missingTail.length ? incTailKey(inc, native) : "",
          nativeKey: nativeHistoryKey(native),
          last: lastEv,
          cutKey,
          completion,
          settledTurn: undefined,
          settledStatus: "",
          completionKey: undefined,
        }, Math.max(MAX_LISTED_TRANSCRIPTS, cacheLimit));
      } else if (inc.revisionRecord && !stopped && !archived.has(rawId)) {
        if (cached) cached.revision = inc.revisionRecord;
        else saveListedTranscript(rawId, { revision: inc.revisionRecord }, Math.max(MAX_LISTED_TRANSCRIPTS, cacheLimit));
      }
      return res;
    }
  }
  const previousCut = version?.settled && cutNeedsCheck(projection?.cut, native) && cached?.version === version.key
    ? cached.raw?.deref() : undefined;
  const raw = previousCut || await readTranscriptAsync(bDir, true, { cold: coldRead, priority: readPriority });
  const observedRevision = touchTranscriptRevision(version?.target);
  // Preserve rewrite detection while an append still awaits full prefix verification.
  if (observedRevision && !stopped && !archived.has(rawId)) {
    if (cached) cached.revision = observedRevision;
    else saveListedTranscript(rawId, { revision: observedRevision }, Math.max(MAX_LISTED_TRANSCRIPTS, cacheLimit));
  }
  if (cutNeedsCheck(nativeCuts.get(rawId), native)) {
    reconcileNativeCut(rawId, native, raw).catch((error) => log("agy rewind history: " + error.message));
  }
  const exported = exportedTranscriptOf(rawId, raw);
  const nativeTranscript = transcriptOf(rawId, native || null, exported, raw);
  const transcript = withModeNotice(rawId, nativeTranscript);
  const canSeedInc = !stopped && !archived.has(rawId) && !transcript.synthetic && !!projection &&
    !projection.cut && !projection.retries && !projection.notices && !projection.mode && !settledTurn &&
    transcript.steps === raw.steps;
  const incCursor = canSeedInc ? captureTranscriptCursor(raw, 32, 256 * 1024) : null;
  const parsed = await summarizeTranscriptAsync(rawId, transcript, {
    priority: readPriority,
    ...(incCursor ? { captureStateAt: incCursor.windowStartIndex } : {}),
  });
  const stateEvidence = transcriptStateEvidence(nativeTranscript.steps);
  let settledMatch;
  const getSettledMatch = () => (settledMatch === undefined ? (settledMatch = matchesSettledTurn(rawId, exported)) : settledMatch);
  const { state, status } = sessionTurnState(rawId, native, exported, nativeTranscript, running, statesFailed, raw, getSettledMatch);
  const result = {
    bg: backgroundTasks(rawId, exported.steps),
    history: transcript.history,
    sourceRevision: nativeTranscript.updateVersion || 0,
    inputKey: inputKey(rawId, exported),
    hasSteps: transcript.steps.length > 0,
    subHead: isAgentIntroducedHead(raw.steps),
    orcaWorker: isOrcaWorkerHead(raw.steps),
    parsed, stateEvidence, state, status, synthetic: nativeTranscript.synthetic,
    versionMtimeMs: version?.mtimeMs || 0,
  };
  if (canSeedInc && sameListProjection(rememberListProjection(projection), listProjection(rawId, pid)) && !settledTurns.get(rawId)) {
    seedListedIncState(rawId, raw, incCursor, parsed, result.bg, exported, observedRevision);
  }
  if (!stopped && !archived.has(rawId) && verifiedTranscriptVersion(raw, version) &&
      sameListProjection(rememberListProjection(projection), listProjection(rawId, pid)) && !transcript.synthetic && settledTurns.get(rawId) === settledTurn) {
    const last = lastRelevantStep(exported.steps);
    const settledStatus = settledTurn && state.status === "unknown" && !statesFailed
      ? getSettledMatch() : "";
    const count = native?.step_count;
    const missingTail = Number.isInteger(count) ? missingNativeTail(nativeTranscript.steps, count) : [];
    const maxNumericStep = maxNumericStepIndex(raw.steps);
    saveListedTranscript(rawId, {
      version: version.key,
      revision: observedRevision,
      raw: new WeakRef(raw),
      projection: rememberListProjection(projection),
      historySuffix: transcript.history.slice(nativeTranscript.history.length),
      exportedHistory: exported.history,
      sourceRevision: result.sourceRevision,
      bg: compactBg(result.bg),
      inputKey: result.inputKey,
      hasSteps: result.hasSteps,
      subHead: result.subHead,
      orcaWorker: result.orcaWorker,
      parsed: { toSeq: parsed.toSeq, lastText: parsed.lastText, usage: parsed.usage, compacted: parsed.compacted, plan: parsed.plan, turnError: parsed.turnError },
      stateEvidence,
      maxStep: maxStepIndex(exported.steps),
      maxNumericStep,
      missingTail,
      tailKey: missingTail.length ? tailKey(exported, native) : "",
      nativeKey: nativeHistoryKey(native),
      last: relevantStepEvidence(lastRelevantStep(nativeTranscript.steps)),
      cutKey: nativeCutTranscriptKey(raw, maxNumericStep),
      completion: turnCompletionEvidence(exported.history, last),
      settledTurn: settledTurn && new WeakRef(settledTurn), settledStatus,
      completionKey: settledTurn && turnCompletionKey(rawId),
    }, Math.max(MAX_LISTED_TRANSCRIPTS, cacheLimit));
  }
  if (coldRead && (listedIncStates.has(rawId) || (version && listedTranscriptCache.get(rawId)?.version === version.key))) {
    releaseColdTranscriptCaches(bDir, HUGE_TRANSCRIPT_READ_BYTES);
  }
  return result;
}

const orphanSweepIntervalMs = boundedOption(options.orphanSweepIntervalMs, 6e5, 864e5);
let lastOrphanSweepAt = 0;
function maybeSweepOrphans(force = false) {
  if (options.orphanSweep === false) return;
  const now = Date.now();
  if (!force && (orphanSweepIntervalMs <= 0 || now - lastOrphanSweepAt < orphanSweepIntervalMs)) return;
  lastOrphanSweepAt = now;
  sweepOrphanLaunchDirs({ log, ...(options.orphanSweep && typeof options.orphanSweep === "object" ? options.orphanSweep : {}) });
  const activeIds = new Set([...assistantAcps.keys(), ...deferredStarts.keys(), ...rewinding, ...forking]);
  for (const pid of activeTurns.keys()) activeIds.add(toAgyId(pid));
  for (const pid of autonomousTurns.keys()) activeIds.add(toAgyId(pid));
  const archivedIds = new Set(archived), knownSessionIds = new Set(activeIds);
  for (const [id, st] of personaSessions) st?.closed ? archivedIds.add(id) : knownSessionIds.add(id);
  try {
    for (const ent of readdirSync(join(agyDir, "brain"), { withFileTypes: true })) {
      if (!ent.isDirectory() || ent.isSymbolicLink() || archivedIds.has(ent.name)) continue;
      const saved = personaSessions.get(ent.name) ?? personaSessionStore.read(ent.name);
      saved?.closed ? archivedIds.add(ent.name) : knownSessionIds.add(ent.name);
    }
  } catch {}
  sweepOrphanPolicies(policyRoot, {
    activeIds,
    archivedIds,
    knownSessionIds,
    ...(options.policyOrphanGraceMs !== undefined ? { orphanGraceMs: options.policyOrphanGraceMs } : {}),
    ...(options.policyOrphanMaxAgeMs !== undefined ? { maxAgeMs: options.policyOrphanMaxAgeMs } : {}),
    log,
  });
}

const summaryLagCache = new Map, summaryLagTimers = new Map, MAX_SUMMARY_LAG_RETRIES = 6;
const summaryBehindGraceMs = boundedOption(options.summaryBehindGraceMs, 2e3, 3e4);
const summaryBehindRetryMs = Math.max(10, boundedOption(options.summaryBehindRetryMs, 150, 5e3));
const summaryBehindCooldownMaxMs = Math.max(summaryBehindGraceMs, boundedOption(options.summaryBehindCooldownMaxMs, 6e4, 6e5));
const maxSummaryLagEntries = Math.max(1, boundedOption(options.maxSummaryLagEntries, 256, 1024));

function clearSummaryLagTimer(rawId) {
  const timer = summaryLagTimers.get(rawId);
  if (timer) clearTimeout(timer), summaryLagTimers.delete(rawId);
}
function clearSummaryLag(rawId) { clearSummaryLagTimer(rawId); summaryLagCache.delete(rawId); }
function clearAllSummaryLags() { for (const t of summaryLagTimers.values()) clearTimeout(t); summaryLagTimers.clear(); summaryLagCache.clear(); }
function putSummaryLag(rawId, entry) {
  summaryLagCache.delete(rawId);
  summaryLagCache.set(rawId, entry);
  while (summaryLagCache.size > maxSummaryLagEntries) {
    let victim, fallback;
    for (const [k, v] of summaryLagCache) {
      if (k === rawId) continue;
      if (!v.lagSince) {
        fallback ??= k;
        if (!watchedRawIds.has(k) && v.source !== "live" && v.source !== "native_working") { victim = k; break; }
      }
    }
    clearSummaryLag(victim ?? fallback ?? summaryLagCache.keys().next().value);
  }
}

function scheduleSummaryBehindRetry(rawId, entry) {
  if (stopped || archived.has(rawId) || summaryLagTimers.has(rawId)) return;
  const remaining = entry.lagDeadline - Date.now();
  const delayMs = entry.retries >= MAX_SUMMARY_LAG_RETRIES ? remaining : Math.min(remaining, summaryBehindRetryMs * (2 ** entry.retries));
  const timer = setTimeout(() => {
    if (summaryLagTimers.get(rawId) !== timer) return;
    summaryLagTimers.delete(rawId);
    const cur = summaryLagCache.get(rawId);
    if (stopped || archived.has(rawId) || cur !== entry || !cur.lagSince) return;
    if (Date.now() >= cur.lagDeadline) return void rt.sessionsChanged();
    let changed = false;
    try {
      const db = summaryDb(), next = db.point(rawId), nextKey = nativeHistoryKey(next);
      if (nextKey !== cur.lagNativeKey) {
        const nextStepCount = Number.isInteger(next?.step_count) ? next.step_count : undefined;
        const rewound = Number.isInteger(cur.summaryStepCount) && nextStepCount !== undefined && nextStepCount < cur.summaryStepCount;
        const stillBehindIdle = !rewound && !next?.killed && !nativeWorking(next) &&
          next?.status === "CASCADE_RUN_STATUS_IDLE" && nextStepCount !== undefined &&
          cur.lagMaxStep >= 0 && nextStepCount <= cur.lagMaxStep;
        cur.lagNativeKey = nextKey;
        if (!stillBehindIdle) {
          db.invalidate();
          changed = true;
        } else if (nextStepCount !== undefined && (!Number.isInteger(cur.summaryStepCount) || nextStepCount > cur.summaryStepCount)) {
          cur.summaryStepCount = nextStepCount;
        }
      }
    } catch {}
    cur.retries++;
    if (changed) rt.sessionsChanged();
    else scheduleSummaryBehindRetry(rawId, cur);
  }, Math.max(1, Math.min(delayMs, 2147483647)));
  timer.unref?.();
  summaryLagTimers.set(rawId, timer);
}

function reconcileSummaryBehind(rawId, pid, native, state, stateEvidence, status, statesFailed, parsed, track = true) {
  const curTokens = parsed.usage?.contextTokens > 0 ? parsed.usage.contextTokens : 0;
  if (stopped) return { status, contextTokens: curTokens };
  if (archived.has(rawId) || rewinding.has(pid) || nativeCuts.has(rawId)) {
    clearSummaryLag(rawId);
    return { status, contextTokens: curTokens };
  }
  const compacted = parsed.compacted === true, last = stateEvidence?.last;
  const lastIndex = Number.isInteger(last?.index) ? last.index : -1;
  const stepCount = Number.isInteger(native?.step_count) ? native.step_count : undefined;
  const makeEntry = (fields) => ({
    status: "unknown", source: "unknown", contextTokens: compacted ? 0 : curTokens,
    summaryStepCount: stepCount, maxStep: lastIndex, lagMaxStep: lastIndex, preLiveSource: undefined, preLiveMaxStep: -1,
    lagSince: 0, lagDeadline: 0, lagNativeKey: "", retries: 0, expiredCount: 0, lagCooldownUntil: 0, ...fields,
  });
  const resetLag = (entry, expire = false) => {
    clearSummaryLagTimer(rawId);
    if (!entry) return track && putSummaryLag(rawId, makeEntry({}));
    if (expire) {
      entry.source = "expired";
      entry.contextTokens = compacted ? 0 : curTokens;
      entry.expiredCount = (entry.expiredCount || 0) + 1;
      const cooldownMs = Math.min(summaryBehindCooldownMaxMs, summaryBehindGraceMs * (2 ** Math.min(entry.expiredCount, 6)));
      entry.lagCooldownUntil = Date.now() + cooldownMs;
    } else if (curTokens > 0) entry.contextTokens = curTokens;
    entry.lagSince = entry.lagDeadline = 0;
  };
  const existing = summaryLagCache.get(rawId);
  const rewound = !!(existing && Number.isInteger(existing.summaryStepCount) && stepCount !== undefined && stepCount < existing.summaryStepCount);
  if (status !== "unknown") {
    const source = hasLiveWork(pid) ? "live" : nativeWorking(native) ? "native_working" : state.status !== "unknown" ? "summary" : "resolved";
    const isLive = source === "live";
    if (source === "resolved" && !compacted && !rewound && curTokens === 0 && existing && existing.source !== "expired" && existing.contextTokens > 0 && summaryBehindGraceMs > 0) {
      if (statesFailed || cutChecks.has(rawId)) {
        clearSummaryLagTimer(rawId);
        if (existing.lagSince && Date.now() >= existing.lagDeadline) resetLag(existing, true);
        return { status, contextTokens: 0 };
      }
      if (state.reason === "summary_behind") {
        const now = Date.now();
        if (!existing.lagSince && existing.lagCooldownUntil > now) return { status, contextTokens: 0 };
        if (!existing.lagSince) {
          existing.lagSince = now;
          existing.lagDeadline = now + summaryBehindGraceMs;
          existing.retries = 0;
        }
        if (now < existing.lagDeadline) {
          existing.status = status;
          existing.source = "resolved";
          if (stepCount !== undefined) existing.summaryStepCount = stepCount;
          existing.maxStep = lastIndex;
          existing.lagMaxStep = lastIndex;
          existing.lagNativeKey = nativeHistoryKey(native);
          putSummaryLag(rawId, existing);
          scheduleSummaryBehindRetry(rawId, existing);
          return { status, contextTokens: existing.contextTokens };
        }
        resetLag(existing, true);
        return { status, contextTokens: 0 };
      }
    }
    clearSummaryLagTimer(rawId);
    if (!track && !existing) return { status, contextTokens: curTokens };
    const retainedTokens = !compacted && !rewound && curTokens === 0 && (isLive || source === "native_working") ? (existing?.contextTokens || 0) : curTokens;
    const progressed = isLive || source === "native_working" ||
      (source === "summary" && stepCount !== undefined && (existing?.lagMaxStep === undefined || stepCount > existing.lagMaxStep));
    putSummaryLag(rawId, makeEntry({
      status, source,
      contextTokens: compacted ? 0 : retainedTokens,
      summaryStepCount: stepCount ?? (isLive ? existing?.summaryStepCount : undefined),
      maxStep: isLive ? (existing?.maxStep ?? lastIndex) : lastIndex,
      lagMaxStep: lastIndex,
      preLiveSource: isLive ? (existing?.source === "live" ? existing.preLiveSource : existing?.source) : undefined,
      preLiveMaxStep: isLive ? (existing?.source === "live" ? existing.preLiveMaxStep : (existing?.maxStep ?? -1)) : -1,
      expiredCount: progressed ? 0 : (existing?.expiredCount || 0),
      lagCooldownUntil: progressed ? 0 : (existing?.lagCooldownUntil || 0),
    }));
    return { status, contextTokens: retainedTokens };
  }
  if (compacted && existing) existing.contextTokens = 0;
  if (statesFailed || cutChecks.has(rawId)) {
    clearSummaryLagTimer(rawId);
    if (existing?.lagSince && Date.now() >= existing.lagDeadline) resetLag(existing, true);
    else if (existing && !compacted && curTokens > 0) existing.contextTokens = curTokens;
    return { status, contextTokens: curTokens };
  }
  if (state.reason !== "summary_behind") {
    clearSummaryLag(rawId);
    return { status, contextTokens: curTokens };
  }
  if (summaryBehindGraceMs <= 0 || !existing) {
    resetLag(existing);
    return { status, contextTokens: curTokens };
  }
  if (rewound) {
    resetLag(existing, true);
    return { status, contextTokens: curTokens };
  }
  const eligible = (existing.source === "summary" || existing.source === "native_working" || existing.source === "live") &&
    (existing.source !== "live" || existing.preLiveSource === "summary" || existing.preLiveSource === "native_working" || lastIndex > existing.preLiveMaxStep);
  const canHoldStatus = eligible && (existing.source === "native_working" || last?.completed === true ||
    (existing.source === "summary" && existing.status === "idle" && last?.type === "GENERIC"));
  const canHoldTokens = eligible && !compacted && curTokens === 0 && existing.contextTokens > 0;
  if (!canHoldStatus && !canHoldTokens) {
    resetLag(existing, existing.lagSince > 0);
    return { status, contextTokens: curTokens };
  }
  const now = Date.now();
  if (!existing.lagSince && existing.lagCooldownUntil > now && existing.source !== "live" && existing.source !== "native_working") {
    return { status, contextTokens: curTokens };
  }
  if (!existing.lagSince) {
    existing.lagSince = now;
    existing.lagDeadline = now + summaryBehindGraceMs;
    existing.retries = 0;
  }
  if (now < existing.lagDeadline) {
    existing.lagMaxStep = lastIndex;
    existing.lagNativeKey = nativeHistoryKey(native);
    if (curTokens > 0) existing.contextTokens = curTokens;
    putSummaryLag(rawId, existing);
    scheduleSummaryBehindRetry(rawId, existing);
    return { status: canHoldStatus ? existing.status : status, contextTokens: curTokens > 0 ? curTokens : (canHoldTokens ? existing.contextTokens : 0) };
  }
  resetLag(existing, true);
  return { status, contextTokens: curTokens };
}

function waitBounded(p,ms){return ms<=0?Promise.resolve(!1):new Promise(r=>{let d=!1;const t=setTimeout(()=>{d||(d=!0,r(!1))},ms);t.unref?.(),p.then(()=>{d||(d=!0,clearTimeout(t),r(!0))},()=>{d||(d=!0,clearTimeout(t),r(!0))})})}const coldHistory = createColdHistoryCache();
const preparedSources = new WeakMap();
const MIN_COLD_HISTORY_BYTES = 8 * 1024 * 1024;
const pagingLeaseMinBytes = typeof options.pagingLeaseMinBytes === "number" && options.pagingLeaseMinBytes >= 0 ? options.pagingLeaseMinBytes : MAX_TRANSCRIPT_CACHE_BYTES;
const pagingLeaseMs = typeof options.pagingLeaseMs === "number" && options.pagingLeaseMs > 0 ? options.pagingLeaseMs : 15e3;
const streamTranscriptBytes = typeof options.streamTranscriptBytes === "number" && options.streamTranscriptBytes >= 0 ? options.streamTranscriptBytes : undefined;

const NAV_DECISION_TOOLS = new Set(["AskUserQuestion", "ExitPlanMode", "ask_user"]);
const NAV_SUPERVISION_TOOLS = new Set(["notify_user", "ask_user", "supervision_finish", "task_review", "ask_escalate"]);
const NAV_MCP_SERVERS = new Set(MCP_SERVER_NAMES);
const NAV_AGY_MCP_RE = new RegExp(`^mcp_(?:${MCP_SERVER_NAMES.join("|")})(?:_[0-9a-fA-F]{8,16})?_([a-z][a-z0-9_]*)$`);

function navCanonicalToolName(name) {
  if (typeof name !== "string") return "";
  if (name.startsWith("mcp_") && !name.startsWith("mcp__")) {
    const m = NAV_AGY_MCP_RE.exec(name);
    if (m) return `mcp__persona__${m[1]}`;
  }
  return name;
}

function navHighlightToolKind(toolName) {
  const canon = navCanonicalToolName(toolName);
  if (!canon) return "";
  const idx = canon.lastIndexOf("__");
  const bare = idx >= 0 ? canon.slice(idx + 2) : canon;
  const isPersonaMcp = canon.startsWith("mcp__persona__") || canon.startsWith("mcp__persona_");
  if (!canon.startsWith("mcp__")) {
    if (NAV_SUPERVISION_TOOLS.has(canon)) return canon;
  } else {
    const rest = canon.slice(5);
    const sep = rest.indexOf("__");
    if (sep > 0) {
      const srv = rest.slice(0, sep).replace(/^plugin_/, "");
      const tool = rest.slice(sep + 2);
      if (tool && NAV_MCP_SERVERS.has(srv) && NAV_SUPERVISION_TOOLS.has(tool)) return tool;
    }
  }
  if (NAV_DECISION_TOOLS.has(canon) || (isPersonaMcp && NAV_DECISION_TOOLS.has(bare))) return bare;
  return "";
}

const NAV_CLIPPED_NOTE_RE = /\n?…（已截断(?:，点开看全文)?，共 \d+ 字节）/g;
const NAV_INDEX_META_RE = /<ADDITIONAL_METADATA\b[^<>]*>[\s\S]*?(?:<\/ADDITIONAL_METADATA>|$)/gi;
const NAV_INDEX_FEEDBACK_RE = /<persona-view-errors\b[^<>]*>[\s\S]*?(?:<\/persona-view-errors>|$)/gi;
const NAV_INDEX_REMINDER_RE = /<system-reminder\b[^<>]*>[\s\S]*?(?:<\/system-reminder>|$)/gi;
const NAV_INDEX_COMMENT_RE = /<!--[\s\S]*?(?:-->|$)/g;
const NAV_INDEX_PHOTO_RE = /<attached_images>[\s\S]*?(?:<\/attached_images>|$)/gi;
const NAV_INDEX_FILE_RE = new RegExp(`<${fileTagPattern}\\b[^<>]*(?:>|$)(?:\\s*<\\/${fileTagPattern}>)?`, "gi");
const NAV_INDEX_INLINE_IMG_RE = /!\[(?:[^\]!\r\n]|!(?!\[))*\](?:\([^\r\n)]*(?:\)|$)|\[[^\]\r\n]*\])|<img\b[^<>]*(?:>|$)/gi;
const NAV_INDEX_DATA_IMG_RE = /\bdata:image\/[^\s<>'")]+/gi;
const NAV_REPLY_PLACEHOLDERS = new Set(["no response requested", "(no content)", "no content", "[no content]"]);

function safeSliceUtf16(s, maxLen) {
  if (typeof s !== "string" || s.length <= maxLen) return s;
  let end = maxLen;
  const code = s.charCodeAt(end - 1);
  if (code >= 0xD800 && code <= 0xDBFF) end--;
  return s.slice(0, end);
}

function navExtractIndexProse(raw) {
  if (typeof raw !== "string" || !raw.trim()) return "";
  let cleaned = raw;
  if (cleaned.includes("…（已截断")) cleaned = cleaned.replace(NAV_CLIPPED_NOTE_RE, "");
  if (cleaned.includes("<")) {
    const low = cleaned.toLowerCase();
    if (low.includes("<additional_metadata")) cleaned = cleaned.replace(NAV_INDEX_META_RE, "");
    if (low.includes("<persona-view-errors")) cleaned = cleaned.replace(NAV_INDEX_FEEDBACK_RE, "");
    if (low.includes("<system-reminder")) cleaned = cleaned.replace(NAV_INDEX_REMINDER_RE, "");
    if (low.includes("<attached_images>")) cleaned = cleaned.replace(NAV_INDEX_PHOTO_RE, "");
    if (low.includes("-file")) cleaned = cleaned.replace(NAV_INDEX_FILE_RE, "");
    if (cleaned.includes("<!--")) cleaned = cleaned.replace(NAV_INDEX_COMMENT_RE, "");
  }
  const lines = cleaned.split(/\r?\n/);
  const kept = [];
  let fenceChar = "";
  let fenceLen = 0;
  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trimStart();
    if (!fenceChar) {
      const m = /^(`{3,}|~{3,})/.exec(trimmed);
      if (m) {
        fenceChar = m[1][0];
        fenceLen = m[1].length;
        continue;
      }
      kept.push(lines[i]);
    } else {
      const closeRe = fenceChar === "`" ? /^`+\s*$/ : /^~+\s*$/;
      if (closeRe.test(trimmed) && trimmed.trimEnd().length >= fenceLen) {
        fenceChar = "";
        fenceLen = 0;
      }
    }
  }
  let joined = kept.join("\n");
  if (joined.includes("![") || joined.includes("<")) joined = joined.replace(NAV_INDEX_INLINE_IMG_RE, " ");
  if (joined.includes(":")) joined = joined.replace(NAV_INDEX_DATA_IMG_RE, " ");
  const prose = joined.replace(/\s+/g, " ").trim();
  if (!prose) return "";
  let end = prose.length;
  while (end > 0 && ".。!！ ".includes(prose[end - 1])) end--;
  return end <= 24 && NAV_REPLY_PLACEHOLDERS.has(prose.slice(0, end).toLowerCase()) ? "" : prose;
}

function boundNavAnswerText(raw, prose, maxLen) {
  if (raw.length <= maxLen) return raw;
  const head = safeSliceUtf16(raw, maxLen);
  return navExtractIndexProse(head) ? head : safeSliceUtf16(prose, maxLen);
}

function splitWindowItems(prefixItems, fullItems, fallbackCount) {
  if (!prefixItems.length) return fullItems;
  const lastBase = prefixItems[prefixItems.length - 1];
  if (fullItems[prefixItems.length - 1] === lastBase) {
    return fullItems.slice(prefixItems.length);
  }
  const idx = fullItems.lastIndexOf(lastBase);
  if (idx < 0) return fullItems.slice(fallbackCount);
  const prefixSet = new Set(prefixItems);
  const extra = [];
  for (let i = 0; i <= idx; i++) {
    if (!prefixSet.has(fullItems[i])) extra.push(fullItems[i]);
  }
  const tail = fullItems.slice(idx + 1);
  return extra.length ? extra.concat(tail) : tail;
}

function extractNavItems(items, priorRelevantToolUseIds = null, priorTurnAnswers = { count: 0, chars: 0, hasNarration: false }) {
  const events = [];
  const answers = [];
  const relevantToolUseIds = new Set();
  const itemSeqById = new Map();
  const toolUseById = new Map();
  let turnAnswerCount = priorTurnAnswers.count || 0;
  let turnAnswerChars = priorTurnAnswers.chars || 0;
  let lastNarrationIdx = -1;
  let bytes = 0;
  for (let i = 0; i < items.length; i++) {
    const it = items[i];
    if (!it || typeof it !== "object") continue;
    if (typeof it.id === "string" && it.id) {
      itemSeqById.set(it.id, it.seq);
      bytes += 64 + it.id.length * 2;
    }
    if (it.kind === "tool_use" && typeof it.tool_use_id === "string" && it.tool_use_id) {
      toolUseById.set(it.tool_use_id, { id: it.id, seq: it.seq });
      bytes += 80 + it.tool_use_id.length * 2;
      const hKind = navHighlightToolKind(it.tool_name);
      if (hKind) {
        relevantToolUseIds.add(it.tool_use_id);
        const compact = {
          id: it.id,
          seq: it.seq,
          role: it.role,
          kind: "tool_use",
          tool_name: it.tool_name,
          tool_use_id: it.tool_use_id,
          ...(it.wake ? { wake: true } : {}),
          ...(it.supervision_user ? { supervision_user: true } : {}),
          ...(it.fold?.supervision_user ? { fold: { supervision_user: true } } : {}),
        };
        if (hKind === "task_review" && it.tool_input && typeof it.tool_input === "object") {
          const ti = {};
          if (it.tool_input.verdict !== undefined) ti.verdict = it.tool_input.verdict;
          if (it.tool_input.user_check !== undefined) ti.user_check = it.tool_input.user_check;
          compact.tool_input = ti;
        }
        events.push(compact);
        bytes += itemWeight(compact);
      }
      continue;
    }
    if (it.kind === "tool_result" && typeof it.tool_use_id === "string" && it.tool_use_id &&
        (relevantToolUseIds.has(it.tool_use_id) || priorRelevantToolUseIds?.has(it.tool_use_id))) {
      const compact = {
        id: it.id,
        seq: it.seq,
        role: it.role,
        kind: "tool_result",
        tool_use_id: it.tool_use_id,
        ...(it.is_error ? { is_error: true } : {}),
        ...(typeof it.text === "string" ? { text: it.text } : {}),
        ...(it.wake ? { wake: true } : {}),
        ...(it.supervision_user ? { supervision_user: true } : {}),
        ...(it.fold?.supervision_user ? { fold: { supervision_user: true } } : {}),
      };
      events.push(compact);
      bytes += itemWeight(compact);
      continue;
    }
    if (it.role === "user" && (it.kind === "text" || it.kind === "image") && !it.tool_use_id) {
      turnAnswerCount = 0;
      turnAnswerChars = 0;
      lastNarrationIdx = -1;
      const compact = {
        id: it.id,
        seq: it.seq,
        role: "user",
        kind: it.kind,
        ...(it.ts ? { ts: it.ts } : {}),
        ...(typeof it.text === "string" ? { text: it.text } : {}),
        ...(it.full_size != null ? { full_size: it.full_size } : {}),
        ...(it.queued ? { queued: true } : {}),
        ...(it.wake ? { wake: true } : {}),
        ...(it.client_msg_id ? { client_msg_id: it.client_msg_id } : {}),
        ...(it.from ? { from: it.from } : {}),
        ...(it.source ? { source: it.source } : {}),
        ...(it.injected != null ? { injected: it.injected } : {}),
        ...(it.botmux ? { botmux: it.botmux } : {}),
        ...(it.supervision_user ? { supervision_user: true } : {}),
        ...(it.fold?.supervision_user ? { fold: { supervision_user: true } } : {}),
      };
      events.push(compact);
      bytes += itemWeight(compact);
      continue;
    }
    if (it.wake === true || it.supervision_user === true || it.fold?.supervision_user === true ||
        it.injected != null || it.source?.kind === "supervision") {
      if (it.wake === true) {
        turnAnswerCount = 0;
        turnAnswerChars = 0;
        lastNarrationIdx = -1;
      }
      const compact = {
        id: it.id,
        seq: it.seq,
        role: it.role,
        kind: it.kind,
        ...(typeof it.text === "string" ? { text: safeSliceUtf16(it.text, 4096) } : {}),
        ...(it.wake ? { wake: true } : {}),
        ...(it.supervision_user ? { supervision_user: true } : {}),
        ...(it.fold?.supervision_user ? { fold: { supervision_user: true } } : {}),
        ...(it.injected != null ? { injected: it.injected } : {}),
        ...(it.source ? { source: it.source } : {}),
      };
      events.push(compact);
      bytes += itemWeight(compact);
      continue;
    }
    if (it.role === "assistant" && it.kind === "text" && !it.tool_use_id && !it.from &&
        it.injected == null && !it.source && !it.supervision_user && !it.is_error &&
        typeof it.text === "string" && it.text.trim()) {
      const prose = navExtractIndexProse(it.text);
      if (!prose) continue;
      if (it.narration) {
        if (turnAnswerCount === 0) {
          const text = boundNavAnswerText(it.text, prose, 1024);
          const compact = { id: it.id, seq: it.seq, role: "assistant", kind: "text", text, narration: true };
          if (lastNarrationIdx >= 0) {
            bytes -= itemWeight(answers[lastNarrationIdx]);
            answers[lastNarrationIdx] = compact;
          } else {
            lastNarrationIdx = answers.length;
            answers.push(compact);
          }
          bytes += itemWeight(compact);
        }
      } else if (turnAnswerCount < 4 && turnAnswerChars < 4096) {
        const text = boundNavAnswerText(it.text, prose, 4096);
        const compact = { id: it.id, seq: it.seq, role: "assistant", kind: "text", text };
        answers.push(compact);
        bytes += itemWeight(compact);
        turnAnswerCount++;
        turnAnswerChars += text.length;
      }
    }
  }
  return {
    events,
    answers,
    relevantToolUseIds,
    itemSeqById,
    toolUseById,
    turnAnswers: { count: turnAnswerCount, chars: turnAnswerChars },
    bytes,
  };
}

function seedNavHighlightIndex(rawId, raw, fullCursor, mapped, exported, revisionRecord) {
  if (stopped || archived.has(rawId) || !mapped || !Array.isArray(mapped.rawItems)) return;
  let cursor = fullCursor;
  let windowBaseState = mapped.capturedState;
  let baseRawItems;
  let windowRawItems;
  if (cursor && windowBaseState) {
    baseRawItems = mapped.capturedItems ?? mapped.rawItems.slice(0, mapped.capturedItemCount);
    windowRawItems = splitWindowItems(baseRawItems, mapped.rawItems, mapped.capturedItemCount);
  } else if (mapped.endState) {
    cursor = captureTranscriptCursor(raw, 0, 0);
    if (!cursor || cursor.trailingSteps.length > 0) return;
    windowBaseState = mapped.endState;
    baseRawItems = mapped.rawItems;
    windowRawItems = [];
  } else {
    return;
  }
  const baseExt = extractNavItems(baseRawItems);
  const winExt = extractNavItems(windowRawItems, baseExt.relevantToolUseIds, baseExt.turnAnswers);
  const windowBaseMeta = computeStepMeta(null, raw.steps, 0, cursor.windowStartIndex, 0);
  const meta = cursor.windowStartIndex < raw.steps.length
    ? computeStepMeta(windowBaseMeta, raw.steps, cursor.windowStartIndex, raw.steps.length, 0) : windowBaseMeta;
  const winBytes = stepsWeightRange(cursor.windowSteps) + stepsWeightRange(cursor.trailingSteps);
  const bytes = 4096 + winBytes + baseExt.bytes + winExt.bytes;
  saveNavHighlightIndex(rawId, {
    cursor,
    verified: cursor.unverifiedAppends === 0,
    revisionRecord: revisionRecord || touchTranscriptRevision(cursor.target),
    sentMsgVersion: sentMsgVersionOf(rawId),
    windowBaseState,
    baseEvents: baseExt.events,
    baseAnswers: baseExt.answers,
    baseRelevantToolUseIds: baseExt.relevantToolUseIds,
    baseItemSeqById: baseExt.itemSeqById,
    baseToolUseById: baseExt.toolUseById,
    baseTurnAnswers: baseExt.turnAnswers,
    baseBytes: baseExt.bytes,
    windowEvents: winExt.events,
    windowAnswers: winExt.answers,
    windowItemSeqById: winExt.itemSeqById,
    windowToolUseById: winExt.toolUseById,
    windowBytes: winExt.bytes,
    windowBaseMeta,
    meta,
    toSeq: mapped.toSeq,
    branch: raw.branch || "",
    revision: raw.revision || "",
    compact: !!raw.compact,
    exportedHistory: exported.history,
    sourceRevision: raw.updateVersion || 0,
    bytes,
  });
}

async function advanceNavHighlightIndexAsync(rawId, opts = {}) {
  const initial = navHighlightIndexes.get(rawId);
  if (stopped || archived.has(rawId) || !initial || initial.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
  return joinCoalescedFlight(navAdvanceFlights, rawId, opts.priority || "high", opts.signal, async (ctrl) => {
    const entry = navHighlightIndexes.get(rawId);
    if (stopped || archived.has(rawId) || !entry || entry.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
    const stillValid = () => !stopped && !archived.has(rawId) &&
      navHighlightIndexes.get(rawId) === entry && entry.sentMsgVersion === sentMsgVersionOf(rawId) && rollingEligible(rawId);
    if (entry.revisionRecord) touchTranscriptRevision(entry.cursor.target, entry.revisionRecord);
    const bDir = brainDirOf(rawId);
    const res = await readTranscriptDeltaAsync(bDir, true, entry.cursor, {
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
    });
    if (res.kind === "fallback") {
      if (navHighlightIndexes.get(rawId) === entry) deleteNavHighlightIndex(rawId);
      return null;
    }
    if (!stillValid()) return null;
    if (res.kind === "unchanged") {
      entry.cursor = res.cursor;
      entry.verified = res.verified;
      entry.revisionRecord = touchTranscriptRevision(res.cursor.target) || entry.revisionRecord;
      navHighlightIndexes.delete(rawId);
      navHighlightIndexes.set(rawId, entry);
      return entry;
    }
    const isSteeredInput = steeredInputFor(rawId);
    const msgIdFor = clientMsgIdFor(rawId);
    const slideBy = tailWindowSlideOffset(res.cursor.windowSteps);
    const mapped = await stepsToItemsAsync(res.allWindowSteps, {
      brainDir: bDir,
      full: false,
      includeMedia: true,
      deferExternalSize: true,
      clientMsgIdFor: msgIdFor,
      ...(isSteeredInput ? { isSteeredInput } : {}),
      stepOffset: entry.cursor.windowStartIndex,
      resumeState: entry.windowBaseState,
      resumeItems: [],
      turnEnded: false,
      ...(slideBy > 0 ? { captureStateAt: slideBy } : {}),
      captureEndState: true,
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _ctrl: ctrl,
    });
    if (!stillValid()) return null;
    const meta = computeStepMeta(entry.windowBaseMeta, res.allWindowSteps, 0, res.allWindowSteps.length, entry.cursor.windowStartIndex);
    let nextCursor = res.cursor;
    let nextBaseState = entry.windowBaseState;
    let nextBaseMeta = entry.windowBaseMeta;
    let baseTurnAnswers = entry.baseTurnAnswers;
    let baseBytes = entry.baseBytes;
    let remainingItems = mapped.rawItems;
    if (slideBy > 0 && mapped.capturedState) {
      const evictedSteps = nextCursor.windowSteps.slice(0, slideBy);
      const evictedItems = mapped.capturedItems ?? mapped.rawItems.slice(0, mapped.capturedItemCount);
      remainingItems = splitWindowItems(evictedItems, mapped.rawItems, mapped.capturedItemCount);
      const evExt = extractNavItems(evictedItems, entry.baseRelevantToolUseIds, baseTurnAnswers);
      for (const ev of evExt.events) entry.baseEvents.push(ev);
      for (const ans of evExt.answers) entry.baseAnswers.push(ans);
      for (const tid of evExt.relevantToolUseIds) entry.baseRelevantToolUseIds.add(tid);
      for (const [id, seq] of evExt.itemSeqById) entry.baseItemSeqById.set(id, seq);
      for (const [tid, rec] of evExt.toolUseById) entry.baseToolUseById.set(tid, rec);
      baseTurnAnswers = evExt.turnAnswers;
      baseBytes += evExt.bytes;
      nextBaseState = mapped.capturedState;
      nextBaseMeta = computeStepMeta(nextBaseMeta, evictedSteps, 0, evictedSteps.length, nextCursor.windowStartIndex);
      nextCursor = {
        ...nextCursor,
        windowStartIndex: nextCursor.windowStartIndex + slideBy,
        windowBaseStepIndex: evictedSteps[evictedSteps.length - 1].step_index,
        windowSteps: nextCursor.windowSteps.slice(slideBy),
      };
    }
    const winExt = extractNavItems(remainingItems, entry.baseRelevantToolUseIds, baseTurnAnswers);
    const winBytes = stepsWeightRange(nextCursor.windowSteps) + stepsWeightRange(nextCursor.trailingSteps);
    const bytes = 4096 + winBytes + baseBytes + winExt.bytes;
    const updated = {
      cursor: nextCursor,
      verified: res.verified,
      revisionRecord: touchTranscriptRevision(nextCursor.target) || entry.revisionRecord,
      sentMsgVersion: entry.sentMsgVersion,
      windowBaseState: nextBaseState,
      baseEvents: entry.baseEvents,
      baseAnswers: entry.baseAnswers,
      baseRelevantToolUseIds: entry.baseRelevantToolUseIds,
      baseItemSeqById: entry.baseItemSeqById,
      baseToolUseById: entry.baseToolUseById,
      baseTurnAnswers,
      baseBytes,
      windowEvents: winExt.events,
      windowAnswers: winExt.answers,
      windowItemSeqById: winExt.itemSeqById,
      windowToolUseById: winExt.toolUseById,
      windowBytes: winExt.bytes,
      windowBaseMeta: nextBaseMeta,
      meta,
      toSeq: Math.max(entry.toSeq, mapped.toSeq),
      branch: res.branch || "",
      revision: res.revision || "",
      compact: !!res.compact,
      exportedHistory: incExportedHistory(rawId, res.compact, res.branch, res.generation),
      sourceRevision: res.updateVersion || 0,
      bytes,
    };
    saveNavHighlightIndex(rawId, updated);
    return updated;
  });
}

function buildCompactNavResponse(nav, params, history, closed) {
  const beforeSeq = typeof params?.before_seq === "number" && params.before_seq > 0 ? params.before_seq : 0;
  const metaOnly = params?.meta_only === true;
  const highlights = params?.highlights === true;
  const out = [];
  const emittedIds = new Set();
  const emittedToolUseIds = new Set();
  const includeEvent = (it) => {
    if (!it || (beforeSeq > 0 && !(it.seq < beforeSeq))) return;
    if (!highlights) {
      const isUser = it.role === "user" && (it.kind === "text" || it.kind === "image") && !it.tool_use_id;
      if (!isUser && !it.wake) return;
    }
    const copy = { ...it };
    if (it.tool_input && typeof it.tool_input === "object") copy.tool_input = { ...it.tool_input };
    if (it.fold && typeof it.fold === "object") copy.fold = { ...it.fold };
    out.push(copy);
    if (it.id) emittedIds.add(it.id);
    if (it.kind === "tool_use" && it.tool_use_id) emittedToolUseIds.add(it.tool_use_id);
  };
  for (let i = 0; i < nav.baseEvents.length; i++) includeEvent(nav.baseEvents[i]);
  for (let i = 0; i < nav.windowEvents.length; i++) includeEvent(nav.windowEvents[i]);
  if (!metaOnly) {
    const includeAns = (it) => {
      if (!it || (beforeSeq > 0 && !(it.seq < beforeSeq))) return;
      out.push({ ...it });
      if (it.id) emittedIds.add(it.id);
    };
    for (let i = 0; i < nav.baseAnswers.length; i++) includeAns(nav.baseAnswers[i]);
    for (let i = 0; i < nav.windowAnswers.length; i++) includeAns(nav.windowAnswers[i]);
  }
  if (highlights) {
    if (Array.isArray(params?.pending_tool_use_ids)) {
      for (const tid of params.pending_tool_use_ids) {
        if (typeof tid !== "string" || !tid || emittedToolUseIds.has(tid)) continue;
        const rec = nav.windowToolUseById.get(tid) ?? nav.baseToolUseById.get(tid);
        if (rec && (!(beforeSeq > 0) || rec.seq < beforeSeq)) {
          out.push({ id: rec.id, seq: rec.seq, role: "assistant", kind: "tool_use", tool_use_id: tid });
          emittedToolUseIds.add(tid);
          if (rec.id) emittedIds.add(rec.id);
        }
      }
    }
    if (Array.isArray(params?.starred_item_ids)) {
      for (const sid of params.starred_item_ids) {
        if (typeof sid !== "string" || !sid || emittedIds.has(sid)) continue;
        const seq = nav.windowItemSeqById.get(sid) ?? nav.baseItemSeqById.get(sid);
        if (typeof seq === "number" && (!(beforeSeq > 0) || seq < beforeSeq)) {
          out.push({ id: sid, seq, role: "assistant", kind: "text" });
          emittedIds.add(sid);
        }
      }
    }
  }
  out.sort((a, b) => a.seq - b.seq);
  const to_seq = beforeSeq > 0 ? (out.at(-1)?.seq ?? 0) : nav.toSeq;
  return {
    items: out,
    has_more: false,
    user_inputs_compact: true,
    to_seq,
    history,
    ...(closed ? { closed: true } : {}),
  };
}

function projectCompactNavItems(allItems, params, history, toSeq, closed) {
  const ext = extractNavItems(allItems);
  return buildCompactNavResponse({
    baseEvents: ext.events,
    baseAnswers: ext.answers,
    baseItemSeqById: ext.itemSeqById,
    baseToolUseById: ext.toolUseById,
    windowEvents: [],
    windowAnswers: [],
    windowItemSeqById: new Map(),
    windowToolUseById: new Map(),
    toSeq,
  }, params, history, closed);
}

function priorityName(prio) {
  return prio >= 3 ? "interactive" : prio === 2 ? "high" : prio === 0 ? "low" : "normal";
}

function itemsPriority(params, ctx) {
  if (ctx?.priority) return ctx.priority;
  if (params?.after_seq != null && !(params.turns > 0) && !(params.before_seq > 0) &&
      !(params.through_seq > 0) && !params.fold_work && !params.user_inputs && !params.strict_read &&
      (params.after_seq === 0 || (params.limit ?? 0) >= 200)) {
    return "low";
  }
  if (params?.user_inputs || params?.before_seq > 0 || params?.through_seq > 0 || params?.strict_read) {
    return "high";
  }
  if (params?.turns > 0 || (params?.after_seq > 0 && (params.limit ?? 0) < 200) ||
      (!(params?.before_seq > 0) && params?.after_seq == null && !(params?.through_seq > 0))) {
    return "interactive";
  }
  return "high";
}

function maybePinPaging(rawId, params, prefetchedVer) {
  if (watchedRawIds.has(rawId)) return;
  const ver = prefetchedVer !== undefined ? prefetchedVer : transcriptVersion(brainDirOf(rawId), true);
  if (!ver) return;
  const wantsPaging = params?.after_seq != null || params?.before_seq > 0 || params?.through_seq > 0;
  if (ver.size > pagingLeaseMinBytes || (wantsPaging && ver.size > HUGE_TRANSCRIPT_READ_BYTES)) {
    pinPagingBrain(brainDirOf(rawId), pagingLeaseMs);
  }
}

async function joinCoalescedFlight(map, key, priority, signal, run, parentCtrl) {
  if (signal?.aborted) throw abortErr(signal);
  const reqPrio = normalizePriority(priority);
  const effPrio = Math.max(reqPrio, parentCtrl?.prio ?? 0);
  const endHigh = effPrio >= 2 ? beginHighWork() : null;
  let flight;
  try {
    flight = map.get(key);
    if (flight) {
      if (parentCtrl?.children) parentCtrl.children.add(flight.ctrl);
      promoteWorkCtrl(flight.ctrl, effPrio);
    } else {
      const ctrl = makeWorkCtrl(effPrio, undefined, parentCtrl);
      const entry = { ctrl, waiters: 0, settled: false, promise: null };
      entry.promise = Promise.resolve().then(() => run(ctrl)).finally(() => {
        entry.settled = true;
        ctrl.cleanup?.();
        if (map.get(key) === entry) map.delete(key);
      });
      entry.promise.catch(() => {});
      map.set(key, entry);
      flight = entry;
    }
    flight.waiters++;
    if (!signal) {
      try { return await flight.promise; }
      finally { flight.waiters--; }
    }
    return await new Promise((resolve, reject) => {
      let done = false;
      const leave = (aborted) => {
        if (done) return;
        done = true;
        signal.removeEventListener("abort", onAbort);
        if (--flight.waiters === 0 && !flight.settled && aborted) {
          if (map.get(key) === flight) map.delete(key);
          flight.ctrl.abort(signal.reason);
        }
      };
      const onAbort = () => { leave(true); reject(abortErr(signal)); };
      signal.addEventListener("abort", onAbort, { once: true });
      flight.promise.then(
        val => { if (!done) { leave(false); resolve(val); } },
        err => { if (!done) { leave(false); reject(err); } },
      );
    });
  } finally {
    if (flight) parentCtrl?.children?.delete(flight.ctrl);
    endHigh?.();
  }
}

function coldHistoryContext(rawId, { allowWatched = false, minBytes = MIN_COLD_HISTORY_BYTES, native: prefetchedNative, version: prefetchedVersion } = {}) {
  const pid = toPersonaId(rawId);
  if ((!allowWatched && watchedRawIds.has(rawId)) || hasLiveWork(pid) || settledTurns.has(rawId) ||
      cutChecks.has(rawId)) return null;
  const projection = listProjection(rawId, pid);
  if (!projection || projection.cut || projection.retries || projection.notices || projection.mode) return null;
  const version = prefetchedVersion !== undefined ? prefetchedVersion : transcriptVersion(brainDirOf(rawId), true);
  if (!version?.settled || version.size < minBytes) return null;
  const native = prefetchedNative !== undefined ? prefetchedNative : nativeStateOf(rawId);
  if (nativeWorking(native) || summaryReadFailure.count > 0 ||
      isUnspecifiedSummaryStatus(native?.status) && !isSessionFilesQuiet(rawId)) return null;
  // A completed native check can add a turn-duration item without changing the file or summary.
  const verifiedSteps = noCutChecks.get(rawId)?.verifiedSteps ?? 0;
  const key = JSON.stringify([version.key, nativeHistoryKey(native), verifiedSteps, turnCompletionKey(rawId),
    projections.get(rawId)?.token || "", sentMsgVersionOf(rawId)]);
  return { version, native, key, projection };
}

function coldHistoryCanSkipNative(rawId, native, evidence) {
  const count = native?.step_count;
  if (!Number.isInteger(count)) return true;
  const cut = noCutChecks.get(rawId);
  const needsCut = count >= 0 && evidence.maxNumericStep >= count &&
    !(cut?.key === nativeCutKeyWithState(evidence.cutKey, native) && cut.cut === undefined && (!cut.retryAt || Date.now() < cut.retryAt));
  const tail = nativeTails.get(rawId);
  const needsTail = evidence.missingTail?.some((index) => !tail?.found.has(index)) &&
    !(tail?.key === evidence.tailKey && (!tail.retryAt || Date.now() < tail.retryAt));
  if (!needsCut && !needsTail) return true;
  return !nativeHistoryWorker(rawId) || externalNativeReadUnsafe(rawId, native);
}

function coldHistoryHit(rawId, key, context) {
  if (!context) return;
  const cached = coldHistory.get(key);
  touchTranscriptRevision(context.version.target, cached?.revision ?? listedTranscriptCache.get(rawId)?.revision);
  if (cached?.key === context.key && coldHistoryCanSkipNative(rawId, context.native, cached)) return cached;
}

// coldTipHit is the tip kept for an unchanged transcript of any size (coldTipPage), under the same evidence as a tail.
function coldTipHit(rawId, context) {
  if (!context) return;
  const cached = coldHistory.tip(rawId);
  touchTranscriptRevision(context.version.target, cached?.revision ?? listedTranscriptCache.get(rawId)?.revision);
  if (cached?.key === context.key && coldHistoryCanSkipNative(rawId, context.native, cached)) return cached;
}

function coldHistoryEvidence(rawId, initial, transcript) {
  if (!initial || stopped || archived.has(rawId)) return;
  // initial was taken under its caller's size floor; the same key is the same file, so no floor is needed again.
  const context = coldHistoryContext(rawId, { minBytes: 0 });
  const source = preparedSources.get(transcript);
  if (!context || context.key !== initial.key || transcript.synthetic || !source ||
      transcript.steps !== source.raw.steps || nativeHistoryKey(source.native) !== nativeHistoryKey(context.native) ||
      !verifiedTranscriptVersion(source.raw, context.version)) return;
  const count = context.native?.step_count;
  const missingTail = Number.isInteger(count) ? missingNativeTail(transcript.steps, count) : [];
  const maxNumericStep = maxNumericStepIndex(source.raw.steps);
  const evidence = {
    key: context.key,
    revision: touchTranscriptRevision(context.version.target),
    sourceRevision: transcript.updateVersion || 0,
    maxNumericStep,
    cutKey: nativeCutTranscriptKey(source.raw, maxNumericStep),
    missingTail,
    tailKey: missingTail.length ? tailKey(source.exported, context.native) : "",
  };
  if (coldHistoryCanSkipNative(rawId, context.native, evidence)) return evidence;
}

function prepareTranscript(rawId, { checkError = true, signal, priority = "normal", _parentCtrl } = {}) {
  const key = rawId + ":" + Number(checkError);
  return joinCoalescedFlight(prepareFlights, key, priority, signal, async (ctrl) => {
    const bDir = brainDirOf(rawId);
    let native = nativeStateOf(rawId);
    const savedRevision = coldHistory.get(rawId)?.revision ?? coldHistory.tip(rawId)?.revision ??
      rollingTails.get(rawId)?.revisionRecord ?? navHighlightIndexes.get(rawId)?.revisionRecord ??
      listedIncStates.get(rawId)?.revisionRecord ?? listedTranscriptCache.get(rawId)?.revision;
    if (savedRevision) touchTranscriptRevision(savedRevision.target, savedRevision);
    const readOpts = () => ({
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
      ...(streamTranscriptBytes !== undefined ? { streamThreshold: streamTranscriptBytes } : {}),
    });
    let raw = await readTranscriptAsync(bDir, true, readOpts());
    if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
    const cutFlight = maybeReconcileNativeCut(rawId, native, raw);
    if (cutFlight) {
      const remaining = Math.max(0, cutWaitMs - (Date.now() - (cutFlight._at || 0)));
      if (remaining > 0 && await waitBounded(cutFlight, remaining)) {
        if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
        native = nativeStateOf(rawId);
        raw = await readTranscriptAsync(bDir, true, readOpts());
      }
    }
    if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
    let exported = exportedTranscriptOf(rawId, raw);
    if (checkError) {
      const errFlight = readNativeError(rawId, native, exported);
      if (errFlight) {
        await errFlight;
        if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
        native = nativeStateOf(rawId);
        raw = await readTranscriptAsync(bDir, true, readOpts());
        exported = exportedTranscriptOf(rawId, raw);
      }
    }
    const transcript = withModeNotice(rawId, transcriptOf(rawId, native, exported, raw));
    preparedSources.set(transcript, { raw, native, exported });
    return transcript;
  }, _parentCtrl);
}

function resolveValidCheckpointContext(rawId, tailEntry) {
  const pid = toPersonaId(rawId);
  if (!rollingEligible(rawId, pid)) return null;
  const bDir = brainDirOf(rawId);
  const ver = transcriptVersion(bDir, true);
  if (!ver) return null;
  const cpIndex = getCheckpointIndex(ver.target);
  if (!cpIndex || !Array.isArray(cpIndex.blocks) || cpIndex.blocks.length < 2) return null;
  if (cpIndex.sentMsgVersion !== sentMsgVersionOf(rawId) || cpIndex.receiptVersion !== ver.receiptVersion) return null;
  let tailComplete = false;
  let history = "";
  let toSeq = cpIndex.toSeq;
  let metaSource = cpIndex;
  if (ver.fileMeta === cpIndex.fileMeta && ver.size === cpIndex.byteLength) {
    if (!cpIndex.metaStable && !ver.settled) return null;
    tailComplete = true;
    history = projectedHistory(rawId, cpIndex.exportedHistory, [], false);
  } else if (ver.size > cpIndex.byteLength && tailEntry &&
      tailEntry.cursor.target === ver.target &&
      tailEntry.cursor.dev === cpIndex.dev &&
      tailEntry.cursor.ino === cpIndex.ino &&
      tailEntry.cursor.fileMeta === ver.fileMeta &&
      !tailEntry.branch &&
      tailEntry.sentMsgVersion === cpIndex.sentMsgVersion) {
    tailComplete = false;
    history = projectedHistory(rawId, tailEntry.exportedHistory, [], false);
    toSeq = tailEntry.toSeq;
    metaSource = tailEntry;
  } else {
    return null;
  }
  const native = nativeStateOf(rawId);
  if (!rollingTailCanSkipNative(rawId, native, metaSource)) return null;
  const rtState = rollingTailTurnEnded(rawId, native, metaSource);
  if (!rtState) return null;
  return { bDir, ver, cpIndex, tailComplete, history, toSeq, rtState, metaSource };
}

function findBlockByMaxSeq(blocks, seq) {
  let lo = 0, hi = blocks.length - 1, ans = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (blocks[mid].maxStepSeq >= seq) { ans = mid; hi = mid - 1; }
    else lo = mid + 1;
  }
  if (ans < 0) return -1;
  while (ans < blocks.length && (blocks[ans].itemCount === 0 || blocks[ans].itemEndSeq < seq)) ans++;
  return ans < blocks.length ? ans : -1;
}

function findLastBlockBeforeSeq(blocks, seq) {
  let lo = 0, hi = blocks.length - 1, ans = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    const s = blocks[mid].itemStartSeq;
    if (s > 0 && s < seq) { ans = mid; lo = mid + 1; }
    else if (s === 0 && blocks[mid].minStepSeq < seq) { ans = mid; lo = mid + 1; }
    else hi = mid - 1;
  }
  while (ans >= 0 && blocks[ans].itemCount === 0) ans--;
  return ans;
}

function findLastBlockAtOrBeforeSeq(blocks, seq) {
  let lo = 0, hi = blocks.length - 1, ans = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    const s = blocks[mid].itemStartSeq;
    if (s > 0 && s <= seq) { ans = mid; lo = mid + 1; }
    else if (s === 0 && blocks[mid].minStepSeq <= seq) { ans = mid; lo = mid + 1; }
    else hi = mid - 1;
  }
  while (ans >= 0 && blocks[ans].itemCount === 0) ans--;
  return ans;
}

async function mapCheckpointRangeAsync(rawId, ctx, bStart, bEnd, opts) {
  const { bDir, ver, cpIndex, tailComplete, rtState } = ctx;
  const blocks = cpIndex.blocks;
  const firstBlk = blocks[bStart];
  const lastBlk = blocks[bEnd];
  const expectedCount = lastBlk.nextStepIndex - firstBlk.stepIndex;
  let sliceSteps = null;
  const cachedSteps = getCachedTranscriptSteps(ver.target, cpIndex);
  if (cachedSteps && cachedSteps.length >= lastBlk.nextStepIndex) {
    sliceSteps = cachedSteps.slice(firstBlk.stepIndex, lastBlk.nextStepIndex);
  } else {
    sliceSteps = await readCheckpointSliceAsync(ver.target, firstBlk.byteOffset, lastBlk.nextByteOffset, expectedCount, {
      signal: opts.signal,
      priority: opts.priority,
    });
    if (!sliceSteps) {
      clearCheckpointIndexes(ver.target);
      return null;
    }
  }
  const isSteeredInput = steeredInputFor(rawId);
  const mapped = await stepsToItemsAsync(sliceSteps, {
    brainDir: bDir,
    full: opts.full === true,
    includeMedia: true,
    deferExternalSize: opts.full !== true,
    clientMsgIdFor: clientMsgIdFor(rawId),
    ...(isSteeredInput ? { isSteeredInput } : {}),
    ...(opts.targetItemId ? { targetItemId: opts.targetItemId } : {}),
    stepOffset: firstBlk.stepIndex,
    resumeState: firstBlk.mapState,
    resumeItems: [],
    skipCache: true,
    turnEnded: bEnd === blocks.length - 1 && tailComplete ? rtState.turnEnded : false,
    signal: opts.signal,
    priority: opts.priority,
  });
  if (!opts.targetItemId) {
    const items = bStart > 0
      ? mapped.items.filter((it) => !(it.kind === "turn_duration" && it.seq < firstBlk.minStepSeq))
      : mapped.items.slice();
    if (lastBlk.closedPendingReply && !(bEnd === blocks.length - 1 && tailComplete) &&
        (bStart === 0 || lastBlk.closedPendingReply.seq >= firstBlk.minStepSeq)) {
      const id = `${lastBlk.closedPendingReply.line}#turn_duration`;
      if (!items.some((it) => it.id === id)) insertTurnDuration(items, lastBlk.closedPendingReply);
    }
    return items;
  }
  const found = mapped.items.find((it) => it.id === opts.targetItemId);
  if (found) return found;
  if (lastBlk.closedPendingReply && `${lastBlk.closedPendingReply.line}#turn_duration` === opts.targetItemId) {
    return finishTurnDuration({ items: [], toSeq: lastBlk.maxStepSeq }, lastBlk.closedPendingReply, true, Infinity).items[0] || null;
  }
  return null;
}

async function tryCheckpointItemsAsync(rawId, params, priority, signal, tailEntry) {
  if (!params || params.user_inputs || params.strict_read) return null;
  const hasBefore = typeof params.before_seq === "number" && params.before_seq > 0;
  const hasThrough = typeof params.through_seq === "number" && params.through_seq > 0;
  const hasAfter = params.after_seq != null;
  if (!hasBefore && !hasThrough && !hasAfter) return null;
  const ctx = resolveValidCheckpointContext(rawId, tailEntry);
  if (!ctx) return null;
  const { bDir, ver, cpIndex, tailComplete, history, toSeq } = ctx;
  // If both transcriptCache AND itemsCache already hold this session in RAM, let loadItemsSnapshot hit itemsCache with 0 CPU.
  const fullCacheKey = `${bDir}|0|1|${history}|m${sentMsgVersionOf(rawId)}`;
  if (hasCachedTranscript(ver.target) && hasCachedItems(fullCacheKey)) return null;
  const blocks = cpIndex.blocks;

  if (hasThrough) {
    const from = typeof params.from_seq === "number" ? params.from_seq : 1;
    const through = params.through_seq;
    if (!tailComplete && through > cpIndex.maxSeq) return null;
    const bStart = findBlockByMaxSeq(blocks, from);
    const bEnd = findLastBlockAtOrBeforeSeq(blocks, through);
    if (bStart < 0 || bEnd < 0 || bStart > bEnd) return page([], params, { history, toSeq });
    let bSliceEnd = bStart;
    let strictAfterStart = 0;
    while (bSliceEnd < bEnd && strictAfterStart <= 1000) {
      bSliceEnd++;
      strictAfterStart += blocks[bSliceEnd].itemCount;
    }
    if (!tailComplete && (bSliceEnd === blocks.length - 1 || blocks[bSliceEnd].hasUnclosedTailReply)) return null;
    const sliceItems = await mapCheckpointRangeAsync(rawId, ctx, bStart, bSliceEnd, { full: false, signal, priority });
    if (!sliceItems) return null;
    const out = page(sliceItems, params, { history, toSeq });
    if (bSliceEnd < bEnd && !out.more) return null;
    if (out.items.length) out.items = await hydrateExternalSizesAsync(out.items);
    return out;
  }

  if (hasAfter) {
    if (params.after_seq >= toSeq) return page([], params, { history, toSeq });
    const bStart = findBlockByMaxSeq(blocks, params.after_seq + 1);
    if (bStart < 0) return tailComplete ? page([], params, { history, toSeq }) : null;
    let bSliceEnd = bStart;
    let strictAfterStart = 0;
    while (bSliceEnd < blocks.length - 1 && strictAfterStart <= 500) {
      bSliceEnd++;
      strictAfterStart += blocks[bSliceEnd].itemCount;
    }
    if (!tailComplete && (bSliceEnd === blocks.length - 1 || blocks[bSliceEnd].hasUnclosedTailReply)) return null;
    const sliceItems = await mapCheckpointRangeAsync(rawId, ctx, bStart, bSliceEnd, { full: false, signal, priority });
    if (!sliceItems) return null;
    const out = page(sliceItems, params, { history, toSeq });
    if (bSliceEnd < blocks.length - 1 && !out.more_after) return null;
    if (out.items.length) out.items = await hydrateExternalSizesAsync(out.items);
    return out;
  }

  // hasBefore
  const beforeSeq = params.before_seq;
  if (!tailComplete && beforeSeq > cpIndex.maxSeq) return null;
  const bEnd = findLastBlockBeforeSeq(blocks, beforeSeq);
  if (bEnd < 0) {
    if (cpIndex.minSeq > 0 && beforeSeq <= cpIndex.minSeq) return { items: [], has_more: false, history, to_seq: 0 };
    return null;
  }
  if (!tailComplete && (bEnd === blocks.length - 1 || blocks[bEnd].hasUnclosedTailReply)) return null;
  const hasTurns = typeof params.turns === "number" && params.turns > 0;
  let bStart = bEnd;
  if (!hasTurns) {
    const limit = typeof params.limit === "number" && params.limit > 0 ? Math.min(params.limit, 500) : 80;
    let strictBefore = 0;
    while (bStart > 0 && strictBefore < limit + 1) {
      bStart--;
      strictBefore += blocks[bStart].itemCount;
    }
    const sliceItems = await mapCheckpointRangeAsync(rawId, ctx, bStart, bEnd, { full: false, signal, priority });
    if (!sliceItems) return null;
    const out = page(sliceItems, params, { history, toSeq });
    let hasEarlier = false;
    for (let i = 0; i < bStart; i++) if (blocks[i].itemCount > 0) { hasEarlier = true; break; }
    if (hasEarlier) out.has_more = true;
    if (out.items.length) out.items = await hydrateExternalSizesAsync(out.items);
    return out;
  }
  const want = Math.min(Math.max(1, Math.floor(params.turns)), 10);
  const maxItems = typeof params.limit === "number" && params.limit > 0 ? Math.min(Math.max(1, Math.floor(params.limit)), 2000) : 2000;
  let strictBeforeItems = 0;
  let strictBeforePrompts = 0;
  while (bStart > 0 && strictBeforeItems < maxItems && strictBeforePrompts < want) {
    bStart--;
    strictBeforeItems += blocks[bStart].itemCount;
    strictBeforePrompts += blocks[bStart].pagePromptCount;
  }
  const sliceItems = await mapCheckpointRangeAsync(rawId, ctx, bStart, bEnd, { full: false, signal, priority });
  if (!sliceItems) return null;
  const sliceBefore = sliceItems.filter((it) => it.seq < beforeSeq);
  let slicePrompts = 0;
  let hasUser = false;
  for (let i = 0; i < sliceBefore.length; i++) {
    const it = sliceBefore[i];
    if (it.role === "user" && (it.kind === "text" || it.kind === "image")) {
      hasUser = true;
      if (isTailUserBoundary(sliceBefore, i) && isPagePrompt(it)) slicePrompts++;
    }
  }
  let earlierPrompts = 0;
  let hasEarlier = false;
  for (let i = 0; i < bStart; i++) {
    if (blocks[i].itemCount > 0) hasEarlier = true;
    earlierPrompts += blocks[i].pagePromptCount;
  }
  if (bStart > 0 && slicePrompts < want && sliceBefore.length < maxItems && !(earlierPrompts === 0 && slicePrompts === 0 && hasUser)) {
    return null;
  }
  const out = page(sliceItems, params, { history, toSeq });
  if (bStart > 0 && hasEarlier) out.has_more = true;
  if (out.items.length) out.items = await hydrateExternalSizesAsync(out.items);
  return out;
}

async function tryCheckpointItemAsync(rawId, itemId, priority, signal) {
  if (typeof itemId !== "string" || !itemId) return null;
  const m = /^(\d+)(?:@|#)/.exec(itemId);
  if (!m) return null;
  const targetSeq = Number(m[1]);
  if (!(targetSeq > 0)) return null;
  const tailEntry = rollingTails.get(rawId);
  const ctx = resolveValidCheckpointContext(rawId, tailEntry);
  if (!ctx) return null;
  const { bDir, ver, cpIndex, history } = ctx;
  if (targetSeq > cpIndex.maxSeq) return null;
  const fullCacheKey = `${bDir}|0|1|${history}|m${sentMsgVersionOf(rawId)}`;
  if (hasCachedTranscript(ver.target) && hasCachedItems(fullCacheKey)) return null;
  const blocks = cpIndex.blocks;
  let lo = 0, hi = blocks.length - 1, foundBlk = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (targetSeq < blocks[mid].minStepSeq) hi = mid - 1;
    else if (targetSeq > blocks[mid].maxStepSeq) lo = mid + 1;
    else { foundBlk = mid; break; }
  }
  if (foundBlk < 0) return null;
  if (!ctx.tailComplete && (foundBlk === blocks.length - 1 || blocks[foundBlk].hasUnclosedTailReply)) return null;
  return mapCheckpointRangeAsync(rawId, ctx, foundBlk, foundBlk, {
    full: true,
    targetItemId: itemId,
    signal,
    priority,
  });
}

function loadItemsSnapshot(rawId, { full = false, includeMedia = true, cold, signal, priority = "normal" } = {}) {
  const key = [rawId, Number(full), Number(includeMedia)].join(":");
  return joinCoalescedFlight(itemsFlights, key, priority, signal, async (ctrl) => {
    const transcript = await prepareTranscript(rawId, {
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
    });
    const source = preparedSources.get(transcript);
    const canSeedTail = !full && includeMedia && !transcript.synthetic && !!source &&
      transcript.steps === source.raw.steps && rollingEligible(rawId, toPersonaId(rawId));
    const incCursor = canSeedTail ? captureTranscriptCursor(source.raw, 32, 256 * 1024) : null;
    const rawCp = canSeedTail ? getTranscriptRawCheckpoints(source.raw) : null;
    const wantCheckpoints = !!(rawCp && !getCheckpointIndex(rawCp.target));
    const mapped = await mapTranscriptItemsAsync(rawId, transcript, {
      full,
      includeMedia,
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _ctrl: ctrl,
      ...(incCursor ? { captureStateAt: incCursor.windowStartIndex } : {}),
      ...(canSeedTail ? { captureEndState: true } : {}),
      ...(wantCheckpoints ? { checkpointSteps: rawCp.blocks, checkpointEndByteOffset: rawCp.byteLength } : {}),
    });
    if (canSeedTail && rollingEligible(rawId, toPersonaId(rawId))) {
      const revRec = incCursor ? touchTranscriptRevision(incCursor.target) : undefined;
      seedRollingTail(rawId, source.raw, incCursor, mapped, source.exported, revRec);
      seedNavHighlightIndex(rawId, source.raw, incCursor, mapped, source.exported, revRec);
      if (wantCheckpoints && Array.isArray(mapped.checkpoints) && mapped.checkpoints.length >= 2) {
        const meta = computeStepMeta(null, source.raw.steps, 0, source.raw.steps.length, 0);
        saveCheckpointIndex(rawCp.target, {
          target: rawCp.target,
          brainDir: rawCp.brainDir,
          dev: rawCp.dev,
          ino: rawCp.ino,
          fileMeta: rawCp.fileMeta,
          metaStable: rawCp.metaStable,
          receiptVersion: rawCp.receiptVersion,
          byteLength: rawCp.byteLength,
          hash: rawCp.hash,
          stepCount: source.raw.steps.length,
          sentMsgVersion: sentMsgVersionOf(rawId),
          exportedHistory: source.exported.history,
          branch: source.raw.branch || "",
          revision: source.raw.revision || "",
          compact: !!source.raw.compact,
          meta,
          toSeq: mapped.toSeq,
          maxSeq: mapped.toSeq,
          minSeq: mapped.items[0]?.seq ?? 0,
          blocks: mapped.checkpoints,
        });
      }
    }
    const committedToSeq = transcript.synthetic && Number.isInteger(transcript.immutablePrefix)
      ? stepsMaxSeq(transcript.steps.slice(0, transcript.immutablePrefix)) : undefined;
    const result = { ...mapped, history: transcript.history, committedToSeq };
    const evidence = coldHistoryEvidence(rawId, cold, transcript);
    if (evidence) {
      coldHistory.saveTip(rawId, evidence, result);
      if (cold.version.size >= MIN_COLD_HISTORY_BYTES && coldHistory.get(rawId)?.key !== evidence.key) {
        coldHistory.saveTail(rawId, evidence, result);
        const saved = coldHistory.get(rawId);
        if (saved?.key === evidence.key && Array.isArray(saved.tail) && saved.tail.length) {
          const extFiles = collectTailExtFiles(result.items, saved.tail);
          if (extFiles) saved.extFiles = extFiles;
        }
      }
    }
    if (!watchedRawIds.has(rawId) && (rollingTails.has(rawId) || evidence)) {
      releaseColdTranscriptCaches(brainDirOf(rawId), HUGE_TRANSCRIPT_READ_BYTES);
    }
    return result;
  });
}

const appendPollStamps=new Map,appendPollStats={checks:0,skips:0};function appendOverlayActive(rawId,pid){return!(!liveTurnOf(pid)&&!unexportedTurns.has(rawId)&&!forkSeeds.has(rawId)&&!nativeCuts.has(rawId)&&!nativeTails.has(rawId)&&!modeNotices.has(rawId)&&!promptNotices.has(rawId)&&!promptRetries.has(rawId)&&!staleWorkingAt.has(rawId)&&!activeTurns.has(pid)&&!queuedTurns.has(pid)&&!promptTurns.has(pid)&&!autonomousTurns.has(pid)&&!rewinding.has(pid)&&!forking.has(pid)&&!cancelling.has(rawId))}function appendPollStamp(rawId,pid){const native=nativeStateOf(rawId);if(appendOverlayActive(rawId,pid)||nativeWorking(native))return null;let fileVersion;try{fileVersion=transcriptVersion(brainDirOf(rawId),!0)?.key??"missing"}catch{return null}return`${fileVersion}|${nativeHistoryKey(native)}|${turnCompletionKey(rawId)}|f${summaryReadFailure.count}|m${sentMsgVersionOf(rawId)}|r${appendRetries.has(pid)?1:0}d${dirtyLiveSeqs.get(pid)?.size??0}`}function rememberAppendPollStamp(rawId){const stamp=appendPollStamp(rawId,toPersonaId(rawId));stamp?appendPollStamps.set(rawId,stamp):appendPollStamps.delete(rawId)}function pollStampSkip(rawId,pid,o){if(!o?.poll)return!1;appendPollStats.checks++;const s=appendPollStamp(rawId,pid);return!!(s&&appendPollStamps.get(rawId)===s&&(appendPollStats.skips++,1))}function syncTranscriptAppend(rawId,options2,snapshot){if(pollStampSkip(rawId,toPersonaId(rawId),options2))return;const result=syncTranscriptAppendEval(rawId,snapshot);return rememberAppendPollStamp(rawId),result}function renderedSeqMap(steps){const out=new Map;for(let i=0;i<steps.length;i++){const step=steps[i];out.set((step?.native_step_index??step?.step_index??i)+1,(step?.step_index??i)+1)}return out}function syncAppendNeed(pid,transcript){const{steps,history,synthetic,turnEnded,active}=transcript,toSeq=stepsMaxSeq(steps),prevSeq=lastPushedSeq.get(pid)??0,sourceRevision=synthetic?lastPushedRevision.get(pid)??0:transcript.updateVersion||0;const prevVersion=lastPushedRevision.get(pid)??sourceRevision,historyChanged=lastPushedHistory.has(pid)&&lastPushedHistory.get(pid)!==history,stale=!synthetic&&(sourceRevision<prevVersion||!historyChanged&&toSeq<prevSeq),sourceAdvanced=!synthetic&&sourceRevision>prevVersion,handoffNative=projectionHandoffs.get(toAgyId(pid))||new Set,seqByNative=renderedSeqMap(steps),handoff=new Set;let missingHandoff=!1,missingUpdate=!1;for(const seq of handoffNative){const rendered=seqByNative.get(seq);rendered===void 0?missingHandoff=!0:handoff.add(rendered)}const dirty=new Set(handoff);if(synthetic)for(const seq of dirtyLiveSeqs.get(pid)||[]){const rendered=seqByNative.get(seq);rendered===void 0?missingUpdate=!0:dirty.add(rendered)}else if(sourceAdvanced)for(const[seq,version]of Object.entries(transcript.updates||{}))if(version>prevVersion){const rendered=seqByNative.get(Number(seq));rendered===void 0?missingUpdate=!0:dirty.add(rendered)}const revised=sourceAdvanced||handoffNative.size>0,rewritten=!stale&&(historyChanged||missingHandoff||missingUpdate||sourceAdvanced&&transcript.updates===void 0),hasDirty=dirty.size>0,turnEndKey=`${history}|${toSeq}`,prevTurnEnd=lastPushedTurnEnd.get(pid),maybeTurnEnd=!!(turnEnded&&toSeq>=prevSeq&&prevTurnEnd?.key!==turnEndKey);return{pid,history,synthetic,sourceRevision,revised,turnEnded,active,toSeq,prevSeq,rewritten,handoff,dirty,turnEndKey,prevTurnEnd,need:!stale&&(rewritten||revised||toSeq>prevSeq||hasDirty||maybeTurnEnd)}}async function hydrateMatchingItemsAsync(allItems,pred){const idx=[],subset=[];for(let i=0;i<allItems.length;i++){const it=allItems[i];pred(it)&&externalOutputMetaOf(it)&&(idx.push(i),subset.push(it))}if(!subset.length)return allItems;const hydrated=await hydrateExternalSizesAsync(subset);if(hydrated===subset)return allItems;const out=allItems.slice();for(let j=0;j<idx.length;j++)out[idx[j]]=hydrated[j];return out}function syncAppendEmit(rawId,s,allItems,getItems,preHydrated=!1){const{pid,history,synthetic,sourceRevision,revised,turnEnded,active,toSeq,prevSeq,rewritten:reset,handoff,dirty,turnEndKey,prevTurnEnd}=s,lazy=allItems===null,items=()=>allItems??(allItems=getItems?getItems():[]),turnEndItem=!reset&&turnEnded?items().findLast(it=>it.kind==="turn_duration"):void 0,needTurnEnd=!!(turnEndItem&&turnEndItem.id!==prevTurnEnd?.id),rewritten=reset||handoff.size>0&&!items().some(it=>it.kind!=="turn_duration"&&handoff.has(it.seq)),tipReset=rewritten,retry=appendRetries.has(pid),hydrate=list=>preHydrated?list:hydrateExternalSizesSync(list),tipItems=()=>hydrate(items().filter(it=>it.seq===toSeq)),deltaItems=tipReset?[]:hydrate(items().filter(it=>it.seq>prevSeq||!!dirty?.has(it.seq)||needTurnEnd&&it.id===turnEndItem.id));if(!rewritten&&!revised&&toSeq<=prevSeq&&deltaItems.length===0)return dirtyLiveSeqs.delete(pid),synthetic||lastPushedRevision.set(pid,sourceRevision),turnEndItem&&lastPushedTurnEnd.set(pid,{id:turnEndItem.id,key:turnEndKey}),!!active||unexportedTurns.has(rawId);const update2=!tipReset&&deltaItems.some(it=>it.seq<=prevSeq||!!dirty?.has(it.seq)||needTurnEnd&&it.id===turnEndItem.id);if(!rt.append(pid,{items:deltaItems,fromSeq:tipReset?toSeq:prevSeq,toSeq,history,...tipReset?{reset:!0}:{},...update2?{update:!0}:{}})){appendRetries.add(pid),markDirtySeq(pid,toSeq);const tip=lazy&&!getItems?[]:tipItems();if(!rewritten&&!revised||!tip.length||!rt.append(pid,{items:tip,fromSeq:prevSeq,toSeq,history,update:!0}))return!!active||unexportedTurns.has(rawId)}else if(retry){const tip=tipItems();if(tip.length&&!rt.append(pid,{items:tip,fromSeq:prevSeq,toSeq,history,update:!0}))return appendRetries.add(pid),markDirtySeq(pid,toSeq),!!active||unexportedTurns.has(rawId)}return dirtyLiveSeqs.delete(pid),appendRetries.delete(pid),synthetic||lastPushedRevision.set(pid,sourceRevision),lastPushedSeq.set(pid,toSeq),lastPushedHistory.set(pid,history),turnEndItem?lastPushedTurnEnd.set(pid,{id:turnEndItem.id,key:turnEndKey}):tipReset&&turnEnded?lastPushedTurnEnd.set(pid,{id:"",key:turnEndKey}):!turnEnded&&(rewritten||toSeq>prevSeq)&&lastPushedTurnEnd.delete(pid),projectionHandoffs.delete(rawId),(rewritten||revised||toSeq>prevSeq||needTurnEnd)&&rt.sessionsChanged(),!0}function syncTranscriptAppendEval(rawId,snapshot){const pid=toPersonaId(rawId),transcript=withModeNotice(rawId,transcriptOf(rawId,void 0,snapshot?.exported,snapshot?.raw)),s=syncAppendNeed(pid,transcript);return s.need?syncAppendEmit(rawId,s,s.rewritten&&!appendRetries.has(pid)?null:mapTranscriptItems(rawId,transcript,{full:!1,includeMedia:!0}).items,()=>mapTranscriptItems(rawId,transcript,{full:!1,includeMedia:!0}).items):!!s.active||unexportedTurns.has(rawId)}function rollingAppendNeed(rawId,pid,tailEntry,rtState){const history=projectedHistory(rawId,tailEntry.exportedHistory,[],!1),toSeq=tailEntry.toSeq,prevSeq=lastPushedSeq.get(pid)??0,sourceRevision=tailEntry.sourceRevision||0,prevVersion=lastPushedRevision.get(pid)??sourceRevision,historyChanged=lastPushedHistory.has(pid)&&lastPushedHistory.get(pid)!==history,stale=sourceRevision<prevVersion||!historyChanged&&toSeq<prevSeq,sourceAdvanced=sourceRevision>prevVersion,dirty=new Set;let dirtyInWindow=!0;if(sourceAdvanced)for(const[seq,ver]of Object.entries(tailEntry.updates||{}))if(ver>prevVersion){const n=Number(seq);!tailEntry.complete&&n<=tailEntry.prefixMaxSeq&&(dirtyInWindow=!1),dirty.add(n)}const rewritten=!stale&&(historyChanged||sourceAdvanced&&tailEntry.updates===void 0),canCover=dirtyInWindow&&(rewritten?!appendRetries.has(pid)||tailEntry.complete||toSeq>tailEntry.prefixMaxSeq:tailEntry.complete||prevSeq>=tailEntry.prefixMaxSeq),turnEndKey=`${history}|${toSeq}`,prevTurnEnd=lastPushedTurnEnd.get(pid),maybeTurnEnd=!!(rtState.turnEnded&&toSeq>=prevSeq&&prevTurnEnd?.key!==turnEndKey),need=!stale&&(rewritten||sourceAdvanced||toSeq>prevSeq||dirty.size>0||maybeTurnEnd);return{canCover,s:{pid,history,synthetic:!1,sourceRevision,revised:sourceAdvanced,turnEnded:rtState.turnEnded,active:rtState.running,toSeq,prevSeq,rewritten,handoff:new Set,dirty,turnEndKey,prevTurnEnd,need}}}async function syncTranscriptAppendAsync(rawId,options2){const pid=toPersonaId(rawId);if(pollStampSkip(rawId,pid,options2))return!1;let transcript,rawTranscript,exportedTranscript;if(liveTurnOf(pid)?.liveSteps.length)transcript=withModeNotice(rawId,transcriptOf(rawId));else{if(rollingEligible(rawId,pid)&&rollingTails.has(rawId)&&!(projectionHandoffs.get(rawId)?.size>0)){const tailEntry=await advanceRollingTailAsync(rawId,{priority:"normal"});if(stopped||archived.has(rawId)||liveTurnOf(pid)?.liveSteps.length||unexportedTurns.has(rawId))return!1;if(tailEntry&&rollingEligible(rawId,pid)&&!(projectionHandoffs.get(rawId)?.size>0)){const native=nativeStateOf(rawId);if(rollingTailCanSkipNative(rawId,native,tailEntry)){const rtState=rollingTailTurnEnded(rawId,native,tailEntry);if(rtState){const r1=rollingAppendNeed(rawId,pid,tailEntry,rtState);if(r1.canCover){const s1=r1.s;let res;if(!s1.need)res=!!s1.active||unexportedTurns.has(rawId);else if(s1.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s1,null,()=>tailEntry.items);else{const histBefore=lastPushedHistory.get(pid),rollingStillCurrent=()=>!stopped&&!archived.has(rawId)&&rollingEligible(rawId,pid)&&!(projectionHandoffs.get(rawId)?.size>0)&&tailEntry.sentMsgVersion===sentMsgVersionOf(rawId)&&(rollingTails.has(rawId)?rollingTails.get(rawId)===tailEntry:transcriptVersion(brainDirOf(rawId),!0)?.fileMeta===tailEntry.cursor.fileMeta),withTurnEnd=rtState.turnEnded&&(!tailEntry.prefixMaxSeq||!tailEntry.pendingReply||tailEntry.pendingReply.seq>tailEntry.prefixMaxSeq)?finishTurnDuration({items:tailEntry.items,toSeq:s1.toSeq},tailEntry.pendingReply,!0,tailEntry.meta.count).items:tailEntry.items;let hydrated=await hydrateMatchingItemsAsync(withTurnEnd,it=>it.seq>s1.prevSeq||s1.dirty.has(it.seq)||it.seq===s1.toSeq);if(!rollingStillCurrent())return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==s1.history)return!1;let r2=rollingAppendNeed(rawId,pid,tailEntry,rtState);if(!r2.canCover)return!1;let s2=r2.s;if(!s2.rewritten&&s2.toSeq<s2.prevSeq)return!1;if(!s2.need)res=!!s2.active||unexportedTurns.has(rawId);else if(s2.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s2,null,()=>hydrated);else{const expanded=s2.prevSeq<s1.prevSeq||[...s2.dirty].some(seq=>!s1.dirty.has(seq));if(expanded){const coveredPrevSeq=Math.min(s1.prevSeq,s2.prevSeq),coveredDirty=new Set([...s1.dirty,...s2.dirty]);hydrated=await hydrateMatchingItemsAsync(hydrated,it=>it.seq>s2.prevSeq||s2.dirty.has(it.seq)||it.seq===s2.toSeq);if(!rollingStillCurrent())return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==s1.history)return!1;if(r2=rollingAppendNeed(rawId,pid,tailEntry,rtState),!r2.canCover)return!1;if(s2=r2.s,!s2.rewritten&&s2.toSeq<s2.prevSeq)return!1;if(s2.need&&(!s2.rewritten||appendRetries.has(pid))&&(s2.prevSeq<coveredPrevSeq||[...s2.dirty].some(seq=>!coveredDirty.has(seq))))return!1}res=s2.need?s2.rewritten&&!appendRetries.has(pid)?syncAppendEmit(rawId,s2,null,()=>hydrated):syncAppendEmit(rawId,s2,hydrated,void 0,!0):!!s2.active||unexportedTurns.has(rawId)}}return rememberAppendPollStamp(rawId),res}}}}}rawTranscript=await readTranscriptAsync(brainDirOf(rawId),!0);if(stopped||archived.has(rawId))return!1;exportedTranscript=exportedTranscriptOf(rawId,rawTranscript);transcript=withModeNotice(rawId,transcriptOf(rawId,void 0,exportedTranscript,rawTranscript))}const s=syncAppendNeed(pid,transcript);let res;if(!s.need)res=!!s.active||unexportedTurns.has(rawId);else if(s.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s,null,()=>mapTranscriptItems(rawId,transcript,{full:!1,includeMedia:!0}).items);else{const canSeed=!!rawTranscript&&!transcript.synthetic&&transcript.steps===rawTranscript.steps&&rollingEligible(rawId,pid),incCursor=canSeed?captureTranscriptCursor(rawTranscript,32,256*1024):null,mapped=await mapTranscriptItemsAsync(rawId,transcript,{full:!1,includeMedia:!0,...incCursor?{captureStateAt:incCursor.windowStartIndex}:{},...canSeed?{captureEndState:!0}:{}});if(stopped||archived.has(rawId)||!transcript.synthetic&&(liveTurnOf(pid)?.liveSteps.length||unexportedTurns.has(rawId)))return!1;canSeed&&rollingEligible(rawId,pid)&&(() => { const revRec = incCursor ? touchTranscriptRevision(incCursor.target) : void 0; seedRollingTail(rawId,rawTranscript,incCursor,mapped,exportedTranscript,revRec); seedNavHighlightIndex(rawId,rawTranscript,incCursor,mapped,exportedTranscript,revRec); })();const s2=syncAppendNeed(pid,transcript);if(!s2.rewritten&&s2.toSeq<s2.prevSeq)return!1;if(!s2.need)res=!!s2.active||unexportedTurns.has(rawId);else if(s2.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s2,null,()=>mapped.items);else{const histBefore=lastPushedHistory.get(pid);let hydrated=await hydrateMatchingItemsAsync(mapped.items,it=>it.seq>s2.prevSeq||s2.dirty.has(it.seq)||it.seq===s2.toSeq);if(stopped||archived.has(rawId)||!transcript.synthetic&&(liveTurnOf(pid)?.liveSteps.length||unexportedTurns.has(rawId)))return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==transcript.history)return!1;let s3=syncAppendNeed(pid,transcript);if(!s3.rewritten&&s3.toSeq<s3.prevSeq)return!1;if(!s3.need)res=!!s3.active||unexportedTurns.has(rawId);else if(s3.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s3,null,()=>hydrated);else{const expanded=s3.prevSeq<s2.prevSeq||[...s3.dirty].some(seq=>!s2.dirty.has(seq));if(expanded){const coveredPrevSeq=Math.min(s2.prevSeq,s3.prevSeq),coveredDirty=new Set([...s2.dirty,...s3.dirty]);hydrated=await hydrateMatchingItemsAsync(hydrated,it=>it.seq>s3.prevSeq||s3.dirty.has(it.seq)||it.seq===s3.toSeq);if(stopped||archived.has(rawId)||!transcript.synthetic&&(liveTurnOf(pid)?.liveSteps.length||unexportedTurns.has(rawId)))return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==transcript.history)return!1;if(s3=syncAppendNeed(pid,transcript),!s3.rewritten&&s3.toSeq<s3.prevSeq)return!1;if(s3.need&&(!s3.rewritten||appendRetries.has(pid))&&(s3.prevSeq<coveredPrevSeq||[...s3.dirty].some(seq=>!coveredDirty.has(seq))))return!1}res=s3.need?s3.rewritten&&!appendRetries.has(pid)?syncAppendEmit(rawId,s3,null,()=>hydrated):syncAppendEmit(rawId,s3,hydrated,void 0,!0):!!s3.active||unexportedTurns.has(rawId)}}}return rememberAppendPollStamp(rawId),res}function clearWatchedPoll(pid){const entry=watchedPolls.get(pid);entry&&(entry.stopped=!0,clearWatch(entry.timer),watchedPolls.delete(pid))}function bumpWatchedPoll(pid){const entry=watchedPolls.get(pid);!entry||entry.stopped||(entry.running?entry.bumped=!0:entry.delay<=watchPollMs||(entry.delay=watchPollMs,clearWatch(entry.timer),entry.timer=scheduleWatch(entry.tick,entry.delay)))}function watchChanged(pid,watching,options2){const rawId=ownedId(pid);brainCandidateCache.delete(rawId);if(watching?!watchedRawIds.has(rawId)&&(watchedRawIds.add(rawId),protectBrainDir(brainDirOf(rawId),!0)):(watchedRawIds.delete(rawId)&&protectBrainDir(brainDirOf(rawId),!1),clearPagingBrain(brainDirOf(rawId))),watching&&liveTurnOf(pid)?.live?.syncWatch(),clearWatchedPoll(pid),!watching||options2?.transcript)return;appendPollStamps.delete(rawId);const entry={timer:void 0,delay:watchPollMs,stopped:!1,running:!1,bumped:!1,tick:void 0};entry.tick=async()=>{if(entry.stopped||stopped||watchedPolls.get(pid)!==entry||entry.running)return;entry.running=!0,entry.bumped=!1;let active=!1;try{active=hasLiveWork(pid)?!1:!!await syncTranscriptAppendAsync(rawId,{poll:!0})}finally{entry.running=!1}!entry.stopped&&!stopped&&watchedPolls.get(pid)===entry&&(entry.delay=active||entry.bumped?watchPollMs:Math.min(watchIdleMaxMs,entry.delay*2),entry.timer=scheduleWatch(entry.tick,entry.delay))},entry.timer=scheduleWatch(entry.tick,entry.delay),watchedPolls.set(pid,entry)}function parseValidMs(v){if(typeof v!="string")return 0;const s=v.trim();if(!s||/^000[01]-/.test(s))return 0;const t=Date.parse(s);return Number.isFinite(t)&&t>0?t:0}const brainCandidateCache=new Map;let lastFullBrainReconcileAt=0;const BRAIN_CANDIDATE_COLD_AGE_MS=options.brainColdAgeMs??24*60*60*1e3,BRAIN_CANDIDATE_RECONCILE_MS=options.brainReconcileMs??6e4;async function listSessions(){reportSharedPool();const{convs,cwdByConv}=readCacheMetadata(),states=readConversationStatesChecked(),statesFailed=summaryReadFailure.count>0,sumStat=statPresence(join(agyDir,"conversation_summaries.db")),brainRoot=join(agyDir,"brain"),seenIds=new Set([...Object.keys(convs),...states.keys(),...createdAt.keys()]);let dbNames;const getDbNames=()=>dbNames===void 0?dbNames=readConversationDbNames():dbNames;for(const name of fileVersions.list(brainRoot,names=>names?.filter(name=>CONVERSATION_ID.test(name))||[]))seenIds.add(name);const now=Date.now(),fullReconcile=!lastFullBrainReconcileAt||now-lastFullBrainReconcileAt>=BRAIN_CANDIDATE_RECONCILE_MS,candidates=[],recentSince=now-20*6e4;let recentActivity=!1,nativeBusy=!1;for(const rawId of seenIds){if(!CONVERSATION_ID.test(rawId)||(restorePersonaSession(rawId),archived.has(rawId)))continue;const meta=convs[rawId],summary=meta?.summary,rawNative=states.get(rawId),native=withoutStaleWorking(rawId,rawNative),pid=toPersonaId(rawId),nativeRunning=nativeWorking(native),running=hasLiveWork(pid)||nativeRunning;if(meta?.is_internal&&!summary&&!personaSessions.has(rawId)&&!rt.touched(pid)&&!rt.kept(pid)&&!running)continue;const summaryMtime=parseValidMs(summary?.UpdatedAt||meta?.last_modified_time),nativeMtime=parseValidMs(native?.last_modified_time),nativeSteps=Number.isInteger(native?.step_count)?native.step_count:-1,cachedCand=brainCandidateCache.get(rawId),cachedRefMs=cachedCand?Math.max(summaryMtime,nativeMtime,cachedCand.transcriptMtime,createdAt.get(rawId)||0):0,canReuseCand=!fullReconcile&&!!cachedCand&&!running&&!watchedRawIds.has(rawId)&&!rt.touched(pid)&&!rt.kept(pid)&&!activeTurns.has(pid)&&!autonomousTurns.has(pid)&&!unexportedTurns.has(rawId)&&!settledTurns.has(rawId)&&cachedCand.nativeMtime===nativeMtime&&cachedCand.nativeSteps===nativeSteps&&cachedCand.summaryMtime===summaryMtime&&(cachedRefMs>0&&now-cachedRefMs>=BRAIN_CANDIDATE_COLD_AGE_MS||!cachedCand.hasTranscript&&cachedCand.dirMtime>0&&now-cachedCand.dirMtime>=BRAIN_CANDIDATE_COLD_AGE_MS);let hasTranscript=!1,hasTranscriptContent=!1,transcriptMtime=0,dirMtime=0;if(canReuseCand)hasTranscript=cachedCand.hasTranscript,hasTranscriptContent=cachedCand.hasTranscriptContent,transcriptMtime=cachedCand.transcriptMtime,dirMtime=cachedCand.dirMtime||0;else{const logs=join(brainDirOf(rawId),".system_generated","logs");for(const f of["transcript_full.jsonl","transcript.jsonl"])try{const st=statSync(join(logs,f),{bigint:!0});hasTranscript=!0,hasTranscriptContent=st.size>0n,transcriptMtime=Number(st.mtimeMs);break}catch{}if(!hasTranscript)try{dirMtime=Number(statSync(brainDirOf(rawId),{bigint:!0}).mtimeMs)}catch{}brainCandidateCache.set(rawId,{hasTranscript,hasTranscriptContent,transcriptMtime,dirMtime,nativeMtime,nativeSteps,summaryMtime})}const unreadable=unreadableSessions.has(rawId)?checkUnreadable(rawId,states,statesFailed,getDbNames()):null,fallbackMs=Math.max(summaryMtime,transcriptMtime,dirMtime),unsendable=!!unreadable||!running&&!statesFailed&&sumStat===1&&!states.has(rawId)&&localDbAbsent(rawId,states,statesFailed,!0,!1,sumStat,getDbNames(),fallbackMs);if(!hasTranscriptContent&&!running&&unsendable)continue;let mtimeMs=Math.max(summaryMtime,nativeMtime,transcriptMtime);const cwd=sessionCwds.get(rawId)||workspacePathOf(native,workspacePathOf(summary,cwdByConv[rawId]||home,skipPolicyDir),skipPolicyDir);basename(cwd).startsWith("persona-check-")&&!existsSync(cwd)||(nativeBusy||=nativeRunning,recentActivity||=nativeRunning||mtimeMs>=recentSince,!(!hasTranscript&&!running&&!createdAt.has(rawId)&&!rt.touched(pid))&&!(nativeConversation(rawId,cwd)&&!rt.touched(pid)&&!rt.kept(pid)&&!hasLiveWork(pid)&&!native?.title&&summaryDb().printMode(rawId,native?.last_modified_time))&&(mtimeMs||=createdAt.get(rawId)||now,cwd&&sessionCwds.set(rawId,cwd),isNativeSubagent(rawId,native,meta)?assistants.delete(pid):isAssistantDir(cwd,home,baseEnv)&&assistants.add(pid),candidates.push({rawId,pid,meta,summary,native,cwd,mtimeMs,running,hasTranscript,unsendable})))}for(const id of brainCandidateCache.keys())seenIds.has(id)&&!archived.has(id)||brainCandidateCache.delete(id);fullReconcile&&(lastFullBrainReconcileAt=now),recentActivity&&rt.hubConnected&&!usageWindowsFresh()&&refreshUsageWindows({allowSpawn:!nativeBusy&&!turnsBusy(),allowCli:!0});const chosen=rt.recent(candidates,{days:listDays,max:maxSessions,pinned:c=>c.running||assistants.has(c.pid)||!c.hasTranscript&&personaSessions.has(c.rawId),id:c=>c.pid,updatedAt:c=>c.mtimeMs}),unknown=new Map,rows=new Array(chosen.length);for(let idx=chosen.length-1;idx>=0;idx--){const{rawId,pid,meta,summary,native,cwd,mtimeMs,running,hasTranscript,unsendable}=chosen[idx],{history,sourceRevision,inputKey:listedInputKey,hasSteps,subHead,orcaWorker,parsed,stateEvidence,state,status:resolvedStatus,synthetic:listedSynthetic,bg,versionMtimeMs}=await readListedTranscript(rawId,pid,native,running,chosen.length,statesFailed),effectiveMtimeMs=Math.max(mtimeMs,versionMtimeMs||0),cand=brainCandidateCache.get(rawId);cand&&(versionMtimeMs>0&&(!cand.hasTranscript||cand.transcriptMtime!==versionMtimeMs)?(cand.hasTranscript=!0,cand.hasTranscriptContent=hasSteps,cand.transcriptMtime=versionMtimeMs):!versionMtimeMs&&cand.hasTranscript&&(cand.hasTranscript=!1,cand.hasTranscriptContent=!1,cand.transcriptMtime=0));if(!hasSteps&&!running&&unsendable)continue;personaSessions.get(rawId)?.awaiting_first_message&&(hasSteps||native?.step_count>0)&&(deferredStarts.delete(rawId),persistPersonaSession(rawId,{awaiting_first_message:!1})),lastPushedSeq.has(pid)||lastPushedSeq.set(pid,parsed.toSeq),lastPushedHistory.has(pid)||lastPushedHistory.set(pid,history),lastPushedRevision.has(pid)||lastPushedRevision.set(pid,sourceRevision);let status=resolvedStatus;!lastPushedTurnEnd.has(pid)&&status==="done"&&!listedSynthetic&&lastPushedTurnEnd.set(pid,{id:"",key:`${history}|${parsed.toSeq}`});const personaIdentity=personaSessions.get(rawId),zeroStepNative=!hasSteps&&!statesFailed&&!native?.step_count&&(!native||isUnspecifiedSummaryStatus(native.status)||native.status==="CASCADE_RUN_STATUS_IDLE");!running&&(completedTurns.has(pid)?!hasTranscript&&(status="done"):createdAt.has(rawId)&&(personaIdentity?personaIdentity.awaiting_first_message&&zeroStepNative:!hasTranscript||zeroStepNative)&&(status="idle"));const held=reconcileSummaryBehind(rawId,pid,native,state,stateEvidence,status,statesFailed,parsed,running||watchedRawIds.has(rawId)||idx<maxSummaryLagEntries);status=held.status;const effectiveContextTokens=held.contextTokens;if(status==="unknown"){const reason=statesFailed?"read_failed":state.reason;unknown.set(reason,(unknown.get(reason)||0)+1),!statesFailed&&reason==="summary_not_idle"&&native?.status&&noteUnrecognizedSummaryStatus(native.status)}const given=sessionTitles.get(rawId)||native?.title||summary?.Title,prompted=!given&&previewTitle(summary?.Preview),title=given||prompted||(cwd?basename(cwd):displayName),modeInfo=sessionModes.get(rawId),failure=promptFailures.get(rawId);failure&&failure.input!==listedInputKey&&promptFailures.delete(rawId);const usage=parsed.usage,activeModel=sessionModels.get(rawId),recordedWindow=!activeModel||!usage?.model||activeModel.toLowerCase()===usage.model.toLowerCase()?usage?.contextWindow:0,acp=assistantAcps.get(rawId)??acpPool.forSession(rawId),contextWindow=recordedWindow||acp.loadedSessions.get(rawId)?.contextWindow||sessionWindows.get(rawId),agentIntro=isAgentIntro(native,meta,subHead)||orcaWorker,asstSubagent=!personaSessions.has(rawId)&&isAgentIntro(native,meta,subHead)&&isAssistantDir(cwd,home,baseEnv),parentRaw=asstSubagent?nativeParentId(rawId,native):"";asstSubagent&&assistants.delete(pid);const row={session_id:pid,starting:deferredStarts.has(rawId)||void 0,...personaSessions.has(rawId)?{started_by_persona:!0}:{},...nativeConversation(rawId,cwd)?{agy_native:!0,
      // Native summary status can outlive an external CLI. Report the companion's own live work independently.
      agy_acp_active:hasLiveWork(pid)||!!(acp.proc&&acp.isSessionLoaded(rawId))}:{},title,...prompted?{title_source:"prompt"}:{},cwd:cwd||home,status,compaction:activeTurns.get(pid)?.turn?.compaction,updated_at:new Date(effectiveMtimeMs).toISOString(),rev:Math.max(1,parsed.toSeq),last_text:hasTranscript||hasSteps?parsed.lastText:snippet(summary?.Preview||""),model:activeModel||usage?.model||void 0,launcher:launcherName,agent_label:displayName,...parsed.plan?{plan:parsed.plan}:{},...sessionBackground(rawId,bg,native,status),...effectiveContextTokens>0?{context_tokens:effectiveContextTokens}:{},...contextWindow>0?{context_window:contextWindow}:{},...usage?.outputTokens>0?{output_tokens:usage.outputTokens}:{},...agentIntro?{agent_introduced:!0}:{},...orcaWorker||asstSubagent?{is_subagent:!0,...parentRaw?{parent_session_id:toPersonaId(parentRaw)}:{}}:{},...!running&&(parsed.turnError||promptFailures.get(rawId)?.fields)};cwd&&(row.space_id=cwd,row.space_name=basename(cwd));const effMode=effectiveModeOf(rawId);effMode&&effMode!=="default"&&(row.permission_mode=effMode),modeInfo?.effort&&(row.effort=modeInfo.effort);const caps=sessionCapabilitiesOf(rawId,!asstSubagent&&isAssistant(rawId,void 0,cwd));unsendable?(row.capabilities={...caps||{},read:!0,send:!1},row.read_only_reason="session_unreadable"):caps&&(row.capabilities=caps);const queued=queuedTurns.get(pid);queued?.length&&(row.queued=queued.map(entry=>entry.queueText)),rows[idx]=row}const outRows=rows.filter(Boolean),kept=new Set(outRows.map(r=>toAgyId(r.session_id)));for(const id of[...listSummaryBySession.keys()])kept.has(id)||deleteListSummary(id);for(const id of[...summaryLagCache.keys()])kept.has(id)||clearSummaryLag(id);return reportUnknown(unknown),outRows}
// (#24036) Uncapped history over the whole Antigravity CLI catalog.
// listSessions is bounded by rt.recent (7 days / 80 rows) and skips Persona-closed/archived conversations; this
// scans every brain directory plus the cache/state indexes, keeps archived rows with archived:true, preserves the
// real disk/step timestamps (never replay time as now()), merges the in-memory Persona session registry by id, and
// lets the shared rt.history helper apply the since/until window, ordering and cursor paging. A failed catalog scan
// falls back to the in-memory registry and answers complete:false (aligned with pi's #24059 degradation contract).
async function listHistory(params) {
  const rowsById = new Map();
  let complete = true;
  const put = (pid, row) => {
    if (!pid) return;
    const prev = rowsById.get(pid);
    if (!prev || (row._ms || 0) >= (prev._ms || 0)) rowsById.set(pid, row);
  };
  try {
    const { convs, cwdByConv } = readCacheMetadata();
    const states = readConversationStatesChecked();
    const statesFailed = summaryReadFailure.count > 0;
    if (statesFailed) complete = false;
    const stateOf = (rawId) => (states instanceof Map ? states.get(rawId) : states?.[rawId]);
    let brainIds = [];
    try {
      brainIds = scanBrainIds(join(agyDir, "brain"));
    } catch (err) {
      log(`persona: list agy history brain scan: ${err.message}`);
      complete = false;
    }
    const ids = [...new Set([
      ...Object.keys(convs || {}),
      ...(states instanceof Map ? states.keys() : Object.keys(states || {})),
      ...createdAt.keys(),
      ...brainIds,
    ])].filter((rawId) => CONVERSATION_ID.test(rawId));
    for (const rawId of ids) {
      restorePersonaSession(rawId); // populates archived / createdAt / sessionCwds / assistants
      const meta = convs?.[rawId];
      const summary = meta?.summary;
      const native = stateOf(rawId);
      const pid = toPersonaId(rawId);
      const running = hasLiveWork(pid) || nativeWorking(withoutStaleWorking(rawId, native));
      if (meta?.is_internal && !summary && !personaSessions.has(rawId) && !rt.touched(pid) && !rt.kept(pid) && !running) continue;
      const logsDir = join(agyDir, "brain", rawId, ".system_generated", "logs");
      const activeMs = Math.max(fileMtimeMs(join(logsDir, "transcript_full.jsonl")), fileMtimeMs(join(logsDir, "transcript.jsonl")));
      const ms = Math.max(parseValidMs(summary?.UpdatedAt || meta?.last_modified_time), parseValidMs(native?.last_modified_time), historyMs(createdAt.get(rawId)), activeMs, fileMtimeMs(join(agyDir, "conversations", `${rawId}.db`)));
      const cwd = sessionCwds.get(rawId)
        || workspacePathOf(native, workspacePathOf(summary, cwdByConv?.[rawId] || home, skipPolicyDir), skipPolicyDir)
        || home;
      if (basename(cwd).startsWith("persona-check-") && !existsSync(cwd)) continue;
      if (!statesFailed && native && !native.title && nativeConversation(rawId, cwd) && !rt.touched(pid) && !rt.kept(pid) && !hasLiveWork(pid) && summaryDb().printMode(rawId, native.last_modified_time)) continue;
      const title = sessionTitles.get(rawId) || native?.title || summary?.Title || previewTitle(summary?.Preview) || (cwd ? basename(cwd) : displayName);
      const agentIntro = isAgentIntro(native, meta);
      const subagent = !personaSessions.has(rawId) && agentIntro;
      const asstDir = isAssistantDir(cwd, home, baseEnv);
      const asstSubagent = subagent && asstDir;
      const parentRaw = asstSubagent ? nativeParentId(rawId, native) : "";
      const isAssistant = !subagent && (assistants.has(pid) || asstDir);
      put(pid, {
        session_id: pid,
        title,
        cwd,
        status: "offline",
        ...(ms > 0 ? { updated_at: new Date(ms).toISOString() } : {}),
        ...(activeMs > 0 ? { active_at: new Date(activeMs).toISOString() } : {}),
        rev: Math.round(ms) || 0,
        space_id: cwd,
        space_name: basename(cwd || home),
        ...(archived.has(rawId) ? { archived: true } : {}),
        ...(isAssistant ? { assistant: true } : {}),
        ...(agentIntro ? { agent_introduced: true } : {}),
        ...(asstSubagent ? { is_subagent: true, ...(parentRaw ? { parent_session_id: toPersonaId(parentRaw) } : {}) } : {}),
        _ms: ms,
      });
    }
  } catch (err) {
    log(`persona: list agy history sessions: ${err.message}`);
    complete = false;
  }
  // Merge the in-memory Persona-driven registry (a session started moments ago may not have a scanned disk record
  // yet); disk rows win on id collision via put's newest-time rule.
  for (const [rawId, saved] of personaSessions) {
    if (!CONVERSATION_ID.test(rawId)) continue;
    const pid = toPersonaId(rawId);
    if (rowsById.has(pid)) continue;
    const ms = historyMs(saved?.created_at) || createdAt.get(rawId) || 0;
    const cwd = saved?.cwd || sessionCwds.get(rawId) || home;
    if (basename(cwd).startsWith("persona-check-") && !existsSync(cwd)) continue;
    rowsById.set(pid, {
      session_id: pid,
      title: sessionTitles.get(rawId) || (cwd ? basename(cwd) : displayName),
      cwd,
      status: "offline",
      ...(ms > 0 ? { updated_at: new Date(ms).toISOString() } : {}),
      rev: Math.round(ms),
      space_id: cwd,
      space_name: basename(cwd),
      ...(saved?.closed || archived.has(rawId) ? { archived: true } : {}),
      ...(saved?.assistant || assistants.has(pid) ? { assistant: true } : {}),
      _ms: ms,
    });
  }
  const rows = [...rowsById.values()].map(({ _ms, ...row }) => row);
  return rt.history(rows, params, { complete });
}
let unknownReport="",unknownOtherKey="",unknownBehindCount=0,unknownBehindAt=0;const unknownReportThrottleMs=boundedOption(options.unknownReportThrottleMs,6e4,36e5),seenUnknownSummaryStatuses=new Set,SUMMARY_STATUS_TOKEN_RE=/^(?:[A-Z][A-Z0-9_]{1,63}|\d{1,6})$/;function noteUnrecognizedSummaryStatus(raw){const token=SUMMARY_STATUS_TOKEN_RE.test(String(raw))?String(raw):"<other>";seenUnknownSummaryStatuses.has(token)||seenUnknownSummaryStatuses.size>=32||(seenUnknownSummaryStatuses.add(token),log(`agy unrecognized summary status: ${token}`))}function reportUnknown(unknown){const entries=[...unknown].sort(([a],[b])=>a.localeCompare(b)),report=entries.map(([reason,count])=>`${reason} ${count}`).join(", ");if(report===unknownReport)return;const behind=unknown.get("summary_behind")||0,otherKey=entries.filter(([reason])=>reason!=="summary_behind").map(([reason,count])=>`${reason} ${count}`).join(", "),now=Date.now();if(otherKey===unknownOtherKey&&behind>0&&unknownBehindCount>0&&unknownReportThrottleMs>0&&Math.abs(behind-unknownBehindCount)<Math.max(4,Math.ceil(unknownBehindCount*.5))&&now-unknownBehindAt<unknownReportThrottleMs)return;log(`agy unknown status: ${report||"none"}`),unknownReport=report,unknownOtherKey=otherKey,unknownBehindCount=behind,unknownBehindAt=behind>0?now:0}function ownedId(sessionId){const id=typeof sessionId=="string"?sessionId.trim():"",rawId=toAgyId(id);if(!id.startsWith(prefix)||!CONVERSATION_ID.test(rawId))throw new RpcError("Antigravity session not found","not_found");return restorePersonaSession(rawId),rawId}function statPresence(p){try{return statSync(p),1}catch(e){return e?.code==="ENOENT"||e?.code==="ENOTDIR"?0:-1}}let convDbCache;function readConversationDbNames(){const dir=join(agyDir,"conversations");let key,settled=!1;try{const s=statSync(dir,{bigint:!0});key=`${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}:${s.ctimeNs}`,settled=Number((s.mtimeNs>s.ctimeNs?s.mtimeNs:s.ctimeNs)/1000000n)<=Date.now()-1e3}catch(e){return convDbCache=void 0,e?.code==="ENOENT"||e?.code==="ENOTDIR"?new Set:null}if(convDbCache?.key===key)return convDbCache.names;let list;try{list=readdirSync(dir)}catch(e){return convDbCache=void 0,e?.code==="ENOENT"||e?.code==="ENOTDIR"?new Set:null}const names=new Set(list);return convDbCache=settled?{key,names}:void 0,names}function dbFileSig(rawId){try{const s=statSync(join(agyDir,"conversations",`${rawId}.db`),{bigint:!0});return`${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}`}catch{return""}}function unreadableStateOf(rawId,states,statesFailed,msg){const native=!statesFailed?states?.get(rawId):void 0;return{db:dbFileSig(rawId),sum:statesFailed?null:native?nativeHistoryKey(native):"",msg:msg||`Failed to read session ${rawId}`}}function checkUnreadable(rawId,states,statesFailed,dbNames){const prev=unreadableSessions.get(rawId);if(!prev)return null;if(!(prev.db===""&&dbNames instanceof Set&&!dbNames.has(`${rawId}.db`))){const curDb=dbFileSig(rawId);if(curDb&&curDb!==prev.db)return unreadableSessions.delete(rawId),null}if(!statesFailed){const rawNative=states?.get(rawId),curSum=rawNative?nativeHistoryKey(rawNative):"";if(prev.sum===null)prev.sum=curSum;else if(curSum&&curSum!==prev.sum)return unreadableSessions.delete(rawId),null}return prev}function localDbAbsent(rawId,states,statesFailed,requireSummaryFile,allowActiveTurn=!1,sumStat,dbNames,fallbackMs=0){const pid=toPersonaId(rawId);if((allowActiveTurn?autonomousTurns.has(pid):hasLiveWork(pid))||deferredStarts.has(rawId))return!1;const w=assistantAcps.get(rawId)??acpPool.forSession(rawId);if(w?.proc&&w.isSessionLoaded(rawId))return!1;const c=createdAt.get(rawId)||fallbackMs;if(c&&Date.now()-c<missingDbGraceMs)return!1;if(statesFailed)return!1;const sStat=sumStat!==void 0?sumStat:statPresence(join(agyDir,"conversation_summaries.db"));return sStat<0||requireSummaryFile&&sStat!==1||states.has(rawId)?!1:dbNames!==void 0?dbNames?!dbNames.has(`${rawId}.db`):!1:statPresence(join(agyDir,"conversations",`${rawId}.db`))===0}function hasCacheConversation(rawId){try{const d=JSON.parse(readFileSync(join(agyDir,"cache","conversation_metadata.json"),"utf8"));if(!d||typeof d!="object"||Array.isArray(d))return!0;const c=d.conversations;return c===void 0?!1:!c||typeof c!="object"||Array.isArray(c)||Object.prototype.hasOwnProperty.call(c,rawId)}catch(e){return e?.code!=="ENOENT"&&e?.code!=="ENOTDIR"}}function conversationExists(rawId){const pid=toPersonaId(rawId);if(hasLiveWork(pid)||createdAt.has(rawId)||unexportedTurns.has(rawId)||settledTurns.has(rawId)||rt.touched(pid)||statPresence(brainDirOf(rawId))!==0||statPresence(join(agyDir,"conversations",`${rawId}.db`))!==0||statPresence(join(agyDir,"conversation_summaries.db"))<0)return!0;const states=readConversationStates();return summaryReadFailure.count>0||states.has(rawId)||hasCacheConversation(rawId)}async function items(params, ctx = {}) {
  if (ctx?.signal?.aborted) throw abortErr(ctx.signal);
  const rawId = ownedId(params.session_id);
  if (!conversationExists(rawId)) throw new RpcError("Antigravity session not found", "not_found");
  const closed = archived.has(rawId);
  const priority = itemsPriority(params, ctx);
  if (params?.user_inputs && params?.compact_events) {
    const pid = toPersonaId(rawId);
    if (rollingEligible(rawId, pid) && navHighlightIndexes.has(rawId)) {
      const navEntry = await advanceNavHighlightIndexAsync(rawId, { signal: ctx?.signal, priority });
      if (navEntry && rollingEligible(rawId, pid)) {
        const native = nativeStateOf(rawId);
        if (rollingTailCanSkipNative(rawId, native, navEntry)) {
          const history = projectedHistory(rawId, navEntry.exportedHistory, [], false);
          return buildCompactNavResponse(navEntry, params, history, closed || archived.has(rawId));
        }
      }
    }
    const { items: allItems, toSeq, history } = await loadItemsSnapshot(rawId, {
      cold: null,
      signal: ctx?.signal,
      priority,
    });
    return projectCompactNavItems(allItems, params, history, toSeq, closed || archived.has(rawId));
  }
  // Tails are kept for large transcripts only; the tip of any unchanged transcript answers a read past its end (the
  // Hub's 30 s tail probe) without reading the file again.
  const isWatched = watchedRawIds.has(rawId);
  const lookupCold = isWatched && !coldHistory.get(rawId) && !coldHistory.tip(rawId)
    ? null
    : coldHistoryContext(rawId, { allowWatched: true, minBytes: 0 });
  const tailCold = lookupCold && lookupCold.version.size >= MIN_COLD_HISTORY_BYTES ? lookupCold : null;
  const tailHit = coldHistoryHit(rawId, rawId, tailCold);
  const tail = coldTailPage(tailHit, params) ??
    coldTipPage(coldTipHit(rawId, lookupCold), params);
  if (tail) {
    const out = tailHit?.extFiles && tail.items.length
      ? { ...tail, items: await hydrateExternalSizesAsync(tail.items, tailHit.extFiles) }
      : tail;
    return closed ? { ...out, closed: true } : out;
  }
  let advancedTail = null;
  if (rollingEligible(rawId, toPersonaId(rawId)) && rollingTails.has(rawId)) {
    const tailEntry = await advanceRollingTailAsync(rawId, { signal: ctx?.signal, priority });
    advancedTail = tailEntry;
    if (tailEntry && rollingEligible(rawId, toPersonaId(rawId))) {
      const native = nativeStateOf(rawId);
      if (rollingTailCanSkipNative(rawId, native, tailEntry)) {
        const rtState = rollingTailTurnEnded(rawId, native, tailEntry);
        if (rtState) {
          const history = projectedHistory(rawId, tailEntry.exportedHistory, [], false);
          const withTurnEnd = rtState.turnEnded && (!tailEntry.prefixMaxSeq || !tailEntry.pendingReply || tailEntry.pendingReply.seq > tailEntry.prefixMaxSeq)
            ? finishTurnDuration({ items: tailEntry.items, toSeq: tailEntry.toSeq }, tailEntry.pendingReply, true, tailEntry.meta.count).items
            : tailEntry.items;
          const rollingOut = coldTailPage({
            tail: withTurnEnd,
            complete: tailEntry.complete,
            history,
            toSeq: tailEntry.toSeq,
            minSeq: tailEntry.minSeq < Infinity ? tailEntry.minSeq : 0,
            prefixMaxSeq: tailEntry.prefixMaxSeq,
            prefixPagePrompts: tailEntry.prefixPagePrompts,
            prefixPromptDistance: tailEntry.prefixPromptDistance,
          }, params);
          if (rollingOut) {
            if (!watchedRawIds.has(rawId) && tailEntry.verified) {
              const tipCold = coldHistoryContext(rawId, { minBytes: 0, native });
              if (tipCold && coldHistory.tip(rawId)?.key !== tipCold.key &&
                  tailEntry.cursor.target === tipCold.version.target &&
                  tailEntry.cursor.fileMeta === tipCold.version.fileMeta &&
                  tailEntry.cursor.receiptVersion === tipCold.version.receiptVersion &&
                  tailEntry.compact !== tipCold.version.sourceFull &&
                  nativeHistoryKey(native) === nativeHistoryKey(tipCold.native)) {
                const count = tipCold.native?.step_count;
                const missingTail = Number.isInteger(count) ? missingNativeTailFromMeta(tailEntry.meta, count) : [];
                const evidence = {
                  key: tipCold.key,
                  revision: touchTranscriptRevision(tipCold.version.target, tailEntry.revisionRecord),
                  sourceRevision: tailEntry.sourceRevision || 0,
                  maxNumericStep: tailEntry.meta.maxNumericStep,
                  cutKey: incCutKey(tailEntry),
                  missingTail,
                  tailKey: missingTail.length ? incTailKey(tailEntry, tipCold.native) : "",
                };
                if (coldHistoryCanSkipNative(rawId, tipCold.native, evidence)) {
                  const tipItems = !tailEntry.complete && Number.isFinite(tailEntry.minSeq)
                    ? [{ seq: tailEntry.minSeq }, ...withTurnEnd]
                    : withTurnEnd;
                  coldHistory.saveTip(rawId, evidence, { items: tipItems, history, toSeq: tailEntry.toSeq });
                }
              }
            }
            const hydrated = rollingOut.items.length ? await hydrateExternalSizesAsync(rollingOut.items) : rollingOut.items;
            const out = hydrated !== rollingOut.items ? { ...rollingOut, items: hydrated } : rollingOut;
            if (closed || archived.has(rawId)) out.closed = true;
            return out;
          }
        }
      }
    }
  }
  const cpOut = await tryCheckpointItemsAsync(rawId, params, priority, ctx?.signal, advancedTail);
  if (cpOut) {
    if (closed || archived.has(rawId)) cpOut.closed = true;
    return cpOut;
  }
  maybePinPaging(rawId, params, lookupCold?.version);
  const cold = isWatched ? null : lookupCold;
  const { items: allItems, toSeq, history, committedToSeq } = await loadItemsSnapshot(rawId, {
    cold,
    signal: ctx?.signal,
    priority,
  });
  const out = page(allItems, params, { history, toSeq });
  if (out.items.length) out.items = await hydrateExternalSizesAsync(out.items);
  if (committedToSeq !== undefined && committedToSeq < toSeq &&
      !(params.before_seq > 0) && !(params.through_seq > 0)) out.committed_to_seq = committedToSeq;
  if (closed || archived.has(rawId)) out.closed = true;
  return out;
}

async function cursor(sessionId, ctx = {}) {
  if (ctx?.signal?.aborted) throw abortErr(ctx.signal);
  const rawId = ownedId(sessionId);
  const pid = toPersonaId(rawId);
  const lookupCold = coldHistoryContext(rawId, { allowWatched: true, minBytes: 0 });
  if (lookupCold) {
    const coldHit = coldHistoryHit(rawId, rawId, lookupCold) ?? coldTipHit(rawId, lookupCold);
    if (coldHit) {
      if (!lastPushedSeq.has(pid) && !lastPushedHistory.has(pid)) {
        lastPushedSeq.set(pid, coldHit.toSeq);
        lastPushedHistory.set(pid, coldHit.history);
        lastPushedRevision.set(pid, coldHit.sourceRevision || 0);
      }
      return { to_seq: coldHit.toSeq, history: coldHit.history };
    }
    const listed = listedTranscriptCache.get(rawId);
    if (listed?.version === lookupCold.version.key && listed.nativeKey === nativeHistoryKey(lookupCold.native) &&
        listed.parsed && sameListProjection(listed.projection, lookupCold.projection) &&
        !cutNeedsCheck(listed.projection?.cut, lookupCold.native) &&
        coldHistoryCanSkipNative(rawId, lookupCold.native, listed)) {
      touchTranscriptRevision(lookupCold.version.target, listed.revision);
      const to_seq = listed.parsed.toSeq;
      const history = projectedHistory(rawId, listed.exportedHistory, [], !1) + listed.historySuffix;
      if (!lastPushedSeq.has(pid) && !lastPushedHistory.has(pid)) {
        lastPushedSeq.set(pid, to_seq);
        lastPushedHistory.set(pid, history);
        lastPushedRevision.set(pid, listed.sourceRevision || 0);
      }
      return { to_seq, history };
    }
  }
  if (rollingEligible(rawId, pid) && rollingTails.has(rawId)) {
    const tailEntry = await advanceRollingTailAsync(rawId, { signal: ctx?.signal, priority: "interactive" });
    if (tailEntry && rollingEligible(rawId, pid)) {
      const native = nativeStateOf(rawId);
      if (rollingTailCanSkipNative(rawId, native, tailEntry)) {
        const to_seq = tailEntry.toSeq;
        const history = projectedHistory(rawId, tailEntry.exportedHistory, [], !1);
        if (!lastPushedSeq.has(pid) && !lastPushedHistory.has(pid)) {
          lastPushedSeq.set(pid, to_seq);
          lastPushedHistory.set(pid, history);
          lastPushedRevision.set(pid, tailEntry.sourceRevision || 0);
        }
        return { to_seq, history };
      }
    }
  }
  return joinCoalescedFlight(cursorFlights, rawId, "interactive", ctx?.signal, async (ctrl) => {
    const { steps, history, updateVersion } = await prepareTranscript(rawId, {
      signal: ctrl.signal,
      priority: "interactive",
      _parentCtrl: ctrl,
    });
    const to_seq = stepsMaxSeq(steps);
    if (!lastPushedSeq.has(pid) && !lastPushedHistory.has(pid)) {
      lastPushedSeq.set(pid, to_seq);
      lastPushedHistory.set(pid, history);
      lastPushedRevision.set(pid, updateVersion || 0);
    }
    return { to_seq, history };
  });
}

function hasExternalToolOutput(steps, item) {
  // A truncated tool result can read output.txt, which has its own lifetime.
  return item.kind === "tool_result" && steps.some((step, index) => step?.type === "GENERIC" &&
    (step.step_index ?? index) + 1 === item.seq && hasExternalOutput(step));
}

async function item(params, ctx = {}) {
  if (ctx?.signal?.aborted) throw abortErr(ctx.signal);
  const rawId = ownedId(params.session_id);
  const lookupCold = typeof params.item_id === "string" ? coldHistoryContext(rawId, { allowWatched: true }) : null;
  const detailKey = rawId + ":" + params.item_id;
  const detail = coldHistoryHit(rawId, detailKey, lookupCold);
  if (detail?.item) return detail.item;
  const priority = ctx?.priority ?? "high";
  const cpFound = await tryCheckpointItemAsync(rawId, params.item_id, priority, ctx?.signal);
  if (cpFound) return cpFound;
  maybePinPaging(rawId, undefined, lookupCold?.version);
  const transcript = await prepareTranscript(rawId, { signal: ctx?.signal, priority });
  const options = mapTranscriptItemsOpts(rawId, transcript);
  const hit = lookupCachedItem(options.cacheKey, transcript.steps, params.item_id,
    transcript.immutablePrefix, !!transcript.turnEnded);
  const found = hit || (await stepsToItemsAsync(transcript.steps, {
    ...options, full: true, targetItemId: params.item_id, signal: ctx?.signal, priority,
  })).items.find((entry) => entry.id === params.item_id);
  if (!found) throw new Error("item " + params.item_id + " not found");
  const cold = watchedRawIds.has(rawId) ? null : lookupCold;
  if (cold && !hasExternalToolOutput(transcript.steps, found)) {
    const evidence = coldHistoryEvidence(rawId, cold, transcript);
    if (evidence) coldHistory.saveItem(detailKey, evidence, found);
  }
  return found;
}

async function image(params, ctx = {}){if(ctx?.signal?.aborted)throw abortErr(ctx.signal);const rawId=ownedId(params.session_id);if(typeof params.item_id=="string"){const{steps}=await prepareTranscript(rawId,{checkError:!1,signal:ctx?.signal,priority:"interactive"}),{media}=await stepsToItemsAsync(steps,{includeMedia:!0,mediaItemId:params.item_id,signal:ctx?.signal,priority:"interactive"}),found=media&&await readMediaImage(media,brainDirOf(rawId));if(found)return found}throw new RpcError("Antigravity image not found","not_found")}const a2aTokens=new Map;async function mcpServersFor(pid,isAsst,isGuest){const guest=isGuest===!0||typeof pid=="string"&&pid.startsWith(PREFIX)&&isGuestSession(pid.slice(PREFIX.length));if (!existsSync(personadBin)) {
  if (options.verifyPersonaMcp) {
    log(JSON.stringify({event:"agy_mcp_preload",outcome:"failed",reason:"node_program_missing"}));
    throw new RpcError("Antigravity could not find the Persona node program.", "agy_mcp_unavailable", { delivered: "none", retryable: true });
  }
  return [];
}
const token=isAsst||guest?void 0:a2aTokens.has(pid)?a2aTokens.get(pid):await rt.a2aMcpToken(pid).then(t=>(t&&a2aTokens.set(pid,t),t),()=>{});return mcpServers(personadBin,pid,isAsst,token,guest,options.verifyPersonaMcp)}function busyCall(acp,fn,signal){return withAcp(acp,async()=>{await awaitWithAbort(Promise.resolve(checkCredentials()),signal),await awaitWithAbort(recycleStale(acp,1),signal);if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});return fn()},!1,signal)}async function check(params){if(!params.cwd||!params.prompt)throw new Error("Availability checks require a temporary workspace and prompt");await checkCredentials(!!params.refresh_quota);const spec=params.channel?resolveChannel(params.channel):defaultChannel,acp=acpPool.get(spec,params.cwd);let quotaRefreshed=!1,checkedModel;syncReaper();const work=busyCall(acp,async()=>{const started=Date.now(),deadline=started+(options.checkTimeoutMs??75e3),remaining=()=>Math.max(1,deadline-Date.now());return retryStaleModels(acp,async()=>{let rawId;try{await acp.ensureStarted(remaining());if(params.refresh_quota&&isNativeOAuthChannel(spec))await refreshUsageWindows({acp,allowSpawn:!0,force:!0});if(params.refresh_quota)quotaRefreshed=isNativeOAuthChannel(spec)&&!!usageWindowsSample&&!usageWindowsError&&Date.now()-Date.parse(usageWindowsSample.sampled_at)<3e4;const verdict=compat&&await Promise.race([compat.verdict(acp),delay(Math.min(remaining(),options.compatCheckWaitMs??25e3))]);if(verdict&&!verdict.ok)throw incompatibleError(verdict);const session=await acp.call("session/new",{cwd:params.cwd,mcpServers:[]},remaining());if(rawId=session.sessionId,!rawId)throw new Error("Antigravity returned no check session");archived.add(rawId);if(CONVERSATION_ID.test(rawId))try{personaSessionStore.write(rawId,{created_at:Date.now(),cwd:params.cwd,assistant:!1,deferred:!1,awaiting_first_message:!1,closed:!0})}catch{}const probe={text:""};checkTurns.set(rawId,probe),observeAvailableModes(void 0,session),session.models?.availableModels&&publishSessionModels(acp,session.models.availableModels);const model=configuredModel(params.model)||configuredModel();checkedModel=model||session.models?.currentModelId;model&&await setNativeModel(acp,rawId,model,remaining());const checkModes=session.modes?.availableModes;(!Array.isArray(checkModes)||checkModes.some(mode=>mode?.id==="default"))&&await acp.setMode(rawId,"default",remaining());const result=await acp.call("session/prompt",{sessionId:rawId,prompt:[{type:"text",text:params.prompt}]},remaining());if(result?.stopReason!=="end_turn")throw new Error(`Antigravity availability check ended with ${result?.stopReason||"no stop reason"}`);if(!probe.text.trim())throw new Error("Antigravity availability check returned no answer");return{ok:!0,agent:RUNTIME,model:model||session.models?.currentModelId,answer:probe.text.trim().slice(0,400),millis:Date.now()-started}}finally{if(rawId){checkTurns.delete(rawId),sessionModels.delete(rawId),explicitModels.delete(rawId),sessionWindows.delete(rawId),sessionModes.delete(rawId);try{await acp.cancel(rawId,"availability_check")}catch{}try{await acp.closeSession(rawId,{noSpawn:!0})}catch{}}}})}).finally(()=>cleanupAbortedSharedAcp(acp).catch(()=>{}));return params.refresh_quota?work.then(result=>({...result,quota_refreshed:quotaRefreshed}),error=>({ok:!1,agent:RUNTIME,model:checkedModel,error:redactLog(value=>value)(error?.message||String(error)),quota_refreshed:quotaRefreshed})):work}function fallbackRefusedAuto(acp,rawId){if(acp?.inbox||isInboxSession(rawId)||acp?.guest||isGuestSession(rawId)){sessionModes.set(rawId,{...readStoredMode(rawId),nativeMode:"default",mode:"default",requestedMode:"default",autoRequested:!1,autoRefused:!0,applyingAuto:!1}),persistSessionMode(rawId),rt.sessionsChanged();return Promise.resolve()}const existing=autoFallbacks.get(rawId);if(existing)return existing;const work=(async()=>{try{const target=personaModeToAgy("bypassPermissions"),res=await acp.setMode(rawId,target);sessionConfiguration(acp,rawId,res);const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedMode=target),sessionModes.set(rawId,{...readStoredMode(rawId),nativeMode:target,mode:"bypassPermissions",requestedMode:"bypassPermissions",autoRequested:!1,autoRefused:!0,applyingAuto:!1}),persistSessionMode(rawId),rememberAutoRefusalNotice(rawId)}catch(error){throw sessionModes.set(rawId,{...readStoredMode(rawId),mode:"default",requestedMode:"default",autoRequested:!1,autoRefused:!0,applyingAuto:!1}),error}finally{autoFallbacks.delete(rawId),rt.sessionsChanged()}})();return autoFallbacks.set(rawId,work),work}function pendingForkApply(rawId,model,effort){const pending=forkOptions.get(rawId);if(!pending)return{model,effort,hadFork:!1,implicitModel:!1,implicitEffort:!1};const targetModel=model||pending.model,variantDefault=targetModel?catalog.find(entry=>entry.id===targetModel)?.default_effort:void 0,rawEffort=!effort&&!model&&pending.effort&&(!targetModel||variantDefault!==pending.effort)&&(catalog.length>0||pending.explicitEffort||!targetModel||!targetModel.endsWith(`-${pending.effort}`))?pending.effort:void 0;return{model:targetModel,effort:effort||rawEffort,hadFork:!0,implicitModel:!model&&!!pending.model&&!pending.explicitModel,implicitEffort:!effort&&!!rawEffort&&!pending.explicitEffort}}function dropStoredEffort(rawId){const cur=readStoredMode(rawId);if(cur?.effort){const{effort:_drop,...rest}=cur;Object.keys(rest).length?sessionModes.set(rawId,rest):sessionModes.delete(rawId)}}function recoverForkOption(rawId,err){const fi=err?._fork;if(!fi||err.invalidSession)return"";const isModelReject=err.optionStage==="model"&&fi.implicitModel&&(err.unknownModel||typeof err.code=="number"),isEffortReject=err.optionStage==="effort"&&fi.implicitEffort&&typeof err.code=="number";if(!isModelReject&&!isEffortReject)return"";const pending=forkOptions.get(rawId);if(isModelReject)pending?.explicitEffort&&pending.effort?forkOptions.set(rawId,{effort:pending.effort,explicitEffort:!0}):(forkOptions.delete(rawId),dropStoredEffort(rawId)),sessionModels.get(rawId)===fi.model&&sessionModels.delete(rawId),explicitModels.get(rawId)===fi.model&&(explicitModels.delete(rawId),writePrivate(brainDirOf(rawId),SESSION_MODEL,""));else{forkOptions.delete(rawId);const activeDefault=catalog.find(entry=>entry.id===sessionModels.get(rawId))?.default_effort;activeDefault?sessionModes.set(rawId,{...readStoredMode(rawId),effort:activeDefault}):dropStoredEffort(rawId)}return log(`agy fork inherited ${err.optionStage} rejected for ${rawId}: ${err.message}; falling back`),err.optionStage}function catalogRoleMatch(raw){
  const s=typeof raw=="string"?raw.trim():"";
  if(!s)return{raw:"",id:"",name:""};
  const entry=catalog.find(e=>e.id.toLowerCase()===s.toLowerCase()||e.name.toLowerCase()===s.toLowerCase());
  return{raw:s,id:entry?.id||s,name:entry?.name||s};
}
function roleMatchesConfigured(requestedRaw,configuredRaw){
  const req=catalogRoleMatch(requestedRaw),cfg=catalogRoleMatch(configuredRaw);
  if(!req.raw)return true;
  if(!cfg.raw)return false;
  return req.raw.toLowerCase()===cfg.raw.toLowerCase()||req.id.toLowerCase()===cfg.id.toLowerCase()||req.name.toLowerCase()===cfg.name.toLowerCase();
}
function validateOrchestratorParam(orchestrator){
  if(!orchestrator||typeof orchestrator!="object")return{planner:"",executor:""};
  const planner=typeof orchestrator.planner=="string"?orchestrator.planner.trim():"";
  const executor=typeof orchestrator.executor=="string"?orchestrator.executor.trim():"";
  for(const[role,val]of[["planner",planner],["executor",executor]]){
    if(!val)continue;
    const match=catalogRoleMatch(val);
    if(isOrchestratorModel(match.id)||isOrchestratorModel(val)){
      throw new RpcError(`Orchestrator ${role} cannot be an Orchestrator model (${val})`,"invalid_orchestrator_model");
    }
  }
  return{planner,executor};
}
async function applyOrVerifyOrchestrator(acp,rawId,orchestrator,opts){
  const{planner,executor}=validateOrchestratorParam(orchestrator);
  if(!planner&&!executor)return;
  const optsList=sessionConfigOptions.get(rawId)||[];
  const plannerOpt=optsList.find(o=>["orchestrator.planner","planner","orchestrator_planner"].includes(o?.id));
  const executorOpt=optsList.find(o=>["orchestrator.executor","executor","orchestrator_executor"].includes(o?.id));
  if((!planner||plannerOpt)&&(!executor||executorOpt)){
    if(planner){
      const res=await acp.setConfigOption(rawId,plannerOpt.id,planner,opts);
      sessionConfiguration(acp,rawId,res);
    }
    if(executor){
      const res=await acp.setConfigOption(rawId,executorOpt.id,executor,opts);
      sessionConfiguration(acp,rawId,res);
    }
    return;
  }
  const cfgOrch=readAgySettings().orchestrator;
  const configured=cfgOrch&&typeof cfgOrch=="object"?cfgOrch:{};
  const matchesSettings=(!planner||roleMatchesConfigured(planner,configured.planner))&&(!executor||roleMatchesConfigured(executor,configured.executor));
  if(matchesSettings)return;
  throw new RpcError("Antigravity ACP does not support per-session Orchestrator Planner/Executor overrides. Set Planner and Executor in Antigravity Settings (~/.gemini/antigravity-cli/settings.json) or start in a terminal engine (herdr/orca).","orchestrator_override_unsupported");
}
async function applyModel(acp,rawId,model,clearEffort=!1,persist=!0,opts){const prevModel=sessionModels.get(rawId),loaded=acp.loadedSessions.get(rawId);if(loaded?.appliedModel===model&&prevModel===model){persist&&explicitModels.get(rawId)!==model&&(explicitModels.set(rawId,model),persistSessionModel(rawId));return!1}try{await setNativeModel(acp,rawId,model,void 0,opts)}catch(err){throw err&&typeof err=="object"&&(err.optionStage="model"),err}if(opts?.signal?.aborted)throw opts.signal.reason instanceof Error?opts.signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});sessionModels.set(rawId,model),persist&&(explicitModels.set(rawId,model),persistSessionModel(rawId));const curLoaded=acp.loadedSessions.get(rawId);curLoaded&&(curLoaded.modelReady=!0,curLoaded.appliedModel=model,prevModel&&prevModel!==model&&(curLoaded.appliedEffort=void 0));const selected=catalog.find(entry=>entry.id===model),eff=selected?.default_effort||(!catalog.length&&!isOrchestratorModel(model)?EFFORT_SUFFIX.exec(model)?.[1]:void 0);eff?sessionModes.set(rawId,{...readStoredMode(rawId),effort:eff}):(isOrchestratorModel(model)||clearEffort&&prevModel&&prevModel!==model)&&dropStoredEffort(rawId);return!0}async function applySessionOptions(acp,rawId,{model,permission_mode,effort,orchestrator,settings_mode=!1,legacyEffortModel,resume_model=!1,restored_model=!1,signal}){const callOpts=signal?{signal}:void 0,checkAbort=()=>{if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"})},raceAbort=p=>signal?(p.catch(()=>{}),awaitWithAbort(p,signal)):p,priorModel=sessionModels.get(rawId),prevExplicit=explicitModels.get(rawId),prevStored=readStoredMode(rawId),prevMode=prevStored?{...prevStored}:void 0,prevNativeMode=prevMode?.nativeMode||(prevMode?.mode?personaModeToAgy(prevMode.mode):void 0),prevEffort=prevMode?.effort,loaded=acp.loadedSessions.get(rawId),prevAppliedMode=loaded?.appliedMode;let touched=!1,modelChanged=!1,modeChanged=!1,effortChanged=!1;validateOrchestratorParam(orchestrator);try{checkAbort();const modelBase=model&&effort&&!isOrchestratorModel(model)?(catalog.find(entry=>entry.id.toLowerCase()===model.toLowerCase())?.id||model).replace(EFFORT_SUFFIX,""):"",modelVariant=modelBase&&catalog.find(entry=>entry.id.toLowerCase()===`${modelBase}-${effort}`.toLowerCase()),remembered=legacyEffortModel&&(catalog.find(entry=>entry.id.toLowerCase()===legacyEffortModel.toLowerCase())?.id||configuredModel(legacyEffortModel)),family=remembered?.replace(EFFORT_SUFFIX,""),variant=modelVariant||(family&&catalog.find(entry=>entry.id===`${family}-${effort}`)),target=modelVariant?.id||model||variant?.id||(remembered!==sessionModels.get(rawId)?remembered:void 0);if(target)try{await applyModel(acp,rawId,target,!effort&&!resume_model&&!restored_model,!resume_model,callOpts)&&(touched=!0,modelChanged=!0)}catch(err){if(signal?.aborted||!restored_model)throw err;log(`agy restore model ${target} for ${rawId} failed: ${err.message}`)}if(permission_mode){checkAbort();if((acp?.guest||isGuestSession(rawId))&&permission_mode!=="default")throw new RpcError("Guest sessions only support default permission mode","invalid_permission_mode");if((acp?.inbox||isInboxSession(rawId))&&(permission_mode==="auto"||permission_mode==="plan"))throw new RpcError("Inbox sessions do not support plan or auto permission mode","invalid_permission_mode");const pendingFallback=autoFallbacks.get(rawId);if(pendingFallback)try{await raceAbort(pendingFallback)}catch(err){if(signal?.aborted)throw err}const previous=readStoredMode(rawId)||{},modeSource=settings_mode?"settings":"explicit",targetNative=personaModeToAgy(permission_mode),sameMode=!autoFallbacks.has(rawId)&&loaded?.appliedMode===targetNative&&previous.nativeMode===targetNative&&previous.mode===permission_mode&&previous.requestedMode===permission_mode&&previous.modeSource===modeSource&&!previous.autoRefused&&(permission_mode==="auto"?previous.autoRequested:!previous.autoRequested);if(!sameMode){touched=!0;sessionModes.set(rawId,{...previous,...permission_mode==="auto"?{mode:void 0}:{},modeSource,autoRequested:permission_mode==="auto",autoRefused:permission_mode==="auto"?!1:previous.autoRefused,applyingAuto:permission_mode==="auto"});const knownModes=sessionAvailableModes.get(rawId);if(permission_mode==="auto"&&knownModes&&!knownModes.has("auto"))noteAutoAvailability(!1),sessionModes.set(rawId,{...readStoredMode(rawId),autoRefused:!0,applyingAuto:!1}),await raceAbort(fallbackRefusedAuto(acp,rawId));else try{const res=await acp.setMode(rawId,targetNative,void 0,callOpts);checkAbort(),sessionConfiguration(acp,rawId,res,!0);const cur=readStoredMode(rawId)||{},curLd=acp.loadedSessions.get(rawId);if(sessionModes.set(rawId,{...cur,applyingAuto:!1}),permission_mode==="auto")if(cur.autoRefused)await raceAbort(fallbackRefusedAuto(acp,rawId));else{noteAutoAvailability(!0);const mode=cur.mode||"auto";curLd&&(curLd.appliedMode=targetNative),sessionModes.set(rawId,{...sessionModes.get(rawId),nativeMode:targetNative,mode,requestedMode:mode}),persistSessionMode(rawId)}else curLd&&(curLd.appliedMode=targetNative),sessionModes.set(rawId,{...sessionModes.get(rawId),nativeMode:targetNative,mode:permission_mode,requestedMode:permission_mode,autoRequested:!1,autoRefused:!1}),persistSessionMode(rawId)}catch(error){if(signal?.aborted)throw error;if(permission_mode==="auto"&&isAutoModeRefusal(error))noteAutoAvailability(!1),sessionModes.set(rawId,{...readStoredMode(rawId),autoRefused:!0,applyingAuto:!1}),await raceAbort(fallbackRefusedAuto(acp,rawId));else{const cur=readStoredMode(rawId)||{};throw sessionModes.set(rawId,{...cur,mode:cur.mode||previous.mode,...cur.autoRefused?{}:{modeSource:previous.modeSource,requestedMode:previous.requestedMode,autoRefused:previous.autoRefused},autoRequested:!1,applyingAuto:!1}),error}}modeChanged=!0}}const activeTargetModel=target||sessionModels.get(rawId)||"";if(effort&&!variant&&!isOrchestratorModel(activeTargetModel)){checkAbort();const curLd=acp.loadedSessions.get(rawId);if(!(!family&&curLd?.appliedEffort===effort&&readStoredMode(rawId)?.effort===effort)){touched=!0;const previousEffort=family?readStoredMode(rawId)?.effort:void 0;let result;try{result=await acp.setConfigOption(rawId,"thought_level",effort,callOpts)}catch(err){throw err&&typeof err=="object"&&(err.optionStage="effort"),err}checkAbort();const reported=(Array.isArray(result?.configOptions)?result.configOptions:[]).find(option=>option.category==="model"||option.id==="model")?.currentValue,active=result?.models?.currentModelId||reported||sessionModels.get(rawId);if(family&&typeof active=="string"&&active.replace(EFFORT_SUFFIX,"")!==family){sessionModes.set(rawId,{...readStoredMode(rawId),effort:previousEffort}),curLd&&(curLd.appliedModel=void 0),await applyModel(acp,rawId,remembered,!1,!0,callOpts)}else{curLd&&(curLd.appliedEffort=effort),sessionModes.set(rawId,{...readStoredMode(rawId),effort}),sessionConfiguration(acp,rawId,result),effortChanged=!0;const e=sessionModels.get(rawId);e&&(!activeTargetModel||e.replace(EFFORT_SUFFIX,"").toLowerCase()===activeTargetModel.replace(EFFORT_SUFFIX,"").toLowerCase())&&(curLd&&(curLd.appliedModel=e),!resume_model&&(target||explicitModels.has(rawId))&&explicitModels.get(rawId)!==e&&(explicitModels.set(rawId,e),persistSessionModel(rawId)))}}}if(orchestrator){checkAbort();const orchKey=JSON.stringify(validateOrchestratorParam(orchestrator)),curLd=acp.loadedSessions.get(rawId);if(curLd?.appliedOrch!==orchKey){touched=!0;try{await applyOrVerifyOrchestrator(acp,rawId,orchestrator,callOpts);curLd&&(curLd.appliedOrch=orchKey)}catch(err){if(!signal?.aborted){let modelRestored=!1;if(modelChanged&&priorModel&&priorModel!==sessionModels.get(rawId)){try{await applyModel(acp,rawId,priorModel,!prevEffort,!1),modelRestored=!0}catch{}modelRestored&&(prevExplicit?(explicitModels.set(rawId,prevExplicit),persistSessionModel(rawId)):(explicitModels.delete(rawId),writePrivate(brainDirOf(rawId),SESSION_MODEL,"")))}if(modeChanged){const rollbackNative=prevNativeMode||prevAppliedMode||personaModeToAgy(configuredMode());let modeRestored=!1;try{await acp.setMode(rawId,rollbackNative);const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedMode=rollbackNative),modeRestored=!0}catch{}if(modeRestored){const keepEffort=readStoredMode(rawId)?.effort;if(prevMode){const{effort:_drop,...rest}=prevMode,next={...rest,...keepEffort?{effort:keepEffort}:{}};Object.keys(next).length?sessionModes.set(rawId,next):sessionModes.delete(rawId)}else keepEffort?sessionModes.set(rawId,{effort:keepEffort}):sessionModes.delete(rawId);prevMode?.modeSource==="explicit"&&VALID_MODES.has(prevMode.requestedMode)?persistSessionMode(rawId):writePrivate(brainDirOf(rawId),SESSION_MODE,"")}}const curModel=sessionModels.get(rawId)||"";if(effortChanged||modelRestored){const ld=acp.loadedSessions.get(rawId),restoreEffort=isOrchestratorModel(curModel)?void 0:prevEffort||(effortChanged?catalog.find(entry=>entry.id===curModel)?.default_effort:void 0);if(restoreEffort){if(effortChanged||readStoredMode(rawId)?.effort!==restoreEffort)try{const res=await acp.setConfigOption(rawId,"thought_level",restoreEffort);ld&&(ld.appliedEffort=restoreEffort),prevEffort?sessionModes.set(rawId,{...readStoredMode(rawId),effort:restoreEffort}):dropStoredEffort(rawId),sessionConfiguration(acp,rawId,res)}catch{}}else!prevEffort&&(ld&&(ld.appliedEffort=void 0),dropStoredEffort(rawId))}}throw err}}}checkAbort(),touched&&persistPersonaSession(rawId)}finally{touched&&rt.sessionsChanged()}}function extraDirsFor(rawId){try{return readPolicy(policyRoot,rawId)?[policyDirOf(policyRoot,rawId)]:[]}catch{return[]}}function requireAdditionalDirectories(acp){if(!acp.supportsAdditionalDirectories)throw new RpcError("Antigravity CLI does not support separate supervision policy directories",SUPERVISION_ERROR_CODE)}const latestRolePolicies=new Map;function rememberPolicyTemplate(policy,explicitRole=""){if(typeof policy!="string"||!policy)return;const key=policyTemplateKey(policy,explicitRole);if(!key)return;const{base}=splitPolicyNotes(policy),hash=policyDigest(base);hash&&latestRolePolicies.set(key,{policy:base,version:parsePolicyVersion(base),hash,role:typeof explicitRole=="string"?explicitRole.trim():""})}function resolveResumePolicy(rawId,prevPolicy,explicitRole=""){if(!prevPolicy)return prevPolicy;const meta=readPolicyMeta(policyRoot,rawId);if(typeof options.resolveSupervisionPolicy=="function"){const resolved=options.resolveSupervisionPolicy({sessionId:rawId,policy:prevPolicy,meta});if(typeof resolved=="string"&&resolved)return resolved}const role=(typeof explicitRole=="string"?explicitRole.trim():"")||meta?.role||"",key=meta?.key||policyTemplateKey(prevPolicy,role);if(!key)return prevPolicy;const latest=latestRolePolicies.get(key);if(!latest?.hash)return prevPolicy;const{base,suffix}=splitPolicyNotes(prevPolicy);return latest.hash!==policyDigest(base)?latest.policy+suffix:prevPolicy}function validatePolicyParam(params){if(params?.supervision_instructions===void 0)return{hasPolicy:!1,policy:""};if(typeof params.supervision_instructions!="string")throw new RpcError("Supervision policy must be a string",SUPERVISION_ERROR_CODE);return{hasPolicy:!0,policy:params.supervision_instructions}}async function loadSession(acp,rawId,cwd,servers,additionalDirectories=[],signal){assertInboxAttested(acp);if(acp.isAsst)for(const pooled of acpPool.values())pooled.isSessionLoaded(rawId)&&await withAcp(pooled,()=>pooled.closeSession(rawId),!1,signal);const res=await acp.ensureSessionLoaded(rawId,cwd,servers,additionalDirectories,signal?{signal}:void 0);if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});return sessionConfiguration(acp,rawId,res),!!res}async function rollbackUndeliveredSession(acp,rawId,{isLate=!1}={}){if(rawId){const pid=toPersonaId(rawId);if(personaSessions.has(rawId))try{persistPersonaSession(rawId,{closed:!0,deferred:!1})}catch{}inboxSessions.delete(rawId),guestSessions.delete(rawId),a2aTokens.delete(toPersonaId(rawId)),acp.isAsst&&rt.assistantPid(pid,0),removePolicy(policyRoot,rawId),createdAt.delete(rawId),sessionCwds.delete(rawId),sessionModels.delete(rawId),explicitModels.delete(rawId),sessionModes.delete(rawId),sessionAvailableModes.delete(rawId),sessionConfigOptions.delete(rawId),sessionWindows.delete(rawId),deferredStarts.delete(rawId),assistants.delete(pid),acpPool.sessionPools.delete(rawId),archived.add(rawId),unreadableSessions.delete(rawId),clearSummaryLag(rawId),personaSessions.delete(rawId),checkedPersonaSessions.delete(rawId),acp.evictSession(rawId);if(acp.proc&&!acp.closed){try{await acp.cancel(rawId,"aborted_start")}catch{}}if(acp.proc&&!acp.closed){try{await acp.closeSession(rawId,{noSpawn:!0})}catch{}}rt.sessionsChanged()}if(isLate){if(acp.isAsst)await retireAssistantAcp(acp,void 0,"aborted_start");else await cleanupAbortedSharedAcp(acp,{retireIdle:!0})}}async function cleanupAbortedSharedAcp(acp,{retireIdle=!1}={}){if(!acp||acp.isAsst||acp.recycling)return;for(;acp.startFlights?.size>0&&!acp.startFlightState;)await Promise.all([...acp.startFlights].map(f=>f.catch(()=>{})));if(acp.recycling)return;if(!acp.proc){for(;acp.dying?.size>0;)await Promise.all([...acp.dying]);if(acp.proc||acp.recycling||acp.startFlight||acp.startFlights?.size>0||acp.startFlightState||acp.sharedSlot||acpBusy(acp,0)||acp.hasLoadedSessions()){pumpSharedStarts();return}if(acp.poolKey!==acpPool.defaultKey&&![...acpPool.sessionPools.values()].includes(acp.poolKey)){acpPool.delete(acp.poolKey,acp),clients.delete(acp),acp.closed=!0}pumpSharedStarts();return}if(retireIdle&&!acp.hasLoadedSessions()&&!acp.startFlight&&!(acp.startFlights?.size>0)&&!acp.startFlightState&&!acpBusy(acp,0)&&!sharedBusy(acp.poolKey)){retireShared(acp.poolKey,acp,"","aborted_start");if(acp.recycling)await acp.recycling}}async function openSession(acp,params,cwd,ctx,onLateSession,onCreate){const signal=ctx?.signal,checkAborted=()=>{if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"})},raceAbort=p=>signal?(p.catch(()=>{}),awaitWithAbort(p,signal)):p,{policy}=validatePolicyParam(params);checkAborted(),await acp.ensureStarted(0,{signal}),checkAborted(),policy&&(requireAdditionalDirectories(acp),splitPolicy(policy));const remForNew=ctx?.remainingMs?.(),newSessionTimeout=remForNew!==void 0?Math.max(1e3,Math.min(3e4,remForNew)):3e4;
onCreate();
const res=await acp.newSession({cwd,mcpServers:[]},{timeoutMs:newSessionTimeout,signal,onLateSession}),rawId=res.sessionId;if(!rawId)throw new Error("Antigravity returned no session id");brainCandidateCache.delete(rawId),acp.isAsst&&(acp.assistantId=rawId),createdAt.set(rawId,Date.now());const pid=toPersonaId(rawId),defer=params.defer_mcp===!0&&!!(params.prompt||params.images?.some(img=>img?.data));sessionCwds.set(rawId,cwd);try{checkAborted();if(acp.guest||params.guest_policy){if(!acp.guest||!acp.proc||!acp.proc.pid||typeof params.guest_token!="string"||!SAFE_TOKEN_RE.test(params.guest_token))throw new RpcError("Guest session requires isolated worker and valid guest_token",GUEST_POLICY_ERROR_CODE);const gp=normalizeGuestPolicy(params.guest_policy),procBefore=acp.proc,pidBefore=procBefore.pid;await rt.attestGuest({session_id:pid,kind:gp.kind,tools:gp.tools,guest_token:params.guest_token,worker_pid:pidBefore},{signal});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Guest worker exited or changed during guest attestation",GUEST_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,assistants.add(pid),rt.assistantPid(pid,pidBefore),guestSessions.set(rawId,{policy:gp,rawPolicy:params.guest_policy,settingsPath:acp.inboxSettingsPath})}else if(acp.inbox||params.origin===INBOX_ORIGIN){if(!acp.inbox||!acp.proc||!acp.proc.pid||typeof params.origin_token!="string"||!SAFE_TOKEN_RE.test(params.origin_token))throw new RpcError("Inbox session requires isolated worker and valid origin_token",INBOX_POLICY_ERROR_CODE);const procBefore=acp.proc,pidBefore=procBefore.pid,originToken=params.origin_token;params.origin_token="";await rt.attestOrigin({session_id:pid,origin:INBOX_ORIGIN,origin_token:originToken,worker_pid:pidBefore},{signal});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Inbox worker exited or changed during origin attestation",INBOX_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,assistants.add(pid),rt.assistantPid(pid,pidBefore),inboxSessions.set(rawId,{policy:normalizeInboxPolicy(params.inbox_policy,agyDir,home),rawPolicy:params.inbox_policy,settingsPath:acp.inboxSettingsPath})}checkAborted(),sessionConfiguration(acp,rawId,res);let extraDirs=[];if(policy&&!acp.guest){rememberPolicyTemplate(policy,params?.supervision_role);const dir=syncPolicy(policyRoot,rawId,policy,void 0,{role:params?.supervision_role});dir&&(extraDirs=[dir])}// Create the session ID before ordinary turns discover its scoped tools.
      if(!defer&&(!options.verifyPersonaMcp||acp.inbox||acp.guest)){const servers=await raceAbort(mcpServersFor(pid,acp.isAsst,!!acp.guest));checkAborted(),await raceAbort(loadSession(acp,rawId,cwd,servers,extraDirs,signal)),checkAborted()}await raceAbort(applySessionOptions(acp,rawId,{model:params.model||configuredModel(),permission_mode:acp.guest?"default":params.permission_mode||(acp.inbox?"default":configuredMode()),effort:params.effort,orchestrator:params.orchestrator,settings_mode:!params.permission_mode&&!acp.inbox&&!acp.guest,signal})),checkAborted(),defer&&deferredStarts.set(rawId,!0),rememberPersonaSession(rawId,cwd,acp),checkAborted()}catch(err){throw await rollbackUndeliveredSession(acp,rawId),err}return acp.isAsst&&bindAssistant(acp,rawId),rawId}async function start(params,_onEarlyId,ctx={}){const signal=ctx?.signal,checkAborted=()=>{if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"})};if(want)throw new RpcError("Antigravity is restarting to apply an update; try again shortly","agy_upgrading",{delivered:"none",retryable:!0});const compatVerdict=compat?.currentVerdict?.();if(compatVerdict&&!compatVerdict.ok)throw incompatibleError(compatVerdict);checkAborted();await awaitWithAbort(Promise.resolve(checkCredentials()),signal);checkAborted();const cwd=resolve(params.cwd||home),isAsst=params.assistant===!0||isAssistantDir(cwd,home,baseEnv),isInbox=params.origin===INBOX_ORIGIN,isGuest=wantGuestOf("",params.guest_policy,params.origin),spec=params.channel?resolveChannel(params.channel):defaultChannel;let inboxWritten,guestWritten;if(isGuest){if(!isAsst||typeof params.guest_token!="string"||!SAFE_TOKEN_RE.test(params.guest_token))throw new RpcError("Guest session requires assistant mode and a valid guest_token",GUEST_POLICY_ERROR_CODE);if(params.permission_mode&&params.permission_mode!=="default")throw new RpcError("Guest sessions only support default permission mode","invalid_permission_mode");guestWritten=writeGuestSettings(agyDir,`guest-start-${newToken()}${newToken()}`,{channelSpec:spec,guestPolicy:params.guest_policy,home}),activeInboxSettings.add(guestWritten.policyDir)}else if(isInbox){if(!isAsst||typeof params.origin_token!="string"||!SAFE_TOKEN_RE.test(params.origin_token))throw new RpcError("Inbox session requires assistant mode and a valid origin_token",INBOX_POLICY_ERROR_CODE);if(params.permission_mode==="auto"||params.permission_mode==="plan")throw new RpcError("Inbox sessions do not support plan or auto permission mode","invalid_permission_mode");inboxWritten=writeInboxSettings(agyDir,`inbox-start-${newToken()}${newToken()}`,{channelSpec:spec,inboxPolicy:params.inbox_policy,home}),activeInboxSettings.add(inboxWritten.policyDir)}let acp;try{acp=isGuest?makeAcp(!0,params.env,spec,spec.key,{guest:!0,inboxPolicyDir:guestWritten.policyDir,inboxSettingsPath:guestWritten.filePath,inboxGeminiDir:guestWritten.geminiDir,inboxAgyConfigDir:guestWritten.agyConfigDir,guestPolicyKey:JSON.stringify(guestWritten.policy),guestTools:guestWritten.policy.tools}):isInbox?makeAcp(!0,params.env,spec,spec.key,{inbox:!0,inboxPolicyDir:inboxWritten.policyDir,inboxSettingsPath:inboxWritten.filePath,inboxGeminiDir:inboxWritten.geminiDir,inboxAgyConfigDir:inboxWritten.agyConfigDir,inboxPolicyKey:JSON.stringify(inboxWritten.policy),inboxDenyPatterns:inboxWritten.policy.denyPaths}):isAsst?makeAcp(!0,params.env,spec):acpPool.get(spec,cwd)}catch(err){const w=guestWritten||inboxWritten;if(w)activeInboxSettings.delete(w.policyDir),removeInboxSettings(agyDir,w.policyDir);throw err}!isAsst&&syncReaper();let creationAttempted = false;
const onCreate = () => { creationAttempted = true };
let createdRawId="";const onLateSession=lateRawId=>{void rollbackUndeliveredSession(acp,lateRawId,{isLate:!0}).catch(()=>{})};try{const rawId=await busyCall(acp,()=>retryStaleModels(acp,()=>openSession(acp,params,cwd,ctx,onLateSession,onCreate),signal),signal);createdRawId=rawId,checkAborted();const pid=toPersonaId(rawId),hasInput=!!(params.prompt||params.images?.some(img=>img?.data)),deferred=deferredStarts.has(rawId),effMode=effectiveModeOf(rawId),caps=sessionCapabilitiesOf(rawId,isAsst),session={session_id:pid,started_by_persona:!0,title:basename(cwd)||displayName,cwd,status:hasInput?"working":"idle",starting:deferred||void 0,updated_at:new Date().toISOString(),rev:1,model:sessionModels.get(rawId),launcher:launcherName,effort:sessionModes.get(rawId)?.effort,agent_label:displayName,space_id:cwd,space_name:basename(cwd),permission_mode:effMode!=="default"?effMode:void 0,...caps?{capabilities:caps}:{}};if(!isAsst&&acpPool.bindSession(rawId,spec,cwd),hasInput&&!deferred){if(isAsst&&(await awaitWithAbort(rt.pushNow(),signal),checkAborted()),true){const sent=send({session_id:pid,text:params.prompt,images:params.images,client_msg_id:params.client_msg_id||`start-${Date.now()}`,assistant:isAsst,mode:params.permission_mode?effMode:void 0,model:params.model,effort:params.effort,...isInbox?{origin:INBOX_ORIGIN,...params.inbox_policy?{inbox_policy:params.inbox_policy}:{}}:{},...isGuest?{guest_policy:params.guest_policy}:{},...params.orchestrator?{orchestrator:params.orchestrator}:{},...params.channel?{channel:params.channel}:{},...params.supervision_instructions!==void 0&&!isGuest?{supervision_instructions:params.supervision_instructions}:{}});signal&&sent.catch(()=>{}),await awaitWithAbort(sent,signal),checkAborted()}}else!isGuest&&refreshUsageWindows({acp});return checkAborted(),rt.sessionsChanged(),{session}}catch(error){let runner;if(createdRawId){try{runner=await cancelTurn(createdRawId)}catch{}if(runner?.promise){let t;try{await Promise.race([runner.promise.catch(()=>{}),new Promise(r=>{t=setTimeout(r,500),t.unref?.()})])}catch{}finally{clearTimeout(t)}}try{await rollbackUndeliveredSession(acp,createdRawId)}catch{}}if(isAsst)await retireAssistantAcp(acp,void 0,signal?.aborted?"aborted_start":"start_failed");else{await cleanupAbortedSharedAcp(acp,{retireIdle:!!signal?.aborted});runner?.promise&&void runner.promise.catch(()=>{}).finally(()=>{void cleanupAbortedSharedAcp(acp,{retireIdle:!!signal?.aborted}).catch(()=>{})})}
if (signal?.aborted && !creationAttempted) {
  throw new RpcError("Start cancelled before session creation", signal.reason?.code || "cancelled", { delivered: "none", retryable: true })
}
throw error}}function hasLiveWork(pid){return activeTurns.has(pid)||autonomousTurns.has(pid)}function liveTurnOf(pid){return promptTurns.get(pid)||autonomousTurns.get(pid)}function missedWake(rawId,now){const missed=missedWakes.get(rawId);if(missed?.expiresAt>now&&missed.skip)return missed;missed&&missedWakes.delete(rawId)}function liveTurnForUpdate(acp,rawId,pid,start2=!0,toolCallId){if(stopped||archived.has(rawId)||checkTurns.has(rawId))return;const prompt=promptTurns.get(pid);if(prompt){
  if (start2 && !toolCallId) resumeBackgroundTurn(rawId, pid, prompt);
  return prompt;
}if(activeTurns.has(pid)||rewinding.has(pid)||forking.has(pid)||cancelling.has(rawId)||!sessionCwds.has(rawId))return;const now=Date.now();let turn=autonomousTurns.get(pid);const missed=missedWake(rawId,now);if(toolCallId&&missed?.toolIds.includes(toolCallId)&&(missed.skip--,missed.toolIds=[],delete missed.observed),!turn){if(!start2)return;turn={seq:nextTurnSeq++,streamingText:"",acp},prepareLiveTurn(rawId,turn),turn.historySeq=turn.seq;const{base,steps,...pending}=unexportedTurns.get(rawId)??{};turn.wakeCursor={after:turn.exportedBaseMax,skip:0,pending:turn.priorPending.length?pending:void 0},turn.liveSteps.push({step_index:turn.nextStepIndex++,type:"PERSONA_AUTONOMOUS_WAKE",created_at:turn.startedIso}),settledTurns.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),writePrivate(brainDirOf(rawId),TURN_COMPLETION,""),autonomousTurns.set(pid,turn),lastPushedSeq.has(pid)||lastPushedSeq.set(pid,0),syncTranscriptAppend(rawId),staleWorkingAt.delete(rawId),promptFailures.delete(rawId),rt.sessionsChanged(0),turn.pollTimer=setInterval(()=>pollAutonomousTurn(rawId,turn),exportPollMs),turn.pollTimer.unref?.()}return turn.lastUpdate=now,turn}function pollAutonomousTurn(rawId,turn){const snapshot=readTurnExport(rawId),{exported}=snapshot;if(calibrateTurnLive(rawId,turn,exported),permissionAsks.get(rawId)?.size)return;const now=Date.now(),missed=missedWake(rawId,now);if(!missed&&turn.observedMissed?.skip&&turn.observedMissed.observed){const{after}=turn.observedMissed.observed;turn.observedMissed={after,skip:0,observed:{after,remaining:0}}}const cursor2=missed??(turn.observedMissed?.observed?turn.observedMissed:turn.wakeCursor),native=readConversationStates().get(rawId),plannerRunning=s=>!s?.killed&&s?.status==="CASCADE_RUN_STATUS_RUNNING";if(native&&!plannerRunning(native)&&native.step_count>turn.exportedBaseMax){const{steps}=exported,first=steps.findIndex((step,index)=>(step.step_index??index)>turn.exportedBaseMax);if(first>=0&&native.step_count>maxStepIndex(steps)){const{after,skip,pending}=cursor2;let remaining=skip,prior=pending;const wake=steps.findIndex((step,index)=>step.type!=="SYSTEM_MESSAGE"||(step.step_index??index)<=after||prior&&!pendingReplaced(prior,steps.slice(0,index))?!1:(prior&&prior.seq===unexportedTurns.get(rawId)?.seq&&unexportedTurns.delete(rawId),prior=void 0,remaining--===0?!0:(cursor2.observed={after:step.step_index??index,remaining},turn.observedMissed=cursor2,!1)));let resumed=wake>=0?Math.max(first,wake+1):-1;if(wake<0&&!skip&&!cursor2.observed){if(!pending)resumed=first;else if(pending.hasReply&&turn.streamingText.trim()){let inputs=0;for(let i=0;i<steps.length-1;i++){const step=steps[i];if(explicitInput(step)&&inputs++,i>=first&&inputs===pending.inputCount&&step.type==="PLANNER_RESPONSE"&&step.status==="DONE"&&!step.tool_calls?.length&&step.content?.trim()===pending.replyText.trim()){resumed=i+1;break}}resumed>=0&&steps.slice(resumed).some(explicitInput)&&(resumed=-1)}}if(resumed>=0&&autonomousExported(turn,steps.slice(resumed))){wake<0&&(rememberObservedWake(brainDirOf(rawId),steps,resumed),pending&&pending.seq===unexportedTurns.get(rawId)?.seq&&unexportedTurns.delete(rawId)),missedWakes.delete(rawId),retireAutonomousTurn(rawId,void 0,!0);return}}}if(syncLiveWake(rawId,toPersonaId(rawId),turn,!1,snapshot),now-turn.lastUpdate>=autonomousIdleMs){if(!plannerRunning(native)){const next=missed??turn.wakeCursor,{observed}=cursor2;missedWakes.set(rawId,{after:observed?.after??next.after,pending:observed?void 0:next.pending,skip:(missed?observed?.remaining??missed.skip:0)+1,expiresAt:now+exportSettleTimeoutMs,toolIds:[...turn.liveToolsById.keys()]})}retireAutonomousTurn(rawId,native)}}function matchesReply(text,step){const want2=typeof text=="string"?text.trim():"",got=typeof step?.content=="string"?step.content.trim():"";if(!want2||!got)return!1;if(got===want2)return!0;if(!step.truncated_fields?.includes("content"))return!1;const parts=step.content.split(/<truncated \d+ bytes>/);return parts.length===2&&want2.startsWith(parts[0].trimEnd())&&want2.endsWith(parts[1].trimStart())}
function pollTurnExportDeltaSync(rawId, turn) {
  if (!turn?.exportCursor || nativeCuts.has(rawId) || promptRetries.has(rawId) || promptNotices.has(rawId) || forkSeeds.has(rawId)) return null;
  const bDir = brainDirOf(rawId);
  const ver = transcriptVersion(bDir, true);
  if (hasCachedTranscript(ver?.target)) return null;
  const delta = readTranscriptDeltaSync(bDir, true, turn.exportCursor);
  if (delta.kind === "fallback") {
    turn.exportCursor = null;
    turn.exportDeltaSteps = null;
    return null;
  }
  turn.exportCursor = delta.cursor;
  const steps = delta.kind === "delta"
    ? (turn.exportDeltaSteps = delta.allWindowSteps)
    : (turn.exportDeltaSteps ??= delta.cursor.trailingSteps.length
      ? [...delta.cursor.windowSteps, ...delta.cursor.trailingSteps]
      : delta.cursor.windowSteps);
  return { kind: delta.kind, steps };
}
  function publishSteeredInput(pid, turn, exportedInput, previousReply) {
    const { input } = turn.deferredSteers[0];
    if (comparableInput(cleanUserText(exportedInput.content || "")) !== comparableInput(input.content)) return false;
    const streamed = previousReply && !turn.liveTextCommitted && turn.streamingText.trimStart();
    if (streamed) {
      const reply = previousReply.content.trim();
      if (reply !== streamed && reply.startsWith(streamed)) return false;
      const hasPrefix = streamed.startsWith(reply);
      if (hasPrefix || replyMatchesStep(previousReply, streamed.trim())) {
        const rest = hasPrefix ? streamed.slice(reply.length) : "";
        if (rest.trim()) turn.streamingText = reply;
        commitLiveText(pid, turn);
        turn.streamingText = rest;
        if (rest.trim()) {
          turn.liveTextCommitted = turn.newMessage = false;
          rt.stream(pid, cleanAssistantText(rest));
        }
      }
    }
    turn.deferredSteers.shift();
    appendLiveInput(turn, input);
    return true;
  }
  function scanLiveWakes(turn, steps, isPrompt, baseInputs = 0) {
  const cached = turn.wakeScan;
  const deferred = turn.deferredSteers?.length || 0;
  if (cached?.steps.deref() === steps && cached.isPrompt === isPrompt && cached.checked === turn.wakeCheckedMax && cached.baseInputs === baseInputs && cached.deferred === deferred && cached.inputCount === turn.inputCount) return cached.wakes;
  let steerAt = 0;

  const wakes = [];
  let inputs = baseInputs;
  let delivered = null;
  let lastWake = null;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i];
    const index = step.step_index ?? i;
    if (explicitInput(step)) {
      inputs++;
      if (!isPrompt && index > turn.exportedBaseMax) break;
      if (index > turn.exportedBaseMax && inputs === turn.deferredSteers?.[steerAt]?.ordinal) {
        wakes.push({ reply: delivered, steer: step });
        steerAt++;
        delivered = null;
      }
    }
    if (index <= turn.exportedBaseMax) continue;
    if (isPrompt && inputs > turn.inputCount) break;
    if (isPrompt && turn.priorPending.length && inputs !== turn.inputCount) continue;
    if (step.type === "SYSTEM_MESSAGE") {
      if (delivered && index > turn.wakeCheckedMax) {
        lastWake = { reply: delivered, sys: step, idx: index, hasWork: false };
        wakes.push(lastWake);
        delivered = null;
      }
    } else if (modelWork(step)) {
      if (lastWake) lastWake.hasWork = true;
      delivered = completedReply(step) ? step : null;
    }
  }
  turn.wakeScan = { steps: new WeakRef(steps), isPrompt, checked: turn.wakeCheckedMax, baseInputs, deferred, inputCount: turn.inputCount, wakes };
  return wakes;
}
function readTurnExport(rawId) {
  const raw = readTranscript(brainDirOf(rawId), true);
  return { raw, exported: exportedTranscriptOf(rawId, raw) };
}

function syncLiveWake(rawId, pid, turn, resuming = false, snapshot, baseInputs = 0) {
  if (!turn || turn.exportedBaseMax === undefined) return false;
  const isPrompt = promptTurns.get(pid) === turn;
  // Streaming chunks call this many times a second. While the transcript and the turn's scan inputs are
  // unchanged since a scan that found no wake, skip the re-read (and its prefix hash) of a large transcript.
  const ver = transcriptVersion(brainDirOf(rawId), true)?.key;
  const cleanKey = ver ? `${ver}|${isPrompt ? 1 : 0}|${turn.inputCount ?? 0}|${turn.priorPending?.length ?? 0}|${turn.wakeCheckedMax ?? ""}` : "";
  if (resuming && cleanKey && cleanKey === turn.wakeCleanKey) return false;
  if (!snapshot && turn.liveSteps.length > 0) {
    const delta = pollTurnExportDeltaSync(rawId, turn);
    if (delta) {
      snapshot = { exported: { steps: delta.steps } };
      baseInputs = turn.exportBaseInputs || 0;
    }
  }
  snapshot ??= readTurnExport(rawId);
  const { steps } = snapshot.exported;
  const wakes = scanLiveWakes(turn, steps, isPrompt, baseInputs);
  if(!wakes.length){turn.wakeCleanKey=cleanKey;return!1}turn.wakeCleanKey="";let changed=!1;const reset=()=>{turn.streamingText="",turn.liveTextCommitted=!1,turn.newMessage=!0,turn.activeThoughtStep=null,turn.pendingThought="",changed=!0};for(let w=0;w<wakes.length;w++){const { reply, sys, idx, hasWork, steer } = wakes[w];
    if (steer) {
      if (!publishSteeredInput(pid, turn, steer, reply)) break;
      changed = true;
      continue;
    }
    let replyPos=-1;for(let i=turn.liveSteps.length-1;i>=0;i--){const s=turn.liveSteps[i];if(s.type==="PERSONA_AUTONOMOUS_WAKE"||explicitInput(s))break;if(completedReply(s)&&matchesReply(s.content,reply)){replyPos=i;break}}const streamed=!!(turn.streamingText.trim()&&!turn.liveTextCommitted&&matchesReply(turn.streamingText,reply)),hasLiveAfter=replyPos>=0&&replyPos<turn.liveSteps.length-1;if(!(resuming||hasWork||hasLiveAfter||w<wakes.length-1))break;const ts=sys.created_at||new Date().toISOString();turn.wakeCheckedMax=idx,streamed?(commitLiveText(pid,turn),turn.liveSteps.push({step_index:turn.nextStepIndex++,type:"PERSONA_AUTONOMOUS_WAKE",created_at:ts}),reset()):replyPos>=0?replyPos===turn.liveSteps.length-1?(turn.liveSteps.push({step_index:turn.nextStepIndex++,type:"PERSONA_AUTONOMOUS_WAKE",created_at:ts}),reset()):turn.liveSteps[replyPos+1].type!=="PERSONA_AUTONOMOUS_WAKE"&&(turn.liveSteps.splice(replyPos+1,0,{step_index:turn.liveSteps[replyPos+1].step_index,type:"PERSONA_AUTONOMOUS_WAKE",created_at:ts}),markDirtySeq(pid,turn.liveSteps[replyPos+1].step_index+1),changed=!0):(resuming||hasWork||w<wakes.length-1)&&(turn.streamingText.trim()&&!turn.liveTextCommitted&&commitLiveText(pid,turn),turn.liveSteps.push({step_index:turn.nextStepIndex++,type:"PLANNER_RESPONSE",source:"MODEL",status:"DONE",created_at:reply.created_at||ts,content:reply.content},{step_index:turn.nextStepIndex++,type:"PERSONA_AUTONOMOUS_WAKE",created_at:ts}),reset())}return changed&&syncTranscriptAppend(rawId, undefined, snapshot),changed}function autonomousExported(turn,steps){if(steps.at(-1)?.type==="ERROR_MESSAGE")return!0;const reply=turn.streamingText.trim();if(reply&&!exportedHasReply(steps,-1,reply))return!1;if(turn.liveToolsById.size>0){const calls=steps.reduce((count,step)=>count+(step.tool_calls?.length||0),0),results=steps.filter(step=>step.type==="GENERIC").length;return calls>=turn.liveToolsById.size&&results>=turn.liveSteps.filter(step=>step.type==="GENERIC").length}const thought=turn.liveSteps.findLast(step=>step.thinking)?.thinking.trim();return!!(reply||thought&&steps.some(step=>typeof step.thinking=="string"&&step.thinking.trim()===thought))}const MAX_GATE_RULE_FOLLOW_UPS=1,DEFAULT_GATE_RULE_REASON="Command blocked by Persona command policy.";function recordGateRuleDenial(live,message){if(!live)return;const reason=typeof message=="string"&&message.trim()?message.trim():DEFAULT_GATE_RULE_REASON,list=live.gateRuleDenials??=[];list.includes(reason)||list.push(reason),live.repliedAfterGateRule=!1}function formatGateRuleFollowUp(reasons){return`Persona command policy blocked the command (not a manual user rejection):\n${reasons.join("\n")}\nDo not retry the blocked command. Choose a compliant alternative or explain this restriction to the user.`}function formatGateRuleNotice(reasons){return`Command blocked by Persona policy: ${reasons.join("; ")}`}function refusalFollowUpParams(rawId,pid,refusals,{isAsst,params,acp}){const env=isAsst?params?.env||acp?.assistantEnv:void 0,channel=params?.channel||(acp?.channelSpec&&(acp.channelSpec.key!==defaultChannel.key||acp.channelSpec.env)?acp.channelSpec:void 0),origin=params?.origin!==void 0?params.origin:acp?.inbox||isInboxSession(rawId)?INBOX_ORIGIN:void 0,inboxPolicy=params?.inbox_policy??(origin===INBOX_ORIGIN?inboxSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.inbox_policy:void 0),guestPolicy=params?.guest_policy??(acp?.guest||isGuestSession(rawId)?guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy:void 0);return{session_id:pid,text:refusals.join("\n\n"),assistant:isAsst,...env?{env}:{},...channel?{channel}:{},...origin!==void 0?{origin}:{},...inboxPolicy?{inbox_policy:inboxPolicy}:{},...guestPolicy?{guest_policy:guestPolicy}:{}}}function retireAutonomousTurn(rawId,native,natural=!1){const pid=toPersonaId(rawId),turn=autonomousTurns.get(pid);if(!turn)return!1;autonomousTurns.delete(pid),turn.releaseTranscript?.(),clearInterval(turn.pollTimer),clearTimeout(turn.thoughtTimer),turn.live?.end(),nativeWorking(native)&&staleWorkingAt.set(rawId,Number.isInteger(native.step_count)?native.step_count:-1),rt.streamEnd(pid);if(!stopped&&!archived.has(rawId)){withdrawPermissionAsks(rawId,"the turn ended",turn.acp),syncTranscriptAppend(rawId),bumpWatchedPoll(pid),rt.sessionsChanged(0),refreshUsageWindows({acp:assistantAcps.get(rawId)??acpPool.forSession(rawId)});const hasGate=!!turn.gateRuleDenials?.length,followUps=[...turn.refusals||[],...hasGate?[formatGateRuleFollowUp(turn.gateRuleDenials)]:[]];natural&&!turn.pendingDetach&&followUps.length&&!cancelling.has(rawId)&&!activeTurns.has(pid)&&sendTurn(refusalFollowUpParams(rawId,pid,followUps,{isAsst:turn.acp?.isAsst||isAssistant(rawId),acp:turn.acp}),!0,hasGate?1:0).catch(err=>log(`agy refusal note (${pid}): ${err.message}`))}return want&&setImmediate(()=>{maybeExit()}),!0}
function calibrateTurnLive(rawId, turn, exported) {
  if (!turn?.live || turn.live.closed || !Number.isInteger(turn.exportedBaseMax)) return;
  try {
    let steps = exported?.steps;
    if (!steps && turn.liveSteps?.length > 0) {
      const delta = pollTurnExportDeltaSync(rawId, turn);
      if (delta) steps = delta.steps;
    }
    steps ??= exportedTranscriptOf(rawId).steps;
    if (turn.calibratedSteps?.deref() === steps) return;
    turn.calibratedSteps = new WeakRef(steps);
    const total = turnOutputTokensFromSteps(steps, turn.exportedBaseMax);
    if (total > 0) turn.live.calibrate(total);
  } catch {}
}function prepareLiveTurn(rawId,turn){turn.releaseTranscript=protectActiveTranscript(brainDirOf(rawId));const baseRaw=readTranscript(brainDirOf(rawId),!0),base=exportedTranscriptOf(rawId,baseRaw),curMax=maxStepIndex(base.steps),pending=unexportedTurns.get(rawId),priorPending=pending&&!pendingReplaced(pending,base.steps,curMax)?pending.steps:[],baseMax=maxStepIndex([...base.steps,...priorPending]);turn.base=priorPending.length?pending.base:base,turn.inputCount=explicitInputs([...turn.base.steps,...priorPending])+1,turn.priorPending=priorPending,turn.historySeq=priorPending.length>0?pending.seq:turn.seq,turn.exportedBaseMax=curMax,turn.wakeCheckedMax=curMax,turn.baseMaxIndex=baseMax,turn.nextStepIndex=baseMax+1,turn.startedIso=new Date().toISOString(),turn.liveSteps=[],turn.liveTextCommitted=!1,turn.activeThoughtStep=null,turn.pendingThought="",turn.liveToolsById=new Map,turn.nextToolNum=0;const rawCursor=!nativeCuts.has(rawId)&&!promptRetries.has(rawId)&&!promptNotices.has(rawId)&&!forkSeeds.has(rawId)?captureTranscriptCursor(baseRaw,0,0):null;turn.exportCursor=rawCursor&&!rawCursor.trailingSteps.length&&(rawCursor.windowBaseStepIndex===curMax||curMax===-1&&rawCursor.windowStartIndex===0)?rawCursor:null,turn.exportBaseInputs=explicitInputs(base.steps);const pid=toPersonaId(rawId);turn.live=trackTurnLive(pid,Date.parse(turn.startedIso)||Date.now())}
  function trackTurnLive(pid, startedAtMs) {
    return createTurnLiveTracker({
      startedAtMs, throttleMs: options.liveThrottleMs, heartbeatMs: options.liveHeartbeatMs,
      isWatching: () => rt.watching(pid), onEmit: live => rt.live(pid, live),
    });
  }

  function resumeBackgroundTurn(rawId, pid, turn) {
    if (turn.bgSettledIndex === undefined) return;
    commitLiveText(pid, turn);
    turn.streamingText = "";
    turn.lastBgReplyIndex = turn.bgSettledIndex;
    turn.bgSettledIndex = undefined;
    settledTurns.delete(rawId);
    writePrivate(brainDirOf(rawId), TURN_COMPLETION, "");
    turn.live = trackTurnLive(pid, turn.lastSessionUpdateAt);
    rt.sessionsChanged(0);
  }
  function liveUserInput(content, clientMsgId, createdAt, images) {
    return {
      type: "USER_INPUT", source: "USER_EXPLICIT", status: "DONE", created_at: createdAt,
      content, client_msg_id: clientMsgId,
      ...(images.length ? { media: images.map(({mimeType, data}) => ({mime_type: mimeType, data})) } : {}),
    };
  }
  function appendLiveInput(turn, input) {
    input.step_index = turn.nextStepIndex++;
    turn.liveSteps.push(input);
  }
  function finishSteerInputs(rawId, pid, turn) {
    if (!turn.deferredSteers?.length) return false;
    syncLiveWake(rawId, pid, turn);
    if (!turn.deferredSteers.length) return false;
    commitLiveText(pid, turn);
    for (const { input } of turn.deferredSteers) appendLiveInput(turn, input);
    return true;
  }function clearSessionReadFlights(rawId){for(const k of itemsFlights.keys())k.startsWith(`${rawId}:`)&&itemsFlights.delete(k);for(const k of prepareFlights.keys())k.startsWith(`${rawId}:`)&&prepareFlights.delete(k);cursorFlights.delete(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId)}function beginLiveTurn(rawId,pid,turn,images){if(missedWakes.delete(rawId),clearExportPoll(rawId),prepareLiveTurn(rawId,turn),(turn.userText||images.length)&&(appendLiveInput(turn,liveUserInput(turn.userText,turn.clientMsgId,turn.startedIso,images)),turn.clientMsgId)){for(sentMsgIds.set(`${rawId}:${turn.inputCount}`,{text:comparableInput(turn.userText),clientMsgId:turn.clientMsgId});sentMsgIds.size>512;)sentMsgIds.delete(sentMsgIds.keys().next().value);bumpSentMsgVersion(rawId)}promptFailures.delete(rawId),promptTurns.set(pid,turn),clearSessionReadFlights(rawId),rt.streamEnd(pid),syncTranscriptAppend(rawId),rt.sessionsChanged(0)}
  function rememberPromptNotice(rawId, turn, text, error) {
    const input = turn.liveSteps[0];
    if (input?.type !== "USER_INPUT") return false;
    const notice = { text, ts: new Date().toISOString(), error };
    // Replace the collection so cached transcript projections can see the new receipt.
    const receipts = new Map(promptNotices.get(rawId));
    receipts.set(turn.inputCount, { startedAt: Date.parse(turn.startedIso), text: comparableInput(turn.userText), notice });
    promptNotices.set(rawId, receipts);
    turn.liveSteps[0] = { ...input, prompt_notice: notice };
    return true;
  }
function withPromptNotices(rawId,steps){const receipts=promptNotices.get(rawId);if(!receipts)return steps;let inputs=0;return steps.map(step=>{if(!explicitInput(step))return step;const receipt=receipts.get(++inputs);return!receipt||!atOrAfter(Date.parse(step.created_at),receipt.startedAt)||Date.parse(step.created_at)>Date.parse(receipt.notice.ts)||comparableInput(cleanUserText(step.content))!==receipt.text?step:{...step,prompt_notice:receipt.notice}})}function promptWork(turn,exportedSteps){return!!(turn.streamingText.trim()||turn.toolActivity||exportedSteps.some(exportedWork))}function exportedWork(step){return step.type==="GENERIC"||step.type==="CHECKPOINT"||step.tool_calls?.length||step.type==="PLANNER_RESPONSE"&&typeof step.content=="string"&&step.content.trim()}function atOrAfter(at,bound){return at>=(at%1e3===0?Math.floor(bound/1e3)*1e3:bound)}function transient401(error){if(!error)return!1;const text=typeof error=="string"?error:`${error.message??error.error??""} ${error.code??""} ${error.turn_error??""} ${error.content??""} ${JSON.stringify(error.data??"")}`;return/\b401\b/.test(text)&&/\bUNAUTHENTICATED\b/i.test(text)&&/missing (?:the )?(?:required )?(?:authentication |auth )?credentials?\b/i.test(text)&&!SIGNED_OUT.test(text)}function withoutRetriedInputs(rawId,steps){const retries=promptRetries.get(rawId);if(!retries)return steps;const hidden=new Set;for(const retry of retries){let inputs=0,firstInput=!1;for(const step of steps){if(hidden.has(step))continue;const input=explicitInput(step);if(input&&inputs++,step.step_index<=retry.base||inputs<retry.inputCount)continue;const at=Date.parse(step.created_at);if(!Number.isNaN(at)&&(!atOrAfter(at,retry.startedAt)||at>retry.endedAt))break;if(input){if(comparableInput(cleanUserText(step.content))!==retry.text)break;if(firstInput){atOrAfter(at,retry.retriedAt)&&hidden.add(step);break}firstInput=!0}else{if(exportedWork(step))break;step.type==="ERROR_MESSAGE"&&at<=retry.retriedAt&&transient401(step)&&hidden.add(step)}}}return hidden.size?steps.filter(step=>!hidden.has(step)):steps}function promptSteps(rawId,turn){let inputs=0;return exportedTranscriptOf(rawId).steps.filter(step=>(explicitInput(step)&&inputs++,step.step_index>turn.exportedBaseMax&&(turn.priorPending.length?inputs===turn.inputCount:inputs<=turn.inputCount)))}const EMPTY_RESPONSE="No response returned. Please try again.";function emptyPrompt(turn,result,steps){return!isCompactCommand(turn.userText)&&result?.stopReason==="end_turn"&&turn.liveSteps[0]?.type==="USER_INPUT"&&!promptWork(turn,steps)&&!steps.some(step=>step.type==="ERROR_MESSAGE"||["ERROR","CANCELLED","CANCELED"].includes(step.status))}async function retryPrompt(acp,rawId,blocks,turn,{failure,result,cancelled,allowAuthRetry}){if(failure?.noPromptReplay||cancelled()||result?.stopReason==="cancelled"||promptWork(turn,[])||failure&&(!allowAuthRetry||!transient401(failure)))return;const steps=promptSteps(rawId,turn),last=steps.findLast(step=>["USER_INPUT","PLANNER_RESPONSE","GENERIC","ERROR_MESSAGE"].includes(step.type)),authRetry=allowAuthRetry&&(failure||last?.type==="ERROR_MESSAGE"&&atOrAfter(Date.parse(last.created_at),Date.parse(turn.startedIso))&&transient401(last));if(promptWork(turn,steps)||!authRetry&&!emptyPrompt(turn,result,steps))return;if(acp.closeError?.signInReplaced)return{failure:acp.closeError};const retry=new AbortController;turn.retry=retry;try{await delay(promptRetryDelayMs,void 0,{signal:retry.signal})}catch(err){if(!retry.signal.aborted)throw err}finally{turn.retry=void 0}if(retry.signal.aborted&&retry.signal.reason?.signInReplaced)return{failure:retry.signal.reason};if(acp.closeError?.signInReplaced)return{failure:acp.closeError};if(cancelled())return;const settled=promptSteps(rawId,turn);if(authRetry?promptWork(turn,settled):!emptyPrompt(turn,result,settled))return;const marker={base:turn.exportedBaseMax,inputCount:turn.inputCount,text:comparableInput(turn.userText),startedAt:Date.parse(turn.startedIso),retriedAt:Date.now(),endedAt:1/0},retries=promptRetries.get(rawId)??[];promptRetries.set(rawId,[...retries,marker]),turn.streamingText="",turn.activeThoughtStep=null,turn.pendingThought="";try{return{result:await acp.prompt(rawId,blocks)}}catch(err){return{failure:err}}finally{const ongoing=promptRetries.get(rawId);if(ongoing?.includes(marker))promptRetries.set(rawId,ongoing.map(entry=>entry===marker?{...marker,endedAt:Date.now()}:entry))}}function buildPromptBlocks(params,images){const blocks=[];if(typeof params.context=="string"&&params.context.trim()){const ctx=params.context.trim();blocks.push({type:"resource",resource:{uri:"persona-context:///snapshot.txt",mimeType:"text/plain",text:contextWrapped(ctx)?ctx:`<persona-context>
${ctx}
</persona-context>`}})}
  if (params.text) {
    const user = {type: "text", text: params.text};
    // agy keeps a request prefix in its compaction checkpoint. Put ordinary text first.
    // Slash-leading inputs keep their existing routing, including the workflow command ordering.
    if (blocks.length > 0 && typeof params.text === "string" && !params.text.trimStart().startsWith("/")) blocks.unshift(user);
    else blocks.push(user);
  }
  let refused=0;for(const img of images){if(!inspectImage(Buffer.from(img.data,"base64")).ok){refused++;continue}blocks.push({type:"image",data:img.data,mimeType:img.mime})}refused&&blocks.push({type:"text",text:`[${refused} attached picture${refused>1?"s were":" was"} incomplete or damaged and not sent; tell the user and go on without it]`});return blocks}
function send(params){return sendTurn(params,!1)}async function sendTurn(params,preserveLatest=!1,policyFollowUpCount=0){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId);brainCandidateCache.delete(rawId);if(rewinding.has(pid))throw new RpcError("The conversation is being rewound","rewind_busy");if(forking.has(pid))throw new RpcError("The conversation is being forked","fork_turn_running");if(archived.has(rawId))throw new Error("Antigravity session is closed");if(unreadableSessions.has(rawId)){const states=readConversationStatesChecked(),statesFailed=summaryReadFailure.count>0,unreadable=checkUnreadable(rawId,states,statesFailed);if(unreadable&&!statesFailed&&statPresence(join(agyDir,"conversations",`${rawId}.db`))>=0)throw new RpcError(unreadable.msg,"not_found",{delivered:"none",reason:"session_unreadable",retryable:!1})}const cwd=sessionCwds.get(rawId)||home,isAsst=isAssistant(rawId,params.assistant,cwd);if(params.origin===INBOX_ORIGIN&&!isAsst)throw new RpcError("Inbox session requires assistant mode",INBOX_POLICY_ERROR_CODE);const wantGuest=wantGuestOf(rawId,params.guest_policy,params.origin);if(wantGuest&&!isAsst)throw new RpcError("Guest session requires assistant mode",GUEST_POLICY_ERROR_CODE);if(wantGuest&&params.mode&&params.mode!=="default")throw new RpcError("Guest sessions only support default permission mode","invalid_permission_mode");if((isAsst&&!isAssistant(rawId)||params.origin!==void 0&&(params.origin===INBOX_ORIGIN)!==isInboxSession(rawId)||params.guest_policy!==void 0&&!isGuestSession(rawId)||params.restart_worker===!0)&&(hasLiveWork(pid)||nativeWorking(nativeStateOf(rawId))))throw new RpcError("Antigravity session is busy","busy");const{hasPolicy,policy:requestedPolicy}=validatePolicyParam(params);let prevPolicy="";try{prevPolicy=readPolicy(policyRoot,rawId)}catch(err){if(hasPolicy||personaSessions.has(rawId))throw new RpcError(`Failed to read supervision policy: ${err.message}`,SUPERVISION_ERROR_CODE)}const expectedPolicy=personaSessions.get(rawId)?.supervision_policy;if(!hasPolicy&&expectedPolicy&&policyHash(prevPolicy)!==expectedPolicy)throw new RpcError("The persisted supervision policy changed; the node must supply the current policy",SUPERVISION_ERROR_CODE);const nextPolicy=hasPolicy?requestedPolicy:resolveResumePolicy(rawId,prevPolicy,params?.supervision_role);hasPolicy&&requestedPolicy&&rememberPolicyTemplate(requestedPolicy,params?.supervision_role);if(hasPolicy&&nextPolicy!==prevPolicy&&(hasLiveWork(pid)||nativeWorking(nativeStateOf(rawId))))throw new RpcError("Wait for the current turn to finish before changing supervision policy","busy");isAsst||markPersonaDriven(rawId),retireAutonomousTurn(rawId);const entry={params,cwd,isAsst,hasPolicy,prevPolicy,nextPolicy,preserveLatest,policyFollowUpCount,queueText:params.text||"",images:Array.isArray(params.images)?params.images.filter(img=>typeof img?.data=="string"&&img.data).map(img=>({mime:img.media_type||img.mime||"image/png",data:img.data})):[]};if(activeTurns.has(pid)){const runner=activeTurns.get(pid);if((params.steer===!0||runner.turn?.compactionContinued===!0||runner.turn?.bgSettledIndex!==void 0)&&!runner.turn?.cancelled&&!cancelling.has(rawId)&&!queuedTurns.get(pid)?.length&&!permissionAsks.get(rawId)?.size&&!isCompactCommand(cleanUserText(params.text||""))&&optionsMatchActiveTurn(rawId,runner,entry)){if(typeof runner?.steer=="function")return runner.steer(entry),{};if(runner?.setupPending)return runner.pendingSteers.push(entry),{}}let queue=queuedTurns.get(pid);return queue||queuedTurns.set(pid,queue=[]),queue.push(entry),rt.sessionsChanged(0),{queued:!0}}const ready=new Promise((resolve2,reject)=>Object.assign(entry,{resolve:resolve2,reject})),runner={};return activeTurns.set(pid,runner),runner.promise=runQueue(rawId,pid,runner,entry),rt.sessionsChanged(0),ready}async function runQueue(rawId,pid,runner,first){let entry=first;try{for(;entry;){try{await runTurn(rawId,pid,runner,entry)}catch(err){entry.reject?.(err),log(`agy prompt error (${pid}): ${err.message}`)}if(stopped||archived.has(rawId))break;if(unreadableSessions.has(rawId)){queuedTurns.delete(pid);break}syncTranscriptAppend(rawId);const done=runner.turn;if(done&&!done.cancelled&&!done.pendingDetach&&!done.failed&&!cancelling.has(rawId)){const usedPolicy=entry.policyFollowUpCount||0,canPolicy=!!done.gateRuleDenials?.length&&usedPolicy<MAX_GATE_RULE_FOLLOW_UPS,followUps=[...done.refusals||[],...canPolicy?[formatGateRuleFollowUp(done.gateRuleDenials)]:[]];if(followUps.length){entry={params:refusalFollowUpParams(rawId,pid,followUps,{isAsst:entry.isAsst,params:entry.params,acp:runner.acp}),cwd:entry.cwd,isAsst:entry.isAsst,hasPolicy:!1,prevPolicy:entry.nextPolicy,nextPolicy:entry.nextPolicy,preserveLatest:!0,policyFollowUpCount:usedPolicy+(canPolicy?1:0),queueText:"",images:[]};continue}}const queue=queuedTurns.get(pid);entry=queue?.shift(),entry&&(entry.fromQueue=!0,queue.length===0&&queuedTurns.delete(pid),rt.sessionsChanged(0))}}finally{activeTurns.get(pid)===runner&&(activeTurns.delete(pid),cancelling.delete(rawId),runner.hadTurn&&completedTurns.add(pid),syncTranscriptAppend(rawId),bumpWatchedPoll(pid),rt.sessionsChanged(0),runner.exportPoll&&scheduleExportPoll(rawId,...runner.exportPoll)),(pendingSharedStarts.size||runner.acp&&(acpPool.isSuperseded(runner.acp.poolKey,runner.acp)||staleReason(runner.acp)))&&queueMicrotask(reapAssistants),want&&maybeExit()}}async function runTurn(rawId,pid,runner,entry){const{params,images,cwd,isAsst,hasPolicy,prevPolicy,resolve:readyResolve,reject:readyReject}=entry;let{nextPolicy}=entry;const blocks=buildPromptBlocks(params,images);const userText = cleanUserText(params.text || "");
const compaction = isCompactCommand(userText) ? { state: "running", started_at: new Date().toISOString() } : undefined;
const turn={seq:nextTurnSeq++,historySeq:void 0,userText,compaction,clientMsgId:typeof params.client_msg_id=="string"&&params.client_msg_id?params.client_msg_id:void 0,streamingText:"",liveSteps:[],activeThoughtStep:null,pendingThought:"",liveToolsById:new Map,nextToolNum:0,thoughtTimer:void 0,priorPending:[],exportedBaseMax:void 0,baseMaxIndex:void 0,nextStepIndex:void 0,startedIso:"",failed:!1,newMessage:!1,startedAt:Date.now(),lastSessionUpdateAt:Date.now(),bgSettledIndex:void 0,pollTimer:void 0,cancelled:!1};runner.turn=turn,runner.acp=void 0,runner.exportPoll=void 0,runner.setupPending=!0,runner.pendingSteers=[],runner.activeIsAsst=isAsst,runner.activePolicy=nextPolicy,runner.activeChannelKey=params.channel?normalizeChannel(params.channel,providerEnv,agyDir).key:(isAsst?assistantAcps.get(rawId)?.channelSpec?.key:acpPool.sessionPools.has(rawId)?acpPool.forSession(rawId)?.channelSpec?.key:void 0)||(personaSessions.get(rawId)?.channel?normalizeChannel(personaSessions.get(rawId).channel,providerEnv,agyDir).key:defaultChannel.key),runner.activeGuest=!1,runner.activeInbox=!1,runner.activeGuestPolicyKey="",runner.activeInboxPolicyKey="",runner.activeModel=params.model||sessionModels.get(rawId)||readStoredModel(rawId)||configuredModel()||"",runner.activeMode=params.mode||effectiveModeOf(rawId),runner.activeEffort=params.effort||readStoredMode(rawId)?.effort||"";try{const g=wantGuestOf(rawId,params.guest_policy,params.origin),i=!g&&(params.origin!==void 0?params.origin===INBOX_ORIGIN:isInboxSession(rawId));runner.activeGuest=g,runner.activeInbox=i,g&&(runner.activeGuestPolicyKey=JSON.stringify(normalizeGuestPolicy(params.guest_policy??guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy))),i&&(runner.activeInboxPolicyKey=JSON.stringify(normalizeInboxPolicy(params.inbox_policy??inboxSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.inbox_policy,agyDir,home)))}catch{}try{runner.activeOrchestrator=validateOrchestratorParam(params.orchestrator)}catch{runner.activeOrchestrator={planner:"",executor:""}}let wasCancelled=!1;try{const isCompact=!!turn.compaction;let prepared=!1,earlyPrepared=!1,compactPrompted=!1,compactErr="";const startLive=()=>{cancelling.delete(rawId),staleWorkingAt.delete(rawId),completedTurns.delete(pid),settledTurns.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),writePrivate(brainDirOf(rawId),TURN_COMPLETION,""),beginLiveTurn(rawId,pid,turn,blocks.filter(block=>block.type==="image"))};let acp;try{await checkCredentials();if(stopped||turn.cancelled||archived.has(rawId)){readyResolve?.();return}acp=acpFor(rawId,isAsst,params.env,params.channel,cwd,{origin:params.origin,inboxPolicy:params.inbox_policy,guestPolicy:params.guest_policy,restartWorker:params.restart_worker===!0,markLatest:!entry.preserveLatest})}catch(err){turn.failed=!0,!readyResolve&&!stopped&&!turn.cancelled&&!archived.has(rawId)&&!cancelling.has(rawId)&&(promptFailures.set(rawId,{input:inputKey(rawId),fields:{turn_error:err.message,turn_error_after_work:!1}}),rt.sessionsChanged(0));throw err}runner.acp=acp,runner.activeChannelKey=acp.channelSpec?.key||runner.activeChannelKey,runner.activeGuest=!!acp.guest,runner.activeInbox=!!acp.inbox,runner.activeGuestPolicyKey=acp.guest?acp.guestPolicyKey:"",runner.activeInboxPolicyKey=acp.inbox?acp.inboxPolicyKey:"";let retireUnreadable=!1,markedUnreadable=!1;try{entry.fromQueue&&!acp.guest&&!acp.inbox&&(!hasPolicy||nextPolicy===prevPolicy)&&!stopped&&!turn.cancelled&&!archived.has(rawId)&&(startLive(),earlyPrepared=!0);await busyCall(acp,async()=>{if(stopped||turn.cancelled||archived.has(rawId)){readyResolve?.();return}if(!readyResolve&&!hasPolicy)try{nextPolicy=resolveResumePolicy(rawId,readPolicy(policyRoot,rawId),params?.supervision_role),runner.activePolicy=nextPolicy}catch{}const cancelled=()=>turn.cancelled||stopped||archived.has(rawId);let retried=!1,steered=!1;for(let attempt=0;;attempt++){let resumed=!1;try{const runSetup=async()=>{resumed=!1;if(acp.guest&&!isAttestedGuestAcp(acp)&&(typeof params.guest_token!="string"||!SAFE_TOKEN_RE.test(params.guest_token))){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest worker requires valid guest_token attestation",GUEST_POLICY_ERROR_CODE)}if(acp.inbox&&!isAttestedInboxAcp(acp)&&(typeof params.origin_token!="string"||!SAFE_TOKEN_RE.test(params.origin_token))){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Inbox worker requires valid origin_token attestation",INBOX_POLICY_ERROR_CODE)}try{await acp.ensureStarted(),!acp.guest&&nextPolicy&&requireAdditionalDirectories(acp);if(acp.guest&&!isAttestedGuestAcp(acp)){if(!acp.proc||!acp.proc.pid||typeof params.guest_token!="string"||!SAFE_TOKEN_RE.test(params.guest_token))throw new RpcError("Guest worker requires valid guest_token attestation",GUEST_POLICY_ERROR_CODE);const gp=guestPolicyFor(rawId,params.guest_policy);if(!gp)throw new RpcError("Guest session requires a valid guest_policy",GUEST_POLICY_ERROR_CODE);const procBefore=acp.proc,pidBefore=procBefore.pid;await rt.attestGuest({session_id:pid,kind:gp.kind,tools:gp.tools,guest_token:params.guest_token,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Guest worker exited or changed during guest attestation",GUEST_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore),guestSessions.set(rawId,{policy:gp,rawPolicy:params.guest_policy??guestSessions.get(rawId)?.rawPolicy??gp,settingsPath:acp.inboxSettingsPath})}if(acp.inbox&&!isAttestedInboxAcp(acp)){if(!acp.proc||!acp.proc.pid||typeof params.origin_token!="string"||!SAFE_TOKEN_RE.test(params.origin_token))throw new RpcError("Inbox worker requires valid origin_token attestation",INBOX_POLICY_ERROR_CODE);const procBefore=acp.proc,pidBefore=procBefore.pid,originToken=params.origin_token;params.origin_token="";await rt.attestOrigin({session_id:pid,origin:INBOX_ORIGIN,origin_token:originToken,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Inbox worker exited or changed during origin attestation",INBOX_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore)}acp.inbox&&(params.origin_token="")}catch(err){if(acp.inbox&&!isAttestedInboxAcp(acp)||acp.guest&&!isAttestedGuestAcp(acp))await retireAssistantAcp(acp,void 0,"attestation_failed");throw err}let extraDirs=[];if(!acp.guest&&(nextPolicy||prevPolicy)){const dir=syncPolicy(policyRoot,rawId,nextPolicy,void 0,{role:params?.supervision_role||readPolicyMeta(policyRoot,rawId)?.role||""});dir&&(extraDirs=[dir])}const storedModel=params.model?void 0:readStoredModel(rawId),previousModel=storedModel||(params.model?void 0:sessionModels.get(rawId)),previousEffort=readStoredMode(rawId)?.effort,reloaded=await loadSession(acp,rawId,cwd,await mcpServersFor(pid,acp.isAsst,!!acp.guest),extraDirs);if(cancelled())return;resumed=!0,unreadableSessions.delete(rawId);const modeInfo=readStoredMode(rawId),settingsMode=!acp.inbox&&!acp.guest&&!params.mode&&modeInfo?.modeSource==="settings",explicitMode=!params.mode&&modeInfo?.modeSource==="explicit"&&modeInfo.requestedMode&&(modeInfo.requestedMode!==modeInfo.mode||reloaded||modeInfo.nativeMode!==personaModeToAgy(modeInfo.requestedMode))?modeInfo.requestedMode:void 0,forkInfo=pendingForkApply(rawId,params.model,params.effort),loaded=acp.loadedSessions.get(rawId),canApplyDefault=!forkInfo.model&&!storedModel&&!loaded?.modelReady&&!nativeWorking(withoutStaleWorking(rawId,readConversationStates().get(rawId)));let rememberedModel=reloaded&&!forkInfo.model?previousModel:void 0;if(reloaded&&canApplyDefault&&!rememberedModel){const recorded=summarizeTranscript(rawId,exportedTranscriptOf(rawId)).usage?.model?.toLowerCase();recorded&&(rememberedModel=catalog.find(entry2=>entry2.id.toLowerCase()===recorded||entry2.name.toLowerCase()===recorded)?.id)}const restoredModel=reloaded&&personaSessions.has(rawId)||rememberedModel!==sessionModels.get(rawId)?rememberedModel:void 0,resumeModel=canApplyDefault&&!rememberedModel?configuredModel():void 0;try{await applySessionOptions(acp,rawId,{model:forkInfo.model||restoredModel||resumeModel,permission_mode:params.mode||(settingsMode?configuredMode():explicitMode),effort:forkInfo.effort||(reloaded&&personaSessions.has(rawId)&&!forkInfo.hadFork&&!params.model?previousEffort:void 0),orchestrator:params.orchestrator,settings_mode:settingsMode,resume_model:!!resumeModel,restored_model:!!restoredModel&&!personaSessions.get(rawId)?.awaiting_first_message})}catch(err){throw err&&typeof err=="object"&&(err._fork=forkInfo),err}forkInfo.hadFork&&forkOptions.delete(rawId),persistSessionMode(rawId)};try{await retryStaleModels(acp,runSetup)}catch(err){const stage=!cancelled()&&recoverForkOption(rawId,err);if(stage==="model")await retryStaleModels(acp,runSetup);else if(stage==="effort")persistSessionMode(rawId),rt.sessionsChanged();else throw err}if(cancelled()){readyResolve?.();return}prepared||(earlyPrepared||startLive(),turn.pollTimer=setInterval(() => {
    if (turn.liveSteps.length > 0 && !backgroundWaitTurnIdle(turn, { graceMs: bgWaitGraceMs })) {
      const delta = pollTurnExportDeltaSync(rawId, turn);
      if (delta) {
        calibrateTurnLive(rawId, turn, { steps: delta.steps });
        syncLiveWake(rawId, pid, turn, false, { exported: { steps: delta.steps } }, turn.exportBaseInputs);
        if (observePromptReport(rawId, delta.steps) && !turn.pendingDetach) acp.setPromptPaused(rawId, false);
        syncTranscriptAppend(rawId);
        settleCompactionTurn(rawId, pid, turn, delta.steps);
        quietSettleDue(turn)&&Date.now()-(turn.quietCheckedAt??0)>=6e4&&(turn.quietCheckedAt=Date.now(),settleQuietTurn(rawId,turn,readTurnExport(rawId)));
        return;
      }
    }
    const snapshot = readTurnExport(rawId);
    calibrateTurnLive(rawId, turn, snapshot.exported);
    syncLiveWake(rawId, pid, turn, false, snapshot);
    maybePollBackgroundWait(rawId, turn, acp, snapshot);
    settleCompactionTurn(rawId, pid, turn, snapshot.exported.steps);
  }, exportPollMs),turn.pollTimer.unref?.(),prepared=!0),acp.isAsst&&acp.proc?.pid&&(!acp.inbox||isAttestedInboxAcp(acp))&&(!acp.guest||isAttestedGuestAcp(acp))&&rt.assistantPid(pid,acp.proc.pid),deferredStarts.delete(rawId),persistPersonaSession(rawId,{awaiting_first_message:!1,supervision_policy:policyHash(nextPolicy),origin:acp.inbox?INBOX_ORIGIN:"",inbox_policy:acp.inbox?params.inbox_policy??inboxSessions.get(rawId)?.rawPolicy:void 0,guest_policy:acp.guest?params.guest_policy??guestSessions.get(rawId)?.rawPolicy:void 0}),readyResolve?.(),isCompact&&(compactPrompted=!0);const steeredPromises=[],steerAbort=new AbortController,promptProc=acp.proc;runner.activeModel=sessionModels.get(rawId)||runner.activeModel;runner.activeMode=effectiveModeOf(rawId);runner.activeEffort=params.effort||readStoredMode(rawId)?.effort||"";runner.activeOrchestrator=validateOrchestratorParam(params.orchestrator);runner.steer = steerEntry => {
    const steerBlocks = buildPromptBlocks(steerEntry.params, steerEntry.images);
    const images = steerBlocks.filter(block => block.type === "image");
    const text = cleanUserText(steerEntry.params.text || "");
    const clientMsgId = typeof steerEntry.params.client_msg_id === "string" && steerEntry.params.client_msg_id || undefined;
    const next = acp.prompt(rawId, steerBlocks, {
      signal: steerAbort.signal, cancelled, expectedProc: promptProc,
      onSent: () => {
        steered = true;
        turn.inputCount++;
        turn.lastSessionUpdateAt = Date.now();
        resumeBackgroundTurn(rawId, pid, turn);
        if (text || images.length) {
          const input = liveUserInput(text, clientMsgId, new Date().toISOString(), images);
          input.steered = true;
          if (clientMsgId) {
            sentMsgIds.set(rawId + ":" + turn.inputCount, { text: comparableInput(text), clientMsgId });
            if (sentMsgIds.size > 512) sentMsgIds.delete(sentMsgIds.keys().next().value);
          }
          recordSteeredInput(rawId, turn.inputCount, text, clientMsgId);
          // ACP receives the write before it finishes the preceding reply. Use the exported input as the boundary.
          if (turn.deferredSteers?.length || (!turn.liveTextCommitted && turn.streamingText.trim())) {
            (turn.deferredSteers ??= []).push({ ordinal: turn.inputCount, input });
          } else {
            appendLiveInput(turn, input);
            syncTranscriptAppend(rawId);
          }
        }
      },
    });
    next.catch(() => {});
    steeredPromises.push(next);
  };let result,failure;try{const firstPrompt=acp.prompt(rawId,blocks,{cancelled});firstPrompt.catch(()=>{}),runner.setupPending=!1;const bufferedList=runner.pendingSteers.splice(0);for(let i=0;i<bufferedList.length;i++){if(!optionsMatchActiveTurn(rawId,runner,bufferedList[i])){queuedTurns.set(pid,[...bufferedList.slice(i),...queuedTurns.get(pid)||[]]),rt.sessionsChanged(0);break}runner.steer(bufferedList[i])}for(result=await firstPrompt;steeredPromises.length>0&&!cancelled();)result=await steeredPromises.shift()}catch(err){failure=err}finally{runner.steer=null,runner.setupPending=!1;const draining=steeredPromises.splice(0);if(draining.length>0)if(stopped||failure?.promptInactive||!acp.proc||acp.proc!==promptProc)steerAbort.abort(failure||new Error("steered prompt aborted"));else if(!(await waitBounded(Promise.allSettled(draining),Math.max(1,Math.min(interruptSettleMs,2e3)))))steerAbort.abort(new Error("steered prompt drain timed out")),turn.stalled=!0,acp.stalledSequence=acp.sequence}const retry=steered?void 0:await retryPrompt(acp,rawId,blocks,turn,{failure,result,cancelled,allowAuthRetry:attempt===0});if(cancelled())return;if(retry){if(retried=!0,retry.failure)throw retry.failure;if(result=retry.result,emptyPrompt(turn,result,promptSteps(rawId,turn)))throw turn.emptyResponse=!0,new Error(EMPTY_RESPONSE)}else if(failure)throw failure;const streamed=streamedErrorInfo(turn.streamingText);if(streamed)throw turn.streamingText="",turn.streamedError=streamed,new Error(streamed.turn_error);return result?.stopReason==="cancelled"&&(!turn.cancelled&&!cancelling.has(rawId)&&turn.gateRuleDenials?.length?turn.gateStopped=!0:turn.cancelled=!0),result}catch(err){const unreadableStates=err?.invalidSession&&!prepared&&!cancelled()?readConversationStatesChecked():null,unreadableFailed=summaryReadFailure.count>0;let fallbackMs=0;if(unreadableStates&&!resumed&&!createdAt.has(rawId)){const logs=join(brainDirOf(rawId),".system_generated","logs");fallbackMs=Math.max(fileMtimeMs(join(logs,"transcript_full.jsonl")),fileMtimeMs(join(logs,"transcript.jsonl")))||fileMtimeMs(brainDirOf(rawId))}const localMissing=!!unreadableStates&&!resumed&&localDbAbsent(rawId,unreadableStates,unreadableFailed,!1,!0,void 0,void 0,fallbackMs);if(!err?.invalidSession||attempt>0||localMissing||retried||steered||cancelled()){if(err?.invalidSession&&(attempt>0||localMissing)&&!prepared&&!cancelled()){putLru(unreadableSessions,rawId,unreadableStateOf(rawId,unreadableStates,unreadableFailed,err.message),512),deferredStarts.delete(rawId),turn.discardPending=!0,retireUnreadable=!!acp.isAsst,markedUnreadable=!0;throw new RpcError(err.message,"not_found",{delivered:"none",reason:"session_unreadable",retryable:!1})}throw err}}}})}catch(err){if(retireUnreadable&&acp?.isAsst)try{await retireAssistantAcp(acp,void 0,"session_unreadable")}catch{}if(markedUnreadable&&!stopped)rt.sessionsChanged();if(isCompact&&(compactErr=err?.message||"Compaction failed"),readyReject?.(err),!prepared&&hasPolicy&&nextPolicy!==prevPolicy)try{syncPolicy(policyRoot,rawId,prevPolicy)}catch{}turn.failed=!0,turn.inactive=err.promptInactive===!0,turn.signInReplaced=err?.signInReplaced===!0,turn.inactive&&(acp.stalledSequence=acp.sequence),turn.signInReplaced||noteAccountTrouble(acp,turn.streamedError||err),(prepared||!readyResolve)&&!stopped&&!turn.cancelled&&!turn.pendingDetach&&!cancelling.has(rawId)&&!isInterruptedErrorText(err.message)&&promptFailures.set(rawId,{input:inputKey(rawId),fields:{turn_error:err.message,...turn.signInReplaced||/^agy acp exited \((?:0|SIGTERM|SIGKILL)\)$/.test(err.message||"")?{turn_error_kind:"stopped"}:turn.streamedError?{...turn.streamedError.turn_error_kind?{turn_error_kind:turn.streamedError.turn_error_kind}:{},...turn.streamedError.turn_error_code?{turn_error_code:turn.streamedError.turn_error_code}:{},...turn.streamedError.turn_error_resets_at?{turn_error_resets_at:turn.streamedError.turn_error_resets_at}:{}}:{},turn_error_after_work:promptWork(turn,[])}}),log(`agy prompt error (${pid}): ${err.message}`)}finally{try{
    if (compactPrompted) acp.invalidateMcp(rawId);
    if(clearTimeout(turn.thoughtTimer),turn.thoughtTimer=void 0,clearInterval(turn.pollTimer),wasCancelled=turn.cancelled||cancelling.has(rawId),(promptTurns.get(pid)===turn||activeTurns.get(pid)?.turn===turn)&&cancelling.delete(rawId),((wasCancelled||turn.gateStopped||turn.inactive)&&turn.exportedBaseMax!==void 0||turn.signInReplaced)){const count=readConversationStates().get(rawId)?.step_count;staleWorkingAt.set(rawId,Number.isInteger(count)?count:-1)}withdrawPermissionAsks(rawId,"the turn ended");const missingSteers=!stopped&&!archived.has(rawId)&&finishSteerInputs(rawId,pid,turn);const expectReply=!!turn.streamingText.trim(),rollbackEarly=earlyPrepared&&!prepared;rollbackEarly&&(turn.liveSteps.length=0,turn.clientMsgId&&sentMsgIds.get(`${rawId}:${turn.inputCount}`)?.clientMsgId===turn.clientMsgId&&(sentMsgIds.delete(`${rawId}:${turn.inputCount}`),bumpSentMsgVersion(rawId)));let awaitExport=!1;if(!rollbackEarly&&!stopped&&!archived.has(rawId)&&turn.exportedBaseMax!==void 0){const notice=turn.streamedError?`API Error: ${turn.streamedError.turn_error}`:wasCancelled&&!expectReply&&!turn.pendingDetach?"\u5DF2\u4E2D\u65AD":turn.emptyResponse?`API Error: ${EMPTY_RESPONSE}`:!wasCancelled&&!turn.pendingDetach&&!turn.failed&&turn.gateRuleDenials?.length&&(entry.policyFollowUpCount||0)>=MAX_GATE_RULE_FOLLOW_UPS&&!turn.repliedAfterGateRule?formatGateRuleNotice(turn.gateRuleDenials):"",recorded=notice&&rememberPromptNotice(rawId,turn,notice,turn.streamedError),keepPartial=wasCancelled&&expectReply&&!turn.pendingDetach,keepPrior=!recorded&&!keepPartial&&(wasCancelled||turn.failed)&&turn.priorPending.length>0;if(recorded||keepPartial||!wasCancelled&&!turn.failed){const exported=exportedTranscriptOf(rawId);
        if (acp.verifyPersonaMcp && exported.steps.findLast(step => step.type === "CHECKPOINT")?.step_index > turn.exportedBaseMax) {
          acp.invalidateMcp(rawId);
        }
        const curMax=maxStepIndex(exported.steps),exportedReply=expectReply&&exportedHasReply(exported.steps,turn.exportedBaseMax,turn.streamingText,turn.inputCount,!0)?exported.steps.findLast(step=>["USER_INPUT","PLANNER_RESPONSE","GENERIC","ERROR_MESSAGE"].includes(step?.type))?.step_index:void 0;let replyIndex;if((!(recorded||missingSteers)||explicitInputs(exported.steps)>=turn.inputCount)&&curMax>turn.exportedBaseMax&&(!expectReply||exportedHasReply(exported.steps,turn.exportedBaseMax,turn.streamingText,turn.inputCount))){
          unexportedTurns.delete(rawId);
          // A native export can renumber the live items. Deliver the reply under
          // the current watch history before the export replaces that projection.
          if (expectReply && !recorded && !wasCancelled && !turn.failed && !turn.pendingDetach &&
              promptTurns.get(pid) === turn && rt.watching(pid) && appendLiveText(turn)) {
            syncTranscriptAppend(rawId);
          }
          replyIndex = exported.steps.findLast(step => ["USER_INPUT", "PLANNER_RESPONSE", "GENERIC", "ERROR_MESSAGE"].includes(step?.type))?.step_index;
        }else{const settled=[...turn.priorPending,...turn.liveSteps];expectReply&&(turn.liveTextCommitted?replyIndex=settled.findLast(step=>step?.type==="PLANNER_RESPONSE")?.step_index:(settled.push({step_index:Math.max(curMax,settled.length?maxStepIndex(settled):turn.baseMaxIndex)+1,type:"PLANNER_RESPONSE",source:"MODEL",status:"DONE",created_at:new Date().toISOString(),content:turn.streamingText.trim()}),replyIndex=settled.at(-1)?.step_index)),settled.length&&(unexportedTurns.set(rawId,{base:turn.base,baseMaxIndex:turn.exportedBaseMax,seq:turn.historySeq??turn.seq,steps:settled,hasReply:expectReply,replyText:turn.streamingText,inputCount:turn.inputCount,waitForInput:recorded||missingSteers,expiresAt:Date.now()+exportSettleTimeoutMs}),awaitExport=!0)}!recorded&&!wasCancelled&&!turn.failed&&rememberSettledTurn(rawId,turn,expectReply?exportedReply!==void 0?exported:null:exported,exportedReply??replyIndex)}else if(keepPrior){const exported=exportedTranscriptOf(rawId),curMax=maxStepIndex(exported.steps);curMax<=turn.exportedBaseMax&&(unexportedTurns.set(rawId,{base:turn.base,baseMaxIndex:turn.exportedBaseMax,seq:turn.historySeq??turn.seq,steps:turn.priorPending,hasReply:!1,replyText:"",inputCount:turn.inputCount-1,waitForInput:!1,expiresAt:Date.now()+exportSettleTimeoutMs}),awaitExport=!0)}}promptTurns.get(pid)===turn&&(promptTurns.delete(pid),turn.live?.end(),rt.streamEnd(pid)),rollbackEarly&&!stopped&&!archived.has(rawId)&&syncTranscriptAppend(rawId),(prepared||!readyResolve)&&(runner.hadTurn=!0),awaitExport&&(runner.exportPoll=[turn.exportedBaseMax,expectReply])}finally{turn.releaseTranscript?.(),compactPrompted&&!stopped&&!Number.isInteger(turn.compactionCheckpoint)&&rt.compactionSettled(pid,compactErr||(wasCancelled||archived.has(rawId)?"Compaction cancelled":turn.failed?"Compaction failed":void 0)),persistSessionMode(rawId),persistSessionModel(rawId),!stopped&&(turn.inactive||turn.stalled)&&acp.proc&&acp.sequence===acp.stalledSequence&&setImmediate(()=>{replaceStalledAcp(acp,0).catch(()=>{})}),!stopped&&!turn.inactive&&!turn.stalled&&!turn.signInReplaced&&turn.exportedBaseMax!==void 0&&(refreshUsageWindows({acp}),setImmediate(()=>{!stopped&&!activeTurns.has(pid)&&readNativeError(rawId)}))}}}finally{runner.setupPending=!1;if(runner.pendingSteers?.length){const undelivered=runner.pendingSteers.splice(0);!stopped&&!archived.has(rawId)&&!turn.discardPending&&(queuedTurns.set(pid,[...undelivered,...queuedTurns.get(pid)||[]]),rt.sessionsChanged(0))}(promptTurns.get(pid)===turn||activeTurns.get(pid)?.turn===turn)&&cancelling.delete(rawId)}}function getQueue(pid){const queue=queuedTurns.get(pid);if(!queue?.length)throw new RpcError("Nothing is queued for the conversation","nothing_queued");return queue}function editQueue({session_id,keep}){const pid=toPersonaId(ownedId(session_id)),queued=getQueue(pid),indexes=keep??[];if(!Array.isArray(indexes)||new Set(indexes).size!==indexes.length||indexes.some(index=>!Number.isInteger(index)||index<0||index>=queued.length))throw new RpcError("The queue changed meanwhile: look again","queue_changed");const queue=queued.map(entry=>entry.queueText),images=queued.map(entry=>entry.images.length?entry.images:null);return indexes.length?queuedTurns.set(pid,indexes.map(index=>queued[index])):queuedTurns.delete(pid),rt.sessionsChanged(0),{queue,...images.some(Boolean)?{images}:{}}}async function sendNow({session_id}){const rawId=ownedId(session_id),pid=toPersonaId(rawId),queue=getQueue(pid),runner=activeTurns.get(pid),head=queue[0];if(head&&typeof runner?.steer=="function"&&!runner.turn?.cancelled&&!cancelling.has(rawId)&&!permissionAsks.get(rawId)?.size&&!isCompactCommand(cleanUserText(head.params?.text||""))&&optionsMatchActiveTurn(rawId,runner,head)){queue.shift(),queue.length===0&&queuedTurns.delete(pid),runner.steer(head),rt.sessionsChanged(0);return}const running=runner?.turn;running&&await cancelPrompt(rawId,running),rt.sessionsChanged(0)}async function cancelPrompt(rawId,running){selfCancels.set(rawId,Date.now()),running&&(cancelling.add(rawId),running.cancelled=!0,running.retry?.abort()),withdrawPermissionAsks(rawId,"interrupted"),await acpOf(rawId)?.cancel(rawId,"cancel_turn")}async function cancelTurn(rawId){const pid=toPersonaId(rawId),autonomous=autonomousTurns.has(pid)&&retireAutonomousTurn(rawId,readConversationStates().get(rawId));autonomous&&cancelling.add(rawId);const runner=activeTurns.get(pid);runner?.turn&&(runner.turn.discardPending=!0),runner?.pendingSteers&&(runner.pendingSteers.length=0),queuedTurns.delete(pid)&&rt.sessionsChanged(0);try{return await cancelPrompt(rawId,runner?.turn),runner}finally{autonomous&&!activeTurns.has(pid)&&cancelling.delete(rawId)}}async function interrupt(params){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId);if(rewinding.has(pid))throw new RpcError("The conversation is being rewound","busy");if(forking.has(pid))throw new RpcError("The conversation is being forked","busy");const hadQueued=queuedTurns.has(pid),autonomous=autonomousTurns.has(pid),hadNative=nativeWorking(withoutStaleWorking(rawId,readConversationStates().get(rawId))),running=await cancelTurn(rawId);if(!running?.promise){if(hadNative){const native=withoutStaleWorking(rawId,readConversationStates().get(rawId));nativeWorking(native)&&(staleWorkingAt.set(rawId,Number.isInteger(native.step_count)?native.step_count:-1),rt.sessionsChanged(0));return{settled:!0}}if(!hadQueued&&!autonomous){const native=withoutStaleWorking(rawId,readConversationStates().get(rawId)),bg=sessionBackground(rawId,exportedTranscriptOf(rawId).steps,native,"");if(bg.background?.length)throw new RpcError("This turn had already ended, so nothing was interrupted. Its background work is still running; stop it in the terminal on that computer.","turn_over_background",{delivered:"none"})}return}let timer;const ended=await Promise.race([running.promise.then(()=>!0,()=>!0),new Promise(resolve2=>{timer=setTimeout(()=>resolve2(!1),interruptSettleMs)})]);return clearTimeout(timer),ended&&!activeTurns.has(pid)?{settled:!0}:void 0}async function rename(params){const rawId=ownedId(params.session_id);brainCandidateCache.delete(rawId),typeof params.title=="string"&&params.title.trim()&&(sessionTitles.set(rawId,params.title.trim()),persistPersonaSession(rawId),rt.sessionsChanged())}async function close(params){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId),acp=acpOf(rawId);brainCandidateCache.delete(rawId);if(forking.has(pid))throw new RpcError("The conversation is being forked","fork_turn_running");if(rewinding.has(pid))throw new RpcError("The conversation is being rewound","busy");persistPersonaSession(rawId,{closed:!0,deferred:!1}),archived.add(rawId),unreadableSessions.delete(rawId),sentMsgVersions.delete(rawId),deferredStarts.delete(rawId),missedWakes.delete(rawId),forkSeeds.delete(rawId),forkOptions.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),deleteListSummary(rawId),clearSummaryLag(rawId),clearWatchedPoll(toPersonaId(rawId)),clearExportPoll(rawId),unexportedTurns.delete(rawId),sessionWindows.delete(rawId),sessionConfigOptions.delete(rawId),sessionAvailableModes.delete(rawId),promptRetries.delete(rawId),promptNotices.delete(rawId),settledTurns.delete(rawId),lastPushedTurnEnd.delete(toPersonaId(rawId)),dirtyLiveSeqs.delete(toPersonaId(rawId)),inboxSessions.delete(rawId),guestSessions.delete(rawId),a2aTokens.delete(toPersonaId(rawId)),removePolicy(policyRoot,rawId),await cancelTurn(rawId),acp?.isAsst?await retireAssistantAcp(acp,void 0,"session_closed"):acp?.proc&&await withAcp(acp,()=>acp.closeSession(rawId)),rt.sessionsChanged()}function checkRewindable(params,rawId,pid){if(isInboxSession(rawId)||isGuestSession(rawId))throw new RpcError("Isolated sessions cannot be rewound","rewind_unsupported");if(params.restore!=="conversation")throw new RpcError("This session supports conversation rewind","rewind_unsupported");const tid=typeof params.target_item_id=="string"?params.target_item_id.trim():"";if(!tid&&(typeof params.prompt!="string"||!params.prompt.trim()||!Number.isInteger(params.occurrence)||params.occurrence<1)||params.prompts_after!==void 0&&(!Number.isInteger(params.prompts_after)||params.prompts_after<0))throw new RpcError("A rewind needs the message and its current position","bad_params");if(rewinding.has(pid)||forking.has(pid)||hasLiveWork(pid)||cancelling.has(rawId)||permissionAsks.get(rawId)?.size||nativeWorking(nativeStateOf(rawId)))throw new RpcError("Wait for the current turn to finish before rewinding","rewind_busy");if(archived.has(rawId))throw new RpcError("The session is closed","rewind_unsupported")}async function rewind(params){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId);brainCandidateCache.delete(rawId),checkRewindable(params,rawId,pid);const isAsst=isAssistant(rawId,params.assistant),acp=acpFor(rawId,isAsst,params.env,params.channel);rewinding.add(pid);try{return await busyCall(acp,()=>rewindConversation(params,acp,isAsst))}finally{rewinding.delete(pid),want&&maybeExit()}}async function fork({session_id,at_item_id="",assistant,env,channel,permission_mode,mode,model,effort}){const rawId=ownedId(session_id),pid=toPersonaId(rawId);brainCandidateCache.delete(rawId);if(isInboxSession(rawId)||isGuestSession(rawId))throw new RpcError("Isolated sessions cannot be forked","fork_unsupported");const missing=()=>new RpcError("Antigravity conversation not found","not_found"),busy=()=>new RpcError("Wait for the current turn to finish before branching","fork_turn_running"),mismatch=()=>new RpcError("The selected reply changed. Reload the conversation before branching","fork_mismatch"),native=nativeStateOf(rawId),pending=unexportedTurns.get(rawId);if(archived.has(rawId)||!/^[\da-f-]{36}$/i.test(rawId)||!native&&!createdAt.has(rawId)&&!existsSync(brainDirOf(rawId)))throw missing();if(forking.has(pid)||rewinding.has(pid)||hasLiveWork(pid)||cancelling.has(rawId)||permissionAsks.get(rawId)?.size||!pending&&nativeWorking(native))throw busy();if(typeof at_item_id!="string")throw mismatch();const deadline=Date.now()+exportSettleTimeoutMs,{convs,cwdByConv}=readCacheMetadata(),summary=convs[rawId]?.summary,cwd=sessionCwds.get(rawId)||workspacePathOf(native,workspacePathOf(summary,cwdByConv[rawId]||home,skipPolicyDir),skipPolicyDir),isAsst=isAssistant(rawId,assistant,cwd),acp=acpFor(rawId,isAsst,env,channel),projected=pending&&at_item_id&&withModeNotice(rawId,{steps:[...pending.base.steps,...pending.steps]}).steps,overrideMode=[permission_mode,mode].find(v=>typeof v=="string"&&VALID_MODES.has(v)),overrideModel=typeof model=="string"&&model.trim()?configuredModel(model):"",overrideEffort=typeof effort=="string"&&effort.trim()?effort.trim():"",priorMode=readStoredMode(rawId),priorExplicitModel=readStoredModel(rawId)||"",priorModel=sessionModels.get(rawId)||priorExplicitModel,priorEffort=priorMode?.effort||"";forking.add(pid);try{return await busyCall(acp,async()=>{await loadSession(acp,rawId,cwd,await mcpServersFor(pid,isAsst),extraDirsFor(rawId));let rawTranscript=readTranscript(brainDirOf(rawId),!0),transcript=exportedTranscriptOf(rawId,rawTranscript),snapshot;const fetchIdleSnapshot=async()=>{const snap=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,trajectoryVerbosity:"CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",disableRehydration:!0});if(snap.trajectory?.cascadeId!==rawId)throw missing();if(snap.status!=="CASCADE_RUN_STATUS_IDLE")throw busy();return snap},reconcileCutForFork=(raw,nativeSteps)=>{const current=nativeCuts.get(rawId);if(!current)return{changed:!1,stale:!1};const actual=nativeSteps.length,nativeNow=nativeStateOf(rawId);if(actual===0&&(Number.isInteger(nativeNow?.step_count)?nativeNow.step_count>0:current.limit>0))return{changed:!1,stale:!0};const commit=(deleteOnly,nextSkip)=>{const maxBefore=maxStepIndex(exportedTranscriptOf(rawId,raw).steps);deleteOnly?nativeCuts.delete(rawId):rememberCut(rawId,raw,actual,nativeNow,nextSkip);const exportedAfter=exportedTranscriptOf(rawId,raw).steps,maxAfter=maxStepIndex(exportedAfter),notice=modeNotices.get(rawId);return notice&&maxAfter<maxBefore&&maxAfter<notice.at&&modeNotices.delete(rawId),readSteeredInputs(rawId).length&&pruneSteeredInputs(rawId,explicitInputs(exportedAfter)),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),clearSessionReadFlights(rawId),syncTranscriptAppendAsync(rawId).catch(()=>{}),rt.sessionsChanged(),{changed:!0,stale:!1}},matched=cutMatches(current,raw),exportMatches=nativeExportMatches(raw,nativeSteps),maxStep=maxNumericStepIndex(raw.steps);if(!matched||current.limit!==actual&&exportMatches)return exportMatches&&maxStep>=actual?commit(!1):commit(!0);const skip=current.skip,hasNativeContent=nativeSteps.some(s=>s.userInput||s.plannerResponse),stepAlignedWith=(step,pos,bounds)=>{const d=sparseToDense(step.step_index??pos,bounds);if(d<0||d>=actual||nativeSteps[d]?.type!==`CORTEX_STEP_TYPE_${step.type}`)return!1;const nt=nativeSteps[d].metadata?.createdAt,et=step.created_at;if(nt&&et){const a=Date.parse(nt),b=Date.parse(et);if(!Number.isFinite(a)||!Number.isFinite(b)||Math.floor(a/1e3)!==Math.floor(b/1e3))return!1}if(!hasNativeContent||step.truncated_fields?.includes("content"))return!0;if(step.type==="USER_INPUT"&&nativeSteps[d].userInput){const t=(nativeSteps[d].userInput.items||[]).map(item2=>item2.text||"").join("\n");return comparableInput(t)===comparableInput(step.content||"")}if(step.type==="PLANNER_RESPONSE"&&nativeSteps[d].plannerResponse)return(nativeSteps[d].plannerResponse.response||"")===(step.content||"");return!0};if(skip.length%2===1&&actual>current.limit){const end=raw.steps.at(current.limit-actual)?.step_index;if(end>skip.at(-1)){const bounds=[...skip,end],cand=keptSteps(raw.steps,bounds);if(cand.length>=actual&&nativeSteps.every((step,pos)=>nativeStepMatchesExport(step,cand[pos])))return commit(!1,cand[actual]?cutFrom(bounds,cand[actual].step_index):bounds)}if(hasNativeContent)for(let i=0;i<raw.steps.length;i++){const candEnd=raw.steps[i]?.step_index;if(!(candEnd>skip.at(-1)))continue;const bounds=[...skip,candEnd],cand=keptSteps(raw.steps,bounds);if(cand.some((s,pos)=>sparseToDense(s.step_index??pos,bounds)>=current.limit)&&cand.every((s,pos)=>stepAlignedWith(s,pos,bounds)))return commit(!1,bounds)}}const kept=keptSteps(raw.steps,skip);if(actual<kept.length&&nativeSteps.every((step,pos)=>nativeStepMatchesExport(step,kept[pos])))return commit(!1,cutFrom(skip,kept[actual].step_index));if(hasNativeContent&&skip.length%2===0){let p=0;for(;p<actual&&p<kept.length&&nativeStepMatchesExport(nativeSteps[p],kept[p]);)p++;if(p<actual&&p<kept.length){const tailStart=raw.steps.at(p-actual)?.step_index,prefixSkip=cutFrom(skip,kept[p].step_index);if(tailStart>prefixSkip.at(-1)){const bounds2=[...prefixSkip,tailStart],cand2=keptSteps(raw.steps,bounds2);if(cand2.length>=actual&&nativeSteps.every((step,pos)=>nativeStepMatchesExport(step,cand2[pos])))return commit(!1,cand2[actual]?cutFrom(bounds2,cand2[actual].step_index):bounds2)}}}return{changed:!1,stale:skip.length%2===1&&actual>current.limit||!kept.every((s,pos)=>stepAlignedWith(s,pos,skip))}};let waited=!1;pending&&nativeCuts.has(rawId)&&!pendingReplaced(pending,transcript.steps)&&(snapshot=await fetchIdleSnapshot(),reconcileCutForFork(rawTranscript,snapshot.trajectory.steps||[]).changed&&(transcript=exportedTranscriptOf(rawId,rawTranscript)));for(;pending&&!pendingReplaced(pending,transcript.steps);){const remaining=deadline-Date.now();if(stopped||remaining<=0)throw busy();waited=!0;const prevLen=rawTranscript.steps.length,prevRev=rawTranscript.revision;await new Promise(resolve2=>setTimeout(resolve2,Math.min(exportPollMs,remaining))),rawTranscript=readTranscript(brainDirOf(rawId),!0),nativeCuts.has(rawId)&&((!snapshot||rawTranscript.steps.length!==prevLen||rawTranscript.revision!==prevRev||(nativeCuts.get(rawId)?.skip.length??0)%2===1||(snapshot.trajectory.steps||[]).length<=(nativeCuts.get(rawId)?.limit??-1))&&(snapshot=await fetchIdleSnapshot()),reconcileCutForFork(rawTranscript,snapshot.trajectory.steps||[])),transcript=exportedTranscriptOf(rawId,rawTranscript)}if(!snapshot||waited)snapshot=await fetchIdleSnapshot();const trajectory=snapshot.trajectory.steps||[];let cutStale=!1;if(nativeCuts.has(rawId)){const rec=reconcileCutForFork(rawTranscript,trajectory);rec.changed&&(transcript=exportedTranscriptOf(rawId,rawTranscript)),cutStale=rec.stale}const activeCut=nativeCuts.get(rawId),activeSkip=cutMatches(activeCut,rawTranscript)?activeCut.skip:null;let index=-1;if(at_item_id){if(cutStale)throw mismatch();const exportedIdx=forkReplyIndex(rawId,at_item_id,transcript,projected,pending),targetIdx=exportedIdx===void 0?void 0:activeSkip?sparseToDense(exportedIdx,activeSkip):exportedIdx;if(targetIdx===void 0||targetIdx<0||(index=forkStepIndex(targetIdx,trajectory),index===void 0))throw mismatch()}const result=await acp.nativeRequest("ForkConversation",{sourceCascadeId:rawId,forkAtStepIndex:index,targetForkWorkspace:"FORK_TARGET_CURRENT_WORKSPACE",sourceWorkspaceUris:[pathToFileURL(cwd).href]}),newId=result.newCascadeId;if(typeof newId!="string"||!/^[\da-f-]{36}$/i.test(newId)||newId===rawId)throw new RpcError("Antigravity returned an invalid branch","fork_failed");const sessionId=toPersonaId(newId),now=Date.now();try{brainCandidateCache.delete(newId),createdAt.set(newId,now),sessionCwds.set(newId,cwd);const last=result.forkedAtStepIndex??(index<0?trajectory.length-1:index),clampedLast=trajectory.length?Math.min(last,trajectory.length-1):-1,lastStepIndex=cutStale||clampedLast<0?-1:activeSkip?denseToSparse(clampedLast,activeSkip):clampedLast,keptPrefix=lastStepIndex<0?[]:transcript.steps.filter((step,position)=>(step.step_index??position)<=lastStepIndex),prefix2=activeSkip?keptPrefix.map((step,position)=>{const dense=sparseToDense(step.step_index??position,activeSkip),{native_step_index:_drop,...rest}=step;return dense>=0?{...rest,step_index:dense}:rest}):keptPrefix;prefix2.length&&(forkSeeds.set(newId,prefix2),forkSeeds.size>maxSessions&&forkSeeds.delete(forkSeeds.keys().next().value)),isAsst&&assistants.add(sessionId);const keptSteers=readSteeredInputs(rawId).filter(e=>e.ordinal<=explicitInputs(prefix2));if(keptSteers.length){steeredInputs.set(newId,keptSteers);try{ensureBrainDir(newId),writePrivate(brainDirOf(newId),STEERED_INPUTS,JSON.stringify(keptSteers))}catch{}}const sourceMode=priorMode?.mode||priorMode?.modeSource?priorMode:readStoredMode(rawId),recordedModel=prefix2.length&&stepsToItems(prefix2,{summaryOnly:!0}).usage?.model||"",catalogModel=recordedModel?catalog.find(entry=>entry.id.toLowerCase()===recordedModel.toLowerCase()||entry.name.toLowerCase()===recordedModel.toLowerCase()):void 0,transcriptModel=catalogModel?.id||"",nextModel=overrideModel||priorModel||transcriptModel,nextModelEntry=nextModel?catalog.find(entry=>entry.id===nextModel):void 0,nextEffort=overrideEffort||(overrideModel?nextModelEntry?.default_effort||"":priorModel?priorEffort||nextModelEntry?.default_effort||"":transcriptModel?catalogModel?.default_effort||"":priorEffort),forkEffort=overrideEffort||(nextEffort&&(!nextModel||nextModelEntry?.default_effort!==nextEffort)?nextEffort:""),nextMode=overrideMode?{mode:overrideMode,requestedMode:overrideMode,modeSource:"explicit"}:sourceMode?.modeSource==="explicit"&&VALID_MODES.has(sourceMode.requestedMode)?{mode:sourceMode.requestedMode,requestedMode:sourceMode.requestedMode,modeSource:"explicit"}:sourceMode?.modeSource==="settings"?{modeSource:"settings",...sourceMode.mode?{mode:sourceMode.mode}:{},...sourceMode.autoRefused?{autoRefused:!0}:{}}:!sourceMode?.modeSource&&sourceMode?.mode==="bypassPermissions"&&configuredMode()==="bypassPermissions"?{modeSource:"settings",mode:"bypassPermissions"}:VALID_MODES.has(sourceMode?.mode)&&sourceMode.mode!=="default"?{mode:sourceMode.mode,requestedMode:sourceMode.mode,modeSource:"explicit"}:null;const persistMode=nextMode?.modeSource==="explicit",persistModel=!!nextModel&&!!(overrideModel||priorExplicitModel);(nextMode||nextEffort)&&sessionModes.set(newId,{...nextMode,...nextEffort?{effort:nextEffort}:{}}),nextModel&&sessionModels.set(newId,nextModel),persistModel&&explicitModels.set(newId,nextModel);if(persistMode||persistModel){const brainRoot=join(agyDir,"brain");try{let bs;try{bs=lstatSync(brainRoot)}catch(e){e?.code==="ENOENT"&&lstatSync(agyDir).isDirectory()&&(mkdirSync(brainRoot,{mode:448}),bs=lstatSync(brainRoot))}if(bs?.isDirectory()){try{mkdirSync(brainDirOf(newId),{mode:448})}catch(e){if(e?.code!=="EEXIST")throw e}persistMode&&persistSessionMode(newId),persistModel&&persistSessionModel(newId)}}catch{}}(nextModel||forkEffort)&&(forkOptions.set(newId,{...nextModel?{model:nextModel,explicitModel:!!overrideModel}:{},...forkEffort?{effort:forkEffort,explicitEffort:!!overrideEffort}:{}}),forkOptions.size>maxSessions&&forkOptions.delete(forkOptions.keys().next().value));const effMode=effectiveModeOf(newId),effEffort=sessionModes.get(newId)?.effort,given=readConversationStates().get(newId)?.title||sessionTitles.get(rawId)||native?.title||summary?.Title,prompted=!given&&previewTitle(summary?.Preview),title=given||prompted||(cwd?basename(cwd):displayName),forkCaps=sessionCapabilitiesOf(newId,isAsst);return given&&sessionTitles.set(newId,given),!isAsst&&acpPool.bindSession(newId,acp.channelSpec,cwd),(personaSessions.has(rawId)||acp.channelSpec.key!==defaultChannel.key)&&rememberPersonaSession(newId,cwd,acp,{awaiting_first_message:prefix2.length===0}),rt.sessionsChanged(0),{session_id:sessionId,session:{session_id:sessionId,cwd,title,...prompted?{title_source:"prompt"}:{},status:"idle",launcher:launcherName,updated_at:new Date(now).toISOString(),...nextModel?{model:nextModel}:{},...effMode&&effMode!=="default"?{permission_mode:effMode}:{},...effEffort?{effort:effEffort}:{},...forkCaps?{capabilities:forkCaps}:{}}}}catch(err){createdAt.delete(newId),sessionCwds.delete(newId),forkSeeds.delete(newId),steeredInputs.delete(newId),assistants.delete(sessionId),sessionModes.delete(newId),sessionModels.delete(newId),explicitModels.delete(newId),forkOptions.delete(newId),sessionTitles.delete(newId),personaSessions.delete(newId),checkedPersonaSessions.delete(newId),acpPool.sessionPools.delete(newId),archived.add(newId);try{await acp.closeSession(newId)}catch{}throw rt.sessionsChanged(),err}})}catch(error){throw error.code==="not_found"?missing():error}finally{forking.delete(pid),want&&maybeExit()}}function forkReplyIndex(rawId,itemId,transcript,projected,pending){if(projected){const position2=forkReplyPosition(itemId,projected),reply=projected[position2];if(reply&&(reply.native_step_index??reply.step_index??position2)>maxStepIndex(pending.base.steps))return exportedReplyIndex(projected.slice(0,position2),reply.content.trim(),transcript.steps)}const steps=withModeNotice(rawId,transcript).steps,position=forkReplyPosition(itemId,steps),step=steps[position];return step?step.native_step_index??step.step_index??position:void 0}function exportedReplyIndex(beforeReply,replyText,exported){const turn=explicitInputs(beforeReply),prompt=beforeReply.findLast(explicitInput);if(!prompt)return;const promptText=cleanUserText(prompt.content);let inputs=0,index;for(const[offset,step]of exported.entries()){if(explicitInput(step)&&++inputs===turn){const shown=cleanUserText(step.content);if(shown!==promptText&&shown.replace(/^\/plan\s+/,"")!==promptText)return}if(inputs>turn)break;if(inputs===turn&&step.type==="PLANNER_RESPONSE"&&typeof step.content=="string"&&step.content.trim()===replyText){if(index!==void 0)return;index=step.step_index??offset}}return index}async function rewindConversation(params,acp=acpPool.forSession(ownedId(params.session_id)),isAsst=isAssistant(ownedId(params.session_id),params.assistant)){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId);let reverted=!1;try{const cwd=sessionCwds.get(rawId)||home;await loadSession(acp,rawId,cwd,await mcpServersFor(pid,isAsst),extraDirsFor(rawId));const snapshot=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,verbosity:"CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",trajectoryVerbosity:"CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",disableRehydration:!0});if(snapshot.trajectory?.cascadeId!==rawId)throw new RpcError("The native conversation changed","rewind_mismatch");if(snapshot.status!=="CASCADE_RUN_STATUS_IDLE")throw new RpcError("The native conversation is busy","rewind_busy");const notice=modeNotices.get(rawId),before=withModeNotice(rawId,transcriptOf(rawId));if(params.expected_history&&before.history!==params.expected_history)throw new RpcError("The conversation changed before rewinding. Reload and try again","rewind_mismatch");const squash=text=>text.replace(/\s+/g,""),transcript=readTranscript(brainDirOf(rawId),!0),cut=nativeCuts.get(rawId),view=cutMatches(cut,transcript)&&cut.skip[1]>=0&&keptSteps(transcript.steps,cut.skip),inputs=(snapshot.trajectory.steps||[]).flatMap((step,index)=>step.type==="CORTEX_STEP_TYPE_USER_INPUT"&&step.metadata?.source==="CORTEX_STEP_SOURCE_USER_EXPLICIT"?[{index,text:cleanUserText((step.userInput?.items||[]).map(item2=>item2.text||"").join("\n")),shown:cleanUserText((view?view[index]:transcript.steps.find(entry=>entry.step_index===index))?.content)}]:[]),tid=typeof params.target_item_id=="string"?params.target_item_id.trim():"";let target;if(tid){const{items:all}=await mapTranscriptItemsAsync(rawId,before,{full:!1,includeMedia:!0}),hit=all.find(entry=>entry.id===tid||!tid.includes("@")&&entry.id.replace(/@[^#]+/,"")===tid);if(!hit)throw new RpcError("The selected message moved. Reload the conversation before rewinding","rewind_mismatch");if(hit.role!=="user"||hit.queued||hit.wake||hit.from||hit.injected||hit.kind!=="text"&&hit.kind!=="image")throw new RpcError("Only your own messages can be edited or rewound","rewind_unsupported");target=inputs.find(input=>{const idx=view?view[input.index]?.step_index:input.index;return idx>=0&&(notice&&idx>=notice.at?idx+1:idx)+1===hit.seq})}else target=inputs.filter(input=>{const shown=input.shown||input.text;return squash(shown)===squash(params.prompt)&&squash(shown.replace(/^\/plan\s+/,""))===squash(input.text)}).at(-params.occurrence);const from=view?view[target?.index]?.step_index:target?.index;if(!(from>=0)||!tid&&params.prompts_after!==void 0&&inputs.length-1-inputs.indexOf(target)!==params.prompts_after)throw new RpcError("The selected message moved. Reload the conversation before rewinding","rewind_mismatch");const wasStale=staleWorkingAt.has(rawId);await acp.nativeRequest("RevertToCascadeStep",{cascadeId:rawId,stepIndex:target.index-1,conversationOnly:!0,suppressErrorStep:!0}),reverted=!0,clearExportPoll(rawId),unexportedTurns.delete(rawId),sessionWindows.delete(rawId),dirtyLiveSeqs.delete(pid);let clearedSent=!1;for(const k of sentMsgIds.keys())k.startsWith(`${rawId}:`)&&(sentMsgIds.delete(k),clearedSent=!0);clearedSent&&bumpSentMsgVersion(rawId),lastPushedHistory.set(pid,before.history),lastPushedSeq.set(pid,stepsMaxSeq(before.steps)),settledTurns.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),clearSummaryLag(rawId),lastPushedTurnEnd.delete(pid),writePrivate(brainDirOf(rawId),TURN_COMPLETION,"");const after=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,disableRehydration:!0});if(after.trajectory?.cascadeId!==rawId||(after.trajectory.steps||[]).length!==target.index)throw new RpcError("The native conversation changed during rewind. Reload its history","rewind_failed");rememberCut(rawId,readTranscript(brainDirOf(rawId),!0),target.index,readConversationStates().get(rawId),cutFrom(view?cut.skip:[],from)),missedWakes.delete(rawId);const exportedAfter=exportedTranscriptOf(rawId).steps,noticeAfter=modeNotices.get(rawId);noticeAfter&&(from<=noticeAfter.at||maxStepIndex(exportedAfter)<noticeAfter.at)&&modeNotices.delete(rawId),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),clearSessionReadFlights(rawId),pruneSteeredInputs(rawId,explicitInputs(exportedAfter));const deadline=Date.now()+5e3;for(;readConversationStates().get(rawId)?.step_count!==target.index;){if(Date.now()>=deadline)throw new RpcError("The native rewind completed and its history is still synchronizing","rewind_failed");await new Promise(resolve2=>setTimeout(resolve2,50))}const syncedCut=nativeCuts.get(rawId);return syncedCut&&(syncedCut.state=nativeCutState(readConversationStates().get(rawId))),wasStale&&staleWorkingAt.set(rawId,target.index),clearSessionReadFlights(rawId),rt.streamEnd(pid),syncTranscriptAppend(rawId),bumpWatchedPoll(pid),rt.sessionsChanged(),{prompt:target.text,restore:"conversation",code_restored:!1,input_cleared:!0,history:withModeNotice(rawId,transcriptOf(rawId)).history,first_message:target.index===0}}finally{reverted&&(clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),clearSessionReadFlights(rawId))}}async function modes({session_id,model,permission_mode,effort,orchestrator,assistant,env,channel,origin,origin_token,inbox_policy,guest_policy,guest_token}){const rawId=ownedId(session_id),pid=toPersonaId(rawId);if(archived.has(rawId))throw new Error("Antigravity session is closed");const cwd=sessionCwds.get(rawId)||home,isAsst=isAssistant(rawId,assistant,cwd),wantGuest=wantGuestOf(rawId,guest_policy,origin),wantInbox=!wantGuest&&(origin===INBOX_ORIGIN||isInboxSession(rawId));if(wantGuest&&!isAsst)throw new RpcError("Guest session requires assistant mode",GUEST_POLICY_ERROR_CODE);if(wantGuest&&permission_mode&&permission_mode!=="default")throw new RpcError("Guest sessions only support default permission mode","invalid_permission_mode");if(wantInbox&&!isAsst)throw new RpcError("Inbox session requires assistant mode",INBOX_POLICY_ERROR_CODE);if(wantInbox&&(permission_mode==="auto"||permission_mode==="plan"))throw new RpcError("Inbox sessions do not support plan or auto permission mode","invalid_permission_mode");if(forking.has(pid)||rewinding.has(pid)||(model||isAsst&&!isAssistant(rawId))&&(hasLiveWork(pid)||nativeWorking(nativeStateOf(rawId))))throw new Error("Antigravity session is busy");const acp=acpFor(rawId,isAsst,env,channel,cwd,{origin,inboxPolicy:inbox_policy,guestPolicy:guest_policy});return busyCall(acp,async()=>{const effortOnly=effort&&!model,selected=effortOnly&&(readStoredModel(rawId)||sessionModels.get(rawId)||summarizeTranscript(rawId,exportedTranscriptOf(rawId)).usage?.model),runModes=async()=>{if(acp.guest&&!isAttestedGuestAcp(acp)){if(typeof guest_token!="string"||!SAFE_TOKEN_RE.test(guest_token)){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest worker requires valid guest_token attestation",GUEST_POLICY_ERROR_CODE)}const gp=guestPolicyFor(rawId,guest_policy);if(!gp){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest session requires a valid guest_policy",GUEST_POLICY_ERROR_CODE)}await acp.ensureStarted();if(!acp.proc||!acp.proc.pid){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest worker failed to start",GUEST_POLICY_ERROR_CODE)}const procBefore=acp.proc,pidBefore=procBefore.pid;try{await rt.attestGuest({session_id:pid,kind:gp.kind,tools:gp.tools,guest_token,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Guest worker exited or changed during guest attestation",GUEST_POLICY_ERROR_CODE)}catch(err){await retireAssistantAcp(acp,void 0,"attestation_failed");throw err}acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore)}if(acp.inbox&&!isAttestedInboxAcp(acp)){if(typeof origin_token!="string"||!SAFE_TOKEN_RE.test(origin_token)){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Inbox worker requires valid origin_token attestation",INBOX_POLICY_ERROR_CODE)}await acp.ensureStarted();if(!acp.proc||!acp.proc.pid){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Inbox worker failed to start",INBOX_POLICY_ERROR_CODE)}const procBefore=acp.proc,pidBefore=procBefore.pid,originToken=origin_token;origin_token="";try{await rt.attestOrigin({session_id:pid,origin:INBOX_ORIGIN,origin_token:originToken,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Inbox worker exited or changed during origin attestation",INBOX_POLICY_ERROR_CODE)}catch(err){await retireAssistantAcp(acp,void 0,"attestation_failed");throw err}acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore)}const prevModel=model?void 0:readStoredModel(rawId)||sessionModels.get(rawId),previousEffort=readStoredMode(rawId)?.effort,reloaded=await loadSession(acp,rawId,cwd,await mcpServersFor(pid,isAsst,!!acp.guest),acp.guest?[]:extraDirsFor(rawId)),forkInfo=hasLiveWork(pid)||nativeWorking(nativeStateOf(rawId))?{model,effort,hadFork:!1,implicitModel:!1,implicitEffort:!1}:pendingForkApply(rawId,model,effort),legacyEffortModel=effortOnly?selected||sessionModels.get(rawId)||configuredModel():void 0,effModel=effortOnly?model:forkInfo.model,restoredModel=!effModel&&!legacyEffortModel&&reloaded&&prevModel&&(personaSessions.has(rawId)||prevModel!==sessionModels.get(rawId))?prevModel:void 0;try{await applySessionOptions(acp,rawId,{model:effModel||restoredModel,permission_mode,effort:forkInfo.effort||(reloaded&&personaSessions.has(rawId)&&!forkInfo.hadFork&&!model?previousEffort:void 0),orchestrator,legacyEffortModel,restored_model:!effModel&&!!restoredModel&&!personaSessions.get(rawId)?.awaiting_first_message})}catch(err){throw err&&typeof err=="object"&&(err._fork=forkInfo),err}forkInfo.hadFork&&forkOptions.delete(rawId)};try{await retryStaleModels(acp,runModes)}catch(err){const stage=recoverForkOption(rawId,err);if(stage==="model")await retryStaleModels(acp,runModes);else if(!stage)throw err}return syncActiveTurnOptions(rawId,acp,{permission_mode,effort,orchestrator}),rt.sessionsChanged(),{permission_mode:effectiveModeOf(rawId)}})}function idle(){return[...clients].every(acp=>!acp.leases&&!acp.waitingLeases&&!acp.recycling&&!acp.permissionRequests)&&activeTurns.size===0&&autonomousTurns.size===0&&rewinding.size===0&&forking.size===0&&checkTurns.size===0&&!rt.busy()}function resetCatalogState(s){s.at=s.retryAt=s.failures=0,s.error=void 0,s.flight=void 0}async function updateBinary(params={}){const nextPath=typeof params?.path=="string"?params.path.trim():"";nextPath&&(agyBin=nextPath),currentBinaryGen=acpPool.bumpBinaryGeneration(),compat?.reset?.(),resetCatalogState(defaultCatalog);for(const s of channelCatalogs.values())resetCatalogState(s);return usageCliRetryAt=0,usageWindowsRetryAt=0,scheduleCatalog(),log(`agy runtime: updated binary to ${agyBin} (gen ${currentBinaryGen}); retiring idle workers while active turns finish`),reapAssistants(),{ok:!0,binary_gen:currentBinaryGen}}async function maybeExit(){if(!want||!update?.exit||stopped||exiting)return;const drainExpired=updateDrainMaxMs>0&&wantAt>0&&Date.now()-wantAt>=updateDrainMaxMs;if((!idle()||[...clients].some(acpFiniteBackground))&&!drainExpired)return;drainExpired&&log(`agy runtime: update drain limit (${updateDrainMaxMs}ms) reached while sessions remain active; restarting onto ${want.slice(0,12)}`),exiting=!0;const target=want;clearInterval(idleTimer),await stop(),update.exit(target)}function helloUpdate(res){const offer=res?.update;updateOfferHash=offer?.name===update.name&&typeof offer.hash=="string"&&offer.hash!==update.hash?offer.hash:"",clearUpdateRetry()}function currentUpdate(offer){return!stopped&&!exiting&&rt.ready&&offer?.hash===updateOfferHash}function clearUpdateRetry(){clearTimeout(updateRetry),updateRetry=void 0,updateRetryHash=""}function retryUpdate(offer,pkg){currentUpdate(offer)&&(clearTimeout(updateRetry),updateRetryHash=offer.hash,updateRetry=setTimeout(()=>takeUpdate(offer,pkg),options.retryMs??1e3),updateRetry.unref?.())}async function takeUpdate(offer,pkg){if(offer?.hash!==updateRetryHash&&clearUpdateRetry(),!(!currentUpdate(offer)||offer.name!==update.name||offer.hash===update.hash||offer.hash===want||bad.has(offer.hash))){if(installing){retryUpdate(offer,pkg);return}installing=!0;try{if(!pkg){let fetched;try{if(fetched=await rt.fetchPackage(update.name),!currentUpdate(offer))return}catch(err){currentUpdate(offer)&&(log(`${update.name} package fetch failed: ${err.message}; retrying`),retryUpdate(offer));return}pkg=verifyPackage(fetched,update.name)}const{hash,files}=pkg;if(!currentUpdate(offer)||hash!==offer.hash||hash===update.hash||bad.has(hash)||(installCurrent(update.store,hash,files,{keep:[update.hash]}),log(`installed ${update.name} ${hash.slice(0,12)} from the node (running ${update.hash.slice(0,12)})`),clearUpdateRetry(),!update.exit))return;want=hash,wantAt=Date.now(),clearInterval(idleTimer),idleTimer=setInterval(()=>{maybeExit()},idleCheckMs),idleTimer.unref?.(),await maybeExit()}catch(err){if(!currentUpdate(offer))return;err.code==="ERR_RUNTIME_STORE_BUSY"?(log(`${update.name} update store is busy; retrying ${String(offer?.hash||"").slice(0,12)}`),retryUpdate(offer,pkg)):(bad.add(offer.hash),log(`${update.name} update to ${String(offer?.hash||"").slice(0,12)} failed: ${err.message}`))}finally{installing=!1}}}function scheduleCatalog() {
  clearTimeout(catalogTimer);
  if (stopped || catalogEveryMs <= 0) return;
  const wait = Math.max(catalogEveryMs, (defaultCatalog.retryAt ?? 0) - Date.now());
  catalogTimer = setTimeout(() => {
    if (Date.now() < (defaultCatalog.retryAt ?? 0)) {
      scheduleCatalog();
      return;
    }
    models({ refresh: true }, true).catch(() => {});
  }, wait);
  catalogTimer.unref?.();
}
const usageWindowsEveryMs=options.usageWindowsEveryMs??0,usageWindowsTtlMs=options.usageWindowsTtlMs??15*6e4;let usageWindowsTimer,usageWindowsFlight,usageWindowsSample,usageWindowsRetryAt=0,usageWindowsError="",usageStatusError="",usageWindowsNoted=!1,usageStatus,usageCliRetryAt=0,usageAccountGen=0;function resetUsageCache(){usageWindowsSample=void 0,usageStatus=void 0,usageWindowsError="",usageWindowsRetryAt=0,usageWindowsFlight=void 0,usageAccountGen++}const usageCliAbort=new AbortController,usageCliRetryMs=options.usageCliRetryMs??864e5,usageStatusTtlMs=options.usageStatusTtlMs??216e5;function usageWindowsFresh(){return usageWindowsSample&&Date.now()-Date.parse(usageWindowsSample.sampled_at)<usageWindowsTtlMs}function onHub(connected){connected?(catalog.length?publishModels():autoAvailable===!1&&publishLaunchers(),usageWindowsFresh()&&!keyMode()?rt.usageWindows(usageWindowsSample):refreshUsageWindows(),rt.sessionsChanged(0)):a2aTokens.clear()}// Without a live worker, `agy usage --json` (1.5.22+) replaces a cold ACP start. It names no account, so it runs only
// while a worker's GetUserStatus is <6h old under the same sign-in stamp; else ACP as before. No-subcommand: ACP for a day.
function refreshUsageWindows({acp,allowSpawn=!1,allowCli=allowSpawn,force=!1}={}){if(usageWindowsFlight)return usageWindowsFlight;if(stopped||!force&&Date.now()<usageWindowsRetryAt||!rt.nodeHas("usage_windows"))return;if(force&&!usageWindowsError&&usageWindowsSample&&Date.now()-Date.parse(usageWindowsSample.sampled_at)<3e4)return;if(keyMode()){usageWindowsNoted||log("agy usage windows: not available with a Gemini API key provider"),usageWindowsNoted=!0;return}const gen=usageAccountGen,binGen=currentBinaryGen,defShared=defaultSharedAcp(),live=[acp,defShared,...assistantAcps.values()].find(worker=>worker?.proc&&!worker.recycling&&!isSignInStale(worker)&&!worker.inbox&&!worker.guest&&isNativeOAuthChannel(worker.channelSpec)),target=live??(allowSpawn&&isNativeOAuthChannel(defShared.channelSpec)?defShared:void 0),failed=error=>{stopped||gen!==usageAccountGen||binGen!==currentBinaryGen||error?.signInReplaced||target?.closed||(usageWindowsRetryAt=Date.now()+usageWindowsTtlMs,usageWindowsError!==error.message&&log(`agy usage windows: ${error.message}`),usageWindowsError=error.message)},viaAcp=()=>withAcp(target,async()=>{if(!allowSpawn&&(!target.proc||target.recycling))return;if(stopped||gen!==usageAccountGen||isSignInStale(target))return;const beforeSeq=target.proc?target.sequence:void 0,quota=await target.nativeRequest("RetrieveUserQuotaSummary",{request:{forceRefresh:force}});if(stopped||gen!==usageAccountGen||beforeSeq!==void 0&&target.sequence!==beforeSeq||isSignInStale(target))return;const credential=target.credential,seq=target.sequence,status=target.proc&&!target.recycling?await target.nativeRequest("GetUserStatus",{metadata:{}}).then(s=>(usageStatusError="",s),error=>{!stopped&&(allowSpawn||target.proc)&&usageStatusError!==error.message&&(log(`agy usage status: ${error.message}`),usageStatusError=error.message)}):void 0;if(stopped||gen!==usageAccountGen||target.sequence!==seq||target.credential!==credential||credential?.stale||isSignInStale(target))return;status&&credential?.stamp&&(usageStatus={stamp:credential.stamp,status,at:Date.now()});const sample=usageAccountFromQuota(quota,new Date,status);rt.usageWindows(sample),usageWindowsSample=sample,usageWindowsError=""},!0).catch(failed),viaCli=async()=>{const known=usageStatus&&Date.now()-usageStatus.at<usageStatusTtlMs&&usageStatus,stamp=known&&await readStamp();if(stopped||gen!==usageAccountGen)return;if(!stamp||stamp!==known.stamp)return target&&viaAcp();let quota;try{quota=quotaFromUsageCli(await defShared.usageCli({signal:usageCliAbort.signal}))}catch(error){if(stopped||gen!==usageAccountGen||binGen!==currentBinaryGen)return;if(!error?.unsupported)return target?(log(`agy usage --json: ${error.message}`),viaAcp()):failed(error);usageCliRetryAt=Date.now()+usageCliRetryMs,log("agy usage windows: this agy has no usage --json, reading through ACP");return target&&viaAcp()}if(stopped||gen!==usageAccountGen||usageStatus!==known)return;const afterStamp=await readStamp();if(stopped||gen!==usageAccountGen||usageStatus!==known||afterStamp!==stamp)return;try{const sample=usageAccountFromQuota(quota,new Date,known.status);rt.usageWindows(sample),usageWindowsSample=sample,usageWindowsError=""}catch(error){failed(error)}};const run=!live&&allowCli&&isNativeOAuthChannel(defShared.channelSpec)&&Date.now()>=usageCliRetryAt?viaCli:target&&viaAcp;if(!run)return;const flight=run().finally(()=>{usageWindowsFlight===flight&&(usageWindowsFlight=void 0)});return usageWindowsFlight=flight}function stop(){if(stopping)return stopping;stopped=!0,compat?.stop(),summaryStateStore?.close(),clearInterval(idleTimer),clearTimeout(updateRetry),clearInterval(assistantReaper),clearTimeout(signInGraceTimer),signInGraceTimer=void 0,signInGraceAt=0,retiredStamps.clear(),clearInterval(usageWindowsTimer),clearTimeout(catalogTimer),clearInterval(catalogIdleTimer),catalogAbort.abort(),usageCliAbort.abort();for(const pid of autonomousTurns.keys())retireAutonomousTurn(toAgyId(pid));missedWakes.clear();for(const{turn}of activeTurns.values())clearInterval(turn?.pollTimer),clearTimeout(turn?.thoughtTimer),turn?.live?.end(),turn?.retry?.abort();for(const pid of[...watchedPolls.keys()])clearWatchedPoll(pid);for(const timer of exportPolls.values())clearInterval(timer);exportPolls.clear(),activeTurns.clear(),queuedTurns.clear(),promptTurns.clear(),unexportedTurns.clear(),forkOptions.clear(),settledTurns.clear(),lastPushedTurnEnd.clear(),lastPushedRevision.clear(),projectionHandoffs.clear(),appendRetries.clear(),promptRetries.clear(),dirtyLiveSeqs.clear(),steeredInputs.clear();for(const rawId of watchedRawIds)protectBrainDir(brainDirOf(rawId),!1);watchedRawIds.clear(),clearPagingBrain(),itemsFlights.clear(),cursorFlights.clear(),prepareFlights.clear(),noCutChecks.clear(),listedTranscriptCache.clear(),listedTranscriptBytes=0,brainCandidateCache.clear(),lastFullBrainReconcileAt=0,rollingTails.clear(),rollingTailBytes=0,rollingAdvanceFlights.clear(),navHighlightIndexes.clear(),navHighlightBytes=0,navAdvanceFlights.clear(),listedIncStates.clear(),listedIncBytes=0,listedAdvanceFlights.clear(),clearExtOutputSizeCache(),clearCheckpointIndexes(),coldHistory.clear(),fileVersions.clear(),clearAllSummaryLags(),clearTimeout(bgExpiryTimer),bgExpiryTimer=void 0,bgExpiryAt=0,seenUnknownSummaryStatuses.clear(),sessionAvailableModes.clear(),unreadableSessions.clear(),convDbCache=void 0,listSummaryBySession.clear(),listSummaryBytes=0;const stoppedClients=[...clients],gone=Promise.all(stoppedClients.map(acp=>acp.stop(void 0,"shutdown"))).then(()=>{for(const acp of stoppedClients)cleanupAcpInboxSettings(acp);for(const f of activeInboxSettings)removeInboxSettings(agyDir,f);activeInboxSettings.clear(),inboxSessions.clear(),guestSessions.clear()});return assistantAcps.clear(),clients.clear(),stopping=gone.finally(()=>{process.off("exit",onProcessExit)}).then(()=>{rt.stop()}),stopping}return{start:()=>{maybeSweepOrphans(!0),models().catch(()=>{});lastPoolReport="",reportSharedPool();const started=rt.start();return clearInterval(usageWindowsTimer),usageWindowsEveryMs>0&&(usageWindowsTimer=setInterval(()=>{refreshUsageWindows({allowSpawn:!0})},usageWindowsEveryMs),usageWindowsTimer.unref?.()),started},stop,idle,summaryDb,appendPollStats,pollAppend:rawId=>syncTranscriptAppend(rawId,{poll:!0}),_checkCredentials:force=>checkCredentials(force),_debugStats:()=>({listSummaryBytes,listSummaryCount:listSummaryBySession.size,listSummaryIds:[...listSummaryBySession.keys()],rollingTailCount:rollingTails.size,rollingTailBytes,rollingTailActualBytes:[...rollingTails.values()].reduce((n,e)=>n+e.bytes,0),navHighlightCount:navHighlightIndexes.size,navHighlightBytes,navHighlightActualBytes:[...navHighlightIndexes.values()].reduce((n,e)=>n+e.bytes,0),listedIncCount:listedIncStates.size,listedIncBytes,listedIncActualBytes:[...listedIncStates.values()].reduce((n,e)=>n+e.bytes,0),coldTipCount:coldHistory.tips,brainCandidateCacheCount:brainCandidateCache.size,summaryLagCount:summaryLagCache.size,summaryLagTimerCount:summaryLagTimers.size,pendingSharedStarts:pendingSharedStarts.size,sharedResidentCount:sharedResidentCount(),clientCount:clients.size,poolCount:acpPool.pools.size})}}export{createAgyRuntime,isWaitingOnlyOnBackground,settleBackgroundWaitOnce};
