import { FrameCallback } from '@kit.ArkUI';
import { MotionTokens, shouldAnimateLoop } from '../core/MotionTokens';
import { Colors } from './Colors';
import { Symbols } from './Symbols';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

class BackgroundPulseFrame extends FrameCallback {
  private action: () => void;
  constructor(action: () => void) { super(); this.action = action; }
  onFrame(_time: number): void { this.action(); }
}

/**
 * Neutral breathing waveform mark for background-only running conversations and subtasks (Scheme A).
 * Lives in `design/` as a shared design primitive so both shell hosts and feature rows can render it
 * without introducing cross-component shell dependencies. Pauses cleanly off-screen, in background,
 * and under Reduce Motion (P9).
 */
@ComponentV2
export struct BackgroundPulseMark {
  @Param markSize: number = 14;
  @Param tint: ResourceColor = Colors.secondary;
  @Param active: boolean = true;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private visible: boolean = false;
  @Local private pulsing: boolean = false;
  private mounted: boolean = false;
  private generation: number = 0;

  aboutToAppear(): void { this.mounted = true; this.syncLoop(); }
  aboutToDisappear(): void { this.mounted = false; this.generation++; this.pulsing = false; }

  @Computed get canPulse(): boolean {
    return this.active && shouldAnimateLoop(this.visible, this.env.foreground, this.env.reduceMotion);
  }

  @Monitor('canPulse') syncLoop(): void {
    const gen = ++this.generation;
    this.pulsing = false;
    if (!this.mounted || !this.canPulse) return;
    this.getUIContext().postFrameCallback(new BackgroundPulseFrame(() => {
      if (gen === this.generation && this.mounted && this.canPulse) this.pulsing = true;
    }));
  }

  build() {
    Row() {
      SymbolGlyph(Symbols.backgroundWorking)
        .fontSize(String(this.markSize) + 'vp')
        .fontColor([this.tint])
        .opacity(this.canPulse ? (this.pulsing ? 1 : 0.45) : 0.85)
        .animation(this.canPulse && this.pulsing ? {
          duration: MotionTokens.sessionWorkingHalfBreathMs,
          curve: Curve.EaseInOut,
          iterations: -1,
          playMode: PlayMode.Alternate
        } : undefined)
    }
    .width(this.markSize + 2)
    .height(this.markSize + 2)
    .justifyContent(FlexAlign.Center)
    .alignItems(VerticalAlign.Center)
    .hitTestBehavior(HitTestMode.None)
    .accessibilityLevel('no-hide-descendants')
    .onVisibleAreaChange([0], (shown: boolean, ratio: number) => {
      const next = shown && ratio > 0;
      if (next !== this.visible) this.visible = next;
    })
  }
}
