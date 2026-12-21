import assert from 'node:assert/strict'
import { test } from 'node:test'
import { runtimeConnectedPattern } from '../testing/runtime-log.mjs'

test('matches the legacy printf connection line', () => {
  const re = runtimeConnectedPattern('dsh', '0.4.2')
  assert.ok(re.test('node: runtime dsh 0.4.2 #3 connected'))
  assert.ok(re.test('2026/12/20 18:21:47 node: runtime dsh 0.4.2 #2 connected'))
  assert.ok(runtimeConnectedPattern('pi-web', '1.2.3').test(
    'node: runtime pi-web 1.2.3 #2 connected'))
})

test('matches the slog connected event after #35985', () => {
  const line = 'node: level=INFO msg="runtime connected" component=runtime '
    + 'event=connected runtime=agy serial=2 detail=0.1.0'
  assert.ok(runtimeConnectedPattern('agy', '0.1.0').test(line))
  const dsh = 'level=INFO msg="runtime connected" event=connected runtime=dsh '
    + 'serial=3 detail=0.4.2'
  assert.ok(runtimeConnectedPattern('dsh', '0.4.2').test(dsh))
  // Attribute order must not matter.
  const reordered = 'msg="runtime connected" detail=0.4.2 serial=3 runtime=dsh event=connected'
  assert.ok(runtimeConnectedPattern('dsh', '0.4.2').test(reordered))
})

test('does not match a different runtime or a version prefix', () => {
  assert.equal(runtimeConnectedPattern('dsh', '0.4.2').test(
    'msg="runtime connected" event=connected runtime=pi detail=0.4.2'), false)
  // detail=0.4.2 must not satisfy version 0.4.20.
  assert.equal(runtimeConnectedPattern('dsh', '0.4.20').test(
    'event=connected runtime=dsh detail=0.4.2'), false)
  assert.equal(runtimeConnectedPattern('dsh', '0.4.2').test(
    'event=connected runtime=dsh detail=0.4.2-rc1'), false)
})

test('the pattern source stays reusable with the global flag for counts', () => {
  const re = runtimeConnectedPattern('dsh', '0.4.2')
  const global = new RegExp(re.source, 'g')
  const log = [
    'runtime dsh 0.4.2 #1 connected',
    'msg="runtime connected" event=connected runtime=dsh detail=0.4.2',
    'runtime dsh 0.4.2 #2 connected',
  ].join('\n')
  assert.equal((log.match(global) ?? []).length, 3)
})
