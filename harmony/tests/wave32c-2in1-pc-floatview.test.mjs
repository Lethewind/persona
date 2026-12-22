import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const testDir = dirname(fileURLToPath(import.meta.url));
const mainRoot = resolve(testDir, '../entry/src/main');
const etsRoot = resolve(mainRoot, 'ets');
const resRoot = resolve(mainRoot, 'resources');

class MockLocalStorage {
  constructor(init = {}) {
    this.map = new Map(Object.entries(init));
  }
  get(key) {
    return this.map.get(key);
  }
  set(key, value) {
    this.map.set(key, value);
  }
  setOrCreate(key, value) {
    this.map.set(key, value);
  }
}
globalThis.LocalStorage = MockLocalStorage;

const stubs = new Map([
  ['w32c-stub:desktop-ext', `
    export const statusBarManager = {
      addToStatusBar() {},
      removeFromStatusBar() {},
      updateStatusBarMenu() {},
      async updateStatusBarHoverTips() {},
      on() {},
      off() {},
      async isStatusBarCapabilitySupported() { return false; }
    };
    export default statusBarManager;
  `],
  ['w32c-stub:ability-kit', `
    export const abilityAccessCtrl = {
      createAtManager() {
        return { requestPermissionsFromUser: async () => ({ authResults: [0] }) };
      }
    };
    export const common = {};
  `],
  ['w32c-stub:basic-kit', `
    export const deviceInfo = { deviceType: 'phone' };
    export const emitter = {};
    export const screenLock = { isScreenLocked: async () => false };
  `],
  ['w32c-stub:image-kit', `
    export const image = {
      PixelMapFormat: { RGBA_8888: 3 },
      createPixelMap: async () => ({ release: async () => {} })
    };
  `],
  ['w32c-stub:arkui', `
    export const display = { getDefaultDisplaySync: () => ({ width: 1920, height: 1080, densityPixels: 2 }) };
    export const floatView = {
      FloatViewTemplateType: { ROUNDED_RECTANGLE: 0, HORIZONTAL_BAR: 1 },
      FloatViewState: { STARTED: 1, HIDDEN: 2, STOPPED: 3, IN_SIDEBAR: 4, IN_FLOATING_BALL: 5, ERROR: 6 },
      isFloatViewEnabled: () => false
    };
    export const window = {};
  `],
  ['w32c-stub:strings', 'export function tr(k) { return k; }'],
  ['w32c-stub:wire', `
    export class ResourceRow {
      constructor(id = '', title = '', kind = '') {
        this.id = id;
        this.title = title;
        this.kind = kind;
        this.machine = '';
        this.session = '';
        this.manager = '';
        this.state = '';
        this.rawData = {};
      }
      data() { return this.rawData; }
      key() { return [this.kind, this.machine, this.id].join('|'); }
    }
    export const Wire = {
      bool: (obj, key) => Boolean(obj && obj[key]),
      text: (obj, key, fb = '') => (obj && typeof obj[key] === 'string' ? obj[key] : fb)
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.DeskTopExtensionKit') return { url: 'w32c-stub:desktop-ext', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w32c-stub:ability-kit', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w32c-stub:basic-kit', shortCircuit: true };
    if (specifier === '@kit.ImageKit') return { url: 'w32c-stub:image-kit', shortCircuit: true };
    if (specifier === '@kit.ArkUI') return { url: 'w32c-stub:arkui', shortCircuit: true };
    if (specifier === '../design/Strings') return { url: 'w32c-stub:strings', shortCircuit: true };
    if (specifier === '../models/Wire') return { url: 'w32c-stub:wire', shortCircuit: true };
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts'))) {
      if (specifier.startsWith('.')) {
        if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
          return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
        }
        const etsUrl = new URL(specifier + '.ets', context.parentURL);
        if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
        const tsUrl = new URL(specifier + '.ts', context.parentURL);
        if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const mw = await import('../entry/src/main/ets/core/MultiWindowState.ts');
const { NativeDesktopStatusBar } = await import('../entry/src/main/ets/platform/NativeDesktopStatusBar.ets');
const { NativeFloatWindow } = await import('../entry/src/main/ets/platform/NativeFloatWindow.ets');
const { ResourceRow } = await import('w32c-stub:wire');

function readMain(rel) {
  return readFileSync(resolve(mainRoot, rel), 'utf8');
}

const SAMPLE_STRINGS = {
  appTitle: 'Persona',
  disconnectedLabel: 'Disconnected',
  lockedSummary: 'Locked — details hidden',
  needsYouBadge: '{count} needs you',
  workingBadge: '{count} working',
  unreadBadge: '{count} unread',
  allCaughtUp: 'All caught up',
  menuOpenMainChat: 'Open Main Chat',
  menuJumpNeedsYou: 'Jump to Needs You',
  menuToggleQuickCommand: 'Toggle Quick Command',
  menuDetachCode: 'Detach Code Window',
  menuDockCode: 'Dock Code Window'
};

function makeFakeModel(opts = {}) {
  const hubId = opts.hubId ?? 'hub-1';
  const manager = opts.manager ?? 'mgr-a';
  const scope = opts.scope ?? `scope:${hubId}:${manager}`;
  return {
    profile: { id: hubId, manager },
    connected: opts.connected ?? true,
    demo: opts.demo ?? false,
    directoryReady: true,
    directorySessions: opts.sessions ?? [],
    sessions: opts.sessions ?? [],
    directoryMachines: opts.machines ?? [],
    machines: opts.machines ?? [],
    scope: () => scope,
    phoneNeedsYouBadge: () => opts.badgeCount ?? 0
  };
}

test('1. module.json5 enables 2in1 target + FLOAT_VIEW permission and main_pages.json registers DetachedWindowPage', () => {
  const moduleJson = JSON.parse(readMain('module.json5'));
  assert.deepEqual(moduleJson.module.deviceTypes, ['phone', 'tablet', '2in1']);

  const floatPerm = moduleJson.module.requestPermissions.find((p) => p.name === 'ohos.permission.FLOAT_VIEW');
  assert.ok(floatPerm, 'module.json5 must declare ohos.permission.FLOAT_VIEW');
  assert.equal(floatPerm.reason, '$string:float_view_reason');
  assert.deepEqual(floatPerm.usedScene, { abilities: ['EntryAbility'], when: 'inuse' });

  const mainPages = JSON.parse(readMain('resources/base/profile/main_pages.json'));
  assert.ok(mainPages.src.includes('pages/DetachedWindowPage'), 'main_pages.json must register pages/DetachedWindowPage');

  const pageWrapper = readMain('ets/pages/DetachedWindowPage.ets');
  assert.match(pageWrapper, /@Entry/);
  assert.match(pageWrapper, /DetachedWindowContent/);
});

test('2. MultiWindowState projects PC status bar payloads, enforces screen-lock privacy redaction, and guards subwindow eligibility/cleanup', () => {
  assert.equal(mw.isDesktop2in1Device('2in1'), true);
  assert.equal(mw.isDesktop2in1Device('phone'), false);
  assert.equal(mw.isTabletOr2in1Device('tablet'), true);
  assert.equal(mw.isTabletOr2in1Device('2in1'), true);
  assert.equal(mw.canShowPopOutControls(true, false, 366), false);
  assert.equal(mw.canShowPopOutControls(false, true, 1280), true);
  assert.equal(mw.canShowPopOutControls(true, false, 1060), true);

  // No hub -> disconnected projection with zero counts
  const emptyProj = mw.projectDesktopStatusBarPayload({
    hubId: '',
    scope: '',
    connected: false,
    demo: false,
    screenLocked: false,
    needsYou: 4,
    working: 2,
    unread: 1,
    topPendingTitle: 'Secret Prompt'
  }, SAMPLE_STRINGS);
  assert.equal(emptyProj.connected, false);
  assert.equal(emptyProj.needsYou, 0);
  assert.equal(emptyProj.topPendingTitle, '');
  assert.ok(!emptyProj.hoverTips.includes('Secret Prompt'));

  // Unlocked connected hub -> full counts + clamped hoverTips (<= 128 chars)
  const longTitle = 'A'.repeat(160);
  const liveProj = mw.projectDesktopStatusBarPayload({
    hubId: 'hub-1',
    scope: 'scope:hub-1',
    connected: true,
    demo: false,
    screenLocked: false,
    needsYou: 2,
    working: 3,
    unread: 1,
    topPendingTitle: longTitle,
    topPendingMachine: 'mac-studio',
    topPendingSession: 'sess-1'
  }, SAMPLE_STRINGS);
  assert.equal(liveProj.connected, true);
  assert.equal(liveProj.needsYou, 2);
  assert.equal(liveProj.working, 3);
  assert.equal(liveProj.unread, 1);
  assert.equal(liveProj.redacted, false);
  assert.ok(liveProj.hoverTips.length >= 1 && liveProj.hoverTips.length <= 128);
  assert.ok(liveProj.hoverTips.includes('2 needs you'));

  // Screen-lock redaction -> strips pending titles/machine/session from projection and hoverTips
  const lockedProj = mw.projectDesktopStatusBarPayload({
    hubId: 'hub-1',
    scope: 'scope:hub-1',
    connected: true,
    demo: false,
    screenLocked: true,
    needsYou: 2,
    working: 3,
    unread: 1,
    topPendingTitle: 'Deploy prod secrets',
    topPendingMachine: 'prod-box',
    topPendingSession: 'sess-9'
  }, SAMPLE_STRINGS);
  assert.equal(lockedProj.redacted, true);
  assert.equal(lockedProj.topPendingTitle, '');
  assert.equal(lockedProj.topPendingMachine, '');
  assert.equal(lockedProj.topPendingSession, '');
  assert.ok(!lockedProj.hoverTips.includes('Deploy prod secrets'));
  assert.ok(!lockedProj.hoverTips.includes('prod-box'));
  assert.ok(lockedProj.hoverTips.includes('Locked'));

  const lockedMenu = mw.buildDesktopStatusBarMenuSpecs(lockedProj, false, SAMPLE_STRINGS);
  assert.deepEqual(lockedMenu.map((m) => m.menuCode), [
    'open_main_chat',
    'jump_needs_you',
    'toggle_quick_command',
    'detach_code_window'
  ]);
  assert.equal(lockedMenu[1].title, 'Jump to Needs You');

  const unlockedMenu = mw.buildDesktopStatusBarMenuSpecs(liveProj, true, SAMPLE_STRINGS);
  assert.equal(unlockedMenu[1].title, 'Jump to Needs You (2)');
  assert.equal(unlockedMenu[3].title, 'Dock Code Window');

  // Subwindow eligibility checks
  assert.equal(mw.canOpenDetachedSubwindow('code', {
    hubId: 'hub-1', scope: 's1', connected: true, demo: false,
    machineId: 'm1', sessionId: 'sess-1', windowWidthVp: 1280, isPCOrTablet: true
  }), true);
  assert.equal(mw.canOpenDetachedSubwindow('code', {
    hubId: 'hub-1', scope: 's1', connected: true, demo: false,
    machineId: 'm1', sessionId: '', windowWidthVp: 1280, isPCOrTablet: true
  }), false);
  assert.equal(mw.canOpenDetachedSubwindow('screen', {
    hubId: 'hub-1', scope: 's1', connected: true, demo: false,
    machineId: 'm1', sessionId: '', windowWidthVp: 1280, isPCOrTablet: true
  }), true);
  assert.equal(mw.canOpenDetachedSubwindow('screen', {
    hubId: 'hub-1', scope: 's1', connected: true, demo: false,
    machineId: 'm1', sessionId: '', windowWidthVp: 366, isPCOrTablet: false
  }), false);

  // Scope switch / disconnect / forgetHub cleanup selection
  let snap = mw.createInitialMultiWindowSnapshot();
  snap = mw.registerDetachedSubwindow(snap, {
    kind: 'code', windowName: 'persona_sub_code', hubId: 'hub-1', manager: 'm',
    scope: 'scope:1', machineId: 'm1', sessionId: 's1', title: 'Code', tab: 0, openedAtMs: 1
  });
  snap = mw.registerDetachedSubwindow(snap, {
    kind: 'screen', windowName: 'persona_sub_screen', hubId: 'hub-2', manager: 'm',
    scope: 'scope:2', machineId: 'm2', sessionId: '', title: 'Screen', tab: 0, openedAtMs: 2
  });
  assert.equal(mw.subwindowsToCloseOnScopeChange(snap, 'scope:1', 'hub-1').length, 1);
  assert.equal(mw.subwindowsToCloseOnForgetHub(snap, 'hub-1').map((d) => d.kind).join(','), 'code');
  assert.equal(mw.subwindowsToCloseOnDisconnect(snap, 'hub-2', 'scope:2', false).map((d) => d.kind).join(','), 'screen');

  // Geometry clamping & FloatView size limits
  const geom = mw.resolveSubwindowGeometry('code', 1920, 1080, 2);
  assert.ok(geom.widthPx >= 640 && geom.widthPx <= 1920);
  assert.ok(geom.heightPx >= 480 && geom.heightPx <= 1080);
  const fvSize = mw.resolveFloatViewSizePx({ minWidth: 300, minHeight: 200, maxWidth: 800, maxHeight: 400 }, 3);
  assert.equal(fvSize.widthPx, 800);
  assert.equal(fvSize.heightPx, 400);
});

test('3. NativeDesktopStatusBar gracefully no-ops on phone/unsupported devices and routes 2in1 menus, redaction, forgetProfile, and shutdown', async () => {
  // 3A. Phone / unsupported fallback
  const phoneBar = new NativeDesktopStatusBar();
  const phoneCalls = [];
  phoneBar.setAdapterForTest({
    canUseStatusBar: () => false,
    isCapabilitySupported: async () => false,
    isScreenLocked: async () => false,
    createIconPair: async () => { phoneCalls.push('createIcon'); return undefined; },
    releaseIconPair: () => {},
    addToStatusBar: () => { phoneCalls.push('add'); },
    removeFromStatusBar: () => { phoneCalls.push('remove'); },
    updateStatusBarMenu: () => { phoneCalls.push('updateMenu'); },
    updateStatusBarHoverTips: async () => { phoneCalls.push('updateTips'); },
    onIconClick: () => { phoneCalls.push('onIcon'); },
    offIconClick: () => {},
    onRightMenuClick: () => { phoneCalls.push('onMenu'); },
    offRightMenuClick: () => {}
  });
  const okPhone = await phoneBar.initialize({});
  assert.equal(okPhone, false);
  assert.equal(phoneBar.supported, false);
  assert.equal(phoneBar.registered, false);
  await phoneBar.updateProjection({
    hubId: 'hub-1', scope: 's1', connected: true, demo: false, screenLocked: false,
    needsYou: 1, working: 0, unread: 0, topPendingTitle: 'Alpha'
  });
  assert.deepEqual(phoneCalls, [], 'unsupported device must never touch statusBarManager');

  // 3B. 2in1 PC full lifecycle
  const pcBar = new NativeDesktopStatusBar();
  const state = {
    locked: false,
    added: [],
    menus: [],
    tips: [],
    removed: 0,
    released: 0,
    iconClickCb: null,
    rightMenuCb: null,
    actions: []
  };
  pcBar.setAdapterForTest({
    canUseStatusBar: () => true,
    isCapabilitySupported: async () => true,
    isScreenLocked: async () => state.locked,
    createIconPair: async () => ({ white: { kind: 'w' }, black: { kind: 'b' } }),
    releaseIconPair: (icons) => { if (icons) state.released++; },
    addToStatusBar: (_ctx, item) => { state.added.push(item); },
    removeFromStatusBar: () => { state.removed++; },
    updateStatusBarMenu: (_ctx, menus) => { state.menus.push(menus); },
    updateStatusBarHoverTips: async (_ctx, tip) => { state.tips.push(tip); },
    onIconClick: (cb) => { state.iconClickCb = cb; },
    offIconClick: (cb) => { if (state.iconClickCb === cb) state.iconClickCb = null; },
    onRightMenuClick: (cb) => { state.rightMenuCb = cb; },
    offRightMenuClick: (cb) => { if (state.rightMenuCb === cb) state.rightMenuCb = null; }
  });
  pcBar.setActionHandler((action) => state.actions.push(action));

  assert.equal(await pcBar.initialize({}), true);
  assert.equal(pcBar.registered, true);
  assert.equal(state.added.length, 1);
  assert.equal(state.added[0].statusBarGroupMenu[0].length, 4);

  const row = new ResourceRow('s1', 'Fix Auth Bug', 'session');
  row.machine = 'mac-1';
  row.state = 'needs_you';
  const model = makeFakeModel({ sessions: [row] });
  await pcBar.syncFromModel(model, {});
  assert.equal(pcBar.projection.needsYou, 1);
  assert.equal(pcBar.projection.topPendingTitle, 'Fix Auth Bug');
  assert.ok(state.tips.at(-1).includes('Fix Auth Bug'));

  // Screen lock -> redacted immediately
  state.locked = true;
  await pcBar.syncFromModel(model, {});
  assert.equal(pcBar.projection.redacted, true);
  assert.equal(pcBar.projection.topPendingTitle, '');
  assert.ok(!state.tips.at(-1).includes('Fix Auth Bug'));

  // Quick menu callbacks route back into EntryAbility/ClientModel signals
  state.rightMenuCb({ data: { menuCode: 'jump_needs_you' } });
  state.rightMenuCb({ data: { menuCode: 'toggle_quick_command' } });
  state.rightMenuCb({ data: { menuCode: 'detach_code_window' } });
  state.iconClickCb({});
  assert.deepEqual(state.actions, ['jump_needs_you', 'toggle_quick_command', 'detach_code_window', 'open_main_chat']);
  assert.equal(pcBar.quickCommandSignal, 1);
  assert.equal(pcBar.detachCodeSignal, 1);

  // forgetProfile removes status bar item and unregisters listeners
  await pcBar.forgetProfile('hub-1', 'hub-1');
  assert.equal(pcBar.registered, false);
  assert.equal(state.removed, 1);
  assert.equal(state.iconClickCb, null);
  assert.equal(state.rightMenuCb, null);

  await pcBar.shutdown();
  assert.equal(state.released, 1);
});

test('4. NativeFloatWindow guards phone fallbacks, drives API 26 floatView & createSubWindow, and cleans up on close/disconnect/scope/forget/destroy', async () => {
  // 4A. Phone / unsupported fallbacks
  const phoneFw = new NativeFloatWindow();
  phoneFw.setAdapterForTest({
    isSessionManagerAvailable: () => false,
    isFloatViewEnabled: () => false,
    getFloatViewLimits: () => undefined,
    requestFloatViewPermission: async () => false,
    createFloatView: async () => undefined,
    createSubWindow: async () => undefined,
    getDisplayMetrics: () => ({ widthPx: 1080, heightPx: 2400, density: 3 }),
    getDeviceType: () => 'phone',
    showMainWindow: async () => {}
  });
  phoneFw.bindWindowStage({}, {});
  assert.equal(phoneFw.floatViewSupported, false);
  assert.equal(phoneFw.isPCOrTablet(), false);
  assert.equal(await phoneFw.openFloatPulse({
    hubId: 'hub-1', scope: 's1', connected: true, needsYou: 1, working: 0, unread: 0,
    topPendingTitle: 'X', topPendingMachine: 'm1', topPendingSession: 's1'
  }), false);
  assert.equal(phoneFw.lastErrorCode, 'float_unsupported');

  const sessRow = new ResourceRow('sess-1', 'Refactor API', 'session');
  sessRow.machine = 'm1';
  const owner = makeFakeModel({ sessions: [sessRow] });
  assert.equal(await phoneFw.openSubWindow({
    kind: 'code', owner, row: sessRow, windowWidthVp: 366
  }), false);
  assert.equal(phoneFw.lastErrorCode, 'subwindow_ineligible');

  // 4B. API 26 floatView + createSubWindow full lifecycle on 2in1 PC
  const fw = new NativeFloatWindow();
  const fvEvents = [];
  let fvStateCb = null;
  const subWins = new Map();
  let mainShown = 0;

  fw.setAdapterForTest({
    isSessionManagerAvailable: () => true,
    isFloatViewEnabled: () => true,
    getFloatViewLimits: () => ({ minWidth: 400, minHeight: 200, maxWidth: 1000, maxHeight: 600 }),
    requestFloatViewPermission: async () => true,
    createFloatView: async () => ({
      setUIContext: async (path, storage) => fvEvents.push({ op: 'setUIContext', path, mode: storage.get('mode') }),
      setWindowSize: async (size) => fvEvents.push({ op: 'setWindowSize', size }),
      start: async () => fvEvents.push({ op: 'start' }),
      stop: async () => fvEvents.push({ op: 'stop' }),
      restoreMainWindow: async (params) => fvEvents.push({ op: 'restoreMainWindow', params }),
      onStateChange: (cb) => { fvStateCb = cb; },
      offStateChange: (cb) => { if (fvStateCb === cb) fvStateCb = null; }
    }),
    createSubWindow: async (_stage, name) => {
      const rec = { name, loaded: null, resized: null, moved: null, shown: 0, destroyed: 0, closeCb: null };
      subWins.set(name, rec);
      return {
        loadContent: async (path, storage) => { rec.loaded = { path, mode: storage.get('mode'), scope: storage.get('scope') }; },
        resize: async (w, h) => { rec.resized = { w, h }; },
        moveWindowTo: async (x, y) => { rec.moved = { x, y }; },
        showWindow: async () => { rec.shown++; },
        destroyWindow: async () => { rec.destroyed++; },
        onSubWindowClose: (cb) => { rec.closeCb = cb; },
        offSubWindowClose: (cb) => { if (rec.closeCb === cb) rec.closeCb = null; }
      };
    },
    getDisplayMetrics: () => ({ widthPx: 2560, heightPx: 1600, density: 2 }),
    getDeviceType: () => '2in1',
    showMainWindow: async () => { mainShown++; }
  });
  fw.bindWindowStage({ getMainWindowSync: () => ({}) }, {});

  assert.equal(fw.floatViewSupported, true);
  assert.equal(fw.isPCOrTablet(), true);

  // Binding a capable stage and receiving a fleet update must not open a window.
  fw.updatePulseSummary({ hubId: 'hub-1', scope: 'scope:hub-1:mgr-a', connected: true, needsYou: 1, working: 0, unread: 0 });
  assert.equal(fw.floatPulseActive, false);
  assert.deepEqual(fvEvents, []);
  assert.equal(subWins.size, 0);
  const fvOpened = await fw.toggleFloatPulse({
    hubId: 'hub-1', scope: 'scope:hub-1:mgr-a', connected: true,
    needsYou: 1, working: 2, unread: 0,
    topPendingTitle: 'Approve bash', topPendingMachine: 'm1', topPendingSession: 'sess-1'
  });
  assert.equal(fvOpened, true);
  assert.equal(fw.floatViewState, 'running');
  assert.equal(fw.floatPulseActive, true);
  assert.equal(fvEvents[0].path, 'pages/DetachedWindowPage');
  assert.equal(fvEvents[0].mode, 'float_pulse');

  // State change HIDDEN -> STOPPED
  fvStateCb({ state: 2, stopReason: '' });
  assert.equal(fw.floatViewState, 'hidden');
  await fw.focusMainWindow({ dest: 'session' });
  assert.equal(mainShown, 1);
  assert.ok(fvEvents.some((e) => e.op === 'restoreMainWindow'));

  // Open Code + Screen subwindows
  const machRow = new ResourceRow('m1', 'Mac Studio', 'machine');
  const owner1 = makeFakeModel({ hubId: 'hub-1', scope: 'scope:hub-1:mgr-a', sessions: [sessRow], machines: [machRow] });
  assert.equal(await fw.openSubWindow({ kind: 'code', owner: owner1, row: sessRow, windowWidthVp: 1280 }), true);
  assert.equal(await fw.openSubWindow({ kind: 'screen', owner: owner1, row: machRow, windowWidthVp: 1280 }), true);
  assert.equal(fw.codeSubWindowOpen, true);
  assert.equal(fw.screenSubWindowOpen, true);
  assert.equal(subWins.get('persona_sub_code').loaded.path, 'pages/DetachedWindowPage');
  assert.equal(subWins.get('persona_sub_screen').shown, 1);

  // Native OS close button on Code subwindow updates reactive state
  subWins.get('persona_sub_code').closeCb();
  assert.equal(fw.codeSubWindowOpen, false);
  assert.equal(fw.screenSubWindowOpen, true);

  // Scope switch closes remaining subwindow
  await fw.reconcileScope('scope:hub-2:mgr-b', 'hub-2', true);
  assert.equal(fw.screenSubWindowOpen, false);
  assert.equal(subWins.get('persona_sub_screen').destroyed, 1);

  // Disconnect closes subwindow bound to owner
  assert.equal(await fw.openSubWindow({ kind: 'terminal', owner: owner1, row: sessRow, windowWidthVp: 1280, tab: 2 }), true);
  assert.equal(fw.terminalSubWindowOpen, true);
  await fw.reconcileScope('scope:hub-1:mgr-a', 'hub-1', false);
  assert.equal(fw.terminalSubWindowOpen, false);
  assert.equal(subWins.get('persona_sub_terminal').destroyed, 1);

  // forgetProfile closes subwindow & stops floatView
  assert.equal(await fw.openSubWindow({ kind: 'code', owner: owner1, row: sessRow, windowWidthVp: 1280 }), true);
  await fw.forgetProfile('hub-1');
  assert.equal(fw.codeSubWindowOpen, false);
  assert.equal(fw.floatPulseActive, false);
  assert.ok(fvEvents.some((e) => e.op === 'stop'));

  // shutdown() cleans up everything cleanly
  assert.equal(await fw.openFloatPulse(), true);
  assert.equal(await fw.openSubWindow({ kind: 'code', owner: owner1, row: sessRow, windowWidthVp: 1280 }), true);
  await fw.shutdown();
  assert.equal(fw.codeSubWindowOpen, false);
  assert.equal(fw.floatPulseActive, false);
});

test('5. ArkUI V2 wiring, >= 44vp touch targets, a11y labels, EntryAbility hooks, and 4-locale desktop_2in1_float.json parity', () => {
  const inspector = readMain('ets/components/FoldInspectorPanel.ets');
  assert.match(inspector, /@ComponentV2/);
  assert.match(inspector, /fold\.inspector\.float_pulse/);
  assert.match(inspector, /fold\.workbench\.code\.popout/);
  assert.match(inspector, /fold\.workbench\.machine\.popout\./);
  assert.match(inspector, /screenWindowMachineId === machine\.id/);
  assert.match(inspector, /!this\.isCompactPane/);
  assert.match(inspector, /barTouchRegion\(32\)/);
  assert.match(inspector, /\.accessibilityText\(tr\(/);

  const detachedComp = readMain('ets/components/DetachedWindowPage.ets');
  assert.match(detachedComp, /@ComponentV2/);
  assert.doesNotMatch(detachedComp, /@Entry/);
  assert.match(detachedComp, /Tokens\.controlBar/);
  assert.match(detachedComp, /SessionTools\(/);
  assert.match(detachedComp, /ComputerScreenPage\(/);
  assert.match(detachedComp, /'profile', 'manager', 'machine', 'session'/);
  assert.match(detachedComp, /pulseTopManager/);

  const entryAbility = readMain('ets/entryability/EntryAbility.ets');
  assert.match(entryAbility, /nativeDesktopStatusBar\.initialize/);
  assert.match(entryAbility, /nativeDesktopStatusBar\.forgetProfile/);
  assert.match(entryAbility, /nativeDesktopStatusBar\.shutdown/);
  assert.match(entryAbility, /nativeFloatWindow\.bindWindowStage/);
  assert.match(entryAbility, /nativeFloatWindow\.forgetProfile/);
  assert.match(entryAbility, /nativeFloatWindow\.shutdown/);
  assert.match(entryAbility, /topPendingManager:\s*topManager/);

  const indexEts = readMain('ets/pages/Index.ets');
  const indexSheetHosts = readMain('ets/pages/IndexSheetHosts.ets');
  assert.match(indexEts, /@Monitor\('desktopStatusBar\.quickCommandSignal'\)/);
  assert.match(indexEts, /@Monitor\('desktopStatusBar\.detachCodeSignal'\)/);
  assert.match(indexEts, /@Monitor\('floatWindow\.codeSubWindowOpen'\)/);
  assert.match(indexSheetHosts, /in_chat_screen\.popout/);
  assert.match(indexEts, /IndexInChatScreenPanel\(/);
  assert.match(readMain('ets/models/ShellWorkstation.ets'), /workstation_float_permission_denied/);
  assert.match(readMain('ets/models/ShellWorkstation.ets'), /workstation_float_failed/);
  assert.match(readMain('ets/components/ShellFoldWorkbenchHost.ets'), /canPopOutWindow:\s*this\.workstation\.canPopOutWindowNow\(\)/);
  assert.match(readMain('ets/components/ShellFoldWorkbenchHost.ets'), /screenWindowMachineId:\s*this\.floatWindow\.screenSubWindowMachineId/);

  // 4-locale parity & zero collisions with string.json
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const readRes = (loc, file) => JSON.parse(readFileSync(resolve(resRoot, `${loc}/element/${file}`), 'utf8'));
  const baseData = readRes('base', 'desktop_2in1_float.json');
  const baseKeys = baseData.string.map((entry) => entry.name);
  assert.equal(new Set(baseKeys).size, baseKeys.length, 'duplicate keys in base desktop_2in1_float.json');
  assert.ok(baseKeys.length >= 20);

  const stringJsonKeys = new Set(readRes('base', 'string.json').string.map((entry) => entry.name));
  for (const key of baseKeys) {
    assert.equal(stringJsonKeys.has(key), false, `collision with string.json: ${key}`);
  }
  for (const loc of locales) {
    const data = readRes(loc, 'desktop_2in1_float.json');
    const keys = data.string.map((entry) => entry.name);
    assert.equal(new Set(keys).size, keys.length, `duplicate keys in ${loc}/desktop_2in1_float.json`);
    assert.deepEqual(keys.slice().sort(), baseKeys.slice().sort(), `locale key mismatch in ${loc}`);
    for (const item of data.string) {
      assert.ok(String(item.value).trim().length > 0, `empty translation for ${item.name} in ${loc}`);
    }
  }
});

test('6. Regression: secondary directory Hub subwindows survive primary syncFromModel, Float Pulse tracks Hub switch + manager, and toggleSubWindow retargets machines', async () => {
  const fw = new NativeFloatWindow();
  const subWins = new Map();
  let stoppedCount = 0;

  fw.setAdapterForTest({
    isSessionManagerAvailable: () => true,
    isFloatViewEnabled: () => true,
    getFloatViewLimits: () => ({
      minWidth: 300,
      minHeight: 160,
      maxWidth: 900,
      maxHeight: 600,
      ratioLimits: [{ minRatio: 1.4, maxRatio: 1.8 }]
    }),
    requestFloatViewPermission: async () => true,
    createFloatView: async () => ({
      setUIContext: async () => {},
      setWindowSize: async () => {},
      start: async () => {},
      stop: async () => { stoppedCount++; },
      restoreMainWindow: async () => {},
      onStateChange: () => {},
      offStateChange: () => {}
    }),
    createSubWindow: async (_stage, name) => {
      const rec = { name, destroyed: 0 };
      subWins.set(name, rec);
      return {
        loadContent: async () => {},
        resize: async () => {},
        moveWindowTo: async () => {},
        showWindow: async () => {},
        destroyWindow: async () => { rec.destroyed++; },
        onSubWindowClose: () => {},
        offSubWindowClose: () => {}
      };
    },
    getDisplayMetrics: () => ({ widthPx: 2560, heightPx: 1600, density: 2 }),
    getDeviceType: () => '2in1',
    showMainWindow: async () => {}
  });
  fw.bindWindowStage({ getMainWindowSync: () => ({}) }, {});

  // Ratio limits respected in resolveFloatViewSizePx
  const ratioSize = mw.resolveFloatViewSizePx({
    minWidth: 300,
    minHeight: 160,
    maxWidth: 900,
    maxHeight: 600,
    ratioLimits: [{ minRatio: 1.4, maxRatio: 1.8 }]
  }, 3);
  const actualRatio = ratioSize.widthPx / ratioSize.heightPx;
  assert.ok(actualRatio >= 1.38 && actualRatio <= 1.82, `expected ratio in [1.4, 1.8], got ${actualRatio}`);

  // Primary Hub A owns secondary directory Hub B
  const primaryModel = makeFakeModel({ hubId: 'hub-primary', manager: 'mgr-main', scope: 'scope:primary' });
  const secSess = new ResourceRow('s-sec', 'Secondary Session', 'session');
  secSess.machine = 'm-sec';
  secSess.manager = 'mgr-sec';
  const secondaryOwner = makeFakeModel({
    hubId: 'hub-secondary',
    manager: 'mgr-sec',
    scope: 'scope:secondary',
    sessions: [secSess]
  });

  assert.equal(await fw.openSubWindow({
    kind: 'code',
    owner: secondaryOwner,
    row: secSess,
    primaryScope: primaryModel.scope(),
    primaryHubId: primaryModel.profile.id,
    windowWidthVp: 1280
  }), true);
  assert.equal(fw.codeSubWindowOpen, true);

  // Syncing primaryModel must NOT kill secondaryOwner's active subwindow
  fw.syncFromModel(primaryModel);
  assert.equal(fw.codeSubWindowOpen, true);
  assert.equal(subWins.get('persona_sub_code').destroyed, 0);

  // Switching primary Hub to Hub C closes it cleanly via primaryScope mismatch
  const newPrimary = makeFakeModel({ hubId: 'hub-c', manager: 'mgr-c', scope: 'scope:c' });
  fw.syncFromModel(newPrimary);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(fw.codeSubWindowOpen, false);
  assert.equal(subWins.get('persona_sub_code').destroyed, 1);

  // Per-machine screen popout retargets instead of toggling closed when another machine is chosen
  const machA = new ResourceRow('m-a', 'Mac A', 'machine');
  const machB = new ResourceRow('m-b', 'Mac B', 'machine');
  const screenOwner = makeFakeModel({ hubId: 'hub-primary', scope: 'scope:primary', machines: [machA, machB] });
  assert.equal(await fw.toggleSubWindow({
    kind: 'screen', owner: screenOwner, row: machA, primaryScope: 'scope:primary', windowWidthVp: 1280
  }), true);
  assert.equal(fw.screenSubWindowMachineId, 'm-a');
  assert.equal(await fw.toggleSubWindow({
    kind: 'screen', owner: screenOwner, row: machB, primaryScope: 'scope:primary', windowWidthVp: 1280
  }), true);
  assert.equal(fw.screenSubWindowMachineId, 'm-b');
  assert.equal(await fw.toggleSubWindow({
    kind: 'screen', owner: screenOwner, row: machB, primaryScope: 'scope:primary', windowWidthVp: 1280
  }), false);
  assert.equal(fw.screenSubWindowMachineId, '');

  // Float Pulse updates snapshot hubId/scope + topPendingManager on Hub switch
  assert.equal(await fw.openFloatPulse({
    hubId: 'hub-a', scope: 'scope:a', connected: true, needsYou: 1, working: 0, unread: 0,
    topPendingTitle: 'Task A', topPendingManager: 'mgr-a', topPendingMachine: 'm1', topPendingSession: 's1'
  }), true);
  fw.updatePulseSummary({
    hubId: 'hub-b', scope: 'scope:b', connected: true, needsYou: 1, working: 0, unread: 0,
    topPendingTitle: 'Task B', topPendingManager: 'mgr-b', topPendingMachine: 'm2', topPendingSession: 's2'
  });
  assert.equal(fw.pulseTopManager, 'mgr-b');
  assert.equal(fw.currentSnapshot().floatViewHubId, 'hub-b');
  assert.equal(fw.currentSnapshot().floatViewScope, 'scope:b');
  await fw.forgetProfile('hub-a');
  assert.equal(fw.floatPulseActive, true, 'forgetting old hub-a must not stop float view now showing hub-b');
  await fw.forgetProfile('hub-b');
  assert.equal(fw.floatPulseActive, false);
  assert.equal(stoppedCount, 1);
  await fw.shutdown();
});

test('7. Regression: async epoch guards prevent leaked PixelMaps, orphaned FloatViews, and orphaned SubWindows across forget/shutdown races', async () => {
  // 7A. NativeDesktopStatusBar concurrent registration + forgetProfile during in-flight createIconPair
  const bar = new NativeDesktopStatusBar();
  let resolveIcons;
  let iconAllocations = 0;
  let iconReleases = 0;
  let addCalls = 0;
  bar.setAdapterForTest({
    canUseStatusBar: () => true,
    isCapabilitySupported: async () => true,
    isScreenLocked: async () => false,
    createIconPair: () => {
      iconAllocations++;
      return new Promise((r) => { resolveIcons = r; });
    },
    releaseIconPair: (icons) => { if (icons) iconReleases++; },
    addToStatusBar: () => { addCalls++; },
    removeFromStatusBar: () => {},
    updateStatusBarMenu: () => {},
    updateStatusBarHoverTips: async () => {},
    onIconClick: () => {},
    offIconClick: () => {},
    onRightMenuClick: () => {},
    offRightMenuClick: () => {}
  });
  const initPromise = bar.initialize({});
  const syncPromise = bar.syncFromModel(makeFakeModel({ hubId: 'hub-1' }), {});
  await new Promise((r) => setTimeout(r, 0));
  // Concurrent forgetProfile happens BEFORE createIconPair resolves
  await bar.forgetProfile('hub-1', 'hub-1');
  resolveIcons({ white: { id: 'w' }, black: { id: 'b' } });
  await Promise.all([initPromise, syncPromise]);
  assert.equal(iconAllocations, 1, 'concurrent callers must deduplicate createIconPair');
  assert.equal(addCalls, 0, 'stale registration after forgetProfile must not add to status bar');
  assert.equal(iconReleases, 1, 'orphaned PixelMap pair must be released immediately');
  await bar.shutdown();

  // 7B. NativeFloatWindow aborts and destroys orphaned FloatView & SubWindow when closed/unbound mid-await
  const fw = new NativeFloatWindow();
  let resolveFvCreate;
  let resolveSubLoad;
  let orphanedFvStops = 0;
  let orphanedSubDestroys = 0;
  fw.setAdapterForTest({
    isSessionManagerAvailable: () => true,
    isFloatViewEnabled: () => true,
    getFloatViewLimits: () => undefined,
    requestFloatViewPermission: async () => true,
    createFloatView: () => new Promise((r) => {
      resolveFvCreate = () => r({
        setUIContext: async () => {},
        setWindowSize: async () => {},
        start: async () => {},
        stop: async () => { orphanedFvStops++; },
        restoreMainWindow: async () => {},
        onStateChange: () => {},
        offStateChange: () => {}
      });
    }),
    createSubWindow: async () => ({
      loadContent: () => new Promise((r) => { resolveSubLoad = r; }),
      resize: async () => {},
      moveWindowTo: async () => {},
      showWindow: async () => {},
      destroyWindow: async () => { orphanedSubDestroys++; },
      onSubWindowClose: () => {},
      offSubWindowClose: () => {}
    }),
    getDisplayMetrics: () => ({ widthPx: 1920, heightPx: 1080, density: 2 }),
    getDeviceType: () => '2in1',
    showMainWindow: async () => {}
  });
  fw.bindWindowStage({ getMainWindowSync: () => ({}) }, {});

  const fvOpenPromise = fw.openFloatPulse({
    hubId: 'hub-1', scope: 'scope:1', connected: true, needsYou: 0, working: 1, unread: 0,
    topPendingTitle: '', topPendingManager: '', topPendingMachine: '', topPendingSession: ''
  });
  await new Promise((r) => setTimeout(r, 0));
  await fw.closeFloatPulse();
  resolveFvCreate();
  assert.equal(await fvOpenPromise, false);
  assert.equal(fw.floatPulseActive, false);
  assert.equal(orphanedFvStops, 1, 'orphaned floatView created after closeFloatPulse must be stopped');

  const sessRow = new ResourceRow('s1', 'Sess', 'session');
  sessRow.machine = 'm1';
  const owner = makeFakeModel({ hubId: 'hub-1', scope: 'scope:1', sessions: [sessRow] });
  const subOpenPromise = fw.openSubWindow({ kind: 'code', owner, row: sessRow, windowWidthVp: 1280 });
  await new Promise((r) => setTimeout(r, 0));
  fw.unbindWindowStage();
  resolveSubLoad();
  assert.equal(await subOpenPromise, false);
  assert.equal(fw.codeSubWindowOpen, false);
  assert.equal(orphanedSubDestroys, 1, 'orphaned subwindow created across unbindWindowStage must be destroyed');
  await fw.shutdown();
});
