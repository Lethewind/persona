import { statusBarManager } from '@kit.DeskTopExtensionKit';
import type { common } from '@kit.AbilityKit';
import { deviceInfo, screenLock } from '@kit.BasicServicesKit';
import type { emitter } from '@kit.BasicServicesKit';
import { image } from '@kit.ImageKit';
import { tr } from '../design/Strings';
import type { ClientModel } from '../models/ClientModel';
import { Wire } from '../models/Wire';
import type {
  DesktopQuickMenuActionId,
  DesktopStatusBarInput,
  StatusBarPayloadProjection,
  StatusBarStrings
} from '../core/MultiWindowState';
import {
  buildDesktopStatusBarMenuSpecs,
  defaultStatusBarProjection,
  isDesktop2in1Device,
  projectDesktopStatusBarPayload
} from '../core/MultiWindowState';

export interface DesktopStatusBarAdapter {
  canUseStatusBar(): boolean;
  isCapabilitySupported(context: common.Context): Promise<boolean>;
  isScreenLocked(): Promise<boolean>;
  createIconPair(): Promise<statusBarManager.StatusBarIcon | undefined>;
  releaseIconPair(icons: statusBarManager.StatusBarIcon | undefined): void;
  addToStatusBar(context: common.Context, item: statusBarManager.StatusBarItem): void;
  removeFromStatusBar(context: common.Context): void;
  updateStatusBarMenu(context: common.Context, menus: statusBarManager.StatusBarGroupMenu[]): void;
  updateStatusBarHoverTips(context: common.Context, hoverTips: string): Promise<void>;
  onIconClick(cb: (data: emitter.EventData) => void): void;
  offIconClick(cb: (data: emitter.EventData) => void): void;
  onRightMenuClick(cb: (data: emitter.EventData) => void): void;
  offRightMenuClick(cb: (data: emitter.EventData) => void): void;
}

function safeCanIUse(syscap: string): boolean {
  try {
    return typeof canIUse === 'function' && canIUse(syscap);
  } catch (_) {
    return false;
  }
}

async function buildMonochromeGlyphPixelMap(r: number, g: number, b: number): Promise<image.PixelMap | undefined> {
  try {
    const side = 24;
    const bytes = new Uint8Array(side * side * 4);
    const center = (side - 1) / 2;
    const outerRadius = 9.5;
    const innerRadius = 4.0;
    for (let y = 0; y < side; y++) {
      for (let x = 0; x < side; x++) {
        const dx = x - center;
        const dy = y - center;
        const dist = Math.sqrt(dx * dx + dy * dy);
        const offset = (y * side + x) * 4;
        const inRing = dist <= outerRadius && dist >= innerRadius - 1.2;
        const inCore = dist <= 2.3;
        const alpha = (inRing || inCore) ? 0xff : 0x00;
        bytes[offset] = r;
        bytes[offset + 1] = g;
        bytes[offset + 2] = b;
        bytes[offset + 3] = alpha;
      }
    }
    return await image.createPixelMap(bytes.buffer, {
      size: { width: side, height: side },
      pixelFormat: image.PixelMapFormat.RGBA_8888,
      editable: false
    });
  } catch (_) {
    return undefined;
  }
}

function releasePixelMapSafe(pm: image.PixelMap | undefined): void {
  if (!pm) return;
  try {
    if (typeof pm.release === 'function') {
      pm.release().catch(() => {});
    }
  } catch (_) {}
}

class DefaultDesktopStatusBarAdapter implements DesktopStatusBarAdapter {
  canUseStatusBar(): boolean {
    return safeCanIUse('SystemCapability.PCService.StatusBarManager');
  }

  async isCapabilitySupported(context: common.Context): Promise<boolean> {
    if (!this.canUseStatusBar()) return false;
    try {
      if (typeof statusBarManager?.isStatusBarCapabilitySupported === 'function') {
        return await statusBarManager.isStatusBarCapabilitySupported(context);
      }
    } catch (_) {
      return false;
    }
    try {
      return isDesktop2in1Device(deviceInfo?.deviceType);
    } catch (_) {
      return false;
    }
  }

  async isScreenLocked(): Promise<boolean> {
    try {
      if (safeCanIUse('SystemCapability.MiscServices.ScreenLock') && typeof screenLock?.isScreenLocked === 'function') {
        return await screenLock.isScreenLocked();
      }
    } catch (_) {
      // Fall through unlocked when ScreenLock syscap is unavailable.
    }
    return false;
  }

  async createIconPair(): Promise<statusBarManager.StatusBarIcon | undefined> {
    const white = await buildMonochromeGlyphPixelMap(0xff, 0xff, 0xff);
    const black = await buildMonochromeGlyphPixelMap(0x11, 0x11, 0x11);
    if (!white || !black) {
      releasePixelMapSafe(white);
      releasePixelMapSafe(black);
      return undefined;
    }
    return { white: white, black: black };
  }

  releaseIconPair(icons: statusBarManager.StatusBarIcon | undefined): void {
    if (!icons) return;
    releasePixelMapSafe(icons.white);
    releasePixelMapSafe(icons.black);
  }

  addToStatusBar(context: common.Context, item: statusBarManager.StatusBarItem): void {
    statusBarManager.addToStatusBar(context, item);
  }

  removeFromStatusBar(context: common.Context): void {
    statusBarManager.removeFromStatusBar(context);
  }

  updateStatusBarMenu(context: common.Context, menus: statusBarManager.StatusBarGroupMenu[]): void {
    statusBarManager.updateStatusBarMenu(context, menus);
  }

  async updateStatusBarHoverTips(context: common.Context, hoverTips: string): Promise<void> {
    if (typeof statusBarManager?.updateStatusBarHoverTips === 'function') {
      await statusBarManager.updateStatusBarHoverTips(context, hoverTips);
    }
  }

  onIconClick(cb: (data: emitter.EventData) => void): void {
    statusBarManager.on('statusBarIconClick', cb);
  }

  offIconClick(cb: (data: emitter.EventData) => void): void {
    statusBarManager.off('statusBarIconClick', cb);
  }

  onRightMenuClick(cb: (data: emitter.EventData) => void): void {
    statusBarManager.on('rightMenuClick', cb);
  }

  offRightMenuClick(cb: (data: emitter.EventData) => void): void {
    statusBarManager.off('rightMenuClick', cb);
  }
}

function statusBarStrings(): StatusBarStrings {
  return {
    appTitle: tr('desktop_statusbar_title'),
    disconnectedLabel: tr('desktop_statusbar_disconnected'),
    lockedSummary: tr('desktop_statusbar_locked'),
    needsYouBadge: tr('desktop_statusbar_needs_you'),
    workingBadge: tr('desktop_statusbar_working'),
    unreadBadge: tr('desktop_statusbar_unread'),
    allCaughtUp: tr('desktop_statusbar_all_caught_up'),
    menuOpenMainChat: tr('desktop_menu_open_main_chat'),
    menuJumpNeedsYou: tr('desktop_menu_jump_needs_you'),
    menuToggleQuickCommand: tr('desktop_menu_toggle_quick_command'),
    menuDetachCode: tr('desktop_menu_detach_code'),
    menuDockCode: tr('desktop_menu_dock_code')
  };
}

function summarizeModelInput(model: ClientModel, screenLocked: boolean): DesktopStatusBarInput {
  const dirRows = model.directoryReady && Array.isArray(model.directorySessions) ? model.directorySessions : [];
  const baseRows = Array.isArray(model.sessions) ? model.sessions : [];
  const rows = dirRows.length ? dirRows : baseRows;
  let needsYou = 0;
  let working = 0;
  let unread = 0;
  let topPendingTitle = '';
  let topPendingMachine = '';
  let topPendingSession = '';

  for (const row of rows) {
    if (row.kind !== 'session') continue;
    const data = row.data();
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant') || Wire.bool(data, 'hidden_by_directory')) {
      continue;
    }
    const rawState = row.state || Wire.text(data, 'status');
    const isNeeds = Wire.bool(data, 'needs_you') || rawState === 'needs_you' || rawState === 'blocked';
    const isWorking = Wire.bool(data, 'working') || rawState === 'working' || rawState === 'running';
    const isUnread = rawState === 'done' || rawState === 'unread' || Wire.bool(data, 'unread');
    if (isNeeds) {
      needsYou++;
      if (!topPendingTitle) {
        topPendingTitle = row.title || Wire.text(data, 'title') || row.id;
        topPendingMachine = row.machine;
        topPendingSession = row.session || row.id;
      }
    } else if (isWorking) {
      working++;
    } else if (isUnread) {
      unread++;
    }
  }

  if (needsYou === 0 && model.connected && !model.demo) {
    try {
      const badge = model.phoneNeedsYouBadge((): boolean => false);
      if (badge > 0) needsYou = badge;
    } catch (_) {}
  }

  return {
    hubId: model.profile?.id || '',
    scope: typeof model.scope === 'function' ? model.scope() : '',
    connected: model.connected,
    demo: model.demo,
    screenLocked: screenLocked,
    lockDetails: true,
    needsYou: needsYou,
    working: working,
    unread: unread,
    topPendingTitle: topPendingTitle,
    topPendingMachine: topPendingMachine,
    topPendingSession: topPendingSession
  };
}

/**
 * Guarded HarmonyOS 2in1 PC menubar/status bar integration via `@kit.DeskTopExtensionKit`.
 * Gracefully no-ops on phones, tablets, and runtimes without `SystemCapability.PCService.StatusBarManager`.
 */
@ObservedV2
export class NativeDesktopStatusBar {
  @Trace supported: boolean = false;
  @Trace registered: boolean = false;
  @Trace projection: StatusBarPayloadProjection = defaultStatusBarProjection();
  @Trace quickCommandSignal: number = 0;
  @Trace detachCodeSignal: number = 0;
  @Trace lastAction: string = '';

  private adapter: DesktopStatusBarAdapter = new DefaultDesktopStatusBarAdapter();
  private context: common.Context | undefined;
  private icons: statusBarManager.StatusBarIcon | undefined;
  private actionHandler: ((action: DesktopQuickMenuActionId) => void) | undefined;
  private codeDetached: boolean = false;
  private listenersBound: boolean = false;
  private lastMenuSignature: string = '';
  private lastHoverTips: string = '';
  private lastInput: DesktopStatusBarInput | undefined;
  private activeHubId: string = '';
  private lifecycleEpoch: number = 0;
  private projectionSeq: number = 0;
  private hoverTipsSeq: number = 0;
  private initialized: boolean = false;
  private initializing: Promise<boolean> | undefined;
  private registerPromise: Promise<boolean> | undefined;

  private readonly onStatusBarIconClick = (_eventData: emitter.EventData): void => {
    this.dispatchMenuCode('open_main_chat');
  };

  private readonly onRightMenuClick = (eventData: emitter.EventData): void => {
    const data = eventData?.data as Record<string, Object> | undefined;
    const code = data && typeof data['menuCode'] === 'string' ? data['menuCode'] : '';
    if (code) {
      this.dispatchMenuCode(code);
    }
  };

  setAdapterForTest(adapter?: DesktopStatusBarAdapter): void {
    this.adapter = adapter || new DefaultDesktopStatusBarAdapter();
    this.resetRuntimeState();
  }

  setActionHandler(handler?: (action: DesktopQuickMenuActionId) => void): void {
    this.actionHandler = handler;
  }

  setCodeDetached(detached: boolean): void {
    if (this.codeDetached === detached) return;
    this.codeDetached = detached;
    if (this.registered && this.context && this.supported) {
      this.pushMenuUpdate();
    }
  }

  requestToggleQuickCommand(): void {
    this.quickCommandSignal++;
  }

  requestDetachCodeWindow(): void {
    this.detachCodeSignal++;
  }

  dispatchMenuCode(rawCode: string): void {
    const code = (rawCode || '').trim();
    if (
      code !== 'open_main_chat' &&
      code !== 'jump_needs_you' &&
      code !== 'toggle_quick_command' &&
      code !== 'detach_code_window'
    ) {
      return;
    }
    const action = code as DesktopQuickMenuActionId;
    this.lastAction = action;
    if (action === 'toggle_quick_command') {
      this.quickCommandSignal++;
    } else if (action === 'detach_code_window') {
      this.detachCodeSignal++;
    }
    if (this.actionHandler) {
      try {
        this.actionHandler(action);
      } catch (_) {}
    }
  }

  async initialize(context: common.Context): Promise<boolean> {
    this.context = context;
    if (this.initialized) return this.supported;
    if (this.initializing) return await this.initializing;
    const epoch = this.lifecycleEpoch;
    const work = this.doInitialize(context, epoch);
    this.initializing = work;
    try {
      return await work;
    } finally {
      if (this.initializing === work) {
        this.initializing = undefined;
      }
    }
  }

  private async doInitialize(context: common.Context, epoch: number): Promise<boolean> {
    try {
      const cap = await this.adapter.isCapabilitySupported(context);
      if (epoch !== this.lifecycleEpoch || this.context !== context) {
        return false;
      }
      this.supported = cap;
      this.initialized = true;
      if (!cap) return false;
      await this.ensureRegistered(epoch);
      return this.registered;
    } catch (_) {
      if (epoch !== this.lifecycleEpoch || this.context !== context) {
        return false;
      }
      this.supported = false;
      this.initialized = true;
      return false;
    }
  }

  private buildMenuGroups(proj: StatusBarPayloadProjection): statusBarManager.StatusBarGroupMenu[] {
    const specs = buildDesktopStatusBarMenuSpecs(proj, this.codeDetached, statusBarStrings());
    const items: statusBarManager.StatusBarMenuItem[] = specs.map((spec): statusBarManager.StatusBarMenuItem => {
      return {
        title: spec.title,
        menuCode: spec.menuCode,
        menuAction: {
          abilityName: 'EntryAbility',
          moduleName: 'entry',
          notifyOnly: true,
          menuCode: spec.menuCode
        }
      };
    });
    return [items];
  }

  private async ensureRegistered(expectedEpoch: number = this.lifecycleEpoch): Promise<boolean> {
    if (!this.supported || !this.context) return false;
    if (this.registered) return true;
    if (this.registerPromise) {
      return await this.registerPromise;
    }
    const ctx = this.context;
    const work = this.performRegister(ctx, expectedEpoch);
    this.registerPromise = work;
    try {
      return await work;
    } finally {
      if (this.registerPromise === work) {
        this.registerPromise = undefined;
      }
    }
  }

  private async performRegister(ctx: common.Context, expectedEpoch: number): Promise<boolean> {
    let added = false;
    let iconBound = false;
    let menuBound = false;
    try {
      if (!this.icons) {
        const created = await this.adapter.createIconPair();
        if (expectedEpoch !== this.lifecycleEpoch || !this.supported || this.context !== ctx) {
          this.adapter.releaseIconPair(created);
          return false;
        }
        if (!this.icons) {
          this.icons = created;
        } else if (created && created !== this.icons) {
          this.adapter.releaseIconPair(created);
        }
      }
      if (!this.icons || expectedEpoch !== this.lifecycleEpoch || !this.supported || this.context !== ctx) {
        return false;
      }
      const strings = statusBarStrings();
      const proj = this.projection.hoverTips
        ? this.projection
        : projectDesktopStatusBarPayload({
          hubId: '',
          scope: '',
          connected: false,
          demo: false,
          screenLocked: false,
          needsYou: 0,
          working: 0,
          unread: 0
        }, strings);
      const menus = this.buildMenuGroups(proj);
      const item: statusBarManager.StatusBarItem = {
        icons: this.icons,
        quickOperation: {
          title: strings.appTitle,
          height: 220,
          abilityName: ''
        },
        statusBarGroupMenu: menus,
        hoverTips: proj.hoverTips
      };
      this.adapter.addToStatusBar(ctx, item);
      added = true;
      if (!this.listenersBound) {
        this.adapter.onIconClick(this.onStatusBarIconClick);
        iconBound = true;
        this.adapter.onRightMenuClick(this.onRightMenuClick);
        menuBound = true;
        this.listenersBound = true;
      }
      this.registered = true;
      this.lastMenuSignature = JSON.stringify(menus.map((g) => g.map((m) => [m.menuCode || '', m.title])));
      this.lastHoverTips = proj.hoverTips;
      return true;
    } catch (_) {
      if (menuBound) {
        try { this.adapter.offRightMenuClick(this.onRightMenuClick); } catch (_e) {}
      }
      if (iconBound) {
        try { this.adapter.offIconClick(this.onStatusBarIconClick); } catch (_e) {}
      }
      if (added) {
        try { this.adapter.removeFromStatusBar(ctx); } catch (_e) {}
      }
      if (iconBound || menuBound) {
        this.listenersBound = false;
      }
      return false;
    }
  }

  private pushMenuUpdate(): void {
    if (!this.supported || !this.registered || !this.context) return;
    const menus = this.buildMenuGroups(this.projection);
    const sig = JSON.stringify(menus.map((g) => g.map((m) => [m.menuCode || '', m.title])));
    if (sig !== this.lastMenuSignature) {
      try {
        this.adapter.updateStatusBarMenu(this.context, menus);
        this.lastMenuSignature = sig;
      } catch (_) {}
    }
    if (this.projection.hoverTips && this.projection.hoverTips !== this.lastHoverTips) {
      const tips = this.projection.hoverTips;
      const tipSeq = ++this.hoverTipsSeq;
      const epoch = this.lifecycleEpoch;
      try {
        this.adapter.updateStatusBarHoverTips(this.context, tips).then((): void => {
          if (epoch === this.lifecycleEpoch && tipSeq === this.hoverTipsSeq) {
            this.lastHoverTips = tips;
          }
        }).catch(() => {});
      } catch (_) {}
    }
  }

  async syncFromModel(model: ClientModel, context?: common.Context): Promise<void> {
    if (context && !this.context) {
      this.context = context;
    }
    const epoch = this.lifecycleEpoch;
    const seq = ++this.projectionSeq;
    if (this.context && !this.initialized) {
      await this.initialize(this.context);
      if (epoch !== this.lifecycleEpoch || seq !== this.projectionSeq) return;
    }
    let locked = false;
    try {
      locked = await this.adapter.isScreenLocked();
    } catch (_) {
      locked = false;
    }
    if (epoch !== this.lifecycleEpoch || seq !== this.projectionSeq) return;
    const input = summarizeModelInput(model, locked);
    this.activeHubId = input.hubId || (input.demo ? 'demo' : '');
    if (!this.activeHubId) return;
    await this.updateProjection(input, this.codeDetached, epoch, seq);
  }

  async updateProjection(
    input: DesktopStatusBarInput,
    codeDetached?: boolean,
    expectedEpoch: number = this.lifecycleEpoch,
    expectedSeq?: number
  ): Promise<void> {
    const seq = expectedSeq !== undefined ? expectedSeq : ++this.projectionSeq;
    if (expectedEpoch !== this.lifecycleEpoch || seq !== this.projectionSeq) return;
    if (typeof codeDetached === 'boolean') {
      this.codeDetached = codeDetached;
    }
    this.activeHubId = input.hubId || (input.demo ? 'demo' : '');
    this.lastInput = input;
    this.projection = projectDesktopStatusBarPayload(input, statusBarStrings());
    if (!this.supported || !this.context || !this.activeHubId) return;
    if (!this.registered) {
      await this.ensureRegistered(expectedEpoch);
    }
    if (expectedEpoch === this.lifecycleEpoch && seq === this.projectionSeq && this.registered) {
      this.pushMenuUpdate();
    }
  }

  async refreshForLocaleOrLock(): Promise<void> {
    if (!this.lastInput || !this.activeHubId) return;
    const epoch = this.lifecycleEpoch;
    const seq = ++this.projectionSeq;
    const snapshotInput = this.lastInput;
    let locked = snapshotInput.screenLocked;
    try {
      locked = await this.adapter.isScreenLocked();
    } catch (_) {}
    if (epoch !== this.lifecycleEpoch || seq !== this.projectionSeq || !this.lastInput || !this.activeHubId) return;
    await this.updateProjection({
      hubId: snapshotInput.hubId,
      scope: snapshotInput.scope,
      connected: snapshotInput.connected,
      demo: snapshotInput.demo,
      screenLocked: locked,
      lockDetails: snapshotInput.lockDetails,
      needsYou: snapshotInput.needsYou,
      working: snapshotInput.working,
      unread: snapshotInput.unread,
      topPendingTitle: snapshotInput.topPendingTitle,
      topPendingMachine: snapshotInput.topPendingMachine,
      topPendingSession: snapshotInput.topPendingSession
    }, this.codeDetached, epoch, seq);
  }

  async forgetProfile(hubId: string, activeHubId: string = ''): Promise<void> {
    const cleanId = (hubId || '').trim();
    if (!cleanId) return;
    const isTargetActive = !activeHubId || activeHubId === cleanId || this.projection.hubId === cleanId || this.activeHubId === cleanId;
    if (!isTargetActive) return;
    this.lifecycleEpoch++;
    this.projectionSeq++;
    this.hoverTipsSeq++;
    this.activeHubId = '';
    this.lastInput = undefined;
    this.projection = projectDesktopStatusBarPayload({
      hubId: '',
      scope: '',
      connected: false,
      demo: false,
      screenLocked: false,
      needsYou: 0,
      working: 0,
      unread: 0
    }, statusBarStrings());
    await this.unregisterFromSystem();
  }

  private async unregisterFromSystem(): Promise<void> {
    this.hoverTipsSeq++;
    if (this.listenersBound) {
      try { this.adapter.offIconClick(this.onStatusBarIconClick); } catch (_) {}
      try { this.adapter.offRightMenuClick(this.onRightMenuClick); } catch (_) {}
      this.listenersBound = false;
    }
    if (this.registered && this.context) {
      try { this.adapter.removeFromStatusBar(this.context); } catch (_) {}
    }
    this.adapter.releaseIconPair(this.icons);
    this.icons = undefined;
    this.registered = false;
    this.lastMenuSignature = '';
    this.lastHoverTips = '';
  }

  private resetRuntimeState(): void {
    this.lifecycleEpoch++;
    this.projectionSeq++;
    this.hoverTipsSeq++;
    this.activeHubId = '';
    this.supported = false;
    this.registered = false;
    this.listenersBound = false;
    this.lastMenuSignature = '';
    this.lastHoverTips = '';
    this.initialized = false;
    this.initializing = undefined;
    this.registerPromise = undefined;
    this.adapter.releaseIconPair(this.icons);
    this.icons = undefined;
    this.projection = defaultStatusBarProjection();
  }

  async shutdown(): Promise<void> {
    this.lifecycleEpoch++;
    this.projectionSeq++;
    this.hoverTipsSeq++;
    this.activeHubId = '';
    await this.unregisterFromSystem();
    this.actionHandler = undefined;
    this.context = undefined;
    this.lastInput = undefined;
    this.initialized = false;
    this.initializing = undefined;
    this.registerPromise = undefined;
    this.projection = defaultStatusBarProjection();
  }
}

export const nativeDesktopStatusBar: NativeDesktopStatusBar = new NativeDesktopStatusBar();
