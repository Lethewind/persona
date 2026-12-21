import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { buildReadonlyAgyArgs, isReadonlyDeniedTool } from '../lib/inbox-policy.js'
import { toPersonaId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { createSessionStateStore } from '../lib/session-state.js'

const FAKE = fileURLToPath(new URL('./fake-acp-cancel.mjs', import.meta.url))
const SESSION = '0c7d2c4e-5b1a-4f3e-9a6d-2f8b1c3d4e5f'
const SLOW = 15_000

function received(record) {
  return readFileSync(record, 'utf8').split('\n').slice(0, -1).filter(Boolean).map((line) => JSON.parse(line))
}

function permissionAnswers(record) {
  return received(record).filter((m) => typeof m.id === 'string' && m.id.startsWith('perm-') && 'result' in m)
}

function promptWithPermission(toolCall) {
  return `ask-shape ${JSON.stringify(toolCall)}`
}

async function setupRoRuntime(t, { features = ['prefer_running', 'input', 'enforce_readonly', 'assistant_command_gate'], readonlySandbox, settingsJson, remoteAgent = false, resolve } = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-ro-'))
  const record = join(dir, 'record.jsonl')
  writeFileSync(record, '')
  const home = join(dir, 'home')
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const work = join(dir, 'work')
  const roTmp = join(dir, 'ro-tmp')
  const binDir = join(dir, 'bin')
  mkdirSync(agyDir, { recursive: true })
  mkdirSync(work, { recursive: true })
  mkdirSync(roTmp, { recursive: true })
  mkdirSync(binDir, { recursive: true })

  // Fake sandbox wrapper executable that records it ran and execs the wrapped binary.
  const sandboxWrapper = join(binDir, 'fake-sandbox')
  writeFileSync(sandboxWrapper, '#!/bin/sh\nshift\nexec "$@"\n')
  chmodSync(sandboxWrapper, 0o755)
  const effectiveSandbox = readonlySandbox ?? [sandboxWrapper, 'profile']

  if (settingsJson) {
    writeFileSync(join(agyDir, 'settings.json'), JSON.stringify(settingsJson))
  }
  const fakeBin = join(dir, 'fake-agy')
  writeFileSync(fakeBin, `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(FAKE)} "$@"\n`)
  chmodSync(fakeBin, 0o755)
  t.after(() => {
    for (const m of received(record)) {
      if (m.started) {
        try { process.kill(m.started, 'SIGKILL') } catch {}
      }
    }
    rmSync(dir, { recursive: true, force: true })
  })

  const n = await startFakeNode(t, {
    features,
    readonlySandbox: effectiveSandbox,
  })
  if (resolve) n.resolve = resolve
  const rt = createAgyRuntime({
    runtime: remoteAgent ? 'remote-agy' : 'agy',
    prefix: remoteAgent ? 'remote-agy-' : undefined,
    remoteAgent,
    socketPath: n.path,
    home,
    agyDir,
    agyBin: fakeBin,
    agyArgs: ['--dangerously-skip-permissions', '--record', record],
    env: { HOME: home, FAKE_ACP_RECORD: record, PERSONA_AGY_SHARED_MAX: '4' },
    retryMs: 20,
    idleCheckMs: 20,
    catalogEveryMs: 0,
    usageWindowsEveryMs: 0,
    listDays: 3650,
  })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('runtime hello completed', () => n.hellos > 0, SLOW)
  return { dir, record, home, agyDir, work, roTmp, sandboxWrapper, effectiveSandbox, n, rt }
}

test('buildReadonlyAgyArgs strips bypass flags, restricts allow rules, and denies writes + external terminal', () => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-ro-args-'))
  try {
    const home = join(dir, 'home')
    const agyDir = join(home, '.gemini', 'antigravity-cli')
    mkdirSync(agyDir, { recursive: true })
    writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({
      agentMode: 'bypassPermissions',
      toolPermission: 'always-proceed',
      permissions: {
        allow: ['command(*)', 'write_file(*)', 'read_file(*)', 'grep_search(*)'],
        ask: [],
        deny: [],
      },
    }))
    const args = buildReadonlyAgyArgs(['--dangerously-skip-permissions', '--settings', '/tmp/x', '--foo'], agyDir, home)
    assert.ok(!args.includes('--dangerously-skip-permissions'))
    assert.ok(args.includes('--foo'))
    const idx = args.indexOf('--settings')
    assert.ok(idx >= 0)
    const parsed = JSON.parse(args[idx + 1])
    assert.equal(parsed.toolPermission, 'request-review')
    assert.ok(parsed.permissions.allow.includes('mcp(persona/*)'))
    assert.ok(parsed.permissions.allow.includes('read_file(*)'))
    assert.ok(!parsed.permissions.allow.some((r) => /command|write_file/i.test(r)))
    assert.ok(parsed.permissions.ask.includes('command(*)'))
    assert.ok(parsed.permissions.ask.includes('write_file(*)'))
    assert.ok(parsed.permissions.deny.includes('external_terminal(*)'))
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('isReadonlyDeniedTool flags mutating and plan tools', () => {
  assert.equal(isReadonlyDeniedTool({ _meta: { toolName: 'write_to_file' }, rawInput: { TargetFile: '/tmp/a' } }, 'Write'), true)
  assert.equal(isReadonlyDeniedTool({ _meta: { toolName: 'exit_plan_mode' }, rawInput: {} }, 'ExitPlanMode'), true)
  assert.equal(isReadonlyDeniedTool({ _meta: { toolName: 'view_file' }, rawInput: { AbsolutePath: '/tmp/a' } }, 'Read'), false)
})

test('hello advertises enforce_readonly only for local companion and start validates sandbox fail-closed', async (t) => {
  const local = await setupRoRuntime(t)
  assert.equal(local.n.hello.caps.enforce_readonly, true)

  // Missing node feature refuses
  const noFeature = await setupRoRuntime(t, { features: ['prefer_running', 'input'] })
  await assert.rejects(
    noFeature.n.peer.call('session.start', { cwd: noFeature.work, enforce_readonly: true, readonly_sandbox: [noFeature.sandboxWrapper, 'p'] }),
    (err) => err?.code === 'readonly_unsupported',
  )

  // Missing or relative readonly_sandbox refuses
  await assert.rejects(
    local.n.peer.call('session.start', { cwd: local.work, enforce_readonly: true }),
    (err) => err?.code === 'readonly_unsupported',
  )
  await assert.rejects(
    local.n.peer.call('session.start', { cwd: local.work, enforce_readonly: true, readonly_sandbox: ['relative/bin'] }),
    (err) => err?.code === 'readonly_unsupported',
  )

  // Non-default permission_mode refuses
  await assert.rejects(
    local.n.peer.call('session.start', { cwd: local.work, enforce_readonly: true, readonly_sandbox: local.effectiveSandbox, permission_mode: 'bypassPermissions' }),
    (err) => err?.code === 'modes_unsupported',
  )

  // Remote agent does not advertise enforce_readonly and refuses enforce_readonly start
  const remote = await setupRoRuntime(t, { features: ['prefer_running', 'input', 'enforce_readonly', 'remote_agent'], remoteAgent: true })
  assert.equal(remote.n.hello.caps.enforce_readonly, undefined)
  await assert.rejects(
    remote.n.peer.call('session.start', { cwd: remote.work, enforce_readonly: true, readonly_sandbox: remote.effectiveSandbox }),
    (err) => err?.code === 'readonly_unsupported',
  )
})

test('enforced readonly session forces default mode, isolates ACP worker pool, blocks writes locally, and routes bash through node', async (t) => {
  const gateDecisions = []
  const { work, agyDir, n, rt, record, effectiveSandbox } = await setupRoRuntime(t, {
    settingsJson: { agentMode: 'bypassPermissions', toolPermission: 'always-proceed' },
    resolve(ix) {
      gateDecisions.push(ix)
      if (ix.kind === 'permission' && ix.tool_name === 'Bash') {
        const cmd = ix.tool_input?.command || ''
        if (/rm\s+-rf|>\s*\//.test(cmd)) {
          return { allow: false, reason: 'gate_rule', message: 'Denied mutating shell command' }
        }
        return { allow: true }
      }
      return { dismiss: true }
    },
  })

  // Start writable session first, then close and start enforced readonly session in same cwd.
  const wRes = await n.peer.call('session.start', { cwd: work, prompt: 'writable' })
  const writableAcp = rt._debugAcp(SESSION)
  assert.equal(wRes.session.session_id, toPersonaId(SESSION))
  assert.equal(writableAcp.enforceReadonly, false)
  await n.peer.call('session.interrupt', { session_id: wRes.session.session_id })

  const roRes = await n.peer.call('session.start', {
    cwd: work,
    enforce_readonly: true,
    readonly_sandbox: effectiveSandbox,
  })
  const roPid = roRes.session.session_id
  const roAcp = rt._debugAcp(SESSION)
  assert.notEqual(roAcp, writableAcp, 'enforced readonly session must not share worker with writable session')
  assert.equal(roAcp.enforceReadonly, true)
  assert.equal(roRes.session.permission_mode, undefined)
  assert.deepEqual(roRes.session.capabilities, { permission_modes: ['default'] })

  // Verify settings override was ignored (never set bypassPermissions natively for readonly start)
  const setModeCalls = received(record).filter((m) => m.method === 'session/set_mode')
  assert.equal(setModeCalls.at(-1).params.modeId, 'default')

  // Verify ACP was spawned with sandbox wrapper and restricted --settings (bypassPermissions stripped)
  const spawned = received(record).filter((m) => m.started)
  assert.equal(spawned.length, 2, 'must spawn separate worker process for enforced readonly')
  const roSpawn = spawned[1]
  assert.ok(!roSpawn.argv.includes('--dangerously-skip-permissions'))
  const roSettings = JSON.parse(roSpawn.argv[roSpawn.argv.indexOf('--settings') + 1])
  assert.equal(roSettings.toolPermission, 'request-review')

  // Verify cannot disable enforce_readonly or escalate mode via session.modes
  await assert.rejects(
    n.peer.call('session.modes', { session_id: roPid, permission_mode: 'bypassPermissions', enforce_readonly: true, readonly_sandbox: effectiveSandbox }),
    (err) => err?.code === 'modes_unsupported',
  )
  await assert.rejects(
    n.peer.call('session.send', { session_id: roPid, text: 'hi', enforce_readonly: false }),
    (err) => err?.code === 'readonly_unsupported',
  )

  async function sendPerm(toolCall) {
    const before = permissionAnswers(record).length
    await n.peer.call('session.send', {
      session_id: roPid,
      text: promptWithPermission(toolCall),
      enforce_readonly: true,
      readonly_sandbox: effectiveSandbox,
    })
    await until('permission answered', () => permissionAnswers(record).length === before + 1, SLOW)
    const answer = permissionAnswers(record).at(-1).result
    await n.peer.call('session.interrupt', { session_id: roPid })
    return answer
  }

  // 1) Write tool denied locally without asking node
  const writeAns = await sendPerm({ _meta: { toolName: 'write_to_file' }, rawInput: { TargetFile: join(work, 'x.txt'), CodeContent: 'x' } })
  assert.deepEqual(writeAns, { outcome: { outcome: 'selected', optionId: 'reject' } })
  assert.equal(gateDecisions.length, 0)

  // 2) Unknown third-party MCP denied locally without asking node
  const unknownAns = await sendPerm({ _meta: { toolName: 'mcp__github__create_issue' }, rawInput: { title: 'x' } })
  assert.deepEqual(unknownAns, { outcome: { outcome: 'selected', optionId: 'reject' } })
  assert.equal(gateDecisions.length, 0)

  // 3) Read tool allowed locally without asking node
  const readAns = await sendPerm({ _meta: { toolName: 'view_file' }, rawInput: { AbsolutePath: join(work, 'README.md') } })
  assert.deepEqual(readAns, { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.equal(gateDecisions.length, 0)

  // 4) Bash read command routed through rt.ask and allowed
  const bashAllow = await sendPerm({ _meta: { toolName: 'run_command' }, rawInput: { CommandLine: 'git status' } })
  assert.deepEqual(bashAllow, { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.equal(gateDecisions.length, 1)
  assert.equal(gateDecisions[0].enforce_readonly, true)

  // 5) Bash mutating command routed through rt.ask and denied with gate_rule
  const bashDeny = await sendPerm({ _meta: { toolName: 'run_command' }, rawInput: { CommandLine: 'rm -rf /' } })
  assert.deepEqual(bashDeny, { outcome: { outcome: 'cancelled' } })
  assert.equal(gateDecisions.length, 2)

  // Verify persistence in persona session store
  const persisted = JSON.parse(readFileSync(join(agyDir, 'brain', SESSION, '.persona-session.json'), 'utf8'))
  assert.equal(persisted.enforce_readonly, true)
})

test('darwin sandbox-exec enforces read-only on workspace while permitting agy state and TMPDIR writes', { skip: process.platform !== 'darwin' }, () => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-ro-sb-'))
  try {
    const work = join(dir, 'work')
    const agyState = join(dir, 'agy-state')
    const roTmp = join(dir, 'ro-tmp')
    mkdirSync(work, { recursive: true })
    mkdirSync(agyState, { recursive: true })
    mkdirSync(roTmp, { recursive: true })
    const realState = realpathSync(agyState)
    const realTmp = realpathSync(roTmp)

    const sbProfile = `(version 1)\n(allow default)\n(deny file-write*)\n(allow file-write-data (literal "/dev/null" "/dev/tty"))\n(allow file-write* (subpath ${JSON.stringify(realState)}))\n(allow file-write* (subpath ${JSON.stringify(realTmp)}))\n`
    const blockedTarget = join(work, 'must-not-exist.txt')
    const allowedTarget = join(realTmp, 'allowed.txt')

    const resBlocked = spawnSync('/usr/bin/sandbox-exec', [
      '-p', sbProfile,
      process.execPath, '-e', `require('fs').writeFileSync(${JSON.stringify(blockedTarget)}, 'nope')`,
    ], { encoding: 'utf8' })
    assert.notEqual(resBlocked.status, 0, 'workspace write inside darwin sandbox must fail')
    assert.equal(existsSync(blockedTarget), false)

    const resAllowed = spawnSync('/usr/bin/sandbox-exec', [
      '-p', sbProfile,
      process.execPath, '-e', `require('fs').writeFileSync(${JSON.stringify(allowedTarget)}, 'ok')`,
    ], { encoding: 'utf8' })
    assert.equal(resAllowed.status, 0, `sandbox state dir write failed: ${resAllowed.stderr}`)
    assert.equal(existsSync(allowedTarget), true)
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('listing a restored read-only session without its worker preserves the entire list', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-ro-list-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const ordinary = '22222222-3333-4444-8555-666666666666'
  const store = createSessionStateStore(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  for (const raw of [ordinary, SESSION]) {
    store.write(raw, {
      created_at: Date.now(), cwd: dir, assistant: false, awaiting_first_message: false,
      deferred: false, enforce_readonly: raw === SESSION,
    })
    const logs = join(dir, 'brain', raw, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), JSON.stringify({
      step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', source: 'MODEL',
      created_at: new Date().toISOString(), content: 'Done.',
    }) + '\n')
  }
  const node = await startFakeNode(t, { features: ['input', 'enforce_readonly'] })
  const errors = []
  const runtime = createAgyRuntime({
    home: dir, agyDir: dir, socketPath: node.path, agyBin: join(dir, 'no-worker'),
    catalogEveryMs: 0, usageWindowsEveryMs: 0, refreshMs: 0,
    log: (line) => { if (line.includes('list sessions:')) errors.push(line) },
  })
  try {
    await runtime.start()
    await node.ready
    const sessions = () => node.last('runtime.sessions')?.sessions ?? []
    await until('restored session list', () => errors.length || sessions().length === 2, SLOW)
    assert.deepEqual(errors, [])
    assert.deepEqual(sessions().map((row) => row.session_id).sort(), [SESSION, ordinary].map(toPersonaId).sort())
    assert.equal(sessions().find((row) => row.session_id === toPersonaId(SESSION)).agy_acp_active, false)
    assert.equal(store.read(SESSION).enforce_readonly, true)
  } finally {
    await runtime.stop()
  }
})
