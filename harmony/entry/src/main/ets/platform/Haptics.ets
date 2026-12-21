import { vibrator } from '@kit.SensorServiceKit';
import {
  getHapticTierSpec,
  getSemanticHapticSpec,
  resolveHapticPreset,
  shouldEmitHaptic,
  shouldEmitSemanticHaptic,
  type HapticTier,
  type SemanticHapticEvent
} from '../core/HapticTiers';

/**
 * Graded linear-motor tactile feedback matching iOS `Haptics` (apple/Persona/App/AppModel.swift).
 * Caches preset support checks safely and degrades silently on devices/emulators without a vibrator motor.
 */
export class Haptics {
  static enabled: boolean = true;
  static reduceHaptics: boolean = false;
  static desktopPointerActive: boolean = false;
  private static effectSupportCache: Map<string, boolean> = new Map<string, boolean>();
  private static lastEmitByTier: Map<HapticTier, number> = new Map<HapticTier, number>();
  private static lastEmitBySemantic: Map<SemanticHapticEvent, number> = new Map<SemanticHapticEvent, number>();

  static setEnabled(on: boolean): void {
    Haptics.enabled = on;
  }

  static setReduceHaptics(on: boolean): void {
    Haptics.reduceHaptics = on;
  }

  static setDesktopPointerActive(active: boolean): void {
    Haptics.desktopPointerActive = active;
  }

  static semantic(event: SemanticHapticEvent): void {
    const now = Date.now();
    const last = Haptics.lastEmitBySemantic.get(event) || 0;
    if (!shouldEmitSemanticHaptic(Haptics.enabled, Haptics.reduceHaptics, Haptics.desktopPointerActive, event, now, last)) {
      return;
    }
    if (Haptics.triggerTier(getSemanticHapticSpec(event).tier)) {
      Haptics.lastEmitBySemantic.set(event, now);
    }
  }

  private static isEffectSupported(effectId: string): boolean {
    const cached = Haptics.effectSupportCache.get(effectId);
    if (cached !== undefined) return cached;
    let supported = false;
    try {
      supported = vibrator.isSupportEffectSync(effectId);
    } catch (_) {
      supported = false;
    }
    Haptics.effectSupportCache.set(effectId, supported);
    return supported;
  }

  private static triggerTier(tier: HapticTier): boolean {
    const spec = getHapticTierSpec(tier);
    const now = Date.now();
    const last = Haptics.lastEmitByTier.get(tier) || 0;
    if (!shouldEmitHaptic(Haptics.enabled, now, last, spec.minIntervalMs)) return false;

    const effectId = resolveHapticPreset(tier, (id: string): boolean => Haptics.isEffectSupported(id));
    try {
      if (effectId) {
        vibrator.startVibration(
          { type: 'preset', effectId: effectId, count: 1, intensity: spec.intensity },
          { usage: spec.usage }
        ).catch(() => {});
      } else {
        vibrator.startVibration(
          { type: 'time', duration: spec.fallbackDurationMs },
          { usage: spec.usage }
        ).catch(() => {});
      }
      Haptics.lastEmitByTier.set(tier, now);
      return true;
    } catch (_) {
      // Emulator or device without vibrator support: degrade quietly without consuming cooldowns.
      return false;
    }
  }

  static tick(): void {
    Haptics.triggerTier('tick');
  }

  static selection(): void {
    Haptics.triggerTier('selection');
  }

  static impactLight(): void {
    Haptics.triggerTier('impactLight');
  }

  static impactMedium(): void {
    Haptics.triggerTier('impactMedium');
  }

  static impactHeavy(): void {
    Haptics.triggerTier('impactHeavy');
  }

  static success(): void {
    Haptics.triggerTier('success');
  }

  static warning(): void {
    Haptics.triggerTier('warning');
  }

  static error(): void {
    Haptics.triggerTier('error');
  }

  static tap(): void {
    Haptics.impactLight();
  }

  static attention(): void {
    Haptics.warning();
  }
}
