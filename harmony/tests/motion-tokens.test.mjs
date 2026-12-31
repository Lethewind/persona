import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  MotionTokens,
  clampDrawerVelocity,
  normalizeKeyboardCurveKind,
  resolveKeyboardMotion,
  resolveMotionDuration,
  shouldAnimateLoop
} from '../entry/src/main/ets/core/MotionTokens.ts';

test('motion token durations align to iOS Theme.Motion and respect Reduce Motion', () => {
  assert.equal(MotionTokens.stateMs, 250);
  assert.equal(MotionTokens.layoutMs, 300);
  assert.equal(MotionTokens.expandMs, 400);
  assert.equal(MotionTokens.revealMs, 280);
  assert.equal(MotionTokens.concealMs, 200);
  assert.equal(MotionTokens.drawerMs, 320);
  assert.equal(MotionTokens.breathDurationMs, 1000);
  assert.equal(MotionTokens.workingArcTurnMs, 1000);

  assert.equal(resolveMotionDuration(250, false), 250);
  assert.equal(resolveMotionDuration(250, true), 0);
  assert.equal(resolveMotionDuration(-10, false), 0);
  assert.equal(resolveMotionDuration(Number.NaN, false), 0);
});

test('continuous loop motion obeys P9: runs only when visible, foregrounded, and not reduced', () => {
  assert.equal(shouldAnimateLoop(true, true, false), true);
  assert.equal(shouldAnimateLoop(false, true, false), false);
  assert.equal(shouldAnimateLoop(true, false, false), false);
  assert.equal(shouldAnimateLoop(true, true, true), false);
  assert.equal(shouldAnimateLoop(false, false, true), false);
});

test('drawer spring velocity clamps extreme flings and rejects invalid spans', () => {
  assert.equal(clampDrawerVelocity(320, 320), 1);
  assert.equal(clampDrawerVelocity(-640, 320), -2);
  assert.equal(clampDrawerVelocity(50000, 320), 12);
  assert.equal(clampDrawerVelocity(-50000, 320), -12);
  assert.equal(clampDrawerVelocity(400, 0), 0);
  assert.equal(clampDrawerVelocity(Number.NaN, 320), 0);
});

test('status motion marks guard every repeating animation with visibility, foreground, and reduceMotion', () => {
  const source = readFileSync(new URL('../entry/src/main/ets/components/StatusMotionMarks.ets', import.meta.url), 'utf8');
  for (const name of ['NeedsYouPulseDot', 'WorkingArcSpinner', 'SessionWorkingDot', 'StreamTailCaret']) {
    assert.ok(source.includes(`export struct ${name}`), name);
  }
  assert.equal((source.match(/shouldAnimateLoop\(this\.visible, this\.env\.foreground, this\.env\.reduceMotion\)/g) || []).length, 4);
  assert.equal((source.match(/onVisibleAreaChange\(/g) || []).length, 4);
  const bgPulse = readFileSync(new URL('../entry/src/main/ets/design/BackgroundPulseMark.ets', import.meta.url), 'utf8');
  assert.ok(bgPulse.includes('export struct BackgroundPulseMark'));
  assert.equal((bgPulse.match(/shouldAnimateLoop\(this\.visible, this\.env\.foreground, this\.env\.reduceMotion\)/g) || []).length, 1);
  assert.equal((bgPulse.match(/onVisibleAreaChange\(/g) || []).length, 1);
  assert.ok(bgPulse.includes('HitTestMode.None'));
  assert.ok(source.includes('HitTestMode.None'));
});

test('working sessions breathe using only halo opacity and retain a solid center', () => {
  const marks = readFileSync(new URL('../entry/src/main/ets/components/StatusMotionMarks.ets', import.meta.url), 'utf8');
  const dot = marks.slice(marks.indexOf('export struct SessionWorkingDot'), marks.indexOf('export struct StreamTailCaret'));
  assert.ok(MotionTokens.sessionWorkingHalfBreathMs * 2 >= 4000);
  assert.match(dot, /playMode: PlayMode.Alternate/);
  assert.doesNotMatch(dot, /\.rotate\(|\.scale\(/);
  assert.match(dot, /Circle\(\)\.width\(this\.diameter \* 0\.5\).*fill\(this\.tint\)/);
});

test('resolveKeyboardMotion clamps [120, 420]ms, normalizes curves, and zeros under Reduce Motion', () => {
  assert.equal(normalizeKeyboardCurveKind(0), 'linear');
  assert.equal(normalizeKeyboardCurveKind(1), 'interpolating_spring');
  assert.equal(normalizeKeyboardCurveKind(2), 'cubic_bezier');
  assert.equal(normalizeKeyboardCurveKind(99), 'default');

  const normal = resolveKeyboardMotion(280, 2, [0.2, 0.0, 0.0, 1.0], false);
  assert.deepEqual(normal, { durationMs: 280, curveKind: 'cubic_bezier', params: [0.2, 0.0, 0.0, 1.0] });

  const clampedLow = resolveKeyboardMotion(40, 0, [], false);
  assert.deepEqual(clampedLow, { durationMs: 120, curveKind: 'linear', params: [] });

  const clampedHigh = resolveKeyboardMotion(900, 1, [0, 1, 385, 39.2], false);
  assert.deepEqual(clampedHigh, { durationMs: 420, curveKind: 'interpolating_spring', params: [0, 1, 385, 39.2] });

  const fallbackDur = resolveKeyboardMotion(0, -1, [Number.NaN, 0.5], false);
  assert.deepEqual(fallbackDur, { durationMs: MotionTokens.stateMs, curveKind: 'default', params: [0.5] });

  const reduced = resolveKeyboardMotion(300, 2, [0.2, 0, 0, 1], true);
  assert.deepEqual(reduced, { durationMs: 0, curveKind: 'default', params: [] });
});

test('Motion helpers, geometryTransition wiring, keyboard coupling, and KeyboardAvoidMode.RESIZE stay intact', () => {
  const motion = readFileSync(new URL('../entry/src/main/ets/design/Motion.ets', import.meta.url), 'utf8');
  assert.match(motion, /static geometryId\(scope: string, key: string, reduced: boolean = nativeEnvironment\.reduceMotion\): string/);
  assert.match(motion, /static sharedElement\(/);
  assert.match(motion, /static keyboard\(/);

  const todoYear = readFileSync(new URL('../entry/src/main/ets/components/TodoCalendarYearView.ets', import.meta.url), 'utf8');
  const todoPage = readFileSync(new URL('../entry/src/main/ets/components/TodoWorkspacePage.ets', import.meta.url), 'utf8');
  const quick = readFileSync(new URL('../entry/src/main/ets/components/QuickCommandSheet.ets', import.meta.url), 'utf8');
  const agents = readFileSync(new URL('../entry/src/main/ets/components/AgentListPage.ets', import.meta.url), 'utf8');
  const appearance = readFileSync(new URL('../entry/src/main/ets/components/PhoneAppearanceSettings.ets', import.meta.url), 'utf8');
  const conv = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const index = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');

  assert.match(todoYear, /Motion\.geometryId\('todo\.cal\.month'/);
  assert.match(todoPage, /Motion\.geometryId\('todo\.cal\.month'/);
  assert.match(todoPage, /Motion\.geometryId\('todo\.cal\.day'/);
  assert.match(todoPage, /Motion\.geometryId\('todos\.mode', 'active'/);
  assert.match(todoPage, /Haptics\.tick\(\)/);
  assert.match(todoPage, /Haptics\.impactMedium\(\)/);

  assert.match(quick, /Motion\.geometryId\('quick\.saved_prompts', 'surface'/);
  assert.match(quick, /Motion\.run\(/);

  assert.match(agents, /Motion\.geometryId\('agents\.quick', 'active'/);
  assert.match(agents, /Motion\.run\(/);

  assert.match(appearance, /Motion\.geometryId\('settings\.appearance\.hand', 'active'/);
  assert.match(appearance, /Motion\.geometryId\('settings\.appearance\.text', 'active'/);
  assert.match(appearance, /id\('settings\.appearance\.haptics'\)/);

  assert.match(conv, /Motion\.keyboard\(this\.environment\)/);
  assert.match(conv, /Motion\.reveal\(this\.environment\.reduceMotion\)/);
  assert.match(conv, /Haptics\.impactMedium\(\)/);
  assert.match(conv, /Haptics\.warning\(\)/);
  assert.match(index, /setKeyboardAvoidMode\(KeyboardAvoidMode\.RESIZE\)/);
});
