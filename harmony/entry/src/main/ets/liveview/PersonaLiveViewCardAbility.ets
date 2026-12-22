import type { common } from '@kit.AbilityKit';
import { LiveViewCardExtensionAbility } from '@kit.LiveViewKit';
import type { CardInfo } from '@kit.LiveViewKit';
import { projectLiveCardParams } from '../core/LockScreenLiveFormState';
import { Strings } from '../design/Strings';

/**
 * HarmonyOS 7 (API 26) LiveView custom expansion card extension ability (`LAYOUT_TYPE_CUSTOM = 100`).
 * Projects fleet multi-agent status and live recording state into `pages/LiveViewCardPage`
 * while binding extension resources so localized badges and defaults render cleanly.
 */
export default class PersonaLiveViewCardAbility extends LiveViewCardExtensionAbility {
  public onRender(param: Record<string, string>): CardInfo {
    try {
      const ctx = this.context as Object as common.Context | undefined;
      if (ctx?.resourceManager) {
        Strings.bind(ctx.resourceManager);
      }
    } catch (_) {}
    const safe = projectLiveCardParams(param || {});
    const storage = new LocalStorage();
    storage.setOrCreate('mode', safe['mode'] || 'fleet');
    storage.setOrCreate('phase', safe['phase'] || 'working');
    storage.setOrCreate('title', safe['title'] || 'Persona');
    storage.setOrCreate('subtitle', safe['subtitle'] || '');
    storage.setOrCreate('needsYou', safe['needsYou'] || '0');
    storage.setOrCreate('working', safe['working'] || '0');
    storage.setOrCreate('unread', safe['unread'] || '0');
    storage.setOrCreate('item0', safe['item0'] || '');
    storage.setOrCreate('item1', safe['item1'] || '');
    storage.setOrCreate('topic', safe['topic'] || '');
    storage.setOrCreate('status', safe['status'] || '');
    storage.setOrCreate('total', safe['total'] || '0');
    storage.setOrCreate('progress', safe['progress'] || '0');
    storage.setOrCreate('autoJoin', safe['autoJoin'] || '0');
    storage.setOrCreate('targetEpochMs', safe['targetEpochMs'] || '0');
    storage.setOrCreate('startedAtEpochMs', safe['startedAtEpochMs'] || '0');
    storage.setOrCreate('fontColor', safe['ohos.extra.param.key.fontColor'] || '');
    const cardInfo: CardInfo = {
      pagePath: 'pages/LiveViewCardPage',
      storage: storage
    };
    return cardInfo;
  }
}
