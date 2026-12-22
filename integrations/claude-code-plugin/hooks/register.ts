import type { EngineInterface, Register } from 'claude-code'
import {
  AUTH_GRACE_MS,
  BASE,
  CAPABILITIES,
  COMPACTION_REPORT_TIMEOUT_MS,
  PERMISSION_BODY_MOST,
  PERMISSION_GRACE_MS,
  PERMISSION_MAX_WAIT_MS,
  PERMISSION_RECONNECT_MS,
  PERMISSION_RETRY_MS,
  PERMISSION_WAIT_MS,
  POLL_WAIT_MS,
  SUBMIT_QUEUE_SETTLE_MS,
  applyStepOverride,
  buildCompactionPayload,
  buildElicitationPayload,
  buildPermissionPayload,
  clearAgentPreTools,
  createClassicHookObservation,
  createPreToolCache,
  finishClassicTurn,
  hasElicitationDecision,
  hasPermissionDecision,
  homeDir,
  isToolCompleted,
  markToolCompleted,
  mergeOverride,
  nextBackoff,
  noteClassicPreToolUse,
  noteTurnStepToolUses,
  readElicitationAnswer,
  readPermissionAnswer,
  readPoll,
  recordPreTool,
  socketPaths,
  takePreTool,
  toolCallKey,
  verdict,
  type ActiveTurn,
  type CompactionTrigger,
  type InterruptRequest,
  type Message,
  type PollAnswer,
  type PreToolCache,
  type SessionOverride,
  type SettingsUpdate,
} from './bridge'

// The plugin README documents the process-bound poll, owner delivery and permission authorization.

type Engine = EngineInterface

type StepEffort = { at_ms: number; level?: string; reset?: boolean }

type PermissionAuth = { sock: string; session: string; authorizedAt: number; elicitation?: true }
type InteractiveRoute = 'permission' | 'elicitation'
type ElicitationHandler = ($: Engine, e: unknown, next: (e: unknown) => Promise<unknown>) => Promise<unknown>
type OnElicitation = (event: 'classic.Elicitation', handler: ElicitationHandler) => {
  catch: (fallback: ElicitationHandler) => void
}

/** Time a main-loop tool call gets to reach classic.PreToolUse before the session counts as passed over. */
const CLASSIC_HOOK_GRACE_MS = 2_000

type ActivePerm = {
  reqId: string
  sock: string
  sessionId: string
  toolUseId: string
  toolName: string
  toolKey: string
  agentId: string
  ambiguous: boolean
  cancelled: boolean
  cancelPromise: Promise<'cancelled'>
  cancel: () => void
}

export const register: Register = on => {
  // One poll loop per load: a reload runs session.start again in a fresh environment, and the old loop goes with
  // its environment. A /clear keeps the loop: each poll names the session open now.
  let loop = 0
  let activeTurn: ActiveTurn | undefined
  let observed: { session: string; effort: StepEffort } | undefined
  let override: SessionOverride | undefined
  let permissionAuth: PermissionAuth | undefined
  let classicHooks = createClassicHookObservation()
  let classicTurn = 0
  let wakePoll: (() => Promise<void>) | undefined
  let compacting = false
  let compactTrigger: CompactionTrigger = 'manual'
  let compactionReport = Promise.resolve()
  const preToolCache = createPreToolCache()
  const activePerms = new Map<string, ActivePerm>()
  let permSeq = 0

  on('turn.start', async ($, e, next) => {
    if (e.agentId === undefined) {
      classicTurn++
      const session = await $.session.id().catch(() => '')
      activeTurn = { session, turnId: e.turnId }
    }
    return next(e)
  })

  on('turn.complete', ($, e, next) => {
    if (e.agentId === undefined && activeTurn?.turnId === e.turnId) {
      activeTurn = undefined
    }
    if (e.agentId === undefined) {
      if (compacting) {
        compacting = false
        compactionReport = queueCompactionReport($, compactionReport, 'end', compactTrigger)
      }
      classicTurn++
      const wasPassedOver = classicHooks.passedOver
      classicHooks = finishClassicTurn(classicHooks)
      if (!wasPassedOver && classicHooks.passedOver) {
        permissionAuth = undefined
        void wakePoll?.()
      }
    }
    try {
      const agentId = e.agentId ?? ''
      clearAgentPreTools(preToolCache, agentId)
      handleTurnDone($, activePerms, e.turnId, agentId)
    } catch {
      // Turn cleanup never blocks turn completion.
    }
    return next(e)
  })

  on('session.compact', async ($, e, next) => {
    if (e.agentId !== undefined) return next(e)
    compacting = true
    compactTrigger = e.trigger
    compactionReport = queueCompactionReport($, compactionReport, 'start', compactTrigger)
    try {
      return await next(e)
    } finally {
      if (compacting) {
        compacting = false
        compactionReport = queueCompactionReport($, compactionReport, 'end', compactTrigger)
      }
    }
  })

  on('turn.step', async function* ($, e, next) {
    let step = e
    const observingTurn = classicTurn
    if (e.agentId === undefined) {
      const session =
        activeTurn?.turnId === e.turnId && activeTurn.session !== ''
          ? activeTurn.session
          : await $.session.id().catch(() => '')
      if (session !== '') activeTurn = { session, turnId: e.turnId }
      if (override !== undefined && session !== '') {
        const sessionModel = override.model !== undefined ? await $.session.model().catch(() => undefined) : undefined
        const applied = applyStepOverride(e, override, session, sessionModel)
        override = applied.nextOverride
        step = applied.step
      }
      const at = await $.clock.now().catch(() => 0)
      const level = override?.effort === 'auto' ? 'auto' : step.effort
      if (at > 0 && session !== '') observed = { session, effort: { at_ms: at, ...(typeof level === 'string' ? { level } : {}) } }
    }
    const output = yield* next(step)
    try {
      if (observingTurn === classicTurn) classicHooks = noteTurnStepToolUses(classicHooks, e.agentId, output)
    } catch {
      // Observation never changes the step.
    }
    return output
  })

  on('classic.PreToolUse', async (_$, e, next) => {
    try {
      const wasPassedOver = classicHooks.passedOver
      classicHooks = noteClassicPreToolUse(classicHooks, e)
      recordPreTool(preToolCache, e)
      if (wasPassedOver) await wakePoll?.()
      return next(e)
    } catch {
      return next(e)
    }
  }).catch((_$, e, next) => next(e))

  on('classic.PostToolUse', ($, e, next) => {
    try {
      handleToolDone($, preToolCache, activePerms, e, 'post_tool_use')
      return next(e)
    } catch {
      return next(e)
    }
  }).catch((_$, e, next) => next(e))

  on('classic.PermissionDenied', ($, e, next) => {
    try {
      handleToolDone($, preToolCache, activePerms, e, 'permission_denied')
      return next(e)
    } catch {
      return next(e)
    }
  }).catch((_$, e, next) => next(e))

  async function bridgeInteractive(io: ReturnType<typeof interactiveIO>, e: unknown, next: () => Promise<unknown>, route: InteractiveRoute): Promise<unknown> {
    const elicitation = route === 'elicitation'
    try {
      const rec = asRecord(e)
      const sessionId = typeof rec?.session_id === 'string' ? rec.session_id : ''
      const auth = permissionAuth
      if (auth === undefined || sessionId === '' || auth.session !== sessionId || (elicitation && !auth.elicitation)) {
        return next()
      }
      const now = await io.now().catch(() => undefined)
      if (now === undefined || now - auth.authorizedAt >= AUTH_GRACE_MS) return next()
      const toolName = typeof rec?.tool_name === 'string' ? rec.tool_name : ''
      if (elicitation ? typeof rec?.mcp_server_name !== 'string' : toolName === '') return next()
      const agentId = typeof rec?.agent_id === 'string' ? rec.agent_id : ''
      const toolKey = toolCallKey(toolName, rec?.tool_input, toolName === 'AskUserQuestion', agentId)
      const matchingActive = elicitation ? [] : [...activePerms.values()].filter(
        p => p.sessionId === sessionId && p.toolKey === toolKey,
      )
      const hasActiveSameKey = matchingActive.length > 0
      const explicitToolUseId = typeof rec?.tool_use_id === 'string' ? rec.tool_use_id : ''
      let toolUseId = elicitation ? '' : explicitToolUseId
      let ambiguous = false
      if (!elicitation && toolUseId === '') {
        const paired = takePreTool(preToolCache, toolName, rec?.tool_input, agentId, hasActiveSameKey)
        toolUseId = paired.id
        ambiguous = paired.ambiguous
        if (ambiguous) {
          for (const prev of matchingActive) {
            if (prev.toolUseId === '') prev.ambiguous = true
          }
        }
      }
      if (isToolCompleted(preToolCache, toolUseId)) {
        return next()
      }
      const reqId = `${elicitation ? 'e' : 'p'}_${now}_${++permSeq}`
      let resolveCancel!: () => void
      const cancelPromise = new Promise<'cancelled'>(resolve => {
        resolveCancel = () => resolve('cancelled')
      })
      const entry: ActivePerm = {
        reqId,
        sock: auth.sock,
        sessionId,
        toolUseId,
        toolName,
        toolKey: elicitation ? '' : toolKey,
        agentId,
        ambiguous,
        cancelled: false,
        cancelPromise,
        cancel() {
          if (!entry.cancelled) {
            entry.cancelled = true
            resolveCancel()
          }
        },
      }
      activePerms.set(reqId, entry)

      // Start core (local command hooks) immediately and give fast local allow/deny hooks a brief grace window.
      let coreDone = false
      let coreResult: unknown = {}
      let coreHasDecision = false
      let resolveCoreDecision!: () => void
      const coreDecisionPromise = new Promise<'core'>(resolve => {
        resolveCoreDecision = () => resolve('core')
      })
      const coreP = Promise.resolve().then(next)
      const coreSettled = coreP.then(
        val => {
          coreDone = true
          coreResult = val
          coreHasDecision = elicitation ? hasElicitationDecision(val) : hasPermissionDecision(val)
          if (coreHasDecision) resolveCoreDecision()
          return 'core_settled' as const
        },
        () => {
          coreDone = true
          coreResult = {}
          coreHasDecision = false
          return 'core_settled' as const
        },
      )

      const passthrough = () => (coreDone ? coreResult : coreP)

      try {
        // If core settles quickly with a decision (e.g. a local allow hook), return it with zero HTTP round trips.
        // If core settles quickly without a decision (the common case with no local hooks), open the card right away.
        await Promise.race([coreSettled, io.sleep(PERMISSION_GRACE_MS), cancelPromise])
        if (entry.cancelled || isToolCompleted(preToolCache, toolUseId)) {
          return passthrough()
        }
        if (coreDone && coreHasDecision) {
          return coreResult
        }

        const payload = elicitation
          ? buildElicitationPayload(sessionId, reqId, rec ?? {}, PERMISSION_WAIT_MS)
          : buildPermissionPayload(sessionId, reqId, toolUseId, rec ?? {}, PERMISSION_WAIT_MS)
        const body = JSON.stringify(payload)
        if (body.length > PERMISSION_BODY_MOST) {
          return passthrough()
        }

        const startedAt = await io.now().catch(() => now)
        let connected = false
        let disconnectStartedAt: number | undefined
        while (!entry.cancelled) {
          const currentNow = await io.now().catch(() => startedAt)
          if (!connected && (permissionAuth?.session !== sessionId ||
            (elicitation && !permissionAuth.elicitation) ||
            currentNow - permissionAuth.authorizedAt >= AUTH_GRACE_MS)) return passthrough()
          if (currentNow - startedAt >= PERMISSION_MAX_WAIT_MS) {
            void io.done(entry.sock, {
              session_id: sessionId,
              req_id: reqId,
              ...(toolUseId !== '' ? { tool_use_id: toolUseId } : {}),
              reason: 'timeout',
            })
            return passthrough()
          }
          const fetchP = io.fetch(entry.sock, route, body).then(answer => ({ kind: 'http' as const, answer }))
          const winner = await Promise.race([fetchP, coreDecisionPromise, cancelPromise])
          if (winner === 'core') {
            void io.done(entry.sock, {
              session_id: sessionId,
              req_id: reqId,
              ...(toolUseId !== '' ? { tool_use_id: toolUseId } : {}),
              reason: 'local_hook',
            })
            return coreResult
          }
          if (winner === 'cancelled' || entry.cancelled) {
            return passthrough()
          }
          const ans = winner.answer
          if (ans.action === 'decide') {
            return elicitation ? ans.decision : { decision: ans.decision }
          }
          if (ans.action === 'passthrough') {
            return passthrough()
          }
          if (ans.action === 'refused') {
            if (permissionAuth?.session === sessionId) permissionAuth = undefined
            return passthrough()
          }
          if (ans.action === 'renew') {
            connected = true
            disconnectStartedAt = undefined
            continue
          }
          const failNow = await io.now().catch(() => currentNow)
          disconnectStartedAt ??= failNow
          if (failNow - disconnectStartedAt >= PERMISSION_RECONNECT_MS) return passthrough()
          const retryWinner = await Promise.race([
            io.sleep(PERMISSION_RETRY_MS).then(() => 'retry' as const),
            coreDecisionPromise,
            cancelPromise,
          ])
          if (retryWinner === 'core') {
            void io.done(entry.sock, {
              session_id: sessionId,
              req_id: reqId,
              ...(toolUseId !== '' ? { tool_use_id: toolUseId } : {}),
              reason: 'local_hook',
            })
            return coreResult
          }
          if (retryWinner === 'cancelled' || entry.cancelled) {
            return passthrough()
          }
        }
        return passthrough()
      } catch {
        return passthrough()
      } finally {
        activePerms.delete(reqId)
      }
    } catch {
      return next()
    }
  }

  on('classic.PermissionRequest', ($, e, next) => {
    return bridgeInteractive(interactiveIO($), e, () => next(e), 'permission') as ReturnType<typeof next>
  }).catch((_$, e, next) => next(e))

  // Claude Code 2.1.334's test dispatcher supports this event, but its module types omit it.
  try {
    (on as unknown as OnElicitation)('classic.Elicitation', ($, e, next) =>
      bridgeInteractive(interactiveIO($), e, () => next(e), 'elicitation'),
    ).catch((_$, e, next) => next(e))
  } catch {
    // This event is absent from older module APIs.
  }

  on('session.start', async ($, e, next) => {
    const started = await next(e)
    observed = undefined
    const mine = ++loop
    void run(
      $,
      () => mine === loop,
      () => activeTurn,
      turnId => {
        if (activeTurn?.turnId === turnId) activeTurn = undefined
      },
      session => observed?.session === session ? observed.effort : undefined,
      () => classicHooks.passedOver,
      wake => {
        wakePoll = wake
      },
      async (session, update) => {
        const sessionModel = update.model !== undefined ? await $.session.model().catch(() => undefined) : undefined
        override = mergeOverride(override, session, update, sessionModel)
      },
      (sock, session, answer, now) => {
        if (classicHooks.passedOver) return
        if (answer.kind === 'messages' && answer.permissions) {
          if (now !== undefined) permissionAuth = { sock, session, authorizedAt: now, elicitation: answer.elicitation }
        } else if (answer.kind !== 'unavailable' || permissionAuth?.session !== session ||
          (now !== undefined && now - permissionAuth.authorizedAt >= AUTH_GRACE_MS)) {
          permissionAuth = undefined
        }
      },
    )
    return started
  })

  on('session.end', async ($, e, next) => {
    // session.end fires for several reasons (Claude Code's SessionEndReason: clear, resume,
    // logout, prompt_input_exit, other). Only the terminal ones mean this generation's poll loop
    // should stop: a one-shot `claude -p` run finishes with reason 'other' (#24253), and logout /
    // prompt_input_exit end the session. For 'clear' (/clear) and 'resume' the same loop must keep
    // polling — /clear does not fire session.start, and the loop re-anchors on the new session id
    // detected inside poll (see the loop comment above); bumping the generation here would kill
    // polling and the permission/question bridge until the plugin is reloaded (ARK P1 on #24299).
    const terminal = e.reason === 'other' || e.reason === 'logout' || e.reason === 'prompt_input_exit'
    const rec = asRecord(e)
    const endedSession = typeof rec?.sessionId === 'string'
      ? rec.sessionId
      : typeof rec?.session_id === 'string'
        ? rec.session_id
        : ''
    try {
      handleSessionEnd($, activePerms, endedSession, terminal)
    } catch {
      // Session cleanup never blocks session end.
    }
    if (terminal || endedSession === '' || permissionAuth?.session === endedSession) {
      permissionAuth = undefined
    }
    if (terminal) {
      // The detached poll loop started in session.start is inside a 25 s held /poll and is not
      // awaited by the session-end chain. Bump the generation so the while-loop guard exits once
      // the current poll settles, and issue the existing fast wait_ms:1 wake poll. The node's
      // same-session single-flight (ccPluginRegistry.polled closes the older waiting channel when
      // a newer poll arrives) answers the old 25 s hold at once with an empty list, so the UDS
      // request completes and the process can exit instead of waiting out POLL_WAIT_MS. The
      // engine's http.fetch init has no signal field (it is stripped at the op boundary), so
      // aborting the request from the plugin is not available; the server-side release is the
      // deterministic path.
      loop++
      void wakePoll?.()
    }
    return next(e)
  })
}

function handleToolDone(
  $: Engine,
  preToolCache: PreToolCache,
  activePerms: Map<string, ActivePerm>,
  raw: unknown,
  reason: 'post_tool_use' | 'permission_denied',
): void {
  const rec = asRecord(raw)
  const toolUseId = typeof rec?.tool_use_id === 'string' ? rec.tool_use_id : ''
  const toolName = typeof rec?.tool_name === 'string' ? rec.tool_name : ''
  const agentId = typeof rec?.agent_id === 'string' ? rec.agent_id : ''
  if (toolUseId !== '') markToolCompleted(preToolCache, toolUseId)
  if (activePerms.size === 0) return

  const sessionId = typeof rec?.session_id === 'string' ? rec.session_id : ''
  const matched: ActivePerm[] = []
  if (toolUseId !== '') {
    for (const entry of activePerms.values()) {
      if (entry.toolUseId === toolUseId && (sessionId === '' || entry.sessionId === sessionId)) {
        matched.push(entry)
      }
    }
  }
  if (matched.length === 0 && toolName !== '') {
    const key = toolCallKey(toolName, rec?.tool_input, toolName === 'AskUserQuestion', agentId)
    const unpaired: ActivePerm[] = []
    for (const entry of activePerms.values()) {
      if (
        !entry.ambiguous &&
        entry.toolUseId === '' &&
        entry.toolKey === key &&
        (sessionId === '' || entry.sessionId === sessionId)
      ) {
        unpaired.push(entry)
      }
    }
    // Only match by (agent_id, tool, input) when unambiguous and not marked ambiguous; never guess across identical calls.
    if (unpaired.length === 1 && unpaired[0] !== undefined) {
      matched.push(unpaired[0])
    }
  }
  for (const entry of matched) {
    entry.cancel()
    activePerms.delete(entry.reqId)
    if (entry.sock !== '' && entry.sessionId !== '') {
      void notifyPermissionDone($, entry.sock, {
        session_id: entry.sessionId,
        req_id: entry.reqId,
        ...(toolUseId !== '' || entry.toolUseId !== '' ? { tool_use_id: toolUseId || entry.toolUseId } : {}),
        ...(toolName !== '' ? { tool_name: toolName } : {}),
        ...(agentId !== '' ? { agent_id: agentId } : {}),
        reason,
      })
    }
  }
}

function handleTurnDone(
  $: Engine,
  activePerms: Map<string, ActivePerm>,
  turnId: string,
  agentId: string,
): void {
  if (activePerms.size === 0) return
  const byTarget = new Map<string, { sock: string; sessionId: string; reqIds: string[] }>()
  for (const entry of [...activePerms.values()]) {
    if (entry.agentId !== agentId) continue
    entry.cancel()
    activePerms.delete(entry.reqId)
    if (entry.sock === '' || entry.sessionId === '') continue
    const targetKey = `${entry.sock}\0${entry.sessionId}`
    let group = byTarget.get(targetKey)
    if (group === undefined) {
      group = { sock: entry.sock, sessionId: entry.sessionId, reqIds: [] }
      byTarget.set(targetKey, group)
    }
    group.reqIds.push(entry.reqId)
  }
  for (const group of byTarget.values()) {
    void notifyPermissionDone($, group.sock, {
      session_id: group.sessionId,
      req_ids: group.reqIds,
      turn_id: turnId,
      ...(agentId !== '' ? { agent_id: agentId } : {}),
      reason: 'turn_complete',
    })
  }
}

function handleSessionEnd(
  $: Engine,
  activePerms: Map<string, ActivePerm>,
  endedSession: string,
  terminal: boolean,
): void {
  if (activePerms.size === 0) return
  const byTarget = new Map<string, { sock: string; sessionId: string; reqIds: string[] }>()
  for (const entry of [...activePerms.values()]) {
    if (!terminal && endedSession !== '' && entry.sessionId !== endedSession) continue
    entry.cancel()
    activePerms.delete(entry.reqId)
    if (entry.sock === '' || entry.sessionId === '') continue
    const targetKey = `${entry.sock}\0${entry.sessionId}`
    let group = byTarget.get(targetKey)
    if (group === undefined) {
      group = { sock: entry.sock, sessionId: entry.sessionId, reqIds: [] }
      byTarget.set(targetKey, group)
    }
    group.reqIds.push(entry.reqId)
  }
  for (const group of byTarget.values()) {
    void notifyPermissionDone($, group.sock, {
      session_id: group.sessionId,
      req_ids: group.reqIds,
      reason: 'session_end',
    })
  }
}

async function run(
  $: Engine,
  current: () => boolean,
  getActiveTurn: () => ActiveTurn | undefined,
  clearActiveTurn: (turnId: string) => void,
  observedEffort: (session: string) => StepEffort | undefined,
  classicPassedOver: () => boolean,
  setWakePoll: (wake: () => Promise<void>) => void,
  onSettings: (session: string, update: SettingsUpdate) => Promise<void>,
  updatePermissionAuth: (sock: string, session: string, answer: PollAnswer, now: number | undefined) => void,
): Promise<void> {
  const home = homeDir(await $.env.get('USERPROFILE'), await $.env.get('HOME'))
  const socks = socketPaths(home, await $.env.get('PERSONA_HOME'))
  const primarySock = socks[0]
  if (primarySock === undefined) return
  const pluginVersion = await manifestVersion($)
  const engineVersion = await $.session
    .version()
    .then(v => v.version)
    .catch(() => '')
  let backoff = 0
  let reachable: boolean | undefined
  let wakeRevision = 0
  let previousSession: string | undefined
  let reset: StepEffort | undefined
  const poll = async (waitMs: number): Promise<void> => {
    const session = await $.session.id().catch(() => '')
    if (session === '') {
      if (!current()) return
      backoff = nextBackoff(backoff)
      if (waitMs === POLL_WAIT_MS) await sleep($, backoff)
      return
    }
    if (previousSession !== session) {
      previousSession = session
      const at = await $.clock.now().catch(() => 0)
      reset = at > 0 ? { at_ms: at, reset: true } : undefined
    }
    const revision = wakeRevision
    const payload = {
      session_id: session,
      plugin_version: pluginVersion,
      engine_version: engineVersion,
      capabilities: CAPABILITIES,
      observed_effort: observedEffort(session) ?? reset,
      ...(classicPassedOver() ? { classic_passed_over: true } : {}),
      wait_ms: waitMs,
    }
    let sock = primarySock
    let answer: PollAnswer = { kind: 'unavailable' }
    for (const candidate of socks) {
      sock = candidate
      try {
        const res = await $.http.fetch(`${BASE}/poll`, post(candidate, payload))
        answer = readPoll(res.status, res.text)
        break
      } catch {
        answer = { kind: 'unavailable' }
      }
    }
    const receivedAt = await $.clock.now().catch(() => undefined)
    if (!current()) return
    const fresh = revision === wakeRevision
    if (fresh) updatePermissionAuth(sock, session, answer, receivedAt)
    const now = answer.kind === 'messages'
    if (fresh && now !== reachable) {
      reachable = now
      $.ui.log(now ? 'Persona node reached' : `Persona node not reachable (${answer.kind})`, { to: 'debug' })
    }
    if (answer.kind !== 'messages') {
      if (!fresh) return
      backoff = answer.kind === 'refused' ? answer.retryMs : nextBackoff(backoff)
      if (waitMs === POLL_WAIT_MS) await sleep($, backoff)
      return
    }
    if (fresh) backoff = 0
    if (answer.interrupt !== undefined) {
      await applyInterrupt($, sock, session, answer.interrupt, getActiveTurn, clearActiveTurn)
    }
    if (answer.settings !== undefined) await applySettings($, sock, session, answer.settings, onSettings)
    for (const m of answer.messages) await deliver($, sock, session, m)
    if (fresh && waitMs === POLL_WAIT_MS && answer.retryMs > 0) await sleep($, answer.retryMs)
  }
  setWakePoll(() => {
    // A response from the previous hook state can still carry messages, but its authorization is stale.
    wakeRevision++
    return poll(1).catch(() => {})
  })
  while (current()) {
    try {
      await poll(POLL_WAIT_MS)
    } catch {
      if (!current()) return
      backoff = nextBackoff(backoff)
      await sleep($, backoff)
    }
  }
}

// Keep engine calls in a top-level helper so Claude Code's module analyzer can trace them.
function interactiveIO($: Engine) {
  return {
    now: () => $.clock.now(),
    sleep: (ms: number) => sleep($, ms),
    fetch: (sock: string, route: InteractiveRoute, body: string) => fetchInteractive($, sock, route, body),
    done: (sock: string, body: Record<string, unknown>) => notifyPermissionDone($, sock, body),
  }
}

async function fetchInteractive($: Engine, sock: string, route: InteractiveRoute, body: string) {
  try {
    const res = await $.http.fetch(`${BASE}/${route}`, {
      method: 'POST',
      socketPath: sock,
      headers: { 'content-type': 'application/json' },
      body,
    })
    return route === 'elicitation' ? readElicitationAnswer(res.status, res.text) : readPermissionAnswer(res.status, res.text)
  } catch {
    return { action: 'unavailable' as const }
  }
}

async function notifyPermissionDone($: Engine, sock: string, body: Record<string, unknown>): Promise<void> {
  try {
    await $.http.fetch(`${BASE}/permission-done`, post(sock, body))
  } catch {
    // The node went away; its own watcher withdraws the card.
  }
}

async function reportCompaction($: Engine, phase: 'start' | 'end', trigger: CompactionTrigger): Promise<void> {
  const socks = socketPaths(
    homeDir(await $.env.get('USERPROFILE'), await $.env.get('HOME')),
    await $.env.get('PERSONA_HOME'),
  )
  const session = await $.session.id().catch(() => '')
  if (socks.length === 0 || session === '') return
  const payload = buildCompactionPayload(session, phase, trigger)
  for (const sock of socks) {
    try {
      await $.http.fetch(`${BASE}/compact`, post(sock, payload, COMPACTION_REPORT_TIMEOUT_MS))
      return
    } catch {
      // Try the next candidate (Windows legacy fallback) or ignore: compaction never waits for this report.
    }
  }
}

/** Orders start before end without making the compaction wait for either report. */
function queueCompactionReport(
  $: Engine,
  previous: Promise<void>,
  phase: 'start' | 'end',
  trigger: CompactionTrigger,
): Promise<void> {
  return previous.then(() => reportCompaction($, phase, trigger)).catch(() => {})
}

async function applyInterrupt(
  $: Engine,
  sock: string,
  session: string,
  req: InterruptRequest,
  getActiveTurn: () => ActiveTurn | undefined,
  clearActiveTurn: (turnId: string) => void,
): Promise<void> {
  let ack: { submitted: boolean; reason?: string }
  const now = await $.clock.now().catch(() => undefined)
  if (now === undefined) {
    ack = { submitted: false, reason: 'failed' }
  } else if (now > req.deadlineMs) {
    ack = { submitted: false, reason: 'late' }
  } else {
    const turn = getActiveTurn()
    if (turn === undefined || turn.session !== session || turn.turnId === '') {
      ack = { submitted: false, reason: 'no_turn' }
    } else {
      try {
        await $.turn.abort({ turnId: turn.turnId })
        clearActiveTurn(turn.turnId)
        ack = { submitted: true }
      } catch (err) {
        const msg = String(err)
        if (msg.includes('no turn is running') || msg.includes('is already ending')) {
          clearActiveTurn(turn.turnId)
          ack = { submitted: true, reason: 'already_settled' }
        } else {
          ack = { submitted: false, reason: 'failed' }
        }
      }
    }
  }
  try {
    await $.http.fetch(`${BASE}/ack`, post(sock, { session_id: session, id: req.id, ...ack }))
  } catch {
    // The node went away before receiving the ack.
  }
}

async function applySettings(
  $: Engine,
  sock: string,
  session: string,
  update: SettingsUpdate,
  onSettings: (session: string, update: SettingsUpdate) => Promise<void>,
): Promise<void> {
  let ok = true
  try {
    await onSettings(session, update)
  } catch {
    ok = false
  }
  const ack = ok ? { submitted: true } : { submitted: false, reason: 'failed' }
  try {
    await $.http.fetch(`${BASE}/ack`, post(sock, { session_id: session, id: update.id, ...ack }))
  } catch {
    // The node went away before receiving the ack.
  }
}

/**
 * Submits one message as the person's words, if it may go in now, and tells the node what became of it.
 * When a turn is running, Claude Code enqueues the prompt synchronously (`queue-operation: enqueue`) and only resolves
 * `$.prompt.submit` once the queued prompt enters its own turn. The settle window releases the poll loop for interrupts
 * and further prompts; it is not a submission acknowledgement. The continuation reports the actual result later, while
 * the node can confirm the queued prompt from the transcript.
 */
async function deliver($: Engine, sock: string, session: string, m: Message): Promise<void> {
  const report = async (outcome: string) => {
    const ack = outcome === 'ok' ? { submitted: true } : { submitted: false, reason: outcome }
    try {
      await $.http.fetch(`${BASE}/ack`, post(sock, { session_id: session, id: m.id, ...ack }))
    } catch {
      // The node went away: it reads the transcript to learn what became of the message.
    }
  }
  const now = await $.clock.now().catch(() => undefined)
  let outcome: string = now === undefined ? 'failed' : verdict(m, now)
  if (outcome === 'ok' && typeof m.text === 'string') {
    try {
      const pending = $.prompt.submit({ text: m.text, asUser: true })
      const result = pending.then(
        submitted => (submitted.drop !== undefined ? 'dropped' : 'ok'),
        () => 'failed',
      )
      outcome = await Promise.race([
        result,
        sleep($, SUBMIT_QUEUE_SETTLE_MS).then(() => 'pending'),
      ])
      if (outcome === 'pending') {
        void result.then(report)
        return
      }
    } catch {
      outcome = 'failed'
    }
  }
  await report(outcome)
}

async function manifestVersion($: Engine): Promise<string> {
  try {
    const manifest: unknown = JSON.parse(await $.fs.read(`${$.plugin.root}/.claude-plugin/plugin.json`))
    const version = (manifest as { version?: unknown }).version
    return typeof version === 'string' ? version : ''
  } catch {
    return ''
  }
}

function asRecord(v: unknown): Record<string, unknown> | undefined {
  return typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Record<string, unknown>) : undefined
}

function post(socket: string, body: Record<string, unknown>, timeoutMs?: number) {
  return {
    method: 'POST',
    socketPath: socket,
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify(body),
    ...(timeoutMs !== undefined ? { timeoutMs } : {}),
  }
}

function sleep($: Engine, ms: number): Promise<void> {
  return new Promise(resolve => {
    $.clock.after(ms, resolve)
  })
}
