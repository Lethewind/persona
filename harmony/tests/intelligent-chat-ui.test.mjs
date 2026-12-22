import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'icui-test:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'icui-test:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'icui-test:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'icui-test:mutation-store', shortCircuit: true };
    if (context.parentURL?.endsWith('/models/ExtensionUI.ets')) {
      if (specifier === './ClientModel') return { url: 'icui-test:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'icui-test:repo', shortCircuit: true };
      if (specifier === '../design/Strings') return { url: 'icui-test:strings', shortCircuit: true };
    }
    const parentPath = context.parentURL?.split('?')[0] || '';
    if ((parentPath.endsWith('.ets') || parentPath.endsWith('.ts')) && specifier.startsWith('.')) {
      const base = new URL(specifier, parentPath);
      if (base.href.endsWith('.ts') || base.href.endsWith('.ets')) {
        return { url: base.href, shortCircuit: true };
      }
      const ts = new URL(base.href + '.ts');
      return { url: existsSync(ts) ? ts.href : base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'icui-test:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: value => new URL(value) } };
          export const util = {
            TextEncoder: Object.assign(
              class { encodeInto(value) { return new TextEncoder().encode(value); } },
              { create: () => ({ encodeInto: value => new TextEncoder().encode(value) }) }
            ),
            generateRandomUUID: (() => { let i = 0; return () => '00000000-0000-4000-8000-00000000' + String(++i).padStart(4, '0'); })()
          };
        `
      };
    }
    if (url === 'icui-test:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(b, h, t, p, m = '') { Object.assign(this, { baseUrl: b, hubId: h, token: t, pin: p, managerId: m }); } }
          export class HttpFailure extends Error { constructor(status, code) { super(code || 'failed'); this.status = status; this.code = code; } }
          export class HubTransport { constructor(c) { this.config = c; } }
        `
      };
    }
    if (url === 'icui-test:local-store') {
      return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    }
    if (url === 'icui-test:mutation-store') {
      return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore {}' };
    }
    if (url === 'icui-test:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'icui-test:repo') {
      return { format: 'module', shortCircuit: true, source: 'export function segment(v) { return encodeURIComponent(v); }' };
    }
    if (url === 'icui-test:strings') {
      return { format: 'module', shortCircuit: true, source: 'export function tr(v) { return v; }' };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const htmlCard = await import('../entry/src/main/ets/core/AssistantHTMLCard.ts');
const labs = await import('../entry/src/main/ets/core/LabsSettings.ts');
const expr = await import('../entry/src/main/ets/core/ViewExpr.ts');
const v14Render = await import('../entry/src/main/ets/core/ViewV14Render.ts');
const surfaceStream = await import('../entry/src/main/ets/core/SurfaceStream.ts');
const mcpBridge = await import('../entry/src/main/ets/core/McpAppsBridge.ts');
const { AssistantViewModel, assistantViewOpenTarget } = await import('../entry/src/main/ets/models/AssistantView.ets');
const { ExtensionUIModel } = await import('../entry/src/main/ets/models/ExtensionUI.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');

const EXPECTED_P_TOKENS = [
  '--p-page', '--p-canvas', '--p-surface', '--p-inset', '--p-hover',
  '--p-ink', '--p-ink-2', '--p-ink-3', '--p-border', '--p-border-strong',
  '--p-accent', '--p-accent-ink', '--p-accent-tint',
  '--p-green', '--p-green-tint', '--p-orange', '--p-orange-tint',
  '--p-red', '--p-red-tint', '--p-ai', '--p-ai-tint',
  '--p-font-sans', '--p-font-mono', '--p-radius-card', '--p-radius-control'
];

// ============================================================================
// Phase 1 Tests: Fail-Closed Gate, --p-* Tokens, Adaptive Height, De-noising & Settings
// ============================================================================

test('Phase 1: HTML_SANDBOX_VERIFIED stays false and gates AssistantViewModel.htmlExecutionEnabled independently of assistant_html_bridge', () => {
  assert.equal(htmlCard.HTML_SANDBOX_VERIFIED, false);

  const key = 'view_p1_gate';
  const client = {
    profile: { id: 'p1', manager: 'm1' },
    features: ['assistant_views', 'assistant_html_bridge'],
    unresolvedWrites: [],
    connected: true,
    intelligentUIV1: true,
    visualAnswersDensity: 'auto',
    scope: () => 'hub:p1:m1',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:p1:m1',
    target: () => 'conv-p1',
    operationBlocked: () => false,
    repo: () => ({ mutations: { blocked: () => [] }, call: async () => ({}) })
  };
  const feed = {
    owner: 'm1',
    conversationId: 'conv-p1',
    views: {
      [key]: {
        id: key,
        conversation: 'conv-p1',
        version: 1,
        view: {
          title: 'HTML Gate',
          fallback: 'Safe fallback text',
          display_mode: 'fullscreen',
          sections: [{ items: [{ type: 'html', key: 'h1', html: '<div>ok</div>' }] }]
        }
      }
    },
    viewActions: {},
    viewBlocks: [],
    async refresh() {}
  };
  const model = AssistantViewModel.acquire(client, feed, { id: 'item-p1', view: {} }, key, true);
  assert.equal(model.htmlExecutionEnabled, false);
  assert.equal(model.htmlBridgeEnabled, false);
  assert.equal(model.intelligentUIV1, true);
  assert.equal(model.visualAnswersDensity, 'auto');
  assert.equal(model.displayMode, 'fullscreen');
});

test('Phase 1: buildSandboxedHTMLDocument injects all 25 --p-* semantic tokens from Colors/NativeLookTheme with no legacy hardcoded body colors', () => {
  for (const dark of [false, true]) {
    for (const styleId of ['glass', 'lark', 'clay', 'island']) {
      const tokens = htmlCard.resolveHTMLCardThemeTokens(dark, { styleId, accentId: 'style' });
      const doc = htmlCard.buildSandboxedHTMLDocument('<main>Hello</main>', 'nonce-theme', dark, { theme: tokens });
      for (const tokenName of EXPECTED_P_TOKENS) {
        assert.ok(doc.includes(tokenName + ':'), `missing ${tokenName} for dark=${dark} style=${styleId}`);
      }
      assert.ok(doc.includes('background:var(--p-surface);color:var(--p-ink);font-family:var(--p-font-sans)'));
      assert.doesNotMatch(doc, /#F2F4F7|#111827|#14171C/);
      assert.ok(doc.includes(`color-scheme:${dark ? 'dark' : 'light'}`));
    }
  }
  const customTokens = htmlCard.resolveHTMLCardThemeTokens(false, {
    styleId: 'glass',
    stylePage: '#FAF8F5',
    styleCard: '#FFFFFF',
    styleEdge: '#DDDDDD',
    interfaceAccent: '#7A5AF8'
  });
  assert.equal(customTokens.page, '#FAF8F5');
  assert.equal(customTokens.surface, '#FFFFFF');
  assert.equal(customTokens.border, '#DDDDDD');
  assert.equal(customTokens.accent, '#7A5AF8');

  // CSS injection attempt is sanitized back to safe v3.5 light page fallback
  const injected = htmlCard.resolveHTMLCardThemeTokens(false, {
    stylePage: 'red;}body{display:none'
  });
  assert.equal(injected.page, '#FFFFFF');
});

test('v3.5 Borderless Seamless Flat + 90/8/2 Semantic Color contract across tokens, renderers, Colors.ets, and ArkUI v14 components', () => {
  assert.equal(htmlCard.HTML_SANDBOX_VERIFIED, false, 'HTML_SANDBOX_VERIFIED must remain strictly false');

  // 1. All 25 --p-* CSS variables match canonical v3.5 Light & Dark defaults
  const lightTokens = htmlCard.resolveHTMLCardThemeTokens(false);
  assert.equal(lightTokens.page, '#FFFFFF');
  assert.equal(lightTokens.canvas, '#FFFFFF');
  assert.equal(lightTokens.surface, '#F6F6F4');
  assert.equal(lightTokens.inset, '#ECECE8');
  assert.equal(lightTokens.ink, '#18181B');
  assert.equal(lightTokens.ink2, '#6E6E75');
  assert.equal(lightTokens.ink3, '#9A9AA2');
  assert.equal(lightTokens.accent, '#3B6399');
  assert.equal(lightTokens.accentInk, '#FFFFFF');
  assert.equal(lightTokens.green, '#397867');
  assert.equal(lightTokens.greenTint, 'rgba(57,120,103,0.09)');
  assert.equal(lightTokens.orange, '#C98A55');
  assert.equal(lightTokens.red, '#BF6550');
  assert.equal(lightTokens.ai, '#6D62A6');
  assert.equal(lightTokens.radiusCard, '20px');
  assert.equal(lightTokens.radiusControl, '12px');

  const darkTokens = htmlCard.resolveHTMLCardThemeTokens(true);
  assert.equal(darkTokens.page, '#0F0F11');
  assert.equal(darkTokens.canvas, '#0F0F11');
  assert.equal(darkTokens.surface, '#18181B');
  assert.equal(darkTokens.inset, '#222226');
  assert.equal(darkTokens.ink, '#F0F0F2');
  assert.equal(darkTokens.ink2, '#A1A1AA');
  assert.equal(darkTokens.ink3, '#6C6C74');
  assert.equal(darkTokens.accent, '#729AD1');
  assert.equal(darkTokens.accentInk, '#111113');
  assert.equal(darkTokens.green, '#5DA590');
  assert.equal(darkTokens.greenTint, 'rgba(93,165,144,0.13)');
  assert.equal(darkTokens.orange, '#D89F6E');
  assert.equal(darkTokens.red, '#DC8671');
  assert.equal(darkTokens.ai, '#9C92D4');
  assert.equal(darkTokens.radiusCard, '20px');
  assert.equal(darkTokens.radiusControl, '12px');

  assert.equal(Object.keys(htmlCard.themeTokensToRecord(lightTokens)).length, 25);
  assert.equal(Object.keys(htmlCard.themeTokensToRecord(darkTokens)).length, 25);

  // 2. ViewV14Render v3.5 semantic palette & metric splitting
  assert.equal(v14Render.resolveV14StripSegmentHex(0, '', 'blue', false), '#3B6399');
  assert.equal(v14Render.resolveV14StripSegmentHex(0, '', 'blue', true), '#729AD1');
  assert.equal(v14Render.resolveV14StripSegmentHex(1, '', 'amber', false), '#C98A55');
  assert.equal(v14Render.resolveV14StripSegmentHex(1, '', 'amber', true), '#D89F6E');

  const activeTileLight = v14Render.resolveV14MatrixTileColors(true, 4, 16, false);
  assert.equal(activeTileLight.valueHex, '#355786');
  assert.match(activeTileLight.backgroundHex, /^rgba\(59,99,153,0\.(08[5-9]|09\d|1[0-3]\d|14[0-5])\)$/);
  const activeTileDark = v14Render.resolveV14MatrixTileColors(true, 8, 16, true);
  assert.equal(activeTileDark.valueHex, '#98B8E3');
  assert.match(activeTileDark.backgroundHex, /^rgba\(114,154,209,0\.(1[2-9]\d|200)\)$/);

  const numLight = v14Render.resolveV14FormulaTermColors('numerator', '', 'blue', false);
  assert.deepEqual(numLight, { inkHex: '#33578A', washHex: '' });
  const numDark = v14Render.resolveV14FormulaTermColors('numerator', '', 'blue', true);
  assert.deepEqual(numDark, { inkHex: '#84A8DC', washHex: '' });

  const denLight = v14Render.resolveV14FormulaTermColors('denominator', '', 'amber', false);
  assert.deepEqual(denLight, { inkHex: '#9F6634', washHex: '' });
  const denDark = v14Render.resolveV14FormulaTermColors('denominator', '', 'amber', true);
  assert.deepEqual(denDark, { inkHex: '#E2B287', washHex: '' });

  const resLight = v14Render.resolveV14FormulaTermColors('result', 'positive', '', false);
  assert.deepEqual(resLight, { inkHex: '#2D6455', washHex: 'rgba(57,120,103,0.09)' });
  const resDark = v14Render.resolveV14FormulaTermColors('result', 'caution', '', true);
  assert.deepEqual(resDark, { inkHex: '#7AC0AB', washHex: 'rgba(93,165,144,0.13)' });

  assert.equal(v14Render.resolveV14DiagramPaintHex('rect', 'positive', '', false), '#397867');
  assert.equal(v14Render.resolveV14DiagramPaintHex('rect', 'caution', '', true), '#5DA590');
  assert.equal(v14Render.resolveV14DiagramPaintHex('line', '', 'red', false), '#BF6550');
  assert.equal(v14Render.resolveV14DiagramPaintHex('line', '', 'red', true), '#DC8671');

  assert.deepEqual(v14Render.splitMetricValueUnit('30.87 FLOP/B'), { main: '30.87', sep: ' ', unit: 'FLOP/B' });
  assert.deepEqual(v14Render.splitMetricValueUnit('19.8%'), { main: '19.8', sep: '', unit: '%' });
  assert.equal(v14Render.splitMetricValueUnit('Memory-Bound'), undefined);

  // 3. ArkUI v14 primitives & AssistantViewCard remain borderless and divider-free
  const primSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantV14Primitives.ets', import.meta.url), 'utf8');
  const viewCardSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantViewCard.ets', import.meta.url), 'utf8');
  const extViewSrc = readFileSync(new URL('../entry/src/main/ets/components/ExtensionView.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(primSrc, /\.border\(/, 'v14 primitives must have zero tile/card strokes');
  assert.doesNotMatch(primSrc, /\bDivider\(/, 'v14 primitives must have zero Divider components');
  assert.match(primSrc, /\.selectedColor\(Colors\.v35SlateIndigo\)/);
  assert.match(primSrc, /\.blockColor\(Colors\.v35SlateIndigo\)/);
  assert.match(primSrc, /isRidgeTick \? 1\.5/);
  assert.match(viewCardSrc, /\.backgroundColor\(Colors\.v35Card\)/);
  assert.match(viewCardSrc, /\.borderRadius\(Tokens\.radiusSheetCard\)/);
  assert.match(viewCardSrc, /unified: true/);
  assert.doesNotMatch(viewCardSrc, /\.border\(|\.shadow\(/);
  assert.match(extViewSrc, /splitMetricValueUnit/);
  assert.match(extViewSrc, /v35InlineButton/);
});

test('Phase 1: debounced ResizeObserver adaptive height clamps [44..640], caps CONTENT_MOST=100_000, and rejects bad frames', () => {
  const nonce = 'nonce-resize-1';
  const doc = htmlCard.buildSandboxedHTMLDocument('<div>content</div>', nonce, false);
  assert.match(doc, /ResizeObserver/);
  assert.match(doc, /CONTENT_MOST=100000/);
  assert.match(doc, /kind:"resize"/);

  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(undefined), undefined);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(0), undefined);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(-20), undefined);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(Number.NaN), undefined);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(Number.POSITIVE_INFINITY), undefined);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(12), 44);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(44), 44);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(285.6), 286);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(640), 640);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(950), 640);
  assert.equal(htmlCard.clampAdaptiveHTMLCardHeight(999_999), 640);

  assert.deepEqual(
    htmlCard.parseHTMLCardResizeMessage(JSON.stringify({ instance: nonce, kind: 'resize', height: 22 }), nonce, true),
    { kind: 'resize', height: 44 }
  );
  assert.deepEqual(
    htmlCard.parseHTMLCardResizeMessage(JSON.stringify({ instance: nonce, kind: 'resize', height: 310 }), nonce, true),
    { kind: 'resize', height: 310 }
  );
  assert.deepEqual(
    htmlCard.parseHTMLCardResizeMessage(JSON.stringify({ instance: nonce, kind: 'resize', height: 500_000 }), nonce, true),
    { kind: 'resize', height: 640 }
  );
  assert.equal(htmlCard.parseHTMLCardResizeMessage(JSON.stringify({ instance: nonce, kind: 'resize', height: 310 }), nonce, false), undefined);
  assert.equal(htmlCard.parseHTMLCardResizeMessage(JSON.stringify({ instance: 'wrong', kind: 'resize', height: 310 }), nonce, true), undefined);
  assert.equal(htmlCard.parseHTMLCardResizeMessage(JSON.stringify({ instance: nonce, kind: 'resize', height: -5 }), nonce, true), undefined);
});

test('Phase 1: intelligent_ui_v1 and visual_answers_density settings, optimistic locks, and de-noised container alignment', async () => {
  assert.equal(labs.LAB_ID_INTELLIGENT_UI_V1, 'intelligent_ui_v1');
  assert.deepEqual(labs.VISUAL_ANSWERS_DENSITY_OPTIONS, ['auto', 'compact', 'text_only']);
  assert.equal(labs.resolveIntelligentUIV1Enabled(undefined), false);
  assert.equal(labs.resolveIntelligentUIV1Enabled({ intelligent_ui_v1: true }), true);
  assert.equal(labs.resolveVisualAnswersDensity(undefined), 'auto');
  assert.equal(labs.resolveVisualAnswersDensity({ visual_answers_density: 'compact' }), 'compact');
  assert.equal(labs.resolveVisualAnswersDensity({ visual_answers_density: 'text_only' }), 'text_only');
  assert.equal(labs.resolveVisualAnswersDensity({ visual_answers_density: 'verbose' }), 'auto');
  assert.deepEqual(labs.buildIntelligentUIV1TogglePayload(true, false), {
    intelligent_ui_v1: true,
    expected_intelligent_ui_v1: false
  });
  assert.deepEqual(labs.buildVisualAnswersDensityPayload('compact', 'auto'), {
    visual_answers_density: 'compact',
    expected_visual_answers_density: 'auto'
  });

  const repo = new DemoRepository();
  const initial = await repo.call('/api/v1/assistant?manager=demo', 'GET');
  assert.equal(initial.intelligent_ui_v1, false);
  assert.equal(initial.visual_answers_density, 'auto');

  const updated = await repo.call('/api/v1/assistant?manager=demo', 'PUT', {
    intelligent_ui_v1: true,
    expected_intelligent_ui_v1: false,
    visual_answers_density: 'compact',
    expected_visual_answers_density: 'auto'
  });
  assert.equal(updated.intelligent_ui_v1, true);
  assert.equal(updated.visual_answers_density, 'compact');

  await assert.rejects(
    repo.call('/api/v1/assistant?manager=demo', 'PUT', {
      intelligent_ui_v1: false,
      expected_intelligent_ui_v1: false
    }),
    { status: 409, code: 'configuration_conflict' }
  );
  await assert.rejects(
    repo.call('/api/v1/assistant?manager=demo', 'PUT', {
      visual_answers_density: 'invalid_mode'
    }),
    { status: 400, code: 'demo_invalid_input' }
  );

  const htmlCardSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantHTMLCard.ets', import.meta.url), 'utf8');
  const viewCardSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantViewCard.ets', import.meta.url), 'utf8');
  assert.ok(htmlCardSrc.includes('resolveHTMLCardThemeTokens'));
  assert.ok(htmlCardSrc.includes('floatingControls'));
  assert.ok(htmlCardSrc.includes('bindContentCover($$this.expanded, this.expandedModal())'));
  assert.ok(htmlCardSrc.includes('parseHTMLCardResizeMessage'));
  assert.ok(viewCardSrc.includes('visualAnswersDensity'));
  assert.ok(viewCardSrc.includes('intelligentUIV1'));
});

// ============================================================================
// Phase 2 Tests: ADR-7 UI v14 Negotiation, $expr 28 Ops, RFC 4.4, Primitives, Stream Protocol 2
// ============================================================================

test('ExtensionUI advertises UI v17 for assistant cards/HTTP and keeps stream v1 at 15', () => {
  assert.equal(ExtensionUIModel.ASSISTANT_CARD_UI_VERSION, 17);
  assert.equal(ExtensionUIModel.STREAM_UI_VERSION, 15);
  assert.equal(ExtensionUIModel.STREAM_PROTOCOL_V2, 2);

  const caps = ExtensionUIModel.assistantCardCapabilities();
  assert.equal(caps.ui_version, 17);
  assert.equal(caps.stream_protocol, 2);
  for (const prim of ['cell_strip', 'matrix_grid', 'diagram', 'formula', 'control_bar']) {
    assert.ok(caps.components.includes(prim), `assistantCardCapabilities missing ${prim}`);
    assert.ok(ExtensionUIModel.streamComponents().includes(prim), `streamComponents missing ${prim}`);
  }
  assert.ok(caps.components.includes('graph'));
});

test('Phase 2: $expr evaluator supports all 28 allowlisted pure ops accurately', () => {
  assert.equal(expr.EXPR_ALLOWLIST_OPS.length, 28);
  const model = {
    a: 10,
    b: 4,
    nested: { x: 7, arr: [10, 20, 30] },
    items: [1, 2, 3],
    mode: 'fast',
    table: { fast: 100, slow: 25 }
  };
  const run = (node) => {
    const r = expr.evalExprNode(node, model);
    assert.equal(r.ok, true, r.error);
    return r.value;
  };

  // Arithmetic (9): add, sub, mul, div, mod, round, clamp, min, max
  assert.equal(run({ $expr: ['add', 1, 2, 3] }), 6);
  assert.equal(run({ $expr: ['sub', 10, 3, 2] }), 5);
  assert.equal(run({ $expr: ['sub', 5] }), -5);
  assert.equal(run({ $expr: ['mul', 2, 3, 4] }), 24);
  assert.equal(run({ $expr: ['div', 10, 4] }), 2.5);
  assert.equal(run({ $expr: ['div', 10, 0] }), null); // div by 0 safe null
  assert.equal(run({ $expr: ['mod', 10, 3] }), 1);
  assert.equal(run({ $expr: ['mod', 10, 0] }), null); // mod by 0 safe null
  assert.equal(run({ $expr: ['round', 3.14159, 2] }), 3.14);
  assert.equal(run({ $expr: ['clamp', 15, 0, 10] }), 10);
  assert.equal(run({ $expr: ['clamp', -5, 0, 10] }), 0);
  assert.equal(run({ $expr: ['min', 8, 2, 5] }), 2);
  assert.equal(run({ $expr: ['max', 8, 2, 5] }), 8);

  // Comparison & logic (10): eq, ne, lt, lte, gt, gte, and, or, not, if
  assert.equal(run({ $expr: ['eq', 5, 5] }), true);
  assert.equal(run({ $expr: ['ne', 5, 6] }), true);
  assert.equal(run({ $expr: ['lt', 3, 5] }), true);
  assert.equal(run({ $expr: ['lte', 5, 5] }), true);
  assert.equal(run({ $expr: ['gt', 6, 5] }), true);
  assert.equal(run({ $expr: ['gte', 5, 5] }), true);
  assert.equal(run({ $expr: ['and', true, 1, 'ok'] }), true);
  assert.equal(run({ $expr: ['and', true, 0] }), false);
  assert.equal(run({ $expr: ['or', false, 0, 'yes'] }), true);
  assert.equal(run({ $expr: ['or', false, null, ''] }), false);
  assert.equal(run({ $expr: ['not', false] }), true);
  assert.equal(run({ $expr: ['if', ['gt', ['get', 'a'], ['get', 'b']], 'bigger', 'smaller'] }), 'bigger');
  assert.equal(run({ $expr: ['if', false, 'yes', 'no'] }), 'no');

  // String & formatting (4): fmt, concat, fixed, percent
  assert.equal(run({ $expr: ['fmt', 'A={0}, B={1}', ['get', 'a'], ['get', 'b']] }), 'A=10, B=4');
  assert.equal(run({ $expr: ['concat', 'v', 14, '-ok'] }), 'v14-ok');
  assert.equal(run({ $expr: ['fixed', 3.14159, 2] }), '3.14');
  assert.equal(run({ $expr: ['percent', 0.19805, 1] }), '19.8%');

  // Array & lookup (5): get, len, map, index, lookup
  assert.equal(run({ $expr: ['get', 'nested.x'] }), 7);
  assert.equal(run({ $expr: ['get', 'nested', 'arr', 2] }), 30);
  assert.equal(run({ $expr: ['len', ['get', 'items']] }), 3);
  assert.equal(run({ $expr: ['len', 'hello😀'] }), 6);
  assert.deepEqual(run({ $expr: ['map', ['get', 'items'], ['mul', ['get', '$item'], 10]] }), [10, 20, 30]);
  assert.equal(run({ $expr: ['index', ['get', 'items'], 1] }), 2);
  assert.equal(run({ $expr: ['lookup', ['get', 'mode'], { fast: 100, slow: 25 }, 0] }), 100);
  assert.equal(run({ $expr: ['lookup', 'missing', { fast: 100 }, 42] }), 42);
});

test('Phase 2: $expr enforces AST depth <= 8, nodes <= 200, single-level map, prototype rejection, and < 1 ms budget fallback', () => {
  // Non-allowlisted operator rejected
  assert.equal(expr.evalExprNode({ $expr: ['eval', '1+1'] }, {}).ok, false);

  // Nested map rejected
  const nestedMap = { $expr: ['map', ['get', 'a'], ['map', ['get', 'b'], ['get', '$item']]] };
  assert.equal(expr.evalExprNode(nestedMap, { a: [1], b: [2] }).ok, false);

  // Prototype-chain keys rejected in get, lookup, DataModel, and Action.set
  for (const badKey of ['__proto__', 'constructor', 'prototype', 'a.__proto__.b', 'x.constructor']) {
    assert.equal(expr.evalExprNode({ $expr: ['get', badKey] }, {}).ok, false, `get ${badKey}`);
    assert.equal(expr.evalExprNode({ $expr: ['lookup', badKey, { ok: 1 }] }, {}).ok, false, `lookup ${badKey}`);
  }
  const badModel = JSON.parse('{"__proto__": {"polluted": true}}');
  assert.equal(expr.validateDataModel(badModel).ok, false);
  assert.equal(expr.validateDataModel({ constructor: 1 }).ok, false);

  // Max AST depth 8 allowed, depth 9 rejected
  let depth8 = 1;
  for (let i = 0; i < 8; i++) depth8 = ['add', depth8, 1];
  assert.equal(expr.validateExprNode(depth8).ok, true);
  const depth9 = ['add', depth8, 1];
  assert.equal(expr.validateExprNode(depth9).ok, false);

  // Max 200 AST nodes enforced
  const args = [];
  for (let i = 0; i < 15; i++) {
    const sub = ['add'];
    for (let j = 0; j < 14; j++) sub.push(1);
    args.push(sub);
  }
  const tooManyNodes = { $expr: ['add', ...args] };
  assert.equal(expr.validateExprNode(tooManyNodes).ok, false);

  // < 1 ms time budget guard + safe fallback
  let clock = 1000;
  const slowClock = () => {
    const cur = clock;
    clock += 0.6; // exceeds 1 ms after 2 ticks
    return cur;
  };
  const timed = expr.evalExprNode(
    { $expr: ['add', ['mul', 2, 3], ['mul', 4, 5]] },
    {},
    { budgetMs: 1, nowMs: slowClock }
  );
  assert.equal(timed.ok, false);
  assert.equal(timed.timedOut, true);
  assert.equal(
    expr.resolveBindableString(
      { $expr: ['fmt', '{0}', ['add', 1, 2]] },
      {},
      'safe-fallback',
      { budgetMs: 1, nowMs: () => { clock += 5; return clock; } }
    ),
    'safe-fallback'
  );

  // DataModel bounds: 128 keys cap, depth 4 cap, array 256 cap, 32 KB cap
  const tooManyKeys = {};
  for (let i = 0; i < 129; i++) tooManyKeys['k' + i] = i;
  assert.equal(expr.validateDataModel(tooManyKeys).ok, false);
  assert.equal(expr.validateDataModel({ a: { b: { c: { d: { e: 1 } } } } }).ok, false);
  assert.equal(expr.validateDataModel({ arr: new Array(257).fill(1) }).ok, false);
  assert.equal(expr.validateDataModel({ big: 'x'.repeat(2001) }).ok, false);
});

test('Phase 2: RFC 4.4 LLM Decode card evaluates exact values for B=1/32/128/256, zero-roundtrip Action.set, and Action.reply bound values', async () => {
  const decodeCard = JSON.parse(
    readFileSync(new URL('../../schema/extension/examples/assistant/v14-llm-decode.json', import.meta.url), 'utf8')
  );
  const matrixCard = JSON.parse(
    readFileSync(new URL('../../schema/extension/examples/View.v14-matrix-grid.json', import.meta.url), 'utf8')
  );

  // Verify matrix_grid, slider control_bar & diagram allowlist rendering helpers
  const sliderItem = matrixCard.sections[0].items.find((it) => it.type === 'control_bar');
  const resolvedSlider = v14Render.resolveControlBar(sliderItem);
  assert.equal(resolvedSlider.kind, 'slider');
  assert.equal(resolvedSlider.bind, 'tile');
  assert.equal(resolvedSlider.min, 8);
  assert.equal(resolvedSlider.max, 64);
  assert.equal(resolvedSlider.step, 8);

  const gridItem = matrixCard.sections[1].items.find((it) => it.type === 'matrix_grid');
  const resolvedGrid = v14Render.resolveMatrixGrid(gridItem, matrixCard.model || {});
  assert.equal(resolvedGrid.title, 'Tile 16×16');
  assert.equal(resolvedGrid.columns, 2);
  assert.deepEqual(resolvedGrid.rowLabels, ['R0', 'R1']);
  assert.deepEqual(resolvedGrid.colLabels, ['C0', 'C1']);
  assert.equal(resolvedGrid.cells.length, 4);
  assert.equal(resolvedGrid.cells[0].value, '16');
  assert.equal(resolvedGrid.cells[0].active, true);

  const unsafeDiagram = v14Render.resolveDiagram({
    type: 'diagram',
    alt: 'test',
    view_box: [0, 0, 100, 50],
    nodes: [
      { kind: 'rect', x: 0, y: 0, w: 20, h: 10, fill_color: 'blue' },
      { kind: 'script', text: 'alert(1)' },
      { kind: 'foreignObject', text: '<img src=x>' },
      { kind: 'path', d: 'M 0 0 L 20 10 Z', stroke_color: 'red' }
    ]
  }, {});
  assert.equal(unsafeDiagram.nodes.length, 2);
  assert.deepEqual(unsafeDiagram.nodes.map((n) => n.kind), ['rect', 'path']);
  assert.equal(v14Render.parseSafeSvgPath('M 0 0 L 20 10 Z').length, 3);

  // Mount RFC 4.4 card on AssistantViewModel
  const calls = [];
  const key = 'view_rfc44';
  const repo = {
    mutations: { blocked: () => [] },
    async call(path, method, body) {
      calls.push({ path, method, body });
      return {
        action: {
          key,
          action: body.action,
          client_msg_id: body.client_msg_id,
          values: body.values,
          revision: 1,
          status: 'sent',
          version: 1,
          kind: 'action'
        }
      };
    }
  };
  const client = {
    profile: { id: 'p-rfc44', manager: 'm-rfc44' },
    features: ['assistant_views'],
    unresolvedWrites: [],
    connected: true,
    scope: () => 'hub:p-rfc44:m-rfc44',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:p-rfc44:m-rfc44',
    target: () => 'conv-rfc44',
    operationBlocked: () => false,
    repo: () => repo
  };
  const feed = {
    owner: 'm-rfc44',
    conversationId: 'conv-rfc44',
    views: { [key]: { id: key, conversation: 'conv-rfc44', version: 1, view: decodeCard } },
    viewActions: {},
    viewBlocks: [],
    async refresh() {}
  };
  const model = AssistantViewModel.acquire(client, feed, { id: 'item-rfc44', view: {} }, key, true);
  assert.equal(model.valid, true);
  assert.equal(model.dataModel.batch, 32);

  const stats = decodeCard.sections[1].items[0].stats;
  const formulaItem = decodeCard.sections[2].items[0];
  const stripItem = decodeCard.sections[2].items[1];
  const diagramItem = decodeCard.sections[2].items[2];
  const controlBarItem = decodeCard.sections[0].items[0];

  const resolvedControl = v14Render.resolveControlBar(controlBarItem);
  assert.equal(resolvedControl.kind, 'pills');
  assert.equal(resolvedControl.bind, 'batch');
  assert.equal(resolvedControl.options.length, 4);

  const expectations = [
    { batch: 1, ai: '1.00 FLOP/B', tone: 'caution', util: '0.6%', tput: '143' },
    { batch: 32, ai: '30.87 FLOP/B', tone: 'caution', util: '19.8%', tput: '4410' },
    { batch: 128, ai: '111.67 FLOP/B', tone: 'caution', util: '71.6%', tput: '15952' },
    { batch: 256, ai: '198.05 FLOP/B', tone: 'positive', util: '100.0%', tput: '22286' }
  ];

  for (const exp of expectations) {
    assert.equal(model.setDataModelValue('batch', exp.batch), true);
    assert.equal(calls.length, 0, 'local control_bar mutation must make zero Hub roundtrips');

    const dm = model.dataModel;
    assert.equal(expr.resolveBindableString(stats[0].value, dm), exp.ai);
    assert.equal(expr.resolveBindableTone(stats[0].tone, dm), exp.tone);
    assert.equal(expr.resolveBindableString(stats[1].value, dm), exp.util);
    assert.equal(expr.resolveBindableString(stats[2].value, dm), exp.tput);

    const f = v14Render.resolveFormula(formulaItem, dm);
    assert.equal(f.terms[4].text, exp.ai);
    assert.equal(f.terms[4].tone, exp.tone);

    const strip = v14Render.resolveCellStrip(stripItem, dm);
    assert.equal(strip.cells.length, 2);
    assert.ok(strip.cells[0].widthRatio > 0 && strip.cells[1].widthRatio > 0);

    const diag = v14Render.resolveDiagram(diagramItem, dm);
    assert.equal(diag.nodes[1].fillTone, exp.tone);
    assert.ok(diag.nodes[1].w > 0 && diag.nodes[1].w <= 288);
  }

  // Zero-roundtrip Action.set via applyLocalSetAction
  assert.equal(model.applyLocalSetAction({ batch: { $expr: ['add', ['get', 'batch'], 0] } }), true);
  assert.equal(calls.length, 0);

  // Persistent Action.reply resolves bound `values.selected_batch` against current View.model (256)
  await model.performAction('apply-batch', 'ask_selected_batch');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].body.action, 'ask_selected_batch');
  assert.deepEqual(calls[0].body.values, { selected_batch: '256' });
});

test('Phase 2: stream protocol 2 (assistant_surface_stream) applies incremental patches and enforces read-only lock before Hub-registered surface_commit', async () => {
  const beginFixture = JSON.parse(
    readFileSync(new URL('../../schema/extension/examples/SurfaceStreamFrame.v14-begin.json', import.meta.url), 'utf8')
  );
  const patchModelFixture = JSON.parse(
    readFileSync(new URL('../../schema/extension/examples/SurfaceStreamFrame.v14-patch-model.json', import.meta.url), 'utf8')
  );
  const commitFixture = JSON.parse(
    readFileSync(new URL('../../schema/extension/examples/SurfaceStreamFrame.v14-commit.json', import.meta.url), 'utf8')
  );

  const store = new surfaceStream.SurfaceStreamStore();
  const conv = 'conv-stream2';
  const sid = beginFixture.surface_id;

  // 1. surface_begin -> streaming, readonly=true
  let r = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: sid,
    readonly: true,
    frame: beginFixture
  });
  assert.equal(r.ok, true);
  assert.equal(r.state, 'streaming');
  assert.equal(r.readonly, true);
  assert.equal(r.registered, false);

  // Out-of-order seq rejected
  const stale = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: sid,
    readonly: true,
    frame: { ...patchModelFixture, seq: 1 }
  });
  assert.equal(stale.ok, false);

  // 2. patch_model (RFC 7396 merge patch)
  r = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: sid,
    readonly: true,
    frame: patchModelFixture
  });
  assert.equal(r.ok, true);
  assert.equal(store.get(sid).modelSnapshot().batch, 128);

  // 3. patch_section + patch_item (including local Action.set and persistent Action.reply)
  r = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: sid,
    readonly: true,
    frame: {
      op: 'patch_section',
      protocol: 2,
      surface_id: sid,
      seq: 3,
      section_key: 'sec-1',
      title: 'Live Controls'
    }
  });
  assert.equal(r.ok, true);

  r = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: sid,
    readonly: true,
    frame: {
      op: 'patch_item',
      protocol: 2,
      surface_id: sid,
      seq: 4,
      section_key: 'sec-1',
      item_key: 'local-btn',
      item: {
        type: 'button',
        key: 'local-btn',
        title: 'Bump Batch',
        action: { id: 'bump', set: { batch: { $expr: ['mul', ['get', 'batch'], 2] } } }
      }
    }
  });
  assert.equal(r.ok, true);

  r = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: sid,
    readonly: true,
    frame: {
      op: 'patch_item',
      protocol: 2,
      surface_id: sid,
      seq: 5,
      section_key: 'sec-1',
      item_key: 'reply-btn',
      item: {
        type: 'button',
        key: 'reply-btn',
        title: 'Send Result',
        action: { id: 'send', reply: 'Use selected batch', values: { batch: { $expr: ['fmt', '{0}', ['get', 'batch']] } } }
      }
    }
  });
  assert.equal(r.ok, true);

  // Mount in AssistantViewModel while streaming: local Action.set works, persistent Action.reply is locked!
  const calls = [];
  const client = {
    profile: { id: 'p-s2', manager: 'm-s2' },
    features: ['assistant_views'],
    unresolvedWrites: [],
    connected: true,
    scope: () => 'hub:p-s2:m-s2',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:p-s2:m-s2',
    target: () => conv,
    operationBlocked: () => false,
    repo: () => ({
      mutations: { blocked: () => [] },
      call: async (path, method, body) => {
        calls.push({ path, method, body });
        return { action: { key: sid, action: body.action, client_msg_id: body.client_msg_id, values: body.values, revision: 1, status: 'sent', version: 1, kind: 'action' } };
      }
    })
  };
  const feed = {
    owner: 'm-s2',
    conversationId: conv,
    views: {},
    viewActions: {},
    viewBlocks: [],
    surfaceReducer: (k) => store.get(k),
    async refresh() {}
  };

  let vm = AssistantViewModel.acquire(client, feed, { id: 'item-s2', view: {} }, sid, true);
  assert.equal(vm.valid, true);
  assert.equal(vm.isSurfaceReadOnly, true);
  assert.equal(vm.canInteract(), false, 'persistent interactions must stay read-only locked before surface_commit');

  // Local Action.set succeeds during streaming with zero network roundtrips
  await vm.performAction('local-btn', 'bump');
  assert.equal(vm.dataModel.batch, 256);
  assert.equal(calls.length, 0);

  // Persistent Action.reply is silently ignored/blocked while read-only
  await vm.performAction('reply-btn', 'send');
  assert.equal(calls.length, 0);

  // 4. Hub-registered surface_commit unlocks persistent actions!
  r = store.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: sid,
    readonly: false,
    frame: { ...commitFixture, seq: 6, registered: true, view_key: sid, version: 1 }
  });
  assert.equal(r.ok, true);
  assert.equal(r.state, 'committed');
  assert.equal(r.readonly, false);
  assert.equal(r.registered, true);

  vm = AssistantViewModel.acquire(client, feed, { id: 'item-s2', view: {} }, sid, true);
  assert.equal(vm.isSurfaceReadOnly, false);
  assert.equal(vm.canInteract(), true);
  await vm.performAction('reply-btn', 'send');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].body.action, 'send');

  // 5. surface_abort closes safely to fallback with readonly=true
  const abortStore = new surfaceStream.SurfaceStreamStore();
  abortStore.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: 'surf-abort',
    readonly: true,
    frame: { ...beginFixture, surface_id: 'surf-abort', seq: 1 }
  });
  const aborted = abortStore.applyEnvelope({
    type: 'assistant_surface_stream',
    conversation: conv,
    surface_id: 'surf-abort',
    readonly: true,
    frame: {
      op: 'surface_abort',
      protocol: 2,
      surface_id: 'surf-abort',
      seq: 2,
      reason: 'validation_failed',
      fallback: 'Plain fallback after abort'
    }
  });
  assert.equal(aborted.ok, true);
  assert.equal(aborted.state, 'aborted');
  assert.equal(aborted.readonly, true);
  assert.equal(abortStore.get('surf-abort').fallbackText(), 'Plain fallback after abort');
});

// ============================================================================
// Phase 3 Tests: SEP-1865 JSON-RPC 2.0 Host Bridge, window.persona.host v1.1, Throttled morphdom
// ============================================================================

test('Phase 3: buildSandboxedHTMLDocument exposes frozen window.persona.host v1.1 and morphdom hooks', () => {
  const doc = htmlCard.buildSandboxedHTMLDocument('<div id="root"></div>', 'nonce-p3', true, {
    displayModes: ['inline', 'side_panel', 'fullscreen'],
    mcpAppsReady: true,
    morphThrottleMs: 80
  });
  assert.match(doc, /"bridgeVersion":"1\.1"/);
  assert.match(doc, /"tier":"tier1"/);
  assert.match(doc, /"mcpAppsReady":true/);
  assert.match(doc, /"displayModes":\["inline","side_panel","fullscreen"\]/);
  assert.match(doc, /window\.__personaApplyMorph=function/);
  assert.match(doc, /window\.__personaApplyTheme=function/);
  assert.match(doc, /window\.__personaDeliverRpc=function/);
  assert.match(doc, /MORPH_MS=80/);
});

test('Phase 3: McpAppsHostBridge enforces SEP-1865 JSON-RPC 2.0 lifecycle, confirmation routing, URL allowlist, and credential stripping', () => {
  const nonce = 'nonce-mcp-1';
  const lightTheme = htmlCard.resolveHTMLCardThemeTokens(false);
  const darkTheme = htmlCard.resolveHTMLCardThemeTokens(true);
  const bridge = new mcpBridge.McpAppsHostBridge(nonce, {
    dark: false,
    theme: lightTheme,
    locale: 'zh-CN',
    containerWidth: 390,
    displayMode: 'inline',
    availableDisplayModes: ['inline', 'fullscreen']
  }, 75);
  const allowUrl = (u) => !!assistantViewOpenTarget(u);

  const post = (payload, mainFrame = true, inst = nonce) =>
    bridge.handleGuestEnvelope(JSON.stringify({ instance: inst, kind: 'rpc', payload }), mainFrame, allowUrl);

  // Wrong nonce / subframe rejected
  assert.equal(post({ jsonrpc: '2.0', id: 1, method: 'ui/initialize', params: {} }, false), undefined);
  assert.equal(post({ jsonrpc: '2.0', id: 1, method: 'ui/initialize', params: {} }, true, 'wrong-nonce'), undefined);

  // ui/initialize
  const initRes = post({ jsonrpc: '2.0', id: 1, method: 'ui/initialize', params: {} });
  assert.equal(initRes.kind, 'initialized');
  assert.equal(bridge.isInitialized(), true);
  assert.equal(initRes.response.jsonrpc, '2.0');
  assert.equal(initRes.response.id, 1);
  assert.equal(initRes.response.result.protocolVersion, mcpBridge.SEP_1865_PROTOCOL_VERSION);
  assert.equal(initRes.response.result.hostContext.networkBlocked, true);
  assert.equal(initRes.response.result.hostContext.tier, 'tier1');
  assert.equal(initRes.response.result.hostContext.theme['--p-accent'], lightTheme.accent);

  // ui/size-changed clamps [44..640] & caps CONTENT_MOST
  const szSmall = post({ jsonrpc: '2.0', id: 2, method: 'ui/size-changed', params: { height: 10 } });
  assert.equal(szSmall.kind, 'resize');
  assert.equal(szSmall.height, 44);
  const szHuge = post({ jsonrpc: '2.0', id: 3, method: 'ui/size-changed', params: { height: 250_000 } });
  assert.equal(szHuge.kind, 'resize');
  assert.equal(szHuge.height, 640);

  // ui/notifications/tool-input-partial throttles within 50-100ms & locks write actions
  const p1 = bridge.buildToolInputPartialNotification({ step: 1, cookie: 'secret-cookie' }, 1000);
  assert.ok(p1);
  assert.equal(p1.method, 'ui/notifications/tool-input-partial');
  assert.equal(p1.params.arguments.cookie, undefined);
  assert.equal(bridge.isWritesLocked(), true);
  assert.equal(bridge.buildToolInputPartialNotification({ step: 2 }, 1030), undefined, 'throttled within 75ms window');
  assert.ok(bridge.buildToolInputPartialNotification({ step: 3 }, 1080), 'emits after throttle window');

  // ui/message blocked while partial tool input is streaming
  const lockedMsg = post({ jsonrpc: '2.0', id: 4, method: 'ui/message', params: { text: 'Early send' } });
  assert.equal(lockedMsg.kind, 'none');
  assert.equal(lockedMsg.response.error.code, -32001);

  // Full ui/notifications/tool-input strips credentials and unlocks writes
  const fullInput = bridge.buildToolInputNotification({
    query: 'roofline',
    authorization: 'Bearer xyz',
    hub_token: 'secret',
    nested: { token: 'drop-me', ok: true }
  });
  assert.equal(fullInput.method, 'ui/notifications/tool-input');
  assert.deepEqual(fullInput.params.arguments, { query: 'roofline', nested: { ok: true } });
  assert.equal(bridge.isWritesLocked(), false);

  // ui/message routes strictly to native reply confirmation flow
  const msgRes = post({
    jsonrpc: '2.0',
    id: 5,
    method: 'ui/message',
    params: { content: [{ type: 'text', text: '  Run benchmark  ' }] }
  });
  assert.equal(msgRes.kind, 'request');
  assert.deepEqual(msgRes.request, { kind: 'reply', text: 'Run benchmark', url: '' });
  assert.equal(msgRes.response.result.requiresConfirmation, true);

  // ui/open-link enforces https:// & persona:// allowlist and routes to confirmation
  const badLink = post({ jsonrpc: '2.0', id: 6, method: 'ui/open-link', params: { url: 'javascript:alert(1)' } });
  assert.equal(badLink.kind, 'none');
  assert.equal(badLink.response.error.code, -32602);
  const goodLink = post({ jsonrpc: '2.0', id: 7, method: 'ui/open-link', params: { url: 'https://example.com/docs' } });
  assert.equal(goodLink.kind, 'request');
  assert.deepEqual(goodLink.request, { kind: 'open', text: '', url: 'https://example.com/docs' });

  // ui/request-display-mode maps pip -> fullscreen on phone
  const dmRes = post({ jsonrpc: '2.0', id: 8, method: 'ui/request-display-mode', params: { mode: 'pip' } });
  assert.equal(dmRes.kind, 'display_mode');
  assert.equal(dmRes.displayMode, 'fullscreen');
  assert.equal(dmRes.response.result.mode, 'fullscreen');

  // ui/notifications/host-context-changed pushes dark theme tokens
  const ctxChanged = bridge.buildHostContextChangedNotification({
    dark: true,
    theme: darkTheme,
    locale: 'zh-CN',
    containerWidth: 720,
    displayMode: 'fullscreen',
    availableDisplayModes: ['inline', 'fullscreen']
  });
  assert.equal(ctxChanged.method, 'ui/notifications/host-context-changed');
  assert.equal(ctxChanged.params.colorScheme, 'dark');
  assert.equal(ctxChanged.params.theme['--p-surface'], darkTheme.surface);
});

test('Phase 3: StreamingHTMLMorphBuffer throttles within 50-100ms, defers scripts during streaming, and hydrates on finalize', () => {
  assert.equal(mcpBridge.clampMorphThrottleMs(10), 50);
  assert.equal(mcpBridge.clampMorphThrottleMs(250), 100);
  assert.equal(mcpBridge.clampMorphThrottleMs(75), 75);

  const buf = new mcpBridge.StreamingHTMLMorphBuffer(80);
  const f1 = buf.pushChunk('<style>.a{color:var(--p-ink)}</style><div>1</div><script>bad()</script>', 1000);
  assert.ok(f1);
  assert.equal(f1.finalized, false);
  assert.equal(f1.scriptsDeferred, true);
  assert.equal(f1.html, '<style>.a{color:var(--p-ink)}</style><div>1</div>');

  // Coalesced inside 80ms window
  assert.equal(buf.pushChunk('<div>2</div><script>partial(', 1020), undefined);
  assert.equal(buf.pushChunk('<div>3</div><script>unclosed', 1050), undefined);
  assert.equal(buf.hasPending(), true);
  assert.equal(buf.flushIfReady(1060), undefined);

  // Flushes after 80ms window with unclosed trailing script stripped
  const f2 = buf.flushIfReady(1090);
  assert.ok(f2);
  assert.equal(f2.finalized, false);
  assert.equal(f2.scriptsDeferred, true);
  assert.equal(f2.html, '<div>3</div>');

  // Finalize delivers complete HTML + deferred scripts immediately
  const f3 = buf.finalize('<div>4</div><script>init();</script>', 1100);
  assert.equal(f3.finalized, true);
  assert.equal(f3.scriptsDeferred, false);
  assert.equal(f3.html, '<div>4</div><script>init();</script>');
  assert.equal(buf.isFinalized(), true);
  assert.equal(buf.emittedFrames(), 3);
});

test('Phase 2: patch_section preserves omitted title/footer and reorders via before_section; patch_item reorders existing items via before_item', () => {
  const sid = 'surf-patch-reorder';
  const reducer = new surfaceStream.SurfaceStreamReducer(sid);
  const apply = (frame) => reducer.applyFrame({ protocol: 2, surface_id: sid, ...frame });

  assert.equal(apply({ op: 'surface_begin', seq: 1, ui_version: 14, fallback: 'Reorder fallback' }).ok, true);
  assert.equal(apply({ op: 'patch_section', seq: 2, section_key: 's1', title: 'Alpha', footer: 'Alpha foot' }).ok, true);
  assert.equal(apply({ op: 'patch_section', seq: 3, section_key: 's2', title: 'Beta', footer: 'Beta foot' }).ok, true);
  assert.equal(apply({ op: 'patch_section', seq: 4, section_key: 's3', title: 'Gamma', footer: 'Gamma foot' }).ok, true);

  // Partial patch_section with only footer preserves title
  assert.equal(apply({ op: 'patch_section', seq: 5, section_key: 's1', footer: 'Alpha foot v2' }).ok, true);
  // Partial patch_section with only title preserves footer
  assert.equal(apply({ op: 'patch_section', seq: 6, section_key: 's2', title: 'Beta v2' }).ok, true);
  // Reorder existing section earlier (s3 before s1) while omitting both title & footer preserves both
  assert.equal(apply({ op: 'patch_section', seq: 7, section_key: 's3', before_section: 's1' }).ok, true);
  // Order is now [s3, s1, s2]
  let view = reducer.buildView();
  assert.deepEqual(view.sections.map((s) => s.key), ['s3', 's1', 's2']);
  assert.equal(view.sections[0].title, 'Gamma');
  assert.equal(view.sections[0].footer, 'Gamma foot');
  assert.equal(view.sections[1].title, 'Alpha');
  assert.equal(view.sections[1].footer, 'Alpha foot v2');
  assert.equal(view.sections[2].title, 'Beta v2');
  assert.equal(view.sections[2].footer, 'Beta foot');

  // Reorder existing section later (s3 before s2 -> [s1, s3, s2])
  assert.equal(apply({ op: 'patch_section', seq: 8, section_key: 's3', before_section: 's2' }).ok, true);
  assert.deepEqual(reducer.buildView().sections.map((s) => s.key), ['s1', 's3', 's2']);

  // Self-referencing and unknown before_section leave order and metadata untouched
  assert.equal(apply({ op: 'patch_section', seq: 9, section_key: 's3', before_section: 's3' }).ok, true);
  assert.equal(apply({ op: 'patch_section', seq: 10, section_key: 's3', before_section: 'missing' }).ok, true);
  view = reducer.buildView();
  assert.deepEqual(view.sections.map((s) => s.key), ['s1', 's3', 's2']);
  assert.equal(view.sections[1].title, 'Gamma');
  assert.equal(view.sections[1].footer, 'Gamma foot');

  // patch_item reordering on existing items (earlier, later, self-ref, unknown target)
  const item = (k, label) => ({ type: 'text', key: k, text: label });
  assert.equal(apply({ op: 'patch_item', seq: 11, section_key: 's1', item_key: 'i1', item: item('i1', 'One') }).ok, true);
  assert.equal(apply({ op: 'patch_item', seq: 12, section_key: 's1', item_key: 'i2', item: item('i2', 'Two') }).ok, true);
  assert.equal(apply({ op: 'patch_item', seq: 13, section_key: 's1', item_key: 'i3', item: item('i3', 'Three') }).ok, true);

  // Move existing i3 before i1 -> [i3, i1, i2]
  assert.equal(apply({
    op: 'patch_item', seq: 14, section_key: 's1', item_key: 'i3', before_item: 'i1', item: item('i3', 'Three*')
  }).ok, true);
  assert.deepEqual(reducer.buildView().sections[0].items.map((it) => [it.key, it.text]), [
    ['i3', 'Three*'], ['i1', 'One'], ['i2', 'Two']
  ]);

  // Move existing i3 later (before i2) -> [i1, i3, i2]
  assert.equal(apply({
    op: 'patch_item', seq: 15, section_key: 's1', item_key: 'i3', before_item: 'i2', item: item('i3', 'Three**')
  }).ok, true);
  assert.deepEqual(reducer.buildView().sections[0].items.map((it) => [it.key, it.text]), [
    ['i1', 'One'], ['i3', 'Three**'], ['i2', 'Two']
  ]);

  // Self-referencing and unknown before_item keep position while updating item content
  assert.equal(apply({
    op: 'patch_item', seq: 16, section_key: 's1', item_key: 'i3', before_item: 'i3', item: item('i3', 'Three-self')
  }).ok, true);
  assert.equal(apply({
    op: 'patch_item', seq: 17, section_key: 's1', item_key: 'i3', before_item: 'unknown-item', item: item('i3', 'Three-unk')
  }).ok, true);
  assert.deepEqual(reducer.buildView().sections[0].items.map((it) => [it.key, it.text]), [
    ['i1', 'One'], ['i3', 'Three-unk'], ['i2', 'Two']
  ]);
});

test('Phase 2: expandSvgPathSegments consumes all repeated implicit SVG coordinate tuples across M/m, L/l, H/h, V/v, Q/q, C/c, and Z/z', () => {
  // Compact multi-segment absolute path: M (with implicit L pairs), H (2 coords), V (2 coords), Q (2 tuples), C (2 tuples), Z + relative l
  const absPath = 'M 10 20 30 40 50 60 H 70 90 V 80 100 Q 95 110 100 120 110 130 120 140 C 125 145 130 150 135 155 140 160 145 165 150 170 Z l 5 5';
  const absSegs = v14Render.expandSvgPathSegments(v14Render.parseSafeSvgPath(absPath));
  assert.deepEqual(absSegs, [
    { op: 'moveTo', args: [10, 20] },
    { op: 'lineTo', args: [30, 40] },
    { op: 'lineTo', args: [50, 60] },
    { op: 'lineTo', args: [70, 60] },
    { op: 'lineTo', args: [90, 60] },
    { op: 'lineTo', args: [90, 80] },
    { op: 'lineTo', args: [90, 100] },
    { op: 'quadraticCurveTo', args: [95, 110, 100, 120] },
    { op: 'quadraticCurveTo', args: [110, 130, 120, 140] },
    { op: 'bezierCurveTo', args: [125, 145, 130, 150, 135, 155] },
    { op: 'bezierCurveTo', args: [140, 160, 145, 165, 150, 170] },
    { op: 'closePath', args: [] },
    // Z resets current point back to subpath origin (10, 20), so relative l 5 5 lands at (15, 25)
    { op: 'lineTo', args: [15, 25] }
  ]);

  // Compact multi-segment relative path: m (with implicit l pairs), h (2 coords), v (2 coords), q (2 tuples), c (2 tuples), z
  const relPath = 'm 5 5 10 0 0 10 h 5 -2 v 8 4 q 2 2 4 0 2 -2 4 0 c 1 0 2 0 3 3 1 1 2 2 3 3 z';
  const relSegs = v14Render.expandSvgPathSegments(v14Render.parseSafeSvgPath(relPath));
  assert.deepEqual(relSegs, [
    { op: 'moveTo', args: [5, 5] },
    { op: 'lineTo', args: [15, 5] },
    { op: 'lineTo', args: [15, 15] },
    { op: 'lineTo', args: [20, 15] },
    { op: 'lineTo', args: [18, 15] },
    { op: 'lineTo', args: [18, 23] },
    { op: 'lineTo', args: [18, 27] },
    { op: 'quadraticCurveTo', args: [20, 29, 22, 27] },
    { op: 'quadraticCurveTo', args: [24, 25, 26, 27] },
    { op: 'bezierCurveTo', args: [27, 27, 28, 27, 29, 30] },
    { op: 'bezierCurveTo', args: [30, 31, 31, 32, 32, 33] },
    { op: 'closePath', args: [] }
  ]);

  // Verify AssistantV14Primitives.ets delegates traceSvgPath to expandSvgPathSegments
  const primSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantV14Primitives.ets', import.meta.url), 'utf8');
  assert.match(primSrc, /expandSvgPathSegments\(commands\)/);
});

test('Phase 2: ViewExpr fmt performs single-pass substitution, caps fmt/concat at 32 KB, and eq/ne compare arrays and objects structurally', () => {
  // Single-pass fmt must not re-expand placeholders present in substituted argument values
  const fmtRes = expr.evalExprNode(
    { $expr: ['fmt', '{0}: {1} ({9}) [{01}]', ['get', 'label'], ['get', 'value']] },
    { label: 'template {1}', value: 'ACTUAL' }
  );
  assert.equal(fmtRes.ok, true, fmtRes.error);
  assert.equal(fmtRes.value, 'template {1}: ACTUAL ({9}) [{01}]');

  // fmt and concat must fail closed past DATA_MODEL_BYTES_MOST (32 KB) to prevent amplification OOM
  const chunk = 'a'.repeat(2000);
  const fmtOversize = expr.evalExprNode(
    { $expr: ['fmt', '{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}', ['get', 'chunk']] },
    { chunk }
  );
  assert.equal(fmtOversize.ok, false, 'fmt exceeding 32 KB must fail closed');
  assert.equal(
    expr.resolveBindableString(
      { $expr: ['fmt', '{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}', ['get', 'chunk']] },
      { chunk },
      'fallback-label'
    ),
    'fallback-label'
  );

  const concatFive = ['concat', ['get', 'chunk'], ['get', 'chunk'], ['get', 'chunk'], ['get', 'chunk'], ['get', 'chunk']];
  const concatOversize = expr.evalExprNode(
    { $expr: ['concat', concatFive, concatFive, concatFive, ['get', 'chunk'], ['get', 'chunk']] },
    { chunk }
  );
  assert.equal(concatOversize.ok, false, 'concat exceeding 32 KB must fail closed');

  // Exact 32 KB boundary succeeds
  const exactChunk = 'b'.repeat(2048);
  const exactFmt = expr.evalExprNode(
    { $expr: ['fmt', '{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}{0}', ['get', 'c']] },
    { c: exactChunk }
  );
  assert.equal(exactFmt.ok, true, exactFmt.error);
  assert.equal(exactFmt.value.length, 32768);

  // Structural equality for arrays and plain objects (matching sdk/go/wire/expr.go)
  const model = {
    tags: ['alpha', 'beta'],
    sameTags: ['alpha', 'beta'],
    diffTags: ['alpha', 'gamma'],
    metaA: { x: 1, nested: [true, 'k'] },
    metaB: { nested: [true, 'k'], x: 1 },
    metaDiff: { x: 1, nested: [false, 'k'] }
  };
  assert.equal(expr.evalExprNode({ $expr: ['eq', ['get', 'tags'], ['get', 'sameTags']] }, model).value, true);
  assert.equal(expr.evalExprNode({ $expr: ['ne', ['get', 'tags'], ['get', 'sameTags']] }, model).value, false);
  assert.equal(expr.evalExprNode({ $expr: ['eq', ['get', 'tags'], ['map', ['get', 'sameTags'], ['get', '$item']]] }, model).value, true);
  assert.equal(expr.evalExprNode({ $expr: ['eq', ['get', 'tags'], ['get', 'diffTags']] }, model).value, false);
  assert.equal(expr.evalExprNode({ $expr: ['eq', ['get', 'metaA'], ['get', 'metaB']] }, model).value, true);
  assert.equal(expr.evalExprNode({ $expr: ['ne', ['get', 'metaA'], ['get', 'metaB']] }, model).value, false);
  assert.equal(expr.evalExprNode({ $expr: ['eq', ['get', 'metaA'], ['get', 'metaDiff']] }, model).value, false);
});

test('ViewExpr mergeDataModelPatch preserves existing null fields, avoids aliasing in applySetAction, and guards percent overflow', () => {
  const store = new expr.ViewDataModelStore({
    selected: null,
    count: 1,
    filter: { tag: null, active: true },
    nested: { label: 'orig' }
  });

  // Unrelated RFC 7396 merge patch must preserve root & nested null values instead of turning them into {}
  assert.equal(store.applyMergePatch({ count: 2, filter: { active: false } }), true);
  assert.equal(store.get('selected'), null);
  assert.equal(store.get('count'), 2);
  assert.deepEqual(store.get('filter'), { tag: null, active: false });
  assert.equal(
    expr.evalExprNode({ $expr: ['eq', ['get', 'selected'], null] }, store.snapshot()).value,
    true
  );

  // Explicit null in patch still deletes the key per RFC 7396
  assert.equal(store.applyMergePatch({ count: null }), true);
  assert.equal(store.get('count'), undefined);

  // Undefined property in merge patch must not throw in JSON.parse(JSON.stringify(undefined))
  assert.deepEqual(expr.mergeDataModelPatch({ a: 1, b: null }, { c: undefined }), { a: 1, b: null });

  // applySetAction clones non-null values rather than aliasing nested objects in model
  assert.equal(store.applySetAction({ copy: { $expr: ['get', 'nested'] } }), true);
  assert.deepEqual(store.get('copy'), { label: 'orig' });
  assert.notEqual(store.get('copy'), store.get('nested'));

  // percent scaling overflow returns "" instead of "Infinity%" (matching sdk/go/wire/expr.go)
  const pctOverflow = expr.evalExprNode({ $expr: ['percent', 1e308, 1] }, {});
  assert.equal(pctOverflow.ok, true);
  assert.equal(pctOverflow.value, '');
});

test('Phase 3: McpAppsBridge sanitizes credentials inside tool-arg arrays, strips partial <script tags while streaming, and enforces availableDisplayModes', () => {
  const nonce = 'nonce-mcp-sec';
  const lightTheme = htmlCard.resolveHTMLCardThemeTokens(false);
  const inlineOnlyBridge = new mcpBridge.McpAppsHostBridge(nonce, {
    dark: false,
    theme: lightTheme,
    locale: 'en-US',
    containerWidth: 360,
    displayMode: 'inline',
    availableDisplayModes: ['inline']
  });

  // 1. Credentials nested inside arrays (and nested arrays) must be stripped
  const payload = JSON.parse(JSON.stringify({
    query: 'ok',
    requests: [
      { url: 'https://example.com', authorization: 'Bearer leak', token: 'secret-1', api_key: 'sk-leak' },
      [{ cookie: 'sid=leak', access_token: 'tok', safe: 42 }]
    ],
    client_secret: 'shh'
  }));
  const note = inlineOnlyBridge.buildToolInputNotification(payload);
  assert.deepEqual(note.params.arguments, {
    query: 'ok',
    requests: [
      { url: 'https://example.com' },
      [{ safe: 42 }]
    ]
  });

  // 2. Partial opening <script tags split across streaming chunks must be stripped & deferred
  assert.equal(mcpBridge.stripScriptsForStreaming('<div>1</div><script type="module"'), '<div>1</div>');
  assert.equal(mcpBridge.stripScriptsForStreaming('<div>1</div><script'), '<div>1</div>');
  assert.equal(mcpBridge.stripScriptsForStreaming('<div>1</div><script>x()</script foo><p>after</p>'), '<div>1</div><p>after</p>');
  assert.equal(mcpBridge.stripScriptsForStreaming('<scripture>keep</scripture>'), '<scripture>keep</scripture>');

  const morphBuf = new mcpBridge.StreamingHTMLMorphBuffer(50);
  const partialFrame = morphBuf.pushChunk('<div>1</div><script type="module"', 1000);
  assert.ok(partialFrame);
  assert.equal(partialFrame.html, '<div>1</div>');
  assert.equal(partialFrame.scriptsDeferred, true);

  // 3. ui/request-display-mode must not grant fullscreen/pip when fullscreen is not in availableDisplayModes
  const post = (p) => inlineOnlyBridge.handleGuestEnvelope(
    JSON.stringify({ instance: nonce, kind: 'rpc', payload: p }),
    true,
    () => true
  );
  const fsRes = post({ jsonrpc: '2.0', id: 1, method: 'ui/request-display-mode', params: { mode: 'fullscreen' } });
  assert.equal(fsRes.displayMode, 'inline');
  assert.equal(fsRes.response.result.mode, 'inline');
  const pipRes = post({ jsonrpc: '2.0', id: 2, method: 'ui/request-display-mode', params: { mode: 'pip' } });
  assert.equal(pipRes.displayMode, 'inline');
  assert.equal(pipRes.response.result.mode, 'inline');
});
