import { commandInput, hasLiveWaits, publicSessionResult, withoutInputFields } from './command-input.js'
import{defaultListenPathMatches,wirePackageName}from"./compat.js";import{randomUUID}from"node:crypto";import{existsSync,statSync,readFileSync}from"node:fs";import{createServer}from"node:http";import{createConnection}from"node:net";import"node:os";import{join}from"node:path";import{envValue,socketDir}from"./identity.js";import{upgrade}from"./listen.js";import{Peer,RpcError}from"./wire.js";import{historyPage,historyParams,historyResult}from"./history.js";const PROTOCOL=1,PHONE_DRIVEN_FOR=360*60*1e3,RESUME_WAIT=120*1e3,APPEND_WINDOW=80,STREAM_EVERY=120,RETRY_PRESENT=1e3,TOUCHED=50,SEND_TTL=10*60*1e3,RETRY_MAX=3e4,NEW_NODE_EVERY=5e3,NEW_NODE_MAX=10*6e4,CONFLICT_RETRY=3e4,DEFAULT_LISTEN_PATH="/persona/runtime";function defaultSocketPath() {
  const override = envValue('PERSONA_RUNTIME_SOCKET')
  if (override) return override
  if (process.platform === 'win32') {
    try {
      const name = readFileSync(join(socketDir(), 'runtime.pipe'), 'utf8')
      if (/^\\\\\.\\pipe\\persona-runtime-[0-9a-f]{16,64}$/.test(name) && !/[\r\n]/.test(name)) return name
    } catch {}
  }
  return join(socketDir(), 'runtime.sock')
}
function createRuntime(driver,options){if(options?.package&&(options={...options,package:{...options.package,name:wirePackageName(options.package.name)}}),!options?.runtime)throw new Error("createRuntime: options.runtime (the runtime id) is required");const listen=options.listen?options.listen===!0?{}:options.listen:void 0,token=options.token??listen?.token;if(listen&&!token)throw new Error("createRuntime: a listening runtime needs a token (options.listen.token)");if(options.remoteAgent===!0&&options.assistantEnvironment===!0)throw new Error("createRuntime: remoteAgent and assistantEnvironment cannot be combined (a remote agent has no local environment)");if(options.remoteAgent===!0&&listen)throw new Error("createRuntime: a listening runtime cannot be a remote agent (daemons never get remote_agent)");const dialing=!listen;let socketPath=options.socketPath??defaultSocketPath();const answerFirst=options.answerFirst??"auto",pushDelay=options.pushDelayMs??300,baseRetry=options.retryMs??1e3,resumeWait=options.resumeWaitMs??RESUME_WAIT,log=options.log??(()=>{}),connect=options.connect??(path=>createConnection(path)),instance=typeof options.instance=="string"&&options.instance!==""?options.instance:randomUUID();let warnedConflict=!1,launchers=Array.isArray(options.launchers)?options.launchers:void 0,workspaces,pools;const keepsWorkspaces=typeof driver.createWorkspace=="function"&&typeof driver.prepareWorkspace=="function";let peer,stopped=!1,run=0,retryTimer,retryMs=baseRetry,refreshTimer,server,pushTimer,pushDue=1/0,pushing,pushAgain=!1,lastSessionsLine;const listed=new Set;let unlisted;const watched=new Map,streams=new Map,pending=new Map,cancellations=new Map,phoneDriven=new Map,sends=new Map,MAX_KEPT=512,drivenBy=id=>{for(phoneDriven.delete(id),phoneDriven.set(id,Date.now());phoneDriven.size>200;)phoneDriven.delete(phoneDriven.keys().next().value)};let hubConnected=!0,hubBacks=0,nodeFeatures=[],readonlySandbox,keptSessions=new Set;const setKept=list=>{const next=new Set;if(Array.isArray(list))for(const x of list)if(typeof x=="string"&&x&&(next.add(x),next.size>=MAX_KEPT))break;const changed=next.size!==keptSessions.size||[...next].some(x=>!keptSessions.has(x));return keptSessions=next,changed};
// What a session.modes reply may say of a queued model change (docs/protocol/protocol.md "Queuing a model change").
const MODES_QUEUE_REPLY = ["queued", "cancelled", "applied"]
// Bindings survive a transport reconnect. The local node verifies its issued value
// before dispatching input. Only the waits advertised on this connection are reachable.
const OMITTED_BINDING_TTL = 24 * 60 * 60 * 1000
const inputBindings = new Map()
let advertisedInputs = new Set()
let bindingRevision = 0
let readyPeer, inputPeer
function supportsInput(p) {
  return p === peer && p === readyPeer && p === inputPeer && !p.closed && typeof driver.input === 'function'
}
const assistantPids = new Map()
const assistantWriteSandboxed = new Map()
const assistantWriteProfiles = new Map()
function cleanHostPids(pids) {
  if (!Array.isArray(pids)) return []
  const out = []
  for (const pid of pids) {
    if (!Number.isSafeInteger(pid) || pid <= 1 || pid === process.pid || out.includes(pid)) continue
    out.push(pid)
    if (out.length >= 16) break
  }
  return out
}
function samePids(a, b) {
  return a.length === b.length && a.every((v, i) => v === b[i])
}
let currentHostPids = cleanHostPids(options.hostPids)
let hostPidsSet = Array.isArray(options.hostPids)
let currentDataDir = ""
let dataDirGen = 0
let dataDirUnpublished = false
const sendsFor = dir => {
  let b = sends.get(dir)
  if (!b) {
    b = new Map()
    sends.set(dir, b)
    if (sends.size > 16) {
      for (const [k, v] of sends) {
        if (k !== dir && ![...v.values()].some(e => !e.done)) {
          sends.delete(k)
          if (sends.size <= 16) break
        }
      }
    }
  } else {
    sends.delete(dir)
    sends.set(dir, b)
  }
  return b
}
const liveSent = new Set()
const requires=Array.isArray(options.requires)?options.requires:[];let warnedRequires=!1;function awaitNewNode(){const mine=run,id=()=>{try{const st=statSync(socketPath);return`${st.ino}:${st.mtimeMs}`}catch{return""}},was=id(),since=Date.now(),look=()=>{if(!(stopped||run!==mine)){if(id()!==was||Date.now()-since>=NEW_NODE_MAX)return open();retryTimer=setTimeout(look,NEW_NODE_EVERY),retryTimer.unref?.()}};clearTimeout(retryTimer),retryTimer=setTimeout(look,NEW_NODE_EVERY),retryTimer.unref?.()}function scheduleConnect(delay){stopped||(clearTimeout(retryTimer),retryTimer=setTimeout(open,delay),retryTimer.unref?.())}function backoff(){if(socketPresent())return retryMs=baseRetry,Math.min(baseRetry,RETRY_PRESENT);const d=retryMs;return retryMs=Math.min(retryMs*2,RETRY_MAX),d}function socketPresent(){try{return existsSync(socketPath)}catch{return!1}}function claimCodex(h){let list;try{list=typeof options.codexClaims=="function"?options.codexClaims():options.codexClaims}catch(err){log(`persona: codexClaims: ${err.message}`)}const text=v=>typeof v=="string"&&v?v:void 0,claims=Array.isArray(list)?list.map(c=>({home:text(c?.home),endpoint:text(c?.endpoint)})).filter(c=>c.home||c.endpoint):[];claims.length>0&&(h.codex_claims=claims)}function hello(){const caps={check_idle:true,start:typeof driver.start=="function",send:typeof driver.send=="function",interrupt:typeof driver.interrupt=="function",queue_edit:typeof driver.editQueue=="function",queue_send_now:typeof driver.sendNow=="function",rename:typeof driver.rename=="function",close:typeof driver.close=="function",assistant:options.assistant===!0&&typeof driver.start=="function"&&typeof driver.send=="function"};if (dialing && typeof driver.input === "function") caps.input = true
  if (dialing && typeof driver.verifySession === "function") caps.verify_session = true
  if (dialing && options.probeOwner === true && caps.verify_session) caps.probe_owner = true
  if (dialing && typeof driver.resolveCall === "function") caps.resolve_call = true
  typeof driver.modes=="function"&&(caps.modes=!0),typeof driver.modes=="function"&&options.modelSwitch===!0&&(caps.model=!0),typeof driver.models=="function"&&(caps.models=!0),typeof driver.check=="function"&&(caps.check=!0),typeof driver.rewind=="function"&&(caps.rewind=!0),typeof driver.fork=="function"&&(caps.fork=!0),typeof driver.seen=="function"&&(caps.seen=!0),typeof driver.archive=="function"&&typeof driver.unarchive=="function"&&(caps.archive=!0),typeof driver.listHistory=="function"&&(caps.history=!0),typeof driver.updateBinary=="function"&&(caps.binary_update=!0),keepsWorkspaces&&(caps.workspaces=!0),options.reversibleClose===!0&&caps.close&&(caps.reversible_close=!0),options.resume===!0&&caps.start&&(caps.resume=!0),options.keepAlways===!0&&(caps.keep_always=!0),options.readonly===!0&&caps.start&&(caps.readonly=!0),options.sameKind===!0&&caps.start&&(caps.same_kind=!0),options.supervisionPolicy===!0&&caps.assistant&&(caps.supervision_policy=!0),options.supervisionPolicyRotates===!0&&caps.supervision_policy&&(caps.supervision_policy_rotates=!0),options.inboxPolicy===!0&&caps.assistant&&(caps.inbox_policy=!0),options.guestIsolation===!0&&caps.assistant&&(caps.guest_isolation=!0),options.assistantEnvironment===!0&&caps.assistant&&(caps.assistant_environment=!0),options.assistantWriteBoundary===!0&&caps.assistant_environment&&(caps.assistant_write_boundary=!0),options.assistantWriteProfiles===!0&&caps.assistant_write_boundary&&(caps.assistant_write_profiles=!0),options.enforceReadonly===!0&&caps.start&&(caps.enforce_readonly=!0),options.remoteAgent===!0&&caps.assistant&&(caps.remote_agent=!0);const h={runtime:options.runtime,name:options.name??options.runtime,version:options.version??"",instance,caps};if (dialing && currentHostPids.length > 0) h.host_pids = [...currentHostPids];for(const [key,value]of [["companion_source",options.companionSource],["companion_hash",options.companionHash],["companion_version",options.companionVersion],["data_dir",currentDataDir||options.dataDir]])if(typeof value==="string")h[key]=value;return options.package?.name&&options.package?.hash&&(h.package={name:options.package.name,hash:options.package.hash}),options.agent&&(h.agent=options.agent),options.launcher&&caps.start&&(h.launcher=options.launcher,options.launcherModel&&(h.launcher_model=options.launcherModel)),Array.isArray(launchers)&&caps.start&&(h.launchers=launchers),claimCodex(h),h}

// Keep one failure window across retries, including endpoint changes after a Windows node restart.
const DIAL_LOG_EVERY = 60_000
let lastDialFailure = -Infinity
function logDialFailure(err) {
  const now = performance.now()
  if (now - lastDialFailure < DIAL_LOG_EVERY) return
  lastDialFailure = now
  const reason = [err?.code, err?.errno].filter(value => value != null).join(', ')
  const hint = process.platform === 'win32'
    ? `; endpoint file: ${join(socketDir(), 'runtime.pipe')}; start the node as this user, or override with --socket / PERSONA_RUNTIME_SOCKET` : ''
  log(`persona: dial ${socketPath} failed: ${reason || err?.message || String(err)}${hint}`)
}

function open() {
  if (stopped) return
  if (process.platform === 'win32' && options.socketPath == null) socketPath = defaultSocketPath()
  let socket
  try {
    socket = connect(socketPath)
  } catch (err) {
    logDialFailure(err)
    scheduleConnect(backoff())
    return
  }
  const state = { adopted: false, run }
  socket.once('error', (err) => {
    if (state.run === run && !state.adopted) logDialFailure(err)
  })
  socket.once('connect', () => {
    state.adopted = true
    adopt(socket, state)
  })
  socket.once('close', () => {
    if (state.run === run && !state.adopted) scheduleConnect(backoff())
  })
}
async function adopt(socket,state={}){if(dialing&&(stopped||state.run!==run)){socket.destroy();return}if(peer){const old=peer;peer=readyPeer=void 0,old.close(new Error("replaced by a newer connection from the node"))}const handshake = Promise.withResolvers()
  async function onRequest(method, params, signal) {
    // The node registers the launcher before its hello reply reaches this socket.
    if (method === 'session.start' && (params?.input_binding || params?.origin === 'inbox' || params?.guest_policy || params?.enforce_readonly === true)) {
      if (signal?.aborted) throw signal.reason ?? new RpcError('request cancelled', 'cancelled')
      if (signal) {
        let onAbort
        const aborted = new Promise((_, reject) => {
          onAbort = () => reject(signal.reason ?? new RpcError('request cancelled', 'cancelled'))
          signal.addEventListener('abort', onAbort, { once: true })
        })
        try { await Promise.race([handshake.promise, aborted]) }
        finally { signal.removeEventListener('abort', onAbort) }
      } else {
        await handshake.promise
      }
      if (signal?.aborted) throw signal.reason ?? new RpcError('request cancelled', 'cancelled')
      if (p !== peer || p.closed) throw new RpcError('connection closed', 'closed')
    }
    return request(p, method, params, signal)
  }
  const p=new Peer(socket,{prefix:"d",onRequest,onEvent:(event,params)=>{event==="runtime.hub"&&peer===p&&setHub(params?.connected!==!1)&&(hubChanged(),flushCancels()),event==="runtime.driven"&&peer===p&&typeof params?.session_id=="string"&&params.session_id&&drivenBy(params.session_id),event==="runtime.keep"&&peer===p&&setKept(params?.sessions)&&schedulePush(0)}});unwatchAll(),listed.clear(),peer=p;
  advertisedInputs.clear()
  inputPeer = undefined
  nodeFeatures = []
  readonlySandbox = void 0
  clearTimeout(pushTimer)
  pushTimer = undefined
  pushDue = Infinity
  pushing = undefined
  pushAgain = false
  lastSessionsLine = undefined
  let sentHostPids = [], sentDataDir = ""
  try {
    if (typeof options.beforeHello === "function") {
      try { await options.beforeHello() } catch {}
      if (peer !== p || p.closed) return
    }
    const localHello = hello()
    sentHostPids = Array.isArray(localHello.host_pids) ? [...localHello.host_pids] : []
    sentDataDir = typeof localHello.data_dir === "string" ? localHello.data_dir : ""
    if (!currentDataDir) currentDataDir = sentDataDir
    const res = await p.call("runtime.hello", localHello, { timeoutMs: 10000 })
    if (peer !== p) return
    if (p.closed) throw new RpcError("connection closed", "closed")
    setHub(res?.hub!==!1),hubConnected&&hubBacks++,nodeFeatures=Array.isArray(res?.features)?res.features.filter(f=>typeof f=="string"):[],readonlySandbox=nodeFeatures.includes("enforce_readonly")&&Array.isArray(res?.readonly_sandbox)?res.readonly_sandbox.filter(s=>typeof s=="string"):void 0;const missing=requires.filter(f=>!nodeFeatures.includes(f));if(missing.length>0){warnedRequires||log(`persona: this personad node lacks ${missing.join(", ")}; update personad (connecting again once it restarts)`),warnedRequires=!0,peer===p&&(peer=void 0),p.close(new Error("node too old")),dialing&&state.run===run&&awaitNewNode();return}
    setKept(res?.keep_sessions)
    if (localHello.caps.input && nodeFeatures.includes("input")) inputPeer = p
    else inputBindings.clear()
    warnedRequires=!1,warnedConflict=!1;const offer=res?.update;typeof options.onHello=="function"&&setImmediate(()=>{try{options.onHello(res)}catch(err){log(`persona: onHello: ${err.message}`)}});typeof options.onUpdate=="function"&&options.package&&offer?.name===options.package.name&&typeof offer.hash=="string"&&offer.hash!==options.package.hash&&setImmediate(()=>{try{options.onUpdate({name:offer.name,hash:offer.hash,version:typeof offer.version=="string"?offer.version:""})}catch(err){log(`persona: onUpdate: ${err.message}`)}})}catch(err){if(peer!==p)return;peer=void 0;if(err instanceof RpcError&&err.code==="runtime_conflict"){warnedConflict||log(`persona: ${err.message}; give this one another runtime id (trying again every ${CONFLICT_RETRY/1e3}s)`),warnedConflict=!0,p.close(err),dialing&&state.run===run&&scheduleConnect(CONFLICT_RETRY);return}log(`persona: hello failed: ${err.message}`),p.close(err),dialing&&state.run===run&&scheduleConnect(backoff());return}finally{handshake.resolve()}
  if (dialing) lastDialFailure = -Infinity
  readyPeer=p,retryMs=baseRetry,log("persona: connected to the node"),hostPidsSet&&!samePids(sentHostPids,currentHostPids)&&reportHostPids(),currentDataDir&&currentDataDir!==sentDataDir&&p.notify("runtime.data_dir",{data_dir:currentDataDir}),workspaces&&keepsWorkspaces&&p.notify("runtime.workspaces",{workspaces}),pools&&nodeFeatures.includes("runtime_pools")&&p.notify("runtime.pools",{pools}),schedulePush(0),hubChanged(),flushCancels();const why=await p.done;if(peer!==p)return;peer=readyPeer=inputPeer=void 0;log(`persona: node connection closed${why?.message?`: ${why.message}`:""}`),dialing&&state.run===run&&scheduleConnect(baseRetry)}function accept(req,socket,head){if(!listen)throw new Error("accept: this runtime dials runtime.sock (no options.listen)");if(stopped)return socket.destroy(),!1;let expected;try{expected=typeof token=="function"?token():token}catch{expected=void 0}const conn=upgrade(req,socket,head,{token:expected});return conn?(adopt(conn),!0):(log("persona: refused a connection (wrong token, or not the runtime protocol)"),!1)}function serve(){const path=listen.path??DEFAULT_LISTEN_PATH;return server=createServer((req,res)=>{res.writeHead(404,{"content-type":"text/plain"}),res.end("Not Found")}),server.on("upgrade",(req,socket,head)=>{let pathname="";try{pathname=new URL(req.url??"/","http://localhost").pathname}catch{}if(!defaultListenPathMatches(pathname,path,DEFAULT_LISTEN_PATH)){socket.end(`HTTP/1.1 404 Not Found\r
Connection: close\r
Content-Length: 0\r
\r
`);return}accept(req,socket,head)}),new Promise((resolve,reject)=>{server.once("error",reject),server.listen(listen.port??0,listen.host??"127.0.0.1",()=>{server.off("error",reject),server.on("error",err=>log(`persona: endpoint: ${err.message}`)),resolve(server.address())})})}function schedulePush(delay=pushDelay){if(!peer)return;const due=Date.now()+delay;if(pushTimer&&pushDue<=due)return;clearTimeout(pushTimer),pushDue=due,pushTimer=setTimeout(()=>{pushTimer=void 0,pushDue=1/0,pushSessions()},delay),pushTimer.unref?.()}async function listNow() {
  const destination = peer
  clearTimeout(pushTimer)
  pushTimer = undefined
  pushDue = Infinity
  lastSessionsLine = undefined
  while (peer === destination && pushing) await pushing
  if (peer === destination) {
    lastSessionsLine = undefined
    await pushSessions()
  }
}

function pushSessions() {
  if (!peer) return Promise.resolve()
  if (pushing) {
    pushAgain = true
    return pushing
  }
  const pendingPush = push(peer).finally(() => {
    if (pushing !== pendingPush) return
    pushing = undefined
    if (pushAgain) {
      pushAgain = false
      schedulePush()
    }
  })
  pushing = pendingPush
  return pendingPush
}

async function push(destination) {
  try {
    const revision = bindingRevision
    const includeInputs = supportsInput(destination)
    const rows = await driver.listSessions()
    const publishedDataDirGen = dataDirGen
    if (peer !== destination) return
    if (typeof driver.unlistedTranscripts === 'function') {
      try {
        const named = await driver.unlistedTranscripts()
        if (peer !== destination) return
        if (Array.isArray(named)) unlisted = named.filter(id => typeof id === 'string' && id)
      } catch (err) {
        log(`persona: unlisted transcripts: ${err.message}`)
      }
    }
    if (peer !== destination) return
    if (revision !== bindingRevision) return schedulePush(0)
    const list = []
    const reported = new Set()
    for (const row of rows ?? []) {
      if (!row?.session_id) continue
      let session = withoutInputFields(row)
      if (row.deleted || row.status === 'deleted') inputBindings.delete(row.session_id)
      const binding = inputBindings.get(row.session_id)
      if (binding && includeInputs && supportsInput(destination) && hasLiveWaits(row)) {
        session = { ...session, waiting_inputs: row.waiting_inputs, input_binding: binding.value }
        reported.add(row.session_id)
      }
      list.push((pending.get(row.session_id) ?? 0) > 0 ? { ...session, status: 'blocked' } : session)
    }
    const payload = unlisted ? { sessions: list, unlisted_transcripts: unlisted } : { sessions: list }
    const line = JSON.stringify({ event: 'runtime.sessions', params: payload }) + '\n'
    listed.clear()
    for (const session of list) listed.add(session.session_id)
    const same = line === lastSessionsLine
    if (!destination.closed && (same || destination.writeLine(line))) {
      if (!same) lastSessionsLine = line
      if (dataDirGen === publishedDataDirGen && !driver.isProfileUnpublished?.()) dataDirUnpublished = false
      advertisedInputs = reported
      // Some drivers retire sessions by omission alone. Allow temporary gaps in their inventory.
      const now = Date.now()
      for (const [id, binding] of inputBindings) {
        if (listed.has(id)) binding.missingSince = undefined
        else if (binding.missingSince === undefined) binding.missingSince = now
        else if (now - binding.missingSince >= OMITTED_BINDING_TTL) inputBindings.delete(id)
      }
    }
    reportAssistantPids()
  } catch (err) {
    log(`persona: list sessions: ${err.message}`)
  }
}
async function cursorOf(sessionId,ctx){const at=typeof driver.cursor=="function"?await driver.cursor(sessionId,ctx):await driver.items({session_id:sessionId,turns:1},ctx);return typeof at=="number"?{seq:at}:{seq:at?.to_seq??0,history:at?.history}}
const STREAM_END = Symbol("stream end")
async function watch(params, signal) {
  const id = params.session_id
  const since = typeof params.since_seq === "number" ? params.since_seq : 0
  const prev = watched.get(id)
  const readCtx = { signal, priority: "high" }
  prev?.batch&&flush(id,prev);if(params.transcript===!0)return prev?.held.includes(STREAM_END)&&sendStreamEnd(id),watched.set(id,{last:0,catchingUp:!1,held:[],transcript:!0}),watchChanged(id,!0,{transcript:!0}),{ok:!0};const w={last:since,history:params.history||prev?.history,catchingUp:!0,held:prev?.held??[],pendingStream:prev?.pendingStream};watched.set(id,w),watchChanged(id,!0,{transcript:!1});try{if(since>0){let after=since;for(let i=0;i<8;i++){const page=await driver.items({session_id:id,after_seq:after},readCtx);if(watched.get(id)!==w)return{ok:!0};const historyChanged=!!page.history&&w.history!==void 0&&page.history!==w.history;if((page.items?.length??0)>0||page.to_seq!==w.last||historyChanged||page.from_seq===0){const moreAfter=i===7&&page.more_after===!0,batchMore=page.more_after===!0;peer?.notify("session.items",{session_id:id,items:page.items??[],history:page.history,from_seq:page.from_seq??after,to_seq:page.to_seq,...page.committed_to_seq!==void 0?{committed_to_seq:page.committed_to_seq}:{},...batchMore?{batch_more:!0}:{},...moreAfter?{more_after:!0}:{}}),w.last=page.to_seq}if(page.history!==void 0&&(w.history=page.history),!page.more_after)break;after=page.to_seq}}else{const at=await cursorOf(id,readCtx),first=w.held.find(e=>e!==STREAM_END);w.last=at.seq,first&&(w.last=Math.min(w.last,first.fromSeq??Math.max(0,(first.items[0]?.seq??first.toSeq)-1))),w.history=at.history}}catch(err){log(`persona: catch up ${id}: ${err.message}`)}finally{if(watched.get(id)===w){w.catchingUp=!1;const held=w.held;w.held=[];for(const e of held)e===STREAM_END?sendStreamEnd(id,w):queue(id,w,e);w.pendingStream&&sendStream(id,w.pendingStream),w.pendingStream=void 0}}return{ok:!0}}
function unwatch(params){const id=params.session_id,w=watched.get(id);return w&&(clearTimeout(w.timer),w.held.includes(STREAM_END)&&sendStreamEnd(id)),watched.delete(id),liveSent.delete(id),w&&watchChanged(id,!1),{ok:!0}}
function unwatchAll(){for(const[id,w]of watched)clearTimeout(w.timer),watchChanged(id,!1);watched.clear(),liveSent.clear()}function watchChanged(id,watching,o){if(typeof driver.watchChanged=="function")try{driver.watchChanged(id,watching,o)}catch(err){log(`persona: watchChanged ${id}: ${err.message}`)}}function append(sessionId,{items,fromSeq,toSeq,history,update=!1,reset=!1}={}){if(typeof toSeq!="number")throw new Error("append needs toSeq");const w=watched.get(sessionId);if(!w){listed.has(sessionId)&&schedulePush(2e3);return!1}if(w.transcript||!peer||peer.closed)return!1;const a={items:Array.isArray(items)?items:[],fromSeq:typeof fromSeq=="number"?fromSeq:void 0,toSeq,history,update:update===!0,reset:reset===!0};if(w.catchingUp)return w.held.push(a),!0;return queue(sessionId,w,a)}function mergeBatchItems(dst,src){for(const it of src){const idx=it?.id!==void 0?dst.findIndex(old=>old?.id===it.id):-1;idx>=0?dst[idx]=it:dst.push(it)}}function rewrites(w,a){const current=w.batch?w.batch.history:w.history;return a.history!==void 0&&current!==void 0&&a.history!==current}function queue(id,w,a){const rewritten=a.fromSeq===0||a.reset||rewrites(w,a),inPlace=!rewritten&&a.update&&a.items.length>0;if(!rewritten&&!inPlace&&a.toSeq<=w.last&&w.batch===void 0)return!1;const batch=w.batch;return batch&&!rewritten&&(a.fromSeq===void 0||a.fromSeq===batch.toSeq)&&a.history===batch.history?(mergeBatchItems(batch.items,a.items),batch.toSeq=Math.max(batch.toSeq,a.toSeq),batch.update||=a.update):(batch&&flush(id,w),w.batch={items:[...a.items],fromSeq:a.fromSeq??(rewritten?void 0:w.last),toSeq:rewritten?a.toSeq:Math.max(a.toSeq,w.last),history:a.history,rewritten,update:a.update}),a.items.some(i=>i.wake===!0)?flush(id,w):w.timer||(w.timer=setTimeout(()=>flush(id,w),APPEND_WINDOW),w.timer.unref?.()),!0}
function flush(id,w){clearTimeout(w.timer),w.timer=void 0;const b=w.batch;if(w.batch=void 0,!b||watched.get(id)!==w||!peer)return;const msg={session_id:id,items:b.items,to_seq:b.toSeq};b.fromSeq!==void 0&&(msg.from_seq=b.fromSeq),b.history!==void 0&&(msg.history=b.history),b.update&&(msg.update=!0),peer.notify("session.items",msg),w.last=b.rewritten?b.toSeq:Math.max(w.last,b.toSeq),b.history!==void 0&&(w.history=b.history)}function sendStream(id,s){const w=watched.get(id);if(!w||streams.get(id)!==s||!peer)return;if(w.catchingUp){w.pendingStream=s;return}w.batch&&flush(id,w),s.sentAt=Date.now(),peer.notify("session.delta",{session_id:id,text:s.text})}function stream(sessionId,text){if(!watched.has(sessionId)||!peer)return;let s=streams.get(sessionId);if(s||(s={text:"",timer:void 0,sentAt:0},streams.set(sessionId,s)),s.text=text,s.timer)return;const wait=Math.max(0,s.sentAt+STREAM_EVERY-Date.now());s.timer=setTimeout(()=>{s.timer=void 0,sendStream(sessionId,s)},wait),s.timer.unref?.()}
function sendStreamEnd(id,w){w?.batch&&flush(id,w),peer?.notify("session.delta",{session_id:id,text:""})}function streamEnd(id){const s=streams.get(id),w=watched.get(id);if(s&&clearTimeout(s.timer),streams.delete(id),w&&(w.pendingStream=void 0,w.catchingUp&&w.held.length>0)){w.held.push(STREAM_END);return}(s||w)&&sendStreamEnd(id,w)}
function compactionSettled(sessionId,error){return typeof sessionId=="string"&&sessionId?!!peer?.notify("session.compaction.settled",error?{session_id:sessionId,error:String(error)}:{session_id:sessionId}):!1}function modeSet(sessionId,from,to,actor){return typeof sessionId=="string"&&sessionId&&typeof to=="string"&&to?!!peer?.notify("session.mode_set",{session_id:sessionId,...from?{from}:{},to,...actor?{actor}:{}}):!1}
function live(sessionId,state){if(typeof sessionId!="string"||!sessionId||!peer||peer.closed||!hubConnected||!nodeFeatures.includes("session_live"))return!1;if(state==null)return liveSent.delete(sessionId)?peer.notify("session.live",{session_id:sessionId,live:null}):!1;return watched.has(sessionId)?(liveSent.add(sessionId),peer.notify("session.live",{session_id:sessionId,live:state})):!1}
function reportAssistantPids(){if(!supportsAssistantPids()||!peer||peer!==readyPeer||!nodeFeatures.includes("assistant_pids"))return!1;const msg={pids:Object.fromEntries(assistantPids)};if(options.assistantWriteBoundary===!0)msg.write_sandboxed=Object.fromEntries(assistantWriteSandboxed),msg.write_profiles=Object.fromEntries(assistantWriteProfiles);return peer.notify("runtime.assistant_pids",msg)}function supportsAssistantPids(){return options.assistant===!0&&typeof driver.start=="function"&&typeof driver.send=="function"}function assistantPid(sessionId,pid,opts){if(!supportsAssistantPids())return!1;if(typeof sessionId!="string"||!sessionId||!Number.isSafeInteger(pid)||pid<0)throw new TypeError("assistantPid needs a session id and a nonnegative integer PID");return pid?(assistantPids.set(sessionId,pid),opts?.writeSandboxed===!0?(assistantWriteSandboxed.set(sessionId,!0),typeof opts?.writeProfile=="string"&&opts.writeProfile?assistantWriteProfiles.set(sessionId,opts.writeProfile):assistantWriteProfiles.delete(sessionId)):(assistantWriteSandboxed.delete(sessionId),assistantWriteProfiles.delete(sessionId))):(assistantPids.delete(sessionId),assistantWriteSandboxed.delete(sessionId),assistantWriteProfiles.delete(sessionId)),reportAssistantPids()}function reportHostPids(){return dialing&&peer&&peer===readyPeer&&!peer.closed?peer.notify("runtime.host_pids",{pids:[...currentHostPids]}):!1}function hostPids(pids){const next=cleanHostPids(pids);return hostPidsSet&&samePids(currentHostPids,next)?!1:(currentHostPids=next,hostPidsSet=!0,reportHostPids())}function usage(report){const{session_id,ts,model,request_id,input=0,output=0,cache_read=0,cache_write=0,reasoning=0}=report??{};if(typeof session_id!="string"||!session_id||typeof model!="string"||!model||Buffer.byteLength(model)>256||typeof ts!="string"||!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(ts)||!Number.isFinite(Date.parse(ts))||request_id!==void 0&&(typeof request_id!="string"||Buffer.byteLength(request_id)>512))throw new TypeError("usage needs session_id, model and an RFC3339 ts");const counts=[input,output,cache_read,cache_write];if(!counts.every(v=>Number.isSafeInteger(v)&&v>=0)||!Number.isSafeInteger(counts.reduce((a,b)=>a+b,0))||!Number.isSafeInteger(reasoning)||reasoning<0||reasoning>output)throw new TypeError("usage needs nonnegative safe integer counts; reasoning is part of output");return!peer||!hubConnected||!nodeFeatures.includes("usage")?!1:peer.notify("usage.report",{session_id,ts,model,...request_id===void 0?{}:{request_id},input,output,cache_read,cache_write,reasoning})}function usageWindows(report){const{provider,name,plan,account_label:accountLabel,account_key:accountKey,sampled_at:sampledAt,windows}=report??{},timestamp=v=>typeof v=="string"&&/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(v)&&Number.isFinite(Date.parse(v)),text=(v,max)=>typeof v=="string"&&v.length>0&&Buffer.byteLength(v)<=max;if(!text(provider,64)||!text(name,128)||!timestamp(sampledAt)||!Array.isArray(windows)||windows.length>32||plan!==void 0&&(typeof plan!="string"||Buffer.byteLength(plan)>128)||accountLabel!==void 0&&!text(accountLabel,128)||accountKey!==void 0&&!text(accountKey,128))throw new TypeError("usageWindows needs provider, name, sampled_at and at most 32 windows");const normalized=windows.map(w=>{const{label,window_minutes:minutes,used_percent:used,resets_at:resetsAt,model}=w??{};if(!text(label,32)||!Number.isSafeInteger(minutes)||minutes<=0||typeof used!="number"||!Number.isFinite(used)||used<0||used>100||resetsAt!==void 0&&!timestamp(resetsAt)||model!==void 0&&(typeof model!="string"||Buffer.byteLength(model)>256))throw new TypeError("usageWindows needs a positive window length, a 0..100 percentage and RFC3339 times");return{label,window_minutes:minutes,used_percent:used,...resetsAt===void 0?{}:{resets_at:resetsAt},...model?{model}:{}}});return!peer||!nodeFeatures.includes("usage_windows")?!1:peer.notify("usage.windows",{provider,name,...plan?{plan}:{},...accountLabel?{account_label:accountLabel}:{},...accountKey?{account_key:accountKey}:{},sampled_at:sampledAt,windows:normalized})}
function setHub(connected){return connected===hubConnected?!1:(hubConnected=connected,connected&&(hubBacks++,lastSessionsLine=void 0),log(`persona: the node's hub ${connected?"is back":"is gone"}`),!0)}function hubChanged(){if(hubConnected)reportAssistantPids();if(typeof options.onHub=="function")try{options.onHub(peer!==void 0&&hubConnected)}catch(err){log(`persona: onHub: ${err.message}`)}}function phoneFirst(sessionId){if(!peer||!hubConnected)return!1;if(answerFirst==="phone")return!0;if(answerFirst==="local")return!1;const at=phoneDriven.get(sessionId);return at!==void 0&&Date.now()-at<PHONE_DRIVEN_FOR?!0:listed.has(sessionId)?typeof driver.hasLocalClient=="function"&&driver.hasLocalClient(sessionId)===!1:!1}function waitingOnUser(sessionId){pending.set(sessionId,(pending.get(sessionId)??0)+1),schedulePush(50);let released=!1;return()=>{released||(released=!0,pending.set(sessionId,Math.max(0,(pending.get(sessionId)??1)-1)),schedulePush(50))}}function flushCancels(){if(!peer||!hubConnected)return;for(const id of cancellations.keys()){if(!peer.notify("interaction.cancel",{id}))break;cancellations.delete(id)}}function cancelInteraction(id){if(!id)return;for(cancellations.set(id,!0);cancellations.size>200;)cancellations.delete(cancellations.keys().next().value);flushCancels()}

// An ask that could not reach the node/hub is not the same as a person handing the card back. The marker lets an ACP
// bridge answer with a transport error instead of a cancellation, which agents otherwise report as a user denial.
const ASK_RETRY_CODES = new Set(['node_gone', 'closed'])
const ASK_UNAVAILABLE_CODES = new Set(['runtime_conflict', 'runtime_unavailable', 'unavailable', 'hub_away', 'hub_stopping', 'state_loading'])
function askUnavailable(code) {
  return { dismiss: true, unavailable: true, error_code: code || 'unavailable' }
}
async function ask(interaction,{signal,timeoutSeconds}={}){const sessionId=interaction.session_id;pending.set(sessionId,(pending.get(sessionId)??0)+1),schedulePush(50);try{let lost;const resumable=()=>((!lost||lost.backs!==hubBacks)&&(lost={at:Date.now(),backs:hubBacks}),Date.now()-lost.at<resumeWait);for(;;){if(signal?.aborted)throw signal.reason??new Error("aborted");const p=peer;if(!p){if(resumable()){await sleep(1e3,signal);continue}return askUnavailable("node_gone")}try{listed.has(sessionId)||await listNow();const params={interaction};timeoutSeconds&&(params.timeout_seconds=timeoutSeconds);return await p.call("interaction.create",params,{timeoutMs:0,signal})}catch(err){if(signal?.aborted)throw err;const code=err instanceof RpcError?err.code:"";if(ASK_RETRY_CODES.has(code)&&resumable()){await sleep(1e3,signal);continue}log(`persona: ask the phone: ${err.message}`);if(ASK_RETRY_CODES.has(code)||ASK_UNAVAILABLE_CODES.has(code))return askUnavailable(code);return{dismiss:!0}}}}catch(err){throw signal?.aborted&&cancelInteraction(interaction.id),err}finally{pending.set(sessionId,Math.max(0,(pending.get(sessionId)??1)-1)),schedulePush(50)}}

async function request(source, method, params, signal) {
  if (method === "runtime.check_idle") {
    const rev = bindingRevision
    const rows = await driver.listSessions({ forIdle: true, signal })
    const all = (xs, ok) => xs === undefined || (Array.isArray(xs) && xs.every(ok))
    const ended = w => !w?.running && !w?.agents_running && ['completed', 'failed', 'killed'].includes(w?.status) &&
      all(w.phase_stats, p => p?.running === 0) &&
      all(w.agents, a => !a?.running && ['done', 'failed', 'stopped'].includes(a?.status))
    const empty = xs => xs === undefined || (Array.isArray(xs) && !xs.length)
    const quiet = row => typeof row?.session_id === 'string' && row.session_id.trim() &&
      ['idle', 'done', 'offline', 'interrupted'].includes(row.status) &&
      [undefined, '', 'idle', 'unread', 'offline'].includes(row.state) &&
      !row.starting && !row.pending_interactions && !row.pending_switch &&
      (row.compaction === undefined || ['done', 'failed'].includes(row.compaction?.state)) &&
      !row.background_working && !row.background_waiting && empty(row.background) && empty(row.queued) &&
      all(row.subagents, s => s?.running === false) && all(row.workflows, ended)
    return { idle: !signal?.aborted && source === peer && rev === bindingRevision &&
      Array.isArray(rows) && rows.every(quiet) && ![...pending.values()].some(n => n > 0) &&
      (!driver.checkIdle || driver.checkIdle() === true) }
  }
  if (method === "launchers.orchestrator.check" && typeof driver.checkOrchestrator === "function") {
    return driver.checkOrchestrator(params)
  }
  if (method === "session.check_resume" && typeof driver.checkResume === "function") {
    return driver.checkResume(params, signal)
  }
  if (method === "runtime.profile_drain" && typeof driver.drainProfile === "function") {
    return driver.drainProfile(params)
  }
  let binding
  if (Object.hasOwn(params, 'input_binding')) {
    const { input_binding, ...driverParams } = params
    binding = input_binding
    params = driverParams
  }
  const need=(fn,what)=>{if(typeof fn!="function")throw new RpcError(`unsupported: ${what}`,"unsupported");return fn};switch(method){case"sessions.history":{need(driver.listHistory,"history");const q=historyParams(params);return historyResult(await driver.listHistory({since:params.since,until:params.until||new Date(q.until).toISOString(),cursor:q.cursor,limit:q.limit}))}case"session.items":return driver.items(params,{signal});case"session.image":return need(driver.image,"image")(params,{signal});case"session.item":return need(driver.item,"item")(params,{signal});case"session.watch":return watch(params,signal);case"session.unwatch":return unwatch(params);case "session.input": {
  if (!supportsInput(source)) throw new RpcError("command_input_unreachable", "command_input_unreachable")
  if (typeof params.session_id !== 'string' || !params.session_id) throw new RpcError("prompt_changed", "prompt_changed")
  if (!inputBindings.has(params.session_id) || !advertisedInputs.has(params.session_id)) {
    throw new RpcError("command_input_unreachable", "command_input_unreachable")
  }
  const result = await commandInput(driver, params)
  schedulePush()
  return result
}
case"session.send":case"session.send_unseen":{need(driver.send,"send"),drivenBy(params.session_id);const startDataDir=currentDataDir,startDataDirGen=dataDirGen,sendGuard=typeof driver.captureSendGuard=="function"?driver.captureSendGuard(params.session_id):void 0;if(dataDirUnpublished)throw new RpcError("Desktop profile changed","cancelled");if(typeof driver.syncProfile=="function")try{await driver.syncProfile()}catch{}if(dataDirUnpublished||(startDataDir&&(currentDataDir!==startDataDir||dataDirGen!==startDataDirGen)))throw new RpcError("Desktop profile changed","cancelled");if(sendGuard!==void 0&&typeof driver.sendGuardValid=="function"&&!driver.sendGuardValid(params.session_id,sendGuard))throw new RpcError("Desktop session closed","cancelled");const rawKey=(typeof params.client_msg_id=="string"&&params.client_msg_id?`client:${params.client_msg_id}`:void 0)||(typeof params.once_id=="string"&&params.once_id?`once:${params.once_id}`:void 0),bucket=rawKey?sendsFor(currentDataDir):void 0,replacing=method==="session.send_unseen",cached=rawKey&&bucket.get(rawKey);if(cached){if(replacing&&cached.done&&cached.unknown||!replacing&&cached.done&&Date.now()-cached.at>SEND_TTL)bucket.delete(rawKey);else{if(!cached.done&&cached.params&&params.origin==="inbox"&&cached.params.origin==="inbox"&&params.session_id===cached.params.session_id&&typeof params.origin_token=="string"&&params.origin_token&&typeof cached.params.origin_token=="string"&&cached.params.origin_token){cached.params.origin_token=params.origin_token;if(params.inbox_policy!==void 0)cached.params.inbox_policy=params.inbox_policy}return cached.p}}const p=(async()=>{const r=await driver.send(params,sendGuard);return schedulePush(),{ok:!0,...(r?.queued===!0?{queued:!0,...(r.queued_durable===!0?{queued_durable:!0}:{})}:{}),...(r?.context_reset===!0?{context_reset:!0}:{}),...(r?.timing&&typeof r.timing=="object"?{timing:Object.fromEntries(Object.entries(r.timing).filter(([,v])=>Number.isFinite(v)))}:{})}})();if(rawKey){const entry={p,params:params.origin==="inbox"&&typeof params.origin_token=="string"&&params.origin_token?params:void 0,at:Date.now(),done:!1,unknown:!1};bucket.set(rawKey,entry),p.then(()=>{entry.done=!0,entry.params=void 0},err=>{entry.done=!0,entry.params=void 0,entry.unknown=err?.data?.delivered==="unknown",!entry.unknown&&bucket.get(rawKey)===entry&&bucket.delete(rawKey)});if(bucket.size>500)for(const[k,v]of bucket)if(v.done){bucket.delete(k);if(bucket.size<=500)break}}return p}case"session.queue.edit":{const result=await need(driver.editQueue,"queue_edit")(params);return schedulePush(),result}case"session.queue.send_now":return await need(driver.sendNow,"queue_send_now")(params),schedulePush(),{sent:!0};case"session.interrupt":{const r=await need(driver.interrupt,"interrupt")(params);return{ok:!0,...(r?.settled===!0?{settled:!0}:{}),...(typeof r?.state=="string"&&r.state?{state:r.state}:{})}}case"session.fork":return publicSessionResult(await need(driver.fork,"fork")(params));case"session.rewind":{const result=await need(driver.rewind,"rewind")(params);return schedulePush(),result}case"session.rename":return await need(driver.rename,"rename")(params),schedulePush(),{ok:!0};case"session.seen":return await need(driver.seen,"seen")(params),{ok:!0};case"session.verify":return need(driver.verifySession,"verify_session")(params,{signal});case"session.resolve_call":return need(driver.resolveCall,"resolve_call")(params,{signal});case"session.close":{const id=params.session_id,b=inputBindings.get(id);signal?.throwIfAborted();const r=await need(driver.close,"close")(params,{signal});return inputBindings.get(id)===b&&inputBindings.delete(id)&&bindingRevision++,schedulePush(0),{ok:!0,...(typeof r?.retirement_token=="string"&&r.retirement_token?{retirement_token:r.retirement_token}:{})}}case"session.archive_guarded":return signal?.throwIfAborted(),await need(driver.archiveGuarded,"archive_guarded")(params,{signal}),schedulePush(),{ok:!0};case"session.archive":case"session.unarchive":return typeof driver.archive=="function"&&typeof driver.unarchive=="function"||need(void 0,"archive"),await(method==="session.archive"?driver.archive:driver.unarchive)(params),schedulePush(),{ok:!0};case"launchers.check":return need(driver.check,"check")(params);case"launchers.models":return need(driver.models,"models")(params);case"runtime.binary_update":return need(driver.updateBinary,"binary_update")(params);case"session.modes":{const r=await need(driver.modes,"modes")(params),out={ok:!0};r?.permission_mode&&(out.permission_mode=r.permission_mode);for(const key of MODES_QUEUE_REPLY)r?.[key]===!0&&(out[key]=!0);return schedulePush(),out}case"session.start":{let timeoutMs;if(Object.hasOwn(params,"timeout_ms")){const{timeout_ms,...driverParams}=params;params=driverParams,typeof timeout_ms=="number"&&Number.isFinite(timeout_ms)&&timeout_ms>0&&(timeoutMs=Math.min(2147483647,Math.max(1,Math.floor(timeout_ms))))}const requested=params.session_id,bind=supportsInput(source)&&typeof requested=="string"&&requested&&typeof binding=="string"&&binding.length>0,early=new Set,startAc=new AbortController,onParentAbort=()=>startAc.abort(signal.reason??new RpcError("request cancelled","cancelled"));signal&&(signal.aborted?onParentAbort():signal.addEventListener("abort",onParentAbort,{once:!0}));const deadlineAt=timeoutMs?Date.now()+timeoutMs:0;let timer;timeoutMs&&!startAc.signal.aborted&&(timer=setTimeout(()=>{startAc.abort(new RpcError("session.start timed out","timeout"))},timeoutMs),timer.unref?.());const startCtx={signal:startAc.signal,timeoutMs,deadlineAt,remainingMs:()=>deadlineAt?Math.max(0,deadlineAt-Date.now()):void 0};try{startAc.signal.throwIfAborted();const res=await need(driver.start,"start")(params,id=>{typeof id=="string"&&id&&(early.add(id),drivenBy(id))},startCtx),reply=publicSessionResult(res),id=reply?.session?.session_id;return id&&drivenBy(id),bind&&id===requested&&supportsInput(source)&&(bindingRevision++,inputBindings.set(id,{value:binding,missingSince:void 0}),advertisedInputs.delete(id)),schedulePush(),reply}catch(err){for(const id of early)phoneDriven.delete(id);throw err}finally{clearTimeout(timer),signal?.removeEventListener("abort",onParentAbort)}}case"workspace.prepare":return need(keepsWorkspaces&&driver.prepareWorkspace,"workspaces")(params);case"workspace.create":return need(keepsWorkspaces&&driver.createWorkspace,"workspaces")(params);case"workspace.rename":return need(keepsWorkspaces&&driver.createWorkspace,"workspaces"),need(driver.renameWorkspace,"workspace.rename")(params);case"workspace.archive":return need(keepsWorkspaces&&driver.createWorkspace,"workspaces"),need(driver.archiveWorkspace,"workspace.archive")(params)}throw new RpcError(`unknown method ${method}`,"unsupported")}return{start(){return stopped=!1,options.refreshMs!==0&&(refreshTimer=setInterval(()=>schedulePush(),options.refreshMs??3e4),refreshTimer.unref?.()),dialing?(open(),Promise.resolve(void 0)):typeof listen.port=="number"?serve():Promise.resolve(void 0)},accept,address:()=>server?.address()??void 0,stop(){stopped=!0,run++,assistantPids.clear(),assistantWriteSandboxed.clear(),assistantWriteProfiles.clear(),currentHostPids=cleanHostPids(options.hostPids),hostPidsSet=Array.isArray(options.hostPids),keptSessions.clear(),readonlySandbox=void 0,readyPeer=inputPeer=void 0,lastSessionsLine=void 0,server?.close(),server=void 0,clearTimeout(retryTimer),clearTimeout(pushTimer),pushTimer=void 0,pushDue=1/0,clearInterval(refreshTimer),unwatchAll();for(const s of streams.values())clearTimeout(s.timer);streams.clear(),peer?.close(new Error("runtime stopped")),peer=void 0},sessionsChanged:delayMs=>schedulePush(delayMs),launchersChanged(list){launchers=Array.isArray(list)?list:[],typeof driver.start=="function"&&peer?.notify("runtime.launchers",{launchers})},workspacesChanged(list){workspaces=Array.isArray(list)?list:[],keepsWorkspaces&&peer?.notify("runtime.workspaces",{workspaces})},poolsChanged(list){pools=Array.isArray(list)?list:[],peer&&nodeFeatures.includes("runtime_pools")&&peer.notify("runtime.pools",{pools})},append,stream,streamEnd,live,compactionSettled,modeSet,usage,usageWindows,assistantPid,hostPids,listNow,ask,phoneFirst,waitingOnUser,watching:sessionId=>watched.has(sessionId),touched(id){return[...phoneDriven.keys()].slice(-TOUCHED).includes(id)},kept(id){return keptSessions.has(id)},history:(rows,params,o)=>historyPage(rows,params,o),recent(rows,o={}){const days=o.days??7,max=o.max??80,id=o.id??(r=>r.session_id),at=o.updatedAt??(r=>Date.parse(r.updated_at)||0),pinned=o.pinned??(()=>!1),touched=new Set([...phoneDriven.keys()].slice(-TOUCHED)),since=Date.now()-days*24*60*60*1e3,sorted=[...(Array.isArray(rows)?rows:[])].sort((a,b)=>at(b)-at(a)),kept=[],always=[],rest=[];for(const r of sorted){const rid=id(r);keptSessions.has(rid)?kept.push(r):pinned(r)||touched.has(rid)?always.push(r):at(r)>=since&&rest.push(r)}return[...kept,...always,...rest.slice(0,Math.max(0,max-always.length))].sort((a,b)=>at(b)-at(a))},get connected(){return peer!==void 0},get ready(){return readyPeer!==void 0},nodeHas:feature=>peer!==void 0&&nodeFeatures.includes(feature),get readonlySandbox(){return peer!==void 0?readonlySandbox:void 0},get hubConnected(){return peer!==void 0&&hubConnected},
compactionCheckpoint(sessionId){peer?.notify("session.compaction.checkpoint",{session_id:sessionId})},async tools({assistant=!1,leaderOnly=!1,sessionId,signal}={}){const p=peer;if(!p)return[];sessionId&&!listed.has(sessionId)&&await listNow();const params={...assistant?{assistant:!0}:{},...leaderOnly?{leader_only:!0}:{},...sessionId?{session_id:sessionId}:{}},res=await p.call("mcp.tools",params,{timeoutMs:leaderOnly?2e3:15e3,signal});return Array.isArray(res?.tools)?res.tools.filter(t=>t&&typeof t.name=="string"&&t.name!==""):[]},async callTool(params,{signal}={}){const p=peer;if(!p)return{content:[{type:"text",text:"Persona is not connected on this machine"}],is_error:!0};const sessionId=params.session_id??"";return nodeFeatures.includes("leader_tools")&&sessionId&&!listed.has(sessionId)&&await listNow(),p.call("mcp.call",{name:params.name,args:params.args??{},session_id:sessionId,...params.assistant?{assistant:!0}:{}},{timeoutMs:0,signal})},async a2aMcpToken(sessionId){const p=peer;if(!p||!nodeFeatures.includes("a2a_mcp"))return;const res=await p.call("runtime.a2a_mcp",{session_id:sessionId},{timeoutMs:2e3});return typeof res?.token=="string"?res.token:void 0},async attestOrigin({session_id,origin,origin_token,worker_pid}={},{signal}={}){const p=peer;if(!p||p.closed)throw new RpcError("not connected to the node","closed");if(typeof session_id!="string"||!session_id||typeof origin!="string"||!origin||typeof origin_token!="string"||!origin_token||!Number.isSafeInteger(worker_pid)||worker_pid<=0)throw new TypeError("attestOrigin needs session_id, origin, origin_token and a positive integer worker_pid");const res=await p.call("session.attest_origin",{session_id,origin,origin_token,worker_pid},{timeoutMs:1e4,signal});if(res?.ok!==!0)throw new RpcError("origin attestation was not accepted by the node","origin_attestation_rejected");return res},
async attestGuest({session_id,kind,tools,guest_token,worker_pid}={},{signal}={}){const p=peer;if(!p||p.closed)throw new RpcError("not connected to the node","closed");if(typeof session_id!="string"||!session_id||typeof kind!="string"||!kind||!Array.isArray(tools)||tools.length===0||!tools.every(t=>typeof t=="string"&&t.trim())||typeof guest_token!="string"||!guest_token||!Number.isSafeInteger(worker_pid)||worker_pid<=0)throw new TypeError("attestGuest needs session_id, kind, tools, guest_token and a positive integer worker_pid");const res=await p.call("session.attest_guest",{session_id,kind,tools,guest_token,worker_pid},{timeoutMs:1e4,signal});if(res?.ok!==!0)throw new RpcError("guest attestation was not accepted by the node","guest_attestation_rejected");return res},
busy:()=>[...pending.values()].some(n=>n>0),async fetchPackage(name){name=wirePackageName(name);const p=peer;if(!p)throw new Error("not connected to the node");return p.call("runtime.package",{name},{timeoutMs:6e4})},pushNow(){return lastSessionsLine=void 0,pushSessions()},dataDirChanged(d){return typeof d=="string"&&d?(d!==currentDataDir&&(dataDirGen++,currentDataDir&&(dataDirUnpublished=!0),lastSessionsLine=void 0,listed.clear()),currentDataDir=d,peer&&peer===readyPeer&&!peer.closed?peer.notify("runtime.data_dir",{data_dir:d}):!1):!1}}}function sleep(ms,signal){return new Promise((resolve,reject)=>{const t=setTimeout(resolve,ms);signal?.addEventListener("abort",()=>{clearTimeout(t),reject(signal.reason??new Error("aborted"))},{once:!0})})}export{DEFAULT_LISTEN_PATH,PROTOCOL,createRuntime,defaultSocketPath};
