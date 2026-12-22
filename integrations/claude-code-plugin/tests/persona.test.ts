import type { On, SessionCompactResult } from 'claude-code'
import { describe, expect, mock, test } from 'claude-code/testing'
import {
  applyStepOverride,
  canonicalJson,
  clearAgentPreTools,
  createClassicHookObservation,
  createPreToolCache,
  extractPreToolUse,
  finishClassicTurn,
  hasPermissionDecision,
  homeDir,
  isToolCompleted,
  legacySocketPath,
  markToolCompleted,
  mergeOverride,
  nextBackoff,
  noteClassicPreToolUse,
  noteTurnStepToolUses,
  readPermissionAnswer,
  readPoll,
  recordPreTool,
  socketPath,
  socketPaths,
  takePreTool,
  verdict,
} from '../hooks/bridge'
import { register } from '../hooks/register'

const SESSION = '11111111-2222-3333-4444-555555555555'

type Answer = { status: number; body: unknown } | { fail: true }
type PermResponder = (body: Record<string, unknown>, call: number) => Answer | Promise<Answer>
type PollResponder = (e: { url: string; init?: { body?: unknown; socketPath?: string } }) => Answer | Promise<Answer>
type CompactResponder = (body: Record<string, unknown>, call: number) => SessionCompactResult | Promise<SessionCompactResult>
type StepToolUse = { tool_use_id: string; tool: string; input: Record<string, unknown> }

// The engine beneath the plugin: a session, its manifest, and a node that answers polls in the order given (then
// none: a node that went away), recording every request and every prompt the plugin submits.
function world(
  on: On,
  polls: Answer[],
  env: Record<string, string> = { HOME: '/home/me' },
  opts: {
    onPermission?: PermResponder
    onElicitation?: PermResponder
    corePermission?: (e: Record<string, unknown>) => unknown | Promise<unknown>
    stepToolUses?: StepToolUse[]
    onCompact?: CompactResponder
    compactionUnavailable?: boolean
    unavailableSockets?: string[]
    onPoll?: PollResponder
  } = {},
) {
  const requests: { url: string; socketPath?: string; body: Record<string, unknown> }[] = []
  const submitted: { text: string; origin: unknown }[] = []
  const aborted: string[] = []
  const steps: { model: string; effort?: string | number; agentId?: string }[] = []
  const compactions: { trigger: string; agentId?: string }[] = []
  let holdSubmit = false
  let settleSubmit: ((outcome: 'reject' | 'drop') => void) | undefined
  let abortError: string | undefined
  let sessionId = SESSION
  let failSessionId = false
  let sessionModel = 'claude-sonnet-5-5'
  let permCalls = 0
  let elicitationCalls = 0
  mock.env(on, env)
  const clock = mock.clock(on, { now: 1_000 })
  on('session.start', (_$, e) => ({ cwd: e.cwd }))
  on('session.id', () => {
    if (failSessionId) throw new Error('session id unavailable')
    return { value: sessionId }
  })
  on('session.model', () => ({ value: sessionModel }))
  on('session.version', () => ({ value: { version: '2.1.330', base: '2.1.330' } }))
  on('fs.read', () => ({ value: '{"name":"persona","version":"0.3.4"}' }))
  on('ui.log', () => ({ value: undefined }))
  on('turn.start', (_$, e) => ({ turnId: e.turnId }))
  on('turn.complete', () => ({ text: 'done' }))
  on('session.compact', async (_$, e) => {
    compactions.push({ trigger: e.trigger, ...(e.agentId !== undefined ? { agentId: e.agentId } : {}) })
    if (opts.onCompact !== undefined) return opts.onCompact(e as unknown as Record<string, unknown>, compactions.length)
    return { messages: e.messages }
  })
  on('turn.abort', (_$, e) => {
    if (abortError !== undefined) throw new Error(abortError)
    aborted.push(e.turnId)
    return { value: undefined }
  })
  on('session.end', () => ({ sessionId }))
  on('tool.call', () => ({ result: 'ok' }) as never)
  on('classic.PostToolUse', () => ({}))
  on('classic.PermissionDenied', () => ({}))
  on('classic.PermissionRequest', (_$, e) => {
    if (opts.corePermission !== undefined) return opts.corePermission(e as unknown as Record<string, unknown>) as Record<string, unknown>
    return {}
  })
  on('prompt.submit', (_$, e) => {
    submitted.push({ text: e.text, origin: e.origin })
    if (holdSubmit) {
      return new Promise<{ drop: string }>((resolve, reject) => {
        settleSubmit = outcome => {
          settleSubmit = undefined
          if (outcome === 'reject') reject(new Error('submit failed'))
          else resolve({ drop: 'dropped' })
        }
      })
    }
    return { text: e.text }
  })
  on('turn.step', async function* (_$, e) {
    steps.push({ model: e.model, ...(e.effort !== undefined ? { effort: e.effort } : {}), ...(e.agentId !== undefined ? { agentId: e.agentId } : {}) })
    return {
      turnId: e.turnId,
      index: e.index,
      answer: 'ok',
      toolUses: (opts.stepToolUses ?? []) as never,
      stopReason: 'end_turn' as const,
      usage: null,
    }
  })
  on('http.fetch', async (_$, e) => {
    const rawBody = typeof e.init?.body === 'string' ? e.init.body : '{}'
    const parsed = JSON.parse(rawBody) as Record<string, unknown>
    requests.push({ url: e.url, socketPath: e.init?.socketPath, body: parsed })
    if (opts.unavailableSockets?.includes(e.init?.socketPath ?? '')) {
      throw new Error('connection refused')
    }
    if (e.url.endsWith('/ack') || e.url.endsWith('/permission-done')) {
      return { value: { status: 200, ok: true, headers: {}, text: '{"ok":true}' } }
    }
    if (e.url.endsWith('/compact')) {
      if (opts.compactionUnavailable === true) throw new Error('connection refused')
      return { value: { status: 200, ok: true, headers: {}, text: '{"ok":true}' } }
    }
    if (e.url.endsWith('/permission')) {
      const next = opts.onPermission !== undefined ? await opts.onPermission(parsed, ++permCalls) : { fail: true as const }
      if ('fail' in next) throw new Error('connection refused')
      return { value: { status: next.status, ok: next.status === 200, headers: {}, text: JSON.stringify(next.body) } }
    }
    if (e.url.endsWith('/elicitation')) {
      const next = await opts.onElicitation?.(parsed, ++elicitationCalls) ?? { fail: true as const }
      if ('fail' in next) throw new Error('connection refused')
      return { value: { status: next.status, ok: next.status === 200, headers: {}, text: JSON.stringify(next.body) } }
    }
    if (opts.onPoll !== undefined && e.url.endsWith('/poll')) {
      const next = await opts.onPoll(e as unknown as Parameters<PollResponder>[0])
      if ('fail' in next) throw new Error('connection refused')
      return { value: { status: next.status, ok: next.status === 200, headers: {}, text: JSON.stringify(next.body) } }
    }
    const next = polls.shift() ?? { fail: true }
    if ('fail' in next) throw new Error('connection refused')
    return { value: { status: next.status, ok: next.status === 200, headers: {}, text: JSON.stringify(next.body) } }
  })
  return {
    requests,
    submitted,
    aborted,
    steps,
    compactions,
    clock,
    setHoldSubmit(v: boolean) {
      holdSubmit = v
    },
    finishSubmit(outcome: 'reject' | 'drop') {
      const settle = settleSubmit
      if (settle === undefined) throw new Error('no held prompt.submit')
      settle(outcome)
    },
    setAbortError(err: string | undefined) {
      abortError = err
    },
    setSessionId(id: string) {
      sessionId = id
    },
    setFailSessionId(v: boolean) {
      failSessionId = v
    },
    setSessionModel(m: string) {
      sessionModel = m
    },
  }
}

const start = { cwd: '/work', surface: 'desktop', isInteractive: true } as const
const compactInput = {
  trigger: 'plugin',
  messages: [{ role: 'user', text: 'keep this', toolUses: [] }],
} as const

function permEvent(overrides: Record<string, unknown> = {}) {
  return {
    session_id: SESSION,
    transcript_path: '/home/me/.claude/projects/work/s.jsonl',
    cwd: '/work',
    prompt_id: 'prompt-1',
    permission_mode: 'default',
    hook_event_name: 'PermissionRequest',
    tool_name: 'Bash',
    tool_input: { command: 'echo hello', description: 'print greeting' },
    ...overrides,
  }
}

const elicitationForm = {
  session_id: SESSION,
  mcp_server_name: 'example-mcp',
  message: 'Choose a color',
  requested_schema: { type: 'object', properties: { color: { type: 'string' } } },
  agent_id: 'example-agent',
}

const elicitationPoll = { status: 200, body: { permissions: true, elicitation: true, retry_ms: 60_000 } }

type TestElicitation = { Elicitation: (input: Record<string, unknown>) => Promise<unknown> }
type OnTestElicitation = (event: 'classic.Elicitation', handler: () => Record<string, unknown>) => void

function elicitationOutput(action: string, content?: Record<string, unknown>) {
  return { hookSpecificOutput: { hookEventName: 'Elicitation', action, ...(content === undefined ? {} : { content }) } }
}

describe('MCP elicitation bridge', () => {
  test('renews one form request and forwards its acceptance content', async ($, on) => {
    const content = { color: 'blue', enabled: true }
    const w = world(on, [elicitationPoll], undefined, {
      onElicitation: (_body, call) => ({ status: 200, body: call === 1 ? { action: 'renew' } : {
        action: 'decide', decision: elicitationOutput('accept', content),
      } }),
    })
    await $.session.start(start)
    await w.clock.settle()
    const classic = $.classic as unknown as TestElicitation
    expect(await classic.Elicitation(elicitationForm)).toEqual(elicitationOutput('accept', content))
    const requests = w.requests.filter(r => r.url.endsWith('/elicitation'))
    expect(requests.length).toBe(2)
    expect(requests[0]?.body).toMatchObject({ ...elicitationForm, req_id: expect.any(String), wait_ms: 25_000 })
    expect(requests[1]).toEqual(requests[0])
  })

  test('passes through when an older node only authorizes tool permissions', async ($, on) => {
    const w = world(on, [{ status: 200, body: { permissions: true, retry_ms: 60_000 } }])
    const onElicitation = on as unknown as OnTestElicitation
    onElicitation('classic.Elicitation', () => ({}))
    await $.session.start(start)
    await w.clock.settle()
    const classic = $.classic as unknown as TestElicitation
    expect(await classic.Elicitation(elicitationForm)).toEqual({})
    expect(w.requests.filter(r => r.url.endsWith('/elicitation'))).toEqual([])
  })

  test('gives a local elicitation answer precedence without contacting the node', async ($, on) => {
    const w = world(on, [elicitationPoll])
    const onElicitation = on as unknown as OnTestElicitation
    let answer: Record<string, unknown> = elicitationOutput('decline')
    onElicitation('classic.Elicitation', () => answer)
    await $.session.start(start)
    await w.clock.settle()
    const classic = $.classic as unknown as TestElicitation
    expect(await classic.Elicitation(elicitationForm)).toEqual(answer)
    answer = { block: 'Blocked by a local hook' }
    expect(await classic.Elicitation(elicitationForm)).toEqual(answer)
    expect(w.requests.filter(r => r.url.endsWith('/elicitation'))).toEqual([])
  })

  test('forwards URL actions and falls back to the computer when the node passes through', async ($, on) => {
    const w = world(on, [elicitationPoll], undefined, {
      onElicitation: (_body, call) => ({ status: 200, body: call === 3 ? { action: 'passthrough' } : {
        action: 'decide', decision: elicitationOutput(call === 1 ? 'cancel' : 'accept'),
      } }),
    })
    await $.session.start(start)
    await w.clock.settle()
    const classic = $.classic as unknown as TestElicitation
    const url = {
      session_id: SESSION, mcp_server_name: 'example-mcp', message: 'Confirm access',
      mode: 'url', url: 'https://example.com/confirm', elicitation_id: 'example-request',
    }
    expect(await classic.Elicitation(url)).toEqual(elicitationOutput('cancel'))
    expect(await classic.Elicitation(url)).toEqual(elicitationOutput('accept'))
    expect(await classic.Elicitation(url)).toEqual({})
    const requests = w.requests.filter(r => r.url.endsWith('/elicitation'))
    expect(requests[0]?.body).toMatchObject({ ...url, req_id: expect.any(String), wait_ms: 25_000 })
    expect(new Set(requests.map(r => r.body.req_id)).size).toBe(3)
  })
})

describe('persona plugin', () => {
  test('loads the module and exports its registration hook', () => {
    expect(typeof register).toBe('function')
  })

  test('reports a main-loop compaction before and after the engine compacts', async ($, on) => {
    const w = world(on, [])
    const compact = $.session.compact as unknown as (input: Record<string, unknown>) => Promise<unknown>
    const result = await compact(compactInput)
    await w.clock.settle()

    expect(w.compactions).toEqual([{ trigger: 'plugin' }])
    expect(result).toEqual({ messages: compactInput.messages })
    expect(w.requests.filter(r => r.url.endsWith('/compact')).map(r => r.body)).toEqual([
      { session_id: SESSION, phase: 'start', trigger: 'plugin' },
      { session_id: SESSION, phase: 'end', trigger: 'plugin' },
    ])
  })

  test('always reports the end when compaction rejects', async ($, on) => {
    const w = world(on, [], undefined, {
      onCompact: () => {
        throw new Error('compaction failed')
      },
    })
    let failed = false
    const compact = $.session.compact as unknown as (input: Record<string, unknown>) => Promise<unknown>
    try {
      await compact(compactInput)
    } catch {
      failed = true
    }
    await w.clock.settle()

    expect(failed).toBe(true)
    expect(w.requests.filter(r => r.url.endsWith('/compact')).map(r => r.body)).toEqual([
      { session_id: SESSION, phase: 'start', trigger: 'plugin' },
      { session_id: SESSION, phase: 'end', trigger: 'plugin' },
    ])
  })

  test('reports the end on turn.complete while compaction is still running', async ($, on) => {
    let release!: () => void
    const held = new Promise<void>(resolve => {
      release = resolve
    })
    const w = world(on, [], undefined, {
      onCompact: async () => {
        await held
        return { messages: compactInput.messages }
      },
    })
    const compact = $.session.compact as unknown as (input: Record<string, unknown>) => Promise<unknown>
    const running = compact(compactInput)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/compact')).map(r => r.body)).toEqual([
      { session_id: SESSION, phase: 'start', trigger: 'plugin' },
    ])

    await $.turn.complete({ turnId: 'turn-compacting', answer: 'done' } as never)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/compact')).map(r => r.body)).toEqual([
      { session_id: SESSION, phase: 'start', trigger: 'plugin' },
      { session_id: SESSION, phase: 'end', trigger: 'plugin' },
    ])

    release()
    await running
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/compact')).map(r => r.body)).toEqual([
      { session_id: SESSION, phase: 'start', trigger: 'plugin' },
      { session_id: SESSION, phase: 'end', trigger: 'plugin' },
    ])
  })

  test('keeps compaction unchanged and quiet without a node', async ($, on) => {
    const w = world(on, [], undefined, { compactionUnavailable: true })
    const compact = $.session.compact as unknown as (input: Record<string, unknown>) => Promise<unknown>
    await compact(compactInput)
    await w.clock.settle()

    expect(w.compactions).toEqual([{ trigger: 'plugin' }])
    expect(w.requests.filter(r => r.url.endsWith('/compact'))).toHaveLength(2)
  })

  test('does not report a subagent compaction', async ($, on) => {
    const w = world(on, [])
    const compact = $.session.compact as unknown as (input: Record<string, unknown>) => Promise<unknown>
    await compact({ ...compactInput, agentId: 'sub-1' })
    await w.clock.settle()

    expect(w.compactions).toEqual([{ trigger: 'plugin', agentId: 'sub-1' }])
    expect(w.requests.filter(r => r.url.endsWith('/compact'))).toEqual([])
  })

  test('submits the node’s message as the person’s words and says so', async ($, on) => {
    const w = world(on, [{ status: 200, body: { messages: [{ id: 'm1', text: 'go ahead and merge', deadline_ms: 9_000 }] } }])
    await $.session.start(start)
    await w.clock.settle()

    expect(w.submitted).toEqual([{ text: 'go ahead and merge', origin: { kind: 'plugin', name: 'persona', asUser: true } }])
    const [poll, ack] = w.requests
    expect(poll?.url).toBe('http://persona/claude-plugin/v1/poll')
    expect(poll?.socketPath).toBe('/home/me/.persona/node.sock')
    expect(poll?.body).toEqual({
      session_id: SESSION,
      plugin_version: '0.3.4',
      observed_effort: { at_ms: 1000, reset: true },
      engine_version: '2.1.330',
      capabilities: ['busy_input', 'interrupt', 'settings', 'permissions'],
      wait_ms: 25_000,
    })
    expect(ack?.url).toBe('http://persona/claude-plugin/v1/ack')
    expect(ack?.body).toEqual({ session_id: SESSION, id: 'm1', submitted: true })
  })

  test('stops the poll loop and releases the held long poll on session.end (#24253)', async ($, on) => {
    // The one-shot `claude -p` exit hang: the 25 s held /poll must be released when the session
    // ends instead of keeping the process alive until POLL_WAIT_MS expires. The plugin's existing
    // wake path issues a fast wait_ms:1 poll; the node's same-session single-flight closes the
    // older held poll (server ccPluginRegistry.polled). Here the mock node releases call 1 when
    // the wake poll (call 2) arrives.
    let releaseFirst: (() => void) | undefined
    let firstEntered: (() => void) | undefined
    const firstEnter = new Promise<void>(resolve => {
      firstEntered = resolve
    })
    let wakeArrived: (() => void) | undefined
    const wakeSeen = new Promise<void>(resolve => {
      wakeArrived = resolve
    })
    const pollCalls: { waitMs: number }[] = []
    const w = world(on, [], undefined, {
      onPoll: async e => {
        const rawBody = typeof e.init?.body === 'string' ? e.init.body : '{}'
        const body = JSON.parse(rawBody) as Record<string, unknown>
        const waitMs = Number(body.wait_ms ?? 0)
        pollCalls.push({ waitMs })
        if (pollCalls.length === 1) {
          firstEntered?.()
          await new Promise<void>(resolve => {
            releaseFirst = resolve
          })
          return { status: 200, body: { messages: [] } }
        }
        // The session.end wake poll arrives with wait_ms=1 and, like the node, releases the old hold.
        wakeArrived?.()
        releaseFirst?.()
        return { status: 200, body: { messages: [] } }
      },
    })

    await $.session.start(start)
    await firstEnter
    expect(pollCalls[0]?.waitMs).toBe(25_000)

    const sessionEnd = ($.session as unknown as { end?: (e: Record<string, unknown>) => Promise<unknown> }).end
    expect(typeof sessionEnd).toBe('function')
    // The engine fires session.end with reason 'other' for a finished `claude -p` run.
    await sessionEnd?.call($.session, { reason: 'other', sessionId: SESSION, resume: { id: SESSION } })

    // The wake poll must be issued immediately with wait_ms=1 and release the held 25 s poll.
    await wakeSeen
    expect(pollCalls.some(c => c.waitMs === 1)).toBe(true)
    await w.clock.settle()

    // After session.end the generation is stopped: no further regular 25 s poll may start.
    expect(pollCalls.filter(c => c.waitMs === 25_000)).toHaveLength(1)
    expect(w.requests.filter(r => r.url.endsWith('/poll'))).toHaveLength(pollCalls.length)
  })

  test('keeps the poll loop alive across a /clear session.end (#24299 P1)', async ($, on) => {
    // The loop is deliberately designed to survive /clear: session.end reason 'clear' fires without
    // a matching session.start, and each poll re-reads the current session id and re-anchors on
    // change (register.ts header comment). Stopping the generation here would leave the session
    // unpolled (and permission/question bridging lost) until the plugin is reloaded.
    let releaseFirst: (() => void) | undefined
    let firstEntered: (() => void) | undefined
    const firstEnter = new Promise<void>(resolve => {
      firstEntered = resolve
    })
    let secondLongEntered: (() => void) | undefined
    const secondLongEnter = new Promise<void>(resolve => {
      secondLongEntered = resolve
    })
    let releaseSecond: (() => void) | undefined
    const waitMsCalls: number[] = []
    const w = world(on, [], undefined, {
      onPoll: async e => {
        const rawBody = typeof e.init?.body === 'string' ? e.init.body : '{}'
        const waitMs = Number((JSON.parse(rawBody) as Record<string, unknown>).wait_ms ?? 0)
        waitMsCalls.push(waitMs)
        if (waitMsCalls.length === 1) {
          firstEntered?.()
          await new Promise<void>(resolve => {
            releaseFirst = resolve
          })
          return { status: 200, body: { messages: [] } }
        }
        if (waitMs === 25_000) {
          secondLongEntered?.()
          await new Promise<void>(resolve => {
            releaseSecond = resolve
          })
        }
        return { status: 200, body: { messages: [] } }
      },
    })

    await $.session.start(start)
    await firstEnter

    const sessionEnd = ($.session as unknown as { end?: (e: Record<string, unknown>) => Promise<unknown> }).end
    // /clear: the handler must NOT bump the generation or issue the wait_ms:1 release wake.
    await sessionEnd?.call($.session, { reason: 'clear', sessionId: SESSION })

    // Let the held first poll settle; the surviving loop must issue another regular 25 s poll.
    releaseFirst?.()
    await secondLongEnter
    expect(waitMsCalls).toEqual([25_000, 25_000])
    expect(waitMsCalls.some(waitMs => waitMs === 1)).toBe(false)

    // Tear the test's loop down through the real terminal path so the runner exits cleanly.
    await sessionEnd?.call($.session, { reason: 'other', sessionId: SESSION, resume: { id: SESSION } })
    releaseSecond?.()
    await w.clock.settle()
  })

  test('queues a busy message without blocking the poll loop and aborts the active main-loop turn on interrupt', async ($, on) => {
    const w = world(on, [
      { status: 200, body: { messages: [{ id: 'm-busy', text: 'also check edge cases', deadline_ms: 9_000 }] } },
      { status: 200, body: { messages: [], interrupt: { id: 'int-1', deadline_ms: 9_000 } } },
      { status: 200, body: { messages: [], interrupt: { id: 'int-2', deadline_ms: 9_000 } } },
    ])
    w.setHoldSubmit(true)
    await $.turn.start({ text: 'initial task', turnId: 'turn-main-1' })
    await $.turn.start({ text: 'subagent task', turnId: 'turn-sub-1', agentId: 'sub-1' })
    await $.session.start(start)
    await w.clock.settle()

    // The settle window releases polling, but cannot prove delivery or produce a final message ack.
    await w.clock.advance(250)
    await w.clock.settle()

    expect(w.submitted).toEqual([{ text: 'also check edge cases', origin: { kind: 'plugin', name: 'persona', asUser: true } }])
    expect(w.aborted).toEqual(['turn-main-1'])
    expect(w.requests.filter(r => r.url.endsWith('/ack')).map(r => r.body)).toEqual([
      { session_id: SESSION, id: 'int-1', submitted: true },
      { session_id: SESSION, id: 'int-2', submitted: false, reason: 'no_turn' },
    ])
  })

  for (const busy of [false, true]) {
    for (const outcome of ['reject', 'drop'] as const) {
      const state = busy ? 'busy' : 'idle'
      const result = outcome === 'reject' ? 'rejection' : 'drop'
      const reason = outcome === 'reject' ? 'failed' : 'dropped'
      test(`reports a delayed ${state} submit ${result} only as ${reason}`, async ($, on) => {
        const w = world(on, [
          { status: 200, body: { messages: [{ id: 'm-delayed', text: 'delayed owner follow-up', deadline_ms: 9_000 }] } },
        ])
        w.setHoldSubmit(true)
        if (busy) await $.turn.start({ text: 'initial task', turnId: 'turn-main-delayed' })
        await $.session.start(start)
        await w.clock.settle()
        await w.clock.advance(250)
        await w.clock.settle()

        w.finishSubmit(outcome)
        await w.clock.settle()

        expect(w.requests.filter(r => r.url.endsWith('/ack')).map(r => r.body)).toEqual([
          { session_id: SESSION, id: 'm-delayed', submitted: false, reason },
        ])
      })
    }
  }

  test('applies session-only model and effort switches on main-loop turn.step and yields when desktop changes model', async ($, on) => {
    const w = world(on, [
      { status: 200, body: { messages: [], settings: { id: 's1', model: 'gateway-opus-5-5[1m]', effort: 'xhigh' } } },
    ])
    await $.session.start(start)
    await w.clock.settle()

    expect(w.requests.filter(r => r.url.endsWith('/ack')).map(r => r.body)).toEqual([
      { session_id: SESSION, id: 's1', submitted: true },
    ])

    const runStep = async (input: Parameters<typeof $.turn.step>[0]) => {
      const gen = $.turn.step(input)
      while (!(await gen.next()).done) {
        // drain chunks
      }
    }

    // Main loop step gets the picked model and effort; subagent step keeps its own model.
    await runStep({ turnId: 't1', index: 0, model: 'claude-sonnet-5-5', effort: 'medium', messageCount: 1 })
    await runStep({ turnId: 't1', index: 0, model: 'claude-haiku-5-5', messageCount: 1, agentId: 'sub-1' })
    expect(w.steps).toEqual([
      { model: 'gateway-opus-5-5[1m]', effort: 'xhigh' },
      { model: 'claude-haiku-5-5', agentId: 'sub-1' },
    ])

    await w.clock.advance(2_000)
    await w.clock.settle()
    expect(w.requests.at(-1)?.body.observed_effort).toEqual({ level: 'xhigh', at_ms: 1000 })

    // Changing model in Claude Desktop UI supersedes Persona's earlier pick.
    w.setSessionModel('claude-opus-5-5')
    await runStep({ turnId: 't2', index: 0, model: 'claude-opus-5-5', effort: 'high', messageCount: 2 })
    expect(w.steps.at(-1)).toEqual({ model: 'claude-opus-5-5', effort: 'high' })
  })

  test('keeps an explicit auto choice and an active turn across a missing session id', async ($, on) => {
    const w = world(on, [
      { status: 200, body: { messages: [], settings: { id: 's1', effort: 'auto' }, retry_ms: 100 } },
      { status: 200, body: { messages: [], interrupt: { id: 'stop', deadline_ms: 9_000 } } },
    ])
    await $.session.start(start)
    await w.clock.settle()
    await $.turn.start({ text: 'task', turnId: 't1' })
    w.setSessionId('')
    const gen = $.turn.step({ turnId: 't1', index: 0, model: 'sonnet', effort: 'high', messageCount: 1 })
    while (!(await gen.next()).done) { /* drain the step */ }
    w.setSessionId(SESSION)
    await w.clock.advance(100)
    await w.clock.settle()
    expect(w.steps.at(-1)?.effort).toBeUndefined()
    expect(w.requests.filter(r => r.url.endsWith('/poll'))[1]?.body.observed_effort).toEqual({ level: 'auto', at_ms: 1000 })
    expect(w.aborted).toEqual(['t1'])
  })

  test('survives transient session.id rejection and empty session id in poll loop', async ($, on) => {
    const w = world(on, [
      { status: 200, body: { messages: [{ id: 'm-after-recover', text: 'recovered message', deadline_ms: 99_000 }] } },
    ])
    w.setFailSessionId(true)
    await $.session.start(start)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/poll'))).toEqual([])

    // An empty session id during a session transition also backs off without polling empty session_id.
    w.setFailSessionId(false)
    w.setSessionId('')
    await w.clock.advance(2_000)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/poll'))).toEqual([])

    // Once session.id returns the real session, polling resumes and delivers messages.
    w.setSessionId(SESSION)
    await w.clock.advance(4_000)
    await w.clock.settle()
    const polls = w.requests.filter(r => r.url.endsWith('/poll'))
    expect(polls.length).toBeGreaterThanOrEqual(1)
    expect(polls[0]?.body.session_id).toBe(SESSION)
    expect(w.submitted).toEqual([{ text: 'recovered message', origin: { kind: 'plugin', name: 'persona', asUser: true } }])
    expect(w.requests.filter(r => r.url.endsWith('/ack')).map(r => r.body)).toEqual([
      { session_id: SESSION, id: 'm-after-recover', submitted: true },
    ])
  })

  test('recovers session id in turn.step when turn.start missed it', async ($, on) => {
    const w = world(on, [
      { status: 200, body: { messages: [], settings: { id: 's1', model: 'gateway-opus-5-5', effort: 'high' }, retry_ms: 100 } },
      { status: 200, body: { messages: [], interrupt: { id: 'stop-recover', deadline_ms: 9_000 } } },
    ])
    await $.session.start(start)
    await w.clock.settle()

    w.setSessionId('')
    await $.turn.start({ text: 'task', turnId: 't-recover' })
    w.setSessionId(SESSION)
    const gen = $.turn.step({ turnId: 't-recover', index: 0, model: 'claude-sonnet-5-5', effort: 'low', messageCount: 1 })
    while (!(await gen.next()).done) { /* drain the step */ }

    expect(w.steps.at(-1)).toEqual({ model: 'gateway-opus-5-5', effort: 'high' })
    await w.clock.advance(100)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/poll'))[1]?.body.observed_effort).toEqual({ level: 'high', at_ms: 1000 })
    expect(w.aborted).toEqual(['t-recover'])
    expect(w.requests.filter(r => r.url.endsWith('/ack')).at(-1)?.body).toEqual({
      session_id: SESSION,
      id: 'stop-recover',
      submitted: true,
    })
  })

  test('preserves model and effort override across a transient session.id outage in turn.step', async ($, on) => {
    const w = world(on, [
      { status: 200, body: { messages: [], settings: { id: 's-keep', model: 'gateway-opus-5-5', effort: 'high' }, retry_ms: 60_000 } },
    ])
    await $.session.start(start)
    await w.clock.settle()

    // Both turn.start and step 0 observe a transient session.id failure: override must not be wiped.
    w.setFailSessionId(true)
    await $.turn.start({ text: 'task', turnId: 't-outage' })
    const gen0 = $.turn.step({ turnId: 't-outage', index: 0, model: 'claude-sonnet-5-5', effort: 'low', messageCount: 1 })
    while (!(await gen0.next()).done) { /* drain step 0 */ }

    // Once session.id recovers on the next step, the user's override still applies.
    w.setFailSessionId(false)
    const gen1 = $.turn.step({ turnId: 't-outage', index: 1, model: 'claude-sonnet-5-5', effort: 'low', messageCount: 2 })
    while (!(await gen1.next()).done) { /* drain step 1 */ }
    expect(w.steps.at(-1)).toEqual({ model: 'gateway-opus-5-5', effort: 'high' })

    // A genuine switch to a different session ID still clears the old session's override.
    w.setSessionId('other-session')
    await $.turn.start({ text: 'new chat', turnId: 't-other' })
    const genOther = $.turn.step({ turnId: 't-other', index: 0, model: 'claude-sonnet-5-5', effort: 'low', messageCount: 1 })
    while (!(await genOther.next()).done) { /* drain other session step */ }
    expect(w.steps.at(-1)).toEqual({ model: 'claude-sonnet-5-5', effort: 'low' })
  })

  test('polls with the effective main-loop effort only for the session that ran the step', async ($, on) => {
    const reply = { status: 200, body: { messages: [], retry_ms: 100 } }
    const w = world(on, Array(10).fill(reply))
    await $.session.start(start)
    await w.clock.settle()

    const step = async (effort?: 'low' | 'high' | number, agentId?: string) => {
      const gen = $.turn.step({ turnId: 'main', index: 0, model: 'sonnet', messageCount: 1, effort, agentId })
      while (!(await gen.next()).done) { /* drain the step */ }
    }
    const poll = async () => {
      await w.clock.advance(100)
      await w.clock.settle()
      return w.requests.at(-1)?.body
    }
    await step('high')
    expect((await poll())?.observed_effort).toEqual({ level: 'high', at_ms: 1000 })
    await step('low', 'sub-1')
    expect((await poll())?.observed_effort).toEqual({ level: 'high', at_ms: 1000 })
    await step('low')
    expect((await poll())?.observed_effort).toEqual({ level: 'low', at_ms: 1200 })
    await step(4096)
    expect((await poll())?.observed_effort).toEqual({ at_ms: 1300 })
    await step()
    expect((await poll())?.observed_effort).toEqual({ at_ms: 1400 })
    await step('high')
    w.setSessionId('22222222-2222-3333-4444-555555555555')
    const cleared = await poll()
    expect(cleared?.session_id).toBe('22222222-2222-3333-4444-555555555555')
    expect(cleared?.observed_effort).toEqual({ at_ms: 1600, reset: true })
  })

  test('submits nothing late, empty or a disallowed slash command, and tells the node why', async ($, on) => {
    const w = world(on, [{
      status: 200,
      body: {
        messages: [
          { id: 'late', text: 'too late', deadline_ms: 500 },
          { id: 'cmd', text: ' /exit', deadline_ms: 9_000 },
          { id: 'empty', text: '  ', deadline_ms: 9_000 },
          { id: 'odd', text: 42, deadline_ms: 9_000 },
          { id: 'bad id!', text: 'no id', deadline_ms: 9_000 },
        ],
      },
    }])
    await $.session.start(start)
    await w.clock.settle()

    expect(w.submitted).toEqual([])
    expect(w.requests.filter(r => r.url.endsWith('/ack')).map(r => r.body)).toEqual([
      { session_id: SESSION, id: 'late', submitted: false, reason: 'late' },
      { session_id: SESSION, id: 'cmd', submitted: false, reason: 'command' },
      { session_id: SESSION, id: 'empty', submitted: false, reason: 'invalid' },
      { session_id: SESSION, id: 'odd', submitted: false, reason: 'invalid' },
    ])
  })

  test('backs off quietly while no node answers, and polls again once one does', async ($, on) => {
    const w = world(on, [{ fail: true }, { status: 404, body: {} }, { status: 200, body: { messages: [] } }])
    await $.session.start(start)
    await w.clock.settle()
    expect(w.requests.length).toBe(1)
    await w.clock.advance(2_000) // the first backoff: an old node answers 404
    expect(w.requests.length).toBe(2)
    await w.clock.advance(3_999) // the second is twice the first
    expect(w.requests.length).toBe(2)
    await w.clock.advance(1)
    expect(w.requests.length).toBe(4) // answered empty: the next poll goes at once (and finds no node)
    expect(w.submitted).toEqual([])
  })

  test('waits as long as the node asks when it does not serve this session', async ($, on) => {
    const w = world(on, [{ status: 403, body: { error: 'not_this_session', retry_ms: 300_000 } }])
    await $.session.start(start)
    await w.clock.settle()
    await w.clock.advance(299_999)
    expect(w.requests.length).toBe(1)
    await w.clock.advance(1)
    expect(w.requests.length).toBe(2)
  })

  test('finds the node where the node itself looks', async ($, on) => {
    const w = world(on, [], { USERPROFILE: 'C:\\Users\\me', HOME: '/c/Users/me', PERSONA_HOME: 'persona-data' })
    await $.session.start(start)
    await w.clock.settle()
    expect(w.requests[0]?.socketPath).toBe('C:\\Users\\me\\persona-data\\run\\sock\\node.sock')
    expect(w.requests[1]?.socketPath).toBe('C:\\Users\\me\\persona-data\\node.sock')
  })

  test('falls back to the legacy Windows socket for poll, delivery, permissions, and compaction during rolling upgrades', async ($, on) => {
    const primary = 'C:\\Users\\me\\persona-data\\run\\sock\\node.sock'
    const legacy = 'C:\\Users\\me\\persona-data\\node.sock'
    const w = world(
      on,
      [
        {
          status: 200,
          body: {
            messages: [{ id: 'msg-legacy-1', text: 'hello over legacy', deadline_ms: 99_999 }],
            permissions: true,
            retry_ms: 60_000,
          },
        },
      ],
      { USERPROFILE: 'C:\\Users\\me', HOME: '/c/Users/me', PERSONA_HOME: 'persona-data' },
      {
        unavailableSockets: [primary],
        onPermission: () => ({ status: 200, body: { action: 'decide', decision: { behavior: 'allow' } } }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    const pollSocks = w.requests.filter(r => r.url.endsWith('/poll')).map(r => r.socketPath)
    expect(pollSocks).toEqual([primary, legacy])
    expect(w.submitted).toEqual([{ text: 'hello over legacy', origin: { kind: 'plugin', name: 'persona', asUser: true } }])
    expect(w.requests.filter(r => r.url.endsWith('/ack')).map(r => r.socketPath)).toEqual([legacy])

    const permOut = await $.classic.PermissionRequest(permEvent() as never)
    expect(permOut).toEqual({ decision: { behavior: 'allow' } })
    expect(w.requests.filter(r => r.url.endsWith('/permission')).map(r => r.socketPath)).toEqual([legacy])

    const compact = $.session.compact as unknown as (input: Record<string, unknown>) => Promise<unknown>
    await compact(compactInput)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/compact')).map(r => r.socketPath)).toEqual([
      primary,
      legacy,
      primary,
      legacy,
    ])
  })

  test('stays on the isolated Windows socket when reachable without probing the legacy socket', async ($, on) => {
    const primary = 'C:\\Users\\me\\persona-data\\run\\sock\\node.sock'
    const legacy = 'C:\\Users\\me\\persona-data\\node.sock'
    const w = world(
      on,
      [{ status: 200, body: { messages: [], retry_ms: 60_000 } }],
      { USERPROFILE: 'C:\\Users\\me', HOME: '/c/Users/me', PERSONA_HOME: 'persona-data' },
    )
    await $.session.start(start)
    await w.clock.settle()

    const compact = $.session.compact as unknown as (input: Record<string, unknown>) => Promise<unknown>
    await compact(compactInput)
    await w.clock.settle()

    expect(w.requests.some(r => r.socketPath === legacy)).toBe(false)
    expect(w.requests.filter(r => r.url.endsWith('/poll')).map(r => r.socketPath)).toEqual([primary])
    expect(w.requests.filter(r => r.url.endsWith('/compact')).map(r => r.socketPath)).toEqual([primary, primary])
  })

  test('passes PermissionRequest straight through with zero HTTP calls when unauthorized', async ($, on) => {
    const w = world(on, [{ status: 200, body: { messages: [], retry_ms: 60_000 } }])
    await $.session.start(start)
    await w.clock.settle()

    const out = await $.classic.PermissionRequest(permEvent() as never)
    expect(out).toEqual({})
    expect(w.requests.filter(r => r.url.endsWith('/permission'))).toEqual([])
  })

  test('suspends bridging after two missed turns and restores it on the next classic.PreToolUse', async ($, on) => {
    const w = world(
      on,
      [
        { status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } },
        { status: 200, body: { messages: [], permissions: false, retry_ms: 60_000 } },
        { status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } },
      ],
      { HOME: '/home/me' },
      {
        stepToolUses: [{ tool_use_id: 'toolu_skipped', tool: 'Bash', input: { command: 'echo skipped' } }],
        onPermission: () => ({ status: 200, body: { action: 'decide', decision: { behavior: 'allow' } } }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    const firstPoll = w.requests.find(r => r.url.endsWith('/poll'))
    expect(firstPoll?.body.classic_passed_over).toBeUndefined()

    await $.turn.start({ text: 'run a tool', turnId: 'turn-passed-over' } as never)
    const step = $.turn.step({ turnId: 'turn-passed-over', index: 0, model: 'claude-sonnet-5-5', messageCount: 1 })
    while (!(await step.next()).done) {
      // drain the step
    }
    await w.clock.advance(2_000)
    await $.turn.complete({ turnId: 'turn-passed-over', answer: 'done' } as never)
    await w.clock.settle()
    expect(w.requests.length).toBe(1)

    await $.turn.start({ text: 'run another tool', turnId: 'second' } as never)
    await $.turn.step({ turnId: 'second', index: 0, model: 'claude-sonnet-5-5', messageCount: 1 }).next()
    await $.turn.complete({ turnId: 'second', answer: 'done' } as never)
    await w.clock.settle()

    expect(await $.classic.PermissionRequest(permEvent({ tool_use_id: 'toolu_skipped' }) as never)).toEqual({})
    expect(w.requests.filter(r => r.url.endsWith('/permission'))).toEqual([])

    const polls = w.requests.filter(r => r.url.endsWith('/poll'))
    expect(polls.length).toBe(2)
    expect(polls[1]?.body).toMatchObject({ classic_passed_over: true })
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_restored', agent_id: 'sub-1' } as never)
    expect(w.requests[2]?.body.classic_passed_over).toBeUndefined()
    expect(await $.classic.PermissionRequest(permEvent({ tool_use_id: 'toolu_restored' }) as never)).toEqual({
      decision: { behavior: 'allow' },
    })
  })

  test('keeps classic permission bridging when classic.PreToolUse reaches the plugin', async ($, on) => {
    const w = world(
      on,
      [
        { status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } },
        { status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } },
      ],
      { HOME: '/home/me' },
      {
        stepToolUses: [{ tool_use_id: 'toolu_present', tool: 'Bash', input: { command: 'echo present' } }],
        onPermission: () => ({
          status: 200,
          body: {
            action: 'decide',
            decision: {
              behavior: 'allow',
              updatedInput: { command: 'echo present' },
            },
          },
        }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    await $.turn.start({ text: 'run a tool', turnId: 'turn-present' } as never)
    const step = $.turn.step({ turnId: 'turn-present', index: 0, model: 'claude-sonnet-5-5', messageCount: 1 })
    while (!(await step.next()).done) {
      // drain the step
    }
    await $.tool.call({
      tool: 'Bash',
      tool_use_id: 'toolu_present',
      command: 'echo present',
      description: 'print present',
    } as never)
    await $.turn.complete({ turnId: 'turn-present', answer: 'done' } as never)

    await w.clock.advance(60_000)
    await w.clock.settle()

    const polls = w.requests.filter(r => r.url.endsWith('/poll'))
    expect(polls.length).toBe(2)
    expect(polls[1]?.body.classic_passed_over).toBeUndefined()

    const out = await $.classic.PermissionRequest(
      permEvent({ tool_use_id: 'toolu_present', tool_input: { command: 'echo present', description: 'print present' } }) as never,
    )
    expect(out).toEqual({
      decision: {
        behavior: 'allow',
        updatedInput: { command: 'echo present' },
      },
    })
    expect(w.requests.filter(r => r.url.endsWith('/permission')).length).toBe(1)
  })

  test('pairs flat PreToolUse tool_use_id, renews long polls with stable req_id, and returns phone allow/deny decisions', async ($, on) => {
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        onPermission: (_body, call) => {
          if (call < 3) return { status: 200, body: { action: 'renew' } }
          return {
            status: 200,
            body: {
              action: 'decide',
              decision: {
                behavior: 'allow',
                updatedInput: { command: 'echo hello', description: 'print greeting' },
                updatedPermissions: [{ type: 'addRules', rules: [{ toolName: 'Bash' }], behavior: 'allow', destination: 'session' }],
              },
            },
          }
        },
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    // Flat PreToolUse structure from Claude Code 2.1.330 with different key order than PermissionRequest.
    await $.tool.call({
      tool: 'Bash',
      tool_use_id: 'toolu_bash_1',
      description: 'print greeting',
      command: 'echo hello',
    } as never)

    const out = await $.classic.PermissionRequest(permEvent() as never)
    expect(out).toEqual({
      decision: {
        behavior: 'allow',
        updatedInput: { command: 'echo hello', description: 'print greeting' },
        updatedPermissions: [{ type: 'addRules', rules: [{ toolName: 'Bash' }], behavior: 'allow', destination: 'session' }],
      },
    })

    const permReqs = w.requests.filter(r => r.url.endsWith('/permission'))
    expect(permReqs.length).toBe(3)
    const reqId = permReqs[0]?.body.req_id
    expect(typeof reqId).toBe('string')
    expect(permReqs.every(r => r.body.req_id === reqId)).toBe(true)
    expect(permReqs[0]?.body.tool_use_id).toBe('toolu_bash_1')
    expect(permReqs[0]?.body.wait_ms).toBe(25_000)

    // Subsequent PostToolUse for the already-decided tool does not call /permission-done.
    await $.classic.PostToolUse({ tool_use_id: 'toolu_bash_1', tool_name: 'Bash', tool_input: { command: 'echo hello' } } as never)
    expect(w.requests.filter(r => r.url.endsWith('/permission-done'))).toEqual([])
  })

  test('lets a fast local hook decide during the grace window with zero /permission calls', async ($, on) => {
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        corePermission: () => ({ decision: { behavior: 'allow' } }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    const out = await $.classic.PermissionRequest(permEvent() as never)
    expect(out).toEqual({ decision: { behavior: 'allow' } })
    expect(w.requests.filter(r => r.url.endsWith('/permission'))).toEqual([])
  })

  test('races a slow local hook against /permission and withdraws the card if the local hook later decides', async ($, on) => {
    let finishCore!: (val: unknown) => void
    let releasePerm!: (ans: Answer) => void
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        corePermission: () =>
          new Promise(resolve => {
            finishCore = resolve
          }),
        onPermission: () =>
          new Promise<Answer>(resolve => {
            releasePerm = resolve
          }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_slow', command: 'echo hello', description: 'print greeting' } as never)
    const permP = $.classic.PermissionRequest(permEvent() as never)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/permission')).length).toBe(0)

    await w.clock.advance(999)
    expect(w.requests.filter(r => r.url.endsWith('/permission')).length).toBe(0)
    await w.clock.advance(1)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/permission')).length).toBe(1)

    // Slow local hook decides before the phone answers.
    finishCore({ decision: { behavior: 'allow' } })
    const out = await permP
    await w.clock.settle()
    releasePerm({ status: 200, body: { action: 'passthrough' } })

    expect(out).toEqual({ decision: { behavior: 'allow' } })
    const dones = w.requests.filter(r => r.url.endsWith('/permission-done'))
    expect(dones.length).toBe(1)
    expect(dones[0]?.body.tool_use_id).toBe('toolu_slow')
    expect(dones[0]?.body.reason).toBe('local_hook')
  })

  test('withdraws the card immediately via /permission-done when computer answers first (PostToolUse) and isolates concurrent requests', async ($, on) => {
    const pending = new Map<string, (ans: Answer) => void>()
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        onPermission: body =>
          new Promise<Answer>(resolve => {
            pending.set(String(body.tool_use_id), resolve)
          }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    // Two concurrent distinct commands (Also waiting) each pair their exact tool_use_id.
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_first', command: 'echo one', description: 'first' } as never)
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_second', command: 'echo two', description: 'second' } as never)

    const p1 = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo one', description: 'first' } }) as never)
    const p2 = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo two', description: 'second' } }) as never)
    await w.clock.settle()
    expect(pending.has('toolu_first')).toBe(true)
    expect(pending.has('toolu_second')).toBe(true)

    // Computer allows toolu_first -> PostToolUse cancels only toolu_first.
    await $.classic.PostToolUse({ session_id: SESSION, tool_use_id: 'toolu_first', tool_name: 'Bash', tool_input: { command: 'echo one', description: 'first' } } as never)
    expect(await p1).toEqual({})
    await w.clock.settle()
    const dones = w.requests.filter(r => r.url.endsWith('/permission-done'))
    expect(dones.length).toBe(1)
    expect(dones[0]?.body.tool_use_id).toBe('toolu_first')
    expect(dones[0]?.body.reason).toBe('post_tool_use')

    // Phone denies toolu_second while it is still active.
    pending.get('toolu_second')?.({
      status: 200,
      body: { action: 'decide', decision: { behavior: 'deny', message: 'denied from phone', interrupt: true } },
    })
    pending.get('toolu_first')?.({ status: 200, body: { action: 'passthrough' } })
    expect(await p2).toEqual({
      decision: { behavior: 'deny', message: 'denied from phone', interrupt: true },
    })
  })

  test('does not guess tool_use_id for ambiguous concurrent identical calls and isolates PreToolUse by agent_id', async ($, on) => {
    const pending: { body: Record<string, unknown>; resolve: (ans: Answer) => void }[] = []
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        onPermission: body =>
          new Promise<Answer>(resolve => {
            pending.push({ body, resolve })
          }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    // Two overlapping identical calls on the same main agent -> ambiguous: leave tool_use_id unset rather than guessing.
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_dup_1', command: 'echo same' } as never)
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_dup_2', command: 'echo same' } as never)
    // Identical command on a distinct subagent stays isolated and keeps its exact tool_use_id.
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_sub_same', agent_id: 'sub-a', command: 'echo same' } as never)

    const p1 = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo same' } }) as never)
    const p2 = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo same' } }) as never)
    const pSub = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo same' }, agent_id: 'sub-a' }) as never)
    await w.clock.settle()

    expect(pending.length).toBe(3)
    expect(pending[0]?.body.tool_use_id).toBe(undefined)
    expect(pending[1]?.body.tool_use_id).toBe(undefined)
    expect(pending[2]?.body.tool_use_id).toBe('toolu_sub_same')

    // Completing toolu_dup_1 must NOT withdraw either ambiguous main card via fallback guessing.
    await $.classic.PostToolUse({ session_id: SESSION, tool_use_id: 'toolu_dup_1', tool_name: 'Bash', tool_input: { command: 'echo same' } } as never)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/permission-done'))).toEqual([])

    // Phone approves p1 first (removing p1 from activePerms so only p2 remains), then PostToolUse fires for call 1:
    // because p2 is marked ambiguous, handleToolDone must NOT mis-withdraw p2 by toolKey fallback!
    pending[0]?.resolve({ status: 200, body: { action: 'decide', decision: { behavior: 'allow', updatedInput: { command: 'echo same' } } } })
    expect(await p1).toEqual({ decision: { behavior: 'allow', updatedInput: { command: 'echo same' } } })
    await $.classic.PostToolUse({ session_id: SESSION, tool_use_id: 'toolu_dup_1', tool_name: 'Bash', tool_input: { command: 'echo same' } } as never)
    await w.clock.settle()
    expect(w.requests.filter(r => r.url.endsWith('/permission-done'))).toEqual([])

    // Completing toolu_sub_same cancels ONLY the subagent card.
    await $.classic.PostToolUse({ session_id: SESSION, tool_use_id: 'toolu_sub_same', agent_id: 'sub-a', tool_name: 'Bash', tool_input: { command: 'echo same' } } as never)
    expect(await pSub).toEqual({})
    await w.clock.settle()
    const dones = w.requests.filter(r => r.url.endsWith('/permission-done'))
    expect(dones.length).toBe(1)
    expect(dones[0]?.body.tool_use_id).toBe('toolu_sub_same')

    // p2 is still alive and can still be approved from the phone.
    pending[1]?.resolve({ status: 200, body: { action: 'decide', decision: { behavior: 'allow', updatedInput: { command: 'echo same' } } } })
    pending[2]?.resolve({ status: 200, body: { action: 'passthrough' } })
    expect(await p2).toEqual({ decision: { behavior: 'allow', updatedInput: { command: 'echo same' } } })
  })

  test('retains a 2-minute reconnect window for already-registered requests during node restarts and keeps socket path for /permission-done', async ($, on) => {
    let calls = 0
    const w = world(
      on,
      [
        { status: 200, body: { messages: [], permissions: true, retry_ms: 1_000 } },
        { fail: true },
      ],
      { HOME: '/home/me' },
      {
        onPermission: () => {
          calls++
          if (calls === 1) return { status: 200, body: { action: 'renew' } }
          if (calls <= 12) return { fail: true } // 11 transient failures (~11 s node restart)
          return { status: 200, body: { action: 'decide', decision: { behavior: 'allow', updatedInput: { command: 'echo survive' } } } }
        },
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    const permP = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo survive' } }) as never)
    await w.clock.settle()
    // Advance across 11 seconds of node restart (> initial 3-error limit, well under 2-minute reconnect window).
    for (let i = 0; i < 12; i++) {
      await w.clock.advance(1_000)
      await w.clock.settle()
    }
    expect(await permP).toEqual({
      decision: { behavior: 'allow', updatedInput: { command: 'echo survive' } },
    })
    expect(calls).toBe(13)
  })

  test('still delivers /permission-done using the request socket after /poll revokes authorization', async ($, on) => {
    let releasePerm!: (ans: Answer) => void
    const w = world(
      on,
      [
        { status: 200, body: { messages: [], permissions: true, retry_ms: 100 } },
        { status: 200, body: { permissions: false, retry_ms: 60_000 } },
      ],
      { HOME: '/home/me' },
      {
        onPermission: () =>
          new Promise<Answer>(resolve => {
            releasePerm = resolve
          }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_offline_poll', command: 'echo hi' } as never)
    const permP = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo hi' } }) as never)
    await w.clock.settle()

    await w.clock.advance(100)
    await w.clock.settle()

    // Computer answers -> PostToolUse must still send /permission-done to the request's captured socketPath.
    await $.classic.PostToolUse({ session_id: SESSION, tool_use_id: 'toolu_offline_poll', tool_name: 'Bash', tool_input: { command: 'echo hi' } } as never)
    expect(await permP).toEqual({})
    releasePerm({ status: 200, body: { action: 'passthrough' } })
    await w.clock.settle()

    const dones = w.requests.filter(r => r.url.endsWith('/permission-done'))
    expect(dones.length).toBe(1)
    expect(dones[0]?.socketPath).toBe('/home/me/.persona/node.sock')
    expect(dones[0]?.body.tool_use_id).toBe('toolu_offline_poll')
  })

  test('falls back to passthrough when a connected request stays disconnected for the full 2-minute reconnect window', async ($, on) => {
    let calls = 0
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        onPermission: () => {
          calls++
          if (calls === 1) return { status: 200, body: { action: 'renew' } }
          return { fail: true }
        },
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    const permP = $.classic.PermissionRequest(permEvent() as never)
    await w.clock.settle()
    for (let i = 0; i < 121; i++) {
      await w.clock.advance(1_000)
      await w.clock.settle()
    }
    expect(await permP).toEqual({})
    expect(calls).toBeGreaterThanOrEqual(120)
  })

  test('cancels pending main-turn requests on turn.complete without cancelling an active subagent request', async ($, on) => {
    const pending = new Map<string, (ans: Answer) => void>()
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        onPermission: body =>
          new Promise<Answer>(resolve => {
            pending.set(String(body.tool_use_id), resolve)
          }),
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_main', command: 'echo main' } as never)
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_sub', agent_id: 'sub-1', command: 'echo sub' } as never)
    const pMain = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo main' } }) as never)
    const pSub = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo sub' }, agent_id: 'sub-1' }) as never)
    await w.clock.settle()

    await $.turn.complete({ turnId: 'turn-1', answer: 'done' } as never)
    expect(await pMain).toEqual({})
    await w.clock.settle()

    const dones = w.requests.filter(r => r.url.endsWith('/permission-done'))
    expect(dones.length).toBe(1)
    expect(dones[0]?.body.reason).toBe('turn_complete')
    expect(Array.isArray(dones[0]?.body.req_ids)).toBe(true)
    expect((dones[0]?.body.req_ids as string[]).length).toBe(1)

    // Subagent request is unaffected and can still be approved from the phone.
    pending.get('toolu_sub')?.({
      status: 200,
      body: { action: 'decide', decision: { behavior: 'allow', updatedInput: { command: 'echo sub' } } },
    })
    pending.get('toolu_main')?.({ status: 200, body: { action: 'passthrough' } })
    expect(await pSub).toEqual({
      decision: { behavior: 'allow', updatedInput: { command: 'echo sub' } },
    })
  })

  test('withdraws card on PermissionDenied and bridges AskUserQuestion and ExitPlanMode decisions', async ($, on) => {
    let releaseDenied!: (ans: Answer) => void
    const w = world(
      on,
      [{ status: 200, body: { messages: [], permissions: true, retry_ms: 60_000 } }],
      { HOME: '/home/me' },
      {
        onPermission: body => {
          if (body.tool_name === 'AskUserQuestion') {
            return {
              status: 200,
              body: {
                action: 'decide',
                decision: {
                  behavior: 'allow',
                  updatedInput: { ...(body.tool_input as Record<string, unknown>), answers: { 'Color?': 'Crimson' } },
                },
              },
            }
          }
          if (body.tool_name === 'ExitPlanMode') {
            return {
              status: 200,
              body: {
                action: 'decide',
                decision: {
                  behavior: 'allow',
                  updatedInput: body.tool_input as Record<string, unknown>,
                  updatedPermissions: [{ type: 'setMode', mode: 'acceptEdits', destination: 'session' }],
                },
              },
            }
          }
          return new Promise<Answer>(resolve => {
            releaseDenied = resolve
          })
        },
      },
    )
    await $.session.start(start)
    await w.clock.settle()

    // AskUserQuestion allow + updatedInput.answers.
    await $.tool.call({ tool: 'AskUserQuestion', tool_use_id: 'toolu_ask', questions: [{ question: 'Color?' }] } as never)
    const askOut = await $.classic.PermissionRequest(
      permEvent({ tool_name: 'AskUserQuestion', tool_input: { questions: [{ question: 'Color?' }] } }) as never,
    )
    expect(askOut).toEqual({
      decision: {
        behavior: 'allow',
        updatedInput: { questions: [{ question: 'Color?' }], answers: { 'Color?': 'Crimson' } },
      },
    })

    // ExitPlanMode allow + updatedInput + setMode.
    const planOut = await $.classic.PermissionRequest(
      permEvent({ tool_name: 'ExitPlanMode', tool_input: { plan: 'Step 1' } }) as never,
    )
    expect(planOut).toEqual({
      decision: {
        behavior: 'allow',
        updatedInput: { plan: 'Step 1' },
        updatedPermissions: [{ type: 'setMode', mode: 'acceptEdits', destination: 'session' }],
      },
    })

    // PermissionDenied cancels active request and sends /permission-done.
    await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_denied', command: 'rm -rf /' } as never)
    const deniedP = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'rm -rf /' } }) as never)
    await w.clock.settle()
    await $.classic.PermissionDenied({ session_id: SESSION, tool_use_id: 'toolu_denied', tool_name: 'Bash' } as never)
    expect(await deniedP).toEqual({})
    releaseDenied({ status: 200, body: { action: 'passthrough' } })
    await w.clock.settle()
    const dones = w.requests.filter(r => r.url.endsWith('/permission-done'))
    expect(dones.length).toBe(1)
    expect(dones[0]?.body.tool_use_id).toBe('toolu_denied')
    expect(dones[0]?.body.reason).toBe('permission_denied')
  })

  test('retries a new permission request during a poll outage and expires the cached authorization after two minutes', async ($, on) => {
    const w = world(
      on,
      [{ status: 200, body: { permissions: true, retry_ms: 1 } }, { fail: true }],
      { HOME: '/home/me' },
      {
        onPermission: (_body, call) => call <= 3
          ? { fail: true }
          : { status: 200, body: { action: 'decide', decision: { behavior: 'allow' } } },
      },
    )
    await $.session.start(start)
    await w.clock.settle()
    await w.clock.advance(1)

    const permP = $.classic.PermissionRequest(permEvent() as never)
    await w.clock.settle()
    await w.clock.advance(1_000)
    await w.clock.settle()
    await w.clock.advance(1_000)
    await w.clock.settle()
    await w.clock.advance(1_000)

    expect(await permP).toEqual({ decision: { behavior: 'allow' } })
    const calls = () => w.requests.filter(r => r.url.endsWith('/permission'))
    expect(calls().length).toBe(4)
    expect(new Set(calls().map(r => r.body.req_id)).size).toBe(1)
    await w.clock.advance(116_999)
    expect(await $.classic.PermissionRequest(permEvent() as never)).toEqual({})
    expect(calls().length).toBe(4)
  })

  test('cancels active permission waits and notifies /permission-done on session.end (terminal and /clear)', async ($, on) => {
    let releasePerm1: ((a: Answer) => void) | undefined
    let releasePerm2: ((a: Answer) => void) | undefined
    let permCall = 0
    const w = world(
      on,
      [
        { status: 200, body: { permissions: true, retry_ms: 1 } },
        { status: 200, body: { permissions: true, retry_ms: 1 } },
      ],
      { HOME: '/home/me' },
      {
        onPermission: () => {
          permCall++
          return new Promise<Answer>(resolve => {
            if (permCall === 1) releasePerm1 = resolve
            else releasePerm2 = resolve
          })
        },
      },
    )
    const sessionEnd = ($.session as unknown as { end?: (e: Record<string, unknown>) => Promise<unknown> }).end
    try {
      await $.session.start(start)
      await w.clock.settle()

      // /clear ends the current session: active permission waits for that session must cancel and withdraw their cards.
      const perm1 = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo clear' } }) as never)
      let perm1Settled = false
      void perm1.then(() => {
        perm1Settled = true
      })
      await w.clock.settle()
      const firstPermReq = w.requests.find(r => r.url.endsWith('/permission'))
      expect(firstPermReq).toBeDefined()

      await sessionEnd?.call($.session, { reason: 'clear', sessionId: SESSION })
      await w.clock.settle()

      expect(perm1Settled).toBe(true)
      expect(await perm1).toEqual({})
      const clearDones = w.requests.filter(r => r.url.endsWith('/permission-done'))
      expect(clearDones).toHaveLength(1)
      expect(clearDones[0]?.body).toEqual({
        session_id: SESSION,
        req_ids: [firstPermReq?.body.req_id],
        reason: 'session_end',
      })

      // After the surviving poll loop re-authorizes permissions, a terminal session.end must cancel all active waits.
      await w.clock.advance(1)
      await w.clock.settle()
      const perm2 = $.classic.PermissionRequest(permEvent({ tool_input: { command: 'echo exit' } }) as never)
      let perm2Settled = false
      void perm2.then(() => {
        perm2Settled = true
      })
      await w.clock.settle()
      const secondPermReq = w.requests.filter(r => r.url.endsWith('/permission'))[1]
      expect(secondPermReq).toBeDefined()

      await sessionEnd?.call($.session, { reason: 'other', sessionId: SESSION, resume: { id: SESSION } })
      await w.clock.settle()

      expect(perm2Settled).toBe(true)
      expect(await perm2).toEqual({})
      const allDones = w.requests.filter(r => r.url.endsWith('/permission-done'))
      expect(allDones).toHaveLength(2)
      expect(allDones[1]?.body).toEqual({
        session_id: SESSION,
        req_ids: [secondPermReq?.body.req_id],
        reason: 'session_end',
      })
    } finally {
      releasePerm1?.({ status: 200, body: { action: 'passthrough' } })
      releasePerm2?.({ status: 200, body: { action: 'passthrough' } })
      await w.clock.settle()
    }
  })

  test('does not stall the poll loop with backoff when a superseded long poll fails or is refused after wakePoll', async ($, on) => {
    const held: { waitMs: number; resolve: (ans: Answer) => void }[] = []
    const pollCalls: { waitMs: number; classicPassedOver: unknown }[] = []
    let longPollCount = 0
    const w = world(
      on,
      [],
      { HOME: '/home/me' },
      {
        stepToolUses: [{ tool_use_id: 'toolu_wake', tool: 'Bash', input: { command: 'echo hi' } }],
        onPoll: async e => {
          const rawBody = typeof e.init?.body === 'string' ? e.init.body : '{}'
          const body = JSON.parse(rawBody) as Record<string, unknown>
          const waitMs = Number(body.wait_ms ?? 0)
          pollCalls.push({ waitMs, classicPassedOver: body.classic_passed_over })
          if (waitMs === 1) {
            return { status: 200, body: { messages: [], permissions: body.classic_passed_over !== true } }
          }
          longPollCount++
          if (longPollCount <= 2) {
            return new Promise<Answer>(resolve => {
              held.push({ waitMs, resolve })
            })
          }
          if (longPollCount === 3) {
            return {
              status: 200,
              body: {
                messages: [{ id: 'm-fast', text: 'immediate after wake', deadline_ms: 99_000 }],
                permissions: true,
                retry_ms: 60_000,
              },
            }
          }
          return { status: 200, body: { messages: [], retry_ms: 60_000 } }
        },
      },
    )
    const sessionEnd = ($.session as unknown as { end?: (e: Record<string, unknown>) => Promise<unknown> }).end
    try {
      await $.session.start(start)
      await w.clock.settle()
      expect(longPollCount).toBe(1)

      // Trigger classicHooks.passedOver so wakePoll() issues a fresh wait_ms:1 poll while long poll #1 is still in flight.
      for (const turnId of ['t-miss-1', 't-miss-2']) {
        await $.turn.start({ text: 'run', turnId } as never)
        const step = $.turn.step({ turnId, index: 0, model: 'claude-sonnet-5-5', messageCount: 1 })
        while (!(await step.next()).done) { /* drain */ }
        await $.turn.complete({ turnId, answer: 'done' } as never)
      }
      await w.clock.settle()
      expect(pollCalls.filter(c => c.waitMs === 1)).toHaveLength(1)

      // Superseded long poll #1 resolves with 403 refused (300 s retry_ms): must NOT stall the main loop.
      held.shift()?.resolve({ status: 403, body: { error: 'stale', retry_ms: 300_000 } })
      await w.clock.settle()
      expect(longPollCount).toBe(2)

      // Restore classic hooks so wakePoll() issues another wait_ms:1 poll while long poll #2 is in flight.
      await $.tool.call({ tool: 'Bash', tool_use_id: 'toolu_restore', command: 'echo ok' } as never)
      await w.clock.settle()
      expect(pollCalls.filter(c => c.waitMs === 1)).toHaveLength(2)

      // Superseded long poll #2 fails with a transport error: must NOT trigger backoff sleep; long poll #3 runs immediately.
      held.shift()?.resolve({ fail: true })
      await w.clock.settle()
      expect(longPollCount).toBe(3)
      expect(w.submitted).toEqual([
        { text: 'immediate after wake', origin: { kind: 'plugin', name: 'persona', asUser: true } },
      ])
    } finally {
      await sessionEnd?.call($.session, { reason: 'other', sessionId: SESSION, resume: { id: SESSION } })
      while (held.length > 0) held.shift()?.resolve({ status: 200, body: { messages: [] } })
      await w.clock.settle()
    }
  })
})

describe('protocol helpers', () => {
  test('socket path', () => {
    expect(socketPath('/home/me', undefined)).toBe('/home/me/.persona/node.sock')
    expect(socketPath('/home/me', '~')).toBe('/home/me/node.sock')
    expect(socketPath('/home/me', '~/state')).toBe('/home/me/state/node.sock')
    expect(socketPath('/home/me', '/srv/persona')).toBe('/srv/persona/node.sock')
    expect(socketPath('C:\\Users\\me', undefined)).toBe('C:\\Users\\me\\.persona\\run\\sock\\node.sock')
    expect(socketPath('C:\\Users\\me', 'D:\\persona')).toBe('D:\\persona\\run\\sock\\node.sock')
    expect(legacySocketPath('/home/me', undefined)).toBe(undefined)
    expect(legacySocketPath('C:\\Users\\me', undefined)).toBe('C:\\Users\\me\\.persona\\node.sock')
    expect(legacySocketPath('C:\\Users\\me', 'D:\\persona')).toBe('D:\\persona\\node.sock')
    expect(socketPaths('/home/me', undefined)).toEqual(['/home/me/.persona/node.sock'])
    expect(socketPaths('C:\\Users\\me', undefined)).toEqual([
      'C:\\Users\\me\\.persona\\run\\sock\\node.sock',
      'C:\\Users\\me\\.persona\\node.sock',
    ])
    expect(socketPath(undefined, '/srv/persona')).toBe(undefined)
    expect(homeDir('C:\\Users\\me', '/c/Users/me')).toBe('C:\\Users\\me')
    expect(homeDir(undefined, '/Users/me')).toBe('/Users/me')
  })

  test('poll answers and override helpers', () => {
    expect(readPoll(200, '{"messages":[{"id":"a","text":"hi","deadline_ms":5}],"interrupt":{"id":"i1","deadline_ms":9},"settings":{"id":"s1","model":"opus","effort":"high"},"permissions":true,"retry_ms":10}')).toEqual({
      kind: 'messages',
      messages: [{ id: 'a', text: 'hi', deadlineMs: 5 }],
      interrupt: { id: 'i1', deadlineMs: 9 },
      settings: { id: 's1', model: 'opus', effort: 'high' },
      permissions: true,
      retryMs: 10,
    })
    expect(readPoll(200, '{"messages":[],"settings":{"id":"s2","model":"-bad"}}')).toEqual({
      kind: 'messages',
      messages: [],
      permissions: false,
      retryMs: 0,
    })
    const ov = mergeOverride(undefined, SESSION, { id: 's1', model: 'opus', effort: 'auto' }, 'claude-sonnet-5-5')
    expect(applyStepOverride({ model: 'claude-sonnet-5-5', effort: 'medium' }, ov, SESSION, 'claude-sonnet-5-5').step).toEqual({
      model: 'opus',
    })
    expect(readPoll(200, 'not json')).toEqual({ kind: 'unavailable' })
    expect(readPoll(404, '')).toEqual({ kind: 'unavailable' })
    expect(readPoll(403, '{}')).toEqual({ kind: 'refused', retryMs: 60_000 })
    expect(verdict({ id: 'a', text: 'x'.repeat(200_001), deadlineMs: 10 }, 0)).toBe('invalid')
    expect(nextBackoff(0)).toBe(2_000)
    expect(nextBackoff(40_000)).toBe(60_000)
  })

  test('permission helpers and PreToolUse FIFO cache', () => {
    expect(readPermissionAnswer(200, '{"action":"renew"}')).toEqual({ action: 'renew' })
    expect(readPermissionAnswer(200, '{"action":"passthrough"}')).toEqual({ action: 'passthrough' })
    expect(readPermissionAnswer(403, '{}')).toEqual({ action: 'refused' })
    expect(readPermissionAnswer(404, '{}')).toEqual({ action: 'passthrough' })
    expect(readPermissionAnswer(500, '')).toEqual({ action: 'unavailable' })
    expect(readPermissionAnswer(200, '{"action":"decide","decision":{"behavior":"allow","updatedInput":{"a":1}}}')).toEqual({
      action: 'decide',
      decision: { behavior: 'allow', updatedInput: { a: 1 } },
    })
    expect(readPermissionAnswer(200, '{"action":"decide","decision":{"behavior":"deny","message":"no","interrupt":true}}')).toEqual({
      action: 'decide',
      decision: { behavior: 'deny', message: 'no', interrupt: true },
    })
    expect(hasPermissionDecision({ decision: { behavior: 'allow' } })).toBe(true)
    expect(hasPermissionDecision({})).toBe(false)
    expect(canonicalJson({ b: 2, a: 1 })).toBe('{"a":1,"b":2}')

    expect(extractPreToolUse({ tool: 'Bash', tool_use_id: 't1', agent_id: 'sub-1', command: 'ls' })).toEqual({
      agentId: 'sub-1',
      toolName: 'Bash',
      toolUseId: 't1',
      toolInput: { command: 'ls' },
    })
    const cache = createPreToolCache()
    // Sequential identical calls pair cleanly once the first completes.
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't1', command: 'ls' })
    expect(takePreTool(cache, 'Bash', { command: 'ls' })).toEqual({ id: 't1', ambiguous: false })
    markToolCompleted(cache, 't1')
    expect(isToolCompleted(cache, 't1')).toBe(true)
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't2', command: 'ls' })
    expect(takePreTool(cache, 'Bash', { command: 'ls' })).toEqual({ id: 't2', ambiguous: false })

    // Concurrent identical calls on the same agent mark ambiguous and refuse to guess.
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't3', command: 'pwd' })
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't4', command: 'pwd' })
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't_sub', agent_id: 'sub-1', command: 'pwd' })
    expect(takePreTool(cache, 'Bash', { command: 'pwd' })).toEqual({ id: '', ambiguous: true })
    expect(takePreTool(cache, 'Bash', { command: 'pwd' }, 'sub-1')).toEqual({ id: 't_sub', ambiguous: false })
    clearAgentPreTools(cache, '')
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't5', command: 'pwd' })
    expect(takePreTool(cache, 'Bash', { command: 'pwd' })).toEqual({ id: 't5', ambiguous: false })
  })

  test('classic hook observation', () => {
    const hookless = { toolUses: ['View', 'GlobTool', 'GrepTool', 'ToolSearch'].map(tool => ({ tool })) }
    let observed = createClassicHookObservation()
    observed = noteTurnStepToolUses(observed, undefined, { toolUses: [1, 2] })
    expect(observed.toolUses).toBe(2)
    observed = finishClassicTurn(observed)
    expect(observed.passedOver).toBe(false)
    observed = finishClassicTurn(noteTurnStepToolUses(observed, undefined, hookless))
    expect(observed.consecutivePassedOver).toBe(0)
    observed = finishClassicTurn(noteTurnStepToolUses(observed, undefined, { toolUses: [1] }))
    expect(observed.passedOver).toBe(false)
    observed = finishClassicTurn(noteTurnStepToolUses(observed, undefined, { toolUses: [1] }))
    expect(observed.passedOver).toBe(true)
    expect(observed.toolUses).toBe(0)

    let present = observed
    present = noteTurnStepToolUses(present, undefined, { toolUses: [1] })
    present = noteClassicPreToolUse(present, { tool_use_id: 't1' })
    expect(present).toMatchObject({ passedOver: false, consecutivePassedOver: 0 })
    present = finishClassicTurn(present)
    expect(present.passedOver).toBe(false)

    let subagent = createClassicHookObservation()
    subagent = noteTurnStepToolUses(subagent, 'sub-1', { toolUses: [1] })
    subagent = noteClassicPreToolUse(subagent, { tool_use_id: 't2', agent_id: 'sub-1' })
    subagent = finishClassicTurn(subagent)
    expect(subagent.passedOver).toBe(false)
  })
})
