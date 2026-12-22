import { desktopErrorReader, desktopInputTail } from "./desktop-errors.js"
import{createHash,randomBytes}from"node:crypto";import{constants,existsSync,readFileSync,statSync}from"node:fs";import{open,readdir}from"node:fs/promises";import{createConnection}from"node:net";import{request}from"node:http";import{homedir}from"node:os";import{basename,join,resolve}from"node:path";import{pathToFileURL}from"node:url";import{setTimeout as delay}from"node:timers/promises";import{createRuntime,interactionId,page,RpcError,snippet,summaryOf}from"../../runtime-sdk/index.js";import{cleanUserText,completedReply,hydrateExternalSizesAsync,lookupCachedItem,mapElicitationAnswer,mapPermissionToolCall,protectBrainDir,readTranscriptAsync,stepsMaxSeq,stepsToItemsAsync,transcriptVersion,verifiedTranscriptVersion,workspacePathOf}from"./map.js";import{EFFORT_SUFFIX,mapModels}from"./models.js";import{desktopDiskMs,historyMs,scanBrainIds}from"./history.js";import{createSummaryStateStore,summaryStamp,isAgentIntroducedHead,resolveEffectiveContextWindow}from"./summary-db.js";const prefix="desktop-agy-",uuid=/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i,RUNTIME_ID_RE=/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/,LAUNCHER_RE=/^[A-Za-z_][A-Za-z0-9_-]{0,127}$/,ENUM_MODEL_RE=/^MODEL_[A-Z0-9_]+$/,EFFORTS=["low","medium","high","xhigh","max"],AUTO_ALIASES=[{id:"pro",name:"Antigravity Pro (Auto)"},{id:"flash",name:"Antigravity Flash (Auto)"},{id:"flash_lite",name:"Antigravity Flash Lite (Auto)"}],RETRY_CODES=new Set(["ECONNREFUSED","ECONNRESET","EPIPE"]),SKIP_HUB_ERR=new Set(["ENOENT","ELOOP","EISDIR","EACCES","EPERM","EOPNOTSUPP","ENXIO"]),label="Antigravity Desktop",PROBE_TAG="persona-probe",PROD_UI_VERBOSITY="CLIENT_TRAJECTORY_VERBOSITY_PROD_UI",MAX_LISTED_TRANSCRIPTS=256,EMPTY_LISTED={toSeq:0,lastText:"",usage:{},turnError:void 0,hints:{cwd:"",parentId:"",prompt:""},lastReplyDone:!1,waitingSteps:[],firstWaitingIndex:-1,maxStepIndex:-1,stepCount:0,subHead:!1},isTooLargeError=err=>/too large|message larger than max/i.test(err?.message||""),trim=v=>typeof v=="string"?v.trim():"",validModelId=v=>{const id=trim(v);return!id||id[0]==="<"&&id.endsWith(">")||ENUM_MODEL_RE.test(id)?"":id},setBounded=(map,key,value,limit)=>{for(map.delete(key),map.set(key,value);map.size>limit;)map.delete(map.keys().next().value)};async function findHub(dir,signal){const def=join(homedir(),".gemini","antigravity"),dirs=dir===undefined?[def,join(homedir(),".gemini","antigravity-ide")]:[dir];let live,mtime=-1;for(const base of dirs){signal?.throwIfAborted();const folder=join(base,"daemon");let files;try{files=await readdir(folder)}catch(error){if(error.code==="ENOENT")continue;throw error}for(const file of files.filter(name=>/^hub_\d+\.json$/.test(name))){signal?.throwIfAborted();const handle=await open(join(folder,file),constants.O_RDONLY|(constants.O_NOFOLLOW||0)|(constants.O_NONBLOCK||0)).catch(error=>{if(!SKIP_HUB_ERR.has(error?.code))throw error});if(!handle)continue;let d,stat;try{stat=await handle.stat();if(!stat.isFile()||typeof process.getuid==="function"&&(stat.uid!==process.getuid()||stat.mode&63)||stat.size>16384)continue;d=JSON.parse(await handle.readFile("utf8"))}catch{continue}finally{await handle.close()}if(!d||typeof d!=="object"||Array.isArray(d)||!Number.isSafeInteger(d.pid)||d.pid<=0||!Number.isInteger(d.httpPort)||d.httpPort<1||d.httpPort>65535||file!==`hub_${d.httpPort}.json`||typeof d.csrfToken!=="string"||!d.csrfToken)continue;try{process.kill(d.pid,0)}catch(error){if(error.code==="ESRCH")continue;if(error.code!=="EPERM")throw error}const alive=await new Promise(resolve=>{const socket=createConnection({host:"127.0.0.1",port:d.httpPort,signal}),done=ok=>{socket.destroy(),resolve(ok)};socket.setTimeout(300),socket.once("connect",()=>done(!0)),socket.once("error",()=>done(!1)),socket.once("timeout",()=>done(!1))});if(alive&&(!live||stat.mtimeMs>mtime||stat.mtimeMs===mtime&&d.httpPort>live.httpPort))live={...d,dir:base},mtime=stat.mtimeMs}}return live}function imageItems(images){return Array.isArray(images)?images.map(image=>{const mimeType=trim(image.mime||image.mimeType||image.mime_type||image.media_type)||"image/png";return{media:{mimeType,...image.data?{inlineData:image.data}:{uri:pathToFileURL(resolve(image.path)).href}}}}):[]}function postJson(hub,path,headers,body,method,timeoutMs=15e3,signal=AbortSignal.timeout(timeoutMs)){return new Promise((resolve,reject)=>{let settled=!1;const done=(fn,v)=>{settled||(settled=!0,fn(v))},req=request({hostname:"127.0.0.1",port:hub.httpPort,method:"POST",agent:!1,path,headers:{"content-type":"application/json",...headers},signal},res=>{const chunks=[];let bytes=0;res.on("error",err=>done(reject,err)),res.on("data",chunk=>{if(settled)return;if(bytes+=chunk.length,bytes>16777216){const err=new Error("Desktop RPC response is too large");done(reject,err),req.destroy(err);return}chunks.push(chunk)}),res.on("end",()=>{if(settled)return;if(!res.complete)return done(reject,new Error(`Antigravity ${method} response truncated`));const text=Buffer.concat(chunks).toString("utf8");if(res.statusCode!==200){let detail="",connectCode="";try{const p=JSON.parse(text),msg=trim(p?.message);msg&&(detail=`: ${msg.slice(0,200)}`);connectCode=trim(p?.code).toLowerCase()}catch{}const err=new Error(`Antigravity ${method} returned HTTP ${res.statusCode}${detail}`);err.httpStatus=res.statusCode;if(connectCode)err.connectCode=connectCode;return done(reject,err)}try{const parsed=text.trim()?JSON.parse(text):{};if(parsed===null||typeof parsed!="object")return done(reject,new Error(`Antigravity ${method} returned non-object JSON`));done(resolve,parsed)}catch(err){done(reject,err)}}),res.on("close",()=>{settled||res.complete||done(reject,new Error(`Antigravity ${method} response truncated`))})});req.on("error",err=>done(reject,err)),req.end(JSON.stringify(body??{}))})}const rpc=(hub,method,body,timeoutMs=15e3,signal)=>postJson(hub,"/exa.language_server_pb.LanguageServerService/"+method,{"x-codeium-csrf-token":hub.csrfToken},body,method,timeoutMs,signal),conversationRpc=(hub,method,body,timeoutMs=25e3,signal)=>postJson(hub,"/product.v1.ConversationService/"+method,{"connect-protocol-version":"1","x-antigravity-csrf-token":hub.csrfToken},body,method,timeoutMs,signal);function extractModelEntries(res){const entries=[];let defaultId="";const rawModels=Array.isArray(res)?res:Array.isArray(res?.models)?res.models:[];for(const item of rawModels){const id=validModelId(item?.id??item?.modelId??item?.model);id&&(entries.push({id,name:trim(item?.displayName)||trim(item?.label)||trim(item?.name)||id}),!defaultId&&(item?.default===!0||item?.isDefault===!0)&&(defaultId=id))}if(!entries.length&&Array.isArray(res?.clientModelConfigs)){const preferred=validModelId(res?.defaultOverrideModelConfig?.modelOrAlias?.alias??res?.defaultOverrideModelConfig?.modelOrAlias?.model);for(const cfg of res.clientModelConfigs){const id=validModelId(cfg?.id??cfg?.modelId??cfg?.modelOrAlias?.alias??cfg?.modelOrAlias?.model);id&&(entries.push({id,name:trim(cfg?.label)||trim(cfg?.name)||id}),!defaultId&&(cfg?.default===!0||cfg?.isDefault===!0||preferred&&id===preferred)&&(defaultId=id))}}return defaultId||(defaultId=validModelId(res?.defaultModel)),{entries,defaultId}}function resolveModel(requestedModel,requestedEffort,catalog,fallbackDefault=""){catalog=Array.isArray(catalog)?catalog:[];const raw=trim(requestedModel),effort=trim(requestedEffort).toLowerCase(),ids=new Set(catalog.map(m=>m.id));let resolved=raw?catalog.find(m=>m.id===raw||m.name.toLowerCase()===raw.toLowerCase())?.id||raw:fallbackDefault||catalog.find(m=>m.default)?.id||"";if(resolved&&EFFORTS.includes(effort)){const[base,existing]=resolved.split(EFFORT_SUFFIX),candidate=`${existing?base:resolved}-${effort}`;(ids.has(candidate)||!ids.size&&existing)&&(resolved=candidate)}return resolved}const CONTEXT_ENV_RE=/^Content of persona-context:\/\/[^\s<>]+:\r?\n<persona-context(?:\s[^>]*)?>(?:(?!<\/persona-context>)[\s\S])*<\/persona-context>$/,CONTEXT_TAG_WRAP_RE=/^<persona-context(?:\s[^>]*)?>(?:(?!<\/persona-context>)[\s\S])*<\/persona-context>$/,wrapContext=(uri,body)=>{const t=body.trim();return CONTEXT_ENV_RE.test(t)?t:`Content of persona-context:///${uri}:
${CONTEXT_TAG_WRAP_RE.test(t)?t:`<persona-context>
${t}
</persona-context>`}`};function buildStartPrompt({cwd,context,text,home,hasMedia}){const clean=trim(text);if(!clean&&!hasMedia)return"";const parts=[];return cwd&&cwd!==home&&parts.push(wrapContext("workspace.txt",`Working directory: ${cwd}`)),trim(context)&&parts.push(wrapContext("snapshot.txt",context)),clean&&parts.push(clean),parts.join(`

`)}const normStatus=s=>trim(s?.status).toUpperCase(),waitingStep=step=>["CORTEX_STEP_STATUS_WAITING","WAITING","CORTEX_STEP_STATUS_WAITING_FOR_USER","WAITING_FOR_USER"].includes(normStatus(step)),isWaitingTrajStatus=ts=>ts==="CASCADE_RUN_STATUS_WAITING_FOR_USER"
const activeStatus = status => status === "working" || status === "blocked"

function questionCard(entries){try{if(typeof entries==="string")entries=JSON.parse(entries)}catch{return}if(!Array.isArray(entries))return;const fields=entries.filter(e=>trim(e?.question)).map((e,i)=>({key:String(i),otherKey:`${i}_other`,question:e.question,multi:e.isMultiSelect??e.is_multi_select??e.multiSelect??false,choices:Array.isArray(e.options)?e.options.flatMap(o=>{const label=trim(o?.text??o?.label??o);return label?[{id:o?.id??label,label}]:[]}):[]}));if(!fields.length)return;const questions=fields.map(({question,multi,choices})=>({question,multi_select:multi,options:choices.map(({label})=>({label}))}));
  return { card: { kind: "question", tool_name: "AskUserQuestion", questions, can_cancel: true }, fpPayload: fields,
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
  const fpPayload = { key: field, isReview, toolNameHint, command: command ?? "", cwd: run?.cwd ?? args.Cwd ?? step.cwd ?? "", path: path ?? "", resource: request?.resource ?? null, actionDescription: request?.actionDescription ?? "", args, plan: isReview ? (trim(args.Plan ?? args.plan ?? args.Content ?? step.plan ?? step.content) || step.notifyUser?.notificationContent || "") : "" }
  return { card, fpPayload, key: field, answer(reply) {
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

const lowOf=s=>s.toLowerCase(),isArr=Array.isArray,isRetry=e=>RETRY_CODES.has(e?.code),isoOf=ms=>new Date(ms).toISOString();
const isActiveWorkStatus=(c,t)=>c==="RUN_STATE_RUNNING"||c==="RUN_STATE_PENDING"||c==="RUN_STATE_QUEUED"||t==="CASCADE_RUN_STATUS_RUNNING"||t==="CASCADE_RUN_STATUS_BUSY"||t==="CASCADE_RUN_STATUS_PENDING"||t==="CASCADE_RUN_STATUS_QUEUED";
const isRunningStatus=(c,t)=>isActiveWorkStatus(c,t)||c==="RUN_STATE_CANCELLING"||t==="CASCADE_RUN_STATUS_CANCELING";
const TERMINAL_CONV=new Set(["RUN_STATE_IDLE","RUN_STATE_DONE","RUN_STATE_COMPLETED","RUN_STATE_STOPPED","RUN_STATE_CANCELLED","RUN_STATE_CANCELED","RUN_STATE_FAILED","RUN_STATE_ERROR"]);
const TERMINAL_TRAJ=new Set(["CASCADE_RUN_STATUS_IDLE","CASCADE_RUN_STATUS_DONE","CASCADE_RUN_STATUS_COMPLETED","CASCADE_RUN_STATUS_STOPPED","CASCADE_RUN_STATUS_CANCELLED","CASCADE_RUN_STATUS_CANCELED","CASCADE_RUN_STATUS_FAILED","CASCADE_RUN_STATUS_ERROR"]);
const TERMINAL_STEP=new Set(["CORTEX_STEP_STATUS_DONE","DONE","CORTEX_STEP_STATUS_COMPLETED","COMPLETED","CORTEX_STEP_STATUS_CANCELLED","CANCELLED","CORTEX_STEP_STATUS_CANCELED","CANCELED","CORTEX_STEP_STATUS_ERROR","ERROR","CORTEX_STEP_STATUS_FAILED","FAILED","CORTEX_STEP_STATUS_SKIPPED","SKIPPED"]);
const isUnsupportedConvErr=e=>e?.code==="unsupported"||e?.httpStatus===501||e?.connectCode==="unimplemented"||(e?.httpStatus===404&&!e?.connectCode);
const RUNNING_STEP_STATUSES = new Set(["CORTEX_STEP_STATUS_RUNNING", "RUNNING", "CORTEX_STEP_STATUS_IN_PROGRESS", "IN_PROGRESS", "CORTEX_STEP_STATUS_PENDING", "PENDING", "CORTEX_STEP_STATUS_QUEUED", "QUEUED"]);
function stepIsRunning(step) { return RUNNING_STEP_STATUSES.has(normStatus(step)); }
function canonicalJson(v) {
  if (v == null) return "null";
  if (Array.isArray(v)) return "[" + v.map(canonicalJson).join(",") + "]";
  if (typeof v === "object") return "{" + Object.keys(v).filter(k => v[k] !== undefined).sort().map(k => JSON.stringify(k) + ":" + canonicalJson(v[k])).join(",") + "}";
  return JSON.stringify(v);
}
const sha256CanonicalArgs = v => createHash("sha256").update(canonicalJson(v ?? {})).digest("hex");
function parseStepArgs(raw, jsonText) {
  if (typeof jsonText === "string" && jsonText.trim()) { try { return JSON.parse(jsonText); } catch { return; } }
  if (typeof raw === "string") { try { return JSON.parse(raw); } catch { return; } }
  return raw ?? {};
}
function matchesMcpToolName(name, serverName, toolName) {
  const n = trim(name), s = trim(serverName);
  if (!n || !toolName) return false;
  if (n === toolName || n === `default_api:${toolName}` || s && n === `${s}:${toolName}`) return true;
  const e = toolName.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`^(?:(?:mcp_)?persona(?:[-_]desktop)?(?:_[0-9a-f]{8,16})?[_:/]|mcp\\(persona(?:[-_]desktop)?/)${e}\\)?$`, "i").test(n);
}
function stepMatchesMcpCall(step, toolName, wantHash) {
  const calls = [], push = (tc, fb, srv) => tc && typeof tc === "object" && calls.push({ n: tc.name || fb, s: srv || tc.serverName, a: parseStepArgs(tc.args ?? tc.arguments, tc.argumentsJson) });
  const mt = step?.mcpTool;
  if (mt && typeof mt === "object") {
    if (mt.toolCall && typeof mt.toolCall === "object") push({ ...mt, ...mt.toolCall, name: mt.toolCall.name || mt.toolName, args: mt.toolCall.args ?? mt.args, argumentsJson: mt.toolCall.argumentsJson ?? mt.argumentsJson }, mt.toolName, mt.serverName);
    else if (mt.toolName || mt.name) push(mt, mt.toolName, mt.serverName);
  }
  push(step?.metadata?.toolCall);
  if (Array.isArray(step?.tool_calls)) for (const tc of step.tool_calls) push(tc);
  for (const c of calls) {
    let matched = false, args = c.a;
    const rn = trim(c.n);
    if (rn === "call_mcp_tool" || rn === "default_api:call_mcp_tool") {
      if (args && typeof args === "object" && !Array.isArray(args)) {
        const srv = trim(args.ServerName ?? args.serverName ?? args.server_name);
        if (trim(args.ToolName ?? args.toolName ?? args.tool_name) === toolName && (!srv || srv === "persona-desktop" || srv === "persona")) {
          matched = true; args = args.Arguments ?? args.arguments ?? {};
        }
      }
    } else matched = matchesMcpToolName(rn, c.s, toolName);
    if (matched && (!wantHash || args !== undefined && sha256CanonicalArgs(args) === wantHash)) return true;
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
function lastReplyCompleted(steps){const last=steps.findLast(s=>["USER_INPUT","PLANNER_RESPONSE","GENERIC","ERROR_MESSAGE"].includes(s?.type));return completedReply(last)}function waitingStepsOf(steps){const out=[];let firstWaitingIndex=-1,maxStepIndex=-1;for(let i=0;i<steps.length;i++){const step=steps[i],idx=typeof step?.step_index=="number"?step.step_index:i;idx>maxStepIndex&&(maxStepIndex=idx),waitingStep(step)&&(out.push({stepIndex:idx,step}),(firstWaitingIndex<0||idx<firstWaitingIndex)&&(firstWaitingIndex=idx))}return{waitingSteps:out,firstWaitingIndex,maxStepIndex}}function deriveStatus(convState,trajStatus,hasWaiting,lastReplyDone){return hasWaiting||isWaitingTrajStatus(trajStatus)?"blocked":isRunningStatus(convState,trajStatus)?"working":lastReplyDone?"done":"idle"}const explicitInputCount=steps=>steps.filter(s=>s?.type==="USER_INPUT"&&(!s.source||s.source==="USER_EXPLICIT")).length,isAbsPath=p=>!!p&&!/[\0\r\n]/.test(p)&&(p.startsWith("/")&&!p.startsWith("//")||/^[A-Za-z]:[\\/]/.test(p));function workspaceCwdFromContent(raw){let rest=trim(raw);const m=/<USER_REQUEST>\s*([\s\S]*?)\s*<\/USER_REQUEST>/.exec(rest);for(m&&(rest=trim(m[1]));rest.startsWith("Content of persona-context://");){const nl=rest.indexOf("\n");if(nl<0)break;const hdr=rest.slice(0,nl).replace(/\r$/,""),after=rest.slice(nl+1),oe=after.indexOf(">");if(oe<0||!/^<persona-context(?:\s[^>]*)?>/i.test(after.slice(0,oe+1)))break;const ci=after.indexOf("</persona-context>",oe+1);if(ci<0)break;const body=trim(after.slice(oe+1,ci));if(hdr==="Content of persona-context:///workspace.txt:"&&body.startsWith("Working directory:")){const d=trim(body.slice(18));if(isAbsPath(d))return d.length>1?d.replace(/\/+$/,""):d}rest=trim(after.slice(ci+18))}return""}function systemMessageMeta(raw){for(let s=String(raw||""),a;(a=s.indexOf("<SYSTEM_MESSAGE>"))>=0;){const after=s.slice(a+16),t=trim(after);if(t.startsWith("[Message]")){const b=t.indexOf("</SYSTEM_MESSAGE>"),body=trim(b>=0?t.slice(0,b):t),ci=body.indexOf(" content="),hdr=ci>=0?body.slice(0,ci):body.split("\n",1)[0],prompt=ci>=0?trim(body.slice(ci+9)):"";let parentId="";for(const tok of hdr.split(/\s+/))if(tok.startsWith("sender=")){const id=tok.slice(7).split("/",1)[0];uuid.test(id)&&(parentId=id.toLowerCase())}return{parentId,prompt}}s=after}return{}}

function promptLineTitle(text) {
  const line = text.split(/\r?\n/).map(trim).find(l => l && !/^Content of \S+:$/.test(l)) || ""
  return line ? snippet(line, 60) : ""
}

// Match only the opening assignment. Retain a short correlation key, never
// the instruction. A role greeting, context tag or repeated title is insufficient.
function reviewAssignment(text, raw) {
  // A clipped export can lose the closing tag. Only inspect the line directly
  // after a single raw opener. Never unwrap examples or clean the display text again.
  const open = "<USER_REQUEST>\n"
  if (text.startsWith(open)) {
    if (!raw.startsWith(open) || !raw.slice(-160).includes("NOTE: The output was truncated because it was too long.") ||
        !/<truncated \d+ bytes>/.test(raw) || raw.includes("</USER_REQUEST>") || raw.includes("<USER_REQUEST>", open.length)) return
    text = raw.slice(open.length, open.length + 320)
  }
  const line = text.slice(0, 320).split(/\r?\n/, 1)[0].replaceAll("*", "")
  if (/[?？]/.test(line)) return
  const target = /^FINAL (?:[A-Z]+ )?READ-ONLY SIGN-?OFF for `?(?:[\w.-]+\/)+([\w.-]+ [!#]\d+)\b/.exec(line)
  if (target) return { target: target[1] }
  const assignment = /^You are ([A-Z][\w-]*(?: [A-Z][\w-]*){1,2}) (.+)/.exec(line)
  if (!assignment) return
  const [, role, task] = assignment
  const model = /^\(`([a-z0-9.-]+)`\) doing an? /.exec(task)
  const pinned = model && model[1].endsWith("-" + role.toLowerCase().replaceAll(" ", "-"))
  const limited = /^performing an? .*\b(?:1|one)[- ]turn\b/i.test(task)
  const phase = /^performing (?:(?:an?|the) )?(?:(?:strict|focused) )?phase \d+\b/i.test(task)
  if (phase && /\b(?:review(?:er)?|audit|sign[- ]?off)\b/i.test(task)) return { role }
  const review = /\b(?:audit|diff-only (?:re-)?review|sign[- ]?off|cross-model independent (?:code (?:&|and) doc )?review)\b/i
  if ((pinned || limited) && review.test(task)) return { role }
}

function matchesReview(hint, title) {
  // i18n-ignore: incoming handoff headings
  if (!hint || !title || /[?？]|\bhand[\p{P}\s]*(?:off|over)\b|交接|接手|引き?継ぎ/iu.test(title)) return false
  if (hint.role) return title.startsWith(hint.role + " ")
  const signoff = /\bFinal Sign-?off: ([\w.-]+ [!#]\d+)\b/i.exec(title)
  return signoff?.[1] === hint.target
}

function transcriptHints(steps) {
  let cwd = "", parentId = "", prompt = "", sawUser = false, inputs = 0, assignment
  for (const step of steps) {
    if (step?.type === "USER_INPUT") {
      inputs++
      if (step.source && step.source !== "USER_EXPLICIT") continue
      cwd ||= workspaceCwdFromContent(step.content)
      const raw = String(step.content || "")
      const text = cleanUserText(raw)
      if (inputs === 1 && step.source === "USER_EXPLICIT" && step.step_index === 0) {
        assignment = reviewAssignment(text, raw)
      }
      const title = promptLineTitle(text)
      if (title && title.toLowerCase() !== "/compact") {
        sawUser = true
        prompt ||= title
      }
    } else if (!sawUser && (step?.type === "SYSTEM_MESSAGE" || step?.type === "CORTEX_STEP_TYPE_SYSTEM_MESSAGE") && (!parentId || !prompt)) {
      const m = systemMessageMeta(step.content)
      parentId ||= m.parentId || ""
      if (!prompt && m.prompt) prompt = promptLineTitle(cleanUserText(m.prompt))
    }
  }
  return { cwd, parentId, prompt, assignment: inputs === 1 ? assignment : undefined, followup: inputs > 1 }
}

function createDesktopRuntime({dir,home=homedir(),socketPath,instance,log,runtime:runtimeOption="antigravity-desktop",agent:agentOption="antigravity-desktop",name:nameOption=label,launcher:launcherOption="antigravity-desktop",defaultModel:defaultModelOption="",discover=findHub,call=rpc,conversationCall,discoverModels:discoverModelsFn,hubCacheMs=discover===findHub?5e3:0,pollMs=1e3,watchIdleMaxMs,workingPollMs=1500,interruptPollMs=200,interruptTimeoutMs=5e3,refreshMs}={}){const runtimeId=trim(runtimeOption)||"antigravity-desktop";if(!RUNTIME_ID_RE.test(runtimeId))throw new Error("Unsupported Antigravity desktop runtime id");const agentId=trim(agentOption)||runtimeId;if(!RUNTIME_ID_RE.test(agentId))throw new Error("Unsupported Antigravity desktop agent id");const launcherName=trim(launcherOption)||runtimeId;if(!LAUNCHER_RE.test(launcherName))throw new Error("Unsupported Antigravity desktop launcher name");const displayName=trim(nameOption)||label,explicitDefault=trim(defaultModelOption),convFn=typeof conversationCall=="function"?conversationCall:call===rpc?conversationRpc:void 0,idlePollCapMs=Math.max(pollMs,watchIdleMaxMs??Math.min(5e3,pollMs*5)),bootNonce=randomBytes(8).toString("hex"),watched=new Map,watchSubscribed=new Map,waitingAsks=new Map,waitingPending=new Map,askEvidence=new Map,sessionMeta=new Map,recentlyCreated=new Map,verifiedActive=new Map,convIds=new Map,archivedIds=new Set,closedSessions=new Map,closingSessions=new Map,closingDirty=new Set,activeArchiveGuarded=new Map,activeSessionOps=new Map,pendingUnarchive=new Map,lastObserved=new Map,lifecycleGen=new Map,closeArchGen=new Map,cancelGen=new Map,convExcludeCache=new Map,sentMsgIds=new Map,sentMsgVersions=new Map,observedModels=new Map,listedTranscriptCache=new Map,listSummaryCache=new WeakMap;let base=dir||join(homedir(),".gemini","antigravity"),helloDataDir="",profileGen=0,profileDiscovered=dir!==void 0,profileUnpublished=!1,summaryStore=createSummaryStateStore(join(base,"conversation_summaries.db")),cachedHub,cachedHubAt=0,lastReportedHostPid=0,catalog=[],catalogAt=0,catalogLoaded=!1,catalogFlight,workingPollTimer,stopped=!1,askAttempt=0,waitingSeq=0,closeSeq=0,rt;
function syncHostPid(hub) {
  const pid = Number.isSafeInteger(hub?.pid) && hub.pid > 1 ? hub.pid : 0;
  if (pid === lastReportedHostPid) return;
  lastReportedHostPid = pid;
  rt?.hostPids(pid > 0 ? [pid] : []);
}function raw(id){if(typeof id!="string"||!id.startsWith(prefix)||!uuid.test(id.slice(prefix.length)))throw new RpcError("Unknown Antigravity desktop session","not_found");return id.slice(prefix.length)}function readConfiguredModel(){const file=join(base,"settings.json");if(!existsSync(file))return"";try{return trim(JSON.parse(readFileSync(file,"utf8"))?.model)}catch{return""}}const sentMsgVersionOf=rawId=>sentMsgVersions.get(rawId)||0,bumpSentMsgVersion=rawId=>setBounded(sentMsgVersions,rawId,sentMsgVersionOf(rawId)+1,512),recordClientMsgId=(rawId,ordinal,text,clientMsgId)=>{clientMsgId&&(setBounded(sentMsgIds,`${rawId}:${ordinal}`,{text:cleanUserText(String(text||"")),clientMsgId},512),bumpSentMsgVersion(rawId))},clientMsgIdFor=rawId=>(_idx,text,ordinal)=>{const entry=sentMsgIds.get(`${rawId}:${ordinal}`);if(entry&&(!entry.text||entry.text===cleanUserText(String(text||""))))return entry.clientMsgId},rememberModel=id=>{const clean=validModelId(id);clean&&setBounded(observedModels,clean,{id:clean,name:clean},100)},rememberMeta=(rawId,patch)=>setBounded(sessionMeta,rawId,{...sessionMeta.get(rawId),...patch,updatedAt:Date.now()},500),transcriptHistory=(id,branch,revision,compact)=>[id,"no-tool-media","content-v4","swarm-hint","tool-slots",branch,revision,...compact?["compact"]:[]].join(":"),transcriptMtimeMs=rawId=>{try{return statSync(join(base,"brain",rawId,".system_generated","logs","transcript.jsonl")).mtimeMs}catch{return 0}};
const maxUpdatedMs=(...v)=>{let b=0;for(const x of v){const m=historyMs(x);if(m>b)b=m}return b},convMs=c=>maxUpdatedMs(c?.state?.updateTime,c?.metadata?.createTime)||null,trajMs=t=>maxUpdatedMs(t?.lastModifiedTime,t?.createdTime)||null,isValidStepCount=v=>v==null||(typeof v=="number"||typeof v=="string"&&v.trim()!=="")&&Number.isSafeInteger(Number(v))&&Number(v)>=0,parseStepCount=t=>t?.stepCount!=null&&isValidStepCount(t.stepCount)?Number(t.stepCount):null,hasBadTrajMeta=t=>!!t&&(t.status!==void 0&&t.status!==null&&typeof t.status!="string"||t.stepCount!==void 0&&t.stepCount!==null&&!isValidStepCount(t.stepCount)||t.waitingSteps!==void 0&&t.waitingSteps!==null&&!isArr(t.waitingSteps)),calcRev=(t,tr)=>Math.max(1,t?.toSeq||0,parseStepCount(tr)||0,t?.stepCount||0),convMatchesId=(c,l)=>!!c&&typeof c=="object"&&typeof c.id=="string"&&lowOf(c.id)===l,maxNull=(a,b)=>a!=null&&b!=null?Math.max(a,b):b??a??null,findTraj=(o,r,l)=>Object.hasOwn(o,r)?[r,o[r]]:Object.entries(o).find(([k])=>lowOf(k)===l);
async function summarizeTranscriptAsync(steps){const cached=listSummaryCache.get(steps);if(cached)return cached;const summary=await stepsToItemsAsync(steps,{full:!1,summaryOnly:!0});return listSummaryCache.set(steps,summary),summary}async function readListedTranscript(rawId,hot=!1){const startP=profileGen,brainDir=join(base,"brain",rawId),version=transcriptVersion(brainDir,!1);if(!version)return listedTranscriptCache.delete(rawId),EMPTY_LISTED;const cached=listedTranscriptCache.get(rawId);if(version.settled&&cached?.versionKey===version.key)return setBounded(listedTranscriptCache,rawId,cached,MAX_LISTED_TRANSCRIPTS),cached;const rawTx=await readTranscriptAsync(brainDir,!1,{cold:!hot}),parsed=await summarizeTranscriptAsync(rawTx.steps);!stopped&&profileGen===startP&&parsed.usage?.model&&rememberModel(parsed.usage.model);const{waitingSteps,firstWaitingIndex,maxStepIndex}=waitingStepsOf(rawTx.steps),entry={versionKey:version.key,toSeq:parsed.toSeq,lastText:parsed.lastText,usage:parsed.usage||{},turnError:parsed.turnError,inputTail:desktopInputTail(rawTx.steps.at(-1)),hints:transcriptHints(rawTx.steps),lastReplyDone:lastReplyCompleted(rawTx.steps),waitingSteps,firstWaitingIndex,maxStepIndex,stepCount:rawTx.steps.length,subHead:isAgentIntroducedHead(rawTx.steps)};return!stopped&&profileGen===startP&&verifiedTranscriptVersion(rawTx,version)&&setBounded(listedTranscriptCache,rawId,entry,MAX_LISTED_TRANSCRIPTS),entry}async function readMappedTranscriptAsync(id,full=!1){const startP=profileGen,rawId=raw(id),brainDir=join(base,"brain",rawId),{steps,branch,revision,compact}=await readTranscriptAsync(brainDir,!0),history=transcriptHistory(id,branch,revision,compact),msgVer=sentMsgVersionOf(rawId),cacheSlot=`${brainDir}|${full?1:0}`,cacheKey=`${cacheSlot}|${history}|m${msgVer}`,mapped=await stepsToItemsAsync(steps,{brainDir,full,deferExternalSize:!full,clientMsgIdFor:clientMsgIdFor(rawId),clientMsgKey:String(msgVer),cacheSlot,cacheKey});return!stopped&&profileGen===startP&&mapped.usage?.model&&rememberModel(mapped.usage.model),{...mapped,steps,history}}function resetProfileState(nextBase) {
  profileGen++
  if (profileDiscovered) profileUnpublished = true
  summaryStore.close()
  base = nextBase
  summaryStore = createSummaryStateStore(join(base, "conversation_summaries.db"))
  clearAllWaiting()
  askEvidence.clear()
  verifiedActive.clear()
  convIds.clear()
  archivedIds.clear()
  closedSessions.clear()
  closingSessions.clear()
  closingDirty.clear()
  lastObserved.clear()
  lifecycleGen.clear()
  closeArchGen.clear()
  cancelGen.clear()
  recentlyCreated.clear()
  sessionMeta.clear()
  convExcludeCache.clear()
  listedTranscriptCache.clear()
  sentMsgIds.clear()
  sentMsgVersions.clear()
  desktopErrors.clear()
  for (const sid of [...watched.keys()]) clearWatched(sid)
  for (const [sid, sub] of watchSubscribed) {
    sub.p = null
    sub.seed = null
    if (!stopped && rt?.watching(sid)) startWatched(sid, sub.o, null)
  }
  helloDataDir = base
  rt?.dataDirChanged?.(base)
  if (!stopped) rt?.sessionsChanged?.(0)
}
const hubProfileMatches = (h, boundBase) => dir !== undefined || !h?.dir || h.dir === boundBase
async function getHub(force = false) {
  if (!force && hubCacheMs > 0 && cachedHub && Date.now() - cachedHubAt < hubCacheMs) return cachedHub
  const hub = await discover(dir)
  if (hub?.dir !== cachedHub?.dir || hub?.httpPort !== cachedHub?.httpPort) {
    catalogLoaded = false
    catalog = []
  }
  cachedHub = hub
  cachedHubAt = Date.now()
  syncHostPid(cachedHub)
  if (hub) {
    if (dir === undefined && hub.dir && hub.dir !== base) resetProfileState(hub.dir)
    profileDiscovered = true
  }
  return cachedHub
}
async function withHub(fn, { allowOffline = false, pinProfile = false, profileErrCode = "cancelled", pin } = {}) {
  const hadProfile = pin ? pin.hadProfile : profileDiscovered, startProfile = pin ? pin.pGen : profileGen, startBase = pin ? pin.pBase : base
  if (pinProfile && hadProfile && (profileGen !== startProfile || base !== startBase)) {
    errDesk("Desktop profile changed", profileErrCode)
  }
  let hub = await getHub(false)
  if (pinProfile && hadProfile && (profileGen !== startProfile || !hubProfileMatches(hub, startBase))) {
    errDesk("Desktop profile changed", profileErrCode)
  }
  if (!hub) {
    if (allowOffline) return
    throw new Error("Antigravity Desktop is offline")
  }
  const pinnedProfile = profileGen, pinnedBase = base
  const checkPin = h => {
    if (pinProfile && (profileGen !== pinnedProfile || !hubProfileMatches(h, pinnedBase))) {
      errDesk("Desktop profile changed", profileErrCode)
    }
  }
  try {
    return await fn(hub, pinnedProfile, pinnedBase)
  } catch (err) {
    if (!isRetry(err)) throw err
    cachedHub = undefined; cachedHubAt = 0
    hub = await getHub(true)
    checkPin(hub)
    if (!hub) {
      if (allowOffline) return
      throw new Error("Antigravity Desktop is offline")
    }
    return await fn(hub, pinnedProfile, pinnedBase)
  }
}
const callConv=(hub,method,body)=>{if(!convFn)errDesk("Antigravity Desktop ConversationService is unavailable","unsupported");return convFn(hub,method,body)},summaries=async hub=>(await call(hub,"GetAllCascadeTrajectories",{})).trajectorySummaries||{};const isDeletedOrProbe=c=>c?.deleted===!0||c?.state?.deleted===!0||isArr(c?.metadata?.tags)&&c.metadata.tags.includes(PROBE_TAG),isExcludedConv=c=>c?.annotations?.archived===!0||isDeletedOrProbe(c);
const setConvId=(l,id)=>{id!==l?setBounded(convIds,l,id,256):convIds.delete(l)},dropExclude=(r,l=lowOf(r))=>{convExcludeCache.delete(r);convExcludeCache.delete(l);convExcludeCache.delete(convIdFor(l))};
const fetchTrajSteps=(hub,cascadeId,stepOffset,ms=3e3)=>call(hub,"GetCascadeTrajectorySteps",{cascadeId,stepOffset,trajectoryVerbosity:PROD_UI_VERBOSITY},ms);
async function loadTrajs(hub,strict=!1){try{return await summaries(hub)}catch(err){if(strict||!convFn||isRetry(err))throw err;return{}}}
const unwrapStep=r=>{if(!r||typeof r!="object"||isArr(r))return null;if(Object.hasOwn(r,"step"))return r.step&&typeof r.step=="object"&&!isArr(r.step)?r.step:null;return r};
const isValidStep=r=>{const s=unwrapStep(r);if(!s)return!1;const st=normStatus(s);if(!st)return!1;if(s.type!==void 0&&(typeof s.type!="string"||!s.type.trim()))return!1;return waitingStep(s)||stepIsRunning(s)||TERMINAL_STEP.has(st)};
const promptFingerprint=p=>p?sha256CanonicalArgs({key:p.key,native:p.fpPayload??p.card}):"";
const stepIdxStrict=(r,fb)=>{if(!r||typeof r!="object"||isArr(r))return-2;const rawIdx=v=>v===void 0?-1:Number.isSafeInteger(v)&&v>=0?v:-2;const hasO=r.stepIndex!==void 0||r.step_index!==void 0,outer=hasO?rawIdx(r.stepIndex!==void 0?r.stepIndex:r.step_index):-1;if(outer===-2)return-2;const innerObj=Object.hasOwn(r,"step")&&r.step&&typeof r.step=="object"&&!isArr(r.step)?r.step:null,hasI=!!innerObj&&(innerObj.stepIndex!==void 0||innerObj.step_index!==void 0),inner=hasI?rawIdx(innerObj.stepIndex!==void 0?innerObj.stepIndex:innerObj.step_index):-1;if(inner===-2||outer>=0&&inner>=0&&outer!==inner)return-2;return outer>=0?outer:inner>=0?inner:fb};
const isClosing=l=>(closingSessions.get(l)?.size||0)>0,acquireCloseLock=l=>{const t=++closeSeq;let s=closingSessions.get(l);return s||closingSessions.set(l,s=new Set),s.add(t),t},releaseCloseLock=(l,t)=>{const s=closingSessions.get(l);return!(!s||!s.delete(t))&&(s.size||closingSessions.delete(l),!0)};
async function probeWaiting(hub,cascadeId,traj,listed,fresh=!1,forceFull=!1,read=fetchTrajSteps){const fail=err=>({ok:!1,...err?{err}:{},waiting:!1,running:!1,maxStep:0,waitIdx:new Set,waitFp:new Map}),empty={ok:!0,waiting:!1,running:!1,maxStep:0,waitIdx:new Set,waitFp:new Map};if(!traj&&!forceFull)return empty;if(traj&&hasBadTrajMeta(traj))return fail();const wantWaitIdx=new Set;let unindexedWait=!1,hasWaitSum=!1;if(isArr(traj?.waitingSteps))for(let i=0;i<traj.waitingSteps.length;i++){const r=traj.waitingSteps[i],wix=stepIdxStrict(r,-1);if(wix===-2)return fail();const isW=waitingStep(unwrapStep(r));if(isW)hasWaitSum=!0;wix>=0?isW&&wantWaitIdx.add(wix):unindexedWait=!0}const sumContradicts=isWaitingTrajStatus(traj?.status)&&!hasWaitSum,sumWaits=isArr(traj?.waitingSteps)&&traj.waitingSteps.length>0||isWaitingTrajStatus(traj?.status);if(!fresh&&!forceFull&&!unindexedWait&&!sumContradicts&&isArr(traj?.waitingSteps)&&(traj.waitingSteps.length>0||!sumWaits)){if(!traj.waitingSteps.every(isValidStep))return fail();const wi=new Set,seen=new Set,waitFp=new Map;let ms=0;for(let i=0;i<traj.waitingSteps.length;i++){const r=traj.waitingSteps[i],s=unwrapStep(r),ix=stepIdxStrict(r,-1);if(ix<0||seen.has(ix))return fail();seen.add(ix);if(ix+1>ms)ms=ix+1;if(waitingStep(s)){wi.add(ix);const p=desktopCard(s);if(p)waitFp.set(ix,promptFingerprint(p))}}if(!(isWaitingTrajStatus(traj.status)&&!wi.size))return{ok:!0,waiting:wi.size>0,running:traj.waitingSteps.some(r=>stepIsRunning(unwrapStep(r))),maxStep:ms,waitIdx:wi,waitFp}}const expectedCount=Math.max(parseStepCount(traj)||0,listed.stepCount||0),needWaitFull=unindexedWait||sumContradicts||sumWaits&&!wantWaitIdx.size,needFull=forceFull||needWaitFull;let off=needFull?0:Math.max(0,Math.max(expectedCount,listed.toSeq||0)-16);if(off>0&&listed.firstWaitingIndex>=0)off=Math.min(off,listed.firstWaitingIndex);if(off>0)for(const wix of wantWaitIdx)off=Math.min(off,wix);off=Math.max(0,off);let sawArr=!1;try{const wi=new Set,seenIdx=new Set,waitFp=new Map;let ms=0,run=!1,cursor=off,eof=!1,resetZero=!1;for(let pg=0;pg<64;pg++){const res=await read(hub,cascadeId,cursor),rows=res?.steps;if(!isArr(rows)){const emptyObj=!!res&&typeof res=="object"&&rows===void 0&&!Object.keys(res).length;if(emptyObj&&pg>0&&sawArr){eof=!0;break}if(emptyObj&&pg===0&&off>0&&!resetZero){off=0;cursor=0;resetZero=!0;pg=-1;continue}if(pg===0&&emptyObj&&off===0&&expectedCount<=0&&!sumWaits&&!needWaitFull)return empty;return fail()}sawArr=!0;if(!rows.every(isValidStep))return fail();if(!rows.length){if(pg===0&&off>0&&!resetZero){off=0;cursor=0;resetZero=!0;sawArr=!1;pg=-1;continue}if(pg===0&&(sumWaits||expectedCount>0))return fail();eof=!0;break}let pageMax=cursor;for(let i=0;i<rows.length;i++){const r=rows[i],s=unwrapStep(r),ix=stepIdxStrict(r,cursor+i);if(ix<0||seenIdx.has(ix))return fail();seenIdx.add(ix);if(ix+1>ms)ms=ix+1;if(ix+1>pageMax)pageMax=ix+1;if(waitingStep(s)){wi.add(ix);const p=desktopCard(s);if(p)waitFp.set(ix,promptFingerprint(p))}if(stepIsRunning(s))run=!0}if(pageMax<=cursor)return fail();cursor=pageMax}if(!sawArr||!eof)return fail();for(const wix of wantWaitIdx)if(!seenIdx.has(wix))return fail();if(needWaitFull&&expectedCount<=0&&!wi.size&&!run)return fail();const needEnd=Math.max(expectedCount,ms);if(needEnd>off)for(let k=off;k<needEnd;k++)if(!seenIdx.has(k))return fail();if(sumWaits&&!wi.size&&!seenIdx.size)return fail();return{ok:!0,waiting:wi.size>0,running:run,maxStep:ms,waitIdx:wi,waitFp}}catch(err){if(isRetry(err))throw err;if(err?.connectCode==="not_found")return !traj&&!sawArr&&off===0&&expectedCount<=0&&!sumWaits&&!needWaitFull?empty:fail();return fail(err)}}async function listAllConversations(hub,{includeArchived=!1,pages=2}={}){const list=[];let pageToken="";for(let i=0;i<pages;i++){const res=await convFn(hub,"ListConversations",{pageSize:100,includeArchived,...pageToken?{pageToken}:{}});if(isArr(res?.conversations)&&list.push(...res.conversations),pageToken=trim(res?.nextPageToken),!pageToken)break}return list}function launcherEntry(modelsList=catalog){modelsList=isArr(modelsList)?modelsList:[];const selected=modelsList.find(m=>m.default)?.id||explicitDefault||readConfiguredModel();return{name:launcherName,agent:agentId,display_name:displayName,...selected?{model:selected}:{},models:modelsList,prompt_optional:!0}}function publishCatalog(entries,preferredDefault=""){return catalog=mapModels(entries,explicitDefault||preferredDefault||readConfiguredModel()),catalogAt=Date.now(),catalogLoaded=!0,rt.launchersChanged([launcherEntry(catalog)]),catalog}async function discoverDesktopCatalog(hub,{refresh=!1}={}){const startP=profileGen,pub=(e,d)=>!stopped&&profileGen===startP?publishCatalog(e,d):catalog;if(typeof discoverModelsFn=="function"){const{entries,defaultId}=extractModelEntries(await discoverModelsFn(hub,{refresh}));return pub(entries,defaultId)}if(convFn)try{const{entries,defaultId}=extractModelEntries(await convFn(hub,"ListModels",{}));if(entries.length)return pub(entries,defaultId)}catch(err){if(isRetry(err))throw err}try{const{entries,defaultId}=extractModelEntries(await call(hub,"GetCascadeModelConfigData",{}));if(entries.length)return pub(entries,defaultId)}catch(err){if(isRetry(err))throw err}const configured=explicitDefault||readConfiguredModel(),fallback=[...configured?[{id:configured,name:configured}]:[],...observedModels.values(),...AUTO_ALIASES];return pub(fallback,configured||"pro")}const ensureWorkingPoll=()=>{stopped||workingPollTimer||workingPollMs<=0||(workingPollTimer=setInterval(()=>push(0),workingPollMs),workingPollTimer.unref?.())},stopWorkingPoll=()=>{workingPollTimer&&(clearInterval(workingPollTimer),workingPollTimer=void 0)};const convIdFor=id=>convIds.get(lowOf(id))||id;async function confirmExists(hub,cascadeId){if(!convFn)errDesk("Desktop session no longer listed","not_found");let r;try{r=await convFn(hub,"GetConversation",{conversationId:convIdFor(cascadeId)})}catch(err){if(isRetry(err))throw err;errDesk("Desktop session no longer listed","not_found")}const c=r?.conversation??r;if(convMatchesId(c,lowOf(cascadeId))&&isExcludedConv(c))errDesk("Desktop session archived","cancelled")}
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

const isNonIdleTerminalTraj = s => TERMINAL_TRAJ.has(s) && s !== "CASCADE_RUN_STATUS_IDLE"
const hasWaitingSummaryOf = t => !isNonIdleTerminalTraj(t?.status) && (isWaitingTrajStatus(t?.status) || (isArr(t?.waitingSteps) && t.waitingSteps.some(r => waitingStep(unwrapStep(r)))))
const evKeyOf = (low, trajId, stepIndex, fp) => `${low}\0${trajId}\0${stepIndex}\0${fp}`
const clearAskEvidence = low => { const pfx = `${low}\0`; for (const k of [...askEvidence.keys()]) if (k.startsWith(pfx)) askEvidence.delete(k) }
function obsSumEvidenceFor(traj, stepIndex, fp) {
  let indexedHit = false, unindexedHit = false, indexedConflict = false
  const rows = isArr(traj?.waitingSteps) ? traj.waitingSteps : null
  if (rows) {
    const idxMatches = []
    for (const r of rows) {
      const ix = stepIdxStrict(r, -1)
      const st = unwrapStep(r), p = waitingStep(st) ? desktopCard(st) : null
      if (ix === stepIndex) idxMatches.push(isValidStep(r) && p ? promptFingerprint(p) : "")
      else if (ix === -1 && isValidStep(r) && p && promptFingerprint(p) === fp) unindexedHit = true
    }
    if (idxMatches.length === 1) {
      if (idxMatches[0] === fp) { indexedHit = true; unindexedHit = false }
      else indexedConflict = true
    }
  }
  return { indexedHit, unindexedHit, indexedConflict }
}
function mergeEvidenceFor(evKey, baseEv, sumEv, traj, sawTarget, stepOffHint) {
  const trajValid = !!traj && !hasBadTrajMeta(traj)
  const obsWasWaiting = isWaitingTrajStatus(traj?.status)
  const obsWasNonRunning = !isRunningStatus(void 0, traj?.status)
  const obsWasIdle = traj?.status === "CASCADE_RUN_STATUS_IDLE"
  const prev = askEvidence.get(evKey)
  const rec = {
    fromLocal: prev ? (prev.fromLocal && baseEv.fromLocal) : baseEv.fromLocal,
    obsIndexedHit: !!(prev?.obsIndexedHit || baseEv.obsIndexedHit),
    obsUnindexedHit: !!(prev?.obsUnindexedHit || baseEv.obsUnindexedHit),
    wasWaiting: !!(prev?.wasWaiting || baseEv.wasWaiting),
    wasNonRunning: !!(prev?.wasNonRunning || baseEv.wasNonRunning),
    wasIdle: prev ? (prev.wasIdle && baseEv.wasIdle) : baseEv.wasIdle,
    stepOff: stepOffHint ?? baseEv.stepOff ?? prev?.stepOff ?? 0,
    withdrawn: !!prev?.withdrawn,
    epoch: prev?.epoch || 0,
  }
  if (sumEv.indexedHit && trajValid && !sumEv.indexedConflict) {
    if (rec.withdrawn) {
      rec.withdrawn = false; rec.epoch++
      rec.wasWaiting = false; rec.wasNonRunning = false; rec.wasIdle = obsWasIdle
      rec.stepOff = stepOffHint ?? baseEv.stepOff ?? 0
    }
    rec.obsIndexedHit = true; rec.obsUnindexedHit = false; rec.fromLocal = false
  } else if (sumEv.indexedHit) {
    rec.obsIndexedHit = true; rec.obsUnindexedHit = false; rec.fromLocal = false
  } else if (sumEv.unindexedHit && !rec.obsIndexedHit) rec.obsUnindexedHit = true
  if (sawTarget || sumEv.indexedHit || sumEv.unindexedHit) {
    if (obsWasWaiting) { rec.wasWaiting = true; rec.wasIdle = false }
    if (obsWasNonRunning) rec.wasNonRunning = true
    if (!obsWasIdle) rec.wasIdle = false
  }
  if (rec.obsIndexedHit && trajValid && !sumEv.indexedHit) rec.withdrawn = true
  if (sumEv.indexedConflict) rec.withdrawn = true
  setBounded(askEvidence, evKey, rec, 512)
  return rec
}
const CONFIRM_KINDS = new Set(["permission", "plan", "screen"])
async function refreshWaiting(hub, cascadeId, traj, listed, active, hubCascadeId = convIdFor(cascadeId), startProfile = profileGen) {
  const low = cascadeId.toLowerCase()
  const startGen = lifecycleGen.get(low) || 0
  const startCancelGen = cancelGenOf(low)
  const startBase = base
  const nonCloseBlocked = () => stopped || profileGen !== startProfile || archivedIds.has(low) || closedSessions.has(low) || (lifecycleGen.get(low) || 0) !== startGen || cancelGenOf(low) !== startCancelGen
  const askBlocked = () => nonCloseBlocked() || isClosing(low)
  if (nonCloseBlocked()) return false
  const prior = waitingAsks.get(cascadeId)
  if (traj && isNonIdleTerminalTraj(traj.status)) {
    const hadAny = !!(prior?.size || waitingPending.has(low))
    clearWaiting(cascadeId)
    clearAskEvidence(low)
    if (hadAny || isClosing(low)) bumpCancelGen(low)
    return false
  }
  const localWait = listed.waitingSteps.length > 0
  let rows = traj?.waitingSteps
  let fromFetch = false
  let fetchedTailRes = "", fetchedPrefixRes = "", fetchedTailEmpty = false, fetchedNeedPrefix = false, fetchedTailOff = 0, fetchedTrajCount = null
  const fetchedDup = new Set()
  const stepOffsets = new Map()
  let fetchedObserved = null
  const flight = { seq: ++waitingSeq, aborted: false }
  let flights = waitingPending.get(low)
  if (!flights) waitingPending.set(low, flights = new Set())
  flights.add(flight)
  try {
    let sumHasBad = false, sumHasUnindexed = false, sumWaitCount = 0
    const sumSeen = new Set(), sumNeedIdx = new Set(), sumUnindexedFps = []
    if (isArr(rows)) {
      for (const r of rows) {
        const ix = stepIdxStrict(r, -1)
        const st = unwrapStep(r)
        const isW = waitingStep(st)
        if (ix === -2 || (ix >= 0 && sumSeen.has(ix))) { sumHasBad = true; continue }
        if (ix < 0) {
          sumHasUnindexed = true
          if (isW) {
            sumWaitCount++
            const p = desktopCard(st)
            sumUnindexedFps.push(p ? promptFingerprint(p) : "")
          }
        } else {
          sumSeen.add(ix)
          if (isW) { sumWaitCount++; sumNeedIdx.add(ix) }
        }
      }
    }
    const sumContradictsWait = isWaitingTrajStatus(traj?.status) && sumWaitCount === 0
    if (!Array.isArray(rows) || sumContradictsWait || sumHasUnindexed || sumHasBad) {
      if (!active && !localWait && !prior?.size && !sumContradictsWait && !sumHasUnindexed && !sumHasBad) {
        for (const f of flights) if (f.seq < flight.seq) f.aborted = true
        return localWait
      }
      const trajCount = parseStepCount(traj)
      fetchedTrajCount = trajCount
      let totalSteps = Math.max(trajCount || 0, listed.stepCount || 0, listed.toSeq || 0, listed.maxStepIndex >= 0 ? listed.maxStepIndex + 1 : 0)
      for (const idx of sumNeedIdx) totalSteps = Math.max(totalSteps, idx + 1)
      if (trajCount === null && prior?.size) {
        const curTrajId = traj?.trajectoryId || hubCascadeId
        for (const [idx, a] of prior) if (a.trajectoryId === curTrajId) totalSteps = Math.max(totalSteps, idx + 1)
      }
      const tailOff = Math.max(0, totalSteps - 16)
      let firstWaitNeed = listed.firstWaitingIndex >= 0 ? listed.firstWaitingIndex : -1
      for (const idx of prior?.keys() ?? []) firstWaitNeed = firstWaitNeed < 0 ? idx : Math.min(firstWaitNeed, idx)
      for (const idx of sumNeedIdx) firstWaitNeed = firstWaitNeed < 0 ? idx : Math.min(firstWaitNeed, idx)
      const collected = new Map(), dup = fetchedDup
      let sawAny = false
      const scanPages = async (start, stopAt) => {
        let cur = start, pageSawAny = false, prevPageJson = "", samePg = 0
        const contiguousRange = (from, to) => {
          if (to < from) return false
          for (let k = from; k < to; k++) if (!collected.has(k) || dup.has(k)) return false
          return true
        }
        const rangeComplete = (end = cur) => {
          if (stopAt >= 0) return end >= stopAt && contiguousRange(start, stopAt)
          if (!contiguousRange(start, end)) return false
          if (totalSteps > 0 && end < totalSteps) return false
          if (end === start) {
            return start === 0 && totalSteps <= 0 && !sumContradictsWait && !sumHasUnindexed && !sumHasBad && !sumWaitCount && !isWaitingTrajStatus(traj?.status) && !prior?.size
          }
          return true
        }
        for (let pg = 0; pg < 64 && (stopAt < 0 || cur < stopAt); pg++) {
          const res = await fetchTrajSteps(hub, hubCascadeId, cur)
          const pRows = res?.steps
          const emptyTailProbe = stopAt < 0 && start > 0 && pg === 0 && cur === start
          if (!isArr(pRows)) {
            const emptyObj = !!res && typeof res === "object" && pRows === void 0 && !Object.keys(res).length
            if (emptyObj && emptyTailProbe) return "empty_tail"
            if (emptyObj && ((pg > 0 && pageSawAny) || (pg === 0 && cur === 0))) return rangeComplete() ? "complete" : "partial"
            return "error"
          }
          pageSawAny = true
          sawAny = true
          if (!pRows.length) {
            if (emptyTailProbe) return "empty_tail"
            return rangeComplete() ? "complete" : "partial"
          }
          let pMax = cur, sawExplicit = false, allBeforeCur = true, pageHasWait = false
          for (let i = 0; i < pRows.length; i++) {
            const explicit = stepIdxStrict(pRows[i], -1)
            if (explicit === -2) return "error"
            if (explicit >= 0) sawExplicit = true
            if (waitingStep(unwrapStep(pRows[i]))) pageHasWait = true
          }
          if (!sawExplicit) {
            const pj = canonicalJson(pRows)
            if (pj === prevPageJson) {
              samePg++
              if (stopAt < 0 && totalSteps <= 0 && !(prior?.size && [...prior.keys()].some(k => k >= cur)) && (pageHasWait || (samePg >= 2 && !isWaitingTrajStatus(traj?.status) && sumWaitCount === 0)) && contiguousRange(start, cur)) return "complete"
              if (stopAt >= 0 || totalSteps > 0) return "partial"
            } else {
              prevPageJson = pj
              samePg = 0
            }
          } else {
            prevPageJson = ""
            samePg = 0
          }
          const pageSeen = new Set()
          for (let i = 0; i < pRows.length; i++) {
            const explicit = stepIdxStrict(pRows[i], -1)
            const ix = explicit >= 0 ? explicit : cur + i
            if (ix < 0) continue
            if (ix >= cur) allBeforeCur = false
            if (ix + 1 > pMax) pMax = ix + 1
            if (ix < cur || (stopAt >= 0 && ix >= stopAt)) continue
            if (pageSeen.has(ix) || collected.has(ix)) { dup.add(ix); collected.delete(ix) }
            else if (!dup.has(ix)) {
              pageSeen.add(ix)
              const st = unwrapStep(pRows[i])
              collected.set(ix, st)
              stepOffsets.set(ix, cur)
            }
          }
          if (pMax <= cur || (sawExplicit && allBeforeCur)) return stopAt < 0 && totalSteps > 0 && cur >= totalSteps && rangeComplete() ? "complete" : "partial"
          if (stopAt < 0 && !sawExplicit && pRows.length < 16 && trajCount > 0 && pMax === trajCount && contiguousRange(start, pMax)) return "complete"
          cur = pMax
        }
        return stopAt >= 0 && rangeComplete() ? "complete" : "partial"
      }
      try {
        const tailRes = await scanPages(tailOff, -1)
        const tailEmpty = tailRes === "empty_tail"
        fetchedTailRes = tailRes; fetchedTailEmpty = tailEmpty; fetchedTailOff = tailOff
        if (tailRes !== "error") {
          const foundWaitIdx = new Set(), foundWaitFps = new Map()
          for (const [ix, st] of collected) {
            if (waitingStep(st)) {
              foundWaitIdx.add(ix)
              const p = desktopCard(st), fp = p ? promptFingerprint(p) : ""
              if (fp) foundWaitFps.set(fp, (foundWaitFps.get(fp) || 0) + 1)
            }
          }
          let missingSumWait = false
          for (const idx of sumNeedIdx) if (!foundWaitIdx.has(idx)) missingSumWait = true
          if (!missingSumWait && foundWaitIdx.size < sumWaitCount) missingSumWait = true
          if (!missingSumWait && sumUnindexedFps.length) {
            const rem = new Map(foundWaitFps)
            for (const fp of sumUnindexedFps) {
              if (!fp || !(rem.get(fp) > 0)) { missingSumWait = true; break }
              rem.set(fp, rem.get(fp) - 1)
            }
          }
          const needPrefix = tailOff > 0 && (
            tailEmpty ||
            (firstWaitNeed >= 0 && firstWaitNeed < tailOff) ||
            missingSumWait ||
            sumContradictsWait ||
            sumHasBad ||
            (!isArr(rows) && isWaitingTrajStatus(traj?.status)) ||
            (!foundWaitIdx.size && (isWaitingTrajStatus(traj?.status) || sumWaitCount > 0 || sumHasUnindexed))
          )
          fetchedNeedPrefix = needPrefix
          const prefixRes = needPrefix ? await scanPages(0, tailEmpty ? -1 : tailOff) : "complete"
          fetchedPrefixRes = prefixRes
          if (prefixRes !== "error" && (collected.size > 0 || (tailRes === "complete" && prefixRes === "complete" && !tailEmpty && (sawAny || (totalSteps <= 0 && !sumWaitCount && !isWaitingTrajStatus(traj?.status)))))) {
            fromFetch = true
            fetchedObserved = collected
          } else if (!Array.isArray(rows) || sumContradictsWait || sumHasUnindexed || sumHasBad) {
            rows = undefined
          }
        } else if (!Array.isArray(rows) || sumContradictsWait || sumHasUnindexed || sumHasBad) {
          rows = undefined
        }
      } catch {
        if (!Array.isArray(rows) || sumContradictsWait || sumHasUnindexed || sumHasBad) rows = undefined
      }
    }
    if (flight.aborted || nonCloseBlocked()) {
      return !stopped && profileGen === startProfile && !archivedIds.has(low) && !closedSessions.has(low) && waitingAsks.has(cascadeId)
    }
    for (const f of flights) if (f.seq < flight.seq) f.aborted = true
    const asks = waitingAsks.get(cascadeId) ?? new Map()
    const native = fromFetch ? !!fetchedObserved : Array.isArray(rows)
    const observed = new Map()
    if (fromFetch && fetchedObserved) {
      for (const [ix, st] of fetchedObserved) observed.set(ix, st)
    } else if (native) {
      const dup = new Set()
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i]
        const ix = stepIdxStrict(row, -1)
        if (ix < 0) continue
        if (observed.has(ix)) { dup.add(ix); observed.delete(ix) }
        else if (!dup.has(ix)) { observed.set(ix, unwrapStep(row)); stepOffsets.set(ix, ix < 16 ? 0 : ix) }
      }
    } else {
      for (const { stepIndex, step } of listed.waitingSteps) observed.set(stepIndex, step)
    }
    const trajectoryId = traj?.trajectoryId || hubCascadeId
    const profileKey = resolve(startBase)
    const obsWasWaiting = isWaitingTrajStatus(traj?.status)
    const obsWasNonRunning = !isRunningStatus(void 0, traj?.status)
    const obsWasIdle = traj?.status === "CASCADE_RUN_STATUS_IDLE"
    const obsSumEvidence = (stepIndex, fp) => obsSumEvidenceFor(traj, stepIndex, fp)
    const mergeEvidence = (evKey, baseEv, sumEv, sawTarget, stepOffHint) => mergeEvidenceFor(evKey, baseEv, sumEv, traj, sawTarget, stepOffHint)
    let invalidatedDuringClose = false
    for (const [index, ask] of asks) {
      const evKey = evKeyOf(low, ask.trajectoryId, index, ask.fp)
      const sameLife = ask.profileGen === startProfile && ask.cancelGen === startCancelGen && !ask.blockedByClose && ask.trajectoryId === trajectoryId
      const obsStep = observed.get(index)
      const obsPrompt = waitingStep(obsStep) ? desktopCard(obsStep) : null
      const obsFp = obsPrompt ? promptFingerprint(obsPrompt) : ""
      const matchedObs = !!(obsPrompt && obsFp === ask.fp)
      let withdrawn = false
      if (sameLife) {
        const sumEv = obsSumEvidence(index, ask.fp)
        const rec = mergeEvidence(evKey, { ...ask, fromLocal: ask.fromLocal && !(native && matchedObs) }, sumEv, matchedObs, matchedObs ? stepOffsets.get(index) : void 0)
        ask.fromLocal = rec.fromLocal
        ask.obsIndexedHit = rec.obsIndexedHit
        ask.obsUnindexedHit = rec.obsUnindexedHit
        ask.wasWaiting = rec.wasWaiting
        ask.wasNonRunning = rec.wasNonRunning
        ask.wasIdle = rec.wasIdle
        if (matchedObs && stepOffsets.has(index)) ask.stepOff = stepOffsets.get(index)
        withdrawn = rec.withdrawn || (rec.epoch || 0) !== (ask.evEpoch || 0)
      }
      const localResolved = !native && ask.fromLocal && listed.maxStepIndex >= index && !observed.has(index)
      const coveredByScan = !fetchedDup.has(index) && fetchedTrajCount !== null && index >= fetchedTrajCount &&
        ((fetchedTailRes === "complete" && !fetchedTailEmpty && index >= fetchedTailOff) ||
          (fetchedNeedPrefix && fetchedPrefixRes === "complete" && (fetchedTailEmpty || index < fetchedTailOff)))
      const uncoveredFetch = fromFetch && !observed.has(index) && !coveredByScan
      if (sameLife && !withdrawn && ((!native && !localResolved && !observed.has(index)) || uncoveredFetch || matchedObs)) {
        continue
      }
      ask.controller.abort()
      asks.delete(index)
      if (isClosing(low)) invalidatedDuringClose = true
    }
    if (invalidatedDuringClose) bumpCancelGen(low)
    const confirmAskLive = async (h, stepIndex, fp, ev) => {
      const { fromLocal, stepOff, wasWaiting, wasNonRunning, wasIdle, obsIndexedHit, obsUnindexedHit, withdrawn } = ev
      if (withdrawn || askBlocked()) return false
      const evKey = evKeyOf(low, trajectoryId, stepIndex, fp)
      const markWithdrawn = () => { const r = askEvidence.get(evKey); if (r) r.withdrawn = true }
      const trs = await loadTrajs(h, true)
      if (askBlocked()) return false
      const te = trs ? findTraj(trs, cascadeId, low) : null, tr = te?.[1]
      if (tr && (tr.trajectoryId || te[0]) !== trajectoryId) return false
      if (!fromLocal && !tr) return false
      if (hasBadTrajMeta(tr)) return false
      const trajDisallowed = t => !!t && ((TERMINAL_TRAJ.has(t.status) && !(wasIdle && t.status === "CASCADE_RUN_STATUS_IDLE")) || (wasWaiting && !isWaitingTrajStatus(t.status)) || (wasNonRunning && isRunningStatus(void 0, t.status)))
      if (trajDisallowed(tr)) return false
      const checkSumHit = ws => {
        if (!isArr(ws)) return { ok: true, indexedMatched: false, unindexedMatched: false, nonEmpty: false }
        const hits = []
        let unindexedMatched = false
        for (const r of ws) {
          const ix = stepIdxStrict(r, -1)
          if (ix === -2) return { ok: false, indexedMatched: false, unindexedMatched: false, nonEmpty: ws.length > 0 }
          if (ix < 0) {
            const s = unwrapStep(r), p = waitingStep(s) ? desktopCard(s) : null
            if (!isValidStep(r)) return { ok: false, indexedMatched: false, unindexedMatched: false, nonEmpty: ws.length > 0 }
            if (p && promptFingerprint(p) === fp) unindexedMatched = true
          } else if (ix === stepIndex) hits.push(r)
        }
        if (hits.length > 1) return { ok: false, indexedMatched: false, unindexedMatched: false, nonEmpty: ws.length > 0 }
        if (hits.length === 1) {
          const s = unwrapStep(hits[0]), p = waitingStep(s) ? desktopCard(s) : null
          if (!isValidStep(hits[0]) || !p || promptFingerprint(p) !== fp) return { ok: false, indexedMatched: false, unindexedMatched: false, nonEmpty: ws.length > 0 }
          return { ok: true, indexedMatched: true, unindexedMatched, nonEmpty: ws.length > 0 }
        }
        return { ok: true, indexedMatched: false, unindexedMatched, nonEmpty: ws.length > 0 }
      }
      const sumAllows = (s, prev, tObj) => {
        if (!s.ok) return false
        if (obsIndexedHit && !s.indexedMatched) { if (tObj && !hasBadTrajMeta(tObj)) markWithdrawn(); return false }
        if (obsUnindexedHit && !s.indexedMatched && !s.unindexedMatched) return false
        if (s.nonEmpty && !s.indexedMatched && !s.unindexedMatched) return false
        if (prev) {
          if (prev.nonEmpty && !s.nonEmpty) return false
          if (prev.indexedMatched && !s.indexedMatched) { if (tObj && !hasBadTrajMeta(tObj)) markWithdrawn(); return false }
          if (prev.unindexedMatched && !s.indexedMatched && !s.unindexedMatched) return false
        }
        return true
      }
      const checkConvLive = async hubArg => {
        if (!convFn) return { ok: true, conv: null }
        let r2
        try { r2 = await convFn(hubArg, "GetConversation", { conversationId: convIdFor(low) }) }
        catch (err) {
          if (isRetry(err)) throw err
          if (!isUnsupportedConvErr(err)) return { ok: false, conv: null }
          r2 = null
        }
        if (askBlocked()) return { ok: false, conv: null }
        if (r2 !== null) {
          const c2 = r2?.conversation ?? r2
          if (!convMatchesId(c2, low) || isExcludedConv(c2) || isRunningStatus(c2?.state?.runState, void 0)) return { ok: false, conv: null }
          return { ok: true, conv: c2 }
        }
        return { ok: true, conv: null }
      }
      const sum1 = checkSumHit(tr?.waitingSteps)
      if (!sumAllows(sum1, null, tr)) return false
      const rc1 = await checkConvLive(h)
      if (!rc1.ok) return false
      const findInSteps = (rowsPage, startOff) => {
        const hits = []
        let maxIx = startOff - 1
        for (let i = 0; i < rowsPage.length; i++) {
          const ix = stepIdxStrict(rowsPage[i], startOff + i)
          if (ix === -2) return { bad: true, hits, maxIx }
          if (ix > maxIx) maxIx = ix
          if (ix === stepIndex) hits.push(rowsPage[i])
        }
        return { bad: false, hits, maxIx }
      }
      const verifyNativeStep = async startOff => {
        let off = startOff, res = await fetchTrajSteps(h, hubCascadeId, off)
        if (askBlocked() || !isArr(res?.steps)) return -1
        let scan = findInSteps(res.steps, off)
        if (scan.bad) return -1
        if (!scan.hits.length && off < stepIndex && scan.maxIx < stepIndex && res.steps.length > 0) {
          off = stepIndex
          res = await fetchTrajSteps(h, hubCascadeId, off)
          if (askBlocked() || !isArr(res?.steps)) return -1
          scan = findInSteps(res.steps, off)
          if (scan.bad) return -1
        }
        if (scan.hits.length !== 1) return -1
        const s = unwrapStep(scan.hits[0]), p = waitingStep(s) ? desktopCard(s) : null
        return isValidStep(scan.hits[0]) && p && promptFingerprint(p) === fp ? off : -1
      }
      let foundOff = stepOff
      if (!fromLocal) {
        foundOff = await verifyNativeStep(stepOff)
        if (foundOff < 0 || askBlocked()) return false
      } else if (!sum1.indexedMatched) {
        const l1 = await readListedTranscript(low, true), lm1 = l1.waitingSteps.find(w => w.stepIndex === stepIndex)
        const p1 = lm1 && waitingStep(lm1.step) ? desktopCard(lm1.step) : null
        if (askBlocked() || !p1 || promptFingerprint(p1) !== fp) return false
      }
      const rc2 = await checkConvLive(h)
      if (!rc2.ok || (rc1.conv && rc2.conv && convMs(rc2.conv) !== convMs(rc1.conv))) return false
      const checkTrajFollowup = (prevT, prevSum, trsObj) => {
        const teN = trsObj ? findTraj(trsObj, cascadeId, low) : null, trN = teN?.[1]
        if (trN && (trN.trajectoryId || teN[0]) !== trajectoryId) return null
        if ((!fromLocal || prevT) && !trN) return null
        if (hasBadTrajMeta(trN) || trajDisallowed(trN)) return null
        if (prevT && trN && (parseStepCount(trN) !== parseStepCount(prevT) || (isWaitingTrajStatus(prevT.status) && !isWaitingTrajStatus(trN.status)) || (trN.status !== prevT.status && (isRunningStatus(void 0, trN.status) || TERMINAL_TRAJ.has(trN.status))))) return null
        const sumN = checkSumHit(trN?.waitingSteps)
        if (!sumAllows(sumN, prevSum, trN)) return null
        return { tr: trN, sum: sumN }
      }
      const trs2 = await loadTrajs(h, true)
      if (askBlocked()) return false
      const f2 = checkTrajFollowup(tr, sum1, trs2)
      if (!f2) return false
      if (!fromLocal) {
        if (await verifyNativeStep(foundOff) < 0) return false
      } else if (!f2.sum.indexedMatched) {
        const l2 = await readListedTranscript(low, true), lm2 = l2.waitingSteps.find(w => w.stepIndex === stepIndex)
        const p2 = lm2 && waitingStep(lm2.step) ? desktopCard(lm2.step) : null
        if (askBlocked() || !p2 || promptFingerprint(p2) !== fp) return false
      }
      const trs3 = await loadTrajs(h, true)
      if (askBlocked()) return false
      if (!checkTrajFollowup(f2.tr, f2.sum, trs3)) return false
      const rc3 = await checkConvLive(h)
      if (!rc3.ok || (rc1.conv && rc3.conv && convMs(rc3.conv) !== convMs(rc1.conv))) return false
      return !askBlocked()
    }
    if (!isClosing(low)) for (const [stepIndex, step] of observed) {
      const existing = asks.get(stepIndex)
      if (!rt.hubConnected || !waitingStep(step) || (existing && !existing.retry) || !Number.isSafeInteger(stepIndex) || stepIndex < 0) continue
      const prompt = desktopCard(step)
      if (!prompt) continue
      const fp = promptFingerprint(prompt)
      const evKey = evKeyOf(low, trajectoryId, stepIndex, fp)
      const sumEv = obsSumEvidence(stepIndex, fp)
      const baseFromLocal = existing ? (existing.fromLocal && !native) : !native
      const stepOffHint = stepOffsets.get(stepIndex) ?? existing?.stepOff ?? (stepIndex < 16 ? 0 : stepIndex)
      const rec = mergeEvidence(evKey, {
        fromLocal: baseFromLocal,
        obsIndexedHit: !!existing?.obsIndexedHit,
        obsUnindexedHit: !!existing?.obsUnindexedHit,
        wasWaiting: !!(existing?.wasWaiting || obsWasWaiting),
        wasNonRunning: !!(existing?.wasNonRunning || obsWasNonRunning),
        wasIdle: existing ? (existing.wasIdle && obsWasIdle) : obsWasIdle,
        stepOff: stepOffHint,
      }, sumEv, true, stepOffHint)
      if (rec.withdrawn) continue
      const controller = new AbortController(), { signal } = controller
      const session_id = prefix + cascadeId
      const id = existing?.retry && (existing.evEpoch || 0) === (rec.epoch || 0) && existing.trajectoryId === trajectoryId && existing.kind === prompt.card.kind && existing.profileGen === startProfile && existing.fp === fp
        ? existing.id
        : `${interactionId(runtimeId, session_id, prompt.card.kind, `${profileKey}\0${trajectoryId}:${stepIndex}\0${fp}`)}-${++askAttempt}`
      const clearAsk = () => {
        if (asks.get(stepIndex)?.controller === controller) {
          asks.delete(stepIndex)
          if (!asks.size && waitingAsks.get(cascadeId) === asks) waitingAsks.delete(cascadeId)
        }
      }
      const abortOrDeferAsk = () => {
        const cur = asks.get(stepIndex)
        if (isClosing(low) && cur?.controller === controller) { cur.blockedByClose = true; closingDirty.add(low); return }
        clearAsk()
      }
      const entry = { controller, trajectoryId, fromLocal: rec.fromLocal, stepOff: rec.stepOff, id, kind: prompt.card.kind, fp, retry: false, status: "pending", profileGen: startProfile, cancelGen: startCancelGen, blockedByClose: false, wasWaiting: rec.wasWaiting, wasNonRunning: rec.wasNonRunning, wasIdle: rec.wasIdle, obsIndexedHit: rec.obsIndexedHit, obsUnindexedHit: rec.obsUnindexedHit, evEpoch: rec.epoch || 0 }
      asks.set(stepIndex, entry)
      void rt.ask({ id, session_id, ...prompt.card }, { signal }).then(reply => {
        if (signal.aborted || askBlocked()) return abortOrDeferAsk()
        const current = asks.get(stepIndex), mine = current?.controller === controller
        if (reply?.unavailable) {
          if (mine) { current.retry = true; current.status = "unavailable" }
          return
        }
        if (!reply || reply.dismiss) {
          if (mine) current.status = "dismissed"
          return
        }
        if (reply.pending) return
        const answer = prompt.answer(reply)
        if (!answer) return
        return withHub(async h => {
          if (signal.aborted || askBlocked() || !hubProfileMatches(h, startBase)) return abortOrDeferAsk()
          const snapOf = a => {
            const r = askEvidence.get(evKey)
            return {
              fromLocal: r ? (a.fromLocal && r.fromLocal) : a.fromLocal,
              stepOff: a.stepOff,
              wasWaiting: !!(a.wasWaiting || r?.wasWaiting),
              wasNonRunning: !!(a.wasNonRunning || r?.wasNonRunning),
              wasIdle: r ? (a.wasIdle && r.wasIdle) : a.wasIdle,
              obsIndexedHit: !!(a.obsIndexedHit || r?.obsIndexedHit),
              obsUnindexedHit: !!(a.obsUnindexedHit || r?.obsUnindexedHit) && !(a.obsIndexedHit || r?.obsIndexedHit),
              withdrawn: !!(r?.withdrawn || (r?.epoch || 0) !== (a.evEpoch || 0)),
            }
          }
          const sameEv = (a, b) => a.fromLocal === b.fromLocal && a.obsIndexedHit === b.obsIndexedHit && a.obsUnindexedHit === b.obsUnindexedHit && a.wasWaiting === b.wasWaiting && a.wasNonRunning === b.wasNonRunning && a.wasIdle === b.wasIdle && a.withdrawn === b.withdrawn
          let verified = false
          for (let pass = 0; pass < 2; pass++) {
            const cur = asks.get(stepIndex)
            if (cur?.controller !== controller) return
            const ev = snapOf(cur)
            if (ev.withdrawn) return abortOrDeferAsk()
            const ok = await confirmAskLive(h, stepIndex, fp, ev)
            if (!ok || signal.aborted || askBlocked() || !hubProfileMatches(h, startBase)) return abortOrDeferAsk()
            const cur2 = asks.get(stepIndex)
            if (cur2?.controller !== controller) return
            const ev2 = snapOf(cur2)
            if (ev2.withdrawn) return abortOrDeferAsk()
            if (sameEv(ev, ev2)) { verified = true; break }
          }
          if (!verified) return abortOrDeferAsk()
          if (mine) current.status = "answered"
          return call(h, "HandleCascadeUserInteraction", {
            cascadeId: hubCascadeId, interaction: { trajectoryId, stepIndex, [prompt.key]: answer },
          })
        }, { pinProfile: true })
      }).catch(error => {
        abortOrDeferAsk()
        if (!signal.aborted) log?.(error.message)
      })
    }
    if (asks.size) waitingAsks.set(cascadeId, asks)
    else waitingAsks.delete(cascadeId)
    return (native ? [...observed.values()].some(waitingStep) : localWait) || [...asks.values()].some(a => a.status === "pending" || a.retry)
  } finally {
    flights.delete(flight)
    if (!flights.size && waitingPending.get(low) === flights) waitingPending.delete(low)
  }
}

const watchVersionKey = (brainDir, rawId, version = transcriptVersion(brainDir, true), msgVer = sentMsgVersionOf(rawId)) =>
  version ? (version.settled ? `${version.key}|m${msgVer}` : "") : `missing|m${msgVer}`

function seedWatchedCursor(id, toSeq, history, version, msgVer) {
  const sub = watchSubscribed.get(id)
  if (sub && !sub.p) sub.p = { toSeq, history }
  const entry = watched.get(id)
  if (!entry || entry.s || entry.p !== null) return
  entry.p = { toSeq, history }
  entry.vk = version !== undefined ? watchVersionKey(entry.b, entry.r, version, msgVer) : ""
}

function clearWatched(id) {
  const entry = watched.get(id)
  if (!entry) return
  const sub = watchSubscribed.get(id)
  if (sub && entry.p) sub.p = entry.p
  entry.s = true
  clearTimeout(entry.t)
  protectBrainDir(entry.b, false)
  watched.delete(id)
}

function startWatched(id, options, savedPrevious = null) {
  clearWatched(id)
  if (options?.transcript) return
  let rawId
  try { rawId = raw(id) } catch { return }
  const b = brainOf(rawId)
  protectBrainDir(b, true)
  const e = { r: rawId, b, s: false, g: false, d: pollMs, p: savedPrevious, vk: "", t: undefined, k: undefined }
  const next = () => {
    if (e.s || stopped || watched.get(id) !== e) return
    e.t = setTimeout(e.k, e.d)
    e.t.unref?.()
  }
  e.k = async () => {
    if (e.s || stopped || watched.get(id) !== e || e.g) return
    e.g = true
    let changed = false
    try {
      const curB = brainOf(rawId)
      if (curB !== e.b) {
        protectBrainDir(e.b, false)
        e.b = curB
        protectBrainDir(e.b, true)
        e.vk = ""
      }
      const msgVer = sentMsgVersionOf(rawId), vKey = watchVersionKey(e.b, rawId, transcriptVersion(e.b, true), msgVer)
      if (e.p && vKey && vKey === e.vk) { e.d = Math.min(idlePollCapMs, e.d * 2); return }
      if (!e.p) {
        const sub = watchSubscribed.get(id)
        if (sub?.seed) {
          const seeded = await sub.seed
          if (e.s || stopped || watched.get(id) !== e) return
          if (seeded) e.p = seeded
        }
      }
      if (!e.p) {
        const { steps, branch, revision, compact } = await readTranscriptAsync(e.b, true)
        if (e.s || stopped || watched.get(id) !== e) return
        e.p = { toSeq: stepsMaxSeq(steps), history: transcriptHistory(id, branch, revision, compact) }
        const sub = watchSubscribed.get(id)
        if (sub) sub.p = e.p
        e.vk = vKey
        return
      }
      const current = await readMappedTranscriptAsync(id, false)
      if (e.s || stopped || watched.get(id) !== e) return
      if (current.history !== e.p.history || current.toSeq !== e.p.toSeq) {
        const fromSeq = current.history === e.p.history ? e.p.toSeq : 0
        const delta = await hydrateExternalSizesAsync(current.items.filter(it => it.seq > fromSeq))
        if (e.s || stopped || watched.get(id) !== e) return
        rt.append(id, { ...current, fromSeq, items: delta })
        e.p = { toSeq: current.toSeq, history: current.history }
        const sub = watchSubscribed.get(id)
        if (sub) sub.p = e.p
        push()
        changed = true
      }
      const afterKey = watchVersionKey(e.b, rawId, transcriptVersion(e.b, true), sentMsgVersionOf(rawId))
      e.vk = afterKey && afterKey === vKey ? vKey : ""
      e.d = changed ? pollMs : Math.min(idlePollCapMs, e.d * 2)
    } catch {
      e.d = Math.min(idlePollCapMs, e.d * 2)
    } finally {
      e.g = false
      next()
    }
  }
  watched.set(id, e)
  next()
}

function resumeWatchIfSubscribed(sessionId) {
  if (stopped) return
  const lowSid = lowOf(sessionId)
  for (const [sid, sub] of watchSubscribed) {
    if (lowOf(sid) === lowSid && !watched.has(sid) && rt?.watching(sid)) startWatched(sid, sub.o, sub.p ?? null)
  }
}

const genOf = low => lifecycleGen.get(low) || 0
const bumpGen = low => { activity++; const g = genOf(low) + 1; setBounded(lifecycleGen, low, g, 2048); return g }
const closeArchGenOf = low => closeArchGen.get(low) || 0
const bumpCloseArchGen = low => { const g = closeArchGenOf(low) + 1; setBounded(closeArchGen, low, g, 2048); return g }
const cancelGenOf = low => cancelGen.get(low) || 0
const bumpCancelGen = low => { const g = cancelGenOf(low) + 1; setBounded(cancelGen, low, g, 2048); closingDirty.add(low); return g }
const profileHash = () => createHash("sha256").update(resolve(base)).digest("hex").slice(0, 16)
const makeRetireToken = (pGen, pHash, low, lGen, nonce) => `${runtimeId}:${bootNonce}:${pGen}:${pHash}:${low}:${lGen}:${nonce}`
const waitGuardedArchive = async (low, signal) => {
  while (activeArchiveGuarded.has(low)) {
    if (signal?.aborted) throw signal.reason ?? new RpcError("request cancelled", "cancelled")
    const p = activeArchiveGuarded.get(low)
    if (!signal) { await p.catch(() => {}); continue }
    await new Promise(res => {
      const onA = () => res()
      signal.addEventListener("abort", onA, { once: true })
      p.catch(() => {}).finally(() => { signal.removeEventListener("abort", onA); res() })
    })
  }
  if (signal?.aborted) throw signal.reason ?? new RpcError("request cancelled", "cancelled")
}
const trackSessionOp = async (low, fn, signal) => {
  await waitGuardedArchive(low, signal)
  activity++
  activeSessionOps.set(low, (activeSessionOps.get(low) || 0) + 1)
  try { return await fn() } finally {
    const n = (activeSessionOps.get(low) || 1) - 1
    n > 0 ? activeSessionOps.set(low, n) : activeSessionOps.delete(low)
  }
}
const brainOf=r=>join(base,"brain",r),push=d=>rt.sessionsChanged(d),trajCwd=t=>workspacePathOf({WorkspaceURIs:t?.workspaces?.map(w=>w.workspaceFolderAbsoluteUri)})||"",givenTitle=(c,m,t)=>trim(c?.annotations?.title)||trim(m.title)||trim(c?.state?.summary)||trim(t?.summary),indexTrajs=o=>{const byLow=new Map,keyByLow=new Map;for(const[k,v]of Object.entries(o||{}))if(uuid.test(k)){const l=lowOf(k);byLow.has(l)||(byLow.set(l,v),keyByLow.set(l,k))}return[byLow,keyByLow]};
const txSnap=r=>({xm:transcriptMtimeMs(r),xk:transcriptVersion(brainOf(r),!1)?.key||""});
function hasNewActivitySinceClose(c,x){
  if(!c||isActiveWorkStatus(x.cs,x.ts)||x.ts==="CASCADE_RUN_STATUS_WAITING_FOR_USER"||x.hw===!0||["cm","tm","sc","ls"].some(k=>c[k]!=null&&x[k]!=null&&x[k]>c[k]))return !0
  return x.xk&&c.xk?x.xk!==c.xk:!c.xk&&x.xm>c.xm
}
const hasAffirmativeTerminal=(cs,tr)=>{const ct=TERMINAL_CONV.has(cs),tt=!!tr&&TERMINAL_TRAJ.has(tr.status);return tr?tt&&(!cs||ct):ct};
const backfillClosed=(c,x)=>{c.cm??=x.cm;c.tm??=x.tm;c.sc??=x.sc};
function clearSessionTracking(rawId, low) {
  for (const k of [...recentlyCreated.keys()]) if (lowOf(k) === low) recentlyCreated.delete(k)
  verifiedActive.delete(low)
  dropExclude(rawId, low)
  clearWaiting(rawId)
  if (low !== rawId) clearWaiting(low)
  for (const k of [...waitingAsks.keys()]) if (lowOf(k) === low) clearWaiting(k)
  clearAskEvidence(low)
  const lowSid = prefix + low
  for (const sid of [...watched.keys()]) {
    if (lowOf(sid) === lowSid) {
      const w = watched.get(sid), sub = watchSubscribed.get(sid)
      if (sub && w?.p) sub.p = w.p
      clearWatched(sid)
    }
  }
}

const hasKnownLocalOwner=(rawId,low)=>!!(transcriptVersion(brainOf(rawId),!0)||existsSync(brainOf(rawId))||sessionMeta.has(rawId)||sessionMeta.has(low)||recentlyCreated.has(rawId)||recentlyCreated.has(low)||lastObserved.has(low)||archivedIds.has(low)||convIds.has(low));
const errDesk=(m,c)=>{throw new RpcError(m,c)};
const rowBase=(session_id,title,cwd,ms)=>({session_id,title,cwd,launcher:launcherName,agent_label:displayName,space_id:cwd,space_name:cwd?basename(cwd):"",...ms>0?{updated_at:new Date(ms).toISOString()}:{}});
const desktopErrors = desktopErrorReader(() => { if (!stopped) rt.sessionsChanged(0) })
const invalidateRetire = low => {
  bumpGen(low)
  closedSessions.delete(low)
  resumeWatchIfSubscribed(prefix + low)
  rt?.sessionsChanged?.(0)
}
async function drainPendingUnarchive(hub) {
  if (!pendingUnarchive.size || !hub || !convFn || stopped) return
  const curHash = profileHash(), curGen = profileGen, curBase = base
  for (const [k, entry] of [...pendingUnarchive]) {
    if (stopped || profileGen !== curGen || base !== curBase || !hubProfileMatches(hub, curBase)) break
    if (entry.pHash !== curHash || !hubProfileMatches(hub, entry.pBase) || activeArchiveGuarded.has(entry.low) || (activeSessionOps.get(entry.low) || 0) > 0) continue
    const drainGen = genOf(entry.low)
    const stillValid = () => !stopped && profileGen === curGen && base === curBase && hubProfileMatches(hub, entry.pBase) && genOf(entry.low) === drainGen && !activeArchiveGuarded.has(entry.low) && !(activeSessionOps.get(entry.low) > 0) && pendingUnarchive.get(k) === entry
    try {
      const r1 = await convFn(hub, "GetConversation", { conversationId: convIdFor(entry.low) })
      if (!stillValid()) continue
      const c1 = r1?.conversation ?? r1
      if (convMatchesId(c1, entry.low) && (isDeletedOrProbe(c1) || c1?.annotations?.archived !== true)) {
        pendingUnarchive.delete(k)
        if (!isDeletedOrProbe(c1)) {
          archivedIds.delete(entry.low); dropExclude(entry.rawId, entry.low)
          if (!closedSessions.has(entry.low)) {
            bumpGen(entry.low); resumeWatchIfSubscribed(prefix + entry.low)
          }
        }
        continue
      }
      if (!convMatchesId(c1, entry.low)) continue
      await convFn(hub, "UpdateConversation", { conversationId: convIdFor(entry.rawId), annotations: { archived: false } })
      if (!stillValid()) continue
      const r2 = await convFn(hub, "GetConversation", { conversationId: convIdFor(entry.low) })
      if (!stillValid()) continue
      const c2 = r2?.conversation ?? r2
      if (convMatchesId(c2, entry.low) && (isDeletedOrProbe(c2) || c2?.annotations?.archived !== true)) {
        pendingUnarchive.delete(k)
        if (!isDeletedOrProbe(c2)) {
          bumpGen(entry.low); archivedIds.delete(entry.low); closedSessions.delete(entry.low); dropExclude(entry.rawId, entry.low); resumeWatchIfSubscribed(prefix + entry.low)
        }
      }
    } catch (err) {
      if (err?.connectCode === "not_found" && stillValid()) pendingUnarchive.delete(k)
    }
  }
}
async function archiveGuardedFn(params, ctx) {
  const rawSig = ctx?.signal ?? ctx, signal = rawSig && typeof rawSig.aborted == "boolean" ? rawSig : void 0
  const chkSig = () => { if (signal?.aborted) throw signal.reason ?? new RpcError("request cancelled", "cancelled") }
  chkSig()
  const rawId = raw(params?.session_id), low = rawId.toLowerCase(), retireToken = trim(params?.retirement_token)
  const stale = m => errDesk(m || "Desktop retirement token is no longer valid", "stale_retirement")
  const unavail = m => errDesk(m || "Desktop session unavailable", "unavailable")
  if (stopped || !retireToken || profileUnpublished || activeSessionOps.get(low) > 0 || activeArchiveGuarded.has(low)) stale()
  const closed = closedSessions.get(low), origHash = profileHash(), origPGen = profileGen, origBase = base
  if (!closed || !closed.retireToken || !closed.retireNonce || closed.retireToken !== retireToken || makeRetireToken(origPGen, origHash, low, closed.gen, closed.retireNonce) !== retireToken) stale()
  const pin = { hadProfile: profileDiscovered, pGen: origPGen, pBase: origBase }
  const readConvG = async hub => {
    try {
      const r = await convFn(hub, "GetConversation", { conversationId: convIdFor(low) }), c = r?.conversation ?? r
      return convMatchesId(c, low) ? { conv: c, ok: !0 } : { conv: null, ok: !1, transient: !1 }
    } catch (err) {
      if (isRetry(err)) throw err
      if (err?.connectCode === "not_found") errDesk(err.message || "Unknown Antigravity desktop session", "not_found")
      if (isUnsupportedConvErr(err)) errDesk(err.message || "Antigravity Desktop ConversationService is unavailable", "unsupported")
      return { conv: null, ok: !1, transient: !0 }
    }
  }
  const trajMatchesClosed = (te, t) => closed.tid === void 0 ? !0 : closed.tid === null ? !t : !!t && (t.trajectoryId || te?.[0] || convIdFor(low)) === closed.tid
  const run = (async () => {
    const pendKey = `${origHash}\0${low}`
    let pre
    try {
      pre = await withHub(async (hub, pGen, pBase) => {
        const sameProf = () => !stopped && profileGen === pGen && base === pBase && hubProfileMatches(hub, pBase)
        const okTok = () => sameProf() && !profileUnpublished && !(activeSessionOps.get(low) > 0) && closedSessions.get(low) === closed && genOf(low) === closed.gen && makeRetireToken(pGen, origHash, low, closed.gen, closed.retireNonce) === retireToken
        chkSig()
        if (!okTok()) stale()
        if (!convFn) errDesk("Antigravity Desktop ConversationService is unavailable", "unsupported")
        const rc1 = await readConvG(hub)
        chkSig()
        if (!rc1.ok) rc1.transient ? unavail() : stale("Desktop session unavailable")
        const conv = rc1.conv
        if (!okTok()) stale()
        if (isDeletedOrProbe(conv)) stale("Desktop session deleted")
        let trajs
        try { trajs = await loadTrajs(hub, !0) } catch (err) { if (isRetry(err)) throw err; unavail() }
        chkSig()
        if (!okTok()) stale()
        const te = findTraj(trajs, rawId, low), trajKey = te?.[0] || convIdFor(low), traj = te?.[1]
        if (hasBadTrajMeta(traj)) stale("Desktop session unavailable")
        if (!trajMatchesClosed(te, traj)) { invalidateRetire(low); stale("Desktop session changed since retirement") }
        const listed = await readListedTranscript(low, !1)
        chkSig()
        if (!okTok()) stale()
        const wp = await probeWaiting(hub, trajKey, traj, listed, !0, !0)
        chkSig()
        if (!okTok()) stale()
        const cur = { cs: conv?.state?.runState, ts: traj?.status, hw: hasWaitingSummaryOf(traj) || wp.waiting, cm: convMs(conv), tm: trajMs(traj), sc: parseStepCount(traj), ls: listed.stepCount || 0, ...txSnap(low) }
        if (wp.running || wp.waiting || hasNewActivitySinceClose(closed, cur)) {
          invalidateRetire(low)
          stale("Desktop session active since retirement")
        }
        if (!wp.ok) wp.err ? unavail() : stale("Desktop session not idle")
        if (!hasAffirmativeTerminal(conv?.state?.runState, traj)) stale("Desktop session not idle")
        const rc1b = await readConvG(hub)
        chkSig()
        if (!okTok()) stale()
        if (!rc1b.ok) rc1b.transient ? unavail() : stale("Desktop session unavailable")
        const convB = rc1b.conv, curB = { ...cur, cs: convB?.state?.runState, cm: convMs(convB) }
        if (isDeletedOrProbe(convB)) stale("Desktop session deleted")
        if (hasNewActivitySinceClose(closed, curB)) { invalidateRetire(low); stale("Desktop session active since retirement") }
        if (!hasAffirmativeTerminal(convB?.state?.runState, traj)) stale("Desktop session not idle")
        chkSig()
        return { hub, pGen, pBase, trajKey, alreadyArchived: conv?.annotations?.archived === !0 || convB?.annotations?.archived === !0 }
      }, { pinProfile: !0, profileErrCode: "stale_retirement", pin })
    } catch (err) {
      if (err?.connectCode === "not_found") throw new RpcError(err.message || "Unknown Antigravity desktop session", "not_found")
      if (isUnsupportedConvErr(err)) throw new RpcError(err.message || "Antigravity Desktop ConversationService is unavailable", "unsupported")
      throw err
    }
    const { hub, pGen, pBase, trajKey, alreadyArchived } = pre
    const sameProf = (h = hub) => !stopped && profileGen === pGen && base === pBase && hubProfileMatches(h, pBase)
    const okTok = (h = hub) => sameProf(h) && !profileUnpublished && !(activeSessionOps.get(low) > 0) && closedSessions.get(low) === closed && genOf(low) === closed.gen && makeRetireToken(pGen, origHash, low, closed.gen, closed.retireNonce) === retireToken
    const recordPending = () => { setBounded(pendingUnarchive, pendKey, { pHash: origHash, pBase, rawId, low }, 256); ensureWorkingPoll() }
    const compensate = async (reasonCode, reconnectFirst = !1) => {
      if (sameProf()) bumpGen(low)
      if (!sameProf()) { recordPending(); errDesk("Desktop compensating unarchive pending on original profile", "unavailable") }
      let h = hub
      if (reconnectFirst) {
        cachedHub = void 0; cachedHubAt = 0
        h = await getHub(!0).catch(() => null)
        if (!h || !sameProf(h)) { recordPending(); errDesk("Desktop compensating unarchive pending on original profile", "unavailable") }
      }
      const verifyUnarchived = async hCheck => {
        const r = await convFn(hCheck, "GetConversation", { conversationId: convIdFor(low) })
        if (!sameProf(hCheck)) return "switched"
        const c = r?.conversation ?? r
        if (!convMatchesId(c, low)) return "failed"
        return isDeletedOrProbe(c) ? "deleted" : c?.annotations?.archived !== !0 ? "ok" : "archived"
      }
      let state = "archived"
      try {
        await callConv(h, "UpdateConversation", { conversationId: convIdFor(rawId), annotations: { archived: !1 } })
        if (!sameProf(h)) state = "switched"
        else state = await verifyUnarchived(h)
      } catch (err) {
        if (err?.connectCode === "not_found") state = "deleted"
        else if (isRetry(err) && !reconnectFirst && sameProf()) {
          cachedHub = void 0; cachedHubAt = 0
          const h2 = await getHub(!0).catch(() => null)
          if (h2 && sameProf(h2)) {
            try {
              await callConv(h2, "UpdateConversation", { conversationId: convIdFor(rawId), annotations: { archived: !1 } })
              state = sameProf(h2) ? await verifyUnarchived(h2) : "switched"
            } catch (err2) { state = err2?.connectCode === "not_found" ? "deleted" : "failed" }
          } else state = "switched"
        } else state = "failed"
      }
      if (state === "ok" || state === "deleted") {
        pendingUnarchive.delete(pendKey)
        if (sameProf(h)) {
          bumpGen(low); archivedIds.delete(low); closedSessions.delete(low); dropExclude(rawId, low); resumeWatchIfSubscribed(prefix + low); rt.sessionsChanged(0)
        }
        if (reasonCode === "cancelled") throw signal?.reason ?? new RpcError("request cancelled", "cancelled")
        if (reasonCode === "unavailable") errDesk("Desktop archive write failed; visibility restored", "unavailable")
        stale("Desktop session active since retirement")
      }
      recordPending()
      errDesk("Desktop compensating unarchive unverified", "unavailable")
    }
    chkSig()
    if (!okTok()) stale()
    if (alreadyArchived) {
      pendingUnarchive.delete(pendKey); bumpGen(low); bumpCloseArchGen(low); closedSessions.delete(low); archivedIds.add(low); clearSessionTracking(rawId, low); rt.sessionsChanged(0)
      return { ok: !0 }
    }
    let writeErr = null
    try {
      await callConv(hub, "UpdateConversation", { conversationId: convIdFor(rawId), annotations: { archived: !0 } })
    } catch (err) {
      if (err?.connectCode === "not_found") throw new RpcError(err.message || "Unknown Antigravity desktop session", "not_found")
      if (isUnsupportedConvErr(err)) throw new RpcError(err.message || "Antigravity Desktop ConversationService is unavailable", "unsupported")
      writeErr = err
    }
    if (writeErr) return await compensate("unavailable", isRetry(writeErr))
    if (signal?.aborted) return await compensate("cancelled")
    if (!okTok()) return await compensate("stale_retirement")
    let postActive = !1, postDeleted = !1, postNotApplied = !1
    try {
      const rc2 = await readConvG(hub), c2 = rc2.conv
      if (c2 && isDeletedOrProbe(c2)) postDeleted = !0
      else if (!rc2.ok) postActive = !0
      else {
        if (c2?.annotations?.archived !== !0) postNotApplied = !0
        const trajs2 = await loadTrajs(hub, !0), te2 = findTraj(trajs2, rawId, low), t2 = te2?.[1], tk2 = te2?.[0] || trajKey
        const listed2 = await readListedTranscript(low, !1)
        const wp2 = await probeWaiting(hub, tk2, t2, listed2, !0, !0)
        const trajs3 = await loadTrajs(hub, !0), te3 = findTraj(trajs3, rawId, low), t3 = te3?.[1]
        const rc3 = await readConvG(hub), c3 = rc3.conv
        if (c3 && isDeletedOrProbe(c3)) postDeleted = !0
        else {
          if (rc3.ok && c3?.annotations?.archived !== !0) postNotApplied = !0
          const cur2 = { cs: c3?.state?.runState, ts: t3?.status, hw: hasWaitingSummaryOf(t2) || hasWaitingSummaryOf(t3) || wp2.waiting, cm: null, tm: maxNull(trajMs(t2), trajMs(t3)), sc: maxNull(parseStepCount(t2), parseStepCount(t3)), ls: listed2.stepCount || 0, ...txSnap(low) }
          if (!rc3.ok || hasBadTrajMeta(t2) || hasBadTrajMeta(t3) || !trajMatchesClosed(te2, t2) || !trajMatchesClosed(te3, t3) || (!!t2 !== !!t3) || (t2 && t3 && (t2.status !== t3.status || parseStepCount(t2) !== parseStepCount(t3) || trajMs(t2) !== trajMs(t3))) || !wp2.ok || wp2.running || wp2.waiting || hasNewActivitySinceClose(closed, cur2) || !hasAffirmativeTerminal(c3?.state?.runState, t3)) postActive = !0
        }
      }
    } catch { postActive = !0 }
    if (postDeleted) {
      if (sameProf()) invalidateRetire(low)
      stale("Desktop session deleted")
    }
    if (postNotApplied && !postActive && !signal?.aborted && okTok()) {
      errDesk("Desktop archive was not applied", "unavailable")
    }
    if (postActive || signal?.aborted || !okTok()) {
      return await compensate(signal?.aborted ? "cancelled" : "stale_retirement")
    }
    pendingUnarchive.delete(pendKey); bumpGen(low); bumpCloseArchGen(low); closedSessions.delete(low); archivedIds.add(low); clearSessionTracking(rawId, low); rt.sessionsChanged(0)
    return { ok: !0 }
  })()
  activeArchiveGuarded.set(low, run)
  try { return await run } finally { if (activeArchiveGuarded.get(low) === run) activeArchiveGuarded.delete(low) }
}
const updateConversation = async (rawId, annotations, pin, low, expectedLifeGen) => {
  if (profileUnpublished) errDesk("Desktop profile changed", "cancelled")
  try {
    return await withHub(async (hub, pGen, pBase) => {
      if (profileUnpublished || profileGen !== pGen || !hubProfileMatches(hub, pBase)) errDesk("Desktop profile changed", "cancelled")
      if (expectedLifeGen !== void 0 && genOf(low) !== expectedLifeGen) errDesk("Desktop session changed", "cancelled")
      const res = await callConv(hub, "UpdateConversation", { conversationId: convIdFor(rawId), annotations })
      if (profileGen !== pGen) errDesk("Desktop profile changed", "cancelled")
      return { res, pGen }
    }, { pinProfile: true, pin })
  } catch (err) {
    if (err?.connectCode === "not_found") throw new RpcError(err.message || "Unknown Antigravity desktop session", "not_found")
    if (isUnsupportedConvErr(err)) throw new RpcError(err.message || "Antigravity Desktop ConversationService is unavailable", "unsupported")
    throw err
  }
}
// Display refreshes can use partial data, change local tracking and issue
// prompts. An idle probe must do none of those. Null means no idle proof.
let starting = 0, activity = 0
const locallyQuiet = () => !stopped && !starting && !profileUnpublished &&
  !activeSessionOps.size && !closingSessions.size && !activeArchiveGuarded.size &&
  !pendingUnarchive.size && !waitingPending.size && !waitingAsks.size &&
  ![...recentlyCreated.values()].some(c => c.working)

async function idleSessions(parent) {
  if (!convFn || !locallyQuiet()) return null
  // Two native reads must fit inside the Hub's four-second roster check.
  const cancel = new AbortController()
  const signal = AbortSignal.any([cancel.signal, AbortSignal.timeout(1500), ...(parent ? [parent] : [])])
  try {
    return await idleSnapshot(signal)
  } finally {
    cancel.abort()
  }
}

async function idleSnapshot(signal) {
  const profile = profileGen, epoch = activity
  const unchanged = () => !signal.aborted && profileGen === profile && activity === epoch && locallyQuiet()
  const hub = await discover(dir, signal)
  if (!hub || hub.dir !== base || !hub.pid || !hub.httpPort || !unchanged()) return null
  const { pid, httpPort } = hub
  const sameHost = h => h?.dir === base && h.pid === pid && h.httpPort === httpPort
  if (cachedHub && !sameHost(cachedHub)) return null
  const file = join(base, "conversation_summaries.db")
  const stamp = summaryStamp(file)
  const store = createSummaryStateStore(file, { strict: true })
  const counts = new Map(), rows = new Map()
  const collect = (id, conv, traj) => rows.set(lowOf(id), {
    session_id: prefix + lowOf(id), status: deriveStatus(conv, traj, false, false),
  })
  try {
    for (const [id, s] of store.checkedStates()) {
      if (typeof id !== "string" || !uuid.test(id) || counts.has(lowOf(id)) ||
          !TERMINAL_TRAJ.has(s.status) || s.not_fully_idle !== 0 ||
          !Number.isSafeInteger(s.step_count) || s.step_count < 0) return null
      collect(id, undefined, s.status)
      counts.set(lowOf(id), s.step_count)
    }
  } finally { store.close() }

  const clear = v => v === undefined || v === false
  const last = r => r.nextPageToken === undefined || r.nextPageToken === ""
  const complete = r => r && (r.complete === undefined || r.complete === true) &&
    clear(r.incomplete) && clear(r.hasMore) && clear(r.truncated)
  async function inventory() {
    const convs = [], tokens = new Set()
    let pageToken
    for (;;) {
      if (!unchanged()) return
      const page = await convFn(hub, "ListConversations", { pageSize: 100, includeArchived: true, ...(pageToken ? { pageToken } : {}) }, 1500, signal)
      if (!complete(page) || !isArr(page.conversations)) return
      convs.push(...page.conversations)
      pageToken = page.nextPageToken
      if (pageToken === undefined || pageToken === "") break
      if (typeof pageToken !== "string" || !pageToken.trim() || tokens.has(pageToken) || tokens.size >= 127) return
      tokens.add(pageToken)
    }
    const res = await call(hub, "GetAllCascadeTrajectories", {}, 1500, signal)
    const trajs = res?.trajectorySummaries
    if (complete(res) && last(res) && trajs && typeof trajs === "object" && !isArr(trajs)) return { convs, trajs }
  }
  const before = await inventory()
  if (!before) return null
  const revision = JSON.stringify(before)
  const seen = new Set()
  for (const c of before.convs) {
    if (typeof c?.id !== "string" || !uuid.test(c.id) || seen.has(lowOf(c.id)) || !TERMINAL_CONV.has(c.state?.runState)) return null
    seen.add(lowOf(c.id))
    collect(c.id, c.state.runState)
  }

  // Read every live trajectory without rehydrating it. Reuse the contiguous
  // step and waiting checks from close, with bounded concurrency and one deadline.
  const read = count => async (h, cascadeId, stepOffset) => {
    if (!unchanged()) return
    const page = await call(h, "GetCascadeTrajectorySteps", { cascadeId, stepOffset, disableRehydration: true }, 1500, signal)
    if (!complete(page) || !last(page)) return
    if (isArr(page.steps)) return page
    // A bare object can stand for an empty repeated field only at the
    // independently known end. probeWaiting still checks contiguous steps.
    if (stepOffset === count && typeof page === "object" &&
        !isArr(page) && Object.keys(page).length === 0) return page
  }
  seen.clear()
  const tasks = Object.entries(before.trajs)
  async function checkSteps() {
    while (tasks.length) {
      const [id, t] = tasks.pop()
      const key = lowOf(id)
      const count = parseStepCount(t) ?? counts.get(key)
      if (!uuid.test(id) || seen.has(key) || !complete(t) || !TERMINAL_TRAJ.has(t.status) ||
          hasBadTrajMeta(t) || (counts.has(key) && counts.get(key) !== count) ||
          (t.waitingSteps !== undefined && (!isArr(t.waitingSteps) || t.waitingSteps.length))) return false
      seen.add(key)
      const proof = await probeWaiting(hub, id, t, { stepCount: count }, true, true, read(count))
      if (!proof.ok || proof.waiting || proof.running || (count !== undefined && proof.maxStep !== count)) return false
      collect(id, undefined, t.status)
    }
    return true
  }
  if (!(await Promise.all(Array.from({ length: Math.min(4, tasks.length) }, checkSteps))).every(Boolean)) return null
  if (JSON.stringify(await inventory()) !== revision) return null
  return sameHost(await discover(dir, signal)) && unchanged() && existsSync(file) &&
    summaryStamp(file) === stamp ? [...rows.values()] : null
}

const initialLauncher = launcherEntry([])
rt = createRuntime({
  async listSessions({ forIdle, signal } = {}) {
    if (forIdle) return idleSessions(signal).catch(() => null)
    for (let attempt = 0; attempt < 2; attempt++) {
    let startProfile = profileGen, pollGen = new Map(lifecycleGen)
    const fetched = await withHub(async hub => {
      await drainPendingUnarchive(hub)
      startProfile = profileGen
      pollGen = new Map(lifecycleGen)
      let convs2 = null
      if (convFn) try { convs2 = await listAllConversations(hub) } catch (err) { if (RETRY_CODES.has(err?.code)) throw err }
      return { hub, convs: convs2, trajs: await (convs2 ? loadTrajs(hub) : summaries(hub)) }
    }, { allowOffline: true })
    if (!fetched) { desktopErrors.clear(); syncHostPid(undefined); clearAllWaiting(); return stopWorkingPoll(), [] }
    if (profileGen !== startProfile) { if (attempt === 0) continue; return push(0), [] }
    const { hub, convs, trajs } = fetched, now = Date.now()
    const staleGen = low => profileGen !== startProfile || genOf(low) !== (pollGen.get(low) || 0)
    let summaryMap
    try { summaryMap = summaryStore.states() } catch { summaryMap = new Map() }
    const summaryByLow = new Map()
    for (const [k, v] of summaryMap) if (!summaryByLow.has(k.toLowerCase())) summaryByLow.set(k.toLowerCase(), v)
    for (const [id, info] of recentlyCreated) if (now - info.createdAt > 12e4) recentlyCreated.delete(id)
    for (const [id, info] of verifiedActive) if (now - info.at > 3e4) verifiedActive.delete(id)
    const [trajByLow, trajKeyByLow] = indexTrajs(trajs)
    const byId = new Map(), excludedIds = new Set(archivedIds)
    if (convs !== null) for (const conv of convs) {
      const id = conv?.id
      if (!id || !uuid.test(id)) continue
      const low = id.toLowerCase()
      if (staleGen(low)) {
        if (archivedIds.has(low) || closedSessions.has(low)) excludedIds.add(low)
        continue
      }
      if (isExcludedConv(conv)) {
        if (conv?.annotations?.archived === true) archivedIds.add(low)
        excludedIds.add(low); dropExclude(id, low)
        if (id !== low) setBounded(convIds, low, id, 256)
        continue
      }
      const wasArchived = archivedIds.delete(low)
      excludedIds.delete(low); dropExclude(id, low)
      setConvId(low, id)
      if (wasArchived && !closedSessions.has(low)) resumeWatchIfSubscribed(prefix + low)
      if (!byId.has(low)) byId.set(low, conv)
    }
    for (const key of Object.keys(trajs)) { const low = key.toLowerCase(); if (uuid.test(key) && !byId.has(low) && !excludedIds.has(low) && !(staleGen(low) && (archivedIds.has(low) || closedSessions.has(low)))) byId.set(low, null) }
    for (const [id, info] of verifiedActive) { const low = id.toLowerCase(); if (!byId.has(low) && !excludedIds.has(low) && !closedSessions.has(low)) byId.set(low, info.conv) }
    for (const [id, info] of recentlyCreated) {
      const low = id.toLowerCase()
      if (!byId.has(low) && !excludedIds.has(low)) {
        const iso = new Date(info.createdAt).toISOString()
        byId.set(low, { id: low, metadata: { createTime: iso }, annotations: info.title ? { title: info.title } : {}, state: { runState: info.working ? "RUN_STATE_RUNNING" : "RUN_STATE_IDLE", updateTime: iso } })
      }
    }
    for (const id of new Set([...waitingPending.keys(), ...waitingAsks.keys()])) if (!byId.has(id.toLowerCase())) clearWaiting(id)
    const candidates = []
    for (const [rawId, conv] of byId) {
      const traj = trajs[rawId] ?? trajByLow.get(rawId), meta = sessionMeta.get(rawId) || {}, convState = conv?.state?.runState, sessionId = prefix + rawId
      const convUpdatedMs=convMs(conv),trajUpdatedMs=trajMs(traj),updatedMs=Math.max(convUpdatedMs||0,trajUpdatedMs||0)||historyMs(meta.createdAt?new Date(meta.createdAt).toISOString():void 0);
      const updatedAt = updatedMs > 0 ? new Date(updatedMs).toISOString() : undefined
      const stepCount = parseStepCount(traj)
      const hasWaitingSummary = hasWaitingSummaryOf(traj)
      const closed = closedSessions.get(rawId)
      const tx = closed ? txSnap(rawId) : null
      const recencyMs = Math.max(updatedMs, tx ? tx.xm : transcriptMtimeMs(rawId))
      let isClosed = false
      if (closed) {
        const cur = { cs: convState, ts: traj?.status, hw: hasWaitingSummary, cm: convUpdatedMs, tm: trajUpdatedMs, sc: stepCount, ...tx }
        if (staleGen(rawId)) {
          isClosed = true
        } else if (hasNewActivitySinceClose(closed, cur)) {
          pollGen.set(rawId, bumpGen(rawId))
          closedSessions.delete(rawId)
          resumeWatchIfSubscribed(sessionId)
        } else {
          backfillClosed(closed, cur)
          isClosed = true
        }
      }
      if (isClosed) clearWaiting(rawId)
      const isActive = !isClosed && (isRunningStatus(convState, traj?.status) || hasWaitingSummary || waitingAsks.has(rawId))
      const isWatched = !isClosed && watched.has(sessionId)
      candidates.push({ rawId, sessionId, conv, traj, meta, convState, updatedAt, cm: convUpdatedMs, tm: trajUpdatedMs, sc: stepCount, tx, recencyMs, isActive, isWatched, isClosed, hasWaitingSummary })
    }
    const recentChosen = rt.recent(candidates, { days: 14, max: 80, id: c => c.sessionId, updatedAt: c => c.recencyMs, pinned: c => !c.isClosed && (c.isActive || c.isWatched || recentlyCreated.has(c.rawId)) })
    const chosen = recentChosen.filter(c => !c.isClosed)
    for (const c of chosen) {
      if (!staleGen(c.rawId) && !closedSessions.has(c.rawId) && !isClosing(c.rawId)) {
        const tx = c.tx || txSnap(c.rawId), old = lastObserved.get(c.rawId)
        const nowActive = isRunningStatus(c.convState, c.traj?.status), nowWait = c.hasWaitingSummary || waitingAsks.has(c.rawId)
        const keepActive = !nowActive && !nowWait && !hasAffirmativeTerminal(c.convState, c.traj) && !!(old?.a || old?.w)
        setBounded(lastObserved, c.rawId, { cm: c.cm, tm: c.tm, sc: c.sc, ls: null, ...tx, a: keepActive ? !!old.a : nowActive, w: keepActive ? !!old.w : nowWait }, 1024)
      }
    }
    const cwdById = new Map()
    const rowGone=r=>profileGen!==startProfile||staleGen(r)||archivedIds.has(r)||closedSessions.has(r)
    const staged = (await Promise.all(chosen.map(async ({ rawId, sessionId, conv, traj, meta, convState, updatedAt, isActive, isWatched }) => {
      if (rowGone(rawId)) return null
      if (conv === null && convs !== null && convFn) {
        const stamp = `${updatedAt || ""}|${traj?.stepCount ?? ""}`, cached = convExcludeCache.get(rawId)
        if (cached?.stamp === stamp) { if (cached.excluded) return clearWaiting(rawId), null }
        else try {
          const res = await convFn(hub, "GetConversation", { conversationId: convIdFor(rawId) }), c = res?.conversation ?? res, excluded = isExcludedConv(c)
          if (rowGone(rawId)) return null
          if (excluded && c?.annotations?.archived === true) archivedIds.add(rawId)
          if (setBounded(convExcludeCache, rawId, { stamp, excluded }, 256), excluded) return clearWaiting(rawId), null
        } catch (err) { if (!rowGone(rawId) && !RETRY_CODES.has(err?.code)) setBounded(convExcludeCache, rawId, { stamp, excluded: false }, 256) }
      }
      if (rowGone(rawId)) return null
      const t = await readListedTranscript(rawId, isActive || isWatched)
      if (rowGone(rawId)) return null
      const localStatus = deriveStatus(convState, traj?.status, !isNonIdleTerminalTraj(traj?.status) && t.waitingSteps.length > 0, t.lastReplyDone)
      const hubCascadeId = Object.hasOwn(trajs, rawId) ? rawId : trajKeyByLow.get(rawId) || convIdFor(rawId)
      const hasWaiting = await refreshWaiting(hub, rawId, traj, t, activeStatus(localStatus) || isWatched, hubCascadeId, startProfile)
      if (rowGone(rawId)) return null
      const status = deriveStatus(convState, traj?.status, hasWaiting, t.lastReplyDone)
      const rawCwd = meta.cwd || trajCwd(traj) || t.hints.cwd || ""
      const prevObs = lastObserved.get(rawId)
      if (prevObs && !staleGen(rawId) && !closedSessions.has(rawId) && !isClosing(rawId)) {
        prevObs.ls = t.stepCount || 0
        prevObs.r = calcRev(t, traj)
        const nowWork = status === "working", nowBlocked = status === "blocked"
        if (nowWork || nowBlocked || hasAffirmativeTerminal(convState, traj)) {
          prevObs.a = nowWork
          prevObs.w = nowBlocked
        }
      }
const nativeError = desktopErrors.read(rawId, status === "idle" && !t.turnError && !stopped && !archivedIds.has(rawId),
  t.inputTail, t.versionKey, traj, async stepOffset => (await call(hub, "GetCascadeTrajectorySteps", {
    cascadeId: hubCascadeId, stepOffset, disableRehydration: true,
  }, 1500))?.steps)
if (rawCwd) cwdById.set(rawId,rawCwd)
return {rawId,sessionId,conv,traj,meta,t: nativeError ? {...t, turnError: nativeError} : t,status,rawCwd,updatedAt}}))).filter(Boolean);const rows=[];for(const{rawId,sessionId,conv,traj,meta,t,status,rawCwd,updatedAt}of staged){if(rowGone(rawId))continue;const updatedMs=historyMs(updatedAt);const{hints}=t,sm=summaryMap.get(rawId)??summaryByLow.get(rawId),metaParent=trim(traj?.trajectoryMetadata?.parentConversationId||sm?.parent_conversation_id||conv?.metadata?.parentConversationId||conv?.parentConversationId||traj?.parentConversationId),rawParent=(uuid.test(metaParent)?metaParent.toLowerCase():"")||hints.parentId,parentId=rawParent&&rawParent!==rawId?rawParent:"";let inheritedCwd=parentId?cwdById.get(parentId)||"":"";if(!rawCwd&&parentId&&!inheritedCwd&&!cwdById.has(parentId)){const parentMeta=sessionMeta.get(parentId),parentTraj=trajs[parentId]??trajByLow.get(parentId);inheritedCwd=parentMeta?.cwd||trajCwd(parentTraj)||(await readListedTranscript(parentId,!1)).hints.cwd||"",cwdById.set(parentId,inheritedCwd);if(rowGone(rawId))continue}const cwd=rawCwd||inheritedCwd||home||"",given=givenTitle(conv,meta,traj),prompted=given?"":hints.prompt||(t.lastText?snippet(t.lastText,60):""),title=given||prompted||(cwd?basename(cwd):"")||displayName,usage=t.usage||{},model=usage.model||meta.model||void 0,effectiveContextWindow=usage.contextWindow>0?usage.contextWindow:usage.contextTokens>0?resolveEffectiveContextWindow(0,summaryStore.contextMeta(rawId),meta.model,usage.model):0,agentIntroduced=!!(metaParent||Number(sm?.nesting_depth)>0||Number(conv?.nestingDepth)>0||conv?.isInternal||t.subHead),isSubagent=!meta.startedByPersona&&agentIntroduced;
// Use the independent list title, never the fallback derived from the
// same prompt. The manager still checks owner engagement and pending work.
const followup = hints.followup || sm?.last_user_input_step_index > 0 || traj?.lastUserInputStepIndex > 0
const dispatch = !followup && status === "done" && !t.turnError && !agentIntroduced &&
  !meta.startedByPersona && sm?.last_user_input_step_index === -1 && matchesReview(hints.assignment, given)
rows.push({
  ...(followup ? { runtime_followup: true } : {}),
  ...(dispatch ? { runtime_dispatch: true } : {}),
  ...rowBase(sessionId,title,cwd,updatedMs),...prompted?{title_source:"prompt"}:{},rev:calcRev(t,traj),status,...t.lastText?{last_text:t.lastText}:{},...model?{model}:{},...meta.startedByPersona?{started_by_persona:!0}:{},...agentIntroduced?{agent_introduced:!0}:{},...isSubagent?{is_subagent:!0,...parentId?{parent_session_id:prefix+parentId}:{}}:{},...usage.contextTokens>0?{context_tokens:usage.contextTokens}:{},...effectiveContextWindow>0?{context_window:effectiveContextWindow}:{},...usage.outputTokens>0?{output_tokens:usage.outputTokens}:{},...status!=="working"&&t.turnError?t.turnError:{}})}const liveRows=rows.filter(r=>!rowGone(r.session_id.slice(prefix.length)));if(profileGen!==startProfile){if(attempt===0)continue;return push(0),[]}return profileUnpublished=!1,liveRows.some(row=>activeStatus(row.status))||waitingAsks.size||pendingUnarchive.size?ensureWorkingPoll():stopWorkingPoll(),liveRows}return[]},
// Uncapped history over the Desktop companion's whole catalog.
async listHistory(params){const rowsById=new Map();let complete=!0;let brainIds=[];try{brainIds=scanBrainIds(join(base,"brain"))}catch(err){log?.(`persona: desktop history brain scan: ${err.message}`);complete=!1}const hubById=new Map(),excludedIds=new Set();try{const hub=await getHub(!1);if(hub&&convFn){const convs=await listAllConversations(hub,{includeArchived:!0,pages:10});const trajs=await loadTrajs(hub).catch(()=>({})),[trajsByLow]=indexTrajs(trajs);for(const conv of convs||[]){const id=conv?.id;if(typeof id==="string"&&uuid.test(id)){const low=lowOf(id);if(isDeletedOrProbe(conv))excludedIds.add(low);else setConvId(low,id),hubById.set(low,{id,conv,traj:trajs?.[id]??trajsByLow.get(low)})}}}}catch(err){log?.(`persona: desktop history hub enrichment: ${err.message}`)}const idByLow=new Map();for(const id of brainIds){const low=lowOf(id);!excludedIds.has(low)&&!idByLow.has(low)&&idByLow.set(low,id)}for(const[low]of hubById)!excludedIds.has(low)&&!idByLow.has(low)&&idByLow.set(low,low);const metaByLow=new Map();for(const[k,v]of sessionMeta)metaByLow.set(lowOf(k),v);for(const[low,rawId]of idByLow){const{conv,traj}=hubById.get(low)||{};const meta=sessionMeta.get(rawId)||metaByLow.get(low)||{};const ms=desktopDiskMs(base,rawId,[conv?.state?.updateTime,traj?.lastModifiedTime,traj?.createdTime,conv?.metadata?.createTime,meta.createdAt?isoOf(meta.createdAt):void 0]);const archived=conv?conv.annotations?.archived===!0:archivedIds.has(low);if(conv&&!archived&&archivedIds.delete(low)&&!closedSessions.has(low))resumeWatchIfSubscribed(prefix+low);const cwd=meta.cwd||trajCwd(traj)||home||"",title=givenTitle(conv,meta,traj)||(cwd?basename(cwd):"")||displayName;rowsById.set(low,{...rowBase(prefix+low,title,cwd,ms),status:"offline",rev:Math.max(1,Number(traj?.stepCount)||0)||Math.round(ms)||1,...(archived?{archived:!0}:{}),...(meta.startedByPersona?{started_by_persona:!0}:{}),_ms:ms})}for(const[rawId,info]of recentlyCreated){const low=lowOf(rawId);if(rowsById.has(low)||excludedIds.has(low))continue;const meta=sessionMeta.get(rawId)||metaByLow.get(low)||{},cwd=meta.cwd||home||"",ms=historyMs(info.createdAt?isoOf(info.createdAt):void 0);rowsById.set(low,{...rowBase(prefix+low,info.title||displayName,cwd,ms),status:info.working?"working":"offline",rev:1,...(archivedIds.has(low)?{archived:!0}:{}),started_by_persona:!0,_ms:ms})}const rows=[...rowsById.values()].map(({_ms,...row})=>row);return rt.history(rows,params,{complete})},async items(params){const startP=profileGen,startBase=base,chkP=()=>{if(profileGen!==startP||base!==startBase)errDesk("Desktop profile changed","cancelled")};const rawId=raw(params.session_id),low=rawId.toLowerCase(),brainDir=join(startBase,"brain",rawId),version=transcriptVersion(brainDir,!0),msgVer=sentMsgVersionOf(rawId);if(!hasKnownLocalOwner(rawId,low)){const known=await withHub(async(hub,pGen)=>{if(profileGen!==startP||pGen!==startP||base!==startBase||!hubProfileMatches(hub,startBase))errDesk("Desktop profile changed","cancelled");if(convFn){try{const r=await convFn(hub,"GetConversation",{conversationId:convIdFor(low)}),c=r?.conversation??r;chkP();return convMatchesId(c,low)&&!isDeletedOrProbe(c)}catch(err){chkP();if(isRetry(err))throw err;if(err?.connectCode==="not_found")return!1;if(!isUnsupportedConvErr(err))throw err}}const trs=await summaries(hub);chkP();return!!findTraj(trs,rawId,low)},{allowOffline:!0,pinProfile:!0});chkP();if(!known)errDesk("Unknown Antigravity desktop session","not_found")}chkP();const{items,toSeq,history}=await readMappedTranscriptAsync(params.session_id,!1);chkP();seedWatchedCursor(params.session_id,toSeq,history,version,msgVer);const out=page(items,params,{toSeq,history});if(out.items.length){out.items=await hydrateExternalSizesAsync(out.items);chkP()}return out},async cursor(sessionId){const startP=profileGen,startBase=base,chkP=()=>{if(profileGen!==startP||base!==startBase)errDesk("Desktop profile changed","cancelled")};const rawId=raw(sessionId),brainDir=join(startBase,"brain",rawId),version=transcriptVersion(brainDir,!0),msgVer=sentMsgVersionOf(rawId),{steps,branch,revision,compact}=await readTranscriptAsync(brainDir,!0);chkP();const toSeq=stepsMaxSeq(steps),history=transcriptHistory(sessionId,branch,revision,compact);return seedWatchedCursor(sessionId,toSeq,history,version,msgVer),{to_seq:toSeq,history}},async item(params){const startP=profileGen,startBase=base,chkP=()=>{if(profileGen!==startP||base!==startBase)errDesk("Desktop profile changed","cancelled")};const rawId=raw(params.session_id),brainDir=join(startBase,"brain",rawId),{steps,branch,revision,compact}=await readTranscriptAsync(brainDir,!0);chkP();const history=transcriptHistory(params.session_id,branch,revision,compact),msgVer=sentMsgVersionOf(rawId),lightCacheKey=`${brainDir}|0|${history}|m${msgVer}`,hit=lookupCachedItem(lightCacheKey,steps,params.item_id,steps.length,!1),found=hit||(await stepsToItemsAsync(steps,{brainDir,full:!0,clientMsgIdFor:clientMsgIdFor(rawId),clientMsgKey:String(msgVer),targetItemId:params.item_id})).items.find(it=>it.id===params.item_id);chkP();if(!found)errDesk("Unknown desktop transcript item","not_found");return found},watchChanged(id, on, options) {
  if (!on) { watchSubscribed.delete(id); clearWatched(id); return }
  const oldSub = watchSubscribed.get(id)
  const prev = watched.get(id)?.p ?? oldSub?.p ?? null
  const sub = { o: options, p: prev, seed: prev ? null : oldSub?.seed ?? null }
  watchSubscribed.set(id, sub)
  clearWatched(id)
  let low = ""
  try { low = lowOf(raw(id)) } catch {}
  if (low && (closedSessions.has(low) || archivedIds.has(low))) {
    if (!prev && !sub.seed) sub.seed = readTranscriptAsync(brainOf(low), true).then(({ steps, branch, revision, compact }) => {
      const p = { toSeq: stepsMaxSeq(steps), history: transcriptHistory(id, branch, revision, compact) }
      if (watchSubscribed.get(id) === sub && !sub.p) sub.p = p
      return p
    }).catch(() => null)
    return
  }
  push(0)
  startWatched(id, options, prev)
},async models(params={}){if(!await getHub(!1))throw new Error("Antigravity Desktop is offline");if(!params?.refresh&&catalogLoaded&&catalog.length&&Date.now()-catalogAt<3e5)return{agent:agentId,models:catalog};return catalogFlight||=withHub(async hub=>({agent:agentId,models:await discoverDesktopCatalog(hub,{refresh:!!params?.refresh})})).finally(()=>{catalogFlight=void 0})},async start(params){
  starting++; activity++
  try {
  params??={};const media=imageItems(params.images),cwd=trim(params.cwd),rawPrompt=trim(params.prompt),explicitTitle=trim(params.title),initialText=buildStartPrompt({cwd,context:params.context,text:rawPrompt,home,hasMedia:media.length}),items=[...initialText?[{text:initialText}]:[],...media];return await withHub(async(hub,pGen,pBase)=>{const chkP=()=>{if(profileGen!==pGen||!hubProfileMatches(hub,pBase))errDesk("Desktop profile changed","cancelled")};chkP();if(!convFn)throw new RpcError("Antigravity Desktop ConversationService is unavailable","unsupported");if(!catalogLoaded&&(params.effort||typeof params.model=="string"&&/\s/.test(params.model)||!params.model&&!explicitDefault))try{await discoverDesktopCatalog(hub)}catch(err){if(RETRY_CODES.has(err?.code))throw err}chkP();const resolvedModel=resolveModel(params.model,params.effort,catalog,explicitDefault||readConfiguredModel()),res=await callConv(hub,"CreateConversation",{...resolvedModel?{model:resolvedModel}:{},tags:["persona"],...explicitTitle?{title:explicitTitle}:{},...items.length?{prompt:items}:{}}),conv=res?.conversation??res,hubId=conv?.id;chkP();if(typeof hubId!="string"||!uuid.test(hubId))throw new Error("Antigravity CreateConversation returned no conversation ID");const rawId=hubId.toLowerCase(),now=Date.now(),nowIso=conv?.metadata?.createTime||conv?.state?.updateTime||new Date(now).toISOString(),title=trim(conv?.annotations?.title)||explicitTitle||(rawPrompt?snippet(rawPrompt,60):"")||(cwd?basename(cwd):"")||displayName;return setConvId(rawId,hubId),bumpGen(rawId),archivedIds.delete(rawId),closedSessions.delete(rawId),dropExclude(hubId,rawId),rememberMeta(rawId,{cwd,model:resolvedModel||void 0,title:explicitTitle||void 0,createdAt:now,startedByPersona:!0,createdViaConv:!0}),resolvedModel&&rememberModel(resolvedModel),items.length&&params.client_msg_id&&recordClientMsgId(rawId,1,rawPrompt,params.client_msg_id),recentlyCreated.set(rawId,{createdAt:now,title,working:!!items.length}),resumeWatchIfSubscribed(prefix+rawId),items.length&&ensureWorkingPoll(),{session:{...rowBase(prefix+rawId,title,cwd,0),status:items.length?"working":"idle",updated_at:nowIso,rev:1,...resolvedModel?{model:resolvedModel}:{},started_by_persona:!0}}},{pinProfile:!0})
  } finally { starting-- }
},async syncProfile(){await getHub(!1).catch(()=>{})},isProfileUnpublished(){return profileUnpublished},captureSendGuard(sessionId){try{const low=lowOf(raw(sessionId));return{pGen:profileGen,closeGen:closeArchGenOf(low),lifeGen:genOf(low)}}catch{return null}},sendGuardValid(sessionId,guard){if(!guard)return!0;try{const low=lowOf(raw(sessionId));return!profileUnpublished&&profileGen===guard.pGen&&closeArchGenOf(low)===guard.closeGen&&genOf(low)===guard.lifeGen}catch{return!1}},async send(params,sendGuard){params??={};if(profileUnpublished)errDesk("Desktop profile changed","cancelled");const cascadeId=raw(params.session_id),media=imageItems(params.images);if(!media.length&&!trim(params.text))throw new RpcError("Desktop prompts need text or images","unsupported");const ctx=trim(params.context),text=[ctx?wrapContext("snapshot.txt",ctx):"",params.text].filter(Boolean).join(`

`),fields={items:[...text?[{text}]:[],...media],...params.client_msg_id?{clientMessageId:params.client_msg_id}:{}};const lowSendId=cascadeId.toLowerCase(),sendCloseGen=sendGuard?sendGuard.closeGen:closeArchGenOf(lowSendId),sendLifeGen=sendGuard?.lifeGen??genOf(lowSendId),sendPin={hadProfile:profileDiscovered,pGen:sendGuard?sendGuard.pGen:profileGen,pBase:base};if(sendGuard&&(profileGen!==sendGuard.pGen||closeArchGenOf(lowSendId)!==sendGuard.closeGen||genOf(lowSendId)!==sendLifeGen))errDesk("Desktop session closed","cancelled");let switchedAfterSend=!1;await trackSessionOp(lowSendId,async()=>{if(sendGuard&&(profileGen!==sendGuard.pGen||closeArchGenOf(lowSendId)!==sendGuard.closeGen))errDesk("Desktop session closed","cancelled");if(closeArchGenOf(lowSendId)!==sendCloseGen||genOf(lowSendId)!==sendLifeGen)errDesk("Desktop session changed","cancelled");await withHub(async(hub,pGen,pBase)=>{const chkP=()=>{if(profileUnpublished||profileGen!==pGen||!hubProfileMatches(hub,pBase))errDesk("Desktop profile changed","cancelled");if(sendGuard&&pGen!==sendGuard.pGen)errDesk("Desktop profile changed","cancelled");if(closeArchGenOf(lowSendId)!==sendCloseGen||genOf(lowSendId)!==sendLifeGen)errDesk("Desktop session changed","cancelled")};chkP();const lowId=lowSendId;const checkSendConv=async()=>{if(!convFn){if(archivedIds.has(lowId))errDesk("Desktop session archived","cancelled");return!1}let r,convErr=null;try{r=await convFn(hub,"GetConversation",{conversationId:convIdFor(lowId)})}catch(err){if(isRetry(err))throw err;convErr=err}chkP();if(convErr){if(convErr?.connectCode==="not_found")errDesk(convErr.message||"Unknown Antigravity desktop session","not_found");if(archivedIds.has(lowId))errDesk("Desktop session archived","cancelled");if(isUnsupportedConvErr(convErr))return!1;errDesk("Desktop session no longer listed","not_found")}const c=r?.conversation??r;if(convMatchesId(c,lowId)){if(isExcludedConv(c)){if(c?.annotations?.archived===!0)archivedIds.add(lowId);errDesk("Desktop session archived","cancelled")}archivedIds.delete(lowId);return!0}if(isExcludedConv(c)||archivedIds.has(lowId)){if(c?.annotations?.archived===!0)archivedIds.add(lowId);errDesk("Desktop session archived","cancelled")}const emptyStub=!!r&&typeof r=="object"&&!isArr(r)&&!Object.hasOwn(r,"conversation")&&(Object.keys(r).length===0||Object.keys(r).length===1&&isArr(r.conversations)&&r.conversations.length===0);if(!emptyStub)errDesk("Desktop session unavailable","cancelled");return!1};let convConfirmed=await checkSendConv();const trajs=await loadTrajs(hub),trajEntry=findTraj(trajs,cascadeId,lowId),hubCascadeId=trajEntry?.[0]||convIdFor(lowId),summary=trajEntry?.[1],meta=sessionMeta.get(lowId)||sessionMeta.get(cascadeId),explicitModel=trim(params.model),explicitEffort=trim(params.effort);chkP();if(!catalogLoaded&&(explicitEffort||/\s/.test(explicitModel)))try{await discoverDesktopCatalog(hub)}catch(err){if(RETRY_CODES.has(err?.code))throw err}chkP();let empty=!summary,tooLarge=!1,appliedModel="",appliedConfig;const index=Number(summary?.lastUserInputStepIndex??0);if(summary&&Number.isSafeInteger(index)){if(index>=0)try{const previous=(await fetchTrajSteps(hub,hubCascadeId,index,15e3)).steps?.[0]?.userInput;chkP();empty=!previous;if(previous?.userConfig?.plannerConfig){fields.cascadeConfig=previous.userConfig;previous.userAgentSpec&&(fields.customAgentSpec=previous.userAgentSpec);rememberMeta(lowId,{lastUserConfig:previous.userConfig,lastCustomAgentSpec:previous.userAgentSpec||void 0})}}catch(err){chkP();if(isTooLargeError(err))tooLarge=!0;else if(!meta?.createdViaConv&&(!convFn||RETRY_CODES.has(err?.code)))throw err}else empty=!0}chkP();if(!fields.cascadeConfig&&meta?.lastUserConfig?.plannerConfig){fields.cascadeConfig=meta.lastUserConfig;meta.lastCustomAgentSpec&&(fields.customAgentSpec=meta.lastCustomAgentSpec)}if(fields.cascadeConfig&&(explicitModel||explicitEffort)){const baseModel=explicitModel||fields.cascadeConfig.plannerConfig?.requestedModel?.model||meta?.model||(await readListedTranscript(lowId,!0)).usage?.model||"";chkP();const resolvedModel=resolveModel(baseModel,explicitEffort,catalog,explicitDefault||readConfiguredModel());resolvedModel&&(fields.cascadeConfig={...fields.cascadeConfig,plannerConfig:{...fields.cascadeConfig.plannerConfig,requestedModel:{...fields.cascadeConfig.plannerConfig?.requestedModel,model:resolvedModel}}},appliedModel=resolvedModel,appliedConfig=fields.cascadeConfig)}if(!fields.cascadeConfig&&(meta?.createdViaConv||empty||tooLarge)){const transcriptModel=!explicitModel&&!meta?.model?(await readListedTranscript(lowId,!0)).usage?.model:"";chkP();const resolvedModel=resolveModel(explicitModel||meta?.model||transcriptModel,explicitEffort,catalog,explicitDefault||readConfiguredModel());resolvedModel&&(fields.cascadeConfig={plannerConfig:{requestedModel:{model:resolvedModel}}},appliedModel=resolvedModel,appliedConfig=fields.cascadeConfig)}chkP();if(!summary){if(!convConfirmed)errDesk("Desktop session no longer listed","not_found")}else if(!fields.cascadeConfig&&!meta?.createdViaConv){if(!convFn)throw new Error("Send a message in Antigravity Desktop to initialize the session configuration");if(!convConfirmed)errDesk("Desktop session no longer listed","not_found")}chkP();if(params.client_msg_id){const{steps}=await readTranscriptAsync(join(base,"brain",lowId),!1);chkP();recordClientMsgId(lowId,explicitInputCount(steps)+1,params.text,params.client_msg_id)}chkP();if(convFn&&!(await checkSendConv())&&(!summary||!fields.cascadeConfig&&!meta?.createdViaConv))errDesk("Desktop session no longer listed","not_found");chkP();await call(hub,"SendUserCascadeMessage",{cascadeId:hubCascadeId,...fields});if(profileGen!==pGen||!hubProfileMatches(hub,pBase)||closeArchGenOf(lowId)!==sendCloseGen||genOf(lowId)!==sendLifeGen){switchedAfterSend=!0;return}bumpGen(lowId),closedSessions.delete(lowId),resumeWatchIfSubscribed(prefix+lowId),appliedModel&&(rememberModel(appliedModel),rememberMeta(lowId,{model:appliedModel,lastUserConfig:appliedConfig}))},{pinProfile:!0,pin:sendPin})}),!switchedAfterSend&&(ensureWorkingPoll(),rt.sessionsChanged())},async interrupt(params){if(profileUnpublished)errDesk("Desktop profile changed","cancelled");const cascadeId=raw(params.session_id),lowId=cascadeId.toLowerCase(),intTok=acquireCloseLock(lowId);let settled=!1,ok=!1;try{await withHub(async(hub,pGen,pBase)=>{const chkP=()=>{if(profileUnpublished||profileGen!==pGen||!hubProfileMatches(hub,pBase))errDesk("Desktop profile changed","cancelled")};chkP();const trajs=await loadTrajs(hub),trajKey=findTraj(trajs,cascadeId,lowId)?.[0],hubCascadeId=trajKey||convIdFor(lowId);chkP();trajKey||await confirmExists(hub,lowId);chkP();bumpCancelGen(lowId);await call(hub,"CancelCascadeInvocation",{cascadeId:hubCascadeId});if(convFn&&interruptTimeoutMs>0){const deadline=Date.now()+interruptTimeoutMs;for(;;){if(profileGen!==pGen)break;try{const res=await convFn(hub,"GetConversation",{conversationId:convIdFor(lowId)}),state=(res?.conversation??res)?.state?.runState;if(state==="RUN_STATE_IDLE"){settled=!0;break}if(!state)break}catch{break}if(Date.now()>=deadline)break;await delay(Math.min(interruptPollMs,Math.max(1,deadline-Date.now())))}}},{pinProfile:!0});ok=!0}finally{const rel=releaseCloseLock(lowId,intTok);if(!ok&&rel&&!isClosing(lowId)&&closingDirty.delete(lowId))rt.sessionsChanged(0)}return closingDirty.delete(lowId),rt.sessionsChanged(),settled?{ok:!0,settled:!0}:{ok:!0}},async rename(params){const rawId=raw(params.session_id),low=rawId.toLowerCase(),title=trim(params?.title);if(!title)return{ok:!0};const{pGen}=await updateConversation(rawId,{title});if(profileGen!==pGen)errDesk("Desktop profile changed","cancelled");rememberMeta(low,{title});const recent=recentlyCreated.get(low)||recentlyCreated.get(rawId);recent&&(recent.title=title),rt.sessionsChanged()},archiveGuarded:archiveGuardedFn,async archive(params,ctx){if(trim(params?.retirement_token))return archiveGuardedFn(params,ctx);if(profileUnpublished)errDesk("Desktop profile changed","cancelled");const rawId=raw(params.session_id),low=rawId.toLowerCase(),pin={hadProfile:profileDiscovered,pGen:profileGen,pBase:base},preLifeGen=genOf(low);await trackSessionOp(low,async()=>{if(profileUnpublished||pin.hadProfile&&(profileGen!==pin.pGen||base!==pin.pBase))errDesk("Desktop profile changed","cancelled");if(genOf(low)!==preLifeGen)errDesk("Desktop session changed","cancelled");const{pGen}=await updateConversation(rawId,{archived:!0},pin,low,preLifeGen);if(profileGen!==pGen)errDesk("Desktop profile changed","cancelled");pendingUnarchive.delete(`${profileHash()}\0${low}`),bumpGen(low),bumpCloseArchGen(low),closedSessions.delete(low),archivedIds.add(low),clearSessionTracking(rawId,low),rt.sessionsChanged(0)})},
async unarchive(params){if(profileUnpublished)errDesk("Desktop profile changed","cancelled");const rawId=raw(params.session_id),low=rawId.toLowerCase(),pin={hadProfile:profileDiscovered,pGen:profileGen,pBase:base},preLifeGen=genOf(low);await trackSessionOp(low,async()=>{if(profileUnpublished||pin.hadProfile&&(profileGen!==pin.pGen||base!==pin.pBase))errDesk("Desktop profile changed","cancelled");if(genOf(low)!==preLifeGen)errDesk("Desktop session changed","cancelled");const{pGen}=await updateConversation(rawId,{archived:!1},pin,low,preLifeGen);if(profileGen!==pGen)errDesk("Desktop profile changed","cancelled");pendingUnarchive.delete(`${profileHash()}\0${low}`),bumpGen(low),archivedIds.delete(low),closedSessions.delete(low),dropExclude(rawId,low),resumeWatchIfSubscribed(prefix+low),rt.sessionsChanged(0)})},
async close(params,ctx){
  const rawId=raw(params?.session_id),low=rawId.toLowerCase(),idleRetire=params?.idle_retire===!0,force=params?.force===!0,expectedUpdatedMs=historyMs(params?.expected_updated_at),hasExpectedRev=params?.expected_rev!==void 0&&params?.expected_rev!==null,expectedRev=hasExpectedRev?Number(params.expected_rev):0,rawSig=ctx?.signal??ctx,signal=rawSig&&typeof rawSig.aborted=="boolean"?rawSig:void 0;
  const profileCode=idleRetire?"not_retirable":force?"agent_busy":"cancelled";
  const hadProfile=profileDiscovered,preProfile=profileGen,preBase=base,preObs=lastObserved.get(low),preStartGen=genOf(low),preStartCancel=cancelGenOf(low);
  if(signal?.aborted)throw signal.reason??new RpcError("request cancelled","cancelled");
  if(profileUnpublished)errDesk("Desktop profile changed",profileCode);
  return trackSessionOp(low,async()=>{
  if(hadProfile&&(profileGen!==preProfile||base!==preBase||profileUnpublished))errDesk("Desktop profile changed",profileCode);
  if(genOf(low)!==preStartGen)errDesk("Desktop session changed",idleRetire?"not_retirable":"cancelled");
  const wantIxs=[...trim(params?.interaction_id)?[trim(params.interaction_id)]:[],...isArr(params?.interaction_ids)?params.interaction_ids.map(trim).filter(Boolean):[]];
  const getAsks=()=>waitingAsks.get(rawId)||waitingAsks.get(low);
  const notRet=m=>errDesk(m,"not_retirable");
  const askActive=(a,pg)=>!!a&&a.status==="pending"&&!a.retry&&CONFIRM_KINDS.has(a.kind)&&a.profileGen===pg;
  let boundProfile=preProfile,boundBase=preBase,startGen=genOf(low),startCancel=force?preStartCancel:cancelGenOf(low),preCancel=!0,retireToken="";
  const chk=()=>{if(signal?.aborted)throw signal.reason??new RpcError("request cancelled","cancelled");if(profileUnpublished||profileGen!==boundProfile)errDesk("Desktop profile changed",profileCode);if(genOf(low)!==startGen)errDesk("Desktop session changed",idleRetire?"not_retirable":"cancelled");if(force&&preCancel&&cancelGenOf(low)!==startCancel)errDesk("Desktop session not waiting","agent_busy")};
  const sumHasIndexed=(t,ix,fp)=>obsSumEvidenceFor(t,ix,fp).indexedHit;
  const invalidateCloseTraj=(teObj,wpObj,listedObj,convObj)=>{
    const t=teObj?.[1];
    if(t&&isNonIdleTerminalTraj(t.status)){
      clearWaiting(rawId);if(low!==rawId)clearWaiting(low);clearAskEvidence(low);bumpCancelGen(low);return!0;
    }
    const tValid=!!t&&!hasBadTrajMeta(t),liveTid=t?(t.trajectoryId||teObj?.[0]||convIdFor(low)):"";
    let dirty=!1;
    if(tValid){
      const pfx=`${low}\0`;
      for(const[k,r]of askEvidence){
        if(!k.startsWith(pfx)||!r.obsIndexedHit||r.withdrawn)continue;
        const parts=k.split("\0");
        const evTid=parts[1],evIx=Number(parts[2]),evFp=parts.slice(3).join("\0");
        if(evTid!==liveTid){r.withdrawn=!0}
        else if(!sumHasIndexed(t,evIx,evFp)){r.withdrawn=!0;dirty=!0}
      }
      const maps=new Set([waitingAsks.get(rawId),waitingAsks.get(low)].filter(Boolean));
      for(const asks of maps){
        for(const[ix,a]of[...asks]){
          let bad=a.trajectoryId!==liveTid||isExcludedConv(convObj),epochChanged=!1;
          const evKey=evKeyOf(low,a.trajectoryId,ix,a.fp);
          if(!bad){
            const sumEv=obsSumEvidenceFor(t,ix,a.fp);
            const sawT=!!(wpObj?.ok&&wpObj.waitIdx?.has(ix)&&wpObj.waitFp?.get(ix)===a.fp);
            const rec=mergeEvidenceFor(evKey,a,sumEv,t,sawT,void 0);
            a.fromLocal=rec.fromLocal;a.obsIndexedHit=rec.obsIndexedHit;a.obsUnindexedHit=rec.obsUnindexedHit;
            a.wasWaiting=rec.wasWaiting;a.wasNonRunning=rec.wasNonRunning;a.wasIdle=rec.wasIdle;
            if((rec.epoch||0)!==(a.evEpoch||0))epochChanged=!0;
            if(rec.withdrawn)bad=!0;
            if(!epochChanged){
              if(a.wasWaiting&&!isWaitingTrajStatus(t.status))bad=!0;
              if(a.wasNonRunning&&isRunningStatus(convObj?.state?.runState,t.status))bad=!0;
              if(wpObj?.ok&&(!wpObj.waiting||!sawT))bad=!0;
            }
          }
          if(bad||epochChanged){
            if(bad){const r=askEvidence.get(evKey);if(r)r.withdrawn=!0}
            a.controller.abort();asks.delete(ix);dirty=!0;
          }
        }
        if(!asks.size){if(waitingAsks.get(rawId)===asks)waitingAsks.delete(rawId);if(waitingAsks.get(low)===asks)waitingAsks.delete(low)}
      }
      if(wpObj?.ok&&!wpObj.waiting&&(!listedObj||!listedObj.waitingSteps.length)&&(waitingAsks.has(rawId)||waitingAsks.has(low)||waitingPending.has(low))){
        clearWaiting(rawId);if(low!==rawId)clearWaiting(low);dirty=!0;
      }
    }
    if(dirty)bumpCancelGen(low);
    return dirty;
  };
  const commit=e=>{const g=bumpGen(low),nonce=idleRetire?randomBytes(8).toString("hex"):"",tok=idleRetire?makeRetireToken(boundProfile,profileHash(),low,g,nonce):"";bumpCloseArchGen(low);setBounded(closedSessions,low,{...e,gen:g,...tok?{retireToken:tok,retireNonce:nonce}:{}},1024);clearSessionTracking(rawId,low);return tok};
  const readConv=async(h,settle=!1)=>{if(!convFn)return{conv:null,ok:!1};try{const r=await convFn(h,"GetConversation",{conversationId:convIdFor(low)}),c=r?.conversation??r;return convMatchesId(c,low)?{conv:c,ok:!0}:{conv:null,ok:!1,bad:!0}}catch(err){if(isRetry(err))throw err;if(err?.connectCode==="not_found")return{conv:null,ok:!0,notFound:!0};if(isUnsupportedConvErr(err))return{conv:null,ok:!0,unsupported:!0};if(settle)return{conv:null,ok:!1};throw err}};
  const mkSnap=(c,t,l,te)=>({cs:c?.state?.runState,ts:t?.status,cm:convMs(c),tm:trajMs(t),sc:parseStepCount(t),ls:l.stepCount||0,tid:t?trajKeyId(te):null,...txSnap(low)});
  const trajKeyId=te=>te?.[1]?.trajectoryId||te?.[0]||convIdFor(low);
  const trajStable=(te1,te2)=>{const t1=te1?.[1],t2=te2?.[1];return!t1||!t2?!t1&&!t2:trajKeyId(te1)===trajKeyId(te2)&&parseStepCount(t1)===parseStepCount(t2)&&t1.status===t2.status&&trajMs(t1)===trajMs(t2)&&canonicalJson(t1.waitingSteps??null)===canonicalJson(t2.waitingSteps??null)};
  const staleObs=(o,s)=>o&&(o.a||o.w||hasExpectedRev&&o.r!=null&&o.r!==expectedRev||expectedUpdatedMs>0&&Math.max(o.cm||0,o.tm||0)>expectedUpdatedMs||hasNewActivitySinceClose(o,s)||hasNewActivitySinceClose(s,o));
  const forceBusy=(o,pg,lRev,matches)=>{const co=lastObserved.get(low);if(profileGen!==pg||co&&(co.a&&!co.w||o&&co.r!=null&&o.r!=null&&co.r!==o.r)||o?.r!=null&&lRev!==o.r||hasExpectedRev&&lRev!==expectedRev)return!0;if(matches){const curAsks=getAsks();if(!curAsks)return!0;let activeCnt=0;for(const v of curAsks.values())if(askActive(v,pg))activeCnt++;if(activeCnt!==matches.length)return!0;for(const m of matches){const cur=curAsks.get(m.stepIndex);const ev=askEvidence.get(evKeyOf(low,m.trajectoryId,m.stepIndex,m.fp));if(!askActive(cur,pg)||cur.id!==m.id||cur.trajectoryId!==m.trajectoryId||!cur.fp||cur.fp!==m.fp||ev?.withdrawn||(ev?.epoch||0)!==(cur.evEpoch||0))return!0}}return!1};
  chk();
  let closeToken=!idleRetire?acquireCloseLock(low):0,committed=!1;
  try{
    const hub=await getHub(!1);
    if(profileGen!==preProfile||!hubProfileMatches(hub,preBase)){
      if(hadProfile)errDesk("Desktop profile changed",profileCode);
      boundProfile=profileGen;boundBase=base;startGen=genOf(low);startCancel=cancelGenOf(low);
      if(!idleRetire)closeToken=acquireCloseLock(low);
    }
    const obs=profileGen===preProfile?preObs:lastObserved.get(low);
    chk();
    if(!hub){
      if(idleRetire)notRet("Antigravity Desktop is offline");
      if(force||obs?.a||obs?.w||waitingAsks.has(rawId)||waitingAsks.has(low))throw new Error("Antigravity Desktop is offline");
      if(!hasKnownLocalOwner(rawId,low)&&!closedSessions.has(low))errDesk("Unknown Antigravity desktop session","not_found");
      retireToken=commit({cm:obs?.cm??null,tm:obs?.tm??null,sc:obs?obs.sc:null,ls:obs?.ls??null,...txSnap(low)});
      committed=!0;
      return rt.sessionsChanged(0),{ok:!0};
    }
    if(force&&!wantIxs.length)errDesk("Desktop force close requires captured confirmation IDs","agent_busy");
    let liveSnap;
    const obsRes=await withHub(async h=>{
      if(profileGen!==boundProfile||!hubProfileMatches(h,boundBase))errDesk("Desktop profile changed",profileCode);
      const rc0=await readConv(h);chk();
      if(rc0.bad)errDesk("Desktop session unavailable",idleRetire?"not_retirable":"unavailable");
      let trajErr=null,trajs={};
      try{trajs=await summaries(h)}catch(err){if(idleRetire||force||!convFn||isRetry(err))throw err;trajErr=err}
      chk();
      const convObj=rc0.conv,wasActive=!!(obs?.a||obs?.w||waitingAsks.has(rawId)||waitingAsks.has(low));
      if(trajErr&&(wasActive||!TERMINAL_CONV.has(convObj?.state?.runState)))throw trajErr;
      const te=findTraj(trajs,rawId,low),hubCascadeId=te?.[0]||convIdFor(low),traj=te?.[1],listed=await readListedTranscript(low,!1);chk();
      const wp=await probeWaiting(h,hubCascadeId,traj,listed,!0,force||idleRetire);chk();
      invalidateCloseTraj(te,wp,listed,convObj);
      const snap=mkSnap(convObj,traj,listed,te),running=isRunningStatus(snap.cs,snap.ts)||wp.running,liveRev=Math.max(calcRev(listed,traj),wp.maxStep||0);
      if(idleRetire){
        const convTerm=!!convObj&&TERMINAL_CONV.has(convObj.state?.runState),trajTerm=!!traj&&TERMINAL_TRAJ.has(traj.status);
        const hasIdleTerm=traj?trajTerm&&(!convObj?.state?.runState||convTerm):convTerm;
        if(!hasIdleTerm||!wp.ok||isExcludedConv(convObj))notRet("Desktop session unavailable");
        if(running||wp.waiting)notRet("Desktop session active");
        if(expectedUpdatedMs>0&&(Math.max(snap.cm||0,snap.tm||0)>expectedUpdatedMs||(!obs||snap.cm==null&&snap.tm==null)&&snap.xm>expectedUpdatedMs)||hasExpectedRev&&liveRev!==expectedRev||staleObs(obs,snap)||staleObs(lastObserved.get(low),snap))notRet("Desktop session changed");
        // Revalidate conversation, trajectory, fresh native steps, and final conversation/trajectory state so mid-probe transitions cannot slip through.
        const rc2=await readConv(h);chk();
        const trajs2=await loadTrajs(h,!0);chk();
        const te2=findTraj(trajs2,rawId,low),conv2=rc2.conv,traj2=te2?.[1],hubCascadeId2=te2?.[0]||hubCascadeId;
        invalidateCloseTraj(te2,null,null,conv2);
        const convTerm2=!!conv2&&TERMINAL_CONV.has(conv2.state?.runState),trajTerm2=!!traj2&&TERMINAL_TRAJ.has(traj2.status);
        const hasIdleTerm2=traj2?trajTerm2&&(!conv2?.state?.runState||convTerm2):convTerm2;
        const rehydrated=!traj&&!!traj2&&wp.maxStep>0&&parseStepCount(traj2)===wp.maxStep&&(snap.cm==null||trajMs(traj2)==null||trajMs(traj2)<=snap.cm);
        const baseSnap=rehydrated?{...snap,ts:traj2.status,tm:trajMs(traj2),sc:parseStepCount(traj2),tid:trajKeyId(te2)}:snap;
        const rehydratedOk=rehydrated&&(expectedUpdatedMs<=0||Math.max(baseSnap.cm||0,baseSnap.tm||0)<=expectedUpdatedMs)&&(!hasExpectedRev||Math.max(calcRev(listed,traj2),wp.maxStep||0)===expectedRev)&&!staleObs(obs,baseSnap);
        if(rc2.bad||rc2.notFound||(convObj&&!conv2)||isExcludedConv(conv2)||hasBadTrajMeta(traj2)||!(trajStable(te,te2)||rehydratedOk)||!hasIdleTerm2||hasWaitingSummaryOf(traj2)||isRunningStatus(conv2?.state?.runState,traj2?.status)||convMs(conv2)!==snap.cm||staleObs(lastObserved.get(low),baseSnap))notRet("Desktop session changed");
        const listed2=await readListedTranscript(low,!1);chk();
        const wp2=await probeWaiting(h,hubCascadeId2,traj2,listed2,!0,!0);chk();
        invalidateCloseTraj(te2,wp2,listed2,conv2);
        const snap2=mkSnap(conv2,traj2,listed2,te2),liveRev2=Math.max(calcRev(listed2,traj2),wp2.maxStep||0);
        if(!wp2.ok||wp2.running||wp2.waiting||liveRev2!==liveRev||hasNewActivitySinceClose(baseSnap,snap2))notRet("Desktop session changed");
        const trajs3=await loadTrajs(h,!0);chk();
        const te3=findTraj(trajs3,rawId,low),traj3=te3?.[1];
        invalidateCloseTraj(te3,wp2,listed2,conv2);
        const rc3=await readConv(h);chk();
        const conv3=rc3.conv,convTerm3=!!conv3&&TERMINAL_CONV.has(conv3.state?.runState),trajTerm3=!!traj3&&TERMINAL_TRAJ.has(traj3.status);
        const hasIdleTerm3=traj3?trajTerm3&&(!conv3?.state?.runState||convTerm3):convTerm3;
        if(rc3.bad||rc3.notFound||(convFn&&!rc3.ok)||(convObj&&!conv3)||isExcludedConv(conv3)||hasBadTrajMeta(traj3)||!trajStable(te2,te3)||!hasIdleTerm3||hasWaitingSummaryOf(traj3)||isRunningStatus(conv3?.state?.runState,traj3?.status)||convMs(conv3)!==snap.cm||staleObs(lastObserved.get(low),baseSnap))notRet("Desktop session changed");
        return{needCancel:!1,liveSnap:baseSnap,obsProfile:boundProfile,obsBase:boundBase};
      }
      if(wp.err)throw wp.err;
      if(!wp.ok)errDesk("Desktop session unavailable",force?"agent_busy":"unavailable");
      if(wasActive&&!running&&!wp.waiting&&!isWaitingTrajStatus(snap.ts)&&!(hasAffirmativeTerminal(convObj?.state?.runState,traj)||!traj&&rc0.notFound===!0))errDesk("Desktop session unavailable","unavailable");
      if(!(traj||convObj)&&!hasKnownLocalOwner(rawId,low)&&!closedSessions.has(low))errDesk("Unknown Antigravity desktop session","not_found");
      let forceMatches=null;
      if(force){
        chk();
        const liveTrajId=traj?.trajectoryId||hubCascadeId,asks=getAsks();
        const hasSumWaits=t=>isArr(t?.waitingSteps)&&t.waitingSteps.length>0;
        const validForceStatus=st=>!st||isWaitingTrajStatus(st);
        const checkSumWaits=ws=>{const seen=new Set;for(const r of ws){const s=unwrapStep(r),wix=stepIdxStrict(r,-1),p=waitingStep(s)?desktopCard(s):null;if(!isValidStep(r)||!waitingStep(s)||wix<0||seen.has(wix)||!wp.waitIdx.has(wix)||!p||promptFingerprint(p)!==wp.waitFp.get(wix))return!1;seen.add(wix)}return seen.size===wp.waitIdx.size};
        if(!(traj||convObj)||isExcludedConv(convObj)||running||!wp.waiting||!wp.waitIdx.size||!asks?.size||!validForceStatus(traj?.status)||(hasSumWaits(traj)&&!checkSumWaits(traj.waitingSteps)))errDesk("Desktop session not waiting","agent_busy");
        forceMatches=[];
        for(const ix of wp.waitIdx){
          const a=asks.get(ix),liveFp=wp.waitFp.get(ix);
          const ev=a?askEvidence.get(evKeyOf(low,a.trajectoryId,ix,a.fp)):null;
          const needIndexed=!!(a?.obsIndexedHit||ev?.obsIndexedHit);
          if(!askActive(a,boundProfile)||a.trajectoryId!==liveTrajId||!a.fp||liveFp!==a.fp||!wantIxs.includes(a.id)||ev?.withdrawn||(ev?.epoch||0)!==(a.evEpoch||0))errDesk("Desktop session not waiting","agent_busy");
          if(needIndexed&&!sumHasIndexed(traj,ix,a.fp)){if(ev)ev.withdrawn=!0;a.controller.abort();asks.delete(ix);bumpCancelGen(low);errDesk("Desktop session not waiting","agent_busy")}
          forceMatches.push({stepIndex:ix,id:a.id,trajectoryId:a.trajectoryId,fp:a.fp,needIndexed});
        }
        if(!wantIxs.every(id=>forceMatches.some(m=>m.id===id)))errDesk("Desktop session not waiting","agent_busy");
        if(forceBusy(obs,boundProfile,liveRev,forceMatches))errDesk("Desktop session not waiting","agent_busy");
        // Revalidate conversation first, then trajectory, indexed evidence, and native steps so mid-GetConversation changes cannot cancel stale work.
        const rc2=await readConv(h);chk();
        if(rc2.bad||rc2.notFound||(convFn&&!rc2.ok)||(convObj&&!rc2.conv)||isExcludedConv(rc2.conv)||isRunningStatus(rc2.conv?.state?.runState,void 0)||convMs(rc2.conv)!==snap.cm)errDesk("Desktop session not waiting","agent_busy");
        const trajs2=await loadTrajs(h,!0);chk();
        const te2=findTraj(trajs2,rawId,low),traj2=te2?.[1],trajId2=traj2?.trajectoryId||te2?.[0]||convIdFor(low);
        if(invalidateCloseTraj(te2,null,null,rc2.conv))errDesk("Desktop session not waiting","agent_busy");
        let w2Bad=!1;
        if(!traj2||hasBadTrajMeta(traj2)||trajId2!==liveTrajId||parseStepCount(traj2)!==parseStepCount(traj)||trajMs(traj2)!==trajMs(traj)||traj2.status!==traj?.status||!validForceStatus(traj2.status)||TERMINAL_TRAJ.has(traj2.status)||isRunningStatus(rc2.conv?.state?.runState,traj2.status))w2Bad=!0;
        if(!w2Bad)for(const m of forceMatches)if(m.needIndexed&&!sumHasIndexed(traj2,m.stepIndex,m.fp)){const ev=askEvidence.get(evKeyOf(low,m.trajectoryId,m.stepIndex,m.fp));if(ev)ev.withdrawn=!0;const cur=asks.get(m.stepIndex);if(cur){cur.controller.abort();asks.delete(m.stepIndex)}bumpCancelGen(low);w2Bad=!0}
        if(!w2Bad&&(hasSumWaits(traj2)?!checkSumWaits(traj2.waitingSteps):hasSumWaits(traj)))w2Bad=!0;
        if(!w2Bad){
          const wp2=await probeWaiting(h,hubCascadeId,traj2,listed,!0,!0);chk();
          if(invalidateCloseTraj(te2,wp2,listed,rc2.conv))w2Bad=!0;
          if(!w2Bad&&(!wp2.ok||wp2.running||!wp2.waiting||wp2.waitIdx.size!==wp.waitIdx.size))w2Bad=!0;
          if(!w2Bad)for(const ix of wp.waitIdx)if(!wp2.waitIdx.has(ix)||wp2.waitFp.get(ix)!==wp.waitFp.get(ix))w2Bad=!0;
          if(!w2Bad){
            const trajs3=await loadTrajs(h,!0);chk();
            const rc3=await readConv(h);chk();
            const te3=findTraj(trajs3,rawId,low),traj3=te3?.[1];
            if(invalidateCloseTraj(te3,wp2,listed,rc3.conv))w2Bad=!0;
            if(!w2Bad&&(rc3.bad||rc3.notFound||(convFn&&!rc3.ok)||(convObj&&!rc3.conv)||isExcludedConv(rc3.conv)||convMs(rc3.conv)!==snap.cm||!traj3||hasBadTrajMeta(traj3)||!trajStable(te2,te3)||!validForceStatus(traj3.status)||TERMINAL_TRAJ.has(traj3.status)||isRunningStatus(rc3.conv?.state?.runState,traj3.status)))w2Bad=!0;
            if(!w2Bad)for(const m of forceMatches)if(m.needIndexed&&!sumHasIndexed(traj3,m.stepIndex,m.fp))w2Bad=!0;
          }
        }
        if(w2Bad||forceBusy(obs,boundProfile,liveRev,forceMatches))errDesk("Desktop session not waiting","agent_busy");
      }
      const waitCancel=isWaitingTrajStatus(snap.ts);
      return{hub:h,hubCascadeId,needCancel:(running||wp.waiting||waitCancel)&&!!(traj||convObj),liveSnap:snap,liveRev,forceMatches,obsProfile:boundProfile,obsBase:boundBase};
    },{pinProfile:!0,profileErrCode:profileCode,pin:{hadProfile:!0,pGen:boundProfile,pBase:boundBase}});
    liveSnap=obsRes.liveSnap;
    if(obsRes.needCancel){
      chk();
      if(profileGen!==obsRes.obsProfile||!hubProfileMatches(obsRes.hub,obsRes.obsBase))errDesk("Desktop profile changed",force?"agent_busy":"cancelled");
      if(force&&forceBusy(obs,obsRes.obsProfile,obsRes.liveRev,obsRes.forceMatches))errDesk("Desktop session not waiting","agent_busy");
      preCancel=!1;
      bumpCancelGen(low);
      await call(obsRes.hub,"CancelCascadeInvocation",{cascadeId:obsRes.hubCascadeId});chk();
      const deadline=Date.now()+Math.max(0,interruptTimeoutMs);
      let settled=!1;
      for(;;){
        const res=await withHub(async sh=>{
          if(profileGen!==obsRes.obsProfile||!hubProfileMatches(sh,obsRes.obsBase))return{stop:!0};
          const postTrajs=await loadTrajs(sh,!0).catch(err=>{if(isRetry(err))throw err;return null});chk();
          const trajOk=postTrajs!==null,postTe=postTrajs?findTraj(postTrajs,rawId,low):void 0,postTraj=postTe?.[1];
          const rc=await readConv(sh,!0);chk();
          if(rc.bad)return{stop:!0};
          const postConv=rc.ok?rc.conv:null,listed=await readListedTranscript(low,!1);chk();
          const postConvTerm=!!postConv&&TERMINAL_CONV.has(postConv.state?.runState),postTrajTerm=!!postTraj&&TERMINAL_TRAJ.has(postTraj.status);
          const hasTerm=postTraj?postTrajTerm&&(!postConv?.state?.runState||postConvTerm):postConvTerm||rc.notFound===!0;
          const pw=postTraj?await probeWaiting(sh,obsRes.hubCascadeId,postTraj,listed,!0,!0):{ok:trajOk&&hasTerm,waiting:!1,running:!1,maxStep:0,waitIdx:new Set};chk();
          let settledNow=trajOk&&(!convFn||rc.ok)&&hasTerm&&pw.ok&&!pw.waiting&&!pw.running&&!isRunningStatus(postConv?.state?.runState,postTraj?.status);
          if(settledNow){
            const rc2=await readConv(sh,!0);chk();
            const postTrajs2=await loadTrajs(sh,!0).catch(err=>{if(isRetry(err))throw err;return null});chk();
            const postTe2=postTrajs2?findTraj(postTrajs2,rawId,low):void 0,postTraj2=postTe2?.[1],postConv2=rc2.ok?rc2.conv:null;
            const pConvTerm2=!!postConv2&&TERMINAL_CONV.has(postConv2.state?.runState),pTrajTerm2=!!postTraj2&&TERMINAL_TRAJ.has(postTraj2.status);
            const hasTerm2=postTraj2?pTrajTerm2&&(!postConv2?.state?.runState||pConvTerm2):pConvTerm2||rc2.notFound===!0;
            if(!postTrajs2||rc2.bad||(convFn&&!rc2.ok)||hasBadTrajMeta(postTraj2)||!trajStable(postTe,postTe2)||!hasTerm2||isRunningStatus(postConv2?.state?.runState,postTraj2?.status)||convMs(postConv2)!==convMs(postConv))settledNow=!1;
            else if(postTraj2){
              const listed2=await readListedTranscript(low,!1);chk();
              const pw2=await probeWaiting(sh,obsRes.hubCascadeId,postTraj2,listed2,!0,!0);chk();
              if(!pw2.ok||pw2.waiting||pw2.running||(listed2.stepCount||0)!==(listed.stepCount||0))settledNow=!1;
              else{
                const rc3=await readConv(sh,!0);chk();
                const postConv3=rc3.ok?rc3.conv:null;
                if(rc3.bad||(convFn&&!rc3.ok)||isRunningStatus(postConv3?.state?.runState,postTraj2?.status)||(postConv3?.state?.runState&&!TERMINAL_CONV.has(postConv3.state.runState))||convMs(postConv3)!==convMs(postConv))settledNow=!1;
              }
            }
          }
          return settledNow?{settled:!0,post:mkSnap(postConv,postTraj,listed,postTe)}:{settled:!1};
        },{allowOffline:!0}).catch(err=>{if(err instanceof RpcError||signal?.aborted)throw err;return{settled:!1}});
        if(res?.stop)break;
        if(res?.settled){
          const post=res.post;
          liveSnap={...post,cm:maxNull(liveSnap.cm,post.cm),tm:maxNull(liveSnap.tm,post.tm),sc:maxNull(liveSnap.sc,post.sc),ls:Math.max(liveSnap.ls,post.ls)};
          settled=!0;break;
        }
        if(Date.now()>=deadline)break;
        await delay(Math.min(interruptPollMs,Math.max(1,deadline-Date.now())),void 0,{signal}).catch(()=>{});
        chk();
      }
      if(!settled)errDesk("Desktop session did not stop","not_stopped");
    }
    chk();
    if(idleRetire&&staleObs(lastObserved.get(low),liveSnap))notRet("Desktop session changed");
    retireToken=commit({cm:maxNull(obs?.cm,liveSnap.cm),tm:maxNull(obs?.tm,liveSnap.tm),sc:maxNull(obs?.sc,liveSnap.sc),ls:liveSnap.ls>0?liveSnap.ls:obs?.ls??null,tid:liveSnap.tid??null,xm:liveSnap.xm,xk:liveSnap.xk});
    committed=!0;
  }catch(err){if(idleRetire&&!(err instanceof RpcError))notRet("Desktop session unavailable");throw err}finally{
    if(closeToken&&releaseCloseLock(low,closeToken)&&!committed&&!isClosing(low)&&closingDirty.delete(low))rt.sessionsChanged(0)
  }
  return closingDirty.delete(low),rt.sessionsChanged(0),{ok:!0,...retireToken?{retirement_token:retireToken}:{}};
  },signal);
},
async verifySession(params){
  const input=trim(params?.session_id||params?.raw_id),po=params?.probe_owner===!0,stripped=input.startsWith(prefix)?input.slice(prefix.length):input,rawId=stripped.toLowerCase(),sessionId=prefix+rawId;
  const out=(a,e,v)=>a?{active:!0,...po?{exists:!0,verified:!0}:{},session_id:sessionId}:po?{active:!1,exists:e,verified:v,...e?{session_id:sessionId}:{}}:{active:!1};
  if(!uuid.test(stripped))return out(!1,!1,!0);
  const hadProfile=profileDiscovered,preProfile=profileGen,preBase=base;
  let startProfile=preProfile,startGen=genOf(rawId);
  const stale=()=>profileGen!==startProfile||genOf(rawId)!==startGen;
  if(!convFn&&!po&&archivedIds.has(rawId))return{active:!1};
  const checkClosed=(conv,traj)=>{const closed=closedSessions.get(rawId);if(!closed)return !0;const hw=hasWaitingSummaryOf(traj);const cur={cs:conv?.state?.runState,ts:traj?.status,hw,cm:convMs(conv),tm:trajMs(traj),sc:parseStepCount(traj),...txSnap(rawId)};return hasNewActivitySinceClose(closed,cur)?(bumpGen(rawId),closedSessions.delete(rawId),resumeWatchIfSubscribed(sessionId),!0):(backfillClosed(closed,cur),!1)};
  return await withHub(async hub=>{
    if(hadProfile&&(profileGen!==preProfile||!hubProfileMatches(hub,preBase)))return out(!1,!1,!1);
    startProfile=profileGen;startGen=genOf(rawId);
    const profSwitched=()=>profileGen!==startProfile||!hubProfileMatches(hub,base);
    if(convFn){
      let res;try{res=await convFn(hub,"GetConversation",{conversationId:convIdFor(rawId)})}catch(err){if(isRetry(err))throw err;if(profSwitched())return out(!1,!1,!1);return po||stale()||verifiedActive.delete(rawId),out(!1,!1,err?.connectCode==="not_found")}
      if(profSwitched())return out(!1,!1,!1);
      const conv=res?.conversation??res;
      if(!convMatchesId(conv,rawId))return po||stale()||verifiedActive.delete(rawId),out(!1,!1,!1);
      if(isDeletedOrProbe(conv))return po||stale()||(archivedIds.add(rawId),clearSessionTracking(rawId,rawId),await rt.listNow().catch(()=>{})),out(!1,!1,!0);
      if(po)return out(conv?.annotations?.archived!==!0&&!closedSessions.has(rawId),!0,!0);
      if(stale())return out(!1,!0,!0);
      dropExclude(conv.id,rawId);setConvId(rawId,conv.id);
      if(conv?.annotations?.archived===!0)return archivedIds.add(rawId),clearSessionTracking(rawId,rawId),await rt.listNow().catch(()=>{}),out(!1,!0,!0);
      const wasArch=archivedIds.delete(rawId);
      if(closedSessions.has(rawId)){const trajs=await loadTrajs(hub).catch(()=>({}));if(profSwitched())return out(!1,!1,!1);if(stale()||!checkClosed(conv,findTraj(trajs,rawId,rawId)?.[1]))return out(!1,!0,!0)}
      if(stale())return out(!1,!0,!0);
      if(wasArch)resumeWatchIfSubscribed(sessionId);
      setBounded(verifiedActive,rawId,{at:Date.now(),conv},64);await rt.listNow();
      return stale()?out(!1,!0,!0):out(!0,!0,!0);
    }
    let trajs;try{trajs=await summaries(hub)}catch(err){if(isRetry(err))throw err;return out(!1,!1,!1)}
    if(profSwitched())return out(!1,!1,!1);
    const te=findTraj(trajs,rawId,rawId);
    if(!te)return po||stale()||verifiedActive.delete(rawId),out(!1,!1,!0);
    if(po)return out(!archivedIds.has(rawId)&&!closedSessions.has(rawId),!0,!0);
    if(stale()||archivedIds.has(rawId)||!checkClosed(null,te[1]))return out(!1,!0,!0);
    return await rt.listNow(),stale()?out(!1,!0,!0):out(!0,!0,!0);
  },{allowOffline:!0})??out(!1,!1,!1);
},
async resolveCall(params) {
  const kind = trim(params?.kind);
  const toolName = trim(params?.tool_name);
  const wantHash = trim(params?.args_sha256).toLowerCase();
  const none = { session_id: "", matches: 0 };
  if (!toolName || (kind !== "mcp" && kind !== "cli") || profileUnpublished) return none;
  return await withHub(async (hub, pGen, pBase) => {
    const okP = () => !profileUnpublished && profileGen === pGen && hubProfileMatches(hub, pBase);
    if (!okP()) return none;
    const trajs = await loadTrajs(hub);
    if (!okP()) return none;
    const [trajByLow, trajKeyByLow] = indexTrajs(trajs)
    const candidates = new Map(), excluded = new Set(archivedIds)
    if (convFn) {
      try {
        const convs = await listAllConversations(hub, { pages: 1 });
        if (!okP()) return none;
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
          setConvId(id, conv.id);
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
    if (candidates.size === 0) return none;
    const matched = [];
    await Promise.all([...candidates.entries()].map(async ([id, entry]) => {
      const totalSteps = Math.max(Number(entry.traj?.stepCount) || 0, 0);
      const stepOffset = Math.max(0, totalSteps - 16);
      try {
        const res = await fetchTrajSteps(hub, entry.rawId, stepOffset);
        const steps = Array.isArray(res?.steps) ? res.steps : [];
        if (steps.some(step => stepMatchesCall(step, kind, toolName, wantHash))) {
          matched.push({ id, entry });
        }
      } catch {}
    }));
    if (!okP()) return none;
    if (matched.length !== 1) return { session_id: "", matches: matched.length };
    const winner = matched[0];
    if (winner.entry.conv) {
      setBounded(verifiedActive, winner.id, { at: Date.now(), conv: winner.entry.conv }, 64);
    }
    await rt.listNow();
    if (!okP()) return none;
    return { session_id: prefix + winner.id, matches: 1 };
  }, { allowOffline: true, pinProfile: true }).catch(() => none) ?? none;
}},{runtime:runtimeId,agent:agentId,name:displayName,launcher:launcherName,reversibleClose:!0,probeOwner:!0,beforeHello:async()=>{dir===void 0&&await getHub(!1).catch(()=>{})},get dataDir(){return helloDataDir=base,base},...instance?{instance}:{},...initialLauncher.model?{launcherModel:initialLauncher.model}:{},launchers:[initialLauncher],socketPath,log,onHub(connected){connected&&!stopped&&rt.sessionsChanged(0)},...refreshMs!==void 0?{refreshMs}:{}});const baseStop=rt.stop.bind(rt);return rt.stop=()=>{stopped=!0,lastReportedHostPid=0,askEvidence.clear(),verifiedActive.clear(),convIds.clear(),archivedIds.clear(),closedSessions.clear(),closingSessions.clear(),closingDirty.clear(),pendingUnarchive.clear(),lastObserved.clear(),lifecycleGen.clear(),closeArchGen.clear(),cancelGen.clear(),watchSubscribed.clear(),stopWorkingPoll();clearAllWaiting();summaryStore.close();desktopErrors.clear();listedTranscriptCache.clear();convExcludeCache.clear();for(const id of[...watched.keys()])clearWatched(id);return baseStop()},rt}export{findHub,conversationRpc,createDesktopRuntime,extractModelEntries,resolveModel,rpc};
