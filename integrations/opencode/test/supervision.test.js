import { test } from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, mkdir, readFile, readdir, rm, stat, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createSupervisionStore, effectiveConfig, policyEnvironment, policyFingerprint, policyVersion, supportsSystemPrompt } from '../lib/supervision.js'

async function fixture(t, options = {}) {
  const home = await mkdtemp(join(tmpdir(), 'opencode-policy-'))
  const root = join(home, 'policy')
  const calls = []
  let version = '1.19.6', configured = true, acpVersion = version, promptCapability, extraSources = []
  const env = { OPENCODE_CONFIG_CONTENT: JSON.stringify({ instructions: ['existing-policy.md'], mcp: { unrelated: { type: 'local', command: ['fake'] } } }) }
  const store = createSupervisionStore({ home, directory: root, bin: 'fake-opencode', env,
    run: async (_, args, opts) => {
      calls.push({ args, env: opts.env })
      if (args[0] === '--version') return { stdout: version }
      const config = JSON.parse(opts.env.OPENCODE_CONFIG_CONTENT)
      const resolved = { ...config, ...(!configured ? { instructions: [] } : {}) }
      if (!version.startsWith('opencode v')) {
        assert.deepEqual(args, ['debug', 'config'])
        return { stdout: JSON.stringify(resolved) }
      }
      // 2.x lists its sources, read by a private server rather than the shared background service.
      assert.deepEqual(args, ['debug', 'config', '--standalone'])
      const { mcp, ...rest } = resolved
      const info = { ...rest, ...(mcp ? { mcp: { servers: mcp } } : {}) }
      return { stdout: JSON.stringify([{ type: 'directory', path: join(home, 'config', 'opencode') }, ...extraSources, { type: 'document', info }]) }
    },
    acpFactory: () => ({
      ensureStarted: async () => ({ capabilities: { sessionCapabilities: { systemPrompt: promptCapability } }, agentInfo: { version: acpVersion } }),
      stop: async () => calls.push({ stopped: true }),
    }), ...options,
  })
  t.after(async () => { await store.stop(); await rm(home, { recursive: true, force: true }) })
  return { home, root, store, calls, env,
    setVersion(value) { version = value }, setAcpVersion(value) { acpVersion = value },
    setConfigured(value) { configured = value }, setPromptCapability(value) { promptCapability = value },
    setExtraSources(value) { extraSources = value },
  }
}

test('capability remains absent unless pinned version, resolved instructions and ACP version all pass startup checks', async (t) => {
  const f = await fixture(t)
  assert.equal(f.store.ready, null)
  f.setVersion('1.19.7')
  assert.equal(await f.store.probe(), null)
  assert.equal(f.calls.length, 1, 'an unverified engine version starts no ACP process')
  f.setVersion('1.19.6'); f.setConfigured(false)
  assert.equal(await f.store.probe(), null)
  assert.deepEqual(await readdir(f.root), [], 'failed self-check removes its probe file')
  f.setConfigured(true); f.setAcpVersion('different-binary')
  assert.equal(await f.store.probe(), null)
  f.setAcpVersion('1.19.6')
  assert.deepEqual(await f.store.probe(), { version: '1.19.6', channel: 'config' })
  assert.deepEqual(await readdir(f.root), [], 'successful startup leaves no sentinel policy')
  f.setPromptCapability({})
  assert.deepEqual(await f.store.probe(), { version: '1.19.6', channel: 'append' })
})

test('policy and MCP configuration are private per worker and preserve user instructions; closing never deletes a sibling', async (t) => {
  const f = await fixture(t)
  const assistant = join(f.home, '.persona', 'assistant')
  await mkdir(assistant, { recursive: true })
  const agents = join(assistant, 'AGENTS.md')
  await writeFile(agents, 'shared workspace instructions')
  const first = await f.store.create('policy A'), second = await f.store.create('policy B')
  assert.notEqual(first.file, second.file)
  if (process.platform !== 'win32') {
    assert.equal((await stat(first.file)).mode & 0o777, 0o600)
    assert.equal((await stat(first.dir)).mode & 0o777, 0o700)
  }
  const route = { remoteConfig: { type: 'remote', url: 'http://127.0.0.1:12345/private', headers: { Authorization: 'Bearer fake-only' } } }
  const firstEnv = await f.store.verify(first, route)
  const firstConfig = JSON.parse(firstEnv.OPENCODE_CONFIG_CONTENT)
  assert.deepEqual(firstConfig.instructions, ['existing-policy.md', first.file])
  assert.deepEqual(firstConfig.mcp.persona, route.remoteConfig)
  assert.deepEqual(firstConfig.mcp.unrelated, JSON.parse(f.env.OPENCODE_CONFIG_CONTENT).mcp.unrelated)
  assert.equal(JSON.stringify(firstConfig).includes(second.file), false)
  assert.equal(await readFile(agents, 'utf8'), 'shared workspace instructions')
  await f.store.remove(first)
  await assert.rejects(readFile(first.file), { code: 'ENOENT' })
  assert.equal(await readFile(second.file, 'utf8'), 'policy B')
  await f.store.remove({ dir: assistant })
  assert.equal(await readFile(agents, 'utf8'), 'shared workspace instructions')
  await f.store.stop()
  await assert.rejects(readFile(second.file), { code: 'ENOENT' })
})

test('missing/replaced or oversized policies fail closed; no shared Persona policy directory is allowed', async (t) => {
  const f = await fixture(t)
  await assert.rejects(f.store.create('x'.repeat(128 * 1024 + 1)), (error) => error.code === 'assistant_supervision_runtime')
  const record = await f.store.create('original policy')
  await writeFile(record.file, 'changed policy')
  await assert.rejects(f.store.verify(record), (error) => error.code === 'assistant_supervision_runtime')
  await rm(record.file)
  await assert.rejects(f.store.verify(record))
  const unsafe = createSupervisionStore({ home: f.home, directory: join(f.home, '.persona', 'assistant', 'policies'), bin: 'fake', env: {} })
  await assert.rejects(unsafe.create('policy'), (error) => error.code === 'assistant_supervision_runtime')
})

test('supervision containment rejects ".."-prefixed directories and symlinks inside ~/.persona', async (t) => {
  const f = await fixture(t)
  const dotdot = join(f.home, '.persona', '..policies')
  const direct = createSupervisionStore({ home: f.home, directory: dotdot, bin: 'fake', env: {} })
  await assert.rejects(direct.create('policy'), (error) => error.code === 'assistant_supervision_runtime')
  await assert.rejects(stat(dotdot), { code: 'ENOENT' })

  await mkdir(dotdot, { recursive: true })
  await assert.rejects(direct.collectStale(), (error) => error.code === 'assistant_supervision_runtime')
  await assert.rejects(direct.removeForSession('native-a'), (error) => error.code === 'assistant_supervision_runtime')

  if (process.platform !== 'win32') {
    const link = join(f.home, 'policy-link')
    await symlink(dotdot, link)
    const viaLink = createSupervisionStore({ home: f.home, directory: link, bin: 'fake', env: {} })
    await assert.rejects(viaLink.create('policy'), (error) => error.code === 'assistant_supervision_runtime')
    await assert.rejects(viaLink.collectStale(), (error) => error.code === 'assistant_supervision_runtime')
  }

  const sibling = createSupervisionStore({ home: f.home, directory: join(f.home, '.persona-other'), bin: 'fake', env: {} })
  const allowed = await sibling.create('outside policy')
  assert.equal(await readFile(allowed.file, 'utf8'), 'outside policy')
  await sibling.stop()
})

test('supervision containment rejects symlinked home and dangling symlinks into ~/.persona before ~/.persona exists', async (t) => {
  if (process.platform === 'win32') return
  const base = await mkdtemp(join(tmpdir(), 'opencode-policy-symlink-'))
  t.after(() => rm(base, { recursive: true, force: true }))
  const realHome = join(base, 'real-home')
  const linkHome = join(base, 'link-home')
  await mkdir(realHome, { recursive: true })
  await symlink(realHome, linkHome)

  // Case 1: symlinked home while ~/.persona does not yet exist, directory uses realHome path.
  const viaRealHome = createSupervisionStore({ home: linkHome, directory: join(realHome, '.persona', 'policies'), bin: 'fake', env: {} })
  t.after(() => viaRealHome.stop())
  await assert.rejects(viaRealHome.create('policy'), (error) => error.code === 'assistant_supervision_runtime')
  await assert.rejects(stat(join(realHome, '.persona')), { code: 'ENOENT' })
  await assert.rejects(viaRealHome.collectStale(), (error) => error.code === 'assistant_supervision_runtime')
  await assert.rejects(viaRealHome.removeForSession('native-a'), (error) => error.code === 'assistant_supervision_runtime')

  // Case 2: dangling symlink pointing into a not-yet-existing ~/.persona subdirectory.
  const danglingLink = join(base, 'dangling-policy-link')
  await symlink(join(realHome, '.persona', 'policies'), danglingLink)
  const viaDangling = createSupervisionStore({ home: realHome, directory: join(danglingLink, 'nested'), bin: 'fake', env: {} })
  t.after(() => viaDangling.stop())
  await assert.rejects(viaDangling.create('policy'), (error) => error.code === 'assistant_supervision_runtime')
  await assert.rejects(stat(join(realHome, '.persona')), { code: 'ENOENT' })
  await assert.rejects(viaDangling.collectStale(), (error) => error.code === 'assistant_supervision_runtime')

  // Case 3: ~/.persona itself is a dangling symlink pointing outside home, and directory targets inside it.
  const extPersona = join(base, 'external-persona')
  await symlink(extPersona, join(realHome, '.persona'))
  const viaExternalPersona = createSupervisionStore({ home: linkHome, directory: join(extPersona, 'policies'), bin: 'fake', env: {} })
  t.after(() => viaExternalPersona.stop())
  await assert.rejects(viaExternalPersona.create('policy'), (error) => error.code === 'assistant_supervision_runtime')
  await assert.rejects(stat(extPersona), { code: 'ENOENT' })

  // Positive control: directory outside ~/.persona with symlinked home still succeeds.
  const safe = createSupervisionStore({ home: linkHome, directory: join(realHome, 'safe-policies'), bin: 'fake', env: {} })
  t.after(() => safe.stop())
  const record = await safe.create('allowed policy')
  assert.equal(await readFile(record.file, 'utf8'), 'allowed policy')
})

test('ACP append is advertised by an object, never by unknown/boolean capabilities or override alone', () => {
  for (const value of [undefined, null, false, true, [], 'yes']) assert.equal(supportsSystemPrompt({ sessionCapabilities: { systemPrompt: value } }), false)
  for (const value of [{}, { mode: { override: {} } }]) assert.equal(supportsSystemPrompt({ sessionCapabilities: { systemPrompt: value } }), true)
  const original = { OPENCODE_CONFIG_CONTENT: '{ // operator comment\n"instructions": ["project.md",], "model":"test/one" }' }
  assert.deepEqual(JSON.parse(policyEnvironment(original, 'worker.md').OPENCODE_CONFIG_CONTENT).instructions, ['project.md', 'worker.md'])
  assert.equal(original.OPENCODE_CONFIG_CONTENT.includes('worker.md'), false)
  assert.throws(() => policyEnvironment({ OPENCODE_CONFIG_CONTENT: '{"instructions":"invalid"}' }, 'worker.md'))
})

test('closing after runtime recovery deletes only that native session; startup reclaims records of dead companions', async (t) => {
  const f = await fixture(t)
  const a = await f.store.create('policy A'), b = await f.store.create('policy B')
  await f.store.bind(a, 'native-a'); await f.store.bind(b, 'native-b')
  const recovered = createSupervisionStore({ home: f.home, directory: f.root, bin: 'unused', env: {} })
  await recovered.removeForSession('native-a')
  await assert.rejects(readFile(a.file), { code: 'ENOENT' })
  assert.equal(await readFile(b.file, 'utf8'), 'policy B')
  await recovered.collectStale()
  assert.equal(await readFile(b.file, 'utf8'), 'policy B', 'a live companion is never reclaimed by startup GC')
  const orphan = await f.store.create('crashed before the native id was returned')
  const marker = join(orphan.dir, 'owner.json')
  const owner = JSON.parse(await readFile(marker, 'utf8'))
  await writeFile(marker, JSON.stringify({ ...owner, pid: 2147483647 }))
  await recovered.collectStale()
  await assert.rejects(readFile(orphan.file), { code: 'ENOENT' })
  assert.equal(await readFile(b.file, 'utf8'), 'policy B')
  await recovered.removeForSession('native-b')
  await assert.rejects(readFile(b.file), { code: 'ENOENT' })
})

test('engine versions parse from both CLI formats; anything else is no version', () => {
  for (const [output, expected] of [['1.19.6', '1.19.6'], ['1.19.6\n', '1.19.6'], ['opencode v2.5.1\n', '2.5.1'], ['  opencode v2.5.1  ', '2.5.1']]) assert.equal(policyVersion(output), expected)
  for (const output of ['', undefined, 'v2.5.1', 'opencode 2.5.1', 'opencode v2.5', 'opencode v2.5.1-beta.1', 'opencode v2.5.1 extra', 'other v2.5.1', '1.19.6.1', 'opencode v2.5.1\nopencode v9.9.9', '0.0.0-dev-202611170722']) {
    assert.equal(policyVersion(output), '', JSON.stringify(output))
  }
})

test('OpenCode 2.x passes only with a listed version, its source list and a matching ACP version', async (t) => {
  const f = await fixture(t)
  for (const unlisted of ['opencode v2.5.2', 'opencode v2.5.1-beta', 'opencode 2.5.1', 'garbage']) {
    f.setVersion(unlisted)
    f.calls.length = 0
    assert.equal(await f.store.probe(), null, unlisted)
    assert.equal(f.calls.length, 1, `${unlisted} starts no self-check or ACP process`)
  }
  f.setVersion('opencode v2.5.1'); f.setAcpVersion('opencode v2.5.1')
  assert.equal(await f.store.probe(), null, 'ACP reports the bare number')
  f.setAcpVersion('2.5.2')
  assert.equal(await f.store.probe(), null)
  f.setAcpVersion('2.5.1'); f.setConfigured(false)
  assert.equal(await f.store.probe(), null)
  f.setConfigured(true)
  assert.deepEqual(await f.store.probe(), { version: '2.5.1', channel: 'rotate' })
  assert.ok(f.calls.some((call) => call.args?.join(' ') === 'debug config --standalone'))
  assert.deepEqual(await readdir(f.root), [])
})

test('a 2.x source list fails closed on a missing, duplicated or overridden private configuration', async (t) => {
  const route = { remoteConfig: { type: 'remote', url: 'http://127.0.0.1:12345/private' } }
  const own = { type: 'document', info: { instructions: ['policy.md'], mcp: { persona: route.remoteConfig } } }
  assert.deepEqual(effectiveConfig([{ type: 'directory', path: '/cfg' }, own], route), own.info)
  assert.deepEqual(effectiveConfig({ instructions: ['policy.md'] }, route), { instructions: ['policy.md'] }, '1.x output is already resolved')
  const refused = (output) => assert.throws(() => effectiveConfig(output, route), (error) => error.code === 'assistant_supervision_runtime')
  refused([])
  refused([{ type: 'document', path: '/cfg/opencode.json', info: { instructions: ['policy.md'] } }])
  refused([own, { type: 'document', info: { instructions: [] } }])
  refused([own, { type: 'document', path: '/cfg/opencode.json', info: { mcp: { persona: { type: 'remote', url: 'http://elsewhere/' } } } }])
  refused([own, null])
  assert.deepEqual(effectiveConfig([{ type: 'document', path: '/cfg/opencode.json', info: { mcp: { persona: route.remoteConfig, other: {} } } }, own], route), own.info)
  // The shape 2.x prints after migrating `mcp.<name>`.
  const migrated = { type: 'document', info: { instructions: ['policy.md'], mcp: { servers: { persona: { ...route.remoteConfig, disabled: false } } } } }
  assert.deepEqual(effectiveConfig([migrated], route), migrated.info)
  refused([migrated, { type: 'document', path: '/cfg/opencode.json', info: { mcp: { servers: { persona: { type: 'remote', url: 'http://elsewhere/' } } } } }])

  const f = await fixture(t)
  f.setVersion('opencode v2.5.1'); f.setAcpVersion('2.5.1')
  assert.deepEqual(await f.store.probe(), { version: '2.5.1', channel: 'rotate' })
  const record = await f.store.create('policy A')
  const env = await f.store.verify(record, route)
  assert.deepEqual(JSON.parse(env.OPENCODE_CONFIG_CONTENT).instructions, ['existing-policy.md', record.file])
  f.setExtraSources([{ type: 'document', path: join(f.home, 'config', 'opencode', 'opencode.json'), info: { mcp: { persona: { type: 'remote', url: 'http://elsewhere/' } } } }])
  await assert.rejects(f.store.verify(record, route), (error) => error.code === 'assistant_supervision_runtime')
  f.setExtraSources([])
  f.setConfigured(false)
  await assert.rejects(f.store.verify(record, route), (error) => error.code === 'assistant_supervision_runtime')
})

test('concurrent setNative calls preserve every session update in memory and on disk', async (t) => {
  const f = await fixture(t)
  const p1 = policyFingerprint('POLICY_1')
  const p2 = policyFingerprint('POLICY_2')
  const p3 = policyFingerprint('POLICY_3')

  await Promise.all([
    f.store.setNative('ses-1', 'nat-1', p1),
    f.store.setNative('ses-2', 'nat-2', p2),
    f.store.setNative('ses-3', 'nat-3', p3),
  ])

  assert.equal(f.store.nativeOf('ses-1'), 'nat-1')
  assert.equal(f.store.nativeOf('ses-2'), 'nat-2')
  assert.equal(f.store.nativeOf('ses-3'), 'nat-3')
  assert.equal(f.store.snapshotOf('ses-1'), p1)
  assert.equal(f.store.snapshotOf('ses-2'), p2)
  assert.equal(f.store.snapshotOf('ses-3'), p3)

  const reloaded = createSupervisionStore({ home: f.home, directory: f.root, bin: 'unused', env: {} })
  await reloaded.loadNatives()
  assert.equal(reloaded.nativeOf('ses-1'), 'nat-1')
  assert.equal(reloaded.nativeOf('ses-2'), 'nat-2')
  assert.equal(reloaded.nativeOf('ses-3'), 'nat-3')
})

test('ensureRoot does not permanently cache a transient failure', async (t) => {
  const f = await fixture(t)
  // Block root creation with a regular file so the first ensureRoot() fails with EEXIST.
  await writeFile(f.root, 'temporary blocker')
  await assert.rejects(f.store.create('first attempt'))

  // Once the blocker is cleared, subsequent create() calls must succeed.
  await rm(f.root)
  const record = await f.store.create('recovered policy')
  assert.equal(await readFile(record.file, 'utf8'), 'recovered policy')
})
