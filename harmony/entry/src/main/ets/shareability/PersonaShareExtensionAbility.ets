import {
  AbilityConstant,
  ShareExtensionAbility,
  UIExtensionContentSession,
  Want
} from '@kit.AbilityKit';
import { ShareReceiver } from '../xiaoyi/ShareReceiver';
import type { ShareExtensionPayload } from '../core/ShareExtensionFlow';
import { normalizeIncomingShare } from '../core/ShareExtensionFlow';
import { Strings } from '../design/Strings';
import { ShareLaunchBridge } from '../platform/ShareExtensionPreFill';

/**
 * Out-of-process headless ShareExtensionAbility registered for HarmonyOS system share panel.
 * Normalizes incoming Want / ShareKit records into bounded LocalStorage state and loads
 * `pages/ShareSheetPage`. Never auto-sends on receive or extension creation.
 */
export default class PersonaShareExtensionAbility extends ShareExtensionAbility {
  private destroyed: boolean = false;
  private sessionBridges: Map<UIExtensionContentSession, ShareLaunchBridge> = new Map();

  onCreate(_launchParam: AbilityConstant.LaunchParam): void {
    this.destroyed = false;
    Strings.bind(this.context.resourceManager);
  }

  onSessionCreate(want: Want, session: UIExtensionContentSession): void {
    Strings.bind(this.context.resourceManager);
    const initialPayload = normalizeIncomingShare([]);
    this.onSessionDestroy(session);

    const bridge = new ShareLaunchBridge();
    bridge.payloadJson = JSON.stringify(initialPayload);
    this.sessionBridges.set(session, bridge);

    const storage = new LocalStorage();
    storage.setOrCreate('shareLaunchBridge', bridge);
    storage.setOrCreate('shareSession', session);
    storage.setOrCreate('sharePayloadJson', bridge.payloadJson);
    session.loadContent('pages/ShareSheetPage', storage);

    ShareReceiver.readPayload(want).then((payload: ShareExtensionPayload): void => {
      if (this.destroyed || bridge.disposed || this.sessionBridges.get(session) !== bridge) return;
      const resolvedJson = JSON.stringify(payload);
      storage.setOrCreate('sharePayloadJson', resolvedJson);
      bridge.publish(resolvedJson);
    }).catch((): void => {});
  }

  onSessionDestroy(session: UIExtensionContentSession): void {
    const bridge = this.sessionBridges.get(session);
    if (bridge) {
      bridge.disposed = true;
      bridge.unsubscribe();
      this.sessionBridges.delete(session);
    }
  }

  onDestroy(): void {
    this.destroyed = true;
    this.sessionBridges.forEach((bridge: ShareLaunchBridge): void => {
      bridge.disposed = true;
      bridge.unsubscribe();
    });
    this.sessionBridges.clear();
  }
}
