import assert from 'node:assert/strict'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { piHostOptions, piOneShot, readPiConfig } from '../lib/compat.js'

test('piOneShot detects print/json mode flags without matching bare json prompts or post-separator args', () => {
  for (const argv of [
    ['node', 'pi', '-p', 'hi'],
    ['node', 'pi', '--print'],
    ['node', 'pi', '--print=true', 'hi'],
    ['node', 'pi', '--mode', 'json'],
    ['node', 'pi', '--mode=json'],
  ]) {
    assert.equal(piOneShot(argv), true, argv.join(' '))
  }
  for (const argv of [
    ['node', 'pi'],
    ['node', 'pi', 'json'],
    ['node', 'pi', 'explain', 'json'],
    ['node', 'pi', '--', '-p'],
    ['node', 'pi', '--', '--print'],
    ['node', 'pi', '--', '--mode', 'json'],
    ['node', 'pi', '--', '--mode=json'],
  ]) {
    assert.equal(piOneShot(argv), false, argv.join(' '))
  }
})

test('readPiConfig tolerates non-object persona.json and trims PI_CODING_AGENT_DIR', (t) => {
  for (const raw of ['null', '[]', '42', '"str"', 'true']) {
    const dir = mkdtempSync(join(tmpdir(), 'pi-compat-raw-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    writeFileSync(join(dir, 'persona.json'), raw)
    assert.deepEqual(readPiConfig({ PI_CODING_AGENT_DIR: dir }), {})
  }

  const dir = mkdtempSync(join(tmpdir(), 'pi-compat-ok-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeFileSync(join(dir, 'persona.json'), JSON.stringify({ providers: false, socket: '  /tmp/p.sock  ' }))
  assert.deepEqual(readPiConfig({ PI_CODING_AGENT_DIR: `  ${dir}  ` }), { providers: false, socket: '  /tmp/p.sock  ' })
})

test('piHostOptions trims socket and approve entries and drops blanks', () => {
  assert.deepEqual(
    piHostOptions({ socket: '   ', answerFirst: 'phone', approve: ['', '  ', ' bash ', 'write', 7], askUser: false }),
    { socketPath: undefined, answerFirst: 'phone', approve: ['bash', 'write'], askUser: false },
  )
  assert.deepEqual(
    piHostOptions({ socket: '  /tmp/pi.sock  ', answerFirst: 'bogus', approve: 'not-array' }),
    { socketPath: '/tmp/pi.sock', answerFirst: 'auto', approve: [], askUser: true },
  )
})
