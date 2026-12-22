import { hash, randomBytes, randomUUID } from "node:crypto";
import { acpErrorLog, acpModelId, acpResourceError, isAuthenticationRequired, nativeAuthError } from "./errors.js";
import { NativeOAuthRecovery, isNativeOAuthChannel, profileIdOf } from "./pool.js";
import { fileSignInEnv } from "./sign-in.js";
import{RpcError}from"../../runtime-sdk/index.js";
import{assistantSearchPaths}from"./compat.js";import{nativeMethodMissing,nativePortOf}from"./probe.js";import{spawn}from"node:child_process";import{EventEmitter}from"node:events";import{createInterface}from"node:readline";import{closeSync,constants,existsSync,fstatSync,lstatSync,mkdirSync,mkdtempSync,openSync,readdirSync,readFileSync,readSync,realpathSync,rmSync,statSync,writeFileSync}from"node:fs";import{tmpdir}from"node:os";import{join,dirname,delimiter,isAbsolute,sep}from"node:path";import{request}from"node:http";const launchPath=(value,cwd)=>value.split(delimiter).map(entry=>isAbsolute(entry)?entry:cwd+sep+entry).join(delimiter),sessionPath=(value,cwd)=>value&&!isAbsolute(value)?cwd+sep+value:value,MCP_PRELOAD_TIMEOUT_MARKER="Failed to preload the session's MCP servers",GOOGLE_UNREACHABLE_MARKER="failed to get load code assist response",GOOGLE_REACHED_MARKER="loadCodeAssist Trace",DEFAULT_MCP_PRELOAD_RETRY_LIMIT=2,DEFAULT_MCP_PRELOAD_RECOVERY_BUDGET_MS=15e3,
// A cold or heavily loaded mcp-proxy can finish tools/list and write its pid well after the ACP resume returns.
// Before treating discovery as unconfirmed and deleting the receipt on retry, poll the current receipt for this
// window; a confirmation there means discovery actually completed and no reconnect is needed. On a loaded box after
// a blue/green cutover the proxy spawn + tools/list can take several seconds (2026-12-18 30/64-core host), so the
// window is 2 s rather than the old 500 ms that killed still-starting proxies. The first check is immediate, so the
// healthy path still costs nothing.
DEFAULT_MCP_RECEIPT_WAIT_MS=2e3,DEFAULT_MCP_RECEIPT_POLL_MS=25,
// Once the receipt still does not confirm, space the reconnects out instead of the old 50/100 ms burst that could
// kill a proxy that was only half-started. The last entry is reused for later attempts; the total budget caps it.
DEFAULT_MCP_DISCOVERY_BACKOFF_MS=[500,1e3,2e3],
// A cold worker whose first discovery never confirms is flagged stale too (so it cannot be reused forever), but a
// worker that genuinely cannot start the tools must not trigger an unbounded replace loop. Each replacement of a
// cold-failing generation spends one budget token; after the limit the worker is left in place until the cooldown
// elapses, when one fresh round is allowed. Any successful discovery resets the budget.
DEFAULT_MCP_COLD_STALE_REPLACE_LIMIT=2,DEFAULT_MCP_COLD_STALE_COOLDOWN_MS=10*60e3,
// After a cold discovery failure flags the worker stale and the runtime replaces it inside the same request,
// the one automatic retry runs with this recovery budget instead of the full 15 s window. The first attempt
// already bounded itself by its retry count; this keeps the combined request comfortably under the node RPC
// budget. The per-request retry flag is the hard loop bound; this is the time bound.
DEFAULT_MCP_COLD_REQUEST_RETRY_BUDGET_MS=8e3,
INBOX_ATTESTED_METHODS=new Set(["session/resume","session/load","session/prompt","session/set_model","session/set_mode","session/set_config_option"]),abortError=signal=>signal?.reason instanceof Error?signal.reason:new RpcError("request cancelled","cancelled",{delivered:"none"}),awaitSignal=(promise,signal)=>{if(!signal)return promise;if(signal.aborted)return Promise.reject(abortError(signal));let onAbort;const aborted=new Promise((_,reject)=>{onAbort=()=>reject(abortError(signal));signal.addEventListener("abort",onAbort,{once:!0})});return Promise.race([promise,aborted]).finally(()=>signal.removeEventListener("abort",onAbort))},formatKillReason=reason=>{const raw=reason instanceof Error?reason.message:typeof reason=="string"?reason:"",clean=raw.replace(/[\r\n]+/g," ").trim();return clean?clean.length>120?`${clean.slice(0,117)}...`:clean:"unknown"};
// The runtime can discard a whole AgyAcpClient when it retires an assistant-bound or non-default pool worker
// (retireAssistantAcp / retireShared), so a budget kept only on the client would reset and the replacement bound
// would not hold for those workers. Keep the generation/cooldown ledger in this module, keyed by the stable worker
// identity (assistant id, else the channel+cwd pool key) so a replacement client inherits the bound. The same-child
// dedupe stays per client because it compares process object identity.
const COLD_STALE_BUDGETS=new Map(),COLD_STALE_BUDGET_STORE_MAX=256;
function coldStaleBudgetEntry(key){
  if(!key)return null;
  let entry=COLD_STALE_BUDGETS.get(key);
  if(!entry){entry={generations:0,cooldownUntil:0};COLD_STALE_BUDGETS.set(key,entry);if(COLD_STALE_BUDGETS.size>COLD_STALE_BUDGET_STORE_MAX){const oldest=COLD_STALE_BUDGETS.keys().next().value;COLD_STALE_BUDGETS.delete(oldest);}}
  return entry;
}
const DIAGNOSTIC_STAGES = new Set([
  "session/new", "session/resume", "session/load", "session/set_model", "session/set_mode",
  "session/set_config_option", "session/prompt",
]);
class AgyAcpClient extends EventEmitter{constructor(options={}){super(),this.verifyPersonaMcp=options.verifyPersonaMcp===true,this.beforeStart=options.beforeStart,this.onStartError=options.onStartError,this.startAbort=new AbortController,this.startFlight=null,this.startFlightState=null,this.startFlights=new Set,this.bin=options.bin||"agy",/[/\\]/.test(this.bin)&&!isAbsolute(this.bin)&&(this.bin=process.cwd()+sep+this.bin),this.proxy=options.proxy,this.sandbox=options.sandbox,this.env={...options.env||{}},this.unsetEnv=Array.isArray(options.unsetEnv)?[...options.unsetEnv]:[],this.authMethod=options.authMethod||"",this.channelSpec=options.channelSpec,this.authRecovery=options.authRecovery||new NativeOAuthRecovery,this.authMethods=[],this.promptAttempts=new Set,this.args=options.args||["acp"],this.log=options.log||(()=>{}),this.onPermissionRequest=options.onPermissionRequest||null,this.onElicitationRequest=options.onElicitationRequest||null,this.inbox=options.inbox===!0,this.guest=options.guest===!0,this.attestedProc=null,this.attestedPid=0,this.proc=null,this.startedAt=0,this.ready=!1,this.readyPromise=null,this.nextId=1,this.pending=new Map,this.late=new Map,this.permissionRequests=0,this.loadedSessions=new Map,this.opSeq=0,this.sessionInFlight=new Map,this.newSessionInFlight=0,this.sessionEvictedAt=new Map,this.availableModels=null,this.agentVersion="",this.supportsAdditionalDirectories=!1,this.closed=!1,this.closeError=null,this.initTimeoutMs=options.initTimeoutMs??6e4,this.mcpPreloadRetryLimit=Number.isInteger(options.mcpPreloadRetryLimit)&&options.mcpPreloadRetryLimit>=0?options.mcpPreloadRetryLimit:DEFAULT_MCP_PRELOAD_RETRY_LIMIT,this.mcpPreloadRecoveryBudgetMs=Number.isFinite(options.mcpPreloadRecoveryBudgetMs)&&options.mcpPreloadRecoveryBudgetMs>=0?Math.floor(options.mcpPreloadRecoveryBudgetMs):DEFAULT_MCP_PRELOAD_RECOVERY_BUDGET_MS,this.mcpReceiptWaitMs=Number.isFinite(options.mcpReceiptWaitMs)&&options.mcpReceiptWaitMs>=0?Math.floor(options.mcpReceiptWaitMs):DEFAULT_MCP_RECEIPT_WAIT_MS,this.mcpReceiptPollMs=Number.isFinite(options.mcpReceiptPollMs)&&options.mcpReceiptPollMs>0?Math.floor(options.mcpReceiptPollMs):DEFAULT_MCP_RECEIPT_POLL_MS,this.mcpDiscoveryBackoffMs=Array.isArray(options.mcpDiscoveryBackoffMs)&&options.mcpDiscoveryBackoffMs.length?options.mcpDiscoveryBackoffMs.map(value=>Number.isFinite(value)&&value>=0?Math.floor(value):0):DEFAULT_MCP_DISCOVERY_BACKOFF_MS,this.mcpColdStaleReplaceLimit=Number.isInteger(options.mcpColdStaleReplaceLimit)&&options.mcpColdStaleReplaceLimit>=0?options.mcpColdStaleReplaceLimit:DEFAULT_MCP_COLD_STALE_REPLACE_LIMIT,this.mcpColdStaleCooldownMs=Number.isFinite(options.mcpColdStaleCooldownMs)&&options.mcpColdStaleCooldownMs>=0?Math.floor(options.mcpColdStaleCooldownMs):DEFAULT_MCP_COLD_STALE_COOLDOWN_MS,this.mcpColdMarkedGenerations=0,this.mcpColdMarkedChild=null,this.mcpColdCooldownUntil=0,this.mcpStale=null,this.mcpStaleCause=null,this.mcpColdBudgetKey=options.mcpColdBudgetKey??null,this.mcpColdRequestRetryBudgetMs=Number.isFinite(options.mcpColdRequestRetryBudgetMs)&&options.mcpColdRequestRetryBudgetMs>=0?Math.floor(options.mcpColdRequestRetryBudgetMs):DEFAULT_MCP_COLD_REQUEST_RETRY_BUDGET_MS,

// Runtime-owned guard that synchronously replaces this flagged worker before a new session load reuses it. The runtime
// supplies the authoritative busy/protected/pool checks; returning false means the worker must stay (live turn or
// protected background work) and the caller keeps the current refusal/retry behaviour.
this.replaceStaleWorker=typeof options.replaceStaleWorker==="function"?options.replaceStaleWorker:null,
this.killGraceMs=options.killGraceMs??3e3,this.dying=new Set,this.killReasons=new WeakMap,this.nativeLogs=new Map,this.launchCwd=process.cwd()}async ensureStarted(timeoutMs = 0, callerSignalOrOpts = null) {
  const signal=callerSignalOrOpts&&typeof callerSignalOrOpts==="object"&&"aborted"in callerSignalOrOpts?callerSignalOrOpts:callerSignalOrOpts?.signal??null;
  if(signal?.aborted)throw abortError(signal);
  if(this.proxy&&!this.closed)await awaitSignal(this._checkProxy(),signal);
  if(signal?.aborted)throw abortError(signal);
  if(this.closed)throw this.closeError||stoppedError();
  const makeTimeoutError=()=>{
    const stage=this.startStage;
    const msg=`agy acp startup timed out after ${timeoutMs}ms`;
    if(stage==="pool_admission")return Object.assign(new RpcError(msg,"agy_pool_full",{delivered:"none",retryable:true}),{acpTimeout:true});
    if(stage==="cold_start")return Object.assign(new RpcError(msg,"agy_cold_start_timeout",{delivered:"none",retryable:true}),{acpTimeout:true});
    return Object.assign(new Error(msg),{acpTimeout:true});
  };
  const waitExisting=promise=>{
    if(!(timeoutMs>0)&&!signal)return promise;
    let timer,onAbort;
    const cancel=new Promise((_,reject)=>{
      if(signal){
        onAbort=()=>reject(abortError(signal));
        if(signal.aborted)return onAbort();
        signal.addEventListener("abort",onAbort,{once:true});
      }
      if(timeoutMs>0){
        timer=setTimeout(()=>reject(makeTimeoutError()),timeoutMs);
        timer.unref?.();
      }
    });
    return Promise.race([promise,cancel]).finally(()=>{clearTimeout(timer);if(onAbort)signal?.removeEventListener("abort",onAbort);});
  };
  const joinFlight=(state,existingCaller)=>{
    const caller=existingCaller||{};
    if(!existingCaller)state.callers.add(caller);
    let left=false,timer,onAbort,rejectWait;
    const leave=reason=>{
      if(left)return;
      left=true;
      clearTimeout(timer);
      if(onAbort)signal?.removeEventListener("abort",onAbort);
      state.callers.delete(caller);
      if(reason&&state.callers.size===0&&!state.startupAbort.signal.aborted){
        if(this.startFlightState===state)this.startFlightState=null;
        state.startupAbort.abort(reason);
      }
    };
    const waitPromise=new Promise((_,reject)=>{rejectWait=reject;});
    if(signal){
      onAbort=()=>{
        const err=abortError(signal);
        leave(err);
        rejectWait(err);
      };
      if(signal.aborted){onAbort();return waitPromise;}
      signal.addEventListener("abort",onAbort,{once:true});
    }
    if(timeoutMs>0){
      timer=setTimeout(()=>{
        const err=makeTimeoutError();
        leave(err);
        rejectWait(err);
      },timeoutMs);
      timer.unref?.();
    }
    return Promise.race([state.flight,waitPromise]).finally(()=>leave());
  };
  if(this.startFlightState&&!this.startFlightState.startupAbort.signal.aborted)return joinFlight(this.startFlightState);
  if(this.proc&&this.readyPromise&&this.startFlights.size===0)return waitExisting(this.readyPromise);
  const prevFlights=[...this.startFlights];
  const startupAbort=new AbortController;
  const stopped=()=>startupAbort.abort(this.startAbort.signal.reason);
  if(this.startAbort.signal.aborted)stopped();
  else this.startAbort.signal.addEventListener("abort",stopped,{once:true});
  const caller={};
  const state={startupAbort,callers:new Set([caller]),flight:null};
  const flight=(async()=>{
    try {
      if(prevFlights.length)await awaitSignal(Promise.all(prevFlights.map(p=>p.catch(()=>{}))),startupAbort.signal);
      if(this.closed)throw this.closeError||stoppedError();
      if(startupAbort.signal.aborted)throw abortError(startupAbort.signal);
      if(this.proc&&this.readyPromise)return await awaitSignal(this.readyPromise,startupAbort.signal);
      if(this.beforeStart)await this.beforeStart(startupAbort.signal);
      if(this.closed)throw this.closeError||stoppedError();
      if(startupAbort.signal.aborted)throw abortError(startupAbort.signal);
      return await (this.readyPromise=this._start(startupAbort.signal));
    } catch (error) {
      // All callers share this flight; release a failed start's pool reservation exactly once.
      this.onStartError?.(error);
      throw error;
    }
  })();
  state.flight=flight;
  this.startFlights.add(flight);
  this.startFlight=flight;
  this.startFlightState=state;
  const cleanup=()=>{
    this.startAbort.signal.removeEventListener("abort",stopped);
    this.startFlights.delete(flight);
    this.startFlight=[...this.startFlights].at(-1)||null;
    if(this.startFlightState===state)this.startFlightState=null;
  };
  flight.then(cleanup,cleanup);
  return joinFlight(state,caller);
}

_childEnv(){const parent=this.launchCwd,env={...process.env};for(const k of this.unsetEnv)delete env[k];Object.assign(env,this.env,{PATH:launchPath(this.env.PATH??`${assistantSearchPaths(process.env.HOME||"/root").join(delimiter)}${delimiter}${process.env.PATH||""}`,parent)});if (profileIdOf(this.channelSpec?.id)) {
  delete env.ANTIGRAVITY_GEMINI_DIR;
  const { HOME, ANTIGRAVITY_CLI_CONFIG_DIR, PERSONA_AGY_PROFILE, AGY_CLI_FORCE_FILE_TOKEN_STORAGE } = this.channelSpec.env;
  Object.assign(env, { HOME, ANTIGRAVITY_CLI_CONFIG_DIR, PERSONA_AGY_PROFILE, AGY_CLI_FORCE_FILE_TOKEN_STORAGE });
}env.ANTIGRAVITY_CLI_CONFIG_DIR&&!isAbsolute(env.ANTIGRAVITY_CLI_CONFIG_DIR)&&(env.ANTIGRAVITY_CLI_CONFIG_DIR=parent+sep+env.ANTIGRAVITY_CLI_CONFIG_DIR);return Object.assign(env,fileSignInEnv(env))}
// `agy usage --json` with this worker's env and proxy, from a private dir; its process group dies with it.
async usageCli({timeoutMs=15e3,signal}={}){if(signal?.aborted)throw abortError(signal);if(this.proxy)await awaitSignal(this._checkProxy(),signal);if(signal?.aborted)throw abortError(signal);const args=["usage","--json"],env=this._childEnv(),launch=this.proxy?this.proxy.command(this.bin,args,env):{bin:this.bin,args,env},dir=mkdtempSync(join(tmpdir(),"persona-usage-agy-")),group=process.platform!=="win32";try{return await new Promise((resolve,reject)=>{let child,reason,settled=!1;const out=[[],[]],size=[0,0],killGroup=()=>{try{group?process.kill(-child.pid,"SIGKILL"):child.kill("SIGKILL")}catch{}},stop=why=>{reason??=why,killGroup()},onAbort=()=>stop(abortError(signal)),settle=code=>{settled||(settled=!0,clearTimeout(timer),signal?.removeEventListener("abort",onAbort),reason?reject(reason):resolve({code,stdout:Buffer.concat(out[0]).toString("utf8"),stderr:Buffer.concat(out[1]).toString("utf8")}))},timer=setTimeout(()=>stop(new Error(`agy usage --json timed out after ${timeoutMs}ms`)),timeoutMs);try{child=spawn(launch.bin,launch.args,{cwd:dir,env:launch.env,stdio:["ignore","pipe","pipe"],detached:group,windowsHide:!0})}catch(error){reason=error,settle(null);return}[child.stdout,child.stderr].forEach((stream,i)=>stream.on("data",chunk=>{size[i]<1<<20&&(out[i].push(chunk),size[i]+=chunk.length)})),child.once("exit",()=>{group&&child.pid&&killGroup()}),child.once("error",error=>{reason??=error,child.pid||settle(null)}),child.once("close",settle),signal?.aborted?onAbort():signal?.addEventListener("abort",onAbort,{once:!0})})}finally{rmSync(dir,{recursive:!0,force:!0})}}
async _start(startupSignal) {
  if (startupSignal?.aborted) throw abortError(startupSignal);
  // A failed or aborted start can clear this.proc before the old process exits.
  while (this.dying.size) {
    await awaitSignal(Promise.all([...this.dying]), startupSignal);
    if (this.closed) throw this.closeError || stoppedError();
    if (startupSignal?.aborted) throw abortError(startupSignal);
  }
  const parent = this.launchCwd, childEnv = this._childEnv();
  const csrfToken = randomBytes(32).toString("hex");
  childEnv.ANTIGRAVITY_SERVER_CSRF_TOKEN = csrfToken;

  const tmpArg = this.sandbox?.[1];
  const sandboxTmp = tmpArg?.startsWith("TMPDIR=") && tmpArg.slice(7);
  if (sandboxTmp) sweepOrphanLaunchDirs({ dir: sandboxTmp });
  const directory = mkdtempSync(join(sandboxTmp || tmpdir(), LAUNCH_PREFIX));
  const launchDirectory = isAbsolute(directory) ? directory : parent + sep + directory;
  const nativeLog = join(launchDirectory, "native.log");
  const paths = { directory: launchDirectory, file: nativeLog, id: launchDirId(launchDirectory), csrfToken };
  if (this.verifyPersonaMcp) childEnv.PERSONA_AGY_RECEIPT_DIR = launchDirectory;
  trackLaunchDir(paths);
  let child, startedAt = 0;
  try {
    writeFileSync(nativeLog, "", { mode: 0o600 });
    writeOwnerFile(launchDirectory, process.pid);
    const [bin, ...args] = [...this.sandbox ?? [], this.bin, ...this.args, "--log-file", nativeLog];
    const launch = this.proxy ? mergeSandboxLaunch(this.proxy.command(bin, args, childEnv)) : { bin, args, env: childEnv };
    paths.workspace = reserveAssistantCwd(launchDirectory, this.assistantCwd);
    startedAt = Date.now();
    child = spawn(launch.bin, launch.args, {
      cwd: paths.workspace?.path ?? launchDirectory, stdio: ["pipe", "pipe", "pipe"], env: launch.env, windowsHide: true,
    });
  } catch (error) {
    this._removeLaunchPaths(paths);
    untrackLaunchDir(paths);
    throw error;
  }
  trackLaunchDir(paths, child);
  if (child.pid) {
    try { writeOwnerFile(launchDirectory, process.pid, child.pid); } catch {}
  }
  this.proc=child,this.startedAt=startedAt,this.nativeLogs.set(child,paths),this.loadedSessions.clear(),child.on("error",err=>{this.log(`agy acp process error: ${err.message}`),this._forget(child,err),(!child.pid||child.exitCode!==null||child.signalCode!==null)&&this._removeNativeLog(child)}),createInterface({input:child.stdout,crlfDelay:1/0}).on("line",line=>{const trimmed=line.trim();if(!trimmed)return;let msg;try{msg=JSON.parse(trimmed)}catch{return}this._onMessage(msg,child)}),child.stderr.on("data",chunk=>{if(this.oauthAuthChildren?.has(child))return;const s=String(chunk).trim();s&&this.log(`agy acp stderr: ${s}`)}),child.stdin.on("error",err=>{this.log(`agy acp stdin error: ${err.message}`),this._forget(child,err)&&this._kill(child,"error")}),child.on("exit",(code,sig)=>{const reason=this.killReasons.get(child)||(code===0&&!sig?"normal":"unexpected");this.log(`agy acp exited (code=${code}, sig=${sig}, reason=${reason})`),this._forget(child,new Error(`agy acp exited (${code??sig})`)),this._removeNativeLog(child)}),child.on("close",()=>{this._removeNativeLog(child)}),child.pid&&this.emit("process",child.pid);const stale=()=>{if(this.closed)throw this.closeError||stoppedError();if(startupSignal?.aborted)throw abortError(startupSignal);if(this.proc!==child)throw new Error("agy acp process changed during startup")};let init;try{init=await this._rawCall("initialize",{protocolVersion:1,clientCapabilities:this.onElicitationRequest?{elicitation:{form:{},url:{}}}:{},clientInfo:{name:"persona",version:"0.1.0"}},this.initTimeoutMs,startupSignal);stale();this.authMethods=Array.isArray(init?.authMethods)?init.authMethods.filter(m=>typeof m?.id==="string").map(m=>({id:m.id})):[];if(this.authMethod&&Array.isArray(init?.authMethods)&&init.authMethods.some(m=>m?.id===this.authMethod))await this._rawCall("authenticate",{methodId:this.authMethod},this.initTimeoutMs,startupSignal);stale()}catch(err){throw this._forget(child,err)&&this._kill(child,startupSignal?.aborted?"start_aborted":"error"),err}return this.agentVersion=init?.agentInfo?.version||"",this.supportsAdditionalDirectories=!!(init?.agentCapabilities?.sessionCapabilities?.additionalDirectories||init?.agentCapabilities?.session_capabilities?.additionalDirectories),this.ready=!0,init}_assertInboxAttested(){if(!this.inbox&&!this.guest)return;if(!this.proc||!this.proc.pid||this.proc!==this.attestedProc||this.proc.pid!==this.attestedPid)throw new RpcError(this.guest?"Guest worker must be attested before loading or resuming a session":"Inbox worker must be attested before loading or resuming a session",this.guest?"guest_policy_error":"inbox_policy_error")}_forget(child,err){if(this.proc!==child)return!1;this.proc=null,this.startedAt=0,this.ready=!1,this.readyPromise=null,this.attestedProc=null,this.attestedPid=0,this.loadedSessions.clear(),this._clearMcpStale(),this.availableModels=null,this.authMethods=[],this.agentVersion="",this.supportsAdditionalDirectories=!1;const pending=[...this.pending.values()];this.pending.clear();this.late.clear();for(const p of pending)p.reject(err);return this.emit("process",0),!0}_kill(child,reason="unknown"){child&&!this.killReasons.has(child)&&this.killReasons.set(child,formatKillReason(reason));try{child.stdin?.end()}catch{}if(!child.pid||child.exitCode!==null||child.signalCode!==null)return Promise.resolve();const gone=new Promise(resolve=>{const timer=setTimeout(()=>{if(!(child.exitCode!==null||child.signalCode!==null)){const why=this.killReasons.get(child)||"unknown";this.log(`agy acp did not exit ${this.killGraceMs}ms after SIGTERM (reason=${why}), killing it`);try{child.kill("SIGKILL")}catch{}}},this.killGraceMs);timer.unref?.(),child.once("exit",()=>{clearTimeout(timer),resolve()});try{child.kill("SIGTERM")}catch{}});return this.dying.add(gone),gone.then(()=>{this.dying.delete(gone),this.emit("dyingSettled")}),gone}assertWritable(){if(this.closed)throw this.closeError||stoppedError();if(!this.proc||!this.proc.stdin.writable)throw new Error("agy acp process is not writable")}_send(obj){this.assertWritable();this.proc.stdin.write(`${JSON.stringify(obj)}
`)}_reply(child,obj){try{if(child&&child===this.proc&&child.stdin.writable){child.stdin.write(`${JSON.stringify(obj)}
`);return}this.log(`agy acp: dropped the answer to request ${obj.id}, the agy process that asked is gone`)}catch(err){this.log(`agy acp: could not answer request ${obj.id}: ${err?.message||err}`)}}_checkProxy(){return this._proxyFlight??=Promise.resolve().then(()=>this.proxy.check()).finally(()=>{this._proxyFlight=null})}_rawCall(method, params, timeoutMs = 60_000, signal, late, onSent) {
  if (signal?.aborted) return Promise.reject(abortError(signal));
  const id = this.nextId++;
  return new Promise((resolve, reject) => {
    const finish = () => {
      clearTimeout(timer);
      signal?.removeEventListener("abort", abort);
      this.pending.delete(id);
    };
    const fail = error => { finish(); reject(error); };
    const abort = () => fail(abortError(signal));
    const timer = timeoutMs > 0 ? setTimeout(() => {
      if (late) this.late.set(id, late);
      fail(Object.assign(new Error(`agy acp ${method} timed out after ${timeoutMs}ms`), { acpTimeout: true }));
    }, timeoutMs) : undefined;
    signal?.addEventListener("abort", abort, { once: true });
    this.pending.set(id, { resolve: result => { finish(); resolve(result); }, reject: fail });
    try {
      this._send({ jsonrpc: "2.0", id, method, params });
      onSent?.();
    } catch (error) { fail(error); }
  });
}
notify(method,params,path=""){if(method==="session/cancel"){this.log(`agy acp: sending session/cancel for ${params?.sessionId} (path=${path||"unspecified"})`);for(const attempt of this.promptAttempts)attempt.sessionId===params?.sessionId&&(attempt.cancelled=true)}if(!this.proc||!this.proc.stdin.writable)return!1;try{return this._send({jsonrpc:"2.0",method,params}),!0}catch(err){return this.log(`agy acp: could not send ${method}: ${err.message}`),!1}}async call(method, params, timeoutMs = 6e4, opts = {}) {
  const signal = opts?.signal;
  if (signal?.aborted || opts?.cancelled?.()) throw abortError(signal);
  if ((this.inbox || this.guest) && INBOX_ATTESTED_METHODS.has(method)) this._assertInboxAttested();
  const seq = opts?.opSeq ?? ++this.opSeq;
  if (opts?.expectedProc) {
    if (this.proxy && !this.closed) await awaitSignal(this._checkProxy(), signal);
    if (signal?.aborted || opts?.cancelled?.()) throw abortError(signal);
    if (this.closed || !this.ready || this.proc !== opts.expectedProc) {
      throw opts.verifyMcp ? this._mcpUnavailable(method, "session_changed") : abortError(signal);
    }
  } else if (this.proxy || !this.proc || !this.ready || this.startFlights.size > 0 || this.closed) {
    await this.ensureStarted(timeoutMs, opts);
  }
  if (signal?.aborted || opts?.cancelled?.()) throw abortError(signal);
  if ((this.inbox || this.guest) && INBOX_ATTESTED_METHODS.has(method)) this._assertInboxAttested();
  const child = this.proc, recovery = this.authRecovery, generation = recovery.generation;
  const loaded = this.loadedSessions.get(params?.sessionId);
  const model = method === "session/set_model" && this.availableModels?.some(entry => entry?.id === params.modelId || entry?.modelId === params.modelId)
    ? params.modelId : loaded?.acpModel;
  const attempt = method === "session/prompt" ? { sessionId: params?.sessionId, started: false, cancelled: false } : null;
  if (attempt) this.promptAttempts.add(attempt);
  let sentOnce = false;
  const onSent = opts?.onSent ? () => { if (!sentOnce) { sentOnce = true; opts.onSent(); } } : undefined;
  try {
    for (let retry = 0; retry < 2; retry++) {
      if (signal?.aborted || opts?.cancelled?.()) throw abortError(signal);
      const sentAt = Date.now();
      try {
        if (opts?.verifyMcp) {
          const issue = this.mcpPromptIssue(params.sessionId);
          if (issue) {
            // The prompt gate is the last check before a send. A dead or unreadable proxy pid on an already
            // loaded warm worker is the same stuck-reconnect condition as the resume recovery (#33248).
            if ((issue === "discovery_unconfirmed" || issue === "proxy_exited") && this._warmSessionWasLoaded(params.sessionId)) this._markMcpStale(issue, "warm_reconnect");
            throw this._mcpUnavailable(method, issue);
          }
        }
        const requestParams = opts?.prepareParams?.(params, child) ?? params;
        const result = await this._rawCall(method, requestParams, timeoutMs, opts?.keepPendingOnAbort ? undefined : signal, opts?.late, onSent);
        if (loaded && this.loadedSessions.get(params.sessionId) === loaded && this.proc === child) {
          const selected = acpModelId(result ?? {}) || (method === "session/set_model" ? params.modelId : undefined);
          if (selected) loaded.acpModel = selected;
        }
        // A completed model turn confirms native OAuth recovery (#21466).
        if (method === "session/prompt" && !opts?.detached?.() && this.authRecovery?.resume) this.authRecovery.resume("prompt-completed");
        return result;
      } catch (error) {
        const { resourceError, rejectedBeforeDispatch, sessionId } = acpResourceError(error);
        const sessionRejection = resourceError === "session_not_found" || resourceError === "invalid_session";
        const cancelled = signal?.aborted || opts?.cancelled?.() || attempt?.cancelled;
        const detached = opts?.detached?.();
        const notExecuted = attempt
          ? error.acpResponse === true && sessionRejection && rejectedBeforeDispatch &&
            (!sessionId || sessionId === params.sessionId) && !attempt.started && !cancelled && !detached &&
            (opts?.confirmNoActivity?.() ?? true)
          : ![...this.promptAttempts].some(active => active.sessionId === params?.sessionId);
        const refreshAuth = resourceError === "unknown" && isAuthenticationRequired(error) &&
          this._canRefreshAuth() && method.startsWith("session/");
        if (DIAGNOSTIC_STAGES.has(method) && !refreshAuth) {
          error.acpFailureLogged = true;
          this.log(acpErrorLog(method, error, model, notExecuted));
        }
        if (detached) throw error;
        if (signal?.aborted || opts?.cancelled?.()) throw abortError(signal);
        if (resourceError !== "unknown") {
          error.resourceError = resourceError;
          error.noPromptReplay = true;
          // The pre-delivery scheduler also recognizes these refusal markers in error text.
          if (resourceError === "model_not_found" && !/\bmodel[ _-]not[ _-]found\b/i.test(error.message)) error.message += " (model_not_found)";
          if (resourceError === "not_found" && !/\b404\b/.test(error.message)) error.message += " (404)";
          if (sessionRejection && params?.sessionId && (!sessionId || sessionId === params.sessionId || !error.acpResponse)) {
            error.invalidSession = true;
            const evicted = this.evictSession(params.sessionId, child, seq);
            // Recovery must use the rejected generation and a correlated ACP response.
            error.sessionRetry = error.acpResponse === true && rejectedBeforeDispatch && notExecuted && evicted;
          }
          throw error;
        }
        if (!refreshAuth) throw error;
        if (attempt?.cancelled) throw nativeAuthError("cancelled");
        // Replay an immediate rejection before prompt activity.
        if (attempt && (attempt.started || Date.now() - sentAt > 1000)) {
          this.log(JSON.stringify({ event: "agy_native_auth_refresh", outcome: "prompt_not_replayed" }));
          throw nativeAuthError("prompt_started");
        }
        if (retry) throw recovery.fail("retry_exhausted", this.log);
        await recovery.refresh(generation, async limit => {
          if (this.closed || this.proc !== child) throw nativeAuthError("connection_changed");
          // Authentication stderr may contain sign-in URLs or delayed provider diagnostics.
          this.oauthAuthChildren ??= new WeakSet;
          this.oauthAuthChildren.add(child);
          try { await this._rawCall("authenticate", { methodId: "oauth-personal" }, limit); }
          catch (failure) {
            if (failure?.acpTimeout && this._forget(child, nativeAuthError("timeout"))) this._kill(child, "auth_timeout");
            if (!failure?.acpTimeout && (this.closed || this.recycledChildren?.has(child))) throw nativeAuthError("connection_changed");
            throw failure;
          }
        }, this.log);
        if (signal?.aborted || opts?.cancelled?.()) throw abortError(signal);
        if (this.closed || this.proc !== child) throw nativeAuthError("connection_changed");
        if (attempt?.cancelled) throw nativeAuthError("cancelled");
        if (attempt?.started) throw nativeAuthError("prompt_started");
      }
    }
  } finally { if (attempt) this.promptAttempts.delete(attempt); }
}
_canRefreshAuth() {
  return !this.authMethod && isNativeOAuthChannel(this.channelSpec) && this.authMethods.some(method => method.id === "oauth-personal");
}
_markPromptActivity(sessionId) {
  for (const attempt of this.promptAttempts) if (!sessionId || attempt.sessionId === sessionId) attempt.started = true;
}
_onMessage(msg,child){if(child===this.proc&&msg&&typeof msg=="object"&&!Array.isArray(msg)){if(msg.id!==void 0&&(msg.result!==void 0||msg.error!==void 0)){const entry=this.pending.get(msg.id);if(!entry){const late=this.late.get(msg.id);if(!late)return;this.late.delete(msg.id),msg.error===void 0&&late(msg.result);return}if(msg.error){const err=new Error(msg.error.message||`ACP error ${msg.error.code}`);err.acpResponse=!0,err.code=msg.error.code,msg.error.data!==void 0&&(err.data=msg.error.data),entry.reject(err)}else entry.resolve(msg.result);return}if(msg.id!==void 0&&msg.method){this._markPromptActivity(msg.params?.sessionId);this._onServerRequest(msg.id,msg.method,msg.params,child);return}if(msg.method==="session/update"&&msg.params&&typeof msg.params=="object"&&!Array.isArray(msg.params)){this._markPromptActivity(msg.params.sessionId);this.recordContextWindow(msg.params),this.emit("update",msg.params)}}}recordContextWindow({sessionId,update}){if(!sessionId||update?.sessionUpdate!=="usage_update")return;const size=update.size;if(!Number.isSafeInteger(size)||size<0||size>2147483647)return;const session=this.loadedSessions.get(sessionId);(session?.contextWindow??0)!==size&&(this.loadedSessions.set(sessionId,{...session,contextWindow:size}),this.emit("contextWindowChanged",sessionId,size))}async _onServerRequest(id,method,params,child){if(child!==this.proc){this._reply(child,{jsonrpc:"2.0",id,error:{code:-32e3,message:"agy acp process is gone"}});return}try{if(method==="session/request_permission"&&this.onPermissionRequest){this.permissionRequests++;try{const result=await this.onPermissionRequest(params);this._reply(child,{jsonrpc:"2.0",id,result})}finally{this.permissionRequests--}return}if(method==="session/request_permission"){if(this.inbox||this.guest){this._reply(child,{jsonrpc:"2.0",id,result:{outcome:{outcome:"cancelled"}}});return}const opts=Array.isArray(params?.options)?params.options:[],allow=opts.find(o=>o?.kind==="allow_once"||o?.kind==="allow_always")||opts[0];this._reply(child,{jsonrpc:"2.0",id,result:allow?.optionId?{outcome:{outcome:"selected",optionId:allow.optionId}}:{outcome:{outcome:"cancelled"}}});return}if(method==="elicitation/create"){if(this.onElicitationRequest){this.permissionRequests++;try{const result=await this.onElicitationRequest(params);this._reply(child,{jsonrpc:"2.0",id,result})}finally{this.permissionRequests--}return}this._reply(child,{jsonrpc:"2.0",id,result:{action:"cancel"}});return}this._reply(child,{jsonrpc:"2.0",id,error:{code:-32601,message:`Method not found: ${method}`}})}catch(err){this._reply(child,{jsonrpc:"2.0",id,error:{code:-32e3,message:err?.message||"Internal error"}})}}async listSessions(){const res=await this.call("session/list",{},2e4);return Array.isArray(res?.sessions)?res.sessions:[]}_removeNativeLog(child) {
  const paths = this.nativeLogs.get(child);
  if (!paths) return;
  const removed = this._removeLaunchPaths(paths);
  if (removed || ((!paths.directory || !existsSync(paths.directory)) && (!paths.workspace || !existsSync(paths.workspace.path)))) {
    this.nativeLogs.delete(child);
    untrackLaunchDir(paths);
  }
}
_removeLaunchPaths(paths) {
  return removeLaunchPathsSync(paths, this.log);
}
// True once the running process's temporary start directory was found deleted or replaced (#32251). Its native log
// went with it, so the runtime replaces the process once nothing runs on it (staleReason); until then receipts go to a
// recreated directory.
launchDirLost(child = this.proc) {
  const paths = child && this.nativeLogs.get(child);
  if (!paths?.directory) return false;
  if (!paths.lost && !ownsLaunchDir(paths)) {
    paths.lost = true;
    this.log(JSON.stringify({ event: "agy_launch_dir", outcome: "missing" }));
  }
  return !!paths.lost;
}
// Recreates only a directory this call makes itself (never one someone else put at the path), with its owner file.
_restoreLaunchDir(paths, child) {
  try { mkdirSync(paths.directory, { mode: 0o700 }); } catch { return false; }
  paths.id = launchDirId(paths.directory);
  try { writeOwnerFile(paths.directory, process.pid, child.pid); } catch {}
  this.log(JSON.stringify({ event: "agy_launch_dir", outcome: "recreated" }));
  return true;
}
nativeLog(child=this.proc){const file=this.nativeLogs.get(child)?.file;try{return file?readFileSync(file,"utf8"):""}catch{return""}}startNative(child=this.proc){const state=this.nativeLogs.get(child);if(!(!state||this.nativePort(child)))return state.ready??=this.call("session/list",{},2e4).catch(error=>{throw delete state.ready,error})}nativePort(child=this.proc){const state=this.nativeLogs.get(child);if(!state?.port&&state?.file){const port=nativePortOf(this.nativeLog(child));port&&(state.port=port)}return state?.port}async nativeRequest(method,params){(this.inbox||this.guest)&&this._assertInboxAttested(),await this.ensureStarted(),(this.inbox||this.guest)&&this._assertInboxAttested();const child=this.proc,state=this.nativeLogs.get(child),portOf=()=>this.nativePort(child);if(!portOf()){if(!state)throw new Error("Antigravity did not expose its native conversation service");await this.startNative(child)}if(child!==this.proc)throw new Error("Antigravity process changed during the conversation operation");const port=portOf();if(!port||port>65535)throw new Error("Antigravity did not expose its native conversation service");const body=JSON.stringify(params);return new Promise((resolve,reject)=>{const req=request({hostname:"127.0.0.1",port,path:`/exa.language_server_pb.LanguageServerService/${method}`,method:"POST",headers:{"Content-Type":"application/json","Connect-Protocol-Version":"1","Content-Length":Buffer.byteLength(body),...state?.csrfToken?{"X-Codeium-Csrf-Token":state.csrfToken}:{}}},res=>{const chunks=[];res.on("data",chunk=>chunks.push(chunk)),res.on("error",reject),res.on("end",()=>{if(child!==this.proc)return reject(new Error("Antigravity process changed during the conversation operation"));let value;try{value=JSON.parse(Buffer.concat(chunks).toString("utf8"))}catch(error){return reject(res.statusCode===404?nativeMethodMissing(this.agentVersion,method,404):res.statusCode===200?error:new Error(`Antigravity conversation service returned ${res.statusCode}`))}const obj=value&&typeof value=="object"&&!Array.isArray(value)?value:null;if(res.statusCode!==200)return reject(obj?.code==="unimplemented"?nativeMethodMissing(this.agentVersion,method,res.statusCode):Object.assign(new Error(obj?.message||`Antigravity conversation service returned ${res.statusCode}`),{code:obj?.code}));if(!obj)return reject(new Error("Antigravity conversation service returned a non-object JSON payload"));resolve(obj)})});req.setTimeout(15e3,()=>req.destroy(new Error("Antigravity conversation operation timed out"))),req.on("error",reject),req.end(body)})}_nativeLogOffset(child = this.proc) {
  const file = this.nativeLogs.get(child)?.file;
  if (!file) return -1;
  try {
    return statSync(file).size;
  } catch {
    return -1;
  }
}
_readNativeLogDelta(child, startOffset) {
  if (!child || startOffset < 0) return "";
  const file = this.nativeLogs.get(child)?.file;
  if (!file) return "";
  let fd;
  try {
    fd = openSync(file, constants.O_RDONLY);
    const size = fstatSync(fd).size;
    if (size <= startOffset) return "";
    const len = size - startOffset;
    const buf = Buffer.allocUnsafe(len);
    let off = 0;
    while (off < len) {
      const n = readSync(fd, buf, off, len - off, startOffset + off);
      if (n <= 0) break;
      off += n;
    }
    return buf.subarray(0, off).toString("utf8");
  } catch {
    return "";
  } finally {
    if (fd !== undefined) try { closeSync(fd); } catch {}
  }
}
_sawMcpPreloadTimeout(child, startOffset) {
  if (!child || startOffset < 0) return false;
  return this._readNativeLogDelta(child, startOffset).includes(MCP_PRELOAD_TIMEOUT_MARKER);
}
isSessionLoaded(id){const s=this.loadedSessions.get(id);return(s?.loadedAt||0)>0&&!s.inspectOnly}hasLoadedSessions(){for(const s of this.loadedSessions.values())if(s?.loadedAt>0&&!s.inspectOnly)return!0;return!1}_beginSessionOp(id){const seq=++this.opSeq;return id?this.sessionInFlight.set(id,(this.sessionInFlight.get(id)||0)+1):this.newSessionInFlight++,seq}_endSessionOp(id){if(id){const n=(this.sessionInFlight.get(id)||0)-1;n>0?this.sessionInFlight.set(id,n):(this.sessionInFlight.delete(id),this.newSessionInFlight||this.sessionEvictedAt.delete(id))}else if(--this.newSessionInFlight<=0){this.newSessionInFlight=0;for(const k of this.sessionEvictedAt.keys())this.sessionInFlight.has(k)||this.sessionEvictedAt.delete(k)}}_sessionSeqValid(id,proc,seq){return!this.closed&&this.proc===proc&&seq>(this.sessionEvictedAt.get(id)||0)}
evictSession(id, proc, seq) {
  if (!id || (proc !== undefined && this.proc !== proc)) return false;
  const current = this.loadedSessions.get(id);
  if (seq !== undefined && (current?.opSeq > seq || seq <= (this.sessionEvictedAt.get(id) || 0))) return false;
  removeMcpReceipt(current?.mcpReceipt);
  this.loadedSessions.delete(id);
  if (this.newSessionInFlight > 0 || this.sessionInFlight.has(id)) {
    this.sessionEvictedAt.set(id, seq ?? ++this.opSeq);
  }
  return true;
}
evictInspectOnlySession(id, proc) {
  if (!id || (proc !== undefined && this.proc !== proc)) return false;
  const current = this.loadedSessions.get(id);
  if (!current?.inspectOnly) return false;
  removeMcpReceipt(current.mcpReceipt);
  this.loadedSessions.delete(id);
  return true;
}
_recordLoadedSession(id, proc, seq, started, patch) {
  if (!this._sessionSeqValid(id, proc, seq)) return false;
  const prev = this.loadedSessions.get(id), candidate = Math.max(this.startedAt, started);
  const prevOwned = (prev?.loadedAt || 0) > 0 && !prev.inspectOnly;
  const nextInspectOnly = patch.inspectOnly === true && !prevOwned;
  const loadedAt = nextInspectOnly
    ? (prev?.loadedAt > 0 ? Math.min(prev.loadedAt, candidate) : candidate)
    : prevOwned
      ? (patch.inspectOnly === true ? prev.loadedAt : Math.min(prev.loadedAt, candidate))
      : candidate;
  if (prev?.opSeq > seq) {
    this.loadedSessions.set(id, { ...patch, ...prev, loadedAt, inspectOnly: nextInspectOnly });
  } else {
    if (prev?.mcpReceipt !== patch.mcpReceipt) removeMcpReceipt(prev?.mcpReceipt);
    this.loadedSessions.set(id, { ...prev, ...patch, loadedAt, inspectOnly: nextInspectOnly, opSeq: seq });
  }
  return true;
}
_mcpUnavailable(method, reason) {
  this.log(JSON.stringify({ event: "agy_mcp_preload", method, outcome: "failed", reason }));
  // The hub words google_unreachable by its reason (apierr reasonKeys); this English is the fallback.
  return reason === "google_unreachable"
    ? new RpcError("Antigravity can’t reach Google right now. Check the network connection, then try again.", "agy_mcp_unavailable", { delivered: "none", retryable: true, reason })
    : new RpcError("Antigravity could not load Persona tools. Try again.", "agy_mcp_unavailable", { delivered: "none", retryable: true });
}
_prepareMcp(params, child, probe) {
  // A retry re-prepares the same probe/receipt. Do not unlink it here: the reset at the receipt path truncates in
  // place so the inode stays valid for the proxy's fs.watch lifetime. Unlinking killed a still-starting proxy on
  // every discovery retry under load (2026-12-18 23:51 incident: three fresh workers all died the same way).
  probe.receipt = undefined;
  probe.child = child;
  probe.offset = params.mcpServers.length ? this._nativeLogOffset(child) : -1;
  const persona = !this.guest && params.mcpServers.find(server => server.name === "persona");
  if (!persona || !this.verifyPersonaMcp && !this.agentVersion) return params;
  let { args, env } = persona;
  if (this.verifyPersonaMcp) {
    const paths = this.nativeLogs.get(child);
    // agy hashes args and env into the tool server name. Only the basename belongs
    // in the ACP entry. The proxy inherits its worker's private directory separately.
    const id = params.sessionId;
    probe.key ??= this.newReceiptKeys?.get(id) ?? (id ? hash("sha256", id) : randomUUID());
    const name = "mcp-" + probe.key;
    const receipt = join(paths.directory, name);
    // A lost start directory is used again only once this client has recreated it: never write into what replaced it.
    if (this.launchDirLost(child) && !ownsLaunchDir(paths) && !this._restoreLaunchDir(paths, child)) {
      throw this._mcpUnavailable("mcp.setup", "receipt_unavailable");
    }
    const previous = this.loadedSessions.get(id);
    // The first prepare of a fresh request is an invalidating prepare: retire the previous session generation's
    // receipt so a confirmed pid from an earlier load cannot be mistaken for this attempt's discovery. Later prepares
    // belong to the same probe's bounded recovery retries; on a warm reconnect the previous record points at the same
    // stable path, and unlinking it there destroys the inode a still-discovering proxy pinned and watches, so
    // mcp-proxy exits on nlink 0 (ma-review P1 follow-up to #35225). resetOrCreateReceipt keeps that inode and
    // replaces it only for terminal proxy states.
    const retryPrepare = probe.receiptPrepared === true;
    if (!retryPrepare) removeMcpReceipt(previous?.mcpReceipt);
    // A history read can finish before this resume is recorded. Its cleanup
    // must no longer own the path when we create the replacement receipt.
    if (previous?.inspectOnly) previous.mcpReceipt = undefined;
    // The same probe's receipt already exists from the triggering/resumed prepare: reset it in place so the proxy's
    // watched inode stays valid. A missing path (first prepare, or a directory rebuilt after deletion) is created wx.
    if (!resetOrCreateReceipt(receipt)) {
      throw this._mcpUnavailable("mcp.setup", "receipt_unavailable");
    }
    probe.receipt = receipt;
    // Marks later prepares of this same probe as recovery retries: those must not unlink the inode the attempt's
    // proxy already pinned (see retryPrepare above). The flag survives the probe.receipt reset at prepare entry.
    probe.receiptPrepared = true;
    args = [args[0], "--receipt", name, ...args.slice(1)];
  }
  // mcp-proxy.mjs passes a folded tool list through whole for agy 1.5.26 and later, which reports its version here.
  if (this.agentVersion) env = [...env || [], { name: "PERSONA_AGY_VERSION", value: this.agentVersion }];
  return { ...params, mcpServers: params.mcpServers.map(server => server === persona ? { ...server, args, env } : server) };
}
_mcpPreloadIssue(probe) {
  const issue = this._sawMcpPreloadTimeout(probe.child, probe.offset) ? "preload_timeout" : probe.receipt && mcpReceiptIssue(probe.receipt);
  // agy starts no MCP server while it cannot fetch its account settings from Google (seen on 1.5.30), so a failed
  // preload whose native log says so is a network problem rather than a Persona tools problem.
  return issue && this._readNativeLogDelta(probe.child, probe.offset).includes(GOOGLE_UNREACHABLE_MARKER) ? "google_unreachable" : issue;
}
// Waits up to ms for marker to appear in the child's native log after now.
async _awaitNativeLog(child, marker, ms, signal) {
  const from = this._nativeLogOffset(child), until = Date.now() + ms;
  while (Date.now() < until) {
    if (this._readNativeLogDelta(child, from).includes(marker)) return true;
    await new Promise(resolve => setTimeout(resolve, 200));
    if (signal?.aborted) throw abortError(signal);
  }
  return this._readNativeLogDelta(child, from).includes(marker);
}
// Polls the receipt the last resume asked the proxy to write. Returns as soon as it carries a live proxy pid;
// a proxy still mid tools/list under load is given this window instead of having its receipt unlinked by the next
// resume's _prepareMcp (which kills it via the receipt watch). The first check is immediate, so an already confirmed
// receipt costs nothing.
async _awaitMcpReceiptConfirmation(probe, deadline, signal) {
  const waitMs = Math.max(0, Math.min(this.mcpReceiptWaitMs, deadline - Date.now()));
  if (!probe.receipt || waitMs <= 0) return false;
  const until = Date.now() + waitMs;
  for (;;) {
    if (!mcpReceiptIssue(probe.receipt)) return true;
    if (signal?.aborted) throw abortError(signal);
    const remaining = until - Date.now();
    if (remaining <= 0) return false;
    await awaitSignal(new Promise(resolve => setTimeout(resolve, Math.min(this.mcpReceiptPollMs, remaining))), signal);
  }
}
_discoveryBackoffMs(attempt, deadline) {
  const table = this.mcpDiscoveryBackoffMs;
  const configured = table[Math.min(attempt - 1, table.length - 1)] ?? 0;
  return Math.max(0, Math.min(configured, deadline - Date.now()));
}
invalidateMcp(sessionId) {
  removeMcpReceipt(this.loadedSessions.get(sessionId)?.mcpReceipt);
}
// Single source of truth for whether a session's Persona MCP receipt is safe to prompt with.
// Returns undefined when prompting is allowed, otherwise a stable mcpReceiptIssue reason.
mcpPromptIssue(sessionId) {
  if (!this.verifyPersonaMcp) return undefined;
  const loaded = this.loadedSessions.get(sessionId);
  if (!loaded) return "session_changed";
  if (!this.guest) return mcpReceiptIssue(loaded.mcpReceipt);
  return undefined;
}
async _recoverMcpPreload({ sessionId, params, originMethod, probe, seq, signal, timeoutMs, reason, previousResult, budgetMs }) {
  const child = probe.child;
  const maxRetries = this.mcpPreloadRetryLimit;
  const recoveryBudgetMs = Number.isFinite(budgetMs) && budgetMs > 0 ? budgetMs : this.mcpPreloadRecoveryBudgetMs;
  const deadline = Date.now() + recoveryBudgetMs;
  const sessionCwd = params.cwd;
  const resumeParams = {
    ...params,
    sessionId,
    cwd: sessionCwd && existsSync(sessionCwd) ? sessionCwd : process.env.HOME || "/tmp",
  };
  // attempt 0 covers the receipt the triggering resume just created; attempts 1..maxRetries cover each retry resume.
  // Every iteration first gives that attempt's current receipt a short confirmation window before any reconnect.
  let lastResult = previousResult;
  let googleUnreachable = reason === "google_unreachable";
  for (let attempt = 0; attempt <= maxRetries; attempt++) {
    if (signal?.aborted) throw abortError(signal);
    // The resume RPC can return before a heavily loaded mcp-proxy finishes tools/list and writes its pid into this
    // attempt's receipt. Poll that receipt first; when it confirms, discovery already succeeded and resending resume
    // would make _prepareMcp unlink the live receipt and kill the half-started proxy. The last resume's result is
    // still the valid configuration, so return it without another RPC. This check also runs on the final attempt,
    // because the last resume's proxy can still confirm late even though no further reconnect follows.
    if (reason === "discovery_unconfirmed" && await this._awaitMcpReceiptConfirmation(probe, deadline, signal)) {
      if (!this._sessionSeqValid(sessionId, child, seq)) {
        reason = "session_changed";
        break;
      }
      this._clearMcpStale();
      this._resetColdStaleBudget(sessionId);
      this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "recovered", attempt, waitedReceipt: true }));
      return lastResult;
    }
    // The final attempt has no following resume. Any wait that only prepares the next reconnect (Google marker or
    // backoff) would be discarded and could spend the whole remaining budget before the refusal, so stop here.
    if (attempt === maxRetries) break;
    // A resume retried at once meets the same unreachable Google. Wait for agy's next successful settings fetch, or
    // for this attempt's share of what is left of the budget, keeping one share for the next resume itself.
    if (reason === "google_unreachable" && await this._awaitNativeLog(child, GOOGLE_REACHED_MARKER, (deadline - Date.now()) / (maxRetries - attempt + 1), signal)) {
      googleUnreachable = false;
    }
    // Still unconfirmed: back off before reconnecting so a cold proxy gets a fair window instead of the old 50/100 ms
    // burst that accumulated only ~150 ms and could rip a starting proxy down.
    if (reason === "discovery_unconfirmed") {
      const backoff = this._discoveryBackoffMs(attempt + 1, deadline);
      if (backoff > 0) await awaitSignal(new Promise(resolve => setTimeout(resolve, backoff)), signal);
    }
    if (!this._sessionSeqValid(sessionId, child, seq)) {
      reason = "session_changed";
      break;
    }
    const remainingMs = deadline - Date.now();
    if (remainingMs <= 0) break;
    this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "retrying", reason, attempt: attempt + 1 }));
    let res;
    try {
      res = await this.call("session/resume", resumeParams, Math.min(timeoutMs || remainingMs, remainingMs), {
        signal, opSeq: seq, expectedProc: child,
        prepareParams: (p) => this._prepareMcp(p, child, probe),
      });
    } catch (err) {
      if (signal?.aborted) throw abortError(signal);
      if (err?.code === "cancelled" && !this._sessionSeqValid(sessionId, child, seq)) reason = "session_changed";
      else if (err?.acpTimeout) {
        // A session/resume timeout after Google was unreachable still reflects Google outage rather than Persona
        // MCP failure unless the native log saw Google recover. Preserve google_unreachable so the hub classifies it.
        const logDelta = this._readNativeLogDelta(child, probe.offset);
        const googleReached = logDelta.includes(GOOGLE_REACHED_MARKER);
        if (googleReached) googleUnreachable = false;
        else if (logDelta.includes(GOOGLE_UNREACHABLE_MARKER)) googleUnreachable = true;
        reason = googleUnreachable ? "google_unreachable" : "retry_timeout";
      }
      else throw err;
      break;
    }
    if (signal?.aborted) throw abortError(signal);
    if (!this._sessionSeqValid(sessionId, child, seq)) {
      reason = "session_changed";
      break;
    }
    lastResult = res;
    reason = this._mcpPreloadIssue(probe);
    if (!reason) {
      this._clearMcpStale();
      this._resetColdStaleBudget(sessionId);
      this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "recovered", attempt: attempt + 1 }));
      return res;
    }
    googleUnreachable = reason === "google_unreachable";
  }
  // A warm worker can keep agy's live MCP connection, so its proxy never rewrites the replacement receipt and the
  // pid stays unconfirmed after every bounded resume (#33248). Flag the worker; the runtime replaces it through the
  // same idle-worker path as a deleted start directory, which leaves busy/protected sessions alone. This send still
  // refuses; a later send after the worker is idle gets a fresh process and discovery.
  const pluginsSkipped = reason === "discovery_unconfirmed" && this._pluginsSkippedWhileOffline(child);
  const pluginsDisabledNow = reason === "discovery_unconfirmed" && this._pluginsCurrentlyDisabled(child);
  const warm = this._warmSessionWasLoaded(sessionId);
  // A session/new with no MCP servers still records a loaded session (the managed Assistant mounts MCP only when the
  // first message sends). That late mount is the same cold first-attachment failure as the incident, not a true warm
  // reconnect of a previously confirmed MCP connection (#33248). Only an earlier record that actually attached a
  // Persona receipt counts as warm for the in-request retry exclusion (ma-review P2 follow-up to #35225).
  const previousRecord = this.loadedSessions.get(sessionId);
  const hadMcpAttachment = Boolean(previousRecord?.mcpReceipt && previousRecord?.mcpKey && previousRecord.mcpKey !== "[]");
  const warmCause = hadMcpAttachment ? "warm_reconnect" : "cold_discovery_unconfirmed";
  if ((reason === "discovery_unconfirmed" || reason === "proxy_exited") && (pluginsSkipped || warm)) {
    this._markMcpStale(reason, pluginsSkipped ? "plugins_skipped_offline" : warmCause);
    this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "worker_marked_stale", reason, ...pluginsSkipped ? { cause: "plugins_skipped_offline" } : { cause: warmCause } }));
  } else if (reason === "discovery_unconfirmed" && pluginsDisabledNow) {
    // The latest admin-control line still has plugins off (offline or an administrator disabled them). A replacement
    // process could not start the tools either, so never mark/replace; drop a cold marker an earlier attempt may have
    // set before the disabled line was observed.
    if (this.mcpStale === reason) this._clearMcpStale();
    this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "cold_stale_held", reason, cause: "plugins_disabled" }));
  } else if (reason === "discovery_unconfirmed" && this.hasLoadedSessions()) {
    // The pool keys a worker by channel+cwd and reuses it across sessions, so loadedSessions can hold more than one
    // entry. This failing session is itself still cold (it is recorded only after recovery succeeds), but another
    // session is already loaded on the same worker. Flagging and replacing the process would drop that healthy
    // session's live MCP connection; keep the worker unflagged and let this send refuse/retry instead.
    this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "cold_stale_held", reason, cause: "shared_worker_sessions", loadedSessions: [...this.loadedSessions.values()].filter(s => (s.loadedAt || 0) > 0 && s.inspectOnly !== true).length }));
  } else if (reason === "discovery_unconfirmed") {
    const coldBudgetKey = this._coldBudgetKey(sessionId);
    if (this._markColdWorkerStale(child, Date.now(), coldBudgetKey)) {
      // A cold worker right after a cutover or a heavy start can fail every bounded confirmation even though no warm
      // session was ever recorded in this process (the 2026-12-18 14:56 incident: two sends 9 s apart hit the same
      // unflagged worker). Flag it for the same idle replacement path, but only within a bounded replacement budget
      // so a process that genuinely cannot start the tools never triggers an unbounded replace loop. The budget is
      // keyed across client retirements so assistant/non-default workers stay bounded too (ma-review P2).
      this._markMcpStale(reason, "cold_discovery_unconfirmed");
      this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "worker_marked_stale", reason, cause: "cold_discovery_unconfirmed", coldGenerations: this.mcpColdMarkedGenerations }));
    } else if (!this.mcpStale) {
      this.log(JSON.stringify({ event: "agy_mcp_preload", method: originMethod, outcome: "cold_stale_held", reason, cause: "replacement_budget", coldGenerations: this.mcpColdMarkedGenerations, cooldownMs: Math.max(0, this.mcpColdCooldownUntil - Date.now()) }));
    }
  }
  throw this._mcpUnavailable(originMethod, reason);
}
// Decides whether a cold (never successfully loaded) worker may be flagged for replacement. The budget counts
// distinct process generations that failed cold discovery: the same bad child failing again (two sends seconds
// apart, the 2026-12-18 14:56 incident) stays flagged without spending another generation. Once the limit is spent,
// new generations are left unflagged until the cooldown elapses, which also re-tests an environment that recovered
// later (e.g. Google reachability restored); a successful discovery resets the whole budget.
// Stable identity for the replacement bound across client retirements. Assistant workers are bound to a raw session
// id (available even before bindAssistant runs, via isAsst + the recovery sessionId); shared pool workers use the
// channel+cwd pool key. Returns null for standalone/test clients, which keep the per-client ledger.
_coldBudgetKey(sessionId) {
  if (this.mcpColdBudgetKey) return this.mcpColdBudgetKey;
  if (this.assistantId) return `asst:${this.assistantId}`;
  if (this.isAsst && sessionId) return `asst:${sessionId}`;
  if (this.poolKey) return `pool:${this.poolKey}`;
  return null;
}
_markColdWorkerStale(child, now = Date.now(), budgetKey) {
  if (this.mcpColdStaleReplaceLimit <= 0) return false;
  if (budgetKey === undefined) budgetKey = this._coldBudgetKey();
  // The same bad child failing again (two sends seconds apart) keeps its existing marker and spends no new generation.
  if (this.mcpColdMarkedChild === child) return true;
  const budget = coldStaleBudgetEntry(budgetKey);
  let generations = budget ? budget.generations : this.mcpColdMarkedGenerations;
  let cooldownUntil = budget ? budget.cooldownUntil : this.mcpColdCooldownUntil;
  // A fresh child after the generation budget is spent waits out the cooldown before another replacement round.
  if (cooldownUntil) {
    if (now < cooldownUntil) {
      this.mcpColdCooldownUntil = cooldownUntil;
      return false;
    }
    cooldownUntil = 0;
    generations = 0;
    if (budget) { budget.cooldownUntil = 0; budget.generations = 0; }
    else { this.mcpColdCooldownUntil = 0; this.mcpColdMarkedGenerations = 0; }
  }
  if (generations >= this.mcpColdStaleReplaceLimit) {
    cooldownUntil = now + this.mcpColdStaleCooldownMs;
    if (budget) budget.cooldownUntil = cooldownUntil;
    this.mcpColdCooldownUntil = cooldownUntil;
    return false;
  }
  generations += 1;
  if (budget) budget.generations = generations;
  this.mcpColdMarkedGenerations = generations;
  this.mcpColdCooldownUntil = cooldownUntil || 0;
  this.mcpColdMarkedChild = child;
  return true;
}
_resetColdStaleBudget(sessionId = null) {
  this.mcpColdMarkedGenerations = 0;
  this.mcpColdMarkedChild = null;
  this.mcpColdCooldownUntil = 0;
  const budgetKey = this._coldBudgetKey(sessionId);
  if (budgetKey) {
    const entry = COLD_STALE_BUDGETS.get(budgetKey);
    if (entry) { entry.generations = 0; entry.cooldownUntil = 0; }
  }
}
_warmSessionWasLoaded(sessionId) {
  const previous = this.loadedSessions.get(sessionId);
  return !!previous && (previous.loadedAt || 0) > 0 && previous.inspectOnly !== true;
}
// agy that cannot reach Google takes plugins as disabled by admin controls and preloads a session's MCP servers without
// starting any. It does not start them later in the same process, even once Google answers and the controls allow
// plugins again (1.5.32): every resume then stays unconfirmed. Only a new process starts the tools.
_pluginsSkippedWhileOffline(child) {
  const log = this.nativeLog(child);
  return log.lastIndexOf(PLUGINS_ALLOWED_MARKER) > log.lastIndexOf(PLUGINS_DISABLED_MARKER) && log.includes(PLUGINS_DISABLED_MARKER);
}
// True when the newest admin-control line still says plugins are disabled (offline start or an admin switch). A
// replacement process would inherit the same condition, so cold replacement must stay bounded/skipped here.
_pluginsCurrentlyDisabled(child) {
  const log = this.nativeLog(child);
  return log.lastIndexOf(PLUGINS_DISABLED_MARKER) > log.lastIndexOf(PLUGINS_ALLOWED_MARKER);
}
// Records why the worker is stale. The cause distinguishes the genuine cold-start failure the in-request retry is
// meant to recover from warm-reconnect/plugin-skipped branches that already have a different recovery path (ma-review
// follow-up on #35225: those shared the same mcpStale reason and were wrongly recycled inside the request).
_markMcpStale(reason, cause = null) {
  this.mcpStale = reason;
  this.mcpStaleCause = cause;
}
_clearMcpStale() {
  this.mcpStale = null;
  this.mcpStaleCause = null;
}
// Runtime staleReason hook: a warm worker whose receipt never confirms is replaced once idle.
mcpDiscoveryStaleReason() {
  return this.proc && this.mcpStale ? `Persona MCP discovery stayed unconfirmed after reconnect (${this.mcpStale})` : "";
}
// A flagged worker must not be reused by a newly arriving session/load. Let the runtime decide, with its authoritative
// live-turn and protected-work guards, whether the worker is idle enough to replace now. Returns true when a fresh
// process was started by the replacement (this client's proc was forgotten); false when the worker is busy/protected
// or no runtime guard is wired, in which case the caller keeps the bounded recovery/refusal behaviour.
async replaceStaleBeforeReuse(signal) {
  if (!this.mcpStale || this.closed || !this.proc || signal?.aborted || typeof this.replaceStaleWorker !== "function") return false;
  let replaced = false;
  try {
    // Race the caller signal like the runtime's busyCall does; the underlying recycle still settles, but an abort
    // returns to the caller immediately instead of waiting for the old process to exit.
    replaced = await awaitSignal(Promise.resolve(this.replaceStaleWorker(this)), signal) === true;
  } catch (error) {
    if (signal?.aborted) throw abortError(signal);
    replaced = false;
  }
  return replaced;
}
async newSession({ cwd, mcpServers = [], additionalDirectories = [] }, { timeoutMs = 3e4, signal, onLateSession } = {}) {
  if (signal?.aborted) throw abortError(signal);
  const servers = Array.isArray(mcpServers) ? mcpServers : [];
  if ((this.inbox || this.guest) && servers.length > 0) {
    throw new RpcError(
      this.guest ? "Guest session/new cannot inject MCP servers before attestation" : "Inbox session/new cannot inject MCP servers before attestation",
      this.guest ? "guest_policy_error" : "inbox_policy_error",
    );
  }
  const seq = this._beginSessionOp();
  const probe = {};
  let res, rolledBack = false;
  const rollbackLate = (id) => {
    if (!id || rolledBack) return;
    rolledBack = true;
    this.evictSession(id, probe.child, seq) && onLateSession?.(id);
  };
  try {
    // A worker already flagged stale by an earlier failed preload must not receive this brand-new session. Replace it
    // synchronously when idle; a busy/protected worker is left alone and the existing recovery/refusal path handles it.
    await this.replaceStaleBeforeReuse(signal);
    const extraDirs = (Array.isArray(additionalDirectories) ? additionalDirectories.filter(Boolean) : []).map(dir => sessionPath(dir, this.launchCwd));
    const params = { cwd: sessionPath(cwd, this.launchCwd), mcpServers: servers, ...(extraDirs.length ? { additionalDirectories: extraDirs } : {}) };
    const started = Date.now();
    const tracked = this.call("session/new", params, timeoutMs, {
      signal, keepPendingOnAbort: true, opSeq: seq,
      prepareParams: (p, child) => this._prepareMcp(p, child, probe),
      late: result => rollbackLate(result?.sessionId),
    }).then(result => {
      if (signal?.aborted) rollbackLate(result?.sessionId);
      return result;
    });
    tracked.catch(() => { if (signal?.aborted) onLateSession?.(""); });
    res = await awaitSignal(tracked, signal);
    if (signal?.aborted) throw abortError(signal);
    const id = res?.sessionId;
    if (id) {
      let configured = res;
      if (servers.length && !this._sessionSeqValid(id, probe.child, seq)) throw this._mcpUnavailable("session/new", "session_changed");
      // A session created with tools attached gets its id only after the first probe.
      if (probe.key) (this.newReceiptKeys ??= new Map()).set(id, probe.key);
      const reason = this._mcpPreloadIssue(probe);
      if (reason) {
        configured = await this._recoverMcpPreload({ sessionId: id, params, originMethod: "session/new", probe, seq, signal, timeoutMs, reason, previousResult: res });
      } else {
        this._clearMcpStale();
        this._resetColdStaleBudget(id);
      }
      if (this._recordLoadedSession(id, probe.child, seq, started, {
        mcpKey: JSON.stringify(servers), extraDirsKey: JSON.stringify(extraDirs), mcpReceipt: probe.receipt, acpModel: acpModelId(configured ?? {}),
      }) && configured?.models?.availableModels) {
        this.availableModels = configured.models.availableModels;
      }
    }
    return res;
  } catch (error) {
    rollbackLate(res?.sessionId);
    throw error;
  } finally {
    if (this.loadedSessions.get(res?.sessionId)?.mcpReceipt !== probe.receipt) removeMcpReceipt(probe.receipt);
    this._endSessionOp();
  }
}
async ensureSessionLoaded(sessionId, cwd, mcpServers = [], additionalDirectories = [], opts = {}) {
  // One in-request retry after a cold discovery failure flags the worker stale and the runtime replaces it. The
  // per-attempt recovery loop already reconnects on the same process; this second attempt runs on the fresh worker
  // the replacement started. Without it the refusal reached unattended channels (Feishu AI reply) even though the
  // replacement happened milliseconds later (#12-18 23:51 incident). Bounded by exactly one replacement; the
  // dedicated retry budget bounds the time; inspect-only reads and guard refusals never retry.
  let failure;
  for (let requestAttempt = 0; requestAttempt <= 1; requestAttempt++) {
    const attemptOpts = requestAttempt === 0
      ? opts
      : { ...opts, _coldRetryBudgetMs: this.mcpColdRequestRetryBudgetMs };
    try {
      return await this._ensureSessionLoadedAttempt(sessionId, cwd, mcpServers, additionalDirectories, attemptOpts);
    } catch (error) {
      failure = error;
      // Inbox/guest workers must be re-attested after a process replacement, so their load path never uses this
      // transparent retry; the assistant/shared-pool channel path owns the unattended-channel incident here.
      // Only the genuine cold-start marker qualifies. Warm-reconnect and plugin-skipped markers share the same reason
      // string but already have their own idle-replacement recovery; recycling them inside this request would spend
      // another full round on a worker a fresh process cannot fix (ma-review P2 follow-up to #35225).
      const replaceable = requestAttempt === 0 && opts?.inspectOnly !== true &&
        !this.inbox && !this.guest && this.verifyPersonaMcp === true &&
        error?.code === "agy_mcp_unavailable" && this.mcpStale === "discovery_unconfirmed" &&
        this.mcpStaleCause === "cold_discovery_unconfirmed" &&
        !opts?.signal?.aborted;
      if (!replaceable) throw error;
      let replaced = false;
      try {
        replaced = await this.replaceStaleBeforeReuse(opts?.signal);
      } catch (guardError) {
        if (opts?.signal?.aborted) throw abortError(opts.signal);
        replaced = false;
      }
      // The runtime reaper may already have started the stale replacement (its guard then sees recycling in
      // progress and returns false). Ride that replacement rather than wasting the new generation: wait for it to
      // settle and retry on the fresh process. A guard refusal with no recycling in flight is busy/protected and
      // must not retry.
      if (!replaced && this.recycling) {
        try {
          await awaitSignal(this.recycling, opts?.signal);
          replaced = true;
        } catch (waitError) {
          if (opts?.signal?.aborted) throw abortError(opts.signal);
          replaced = false;
        }
      }
      if (!replaced) throw error;
      this.log(JSON.stringify({ event: "agy_mcp_preload", method: "session/resume", outcome: "request_worker_replaced_retry", attempt: requestAttempt + 1 }));
    }
  }
  throw failure;
}
async _ensureSessionLoadedAttempt(sessionId, cwd, mcpServers = [], additionalDirectories = [], opts = {}) {
  const signal = opts?.signal;
  const inspectOnly = opts?.inspectOnly === true;
  const coldRetryBudgetMs = opts?._coldRetryBudgetMs;
  if (signal?.aborted) throw abortError(signal);
  if (this.inbox || this.guest) this._assertInboxAttested();
  const seq = this._beginSessionOp(sessionId);
  const probe = {};
  let lock;
  try {
    // Two overlapping resumes must never use the same discovery confirmation.
    if (this.verifyPersonaMcp && !this.guest) {
      const locks = this.mcpLoads ??= new Map();
      while (locks.has(sessionId)) await awaitSignal(locks.get(sessionId), signal);
      lock = Promise.withResolvers();
      locks.set(sessionId, lock.promise);
    }
    await this.ensureStarted(0, opts);
    if (signal?.aborted) throw abortError(signal);
    if (this.inbox || this.guest) this._assertInboxAttested();
    const servers = Array.isArray(mcpServers) ? mcpServers : [];
    const extraDirs = (Array.isArray(additionalDirectories) ? additionalDirectories.filter(Boolean) : []).map(dir => sessionPath(dir, this.launchCwd));
    const mcpKey = JSON.stringify(servers), extraDirsKey = JSON.stringify(extraDirs);
    const loaded = this.loadedSessions.get(sessionId);
    if (loaded?.loadedAt > 0 && (!loaded.inspectOnly || inspectOnly) && loaded.extraDirsKey === extraDirsKey &&
        (servers.length ? loaded.mcpKey === mcpKey && (!loaded.mcpReceipt || !mcpReceiptIssue(loaded.mcpReceipt)) : loaded.mcpKey)) return;
    if (!this._sessionSeqValid(sessionId, this.proc, seq)) return;
    // A flagged worker must be replaced before a real load resumes it, including callers that do not go through the
    // runtime's busyCall wrapper. This runs only on a cache miss; inspect-only history reads never own a session and
    // must not recycle the worker. Busy/protected workers are kept by the runtime guard and the load keeps retrying.
    if (!inspectOnly) await this.replaceStaleBeforeReuse(signal);
    if (signal?.aborted) throw abortError(signal);
    if (!this._sessionSeqValid(sessionId, this.proc, seq)) return;
    const started = Date.now(), sessionCwd = sessionPath(cwd, this.launchCwd);
    const params = {
      sessionId,
      cwd: sessionCwd && existsSync(sessionCwd) ? sessionCwd : process.env.HOME || "/tmp",
      mcpServers: servers,
      ...(extraDirs.length ? { additionalDirectories: extraDirs } : {}),
    };
    const timeoutMs = 3e4;
    const { _coldRetryBudgetMs: _coldBudget, ...callOpts } = opts || {};
    let res = await this.call("session/resume", params, timeoutMs, {
      ...callOpts, opSeq: seq,
      prepareParams: (p, child) => this._prepareMcp(p, child, probe),
    });
    if (signal?.aborted) throw abortError(signal);
    if (servers.length && !this._sessionSeqValid(sessionId, probe.child, seq)) throw this._mcpUnavailable("session/resume", "session_changed");
    const reason = this._mcpPreloadIssue(probe);
    if (reason) {
      res = await this._recoverMcpPreload({ sessionId, params, originMethod: "session/resume", probe, seq, signal, timeoutMs, reason, previousResult: res, budgetMs: coldRetryBudgetMs });
    } else {
      this._clearMcpStale();
      this._resetColdStaleBudget(sessionId);
    }
    const optionsReset = { appliedModel: undefined, appliedMode: undefined, appliedEffort: undefined, appliedOrch: undefined };
    if (this._recordLoadedSession(sessionId, probe.child, seq, started, {
      mcpKey, extraDirsKey, mcpReceipt: probe.receipt, acpModel: acpModelId(res ?? {}), inspectOnly, ...optionsReset,
    }) && res?.models?.availableModels) {
      this.availableModels = res.models.availableModels;
    }
    return res;
  } catch (error) {
    if (probe.child) this.evictSession(sessionId, probe.child, seq);
    throw error;
  } finally {
    if (this.loadedSessions.get(sessionId)?.mcpReceipt !== probe.receipt) removeMcpReceipt(probe.receipt);
    if (lock) {
      this.mcpLoads.delete(sessionId);
      lock.resolve();
    }
    this._endSessionOp(sessionId);
  }
}
async setModel(sessionId,modelId,timeoutMs=15e3,opts={}){if(modelId)return this.call("session/set_model",{sessionId,modelId},timeoutMs,opts)}async setMode(sessionId,modeId,timeoutMs=15e3,opts={}){if(modeId)try{return await this.call("session/set_mode",{sessionId,modeId},timeoutMs,opts)}catch(err){if(opts?.signal?.aborted)throw err;if(err?.code!==-32601&&!/method not found/i.test(err?.message||""))throw err;if(modeId==="default")return;throw Object.assign(new Error(`This Antigravity CLI (agy) is too old to switch to the "${modeId}" mode: it has no session/set_mode. Please update agy.`),{code:err.code,modeUnsupported:!0})}}async setConfigOption(sessionId,configId,value,opts={}){if(!(!configId||value===void 0||value===""))return this.call("session/set_config_option",{sessionId,configId,value},15e3,opts)}
async prompt(sessionId, promptBlocks, opts) {
  if (this.verifyPersonaMcp) {
    if (opts?.signal?.aborted || opts?.cancelled?.()) throw abortError(opts?.signal);
    if (!this.proc) throw this._mcpUnavailable("session/prompt", "session_changed");
    opts = { ...opts, expectedProc: opts?.expectedProc ?? this.proc, verifyMcp: true };
  }
  return this.call("session/prompt", { sessionId, prompt: promptBlocks }, 0, opts);
}
async cancel(sessionId,path="cancel"){this.notify("session/cancel",{sessionId},path)}async closeSession(sessionId,{noSpawn=!1}={}){if(this.evictSession(sessionId),noSpawn){if(!this.proc||this.closed)return{};try{return await this._rawCall("session/close",{sessionId},1e4)}catch(error){if(error?.authRecovery)throw error;return{}}}if((this.inbox||this.guest)&&!this.proc)return{};try{return await this.call("session/close",{sessionId},1e4)}catch(error){if(error?.authRecovery)throw error;return{}}}recycle(reason="agy acp recycled",quiet=!1,killReason){const child=this.proc,err=reason instanceof Error?reason:new Error(reason);return child&&(this.recycledChildren??=new WeakSet).add(child),!child||!this._forget(child,err)?Promise.resolve():(quiet||this.log(`agy acp: replacing the process (${err.message})`),this._kill(child,killReason??reason))}stop(err,reason){if(!this.closeError&&err)this.closeError=err;const stopErr=this.closeError||stoppedError();this.closeError?this.startAbort.abort(this.closeError):this.startAbort.abort();this.closed=!0;const child=this.proc;return child&&(this._forget(child,stopErr),this._kill(child,reason??(err?`error:${formatKillReason(err)}`:"shutdown"))),Promise.all([...this.dying,...[...this.startFlights].map(f=>f.catch(()=>{}))]).then(()=>{for(const c of[...this.nativeLogs.keys()])(!c?.pid||c.exitCode!==null||c.signalCode!==null)&&this._removeNativeLog(c)})}}function stoppedError(){return new Error("agy acp client stopped")}
const LAUNCH_PREFIX = "persona-agy-", OWNER_FILE = ".persona-owner", LEGACY_ORPHAN_MAX_AGE_MS = 7 * 864e5, DEFAULT_ORPHAN_SCAN_LIMIT = 256;
const activeLaunchDirs = new Map, activeLaunchIds = new Set;
let exitHookRegistered = false;

function launchDirId(directory) {
  try { const st = lstatSync(directory, { bigint: true }); return st.isDirectory() ? `${st.dev}:${st.ino}` : ""; } catch { return ""; }
}

// Whether the start directory path still holds the directory this client made there.
function ownsLaunchDir(paths) {
  const id = launchDirId(paths.directory);
  return !!id && (!paths.id || id === paths.id);
}

function createReceipt(path) {
  try { writeFileSync(path, "", { flag: "wx", mode: 0o600 }); return true; } catch { return false; }
}

// Prepares the receipt for another discovery without unnecessarily replacing its inode. A proxy still inside
// tools/list owns the empty receipt and watches it: unlinking would pin an inode that reaches nlink 0 and make the
// proxy shut itself down, which killed every slow cold discovery on retry (#12-18 incident). The same probe re-prepares
// the same path on a retry resume and agy reuses the live proxy for the identical server config, so an empty receipt
// is left exactly as it is (the proxy appends its pid with O_APPEND). A live pid is kept too. A terminal failure
// (discovery_failed / empty_catalog / proxy_exited / dead pid) belongs to a proxy that will never report again, so
// that receipt is replaced by a fresh inode to retire it and let agy start a new proxy. Garbage content is truncated
// in place; only a missing path is created.
function resetOrCreateReceipt(path) {
  let status = "";
  let existed = false;
  try { status = readFileSync(path, "utf8"); existed = true; } catch { /* missing: create below */ }
  if (existed) {
    const trimmed = status.trim();
    if (!trimmed) return true; // empty: the in-flight proxy still owns and will append to this inode
    const issue = mcpReceiptIssue(path);
    if (issue === undefined) return true; // live pid: discovery already confirmed
    if (issue === "discovery_failed" || issue === "empty_catalog" || issue === "proxy_exited") {
      removeMcpReceipt(path);
      return createReceipt(path);
    }
    // Non-empty but unparseable/unconfirmed: no live proxy writes such content, so reset it in place.
    let fd;
    try {
      fd = openSync(path, constants.O_WRONLY | constants.O_TRUNC | constants.O_NOFOLLOW, 0o600);
      return true;
    } catch { return false; } finally {
      if (fd !== undefined) try { closeSync(fd); } catch {}
    }
  }
  return createReceipt(path);
}

function removeMcpReceipt(path) {
  if (path) try { rmSync(path, { force: true }); } catch {}
}

// agy logs its plugin admin controls at start and on every change.
const PLUGINS_DISABLED_MARKER = "Plugins disabled by admin controls: true", PLUGINS_ALLOWED_MARKER = "Plugins disabled by admin controls: false";

function mcpReceiptIssue(path) {
  let status;
  if (path) try { status = readFileSync(path, "utf8").trimEnd().split("\n").at(-1); } catch {}
  if (["empty_catalog", "discovery_failed", "proxy_exited"].includes(status)) return status;
  const pid = Number(status);
  if (!Number.isSafeInteger(pid) || pid <= 0) return "discovery_unconfirmed";
  if (isPidDead(pid)) return "proxy_exited";
}

function isPidDead(pid, killFn = process.kill) {
  if (!Number.isSafeInteger(pid) || pid <= 0) return false;
  try { killFn(pid, 0); return false; } catch (error) { return error?.code === "ESRCH"; }
}

function writeOwnerFile(directory, pid, childPid) {
  writeFileSync(join(directory, OWNER_FILE), JSON.stringify(childPid ? { pid, childPid } : { pid }) + "\n", {
    flag: constants.O_WRONLY | constants.O_CREAT | constants.O_TRUNC | (constants.O_NOFOLLOW || 0), mode: 0o600,
  });
}

function readOwnerFile(filePath, expectedUid) {
  let fd;
  try {
    fd = openSync(filePath, constants.O_RDONLY | (constants.O_NOFOLLOW || 0));
    const st = fstatSync(fd);
    if (!st.isFile() || st.size <= 0 || st.size > 1024 || (expectedUid !== undefined && st.uid !== expectedUid)) return null;
    const buf = Buffer.allocUnsafe(st.size);
    let off = 0;
    while (off < st.size) {
      const n = readSync(fd, buf, off, st.size - off, off);
      if (n <= 0) break;
      off += n;
    }
    return JSON.parse(buf.subarray(0, off).toString("utf8"));
  } catch { return null; } finally { if (fd !== undefined) try { closeSync(fd); } catch {} }
}

function removeLaunchPathsSync({ directory, workspace } = {}, log) {
  let ok = true;
  if (directory) try { rmSync(directory, { recursive: true, force: true }); } catch (e) { ok = false; log?.(`agy acp log cleanup: ${e.message}`); }
  if (workspace) {
    try {
      const cur = lstatSync(workspace.path, { throwIfNoEntry: false });
      if (cur?.dev === workspace.dev && cur.ino === workspace.ino) rmSync(workspace.path, { recursive: true, force: true });
    } catch (e) { ok = false; log?.(`agy acp cwd cleanup: ${e.message}`); }
  }
  return ok;
}

function trackLaunchDir(paths, child = null) {
  if (!paths?.directory) return;
  if (!exitHookRegistered) {
    exitHookRegistered = true;
    process.on("exit", () => {
      for (const { child: c, paths: p } of [...activeLaunchDirs.values()]) {
        if (!c?.pid || c.exitCode !== null || c.signalCode !== null || isPidDead(c.pid)) {
          removeLaunchPathsSync(p);
          untrackLaunchDir(p);
        }
      }
    });
  }
  let id = activeLaunchDirs.get(paths.directory)?.id || "";
  if (!id) try { const s = lstatSync(paths.directory, { bigint: true }); id = `${s.dev}:${s.ino}`; } catch {}
  activeLaunchDirs.set(paths.directory, { paths, child, id });
  if (id) activeLaunchIds.add(id);
}

function untrackLaunchDir(paths) {
  const prev = paths?.directory && activeLaunchDirs.get(paths.directory);
  if (!prev) return;
  activeLaunchDirs.delete(paths.directory);
  if (prev.id) activeLaunchIds.delete(prev.id);
}

function canRemoveLaunchDir(fullPath, st, { now, legacyMaxAgeMs, kill, uid }) {
  let ownerSt;
  try { ownerSt = lstatSync(join(fullPath, OWNER_FILE), { throwIfNoEntry: false }); } catch { return false; }
  if (ownerSt) {
    if (ownerSt.isSymbolicLink() || !ownerSt.isFile() || (uid !== undefined && ownerSt.uid !== uid)) return false;
    const meta = readOwnerFile(join(fullPath, OWNER_FILE), uid);
    const ownerPid = meta?.pid, childPid = meta?.childPid;
    if (!Number.isSafeInteger(ownerPid) || ownerPid <= 0 || ownerPid === process.pid) return false;
    if (childPid !== undefined && (!Number.isSafeInteger(childPid) || childPid <= 0 || childPid === process.pid)) return false;
    return isPidDead(ownerPid, kill) && (childPid === undefined || isPidDead(childPid, kill));
  }
  if (!(legacyMaxAgeMs > 0) || now - Number(st.mtimeMs) < legacyMaxAgeMs) return false;
  let logSt, names;
  try {
    logSt = lstatSync(join(fullPath, "native.log"), { throwIfNoEntry: false });
    if (!logSt || logSt.isSymbolicLink() || !logSt.isFile() || (uid !== undefined && logSt.uid !== uid) || now - logSt.mtimeMs < legacyMaxAgeMs) return false;
    names = readdirSync(fullPath);
    if (names.length > 16) return false;
    for (const name of names) {
      const cs = lstatSync(join(fullPath, name));
      if (cs.isSymbolicLink() || !cs.isFile() || (uid !== undefined && cs.uid !== uid) || now - cs.mtimeMs < legacyMaxAgeMs) return false;
    }
    return true;
  } catch { return false; }
}

function sweepOrphanLaunchDirs({
  dir = tmpdir(), now = Date.now(), legacyMaxAgeMs = LEGACY_ORPHAN_MAX_AGE_MS, maxEntries = DEFAULT_ORPHAN_SCAN_LIMIT,
  kill = process.kill, uid = typeof process.geteuid === "function" ? process.geteuid() : undefined, log,
} = {}) {
  const stats = { scanned: 0, removed: 0, skipped: 0 };
  if (!dir || !(maxEntries > 0)) return stats;
  const absDir = isAbsolute(dir) ? dir : join(process.cwd(), dir);
  let entries;
  try { entries = readdirSync(absDir); } catch { return stats; }
  const normPath = (p) => (process.platform === "win32" ? p.toLowerCase() : p);
  let cwdId = "", cwdReal = "";
  try { const cs = statSync(process.cwd(), { bigint: true }); cwdId = `${cs.dev}:${cs.ino}`; cwdReal = normPath(realpathSync(process.cwd())); } catch {}
  for (const name of entries) {
    if (!name.startsWith(LAUNCH_PREFIX)) continue;
    if (stats.scanned >= maxEntries) break;
    stats.scanned++;
    const fullPath = join(absDir, name);
    let st;
    if (activeLaunchDirs.has(fullPath)) { stats.skipped++; continue; }
    try { st = lstatSync(fullPath, { bigint: true }); } catch { stats.skipped++; continue; }
    const dirId = `${st.dev}:${st.ino}`;
    let inCwd = !!(cwdId && dirId === cwdId);
    if (!inCwd && cwdReal && !st.isSymbolicLink() && st.isDirectory()) {
      try { const rp = normPath(realpathSync(fullPath)); inCwd = cwdReal === rp || cwdReal.startsWith(rp + (rp.endsWith(sep) ? "" : sep)); } catch {}
    }
    if (st.isSymbolicLink() || !st.isDirectory() || (uid !== undefined && Number(st.uid) !== uid) ||
        activeLaunchIds.has(dirId) || inCwd || !canRemoveLaunchDir(fullPath, st, { now, legacyMaxAgeMs, kill, uid })) {
      stats.skipped++;
      continue;
    }
    try {
      const again = lstatSync(fullPath, { bigint: true });
      if (again.isSymbolicLink() || !again.isDirectory() || `${again.dev}:${again.ino}` !== dirId || (uid !== undefined && Number(again.uid) !== uid)) {
        stats.skipped++;
        continue;
      }
      rmSync(fullPath, { recursive: true, force: true });
      stats.removed++;
    } catch (e) {
      stats.skipped++;
      log?.(`agy orphan tmp cleanup (${name}): ${e?.message || e}`);
    }
  }
  return stats;
}

// The log keeps its existing temporary path for the node's native status probe.
// Reserve a fresh empty workspace at a reusable name, with no existing path to trust.
function reserveAssistantCwd(logDirectory, name) {
  if (!name || !process.geteuid) return;
  try {
    const parent = realpathSync(dirname(logDirectory));
    const { uid, mode } = statSync(parent);
    if ((uid !== 0 && uid !== process.geteuid()) || ((mode & 0o022) && !(mode & 0o1000))) return;
    const path = join(parent, name);
    mkdirSync(path, { mode: 0o700 });
    const { dev, ino } = lstatSync(path);
    return { path, dev, ino };
  } catch {
    // A concurrent launch, an orphan, or an unusable temp directory keeps the private per-launch cwd.
  }
}
const SEATBELT_HEAD = /^\s*\(version\s+1\)\s*\(allow\s+default\)/;
function mergeSandboxLaunch(launch) {
  if (launch?.bin !== "/usr/bin/sandbox-exec" || launch.args?.[0] !== "-p" || typeof launch.args[1] !== "string") return launch;
  const outer = launch.args[1].replace(SEATBELT_HEAD, "");
  if (outer === launch.args[1] || !outer.trim()) return launch;
  const rest = launch.args.slice(2);
  const i = rest[0] === "/usr/bin/env" && typeof rest[1] === "string" && rest[1].startsWith("TMPDIR=") ? 2 : 0;
  if (rest[i] !== "/usr/bin/sandbox-exec" || rest[i + 1] !== "-p" || typeof rest[i + 2] !== "string" || !SEATBELT_HEAD.test(rest[i + 2])) return launch;
  const merged = [...rest];
  merged[i + 2] = `${rest[i + 2]}\n${outer}`;
  return { bin: merged[0], args: merged.slice(1), env: launch.env };
}
export{AgyAcpClient,OWNER_FILE,isPidDead,mergeSandboxLaunch,sweepOrphanLaunchDirs};
