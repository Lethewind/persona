import {
  computeActiveRecordingBannerTopPadding,
  computeCallReturnPillTopPadding
} from '../core/ShellBannerLayout';

@ObservedV2
export class ShellBannerMetrics {
  @Trace demoStripHeightVp: number = 0;
  @Trace callPillVisible: boolean = false;
  @Trace callPillHeightVp: number = 0;
  @Trace isWide: boolean = false;
  @Trace isDemo: boolean = false;
  @Trace compactNavInset: number = 0;

  setDemoStripHeight(heightVp: number): void {
    const clean = Number.isFinite(heightVp) && heightVp > 0 ? heightVp : 0;
    if (Math.abs(clean - this.demoStripHeightVp) > 0.5) {
      this.demoStripHeightVp = clean;
    }
  }

  setCallPillHeight(heightVp: number): void {
    const clean = Number.isFinite(heightVp) && heightVp > 0 ? heightVp : 0;
    if (Math.abs(clean - this.callPillHeightVp) > 0.5) {
      this.callPillHeightVp = clean;
    }
  }

  syncCallOverlay(visible: boolean, isWide: boolean, isDemo: boolean, compactNavInset: number): void {
    const inset = Number.isFinite(compactNavInset) && compactNavInset > 0 ? compactNavInset : 0;
    this.callPillVisible = visible;
    this.isWide = isWide;
    this.isDemo = isDemo;
    this.compactNavInset = inset;
    if (!visible && this.callPillHeightVp !== 0) {
      this.callPillHeightVp = 0;
    }
  }

  reset(): void {
    this.demoStripHeightVp = 0;
    this.callPillVisible = false;
    this.callPillHeightVp = 0;
    this.isWide = false;
    this.isDemo = false;
    this.compactNavInset = 0;
  }

  callReturnPillTopPadding(): number {
    return computeCallReturnPillTopPadding(
      this.isWide,
      this.isDemo,
      this.compactNavInset,
      this.demoStripHeightVp
    );
  }

  activeRecordingBannerTopPadding(defaultTopVp: number = 4): number {
    return computeActiveRecordingBannerTopPadding({
      callPillVisible: this.callPillVisible,
      callPillTopVp: this.callReturnPillTopPadding(),
      callPillHeightVp: this.callPillHeightVp,
      demoStripHeightVp: this.demoStripHeightVp,
      isDemo: this.isDemo,
      isWide: this.isWide,
      defaultTopVp
    });
  }
}

export const shellBannerMetrics: ShellBannerMetrics = new ShellBannerMetrics();
