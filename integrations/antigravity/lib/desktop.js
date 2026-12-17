import { desktopErrorReader, desktopInputTail } from "./desktop-errors.js"
import{createHash}from"node:crypto";import{constants,existsSync,readFileSync,statSync}from"node:fs";import{open,readdir}from"node:fs/promises";import{createConnection}from"node:net";import{request}from"node:http";import{homedir}from"node:os";import{basename,join,resolve}from"node:path";import{pathToFileURL}from"node:url";import{setTimeout as delay}from"node:timers/promises";import{createRuntime,interactionId,page,RpcError,snippet,summaryOf}from"../../runtime-sdk/index.js";import{cleanUserText,completedReply,hydrateExternalSizesAsync,lookupCachedItem,mapElicitationAnswer,mapPermissionToolCall,protectBrainDir,readTranscriptAsync,stepsMaxSeq,stepsToItemsAsync,transcriptVersion,verifiedTranscriptVersion,workspacePathOf}from"./map.js";import{EFFORT_SUFFIX,mapModels}from"./models.js";import{desktopDiskMs,historyMs,scanBrainIds}from"./history.js";import{createSummaryStateStore,isAgentIntroducedHead}from"./summary-db.js";const prefix="desktop-agy-",uuid=/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i,RUNTIME_ID_RE=/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/,LAUNCHER_RE=/^[A-Za-z_][A-Za-z0-9_-]{0,127}$/,ENUM_MODEL_RE=/^MODEL_[A-Z0-9_]+$/,EFFORTS=["low","medium","high","xhigh","max"],AUTO_ALIASES=[{id:"pro",name:"Antigravity Pro (Auto)"},{id:"flash",name:"Antigravity Flash (Auto)"},{id:"flash_lite",name:"Antigravity Flash Lite (Auto)"}],RETRY_CODES=new Set(["ECONNREFUSED","ECONNRESET","EPIPE"]),SKIP_HUB_ERR=new Set(["ENOENT","ELOOP","EISDIR","EACCES","EPERM","EOPNOTSUPP","ENXIO"]),label="Antigravity Desktop",PROBE_TAG="persona-probe",PROD_UI_VERBOSITY="CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",MAX_LISTED_TRANSCRIPTS=256,EMPTY_LISTED={toSeq:0,lastText:"",usage:{},turnError:void 0,hints:{cwd:"",parentId:"",prompt:""},lastReplyDone:!1,waitingSteps:[],firstWaitingIndex:-1,maxStepIndex:-1,stepCount:0,subHead:!1},isTooLargeError=err=>/too large|message larger than max/i.test(err?.message||""),trim=v=>typeof v=="string"?v.trim():"",validModelId=v=>{const id=trim(v);return!id||id[0]==="<"&&id.endsWith(">")||ENUM_MODEL_RE.test(id)?"":id},setBounded=(map,key,value,limit)=>{for(map.delete(key),map.set(key,value);map.size>limit;)map.delete(map.keys().next().value)};async function findHub(dir){const def=join(homedir(),".gemini","antigravity"),dirs=dir===undefined?[def,join(homedir(),".gemini","antigravity-ide")]:[dir];let live,mtime=-1;for(const base of dirs){const folder=join(base,"daemon");let files;try{files=await readdir(folder)}catch(error){if(error.code==="ENOENT")continue;throw error}for(const file of files.filter(name=>/^hub_\d+\.json$/.test(name))){const handle=await open(join(folder,file),constants.O_RDONLY|(constants.O_NOFOLLOW||0)|(constants.O_NONBLOCK||0)).catch(error=>{if(!SKIP_HUB_ERR.has(error?.code))throw error});if(!handle)continue;let d,stat;try{stat=await handle.stat();if(!stat.isFile()||typeof process.getuid==="function"&&(stat.uid!==process.getuid()||stat.mode&63)||stat.size>16384)continue;d=JSON.parse(await handle.readFile("utf8"))}catch{continue}finally{await handle.close()}if(!d||typeof d!=="object"||Array.isArray(d)||!Number.isSafeInteger(d.pid)||d.pid<=0||!Number.isInteger(d.httpPort)||d.httpPort<1||d.httpPort>65535||file!==`hub_${d.httpPort}.json`||typeof d.csrfToken!=="string"||!d.csrfToken)continue;try{process.kill(d.pid,0)}catch(error){if(error.code==="ESRCH")continue;if(error.code!=="EPERM")throw error}const alive=await new Promise(resolve=>{const socket=createConnection({host:"127.0.0.1",port:d.httpPort}),done=ok=>{socket.destroy(),resolve(ok)};socket.setTimeout(300),socket.once("connect",()=>done(!0)),socket.once("error",()=>done(!1)),socket.once("timeout",()=>done(!1))});if(alive&&(!live||stat.mtimeMs>mtime||stat.mtimeMs===mtime&&d.httpPort>live.httpPort))live={...d,dir:base},mtime=stat.mtimeMs}}return live}function imageItems(images){return Array.isArray(images)?images.map(image=>{const mimeType=trim(image.mime||image.mimeType||image.mime_type||image.media_type)||"image/png";return{media:{mimeType,...image.data?{inlineData:image.data}:{uri:pathToFileURL(resolve(image.path)).href}}}}):[]}function postJson(hub,path,headers,body,method,timeoutMs=15e3){return new Promise((resolve,reject)=>{let settled=!1;const done=(fn,v)=>{settled||(settled=!0,fn(v))},req=request({hostname:"127.0.0.1",port:hub.httpPort,method:"POST",agent:!1,path,headers:{"content-type":"application/json",...headers},signal:AbortSignal.timeout(timeoutMs)},res=>{const chunks=[];let bytes=0;res.on("error",err=>done(reject,err)),res.on("data",chunk=>{if(settled)return;if(bytes+=chunk.length,bytes>16777216){const err=new Error("Desktop RPC response is too large");done(reject,err),req.destroy(err);return}chunks.push(chunk)}),res.on("end",()=>{if(settled)return;if(!res.complete)return done(reject,new Error(`Antigravity ${method} response truncated`));const text=Buffer.concat(chunks).toString("utf8");if(res.statusCode!==200){let detail="";try{const msg=trim(JSON.parse(text)?.message);msg&&(detail=`: ${msg.slice(0,200)}`)}catch{}return done(reject,new Error(`Antigravity ${method} returned HTTP ${res.statusCode}${detail}`))}try{const parsed=text.trim()?JSON.parse(text):{};if(parsed===null||typeof parsed!="object")return done(reject,new Error(`Antigravity ${method} returned non-object JSON`));done(resolve,parsed)}catch(err){done(reject,err)}}),res.on("close",()=>{settled||res.complete||done(reject,new Error(`Antigravity ${method} response truncated`))})});req.on("error",err=>done(reject,err)),req.end(JSON.stringify(body??{}))})}const rpc=(hub,method,body,timeoutMs=15e3)=>postJson(hub,"/exa.language_server_pb.LanguageServerService/"+method,{"x-codeium-csrf-token":hub.csrfToken},body,method,timeoutMs),conversationRpc=(hub,method,body,timeoutMs=25e3)=>postJson(hub,"/product.v1.ConversationService/"+method,{"connect-protocol-version":"1","x-antigravity-csrf-token":hub.csrfToken},body,method,timeoutMs);function extractModelEntries(res){const entries=[];let defaultId="";const rawModels=Array.isArray(res)?res:Array.isArray(res?.models)?res.models:[];for(const item of rawModels){const id=validModelId(item?.id??item?.modelId??item?.model);id&&(entries.push({id,name:trim(item?.displayName)||trim(item?.label)||trim(item?.name)||id}),!defaultId&&(item?.default===!0||item?.isDefault===!0)&&(defaultId=id))}if(!entries.length&&Array.isArray(res?.clientModelConfigs)){const preferred=validModelId(res?.defaultOverrideModelConfig?.modelOrAlias?.alias??res?.defaultOverrideModelConfig?.modelOrAlias?.model);for(const cfg of res.clientModelConfigs){const id=validModelId(cfg?.id??cfg?.modelId??cfg?.modelOrAlias?.alias??cfg?.modelOrAlias?.model);id&&(entries.push({id,name:trim(cfg?.label)||trim(cfg?.name)||id}),!defaultId&&(cfg?.default===!0||cfg?.isDefault===!0||preferred&&id===preferred)&&(defaultId=id))}}return defaultId||(defaultId=validModelId(res?.defaultModel)),{entries,defaultId}}function resolveModel(requestedModel,requestedEffort,catalog,fallbackDefault=""){catalog=Array.isArray(catalog)?catalog:[];const raw=trim(requestedModel),effort=trim(requestedEffort).toLowerCase(),ids=new Set(catalog.map(m=>m.id));let resolved=raw?catalog.find(m=>m.id===raw||m.name.toLowerCase()===raw.toLowerCase())?.id||raw:fallbackDefault||catalog.find(m=>m.default)?.id||"";if(resolved&&EFFORTS.includes(effort)){const[base,existing]=resolved.split(EFFORT_SUFFIX),candidate=`${existing?base:resolved}-${effort}`;(ids.has(candidate)||!ids.size&&existing)&&(resolved=candidate)}return resolved}const CONTEXT_ENV_RE=/^Content of persona-context:\/\/[^\s<>]+:\r?\n<persona-context(?:\s[^>]*)?>(?:(?!<\/persona-context>)[\s\S])*<\/persona-context>$/,CONTEXT_TAG_WRAP_RE=/^<persona-context(?:\s[^>]*)?>(?:(?!<\/persona-context>)[\s\S])*<\/persona-context>$/,wrapContext=(uri,body)=>{const t=body.trim();return CONTEXT_ENV_RE.test(t)?t:`Content of persona-context:///${uri}:
${CONTEXT_TAG_WRAP_RE.test(t)?t:`<persona-context>
${t}
</persona-context>`}`};function buildStartPrompt({cwd,context,text,home,hasMedia}){const clean=trim(text);if(!clean&&!hasMedia)return"";const parts=[];return cwd&&cwd!==home&&parts.push(wrapContext("workspace.txt",`Working directory: ${cwd}`)),trim(context)&&parts.push(wrapContext("snapshot.txt",context)),clean&&parts.push(clean),parts.join(`

`)}const waitingStep = step => ["CORTEX_STEP_STATUS_WAITING", "WAITING"].includes(step?.status)
const activeStatus = status => status === "working" || status === "blocked"

function questionCard(entries){try{if(typeof entries==="string")entries=JSON.parse(entries)}catch{return}if(!Array.isArray(entries))return;const fields=entries.filter(e=>trim(e?.question)).map((e,i)=>({key:String(i),otherKey:`${i}_other`,question:e.question,multi:e.isMultiSelect??e.is_multi_select??e.multiSelect??false,choices:Array.isArray(e.options)?e.options.flatMap(o=>{const label=trim(o?.text??o?.label??o);return label?[{id:o?.id??label,label}]:[]}):[]}));if(!fields.length)return;const questions=fields.map(({question,multi,choices})=>({question,multi_select:multi,options:choices.map(({label})=>({label}))}));
  return { card: { kind: "question", tool_name: "AskUserQuestion", questions, can_cancel: true },
    answer(reply) {
      if (reply.cancel) return { cancelled: true }
      const { content } = mapElicitationAnswer({ fields }, reply)
      if (!content) return
      return { responses: fields.map(({ question, key, otherKey, multi, choices }) => {
        const value = content[key]
        const selected = choices.length && value !== undefined ? (multi ? value : [value]) : []
        const writeIn = content[otherKey] ?? (choices.length ? undefined : value)
        return { question, ...(selected.length ? { selectedOptionIds: selected } : {}),
          ...(writeIn ? { writeInResponse: [].concat(writeIn).join(", ") } : {}),
          ...(selected.length || writeIn ? {} : { skipped: true }) }
      }) }
    } }
}

const permissionFields = ["runCommand", "filePermission", "mcp", "permission", "approvalInteraction"]
function desktopCard(step){const spec=step.requestedInteraction??step.requested_interaction,tool=step.metadata?.toolCall??step.mcpTool?.toolCall??step.tool_calls?.[0],name=trim(tool?.name??step.type),type=name.replace(/^CORTEX_STEP_TYPE_/i,"").replaceAll("_","").toLowerCase(),key=spec&&["askQuestion",...permissionFields].find(key=>Object.hasOwn(spec,key));let args=tool?.args??{};try{if(tool?.argumentsJson)args=JSON.parse(tool.argumentsJson)??{}}catch{}
  if (key === "askQuestion" || !spec && (type === "askquestion" || step.askQuestion)) {
    const question = questionCard(spec?.askQuestion?.questions ?? step.askQuestion?.questions ?? args.questions)
    return question && { ...question, key: "askQuestion" }
  }
  const run = step.runCommand
  const command = run?.proposedCommandLine || run?.commandLine || run?.command || args.CommandLine || args.command
  const toolNameHint = run || type === "runcommand" ? "run_command" : tool?.name ?? key ?? name
  const rawInput = command ? { ...args, CommandLine: command, Cwd: run?.cwd ?? args.Cwd } : args
  const { toolName, toolInput, plan, isPlan } = mapPermissionToolCall({ name: toolNameHint, rawInput })
  const isReview = isPlan || ["plan", "exitplanmode", "requestfeedback"].includes(type) ||
    args.RequestFeedback === true || args.ArtifactMetadata?.RequestFeedback === true || step.notifyUser?.askForUserFeedback
  const field = key ?? (!spec && (isReview ? "approvalInteraction" :
    permissionFields.find(field => field.toLowerCase() === type || step[field]) ?? (step.mcpTool && "mcp")))
  if (!field) return
  const request = spec?.[field] ?? step[field]
  const path = request?.absolutePathUri, input = path ? { file_path: path } : { ...request?.resource, ...toolInput }
  const card = isReview
    ? { kind: "plan", tool_name: "ExitPlanMode", plan: plan || trim(args.Plan ?? args.plan ?? args.Content ?? step.plan ?? step.content) || step.notifyUser?.notificationContent }
    : { kind: "permission", tool_name: toolName, tool_input: input, summary: request?.actionDescription || summaryOf(toolName, input),
      ...(field === "runCommand" && (run?.cwd || step.cwd) ? { cwd: run?.cwd || step.cwd } : {}) }
  return { card, key: field, answer(reply) {
    const allow = isReview ? reply.approve ?? reply.allow : reply.allow
    if (typeof allow !== "boolean") return
    if (field === "permission" || field === "filePermission") {
      const note = trim(reply.feedback ?? reply.message)
      return { allow, scope: "PERMISSION_SCOPE_ONCE", ...(path ? { absolutePathUri: path } : {}),
        ...(field === "permission" && !allow && note ? { userDenyInstruction: note } : {}) }
    }
    return { confirm: allow, ...(field === "runCommand" && command ? {
      proposedCommandLine: command, ...(allow ? { submittedCommandLine: command } : {}),
    } : {}) }
  } }
}

const isRunningStatus=(convState,trajStatus)=>convState==="RUN_STATE_RUNNING"||convState==="RUN_STATE_CANCELLING"||["CASCADE_RUN_STATUS_RUNNING","CASCADE_RUN_STATUS_BUSY","CASCADE_RUN_STATUS_CANCELING"].includes(trajStatus);
const RUNNING_STEP_STATUSES = new Set(["CORTEX_STEP_STATUS_RUNNING", "RUNNING", "CORTEX_STEP_STATUS_IN_PROGRESS", "IN_PROGRESS"]);
function stepIsRunning(step) {
  return RUNNING_STEP_STATUSES.has(trim(step?.status).toUpperCase());
}
function canonicalJson(value) {
  if (value === null || value === undefined) return "null";
  if (Array.isArray(value)) return "[" + value.map(canonicalJson).join(",") + "]";
  if (typeof value === "object") {
    const keys = Object.keys(value).filter(k => value[k] !== undefined).sort();
    return "{" + keys.map(k => JSON.stringify(k) + ":" + canonicalJson(value[k])).join(",") + "}";
  }
  return JSON.stringify(value);
}
function sha256CanonicalArgs(value) {
  const normalized = value === undefined || value === null ? {} : value;
  return createHash("sha256").update(canonicalJson(normalized)).digest("hex");
}
function parseStepArgs(raw, jsonText) {
  if (typeof jsonText === "string" && jsonText.trim()) {
    try {
      const parsed = JSON.parse(jsonText);
      return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : parsed;
    } catch {
      return undefined;
    }
  }
  if (raw !== undefined) {
    if (typeof raw === "string") {
      try { return JSON.parse(raw); } catch { return undefined; }
    }
    return raw;
  }
  return {};
}
function matchesMcpToolName(name, serverName, toolName) {
  const n = trim(name);
  if (!n || !toolName) return false;
  if (n === toolName || n === `default_api:${toolName}`) return true;
  if (trim(serverName) && n === `${trim(serverName)}:${toolName}`) return true;
  const escaped = toolName.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  if (new RegExp(`^(?:mcp_)?(?:persona(?:[-_]desktop)?)(?:_[0-9a-f]{8,16})?[_:/]${escaped}$`, "i").test(n)) return true;
  if (new RegExp(`^mcp\\(persona(?:[-_]desktop)?/${escaped}\\)$`, "i").test(n)) return true;
  return false;
}
function stepMatchesMcpCall(step, toolName, wantHash) {
  const calls = [];
  if (step?.mcpTool && typeof step.mcpTool === "object") {
    const mt = step.mcpTool;
    if (mt.toolCall && typeof mt.toolCall === "object") {
      calls.push({
        name: mt.toolCall.name || mt.toolName,
        serverName: mt.serverName || mt.toolCall.serverName,
        args: parseStepArgs(mt.toolCall.args ?? mt.args, mt.toolCall.argumentsJson ?? mt.argumentsJson),
      });
    } else if (mt.toolName || mt.name) {
      calls.push({
        name: mt.toolName || mt.name,
        serverName: mt.serverName,
        args: parseStepArgs(mt.args ?? mt.arguments, mt.argumentsJson),
      });
    }
  }
  if (step?.metadata?.toolCall && typeof step.metadata.toolCall === "object") {
    const tc = step.metadata.toolCall;
    calls.push({ name: tc.name, serverName: tc.serverName, args: parseStepArgs(tc.args ?? tc.arguments, tc.argumentsJson) });
  }
  if (Array.isArray(step?.tool_calls)) {
    for (const tc of step.tool_calls) {
      if (tc && typeof tc === "object") {
        calls.push({ name: tc.name, serverName: tc.serverName, args: parseStepArgs(tc.args ?? tc.arguments, tc.argumentsJson) });
      }
    }
  }
  for (const c of calls) {
    let matched = false;
    let effectiveArgs = c.args;
    const rawName = trim(c.name);
    if (rawName === "call_mcp_tool" || rawName === "default_api:call_mcp_tool") {
      const a = c.args;
      if (a && typeof a === "object" && !Array.isArray(a)) {
        const srv = trim(a.ServerName ?? a.serverName ?? a.server_name);
        const tn = trim(a.ToolName ?? a.toolName ?? a.tool_name);
        if (tn === toolName && (!srv || srv === "persona-desktop" || srv === "persona")) {
          matched = true;
          effectiveArgs = a.Arguments ?? a.arguments ?? {};
        }
      }
    } else if (matchesMcpToolName(rawName, c.serverName, toolName)) {
      matched = true;
    }
    if (!matched) continue;
    if (!wantHash) return true;
    if (effectiveArgs !== undefined && sha256CanonicalArgs(effectiveArgs) === wantHash) return true;
  }
  return false;
}
function stepMatchesCliCall(step, toolName) {
  const candidates = [];
  if (step?.runCommand && typeof step.runCommand === "object") {
    candidates.push(step.runCommand.commandLine, step.runCommand.proposedCommandLine, step.runCommand.command);
  }
  const tcs = [step?.metadata?.toolCall, ...(Array.isArray(step?.tool_calls) ? step.tool_calls : [])];
  for (const tc of tcs) {
    if (!tc || typeof tc !== "object") continue;
    const name = trim(tc.name).replace(/^default_api:/, "");
    if (name && name !== "run_command" && name !== "runCommand") continue;
    const args = parseStepArgs(tc.args ?? tc.arguments, tc.argumentsJson);
    if (args && typeof args === "object") {
      candidates.push(args.CommandLine, args.commandLine, args.command);
    }
  }
  const escaped = toolName.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const cliRe = new RegExp(`(?:^|[\\s;&|(\`"'])(?:[^\\s"'\`]*[\\\\/])?(?:persona-node|personad)(?:\\.exe)?["']?\\s+tool\\s+(?:--?\\S+\\s+)*["']?${escaped}["']?(?=$|[\\s;&|)\`"'])`);
  for (const cmd of candidates) {
    if (typeof cmd === "string" && cliRe.test(cmd)) return true;
  }
  return false;
}
function stepMatchesCall(rawStep, kind, toolName, wantHash) {
  const step = rawStep?.step ?? rawStep;
  if (!step || typeof step !== "object" || !stepIsRunning(step)) return false;
  if (kind === "mcp") return stepMatchesMcpCall(step, toolName, wantHash);
  if (kind === "cli") return stepMatchesCliCall(step, toolName);
  return false;
}
function lastReplyCompleted(steps){const last=steps.findLast(s=>["USER_INPUT","PLANNER_RESPONSE","GENERIC","ERROR_MESSAGE"].includes(s?.type));return completedReply(last)}function waitingStepsOf(steps){const out=[];let firstWaitingIndex=-1,maxStepIndex=-1;for(let i=0;i<steps.length;i++){const step=steps[i],idx=typeof step?.step_index=="number"?step.step_index:i;idx>maxStepIndex&&(maxStepIndex=idx),waitingStep(step)&&(out.push({stepIndex:idx,step}),(firstWaitingIndex<0||idx<firstWaitingIndex)&&(firstWaitingIndex=idx))}return{waitingSteps:out,firstWaitingIndex,maxStepIndex}}function deriveStatus(convState,trajStatus,hasWaiting,lastReplyDone){return hasWaiting?"blocked":isRunningStatus(convState,trajStatus)?"working":lastReplyDone?"done":"idle"}const explicitInputCount=steps=>steps.filter(s=>s?.type==="USER_INPUT"&&(!s.source||s.source==="USER_EXPLICIT")).length,isAbsPath=p=>!!p&&!/[\0\r\n]/.test(p)&&(p.startsWith("/")&&!p.startsWith("//")||/^[A-Za-z]:[\\/]/.test(p));function workspaceCwdFromContent(raw){let rest=trim(raw);const m=/<USER_REQUEST>\s*([\s\S]*?)\s*<\/USER_REQUEST>/.exec(rest);for(m&&(rest=trim(m[1]));rest.startsWith("Content of persona-context://");){const nl=rest.indexOf("\n");if(nl<0)break;const hdr=rest.slice(0,nl).replace(/\r$/,""),after=rest.slice(nl+1),oe=after.indexOf(">");if(oe<0||!/^<persona-context(?:\s[^>]*)?>/i.test(after.slice(0,oe+1)))break;const ci=after.indexOf("</persona-context>",oe+1);if(ci<0)break;const body=trim(after.slice(oe+1,ci));if(hdr==="Content of persona-context:///workspace.txt:"&&body.startsWith("Working directory:")){const d=trim(body.slice(18));if(isAbsPath(d))return d.length>1?d.replace(/\/+$/,""):d}rest=trim(after.slice(ci+18))}return""}function systemMessageMeta(raw){for(let s=String(raw||""),a;(a=s.indexOf("<SYSTEM_MESSAGE>"))>=0;){const after=s.slice(a+16),t=trim(after);if(t.startsWith("[Message]")){const b=t.indexOf("</SYSTEM_MESSAGE>"),body=trim(b>=0?t.slice(0,b):t),ci=body.indexOf(" content="),hdr=ci>=0?body.slice(0,ci):body.split("\n",1)[0],prompt=ci>=0?trim(body.slice(ci+9)):"";let parentId="";for(const tok of hdr.split(/\s+/))if(tok.startsWith("sender=")){const id=tok.slice(7).split("/",1)[0];uuid.test(id)&&(parentId=id.toLowerCase())}return{parentId,prompt}}s=after}return{}}function promptLineTitle(text){const line=cleanUserText(String(text||"")).split(/\r?\n/).map(trim).find(l=>l&&!/^Content of \S+:$/.test(l))||"";return line?snippet(line,60):""}function transcriptHints(steps){let cwd="",parentId="",prompt="",sawUser=!1;for(const step of steps)if(step?.type==="USER_INPUT"&&(!step.source||step.source==="USER_EXPLICIT")){cwd||(cwd=workspaceCwdFromContent(step.content));const t=promptLineTitle(step.content);t&&t.toLowerCase()!=="/compact"&&(sawUser=!0,prompt||(prompt=t))}else if(!sawUser&&(step?.type==="SYSTEM_MESSAGE"||step?.type==="CORTEX_STEP_TYPE_SYSTEM_MESSAGE")&&(!parentId||!prompt)){const m=systemMessageMeta(step.content);parentId||(parentId=m.parentId||""),prompt||(prompt=m.prompt?promptLineTitle(m.prompt):"")}return{cwd,parentId,prompt}}function createDesktopRuntime({dir,home=homedir(),socketPath,instance,log,runtime:runtimeOption="antigravity-desktop",agent:agentOption="antigravity-desktop",name:nameOption=label,launcher:launcherOption="antigravity-desktop",defaultModel:defaultModelOption="",discover=findHub,call=rpc,conversationCall,discoverModels:discoverModelsFn,hubCacheMs=discover===findHub?5e3:0,pollMs=1e3,watchIdleMaxMs,workingPollMs=1500,interruptPollMs=200,interruptTimeoutMs=5e3,refreshMs}={}){const runtimeId=trim(runtimeOption)||"antigravity-desktop";if(!RUNTIME_ID_RE.test(runtimeId))throw new Error("Unsupported Antigravity desktop runtime id");const agentId=trim(agentOption)||runtimeId;if(!RUNTIME_ID_RE.test(agentId))throw new Error("Unsupported Antigravity desktop agent id");const launcherName=trim(launcherOption)||runtimeId;if(!LAUNCHER_RE.test(launcherName))throw new Error("Unsupported Antigravity desktop launcher name");const displayName=trim(nameOption)||label,explicitDefault=trim(defaultModelOption),convFn=typeof conversationCall=="function"?conversationCall:call===rpc?conversationRpc:void 0,idlePollCapMs=Math.max(pollMs,watchIdleMaxMs??Math.min(5e3,pollMs*5)),watched=new Map,waitingAsks=new Map,waitingPending=new Map,sessionMeta=new Map,recentlyCreated=new Map,verifiedActive=new Map,convIds=new Map,archivedIds=new Set,convExcludeCache=new Map,sentMsgIds=new Map,sentMsgVersions=new Map,observedModels=new Map,listedTranscriptCache=new Map,listSummaryCache=new WeakMap;let base=dir||join(homedir(),".gemini","antigravity"),summaryStore=createSummaryStateStore(join(base,"conversation_summaries.db")),cachedHub,cachedHubAt=0,lastReportedHostPid=0,catalog=[],catalogAt=0,catalogLoaded=!1,catalogFlight,workingPollTimer,stopped=!1,askAttempt=0,waitingSeq=0,rt;
function syncHostPid(hub) {
  const pid = Number.isSafeInteger(hub?.pid) && hub.pid > 1 ? hub.pid : 0;
  if (pid === lastReportedHostPid) return;
  lastReportedHostPid = pid;
  rt?.hostPids(pid > 0 ? [pid] : []);
}function raw(id){if(typeof id!="string"||!id.startsWith(prefix)||!uuid.test(id.slice(prefix.length)))throw new RpcError("Unknown Antigravity desktop session","not_found");return id.slice(prefix.length)}function readConfiguredModel(){const file=join(base,"settings.json");if(!existsSync(file))return"";try{return trim(JSON.parse(readFileSync(file,"utf8"))?.model)}catch{return""}}const sentMsgVersionOf=rawId=>sentMsgVersions.get(rawId)||0,bumpSentMsgVersion=rawId=>setBounded(sentMsgVersions,rawId,sentMsgVersionOf(rawId)+1,512),recordClientMsgId=(rawId,ordinal,text,clientMsgId)=>{clientMsgId&&(setBounded(sentMsgIds,`${rawId}:${ordinal}`,{text:cleanUserText(String(text||"")),clientMsgId},512),bumpSentMsgVersion(rawId))},clientMsgIdFor=rawId=>(_idx,text,ordinal)=>{const entry=sentMsgIds.get(`${rawId}:${ordinal}`);if(entry&&(!entry.text||entry.text===cleanUserText(String(text||""))))return entry.clientMsgId},rememberModel=id=>{const clean=validModelId(id);clean&&setBounded(observedModels,clean,{id:clean,name:clean},100)},rememberMeta=(rawId,patch)=>setBounded(sessionMeta,rawId,{...sessionMeta.get(rawId),...patch,updatedAt:Date.now()},500),transcriptHistory=(id,branch,revision,compact)=>[id,"no-tool-media","content-v4","swarm-hint",branch,revision,...compact?["compact"]:[]].join(":"),transcriptMtimeMs=rawId=>{try{return statSync(join(base,"brain",rawId,".system_generated","logs","transcript.jsonl")).mtimeMs}catch{return 0}};
// firstValidUpdatedMs walks the row time sources in priority order and returns the first candidate
// that parses to a real post-epoch ms. A non-empty Go zero-time string such as
// "0001-01-01 00:00:00+00:00" (which V8 mis-parses as 2001) must not short-circuit the later
// valid createdTime/createTime fallbacks the way a plain || chain would.
const firstValidUpdatedMs=(...values)=>{for(const value of values){const ms=historyMs(value);if(ms>0)return ms}return 0};
async function summarizeTranscriptAsync(steps){const cached=listSummaryCache.get(steps);if(cached)return cached;const summary=await stepsToItemsAsync(steps,{full:!1,summaryOnly:!0});return listSummaryCache.set(steps,summary),summary}async function readListedTranscript(rawId,hot=!1){const brainDir=join(base,"brain",rawId),version=transcriptVersion(brainDir,!1);if(!version)return listedTranscriptCache.delete(rawId),EMPTY_LISTED;const cached=listedTranscriptCache.get(rawId);if(version.settled&&cached?.versionKey===version.key)return setBounded(listedTranscriptCache,rawId,cached,MAX_LISTED_TRANSCRIPTS),cached;const rawTx=await readTranscriptAsync(brainDir,!1,{cold:!hot}),parsed=await summarizeTranscriptAsync(rawTx.steps);parsed.usage?.model&&rememberModel(parsed.usage.model);const{waitingSteps,firstWaitingIndex,maxStepIndex}=waitingStepsOf(rawTx.steps),entry={versionKey:version.key,toSeq:parsed.toSeq,lastText:parsed.lastText,usage:parsed.usage||{},turnError:parsed.turnError,inputTail:desktopInputTail(rawTx.steps.at(-1)),hints:transcriptHints(rawTx.steps),lastReplyDone:lastReplyCompleted(rawTx.steps),waitingSteps,firstWaitingIndex,maxStepIndex,stepCount:rawTx.steps.length,subHead:isAgentIntroducedHead(rawTx.steps)};return!stopped&&verifiedTranscriptVersion(rawTx,version)&&setBounded(listedTranscriptCache,rawId,entry,MAX_LISTED_TRANSCRIPTS),entry}async function readMappedTranscriptAsync(id,full=!1){const rawId=raw(id),brainDir=join(base,"brain",rawId),{steps,branch,revision,compact}=await readTranscriptAsync(brainDir,!0),history=transcriptHistory(id,branch,revision,compact),msgVer=sentMsgVersionOf(rawId),cacheSlot=`${brainDir}|${full?1:0}`,cacheKey=`${cacheSlot}|${history}|m${msgVer}`,mapped=await stepsToItemsAsync(steps,{brainDir,full,deferExternalSize:!full,clientMsgIdFor:clientMsgIdFor(rawId),clientMsgKey:String(msgVer),cacheSlot,cacheKey});return mapped.usage?.model&&rememberModel(mapped.usage.model),{...mapped,steps,history}}async function getHub(force = false) {
  if (!force && hubCacheMs > 0 && cachedHub && Date.now() - cachedHubAt < hubCacheMs) return cachedHub
  const hub = await discover(dir)
  if (hub?.dir !== cachedHub?.dir || hub?.httpPort !== cachedHub?.httpPort) {
    catalogLoaded = false
    catalog = []
  }
  cachedHub = hub
  cachedHubAt = Date.now()
  syncHostPid(cachedHub)
  if (dir === undefined && hub?.dir && hub.dir !== base) {
    summaryStore.close()
    base = hub.dir
    summaryStore = createSummaryStateStore(join(base, "conversation_summaries.db"))
    listedTranscriptCache.clear()
  }
  return cachedHub
}async function withHub(fn,{allowOffline=!1}={}){let hub=await getHub(!1);if(!hub){if(allowOffline)return;throw new Error("Antigravity Desktop is offline")}try{return await fn(hub)}catch(err){if(!RETRY_CODES.has(err?.code))throw err;if(cachedHub=void 0,cachedHubAt=0,hub=await getHub(!0),!hub){if(allowOffline)return;throw new Error("Antigravity Desktop is offline")}return await fn(hub)}}const callConv=(hub,method,body)=>{if(!convFn)throw new RpcError("Antigravity Desktop ConversationService is unavailable","unsupported");return convFn(hub,method,body)},summaries=async hub=>(await call(hub,"GetAllCascadeTrajectories",{})).trajectorySummaries||{};async function loadTrajs(hub){try{return await summaries(hub)}catch(err){if(!convFn||RETRY_CODES.has(err?.code))throw err;return{}}}async function listAllConversations(hub,{includeArchived=!1,pages=2}={}){const list=[];let pageToken="";for(let i=0;i<pages;i++){const res=await convFn(hub,"ListConversations",{pageSize:100,includeArchived,...pageToken?{pageToken}:{}});if(Array.isArray(res?.conversations)&&list.push(...res.conversations),pageToken=trim(res?.nextPageToken),!pageToken)break}return list}function launcherEntry(modelsList=catalog){modelsList=Array.isArray(modelsList)?modelsList:[];const selected=modelsList.find(m=>m.default)?.id||explicitDefault||readConfiguredModel();return{name:launcherName,agent:agentId,display_name:displayName,...selected?{model:selected}:{},models:modelsList,prompt_optional:!0}}function publishCatalog(entries,preferredDefault=""){return catalog=mapModels(entries,explicitDefault||preferredDefault||readConfiguredModel()),catalogAt=Date.now(),catalogLoaded=!0,rt.launchersChanged([launcherEntry(catalog)]),catalog}async function discoverDesktopCatalog(hub,{refresh=!1}={}){if(typeof discoverModelsFn=="function"){const{entries,defaultId}=extractModelEntries(await discoverModelsFn(hub,{refresh}));return publishCatalog(entries,defaultId)}if(convFn)try{const{entries,defaultId}=extractModelEntries(await convFn(hub,"ListModels",{}));if(entries.length)return publishCatalog(entries,defaultId)}catch(err){if(RETRY_CODES.has(err?.code))throw err}try{const{entries,defaultId}=extractModelEntries(await call(hub,"GetCascadeModelConfigData",{}));if(entries.length)return publishCatalog(entries,defaultId)}catch(err){if(RETRY_CODES.has(err?.code))throw err}const configured=explicitDefault||readConfiguredModel(),fallback=[...configured?[{id:configured,name:configured}]:[],...observedModels.values(),...AUTO_ALIASES];return publishCatalog(fallback,configured||"pro")}const ensureWorkingPoll=()=>{stopped||workingPollTimer||workingPollMs<=0||(workingPollTimer=setInterval(()=>rt.sessionsChanged(0),workingPollMs),workingPollTimer.unref?.())},stopWorkingPoll=()=>{workingPollTimer&&(clearInterval(workingPollTimer),workingPollTimer=void 0)};const convIdFor=id=>convIds.get(id.toLowerCase())||id;async function confirmExists(hub,cascadeId){if(!convFn)throw new RpcError("Desktop session no longer listed","not_found");try{await convFn(hub,"GetConversation",{conversationId:convIdFor(cascadeId)})}catch(err){throw RETRY_CODES.has(err?.code)?err:new RpcError("Desktop session no longer listed","not_found")}}
function clearWaiting(cascadeId) {
  const low = cascadeId.toLowerCase()
  for (const f of waitingPending.get(low) ?? []) f.aborted = true
  waitingPending.delete(low)
  for (const ask of waitingAsks.get(cascadeId)?.values() ?? []) ask.controller.abort()
  waitingAsks.delete(cascadeId)
}
function clearAllWaiting() {
  for (const id of new Set([...waitingPending.keys(), ...waitingAsks.keys()])) clearWaiting(id)
}

async function refreshWaiting(hub, cascadeId, traj, listed, active, hubCascadeId = convIdFor(cascadeId)) {
  const low = cascadeId.toLowerCase()
  if (stopped || archivedIds.has(low)) return false
  const prior = waitingAsks.get(cascadeId)
  const localWait = listed.waitingSteps.length > 0
  let rows = traj?.waitingSteps
  let baseOffset = 0
  const flight = { seq: ++waitingSeq, aborted: false }
  let flights = waitingPending.get(low)
  if (!flights) waitingPending.set(low, flights = new Set())
  flights.add(flight)
  try {
    if (!Array.isArray(rows)) {
      if (!active && !localWait && !prior?.size) return localWait
      const totalSteps = Math.max(Number(traj?.stepCount) || 0, listed.stepCount || 0, listed.toSeq || 0)
      let stepOffset = Math.max(0, totalSteps - 16)
      if (listed.firstWaitingIndex >= 0) stepOffset = Math.min(stepOffset, listed.firstWaitingIndex)
      for (const idx of prior?.keys() ?? []) stepOffset = Math.min(stepOffset, idx)
      stepOffset = Math.max(0, stepOffset)
      try {
        rows = (await call(hub, "GetCascadeTrajectorySteps", {
          cascadeId: hubCascadeId,
          stepOffset,
          trajectoryVerbosity: PROD_UI_VERBOSITY,
        }, 3e3))?.steps
        baseOffset = stepOffset
      } catch {}
    }
    if (stopped || flight.aborted || archivedIds.has(low)) return !stopped && !archivedIds.has(low) && waitingAsks.has(cascadeId)
    for (const f of flights) if (f.seq < flight.seq) f.aborted = true
    const asks = waitingAsks.get(cascadeId) ?? new Map()
    const native = Array.isArray(rows)
    const observed = new Map(
      native
        ? rows.map((row, index) => [row?.stepIndex ?? row?.step_index ?? (baseOffset + index), row?.step ?? row])
        : listed.waitingSteps.map(({ stepIndex, step }) => [stepIndex, step]),
    )
    const trajectoryId = traj?.trajectoryId || hubCascadeId
    for (const [index, ask] of asks) {
      const localResolved = !native && ask.fromLocal && listed.maxStepIndex >= index && !observed.has(index)
      if (ask.trajectoryId === trajectoryId && ((!native && !localResolved && !observed.has(index)) || waitingStep(observed.get(index)))) continue
      ask.controller.abort()
      asks.delete(index)
    }
    for (const [stepIndex, step] of observed) {
      const existing = asks.get(stepIndex)
      if (!rt.hubConnected || !waitingStep(step) || (existing && !existing.retry) || !Number.isSafeInteger(stepIndex) || stepIndex < 0) continue
      const prompt = desktopCard(step)
      if (!prompt) continue
      const controller = new AbortController(), { signal } = controller
      const session_id = prefix + cascadeId
      const id = existing?.retry && existing.trajectoryId === trajectoryId && existing.kind === prompt.card.kind
        ? existing.id
        : `${interactionId(runtimeId, session_id, prompt.card.kind, `${trajectoryId}:${stepIndex}`)}-${++askAttempt}`
      const clearAsk = () => {
        if (asks.get(stepIndex)?.controller === controller) {
          asks.delete(stepIndex)
          if (!asks.size && waitingAsks.get(cascadeId) === asks) waitingAsks.delete(cascadeId)
        }
      }
      asks.set(stepIndex, { controller, trajectoryId, fromLocal: !native, id, kind: prompt.card.kind, retry: false })
      void rt.ask({ id, session_id, ...prompt.card }, { signal }).then(reply => {
        if (signal.aborted) return
        if (reply?.unavailable) {
          const current = asks.get(stepIndex)
          if (current?.controller === controller) current.retry = true
          return
        }
        if (!reply || reply.dismiss || reply.pending) return
        const answer = prompt.answer(reply)
        if (answer) return withHub(hub => signal.aborted ? undefined : call(hub, "HandleCascadeUserInteraction", {
          cascadeId: hubCascadeId, interaction: { trajectoryId, stepIndex, [prompt.key]: answer },
        }))
      }).catch(error => {
        clearAsk()
        if (!signal.aborted) log?.(error.message)
      })
    }
    if (asks.size) waitingAsks.set(cascadeId, asks)
    else waitingAsks.delete(cascadeId)
    return native ? [...observed.values()].some(waitingStep) : localWait
  } finally {
    flights.delete(flight)
    if (!flights.size && waitingPending.get(low) === flights) waitingPending.delete(low)
  }
}

const watchVersionKey = (brainDir, rawId, version = transcriptVersion(brainDir, true), msgVer = sentMsgVersionOf(rawId)) =>
  version ? (version.settled ? `${version.key}|m${msgVer}` : "") : `missing|m${msgVer}`

function seedWatchedCursor(id, toSeq, history, version, msgVer) {
  const entry = watched.get(id)
  if (!entry || entry.stopped || entry.previous !== null) return
  entry.previous = { toSeq, history }
  entry.lastVersionKey = version !== undefined ? watchVersionKey(entry.brainDir, entry.rawId, version, msgVer) : ""
}

function clearWatched(id) {
  const entry = watched.get(id)
  if (!entry) return
  entry.stopped = true
  clearTimeout(entry.timer)
  protectBrainDir(entry.brainDir, false)
  watched.delete(id)
}

const desktopErrors = desktopErrorReader(() => { if (!stopped) rt.sessionsChanged(0) })
const updateConversation=(rawId,annotations)=>withHub(hub=>callConv(hub,"UpdateConversation",{conversationId:convIdFor(rawId),annotations})),initialLauncher=launcherEntry([]);rt=createRuntime({async listSessions(){const fetched=await withHub(async hub=>{let convs2=null;if(convFn)try{convs2=await listAllConversations(hub)}catch(err){if(RETRY_CODES.has(err?.code))throw err}return{hub,convs:convs2,trajs:await(convs2?loadTrajs(hub):summaries(hub))}},{allowOffline:!0});if(!fetched){desktopErrors.clear();syncHostPid(void 0);clearAllWaiting();return stopWorkingPoll(),[]}const{hub,convs,trajs}=fetched,now=Date.now();let summaryMap;try{summaryMap=summaryStore.states()}catch{summaryMap=new Map}const summaryByLow=new Map;for(const[k,v]of summaryMap)summaryByLow.has(k.toLowerCase())||summaryByLow.set(k.toLowerCase(),v);for(const[id,info]of recentlyCreated)now-info.createdAt>12e4&&recentlyCreated.delete(id);for(const[id,info]of verifiedActive)now-info.at>3e4&&verifiedActive.delete(id);const byId=new Map,trajByLow=new Map,trajKeyByLow=new Map,excludedIds=new Set(archivedIds),isExcludedConv=c=>c?.annotations?.archived===!0||c?.deleted===!0||c?.state?.deleted===!0||Array.isArray(c?.metadata?.tags)&&c.metadata.tags.includes(PROBE_TAG);for(const[k,v]of Object.entries(trajs))if(uuid.test(k)){const l=k.toLowerCase();trajByLow.has(l)||(trajByLow.set(l,v),trajKeyByLow.set(l,k))}if(convs!==null)for(const conv of convs){const id=conv?.id;if(!(!id||!uuid.test(id))){const low=id.toLowerCase();if(isExcludedConv(conv)){excludedIds.add(low),convExcludeCache.delete(id),convExcludeCache.delete(low),id!==low&&setBounded(convIds,low,id,256);continue}archivedIds.delete(low),excludedIds.delete(low),convExcludeCache.delete(id),convExcludeCache.delete(low),id!==low?setBounded(convIds,low,id,256):convIds.delete(low),byId.has(low)||byId.set(low,conv)}}for(const key of Object.keys(trajs)){const low=key.toLowerCase();uuid.test(key)&&!byId.has(low)&&!excludedIds.has(low)&&byId.set(low,null)}for(const[id,info]of verifiedActive){const low=id.toLowerCase();!byId.has(low)&&!excludedIds.has(low)&&byId.set(low,info.conv)}for(const[id,info]of recentlyCreated){const low=id.toLowerCase();if(!byId.has(low)&&!excludedIds.has(low)){const iso=new Date(info.createdAt).toISOString();byId.set(low,{id:low,metadata:{createTime:iso},annotations:info.title?{title:info.title}:{},state:{runState:info.working?"RUN_STATE_RUNNING":"RUN_STATE_IDLE",updateTime:iso}})}}for(const id of new Set([...waitingPending.keys(),...waitingAsks.keys()]))if(!byId.has(id.toLowerCase()))clearWaiting(id);const candidates=[];for(const[rawId,conv]of byId){const traj=trajs[rawId]??trajByLow.get(rawId),meta=sessionMeta.get(rawId)||{},convState=conv?.state?.runState,sessionId=prefix+rawId,updatedMs=firstValidUpdatedMs(conv?.state?.updateTime,traj?.lastModifiedTime,traj?.createdTime,conv?.metadata?.createTime,meta.createdAt?new Date(meta.createdAt).toISOString():void 0),updatedAt=updatedMs>0?new Date(updatedMs).toISOString():void 0,recencyMs=Math.max(updatedMs,transcriptMtimeMs(rawId)),hasWaitingSummary=Array.isArray(traj?.waitingSteps)&&traj.waitingSteps.some(r=>waitingStep(r?.step??r)),isActive=isRunningStatus(convState,traj?.status)||hasWaitingSummary||waitingAsks.has(rawId),isWatched=watched.has(sessionId);candidates.push({rawId,sessionId,conv,traj,meta,convState,updatedAt,recencyMs,isActive,isWatched})}const chosen=rt.recent(candidates,{days:14,max:80,id:c=>c.sessionId,updatedAt:c=>c.recencyMs,pinned:c=>c.isActive||c.isWatched||recentlyCreated.has(c.rawId)});const cwdById=new Map;const staged=(await Promise.all(chosen.map(async({rawId,sessionId,conv,traj,meta,convState,updatedAt,isActive,isWatched})=>{if(conv===null&&convs!==null&&convFn){const stamp=`${updatedAt||""}|${traj?.stepCount??""}`,cached=convExcludeCache.get(rawId);if(cached?.stamp===stamp){if(cached.excluded)return clearWaiting(rawId),null}else try{const res=await convFn(hub,"GetConversation",{conversationId:convIdFor(rawId)}),excluded=isExcludedConv(res?.conversation??res);if(setBounded(convExcludeCache,rawId,{stamp,excluded},256),excluded)return clearWaiting(rawId),null}catch(err){RETRY_CODES.has(err?.code)||setBounded(convExcludeCache,rawId,{stamp,excluded:!1},256)}}const t=await readListedTranscript(rawId,isActive||isWatched),localStatus=deriveStatus(convState,traj?.status,t.waitingSteps.length>0,t.lastReplyDone),hubCascadeId=Object.hasOwn(trajs,rawId)?rawId:trajKeyByLow.get(rawId)||convIdFor(rawId),hasWaiting=await refreshWaiting(hub,rawId,traj,t,activeStatus(localStatus)||isWatched,hubCascadeId),status=deriveStatus(convState,traj?.status,hasWaiting,t.lastReplyDone),rawCwd=meta.cwd||workspacePathOf({WorkspaceURIs:traj?.workspaces?.map(w=>w.workspaceFolderAbsoluteUri)})||t.hints.cwd||"";
const nativeError = desktopErrors.read(rawId, status === "idle" && !t.turnError && !stopped && !archivedIds.has(rawId),
  t.inputTail, t.versionKey, traj, async stepOffset => (await call(hub, "GetCascadeTrajectorySteps", {
    cascadeId: hubCascadeId, stepOffset, disableRehydration: true,
  }, 1500))?.steps)
if (rawCwd) cwdById.set(rawId,rawCwd)
return {rawId,sessionId,conv,traj,meta,t: nativeError ? {...t, turnError: nativeError} : t,status,rawCwd,updatedAt}}))).filter(Boolean);const rows=[];for(const{rawId,sessionId,conv,traj,meta,t,status,rawCwd,updatedAt}of staged){const updatedMs=historyMs(updatedAt);const{hints}=t,sm=summaryMap.get(rawId)??summaryByLow.get(rawId),metaParent=trim(traj?.trajectoryMetadata?.parentConversationId||sm?.parent_conversation_id||conv?.metadata?.parentConversationId||conv?.parentConversationId||traj?.parentConversationId),rawParent=(uuid.test(metaParent)?metaParent.toLowerCase():"")||hints.parentId,parentId=rawParent&&rawParent!==rawId?rawParent:"";let inheritedCwd=parentId?cwdById.get(parentId)||"":"";if(!rawCwd&&parentId&&!inheritedCwd&&!cwdById.has(parentId)){const parentMeta=sessionMeta.get(parentId),parentTraj=trajs[parentId]??trajByLow.get(parentId);inheritedCwd=parentMeta?.cwd||workspacePathOf({WorkspaceURIs:parentTraj?.workspaces?.map(w=>w.workspaceFolderAbsoluteUri)})||(await readListedTranscript(parentId,!1)).hints.cwd||"",cwdById.set(parentId,inheritedCwd)}const cwd=rawCwd||inheritedCwd||home||"",given=trim(conv?.annotations?.title)||trim(meta.title)||trim(conv?.state?.summary)||trim(traj?.summary),prompted=given?"":hints.prompt||(t.lastText?snippet(t.lastText,60):""),title=given||prompted||(cwd?basename(cwd):"")||displayName,usage=t.usage||{},model=usage.model||meta.model||void 0,agentIntroduced=!!(metaParent||Number(sm?.nesting_depth)>0||Number(conv?.nestingDepth)>0||conv?.isInternal||t.subHead),isSubagent=!meta.startedByPersona&&agentIntroduced;rows.push({session_id:sessionId,title,...prompted?{title_source:"prompt"}:{},cwd,launcher:launcherName,agent_label:displayName,space_id:cwd,space_name:cwd?basename(cwd):"",...(updatedMs>0?{updated_at:new Date(updatedMs).toISOString()}:{}),rev:Math.max(1,t.toSeq||Number(traj?.stepCount)||1),status,...t.lastText?{last_text:t.lastText}:{},...model?{model}:{},...meta.startedByPersona?{started_by_persona:!0}:{},...agentIntroduced?{agent_introduced:!0}:{},...isSubagent?{is_subagent:!0,...parentId?{parent_session_id:prefix+parentId}:{}}:{},...usage.contextTokens>0?{context_tokens:usage.contextTokens}:{},...usage.contextWindow>0?{context_window:usage.contextWindow}:{},...usage.outputTokens>0?{output_tokens:usage.outputTokens}:{},...status!=="working"&&t.turnError?t.turnError:{}})}return rows.some(row=>activeStatus(row.status))||waitingAsks.size?ensureWorkingPoll():stopWorkingPoll(),rows},
// Uncapped history over the Desktop companion's whole catalog. The live
// list asks the Desktop hub for at most 200 conversations with includeArchived:false and then rt.recent trims to
// 14 days / 80; listHistory instead enumerates every brain/<uuid> directory on disk (the uncapped catalog),
// best-effort enriches titles/timestamps/archived flags from the hub with includeArchived:true, keeps archived
// rows marked archived:true, preserves real mtimes/hub times (never now()), merges Persona-created sessions not
// yet on disk, and pages through rt.history. A brain scan failure answers complete:false.
async listHistory(params){const rowsById=new Map();let complete=!0;let brainIds=[];try{brainIds=scanBrainIds(join(base,"brain"))}catch(err){log?.(`persona: desktop history brain scan: ${err.message}`);complete=!1}const hubById=new Map(),excludedIds=new Set(),isDeletedOrProbe=c=>c?.deleted===!0||c?.state?.deleted===!0||Array.isArray(c?.metadata?.tags)&&c.metadata.tags.includes(PROBE_TAG);try{const hub=await getHub(!1);if(hub&&convFn){const convs=await listAllConversations(hub,{includeArchived:!0,pages:10});const trajs=await loadTrajs(hub).catch(()=>({})),trajsByLow=new Map();for(const[k,v]of Object.entries(trajs||{}))trajsByLow.set(k.toLowerCase(),v);for(const conv of convs||[]){const id=conv?.id;if(typeof id==="string"&&uuid.test(id)){const low=id.toLowerCase();if(isDeletedOrProbe(conv))excludedIds.add(low);else id!==low?setBounded(convIds,low,id,256):convIds.delete(low),hubById.set(low,{id,conv,traj:trajs?.[id]??trajsByLow.get(low)})}}}}catch(err){log?.(`persona: desktop history hub enrichment: ${err.message}`)}const idByLow=new Map();for(const id of brainIds){const low=id.toLowerCase();!excludedIds.has(low)&&!idByLow.has(low)&&idByLow.set(low,id)}for(const[low]of hubById)!excludedIds.has(low)&&!idByLow.has(low)&&idByLow.set(low,low);const metaByLow=new Map();for(const[k,v]of sessionMeta)metaByLow.set(k.toLowerCase(),v);for(const[low,rawId]of idByLow){const{conv,traj}=hubById.get(low)||{};const meta=sessionMeta.get(rawId)||metaByLow.get(low)||{};const ms=desktopDiskMs(base,rawId,[conv?.state?.updateTime,traj?.lastModifiedTime,traj?.createdTime,conv?.metadata?.createTime,meta.createdAt?new Date(meta.createdAt).toISOString():void 0]);const archived=conv?conv.annotations?.archived===!0:archivedIds.has(low);conv&&!archived&&archivedIds.delete(low);const rawCwd=meta.cwd||workspacePathOf({WorkspaceURIs:traj?.workspaces?.map(w=>w.workspaceFolderAbsoluteUri)})||"";const cwd=rawCwd||home||"";const given=trim(conv?.annotations?.title)||trim(meta.title)||trim(conv?.state?.summary)||trim(traj?.summary);const title=given||(cwd?basename(cwd):"")||displayName;const sessionId=prefix+low;rowsById.set(low,{session_id:sessionId,title,cwd,launcher:launcherName,agent_label:displayName,space_id:cwd,space_name:cwd?basename(cwd):"",status:"offline",...(ms>0?{updated_at:new Date(ms).toISOString()}:{}),rev:Math.max(1,Number(traj?.stepCount)||0)||Math.round(ms)||1,...(archived?{archived:!0}:{}),...(meta.startedByPersona?{started_by_persona:!0}:{}),_ms:ms})}for(const[rawId,info]of recentlyCreated){const low=rawId.toLowerCase();if(rowsById.has(low)||excludedIds.has(low))continue;const meta=sessionMeta.get(rawId)||metaByLow.get(low)||{},cwd=meta.cwd||home||"",sessionId=prefix+low,ms=historyMs(info.createdAt?new Date(info.createdAt).toISOString():void 0);rowsById.set(low,{session_id:sessionId,title:info.title||displayName,cwd,launcher:launcherName,agent_label:displayName,space_id:cwd,space_name:cwd?basename(cwd):"",status:info.working?"working":"offline",...(ms>0?{updated_at:new Date(ms).toISOString()}:{}),rev:1,...(archivedIds.has(low)?{archived:!0}:{}),started_by_persona:!0,_ms:ms})}const rows=[...rowsById.values()].map(({_ms,...row})=>row);return rt.history(rows,params,{complete})},async items(params){const rawId=raw(params.session_id),brainDir=join(base,"brain",rawId),version=transcriptVersion(brainDir,!0),msgVer=sentMsgVersionOf(rawId),{items,toSeq,history}=await readMappedTranscriptAsync(params.session_id,!1);seedWatchedCursor(params.session_id,toSeq,history,version,msgVer);const out=page(items,params,{toSeq,history});return out.items.length&&(out.items=await hydrateExternalSizesAsync(out.items)),out},async cursor(sessionId){const rawId=raw(sessionId),brainDir=join(base,"brain",rawId),version=transcriptVersion(brainDir,!0),msgVer=sentMsgVersionOf(rawId),{steps,branch,revision,compact}=await readTranscriptAsync(brainDir,!0),toSeq=stepsMaxSeq(steps),history=transcriptHistory(sessionId,branch,revision,compact);return seedWatchedCursor(sessionId,toSeq,history,version,msgVer),{to_seq:toSeq,history}},async item(params){const rawId=raw(params.session_id),brainDir=join(base,"brain",rawId),{steps,branch,revision,compact}=await readTranscriptAsync(brainDir,!0),history=transcriptHistory(params.session_id,branch,revision,compact),msgVer=sentMsgVersionOf(rawId),lightCacheKey=`${brainDir}|0|${history}|m${msgVer}`,hit=lookupCachedItem(lightCacheKey,steps,params.item_id,steps.length,!1),found=hit||(await stepsToItemsAsync(steps,{brainDir,full:!0,clientMsgIdFor:clientMsgIdFor(rawId),clientMsgKey:String(msgVer),targetItemId:params.item_id})).items.find(it=>it.id===params.item_id);if(!found)throw new RpcError("Unknown desktop transcript item","not_found");return found},watchChanged(id,on,options){clearWatched(id);if(!on)return;rt.sessionsChanged(0);if(options?.transcript)return;let rawId;try{rawId=raw(id)}catch{return}const brainDir=join(base,"brain",rawId);protectBrainDir(brainDir,!0);const entry={rawId,brainDir,stopped:!1,running:!1,delay:pollMs,previous:null,lastVersionKey:"",timer:void 0,tick:void 0},scheduleNext=()=>{entry.stopped||stopped||watched.get(id)!==entry||(entry.timer=setTimeout(entry.tick,entry.delay),entry.timer.unref?.())};entry.tick=async()=>{if(entry.stopped||stopped||watched.get(id)!==entry||entry.running)return;entry.running=!0;let changed=!1;try{const currentBrainDir=join(base,"brain",rawId);if(currentBrainDir!==entry.brainDir){protectBrainDir(entry.brainDir,!1);entry.brainDir=currentBrainDir;protectBrainDir(entry.brainDir,!0);entry.lastVersionKey=""}const msgVer=sentMsgVersionOf(rawId),version=transcriptVersion(entry.brainDir,!0),vKey=watchVersionKey(entry.brainDir,rawId,version,msgVer);if(entry.previous&&vKey&&vKey===entry.lastVersionKey){entry.delay=Math.min(idlePollCapMs,entry.delay*2);return}if(!entry.previous){const{steps,branch,revision,compact}=await readTranscriptAsync(entry.brainDir,!0);if(entry.stopped||stopped||watched.get(id)!==entry)return;entry.previous={toSeq:stepsMaxSeq(steps),history:transcriptHistory(id,branch,revision,compact)};entry.lastVersionKey=vKey;return}const current=await readMappedTranscriptAsync(id,!1);if(entry.stopped||stopped||watched.get(id)!==entry)return;if(current.history!==entry.previous.history||current.toSeq!==entry.previous.toSeq){const fromSeq=current.history===entry.previous.history?entry.previous.toSeq:0,delta=await hydrateExternalSizesAsync(current.items.filter(it=>it.seq>fromSeq));if(entry.stopped||stopped||watched.get(id)!==entry)return;rt.append(id,{...current,fromSeq,items:delta});entry.previous={toSeq:current.toSeq,history:current.history};rt.sessionsChanged();changed=!0}const afterKey=watchVersionKey(entry.brainDir,rawId,transcriptVersion(entry.brainDir,!0),sentMsgVersionOf(rawId));entry.lastVersionKey=afterKey&&afterKey===vKey?vKey:"";entry.delay=changed?pollMs:Math.min(idlePollCapMs,entry.delay*2)}catch{entry.delay=Math.min(idlePollCapMs,entry.delay*2)}finally{entry.running=!1;scheduleNext()}};watched.set(id,entry);scheduleNext()},async models(params={}){if(!await getHub(!1))throw new Error("Antigravity Desktop is offline");if(!params?.refresh&&catalogLoaded&&catalog.length&&Date.now()-catalogAt<3e5)return{agent:agentId,models:catalog};return catalogFlight||=withHub(async hub=>({agent:agentId,models:await discoverDesktopCatalog(hub,{refresh:!!params?.refresh})})).finally(()=>{catalogFlight=void 0})},async start(params){params??={};const media=imageItems(params.images),cwd=trim(params.cwd),rawPrompt=trim(params.prompt),explicitTitle=trim(params.title),initialText=buildStartPrompt({cwd,context:params.context,text:rawPrompt,home,hasMedia:media.length}),items=[...initialText?[{text:initialText}]:[],...media];return withHub(async hub=>{if(!convFn)throw new RpcError("Antigravity Desktop ConversationService is unavailable","unsupported");if(!catalogLoaded&&(params.effort||typeof params.model=="string"&&/\s/.test(params.model)||!params.model&&!explicitDefault))try{await discoverDesktopCatalog(hub)}catch(err){if(RETRY_CODES.has(err?.code))throw err}const resolvedModel=resolveModel(params.model,params.effort,catalog,explicitDefault||readConfiguredModel()),res=await callConv(hub,"CreateConversation",{...resolvedModel?{model:resolvedModel}:{},tags:["persona"],...explicitTitle?{title:explicitTitle}:{},...items.length?{prompt:items}:{}}),conv=res?.conversation??res,hubId=conv?.id;if(typeof hubId!="string"||!uuid.test(hubId))throw new Error("Antigravity CreateConversation returned no conversation ID");const rawId=hubId.toLowerCase(),now=Date.now(),nowIso=conv?.metadata?.createTime||conv?.state?.updateTime||new Date(now).toISOString(),title=trim(conv?.annotations?.title)||explicitTitle||(rawPrompt?snippet(rawPrompt,60):"")||(cwd?basename(cwd):"")||displayName;return hubId!==rawId?setBounded(convIds,rawId,hubId,256):convIds.delete(rawId),archivedIds.delete(rawId),convExcludeCache.delete(hubId),convExcludeCache.delete(rawId),rememberMeta(rawId,{cwd,model:resolvedModel||void 0,title:explicitTitle||void 0,createdAt:now,startedByPersona:!0,createdViaConv:!0}),resolvedModel&&rememberModel(resolvedModel),items.length&&params.client_msg_id&&recordClientMsgId(rawId,1,rawPrompt,params.client_msg_id),recentlyCreated.set(rawId,{createdAt:now,title,working:!!items.length}),items.length&&ensureWorkingPoll(),{session:{session_id:prefix+rawId,title,cwd,status:items.length?"working":"idle",updated_at:nowIso,rev:1,...resolvedModel?{model:resolvedModel}:{},launcher:launcherName,agent_label:displayName,started_by_persona:!0,space_id:cwd,space_name:basename(cwd)}}})},async send(params){params??={};const cascadeId=raw(params.session_id),media=imageItems(params.images);if(!media.length&&!trim(params.text))throw new RpcError("Desktop prompts need text or images","unsupported");const ctx=trim(params.context),text=[ctx?wrapContext("snapshot.txt",ctx):"",params.text].filter(Boolean).join(`

`),fields={items:[...text?[{text}]:[],...media],...params.client_msg_id?{clientMessageId:params.client_msg_id}:{}};await withHub(async hub=>{const trajs=await loadTrajs(hub),lowId=cascadeId.toLowerCase(),trajEntry=Object.hasOwn(trajs,cascadeId)?[cascadeId,trajs[cascadeId]]:Object.entries(trajs).find(([k])=>k.toLowerCase()===lowId),hubCascadeId=trajEntry?.[0]||convIdFor(lowId),summary=trajEntry?.[1],meta=sessionMeta.get(lowId)||sessionMeta.get(cascadeId),explicitModel=trim(params.model),explicitEffort=trim(params.effort);if(!catalogLoaded&&(explicitEffort||/\s/.test(explicitModel)))try{await discoverDesktopCatalog(hub)}catch(err){if(RETRY_CODES.has(err?.code))throw err}let empty=!summary,tooLarge=!1,appliedModel="",appliedConfig;const index=Number(summary?.lastUserInputStepIndex??0);if(summary&&Number.isSafeInteger(index)){if(index>=0)try{const previous=(await call(hub,"GetCascadeTrajectorySteps",{cascadeId:hubCascadeId,stepOffset:index,trajectoryVerbosity:PROD_UI_VERBOSITY})).steps?.[0]?.userInput;empty=!previous;if(previous?.userConfig?.plannerConfig){fields.cascadeConfig=previous.userConfig;previous.userAgentSpec&&(fields.customAgentSpec=previous.userAgentSpec);rememberMeta(lowId,{lastUserConfig:previous.userConfig,lastCustomAgentSpec:previous.userAgentSpec||void 0})}}catch(err){if(isTooLargeError(err))tooLarge=!0;else if(!meta?.createdViaConv&&(!convFn||RETRY_CODES.has(err?.code)))throw err}else empty=!0}if(!fields.cascadeConfig&&meta?.lastUserConfig?.plannerConfig){fields.cascadeConfig=meta.lastUserConfig;meta.lastCustomAgentSpec&&(fields.customAgentSpec=meta.lastCustomAgentSpec)}if(fields.cascadeConfig&&(explicitModel||explicitEffort)){const baseModel=explicitModel||fields.cascadeConfig.plannerConfig?.requestedModel?.model||meta?.model||(await readListedTranscript(lowId,!0)).usage?.model||"",resolvedModel=resolveModel(baseModel,explicitEffort,catalog,explicitDefault||readConfiguredModel());resolvedModel&&(fields.cascadeConfig={...fields.cascadeConfig,plannerConfig:{...fields.cascadeConfig.plannerConfig,requestedModel:{...fields.cascadeConfig.plannerConfig?.requestedModel,model:resolvedModel}}},appliedModel=resolvedModel,appliedConfig=fields.cascadeConfig)}if(!fields.cascadeConfig&&(meta?.createdViaConv||empty||tooLarge)){const transcriptModel=!explicitModel&&!meta?.model?(await readListedTranscript(lowId,!0)).usage?.model:"",resolvedModel=resolveModel(explicitModel||meta?.model||transcriptModel,explicitEffort,catalog,explicitDefault||readConfiguredModel());resolvedModel&&(fields.cascadeConfig={plannerConfig:{requestedModel:{model:resolvedModel}}},appliedModel=resolvedModel,appliedConfig=fields.cascadeConfig)}if(!summary)await confirmExists(hub,lowId);else if(!fields.cascadeConfig&&!meta?.createdViaConv){if(!convFn)throw new Error("Send a message in Antigravity Desktop to initialize the session configuration");await confirmExists(hub,lowId)}if(params.client_msg_id){const{steps}=await readTranscriptAsync(join(base,"brain",lowId),!1);recordClientMsgId(lowId,explicitInputCount(steps)+1,params.text,params.client_msg_id)}await call(hub,"SendUserCascadeMessage",{cascadeId:hubCascadeId,...fields}),appliedModel&&(rememberModel(appliedModel),rememberMeta(lowId,{model:appliedModel,lastUserConfig:appliedConfig}))}),ensureWorkingPoll(),rt.sessionsChanged()},async interrupt(params){const cascadeId=raw(params.session_id),lowId=cascadeId.toLowerCase();let settled=!1;return await withHub(async hub=>{const trajs=await loadTrajs(hub),trajKey=Object.hasOwn(trajs,cascadeId)?cascadeId:Object.keys(trajs).find(k=>k.toLowerCase()===lowId),hubCascadeId=trajKey||convIdFor(lowId);if(trajKey||await confirmExists(hub,lowId),await call(hub,"CancelCascadeInvocation",{cascadeId:hubCascadeId}),convFn&&interruptTimeoutMs>0){const deadline=Date.now()+interruptTimeoutMs;for(;;){try{const res=await convFn(hub,"GetConversation",{conversationId:convIdFor(lowId)}),state=(res?.conversation??res)?.state?.runState;if(state==="RUN_STATE_IDLE"){settled=!0;break}if(!state)break}catch{break}if(Date.now()>=deadline)break;await delay(Math.min(interruptPollMs,Math.max(1,deadline-Date.now())))}}}),rt.sessionsChanged(),settled?{ok:!0,settled:!0}:{ok:!0}},async rename(params){const rawId=raw(params.session_id),low=rawId.toLowerCase(),title=trim(params?.title);if(!title)return{ok:!0};await updateConversation(rawId,{title}),rememberMeta(low,{title});const recent=recentlyCreated.get(low)||recentlyCreated.get(rawId);recent&&(recent.title=title),rt.sessionsChanged()},async archive(params){const rawId=raw(params.session_id),low=rawId.toLowerCase();await updateConversation(rawId,{archived:!0});for(const k of[...recentlyCreated.keys()])k.toLowerCase()===low&&recentlyCreated.delete(k);verifiedActive.delete(low),archivedIds.add(low),clearWaiting(rawId);for(const k of[...waitingAsks.keys()])k.toLowerCase()===low&&clearWaiting(k);rt.sessionsChanged()},async unarchive(params){const rawId=raw(params.session_id),low=rawId.toLowerCase();await updateConversation(rawId,{archived:!1}),archivedIds.delete(low),convExcludeCache.delete(rawId),convExcludeCache.delete(low),rt.sessionsChanged()},
async verifySession(params) {
  const input = trim(params?.session_id || params?.raw_id);
  const stripped = input.startsWith(prefix) ? input.slice(prefix.length) : input;
  if (!uuid.test(stripped)) return { active: false };
  const rawId = stripped.toLowerCase();
  const sessionId = prefix + rawId;
  if (!convFn && archivedIds.has(rawId)) return { active: false };
  const isExcludedConv = c => c?.annotations?.archived === true || c?.deleted === true || c?.state?.deleted === true ||
    (Array.isArray(c?.metadata?.tags) && c.metadata.tags.includes(PROBE_TAG));
  return await withHub(async hub => {
    if (convFn) {
      let res;
      try {
        res = await convFn(hub, "GetConversation", { conversationId: convIdFor(rawId) });
      } catch (err) {
        if (RETRY_CODES.has(err?.code)) throw err;
        verifiedActive.delete(rawId);
        return { active: false };
      }
      const conv = res?.conversation ?? res;
      if (!conv || typeof conv !== "object" || isExcludedConv(conv)) {
        verifiedActive.delete(rawId);
        if (isExcludedConv(conv)) archivedIds.add(rawId);
        await rt.listNow().catch(() => {});
        return { active: false };
      }
      archivedIds.delete(rawId);
      convExcludeCache.delete(rawId);
      if (conv.id && conv.id.toLowerCase() === rawId && conv.id !== rawId) setBounded(convIds, rawId, conv.id, 256);
      setBounded(verifiedActive, rawId, { at: Date.now(), conv: { ...conv, id: conv.id || rawId } }, 64);
      await rt.listNow();
      return { active: true, session_id: sessionId };
    }
    const trajs = await summaries(hub);
    const key = Object.keys(trajs).find(k => k.toLowerCase() === rawId);
    if (!key) {
      verifiedActive.delete(rawId);
      return { active: false };
    }
    await rt.listNow();
    return { active: true, session_id: sessionId };
  }, { allowOffline: true }) ?? { active: false };
},
async resolveCall(params) {
  const kind = trim(params?.kind);
  const toolName = trim(params?.tool_name);
  const wantHash = trim(params?.args_sha256).toLowerCase();
  if (!toolName || (kind !== "mcp" && kind !== "cli")) return { session_id: "", matches: 0 };
  const isExcludedConv = c => c?.annotations?.archived === true || c?.deleted === true || c?.state?.deleted === true ||
    (Array.isArray(c?.metadata?.tags) && c.metadata.tags.includes(PROBE_TAG));
  return await withHub(async hub => {
    const trajs = await loadTrajs(hub);
    const trajByLow = new Map(), trajKeyByLow = new Map();
    for (const [k, v] of Object.entries(trajs)) {
      const low = k.toLowerCase();
      if (uuid.test(k) && !trajByLow.has(low)) {
        trajByLow.set(low, v);
        trajKeyByLow.set(low, k);
      }
    }
    const candidates = new Map();
    const excluded = new Set(archivedIds);
    if (convFn) {
      try {
        const convs = await listAllConversations(hub, { pages: 1 });
        for (const conv of convs) {
          const id = trim(conv?.id).toLowerCase();
          if (!uuid.test(id)) continue;
          if (isExcludedConv(conv)) {
            excluded.add(id);
            if (conv.id !== id) setBounded(convIds, id, conv.id, 256);
            continue;
          }
          archivedIds.delete(id);
          excluded.delete(id);
          conv.id !== id ? setBounded(convIds, id, conv.id, 256) : convIds.delete(id);
          const traj = trajs[conv.id] ?? trajByLow.get(id);
          const rawId = Object.hasOwn(trajs, conv.id) ? conv.id : (trajKeyByLow.get(id) || conv.id);
          if (isRunningStatus(conv?.state?.runState, traj?.status)) {
            candidates.set(id, { rawId, traj, conv });
          }
        }
      } catch (err) {
        if (RETRY_CODES.has(err?.code)) throw err;
      }
    }
    for (const [key, traj] of Object.entries(trajs)) {
      const id = key.toLowerCase();
      if (!uuid.test(id) || excluded.has(id) || candidates.has(id)) continue;
      if (isRunningStatus(undefined, traj?.status)) {
        candidates.set(id, { rawId: key, traj, conv: null });
      }
    }
    if (candidates.size === 0) return { session_id: "", matches: 0 };
    const matched = [];
    await Promise.all([...candidates.entries()].map(async ([id, entry]) => {
      const totalSteps = Math.max(Number(entry.traj?.stepCount) || 0, 0);
      const stepOffset = Math.max(0, totalSteps - 16);
      try {
        const res = await call(hub, "GetCascadeTrajectorySteps", {
          cascadeId: entry.rawId,
          stepOffset,
          trajectoryVerbosity: PROD_UI_VERBOSITY,
        }, 3e3);
        const steps = Array.isArray(res?.steps) ? res.steps : [];
        if (steps.some(step => stepMatchesCall(step, kind, toolName, wantHash))) {
          matched.push({ id, entry });
        }
      } catch {}
    }));
    if (matched.length !== 1) return { session_id: "", matches: matched.length };
    const winner = matched[0];
    if (winner.entry.conv) {
      setBounded(verifiedActive, winner.id, { at: Date.now(), conv: winner.entry.conv }, 64);
    }
    await rt.listNow();
    return { session_id: prefix + winner.id, matches: 1 };
  }, { allowOffline: true }) ?? { session_id: "", matches: 0 };
}},{runtime:runtimeId,agent:agentId,name:displayName,launcher:launcherName,...instance?{instance}:{},...initialLauncher.model?{launcherModel:initialLauncher.model}:{},launchers:[initialLauncher],socketPath,log,onHub(connected){connected&&!stopped&&rt.sessionsChanged(0)},...refreshMs!==void 0?{refreshMs}:{}});const baseStop=rt.stop.bind(rt);return rt.stop=()=>{stopped=!0,lastReportedHostPid=0,verifiedActive.clear(),convIds.clear(),stopWorkingPoll();clearAllWaiting();summaryStore.close();desktopErrors.clear();listedTranscriptCache.clear();convExcludeCache.clear();for(const id of[...watched.keys()])clearWatched(id);return baseStop()},rt}export{findHub,conversationRpc,createDesktopRuntime,extractModelEntries,resolveModel,rpc};
