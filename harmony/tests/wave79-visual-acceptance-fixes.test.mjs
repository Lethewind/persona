import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';
import { helperPath as coreHelper } from './support/host-replay.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const harmonyRoot = path.resolve(__dirname, '..');
const etsRoot = path.join(harmonyRoot, 'entry', 'src', 'main', 'ets');
const resourcesRoot = path.join(harmonyRoot, 'entry', 'src', 'main', 'resources');
const ohosTestRoot = path.join(harmonyRoot, 'entry', 'src', 'ohosTest', 'ets');

function readText(absPath) {
  return fs.readFileSync(absPath, 'utf8');
}

function readColorValue(themeDir, name) {
  const doc = JSON.parse(readText(path.join(resourcesRoot, themeDir, 'element', 'color.json')));
  const entry = doc.color.find((item) => item.name === name);
  assert.ok(entry, `missing color ${name} in ${themeDir}`);
  return entry.value;
}

globalThis.__w79CoreSort = (input) => {
  const payload = Buffer.from(input);
  const frame = Buffer.alloc(5);
  frame.writeUInt32LE(payload.length + 1, 0);
  frame[4] = 10;
  const result = spawnSync(coreHelper, [], {
    input: Buffer.concat([frame, payload]),
    encoding: 'buffer',
    timeout: 10000,
    maxBuffer: 32 * 1024 * 1024
  });
  if (result.error || result.status !== 0) throw new Error('core helper failed');
  const size = result.stdout.readUInt32LE(0);
  const body = result.stdout.subarray(5, 4 + size).toString('utf8');
  if (size < 1 || result.stdout[4] !== 1) throw new Error('core rejected input: ' + body);
  return body;
};

const stubs = new Map([
  ['w79-stub:core', 'export default { coreProjectSort(input) { return globalThis.__w79CoreSort(input); } };'],
  ['w79-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false) {
        super(code || 'request_failed'); this.status = status; this.code = code;
        this.resultUnknown = resultUnknown; this.resultPending = resultPending;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['w79-stub:local-store', 'export class LocalStore {}'],
  ['w79-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { throw new Error("demo_mutation_store_must_not_be_used"); } }'],
  ['w79-stub:arkts', 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_core_ohos.so') return { url: 'w79-stub:core', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w79-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w79-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w79-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w79-stub:arkts', shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (!/\.[a-z]+$/i.test(base.pathname)) {
        const etsUrl = new URL(base.href + '.ets');
        const tsUrl = new URL(base.href + '.ts');
        if (fs.existsSync(fileURLToPath(etsUrl))) return { url: etsUrl.href, shortCircuit: true };
        if (fs.existsSync(fileURLToPath(tsUrl))) return { url: tsUrl.href, shortCircuit: true };
      }
      return { url: base.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('/AgentListAdapter.ts') || url.endsWith('/AgentListProjection.ts')) {
      const source = fs.readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { AgentViewCore } = await import('../entry/src/main/ets/models/AgentViews.ets');
const { hostAgentViews } = await import('./agent-view-core.mjs');
AgentViewCore.fallback = hostAgentViews;
const { AgentWorkspace } = await import('../entry/src/main/ets/models/AgentWorkspace.ets');
const {
  BANNER_STACK_GAP_VP,
  isCallReturnPillVisible,
  computeCallReturnPillTopPadding,
  computeActiveRecordingBannerTopPadding
} = await import('../entry/src/main/ets/core/ShellBannerLayout.ts');
const { ShellBannerMetrics } = await import('../entry/src/main/ets/models/ShellBannerMetrics.ets');
const { meetsWcagAA } = await import('../entry/src/main/ets/core/VisualMorphMatrix.ts');

test('Wave 79: DemoRepository /api/v1/workspaces satisfies ProjectCatalog contract and notes work/repo_root', async () => {
  const repo = new DemoRepository();
  const res = await repo.call('/api/v1/workspaces', 'GET');
  assert.ok(Array.isArray(res.workspaces) && res.workspaces.length >= 2);
  assert.deepEqual(res.errors, []);
  assert.equal(res.stale, false);

  for (const row of res.workspaces) {
    assert.ok(typeof row.machine_id === 'string' && row.machine_id.length > 0, 'machine_id required');
    assert.ok(typeof row.source === 'string' && row.source.length > 0, 'source required');
    assert.ok(typeof row.source_id === 'string' && row.source_id.length > 0, 'source_id required');
    assert.ok(typeof row.project_path === 'string' && row.project_path.length > 0, 'project_path required');
    assert.ok(typeof row.project_name === 'string' && row.project_name.length > 0, 'project_name required');
    assert.equal(row.online, true);
    assert.equal(row.available, true);
  }

  const sessions = await repo.sessions();
  const notesAgent = sessions.find((s) => s.id === 'demo-agent-notes');
  assert.ok(notesAgent, 'demo-agent-notes must exist');
  assert.equal(notesAgent.data().repo_root, '/demo/Notes');
  assert.equal(notesAgent.data().space_name, 'Notes');
  assert.equal(notesAgent.data().work.phase, 'done');
  assert.deepEqual(notesAgent.data().work.artifacts[1], { kind: 'commit', ref: '9faede56d' });
  assert.deepEqual(notesAgent.data().work.artifacts[2], { kind: 'branch', ref: 'feat/harmony-wave27c-code-diagrams-closeout' });

  const releaseAgent = sessions.find((s) => s.id === 'demo-agent-review');
  assert.ok(releaseAgent, 'demo-agent-review must exist');
  assert.equal(releaseAgent.data().repo_root, '/demo/ReleaseDesk');
});

test('Wave 79: AgentWorkspace.open on DemoRepository decodes cleanly in Rust core and includes demo-agent-notes', async () => {
  const repo = new DemoRepository();
  const sessions = await repo.sessions();
  const machines = await repo.machines();
  const client = {
    demo: true, connected: true, ready: true, sessionsReady: true, directoryReady: true, directoryLoading: false,
    profile: { id: 'demo', manager: 'demo', name: 'Local demo' },
    selected: { kind: '' },
    sessions, directorySessions: sessions, machines, directoryMachines: machines,
    features: [], showBotmux: false, showBotmuxSupported: false, hideAgentIntroducedUnread: false,
    hasAnyQuietUnreadActive: () => false, hasBroadQuietUnreadActive: () => false,
    scope: () => 'demo', connectionGeneration: () => 1, owns: () => true, repo: () => repo,
    directoryOwners: () => [client], directoryOwnerFor: () => client, refreshDirectory: async () => {},
    loadView: async () => '', saveView: async () => {}, observeEvents: () => () => {}
  };
  const ws = new AgentWorkspace(undefined, 'repo');
  try {
    await ws.open(client);
    assert.equal(ws.error, '');
    assert.ok(ws.sourceRows.length >= 3, `expected >= 3 sourceRows, got ${ws.sourceRows.length}`);
    assert.ok(ws.groups.length > 0, `expected > 0 groups, got ${ws.groups.length}`);
    const notesRow = ws.sourceRows.find((r) => r.id === 'demo-agent-notes');
    assert.ok(notesRow, 'demo-agent-notes must be in sourceRows');
    assert.equal(notesRow.data().repo_root, '/demo/Notes');
    const inGroups = ws.groups.some((g) => g.rows.some((m) => m.id === 'demo-agent-notes'));
    assert.ok(inGroups, 'demo-agent-notes must appear in projected groups');
  } finally {
    ws.hide();
  }
});

test('Wave 79: ShellBannerLayout & ShellBannerMetrics enforce dynamic height invariants across all combinations', () => {
  const base = {
    hasProfile: true,
    overlayVisible: false,
    voiceActive: false,
    viewingActiveVoiceChat: false,
    hasMinimizedCall: false,
    remoteLiveCallCount: 0,
    starterCallPhase: 'idle'
  };

  assert.equal(isCallReturnPillVisible(base), false);
  assert.equal(isCallReturnPillVisible({ ...base, hasProfile: false, remoteLiveCallCount: 1 }), false);
  assert.equal(isCallReturnPillVisible({ ...base, overlayVisible: true, remoteLiveCallCount: 1 }), false);
  assert.equal(isCallReturnPillVisible({ ...base, voiceActive: true, viewingActiveVoiceChat: true }), false);
  assert.equal(isCallReturnPillVisible({ ...base, voiceActive: true, viewingActiveVoiceChat: false }), true);
  assert.equal(isCallReturnPillVisible({ ...base, hasMinimizedCall: true }), true);
  assert.equal(isCallReturnPillVisible({ ...base, remoteLiveCallCount: 1 }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'opening' }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'still_opening' }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'binding' }), true);
  assert.equal(isCallReturnPillVisible({ ...base, starterCallPhase: 'opening', voiceActive: true, viewingActiveVoiceChat: true }), false);

  // Verify dynamic height reservation across 1, 2, 3 remote rows and combined stacks in compact & wide, demo & live, and nonzero compactNavInset
  for (const isWide of [false, true]) {
    for (const isDemo of [false, true]) {
      for (const compactNavInset of (isWide ? [0] : [0, 56])) {
        for (const demoHeight of [0, 44, 76]) {
          for (const callHeight of [40, 88, 136, 148]) {
            const callTop = computeCallReturnPillTopPadding(isWide, isDemo, compactNavInset, demoHeight);
            const normalRecTop = isDemo ? (demoHeight > 0 ? demoHeight : (isWide ? 46 : 48)) : 0;
            const recPad = computeActiveRecordingBannerTopPadding({
              callPillVisible: true,
              callPillTopVp: callTop,
              callPillHeightVp: callHeight,
              demoStripHeightVp: demoHeight,
              isDemo,
              isWide
            });
            if (isDemo && demoHeight > 0) {
              assert.ok(callTop >= demoHeight + BANNER_STACK_GAP_VP, `call overlaps demo: wide=${isWide} inset=${compactNavInset} demoH=${demoHeight} callTop=${callTop}`);
            }
            if (!isWide && compactNavInset > 0) {
              assert.ok(callTop >= compactNavInset, `call violates compactNavInset: inset=${compactNavInset} callTop=${callTop}`);
            }
            assert.ok(
              normalRecTop + recPad >= callTop + callHeight + BANNER_STACK_GAP_VP,
              `rec overlaps call: wide=${isWide} demo=${isDemo} inset=${compactNavInset} demoH=${demoHeight} callH=${callHeight}`
            );
          }
        }
      }
    }
  }

  // Verify ShellBannerMetrics lifecycle transitions without restart (appear -> grow -> disappear -> demo exit)
  const metrics = new ShellBannerMetrics();
  metrics.setDemoStripHeight(44);
  metrics.syncCallOverlay(true, false, true, 0);
  metrics.setCallPillHeight(40);
  const singlePad = metrics.activeRecordingBannerTopPadding(4);
  metrics.setCallPillHeight(128);
  const multiPad = metrics.activeRecordingBannerTopPadding(4);
  assert.ok(multiPad >= singlePad + 88, `expected multi-row padding growth, single=${singlePad} multi=${multiPad}`);

  // Max accessibility font scale (3.2x)
  metrics.setDemoStripHeight(76);
  metrics.setCallPillHeight(84);
  const callTop32 = metrics.callReturnPillTopPadding();
  const recPad32 = metrics.activeRecordingBannerTopPadding(4);
  assert.ok(callTop32 >= 76 + BANNER_STACK_GAP_VP);
  assert.ok(76 + recPad32 >= callTop32 + 84 + BANNER_STACK_GAP_VP);

  // Call disappears -> height resets and recording banner returns to defaultTopVp
  metrics.syncCallOverlay(false, false, true, 0);
  assert.equal(metrics.callPillHeightVp, 0);
  assert.equal(metrics.activeRecordingBannerTopPadding(4), 4);

  // Demo exits & non-finite resilience
  metrics.setDemoStripHeight(Number.NaN);
  assert.equal(metrics.demoStripHeightVp, 0);
  metrics.setCallPillHeight(-10);
  assert.equal(metrics.callPillHeightVp, 0);
  metrics.setCallPillHeight(Number.POSITIVE_INFINITY);
  assert.equal(metrics.callPillHeightVp, 0);
  metrics.reset();
  assert.equal(metrics.activeRecordingBannerTopPadding(6), 6);
});

test('Wave 79: Commit metadata Colors.secondary meets WCAG AA >= 4.5:1 on both Light and Dark surfaces', () => {
  const lightFg = readColorValue('base', 'persona_secondary');
  const lightSurface = readColorValue('base', 'persona_surface');
  const lightSheetCard = readColorValue('base', 'persona_sheet_card');
  const darkFg = readColorValue('dark', 'persona_secondary');
  const darkSurface = readColorValue('dark', 'persona_surface');
  const darkSheetCard = readColorValue('dark', 'persona_sheet_card');

  assert.ok(meetsWcagAA(lightFg, lightSurface, false), `Light ${lightFg} on ${lightSurface} failed AA`);
  assert.ok(meetsWcagAA(lightFg, lightSheetCard, false), `Light ${lightFg} on ${lightSheetCard} failed AA`);
  assert.ok(meetsWcagAA(darkFg, darkSurface, false), `Dark ${darkFg} on ${darkSurface} failed AA`);
  assert.ok(meetsWcagAA(darkFg, darkSheetCard, false), `Dark ${darkFg} on ${darkSheetCard} failed AA`);
});

test('Wave 79: Static boundaries, dynamic metrics wiring, concentric pill geometry, and hardened Wave79 acceptance', () => {
  const indexSrc = readText(path.join(etsRoot, 'pages', 'Index.ets'));
  const convSrc = readText(path.join(etsRoot, 'components', 'Conversation.ets'));
  const overlaySrc = readText(path.join(etsRoot, 'components', 'ShellOverlayHost.ets'));
  const hostsSrc = readText(path.join(etsRoot, 'pages', 'IndexSheetHosts.ets'));
  const pillSrc = readText(path.join(etsRoot, 'components', 'CallReturnPill.ets'));
  const removalSrc = readText(path.join(etsRoot, 'components', 'RemovalActions.ets'));
  const wfSrc = readText(path.join(etsRoot, 'components', 'RolePipelineWorkflowCard.ets'));
  const testAbilitySrc = readText(path.join(ohosTestRoot, 'testability', 'TestAbility.ets'));
  const listTestSrc = readText(path.join(ohosTestRoot, 'test', 'List.test.ets'));
  const w79Src = readText(path.join(ohosTestRoot, 'test', 'Wave79Acceptance.test.ets'));

  assert.ok(indexSrc.split('\n').length < 6800, `Index.ets too large: ${indexSrc.split('\n').length}`);
  assert.ok(convSrc.split('\n').length < 6500, `Conversation.ets too large: ${convSrc.split('\n').length}`);
  assert.match(overlaySrc, /isCallReturnPillVisible\(/);
  assert.match(overlaySrc, /computeCallReturnPillTopPadding\(/);
  assert.match(overlaySrc, /shellBannerMetrics/);
  assert.match(hostsSrc, /bannerMetrics\.activeRecordingBannerTopPadding\(/);
  assert.match(pillSrc, /shellBannerMetrics\.setCallPillHeight\(/);
  assert.match(pillSrc, /\.controlSize\(ControlSize\.SMALL\)/);
  assert.match(pillSrc, /\.constraintSize\(\{ minHeight: 32 \}\)/);
  assert.match(pillSrc, /\.borderRadius\(20\)/);
  assert.match(removalSrc, /shellBannerMetrics\.setDemoStripHeight\(/);
  assert.match(removalSrc, /demo\.theme\.dark/);
  assert.match(removalSrc, /demo\.theme\.light/);
  assert.equal(wfSrc.includes('Colors.tertiary'), false);
  assert.match(testAbilitySrc, /Wave79CoreE2E#/);
  assert.match(testAbilitySrc, /Wave79VisualAcceptance#/);
  assert.match(testAbilitySrc, /wave79CoreTests\(\)/);
  assert.match(testAbilitySrc, /wave79VisualTests\(\)/);
  assert.match(listTestSrc, /wave79CoreTests/);
  assert.equal(listTestSrc.includes('wave79VisualTests'), false);
  assert.match(w79Src, /demo\.banner\.strip/);
  assert.match(w79Src, /call\.return\.container/);
  assert.match(w79Src, /chat\.decisions\.position/);
  assert.match(w79Src, /chat\.transcript/);
  assert.match(w79Src, /shell\.fold\.inspector/);
  assert.match(w79Src, /fold\.inspector\.toggle/);
  assert.match(w79Src, /wave79ExpectInspector/);
  assert.match(w79Src, /fileIo\.statSync/);
  assert.match(w79Src, /ensureThemeMode\(/);
  assert.match(w79Src, /Timed out waiting for component to disappear:/);
  const waitOrScrollBody = w79Src.slice(
    w79Src.indexOf('async function waitOrScrollForId'),
    w79Src.indexOf('async function dismissPermissionDialogs')
  );
  assert.equal(waitOrScrollBody.includes('Launch poll delay failed'), false);
  assert.match(w79Src, /const deadline = Date\.now\(\) \+ Math\.max\(0, timeoutMs\);/);
  assert.match(w79Src, /expect\(scroll !== undefined\)\.assertTrue\(\);/);
  assert.match(w79Src, /expect\(panel !== undefined\)\.assertTrue\(\);/);
});
