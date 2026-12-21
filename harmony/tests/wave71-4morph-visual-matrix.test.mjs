import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { fileURLToPath } from 'node:url';

registerHooks({
  resolve(specifier, context, next) {
    if (
      context.parentURL?.startsWith('file://') &&
      (specifier.startsWith('./') || specifier.startsWith('../')) &&
      !/\.(ts|mts|cts|ets|js|mjs|cjs|json)$/.test(specifier)
    ) {
      const candidate = new URL(`${specifier}.ts`, context.parentURL);
      if (existsSync(fileURLToPath(candidate))) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  }
});

const {
  MIN_FONT_SCALE,
  MAX_FONT_SCALE,
  clampFontScale,
  classifyFontScaleBand,
  classifyVisualMorph,
  compositeForegroundOverOpaque,
  contrastRatioHex,
  meetsWcagAA,
  parseHexColor,
  relativeLuminance,
  resolveMorphVisualMetrics
} = await import('../entry/src/main/ets/core/VisualMorphMatrix.ts');

const {
  ARKUI_SOURCE_TOOL_FINGER,
  ARKUI_SOURCE_TOOL_JOYSTICK,
  ARKUI_SOURCE_TOOL_MOUSE,
  ARKUI_SOURCE_TOOL_PEN,
  ARKUI_SOURCE_TOOL_TOUCHPAD,
  ARKUI_SOURCE_TYPE_KEY,
  ARKUI_SOURCE_TYPE_MOUSE,
  ARKUI_SOURCE_TYPE_TOUCHSCREEN
} = await import('../entry/src/main/ets/core/PeripheralInput.ts');

function readRepoFile(relPath) {
  return readFileSync(new URL(`../${relPath}`, import.meta.url), 'utf8');
}

test('4-Morph x Light/Dark x 6 font scales (48-cell matrix) obeys 4vp grid, touch targets, elder collapse, and width monotonicity', () => {
  const morphCases = [
    { name: 'slab', posture: 'straight', isTriFold: false, widthVp: 360 },
    { name: 'hover_flex', posture: 'hover_tabletop', isTriFold: false, widthVp: 740 },
    { name: 'dual_unfolded', posture: 'dual_unfolded', isTriFold: false, widthVp: 820 },
    { name: 'tri_fold', posture: 'trifold_unfolded', isTriFold: true, widthVp: 1080 }
  ];
  const scales = [0.85, 1.0, 1.15, 1.45, 2.0, 3.2];
  let cells = 0;

  for (const dark of [false, true]) {
    for (const scale of scales) {
      const byMorph = new Map();
      for (const mc of morphCases) {
        const m = resolveMorphVisualMetrics(mc.posture, mc.isTriFold, mc.widthVp, scale, dark);
        cells++;
        byMorph.set(mc.name, m);

        assert.equal(m.morph, mc.name);
        assert.equal(m.dark, dark);
        assert.equal(m.pagePaddingVp % 4, 0, `${mc.name} pagePaddingVp ${m.pagePaddingVp}`);
        assert.equal(m.cardPaddingVp % 4, 0, `${mc.name} cardPaddingVp ${m.cardPaddingVp}`);
        assert.equal(m.sectionGapVp % 4, 0, `${mc.name} sectionGapVp ${m.sectionGapVp}`);
        assert.equal(m.itemGapVp % 4, 0, `${mc.name} itemGapVp ${m.itemGapVp}`);
        assert.equal(m.cardRadiusVp, 14);
        assert.equal(m.panelRadiusVp, 22);
        assert.equal(m.controlRadiusVp, 10);
        assert.equal(m.hairlineOpacity, dark ? 0.16 : 0.10);

        if (scale >= 1.75) {
          assert.equal(m.fontBand, 'elder');
          assert.equal(m.minTouchTargetVp, 48);
          assert.equal(m.allowMultiColumnCards, false, `${mc.name} must collapse multi-column at ${scale}x`);
        } else {
          assert.equal(m.minTouchTargetVp, 44);
          assert.equal(m.allowMultiColumnCards, mc.name !== 'slab');
        }
      }

      const slab = byMorph.get('slab');
      const hover = byMorph.get('hover_flex');
      const dual = byMorph.get('dual_unfolded');
      const tri = byMorph.get('tri_fold');
      assert.ok(slab.modalMaxWidthVp <= hover.modalMaxWidthVp);
      assert.ok(hover.modalMaxWidthVp <= dual.modalMaxWidthVp);
      assert.ok(dual.modalMaxWidthVp <= tri.modalMaxWidthVp);
      assert.ok(slab.readingMaxWidthVp <= hover.readingMaxWidthVp);
      assert.ok(hover.readingMaxWidthVp <= dual.readingMaxWidthVp);
      assert.ok(dual.readingMaxWidthVp <= tri.readingMaxWidthVp);
      assert.ok(slab.pagePaddingVp <= hover.pagePaddingVp);
      assert.ok(hover.pagePaddingVp <= dual.pagePaddingVp);
      assert.ok(dual.pagePaddingVp <= tri.pagePaddingVp);
    }
  }
  assert.equal(cells, 48);

  // Guardrails for non-finite / out-of-range inputs and straight fallback widths
  assert.equal(clampFontScale(Number.NaN), 1.0);
  assert.equal(clampFontScale(0), 1.0);
  assert.equal(clampFontScale(-2), 1.0);
  assert.equal(clampFontScale(0.2), MIN_FONT_SCALE);
  assert.equal(clampFontScale(9.0), MAX_FONT_SCALE);
  assert.equal(classifyFontScaleBand(0.85), 'compact');
  assert.equal(classifyFontScaleBand(1.0), 'standard');
  assert.equal(classifyFontScaleBand(1.45), 'large');
  assert.equal(classifyFontScaleBand(1.75), 'elder');
  assert.equal(classifyVisualMorph('cover', false, 390), 'slab');
  assert.equal(classifyVisualMorph('book_half_open', false, 700), 'dual_unfolded');
  assert.equal(classifyVisualMorph('trifold_angled', true, 900), 'tri_fold');
  assert.equal(classifyVisualMorph('straight', true, 1020), 'tri_fold');
  assert.equal(classifyVisualMorph('straight', false, 720), 'dual_unfolded');
  assert.equal(classifyVisualMorph('straight', false, 390), 'slab');
});

test('WCAG 2.1 contrast helpers handle #RGB, #RRGGBB, HarmonyOS #AARRGGBB, invalid inputs, and translucent backgrounds', () => {
  assert.deepEqual(parseHexColor('#fff'), { a: 1, r: 1, g: 1, b: 1 });
  assert.deepEqual(parseHexColor('#000000'), { a: 1, r: 0, g: 0, b: 0 });
  const halfBlack = parseHexColor('#80000000');
  assert.ok(halfBlack && Math.abs(halfBlack.a - 128 / 255) < 1e-6 && halfBlack.r === 0);
  assert.equal(parseHexColor(''), null);
  assert.equal(parseHexColor('#12345'), null);
  assert.equal(parseHexColor('#gggggg'), null);
  assert.equal(parseHexColor('rgb(0,0,0)'), null);

  const blended = compositeForegroundOverOpaque(
    { a: 0.5, r: 0, g: 0, b: 0 },
    { a: 1, r: 1, g: 1, b: 1 }
  );
  assert.equal(blended.r, 0.5);
  assert.ok(Math.abs(relativeLuminance({ a: 1, r: 1, g: 1, b: 1 }) - 1) < 1e-6);
  assert.ok(Math.abs(relativeLuminance({ a: 1, r: 0, g: 0, b: 0 }) - 0) < 1e-6);
  assert.ok(Math.abs(contrastRatioHex('#000000', '#FFFFFF') - 21) < 1e-4);

  // Fail closed on invalid hex or translucent background
  assert.equal(contrastRatioHex('bad', '#FFFFFF'), 0);
  assert.equal(contrastRatioHex('#000000', '#80FFFFFF'), 0);
  assert.equal(meetsWcagAA('#000000', '#80FFFFFF'), false);
  assert.equal(meetsWcagAA('#767676', '#FFFFFF', false), true);
  assert.equal(meetsWcagAA('#949494', '#FFFFFF', true), true);
  assert.equal(meetsWcagAA('#949494', '#FFFFFF', false), false);
});

test('Light and Dark color.json share identical valid key sets and pass WCAG AA (>= 4.5:1) across upgraded & core tokens', () => {
  const baseJson = JSON.parse(readRepoFile('entry/src/main/resources/base/element/color.json'));
  const darkJson = JSON.parse(readRepoFile('entry/src/main/resources/dark/element/color.json'));
  const baseMap = new Map(baseJson.color.map((e) => [e.name, e.value]));
  const darkMap = new Map(darkJson.color.map((e) => [e.name, e.value]));

  assert.equal(baseMap.size, baseJson.color.length, 'duplicate keys in base color.json');
  assert.equal(darkMap.size, darkJson.color.length, 'duplicate keys in dark color.json');
  assert.deepEqual(Array.from(baseMap.keys()).sort(), Array.from(darkMap.keys()).sort());

  for (const [label, map] of [['base', baseMap], ['dark', darkMap]]) {
    for (const [name, hex] of map.entries()) {
      assert.ok(parseHexColor(hex) !== null, `${label}.${name} invalid hex ${hex}`);
    }
  }

  const backgrounds = [
    'persona_canvas',
    'persona_grouped',
    'persona_surface',
    'persona_sheet_card',
    'persona_code_canvas'
  ];
  const upgradedFgs = [
    'decision_header_secondary',
    'project_card_secondary',
    'task_failure_secondary',
    'persona_secondary_glass_ink',
    'persona_dock_warning'
  ];
  const coreFgs = ['persona_ink', 'persona_secondary', 'persona_danger'];

  for (const [theme, map] of [['base', baseMap], ['dark', darkMap]]) {
    for (const fgName of [...upgradedFgs, ...coreFgs]) {
      assert.ok(map.has(fgName), `${theme}: missing required foreground ${fgName}`);
      const fg = map.get(fgName);
      for (const bgName of backgrounds) {
        assert.ok(map.has(bgName), `${theme}: missing required background ${bgName}`);
        const bg = map.get(bgName);
        const ratio = contrastRatioHex(fg, bg);
        assert.ok(ratio >= 4.5, `${theme} ${fgName} (${fg}) on ${bgName} (${bg}) = ${ratio.toFixed(2)}:1`);
      }
    }
  }
});

test('Wave 71 wiring, token hygiene, SDK-verified SourceTool constants, and protected line ratchets', () => {
  // SDK-verified API 26 ArkUI enum values (ets/component/common.d.ts:6360-6475)
  assert.equal(ARKUI_SOURCE_TYPE_MOUSE, 1);
  assert.equal(ARKUI_SOURCE_TYPE_TOUCHSCREEN, 2);
  assert.equal(ARKUI_SOURCE_TYPE_KEY, 4);
  assert.equal(ARKUI_SOURCE_TOOL_FINGER, 1);
  assert.equal(ARKUI_SOURCE_TOOL_PEN, 2);
  assert.equal(ARKUI_SOURCE_TOOL_MOUSE, 3);
  assert.equal(ARKUI_SOURCE_TOOL_TOUCHPAD, 4);
  assert.equal(ARKUI_SOURCE_TOOL_JOYSTICK, 5);

  const envSrc = readRepoFile('entry/src/main/ets/platform/NativeEnvironment.ets');
  assert.match(envSrc, /@Computed get visualMorph\(\):\s*VisualMorphKind/);
  assert.match(envSrc, /@Computed get morphKey\(\):\s*string/);
  const metricsGetterMatch = envSrc.match(/get morphMetrics\(\):\s*MorphVisualMetrics\s*\{([\s\S]*?)\n  \}/);
  assert.ok(metricsGetterMatch, 'get morphMetrics() body missing');
  const metricsBody = metricsGetterMatch[1];
  assert.match(metricsBody, /this\.morphKey/);
  assert.match(metricsBody, /resolveMorphVisualMetricsFromBand\(/);
  assert.doesNotMatch(metricsBody, /this\.(foldPosture|isTriFold|windowWidthVp|fontScale|dark)\b/);

  const hudSrc = readRepoFile('entry/src/main/ets/components/ShortcutCheatSheetHud.ets');
  assert.match(hudSrc, /this\.env\.morphMetrics\.allowMultiColumnCards/);
  assert.match(hudSrc, /this\.env\.morphMetrics\.modalWidthPercent/);
  assert.match(hudSrc, /this\.env\.morphMetrics\.modalMaxWidthVp/);
  assert.doesNotMatch(hudSrc, /\bButton\s*\(/);

  const swarmSrc = readRepoFile('entry/src/main/ets/components/SwarmBoardPanel.ets');
  assert.doesNotMatch(swarmSrc, /\.padding\(\s*\d+\s*\)/);
  assert.doesNotMatch(swarmSrc, /\.padding\(\s*\{[^}]*:\s*\d+/);
  assert.match(swarmSrc, /this\.environment\.morphMetrics\.cardPaddingVp/);
  assert.doesNotMatch(swarmSrc, /\bButton\s*\(|\.onClick\s*\(/);

  const inspectorSrc = readRepoFile('entry/src/main/ets/components/FoldInspectorPanel.ets');
  assert.doesNotMatch(inspectorSrc, /\.borderRadius\(\s*\d+\s*\)/);

  const indexLines = readRepoFile('entry/src/main/ets/pages/Index.ets').split('\n').length;
  const convLines = readRepoFile('entry/src/main/ets/components/Conversation.ets').split('\n').length;
  assert.ok(indexLines < 6800, `Index.ets line count ${indexLines} must stay < 6800`);
  assert.ok(convLines < 6500, `Conversation.ets line count ${convLines} must stay < 6500`);
});
