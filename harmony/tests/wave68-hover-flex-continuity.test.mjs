import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      context.parentURL &&
      !context.parentURL.startsWith('data:') &&
      specifier.startsWith('.') &&
      !/\.(ets|ts|js|mjs)$/.test(specifier)
    ) {
      const candidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(candidate)) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return nextResolve(specifier, context);
  }
});

const { selectHorizontalFoldCrease } = await import('../entry/src/main/ets/core/FoldPosture.ts');
const { createDefaultWorkstationLayout, applyInspectorTabForPosture } = await import('../entry/src/main/ets/core/WorkstationLayout.ts');
const {
  CoverContinuityLedger,
  formatHoverCallElapsed,
  resolveFoldTargetKey,
  resolveHoverFlexContext,
  resolveHoverFlexLayout
} = await import('../entry/src/main/ets/core/HoverFlexContinuity.ts');

const readText = (rel) => readFileSync(new URL('../' + rel, import.meta.url), 'utf8');
const readJson = (rel) => JSON.parse(readText(rel));

test('selectHorizontalFoldCrease validates geometry, picks widest horizontal crease & rejects vertical-only', () => {
  for (const bad of [undefined, null, [], [{ left: 0, top: 100, width: 0, height: 10 }], [{ left: 0, top: NaN, width: 800, height: 24 }], [{ left: 0, top: 100, width: 800, height: -5 }], [{ left: 0, top: 100, width: Infinity, height: 24 }], [{ left: 0, top: 400, width: 700, height: 24 }, { left: 0, top: 100, width: 0, height: 24 }]]) {
    assert.deepEqual(selectHorizontalFoldCrease(bad), { valid: false, isHorizontal: false, topPx: 0, heightPx: 0 });
  }
  assert.deepEqual(selectHorizontalFoldCrease([{ left: 360, top: 0, width: 24, height: 1080 }]), { valid: true, isHorizontal: false, topPx: 0, heightPx: 0 });
  assert.deepEqual(selectHorizontalFoldCrease([{ left: 360, top: 0, width: 24, height: 1080 }, { left: 0, top: 420, width: 640, height: 20 }, { left: 0, top: 510, width: 920, height: 28 }]), { valid: true, isHorizontal: true, topPx: 510, heightPx: 28 });
  assert.deepEqual(selectHorizontalFoldCrease([{ left: 10, top: 200, width: 40, height: 40 }]), { valid: true, isHorizontal: true, topPx: 200, heightPx: 40 });
});

test('resolveHoverFlexLayout enforces fractional safe-area, keyboard suspension, density & invariants', () => {
  let activeCount = 0;
  for (const safeBottom of [0, 16]) {
    for (let h = 400; h <= 1200; h += 25) {
      const half = Math.floor(h / 2);
      const l = resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: h, creaseTopVp: half, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 28, safeBottomVp: safeBottom });
      if (l.active) {
        activeCount++;
        assert.ok(l.topPaneHeightVp + l.creaseBandVp + l.bottomPaneHeightVp <= h, `overflow at ${h}`);
        assert.ok(l.topPaneHeightVp - l.effectiveTopInsetVp >= 160);
        assert.ok(l.bottomPaneHeightVp - l.effectiveBottomInsetVp >= 120);
        assert.equal(l.suspendedForKeyboard, false);
      } else {
        assert.deepEqual([l.topPaneHeightVp, l.bottomPaneHeightVp], [0, 0]);
      }
      const kb = resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: h, creaseTopVp: half, creaseHeightVp: 16, keyboardHeightVp: 240, safeTopVp: 28, safeBottomVp: safeBottom });
      assert.deepEqual([kb.active, kb.suspendedForKeyboard, kb.topPaneHeightVp, kb.bottomPaneHeightVp], [false, true, 0, 0]);
    }
  }
  assert.ok(activeCount >= 50, `Expected wide active coverage, got ${activeCount}`);

  // Non-hover mode & invalid window/crease geometry
  assert.deepEqual([resolveHoverFlexLayout({ hoverMode: false, windowHeightVp: 800, creaseTopVp: 400, creaseHeightVp: 16, keyboardHeightVp: 280, safeTopVp: 24, safeBottomVp: 16 }).active, resolveHoverFlexLayout({ hoverMode: false, windowHeightVp: 800, creaseTopVp: 400, creaseHeightVp: 16, keyboardHeightVp: 280, safeTopVp: 24, safeBottomVp: 16 }).suspendedForKeyboard], [false, false]);
  for (const bad of [{ windowHeightVp: NaN, creaseTopVp: 300 }, { windowHeightVp: Infinity, creaseTopVp: 300 }, { windowHeightVp: 800, creaseTopVp: 900 }]) {
    assert.equal(resolveHoverFlexLayout({ hoverMode: true, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0, ...bad }).active, false);
  }

  // Exact fractional safe-area boundaries (MUST NOT floor downward!)
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 500, creaseTopVp: 180, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 20.75, safeBottomVp: 0 }).active, false);
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 500, creaseTopVp: 180, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 20, safeBottomVp: 0 }).active, true);
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 336, creaseTopVp: 180, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 20.75 }).active, false);
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 336, creaseTopVp: 180, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 20 }).active, true);

  // Fractional density boundaries (190vp & 260vp)
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 406, creaseTopVp: 200, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0.5 }).density, 'compact');
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 406, creaseTopVp: 200, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0 }).density, 'standard');
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 476, creaseTopVp: 200, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0.5 }).density, 'standard');
  assert.equal(resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 476, creaseTopVp: 200, creaseHeightVp: 16, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0 }).density, 'spacious');

  // Negative/NaN insets sanitize to 0
  const san = resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: 760, creaseTopVp: 380, creaseHeightVp: 16, keyboardHeightVp: NaN, safeTopVp: -10, safeBottomVp: NaN });
  assert.deepEqual([san.active, san.effectiveTopInsetVp, san.effectiveBottomInsetVp], [true, 0, 0]);
});

test('resolveHoverFlexContext & formatHoverCallElapsed cover all 6 priority tiers & edge cases', () => {
  assert.deepEqual([-5, NaN, 0, 65.9, 612].map(formatHoverCallElapsed), ['00:00', '00:00', '00:00', '01:05', '10:12']);
  const base = { callActive: false, callElapsedSeconds: 0, callTitle: '', recordingCount: 0, recordingTitle: '', needsYouCount: 0, pendingDecisionCount: 0, workingCount: 0, swarmCount: 0, swarmWorkingCount: 0, swarmWaitingCount: 0 };
  assert.equal(resolveHoverFlexContext(base).mode, 'idle');
  assert.equal(resolveHoverFlexContext({ ...base, workingCount: 2 }).mode, 'working');
  const swarmCtx = resolveHoverFlexContext({ ...base, workingCount: 2, swarmCount: 1, swarmWorkingCount: 2, swarmWaitingCount: 0, swarmWorkerCount: 5 });
  assert.deepEqual([swarmCtx.mode, swarmCtx.swarmCount, swarmCtx.swarmWorkingCount, swarmCtx.swarmWorkerCount], ['swarm', 1, 2, 5]);
  const appCtx = resolveHoverFlexContext({ ...base, swarmWorkingCount: 2, needsYouCount: 1, pendingDecisionCount: 4 });
  assert.deepEqual([appCtx.mode, appCtx.queueOverflowCount], ['approval', 3]);
  const recCtx = resolveHoverFlexContext({ ...base, needsYouCount: 2, recordingCount: 1, recordingTitle: '  Standup  ' });
  assert.deepEqual([recCtx.mode, recCtx.recordingTitle], ['recording', 'Standup']);
  const callCtx = resolveHoverFlexContext({ ...base, recordingCount: 1, callActive: true, callElapsedSeconds: 125, callTitle: '  Review Call  ' });
  assert.deepEqual([callCtx.mode, callCtx.callElapsedText, callCtx.callTitle], ['live_call', '02:05', 'Review Call']);
});

test('CoverContinuityLedger & resolveFoldTargetKey enforce scope fencing, round-trips & fallback', () => {
  const ledger = new CoverContinuityLedger();
  const ws = applyInspectorTabForPosture(createDefaultWorkstationLayout(), 'dual_unfolded', 2);
  assert.equal(ledger.capture('  ', 'm1:s1', 'Draft', 'a1', 12, 0, 'chat', 'cover', 1000), null);
  const rec1 = ledger.capture('scope-a', 'm1:s1', 'Unsent draft', 'msg-9', -12, 1, 'chat', 'cover', 2000);
  assert.deepEqual([rec1.sequence, rec1.hadActiveSelection, rec1.snapshot.scrollOffsetVp], [1, true, 0]);
  assert.equal(ledger.peek('scope-b'), null);
  assert.equal(ledger.restore('scope-b', 'dual_unfolded', ws), null);
  const restored = ledger.restore('scope-a', 'dual_unfolded', ws);
  assert.deepEqual([restored.snapshot.selectedKey, restored.snapshot.draftText, restored.snapshot.scrollAnchorId, restored.snapshot.inspectorTab, restored.sourcePosture], ['m1:s1', 'Unsent draft', 'msg-9', 2, 'cover']);
  assert.equal(ledger.peek('scope-a')?.sequence, 1); // restore is non-destructive
  ledger.clear();
  assert.equal(ledger.peek('scope-a'), null);
  const rec2 = ledger.capture('scope-a', 'm1:s2', '', '', 40, 0, 'chat', 'hover_tabletop', 3000);
  assert.equal(rec2.sequence, 2); // monotonic even across clear()
  assert.equal(resolveFoldTargetKey(['a', 'b', 'c'], 'b', 'c'), 'c');
  assert.equal(resolveFoldTargetKey(['a', 'b'], 'b', 'deleted'), 'b');
  assert.equal(resolveFoldTargetKey(['a', 'b'], 'gone', 'deleted'), 'a');
  assert.equal(resolveFoldTargetKey([], 'b', 'c'), '');
});

test('Wave 68 4-locale strict placeholder parity & governance invariants', () => {
  const placeholders = (s) => [...(s.match(/\{[a-z_]+\}/g) || [])].sort();
  const baseBatch = new Map(readJson('entry/src/main/resources/base/element/workstation_keyboard_batch.json').string.map((e) => [e.name, e.value]));
  const baseSwarm = new Map(readJson('entry/src/main/resources/base/element/wave60_meetings_swarm.json').string.map((e) => [e.name, e.value]));
  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const batch = new Map(readJson(`entry/src/main/resources/${locale}/element/workstation_keyboard_batch.json`).string.map((e) => [e.name, e.value]));
    for (const k of ['hover_deck_live_call', 'hover_deck_live_recording', 'hover_deck_queue_more']) {
      assert.ok(batch.has(k), `${locale} missing ${k}`);
      assert.deepEqual(placeholders(batch.get(k)), placeholders(baseBatch.get(k)), `${locale}.${k} placeholder mismatch`);
    }
    const swarm = new Map(readJson(`entry/src/main/resources/${locale}/element/wave60_meetings_swarm.json`).string.map((e) => [e.name, e.value]));
    assert.deepEqual(placeholders(swarm.get('swarm_fleet_active_tally')), ['{count}', '{total}', '{working}']);
    assert.deepEqual(placeholders(swarm.get('swarm_fleet_active_tally')), placeholders(baseSwarm.get('swarm_fleet_active_tally')));
  }

  const indexSrc = readText('entry/src/main/ets/pages/Index.ets');
  const convSrc = readText('entry/src/main/ets/components/Conversation.ets');
  const hoverSrc = readText('entry/src/main/ets/components/ShellHoverDeck.ets');
  const envSrc = readText('entry/src/main/ets/platform/NativeEnvironment.ets');

  assert.ok(indexSrc.split('\n').length < 6800, 'Index.ets >= 6800');
  assert.ok(convSrc.split('\n').length < 6500, 'Conversation.ets >= 6500');
  assert.equal((hoverSrc.match(/\bButton\(/g) || []).length, 4);
  assert.equal((hoverSrc.match(/\.onClick\(/g) || []).length, 4);
  assert.equal((hoverSrc.match(/TapGesture/g) || []).length, 0);
  assert.equal((hoverSrc.match(/\.onTouch\(/g) || []).length, 0);
  for (const id of ['fold.hover.live_context', 'fold.hover.swarm_badge', 'fold.hover.queue_more']) {
    const idx = hoverSrc.indexOf(`'${id}'`);
    assert.ok(idx > 0, `missing ${id}`);
    const block = hoverSrc.slice(Math.max(0, idx - 600), idx + 40);
    assert.equal(/\.onClick\(|TapGesture|\.onTouch\(/.test(block), false, `unexpected handler near ${id}`);
  }
  assert.match(hoverSrc, /interactionOwnerApprovalPhrase/);
  assert.match(hoverSrc, /live\.raw !== expected\.raw/);
  assert.match(hoverSrc, /recordings\[0\]\.name/);
  assert.match(hoverSrc, /swarmSummary\.activeCount/);
  assert.match(hoverSrc, /\.replace\(\/\\\{count\\\}\/g/);
  assert.match(hoverSrc, /\.replace\(\/\\\{working\\\}\/g/);
  assert.match(hoverSrc, /\.replace\(\/\\\{total\\\}\/g/);
  assert.match(envSrc, /selectHorizontalFoldCrease\(/);
  assert.match(envSrc, /@Computed get isCoverPosture\(\): boolean/);
  const workstation = readText('entry/src/main/ets/models/ShellWorkstation.ets');
  assert.match(workstation, /@Computed get hoverSplit\(\): HoverFlexLayout[\s\S]*?resolveHoverFlexLayout\(/);
  assert.match(workstation, /const captured = this\.lastFoldPosture && this\.lastFoldPosture !== nextLayout\.posture/);
  assert.match(workstation, /const restored = captured !== null \? this\.coverContinuity\.restore\(/);
  assert.match(workstation, /clearContinuity\(\): void \{\s*this\.coverContinuity\.clear\(\);/);
  assert.match(indexSrc, /if \(this\.routes\.activeScope !== this\.model\.scope\(\)\) \{\s*this\.workstation\.clearContinuity\(\);/);
  assert.match(indexSrc, /get hoverSplit\(\): HoverFlexLayout \{ return this\.workstation\.hoverSplit; \}/);
  assert.match(indexSrc, /deckDensity:\s*this\.hoverSplit\.density/);
});
