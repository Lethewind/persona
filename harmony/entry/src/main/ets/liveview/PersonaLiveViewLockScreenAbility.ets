import type { AbilityConstant, UIExtensionContentSession, Want, common } from '@kit.AbilityKit';
import { LiveViewLockScreenExtensionAbility } from '@kit.LiveViewKit';
import { parseLockScreenState } from '../core/LockScreenLiveFormState';
import { Strings } from '../design/Strings';
import { Wire } from '../models/Wire';

/**
 * HarmonyOS API 26 LockScreen immersive LiveView extension ability.
 * Guards against SDK runtime capability, binds extension resources, and projects ONLY
 * privacy-safe redacted summaries into `pages/LiveViewLockScreenPage`.
 */
export default class PersonaLiveViewLockScreenAbility extends LiveViewLockScreenExtensionAbility {
  private isSupported(): boolean {
    try {
      return canIUse('SystemCapability.LiveView.LiveViewService');
    } catch (_) {
      return false;
    }
  }

  private bindResources(): void {
    try {
      const ctx = this.context as Object as common.Context | undefined;
      if (ctx?.resourceManager) {
        Strings.bind(ctx.resourceManager);
      }
    } catch (_) {
      // Extension context may be unmounted in host unit tests.
    }
  }

  onCreate(_launchParam: AbilityConstant.LaunchParam): void {
    this.bindResources();
  }

  onSessionCreate(want: Want, session: UIExtensionContentSession): void {
    this.bindResources();
    const safeState = parseLockScreenState(Wire.record(want?.parameters), true);
    const storage = new LocalStorage();
    storage.setOrCreate('lockScreenStateJson', JSON.stringify(safeState));
    storage.setOrCreate('liveViewSupported', this.isSupported() ? '1' : '0');
    session.loadContent('pages/LiveViewLockScreenPage', storage);
  }

  onSessionDestroy(_session: UIExtensionContentSession): void {
    // LockScreen page holds no persistent resources.
  }
}
