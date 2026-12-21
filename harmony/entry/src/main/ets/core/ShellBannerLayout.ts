export interface CallReturnPillVisibilityInput {
  readonly hasProfile: boolean;
  readonly overlayVisible: boolean;
  readonly voiceActive: boolean;
  readonly viewingActiveVoiceChat: boolean;
  readonly hasMinimizedCall: boolean;
  readonly remoteLiveCallCount: number;
  readonly starterCallPhase: string;
}

export interface RecordingBannerOffsetInput {
  readonly callPillVisible: boolean;
  readonly callPillTopVp: number;
  readonly callPillHeightVp: number;
  readonly demoStripHeightVp: number;
  readonly isDemo: boolean;
  readonly isWide: boolean;
  readonly defaultTopVp?: number;
  readonly requiredGapVp?: number;
}

export const BANNER_STACK_GAP_VP: number = 8;
export const FALLBACK_CALL_PILL_HEIGHT_VP: number = 44;
export const FALLBACK_WIDE_DEMO_HEIGHT_VP: number = 46;
export const FALLBACK_COMPACT_DEMO_HEIGHT_VP: number = 48;

export function isCallReturnPillVisible(input: CallReturnPillVisibilityInput): boolean {
  if (!input.hasProfile || input.overlayVisible) return false;
  const starterOpening = (input.starterCallPhase === 'opening' || input.starterCallPhase === 'still_opening' || input.starterCallPhase === 'binding') && !input.voiceActive;
  return (input.voiceActive && !input.viewingActiveVoiceChat) || input.hasMinimizedCall || input.remoteLiveCallCount > 0 || starterOpening;
}

export function computeCallReturnPillTopPadding(
  isWide: boolean,
  isDemo: boolean,
  compactNavInset: number,
  demoStripHeightVp: number = 0
): number {
  const inset = Number.isFinite(compactNavInset) && compactNavInset > 0 ? compactNavInset : 0;
  const measuredDemo = Number.isFinite(demoStripHeightVp) && demoStripHeightVp > 0 ? demoStripHeightVp : 0;
  if (isDemo) {
    const demoBottom = measuredDemo > 0 ? measuredDemo : (isWide ? FALLBACK_WIDE_DEMO_HEIGHT_VP : FALLBACK_COMPACT_DEMO_HEIGHT_VP);
    const belowDemo = Math.ceil(demoBottom) + BANNER_STACK_GAP_VP;
    return isWide ? belowDemo : Math.max(belowDemo, Math.ceil(inset) + 56);
  }
  return isWide ? 12 : Math.max(52, Math.ceil(inset) + 50);
}

export function computeActiveRecordingBannerTopPadding(input: RecordingBannerOffsetInput): number {
  const defaultTop = input.defaultTopVp !== undefined && Number.isFinite(input.defaultTopVp) ? input.defaultTopVp : 4;
  if (!input.callPillVisible) return defaultTop;
  const requiredGap = input.requiredGapVp !== undefined && Number.isFinite(input.requiredGapVp) && input.requiredGapVp >= 0
    ? input.requiredGapVp
    : BANNER_STACK_GAP_VP;
  const effectiveCallHeight = Number.isFinite(input.callPillHeightVp) && input.callPillHeightVp > 0
    ? input.callPillHeightVp
    : FALLBACK_CALL_PILL_HEIGHT_VP;
  const callTop = Number.isFinite(input.callPillTopVp) && input.callPillTopVp >= 0 ? input.callPillTopVp : 0;
  const normalRecordingTop = input.isDemo
    ? (Number.isFinite(input.demoStripHeightVp) && input.demoStripHeightVp > 0
      ? input.demoStripHeightVp
      : (input.isWide ? FALLBACK_WIDE_DEMO_HEIGHT_VP : FALLBACK_COMPACT_DEMO_HEIGHT_VP))
    : 0;
  const measuredCallStackBottom = callTop + effectiveCallHeight;
  const desiredRecordingTop = measuredCallStackBottom + requiredGap;
  return Math.max(defaultTop, Math.ceil(desiredRecordingTop - normalRecordingTop));
}
