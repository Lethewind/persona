import { MAX_ROLLING_TAIL_ENTRY_BYTES, MAX_ROLLING_WINDOW_BYTES, buildCompactNavResponse, collectTailExtFiles, extractNavItems, findBlockByMaxSeq, findLastBlockAtOrBeforeSeq, findLastBlockBeforeSeq, fitRollingTailEntry, flattenNavHighlightEntry, itemsPriority, joinCoalescedFlight, missingNativeTailFromMeta, priorityName, projectCompactNavItems, splitWindowItems, stepEvidenceToTranscriptEvidence, tailWindowSlideOffset, trimTailItems } from "./navigation-prose.js";
import { isMemoryNote, memoryPrompt } from "../../runtime-sdk/lib/assistant-memory.js";
import { AGY_RULE_MAX_BYTES } from "./policy.js";
import { execFile } from "node:child_process";
import { createQueuedInputs, queueNotice } from "./queued-inputs.js";
import { CLI_WRITE_MS, cliPresence, createPresenceProbe } from "./cli-presence.js";
import { agyProcesses, askSparingly, bootedAt, createDeadConversations, cutCommandText, cutTurnLeft, onOwnDisk } from "./dead-conversations.js";
import { CONVERSATION_ID, createWorkProgress, CUT_TURN, exportProgress, FOREGROUND_LIMIT_MS, ownedTasks, parseStaleWorking, promptProbeMs, STALE_WORKING, unknownOutcomeText } from "./work-progress.js";
import { atOrAfter, buildPromptBlocks, capturePendingInput, comparableInput, createPromptRetries, EMPTY_RESPONSE, exportedWork, observePromptTool, promptWork, PromptSession, silentMeetingUpdate } from "./prompt-session.js";
import { promptTextDigest, readPromptNotices, readPromptRetries, writePromptNotices, writePromptRetries } from "./prompt-notice.js";
import {
  completionDue,
  BG_WAIT_GRACE_MS,
  captureTurnInputCursor,
  createTurnCompletions,
  explicitInput,
  explicitInputs,
  hasForegroundWork,
  isRelevantTurnStep,
  joinedTurnFailure,
  lastRelevantStep,
  reconcileExportedInputOrdinal,
  replyMatchesStep,
  scanLiveWakes,
  TURN_COMPLETION,
  turnCompletionEvidence,
} from "./turn-lifecycle.js";
import { decideSendNowEscape, isReleased, markForegroundActivity, steerSent } from "./turn-machine.js";
import { cancelledAfterToolsWithoutReply, noteTurnEnd, turnCancelStats } from "./turn-end.js";
import { assistantNativeWrite, buildAssistantWriteArgs, buildReadonlyAgyArgs, isReadonlyAllowedBuiltin, isReadonlyDeniedTool, parseAssistantWriteProfile, readonlyPoolScope, readonlyUnsupportedError, validSandboxArgs } from "./inbox-policy.js";
import { cancelledAfterToolsTurnError, conflictsWithNativeMode } from "./map.js";
import { createOAuthAccount } from "./oauth-account.js";
import { activeTokenFile, signInIdentity } from "./sign-in.js";
import { channelKey, profileIdOf } from "./pool.js";
import { coldTailPage, coldTipPage, createColdHistoryCache } from "./cold-history.js";
import {
  assistantIdlePolicy,
  boundedOption,
  createColdStartGate,
  DEFAULT_COLD_START_GATE_MS,
  DEFAULT_SHARED_ADMISSION_WAIT_MS,
  MAX_COLD_START_GATE_MS,
  MAX_SHARED_ADMISSION_WAIT_MS,
  resolveAssistantAcpMaxIdle,
  resolveSharedAcpMax,
} from "./start-gate.js";
import{createTurnLiveTracker,turnOutputTokensFromSteps,turnRetryFromSteps}from"./live-tps.js";import{createSessionStateStore}from"./session-state.js";import{createPendingModels,PENDING_MODEL}from"./pending-model.js";import{createSummaryStateStore,isAgentIntroducedHead,isOrcaWorkerHead,isScheduledHead,resolveEffectiveContextWindow}from"./summary-db.js";import{createFileVersions}from"./file-versions.js";import{fileMtimeMs,historyMs,scanBrainIds}from"./history.js";import{nonDaemonShell,backgroundNotice,backgroundRow,backgroundStart,extractBackground,foldBackgroundSteps,isFailedPlannerStep,isServerRestartNotice,sameBgSteps,toolName}from"./background.js";import{daemonBinary,mcpServers,contextOpening}from"./compat.js";import{MCP_SERVER_NAMES,wirePackageName}from"../../runtime-sdk/lib/compat.js";import{createHash,randomBytes}from"node:crypto";import{closeSync,constants,existsSync,fstatSync,lstatSync,mkdirSync,openSync,readdirSync,readFileSync,readSync,realpathSync,rmSync,statSync,writeFileSync}from"node:fs";import{homedir}from"node:os";import{isAbsolute,basename,join,resolve}from"node:path";import"node:sqlite";import{setTimeout as delay}from"node:timers/promises";import{pathToFileURL}from"node:url";import{createRuntime,installCurrent,interactionId,isPagePrompt,page,RpcError,snippet,summaryOf,verifyPackage}from"../../runtime-sdk/index.js";import{isAssistantDir,stateDir}from"../../runtime-sdk/lib/identity.js";import{AgyAcpClient,isPidDead,sanitizeCancelToken,sweepOrphanLaunchDirs}from"./acp.js";import{createCompatProbe,incompatibleError}from"./probe.js";import{readMediaImage}from"./media.js";import{discoverModels,EFFORT_SUFFIX,findConfiguredModel,isOrchestratorModel,mapModels,SIGNIN_TIMEOUT}from"./models.js";import{acpErrorLog,acpModelId,isAuthenticationRequired,isInlineMediaBudgetError,isInterruptedErrorText,nativeErrorStep,streamedErrorInfo,streamedNotFound}from"./errors.js";import{clearMediaBudget,GUARD_PLUGIN}from"./media-guard.js";import{credentialStampReader}from"./sign-in.js";import { usageAccountFromQuota } from "./usage.js";
import { createUsageWindows } from "./usage-windows.js";
import{API_KEY_METHOD,discoverProviderModels,geminiKeyMode,redactLog}from"./provider.js";import{AgyAcpPool,isNativeOAuthChannel,NativeOAuthRecovery,NATIVE_UNSET,normalizeChannel}from"./pool.js";import{isPolicyDir,parsePolicyVersion,POLICY_DIR_NAME,policyDigest,policyDirOf,policyDirsOf,policyTemplateKey,readPolicy,readPolicyMeta,removePolicy,splitPolicyChunks,splitPolicyNotes,SUPERVISION_ERROR_CODE,sweepOrphanPolicies,syncPolicy,TASK_RULES_DIR_NAME}from"./policy.js";import{buildInboxAgyArgs,GUEST_POLICY_ERROR_CODE,INBOX_ORIGIN,INBOX_PERMISSION_MODES,INBOX_POLICY_ERROR_CODE,isGuestToolAllowed,isInboxKnowledgeReadAllowed,isInboxOwnStepsReadAllowed,isInboxPersonaMcpAllowed,isInboxPersonaMcpEnvelope,isInboxToolPermissionDenied,isIsolatedPersonaMcpSchemaReadAllowed,normalizeGuestPolicy,normalizeInboxPolicy,removeInboxSettings,SAFE_TOKEN_RE,writeGuestSettings,writeInboxSettings}from"./inbox-policy.js";import{HUGE_TRANSCRIPT_READ_BYTES,agyModeToPersona,applyHandoffIdentities,captureTranscriptCursor,cleanAssistantText,cleanUserText,clearCheckpointIndexes,clearExtOutputSizeCache,clearItemsStateCache,completedReply,repeatedStreamTimeout,stalledContextError,externalOutputMetaOf,finishTurnDuration,forkReplyPosition,forkStepIndex,getCachedTranscriptSteps,getCheckpointIndex,getTranscriptRawCheckpoints,hasCachedItems,hasCachedTranscript,hydrateExternalSizesAsync,hydrateExternalSizesSync,indexMediaSteps,indexMediaStepsAsync,insertTurnDuration,isCompactCommand,isObservedWake,isUpdateStepsTool,itemWeight,itemsStateCacheStats,LABEL,LIVE_TOOL_USE_ID,MAX_TRANSCRIPT_CACHE_BYTES,abortErr,beginHighWork,clearPagingBrain,makeWorkCtrl,mapElicitationAnswer,mapElicitationRequest,mapPermissionToolCall,markImmutableSteps,plannerHasMoreCalls,resolveProjectedHistory,hasExternalOutput,nativeWorking,normalizePriority,personaModeToAgy,pinPagingBrain,promoteWorkCtrl,lookupCachedItem,PREFIX,protectActiveTranscript,protectBrainDir,readCheckpointSliceAsync,readTranscript,readTranscriptAsync,readTranscriptDeltaAsync,readTranscriptDeltaSync,readTranscriptTailSliceAsync,releaseColdTranscriptCaches,rememberObservedWake,RUNTIME,saveCheckpointIndex,isSilentFinishTailNoise,silentFinishDisposition,captureStepIds,STEP_IDENTITY,copyStepSymbols,handoffReceiptKey,rememberHandoffIdentities,stepIdentity,stepWeight,stepsMaxSeq,stepsPrefixMatchesIds,stepsToItems,stepsToItemsAsync,stepsWeightRange,transcriptState,transcriptStateEvidence,transcriptStateFromEvidence,transcriptVersion,touchTranscriptRevision,verifiedTranscriptVersion,workspacePathOf}from"./map.js";const UNKNOWN_MODEL=/\bunknown model\b|\bmodel_not_found\b/i,SIGNED_IN_AGAIN="the Antigravity CLI signed in again",SIGN_IN_ERROR="agy reported a sign-in error",SIGNED_OUT=/\b(?:signed out|logged out|not signed in|not logged in|(?:log|sign)[ -]?in required|please (?:sign|log)[ -]?in|invalid_grant|re-?authenticat\w*|refresh[ _-]?token\b.*\b(?:expired|revoked|invalid)|(?:expired|revoked|invalid) refresh[ _-]?token|revoked\b.*\b(?:log[ -]?in|credentials?))\b/i,AUTO_REFUSAL_NOTICE="agy \u62D2\u7EDD\u4E86 Auto \u6A21\u5F0F\uFF0C\u5DF2\u6539\u7531 Persona \u81EA\u52A8\u6279\u51C6\u6743\u9650\u8BF7\u6C42",AUTO_MODE_REFUSAL=/\bauto(?:\s+mode)?\b.*\b(?:not available|unavailable|unsupported|disabled|not rolled out|sandbox)\b|\b(?:invalid|unknown|unsupported)\s+mode(?:\s*id)?\b/i,AGY_NO_AUTO_MODES=["default","acceptEdits","plan","bypassPermissions"],MODE_NOTICE_STEP="PERSONA_MODE_NOTICE",HISTORY_EPOCH=".persona-history-epoch",STEERED_INPUTS=".persona-steered-inputs",SESSION_MODE=".persona-permission-mode",SESSION_MODEL=".persona-model",PERSONA_DRIVEN=".persona-driven",PERSONA_TITLE=".persona-title",VALID_MODES=new Set(["default","acceptEdits","plan","auto","bypassPermissions"]),RUNTIME_ID_RE=/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/,LAUNCHER_RE=/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/,PREFIX_RE=/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/,ASSISTANT_FOR_RE=/^[A-Za-z_][A-Za-z0-9_-]*$/,newToken=()=>randomBytes(4).toString("hex");function previewTitle(preview){const line=cleanUserText(preview).split(/\s*\n/)[0];if(/^Content of \S+:$/.test(line)||contextOpening(line))return"";const chars=[...line];return chars.length>60?chars.slice(0,60).join("").trimEnd()+"\u2026":chars.join("")}
const AGY_FAILED_STEP_STATUSES = new Set(["ERROR", "CANCELLED", "CANCELED", "CORTEX_STEP_STATUS_ERROR", "CORTEX_STEP_STATUS_CANCELLED", "CORTEX_STEP_STATUS_CANCELED"]);
function isPlannerErrorStepMeta(step) {
  if (step?.type !== "PLANNER_RESPONSE") return false;
  const status = String(step.status ?? "").trim().toUpperCase();
  return status === "ERROR" || status === "CORTEX_STEP_STATUS_ERROR" ||
    (typeof step.error === "string" ? step.error !== "" : step.error != null && step.error !== "");
}
function stepStatusFailed(step) {
  return AGY_FAILED_STEP_STATUSES.has(String(step?.status ?? "").trim().toUpperCase()) || isPlannerErrorStepMeta(step);
}
// A person's Stop is acknowledged once agy took the cancel, not when the turn finishes: the app unlocks at once and the
// next status push settles the row. Programmatic callers (agent_interrupt, session.close, recovery) keep the full wait.
const INTERACTIVE_INTERRUPT_SETTLE_MS = 450;
function createAgyRuntime(options={}) {
  const fileVersions = createFileVersions();
  const loadedPromptNoticeIds = new Set();
  const loadedPromptRetryIds = new Set();
  const { settledTurns, readTurnCompletion, rememberSettledTurn, rememberForeground, rememberCancelledTurn, matchesSettledTurn, matchesSettledMeta } = createTurnCompletions({
    read: (rawId) => fileVersions.text(join(brainDirOf(rawId), TURN_COMPLETION), (text) => text?.trim()),
    write: (rawId, value) => writePrivate(brainDirOf(rawId), TURN_COMPLETION, value),
  });
  const runtimeId=typeof options.runtime=="string"&&options.runtime.trim()?options.runtime.trim():RUNTIME;if(!RUNTIME_ID_RE.test(runtimeId))throw new Error("Unsupported Antigravity runtime id");if(options.remoteAgent===!0&&runtimeId===RUNTIME)throw new Error("An Antigravity remote agent needs its own runtime id, never the shared agy one");const launcherName=typeof options.launcher=="string"&&options.launcher.trim()?options.launcher.trim():runtimeId;if(!LAUNCHER_RE.test(launcherName))throw new Error("Unsupported Antigravity launcher name");const displayName=typeof options.displayName=="string"&&options.displayName.trim()?options.displayName.trim():LABEL,prefix=typeof options.prefix=="string"&&options.prefix.trim()?options.prefix.trim():runtimeId===RUNTIME?PREFIX:`${runtimeId}-`;if(!PREFIX_RE.test(prefix))throw new Error("Unsupported Antigravity session prefix");if(options.remoteAgent===!0&&(launcherName===RUNTIME||prefix.startsWith(PREFIX)||PREFIX.startsWith(prefix)))throw new Error("An Antigravity remote agent needs its own launcher and session prefix, never the shared agy ones");const assistantFor=typeof options.assistantFor=="string"?options.assistantFor.trim():"";if(assistantFor&&(!ASSISTANT_FOR_RE.test(assistantFor)||assistantFor===launcherName))throw new Error("Unsupported Antigravity assistant-for launcher");const toPersonaId=rawId=>{const s=String(rawId??"").trim();return s?s.startsWith(prefix)?s:`${prefix}${s}`:""},toAgyId=personaId=>{const s=String(personaId??"").trim();return s.startsWith(prefix)?s.slice(prefix.length):s},home=options.home||homedir(),baseEnv=options.env||process.env,agyDir=options.agyDir||baseEnv.ANTIGRAVITY_CLI_CONFIG_DIR||join(home,".gemini","antigravity-cli"),providerEnv=options.agyDir?{...baseEnv,ANTIGRAVITY_CLI_CONFIG_DIR:agyDir}:baseEnv,acpBaseEnv=options.agyDir?{ANTIGRAVITY_CLI_CONFIG_DIR:agyDir}:void 0,mergeAcpEnv=env=>acpBaseEnv?{...acpBaseEnv,...env||{}}:env,policyRoot=options.policyRoot||join(agyDir,POLICY_DIR_NAME),memoryRoot=join(agyDir,"persona-memory"),taskRulesRoot=options.taskRulesRoot||join(agyDir,TASK_RULES_DIR_NAME),memorySessions=new Map,skipPolicyDir=p=>isPolicyDir(policyRoot,p)||isPolicyDir(memoryRoot,p)||isPolicyDir(taskRulesRoot,p),personadBin=daemonBinary(home,options);let agyBin=options.agyBin||join(home,".local","bin","agy");const log=redactLog(options.log||(m=>console.error(m)),providerEnv),keyMode=()=>geminiKeyMode({env:providerEnv,agyDir}),listDays=options.listDays??14,maxSessions=options.maxSessions??80,exportPollMs=options.exportPollMs??400,bgWaitGraceMs=options.bgWaitGraceMs??BG_WAIT_GRACE_MS,quietSettleMs=options.quietSettleMs??6e5,watchPollMs=options.watchPollMs??400,watchIdleMaxMs=Math.max(watchPollMs,options.watchIdleMaxMs??2e3),maxListSummaryBytes=options.maxListSummaryBytes??16*1024*1024,maxListSummaryEntries=options.maxListSummaryEntries??32,scheduleWatch=options.watchTimer?.set??((fn,ms)=>{const t=setTimeout(fn,ms);return t.unref?.(),t}),clearWatch=options.watchTimer?.clear??clearTimeout,exportSettleTimeoutMs=options.exportSettleTimeoutMs??15e3,nativeErrorRetryMs=options.nativeErrorRetryMs??3e4,autonomousIdleMs=options.autonomousIdleMs??3e4,promptRetryDelayMs=options.transient401RetryDelayMs??1500,activeTurns=new Map,selfCancels=new Map,promptTurns=new Map,queuedTurns=new Map,autonomousTurns=new Map,wakeEnds=new Map,missedWakes=new Map,unexportedTurns=new Map,exportPolls=new Map,sentMsgIds=new Map,sentMsgVersions=new Map,steeredInputs=new Map;let nextTurnSeq=1,listSummaryBytes=0;function sentMsgVersionOf(rawId){return sentMsgVersions.get(rawId)||0}function bumpSentMsgVersion(rawId){const next=sentMsgVersionOf(rawId)+1;for(sentMsgVersions.delete(rawId),sentMsgVersions.set(rawId,next);sentMsgVersions.size>512;)sentMsgVersions.delete(sentMsgVersions.keys().next().value);deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId)}const itemsFlights=new Map,cursorFlights=new Map,prepareFlights=new Map,watchedRawIds=new Set,modeNoticeCache=new WeakMap,promptNoticeStepCache=new WeakMap,listSummaryCache=new WeakMap,listSummaryBySession=new Map,backgroundCache=new WeakMap,createdAt=new Map,deferredStarts=new Map,forkSeeds=new Map,forkOptions=new Map,completedTurns=new Set,sessionTitles=new Map,manualTitles=new Set,sessionCwds=new Map,sessionModels=new Map,explicitModels=new Map,permissionChanges=new Map,sessionWindows=new Map,sessionModes=new Map,sessionAvailableModes=new Map,autoFallbacks=new Map,modeNotices=new Map,archived=new Set,unreadableSessions=new Map,lastPushedSeq=new Map,lastPushedHistory=new Map,lastPushedRevision=new Map,lastPushedCommitted=new Map,lastPushedTurnEnd=new Map,projections=new Map,projectionHandoffs=new Map,mediaProjectionHandoffs=new Map,dirtyLiveSeqs=new Map,metaDirtySeqs=new Map,appendRetries=new Set,watchedPolls=new Map,rewinding=new Set,forking=new Set,nativeCuts=new Map,cutChecks=new Map,noCutChecks=new Map,cutRetryMs=options.cutRetryMs??3e4,cutRetryMaxMs=Math.max(cutRetryMs,options.cutRetryMaxMs??6e5),cutWaitMs=Number.isFinite(options.cutWaitMs)?Math.max(0,options.cutWaitMs):500,nativeErrorWaitMs=Number.isFinite(options.nativeErrorWaitMs)?Math.max(0,options.nativeErrorWaitMs):500,nativeTails=new Map,promptFailures=new Map,promptNotices=new Map,assistants=new Set,inboxSessions=new Map,guestSessions=new Map,activeInboxSettings=new Set,checkTurns=new Map,permissionAsks=new Map,cancelling=new Set,staleWorkingAt=new Map,pidDead=options.isPidDead??isPidDead,staleNativeWorkingMs=boundedOption(options.staleNativeWorkingMs??baseEnv.PERSONA_AGY_STALE_NATIVE_MS??process.env.PERSONA_AGY_STALE_NATIVE_MS,FOREGROUND_LIMIT_MS,24*60*60e3),interruptSettleMs=options.interruptSettleMs??1e4,modelYieldMs=options.modelYieldMs??3e5,stuckIdleQuietMs=boundedOption(options.stuckIdleQuietMs??baseEnv.PERSONA_AGY_STUCK_IDLE_QUIET_MS??process.env.PERSONA_AGY_STUCK_IDLE_QUIET_MS,6e4,24*60*60e3),stuckIdleCancelGraceMs=boundedOption(options.stuckIdleCancelGraceMs??baseEnv.PERSONA_AGY_STUCK_IDLE_CANCEL_GRACE_MS??process.env.PERSONA_AGY_STUCK_IDLE_CANCEL_GRACE_MS,interruptSettleMs,24*60*60e3),stuckIdleMinRepeats=Math.max(1,boundedOption(options.stuckIdleMinRepeats,2,1e3)),stuckRecoveries=new Map,missingDbGraceMs=Number.isFinite(options.missingDbGraceMs)?Math.max(0,options.missingDbGraceMs):6e4,assistantAcpIdleMs=boundedOption(options.assistantAcpIdleMs??process.env.PERSONA_AGY_ASSISTANT_IDLE_MS,25*60e3,24*60*60e3),assistantAcpConfig=resolveAssistantAcpMaxIdle({option:options.assistantAcpMaxIdle,env:baseEnv.PERSONA_AGY_ASSISTANT_MAX_IDLE??process.env.PERSONA_AGY_ASSISTANT_MAX_IDLE,availableBytes:options.availableMemoryBytes,readAvailable:options.readAvailableMemoryBytes,cores:options.cpuCores,platform:options.platform}),assistantAcpGraceOpt=options.assistantAcpCapacityGraceMs??baseEnv.PERSONA_AGY_ASSISTANT_CAPACITY_GRACE_MS??process.env.PERSONA_AGY_ASSISTANT_CAPACITY_GRACE_MS,assistantAcpCapacityGraceMs=assistantIdlePolicy(assistantAcpConfig,{graceMs:assistantAcpGraceOpt,idleMs:assistantAcpIdleMs}).graceMs,assistantCommandGate=options.assistantCommandGate??!/^(?:0|false|off|no)$/i.test(String(baseEnv.PERSONA_AGY_ASSISTANT_COMMAND_GATE??"").trim()),coldStartGateMs=boundedOption(options.coldStartGateMs??baseEnv.PERSONA_AGY_COLD_START_GATE_MS??process.env.PERSONA_AGY_COLD_START_GATE_MS,DEFAULT_COLD_START_GATE_MS,MAX_COLD_START_GATE_MS),sharedAcpIdleMs=boundedOption(options.sharedAcpIdleMs??process.env.PERSONA_AGY_SHARED_IDLE_MS,3e5,24*60*60e3),sharedAcpConfig=resolveSharedAcpMax({option:options.sharedAcpMax,env:baseEnv.PERSONA_AGY_SHARED_MAX??process.env.PERSONA_AGY_SHARED_MAX,availableBytes:options.availableMemoryBytes,cores:options.cpuCores}),sharedAcpMax=sharedAcpConfig.limit,sharedAdmissionWaitMs=boundedOption(options.sharedAdmissionWaitMs??baseEnv.PERSONA_AGY_SHARED_ADMISSION_WAIT_MS??process.env.PERSONA_AGY_SHARED_ADMISSION_WAIT_MS,DEFAULT_SHARED_ADMISSION_WAIT_MS,MAX_SHARED_ADMISSION_WAIT_MS),updateDrainMaxMs=boundedOption(options.updateDrainMaxMs??baseEnv.PERSONA_AGY_UPDATE_DRAIN_MAX_MS??process.env.PERSONA_AGY_UPDATE_DRAIN_MAX_MS,10*60e3,24*60*60e3),signInGraceMs=boundedOption(options.signInGraceMs??baseEnv.PERSONA_AGY_SIGNIN_GRACE_MS??process.env.PERSONA_AGY_SIGNIN_GRACE_MS,10*60e3,24*60*60e3),reversionGuardMs=boundedOption(options.reversionGuardMs??baseEnv.PERSONA_AGY_SIGNIN_REVERSION_GUARD_MS??process.env.PERSONA_AGY_SIGNIN_REVERSION_GUARD_MS,6e4,15*6e4),coldStartGate=createColdStartGate({cooldownMs:options.coldStartCooldownMs}),assistantAcps=new Map,assistantWriteProfiles=new Map,readonlySessions=new Set,readonlyProfiles=new Map,retiringAssistants=new Map,clients=new Set,pendingSharedStarts=new Set,compat=options.compatProbe?createCompatProbe({agyDir,log,portWaitMs:options.compatPortWaitMs,pollMs:options.compatPollMs}):void 0;let processSequence=0,currentBinaryGen=0,stopped=!1,stopping,assistantReaper,assistantReaperMs=0;const proxyFor = spec => spec.id === "native" && !spec.keyMode ? options.nativeProxy : undefined;const authRecoveryByPool = new Map(), oauthAccounts = new Map();
const profileDirs = new Map(), profileSpecs = new Map(), indexedProfileIds = new Map();
const profileParent = join(home, ".persona", "agy-profiles");
const drainedProfiles = new Set();
function accountBinding(rev) {
  const identity = rev?.replace(/^[a-f0-9]{12}:/, "");
  const email = /^account:([a-f0-9]{16}):/.exec(identity)?.[1];
  return email && email !== createHash("sha256").digest("hex").slice(0, 16) ? `email:${email}` : identity;
}
function currentBinding(spec) {
  const token = activeTokenFile(spec.env.ANTIGRAVITY_CLI_CONFIG_DIR);
  try {
    const file = lstatSync(token);
    if (file.isFile() && file.size > 0 && file.size <= 1 << 20) {
      return accountBinding(signInIdentity(readFileSync(token, { encoding: "utf8", flag: constants.O_RDONLY | constants.O_NOFOLLOW })));
    }
  } catch {}
  throw new RpcError("Sign in to the Antigravity profile again", "channel_required");
}
function assertProfileOwner(saved, spec) {
  if (!profileIdOf(spec?.id)) return;
  if (saved && saved.id !== spec.id) {
    throw new RpcError("Antigravity session belongs to a different channel", "channel_mismatch");
  }
  const binding = accountBinding(spec.rev);
  if (drainedProfiles.has(spec.id) || !binding || binding !== currentBinding(spec) ||
      saved && accountBinding(saved.rev) !== binding) {
    throw new RpcError("Antigravity session belongs to a different account", "channel_mismatch");
  }
}
function realDirectory(dir) {
  try { return realpathSync(dir); } catch { return resolve(dir); }
}
const credentialCheckMs = options.credentialCheckMs ?? 15e3;
const defaultChannel = normalizeChannel(void 0, providerEnv, agyDir);
function resolveChannel(raw, { markLatest = true, probe = false } = {}) {
  const spec = normalizeChannel(raw, providerEnv, agyDir);
  if (profileIdOf(spec.id)) {
    const dir = realDirectory(spec.env.ANTIGRAVITY_CLI_CONFIG_DIR);
    if (dir === realDirectory(agyDir) || (profileDirs.has(spec.id) && profileDirs.get(spec.id) !== dir) ||
        [...profileDirs].some(([id, root]) => id !== spec.id && root === dir)) {
      throw new RpcError("Antigravity profile configuration directory conflicts with another channel", "channel_invalid");
    }
    if (drainedProfiles.has(spec.id)) {
      if (probe) return null;
      let enabled = false;
      try {
        const profiles = JSON.parse(readFileSync(join(profileParent, "profiles.json"), "utf8"));
        enabled = profiles.some(profile => profile.id === profileIdOf(spec.id) && profile.enabled);
      } catch {}
      if (!enabled) throw new RpcError("Antigravity profile is disabled", "channel_required");
      drainedProfiles.delete(spec.id);
    }
    if (!spec.rev) {
      spec.rev = currentBinding(spec);
      spec.key = channelKey(spec);
    } else {
      assertProfileOwner(undefined, spec);
    }
    if (probe) return spec;
    profileDirs.set(spec.id, dir);
    if (markLatest || !profileSpecs.has(spec.id)) profileSpecs.set(spec.id, spec);
  }
  if (!probe && spec.env?.GEMINI_API_KEY) log.addSecret?.(spec.env.GEMINI_API_KEY);
  return spec;
}
const acpPool=new AgyAcpPool({defaultSpec:defaultChannel,defaultCwd:home,make:(spec,key,binaryGen,authGen,opts)=>makeAcp(false,undefined,spec,key,{binaryGen,authGen,readonlyProfile:opts?.readonlyProfile})}),defaultSharedAcp=()=>acpPool.defaultAcp,pooledAcp=rawId=>acpPool.forSession(rawId,isReadonlySession(rawId)),acpOf=rawId=>isAssistant(rawId)?assistantAcps.get(rawId):pooledAcp(rawId);
const workClock = options.workClock ?? (() => performance.now());
const workEpoch = Date.now() - workClock();
const work = createWorkProgress(agyDir, nativeWorking, {
  grace: bgWaitGraceMs, quiet: quietSettleMs, probe: options.promptInactivityMs ?? promptProbeMs(),
  limit: options.foregroundLimitMs ?? FOREGROUND_LIMIT_MS, epoch: workEpoch,
}, log, conversationDir);
const { promptRetries, withoutRetriedInputs, retryPrompt } = createPromptRetries({
  exported: (rawId, turn) => {
    const exported = exportedTranscriptOf(rawId);
    reconcileTurnInput(rawId, turn, exported);
    return exported.steps;
  },
  signInRequired: SIGNED_OUT,
  delayMs: promptRetryDelayMs,
  onRetries: (rawId, markers) => { try { ensureBrainDir(rawId); } catch { /* The final save retries after agy makes the directory. */ } writePromptRetries(brainDirOf(rawId), markers); },
});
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
// Idle slots can be replaced by a new start.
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
  acp.idleRetiredSeq = acp.proc && !stale && !stopErr && (reason === 'idle' || reason === 'capacity') ? acp.sequence : 0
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
function syncReaper(){reportSharedPool();const def=defaultSharedAcp(),hasWatched=[...clients].some(a=>a.proc&&a.credential),need=!stopped&&(pendingSharedStarts.size||sharedAcpIdleMs>0&&(def.proc||def.recycling)||acpPool.hasActiveExtra()||assistantAcps.size||credentialCheckMs>0&&hasWatched);if(!need){assistantReaper&&(clearInterval(assistantReaper),assistantReaper=void 0,assistantReaperMs=0);return}const desired=Math.max(1,Math.min(...[sharedAcpIdleMs,assistantAcpIdleMs,...assistantAcpCapacityGraceMs>0&&assistantAcpCapacityGraceMs<5e3?[assistantAcpCapacityGraceMs]:[],...stuckIdleQuietMs>0&&stuckIdleQuietMs<5e3?[stuckIdleQuietMs]:[],...credentialCheckMs>0&&hasWatched?[credentialCheckMs]:[]].filter(n=>n>0),pendingSharedStarts.size?25:5e3));if(assistantReaper&&assistantReaperMs===desired)return;assistantReaper&&clearInterval(assistantReaper),assistantReaperMs=desired,assistantReaper=setInterval(reapAssistants,desired),assistantReaper.unref?.()}function retireProcessState(acp){for(const rawId of[...permissionAsks.keys()])withdrawPermissionAsks(rawId,"the Antigravity process ended",acp);let states;for(const[pid,turn]of[...autonomousTurns.entries()]){if(turn.acp!==acp)continue;const rawId=toAgyId(pid);retireAutonomousTurn(rawId,stopped?void 0:(states??=readConversationStates()).get(rawId),!1,!0)}}function stripNativeEnv(env){const out={...env||{}};for(const k of NATIVE_UNSET)delete out[k];return out}let envSeq=0;function cleanEnv(e){if(!e||typeof e!="object")return;const p=Object.getPrototypeOf(e);if(p&&p!==Object.prototype)return;const o=Object.create(null);for(const k of Object.keys(e).sort())NATIVE_UNSET.includes(k)||e[k]==null||(o[k]=String(e[k]));return o}function envKey(e){const s=(e=cleanEnv(e))?JSON.stringify(e):"";return s.length>2?s:""}// PERSONA_CATEGORIES moves only when stricter, as the node's categoriesStricter (categories_env.go).
function envMoved(l,n){const a=cleanEnv(l)||{},b=cleanEnv(n)||{},C="PERSONA_CATEGORIES",h=a[C],w=b[C];for(const k in{...a,...b})if(k!=C&&a[k]!==b[k])return!0;return h!=null&&(w==null||!!w&&w!=h&&w.split(",").some(c=>!h.split(",").includes(c)))}function desiredEnv(a,e,s){return envKey(e)?a?.envSeq>s?a.pendingAssistantEnv:e:a?.pendingAssistantEnv??e}function hasToken(v){return typeof v=="string"&&SAFE_TOKEN_RE.test(v)}function modeErr(g){return new RpcError(g?"Guest sessions only support default permission mode":"Inbox sessions do not support plan or auto permission mode","invalid_permission_mode")}function noteEnv(acp,env,seq=++envSeq){if(!acp?.isAsst)return;const c=cleanEnv(env),k=envKey(c);!k||seq<acp.envSeq||(acp.envSeq=seq,acp.pendingAssistantEnv=envMoved(acp.assistantEnv,c)?c:void 0)}function assistantWriteProfile(params, eligible) {
  return parseAssistantWriteProfile(params, eligible, rt.ready && rt.nodeHas("assistant_write_boundary"));
}
function reportAssistantWorker(acp, rawId, worker) {
  if (!acp.isAsst || !rawId) return;
  if (worker && (acp.inbox && !isAttestedInboxAcp(acp) || acp.guest && !isAttestedGuestAcp(acp))) return;
  const profile = acp.writeProfile, expected = assistantWriteProfiles.get(rawId);
  const writeSandboxed = !!worker && !acp.inbox && !acp.guest && Array.isArray(profile?.sandbox) &&
    profile.sandbox.length > 0 && (!expected || expected.profile?.key === profile.key);
  rt.assistantPid(toPersonaId(rawId), worker, { writeSandboxed, writeProfile: writeSandboxed ? profile.profileKey || "" : "" });
}
function rememberAssistantWriteProfile(rawId, update) {
  if (!update) return;
  // The node's policy outlives its ACP worker and queued input.
  const current = assistantWriteProfiles.get(rawId);
  if (!current && update.profile === null && update.generation === void 0) return;
  if (current?.generation !== void 0 && (update.generation === void 0 || update.generation < current.generation)) return;
  assistantWriteProfiles.set(rawId, update);
  const liveAcp = assistantAcps.get(rawId);
  if (liveAcp?.bound && liveAcp.proc?.pid) reportAssistantWorker(liveAcp, rawId, liveAcp.proc.pid);
}
function unavailableWriteProfile() {
  return new RpcError("Assistant write boundary unavailable. Try again.", "write_boundary");
}
async function setSessionMode(acp, rawId, target, opts) {
  const loaded = acp.loadedSessions.get(rawId);
  const revision = loaded?.modeRevision;
  const config = loaded?.configOptions;
  const result = await acp.setMode(rawId, target, undefined, opts);
  if (opts?.readonly === true || acp.enforceReadonly) {
    if (conflictsWithNativeMode(result, target) || loaded !== acp.loadedSessions.get(rawId) ||
        (loaded?.modeRevision !== revision && loaded.lastModeUpdate !== target) ||
        (loaded?.configOptions !== config && conflictsWithNativeMode(loaded, target))) {
      if (loaded) loaded.appliedMode = undefined;
      throw readonlyUnsupportedError("Antigravity did not confirm the requested read-only mode");
    }
  }
  return result;
}
function isReadonlySession(rawId) {
  return !!(rawId && (readonlySessions.has(rawId) || readonlyProfiles.has(rawId) || personaSessions.get(rawId)?.enforce_readonly === true));
}
function resolveEnforceReadonly(params, rawId, { requireExplicitSandbox = !1 } = {}) {
  const existing = !!(rawId && isReadonlySession(rawId));
  if (params?.enforce_readonly === !1) {
    if (existing) throw readonlyUnsupportedError("Enforced read-only cannot be disabled on this session");
    return null;
  }
  const want = params?.enforce_readonly === !0 || existing;
  if (!want) return null;
  if (options.remoteAgent === !0 || !rt.ready || !rt.nodeHas("enforce_readonly")) {
    throw readonlyUnsupportedError("Enforced read-only requires a compatible Persona node");
  }
  const explicitSandbox = params?.readonly_sandbox;
  if (explicitSandbox !== void 0) {
    if (!validSandboxArgs(explicitSandbox)) throw readonlyUnsupportedError("Invalid Antigravity read-only sandbox settings");
    return { sandbox: explicitSandbox, key: JSON.stringify(explicitSandbox) };
  }
  if (requireExplicitSandbox) {
    throw readonlyUnsupportedError("Enforced read-only requires OS sandbox settings from the Persona node");
  }
  const cached = rawId ? readonlyProfiles.get(rawId) : null;
  if (cached?.sandbox && validSandboxArgs(cached.sandbox)) return cached;
  if (!(rawId && profileChannelOf(rawId)) && !(params?.channel?.id && profileIdOf(params.channel.id)) && validSandboxArgs(rt.readonlySandbox)) {
    return { sandbox: rt.readonlySandbox, key: JSON.stringify(rt.readonlySandbox) };
  }
  throw readonlyUnsupportedError("Enforced read-only requires OS sandbox settings from the Persona node");
}
function rememberReadonlySession(rawId, profile) {
  if (!rawId || !profile) return;
  readonlySessions.add(rawId);
  readonlyProfiles.set(rawId, profile);
}
// Load on an unbound worker so a refused account switch leaves the current worker intact.
async function checkResume({ session_id, channel }, signal) {
  const rawId = ownedId(session_id);
  if (!isAssistant(rawId) || isGuestSession(rawId) || isInboxSession(rawId) || isReadonlySession(rawId) ||
      profileChannelOf(rawId) || profileIdOf(channel?.id) || hasLiveWork(session_id)) return {};
  const current = assistantAcps.get(rawId);
  if (current && (acpBusy(current, 0) || acpProtected(current, true))) return {};
  const spec = channel ? sessionChannel(rawId, channel, { markLatest: false }) : defaultChannel;
  await checkCredentials(false, spec);
  const acp = makeAcp(true, undefined, spec, spec.key, { writeProfile: assistantWriteProfiles.get(rawId)?.profile });
  try {
    const result = await acp.ensureSessionLoaded(rawId, sessionCwds.get(rawId) || home, [], [], { signal });
    if (!acp.isSessionLoaded(rawId) || (result?.sessionId && result.sessionId !== rawId)) return {};
    return { loaded_session: session_id };
  } finally {
    await acp.stop();
    clients.delete(acp);
  }
}

function makeAcp(isAsst,env,channelSpec=defaultChannel,workerKey=channelSpec.key,acpOpts={}){
  assertProfileOwner(undefined, channelSpec);
  if(stopped)throw new Error("Antigravity runtime stopped");const isInbox=acpOpts.inbox===!0,isGuest=acpOpts.guest===!0,isIso=isInbox||isGuest,roProfile=isIso?null:acpOpts.readonlyProfile||null,inboxPolicyDir=isIso&&typeof acpOpts.inboxPolicyDir=="string"?acpOpts.inboxPolicyDir:"",inboxSettingsPath=isIso&&typeof acpOpts.inboxSettingsPath=="string"?acpOpts.inboxSettingsPath:"",inboxGeminiDir=isIso&&typeof acpOpts.inboxGeminiDir=="string"?acpOpts.inboxGeminiDir:"",inboxAgyConfigDir=isIso&&typeof acpOpts.inboxAgyConfigDir=="string"?acpOpts.inboxAgyConfigDir:"",inboxPolicyKey=isInbox&&typeof acpOpts.inboxPolicyKey=="string"?acpOpts.inboxPolicyKey:"",guestPolicyKey=isGuest&&typeof acpOpts.guestPolicyKey=="string"?acpOpts.guestPolicyKey:"",profile=roProfile?void 0:acpOpts.writeProfile;if(roProfile&&!validSandboxArgs(roProfile.sandbox))throw readonlyUnsupportedError("Enforced read-only requires valid OS sandbox settings");if(profile?.key==="blocked")throw unavailableWriteProfile();if(isIso&&profileIdOf(channelSpec.id))throw new RpcError("Managed Antigravity profiles are unavailable in Guest and Inbox sessions", isGuest ? GUEST_POLICY_ERROR_CODE : INBOX_POLICY_ERROR_CODE);const acpArgs=isIso?buildInboxAgyArgs(options.agyArgs,inboxSettingsPath,inboxGeminiDir):roProfile?buildReadonlyAgyArgs(options.agyArgs,agyDir,home):profile?buildAssistantWriteArgs(options.agyArgs,agyDir,home):Array.isArray(options.agyArgs)?options.agyArgs:void 0;const spec=channelSpec||defaultChannel;const authRecovery = recoveryFor(spec);const safeEnv=cleanEnv(env),inboxEnv=isIso&&inboxAgyConfigDir?{ANTIGRAVITY_CLI_CONFIG_DIR:inboxAgyConfigDir}:null,merged=mergeAcpEnv({...safeEnv||{},...spec.env||{},...inboxEnv||{}}),baseUnset=!spec.keyMode||spec.env||spec.key!==defaultChannel.key?NATIVE_UNSET:[],acpUnset=isIso?[...baseUnset,"ANTIGRAVITY_GEMINI_DIR","ANTIGRAVITY_PERM_GRANTS"]:baseUnset,acp=new AgyAcpClient({...options,beforeStart:async signal=>{acp.startWaiting=true;try{if(!isAsst){acp.startStage="pool_admission";await admitSharedStart(acp,signal)}acp.startStage="cold_start";await coldStartGate.wait({signal,maxMs:coldStartGateMs,busy:gateStartedAt=>coldStartBusy(acp,gateStartedAt),log})}finally{acp.startStage="";acp.startWaiting=false}},onStartError:()=>releaseSharedSlot(acp),proxy:proxyFor(spec),channelSpec:spec,authRecovery,inbox:isInbox,guest:isGuest,bin:existsSync(agyBin)?agyBin:"agy",sandbox:roProfile?.sandbox??profile?.sandbox,...spec.keyMode?{authMethod:API_KEY_METHOD}:{},...acpUnset.length?{unsetEnv:acpUnset}:{},...acpArgs?{args:acpArgs}:{},env:merged,log,onPermissionRequest:params=>acceptsUpdate(acp,params?.sessionId)?handlePermissionRequest(acp,params):{outcome:{outcome:"cancelled"}},onElicitationRequest:isIso?null:params=>acceptsUpdate(acp,params?.sessionId)?handleElicitationRequest(acp,params):{action:"cancel"},replaceStaleWorker:async worker=>{if(worker.binaryGen!==currentBinaryGen)return!1;const stale=staleReason(worker);return stale?replaceAcp(worker,1,stale,`stale:${stale}`):!1}});return Object.assign(acp,{isAsst,inbox:isInbox,guest:isGuest,enforceReadonly:!!roProfile,readonlyProfile:roProfile,writeProfile:profile,inboxPolicyDir,inboxSettingsPath,inboxPolicyKey,guestPolicyKey,guestTools:isGuest&&Array.isArray(acpOpts.guestTools)?acpOpts.guestTools:null,inboxDenyPatterns:isInbox&&Array.isArray(acpOpts.inboxDenyPatterns)?acpOpts.inboxDenyPatterns:null,attestedProc:null,attestedPid:0,poolKey:workerKey,binaryGen:acpOpts.binaryGen??currentBinaryGen,authGen:acpOpts.authGen??acpPool.authGeneration(spec),channelSpec:spec,assistantEnv:safeEnv,envSeq:envKey(safeEnv)?acpOpts.envSeq||++envSeq:0,pendingAssistantEnv:void 0,leases:0,idleLeases:0,waitingLeases:0,lastUsed:Date.now(),sequence:0}),clients.add(acp),acp.on("dyingSettled",()=>{pruneRetiredStamps(),syncReaper(),queueMicrotask(pumpSharedStarts)}),acp.on("contextWindowChanged",(id,size)=>{size?sessionWindows.set(id,size):sessionWindows.delete(id),rt.sessionsChanged()}),acp.on("update",params=>{acceptsUpdate(acp,params?.sessionId)&&onUpdate(acp,params)}),acp.on("process",worker=>{acp.sharedSlot=!1,worker?(acp.idleRetiredSeq=0,acp.sequence=++processSequence,acp.lastUsed=Date.now(),acp.startedAt||(acp.startedAt=acp.lastUsed),noteProcessCredential(acp),syncReaper(),compat&&queueMicrotask(()=>void compat.observe(acp))):(acp.attestedProc=null,acp.attestedPid=0),acp.bound&&reportAssistantWorker(acp,acp.assistantId,worker||0),worker||(retireProcessState(acp),queueMicrotask(()=>{pruneRetiredStamps(),syncSignInGraceTimer()}),syncReaper(),stopped||rt.sessionsChanged()),queueMicrotask(pumpSharedStarts)}),acp}function isAttestedInboxAcp(acp){return!!(acp&&acp.inbox&&acp.proc&&acp.proc===acp.attestedProc&&acp.proc.pid>0&&acp.proc.pid===acp.attestedPid)}function isAttestedGuestAcp(acp){return!!(acp&&acp.guest&&acp.proc&&acp.proc===acp.attestedProc&&acp.proc.pid>0&&acp.proc.pid===acp.attestedPid)}function isGuestSession(rawId){return!!(guestSessions.has(rawId)||assistantAcps.get(rawId)?.guest||personaSessions.get(rawId)?.guest_policy)}function wantGuestOf(rawId,gp,origin){if(gp!==void 0)normalizeGuestPolicy(gp);const g=gp!==void 0||!!(rawId&&isGuestSession(rawId));if(g&&origin===INBOX_ORIGIN)throw new RpcError("Guest session cannot combine inbox origin",GUEST_POLICY_ERROR_CODE);return g}function guestPolicyFor(rawId,override){const raw=override??guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy;return raw?normalizeGuestPolicy(raw):null}function assertInboxAttested(acp){if(acp?.inbox&&!isAttestedInboxAcp(acp))throw new RpcError("Inbox worker is not attested",INBOX_POLICY_ERROR_CODE)}function isInboxSession(rawId){return!!(inboxSessions.has(rawId)||assistantAcps.get(rawId)?.inbox||personaSessions.get(rawId)?.origin===INBOX_ORIGIN)}function inboxDenyPatternsFor(acp,rawId){return acp?.inboxDenyPatterns||inboxSessions.get(rawId)?.policy?.denyPaths||normalizeInboxPolicy(personaSessions.get(rawId)?.inbox_policy,agyDir,home).denyPaths}function cleanupAcpInboxSettings(acp){const p=acp?.inboxPolicyDir||acp?.inboxSettingsPath;if(!p)return;acp.inboxPolicyDir="",acp.inboxSettingsPath="",activeInboxSettings.delete(p),removeInboxSettings(agyDir,p)}const onProcessExit=()=>{for(const f of activeInboxSettings)removeInboxSettings(agyDir,f);activeInboxSettings.clear()};process.on("exit",onProcessExit);const knownSubagentParents=new Map;function noteKnownSubagents(parentRawId,tasks){if(!parentRawId||!tasks?.allSubagents?.size)return;const own=parentRawId.toLowerCase();for(const child of tasks.allSubagents){if(!child||child===own||personaSessions.has(child))continue;knownSubagentParents.delete(child),knownSubagentParents.set(child,parentRawId)}for(;knownSubagentParents.size>4096;)knownSubagentParents.delete(knownSubagentParents.keys().next().value)}function nativeRowParentId(rawId,native){const p=typeof native?.parent_conversation_id=="string"?native.parent_conversation_id.trim():"";return p&&p.toLowerCase()!==String(rawId||"").toLowerCase()&&CONVERSATION_ID.test(p)?p:""}function nativeLineage(rawId,native,cwd,meta){if(!native||native.last_modified_time==null||personaSessions.has(rawId)||nativeRowParentId(rawId,native))return;const agentName=typeof native.agent_name=="string"?native.agent_name.trim():"";return agentName||isAssistantDir(cwd||"",home,baseEnv)||Number(native.nesting_depth)>0||meta?.is_internal?summaryDb(rawId).lineage(rawId,native.last_modified_time):void 0}function nativeParentId(rawId,native,lineage){const own=String(rawId||"").toLowerCase(),p=nativeRowParentId(rawId,native);if(p)return p;for(const cand of[lineage?.parentId,lineage?.rootId,knownSubagentParents.get(own)])if(cand&&cand.toLowerCase()!==own&&CONVERSATION_ID.test(cand))return cand;return""}function isAgentIntro(rawId,native,meta,subHead,cwd,lineage){const agentName=typeof native?.agent_name=="string"?native.agent_name.trim():"";return!!(nativeParentId(rawId,native,lineage)||Number(native?.nesting_depth)>0||meta?.is_internal||subHead||agentName&&(!lineage||!lineage.rootId)&&(isAssistantDir(cwd||"",home,baseEnv)||agentName==="persona-model-run"))}function isNativeSubagent(rawId,native,meta,subHead,cwd,lineage){return!personaSessions.has(rawId)&&isAgentIntro(rawId,native,meta,subHead,cwd,lineage)}function isAssistantParent(parentRaw){if(!parentRaw)return!1;if(assistants.has(toPersonaId(parentRaw)))return!0;const parentCwd=sessionCwds.get(parentRaw)||personaSessions.get(parentRaw)?.cwd||"";return!!(parentCwd&&isAssistantDir(parentCwd,home,baseEnv))}function hasAgentIntroTranscriptHead(rawId){const logs=join(brainDirOf(rawId),".system_generated","logs");for(const f of["transcript.jsonl","transcript_full.jsonl"]){let fd;try{fd=openSync(join(logs,f),"r");const buf=Buffer.allocUnsafe(4096),n=readSync(fd,buf,0,buf.length,0);if(n<=0)continue;const head=buf.subarray(0,n).toString("utf8"),nl=head.indexOf("\n"),line=(nl>=0?head.slice(0,nl):head).trim();if(!line)continue;return isAgentIntroducedHead([JSON.parse(line)])}catch{}finally{if(fd!==void 0)try{closeSync(fd)}catch{}}}return!1}function isAssistant(rawId,explicit,cwd=sessionCwds.get(rawId)){if(explicit===!0||assistants.has(toPersonaId(rawId)))return!0;if(explicit===!1||!isAssistantDir(cwd||"",home,baseEnv))return!1;const native=rawNativeStateOf(rawId);return!isNativeSubagent(rawId,native,void 0,void 0,cwd,nativeLineage(rawId,native,cwd))}function acceptsUpdate(acp,rawId){return rawId&&profileChannelOf(rawId)===(profileIdOf(acp.channelSpec.id)?acp.channelSpec.id:undefined)&&!!acp.enforceReadonly===isReadonlySession(rawId)&&(!acp.enforceReadonly||!acp.readonlyProfile||!readonlyProfiles.has(rawId)||acp.readonlyProfile.key===readonlyProfiles.get(rawId).key)&&(acp.isAsst?acp.assistantId===rawId:!isAssistant(rawId)&&(!acpPool.sessionPools.has(rawId)||acpPool.sessionPools.get(rawId)===acp.poolKey))}function bindAssistant(acp,rawId){if(stopped)throw new Error("Antigravity runtime stopped");!acp.inbox&&!acp.guest&&process.geteuid&&(acp.assistantCwd=`persona-acp-${createHash("sha256").update(JSON.stringify([process.geteuid(),runtimeId,launcherName,resolve(agyDir),rawId])).digest("hex")}`);
  acp.assistantId=rawId,acp.bound=!0,assistants.add(toPersonaId(rawId)),assistantAcps.set(rawId,acp),syncReaper(),acp.proc?.pid&&reportAssistantWorker(acp,rawId,acp.proc.pid)}function acpFor(rawId,isAsst=isAssistant(rawId),env,channel,cwd=sessionCwds.get(rawId)||home,opts={}){const wantGuest=wantGuestOf(rawId,opts.guestPolicy,opts.origin);if(!isAsst&&wantGuest)throw new RpcError("Guest session requires assistant mode",GUEST_POLICY_ERROR_CODE);if(!isAsst&&(opts.origin===INBOX_ORIGIN||isInboxSession(rawId)))throw new RpcError("Inbox session requires assistant mode",INBOX_POLICY_ERROR_CODE);const roProfile=wantGuest||opts.origin===INBOX_ORIGIN||isInboxSession(rawId)?null:(opts.readonlyProfile??(opts.enforceReadonly||(rawId&&isReadonlySession(rawId))?resolveEnforceReadonly(opts,rawId,{requireExplicitSandbox:!1}):null)),roScope=readonlyPoolScope(roProfile);if(roProfile&&(wantGuest||opts.origin===INBOX_ORIGIN||isInboxSession(rawId)))throw readonlyUnsupportedError("Enforced read-only cannot combine with inbox or guest isolation");let spec = sessionChannel(rawId, channel, opts);if(!isAsst){if(!spec&&acpPool.sessionPools.has(rawId)){const existing=acpPool.forSession(rawId,!!roProfile),pid=toPersonaId(rawId),signInStale=existing&&(isSignInStale(existing)||acpPool.isAuthSuperseded(existing)),liveOnExisting=existing&&(activeTurns.get(pid)?.acp===existing||autonomousTurns.get(pid)?.acp===existing),roMismatch=roProfile?existing?.readonlyProfile?.key!==roProfile.key:!!existing?.enforceReadonly;if(existing&&!roMismatch&&(signInStale?liveOnExisting:!acpPool.isSuperseded(existing.poolKey,existing)||acpBusy(existing,0)))return existing;if(existing&&profileIdOf(existing.channelSpec.id))spec=profileSpecs.get(existing.channelSpec.id)??existing.channelSpec}const target=spec||defaultChannel,getOpts={...opts.markLatest===!1?{markLatest:!1}:{},...roProfile?{scope:roScope,readonlyProfile:roProfile}:{}},pooled=acpPool.get(target,cwd,Object.keys(getOpts).length?getOpts:void 0);if(roProfile&&pooled.readonlyProfile?.key!==roProfile.key)throw readonlyUnsupportedError();return acpPool.bindSession(rawId,target,cwd,roScope||""),syncReaper(),pooled}const wantInbox=!wantGuest&&(opts.origin!==void 0?opts.origin===INBOX_ORIGIN:isInboxSession(rawId)),rawPolicy=opts.inboxPolicy??inboxSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.inbox_policy,nextInboxPolicy=wantInbox?normalizeInboxPolicy(rawPolicy,agyDir,home):null,nextPolicyKey=nextInboxPolicy?JSON.stringify(nextInboxPolicy):"",rawGuestPolicy=opts.guestPolicy??guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy,nextGuestPolicy=wantGuest?normalizeGuestPolicy(rawGuestPolicy):null,nextGuestKey=nextGuestPolicy?JSON.stringify(nextGuestPolicy):"";let acp=assistantAcps.get(rawId),target=spec||(profileIdOf(acp?.channelSpec.id)?acp.channelSpec:defaultChannel);const boundary=assistantWriteProfiles.get(rawId),writeProfile=wantInbox||wantGuest||roProfile?void 0:boundary?boundary.profile:acp?.writeProfile;if(writeProfile?.key==="blocked")throw unavailableWriteProfile();env=cleanEnv(env);let seq=envKey(env)?opts.envSeq||++envSeq:0;if(acp){const pid=toPersonaId(rawId),policyChanged=wantInbox&&opts.inboxPolicy!==void 0&&acp.inboxPolicyKey!==nextPolicyKey,guestChanged=wantGuest&&opts.guestPolicy!==void 0&&acp.guestPolicyKey!==nextGuestKey,originMismatch=!!acp.inbox!==wantInbox||!!acp.guest!==wantGuest||!!acp.enforceReadonly!==!!roProfile||(acp.readonlyProfile?.key||"")!==(roProfile?.key||"")||opts.restartWorker===!0||policyChanged||guestChanged||acp.writeProfile?.key!==writeProfile?.key,busy=!!(acp.recycling||acp.startFlight||acpBusy(acp,0)||promptTurns.has(pid)||permissionAsks.get(rawId)?.size||rewinding.has(pid)||forking.has(pid)||!opts.fromTurn&&activeTurns.has(pid)),signInStale=isSignInStale(acp),binaryStale=acp.binaryGen!==currentBinaryGen&&(!acp.proc||!acp.inbox&&!acp.guest),channelChanged=!!(spec&&acp.poolKey!==target.key),desired=desiredEnv(acp,env,seq),desiredKey=envKey(desired),nextSeq=Math.max(seq,acp.envSeq),envChanged=!!acp.proc&&!!desiredKey&&envMoved(acp.assistantEnv,desired),canRetireEnv=(!acp.inbox||hasToken(opts.originToken))&&(!acp.guest||hasToken(opts.guestToken));if(originMismatch){if(busy)throw new RpcError("Antigravity session is busy","busy");env=desired??acp.assistantEnv,seq=nextSeq,retireAssistantAcp(acp,void 0,"origin_changed"),acp=void 0}else if((channelChanged||signInStale||binaryStale||envChanged&&canRetireEnv)&&!busy&&(!acp.proc||!acpProtected(acp, true))){env=desired??acp.assistantEnv,seq=nextSeq,!spec&&acp.channelSpec&&(target=acp.channelSpec);const reason=signInStale?"stale:sign_in":binaryStale?"stale:binary_update":channelChanged?"channel_changed":"stale:env_changed";reason==="stale:env_changed"&&log("agy acp: replacing the process (assistant environment changed)"),retireAssistantAcp(acp,void 0,reason),acp=void 0}else{if(acp.proc||busy)noteEnv(acp,env,seq);else if(desired||spec){spec&&(acp.channelSpec=spec,acp.unsetEnv=[...!spec.keyMode||spec.env||spec.key!==defaultChannel.key?NATIVE_UNSET:[],...acp.inbox||acp.guest?["ANTIGRAVITY_GEMINI_DIR","ANTIGRAVITY_PERM_GRANTS"]:[]]),desired&&(acp.assistantEnv=desired,desiredKey&&(acp.envSeq=nextSeq)),acp.pendingAssistantEnv=void 0;const ch=acp.channelSpec||defaultChannel,inboxEnv=(acp.inbox||acp.guest)&&acp.inboxPolicyDir?{ANTIGRAVITY_CLI_CONFIG_DIR:join(acp.inboxPolicyDir,"gemini","antigravity-cli")}:null;acp.env=mergeAcpEnv({...acp.assistantEnv||{},...ch.env||{},...inboxEnv||{}})}return acp}}if(wantGuest){const written=writeGuestSettings(agyDir,`guest-${rawId}-${newToken()}`,{channelSpec:target,guestPolicy:rawGuestPolicy,home});activeInboxSettings.add(written.policyDir),guestSessions.set(rawId,{policy:written.policy,rawPolicy:rawGuestPolicy,settingsPath:written.filePath});try{acp=makeAcp(!0,env,target,target.key,{guest:!0,inboxPolicyDir:written.policyDir,inboxSettingsPath:written.filePath,inboxGeminiDir:written.geminiDir,inboxAgyConfigDir:written.agyConfigDir,guestPolicyKey:JSON.stringify(written.policy),guestTools:written.policy.tools,envSeq:seq})}catch(err){activeInboxSettings.delete(written.policyDir),removeInboxSettings(agyDir,written.policyDir);throw err}return bindAssistant(acp,rawId),acp}if(wantInbox){const written=writeInboxSettings(agyDir,`inbox-${rawId}-${newToken()}`,{channelSpec:target,inboxPolicy:rawPolicy,home});activeInboxSettings.add(written.policyDir),inboxSessions.set(rawId,{policy:written.policy,rawPolicy,settingsPath:written.filePath});try{acp=makeAcp(!0,env,target,target.key,{inbox:!0,inboxPolicyDir:written.policyDir,inboxSettingsPath:written.filePath,inboxGeminiDir:written.geminiDir,inboxAgyConfigDir:written.agyConfigDir,inboxPolicyKey:JSON.stringify(written.policy),inboxDenyPatterns:written.policy.denyPaths,envSeq:seq})}catch(err){activeInboxSettings.delete(written.policyDir),removeInboxSettings(agyDir,written.policyDir);throw err}return bindAssistant(acp,rawId),acp}return inboxSessions.delete(rawId),guestSessions.delete(rawId),a2aTokens.delete(toPersonaId(rawId)),acp=makeAcp(!0,env,target,target.key,{writeProfile,readonlyProfile:roProfile,envSeq:seq}),bindAssistant(acp,rawId),acp}function retireAssistantAcp(acp,stopErr,reason="idle"){acp.idleRetiredSeq=acp.proc&&!stopErr&&(reason==="idle"||reason==="capacity")?acp.sequence:0;acp.pendingAssistantEnv=void 0;const rawId=acp.assistantId,bound=assistantAcps.get(rawId)===acp;bound&&(assistantAcps.delete(rawId),acp.bound=!1,rt.assistantPid(toPersonaId(rawId),0)),syncReaper();const retiring=Promise.all([acp.stop(stopErr,reason),retiringAssistants.get(rawId)]).then(()=>{cleanupAcpInboxSettings(acp),clients.delete(acp),retiringAssistants.get(rawId)===retiring&&retiringAssistants.delete(rawId)});return bound&&retiringAssistants.set(rawId,retiring),retiring}function reapAssistants(){maybeSweepOrphans(!1),checkCredentials();const now=Date.now(),hold=(a,work)=>work?(a.lastUsed=now,!0):a.recycling||acpBusy(a,0)?(a.idleLeases>0&&a.leases===a.idleLeases&&!(a.waitingLeases>0)&&!a.permissionRequests&&!autoFallbacks.size||(a.lastUsed=now),!0):!1;let states;
const working=acp=>acpProtected(acp,!1,states??=readConversationStates()),idlePolicy=assistantIdlePolicy(assistantAcpConfig,{graceMs:assistantAcpGraceOpt,idleMs:assistantAcpIdleMs,liveMemory:options.availableMemoryBytes===void 0,readAvailable:options.readAvailableMemoryBytes,platform:options.platform}),tierOf=(id,a)=>a.inbox||a.guest?0:watchedRawIds.has(id)?2:1;let idleCount=0;for(const[rawId,acp]of[...assistantAcps].sort((a,b)=>tierOf(b[0],b[1])-tierOf(a[0],a[1])||b[1].lastUsed-a[1].lastUsed)){if(detectStuckIdleSession(rawId,acp)){void recoverStuckIdleSession(rawId,"reaper",{acp});continue}const pid=toPersonaId(rawId),stale=staleReason(acp);
if(hold(acp,hasLiveWork(pid)||forking.has(pid)||rewinding.has(pid)))continue;
if(acp.proc&&working(acp)){acp.lastUsed=now;continue}
const expired=assistantAcpIdleMs>0&&now-acp.lastUsed>=assistantAcpIdleMs;
if(stale||expired){stale&&log(`agy acp: replacing the process (${stale})`),retireAssistantAcp(acp,void 0,stale?`stale:${stale}`:"idle");continue}
if(acp.proc){const nextIdle=idleCount+1;if(nextIdle>idlePolicy.hardCap||nextIdle>idlePolicy.softCap&&(idlePolicy.graceMs<=0||now-acp.lastUsed>=idlePolicy.graceMs))retireAssistantAcp(acp,void 0,"capacity");else idleCount=nextIdle}}
for(const[key,acp]of[...acpPool.entries()]){if(acp.proc&&!acp.recycling){let soleId="";for(const[id,rec]of acp.loadedSessions){if(!(rec?.loadedAt>0)||rec.inspectOnly)continue;if(soleId){soleId="";break}soleId=id}if(soleId&&detectStuckIdleSession(soleId,acp)){void recoverStuckIdleSession(soleId,"reaper",{acp});continue}}const isDefault=key===acpPool.defaultKey,superseded=!isDefault&&acpPool.isSuperseded(key,acp);if(!acp.proc&&!superseded||hold(acp,sharedBusy(key)))continue;const stale=staleReason(acp);if(superseded||stale||sharedAcpIdleMs>0&&now-acp.lastUsed>=sharedAcpIdleMs){if(working(acp)){acp.lastUsed=now;continue}retireShared(key,acp,stale,superseded?"superseded":"idle")}}
for(const acp of[...clients])signInGraceExpired(acp,now)&&forceReplaceSignInAcp(acp);
pumpSharedStarts();
if(pendingSharedStarts.size){const retiring=[...clients].filter(a=>!a.isAsst&&a.recycling).length,needed=Math.max(0,pendingSharedStarts.size-retiring),candidates=[];for(const[key,acp]of acpPool.entries()){if(!acp.proc||acp.recycling||hold(acp,sharedBusy(key)))continue;if(working(acp)){acp.lastUsed=now;continue}candidates.push({key,acp})}candidates.sort((a,b)=>a.acp.lastUsed-b.acp.lastUsed||a.acp.sequence-b.acp.sequence);for(const{key,acp}of candidates.slice(0,needed))retireShared(key,acp,"","capacity")}
syncReaper(),syncSignInGraceTimer(now)}let catalog=[],catalogTimer;const defaultCatalog={};const catalogEveryMs=options.catalogEveryMs??0,catalogTtlMs=options.catalogTtlMs??3e5,catalogMaxMs=options.catalogMaxMs??36e5;const cn=()=>workEpoch+workClock();let discoveredGeneration=-1,signedOut=!1,signInGraceTimer,signInGraceAt=0;const accountRecycleMs=options.accountRecycleMs??3e5,catalogAbort=new AbortController,update=options.update?.store&&typeof options.update.name=="string"&&typeof options.update.hash=="string"?{...options.update,name:wirePackageName(options.update.name)}:void 0,idleCheckMs=options.idleCheckMs??5e3;let want="",wantAt=0;const bad=new Set;let installing=!1,exiting=!1,idleTimer,updateRetry,updateRetryHash="",updateOfferHash="",autoAvailable;const launcherEntry=(model,list)=>({name:launcherName,agent:RUNTIME,...displayName!==LABEL?{display_name:displayName}:{},...assistantFor?{assistant_for:assistantFor}:{},...autoAvailable===!1?{permission_modes:AGY_NO_AUTO_MODES}:{},...model!==void 0?{model}:{},models:list}),launchers=[launcherEntry(void 0,[])];const modelId=v=>{const s=typeof v=="string"?v.trim():"";return s.length<257&&/^~?[A-Za-z0-9][A-Za-z0-9._/:@[\]-]*$/.test(s)?s:""};function publishLaunchers(){const configured=readAgySettings().model,selected=catalog.find(m=>m.default)||(catalog.length?findModelEntry(catalog,configured):void 0),published=modelId(selected?.id)||(!catalog.length?modelId(configured):"")||void 0;rt.launchersChanged([launcherEntry(published,catalog)])}function noteAutoAvailability(available){typeof available!="boolean"||autoAvailable===available||(autoAvailable=available,publishLaunchers(),rt.sessionsChanged())}function extractAvailableModes(res){const ids=new Set;if(Array.isArray(res?.modes?.availableModes))for(const m of res.modes.availableModes)typeof m?.id=="string"&&m.id&&ids.add(m.id);if(!ids.size&&Array.isArray(res?.configOptions)){const opt=res.configOptions.find(o=>o?.id==="mode");if(Array.isArray(opt?.options))for(const o of opt.options){const id=o?.value||o?.id;typeof id=="string"&&id&&ids.add(id)}}return ids.size?ids:null}function observeAvailableModes(rawId,res){const avail=extractAvailableModes(res);avail&&(rawId&&sessionAvailableModes.set(rawId,avail),noteAutoAvailability(avail.has("auto")))}function isAutoModeRefusal(err){return!!(err&&!err.invalidSession&&!err.modeUnsupported&&typeof err.code=="number"&&AUTO_MODE_REFUSAL.test(`${err.message||""} ${JSON.stringify(err.data??"")}`))}function sessionCapabilitiesOf(rawId,isAsst){if(isGuestSession(rawId))return{rewind:!1,fork:!1,permission_modes:["default"]};if(isInboxSession(rawId))return{rewind:!1,fork:!1,permission_modes:INBOX_PERMISSION_MODES};if(isReadonlySession(rawId))return{permission_modes:["default"]};const restricted=autoAvailable===!1||sessionModes.get(rawId)?.autoRefused;return restricted?{permission_modes:AGY_NO_AUTO_MODES}:void 0}function publishModels(entries=catalog){catalog=mapModels(entries,readAgySettings().model),publishLaunchers()}const channelCatalogs=new Map,catalogDeferred=new Map,catalogIdleMs=options.catalogIdleMs??1e4;let catalogIdleTimer;
function catalogFor(spec){return!spec||spec.key===defaultChannel.key?catalog:channelCatalogs.get(spec.key)?.models??[]}
async function gatedDiscoverModels(...args){await coldStartGate.wait({signal:catalogAbort.signal,maxMs:coldStartGateMs,busy:gateStartedAt=>coldStartBusy(null,gateStartedAt),log});return discoverModels(...args)}
function coldStartBusy(candidate,gateStartedAt=Date.now()){
const longMs=coldStartGateMs>0?coldStartGateMs:0,tracked=new Set,isBusy=(map,time)=>{for(const[pid,v]of map){tracked.add(toAgyId(pid));if(v.acp===candidate||v.acp?.startWaiting)continue;const s=time(v);if(!(longMs>0&&Number.isFinite(s)&&gateStartedAt-s>=longMs))return!0}};
return isBusy(activeTurns,v=>v.turn?.startedAt)||isBusy(promptTurns,v=>v.startedAt)||isBusy(autonomousTurns,v=>Date.parse(v.startedIso||""))?"tracked":[...readConversationStates()].some(([id,state])=>!tracked.has(id)&&nativeWorking(withoutStaleWorking(id,state))&&!isAbandonedNativeWorking(id,state,gateStartedAt))?"external_native_working":!1}
// Older native stores can have a placeholder summary even though the
// conversation has a complete export. A zero count alone proves nothing.
function placeholder(s) {
  return s?.status === "" && s.step_count === 0 && s.last_user_input_step_index === -1 &&
    s.not_fully_idle === 0 && s.killed === 0 && s.last_modified_time?.startsWith?.("0001-01-01 ")
}
let savedAt = 0, savedRows
async function savedInventory(fresh) {
  const at = Date.now()
  if (!fresh && at >= savedAt && at - savedAt < 15000) return savedRows
  const rows = await new Promise(resolve => {
    execFile(agyBin, ["conversations", "list", "--limit", "0"], {
      env: { ...baseEnv, ANTIGRAVITY_CLI_CONFIG_DIR: agyDir, AGY_CLI_DISABLE_AUTO_UPDATE: "true" },
      timeout: 1500, windowsHide: true, maxBuffer: 4 * 1024 * 1024
    }, (err, text) => {
      if (err) return resolve()
      const [total, blank, header, ...lines] = text.trimEnd().split(/\r?\n/)
      if (blank || !/^ID\s+SIZE\s+MODIFIED\s+STATUS\s+TITLE$/.test(header) ||
          Number(/^Saved conversations: (\d+)\b/.exec(total)?.[1]) !== lines.length) return resolve()
      const result = new Map()
      for (const line of lines) {
        const m = /^(\S+)\s+[\d.]+\s+[KMGT]?B\s+(\d{4}-\d\d-\d\d \d\d:\d\d)\s+(\S+)/.exec(line)
        if (!m || !CONVERSATION_ID.test(m[1]) || result.has(m[1])) return resolve()
        result.set(m[1], m[3] === "idle" ? m[2] : "")
      }
      resolve(result)
    })
  })
  if (at >= savedAt) { savedAt = at; savedRows = rows }
  return rows
}
// Never infer completion from the last parsable fragment. Both the
// native revision and the last complete export have to agree. Cache
// only the structural validation of an unchanged file, not permission
// to switch. Do not retain message text.
const completeExports = new Map()
function savedReply(id, stamp, mtime, index) {
  if (!stamp || !mtime || !Number.isSafeInteger(index) || index < 1) return false
  try {
    const current = summaryDb(id).point(id)
    if (!placeholder(current) || !quietUnspecified(id, current, false, false, mtime)) return false
    const dir = brainDirOf(id), ver = transcriptVersion(dir, true)
    if (!ver || ver.mtimeMs !== mtime || ver.size > 8 * 1024 * 1024) return false
    const store = join(agyDir, "conversations", id)
    const pb = statSync(store + ".pb")
    const minute = ms => new Date(ms - new Date(ms).getTimezoneOffset() * 60000).toISOString().slice(0, 16).replace("T", " ")
    if (!pb.isFile() || !pb.size || Date.now() - pb.mtimeMs < 60000 ||
        minute(pb.mtimeMs) !== stamp || minute(mtime) !== stamp) return false
    for (const ext of [".db", ".db-wal"]) {
      try {
        if (statSync(store + ext).mtimeMs > pb.mtimeMs) return false
      } catch (e) { if (e.code !== "ENOENT") return false }
    }
    const key = ver.key + ":" + index
    if (completeExports.get(id) !== key) {
      const text = readFileSync(ver.target, "utf8")
      if (!text.endsWith("\n")) return false
      const lines = text.slice(0, -1).split("\n")
      if (lines.length !== index + 1) return false
      let input = false
      for (let i = 0; i <= index; i++) {
        const step = JSON.parse(lines[i])
        if (step.step_index !== i) return false
        if (step.type === "USER_INPUT") input = true
        if (i === index && (step.type !== "PLANNER_RESPONSE" || step.status !== "DONE" ||
            step.source !== "MODEL" || !step.content?.trim() || step.tool_calls?.length || step.error)) return false
      }
      if (!input || transcriptVersion(dir, true)?.key !== ver.key) return false
      if (completeExports.size > 256) completeExports.clear()
      completeExports.set(id, key)
    }
    return true
  } catch { return false }
}
// A separately configured local companion can see turns running in the
// user's own client. Neither a missing launch record nor an idle ACP alone
// proves independence. Require fresh native running evidence as well.
function checkIdle(rows) {
  const all = readConversationStatesChecked()
  return !profileSummaryFailures.size && ![...all].some(([id, state]) =>
    nativeWorking(state) && (state.status !== "CASCADE_RUN_STATUS_RUNNING" || state.killed ||
      [...clients].some(c => c.isSessionLoaded(id)) ||
      !rows.some(r => r.session_id === toPersonaId(id) && r.capabilities?.independent_turn))) &&
    !turnsBusy() && !summaryReadFailure.count && !pendingSharedStarts.size &&
    !forking.size && !rewinding.size && !checkTurns.size && !cutChecks.size && !autoFallbacks.size &&
    ![...clients].some(c => c.startFlight || c.startFlights?.size)
}
function turnsBusy(){return promptTurns.size>0||activeTurns.size>0||autonomousTurns.size>0||[...clients].some(acp=>acp.permissionRequests>0)}
function deferCatalog(key,params,automatic){const prev=catalogDeferred.get(key);(!prev||prev.automatic||!automatic)&&catalogDeferred.set(key,{params,automatic}),!catalogIdleTimer&&!stopped&&(catalogIdleTimer=setInterval(()=>{if(stopped||turnsBusy())return;clearInterval(catalogIdleTimer),catalogIdleTimer=void 0;const due=[...catalogDeferred.values()];catalogDeferred.clear();for(const d of due)models({...d.params,refresh:!0},d.automatic).catch(()=>{})},catalogIdleMs),catalogIdleTimer.unref?.())}

function channelState(key){let s=channelCatalogs.get(key);return s||channelCatalogs.set(key,s={}),s}
const isSignedOutErr=err=>!!(err&&err.code!==SIGNIN_TIMEOUT&&(err.authRequired||isAuthenticationRequired(err)||SIGNED_OUT.test(err.message||"")||/\b(?:401|UNAUTHENTICATED)\b/i.test(err.message||""))),isEligibilityErr=err=>/\beligibility check failed\b|not eligible for antigravity/i.test(err?.message||"");
async function models(params={},automatic=!1,strict=!1){
catalogAbort.signal.throwIfAborted();
const spec=params.channel?resolveChannel(params.channel,{markLatest:!1}):defaultChannel,isDefault=spec.key===defaultChannel.key,provider=isDefault?keyMode():spec.keyMode,proxy=provider?void 0:isDefault?options.nativeProxy:proxyFor(spec),state=isDefault?defaultCatalog:channelState(spec.key),ts=!provider&&isNativeOAuthChannel(spec),isAuth=s=>typeof s=="string"&&s.startsWith("account:");
// Reading the current sign-in may yield to another discovery. Its new
// failure owns the next retry, even if the waiting lookup saw a change.
const previousFailure = state.errorStamp
const cs = ts ? await oauthAccount(spec).readStamp() : undefined, SC = "Antigravity sign-in changed"
catalogAbort.signal.throwIfAborted()
const bsOf=()=>state.st!==void 0?state.st:state.aw?.credential?state.aw.credential.stamp??null:void 0,bs=bsOf();
if (ts && bs !== cs && (!params.refresh || automatic) && state.errorStamp && state.errorStamp !== previousFailure &&
    cn() < state.retryAt) throw state.error
if(ts&&bs!==void 0&&bs!==cs){isDefault?(catalog=[],publishLaunchers()):state.models=void 0;state.at=state.retryAt=state.failures=0,state.acp=!1,state.as=0,state.aw=state.error=state.errorStamp=state.st=void 0}
if(ts&&isAuth(cs)&&state.os!=null&&cs!==state.os){isDefault?signedOut=!1:state.signedOut=!1;state.os=state.error=state.errorStamp=void 0,state.retryAt=state.failures=0}
const lastGood=()=>isDefault?catalog:state.models,result=()=>({agent:RUNTIME,models:lastGood()}),isOut=()=>isDefault?signedOut:!!state.signedOut,usable=()=>lastGood()?.length&&(!isOut()||!!state.at&&!state.acp)&&(!ts||!state.acp||!state.aw?.credential||state.aw.credential.stamp!=null&&cs!=null&&state.aw.credential.stamp===cs),check=async()=>{if(proxy)await proxy.check();catalogAbort.signal.throwIfAborted()},cached=async()=>{if(await check(),!usable())throw state.error??new Error("Sign-in required");if(ts){const ns=await oauthAccount(spec).readStamp();if(catalogAbort.signal.throwIfAborted(),!usable())throw state.error??new Error("Sign-in required");const cb=bsOf();if(ns!==cs||cb!==void 0&&cb!==ns){if(!params._r)return models({...params,refresh:!0,_r:!0},automatic,strict);throw new Error(SC)}}return strict&&state.acp?{agent:RUNTIME,models:[]}:(isDefault&&publishModels(),result())},live=(ws=cs)=>{if(stopped||isOut())return;let b;for(const a of clients)a.ready&&a.proc&&!a.closed&&!a.recycling&&!staleReason(a)&&!acpPool.isAuthSuperseded(a)&&a.channelSpec.key===spec.key&&isNativeOAuthChannel(a.channelSpec)&&(!ts||!a.credential||a.credential.stamp!=null&&ws!=null&&a.credential.stamp===ws)&&a.availableModels?.length&&(!b||a.sequence>b.sequence)&&(b=a);return b},idleAcp=(ws=cs)=>{if(stopped||isOut()||!state.acp||!lastGood()?.length||!(state.as>0))return!1;if(ts&&(state.st==null||ws==null||state.st!==ws))return!1;const a=state.aw,acct=a&&oauthAccounts.get(a.channelSpec.id);if(!a||a.proc||a.recycling||a.idleRetiredSeq!==state.as||a.closeError?.signInReplaced)return!1;return a.binaryGen===currentBinaryGen&&!staleReason(a)&&!acpPool.isSuperseded(a.poolKey,a)&&!(acct&&a.sequence<=acct.staleThrough)&&!a.credential?.stale&&a.troubled!==a.sequence&&a.channelSpec.key===spec.key&&isNativeOAuthChannel(a.channelSpec)&&(!ts||!a.credential||a.credential.stamp!=null&&ws!=null&&a.credential.stamp===ws)},fail=async err=>{if(!strict&&err&&!provider&&isNativeOAuthChannel(spec)&&err.code!==SIGNIN_TIMEOUT&&!isSignedOutErr(err)&&(live()||isEligibilityErr(err)&&idleAcp())){await check();const ls=ts?await oauthAccount(spec).readStamp():void 0;if(catalogAbort.signal.throwIfAborted(),ts&&ls!==cs)throw err;const best=live(ls),raw=best?.availableModels,mapped=Array.isArray(raw)?mapModels(raw,readAgySettings().model):[];if(mapped.length){const cb=bsOf();if(ts&&cb!==void 0&&cb!==ls){isDefault?catalog=[]:state.models=void 0;state.at=0,state.st=void 0}const rep=isDefault?!catalog.length||best.sequence>discoveredGeneration:!state.models?.length;return rep&&(state.acp=!0,state.aw=best,state.as=best.sequence,state.st=best.credential?best.credential.stamp??null:ls??null),isDefault?publishModels(rep?raw:void 0):rep&&(state.models=mapped),result()}if(isEligibilityErr(err)&&idleAcp(ls))return isDefault&&publishModels(),result()}throw err},now=cn();
if(!params.refresh&&usable()&&!state.acp&&now-(state.at??0)<catalogTtlMs)return cached();
if((!params.refresh||automatic)&&now<(state.retryAt??0)){
if(!params.refresh&&usable())return cached();
const stamp=state.errorStamp,error=state.error;
if(!stamp||provider)return fail(error);
const was = await stamp
catalogAbort.signal.throwIfAborted()
if (state.errorStamp === stamp) {
  if (was == null || cs == null || was === cs) throw error
  state.retryAt = state.failures = 0
} else {
  if (!params.refresh && usable()) return cached()
  if (!state.flight && cn() < (state.retryAt ?? 0)) return fail(state.error ?? error)
}}
if(!state.flight&&usable()&&turnsBusy())return deferCatalog(spec.key,params,automatic||!params.refresh),strict&&state.acp?{agent:RUNTIME,models:[]}:cached();
const bg=currentBinaryGen;
if(!state.flight||ts&&state.fs!==cs){
catalogDeferred.delete(spec.key);
const generation=processSequence,binGen=currentBinaryGen,base=isDefault&&provider?providerEnv:stripNativeEnv(providerEnv),env=!isDefault&&spec.env?{...base,...spec.env}:base;
profileIdOf(spec.id)&&delete env.ANTIGRAVITY_GEMINI_DIR;
const discover=provider?discoverProviderModels:gatedDiscoverModels,stampBefore=ts?Promise.resolve(cs):void 0,fid=state.fi=(state.fi??0)+1,flight=discover(defaultSharedAcp().bin,{env,proxy,fetchImpl:options.fetchImpl,signal:catalogAbort.signal,timeout:options.modelsTimeoutMs}).then(async entries=>{if(catalogAbort.signal.throwIfAborted(),state.fi!==fid)throw new Error(SC);if(binGen!==currentBinaryGen)return result();if(ts){const ns=await oauthAccount(spec).readStamp();if(catalogAbort.signal.throwIfAborted(),state.fi!==fid||ns!==cs)throw new Error(SC);if(binGen!==currentBinaryGen)return result()}if(isDefault){if(discoveredGeneration=generation,signedOut){signedOut=!1,state.os=void 0;const account=oauthAccount(defaultChannel);account.staleThrough=Math.max(account.staleThrough,generation),account.staleCause=SIGNED_IN_AGAIN,recycleStale(defaultSharedAcp(),0)}publishModels(entries)}else state.models=entries,state.signedOut=!1,state.os=void 0;return state.at=cn(),state.acp=!1,state.as=0,state.aw=void 0,state.st=ts?cs??null:void 0,state.failures=state.retryAt=0,state.error=state.errorStamp=void 0,result()},error=>{if(stopped||binGen!==currentBinaryGen||state.fi!==fid)throw error;state.failures=Math.min((state.failures??0)+1,16);const interval=isDefault&&catalogEveryMs||catalogTtlMs;throw state.retryAt=cn()+Math.min(catalogMaxMs,interval*2**state.failures),isSignedOutErr(error)&&(isDefault?signedOut=!0:state.signedOut=!0,ts&&isAuth(cs)&&(state.os=cs)),state.error?.message!==error.message&&log(`agy model discovery error: ${error.message}`),state.error=error,state.errorStamp=isSignInError(error)?stampBefore:void 0,error}).finally(()=>{state.flight===flight&&(state.flight=state.fs=void 0),isDefault&&scheduleCatalog()});
state.flight=flight,state.fs=cs}
const jfi=state.fi;
if(!params.refresh&&state.at&&lastGood()?.length)return state.flight.catch(()=>{}),cached();
try{return await state.flight}catch(error){if(state.fi!==jfi||bg!==currentBinaryGen)throw error;if(!params.refresh&&!stopped&&usable())return cached();return fail(error)}}

function publishSessionModels(acp,entries){const spec=acp.channelSpec;if(profileIdOf(spec.id)){const s=channelState(spec.key);s.models?.length||(s.models=mapModels(entries,readAgySettings().model),s.acp=!0,s.aw=acp,s.as=acp.sequence,s.st=acp.credential?.stamp)}else!keyMode()&&spec.key===defaultChannel.key&&!spec.keyMode&&acp.sequence>discoveredGeneration&&(defaultCatalog.acp=!0,defaultCatalog.aw=acp,defaultCatalog.as=acp.sequence,defaultCatalog.st=acp.credential?.stamp,publishModels(entries))}async function awaitWithAbort(promise,signal){if(!signal)return promise;if(signal.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});let onAbort;const aborted=new Promise((_,reject)=>{onAbort=()=>reject(signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"}));signal.addEventListener("abort",onAbort,{once:!0})});try{return await Promise.race([promise,aborted])}finally{signal.removeEventListener("abort",onAbort)}}async function withAcp(acp,fn,keepIdle=!1,signal){if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});acp.waitingLeases=(acp.waitingLeases||0)+1;let leased=!1;try{for(;acp.recycling;)await awaitWithAbort(acp.recycling,signal);if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});if(!acp.isAsst&&acp.poolKey!==acpPool.defaultKey&&(acp.closed||!clients.has(acp)))throw new Error("Antigravity worker retired");acp.leases++,keepIdle&&acp.idleLeases++,leased=!0,acp.waitingLeases--;for(;retiringAssistants.has(acp.assistantId);)await awaitWithAbort(retiringAssistants.get(acp.assistantId),signal);if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});return await fn()}finally{leased?(keepIdle&&acp.idleLeases--,acp.leases--,keepIdle||(acp.lastUsed=Date.now())):acp.waitingLeases--,pendingSharedStarts.size&&queueMicrotask(reapAssistants),want&&maybeExit()}}function acpBusy(acp,own){return acp.leases>own||(acp.waitingLeases||0)>0||acp.pending.size>0||acp.permissionRequests>0?!0:acp.isAsst?acp.assistantId&&autonomousTurns.has(toPersonaId(acp.assistantId)):[...autonomousTurns.keys()].some(pid=>{const id=toAgyId(pid);return!isAssistant(id)&&acpPool.poolKeyOf(id)===acp.poolKey})}async function replaceAcp(acp,own,reason,killReason){return acp.recycling||acpBusy(acp,own)||acpProtected(acp, true)?!1:(acp.proc&&(acp.recycling=acp.recycle(reason,!1,killReason).finally(()=>{acp.recycling=void 0}),await acp.recycling),!0)}
async function recycleStale(acp,own){if(acp.binaryGen===currentBinaryGen){const reason=staleReason(acp);reason&&await replaceAcp(acp,own,reason,`stale:${reason}`)}}
function oauthAccount(spec){let account=oauthAccounts.get(spec.id);if(account)return account;const native=spec.id==="native",read=native?options.readCredentialStamp??credentialStampReader({agyDir,keychain:options.credentialKeychain===!0,env:providerEnv}):credentialStampReader({agyDir:spec.env.ANTIGRAVITY_CLI_CONFIG_DIR,keychain:!1,env:spec.env});return account=createOAuthAccount({read,workers:()=>[...clients].filter(acp=>acp.channelSpec.id===spec.id),stopped:()=>stopped,checkMs:credentialCheckMs,graceMs:signInGraceMs,guardMs:reversionGuardMs,replace:forceReplaceSignInAcp,log,changed({count,shared,stamp,resetUsage,now}){if(native&&resetUsage&&usageWindows.reset(),!count)return;shared&&acpPool.bumpAuthGeneration(spec,w=>w.proc&&!w.recycling&&!w.closed&&w.binaryGen===currentBinaryGen&&w.credential?.sequence===w.sequence&&!w.credential.stale&&w.credential.stamp===stamp);for(const[key,state]of channelCatalogs)key.startsWith(`${spec.id}\0`)&&(state.at=state.retryAt=state.failures=0);native&&(defaultCatalog.at=defaultCatalog.retryAt=defaultCatalog.failures=0),log(`agy sign-in changed under ${count} running agy acp process${count>1?"es":""}; replacing ${count>1?"them":"it"} (grace ${signInGraceMs}ms)`),reapAssistants(),syncSignInGraceTimer(now)}}),oauthAccounts.set(spec.id,account),account}
function recoveryFor(spec){if(isNativeOAuthChannel(spec))return oauthAccount(spec).recovery;let recovery=authRecoveryByPool.get(spec.key);return recovery||authRecoveryByPool.set(spec.key,recovery=new NativeOAuthRecovery),recovery}
function watchesAccount(acp){const spec=acp.channelSpec;return isNativeOAuthChannel(spec)&&(spec.id!=="native"||!keyMode())}
function isSignInStale(acp){return!!(acp?.proc&&acp.credential?.sequence===acp.sequence&&acp.credential.stale)}
function signInGraceExpired(acp,now){return isSignInStale(acp)&&Number.isFinite(acp.credential.deadlineAt)&&now>=acp.credential.deadlineAt}
function pruneRetiredStamps(){for(const account of oauthAccounts.values())account.prune()}
function syncSignInGraceTimer(now=Date.now()){if(stopped){clearTimeout(signInGraceTimer),signInGraceTimer=void 0,signInGraceAt=0;return}let earliest=1/0;for(const acp of clients)!acp.recycling&&isSignInStale(acp)&&Number.isFinite(acp.credential.deadlineAt)&&acp.credential.deadlineAt<earliest&&(earliest=acp.credential.deadlineAt);if(!Number.isFinite(earliest)){clearTimeout(signInGraceTimer),signInGraceTimer=void 0,signInGraceAt=0;return}if(signInGraceTimer&&signInGraceAt<=earliest)return;clearTimeout(signInGraceTimer),signInGraceAt=earliest,signInGraceTimer=setTimeout(()=>{signInGraceTimer=void 0,signInGraceAt=0,stopped||reapAssistants()},Math.max(0,Math.min(earliest-now,2147483647))),signInGraceTimer.unref?.()}function forceReplaceSignInAcp(acp){if(!acp?.proc||acp.recycling)return;const err=Object.assign(new Error(SIGNED_IN_AGAIN),{signInReplaced:!0});log(`agy acp: replacing the process (${SIGNED_IN_AGAIN}; grace period elapsed while busy)`);const cancelledSessions=new Set;for(const[pid,runner]of activeTurns)runner.acp===acp&&(runner.turn?.retry?.abort(err),cancelledSessions.add(toAgyId(pid)));for(const[pid,turn]of autonomousTurns)turn.acp===acp&&cancelledSessions.add(toAgyId(pid));for(const rawId of cancelledSessions)withdrawPermissionAsks(rawId,SIGNED_IN_AGAIN,acp),acp.cancel(rawId,"sign_in_changed").catch(()=>{});if(acp.isAsst){if(acp.assistantId&&assistantAcps.get(acp.assistantId)===acp)retireAssistantAcp(acp,err,"sign_in");else acp.recycling=acp.stop(err,"sign_in").finally(()=>{cleanupAcpInboxSettings(acp),clients.delete(acp),acp.recycling=void 0,syncReaper(),want&&maybeExit()});return}const key=acp.poolKey;if(acpPool.pools.get(key)===acp)retireShared(key,acp,"","sign_in",err);else acp.recycling=acp.stop(err,"sign_in").finally(()=>{clients.delete(acp),acp.recycling=void 0,pumpSharedStarts(),syncReaper(),want&&maybeExit()})}
async function drainProfile({id}){if(!profileIdOf(id))throw new RpcError("Invalid Antigravity profile","channel_invalid");drainedProfiles.add(id),profileSpecs.delete(id);const error=new RpcError("Antigravity profile removed","channel_required"),workers=[...clients].filter(acp=>acp.channelSpec.id===id);await Promise.all(workers.map(async acp=>{if(acp.recycling&&await acp.recycling,acp.isAsst)return retireAssistantAcp(acp,error,"sign_in");retireShared(acp.poolKey,acp,"","sign_in",error),await acp.recycling}));const dir=profileDirs.get(id)??managedProfileDir(profileIdOf(id));summaryStores.get(dir)?.close(),summaryStores.delete(dir),profileDirs.delete(id),profileSummaryFailures.delete(id),oauthAccounts.delete(id);for(const key of channelCatalogs.keys())key.startsWith(`${id}\0`)&&channelCatalogs.delete(key);return{drained:!0}}
function noteProcessCredential(acp){acp.credential=void 0,watchesAccount(acp)&&oauthAccount(acp.channelSpec).noteProcess(acp)}
function checkCredentials(force = false, spec) {
  if (spec) return oauthAccounts.get(spec.id)?.check(force);
  const flights = [...oauthAccounts.values()].map(account => account.check(force)).filter(Boolean);
  if (flights.length) return Promise.all(flights);
}
function staleReason(acp){if(acp.binaryGen!==currentBinaryGen)return"the Antigravity CLI binary was updated";if(!acp.proc)return"";if(isSignInStale(acp))return SIGNED_IN_AGAIN;const account=oauthAccounts.get(acp.channelSpec.id);return account&&acp.sequence<=account.staleThrough?account.staleCause:acp.troubled===acp.sequence?SIGN_IN_ERROR:acp.launchDirLost?.()?"its temporary start directory was deleted":acp.mcpDiscoveryStaleReason?.()||""}
function preExecAuthError(err){return isAuthenticationRequired(err)?new RpcError("Authentication required: Antigravity is not signed in. Sign in before retrying.","agy_not_logged_in",{delivered:"none",retryable:!1}):err}
function noteAccountTrouble(acp,info){if(stopped||!acp?.proc||!info||typeof info!="object")return;const text=`${info.turn_error??""} ${info.message??""}`,verification=/\bverification required\b/i.test(text),authError=SIGNED_OUT.test(text)||isAuthenticationRequired(info)||["failed","retry_exhausted"].includes(info.authRecovery);if(!(verification||authError)||!watchesAccount(acp))return;const account=oauthAccount(acp.channelSpec);checkCredentials(!0,acp.channelSpec);const now=Date.now();acp.sequence<=account.staleThrough||acp.troubled===acp.sequence||now-account.troubleAt<accountRecycleMs||(account.troubleAt=now,verification?acp.troubled=acp.sequence:(account.staleThrough=processSequence,account.staleCause=SIGN_IN_ERROR,log(`${SIGN_IN_ERROR}. Replacing this channel's workers once idle.`)),reapAssistants())}
function noteNativeTrouble(acp,steps){const now=Date.now();for(const step of steps){const at=Date.parse(step?.created_at||"");step?.turn_error&&Number.isFinite(at)&&now-at<accountRecycleMs&&noteAccountTrouble(acp,step.turn_error)}}async function setNativeModel(acp,rawId,model,timeoutMs,opts){try{return await acp.setModel(rawId,model,timeoutMs,opts)}catch(err){throw !err?.resourceError&&UNKNOWN_MODEL.test(`${err?.message||""} ${JSON.stringify(err?.data??"")}`)&&(err.unknownModel=model),err}}async function recycleForModel(acp,model){if(acp.inbox||acp.guest||acpBusy(acp,1))return;let discovered;try{discovered=(await models(acp.channelSpec.key!==defaultChannel.key&&acp.channelSpec?{refresh:!0,channel:acp.channelSpec}:{refresh:!0},!1,!0)).models}catch(err){log(`agy model discovery error: ${err.message}`);if(err?.code===SIGNIN_TIMEOUT||err?.authRequired||SIGNED_OUT.test(err?.message||""))throw err;return}const entry=discovered.find(candidate=>candidate.id===model||candidate.name===model),listed=discovered.map(candidate=>candidate.id).join(`
`),last=acp.freshRejection;if(!(!entry||last?.sequence===acp.sequence&&last.model===entry.id&&last.listed===listed)&&await replaceAcp(acp,1,`it does not know ${entry.id}, which agy models lists`))return{model:entry.id,listed}}async function retryStaleModels(acp,attempt,signal){try{return await attempt()}catch(err){if(signal?.aborted)throw err;const recycled=err?.unknownModel?await recycleForModel(acp,err.unknownModel):void 0;if(!recycled||signal?.aborted)throw err;try{return await attempt()}catch(again){throw again?.unknownModel&&(acp.freshRejection={sequence:acp.sequence,...recycled}),again}}}function recordNativeMode(acp,rawId,nativeMode,modeRequest=!1){if(typeof nativeMode!="string"||!nativeMode)return;if(acp?.enforceReadonly||isReadonlySession(rawId)){const cur=readStoredMode(rawId)||{};sessionModes.set(rawId,{...cur,nativeMode,mode:"default",requestedMode:"default",autoRequested:!1,autoRefused:!1,applyingAuto:!1});return}const inbox=!!(acp?.inbox||isInboxSession(rawId)),guest=!!(acp?.guest||isGuestSession(rawId)),cur=readStoredMode(rawId)||{},rawMapped=agyModeToPersona(nativeMode),mapped=guest?"default":inbox&&(rawMapped==="auto"||rawMapped==="plan")?"default":rawMapped;if(cur.autoRequested&&!modeRequest)return;if(cur.autoRequested&&mapped==="default"){if(inbox||guest){sessionModes.set(rawId,{...cur,nativeMode,mode:"default",requestedMode:"default",autoRequested:!1,autoRefused:!0,applyingAuto:!1});return}noteAutoAvailability(!1),sessionModes.set(rawId,{...cur,nativeMode,mode:"default",autoRefused:!0}),cur.applyingAuto||fallbackRefusedAuto(acp,rawId).catch(error=>log(`agy auto fallback: ${error.message}`));return}cur.autoRequested&&mapped==="auto"&&noteAutoAvailability(!0);const initialBypass=!inbox&&!cur.mode&&!cur.autoRequested&&configuredMode()==="bypassPermissions",keepBypass=cur.mode==="bypassPermissions"&&["acceptEdits","default"].includes(mapped);sessionModes.set(rawId,{...cur,nativeMode,mode:initialBypass||keepBypass?"bypassPermissions":mapped,autoRequested:mapped==="auto"?cur.autoRequested:!1,autoRefused:mapped==="auto"?!1:cur.autoRefused})}function sessionConfiguration(acp,rawId,result,modeRequest=!1){if(!result)return;
const nativeModel = acpModelId(result), loaded = acp.loadedSessions.get(rawId);
if (loaded && nativeModel) loaded.acpModel = nativeModel;
observeAvailableModes(rawId,result),result.models?.availableModels&&publishSessionModels(acp,result.models.availableModels),result.models?.currentModelId&&sessionModels.set(rawId,result.models.currentModelId),recordNativeMode(acp,rawId,result.currentModeId,modeRequest),recordNativeMode(acp,rawId,result.modes?.currentModeId,modeRequest);const config=result.configOptions;if(Array.isArray(config)){if (loaded) {
  loaded.configOptions = config;
  loaded.configOptionsSeq = loaded.opSeq;
}
const model=config.find(option=>option.category==="model"||option.id==="model")?.currentValue,effort=config.find(option=>option.id==="thought_level")?.currentValue,mode=config.find(option=>option.id==="mode")?.currentValue,activeModel=model||result.models?.currentModelId||sessionModels.get(rawId);if(isOrchestratorModel(activeModel)?dropStoredEffort(rawId):effort&&sessionModes.set(rawId,{...readStoredMode(rawId),effort}),recordNativeMode(acp,rawId,mode,modeRequest),model){const entries=catalogFor(acp.channelSpec),cur=sessionModels.get(rawId)||"",variant=isOrchestratorModel(model)?entries.find(entry=>entry.id===model):entries.find(entry=>entry.id===`${model}-${effort}`)||entries.find(entry=>entry.id===model),inferred=!variant&&effort&&!isOrchestratorModel(model)&&EFFORT_SUFFIX.test(cur)&&cur.replace(EFFORT_SUFFIX,"").toLowerCase()===model.replace(EFFORT_SUFFIX,"").toLowerCase()?`${model.replace(EFFORT_SUFFIX,"")}-${effort}`:void 0;(variant?.id||inferred)&&sessionModels.set(rawId,variant?.id||inferred)}}rt.sessionsChanged()}const rt=createRuntime({checkIdle,listSessions,listHistory,items,cursor,item,image,send,editQueue,sendNow,interrupt,start,rename,close,modes,models,check,rewind,fork,watchChanged,updateBinary,drainProfile,checkResume,checkOrchestrator},{runtime:runtimeId,name:displayName,agent:RUNTIME,version:"0.1.0",launcher:launcherName,modelSwitch:!0,launchers,assistant:!0,keepAlways:!0,readonly:!0,supervisionPolicy:!0,openingRecord:!0,taskInstructions:!0,standingMemory:options.remoteAgent!==!0,channelScope:!0,...options.remoteAgent===!0?{remoteAgent:!0,requires:["remote_agent"]}:{assistantEnvironment:!0,assistantWriteBoundary:!0,assistantWriteProfiles:!0,enforceReadonly:!0,inboxPolicy:!0,guestIsolation:!0},socketPath:options.socketPath,connect:options.connect,instance:options.instance,companionSource:options.companionSource??"external",companionHash:options.companionHash,companionVersion:options.companionVersion??"0.1.0",dataDir:options.remoteAgent===!0?void 0:agyDir,log,onHub,...update?{package:{name:update.name,hash:update.hash},onHello:helloUpdate,onUpdate:offer=>{takeUpdate(offer)}}:{},retryMs:options.retryMs,pushDelayMs:options.pushDelayMs,pushMinIntervalMs:options.pushMinIntervalMs??(options.pushDelayMs!==void 0?0:1e3)});const liveListPushMs=options.liveListPushMs??(options.pushDelayMs!==void 0?Math.max(options.pushDelayMs,0):1500),syncAppendFlights=new Map;function scheduleSyncAppendAsync(rawId,turn){const holder=turn||null;if(holder?holder.syncAppendFlight:syncAppendFlights.has(rawId))return;const p=syncTranscriptAppendAsync(rawId).catch(()=>{}).finally(()=>{holder?holder.syncAppendFlight===p&&(holder.syncAppendFlight=null):syncAppendFlights.get(rawId)===p&&syncAppendFlights.delete(rawId)});holder?holder.syncAppendFlight=p:syncAppendFlights.set(rawId,p)}function onUpdate(acp,params){const rawId=params?.sessionId,upd=params?.update;if(!rawId||!upd)return;acp.lastUsed=Date.now();const pid=toPersonaId(rawId);switch(upd.sessionUpdate){case"config_option_update":{const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedModel=ld.appliedMode=ld.appliedEffort=ld.appliedOrch=void 0);sessionConfiguration(acp,rawId,upd);break}case"session_info_update":typeof upd.title=="string"&&upd.title.trim()&&(restorePersonaTitle(rawId),!manualTitles.has(rawId))&&(sessionTitles.set(rawId,upd.title.trim()),rt.sessionsChanged());break;case"current_mode_update":{const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedMode=void 0,ld.modeRevision=(ld.modeRevision??0)+1,typeof upd.currentModeId=="string"&&(ld.lastModeUpdate=upd.currentModeId));typeof upd.currentModeId=="string"&&(recordNativeMode(acp,rawId,upd.currentModeId,!0),rt.sessionsChanged());break}case"agent_thought_chunk":{const chunk=upd.content?.text,turn=typeof chunk=="string"&&chunk&&liveTurnForUpdate(acp,rawId,pid,!!chunk.trim());typeof chunk=="string"&&chunk.trim()&&acp.noteSessionProgress?.(rawId);if(turn){turn.live?.onChunk("thought",chunk),chunk.trim()&&(markForeground(rawId,pid,turn),syncLiveWake(rawId,pid,turn,!0));let changed=!1;if(turn.activeThoughtStep){const before=turn.activeThoughtStep.thinking.trim();turn.activeThoughtStep.thinking+=chunk,turn.activeThoughtStep.thinking.trim()!==before&&(markDirtySeq(pid,turn.activeThoughtStep.step_index+1),changed=!0)}else if(turn.pendingThought+=chunk,turn.pendingThought.trim()){const th=turn.pendingThought;commitLiveText(pid,turn),flushDeferredSteer(turn),turn.activeThoughtStep=livePlanner(pid,turn,{thinking:th}),turn.pendingThought="",changed=!0}changed&&!turn.thoughtTimer&&(turn.thoughtTimer=setTimeout(()=>{turn.thoughtTimer=void 0,liveTurnOf(pid)===turn&&syncTranscriptAppend(rawId)},150),turn.thoughtTimer.unref?.())}break}case"agent_message_chunk":{const chunk=upd.content?.text;if(typeof chunk=="string"&&chunk){chunk.trim()&&acp.noteSessionProgress?.(rawId);const probe=checkTurns.get(rawId);if(probe){probe.text+=chunk;break}const turn=liveTurnForUpdate(acp,rawId,pid,!!chunk.trim());turn&&(turn.live?.onChunk("message",chunk),chunk.trim()&&(markForeground(rawId,pid,turn,void 0,!1),turn.gateRuleDenials?.length&&(turn.repliedAfterGateRule=!0),syncLiveWake(rawId,pid,turn,!0),flushDeferredSteer(turn)&&syncTranscriptAppend(rawId)),turn.newMessage&&(turn.streamingText="",turn.liveTextCommitted=!1),turn.newMessage=!1,turn.streamingText+=chunk,turn.streamingText.trim()&&(turn.activeThoughtStep=null,turn.pendingThought=""),streamedNotFound(turn.streamingText,true)||rt.stream(pid,cleanAssistantText(turn.streamingText,!0)))}break}case"tool_call":{acp.noteSessionProgress?.(rawId);const turn=liveTurnForUpdate(acp,rawId,pid);if(!turn)break;observePromptTool(turn,upd);if(upd.toolCallId&&!turn.liveToolsById.has(upd.toolCallId)){turn.silentFinishReady=!1;markForeground(rawId,pid,turn)}syncLiveWake(rawId,pid,turn,!0);const tool=recordLiveTool(pid,turn,upd);turn.live?.onToolStart(upd.toolCallId),["completed","failed"].includes(upd.status)&&(finishLiveTool(pid,turn,tool,upd),turn.live?.onToolEnd(upd.toolCallId)),calibrateTurnLive(rawId,turn),syncTranscriptAppend(rawId);break}case"tool_call_update":{if(!upd.toolCallId){const owner=promptTurns.get(pid);if(owner)owner.unverifiedTool=true;break}acp.noteSessionProgress?.(rawId);const turn=liveTurnForUpdate(acp,rawId,pid,!0,upd.toolCallId);if(turn){observePromptTool(turn,upd);syncLiveWake(rawId,pid,turn,!0),turn.toolActivity=!0;const ex=turn.liveToolsById.get(upd.toolCallId)||autonomousTurns.get(pid)===turn&&recordLiveTool(pid,turn,upd);if(ex&&(upd.rawInput||upd.input)){const a=upd.rawInput||upd.input,s=ex.step,cur=s.tool_calls?.[ex.idx],n=upd._meta?.toolName||upd.name||cur?.name||"tool";(cur?.name!==n||JSON.stringify(cur?.args)!==JSON.stringify(a))&&(s.tool_calls[ex.idx]={[LIVE_TOOL_USE_ID]:ex.callId,name:n,args:a},markDirtySeq(pid,s.step_index+1))}ex&&["completed","failed"].includes(upd.status)?(!ex.resultStep&&markForeground(rawId,pid,turn),finishLiveTool(pid,turn,ex,upd),turn.live?.onToolEnd(upd.toolCallId),calibrateTurnLive(rawId,turn)):turn.live?.onToolStart(upd.toolCallId);syncTranscriptAppend(rawId)}break}default:break}}
// Keep one live PLANNER_RESPONSE per model response (#35572). Reserve a step for an incoming wake SYSTEM_MESSAGE
// on first model work without mutating the already-shown wake marker.
function livePlanner(pid, turn, fields, min) {
  if (turn.wakeGap) { turn.wakeGap = false; turn.nextStepIndex++; }
  if (min > turn.nextStepIndex) turn.nextStepIndex = min;
  const s = { step_index: turn.nextStepIndex++, type: "PLANNER_RESPONSE", source: "MODEL", status: "RUNNING", created_at: new Date().toISOString(), ...fields };
  if (turn.liveSteps.at(-1)?.step_index === s.step_index) markDirtySeq(pid, s.step_index + 1);
  turn.liveSteps.push(s);
  return (turn.liveStep = s);
}
// Attach streamed text to the open PLANNER_RESPONSE when open (preserving whitespace-only chunks when continuing
// existing content across tool events) or when closing a thinking-only step; once a tool round closes, open a new step.
function appendLiveText(pid, turn, open, min) {
  const s = turn.liveStep;
  if (turn.liveTextCommitted || !(open && s?.content ? turn.streamingText : turn.streamingText.trim())) return false;
  if (s && (open || (!s.content && !s.tool_calls?.length))) {
    s.content = (s.content || "") + turn.streamingText;
    if (!open) s.status = "DONE";
    markDirtySeq(pid, s.step_index + 1);
  } else {
    livePlanner(pid, turn, { content: turn.streamingText, ...(open ? {} : { status: "DONE" }) }, min);
  }
  if (!open) turn.liveStep = null;
  turn.liveTextCommitted = turn.newMessage = true;
  return true;
}
function clearLiveText(t){t.streamingText="";t.liveTextCommitted=!1;t.newMessage=!0}
function commitLiveText(pid,t,open){return appendLiveText(pid,t,open)&&(rt.streamEnd(pid),!0)}
// Flush a deferred mid-turn steer only once the prior reply step is already closed and committed.
// Uncommitted streamingText before a tool_call or text chunk is left intact because ACP has no response delimiter:
// it may be the prior round's pre-tool narration or reply continuation (split by publishSteeredInput once exported).
function flushDeferredSteer(turn) {
  if (!turn.deferredSteers?.length || !completedReply(turn.liveSteps.at(-1))) return false;
  appendLiveInput(turn, turn.deferredSteers.shift().input);
  clearLiveText(turn);
  return true;
}
// Close a live PLANNER_RESPONSE only once every known call on it has a result: keeps parallel siblings open on early
// completion, while opening a fresh step for consecutive thoughtless/textless tool rounds (ACP has no round delimiter).
function exportPlannerHasMoreCalls(rawId,turn,step,nextUpd){if(!turn||!step?.tool_calls?.length||!Number.isInteger(turn.exportedBaseMax))return!1;let steps;try{const delta=turn.liveSteps?.length>0?pollTurnExportDeltaSync(rawId,turn):null;if(delta)steps=delta.steps;else{if(isHugeTranscript(rawId))return!1;steps=exportedTranscriptOf(rawId).steps}}catch{return!1}return plannerHasMoreCalls(steps,turn.exportedBaseMax,turn.priorPending,turn.liveSteps,step,nextUpd)}
function finishLiveTool(pid,turn,ex,upd){const rawErr=upd.status==="failed",s=ex.step,txt=Array.isArray(upd.content)?upd.content.map(b=>b?.type==="content"?b.content?.text||"":b?.text||"").filter(Boolean).join(`
`):"",out=txt||(typeof upd.rawOutput=="string"?upd.rawOutput:upd.rawOutput&&typeof upd.rawOutput=="object"?JSON.stringify(upd.rawOutput):""),bg=upd.status!=="completed"&&!!backgroundNotice(out),err=rawErr&&!bg;if(ex.resultStep)ex.resultStep.status=bg?"RUNNING":err?"ERROR":"DONE",ex.resultStep.content=out,err?ex.resultStep.error=out||"Tool failed":delete ex.resultStep.error,markDirtySeq(pid,ex.resultStep.step_index+1);else{!bg&&turn.liveStep===s&&commitLiveText(pid,turn,!0)&&clearLiveText(turn);const r={[LIVE_TOOL_USE_ID]:ex.callId,step_index:ex.resIdx??turn.nextStepIndex++,type:"GENERIC",source:"MODEL",status:bg?"RUNNING":err?"ERROR":"DONE",created_at:new Date().toISOString(),content:out,...err?{error:out||"Tool failed"}:{}};let at=turn.liveSteps.length;for(;at>0&&turn.liveSteps[at-1].step_index>r.step_index;)at--;turn.liveSteps.splice(at,0,r),at<turn.liveSteps.length-1&&markDirtySeq(pid,r.step_index+1),ex.resultStep=r}if(![...turn.liveToolsById.values()].some(t=>t.step===s&&!t.resultStep)&&!exportPlannerHasMoreCalls(toAgyId(pid),turn,s)){s.status="DONE";if(turn.liveStep===s)turn.liveStep=null}!err&&isUpdateStepsTool(s.tool_calls?.[ex.idx]?.name)&&rt.sessionsChanged();const sfCall=s.tool_calls?.[ex.idx],sfDisp=silentFinishDisposition(sfCall?.name,sfCall?.args,out,err);if(sfDisp==="user")turn.silentFinishPromoted=!0,turn.silentFinishReady=!1;else if(sfDisp==="silent"&&!turn.silentFinishPromoted&&!turn.silentFinishInvalid)turn.silentFinishReady=!0;else if(sfDisp==="invalid")turn.silentFinishInvalid=!0,turn.silentFinishReady=!1;if(err)turn.silentFinishToolError=!0}
function silentFinishTailNoiseSuppressed(rawId,turn,failure){return !!(turn&&turn.silentFinishReady&&!turn.silentFinishPromoted&&!turn.silentFinishToolError&&!turn.silentFinishInvalid&&failure&&isSilentFinishTailNoise(failure?.message)&&!turn.cancelled&&!turn.compactStopping&&!turn.steering&&!turn.hadBackground&&!permissionAsks.get(rawId)?.size&&![...turn.liveToolsById.values()].some(t=>!t.resultStep))}function recordLiveTool(pid,turn,upd){turn.toolActivity=!0;flushDeferredSteer(turn);commitLiveText(pid,turn,!0),clearLiveText(turn),turn.activeThoughtStep=null,turn.pendingThought="";const id=upd.toolCallId||`live-${turn.nextToolNum}`,ex=turn.liveToolsById.get(id),prev=ex?.step.tool_calls?.[ex.idx],name=upd._meta?.toolName||upd.name||upd.title||prev?.name||"tool",args=upd.rawInput||upd.input||prev?.args||{};if(ex)return ex.step.tool_calls[ex.idx]={[LIVE_TOOL_USE_ID]:ex.callId,name,args},markDirtySeq(pid,ex.step.step_index+1),ex;if(!turn.liveStep){let k=turn.liveSteps.length-1;for(;k>=0&&turn.liveSteps[k].type==="GENERIC";)k--;const cand=k>=0?turn.liveSteps[k]:null;if(cand?.type==="PLANNER_RESPONSE"&&cand.tool_calls?.length>0&&exportPlannerHasMoreCalls(toAgyId(pid),turn,cand,upd))cand.status="RUNNING",turn.liveStep=cand}const callId=`live_call_${turn.seq}_${turn.nextToolNum++}`,call={[LIVE_TOOL_USE_ID]:callId,name,args},step=turn.liveStep?((turn.liveStep.tool_calls??=[]).push(call),markDirtySeq(pid,turn.liveStep.step_index+1),turn.liveStep):livePlanner(pid,turn,{tool_calls:[call]}),idx=step.tool_calls.length-1,resIdx=step.step_index+1+idx;resIdx>=turn.nextStepIndex&&(turn.nextStepIndex=resIdx+1);const tool={callId,step,idx,resIdx,resultStep:null};return turn.liveToolsById.set(id,tool),tool}function readAgySettings(path=join(agyDir,"settings.json")){return fileVersions.text(path,text=>{try{return JSON.parse(text)||{}}catch{return{}}})}function readStoredModel(rawId){const cur=explicitModels.get(rawId);if(cur)return cur;try{const saved=readFileSync(join(brainDirOf(rawId),SESSION_MODEL),"utf8").trim();if(saved)return explicitModels.set(rawId,saved),saved}catch{}}function persistSessionModel(rawId){const cur=explicitModels.get(rawId);cur&&writePrivate(brainDirOf(rawId),SESSION_MODEL,cur)}function readStoredMode(rawId){const cur=sessionModes.get(rawId);if(cur?.mode||cur?.modeSource)return cur;let saved;try{saved=fileVersions.text(join(brainDirOf(rawId),SESSION_MODE),text=>text?.trim())}catch{}if(VALID_MODES.has(saved)){const entry={...cur,mode:saved,requestedMode:saved,modeSource:"explicit"};return sessionModes.set(rawId,entry),entry}return cur}function persistSessionMode(rawId){const cur=sessionModes.get(rawId);cur?.modeSource==="explicit"&&VALID_MODES.has(cur.requestedMode)&&writePrivate(brainDirOf(rawId),SESSION_MODE,cur.requestedMode)}function effectiveModeOf(rawId){const cur=readStoredMode(rawId);if(isGuestSession(rawId)||isReadonlySession(rawId))return"default";if(isInboxSession(rawId)){const mode=cur?.requestedMode||cur?.mode||"default";return mode==="auto"||mode==="plan"?"default":mode}if(cur?.modeSource==="settings"){const configured=configuredMode();return configured==="auto"&&cur.autoRefused?cur.mode||"default":configured}return cur?.requestedMode||cur?.mode||configuredMode()}function configuredModel(value=readAgySettings().model,spec){if(typeof value!="string"||!value.trim())return;const model=value.trim();return catalogFor(spec).find(entry=>entry.id===model||entry.name===model)?.id||model}
function sessionModelEntries(acp,spec){
  const entries=[...catalogFor(spec)],known=new Set(entries.map(entry=>entry.id));
  for(const entry of Array.isArray(acp?.availableModels)?acp.availableModels:[]){
    const id=typeof entry?.id=="string"?entry.id:entry?.modelId;
    if(typeof id!="string"||!id||known.has(id))continue;
    known.add(id),entries.push({id,name:typeof entry.name=="string"&&entry.name?entry.name:id});
  }
  return entries;
}
function findModelEntry(entries,value){return findConfiguredModel(entries,value)}
function resolveRecordedModel(acp,spec,value){if(typeof value!="string"||!value.trim())return;const recorded=value.trim(),entries=sessionModelEntries(acp,spec);if(!entries.length)return modelId(recorded)||void 0;const lower=recorded.toLowerCase();return(findModelEntry(entries,recorded)||entries.find(e=>e.id.toLowerCase()===lower||e.name.toLowerCase()===lower))?.id}
function isUnknownModelError(err){return!!(err?.unknownModel||err?.resourceError==="model_not_found"||UNKNOWN_MODEL.test(`${err?.message||""} ${JSON.stringify(err?.data??"")}`))}
function noteAcpDefaultModel(acp,rawId){
  const loaded=acp?.loadedSessions?.get(rawId),current=loaded?.acpModel||sessionModels.get(rawId);
  if(current)sessionModels.set(rawId,current);
  if(loaded){loaded.modelReady=!0;if(current)loaded.appliedModel=current}
  return current;
}
function warnUnknownSettingsModel(acp,rawId,model,reason,refreshed=!1){const actualModel=noteAcpDefaultModel(acp,rawId)||"unknown";log(`agy: unknown settings.json model "${model}"${refreshed?" after catalog refresh":""}; falling back to the ACP default model; ${JSON.stringify({conversation_id:toPersonaId(rawId)||"unknown",channel_id:acp?.channelSpec?.id||defaultChannel.id,requested_model:model,actual_model:actualModel,reason})}`)}
function resolveSettingsModel(acp,spec,rawId){const value=readAgySettings().model;if(typeof value!="string"||!value.trim())return{};const model=value.trim(),entries=sessionModelEntries(acp,spec),match=findModelEntry(entries,model);return match?{model:match.id}:entries.length?(warnUnknownSettingsModel(acp,rawId,model,"not_in_catalog"),{unknown:!0}):{model}}
function isSignInError(err){return!!(err&&(err.code===SIGNIN_TIMEOUT||err.authRequired||SIGNED_OUT.test(`${err.message||""}`)))}
async function refreshSettingsModel(acp,model){const spec=acp.channelSpec,isDefault=!spec||spec.key===defaultChannel.key,channel=isDefault?{}:{channel:spec},lastError=(isDefault?defaultCatalog:channelCatalogs.get(spec.key))?.error;try{const result=await models(catalogFor(spec).length||isSignInError(lastError)?{...channel,refresh:!0}:channel);return findModelEntry(result?.models?.length?result.models:catalogFor(spec),model)?.id}catch(err){if(log(`agy model discovery error: ${err.message}`),isSignInError(err))throw err}}
async function settingsCatalogModel(acp,rawId,model){const listed=findModelEntry(sessionModelEntries(acp,acp.channelSpec),model)?.id;if(listed)return listed;const resolved=await refreshSettingsModel(acp,model);return resolved||(warnUnknownSettingsModel(acp,rawId,model,"unresolved_after_refresh",!0)),resolved}
async function applySettingsModel(acp,rawId,model,apply,signal){const listed=findModelEntry(sessionModelEntries(acp,acp.channelSpec),model)?.id;if(listed)try{return await apply(listed),listed}catch(err){if(signal?.aborted||!isUnknownModelError(err))throw err}const resolved=await refreshSettingsModel(acp,model);if(resolved&&resolved!==listed)try{return await apply(resolved),resolved}catch(again){if(signal?.aborted||!isUnknownModelError(again))throw again}warnUnknownSettingsModel(acp,rawId,model,listed||resolved?"rejected_after_refresh":"unresolved_after_refresh",!0)}function configuredMode(){const cfg=readAgySettings();return cfg.toolPermission==="always-proceed"||cfg.agentMode==="bypassPermissions"?"bypassPermissions":cfg.agentMode==="auto"?"auto":cfg.agentMode==="accept-edits"?"acceptEdits":cfg.agentMode==="plan"?"plan":"default"}function shouldBypassPermission(rawId){return!isReadonlySession(rawId)&&effectiveModeOf(rawId)==="bypassPermissions"}function permissionCommandCwd(tc,baseCwd){for(const raw of[tc?.rawInput?.Cwd,tc?.rawInput?.cwd,tc?.input?.Cwd,tc?.input?.cwd]){if(typeof raw!="string")continue;const s=raw.trim();if(s)return s.startsWith("~")?s==="~"?home:s.startsWith("~/")||s.startsWith("~\\")?resolve(home,s.slice(2)):"":resolve(baseCwd,s)}return""}function rawPermissionCommand(tc,fallback){for(const raw of[tc?.rawInput?.CommandLine,tc?.rawInput?.command,tc?.input?.CommandLine,tc?.input?.command,fallback])if(typeof raw=="string"&&raw)return raw;return""}
async function askPermissionAnswer(rawId, live, interaction, signal) {
  let paused = false;
  let approvalId;
  let releaseWaiting = null;
  try {
    for (;;) {
      const res = await rt.ask(interaction, { signal });
      if (!res?.pending) {
        if (!approvalId || !res?.dismiss || res.approval_id !== approvalId || res.reason !== "detached_approved") return res;
        // Spend the approved one-time grant with a fresh ask.
        const grant = await rt.ask({ ...interaction, id: `${interaction.id}-${newToken()}`, continue_approval_id: approvalId }, { signal });
        return grant?.allow === true && grant.approval_id === approvalId && !grant.pending ? grant : { dismiss: true };
      }
      approvalId = res.approval_id;
      if (live) { live.pendingDetachCount = (live.pendingDetachCount || 0) + (paused ? 0 : 1); live.pendingDetach = true; }
      if (!paused) {
        paused = true;
        releaseWaiting = rt.waitingOnUser?.(toPersonaId(rawId));
      }
      await delay(1000, undefined, { signal });
    }
  } finally {
    if (releaseWaiting) releaseWaiting();
    if (paused) {
      if (live) { live.pendingDetachCount--; live.pendingDetach = live.pendingDetachCount > 0; }
    }
  }
}
// Accept one unambiguous native Markdown target only. A title or a mapped tool
// name alone is not authority, and a missing note is valid for the first write.
function memoryFileAllowed(dir, tc) {
  if (!dir || tc.kind === "execute" || tc._meta?.mcpServerName) return false;
  const name = tc._meta?.toolName || tc.name;
  if (!/^(view_file|read_file|write_to_file|replace_file_content|multi_replace_file_content)$/.test(name) ||
      (tc.name && tc.name !== name)) return false;
  const targets = new Set();
  for (const input of [tc.rawInput, tc.input]) {
    for (const key of ["TargetFile", "AbsolutePath", "Path", "file_path", "path"]) {
      if (input?.[key] != null) targets.add(input[key]);
    }
  }
  if (tc.title?.startsWith?.("File ")) targets.add(tc.title.slice(5));
  if (tc.locations && !Array.isArray(tc.locations)) return false;
  for (const location of tc.locations || []) targets.add(location?.path);
  const [path] = targets;
  return targets.size === 1 && isMemoryNote(dir, path);
}
async function handlePermissionRequest(acp,params){const proc=acp.proc,rawId=params?.sessionId,pid=toPersonaId(rawId),turn=promptTurns.get(pid);turn&&(turn.toolActivity=turn.unverifiedTool=!0);const isAsst=acp.isAsst||isAssistant(rawId),isInbox=!!(acp.inbox||isInboxSession(rawId)),isGuest=!!(acp.guest||isGuestSession(rawId)),writeProfile=isAsst&&!isInbox&&!isGuest&&(assistantWriteProfiles.has(rawId)?assistantWriteProfiles.get(rawId).profile:acp.writeProfile),isRestricted=isAsst||isInbox||isGuest,tc=params?.toolCall||{},{toolName,toolInput,isPlan,plan}=mapPermissionToolCall(tc),isBash=/^bash$/i.test(toolName),rawToolName=String(tc?._meta?.toolName||tc?.name||"").trim(),rawCmd=rawPermissionCommand(tc,toolInput?.command),isCommandTool=isBash||!!(isInbox||isGuest||writeProfile)&&(/^(?:bash|run_command|execute_command|shell|send_command_input|terminal)$/i.test(rawToolName)||(isInbox||isGuest)&&(!!rawCmd||tc?.kind==="execute"&&!(isInbox&&isInboxPersonaMcpEnvelope(tc)))),opts=Array.isArray(params?.options)?params.options.filter(o=>o&&typeof o.optionId=="string"&&o.optionId.trim()):[],nativeAllowAlways=opts.find(o=>o.kind==="allow_always"),allowOnceOpt=opts.find(o=>o.kind==="allow_once"),bypassOpt=isRestricted?allowOnceOpt:nativeAllowAlways||allowOnceOpt,rejectOpt=opts.find(o=>o.kind==="reject_once")||opts.find(o=>o.kind==="reject_always"),allowAlways=isRestricted?void 0:nativeAllowAlways,alwaysLabel=allowAlways?typeof allowAlways.name=="string"&&snippet(allowAlways.name)||"Always allow":"",detached=()=>!!(turn?.pendingDetach||autonomousTurns.get(pid)?.pendingDetach);if(stopped||!proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{outcome:{outcome:"cancelled"}};const fallback=autoFallbacks.get(rawId);if(fallback)try{await fallback}catch{}if(stopped||acp.proc!==proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{outcome:{outcome:"cancelled"}};const launchCwd=acp.nativeLogs?.get(proc)?.workspace?.path||acp.nativeLogs?.get(proc)?.directory||"";if(isGuest){if(!isAttestedGuestAcp(acp))return{outcome:{outcome:"cancelled"}};const allowed=acp.guestTools||guestSessions.get(rawId)?.policy?.tools,baseCwd=sessionCwds.get(rawId)||home;return(isGuestToolAllowed({toolName,rawToolCall:tc,allowedTools:allowed})||!isCommandTool&&isIsolatedPersonaMcpSchemaReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,scope:{policyDir:acp.inboxPolicyDir,mode:"guest",allowedTools:allowed}}))&&allowOnceOpt?{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}}:rejectOpt?{outcome:{outcome:"selected",optionId:rejectOpt.optionId}}:{outcome:{outcome:"cancelled"}}}if(isInbox){if(!isAttestedInboxAcp(acp))return{outcome:{outcome:"cancelled"}};const denyPatterns=inboxDenyPatternsFor(acp,rawId),baseCwd=sessionCwds.get(rawId)||home,ownSteps={policyDir:acp.inboxPolicyDir,conversation:rawId},mcpSchema={policyDir:acp.inboxPolicyDir,mode:"inbox"};if(isInboxToolPermissionDenied({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,denyPatterns,ownSteps,mcpSchema}))return rejectOpt?{outcome:{outcome:"selected",optionId:rejectOpt.optionId}}:{outcome:{outcome:"cancelled"}};if(isInboxPersonaMcpAllowed({toolName,rawToolCall:tc})||!isCommandTool&&(isInboxKnowledgeReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,knowledge:{personaDir:join(home,".persona"),home}})||isInboxOwnStepsReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,ownSteps})||isIsolatedPersonaMcpSchemaReadAllowed({toolName,toolInput,rawToolCall:tc,baseCwd,launchCwd,home,scope:mcpSchema})))return allowOnceOpt?{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}}:{outcome:{outcome:"cancelled"}}}
  const enforceRo=!!(acp.enforceReadonly||isReadonlySession(rawId));
  if(enforceRo){
    const expectedRo=readonlyProfiles.get(rawId);
    if(!acp.enforceReadonly||!acp.readonlyProfile?.key||(expectedRo&&expectedRo.key!==acp.readonlyProfile.key)||!rt.ready||!rt.nodeHas("enforce_readonly"))return{outcome:{outcome:"cancelled"}};
    if(isPlan||isReadonlyDeniedTool(tc,toolName)){
      recordGateRuleDenial(turn||autonomousTurns.get(pid),isPlan?"Enforced read-only sessions cannot leave read-only mode.":`Tool "${rawToolName||toolName}" is not allowed in enforced read-only mode.`);
      return rejectOpt?{outcome:{outcome:"selected",optionId:rejectOpt.optionId}}:{outcome:{outcome:"cancelled"}};
    }
    if(isInboxPersonaMcpAllowed({toolName,rawToolCall:tc}))return allowOnceOpt?{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}}:{outcome:{outcome:"cancelled"}};
    const roCommandTool=isBash||/^(?:bash|run_command|execute_command|shell|send_command_input|terminal)$/i.test(rawToolName)||(!isInboxPersonaMcpEnvelope(tc)&&(!!rawCmd||tc?.kind==="execute"));
    if(!roCommandTool){
      if(isReadonlyAllowedBuiltin(tc,toolName))return allowOnceOpt?{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}}:{outcome:{outcome:"cancelled"}};
      recordGateRuleDenial(turn||autonomousTurns.get(pid),`Tool "${rawToolName||toolName}" is not allowed in enforced read-only mode.`);
      return rejectOpt?{outcome:{outcome:"selected",optionId:rejectOpt.optionId}}:{outcome:{outcome:"cancelled"}};
    }
    if(!allowOnceOpt)return{outcome:{outcome:"cancelled"}};
    const baseCwd=sessionCwds.get(rawId)||home,cmdCwd=permissionCommandCwd(tc,baseCwd)||baseCwd,askInput={...toolInput,command:Buffer.byteLength(rawCmd,"utf8")<=4*1024*1024?rawCmd:""},ac=new AbortController;
    let asks=permissionAsks.get(rawId);asks||permissionAsks.set(rawId,asks=new Map),asks.set(ac,acp);
    let res;
    try{res=await askPermissionAnswer(rawId,turn||autonomousTurns.get(pid),{id:interactionId(runtimeId,pid,"permission",tc.toolCallId||String(Date.now())),kind:"permission",session_id:pid,cwd:cmdCwd,tool_name:"Bash",tool_input:askInput,summary:summaryOf("Bash",askInput),permission_mode:"default",enforce_readonly:!0},ac.signal)}catch(err){if(ac.signal.aborted)return{outcome:{outcome:"cancelled"}};throw err}finally{asks.delete(ac),asks.size===0&&permissionAsks.get(rawId)===asks&&permissionAsks.delete(rawId);if(!permissionAsks.get(rawId)?.size&&turn)markForeground(rawId,pid,turn);const wake=autonomousTurns.get(pid);wake&&(wake.lastUpdate=Date.now()),want&&setImmediate(()=>{maybeExit()})}
    if(res?.unavailable)throw new Error(res.error_code==="runtime_conflict"?"Persona is updating the Antigravity runtime and could not complete the approval request. Try the command again shortly.":"Persona's node or hub connection was interrupted before the approval request completed. Try the command again after it reconnects.");
    if(!res||res.dismiss||typeof res.allow!="boolean")return{outcome:{outcome:"cancelled"}};
    if(stopped||acp.proc!==proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{outcome:{outcome:"cancelled"}};
    if(!res.allow){
      recordGateRuleDenial(turn||autonomousTurns.get(pid),res.message||"Command blocked in enforced read-only mode.");
      return res.reason==="gate_rule"||res.reason==="write_boundary"?{outcome:{outcome:"cancelled"}}:rejectOpt?{outcome:{outcome:"selected",optionId:rejectOpt.optionId}}:{outcome:{outcome:"cancelled"}};
    }
    return{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}};
  }
  const gateBash=isInbox?isCommandTool:isAsst&&isBash&&!(rt.ready&&!rt.nodeHas("assistant_command_gate"));const writePath=writeProfile?assistantNativeWrite(tc,toolName):void 0;
  const gateWrite=!!writeProfile&&(isCommandTool||writePath!==void 0);
  // Never skip the node's write boundary or grant a persistent permission.
  if(acp.isAsst && !isInbox && !isGuest && !gateWrite && !isPlan && !isCommandTool && !rawCmd &&
      effectiveModeOf(rawId) !== "plan" && allowOnceOpt && memoryFileAllowed(memorySessions.get(rawId)?.dir, tc))
    return { outcome: { outcome: "selected", optionId: allowOnceOpt.optionId } };
  // An Assistant conversation runs Persona's own tools without asking outside Plan, as the Claude assistant does with
  // --allowedTools mcp__persona (assistantAllowedTools in server/internal/node/assistant.go; the hub still asks before the
  // tools that send something on the owner's behalf). Without this every persona_tools_search or notify_user became a card,
  // and a follow-up firing at night stalled until it expired (#31736). Same verified Persona MCP envelope as Inbox.
  if(isAsst&&!isInbox&&!isGuest&&!isPlan&&!gateWrite&&effectiveModeOf(rawId)!=="plan"&&isInboxPersonaMcpAllowed({toolName,rawToolCall:tc}))return allowOnceOpt?{outcome:{outcome:"selected",optionId:allowOnceOpt.optionId}}:{outcome:{outcome:"cancelled"}};
  if ((gateWrite && (writeProfile.key==="blocked" || writeProfile.sandbox && writeProfile.key!==acp.writeProfile?.key || !rt.ready || !rt.nodeHas("assistant_write_boundary"))) || (isInbox && isCommandTool && !rt.ready)) return { outcome: { outcome: "cancelled" } };
  if(!isPlan&&shouldBypassPermission(rawId)&&!gateWrite&&!(gateBash&&(isInbox||assistantCommandGate)))return bypassOpt?{outcome:{outcome:"selected",optionId:bypassOpt.optionId}}:{outcome:{outcome:"cancelled"}};if(isRestricted&&!allowOnceOpt)return{outcome:{outcome:"cancelled"}};const gateCmd=isAsst&&isBash||isInbox&&isCommandTool||gateWrite&&isCommandTool;let askInput=writePath===void 0?toolInput:writePath?{...toolInput,file_path:writePath,.../notebook/i.test(rawToolName)?{notebook_path:writePath}:{}}:{file_path:""};if(gateCmd)askInput={...toolInput,command:Buffer.byteLength(rawCmd,"utf8")<=4*1024*1024?rawCmd:""};const askToolName=isInbox&&isCommandTool&&rawCmd||gateWrite&&isCommandTool?"Bash":gateWrite&&writePath!==void 0&&isPlan?"Write":toolName,baseCwd=sessionCwds.get(rawId)||home,cmdCwd=gateCmd||gateWrite?permissionCommandCwd(tc,baseCwd)||(gateWrite?baseCwd:""):"",ac=new AbortController;let asks=permissionAsks.get(rawId);asks||permissionAsks.set(rawId,asks=new Map),asks.set(ac,acp);let res;try{res=await askPermissionAnswer(rawId,turn||autonomousTurns.get(pid),{id:interactionId(runtimeId,pid,isPlan?"plan":"permission",tc.toolCallId||String(Date.now())),kind:isPlan?"plan":"permission",session_id:pid,...cmdCwd?{cwd:cmdCwd}:{},tool_name:askToolName,tool_input:askInput,...isPlan?{plan}:{},summary:summaryOf(askToolName,toolInput),...!isPlan&&alwaysLabel?{always_label:alwaysLabel}:{},...(gateBash&&!isInbox||gateWrite)?{permission_mode:effectiveModeOf(rawId)}:{}},ac.signal)}catch(err){if(ac.signal.aborted)return{outcome:{outcome:"cancelled"}};throw err}finally{asks.delete(ac),asks.size===0&&permissionAsks.get(rawId)===asks&&permissionAsks.delete(rawId);if(!permissionAsks.get(rawId)?.size&&turn)markForeground(rawId,pid,turn);const wake=autonomousTurns.get(pid);wake&&(wake.lastUpdate=Date.now()),want&&setImmediate(()=>{maybeExit()})}if(isPlan&&res&&!res.dismiss)res={...res,allow:res.approve===!0||res.allow===!0};if(res?.unavailable)throw new Error(res.error_code==="runtime_conflict"?"Persona is updating the Antigravity runtime and could not complete the approval request. Try the command again shortly.":"Persona's node or hub connection was interrupted before the approval request completed. Try the command again after it reconnects.");if(!res||res.dismiss||typeof res.allow!="boolean")return{outcome:{outcome:"cancelled"}};if(stopped||acp.proc!==proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{outcome:{outcome:"cancelled"}};
  if (gateWrite && !res.allow && res.reason === "write_boundary") {
    recordGateRuleDenial(turn || autonomousTurns.get(pid), res.message);
    return { outcome: { outcome: "cancelled" } };
  }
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
  const chosen = res.allow ? (!isPlan && res.always && allowAlways ? allowAlways : allowOnceOpt) : rejectOpt;
  const readonlyDenial = res.reason === "readonly_write" || res.reason === "readonly_plan_exit";
  // A supervisor's reason is free text, also returned in the attributed denial.
  const supervisorDenial = !isPlan && !res.allow && res.answered_by === "assistant" && !!res.message;
  const feedback = isPlan ? res.feedback || res.message : (supervisorDenial && res.receipt_message) || res.message;
  const note = !res.allow && (isPlan || !res.reason || readonlyDenial || supervisorDenial) && typeof feedback === "string" ? feedback.trim() : "";
  const live = turn || autonomousTurns.get(pid);
  if (live && note && (chosen || isPlan)) {
    (live.refusals ??= []).push(`\uFF08\u6CA1\u6709\u6267\u884C\uFF09${note}`);
    live.hasNonOwnerRefusal ||= readonlyDenial || !!res.answered_by;
  }
  return chosen ? {outcome:{outcome:"selected",optionId:chosen.optionId}} : {outcome:{outcome:"cancelled"}};
}async function handleElicitationRequest(acp,params){const proc=acp.proc,rawId=params?.sessionId,pid=toPersonaId(rawId),turn=promptTurns.get(pid);turn&&(turn.toolActivity=turn.unverifiedTool=!0);if(acp?.inbox||isInboxSession(rawId)||acp?.guest||isGuestSession(rawId))return{action:"cancel"};const detached=()=>!!(turn?.pendingDetach||autonomousTurns.get(pid)?.pendingDetach);if(stopped||!proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId))return{action:"cancel"};const mapped=mapElicitationRequest(params);if(!mapped)return{action:"cancel"};const toolCallId=typeof params?.toolCallId=="string"?params.toolCallId.trim():"",ac=new AbortController;let asks=permissionAsks.get(rawId);asks||permissionAsks.set(rawId,asks=new Map),asks.set(ac,acp);let res;try{res=await rt.ask({id:interactionId(runtimeId,pid,mapped.mode==="url"?"elicitation":"question",mapped.elicitationId||toolCallId||newToken()),kind:mapped.mode==="url"?"elicitation":"question",session_id:pid,tool_name:"AskUserQuestion",...toolCallId?{tool_use_id:toolCallId}:{},...mapped.mode==="url"?{elicitation:{mode:"url",url:mapped.url,message:mapped.message,elicitation_id:mapped.elicitationId}}:{questions:mapped.questions},can_cancel:!0},{signal:ac.signal})}catch(err){if(ac.signal.aborted)return{action:"cancel"};throw err}finally{asks.delete(ac),asks.size===0&&permissionAsks.get(rawId)===asks&&permissionAsks.delete(rawId);if(!permissionAsks.get(rawId)?.size&&turn)markForeground(rawId,pid,turn);const wake=autonomousTurns.get(pid);wake&&(wake.lastUpdate=Date.now()),want&&setImmediate(()=>{maybeExit()})}return stopped||acp.proc!==proc||turn?.cancelled||detached()||cancelling.has(rawId)||archived.has(rawId)?{action:"cancel"}:mapElicitationAnswer(mapped,res)}function withdrawPermissionAsks(rawId,why,onlyAcp){const asks=permissionAsks.get(rawId);if(!asks)return;const matching=onlyAcp?[...asks].filter(([,owner])=>owner===onlyAcp).map(([ac])=>ac):[...asks.keys()];if(matching.length){for(const ac of matching)asks.delete(ac);asks.size===0&&permissionAsks.get(rawId)===asks&&permissionAsks.delete(rawId);for(const ac of matching)ac.abort(new Error(why))}}function readCacheMetadataAt(agyDir){const convs=fileVersions.text(join(agyDir,"cache","conversation_metadata.json"),text=>{try{return JSON.parse(text)?.conversations||{}}catch{return{}}}),cwdByConv=fileVersions.text(join(agyDir,"cache","last_conversations.json"),text=>{const out={};try{for(const[dir,cid]of Object.entries(JSON.parse(text)||{}))typeof cid=="string"&&!out[cid]&&(out[cid]=dir)}catch{}return out});return{convs,cwdByConv}}const personaSessionStore=createSessionStateStore(agyDir,{runtime:runtimeId,launcher:launcherName,prefix}),personaSessions=new Map,checkedPersonaSessions=new Set,drivenSessions=new Map;
// A model or effort change made while the conversation replies (#38181): pendingModels.
const pendingModels=createPendingModels({read:rawId=>readFileSync(join(brainDirOf(rawId),PENDING_MODEL),"utf8"),write:(rawId,text)=>{writePrivate(brainDirOf(rawId),PENDING_MODEL,text)}}),pendingApplying=new Map,APPLY_PENDING=Symbol("pending model"),pendingCheckMs=options.pendingModelCheckMs??2e3;let pendingTimer;
function restorePersonaSession(rawId){if(checkedPersonaSessions.has(rawId))return personaSessions.get(rawId);checkedPersonaSessions.add(rawId);pendingModels.load(rawId),pendingModels.waiting(rawId)&&schedulePendingCheck();restorePersonaDriven(rawId);restorePersonaTitle(rawId);restoreQueue(rawId);const saved=personaSessionStore.read(rawId);if(saved)personaSessions.set(rawId,saved),createdAt.set(rawId,saved.created_at),sessionCwds.set(rawId,saved.cwd),saved.assistant&&assistants.add(toPersonaId(rawId)),saved.enforce_readonly===!0&&readonlySessions.add(rawId),saved.origin===INBOX_ORIGIN&&inboxSessions.set(rawId,{policy:normalizeInboxPolicy(saved.inbox_policy,agyDir,home),rawPolicy:saved.inbox_policy,settingsPath:""}),saved.guest_policy&&(()=>{try{guestSessions.set(rawId,{policy:normalizeGuestPolicy(saved.guest_policy),rawPolicy:saved.guest_policy,settingsPath:""})}catch{}})(),saved.closed&&archived.add(rawId),saved.deferred&&saved.awaiting_first_message&&deferredStarts.set(rawId,!0),saved.title&&!manualTitles.has(rawId)&&sessionTitles.set(rawId,saved.title),saved.title_manual&&saved.title&&manualTitles.add(rawId),saved.model&&sessionModels.set(rawId,saved.model),saved.explicit_model&&explicitModels.set(rawId,saved.explicit_model),saved.mode_info&&sessionModes.set(rawId,{...saved.mode_info,nativeMode:void 0,applyingAuto:!1});return reconcileStaleOwner(rawId),saved}function persistPersonaSession(rawId,changes={}){const prior=personaSessions.get(rawId);if(!prior)return;const state={...prior,assistant:prior.assistant||isAssistant(rawId),model:sessionModels.get(rawId),explicit_model:explicitModels.get(rawId),mode_info:sessionModes.get(rawId),title:sessionTitles.get(rawId),title_manual:manualTitles.has(rawId)||void 0,deferred:deferredStarts.has(rawId),...changes};personaSessionStore.write(rawId,state),personaSessions.set(rawId,state)}function policyHash(policy){return createHash("sha256").update(policy).digest("hex")}function rememberPersonaSession(rawId,cwd,acp,overrides={}){const spec=acp.channelSpec,inbox=!!(acp.inbox||isInboxSession(rawId)),inboxRaw=inboxSessions.get(rawId)?.rawPolicy,guest=!!(acp.guest||isGuestSession(rawId)),guestRaw=guestSessions.get(rawId)?.rawPolicy,ro=!!(acp.enforceReadonly||isReadonlySession(rawId)),base={created_at:createdAt.get(rawId),cwd,assistant:acp.isAsst,awaiting_first_message:!0,supervision_policy:policyHash(readPolicy(policyRoot,rawId)),...(()=>{const taskRules=readPolicy(taskRulesRoot,rawId);return taskRules?{task_instructions:policyHash(taskRules)}:{}})(),channel:{id:spec.id,auth_mode:spec.authMode,rev:spec.rev},...ro?{enforce_readonly:!0}:{},...inbox?{origin:INBOX_ORIGIN,...inboxRaw?{inbox_policy:inboxRaw}:{}}:{},...guest&&guestRaw?{guest_policy:guestRaw}:{},...overrides},state={...base,assistant:base.assistant||isAssistant(rawId),model:sessionModels.get(rawId),explicit_model:explicitModels.get(rawId),mode_info:sessionModes.get(rawId),title:sessionTitles.get(rawId),title_manual:manualTitles.has(rawId)||void 0,deferred:deferredStarts.has(rawId)};personaSessionStore.write(rawId,state),personaSessions.set(rawId,state),checkedPersonaSessions.add(rawId)}
function restorePersonaTitle(rawId){if(manualTitles.has(rawId))return;try{const dir=brainDirOf(rawId);if(!lstatSync(dir).isDirectory())return;const p=join(dir,PERSONA_TITLE);if(!lstatSync(p).isFile())return;const fd=openSync(p,constants.O_RDONLY|constants.O_NOFOLLOW|(constants.O_NONBLOCK||0));try{const st=fstatSync(fd);if(!st.isFile()||st.size>4096)return;const t=readFileSync(fd,"utf8").replace(/\s+/g," ").trim();t&&(sessionTitles.set(rawId,t),manualTitles.add(rawId))}finally{closeSync(fd)}}catch{}}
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
function brainDirOf(rawId){return join(agyDir,"brain",rawId)}function historyOf(rawId){return`${runtimeId}:${rawId}:full:api-errors:content-v4:step-ids-v2:mcp-tools:lazy-media:checkpoints:wakes:file-links:interrupts:system-messages:tool-headers:turn-end:swarm-hint:tool-slots`}
function projectedHistory(rawId,history,steps,synthetic,fullSteps=steps,immutablePrefix=0,branch="",onAdopted){return resolveProjectedHistory({projections,projectionHandoffs,brainDirOf,mapTranscriptItems,writePrivate,onAdoptedCache:id=>{deleteRollingTail(id),deleteListedIncState(id),deleteNavHighlightIndex(id)},log,historyEpoch:HISTORY_EPOCH},rawId,history,steps,synthetic,fullSteps,immutablePrefix,branch,onAdopted)}function writePrivate(dir,name,value){try{if(!lstatSync(dir).isDirectory())return!1;const flag=constants.O_WRONLY|constants.O_CREAT|constants.O_TRUNC|constants.O_NOFOLLOW;return writeFileSync(join(dir,name),`${value}
`,{flag,mode:384}),!0}catch{return!1}}function cutMatches(cut,transcript){return cut?.branch===transcript.branch&&cut.next===JSON.stringify(transcript.steps.find(step=>step.step_index>=cut.skip[0]))}function nativeCutState(native){return Number.isInteger(native?.step_count)&&native.step_count>=0?`${native.step_count}|${native.last_modified_time||""}`:""}function cutNeedsCheck(cut,native){const state=nativeCutState(native);return!!(cut&&state&&cut.state!==state)}function keptSteps(steps,skip){return steps.filter((step,index)=>skip.findLastIndex(bound=>bound<=(step.step_index??index))%2)}function cutFrom(skip,from){return skip=skip.filter(bound=>bound<from),skip.length%2?skip:[...skip,from]}function sparseToDense(stepIndex,skip){if(!skip?.length)return stepIndex;let offset=0;for(let k=0;k<skip.length;k+=2){const a=skip[k],b=k+1<skip.length?skip[k+1]:Infinity;if(stepIndex<a)break;if(stepIndex<b)return-1;offset+=b-a}return stepIndex-offset}function denseToSparse(denseIndex,skip){if(!skip?.length)return denseIndex;let s=denseIndex;for(let k=0;k<skip.length;k+=2){const a=skip[k],b=k+1<skip.length?skip[k+1]:Infinity;if(s<a)break;if(b===Infinity)return a-1;s+=b-a}return s}function maxNumericStepIndex(steps){let max=-1;for(let i=0;i<steps.length;i++){const idx=steps[i]?.step_index;typeof idx=="number"&&idx>max&&(max=idx)}return max}function putLru(map,key,val,max){for(map.delete(key),map.set(key,val);map.size>max;)map.delete(map.keys().next().value)}function rememberCut(rawId,transcript,limit,native,skip=[limit]){noCutChecks.delete(rawId),nativeCuts.set(rawId,{branch:transcript.branch,limit,skip,state:nativeCutState(native),next:JSON.stringify(transcript.steps.find(step=>step.step_index>=skip[0]))})}function nativeStepMatchesExport(native,exported){if(!exported||native?.type!==`CORTEX_STEP_TYPE_${exported.type}`)return!1;const nativeTime=native.metadata?.createdAt,exportedTime=exported.created_at;if(nativeTime||exportedTime){const a=Date.parse(nativeTime||""),b=Date.parse(exportedTime||"");if(!Number.isFinite(a)||!Number.isFinite(b)||Math.floor(a/1e3)!==Math.floor(b/1e3))return!1}if(exported.type==="USER_INPUT"){const text=(native.userInput?.items||[]).map(item2=>item2.text||"").join(`
`);return comparableInput(text)===comparableInput(exported.content||"")}if(exported.type==="PLANNER_RESPONSE"){const response=native.plannerResponse?.response;return typeof response=="string"&&response===(exported.content||"")}return!0}function nativeExportMatches(transcript,nativeSteps){const exported=new Map(transcript.steps.map((step,index)=>[step.step_index??index,step]));return nativeSteps.every((step,index)=>nativeStepMatchesExport(step,exported.get(index)))}
const exportedProjections=new WeakMap;
function exportedTranscriptOf(rawId,tr=readTranscript(brainDirOf(rawId),!0)){const seed=forkSeeds.get(rawId);if(seed){if(!tr.steps.length)return{steps:markImmutableSteps(seed),history:historyOf(rawId)+":fork",branch:"",structural:""};forkSeeds.delete(rawId)}const cut=nativeCuts.get(rawId),retries=promptRetriesFor(rawId),notices=promptNoticesFor(rawId),proj=cut||retries||notices;if(proj){const c=exportedProjections.get(tr);if(c&&c.cut===cut&&c.retries===retries&&c.notices===notices)return reconcileQueue(rawId,c.exported.steps),c.exported}const kept=cutMatches(cut,tr)?keptSteps(tr.steps,cut.skip):tr.steps,steps=withPromptNotices(rawId,withoutRetriedInputs(rawId,kept));steps!==tr.steps&&markImmutableSteps(steps);const exported={steps,history:historyOf(rawId)+(tr.compact?":compact":"")+(tr.branch?":branch:"+tr.branch:"")+(tr.structural?":rewrite:"+tr.structural:"")+(kept.length<tr.steps.length?":cut:"+cut.skip.join("-") :""),branch:tr.branch,structural:tr.structural||"",revision:tr.revision||"",updates:tr.updates||{},updateVersion:tr.updateVersion||0};return reconcileQueue(rawId,exported.steps),proj&&exportedProjections.set(tr,{cut,retries,notices,exported}),exported}
function tailKey(transcript,native){const last=transcript.steps.at(-1);return[transcript.history,last?.step_index,last?.created_at,native?.step_count,native?.last_modified_time].join("|")}function maxStepIndex(steps){return steps.reduce((max,step,index)=>Math.max(max,typeof step?.step_index=="number"?step.step_index:index),-1)}function turnLastStep(steps,base,n=0){let inputs=0,last;for(const[i,s]of steps.entries()){if(explicitInput(s)&&inputs++,n>0&&inputs>n)break;n>0&&inputs!==n||(s.step_index??i)>base&&isRelevantTurnStep(s)&&(last=s)}return last}function finalReplyStep(s){return s?.type==="PLANNER_RESPONSE"&&!s.tool_calls?.length&&s.status!=="RUNNING"&&typeof s.content=="string"&&!!s.content.trim()}function exportedHasReply(steps,base,reply,n=0,trunc=!1){const l=turnLastStep(steps,base,n);return l?.type==="ERROR_MESSAGE"||finalReplyStep(l)&&(!reply||l.content.trim()===reply.trim()||trunc&&replyMatchesStep(l,reply.trim(),!0))}
function moveInputReceipts(rawId,first,last,delta){const notices=promptNoticesFor(rawId),next=notices&&new Map(notices);for(let o=first-delta;o<=last;o++){const k=`${rawId}:${o}`,sent=sentMsgIds.get(k);sentMsgIds.delete(k),next?.delete(o);if(o<first)continue;sent&&sentMsgIds.set(`${rawId}:${o-delta}`,sent),notices?.has(o)&&next.set(o-delta,notices.get(o))}next&&(next.size?promptNotices.set(rawId,next):promptNotices.delete(rawId),writePromptNotices(brainDirOf(rawId),next));const steers=readSteeredInputs(rawId);steers.some(e=>e.ordinal>=first-delta&&e.ordinal<=last)?persistSteeredInputs(rawId,steers.filter(e=>e.ordinal<first-delta||e.ordinal>=first).map(e=>e.ordinal>=first&&e.ordinal<=last?{...e,ordinal:e.ordinal-delta}:e)):bumpSentMsgVersion(rawId)}
function reconcileTurnInput(rawId,turn,exported,baseInputs=0){const cursor=turn.latestInput;if(!cursor||exported.branch!==cursor.branch)return;const first=cursor.expectedOrdinal,ordinal=reconcileExportedInputOrdinal(cursor,exported.steps,turn.streamingText??turn.replyText,Date.now(),baseInputs),delta=first-ordinal;if(!delta)return;moveInputReceipts(rawId,first,turn.inputCount,delta);const settled=settledTurns.get(rawId);settled?.inputCount===turn.inputCount&&settled.branch===cursor.branch&&settled.baseMaxIndex===cursor.exportedBaseMax&&(settled.inputCount-=delta),turn.inputCount-=delta,turn.initialInputOrdinal=ordinal;for(const steer of turn.deferredSteers??[])steer.ordinal-=delta;turn.wakeScan=turn.latestInput=void 0,turn.wakeCleanKey=""}

function reconcilePendingInput(rawId,p,ex){if(!p?.latestInput)return;const c=unexportedTurns.get(rawId);c?.seq===p.seq&&(reconcileTurnInput(rawId,c,ex),p.inputCount=c.inputCount,p.latestInput=c.latestInput)}

// Once disk advances past baseMaxIndex without catching up, hold only for one settle window before releasing to handoff.
function stalePartial(p, now, exp) {
  if (!p.base) return false;
  p.partialAt ??= now;
  return exp && (p.partialAt < p.expiresAt || now >= p.partialAt + exportSettleTimeoutMs);
}
function pendingReplaced(rawId, p, ex, curMax = maxStepIndex(ex.steps)) {
  reconcilePendingInput(rawId, p, ex);
  const { steps } = ex;
  // Empty exports stay held so settled ACP recovery reports unknown rather than idle (#12003).
  if (p.base && steps.length && (ex.branch !== p.base.branch || ex.structural !== p.base.structural)) return true;
  const now = Date.now(), exp = now >= p.expiresAt;
  if (p.inputCount > 0) {
    const n = explicitInputs(steps);
    if (n > p.inputCount) return true;
    if (p.waitForInput && n < p.inputCount) return curMax > p.baseMaxIndex && stalePartial(p, now, exp);
  }
  if (!(curMax > p.baseMaxIndex)) return false;
  if (!p.hasReply) return true;
  const l = turnLastStep(steps, p.baseMaxIndex, p.inputCount);
  if (l?.type === "ERROR_MESSAGE") return true;
  if (finalReplyStep(l)) {
    const w = (p.replyText || "").trim();
    if (!w || l.content.trim() === w || (exp && replyMatchesStep(l, w, true))) return true;
    // After expiry, keep pending only while disk ends on a matching earlier PLANNER_RESPONSE narration step (#35572).
    return !!(p.base && exp && !p.steps?.slice(0, -1).some(s => s?.type === "PLANNER_RESPONSE" && s.step_index === l.step_index && matchesReply(s.content, l)));
  }
  return stalePartial(p, now, exp);
}
function clearExportPoll(rawId){clearInterval(exportPolls.get(rawId)),exportPolls.delete(rawId)}function scheduleExportPoll(rawId,baseMaxIndex,expectReply){clearExportPoll(rawId);const pid=toPersonaId(rawId),deadline=Date.now()+exportSettleTimeoutMs;let busy=!1;const timer=setInterval(async()=>{if(stopped||archived.has(rawId)||activeTurns.has(pid)){clearExportPoll(rawId);return}if(busy||rewinding.has(pid))return;busy=!0;try{await syncTranscriptAppendAsync(rawId);if(stopped||archived.has(rawId)||activeTurns.has(pid)){clearExportPoll(rawId);return}if(rewinding.has(pid))return;const raw=await readTranscriptAsync(brainDirOf(rawId),!0,{priority:"low"}),exported=exportedTranscriptOf(rawId,raw),p=unexportedTurns.get(rawId),end=Math.max(deadline,p?.partialAt?p.partialAt+exportSettleTimeoutMs:0);(!p&&(!expectReply||exportedHasReply(exported.steps,baseMaxIndex))||Date.now()>=end+exportPollMs)&&clearExportPoll(rawId)}finally{busy=!1}},exportPollMs);timer.unref?.(),exportPolls.set(rawId,timer)}function readSteeredInputs(rawId){if(steeredInputs.has(rawId))return steeredInputs.get(rawId);let list=[];try{const parsed=fileVersions.text(join(brainDirOf(rawId),STEERED_INPUTS),raw=>{try{return JSON.parse(raw)}catch{return[]}});Array.isArray(parsed)&&(list=parsed.filter(e=>e&&Number.isInteger(e.ordinal)&&e.ordinal>0&&typeof e.text=="string").map(e=>({ordinal:e.ordinal,text:e.text,...typeof e.clientMsgId=="string"&&e.clientMsgId?{clientMsgId:e.clientMsgId}:{}})))}catch{}return steeredInputs.set(rawId,list),list}function persistSteeredInputs(rawId,list){steeredInputs.set(rawId,list);try{ensureBrainDir(rawId)}catch{}writePrivate(brainDirOf(rawId),STEERED_INPUTS,JSON.stringify(list)),deleteListSummary(rawId),bumpSentMsgVersion(rawId)}function recordSteeredInput(rawId,ordinal,text,clientMsgId){const cmp=comparableInput(text),next=readSteeredInputs(rawId).filter(e=>e.ordinal!==ordinal);next.push({ordinal,text:cmp,...clientMsgId?{clientMsgId}:{}}),next.length>512&&next.splice(0,next.length-512),persistSteeredInputs(rawId,next)}function pruneSteeredInputs(rawId,maxOrdinal){const prev=readSteeredInputs(rawId),next=prev.filter(e=>e.ordinal<=maxOrdinal);return next.length!==prev.length?(persistSteeredInputs(rawId,next),!0):!1}function steeredInputFor(rawId){const list=readSteeredInputs(rawId);if(!list.length)return;return(_index,text,ordinal,msgId)=>{const cmp=comparableInput(text);return list.some(e=>msgId&&e.clientMsgId&&e.clientMsgId===msgId||e.ordinal===ordinal&&e.text===cmp)}}function ensureBrainDir(rawId){const brainRoot=join(agyDir,"brain");let bs;try{bs=lstatSync(brainRoot)}catch(e){e?.code==="ENOENT"&&lstatSync(agyDir).isDirectory()&&(mkdirSync(brainRoot,{mode:448}),bs=lstatSync(brainRoot))}if(bs?.isDirectory())try{mkdirSync(brainDirOf(rawId),{mode:448})}catch(e){if(e?.code!=="EEXIST")throw e}}function syncActiveTurnOptions(rawId,acp,{permission_mode,effort,orchestrator}={}){const runner=activeTurns.get(toPersonaId(rawId));if(!runner||runner.acp!==acp)return;if(permission_mode)runner.activeMode=effectiveModeOf(rawId);if(effort){const nextModel=sessionModels.get(rawId);nextModel&&(runner.activeModel=nextModel),runner.activeEffort=isOrchestratorModel(runner.activeModel)?"":readStoredMode(rawId)?.effort||effort}if(orchestrator)try{const next=validateOrchestratorParam(orchestrator),prev=runner.activeOrchestrator||{planner:"",executor:""};runner.activeOrchestrator={planner:next.planner||prev.planner,executor:next.executor||prev.executor}}catch{}}function optionsMatchActiveTurn(rawId,runner,entry,anyModel=!1,strictArg=!1){const p=entry.params,strict=strictArg||!!anyModel,boundary=assistantWriteProfiles.get(rawId);if(strict&&permissionChanges.has(rawId))return!1;if(boundary&&boundary.profile?.key!==runner.acp?.writeProfile?.key||(entry.readonlyProfile?.key||"")!==(runner.acp?.readonlyProfile?.key||"")||p.restart_worker===!0||runner.activeIsAsst!==void 0&&entry.isAsst!==runner.activeIsAsst||p.origin!==void 0&&(p.origin===INBOX_ORIGIN)!==!!runner.activeInbox)return!1;const curModel=runner.activeModel||sessionModels.get(rawId)||readStoredModel(rawId)||configuredModel()||"",sameModel=anyModel||!p.model||p.model===curModel||curModel!==""&&configuredModel(p.model)===configuredModel(curModel),sameMode=!p.mode||p.mode===(runner.activeMode||effectiveModeOf(rawId)),sameEffort=anyModel||!p.effort||p.effort===(runner.activeEffort||readStoredMode(rawId)?.effort||""),sameOrchestrator=!p.orchestrator||(()=>{try{const o=validateOrchestratorParam(p.orchestrator),a=runner.activeOrchestrator||{planner:"",executor:""};return o.planner===a.planner&&o.executor===a.executor}catch{return!1}})(),sameChannel=!p.channel&&!(strict&&entry.isAsst)||(p.channel?normalizeChannel(p.channel,providerEnv,agyDir):defaultChannel).key===(runner.acp?.channelSpec?.key||runner.activeChannelKey),nextEnv=entry.isAsst?envKey(p.env):"",sameEnv=!nextEnv||!envMoved(runner.acp?runner.acp.assistantEnv:JSON.parse(runner.activeEnvKey||"{}"),p.env),sameInboxPolicy=p.inbox_policy===void 0||(()=>{try{return!!runner.activeInbox&&JSON.stringify(normalizeInboxPolicy(p.inbox_policy,agyDir,home))===runner.activeInboxPolicyKey}catch{return!1}})(),sameGuestPolicy=p.guest_policy===void 0||(()=>{try{return!!runner.activeGuest&&JSON.stringify(normalizeGuestPolicy(p.guest_policy))===runner.activeGuestPolicyKey}catch{return!1}})(),samePolicy=entry.nextPolicy===entry.prevPolicy&&(runner.activePolicy===void 0||entry.nextPolicy===runner.activePolicy);return sameModel&&sameMode&&sameEffort&&sameOrchestrator&&sameChannel&&sameEnv&&sameInboxPolicy&&sameGuestPolicy&&samePolicy}
  function clientMsgIdFor(rawId) {
    return (index, text, ordinal, createdAt, step) => {
      const sent = sentMsgIds.get(`${rawId}:${ordinal}`);
      const liveId = sent && sent.text === comparableInput(text) ? sent.clientMsgId : undefined;
      return queuedInputs.clientMsgId(rawId, index, text, ordinal, createdAt, liveId, step);
    };
  }
function markDirtySeq(pid,seq){let set=dirtyLiveSeqs.get(pid);set||dirtyLiveSeqs.set(pid,set=new Set),set.add(seq)}
function markMetaDirty(pid,seqs,from){let entry=metaDirtySeqs.get(pid);entry||metaDirtySeqs.set(pid,entry={seqs:new Set,from:void 0});for(const seq of seqs||[])entry.seqs.add(seq);Number.isInteger(from)&&(entry.from=entry.from===void 0?from:Math.min(entry.from,from))}

function liveOverlay(pid){const turn=liveTurnOf(pid);return turn?.liveSteps.length&&!turn.yielded&&!(turn.bgSettledIndex!==void 0&&turn.compactionCheckpoint!==void 0)?turn:null}
function stampProjectedIdentities(proj,branch=""){for(const s of proj)s&&typeof s=="object"&&s[STEP_IDENTITY]===void 0&&Object.defineProperty(s,STEP_IDENTITY,{value:stepIdentity(s,branch)})}
function transcriptOf(rawId,native,transcript,rawTranscript){const pid=toPersonaId(rawId),turn=liveOverlay(pid);if(turn){const proj=[...turn.priorPending,...turn.liveSteps],steps=[...turn.base.steps,...proj];return stampProjectedIdentities(proj,turn.base.branch||""),{steps,history:projectedHistory(rawId,turn.base.history,proj,!0,steps,turn.base.steps.length),synthetic:!0,active:!0,live:turn,immutablePrefix:turn.base.steps.length,baseSteps:turn.base.steps}}const origRaw=rawTranscript;rawTranscript??=transcript?void 0:readTranscript(brainDirOf(rawId),!0),transcript??=exportedTranscriptOf(rawId,rawTranscript);const curMax=maxStepIndex(transcript.steps),pending=unexportedTurns.get(rawId);if(pending)if(pendingReplaced(rawId,pending,transcript,curMax))unexportedTurns.delete(rawId);else{const steps=[...pending.base.steps,...pending.steps];return stampProjectedIdentities(pending.steps,pending.base.branch||""),{...transcript,steps,history:projectedHistory(rawId,pending.base.history,pending.steps,!0,steps,pending.base.steps.length),synthetic:!0,active:!0,immutablePrefix:pending.base.steps.length,baseSteps:pending.base.steps}}const history=projectedHistory(rawId,transcript.history,transcript.steps,!1,transcript.steps,0,transcript.branch||"",()=>{rawTranscript&&exportedProjections.delete(rawTranscript),origRaw&&exportedProjections.delete(origRaw);const nextRaw=readTranscript(brainDirOf(rawId),!0);exportedProjections.delete(nextRaw),transcript=exportedTranscriptOf(rawId,nextRaw)});const effNative=withoutStaleWorking(rawId,native===void 0?readConversationStates().get(rawId):native),running=hasLiveWork(pid)||nativeWorking(effNative),tail=nativeTails.get(rawId);if(tail?.history===transcript.history){const exported=new Set(transcript.steps.map((step,index)=>step.step_index??index)),count=effNative?.step_count,failed=tail.key===tailKey(transcript,effNative)&&tail.failed,extra=[...tail.found.values(),failed].filter(step=>step&&!exported.has(step.step_index)&&!(step.step_index>=count)).sort((a,b)=>a.step_index-b.step_index);if(extra.length){const steps=[...transcript.steps];for(const step of extra){const at=steps.findIndex(other=>other.step_index>step.step_index);steps.splice(at<0?steps.length:at,0,step)}const turnEnded2=sessionTurnState(rawId,effNative,transcript,{steps},running,summaryReadFailure.count>0,rawTranscript).status==="done";return{...transcript,history,steps,immutablePrefix:steps.length,turnEnded:turnEnded2,active:running}}}const turnEnded=sessionTurnState(rawId,effNative,transcript,transcript,running,summaryReadFailure.count>0,rawTranscript).status==="done";return{...transcript,history,immutablePrefix:transcript.steps.length,turnEnded,active:running}}function withModeNotice(rawId,transcript){const notice=modeNotices.get(rawId);if(!notice)return transcript;const cached=modeNoticeCache.get(transcript.steps);if(cached&&cached.notice===notice)return{...transcript,steps:cached.steps,history:transcript.history,immutablePrefix:cached.immutablePrefix,baseSteps:void 0};const steps=[];let inserted=!1,insertedAt=-1;for(let i=0;i<transcript.steps.length;i++){const step=transcript.steps[i],index=typeof step?.step_index=="number"?step.step_index:i;!inserted&&index>=notice.at&&(steps.push({step_index:notice.at,type:MODE_NOTICE_STEP,status:"DONE",created_at:notice.created_at,content:AUTO_REFUSAL_NOTICE}),inserted=!0,insertedAt=i),steps.push(index>=notice.at?copyStepSymbols(step,{...step,step_index:index+1,native_step_index:step.native_step_index??index}):step)}inserted||(insertedAt=transcript.steps.length,steps.push({step_index:notice.at,type:MODE_NOTICE_STEP,status:"DONE",created_at:notice.created_at,content:AUTO_REFUSAL_NOTICE}));const basePrefix=Number.isInteger(transcript.immutablePrefix)?transcript.immutablePrefix:transcript.steps.length,immutablePrefix=insertedAt<=basePrefix?basePrefix+1:basePrefix;return modeNoticeCache.set(transcript.steps,{notice,steps,immutablePrefix}),{...transcript,steps,history:transcript.history,immutablePrefix,baseSteps:void 0}}function rememberAutoRefusalNotice(rawId){modeNotices.has(rawId)||(modeNotices.set(rawId,{at:maxStepIndex(transcriptOf(rawId).steps)+1,created_at:new Date().toISOString()}),markMetaDirty(toPersonaId(rawId),[],modeNotices.get(rawId).at+1),clearSessionReadFlights(rawId),syncTranscriptAppend(rawId))}const maskNativeIdle = native => ({ ...native, status: "CASCADE_RUN_STATUS_IDLE", not_fully_idle: false });
const staleWorkingCrash = new Map();
const readStaleWorking = rawId => fileVersions.text(join(brainDirOf(rawId), STALE_WORKING), parseStaleWorking);
// cut: the turn did not end there but was cut (CUT_TURN).
function writeStaleWorking(rawId, value, cut) {
  if (cut || readCutTurn(rawId)) writePrivate(brainDirOf(rawId), CUT_TURN, cut ? value : "");
  cutCommands.delete(rawId);
  if (promptFailures.get(rawId)?.cut) promptFailures.delete(rawId);
  return writePrivate(brainDirOf(rawId), STALE_WORKING, value);
}
const readCutTurn = rawId => fileVersions.text(join(brainDirOf(rawId), CUT_TURN), text => text?.trim());
function markStaleWorking(rawId, count = nativeStateOf(rawId)?.step_count, opts) {
  const mark = Number.isInteger(count) ? count : -1;
  staleWorkingAt.set(rawId, mark);
  if (opts?.crashed) {
    staleWorkingCrash.set(rawId, {
      crashed: true,
      childPid: Number.isSafeInteger(opts.childPid) && opts.childPid > 0 ? opts.childPid : 0,
      absorbedFlush: false,
    });
  } else {
    staleWorkingCrash.delete(rawId);
  }
  writeStaleWorking(rawId, String(mark), opts?.cut);
}
const cutCommands = new Map(); // by conversation: running, ended or unknown; undefined while it is looked up, or when it waited for none
const processes = askSparingly(() => (options.processes ?? agyProcesses)(personadBin, agyBin, execFile), options.cutCommandMs);
// Nobody is left to go on when the command of a cut turn ends. Its row says that the session stopped, and whether the
// command still runs, so that it is not started twice. An error of its own says more, and stays.
async function lookAtCutTurn(rawId, mark, before) {
  try {
    const still = () => !stopped && readStaleWorking(rawId)?.mark === mark && !hasLiveWork(toPersonaId(rawId));
    if (Number(readCutTurn(rawId)) !== mark || !still()) return;
    const steps = exportedTranscriptOf(rawId).steps, tasks = backgroundTasks(rawId, steps);
    const fresh = !before && settleSubagents(tasks.allSubagents, fileMtimeMs(join(brainDirOf(rawId), STALE_WORKING)));
    // true: the turn waited for it; false: it did not; undefined: the record does not say, which counts in this turn alone
    const startsOf = (foreground, shells = tasks.running) => shells.filter(task => task.kind === "shell" && task[nonDaemonShell] === foreground).map(task => Date.parse(task.started_at));
    const began = Date.parse(steps.findLast(step => step.type === "USER_INPUT")?.created_at);
    const waited = startsOf(true), unsure = startsOf(undefined).filter(at => !(at < began));
    const settled = () => void (fresh || writePrivate(brainDirOf(rawId), CUT_TURN, "")); // the next companion settles fresh ones
    if (!waited.length && !unsure.length) return settled();
    // A remote project runs its conversations and their commands on another computer.
    const commands = options.remoteAgent ? null : (await processes())?.commands; // null: it cannot be told here; undefined: not this time
    const services = startsOf(false, tasks.running.filter(task => task.command)); // another tool has no process of its own
    const left = cutTurnLeft(waited, unsure, services, commands && (commands[rawId.toLowerCase()] ?? []), commands?.[""]);
    if (!still()) return;
    if (left !== before) {
      cutCommands.set(rawId, left ?? "ended"); // not left, though told before: what may have been its command is gone, and the words with it
      if ((promptFailures.get(rawId) ?? { cut: true }).cut) promptFailures.set(rawId, { cut: true, input: inputKey(rawId), fields: left && {
        turn_error: cutCommandText[left], turn_error_kind: "user", turn_error_code: "foreground_unconfirmed", turn_error_after_work: true,
      } });
      rt.sessionsChanged(0);
    }
    if (!left) return settled();
    if (commands !== null && left !== "ended") setTimeout(lookAtCutTurn, options.cutCommandMs ?? 60_000, rawId, mark, left).unref();
  } catch (err) {
    log(`persona: agy cut turn ${rawId}: ${err.message}`);
  }
}
function markLiveOwner(rawId, childPid) {
  return Number.isSafeInteger(childPid) && childPid > 0
    ? (staleWorkingAt.delete(rawId), staleWorkingCrash.delete(rawId), writeStaleWorking(rawId, `p:${process.pid}:${childPid}`))
    : false;
}
function clearStaleWorking(rawId) {
  const had = staleWorkingAt.delete(rawId);
  staleWorkingCrash.delete(rawId);
  if (had || readStaleWorking(rawId) !== void 0) writeStaleWorking(rawId, "");
}
// Process numbers are given out again after a restart, so an owner from before it is dead whoever has its numbers now.
const computerStartedAt = (options.bootedAt ?? bootedAt)();
function isDeadOwner(rec, rawId) {
  if (rec?.kind !== "owner") return false;
  const recordedAt = rawId && fileMtimeMs(join(brainDirOf(rawId), STALE_WORKING));
  if (recordedAt && recordedAt < computerStartedAt) return true;
  if (rec.pid === process.pid) {
    if (!(rec.childPid > 0 && pidDead(rec.childPid))) return false;
    if (rawId) {
      const pid = toPersonaId(rawId);
      if (hasLiveWork(pid)) return false;
      const acp = acpOf(rawId);
      if (acp?.proc?.pid && acp.proc.pid !== rec.childPid && !pidDead(acp.proc.pid) && acp.isSessionLoaded(rawId)) return false;
    }
    return true;
  }
  return pidDead(rec.pid) && pidDead(rec.childPid);
}
// Turns cut by the stop of this companion. Their agy may still write a step on its way down, so they are settled once it
// is gone. One that outlives the stop, or a stop that is cut itself, leaves its owner on record for the next companion.
const cutByStop = new Set();
function reconcileStaleOwner(rawId) {
  const rec = readStaleWorking(rawId);
  if (hasLiveWork(toPersonaId(rawId)) || !isDeadOwner(rec, rawId)) return;
  let raw;
  try { raw = summaryDb(rawId).get(rawId); } catch { return; }
  nativeWorking(raw) ? markStaleWorking(rawId, raw.step_count, { crashed: true, cut: true, childPid: rec.childPid }) : clearStaleWorking(rawId);
}
function liveIdleWorker(rawId, native) {
  const acp = native.status === "CASCADE_RUN_STATUS_IDLE" ? acpOf(rawId) : null;
  return !!(acp?.proc && acp.isSessionLoaded(rawId));
}
function isPersonaManaged(rawId, native) {
  restorePersonaSession(rawId);
  const pid = toPersonaId(rawId);
  return personaSessions.has(rawId) || drivenSessions.has(rawId) || createdAt.has(rawId) ||
    queuedTurns.has(pid) || assistants.has(pid) || isAssistantDir(workspacePathOf(native, "", skipPolicyDir), home, baseEnv);
}
function isAbandonedNativeWorking(rawId, native, now = Date.now()) {
  if (!nativeWorking(native) || hasLiveWork(toPersonaId(rawId)) || liveIdleWorker(rawId, native)) return false;
  const rec = readStaleWorking(rawId);
  if (rec?.kind === "owner") return isDeadOwner(rec, rawId) ? (markStaleWorking(rawId, native.step_count, { crashed: true, cut: true, childPid: rec.childPid }), true) : false;
  if (!(staleNativeWorkingMs > 0)) return false;
  const at = work.activityAt(rawId, parseValidMs(native.last_modified_time), conversationDir(rawId), staleNativeWorkingMs, now);
  return at > 0 && now - at >= staleNativeWorkingMs;
}
function withoutStaleWorking(rawId, native) {
  if (!native) return native;
  let mark = staleWorkingAt.get(rawId);
  if (mark === void 0) {
    if (!nativeWorking(native) || hasLiveWork(toPersonaId(rawId))) return native;
    const rec = readStaleWorking(rawId);
    if (rec?.kind === "step") {
      mark = rec.mark;
      if (!(Number.isInteger(native.step_count) && native.step_count > mark)) staleWorkingAt.set(rawId, mark);
    } else if (rec?.kind === "owner") {
      if (!isDeadOwner(rec, rawId)) return native;
      markStaleWorking(rawId, native.step_count, { crashed: true, cut: true, childPid: rec.childPid });
      mark = staleWorkingAt.get(rawId);
    } else {
      if (isPersonaManaged(rawId, native) && isAbandonedNativeWorking(rawId, native)) return maskNativeIdle(native);
      lookForDead();
      return native;
    }
  }
  if (Number.isInteger(native.step_count) && native.step_count > mark) {
    const crash = staleWorkingCrash.get(rawId), pid = toPersonaId(rawId), acp = acpOf(rawId);
    if (crash?.crashed && !crash.absorbedFlush && nativeWorking(native) && !hasLiveWork(pid) &&
        !(acp?.proc && acp.isSessionLoaded(rawId)) && !(crash.childPid > 0 && !pidDead(crash.childPid))) {
      staleWorkingAt.set(rawId, native.step_count);
      crash.absorbedFlush = true;
      writeStaleWorking(rawId, String(native.step_count), readCutTurn(rawId));
      return maskNativeIdle(native);
    }
    return clearStaleWorking(rawId), native;
  }
  if (!nativeWorking(native)) return native;
  if (!stopped && !cutCommands.has(rawId) && readCutTurn(rawId)) {
    cutCommands.set(rawId, void 0);
    setImmediate(lookAtCutTurn, rawId, mark);
  }
  return maskNativeIdle(native);
}
// At work by its status, and nobody knows who works on it: a subagent's, a terminal's, or one from before its owner was
// kept. One that is being taken up is not such a one.
function ownerlessAtWork(rawId, native = readConversationStates().get(rawId)) {
  const pid = toPersonaId(rawId);
  if (options.remoteAgent || !native || !nativeWorking(native) || staleWorkingAt.has(rawId) || readStaleWorking(rawId) || hasLiveWork(pid) || queuedTurns.has(pid) ||
      archived.has(rawId) || acpOf(rawId)?.isSessionLoaded(rawId)) return;
  const writtenAt = work.activityAt(rawId, parseValidMs(native.last_modified_time), conversationDir(rawId));
  if (writtenAt > 0) return { id: rawId, steps: native.step_count ?? -1, waits: native.status === "CASCADE_RUN_STATUS_IDLE", writtenAt, terminal: hadTerminal(rawId) };
}
// Whether a terminal opened a conversation once, or one that it is a subagent of: its agy leaves presence/<id>.lock behind.
// true where that cannot be told: only a conversation that is its own root is known to have nobody above it.
function hadTerminal(rawId) {
  const states = readConversationStates(), line = new Set([rawId]);
  for (const id of line) {
    const native = states.get(id), raw = native && summaryDb(id).lineage(id, native.last_modified_time);
    const parents = [nativeRowParentId(id, native), raw?.parentId, knownSubagentParents.get(id)].filter(Boolean);
    if (!raw?.rootId || raw.rootId !== id && !parents.length || line.size > 32) return true;
    if ([agyDir, conversationDir(id)].some(dir => existsSync(join(dir, "presence", `${id}.lock`)))) return true;
    for (const above of [...parents, raw.rootId]) line.add(above);
  }
  return false;
}
// A conversation an agy CLI has open is that agy's, though the companion lists it too (#13451; cli-presence.ts). Its
// presence lock is read, never taken.
const presenceProbe = options.presenceProbe ?? createPresenceProbe({
  platform: options.presencePlatform, procDir: options.procDir, procLocks: options.procLocksPath, program: agyBin,
  onChange: () => { if (!stopped) rt.sessionsChanged(); },
});
function presenceLockOf(rawId) {
  return presenceProbe.state(rawId, [agyDir, conversationDir(rawId)]);
}
// Whether the companion's own work may have written the conversation lately.
function companionWrites(rawId, pid = toPersonaId(rawId)) {
  return hasLiveWork(pid) || promptTurns.has(pid) || exportPolls.has(rawId) || unexportedTurns.has(rawId) ||
    rewinding.has(pid) || forking.has(pid);
}
// The CLI's part in a conversation, from what is known now or, asked afresh, a promise of it; undefined for one no CLI
// opened.
function cliPresenceFrom(rawId, state) {
  return state === "missing" ? undefined :
    cliPresence(state, work.activityAt(rawId, 0, conversationDir(rawId)), Date.now(), companionWrites(rawId));
}
function cliPresenceOf(rawId) {
  return cliPresenceFrom(rawId, presenceLockOf(rawId));
}
// The companion does not load a conversation into its own agy to compare or read native steps while an agy CLI has it
// open, nor while that cannot be told for one a CLI ever opened: two agy processes would hold it, and a snapshot of a
// conversation another agy is writing is no rewind.
function cliOwnsNative(rawId) {
  const state = presenceLockOf(rawId);
  return state === "held" || state === "unknown" || state === "unprobed";
}
// A send, fork, rewind or mode change would drive a conversation another agy has open. It is asked afresh, and refused
// also when that cannot be told: refuse rather than fork (#23231). It throws at once, or, only where the answer must be
// asked for, returns a promise: callers await it only then, so a send that needs no answer does not yield before it is
// queued (a yield there reorders sends and cancels). The refusal is the node's for a call it stops before
// the companion (#13635), and comes ahead of the busy refusal the CLI's running summary would give.
function refuseCliOpen(rawId) {
  const state = presenceProbe.fresh(rawId, [agyDir, conversationDir(rawId)]);
  return typeof state?.then === "function" ? state.then(asked => refuseIfCliOpen(rawId, asked)) : refuseIfCliOpen(rawId, state);
}
function refuseIfCliOpen(rawId, state) {
  if (cliPresenceFrom(rawId, state)?.open) {
    throw new RpcError("This Antigravity conversation is open in agy in a terminal", "agy_in_terminal", { delivered: "none" });
  }
}
// What the status reads while agy's summary lags (map.js laggingSummaryState): asked only then, and never for a
// conversation the companion works on, rewinds or checks. Once the CLI stops writing, the list is pushed again when that
// stops counting, so a finished conversation does not read working until something else changes.
const cliQuietTimers = new Map();
function cliStatusOf(rawId, statesFailed) {
  const pid = toPersonaId(rawId);
  if (statesFailed || companionWrites(rawId, pid) || nativeCuts.has(rawId) || cutChecks.has(rawId)) return undefined;
  const cli = cliPresenceOf(rawId);
  if (cli?.quietAt && !stopped && !cliQuietTimers.has(rawId)) {
    const timer = setTimeout(() => {
      cliQuietTimers.delete(rawId);
      if (!stopped && !archived.has(rawId)) rt.sessionsChanged();
    }, Math.max(1, Math.min(cli.quietAt - Date.now() + 250, CLI_WRITE_MS + 250)));
    timer.unref?.();
    cliQuietTimers.set(rawId, timer);
  }
  return cli;
}
function turnStateOpts(rawId, native, running, statesFailed, knownFileMtimeMs = 0) {
  return {
    quietUnspecified: quietUnspecified(rawId, native, running, statesFailed, knownFileMtimeMs),
    cli: () => cliStatusOf(rawId, statesFailed),
  };
}
function settleDead({ id, waits, steps, writtenAt }) {
  log(`persona: agy ${id} died at work: step ${steps}, written ${new Date(writtenAt).toISOString()}`);
  markStaleWorking(id, steps, { cut: !waits });
  rt.sessionsChanged(0);
}
const lookForDead = createDeadConversations({
  suspects: () => {
    const found = stopped ? [] : [...readConversationStates()].flatMap(([id, native]) => ownerlessAtWork(id, native) ?? []);
    // Where somebody else can write, an agy that nobody here sees may be at work on them.
    const asked = new Map();
    return found.filter(({ id }) => {
      const dir = conversationDir(id);
      if (!asked.has(dir)) asked.set(dir, (options.ownDisk ?? onOwnDisk)([agyDir, join(agyDir, "brain"), join(dir, "conversations")]));
      return asked.get(dir);
    });
  },
  dead: settleDead, processes, lives: pid => !pidDead(pid), log,
}, options.deadLook);
// A subagent runs in its parent's agy, so it was cut with it, unless something was written to it since. Somebody may have
// gone on with it before the parent was found cut, so it must be quiet for a minute too, whatever its parent does by then.
// Says whether one is not quiet yet.
function settleSubagents(ids, cutAt) {
  const quietMs = options.deadLook?.quietMs ?? 60_000;
  let fresh = false;
  for (const id of stopped ? [] : ids ?? []) {
    try {
      const child = ownerlessAtWork(id);
      if (!(child?.writtenAt <= cutAt)) continue;
      if (Date.now() - child.writtenAt < quietMs) { fresh = true; continue; }
      settleDead(child);
      settleSubagents(backgroundTasks(id, exportedTranscriptOf(id).steps).allSubagents, cutAt);
    } catch (err) {
      log(`persona: agy subagent ${id}: ${err.message}`);
    }
  }
  if (fresh) setTimeout(settleSubagents, quietMs, ids, cutAt).unref();
  return fresh;
}
function isNativeBusy(rawId) { const native = nativeStateOf(rawId); return nativeWorking(native) && !isAbandonedNativeWorking(rawId, native); }
function isSingleSessionWorker(acp, rawId) {
  if (!acp?.proc || acp.closed) return false;
  if (acp.isAsst) return acp.assistantId === rawId;
  if (!acp.isSessionLoaded(rawId)) return false;
  for (const [id, rec] of acp.loadedSessions) {
    if (id !== rawId && rec?.loadedAt > 0 && !rec.inspectOnly) return false;
  }
  for (const [pid, r] of activeTurns) if (toAgyId(pid) !== rawId && r.acp === acp) return false;
  for (const [pid, t] of autonomousTurns) if (toAgyId(pid) !== rawId && t.acp === acp) return false;
  for (const pid of forking) if (toAgyId(pid) !== rawId && acpPool.poolKeyOf(toAgyId(pid)) === acp.poolKey) return false;
  for (const pid of rewinding) if (toAgyId(pid) !== rawId && acpPool.poolKeyOf(toAgyId(pid)) === acp.poolKey) return false;
  for (const id of checkTurns.keys()) if (id !== rawId && acpPool.poolKeyOf(id) === acp.poolKey) return false;
  for (const id of cutChecks.keys()) if (id !== rawId && acpPool.poolKeyOf(id) === acp.poolKey) return false;
  for (const id of autoFallbacks.keys()) if (id !== rawId && acpPool.poolKeyOf(id) === acp.poolKey) return false;
  for (const [id, asks] of permissionAsks) if (id !== rawId && asks?.size && [...asks.values()].includes(acp)) return false;
  for (const attempt of acp.promptAttempts) if (attempt.sessionId && attempt.sessionId !== rawId) return false;
  return !(acp.permissionRequests > 0);
}
function detectStuckIdleSession(rawId, acp = acpOf(rawId), { now = Date.now(), allowCancelUnconfirmed = false } = {}) {
  if (stopped || !rawId || !acp || !acp.proc || acp.closed || acp.recycling) return null;
  const pid = toPersonaId(rawId);
  if (archived.has(rawId) || rewinding.has(pid) || forking.has(pid) || permissionAsks.get(rawId)?.size || autonomousTurns.has(pid)) return null;
  if (!isSingleSessionWorker(acp, rawId)) return null;
  const stuck = acp.stuckIdleState?.(rawId, acp.proc, now);
  if (!stuck || !(stuck.count > 0)) return null;
  const rawNative = rawNativeStateOf(rawId);
  if (rawNative?.killed) return null;
  const nativeIdle = rawNative?.status === "CASCADE_RUN_STATUS_IDLE";
  const runner = activeTurns.get(pid);
  if (runner) {
    if (runner.acp !== acp || runner.setupPending) return null;
    const turn = runner.turn;
    const settledOrCancelled = released(turn) || runner.waiting || turn?.cancelled || turn?.cancelUnconfirmed;
    if (!settledOrCancelled && !nativeIdle && turn && hasForegroundWork(turn)) return null;
  }
  if (hasActiveBackgroundWork(rawId, acp)) return null;
  const postCancel = allowCancelUnconfirmed || !!runner?.turn?.cancelUnconfirmed ||
    (stuck.cancelledAt > 0 && now - stuck.cancelledAt >= stuckIdleCancelGraceMs);
  const requiredQuietMs = postCancel ? stuckIdleCancelGraceMs : stuckIdleQuietMs;
  const fileActivityAt = work.activityAt(rawId, parseValidMs(rawNative?.last_modified_time), conversationDir(rawId), requiredQuietMs, now);
  if (!(fileActivityAt > 0)) return null;
  const loadedAt = acp.loadedSessions.get(rawId)?.loadedAt || 0;
  const activityFloor = Math.max(fileActivityAt, acp.startedAt || 0, loadedAt, stuck.lastProgressAt || 0);
  const singleQuietMs = stuckIdleQuietMs > 0 ? Math.min(staleNativeWorkingMs || Infinity, stuckIdleQuietMs * 2) : staleNativeWorkingMs;
  const countMet = postCancel || stuck.count >= stuckIdleMinRepeats ||
    (nativeIdle && singleQuietMs > 0 && now - activityFloor >= singleQuietMs) ||
    (staleNativeWorkingMs > 0 && now - activityFloor >= staleNativeWorkingMs);
  if (!countMet || now - activityFloor < requiredQuietMs) return null;
  return { acp, child: acp.proc, stuck, rawNative, postCancel };
}
async function recoverStuckIdleSession(rawId, trigger, opts = {}) {
  const existing = stuckRecoveries.get(rawId);
  if (existing) return existing;
  const match = detectStuckIdleSession(rawId, opts.acp ?? acpOf(rawId), opts);
  if (!match) return false;
  const { acp, child, stuck, rawNative } = match;
  const pid = toPersonaId(rawId);
  const childPid = child.pid || 0;
  const now = opts.now ?? Date.now();
  const flight = (async () => {
    if (stopped || acp.proc !== child || acp.closed || !isSingleSessionWorker(acp, rawId)) return false;
    const reason = `stuck idle waiting for ${stuck.missing} of ${stuck.total} user inputs`;
    const killReason = "stale:stuck_idle_missing_inputs";
    const stopErr = Object.assign(new Error(`agy acp recycled (${reason})`), { stuckIdleRecovered: true });
    log(JSON.stringify({
      event: "agy_stuck_idle_recovery",
      session: rawId,
      trigger,
      worker_kind: acp.isAsst ? "assistant" : "shared",
      pid: childPid,
      missing_inputs: stuck.missing,
      total_inputs: stuck.total,
      repeats: stuck.count,
      stuck_ms: Math.max(0, now - stuck.firstAt),
    }));
    if (nativeWorking(rawNative)) {
      markStaleWorking(rawId, rawNative.step_count, { crashed: true, childPid });
    }
    const runner = activeTurns.get(pid);
    if (acp.isAsst) {
      if (assistantAcps.get(rawId) === acp) {
        await retireAssistantAcp(acp, stopErr, killReason);
      } else {
        await acp.stop(stopErr, killReason);
        cleanupAcpInboxSettings(acp);
        clients.delete(acp);
      }
    } else {
      retireShared(acp.poolKey, acp, reason, killReason, stopErr);
      if (acp.recycling) await acp.recycling;
    }
    if (runner && runner.acp === acp) {
      if (runner.turn) runner.turn.stuckRecovered = true;
      runner.nativePrompt?.settle(false);
      if (!queueHead(pid)) {
        await waitBounded(runner.promise.catch(() => {}), Math.min(interruptSettleMs, 2e3));
      }
    }
    rt.sessionsChanged(0);
    return true;
  })().finally(() => {
    if (stuckRecoveries.get(rawId) === flight) stuckRecoveries.delete(rawId);
  });
  stuckRecoveries.set(rawId, flight);
  return flight;
}
// Worker lookup uses assistant classification, so its summary read must not reconcile working state.
function rawNativeStateOf(rawId) {
  let native;
  try {
    native = summaryDb(rawId).get(rawId);
    noteSummaryReadFor(rawId);
  } catch (error) {
    noteSummaryReadFor(rawId, error);
  }
  return native;
}
function nativeStateOf(rawId) { return withoutStaleWorking(rawId, rawNativeStateOf(rawId)); }
function nativeHistoryWorker(rawId) {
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

function readNativeError(rawId,native=nativeStateOf(rawId),transcript=exportedTranscriptOf(rawId)){native=withoutStaleWorking(rawId,native);const count=native?.step_count,pid=toPersonaId(rawId);if(!Number.isInteger(count)||hasLiveWork(pid)&&!promptTurns.get(pid)?.yielded||nativeWorking(native)||externalNativeReadUnsafe(rawId,native)||cliOwnsNative(rawId))return;const key=tailKey(transcript,native),previous=nativeTails.get(rawId),found=previous?.history===transcript.history?previous.found:new Map,missing=missingNativeTail(transcript.steps,count,found);if(!missing.length)return;if(previous?.key===key&&(!previous.retryAt||Date.now()<previous.retryAt))return previous.pending;const acp=nativeHistoryWorker(rawId);if(!acp)return;const entry={key,history:transcript.history,found,tries:previous?.key===key?previous.tries:0,failed:previous?.key===key?previous.failed:void 0};return nativeTails.set(rawId,entry),entry.pending=withAcp(acp,async()=>{const notFound=err=>err?.code==="not_found"||/\bnot_found\b|\btrajectory not found\b|\bcascade is not loaded\b/i.test(err?.message||""),timedOut=err=>/\btimed out\b/i.test(err?.message||"");let reloaded=!1,inspectProc;const releaseRead=acp.holdInspect?.(rawId);try{const offset=missing[0],read=async()=>(await acp.nativeRequest("GetCascadeTrajectorySteps",{cascadeId:rawId,stepOffset:offset,disableRehydration:!0})).steps||[];let steps;try{steps=await read()}catch(err){if(!notFound(err))throw err;acp.evictSession(rawId),steps=[]}if(missing.some(index=>!steps[index-offset])&&(reloaded=!0,await acp.ensureSessionLoaded(rawId,sessionCwds.get(rawId)||home,acp.isAsst?await mcpServersFor(toPersonaId(rawId),!0,!!acp.guest):[],acp.guest?[]:extraDirsFor(rawId),{inspectOnly:!0}),inspectProc=acp.proc,steps=await read()),nativeTails.get(rawId)!==entry||stopped)return;for(const index of missing)steps[index-offset]&&found.set(index,nativeErrorStep(steps[index-offset],index,desyncContext(rawId,transcript.steps,steps,offset,index)));noteNativeTrouble(acp,missing.map(index=>found.get(index))),entry.failed=void 0,(previous?.failed||missing.some(index=>found.get(index)))&&(markMetaDirty(pid,[...missing.map(index=>index+1),...(previous?.failed?.step_index!==void 0?[previous.failed.step_index+1]:[])]),syncTranscriptAppend(rawId),rt.sessionsChanged())}catch(error){if(nativeTails.get(rawId)!==entry||stopped)return;const permanent=error?.invalidSession===!0||reloaded&&notFound(error),timeout=!permanent&&timedOut(error);permanent?(entry.tries=3,entry.retryAt=void 0):++entry.tries<3&&(entry.retryAt=Date.now()+nativeErrorRetryMs);const text=permanent?"Antigravity no longer has this turn's history. Start a new conversation if you cannot continue.":timeout?"Timed out reading this turn's result from Antigravity.":"Persona could not read this turn's result from Antigravity.";entry.failed={step_index:missing.findLast(index=>!found.has(index)),type:"ERROR_MESSAGE",status:"DONE",created_at:new Date().toISOString(),content:text,...permanent||timeout?{local_notice:!0}:{},turn_error:{turn_error:text,...permanent?{turn_error_kind:"user"}:{}}},log(`agy native turn error (${toPersonaId(rawId)}): ${error.message}`),markMetaDirty(pid,[entry.failed.step_index+1,...(previous?.failed?.step_index!==void 0?[previous.failed.step_index+1]:[])]),syncTranscriptAppend(rawId),rt.sessionsChanged()}finally{inspectProc&&acp.evictInspectOnlySession(rawId,inspectProc),releaseRead?.(),entry.pending=void 0}}),entry.pending._at=Date.now(),entry.pending}function desyncContext(rawId,exported,steps,offset,index){const pid=toPersonaId(rawId),turn=promptTurns.get(pid)||activeTurns.get(pid)?.turn;if(cancelling.has(rawId)||turn?.cancelled||turn?.pendingDetach||autonomousTurns.get(pid)?.pendingDetach)return;let input=-1,inputAt=0;const note=(at,type,created)=>{type==="USER_INPUT"&&(at>index?input=1/0:at>input&&(input=at,inputAt=Date.parse(created||"")||0))};exported.forEach((step,i)=>note(step.step_index??i,step.type,step.created_at)),steps.forEach((step,j)=>note(offset+j,String(step?.type||"").replace(/^CORTEX_STEP_TYPE_/,""),step?.metadata?.createdAt));if(input>index||(selfCancels.get(rawId)??-1)>=inputAt)return;const tools=new Set;steps.forEach((step,j)=>{const name=step?.metadata?.toolCall?.name||String(step?.type||"").replace(/^CORTEX_STEP_TYPE_/,"").toLowerCase();offset+j>input&&offset+j<index&&/CANCELL?ED$/.test(step?.status||"")&&/^[\w.:-]{1,80}$/.test(name)&&tools.size<8&&tools.add(name)});return{recover:!0,tools:[...tools]}}function isUnspecifiedSummaryStatus(status){return status==null||status===""||status==="CASCADE_RUN_STATUS_UNSPECIFIED"}function externalNativeReadUnsafe(rawId,native){if(personaSessions.has(rawId)||createdAt.has(rawId)||settledTurns.has(rawId))return false;if(isUnspecifiedSummaryStatus(native?.status))return true;const store=join(conversationDir(rawId),"conversations",`${rawId}.db`);try{if(!statSync(store).isFile())return false}catch(error){return error?.code!=="ENOENT"&&error?.code!=="ENOTDIR"}const logs=join(brainDirOf(rawId),".system_generated","logs"),recent=Date.now()-6e4;for(const file of[store,`${store}-wal`,join(logs,"transcript.jsonl"),join(logs,"transcript_full.jsonl")])try{if(statSync(file).mtimeMs>=recent)return true}catch{}return false}function verifiedNoCutSteps(rawId, transcriptKey, native) {
  if (!transcriptKey || native?.status !== "CASCADE_RUN_STATUS_IDLE") return -1;
  const entry = noCutChecks.get(rawId);
  return entry?.retryAt === 0 && entry.cut === undefined && Number.isInteger(entry.verifiedSteps) &&
    entry.key === nativeCutKeyWithState(transcriptKey, native) ? entry.verifiedSteps : -1;
}

function quietUnspecified(rawId, native, running, statesFailed, knownFileMtimeMs = 0) {
  const pid = toPersonaId(rawId);
  return !running && !statesFailed && !!native && isUnspecifiedSummaryStatus(native.status) &&
    !nativeWorking(native) && !native.killed && !hasLiveWork(pid) && !promptTurns.has(pid) &&
    !rewinding.has(pid) && !nativeCuts.has(rawId) && !cutChecks.has(rawId) &&
    work.quiet(rawId, knownFileMtimeMs);
}

function maybeReclaimSettledTurn(rawId, pid, native, running, statesFailed, state, last, synthetic, persist, turnMeta) {
  const settled = settledTurns.get(rawId);
  if (!settled || running || statesFailed || synthetic || hasLiveWork(pid) || unexportedTurns.has(rawId)) return false;
  if (native?.status !== "CASCADE_RUN_STATUS_IDLE" || nativeWorking(native) || !Number.isInteger(native.step_count)) return false;
  if (state.status === "unknown" || !Number.isInteger(last?.index)) return false;
  if (!(last.index > settled.baseMaxIndex && native.step_count > last.index)) return false;
  if (settled.kind !== "cancelled") {
    if (!settled.persistedKey) persist?.();
    if (!settled.persistedKey) {
      const inputCount = typeof turnMeta?.explicitInputCount === "function"
        ? turnMeta.explicitInputCount() : turnMeta?.explicitInputCount;
      const newerTurn = (Number.isInteger(inputCount) && inputCount > settled.inputCount) ||
        (typeof turnMeta?.branch === "string" && turnMeta.branch !== settled.branch);
      if (!newerTurn) return false;
    }
  }
  settledTurns.delete(rawId);
  return true;
}

function resolvedSessionStatus(rawId, native, state, statesFailed, evidence) {
  // The open transport can outlive both forms of foreground completion.
  const pid = toPersonaId(rawId), turn = promptTurns.get(pid), runner = activeTurns.get(pid);
  if (state.status === "working" && !native?.killed && !turn?.cancelled && !permissionAsks.get(rawId)?.size) {
    if (turn?.bgSettledIndex !== undefined && evidence.settled() === "done") return "done";
    if (turn?.yielded) return "idle";
    if (!turn && runner?.waiting && !autonomousTurns.has(pid)) {
      return runner.turn.streamingText.trim() || evidence.settled() === "done" ? "done" : "idle";
    }
  }
  if (state.status !== "unknown" || statesFailed || rewinding.has(toPersonaId(rawId)) ||
      nativeCuts.has(rawId)) return state.status;
  if (state.reason === "summary_behind" || state.reason === "no_summary" ||
      state.reason === "summary_not_idle" && isUnspecifiedSummaryStatus(native?.status)) {
    const settled = evidence.settled();
    // Preserve done status through an in-flight cut check.
    if (settled === "done" || (!cutChecks.has(rawId) && settled)) return settled;
  }
  if (promptFailures.has(rawId) && !hasLiveWork(pid) &&
      (state.reason === "no_summary" || state.reason === "no_relevant_step" ||
       state.reason === "summary_behind" ||
       state.reason === "summary_not_idle" && isUnspecifiedSummaryStatus(native?.status))) {
    return "idle";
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

function sessionTurnState(rawId, native, exported, nativeTranscript, running, statesFailed, rawTranscript, settledFn, knownFileMtimeMs = 0) {
  const evidence = running ? null : transcriptStateEvidence(nativeTranscript.steps);
  const state = running ? { status: "working" } : transcriptStateFromEvidence(evidence, native, turnStateOpts(rawId, native, running, statesFailed, knownFileMtimeMs));
  const settled = settledFn || (() => matchesSettledTurn(rawId, exported));
  const status = resolvedSessionStatus(rawId, native, state, statesFailed, {
    maxStep: () => maxStepIndex(exported.steps),
    settled,
    synthetic: nativeTranscript.synthetic,
    cutKey: () => rawTranscript && nativeCutTranscriptKey(rawTranscript),
    last: () => relevantStepEvidence(lastRelevantStep(nativeTranscript.steps)),
  });
  maybeReclaimSettledTurn(rawId, toPersonaId(rawId), native, running, statesFailed, state, evidence?.last, nativeTranscript.synthetic, settled, {
    explicitInputCount: () => explicitInputs(exported.steps),
    branch: exported.branch || "",
  });
  return { state, status };
}

function relevantStepEvidence(step) {
  return step && { index: step.step_index, completed: completedReply(step) };
}

function isSameFailedTurnInput(rawId, failure) {
  if (!failure || !Number.isInteger(failure.inputCount) || failure.inputCount <= 0) return false;
  const steps = exportedTranscriptOf(rawId).steps;
  if (explicitInputs(steps) !== failure.inputCount) return false;
  const lastInput = steps.findLast(explicitInput);
  if (!lastInput) return false;
  const lastIdx = lastInput.step_index;
  if (Number.isInteger(lastIdx) && steps.some(step => (step.step_index ?? -1) > lastIdx && completedReply(step))) return false;
  if (failure.clientMsgId && lastInput.client_msg_id) return lastInput.client_msg_id === failure.clientMsgId;
  const ts = Date.parse(lastInput.created_at || "");
  if (Number.isFinite(ts) && Number.isFinite(failure.startedAt) && !atOrAfter(ts, failure.startedAt)) return false;
  return comparableInput(cleanUserText(lastInput.content)) === failure.userText;
}
function inputStamp(history, input) {
  return [history, input?.step_index, input?.created_at].join("|");
}

function inputKey(rawId, transcript = exportedTranscriptOf(rawId)) {
  return inputStamp(transcript.history, transcript.steps.findLast(explicitInput));
}

function maybeReconcileNativeCut(rawId,native=readConversationStates().get(rawId),transcript=readTranscript(brainDirOf(rawId),!0)){const pid=toPersonaId(rawId);if(hasLiveWork(pid)||rewinding.has(pid)||nativeWorking(withoutStaleWorking(rawId,native))||externalNativeReadUnsafe(rawId,native)||cliOwnsNative(rawId))return;const count=native?.step_count,validCount=Number.isInteger(count)&&count>=0,existing=nativeCuts.get(rawId),maxStep=maxNumericStepIndex(transcript.steps);if(!(validCount&&maxStep>=count&&!cutMatches(existing,transcript))&&!cutNeedsCheck(existing,native))return;if(cutChecks.has(rawId))return cutChecks.get(rawId);const key=nativeCutCacheKey(transcript,native),cached=noCutChecks.get(rawId);if(cached?.key===key&&cached.cut===existing&&(!cached.retryAt||Date.now()<cached.retryAt))return;const acp=nativeHistoryWorker(rawId);if(!acp)return;const versionBefore=transcriptVersion(brainDirOf(rawId),!0)?.key,prevFails=cached?.key===key&&cached.cut===existing?cached.fails||0:0,markNoCut=(cut,retryAt,verifiedSteps,fails=0)=>putLru(noCutChecks,rawId,{key,cut,retryAt,...fails>0?{fails}:{},...verifiedSteps>0?{verifiedSteps}:{}},512),markRetry=()=>markNoCut(existing,Date.now()+Math.min(cutRetryMaxMs,cutRetryMs*4**prevFails),0,prevFails+1),check2=(async()=>{let inspectProc;const releaseRead=acp.holdInspect?.(rawId);try{const mcps=acp.isAsst?await mcpServersFor(pid,!0,!!acp.guest):[];await withAcp(acp,async()=>{await acp.ensureSessionLoaded(rawId,sessionCwds.get(rawId)||home,mcps,acp.guest?[]:extraDirsFor(rawId),{inspectOnly:!0}),inspectProc=acp.proc},!0);if(stopped||archived.has(rawId))return;const snapshot=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,disableRehydration:!0});if(stopped||archived.has(rawId))return;
      // The snapshot answers for the transcript the check began with only while nobody wrote it meanwhile (#13451).
      if(transcriptVersion(brainDirOf(rawId),!0)?.key!==versionBefore||cliOwnsNative(rawId)){nativeCuts.get(rawId)===existing&&!rewinding.has(pid)&&markRetry();return}if(snapshot.trajectory?.cascadeId!==rawId){nativeCuts.get(rawId)===existing&&!rewinding.has(pid)&&markRetry();return}const current=nativeCuts.get(rawId);if(stopped||archived.has(rawId)||current!==existing||rewinding.has(pid))return;const nativeSteps=snapshot.trajectory.steps||[],actual=nativeSteps.length;if(actual===0&&validCount&&count>0){nativeCuts.get(rawId)===existing&&!rewinding.has(pid)&&markRetry();return}const matched=cutMatches(current,transcript),exportMatches=nativeExportMatches(transcript,nativeSteps),skip=matched&&current.skip,end=skip.length%2&&actual>current.limit&&transcript.steps.at(current.limit-actual)?.step_index,bounds=end?end>skip.at(-1)&&[...skip,end]:skip,kept=bounds&&keptSteps(transcript.steps,bounds);const maxBefore=maxStepIndex(exportedTranscriptOf(rawId,transcript).steps);let changed=!1,installedCut=!1;current&&(!matched||current.limit!==actual&&exportMatches)&&(nativeCuts.delete(rawId),changed=!0),exportMatches&&maxStep>=actual&&(matched||actual===count)&&((!current||!matched)&&(changed=!0),rememberCut(rawId,transcript,actual,native),installedCut=!0),kept&&nativeSteps.every((step,index)=>nativeStepMatchesExport(step,kept[index]))&&(changed||=bounds!==skip||kept[actual],rememberCut(rawId,transcript,actual,native,kept[actual]?cutFrom(bounds,kept[actual].step_index):bounds),installedCut=!0);const verifiedIdle=!installedCut&&!nativeCuts.has(rawId)&&snapshot.status==="CASCADE_RUN_STATUS_IDLE"&&exportMatches&&actual>maxStep?actual:0;if(installedCut||changed){clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),deleteRollingTail(rawId),deleteNavHighlightIndex(rawId);const exportedAfter=exportedTranscriptOf(rawId).steps,maxAfter=maxStepIndex(exportedAfter),notice=modeNotices.get(rawId);notice&&maxAfter<maxBefore&&maxAfter<notice.at&&(modeNotices.delete(rawId),changed=!0),readSteeredInputs(rawId).length&&pruneSteeredInputs(rawId,explicitInputs(exportedAfter))&&(changed=!0)}installedCut||markNoCut(nativeCuts.get(rawId),0,verifiedIdle),verifiedIdle>0&&cached?.verifiedSteps!==verifiedIdle&&(changed=!0),changed&&clearSessionReadFlights(rawId),cutChecks.get(rawId)===check2&&cutChecks.delete(rawId),changed&&(syncTranscriptAppendAsync(rawId).catch(()=>{}),rt.sessionsChanged())}catch(error){!stopped&&!archived.has(rawId)&&nativeCuts.get(rawId)===existing&&!rewinding.has(pid)&&markRetry(),log(`agy rewind history: ${error.message}`)}finally{inspectProc&&acp.evictInspectOnlySession(rawId,inspectProc),releaseRead?.(),cutChecks.get(rawId)===check2&&cutChecks.delete(rawId)}})();return check2._at=Date.now(),cutChecks.set(rawId,check2),check2}async function reconcileNativeCut(rawId,native=readConversationStates().get(rawId),transcript=readTranscript(brainDirOf(rawId),!0)){return maybeReconcileNativeCut(rawId,native,transcript)}let summaryReadFailure={reason:"",count:0};function noteSummaryRead(error){const previous=summaryReadFailure;if(!error){previous.count&&log(`agy native summary reads recovered after ${previous.count} failure(s)`),summaryReadFailure={reason:"",count:0};return}const reason=String(error.errstr||error.code||"read error");reason!==previous.reason&&log(`agy native summaries unreadable: ${reason}`),summaryReadFailure={reason,count:previous.count+1}}
const summaryStores = new Map(), profileSummaryFailures = new Set();
function profileChannelOf(rawId) {
  const saved = personaSessions.get(rawId)?.channel?.id;
  if (saved) return profileIdOf(saved) ? saved : undefined;
  return indexedProfileIds.get(rawId);
}
function conversationDir(rawId) {
  const channel = profileChannelOf(rawId);
  return channel ? profileDirs.get(channel) ?? managedProfileDir(profileIdOf(channel)) : agyDir;
}
function claimIndexedSession(rawId, spec) {
  const existing = personaSessions.get(rawId) ?? personaSessionStore.read(rawId);
  assertProfileOwner(existing?.channel, spec);
  const owner = existing?.channel?.id ?? indexedProfileIds.get(rawId);
  if (owner && owner !== spec.id && (profileIdOf(owner) || profileIdOf(spec.id))) {
    throw new RpcError("Antigravity session belongs to a different channel", "channel_mismatch");
  }
  if (profileIdOf(spec.id)) indexedProfileIds.set(rawId, spec.id);
}
function savedChannelKey(rawId) {
  const { id, auth_mode: authMode, rev } = personaSessions.get(rawId).channel;
  return channelKey({ id, authMode, rev });
}
// A conversation keeps the channel it was made on and is never moved to another account or sign-in by itself (#36259).
// Refusing it happens before anything reaches Antigravity, and sending again does not help until that channel is back,
// so the refusal says both (delivered "none", retryable false): the node forgets the attempt and the hub stops retrying
// it as possibly delivered (#36759). sign_in_changed is native Antigravity on this computer having switched between
// OAuth and an API key since the conversation was made.
function channelMismatch(msg = "Antigravity session belongs to a different channel") {
  return new RpcError(msg, "channel_mismatch", { delivered: "none", retryable: false });
}
function channelRequired(saved) {
  const signInChanged = !!saved && saved.id === defaultChannel.id && typeof saved.auth_mode === "string" &&
    saved.auth_mode !== defaultChannel.authMode;
  const data = { delivered: "none", retryable: false, reason: signInChanged ? "sign_in_changed" : "channel_missing" };
  if (!signInChanged) {
    return new RpcError("The node must supply the session channel to resume this conversation", "channel_required", data);
  }
  const signIn = mode => mode === "oauth" ? "a Google account sign-in" : mode === API_KEY_METHOD ? "an API key" : "another sign-in";
  return new RpcError(
    `This conversation was started while Antigravity on this computer used ${signIn(saved.auth_mode)}. ` +
    `It now uses ${signIn(defaultChannel.authMode)}. Switch it to the current sign-in or continue in a new conversation.`,
    "channel_required",
    { ...data, saved_auth_mode: saved.auth_mode, current_auth_mode: defaultChannel.authMode, migratable: true },
  );
}
// A model (and so reasoning effort: each effort is a model variant) cannot change while a turn runs, nor during a fork
// or rewind. Nothing was changed, and the same change goes through once that ends (#37054), so the refusal says so
// with a code the hub words for people (busy; agy_turn_running while Antigravity replies) instead of a bare 502.
function modesBusy(reshaping) {
  return new RpcError("Antigravity session is busy", "busy",
    { delivered: "none", retryable: true, ...(reshaping ? {} : { reason: "agy_turn_running" }) });
}
function definiteRefusal(error) {
  return error?.data?.delivered === "none" && error.data.retryable === false;
}
// A model change (on Antigravity also a thinking effort: each is a model variant) while the conversation replies is
// kept for after the reply (#38181; docs/protocol/protocol.md "Queuing a model change"): {queued: true}, and the row's
// pending_model, its effort with it when the request names one. Picking the running
// model, or cancel_queued_model, drops it ({cancelled: true}; {applied: true} when nothing waits any more). A pick while
// the conversation rests supersedes what waited and applies at once. undefined: go on and apply the request now.
function queueModesChange(rawId, model, effort, cancel, busy) {
  // A change being applied now has been taken: cancelling it answers applied (set_model cannot be called back), and a
  // pick compares with the model it brings.
  const current = pendingModels.waiting(rawId),
    inFlight = current && pendingApplying.get(rawId)?.pending === current ? current : undefined;
  if (cancel) {
    if (inFlight) return { done: true, reply: { applied: true } };
    const dropped = pendingModels.clear(rawId);
    if (dropped) rt.sessionsChanged(0);
    return { done: true, reply: dropped ? { cancelled: true } : { applied: true } };
  }
  // An effort alone still applies to the running turn, and its steers follow it (queue-handoff.test.js); a model (on
  // Antigravity also an effort's variant) waits.
  if (!model) return;
  if (!busy) {
    if (pendingModels.clear(rawId)) rt.sessionsChanged(0);
    return;
  }
  const runner = activeTurns.get(toPersonaId(rawId)),
    running = inFlight?.model || runner?.activeModel || sessionModels.get(rawId) || readStoredModel(rawId) || "",
    target = configuredModel(model, acpOf(rawId)?.channelSpec) || "";
  if (!modelId(target)) throw new RpcError("Invalid model ID", "bad_request", { delivered: "none", retryable: false });
  const sameModel = !!running && (target === running || configuredModel(target) === configuredModel(running)),
    runningEffort = (inFlight ? inFlight.effort : runner?.activeEffort || readStoredMode(rawId)?.effort) || "";
  if (sameModel && (!effort || effort === runningEffort)) {
    if (inFlight) return { done: true, reply: {} };
    const dropped = pendingModels.clear(rawId);
    if (dropped) rt.sessionsChanged(0);
    return { done: true, reply: dropped ? { cancelled: true } : {} };
  }
  pendingModels.set(rawId, target, effort);
  schedulePendingCheck();
  rt.sessionsChanged(0);
  return { done: false, reply: { queued: true } };
}
// Applies the conversation's pending change through modes(), as a pick at rest would be. A failure is kept as the
// row's error (pending_model.error), and the conversation goes on with the model it has.
function applyPendingModel(rawId) {
  const p = pendingModels.waiting(rawId);
  if (!p) return Promise.resolve();
  const running = pendingApplying.get(rawId);
  if (running) return running;
  if (archived.has(rawId)) {
    pendingModels.clear(rawId);
    return Promise.resolve();
  }
  const work = modes({ session_id: toPersonaId(rawId), model: p.model, ...(p.effort ? { effort: p.effort } : {}), [APPLY_PENDING]: true })
    .then(() => { pendingModels.clear(rawId, p); }, (error) => {
      pendingModels.fail(rawId, p, error?.message || String(error));
      log(`agy pending model for ${rawId} not applied: ${error?.message || error}`);
    })
    .finally(() => {
      pendingApplying.delete(rawId);
      rt.sessionsChanged(0);
    });
  pendingApplying.set(rawId, Object.assign(work, { pending: p }));
  return work;
}
// Before a turn that is not a continuation: the pending change goes first; a message that names its own model
// supersedes it.
async function applyPendingBeforeTurn(rawId, entry) {
  const p = pendingModels.waiting(rawId);
  if (!p) return;
  if (typeof entry.params?.model === "string" && entry.params.model.trim()) {
    pendingModels.clear(rawId, p);
    rt.sessionsChanged(0);
    return;
  }
  await applyPendingModel(rawId);
}
// While a change waits, every pendingCheckMs: each conversation that rests now (its reply over, or the run Antigravity
// made on its own) gets its change.
function schedulePendingCheck() {
  if (pendingTimer || stopped || !pendingModels.waitingIds().length) return;
  pendingTimer = setInterval(checkPendingModels, pendingCheckMs);
  pendingTimer.unref?.();
}
function checkPendingModels() {
  const ids = stopped ? [] : pendingModels.waitingIds();
  if (!ids.length) {
    clearInterval(pendingTimer);
    pendingTimer = void 0;
    return;
  }
  for (const rawId of ids) {
    const pid = toPersonaId(rawId);
    if (hasLiveWork(pid) || forking.has(pid) || rewinding.has(pid) || pendingApplying.has(rawId) || isNativeBusy(rawId)) continue;
    applyPendingModel(rawId);
  }
}

function sessionChannel(rawId, channel, { markLatest = true } = {}) {
  const saved = (personaSessions.get(rawId) ?? personaSessionStore.read(rawId))?.channel;
  const owner = profileIdOf(saved?.id) ? saved.id : profileChannelOf(rawId);
  const spec = channel ? resolveChannel(channel, { markLatest: false }) : undefined;
  const migrate = spec?.migrate === true;
  if (owner && spec && owner !== spec.id || saved && saved.id !== spec?.id && profileIdOf(spec?.id)) {
    throw channelMismatch();
  }
  if (owner || profileIdOf(spec?.id)) {
    if (migrate) throw channelMismatch();
    const current = spec ?? profileSpecs.get(owner) ?? acpOf(rawId)?.channelSpec;
    if (!saved || !profileIdOf(current?.id)) throw channelRequired(saved);
    assertProfileOwner(saved, current);
  }
  if (spec) {
    if (migrate) {
      if (spec.id !== defaultChannel.id || spec.rev !== defaultChannel.rev || spec.env ||
          (saved && saved.id !== defaultChannel.id)) {
        throw channelMismatch();
      }
      if (spec.authMode !== defaultChannel.authMode) {
        throw saved && saved.auth_mode !== defaultChannel.authMode ? channelRequired(saved) : channelMismatch();
      }
      return defaultChannel;
    }
    if (saved && saved.id === defaultChannel.id && spec.id === defaultChannel.id &&
        (saved.auth_mode !== spec.authMode || saved.rev !== spec.rev)) {
      throw channelRequired(saved);
    }
    if (profileIdOf(spec.id) && markLatest) profileSpecs.set(spec.id, spec);
    return spec;
  }
  if (owner && !assistantAcps.has(rawId) && !acpPool.sessionPools.has(rawId)) {
    const current = profileSpecs.get(owner);
    if (current) return current;
    throw channelRequired(saved);
  }
  if (saved && !assistantAcps.has(rawId) && !acpPool.sessionPools.has(rawId) &&
      (saved.id !== defaultChannel.id || saved.auth_mode !== defaultChannel.authMode || saved.rev !== defaultChannel.rev)) {
    throw channelRequired(saved);
  }
  return null;
}
function managedProfileDir(id) {
  return join(profileParent, id, "home", ".gemini", "antigravity-cli");
}
function discoverProfileDirs() {
  for (const id of fileVersions.list(profileParent, names => names) ?? []) {
    const channelId = `agy@${id}`;
    if (!profileIdOf(channelId) || profileDirs.has(channelId) || drainedProfiles.has(channelId)) continue;
    const dir = managedProfileDir(id);
    try {
      if (lstatSync(dir).isDirectory()) profileDirs.set(channelId, realDirectory(dir));
    } catch {}
  }
}
function summaryStoreAt(dir) {
  let store = summaryStores.get(dir);
  if (!store) summaryStores.set(dir, store = createSummaryStateStore(join(dir, "conversation_summaries.db")));
  return store;
}
function summaryDb(rawId) {
  return summaryStoreAt(rawId ? conversationDir(rawId) : agyDir);
}
function readCacheMetadata() {
  discoverProfileDirs();
  const native = readCacheMetadataAt(agyDir);
  if (!profileDirs.size) return native;
  const convs = { ...native.convs }, cwdByConv = { ...native.cwdByConv };
  for (const rawId of Object.keys(convs)) {
    if (!profileChannelOf(rawId)) continue;
    delete convs[rawId];
    delete cwdByConv[rawId];
  }
  for (const [id, dir] of profileDirs) {
    const profile = readCacheMetadataAt(dir);
    for (const rawId of Object.keys(profile.convs)) {
      if (indexProfileSession(rawId, id, Object.hasOwn(native.convs, rawId))) {
        convs[rawId] = profile.convs[rawId];
        cwdByConv[rawId] = profile.cwdByConv[rawId];
      }
    }
  }
  return { convs, cwdByConv };
}
function indexProfileSession(rawId, id, hasNative) {
  if (!CONVERSATION_ID.test(rawId)) return false;
  const saved = personaSessions.get(rawId)?.channel ?? personaSessionStore.read(rawId)?.channel;
  const indexed = indexedProfileIds.get(rawId);
  if (saved ? saved.id !== id : hasNative || indexed && indexed !== id) return false;
  indexedProfileIds.set(rawId, id);
  return true;
}
function noteSummaryReadFor(rawId, error) {
  const id = profileChannelOf(rawId);
  if (!id) noteSummaryRead(error);
  else if (error) profileSummaryFailures.add(id);
  else profileSummaryFailures.delete(id);
}
function readConversationStates(checked = false) {
  discoverProfileDirs();
  const read = store => checked ? store.checkedStates() : store.states();
  let native;
  try { native = read(summaryDb()); noteSummaryRead(); }
  catch (error) { noteSummaryRead(error); native = new Map(); }
  if (!profileDirs.size) return native;
  const states = new Map([...native].filter(([rawId]) => !profileChannelOf(rawId)));
  for (const [id, dir] of profileDirs) {
    try {
      for (const [rawId, state] of read(summaryStoreAt(dir))) {
        if (indexProfileSession(rawId, id, native.has(rawId))) states.set(rawId, state);
      }
      profileSummaryFailures.delete(id);
    } catch { profileSummaryFailures.add(id); }
  }
  return states;
}
function readConversationStatesChecked() {
  return readConversationStates(true);
}
function mapTranscriptItemsOpts(rawId, transcript, { full = false, includeMedia = true,
  captureStateAt, captureEndState, checkpointSteps, checkpointEndByteOffset, minSeq } = {}) {
  const brainDir = brainDirOf(rawId);
  const cacheSlot = `${brainDir}|${full ? 1 : 0}|${includeMedia ? 1 : 0}`;
  const sentMsgVersion = sentMsgVersionOf(rawId);
  const cacheKey = `${cacheSlot}|${transcript.history}|m${sentMsgVersion}`;
  const isSteeredInput = steeredInputFor(rawId);
  if (transcript.live && !full && includeMedia && !(minSeq > 0)) {
    const liveTail = rollingTails.get(rawId);
    const liveNav = navHighlightIndexes.get(rawId);
    const curMode = modeNotices.get(rawId) || null;
    if (!liveTail || liveTail.live?.deref() !== transcript.live ||
        liveTail.history !== transcript.history ||
        liveTail.offset !== transcript.immutablePrefix ||
        liveTail.sentMsgVersion !== sentMsgVersion ||
        !liveNav || liveNav.live?.deref() !== transcript.live ||
        liveNav.history !== transcript.history ||
        liveNav.offset !== transcript.immutablePrefix ||
        liveNav.sentMsgVersion !== sentMsgVersion ||
        liveNav.modeNotice !== curMode) {
      captureStateAt = transcript.immutablePrefix;
    }
  }
  return {
    brainDir, full, includeMedia, deferExternalSize: !full, clientMsgIdFor: clientMsgIdFor(rawId),
    isSteeredInput, cacheSlot, cacheKey, sentMsgVersion, baseSteps: transcript.baseSteps,
    immutablePrefix: transcript.immutablePrefix, turnEnded: !!transcript.turnEnded,
    captureStateAt, captureEndState, checkpointSteps, checkpointEndByteOffset,
    ...(minSeq > 0 ? { minSeq } : {}),
  };
}

// Reuse the mapping already done for the send's push. The immutable base of
// the live projection shares the size and eviction limits of disk tails.
function rememberLiveBase(rawId, transcript, opts, mapped) {
  const turn = transcript.live;
  if (turn && !(opts.minSeq > 0) && mapped.capturedState && turn === liveOverlay(toPersonaId(rawId)) &&
      opts.sentMsgVersion === sentMsgVersionOf(rawId)) {
    const liveTail = rollingTails.get(rawId);
    if (!liveTail || liveTail.live?.deref() !== turn || liveTail.history !== transcript.history ||
        liveTail.offset !== transcript.immutablePrefix || liveTail.sentMsgVersion !== opts.sentMsgVersion) {
      const base = trimTailItems(mapped.capturedItems, MAX_ROLLING_TAIL_ENTRY_BYTES - 4096);
      saveRollingTail(rawId, {
        ...base, bytes: base.bytes + 4096, live: new WeakRef(turn), sentMsgVersion: opts.sentMsgVersion,
        history: transcript.history, offset: transcript.immutablePrefix, windowBaseState: mapped.capturedState,
      });
    }
    const curMode = modeNotices.get(rawId) || null;
    const liveNav = navHighlightIndexes.get(rawId);
    if (!liveNav || liveNav.live?.deref() !== turn || liveNav.history !== transcript.history ||
        liveNav.offset !== transcript.immutablePrefix || liveNav.sentMsgVersion !== opts.sentMsgVersion ||
        liveNav.modeNotice !== curMode) {
      const baseExt = extractNavItems(mapped.capturedItems);
      saveNavHighlightIndex(rawId, {
        live: new WeakRef(turn),
        sentMsgVersion: opts.sentMsgVersion,
        history: transcript.history,
        offset: transcript.immutablePrefix,
        modeNotice: curMode,
        windowBaseState: mapped.capturedState,
        baseEvents: baseExt.events,
        baseAnswers: baseExt.answers,
        baseRelevantToolUseIds: baseExt.relevantToolUseIds,
        baseItemSeqById: baseExt.itemSeqById,
        baseToolUseById: baseExt.toolUseById,
        baseTurnAnswers: baseExt.turnAnswers,
        baseBytes: baseExt.bytes,
        baseToSeq: mapped.capturedState.maxSeq,
        cursor: null,
        windowEvents: [],
        windowAnswers: [],
        windowItemSeqById: new Map(),
        windowToolUseById: new Map(),
        windowBytes: 0,
        toSeq: mapped.capturedState.maxSeq,
        bytes: 4096 + baseExt.bytes,
      });
    }
  }
  return mapped;
}

function mapTranscriptItems(rawId, transcript, options) {
  const opts = mapTranscriptItemsOpts(rawId, transcript, options);
  return rememberLiveBase(rawId, transcript, opts, stepsToItems(transcript.steps, opts));
}

async function mapTranscriptItemsAsync(rawId, transcript, options) {
  const opts = mapTranscriptItemsOpts(rawId, transcript, options);
  const mapped = await stepsToItemsAsync(transcript.steps, {
    ...opts, signal: options?.signal, priority: options?.priority, _ctrl: options?._ctrl,
  });
  return rememberLiveBase(rawId, transcript, opts, mapped);
}

function backgroundTasks(rawId,steps,now=Date.now()){let tasks=backgroundCache.get(steps);return(!tasks||Number.isFinite(tasks.nextExpiry)&&now>=tasks.nextExpiry)&&(tasks=extractBackground(steps,rawId,now),backgroundCache.set(steps,tasks)),noteKnownSubagents(rawId,tasks),tasks}let bgExpiryTimer,bgExpiryAt=0;function scheduleBackgroundExpiry(at){!Number.isFinite(at)||stopped||bgExpiryTimer&&bgExpiryAt<=at||(clearTimeout(bgExpiryTimer),bgExpiryAt=at,bgExpiryTimer=setTimeout(()=>{bgExpiryTimer=void 0,bgExpiryAt=0,stopped||rt.sessionsChanged()},Math.max(0,Math.min(at-Date.now()+25,2147483647))),bgExpiryTimer.unref?.())}
  const workerBgCache = new Map();
  const workerBgRefreshes = new Map();
  function exportedProjection(id) {
    return {
      cut: nativeCuts.get(id),
      retries: promptRetriesFor(id),
      notices: promptNoticesFor(id),
      seed: forkSeeds.get(id),
    };
  }
  function sameExportedProjection(saved, current) {
    if (!saved || !current) return false;
    for (const name of ["cut", "retries", "notices", "seed"]) {
      if (current[name] ? saved[name]?.deref() !== current[name] : !!saved[name]) return false;
    }
    return true;
  }
  function triggerWorkerBgRefresh(id) {
    if (stopped || archived.has(id) || workerBgRefreshes.has(id)) return;
    const bDir = brainDirOf(id);
    const pid = toPersonaId(id);
    const p = (async () => {
      const inc = listedIncStates.get(id);
      const proj = diskProjection(id, pid);
      if (inc && proj && !proj.cut && !proj.retries && !proj.notices && !proj.mode) {
        const advanced = await advanceListedIncAsync(id, "low");
        if (advanced) return;
      }
      const verBefore = transcriptVersion(bDir, true);
      if (!verBefore || stopped || archived.has(id)) return;
      const raw = await readTranscriptAsync(bDir, true, { cold: !watchedRawIds.has(id), priority: "low" });
      if (stopped || archived.has(id)) return;
      const exported = exportedTranscriptOf(id, raw);
      const bgSteps = foldBgSteps(null, exported.steps, 0, exported.steps.length).steps;
      const bg = backgroundTasks(id, exported.steps);
      const verAfter = transcriptVersion(bDir, true);
      if (verAfter && verAfter.key === verBefore.key) {
        putLru(workerBgCache, id, {
          version: verAfter.key,
          bg,
          bgSteps,
          projection: rememberListProjection(exportedProjection(id)),
        }, 128);
      }
      if (!watchedRawIds.has(id) && workerBgCache.get(id)?.version === verAfter?.key) {
        releaseColdTranscriptCaches(bDir, HUGE_TRANSCRIPT_READ_BYTES);
      }
    })().catch(() => {}).finally(() => {
      if (workerBgRefreshes.get(id) === p) workerBgRefreshes.delete(id);
    });
    workerBgRefreshes.set(id, p);
  }
  function workerSessionBusy(acp, id, states, finite) {
    if (!acp.isSessionLoaded(id)) return false;
    if (!finite && nativeWorking(withoutStaleWorking(id, states.get(id)))) return true;
    if (states.get(id)?.killed) return false;
    const bDir = brainDirOf(id);
    const pid = toPersonaId(id);
    const ver = transcriptVersion(bDir, true);
    if (!ver) return work.protectsWorker(acp, id, states, backgroundTasks(id, []), finite);
    const now = Date.now();
    const proj = diskProjection(id, pid);
    const listed = listedTranscriptCache.get(id);
    if (listed?.bg && ver.settled && listed.version === ver.key &&
        !(now >= listed.bg.nextExpiry) && sameListProjection(listed.projection, proj)) {
      return work.protectsWorker(acp, id, states, listed.bg, finite);
    }
    const inc = listedIncStates.get(id);
    if (inc && proj && !proj.cut && !proj.retries && !proj.notices && !proj.mode &&
        inc.cursor.target === ver.target && inc.cursor.fileMeta === ver.fileMeta &&
        inc.cursor.receiptVersion === ver.receiptVersion && inc.cursor.metaStable) {
      if (Number.isFinite(inc.bg.nextExpiry) && now >= inc.bg.nextExpiry) {
        inc.bg = extractBackground(inc.windowBgSteps, id, now);
        noteKnownSubagents(id, inc.bg);
      }
      return work.protectsWorker(acp, id, states, inc.bg, finite);
    }
    const ec = liveTurnOf(pid)?.listedExportCache;
    if (ec && ec.versionKey === ver.key) {
      if (Number.isFinite(ec.bg.nextExpiry) && now >= ec.bg.nextExpiry) {
        ec.bg = extractBackground(ec.windowBgSteps, id, now);
        noteKnownSubagents(id, ec.bg);
      }
      return work.protectsWorker(acp, id, states, ec.bg, finite);
    }
    const wbg = workerBgCache.get(id);
    if (wbg && wbg.version === ver.key && sameExportedProjection(wbg.projection, exportedProjection(id))) {
      if (Number.isFinite(wbg.bg.nextExpiry) && now >= wbg.bg.nextExpiry) {
        wbg.bg = extractBackground(wbg.bgSteps, id, now);
        noteKnownSubagents(id, wbg.bg);
      }
      return work.protectsWorker(acp, id, states, wbg.bg, finite);
    }
    if (!hasCachedTranscript(ver.target) && ver.size > HUGE_TRANSCRIPT_READ_BYTES) {
      triggerWorkerBgRefresh(id);
      return true;
    }
    return work.protectsWorker(acp, id, states, backgroundTasks(id, exportedTranscriptOf(id).steps), finite);
  }

  function acpProtected(acp, finite, states) {
    if (!acp.hasLoadedSessions()) return false;
    states ??= readConversationStates();
    return (profileIdOf(acp.channelSpec.id) ? profileSummaryFailures.has(acp.channelSpec.id) : summaryReadFailure.count) || [...acp.loadedSessions.keys()].some(id => workerSessionBusy(acp, id, states, finite));
  }
  function settleCompactionTurn(pid, turn) {
    turn.compaction = undefined;
    rt.compactionSettled(pid);
    rt.sessionsChanged(0);
  }
  function reconcileCompactionInput(turn, steps, cpIndex) {
    if (turn.compactionInputChecked) return;
    turn.compactionInputChecked = true;
    if (steps.some(s => (s.step_index ?? -1) > turn.exportedBaseMax && (s.step_index ?? -1) < cpIndex &&
        explicitInput(s) && isCompactCommand(cleanUserText(s.content)))) return;
    turn.latestInput = undefined;
    turn.initialInputOrdinal--;
    turn.inputCount = Math.max(0, turn.inputCount - 1);
    if (turn.deferredSteers) for (const item of turn.deferredSteers) item.ordinal = Math.max(0, item.ordinal - 1);
  }
  // The export can trail a completed prompt. Read just the native tail,
  // including one existing step so an empty/unloaded response cannot prove a boundary.
  async function compactBoundary(rawId, pin) {
    pin.assertLoaded();
    const stepOffset = maxStepIndex(readTranscript(brainDirOf(rawId), true).steps);
    if (!Number.isInteger(stepOffset) || stepOffset < 0 || nativeCuts.has(rawId)) throw idleSendFailure();
    const page = await pin.worker.nativeRequest("GetCascadeTrajectorySteps", {
      cascadeId: rawId, stepOffset, disableRehydration: true,
    }, pin);
    pin.assertLoaded();
    const { steps } = page;
    if (!Array.isArray(steps) || !steps.length || page.nextPageToken || page.hasMore || page.truncated ||
        page.incomplete || page.complete === false || steps.some(step => !step?.type) ||
        stepOffset + steps.length < nativeStateOf(rawId)?.step_count) throw idleSendFailure();
    return stepOffset + steps.length;
  }
  function completedCheckpoint(turn, steps, branch) {
    if (!Number.isInteger(turn.exportedBaseMax)) return;
    if (turn.pin && (!turn.written || !turn.pin.current() || branch !== turn.exportBranch ||
        !Number.isInteger(turn.firstNativeStep) || turn.steering)) return;
    return steps.find(s => s.type === "CHECKPOINT" && s.status === "DONE" &&
      s.step_index > turn.exportedBaseMax && (!turn.pin || (Number.isInteger(s.step_index) &&
        // Antigravity dates steps to the second: the index tells this prompt's checkpoint from an earlier one.
        s.step_index >= turn.firstNativeStep && atOrAfter(Date.parse(s.created_at), turn.writeStarted))));
  }
  function observeCompaction(rawId, pid, turn, steps, params, acp, branch) {
    const silent = params.silent_compaction === true;
    if (turn.compaction && turn.compactionCheckpoint === undefined && Number.isInteger(turn.exportedBaseMax)) {
      const cp = completedCheckpoint(turn, steps, branch);
      if (!cp) return;
      turn.compactionCheckpoint = cp.step_index;
      // Numbers only (#35564): the transcript size and how long after its last write the checkpoint was seen.
      const v = transcriptVersion(brainDirOf(rawId), true);
      v && log(`agy compaction checkpoint seen: ${v.size} B, ${Math.round(Date.now() - v.mtimeMs)} ms after the last transcript write`);
      reconcileCompactionInput(turn, steps, cp.step_index);
      // Cancel only the maintenance prompt. A session cancel also stops any concurrent steer.
      if ((silent || params.compact_only || /^\/compact$/i.test(turn.userText)) &&
          turn.written && !turn.cancelled && !turn.steering && !turn.hadBackground &&
          !params.images?.length && !turn.toolActivity && !permissionAsks.get(rawId)?.size &&
          !steps.some(s => s.step_index > turn.exportedBaseMax && (
            (s.type === "SYSTEM_MESSAGE" || s.type === "CORTEX_STEP_TYPE_SYSTEM_MESSAGE") &&
              (turn.hadWorkingChild || !isServerRestartNotice(s)) ||
            explicitInput(s) && cleanUserText(s.content) !== turn.userText || s.tool_calls?.length))) {
        turn.compactStopping = true;
        turn.cancelDeadline = workClock() + interruptSettleMs;
        acp.cancel(rawId, "checkpoint");
      }
      if (silent) rt.compactionCheckpoint(pid);
      else settleCompactionTurn(pid, turn);
    }
    const at = turn.compactionCheckpoint;
    if (Number.isInteger(at) && (turn.compactionContinued ||= steps.some(s => s.step_index > at && s.type !== "CHECKPOINT" && exportedWork(s)))) {
      steerQueuedIntoTurn(rawId, pid, turn);
    }
  }
  const released = turn => isReleased(turn ?? {});
  function steerEligible(rawId, runner, entry, anyModel = false, strict = false) {
    return !(runner.turn?.pin && runner.turn.compaction) && !runner.turn?.compactStopping && !runner.turn?.cancelled && !cancelling.has(rawId) && !permissionAsks.get(rawId)?.size &&
      !isCompactCommand(cleanUserText(entry.params.text || "")) && optionsMatchActiveTurn(rawId, runner, entry, anyModel, strict) &&
      !runner.acp?.mcpPromptIssue?.(rawId);
  }
  function handoffEligible(rawId, runner, entry) {
    // While background work keeps the native request open, every handoff is strict: an Assistant message that names no
    // account belongs to the default one, and none goes in while a permission change is on its way. A message that
    // names another model joins only once modelYieldsMs has elapsed, on the model in effect.
    const heldByBackgroundWork = hasActiveBackgroundWork(rawId, runner.acp);
    return !entry.steerFailed && runner.acp === acpOf(rawId) && runner.acp.isSessionLoaded(rawId) &&
      (steerEligible(rawId, runner, entry, false, heldByBackgroundWork) ||
        heldByBackgroundWork && modelYields(rawId, runner, entry) && steerEligible(rawId, runner, entry, true, true));
  }
  // Background work can keep the native request open for good, and then a message gets in through that request or not at
  // all. One that differs only by its model goes in on the model in effect once the request has been held for
  // modelYieldMs. Permission mode, guest and inbox scope, account, environment and rules never yield. For these
  // model-yielded handoffs optionsMatchActiveTurn is strict: an Assistant message that names no account is for the
  // default one, and none goes in while a permission change is on its way.
  function modelYields(rawId, runner, entry) {
    return (workClock() - runner.heldSince >= modelYieldMs) && hasActiveBackgroundWork(rawId, runner.acp);
  }
  function hasPendingHandoffs(rawId) {
    return !!(projectionHandoffs.get(rawId)?.size || mediaProjectionHandoffs.get(rawId)?.size);
  }
  function markMediaProjectionDirty(rawId, seqs) {
    if (!watchedRawIds.has(rawId) || !seqs?.length) return;
    let pending = mediaProjectionHandoffs.get(rawId);
    let added = false;
    for (const seq of seqs) {
      if (!Number.isSafeInteger(seq) || seq <= 0) continue;
      if (!pending) {
        pending = new Set();
        mediaProjectionHandoffs.set(rawId, pending);
      }
      pending.add(seq);
      added = true;
    }
    if (added) bumpWatchedPoll(toPersonaId(rawId));
  }
  // Only the companion sees both queue edits and the exact ACP write boundary. A successful
  // send receipt upstream does not own the payload once this runtime answers queued:true.
  const queuedInputs = createQueuedInputs(agyDir, { runtime: runtimeId, launcher: launcherName, prefix }, {
    log,
    // Reuse the node's image codecs without blocking the companion or exposing image data in argv.
    jpegDigest: ({ mime, data }) => new Promise(resolve => {
      const child = execFile(personadBin, ["node", "jpeg-digest", mime],
        { windowsHide: true, timeout: 5000, maxBuffer: 1024 },
        (err, stdout) => resolve(err ? undefined : stdout));
      child.stdin.on("error", () => resolve()).end(Buffer.from(data, "base64"));
    }),
    onMediaChanged: (rawId, changedSeqs) => {
      bumpSentMsgVersion(rawId);
      deleteListedTranscript(rawId);
      markMediaProjectionDirty(rawId, changedSeqs);
    },
  });

  function queueRejected(pid, op, detail, error, code = error.code) {
    try {
      log(JSON.stringify({ event: "agy_queue_rpc_rejected", op, code, detail, queue_len: queuedTurns.get(pid)?.length ?? 0 }));
    } catch { /* Preserve the original RPC error. */ }
    return error;
  }
  function queueFailure() {
    return new RpcError(queueNotice("unavailable"), "queue_unavailable", { delivered: "none" });
  }
  function unconfirmedQueue() {
    return new RpcError(unknownOutcomeText(), "echo_unconfirmed", { delivered: "unknown" });
  }
  function awaitingEcho(pid) {
    // A successful ACP write removes the visible entry before its native export arrives.
    return queuedTurns.get(pid)?.some(entry => entry.input?.dispatch) || queuedInputs.hasDispatch(toAgyId(pid));
  }
  function storeQueue(pid, op, change) {
    try { return change(); } catch { throw queueRejected(pid, op, "checkpoint_error", queueFailure()); }
  }
  function restoreQueue(rawId) {
    const inputs = queuedInputs.restore(rawId);
    if (!inputs.length) return;
    const pid = toPersonaId(rawId);
    queuedTurns.set(pid, inputs.map(input => ({
      input, recovered: true, queueText: input.text, images: input.images,
      params: { session_id: pid, text: input.text, images: input.images, client_msg_id: input.clientMsgId, ...(input.onceId ? { once_id: input.onceId } : {}) },
    })));
  }

  function checkQueue(rawId) {
    if (!queuedInputs.unavailable(rawId)) return;
    // Recheck only on explicit operations after an unreadable snapshot has been repaired.
    restoreQueue(rawId);
    if (queuedInputs.unavailable(rawId)) throw queueRejected(toPersonaId(rawId), "check_queue", "unreadable_snapshot", queueFailure());
    rt.sessionsChanged(0);
  }

  // Marker persisted for entries whose content or authority cannot be restored from the
  // queue snapshot: Send Now must keep asking for an explicit Edit/resend.
  // v1 is the #34537 marker. It bundles several causes (live `context` snapshot, write
  // generation, unknown keys). Follow-up code keeps the conservative enqueue marker but lets an
  // owner's explicit Send Now clear a historical v1/keyless entry when the Node's persisted
  // write-boundary record proves the policy is off (see historicalWriteOff in sendNow).
  const RESUME_REVIEW_KEY = "persona-resume-review:v1";
  // A per-turn orchestrator override is not persisted and cannot be re-derived for one
  // queued entry, so even a fresh Node resume authority must not silently substitute it.
  const RESUME_REVIEW_ORCH_KEY = "persona-resume-review:orchestrator:v1";
  // Node-injected, session-scoped runtime keys that are rebuilt from the current session at
  // dispatch time or re-derived from persistent state. They never carry message content and must
  // not make an ordinary Assistant/direction queue unrecoverable after a restart.
  const RESUME_RESTORABLE_PARAM_KEYS = new Set(["session_id", "text", "images", "client_msg_id", "once_id", "assistant",
    "steer", "supervision_instructions", "mode", "model", "effort", "env", "channel", "native_channel",
    "permission_mode", "memory_dir", "memory_instructions", "restart_worker", "assistant_write_boundary"]);
  // Derived / per-send values the journal does not keep and recovery must not replay. They are
  // known Node-injected keys, so their absence after restore is correct rather than a veto.
  // `context` is the Node-computed live snapshot: volatile, never journaled, and its durable
  // <persona-context> envelopes already live inside the message text.
  const RESUME_DERIVED_PARAM_KEYS = new Set(["context", "a2a_wake_on_send", "origin", "origin_token",
    "guest_token", "inbox_policy", "guest_policy"]);
  // Keys that always force Edit/resend because the snapshot cannot restore the value.
  const RESUME_HARD_REVIEW_PARAM_KEYS = new Set(["orchestrator"]);
  function resumeSettingsFingerprint(rawId, entry, legacy = false) {
    const { params, cwd, isAsst, nextPolicy } = entry;
    // Keep the original six fields (#31491) in order. Only the current format
    // adds the managed profile channel (#34537). Neither stores the worker environment.
    const parts = [cwd, isAsst, nextPolicy,
      params.mode || effectiveModeOf(rawId), params.model || readStoredModel(rawId),
      params.effort || readStoredMode(rawId)?.effort];
    if (!legacy) parts.push(profileChannelOf(rawId) || "");
    return policyHash(JSON.stringify(parts));
  }
  function hasActiveWriteAuthority(rawId, params) {
    // A disabled policy's generation alone cannot block recovery. The node
    // checks the current policy on every write.
    return params.assistant_write_boundary === true || params.assistant_write_blocked === true ||
      params.assistant_sandbox !== undefined || params.assistant_write_profile !== undefined || !!assistantWriteProfiles.get(rawId)?.profile ||
      params.enforce_readonly === true || params.readonly_sandbox !== undefined || isReadonlySession(rawId);
  }
  // Read the Node's last-fetched write-boundary record (<state root>/write-boundary.json). The
  // state root is the same one the Node writes with (identity.stateDir: PERSONA_HOME override or
  // the canonical/legacy root), so a custom state root or a second local Node instance cannot make
  // us read another instance's off record. It is the 0600 regular file personad writes.
  // Missing/unreadable/symlink/non-off is treated as protected (fail closed): a historical
  // review/keyless queue is not migrated while an owner policy might still be enforcing.
  // Returns true only when the record clearly says mode off/empty.
  function persistedWriteBoundaryOff() {
    try {
      const file = join(stateDir(home, baseEnv), "write-boundary.json");
      const st = lstatSync(file);
      if (!st.isFile() || st.isSymbolicLink() || st.size > 64 * 1024) return false;
      const raw = readFileSync(file, { encoding: "utf8", flag: constants.O_RDONLY | constants.O_NOFOLLOW });
      const rec = JSON.parse(raw);
      const wb = rec?.write_boundary;
      if (!wb || typeof wb !== "object") return false;
      const mode = typeof wb.mode === "string" ? wb.mode : "";
      return mode === "" || mode === "off";
    } catch {
      return false;
    }
  }
  function resumeKey(rawId, entry) {
    // Never serialize credentials, environments, authority, policy text or launch arguments.
    // A queue edit can always return the original text and pictures to the composer.
    const { params } = entry;
    // Inbox/guest workers need fresh attestation tokens the snapshot never stores: never auto-resume.
    if (isInboxSession(rawId) || isGuestSession(rawId)) return;
    // A per-turn orchestrator override is not persisted or re-derivable: distinct review marker.
    if (Object.keys(params).some(k => RESUME_HARD_REVIEW_PARAM_KEYS.has(k))) return RESUME_REVIEW_ORCH_KEY;
    // Context and policy generations are absent from the journal. Require
    // explicit review even for a disabled profile (#31491).
    if (params.context !== undefined || params.assistant_write_generation !== undefined ||
        hasActiveWriteAuthority(rawId, params)) {
      return RESUME_REVIEW_KEY;
    }
    // `env`/channel are accepted but never fingerprinted or journaled: env carries no credentials
    // (the gate proxy injects secrets) and ACP rebuilds/reuses the dedicated-worker environment.
    // Fail closed on any param key this runtime does not know how to restore or classify.
    if (Object.keys(params).some(k => !RESUME_RESTORABLE_PARAM_KEYS.has(k) &&
        !RESUME_DERIVED_PARAM_KEYS.has(k) && !RESUME_HARD_REVIEW_PARAM_KEYS.has(k))) return RESUME_REVIEW_KEY;
    return resumeSettingsFingerprint(rawId, entry);
  }
  function acceptedInput(rawId, entry) {
    return {
      text: entry.queueText, images: entry.images, clientMsgId: entry.params.client_msg_id,
      ...(entry.params.once_id ? { onceId: entry.params.once_id } : {}),
      resumeKey: resumeKey(rawId, entry),
    };
  }
  function replaceQueue(pid, next, op = "send") {
    const inputs = queue => queue.map(entry => entry.input).filter(Boolean);
    const before = inputs(queuedTurns.get(pid) ?? []), after = inputs(next);
    if (before.length || after.length) storeQueue(pid, op, () => queuedInputs.replace(toAgyId(pid), before, after));
    if (next.length) queuedTurns.set(pid, next);
    else queuedTurns.delete(pid);
  }
  function recordDispatch(rawId, entry, turn, ordinal = turn.inputCount) {
    const pid = toPersonaId(rawId), { seq } = turn;
    // agy can take the message as long as its turn runs, or a request of it is still open after a hand-over.
    const running = () => promptTurns.get(pid)?.seq === seq || !!activeTurns.get(pid)?.nativePrompt?.open;
    if (!turn.sent?.includes(entry)) (turn.sent ??= []).push(entry);
    if (!entry.input) {
      queuedInputs.sentDirectly(rawId, entry.params?.text ?? turn.userText, entry.images ?? [], running, entry);
      return;
    }
    storeQueue(pid, "send", () => queuedInputs.dispatch(rawId, entry.input, ordinal, turn.exportedBaseMax, running));
  }
  const queueChecks = new Map();
  function refreshQueueCacheDeps(rawId) {
    const dep = queuedInputs.checkTrackedFiles(rawId);
    if (dep.staleMedia || dep.needsReconcile) {
      bumpSentMsgVersion(rawId);
      deleteListedTranscript(rawId);
      if (dep.changedSeqs?.length) markMediaProjectionDirty(rawId, dep.changedSeqs);
      return true;
    }
    return false;
  }
  function reconcileQueue(rawId, steps) {
    if (stopped || !queuedInputs.needsReconcile(rawId, steps) || queueChecks.has(rawId)) return;
    const ctrl = makeWorkCtrl(0);
    const flight = checkEchoes(rawId, steps, ctrl).finally(() => {
      ctrl.cleanup?.();
      if (queueChecks.get(rawId) === flight) queueChecks.delete(rawId);
    });
    flight.ctrl = ctrl;
    queueChecks.set(rawId, flight);
  }
  async function checkEchoes(rawId, steps, readCtrl) {
    try {
      if (!await queuedInputs.reconcile(rawId, steps, () => stopped, readCtrl)) return;
    } catch {
      // A failed checkpoint leaves the old dispatch marker in place. It must never permit a retry.
      return;
    }
    bumpSentMsgVersion(rawId);
    const pid = toPersonaId(rawId), queue = queuedTurns.get(pid);
    if (!queue) return;
    const next = queue.filter(entry => !entry.input || queuedInputs.contains(rawId, entry.input));
    if (next.length === queue.length) return;
    if (next.length) queuedTurns.set(pid, next);
    else queuedTurns.delete(pid);
    rt.sessionsChanged(0);
  }

  // An attempt with an unknown outcome remains editable but can never be dispatched again.
  const sendable = entry => !entry.input?.dispatch;
  const reviewIndexes = queue => queue.flatMap((entry, i) => sendable(entry) ? [] : [i]);
  const queueHead = pid => queuedTurns.get(pid)?.find(sendable);
  function shiftQueue(pid, entry) {
    const queue = queuedTurns.get(pid);
    const index = queue?.indexOf(entry) ?? -1;
    if (index >= 0) {
      queue.splice(index, 1);
      if (!queue.length) queuedTurns.delete(pid);
      rt.sessionsChanged(0);
    }
    return entry;
  }
  // The messages of a turn that Antigravity's export does not show, the last ones written. A /compact is no message.
  function notExported(rawId, turn) {
    if (turn.compaction || !turn.sent) return [];
    const steps = readTurnExport(rawId).exported.steps;
    return turn.sent.slice(steps.filter(step => step.step_index > turn.exportedBaseMax && explicitInput(step)).length);
  }
  // A message that is cut within some 20 ms never gets into Antigravity's export, although the model reads it.
  // One from the queue that is still being prepared is also let out first, so that messages go in the order of the presses.
  // One second for a turn, before and after its cut together. Reading a huge export takes a while: look less often then.
  async function awaitExported(rawId, turn) {
    const pid = toPersonaId(rawId), by = turn.exportedBy ?? workClock() + 1_000;
    for (let at; at = workClock(), !stopped && !turn.discardPending && at < by &&
        (turn.written ? promptTurns.get(pid) === turn && notExported(rawId, turn).length : turn.fromQueue && activeTurns.get(pid)?.turn === turn);)
      await waitBounded(new Promise(() => {}), 10 + 4 * (workClock() - at));
    return by;
  }
  // Behind the message that Send now was pressed for, before the rest.
  function putBack(pid, turn, back) {
    const asked = entry => entry === turn.cutFor, queue = (queuedTurns.get(pid) ?? []).filter(entry => !back.includes(entry));
    const next = [...queue.filter(asked), ...back, ...queue.filter(entry => !asked(entry))];
    const fresh = back.filter(entry => !entry.input);
    for (const entry of fresh) entry.input = acceptedInput(toAgyId(pid), entry);
    try {
      const inputs = next.map(entry => entry.input).filter(Boolean);
      if (inputs.length) queuedInputs.replace(toAgyId(pid), inputs, inputs); // saved in this order
    } catch { // the saved queue cannot be written: they wait here all the same
      for (const entry of fresh) entry.input = undefined;
    }
    queuedTurns.set(pid, next);
    rt.sessionsChanged(0);
  }
  function steerQueuedIntoTurn(rawId, pid, turn) {
    const runner = activeTurns.get(pid), head = queueHead(pid);
    if (runner?.turn === turn) steerHead(rawId, pid, runner, head);
  }
  function steerHead(rawId, pid, runner, head) {
    if (!head || head.recovered || !sendable(head) || !runner?.steer || runner.steeringHead ||
        head.steerFailed || !steerEligible(rawId, runner, head)) return false;
    runner.steeringHead = head;
    const turn = runner.turn;
    const stillHead = () => runner.turn === turn && queueHead(pid) === head;
    runner.steer(head, {
      cancelled: () => !stillHead() || !steerEligible(rawId, runner, head),
      onSent: () => {
        runner.steeringHead = undefined;
        shiftQueue(pid, head);
      },
      onUnsent: () => {
        if (runner.turn !== turn) return;
        runner.steeringHead = undefined;
        if (stillHead() && !turn.cancelled) head.steerFailed = true;
        if (head.input?.dispatch) rt.sessionsChanged(0);
      },
    });
    return true;
  }
  // A native prompt may stay open after its foreground reply. Finishing a
  // background task can rewrite an earlier step without appending any items.
  // Reuse the prompt poll's export and the existing task cache. Never retain
  // the transcript, task descriptions or command output in the comparison key.
  function observeSettledBackground(rawId, turn, steps) {
    if (turn.bgSettledIndex === undefined || turn.cancelled) return;
    const tasks = backgroundTasks(rawId, steps);
    const previous = turn.settledBackground;
    if (previous?.ref.deref() === tasks) return;
    const key = JSON.stringify([
      tasks.running.map(t => t.id),
      tasks.ended.map(t => [t.id, t.status, t.ended_at]),
    ]);
    turn.settledBackground = { ref: new WeakRef(tasks), key };
    if (previous && previous.key !== key) rt.sessionsChanged(0);
  }
  function joinedTurnFailed(rawId, turn, exported, now) {
    const native = joinedTurnFailure(turn, exported) && readConversationStates().get(rawId), last = maxStepIndex(exported.steps);
    if (native?.status !== "CASCADE_RUN_STATUS_IDLE" || native.killed || native.not_fully_idle || !(native.step_count > last) ||
        permissionAsks.get(rawId)?.size || !activeTurns.get(toPersonaId(rawId))?.nativePrompt?.canFinish) {
      turn.joinedFailure = undefined;
      return false;
    }
    // agy can go on after an error. The turn is over when nothing more is written or streamed for a while.
    const seen = `${last}|${native.step_count}`;
    if (turn.joinedFailure?.seen !== seen) turn.joinedFailure = { seen, at: now };
    return now - Math.max(turn.joinedFailure.at, turn.foregroundAt) >= bgWaitGraceMs;
  }
  function pollForegroundTurn(rawId, pid, turn, acp, exported, now) {
    const runner = activeTurns.get(pid), native = runner.nativePrompt;
    if (turn.cancelled || turn.compactStopping) {
      if (now >= turn.cancelDeadline) {
        turn.cancelUnconfirmed = true;
        native.settle(false);
        if (detectStuckIdleSession(rawId, acp, { allowCancelUnconfirmed: true })) {
          void recoverStuckIdleSession(rawId, "cancel_unconfirmed", { acp, allowCancelUnconfirmed: true });
        }
      }
      return;
    }
    if (permissionAsks.get(rawId)?.size || rewinding.has(pid)) return;
    if (turn.bgSettledIndex !== undefined) {
      if (runner?.waiting && native?.open && detectStuckIdleSession(rawId, acp)) {
        void recoverStuckIdleSession(rawId, "settled_poll", { acp });
      }
      return;
    }
    if (joinedTurnFailed(rawId, turn, exported, now)) {
      if (!ownedTasks(acp, rawId, backgroundTasks(rawId, exported.steps)).length) {
        log(JSON.stringify({ event: "agy_joined_turn_failed", session: rawId }));
        native.finish(); // a late answer finds nobody waiting
        return;
      }
      turn.joinedFailure = undefined; // a command that ends can bring agy back
    }
    const verdict = work.foreground(acp, rawId, turn, exported, now, readConversationStates,
      () => backgroundTasks(rawId, exported.steps));
    const stalled = verdict?.kind === "unknown" && turn.previousDeadline ||
      exported.branch === turn.exportBranch && repeatedStreamTimeout(exported.steps, turn.exportedBaseMax);
    if (!verdict && !stalled) return;
    turn.live?.end();
    if (verdict?.kind === "done") {
      const completion = verdict.reply;
      rememberForeground(rawId, completion);
      if (turn.compactionCheckpoint === undefined) {
        const cp = exported.steps.find(step => step.type === "CHECKPOINT" && step.step_index > turn.exportedBaseMax);
        if (cp) turn.compactionCheckpoint = cp.step_index;
      }
      turn.bgSettledIndex = completion.index;
      turn.previousDeadline = false;
      turn.yielded = false;
      promptFailures.delete(rawId);
      turn.streamingText = completion.replyText;
      turn.liveTextCommitted = false;
      commitLiveText(pid, turn);
    } else {
      turn.yielded = true;
      rt.streamEnd(pid);
      if (stalled || verdict.kind === "unknown") {
        markStaleWorking(rawId);
        promptFailures.set(rawId, { input: inputKey(rawId, exported), deadlineIndex: maxStepIndex(exported.steps), fields: {
          turn_error: unknownOutcomeText(),
          turn_error_kind: "user", turn_error_code: "foreground_unconfirmed", turn_error_after_work: promptWork(turn, []),
          ...stalled && stalledContextError,
        } });
        if (stalled) {
          runner.parkQueue = turn.failed = true;
          log(JSON.stringify({
            event: "agy_queue_paused",
            session: rawId,
            reason: verdict?.kind === "unknown" && turn.previousDeadline ? "consecutive_foreground_deadline" : "repeated_stream_timeout",
            queued: queuedTurns.get(pid)?.length ?? 0,
          }));
        }
      }
    }
    native.settle(!runner.parkQueue);
    rt.sessionsChanged(0);
  }
  function sessionBackground(rawId, steps, native, status) {
    const tasks = Array.isArray(steps) ? backgroundTasks(rawId, steps) : steps;
    const acp = acpOf(rawId);
    const online = status !== "offline" && !native?.killed;
    const running = online ? ownedTasks(acp, rawId, tasks) : [];
    const live = running.length > 0;
    if (tasks.running.length) scheduleBackgroundExpiry(tasks.nextExpiry);
    const left = cutCommands.get(rawId) === "ended" ? tasks.running.filter(task => task.kind !== "shell" || task[nonDaemonShell] === false) : tasks.running;
    return {
      ...backgroundRow(live ? { ...tasks, running } : tasks, live),
      ...live && (status === "done" || status === "idle") && { agy_acp_pid: acp.proc.pid },
      ...online && left.length && !(acp?.proc && acp.isSessionLoaded(rawId)) && { agy_pane_background: left },
    };
  }
  function deleteListSummary(rawId){const existing=listSummaryBySession.get(rawId);existing&&(listSummaryBySession.delete(rawId),listSummaryBytes-=existing.bytes)}function saveListSummary(rawId,steps,count,summary){deleteListSummary(rawId);const bytes=512+count*8+2*((summary?.lastText?.length||0)+(summary?.turnError?.turn_error?.length||0)+(summary?.usage?.model?.length||0)+(summary?.plan?.current?.length||0)+(summary?.plan?.items?.reduce((n,x)=>n+(x.text?.length||0)+16,0)||0));if(maxListSummaryEntries<=0||bytes>maxListSummaryBytes)return;for(;listSummaryBySession.size>=maxListSummaryEntries||listSummaryBytes+bytes>maxListSummaryBytes;){const oldest=listSummaryBySession.keys().next().value;if(oldest===void 0)break;deleteListSummary(oldest)}listSummaryBySession.set(rawId,{stepIds:captureStepIds(steps,count),stepsRef:new WeakRef(steps),count,summary,bytes}),listSummaryBytes+=bytes}function listSummaryPrefix(rawId,steps,prefixLimit){const prev=prefixLimit>0?listSummaryBySession.get(rawId):void 0;return prev&&prev.count>0&&prev.count<=prefixLimit&&stepsPrefixMatchesIds(steps,prev.stepIds,prev.count,prev.stepsRef)?(listSummaryBySession.delete(rawId),listSummaryBySession.set(rawId,prev),prev):void 0}function summarizeTranscript(rawId,transcript){const{steps}=transcript,ver=sentMsgVersionOf(rawId),cached=listSummaryCache.get(steps);if(cached&&cached.ver===ver)return cached.summary;const isSteeredInput=steeredInputFor(rawId),run=(arr,s=0,st)=>stepsToItems(arr,{full:!1,summaryOnly:!0,startIndex:s,summaryState:st,...isSteeredInput?{isSteeredInput}:{},clientMsgIdFor:clientMsgIdFor(rawId)}),prefixLimit=Number.isInteger(transcript.immutablePrefix)?Math.max(0,Math.min(transcript.immutablePrefix,steps.length)):steps.length,prev=listSummaryPrefix(rawId,transcript.baseSteps??steps,prefixLimit);let startIndex=0,summaryState;if(prev){if(prev.count===prefixLimit&&prefixLimit===steps.length)return listSummaryCache.set(steps,{ver,summary:prev.summary}),prev.summary;startIndex=prev.count,summaryState=prev.summary.summaryState}if(prefixLimit>startIndex&&prefixLimit<steps.length){const prefixSteps=transcript.baseSteps??steps.slice(0,prefixLimit),prefixSummary=run(prefixSteps,startIndex,summaryState);saveListSummary(rawId,prefixSteps,prefixLimit,prefixSummary),startIndex=prefixLimit,summaryState=prefixSummary.summaryState}const summary=run(steps,startIndex,summaryState);return prefixLimit===steps.length&&(listSummaryCache.set(steps,{ver,summary}),saveListSummary(rawId,steps,steps.length,summary)),summary}async function summarizeTranscriptAsync(rawId,transcript,o){const{steps}=transcript,ver=sentMsgVersionOf(rawId),captureAt=Number.isInteger(o?.captureStateAt)?o.captureStateAt:-1,cached=listSummaryCache.get(steps);if(cached&&cached.ver===ver)return cached.summary;const isSteeredInput=steeredInputFor(rawId),run=(arr,s=0,st,cap=-1)=>stepsToItemsAsync(arr,{full:!1,summaryOnly:!0,startIndex:s,summaryState:st,...isSteeredInput?{isSteeredInput}:{},clientMsgIdFor:clientMsgIdFor(rawId),...o?.priority?{priority:o.priority}:{},...cap>=0?{captureStateAt:cap}:{}}),prefixLimit=Number.isInteger(transcript.immutablePrefix)?Math.max(0,Math.min(transcript.immutablePrefix,steps.length)):steps.length,prev=listSummaryPrefix(rawId,transcript.baseSteps??steps,prefixLimit);let startIndex=0,summaryState;if(prev){if(prev.count===prefixLimit&&prefixLimit===steps.length)return listSummaryCache.set(steps,{ver,summary:prev.summary}),prev.summary;startIndex=prev.count,summaryState=prev.summary.summaryState}if(prefixLimit>startIndex&&prefixLimit<steps.length){const prefixSteps=transcript.baseSteps??steps.slice(0,prefixLimit),prefixSummary=await run(prefixSteps,startIndex,summaryState);saveListSummary(rawId,prefixSteps,prefixLimit,prefixSummary),startIndex=prefixLimit,summaryState=prefixSummary.summaryState}const summary=await run(steps,startIndex,summaryState,captureAt>=startIndex?captureAt:-1);return prefixLimit===steps.length&&(listSummaryCache.set(steps,{ver,summary}),saveListSummary(rawId,steps,steps.length,summary)),summary}function turnCompletionKey(rawId) {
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

function diskProjection(rawId, pid) {
  // A late native echo must reconcile a recovered dispatch before serving cached history.
  if (awaitingEcho(pid) || rewinding.has(pid) || forkSeeds.has(rawId) || unexportedTurns.has(rawId) ||
      liveOverlay(pid) || projections.get(rawId)?.synthetic || !listedNativeTailStatic(rawId)) return null;
  return {
    cut: nativeCuts.get(rawId),
    retries: promptRetriesFor(rawId),
    notices: promptNoticesFor(rawId),
    mode: modeNotices.get(rawId),
  };
}

function listProjection(rawId, pid) {
  return liveTurnOf(pid) ? null : diskProjection(rawId, pid);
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
const MAX_ROLLING_TAIL_TOTAL_BYTES = 96 * 1024 * 1024;
let rollingTailBytes = 0;

const navHighlightIndexes = new Map();
const navAdvanceFlights = new Map();
const MAX_NAV_HIGHLIGHT_ENTRIES = 64;
const MAX_NAV_HIGHLIGHT_BYTES = 64 * 1024 * 1024;
let navHighlightBytes = 0;

const listedIncStates = new Map();
const listedAdvanceFlights = new Map();
const MAX_LISTED_INC_STATES = 256;
const MAX_LISTED_INC_BYTES = 16 * 1024 * 1024;
let listedIncBytes = 0;

const foldBgSteps = (prev, steps, start, end) => foldBackgroundSteps(prev, steps, start, end, stepWeight);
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
  if (entry.bytes > MAX_ROLLING_TAIL_ENTRY_BYTES) return;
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

function computeStepMeta(prev, steps, start, end, stepOffset = 0) {
  let {
    count = 0, genericCount = 0, maxStep = -1, maxNumericStep = -1, denseEnd = 0,
    lastStep = null, lastRelevant = null, lastExplicitInput = null, explicitInputCount = 0,
    curTurnFailed = false, lastTurnFailed = false, lastStateStep = null,
    // An undefined head flag is still undecided. A false result is final.
    subHead, scheduledRun = false, orcaWorker,
  } = prev ?? {};
  const recentIndices = prev?.recentIndices ? prev.recentIndices.slice() : [];
  for (let i = start; i < end; i++) {
    const step = steps[i];
    const absIdx = stepOffset + i;
    const idx = typeof step?.step_index === "number" ? step.step_index : absIdx;
    count++;
    if (idx === denseEnd) denseEnd++;
    if (idx > maxStep) maxStep = idx;
    if (typeof step?.step_index === "number" && step.step_index > maxNumericStep) maxNumericStep = step.step_index;
    recentIndices.push(idx);
    if (recentIndices.length > 32) recentIndices.shift();
    lastStep = step ? { step_index: step.step_index, created_at: step.created_at } : null;
    if (!step || typeof step !== "object") continue;
    if (subHead === undefined || orcaWorker === undefined) {
      const type = String(step.type || "").trim().toUpperCase();
      if (subHead === undefined && (type || String(step.source || "").trim())) {
        subHead = isAgentIntroducedHead([step]);
      }
      if (orcaWorker === undefined && type === "USER_INPUT") {
        orcaWorker = isOrcaWorkerHead([step]);
      }
    }
    if (isRelevantTurnStep(step)) {
      lastRelevant = step;
    }
    if (explicitInput(step)) {
      explicitInputCount++;
      if (count === 1) scheduledRun = isScheduledHead(step);
      lastExplicitInput = lastStep;
    }
    const observedWake = isObservedWake(step);
    if (observedWake) curTurnFailed = false;
    if (step.type === "PLANNER_RESPONSE") {
      if (isPlannerErrorStepMeta(step)) curTurnFailed = true;
      lastStateStep = {
        index: step.step_index,
        type: step.type,
        statusFailed: stepStatusFailed(step),
        completed: completedReply(step),
      };
      lastTurnFailed = curTurnFailed;
    } else if (step.type === "GENERIC") {
      genericCount++;
      lastStateStep = {
        index: step.step_index,
        type: step.type,
        statusFailed: stepStatusFailed(step),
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
          statusFailed: stepStatusFailed(step),
          completed: false,
        };
        lastTurnFailed = curTurnFailed;
      }
    } else if (step.type === "ERROR_MESSAGE") {
      if (!observedWake) curTurnFailed = true;
      lastStateStep = {
        index: step.step_index,
        type: step.type,
        statusFailed: stepStatusFailed(step),
        completed: false,
      };
      lastTurnFailed = curTurnFailed;
    } else if (step.type === "PERSONA_AUTONOMOUS_WAKE") {
      curTurnFailed = false;
    }
  }
  return {
    count, genericCount, maxStep, maxNumericStep, denseEnd, lastStep, lastRelevant, lastExplicitInput, explicitInputCount,
    curTurnFailed, lastTurnFailed, lastStateStep, subHead, scheduledRun, orcaWorker,
    recentIndices,
  };
}

function incExportedHistory(rawId, compact, branch, structural) {
  return historyOf(rawId) + (compact ? ":compact" : "") +
    (branch ? ":branch:" + branch : "") + (structural ? ":rewrite:" + structural : "");
}

function incCutKey(entry) {
  return [entry.branch, entry.revision, entry.compact ? 1 : 0, entry.meta.count, entry.meta.maxNumericStep].join("\0");
}

function incTailKey(entry, native) {
  const last = entry.meta.lastStep;
  return [entry.exportedHistory, last?.step_index, last?.created_at, native?.step_count, native?.last_modified_time].join("|");
}

function cutWaiting(rawId) {
  const f = cutChecks.get(rawId);
  return !!f && Date.now() - (f._at || 0) < cutWaitMs;
}

// A raw cursor can follow a running export, but cannot replay inserted,
// hidden or renumbered steps. Live turns use their projected prefix below.
function rollingEligible(rawId, pid = toPersonaId(rawId)) {
  if (stopped || awaitingEcho(pid) || archived.has(rawId) || rewinding.has(pid) || forking.has(pid) ||
      liveOverlay(pid) || forkSeeds.has(rawId) || unexportedTurns.has(rawId) ||
      cutWaiting(rawId) || projections.get(rawId)?.synthetic || !listedNativeTailStatic(rawId)) return false;
  return !nativeCuts.has(rawId) && !promptRetriesFor(rawId) && !promptNoticesFor(rawId) && !modeNotices.has(rawId);
}

function rollingTailCanSkipNative(rawId, native, entry) {
  if (nativeWorking(native)) return true;
  const count = native?.step_count;
  if (!Number.isInteger(count)) return true;
  const missingTail = missingNativeTailFromMeta(entry.meta, count);
  if (cutChecks.has(rawId) && !cutWaiting(rawId) && !missingTail.length) return true;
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
  const state = running ? { status: "working" } : transcriptStateFromEvidence(stepEvidenceToTranscriptEvidence(entry.meta), native, turnStateOpts(rawId, native, running, statesFailed));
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
  const fitted = fitRollingTailEntry(windowBaseRawItems, mapped.rawItems, cursor);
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
    endState: mapped.endState ?? null,
    ...fitted,
    windowBaseMeta,
    pendingReply: mapped.pendingReply ?? null,
    toSeq: mapped.toSeq,
    meta,
    branch: raw.branch || "",
    revision: raw.revision || "",
    compact: !!raw.compact,
    exportedHistory: exported.history,
    updates: raw.updates || {},
    sourceRevision: raw.updateVersion || 0,
  });
  return { cursor, windowBaseMeta, meta };
}

async function advanceRollingTailAsync(rawId, opts = {}) {
  const initial = rollingTails.get(rawId);
  if (stopped || archived.has(rawId) || !initial?.cursor || initial.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
  return joinCoalescedFlight(rollingAdvanceFlights, rawId, opts.priority || "normal", opts.signal, async (ctrl) => {
    const entry = rollingTails.get(rawId);
    if (stopped || archived.has(rawId) || !entry?.cursor || entry.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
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
    if (refreshQueueCacheDeps(rawId) || !stillValid()) return null;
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
      resumeItems: entry.windowBase.items,
      turnEnded: false,
      ...(slideBy > 0 ? { captureStateAt: slideBy } : {}),
      captureEndState: true,
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _ctrl: ctrl,
    });
    if (refreshQueueCacheDeps(rawId) || !stillValid()) return null;
    const meta = computeStepMeta(entry.windowBaseMeta, res.allWindowSteps, 0, res.allWindowSteps.length, entry.cursor.windowStartIndex);
    let nextCursor = res.cursor;
    let nextBaseState = entry.windowBaseState;
    let slidRawItems = entry.windowBase.items;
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
    const fitted = fitRollingTailEntry(slidRawItems, mapped.rawItems, nextCursor, entry.windowBase);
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
      endState: mapped.endState ?? null,
      ...fitted,
      windowBaseMeta: nextBaseMeta,
      pendingReply: mapped.pendingReply ?? null,
      toSeq: mapped.toSeq,
      meta,
      branch: res.branch || "",
      revision: res.revision || "",
      compact: !!res.compact,
      exportedHistory: incExportedHistory(rawId, res.compact, res.branch, res.structural),
      updates: res.updates || {},
      sourceRevision: res.updateVersion || 0,
    };
    saveRollingTail(rawId, updated);
    return updated;
  });
}

function seedNavHighlightIndex(rawId, raw, fullCursor, mapped, exported, revisionRecord, sharedMeta) {
  if (stopped || archived.has(rawId) || !mapped || !Array.isArray(mapped.rawItems)) return;
  let cursor = fullCursor;
  let windowBaseState = mapped.capturedState;
  let baseRawItems;
  let windowRawItems;
  if (cursor && windowBaseState) {
    baseRawItems = mapped.capturedItems ?? mapped.rawItems.slice(0, mapped.capturedItemCount);
    windowRawItems = splitWindowItems(baseRawItems, mapped.rawItems, mapped.capturedItemCount);
  } else if (mapped.endState) {
    cursor = sharedMeta?.cursor?.windowStartIndex === raw.steps.length ? sharedMeta.cursor : captureTranscriptCursor(raw, 0, 0);
    if (!cursor || cursor.trailingSteps.length > 0) return;
    windowBaseState = mapped.endState;
    baseRawItems = mapped.rawItems;
    windowRawItems = [];
  } else {
    return;
  }
  const baseExt = extractNavItems(baseRawItems);
  const winExt = extractNavItems(windowRawItems, baseExt.relevantToolUseIds, baseExt.turnAnswers);
  const sameMeta = sharedMeta && sharedMeta.cursor.windowStartIndex === cursor.windowStartIndex;
  const windowBaseMeta = sameMeta ? sharedMeta.windowBaseMeta : computeStepMeta(null, raw.steps, 0, cursor.windowStartIndex, 0);
  const meta = sameMeta ? sharedMeta.meta : (cursor.windowStartIndex < raw.steps.length
    ? computeStepMeta(windowBaseMeta, raw.steps, cursor.windowStartIndex, raw.steps.length, 0) : windowBaseMeta);
  const winBytes = stepsWeightRange(cursor.windowSteps) + stepsWeightRange(cursor.trailingSteps);
  const bytes = 4096 + winBytes + baseExt.bytes + winExt.bytes;
  saveNavHighlightIndex(rawId, {
    cursor,
    verified: cursor.unverifiedAppends === 0,
    revisionRecord: revisionRecord || touchTranscriptRevision(cursor.target),
    sentMsgVersion: sentMsgVersionOf(rawId),
    windowBaseState,
    endState: mapped.endState ?? null,
    baseEvents: baseExt.events,
    baseAnswers: baseExt.answers,
    baseRelevantToolUseIds: baseExt.relevantToolUseIds,
    baseItemSeqById: baseExt.itemSeqById,
    baseToolUseById: baseExt.toolUseById,
    baseTurnAnswers: baseExt.turnAnswers,
    baseBytes: baseExt.bytes,
    windowEvents: winExt.events,
    windowAnswers: winExt.answers,
    windowRelevantToolUseIds: winExt.relevantToolUseIds,
    windowItemSeqById: winExt.itemSeqById,
    windowToolUseById: winExt.toolUseById,
    windowReplacesPriorNarration: winExt.replacesPriorNarration,
    endTurnAnswers: winExt.turnAnswers,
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
  const windowBaseBg = foldBgSteps(null, raw.steps, 0, cursor.windowStartIndex);
  const windowBg = allWindowSteps.length ? foldBgSteps(windowBaseBg, allWindowSteps, 0, allWindowSteps.length) : windowBaseBg;
  const bytes = 4096 + stepsWeightRange(allWindowSteps) + windowBg.bytes + 2 * ((parsed.lastText?.length || 0) + (parsed.turnError?.turn_error?.length || 0));
  saveListedIncState(rawId, {
    cursor,
    verified: cursor.unverifiedAppends === 0,
    revisionRecord: revisionRecord || touchTranscriptRevision(cursor.target),
    sentMsgVersion: sentMsgVersionOf(rawId),
    windowBaseState,
    windowBaseMeta,
    windowBaseBg,
    windowBgSteps: windowBg.steps,
    allWindowSteps,
    meta,
    bg,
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
  return joinCoalescedFlight(listedAdvanceFlights, rawId, priority, undefined, async (ctrl) => {
    const entry = listedIncStates.get(rawId);
    if (stopped || archived.has(rawId) || !entry || entry.sentMsgVersion !== sentMsgVersionOf(rawId)) return null;
    const stillValid = () => !stopped && !archived.has(rawId) &&
      listedIncStates.get(rawId) === entry && entry.sentMsgVersion === sentMsgVersionOf(rawId);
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
    if (refreshQueueCacheDeps(rawId) || !stillValid()) return null;
    const now = Date.now();
    const bgExpired = Number.isFinite(entry.bg.nextExpiry) && now >= entry.bg.nextExpiry;
    if (res.kind === "unchanged") {
      entry.cursor = res.cursor;
      entry.verified = res.verified;
      entry.revisionRecord = touchTranscriptRevision(res.cursor.target) || entry.revisionRecord;
      if (bgExpired) entry.bg = extractBackground(entry.windowBgSteps, rawId, now);
      listedIncStates.delete(rawId);
      listedIncStates.set(rawId, entry);
      return entry;
    }
    const nextBgState = foldBgSteps(entry.windowBaseBg, res.allWindowSteps, 0, res.allWindowSteps.length);
    const nextBg = bgExpired || !sameBgSteps(nextBgState.steps, entry.windowBgSteps)
      ? extractBackground(nextBgState.steps, rawId, now) : entry.bg;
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
    let nextBaseBg = entry.windowBaseBg;
    let nextAllWindow = res.allWindowSteps;
    if (slideBy > 0 && parsed.capturedState) {
      const evicted = nextCursor.windowSteps.slice(0, slideBy);
      nextBaseState = parsed.capturedState;
      nextBaseMeta = computeStepMeta(nextBaseMeta, evicted, 0, evicted.length, nextCursor.windowStartIndex);
      nextBaseBg = foldBgSteps(nextBaseBg, evicted, 0, evicted.length);
      nextCursor = {
        ...nextCursor,
        windowStartIndex: nextCursor.windowStartIndex + slideBy,
        windowBaseStepIndex: evicted[evicted.length - 1].step_index,
        windowSteps: nextCursor.windowSteps.slice(slideBy),
      };
      nextAllWindow = nextCursor.trailingSteps.length ? [...nextCursor.windowSteps, ...nextCursor.trailingSteps] : nextCursor.windowSteps;
    }
    const bytes = 4096 + stepsWeightRange(nextAllWindow) + nextBgState.bytes + 2 * ((parsed.lastText?.length || 0) + (parsed.turnError?.turn_error?.length || 0));
    const updated = {
      cursor: nextCursor,
      verified: res.verified,
      revisionRecord: touchTranscriptRevision(nextCursor.target) || entry.revisionRecord,
      sentMsgVersion: entry.sentMsgVersion,
      windowBaseState: nextBaseState,
      windowBaseMeta: nextBaseMeta,
      windowBaseBg: nextBaseBg,
      windowBgSteps: nextBgState.steps,
      allWindowSteps: nextAllWindow,
      meta,
      bg: nextBg,
      parsed: { toSeq: parsed.toSeq, lastText: parsed.lastText, usage: parsed.usage, compacted: parsed.compacted, plan: parsed.plan, turnError: parsed.turnError },
      branch: res.branch || "",
      revision: res.revision || "",
      compact: !!res.compact,
      exportedHistory: incExportedHistory(rawId, res.compact, res.branch, res.structural),
      sourceRevision: res.updateVersion || 0,
      bytes,
    };
    saveListedIncState(rawId, updated);
    return updated;
  });
}

function seedLiveExportCache(rawId, live, raw, exported, bg, version) {
  const cursor = captureTranscriptCursor(raw, 32, 256 * 1024);
  if (!cursor) return;
  const baseStepCount = !live.priorPending?.length && raw.steps.length >= live.base.steps.length &&
    (live.base.steps.length === 0 || raw.steps[live.base.steps.length - 1]?.step_index === live.exportedBaseMax)
    ? live.base.steps.length : -1;
  const baseBg = baseStepCount >= 0 ? foldBgSteps(null, raw.steps, 0, baseStepCount) : null;
  const baseMeta = baseStepCount >= 0 ? computeStepMeta(null, raw.steps, 0, baseStepCount, 0) : null;
  const windowBaseBg = baseBg && cursor.windowStartIndex === baseStepCount
    ? baseBg : foldBgSteps(null, raw.steps, 0, cursor.windowStartIndex);
  const allWindow = cursor.trailingSteps.length ? [...cursor.windowSteps, ...cursor.trailingSteps] : cursor.windowSteps;
  const windowBg = allWindow.length ? foldBgSteps(windowBaseBg, allWindow, 0, allWindow.length) : windowBaseBg;
  const windowBaseMeta = baseMeta && cursor.windowStartIndex === baseStepCount
    ? baseMeta : computeStepMeta(null, raw.steps, 0, cursor.windowStartIndex, 0);
  const meta = allWindow.length ? computeStepMeta(windowBaseMeta, allWindow, 0, allWindow.length, cursor.windowStartIndex) : windowBaseMeta;
  live.listedExportCache = {
    versionKey: version && cursor.target === version.target && cursor.fileMeta === version.fileMeta &&
      cursor.receiptVersion === version.receiptVersion && cursor.metaStable ? version.key : "",
    cursor,
    baseStepCount,
    baseBg,
    baseMeta,
    windowBaseBg,
    windowBgSteps: windowBg.steps,
    windowBaseMeta,
    meta,
    bg,
    inputKey: inputKey(rawId, exported),
    exportedHistory: exported.history,
    branch: raw.branch || "",
    sentMsgVersion: sentMsgVersionOf(rawId),
  };
}

async function readListedTranscript(rawId, pid, native, running, cacheLimit, statesFailed) {
  refreshQueueCacheDeps(rawId);
  const bDir = brainDirOf(rawId);
  const version = transcriptVersion(bDir, true);
  const cached = listedTranscriptCache.get(rawId);
  const incExisting = listedIncStates.get(rawId);
  const revision = touchTranscriptRevision(version?.target, cached?.revision ?? incExisting?.revisionRecord);
  let settledTurn = settledTurns.get(rawId);
  const projection = diskProjection(rawId, pid);
  if (version?.settled && cached?.version === version.key && sameListProjection(cached.projection, projection) &&
      !cutNeedsCheck(projection.cut, native) &&
      (settledTurn ? cached.settledTurn?.deref() === settledTurn : !cached.settledTurn) && (!settledTurn || cached.completionKey === turnCompletionKey(rawId)) &&
      (!settledTurn || settledTurn.kind === "cancelled" || !!settledTurn.persistedKey || cached.settledChecked || statesFailed || running) &&
      (!Number.isFinite(cached.bg.nextExpiry) || Date.now() < cached.bg.nextExpiry)) {
    cached.revision = revision;
    listedTranscriptCache.delete(rawId);
    listedTranscriptCache.set(rawId, cached);
    const state = running ? { status: "working" } : transcriptStateFromEvidence(cached.stateEvidence, native, turnStateOpts(rawId, native, running, statesFailed, version.mtimeMs || 0));
    const status = resolvedSessionStatus(rawId, native, state, statesFailed, {
      maxStep: () => cached.maxStep,
      settled: () => cached.settledStatus || readTurnCompletion(rawId, () => cached.completion),
      cutKey: () => cached.cutKey,
      last: () => cached.last,
    });
    if (settledTurn && maybeReclaimSettledTurn(rawId, pid, native, running, statesFailed, state, cached.stateEvidence?.last, false, undefined, {
      explicitInputCount: cached.explicitInputCount,
      branch: cached.branch,
    })) {
      cached.settledTurn = undefined;
      cached.settledStatus = "";
      cached.completionKey = undefined;
      if (!listedIncStates.has(rawId)) deleteListedTranscript(rawId);
    }
    return {
      ...cached, state, status,
      versionMtimeMs: version.mtimeMs || 0,
      history: projectedHistory(rawId, cached.exportedHistory, [], !1) + cached.historySuffix,
    };
  }
  const coldRead = !watchedRawIds.has(rawId) && !running;
  const readPriority = "low";
  const incEligible = !!(version && incExisting && projection && !projection.cut && !projection.retries &&
    !projection.notices && !projection.mode && !settledTurn &&
    (!hasCachedTranscript(version.target) || (incExisting.cursor.fileMeta === version.fileMeta &&
      incExisting.cursor.receiptVersion === version.receiptVersion && incExisting.cursor.metaStable)));
  if (incEligible) {
    const inc = await advanceListedIncAsync(rawId, readPriority);
    if (inc) {
      const stateEvidence = stepEvidenceToTranscriptEvidence(inc.meta);
      const state = running ? { status: "working" } : transcriptStateFromEvidence(stateEvidence, native, turnStateOpts(rawId, native, running, statesFailed, version.mtimeMs || 0));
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
      const fields = {
        bg: inc.bg,
        sourceRevision: inc.sourceRevision,
        inputKey: inputStamp(inc.exportedHistory, inc.meta.lastExplicitInput),
        explicitInputCount: inc.meta.explicitInputCount,
        hasSteps: inc.meta.count > 0,
        subHead: inc.meta.subHead,
        scheduledRun: inc.meta.scheduledRun,
        orcaWorker: inc.meta.orcaWorker,
        parsed: inc.parsed,
        stateEvidence,
      };
      if (!stopped && !archived.has(rawId) && inc.verified && version.settled &&
          inc.cursor.target === version.target && inc.cursor.fileMeta === version.fileMeta &&
          inc.cursor.receiptVersion === version.receiptVersion && inc.compact !== version.sourceFull &&
          sameListProjection(rememberListProjection(projection), diskProjection(rawId, pid)) && !settledTurns.get(rawId)) {
        const count = native?.step_count;
        const missingTail = Number.isInteger(count) ? missingNativeTailFromMeta(inc.meta, count) : [];
        saveListedTranscript(rawId, {
          version: version.key,
          revision: inc.revisionRecord,
          projection: rememberListProjection(projection),
          historySuffix: "",
          exportedHistory: inc.exportedHistory,
          ...fields,
          maxStep: inc.meta.maxStep,
          maxNumericStep: inc.meta.maxNumericStep,
          missingTail,
          tailKey: missingTail.length ? incTailKey(inc, native) : "",
          nativeKey: nativeHistoryKey(native),
          last: lastEv,
          cutKey,
          completion,
          branch: inc.branch || "",
        }, Math.max(MAX_LISTED_TRANSCRIPTS, cacheLimit));
      } else if (inc.revisionRecord && !stopped && !archived.has(rawId)) {
        if (cached) cached.revision = inc.revisionRecord;
        else saveListedTranscript(rawId, { revision: inc.revisionRecord }, Math.max(MAX_LISTED_TRANSCRIPTS, cacheLimit));
      }
      return { ...fields, history, state, status, synthetic: false, versionMtimeMs: version.mtimeMs || 0 };
    }
  }
  const live = liveOverlay(pid);
  const hasDiskMod = awaitingEcho(pid) || nativeCuts.has(rawId) || promptRetriesFor(rawId) || promptNoticesFor(rawId) || forkSeeds.has(rawId);
  if (live && version && !hasDiskMod) {
    if (!live.listedExportCache && live.exportCursor && !live.priorPending.length &&
        live.exportCursor.windowStartIndex === live.base.steps.length && live.exportCursor.target === version.target) {
      const lc = live.exportCursor;
      const baseBg = foldBgSteps(null, live.base.steps, 0, live.base.steps.length);
      const baseMeta = computeStepMeta(null, live.base.steps, 0, live.base.steps.length, 0);
      const lcSteps = lc.trailingSteps.length ? [...lc.windowSteps, ...lc.trailingSteps] : lc.windowSteps;
      const curBgState = lcSteps.length ? foldBgSteps(baseBg, lcSteps, 0, lcSteps.length) : baseBg;
      const curMeta = lcSteps.length ? computeStepMeta(baseMeta, lcSteps, 0, lcSteps.length, lc.windowStartIndex) : baseMeta;
      const curBg = lcSteps.length && !sameBgSteps(curBgState.steps, baseBg.steps)
        ? extractBackground(curBgState.steps, rawId) : backgroundTasks(rawId, live.base.steps);
      const lcBranch = lc.branch || lc.committedBranch || "";
      const lcGen = lc.baseGeneration || "";
      const curHistory = lcSteps.length
        ? incExportedHistory(rawId, lc.compact, lcBranch, lcGen)
        : live.base.history;
      const curBranch = lcSteps.length ? lcBranch : (live.base.branch || "");
      live.listedExportCache = {
        versionKey: lc.fileMeta === version.fileMeta && lc.receiptVersion === version.receiptVersion &&
          lc.metaStable && !lc.hasCommittedTail && !lc.hasCommittedRestored ? version.key : "",
        cursor: lc,
        baseStepCount: live.base.steps.length,
        baseBg,
        baseMeta,
        windowBaseBg: baseBg,
        windowBgSteps: curBgState.steps,
        windowBaseMeta: baseMeta,
        meta: curMeta,
        bg: curBg,
        inputKey: lcSteps.length ? inputStamp(curHistory, curMeta.lastExplicitInput) : inputKey(rawId, live.base),
        exportedHistory: curHistory,
        branch: curBranch,
        sentMsgVersion: sentMsgVersionOf(rawId),
      };
    }
    let ec = live.listedExportCache;
    if (ec && ec.sentMsgVersion !== sentMsgVersionOf(rawId)) {
      ec = live.listedExportCache = null;
    }
    if (ec) {
      const now = Date.now();
      const lc = live.exportCursor;
      if (ec.versionKey === version.key) {
        if (Number.isFinite(ec.bg.nextExpiry) && now >= ec.bg.nextExpiry) {
          ec.bg = extractBackground(ec.windowBgSteps, rawId, now);
        }
      } else if (lc && !live.priorPending.length && ec.baseBg && ec.baseMeta &&
          lc.windowStartIndex === ec.baseStepCount && lc.target === version.target &&
          lc.fileMeta === version.fileMeta && lc.receiptVersion === version.receiptVersion &&
          lc.metaStable && !lc.hasCommittedTail && !lc.hasCommittedRestored) {
        const lcSteps = lc.trailingSteps.length ? [...lc.windowSteps, ...lc.trailingSteps] : lc.windowSteps;
        const nextBgState = lcSteps.length ? foldBgSteps(ec.baseBg, lcSteps, 0, lcSteps.length) : ec.baseBg;
        if ((Number.isFinite(ec.bg.nextExpiry) && now >= ec.bg.nextExpiry) || !sameBgSteps(nextBgState.steps, ec.windowBgSteps)) {
          ec.bg = extractBackground(nextBgState.steps, rawId, now);
        }
        const meta = lcSteps.length ? computeStepMeta(ec.baseMeta, lcSteps, 0, lcSteps.length, lc.windowStartIndex) : ec.baseMeta;
        ec.cursor = lc;
        ec.windowBaseBg = ec.baseBg;
        ec.windowBgSteps = nextBgState.steps;
        ec.windowBaseMeta = ec.baseMeta;
        ec.meta = meta;
        const lcBranch = lc.branch || lc.committedBranch || "";
        const lcGen = lc.baseGeneration || "";
        ec.exportedHistory = incExportedHistory(rawId, lc.compact, lcBranch, lcGen);
        ec.branch = lcBranch;
        ec.inputKey = inputStamp(ec.exportedHistory, meta.lastExplicitInput);
        ec.versionKey = version.key;
      } else if (ec.cursor) {
        const delta = await readTranscriptDeltaAsync(bDir, true, ec.cursor, { priority: readPriority });
        if (delta.kind === "fallback" || liveOverlay(pid) !== live) {
          if (live.listedExportCache === ec) live.listedExportCache = null;
          ec = null;
        } else if (delta.kind === "unchanged") {
          ec.cursor = delta.cursor;
          if (live.exportCursor && live.exportCursor.windowStartIndex === delta.cursor.windowStartIndex &&
              delta.cursor.byteLength >= live.exportCursor.byteLength) {
            live.exportCursor = delta.cursor;
          }
          if (delta.cursor.target === version.target && delta.cursor.fileMeta === version.fileMeta &&
              delta.cursor.receiptVersion === version.receiptVersion && delta.cursor.metaStable) {
            ec.versionKey = version.key;
          }
          if (Number.isFinite(ec.bg.nextExpiry) && Date.now() >= ec.bg.nextExpiry) {
            ec.bg = extractBackground(ec.windowBgSteps, rawId, Date.now());
          }
        } else {
          if (live.exportCursor && live.exportCursor.windowStartIndex === delta.cursor.windowStartIndex &&
              delta.cursor.byteLength >= live.exportCursor.byteLength) {
            live.exportCursor = delta.cursor;
            live.exportDeltaSteps = delta.allWindowSteps;
          }
          const nextBgState = foldBgSteps(ec.windowBaseBg, delta.allWindowSteps, 0, delta.allWindowSteps.length);
          const nowDelta = Date.now();
          if ((Number.isFinite(ec.bg.nextExpiry) && nowDelta >= ec.bg.nextExpiry) || !sameBgSteps(nextBgState.steps, ec.windowBgSteps)) {
            ec.bg = extractBackground(nextBgState.steps, rawId, nowDelta);
          }
          ec.windowBgSteps = nextBgState.steps;
          const meta = computeStepMeta(ec.windowBaseMeta, delta.allWindowSteps, 0, delta.allWindowSteps.length, ec.cursor.windowStartIndex);
          let nextCursor = delta.cursor;
          const slideBy = tailWindowSlideOffset(nextCursor.windowSteps);
          if (slideBy > 0) {
            const evicted = nextCursor.windowSteps.slice(0, slideBy);
            ec.windowBaseBg = foldBgSteps(ec.windowBaseBg, evicted, 0, evicted.length);
            ec.windowBaseMeta = computeStepMeta(ec.windowBaseMeta, evicted, 0, evicted.length, nextCursor.windowStartIndex);
            nextCursor = {
              ...nextCursor,
              windowStartIndex: nextCursor.windowStartIndex + slideBy,
              windowBaseStepIndex: evicted[evicted.length - 1].step_index,
              windowSteps: nextCursor.windowSteps.slice(slideBy),
            };
          }
          ec.cursor = nextCursor;
          ec.meta = meta;
          ec.exportedHistory = incExportedHistory(rawId, delta.compact, delta.branch, delta.generation);
          ec.branch = delta.branch || "";
          ec.inputKey = inputStamp(ec.exportedHistory, meta.lastExplicitInput);
          if (nextCursor.target === version.target && nextCursor.fileMeta === version.fileMeta &&
              nextCursor.receiptVersion === version.receiptVersion && nextCursor.metaStable) {
            ec.versionKey = version.key;
          }
        }
      } else if (hasCachedTranscript(version.target)) {
        const raw = await readTranscriptAsync(bDir, true, { priority: readPriority });
        if (liveOverlay(pid) !== live || stopped || archived.has(rawId)) {
          ec = null;
        } else {
          const exported = exportedTranscriptOf(rawId, raw);
          const aligned = exported.steps === raw.steps && ec.baseBg && ec.baseMeta &&
            ec.baseStepCount >= 0 && raw.steps.length >= ec.baseStepCount &&
            (ec.baseStepCount === 0 || raw.steps[ec.baseStepCount - 1]?.step_index === live.exportedBaseMax);
          if (aligned) {
            const nextBgState = raw.steps.length > ec.baseStepCount
              ? foldBgSteps(ec.baseBg, raw.steps, ec.baseStepCount, raw.steps.length) : ec.baseBg;
            const nowCached = Date.now();
            if ((Number.isFinite(ec.bg.nextExpiry) && nowCached >= ec.bg.nextExpiry) || !sameBgSteps(nextBgState.steps, ec.windowBgSteps)) {
              ec.bg = extractBackground(nextBgState.steps, rawId, nowCached);
            }
            const meta = raw.steps.length > ec.baseStepCount
              ? computeStepMeta(ec.baseMeta, raw.steps, ec.baseStepCount, raw.steps.length, 0) : ec.baseMeta;
            ec.windowBgSteps = nextBgState.steps;
            ec.meta = meta;
            ec.exportedHistory = exported.history;
            ec.branch = raw.branch || "";
            ec.inputKey = inputStamp(ec.exportedHistory, meta.lastExplicitInput);
            const nextCursor = captureTranscriptCursor(raw, Math.max(0, raw.steps.length - ec.baseStepCount),
              Math.max(MAX_ROLLING_WINDOW_BYTES, stepsWeightRange(raw.steps, ec.baseStepCount) + 64 * 1024));
            if (nextCursor) {
              ec.cursor = nextCursor;
              if (nextCursor.windowStartIndex === ec.baseStepCount) {
                ec.windowBaseBg = ec.baseBg;
                ec.windowBaseMeta = ec.baseMeta;
              } else {
                ec.windowBaseBg = foldBgSteps(null, raw.steps, 0, nextCursor.windowStartIndex);
                ec.windowBaseMeta = computeStepMeta(null, raw.steps, 0, nextCursor.windowStartIndex, 0);
              }
              ec.versionKey = nextCursor.target === version.target && nextCursor.fileMeta === version.fileMeta &&
                nextCursor.receiptVersion === version.receiptVersion && nextCursor.metaStable ? version.key : "";
            } else {
              ec.cursor = null;
              ec.versionKey = "";
            }
          } else {
            seedLiveExportCache(rawId, live, raw, exported, backgroundTasks(rawId, exported.steps), version);
            ec = live.listedExportCache;
          }
        }
      } else {
        ec = null;
      }
      if (ec && liveOverlay(pid) === live && !stopped && !archived.has(rawId)) {
        const nativeTranscript = transcriptOf(rawId, native || null);
        const transcript = withModeNotice(rawId, nativeTranscript);
        const parsed = await summarizeTranscriptAsync(rawId, transcript, { priority: readPriority });
        const stateEvidence = transcriptStateEvidence(nativeTranscript.steps);
        const state = running ? { status: "working" } : transcriptStateFromEvidence(stateEvidence, native, turnStateOpts(rawId, native, running, statesFailed, version.mtimeMs || 0));
        const status = resolvedSessionStatus(rawId, native, state, statesFailed, {
          maxStep: () => ec.meta.maxStep,
          settled: () => matchesSettledMeta(rawId, {
            history: ec.exportedHistory, branch: ec.branch, lastRelevant: ec.meta.lastRelevant, explicitInputCount: ec.meta.explicitInputCount,
            genericAfterBase: (baseMax) => ec.baseMeta && baseMax === live.exportedBaseMax ? ec.meta.genericCount - ec.baseMeta.genericCount : undefined,
          }),
          synthetic: true,
          cutKey: () => "",
          last: () => relevantStepEvidence(lastRelevantStep(nativeTranscript.steps)),
        });
        return {
          bg: ec.bg,
          history: transcript.history,
          sourceRevision: 0,
          inputKey: ec.inputKey,
          hasSteps: transcript.steps.length > 0,
          explicitInputCount: ec.meta.explicitInputCount,
          subHead: ec.meta.subHead,
          scheduledRun: ec.meta.scheduledRun,
          orcaWorker: ec.meta.orcaWorker,
          parsed, stateEvidence, state, status, synthetic: true,
          versionMtimeMs: version.mtimeMs || 0,
        };
      }
    }
  }
  const previousCut = version?.settled && cutNeedsCheck(projection?.cut, native) && cached?.version === version.key
    ? cached.raw?.deref() : undefined;
  const canPotentiallySeedInc = !stopped && !archived.has(rawId) && !!projection &&
    !projection.cut && !projection.retries && !projection.notices && !projection.mode && !settledTurn;
  // A recently written, unprotected export may not yet have a reusable list
  // projection (for example, after a retry). Retain it only for the paging lease.
  if (version && !hasLiveWork(pid) && !canPotentiallySeedInc && (running || !version.settled)) maybePinPaging(rawId, null, version);
  const raw = previousCut || await readTranscriptAsync(bDir, true, { cold: coldRead, priority: readPriority });
  const observedRevision = touchTranscriptRevision(version?.target);
  // Detect rewrites while full prefix verification is pending.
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
  const stateEvidence = transcriptStateEvidence(nativeTranscript.steps);
  let settledMatch, settledCalled = false;
  const getSettledMatch = () => {
    settledCalled = true;
    return settledMatch === undefined ? (settledMatch = matchesSettledTurn(rawId, exported)) : settledMatch;
  };
  const { state, status } = sessionTurnState(rawId, native, exported, nativeTranscript, running, statesFailed, raw, getSettledMatch, version?.mtimeMs || 0);
  settledTurn = settledTurns.get(rawId);
  const canSeedInc = !stopped && !archived.has(rawId) && !transcript.synthetic && !!projection &&
    !projection.cut && !projection.retries && !projection.notices && !projection.mode && !settledTurn &&
    transcript.steps === raw.steps;
  const incCursor = canSeedInc ? captureTranscriptCursor(raw, 32, 256 * 1024) : null;
  const parsed = await summarizeTranscriptAsync(rawId, transcript, {
    priority: readPriority,
    ...(incCursor ? { captureStateAt: incCursor.windowStartIndex } : {}),
  });
  const fields = {
    bg: backgroundTasks(rawId, exported.steps),
    sourceRevision: nativeTranscript.updateVersion || 0,
    inputKey: inputKey(rawId, exported),
    explicitInputCount: explicitInputs(exported.steps),
    hasSteps: transcript.steps.length > 0,
    subHead: isAgentIntroducedHead(raw.steps),
    scheduledRun: isScheduledHead(raw.steps[0]),
    orcaWorker: isOrcaWorkerHead(raw.steps),
    stateEvidence,
  };
  if (live && liveOverlay(pid) === live && version && !hasDiskMod && exported.steps === raw.steps) {
    seedLiveExportCache(rawId, live, raw, exported, fields.bg, version);
  }
  if (canSeedInc && sameListProjection(rememberListProjection(projection), diskProjection(rawId, pid)) && !settledTurns.get(rawId)) {
    seedListedIncState(rawId, raw, incCursor, parsed, fields.bg, exported, observedRevision);
  }
  if (!stopped && !archived.has(rawId) && verifiedTranscriptVersion(raw, version) &&
      sameListProjection(rememberListProjection(projection), diskProjection(rawId, pid)) && !transcript.synthetic && settledTurns.get(rawId) === settledTurn) {
    const last = lastRelevantStep(exported.steps);
    const settledStatus = settledTurn && !statesFailed && (state.status === "unknown" || running)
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
      ...fields,
      parsed: { toSeq: parsed.toSeq, lastText: parsed.lastText, usage: parsed.usage, compacted: parsed.compacted, plan: parsed.plan, turnError: parsed.turnError },
      maxStep: maxStepIndex(exported.steps),
      maxNumericStep,
      missingTail,
      tailKey: missingTail.length ? tailKey(exported, native) : "",
      nativeKey: nativeHistoryKey(native),
      last: relevantStepEvidence(lastRelevantStep(nativeTranscript.steps)),
      cutKey: nativeCutTranscriptKey(raw, maxNumericStep),
      completion: turnCompletionEvidence(exported.history, last),
      branch: exported.branch || "",
      settledChecked: settledCalled,
      settledTurn: settledTurn && new WeakRef(settledTurn), settledStatus,
      completionKey: settledTurn && turnCompletionKey(rawId),
    }, Math.max(MAX_LISTED_TRANSCRIPTS, cacheLimit));
  }
  if (!watchedRawIds.has(rawId) && (listedIncStates.has(rawId) || live?.listedExportCache || (version && listedTranscriptCache.get(rawId)?.version === version.key))) {
    releaseColdTranscriptCaches(bDir, HUGE_TRANSCRIPT_READ_BYTES);
  }
  return {
    ...fields, history: transcript.history, parsed, state, status,
    synthetic: nativeTranscript.synthetic, versionMtimeMs: version?.mtimeMs || 0,
  };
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
  for (const root of [policyRoot, memoryRoot, taskRulesRoot]) sweepOrphanPolicies(root, {
    activeIds,
    archivedIds,
    knownSessionIds,
    ...(options.policyOrphanGraceMs !== undefined ? { orphanGraceMs: options.policyOrphanGraceMs } : {}),
    ...(options.policyOrphanMaxAgeMs !== undefined ? { maxAgeMs: options.policyOrphanMaxAgeMs } : {}),
    log,
  });
}

const listedCutObservations = new Map();
const LIST_CUT_GRACE_MS = 20_000;

function observeListedNativeCut(rawId, pid, native, state, status, statesFailed) {
  if (stopped || archived.has(rawId) || rewinding.has(pid) || hasLiveWork(pid) || statesFailed ||
      native?.status !== "CASCADE_RUN_STATUS_IDLE" || nativeWorking(native) ||
      status !== "unknown" || state.reason !== "summary_behind") {
    listedCutObservations.delete(rawId);
    return;
  }
  let entry = listedCutObservations.get(rawId);
  if (!entry) {
    entry = { since: Date.now(), pending: false };
    listedCutObservations.set(rawId, entry);
  }
  if (Date.now() - entry.since < LIST_CUT_GRACE_MS || entry.pending || cutChecks.has(rawId)) return;
  const listed = listedTranscriptCache.get(rawId), checked = noCutChecks.get(rawId);
  if (listed && listed.version === transcriptVersion(brainDirOf(rawId), true)?.key &&
      checked?.key === nativeCutKeyWithState(listed.cutKey, native) &&
      checked.cut === nativeCuts.get(rawId) && (!checked.retryAt || Date.now() < checked.retryAt)) return;
  entry.pending = true;
  // Keep transcript reads and native RPCs off the list response path.
  void (async () => {
    try {
      const raw = await readTranscriptAsync(brainDirOf(rawId), true, { cold: true, priority: "low" });
      if (stopped || archived.has(rawId) || listedCutObservations.get(rawId) !== entry ||
          nativeHistoryKey(nativeStateOf(rawId)) !== nativeHistoryKey(native)) return;
      await maybeReconcileNativeCut(rawId, native, raw);
    } catch (error) {
      log("agy listed rewind history: " + error.message);
    } finally {
      entry.pending = false;
    }
  })();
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
      const db = summaryDb(rawId), next = db.point(rawId), nextKey = nativeHistoryKey(next);
      if (nextKey !== cur.lagNativeKey) {
        const nextStepCount = Number.isInteger(next?.step_count) ? next.step_count : undefined;
        const rewound = Number.isInteger(cur.summaryStepCount) && nextStepCount !== undefined && nextStepCount < cur.summaryStepCount;
        const stillBehindIdle = !rewound && !next?.killed && !nativeWorking(next) &&
          next?.status === "CASCADE_RUN_STATUS_IDLE" && nextStepCount !== undefined &&
          cur.lagMaxStep >= 0 && nextStepCount <= cur.lagMaxStep;
        cur.lagNativeKey = nextKey;
        if (!stillBehindIdle) {
          db.invalidate(rawId);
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
  observeListedNativeCut(rawId, pid, native, state, status, statesFailed);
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

async function advanceNavHighlightIndexAsync(rawId, opts = {}) {
  const initial = navHighlightIndexes.get(rawId);
  if (stopped || archived.has(rawId) || !initial || initial.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
  if (!initial.cursor) {
    if (initial.live) deleteNavHighlightIndex(rawId);
    return null;
  }
  return joinCoalescedFlight(navAdvanceFlights, rawId, opts.priority || "high", opts.signal, async (ctrl) => {
    const entry = navHighlightIndexes.get(rawId);
    if (stopped || archived.has(rawId) || !entry || !entry.cursor || entry.sentMsgVersion !== sentMsgVersionOf(rawId) || !rollingEligible(rawId)) return null;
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
    if (refreshQueueCacheDeps(rawId) || !stillValid()) return null;
    if (res.kind === "unchanged") {
      entry.cursor = res.cursor;
      entry.verified = res.verified;
      entry.revisionRecord = touchTranscriptRevision(res.cursor.target) || entry.revisionRecord;
      if (entry.live) {
        entry.live = undefined;
        entry.offset = undefined;
        entry.history = undefined;
        entry.modeNotice = undefined;
      }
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
    if (refreshQueueCacheDeps(rawId) || !stillValid()) return null;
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
      if (evExt.replacesPriorNarration && entry.baseAnswers.length > 0 &&
          entry.baseAnswers[entry.baseAnswers.length - 1]?.narration) {
        baseBytes -= itemWeight(entry.baseAnswers.pop());
      }
      for (const ev of evExt.events) entry.baseEvents.push(ev);
      for (const ans of evExt.answers) entry.baseAnswers.push(ans);
      for (const tid of evExt.relevantToolUseIds) entry.baseRelevantToolUseIds.add(tid);
      for (const [id, seq] of evExt.itemSeqById) entry.baseItemSeqById.set(id, seq);
      for (const [tid, rec] of evExt.toolUseById) entry.baseToolUseById.set(tid, rec);
      baseTurnAnswers = evExt.turnAnswers;
      baseBytes = Math.max(0, baseBytes + evExt.bytes);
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
      endState: mapped.endState ?? null,
      baseEvents: entry.baseEvents,
      baseAnswers: entry.baseAnswers,
      baseRelevantToolUseIds: entry.baseRelevantToolUseIds,
      baseItemSeqById: entry.baseItemSeqById,
      baseToolUseById: entry.baseToolUseById,
      baseTurnAnswers,
      baseBytes,
      windowEvents: winExt.events,
      windowAnswers: winExt.answers,
      windowRelevantToolUseIds: winExt.relevantToolUseIds,
      windowItemSeqById: winExt.itemSeqById,
      windowToolUseById: winExt.toolUseById,
      windowReplacesPriorNarration: winExt.replacesPriorNarration,
      endTurnAnswers: winExt.turnAnswers,
      windowBytes: winExt.bytes,
      windowBaseMeta: nextBaseMeta,
      meta,
      toSeq: Math.max(entry.toSeq, mapped.toSeq),
      branch: res.branch || "",
      revision: res.revision || "",
      compact: !!res.compact,
      exportedHistory: incExportedHistory(rawId, res.compact, res.branch, res.structural),
      sourceRevision: res.updateVersion || 0,
      bytes,
    };
    saveNavHighlightIndex(rawId, updated);
    return updated;
  });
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
      isUnspecifiedSummaryStatus(native?.status) && !work.quiet(rawId, version.mtimeMs || 0)) return null;
  // A native check can add duration without a new export.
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

// A cached tip needs the same transcript identity as a cached tail.
function coldTipHit(rawId, context) {
  if (!context) return;
  const cached = coldHistory.tip(rawId);
  touchTranscriptRevision(context.version.target, cached?.revision ?? listedTranscriptCache.get(rawId)?.revision);
  if (cached?.key === context.key && coldHistoryCanSkipNative(rawId, context.native, cached)) return cached;
}

function coldHistoryEvidence(rawId, initial, transcript) {
  if (!initial || stopped || archived.has(rawId)) return;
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
    const pid = toPersonaId(rawId);
    if (liveOverlay(pid) && !awaitingEcho(pid)) return withModeNotice(rawId, transcriptOf(rawId));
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
        errFlight.catch(() => {});
        const remaining = Math.max(0, nativeErrorWaitMs - (Date.now() - (errFlight._at || 0)));
        // A zero wait still requires evidence that the captured export is current.
        if (await waitBounded(errFlight, remaining) ||
            !verifiedTranscriptVersion(raw, transcriptVersion(bDir, true))) {
          if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
          native = nativeStateOf(rawId);
          raw = await readTranscriptAsync(bDir, true, readOpts());
          exported = exportedTranscriptOf(rawId, raw);
        }
      }
    }
    if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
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
  } else if (ver.size > cpIndex.byteLength && tailEntry?.cursor &&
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

async function mapCheckpointRangeAsync(rawId, ctx, bStart, bEnd, opts) {
  const { bDir, ver, cpIndex, rtState } = ctx;
  const blocks = cpIndex.blocks;
  const firstBlk = blocks[bStart];
  const lastBlk = blocks[bEnd];
  // Only a newest page can extend the final block through a validated append.
  const atTip = bEnd === blocks.length - 1;
  const stepEnd = atTip ? ctx.metaSource.meta.count : lastBlk.nextStepIndex;
  const byteEnd = atTip ? ver.size : lastBlk.nextByteOffset;
  const cached = getCachedTranscriptSteps(ver.target, cpIndex);
  // A rolling cursor may be ahead of the parsed snapshot. Its append starts
  // at the index's byte boundary, so keep the cached blocks and read just that suffix.
  const cachedEnd = !cached ? firstBlk.stepIndex : cached.length >= stepEnd ? stepEnd : cpIndex.stepCount;
  let sliceSteps = cached?.slice(firstBlk.stepIndex, cachedEnd);
  if (cachedEnd < stepEnd) {
    const byteStart = cached ? cpIndex.byteLength : firstBlk.byteOffset;
    const suffix = await readCheckpointSliceAsync(ver.target, byteStart, byteEnd, stepEnd - cachedEnd, opts);
    if (!suffix) {
      clearCheckpointIndexes(ver.target);
      return null;
    }
    sliceSteps = sliceSteps ? sliceSteps.concat(suffix) : suffix;
  }
  sliceSteps = applyHandoffIdentities(sliceSteps, cpIndex.branch || "", bDir, firstBlk.stepIndex);
  const isSteeredInput = steeredInputFor(rawId);
  const mapped = await stepsToItemsAsync(sliceSteps, {
    brainDir: bDir,
    full: opts.full === true,
    includeMedia: true,
    deferExternalSize: opts.full !== true,
    clientMsgIdFor: clientMsgIdFor(rawId),
    ...(isSteeredInput ? { isSteeredInput } : {}),
    ...(opts.targetItemId ? { targetItemId: opts.targetItemId } : {}),
    ...(opts.mediaItemId ? { mediaItemId: opts.mediaItemId } : {}),
    stepOffset: firstBlk.stepIndex,
    resumeState: firstBlk.mapState,
    resumeItems: [],
    skipCache: true,
    turnEnded: atTip && rtState.turnEnded,
    signal: opts.signal,
    priority: opts.priority,
  });
  if (opts.mediaItemId) return mapped.media || null;
  if (!opts.targetItemId) {
    const items = bStart > 0
      ? mapped.items.filter((it) => !(it.kind === "turn_duration" && it.seq < firstBlk.minStepSeq))
      : mapped.items.slice();
    if (lastBlk.closedPendingReply && !atTip &&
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
  const newest = !hasBefore && !hasThrough && !hasAfter;
  if (newest && !(params.turns > 0 || params.limit > 0)) return null;
  const ctx = resolveValidCheckpointContext(rawId, tailEntry);
  if (!ctx) return null;
  const { bDir, ver, cpIndex, tailComplete, history, toSeq } = ctx;
  const fullCacheKey = `${bDir}|0|1|${history}|m${sentMsgVersionOf(rawId)}`;
  if (!newest && hasCachedTranscript(ver.target) && hasCachedItems(fullCacheKey)) return null;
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

  const beforeSeq = params.before_seq;
  if (hasBefore && !tailComplete && beforeSeq > cpIndex.maxSeq) return null;
  const bEnd = newest ? blocks.length - 1 : findLastBlockBeforeSeq(blocks, beforeSeq);
  if (bEnd < 0) {
    if (cpIndex.minSeq > 0 && beforeSeq <= cpIndex.minSeq) return { items: [], has_more: false, history, to_seq: 0 };
    return null;
  }
  if (hasBefore && !tailComplete && (bEnd === blocks.length - 1 || blocks[bEnd].hasUnclosedTailReply)) return null;

  // The tip contributes a whole block. A before cursor may cut anywhere in
  // its block, so only count complete blocks strictly before it.
  const turns = params.turns > 0;
  const want = turns ? Math.min(Math.max(1, Math.floor(params.turns)), 10) : Infinity;
  const maxItems = turns
    ? (params.limit > 0 ? Math.min(Math.max(1, Math.floor(params.limit)), 2000) : 2000)
    : (params.limit > 0 ? Math.min(params.limit, 500) : 80);
  let bStart = bEnd;
  let itemCount = newest ? blocks[bEnd].itemCount : 0;
  let prompts = newest ? blocks[bEnd].pagePromptCount : 0;
  while (bStart > 0 && itemCount < maxItems && prompts < want) {
    const block = blocks[--bStart];
    itemCount += block.itemCount;
    prompts += block.pagePromptCount;
  }
  const sliceItems = await mapCheckpointRangeAsync(rawId, ctx, bStart, bEnd, { full: false, signal, priority });
  if (!sliceItems) return null;
  const hasEarlier = cpIndex.minSeq > 0 && cpIndex.minSeq < blocks[bStart].minStepSeq;
  const out = page(sliceItems, params, { history, toSeq });
  if (bStart > 0 && hasEarlier) out.has_more = true;
  if (out.items.length) out.items = await hydrateExternalSizesAsync(out.items);
  return out;
}

async function tryCheckpointItemAsync(rawId, itemId, priority, signal, mediaOnly = false) {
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
  if (!mediaOnly && hasCachedTranscript(ver.target) && hasCachedItems(fullCacheKey)) return null;
  const blocks = cpIndex.blocks;
  let lo = 0, hi = blocks.length - 1, foundBlk = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (targetSeq < blocks[mid].minStepSeq) hi = mid - 1;
    else if (targetSeq > blocks[mid].maxStepSeq) lo = mid + 1;
    else { foundBlk = mid; break; }
  }
  if (foundBlk < 0) return null;
  if (!ctx.tailComplete && (foundBlk === blocks.length - 1 || (!mediaOnly && blocks[foundBlk].hasUnclosedTailReply))) return null;
  return mapCheckpointRangeAsync(rawId, ctx, foundBlk, foundBlk, mediaOnly
    ? { mediaItemId: itemId, signal, priority }
    : { full: true, targetItemId: itemId, signal, priority });
}

// A live turn owns an immutable, already projected base. Only the ACP
// steps following it can change before control returns to the export.
async function liveTailPage(rawId, params, signal, priority) {
  if (params.user_inputs || params.strict_read || params.before_seq > 0 || params.through_seq > 0 || params.after_seq != null) return null;
  const pid = toPersonaId(rawId);
  const live = liveOverlay(pid);
  const entry = rollingTails.get(rawId);
  if (!live || awaitingEcho(pid) || entry.live.deref() !== live || entry.sentMsgVersion !== sentMsgVersionOf(rawId)) return null;
  const transcript = withModeNotice(rawId, transcriptOf(rawId));
  const offset = transcript.immutablePrefix;
  if (entry.history !== transcript.history || entry.offset !== offset) return null;
  const mapped = await stepsToItemsAsync(transcript.steps.slice(offset), {
    ...mapTranscriptItemsOpts(rawId, transcript),
    stepOffset: offset,
    immutablePrefix: 0,
    resumeState: entry.windowBaseState,
    resumeItems: entry.items,
    signal, priority,
  });
  const out = coldTailPage({ ...entry, tail: mapped.items, toSeq: mapped.toSeq }, params);
  if (!out) return null;
  if (out.items.length) out.items = await hydrateExternalSizesAsync(out.items);
  if (entry.windowBaseState.maxSeq < mapped.toSeq) out.committed_to_seq = entry.windowBaseState.maxSeq;
  return out;
}

async function liveNavCompactAsync(rawId, params, signal, priority, closed) {
  if (params?.strict_read) return null;
  const pid = toPersonaId(rawId);
  const live = liveOverlay(pid);
  if (!live || awaitingEcho(pid)) return null;
  const pendingQueue = queueChecks.get(rawId);
  if (pendingQueue) {
    promoteWorkCtrl(pendingQueue.ctrl, normalizePriority(priority));
    await awaitWithAbort(pendingQueue, signal);
    if (signal?.aborted) throw abortErr(signal);
    if (liveOverlay(pid) !== live || awaitingEcho(pid)) return null;
  }
  const transcript = withModeNotice(rawId, transcriptOf(rawId));
  if (transcript.live !== live) return null;
  const offset = transcript.immutablePrefix;
  if (offset === 0) {
    const mapped = await stepsToItemsAsync(transcript.steps, {
      ...mapTranscriptItemsOpts(rawId, transcript),
      captureStateAt: undefined,
      skipCache: true,
      signal,
      priority,
    });
    if (signal?.aborted) throw abortErr(signal);
    return projectCompactNavItems(mapped.items, params, transcript.history, mapped.toSeq, closed || archived.has(rawId));
  }
  const entry = navHighlightIndexes.get(rawId);
  const sentVer = sentMsgVersionOf(rawId);
  const curMode = modeNotices.get(rawId) || null;
  if (!entry || entry.live?.deref() !== live || entry.sentMsgVersion !== sentVer ||
      entry.history !== transcript.history || entry.offset !== offset || entry.modeNotice !== curMode ||
      !entry.windowBaseState) {
    return null;
  }
  const mapped = await stepsToItemsAsync(transcript.steps.slice(offset), {
    ...mapTranscriptItemsOpts(rawId, transcript),
    captureStateAt: undefined,
    stepOffset: offset,
    immutablePrefix: 0,
    resumeState: entry.windowBaseState,
    resumeItems: [],
    signal,
    priority,
  });
  if (signal?.aborted) throw abortErr(signal);
  if (navHighlightIndexes.get(rawId) === entry) {
    navHighlightIndexes.delete(rawId);
    navHighlightIndexes.set(rawId, entry);
  }
  const liveExt = extractNavItems(mapped.items, entry.baseRelevantToolUseIds, entry.baseTurnAnswers);
  return buildCompactNavResponse({
    baseEvents: entry.baseEvents,
    baseAnswers: entry.baseAnswers,
    baseItemSeqById: entry.baseItemSeqById,
    baseToolUseById: entry.baseToolUseById,
    windowEvents: liveExt.events,
    windowAnswers: liveExt.answers,
    windowItemSeqById: liveExt.itemSeqById,
    windowToolUseById: liveExt.toolUseById,
    windowReplacesPriorNarration: liveExt.replacesPriorNarration,
    toSeq: Math.max(entry.baseToSeq ?? 0, mapped.toSeq),
  }, params, transcript.history, closed || archived.has(rawId));
}

function loadItemsSnapshot(rawId, { full = false, includeMedia = true, cold, signal, priority = "normal" } = {}) {
  const key = [rawId, Number(full), Number(includeMedia)].join(":");
  return joinCoalescedFlight(itemsFlights, key, priority, signal, async (ctrl) => {
    const transcript = await prepareTranscript(rawId, {
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
    });
    const pendingQueue = queueChecks.get(rawId);
    if (pendingQueue) {
      promoteWorkCtrl(pendingQueue.ctrl, ctrl.prio);
      await awaitWithAbort(pendingQueue, ctrl.signal);
      if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
    }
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
      const seeded = seedRollingTail(rawId, source.raw, incCursor, mapped, source.exported, revRec);
      seedNavHighlightIndex(rawId, source.raw, incCursor, mapped, source.exported, revRec, seeded);
      if (wantCheckpoints && Array.isArray(mapped.checkpoints) && mapped.checkpoints.length >= 2) {
        const meta = seeded?.meta || computeStepMeta(null, source.raw.steps, 0, source.raw.steps.length, 0);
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
      ? stepsMaxSeq(transcript.steps, transcript.immutablePrefix) : undefined;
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
    if (!watchedRawIds.has(rawId) && (rollingTails.get(rawId)?.cursor || evidence)) {
      releaseColdTranscriptCaches(brainDirOf(rawId), HUGE_TRANSCRIPT_READ_BYTES);
    }
    return result;
  });
}

const appendPollStamps=new Map,appendPollStats={checks:0,skips:0};function appendOverlayActive(rawId,pid){return!(!liveTurnOf(pid)&&!unexportedTurns.has(rawId)&&!forkSeeds.has(rawId)&&!nativeCuts.has(rawId)&&!nativeTails.has(rawId)&&!modeNotices.has(rawId)&&!promptNoticesFor(rawId)&&!promptRetriesFor(rawId)&&!staleWorkingAt.has(rawId)&&!activeTurns.has(pid)&&!queuedTurns.has(pid)&&!promptTurns.has(pid)&&!autonomousTurns.has(pid)&&!rewinding.has(pid)&&!forking.has(pid)&&!cancelling.has(rawId))}function appendPollStamp(rawId,pid){const native=nativeStateOf(rawId);if(appendOverlayActive(rawId,pid)||nativeWorking(native))return null;let fileVersion;try{fileVersion=transcriptVersion(brainDirOf(rawId),!0)?.key??"missing"}catch{return null}return`${fileVersion}|${nativeHistoryKey(native)}|${turnCompletionKey(rawId)}|f${summaryReadFailure.count}|m${sentMsgVersionOf(rawId)}|r${appendRetries.has(pid)?1:0}d${dirtyLiveSeqs.get(pid)?.size??0}`}function rememberAppendPollStamp(rawId){const stamp=appendPollStamp(rawId,toPersonaId(rawId));stamp?appendPollStamps.set(rawId,stamp):appendPollStamps.delete(rawId)}function pollStampSkip(rawId,pid,o){if(!o?.poll)return!1;appendPollStats.checks++;if(hasPendingHandoffs(rawId))return!1;const s=appendPollStamp(rawId,pid);return!!(s&&appendPollStamps.get(rawId)===s&&(appendPollStats.skips++,1))}function syncTranscriptAppend(rawId,options2,snapshot){refreshQueueCacheDeps(rawId);if(pollStampSkip(rawId,toPersonaId(rawId),options2))return;const result=syncTranscriptAppendEval(rawId,snapshot);return rememberAppendPollStamp(rawId),result}function renderedSeqMap(steps){const out=new Map;for(let i=0;i<steps.length;i++){const step=steps[i];out.set((step?.native_step_index??step?.step_index??i)+1,(step?.step_index??i)+1)}return out}function minAppendSeq(s){if(s.rewritten)return Math.max(1,s.toSeq);let min=Math.min(s.toSeq,s.prevSeq+1);!s.rewritten&&s.prevCommitted!==void 0&&(s.committedToSeq===void 0||s.committedToSeq>s.prevCommitted)&&(min=Math.min(min,s.prevCommitted+1));for(const seq of s.dirty)seq<min&&(min=seq);for(const seq of s.handoff)seq<min&&(min=seq);return Math.max(1,min)}function sameStepRefs(a,b){if(a.length!==b.length)return!1;for(let i=0;i<a.length;i++)if(a[i]!==b[i])return!1;return!0}function syncAppendNeed(pid,transcript){const{steps,history,synthetic,turnEnded,active}=transcript,cachedBaseSeq=synthetic&&transcript.live&&transcript.baseSteps===transcript.live.base?.steps&&transcript.immutablePrefix===transcript.live.base.steps.length&&Number.isInteger(transcript.live.baseMaxSeq)?transcript.live.baseMaxSeq:void 0,rawCommitted=synthetic&&Number.isInteger(transcript.immutablePrefix)?cachedBaseSeq!==void 0?cachedBaseSeq:stepsMaxSeq(steps,transcript.immutablePrefix):void 0,toSeq=cachedBaseSeq!==void 0?Math.max(cachedBaseSeq,stepsMaxSeq(steps,steps.length,transcript.immutablePrefix)):stepsMaxSeq(steps),prevSeq=lastPushedSeq.get(pid)??0,sourceRevision=synthetic?lastPushedRevision.get(pid)??0:transcript.updateVersion||0,committedToSeq=rawCommitted!==void 0&&rawCommitted<toSeq?rawCommitted:void 0,prevCommitted=lastPushedCommitted.get(pid),committedChanged=prevCommitted!==committedToSeq;const prevVersion=lastPushedRevision.get(pid)??sourceRevision,historyChanged=lastPushedHistory.has(pid)&&lastPushedHistory.get(pid)!==history,sourceAdvanced=!synthetic&&sourceRevision>prevVersion,rawId=toAgyId(pid),projHandoff=projectionHandoffs.get(rawId),mediaHandoff=mediaProjectionHandoffs.get(rawId),handoffNative=projHandoff?.size&&mediaHandoff?.size?new Set([...projHandoff,...mediaHandoff]):projHandoff?.size?projHandoff:mediaHandoff?.size?mediaHandoff:new Set,handoff=new Set;let seqMap,seqLookups=0;const seqOf=seq=>{if(seqMap)return seqMap.get(seq);if(++seqLookups<=4){for(let i=steps.length-1;i>=0;i--){const step=steps[i];if((step?.native_step_index??step?.step_index??i)+1===seq)return(step?.step_index??i)+1}return}return(seqMap=renderedSeqMap(steps)).get(seq)};let missingHandoff=!1,missingUpdate=!1;for(const seq of handoffNative){const rendered=seqOf(seq);rendered===void 0?missingHandoff=!0:handoff.add(rendered)}const dirty=new Set(handoff);if(synthetic)for(const seq of dirtyLiveSeqs.get(pid)||[]){const rendered=seqOf(seq);rendered===void 0?missingUpdate=!0:dirty.add(rendered)}else if(sourceAdvanced)for(const[seq,version]of Object.entries(transcript.updates||{}))if(version>prevVersion){const rendered=seqOf(Number(seq));rendered===void 0?missingUpdate=!0:dirty.add(rendered)}const meta=metaDirtySeqs.get(pid);if(meta){for(const seq of meta.seqs){const rendered=seqOf(seq);rendered===void 0?missingUpdate=!0:dirty.add(rendered)}if(meta.from!==void 0)for(const[seq,rendered]of seqMap||(seqMap=renderedSeqMap(steps)))seq>=meta.from&&dirty.add(rendered)}const revised=sourceAdvanced||handoffNative.size>0,hasDirty=dirty.size>0,blocked=!synthetic&&(sourceRevision<prevVersion||(!historyChanged&&toSeq<prevSeq&&!missingUpdate)),rewritten=!blocked&&(historyChanged||missingHandoff||missingUpdate||sourceAdvanced&&transcript.updates===void 0),turnEndKey=`${history}|${toSeq}`,prevTurnEnd=lastPushedTurnEnd.get(pid),maybeTurnEnd=!!(turnEnded&&toSeq>=prevSeq&&prevTurnEnd?.key!==turnEndKey);return{pid,history,synthetic,sourceRevision,revised,turnEnded,active,toSeq,prevSeq,rewritten,handoff,dirty,turnEndKey,prevTurnEnd,need:!blocked&&(rewritten||revised||toSeq>prevSeq||hasDirty||maybeTurnEnd||committedChanged),committedToSeq,prevCommitted,committedChanged}}async function hydrateMatchingItemsAsync(allItems,pred){const idx=[],subset=[];for(let i=0;i<allItems.length;i++){const it=allItems[i];pred(it)&&externalOutputMetaOf(it)&&(idx.push(i),subset.push(it))}if(!subset.length)return allItems;const hydrated=await hydrateExternalSizesAsync(subset);if(hydrated===subset)return allItems;const out=allItems.slice();for(let j=0;j<idx.length;j++)out[idx[j]]=hydrated[j];return out}function syncAppendEmit(rawId,s,allItems,getItems,preHydrated=!1){const{pid,history,synthetic,sourceRevision,revised,turnEnded,active,toSeq,prevSeq,rewritten:reset,handoff,dirty,turnEndKey,prevTurnEnd,committedToSeq,prevCommitted,committedChanged}=s,settledCommitted=prevCommitted!==void 0&&(committedToSeq===void 0||committedToSeq>prevCommitted),lazy=allItems===null,items=()=>allItems??(allItems=getItems?getItems():[]),turnEndItem=!reset&&turnEnded?items().findLast(it=>it.kind==="turn_duration"):void 0,needTurnEnd=!!(turnEndItem&&turnEndItem.id!==prevTurnEnd?.id),rewritten=reset||handoff.size>0&&!items().some(it=>it.kind!=="turn_duration"&&handoff.has(it.seq)),tipReset=rewritten,retry=appendRetries.has(pid),hydrate=list=>preHydrated?list:hydrateExternalSizesSync(list),tipItems=()=>hydrate(items().filter(it=>it.seq===toSeq)),deltaItems=tipReset?[]:hydrate(items().filter(it=>it.seq>prevSeq||!!dirty?.has(it.seq)||needTurnEnd&&it.id===turnEndItem.id||settledCommitted&&it.seq>prevCommitted));if(!rewritten&&!revised&&!committedChanged&&toSeq<=prevSeq&&deltaItems.length===0)return dirtyLiveSeqs.delete(pid),synthetic||lastPushedRevision.set(pid,sourceRevision),turnEndItem&&lastPushedTurnEnd.set(pid,{id:turnEndItem.id,key:turnEndKey}),!!active||unexportedTurns.has(rawId);const update2=!tipReset&&deltaItems.some(it=>it.seq<=prevSeq||!!dirty?.has(it.seq)||needTurnEnd&&it.id===turnEndItem.id||settledCommitted&&it.seq>prevCommitted);if(!rt.append(pid,{items:deltaItems,fromSeq:tipReset?toSeq:prevSeq,toSeq,history,...committedToSeq!==void 0?{committedToSeq}:{},...tipReset?{reset:!0}:{},...update2?{update:!0}:{}})){appendRetries.add(pid),markDirtySeq(pid,toSeq);const tip=lazy&&!getItems?[]:tipItems();if(!rewritten&&!revised||!tip.length||!rt.append(pid,{items:tip,fromSeq:prevSeq,toSeq,history,...committedToSeq!==void 0?{committedToSeq}:{},update:!0}))return!!active||unexportedTurns.has(rawId)}else if(retry){const tip=tipItems();if(tip.length&&!rt.append(pid,{items:tip,fromSeq:prevSeq,toSeq,history,...committedToSeq!==void 0?{committedToSeq}:{},update:!0}))return appendRetries.add(pid),markDirtySeq(pid,toSeq),!!active||unexportedTurns.has(rawId)}return dirtyLiveSeqs.delete(pid),metaDirtySeqs.delete(pid),appendRetries.delete(pid),synthetic||lastPushedRevision.set(pid,sourceRevision),lastPushedSeq.set(pid,toSeq),lastPushedHistory.set(pid,history),committedToSeq!==void 0?lastPushedCommitted.set(pid,committedToSeq):lastPushedCommitted.delete(pid),turnEndItem?lastPushedTurnEnd.set(pid,{id:turnEndItem.id,key:turnEndKey}):tipReset&&turnEnded?lastPushedTurnEnd.set(pid,{id:"",key:turnEndKey}):!turnEnded&&(rewritten||toSeq>prevSeq)&&lastPushedTurnEnd.delete(pid),projectionHandoffs.delete(rawId),mediaProjectionHandoffs.delete(rawId),(rewritten||revised||toSeq>prevSeq||needTurnEnd||committedChanged)&&rt.sessionsChanged(synthetic&&!rewritten&&!needTurnEnd&&!committedChanged?liveListPushMs:void 0),!0}function syncTranscriptAppendEval(rawId,snapshot){const pid=toPersonaId(rawId),liveTurn=liveOverlay(pid);if(liveTurn){const snap=liveTurn._lastSyncSnap,proj=projections.get(rawId);if(snap&&snap.base===liveTurn.base&&snap.modeNotice===modeNotices.get(rawId)&&snap.proj===proj&&proj?.synthetic===!0&&proj.token===snap.projToken&&snap.sentMsgVersion===sentMsgVersionOf(rawId)&&snap.promptNotice===promptNotices.get(rawId)&&snap.promptRetry===promptRetries.get(rawId)&&sameStepRefs(snap.priorPending,liveTurn.priorPending)&&sameStepRefs(snap.liveSteps,liveTurn.liveSteps)){if(lastPushedSeq.get(pid)===snap.toSeq&&lastPushedHistory.get(pid)===snap.history&&lastPushedCommitted.get(pid)===snap.committedToSeq&&!dirtyLiveSeqs.get(pid)?.size&&!metaDirtySeqs.has(pid)&&!appendRetries.has(pid)&&!hasPendingHandoffs(rawId))return!0;if(!watchedPolls.has(pid)&&snap.unwatched&&appendRetries.has(pid)&&dirtyLiveSeqs.get(pid)?.has(snap.toSeq))return!0}}const transcript=withModeNotice(rawId,transcriptOf(rawId,void 0,snapshot?.exported,snapshot?.raw)),s=syncAppendNeed(pid,transcript),unwatched=!watchedPolls.has(pid);liveTurn&&transcript.live===liveTurn&&(liveTurn._lastSyncSnap={base:liveTurn.base,priorPending:liveTurn.priorPending.slice(),liveSteps:liveTurn.liveSteps.slice(),modeNotice:modeNotices.get(rawId),proj:projections.get(rawId),projToken:projections.get(rawId)?.token,sentMsgVersion:sentMsgVersionOf(rawId),promptNotice:promptNotices.get(rawId),promptRetry:promptRetries.get(rawId),toSeq:s.toSeq,history:s.history,committedToSeq:s.committedToSeq,unwatched});if(!s.need)return!!s.active||unexportedTurns.has(rawId);if(!s.rewritten&&s.toSeq<s.prevSeq)return!!s.active||unexportedTurns.has(rawId);if(unwatched)return rt.append(pid,{items:[],fromSeq:s.toSeq,toSeq:s.toSeq,history:s.history,...s.committedToSeq!==void 0?{committedToSeq:s.committedToSeq}:{}}),appendRetries.add(pid),markDirtySeq(pid,s.toSeq),!!s.active||unexportedTurns.has(rawId);const minSeq=minAppendSeq(s),liveTail=transcript.live?rollingTails.get(rawId):null,canLiveTail=!!(liveTail&&liveTail.live?.deref()===transcript.live&&liveTail.windowBaseState&&liveTail.sentMsgVersion===sentMsgVersionOf(rawId)&&liveTail.history===transcript.history&&liveTail.offset===transcript.immutablePrefix&&(liveTail.complete||(s.rewritten?!appendRetries.has(pid)||s.toSeq>liveTail.prefixMaxSeq:s.prevSeq>=liveTail.prefixMaxSeq)&&[...s.dirty].every(seq=>seq>liveTail.prefixMaxSeq)&&[...s.handoff].every(seq=>seq>liveTail.prefixMaxSeq)&&(!s.turnEnded||!liveTail.windowBaseState.pendingReply||liveTail.windowBaseState.pendingReply.seq>liveTail.prefixMaxSeq)));if(!canLiveTail&&(!s.rewritten||appendRetries.has(pid))&&transcript.steps.length>512&&isHugeTranscript(rawId))return scheduleSyncAppendAsync(rawId,liveTurn),!!s.active||unexportedTurns.has(rawId);const mapItems=()=>canLiveTail?stepsToItems(transcript.steps.slice(liveTail.offset),{...mapTranscriptItemsOpts(rawId,transcript,{full:!1,includeMedia:!0}),stepOffset:liveTail.offset,immutablePrefix:0,resumeState:liveTail.windowBaseState,resumeItems:minSeq>liveTail.windowBaseState.maxSeq&&!s.turnEnded?[]:liveTail.items}).items:stepsToItems(transcript.steps,mapTranscriptItemsOpts(rawId,transcript,{full:!1,includeMedia:!0,minSeq})).items;return syncAppendEmit(rawId,s,s.rewritten&&!appendRetries.has(pid)?null:mapItems(),mapItems)}function rollingAppendNeed(rawId,pid,tailEntry,rtState){const history=projectedHistory(rawId,tailEntry.exportedHistory,[],!1),toSeq=tailEntry.toSeq,prevSeq=lastPushedSeq.get(pid)??0,sourceRevision=tailEntry.sourceRevision||0,prevVersion=lastPushedRevision.get(pid)??sourceRevision,historyChanged=lastPushedHistory.has(pid)&&lastPushedHistory.get(pid)!==history,sourceAdvanced=sourceRevision>prevVersion,prevCommitted=lastPushedCommitted.get(pid),committedChanged=prevCommitted!==void 0,dirty=new Set;let dirtyInWindow=!(committedChanged&&!tailEntry.complete&&prevCommitted<tailEntry.prefixMaxSeq),missingUpdate=!1;if(sourceAdvanced)for(const[seq,ver]of Object.entries(tailEntry.updates||{}))if(ver>prevVersion){const n=Number(seq);!tailEntry.complete&&n<=tailEntry.prefixMaxSeq&&(dirtyInWindow=!1),dirty.add(n)}const meta=metaDirtySeqs.get(pid);if(meta){const tailSeqs=new Set(tailEntry.items.map(it=>it.seq));for(const seq of meta.seqs){if(tailSeqs.has(seq))dirty.add(seq);else if(!tailEntry.complete&&seq<=tailEntry.prefixMaxSeq)dirtyInWindow=!1;else missingUpdate=!0}if(meta.from!==void 0)for(const it of tailEntry.items)it.seq>=meta.from&&dirty.add(it.seq)}const hasDirty=dirty.size>0,blocked=sourceRevision<prevVersion||(!historyChanged&&toSeq<prevSeq&&!missingUpdate),rewritten=!blocked&&(historyChanged||missingUpdate||sourceAdvanced&&tailEntry.updates===void 0),canCover=dirtyInWindow&&(rewritten?!appendRetries.has(pid)||tailEntry.complete||toSeq>tailEntry.prefixMaxSeq:tailEntry.complete||prevSeq>=tailEntry.prefixMaxSeq),turnEndKey=`${history}|${toSeq}`,prevTurnEnd=lastPushedTurnEnd.get(pid),maybeTurnEnd=!!(rtState.turnEnded&&toSeq>=prevSeq&&prevTurnEnd?.key!==turnEndKey),need=!blocked&&(rewritten||sourceAdvanced||toSeq>prevSeq||hasDirty||maybeTurnEnd||committedChanged);return{canCover,s:{pid,history,synthetic:!1,sourceRevision,revised:sourceAdvanced,turnEnded:rtState.turnEnded,active:rtState.running,toSeq,prevSeq,rewritten,handoff:new Set,dirty,turnEndKey,prevTurnEnd,need,committedToSeq:void 0,prevCommitted,committedChanged}}}async function syncTranscriptAppendAsync(rawId,options2){const pid=toPersonaId(rawId);refreshQueueCacheDeps(rawId);if(pollStampSkip(rawId,pid,options2))return!1;let transcript,rawTranscript,exportedTranscript;if(liveOverlay(pid))transcript=withModeNotice(rawId,transcriptOf(rawId));else{if(rollingEligible(rawId,pid)&&rollingTails.has(rawId)&&!(hasPendingHandoffs(rawId))){const tailEntry=await advanceRollingTailAsync(rawId,{priority:"normal"});if(stopped||archived.has(rawId)||liveOverlay(pid)||unexportedTurns.has(rawId))return!1;if(tailEntry&&rollingEligible(rawId,pid)&&!(hasPendingHandoffs(rawId))){const native=nativeStateOf(rawId);if(rollingTailCanSkipNative(rawId,native,tailEntry)){const rtState=rollingTailTurnEnded(rawId,native,tailEntry);if(rtState){const r1=rollingAppendNeed(rawId,pid,tailEntry,rtState);if(r1.canCover){const s1=r1.s;let res;if(!s1.need)res=!!s1.active||unexportedTurns.has(rawId);else if(s1.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s1,null,()=>tailEntry.items);else{const histBefore=lastPushedHistory.get(pid),rollingStillCurrent=()=>!stopped&&!archived.has(rawId)&&rollingEligible(rawId,pid)&&!(hasPendingHandoffs(rawId))&&tailEntry.sentMsgVersion===sentMsgVersionOf(rawId)&&(rollingTails.has(rawId)?rollingTails.get(rawId)===tailEntry:transcriptVersion(brainDirOf(rawId),!0)?.fileMeta===tailEntry.cursor.fileMeta),withTurnEnd=rtState.turnEnded&&(!tailEntry.prefixMaxSeq||!tailEntry.pendingReply||tailEntry.pendingReply.seq>tailEntry.prefixMaxSeq)?finishTurnDuration({items:tailEntry.items,toSeq:s1.toSeq},tailEntry.pendingReply,!0,tailEntry.meta.count).items:tailEntry.items;let hydrated=await hydrateMatchingItemsAsync(withTurnEnd,it=>it.seq>s1.prevSeq||s1.dirty.has(it.seq)||it.seq===s1.toSeq||(s1.prevCommitted!==void 0&&it.seq>s1.prevCommitted));if(!rollingStillCurrent())return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==s1.history)return!1;let r2=rollingAppendNeed(rawId,pid,tailEntry,rtState);if(!r2.canCover)return!1;let s2=r2.s;if(!s2.rewritten&&s2.toSeq<s2.prevSeq)return!1;if(!s2.need)res=!!s2.active||unexportedTurns.has(rawId);else if(s2.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s2,null,()=>hydrated);else{const expanded=s2.prevSeq<s1.prevSeq||[...s2.dirty].some(seq=>!s1.dirty.has(seq));if(expanded){const coveredPrevSeq=Math.min(s1.prevSeq,s2.prevSeq),coveredDirty=new Set([...s1.dirty,...s2.dirty]);hydrated=await hydrateMatchingItemsAsync(hydrated,it=>it.seq>s2.prevSeq||s2.dirty.has(it.seq)||it.seq===s2.toSeq||(s2.prevCommitted!==void 0&&it.seq>s2.prevCommitted));if(!rollingStillCurrent())return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==s1.history)return!1;if(r2=rollingAppendNeed(rawId,pid,tailEntry,rtState),!r2.canCover)return!1;if(s2=r2.s,!s2.rewritten&&s2.toSeq<s2.prevSeq)return!1;if(s2.need&&(!s2.rewritten||appendRetries.has(pid))&&(s2.prevSeq<coveredPrevSeq||[...s2.dirty].some(seq=>!coveredDirty.has(seq))))return!1}res=s2.need?s2.rewritten&&!appendRetries.has(pid)?syncAppendEmit(rawId,s2,null,()=>hydrated):syncAppendEmit(rawId,s2,hydrated,void 0,!0):!!s2.active||unexportedTurns.has(rawId)}}return rememberAppendPollStamp(rawId),res}}}}}rawTranscript=await readTranscriptAsync(brainDirOf(rawId),!0);if(stopped||archived.has(rawId))return!1;exportedTranscript=exportedTranscriptOf(rawId,rawTranscript);if(queueChecks.has(rawId)&&watchedRawIds.has(rawId)){const pq=queueChecks.get(rawId);promoteWorkCtrl(pq.ctrl,1),await pq;if(stopped||archived.has(rawId)||liveOverlay(pid)||unexportedTurns.has(rawId))return!1}transcript=withModeNotice(rawId,transcriptOf(rawId,void 0,exportedTranscript,rawTranscript))}const s=syncAppendNeed(pid,transcript);let res;if(!s.need)res=!!s.active||unexportedTurns.has(rawId);else if(!watchedPolls.has(pid))rt.append(pid,{items:[],fromSeq:s.toSeq,toSeq:s.toSeq,history:s.history,...s.committedToSeq!==void 0?{committedToSeq:s.committedToSeq}:{}}),appendRetries.add(pid),markDirtySeq(pid,s.toSeq),res=!!s.active||unexportedTurns.has(rawId);else if(s.rewritten&&!appendRetries.has(pid)){const minSeq=minAppendSeq(s);res=syncAppendEmit(rawId,s,null,()=>stepsToItems(transcript.steps,mapTranscriptItemsOpts(rawId,transcript,{full:!1,includeMedia:!0,minSeq})).items)}else{const canSeed=!!rawTranscript&&!transcript.synthetic&&transcript.steps===rawTranscript.steps&&rollingEligible(rawId,pid),incCursor=canSeed?captureTranscriptCursor(rawTranscript,32,256*1024):null,minSeq=canSeed?0:minAppendSeq(s),mapped=await(minSeq?stepsToItemsAsync(transcript.steps,mapTranscriptItemsOpts(rawId,transcript,{full:!1,includeMedia:!0,minSeq})):mapTranscriptItemsAsync(rawId,transcript,{full:!1,includeMedia:!0,...incCursor?{captureStateAt:incCursor.windowStartIndex}:{},...canSeed?{captureEndState:!0}:{}}));if(stopped||archived.has(rawId)||!transcript.synthetic&&(liveOverlay(pid)||unexportedTurns.has(rawId)))return!1;canSeed&&rollingEligible(rawId,pid)&&(() => { const revRec = incCursor ? touchTranscriptRevision(incCursor.target) : void 0; const seeded = seedRollingTail(rawId,rawTranscript,incCursor,mapped,exportedTranscript,revRec); seedNavHighlightIndex(rawId,rawTranscript,incCursor,mapped,exportedTranscript,revRec,seeded); })();const s2=syncAppendNeed(pid,transcript);if(!s2.rewritten&&s2.toSeq<s2.prevSeq)return!1;if(minSeq&&s2.need&&(!s2.rewritten||appendRetries.has(pid))&&minAppendSeq(s2)<minSeq)return!1;if(!s2.need)res=!!s2.active||unexportedTurns.has(rawId);else if(s2.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s2,null,()=>mapped.items);else{const histBefore=lastPushedHistory.get(pid);let hydrated=await hydrateMatchingItemsAsync(mapped.items,it=>it.seq>s2.prevSeq||s2.dirty.has(it.seq)||it.seq===s2.toSeq||(s2.prevCommitted!==void 0&&it.seq>s2.prevCommitted));if(stopped||archived.has(rawId)||!transcript.synthetic&&(liveOverlay(pid)||unexportedTurns.has(rawId)))return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==transcript.history)return!1;let s3=syncAppendNeed(pid,transcript);if(!s3.rewritten&&s3.toSeq<s3.prevSeq)return!1;if(minSeq&&s3.need&&(!s3.rewritten||appendRetries.has(pid))&&minAppendSeq(s3)<minSeq)return!1;if(!s3.need)res=!!s3.active||unexportedTurns.has(rawId);else if(s3.rewritten&&!appendRetries.has(pid))res=syncAppendEmit(rawId,s3,null,()=>hydrated);else{const expanded=s3.prevSeq<s2.prevSeq||[...s3.dirty].some(seq=>!s2.dirty.has(seq));if(expanded){const coveredPrevSeq=Math.min(s2.prevSeq,s3.prevSeq),coveredDirty=new Set([...s2.dirty,...s3.dirty]);hydrated=await hydrateMatchingItemsAsync(hydrated,it=>it.seq>s3.prevSeq||s3.dirty.has(it.seq)||it.seq===s3.toSeq||(s3.prevCommitted!==void 0&&it.seq>s3.prevCommitted));if(stopped||archived.has(rawId)||!transcript.synthetic&&(liveOverlay(pid)||unexportedTurns.has(rawId)))return!1;if(lastPushedHistory.get(pid)!==histBefore&&lastPushedHistory.get(pid)!==transcript.history)return!1;if(s3=syncAppendNeed(pid,transcript),!s3.rewritten&&s3.toSeq<s3.prevSeq)return!1;if(minSeq&&s3.need&&(!s3.rewritten||appendRetries.has(pid))&&minAppendSeq(s3)<minSeq)return!1;if(s3.need&&(!s3.rewritten||appendRetries.has(pid))&&(s3.prevSeq<coveredPrevSeq||[...s3.dirty].some(seq=>!coveredDirty.has(seq))))return!1}res=s3.need?s3.rewritten&&!appendRetries.has(pid)?syncAppendEmit(rawId,s3,null,()=>hydrated):syncAppendEmit(rawId,s3,hydrated,void 0,!0):!!s3.active||unexportedTurns.has(rawId)}}}return rememberAppendPollStamp(rawId),res}function clearWatchedPoll(pid){const entry=watchedPolls.get(pid);entry&&(entry.stopped=!0,clearWatch(entry.timer),watchedPolls.delete(pid))}function bumpWatchedPoll(pid){const entry=watchedPolls.get(pid);!entry||entry.stopped||(entry.running?entry.bumped=!0:entry.delay<=watchPollMs||(entry.delay=watchPollMs,clearWatch(entry.timer),entry.timer=scheduleWatch(entry.tick,entry.delay)))}function watchChanged(pid,watching,options2){const rawId=ownedId(pid);brainCandidateCache.delete(rawId);if(watching?!watchedRawIds.has(rawId)&&(watchedRawIds.add(rawId),protectBrainDir(brainDirOf(rawId),!0)):(watchedRawIds.delete(rawId)&&protectBrainDir(brainDirOf(rawId),!1),mediaProjectionHandoffs.delete(rawId),clearPagingBrain(brainDirOf(rawId))),watching&&liveTurnOf(pid)?.live?.syncWatch(),clearWatchedPoll(pid),!watching||options2?.transcript)return;appendPollStamps.delete(rawId);const entry={timer:void 0,delay:watchPollMs,stopped:!1,running:!1,bumped:!1,tick:void 0};entry.tick=async()=>{if(entry.stopped||stopped||watchedPolls.get(pid)!==entry||entry.running)return;entry.running=!0,entry.bumped=!1;let active=!1;try{active=hasLiveWork(pid)?!1:!!await syncTranscriptAppendAsync(rawId,{poll:!0})}finally{entry.running=!1}!entry.stopped&&!stopped&&watchedPolls.get(pid)===entry&&(entry.delay=active||entry.bumped?watchPollMs:Math.min(watchIdleMaxMs,entry.delay*2),entry.timer=scheduleWatch(entry.tick,entry.delay))},entry.timer=scheduleWatch(entry.tick,entry.delay),watchedPolls.set(pid,entry)}function parseValidMs(v){if(typeof v!="string")return 0;const s=v.trim();if(!s||/^000[01]-/.test(s))return 0;const t=Date.parse(s);return Number.isFinite(t)&&t>0?t:0}const brainCandidateCache=new Map;let lastFullBrainReconcileAt=0;const BRAIN_CANDIDATE_COLD_AGE_MS=options.brainColdAgeMs??24*60*60*1e3,BRAIN_CANDIDATE_RECONCILE_MS=options.brainReconcileMs??6e4;async function listSessions({forIdle=false}={}){let saved;reportSharedPool();const{convs,cwdByConv}=readCacheMetadata(),states=readConversationStatesChecked(),statesFailed=summaryReadFailure.count>0,sumStat=statPresence(join(agyDir,"conversation_summaries.db")),brainRoot=join(agyDir,"brain"),seenIds=new Set([...Object.keys(convs),...states.keys(),...createdAt.keys()]);let dbNames;const getDbNames=()=>dbNames===void 0?dbNames=readConversationDbNames():dbNames;for(const name of fileVersions.list(brainRoot,names=>names?.filter(name=>CONVERSATION_ID.test(name))||[]))seenIds.add(name);const now=Date.now(),listCutoffMs=now-listDays*24*60*60*1e3,fullReconcile=!lastFullBrainReconcileAt||now-lastFullBrainReconcileAt>=BRAIN_CANDIDATE_RECONCILE_MS,candidates=[],recentSince=now-20*6e4;let recentActivity=!1,nativeBusy=!1;for(const rawId of seenIds){if(!CONVERSATION_ID.test(rawId)||(restorePersonaSession(rawId),archived.has(rawId)))continue;const meta=convs[rawId],summary=meta?.summary,rawNative=states.get(rawId),native=withoutStaleWorking(rawId,rawNative),pid=toPersonaId(rawId),nativeRunning=nativeWorking(native),running=hasLiveWork(pid)||nativeRunning;if(meta?.is_internal&&!summary&&!personaSessions.has(rawId)&&!rt.touched(pid)&&!rt.kept(pid)&&!running)continue;const summaryMtime=parseValidMs(summary?.UpdatedAt||meta?.last_modified_time),nativeMtime=parseValidMs(native?.last_modified_time),nativeSteps=Number.isInteger(native?.step_count)?native.step_count:-1,cachedCand=brainCandidateCache.get(rawId),cachedRefMs=cachedCand?Math.max(summaryMtime,nativeMtime,cachedCand.transcriptMtime,createdAt.get(rawId)||0):0,canReuseCand=!fullReconcile&&!!cachedCand&&!running&&!watchedRawIds.has(rawId)&&!rt.touched(pid)&&!rt.kept(pid)&&!activeTurns.has(pid)&&!autonomousTurns.has(pid)&&!unexportedTurns.has(rawId)&&!settledTurns.has(rawId)&&cachedCand.nativeMtime===nativeMtime&&cachedCand.nativeSteps===nativeSteps&&cachedCand.summaryMtime===summaryMtime&&(cachedRefMs>0&&now-cachedRefMs>=BRAIN_CANDIDATE_COLD_AGE_MS||!cachedCand.hasTranscript&&cachedCand.dirMtime>0&&now-cachedCand.dirMtime>=BRAIN_CANDIDATE_COLD_AGE_MS);let hasTranscript=!1,hasTranscriptContent=!1,transcriptMtime=0,dirMtime=0;if(canReuseCand)hasTranscript=cachedCand.hasTranscript,hasTranscriptContent=cachedCand.hasTranscriptContent,transcriptMtime=cachedCand.transcriptMtime,dirMtime=cachedCand.dirMtime||0;else{const logs=join(brainDirOf(rawId),".system_generated","logs");for(const f of["transcript_full.jsonl","transcript.jsonl"])try{const st=statSync(join(logs,f),{bigint:!0});hasTranscript=!0,hasTranscriptContent=st.size>0n,transcriptMtime=Number(st.mtimeMs);break}catch{}if(!hasTranscript)try{dirMtime=Number(statSync(brainDirOf(rawId),{bigint:!0}).mtimeMs)}catch{}brainCandidateCache.set(rawId,{hasTranscript,hasTranscriptContent,transcriptMtime,dirMtime,nativeMtime,nativeSteps,summaryMtime})}const unreadable=unreadableSessions.has(rawId)?checkUnreadable(rawId,states,statesFailed,getDbNames()):null,fallbackMs=Math.max(summaryMtime,transcriptMtime,dirMtime),unsendable=!!unreadable||!running&&!states.has(rawId)&&localDbAbsent(rawId,states,statesFailed,!0,!1,sumStat,getDbNames(),fallbackMs);if(!hasTranscriptContent&&!running&&unsendable&&!queuedTurns.has(pid))continue;let mtimeMs=Math.max(summaryMtime,nativeMtime,transcriptMtime);const cwd=sessionCwds.get(rawId)||workspacePathOf(native,workspacePathOf(summary,cwdByConv[rawId]||home,skipPolicyDir),skipPolicyDir);if(basename(cwd).startsWith("persona-check-")&&!existsSync(cwd))continue;nativeBusy||=nativeRunning,recentActivity||=nativeRunning||mtimeMs>=recentSince;if(!hasTranscript&&!running&&!createdAt.has(rawId)&&!rt.touched(pid)&&!queuedTurns.has(pid))continue;const effMtimeMs=mtimeMs||createdAt.get(rawId)||now;if(effMtimeMs<listCutoffMs&&!running&&!queuedTurns.has(pid)&&!rt.touched(pid)&&!rt.kept(pid)&&!personaSessions.has(rawId)&&!assistants.has(pid)&&!isAssistantDir(cwd,home,baseEnv)){cwd&&sessionCwds.set(rawId,cwd);continue}const lineage=nativeLineage(rawId,native,cwd,meta),nativeSub=isNativeSubagent(rawId,native,meta,void 0,cwd,lineage);nativeSub&&assistants.delete(pid);if(nativeConversation(rawId,cwd)&&!rt.touched(pid)&&!rt.kept(pid)&&!hasLiveWork(pid)&&!native?.title&&(lineage?lineage.printMode:summaryDb(rawId).printMode(rawId,native?.last_modified_time)))continue;mtimeMs||=createdAt.get(rawId)||now,cwd&&sessionCwds.set(rawId,cwd),nativeSub||isAssistantDir(cwd,home,baseEnv)&&assistants.add(pid),candidates.push({rawId,pid,meta,summary,native,lineage,cwd,mtimeMs,running,hasTranscript,unsendable})}for(const id of brainCandidateCache.keys())seenIds.has(id)&&!archived.has(id)||brainCandidateCache.delete(id);fullReconcile&&(lastFullBrainReconcileAt=now),recentActivity&&rt.hubConnected&&!usageWindowsFresh()&&refreshUsageWindows({allowSpawn:!nativeBusy&&!turnsBusy(),allowCli:!0});const chosen=rt.recent(candidates,{days:listDays,max:maxSessions+candidates.filter(c=>assistants.has(c.pid)&&!rt.kept(c.pid)).length,pinned:c=>c.running||queuedTurns.has(c.pid)||assistants.has(c.pid)||!c.hasTranscript&&personaSessions.has(c.rawId),id:c=>c.pid,updatedAt:c=>c.mtimeMs}),unknown=new Map,rows=new Array(chosen.length);for(let idx=chosen.length-1;idx>=0;idx--){const{rawId,pid,meta,summary,native,lineage,cwd,mtimeMs,running,hasTranscript,unsendable}=chosen[idx],{history,sourceRevision,inputKey:listedInputKey,explicitInputCount,hasSteps,subHead,scheduledRun,orcaWorker,parsed,stateEvidence,state,status:resolvedStatus,synthetic:listedSynthetic,bg,versionMtimeMs}=await readListedTranscript(rawId,pid,native,running,chosen.length,statesFailed),effectiveMtimeMs=Math.max(mtimeMs,versionMtimeMs||0),cand=brainCandidateCache.get(rawId);noteKnownSubagents(rawId,bg);cand&&(versionMtimeMs>0&&(!cand.hasTranscript||cand.transcriptMtime!==versionMtimeMs)?(cand.hasTranscript=!0,cand.hasTranscriptContent=hasSteps,cand.transcriptMtime=versionMtimeMs):!versionMtimeMs&&cand.hasTranscript&&(cand.hasTranscript=!1,cand.hasTranscriptContent=!1,cand.transcriptMtime=0));if(!hasSteps&&!running&&unsendable&&!queuedTurns.has(pid))continue;personaSessions.get(rawId)?.awaiting_first_message&&(hasSteps||native?.step_count>0)&&(deferredStarts.delete(rawId),persistPersonaSession(rawId,{awaiting_first_message:!1})),lastPushedSeq.has(pid)||lastPushedSeq.set(pid,parsed.toSeq),lastPushedHistory.has(pid)||lastPushedHistory.set(pid,history),lastPushedRevision.has(pid)||lastPushedRevision.set(pid,sourceRevision);let status=resolvedStatus;!lastPushedTurnEnd.has(pid)&&status==="done"&&!listedSynthetic&&lastPushedTurnEnd.set(pid,{id:"",key:`${history}|${parsed.toSeq}`});const personaIdentity=personaSessions.get(rawId),zeroStepNative=!hasSteps&&!statesFailed&&!native?.step_count&&(!native||isUnspecifiedSummaryStatus(native.status)||native.status==="CASCADE_RUN_STATUS_IDLE");!running&&(completedTurns.has(pid)?!hasTranscript&&(status="done"):createdAt.has(rawId)&&(personaIdentity?personaIdentity.awaiting_first_message&&zeroStepNative:!hasTranscript||zeroStepNative)&&(status="idle"));const held=reconcileSummaryBehind(rawId,pid,native,state,stateEvidence,status,statesFailed,parsed,running||watchedRawIds.has(rawId)||idx<maxSummaryLagEntries);status=held.status;const effectiveContextTokens=held.contextTokens;
    // Listing may reuse a recent CLI inventory. A planned switch must
    // consult the native CLI again, even if a preceding list looked quiet.
    if (status === "unknown" && !statesFailed && !listedSynthetic && !running &&
        state.reason === "summary_behind" && stateEvidence?.last?.completed && !stateEvidence.last.failed &&
        conversationDir(rawId) === agyDir && placeholder(native)) {
      saved ??= savedInventory(forIdle)
      if (savedReply(rawId, (await saved)?.get(rawId), versionMtimeMs, stateEvidence.last.index)) status = "done"
    }
    if(status==="unknown"){const reason=statesFailed?"read_failed":state.reason;unknown.set(reason,(unknown.get(reason)||0)+1),!statesFailed&&reason==="summary_not_idle"&&native?.status&&noteUnrecognizedSummaryStatus(native.status)}const given=sessionTitles.get(rawId)||native?.title||summary?.Title,prompted=!given&&previewTitle(summary?.Preview),title=given||prompted||(cwd?basename(cwd):displayName),modeInfo=sessionModes.get(rawId),foreground=activeTurns.get(pid)?.turn,failure=promptFailures.get(rawId);if(failure&&!foreground?.yielded&&failure.input!==listedInputKey){isSameFailedTurnInput(rawId,failure)?failure.input=listedInputKey:promptFailures.delete(rawId)}const usage=parsed.usage,activeModel=sessionModels.get(rawId),recordedWindow=!activeModel||!usage?.model||activeModel.toLowerCase()===usage.model.toLowerCase()?usage?.contextWindow:0,acp=acpOf(rawId)??pooledAcp(rawId),reportedWindow=acp?.loadedSessions.get(rawId)?.contextWindow||sessionWindows.get(rawId),effectiveMeta=options.remoteAgent===!0||recordedWindow>0||!(reportedWindow>0||effectiveContextTokens>0)?void 0:summaryDb(rawId).contextMeta(rawId),contextWindow=recordedWindow||resolveEffectiveContextWindow(reportedWindow,effectiveMeta,activeModel,usage?.model),parentRaw0=personaSessions.has(rawId)?"":nativeParentId(rawId,native,lineage),subagent=isNativeSubagent(rawId,native,meta,subHead,cwd,lineage),agentIntro=isAgentIntro(rawId,native,meta,subHead,cwd,lineage)||orcaWorker,parentRaw=subagent?parentRaw0:"",rootRaw=subagent&&lineage?.rootId&&lineage.rootId.toLowerCase()!==rawId.toLowerCase()&&lineage.rootId.toLowerCase()!==parentRaw.toLowerCase()?lineage.rootId:"";subagent&&assistants.delete(pid);const row={session_id:pid,starting:deferredStarts.has(rawId)||void 0,...personaSessions.has(rawId)?{started_by_persona:!0}:{},...nativeConversation(rawId,cwd)?{agy_native:!0}:{},
      agy_acp_active:hasLiveWork(pid)||!!(acp?.proc&&acp.isSessionLoaded(rawId)),title,...manualTitles.has(rawId)?{title_manual:!0,title_source:"manual"}:prompted?{title_source:"prompt"}:{},cwd:cwd||home,status,compaction:foreground?.compaction,updated_at:new Date(effectiveMtimeMs).toISOString(),rev:Math.max(1,parsed.toSeq),last_text:hasTranscript||hasSteps?parsed.lastText:snippet(summary?.Preview||""),model:activeModel||usage?.model||void 0,launcher:launcherName,agent_label:displayName,...parsed.plan?{plan:parsed.plan}:{},...sessionBackground(rawId,bg,native,status),...effectiveContextTokens>0?{context_tokens:effectiveContextTokens}:{},...contextWindow>0?{context_window:contextWindow}:{},...usage?.outputTokens>0?{output_tokens:usage.outputTokens}:{},...agentIntro?{agent_introduced:!0}:{},...orcaWorker||subagent?{is_subagent:!0,...parentRaw?{parent_session_id:toPersonaId(parentRaw)}:{},...rootRaw?{root_session_id:toPersonaId(rootRaw)}:{}}:{},...foreground?.yielded?failure?.fields:!running&&(parsed.turnError||promptFailures.get(rawId)?.fields)};cwd&&(row.space_id=cwd,row.space_name=basename(cwd));const effMode=effectiveModeOf(rawId),observedMode=modeInfo?.mode;effMode&&effMode!=="default"&&(row.permission_mode=effMode),observedMode&&(row.observed_mode=observedMode),modeInfo?.effort&&(row.effort=modeInfo.effort);const pendingModel=pendingModels.get(rawId);pendingModel&&(row.pending_model=pendingModel);const caps=sessionCapabilitiesOf(rawId,!subagent&&isAssistant(rawId,void 0,cwd));unsendable?(row.capabilities={...caps||{},read:!0,send:!1},row.read_only_reason="session_unreadable"):caps&&(row.capabilities=caps);!unsendable&&!subagent&&!isGuestSession(rawId)&&!isInboxSession(rawId)&&(row.capabilities={...row.capabilities,model_queue:!0});
    // An old receipt cannot match a later claim, even in the same session.
    const restartHash = personaSessions.get(rawId)?.restart_input_hash;
    if (!options.remoteAgent && !running && !unsendable && row.capabilities &&
        typeof restartHash === "string" && /^[a-f0-9]{64}$/.test(restartHash)) {
      row.capabilities = { ...row.capabilities, restart_input_hash: restartHash };
    }
    if (!options.remoteAgent && acp?.proc && acp.ready && !acp.recycling && acp.isSessionLoaded(rawId) &&
        !hasLiveWork(pid) && !queueHead(pid) && !nativeCuts.has(rawId) &&
        (status === "idle" || status === "done") && !permissionAsks.get(rawId)?.size && !pendingModels.waiting(rawId) &&
        !unsendable && !subagent && !isGuestSession(rawId) && !isInboxSession(rawId) &&
        !isAssistant(rawId, void 0, cwd) && isPersonaManaged(rawId, native)) {
      row.capabilities.idle_compact_if_full = true;
    } else if (status === "working" && runtimeId !== RUNTIME && !options.remoteAgent && !statesFailed &&
        native?.status === "CASCADE_RUN_STATUS_RUNNING" && !native.killed && !queuedInputs.unavailable(rawId) &&
        !hasLiveWork(pid) && !queueHead(pid) && !nativeCuts.has(rawId) && !permissionAsks.get(rawId)?.size && !pendingModels.waiting(rawId) &&
        !unsendable && !subagent && !isGuestSession(rawId) && !isInboxSession(rawId) &&
        !isAssistant(rawId, void 0, cwd) && !isPersonaManaged(rawId, native)) {
      row.capabilities.independent_turn = true;
    }
    if (queueChecks.has(rawId)) await queueChecks.get(rawId);
    const queued = queuedTurns.get(pid);
    if (queued?.length) {
      row.queued = queued.map(entry => entry.queueText);
      const review = reviewIndexes(queued);
      if (review.length) row.queued_unconfirmed = review;
    }
    if (queuedInputs.unavailable(rawId)) {
      row.turn_error = queueNotice("unavailable");
      row.turn_error_kind = "user";
      row.turn_error_after_work = false;
    }
    // A later explicit input takes precedence over every kind of launch.
    // Only the two facts leave the companion, never the header or its arguments.
    const inputStep = native?.last_user_input_step_index;
    if (inputStep > 0 || explicitInputCount > (subHead ? 0 : 1)) row.runtime_followup = true;
    // The Node can restore launch ownership after this list. The manager
    // checks that independently before accepting this scheduler hint.
    else if (inputStep === -1 && (native.scheduledRun || (scheduledRun && explicitInputCount === 1))) row.scheduled_run = true;
    rows[idx] = row;
  }
  const outRows=rows.filter(Boolean);for(const row of outRows){const rawId=toAgyId(row.session_id);if(personaSessions.has(rawId))continue;const parentRaw=knownSubagentParents.get(rawId.toLowerCase())||"";if(!parentRaw||parentRaw.toLowerCase()===rawId.toLowerCase())continue;row.agent_introduced=!0,row.is_subagent=!0,row.parent_session_id||=toPersonaId(parentRaw),assistants.delete(row.session_id);if((isAssistantDir(row.cwd,home,baseEnv)||isAssistantParent(parentRaw))&&row.read_only_reason!=="session_unreadable"){const caps=sessionCapabilitiesOf(rawId,!1);caps?row.capabilities=caps:delete row.capabilities}}const kept=new Set(outRows.map(r=>toAgyId(r.session_id)));for(const id of[...listSummaryBySession.keys()])kept.has(id)||deleteListSummary(id);for(const id of[...summaryLagCache.keys()])kept.has(id)||clearSummaryLag(id);for(const id of listedCutObservations.keys())kept.has(id)||listedCutObservations.delete(id);return reportUnknown(unknown),outRows}
// A full history has thousands of conversations and many pages. The first page's scan serves the rest of its walk;
// scanning again for each page kept the companion busy for half a minute. The node walks without a cursor: it lowers
// `until` to the last row it has. A window that ends before the scan began holds nothing newer than the scan.
let historyWalk;
async function listHistory(params) {
  const walk = historyWalk && (params.cursor || Date.parse(params.until) < historyWalk.at) ? historyWalk : await scanHistory();
  const page = rt.history(walk.rows, params, walk);
  historyWalk = page.next_cursor && walk;
  setTimeout(() => { if (historyWalk === walk) historyWalk = null; }, 3e4).unref();
  return page;
}
// History includes archived sessions. An incomplete disk scan falls back to memory.
async function scanHistory() {
  const at = Date.now();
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
    if (statesFailed || profileSummaryFailures.size) complete = false;
    const stateOf = (rawId) => (states instanceof Map ? states.get(rawId) : states?.[rawId]);
    let brainIds;
    try {
      brainIds = new Set(scanBrainIds(join(agyDir, "brain")));
    } catch (err) {
      log(`persona: list agy history brain scan: ${err.message}`);
      complete = false;
    }
    const ids = [...new Set([
      ...Object.keys(convs || {}),
      ...(states instanceof Map ? states.keys() : Object.keys(states || {})),
      ...createdAt.keys(),
      ...brainIds || [],
    ])].filter((rawId) => CONVERSATION_ID.test(rawId));
    // Most ids are only metadata: without a brain directory there is no transcript to stat.
    let seen = 0;
    for (const rawId of ids) {
      if (++seen % 100 === 0) {
        await new Promise(setImmediate); // other requests run meanwhile
        if (stopped) throw new Error("Antigravity runtime stopped");
      }
      restorePersonaSession(rawId);const meta=convs?.[rawId],summary=meta?.summary,native=stateOf(rawId),pid=toPersonaId(rawId),running=hasLiveWork(pid)||nativeWorking(withoutStaleWorking(rawId,native));
      if(meta?.is_internal&&!summary&&!personaSessions.has(rawId)&&!rt.touched(pid)&&!rt.kept(pid)&&!running)continue;
      const logsDir=join(agyDir,"brain",rawId,".system_generated","logs"),activeMs=brainIds?.has(rawId)===!1?0:Math.max(fileMtimeMs(join(logsDir,"transcript_full.jsonl")),fileMtimeMs(join(logsDir,"transcript.jsonl"))),ms=Math.max(parseValidMs(summary?.UpdatedAt||meta?.last_modified_time),parseValidMs(native?.last_modified_time),historyMs(createdAt.get(rawId)),activeMs,fileMtimeMs(join(conversationDir(rawId),"conversations",`${rawId}.db`))),cwd=sessionCwds.get(rawId)||workspacePathOf(native,workspacePathOf(summary,cwdByConv?.[rawId]||home,skipPolicyDir),skipPolicyDir)||home;
      if(basename(cwd).startsWith("persona-check-")&&!existsSync(cwd))continue;
      const lineage=nativeLineage(rawId,native,cwd,meta),asstDir=isAssistantDir(cwd,home,baseEnv);
      isNativeSubagent(rawId,native,meta,void 0,cwd,lineage)&&assistants.delete(pid);
      if(!statesFailed&&native&&!native.title&&nativeConversation(rawId,cwd)&&!rt.touched(pid)&&!rt.kept(pid)&&!hasLiveWork(pid)&&(lineage?lineage.printMode:summaryDb(rawId).printMode(rawId,native.last_modified_time)))continue;
      const title=sessionTitles.get(rawId)||native?.title||summary?.Title||previewTitle(summary?.Preview)||(cwd?basename(cwd):displayName);
      let agentIntro=isAgentIntro(rawId,native,meta,void 0,cwd,lineage);
      !agentIntro&&!personaSessions.has(rawId)&&asstDir&&!native?.title&&!summary?.Title&&hasAgentIntroTranscriptHead(rawId)&&(agentIntro=!0);
      const subagent=!personaSessions.has(rawId)&&agentIntro,parentRaw=subagent?nativeParentId(rawId,native,lineage):"",rootRaw=subagent&&lineage?.rootId&&lineage.rootId.toLowerCase()!==rawId.toLowerCase()&&lineage.rootId.toLowerCase()!==parentRaw.toLowerCase()?lineage.rootId:"",isAssistant=!subagent&&(assistants.has(pid)||asstDir);
      put(pid,{session_id:pid,title,...manualTitles.has(rawId)?{title_manual:!0,title_source:"manual"}:{},cwd,status:"offline",...(ms>0?{updated_at:new Date(ms).toISOString()}:{}),...(activeMs>0?{active_at:new Date(activeMs).toISOString()}:{}),rev:Math.round(ms)||0,space_id:cwd,space_name:basename(cwd||home),...(archived.has(rawId)?{archived:!0}:{}),...(isAssistant?{assistant:!0}:{}),...(agentIntro?{agent_introduced:!0}:{}),...(subagent?{is_subagent:!0,...(parentRaw?{parent_session_id:toPersonaId(parentRaw)}:{}),...(rootRaw?{root_session_id:toPersonaId(rootRaw)}:{})}:{}),_ms:ms});
    }
  } catch (err) {
    log(`persona: list agy history sessions: ${err.message}`);
    complete = false;
  }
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
      ...(manualTitles.has(rawId) ? { title_manual: true, title_source: "manual" } : {}),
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
  return { rows: [...rowsById.values()].map(({ _ms, ...row }) => row), complete, at };
}
let unknownReport="",unknownOtherKey="",unknownBehindCount=0,unknownBehindAt=0;const unknownReportThrottleMs=boundedOption(options.unknownReportThrottleMs,6e4,36e5),seenUnknownSummaryStatuses=new Set,SUMMARY_STATUS_TOKEN_RE=/^(?:[A-Z][A-Z0-9_]{1,63}|\d{1,6})$/;function noteUnrecognizedSummaryStatus(raw){const token=SUMMARY_STATUS_TOKEN_RE.test(String(raw))?String(raw):"<other>";seenUnknownSummaryStatuses.has(token)||seenUnknownSummaryStatuses.size>=32||(seenUnknownSummaryStatuses.add(token),log(`agy unrecognized summary status: ${token}`))}function reportUnknown(unknown){const entries=[...unknown].sort(([a],[b])=>a.localeCompare(b)),report=entries.map(([reason,count])=>`${reason} ${count}`).join(", ");if(report===unknownReport)return;const behind=unknown.get("summary_behind")||0,otherKey=entries.filter(([reason])=>reason!=="summary_behind").map(([reason,count])=>`${reason} ${count}`).join(", "),now=Date.now();if(otherKey===unknownOtherKey&&behind>0&&unknownBehindCount>0&&unknownReportThrottleMs>0&&Math.abs(behind-unknownBehindCount)<Math.max(4,Math.ceil(unknownBehindCount*.5))&&now-unknownBehindAt<unknownReportThrottleMs)return;log(`agy unknown status: ${report||"none"}`),unknownReport=report,unknownOtherKey=otherKey,unknownBehindCount=behind,unknownBehindAt=behind>0?now:0}function ownedId(sessionId){const id=typeof sessionId=="string"?sessionId.trim():"",rawId=toAgyId(id);if(!id.startsWith(prefix)||!CONVERSATION_ID.test(rawId))throw new RpcError("Antigravity session not found","not_found");return restorePersonaSession(rawId),rawId}function statPresence(p){try{return statSync(p),1}catch(e){return e?.code==="ENOENT"||e?.code==="ENOTDIR"?0:-1}}let convDbCache;function readConversationDbNames(){const dir=join(agyDir,"conversations");let key,settled=!1;try{const s=statSync(dir,{bigint:!0});key=`${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}:${s.ctimeNs}`,settled=Number((s.mtimeNs>s.ctimeNs?s.mtimeNs:s.ctimeNs)/1000000n)<=Date.now()-1e3}catch(e){return convDbCache=void 0,e?.code==="ENOENT"||e?.code==="ENOTDIR"?new Set:null}if(convDbCache?.key===key)return convDbCache.names;let list;try{list=readdirSync(dir)}catch(e){return convDbCache=void 0,e?.code==="ENOENT"||e?.code==="ENOTDIR"?new Set:null}const names=new Set(list);return convDbCache=settled?{key,names}:void 0,names}function dbFileSig(rawId){try{const s=statSync(join(conversationDir(rawId),"conversations",`${rawId}.db`),{bigint:!0});return`${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}`}catch{return""}}function unreadableStateOf(rawId,states,statesFailed,msg){const native=!statesFailed?states?.get(rawId):void 0;return{db:dbFileSig(rawId),sum:statesFailed?null:native?nativeHistoryKey(native):"",msg:msg||`Failed to read session ${rawId}`}}function checkUnreadable(rawId,states,statesFailed,dbNames){const prev=unreadableSessions.get(rawId);if(!prev)return null;if(!(prev.db===""&&dbNames instanceof Set&&!dbNames.has(`${rawId}.db`))){const curDb=dbFileSig(rawId);if(curDb&&curDb!==prev.db)return unreadableSessions.delete(rawId),null}if(!statesFailed){const rawNative=states?.get(rawId),curSum=rawNative?nativeHistoryKey(rawNative):"";if(prev.sum===null)prev.sum=curSum;else if(curSum&&curSum!==prev.sum)return unreadableSessions.delete(rawId),null}return prev}function localDbAbsent(rawId,states,statesFailed,requireSummaryFile,allowActiveTurn=!1,sumStat,dbNames,fallbackMs=0){const pid=toPersonaId(rawId);if((allowActiveTurn?autonomousTurns.has(pid):hasLiveWork(pid))||deferredStarts.has(rawId))return!1;const w=acpOf(rawId);if(w?.proc&&w.isSessionLoaded(rawId))return!1;const c=createdAt.get(rawId)||fallbackMs;if(c&&Date.now()-c<missingDbGraceMs)return!1;const profile = profileChannelOf(rawId);if(profile ? profileSummaryFailures.has(profile)||!profileDirs.has(profile) : statesFailed)return!1;if(profile){sumStat=undefined;dbNames=undefined}const sStat=sumStat!==void 0?sumStat:statPresence(join(conversationDir(rawId),"conversation_summaries.db"));return sStat<0||requireSummaryFile&&sStat!==1||states.has(rawId)?!1:dbNames!==void 0?dbNames?!dbNames.has(`${rawId}.db`):!1:statPresence(join(conversationDir(rawId),"conversations",`${rawId}.db`))===0}function hasCacheConversation(rawId){try{const d=JSON.parse(readFileSync(join(conversationDir(rawId),"cache","conversation_metadata.json"),"utf8"));if(!d||typeof d!="object"||Array.isArray(d))return!0;const c=d.conversations;return c===void 0?!1:!c||typeof c!="object"||Array.isArray(c)||Object.prototype.hasOwnProperty.call(c,rawId)}catch(e){return e?.code!=="ENOENT"&&e?.code!=="ENOTDIR"}}function conversationExists(rawId){const pid=toPersonaId(rawId);if(hasLiveWork(pid)||createdAt.has(rawId)||unexportedTurns.has(rawId)||settledTurns.has(rawId)||rt.touched(pid)||statPresence(brainDirOf(rawId))!==0||statPresence(join(conversationDir(rawId),"conversations",`${rawId}.db`))!==0||statPresence(join(agyDir,"conversation_summaries.db"))<0)return!0;const states=readConversationStates();return summaryReadFailure.count>0||states.has(rawId)||hasCacheConversation(rawId)}async function items(params, ctx = {}) {
  if (ctx?.signal?.aborted) throw abortErr(ctx.signal);
  const rawId = ownedId(params.session_id);
  if (!conversationExists(rawId)) throw new RpcError("Antigravity session not found", "not_found");
  refreshQueueCacheDeps(rawId);
  const closed = archived.has(rawId);
  const priority = itemsPriority(params, ctx);
  if (params?.user_inputs && params?.compact_events) {
    const pid = toPersonaId(rawId);
    if (!params?.strict_read && liveOverlay(pid)) {
      const liveOut = await liveNavCompactAsync(rawId, params, ctx?.signal, priority, closed);
      if (liveOut) return liveOut;
    }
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
    const nav = navHighlightIndexes.get(rawId);
    if (nav && !nav.live && nav.toSeq === toSeq && nav.sentMsgVersion === sentMsgVersionOf(rawId) &&
        projectedHistory(rawId, nav.exportedHistory, [], false) === history) {
      return buildCompactNavResponse(nav, params, history, closed || archived.has(rawId));
    }
    return projectCompactNavItems(allItems, params, history, toSeq, closed || archived.has(rawId));
  }
  if (rollingTails.get(rawId)?.live) {
    const out = await liveTailPage(rawId, params, ctx?.signal, priority);
    if (out) return closed || archived.has(rawId) ? { ...out, closed: true } : out;
  }
  // Past-end reads reuse the tip of an unchanged transcript, even without a cached tail.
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
  refreshQueueCacheDeps(rawId);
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
  return item.kind === "tool_result" && steps.some((step, index) => step?.type === "GENERIC" &&
    (step.step_index ?? index) + 1 === item.seq && hasExternalOutput(step));
}

async function item(params, ctx = {}) {
  if (ctx?.signal?.aborted) throw abortErr(ctx.signal);
  const rawId = ownedId(params.session_id);
  refreshQueueCacheDeps(rawId);
  const lookupCold = typeof params.item_id === "string" ? coldHistoryContext(rawId, { allowWatched: true }) : null;
  const detailKey = rawId + ":" + params.item_id;
  const detail = coldHistoryHit(rawId, detailKey, lookupCold);
  if (detail?.item) return detail.item;
  const priority = ctx?.priority ?? "high";
  const cpFound = await tryCheckpointItemAsync(rawId, params.item_id, priority, ctx?.signal);
  if (cpFound) return cpFound;
  maybePinPaging(rawId, undefined, lookupCold?.version);
  const transcript = await prepareTranscript(rawId, { signal: ctx?.signal, priority });
  const pendingQueue = queueChecks.get(rawId);
  if (pendingQueue) {
    const reqPrio = normalizePriority(priority);
    const endHigh = reqPrio >= 2 ? beginHighWork() : null;
    try {
      promoteWorkCtrl(pendingQueue.ctrl, reqPrio);
      await awaitWithAbort(pendingQueue, ctx?.signal);
    } finally {
      endHigh?.();
    }
    if (ctx?.signal?.aborted) throw abortErr(ctx.signal);
  }
  const options = mapTranscriptItemsOpts(rawId, transcript);
  const hit = lookupCachedItem(options.cacheKey, transcript.steps, params.item_id,
    transcript.immutablePrefix, !!transcript.turnEnded);
  const found = hit || (await stepsToItemsAsync(transcript.steps, {
    ...options, full: true, targetItemId: params.item_id, signal: ctx?.signal, priority,
  })).items.find((entry) => entry.id === params.item_id);
  if (!found) throw new RpcError("item " + params.item_id + " not found", "not_found");
  const cold = watchedRawIds.has(rawId) ? null : lookupCold;
  if (cold && !hasExternalToolOutput(transcript.steps, found)) {
    const evidence = coldHistoryEvidence(rawId, cold, transcript);
    if (evidence) coldHistory.saveItem(detailKey, evidence, found);
  }
  return found;
}

const IMAGE_MEDIA_CACHE_MAX_SESSIONS = 64;
const IMAGE_MEDIA_CACHE_MAX_BYTES = 8 * 1024 * 1024;
const imageIndexFlights = new Map();
const imageTailFlights = new Map();
const imageMediaCache = new Map();
const baseStepsMediaCache = new WeakMap();
let imageMediaCacheBytes = 0;

function imageMediaMapBytes(mediaMap) {
  let bytes = 64;
  for (const [id, ref] of mediaMap) {
    bytes += 128 + id.length * 2;
    if (typeof ref?.uri === "string") bytes += ref.uri.length * 2;
    if (typeof ref?.data === "string") bytes += ref.data.length * 2;
  }
  return bytes;
}

function imageDiskVersionKey(rawId, ver) {
  if (!ver) return "";
  const notice = modeNotices.get(rawId);
  const noticeKey = notice ? `${notice.at}:${notice.created_at || ""}` : "";
  return `${ver.target}|${ver.sourceFull ? 1 : 0}|${ver.size}|${ver.fileMeta}|${ver.receiptVersion}|m${sentMsgVersionOf(rawId)}|n${noticeKey}`;
}

function imageMediaSourceMatchesVersion(raw, transcript, ver) {
  if (!raw || !ver || transcript.synthetic) return false;
  if (Boolean(raw.compact) !== !ver.sourceFull) return false;
  if (verifiedTranscriptVersion(raw, ver)) return true;
  const cursor = captureTranscriptCursor(raw);
  if (cursor) {
    return (
      cursor.target === ver.target &&
      cursor.fileMeta === ver.fileMeta &&
      cursor.receiptVersion === ver.receiptVersion &&
      Boolean(cursor.compact) === !ver.sourceFull
    );
  }
  return transcript.steps.length > 0 || ver.size === 0;
}

function getCachedImageMedia(rawId, versionKey) {
  if (!versionKey) return null;
  const entry = imageMediaCache.get(rawId);
  if (!entry || entry.versionKey !== versionKey) return null;
  imageMediaCache.delete(rawId);
  imageMediaCache.set(rawId, entry);
  return entry.media;
}

function saveCachedImageMedia(rawId, versionKey, media) {
  if (!versionKey || !(media instanceof Map)) return;
  const prev = imageMediaCache.get(rawId);
  if (prev) {
    imageMediaCacheBytes = Math.max(0, imageMediaCacheBytes - prev.bytes);
    imageMediaCache.delete(rawId);
  }
  const bytes = imageMediaMapBytes(media);
  if (bytes > IMAGE_MEDIA_CACHE_MAX_BYTES) return;
  while (
    imageMediaCache.size >= IMAGE_MEDIA_CACHE_MAX_SESSIONS ||
    (imageMediaCache.size > 0 && imageMediaCacheBytes + bytes > IMAGE_MEDIA_CACHE_MAX_BYTES)
  ) {
    const oldestKey = imageMediaCache.keys().next().value;
    const oldest = imageMediaCache.get(oldestKey);
    if (oldest) imageMediaCacheBytes = Math.max(0, imageMediaCacheBytes - oldest.bytes);
    imageMediaCache.delete(oldestKey);
  }
  imageMediaCache.set(rawId, { versionKey, media, bytes });
  imageMediaCacheBytes += bytes;
}

async function tryLiveTurnMediaAsync(rawId, pid, itemId, signal) {
  const turn = liveOverlay(pid);
  if (!turn || awaitingEcho(pid) || modeNotices.has(rawId)) return null;
  const proj = [...turn.priorPending, ...turn.liveSteps];
  stampProjectedIdentities(proj, turn.base.branch || "");
  const liveMedia = indexMediaSteps(proj, { stepOffset: turn.base.steps.length });
  const liveHit = liveMedia.get(itemId);
  if (liveHit) return liveHit;
  const baseSteps = turn.base.steps;
  let baseMedia = baseStepsMediaCache.get(baseSteps);
  if (!baseMedia) {
    baseMedia = await joinCoalescedFlight(
      imageIndexFlights,
      `${rawId}:live-base:${baseSteps.length}`,
      "interactive",
      signal,
      async (ctrl) => {
        const indexed = await indexMediaStepsAsync(baseSteps, {
          signal: ctrl.signal,
          priority: priorityName(ctrl.prio),
          _ctrl: ctrl,
        });
        baseStepsMediaCache.set(baseSteps, indexed);
        return indexed;
      },
    );
  }
  return baseMedia.get(itemId) || null;
}

async function tryCheckpointTailMediaAsync(rawId, pid, bDir, itemId, signal) {
  if ((liveOverlay(pid) && !awaitingEcho(pid)) || unexportedTurns.has(rawId) || modeNotices.has(rawId)) {
    return null;
  }
  const m = /^(\d+)(?:@|#)/.exec(itemId);
  if (!m) return null;
  const targetSeq = Number(m[1]);
  if (!(targetSeq > 0)) return null;
  const ver = transcriptVersion(bDir, true);
  if (!ver) return null;
  const cpIndex = getCheckpointIndex(ver.target);
  if (!cpIndex || !Array.isArray(cpIndex.blocks) || cpIndex.blocks.length < 2) return null;
  if (ver.dev !== cpIndex.dev || ver.ino !== cpIndex.ino || ver.size <= cpIndex.byteLength) return null;
  const lastBlk = cpIndex.blocks[cpIndex.blocks.length - 1];
  if (!lastBlk || targetSeq < lastBlk.minStepSeq) return null;
  const pastCheckpoint = targetSeq > cpIndex.maxSeq;
  const byteStart = pastCheckpoint ? cpIndex.byteLength : lastBlk.byteOffset;
  const stepOffset = pastCheckpoint ? cpIndex.stepCount : lastBlk.stepIndex;
  const sliceBytes = ver.size - byteStart;
  if (byteStart <= 0 || sliceBytes <= 0 || sliceBytes > HUGE_TRANSCRIPT_READ_BYTES || sliceBytes >= ver.size) {
    return null;
  }
  const flightKey = `${rawId}:${ver.fileMeta}:${byteStart}:${ver.size}`;
  const tailMedia = await joinCoalescedFlight(imageTailFlights, flightKey, "interactive", signal, async (ctrl) => {
    const rawTail = await readTranscriptTailSliceAsync(ver.target, byteStart, ver.size, {
      dev: cpIndex.dev,
      ino: cpIndex.ino,
      minStepIndex: pastCheckpoint ? cpIndex.maxSeq : lastBlk.minStepSeq - 1,
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
    });
    if (!rawTail) return null;
    const steps = applyHandoffIdentities(rawTail, cpIndex.branch || "", bDir, stepOffset);
    return indexMediaStepsAsync(steps, {
      stepOffset,
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _ctrl: ctrl,
    });
  });
  return tailMedia?.get(itemId) || null;
}

async function loadCoalescedImageMediaAsync(rawId, bDir, signal) {
  return joinCoalescedFlight(imageIndexFlights, rawId, "interactive", signal, async (ctrl) => {
    const verBefore = transcriptVersion(bDir, true);
    const keyBefore = imageDiskVersionKey(rawId, verBefore);
    const transcript = await prepareTranscript(rawId, {
      checkError: false,
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _parentCtrl: ctrl,
    });
    const media = await indexMediaStepsAsync(transcript.steps, {
      signal: ctrl.signal,
      priority: priorityName(ctrl.prio),
      _ctrl: ctrl,
    });
    const raw = preparedSources.get(transcript)?.raw;
    const verAfter = transcriptVersion(bDir, true);
    const keyAfter = imageDiskVersionKey(rawId, verAfter);
    const trustworthy = imageMediaSourceMatchesVersion(raw, transcript, verAfter);
    const stableKey = trustworthy && keyBefore && keyBefore === keyAfter ? keyAfter : "";
    if (stableKey) saveCachedImageMedia(rawId, stableKey, media);
    return {
      media,
      versionKey: stableKey || (trustworthy ? keyAfter : ""),
      synthetic: !!transcript.synthetic,
      incomplete: !trustworthy,
    };
  });
}

async function image(params, ctx = {}) {
  if (ctx?.signal?.aborted) throw abortErr(ctx.signal);
  const rawId = ownedId(params.session_id);
  if (typeof params.item_id === "string" && params.item_id) {
    const pid = toPersonaId(rawId);
    const bDir = brainDirOf(rawId);
    const itemId = params.item_id;
    const hasLive = !!(liveOverlay(pid) && !awaitingEcho(pid));
    if (!hasLive && !unexportedTurns.has(rawId)) {
      const cached = getCachedImageMedia(rawId, imageDiskVersionKey(rawId, transcriptVersion(bDir, true)));
      if (cached) {
        const hit = cached.get(itemId);
        if (hit) {
          const decoded = await readMediaImage(hit, bDir);
          if (decoded) return decoded;
        }
        throw new RpcError("Antigravity image not found", "not_found");
      }
    }
    if (hasLive) {
      const liveMedia = await tryLiveTurnMediaAsync(rawId, pid, itemId, ctx?.signal);
      const liveFound = liveMedia && await readMediaImage(liveMedia, bDir);
      if (liveFound) return liveFound;
    }
    const tailMedia = await tryCheckpointTailMediaAsync(rawId, pid, bDir, itemId, ctx?.signal);
    const tailFound = tailMedia && await readMediaImage(tailMedia, bDir);
    if (tailFound) return tailFound;
    const cpMedia = await tryCheckpointItemAsync(rawId, itemId, "interactive", ctx?.signal, true);
    const cpFound = cpMedia && await readMediaImage(cpMedia, bDir);
    if (cpFound) return cpFound;
    let indexed = await loadCoalescedImageMediaAsync(rawId, bDir, ctx?.signal);
    let media = indexed.media.get(itemId);
    if (!media) {
      const liveNow = !!(liveOverlay(pid) && !awaitingEcho(pid));
      const keyNow = !liveNow && !unexportedTurns.has(rawId)
        ? imageDiskVersionKey(rawId, transcriptVersion(bDir, true))
        : "";
      if (liveNow !== hasLive || indexed.synthetic || indexed.incomplete || (keyNow && keyNow !== indexed.versionKey)) {
        indexed = await loadCoalescedImageMediaAsync(rawId, bDir, ctx?.signal);
        media = indexed.media.get(itemId);
      }
    }
    const found = media && await readMediaImage(media, bDir);
    if (found) return found;
  }
  throw new RpcError("Antigravity image not found", "not_found");
}const a2aTokens=new Map;async function mcpServersFor(pid,isAsst,isGuest){const guest=isGuest===!0||typeof pid=="string"&&pid.startsWith(PREFIX)&&isGuestSession(pid.slice(PREFIX.length));if (!existsSync(personadBin)) {
  if (options.verifyPersonaMcp) {
    log(JSON.stringify({event:"agy_mcp_preload",outcome:"failed",reason:"node_program_missing"}));
    throw new RpcError("Antigravity could not find the Persona node program.", "agy_mcp_unavailable", { delivered: "none", retryable: true });
  }
  return [];
}
const token=isAsst||guest?void 0:a2aTokens.has(pid)?a2aTokens.get(pid):await rt.a2aMcpToken(pid).then(t=>(t&&a2aTokens.set(pid,t),t),()=>{});return mcpServers(personadBin,pid,isAsst,token,guest,options.verifyPersonaMcp)}function busyCall(acp,fn,signal){return withAcp(acp,async()=>{await awaitWithAbort(Promise.resolve(checkCredentials(false, acp.channelSpec)),signal),await awaitWithAbort(recycleStale(acp,1),signal);if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});return fn()},!1,signal)}async function check(params){if(!params.cwd||!params.prompt)throw new Error("Availability checks require a temporary workspace and prompt");const spec=params.channel?resolveChannel(params.channel):defaultChannel;await checkCredentials(!!params.refresh_quota,spec);const acp=acpPool.get(spec,params.cwd);let quotaSignIn, checkedModel;
async function withQuotaResult(result) {
  const current = quotaSignIn && await oauthAccount(spec).check(true);
  return { ...result, quota_refreshed: !!current && current === quotaSignIn && !stopped };
}
syncReaper();const work=busyCall(acp,async()=>{const started=Date.now(),deadline=started+(options.checkTimeoutMs??75e3),remaining=()=>Math.max(1,deadline-Date.now());return retryStaleModels(acp,async()=>{let rawId;try{await acp.ensureStarted(remaining());if (params.refresh_quota && isNativeOAuthChannel(spec)) {
  const credential = acp.credential;
  await credential?.ready;
  const refreshed = profileIdOf(spec.id)
    ? await checkProfileQuota(acp)
    : await refreshUsageWindows({ acp, allowSpawn: true, force: true });
  quotaSignIn = refreshed && credential && credential === acp.credential && !credential.stale &&
    credential.stamp === refreshed.stamp ? refreshed : undefined;
}
const verdict=compat&&await Promise.race([compat.verdict(acp),delay(Math.min(remaining(),options.compatCheckWaitMs??25e3))]);if(verdict&&!verdict.ok)throw incompatibleError(verdict);const session=await acp.call("session/new",{cwd:params.cwd,mcpServers:[]},remaining());if(rawId=session.sessionId,!rawId)throw new Error("Antigravity returned no check session");claimIndexedSession(rawId,spec);archived.add(rawId);if(CONVERSATION_ID.test(rawId))try{personaSessionStore.write(rawId,{created_at:Date.now(),cwd:params.cwd,assistant:!1,deferred:!1,awaiting_first_message:!1,closed:!0,...profileIdOf(spec.id)?{channel:{id:spec.id,auth_mode:spec.authMode,rev:spec.rev}}:{}})}catch{}const probe={text:""};checkTurns.set(rawId,probe),observeAvailableModes(void 0,session),session.models?.availableModels&&publishSessionModels(acp,session.models.availableModels);const explicitModel=typeof params.model=="string"&&!!params.model.trim();let model;if(explicitModel)model=configuredModel(params.model,spec);else model=resolveSettingsModel(acp,spec,rawId).model;checkedModel=(explicitModel||findModelEntry(sessionModelEntries(acp,spec),model)?model:void 0)||session.models?.currentModelId||acp.loadedSessions.get(rawId)?.acpModel;if(model){const apply=value=>setNativeModel(acp,rawId,value,remaining());if(explicitModel)await apply(model);else model=await applySettingsModel(acp,rawId,model,apply);checkedModel=model||session.models?.currentModelId||acp.loadedSessions.get(rawId)?.acpModel}const checkModes=session.modes?.availableModes;(!Array.isArray(checkModes)||checkModes.some(mode=>mode?.id==="default"))&&await acp.setMode(rawId,"default",remaining());const result=await acp.call("session/prompt",{sessionId:rawId,prompt:[{type:"text",text:params.prompt}]},remaining());if(result?.stopReason!=="end_turn")throw new Error(`Antigravity availability check ended with ${result?.stopReason||"no stop reason"}`);if(!probe.text.trim())throw new Error("Antigravity availability check returned no answer");return{ok:!0,agent:RUNTIME,model:model||session.models?.currentModelId||acp.loadedSessions.get(rawId)?.acpModel,answer:probe.text.trim().slice(0,400),millis:Date.now()-started}}finally{if(rawId){checkTurns.delete(rawId),sessionModels.delete(rawId),explicitModels.delete(rawId),sessionWindows.delete(rawId),sessionModes.delete(rawId);try{await acp.cancel(rawId,"availability_check")}catch{}try{await acp.closeSession(rawId,{noSpawn:!0})}catch{}}}})}).finally(()=>cleanupAbortedSharedAcp(acp).catch(()=>{}));return params.refresh_quota ? work.then(withQuotaResult, error => withQuotaResult({
  ok: false, agent: RUNTIME, model: checkedModel, error: redactLog(value => value)(error?.message || String(error)),
})) : work;
}
function fallbackRefusedAuto(acp,rawId,pin){if(acp?.inbox||isInboxSession(rawId)||acp?.guest||isGuestSession(rawId)){sessionModes.set(rawId,{...readStoredMode(rawId),nativeMode:"default",mode:"default",requestedMode:"default",autoRequested:!1,autoRefused:!0,applyingAuto:!1}),persistSessionMode(rawId),rt.sessionsChanged();return Promise.resolve()}const existing=autoFallbacks.get(rawId);if(existing)return existing;const work=(async()=>{try{const target=personaModeToAgy("bypassPermissions"),res=await acp.setMode(rawId,target,void 0,pin);sessionConfiguration(acp,rawId,res);const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedMode=target),sessionModes.set(rawId,{...readStoredMode(rawId),nativeMode:target,mode:"bypassPermissions",requestedMode:"bypassPermissions",autoRequested:!1,autoRefused:!0,applyingAuto:!1}),persistSessionMode(rawId),rememberAutoRefusalNotice(rawId)}catch(error){throw sessionModes.set(rawId,{...readStoredMode(rawId),mode:"default",requestedMode:"default",autoRequested:!1,autoRefused:!0,applyingAuto:!1}),error}finally{autoFallbacks.delete(rawId),rt.sessionsChanged()}})();return autoFallbacks.set(rawId,work),work}function pendingForkApply(rawId,model,effort){const pending=forkOptions.get(rawId);if(!pending)return{model,effort,hadFork:!1,implicitModel:!1,implicitEffort:!1};const targetModel=model||pending.model,variantDefault=targetModel?catalog.find(entry=>entry.id===targetModel)?.default_effort:void 0,rawEffort=!effort&&!model&&pending.effort&&(!targetModel||variantDefault!==pending.effort)&&(catalog.length>0||pending.explicitEffort||!targetModel||!targetModel.endsWith(`-${pending.effort}`))?pending.effort:void 0;return{model:targetModel,effort:effort||rawEffort,hadFork:!0,implicitModel:!model&&!!pending.model&&!pending.explicitModel,implicitEffort:!effort&&!!rawEffort&&!pending.explicitEffort}}function dropStoredEffort(rawId){const cur=readStoredMode(rawId);if(cur?.effort){const{effort:_drop,...rest}=cur;Object.keys(rest).length?sessionModes.set(rawId,rest):sessionModes.delete(rawId)}}function recoverForkOption(rawId,err){const fi=err?._fork;if(!fi||err.resourceError)return"";const isModelReject=err.optionStage==="model"&&fi.implicitModel&&(err.unknownModel||typeof err.code=="number"),isEffortReject=err.optionStage==="effort"&&fi.implicitEffort&&typeof err.code=="number";if(!isModelReject&&!isEffortReject)return"";const pending=forkOptions.get(rawId);if(isModelReject)pending?.explicitEffort&&pending.effort?forkOptions.set(rawId,{effort:pending.effort,explicitEffort:!0}):(forkOptions.delete(rawId),dropStoredEffort(rawId)),sessionModels.get(rawId)===fi.model&&sessionModels.delete(rawId),explicitModels.get(rawId)===fi.model&&(explicitModels.delete(rawId),writePrivate(brainDirOf(rawId),SESSION_MODEL,""));else{forkOptions.delete(rawId);const activeDefault=catalog.find(entry=>entry.id===sessionModels.get(rawId))?.default_effort;activeDefault?sessionModes.set(rawId,{...readStoredMode(rawId),effort:activeDefault}):dropStoredEffort(rawId)}return log(`agy fork inherited ${err.optionStage} rejected for ${rawId}; falling back`),err.optionStage}
const roleText = value => typeof value === "string" ? value.trim() : "";
const roleModelID = (entries, value) => findModelEntry(entries, value)?.id || roleText(value);
function validateOrchestratorParam(orchestrator, entries = []) {
  const roles = { planner: roleText(orchestrator?.planner), executor: roleText(orchestrator?.executor) };
  for (const [role, value] of Object.entries(roles)) {
    if (isOrchestratorModel(value) || isOrchestratorModel(roleModelID(entries, value))) {
      throw new RpcError(`${role} cannot be an Orchestrator model`, "invalid_orchestrator_model", { delivered: "none", retryable: false });
    }
  }
  return roles;
}

function unsupportedOrchestrator() {
  throw new RpcError("ACP does not support per-session Orchestrator overrides for this selection.", "orchestrator_override_unsupported", { delivered: "none", retryable: false });
}
function checkRole(entries, value, actual) {
  if (roleModelID(entries, value).toLowerCase() !== roleModelID(entries, actual).toLowerCase()) unsupportedOrchestrator();
}

// ACP select options can be flat or grouped. Only a complete list is decisive.
// Interpret display names the same way as settings, but send the advertised value.
function roleOptionValue({ options }, entries, value) {
  if (!Array.isArray(options)) return value;
  const models = options.flatMap(o => Array.isArray(o?.options) ? o.options : [o])
    .map(o => typeof o === "string" ? { id: o } : { id: o?.value, name: o?.name });
  if (!models.length || models.some(o => !roleText(o.id))) return value;
  return findModelEntry(models, roleModelID(entries, value))?.id || findModelEntry(models, value)?.id || unsupportedOrchestrator();
}

// A worker may expose just one role. Check all remaining roles against that worker's
// settings before writing either option, and never substitute an unrequested role.
function orchestratorPlan(acp, loaded, roles) {
  const entries = sessionModelEntries(acp, acp.channelSpec), changes = [];
  let settings;
  for (const [role, value] of Object.entries(validateOrchestratorParam(roles, entries))) {
    if (!value) continue;
    const option = loaded?.configOptions?.find(o => [`orchestrator.${role}`, role, `orchestrator_${role}`].includes(o?.id));
    if (option && !option.readOnly && !option.disabled) {
      const selected = loaded.configOptionsSeq === loaded.opSeq ? roleOptionValue(option, entries, value) : value;
      changes.push({ id: option.id, value: selected, previous: option.currentValue });
      continue;
    }
    settings ??= readAgySettings(acp.inboxSettingsPath || join(acp.env?.ANTIGRAVITY_CLI_CONFIG_DIR || agyDir, "settings.json"));
    checkRole(entries, value, option?.currentValue ?? settings.orchestrator?.[role]);
  }
  return changes;
}

// Probes and busy sends may consult this exact loaded session only. A different
// worker, account or model can expose different options. Never spawn or prompt.
function checkOrchestrator({ session_id, model, channel, orchestrator }, forQueue) {
  const result = { ok: true, agent: RUNTIME, orchestrator_checked: false };
  let rawId;
  try { rawId = ownedId(session_id); } catch { return result; }
  const acp = acpOf(rawId);
  if (!acp?.isSessionLoaded(rawId) || !acp.proc || !acp.ready || acp.closed || acp.recycling ||
      staleReason(acp) || acpPool.isAuthSuperseded(acp)) return result;
  // A resume may omit configOptions. Previously advertised controls remain
  // usable on this worker, but cannot prove a new selection is unsupported.
  const loaded = acp.loadedSessions.get(rawId);
  if (!orchestrator || !loaded.configOptions || loaded.configOptionsSeq !== loaded.opSeq) return result;
  if (model && model !== (loaded.appliedModel || loaded.acpModel || sessionModels.get(rawId))) return result;
  const spec = channel ? resolveChannel(channel, { probe: true }) : forQueue ? acp.channelSpec : defaultChannel;
  if (spec?.key !== acp.channelSpec.key) return result;
  orchestratorPlan(acp, loaded, orchestrator);
  result.orchestrator_checked = true;
  return result;
}

async function applyOrVerifyOrchestrator(acp, rawId, orchestrator, opts) {
  // Always recheck roles delegated to settings.json, even on a warm worker.
  const loaded = acp.loadedSessions.get(rawId), changes = orchestratorPlan(acp, loaded, orchestrator);
  if (!changes.length) return false;
  const key = JSON.stringify(changes.map(({ id, value }) => [id, value]));
  if (loaded.appliedOrch === key) return false;
  loaded.appliedOrch = undefined;
  const applied = [], worker = acp.proc;
  try {
    for (const change of changes) {
      const result = await acp.setConfigOption(rawId, change.id, change.value, opts);
      applied.push(change);
      sessionConfiguration(acp, rawId, result);
      // Some workers return success but keep (or reset) a role. Only a
      // contradictory reported value proves this, never an omitted field.
      if (!Array.isArray(result?.configOptions)) continue;
      const entries = sessionModelEntries(acp, acp.channelSpec);
      for (const { id, value } of applied) {
        const option = result.configOptions.find(o => o?.id === id);
        if (roleText(option?.currentValue)) checkRole(entries, value, roleOptionValue(option, entries, option.currentValue));
      }
    }
  } catch (err) {
    // ACP updates one option per call. Restore acknowledged writes in reverse
    // order where the worker supplied the old value. Never cache a partial set.
    for (const { id, previous } of applied.reverse()) {
      if (acp.proc !== worker || !acp.isSessionLoaded(rawId) || acp.loadedSessions.get(rawId)?.opSeq !== loaded.opSeq) break;
      if (previous == null) continue;
      try { sessionConfiguration(acp, rawId, await acp.setConfigOption(rawId, id, previous)); }
      catch { log("agy role rollback failed"); }
    }
    throw err;
  }
  loaded.appliedOrch = key;
  return true;
}
async function applyModel(acp,rawId,model,clearEffort=!1,persist=!0,opts){const prevModel=sessionModels.get(rawId),loaded=acp.loadedSessions.get(rawId);if(loaded?.appliedModel===model&&prevModel===model){persist&&explicitModels.get(rawId)!==model&&(explicitModels.set(rawId,model),persistSessionModel(rawId));return!1}try{
  const result = await setNativeModel(acp,rawId,model,void 0,opts);
  if (Array.isArray(result?.configOptions)) sessionConfiguration(acp,rawId,result);
}catch(err){throw err&&typeof err=="object"&&(err.optionStage="model"),err}if(opts?.signal?.aborted)throw opts.signal.reason instanceof Error?opts.signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});sessionModels.set(rawId,model),persist&&(explicitModels.set(rawId,model),persistSessionModel(rawId));const curLoaded=acp.loadedSessions.get(rawId);curLoaded&&(curLoaded.modelReady=!0,curLoaded.appliedModel=model,prevModel&&prevModel!==model&&(curLoaded.appliedEffort=curLoaded.appliedOrch=void 0));const chCat=catalogFor(acp.channelSpec),selected=chCat.find(entry=>entry.id===model),eff=selected?.default_effort||(!chCat.length&&!isOrchestratorModel(model)?EFFORT_SUFFIX.exec(model)?.[1]:void 0);eff?sessionModes.set(rawId,{...readStoredMode(rawId),effort:eff}):(isOrchestratorModel(model)||clearEffort&&prevModel&&prevModel!==model)&&dropStoredEffort(rawId);return!0}async function applySessionOptions(acp,rawId,{model,permission_mode,effort,orchestrator,readonly=!1,settings_mode=!1,settings_model=!1,legacyEffortModel,resume_model=!1,restored_model=!1,transcript_model=!1,signal,pin}){const callOpts=pin??(signal?{signal}:void 0),checkAbort=()=>{if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"})},raceAbort=p=>signal?(p.catch(()=>{}),awaitWithAbort(p,signal)):p,priorModel=sessionModels.get(rawId),prevExplicit=explicitModels.get(rawId),prevStored=readStoredMode(rawId),prevMode=prevStored?{...prevStored}:void 0,prevNativeMode=prevMode?.nativeMode||(prevMode?.mode?personaModeToAgy(prevMode.mode):void 0),prevEffort=prevMode?.effort,loaded=acp.loadedSessions.get(rawId),prevAppliedMode=loaded?.appliedMode;let touched=!1,modelChanged=!1,modeChanged=!1,effortChanged=!1;if(orchestrator)validateOrchestratorParam(orchestrator,sessionModelEntries(acp,acp.channelSpec));try{checkAbort();
// An effort-only change on a session with no model of its own falls back to the settings.json default. Resolve that
// through the catalog first and derive its effort sibling, and any rollback, only from the resolved ID.
const legacyModel=settings_model&&legacyEffortModel?await raceAbort(settingsCatalogModel(acp,rawId,legacyEffortModel)):legacyEffortModel;checkAbort();
const chCat=catalogFor(acp.channelSpec),modelBase=model&&effort&&!isOrchestratorModel(model)?(chCat.find(entry=>entry.id.toLowerCase()===model.toLowerCase())?.id||model).replace(EFFORT_SUFFIX,""):"",modelVariant=modelBase&&chCat.find(entry=>entry.id.toLowerCase()===`${modelBase}-${effort}`.toLowerCase());let remembered=legacyModel&&(chCat.find(entry=>entry.id.toLowerCase()===legacyModel.toLowerCase())?.id||configuredModel(legacyModel,acp.channelSpec)),family=remembered?.replace(EFFORT_SUFFIX,"");const variant=modelVariant||(family&&chCat.find(entry=>entry.id===`${family}-${effort}`));let target=modelVariant?.id||model||variant?.id||(remembered!==sessionModels.get(rawId)?remembered:void 0);if(target){const apply=async value=>{if(await applyModel(acp,rawId,value,!effort&&!resume_model&&!restored_model,!resume_model&&!transcript_model,callOpts))touched=!0,modelChanged=!0};if(settings_model){const applied=await applySettingsModel(acp,rawId,target,apply,signal);target=applied||void 0;
// A settings default the refreshed catalog no longer lists keeps ACP's model: roll back only to what ACP just accepted.
legacyModel&&(remembered=applied,family=applied?.replace(EFFORT_SUFFIX,""))}else try{await apply(target)}catch(err){if(signal?.aborted||!restored_model||err.resourceError)throw err}}if(permission_mode){checkAbort();if((acp?.guest||isGuestSession(rawId))&&permission_mode!=="default")throw modeErr(1);if((acp?.inbox||isInboxSession(rawId))&&(permission_mode==="auto"||permission_mode==="plan"))throw modeErr();const isRo=!!(acp?.enforceReadonly||isReadonlySession(rawId));if(isRo&&permission_mode!=="default")throw new RpcError("Enforced read-only sessions only support default permission mode","modes_unsupported");const pendingFallback=autoFallbacks.get(rawId);if(pendingFallback)try{await raceAbort(pendingFallback)}catch(err){if(signal?.aborted)throw err}const previous=readStoredMode(rawId)||{},modeSource=isRo?"explicit":settings_mode?"settings":"explicit",useNativeAuto=!isRo&&permission_mode==="auto"&&!acp.writeProfile,targetNative=(acp.writeProfile||isRo)&&permission_mode!=="plan"?"default":personaModeToAgy(permission_mode),sameMode=!autoFallbacks.has(rawId)&&loaded?.appliedMode===targetNative&&previous.nativeMode===targetNative&&previous.mode===permission_mode&&previous.requestedMode===permission_mode&&previous.modeSource===modeSource&&!previous.autoRefused&&(useNativeAuto?previous.autoRequested:!previous.autoRequested);if(!sameMode){touched=!0;sessionModes.set(rawId,{...previous,...useNativeAuto?{mode:void 0}:{},modeSource,autoRequested:useNativeAuto,autoRefused:useNativeAuto?!1:previous.autoRefused,applyingAuto:useNativeAuto});const knownModes=sessionAvailableModes.get(rawId);if(useNativeAuto&&knownModes&&!knownModes.has("auto"))noteAutoAvailability(!1),sessionModes.set(rawId,{...readStoredMode(rawId),autoRefused:!0,applyingAuto:!1}),await raceAbort(fallbackRefusedAuto(acp,rawId,pin));else try{const modeLd=acp.loadedSessions.get(rawId),modeRevision=modeLd?.modeRevision??0,verifyReadonly=!!(acp.enforceReadonly||isReadonlySession(rawId)||readonly||targetNative==="plan"&&personaSessions.get(rawId)?.readonly===!0),res=await setSessionMode(acp,rawId,targetNative,{...callOpts,readonly:verifyReadonly});checkAbort(),sessionConfiguration(acp,rawId,res,!0);const cur=readStoredMode(rawId)||{},curLd=acp.loadedSessions.get(rawId),modeRevisionChanged=(curLd?.modeRevision??0)!==modeRevision,latestModeUpdate=curLd===modeLd?curLd?.lastModeUpdate??cur.nativeMode:void 0,sameValueEcho=curLd===modeLd&&latestModeUpdate===targetNative,modeDrifted=curLd!==modeLd||(modeRevisionChanged&&!sameValueEcho);/* An update equal to targetNative is the set_mode acknowledgement echo, not drift. A different update, or a replaced loaded session, keeps the newer native state for the next options pass. */if(sessionModes.set(rawId,{...cur,applyingAuto:!1}),useNativeAuto)if(cur.autoRefused)await raceAbort(fallbackRefusedAuto(acp,rawId,pin));else{noteAutoAvailability(!0);const mode=cur.mode||"auto";curLd&&(curLd.appliedMode=targetNative),sessionModes.set(rawId,{...sessionModes.get(rawId),nativeMode:targetNative,mode,requestedMode:mode}),persistSessionMode(rawId)}else{if(!modeDrifted){curLd&&(curLd.appliedMode=targetNative),sessionModes.set(rawId,{...sessionModes.get(rawId),nativeMode:targetNative,mode:permission_mode,requestedMode:permission_mode,autoRequested:!1,autoRefused:!1})}else{/* Keep the reported native mode for the next pass, but do not lose the new explicit request; persistSessionMode writes requestedMode rather than the transient native mode. */sessionModes.set(rawId,{...sessionModes.get(rawId),requestedMode:permission_mode})}persistSessionMode(rawId)}}catch(error){if(signal?.aborted)throw error;if(useNativeAuto&&isAutoModeRefusal(error))noteAutoAvailability(!1),sessionModes.set(rawId,{...readStoredMode(rawId),autoRefused:!0,applyingAuto:!1}),await raceAbort(fallbackRefusedAuto(acp,rawId,pin));else{const cur=readStoredMode(rawId)||{};throw sessionModes.set(rawId,{...cur,mode:cur.mode||previous.mode,...cur.autoRefused?{}:{modeSource:previous.modeSource,requestedMode:previous.requestedMode,autoRefused:previous.autoRefused},autoRequested:!1,applyingAuto:!1}),error}}modeChanged=!0}}const activeTargetModel=target||sessionModels.get(rawId)||"";if(effort&&!variant&&!isOrchestratorModel(activeTargetModel)){checkAbort();const curLd=acp.loadedSessions.get(rawId);if(!(!family&&curLd?.appliedEffort===effort&&readStoredMode(rawId)?.effort===effort)){touched=!0;const previousEffort=family?readStoredMode(rawId)?.effort:void 0;let result;try{result=await acp.setConfigOption(rawId,"thought_level",effort,callOpts)}catch(err){throw err&&typeof err=="object"&&(err.optionStage="effort"),err}checkAbort();const reported=(Array.isArray(result?.configOptions)?result.configOptions:[]).find(option=>option.category==="model"||option.id==="model")?.currentValue,active=result?.models?.currentModelId||reported||sessionModels.get(rawId);if(family&&typeof active=="string"&&active.replace(EFFORT_SUFFIX,"")!==family){sessionModes.set(rawId,{...readStoredMode(rawId),effort:previousEffort}),curLd&&(curLd.appliedModel=void 0),await applyModel(acp,rawId,remembered,!1,!0,callOpts)}else{curLd&&(curLd.appliedEffort=effort),sessionModes.set(rawId,{...readStoredMode(rawId),effort}),sessionConfiguration(acp,rawId,result),effortChanged=!0;const e=sessionModels.get(rawId);e&&(!activeTargetModel||e.replace(EFFORT_SUFFIX,"").toLowerCase()===activeTargetModel.replace(EFFORT_SUFFIX,"").toLowerCase())&&(curLd&&(curLd.appliedModel=e),!resume_model&&!transcript_model&&(target||explicitModels.has(rawId))&&explicitModels.get(rawId)!==e&&(explicitModels.set(rawId,e),persistSessionModel(rawId)))}}}if(orchestrator){checkAbort();try{
  if (await applyOrVerifyOrchestrator(acp, rawId, orchestrator, callOpts)) touched = true;
}catch(err){if(!signal?.aborted){let modelRestored=!1;if(modelChanged&&priorModel&&priorModel!==sessionModels.get(rawId)){try{await applyModel(acp,rawId,priorModel,!prevEffort,!1,pin),modelRestored=!0}catch{}modelRestored&&(prevExplicit?(explicitModels.set(rawId,prevExplicit),persistSessionModel(rawId)):(explicitModels.delete(rawId),writePrivate(brainDirOf(rawId),SESSION_MODEL,"")))}if(modeChanged){const rollbackNative=prevNativeMode||prevAppliedMode||personaModeToAgy(configuredMode());let modeRestored=!1;try{await setSessionMode(acp,rawId,(acp.writeProfile||acp.enforceReadonly)&&rollbackNative!=="plan"?"default":rollbackNative,pin);const ld=acp.loadedSessions.get(rawId);ld&&(ld.appliedMode=rollbackNative),modeRestored=!0}catch{}if(modeRestored){const keepEffort=readStoredMode(rawId)?.effort;if(prevMode){const{effort:_drop,...rest}=prevMode,next={...rest,...keepEffort?{effort:keepEffort}:{}};Object.keys(next).length?sessionModes.set(rawId,next):sessionModes.delete(rawId)}else keepEffort?sessionModes.set(rawId,{effort:keepEffort}):sessionModes.delete(rawId);prevMode?.modeSource==="explicit"&&VALID_MODES.has(prevMode.requestedMode)?persistSessionMode(rawId):writePrivate(brainDirOf(rawId),SESSION_MODE,"")}}const curModel=sessionModels.get(rawId)||"";if(effortChanged||modelRestored){const ld=acp.loadedSessions.get(rawId),restoreEffort=isOrchestratorModel(curModel)?void 0:prevEffort||(effortChanged?chCat.find(entry=>entry.id===curModel)?.default_effort:void 0);if(restoreEffort){if(effortChanged||readStoredMode(rawId)?.effort!==restoreEffort)try{const res=await acp.setConfigOption(rawId,"thought_level",restoreEffort,pin);ld&&(ld.appliedEffort=restoreEffort),prevEffort?sessionModes.set(rawId,{...readStoredMode(rawId),effort:restoreEffort}):dropStoredEffort(rawId),sessionConfiguration(acp,rawId,res)}catch{}}else!prevEffort&&(ld&&(ld.appliedEffort=void 0),dropStoredEffort(rawId))}}throw err}}checkAbort(),touched&&persistPersonaSession(rawId)}finally{touched&&rt.sessionsChanged()}}
// The policy carries the conversation's frozen skill list. agy scans the shared skills again on every turn, so a
// customization directory of this conversation's own takes them out of its listing (skills.json, "exclude").
const openingRevisions = new Map();
const openingSkillsDir = (rawId) => join(policyDirOf(policyRoot, rawId), "skills");
function applyOpening(acp, rawId, { opening }, dirs) {
  if (opening) {
    // A new revision takes the current tools: loading the session again starts its MCP servers again.
    const previous = openingRevisions.get(rawId);
    if (previous !== undefined && previous !== opening.revision) acp.evictSession(rawId);
    openingRevisions.set(rawId, opening.revision);
  }
  if (!dirs.length) return; // no policy, so no frozen list in it: agy keeps listing the skills itself
  const dir = openingSkillsDir(rawId);
  if (opening) {
    const text = opening.hide_skills?.length ? JSON.stringify({ exclude: opening.hide_skills }) : "";
    if (text) {
      mkdirSync(join(dir, ".agents"), { recursive: true, mode: 0o700 });
      writeFileSync(join(dir, ".agents", "skills.json"), text);
    } else rmSync(dir, { recursive: true, force: true });
  }
  if (existsSync(dir)) dirs.push(dir);
}
// Keep the memory rule out of role templates, policy rotation and the shared workspace.
// Only the node can supply a directory. Internal continuations reuse the live session's grant.
function clearMemory(rawId) {
  memorySessions.delete(rawId);
  removePolicy(memoryRoot, rawId);
}
function applyMemory(acp, rawId, params, dirs) {
  const previous = memorySessions.get(rawId);
  // Standing memory is optional on older CLIs. Supervision still requires
  // directory support at both call sites, before reaching this function.
  const eligible = acp.supportsAdditionalDirectories && acp.isAsst && !acp.guest && !acp.inbox && !options.remoteAgent &&
    !params.guest_policy && params.origin !== INBOX_ORIGIN && params.assistant !== false &&
    !isGuestSession(rawId) && !isInboxSession(rawId);
  const memory = params.memory_dir === undefined ? previous : params.assistant === true &&
    { dir: params.memory_dir, instructions: params.memory_instructions };
  const text = eligible && memory && memoryPrompt(memory.dir, memory.instructions, AGY_RULE_MAX_BYTES);
  if (!text) {
    if (previous || params.memory_dir === "") clearMemory(rawId);
    if (previous && !acp.supportsAdditionalDirectories) acp.evictSession(rawId);
    return;
  }
  dirs.push(syncPolicy(memoryRoot, rawId, text));
  // ACP caches session/resume by directory names. Refresh the cached rules when
  // the index changes in place, even if the policy and directory list are stable.
  const digest = policyDigest(text);
  if (previous && previous.digest !== digest) acp.evictSession(rawId);
  memorySessions.set(rawId, { ...memory, digest });
}
function validateTaskInstructionsParam(params) {
  if (params?.task_instructions === void 0) return { hasTaskInstructions: !1, taskInstructions: "" };
  if (typeof params.task_instructions !== "string") {
    throw new RpcError("Task instructions must be a string", "invalid_params");
  }
  return { hasTaskInstructions: !0, taskInstructions: params.task_instructions };
}
function foldTaskFallback(prompt, rules) {
  const r = typeof rules === "string" ? rules : "";
  if (!r.trim()) return prompt || "";
  const p = typeof prompt === "string" ? prompt : "";
  if (!p.trim()) return r;
  const idx = p.lastIndexOf("\n\n<attached_images>");
  if (idx >= 0 && p.trimEnd().endsWith("</attached_images>")) {
    return `${p.slice(0, idx).trim()}\n\n${r}${p.slice(idx)}`;
  }
  return `${p.trim()}\n\n${r}`;
}
function applyTaskRules(acp, rawId, params, dirs) {
  const eligible = acp.supportsAdditionalDirectories && !acp.guest && !acp.inbox &&
    !params?.guest_policy && params?.origin !== INBOX_ORIGIN &&
    !isGuestSession(rawId) && !isInboxSession(rawId);
  if (!eligible) return;
  if (typeof params?.task_instructions === "string") {
    const prev = readPolicy(taskRulesRoot, rawId);
    if (params.task_instructions !== prev) {
      syncPolicy(taskRulesRoot, rawId, params.task_instructions);
      acp.evictSession(rawId);
    }
  }
  dirs.push(...policyDirsOf(taskRulesRoot, rawId));
}
function extraDirsFor(rawId) {
  const dirs = [];
  try {
    dirs.push(...policyDirsOf(policyRoot, rawId));
    const skills = openingSkillsDir(rawId);
    if (dirs.length && existsSync(skills)) dirs.push(skills);
    if (memorySessions.has(rawId) && !isGuestSession(rawId) && !isInboxSession(rawId))
      dirs.push(policyDirOf(memoryRoot, rawId));
    if (!isGuestSession(rawId) && !isInboxSession(rawId))
      dirs.push(...policyDirsOf(taskRulesRoot, rawId));
  } catch {}
  return dirs;
}
function requireAdditionalDirectories(acp){if(!acp.supportsAdditionalDirectories)throw new RpcError("Antigravity CLI does not support separate supervision policy directories",SUPERVISION_ERROR_CODE)}const latestRolePolicies=new Map;function rememberPolicyTemplate(policy,explicitRole=""){if(typeof policy!="string"||!policy)return;const key=policyTemplateKey(policy,explicitRole);if(!key)return;const{base}=splitPolicyNotes(policy),hash=policyDigest(base);hash&&latestRolePolicies.set(key,{policy:base,version:parsePolicyVersion(base),hash,role:typeof explicitRole=="string"?explicitRole.trim():""})}function resolveResumePolicy(rawId,prevPolicy,explicitRole=""){if(!prevPolicy)return prevPolicy;const meta=readPolicyMeta(policyRoot,rawId);if(typeof options.resolveSupervisionPolicy=="function"){const resolved=options.resolveSupervisionPolicy({sessionId:rawId,policy:prevPolicy,meta});if(typeof resolved=="string"&&resolved)return resolved}const role=(typeof explicitRole=="string"?explicitRole.trim():"")||meta?.role||"",key=meta?.key||policyTemplateKey(prevPolicy,role);if(!key)return prevPolicy;const latest=latestRolePolicies.get(key);if(!latest?.hash)return prevPolicy;const{base,suffix}=splitPolicyNotes(prevPolicy);return latest.hash!==policyDigest(base)?latest.policy+suffix:prevPolicy}function validatePolicyParam(params){if(params?.supervision_instructions===void 0)return{hasPolicy:!1,policy:""};if(typeof params.supervision_instructions!="string")throw new RpcError("Supervision policy must be a string",SUPERVISION_ERROR_CODE);return{hasPolicy:!0,policy:params.supervision_instructions}}async function loadSession(acp,rawId,cwd,servers,additionalDirectories=[],signal,pin){
  assertProfileOwner(personaSessions.get(rawId)?.channel ?? personaSessionStore.read(rawId)?.channel, acp.channelSpec);
  assertInboxAttested(acp);if(acp.isAsst)for(const pooled of acpPool.values())pooled.isSessionLoaded(rawId)&&await withAcp(pooled,()=>pooled.closeSession(rawId),!1,signal);const res=await acp.ensureSessionLoaded(rawId,cwd,servers,additionalDirectories,pin??(signal?{signal}:void 0));if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"});return sessionConfiguration(acp,rawId,res),!!res}async function rollbackUndeliveredSession(acp,rawId,{isLate=!1}={}){if(rawId){assistantWriteProfiles.delete(rawId);readonlySessions.delete(rawId);readonlyProfiles.delete(rawId);const pid=toPersonaId(rawId);if(personaSessions.has(rawId))try{persistPersonaSession(rawId,{closed:!0,deferred:!1,deferred_task_instructions:void 0})}catch{}inboxSessions.delete(rawId),guestSessions.delete(rawId),a2aTokens.delete(toPersonaId(rawId)),acp.isAsst&&rt.assistantPid(pid,0),removePolicy(policyRoot,rawId),removePolicy(taskRulesRoot,rawId),clearMemory(rawId),createdAt.delete(rawId),sessionCwds.delete(rawId),sessionModels.delete(rawId),explicitModels.delete(rawId),sessionModes.delete(rawId),sessionAvailableModes.delete(rawId),sessionWindows.delete(rawId),deferredStarts.delete(rawId),assistants.delete(pid),acpPool.sessionPools.delete(rawId),archived.add(rawId),unreadableSessions.delete(rawId),clearSummaryLag(rawId),personaSessions.delete(rawId),checkedPersonaSessions.delete(rawId),acp.evictSession(rawId);if(acp.proc&&!acp.closed){try{await acp.cancel(rawId,"startup_rollback",{source:"startup_rollback",reason:isLate?"late_aborted_start":"aborted_start",tools:0,replyChars:0})}catch{}}if(acp.proc&&!acp.closed){try{await acp.closeSession(rawId,{noSpawn:!0})}catch{}}rt.sessionsChanged()}if(isLate){if(acp.isAsst)await retireAssistantAcp(acp,void 0,"aborted_start");else await cleanupAbortedSharedAcp(acp,{retireIdle:!0})}}async function cleanupAbortedSharedAcp(acp,{retireIdle=!1}={}){if(!acp||acp.isAsst||acp.recycling)return;for(;acp.startFlights?.size>0&&!acp.startFlightState;)await Promise.all([...acp.startFlights].map(f=>f.catch(()=>{})));if(acp.recycling)return;if(!acp.proc){for(;acp.dying?.size>0;)await Promise.all([...acp.dying]);if(acp.proc||acp.recycling||acp.startFlight||acp.startFlights?.size>0||acp.startFlightState||acp.sharedSlot||acpBusy(acp,0)||acp.hasLoadedSessions()){pumpSharedStarts();return}if(acp.poolKey!==acpPool.defaultKey&&![...acpPool.sessionPools.values()].includes(acp.poolKey)){acpPool.delete(acp.poolKey,acp),clients.delete(acp),acp.closed=!0}pumpSharedStarts();return}if(retireIdle&&!acp.hasLoadedSessions()&&!acp.startFlight&&!(acp.startFlights?.size>0)&&!acp.startFlightState&&!acpBusy(acp,0)&&!sharedBusy(acp.poolKey)){retireShared(acp.poolKey,acp,"","aborted_start");if(acp.recycling)await acp.recycling}}async function openSession(acp,params,cwd,ctx,onLateSession,onCreate,startState){if(startState)startState.taskRulesFallback=!1;const signal=ctx?.signal,checkAborted=()=>{if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"})},raceAbort=p=>signal?(p.catch(()=>{}),awaitWithAbort(p,signal)):p,{policy}=validatePolicyParam(params),{taskInstructions}=validateTaskInstructionsParam(params);checkAborted(),await acp.ensureStarted(0,{signal}),checkAborted();
const verdict = compat?.currentVerdict(acp.binaryGen, acp.agentVersion || "");
if (verdict && !verdict.ok) throw incompatibleError(verdict);
policy&&(requireAdditionalDirectories(acp),splitPolicyChunks(policy));
const canMountTaskRules = !acp.guest && !acp.inbox && !params.guest_policy && params.origin !== INBOX_ORIGIN && acp.supportsAdditionalDirectories;
taskInstructions.trim() && canMountTaskRules && splitPolicyChunks(taskInstructions);
const remForNew=ctx?.remainingMs?.(),newSessionTimeout=remForNew!==void 0?Math.max(1e3,Math.min(3e4,remForNew)):3e4;
onCreate();
const res=await acp.newSession({cwd,mcpServers:[]},{timeoutMs:newSessionTimeout,signal,onLateSession}),rawId=res.sessionId;if(!rawId)throw new Error("Antigravity returned no session id");claimIndexedSession(rawId, acp.channelSpec);if(acp.enforceReadonly&&acp.readonlyProfile)rememberReadonlySession(rawId,acp.readonlyProfile);brainCandidateCache.delete(rawId),acp.isAsst&&(acp.assistantId=rawId),createdAt.set(rawId,Date.now());
    const pid = toPersonaId(rawId);
    const hasInput = !!(params.prompt || params.images?.some(img => img?.data));
    const defer = params.defer_mcp === true && hasInput;
    sessionCwds.set(rawId, cwd);
    try {
      checkAborted();if(acp.guest||params.guest_policy){if(!acp.guest||!acp.proc||!acp.proc.pid||!hasToken(params.guest_token))throw new RpcError("Guest session requires isolated worker and valid guest_token",GUEST_POLICY_ERROR_CODE);const gp=normalizeGuestPolicy(params.guest_policy),procBefore=acp.proc,pidBefore=procBefore.pid;await rt.attestGuest({session_id:pid,kind:gp.kind,tools:gp.tools,guest_token:params.guest_token,worker_pid:pidBefore},{signal});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Guest worker exited or changed during guest attestation",GUEST_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,assistants.add(pid),rt.assistantPid(pid,pidBefore),guestSessions.set(rawId,{policy:gp,rawPolicy:params.guest_policy,settingsPath:acp.inboxSettingsPath})}else if(acp.inbox||params.origin===INBOX_ORIGIN){if(!acp.inbox||!acp.proc||!acp.proc.pid||!hasToken(params.origin_token))throw new RpcError("Inbox session requires isolated worker and valid origin_token",INBOX_POLICY_ERROR_CODE);const procBefore=acp.proc,pidBefore=procBefore.pid,originToken=params.origin_token;params.origin_token="";await rt.attestOrigin({session_id:pid,origin:INBOX_ORIGIN,origin_token:originToken,worker_pid:pidBefore},{signal});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Inbox worker exited or changed during origin attestation",INBOX_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,assistants.add(pid),rt.assistantPid(pid,pidBefore),inboxSessions.set(rawId,{policy:normalizeInboxPolicy(params.inbox_policy,agyDir,home),rawPolicy:params.inbox_policy,settingsPath:acp.inboxSettingsPath})}checkAborted(),sessionConfiguration(acp,rawId,res);let extraDirs=[];if(policy&&!acp.guest){rememberPolicyTemplate(policy,params?.supervision_role);const dir=syncPolicy(policyRoot,rawId,policy,void 0,{role:params?.supervision_role});dir&&(extraDirs=policyDirsOf(policyRoot,rawId))}
      applyOpening(acp, rawId, params, extraDirs);
      applyMemory(acp, rawId, params, extraDirs);
      if (taskInstructions.trim()) {
        if (canMountTaskRules) {
          syncPolicy(taskRulesRoot, rawId, taskInstructions);
          extraDirs.push(...policyDirsOf(taskRulesRoot, rawId));
        } else if (startState) {
          startState.taskRulesFallback = true;
        }
      }
      // On split starts, send repeats the worker PID after the node records the session.
      const loadOnSend = options.verifyPersonaMcp ||
        (options.remoteAgent && acp.isAsst && !hasInput && rt.nodeHas("assistant_pids"));
      if (!defer && (!loadOnSend || acp.inbox || acp.guest)) {
        const servers = await raceAbort(mcpServersFor(pid, acp.isAsst, !!acp.guest));
        checkAborted();
        await raceAbort(loadSession(acp, rawId, cwd, servers, extraDirs, signal));
        checkAborted();
      }
      const explicitStartModel=typeof params.model=="string"&&!!params.model.trim(),startDefault=explicitStartModel?{}:resolveSettingsModel(acp,acp.channelSpec,rawId);await raceAbort(applySessionOptions(acp,rawId,{model:explicitStartModel?configuredModel(params.model,acp.channelSpec):startDefault.model,settings_model:!explicitStartModel&&!!startDefault.model,permission_mode:acp.guest||acp.enforceReadonly?"default":params.permission_mode||(acp.inbox?"default":configuredMode()),effort:params.effort,orchestrator:params.orchestrator,settings_mode:!params.permission_mode&&!acp.inbox&&!acp.guest&&!acp.enforceReadonly,readonly:params.readonly===!0,signal})),checkAborted(),defer&&deferredStarts.set(rawId,!0),rememberPersonaSession(rawId,cwd,acp,{...params.readonly===!0?{readonly:!0}:{},...startState?.taskRulesFallback&&taskInstructions.trim()&&(defer||!hasInput)?{deferred_task_instructions:taskInstructions}:{}}),checkAborted()}catch(err){throw await rollbackUndeliveredSession(acp,rawId),err}return acp.isAsst&&bindAssistant(acp,rawId),rawId}async function start(params,_onEarlyId,ctx={}){const signal=ctx?.signal,checkAborted=()=>{if(signal?.aborted)throw signal.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"})};if(want)throw new RpcError("Antigravity is restarting to apply an update; try again shortly","agy_upgrading",{delivered:"none",retryable:!0});const spec=params.channel?resolveChannel(params.channel):defaultChannel;checkAborted();await awaitWithAbort(Promise.resolve(checkCredentials(false,spec)),signal);checkAborted();const cwd=resolve(params.cwd||home),isAsst=params.assistant===!0||isAssistantDir(cwd,home,baseEnv),isInbox=params.origin===INBOX_ORIGIN,isGuest=wantGuestOf("",params.guest_policy,params.origin);if((isInbox||isGuest)&&params.enforce_readonly===!0)throw readonlyUnsupportedError("Enforced read-only cannot combine with inbox or guest isolation");const roProfile=!isInbox&&!isGuest?resolveEnforceReadonly(params,"",{requireExplicitSandbox:!0}):null,roScope=readonlyPoolScope(roProfile),boundary=roProfile?null:assistantWriteProfile(params,isAsst&&!isInbox&&!isGuest);let inboxWritten,guestWritten;if(isGuest){if(!isAsst||!hasToken(params.guest_token))throw new RpcError("Guest session requires assistant mode and a valid guest_token",GUEST_POLICY_ERROR_CODE);if(params.permission_mode&&params.permission_mode!=="default")throw modeErr(1);guestWritten=writeGuestSettings(agyDir,`guest-start-${newToken()}${newToken()}`,{channelSpec:spec,guestPolicy:params.guest_policy,home}),activeInboxSettings.add(guestWritten.policyDir)}else if(isInbox){if(!isAsst||!hasToken(params.origin_token))throw new RpcError("Inbox session requires assistant mode and a valid origin_token",INBOX_POLICY_ERROR_CODE);if(params.permission_mode==="auto"||params.permission_mode==="plan")throw modeErr();inboxWritten=writeInboxSettings(agyDir,`inbox-start-${newToken()}${newToken()}`,{channelSpec:spec,inboxPolicy:params.inbox_policy,home}),activeInboxSettings.add(inboxWritten.policyDir)}if(roProfile&&params.permission_mode&&params.permission_mode!=="default")throw new RpcError("Enforced read-only sessions only support default permission mode","modes_unsupported");let acp;try{acp=isGuest?makeAcp(!0,params.env,spec,spec.key,{guest:!0,inboxPolicyDir:guestWritten.policyDir,inboxSettingsPath:guestWritten.filePath,inboxGeminiDir:guestWritten.geminiDir,inboxAgyConfigDir:guestWritten.agyConfigDir,guestPolicyKey:JSON.stringify(guestWritten.policy),guestTools:guestWritten.policy.tools}):isInbox?makeAcp(!0,params.env,spec,spec.key,{inbox:!0,inboxPolicyDir:inboxWritten.policyDir,inboxSettingsPath:inboxWritten.filePath,inboxGeminiDir:inboxWritten.geminiDir,inboxAgyConfigDir:inboxWritten.agyConfigDir,inboxPolicyKey:JSON.stringify(inboxWritten.policy),inboxDenyPatterns:inboxWritten.policy.denyPaths}):isAsst?makeAcp(!0,params.env,spec,spec.key,{writeProfile:boundary?.profile,readonlyProfile:roProfile}):acpPool.get(spec,cwd,roProfile?{scope:roScope,readonlyProfile:roProfile}:void 0)}catch(err){const w=guestWritten||inboxWritten;if(w)activeInboxSettings.delete(w.policyDir),removeInboxSettings(agyDir,w.policyDir);throw err}if(roProfile&&acp.readonlyProfile?.key!==roProfile.key)throw readonlyUnsupportedError();!isAsst&&syncReaper();let creationAttempted = false;
const onCreate = () => { creationAttempted = true };
let createdRawId="";const startState={taskRulesFallback:!1},onLateSession=lateRawId=>{void rollbackUndeliveredSession(acp,lateRawId,{isLate:!0}).catch(()=>{})};try{const rawId=await busyCall(acp,()=>retryStaleModels(acp,()=>openSession(acp,params,cwd,ctx,onLateSession,onCreate,startState),signal),signal);createdRawId=rawId,checkAborted(),roProfile?rememberReadonlySession(rawId,roProfile):rememberAssistantWriteProfile(rawId,boundary);const pid=toPersonaId(rawId),hasInput=!!(params.prompt||params.images?.some(img=>img?.data)),deferred=deferredStarts.has(rawId),effMode=effectiveModeOf(rawId),caps=sessionCapabilitiesOf(rawId,isAsst),session={session_id:pid,started_by_persona:!0,title:basename(cwd)||displayName,cwd,status:hasInput?"working":"idle",starting:deferred||void 0,updated_at:new Date().toISOString(),rev:1,model:sessionModels.get(rawId),launcher:launcherName,effort:sessionModes.get(rawId)?.effort,agent_label:displayName,space_id:cwd,space_name:basename(cwd),permission_mode:effMode!=="default"?effMode:void 0,...caps?{capabilities:caps}:{}};if(!isAsst&&acpPool.bindSession(rawId,spec,cwd,roScope||""),hasInput&&!deferred){if(isAsst&&(await awaitWithAbort(rt.pushNow(),signal),checkAborted()),true){const startText=startState.taskRulesFallback?foldTaskFallback(params.prompt,params.task_instructions):params.prompt,sent=send({session_id:pid,text:startText,images:params.images,client_msg_id:params.client_msg_id||`start-${Date.now()}`,assistant:isAsst,mode:params.permission_mode?effMode:void 0,model:params.model,effort:params.effort,...roProfile?{enforce_readonly:!0,readonly_sandbox:roProfile.sandbox}:{},...isInbox?{origin:INBOX_ORIGIN,...params.inbox_policy?{inbox_policy:params.inbox_policy}:{}}:{},...isGuest?{guest_policy:params.guest_policy}:{},...params.orchestrator?{orchestrator:params.orchestrator}:{},...params.channel?{channel:params.channel}:{},...params.supervision_instructions!==void 0&&!isGuest?{supervision_instructions:params.supervision_instructions}:{}});signal&&sent.catch(()=>{}),await awaitWithAbort(sent,signal),checkAborted()}}else!isGuest&&refreshUsageWindows({acp});return checkAborted(),rt.sessionsChanged(),{session,...startState.taskRulesFallback?{task_instructions_fallback:!0}:{}}}catch(error){let runner;if(createdRawId){try{runner=await cancelTurn(createdRawId)}catch{}if(runner?.promise){let t;try{await Promise.race([runner.promise.catch(()=>{}),new Promise(r=>{t=setTimeout(r,500),t.unref?.()})])}catch{}finally{clearTimeout(t)}}try{await rollbackUndeliveredSession(acp,createdRawId)}catch{}}if(isAsst)await retireAssistantAcp(acp,void 0,signal?.aborted?"aborted_start":"start_failed");else{await cleanupAbortedSharedAcp(acp,{retireIdle:!!signal?.aborted});runner?.promise&&void runner.promise.catch(()=>{}).finally(()=>{void cleanupAbortedSharedAcp(acp,{retireIdle:!!signal?.aborted}).catch(()=>{})})}
if (signal?.aborted && !creationAttempted) {
  throw new RpcError("Start cancelled before session creation", signal.reason?.code || "cancelled", { delivered: "none", retryable: true })
}
throw preExecAuthError(error)}}function hasLiveWork(pid){return activeTurns.has(pid)||autonomousTurns.has(pid)}function liveTurnOf(pid){return promptTurns.get(pid)||autonomousTurns.get(pid)}function missedWake(rawId,now){const missed=missedWakes.get(rawId);if(missed?.expiresAt>now&&missed.skip)return missed;missed&&missedWakes.delete(rawId)}function isSysStep(s){return s?.type==="SYSTEM_MESSAGE"||s?.type==="CORTEX_STEP_TYPE_SYSTEM_MESSAGE"}function pushWake(turn,ts,idx){if(idx!==void 0)turn.nextStepIndex=Math.max(idx+1,turn.nextStepIndex+1);turn.liveSteps.push({step_index:turn.nextStepIndex,type:"PERSONA_AUTONOMOUS_WAKE",created_at:ts})}
function liveTurnForUpdate(acp,rawId,pid,start2=!0,toolCallId){if(stopped||archived.has(rawId)||checkTurns.has(rawId))return;const prompt=promptTurns.get(pid);if (prompt) return !prompt.cancelled && activeTurns.get(pid)?.acp === acp ? prompt : undefined;
if(activeTurns.has(pid)||rewinding.has(pid)||forking.has(pid)||cancelling.has(rawId)||!sessionCwds.has(rawId))return;const now=Date.now();let turn=autonomousTurns.get(pid);const missed=missedWake(rawId,now);if(toolCallId&&missed?.toolIds.includes(toolCallId)&&(missed.skip--,missed.toolIds=[],delete missed.observed),!turn){if(!start2)return;turn={seq:nextTurnSeq++,streamingText:"",acp},prepareLiveTurn(rawId,turn),wakeEnds.delete(rawId),turn.historySeq=turn.seq;const{base,steps,...pending}=unexportedTurns.get(rawId)??{},lastBase=turn.priorPending.at(-1)??turn.base.steps.at(-1);turn.wakeCursor={after:turn.exportedBaseMax,skip:0,pending:turn.priorPending.length?pending:void 0},turn.wakeGap=!isSysStep(lastBase),pushWake(turn,turn.startedIso),settledTurns.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),workerBgCache.delete(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),writePrivate(brainDirOf(rawId),TURN_COMPLETION,""),autonomousTurns.set(pid,turn),installCarriedRollingTail(rawId,pid,turn,sentMsgVersionOf(rawId)),installCarriedNavHighlight(rawId,pid,turn,sentMsgVersionOf(rawId)),lastPushedSeq.has(pid)||lastPushedSeq.set(pid,0),syncTranscriptAppend(rawId),clearStaleWorking(rawId),turn.ownerMarked=markLiveOwner(rawId,turn.acp?.proc?.pid),promptFailures.delete(rawId),rt.sessionsChanged(0),turn.pollTimer=setInterval(()=>pollAutonomousTurn(rawId,turn),exportPollMs),turn.pollTimer.unref?.()}return turn.lastUpdate=now,turn}function isHugeTranscript(rawId){const ver=transcriptVersion(brainDirOf(rawId),!0);return!!(ver&&ver.size>HUGE_TRANSCRIPT_READ_BYTES)}function refreshTurnExportAsync(rawId,turn,key,onDone){if(stopped||archived.has(rawId)||!turn)return;if(onDone){turn._exportRefreshWaiters??=new Map;turn._exportRefreshWaiters.set(key||onDone,onDone)}if(turn.exportRefreshFlight)return;const bDir=brainDirOf(rawId),pid=toPersonaId(rawId),p=readTranscriptAsync(bDir,!0,{priority:"normal"}).then(raw=>{if(stopped||archived.has(rawId)||liveTurnOf(pid)!==turn){turn._exportRefreshWaiters?.clear();return}if(!turn.exportCursor&&!turn.priorPending?.length&&!nativeCuts.has(rawId)&&!promptRetriesFor(rawId)&&!promptNoticesFor(rawId)&&!forkSeeds.has(rawId)&&Number.isInteger(turn.exportedBaseMax)){const baseLen=turn.base?.steps?.length??0;if(raw.steps.length>=baseLen&&(baseLen===0?turn.exportedBaseMax===-1:raw.steps[baseLen-1]?.step_index===turn.exportedBaseMax)){const deltaCount=raw.steps.length-baseLen,rawCursor=captureTranscriptCursor(raw,deltaCount,Math.max(MAX_ROLLING_WINDOW_BYTES,stepsWeightRange(raw.steps,baseLen)+64*1024));rawCursor&&!rawCursor.trailingSteps.length&&rawCursor.windowStartIndex===baseLen&&(turn.exportCursor=rawCursor,turn.exportDeltaSteps=null)}}const snap={raw,exported:exportedTranscriptOf(rawId,raw)},waiters=turn._exportRefreshWaiters?[...turn._exportRefreshWaiters.values()]:[];reconcileTurnInput(rawId,turn,snap.exported);turn._exportRefreshWaiters?.clear();for(const fn of waiters)try{fn(snap)}catch{}}).catch(()=>{turn._exportRefreshWaiters?.clear()}).finally(()=>{turn.exportRefreshFlight===p&&(turn.exportRefreshFlight=null)});turn.exportRefreshFlight=p}function pollAutonomousTurn(rawId,turn,snapshotOverride){let snapshot=snapshotOverride,baseInputs=0,fullSteps=snapshot?.exported?.steps;const retireIfIdle=()=>{if(permissionAsks.get(rawId)?.size)return!1;const now0=Date.now();if(now0-turn.lastUpdate<autonomousIdleMs)return!1;const native0=readConversationStates().get(rawId),plannerRunning0=s=>!s?.killed&&s?.status==="CASCADE_RUN_STATUS_RUNNING";if(!plannerRunning0(native0)){const missed0=missedWake(rawId,now0),cursor0=missed0??(turn.observedMissed?.observed?turn.observedMissed:turn.wakeCursor),next0=missed0??turn.wakeCursor,{observed:obs0}=cursor0;missedWakes.set(rawId,{after:obs0?.after??next0.after,pending:obs0?void 0:next0.pending,skip:(missed0?obs0?.remaining??missed0.skip:0)+1,expiresAt:now0+exportSettleTimeoutMs,toolIds:[...turn.liveToolsById.keys()]})}retireAutonomousTurn(rawId,native0);return!0};if(!snapshot){const delta=turn.liveSteps.length?pollTurnExportDeltaSync(rawId,turn):null;if(delta){const nativeNow=readConversationStates().get(rawId),plannerRunningNow=s=>!s?.killed&&s?.status==="CASCADE_RUN_STATUS_RUNNING";if(nativeNow&&!plannerRunningNow(nativeNow)&&nativeNow.step_count>turn.exportedBaseMax&&delta.steps.length>0){if(!turn.priorPending?.length){const combined=[...turn.base.steps,...delta.steps];snapshot={exported:{steps:combined,branch:turn.exportBranch,history:turn.base.history}},fullSteps=combined}else if(isHugeTranscript(rawId)){if(retireIfIdle())return;refreshTurnExportAsync(rawId,turn,"autonomous",snap=>{!stopped&&!archived.has(rawId)&&autonomousTurns.get(toPersonaId(rawId))===turn&&pollAutonomousTurn(rawId,turn,snap)});return}else snapshot=readTurnExport(rawId),fullSteps=snapshot.exported.steps}else snapshot={exported:{steps:delta.steps,branch:turn.exportBranch}},baseInputs=turn.exportBaseInputs||0}else if(isHugeTranscript(rawId)){if(retireIfIdle())return;refreshTurnExportAsync(rawId,turn,"autonomous",snap=>{!stopped&&!archived.has(rawId)&&autonomousTurns.get(toPersonaId(rawId))===turn&&pollAutonomousTurn(rawId,turn,snap)});return}else snapshot=readTurnExport(rawId),fullSteps=snapshot.exported.steps}const{exported}=snapshot;if(calibrateTurnLive(rawId,turn,exported),permissionAsks.get(rawId)?.size)return;const now=Date.now(),missed=missedWake(rawId,now);if(!missed&&turn.observedMissed?.skip&&turn.observedMissed.observed){const{after}=turn.observedMissed.observed;turn.observedMissed={after,skip:0,observed:{after,remaining:0}}}const cursor2=missed??(turn.observedMissed?.observed?turn.observedMissed:turn.wakeCursor),native=readConversationStates().get(rawId),plannerRunning=s=>!s?.killed&&s?.status==="CASCADE_RUN_STATUS_RUNNING";if(native&&!plannerRunning(native)&&native.step_count>turn.exportedBaseMax&&fullSteps){const steps=fullSteps,first=steps.findIndex((step,index)=>(step.step_index??index)>turn.exportedBaseMax);if(first>=0&&native.step_count>maxStepIndex(steps)){const{after,skip,pending}=cursor2;reconcilePendingInput(rawId,pending,exported);let remaining=skip,prior=pending;const wake=steps.findIndex((step,index)=>step.type!=="SYSTEM_MESSAGE"||(step.step_index??index)<=after||prior&&!pendingReplaced(rawId,prior,{...exported,steps:steps.slice(0,index)})?!1:(prior&&prior.seq===unexportedTurns.get(rawId)?.seq&&unexportedTurns.delete(rawId),prior=void 0,remaining--===0?!0:(cursor2.observed={after:step.step_index??index,remaining},turn.observedMissed=cursor2,!1)));let resumed=wake>=0?Math.max(first,wake+1):-1;if(wake<0&&!skip&&!cursor2.observed){if(!pending)resumed=first;else if(pending.hasReply&&turn.streamingText.trim()){let inputs=0;for(let i=0;i<steps.length-1;i++){const step=steps[i];if(explicitInput(step)&&inputs++,i>=first&&inputs===pending.inputCount&&step.type==="PLANNER_RESPONSE"&&step.status==="DONE"&&!step.tool_calls?.length&&step.content?.trim()===pending.replyText.trim()){resumed=i+1;break}}resumed>=0&&steps.slice(resumed).some(explicitInput)&&(resumed=-1)}}if(resumed>=0&&autonomousExported(turn,steps.slice(resumed))){wake<0&&(rememberObservedWake(brainDirOf(rawId),steps,resumed),pending&&pending.seq===unexportedTurns.get(rawId)?.seq&&unexportedTurns.delete(rawId)),missedWakes.delete(rawId),rememberWakeEnd(rawId,steps),retireAutonomousTurn(rawId,void 0,!0);return}}}if(syncLiveWake(rawId,toPersonaId(rawId),turn,!1,snapshot,baseInputs),now-turn.lastUpdate>=autonomousIdleMs){if(!plannerRunning(native)){const next=missed??turn.wakeCursor,{observed}=cursor2;missedWakes.set(rawId,{after:observed?.after??next.after,pending:observed?void 0:next.pending,skip:(missed?observed?.remaining??missed.skip:0)+1,expiresAt:now+exportSettleTimeoutMs,toolIds:[...turn.liveToolsById.keys()]})}retireAutonomousTurn(rawId,native)}}function matchesReply(text,step){const want2=typeof text=="string"?text.trim():"",got=typeof step?.content=="string"?step.content.trim():"";if(!want2||!got)return!1;if(got===want2)return!0;if(!step.truncated_fields?.includes("content"))return!1;const parts=step.content.split(/<truncated \d+ bytes>/);return parts.length===2&&want2.startsWith(parts[0].trimEnd())&&want2.endsWith(parts[1].trimStart())}
function pollTurnExportDeltaSync(rawId,turn){if(!turn?.exportCursor||nativeCuts.has(rawId)||promptRetriesFor(rawId)||promptNoticesFor(rawId)||forkSeeds.has(rawId))return null;const delta=readTranscriptDeltaSync(brainDirOf(rawId),!0,turn.exportCursor);if(delta.kind==="fallback")return turn.exportCursor=turn.exportDeltaSteps=null;turn.exportCursor=delta.cursor;const steps=delta.kind==="delta"?turn.exportDeltaSteps=delta.allWindowSteps:turn.exportDeltaSteps??=delta.cursor.trailingSteps.length?[...delta.cursor.windowSteps,...delta.cursor.trailingSteps]:delta.cursor.windowSteps;return{kind:delta.kind,steps}}
function publishSteeredInput(pid,turn,exportedInput,previousReply){const{input}=turn.deferredSteers[0];if(comparableInput(cleanUserText(exportedInput.content||""))!==comparableInput(input.content))return!1;const streamed=previousReply&&!turn.liveTextCommitted&&turn.streamingText.trimStart();if(streamed){const reply=previousReply.content.trim();if(reply!==streamed&&reply.startsWith(streamed))return!1;const hasPrefix=streamed.startsWith(reply);if(hasPrefix||replyMatchesStep(previousReply,streamed.trim())){const rest=hasPrefix?streamed.slice(reply.length):"";rest.trim()&&(turn.streamingText=reply),commitLiveText(pid,turn),turn.streamingText=rest,rest.trim()&&(turn.liveTextCommitted=turn.newMessage=!1,rt.stream(pid,cleanAssistantText(rest,!0)))}}return turn.deferredSteers.shift(),appendLiveInput(turn,input),!0}
function readTurnExport(rawId){const raw=readTranscript(brainDirOf(rawId),!0);return{raw,exported:exportedTranscriptOf(rawId,raw)}}
function syncLiveWake(rawId,pid,turn,resuming=!1,snapshot,baseInputs=0){if(!turn||turn.exportedBaseMax===void 0)return!1;const isPrompt=promptTurns.get(pid)===turn,ver=transcriptVersion(brainDirOf(rawId),!0)?.key,cleanKey=ver?`${ver}|${isPrompt?1:0}|${turn.inputCount??0}|${turn.priorPending?.length??0}|${turn.wakeCheckedMax??""}`:"";if(resuming&&cleanKey&&cleanKey===turn.wakeCleanKey)return!1;if(!snapshot){if(turn.liveSteps.length>0){const delta=pollTurnExportDeltaSync(rawId,turn);delta&&(snapshot={exported:{steps:delta.steps,branch:turn.exportBranch}},baseInputs=turn.exportBaseInputs||0)}if(!snapshot){if(isHugeTranscript(rawId))return refreshTurnExportAsync(rawId,turn),!1;snapshot=readTurnExport(rawId)}}const{steps}=snapshot.exported;isPrompt&&reconcileTurnInput(rawId,turn,snapshot.exported,baseInputs);const wakes=scanLiveWakes(turn,steps,isPrompt,baseInputs);if(!wakes.length){turn.wakeCleanKey=cleanKey;return!1}turn.wakeCleanKey="";let changed=!1;const reset=()=>{clearLiveText(turn),turn.activeThoughtStep=turn.liveStep=null,turn.pendingThought="",changed=!0};for(let w=0;w<wakes.length;w++){const{reply,sys,idx,hasWork,steer}=wakes[w];if(steer){if(!publishSteeredInput(pid,turn,steer,reply))break;changed=!0;continue}
    let replyPos=-1;for(let i=turn.liveSteps.length-1;i>=0;i--){const s=turn.liveSteps[i];if(s.type==="PERSONA_AUTONOMOUS_WAKE"||explicitInput(s))break;if(completedReply(s)&&matchesReply(s.content,reply)){replyPos=i;break}}const streamed=!!(turn.streamingText.trim()&&!turn.liveTextCommitted&&matchesReply(turn.streamingText,reply)),hasLiveAfter=replyPos>=0&&replyPos<turn.liveSteps.length-1;if(!(resuming||hasWork||hasLiveAfter||w<wakes.length-1))break;const ts=sys.created_at||new Date().toISOString();let endIdx=idx;for(let k=steps.indexOf(sys)+1;k>0&&k<steps.length&&isSysStep(steps[k]);k++)endIdx=steps[k].step_index??k;turn.wakeCheckedMax=endIdx,streamed?(commitLiveText(pid,turn),pushWake(turn,ts,endIdx),reset()):replyPos>=0?replyPos===turn.liveSteps.length-1?(pushWake(turn,ts,endIdx),reset()):turn.liveSteps[replyPos+1].type!=="PERSONA_AUTONOMOUS_WAKE"&&(turn.liveSteps.splice(replyPos+1,0,{step_index:turn.liveSteps[replyPos+1].step_index,type:"PERSONA_AUTONOMOUS_WAKE",created_at:ts}),markDirtySeq(pid,turn.liveSteps[replyPos+1].step_index+1),changed=!0):(resuming||hasWork||w<wakes.length-1)&&(turn.streamingText.trim()&&!turn.liveTextCommitted&&commitLiveText(pid,turn),turn.liveSteps.push({step_index:turn.nextStepIndex++,type:"PLANNER_RESPONSE",source:"MODEL",status:"DONE",created_at:reply.created_at||ts,content:reply.content}),pushWake(turn,ts,endIdx),reset())}return changed&&syncTranscriptAppend(rawId, undefined, snapshot.raw ? snapshot : undefined),changed}function autonomousExported(turn,steps){if(steps.at(-1)?.type==="ERROR_MESSAGE")return!0;const reply=turn.streamingText.trim();if(reply&&!exportedHasReply(steps,-1,reply))return!1;if(turn.liveToolsById.size>0){const calls=steps.reduce((count,step)=>count+(step.tool_calls?.length||0),0),results=steps.filter(step=>step.type==="GENERIC").length;return calls>=turn.liveToolsById.size&&results>=turn.liveSteps.filter(step=>step.type==="GENERIC").length}const thought=turn.liveSteps.findLast(step=>step.thinking)?.thinking.trim();return!!(reply||thought&&steps.some(step=>typeof step.thinking=="string"&&step.thinking.trim()===thought))}const MAX_GATE_RULE_FOLLOW_UPS=1,DEFAULT_GATE_RULE_REASON="Command blocked by Persona command policy.";function recordGateRuleDenial(live,message){if(!live)return;const reason=typeof message=="string"&&message.trim()?message.trim():DEFAULT_GATE_RULE_REASON,list=live.gateRuleDenials??=[];list.includes(reason)||list.push(reason),live.repliedAfterGateRule=!1}function formatGateRuleFollowUp(reasons){return`Persona command policy blocked the command (not a manual user rejection):\n${reasons.join("\n")}\nDo not retry the blocked command. Choose a compliant alternative or explain this restriction to the user.`}function formatGateRuleNotice(reasons){return`Command blocked by Persona policy: ${reasons.join("; ")}`}function refusalFollowUpParams(rawId,pid,refusals,{isAsst,params,acp,nonOwner}){const env=isAsst?acp?.pendingAssistantEnv||cleanEnv(params?.env)||acp?.assistantEnv:void 0,channel=params?.channel||(acp?.channelSpec&&(acp.channelSpec.key!==defaultChannel.key||acp.channelSpec.env)?acp.channelSpec:void 0),origin=params?.origin!==void 0?params.origin:acp?.inbox||isInboxSession(rawId)?INBOX_ORIGIN:void 0,inboxPolicy=params?.inbox_policy??(origin===INBOX_ORIGIN?inboxSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.inbox_policy:void 0),guestPolicy=params?.guest_policy??(acp?.guest||isGuestSession(rawId)?guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy:void 0),ro=!!(acp?.enforceReadonly||isReadonlySession(rawId)),roSandbox=params?.readonly_sandbox??acp?.readonlyProfile?.sandbox??readonlyProfiles.get(rawId)?.sandbox??rt.readonlySandbox;const body=refusals.join("\n\n"),text=nonOwner?`<persona-context kind="message-source" title="">\n{"kind":"auto-continue"}\n</persona-context>\n${body}`:body;return{session_id:pid,text,assistant:isAsst,...env?{env}:{},...channel?{channel}:{},...origin!==void 0?{origin}:{},...inboxPolicy?{inbox_policy:inboxPolicy}:{},...guestPolicy?{guest_policy:guestPolicy}:{},...ro?{enforce_readonly:!0,...validSandboxArgs(roSandbox)?{readonly_sandbox:roSandbox}:{}}:{}}}function retireAutonomousTurn(rawId,native,natural=!1,keepOwner=!1){const pid=toPersonaId(rawId),turn=autonomousTurns.get(pid);if(!turn)return!1;autonomousTurns.delete(pid),turn.releaseTranscript?.(),clearInterval(turn.pollTimer),clearTimeout(turn.thoughtTimer),turn.live?.end(),nativeWorking(native)&&markStaleWorking(rawId,native.step_count);const hasGate=!!turn.gateRuleDenials?.length,followUps=[...turn.refusals||[],...hasGate?[formatGateRuleFollowUp(turn.gateRuleDenials)]:[]],willFollowUp=natural&&!turn.pendingDetach&&followUps.length>0&&!cancelling.has(rawId)&&!activeTurns.has(pid)&&!archived.has(rawId);if(!keepOwner&&!willFollowUp&&!nativeWorking(native))clearStaleWorking(rawId);rt.streamEnd(pid);if(!stopped&&!archived.has(rawId)){withdrawPermissionAsks(rawId,"the turn ended",turn.acp),syncTranscriptAppend(rawId),bumpWatchedPoll(pid),rt.sessionsChanged(0),refreshUsageWindows({acp:acpOf(rawId)});willFollowUp&&sendTurn(refusalFollowUpParams(rawId,pid,followUps,{isAsst:turn.acp?.isAsst||isAssistant(rawId),acp:turn.acp,nonOwner:hasGate||turn.hasNonOwnerRefusal}),!0,hasGate?1:0).then(r=>r?.queued&&clearStaleWorking(rawId)).catch(err=>{log(`agy refusal note (${pid}): ${err.message}`);if(!activeTurns.has(pid)&&!autonomousTurns.has(pid))clearStaleWorking(rawId)})}return want&&setImmediate(()=>{maybeExit()}),!0}
// Reconcile a backgrounded call from the authoritative export even when ACP sends no terminal update.
// A missing or non-background sibling still has no resultStep and keeps the parent planner foreground-active.
function reconcileBackgroundLiveTools(rawId,turn,exported,steps=exported?.steps){
  if(!steps||exported?.branch!==void 0&&exported.branch!==turn.exportBranch)return;
  const byIndex=new Map;
  for(const step of steps)Number.isInteger(step?.step_index)&&byIndex.set(step.step_index,step);
  const done=status=>["DONE","FINISHED"].includes(String(status??"").trim().toUpperCase().replace(/^CORTEX_STEP_STATUS_/,""));
  const pid=toPersonaId(rawId);
  for(const ex of turn.liveToolsById?.values()??[]){
    if(ex.resultStep)continue;
    const planner=byIndex.get(ex.step.step_index);
    if(planner?.type!=="PLANNER_RESPONSE"||!done(planner.status)||planner.tool_calls?.length!==ex.step.tool_calls?.length)continue;
    const result=byIndex.get(ex.resIdx??ex.step.step_index+1+ex.idx),status=String(result?.status??"").trim().toUpperCase().replace(/^CORTEX_STEP_STATUS_/,"");
    if(result?.type!=="GENERIC"||status!=="RUNNING"||!backgroundNotice(result.content))continue;
    finishLiveTool(pid,turn,ex,{status:"in_progress",rawOutput:result.content});
  }
}
function calibrateTurnLive(rawId,turn,exported){if(!turn?.live||turn.live.closed||!Number.isInteger(turn.exportedBaseMax))return;try{let steps=exported?.steps;if(!steps&&turn.liveSteps?.length>0){const delta=pollTurnExportDeltaSync(rawId,turn);delta&&(steps=delta.steps)}if(!steps){if(isHugeTranscript(rawId)){refreshTurnExportAsync(rawId,turn);return}steps=exportedTranscriptOf(rawId).steps}reconcileBackgroundLiveTools(rawId,turn,exported,steps);if(turn.calibratedSteps?.deref()===steps)return;turn.calibratedSteps=new WeakRef(steps),turn.live.retry(turnRetryFromSteps(steps,turn.exportedBaseMax));const total=turnOutputTokensFromSteps(steps,turn.exportedBaseMax);total>0&&turn.live.calibrate(total)}catch{}}
function captureCarriedRollingTail(rawId,turn,baseRaw,base,priorPending,rawCursor){const entry=turn._preStartTail??rollingTails.get(rawId);turn._preStartTail=void 0;if(!entry||entry.live||!entry.cursor||!entry.endState||entry.sentMsgVersion!==sentMsgVersionOf(rawId)||priorPending.length||nativeCuts.has(rawId)||promptRetriesFor(rawId)||promptNoticesFor(rawId)||modeNotices.has(rawId)||forkSeeds.has(rawId)||base.history!==entry.exportedHistory||base.steps.length!==entry.meta?.count||entry.compact!==!!baseRaw.compact)return null;const ver=transcriptVersion(brainDirOf(rawId),!0);if(!ver||entry.cursor.target!==ver.target||entry.cursor.fileMeta!==ver.fileMeta||entry.cursor.receiptVersion!==ver.receiptVersion||entry.cursor.byteLength!==ver.size||!entry.cursor.metaStable&&!(rawCursor&&entry.cursor.hash===rawCursor.hash))return null;if(entry.meta.count>0){const lastBase=base.steps[base.steps.length-1];if(entry.meta.lastStep?.step_index!==lastBase?.step_index||entry.meta.lastStep?.created_at!==lastBase?.created_at)return null}return{entry,sentMsgVersion:entry.sentMsgVersion}}
function installCarriedRollingTail(rawId,pid,turn,expectedSentMsgVersion){const carried=turn._carriedTail;turn._carriedTail=void 0;if(!carried?.entry||liveOverlay(pid)!==turn||sentMsgVersionOf(rawId)!==expectedSentMsgVersion)return;const liveTr=withModeNotice(rawId,transcriptOf(rawId));if(!liveTr||liveTr.live!==turn||liveTr.immutablePrefix!==carried.entry.meta.count)return;const prev=carried.entry,base=trimTailItems(prev.items,MAX_ROLLING_TAIL_ENTRY_BYTES-4096,prev);saveRollingTail(rawId,{...base,bytes:base.bytes+4096,live:new WeakRef(turn),sentMsgVersion:expectedSentMsgVersion,history:liveTr.history,offset:liveTr.immutablePrefix,windowBaseState:prev.endState})}
function captureCarriedNavHighlight(rawId,turn,baseRaw,base,priorPending,rawCursor){const entry=turn._preStartNav??navHighlightIndexes.get(rawId);turn._preStartNav=void 0;if(!entry||entry.live||!entry.cursor||!entry.endState||entry.sentMsgVersion!==sentMsgVersionOf(rawId)||priorPending.length||nativeCuts.has(rawId)||promptRetriesFor(rawId)||promptNoticesFor(rawId)||modeNotices.has(rawId)||forkSeeds.has(rawId)||base.history!==entry.exportedHistory||base.steps.length!==entry.meta?.count||entry.compact!==!!baseRaw.compact)return null;const ver=transcriptVersion(brainDirOf(rawId),!0);if(!ver||entry.cursor.target!==ver.target||entry.cursor.fileMeta!==ver.fileMeta||entry.cursor.receiptVersion!==ver.receiptVersion||entry.cursor.byteLength!==ver.size||!entry.cursor.metaStable&&!(rawCursor&&entry.cursor.hash===rawCursor.hash))return null;if(entry.meta.count>0){const lastBase=base.steps[base.steps.length-1];if(entry.meta.lastStep?.step_index!==lastBase?.step_index||entry.meta.lastStep?.created_at!==lastBase?.created_at)return null}const diskCursor=rawCursor&&!rawCursor.trailingSteps.length&&rawCursor.windowStartIndex===entry.meta.count?rawCursor:null;return{entry,sentMsgVersion:entry.sentMsgVersion,diskCursor}}
function installCarriedNavHighlight(rawId,pid,turn,expectedSentMsgVersion){const carried=turn._carriedNav;turn._carriedNav=void 0;if(!carried?.entry||liveOverlay(pid)!==turn||sentMsgVersionOf(rawId)!==expectedSentMsgVersion)return;const liveTr=withModeNotice(rawId,transcriptOf(rawId));if(!liveTr||liveTr.live!==turn||liveTr.immutablePrefix!==carried.entry.meta.count)return;const prev=carried.entry,flat=flattenNavHighlightEntry(prev),diskCursor=carried.diskCursor;saveNavHighlightIndex(rawId,{live:new WeakRef(turn),sentMsgVersion:expectedSentMsgVersion,history:liveTr.history,offset:liveTr.immutablePrefix,modeNotice:modeNotices.get(rawId)||null,windowBaseState:prev.endState,endState:prev.endState,baseEvents:flat.events,baseAnswers:flat.answers,baseRelevantToolUseIds:flat.relevantToolUseIds,baseItemSeqById:flat.itemSeqById,baseToolUseById:flat.toolUseById,baseTurnAnswers:flat.turnAnswers,baseBytes:flat.bytes,baseToSeq:prev.toSeq,cursor:diskCursor,verified:diskCursor?diskCursor.unverifiedAppends===0:!1,revisionRecord:prev.revisionRecord,windowEvents:[],windowAnswers:[],windowRelevantToolUseIds:new Set,windowItemSeqById:new Map,windowToolUseById:new Map,windowReplacesPriorNarration:!1,endTurnAnswers:flat.turnAnswers,windowBytes:0,windowBaseMeta:prev.meta,meta:prev.meta,toSeq:prev.toSeq,branch:prev.branch,revision:prev.revision,compact:prev.compact,exportedHistory:prev.exportedHistory,sourceRevision:prev.sourceRevision,bytes:4096+flat.bytes})}
// Where an autonomous wake's own steps begin. A wake is noticed from its first update, but Antigravity can already
// have written some or all of its answer by then. Those steps must be cut from the history baseline: counted as
// history, the runtime waits for steps that never come and shows working until the idle limit. The boundary is the
// completed reply that ended the previous turn (the turn-completion marker) or the previous wake (remembered stamp).
// Finish notices and compaction checkpoints before the command stay with the history.
function wakeStart(rawId,{steps,history}){
 let start=steps.length;
 for(let i=steps.length-1;i>=0&&!explicitInput(steps[i]);i--){
  if(completedReply(steps[i])&&(wakeEnds.get(rawId)===stepStamp(steps[i])||readTurnCompletion(rawId,()=>turnCompletionEvidence(history,steps[i]))==="done"))return start;
  if(!isSysStep(steps[i])&&steps[i].type!=="CHECKPOINT")start=i
 }
 return steps.length
}
function stepStamp(step){return `${step.step_index}|${step.created_at}`}
function rememberWakeEnd(rawId,steps){const last=lastRelevantStep(steps);if(last&&completedReply(last))putLru(wakeEnds,rawId,stepStamp(last),512)}
function prepareLiveTurn(rawId,turn){turn.releaseTranscript=protectActiveTranscript(brainDirOf(rawId));const baseRaw=readTranscript(brainDirOf(rawId),!0);let base=exportedTranscriptOf(rawId,baseRaw);const wakeAt=turn.userText===void 0?wakeStart(rawId,base):base.steps.length,wakeEarly=wakeAt<base.steps.length;if(wakeEarly){base={...base,steps:base.steps.slice(0,wakeAt)};const projection=projections.get(rawId);if(projection&&projection.lastFull!==void 0){projection.token=projection.next??newToken(),projection.next=void 0,projection.rotateReason="wake-steps-shown",projection.rotateDetail="",projectionHandoffs.delete(rawId);writePrivate(brainDirOf(rawId),HISTORY_EPOCH,projection.token)&&(projection.file=projection.token)}}const curMax=maxStepIndex(base.steps),previous=promptFailures.get(rawId);turn.previousDeadline=previous?.deadlineIndex!==void 0&&previous.input===inputKey(rawId,base)&&!completedReply(lastRelevantStep(base.steps,previous.deadlineIndex-1)??{});let pending=unexportedTurns.get(rawId);pending&&pendingReplaced(rawId,pending,base,curMax)&&(unexportedTurns.delete(rawId),pending=void 0);const priorPending=pending?.steps??[],rawCursor=!wakeEarly&&!nativeCuts.has(rawId)&&!promptRetriesFor(rawId)&&!promptNoticesFor(rawId)&&!forkSeeds.has(rawId)?captureTranscriptCursor(baseRaw,0,0):null;turn._carriedTail=captureCarriedRollingTail(rawId,turn,baseRaw,base,priorPending,rawCursor);turn._carriedNav=captureCarriedNavHighlight(rawId,turn,baseRaw,base,priorPending,rawCursor);const baseMax=maxStepIndex([...base.steps,...priorPending]);turn.base=priorPending.length?pending.base:base,Object.assign(turn,captureTurnInputCursor(base,curMax,pending?.inputCount)),turn.priorPending=priorPending;
  const bg = backgroundTasks(rawId, base.steps);
  turn.hadBackground = bg.running.length > 0;
  if (turn.compaction && !turn.hadBackground) {
    turn.hadWorkingChild = [...bg.invokedSubagents.keys()].some(id => nativeWorking(nativeStateOf(id)));
  }
  turn.historySeq=priorPending.length?pending.seq:turn.seq,turn.baseMaxSeq=stepsMaxSeq(turn.base.steps),turn.baseMaxIndex=baseMax,turn.nextStepIndex=baseMax+1,turn.startedIso=new Date().toISOString(),pending&&typeof turn.userText=="string"&&(turn.latestInput=capturePendingInput(turn,pending)),turn.liveSteps=[],turn.liveTextCommitted=!1,turn.activeThoughtStep=turn.liveStep=null,turn.pendingThought="",turn.liveToolsById=new Map,turn.nextToolNum=0,turn.exportCursor=rawCursor&&!rawCursor.trailingSteps.length&&(rawCursor.windowBaseStepIndex===curMax||curMax===-1&&rawCursor.windowStartIndex===0)?rawCursor:null,turn.live=trackTurnLive(toPersonaId(rawId),Date.parse(turn.startedIso)||Date.now())}
function trackTurnLive(pid,startedAtMs){return createTurnLiveTracker({startedAtMs,throttleMs:options.liveThrottleMs,heartbeatMs:options.liveHeartbeatMs,isWatching:()=>rt.watching(pid),onEmit:live=>rt.live(pid,live)})}

  // Apply the pure turn-machine's IO directives for a cycle reset/reopen. The machine
  // decides *which* residue a transition clears; this executor touches the runtime's
  // maps, completion marker and live tracker. Only the directives emitted by the steer
  // and foreground-reopen transitions flow through this applier.
  function applyCycleEffects(rawId, pid, turn, effects) {
    for (const effect of effects) {
      switch (effect) {
        case "clearSettledTurn":
          settledTurns.delete(rawId);
          break;
        case "clearCompletionMarker":
          writePrivate(brainDirOf(rawId), TURN_COMPLETION, "");
          break;
        case "clearBackgroundSettleCache":
          turn.settledBackground = undefined;
          break;
        case "commitLiveText":
          commitLiveText(pid, turn);
          turn.streamingText = "";
          break;
        case "rebuildLiveTracker":
          turn.live = trackTurnLive(pid, Date.now());
          break;
        case "clearStaleWorking":
          clearStaleWorking(rawId);
          break;
        case "markLiveOwner":
          turn.ownerMarked = markLiveOwner(rawId, activeTurns.get(pid)?.acp?.proc?.pid);
          break;
        case "clearPromptFailures":
          promptFailures.delete(rawId);
          break;
        case "sessionsChanged":
          rt.sessionsChanged(0);
          break;
        default:
          break;
      }
    }
  }

function markForeground(rawId,pid,turn,at=workClock(),work=!0){if(turn.foregroundAt===void 0||turn.cancelled)return;const effects=markForegroundActivity(turn,at,work);turn.workProbed=!1,applyCycleEffects(rawId,pid,turn,effects)}
function liveUserInput(content,clientMsgId,createdAt,images){return{type:"USER_INPUT",source:"USER_EXPLICIT",status:"DONE",created_at:createdAt,content,client_msg_id:clientMsgId,...images.length?{media:images.map(({mimeType,data})=>({mime_type:mimeType,data}))}:{}}}
function appendLiveInput(turn,input){turn.activeThoughtStep=turn.liveStep=null;turn.pendingThought="";input.step_index=turn.nextStepIndex++;turn.liveSteps.push(input)}
function finishSteerInputs(rawId,pid,turn){if(!turn.deferredSteers?.length)return!1;syncLiveWake(rawId,pid,turn);if(!turn.deferredSteers.length)return!1;commitLiveText(pid,turn);for(const{input}of turn.deferredSteers)appendLiveInput(turn,input);return!0}function clearSessionReadFlights(rawId){for(const k of itemsFlights.keys())k.startsWith(`${rawId}:`)&&itemsFlights.delete(k);for(const k of prepareFlights.keys())k.startsWith(`${rawId}:`)&&prepareFlights.delete(k);cursorFlights.delete(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId)}function beginLiveTurn(rawId,pid,turn,images){missedWakes.delete(rawId),clearExportPoll(rawId),!turn.startedIso&&prepareLiveTurn(rawId,turn);let bumpedSent=!1,evictedOwnSent=!1;if((turn.userText||images.length)&&(appendLiveInput(turn,liveUserInput(turn.userText,turn.clientMsgId,turn.startedIso,images)),turn.clientMsgId)){for(sentMsgIds.set(`${rawId}:${turn.inputCount}`,{text:comparableInput(turn.userText),clientMsgId:turn.clientMsgId});sentMsgIds.size>512;){const oldest=sentMsgIds.keys().next().value;oldest.startsWith(`${rawId}:`)&&(evictedOwnSent=!0),sentMsgIds.delete(oldest)}bumpSentMsgVersion(rawId),bumpedSent=!0}evictedOwnSent&&(turn._carriedTail=void 0,turn._carriedNav=void 0);const expectedSentVer=turn._carriedTail?turn._carriedTail.sentMsgVersion+(bumpedSent?1:0):-1,expectedNavSentVer=turn._carriedNav?turn._carriedNav.sentMsgVersion+(bumpedSent?1:0):-1;promptFailures.delete(rawId),promptTurns.set(pid,turn),clearSessionReadFlights(rawId),expectedSentVer>=0&&installCarriedRollingTail(rawId,pid,turn,expectedSentVer),expectedNavSentVer>=0&&installCarriedNavHighlight(rawId,pid,turn,expectedNavSentVer),rt.streamEnd(pid),syncTranscriptAppend(rawId),rt.sessionsChanged(0)}
  function promptRetriesFor(rawId) {
    const existing = promptRetries.get(rawId);
    if (existing) return existing;
    if (loadedPromptRetryIds.has(rawId)) return undefined;
    loadedPromptRetryIds.add(rawId);
    const loaded = readPromptRetries(brainDirOf(rawId));
    if (!loaded.length) return undefined;
    promptRetries.set(rawId, loaded);
    return loaded;
  }

  function promptNoticesFor(rawId) {
    const receipts = promptNotices.get(rawId);
    if (receipts) return receipts;
    if (loadedPromptNoticeIds.has(rawId)) return undefined;
    loadedPromptNoticeIds.add(rawId);
    const loaded = readPromptNotices(brainDirOf(rawId));
    if (!loaded.size) return undefined;
    promptNotices.set(rawId, loaded);
    return loaded;
  }
  function rememberPromptNotice(rawId, turn, text, error) {
    const input = turn.liveSteps[0];
    if (input?.type !== "USER_INPUT") return false;
    const notice = { text, ts: new Date().toISOString(), ...(error !== undefined ? { error } : {}) };
    const receipts = new Map(promptNoticesFor(rawId));
    receipts.set(turn.inputCount, {
      startedAt: Date.parse(turn.startedIso),
      textHash: promptTextDigest(comparableInput(turn.userText)),
      notice,
    });
    promptNotices.set(rawId, receipts);
    loadedPromptNoticeIds.add(rawId);
    try { ensureBrainDir(rawId); } catch {}
    writePromptNotices(brainDirOf(rawId), receipts);
    turn.liveSteps[0] = copyStepSymbols(input, { ...input, prompt_notice: notice });
    return true;
  }
function withPromptNotices(rawId,steps){const receipts=promptNoticesFor(rawId);if(!receipts)return steps;let inputs=0,out=null;for(let i=0;i<steps.length;i++){const step=steps[i];if(!explicitInput(step))continue;const receipt=receipts.get(++inputs);if(!receipt||!atOrAfter(Date.parse(step.created_at),receipt.startedAt)||Date.parse(step.created_at)>Date.parse(receipt.notice.ts)||promptTextDigest(comparableInput(cleanUserText(step.content)))!==receipt.textHash)continue;let cached=promptNoticeStepCache.get(step);(!cached||cached.notice!==receipt.notice)&&(cached={notice:receipt.notice,step:copyStepSymbols(step,{...step,prompt_notice:receipt.notice})},promptNoticeStepCache.set(step,cached)),(out||(out=steps.slice()))[i]=cached.step}return out||steps}function send(params){return sendTurn(params.native_channel ? {...params, channel: defaultChannel} : params,!1)}function prepareEntry(rawId, pid, params, preserveLatest = false, policyFollowUpCount = 0) {
  brainCandidateCache.delete(rawId);if(rewinding.has(pid))throw new RpcError("The conversation is being rewound","rewind_busy");if(forking.has(pid))throw new RpcError("The conversation is being forked","fork_turn_running");if(archived.has(rawId))throw new Error("Antigravity session is closed");if(unreadableSessions.has(rawId)){const states=readConversationStatesChecked(),statesFailed=summaryReadFailure.count>0,unreadable=checkUnreadable(rawId,states,statesFailed);if(unreadable&&!statesFailed&&statPresence(join(conversationDir(rawId),"conversations",`${rawId}.db`))>=0)throw new RpcError(unreadable.msg,"not_found",{delivered:"none",reason:"session_unreadable",retryable:!1})}const cwd=sessionCwds.get(rawId)||home,isAsst=isAssistant(rawId,params.assistant,cwd),runner=activeTurns.get(pid),release=released(runner?.turn)||runner?.waiting&&!runner.finishPending;if(params.origin===INBOX_ORIGIN&&!isAsst)throw new RpcError("Inbox session requires assistant mode",INBOX_POLICY_ERROR_CODE);const wantGuest=wantGuestOf(rawId,params.guest_policy,params.origin);if(wantGuest&&!isAsst)throw new RpcError("Guest session requires assistant mode",GUEST_POLICY_ERROR_CODE);if(wantGuest&&params.mode&&params.mode!=="default")throw modeErr(1);if((isAsst&&!isAssistant(rawId)||params.origin!==void 0&&(params.origin===INBOX_ORIGIN)!==isInboxSession(rawId)||params.guest_policy!==void 0&&!isGuestSession(rawId)||params.restart_worker===!0)&&!release&&(hasLiveWork(pid)||isNativeBusy(rawId)))throw new RpcError("Antigravity session is busy","busy");const{hasPolicy,policy:requestedPolicy}=validatePolicyParam(params);let prevPolicy="";try{prevPolicy=readPolicy(policyRoot,rawId)}catch(err){if(hasPolicy||personaSessions.has(rawId))throw new RpcError(`Failed to read supervision policy: ${err.message}`,SUPERVISION_ERROR_CODE)}const expectedPolicy=personaSessions.get(rawId)?.supervision_policy;if(!hasPolicy&&expectedPolicy&&policyHash(prevPolicy)!==expectedPolicy)throw new RpcError("The persisted supervision policy changed; the node must supply the current policy",SUPERVISION_ERROR_CODE);const nextPolicy=hasPolicy?requestedPolicy:resolveResumePolicy(rawId,prevPolicy,params?.supervision_role);hasPolicy&&requestedPolicy&&rememberPolicyTemplate(requestedPolicy,params?.supervision_role);if(hasPolicy&&nextPolicy!==prevPolicy&&!release&&(hasLiveWork(pid)||isNativeBusy(rawId)))throw new RpcError("Wait for the current turn to finish before changing supervision policy","busy");const wantInbox=params.origin===INBOX_ORIGIN||isInboxSession(rawId),roProfile=wantGuest||wantInbox?(params.enforce_readonly===!0?(()=>{throw readonlyUnsupportedError("Enforced read-only cannot combine with inbox or guest isolation")})():null):resolveEnforceReadonly(params,rawId,{requireExplicitSandbox:!1});if(roProfile&&params.mode&&params.mode!=="default")throw new RpcError("Enforced read-only sessions only support default permission mode","modes_unsupported");roProfile?rememberReadonlySession(rawId,roProfile):rememberAssistantWriteProfile(rawId,assistantWriteProfile(params,isAsst&&!wantGuest&&!wantInbox));isAsst||markPersonaDriven(rawId),retireAutonomousTurn(rawId,void 0,!1,!0);const entry={params,cwd,isAsst,readonlyProfile:roProfile,envSeq:isAsst&&envKey(params.env)?++envSeq:0,hasPolicy,prevPolicy,nextPolicy,preserveLatest,policyFollowUpCount,queueText:params.text||"",images:Array.isArray(params.images)?params.images.filter(img=>typeof img?.data=="string"&&img.data).map(img=>({mime:img.media_type||img.mime||"image/png",data:img.data})):[]};
  if (profileChannelOf(rawId) || profileIdOf(params.channel?.id) || params.channel?.migrate === true) sessionChannel(rawId, params.channel, { markLatest: false });
  return entry;
}
function idleSendFailure() {
  return new RpcError("The task is no longer idle on this worker. The message was not sent.", "compact_failed", { delivered: "none" });
}
// A runtime socket outlives its ACP children. Pin both the process and the
// loaded record. Only our own in-place MCP refresh may replace that record.
const compactProofs = new WeakMap();
function pinIdleTask(rawId, pid, params) {
  const worker = acpOf(rawId), expectedProc = worker?.proc;
  let loaded = worker?.loadedSessions.get(rawId);
  const current = () => !!expectedProc && !stopped && !archived.has(rawId) && acpOf(rawId) === worker &&
    !worker.closed && worker.ready && worker.proc === expectedProc && worker.isSessionLoaded(rawId) &&
    worker.loadedSessions.get(rawId) === loaded && !worker.recycling && !staleReason(worker);
  const assertLoaded = () => {
    if (!current()) throw idleSendFailure();
  };
  if (!current() || options.remoteAgent || worker.isAsst || params.assistant || params.restart_worker ||
      hasLiveWork(pid) || queueHead(pid) || nativeCuts.has(rawId) || permissionAsks.get(rawId)?.size || pendingModels.waiting(rawId) ||
      !isPersonaManaged(rawId, rawNativeStateOf(rawId)) || isNativeBusy(rawId) || params.require_compaction_generation &&
      compactProofs.get(loaded) !== params.require_compaction_generation) throw idleSendFailure();
  return {
    worker, expectedProc, current, assertLoaded,
    renewMcp: !!params.require_compaction_generation,
    onRefresh: record => { loaded = record; },
  };
}
// Only local refusals before input handoff can supply a missing receipt. Policy
// helpers also run outside session.send, where they cannot attest delivery.
function preExecSendError(error) {
  if (!(error instanceof RpcError) || !error.code || error.data !== undefined) return error;
  const retryable = ["busy", "rewind_busy", "fork_turn_running", "write_boundary"].includes(error.code);
  return new RpcError(error.message, error.code, { delivered: "none", retryable });
}
function beforeInput(check) {
  try { return check(); } catch (error) { throw preExecSendError(error); }
}
async function sendTurn(params, preserveLatest = false, policyFollowUpCount = 0) {
  const rawId = beforeInput(() => ownedId(params.session_id)), pid = toPersonaId(rawId);
  checkQueue(rawId);
  // Only a journaled relay with a resume key can be replayed via Send Now after restart.
  // The other saved inputs are visible for editing but need the sender to supply fresh context.
  const queuedReceipt = () => {
    const replayable = params.once_id && queuedInputs.state(rawId)?.inputs.some(input =>
      input.onceId === params.once_id && !input.dispatch && input.resumeKey &&
      input.resumeKey !== RESUME_REVIEW_KEY && input.resumeKey !== RESUME_REVIEW_ORCH_KEY);
    return replayable ? { queued: true, queued_durable: true } : { queued: true };
  };
  switch (queuedInputs.lookup(rawId, params.client_msg_id, params.once_id)) {
    case "waiting": return queuedReceipt();
    case "uncertain": throw queueRejected(pid, "send", "pending_dispatch", unconfirmedQueue());
    case "confirmed": return {};
    case "dismissed": throw new RpcError("conversation input dismissed", "input_dismissed", { delivered: "none" });
    case "withdrawn": throw new RpcError("request cancelled", "cancelled");
  }
  // Not for a conversation an agy CLI has open (#13451), before it is queued or recovered.
  const cliCheck = refuseCliOpen(rawId);
  if (cliCheck) await cliCheck;
  const onlyRunning = params.compaction_generation || params.require_idle || params.require_compaction_generation;
  if (!onlyRunning && detectStuckIdleSession(rawId)) await recoverStuckIdleSession(rawId, "send");
  const pin = onlyRunning ? pinIdleTask(rawId, pid, params) : undefined;
  const entry = beforeInput(() => prepareEntry(rawId, pid, params, preserveLatest, policyFollowUpCount));
  if (pin) entry.pin = pin;
  entry.at = Date.now(), entry.timing = {};
  const runner = activeTurns.get(pid), waiting = queueHead(pid);
  if (runner || waiting) {
    const queue = queuedTurns.get(pid) ?? [];
    const release = released(runner?.turn) || runner?.waiting && !runner.finishPending;
    const duplicate = (params.client_msg_id && queue.find(item => item.params.client_msg_id === params.client_msg_id)) ||
      (params.once_id && queue.find(item => item.params.once_id === params.once_id));
    if (duplicate) {
      duplicate.input ??= acceptedInput(rawId, duplicate);
      replaceQueue(pid, queue);
      return queuedReceipt();
    }
    // A queued receipt hands ownership to this companion. Refuse known mismatches
    // before a journal entry, steer, or interruption, but only after deduplication.
    if (params.orchestrator) beforeInput(() => checkOrchestrator(params, true));
    if (runner?.turn) runner.turn.hasLaterInput = true;
    entry.envSeq && noteEnv(runner?.acp || assistantAcps.get(rawId), params.env, entry.envSeq);
    if (runner && !waiting && !release && (params.steer === true || runner.turn?.compactionContinued) &&
        steerEligible(rawId, runner, entry)) {
      if (runner.steer) return runner.steer(entry), {};
      if (runner.setupPending) return runner.pendingSteers.push(entry), {};
    }
    const ready = release && !waiting && promiseForEntry(entry);
    if (!ready) {
      entry.input = acceptedInput(rawId, entry);
      if (params.once_id) entry.input.waitingOnly = true;
    }
    const autoDrain = !runner && waiting?.parkedBeforeWrite && !waiting.recovered && !hasLiveWork(pid) && !isNativeBusy(rawId);
    replaceQueue(pid, [...queue, entry]);
    if (autoDrain) {
      const first = shiftQueue(pid, waiting);
      first.fromQueue = true;
      first.continuation = undefined;
      first.steerFailed = false;
      startQueue(rawId, pid, first, true);
    } else {
      runner?.nativePrompt?.wake();
      rt.sessionsChanged(0);
    }
    return ready || queuedReceipt();
  }
  const started = startQueue(rawId, pid, entry);
  // A pinned request only resolves on the actual ACP write.
  if (pin) return started.catch(() => { throw idleSendFailure(); });
  return started;
}
function startQueue(rawId, pid, entry, detach = false) {
  const ready = detach ? undefined : promiseForEntry(entry), started = {};
  activeTurns.set(pid, started);
  started.promise = runQueue(rawId, pid, started, entry);
  rt.sessionsChanged(0);
  return ready;
}
// A send's marks on its way to agy, in ms after the companion had it (entry.at): the runtime SDK passes them on
// with session.send's answer, for the node's span of the send (#36136). The last, ready, is the answer; sendTiming
// answers with a copy, so later marks do not change what was sent.
function markEntry(entry,key){entry.timing&&(entry.timing[key]=Date.now()-entry.at)}
function sendTiming(entry){return markEntry(entry,"ready"),entry.timing&&{timing:{...entry.timing}}}
function promiseForEntry(entry) {
  // A message belongs to the one who waits for this answer, or to the queue. Once answered it has no resolve and reject any
  // more. refused: its sender heard that it was not sent, so it never goes out later. One with an input was in the queue
  // before, and only Send now hears this answer.
  return new Promise((resolve, reject) => {
    let open = true;
    const answer = (settle, refused) => value => {
      if (!open) return;
      open = false;
      entry.resolve = entry.reject = undefined;
      entry.refused = refused && !entry.input;
      settle(value);
    };
    Object.assign(entry, { resolve: answer(resolve, false), reject: answer(reject, true) });
  });
}
function queuedPromptBusy(reason = "background_tasks") { // #32474: background work holds the request open, no room
  return new RpcError("Antigravity session is busy", "busy", { delivered: "none", reason, retryable: true });
}
function hasActiveBackgroundWork(rawId, acp) {
  if (!acp?.proc || !acp.isSessionLoaded(rawId)) return false;
  if (permissionAsks.get(rawId)?.size || autonomousTurns.has(toPersonaId(rawId))) return true;
  if (profileIdOf(acp.channelSpec.id) ? profileSummaryFailures.has(acp.channelSpec.id) : summaryReadFailure.count > 0) return true;
  const states = readConversationStates();
  const bg = backgroundTasks(rawId, exportedTranscriptOf(rawId).steps);
  return work.protectsWorker(acp, rawId, states, bg, false);
}
function markUndeliveredHead(pid, entry) { // Not a failed turn. The hub keeps a refused Persona message (as for Claude)
  if (entry.isAsst && entry.reject) shiftQueue(pid, entry);
  entry.reject?.(queuedPromptBusy());
  entry.refused = false; // if it stays, the queue has it
  rt.sessionsChanged(0);
}
// Compaction invalidation is deferred while the native PromptSession stays open so a live continuation can still
// verify MCP. Run it once the prompt closes, before the first independent turn, and on queue teardown.
function flushDeferredMcpInvalidation(runner, rawId) {
  if (runner.invalidateMcpOnClose) {
    runner.invalidateMcpOnClose = false;
    runner.acp?.invalidateMcp(rawId);
  }
}
// A turn's setup refused for good before anything reached Antigravity (definiteRefusal: channel_required, #36759)
// refuses every queued input that would set up the same way, those without a channel of their own. They all leave
// the queue at once, each answered with the same refusal, so a backlog costs one turn setup. Going through them one
// setup at a time ran a conversation's 103 queued inputs back to back and the runtime out of heap (#37348). An input
// that brings its own channel stays and goes on. Holding any of them would stall the queue behind them and could
// deliver them later behind the hub's back; the row's turn error says why (promptFailures).
function refuseQueued(rawId, pid, head, error) {
  const queue = queuedTurns.get(pid) ?? [];
  const refused = queue.filter(entry => !entry.continuation && !entry.params?.channel);
  const held = !!head.input && !head.continuation && queuedInputs.contains(rawId, head.input);
  if (!held && !refused.length) return;
  queuedTurns.set(pid, held ? [head, ...queue] : queue);
  replaceQueue(pid, queue.filter(entry => !refused.includes(entry)));
  for (const entry of refused) {
    entry.reject?.(error);
  }
  if (!stopped) promptFailures.set(rawId, { input: inputKey(rawId), fields: { turn_error: error.message, turn_error_after_work: false } });
  log(`agy queue refused for good (${pid}): ${refused.length + (held ? 1 : 0)} input(s)`);
  rt.sessionsChanged(0);
}
async function runQueue(rawId, pid, runner, entry) {
  const abandoned = () => stopped || runner.parkQueue || archived.has(rawId) || unreadableSessions.has(rawId);
  try {
    while (entry) {
      let refusal;
      try {
        // only with a change waiting: an await here would move the setup window steers land in
        if (!entry.pin && !entry.continuation && pendingModels.waiting(rawId)) await applyPendingBeforeTurn(rawId, entry);
        await runTurn(rawId, pid, runner, entry);
      } catch (error) {
        entry.reject?.(error);
        if (!error.acpFailureLogged) log(`agy prompt setup failed (${pid})`);
        if (definiteRefusal(error)) refusal = error;
      }
      if (refusal && !runner.turn?.written && !stopped && !archived.has(rawId)) {
        refuseQueued(rawId, pid, entry, refusal);
      } else if (runner.turn?.cutFor && !runner.turn.written && !runner.turn.discardPending && !stopped && !archived.has(rawId) && sendable(entry) &&
          !entry.refused && !entry.pin && (entry.input ? queuedInputs.contains(rawId, entry.input) : !entry.params.silent_compaction) && (entry.queueText || entry.images.length)) {
        // Send now cut the turn before anything was written. Not one whose sender heard that it failed, and nothing of the runtime's own.
        putBack(pid, runner.turn, [entry]);
      } else if (entry.input && !entry.continuation && !runner.turn?.written && !stopped &&
          !archived.has(rawId) && queuedInputs.contains(rawId, entry.input)) {
        // A synthetic echo can precede setup. Park an unacknowledged head ahead of
        // the tail, even if the write failed after reaching ACP.
        queuedTurns.set(pid, [entry, ...(queuedTurns.get(pid) ?? [])]);
        entry.parkedBeforeWrite = sendable(entry);
        break;
      }
      if (abandoned()) break;
      if (queueHead(pid) && repeatedStreamTimeout(exportedTranscriptOf(rawId).steps, runner.turn?.exportedBaseMax)) {
        log(JSON.stringify({
          event: "agy_queue_paused",
          session: rawId,
          reason: "repeated_stream_timeout",
          queued: queuedTurns.get(pid)?.length ?? 0,
        }));
        break;
      }
      const done = runner.turn;
      const ran = entry;
      const chooseFollowUp = () => {
        if (!done || done.yielded || done.cancelled || done.pendingDetach || done.failed || cancelling.has(rawId)) return;
        const usedPolicy = ran.policyFollowUpCount || 0;
        const canPolicy = !!done.gateRuleDenials?.length && usedPolicy < MAX_GATE_RULE_FOLLOW_UPS;
        const followUps = [...done.refusals || [], ...canPolicy ? [formatGateRuleFollowUp(done.gateRuleDenials)] : []];
        if (followUps.length) return { params: refusalFollowUpParams(rawId, pid, followUps, { isAsst: ran.isAsst, params: ran.params, acp: runner.acp, nonOwner: canPolicy || done.hasNonOwnerRefusal }), envSeq: runner.acp?.pendingAssistantEnv ? ++envSeq : ran.envSeq, cwd: ran.cwd, isAsst: ran.isAsst, hasPolicy: false, prevPolicy: ran.nextPolicy, nextPolicy: ran.nextPolicy, preserveLatest: true, policyFollowUpCount: usedPolicy + (canPolicy ? 1 : 0), queueText: "", images: [] };
      };
      let followUp = chooseFollowUp();
      const head = () => {
        const first = queueHead(pid);
        if (first?.recovered) return;
        return (!done?.cancelled && followUp) || first;
      };
      const native = runner.nativePrompt;
      if (done?.cancelled) native?.settle(false);
      if (native?.open || head()) syncTranscriptAppend(rawId);
      const nextOptions = {
        abandoned,
        ready: () => !runner.finishPending || released(done) || done.cancelled || done.cancelUnconfirmed || !runner.acp.proc,
        compatible: head => handoffEligible(rawId, runner, head),
        timeoutMs: interruptSettleMs,
        expired: head => {
          if (runner.waiting && native?.open && detectStuckIdleSession(rawId, runner.acp)) {
            void recoverStuckIdleSession(rawId, "queue_expired", { acp: runner.acp });
            return;
          }
          if (runner.waiting && native?.open && nextOptions.ready() && !head.reject && !handoffEligible(rawId, runner, head) &&
              !hasActiveBackgroundWork(rawId, runner.acp)) {
            runner.acp?.cancel(rawId, "idle_prompt_close").catch(() => {});
            native.settle(false);
            return;
          }
          // One that stays in this runtime's own queue is looked at again once its model yields. A timer can be early by
          // less than a millisecond, and nothing would look again after that.
          setTimeout(() => native?.wake(), Math.max(0, runner.heldSince + modelYieldMs - workClock()) + 50).unref?.();
          markUndeliveredHead(pid, head);
        },
      };
      runner.heldSince ??= workClock();
      for (;;) {
        runner.waiting = !!native?.open;
        do {
          entry = runner.waiting ? await native.next(head, nextOptions) : head();
          // Queue edits can arrive while the scheduler awaits the native request.
        } while (!abandoned() && entry !== head());
        runner.waiting = false;
        const finish = runner.finishPending;
        runner.finishPending = undefined;
        if (finish) { // the turn may have gone on after it was settled: what it asks for next is known only now
          finish();
          if (!entry?.reject) { // a sender that waits for its receipt goes first
            followUp = chooseFollowUp();
            entry = head();
          }
        }
        if (!native?.open) flushDeferredMcpInvalidation(runner, rawId);
        if (!entry || abandoned()) break;
        // finish() may have invalidated MCP; never bind a continuation that verifyMcp would reject.
        if (native?.open && !handoffEligible(rawId, runner, entry)) continue;
        break;
      }
      if (!entry || abandoned()) break;
      entry.continuation = native?.open ? native : undefined;
      entry.fromQueue = entry !== followUp;
      if (entry.fromQueue && !entry.continuation) shiftQueue(pid, entry);
    }
  } finally {
    runner.finishPending?.();
    flushDeferredMcpInvalidation(runner, rawId);
    if (activeTurns.get(pid) === runner) {
      activeTurns.delete(pid);
      cancelling.delete(rawId);
      if (runner.hadTurn) completedTurns.add(pid);
      syncTranscriptAppend(rawId);
      bumpWatchedPoll(pid);
      rt.sessionsChanged(0);
      if (runner.exportPoll) scheduleExportPoll(rawId, ...runner.exportPoll);
      if (pendingModels.waiting(rawId)) setImmediate(checkPendingModels);
    }
    if (pendingSharedStarts.size || runner.acp && (acpPool.isSuperseded(runner.acp.poolKey, runner.acp) || staleReason(runner.acp))) queueMicrotask(reapAssistants);
    if (want) maybeExit();
  }
}
async function runTurn(rawId,pid,runner,entry){const{params,images,cwd,isAsst,hasPolicy,prevPolicy,resolve:readyResolve,reject:readyReject,continuation}=entry;markEntry(entry,"turn");let{nextPolicy}=entry;const pendingTaskRules=!continuation?(personaSessions.get(rawId)??personaSessionStore.read(rawId))?.deferred_task_instructions:"";const turnParams=pendingTaskRules&&!(typeof params.text=="string"&&params.text.includes(pendingTaskRules))?{...params,text:foldTaskFallback(params.text,pendingTaskRules)}:params;const blocks=buildPromptBlocks(turnParams,images);const userText=cleanUserText(turnParams.text||"");
const compaction = isCompactCommand(userText) ? { state: "running", started_at: new Date().toISOString() } : undefined;
const { pin } = entry;
// Direct sends resolve at prepare(), before nativePrompt.run. A pinned
// send resolves on write instead, and a queued input already has an owner.
const directSetup = !entry.fromQueue && !entry.input && !continuation && !pin;
const turn={pin,seq:nextTurnSeq++,historySeq:void 0,userText,compaction,clientMsgId:typeof params.client_msg_id=="string"&&params.client_msg_id?params.client_msg_id:void 0,streamingText:"",liveSteps:[],activeThoughtStep:null,pendingThought:"",liveToolsById:new Map,nextToolNum:0,thoughtTimer:void 0,priorPending:[],exportedBaseMax:void 0,baseMaxIndex:void 0,nextStepIndex:void 0,startedIso:"",failed:!1,newMessage:!1,startedAt:Date.now(),bgSettledIndex:void 0,pollTimer:void 0,cancelled:!1,fromQueue:entry.fromQueue};runner.turn=turn,runner.exportPoll=void 0,runner.setupPending=!0,runner.pendingSteers=[];
if (!continuation) {
const cur=isAsst?assistantAcps.get(rawId):void 0;runner.acp=void 0,runner.nativePrompt=void 0,runner.activeIsAsst=isAsst,runner.activePolicy=nextPolicy,runner.activeEnvKey=isAsst?envKey(desiredEnv(cur,cleanEnv(params.env),entry.envSeq)??cur?.assistantEnv):"",runner.activeChannelKey=params.channel?normalizeChannel(params.channel,providerEnv,agyDir).key:(isAsst?cur?.channelSpec?.key:acpPool.sessionPools.has(rawId)?acpOf(rawId)?.channelSpec?.key:void 0)||(personaSessions.get(rawId)?.channel?savedChannelKey(rawId):defaultChannel.key),runner.activeGuest=!1,runner.activeInbox=!1,runner.activeGuestPolicyKey="",runner.activeInboxPolicyKey="",runner.heldSince=void 0,runner.activeModel=params.model||sessionModels.get(rawId)||readStoredModel(rawId)||configuredModel()||"",runner.activeMode=params.mode||effectiveModeOf(rawId),runner.activeEffort=params.effort||readStoredMode(rawId)?.effort||"";try{const g=wantGuestOf(rawId,params.guest_policy,params.origin),i=!g&&(params.origin!==void 0?params.origin===INBOX_ORIGIN:isInboxSession(rawId));runner.activeGuest=g,runner.activeInbox=i,g&&(runner.activeGuestPolicyKey=JSON.stringify(normalizeGuestPolicy(params.guest_policy??guestSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.guest_policy))),i&&(runner.activeInboxPolicyKey=JSON.stringify(normalizeInboxPolicy(params.inbox_policy??inboxSessions.get(rawId)?.rawPolicy??personaSessions.get(rawId)?.inbox_policy,agyDir,home)))}catch{}try{runner.activeOrchestrator=validateOrchestratorParam(params.orchestrator)}catch{runner.activeOrchestrator={planner:"",executor:""}}
}
let wasCancelled=!1;const prevAcp=isAsst?assistantAcps.get(rawId):void 0,prevPoolKey=isAsst?void 0:acpPool.sessionPools.get(rawId),savedCh=(personaSessions.get(rawId)??personaSessionStore.read(rawId))?.channel,migratingNative=!continuation&&params.channel?.migrate===!0&&savedCh?.id===defaultChannel.id&&savedCh.auth_mode!==defaultChannel.authMode;try{const isCompact=!!turn.compaction;let prepared=!1,earlyPrepared=!1,compactPrompted=!1,compactErr="";const startLive=()=>{cancelling.delete(rawId),clearStaleWorking(rawId),completedTurns.delete(pid),settledTurns.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),workerBgCache.delete(rawId);if(!turn._carriedTail){const prevTail=rollingTails.get(rawId);prevTail&&!prevTail.live&&prevTail.cursor&&prevTail.endState&&(turn._preStartTail=prevTail)}if(!turn._carriedNav){const prevNav=navHighlightIndexes.get(rawId);prevNav&&!prevNav.live&&prevNav.cursor&&prevNav.endState&&(turn._preStartNav=prevNav)}deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),writePrivate(brainDirOf(rawId),TURN_COMPLETION,""),beginLiveTurn(rawId,pid,turn,blocks.filter(block=>block.type==="image"))};let acp = continuation?.acp;
const rollbackMigrate=()=>{if(!migratingNative||prepared||!acp)return;if(acp.isAsst){if(acp!==prevAcp&&assistantAcps.get(rawId)===acp)return retireAssistantAcp(acp,void 0,"migrate_failed")}else if(acp.poolKey!==prevPoolKey&&acpPool.sessionPools.get(rawId)===acp.poolKey)prevPoolKey?acpPool.sessionPools.set(rawId,prevPoolKey):acpPool.sessionPools.delete(rawId)};
try {
if (!acp) {
const credentialChannel = params.channel ? resolveChannel(params.channel, { markLatest: false }) : acpOf(rawId)?.channelSpec;
if(await checkCredentials(false, credentialChannel),stopped||turn.cancelled||archived.has(rawId)){if(pin)throw idleSendFailure();readyResolve?.();return}
markEntry(entry,"credentials");
pin?.assertLoaded();
acp=acpFor(rawId,isAsst,params.env,params.channel,cwd,{origin:params.origin,inboxPolicy:params.inbox_policy,guestPolicy:params.guest_policy,restartWorker:params.restart_worker===!0,markLatest:!entry.preserveLatest,fromTurn:!0,envSeq:entry.envSeq,originToken:params.origin_token,guestToken:params.guest_token,enforceReadonly:!!entry.readonlyProfile,readonlyProfile:entry.readonlyProfile})
if (pin && acp !== pin.worker) throw idleSendFailure();
}}catch(err){turn.failed=!0,!readyResolve&&!stopped&&!turn.cancelled&&!archived.has(rawId)&&!cancelling.has(rawId)&&(promptFailures.set(rawId,{input:inputKey(rawId),fields:{turn_error:err.message,turn_error_after_work:!1}}),rt.sessionsChanged(0));
  // The receipt belongs to this sender. Keep the original error for
  // runQueue, which can refuse the backlog on a shared channel failure.
  if (directSetup && readyReject) {
    readyReject(preExecSendError(err));
    entry.reject = undefined;
  }
  throw err;
}runner.acp=acp,runner.activeEnvKey=acp.isAsst?envKey(acp.assistantEnv):"",runner.activeChannelKey=acp.channelSpec?.key||runner.activeChannelKey,runner.activeGuest=!!acp.guest,runner.activeInbox=!!acp.inbox,runner.activeGuestPolicyKey=acp.guest?acp.guestPolicyKey:"",runner.activeInboxPolicyKey=acp.inbox?acp.inboxPolicyKey:"";let retireUnreadable=!1,markedUnreadable=!1;
const invalidateMcpForTurn = () => {
  // A compaction invalidates the receipt, but while the background prompt keeps the same worker/session open the
  // live receipt is still the one that verifies safe continuations. Defer its deletion until the prompt closes;
  // a genuinely dead proxy is still caught by mcpReceiptIssue without removing the file here.
  if (runner.nativePrompt?.open && !wasCancelled && !stopped && !archived.has(rawId)) runner.invalidateMcpOnClose = true;
  else acp.invalidateMcp(rawId);
};
const endedAs=r=>{if(r?.stopReason==="cancelled")if(!turn.cancelled&&!cancelling.has(rawId)&&turn.gateRuleDenials?.length)turn.gateStopped=!0;else if(turn.cancelled=!0,!turn.cancelMeta){const{tools,replyChars}=turnCancelStats(turn);turn.cancelMeta={path:"native_cancelled",source:"native_cancelled",reason:"stop_reason_cancelled",tools,replyChars};log(`agy turn cancelled (${pid}, source=native_cancelled, reason=stop_reason_cancelled, tools=${tools}, reply_chars=${replyChars})`)}};
// An error that agy streamed as the words of its reply.
const streamedFailure = (result, model) => {
  const streamed = result?.stopReason === "cancelled" ? null : streamedErrorInfo(turn.streamingText);
  if (!streamed) return;
  if (streamedNotFound(turn.streamingText)) streamed.turn_error_code = "runtime_retry_stopped";
  turn.streamingText = "";
  turn.streamedError = streamed;
  const error = new Error(streamed.turn_error);
  error.acpFailureLogged = true;
  log(acpErrorLog("session/prompt", error, acp.loadedSessions.get(rawId)?.acpModel ?? model, false));
  return error;
};
const failRec=(input,fields)=>({input,clientMsgId:turn.clientMsgId,inputCount:turn.inputCount,userText:comparableInput(turn.userText),startedAt:Date.parse(turn.startedIso)||turn.startedAt,fields});
const fail = err => {
turn.failed=!0,turn.signInReplaced=err?.signInReplaced===!0,turn.signInReplaced||noteAccountTrouble(acp,turn.streamedError||err),err.code!=="echo_unconfirmed"&&(prepared||!readyResolve)&&!stopped&&!turn.cancelled&&!turn.pendingDetach&&!cancelling.has(rawId)&&!isInterruptedErrorText(err.message)&&promptFailures.set(rawId,failRec(inputKey(rawId),{
  ...turn.signInReplaced || err?.stuckIdleRecovered || /^agy acp exited \((?:0|SIGTERM|SIGKILL)\)$/.test(err.message || "")
    ? { turn_error_kind: "stopped" }
    : /^agy acp exited \([^)]+\)$/.test(err.message || "") ? { turn_error_kind: "transient" }
    : err.code === "orchestrator_override_unsupported" || err.code === "invalid_orchestrator_model"
      ? { turn_error_kind: "user", turn_error_code: err.code }
    : err.resourceError ? { turn_error_kind: "user" } : turn.streamedError || (isInlineMediaBudgetError(err.message) ? { turn_error_kind: "user", turn_error_code: "media_budget_exceeded" } : void 0),
  turn_error: err.message,turn_error_after_work:promptWork(turn,[])})),!err.acpFailureLogged&&log(`agy prompt failed (${pid})`);
};
const finish = () => {try{    wasCancelled=turn.cancelled||cancelling.has(rawId);
    if (compactPrompted) invalidateMcpForTurn();
    const finishNative=turn.exportedBaseMax!==void 0||turn.failed?nativeStateOf(rawId):void 0;if(clearTimeout(turn.thoughtTimer),turn.thoughtTimer=void 0,clearInterval(turn.pollTimer),wasCancelled=turn.cancelled||cancelling.has(rawId),(promptTurns.get(pid)===turn||activeTurns.get(pid)?.turn===turn)&&cancelling.delete(rawId),stopped&&!wasCancelled&&turn.ownerMarked&&nativeWorking(finishNative)){
      cutByStop.add(rawId);
      // Only an owned prompt still at work when this local companion stopped
      // can attest a restart. Never infer it from an idle row or a dead PID.
      if (!options.remoteAgent && turn.written && !turn.promptSettled && !turn.latestPromptEndedAt &&
          (finishNative.status === "CASCADE_RUN_STATUS_RUNNING" || finishNative.status === "CASCADE_RUN_STATUS_BUSY") &&
          !turn.pendingDetach && !turn.streamedError && !turn.emptyResponse &&
          !turn.gateStopped && !turn.yielded && turn.clientMsgId?.startsWith("turn-resume:")) {
        try {
          persistPersonaSession(rawId, { restart_input_hash: promptTextDigest(turn.clientMsgId) });
        } catch {
          log("could not record interrupted continuation");
        }
      }
    }else if(turn.failed||((wasCancelled||turn.gateStopped||nativeWorking(finishNative)&&finishNative.status!=="CASCADE_RUN_STATUS_IDLE")&&turn.exportedBaseMax!==void 0||turn.signInReplaced)){const crashedChild=turn.childPid||acp?.proc?.pid,isCrash=turn.failed&&(!acp?.proc||!acp.isSessionLoaded(rawId)||crashedChild>0&&pidDead(crashedChild));markStaleWorking(rawId,finishNative?.step_count,isCrash?{crashed:!0,childPid:crashedChild}:void 0)}else if(turn.ownerMarked&&!staleWorkingAt.has(rawId)){clearStaleWorking(rawId)}withdrawPermissionAsks(rawId,"the turn ended");const missingSteers=!stopped&&!archived.has(rawId)&&finishSteerInputs(rawId,pid,turn);const expectReply=!!turn.streamingText.trim(),rollbackEarly=earlyPrepared&&!prepared||entry.input&&!continuation&&!turn.written;rollbackEarly&&(turn.liveSteps.length=0,turn.clientMsgId&&sentMsgIds.get(`${rawId}:${turn.inputCount}`)?.clientMsgId===turn.clientMsgId&&(sentMsgIds.delete(`${rawId}:${turn.inputCount}`),bumpSentMsgVersion(rawId)));let awaitExport=!1;if(!rollbackEarly&&!stopped&&!archived.has(rawId)&&turn.exportedBaseMax!==void 0){
        const exported = exportedTranscriptOf(rawId);
        reconcileTurnInput(rawId, turn, exported);
        const cat=wasCancelled&&!expectReply&&!turn.pendingDetach&&!turn.cancelUnconfirmed&&cancelledAfterToolsWithoutReply(turn,exported.steps.filter((s,i)=>(s.step_index??i)>turn.exportedBaseMax)),ce=cat?cancelledAfterToolsTurnError():void 0;
        const notice=turn.streamedError?`API Error: ${turn.streamedError.turn_error}`:wasCancelled&&!expectReply&&!turn.pendingDetach&&!turn.cancelUnconfirmed?(ce?`API Error: ${ce.turn_error}`:"\u5DF2\u4E2D\u65AD"):turn.emptyResponse?`API Error: ${EMPTY_RESPONSE}`:!wasCancelled&&!turn.pendingDetach&&!turn.failed&&turn.gateRuleDenials?.length&&(entry.policyFollowUpCount||0)>=MAX_GATE_RULE_FOLLOW_UPS&&!turn.repliedAfterGateRule?formatGateRuleNotice(turn.gateRuleDenials):"",recorded=notice&&rememberPromptNotice(rawId,turn,notice,turn.streamedError||ce);
        ce&&(promptFailures.set(rawId,failRec(inputKey(rawId,exported),ce)),log(`agy cancelled after tools (${pid}, source=${turn.cancelMeta?.source||"unknown"}, reason=${turn.cancelMeta?.reason||"unknown"}, tools=${cat.tools}, tool_results=${cat.toolResults})`));
        const keepPartial=wasCancelled&&expectReply&&!turn.pendingDetach,keepFailedWork=turn.failed&&!wasCancelled&&!turn.pendingDetach&&promptWork(turn,[]),keepPrior=!recorded&&!keepPartial&&!keepFailedWork&&(wasCancelled||turn.failed)&&turn.priorPending.length>0;if(recorded||keepPartial||keepFailedWork||!wasCancelled&&!turn.failed&&!turn.yielded){
        if (params.compaction_generation)
          turn.freshCheckpoint = !!completedCheckpoint(turn, exported.steps, exported.branch);
        const compactCp=isCompact&&!turn.compactionInputChecked&&exported.steps.find(step=>step.type==="CHECKPOINT"&&step.step_index>turn.exportedBaseMax);compactCp&&reconcileCompactionInput(turn,exported.steps,compactCp.step_index),acp.verifyPersonaMcp&&exported.steps.findLast(step=>step.type==="CHECKPOINT")?.step_index>turn.exportedBaseMax&&invalidateMcpForTurn();const curMax=maxStepIndex(exported.steps),exportedReply=expectReply&&exportedHasReply(exported.steps,turn.exportedBaseMax,turn.streamingText,turn.inputCount,!0)?lastRelevantStep(exported.steps)?.step_index:void 0;let replyIndex;if((!(recorded||missingSteers)||explicitInputs(exported.steps)>=turn.inputCount)&&curMax>turn.exportedBaseMax&&(!keepFailedWork||curMax>=maxStepIndex(turn.liveSteps))&&(!expectReply||exportedHasReply(exported.steps,turn.exportedBaseMax,turn.streamingText,turn.inputCount))){unexportedTurns.delete(rawId),expectReply&&!recorded&&!wasCancelled&&!turn.failed&&!turn.pendingDetach&&promptTurns.get(pid)===turn&&rt.watching(pid)&&appendLiveText(pid,turn)&&syncTranscriptAppend(rawId),replyIndex=lastRelevantStep(exported.steps)?.step_index}else{expectReply&&!turn.liveTextCommitted&&appendLiveText(pid,turn,!1,curMax+1);const settled=[...turn.priorPending,...turn.liveSteps];expectReply&&(replyIndex=settled.findLast(step=>step?.type==="PLANNER_RESPONSE")?.step_index),settled.length&&(unexportedTurns.set(rawId,{base:turn.base,baseMaxIndex:turn.exportedBaseMax,seq:turn.historySeq??turn.seq,steps:settled,hasReply:expectReply,replyText:turn.streamingText,inputCount:turn.inputCount,latestInput:turn.latestInput,waitForInput:recorded||missingSteers,expiresAt:Date.now()+exportSettleTimeoutMs}),awaitExport=!0)}!recorded&&!wasCancelled&&!turn.failed&&turn.bgSettledIndex===void 0&&rememberSettledTurn(rawId,turn,expectReply&&exportedReply===void 0?null:exported,exportedReply??replyIndex)}else if(keepPrior){const prior=unexportedTurns.get(rawId);prior&&pendingReplaced(rawId,prior,exported)?unexportedTurns.delete(rawId):prior&&(awaitExport=!0)}}
    wasCancelled&&turn.written&&!turn.failed&&!turn.cancelUnconfirmed&&!turn.pendingDetach&&turn.exportedBaseMax!==void 0&&rememberCancelledTurn(rawId,turn,exportedTranscriptOf(rawId)),promptTurns.get(pid)===turn&&(promptTurns.delete(pid),turn.live?.end(),rt.streamEnd(pid)),rollbackEarly&&!stopped&&!archived.has(rawId)&&syncTranscriptAppend(rawId),(prepared||!readyResolve)&&(runner.hadTurn=!0),awaitExport&&(runner.exportPoll=[turn.exportedBaseMax,expectReply])}finally{
    if (params.compaction_generation && turn.freshCheckpoint && pin.current() &&
        !wasCancelled && !turn.failed && !compactErr)
      compactProofs.set(acp.loadedSessions.get(rawId), params.compaction_generation);
    turn.releaseTranscript?.(),compactPrompted&&!stopped&&turn.compaction&&rt.compactionSettled(pid,compactErr||(wasCancelled||archived.has(rawId)?"Compaction cancelled":turn.failed?"Compaction failed":void 0), params.compaction_generation, turn.freshCheckpoint),!wasCancelled&&!turn.failed&&!turn.yielded&&!turn.streamedError&&turn.compaction&&!compactErr&&clearMediaBudget(join(agyDir,GUARD_PLUGIN),rawId),persistSessionMode(rawId),persistSessionModel(rawId),!stopped&&!turn.yielded&&!turn.signInReplaced&&turn.exportedBaseMax!==void 0&&(refreshUsageWindows({acp}),setImmediate(()=>{!stopped&&!activeTurns.has(pid)&&readNativeError(rawId)}))}
};
try{!continuation&&entry.fromQueue&&!acp.guest&&!acp.inbox&&(!hasPolicy||nextPolicy===prevPolicy)&&!stopped&&!turn.cancelled&&!archived.has(rawId)&&(startLive(),earlyPrepared=!0);await (continuation || pin ? withAcp : busyCall)(acp,async()=>{pin?.assertLoaded();markEntry(entry,"worker");if(stopped||turn.cancelled||archived.has(rawId)){if(pin)throw idleSendFailure();readyResolve?.();return}if(!readyResolve&&!hasPolicy)try{nextPolicy=resolveResumePolicy(rawId,readPolicy(policyRoot,rawId),params?.supervision_role),runner.activePolicy=nextPolicy}catch{}const cancelled=()=>{
  if(turn.cancelled||stopped||archived.has(rawId))return true;
  if (continuation && !turn.written && (!handoffEligible(rawId, runner, entry) ||
      entry.fromQueue && queueHead(pid) !== entry)) return true;
  const latest=acp.isAsst&&!acp.inbox&&!acp.guest&&assistantWriteProfiles.get(rawId)?.profile;
  if(latest&&latest.key!==acp.writeProfile?.key)throw unavailableWriteProfile();
  const latestRo=isReadonlySession(rawId)?readonlyProfiles.get(rawId):null;
  if(!!acp.enforceReadonly!==isReadonlySession(rawId)||(acp.enforceReadonly&&latestRo&&latestRo.key!==acp.readonlyProfile?.key))throw readonlyUnsupportedError();
  return false
};
function noPromptActivity() {
  if (turn.yielded || turn.pendingDetach || turn.hadBackground || turn.pendingThought || turn.activeThoughtStep ||
      autonomousTurns.has(pid) || promptWork(turn, [])) return false;
  const { exported: { steps, branch } } = readTurnExport(rawId);
  return !backgroundTasks(rawId, steps).running.length &&
    (turn.exportedBaseMax === undefined || branch === turn.exportBranch && maxStepIndex(steps) <= turn.exportedBaseMax);
}
function recoveryBlocked() {
  return cancelled() || cancelling.has(rawId) || turn.hasLaterInput || queueHead(pid) || !noPromptActivity();
}
function recoveryOptionsChanged(selected) {
  return selected && (acp.proc !== selected.proc || sessionModels.get(rawId) !== selected.model ||
    (selected.nativeModel && acp.loadedSessions.get(rawId)?.acpModel !== selected.nativeModel) ||
    effectiveModeOf(rawId) !== selected.mode ||
    (selected.nativeMode && readStoredMode(rawId)?.nativeMode !== selected.nativeMode));
}
let retried = false, steered = false, recovery;
for (let attempt = 0;; attempt++) {
  let resumed = false, rejectedOptions, replaySent = false;
try{const runSetup=async()=>{resumed=!1;if(acp.guest&&!isAttestedGuestAcp(acp)&&(!hasToken(params.guest_token))){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest worker requires valid guest_token attestation",GUEST_POLICY_ERROR_CODE)}if(acp.inbox&&!isAttestedInboxAcp(acp)&&(!hasToken(params.origin_token))){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Inbox worker requires valid origin_token attestation",INBOX_POLICY_ERROR_CODE)}try{if (pin) pin.assertLoaded(); else await acp.ensureStarted();markEntry(entry,"process"),!acp.guest&&nextPolicy&&requireAdditionalDirectories(acp);if(acp.guest&&!isAttestedGuestAcp(acp)){if(!acp.proc||!acp.proc.pid||!hasToken(params.guest_token))throw new RpcError("Guest worker requires valid guest_token attestation",GUEST_POLICY_ERROR_CODE);const gp=guestPolicyFor(rawId,params.guest_policy);if(!gp)throw new RpcError("Guest session requires a valid guest_policy",GUEST_POLICY_ERROR_CODE);const procBefore=acp.proc,pidBefore=procBefore.pid;await rt.attestGuest({session_id:pid,kind:gp.kind,tools:gp.tools,guest_token:params.guest_token,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Guest worker exited or changed during guest attestation",GUEST_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore),guestSessions.set(rawId,{policy:gp,rawPolicy:params.guest_policy??guestSessions.get(rawId)?.rawPolicy??gp,settingsPath:acp.inboxSettingsPath})}if(acp.inbox&&!isAttestedInboxAcp(acp)){if(!acp.proc||!acp.proc.pid||!hasToken(params.origin_token))throw new RpcError("Inbox worker requires valid origin_token attestation",INBOX_POLICY_ERROR_CODE);const procBefore=acp.proc,pidBefore=procBefore.pid,originToken=params.origin_token;params.origin_token="";await rt.attestOrigin({session_id:pid,origin:INBOX_ORIGIN,origin_token:originToken,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Inbox worker exited or changed during origin attestation",INBOX_POLICY_ERROR_CODE);acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore)}acp.inbox&&(params.origin_token="")}catch(err){if(acp.inbox&&!isAttestedInboxAcp(acp)||acp.guest&&!isAttestedGuestAcp(acp))await retireAssistantAcp(acp,void 0,"attestation_failed");throw err}let extraDirs=[];if(!acp.guest&&(nextPolicy||prevPolicy)){const dir=syncPolicy(policyRoot,rawId,nextPolicy,void 0,{role:params?.supervision_role||readPolicyMeta(policyRoot,rawId)?.role||""});dir&&(extraDirs=policyDirsOf(policyRoot,rawId))}
      applyOpening(acp, rawId, params, extraDirs);
      applyMemory(acp, rawId, params, extraDirs);
      applyTaskRules(acp, rawId, params, extraDirs);
      if (acp.bound && acp.proc?.pid && !acp.inbox && !acp.guest) reportAssistantWorker(acp, rawId, acp.proc.pid);
      const storedModel=params.model?void 0:readStoredModel(rawId),previousModel=storedModel||(params.model?void 0:sessionModels.get(rawId)),previousEffort=readStoredMode(rawId)?.effort,reloaded=await loadSession(acp,rawId,cwd,await mcpServersFor(pid,acp.isAsst,!!acp.guest),extraDirs,undefined,pin);pin?.assertLoaded();if(cancelled())return;markEntry(entry,"session");resumed=!0,unreadableSessions.delete(rawId);
if (recovery?.options) {
  const selected = recovery.options;
  if (!reloaded || acp.proc !== selected.proc || recoveryBlocked()) throw recovery.error;
  await applyModel(acp, rawId, selected.model, false, false);
  await applySessionOptions(acp, rawId, {
    permission_mode: selected.mode, settings_mode: selected.settingsMode,
    effort: selected.effort, orchestrator: params.orchestrator,
  });
  if (recoveryOptionsChanged(selected)) throw recovery.error;
  return;
}
const modeInfo=readStoredMode(rawId),settingsMode=!acp.inbox&&!acp.guest&&!acp.enforceReadonly&&!params.mode&&modeInfo?.modeSource==="settings",explicitMode=!acp.enforceReadonly&&!params.mode&&modeInfo?.modeSource==="explicit"&&modeInfo.requestedMode&&(modeInfo.requestedMode!==modeInfo.mode||reloaded||modeInfo.nativeMode!==personaModeToAgy(modeInfo.requestedMode))?modeInfo.requestedMode:void 0,forkInfo=pendingForkApply(rawId,params.model,params.effort),loaded=acp.loadedSessions.get(rawId),canApplyDefault=!forkInfo.model&&!storedModel&&!loaded?.modelReady&&!nativeWorking(withoutStaleWorking(rawId,readConversationStates().get(rawId)));let rememberedModel=reloaded&&!forkInfo.model?previousModel:void 0,fromTranscript=!1;if(canApplyDefault){const recorded=resolveRecordedModel(acp,acp.channelSpec,summarizeTranscript(rawId,exportedTranscriptOf(rawId)).usage?.model);recorded&&(rememberedModel=recorded,fromTranscript=!0)}const restoredModel=reloaded&&personaSessions.has(rawId)||rememberedModel!==sessionModels.get(rawId)?rememberedModel:void 0,settingsDefault=canApplyDefault&&!rememberedModel?resolveSettingsModel(acp,acp.channelSpec,rawId):{},resumeModel=settingsDefault.model;try{await applySessionOptions(acp,rawId,{pin,model:forkInfo.model||restoredModel||resumeModel,permission_mode:acp.enforceReadonly?"default":params.mode||(settingsMode?configuredMode():explicitMode),effort:forkInfo.effort||(reloaded&&personaSessions.has(rawId)&&!forkInfo.hadFork&&!params.model?previousEffort:void 0),orchestrator:params.orchestrator,settings_mode:settingsMode,settings_model:!!resumeModel,resume_model:!!resumeModel,restored_model:!!restoredModel&&!personaSessions.get(rawId)?.awaiting_first_message,transcript_model:!!restoredModel&&fromTranscript})}catch(err){throw err&&typeof err=="object"&&(err._fork=forkInfo),err}forkInfo.hadFork&&forkOptions.delete(rawId),persistSessionMode(rawId)};try {
  if (recovery || pin) await runSetup();
  else if (!continuation) await retryStaleModels(acp, runSetup);
} catch (err) {
  if (recovery || pin) throw err;
  const stage=!cancelled()&&recoverForkOption(rawId,err);if(stage==="model")await retryStaleModels(acp,runSetup);else if(stage==="effort")persistSessionMode(rawId),rt.sessionsChanged();else throw err}if(!continuation&&cancelled()){if(pin)throw idleSendFailure();readyResolve?.();return}
const runPromptPollTick = (snapshotOverride) => {
    if (stopped || archived.has(rawId) || promptTurns.get(pid) !== turn) return;
    const now = workClock();
    const elapsed = now - turn.foregroundAt;
    const phase = work.phase(turn, now);
    const due = phase || completionDue(turn, elapsed, bgWaitGraceMs, quietSettleMs);
    const probe = !turn.yielded && phase;
    let snapshot = snapshotOverride;
    if (!snapshot) {
      const delta = !probe && turn.liveSteps.length && pollTurnExportDeltaSync(rawId, turn);
      const candidate = due && delta && lastRelevantStep(delta.steps, turn.exportedBaseMax);
      const verifyTail = candidate && (completedReply(candidate) || candidate.type === "ERROR_MESSAGE") ||
        delta && joinedTurnFailed(rawId, turn, { steps: delta.steps, branch: turn.exportBranch }, now);
      if (delta && !verifyTail) {
        snapshot = { exported: { steps: delta.steps, branch: turn.exportBranch } };
      } else if (isHugeTranscript(rawId)) {
        if (now >= turn.cancelDeadline) {
          pollForegroundTurn(rawId, pid, turn, acp, { steps: [], branch: turn.exportBranch }, now);
          if (stopped || archived.has(rawId) || promptTurns.get(pid) !== turn) return;
        }
        refreshTurnExportAsync(rawId, turn, "prompt", runPromptPollTick);
        return;
      } else {
        snapshot = readTurnExport(rawId);
      }
    }
    const { steps } = snapshot.exported;
    calibrateTurnLive(rawId, turn, snapshot.exported);
    syncLiveWake(rawId, pid, turn, false, snapshot, snapshot.raw ? 0 : turn.exportBaseInputs);
    const at = exportProgress(turn, snapshot.exported, now, workEpoch);
    if (at !== undefined) markForeground(rawId, pid, turn, at);
    observeCompaction(rawId, pid, turn, steps, params, acp, snapshot.exported.branch);
    const settledDue = due || completionDue(turn, elapsed, bgWaitGraceMs, quietSettleMs) ||
      joinedTurnFailed(rawId, turn, snapshot.exported, now);
    if (settledDue && !snapshot.raw) {
      if (isHugeTranscript(rawId)) {
        if (now >= turn.cancelDeadline) {
          pollForegroundTurn(rawId, pid, turn, acp, snapshot.exported, now);
          if (stopped || archived.has(rawId) || promptTurns.get(pid) !== turn) return;
        }
        refreshTurnExportAsync(rawId, turn, "prompt", runPromptPollTick);
        return;
      }
      snapshot = readTurnExport(rawId);
    }
    if (settledDue && snapshot.raw || now >= turn.cancelDeadline) {
      pollForegroundTurn(rawId, pid, turn, acp, snapshot.exported, now);
    }
    observeSettledBackground(rawId, turn, steps);
    if (!snapshot.raw && !liveOverlay(pid) && isHugeTranscript(rawId)) {
      if (watchedPolls.has(pid) || projections.get(rawId)?.synthetic) {
        scheduleSyncAppendAsync(rawId, turn);
      }
    } else {
      syncTranscriptAppend(rawId, undefined, snapshot.raw ? snapshot : undefined);
    }
  };
const prepare = () => {
prepared||(earlyPrepared||startLive(),turn.pollTimer=setInterval(() => runPromptPollTick(), exportPollMs),turn.pollTimer.unref?.(),prepared=!0),acp.proc?.pid&&reportAssistantWorker(acp,rawId,acp.proc.pid),deferredStarts.delete(rawId),persistPersonaSession(rawId,{awaiting_first_message:!1,deferred_task_instructions:void 0,supervision_policy:policyHash(nextPolicy),...migratingNative?{channel:{id:defaultChannel.id,auth_mode:defaultChannel.authMode,rev:defaultChannel.rev}}:{},origin:acp.inbox?INBOX_ORIGIN:"",inbox_policy:acp.inbox?params.inbox_policy??inboxSessions.get(rawId)?.rawPolicy:void 0,guest_policy:acp.guest?params.guest_policy??guestSessions.get(rawId)?.rawPolicy:void 0});
if(isCompact)compactPrompted=true;
};
if (pin) {
  if (params.compaction_generation) turn.firstNativeStep = await compactBoundary(rawId, pin);
  pin.assertLoaded();
} else if(!continuation){prepare();if(!entry.input)readyResolve?.(sendTiming(entry));}
if (continuation) { // it joined a request that keeps the model it runs
  runner.activeMode = effectiveModeOf(rawId);
} else {
runner.activeModel=sessionModels.get(rawId)||runner.activeModel;runner.activeMode=effectiveModeOf(rawId);runner.activeEffort=params.effort||readStoredMode(rawId)?.effort||"";
runner.activeOrchestrator=validateOrchestratorParam(params.orchestrator);
}
const nativePrompt = runner.nativePrompt = continuation ?? new PromptSession(acp, rawId);
turn.childPid = acp.proc?.pid || turn.childPid;
const current = acp.loadedSessions.get(rawId), storedMode = readStoredMode(rawId);
rejectedOptions = {
  proc: acp.proc, model: sessionModels.get(rawId) || current?.acpModel, nativeModel: current?.acpModel,
  mode: runner.activeMode, nativeMode: storedMode?.nativeMode, settingsMode: storedMode?.modeSource === "settings",
  effort: current?.appliedEffort,
};
const { result: nativeResult, failure, semantic } = await nativePrompt.run(blocks, {
    cancelled: () => cancelled() || !!(recovery && !replaySent &&
      (recoveryBlocked() || recoveryOptionsChanged(recovery.options))),
    continuing: !!(pin || continuation || recovery?.options),
    confirmNoActivity: continuation ? () => false : noPromptActivity,
    beforeSend: () => {
      if (pin) {
        pin.assertLoaded();
        if (turn.written || isNativeBusy(rawId) || queueHead(pid) || permissionAsks.get(rawId)?.size ||
            autonomousTurns.has(pid) || pendingModels.waiting(rawId)) throw idleSendFailure();
      }
      // Capture the input cursor before agy can append the native input.
      if (!turn.startedIso) prepareLiveTurn(rawId, turn);
      recordDispatch(rawId, entry, turn);
      turn.childPid = acp.proc?.pid || turn.childPid;
      turn.ownerMarked = markLiveOwner(rawId, turn.childPid);
      compactProofs.delete(acp.loadedSessions.get(rawId));
      if (pin) turn.writeStarted = Date.now();
    },
    onSent: () => {
      replaySent = true;
      const sentAt = workClock();
      turn.foregroundAt = sentAt;
      // The hard-cap anchor starts with the prompt and is preserved across steers.
      turn.hardLimitAt ??= sentAt;
      turn.written = true;
      markEntry(entry, "sent");
      if (pin) {
        readyResolve?.(sendTiming(entry));
        return prepare();
      }
      if (!continuation) return entry.input && readyResolve?.(sendTiming(entry));
      if (entry.fromQueue) shiftQueue(pid, entry);
      prepare();
      readyResolve?.(sendTiming(entry));
    },
    onLatestReply: () => {
      if (runner.turn !== turn || turn.cancelled) return;
      turn.latestPromptEndedAt = workClock();
    },
    drain: pending => !stopped && !turn.cancelled && acp.proc && waitBounded(pending, Math.max(1, Math.min(interruptSettleMs, 2e3))),
    stopSteering: () => {
      runner.steer = null;
      runner.setupPending = false;
      runner.steeringHead = undefined;
    },
    startSteering: recovery ? undefined : send => {
      runner.steer = (steerEntry, delivery) => {
        turn.steering = true;
        const steerBlocks = buildPromptBlocks(steerEntry.params, steerEntry.images);
        const images = steerBlocks.filter(block => block.type === "image");
        const text = cleanUserText(steerEntry.params.text || "");
        const clientMsgId = typeof steerEntry.params.client_msg_id === "string" && steerEntry.params.client_msg_id || undefined;
        if (!delivery) (turn.joining ??= new Set()).add(steerEntry); // its sender heard ok, but it is not written yet
        send(steerBlocks, { ...delivery, beforeSend: () => (recordDispatch(rawId, steerEntry, turn, turn.inputCount + 1), turn.joining?.delete(steerEntry)), onSent: () => {
          delivery?.onSent();
          if (turn.compaction && params.silent_compaction === true) settleCompactionTurn(pid, turn);
          steered = true;
          // Atomically open the next cycle: advance inputCount and clear every piece of
          // the previous cycle's settle residue (bgSettledIndex, yielded, timing) in one
          // transition. Without this the sticky latch survives a steer and the new reply
          // can never settle (#35511 false "Replying…" / blocked queue).
          const steerEffects = steerSent(turn, workClock());
          if (text || images.length) {
            const input = liveUserInput(text, clientMsgId, new Date().toISOString(), images);
            input.steered = true;
            if (clientMsgId) {
              sentMsgIds.set(rawId + ":" + turn.inputCount, { text: comparableInput(text), clientMsgId });
              if (sentMsgIds.size > 512) sentMsgIds.delete(sentMsgIds.keys().next().value);
            }
            recordSteeredInput(rawId, turn.inputCount, text, clientMsgId);
            // ACP can receive queued input before the previous reply finishes.
            if (turn.deferredSteers?.length || (!turn.liveTextCommitted && turn.streamingText.trim())) {
              (turn.deferredSteers ??= []).push({ ordinal: turn.inputCount, input });
            } else {
              appendLiveInput(turn, input);
              syncTranscriptAppend(rawId);
            }
          }
          applyCycleEffects(rawId, pid, turn, steerEffects);
        } });
      };
      runner.setupPending = false;
      const buffered = runner.pendingSteers.splice(0);
      for (const [index, entry] of buffered.entries()) {
        if (!optionsMatchActiveTurn(rawId, runner, entry)) {
          queuedTurns.set(pid, buffered.slice(index).concat(queuedTurns.get(pid) ?? []));
          rt.sessionsChanged(0);
          break;
        }
        runner.steer(entry);
      }
    },
  });
  // A returned prompt wins over a stale RUNNING summary, even when
  // shutdown skips the usual end-of-turn bookkeeping below.
  turn.promptSettled = !!(nativeResult || semantic);
  // Cut before the export had it: it may have been read, so it stays in the queue as unconfirmed, for the user.
  if (nativeResult?.stopReason === "cancelled" && turn.cutFor && !turn.discardPending) {
    await awaitExported(rawId, turn);
    const hidden = notExported(rawId, turn).filter(each => each.input && queuedInputs.contains(rawId, each.input));
    if (hidden.length && !turn.discardPending) {
      log(`agy does not show ${hidden.length} cut input(s) (${pid})`);
      putBack(pid, turn, hidden);
    }
  }
  if (semantic || turn.compactStopping && (nativeResult?.stopReason === "cancelled" || isInterruptedErrorText(failure?.message)) ||
      silentFinishTailNoiseSuppressed(rawId, turn, failure)) return;
  if (entry.input?.dispatch && !turn.written) throw queueRejected(pid, "send", "pending_dispatch", unconfirmedQueue());
  if (continuation && !turn.written) {
    turn.failed = true;
    entry.steerFailed = true;
    if (entry.fromQueue && queueHead(pid) === entry && !turn.cancelled) markUndeliveredHead(pid, entry);
    return;
  }
  if (recovery && !replaySent && (recoveryBlocked() || recoveryOptionsChanged(recovery.options))) throw recovery.error;
  let result = nativeResult;
  if (isAttestedGuestAcp(acp) && guestPolicyFor(rawId, params.guest_policy)?.kind === "meeting") {
    turn.silentMeetingUpdate = silentMeetingUpdate(params.text || "", turn.clientMsgId);
  }
  const retry = pin || recovery || steered || continuation ? undefined : await retryPrompt(rawId, turn, {
    result, failure, cancelled: () => turn.yielded || cancelled(), allowAuthRetry: attempt === 0, closeError: () => acp.closeError,
    blocked: () => {
      const { branch, steps } = exportedTranscriptOf(rawId);
      return branch !== turn.exportBranch || explicitInputs(steps) > turn.inputCount ||
        turn.hasLaterInput || queueHead(pid) || permissionAsks.get(rawId)?.size || turn.hadBackground ||
        turn.pendingDetach || autonomousTurns.has(pid) || pendingModels.waiting(rawId) ||
        acp.closed || recoveryOptionsChanged(rejectedOptions) || acp.loadedSessions.get(rawId) !== current;
    },
    send: (text, beforeSend) => (turn.liveStep = null, nativePrompt.run(text ? [{ type: "text", text }] : blocks,
      { cancelled, continuing: !!beforeSend, beforeSend, onSent() {}, confirmNoActivity: text ? () => false : undefined, stopSteering() {}, drain: () => false })),
  });
  if (retry?.semantic || released(turn)) return;
  if(cancelled())return;
  if (retry) {
    retried = true;
    turn.retried = true;
    if (retry.failure) {
      turn.emptyResponse = retry.failure.emptyResponse;
      throw retry.failure;
    }
    result = retry.result;
  } else if (failure) throw failure;
  const streamed = streamedFailure(result, rejectedOptions.nativeModel);
  if (streamed) throw streamed;
  const channel = personaSessions.get(rawId)?.channel?.id; // "native" is this launcher's own sign-in
  noteTurnEnd(turn, {
    id: rawId, brainDir: brainDirOf(rawId), launcher: channel && channel !== "native" ? channel : launcherName,
    asked: acp.loadedSessions.get(rawId)?.acpModel, stop: result?.stopReason, startedAt: turn.startedAt, endedAt: Date.now(),
  }, exportSettleTimeoutMs, log, () => stopped);
  return endedAs(result),result}catch(err){const unreadableStates=err?.invalidSession&&!prepared&&!cancelled()?readConversationStatesChecked():null,unreadableFailed=summaryReadFailure.count>0;let fallbackMs=0;if(unreadableStates&&!resumed&&!createdAt.has(rawId)){const logs=join(brainDirOf(rawId),".system_generated","logs");fallbackMs=Math.max(fileMtimeMs(join(logs,"transcript_full.jsonl")),fileMtimeMs(join(logs,"transcript.jsonl")))||fileMtimeMs(brainDirOf(rawId))}const localMissing=!!unreadableStates&&!resumed&&localDbAbsent(rawId,unreadableStates,unreadableFailed,!1,!0,void 0,void 0,fallbackMs);const promptRejected = !!rejectedOptions;
    if (pin || !err?.sessionRetry || attempt > 0 || localMissing || retried || steered || continuation ||
        (rejectedOptions && (!rejectedOptions.model || acp.proc !== rejectedOptions.proc)) || recoveryBlocked()) {
      if(err?.invalidSession&&(attempt>0||localMissing)&&!prepared&&!cancelled()){putLru(unreadableSessions,rawId,unreadableStateOf(rawId,unreadableStates,unreadableFailed,err.message),512),deferredStarts.delete(rawId),turn.discardPending=!0,retireUnreadable=!!acp.isAsst,markedUnreadable=!0;throw new RpcError(err.message,"not_found",{delivered:"none",reason:"session_unreadable",retryable:!1})}
      throw err;
    }
    recovery = { error: err, options: rejectedOptions };
  }
}
})}catch(err){try{await rollbackMigrate()}catch{}if(retireUnreadable&&acp?.isAsst)try{await retireAssistantAcp(acp,void 0,"session_unreadable")}catch{}if(markedUnreadable&&!stopped)rt.sessionsChanged();if(isCompact&&(compactErr=err?.message||"Compaction failed"),readyReject?.(continuation && turn.written
  ? queueRejected(pid, "send", "continuation_written", new RpcError(err.message, "echo_unconfirmed", { delivered: "unknown" }))
  : !prepared && !turn.written ? preExecAuthError(
      directSetup ? preExecSendError(err) : err
    ) : err),!prepared&&hasPolicy&&nextPolicy!==prevPolicy)try{syncPolicy(policyRoot,rawId,prevPolicy)}catch{}fail(err)}finally{
  if (released(turn) && runner.nativePrompt?.open && !turn.cancelled) runner.finishPending = () => {
    // Work that came after it was settled is what the request ended with: as an error or a stop, if that is how it ended.
    const ended = !released(turn) && !turn.cancelled && !cancelling.has(rawId) && !stopped && !archived.has(rawId) && runner.nativePrompt.ended;
    const expectedCompactStop = ended && turn.compactStopping &&
      (ended.result?.stopReason === "cancelled" || isInterruptedErrorText(ended.failure?.message));
    try {
      if (ended && !expectedCompactStop && !silentFinishTailNoiseSuppressed(rawId, turn, ended.failure)) {
        const failure = ended.failure ?? streamedFailure(ended.result);
        if (failure) fail(failure);
        else endedAs(ended.result);
      }
    } finally {
      finish();
    }
  };
  else finish();
  rollbackMigrate();
}
}finally{
  if (pin && !turn.written) readyReject?.(idleSendFailure());
  runner.setupPending=!1;const undelivered=[...turn.cutFor&&turn.joining||[],...runner.pendingSteers?.splice(0)??[]];undelivered.length&&!stopped&&!archived.has(rawId)&&!turn.discardPending&&putBack(pid,turn,undelivered);(promptTurns.get(pid)===turn||activeTurns.get(pid)?.turn===turn)&&cancelling.delete(rawId)}}
function getQueue(pid) {
  checkQueue(toAgyId(pid));
  const queue = queuedTurns.get(pid);
  if (!queue?.length) {
    // A caller that still shows queued messages read a stale list: publish the empty queue now, for Send now and
    // queue edits alike (#33727). The list is likely the one sent last, which the runtime does not send twice:
    // pushNow clears that memory so the list goes out again (#51589).
    void rt.pushNow();
    throw new RpcError("Nothing is queued for the conversation", "nothing_queued");
  }
  return queue;
}
function editQueue({ session_id, keep, expected_queue, expected_unconfirmed }) {
  const pid = toPersonaId(ownedId(session_id));
  const queued = getQueue(pid), indexes = keep ?? [];
  const kept = Array.isArray(indexes) ? new Set(indexes) : null;
  const queue = queued.map(entry => entry.queueText);
  // A late receipt can move a different photo into the position under review.
  const stale = expected_unconfirmed && (JSON.stringify(expected_queue) !== JSON.stringify(queue) ||
      JSON.stringify(expected_unconfirmed) !== JSON.stringify(reviewIndexes(queued)));
  if (stale || !kept || kept.size !== indexes.length ||
      indexes.some(index => !Number.isInteger(index) || index < 0 || index >= queued.length)) {
    throw queueRejected(pid, "edit_queue", stale ? "stale_snapshot" : "invalid_indexes",
      new RpcError("The queue changed meanwhile: look again", "queue_changed"));
  }
  const images = queued.map(entry => entry.images.length ? entry.images : null);
  replaceQueue(pid, indexes.map(index => queued[index]), "edit_queue");
  for (const [index, entry] of queued.entries()) {
    if (!kept.has(index)) entry.reject?.(new RpcError("request cancelled", "cancelled", { delivered: "none" }));
  }
  activeTurns.get(pid)?.nativePrompt?.wake();
  rt.sessionsChanged(0);
  return { queue, ...(images.some(Boolean) ? { images } : {}) };
}
async function sendNow(params) {
  const { session_id, stop_background, assistant_write_boundary: writeBoundary, _afterStuckRecovery: afterStuckRecovery } = params;
  const rawId = ownedId(session_id), pid = toPersonaId(rawId), runner = activeTurns.get(pid);
  if (stop_background) return runner?.waiting && cancelPrompt(rawId, runner.turn, cancelMetaOf(params, "send_now_stop_background", "stop_background")); // Stop them and send: head goes next
  // Send Now can precede the session list. Restore identity and cwd before
  // checking the saved queue, but never overwrite a live worker's queue.
  if (!runner) restorePersonaSession(rawId);
  const cliCheck = refuseCliOpen(rawId);
  if (cliCheck) await cliCheck;
  const queue = getQueue(pid), head = queue.find(sendable);
  if (!head) throw queueRejected(pid, "send_now", "no_sendable_head", unconfirmedQueue());
  if (!runner) {
    if (detectStuckIdleSession(rawId)) await recoverStuckIdleSession(rawId, "send_now");
    if (hasLiveWork(pid) || isNativeBusy(rawId)) {
      throw queueRejected(pid, "send_now", "live_work", queuedPromptBusy("agy_prompt_busy"), "agy_prompt_busy");
    }
  }
  // Refresh the worker profile before a live handoff or a restored queue.
  const update = writeBoundary === undefined ? undefined :
    assistantWriteProfile(params, isAssistant(rawId) && !isInboxSession(rawId) && !isGuestSession(rawId));
  if (update) rememberAssistantWriteProfile(rawId, update);
  if (!runner) {
    // Older nodes need proof that writes are unrestricted (#34785).
    const freshVerifiedAuthority = Number.isSafeInteger(update?.generation) && update.generation > 0;
    const markerAuthorityOK = writeBoundary === undefined ? persistedWriteBoundaryOff() : freshVerifiedAuthority;
    const changed = detail => queueRejected(pid, "send_now", detail,
      new RpcError(queueNotice("review"), "queue_changed", { delivered: "none" }));
    // Commit resume keys only after the entire queue passes validation.
    // Otherwise a later edit could persist a partial migration and lose review markers.
    const planned = queue.map(entry => {
      if (!entry.recovered || !sendable(entry)) return { entry };
      // Isolated sessions need fresh attestation tokens the journal never stores: never auto-resume.
      if (isInboxSession(rawId) || isGuestSession(rawId)) throw changed("isolated_session");
      const storedKey = entry.input.resumeKey;
      // A per-turn orchestrator override is never journaled or rebuilt: always Edit/resend.
      if (storedKey === RESUME_REVIEW_ORCH_KEY) throw changed("orchestrator_key");
      // The journal stores only text/images/id/key. Rebuild the session-scoped params.
      const next = prepareEntry(rawId, pid, { ...entry.params });
      if (Object.keys(next.params).some(k => RESUME_HARD_REVIEW_PARAM_KEYS.has(k))) throw changed("protected_params");
      // A saved queue cannot prove write authority. Only a fresh profile can replace it.
      if (!freshVerifiedAuthority && hasActiveWriteAuthority(rawId, next.params)) throw changed("write_authority");
      const commitKey = resumeSettingsFingerprint(rawId, next);
      if (storedKey === RESUME_REVIEW_KEY) {
        if (!markerAuthorityOK) throw changed("review_key");
      } else if (typeof storedKey !== "string" || !storedKey) {
        if (!markerAuthorityOK) throw changed("keyless_boundary_unknown");
      } else if (storedKey !== commitKey && storedKey !== resumeSettingsFingerprint(rawId, next, true)) {
        throw changed("fingerprint_mismatch");
      }
      return { entry, next, commitKey };
    });
    const resumed = planned.map(plan => {
      if (!plan.next) return plan.entry;
      plan.entry.input.resumeKey = plan.commitKey; // commit only after full validation
      return { ...plan.next, input: plan.entry.input };
    });
    queuedTurns.set(pid, resumed);
    const first = shiftQueue(pid, resumed.find(sendable));
    first.fromQueue = true;
    log(JSON.stringify({
      event: "agy_queue_resumed",
      session: rawId,
      reason: "send_now",
      remaining: queuedTurns.get(pid)?.length ?? 0,
    }));
    return startQueue(rawId, pid, first);
  }
  if (runner.acp && detectStuckIdleSession(rawId, runner.acp)) {
    const recovered = await recoverStuckIdleSession(rawId, "send_now", { acp: runner.acp });
    if (recovered) {
      if (head.recovered) {
        await waitBounded(runner.promise.catch(() => {}), Math.min(interruptSettleMs, 2e3));
        if (!activeTurns.get(pid) && !afterStuckRecovery && queueHead(pid)) {
          return sendNow({ ...params, _afterStuckRecovery: true });
        }
      }
      return;
    }
  }
  if (runner.turn?.compactStopping || steerHead(rawId, pid, runner, head)) return;
  if (runner?.waiting && (!runner.finishPending || released(runner.turn))) {
    // #32423: an open prompt that cannot hand off the head is not a permanent
    // busy rejection. When the held wait is safe to cancel (no owner question),
    // cancel it and fall through to cancelPrompt; the unchanged FIFO pump then
    // admits the preserved head as a fresh turn. Busy survives only when
    // cancellation is unsafe (a pending approval/question).
    const escape = decideSendNowEscape({
      hasHead: true,
      waiting: true,
      finishPending: !!runner.finishPending,
      released: released(runner.turn),
      nativeOpen: !!runner.nativePrompt.open,
      handoffEligible: handoffEligible(rawId, runner, head),
      cancelAvailable: !permissionAsks.get(rawId)?.size,
    });
    if (escape.op === "busy") throw queueRejected(pid, "send_now", "background_tasks", queuedPromptBusy());
    if (escape.op === "wake") {
      runner.nativePrompt.wake();
      return;
    }
  }
  const { turn } = runner;
  if (turn) {
    const by = await awaitExported(rawId, turn);
    // Not when it ended or was stopped meanwhile, nor when the message was withdrawn.
    if (activeTurns.get(pid) === runner && runner.turn === turn && !turn.cancelled && queuedTurns.get(pid)?.includes(head)) {
      turn.cutFor = head;
      turn.exportedBy = by; // one second in all, before and after the cut
      await cancelPrompt(rawId, turn, cancelMetaOf(params, "send_now_cut", "promote_queued"));
    }
  }
  rt.sessionsChanged(0);
}
const cancelMetaOf=(p,ds,dr)=>{const s=sanitizeCancelToken(p?.source,ds);return{path:s,source:s,reason:sanitizeCancelToken(p?.reason,dr)}};
async function cancelPrompt(rawId,running,meta={}){selfCancels.set(rawId,Date.now());const source=sanitizeCancelToken(meta?.source,"cancel_turn"),reason=sanitizeCancelToken(meta?.reason,source),path=sanitizeCancelToken(meta?.path,source),{tools,replyChars}=turnCancelStats(running),m={path,source,reason,tools,replyChars};running&&(cancelling.add(rawId),running.cancelled=!0,running.cancelMeta=m,running.cancelDeadline??=workClock()+interruptSettleMs,running.retry?.abort()),withdrawPermissionAsks(rawId,"interrupted"),await acpOf(rawId)?.cancel(rawId,path,m)}async function cancelTurn(rawId,meta={}) {
  const pid = toPersonaId(rawId), runner = activeTurns.get(pid);
  const autonomous = autonomousTurns.has(pid) && retireAutonomousTurn(rawId, readConversationStates().get(rawId));
  if (autonomous) cancelling.add(rawId);
  if (runner?.turn) runner.turn.discardPending = true;
  if (runner?.pendingSteers) runner.pendingSteers.length = 0;
  let failure;
  try {
    checkQueue(rawId);
    queuedInputs.clear(rawId);
  } catch (error) {
    // Storage trouble must never suppress Stop or let the next input run after it.
    failure = error?.code === "queue_unavailable" ? error : queueRejected(pid, "interrupt", "checkpoint_error", queueFailure());
    if (runner) runner.parkQueue = true;
  }
  if (!failure) {
    for (const entry of queuedTurns.get(pid) ?? []) entry.reject?.(new RpcError("request cancelled", "cancelled", { delivered: "none" }));
    if (queuedTurns.delete(pid)) rt.sessionsChanged(0);
  }
  runner?.nativePrompt?.wake();
  try {
    await cancelPrompt(rawId, runner?.turn, meta);
    if (failure) throw failure;
    return runner;
  } finally {
    if (autonomous && !activeTurns.has(pid)) cancelling.delete(rawId);
  }
}
async function interrupt(params){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId),interactive=params?.interactive===!0,settleMs=interactive?Math.min(interruptSettleMs,INTERACTIVE_INTERRUPT_SETTLE_MS):interruptSettleMs;if(rewinding.has(pid))throw new RpcError("The conversation is being rewound","busy");if(forking.has(pid))throw new RpcError("The conversation is being forked","busy");const hadQueued=queuedTurns.has(pid),autonomous=autonomousTurns.has(pid),native=nativeStateOf(rawId),running=await cancelTurn(rawId,cancelMetaOf(params,interactive?"user_interrupt":"rpc_interrupt",interactive?"interactive_stop":"interrupt"));if(!running?.promise){if(detectStuckIdleSession(rawId)){await recoverStuckIdleSession(rawId,"interrupt");return{settled:!0}}if(nativeWorking(native)){markStaleWorking(rawId,native.step_count);rt.sessionsChanged(0);return{settled:!0}}if(!hadQueued&&!autonomous){const native=withoutStaleWorking(rawId,readConversationStates().get(rawId)),bg=sessionBackground(rawId,exportedTranscriptOf(rawId).steps,native,"");if(bg.background?.length)throw new RpcError("This turn had already ended, so nothing was interrupted. Its background work is still running; stop it in the terminal on that computer.","turn_over_background",{delivered:"none"})}return}let timer;const cancelledTurn=running.turn,ended=await Promise.race([running.promise.then(()=>!0,()=>!0),new Promise(resolve2=>{timer=setTimeout(()=>resolve2(!1),settleMs)})]);clearTimeout(timer);if((!ended||cancelledTurn?.cancelUnconfirmed)&&(stuckRecoveries.has(rawId)||running.acp&&detectStuckIdleSession(rawId,running.acp,{allowCancelUnconfirmed:!0}))){const recovered=await(stuckRecoveries.get(rawId)||recoverStuckIdleSession(rawId,"interrupt_cancel_unconfirmed",{acp:running.acp,allowCancelUnconfirmed:!0}));if(recovered){await waitBounded(running.promise.catch(()=>{}),Math.min(interruptSettleMs,2e3));if(!activeTurns.has(pid))return{settled:!0}}}return ended&&(!cancelledTurn?.cancelUnconfirmed||cancelledTurn?.stuckRecovered)&&!activeTurns.has(pid)?{settled:!0}:interactive?{settled:!1,state:"cancelling"}:void 0}async function rename(params){const rawId=ownedId(params.session_id),raw=typeof params.title=="string"?params.title.replace(/\s+/g," ").trim():"",title=raw?[...raw].slice(0,1000).join("").trim():"";if(brainCandidateCache.delete(rawId),!title)return;sessionTitles.set(rawId,title),manualTitles.add(rawId);const dir=brainDirOf(rawId);if(!existsSync(dir)&&(personaSessions.has(rawId)||existsSync(join(agyDir,"conversations",`${rawId}.db`))||readCacheMetadata().convs?.[rawId]))try{ensureBrainDir(rawId)}catch{}writePrivate(dir,PERSONA_TITLE,title),persistPersonaSession(rawId),rt.sessionsChanged(0)}async function close(params){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId),acp=acpOf(rawId);brainCandidateCache.delete(rawId);if(forking.has(pid))throw new RpcError("The conversation is being forked","fork_turn_running");if(rewinding.has(pid))throw new RpcError("The conversation is being rewound","busy");persistPersonaSession(rawId,{closed:!0,deferred:!1}),archived.add(rawId),assistantWriteProfiles.delete(rawId),readonlyProfiles.delete(rawId),unreadableSessions.delete(rawId),sentMsgVersions.delete(rawId),mediaProjectionHandoffs.delete(rawId),deferredStarts.delete(rawId),missedWakes.delete(rawId),forkSeeds.delete(rawId),forkOptions.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),workerBgCache.delete(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),deleteListSummary(rawId),clearSummaryLag(rawId),clearWatchedPoll(toPersonaId(rawId)),clearExportPoll(rawId),unexportedTurns.delete(rawId),sessionWindows.delete(rawId),sessionAvailableModes.delete(rawId),promptRetries.delete(rawId),writePromptRetries(brainDirOf(rawId),[]),promptNotices.delete(rawId),settledTurns.delete(rawId),lastPushedTurnEnd.delete(toPersonaId(rawId)),dirtyLiveSeqs.delete(toPersonaId(rawId)),inboxSessions.delete(rawId),guestSessions.delete(rawId),a2aTokens.delete(toPersonaId(rawId)),removePolicy(policyRoot,rawId),removePolicy(taskRulesRoot,rawId),clearMemory(rawId);try{await cancelTurn(rawId,cancelMetaOf(params,"session_close",params?.idle_retire?"idle_retire":params?.force?"force_close":"close"));if(acp?.isAsst)await retireAssistantAcp(acp,void 0,"session_closed");else if(acp){acp.evictSession(rawId);if(acp.proc&&acp.ready)try{await withAcp(acp,()=>acp.closeSession(rawId,{noSpawn:!0}))}catch{}}}finally{!acp?.isAsst&&!activeTurns.has(pid)&&!cutChecks.has(rawId)&&!autoFallbacks.has(rawId)&&acpPool.sessionPools.delete(rawId),rt.sessionsChanged()}}function checkRewindable(params,rawId,pid){if(isInboxSession(rawId)||isGuestSession(rawId))throw new RpcError("Isolated sessions cannot be rewound","rewind_unsupported");if(params.restore!=="conversation")throw new RpcError("This session supports conversation rewind","rewind_unsupported");const tid=typeof params.target_item_id=="string"?params.target_item_id.trim():"";if(!tid&&(typeof params.prompt!="string"||!params.prompt.trim()||!Number.isInteger(params.occurrence)||params.occurrence<1)||params.prompts_after!==void 0&&(!Number.isInteger(params.prompts_after)||params.prompts_after<0))throw new RpcError("A rewind needs the message and its current position","bad_params");if(rewinding.has(pid)||forking.has(pid)||hasLiveWork(pid)||cancelling.has(rawId)||permissionAsks.get(rawId)?.size||isNativeBusy(rawId))throw new RpcError("Wait for the current turn to finish before rewinding","rewind_busy");if(archived.has(rawId))throw new RpcError("The session is closed","rewind_unsupported")}async function rewind(params){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId);brainCandidateCache.delete(rawId);const cliCheck=refuseCliOpen(rawId);cliCheck&&await cliCheck;checkRewindable(params,rawId,pid);const cwd=sessionCwds.get(rawId)||home,isAsst=isAssistant(rawId,params.assistant),roProfile=resolveEnforceReadonly(params,rawId,{requireExplicitSandbox:!1});roProfile?rememberReadonlySession(rawId,roProfile):rememberAssistantWriteProfile(rawId,assistantWriteProfile(params,isAsst));const acp=acpFor(rawId,isAsst,params.env,params.channel,cwd,{enforceReadonly:!!roProfile,readonlyProfile:roProfile});rewinding.add(pid);try{return await busyCall(acp,()=>rewindConversation(params,acp,isAsst))}finally{rewinding.delete(pid),want&&maybeExit()}}async function fork({session_id,at_item_id="",assistant,env,channel,permission_mode,mode,model,effort,...fields}){const rawId=ownedId(session_id),pid=toPersonaId(rawId);brainCandidateCache.delete(rawId);if(isInboxSession(rawId)||isGuestSession(rawId))throw new RpcError("Isolated sessions cannot be forked","fork_unsupported");const missing=()=>new RpcError("Antigravity conversation not found","not_found"),busy=()=>new RpcError("Wait for the current turn to finish before branching","fork_turn_running"),mismatch=()=>new RpcError("The selected reply changed. Reload the conversation before branching","fork_mismatch"),native=nativeStateOf(rawId),pending=unexportedTurns.get(rawId);if(archived.has(rawId)||!/^[\da-f-]{36}$/i.test(rawId)||!native&&!createdAt.has(rawId)&&!existsSync(brainDirOf(rawId)))throw missing();const cliCheck=refuseCliOpen(rawId);if(cliCheck&&await cliCheck,forking.has(pid)||rewinding.has(pid)||hasLiveWork(pid)||cancelling.has(rawId)||permissionAsks.get(rawId)?.size||!pending&&nativeWorking(native)&&!isAbandonedNativeWorking(rawId,native))throw busy();if(typeof at_item_id!="string")throw mismatch();const deadline=Date.now()+exportSettleTimeoutMs,{convs,cwdByConv}=readCacheMetadata(),summary=convs[rawId]?.summary,cwd=sessionCwds.get(rawId)||workspacePathOf(native,workspacePathOf(summary,cwdByConv[rawId]||home,skipPolicyDir),skipPolicyDir),isAsst=isAssistant(rawId,assistant,cwd),roProfile=resolveEnforceReadonly(fields,rawId,{requireExplicitSandbox:!1}),overrideMode=[permission_mode,mode].find(v=>typeof v=="string"&&VALID_MODES.has(v));if(roProfile&&overrideMode&&overrideMode!=="default")throw new RpcError("Enforced read-only sessions only support default permission mode","modes_unsupported");roProfile?rememberReadonlySession(rawId,roProfile):rememberAssistantWriteProfile(rawId,assistantWriteProfile(fields,isAsst));const acp=acpFor(rawId,isAsst,env,channel,cwd,{enforceReadonly:!!roProfile,readonlyProfile:roProfile}),projected=pending&&at_item_id&&withModeNotice(rawId,{steps:[...pending.base.steps,...pending.steps]}).steps,overrideModel=typeof model=="string"&&model.trim()?configuredModel(model):"",overrideEffort=typeof effort=="string"&&effort.trim()?effort.trim():"",priorMode=readStoredMode(rawId),priorExplicitModel=readStoredModel(rawId)||"",priorModel=sessionModels.get(rawId)||priorExplicitModel,priorEffort=priorMode?.effort||"";forking.add(pid);try{return await busyCall(acp,async()=>{await loadSession(acp,rawId,cwd,await mcpServersFor(pid,isAsst),extraDirsFor(rawId));let rawTranscript=readTranscript(brainDirOf(rawId),!0),transcript=exportedTranscriptOf(rawId,rawTranscript),snapshot;const fetchIdleSnapshot=async()=>{const snap=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,trajectoryVerbosity:"CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",disableRehydration:!0});if(snap.trajectory?.cascadeId!==rawId)throw missing();if(snap.status!=="CASCADE_RUN_STATUS_IDLE")throw busy();return snap},reconcileCutForFork=(raw,nativeSteps)=>{const current=nativeCuts.get(rawId);if(!current)return{changed:!1,stale:!1};const actual=nativeSteps.length,nativeNow=nativeStateOf(rawId);if(actual===0&&(Number.isInteger(nativeNow?.step_count)?nativeNow.step_count>0:current.limit>0))return{changed:!1,stale:!0};const commit=(deleteOnly,nextSkip)=>{const maxBefore=maxStepIndex(exportedTranscriptOf(rawId,raw).steps);deleteOnly?nativeCuts.delete(rawId):rememberCut(rawId,raw,actual,nativeNow,nextSkip);const exportedAfter=exportedTranscriptOf(rawId,raw).steps,maxAfter=maxStepIndex(exportedAfter),notice=modeNotices.get(rawId);return notice&&maxAfter<maxBefore&&maxAfter<notice.at&&modeNotices.delete(rawId),readSteeredInputs(rawId).length&&pruneSteeredInputs(rawId,explicitInputs(exportedAfter)),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),clearSessionReadFlights(rawId),syncTranscriptAppendAsync(rawId).catch(()=>{}),rt.sessionsChanged(),{changed:!0,stale:!1}},matched=cutMatches(current,raw),exportMatches=nativeExportMatches(raw,nativeSteps),maxStep=maxNumericStepIndex(raw.steps);if(!matched||current.limit!==actual&&exportMatches)return exportMatches&&maxStep>=actual?commit(!1):commit(!0);const skip=current.skip,hasNativeContent=nativeSteps.some(s=>s.userInput||s.plannerResponse),stepAlignedWith=(step,pos,bounds)=>{const d=sparseToDense(step.step_index??pos,bounds);if(d<0||d>=actual||nativeSteps[d]?.type!==`CORTEX_STEP_TYPE_${step.type}`)return!1;const nt=nativeSteps[d].metadata?.createdAt,et=step.created_at;if(nt&&et){const a=Date.parse(nt),b=Date.parse(et);if(!Number.isFinite(a)||!Number.isFinite(b)||Math.floor(a/1e3)!==Math.floor(b/1e3))return!1}if(!hasNativeContent||step.truncated_fields?.includes("content"))return!0;if(step.type==="USER_INPUT"&&nativeSteps[d].userInput){const t=(nativeSteps[d].userInput.items||[]).map(item2=>item2.text||"").join("\n");return comparableInput(t)===comparableInput(step.content||"")}if(step.type==="PLANNER_RESPONSE"&&nativeSteps[d].plannerResponse)return(nativeSteps[d].plannerResponse.response||"")===(step.content||"");return!0};if(skip.length%2===1&&actual>current.limit){const end=raw.steps.at(current.limit-actual)?.step_index;if(end>skip.at(-1)){const bounds=[...skip,end],cand=keptSteps(raw.steps,bounds);if(cand.length>=actual&&nativeSteps.every((step,pos)=>nativeStepMatchesExport(step,cand[pos])))return commit(!1,cand[actual]?cutFrom(bounds,cand[actual].step_index):bounds)}if(hasNativeContent)for(let i=0;i<raw.steps.length;i++){const candEnd=raw.steps[i]?.step_index;if(!(candEnd>skip.at(-1)))continue;const bounds=[...skip,candEnd],cand=keptSteps(raw.steps,bounds);if(cand.some((s,pos)=>sparseToDense(s.step_index??pos,bounds)>=current.limit)&&cand.every((s,pos)=>stepAlignedWith(s,pos,bounds)))return commit(!1,bounds)}}const kept=keptSteps(raw.steps,skip);if(actual<kept.length&&nativeSteps.every((step,pos)=>nativeStepMatchesExport(step,kept[pos])))return commit(!1,cutFrom(skip,kept[actual].step_index));if(hasNativeContent&&skip.length%2===0){let p=0;for(;p<actual&&p<kept.length&&nativeStepMatchesExport(nativeSteps[p],kept[p]);)p++;if(p<actual&&p<kept.length){const tailStart=raw.steps.at(p-actual)?.step_index,prefixSkip=cutFrom(skip,kept[p].step_index);if(tailStart>prefixSkip.at(-1)){const bounds2=[...prefixSkip,tailStart],cand2=keptSteps(raw.steps,bounds2);if(cand2.length>=actual&&nativeSteps.every((step,pos)=>nativeStepMatchesExport(step,cand2[pos])))return commit(!1,cand2[actual]?cutFrom(bounds2,cand2[actual].step_index):bounds2)}}}return{changed:!1,stale:skip.length%2===1&&actual>current.limit||!kept.every((s,pos)=>stepAlignedWith(s,pos,skip))}};let waited=!1;pending&&nativeCuts.has(rawId)&&!pendingReplaced(rawId,pending,transcript)&&(snapshot=await fetchIdleSnapshot(),reconcileCutForFork(rawTranscript,snapshot.trajectory.steps||[]).changed&&(transcript=exportedTranscriptOf(rawId,rawTranscript)));for(;pending&&!pendingReplaced(rawId,pending,transcript);){const remaining=deadline-Date.now();if(stopped||remaining<=0)throw busy();waited=!0;const prevLen=rawTranscript.steps.length,prevRev=rawTranscript.revision;await new Promise(resolve2=>setTimeout(resolve2,Math.min(exportPollMs,remaining))),rawTranscript=readTranscript(brainDirOf(rawId),!0),nativeCuts.has(rawId)&&((!snapshot||rawTranscript.steps.length!==prevLen||rawTranscript.revision!==prevRev||(nativeCuts.get(rawId)?.skip.length??0)%2===1||(snapshot.trajectory.steps||[]).length<=(nativeCuts.get(rawId)?.limit??-1))&&(snapshot=await fetchIdleSnapshot()),reconcileCutForFork(rawTranscript,snapshot.trajectory.steps||[])),transcript=exportedTranscriptOf(rawId,rawTranscript)}if(!snapshot||waited)snapshot=await fetchIdleSnapshot();const trajectory=snapshot.trajectory.steps||[];let cutStale=!1;if(nativeCuts.has(rawId)){const rec=reconcileCutForFork(rawTranscript,trajectory);rec.changed&&(transcript=exportedTranscriptOf(rawId,rawTranscript)),cutStale=rec.stale}const activeCut=nativeCuts.get(rawId),activeSkip=cutMatches(activeCut,rawTranscript)?activeCut.skip:null;let index=-1;if(at_item_id){if(cutStale)throw mismatch();const exportedIdx=forkReplyIndex(rawId,at_item_id,transcript,projected,pending),targetIdx=exportedIdx===void 0?void 0:activeSkip?sparseToDense(exportedIdx,activeSkip):exportedIdx;if(targetIdx===void 0||targetIdx<0||(index=forkStepIndex(targetIdx,trajectory),index===void 0))throw mismatch()}const result=await acp.nativeRequest("ForkConversation",{sourceCascadeId:rawId,forkAtStepIndex:index,targetForkWorkspace:"FORK_TARGET_CURRENT_WORKSPACE",sourceWorkspaceUris:[pathToFileURL(cwd).href]}),newId=result.newCascadeId;if(typeof newId!="string"||!/^[\da-f-]{36}$/i.test(newId)||newId===rawId)throw new RpcError("Antigravity returned an invalid branch","fork_failed");const sessionId=toPersonaId(newId),now=Date.now();try{brainCandidateCache.delete(newId),createdAt.set(newId,now),sessionCwds.set(newId,cwd);const last=result.forkedAtStepIndex??(index<0?trajectory.length-1:index),clampedLast=trajectory.length?Math.min(last,trajectory.length-1):-1,lastStepIndex=cutStale||clampedLast<0?-1:activeSkip?denseToSparse(clampedLast,activeSkip):clampedLast,keptPrefix=lastStepIndex<0?[]:transcript.steps.filter((step,position)=>(step.step_index??position)<=lastStepIndex),prefix2=activeSkip?keptPrefix.map((step,position)=>{const dense=sparseToDense(step.step_index??position,activeSkip),{native_step_index:_drop,...rest}=step;return dense>=0?{...rest,step_index:dense}:rest}):keptPrefix;prefix2.length&&(forkSeeds.set(newId,prefix2),forkSeeds.size>maxSessions&&forkSeeds.delete(forkSeeds.keys().next().value)),isAsst&&assistants.add(sessionId);const keptSteers=readSteeredInputs(rawId).filter(e=>e.ordinal<=explicitInputs(prefix2));if(keptSteers.length){steeredInputs.set(newId,keptSteers);try{ensureBrainDir(newId),writePrivate(brainDirOf(newId),STEERED_INPUTS,JSON.stringify(keptSteers))}catch{}}const sourceMode=priorMode?.mode||priorMode?.modeSource?priorMode:readStoredMode(rawId),recordedModel=prefix2.length&&stepsToItems(prefix2,{summaryOnly:!0}).usage?.model||"",chCat=catalogFor(acp.channelSpec),transcriptModel=resolveRecordedModel(acp,acp.channelSpec,recordedModel)||"",catalogModel=transcriptModel?chCat.find(entry=>entry.id===transcriptModel):void 0,nextModel=overrideModel||priorModel||transcriptModel,nextModelEntry=nextModel?chCat.find(entry=>entry.id===nextModel):void 0,nextEffort=overrideEffort||(overrideModel?nextModelEntry?.default_effort||"":priorModel?priorEffort||nextModelEntry?.default_effort||"":transcriptModel?catalogModel?.default_effort||"":priorEffort),forkEffort=overrideEffort||(nextEffort&&(!nextModel||nextModelEntry?.default_effort!==nextEffort)?nextEffort:""),nextMode=overrideMode?{mode:overrideMode,requestedMode:overrideMode,modeSource:"explicit"}:sourceMode?.modeSource==="explicit"&&VALID_MODES.has(sourceMode.requestedMode)?{mode:sourceMode.requestedMode,requestedMode:sourceMode.requestedMode,modeSource:"explicit"}:sourceMode?.modeSource==="settings"?{modeSource:"settings",...sourceMode.mode?{mode:sourceMode.mode}:{},...sourceMode.autoRefused?{autoRefused:!0}:{}}:!sourceMode?.modeSource&&sourceMode?.mode==="bypassPermissions"&&configuredMode()==="bypassPermissions"?{modeSource:"settings",mode:"bypassPermissions"}:VALID_MODES.has(sourceMode?.mode)&&sourceMode.mode!=="default"?{mode:sourceMode.mode,requestedMode:sourceMode.mode,modeSource:"explicit"}:null;const persistMode=nextMode?.modeSource==="explicit",persistModel=!!nextModel&&!!(overrideModel||priorExplicitModel);(nextMode||nextEffort)&&sessionModes.set(newId,{...nextMode,...nextEffort?{effort:nextEffort}:{}}),nextModel&&sessionModels.set(newId,nextModel),persistModel&&explicitModels.set(newId,nextModel);if(persistMode||persistModel){const brainRoot=join(agyDir,"brain");try{let bs;try{bs=lstatSync(brainRoot)}catch(e){e?.code==="ENOENT"&&lstatSync(agyDir).isDirectory()&&(mkdirSync(brainRoot,{mode:448}),bs=lstatSync(brainRoot))}if(bs?.isDirectory()){try{mkdirSync(brainDirOf(newId),{mode:448})}catch(e){if(e?.code!=="EEXIST")throw e}persistMode&&persistSessionMode(newId),persistModel&&persistSessionModel(newId)}}catch{}}(nextModel||forkEffort)&&(forkOptions.set(newId,{...nextModel?{model:nextModel,explicitModel:!!overrideModel}:{},...forkEffort?{effort:forkEffort,explicitEffort:!!overrideEffort}:{}}),forkOptions.size>maxSessions&&forkOptions.delete(forkOptions.keys().next().value));const effMode=effectiveModeOf(newId),effEffort=sessionModes.get(newId)?.effort,given=readConversationStates().get(newId)?.title||sessionTitles.get(rawId)||native?.title||summary?.Title,prompted=!given&&previewTitle(summary?.Preview),title=given||prompted||(cwd?basename(cwd):displayName);roProfile&&rememberReadonlySession(newId,roProfile);const srcTaskRules=readPolicy(taskRulesRoot,rawId);srcTaskRules&&syncPolicy(taskRulesRoot,newId,srcTaskRules);const forkCaps=sessionCapabilitiesOf(newId,isAsst),roScope=readonlyPoolScope(roProfile);return given&&sessionTitles.set(newId,given),!isAsst&&acpPool.bindSession(newId,acp.channelSpec,cwd,roScope||""),(personaSessions.has(rawId)||acp.channelSpec.key!==defaultChannel.key||!!roProfile||!!srcTaskRules)&&rememberPersonaSession(newId,cwd,acp,{awaiting_first_message:prefix2.length===0}),rt.sessionsChanged(0),{session_id:sessionId,session:{session_id:sessionId,cwd,title,...prompted?{title_source:"prompt"}:{},status:"idle",launcher:launcherName,updated_at:new Date(now).toISOString(),...nextModel?{model:nextModel}:{},...effMode&&effMode!=="default"?{permission_mode:effMode}:{},...effEffort?{effort:effEffort}:{},...forkCaps?{capabilities:forkCaps}:{}}}}catch(err){createdAt.delete(newId),sessionCwds.delete(newId),forkSeeds.delete(newId),steeredInputs.delete(newId),assistants.delete(sessionId),readonlySessions.delete(newId),readonlyProfiles.delete(newId),sessionModes.delete(newId),sessionModels.delete(newId),explicitModels.delete(newId),forkOptions.delete(newId),sessionTitles.delete(newId),personaSessions.delete(newId),checkedPersonaSessions.delete(newId),acpPool.sessionPools.delete(newId),removePolicy(taskRulesRoot,newId),archived.add(newId);try{await acp.closeSession(newId)}catch{}throw rt.sessionsChanged(),err}})}catch(error){throw error.code==="not_found"?missing():error}finally{forking.delete(pid),want&&maybeExit()}}function forkReplyIndex(rawId,itemId,transcript,projected,pending){if(projected){const position2=forkReplyPosition(itemId,projected),reply=projected[position2];if(reply&&(reply.native_step_index??reply.step_index??position2)>maxStepIndex(pending.base.steps))return exportedReplyIndex(projected.slice(0,position2),reply.content.trim(),transcript.steps)}const steps=withModeNotice(rawId,transcript).steps,position=forkReplyPosition(itemId,steps),step=steps[position];return step?step.native_step_index??step.step_index??position:void 0}function exportedReplyIndex(beforeReply,replyText,exported){const turn=explicitInputs(beforeReply),prompt=beforeReply.findLast(explicitInput);if(!prompt)return;const promptText=cleanUserText(prompt.content);let inputs=0,index;for(const[offset,step]of exported.entries()){if(explicitInput(step)&&++inputs===turn){const shown=cleanUserText(step.content);if(shown!==promptText&&shown.replace(/^\/plan\s+/,"")!==promptText)return}if(inputs>turn)break;if(inputs===turn&&step.type==="PLANNER_RESPONSE"&&typeof step.content=="string"&&step.content.trim()===replyText){if(index!==void 0)return;index=step.step_index??offset}}return index}async function rewindConversation(params,acp=acpPool.forSession(ownedId(params.session_id)),isAsst=isAssistant(ownedId(params.session_id),params.assistant)){const rawId=ownedId(params.session_id),pid=toPersonaId(rawId);let reverted=!1;try{const cwd=sessionCwds.get(rawId)||home;await loadSession(acp,rawId,cwd,await mcpServersFor(pid,isAsst),extraDirsFor(rawId));const snapshot=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,verbosity:"CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",trajectoryVerbosity:"CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",disableRehydration:!0});if(snapshot.trajectory?.cascadeId!==rawId)throw new RpcError("The native conversation changed","rewind_mismatch");if(snapshot.status!=="CASCADE_RUN_STATUS_IDLE")throw new RpcError("The native conversation is busy","rewind_busy");const notice=modeNotices.get(rawId),before=withModeNotice(rawId,transcriptOf(rawId));if(params.expected_history&&before.history!==params.expected_history)throw new RpcError("The conversation changed before rewinding. Reload and try again","rewind_mismatch");const squash=text=>text.replace(/\s+/g,""),transcript=readTranscript(brainDirOf(rawId),!0),cut=nativeCuts.get(rawId),view=cutMatches(cut,transcript)&&cut.skip[1]>=0&&keptSteps(transcript.steps,cut.skip),inputs=(snapshot.trajectory.steps||[]).flatMap((step,index)=>step.type==="CORTEX_STEP_TYPE_USER_INPUT"&&step.metadata?.source==="CORTEX_STEP_SOURCE_USER_EXPLICIT"?[{index,text:cleanUserText((step.userInput?.items||[]).map(item2=>item2.text||"").join("\n")),shown:cleanUserText((view?view[index]:transcript.steps.find(entry=>entry.step_index===index))?.content)}]:[]),tid=typeof params.target_item_id=="string"?params.target_item_id.trim():"";let target;if(tid){const{items:all}=await mapTranscriptItemsAsync(rawId,before,{full:!1,includeMedia:!0}),hit=all.find(entry=>entry.id===tid||!tid.includes("@")&&entry.id.replace(/@[^#]+/,"")===tid);if(!hit)throw new RpcError("The selected message moved. Reload the conversation before rewinding","rewind_mismatch");if(hit.role!=="user"||hit.queued||hit.wake||hit.from||hit.injected||hit.kind!=="text"&&hit.kind!=="image")throw new RpcError("Only your own messages can be edited or rewound","rewind_unsupported");target=inputs.find(input=>{const idx=view?view[input.index]?.step_index:input.index;return idx>=0&&(notice&&idx>=notice.at?idx+1:idx)+1===hit.seq})}else target=inputs.filter(input=>{const shown=input.shown||input.text;return squash(shown)===squash(params.prompt)&&squash(shown.replace(/^\/plan\s+/,""))===squash(input.text)}).at(-params.occurrence);const from=view?view[target?.index]?.step_index:target?.index;if(!(from>=0)||!tid&&params.prompts_after!==void 0&&inputs.length-1-inputs.indexOf(target)!==params.prompts_after)throw new RpcError("The selected message moved. Reload the conversation before rewinding","rewind_mismatch");const rawNative=readConversationStates().get(rawId),wasStale=staleWorkingAt.has(rawId)||nativeWorking(rawNative)&&!nativeWorking(withoutStaleWorking(rawId,rawNative));await acp.nativeRequest("RevertToCascadeStep",{cascadeId:rawId,stepIndex:target.index-1,conversationOnly:!0,suppressErrorStep:!0}),reverted=!0,clearMediaBudget(join(agyDir,GUARD_PLUGIN),rawId),clearExportPoll(rawId),unexportedTurns.delete(rawId),sessionWindows.delete(rawId),dirtyLiveSeqs.delete(pid);let clearedSent=!1;for(const k of sentMsgIds.keys())k.startsWith(`${rawId}:`)&&(sentMsgIds.delete(k),clearedSent=!0);clearedSent&&bumpSentMsgVersion(rawId),lastPushedHistory.set(pid,before.history),lastPushedSeq.set(pid,stepsMaxSeq(before.steps)),lastPushedCommitted.delete(pid),settledTurns.delete(rawId),noCutChecks.delete(rawId),deleteListedTranscript(rawId),deleteRollingTail(rawId),deleteListedIncState(rawId),deleteNavHighlightIndex(rawId),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),clearSummaryLag(rawId),lastPushedTurnEnd.delete(pid),writePrivate(brainDirOf(rawId),TURN_COMPLETION,"");const after=await acp.nativeRequest("GetCascadeTrajectory",{cascadeId:rawId,disableRehydration:!0});if(after.trajectory?.cascadeId!==rawId||(after.trajectory.steps||[]).length!==target.index)throw new RpcError("The native conversation changed during rewind. Reload its history","rewind_failed");rememberCut(rawId,readTranscript(brainDirOf(rawId),!0),target.index,readConversationStates().get(rawId),cutFrom(view?cut.skip:[],from)),missedWakes.delete(rawId);const exportedAfter=exportedTranscriptOf(rawId).steps,noticeAfter=modeNotices.get(rawId);noticeAfter&&(from<=noticeAfter.at||maxStepIndex(exportedAfter)<noticeAfter.at)&&modeNotices.delete(rawId),clearExtOutputSizeCache(brainDirOf(rawId)),clearCheckpointIndexes(brainDirOf(rawId)),clearSessionReadFlights(rawId),pruneSteeredInputs(rawId,explicitInputs(exportedAfter));const deadline=Date.now()+5e3;for(;readConversationStates().get(rawId)?.step_count!==target.index;){if(Date.now()>=deadline)throw new RpcError("The native rewind completed and its history is still synchronizing","rewind_failed");await new Promise(resolve2=>setTimeout(resolve2,50))}const syncedCut=nativeCuts.get(rawId);return syncedCut&&(syncedCut.state=nativeCutState(readConversationStates().get(rawId))),wasStale&&markStaleWorking(rawId,target.index),clearSessionReadFlights(rawId),rt.streamEnd(pid),syncTranscriptAppend(rawId),bumpWatchedPoll(pid),rt.sessionsChanged(),{prompt:target.text,restore:"conversation",code_restored:!1,input_cleared:!0,history:withModeNotice(rawId,transcriptOf(rawId)).history,first_message:target.index===0}}finally{if(reverted){
  // RevertToCascadeStep mutates the cascade in place, so the ACP update stream still holds the pre-rewind
  // trajectory cursor. Drop the loaded session even when post-revert validation fails; a failed native
  // revert leaves the existing stream and cache untouched.
  acp.evictSession(rawId);
  clearExtOutputSizeCache(brainDirOf(rawId));
  clearCheckpointIndexes(brainDirOf(rawId));
  clearSessionReadFlights(rawId);
}}}async function modes(params){let{session_id,model,permission_mode,effort,orchestrator,assistant,env,channel,origin,origin_token,inbox_policy,guest_policy,guest_token,...fields}=params;const rawId=ownedId(session_id),pid=toPersonaId(rawId);if(archived.has(rawId))throw new Error("Antigravity session is closed");const cliCheck=refuseCliOpen(rawId);cliCheck&&await cliCheck;const cwd=sessionCwds.get(rawId)||home,isAsst=isAssistant(rawId,assistant,cwd),wantGuest=wantGuestOf(rawId,guest_policy,origin),wantInbox=!wantGuest&&(origin===INBOX_ORIGIN||isInboxSession(rawId));if(wantGuest&&!isAsst)throw new RpcError("Guest session requires assistant mode",GUEST_POLICY_ERROR_CODE);if(wantGuest&&permission_mode&&permission_mode!=="default")throw modeErr(1);if(wantInbox&&!isAsst)throw new RpcError("Inbox session requires assistant mode",INBOX_POLICY_ERROR_CODE);if(wantInbox&&(permission_mode==="auto"||permission_mode==="plan"))throw modeErr();const roProfile=wantGuest||wantInbox?(fields.enforce_readonly===!0?(()=>{throw readonlyUnsupportedError("Enforced read-only cannot combine with inbox or guest isolation")})():null):resolveEnforceReadonly(fields,rawId,{requireExplicitSandbox:!1});const boundary=roProfile?null:assistantWriteProfile(fields,isAsst&&!wantGuest&&!wantInbox);if(roProfile){rememberReadonlySession(rawId,roProfile);if(permission_mode&&permission_mode!=="default")throw new RpcError("Enforced read-only sessions only support default permission mode","modes_unsupported");}if(boundary){rememberAssistantWriteProfile(rawId,boundary);if(!model&&!permission_mode&&!effort&&!orchestrator&&fields.cancel_queued_model!==!0)return isAsst&&noteEnv(assistantAcps.get(rawId),env),{}}const reshaping=forking.has(pid)||rewinding.has(pid),busy=hasLiveWork(pid)||isNativeBusy(rawId);if(reshaping||isAsst&&!isAssistant(rawId)&&busy||busy&&model&&(wantGuest||wantInbox))throw modesBusy(reshaping);
const queued=params[APPLY_PENDING]===!0?void 0:queueModesChange(rawId,model,effort,fields.cancel_queued_model===!0,busy);if(queued&&!permission_mode&&!orchestrator)return queued.reply;queued&&(model=effort=void 0);const acp=acpFor(rawId,isAsst,env,channel,cwd,{origin,inboxPolicy:inbox_policy,guestPolicy:guest_policy,originToken:origin_token,guestToken:guest_token,enforceReadonly:!!roProfile,readonlyProfile:roProfile});if(permission_mode)permissionChanges.set(rawId,(permissionChanges.get(rawId)||0)+1);return busyCall(acp,async()=>{const effortOnly=effort&&!model,selected=effortOnly&&(readStoredModel(rawId)||sessionModels.get(rawId)||summarizeTranscript(rawId,exportedTranscriptOf(rawId)).usage?.model),runModes=async()=>{if(acp.guest&&!isAttestedGuestAcp(acp)){if(!hasToken(guest_token)){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest worker requires valid guest_token attestation",GUEST_POLICY_ERROR_CODE)}const gp=guestPolicyFor(rawId,guest_policy);if(!gp){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest session requires a valid guest_policy",GUEST_POLICY_ERROR_CODE)}await acp.ensureStarted();if(!acp.proc||!acp.proc.pid){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Guest worker failed to start",GUEST_POLICY_ERROR_CODE)}const procBefore=acp.proc,pidBefore=procBefore.pid;try{await rt.attestGuest({session_id:pid,kind:gp.kind,tools:gp.tools,guest_token,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Guest worker exited or changed during guest attestation",GUEST_POLICY_ERROR_CODE)}catch(err){await retireAssistantAcp(acp,void 0,"attestation_failed");throw err}acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore)}if(acp.inbox&&!isAttestedInboxAcp(acp)){if(!hasToken(origin_token)){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Inbox worker requires valid origin_token attestation",INBOX_POLICY_ERROR_CODE)}await acp.ensureStarted();if(!acp.proc||!acp.proc.pid){await retireAssistantAcp(acp,void 0,"attestation_failed");throw new RpcError("Inbox worker failed to start",INBOX_POLICY_ERROR_CODE)}const procBefore=acp.proc,pidBefore=procBefore.pid,originToken=origin_token;origin_token="";try{await rt.attestOrigin({session_id:pid,origin:INBOX_ORIGIN,origin_token:originToken,worker_pid:pidBefore});if(!acp.proc||acp.proc!==procBefore||acp.proc.pid!==pidBefore)throw new RpcError("Inbox worker exited or changed during origin attestation",INBOX_POLICY_ERROR_CODE)}catch(err){await retireAssistantAcp(acp,void 0,"attestation_failed");throw err}acp.attestedProc=procBefore,acp.attestedPid=pidBefore,rt.assistantPid(pid,pidBefore)}const prevModel=model?void 0:readStoredModel(rawId)||sessionModels.get(rawId),previousEffort=readStoredMode(rawId)?.effort,reloaded=await loadSession(acp,rawId,cwd,await mcpServersFor(pid,isAsst,!!acp.guest),acp.guest?[]:extraDirsFor(rawId)),forkInfo=hasLiveWork(pid)||nativeWorking(nativeStateOf(rawId))?{model,effort,hadFork:!1,implicitModel:!1,implicitEffort:!1}:pendingForkApply(rawId,model,effort),legacyEffortModel=effortOnly?selected||sessionModels.get(rawId)||resolveSettingsModel(acp,acp.channelSpec,rawId).model:void 0,settingsEffortModel=effortOnly&&!selected&&!sessionModels.get(rawId)&&!!legacyEffortModel,effModel=effortOnly?model:forkInfo.model,restoredModel=!effModel&&!legacyEffortModel&&reloaded&&prevModel&&(personaSessions.has(rawId)||prevModel!==sessionModels.get(rawId))?prevModel:void 0;try{await applySessionOptions(acp,rawId,{model:effModel||restoredModel,permission_mode,effort:forkInfo.effort||(reloaded&&personaSessions.has(rawId)&&!forkInfo.hadFork&&!model?previousEffort:void 0),orchestrator,legacyEffortModel,settings_model:settingsEffortModel,restored_model:!effModel&&!!restoredModel&&!personaSessions.get(rawId)?.awaiting_first_message})}catch(err){throw err&&typeof err=="object"&&(err._fork=forkInfo),err}forkInfo.hadFork&&forkOptions.delete(rawId)};try{await retryStaleModels(acp,runModes)}catch(err){const stage=recoverForkOption(rawId,err);if(stage==="model")await retryStaleModels(acp,runModes);else if(!stage)throw err}return syncActiveTurnOptions(rawId,acp,{permission_mode,effort,orchestrator}),rt.sessionsChanged(),{permission_mode:effectiveModeOf(rawId),...queued?.reply}}).finally(()=>{if(!permission_mode)return;const left=permissionChanges.get(rawId)-1;if(left)permissionChanges.set(rawId,left);else permissionChanges.delete(rawId),activeTurns.get(pid)?.nativePrompt?.wake()})}function idle(){return[...clients].every(acp=>!acp.leases&&!acp.waitingLeases&&!acp.recycling&&!acp.permissionRequests)&&activeTurns.size===0&&autonomousTurns.size===0&&rewinding.size===0&&forking.size===0&&checkTurns.size===0&&!rt.busy()}function resetCatalogState(s){s.at=s.retryAt=s.failures=0,s.error=s.errorStamp=void 0,s.flight=void 0}async function updateBinary(params={}){const nextPath=typeof params?.path=="string"?params.path.trim():"";nextPath&&(agyBin=nextPath),currentBinaryGen=acpPool.bumpBinaryGeneration(),compat?.reset(currentBinaryGen),resetCatalogState(defaultCatalog);for(const s of channelCatalogs.values())resetCatalogState(s);return usageWindows.binaryUpdated(),scheduleCatalog(),log(`agy runtime: updated binary to ${agyBin} (gen ${currentBinaryGen}); retiring idle workers while active turns finish`),reapAssistants(),{ok:!0,binary_gen:currentBinaryGen}}async function maybeExit(){if(!want||!update?.exit||stopped||exiting)return;const drainExpired=updateDrainMaxMs>0&&wantAt>0&&Date.now()-wantAt>=updateDrainMaxMs;if((!idle()||[...clients].some(acp => acpProtected(acp, true)))&&!drainExpired)return;drainExpired&&log(`agy runtime: update drain limit (${updateDrainMaxMs}ms) reached while sessions remain active; restarting onto ${want.slice(0,12)}`),exiting=!0;const target=want;clearInterval(idleTimer),await stop(),update.exit(target)}function helloUpdate(res){const offer=res?.update;updateOfferHash=offer?.name===update.name&&typeof offer.hash=="string"&&offer.hash!==update.hash?offer.hash:"",clearUpdateRetry()}function currentUpdate(offer){return!stopped&&!exiting&&rt.ready&&offer?.hash===updateOfferHash}function clearUpdateRetry(){clearTimeout(updateRetry),updateRetry=void 0,updateRetryHash=""}function retryUpdate(offer,pkg){currentUpdate(offer)&&(clearTimeout(updateRetry),updateRetryHash=offer.hash,updateRetry=setTimeout(()=>takeUpdate(offer,pkg),options.retryMs??1e3),updateRetry.unref?.())}async function takeUpdate(offer,pkg){if(offer?.hash!==updateRetryHash&&clearUpdateRetry(),!(!currentUpdate(offer)||offer.name!==update.name||offer.hash===update.hash||offer.hash===want||bad.has(offer.hash))){if(installing){retryUpdate(offer,pkg);return}installing=!0;try{if(!pkg){let fetched;try{if(fetched=await rt.fetchPackage(update.name),!currentUpdate(offer))return}catch(err){currentUpdate(offer)&&(log(`${update.name} package fetch failed: ${err.message}; retrying`),retryUpdate(offer));return}pkg=verifyPackage(fetched,update.name)}const{hash,files}=pkg;if(!currentUpdate(offer)||hash!==offer.hash||hash===update.hash||bad.has(hash)||(installCurrent(update.store,hash,files,{keep:[update.hash]}),log(`installed ${update.name} ${hash.slice(0,12)} from the node (running ${update.hash.slice(0,12)})`),clearUpdateRetry(),!update.exit))return;want=hash,wantAt=Date.now(),clearInterval(idleTimer),idleTimer=setInterval(()=>{maybeExit()},idleCheckMs),idleTimer.unref?.(),await maybeExit()}catch(err){if(!currentUpdate(offer))return;err.code==="ERR_RUNTIME_STORE_BUSY"?(log(`${update.name} update store is busy; retrying ${String(offer?.hash||"").slice(0,12)}`),retryUpdate(offer,pkg)):(bad.add(offer.hash),log(`${update.name} update to ${String(offer?.hash||"").slice(0,12)} failed: ${err.message}`))}finally{installing=!1}}}function scheduleCatalog() {
  clearWatch(catalogTimer);
  if (stopped || catalogEveryMs <= 0) return;
  catalogTimer = scheduleWatch(() => models({ refresh: true }, true).catch(() => {}), Math.max(catalogEveryMs, (defaultCatalog.retryAt ?? 0) - cn()));
}
const usageWindowsEveryMs = options.usageWindowsEveryMs ?? 0;
let usageWindowsTimer;
const usageCliAbort = new AbortController();
const usageWindows = createUsageWindows({
  rt, options, log, keyMode, account: () => oauthAccount(defaultChannel),
  defaultSharedAcp, withAcp, signal: usageCliAbort.signal,
  liveWorker(acp) {
    const usable = worker => worker?.proc && !worker.recycling && !isSignInStale(worker) &&
      !worker.inbox && !worker.guest && worker.channelSpec.id === "native" && isNativeOAuthChannel(worker.channelSpec);
    return [acp, defaultSharedAcp(), ...assistantAcps.values()].find(usable) ??
      [...acpPool.values()].find(worker => usable(worker) && !acpPool.isSuperseded(worker.poolKey, worker));
  },
});
const { refresh: refreshUsageWindows, fresh: usageWindowsFresh } = usageWindows;
function onHub(connected) {
  if (!connected) return a2aTokens.clear();
  if (catalog.length) publishModels();
  else if (autoAvailable === false) publishLaunchers();
  refreshUsageWindows({ replay: true });
  rt.sessionsChanged(0);
}
async function checkProfileQuota(acp) {
  const account = oauthAccount(acp.channelSpec);
  const signIn = account.signIn;
  const sequence = acp.sequence;
  try {
    const quota = await acp.nativeRequest("RetrieveUserQuotaSummary", { request: { forceRefresh: true } });
    usageAccountFromQuota(quota, new Date());
    if (!stopped && acp.sequence === sequence && !isSignInStale(acp) && account.signIn === signIn) return signIn;
  } catch (error) {
    log(`agy profile usage windows: ${error.message}`);
  }
}
function stop(){if(stopping)return stopping;stopped=!0;for(const timer of cliQuietTimers.values())clearTimeout(timer);cliQuietTimers.clear();clearInterval(pendingTimer),pendingTimer=void 0,compat?.stop(),clearInterval(idleTimer),clearTimeout(updateRetry),clearInterval(assistantReaper),clearTimeout(signInGraceTimer),signInGraceTimer=void 0,signInGraceAt=0,oauthAccounts.clear(),clearInterval(usageWindowsTimer),clearTimeout(catalogTimer),clearInterval(catalogIdleTimer),catalogAbort.abort(),usageCliAbort.abort();for(const pid of autonomousTurns.keys())retireAutonomousTurn(toAgyId(pid),void 0,!1,!0)&&cutByStop.add(toAgyId(pid));missedWakes.clear();for(const{turn}of activeTurns.values())clearInterval(turn?.pollTimer),clearTimeout(turn?.thoughtTimer),turn?.live?.end(),turn?.retry?.abort();for(const pid of[...watchedPolls.keys()])clearWatchedPoll(pid);for(const timer of exportPolls.values())clearInterval(timer);exportPolls.clear(),activeTurns.clear(),queuedTurns.clear(),promptTurns.clear(),unexportedTurns.clear(),stuckRecoveries.clear(),forkOptions.clear(),settledTurns.clear(),lastPushedTurnEnd.clear(),lastPushedRevision.clear(),projectionHandoffs.clear(),mediaProjectionHandoffs.clear(),appendRetries.clear(),promptRetries.clear(),loadedPromptRetryIds.clear(),dirtyLiveSeqs.clear(),metaDirtySeqs.clear(),steeredInputs.clear();for(const rawId of watchedRawIds)protectBrainDir(brainDirOf(rawId),!1);watchedRawIds.clear(),clearPagingBrain(),itemsFlights.clear(),cursorFlights.clear(),prepareFlights.clear(),syncAppendFlights.clear(),noCutChecks.clear(),listedTranscriptCache.clear(),listedTranscriptBytes=0,workerBgCache.clear(),workerBgRefreshes.clear(),brainCandidateCache.clear(),lastFullBrainReconcileAt=0,rollingTails.clear(),rollingTailBytes=0,rollingAdvanceFlights.clear(),navHighlightIndexes.clear(),navHighlightBytes=0,navAdvanceFlights.clear(),listedIncStates.clear(),listedIncBytes=0,listedAdvanceFlights.clear(),clearExtOutputSizeCache(),clearCheckpointIndexes(),clearItemsStateCache(),coldHistory.clear(),fileVersions.clear(),clearAllSummaryLags(),listedCutObservations.clear(),clearTimeout(bgExpiryTimer),bgExpiryTimer=void 0,bgExpiryAt=0,seenUnknownSummaryStatuses.clear(),sessionAvailableModes.clear(),unreadableSessions.clear(),convDbCache=void 0,listSummaryBySession.clear(),listSummaryBytes=0;const stoppedClients=[...clients],gone=Promise.all(stoppedClients.map(acp=>acp.stop(void 0,"shutdown"))).then(()=>{for(const acp of stoppedClients)cleanupAcpInboxSettings(acp);for(const f of activeInboxSettings)removeInboxSettings(agyDir,f);activeInboxSettings.clear(),inboxSessions.clear(),guestSessions.clear(),readonlySessions.clear(),readonlyProfiles.clear()});return assistantAcps.clear(),clients.clear(),stopping=gone.finally(()=>{process.off("exit",onProcessExit)}).then(()=>{cutByStop.forEach(reconcileStaleOwner),rt.stop(),summaryStores.forEach(s=>s.close())}),stopping}return{start:()=>{maybeSweepOrphans(!0),models().catch(()=>{});lastPoolReport="",reportSharedPool();const started=rt.start();return clearInterval(usageWindowsTimer),usageWindowsEveryMs>0&&(usageWindowsTimer=setInterval(()=>{refreshUsageWindows({allowSpawn:!0})},usageWindowsEveryMs),usageWindowsTimer.unref?.()),started},stop,idle,summaryDb,appendPollStats,pollAppend:rawId=>syncTranscriptAppend(rawId,{poll:!0}),_checkCredentials:force=>checkCredentials(force),_debugAcp:rawId=>acpOf(rawId),_debugStats:()=>{const isc=itemsStateCacheStats();return{listSummaryBytes,listSummaryCount:listSummaryBySession.size,listSummaryIds:[...listSummaryBySession.keys()],rollingTailCount:rollingTails.size,rollingTailBytes,rollingTailActualBytes:[...rollingTails.values()].reduce((n,e)=>n+e.bytes,0),navHighlightCount:navHighlightIndexes.size,navHighlightBytes,navHighlightActualBytes:[...navHighlightIndexes.values()].reduce((n,e)=>n+e.bytes,0),listedIncCount:listedIncStates.size,listedIncBytes,listedIncActualBytes:[...listedIncStates.values()].reduce((n,e)=>n+e.bytes,0),itemsStateCacheCount:isc.count,itemsStateCacheBytes:isc.bytes,settledTurnCount:settledTurns.size,unexportedTurnCount:unexportedTurns.size,coldTipCount:coldHistory.tips,mediaProjectionHandoffCount:mediaProjectionHandoffs.size,brainCandidateCacheCount:brainCandidateCache.size,summaryLagCount:summaryLagCache.size,summaryLagTimerCount:summaryLagTimers.size,listedCutObservationCount:listedCutObservations.size,nativeCutCheckCount:cutChecks.size,pendingSharedStarts:pendingSharedStarts.size,sharedResidentCount:sharedResidentCount(),clientCount:clients.size,poolCount:acpPool.pools.size}}}}export{createAgyRuntime};
