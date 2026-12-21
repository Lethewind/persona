import { ConfigurationConstant } from '@kit.AbilityKit';
import type { Configuration } from '@kit.AbilityKit';
import { display, window } from '@kit.ArkUI';
import { accessibility } from '@kit.AccessibilityKit';
import { classifyFoldPosture, selectHorizontalFoldCrease, widthClassFromBreakpoint } from '../core/FoldPosture';
import type { FoldPostureKind } from '../core/FoldPosture';
import {
  classifyFontScaleBand,
  classifyVisualMorph,
  resolveMorphVisualMetricsFromBand
} from '../core/VisualMorphMatrix';
import type { FontScaleBand, MorphVisualMetrics, VisualMorphKind } from '../core/VisualMorphMatrix';
import { resolveActivePaneCountForMorph } from '../core/RuntimeMemoryBudget';

class ViewerSystemBars {
  layoutFull: boolean;
  status: boolean;
  indicator: boolean;
  constructor(win: window.Window) {
    const properties = win.getWindowProperties();
    this.layoutFull = properties.isLayoutFullScreen;
    this.status = !properties.isFullScreen;
    this.indicator = !this.layoutFull || win.getWindowAvoidArea(window.AvoidAreaType.TYPE_NAVIGATION_INDICATOR).bottomRect.height > 0;
  }
}

/** Native application configuration, shared by workspace and detached views. */
@ObservedV2
export class NativeEnvironment {
  @Trace foreground: boolean = true;
  private watchingMotion: boolean = false;
  private motionChanged: (value: boolean) => void = (value: boolean): void => { this.observedMotion = value; };
  @Trace dark: boolean = false;
  @Trace fontScale: number = 1;
  @Trace safeBottomPx: number = 0;
  @Trace safeTopPx: number = 0;
  @Trace keyboardHeightPx: number = 0;
  @Trace activeTextInputCount: number = 0;
  @Trace keyboardAnimDurationMs: number = 0;
  @Trace keyboardAnimCurve: number = -1;
  @Trace keyboardAnimParams: number[] = [];
  @Trace keyboardTargetHeightPx: number = 0;
  @Trace windowWidthPx: number = 0;
  @Trace windowHeightPx: number = 0;
  @Trace windowWidthVp: number = 0;
  @Trace isFullScreen: boolean = false;
  @Trace isFoldable: boolean = false;
  @Trace foldStatus: number = 0;
  @Trace foldDisplayMode: number = 0;
  @Trace foldPosture: FoldPostureKind = 'straight';
  @Trace isTriFold: boolean = false;
  private lastWidthVp: number = 0;
  private lastHeightVp: number = 0;
  private lastWidthBreakpoint: number = -1;
  private windowRef: window.Window | undefined;
  private viewerBars: ViewerSystemBars | undefined;
  private viewerRevision: number = 0;
  private barWork: Promise<void> = Promise.resolve();
  private keyboardChanged: ((height: number) => void) | undefined;
  private keyboardWillShowListener: ((info: window.KeyboardInfo) => void) | undefined;
  private keyboardWillHideListener: ((info: window.KeyboardInfo) => void) | undefined;
  private sizeChanged: (size: window.Size) => void = (_size: window.Size): void => this.refreshWindow();
  private rectChanged: (event: window.RectChangeOptions) => void = (_event: window.RectChangeOptions): void => this.refreshWindow();
  private avoidChanged: (event: window.AvoidAreaOptions) => void = (_event: window.AvoidAreaOptions): void => this.refreshWindow();
  private foldStatusListener: ((status: display.FoldStatus) => void) | undefined;
  private foldModeListener: ((mode: display.FoldDisplayMode) => void) | undefined;
  private cachedMorphKey: string = '';
  private cachedMorphMetrics: MorphVisualMetrics | undefined;

  viewingOrientation(): window.Orientation {
    const rect = this.windowRef?.getWindowProperties().windowRect;
    return rect && rect.width > rect.height ? window.Orientation.LANDSCAPE : window.Orientation.PORTRAIT;
  }

  setComputerImmersive(shown: boolean): void {
    const win = this.windowRef;
    if (!win) return;
    if (shown && !this.viewerBars) {
      try { this.viewerBars = new ViewerSystemBars(win); } catch (_) { return; }
    }
    const previous = this.viewerBars;
    if (!previous) return;
    const revision = ++this.viewerRevision;
    this.barWork = this.barWork.then(async (): Promise<void> => {
      if (this.windowRef !== win || this.viewerRevision !== revision) return;
      await win.setWindowLayoutFullScreen(shown || previous.layoutFull).catch(() => {});
      if (this.windowRef !== win || this.viewerRevision !== revision) return;
      await Promise.all([
        win.setSpecificSystemBarEnabled('status', !shown && previous.status, false).catch(() => {}),
        win.setSpecificSystemBarEnabled('navigationIndicator', !shown && previous.indicator, false).catch(() => {})
      ]);
      if (!shown && this.viewerRevision === revision) this.viewerBars = undefined;
    }).catch(() => {});
  }

  @Trace private observedMotion: boolean | undefined = undefined;
  constructor() {
    this.initWindowWidthVp();
  }

  private initWindowWidthVp(): void {
    try {
      const screen = display.getDefaultDisplaySync();
      const density = Number.isFinite(screen.densityPixels) && screen.densityPixels > 0 ? screen.densityPixels : 0;
      const widthPx = Number.isFinite(screen.width) && screen.width > 0 ? screen.width : 0;
      if (density > 0 && widthPx > 0) {
        this.windowWidthVp = widthPx / density;
      }
    } catch (_) {}
  }

  get hasActiveTextInput(): boolean {
    return this.activeTextInputCount > 0 || this.keyboardHeightPx > 0;
  }

  enterTextInput(): void {
    this.activeTextInputCount++;
  }

  leaveTextInput(): void {
    if (this.activeTextInputCount > 0) {
      this.activeTextInputCount--;
    }
  }

  @Computed get isCompactSlab(): boolean {
    return this.windowWidthVp > 0 && this.windowWidthVp <= 380;
  }

  @Computed get isCoverPosture(): boolean {
    return this.foldPosture === 'cover';
  }

  @Computed get visualMorph(): VisualMorphKind {
    return classifyVisualMorph(this.foldPosture, this.isTriFold, this.windowWidthVp);
  }

  @Computed get activePaneCount(): number {
    return resolveActivePaneCountForMorph(this.visualMorph);
  }

  @Computed get morphKey(): string {
    const morph = this.visualMorph;
    const band = classifyFontScaleBand(this.fontScale);
    const compact = morph === 'slab' && this.windowWidthVp > 0 && this.windowWidthVp <= 380 ? '1' : '0';
    return `${morph}:${band}:${compact}:${this.dark ? '1' : '0'}`;
  }

  get morphMetrics(): MorphVisualMetrics {
    // Read ONLY @Computed morphKey so ArkUI V2 consumers never subscribe directly to raw
    // @Trace width/fontScale fields on a cache miss.
    const key = this.morphKey;
    if (this.cachedMorphKey !== key || !this.cachedMorphMetrics) {
      const parts = key.split(':');
      const morph = parts[0] as VisualMorphKind;
      const band = parts[1] as FontScaleBand;
      const compact = parts[2] === '1';
      const dark = parts[3] === '1';
      this.cachedMorphKey = key;
      this.cachedMorphMetrics = resolveMorphVisualMetricsFromBand(morph, band, compact, dark);
    }
    return this.cachedMorphMetrics;
  }

  get reduceMotion(): boolean {
    if (this.observedMotion !== undefined) return this.observedMotion;
    try { return accessibility.isAnimationReduceEnabledSync(); } catch (_) { return false; }
  }
  bindWindow(value: window.Window): void {
    this.unbindWindow(); this.windowRef = value;
    try {
      this.observedMotion = accessibility.isAnimationReduceEnabledSync();
      accessibility.onAnimationReduceStateChange(this.motionChanged);
      this.watchingMotion = true;
    } catch (_) { /* Older system versions use the native animation scale. */ }
    value.on('windowSizeChange', this.sizeChanged);
    value.on('windowRectChange', this.rectChanged);
    value.on('avoidAreaChange', this.avoidChanged);
    const changed = (height: number): void => { if (this.windowRef === value && this.keyboardChanged === changed) this.keyboardHeightPx = Number.isFinite(height) ? Math.max(0, height) : 0; };
    this.keyboardChanged = changed; value.on('keyboardHeightChange', changed);
    const willShow = (info: window.KeyboardInfo): void => {
      if (this.windowRef !== value || this.keyboardWillShowListener !== willShow) return;
      this.applyKeyboardInfo(info);
    };
    const willHide = (info: window.KeyboardInfo): void => {
      if (this.windowRef !== value || this.keyboardWillHideListener !== willHide) return;
      this.applyKeyboardInfo(info);
    };
    try {
      this.keyboardWillShowListener = willShow;
      this.keyboardWillHideListener = willHide;
      value.on('keyboardWillShow', willShow);
      value.on('keyboardWillHide', willHide);
    } catch (_) {
      this.keyboardWillShowListener = undefined;
      this.keyboardWillHideListener = undefined;
    }
    this.bindFoldListeners();
    this.refreshWindow();
    this.refreshFoldCapability();
  }
  private applyKeyboardInfo(info: window.KeyboardInfo): void {
    const height = Number.isFinite(info?.endRect?.height) ? Math.max(0, info.endRect.height) : 0;
    this.keyboardTargetHeightPx = height;
    if (info?.animated === false) {
      this.keyboardAnimDurationMs = 0;
      this.keyboardAnimCurve = -1;
      this.keyboardAnimParams = [];
      return;
    }
    const config = info?.config;
    const dur = config?.duration;
    const curve = config?.curve;
    const param = config?.param;
    this.keyboardAnimDurationMs = typeof dur === 'number' && Number.isFinite(dur) ? dur : 0;
    this.keyboardAnimCurve = typeof curve === 'number' && Number.isFinite(curve) ? curve : -1;
    this.keyboardAnimParams = Array.isArray(param)
      ? param.filter((n: number) => typeof n === 'number' && Number.isFinite(n))
      : [];
  }
  unbindWindow(): void {
    if (this.watchingMotion) {
      try { accessibility.offAnimationReduceStateChange(this.motionChanged); } catch (_) {}
      this.watchingMotion = false; this.observedMotion = undefined;
    }
    this.viewerRevision++;
    this.viewerBars = undefined;
    const value = this.windowRef, keyboard = this.keyboardChanged;
    const willShow = this.keyboardWillShowListener, willHide = this.keyboardWillHideListener;
    this.windowRef = undefined; this.keyboardChanged = undefined;
    this.keyboardWillShowListener = undefined; this.keyboardWillHideListener = undefined;
    this.keyboardHeightPx = 0; this.keyboardTargetHeightPx = 0;
    this.keyboardAnimDurationMs = 0; this.keyboardAnimCurve = -1; this.keyboardAnimParams = [];
    this.isFullScreen = false; this.windowHeightPx = 0;
    this.unbindFoldListeners();
    if (!value) return;
    try { value.off('windowSizeChange', this.sizeChanged); value.off('windowRectChange', this.rectChanged); value.off('avoidAreaChange', this.avoidChanged); if (keyboard) value.off('keyboardHeightChange', keyboard); } catch (_) {}
    try { if (willShow) value.off('keyboardWillShow', willShow); } catch (_) {}
    try { if (willHide) value.off('keyboardWillHide', willHide); } catch (_) {}
  }
  private bindFoldListeners(): void {
    try {
      if (!display.isFoldable()) return;
      const statusCb = (status: display.FoldStatus): void => {
        this.foldStatus = Number(status) || 0;
        this.refreshFoldCapability();
      };
      const modeCb = (mode: display.FoldDisplayMode): void => {
        this.foldDisplayMode = Number(mode) || 0;
        this.refreshFoldCapability();
      };
      this.foldStatusListener = statusCb;
      this.foldModeListener = modeCb;
      display.on('foldStatusChange', statusCb);
      display.on('foldDisplayModeChange', modeCb);
    } catch (_) {
      this.foldStatusListener = undefined;
      this.foldModeListener = undefined;
    }
  }
  private unbindFoldListeners(): void {
    const statusCb = this.foldStatusListener, modeCb = this.foldModeListener;
    this.foldStatusListener = undefined;
    this.foldModeListener = undefined;
    try { if (statusCb) display.off('foldStatusChange', statusCb); } catch (_) {}
    try { if (modeCb) display.off('foldDisplayModeChange', modeCb); } catch (_) {}
  }
  private refreshWindow(): void {
    if (!this.windowRef) return;
    try {
      const rect = this.windowRef.getWindowProperties().windowRect;
      const bottom = this.windowRef.getWindowAvoidArea(window.AvoidAreaType.TYPE_NAVIGATION_INDICATOR).bottomRect.height;
      this.safeBottomPx = rect.top + rect.height - bottom;
      this.keyboardHeightPx = this.windowRef.getWindowAvoidArea(window.AvoidAreaType.TYPE_KEYBOARD).bottomRect?.height || 0;
      const nextWidth = Number.isFinite(rect.width) ? rect.width : 0;
      const nextHeight = Number.isFinite(rect.height) ? rect.height : 0;
      if (nextWidth !== this.windowWidthPx || nextHeight !== this.windowHeightPx) {
        this.lastWidthVp = 0;
        this.lastHeightVp = 0;
        this.lastWidthBreakpoint = -1;
      }
      this.windowWidthPx = nextWidth;
      this.windowHeightPx = nextHeight;
      if (nextWidth > 0) {
        const density = this.displayDensity();
        if (density > 0) {
          this.windowWidthVp = nextWidth / density;
        }
      }
      this.safeTopPx = this.windowRef.getWindowAvoidArea(window.AvoidAreaType.TYPE_SYSTEM).topRect?.height || 0;
      this.isFullScreen = this.windowRef.getWindowStatus() === window.WindowStatusType.FULL_SCREEN;
      this.syncPosture();
    } catch (_) {}
  }

  @Trace nativeHoverAvailable: boolean = false;
  @Trace creaseTopPx: number = 0;
  @Trace creaseHeightPx: number = 0;
  private refreshFoldCapability(): void {
    // Some emulator images report foldable but omit the crease region. The native
    // FoldSplitContainer dereferences that region when entering hover mode.
    try {
      const foldable = display.isFoldable();
      this.isFoldable = foldable;
      if (foldable) {
        try { this.foldStatus = Number(display.getFoldStatus()) || 0; } catch (_) {}
        try { this.foldDisplayMode = Number(display.getFoldDisplayMode()) || 0; } catch (_) {}
      } else {
        this.foldStatus = 0;
        this.foldDisplayMode = 0;
      }
      const region = foldable ? display.getCurrentFoldCreaseRegion() : undefined;
      const crease = selectHorizontalFoldCrease(region?.creaseRects);
      this.nativeHoverAvailable = crease.valid && crease.isHorizontal;
      this.creaseTopPx = crease.isHorizontal ? crease.topPx : 0;
      this.creaseHeightPx = crease.isHorizontal ? crease.heightPx : 0;
    } catch (_) {
      this.isFoldable = false;
      this.foldStatus = 0;
      this.foldDisplayMode = 0;
      this.nativeHoverAvailable = false;
      this.creaseTopPx = 0;
      this.creaseHeightPx = 0;
    }
    this.syncPosture();
  }
  private displayDensity(): number {
    try {
      const density = display.getDefaultDisplaySync().densityPixels;
      if (Number.isFinite(density) && density > 0) return density;
    } catch (_) {}
    return 3.2;
  }
  syncPosture(widthVp: number = 0, heightVp: number = 0, widthBreakpoint: number = -1): void {
    if (widthVp > 0) this.lastWidthVp = widthVp;
    if (heightVp > 0) this.lastHeightVp = heightVp;
    if (widthBreakpoint >= 0) this.lastWidthBreakpoint = widthBreakpoint;
    const density = this.displayDensity();
    const fallbackWidth = widthVp > 0 ? widthVp : (this.lastWidthVp > 0 ? this.lastWidthVp : (this.windowWidthPx > 0 ? this.windowWidthPx / density : 0));
    if (fallbackWidth > 0) {
      this.windowWidthVp = fallbackWidth;
    }
    const fallbackHeight = heightVp > 0 ? heightVp : (this.lastHeightVp > 0 ? this.lastHeightVp : (this.windowHeightPx > 0 ? this.windowHeightPx / density : 0));
    const inferredBreakpoint = fallbackWidth >= 1440 ? 4 : fallbackWidth >= 840 ? 3 : fallbackWidth >= 600 ? 2 : fallbackWidth >= 320 ? 1 : 0;
    const resolvedBreakpoint = widthBreakpoint >= 0 ? widthBreakpoint : (this.lastWidthBreakpoint >= 0 ? this.lastWidthBreakpoint : (fallbackWidth > 0 ? inferredBreakpoint : 1));
    this.foldPosture = classifyFoldPosture({
      widthClass: widthClassFromBreakpoint(resolvedBreakpoint),
      windowWidthVp: fallbackWidth,
      windowHeightVp: fallbackHeight,
      isFoldable: this.isFoldable,
      foldStatus: this.foldStatus,
      foldDisplayMode: this.foldDisplayMode,
      nativeHoverAvailable: this.nativeHoverAvailable
    });
    this.isTriFold = this.foldPosture === 'trifold_unfolded' ||
      this.foldPosture === 'trifold_angled';
  }
  update(configuration: Configuration): void {
    if (configuration.colorMode === ConfigurationConstant.ColorMode.COLOR_MODE_DARK) this.dark = true;
    else if (configuration.colorMode === ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT) this.dark = false;
    this.refreshFoldCapability();
    const scale = configuration.fontSizeScale;
    if (typeof scale === 'number' && Number.isFinite(scale) && scale > 0) this.fontScale = scale;
  }
}
export const nativeEnvironment: NativeEnvironment = new NativeEnvironment();
