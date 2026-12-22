import{backgroundStart,priorBackgroundNotice}from"./background.js";import{assistantPreview}from"../../runtime-sdk/lib/assistant-preview.js";import{CONTEXT_NAMES,CONTEXT_PATTERN,CONTEXT_TAG_RE,MCP_SERVER_NAMES,findViewErrorsSpans,hasContextKind,scanContextTags,stripSnapshotBlocks}from"../../runtime-sdk/lib/compat.js";import{appendFileSync,closeSync,constants,existsSync,lstatSync,openSync,readFileSync,readSync,renameSync,rmSync,statSync,writeFileSync}from"node:fs";import{lstat as lstatAsync,open as openAsync,readFile as readFileAsync,stat as statAsync}from"node:fs/promises";import{createHash}from"node:crypto";import{dirname,join,sep}from"node:path";import{appToolName,clipInput,clipTo,isPagePrompt,light,PAGE_TEXT,snippet}from"../../runtime-sdk/index.js";import{isInlineMediaBudgetError,isInterruptedErrorStep,isInterruptedErrorText}from"./errors.js";import{isImageReference,localMediaPath}from"./media.js";import{cleanAssistantText}from"./file-links.js";const RUNTIME="agy",LABEL="Antigravity",PREFIX="agy-",STEP_IDENTITY=Symbol("persona.agy.stepIdentity"),IMMUTABLE_STEPS=Symbol("persona.agy.immutableSteps"),LIVE_TOOL_USE_ID=Symbol("persona.agy.liveToolUseId");function completedReply(step){return!!(step?.type==="PLANNER_RESPONSE"&&isDoneAgyStatus(step.status)&&typeof step.content=="string"&&step.content.trim()&&!step.tool_calls?.length&&!step.error&&!isPlannerErrorStep(step))}function stepIdentity(step,branch=""){const birth=typeof step.created_at=="string"?step.created_at:"";return birth||branch?createHash("sha256").update(birth).update(`
`).update(branch).digest("hex").slice(0,20):""}function renderedStepShape(step){const shape={created_at:step?.created_at,type:step?.type,source:step?.source,content:step?.content,thinking:step?.thinking,error:step?.error,client_msg_id:step?.client_msg_id,media:step?.media,steered:step?.steered,prompt_notice:step?.prompt_notice,local_notice:step?.local_notice};if(Array.isArray(step?.tool_calls))shape.tool_calls=step.tool_calls.map(call=>call&&typeof call==="object"?{name:call.name,args:call.args}:call);return JSON.stringify(shape)}
function isSafeStepUpdate(previous,step){return step?.type==="GENERIC"&&!previous?.media?.length&&!step?.media?.length||renderedStepShape(previous)===renderedStepShape(step)}
const WAKE_RECEIPTS=".persona-observed-wakes",HANDOFF_RECEIPTS=".persona-handoff-ids.json",OBSERVED_WAKE=Symbol("persona.agy.observedWake"),isObservedWake=step=>!!step?.[OBSERVED_WAKE],volatileWakes=new Map,MAX_VOLATILE_WAKE_DIRS=128,MAX_VOLATILE_WAKE_LINKS=256,handoffCache=new Map,volatileHandoffs=new Map,MAX_HANDOFF_DIRS=128,MAX_HANDOFF_ENTRIES=512;let volatileWakeSeq=0,volatileHandoffSeq=0;
function copyStepSymbols(from,to){if(!from||!to||typeof to!="object")return to;const id=from[STEP_IDENTITY];id!==void 0&&Object.defineProperty(to,STEP_IDENTITY,{value:id});from[OBSERVED_WAKE]&&Object.defineProperty(to,OBSERVED_WAKE,{value:!0});return to}
function handoffReceiptKey(index,type,createdAt,branch){return`${index??""}|${type||""}|${createdAt||""}|${branch||""}`}
function handoffCacheSet(brainDir,entry){for(handoffCache.delete(brainDir),handoffCache.set(brainDir,entry);handoffCache.size>MAX_HANDOFF_DIRS;)handoffCache.delete(handoffCache.keys().next().value)}
function parseHandoffMap(raw){const map=new Map;if(!raw||typeof raw!="object")return map;for(const[k,v]of Object.entries(raw))typeof v=="string"&&map.set(k,v);return map}
function trimHandoffMap(map){for(;map.size>MAX_HANDOFF_ENTRIES;)map.delete(map.keys().next().value)}
function readHandoffState(brainDir){if(!brainDir)return{version:"",map:null};const file=join(brainDir,HANDOFF_RECEIPTS);let info;try{info=lstatSync(file,{bigint:!0,throwIfNoEntry:!1})}catch{}const vol=volatileHandoffs.get(brainDir),fileKey=info?.isFile()?fileStatKey(info):"",version=fileKey||(vol?`v:${vol.ver}`:"");if(!fileKey&&!vol)return{version:"",map:null};const cached=handoffCache.get(brainDir);if(cached&&cached.fileKey===fileKey&&cached.volVer===(vol?.ver??0))return handoffCacheSet(brainDir,cached),{version,map:cached.map};let map=new Map;if(fileKey)try{const parsed=JSON.parse(readFileSync(file,"utf8"));map=parseHandoffMap(parsed)}catch{}if(vol)for(const[k,v]of vol.map)map.delete(k),map.set(k,v);trimHandoffMap(map);const entry={fileKey,volVer:vol?.ver??0,map};return handoffCacheSet(brainDir,entry),{version,map}}
function handoffReceiptVersion(brainDir){if(!brainDir)return"";const file=join(brainDir,HANDOFF_RECEIPTS);let info;try{info=lstatSync(file,{bigint:!0,throwIfNoEntry:!1})}catch{}const vol=volatileHandoffs.get(brainDir);return info?.isFile()?fileStatKey(info):vol?`v:${vol.ver}`:""}
function rememberHandoffIdentities(brainDir,entries){if(!brainDir||!entries?.length)return!1;const cur=readHandoffState(brainDir),merged=new Map(cur.map||[]);for(const[k,v]of entries)typeof k=="string"&&typeof v=="string"&&(merged.delete(k),merged.set(k,v));trimHandoffMap(merged);const target=join(brainDir,HANDOFF_RECEIPTS),tmp=`${target}.${process.pid}.${++volatileHandoffSeq}.tmp`;try{if(lstatSync(brainDir).isDirectory()){writeFileSync(tmp,JSON.stringify(Object.fromEntries(merged)),{flag:constants.O_WRONLY|constants.O_CREAT|constants.O_TRUNC|constants.O_NOFOLLOW,mode:384}),renameSync(tmp,target),volatileHandoffs.delete(brainDir),handoffCache.delete(brainDir);return!0}}catch{try{rmSync(tmp,{force:!0})}catch{}}let vol=volatileHandoffs.get(brainDir);vol?volatileHandoffs.delete(brainDir):vol={map:new Map,ver:0};for(;volatileHandoffs.size>=MAX_HANDOFF_DIRS;)volatileHandoffs.delete(volatileHandoffs.keys().next().value);for(const[k,v]of entries)typeof k=="string"&&typeof v=="string"&&(vol.map.delete(k),vol.map.set(k,v));trimHandoffMap(vol.map),vol.ver=++volatileHandoffSeq,volatileHandoffs.set(brainDir,vol),handoffCache.delete(brainDir);return!1}
function applyHandoffIdentities(steps,branch,brainDir,stepOffset=0){if(!brainDir||!steps?.length)return steps;const{map}=readHandoffState(brainDir);if(!map?.size)return steps;let out=null;for(let i=0;i<steps.length;i++){const step=steps[i];if(!step||typeof step!="object")continue;const key=handoffReceiptKey(typeof step.step_index=="number"?step.step_index:stepOffset+i,step.type,step.created_at,branch),adopted=map.get(key);if(adopted===void 0)continue;const current=step[STEP_IDENTITY]??"";if(current===adopted)continue;out||(out=steps.slice());const clone={...step};step[OBSERVED_WAKE]&&Object.defineProperty(clone,OBSERVED_WAKE,{value:!0}),Object.defineProperty(clone,STEP_IDENTITY,{value:adopted}),out[i]=clone}return out&&steps[IMMUTABLE_STEPS]&&Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),out||steps}function modelWork(step){return step?.type==="PLANNER_RESPONSE"&&(step.content?.trim?.()||step.thinking?.trim?.()||step.tool_calls?.length)||step?.type==="GENERIC"||step?.type==="ERROR_MESSAGE"&&!isInterruptedErrorStep(step)}function explicitOwner(step){return step?.type==="USER_INPUT"&&(!step.source||step.source==="USER_EXPLICIT")}function wakeStepKey(step){const identity=step[STEP_IDENTITY]??stepIdentity(step);return createHash("sha256").update([step.step_index,step.type,identity,step.created_at?"":step.content||""].join(`
`)).digest("hex").slice(0,20)}function wakeLink(previous,next){return wakeStepKey(previous)+" "+wakeStepKey(next)}function rememberObservedWake(brainDir,steps,first){if(steps.slice(first).some(explicitOwner))return;const before=steps.slice(0,first).findLastIndex(step=>modelWork(step)||explicitOwner(step));if(before<0||!completedReply(steps[before]))return;const resumed=steps.findIndex((step,index)=>index>=first&&modelWork(step));if(resumed<0||steps[resumed][OBSERVED_WAKE]||steps.slice(before+1,resumed).some(step=>step?.type==="SYSTEM_MESSAGE"||step?.type==="CORTEX_STEP_TYPE_SYSTEM_MESSAGE"))return;const link=wakeLink(steps[before],steps[resumed]);try{if(lstatSync(brainDir).isDirectory()){appendFileSync(join(brainDir,WAKE_RECEIPTS),link+`
`,{flag:constants.O_APPEND|constants.O_WRONLY|constants.O_CREAT|constants.O_NOFOLLOW,mode:384});return}}catch{}let links=volatileWakes.get(brainDir);if(links)volatileWakes.delete(brainDir);else{for(;volatileWakes.size>=MAX_VOLATILE_WAKE_DIRS;)volatileWakes.delete(volatileWakes.keys().next().value);links=new Set}for(volatileWakes.set(brainDir,links),links.delete(link),links.add(link),links.ver=++volatileWakeSeq;links.size>MAX_VOLATILE_WAKE_LINKS;)links.delete(links.keys().next().value)}function applyWakeReceipts(steps,links){let previous;const applied=[];let out=null;for(let i=0;i<steps.length;i++){const step=steps[i];if(explicitOwner(step)&&(previous=void 0),!!modelWork(step)){if(previous){const link=wakeLink(previous,step);if(links.has(link)){out||(out=steps.slice());const clone={...step},identity=step[STEP_IDENTITY];identity!==void 0&&Object.defineProperty(clone,STEP_IDENTITY,{value:identity}),Object.defineProperty(clone,OBSERVED_WAKE,{value:!0}),out[i]=clone,applied.push(link)}}previous=completedReply(step)?step:void 0}}return out&&Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{steps:out||steps,witness:applied.length?createHash("sha256").update(applied.join(`
`)).digest("hex").slice(0,20):""}}const OWN_TOOLS={run_command:"Bash",view_file:"Read",read_file:"Read",write_to_file:"Write",write_file:"Write",replace_file_content:"Edit",multi_replace_file_content:"MultiEdit",edit_file:"Edit",notebook_edit:"NotebookEdit",grep_search:"Grep",find_by_name:"Glob",search_web:"WebSearch",read_url_content:"WebFetch",ask_question:"AskUserQuestion",exit_plan_mode:"ExitPlanMode",invoke_subagent:"Agent"};function toPersonaId(rawId){const s=String(rawId??"").trim();return s?s.startsWith(PREFIX)?s:`${PREFIX}${s}`:""}function toAgyId(personaId){const s=String(personaId??"").trim();return s.startsWith(PREFIX)?s.slice(PREFIX.length):s}const AGY_TRUNCATED_RE=/<truncated \d+ bytes>/;function attachedImagePaths(text){const paths=new Set;for(const[,body]of text.matchAll(/<attached_images>([\s\S]*?)<\/attached_images>/g))for(const path of body.split(`
`))path.trim()&&paths.add(localMediaPath(path.trim()));return paths}const PERSONA_MCP_TOOL_RE=new RegExp(`^(?:Run +)?(?:mcp_(?:${MCP_SERVER_NAMES.join("|")})_(?!a2a_)(?:[0-9a-fA-F]{8,16}_)?([a-z][a-z0-9_]*)|mcp\\((?:${MCP_SERVER_NAMES.join("|")})(?:_[0-9a-fA-F]{8,16})?\\/([a-z][a-z0-9_]*)\\))$`),PERSONA_MCP_SERVER_RE=/^persona(?:_[0-9a-fA-F]{8,16})?$/,BARE_TOOL_NAME_RE=/^[a-z][a-z0-9_]*$/;function stripDefaultApi(n){return typeof n=="string"?n.trim().replace(/^default_api:/,""):""}function mapToolName(name){if(typeof name=="string"){const t=name.trim(),m=PERSONA_MCP_TOOL_RE.exec(t);if(m)return`mcp__persona__${m[1]||m[2]}`;const b=stripDefaultApi(t);if(b!==t){if(b.startsWith("mcp")){const bm=PERSONA_MCP_TOOL_RE.exec(b);if(bm)return`mcp__persona__${bm[1]||bm[2]}`}const r=appToolName(b,OWN_TOOLS);if(r!==b)return r}}return appToolName(name,OWN_TOOLS)}function isPlainObj(v){if(!v||typeof v!="object")return!1;const p=Object.getPrototypeOf(v);return p===Object.prototype||p===null}function own(o,k){return isPlainObj(o)&&Object.hasOwn(o,k)?o[k]:void 0}const FOLD_CALL_TOOLS=new Set(["mcp__persona__persona_call","mcp__persona__persona_tool_call"]);function isCallMcpToolName(name){if(typeof name!="string")return!1;const n=name.trim();return n==="call_mcp_tool"||n==="default_api:call_mcp_tool"}function unwrapPersonaCall(mapped,args){if(!FOLD_CALL_TOOLS.has(mapped)||!isPlainObj(args))return null;const rawTarget=own(args,"name"),target=typeof rawTarget=="string"?rawTarget.trim():"",innerArgs=own(args,"arguments");if(!BARE_TOOL_NAME_RE.test(target)||FOLD_CALL_TOOLS.has(`mcp__persona__${target}`)||innerArgs!==void 0&&innerArgs!==null&&!isPlainObj(innerArgs))return null;return{toolName:`mcp__persona__${target}`,toolInput:clipInput(innerArgs||{})}}function unwrapCallMcpArgs(args){const s=own(args,"ServerName");if(typeof s!="string"||!PERSONA_MCP_SERVER_RE.test(s))return null;const t=own(args,"ToolName");if(typeof t!="string"||!BARE_TOOL_NAME_RE.test(t))return null;const rawArgs=own(args,"Arguments");if(rawArgs!==void 0&&rawArgs!==null&&!isPlainObj(rawArgs))return null;const directName=`mcp__persona__${t}`,mcpArgs=rawArgs||{};return unwrapPersonaCall(directName,mcpArgs)||{toolName:directName,toolInput:clipInput(mcpArgs)}}const ARTIFACT_PLAN_TOOLS=new Set(["write_file","edit_file","write_to_file","replace_file_content","multi_replace_file_content"]);function firstNonBlank(o,ks){if(!o||typeof o!="object"||Array.isArray(o))return"";for(const k of ks){const v=o[k];if(typeof v=="string"&&v.trim())return v}return""}function joinPlanEntries(v,ks){for(let i=0;i<3&&typeof v=="string";i++){const t=v.trim();if(!t)return"";try{v=JSON.parse(t)}catch{return""}}if(!Array.isArray(v)||!v.length)return"";const p=[];for(const e of v){const s=firstNonBlank(e,ks);s&&p.push(s)}return p.join("\n\n")}function firstStr(o,ks){for(const k of ks)if(typeof o[k]=="string")return o[k]}function normalizeMultiEdits(v){for(let i=0;i<3&&typeof v=="string";i++){const t=v.trim();if(!t)return null;try{v=JSON.parse(t)}catch{return null}}if(!Array.isArray(v))return null;const out=[];for(const e of v){if(!e||typeof e!="object"||Array.isArray(e))return null;const o=firstStr(e,["TargetContent","Target","old_string"]),n=firstStr(e,["ReplacementContent","Replacement","new_string"]);if(o===void 0&&n===void 0)return null;out.push({old_string:o??"",new_string:n??""})}return out}function isBatchEditArgs(a){return!!(a&&typeof a=="object"&&!Array.isArray(a)&&a.TargetContent==null&&a.Target==null&&a.old_string==null&&a.ReplacementContent==null&&a.Replacement==null&&a.new_string==null&&(a.Edits!=null||a.edits!=null))}function artifactPlan(name,args,exit){const n=stripDefaultApi(name),a=args&&typeof args=="object"?args:null;if(!a)return null;let m=a.ArtifactMetadata;if(typeof m=="string")try{m=JSON.parse(m)}catch{m=null}if(!(exit&&n==="exit_plan_mode"||ARTIFACT_PLAN_TOOLS.has(n)&&m?.RequestFeedback===!0))return null;const p=firstNonBlank(a,["plan","Plan","CodeContent","Content","content","ReplacementContent","Replacement","new_string"])||joinPlanEntries(a.Edits,["Replacement","ReplacementContent","new_string"])||joinPlanEntries(a.ReplacementChunks,["ReplacementContent","Replacement","new_string"])||firstNonBlank(m,["Summary","summary"]);return{n,plan:p}}function mapToolCall(name,args){const rawName=name||"tool";if(isCallMcpToolName(rawName)){const unwrapped=unwrapCallMcpArgs(args);if(unwrapped)return unwrapped}if(isUpdateStepsTool(rawName)){const p=parseUpdateSteps(args);if(p)return{toolName:"TodoWrite",toolInput:clipInput({todos:p.todos})}}const ap=artifactPlan(rawName,args,!1);if(ap)return{toolName:"ExitPlanMode",toolInput:clipInput({...mapToolInput(ap.n,args),plan:ap.plan})};const mapped=stripDefaultApi(rawName)==="edit_file"&&isBatchEditArgs(args)?"MultiEdit":mapToolName(rawName);return unwrapPersonaCall(mapped,args)||{toolName:mapped,toolInput:mapToolInput(rawName,args)}}function mapPermissionCallMcp(tc,rawName,args){const hasRaw=isPlainObj(tc)&&Object.hasOwn(tc,"rawInput")&&tc.rawInput!==void 0,hasInp=isPlainObj(tc)&&Object.hasOwn(tc,"input")&&tc.input!==void 0,fallback=()=>({toolName:rawName,toolInput:hasRaw&&hasInp?clipInput({rawInput:tc.rawInput,input:tc.input}):mapToolInput(rawName,args)});if(!isPlainObj(tc))return fallback();const meta=own(tc,"_meta");if(meta!=null&&!isPlainObj(meta))return fallback();const m=isPlainObj(meta)?own(meta,"toolName"):void 0,d=own(tc,"name");if(m!=null&&typeof m!="string"||d!=null&&typeof d!="string"||m&&!m.trim()||d&&!d.trim())return fallback();const mt=m?m.trim():"",dt=d?d.trim():"";if(!mt&&!dt||mt&&dt&&mt!==dt)return fallback();if(hasRaw&&hasInp){const u1=unwrapCallMcpArgs(tc.rawInput),u2=unwrapCallMcpArgs(tc.input);if(!u1||!u2||u1.toolName!==u2.toolName)return fallback()}return mapToolCall(rawName,args)}function mapPermissionToolCall(tc){const planArgs=tc?.rawInput||tc?.input||{},name=tc?._meta?.toolName||tc?.name||tc?.title?.trim(),ap=artifactPlan(name,planArgs,!0);if(ap)return{toolName:"ExitPlanMode",toolInput:mapToolInput(ap.n,planArgs),isPlan:!0,plan:ap.plan};const original=planArgs,title=typeof tc?.title=="string"?tc.title.trim():"",titlePath=title.startsWith("File ")&&title.length>5?title.slice(5):"";let rawName=tc?._meta?.toolName||tc?.name,args=original;const obj=!!(args&&typeof args=="object"&&!Array.isArray(args)),hasPascalOrCmd=obj&&(args.CommandLine!==void 0||args.command!==void 0||args.Cwd!==void 0||args.AbsolutePath!==void 0||args.TargetFile!==void 0||args.Path!==void 0||args.Content!==void 0||args.CodeContent!==void 0||args.TargetContent!==void 0||args.Target!==void 0||args.old_string!==void 0||args.ReplacementContent!==void 0||args.Replacement!==void 0||args.new_string!==void 0||args.ReplacementChunks!==void 0||args.Edits!==void 0),hasExecField=hasPascalOrCmd||obj&&(args.cwd!==void 0||args.file_path!==void 0);if(!rawName&&obj){const path=args.TargetFile??args.AbsolutePath??args.Path??args.file_path??titlePath;args.CommandLine!==void 0||args.command!==void 0?rawName="run_command":path&&(args.ReplacementChunks!==void 0||isBatchEditArgs(args))?rawName="multi_replace_file_content":path&&(args.TargetContent!==void 0||args.Target!==void 0||args.old_string!==void 0||args.ReplacementContent!==void 0||args.Replacement!==void 0||args.new_string!==void 0)?rawName="replace_file_content":path&&(args.CodeContent!==void 0||args.Content!==void 0||args.content!==void 0)&&(rawName="write_to_file")}const kindName={execute:"run_command",edit:"edit_file",read:"view_file"}[tc?.kind],mcpTitle=PERSONA_MCP_TOOL_RE.test(title)&&(kindName?tc?.kind==="execute"&&title.startsWith("Run ")&&!hasExecField:!hasPascalOrCmd);if(!rawName&&!kindName&&hasPascalOrCmd&&PERSONA_MCP_TOOL_RE.test(title))if(args.Cwd!==void 0)rawName="run_command";else if(args.AbsolutePath!==void 0||args.TargetFile!==void 0||args.Path!==void 0)rawName="view_file";else return{toolName:title,toolInput:clipInput(args)};rawName||=(mcpTitle?title:kindName)||title||"run_command";const bareName=stripDefaultApi(rawName);return bareName==="run_command"&&args.CommandLine===void 0&&args.command===void 0&&title&&title!==rawName&&title!==bareName&&(args={...args,CommandLine:title}),bareName==="run_command"&&args.toolSummary===void 0&&args.Cwd===void 0&&title&&!titlePath&&title!==rawName&&title!==bareName&&title!==args.CommandLine&&title!==args.command&&(args={...args,toolSummary:title}),titlePath&&(["write_to_file","write_file","replace_file_content","multi_replace_file_content","edit_file"].includes(bareName)&&args.TargetFile===void 0&&args.Path===void 0&&args.file_path===void 0&&(args={...args,TargetFile:args.AbsolutePath??titlePath}),["view_file","read_file"].includes(bareName)&&args.AbsolutePath===void 0&&args.Path===void 0&&args.file_path===void 0&&(args={...args,AbsolutePath:titlePath})),isCallMcpToolName(rawName)?mapPermissionCallMcp(tc,rawName,args):mapToolCall(rawName,args)}function mapToolInput(name,args){if(!args||typeof args!="object")return{};switch(stripDefaultApi(name)){case"run_command":return clipInput({command:args.CommandLine??args.command??"",description:args.toolSummary??args.Cwd??""});case"view_file":case"read_file":return clipInput({file_path:args.AbsolutePath??args.Path??args.file_path??""});case"write_to_file":case"write_file":return clipInput({file_path:args.TargetFile??args.Path??args.file_path??"",content:args.CodeContent??args.Content??args.content??""});case"replace_file_content":case"edit_file":if(stripDefaultApi(name)==="edit_file"&&isBatchEditArgs(args)){const e=normalizeMultiEdits(args.edits??args.Edits);return clipInput({file_path:args.TargetFile??args.Path??args.file_path??"",...e?{edits:e}:args.Edits!==void 0?{Edits:args.Edits}:args.edits!==void 0?{edits:args.edits}:{}})}return clipInput({file_path:args.TargetFile??args.Path??args.file_path??"",old_string:args.TargetContent??args.Target??args.old_string??"",new_string:args.ReplacementContent??args.Replacement??args.new_string??""});case"multi_replace_file_content":{const e=normalizeMultiEdits(args.edits??args.Edits??args.ReplacementChunks);return clipInput({file_path:args.TargetFile??args.Path??args.file_path??"",...e?{edits:e}:args.ReplacementChunks!==void 0?{ReplacementChunks:args.ReplacementChunks}:args.Edits!==void 0?{Edits:args.Edits}:args.edits!==void 0?{edits:args.edits}:{}})}case"notebook_edit":return clipInput({...args,notebook_path:args.notebook_path??args.NotebookPath??args.TargetFile??args.Path??args.file_path??""});case"grep_search":return clipInput({pattern:args.Query??args.Pattern??args.pattern??"",path:args.SearchPath??args.Path??args.path??""});case"find_by_name":return clipInput({pattern:args.Pattern??args.pattern??"",path:args.SearchDirectory??args.Path??args.path??""});case"search_web":return clipInput({query:args.query??args.Query??""});case"read_url_content":return clipInput({url:args.Url??args.url??""});case"invoke_subagent":return clipInput({description:args.toolSummary??args.Role??args.TypeName??"subagent",prompt:typeof args.Subagents=="string"?args.Subagents:args.Subagents===void 0&&typeof args.Prompt=="string"?args.Prompt:JSON.stringify(args.Subagents??"")});case"ask_question":{let qs=args.questions;if(typeof qs=="string")try{qs=JSON.parse(qs)}catch{}return Array.isArray(qs)?clipInput({questions:qs.map(q=>q&&typeof q=="object"?{question:q.question??"",...q.header?{header:q.header}:{},multiSelect:q.multiSelect===!0||q.multi_select===!0||q.is_multi_select===!0,options:Array.isArray(q.options)?q.options.map(o=>typeof o=="string"?{label:o}:o):[]}:q)}):clipInput(args)}default:return clipInput(args)}}function schemaChoices(schema){const list=Array.isArray(schema?.oneOf)?schema.oneOf:Array.isArray(schema?.anyOf)?schema.anyOf:null;return list?list.filter(o=>o&&o.const!==void 0).map(o=>({id:o.const,label:String(o.title??o.const).trim()||String(o.const),description:typeof o.description=="string"?o.description:""})):Array.isArray(schema?.enum)?schema.enum.map((v,i)=>({id:v,label:String(schema.enumNames?.[i]??v).trim()||String(v),description:""})):[]}function mapElicitationRequest(params){if(params?.mode==="url"){if(typeof params.url!="string")return null;try{const{protocol,hostname}=new URL(params.url);if(!hostname||protocol!=="http:"&&protocol!=="https:")return null}catch{return null}return{mode:"url",url:params.url,message:params.message??"",elicitationId:params.elicitationId??""}}if(!params||typeof params!="object"||params.mode&&params.mode!=="form")return null;const props=params.requestedSchema?.properties;if(!props||typeof props!="object"||Array.isArray(props))return null;const entries=Object.entries(props);if(!entries.length)return null;const otherKeys=new Set;for(const[k]of entries)Object.hasOwn(props,`${k}_other`)&&props[`${k}_other`]?.type==="string"&&otherKeys.add(`${k}_other`);const primary=entries.filter(([k])=>!otherKeys.has(k));if(!primary.length)return null;const fallbackMsg=primary.length===1&&typeof params.message=="string"?params.message.trim():"",questions=[],fields=[],used=new Set;for(const[key,schema]of primary){if(!schema||typeof schema!="object")continue;let question=(typeof schema.title=="string"?schema.title.trim():"")||(typeof schema.description=="string"?schema.description.trim():"")||fallbackMsg||key;used.has(question)&&(question=`${question} (${key})`),used.add(question);const multi=schema.type==="array",choices=multi?schemaChoices(schema.items):schema.type==="boolean"?[{id:!0,label:"Yes",description:""},{id:!1,label:"No",description:""}]:schemaChoices(schema),otherKey=otherKeys.has(`${key}_other`)?`${key}_other`:"";questions.push({question,multi_select:multi,options:choices.map(c=>({label:c.label,...c.description?{description:c.description}:{}}))}),fields.push({key,otherKey,question,multi,type:schema.type,choices})}return questions.length?{questions,fields}:null}function coerceScalar(type,text){if(type==="integer"||type==="number"){const n=Number(text);if(Number.isFinite(n)&&(type==="number"||Number.isInteger(n)))return n}if(type==="boolean"){if(/^(?:true|yes|1)$/i.test(text))return!0;if(/^(?:false|no|0)$/i.test(text))return!1}return text}function splitMultiAnswer(text,choices){const exact=choices.find(c=>c.label===text);if(exact)return{ids:[exact.id],other:""};const byLen=[...choices].sort((a,b)=>b.label.length-a.label.length),ids=[],rest=[];for(let pos2=0;pos2<text.length;){for(;pos2<text.length&&text[pos2]===" ";)pos2++;const rem=text.slice(pos2),hit=byLen.find(c=>rem===c.label||rem.startsWith(`${c.label}, `));if(hit){ids.includes(hit.id)||ids.push(hit.id),pos2+=hit.label.length+(rem.length>hit.label.length?2:0);continue}const comma=text.indexOf(", ",pos2),end=comma>=0?comma:text.length,part=text.slice(pos2,end).trim();part&&rest.push(part),pos2=comma>=0?comma+2:text.length}return{ids,other:rest.join(", ")}}function mapElicitationAnswer(mapped,res){if(mapped?.mode==="url")return{action:!res?.cancel&&!res?.dismiss&&["accept","decline","cancel"].includes(res?.action)?res.action:"cancel"};if(!mapped||!res||res.cancel||res.dismiss||!res.answers||typeof res.answers!="object")return{action:"cancel"};const content={};for(const f of mapped.fields){const raw=res.answers[f.question];if(typeof raw!="string")continue;const text=raw.trim();if(text)if(f.multi){const{ids,other}=splitMultiAnswer(text,f.choices);ids.length&&(content[f.key]=ids),other&&(f.otherKey?content[f.otherKey]=other:!ids.length&&(content[f.key]=other.split(", ").filter(Boolean)))}else if(f.choices.length){const hit=f.choices.find(c=>c.label===text);hit?content[f.key]=hit.id:f.otherKey?content[f.otherKey]=text:content[f.key]=coerceScalar(f.type,text)}else content[f.key]=coerceScalar(f.type,text)}return Object.keys(content).length?{action:"accept",content}:{action:"cancel"}}const GENERIC_HEADER_RE=/^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\nCompleted At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+/;function cleanGenericOutput(content){if(typeof content!="string")return"";if(content.startsWith("Created At: ")){const m=GENERIC_HEADER_RE.exec(content);if(m)return content.slice(m[0].length).replace(/^Output:\r?\n/,"")}const outIdx=content.indexOf(`
Output:
`);return outIdx>=0&&content.startsWith("Created At:")?content.slice(outIdx+9):content}const EXTERNAL_OUTPUT_RE=/^The tool's output was truncated[^.\r\n]*\. You can find the full output (?:in a file )?at [^\r\n]*[\\/]steps[\\/]\d+[\\/]output\.txt(?:\.|[\r\n\s]|$)/;function hasExternalOutput(step){if(!step||step.type!=="GENERIC"||step.error)return!1;if(Array.isArray(step.truncated_fields)&&step.truncated_fields.includes("content"))return!0;return typeof step.content=="string"&&step.content.includes("The tool's output was truncated")&&EXTERNAL_OUTPUT_RE.test(cleanGenericOutput(step.content))}const EXTERNAL_OUTPUT_META=Symbol("persona.agy.externalOutputMeta"),extOutputSizeCache=new Map,MAX_EXT_SIZE_CACHE=4096,EXT_SIZE_SETTLE_MS=5e3,EXT_SIZE_CACHE_TTL_MS=3e4,TERMINAL_GENERIC_STATUSES=new Set(["DONE","COMPLETED","FINISHED","ERROR","FAILED","CANCELED","CANCELLED","KILLED","STOPPED"]);function isTerminalGenericStep(step){if(!step||typeof step?.[LIVE_TOOL_USE_ID]=="string")return!1;const raw=String(step.status??"").trim().toUpperCase().replace(/^CORTEX_STEP_STATUS_/,"");return TERMINAL_GENERIC_STATUSES.has(raw)}function clearExtOutputSizeCache(brainDir){if(!brainDir){extOutputSizeCache.clear();return}const p1=brainDir.endsWith("/")||brainDir.endsWith("\\")?brainDir:brainDir+sep,p2=brainDir.endsWith("/")||brainDir.endsWith("\\")?brainDir:`${brainDir}/`;for(const k of[...extOutputSizeCache.keys()])(k.startsWith(p1)||k.startsWith(p2))&&extOutputSizeCache.delete(k)}function getCachedExtSize(file,terminal,now){if(!terminal)return;const entry=extOutputSizeCache.get(file);if(!entry)return;if(now-entry.checkedAt>=EXT_SIZE_CACHE_TTL_MS){extOutputSizeCache.delete(file);return}return extOutputSizeCache.delete(file),extOutputSizeCache.set(file,entry),entry.size}function saveCachedExtSize(file,terminal,st,now){if(!terminal||!st?.isFile()||!(st.size>0)||Math.max(st.mtimeMs,st.ctimeMs)>now-EXT_SIZE_SETTLE_MS)return;for(extOutputSizeCache.delete(file);extOutputSizeCache.size>=MAX_EXT_SIZE_CACHE;)extOutputSizeCache.delete(extOutputSizeCache.keys().next().value);extOutputSizeCache.set(file,{size:st.size,checkedAt:now})}function externalOutputMetaOf(item){return item?.[EXTERNAL_OUTPUT_META]||null}function applyExternalSize(item,size){return size>0&&(!item.full_size||size>item.full_size)?{...item,full_size:size}:item}function hydrateExternalSizesSync(items,extMap){if(!Array.isArray(items)||!items.length)return items;let out=items;const now=Date.now();for(let i=0;i<items.length;i++){const item=items[i],meta=item?.[EXTERNAL_OUTPUT_META]||extMap?.[item?.id];if(!meta?.file)continue;let extSize=getCachedExtSize(meta.file,meta.terminal,now);if(extSize===void 0)try{const st=statSync(meta.file);st.isFile()&&st.size>0&&(extSize=st.size,saveCachedExtSize(meta.file,meta.terminal,st,now))}catch{extSize=0}const next=applyExternalSize(item,extSize);next!==item&&(out===items&&(out=items.slice()),out[i]=next)}return out}async function hydrateExternalSizesAsync(items,extMap){if(!Array.isArray(items)||!items.length)return items;const now=Date.now(),pending=[],toStat=new Map;let out=items;for(let i=0;i<items.length;i++){const item=items[i],meta=item?.[EXTERNAL_OUTPUT_META]||extMap?.[item?.id];if(!meta?.file)continue;const cached=getCachedExtSize(meta.file,meta.terminal,now);if(cached!==void 0){const next=applyExternalSize(item,cached);next!==item&&(out===items&&(out=items.slice()),out[i]=next);continue}pending.push({i,item,meta}),toStat.has(meta.file)?toStat.get(meta.file).terminal&&=meta.terminal:toStat.set(meta.file,{terminal:meta.terminal,size:0})}if(!pending.length)return out;const files=[...toStat.keys()],CONCURRENCY=8;for(let p=0;p<files.length;p+=CONCURRENCY)await Promise.all(files.slice(p,p+CONCURRENCY).map(async file=>{const entry=toStat.get(file);try{const st=await statAsync(file);st.isFile()&&st.size>0&&(entry.size=st.size,saveCachedExtSize(file,entry.terminal,st,Date.now()))}catch{}}));for(const{i,item,meta}of pending){const next=applyExternalSize(item,toStat.get(meta.file)?.size||0);next!==item&&(out===items&&(out=items.slice()),out[i]=next)}return out}const itemsCache=new Map,itemsCacheSlots=new Map,weakItemsCache=new WeakMap,MAX_ITEMS_CACHE=128,MAX_ITEMS_CACHE_BYTES=48*1024*1024,MAX_PROTECTED_ITEMS_CACHE_BYTES=64*1024*1024,SMALL_ITEMS_BYTES=2*1024*1024,LARGE_ITEMS_BYTES=8*1024*1024,SMALL_ITEMS_QUOTA_BYTES=16*1024*1024;let itemsCacheBytes=0;const stepRefIds=new WeakMap;let nextStepRefId=1;function stepRefId(step){if(!step||typeof step!="object")return step===null?-1:0;let id=stepRefIds.get(step);return id||(id=nextStepRefId++,stepRefIds.set(step,id)),id}function captureStepIds(steps,count=steps.length){const ids=new Float64Array(count);for(let i=0;i<count;i++)ids[i]=stepRefId(steps[i]);return ids}function stepsPrefixMatchesIds(steps,ids,count,ref){if(count===0)return!0;if(ref&&ref.deref()===steps)return!0;if(!ids||steps.length<count||stepRefId(steps[count-1])!==ids[count-1]||stepRefId(steps[0])!==ids[0])return!1;for(let i=1;i<count-1;i++)if(stepRefId(steps[i])!==ids[i])return!1;return!0}function stepsMaxSeq(steps){let maxSeq=0;for(let i=0;i<steps.length;i++){const step=steps[i];if(!step||typeof step!="object")continue;const seq=(typeof step.step_index=="number"?step.step_index:i)+1;seq>maxSeq&&(maxSeq=seq)}return maxSeq}function objWeight(obj,depth=0){if(!obj||typeof obj!="object"||depth>4)return 64;let n=64;if(Array.isArray(obj)){for(let i=0;i<obj.length;i++){const v=obj[i];n+=typeof v=="string"?v.length*2:v&&typeof v=="object"?objWeight(v,depth+1):8}return n}for(const k in obj){const v=obj[k];n+=k.length*2+(typeof v=="string"?v.length*2:v&&typeof v=="object"?objWeight(v,depth+1):8)}return n}function stepWeight(step){if(!step||typeof step!="object")return 0;let n=256+(typeof step.content=="string"?step.content.length*2:0)+(typeof step.thinking=="string"?step.thinking.length*2:0)+(typeof step.error=="string"?step.error.length*2:0);return Array.isArray(step.tool_calls)&&step.tool_calls.length&&(n+=objWeight(step.tool_calls)),Array.isArray(step.media)&&step.media.length&&(n+=objWeight(step.media)),n}function stepsWeightRange(steps,start=0,end=steps.length){let n=0;for(let i=start;i<end;i++)n+=stepWeight(steps[i]);return n}function itemWeight(item){let n=256+(typeof item.text=="string"?item.text.length*2:0);return item.tool_input&&typeof item.tool_input=="object"&&(n+=objWeight(item.tool_input)),typeof item.task?.detail=="string"&&(n+=item.task.detail.length*2+128),n}function hasCachedItems(cacheKey){return!!cacheKey&&itemsCache.has(cacheKey)}function markImmutableSteps(steps){return Array.isArray(steps)&&!steps[IMMUTABLE_STEPS]&&Object.defineProperty(steps,IMMUTABLE_STEPS,{value:!0}),steps}const itemsStateCache=new Map,itemsStateCacheSlots=new Map,MAX_ITEMS_STATE_CACHE=64,MAX_ITEMS_STATE_CACHE_BYTES=8*1024*1024,ITEMS_STATE_STRIDE=512;let itemsStateCacheBytes=0;function deleteItemsStateCacheKey(key){const existing=itemsStateCache.get(key);existing&&(itemsStateCache.delete(key),itemsStateCacheBytes-=existing.bytes,existing.slot&&itemsStateCacheSlots.get(existing.slot)===key&&itemsStateCacheSlots.delete(existing.slot))}function clearItemsStateCache(brainDir){if(!brainDir){itemsStateCache.clear(),itemsStateCacheSlots.clear(),itemsStateCacheBytes=0;return}const p1=brainDir.endsWith("/")||brainDir.endsWith("\\")?brainDir:brainDir+sep,p2=brainDir.endsWith("/")||brainDir.endsWith("\\")?brainDir:`${brainDir}/`;for(const[k,v]of[...itemsStateCache])(v.brainDir===brainDir||k.startsWith(p1)||k.startsWith(p2))&&deleteItemsStateCacheKey(k)}function itemsStateCacheStats(){return{count:itemsStateCache.size,bytes:itemsStateCacheBytes}}function saveItemsState(key,entry){if(entry.slot){const prevKey=itemsStateCacheSlots.get(entry.slot);prevKey&&prevKey!==key&&deleteItemsStateCacheKey(prevKey)}deleteItemsStateCacheKey(key);const bytes=512+entry.stepCount*8+entry.checkpoints.length*1024;if(bytes>MAX_ITEMS_STATE_CACHE_BYTES)return;entry.bytes=bytes;const tier=entryTier(entry.brainDir,!1),fits=()=>itemsStateCache.size<MAX_ITEMS_STATE_CACHE&&itemsStateCacheBytes+bytes<=MAX_ITEMS_STATE_CACHE_BYTES;for(let pass=0;pass<=tier&&!fits();pass++)for(const[k,v]of itemsStateCache){if(fits())break;entryTier(v.brainDir,!1)<=pass&&deleteItemsStateCacheKey(k)}fits()&&(itemsStateCache.set(key,entry),itemsStateCacheBytes+=bytes,entry.slot&&itemsStateCacheSlots.set(entry.slot,key))}function deleteItemsCacheKey(key){const existing=itemsCache.get(key);existing&&(itemsCache.delete(key),itemsCacheBytes-=existing.bytes,existing.slot&&itemsCacheSlots.get(existing.slot)===key&&itemsCacheSlots.delete(existing.slot))}function evictItemsCache(key,slot){if(slot){const prevKey=itemsCacheSlots.get(slot);prevKey&&prevKey!==key&&deleteItemsCacheKey(prevKey)}deleteItemsCacheKey(key)}const protectedBrains=new Map,YIELD_SLICE_MS=8,PAGING_LEASE_MS=15e3,STREAM_TRANSCRIPT_BYTES=32*1024*1024,yieldTick=()=>new Promise(r=>setImmediate(r)),pagingLeaseBrains=new Map,MAX_PAGING_LEASE_BRAINS=2;let activeHighWork=0;const lowYieldWaiters=new Set;function hasPagingLease(brainDir){return!!(brainDir&&pagingLeaseBrains.has(brainDir))}function normalizePriority(p){return p==="interactive"?3:p==="high"?2:p==="low"?0:1}function abortErr(signal){return signal?.reason instanceof Error?signal.reason:Object.assign(new Error("request cancelled"),{code:"cancelled"})}function wakeHighIdle(){for(const w of[...lowYieldWaiters])w()}function beginHighWork(){activeHighWork++;let done=!1;return()=>{done||(done=!0,--activeHighWork===0&&(wakeHighIdle(),pumpTranscriptReadWaiters()))}}function makeWorkCtrl(prio,signal,parent){const ac=new AbortController,children=new Set,ctrl={prio,ac,signal:ac.signal,children,wake:null,onPromote:null,abort:reason=>{ac.signal.aborted||ac.abort(reason instanceof Error?reason:Object.assign(new Error("request cancelled"),{code:"cancelled"}))}};let cleanSig;if(signal){if(signal.aborted)ctrl.abort(signal.reason);else{const onAbort=()=>ctrl.abort(signal.reason);signal.addEventListener("abort",onAbort,{once:!0}),cleanSig=()=>signal.removeEventListener("abort",onAbort)}}if(parent?.children){parent.children.add(ctrl),parent.prio>ctrl.prio&&(ctrl.prio=parent.prio)}return ctrl.cleanup=()=>{cleanSig?.(),parent?.children?.delete(ctrl)},ctrl}function promoteWorkCtrl(ctrl,nextPrio){if(!ctrl||nextPrio<=ctrl.prio)return;ctrl.prio=nextPrio,ctrl.wake?.(),ctrl.onPromote?.();if(ctrl.children)for(const child of ctrl.children)promoteWorkCtrl(child,nextPrio)}function waitHighIdle(ctrl){return ctrl.signal?.aborted?Promise.reject(abortErr(ctrl.signal)):new Promise((resolve,reject)=>{let settled=!1;const cleanup=()=>{lowYieldWaiters.delete(wake),ctrl.wake===wake&&(ctrl.wake=null),ctrl.signal?.removeEventListener("abort",onAbort)},wake=()=>{settled||(settled=!0,cleanup(),resolve())},onAbort=()=>{settled||(settled=!0,cleanup(),reject(abortErr(ctrl.signal)))};ctrl.wake=wake,lowYieldWaiters.add(wake),ctrl.signal?.addEventListener("abort",onAbort,{once:!0}),ctrl.prio>0||activeHighWork===0?wake():ctrl.signal?.aborted&&onAbort()})}async function yieldCooperative(ctrl){if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal);for(await yieldTick();ctrl&&ctrl.prio===0&&activeHighWork>0;)await waitHighIdle(ctrl);if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal)}function rebudgetItemsBrain(brainDir){if(!brainDir||isProtectedBrain(brainDir)||hasPagingLease(brainDir))return;for(const[k,v]of[...itemsCache])v.brainDir===brainDir&&v.bytes>MAX_ITEMS_CACHE_BYTES&&deleteItemsCacheKey(k);const cap=protectedBrains.size>0||pagingLeaseBrains.size>0?MAX_PROTECTED_ITEMS_CACHE_BYTES:MAX_ITEMS_CACHE_BYTES;for(let pass=0;pass<=1&&itemsCacheBytes>cap;pass++)for(const[k,v]of[...itemsCache]){if(itemsCacheBytes<=cap)break;entryTier(v.brainDir,!1)<=pass&&deleteItemsCacheKey(k)}}function clearPagingBrain(brainDir){if(brainDir){const timer=pagingLeaseBrains.get(brainDir);if(!timer)return;clearTimeout(timer),pagingLeaseBrains.delete(brainDir),rebudgetTranscriptBrain(brainDir),rebudgetItemsBrain(brainDir);return}const prevs=[...pagingLeaseBrains.keys()];for(const timer of pagingLeaseBrains.values())clearTimeout(timer);pagingLeaseBrains.clear();for(const prev of prevs)rebudgetTranscriptBrain(prev),rebudgetItemsBrain(prev)}function pinPagingBrain(brainDir,ms=PAGING_LEASE_MS){if(!brainDir)return;const prev=pagingLeaseBrains.get(brainDir);prev&&(clearTimeout(prev),pagingLeaseBrains.delete(brainDir));for(;pagingLeaseBrains.size>=MAX_PAGING_LEASE_BRAINS;){const oldest=pagingLeaseBrains.keys().next().value;clearPagingBrain(oldest)}const timer=setTimeout(()=>clearPagingBrain(brainDir),Math.max(1,ms));timer.unref?.(),pagingLeaseBrains.set(brainDir,timer)}function protectBrainDir(brainDir,on){if(!brainDir)return;const n=protectedBrains.get(brainDir)||0;on?protectedBrains.set(brainDir,n+1):n<=1?(protectedBrains.delete(brainDir),rebudgetTranscriptBrain(brainDir),rebudgetItemsBrain(brainDir)):protectedBrains.set(brainDir,n-1)}function isProtectedBrain(brainDir){return!!(brainDir&&protectedBrains.has(brainDir))}function entryTier(brainDir,cold){return isProtectedBrain(brainDir)?3:hasPagingLease(brainDir)?2:cold?0:1}function itemsCacheCap(brainDir){return entryTier(brainDir,!1)<2?MAX_ITEMS_CACHE_BYTES:MAX_PROTECTED_ITEMS_CACHE_BYTES}function saveItemsSnapshot(cacheKey,snapshot,slot,brainDir=""){evictItemsCache(cacheKey,slot);const tier=entryTier(brainDir,!1),ordinary=tier<2,cap=itemsCacheCap(brainDir);if(snapshot.bytes>cap)return;let smallBytes=0;for(const v of itemsCache.values())v.bytes<=SMALL_ITEMS_BYTES&&(smallBytes+=v.bytes);const incomingLarge=snapshot.bytes>LARGE_ITEMS_BYTES,bytesFit=()=>itemsCacheBytes+snapshot.bytes<=cap,fits=()=>itemsCache.size<MAX_ITEMS_CACHE&&bytesFit(),evictAtPass=(pass,protectSmall)=>{for(const[k,v]of itemsCache){if(fits())break;if(entryTier(v.brainDir,!1)>pass)continue;const isSmall=v.bytes<=SMALL_ITEMS_BYTES;if(protectSmall&&isSmall&&!bytesFit()&&smallBytes<=SMALL_ITEMS_QUOTA_BYTES)continue;deleteItemsCacheKey(k),isSmall&&(smallBytes-=v.bytes)}};for(let pass=0;pass<=tier&&!fits();pass++)evictAtPass(pass,incomingLarge),!fits()&&!ordinary&&evictAtPass(pass,!1);fits()&&(snapshot.slot=slot||"",snapshot.brainDir=brainDir||"",itemsCache.set(cacheKey,snapshot),itemsCacheBytes+=snapshot.bytes,slot&&itemsCacheSlots.set(slot,cacheKey))}function lookupCachedItem(cacheKey,steps,itemId,immutablePrefix,turnEnded){const cached=itemsCache.get(cacheKey);if(!cached)return null;const prefixLimit=Number.isInteger(immutablePrefix)?Math.max(0,Math.min(immutablePrefix,steps.length)):steps.length;if(prefixLimit!==steps.length||steps.length!==cached.stepCount||!stepsPrefixMatchesIds(steps,cached.stepIds,cached.stepCount,cached.stepsRef))return null;if(itemsCache.delete(cacheKey),itemsCache.set(cacheKey,cached),turnEnded===!0&&cached.pendingReply&&cached.pendingReply.index<prefixLimit&&`${cached.pendingReply.line}#turn_duration`===itemId)return makeTurnDuration(cached.pendingReply);const found=cached.items.find(it=>it.id===itemId);if(!found||found.full_size!=null||found.truncated||found.task?.truncated||found[EXTERNAL_OUTPUT_META])return null;if(found.kind==="tool_result")for(let i=0;i<steps.length;i++){const s=steps[i];if(s&&(typeof s.step_index=="number"?s.step_index:i)+1===found.seq&&hasExternalOutput(s))return null}return found}function pos(...a){for(const v of a)if(typeof v=="number"&&Number.isFinite(v)&&v>0)return Math.trunc(v);return 0}function stepModel(s){const m=typeof s.model=="string"?s.model.trim():"";return!m||m[0]==="<"&&m.endsWith(">")?"":m}function stepUsage(s,model){const u=s.usage&&typeof s.usage=="object"?s.usage:{},i=pos(s.input_tokens,u.input_tokens),o=pos(s.output_tokens,u.output_tokens),r=pos(s.cache_read_tokens,s.cache_read_input_tokens,u.cache_read_tokens,u.cache_read_input_tokens),w1=pos(s.cache_write_1h_tokens,u.cache_write_1h_tokens),w=Math.max(pos(s.cache_write_tokens,s.cache_creation_input_tokens,u.cache_write_tokens,u.cache_creation_input_tokens),w1),win=pos(s.context_window,s.model_context_window,u.context_window,u.model_context_window);return!i&&!o&&!r&&!w?{win}:{usage:{...model?{model}:{},...i?{in:i}:{},...o?{out:o}:{},...r?{cache_read:r}:{},...w?{cache_write:w}:{},...w1?{cache_write_1h:w1}:{}},ctx:i+r+w,out:o,win}}const SYSTEM_MESSAGE_RE=/(?:^|\n)<SYSTEM_MESSAGE>\n\[Message\] [^\n]*?\bsender=(\S+)[^\n]*? content=([\s\S]*)$/;function systemMessageTask(content){const m=typeof content=="string"?SYSTEM_MESSAGE_RE.exec(content):null;if(!m)return;const sender=m[1],task=/\/(task-\d+)$/.exec(sender);let body=m[2].replace(/\s*<\/SYSTEM_MESSAGE>\s*$/,"").trim();const idle=/^Subagent (\S+) has gone idle\. This was the subagent's most recent response:\s*/.exec(body);if(idle&&(body=body.slice(idle[0].length)),task){const exit=/^Command exited with code (-?\d+)\./m.exec(body),first=body.split(`
`,1)[0];return body=body.replace(/^Task id "[^"]*" [^\n]*with result:\s*/,""),{kind:"task",status:/finished with result/.test(first)?exit&&+exit[1]?"failed":"completed":/cancel/.test(first)?"stopped":/still running/.test(first)?"running":"",title:task[1],task_id:sender,...exit?{exit_code:+exit[1]}:{},detail:body}}return{kind:sender==="system"&&!idle?"task":"agent",status:idle?"completed":"",title:snippet(body.replace(/^\[Notice\]\s*/,"").split(`
`).find(l=>l.trim())??""),...idle||sender!=="system"?{task_id:idle?.[1]??sender}:{},detail:body}}function promptNoticeItem(line,seq,text,ts){return{id:`${line}#1`,seq,role:"system",kind:"notice",text,ts}}function userTurnItemId(line,text,step,includeMedia){if(text)return`${line}#0`;if(includeMedia&&Array.isArray(step.media)){const idx=step.media.findIndex(isImageReference);if(idx>=0)return`${line}#media${idx}`}return""}function makeTurnDuration(reply){const{seq,ts,line,userItemId}=reply;return reply.c?promptNoticeItem(line,seq,"已中断",ts):{id:`${line}#turn_duration`,seq,ts,role:"system",kind:"turn_duration",turn_duration:{duration_ms:0,source:"agy_turn_end",parent_uuid:line,...userItemId?{user_item_id:userItemId}:{}}}}function insertTurnDurationItem(items,item){let at=items.length;for(;at>0&&items[at-1].seq>item.seq;)at--;items.splice(at,0,item)}function insertTurnDuration(items,reply){insertTurnDurationItem(items,makeTurnDuration(reply))}function finishTurnDuration(result,reply,turnEnded,prefixLimit){if(turnEnded!==!0||!reply||reply.index>=prefixLimit)return result;const items=result.items.slice();return insertTurnDuration(items,reply),{...result,items}}const PLAN_STATUSES=new Set(["pending","in_progress","done","skipped","failed"]),PLAN_CURRENT_MAX=120,PLAN_ITEMS_MAX=12;function isUpdateStepsTool(n){if(typeof n!="string")return!1;n=n.trim();return n==="update_steps"||n==="default_api:update_steps"}function clipRunes(t,max){const c=[...t];return c.length>max?c.slice(0,max-1).join("")+"\u2026":t}function planLine(t){t=t.trim();const nl=t.search(/[\r\n]/);return nl>=0&&(t=t.slice(0,nl).trim()),clipRunes(t,PLAN_CURRENT_MAX)}function windowPlanItems(a){if(a.length<=PLAN_ITEMS_MAX)return a;let i=a.findIndex(x=>x.status==="in_progress");i<0&&(i=a.findIndex(x=>x.status==="pending"||x.status==="failed")),i<0&&(i=a.length-1);const s=Math.max(0,Math.min(i-3,a.length-PLAN_ITEMS_MAX));return a.slice(s,s+PLAN_ITEMS_MAX)}function samePlanItems(a,b){const la=a?.length||0;if(la!==(b?.length||0))return!1;for(let i=0;i<la;i++)if(a[i].text!==b[i].text||a[i].status!==b[i].status)return!1;return!0}function parseUpdateSteps(args){if(!args||typeof args!="object"||Array.isArray(args))return null;let list=args.steps;if(typeof list=="string")try{list=JSON.parse(list)}catch{return null}if(!Array.isArray(list))return null;let done=0,current="";const items=[],todos=[],snap=[];for(let i=0;i<list.length;i++){const x=list[i];if(!x||typeof x!="object"||Array.isArray(x)||typeof x.title!="string"||!x.title.trim()||typeof x.status!="string")return null;const st=x.status.trim();if(!PLAN_STATUSES.has(st))return null;const t=x.title.trim(),line=planLine(t),ts=st==="done"?"completed":st==="in_progress"?st:"pending";st==="done"?done++:st==="in_progress"&&!current&&(current=line),line&&items.push({text:line,status:st}),todos.push({content:t,status:ts}),i<100&&snap.push({id:`todo:${i}`,subject:clipRunes(t,400),status:ts})}return{done,total:list.length,current,items:windowPlanItems(items),todos,snapshot:{items:snap,done,total:list.length,...current?{current}:{}}}}function planResultSucceeded(step){if(!step||step.error)return!1;if(step.status!==void 0&&step.status!==""&&!isDoneAgyStatus(step.status))return!1;const out=cleanGenericOutput(step.content||"").trim();if(out.startsWith("{"))try{const obj=JSON.parse(out);if(obj&&typeof obj=="object"&&(obj.success===!1||obj.error!==void 0&&obj.error!==null&&obj.error!==""))return!1}catch{}return!0}function planIsoTime(raw){if(typeof raw!="string"||!raw.trim())return"";const ms=Date.parse(raw);return Number.isFinite(ms)?new Date(ms).toISOString():""}function applyPlanCandidate(prev,cand,resultAt,callAt){if(!cand)return prev;if(!cand.total)return;if(prev&&prev.done===cand.done&&prev.total===cand.total&&(prev.current||"")===cand.current&&samePlanItems(prev.items,cand.items))return prev;const at=planIsoTime(resultAt)||planIsoTime(callAt)||new Date().toISOString();return{done:cand.done,total:cand.total,...cand.current?{current:cand.current}:{},at,...cand.items?.length?{items:cand.items}:{}}}const validIdx=n=>Number.isInteger(n)&&n>=0?n:-1,clearPendingIdx=a=>a.length?a.map(e=>e?.s>=0?{...e,s:-1}:e):a;function takePending(a,s){if(!a.length)return;if(s>=0){const i=a.findIndex(e=>e?.s===s);if(i>=0)return a.splice(i,1)[0]}return a.shift()}function stepsToItemsCore(p,n={}){const ce=n.turnEnded!==void 0,E=n.summaryOnly===!0,ae=n.deferExternalSize===!0&&!n.full,J=Number.isInteger(n.stepOffset)?n.stepOffset:0,F=Number.isInteger(n.captureStateAt)?n.captureStateAt:-1,ue=n.captureEndState===!0,me=!E&&!!n.resumeState,h=E?"":typeof n.targetItemId=="string"&&n.targetItemId?n.targetItemId:"",Z=E?"":typeof n.mediaItemId=="string"&&n.mediaItemId?n.mediaItemId:"",Ee=!!(h||Z),H=!E&&!Ee&&!me&&J===0&&Array.isArray(n.checkpointSteps)&&n.checkpointSteps.length>=2?n.checkpointSteps:null,minSeq=!E&&!Ee&&!H&&!me&&J===0&&Number.isInteger(n.minSeq)&&n.minSeq>0?n.minSeq:0,he=n.skipCache===!0||E||Ee||me||J>0,V=!he&&typeof n.cacheKey=="string"&&n.cacheKey.length>0,useItemsCache=V&&!minSeq,useStateCache=V&&!H,ke=V&&typeof n.cacheSlot=="string"?n.cacheSlot:"",stateKey=useStateCache?`${n.cacheKey}|${ce?1:0}`:"",xe=!he&&!V&&!minSeq&&F<0&&!ue&&!!p?.[IMMUTABLE_STEPS]&&(!n.clientMsgIdFor||typeof n.clientMsgKey=="string")&&(!n.isSteeredInput||typeof n.steeredKey=="string"),ye=xe?`${n.full?1:0}:${n.includeMedia===!0?1:0}:${n.brainDir||""}:${n.clientMsgKey||""}:${n.steeredKey||""}:${ce?1:0}:${ae?1:0}`:"",U=Number.isInteger(n.immutablePrefix)?Math.max(0,Math.min(n.immutablePrefix,p.length)):p.length,j=J+U,cap=useItemsCache?itemsCacheCap(n.brainDir):0,refArr=Array.isArray(n.baseSteps)&&n.baseSteps.length===U&&n.baseSteps[IMMUTABLE_STEPS]===!0&&(U===0||p[0]===n.baseSteps[0]&&p[U-1]===n.baseSteps[U-1])?n.baseSteps:U===p.length&&p[IMMUTABLE_STEPS]===!0?p:null,lookupRef=Array.isArray(n.baseSteps)&&n.baseSteps[IMMUTABLE_STEPS]===!0?n.baseSteps:p[IMMUTABLE_STEPS]===!0?p:null,refMatches=t=>!!(t.stepsRef&&lookupRef&&t.stepsRef.deref()===lookupRef&&t.stepCount<=U&&p.length>=t.stepCount&&(t.stepCount===0||p[0]===lookupRef[0]&&p[t.stepCount-1]===lookupRef[t.stepCount-1])),prefixMatches=t=>refMatches(t)||stepsPrefixMatchesIds(p,t.stepIds,t.stepCount,t.stepsRef);if(xe){const t=weakItemsCache.get(p)?.get(ye);if(t)return{hit:finishTurnDuration(t.result,t.pendingReply,n.turnEnded,j)}}const x=E?n.summaryState:me?n.resumeState:null;let i=me&&Array.isArray(n.resumeItems)?n.resumeItems.slice():[],$=Array.isArray(x?.pendingCalls)?x.pendingCalls.slice():[],T=x?.maxSeq??0,S=x?.lastText??"",_=x?.turnError,y=x?.afterWork??!1,ee,D=x?.userOrdinal??0,O=x?.delivered??"",q=x?.notified??!1,R=x?.turnUser??"",a=x?.pendingReply??null,L=x?.lastOwnerStep??null,td=x?.lastTurnDuration??null;const te=()=>L?.prompt_notice?.error&&!sf.suppress("error",L.prompt_notice.error.turn_error)?{...L.prompt_notice.error,turn_error_after_work:y}:void 0;let pendingNotice=x?.pendingNotice??null,le=0,Te=x&&Number.isInteger(n.startIndex)?Math.max(0,Math.min(n.startIndex,p.length)):0,pe=!1,d=x?.tu?{...x.tu}:{contextTokens:0,contextWindow:0,outputTokens:0,model:""},B=x?.compacted===!0,w=x?.compactTurn===!0,ne,X,W;const sf=createSilentFinishTracker();const Oe=t=>{ne=t?.plan,X=t?.planPending?t.planPending.slice():[],W=t?.livePlan?new Map(t.livePlan):new Map,sf.restore(t?.sf)},fe=()=>({plan:ne,planPending:X.slice(),livePlan:W.size?[...W]:null,sf:sf.snapshot()}),ge=t=>t?t.prompt_notice?{prompt_notice:t.prompt_notice}:{}:null,se=()=>({pendingCalls:$.slice(),maxSeq:T,lastText:S,turnError:_,afterWork:y,userOrdinal:D,delivered:O,notified:q,turnUser:R,pendingReply:a,lastOwnerStep:ge(L),pendingNotice,lastTurnDuration:td,tu:{...d},compacted:B,compactTurn:w,...fe()}),restoreState=t=>{$=Array.isArray(t.pendingCalls)?t.pendingCalls.slice():[],T=t.maxSeq,S=t.lastText,_=t.turnError,y=t.afterWork,D=t.userOrdinal,O=t.delivered,q=t.notified,R=t.turnUser,a=t.pendingReply,L=t.lastOwnerStep??null,pendingNotice=t.pendingNotice??null,td=t.lastTurnDuration??null,d={...t.tu},B=t.compacted===!0,w=t.compactTurn===!0,Oe(t)};Oe(x);let oe=0,G=H?[]:null,N=null;const Re=t=>{if(!H)return;for(;oe<H.length&&t===H[oe].stepIndex;){if(N){N.endPendingReply=a,N.nextStepIndex=t,N.nextByteOffset=H[oe].byteOffset,G.push(N)}N={stepIndex:t,byteOffset:H[oe].byteOffset,mapState:se(),endPendingReply:null,nextStepIndex:p.length,nextByteOffset:n.checkpointEndByteOffset||0},oe++}};let re=null,_e=0,Se=null;F===0&&(re=se(),_e=i.length,Se=i.slice());const scCps=[];let stateExactHit=!1,reuseIds=null,reuseIdsLen=0;if(useItemsCache&&!H){const t=itemsCache.get(n.cacheKey);if(t&&!!t.deferredExt===ae&&!!t.trackTurnEnd===ce){if(itemsCache.delete(n.cacheKey),itemsCache.set(n.cacheKey,t),U===p.length&&p.length===t.stepCount&&(F<0||ue)&&prefixMatches(t)){const e=finishTurnDuration(t.result,t.pendingReply,n.turnEnded,j);return{hit:ue?{...e,rawItems:t.items,pendingReply:t.pendingReply,endState:{pendingCalls:t.pendingCalls.slice(),maxSeq:t.maxSeq,lastText:t.lastText,turnError:t.turnError,afterWork:t.afterWork,userOrdinal:t.userOrdinal,delivered:t.delivered,notified:t.notified,turnUser:t.turnUser,pendingReply:t.pendingReply,lastOwnerStep:t.lastOwnerStep??null,pendingNotice:t.pendingNotice??null,lastTurnDuration:t.lastTurnDuration??null,tu:{...t.tu},compacted:t.compacted===!0,compactTurn:t.compactTurn===!0,plan:t.plan,planPending:t.planPending?t.planPending.slice():[],livePlan:t.livePlan?t.livePlan.slice():null}}:e}}if(t.stepCount>0&&t.stepCount<=U&&!(F>0&&F<t.stepCount)&&prefixMatches(t)){i=t.items.slice(),restoreState(t),le=t.bytes,Te=t.stepCount,pe=t.stepCount===U,F===t.stepCount&&(re=se(),_e=i.length,Se=i.slice()),useStateCache&&Te<U&&(scCps.push({stepIndex:Te,maxSeq:T,state:se()}),reuseIds=t.stepIds,reuseIdsLen=Te)}}}else if(minSeq>0&&useStateCache){const sc=itemsStateCache.get(stateKey);if(sc){itemsStateCache.delete(stateKey),itemsStateCache.set(stateKey,sc);let validLen=0;if(refMatches(sc))validLen=sc.stepCount;else{const lim=Math.min(sc.stepCount,U,p.length);for(;validLen<lim&&stepRefId(p[validLen])===sc.stepIds[validLen];)validLen++}let best=null;for(let k=sc.checkpoints.length-1;k>=0;k--){const c=sc.checkpoints[k];if(c.stepIndex<=validLen&&c.maxSeq<minSeq){best=c;break}}if(best){restoreState(best.state),Te=best.stepIndex;for(let k=0;k<sc.checkpoints.length;k++){const c=sc.checkpoints[k];c.stepIndex<=best.stepIndex&&c.stepIndex%ITEMS_STATE_STRIDE===0&&scCps.push(c)}best.stepIndex>0&&best.stepIndex<U&&(!scCps.length||best.stepIndex-scCps[scCps.length-1].stepIndex>=ITEMS_STATE_STRIDE)&&scCps.push(best)}const hasFullStride=U<ITEMS_STATE_STRIDE||sc.checkpoints[0]?.stepIndex===ITEMS_STATE_STRIDE;sc.stepCount===U&&validLen===U&&(best!==null||hasFullStride)?stateExactHit=!0:validLen>0&&(reuseIds=sc.stepIds,reuseIdsLen=validLen)}else{const t=itemsCache.get(n.cacheKey);if(t&&!!t.trackTurnEnd===ce&&t.stepCount>0&&t.stepCount<=U&&t.maxSeq<minSeq&&prefixMatches(t)){restoreState(t),Te=t.stepCount,scCps.push({stepIndex:Te,maxSeq:T,state:se()}),reuseIds=t.stepIds,reuseIdsLen=Te}}}const saveState=useStateCache&&U>0&&!stateExactHit&&!(useItemsCache&&pe),buildStepIds=()=>{const ids=new Float64Array(U),copied=reuseIds?Math.min(reuseIdsLen,U):0;copied>0&&ids.set(reuseIds.subarray(0,copied));for(let k=copied;k<U;k++)ids[k]=stepRefId(p[k]);return ids};let A=null;const Pe=()=>({stepIds:buildStepIds(),stepsRef:refArr?new WeakRef(refArr):void 0,stepCount:U,deferredExt:ae,trackTurnEnd:ce,items:i.slice(),pendingCalls:$.slice(),maxSeq:T,lastText:S,turnError:_,afterWork:y,userOrdinal:D,delivered:O,notified:q,turnUser:R,pendingReply:a,lastOwnerStep:ge(L),pendingNotice,lastTurnDuration:td,bytes:le,tu:{...d},compacted:B,compactTurn:w,...fe()});function flushPendingNotice(t){if(!pendingNotice)return;const e=pendingNotice;pendingNotice=null,(!minSeq||t>=minSeq)&&i.push(promptNoticeItem(e.line,t,e.notice.text,e.notice.ts))}function we(t){Re(t);const e=p[t],Y=i.length;if(useItemsCache&&(le+=16),!e||typeof e!="object"){useItemsCache&&!pe&&t===U-1&&U<p.length&&le<=cap&&(A=Pe()),saveState&&t<U&&((t+1)%ITEMS_STATE_STRIDE===0||t===U-1)&&scCps.at(-1)?.stepIndex!==t+1&&scCps.push({stepIndex:t+1,maxSeq:T,state:se()}),F>0&&t===F-1&&(re=se(),_e=i.length,Se=i.slice());return}const k=typeof e.step_index=="number"?e.step_index:J+t,z=typeof e.native_step_index=="number"?e.native_step_index:k,l=validIdx(e.native_step_index)>=0?e.native_step_index:validIdx(e.step_index),o=k+1,prevSeq=T;o>T&&(T=o);sf.observeStep(e,l);const c=e.created_at||new Date().toISOString(),Q=e[STEP_IDENTITY]??stepIdentity(e),f=Q?`${o}@${Q}`:String(o),Ce=e.type==="PERSONA_AUTONOMOUS_WAKE";if(Ce||modelWork(e)){if(O&&(q||Ce||e[OBSERVED_WAKE])){if(ce&&a&&a.index<j)if(h){if(`${a.line}#turn_duration`===h)return{items:[makeTurnDuration(a)],toSeq:T,lastText:S,turnError:_,usage:d}}else if(!a.e){const mtd=makeTurnDuration(a);mtd.kind==="turn_duration"&&(td=mtd),!Z&&!E&&(!minSeq||a.seq>=minSeq)&&insertTurnDurationItem(i,mtd)}a=null,R="";const r=`${O}#-1`;if(h){if(r===h)return{items:[{id:r,seq:o,ts:c,role:"system",kind:"notice",wake:!0,text:"\u540E\u53F0\u4EFB\u52A1\u6709\u66F4\u65B0"}],toSeq:T,lastText:"",turnError:void 0,usage:d}}else!Z&&!E&&(!minSeq||o>=minSeq)&&i.push({id:r,seq:o,ts:c,role:"system",kind:"notice",wake:!0,text:"\u540E\u53F0\u4EFB\u52A1\u6709\u66F4\u65B0"});S="",y=!1,w=!1,_=void 0,L=null}O=completedReply(e)?f:"",q=!1}if(e.type==="PLANNER_RESPONSE"||e.type==="USER_INPUT"||e.type==="ERROR_MESSAGE")$.length=0,X.length=0;else if(e.type!=="GENERIC")$=clearPendingIdx($),X=clearPendingIdx(X);const ke=(x,e)=>ce?{index:J+t,seq:o,ts:c,line:f,userItemId:R,...x&&{c:1},...e&&{e:1}}:null;if(Ee&&!(h?h.startsWith(`${f}#`):Z.startsWith(`${f}#`))){switch(e.type){case"USER_INPUT":{if(e.source&&e.source!=="USER_EXPLICIT")break;const r=cleanUserText(e.content),s=isCompactCommand(r);D++;const m=typeof e.client_msg_id=="string"&&e.client_msg_id||n.clientMsgIdFor?.(z,r,D,e.created_at,e),g=!s&&(e.steered===!0||n.isSteeredInput?.(z,r,D,m)===!0);if(!g){flushPendingNotice(prevSeq);const lastItem=i.at(-1);if(lastItem&&lastItem.id===h)return{items:[lastItem],toSeq:T,lastText:S,turnError:_,usage:d}}if(!g&&ce&&a&&a.index<j&&h===`${a.line}#turn_duration`)return{items:[makeTurnDuration(a)],toSeq:T,lastText:S,turnError:_,usage:d};a=null,O="",q=!1,w=s,(!g||e.prompt_notice?.error)&&(L=e),_=te(),g?!R&&h.endsWith("#turn_duration")&&(R=userTurnItemId(f,r,e,n.includeMedia===!0)):(R=!s&&h.endsWith("#turn_duration")?userTurnItemId(f,r,e,n.includeMedia===!0):"",s||(S=""),y=!1);break}case"CHECKPOINT":d.contextTokens=0,B=!0,O&&(w=!0);break;case"PLANNER_RESPONSE":{const failure=plannerFailure(e);if(failure){if(sf.suppress(failure.kind,failure.text)){a=null,_=void 0;break}a=failure.kind==="error"||failure.kind==="cancelled"||failure.kind==="interrupted"&&S?ke(failure.kind!=="error",1):null;if(failure.kind==="error")_=plannerTurnError(e,failure.text,y,p,t);else _=void 0;break}_=void 0;const r=stepModel(e),s=stepUsage(e,r);r&&d.model&&r.toLowerCase()!==d.model.toLowerCase()&&(d.contextWindow=0),r&&(d.model=r),s.win&&(d.contextWindow=s.win),s.usage&&(s.ctx&&(d.contextTokens=s.ctx,B=!1),s.out&&(d.outputTokens+=s.out)),typeof e.content=="string"&&e.content.trim()&&(w||(S="1"),y=!0);const m=Array.isArray(e.tool_calls)?e.tool_calls:[];if(m.length){y=!0;for(let g=0;g<m.length;g++){const P=m[g];!P||typeof P!="object"||typeof P[LIVE_TOOL_USE_ID]=="string"&&P[LIVE_TOOL_USE_ID]||$.push({callId:`call_${f}_${g}`,idx:k,s:l>=0?l+1+g:-1})}}a=completedReply(e)&&!e.prompt_notice?.error?ke():null;_=te();break}case"GENERIC":a=isCancAgy(e.status)?ke(1,1):null,y=!0,typeof e[LIVE_TOOL_USE_ID]=="string"&&e[LIVE_TOOL_USE_ID]||takePending($,l);break;case"ERROR_MESSAGE":if(sf.suppress(isInterruptedErrorStep(e)?"interrupted":"error",e.error||e.content||"")){a=null,_=void 0;break}a=isInterruptedErrorStep(e)?S?ke(1,1):null:ke(0,1);break;case"SYSTEM_MESSAGE":case"CORTEX_STEP_TYPE_SYSTEM_MESSAGE":q=!!O;break;default:isCancAgy(e.status)&&(a=ke(1,1));break}return}if(minSeq>0&&o<minSeq){switch(e.type){case"USER_INPUT":{if(e.source&&e.source!=="USER_EXPLICIT")break;const r=cleanUserText(e.content),s=isCompactCommand(r);D++;const m=typeof e.client_msg_id=="string"&&e.client_msg_id||n.clientMsgIdFor?.(z,r,D,e.created_at,e),g=!s&&(e.steered===!0||n.isSteeredInput?.(z,r,D,m)===!0);if(!g&&ce&&a&&a.index<j&&!a.e){const mtd=makeTurnDuration(a);mtd.kind==="turn_duration"&&(td=mtd),a.seq>=minSeq&&insertTurnDurationItem(i,mtd)}!g&&flushPendingNotice(prevSeq),a=null,O="",q=!1,w=s,(!g||e.prompt_notice?.error)&&(L=e),g||(R="",s||(S=""),y=!1),_=g?te()||_:te();if(!s&&(!g||!R)){const uid=userTurnItemId(f,r,e,n.includeMedia===!0);uid&&(R=uid)}e.prompt_notice&&(pendingNotice={line:f,notice:e.prompt_notice},e.prompt_notice.error&&(_={...e.prompt_notice.error,turn_error_after_work:!1}));break}case"CHECKPOINT":d.contextTokens=0,B=!0,O&&(w=!0);break;case"PLANNER_RESPONSE":{const failure=plannerFailure(e);if(failure){if(sf.suppress(failure.kind,failure.text)){a=null,_=void 0;break}a=failure.kind==="error"||failure.kind==="cancelled"||failure.kind==="interrupted"&&S?ke(failure.kind!=="error",1):null,_=failure.kind==="error"?plannerTurnError(e,failure.text,y,p,t):void 0;break}_=void 0;const r=stepModel(e),s=stepUsage(e,r),m=Array.isArray(e.tool_calls)?e.tool_calls:[];r&&d.model&&r.toLowerCase()!==d.model.toLowerCase()&&(d.contextWindow=0),r&&(d.model=r),s.win&&(d.contextWindow=s.win),s.usage&&(s.ctx&&(d.contextTokens=s.ctx,B=!1),s.out&&(d.outputTokens+=s.out));if(m.length){y=!0;for(let u=0;u<m.length;u++){const I=m[u];if(!I||typeof I!="object")continue;const C=typeof I[LIVE_TOOL_USE_ID]=="string"&&I[LIVE_TOOL_USE_ID]?I[LIVE_TOOL_USE_ID]:"",M=isUpdateStepsTool(I.name)?parseUpdateSteps(I.args):null;if(C){if(M){W.delete(C),W.set(C,{plan:M,callAt:e.created_at});if(W.size>64)W.delete(W.keys().next().value)}}else{const b=l>=0?l+1+u:-1;X.push(M?{plan:M,callAt:e.created_at,s:b}:{s:b}),$.push({callId:`call_${f}_${u}`,idx:k,s:b})}}}typeof e.content=="string"&&e.content.trim()&&(w||(S=assistantPreview(cleanAssistantText(e.content.trim()))??S),y=!0),_=te(),a=completedReply(e)&&!e.prompt_notice?.error?ke():null;break}case"GENERIC":{a=isCancAgy(e.status)?ke(1,1):null,y=!0,L?.prompt_notice?.error&&(_=te());const r=typeof e[LIVE_TOOL_USE_ID]=="string"&&e[LIVE_TOOL_USE_ID]?e[LIVE_TOOL_USE_ID]:"",s=r?W.get(r):takePending(X,l),planOk=!!(s?.plan&&planResultSucceeded(e));r&&s&&W.delete(r),planOk&&(ne=applyPlanCandidate(ne,s.plan,e.created_at,s.callAt)),r||takePending($,l);break}case"SYSTEM_MESSAGE":case"CORTEX_STEP_TYPE_SYSTEM_MESSAGE":q=!!O;break;case"ERROR_MESSAGE":{if(sf.suppress(isInterruptedErrorStep(e)?"interrupted":"error",e.error||e.content||"")){a=null,_=void 0;break}if(isInterruptedErrorStep(e)){a=S?ke(1,1):null;break}a=ke(0,1);const r=e.error||e.content||"Error";_={turn_error:String(r),...isInlineMediaBudgetError(r)?{turn_error_kind:"user",turn_error_code:"media_budget_exceeded"}:{},...e.turn_error,...repeatedStreamTimeout(p,-1,t)?stalledContextError:{},turn_error_after_work:y};break}default:isCancAgy(e.status)&&(a=ke(1,1));break}}else switch(e.type){case"USER_INPUT":{if(e.source&&e.source!=="USER_EXPLICIT")break;const r=cleanUserText(e.content),s=isCompactCommand(r);D++;const m=typeof e.client_msg_id=="string"&&e.client_msg_id||n.clientMsgIdFor?.(z,r,D,e.created_at,e),g=!s&&(e.steered===!0||n.isSteeredInput?.(z,r,D,m)===!0);if(!g&&ce&&a&&a.index<j)if(h){if(`${a.line}#turn_duration`===h)return{items:[makeTurnDuration(a)],toSeq:T,lastText:S,turnError:_,usage:d}}else if(!a.e){const mtd=makeTurnDuration(a);mtd.kind==="turn_duration"&&(td=mtd),!Z&&!E&&(!minSeq||a.seq>=minSeq)&&insertTurnDurationItem(i,mtd)}if(!g&&!E)flushPendingNotice(prevSeq);if(a=null,O="",q=!1,w=s,(!g||e.prompt_notice?.error)&&(L=e),g||(R="",s||(S=""),y=!1),_=g?te()||_:te(),E)break;const P=i.length,v={seq:o,role:"user",ts:c,...m?{client_msg_id:m}:{},...g?{queued:!0}:{}};if(s)i.push({id:`${f}#0`,seq:o,role:"system",kind:"notice",text:"\u538B\u7F29\u4E0A\u4E0B\u6587",ts:c,...m?{client_msg_id:m}:{}});else{if(r){const u={id:`${f}#0`,kind:"text",text:r,...v};i.push(n.full?u:light(u))}if(n.includeMedia===!0&&Array.isArray(e.media)){const u=attachedImagePaths(r);for(const[I,C]of e.media.entries()){if(!isImageReference(C))continue;const M=C.uri&&localMediaPath(C.uri);if(M&&u.has(M))continue;const b=`${f}#media${I}`;i.push({id:b,kind:"image",...v,image:{mime:C.mime_type,data:"",lazy:!0}}),n.mediaItemId===b&&(ee=C)}}(!g||!R)&&i[P]?.role==="user"&&(R=i[P].id)}e.prompt_notice&&(pendingNotice={line:f,notice:e.prompt_notice},e.prompt_notice.error&&(_={...e.prompt_notice.error,turn_error_after_work:!1}));break}case"CHECKPOINT":{const r=stepUsage(e,stepModel(e)).ctx||d.contextTokens;if(d.contextTokens=0,B=!0,O&&(w=!0),E)break;i.push({id:`${f}#0`,seq:o,role:"system",kind:"notice",text:"\u4E0A\u4E0B\u6587\u5DF2\u538B\u7F29",ts:c,...r>0?{compact:{pre_tokens:r}}:{}});break}case"PLANNER_RESPONSE":{const failure=plannerFailure(e);if(failure){if(sf.suppress(failure.kind,failure.text)){a=null,_=void 0;break}a=failure.kind==="error"||failure.kind==="cancelled"||failure.kind==="interrupted"&&S?ke(failure.kind!=="error",1):null;if(failure.kind==="error"){const r=failure.text;_=plannerTurnError(e,r,y,p,t);if(E)break;const s=e.local_notice||String(r).startsWith("API Error:")?String(r):`API Error: ${r}`;i.push({id:`${f}#0`,seq:o,role:"assistant",kind:"text",text:s,ts:c})}else{if(failure.kind==="interrupted"&&!E){const m=L;m&&!m.prompt_notice&&!S&&i.push(promptNoticeItem(f,o,"已中断",c))}_=void 0}break}_=void 0;const r=stepModel(e),s=stepUsage(e,r),m=Array.isArray(e.tool_calls)?e.tool_calls:[];r&&d.model&&r.toLowerCase()!==d.model.toLowerCase()&&(d.contextWindow=0),r&&(d.model=r),s.win&&(d.contextWindow=s.win),s.usage&&(s.ctx&&(d.contextTokens=s.ctx,B=!1),s.out&&(d.outputTokens+=s.out));if(m.length){y=!0;for(let u=0;u<m.length;u++){const I=m[u];if(!I||typeof I!="object")continue;const C=typeof I[LIVE_TOOL_USE_ID]=="string"&&I[LIVE_TOOL_USE_ID]?I[LIVE_TOOL_USE_ID]:"",M=isUpdateStepsTool(I.name)?parseUpdateSteps(I.args):null;if(C){if(M){W.delete(C),W.set(C,{plan:M,callAt:e.created_at});if(W.size>64)W.delete(W.keys().next().value)}}else{const b=l>=0?l+1+u:-1;X.push(M?{plan:M,callAt:e.created_at,s:b}:{s:b})}}}if(E){if(typeof e.content=="string"&&e.content.trim()){const u=cleanAssistantText(e.content.trim()).trim();u&&!w&&(S=assistantPreview(u)??S),y=!0}_=te();break}let g=0,P=s.usage?[s.usage]:void 0;const v=u=>{r&&(u.model=r),P&&(u.usage=P,P=void 0),i.push(n.full?u:light(u))};typeof e.thinking=="string"&&e.thinking.trim()&&v({id:`${f}#${g++}`,seq:o,role:"assistant",kind:"thinking",text:e.thinking.trim(),ts:c});const tg=g;if(typeof e.content=="string"&&e.content.trim()){const u=cleanAssistantText(e.content.trim()).trim();y=!0,u&&(w||(S=assistantPreview(u)??S),v({id:`${f}#${g++}`,seq:o,role:"assistant",kind:"text",text:u,ts:c}))}m.length&&g===tg&&g++;for(let u=0;u<m.length;u++){const I=m[u];if(!I||typeof I!="object")continue;const C=typeof I[LIVE_TOOL_USE_ID]=="string"&&I[LIVE_TOOL_USE_ID]?I[LIVE_TOOL_USE_ID]:"",M=C||`call_${f}_${u}`,{toolName:b,toolInput:K}=mapToolCall(I.name||"tool",I.args);C||$.push({callId:M,idx:k,s:l>=0?l+1+u:-1}),v({id:`${f}#${g++}`,seq:o,role:"assistant",kind:"tool_use",tool_name:b,tool_input:K,tool_use_id:M,ts:c})}_=te(),a=completedReply(e)&&!e.prompt_notice?.error?ke():null;break}case"GENERIC":{a=isCancAgy(e.status)?ke(1,1):null,y=!0,L?.prompt_notice?.error&&(_=te());const r=typeof e[LIVE_TOOL_USE_ID]=="string"&&e[LIVE_TOOL_USE_ID]?e[LIVE_TOOL_USE_ID]:"",s=r?W.get(r):takePending(X,l),planOk=!!(s?.plan&&planResultSucceeded(e));if(r&&s&&W.delete(r),planOk&&(ne=applyPlanCandidate(ne,s.plan,e.created_at,s.callAt)),E)break;const m=r?void 0:takePending($,l),g=r||(m?m.callId:`call_${f}_0`);let P=e.error||e.content||"",v=0,u=null;if(hasExternalOutput(e)&&n.brainDir){const K=join(n.brainDir,".system_generated","steps",String(z),"output.txt");if(n.full){if(existsSync(K))try{P=readFileSync(K,"utf8")}catch{}}else if(ae)u={file:K,terminal:isTerminalGenericStep(e)};else{const ie=isTerminalGenericStep(e),de=Date.now(),be=getCachedExtSize(K,ie,de);if(be!==void 0)v=be;else try{const Ie=statSync(K);Ie.isFile()&&Ie.size>0&&(v=Ie.size,saveCachedExtSize(K,ie,Ie,de))}catch{}}}const I=e.error?String(e.error):cleanGenericOutput(P),C=!!e.error||agyStatus(e)==="ERROR"||agyStatus(e)==="CORTEX_STEP_STATUS_ERROR",M={id:`${f}#0`,seq:o,role:"user",kind:"tool_result",tool_use_id:g,text:I,is_error:C,ts:c,...planOk&&s.plan.snapshot?{plan_snapshot:s.plan.snapshot}:{}};let b=n.full?M:light(M);v>0&&(!b.full_size||v>b.full_size)&&(b={...b,full_size:v}),u&&Object.defineProperty(b,EXTERNAL_OUTPUT_META,{value:u});if(i.push(b),n.includeMedia===!0&&Array.isArray(e.media))for(const[K,ie]of e.media.entries()){if(!isImageReference(ie))continue;const de=`${f}#media${K}`;i.push({id:de,seq:o,role:"assistant",kind:"image",tool_use_id:g,ts:c,image:{mime:ie.mime_type,data:"",lazy:!0}}),n.mediaItemId===de&&(ee=ie)}break}case"SYSTEM_MESSAGE":case"CORTEX_STEP_TYPE_SYSTEM_MESSAGE":{if(q=!!O,E)break;const r=systemMessageTask(e.content);if(r){const s=Buffer.byteLength(r.detail),m=!n.full&&s>PAGE_TEXT;i.push({id:`${f}#0`,seq:o,role:"system",kind:"notice",text:[r.kind==="agent"?r.status?"\u5B50 Agent \u5B8C\u6210":"\u5B50 Agent":"",r.title].filter(Boolean).join(" \xB7 "),task:m?{...r,detail:clipTo(r.detail,PAGE_TEXT)}:r,...m?{full_size:s}:{},ts:c})}break}case"PERSONA_MODE_NOTICE":{if(E)break;const r={id:`${f}#0`,seq:o,role:"system",kind:"notice",text:String(e.content||""),ts:c};i.push(n.full?r:light(r));break}case"ERROR_MESSAGE":{if(sf.suppress(isInterruptedErrorStep(e)?"interrupted":"error",e.error||e.content||"")){a=null,_=void 0;break}if(isInterruptedErrorStep(e)){if(a=S?ke(1,1):null,!E){const m=L;m&&!m.prompt_notice&&!S&&i.push(promptNoticeItem(f,o,"\u5DF2\u4E2D\u65AD",c))}break}a=ke(0,1);const r=e.error||e.content||"Error";if(_={turn_error:String(r),...isInlineMediaBudgetError(r)?{turn_error_kind:"user",turn_error_code:"media_budget_exceeded"}:{},...e.turn_error,...repeatedStreamTimeout(p,-1,t)?stalledContextError:{},turn_error_after_work:y},E)break;const s=e.local_notice||String(r).startsWith("API Error:")?String(r):`API Error: ${r}`;i.push({id:`${f}#0`,seq:o,role:"assistant",kind:"text",text:s,ts:c});break}default:isCancAgy(e.status)&&(a=ke(1,1));break}if(h){for(let r=Y;r<i.length;r++)if(i[r].id===h)return{items:[i[r]],toSeq:T,lastText:S,turnError:_,usage:d}}else if(Z&&ee)return{items:[],toSeq:T,lastText:S,turnError:_,usage:d,media:ee};if(useItemsCache)for(let r=Y;r<i.length;r++)le+=itemWeight(i[r]);useItemsCache&&!pe&&t===U-1&&U<p.length&&le<=cap&&(A=Pe()),saveState&&t<U&&((t+1)%ITEMS_STATE_STRIDE===0||t===U-1)&&scCps.at(-1)?.stepIndex!==t+1&&scCps.push({stepIndex:t+1,maxSeq:T,state:se()}),F>0&&t===F-1&&(re=se(),_e=i.length,Se=i.slice())}function Ae(){const pendingItem=pendingNotice&&!E&&(!minSeq||T>=minSeq)?promptNoticeItem(pendingNotice.line,T,pendingNotice.notice.text,pendingNotice.notice.ts):null;const t={items:pendingItem?[...i,pendingItem]:i,toSeq:T,lastText:S,turnError:_,usage:d,...B?{compacted:!0}:{},...ne?{plan:ne}:{},...ee?{media:ee}:{},...E?{summaryState:{maxSeq:T,lastText:S,turnError:_,afterWork:y,userOrdinal:D,delivered:O,notified:q,lastOwnerStep:ge(L),pendingNotice,tu:{...d},compacted:B,compactTurn:w,...fe()}}:{}},persistState=()=>{saveState&&scCps.length>0&&saveItemsState(stateKey,{key:stateKey,slot:ke,brainDir:n.brainDir||"",stepCount:U,stepsRef:refArr?new WeakRef(refArr):void 0,stepIds:buildStepIds(),checkpoints:scCps,bytes:0})};if(useItemsCache&&!pe&&U>0){if(U===p.length)le<=cap?saveItemsSnapshot(n.cacheKey,{stepIds:buildStepIds(),stepsRef:refArr?new WeakRef(refArr):void 0,stepCount:p.length,deferredExt:ae,trackTurnEnd:ce,items:i,pendingCalls:$,maxSeq:T,lastText:S,turnError:_,afterWork:y,userOrdinal:D,delivered:O,notified:q,turnUser:R,pendingReply:a,lastOwnerStep:ge(L),pendingNotice,lastTurnDuration:td,bytes:le,tu:d,compacted:B,compactTurn:w,...fe(),result:t},ke,n.brainDir):(evictItemsCache(n.cacheKey,ke),persistState());else if(A)A.result={items:A.pendingNotice?[...A.items,promptNoticeItem(A.pendingNotice.line,A.maxSeq,A.pendingNotice.notice.text,A.pendingNotice.notice.ts)]:A.items,toSeq:A.maxSeq,lastText:A.lastText,turnError:A.turnError,usage:A.tu,...A.compacted?{compacted:!0}:{},...A.plan?{plan:A.plan}:{}},saveItemsSnapshot(n.cacheKey,A,ke,n.brainDir);else evictItemsCache(n.cacheKey,ke),persistState()}else if(minSeq>0)persistState();else if(xe){let k=weakItemsCache.get(p);for(k||weakItemsCache.set(p,k=new Map),k.delete(ye),k.set(ye,{result:t,pendingReply:a});k.size>16;)k.delete(k.keys().next().value)}let e=h?n.turnEnded===!0&&a&&a.index<j&&`${a.line}#turn_duration`===h?{...t,items:[makeTurnDuration(a)]}:pendingItem&&`${pendingNotice.line}#1`===h?{...t,items:[pendingItem]}:{...t,items:[]}:finishTurnDuration(t,!minSeq||!a||a.seq>=minSeq||!a.c?a:null,n.turnEnded,j);if(minSeq>0&&n.turnEnded===!0&&td&&!e.items.some(it=>it.kind==="turn_duration"))e={...e,items:[td,...e.items]};let Y;if(G){if(N){N.endPendingReply=a,N.nextStepIndex=p.length,N.nextByteOffset=n.checkpointEndByteOffset||0,G.push(N)}const k=new Set;for(let l=0;l<i.length;l++)i[l]?.kind==="turn_duration"&&k.add(i[l].id);for(const l of G){const o=p[l.stepIndex],c=p[l.nextStepIndex-1];l.minStepSeq=(typeof o?.step_index=="number"?o.step_index:l.stepIndex)+1,l.maxStepSeq=(typeof c?.step_index=="number"?c.step_index:l.nextStepIndex-1)+1,l.itemStartSeq=0,l.itemEndSeq=0,l.itemCount=0,l.pagePromptCount=0,l.hasUnclosedTailReply=!!(l.endPendingReply&&a&&l.endPendingReply===a),l.closedPendingReply=l.endPendingReply&&k.has(`${l.endPendingReply.line}#turn_duration`)?l.endPendingReply:null,delete l.endPendingReply}let z=0;for(let l=0;l<i.length;l++){const o=i[l];if(!o)continue;for(;z+1<G.length&&o.seq>G[z].maxStepSeq;)z++;const c=G[z];if(!c)break;c.itemCount++,c.itemStartSeq===0&&(c.itemStartSeq=o.seq),o.seq>c.itemEndSeq&&(c.itemEndSeq=o.seq);const Q=i[l-1];o.role==="user"&&(o.kind==="text"||o.kind==="image")&&!(Q?.role==="user"&&(Q?.kind==="text"||Q?.kind==="image")&&Q?.seq===o.seq)&&isPagePrompt(o)&&c.pagePromptCount++}Y=G}return re||ue||Y?{...e,...re?{capturedState:re,capturedItemCount:_e,capturedItems:Se}:{},...ue?{rawItems:t.items,pendingReply:a,endState:se()}:{},...Y?{checkpoints:Y}:{}}:e}return{startIndex:Te,runStep:we,finish:Ae}}function stepsToItems(steps,opts={}){const r=stepsToItemsCore(steps,opts);if(r.hit)return r.hit;for(let i=r.startIndex;i<steps.length;i++){const early=r.runStep(i);if(early)return early}return r.finish()}async function stepsToItemsAsync(steps,opts={}){const prio=normalizePriority(opts.priority??"normal"),ctrl=opts._ctrl||{prio,signal:opts.signal,wake:null,onPromote:null};if(ctrl.signal?.aborted)throw abortErr(ctrl.signal);const endHigh=prio>=2?beginHighWork():null;try{const r=stepsToItemsCore(steps,opts);if(r.hit)return r.hit;let t0=Date.now();for(let i=r.startIndex;i<steps.length;i++){const early=r.runStep(i);if(early)return early;(((i+1)&7)===0||steps[i]?.type==="GENERIC")&&(ctrl.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return r.finish()}finally{endHigh?.()}}const transcriptCache=new Map,transcriptRevisions=new Map,targetVerifyState=new Map,checkpointIndexes=new Map,MAX_CACHED_TRANSCRIPTS=128,MAX_TRANSCRIPT_REVISIONS=256,MAX_TRANSCRIPT_CACHE_BYTES=64*1024*1024,MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT=128*1024*1024,MAX_TRANSCRIPT_CACHE_WEIGHT=256*1024*1024,SMALL_TRANSCRIPT_BYTES=2*1024*1024,LARGE_TRANSCRIPT_BYTES=8*1024*1024,SMALL_TRANSCRIPT_QUOTA_BYTES=16*1024*1024,SMALL_TRANSCRIPT_QUOTA_WEIGHT=48*1024*1024,HUGE_TRANSCRIPT_READ_BYTES=16*1024*1024,TAIL_ANCHOR_BYTES=4096,FULL_PREFIX_VERIFY_BYTES=64*1024,VERIFY_EVERY_APPENDS=32,VERIFY_EVERY_MS=6e4,DEFERRED_VERIFY_IDLE_MS=1e4,SAMPLED_VERIFY_MIN_BYTES=8*1024*1024,MAX_INTERIOR_ANCHORS=7,SAMPLED_VERIFY_EVERY_APPENDS=64,SAMPLED_VERIFY_EVERY_MS=12e4,CHECKPOINT_STEP_STRIDE=512,MAX_CHECKPOINT_INDEXES=64,MAX_CHECKPOINT_INDEX_BYTES=8*1024*1024,RACY_SUBSEC_MS=25,RACY_SEC_MS=1e3;let transcriptCacheBytes=0,transcriptCacheWeight=0,transcriptReadSerial=0,checkpointIndexBytes=0,sampledVerifyMinBytes=SAMPLED_VERIFY_MIN_BYTES;function setSampledVerifyMinBytes(bytes){sampledVerifyMinBytes=typeof bytes=="number"&&bytes>0?bytes:SAMPLED_VERIFY_MIN_BYTES}function resolveSampledMinBytes(opts){return typeof opts?.sampledVerifyMinBytes=="number"&&opts.sampledVerifyMinBytes>0?opts.sampledVerifyMinBytes:sampledVerifyMinBytes}function createAnchorState(minBytes=sampledVerifyMinBytes){const baseStride=Math.max(TAIL_ANCHOR_BYTES*2,Math.floor(minBytes/2));return{baseStride,stride:baseStride,nextOffset:baseStride,anchors:[],pending:null}}function cloneAnchorState(st){return st?{baseStride:st.baseStride,stride:st.stride,nextOffset:st.nextOffset,anchors:st.anchors.slice(),pending:st.pending?{offset:st.pending.offset,buf:Buffer.from(st.pending.buf)}:null}:null}function pushInteriorAnchor(st,offset,buf){for(st.anchors.push({offset,len:buf.length,hash:bufferSampleHash(buf)}),st.nextOffset=offset+st.stride;st.anchors.length>MAX_INTERIOR_ANCHORS;){st.stride*=2;const first=st.anchors[0];st.anchors=[first,...st.anchors.slice(1).filter(a=>a.offset%st.stride===0)],st.nextOffset=Math.ceil(st.nextOffset/st.stride)*st.stride}}function feedAnchorState(st,buf,baseOffset){if(!st||!buf||buf.length===0)return st;const endOffset=baseOffset+buf.length;if(st.pending){const need=TAIL_ANCHOR_BYTES-st.pending.buf.length,expectOffset=st.pending.offset+st.pending.buf.length;if(baseOffset!==expectOffset)st.pending=null;else{const take=Math.min(need,buf.length);if(st.pending.buf=Buffer.concat([st.pending.buf,buf.subarray(0,take)]),st.pending.buf.length===TAIL_ANCHOR_BYTES){const done=st.pending;st.pending=null,pushInteriorAnchor(st,done.offset,done.buf)}else return st}}for(;st.nextOffset<endOffset;){const off=st.nextOffset;if(off<baseOffset){st.nextOffset=Math.ceil(baseOffset/st.stride)*st.stride;continue}const relStart=off-baseOffset,avail=buf.length-relStart;if(avail>=TAIL_ANCHOR_BYTES)pushInteriorAnchor(st,off,buf.subarray(relStart,relStart+TAIL_ANCHOR_BYTES));else{st.pending={offset:off,buf:Buffer.from(buf.subarray(relStart))};break}}return st}function verifySampledAnchorsSync(fd,targetSize,state,opts={}){if(!state||targetSize!==state.byteLength||targetSize<=0||!state.headHash||!state.tailAnchor?.length||!state.anchorState)return!1;if(!opts.skipHead){const headLen=Math.min(TAIL_ANCHOR_BYTES,targetSize),headBuf=readRange(fd,0,headLen);if(headBuf.length!==headLen||bufferSampleHash(headBuf)!==state.headHash)return!1}const tailStart=targetSize-state.tailAnchor.length;let tailBuf=null;if(!opts.skipTail&&(tailBuf=readRange(fd,tailStart,state.tailAnchor.length),tailBuf.length!==state.tailAnchor.length||!tailBuf.equals(state.tailAnchor)))return!1;for(const a of state.anchorState.anchors){if(a.offset+a.len>targetSize)return!1;if(tailBuf&&a.offset>=tailStart&&a.offset+a.len<=targetSize){if(bufferSampleHash(tailBuf,a.offset-tailStart,a.offset-tailStart+a.len)!==a.hash)return!1;continue}const buf=readRange(fd,a.offset,a.len);if(buf.length!==a.len||bufferSampleHash(buf)!==a.hash)return!1}return!0}async function verifySampledAnchorsAsync(handle,targetSize,state,ctrl,opts={}){if(!state||targetSize!==state.byteLength||targetSize<=0||!state.headHash||!state.tailAnchor?.length||!state.anchorState)return!1;if(!opts.skipHead){const headLen=Math.min(TAIL_ANCHOR_BYTES,targetSize),headBuf=await readRangeAsync(handle,0,headLen,ctrl);if(headBuf.length!==headLen||bufferSampleHash(headBuf)!==state.headHash)return!1}const tailStart=targetSize-state.tailAnchor.length;let tailBuf=null;if(!opts.skipTail&&(tailBuf=await readRangeAsync(handle,tailStart,state.tailAnchor.length,ctrl),tailBuf.length!==state.tailAnchor.length||!tailBuf.equals(state.tailAnchor)))return!1;for(const a of state.anchorState.anchors){if(a.offset+a.len>targetSize)return!1;if(tailBuf&&a.offset>=tailStart&&a.offset+a.len<=targetSize){if(bufferSampleHash(tailBuf,a.offset-tailStart,a.offset-tailStart+a.len)!==a.hash)return!1;continue}const buf=await readRangeAsync(handle,a.offset,a.len,ctrl);if(buf.length!==a.len||bufferSampleHash(buf)!==a.hash)return!1}return!0}function recordTargetVerified(target,info,fileMeta,byteLength,hash,verifiedAt,metaStable){if(!target||!info||!hash)return;for(targetVerifyState.delete(target),targetVerifyState.set(target,{fileMeta,dev:info.dev,ino:info.ino,byteLength,hash,verifiedAt,metaStable:!!metaStable});targetVerifyState.size>MAX_TRANSCRIPT_REVISIONS;)targetVerifyState.delete(targetVerifyState.keys().next().value)}function clearTargetVerifyState(target){target&&targetVerifyState.delete(target)}function hasTargetVerifyHashConflict(target,state,info,fileMeta){if(!target||!state||!info||Number(info.size)!==state.byteLength)return!1;const shared=targetVerifyState.get(target);if(shared&&shared.dev===info.dev&&shared.ino===info.ino&&shared.fileMeta===fileMeta&&shared.byteLength===state.byteLength&&shared.hash!==state.hash)return!0;const tc=transcriptCache.get(target);return!!(tc&&tc!==state&&tc.dev===info.dev&&tc.ino===info.ino&&tc.fileMeta===fileMeta&&tc.byteLength===state.byteLength&&tc.hash!==state.hash)}function inheritTargetVerification(target,state,info,expectedFileMeta){if(!target||!state||!info)return null;const shared=targetVerifyState.get(target);if(!shared||shared.dev!==info.dev||shared.ino!==info.ino||shared.byteLength!==state.byteLength||shared.hash!==state.hash||shared.fileMeta!==expectedFileMeta)return null;const sameFileMeta=state.fileMeta===expectedFileMeta;if(sameFileMeta&&state.unverifiedAppends===0&&(state.verifiedAt||0)>=shared.verifiedAt&&(state.metaStable||!shared.metaStable))return null;return targetVerifyState.delete(target),targetVerifyState.set(target,shared),shared}function willBeHugeRead(info,fileMeta,state,minBytes){const size=Number(info.size);if(size<=HUGE_TRANSCRIPT_READ_BYTES)return!1;if(!state||state.dev!==info.dev||state.ino!==info.ino||size<state.byteLength)return!0;if(size===state.byteLength)return!(state.byteLength>minBytes&&fileMeta===state.fileMeta&&state.anchorState&&state.hasher);if(size-state.parsedOffset>HUGE_TRANSCRIPT_READ_BYTES)return!0;const anchorStart=state.byteLength-(state.tailAnchor?.length||0);if(state.parsedOffset<anchorStart)return!0;if(state.byteLength>minBytes&&state.anchorState&&state.hasher)return!1;return state.byteLength>HUGE_TRANSCRIPT_READ_BYTES}function deleteCheckpointIndex(target){const old=checkpointIndexes.get(target);old&&(checkpointIndexes.delete(target),checkpointIndexBytes-=old.bytes)}function clearCheckpointIndexes(targetOrBrainDir){if(!targetOrBrainDir){checkpointIndexes.clear(),checkpointIndexBytes=0;return}if(checkpointIndexes.has(targetOrBrainDir)){deleteCheckpointIndex(targetOrBrainDir);return}const p1=targetOrBrainDir.endsWith("/")||targetOrBrainDir.endsWith("\\")?targetOrBrainDir:targetOrBrainDir+sep,p2=targetOrBrainDir.endsWith("/")||targetOrBrainDir.endsWith("\\")?targetOrBrainDir:`${targetOrBrainDir}/`;for(const[k,v]of[...checkpointIndexes])(v.brainDir===targetOrBrainDir||k.startsWith(p1)||k.startsWith(p2))&&deleteCheckpointIndex(k)}function estimateCheckpointIndexBytes(idx){let n=1024;for(const b of idx.blocks||[])n+=512+objWeight(b.mapState);return n}function saveCheckpointIndex(target,index){if(!target||!index||!Array.isArray(index.blocks)||index.blocks.length<2)return;deleteCheckpointIndex(target);const bytes=estimateCheckpointIndexBytes(index);if(bytes>MAX_CHECKPOINT_INDEX_BYTES)return;for(;checkpointIndexes.size>=MAX_CHECKPOINT_INDEXES||checkpointIndexBytes+bytes>MAX_CHECKPOINT_INDEX_BYTES;){const oldest=checkpointIndexes.keys().next();if(oldest.done)break;deleteCheckpointIndex(oldest.value)}index.bytes=bytes,checkpointIndexes.set(target,index),checkpointIndexBytes+=bytes}function getCheckpointIndex(target){const idx=checkpointIndexes.get(target);return idx&&(checkpointIndexes.delete(target),checkpointIndexes.set(target,idx)),idx}function getCachedTranscriptSteps(target,expected){if(!target||!expected)return null;const cached=transcriptCache.get(target);if(!cached||cached.dev!==expected.dev||cached.ino!==expected.ino||cached.byteLength<expected.byteLength||cached.baseSteps.length<expected.stepCount)return null;if(expected.receiptVersion!==void 0&&cached.receiptVersion!==expected.receiptVersion)return null;return touchCachedTranscript(target,cached),cached.baseSteps}function createRawCheckpointTracker(){return{valid:!0,blocks:[],lastStepIdx:-1/0,nextTarget:0}}function trackRawCheckpointWrite(tracker,lineStartOffset,prevLen,out,state,writtenAt,replaced){if(!tracker||!tracker.valid)return;if(state.branch||state.tail||state.restored){tracker.valid=!1,tracker.blocks.length=0;return}if(!replaced&&out.length===prevLen+1&&writtenAt===prevLen){const idx=out[prevLen]?.step_index;if(!Number.isInteger(idx)||idx<=tracker.lastStepIdx){tracker.valid=!1,tracker.blocks.length=0;return}tracker.lastStepIdx=idx,prevLen===tracker.nextTarget&&(tracker.blocks.push({stepIndex:prevLen,byteOffset:lineStartOffset}),tracker.nextTarget=prevLen+CHECKPOINT_STEP_STRIDE);return}if(replaced&&out.length===prevLen&&writtenAt===prevLen-1){const lastBlockStart=tracker.blocks.length?tracker.blocks[tracker.blocks.length-1].stepIndex:0,lastStep=out[prevLen-1];if(!Number.isInteger(lastStep?.step_index)||writtenAt<lastBlockStart||lastStep.step_index!==tracker.lastStepIdx){tracker.valid=!1,tracker.blocks.length=0}return}tracker.valid=!1,tracker.blocks.length=0}function extendTailAnchor(prev,added){if(added.length>=TAIL_ANCHOR_BYTES)return Buffer.from(added.subarray(added.length-TAIL_ANCHOR_BYTES));const keep=Math.min(prev.length,TAIL_ANCHOR_BYTES-added.length);return Buffer.concat([prev.subarray(prev.length-keep),added])}function transcriptEntryWeight(rawSize,baseSteps,committedSteps,committedTail,committedRestored,wakeSteps,tailAnchor){let n=rawSize+baseSteps.length*256+(tailAnchor?.length||0);if(committedSteps&&committedSteps!==baseSteps&&(n+=committedSteps.length*8),Array.isArray(committedTail)&&committedTail.length&&(n+=stepsWeightRange(committedTail)),Array.isArray(committedRestored)&&committedRestored.length&&(n+=committedRestored.length*8),wakeSteps&&wakeSteps!==baseSteps){n+=wakeSteps.length*8;for(let i=0;i<wakeSteps.length;i++)wakeSteps[i]!==baseSteps[i]&&(n+=stepWeight(wakeSteps[i]))}return n}function deleteTranscriptCache(target){const existing=transcriptCache.get(target);existing&&(transcriptCache.delete(target),transcriptCacheBytes-=existing.byteLength,transcriptCacheWeight-=existing.weight)}function updateTranscriptCacheWeight(target,entry){const next=transcriptEntryWeight(entry.byteLength,entry.baseSteps,entry.committedSteps,entry.committedTail,entry.committedRestored,entry.transcript.steps,entry.tailAnchor);if(next===entry.weight)return;const tier=transcriptCacheTier(entry),ordinary=tier<2,weightCap=ordinary?MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT:MAX_TRANSCRIPT_CACHE_WEIGHT;if(transcriptCacheWeight+=next-entry.weight,entry.weight=next,entry.weight>weightCap){deleteTranscriptCache(target);return}let ordinaryWeight=0,smallBytes=0,smallWeight=0;for(const v of transcriptCache.values())transcriptCacheTier(v)<2&&(ordinaryWeight+=v.weight),v.byteLength<=SMALL_TRANSCRIPT_BYTES&&(smallBytes+=v.byteLength,smallWeight+=v.weight);const incomingLarge=entry.byteLength>LARGE_TRANSCRIPT_BYTES,fits=()=>transcriptCacheWeight<=MAX_TRANSCRIPT_CACHE_WEIGHT&&(!ordinary||ordinaryWeight<=MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT),evictAtPass=(pass,protectSmall)=>{for(const[k,v]of transcriptCache){if(fits())break;const otherTier=transcriptCacheTier(v);if(k===target||otherTier>pass)continue;const isSmall=v.byteLength<=SMALL_TRANSCRIPT_BYTES;if(protectSmall&&isSmall&&smallBytes<=SMALL_TRANSCRIPT_QUOTA_BYTES&&smallWeight<=SMALL_TRANSCRIPT_QUOTA_WEIGHT)continue;deleteTranscriptCache(k),otherTier<2&&(ordinaryWeight-=v.weight),isSmall&&(smallBytes-=v.byteLength,smallWeight-=v.weight)}};for(let pass=0;pass<=tier&&!fits();pass++)evictAtPass(pass,incomingLarge),!fits()&&!ordinary&&evictAtPass(pass,!1);fits()||deleteTranscriptCache(target)}function bufferSampleHash(buf,start,end){const sample=start===void 0?buf:buf.subarray(start,end);return createHash("sha256").update(sample).digest("hex")}function readRange(fd,offset,length){if(length<=0)return Buffer.alloc(0);const buf=Buffer.allocUnsafe(length);let done=0;for(;done<length;){const n=readSync(fd,buf,done,length-done,offset+done);if(n<=0)return buf.subarray(0,done);done+=n}return buf}function hashPrefix(fd,size){const hasher=createHash("sha256"),chunk=Buffer.allocUnsafe(Math.min(Math.max(size,1),65536));let pos2=0;for(;pos2<size;){const n=readSync(fd,chunk,0,Math.min(chunk.length,size-pos2),pos2);if(n<=0)break;hasher.update(n===chunk.length?chunk:chunk.subarray(0,n)),pos2+=n}return{hasher,hash:hasher.copy().digest("hex"),bytesRead:pos2}}function reviseTranscript(state,value,safe,...changed){safe||(state.structural=createHash("sha256").update(state.structural||"").update("\n").update(String(value)).digest("hex").slice(0,20)),state.revision=createHash("sha256").update(value).digest("hex").slice(0,20),state.safeUpdates=state.safeUpdates!==false&&safe;const updates=new Set(state.updates||[]);for(const list of changed)for(const step of Array.isArray(list)?list:[list])Number.isInteger(step?.step_index)&&updates.add(step.step_index+1);state.updates=[...updates].sort((a,b)=>a-b)}function applyTranscriptLine(line,out,state,onWrite){const trimmed=line.trim();if(trimmed)try{const step=JSON.parse(trimmed),previous=out.at(-1),index=step?.step_index;let at=out.length,replacedFlag=!1;if(Number.isInteger(index)&&Number.isInteger(previous?.step_index)&&index<=previous.step_index){if(step.type==="GENERIC"){const priorIndex=out.findLastIndex(candidate=>candidate.step_index===index&&candidate.type===step.type&&candidate.created_at===step.created_at),prior=out[priorIndex],notice=prior&&priorBackgroundNotice(prior);if(notice){Object.defineProperty(step,backgroundStart,{value:notice}),Object.defineProperty(step,STEP_IDENTITY,{value:prior[STEP_IDENTITY]}),JSON.stringify(prior)!==JSON.stringify(step)&&reviseTranscript(state,trimmed,step.type==="GENERIC"&&!prior.media?.length&&!step.media?.length||renderedStepShape(prior)===renderedStepShape(step),step),out[priorIndex]=step,state.restored?.includes(prior)&&(state.restored=state.restored.map(candidate=>candidate===prior?step:candidate)),onWrite?.(priorIndex,!0);return}}if(index<=state.restored?.at(-1).step_index){const restored=new Set(state.restored);reviseTranscript(state,trimmed,!1,state.restored),state.restored=void 0;let w=0;for(let i=0;i<out.length;i++)restored.has(out[i])||(out[w++]=out[i]);out.length=w}const floor=out.findLastIndex(s=>s.step_index<=index);if(index<previous.step_index&&out[floor]?.step_index!==index)at=floor+1,reviseTranscript(state,trimmed,!1,step);else if(index<previous.step_index&&floor>=0&&out[floor].step_index===index&&/^(?:CORTEX_STEP_STATUS_)?(?:RUNNING|PENDING|IN_PROGRESS|QUEUED)$/i.test(String(out[floor].status||"").trim())&&step.type===out[floor].type&&step.created_at===out[floor].created_at){Object.defineProperty(step,STEP_IDENTITY,{value:out[floor][STEP_IDENTITY]}),JSON.stringify(out[floor])!==JSON.stringify(step)&&reviseTranscript(state,JSON.stringify(step),isSafeStepUpdate(out[floor],step),step),out[floor]=step,onWrite?.(floor,!0);return}else{const replaced=out.splice(out.findLastIndex(s=>s.step_index<index)+1);replacedFlag=replaced.length===1&&index===previous.step_index,index<previous.step_index||step.type!==previous.type||step.created_at!==previous.created_at?(state.branch=createHash("sha256").update(state.branch).update(`
`).update(trimmed).digest("hex").slice(0,20),state.structural=createHash("sha256").update(state.structural||"").update("\n").update(trimmed).digest("hex").slice(0,20),state.revision="",state.updates=[],state.safeUpdates=!1,state.tail=replaced):JSON.stringify(previous)!==JSON.stringify(step)&&reviseTranscript(state,JSON.stringify(step),isSafeStepUpdate(previous,step),step),at=out.length}}else if(index>state.tail?.at(-1).step_index){const tail=state.tail;if(state.tail=void 0,previous?.step_index<tail.at(-1).step_index){const rest=out.splice(out.findLastIndex(s=>s.step_index<tail[0].step_index)+1),merged=tail.concat(rest).sort((a,b)=>a.step_index-b.step_index);for(let i=0;i<merged.length;i++)out.push(merged[i]);at=out.length,state.restored=tail,reviseTranscript(state,trimmed,!1,tail)}}step&&typeof step=="object"&&Object.defineProperty(step,STEP_IDENTITY,{value:stepIdentity(step,state.branch)}),out.splice(at,0,step),onWrite?.(at,replacedFlag)}catch{}}function applyTranscriptText(text,out,state){for(let p=0;p<=text.length;){const nl=text.indexOf(`
`,p);if(applyTranscriptLine(text.slice(p,nl<0?text.length:nl),out,state),nl<0)break;p=nl+1}}function applyTranscriptBufferSync(buf,start,end,out,state,cpTracker,baseByteOffset=0){for(let p=start;p<end;){const nl=buf.indexOf(10,p),lineEnd=nl>=0&&nl<end?nl:end,prevLen=out.length,lineOff=baseByteOffset+p;applyTranscriptLine(buf.subarray(p,lineEnd).toString("utf8"),out,state,cpTracker?(at,rep)=>trackRawCheckpointWrite(cpTracker,lineOff,prevLen,out,state,at,rep):void 0),p=nl>=0&&nl<end?nl+1:end}}async function applyTranscriptBufferAsync(buf,start,end,out,state,ctrl,cpTracker,baseByteOffset=0){let t0=Date.now(),n=0;for(let p=start;p<end;){const nl=buf.indexOf(10,p),lineEnd=nl>=0&&nl<end?nl:end,lineLen=lineEnd-p,prevLen=out.length,lineOff=baseByteOffset+p;applyTranscriptLine(buf.subarray(p,lineEnd).toString("utf8"),out,state,cpTracker?(at,rep)=>trackRawCheckpointWrite(cpTracker,lineOff,prevLen,out,state,at,rep):void 0),p=nl>=0&&nl<end?nl+1:end,(((++n&7)===0||lineLen>=32768)&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0))&&(await yieldCooperative(ctrl),t0=Date.now())}}async function parseTranscriptBufferAsync(buf,baseSteps,baseBranch,baseNativeRevision,baseTail,baseRestored,ctrl,baseStructural){const lastNl=buf.lastIndexOf(10),completeLen=lastNl>=0?lastNl+1:0,committedSteps=baseSteps?baseSteps.slice():[],committedState={branch:baseBranch||"",revision:baseNativeRevision||"",tail:baseTail,restored:baseRestored,structural:baseStructural||""},cpTracker=!baseSteps&&completeLen===buf.length?createRawCheckpointTracker():null;completeLen>0&&await applyTranscriptBufferAsync(buf,0,completeLen,committedSteps,committedState,ctrl,cpTracker,0);let out=committedSteps,state=committedState;return completeLen<buf.length&&(out=committedSteps.slice(),state={...committedState},await applyTranscriptBufferAsync(buf,completeLen,buf.length,out,state,ctrl)),Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{out,branch:state.branch,nativeRevision:state.revision,structural:state.structural||"",committedSteps,committedBranch:committedState.branch,committedNativeRevision:committedState.revision,committedStructural:committedState.structural||"",committedTail:committedState.tail,committedRestored:committedState.restored,updates:state.updates||[],safeUpdates:state.safeUpdates,completeLen,rawCheckpoints:cpTracker?.valid&&cpTracker.blocks.length>=2?cpTracker.blocks:null}}function parseTranscriptBuffer(buf,baseSteps,baseBranch,baseNativeRevision,baseTail,baseRestored,baseStructural){const lastNl=buf.lastIndexOf(10),completeLen=lastNl>=0?lastNl+1:0,committedSteps=baseSteps?baseSteps.slice():[],committedState={branch:baseBranch||"",revision:baseNativeRevision||"",tail:baseTail,restored:baseRestored,structural:baseStructural||""},cpTracker=!baseSteps&&completeLen===buf.length?createRawCheckpointTracker():null;completeLen>0&&applyTranscriptBufferSync(buf,0,completeLen,committedSteps,committedState,cpTracker,0);let out=committedSteps,state=committedState;return completeLen<buf.length&&(out=committedSteps.slice(),state={...committedState},applyTranscriptText(buf.subarray(completeLen).toString("utf8"),out,state)),Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{out,branch:state.branch,nativeRevision:state.revision,structural:state.structural||"",committedSteps,committedBranch:committedState.branch,committedNativeRevision:committedState.revision,committedStructural:committedState.structural||"",committedTail:committedState.tail,committedRestored:committedState.restored,updates:state.updates||[],safeUpdates:state.safeUpdates,completeLen,rawCheckpoints:cpTracker?.valid&&cpTracker.blocks.length>=2?cpTracker.blocks:null}}function buildWakeTranscript(baseSteps,branch,baseRevision,compact,volatile,receiptInfo,receiptFile,updates={},generation="",updateVersion=0,structural=""){const handoffSteps=applyHandoffIdentities(baseSteps,branch,receiptFile?dirname(receiptFile):"");if(!volatile&&!receiptInfo?.isFile())return{steps:handoffSteps,branch,revision:baseRevision,compact,updates,generation,structural,updateVersion};const links=new Set(volatile);if(receiptInfo?.isFile())try{for(const link of readFileSync(receiptFile,"utf8").split(`
`))link&&links.add(link)}catch{}const{steps,witness}=applyWakeReceipts(handoffSteps,links);return{steps,branch,revision:witness?`${baseRevision}:wake:${witness}`:baseRevision,compact,updates,generation:witness?[generation,`wake:${witness}`].filter(Boolean).join(":"):generation,structural,updateVersion}}
const activeTranscriptBrains = new Map();

function transcriptCacheTier(entry) {
  return activeTranscriptBrains.has(entry.brainDir) ? 4 : entryTier(entry.brainDir, entry.cold);
}

function protectActiveTranscript(brainDir) {
  activeTranscriptBrains.set(brainDir, (activeTranscriptBrains.get(brainDir) || 0) + 1);
  let released = false;
  return () => {
    if (released) return;
    released = true;
    const remaining = activeTranscriptBrains.get(brainDir) - 1;
    if (remaining > 0) {
      activeTranscriptBrains.set(brainDir, remaining);
      return;
    }
    activeTranscriptBrains.delete(brainDir);
    rebudgetTranscriptBrain(brainDir, true);
  };
}

function rebudgetTranscriptBrain(brainDir,turnEnded=!1){if(activeTranscriptBrains.has(brainDir)||isProtectedBrain(brainDir)||hasPagingLease(brainDir))return;for(const[target,entry]of[...transcriptCache]){if(entry.brainDir!==brainDir||transcriptCache.get(target)!==entry)continue;if(turnEnded&&exceedsOrdinaryBudget(entry)){pinPagingBrain(brainDir);return}storeTranscriptCache(target,entry)}}function releaseColdTranscriptCaches(brainDir,minBytes=0){if(!brainDir||activeTranscriptBrains.has(brainDir)||isProtectedBrain(brainDir)||hasPagingLease(brainDir))return;let dropped=!1;for(const[target,entry]of[...transcriptCache])entry.brainDir===brainDir&&entry.byteLength>minBytes&&(deleteTranscriptCache(target),dropped=!0);for(const[key,entry]of[...itemsCache])entry.brainDir===brainDir&&(dropped||minBytes<=0||entry.bytes>minBytes)&&deleteItemsCacheKey(key);for(const[key,entry]of[...itemsStateCache])entry.brainDir===brainDir&&(dropped||minBytes<=0||entry.bytes>minBytes)&&deleteItemsStateCacheKey(key)}function exceedsOrdinaryBudget(e){return e.byteLength>MAX_TRANSCRIPT_CACHE_BYTES||e.weight>MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT}

function storeTranscriptCache(target,entry){deleteTranscriptCache(target);const tier=transcriptCacheTier(entry),ordinary=tier<2;if(entry.weight>MAX_TRANSCRIPT_CACHE_WEIGHT||ordinary&&exceedsOrdinaryBudget(entry))return;let ob=0,ow=0,sb=0,sw=0;for(const o of transcriptCache.values())transcriptCacheTier(o)<2&&(ob+=o.byteLength,ow+=o.weight),o.byteLength<=SMALL_TRANSCRIPT_BYTES&&(sb+=o.byteLength,sw+=o.weight);const big=entry.byteLength>LARGE_TRANSCRIPT_BYTES,bwFit=()=>(!ordinary||ob+entry.byteLength<=MAX_TRANSCRIPT_CACHE_BYTES&&ow+entry.weight<=MAX_ORDINARY_TRANSCRIPT_CACHE_WEIGHT)&&transcriptCacheWeight+entry.weight<=MAX_TRANSCRIPT_CACHE_WEIGHT,fits=()=>transcriptCache.size<MAX_CACHED_TRANSCRIPTS&&bwFit(),evict=(pass,keepSmall)=>{for(const[k,o]of transcriptCache){if(fits())break;const ot=transcriptCacheTier(o);if(ot>pass)continue;const sm=o.byteLength<=SMALL_TRANSCRIPT_BYTES;if(keepSmall&&sm&&!bwFit()&&sb<=SMALL_TRANSCRIPT_QUOTA_BYTES&&sw<=SMALL_TRANSCRIPT_QUOTA_WEIGHT)continue;deleteTranscriptCache(k),ot<2&&(ob-=o.byteLength,ow-=o.weight),sm&&(sb-=o.byteLength,sw-=o.weight)}};for(let p=0;p<=tier&&!fits();p++)evict(p,big),!fits()&&!ordinary&&evict(p,!1);fits()&&(transcriptCache.set(target,entry),transcriptCacheBytes+=entry.byteLength,transcriptCacheWeight+=entry.weight)}
function forkReplyPosition(itemId,steps){const legacy=!itemId.includes("@"),item=stepsToItems(steps).items.find(entry=>entry.role==="assistant"&&entry.kind==="text"&&(entry.id===itemId||legacy&&entry.id.replace(/@[^#]+/,"")===itemId));return item?steps.findIndex((entry,index)=>entry?.type==="PLANNER_RESPONSE"&&(entry.step_index??index)+1===item.seq):-1}function forkStepIndex(index,trajectory){if(trajectory[index]?.type!=="CORTEX_STEP_TYPE_PLANNER_RESPONSE")return;const nextInput=trajectory.findIndex((entry,position)=>position>index&&entry?.type==="CORTEX_STEP_TYPE_USER_INPUT"&&(!entry.metadata?.source||entry.metadata.source==="CORTEX_STEP_SOURCE_USER_EXPLICIT"));return(nextInput<0?trajectory.length:nextInput)-1}function fileStatKey(info) {
  return [info?.dev, info?.ino, info?.size, info?.mtimeNs, info?.ctimeNs].join(":");
}

function wakeVersion(receiptInfo, volatile, brainDir = "") {
  return [fileStatKey(receiptInfo), volatile?.ver ?? volatile?.size, handoffReceiptVersion(brainDir)].join(":");
}

function transcriptVersion(brainDir, full = false) {
  const logs = join(brainDir, ".system_generated", "logs");
  const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
  let target = file, info;
  try {
    info = statSync(target, { bigint: true });
  } catch {
    if (full) {
      target = join(logs, "transcript.jsonl");
      try { info = statSync(target, { bigint: true }); } catch {}
    }
  }
  if (!info) return null;
  let receiptInfo;
  try { receiptInfo = lstatSync(join(brainDir, WAKE_RECEIPTS), { bigint: true, throwIfNoEntry: false }); } catch {}
  const fileMeta = fileStatKey(info);
  const receiptVersion = wakeVersion(receiptInfo, volatileWakes.get(brainDir), brainDir);
  return {
    target,
    sourceFull: target === file,
    fileMeta,
    receiptVersion,
    key: [target, fileMeta, receiptVersion].join(":"),
    size: Number(info.size),
    mtimeMs: Number(info.mtimeMs),
    settled: Math.max(Number(info.mtimeMs), Number(info.ctimeMs)) <= Date.now() - RACY_SEC_MS,
  };
}

// A derived cache may only outlive a parse whose prefix has been fully verified.
const verifiedSnapshots = new WeakMap();

function markVerifiedSnapshot(transcript, target, meta, unverifiedAppends) {
  if (!unverifiedAppends) {
    verifiedSnapshots.set(transcript, { target, fileMeta: meta.fileMeta, receiptVersion: meta.receiptVersion });
  }
  return transcript;
}

function verifiedTranscriptVersion(transcript, version) {
  const source = verifiedSnapshots.get(transcript);
  return !!version?.settled && !!source && source.target === version.target &&
    source.fileMeta === version.fileMeta && source.receiptVersion === version.receiptVersion &&
    transcript.compact !== version.sourceFull;
}

const transcriptCursors = new WeakMap();

function hasCachedTranscript(target) {
  return !!target && transcriptCache.has(target);
}

function attachTranscriptCursor(transcript, target, entry, hasWakeReceipts) {
  if (!transcript || !entry || !target) return transcript;
  transcriptCursors.set(transcript, {
    target,
    brainDir: entry.brainDir,
    compact: !!transcript.compact,
    dev: entry.dev,
    ino: entry.ino,
    fileMeta: entry.fileMeta,
    metaStable: entry.metaStable,
    receiptVersion: entry.receiptVersion,
    byteLength: entry.byteLength,
    parsedOffset: entry.parsedOffset,
    hash: entry.hash,
    hasher: entry.hasher,
    headHash: entry.headHash,
    tailAnchor: entry.tailAnchor,
    anchorState: entry.anchorState || null,
    rawCheckpoints: entry.rawCheckpoints || null,
    unverifiedAppends: entry.unverifiedAppends,
    verifiedAt: entry.verifiedAt,
    committedBranch: entry.committedBranch,
    committedNativeRevision: entry.committedNativeRevision,
    hasCommittedTail: !!(entry.committedTail?.length),
    hasCommittedRestored: !!(entry.committedRestored?.length),
    branch: entry.branch,
    baseRevision: entry.baseRevision,
    baseUpdates: entry.baseUpdates,
    baseGeneration: entry.baseGeneration,
    baseStructural: entry.baseStructural || "",
    committedStructural: entry.committedStructural || entry.baseStructural || "",
    baseUpdateVersion: entry.baseUpdateVersion,
    hasWakeReceipts: !!hasWakeReceipts,
    committedStepsRef: new WeakRef(entry.committedSteps),
    baseStepsRef: new WeakRef(entry.baseSteps),
  });
  return transcript;
}

function getTranscriptRawCheckpoints(transcript) {
  const src = transcriptCursors.get(transcript);
  if (!src || !Array.isArray(src.rawCheckpoints) || src.rawCheckpoints.length < 2) return null;
  if (src.hasWakeReceipts || src.hasCommittedTail || src.hasCommittedRestored || src.branch) return null;
  return {
    target: src.target,
    brainDir: src.brainDir,
    dev: src.dev,
    ino: src.ino,
    fileMeta: src.fileMeta,
    metaStable: !!src.metaStable,
    receiptVersion: src.receiptVersion,
    byteLength: src.byteLength,
    hash: src.hash,
    blocks: src.rawCheckpoints,
  };
}

function trailingMutatedCommitted(committed, out) {
  if (out === committed) return false;
  if (out.length < committed.length) return true;
  for (let i = 0; i < committed.length; i++) if (out[i] !== committed[i]) return true;
  return false;
}

function captureTranscriptCursor(transcript, maxWindowSteps = 32, maxWindowBytes = 256 * 1024) {
  const src = transcriptCursors.get(transcript);
  if (!src || src.hasCommittedTail || src.hasCommittedRestored) return null;
  const committed = src.committedStepsRef.deref();
  const baseSteps = src.baseStepsRef.deref();
  if (!committed || !baseSteps) return null;
  if (trailingMutatedCommitted(committed, baseSteps)) return null;
  let start = committed.length;
  let winBytes = 0;
  while (start > 0 && committed.length - start < maxWindowSteps) {
    const step = committed[start - 1];
    if (!step || typeof step !== "object" || !Number.isInteger(step.step_index)) break;
    const w = stepWeight(step);
    if (winBytes + w > maxWindowBytes) break;
    winBytes += w;
    start--;
  }
  while (start > 0 && !Number.isInteger(committed[start - 1]?.step_index)) {
    const step = committed[start - 1];
    const w = stepWeight(step);
    if (maxWindowSteps <= 0 || (maxWindowBytes > 0 && winBytes + w > maxWindowBytes)) return null;
    winBytes += w;
    start--;
  }
  if (start > 0 && start < committed.length) {
    const baseIdx = committed[start - 1].step_index;
    for (let i = start; i < committed.length; i++) {
      if (Number.isInteger(committed[i]?.step_index) && !(baseIdx < committed[i].step_index)) return null;
    }
  }
  const windowBaseStepIndex = start > 0 ? committed[start - 1].step_index : -Infinity;
  const windowSteps = committed.slice(start);
  const trailingSteps = baseSteps !== committed ? baseSteps.slice(committed.length) : [];
  return {
    target: src.target,
    brainDir: src.brainDir,
    compact: src.compact,
    dev: src.dev,
    ino: src.ino,
    fileMeta: src.fileMeta,
    metaStable: src.metaStable,
    receiptVersion: src.receiptVersion,
    byteLength: src.byteLength,
    parsedOffset: src.parsedOffset,
    hash: src.hash,
    hasher: src.hasher ? src.hasher.copy() : null,
    headHash: src.headHash,
    tailAnchor: src.tailAnchor ? Buffer.from(src.tailAnchor) : Buffer.alloc(0),
    anchorState: cloneAnchorState(src.anchorState),
    unverifiedAppends: src.unverifiedAppends,
    verifiedAt: src.verifiedAt,
    committedBranch: src.committedBranch,
    committedNativeRevision: src.committedNativeRevision,
    hasCommittedTail: false,
    hasCommittedRestored: false,
    branch: src.branch,
    baseRevision: src.baseRevision,
    baseUpdates: src.baseUpdates ? { ...src.baseUpdates } : {},
    baseGeneration: src.baseGeneration,
    baseStructural: src.baseStructural || "",
    committedStructural: src.committedStructural || src.baseStructural || "",
    baseUpdateVersion: src.baseUpdateVersion,
    hasWakeReceipts: src.hasWakeReceipts,
    windowStartIndex: start,
    windowBaseStepIndex,
    windowSteps,
    trailingSteps,
    totalCommittedSteps: committed.length,
  };
}

function parseDeltaLinesSync(buf, start, end, out, state, windowBaseStepIndex, committedBranch) {
  for (let p = start; p < end;) {
    const nl = buf.indexOf(10, p);
    const lineEnd = nl >= 0 && nl < end ? nl : end;
    const trimmed = buf.subarray(p, lineEnd).toString("utf8").trim();
    p = nl >= 0 && nl < end ? nl + 1 : end;
    if (!trimmed) continue;
    let parsedStep;
    try { parsedStep = JSON.parse(trimmed); } catch { continue; }
    const index = parsedStep?.step_index;
    if (!Number.isInteger(index) || index <= windowBaseStepIndex) return false;
    applyTranscriptLine(trimmed, out, state);
    if (state.branch !== committedBranch || state.tail || state.restored) return false;
  }
  return true;
}

async function parseDeltaLinesAsync(buf, start, end, out, state, windowBaseStepIndex, committedBranch, ctrl) {
  let t0 = Date.now(), n = 0;
  for (let p = start; p < end;) {
    const nl = buf.indexOf(10, p);
    const lineEnd = nl >= 0 && nl < end ? nl : end;
    const lineLen = lineEnd - p;
    const trimmed = buf.subarray(p, lineEnd).toString("utf8").trim();
    p = nl >= 0 && nl < end ? nl + 1 : end;
    if (trimmed) {
      let parsedStep;
      try { parsedStep = JSON.parse(trimmed); } catch { parsedStep = undefined; }
      if (parsedStep !== undefined) {
        const index = parsedStep?.step_index;
        if (!Number.isInteger(index) || index <= windowBaseStepIndex) return false;
        applyTranscriptLine(trimmed, out, state);
        if (state.branch !== committedBranch || state.tail || state.restored) return false;
      }
    }
    if (((++n & 7) === 0 || lineLen >= 32768) && (ctrl?.signal?.aborted || Date.now() - t0 >= YIELD_SLICE_MS || (ctrl?.prio === 0 && activeHighWork > 0))) {
      await yieldCooperative(ctrl);
      t0 = Date.now();
    }
  }
  return true;
}

function finalizeDeltaResult(cursor, info, fileMeta, pastRacyTick, receiptVersion, size, deltaRes, hasher, added, anchorState, unverifiedAppends, verifiedAt, readSeq, remembered, compact) {
  const target = cursor.target;
  const hash = hasher.copy().digest("hex");
  const revision = remembered?.branch === deltaRes.branch && remembered.nativeRevision === deltaRes.nativeRevision
    ? remembered.revision : deltaRes.nativeRevision;
  if (cursor.windowStartIndex > 0) {
    lastContentReadVersions.set(target, Math.max(lastContentReadVersions.get(target) || 0, readSeq));
  }
  if ((deltaRes.updates && deltaRes.updates.length > 0) || deltaRes.branch !== cursor.branch) {
    clearCheckpointIndexes(target);
  }
  if (unverifiedAppends === 0) {
    recordTargetVerified(target, info, fileMeta, size, hash, verifiedAt, pastRacyTick);
  }
  const revisionInfo = recordTranscriptRev(target, size, hash, deltaRes, revision, remembered, readSeq, true);
  const nextCursor = {
    ...cursor,
    compact,
    fileMeta,
    metaStable: pastRacyTick,
    receiptVersion,
    byteLength: size,
    parsedOffset: cursor.parsedOffset + deltaRes.completeLen,
    hash,
    hasher,
    tailAnchor: extendTailAnchor(cursor.tailAnchor, added),
    anchorState,
    unverifiedAppends,
    verifiedAt,
    committedBranch: deltaRes.committedBranch,
    committedNativeRevision: deltaRes.committedNativeRevision,
    branch: deltaRes.branch,
    baseRevision: revision,
    baseUpdates: revisionInfo.updates,
    baseGeneration: revisionInfo.generation,
    baseStructural: revisionInfo.structural,
    committedStructural: deltaRes.committedStructural || revisionInfo.structural,
    baseUpdateVersion: revisionInfo.updateVersion,
    windowSteps: deltaRes.committedWindow,
    trailingSteps: deltaRes.out === deltaRes.committedWindow ? [] : deltaRes.out.slice(deltaRes.committedWindow.length),
    totalCommittedSteps: cursor.windowStartIndex + deltaRes.committedWindow.length,
  };
  return {
    kind: "delta",
    cursor: nextCursor,
    allWindowSteps: applyHandoffIdentities(deltaRes.out, deltaRes.branch, cursor.brainDir),
    branch: deltaRes.branch,
    revision,
    compact,
    updates: revisionInfo.updates,
    generation: revisionInfo.generation,
    structural: revisionInfo.structural,
    updateVersion: revisionInfo.updateVersion,
    verified: unverifiedAppends === 0,
  };
}

function readTranscriptDeltaSync(brainDir, full, cursor, opts = {}) {
  if (!cursor || cursor.hasCommittedTail || cursor.hasCommittedRestored) return { kind: "fallback" };
  const minBytes = resolveSampledMinBytes(opts);
  const readSeq = ++transcriptReadSerial;
  const logs = join(brainDir, ".system_generated", "logs");
  const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
  let target = file, info;
  try {
    info = statSync(target, { bigint: true });
  } catch {
    if (full) {
      target = join(logs, "transcript.jsonl");
      try { info = statSync(target, { bigint: true }); } catch {}
    }
  }
  if (!info || target !== cursor.target) return { kind: "fallback" };
  const compact = !!(full && target !== file);
  const receiptFile = join(brainDir, WAKE_RECEIPTS);
  let receiptInfo;
  try { receiptInfo = lstatSync(receiptFile, { bigint: true, throwIfNoEntry: false }); } catch {}
  const volatile = volatileWakes.get(brainDir);
  const receiptVersion = wakeVersion(receiptInfo, volatile, brainDir);
  if (receiptVersion !== cursor.receiptVersion) return { kind: "fallback" };
  const size = Number(info.size);
  const fileMeta = fileStatKey(info);
  const nowMs = Date.now();
  const coarseFs = info.mtimeNs % 1000000000n === 0n && info.ctimeNs % 1000000000n === 0n;
  const ageMs = nowMs - Math.max(Number(info.mtimeMs), Number(info.ctimeMs));
  const pastRacyTick = ageMs >= (coarseFs ? RACY_SEC_MS : RACY_SUBSEC_MS);
  if (hasTargetVerifyHashConflict(target, cursor, info, fileMeta)) return { kind: "fallback" };
  const sameMeta = cursor.fileMeta === fileMeta;
  const sharedSame = size === cursor.byteLength ? inheritTargetVerification(target, cursor, info, fileMeta) : null;
  const tc = transcriptCache.get(target);
  const effUnverifiedSame = sharedSame ? 0 : (tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash ? Math.min(cursor.unverifiedAppends, tc.unverifiedAppends) : cursor.unverifiedAppends);
  const effVerifiedAtSame = Math.max(cursor.verifiedAt || 0, sharedSame?.verifiedAt || 0, tc && tc.fileMeta === fileMeta && tc.hash === cursor.hash ? (tc.verifiedAt || 0) : 0);
  const needDeferredVerify = effUnverifiedSame > 0 && ageMs >= DEFERRED_VERIFY_IDLE_MS;
  const stableNow = (sameMeta && cursor.metaStable) || !!(sharedSame && sharedSame.metaStable) || !!(tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash);
  if ((sameMeta || sharedSame) && size === cursor.byteLength && stableNow && !needDeferredVerify) {
    touchTranscriptRevision(target);
    const changed = !cursor.metaStable || !sameMeta || cursor.unverifiedAppends !== effUnverifiedSame || cursor.verifiedAt !== effVerifiedAtSame;
    const nextCursor = changed ? { ...cursor, fileMeta, metaStable: true, unverifiedAppends: effUnverifiedSame, verifiedAt: effVerifiedAtSame } : cursor;
    return { kind: "unchanged", cursor: nextCursor, verified: nextCursor.unverifiedAppends === 0 };
  }
  if (cursor.dev !== info.dev || cursor.ino !== info.ino || size < cursor.byteLength) {
    clearTargetVerifyState(target);
    clearCheckpointIndexes(target);
    clearExtOutputSizeCache(brainDir);
    return { kind: "fallback" };
  }
  if (size > cursor.byteLength && cursor.hasWakeReceipts) return { kind: "fallback" };
  const remembered = transcriptRevisions.get(target);
  remembered && (transcriptRevisions.delete(target), transcriptRevisions.set(target, remembered));
  let fd;
  try {
    fd = openSync(target, "r");
    if (size === cursor.byteLength) {
      const useSampled = cursor.byteLength > minBytes && fileMeta === cursor.fileMeta && cursor.anchorState && cursor.hasher;
      if (useSampled) {
        if (verifySampledAnchorsSync(fd, size, cursor)) {
          recordTargetVerified(target, info, fileMeta, size, cursor.hash, nowMs, pastRacyTick);
          return {
            kind: "unchanged",
            cursor: { ...cursor, fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs },
            verified: true,
          };
        }
      } else {
        const { hasher, hash, bytesRead } = hashPrefix(fd, size);
        if (bytesRead === size && hash === cursor.hash) {
          recordTargetVerified(target, info, fileMeta, size, hash, nowMs, pastRacyTick);
          return {
            kind: "unchanged",
            cursor: { ...cursor, fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs, hasher },
            verified: true,
          };
        }
      }
      deleteTranscriptCache(target);
      clearTargetVerifyState(target);
      clearCheckpointIndexes(target);
      clearExtOutputSizeCache(brainDir);
      return { kind: "fallback" };
    }
    const sharedPrefix = inheritTargetVerification(target, cursor, info, cursor.fileMeta);
    const curUnverified = sharedPrefix ? 0 : cursor.unverifiedAppends;
    const curVerifiedAt = sharedPrefix ? Math.max(cursor.verifiedAt || 0, sharedPrefix.verifiedAt) : cursor.verifiedAt;
    const isLarge = cursor.byteLength > minBytes && !!cursor.anchorState && !!cursor.hasher;
    const verifyEveryAppends = isLarge ? SAMPLED_VERIFY_EVERY_APPENDS : VERIFY_EVERY_APPENDS;
    const verifyEveryMs = isLarge ? SAMPLED_VERIFY_EVERY_MS : VERIFY_EVERY_MS;
    const anchorStart = cursor.byteLength - cursor.tailAnchor.length;
    const headLen = Math.min(TAIL_ANCHOR_BYTES, cursor.byteLength);
    const headIntact = pastRacyTick || (!!cursor.headHash && bufferSampleHash(readRange(fd, 0, headLen)) === cursor.headHash);
    const fastAppend = headIntact && cursor.byteLength > FULL_PREFIX_VERIFY_BYTES && cursor.parsedOffset >= anchorStart &&
      cursor.hasher && curUnverified < verifyEveryAppends && nowMs - curVerifiedAt < verifyEveryMs;
    let delta, added, hasher, unverifiedAppends = 0, verifiedAt = nowMs;
    if (fastAppend) {
      const len = size - anchorStart;
      const chunk = readRange(fd, anchorStart, len);
      if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor)) {
        delta = chunk.subarray(cursor.parsedOffset - anchorStart);
        added = chunk.subarray(cursor.tailAnchor.length);
        hasher = cursor.hasher.copy().update(added);
        unverifiedAppends = curUnverified + 1;
        verifiedAt = curVerifiedAt;
      }
    } else if (isLarge && headIntact && cursor.parsedOffset >= anchorStart) {
      const len = size - anchorStart;
      const chunk = readRange(fd, anchorStart, len);
      if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor) &&
          verifySampledAnchorsSync(fd, cursor.byteLength, cursor, { skipTail: true, skipHead: !pastRacyTick })) {
        delta = chunk.subarray(cursor.parsedOffset - anchorStart);
        added = chunk.subarray(cursor.tailAnchor.length);
        hasher = cursor.hasher.copy().update(added);
      }
    } else if (!isLarge) {
      const prefix = hashPrefix(fd, cursor.byteLength);
      if (prefix.bytesRead === cursor.byteLength && prefix.hash === cursor.hash) {
        const len = size - cursor.parsedOffset;
        const chunk = readRange(fd, cursor.parsedOffset, len);
        if (chunk.length === len) {
          delta = chunk;
          added = chunk.subarray(cursor.byteLength - cursor.parsedOffset);
          hasher = prefix.hasher.update(added);
        }
      }
    }
    if (!delta) {
      deleteTranscriptCache(target);
      clearTargetVerifyState(target);
      clearCheckpointIndexes(target);
      clearExtOutputSizeCache(brainDir);
      return { kind: "fallback" };
    }
    const lastNl = delta.lastIndexOf(10);
    const completeLen = lastNl >= 0 ? lastNl + 1 : 0;
    const committedWindow = cursor.windowSteps.slice();
    const committedState = { branch: cursor.committedBranch, revision: cursor.committedNativeRevision, tail: undefined, restored: undefined, structural: cursor.committedStructural || cursor.baseStructural || "" };
    if (completeLen > 0 && !parseDeltaLinesSync(delta, 0, completeLen, committedWindow, committedState, cursor.windowBaseStepIndex, cursor.committedBranch)) {
      clearCheckpointIndexes(target);
      return { kind: "fallback" };
    }
    let out = committedWindow;
    let endState = committedState;
    if (completeLen < delta.length) {
      out = committedWindow.slice();
      endState = { ...committedState, updates: committedState.updates ? committedState.updates.slice() : undefined };
      if (!parseDeltaLinesSync(delta, completeLen, delta.length, out, endState, cursor.windowBaseStepIndex, cursor.committedBranch)) {
        clearCheckpointIndexes(target);
        return { kind: "fallback" };
      }
      if (trailingMutatedCommitted(committedWindow, out)) {
        clearCheckpointIndexes(target);
        return { kind: "fallback" };
      }
    }
    const nextAnchorState = feedAnchorState(cloneAnchorState(cursor.anchorState) || createAnchorState(minBytes), added, cursor.byteLength);
    return finalizeDeltaResult(cursor, info, fileMeta, pastRacyTick, receiptVersion, size, {
      out,
      committedWindow,
      branch: endState.branch,
      nativeRevision: endState.revision,
      committedBranch: committedState.branch,
      committedNativeRevision: committedState.revision,
      updates: endState.updates || [],
      safeUpdates: endState.safeUpdates,
      structural: endState.structural || "",
      committedStructural: committedState.structural || "",
      completeLen,
    }, hasher, added, nextAnchorState, unverifiedAppends, verifiedAt, readSeq, remembered, compact);
  } catch {
    return { kind: "fallback" };
  } finally {
    fd !== undefined && closeSync(fd);
  }
}

async function readTranscriptDeltaAsync(brainDir, full, cursor, opts = {}) {
  const reqSignal = opts?.signal;
  if (reqSignal?.aborted) throw abortErr(reqSignal);
  if (!cursor || cursor.hasCommittedTail || cursor.hasCommittedRestored) return { kind: "fallback" };
  const minBytes = resolveSampledMinBytes(opts);
  const readSeq = ++transcriptReadSerial;
  const reqPrio = normalizePriority(opts?.priority ?? "normal");
  const effPrio = Math.max(reqPrio, opts?._parentCtrl?.prio ?? 0);
  const endHigh = effPrio >= 2 ? beginHighWork() : null;
  try {
    const logs = join(brainDir, ".system_generated", "logs");
    const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
    let target = file, info;
    try { info = await statAsync(target, { bigint: true }); } catch {
      if (full) {
        target = join(logs, "transcript.jsonl");
        try { info = await statAsync(target, { bigint: true }); } catch {}
      }
    }
    if (reqSignal?.aborted) throw abortErr(reqSignal);
    if (!info || target !== cursor.target) return { kind: "fallback" };
    const compact = !!(full && target !== file);
    const receiptFile = join(brainDir, WAKE_RECEIPTS);
    const receiptInfo = await transcriptReceiptInfo(receiptFile);
    if (reqSignal?.aborted) throw abortErr(reqSignal);
    const volatile = volatileWakes.get(brainDir);
    const receiptVersion = wakeVersion(receiptInfo, volatile, brainDir);
    if (receiptVersion !== cursor.receiptVersion) return { kind: "fallback" };
    const size = Number(info.size);
    const fileMeta = fileStatKey(info);
    const nowMs = Date.now();
    const coarseFs = info.mtimeNs % 1000000000n === 0n && info.ctimeNs % 1000000000n === 0n;
    const ageMs = nowMs - Math.max(Number(info.mtimeMs), Number(info.ctimeMs));
    const pastRacyTick = ageMs >= (coarseFs ? RACY_SEC_MS : RACY_SUBSEC_MS);
    if (hasTargetVerifyHashConflict(target, cursor, info, fileMeta)) return { kind: "fallback" };
    const sameMeta = cursor.fileMeta === fileMeta;
    const sharedSame = size === cursor.byteLength ? inheritTargetVerification(target, cursor, info, fileMeta) : null;
    const tc = transcriptCache.get(target);
    const effUnverifiedSame = sharedSame ? 0 : (tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash ? Math.min(cursor.unverifiedAppends, tc.unverifiedAppends) : cursor.unverifiedAppends);
    const effVerifiedAtSame = Math.max(cursor.verifiedAt || 0, sharedSame?.verifiedAt || 0, tc && tc.fileMeta === fileMeta && tc.hash === cursor.hash ? (tc.verifiedAt || 0) : 0);
    const needDeferredVerify = effUnverifiedSame > 0 && ageMs >= DEFERRED_VERIFY_IDLE_MS;
    const stableNow = (sameMeta && cursor.metaStable) || !!(sharedSame && sharedSame.metaStable) || !!(tc && tc.fileMeta === fileMeta && tc.metaStable && tc.hash === cursor.hash);
    if ((sameMeta || sharedSame) && size === cursor.byteLength && stableNow && !needDeferredVerify) {
      touchTranscriptRevision(target);
      const changed = !cursor.metaStable || !sameMeta || cursor.unverifiedAppends !== effUnverifiedSame || cursor.verifiedAt !== effVerifiedAtSame;
      const nextCursor = changed ? { ...cursor, fileMeta, metaStable: true, unverifiedAppends: effUnverifiedSame, verifiedAt: effVerifiedAtSame } : cursor;
      return { kind: "unchanged", cursor: nextCursor, verified: nextCursor.unverifiedAppends === 0 };
    }
    if (cursor.dev !== info.dev || cursor.ino !== info.ino || size < cursor.byteLength) {
      clearTargetVerifyState(target);
      clearCheckpointIndexes(target);
      clearExtOutputSizeCache(brainDir);
      return { kind: "fallback" };
    }
    if (size > cursor.byteLength && cursor.hasWakeReceipts) return { kind: "fallback" };
    const isHuge = willBeHugeRead(info, fileMeta, cursor, minBytes);
    const makeCtrl = () => makeWorkCtrl(effPrio, reqSignal, opts?._parentCtrl);
    let ctrl = makeCtrl();
    try {
      for (;;) {
        try {
          return await withTranscriptReadSlot(ctrl, async (waited) => {
        let curInfo = info, curReceipt = receiptInfo;
        if (waited) {
          try { curInfo = await statAsync(target, { bigint: true }); } catch { return { kind: "fallback" }; }
          curReceipt = await transcriptReceiptInfo(receiptFile);
          if (ctrl.signal.aborted) throw abortErr(ctrl.signal);
          if (wakeVersion(curReceipt, volatileWakes.get(brainDir), brainDir) !== cursor.receiptVersion) return { kind: "fallback" };
        }
        const curSize = Number(curInfo.size);
        const curFileMeta = fileStatKey(curInfo);
        const curNowMs = Date.now();
        const curCoarse = curInfo.mtimeNs % 1000000000n === 0n && curInfo.ctimeNs % 1000000000n === 0n;
        const curAgeMs = curNowMs - Math.max(Number(curInfo.mtimeMs), Number(curInfo.ctimeMs));
        const curPastRacy = curAgeMs >= (curCoarse ? RACY_SEC_MS : RACY_SUBSEC_MS);
        if (hasTargetVerifyHashConflict(target, cursor, curInfo, curFileMeta)) return { kind: "fallback" };
        const curSameMeta = cursor.fileMeta === curFileMeta;
        const sharedSame2 = curSize === cursor.byteLength ? inheritTargetVerification(target, cursor, curInfo, curFileMeta) : null;
        const tc2 = transcriptCache.get(target);
        const curEffUnverified = sharedSame2 ? 0 : (tc2 && tc2.fileMeta === curFileMeta && tc2.metaStable && tc2.hash === cursor.hash ? Math.min(cursor.unverifiedAppends, tc2.unverifiedAppends) : cursor.unverifiedAppends);
        const curEffVerifiedAt = Math.max(cursor.verifiedAt || 0, sharedSame2?.verifiedAt || 0, tc2 && tc2.fileMeta === curFileMeta && tc2.hash === cursor.hash ? (tc2.verifiedAt || 0) : 0);
        const curNeedVerify = curEffUnverified > 0 && curAgeMs >= DEFERRED_VERIFY_IDLE_MS;
        const curStable = (curSameMeta && cursor.metaStable) || !!(sharedSame2 && sharedSame2.metaStable) || !!(tc2 && tc2.fileMeta === curFileMeta && tc2.metaStable && tc2.hash === cursor.hash);
        if ((curSameMeta || sharedSame2) && curSize === cursor.byteLength && curStable && !curNeedVerify) {
          touchTranscriptRevision(target);
          const changed = !cursor.metaStable || !curSameMeta || cursor.unverifiedAppends !== curEffUnverified || cursor.verifiedAt !== curEffVerifiedAt;
          const nextCursor = changed ? { ...cursor, fileMeta: curFileMeta, metaStable: true, unverifiedAppends: curEffUnverified, verifiedAt: curEffVerifiedAt } : cursor;
          return { kind: "unchanged", cursor: nextCursor, verified: nextCursor.unverifiedAppends === 0 };
        }
        if (cursor.dev !== curInfo.dev || cursor.ino !== curInfo.ino || curSize < cursor.byteLength) {
          clearTargetVerifyState(target);
          clearCheckpointIndexes(target);
          clearExtOutputSizeCache(brainDir);
          return { kind: "fallback" };
        }
        if (curSize > cursor.byteLength && cursor.hasWakeReceipts) return { kind: "fallback" };
        const remembered = transcriptRevisions.get(target);
        remembered && (transcriptRevisions.delete(target), transcriptRevisions.set(target, remembered));
        const handle = await openAsync(target, "r");
        try {
          if (curSize === cursor.byteLength) {
            const useSampled = cursor.byteLength > minBytes && curFileMeta === cursor.fileMeta && cursor.anchorState && cursor.hasher;
            if (useSampled) {
              if (await verifySampledAnchorsAsync(handle, curSize, cursor, ctrl)) {
                recordTargetVerified(target, curInfo, curFileMeta, curSize, cursor.hash, curNowMs, curPastRacy);
                return {
                  kind: "unchanged",
                  cursor: { ...cursor, fileMeta: curFileMeta, metaStable: curPastRacy, unverifiedAppends: 0, verifiedAt: curNowMs },
                  verified: true,
                };
              }
            } else {
              const { hasher, hash, bytesRead } = await hashPrefixAsync(handle, curSize, ctrl);
              if (bytesRead === curSize && hash === cursor.hash) {
                recordTargetVerified(target, curInfo, curFileMeta, curSize, hash, curNowMs, curPastRacy);
                return {
                  kind: "unchanged",
                  cursor: { ...cursor, fileMeta: curFileMeta, metaStable: curPastRacy, unverifiedAppends: 0, verifiedAt: curNowMs, hasher },
                  verified: true,
                };
              }
            }
            deleteTranscriptCache(target);
            clearTargetVerifyState(target);
            clearCheckpointIndexes(target);
            clearExtOutputSizeCache(brainDir);
            return { kind: "fallback" };
          }
          const sharedPrefix = inheritTargetVerification(target, cursor, curInfo, cursor.fileMeta);
          const curUnverified = sharedPrefix ? 0 : cursor.unverifiedAppends;
          const curVerifiedAt = sharedPrefix ? Math.max(cursor.verifiedAt || 0, sharedPrefix.verifiedAt) : cursor.verifiedAt;
          const isLarge = cursor.byteLength > minBytes && !!cursor.anchorState && !!cursor.hasher;
          const verifyEveryAppends = isLarge ? SAMPLED_VERIFY_EVERY_APPENDS : VERIFY_EVERY_APPENDS;
          const verifyEveryMs = isLarge ? SAMPLED_VERIFY_EVERY_MS : VERIFY_EVERY_MS;
          const anchorStart = cursor.byteLength - cursor.tailAnchor.length;
          const headLen = Math.min(TAIL_ANCHOR_BYTES, cursor.byteLength);
          const headIntact = curPastRacy || (!!cursor.headHash && bufferSampleHash(await readRangeAsync(handle, 0, headLen, ctrl)) === cursor.headHash);
          const fastAppend = headIntact && cursor.byteLength > FULL_PREFIX_VERIFY_BYTES && cursor.parsedOffset >= anchorStart &&
            cursor.hasher && curUnverified < verifyEveryAppends && curNowMs - curVerifiedAt < verifyEveryMs;
          let delta, added, hasher, unverifiedAppends = 0, verifiedAt = curNowMs;
          if (fastAppend) {
            const len = curSize - anchorStart;
            const chunk = await readRangeAsync(handle, anchorStart, len, ctrl);
            if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor)) {
              delta = chunk.subarray(cursor.parsedOffset - anchorStart);
              added = chunk.subarray(cursor.tailAnchor.length);
              hasher = cursor.hasher.copy().update(added);
              unverifiedAppends = curUnverified + 1;
              verifiedAt = curVerifiedAt;
            }
          } else if (isLarge && headIntact && cursor.parsedOffset >= anchorStart) {
            const len = curSize - anchorStart;
            const chunk = await readRangeAsync(handle, anchorStart, len, ctrl);
            if (chunk.length === len && chunk.subarray(0, cursor.tailAnchor.length).equals(cursor.tailAnchor) &&
                await verifySampledAnchorsAsync(handle, cursor.byteLength, cursor, ctrl, { skipTail: true, skipHead: !curPastRacy })) {
              delta = chunk.subarray(cursor.parsedOffset - anchorStart);
              added = chunk.subarray(cursor.tailAnchor.length);
              hasher = cursor.hasher.copy().update(added);
            }
          } else if (!isLarge) {
            const prefix = await hashPrefixAsync(handle, cursor.byteLength, ctrl);
            if (prefix.bytesRead === cursor.byteLength && prefix.hash === cursor.hash) {
              const len = curSize - cursor.parsedOffset;
              const chunk = await readRangeAsync(handle, cursor.parsedOffset, len, ctrl);
              if (chunk.length === len) {
                delta = chunk;
                added = chunk.subarray(cursor.byteLength - cursor.parsedOffset);
                hasher = prefix.hasher.update(added);
              }
            }
          }
          if (!delta) {
            deleteTranscriptCache(target);
            clearTargetVerifyState(target);
            clearCheckpointIndexes(target);
            clearExtOutputSizeCache(brainDir);
            return { kind: "fallback" };
          }
          const lastNl = delta.lastIndexOf(10);
          const completeLen = lastNl >= 0 ? lastNl + 1 : 0;
          const committedWindow = cursor.windowSteps.slice();
          const committedState = { branch: cursor.committedBranch, revision: cursor.committedNativeRevision, tail: undefined, restored: undefined, structural: cursor.committedStructural || cursor.baseStructural || "" };
          if (completeLen > 0 && !(await parseDeltaLinesAsync(delta, 0, completeLen, committedWindow, committedState, cursor.windowBaseStepIndex, cursor.committedBranch, ctrl))) {
            clearCheckpointIndexes(target);
            return { kind: "fallback" };
          }
          let out = committedWindow;
          let endState = committedState;
          if (completeLen < delta.length) {
            out = committedWindow.slice();
            endState = { ...committedState, updates: committedState.updates ? committedState.updates.slice() : undefined };
            if (!(await parseDeltaLinesAsync(delta, completeLen, delta.length, out, endState, cursor.windowBaseStepIndex, cursor.committedBranch, ctrl))) {
              clearCheckpointIndexes(target);
              return { kind: "fallback" };
            }
            if (trailingMutatedCommitted(committedWindow, out)) {
              clearCheckpointIndexes(target);
              return { kind: "fallback" };
            }
          }
          const nextAnchorState = feedAnchorState(cloneAnchorState(cursor.anchorState) || createAnchorState(minBytes), added, cursor.byteLength);
          return finalizeDeltaResult(cursor, curInfo, curFileMeta, curPastRacy, receiptVersion, curSize, {
            out,
            committedWindow,
            branch: endState.branch,
            nativeRevision: endState.revision,
            committedBranch: committedState.branch,
            committedNativeRevision: committedState.revision,
            updates: endState.updates || [],
            safeUpdates: endState.safeUpdates,
            structural: endState.structural || "",
            committedStructural: committedState.structural || "",
            completeLen,
          }, hasher, added, nextAnchorState, unverifiedAppends, verifiedAt, readSeq, remembered, compact);
        } finally {
          await handle.close();
        }
          }, isHuge);
        } catch (err) {
          if (!isPreemptedError(err)) throw err;
          if (reqSignal?.aborted) throw abortErr(reqSignal);
          ctrl.cleanup?.();
          ctrl = makeCtrl();
        }
      }
    } finally {
      ctrl.cleanup?.();
    }
  } catch (err) {
    if (err?.code === "cancelled" || reqSignal?.aborted) throw err;
    return { kind: "fallback" };
  } finally {
    endHigh?.();
  }
}

function touchTranscriptRevision(target,restore){if(!target)return null;let entry=transcriptRevisions.get(target);if(!entry&&restore?.target===target&&(entry=restore.entry),!entry)return null;for(transcriptRevisions.delete(target),transcriptRevisions.set(target,entry);transcriptRevisions.size>MAX_TRANSCRIPT_REVISIONS;)transcriptRevisions.delete(transcriptRevisions.keys().next().value);return{target,entry}}function readTranscriptSteps(brainDir,full=!1){return readTranscript(brainDir,full).steps}const missingTranscriptVersions=new Map,lastContentReadVersions=new Map;function missingTranscript(target,readSeq){const lastContent=lastContentReadVersions.get(target)||0,cached=missingTranscriptVersions.get(target);if(cached&&cached.updateVersion>=lastContent)return{steps:[],branch:"",revision:"",compact:!1,updates:{},generation:cached.generation,structural:cached.generation,updateVersion:cached.updateVersion};readSeq>=lastContent&&(deleteTranscriptCache(target),transcriptRevisions.delete(target),clearTargetVerifyState(target),clearCheckpointIndexes(target));const entry={generation:lastContent?String(readSeq):"",updateVersion:readSeq};return readSeq>=lastContent&&missingTranscriptVersions.set(target,entry),{steps:[],branch:"",revision:"",compact:!1,updates:{},generation:entry.generation,structural:entry.generation,updateVersion:entry.updateVersion}}function transcriptMeta(brainDir,target,info,receiptInfo,readSeq){const size=Number(info.size),volatile=volatileWakes.get(brainDir),fileMeta=fileStatKey(info),receiptVersion=wakeVersion(receiptInfo,volatile,brainDir),nowMs=Date.now(),coarseFs=info.mtimeNs%1000000000n===0n&&info.ctimeNs%1000000000n===0n,ageMs=nowMs-Math.max(Number(info.mtimeMs),Number(info.ctimeMs)),pastRacyTick=ageMs>=(coarseFs?RACY_SEC_MS:RACY_SUBSEC_MS),remembered=transcriptRevisions.get(target);remembered&&(transcriptRevisions.delete(target),transcriptRevisions.set(target,remembered));const cached=transcriptCache.get(target),needDeferredVerify=!!(cached&&cached.unverifiedAppends>0&&ageMs>=DEFERRED_VERIFY_IDLE_MS);return{size,volatile,fileMeta,receiptVersion,nowMs,ageMs,pastRacyTick,remembered,cached,needDeferredVerify,readSeq}}function recordTranscriptRev(target,byteLength,hash,parsed,revision,previous,readSeq,incremental,rewrittenPrefix){if(parsed.out.length)lastContentReadVersions.set(target,Math.max(lastContentReadVersions.get(target)||0,readSeq));const continuing=previous&&previous.branch===parsed.branch,same=continuing&&previous.nativeRevision===parsed.nativeRevision&&previous.revision===revision;let updateVersion=same?previous.updateVersion||0:readSeq,updates={},generation="",structural="";if(same){updates=previous.updates||{};generation=previous.generation||"",structural=previous.structural||""}else{const stable=incremental&&parsed.safeUpdates!==!1;if(stable){continuing&&Object.assign(updates,previous.updates||{});for(const seq of parsed.updates||[])updates[seq]=updateVersion}generation=stable?continuing?previous.generation||"":"":revision;structural=parsed.safeUpdates===!1||rewrittenPrefix===!0||previous&&!continuing?parsed.structural||revision:previous?previous.structural||"":parsed.structural||""}const entry={byteLength,hash,branch:parsed.branch,nativeRevision:parsed.nativeRevision,revision,updates,updateVersion,generation,structural,readSeq},current=transcriptRevisions.get(target);if(!current||current===previous||(current.updateVersion||0)<updateVersion||((current.updateVersion||0)===updateVersion&&(current.readSeq||0)<=readSeq)){for(transcriptRevisions.set(target,entry);transcriptRevisions.size>MAX_TRANSCRIPT_REVISIONS;)transcriptRevisions.delete(transcriptRevisions.keys().next().value)}return{updates,generation,structural,updateVersion}}function makeTranscriptEntry(brainDir,cold,info,meta,byteLength,parsedOffset,parsed,hash,hasher,headHash,tailAnchor,anchorState,unverifiedAppends,verifiedAt,revision,updates,generation,updateVersion,transcript,structural){return{brainDir,cold,dev:info.dev,ino:info.ino,fileMeta:meta.fileMeta,metaStable:meta.pastRacyTick,receiptVersion:meta.receiptVersion,byteLength,parsedOffset,weight:transcriptEntryWeight(byteLength,parsed.out,parsed.committedSteps,parsed.committedTail,parsed.committedRestored,transcript.steps,tailAnchor),hash,hasher,headHash,tailAnchor,anchorState:anchorState||null,rawCheckpoints:parsed.rawCheckpoints||null,unverifiedAppends,verifiedAt,branch:parsed.branch,baseRevision:revision,baseUpdates:updates,baseGeneration:generation,baseStructural:structural||parsed.structural||"",committedStructural:parsed.committedStructural||structural||"",baseUpdateVersion:updateVersion,baseSteps:parsed.out,committedSteps:parsed.committedSteps,committedBranch:parsed.committedBranch,committedNativeRevision:parsed.committedNativeRevision,committedTail:parsed.committedTail,committedRestored:parsed.committedRestored,transcript}}function readTranscript(brainDir,full=!1,opts={}){const minBytes=resolveSampledMinBytes(opts),readSeq=++transcriptReadSerial,cold=opts?.cold===!0,logs=join(brainDir,".system_generated","logs"),file=join(logs,full?"transcript_full.jsonl":"transcript.jsonl");let target=file,info;try{info=statSync(target,{bigint:!0})}catch{if(full){target=join(logs,"transcript.jsonl");try{info=statSync(target,{bigint:!0})}catch{}}}if(!info)return missingTranscript(file,readSeq);missingTranscriptVersions.delete(file);const compact=!!(full&&target!==file);try{const receiptFile=join(brainDir,WAKE_RECEIPTS);let receiptInfo;try{receiptInfo=lstatSync(receiptFile,{bigint:!0,throwIfNoEntry:!1})}catch{}const m=transcriptMeta(brainDir,target,info,receiptInfo,readSeq),{size,volatile,fileMeta,receiptVersion,nowMs,ageMs,pastRacyTick,remembered,cached}=m,returnCached=entry=>(transcriptCache.delete(target),transcriptCache.set(target,entry),entry.receiptVersion!==receiptVersion&&(entry.receiptVersion=receiptVersion,entry.transcript=buildWakeTranscript(entry.baseSteps,entry.branch,entry.baseRevision,compact,volatile,receiptInfo,receiptFile,entry.baseUpdates,entry.baseGeneration,entry.baseUpdateVersion,entry.baseStructural),updateTranscriptCacheWeight(target,entry)),attachTranscriptCursor(entry.transcript.compact===compact?entry.transcript:{...entry.transcript,compact},target,entry,!!volatile||!!receiptInfo?.isFile()));if(cached&&cached.byteLength===size){const sameMeta=cached.fileMeta===fileMeta,sharedSame=inheritTargetVerification(target,cached,info,fileMeta);if(sharedSame&&(sameMeta||sharedSame.metaStable)&&(cached.unverifiedAppends=0,cached.verifiedAt=Math.max(cached.verifiedAt||0,sharedSame.verifiedAt),cached.fileMeta=fileMeta,cached.metaStable=(sameMeta&&cached.metaStable)||!!sharedSame.metaStable),cached.fileMeta===fileMeta&&cached.metaStable&&!(cached.unverifiedAppends>0&&ageMs>=DEFERRED_VERIFY_IDLE_MS))return returnCached(cached)}if(cached&&cached.dev===info.dev&&cached.ino===info.ino&&cached.byteLength===size){let fd;try{fd=openSync(target,"r");const useSampled=cached.byteLength>minBytes&&fileMeta===cached.fileMeta&&cached.anchorState&&cached.hasher;if(useSampled){if(verifySampledAnchorsSync(fd,size,cached))return cached.fileMeta=fileMeta,cached.metaStable=pastRacyTick,cached.unverifiedAppends=0,cached.verifiedAt=nowMs,recordTargetVerified(target,info,fileMeta,size,cached.hash,nowMs,pastRacyTick),returnCached(cached)}else{const{hasher:hasher2,hash:hash2,bytesRead}=hashPrefix(fd,size);if(bytesRead===size&&hash2===cached.hash)return cached.fileMeta=fileMeta,cached.metaStable=pastRacyTick,cached.unverifiedAppends=0,cached.verifiedAt=nowMs,cached.hasher=hasher2,recordTargetVerified(target,info,fileMeta,size,hash2,nowMs,pastRacyTick),returnCached(cached)}deleteTranscriptCache(target),clearTargetVerifyState(target),clearCheckpointIndexes(target),clearExtOutputSizeCache(brainDir)}finally{fd!==void 0&&closeSync(fd)}}if(cached&&cached.dev===info.dev&&cached.ino===info.ino&&size>cached.byteLength){let fd;try{fd=openSync(target,"r");const sharedPrefix=inheritTargetVerification(target,cached,info,cached.fileMeta),curUnverified=sharedPrefix?0:cached.unverifiedAppends,curVerifiedAt=sharedPrefix?Math.max(cached.verifiedAt||0,sharedPrefix.verifiedAt):cached.verifiedAt,isLarge=cached.byteLength>minBytes&&!!cached.anchorState&&!!cached.hasher,verifyEveryAppends=isLarge?SAMPLED_VERIFY_EVERY_APPENDS:VERIFY_EVERY_APPENDS,verifyEveryMs=isLarge?SAMPLED_VERIFY_EVERY_MS:VERIFY_EVERY_MS,anchorStart=cached.byteLength-cached.tailAnchor.length,headLen=Math.min(TAIL_ANCHOR_BYTES,cached.byteLength),headIntact=pastRacyTick||!!cached.headHash&&bufferSampleHash(readRange(fd,0,headLen))===cached.headHash,fastAppend=headIntact&&cached.byteLength>FULL_PREFIX_VERIFY_BYTES&&cached.parsedOffset>=anchorStart&&cached.hasher&&curUnverified<verifyEveryAppends&&nowMs-curVerifiedAt<verifyEveryMs;let deltaBuf,newBytes,nextHasher,hash2,nextUnverified,nextVerifiedAt;if(fastAppend){const readLen=size-anchorStart,chunk=readRange(fd,anchorStart,readLen);chunk.length===readLen&&chunk.subarray(0,cached.tailAnchor.length).equals(cached.tailAnchor)&&(deltaBuf=chunk.subarray(cached.parsedOffset-anchorStart),newBytes=chunk.subarray(cached.tailAnchor.length),nextHasher=cached.hasher.copy().update(newBytes),hash2=nextHasher.copy().digest("hex"),nextUnverified=curUnverified+1,nextVerifiedAt=curVerifiedAt)}else if(isLarge&&headIntact&&cached.parsedOffset>=anchorStart){const readLen=size-anchorStart,chunk=readRange(fd,anchorStart,readLen);chunk.length===readLen&&chunk.subarray(0,cached.tailAnchor.length).equals(cached.tailAnchor)&&verifySampledAnchorsSync(fd,cached.byteLength,cached,{skipTail:!0,skipHead:!pastRacyTick})&&(deltaBuf=chunk.subarray(cached.parsedOffset-anchorStart),newBytes=chunk.subarray(cached.tailAnchor.length),nextHasher=cached.hasher.copy().update(newBytes),hash2=nextHasher.copy().digest("hex"),nextUnverified=0,nextVerifiedAt=nowMs)}else if(!isLarge){const{hasher:hasher2,hash:prefixHash,bytesRead}=hashPrefix(fd,cached.byteLength);if(bytesRead===cached.byteLength&&prefixHash===cached.hash){const deltaLen=size-cached.parsedOffset,buf2=readRange(fd,cached.parsedOffset,deltaLen);buf2.length===deltaLen&&(deltaBuf=buf2,newBytes=buf2.subarray(cached.byteLength-cached.parsedOffset),nextHasher=hasher2.update(newBytes),hash2=nextHasher.copy().digest("hex"),nextUnverified=0,nextVerifiedAt=nowMs)}}if(deltaBuf){const parsed2=parseTranscriptBuffer(deltaBuf,cached.committedSteps,cached.committedBranch,cached.committedNativeRevision,cached.committedTail,cached.committedRestored,cached.committedStructural||cached.baseStructural||"");let revision2=parsed2.nativeRevision;remembered&&remembered.branch===parsed2.branch&&parsed2.nativeRevision===remembered.nativeRevision&&(revision2=remembered.revision),(parsed2.updates?.length>0||parsed2.branch!==cached.branch||parsed2.committedTail||parsed2.committedRestored)&&clearCheckpointIndexes(target),nextUnverified===0&&recordTargetVerified(target,info,fileMeta,size,hash2,nextVerifiedAt,pastRacyTick);const revisionInfo2=recordTranscriptRev(target,size,hash2,parsed2,revision2,remembered,m.readSeq,!0);const transcript2=buildWakeTranscript(parsed2.out,parsed2.branch,revision2,compact,volatile,receiptInfo,receiptFile,revisionInfo2.updates,revisionInfo2.generation,revisionInfo2.updateVersion,revisionInfo2.structural),nextAnchorState=feedAnchorState(cloneAnchorState(cached.anchorState)||createAnchorState(minBytes),newBytes,cached.byteLength);const entry2=makeTranscriptEntry(brainDir,cold,info,m,size,cached.parsedOffset+parsed2.completeLen,parsed2,hash2,nextHasher,cached.headHash,extendTailAnchor(cached.tailAnchor,newBytes),nextAnchorState,nextUnverified,nextVerifiedAt,revision2,revisionInfo2.updates,revisionInfo2.generation,revisionInfo2.updateVersion,transcript2,revisionInfo2.structural);return storeTranscriptCache(target,entry2),attachTranscriptCursor(transcript2,target,entry2,!!volatile||!!receiptInfo?.isFile())}deleteTranscriptCache(target),clearTargetVerifyState(target),clearCheckpointIndexes(target),clearExtOutputSizeCache(brainDir)}finally{fd!==void 0&&closeSync(fd)}}const buf=readFileSync(target);if(buf.length===0&&cached?.baseSteps?.length>0&&ageMs<RACY_SEC_MS)return returnCached(cached);const parsed=parseTranscriptBuffer(buf),hasher=createHash("sha256").update(buf),hash=hasher.copy().digest("hex"),coldHeadHash=bufferSampleHash(buf,0,Math.min(TAIL_ANCHOR_BYTES,buf.length)),anchorState=feedAnchorState(createAnchorState(minBytes),buf,0);let revision=parsed.nativeRevision,extInvalid=!!cached,rewrittenPrefix=!1;remembered&&(remembered.branch===parsed.branch&&buf.length>=remembered.byteLength&&createHash("sha256").update(buf.subarray(0,remembered.byteLength)).digest("hex")===remembered.hash?parsed.nativeRevision===remembered.nativeRevision&&(revision=remembered.revision):(extInvalid=!0,remembered.branch===parsed.branch&&(revision=hash.slice(0,20),rewrittenPrefix=!0))),extInvalid&&(clearExtOutputSizeCache(brainDir),clearCheckpointIndexes(target));const revisionInfo=recordTranscriptRev(target,buf.length,hash,parsed,revision,remembered,m.readSeq,!1,rewrittenPrefix);const transcript=buildWakeTranscript(parsed.out,parsed.branch,revision,compact,volatile,receiptInfo,receiptFile,revisionInfo.updates,revisionInfo.generation,revisionInfo.updateVersion,revisionInfo.structural),tailAnchor=Buffer.from(buf.subarray(Math.max(0,buf.length-TAIL_ANCHOR_BYTES)));if(buf.length===size&&!(buf.length===0&&lastContentReadVersions.has(target))){recordTargetVerified(target,info,fileMeta,buf.length,hash,nowMs,pastRacyTick);const entry3=makeTranscriptEntry(brainDir,cold,info,m,buf.length,parsed.completeLen,parsed,hash,hasher,coldHeadHash,tailAnchor,anchorState,0,nowMs,revision,revisionInfo.updates,revisionInfo.generation,revisionInfo.updateVersion,transcript,revisionInfo.structural);storeTranscriptCache(target,entry3),attachTranscriptCursor(transcript,target,entry3,!!volatile||!!receiptInfo?.isFile())}else cached&&deleteTranscriptCache(target),clearTargetVerifyState(target),clearCheckpointIndexes(target);return transcript}catch{return full?{...readTranscript(brainDir,!1,opts),compact:!0}:missingTranscript(file,readSeq)}}const transcriptFlights=new Map;async function applyWakeReceiptsAsync(steps,links,ctrl){let previous,out=null,t0=Date.now();const applied=[];for(let i=0;i<steps.length;i++){const step=steps[i];if(explicitOwner(step)&&(previous=void 0),!!modelWork(step)){if(previous){const link=wakeLink(previous,step);if(links.has(link)){out||(out=steps.slice());const clone={...step},identity=step[STEP_IDENTITY];identity!==void 0&&Object.defineProperty(clone,STEP_IDENTITY,{value:identity}),Object.defineProperty(clone,OBSERVED_WAKE,{value:!0}),out[i]=clone,applied.push(link)}}previous=completedReply(step)?step:void 0}((i+1)&15)===0&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return out&&Object.defineProperty(out,IMMUTABLE_STEPS,{value:!0}),{steps:out||steps,witness:applied.length?createHash("sha256").update(applied.join(`
`)).digest("hex").slice(0,20):""}}async function hashBufferAsync(buf,ctrl,prefixLen=-1){const hasher=createHash("sha256"),STEP=512*1024;let t0=Date.now(),prefixHash=prefixLen===0?createHash("sha256").digest("hex"):null;for(let p=0;p<buf.length;p+=STEP){const end=Math.min(buf.length,p+STEP);if(prefixHash===null&&prefixLen>p&&prefixLen<=end){hasher.update(buf.subarray(p,prefixLen)),prefixHash=hasher.copy().digest("hex"),prefixLen<end&&hasher.update(buf.subarray(prefixLen,end))}else hasher.update(buf.subarray(p,end));end<buf.length&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return{hasher,prefixHash}}async function readRangeAsync(fh,offset,length,ctrl){if(length<=0)return Buffer.alloc(0);const buf=Buffer.allocUnsafe(length);let done=0;for(;done<length;){if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal);const{bytesRead:n}=await fh.read(buf,done,length-done,offset+done);if(n<=0)return buf.subarray(0,done);done+=n}return buf}async function hashPrefixAsync(fh,size,ctrl){const hasher=createHash("sha256"),chunk=Buffer.allocUnsafe(Math.min(Math.max(size,1),65536));let pos2=0,t0=Date.now();for(;pos2<size;){if(ctrl?.signal?.aborted)throw abortErr(ctrl.signal);const{bytesRead:n}=await fh.read(chunk,0,Math.min(chunk.length,size-pos2),pos2);if(n<=0)break;hasher.update(n===chunk.length?chunk:chunk.subarray(0,n)),pos2+=n,pos2<size&&(ctrl?.signal?.aborted||Date.now()-t0>=YIELD_SLICE_MS||ctrl?.prio===0&&activeHighWork>0)&&(await yieldCooperative(ctrl),t0=Date.now())}return{hasher,hash:hasher.copy().digest("hex"),bytesRead:pos2}}async function buildWakeTranscriptAsync(baseSteps,branch,baseRevision,compact,volatile,receiptInfo,receiptFile,updates={},generation="",updateVersion=0,ctrl,structural=""){const handoffSteps=applyHandoffIdentities(baseSteps,branch,receiptFile?dirname(receiptFile):"");if(!volatile&&!receiptInfo?.isFile())return{steps:handoffSteps,branch,revision:baseRevision,compact,updates,generation,structural,updateVersion};const links=new Set(volatile);if(receiptInfo?.isFile())try{for(const link of(await readFileAsync(receiptFile,"utf8")).split(`
`))link&&links.add(link)}catch{}const{steps,witness}=await applyWakeReceiptsAsync(handoffSteps,links,ctrl);return{steps,branch,revision:witness?`${baseRevision}:wake:${witness}`:baseRevision,compact,updates,generation:witness?[generation,`wake:${witness}`].filter(Boolean).join(":"):generation,structural,updateVersion}}

async function readWholeTranscriptStreamAsync(target, remembered, ctrl, minBytes = sampledVerifyMinBytes) {
  const fh = await openAsync(target, "r");
  try {
    const CHUNK = 1024 * 1024;
    const chunkBuf = Buffer.allocUnsafe(CHUNK);
    const hasher = createHash("sha256");
    const rememberedTarget = remembered ? remembered.byteLength : -1;
    let rememberedPrefixHash = rememberedTarget === 0 ? createHash("sha256").digest("hex") : null;
    const headChunks = [];
    let headLen = 0;
    let tailAnchor = Buffer.alloc(0);
    const anchorState = createAnchorState(minBytes);
    const cpTracker = createRawCheckpointTracker();
    const committedSteps = [];
    const committedState = { branch: "", revision: "", tail: undefined, restored: undefined, structural: "" };
    let totalBytes = 0;
    let completeLen = 0;
    let carry = Buffer.alloc(0);
    let t0 = Date.now();
    for (;;) {
      if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
      const { bytesRead } = await fh.read(chunkBuf, 0, CHUNK, totalBytes);
      if (bytesRead <= 0) break;
      const slice = chunkBuf.subarray(0, bytesRead);
      if (rememberedPrefixHash === null && rememberedTarget > totalBytes && rememberedTarget <= totalBytes + bytesRead) {
        const cut = rememberedTarget - totalBytes;
        hasher.update(slice.subarray(0, cut));
        rememberedPrefixHash = hasher.copy().digest("hex");
        if (cut < bytesRead) hasher.update(slice.subarray(cut));
      } else {
        hasher.update(slice);
      }
      if (headLen < TAIL_ANCHOR_BYTES) {
        const take = Math.min(bytesRead, TAIL_ANCHOR_BYTES - headLen);
        headChunks.push(Buffer.from(slice.subarray(0, take)));
        headLen += take;
      }
      tailAnchor = extendTailAnchor(tailAnchor, slice);
      feedAnchorState(anchorState, slice, totalBytes);
      const chunkStartOffset = totalBytes;
      totalBytes += bytesRead;
      const lastNl = slice.lastIndexOf(10);
      if (lastNl >= 0) {
        const blockStart = chunkStartOffset - carry.length;
        const block = carry.length ? Buffer.concat([carry, slice.subarray(0, lastNl + 1)]) : slice.subarray(0, lastNl + 1);
        await applyTranscriptBufferAsync(block, 0, block.length, committedSteps, committedState, ctrl, cpTracker, blockStart);
        completeLen += block.length;
        carry = lastNl + 1 < bytesRead ? Buffer.from(slice.subarray(lastNl + 1)) : Buffer.alloc(0);
      } else {
        carry = carry.length ? Buffer.concat([carry, slice]) : Buffer.from(slice);
      }
      if (ctrl?.signal?.aborted || Date.now() - t0 >= YIELD_SLICE_MS || (ctrl?.prio === 0 && activeHighWork > 0)) {
        await yieldCooperative(ctrl);
        t0 = Date.now();
      }
    }
    let out = committedSteps;
    let state = committedState;
    if (carry.length > 0) {
      cpTracker.valid = false;
      out = committedSteps.slice();
      state = { ...committedState };
      await applyTranscriptBufferAsync(carry, 0, carry.length, out, state, ctrl);
    }
    Object.defineProperty(out, IMMUTABLE_STEPS, { value: true });
    return {
      parsed: {
        out,
        branch: state.branch,
        nativeRevision: state.revision,
        structural: state.structural || "",
        committedSteps,
        committedBranch: committedState.branch,
        committedNativeRevision: committedState.revision,
        committedStructural: committedState.structural || "",
        committedTail: committedState.tail,
        committedRestored: committedState.restored,
        updates: state.updates || [],
        safeUpdates: state.safeUpdates,
        completeLen,
        rawCheckpoints: cpTracker.valid && cpTracker.blocks.length >= 2 ? cpTracker.blocks : null,
      },
      hasher,
      hash: hasher.copy().digest("hex"),
      headHash: bufferSampleHash(Buffer.concat(headChunks)),
      tailAnchor,
      anchorState,
      byteLength: totalBytes,
      rememberedPrefixHash,
    };
  } finally {
    await fh.close();
  }
}

let activeTranscriptReads = 0;
let activeLowReads = 0;
let activeHugeReads = 0;
let activeHugeCtrl = null;
const transcriptReadWaiters = [];
const MAX_ASYNC_TRANSCRIPT_READS = 2;
const MAX_LOW_TRANSCRIPT_READS = 1;
const MAX_HUGE_TRANSCRIPT_READS = 1;

function preemptedError() {
  return Object.assign(new Error("transcript read preempted for foreground work"), { code: "preempted" });
}

function isPreemptedError(err) {
  return err?.code === "preempted";
}

// A higher-priority huge read must not wait for a lower-priority huge parse to finish.
// Abort the lower-priority attempt; its owner retries transparently once the higher-priority
// read releases the single huge slot, so at most MAX_HUGE_TRANSCRIPT_READS buffers are alive.
function preemptHugeReadFor(prio) {
  if (!activeHugeCtrl || activeHugeReads < MAX_HUGE_TRANSCRIPT_READS) return;
  if (prio <= activeHugeCtrl.prio) return;
  const victim = activeHugeCtrl;
  if (!victim.signal?.aborted) victim.abort(preemptedError());
}

function canStartReadSlot(prio, isHuge = false) {
  if (activeTranscriptReads >= MAX_ASYNC_TRANSCRIPT_READS) return false;
  if (isHuge && activeHugeReads >= MAX_HUGE_TRANSCRIPT_READS) return false;
  if (prio === 0 && (activeLowReads >= MAX_LOW_TRANSCRIPT_READS || activeHighWork > 0 || transcriptReadWaiters.some(w => w.ctrl.prio > 0 && (!w.isHuge || activeHugeReads < MAX_HUGE_TRANSCRIPT_READS)))) {
    return false;
  }
  return true;
}

function pumpTranscriptReadWaiters() {
  for (;;) {
    if (activeTranscriptReads >= MAX_ASYNC_TRANSCRIPT_READS || !transcriptReadWaiters.length) return;
    let bestIdx = -1;
    for (let i = 0; i < transcriptReadWaiters.length; i++) {
      const w = transcriptReadWaiters[i];
      if (!canStartReadSlot(w.ctrl.prio, w.isHuge)) continue;
      if (bestIdx < 0 || w.ctrl.prio > transcriptReadWaiters[bestIdx].ctrl.prio) {
        bestIdx = i;
        if (w.ctrl.prio === 3) break;
      }
    }
    if (bestIdx < 0) {
      for (const w of transcriptReadWaiters) if (w.isHuge) preemptHugeReadFor(w.ctrl.prio);
      return;
    }
    const [next] = transcriptReadWaiters.splice(bestIdx, 1);
    activeTranscriptReads++;
    const countedLow = next.ctrl.prio === 0;
    if (countedLow) activeLowReads++;
    if (next.isHuge) {
      activeHugeReads++;
      activeHugeCtrl = next.ctrl;
    }
    next.grant(countedLow);
  }
}

async function withTranscriptReadSlot(ctrl, read, isHuge = false) {
  if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
  let waited = false;
  let countedLow = false;
  if (canStartReadSlot(ctrl.prio, isHuge)) {
    activeTranscriptReads++;
    countedLow = ctrl.prio === 0;
    if (countedLow) activeLowReads++;
    if (isHuge) {
      activeHugeReads++;
      activeHugeCtrl = ctrl;
    }
  } else {
    waited = true;
    if (isHuge) preemptHugeReadFor(ctrl.prio);
    countedLow = await new Promise((resolve, reject) => {
      let settled = false;
      const cleanup = () => {
        const idx = transcriptReadWaiters.indexOf(entry);
        if (idx >= 0) transcriptReadWaiters.splice(idx, 1);
        ctrl.signal?.removeEventListener("abort", onAbort);
        if (ctrl.onPromote === onPromote) ctrl.onPromote = null;
      };
      const onAbort = () => {
        if (settled) return;
        settled = true;
        cleanup();
        pumpTranscriptReadWaiters();
        reject(abortErr(ctrl.signal));
      };
      const onPromote = () => {
        if (isHuge) preemptHugeReadFor(ctrl.prio);
        pumpTranscriptReadWaiters();
      };
      const entry = {
        ctrl,
        isHuge,
        grant(low) {
          if (settled) return;
          settled = true;
          cleanup();
          resolve(low);
        },
      };
      ctrl.onPromote = onPromote;
      ctrl.signal?.addEventListener("abort", onAbort, { once: true });
      transcriptReadWaiters.push(entry);
      if (ctrl.signal?.aborted) onAbort();
    });
  }
  const releaseLowOnPromote = () => {
    if (countedLow && ctrl.prio > 0) {
      countedLow = false;
      activeLowReads--;
      pumpTranscriptReadWaiters();
    }
  };
  ctrl.onPromote = releaseLowOnPromote;
  releaseLowOnPromote();
  try {
    if (ctrl.signal?.aborted) throw abortErr(ctrl.signal);
    return await read(waited);
  } finally {
    if (ctrl.onPromote === releaseLowOnPromote) ctrl.onPromote = null;
    if (countedLow) activeLowReads--;
    if (isHuge) {
      activeHugeReads--;
      if (activeHugeCtrl === ctrl) activeHugeCtrl = null;
    }
    activeTranscriptReads--;
    pumpTranscriptReadWaiters();
  }
}

function touchCachedTranscript(target, entry) {
  if (transcriptCache.get(target) !== entry) return;
  transcriptCache.delete(target);
  transcriptCache.set(target, entry);
}

function withTranscriptCompact(transcript, compact) {
  if (transcript.compact === compact) return transcript;
  const view = { ...transcript, compact };
  const source = verifiedSnapshots.get(transcript);
  if (source) verifiedSnapshots.set(view, source);
  const cur = transcriptCursors.get(transcript);
  if (cur) transcriptCursors.set(view, { ...cur, compact });
  return view;
}

async function transcriptReceiptInfo(receiptFile) {
  try { return await lstatAsync(receiptFile, { bigint: true }); } catch { return undefined; }
}

async function loadTranscriptAsync(brainDir, target, info, receiptFile, receiptInfo, cold, readSeq, ctrl, streamThreshold = STREAM_TRANSCRIPT_BYTES, minBytes = sampledVerifyMinBytes) {
  if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
  const meta = transcriptMeta(brainDir, target, info, receiptInfo, readSeq);
  const { size, volatile, fileMeta, receiptVersion, nowMs, ageMs, pastRacyTick, remembered, cached } = meta;
  const previousFileMeta = cached?.fileMeta;
  const previousReceiptVersion = cached?.receiptVersion;
  const previousTranscript = cached?.transcript;
  const stillCached = () => !!cached && transcriptCache.get(target) === cached &&
    cached.fileMeta === previousFileMeta && cached.receiptVersion === previousReceiptVersion;
  const wakeTranscript = (steps, branch, revision, updates, generation, updateVersion, structural) =>
    buildWakeTranscriptAsync(steps, branch, revision, false, volatile, receiptInfo, receiptFile, updates, generation, updateVersion, ctrl, structural);
  const reuse = async verification => {
    const wakeChanged = previousReceiptVersion !== receiptVersion;
    const unverifiedAppends = verification ? 0 : cached.unverifiedAppends;
    const transcript = wakeChanged
      ? await wakeTranscript(cached.baseSteps, cached.branch, cached.baseRevision, cached.baseUpdates, cached.baseGeneration, cached.baseUpdateVersion, cached.baseStructural)
      : previousTranscript;
    if (stillCached()) {
      Object.assign(cached, verification);
      if (wakeChanged) {
        cached.receiptVersion = receiptVersion;
        cached.transcript = transcript;
        updateTranscriptCacheWeight(target, cached);
      }
      touchCachedTranscript(target, cached);
    }
    const cursorEntry = verification ? { ...cached, ...verification, receiptVersion } : cached;
    attachTranscriptCursor(transcript, target, cursorEntry, !!volatile || !!receiptInfo?.isFile());
    return markVerifiedSnapshot(transcript, target, meta, unverifiedAppends);
  };
  const canStore = () => {
    const currentRevision = transcriptRevisions.get(target);
    return !((transcriptCache.has(target) && !stillCached()) || (currentRevision && currentRevision !== remembered));
  };

  if (cached && cached.byteLength === size) {
    const sameMeta = cached.fileMeta === fileMeta;
    const sharedSame = inheritTargetVerification(target, cached, info, fileMeta);
    if (sharedSame) {
      const nextStable = (sameMeta && !!cached.metaStable) || !!sharedSame.metaStable;
      const ver = {
        fileMeta,
        metaStable: nextStable,
        unverifiedAppends: 0,
        verifiedAt: Math.max(cached.verifiedAt || 0, sharedSame.verifiedAt),
      };
      if (nextStable) return reuse(ver);
    }
    if (cached.fileMeta === fileMeta && cached.metaStable && !(cached.unverifiedAppends > 0 && ageMs >= DEFERRED_VERIFY_IDLE_MS)) {
      return reuse();
    }
  }
  if (cached?.dev === info.dev && cached.ino === info.ino && cached.byteLength <= size) {
    const handle = await openAsync(target, "r");
    try {
      if (cached.byteLength === size) {
        const useSampled = cached.byteLength > minBytes && fileMeta === cached.fileMeta && cached.anchorState && cached.hasher;
        if (useSampled) {
          if (await verifySampledAnchorsAsync(handle, size, cached, ctrl)) {
            recordTargetVerified(target, info, fileMeta, size, cached.hash, nowMs, pastRacyTick);
            return await reuse({ fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs });
          }
        } else {
          const { hasher, hash, bytesRead } = await hashPrefixAsync(handle, size, ctrl);
          if (bytesRead === size && hash === cached.hash) {
            recordTargetVerified(target, info, fileMeta, size, hash, nowMs, pastRacyTick);
            return await reuse({ fileMeta, metaStable: pastRacyTick, unverifiedAppends: 0, verifiedAt: nowMs, hasher });
          }
        }
        if (stillCached()) deleteTranscriptCache(target);
        clearTargetVerifyState(target);
        clearCheckpointIndexes(target);
        clearExtOutputSizeCache(brainDir);
      } else {
        const sharedPrefix = inheritTargetVerification(target, cached, info, cached.fileMeta);
        const curUnverified = sharedPrefix ? 0 : cached.unverifiedAppends;
        const curVerifiedAt = sharedPrefix ? Math.max(cached.verifiedAt || 0, sharedPrefix.verifiedAt) : cached.verifiedAt;
        const isLarge = cached.byteLength > minBytes && !!cached.anchorState && !!cached.hasher;
        const verifyEveryAppends = isLarge ? SAMPLED_VERIFY_EVERY_APPENDS : VERIFY_EVERY_APPENDS;
        const verifyEveryMs = isLarge ? SAMPLED_VERIFY_EVERY_MS : VERIFY_EVERY_MS;
        const anchorStart = cached.byteLength - cached.tailAnchor.length;
        const headLen = Math.min(TAIL_ANCHOR_BYTES, cached.byteLength);
        const headIntact = pastRacyTick || !!cached.headHash &&
          bufferSampleHash(await readRangeAsync(handle, 0, headLen, ctrl)) === cached.headHash;
        const fastAppend = headIntact && cached.byteLength > FULL_PREFIX_VERIFY_BYTES &&
          cached.parsedOffset >= anchorStart && cached.hasher && curUnverified < verifyEveryAppends &&
          nowMs - curVerifiedAt < verifyEveryMs;
        let delta, added, hasher, unverifiedAppends = 0, verifiedAt = nowMs;
        if (fastAppend) {
          const length = size - anchorStart;
          const chunk = await readRangeAsync(handle, anchorStart, length, ctrl);
          if (chunk.length === length && chunk.subarray(0, cached.tailAnchor.length).equals(cached.tailAnchor)) {
            delta = chunk.subarray(cached.parsedOffset - anchorStart);
            added = chunk.subarray(cached.tailAnchor.length);
            hasher = cached.hasher.copy().update(added);
            unverifiedAppends = curUnverified + 1;
            verifiedAt = curVerifiedAt;
          }
        } else if (isLarge && headIntact && cached.parsedOffset >= anchorStart) {
          const length = size - anchorStart;
          const chunk = await readRangeAsync(handle, anchorStart, length, ctrl);
          if (chunk.length === length && chunk.subarray(0, cached.tailAnchor.length).equals(cached.tailAnchor) &&
              await verifySampledAnchorsAsync(handle, cached.byteLength, cached, ctrl, { skipTail: true, skipHead: !pastRacyTick })) {
            delta = chunk.subarray(cached.parsedOffset - anchorStart);
            added = chunk.subarray(cached.tailAnchor.length);
            hasher = cached.hasher.copy().update(added);
          }
        } else if (!isLarge) {
          const prefix = await hashPrefixAsync(handle, cached.byteLength, ctrl);
          if (prefix.bytesRead === cached.byteLength && prefix.hash === cached.hash) {
            const length = size - cached.parsedOffset;
            const chunk = await readRangeAsync(handle, cached.parsedOffset, length, ctrl);
            if (chunk.length === length) {
              delta = chunk;
              added = chunk.subarray(cached.byteLength - cached.parsedOffset);
              hasher = prefix.hasher.update(added);
            }
          }
        }
        if (delta) {
          const parsed = await parseTranscriptBufferAsync(delta, cached.committedSteps, cached.committedBranch,
            cached.committedNativeRevision, cached.committedTail, cached.committedRestored, ctrl, cached.committedStructural || cached.baseStructural || "");
          const hash = hasher.copy().digest("hex");
          const revision = remembered?.branch === parsed.branch && remembered.nativeRevision === parsed.nativeRevision
            ? remembered.revision : parsed.nativeRevision;
          const store = canStore();
          if (parsed.updates?.length > 0 || parsed.branch !== cached.branch || parsed.committedTail || parsed.committedRestored) {
            clearCheckpointIndexes(target);
          }
          if (unverifiedAppends === 0) {
            recordTargetVerified(target, info, fileMeta, size, hash, verifiedAt, pastRacyTick);
          }
          const revisionInfo = recordTranscriptRev(target, size, hash, parsed, revision, remembered, readSeq, true);
          const transcript = await wakeTranscript(parsed.out, parsed.branch, revision,
            revisionInfo.updates, revisionInfo.generation, revisionInfo.updateVersion, revisionInfo.structural);
          const nextAnchorState = feedAnchorState(cloneAnchorState(cached.anchorState) || createAnchorState(minBytes), added, cached.byteLength);
          const entry = makeTranscriptEntry(brainDir, cold, info, meta, size, cached.parsedOffset + parsed.completeLen,
            parsed, hash, hasher, cached.headHash, extendTailAnchor(cached.tailAnchor, added), nextAnchorState,
            unverifiedAppends, verifiedAt, revision, revisionInfo.updates, revisionInfo.generation,
            revisionInfo.updateVersion, transcript, revisionInfo.structural);
          if (store) storeTranscriptCache(target, entry);
          attachTranscriptCursor(transcript, target, entry, !!volatile || !!receiptInfo?.isFile());
          return markVerifiedSnapshot(transcript, target, meta, unverifiedAppends);
        }
        if (stillCached()) deleteTranscriptCache(target);
        clearTargetVerifyState(target);
        clearCheckpointIndexes(target);
        clearExtOutputSizeCache(brainDir);
      }
    } finally {
      await handle.close();
    }
  }

  let parsed, hasher, hash, headHash, tailAnchor, anchorState, byteLength, rememberedPrefixHash;
  const readBuffer = async () => {
    try {
      return ctrl?.signal ? await readFileAsync(target, { signal: ctrl.signal }) : await readFileAsync(target);
    } catch (err) {
      if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
      throw err;
    }
  };
  if (size > streamThreshold) {
    ({ parsed, hasher, hash, headHash, tailAnchor, anchorState, byteLength, rememberedPrefixHash } =
      await readWholeTranscriptStreamAsync(target, remembered, ctrl, minBytes));
  } else {
    let buffer = await readBuffer();
    if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
    if (buffer.length === 0 && cached?.baseSteps?.length > 0 && ageMs < RACY_SEC_MS) {
      await new Promise((r) => setTimeout(r, 30));
      if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
      buffer = await readBuffer();
      if (ctrl?.signal?.aborted) throw abortErr(ctrl.signal);
      if (buffer.length === 0) return reuse();
    }
    parsed = await parseTranscriptBufferAsync(buffer, undefined, undefined, undefined, undefined, undefined, ctrl);
    const prefixLen = remembered?.branch === parsed.branch && buffer.length >= remembered.byteLength ? remembered.byteLength : -1;
    ({ hasher, prefixHash: rememberedPrefixHash } = await hashBufferAsync(buffer, ctrl, prefixLen));
    hash = hasher.copy().digest("hex");
    headHash = bufferSampleHash(buffer, 0, Math.min(TAIL_ANCHOR_BYTES, buffer.length));
    tailAnchor = Buffer.from(buffer.subarray(Math.max(0, buffer.length - TAIL_ANCHOR_BYTES)));
    anchorState = feedAnchorState(createAnchorState(minBytes), buffer, 0);
    byteLength = buffer.length;
  }
  let revision = parsed.nativeRevision;
  let extInvalid = !!cached;
  let rewrittenPrefix = false;
  if (remembered) {
    if (remembered.branch === parsed.branch && byteLength >= remembered.byteLength && rememberedPrefixHash === remembered.hash) {
      if (parsed.nativeRevision === remembered.nativeRevision) revision = remembered.revision;
    } else {
      extInvalid = true;
      if (remembered.branch === parsed.branch) {
        revision = hash.slice(0, 20);
        rewrittenPrefix = true;
      }
    }
  }
  if (extInvalid) {
    clearExtOutputSizeCache(brainDir);
    clearCheckpointIndexes(target);
  }
  const store = canStore();
  const revisionInfo = recordTranscriptRev(target, byteLength, hash, parsed, revision, remembered, readSeq, false, rewrittenPrefix);
  const transcript = await wakeTranscript(parsed.out, parsed.branch, revision,
    revisionInfo.updates, revisionInfo.generation, revisionInfo.updateVersion, revisionInfo.structural);
  if (byteLength !== size || (byteLength === 0 && lastContentReadVersions.has(target))) {
    if (store && stillCached()) deleteTranscriptCache(target);
    clearTargetVerifyState(target);
    clearCheckpointIndexes(target);
    return transcript;
  }
  recordTargetVerified(target, info, fileMeta, size, hash, nowMs, pastRacyTick);
  const entry = makeTranscriptEntry(brainDir, cold, info, meta, size, parsed.completeLen,
    parsed, hash, hasher, headHash, tailAnchor, anchorState, 0, nowMs, revision, revisionInfo.updates,
    revisionInfo.generation, revisionInfo.updateVersion, transcript, revisionInfo.structural);
  if (store) storeTranscriptCache(target, entry);
  attachTranscriptCursor(transcript, target, entry, !!volatile || !!receiptInfo?.isFile());
  return markVerifiedSnapshot(transcript, target, meta, 0);
}

function settledAsyncTranscript(target, info, fileMeta, receiptVersion) {
  const cached = transcriptCache.get(target);
  if (!cached || cached.receiptVersion !== receiptVersion) return null;
  if (cached.byteLength === Number(info.size)) {
    const sameMeta = cached.fileMeta === fileMeta;
    const shared = inheritTargetVerification(target, cached, info, fileMeta);
    if (shared && (sameMeta || shared.metaStable)) {
      cached.unverifiedAppends = 0;
      cached.verifiedAt = Math.max(cached.verifiedAt || 0, shared.verifiedAt);
      cached.fileMeta = fileMeta;
      cached.metaStable = (sameMeta && !!cached.metaStable) || !!shared.metaStable;
    }
  }
  if (!cached.metaStable || cached.fileMeta !== fileMeta) return null;
  if (cached.unverifiedAppends && Date.now() - Math.max(Number(info.mtimeMs), Number(info.ctimeMs)) >= DEFERRED_VERIFY_IDLE_MS) return null;
  touchTranscriptRevision(target);
  touchCachedTranscript(target, cached);
  return markVerifiedSnapshot(cached.transcript, target, { fileMeta, receiptVersion }, cached.unverifiedAppends);
}

async function readCheckpointSliceAsync(target, byteStart, byteEnd, expectedStepCount, opts = {}) {
  const reqSignal = opts?.signal;
  if (reqSignal?.aborted) throw abortErr(reqSignal);
  const length = byteEnd - byteStart;
  if (!target || byteStart < 0 || length <= 0 || expectedStepCount <= 0) return null;
  const reqPrio = normalizePriority(opts?.priority ?? "high");
  const effPrio = Math.max(reqPrio, opts?._parentCtrl?.prio ?? 0);
  const endHigh = effPrio >= 2 ? beginHighWork() : null;
  const isHuge = length > HUGE_TRANSCRIPT_READ_BYTES;
  const makeCtrl = () => makeWorkCtrl(effPrio, reqSignal, opts?._parentCtrl);
  let ctrl = makeCtrl();
  try {
    for (;;) {
      try {
        return await withTranscriptReadSlot(ctrl, async () => {
          const handle = await openAsync(target, "r");
          try {
            const buf = await readRangeAsync(handle, byteStart, length, ctrl);
            if (buf.length !== length) return null;
            const parsed = await parseTranscriptBufferAsync(buf, undefined, "", "", undefined, undefined, ctrl);
            if (parsed.out.length !== expectedStepCount || parsed.branch || parsed.committedTail || parsed.committedRestored) {
              return null;
            }
            return parsed.out;
          } finally {
            await handle.close();
          }
        }, isHuge);
      } catch (err) {
        if (!isPreemptedError(err)) throw err;
        if (reqSignal?.aborted) throw abortErr(reqSignal);
        ctrl.cleanup?.();
        ctrl = makeCtrl();
      }
    }
  } catch (err) {
    if (err?.code === "cancelled" || reqSignal?.aborted) throw err;
    return null;
  } finally {
    ctrl.cleanup?.();
    endHigh?.();
  }
}

function awaitFlightWithSignal(flight, signal) {
  if (!signal) {
    flight.waiters++;
    return flight.promise.finally(() => {
      flight.waiters--;
    });
  }
  if (signal.aborted) {
    if (flight.waiters === 0 && !flight.settled) {
      flight.onCancel?.();
      flight.ctrl.abort(signal.reason);
    }
    return Promise.reject(abortErr(signal));
  }
  flight.waiters++;
  return new Promise((resolve, reject) => {
    let settled = false;
    const leave = (aborted) => {
      if (settled) return;
      settled = true;
      signal.removeEventListener("abort", onAbort);
      if (--flight.waiters === 0 && !flight.settled && aborted) {
        flight.onCancel?.();
        flight.ctrl.abort(signal.reason);
      }
    };
    const onAbort = () => {
      leave(true);
      reject(abortErr(signal));
    };
    signal.addEventListener("abort", onAbort, { once: true });
    flight.promise.then(
      val => { if (!settled) { leave(false); resolve(val); } },
      err => { if (!settled) { leave(false); reject(err); } },
    );
  });
}

async function readTranscriptAsync(brainDir, full = false, opts = {}) {
  const reqSignal = opts?.signal;
  if (reqSignal?.aborted) throw abortErr(reqSignal);
  const reqPrio = normalizePriority(opts?.priority ?? (opts?.cold ? "low" : "normal"));
  const currentPrio = () => Math.max(reqPrio, opts?._parentCtrl?.prio ?? 0);
  const streamThreshold = typeof opts?.streamThreshold === "number" && opts.streamThreshold >= 0 ? opts.streamThreshold : STREAM_TRANSCRIPT_BYTES;
  const minBytes = resolveSampledMinBytes(opts);
  const endHigh = currentPrio() >= 2 ? beginHighWork() : null;
  const readSeq = ++transcriptReadSerial;
  const logs = join(brainDir, ".system_generated", "logs");
  const file = join(logs, full ? "transcript_full.jsonl" : "transcript.jsonl");
  const receiptFile = join(brainDir, WAKE_RECEIPTS);
  const stat = target => statAsync(target, { bigint: true });
  const versionKey = (target, info, receiptInfo) => `${target}|${fileStatKey(info)}|${wakeVersion(receiptInfo, volatileWakes.get(brainDir), brainDir)}`;
  try {
    for (;;) {
      if (reqSignal?.aborted) throw abortErr(reqSignal);
      let target = file;
      let info;
      try { info = await stat(target); } catch {
        if (full) {
          target = join(logs, "transcript.jsonl");
          try { info = await stat(target); } catch {}
        }
      }
      if (!info) return missingTranscript(file, readSeq);
      missingTranscriptVersions.delete(file);
      const compact = target !== file;
      let receiptInfo = await transcriptReceiptInfo(receiptFile);
      if (reqSignal?.aborted) throw abortErr(reqSignal);
      const key = versionKey(target, info, receiptInfo);
      let flight = transcriptFlights.get(key);
      if (flight) {
        if (opts?._parentCtrl?.children) {
          opts._parentCtrl.children.add(flight.ctrl);
        }
        promoteWorkCtrl(flight.ctrl, currentPrio());
      } else {
        const hit = settledAsyncTranscript(target, info, fileStatKey(info), wakeVersion(receiptInfo, volatileWakes.get(brainDir), brainDir));
        if (hit) return withTranscriptCompact(hit, compact);
        let ctrl = makeWorkCtrl(currentPrio(), undefined, opts?._parentCtrl);
        const entry = {
          ctrl,
          waiters: 0,
          settled: false,
          onCancel() {
            if (transcriptFlights.get(key) === entry) transcriptFlights.delete(key);
          },
          promise: null,
        };
        const isHuge = willBeHugeRead(info, fileStatKey(info), transcriptCache.get(target), minBytes);
        entry.promise = (async () => {
          for (;;) {
            try {
              return await withTranscriptReadSlot(ctrl, async waited => {
                // A synchronous turn poll can advance the cache while a list read
                // awaits stat. Confirm an apparent truncation before dropping the prefix.
                if (waited || transcriptCache.get(target)?.byteLength > info.size) {
                  info = await stat(target);
                  receiptInfo = await transcriptReceiptInfo(receiptFile);
                }
                return loadTranscriptAsync(brainDir, target, info, receiptFile, receiptInfo, opts?.cold === true, readSeq, ctrl, streamThreshold, minBytes);
              }, isHuge);
            } catch (err) {
              if (!isPreemptedError(err)) throw err;
              if (reqSignal?.aborted) throw abortErr(reqSignal);
              const nextPrio = Math.max(ctrl.prio, currentPrio());
              ctrl.cleanup?.();
              ctrl = makeWorkCtrl(nextPrio, undefined, opts?._parentCtrl);
              entry.ctrl = ctrl;
            }
          }
        })().finally(() => {
          entry.settled = true;
          ctrl.cleanup?.();
          if (transcriptFlights.get(key) === entry) transcriptFlights.delete(key);
        });
        entry.promise.catch(() => {});
        transcriptFlights.set(key, entry);
        flight = entry;
      }
      try {
        return withTranscriptCompact(await awaitFlightWithSignal(flight, reqSignal), compact);
      } finally {
        opts?._parentCtrl?.children?.delete(flight.ctrl);
      }
    }
  } catch (err) {
    if (err?.code === "cancelled" || reqSignal?.aborted) throw err;
    return full ? withTranscriptCompact(await readTranscriptAsync(brainDir, false, opts), true)
      : missingTranscript(file, readSeq);
  } finally {
    endHigh?.();
  }
}

const NATIVE_WORKING_STATUSES=new Set(["CASCADE_RUN_STATUS_RUNNING","CASCADE_RUN_STATUS_CANCELING","CASCADE_RUN_STATUS_BUSY"]);function nativeWorking(summary){return!summary?.killed&&(NATIVE_WORKING_STATUSES.has(summary?.status)||!!summary?.not_fully_idle)}function transcriptStatus(steps,summary){return transcriptState(steps,summary).status}function isCompactCommand(text){return/^\/compact(?:\s|$)/i.test(String(text||"").trim())}function transcriptStateEvidence(steps){const l=steps.findLastIndex(s=>["USER_INPUT","PLANNER_RESPONSE","GENERIC","ERROR_MESSAGE"].includes(s?.type)&&!(s.type==="USER_INPUT"&&isCompactCommand(cleanUserText(s.content)))),last=l>=0?steps[l]:void 0;let turnStart=0;for(let i=l;i>=0;i--){const s=steps[i];if(s?.type==="PERSONA_AUTONOMOUS_WAKE"||s?.[OBSERVED_WAKE]){turnStart=i;break}if(s?.type==="USER_INPUT"&&!isCompactCommand(cleanUserText(s.content))&&!s.steered&&(!s.source||s.source==="USER_EXPLICIT")){turnStart=i;break}}const sf=createSilentFinishTracker();let f=!1,lastFailed=!1;for(let i=turnStart;i<=l;i++){const s=steps[i];if(!s)continue;const idx=typeof s.native_step_index=="number"&&s.native_step_index>=0?s.native_step_index:typeof s.step_index=="number"&&s.step_index>=0?s.step_index:-1;sf.observeStep(s,idx);if(s.type==="USER_INPUT"&&!isCompactCommand(cleanUserText(s.content))){if(s.prompt_notice?.error&&!sf.suppress("error",s.prompt_notice.error.turn_error))f=!0;continue}if(s.type==="ERROR_MESSAGE"){if(!sf.suppress(isInterruptedErrorStep(s)?"interrupted":"error",s.error||s.content||"")){f=!0;if(i===l)lastFailed=!0}continue}if(isPlannerErrorStep(s)){const pf=plannerFailure(s);if(!pf||!sf.suppress(pf.kind,pf.text)){f=!0;if(i===l)lastFailed=!0}continue}if(i===l&&isFailedAgyStatus(s.status)&&!sf.suppress("cancelled",""))lastFailed=!0}return{empty:steps.length===0,last:last&&{index:last.step_index,type:last.type,failed:f||lastFailed,completed:completedReply(last)}}}function transcriptStateFromEvidence({last,empty},summary,opts){if(summary?.killed)return{status:"idle"};if(nativeWorking(summary))return{status:"working"};const q=opts?.quietUnspecified===!0&&!!summary&&(summary.status==null||summary.status===""||summary.status==="CASCADE_RUN_STATUS_UNSPECIFIED");if(!last)return empty&&(summary?.status==="CASCADE_RUN_STATUS_IDLE"||q)&&summary.step_count===0?{status:"idle"}:{status:"unknown",reason:"no_relevant_step"};if(last.failed)return{status:"idle"};if(!summary)return{status:"unknown",reason:"no_summary"};if(summary.status!=="CASCADE_RUN_STATUS_IDLE"&&!q)return{status:"unknown",reason:"summary_not_idle"};if(!Number.isInteger(last.index))return{status:"unknown",reason:"no_step_index"};if(!(summary.step_count>last.index))return{status:"unknown",reason:"summary_behind"};return{status:last.completed?"done":"idle"}}function transcriptState(steps,summary,opts){return transcriptStateFromEvidence(transcriptStateEvidence(steps),summary,opts)}
function workspacePathOf(summary,fallbackCwd="",skip=null){if(Array.isArray(summary?.WorkspaceURIs)&&summary.WorkspaceURIs.length>0)for(const raw of summary.WorkspaceURIs){if(typeof raw!="string")continue;const u=raw.trim();if(!u||u.includes("\0"))continue;let p=u;if(/^file:\/\//i.test(u))try{const parsed=new URL(u);if(parsed.hostname&&parsed.hostname.toLowerCase()!=="localhost"||parsed.pathname.startsWith("//")||(p=decodeURIComponent(parsed.pathname),p.startsWith("//")||p.includes("\0")))continue;/^\/[A-Za-z]:\//.test(p)&&(p=p.slice(1))}catch{continue}if(p&&!p.includes("\0")&&!(skip&&skip(p)))return p}return fallbackCwd}function personaModeToAgy(mode){switch(mode){case"plan":return"plan";case"acceptEdits":return"accept-edits";case"auto":return"auto";case"bypassPermissions":return"accept-edits";default:return"default"}}function agyModeToPersona(mode){switch(mode){case"auto":return"auto";case"plan":return"plan";case"accept-edits":return"acceptEdits";default:return"default"}}const AGY_CONTEXT_LABEL = /Content of persona-context:\/\/[^\s<>]+:\r?\n/g;
const AGY_CONTEXT_LABEL_Y = /Content of persona-context:\/\/[^\s<>]+:\r?\n/y;
const AGY_BARE_CONTEXT_NAMES = new Set(CONTEXT_NAMES);
const AGY_QUOTE_KINDS = ["quote", "quoted-message", "forward"];
const AGY_WS_Y = /\s*/y;
const AGY_SPACE_CHAR_RE = /\s/;
const AGY_TRAILING_TAG_Y = /(?:<attached_images>(?:(?!<\/?attached_images>)[\s\S])*?<\/attached_images>|\[\d+ attached pictures? (?:was|were) incomplete or damaged[^\r\n\]]*\]|<truncated \d+ bytes>)/iy;
const AGY_CLOSE_TAG_Y = new RegExp(`</${CONTEXT_PATTERN}>`, "iy");
const AGY_LEGACY_CONTEXT_OPEN_Y = new RegExp(`<${CONTEXT_PATTERN}\\b[^>]*>`, "iy");
const AGY_LEGACY_CONTEXT_TOKEN_RE = new RegExp(`<${CONTEXT_PATTERN}(?:\\s+[^<>]*)?>|</${CONTEXT_PATTERN}\\s*>`, "g");
const AGY_LEGACY_TRAILING_VIEW_ERRORS = /(?:^|\n)<persona-view-errors\b[^>]*>[\s\S]*?<\/persona-view-errors>\s*$/i;
const AGY_LEGACY_VIEW_ERRORS_RE = /<persona-view-errors\b[^>]*>[\s\S]*?<\/persona-view-errors>\s*/g;
const AGY_VIRTUAL_SNAPSHOT_REFS = "@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]";
// The only attributed <persona-context> kinds that server/internal/node/assistant_runtime.go injects into
// params.context (and buildPromptBlocks splits into persona-context:///typed.txt). Keep user-visible
// kinds (quote, quoted-message, forward, message-source, context) protected after visible user text.
const AGY_TYPED_CONTEXT_KINDS = ["compaction-recovery", "skill-instructions"];

function isTypedContextResource(labelText, openTag) {
  return (labelText === "Content of persona-context:///typed.txt:\n" ||
    labelText === "Content of persona-context:///typed.txt:\r\n") &&
    AGY_BARE_CONTEXT_NAMES.has(openTag.rawName) &&
    hasContextKind(openTag.attrs, AGY_TYPED_CONTEXT_KINDS, true);
}

function stripLeadingSnapshotEnds(body) {
  let pos = 0;
  let lastMatchedEnd = 0;
  const n = body.length;
  for (;;) {
    while (pos < n && AGY_SPACE_CHAR_RE.test(body[pos])) pos++;
    AGY_CLOSE_TAG_Y.lastIndex = pos;
    if (!AGY_CLOSE_TAG_Y.exec(body)) break;
    pos = AGY_CLOSE_TAG_Y.lastIndex;
    while (pos < n && AGY_SPACE_CHAR_RE.test(body[pos])) pos++;
    lastMatchedEnd = pos;
  }
  return lastMatchedEnd > 0 ? body.slice(lastMatchedEnd) : body;
}

function extractUserRequest(raw) {
  const open = raw.indexOf("<USER_REQUEST>");
  if (open < 0) return null;
  const start = open + 14;
  const close = raw.indexOf("</USER_REQUEST>", start);
  if (close < 0) return null;
  return raw.slice(start, close).trim();
}

function trimRightCrLf(s, start, end) {
  while (end > start) {
    const c = s.charCodeAt(end - 1);
    if (c !== 10 && c !== 13) break;
    end--;
  }
  return s.slice(start, end);
}

function trimLeftCrLf(s, start) {
  while (start < s.length) {
    const c = s.charCodeAt(start);
    if (c !== 10 && c !== 13) break;
    start++;
  }
  return s.slice(start);
}

function stripPhantomCompactTail(body, allowTruncated) {
  if (!body.endsWith("/compact")) return body;
  const end = body.length - 8;
  if (end >= 1 && body.charCodeAt(end - 1) === 10) {
    const cut = end >= 2 && body.charCodeAt(end - 2) === 13 ? end - 2 : end - 1;
    return body.slice(0, cut).trim();
  }
  if (end >= 18 && body.endsWith("</attached_images>", end)) {
    return body.slice(0, end).trim();
  }
  if (allowTruncated && end >= 19 && body.endsWith(" bytes>", end)) {
    let d = end - 7;
    let digits = 0;
    while (d > 0) {
      const c = body.charCodeAt(d - 1);
      if (c < 48 || c > 57) break;
      d--;
      digits++;
    }
    if (digits > 0 && d >= 11 && body.startsWith("<truncated ", d - 11)) {
      return body.slice(0, end).trim();
    }
  }
  return body;
}

// Precompute sorted (prevLineStart, currLineStart) pairs where a blank line immediately precedes
// a non-tag line so checking whether a nested span contains user prose stays O(log n).
function agyBuildUserParagraphIndex(text) {
  const prevStarts = [];
  const currStarts = [];
  let blank = false;
  let blankStart = -1;
  let pos = 0;
  while (pos <= text.length) {
    const nl = text.indexOf("\n", pos);
    const lineEnd = nl < 0 ? text.length : nl;
    let p = pos;
    while (p < lineEnd && AGY_SPACE_CHAR_RE.test(text[p])) p++;
    if (p === lineEnd) {
      blank = true;
      blankStart = pos;
    } else {
      if (blank && text.charCodeAt(p) !== 60) {
        prevStarts.push(blankStart);
        currStarts.push(pos);
      }
      blank = false;
    }
    if (nl < 0) break;
    pos = nl + 1;
  }
  return { prevStarts, currStarts };
}

function agyHasUserParagraphInRange(para, nestedEnd, fullEnd) {
  const { prevStarts, currStarts } = para;
  let lo = 0, hi = prevStarts.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (prevStarts[mid] <= nestedEnd) lo = mid + 1;
    else hi = mid;
  }
  return lo < prevStarts.length && currStarts[lo] < fullEnd;
}

// Pre-tokenize context tags once per call with a quote-aware O(n) scanner so balanced close matching
// and trailing-tail checks stay linear and never split on ">" inside quoted attribute values.
function agyIndexContextTags(text) {
  const rawTags = scanContextTags(text, true);
  const n = rawTags.length;
  const tags = new Array(n);
  const tagAt = new Map();
  for (let i = 0; i < n; i++) {
    const t = rawTags[i];
    if (t.close) {
      tags[i] = { start: t.start, end: t.end, close: true, bare: false, rawName: t.name, attrs: "" };
    } else {
      const bare = AGY_BARE_CONTEXT_NAMES.has(t.name) && !t.attrs.trim();
      tagAt.set(t.start, i);
      tags[i] = { start: t.start, end: t.end, close: false, bare, rawName: t.name, attrs: t.attrs };
    }
  }
  const closeMatch = new Int32Array(n).fill(-1);
  const firstNestedClose = new Int32Array(n).fill(-1);
  const stack = [];
  for (let i = 0; i < n; i++) {
    if (!tags[i].close) {
      stack.push(i);
    } else if (stack.length) {
      const openIdx = stack.pop();
      closeMatch[openIdx] = i;
      if (stack.length) {
        const parent = stack[stack.length - 1];
        if (firstNestedClose[parent] < 0) firstNestedClose[parent] = i;
      }
    }
  }
  return { tags, tagAt, closeMatch, firstNestedClose };
}

// Native agy CLI exports wrap prompts in <USER_REQUEST> and concatenate [text, resource] without a
// separator. Whenever visible user text precedes a candidate resource (whether fused or newline-
// separated), require an attribute-less outer context tag with a matching closing tag name so
// attributed quotes stay intact. Fused labels are only stripped inside <USER_REQUEST> when everything
// after the outer block is system trailing envelope/suffix data. For newline-separated resources,
// prefer the full balanced closing tag whenever only trailing envelope/suffix/context blocks follow,
// falling back to the nested-paragraph heuristic only when ordinary user prose follows outside.
function agyStripContextResources(text, allowFusedTrailing = false, allowTrailingCompact = false) {
  if (!text.includes("Content of persona-context://")) return text;
  const { tags, tagAt, closeMatch, firstNestedClose } = agyIndexContextTags(text);
  const tailMemoStrict = new Map();
  const tailMemoLoose = new Map();
  let paraIndex = null;
  let viewErrorsEnd = null;

  function viewErrorsEndAt(pos) {
    if (viewErrorsEnd === null) {
      viewErrorsEnd = new Map();
      for (const [s, e] of findViewErrorsSpans(text)) viewErrorsEnd.set(s, e);
    }
    return viewErrorsEnd.get(pos);
  }

  function isTrailingTail(startPos, allowQuoted) {
    const memo = allowQuoted ? tailMemoLoose : tailMemoStrict;
    const visited = [];
    let p = startPos;
    let result = false;
    for (;;) {
      AGY_WS_Y.lastIndex = p;
      p += AGY_WS_Y.exec(text)[0].length;
      if (p >= text.length || (allowFusedTrailing && text.slice(p) === AGY_VIRTUAL_SNAPSHOT_REFS)) { result = true; break; }
      const cached = memo.get(p);
      if (cached !== undefined) { result = cached; break; }
      visited.push(p);
      AGY_CONTEXT_LABEL_Y.lastIndex = p;
      const l = AGY_CONTEXT_LABEL_Y.exec(text);
      const o = l ? p + l[0].length : p;
      const openIdx = tagAt.get(o);
      if (openIdx !== undefined) {
        const closeIdx = closeMatch[openIdx];
        if (closeIdx < 0) { result = false; break; }
        const openTag = tags[openIdx];
        const closeTag = tags[closeIdx];
        const sameName = openTag.rawName === closeTag.rawName;
        const ok = l
          ? (openTag.bare || isTypedContextResource(l[0], openTag)) && sameName
          : sameName && (allowQuoted || openTag.bare || !hasContextKind(openTag.attrs, AGY_QUOTE_KINDS, false));
        if (!ok) { result = false; break; }
        p = closeTag.end;
        continue;
      }
      if (l) { result = false; break; }
      if (text.charCodeAt(p) === 60 && (text.charCodeAt(p + 1) === 112 || text.charCodeAt(p + 1) === 80)) {
        const veEnd = viewErrorsEndAt(p);
        if (veEnd !== undefined) { p = veEnd; continue; }
      }
      AGY_TRAILING_TAG_Y.lastIndex = p;
      const k = AGY_TRAILING_TAG_Y.exec(text);
      if (k) { p += k[0].length; continue; }
      result = allowTrailingCompact && text.length - p === 8 && text.startsWith("/compact", p);
      break;
    }
    for (const v of visited) memo.set(v, result);
    return result;
  }

  const out = [];
  let prevCut = 0;
  let visScan = 0;
  let chunkVisible = false;
  let hasVisibleBefore = false;
  let stripped = false;
  for (let start = 0; start < text.length; ) {
    AGY_CONTEXT_LABEL.lastIndex = start;
    const label = AGY_CONTEXT_LABEL.exec(text);
    if (!label) break;
    const at = label.index;
    const openAt = at + label[0].length;
    const fused = at > prevCut && text[at - 1] !== "\n";
    if (fused && !allowFusedTrailing) { start = openAt; continue; }
    const openIdx = tagAt.get(openAt);
    if (openIdx === undefined) { start = openAt; continue; }
    const closeIdx = closeMatch[openIdx];
    if (closeIdx < 0) { start = openAt; continue; }
    if (!hasVisibleBefore && !chunkVisible) {
      while (visScan < at) {
        if (!AGY_SPACE_CHAR_RE.test(text[visScan])) { chunkVisible = true; break; }
        visScan++;
      }
    }
    const precededByUserText = hasVisibleBefore || chunkVisible;
    const openTag = tags[openIdx];
    const closeTag = tags[closeIdx];
    if ((fused || precededByUserText) && ((!openTag.bare && !isTypedContextResource(label[0], openTag)) || openTag.rawName !== closeTag.rawName)) {
      start = openAt;
      continue;
    }
    const fullEnd = closeTag.end;
    const trailing = isTrailingTail(fullEnd, !fused);
    if (fused && !trailing) { start = openAt; continue; }
    let end = fullEnd;
    if (!fused && !trailing && firstNestedClose[openIdx] >= 0 && precededByUserText) {
      const nestedEnd = tags[firstNestedClose[openIdx]].end;
      paraIndex ??= agyBuildUserParagraphIndex(text);
      if (agyHasUserParagraphInRange(paraIndex, nestedEnd, fullEnd)) end = nestedEnd;
    }
    const chunk = trimRightCrLf(text, prevCut, at);
    if (chunk) {
      out.push(chunk);
      if (precededByUserText) hasVisibleBefore = true;
    }
    stripped = true;
    prevCut = end;
    while (prevCut < text.length && (text[prevCut] === "\r" || text[prevCut] === "\n")) prevCut++;
    visScan = prevCut;
    chunkVisible = false;
    start = prevCut;
  }
  if (!stripped) return text;
  const tail = text.slice(prevCut);
  if (tail) out.push(tail);
  return out.join("\n\n");
}

// Reproduce the pre-fix cleanUserText semantics solely for migrating persisted queue receipts
// written before this change (nested snapshots, fused labels, trailing view-errors, <truncated>/compact).
function legacyHasUserParagraph(text) {
  let blank = false;
  for (const line of text.split("\n").slice(1)) {
    const trimmed = line.trim();
    if (!trimmed) { blank = true; continue; }
    if (blank && !trimmed.startsWith("<")) return true;
    blank = false;
  }
  return false;
}

function legacyResourceEnd(text, open, allowUserBoundary) {
  let depth = 0, firstNested = -1, m;
  for (CONTEXT_TAG_RE.lastIndex = open; (m = CONTEXT_TAG_RE.exec(text)); ) {
    const raw = m[0].trim();
    if (raw.startsWith("</")) {
      if (--depth < 0) return -1;
      if (depth === 1 && firstNested < 0) firstNested = CONTEXT_TAG_RE.lastIndex;
      if (depth === 0) {
        return allowUserBoundary && firstNested >= 0 && legacyHasUserParagraph(text.slice(firstNested, CONTEXT_TAG_RE.lastIndex))
          ? firstNested
          : CONTEXT_TAG_RE.lastIndex;
      }
    } else if (!raw.endsWith("/>")) {
      depth++;
    }
  }
  return -1;
}

function legacyStripContextResources(text) {
  if (!text.includes("Content of persona-context://")) return text;
  for (let start = 0; start < text.length; ) {
    AGY_CONTEXT_LABEL.lastIndex = start;
    const label = AGY_CONTEXT_LABEL.exec(text);
    if (!label) break;
    const at = label.index;
    if (at > 0 && text[at - 1] !== "\n") { start = at + label[0].length; continue; }
    const openAt = at + label[0].length;
    AGY_LEGACY_CONTEXT_OPEN_Y.lastIndex = openAt;
    if (!AGY_LEGACY_CONTEXT_OPEN_Y.test(text)) { start = openAt; continue; }
    const end = legacyResourceEnd(text, openAt, !!text.slice(0, at).trim());
    if (end < 0) { start = openAt; continue; }
    const before = trimRightCrLf(text, 0, at);
    const after = trimLeftCrLf(text, end);
    text = before && after ? `${before}\n\n${after}` : before || after;
    start = before.length;
  }
  return text;
}

// Faithfully reproduce HEAD^'s non-quote-aware CONTEXT_TOKEN_RE balanced block matcher so legacy
// receipts with embedded ">" or "/>" inside quoted attributes migrate with exact pre-fix digests.
function legacyFindContextBlocks(s){if(typeof s!="string"||!s.includes("-context"))return[];const toks=[];let hasClose=!1;AGY_LEGACY_CONTEXT_TOKEN_RE.lastIndex=0;for(let m=AGY_LEGACY_CONTEXT_TOKEN_RE.exec(s);m;m=AGY_LEGACY_CONTEXT_TOKEN_RE.exec(s)){const tok=m[0],start=m.index,end=start+tok.length;if(tok.startsWith("</")){toks.push({start,end,close:!0,attrs:"",name:tok.slice(2,-1).trim()});hasClose=!0;continue}if(tok.endsWith("/>"))continue;const ne=tok.search(/[\s>]/);toks.push({start,end,close:!1,attrs:tok.slice(ne,tok.length-1),name:tok.slice(1,ne)})}if(!hasClose||toks.length<2)return[];const n=toks.length,bal=new Int32Array(n+1);for(let i=0;i<n;i++)bal[i+1]=bal[i]+(toks[i].close?-1:1);const match=new Int32Array(n).fill(-1),next=new Map;let mv=n+1,mi=-1;for(let i=n-1;i>=0;i--){if(toks[i].close){const v=bal[i+1];next.set(v,i);if(v<=mv){mv=v;mi=i}continue}const ex=next.get(bal[i]);match[i]=ex!==void 0?ex:mi}const out=[];for(let i=0;i<n;){if(toks[i].close||match[i]<0){i++;continue}const j=match[i];out.push({start:toks[i].start,end:toks[j].end,attrs:toks[i].attrs,name:toks[i].name,closeName:toks[j].name});i=j+1}return out}

function legacyStripSnapshotBlocks(text){const s=text.replace(AGY_LEGACY_VIEW_ERRORS_RE,""),blocks=legacyFindContextBlocks(s);if(!blocks.length)return s;let out="",prev=0,changed=!1;for(const b of blocks)if(!b.attrs.trim()&&b.name===b.closeName){changed=!0,out+=s.slice(prev,b.start);let end=b.end;for(;end<s.length&&AGY_SPACE_CHAR_RE.test(s[end]);)end++;prev=end}return changed?out+s.slice(prev):s}

function cleanUserText(raw, opts) {
  if (typeof raw !== "string") return "";
  const legacy = opts?.legacyCompat === true;
  const inner = extractUserRequest(raw);
  const phantomCompact = inner !== null && inner.endsWith("/compact") &&
    (inner.slice(0, -8).includes("/compact") || AGY_TRUNCATED_RE.test(inner));
  let body = inner ?? raw;
  let prev;
  do {
    prev = body;
    body = legacy
      ? legacyStripContextResources(body).replace(AGY_LEGACY_TRAILING_VIEW_ERRORS, "")
      : agyStripContextResources(body, inner !== null && opts?.allowFusedTrailing !== false, phantomCompact);
    body = stripLeadingSnapshotEnds(body);
    body = stripLeadingSnapshotEnds(legacy ? legacyStripSnapshotBlocks(body) : stripSnapshotBlocks(body));
  } while (body !== prev);
  if (phantomCompact) body = stripPhantomCompactTail(body.trim(), !legacy);
  // Ignore old references inside a handoff. Older exports put the pair first.
  if (inner !== null) {
    const refs = AGY_VIRTUAL_SNAPSHOT_REFS;
    if (body.endsWith(refs)) body = body.slice(0, -refs.length);
    else if (body.startsWith(refs)) body = body.slice(refs.length);
  }
  return body.trim();
}
export{HUGE_TRANSCRIPT_READ_BYTES,SAMPLED_VERIFY_MIN_BYTES,isUpdateStepsTool,hasExternalOutput,LABEL,LIVE_TOOL_USE_ID,MAX_TRANSCRIPT_CACHE_BYTES,PREFIX,RUNTIME,abortErr,agyModeToPersona,applyHandoffIdentities,beginHighWork,captureTranscriptCursor,cleanAssistantText,cleanGenericOutput,cleanUserText,clearCheckpointIndexes,clearExtOutputSizeCache,clearItemsStateCache,clearPagingBrain,completedReply,externalOutputMetaOf,finishTurnDuration,forkReplyPosition,forkStepIndex,getCachedTranscriptSteps,getCheckpointIndex,getTranscriptRawCheckpoints,hasCachedItems,hasCachedTranscript,hydrateExternalSizesAsync,hydrateExternalSizesSync,insertTurnDuration,isCompactCommand,isObservedWake,isSilentFinishTailNoise,itemWeight,itemsStateCacheStats,lookupCachedItem,makeWorkCtrl,mapElicitationAnswer,mapElicitationRequest,mapPermissionToolCall,mapToolCall,mapToolInput,mapToolName,markImmutableSteps,modelWork,nativeWorking,normalizePriority,personaModeToAgy,pinPagingBrain,promoteWorkCtrl,protectActiveTranscript,protectBrainDir,readCheckpointSliceAsync,readTranscript,readTranscriptAsync,readTranscriptDeltaAsync,readTranscriptDeltaSync,readTranscriptSteps,releaseColdTranscriptCaches,rememberObservedWake,saveCheckpointIndex,setSampledVerifyMinBytes,silentFinishDisposition,captureStepIds,STEP_IDENTITY,copyStepSymbols,handoffReceiptKey,rememberHandoffIdentities,stepIdentity,stepWeight,stepsMaxSeq,stepsPrefixMatchesIds,stepsToItems,stepsToItemsAsync,stepsWeightRange,toAgyId,toPersonaId,touchTranscriptRevision,transcriptState,transcriptStateEvidence,transcriptStateFromEvidence,transcriptStatus,transcriptVersion,verifiedTranscriptVersion,workspacePathOf};

const streamTimeout=s=>s?.type==="ERROR_MESSAGE"&&/\bstream idle timeout \(10m0s\)/i.test(s.error||s.content);export const stalledContextError={turn_error_kind:"user",turn_error_code:"context_stalled"};export function repeatedStreamTimeout(steps,after=-1,i=steps.length-1){const l=steps[i],x=l?.step_index??i;if(x<=after||!streamTimeout(l))return!1;for(;--i>=0;){const s=steps[i];if(s.type==="ERROR_MESSAGE")return streamTimeout(s)&&(s.step_index??i)<x;if(completedReply(s)||s.type==="CHECKPOINT")break}return!1}

const AGY_DONE_STATUSES=new Set(["DONE","FINISHED","CORTEX_STEP_STATUS_DONE","CORTEX_STEP_STATUS_FINISHED"]),AGY_CANCEL=new Set(["CANCELLED","CANCELED","CORTEX_STEP_STATUS_CANCELLED","CORTEX_STEP_STATUS_CANCELED"]),AGY_FAILED_STATUSES=new Set(["ERROR","CORTEX_STEP_STATUS_ERROR",...AGY_CANCEL]),normSt=s=>String(s??"").trim().toUpperCase();function agyStatus(s){return normSt(s?.status)}function isDoneAgyStatus(s){return AGY_DONE_STATUSES.has(normSt(s))}function isCancAgy(s){return AGY_CANCEL.has(normSt(s))}function isFailedAgyStatus(s){return AGY_FAILED_STATUSES.has(normSt(s))}
function isPlannerErrorStep(s){if(!s||s.type!=="PLANNER_RESPONSE")return!1;const st=agyStatus(s);return st==="ERROR"||st==="CORTEX_STEP_STATUS_ERROR"||(typeof s.error=="string"?s.error!=="":s.error!=null&&s.error!=="")}
function plannerFailure(s){if(!isPlannerErrorStep(s))return null;if(isCancAgy(s.status))return{kind:"cancelled"};const t=s.error||s.content||"Error";return isInterruptedErrorText(typeof t=="string"?t:String(t))?{kind:"interrupted"}:{kind:"error",text:String(t)}}
function plannerTurnError(s,t,w,steps,i){return{turn_error:String(t),...isInlineMediaBudgetError(t)?{turn_error_kind:"user",turn_error_code:"media_budget_exceeded"}:{},...s.turn_error,...repeatedStreamTimeout(steps,-1,i)?stalledContextError:{},turn_error_after_work:w}}
const SILENT_FINISH_TOOL="mcp__persona__supervision_finish";
function isSilentFinishTailNoise(text){const t=String(text??"").trim();if(!t||isInterruptedErrorText(t))return!0;const low=t.toLowerCase().replace(/^api error:\s*/,"").trim();return low.includes("response encountered a generation error")||low==="no response returned. please try again."||low==="no response returned."}
function silentFinishDisposition(toolName,rawArgs,output,isError){if(isError)return"";if(mapToolCall(toolName,rawArgs).toolName!==SILENT_FINISH_TOOL)return"";const body=cleanGenericOutput(typeof output=="string"?output:"").trim();if(!body.startsWith("{"))return"";try{const r=JSON.parse(body);if(r?.visibility==="user")return"user";if(r?.visibility==="silent"&&r.noop!==!0&&r.downgraded!==!0)return"silent"}catch{}return""}
function createSilentFinishTracker(){let silent=!1,promoted=!1,pending=[];const clearPending=()=>{pending.length=0},reset=()=>{silent=!1,promoted=!1,clearPending()};return{observeStep(step,stepIndex){if(!step||typeof step!="object")return;if(step.type==="USER_INPUT"){const explicit=!step.source||step.source==="USER_EXPLICIT";if(explicit&&!step.steered)reset();return}if(step.type==="PLANNER_RESPONSE"){clearPending();if(plannerFailure(step))return;const calls=Array.isArray(step.tool_calls)?step.tool_calls:[];if(!calls.length)return;silent=!1;for(let k=0;k<calls.length;k++){const call=calls[k];if(!call||typeof call!="object")continue;pending.push({name:call.name,args:call.args,expectIdx:stepIndex>=0?stepIndex+1+k:-1,liveId:typeof call[LIVE_TOOL_USE_ID]=="string"?call[LIVE_TOOL_USE_ID]:""})}return}if(step.type==="GENERIC"){if(!pending.length)return;const lid=typeof step[LIVE_TOOL_USE_ID]=="string"?step[LIVE_TOOL_USE_ID]:"";let match=0;if(lid){const idx=pending.findIndex(p=>p.liveId===lid);if(idx>=0)match=idx}else if(stepIndex>=0){const idx=pending.findIndex(p=>p.expectIdx===stepIndex);if(idx>=0)match=idx}const [call]=pending.splice(match,1),isErr=!!step.error||agyStatus(step)==="ERROR"||agyStatus(step)==="CORTEX_STEP_STATUS_ERROR",disp=silentFinishDisposition(call.name,call.args,step.content,isErr);if(disp==="user")promoted=!0,silent=!1;else if(disp==="silent"&&!promoted)silent=!0;return}if(step.type==="ERROR_MESSAGE")clearPending()},suppress(kind,text){return silent&&!promoted&&(kind==="cancelled"||kind==="interrupted"||isSilentFinishTailNoise(text))},snapshot:()=>({silent,promoted,pending:pending.slice()}),restore(snap){if(!snap||typeof snap!="object"){reset();return}silent=snap.silent===!0,promoted=snap.promoted===!0,pending=Array.isArray(snap.pending)?snap.pending.slice():[]}}}
